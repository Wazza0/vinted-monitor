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
}

// EstimatedProfit returns resale price minus the buyer's cost (item price plus Vinted's
// buyer protection fee when known, before postage). ok is false without a resale price.
func (ev Event) EstimatedProfit() (profit float64, ok bool) {
	if ev.ResalePrice == nil || *ev.ResalePrice <= 0 {
		return 0, false
	}
	cost, hasCost := ev.Item.TotalItemPrice.Float()
	if !hasCost || cost <= 0 {
		if cost, hasCost = ev.Item.Price.Float(); !hasCost {
			return 0, false
		}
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
	CooldownUntil     *time.Time `json:"cooldown_until,omitempty"`
}

type activeFeed struct {
	client *vinted.Client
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

	started bool
	runCtx  context.Context
	cancel  context.CancelFunc
	done    chan struct{}
}

// Runner coordinates one goroutine per consolidated upstream feed.
type Runner struct {
	logger  *slog.Logger
	emitter Emitter
	factory ClientFactory

	settingsMu        sync.RWMutex
	pacing            config.PacingConfig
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
	clients  map[string]*vinted.Client
}

// NewRunner validates markets, consolidates shareable feeds, and builds per-market clients.
func NewRunner(cfg *config.Config, emitter Emitter, logger *slog.Logger, factory ClientFactory) (*Runner, error) {
	if logger == nil {
		logger = slog.Default()
	}
	if factory == nil {
		userAgent := cfg.UserAgent
		timeout := cfg.RequestTimeout.Duration
		margin := cfg.RefreshMargin.Duration
		useEdge := cfg.APIHostMode == config.APIHostModeEdge
		sharedTransport := vinted.NewDefaultTransport()
		factory = func(m vinted.Market) (*vinted.Client, error) {
			return vinted.NewClient(vinted.ClientConfig{
				Market:        m,
				UserAgent:     userAgent,
				Timeout:       timeout,
				RefreshMargin: margin,
				UseEdge:       useEdge,
				Transport:     sharedTransport,
			})
		}
	}

	feeds, err := BuildFeeds(cfg.Watches)
	if err != nil {
		return nil, err
	}

	clients := make(map[string]*vinted.Client)
	for _, f := range feeds {
		if _, exists := clients[f.Market.Code]; exists {
			continue
		}
		client, err := factory(f.Market)
		if err != nil {
			return nil, fmt.Errorf("create client for %q: %w", f.Market.Code, err)
		}
		clients[f.Market.Code] = client
	}

	r := &Runner{
		logger:            logger,
		emitter:           emitter,
		factory:           factory,
		pacing:            cfg.Pacing,
		challengeCooldown: cfg.ChallengeCooldown.Duration,
		dedupCapacity:     cfg.DedupCapacity,
		emitInitial:       cfg.EmitInitial,
		order:             make([]string, 0, len(feeds)),
		active:            make(map[string]*activeFeed, len(feeds)),
		clients:           clients,
	}
	r.ReloadMute(cfg.Mute)

	for _, f := range feeds {
		r.order = append(r.order, f.Key)
		r.active[f.Key] = r.newActiveFeed(f, clients[f.Market.Code], cfg.Pacing, cfg.DedupCapacity)
	}
	return r, nil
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
				Key:     key,
				Market:  market,
				Query:   w.EncodeQuery(),
				PerPage: w.PerPage,
			}
			byKey[key] = feed
			order = append(order, key)
		} else if w.Mode == config.ModeBroad && w.PerPage > feed.PerPage {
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

	r.feedsMu.Lock()
	client, exists := r.clients[market.Code]
	if !exists {
		client, err = r.factory(market)
		if err != nil {
			r.feedsMu.Unlock()
			return nil, fmt.Errorf("create client for %q: %w", market.Code, err)
		}
		r.clients[market.Code] = client
	}
	r.feedsMu.Unlock()

	resp, metrics, err := client.FetchCatalogDetailed(ctx, encodedQuery)
	if err != nil {
		return &SearchResult{
			Market:   market,
			Endpoint: client.CatalogEndpoint(),
			Metrics:  metrics,
		}, err
	}
	return &SearchResult{
		Market:   market,
		Endpoint: client.CatalogEndpoint(),
		Response: resp,
		Metrics:  metrics,
	}, nil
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

	for _, f := range feeds {
		if _, exists := r.clients[f.Market.Code]; exists {
			continue
		}
		client, err := r.factory(f.Market)
		if err != nil {
			return fmt.Errorf("create client for %q: %w", f.Market.Code, err)
		}
		r.clients[f.Market.Code] = client
	}

	pacing, _, dedupCap, _ := r.snapshotSettings()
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
		af := r.newActiveFeed(f, r.clients[f.Market.Code], pacing, dedupCap)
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
		af.pacer.Update(
			pacing.Interval.Duration,
			pacing.MaxInterval.Duration,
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
	client *vinted.Client,
	pacing config.PacingConfig,
	dedupCap int,
) *activeFeed {
	pacer := NewPacer(
		pacing.Interval.Duration,
		pacing.MaxInterval.Duration,
		pacing.JitterRatio,
		pacing.StepDownAfter,
	)
	snap := pacer.Snapshot()
	return &activeFeed{
		client:        client,
		pacer:         pacer,
		feed:          cloneFeed(feed),
		activePerPage: feed.PerPage,
		cacheBustSeq:  uint64(time.Now().UnixNano() % 999),
		status: FeedStatus{
			Key:               feed.Key,
			Market:            feed.Market.Code,
			Endpoint:          client.CatalogEndpoint(),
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
		},
	}
}

func (r *Runner) snapshotSettings() (config.PacingConfig, time.Duration, int, bool) {
	r.settingsMu.RLock()
	defer r.settingsMu.RUnlock()
	return r.pacing, r.challengeCooldown, r.dedupCapacity, r.emitInitial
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

		pacing, challengeCooldown, currentDedupCap, _ := r.snapshotSettings()
		pollStart := time.Now()
		metrics, wait, err := r.pollOnce(ctx, af, seen, emit, pacing, currentDedupCap)
		if err == nil {
			emit = true // Always emit after the initial seeding cycle.
			wait = adjustWaitForElapsed(wait, time.Since(pollStart))
			r.logger.Debug("poll ok",
				"feed", initFeed.Key,
				"latency_ms", metrics.Latency.Milliseconds(),
				"next_wait_ms", wait.Milliseconds(),
			)
		} else {
			if ctx.Err() != nil {
				return
			}
			var chErr *vinted.ChallengeError
			var apiErr *vinted.APIError
			switch {
			case errors.As(err, &chErr):
				wait = challengeCooldown
				if wait > 0 {
					until := time.Now().UTC().Add(wait)
					af.setCooldownUntil(&until)
				}
				r.logger.Warn("verification challenge detected; cooling down feed",
					"feed", initFeed.Key,
					"status", chErr.StatusCode,
					"cooldown", wait.String(),
				)
			case errors.As(err, &apiErr):
				r.logger.Warn("poll throttled or failed; backing off",
					"feed", initFeed.Key,
					"status", apiErr.StatusCode,
					"backoff", wait.String(),
					"error", apiErr.Message,
				)
			default:
				r.logger.Warn("poll error; backing off",
					"feed", initFeed.Key,
					"backoff", wait.String(),
					"error", err.Error(),
				)
			}
		}

		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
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

	resp, metrics, err := af.client.FetchCatalogDetailed(ctx, query)
	now := time.Now().UTC()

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
				pResp, pMetrics, pErr := af.client.FetchCatalogDetailed(ctx, catchupQuery)
				if pErr != nil {
					var chErr *vinted.ChallengeError
					var apiErr *vinted.APIError
					if errors.As(pErr, &chErr) || (errors.As(pErr, &apiErr) && apiErr.StatusCode == http.StatusTooManyRequests) {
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
			webBase := af.client.WebBaseURL()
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

	if err != nil {
		errText = err.Error()
		var chErr *vinted.ChallengeError
		var apiErr *vinted.APIError
		switch {
		case errors.As(err, &chErr):
			statusLabel = "challenge"
		case errors.As(err, &apiErr):
			if apiErr.StatusCode == http.StatusTooManyRequests || apiErr.RetryAfter > 0 {
				statusLabel = "throttled"
			} else {
				statusLabel = "error"
			}
			wait = af.pacer.OnThrottle(apiErr.RetryAfter)
			if apiErr.StatusCode == http.StatusNotFound {
				wait = pacing.MaxInterval.Duration
			}
			if apiErr.RetryAfter > 0 && wait > 0 {
				until := now.Add(wait)
				cooldownUntil = &until
			}
		default:
			statusLabel = "error"
			wait = af.pacer.OnThrottle(0)
		}
	}

	pacerSnap := af.pacer.Snapshot()
	dedupSize := seen.Len()
	endpoint := af.client.CatalogEndpoint()

	af.statusMu.Lock()
	if err == nil {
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
	af.status.CurrentIntervalMS = pacerSnap.Current.Milliseconds()
	af.status.FloorIntervalMS = pacerSnap.Floor.Milliseconds()
	af.status.CeilingIntervalMS = pacerSnap.Ceiling.Milliseconds()
	af.status.OKStreak = pacerSnap.OKStreak
	af.status.PollCount++
	af.status.CatchupPagesTotal += int64(catchupPages)
	af.status.DedupSize = dedupSize
	af.status.DedupCapacity = dedupCap
	af.status.MatchesTotal += matchesEmitted
	af.status.MutedTotal += mutedItems
	af.status.CooldownUntil = cooldownUntil
	af.statusMu.Unlock()

	return metrics, wait, err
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

func (af *activeFeed) setCooldownUntil(until *time.Time) {
	af.statusMu.Lock()
	af.status.CooldownUntil = until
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
