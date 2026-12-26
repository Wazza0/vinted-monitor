package monitor

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wazza0/vinted-monitor/internal/config"
	"github.com/Wazza0/vinted-monitor/internal/matcher"
	"github.com/Wazza0/vinted-monitor/internal/vinted"
)

// Event represents a newly observed catalogue item matched by one watch rule.
type Event struct {
	Watch      string
	Market     string
	Domain     string
	Item       vinted.Item
	ItemURL    string
	DetectedAt time.Time
	Notifiers  []string
	// ResalePrice is the watch's expected resale price, when configured.
	ResalePrice *float64
	// Automation holds the watch's rules for saving deals and drafting offers.
	Automation config.Automation
}

// Cost is what the buyer pays before postage: the total with buyer protection when Vinted
// reports it, otherwise the item price.
func (ev Event) Cost() (cost float64, ok bool) {
	if cost, ok = ev.Item.TotalItemPrice.Float(); ok && cost > 0 {
		return cost, true
	}
	return ev.Item.Price.Float()
}

// EstimatedProfit returns resale price minus the buyer's cost (item price plus Vinted's
// buyer protection fee when known, before postage). ok is false without a resale price.
func (ev Event) EstimatedProfit() (profit float64, ok bool) {
	if ev.ResalePrice == nil || *ev.ResalePrice <= 0 {
		return 0, false
	}
	cost, hasCost := ev.Cost()
	if !hasCost {
		return 0, false
	}
	return math.Round((*ev.ResalePrice-cost)*100) / 100, true
}

// Emitter receives matched events without blocking the poll loop.
type Emitter interface {
	Emit(ev Event)
}

// MultiEmitter fans out events to multiple Emitter sinks.
type MultiEmitter struct {
	emitters []Emitter
}

// NewMultiEmitter constructs an Emitter that delivers every event to each non-nil sink.
func NewMultiEmitter(emitters ...Emitter) *MultiEmitter {
	filtered := make([]Emitter, 0, len(emitters))
	for _, e := range emitters {
		if e != nil {
			filtered = append(filtered, e)
		}
	}
	return &MultiEmitter{emitters: filtered}
}

// Emit forwards ev to every configured sink in order.
func (m *MultiEmitter) Emit(ev Event) {
	if m == nil {
		return
	}
	for _, e := range m.emitters {
		e.Emit(ev)
	}
}

// ClientFactory builds a Vinted client for a market.
type ClientFactory func(market vinted.Market) (*vinted.Client, error)

// Feed bundles one or more watches that share a single upstream catalogue request.
type Feed struct {
	Key     string
	Market  vinted.Market
	Query   string
	PerPage int
	Rules   []matcher.Rule
	// SellerID is set on feeds that follow one member's profile instead of the catalogue.
	SellerID int64
}

// pacing slows seller feeds down and leaves catalogue feeds as configured.
func (f Feed) pacing(p config.PacingConfig) config.PacingConfig {
	if f.SellerID > 0 {
		p.Interval.Duration = max(p.Interval.Duration, config.MinSellerInterval)
		p.MaxInterval.Duration = max(p.MaxInterval.Duration, 10*config.MinSellerInterval)
	}
	return p
}

// FeedStatus captures live polling, pacing, and deduplication telemetry for one feed.
type FeedStatus struct {
	Key               string     `json:"key"`
	Market            string     `json:"market"`
	Endpoint          string     `json:"endpoint"`
	Query             string     `json:"query"`
	ConfiguredPerPage int        `json:"configured_per_page"`
	ActivePerPage     int        `json:"active_per_page"`
	Watches           []string   `json:"watches"`
	LastPollAt        *time.Time `json:"last_poll_at,omitempty"`
	LastFreshAt       *time.Time `json:"last_fresh_at,omitempty"`
	LastStatus        string     `json:"last_status"`
	LastHTTPStatus    int        `json:"last_http_status,omitempty"`
	LastError         string     `json:"last_error,omitempty"`
	LastLatencyMS     int64      `json:"last_latency_ms"`
	AvgLatencyMS      int64      `json:"avg_latency_ms"`
	LastResponseBytes int        `json:"last_response_bytes"`
	LastItemsFetched  int        `json:"last_items_fetched"`
	LastNewItems      int        `json:"last_new_items"`
	CurrentIntervalMS int64      `json:"current_interval_ms"`
	FloorIntervalMS   int64      `json:"floor_interval_ms"`
	CeilingIntervalMS int64      `json:"ceiling_interval_ms"`
	OKStreak          int        `json:"ok_streak"`
	CacheStreak       int        `json:"cache_streak,omitempty"`
	PollCount         int64      `json:"poll_count"`
	CatchupPagesTotal int64      `json:"catchup_pages_total,omitempty"`
	DedupSize         int        `json:"dedup_size"`
	DedupCapacity     int        `json:"dedup_capacity"`
	MatchesTotal      int64      `json:"matches_total"`
	MutedTotal        int64      `json:"muted_total,omitempty"`
	ProxiesTotal      int        `json:"proxies_total,omitempty"`
	ProxiesHealthy    int        `json:"proxies_healthy,omitempty"`
	CooldownUntil     *time.Time `json:"cooldown_until,omitempty"`
	SellerID          int64      `json:"seller_id,omitempty"`
	// LastBlockKind and LastBlockAt describe the latest block and stay after recovery.
	LastBlockKind       vinted.BlockKind `json:"last_block_kind,omitempty"`
	LastBlockAt         *time.Time       `json:"last_block_at,omitempty"`
	BlocksTotal         int64            `json:"blocks_total"`
	TokenRefreshesTotal int64            `json:"token_refreshes_total"`
}

type activeFeed struct {
	poolMu sync.RWMutex
	pool   *vinted.ClientPool
	pacer  *Pacer

	rulesMu sync.RWMutex
	feed    Feed

	statusMu       sync.RWMutex
	status         FeedStatus
	activePerPage  int
	lowChurnStreak int
	lastTopID      int64
	cacheBustSeq   uint64
	seeded         bool
	hasAvgLatency  bool
	avgLatency     time.Duration
	blockedSince   time.Time

	// wake ends the current wait early, after the feed's clients were replaced.
	wake chan struct{}

	started bool
	runCtx  context.Context
	cancel  context.CancelFunc
	done    chan struct{}
}

// Runner coordinates one goroutine per consolidated upstream feed.
type Runner struct {
	logger        *slog.Logger
	emitter       Emitter
	customFactory ClientFactory

	clientUserAgent     string
	clientTimeout       time.Duration
	clientRefreshMargin time.Duration
	clientUseEdge       bool
	sharedTransport     *http.Transport

	settingsMu        sync.RWMutex
	pacing            config.PacingConfig
	proxies           config.ProxyConfig
	challengeCooldown time.Duration
	dedupCapacity     int
	emitInitial       bool

	mute atomic.Pointer[matcher.MuteList]

	feedsMu  sync.Mutex
	runCtx   context.Context
	stopping bool
	wg       sync.WaitGroup
	order    []string
	active   map[string]*activeFeed
	pools    map[string]*vinted.ClientPool

	lookups lookupCache
}

// NewRunner validates markets, consolidates shareable feeds, and builds per-market client pools.
func NewRunner(cfg *config.Config, emitter Emitter, logger *slog.Logger, factory ClientFactory) (*Runner, error) {
	if logger == nil {
		logger = slog.Default()
	}

	feeds, err := BuildFeeds(cfg.Watches)
	if err != nil {
		return nil, err
	}

	r := &Runner{
		logger:              logger,
		emitter:             emitter,
		customFactory:       factory,
		clientUserAgent:     cfg.UserAgent,
		clientTimeout:       cfg.RequestTimeout.Duration,
		clientRefreshMargin: cfg.RefreshMargin.Duration,
		clientUseEdge:       cfg.APIHostMode == config.APIHostModeEdge,
		sharedTransport:     vinted.NewDefaultTransport(),
		pacing:              cfg.Pacing,
		proxies:             cfg.Proxies,
		challengeCooldown:   cfg.ChallengeCooldown.Duration,
		dedupCapacity:       cfg.DedupCapacity,
		emitInitial:         cfg.EmitInitial,
		order:               make([]string, 0, len(feeds)),
		active:              make(map[string]*activeFeed, len(feeds)),
		pools:               make(map[string]*vinted.ClientPool),
	}
	r.ReloadMute(cfg.Mute)

	for _, f := range feeds {
		if _, exists := r.pools[f.Market.Code]; exists {
			continue
		}
		pool, err := r.buildPool(f.Market, cfg.Proxies)
		if err != nil {
			return nil, fmt.Errorf("create client pool for %q: %w", f.Market.Code, err)
		}
		r.pools[f.Market.Code] = pool
	}

	for _, f := range feeds {
		r.order = append(r.order, f.Key)
		r.active[f.Key] = r.newActiveFeed(f, r.pools[f.Market.Code], cfg.Pacing, cfg.DedupCapacity)
	}
	return r, nil
}

func (r *Runner) buildPool(m vinted.Market, proxies config.ProxyConfig) (*vinted.ClientPool, error) {
	if r.customFactory != nil {
		client, err := r.customFactory(m)
		if err != nil {
			return nil, err
		}
		return vinted.NewSingleClientPool(client), nil
	}
	baseCfg := vinted.ClientConfig{
		Market:        m,
		UserAgent:     r.clientUserAgent,
		Timeout:       r.clientTimeout,
		RefreshMargin: r.clientRefreshMargin,
		UseEdge:       r.clientUseEdge,
		Transport:     r.sharedTransport,
	}
	proxyURLs, err := proxies.ResolveForMarket(m.Code)
	if err != nil {
		return nil, err
	}
	return vinted.NewProxyClientPool(baseCfg, proxyURLs)
}

// BuildFeeds merges all broad watches per market onto one shared feed (using max per_page)
// and shares identical query feeds across watches.
func BuildFeeds(watches []config.WatchConfig) ([]Feed, error) {
	byKey := make(map[string]*Feed)
	order := make([]string, 0, len(watches))

	for _, w := range watches {
		if !w.IsEnabled() {
			continue
		}
		market, err := vinted.LookupMarket(w.Market)
		if err != nil {
			return nil, fmt.Errorf("watch %q: %w", w.Name, err)
		}
		key := w.FeedKey()
		if w.Mode == config.ModeBroad {
			key = market.Code + "|broad"
		}
		feed, exists := byKey[key]
		if !exists {
			feed = &Feed{
				Key:      key,
				Market:   market,
				Query:    w.EncodeQuery(),
				PerPage:  w.PerPage,
				SellerID: w.SellerID,
			}
			byKey[key] = feed
			order = append(order, key)
		} else if w.PerPage > feed.PerPage {
			feed.PerPage = w.PerPage
			feed.Query = withPerPage(feed.Query, w.PerPage)
		}
		feed.Rules = append(feed.Rules, matcher.NewRule(w))
	}

	feeds := make([]Feed, 0, len(order))
	for _, key := range order {
		feeds = append(feeds, *byKey[key])
	}
	return feeds, nil
}

// Feeds returns a snapshot of the consolidated feed plan.
func (r *Runner) Feeds() []Feed {
	r.feedsMu.Lock()
	afs := make([]*activeFeed, 0, len(r.order))
	for _, key := range r.order {
		if af, ok := r.active[key]; ok {
			afs = append(afs, af)
		}
	}
	r.feedsMu.Unlock()

	feeds := make([]Feed, 0, len(afs))
	for _, af := range afs {
		feeds = append(feeds, af.feedSnapshot())
	}
	return feeds
}

// SearchResult holds items, telemetry, and endpoint metadata from an on-demand catalogue search.
type SearchResult struct {
	Market   vinted.Market
	Endpoint string
	Response *vinted.CatalogResponse
	Metrics  vinted.PollMetrics
}

// SearchCatalog executes an on-demand GET /svc-catalogue/items request for the given
// market using the runner's pooled HTTP/2 edge/market client cache.
func (r *Runner) SearchCatalog(ctx context.Context, marketCode string, encodedQuery string) (*SearchResult, error) {
	market, err := vinted.LookupMarket(marketCode)
	if err != nil {
		return nil, err
	}

	pool, err := r.poolFor(market)
	if err != nil {
		return nil, err
	}
	_, challengeCooldown, _, _ := r.snapshotSettings()
	resp, metrics, _, err := pool.FetchCatalogDetailed(ctx, encodedQuery, challengeCooldown)
	if err != nil {
		return &SearchResult{
			Market:   market,
			Endpoint: pool.CatalogEndpoint(),
			Metrics:  metrics,
		}, err
	}
	return &SearchResult{
		Market:   market,
		Endpoint: pool.CatalogEndpoint(),
		Response: resp,
		Metrics:  metrics,
	}, nil
}

// SearchSeller fetches the newest listings that one Vinted member has for sale.
func (r *Runner) SearchSeller(ctx context.Context, marketCode string, sellerID int64, perPage int) (*SearchResult, error) {
	market, err := vinted.LookupMarket(marketCode)
	if err != nil {
		return nil, err
	}
	pool, err := r.poolFor(market)
	if err != nil {
		return nil, err
	}
	_, challengeCooldown, _, _ := r.snapshotSettings()
	res := &SearchResult{Market: market, Endpoint: pool.WebBaseURL() + vinted.SellerItemsPath(sellerID)}
	res.Metrics, _, err = pool.Do(ctx, challengeCooldown, func(ctx context.Context, c *vinted.Client) (m vinted.PollMetrics, err error) {
		res.Response, m, err = c.SellerItems(ctx, sellerID, perPage)
		return m, err
	})
	return res, err
}

// poolFor returns the market's shared client pool, creating it on first use.
func (r *Runner) poolFor(market vinted.Market) (*vinted.ClientPool, error) {
	_, _, _, _, proxies := r.snapshotAllSettings()
	r.feedsMu.Lock()
	defer r.feedsMu.Unlock()
	if pool, ok := r.pools[market.Code]; ok {
		return pool, nil
	}
	pool, err := r.buildPool(market, proxies)
	if err != nil {
		return nil, fmt.Errorf("create client pool for %q: %w", market.Code, err)
	}
	r.pools[market.Code] = pool
	return pool, nil
}

// ProxyStatus returns live per-market proxy pool telemetry for all initialized markets.
func (r *Runner) ProxyStatus() map[string]vinted.PoolStatus {
	r.feedsMu.Lock()
	defer r.feedsMu.Unlock()
	out := make(map[string]vinted.PoolStatus, len(r.pools))
	for mk, pool := range r.pools {
		out[mk] = pool.Status()
	}
	return out
}

// ReloadProxies validates and swaps proxy pools live across all markets without
// restarting feed goroutines or dropping SeenSet deduplication state.
func (r *Runner) ReloadProxies(proxies config.ProxyConfig) error {
	if err := proxies.Validate(); err != nil {
		return err
	}

	r.feedsMu.Lock()
	defer r.feedsMu.Unlock()

	nextPools := make(map[string]*vinted.ClientPool, len(r.pools))
	for mk, oldPool := range r.pools {
		pool, err := r.buildPool(oldPool.Market(), proxies)
		if err != nil {
			return fmt.Errorf("reload proxies for %q: %w", mk, err)
		}
		pool.InheritCooldowns(oldPool)
		nextPools[mk] = pool
	}

	r.settingsMu.Lock()
	r.proxies = proxies
	r.settingsMu.Unlock()

	oldPools := r.pools
	r.pools = nextPools

	for _, af := range r.active {
		feed := af.feedSnapshot()
		if pool, ok := nextPools[feed.Market.Code]; ok {
			af.setPool(pool)
		}
	}
	for _, old := range oldPools {
		old.CloseIdleConnections()
	}
	return nil
}

// Status returns a race-safe telemetry snapshot for every active feed.
func (r *Runner) Status() []FeedStatus {
	r.feedsMu.Lock()
	afs := make([]*activeFeed, 0, len(r.order))
	for _, key := range r.order {
		if af, ok := r.active[key]; ok {
			afs = append(afs, af)
		}
	}
	r.feedsMu.Unlock()

	statuses := make([]FeedStatus, 0, len(afs))
	for _, af := range afs {
		statuses = append(statuses, af.statusSnapshot())
	}
	return statuses
}

// Run polls all consolidated feeds (including dynamically reloaded ones) until ctx is cancelled.
func (r *Runner) Run(ctx context.Context) {
	r.feedsMu.Lock()
	r.runCtx = ctx
	r.stopping = false
	for _, key := range r.order {
		af := r.active[key]
		if af == nil || af.started {
			continue
		}
		r.startFeedLocked(af)
	}
	r.feedsMu.Unlock()

	<-ctx.Done()

	r.feedsMu.Lock()
	r.stopping = true
	r.feedsMu.Unlock()

	r.wg.Wait()
}

// RunOnce executes a single poll cycle across every consolidated feed.
func (r *Runner) RunOnce(ctx context.Context) error {
	r.feedsMu.Lock()
	afs := make([]*activeFeed, 0, len(r.order))
	for _, key := range r.order {
		if af, ok := r.active[key]; ok {
			afs = append(afs, af)
		}
	}
	r.feedsMu.Unlock()

	pacing, _, dedupCap, emitInitial := r.snapshotSettings()
	var firstErr error
	for _, af := range afs {
		seen := matcher.NewSeenSet(dedupCap)
		_, _, err := r.pollOnce(ctx, af, seen, emitInitial, pacing, dedupCap)
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// ReloadWatches validates watches and reconciles running feeds without dropping unaffected SeenSets.
func (r *Runner) ReloadWatches(watches []config.WatchConfig) error {
	feeds, err := BuildFeeds(watches)
	if err != nil {
		return err
	}

	r.feedsMu.Lock()
	defer r.feedsMu.Unlock()

	pacing, _, dedupCap, _, proxies := r.snapshotAllSettings()
	for _, f := range feeds {
		if _, exists := r.pools[f.Market.Code]; exists {
			continue
		}
		pool, err := r.buildPool(f.Market, proxies)
		if err != nil {
			return fmt.Errorf("create client pool for %q: %w", f.Market.Code, err)
		}
		r.pools[f.Market.Code] = pool
	}

	nextActive := make(map[string]*activeFeed, len(feeds))
	nextOrder := make([]string, 0, len(feeds))
	reused := make(map[string]struct{}, len(feeds))
	var toStart []*activeFeed

	for _, f := range feeds {
		nextOrder = append(nextOrder, f.Key)
		if existing, ok := r.active[f.Key]; ok && existing.configuredPerPage() == f.PerPage {
			existing.updateFeed(f)
			nextActive[f.Key] = existing
			reused[f.Key] = struct{}{}
			continue
		}
		af := r.newActiveFeed(f, r.pools[f.Market.Code], pacing, dedupCap)
		nextActive[f.Key] = af
		if r.runCtx != nil && !r.stopping && r.runCtx.Err() == nil {
			toStart = append(toStart, af)
		}
	}

	var toStop []*activeFeed
	for key, old := range r.active {
		if _, keep := reused[key]; keep {
			continue
		}
		if old.started {
			old.cancel()
			toStop = append(toStop, old)
		}
	}
	for _, old := range toStop {
		<-old.done
	}

	r.active = nextActive
	r.order = nextOrder

	for _, af := range toStart {
		r.startFeedLocked(af)
	}
	return nil
}

// ReloadPacing updates pacing bounds and adaptive per_page settings across active feeds live.
func (r *Runner) ReloadPacing(pacing config.PacingConfig, challengeCooldown time.Duration) {
	r.settingsMu.Lock()
	r.pacing = pacing
	r.challengeCooldown = challengeCooldown
	r.settingsMu.Unlock()

	r.feedsMu.Lock()
	afs := make([]*activeFeed, 0, len(r.order))
	for _, key := range r.order {
		if af, ok := r.active[key]; ok {
			afs = append(afs, af)
		}
	}
	r.feedsMu.Unlock()

	for _, af := range afs {
		feedPacing := af.feedSnapshot().pacing(pacing)
		af.pacer.Update(
			feedPacing.Interval.Duration,
			feedPacing.MaxInterval.Duration,
			pacing.JitterRatio,
			pacing.StepDownAfter,
		)
		snap := af.pacer.Snapshot()
		configured := af.configuredPerPage()

		af.statusMu.Lock()
		if !pacing.AdaptivePerPage {
			af.activePerPage = configured
			af.lowChurnStreak = 0
		} else {
			minAllowed := effectiveMinPerPage(pacing.MinPerPage, configured)
			if af.activePerPage < minAllowed {
				af.activePerPage = minAllowed
			}
			if af.activePerPage > configured {
				af.activePerPage = configured
			}
		}
		af.status.ActivePerPage = af.activePerPage
		af.status.CurrentIntervalMS = snap.Current.Milliseconds()
		af.status.FloorIntervalMS = snap.Floor.Milliseconds()
		af.status.CeilingIntervalMS = snap.Ceiling.Milliseconds()
		af.status.OKStreak = snap.OKStreak
		af.statusMu.Unlock()
	}
}

// ReloadMute swaps the seller/keyword mute list applied to every feed.
func (r *Runner) ReloadMute(mute config.MuteConfig) {
	r.mute.Store(matcher.NewMuteList(mute))
}

func (r *Runner) startFeedLocked(af *activeFeed) {
	af.started = true
	afCtx, cancel := context.WithCancel(r.runCtx)
	af.runCtx = afCtx
	af.cancel = cancel
	af.done = make(chan struct{})
	r.wg.Add(1)
	go r.runFeed(afCtx, af)
}

func (r *Runner) newActiveFeed(
	feed Feed,
	pool *vinted.ClientPool,
	pacing config.PacingConfig,
	dedupCap int,
) *activeFeed {
	pacing = feed.pacing(pacing)
	pacer := NewPacer(
		pacing.Interval.Duration,
		pacing.MaxInterval.Duration,
		pacing.JitterRatio,
		pacing.StepDownAfter,
	)
	snap := pacer.Snapshot()
	proxiesTotal, proxiesHealthy := 0, 0
	if pool.IsProxied() {
		proxiesTotal = pool.Size()
		proxiesHealthy = pool.HealthyCount()
	}
	return &activeFeed{
		wake:          make(chan struct{}, 1),
		pool:          pool,
		pacer:         pacer,
		feed:          cloneFeed(feed),
		activePerPage: feed.PerPage,
		cacheBustSeq:  uint64(time.Now().UnixNano() % 999),
		status: FeedStatus{
			Key:               feed.Key,
			Market:            feed.Market.Code,
			Endpoint:          feed.endpoint(pool),
			SellerID:          feed.SellerID,
			Query:             feed.Query,
			ConfiguredPerPage: feed.PerPage,
			ActivePerPage:     feed.PerPage,
			Watches:           watchNames(feed.Rules),
			LastStatus:        "pending",
			CurrentIntervalMS: snap.Current.Milliseconds(),
			FloorIntervalMS:   snap.Floor.Milliseconds(),
			CeilingIntervalMS: snap.Ceiling.Milliseconds(),
			OKStreak:          snap.OKStreak,
			DedupCapacity:     dedupCap,
			ProxiesTotal:      proxiesTotal,
			ProxiesHealthy:    proxiesHealthy,
		},
	}
}

func (r *Runner) snapshotSettings() (config.PacingConfig, time.Duration, int, bool) {
	r.settingsMu.RLock()
	defer r.settingsMu.RUnlock()
	return r.pacing, r.challengeCooldown, r.dedupCapacity, r.emitInitial
}

func (r *Runner) snapshotAllSettings() (config.PacingConfig, time.Duration, int, bool, config.ProxyConfig) {
	r.settingsMu.RLock()
	defer r.settingsMu.RUnlock()
	return r.pacing, r.challengeCooldown, r.dedupCapacity, r.emitInitial, r.proxies
}

func (r *Runner) runFeed(ctx context.Context, af *activeFeed) {
	defer r.wg.Done()
	defer close(af.done)

	_, _, dedupCap, emit := r.snapshotSettings()
	seen := matcher.NewSeenSet(dedupCap)
	initFeed := af.feedSnapshot()

	r.logger.Info("feed started",
		"feed", initFeed.Key,
		"market", initFeed.Market.Code,
		"watches", len(initFeed.Rules),
		"per_page", initFeed.PerPage,
	)

	for {
		if ctx.Err() != nil {
			return
		}

		pacing, _, currentDedupCap, _, proxies := r.snapshotAllSettings()
		pollStart := time.Now()
		metrics, wait, err := r.pollOnce(ctx, af, seen, emit, pacing, currentDedupCap)
		pool := af.getPool()
		if err == nil {
			emit = true // Always emit after the initial seeding cycle.
			if initFeed.SellerID == 0 && pool.IsProxied() && proxies.EffectiveScaleInterval() {
				if healthy := pool.HealthyCount(); healthy > 1 {
					wait = scaleWaitForProxies(wait, healthy, proxies.MinInterval.Duration)
				}
			}
			wait = adjustWaitForElapsed(wait, time.Since(pollStart))
			r.logger.Debug("poll ok",
				"feed", initFeed.Key,
				"latency_ms", metrics.Latency.Milliseconds(),
				"next_wait_ms", wait.Milliseconds(),
			)
		} else if ctx.Err() != nil {
			return
		}

		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-af.wake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (r *Runner) pollOnce(
	ctx context.Context,
	af *activeFeed,
	seen *matcher.SeenSet,
	emit bool,
	pacing config.PacingConfig,
	dedupCap int,
) (vinted.PollMetrics, time.Duration, error) {
	feed := af.feedSnapshot()
	if feed.SellerID > 0 {
		noBust, noCatchup := false, 0
		pacing.AdaptivePerPage, pacing.CacheBust, pacing.MaxCatchupPages = false, &noBust, &noCatchup
	}

	af.statusMu.Lock()
	seededBefore := af.seeded
	activePerPage := af.activePerPage
	if !pacing.AdaptivePerPage {
		activePerPage = feed.PerPage
		af.activePerPage = activePerPage
		af.lowChurnStreak = 0
	} else {
		minAllowed := effectiveMinPerPage(pacing.MinPerPage, feed.PerPage)
		if activePerPage < minAllowed {
			activePerPage = minAllowed
		}
		if activePerPage > feed.PerPage {
			activePerPage = feed.PerPage
		}
		af.activePerPage = activePerPage
	}
	var bustSeq uint64
	if pacing.EffectiveCacheBust() {
		bustSeq = af.cacheBustSeq
		af.cacheBustSeq++
	}
	af.statusMu.Unlock()

	query := feed.Query
	if activePerPage != feed.PerPage {
		query = withPerPage(query, activePerPage)
	}
	if pacing.EffectiveCacheBust() {
		query = withCacheBust(query, bustSeq)
	}

	pool := af.getPool()
	_, challengeCooldown, _, _, proxies := r.snapshotAllSettings()
	var resp *vinted.CatalogResponse
	metrics, slotIdx, err := pool.Do(ctx, challengeCooldown, func(ctx context.Context, c *vinted.Client) (m vinted.PollMetrics, err error) {
		if feed.SellerID > 0 {
			resp, m, err = c.SellerItems(ctx, feed.SellerID, activePerPage)
		} else {
			resp, m, err = c.FetchCatalogDetailed(ctx, query)
		}
		return m, err
	})
	now := time.Now().UTC()

	// Every client is resting, so nothing was sent and nothing was learned.
	var cooling *vinted.CoolingDownError
	if errors.As(err, &cooling) {
		return metrics, af.hold(cooling), err
	}

	var (
		newItems          int
		itemsFetched      int
		page1NewItems     int
		page1ItemsFetched int
		catchupPages      int
		matchesEmitted    int64
		mutedItems        int64
		statusLabel       string
		errText           string
		wait              time.Duration
		cooldownUntil     *time.Time
		topID             int64
		hasTopID          bool
	)

	if err == nil {
		statusLabel = "ok"
		page1ItemsFetched = len(resp.Items)
		itemsFetched = page1ItemsFetched
		if len(resp.Items) > 0 && resp.Items[0].ID > 0 {
			topID = resp.Items[0].ID
			hasTopID = true
		}

		collected := make([]vinted.Item, 0, len(resp.Items))
		for _, it := range resp.Items {
			if it.ID <= 0 || !seen.Mark(it.ID) {
				continue
			}
			page1NewItems++
			collected = append(collected, it)
		}
		newItems = page1NewItems

		// If page 1 is 100% unseen items after initial seeding, catch up using
		// pagination.time so rapid bursts or post-cache refreshes don't drop listings.
		maxCatchup := pacing.EffectiveMaxCatchupPages()
		if seededBefore && maxCatchup > 0 && page1ItemsFetched >= activePerPage && page1NewItems == page1ItemsFetched && resp.Pagination.Time > 0 {
			for page := 2; page <= 1+maxCatchup; page++ {
				if ctx.Err() != nil {
					break
				}
				catchupQuery := withPageAndTime(query, page, resp.Pagination.Time)
				pResp, pMetrics, pErr := pool.FetchOnSlot(ctx, slotIdx, catchupQuery, challengeCooldown)
				metrics.TokenRefreshes += pMetrics.TokenRefreshes
				if pErr != nil {
					if vinted.ClassifyBlock(pErr) != vinted.BlockNone {
						err = pErr
						metrics.StatusCode = pMetrics.StatusCode
					}
					break
				}
				catchupPages++
				metrics.ResponseBytes += pMetrics.ResponseBytes
				itemsFetched += len(pResp.Items)

				pageNew := 0
				for _, it := range pResp.Items {
					if it.ID <= 0 || !seen.Mark(it.ID) {
						continue
					}
					pageNew++
					collected = append(collected, it)
				}
				newItems += pageNew

				if pageNew < len(pResp.Items) || len(pResp.Items) < activePerPage {
					break
				}
			}
		}

		// Walk oldest-to-newest across all collected pages so alerts arrive in publication order.
		if emit && len(collected) > 0 {
			webBase := pool.WebBaseURL()
			mute := r.mute.Load()
			for i := len(collected) - 1; i >= 0; i-- {
				it := collected[i]
				if mute.Match(it) {
					mutedItems++
					continue
				}
				itemURL := it.AbsoluteURL(webBase)
				for _, rule := range feed.Rules {
					if rule.Match(it) {
						matchesEmitted++
						if r.emitter != nil {
							r.emitter.Emit(Event{
								Watch:       rule.Name,
								Market:      feed.Market.Code,
								Domain:      feed.Market.Domain,
								Item:        it,
								ItemURL:     itemURL,
								DetectedAt:  now,
								Notifiers:   rule.Notifiers,
								ResalePrice: rule.ResalePrice,
								Automation:  rule.Automation,
							})
						}
					}
				}
			}
		}
		if err == nil {
			wait = af.pacer.OnSuccess()
		}
	}

	blockKind := vinted.ClassifyBlock(err)
	if err != nil {
		errText = vinted.RedactError(err)
		slot, _ := pool.SlotStatus(slotIdx)
		// A proxy that failed is already resting on its own. When another can take over,
		// the feed keeps its pace and moves on.
		failover := pool.IsProxied() && slot.CooldownUntil != nil && pool.HealthyCount() > 0
		retryAfter := vinted.RetryAfterOf(err)
		statusLabel = failureLabel(blockKind, retryAfter)
		if failover {
			wait = 250 * time.Millisecond
		} else {
			wait = af.pacer.OnThrottle(retryAfter)
			var apiErr *vinted.APIError
			if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
				wait = max(wait, pacing.MaxInterval.Duration)
			}
			if slot.CooldownUntil != nil {
				wait = max(wait, slot.CooldownUntil.Sub(now))
			}
			if slot.CooldownUntil != nil || retryAfter > 0 {
				until := now.Add(wait)
				cooldownUntil = &until
			}
		}
		if ctx.Err() == nil {
			r.logPollFailure(feed, slot, blockKind, err, wait, failover)
		}
	}

	pacerSnap := af.pacer.Snapshot()
	dedupSize := seen.Len()
	endpoint := feed.endpoint(pool)
	effectiveCurrent := pacerSnap.Current
	proxiesTotal, proxiesHealthy := 0, 0
	if pool.IsProxied() {
		proxiesTotal = pool.Size()
		proxiesHealthy = pool.HealthyCount()
		if proxies.EffectiveScaleInterval() && proxiesHealthy > 1 {
			effectiveCurrent = scaleWaitForProxies(effectiveCurrent, proxiesHealthy, proxies.MinInterval.Duration)
		}
	}

	af.statusMu.Lock()
	if err == nil {
		if !af.blockedSince.IsZero() {
			r.logger.Info("feed recovered",
				"feed", feed.Key,
				"block_kind", string(af.status.LastBlockKind),
				"blocked_for", now.Sub(af.blockedSince).Round(time.Millisecond).String(),
			)
			af.blockedSince = time.Time{}
		}
		if !af.seeded {
			af.seeded = true
			af.lowChurnStreak = 0
			if hasTopID {
				af.lastTopID = topID
			}
			fresh := now
			af.status.LastFreshAt = &fresh
			af.status.CacheStreak = 0
		} else {
			if hasTopID && topID == af.lastTopID && page1NewItems == 0 {
				af.status.CacheStreak++
			} else {
				if hasTopID {
					af.lastTopID = topID
				}
				af.status.CacheStreak = 0
				fresh := now
				af.status.LastFreshAt = &fresh
			}
			if pacing.AdaptivePerPage {
				minAllowed := effectiveMinPerPage(pacing.MinPerPage, feed.PerPage)
				maxAllowed := min(feed.PerPage, config.MaxPerPage)
				if page1ItemsFetched >= activePerPage && page1NewItems*4 >= activePerPage*3 {
					af.lowChurnStreak = 0
					next := activePerPage * 2
					if next > maxAllowed {
						next = maxAllowed
					}
					af.activePerPage = next
				} else if page1NewItems*4 <= activePerPage {
					af.lowChurnStreak++
					stepDownAfter := pacing.StepDownAfter
					if stepDownAfter <= 0 {
						stepDownAfter = config.DefaultStepDownAfter
					}
					if af.lowChurnStreak >= stepDownAfter {
						af.lowChurnStreak = 0
						next := activePerPage / 2
						if next < minAllowed {
							next = minAllowed
						}
						af.activePerPage = next
					}
				} else {
					af.lowChurnStreak = 0
				}
			}
		}
	} else {
		af.lowChurnStreak = 0
	}

	if err == nil || metrics.StatusCode > 0 || metrics.Latency > 0 {
		if !af.hasAvgLatency {
			af.hasAvgLatency = true
			af.avgLatency = metrics.Latency
		} else {
			af.avgLatency = (af.avgLatency*4 + metrics.Latency) / 5
		}
	}

	af.status.Endpoint = endpoint
	af.status.Query = query
	af.status.ActivePerPage = af.activePerPage
	af.status.LastPollAt = &now
	af.status.LastStatus = statusLabel
	af.status.LastHTTPStatus = metrics.StatusCode
	af.status.LastError = errText
	af.status.LastLatencyMS = metrics.Latency.Milliseconds()
	af.status.AvgLatencyMS = af.avgLatency.Milliseconds()
	af.status.LastResponseBytes = metrics.ResponseBytes
	af.status.LastItemsFetched = itemsFetched
	af.status.LastNewItems = newItems
	af.status.CurrentIntervalMS = effectiveCurrent.Milliseconds()
	af.status.FloorIntervalMS = pacerSnap.Floor.Milliseconds()
	af.status.CeilingIntervalMS = pacerSnap.Ceiling.Milliseconds()
	af.status.OKStreak = pacerSnap.OKStreak
	af.status.PollCount++
	af.status.TokenRefreshesTotal += int64(metrics.TokenRefreshes)
	if blockKind != vinted.BlockNone {
		blockedAt := now
		af.status.LastBlockKind = blockKind
		af.status.LastBlockAt = &blockedAt
		af.status.BlocksTotal++
		if af.blockedSince.IsZero() {
			af.blockedSince = now
		}
	}
	af.status.CatchupPagesTotal += int64(catchupPages)
	af.status.DedupSize = dedupSize
	af.status.DedupCapacity = dedupCap
	af.status.MatchesTotal += matchesEmitted
	af.status.MutedTotal += mutedItems
	af.status.ProxiesTotal = proxiesTotal
	af.status.ProxiesHealthy = proxiesHealthy
	af.status.CooldownUntil = cooldownUntil
	af.statusMu.Unlock()

	return metrics, wait, err
}

// failureLabel maps a failed poll to the status shown on the dashboard.
func failureLabel(kind vinted.BlockKind, retryAfter time.Duration) string {
	switch {
	case kind.IsChallenge():
		return "challenge"
	case kind == vinted.BlockRateLimit || retryAfter > 0:
		return "throttled"
	default:
		return "error"
	}
}

func (r *Runner) logPollFailure(
	feed Feed,
	slot vinted.ProxySlotStatus,
	kind vinted.BlockKind,
	err error,
	wait time.Duration,
	failover bool,
) {
	attrs := []any{"feed", feed.Key, "market", feed.Market.Code, "proxy", slot.Label}
	msg := "poll failed; backing off"
	if kind != vinted.BlockNone {
		msg = "request blocked; pausing"
		attrs = append(attrs, "block_kind", string(kind), "blocks_in_a_row", slot.ConsecBlocks)
		if provider := vinted.ChallengeProvider(err); provider != "" {
			attrs = append(attrs, "provider", provider)
		}
	}
	if failover {
		msg = "proxy resting after a failure; using another"
	}
	if slot.CooldownUntil != nil {
		attrs = append(attrs, "cooldown_until", slot.CooldownUntil.Format(time.RFC3339))
	}
	r.logger.Warn(msg, append(attrs, "next_poll_in", wait.Round(time.Millisecond).String(), "error", vinted.RedactError(err))...)
}

// endpoint is the URL this feed polls, without its query.
func (f Feed) endpoint(pool *vinted.ClientPool) string {
	if f.SellerID > 0 {
		return pool.WebBaseURL() + vinted.SellerItemsPath(f.SellerID)
	}
	return pool.CatalogEndpoint()
}

// hold records that the feed is waiting for its clients to finish resting, and returns how
// long to wait. It leaves the poll counters alone because no request was sent.
func (af *activeFeed) hold(cooling *vinted.CoolingDownError) time.Duration {
	until := cooling.Until.UTC()
	af.statusMu.Lock()
	af.status.LastStatus = failureLabel(cooling.Kind, 0)
	if af.blockedSince.IsZero() { // Another feed in this market hit the block.
		af.status.LastError = cooling.Reason()
	}
	af.status.CooldownUntil = &until
	af.statusMu.Unlock()
	return max(time.Until(until), 50*time.Millisecond)
}

func (af *activeFeed) getPool() *vinted.ClientPool {
	af.poolMu.RLock()
	defer af.poolMu.RUnlock()
	return af.pool
}

func (af *activeFeed) setPool(pool *vinted.ClientPool) {
	af.poolMu.Lock()
	af.pool = pool
	af.poolMu.Unlock()

	endpoint := af.feedSnapshot().endpoint(pool)
	select {
	case af.wake <- struct{}{}:
	default:
	}

	af.statusMu.Lock()
	af.status.Endpoint = endpoint
	if pool.IsProxied() {
		af.status.ProxiesTotal = pool.Size()
		af.status.ProxiesHealthy = pool.HealthyCount()
	} else {
		af.status.ProxiesTotal = 0
		af.status.ProxiesHealthy = 0
	}
	af.statusMu.Unlock()
}

func (af *activeFeed) configuredPerPage() int {
	af.rulesMu.RLock()
	defer af.rulesMu.RUnlock()
	return af.feed.PerPage
}

func (af *activeFeed) feedSnapshot() Feed {
	af.rulesMu.RLock()
	defer af.rulesMu.RUnlock()
	return cloneFeed(af.feed)
}

func (af *activeFeed) updateFeed(f Feed) {
	af.rulesMu.Lock()
	af.feed = cloneFeed(f)
	af.rulesMu.Unlock()

	af.statusMu.Lock()
	af.status.Watches = watchNames(f.Rules)
	af.statusMu.Unlock()
}

func (af *activeFeed) statusSnapshot() FeedStatus {
	af.statusMu.RLock()
	defer af.statusMu.RUnlock()
	cp := af.status
	cp.Watches = slices.Clone(af.status.Watches)
	if af.status.LastPollAt != nil {
		t := *af.status.LastPollAt
		cp.LastPollAt = &t
	}
	if af.status.LastFreshAt != nil {
		t := *af.status.LastFreshAt
		cp.LastFreshAt = &t
	}
	if af.status.LastBlockAt != nil {
		t := *af.status.LastBlockAt
		cp.LastBlockAt = &t
	}
	if af.status.CooldownUntil != nil {
		t := *af.status.CooldownUntil
		cp.CooldownUntil = &t
	}
	return cp
}

func cloneFeed(f Feed) Feed {
	cp := f
	cp.Rules = slices.Clone(f.Rules)
	return cp
}

func watchNames(rules []matcher.Rule) []string {
	names := make([]string, len(rules))
	for i, r := range rules {
		names[i] = r.Name
	}
	return names
}

func effectiveMinPerPage(minPerPage, configured int) int {
	if minPerPage <= 0 {
		minPerPage = config.DefaultMinPerPage
	}
	if configured <= 0 {
		configured = config.DefaultPerPage
	}
	if minPerPage > configured {
		return configured
	}
	return minPerPage
}

func withPerPage(rawQuery string, perPage int) string {
	values, err := url.ParseQuery(rawQuery)
	if err != nil {
		return rawQuery
	}
	values.Set("per_page", strconv.Itoa(perPage))
	return values.Encode()
}

func withPageAndTime(rawQuery string, page int, snapTime int64) string {
	values, err := url.ParseQuery(rawQuery)
	if err != nil {
		return rawQuery
	}
	values.Set("page", strconv.Itoa(page))
	if snapTime > 0 {
		values.Set("time", strconv.FormatInt(snapTime, 10))
	}
	return values.Encode()
}

// withCacheBust rotates a non-exclusive sub-unit price bound so Vinted's ~120s
// server-side query cache returns live listings on every poll without excluding
// real items (all Vinted listing prices are >= 1.00 and quantized to 0.01).
func withCacheBust(rawQuery string, seq uint64) string {
	values, err := url.ParseQuery(rawQuery)
	if err != nil {
		return rawQuery
	}
	hasFrom := values.Get("price_from") != ""
	hasTo := values.Get("price_to") != ""
	switch {
	case !hasFrom:
		// 999 distinct slots (0.001..0.999), strictly below Vinted's 1.00 minimum in every currency.
		values.Set("price_from", fmt.Sprintf("0.%03d", (seq%999)+1))
	case !hasTo:
		// 999 distinct slots (9990001..9990999), safely above any real listing price.
		values.Set("price_to", strconv.FormatUint(9990001+(seq%999), 10))
	default:
		// Both bounds set: add 0.0001..0.0099 to price_to (strictly < next 0.01 step).
		if hi, err := strconv.ParseFloat(values.Get("price_to"), 64); err == nil {
			bumped := hi + 0.0001*float64((seq%99)+1)
			values.Set("price_to", fmt.Sprintf("%.4f", bumped))
		}
	}
	return values.Encode()
}

// scaleWaitForProxies divides the per-IP interval by the count of healthy proxies
// so each individual IP stays at pacing.interval while aggregate speed scales up.
func scaleWaitForProxies(base time.Duration, healthyProxies int, minFloor time.Duration) time.Duration {
	if healthyProxies <= 1 || base <= 0 {
		return base
	}
	if minFloor <= 0 {
		minFloor = config.DefaultProxyMinInterval
	}
	scaled := base / time.Duration(healthyProxies)
	if scaled < minFloor {
		if base < minFloor {
			return base
		}
		return minFloor
	}
	return scaled
}

// adjustWaitForElapsed subtracts successful poll duration from the next sleep
// so network RTT doesn't drift cadence slower, while keeping a safe minimum floor.
func adjustWaitForElapsed(target, elapsed time.Duration) time.Duration {
	if target <= 0 || elapsed <= 0 {
		return target
	}
	minFloor := 50 * time.Millisecond
	if half := target / 2; half < minFloor {
		minFloor = half
	}
	remaining := target - elapsed
	if remaining < minFloor {
		return minFloor
	}
	return remaining
}
