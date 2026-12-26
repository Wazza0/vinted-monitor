package config

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Wazza0/vinted-monitor/internal/vinted"
)

const (
	DefaultUserAgent         = "vinted-monitor/1.0"
	DefaultAPIHostMode       = APIHostModeEdge
	DefaultDedupCapacity     = 10000
	DefaultPerPage           = 96
	MaxPerPage               = 96
	DefaultRequestTimeout    = 8 * time.Second
	DefaultRefreshMargin     = 5 * time.Minute
	DefaultChallengeCooldown = 5 * time.Minute
	DefaultInterval          = 2 * time.Second
	DefaultMaxInterval       = 60 * time.Second
	DefaultJitterRatio       = 0.15
	DefaultStepDownAfter     = 5
	DefaultMinPerPage        = 24
	DefaultMaxCatchupPages   = 2
	MaxCatchupPagesLimit     = 5
	DefaultQueueSize         = 256
	DefaultWebUIListen       = "127.0.0.1:8080"
	DefaultWebUIHistorySize  = 200
	DefaultProxyMinInterval  = 200 * time.Millisecond
	MaxProxyEntries          = 500
	MaxMuteEntries           = 500
	MinMuteKeywordLength     = 2
	DefaultSellerPerPage     = 20
	// MinSellerInterval is the fastest a seller watch polls. New stock from one seller is
	// rare, so checking a profile more often than this only adds load.
	MinSellerInterval = time.Minute
)

const (
	APIHostModeEdge   = "edge"
	APIHostModeMarket = "market"
)

const (
	ProxyModeDirect = "direct"
	ProxyModeProxy  = "proxy"
)

const (
	ModeBroad = "broad"
	ModeQuery = "query"
	// ModeSeller follows one member's profile, set by WatchConfig.SellerID.
	ModeSeller = "seller"
)

// Duration wraps time.Duration for clean JSON string decoding (e.g. "2s").
type Duration struct {
	time.Duration
}

func (d *Duration) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("duration must be a string: %w", err)
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", raw, err)
	}
	d.Duration = parsed
	return nil
}

func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(d.Duration.String())
}

// Config is the top-level monitor configuration.
type Config struct {
	UserAgent         string           `json:"user_agent"`
	APIHostMode       string           `json:"api_host_mode,omitempty"`
	EmitInitial       bool             `json:"emit_initial"`
	DedupCapacity     int              `json:"dedup_capacity"`
	RequestTimeout    Duration         `json:"request_timeout"`
	RefreshMargin     Duration         `json:"refresh_margin"`
	ChallengeCooldown Duration         `json:"challenge_cooldown"`
	Pacing            PacingConfig     `json:"pacing"`
	Proxies           ProxyConfig      `json:"proxies,omitzero"`
	Notifiers         []NotifierConfig `json:"notifiers"`
	Watches           []WatchConfig    `json:"watches"`
	Mute              MuteConfig       `json:"mute,omitzero"`
	WebUI             WebUIConfig      `json:"web_ui,omitempty"`
}

// ProxyConfig configures optional HTTP/HTTPS/SOCKS5 proxy routing and pooling.
type ProxyConfig struct {
	// Mode selects "direct" (non-proxy) or "proxy" (route via URLs/File/MarketURLs).
	// When unset, defaults to "proxy" if any proxy URLs/file are configured, else "direct".
	Mode string `json:"mode,omitempty"`
	// URLs is the default proxy pool applied to markets without a MarketURLs override.
	// Supports http://, https://, socks5://, socks5h://, and host:port[:user:pass] shorthand.
	URLs []string `json:"urls,omitempty"`
	// MarketURLs maps market codes (e.g. "uk", "fr", "us") to market-specific proxy pools,
	// enabling regional GeoIP routing alongside multi-proxy pacing.
	MarketURLs map[string][]string `json:"market_urls,omitempty"`
	// File optionally loads newline-separated proxies from a local text file (# comments ignored).
	File string `json:"file,omitempty"`
	// ScaleInterval divides the feed's poll interval by the number of healthy proxies so each
	// individual proxy stays at pacing.interval while aggregate feed cadence scales linearly.
	// Nil defaults to true when proxies are configured.
	ScaleInterval *bool `json:"scale_interval,omitempty"`
	// MinInterval is the aggregate floor when scaling interval across multiple proxies (default 200ms).
	MinInterval Duration `json:"min_interval,omitempty"`
}

// EffectiveMode returns "proxy" or "direct".
func (p ProxyConfig) EffectiveMode() string {
	switch strings.ToLower(strings.TrimSpace(p.Mode)) {
	case ProxyModeDirect:
		return ProxyModeDirect
	case ProxyModeProxy:
		return ProxyModeProxy
	}
	if len(p.URLs) > 0 || len(p.MarketURLs) > 0 || strings.TrimSpace(p.File) != "" {
		return ProxyModeProxy
	}
	return ProxyModeDirect
}

// EffectiveScaleInterval reports whether poll interval scales across healthy proxies (default true).
func (p ProxyConfig) EffectiveScaleInterval() bool {
	return p.ScaleInterval == nil || *p.ScaleInterval
}

// Normalize trims whitespace, normalizes market keys, and removes empty/duplicate entries.
func (p ProxyConfig) Normalize() ProxyConfig {
	cleanList := func(in []string) []string {
		if len(in) == 0 {
			return nil
		}
		out := make([]string, 0, len(in))
		seen := make(map[string]struct{}, len(in))
		for _, raw := range in {
			s := strings.TrimSpace(raw)
			if s == "" || strings.HasPrefix(s, "#") {
				continue
			}
			if _, dup := seen[s]; dup {
				continue
			}
			seen[s] = struct{}{}
			out = append(out, s)
		}
		if len(out) == 0 {
			return nil
		}
		return out
	}

	out := ProxyConfig{
		Mode:          strings.ToLower(strings.TrimSpace(p.Mode)),
		URLs:          cleanList(p.URLs),
		File:          strings.TrimSpace(p.File),
		ScaleInterval: p.ScaleInterval,
		MinInterval:   p.MinInterval,
	}
	if len(p.MarketURLs) > 0 {
		m := make(map[string][]string, len(p.MarketURLs))
		for k, list := range p.MarketURLs {
			mk := strings.ToLower(strings.TrimSpace(k))
			if mk == "" {
				continue
			}
			if cleaned := cleanList(list); len(cleaned) > 0 {
				m[mk] = cleaned
			}
		}
		if len(m) > 0 {
			out.MarketURLs = m
		}
	}
	return out
}

// ResolveForMarket returns the effective proxy URL list for a given market code.
// Returns nil when Mode is "direct" or no proxies are configured.
func (p ProxyConfig) ResolveForMarket(marketCode string) ([]string, error) {
	if p.EffectiveMode() == ProxyModeDirect {
		return nil, nil
	}
	code := strings.ToLower(strings.TrimSpace(marketCode))
	if list := p.MarketURLs[code]; len(list) > 0 {
		return slices.Clone(list), nil
	}
	var combined []string
	seen := make(map[string]struct{}, len(p.URLs))
	appendUnique := func(raw string) {
		s := strings.TrimSpace(raw)
		if s == "" || strings.HasPrefix(s, "#") {
			return
		}
		if _, dup := seen[s]; dup {
			return
		}
		seen[s] = struct{}{}
		combined = append(combined, s)
	}
	for _, raw := range p.URLs {
		appendUnique(raw)
	}
	if filePath := strings.TrimSpace(p.File); filePath != "" {
		rawBytes, err := os.ReadFile(filePath)
		if err != nil {
			return nil, fmt.Errorf("read proxy file %q: %w", filePath, err)
		}
		for _, line := range strings.Split(string(rawBytes), "\n") {
			appendUnique(line)
		}
	}
	return combined, nil
}

// Validate checks every configured proxy URL, market override key, file, and bounds.
func (p ProxyConfig) Validate() error {
	if p.Mode != "" && p.Mode != ProxyModeDirect && p.Mode != ProxyModeProxy {
		return fmt.Errorf("proxies.mode must be %q or %q, got %q", ProxyModeDirect, ProxyModeProxy, p.Mode)
	}
	if p.MinInterval.Duration > 0 && p.MinInterval.Duration < 50*time.Millisecond {
		return fmt.Errorf("proxies.min_interval must be >= 50ms, got %s", p.MinInterval.Duration)
	}
	total := 0
	checkList := func(label string, list []string) error {
		for _, raw := range list {
			total++
			if total > MaxProxyEntries {
				return fmt.Errorf("proxies: at most %d proxy entries are allowed", MaxProxyEntries)
			}
			if _, err := vinted.ParseProxyURL(raw); err != nil {
				return fmt.Errorf("%s: %w", label, err)
			}
		}
		return nil
	}
	if err := checkList("proxies.urls", p.URLs); err != nil {
		return err
	}
	if filePath := strings.TrimSpace(p.File); filePath != "" {
		rawBytes, err := os.ReadFile(filePath)
		if err != nil {
			return fmt.Errorf("proxies.file %q: %w", filePath, err)
		}
		var fileLines []string
		for _, line := range strings.Split(string(rawBytes), "\n") {
			s := strings.TrimSpace(line)
			if s == "" || strings.HasPrefix(s, "#") {
				continue
			}
			fileLines = append(fileLines, s)
		}
		if err := checkList("proxies.file", fileLines); err != nil {
			return err
		}
	}
	for mk, list := range p.MarketURLs {
		if _, err := vinted.LookupMarket(mk); err != nil {
			return fmt.Errorf("proxies.market_urls[%q]: %w", mk, err)
		}
		if err := checkList("proxies.market_urls["+mk+"]", list); err != nil {
			return err
		}
	}
	return nil
}

// MuteConfig hides sellers and keywords across every watch, before items reach
// the dashboard or any notifier.
type MuteConfig struct {
	Sellers  []string `json:"sellers,omitempty"`
	Keywords []string `json:"keywords,omitempty"`
}

// Normalize trims, lowercases, and dedupes entries (sellers may carry a leading "@").
func (m MuteConfig) Normalize() MuteConfig {
	clean := func(in []string, trimAt bool) []string {
		var out []string
		seen := make(map[string]struct{}, len(in))
		for _, raw := range in {
			v := strings.ToLower(strings.TrimSpace(raw))
			if trimAt {
				v = strings.TrimSpace(strings.TrimPrefix(v, "@"))
			}
			if _, dup := seen[v]; v == "" || dup {
				continue
			}
			seen[v] = struct{}{}
			out = append(out, v)
		}
		return out
	}
	return MuteConfig{Sellers: clean(m.Sellers, true), Keywords: clean(m.Keywords, false)}
}

// Validate bounds the mute list and rejects keywords short enough to hide nearly everything.
func (m MuteConfig) Validate() error {
	if len(m.Sellers) > MaxMuteEntries || len(m.Keywords) > MaxMuteEntries {
		return fmt.Errorf("mute: at most %d sellers and %d keywords are allowed", MaxMuteEntries, MaxMuteEntries)
	}
	for _, kw := range m.Keywords {
		if utf8.RuneCountInString(strings.TrimSpace(kw)) < MinMuteKeywordLength {
			return fmt.Errorf("mute: keyword %q must be at least %d characters", kw, MinMuteKeywordLength)
		}
	}
	return nil
}

// WebUIConfig controls the optional local web dashboard and API server.
type WebUIConfig struct {
	Enabled     bool   `json:"enabled"`
	Listen      string `json:"listen,omitempty"`
	HistorySize int    `json:"history_size,omitempty"`
	DataPath    string `json:"data_path,omitempty"`
}

// PacingConfig controls adaptive AIMD rate pacing per feed.
type PacingConfig struct {
	Interval        Duration `json:"interval"`
	MaxInterval     Duration `json:"max_interval"`
	JitterRatio     float64  `json:"jitter_ratio"`
	StepDownAfter   int      `json:"step_down_after"`
	AdaptivePerPage bool     `json:"adaptive_per_page,omitempty"`
	MinPerPage      int      `json:"min_per_page,omitempty"`
	// MaxCatchupPages caps extra aligned pages (page=2..N&time=<pagination.time>)
	// fetched immediately when page 1 is 100% unseen items. Nil defaults to 2; 0 disables.
	MaxCatchupPages *int `json:"max_catchup_pages,omitempty"`
	// CacheBust rotates a non-exclusive sub-unit price query bound (e.g. price_from=0.001..0.999)
	// on each poll to bypass Vinted's ~120s server-side query cache. Nil defaults to true.
	CacheBust *bool `json:"cache_bust,omitempty"`
}

// EffectiveCacheBust reports whether per-poll query cache-busting is enabled (defaults to true).
func (p PacingConfig) EffectiveCacheBust() bool {
	return p.CacheBust == nil || *p.CacheBust
}

// EffectiveMaxCatchupPages returns the configured catch-up page limit, defaulting to DefaultMaxCatchupPages.
func (p PacingConfig) EffectiveMaxCatchupPages() int {
	if p.MaxCatchupPages == nil {
		return DefaultMaxCatchupPages
	}
	if *p.MaxCatchupPages < 0 {
		return 0
	}
	if *p.MaxCatchupPages > MaxCatchupPagesLimit {
		return MaxCatchupPagesLimit
	}
	return *p.MaxCatchupPages
}

// NotifierConfig defines one output sink.
type NotifierConfig struct {
	Name        string   `json:"name"`
	Type        string   `json:"type"`
	Enabled     *bool    `json:"enabled,omitempty"`
	Format      string   `json:"format,omitempty"`
	URL         string   `json:"url,omitempty"`
	URLEnv      string   `json:"url_env,omitempty"`
	BotToken    string   `json:"bot_token,omitempty"`
	BotTokenEnv string   `json:"bot_token_env,omitempty"`
	ChatID      string   `json:"chat_id,omitempty"`
	ThreadID    string   `json:"thread_id,omitempty"`
	APIBaseURL  string   `json:"api_base_url,omitempty"`
	Timeout     Duration `json:"timeout,omitempty"`
}

// IsEnabled reports whether the notifier is active (defaults to true when unset).
func (n NotifierConfig) IsEnabled() bool {
	return n.Enabled == nil || *n.Enabled
}

// QueryConfig maps directly to /svc-catalogue/items query parameters.
type QueryConfig struct {
	SearchText string   `json:"search_text,omitempty"`
	PriceFrom  *float64 `json:"price_from,omitempty"`
	PriceTo    *float64 `json:"price_to,omitempty"`
	Currency   string   `json:"currency,omitempty"`
	// AttributeIDs encode as attribute_ids[<key>]=id1,id2 (brand, catalog, size, status, ...).
	AttributeIDs map[string][]int `json:"attribute_ids,omitempty"`
}

// WatchConfig defines a single monitored rule.
// Watches with mode="broad" share one feed per market and filter locally in memory.
type WatchConfig struct {
	Name            string      `json:"name"`
	Market          string      `json:"market"`
	Enabled         *bool       `json:"enabled,omitempty"`
	Mode            string      `json:"mode,omitempty"`
	PerPage         int         `json:"per_page,omitempty"`
	Query           QueryConfig `json:"query,omitempty"`
	IncludeAll      []string    `json:"include_all,omitempty"`
	IncludeAny      []string    `json:"include_any,omitempty"`
	Exclude         []string    `json:"exclude,omitempty"`
	Brands          []string    `json:"brands,omitempty"`
	MinPrice        *float64    `json:"min_price,omitempty"`
	MaxPrice        *float64    `json:"max_price,omitempty"`
	Currency        string      `json:"currency,omitempty"`
	ExcludePromoted bool        `json:"exclude_promoted,omitempty"`
	// ResalePrice is what a typical match resells for. It never filters items; it
	// lets the dashboard and alerts show estimated profit on every match.
	ResalePrice *float64 `json:"resale_price,omitempty"`
	Notifiers   []string `json:"notifiers,omitempty"`
	// SellerID is the Vinted member that a "seller" watch follows.
	SellerID int64 `json:"seller_id,omitempty"`
	// AutoSaveDeal adds matches to the hub's deals when their estimated profit reaches
	// AutoSaveMinProfit, which defaults to zero.
	AutoSaveDeal      bool     `json:"auto_save_deal,omitempty"`
	AutoSaveMinProfit *float64 `json:"auto_save_min_profit,omitempty"`
	// AutoQueueOffer drafts an offer in the hub's action queue when the offer price would
	// reach the same profit. Drafts wait for the user and are never sent automatically.
	AutoQueueOffer bool `json:"auto_queue_offer,omitempty"`
}

// Automation is the part of a watch that acts on its matches inside the hub.
type Automation struct {
	SaveDeal   bool
	QueueOffer bool
	MinProfit  float64
}

// Automation returns the watch's hub rules with defaults applied.
func (w WatchConfig) Automation() Automation {
	a := Automation{SaveDeal: w.AutoSaveDeal, QueueOffer: w.AutoQueueOffer}
	if w.AutoSaveMinProfit != nil {
		a.MinProfit = *w.AutoSaveMinProfit
	}
	return a
}

// IsEnabled reports whether the watch is active (defaults to true when unset).
func (w WatchConfig) IsEnabled() bool {
	return w.Enabled == nil || *w.Enabled
}

// Load reads, applies defaults to, and validates a JSON config file.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %q: %w", path, err)
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("parse config %q: %w", path, err)
	}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// ApplyDefaults fills unset fields with safe defaults.
func (c *Config) ApplyDefaults() {
	if c.UserAgent == "" {
		c.UserAgent = DefaultUserAgent
	}
	c.APIHostMode = strings.ToLower(strings.TrimSpace(c.APIHostMode))
	if c.APIHostMode == "" {
		c.APIHostMode = DefaultAPIHostMode
	}
	if c.DedupCapacity <= 0 {
		c.DedupCapacity = DefaultDedupCapacity
	}
	if c.RequestTimeout.Duration <= 0 {
		c.RequestTimeout.Duration = DefaultRequestTimeout
	}
	if c.RefreshMargin.Duration <= 0 {
		c.RefreshMargin.Duration = DefaultRefreshMargin
	}
	if c.ChallengeCooldown.Duration <= 0 {
		c.ChallengeCooldown.Duration = DefaultChallengeCooldown
	}
	if c.Pacing.Interval.Duration <= 0 {
		c.Pacing.Interval.Duration = DefaultInterval
	}
	if c.Pacing.MaxInterval.Duration <= 0 {
		c.Pacing.MaxInterval.Duration = DefaultMaxInterval
	}
	if c.Pacing.MaxInterval.Duration < c.Pacing.Interval.Duration {
		c.Pacing.MaxInterval.Duration = c.Pacing.Interval.Duration
	}
	if c.Pacing.StepDownAfter <= 0 {
		c.Pacing.StepDownAfter = DefaultStepDownAfter
	}
	if c.Pacing.MinPerPage <= 0 {
		c.Pacing.MinPerPage = DefaultMinPerPage
	}
	if c.Pacing.MinPerPage > MaxPerPage {
		c.Pacing.MinPerPage = MaxPerPage
	}
	if c.Pacing.MaxCatchupPages == nil {
		v := DefaultMaxCatchupPages
		c.Pacing.MaxCatchupPages = &v
	}
	if c.Pacing.CacheBust == nil {
		v := true
		c.Pacing.CacheBust = &v
	}
	c.WebUI.Listen = strings.TrimSpace(c.WebUI.Listen)
	if c.WebUI.Listen == "" {
		c.WebUI.Listen = DefaultWebUIListen
	}
	if c.WebUI.HistorySize <= 0 {
		c.WebUI.HistorySize = DefaultWebUIHistorySize
	}
	c.WebUI.DataPath = strings.TrimSpace(c.WebUI.DataPath)
	if len(c.Notifiers) == 0 {
		c.Notifiers = []NotifierConfig{{Name: "console", Type: "stdout", Format: "text"}}
	}
	for i := range c.Notifiers {
		if c.Notifiers[i].Timeout.Duration <= 0 {
			c.Notifiers[i].Timeout.Duration = DefaultRequestTimeout
		}
		if c.Notifiers[i].Type == "stdout" && c.Notifiers[i].Format == "" {
			c.Notifiers[i].Format = "text"
		}
	}
	for i := range c.Watches {
		c.Watches[i].Market = strings.ToLower(strings.TrimSpace(c.Watches[i].Market))
		if c.Watches[i].Market == "" {
			c.Watches[i].Market = "uk"
		}
		c.Watches[i].Mode = strings.ToLower(strings.TrimSpace(c.Watches[i].Mode))
		if c.Watches[i].Mode == "" {
			c.Watches[i].Mode = ModeBroad
			if c.Watches[i].SellerID > 0 {
				c.Watches[i].Mode = ModeSeller
			}
		}
		if c.Watches[i].PerPage <= 0 {
			c.Watches[i].PerPage = DefaultPerPage
			if c.Watches[i].Mode == ModeSeller {
				c.Watches[i].PerPage = DefaultSellerPerPage
			}
		}
		if c.Watches[i].PerPage > MaxPerPage {
			c.Watches[i].PerPage = MaxPerPage
		}
		c.Watches[i].Currency = strings.ToUpper(strings.TrimSpace(c.Watches[i].Currency))
		c.Watches[i].Query.Currency = strings.ToUpper(strings.TrimSpace(c.Watches[i].Query.Currency))
	}
	c.Mute = c.Mute.Normalize()
	c.Proxies = c.Proxies.Normalize()
	if c.Proxies.Mode == "" {
		c.Proxies.Mode = c.Proxies.EffectiveMode()
	}
	if c.Proxies.MinInterval.Duration <= 0 {
		c.Proxies.MinInterval.Duration = DefaultProxyMinInterval
	}
	if c.Proxies.ScaleInterval == nil {
		v := true
		c.Proxies.ScaleInterval = &v
	}
}

// Validate checks config invariants and returns the first error found.
func (c *Config) Validate() error {
	if c.APIHostMode != "" && c.APIHostMode != APIHostModeEdge && c.APIHostMode != APIHostModeMarket {
		return fmt.Errorf("api_host_mode must be %q or %q, got %q", APIHostModeEdge, APIHostModeMarket, c.APIHostMode)
	}
	if c.Pacing.JitterRatio < 0 || c.Pacing.JitterRatio > 0.5 {
		return fmt.Errorf("pacing.jitter_ratio must be in [0, 0.5], got %v", c.Pacing.JitterRatio)
	}
	if c.Pacing.MinPerPage < 1 || c.Pacing.MinPerPage > MaxPerPage {
		return fmt.Errorf("pacing.min_per_page must be in [1, %d], got %d", MaxPerPage, c.Pacing.MinPerPage)
	}
	if c.Pacing.MaxCatchupPages != nil && (*c.Pacing.MaxCatchupPages < 0 || *c.Pacing.MaxCatchupPages > MaxCatchupPagesLimit) {
		return fmt.Errorf("pacing.max_catchup_pages must be in [0, %d], got %d", MaxCatchupPagesLimit, *c.Pacing.MaxCatchupPages)
	}
	if c.WebUI.Enabled {
		_, port, err := net.SplitHostPort(c.WebUI.Listen)
		if err != nil || port == "" {
			return fmt.Errorf("web_ui.listen must be a valid host:port address, got %q", c.WebUI.Listen)
		}
	}
	notifierNames := make(map[string]struct{}, len(c.Notifiers))
	for i, n := range c.Notifiers {
		if n.Name == "" {
			return fmt.Errorf("notifiers[%d]: name is required", i)
		}
		if _, dup := notifierNames[n.Name]; dup {
			return fmt.Errorf("notifiers[%d]: duplicate name %q", i, n.Name)
		}
		notifierNames[n.Name] = struct{}{}
		if err := n.Validate(); err != nil {
			return err
		}
	}
	if len(c.Watches) == 0 {
		return fmt.Errorf("at least one watch is required")
	}
	watchNames := make(map[string]struct{}, len(c.Watches))
	for i, w := range c.Watches {
		if w.Name == "" {
			return fmt.Errorf("watches[%d]: name is required", i)
		}
		if _, dup := watchNames[w.Name]; dup {
			return fmt.Errorf("watches[%d]: duplicate name %q", i, w.Name)
		}
		watchNames[w.Name] = struct{}{}
		if w.Mode != ModeBroad && w.Mode != ModeQuery && w.Mode != ModeSeller {
			return fmt.Errorf("watch %q: mode must be %q, %q or %q", w.Name, ModeBroad, ModeQuery, ModeSeller)
		}
		if (w.Mode == ModeSeller) != (w.SellerID > 0) {
			return fmt.Errorf("watch %q: seller_id and mode %q go together", w.Name, ModeSeller)
		}
		if w.MinPrice != nil && w.MaxPrice != nil && *w.MinPrice > *w.MaxPrice {
			return fmt.Errorf("watch %q: min_price cannot exceed max_price", w.Name)
		}
		if w.Query.PriceFrom != nil && w.Query.PriceTo != nil && *w.Query.PriceFrom > *w.Query.PriceTo {
			return fmt.Errorf("watch %q: query.price_from cannot exceed query.price_to", w.Name)
		}
		if p := w.ResalePrice; p != nil && (math.IsNaN(*p) || math.IsInf(*p, 0) || *p < 0) {
			return fmt.Errorf("watch %q: resale_price must be zero or more", w.Name)
		}
		if p := w.AutoSaveMinProfit; p != nil && (math.IsNaN(*p) || math.IsInf(*p, 0) || *p < 0) {
			return fmt.Errorf("watch %q: auto_save_min_profit must be zero or more", w.Name)
		}
		if (w.AutoSaveDeal || w.AutoQueueOffer) && (w.ResalePrice == nil || *w.ResalePrice <= 0) {
			return fmt.Errorf("watch %q: auto_save_deal and auto_queue_offer need a resale_price to estimate profit", w.Name)
		}
		for _, target := range w.Notifiers {
			if _, ok := notifierNames[target]; !ok {
				return fmt.Errorf("watch %q: unknown notifier %q", w.Name, target)
			}
		}
	}
	if err := c.Mute.Validate(); err != nil {
		return err
	}
	return c.Proxies.Validate()
}

// ResolvedURL returns URL directly or reads it from the configured env var.
func (n NotifierConfig) ResolvedURL() string {
	if n.URL != "" {
		return n.URL
	}
	if n.URLEnv != "" {
		return strings.TrimSpace(os.Getenv(n.URLEnv))
	}
	return ""
}

// ResolvedBotToken returns BotToken directly or reads it from the configured env var.
func (n NotifierConfig) ResolvedBotToken() string {
	if n.BotToken != "" {
		return n.BotToken
	}
	if n.BotTokenEnv != "" {
		return strings.TrimSpace(os.Getenv(n.BotTokenEnv))
	}
	return ""
}

// Validate checks a single notifier's type-specific configuration.
func (n NotifierConfig) Validate() error {
	label := n.Name
	if label == "" {
		label = n.Type
	}
	switch n.Type {
	case "stdout":
		if n.Format != "text" && n.Format != "json" {
			return fmt.Errorf("notifier %q: format must be text or json", label)
		}
	case "discord", "webhook", "slack":
		if n.ResolvedURL() == "" {
			return fmt.Errorf("notifier %q: url or url_env must resolve to a non-empty URL", label)
		}
	case "telegram":
		if strings.TrimSpace(n.ChatID) == "" {
			return fmt.Errorf("notifier %q: chat_id is required for telegram", label)
		}
		if n.ResolvedBotToken() == "" && n.ResolvedURL() == "" {
			return fmt.Errorf("notifier %q: bot_token/bot_token_env or url/url_env is required for telegram", label)
		}
		if thread := strings.TrimSpace(n.ThreadID); thread != "" {
			id, err := strconv.ParseInt(thread, 10, 64)
			if err != nil || id <= 0 {
				return fmt.Errorf("notifier %q: thread_id must be a positive integer", label)
			}
		}
	default:
		return fmt.Errorf("notifier %q: unsupported type %q", label, n.Type)
	}
	return nil
}

// CloneNotifier returns a copy of n with any pointer fields deep-copied.
func CloneNotifier(n NotifierConfig) NotifierConfig {
	cp := n
	if n.Enabled != nil {
		b := *n.Enabled
		cp.Enabled = &b
	}
	return cp
}

// Clone returns a deep copy of Config so callers can mutate without aliasing slices or maps.
func (c *Config) Clone() *Config {
	if c == nil {
		return nil
	}
	cp := *c
	if c.Pacing.MaxCatchupPages != nil {
		v := *c.Pacing.MaxCatchupPages
		cp.Pacing.MaxCatchupPages = &v
	}
	if c.Pacing.CacheBust != nil {
		v := *c.Pacing.CacheBust
		cp.Pacing.CacheBust = &v
	}
	cp.Mute.Sellers = slices.Clone(c.Mute.Sellers)
	cp.Mute.Keywords = slices.Clone(c.Mute.Keywords)
	cp.Proxies.URLs = slices.Clone(c.Proxies.URLs)
	if c.Proxies.ScaleInterval != nil {
		v := *c.Proxies.ScaleInterval
		cp.Proxies.ScaleInterval = &v
	}
	if c.Proxies.MarketURLs != nil {
		cp.Proxies.MarketURLs = maps.Clone(c.Proxies.MarketURLs)
		for k, list := range cp.Proxies.MarketURLs {
			cp.Proxies.MarketURLs[k] = slices.Clone(list)
		}
	}
	if c.Notifiers != nil {
		cp.Notifiers = make([]NotifierConfig, len(c.Notifiers))
		for i, n := range c.Notifiers {
			cp.Notifiers[i] = CloneNotifier(n)
		}
	}
	if c.Watches != nil {
		cp.Watches = make([]WatchConfig, len(c.Watches))
		for i, w := range c.Watches {
			wc := w
			if w.Enabled != nil {
				b := *w.Enabled
				wc.Enabled = &b
			}
			wc.IncludeAll = slices.Clone(w.IncludeAll)
			wc.IncludeAny = slices.Clone(w.IncludeAny)
			wc.Exclude = slices.Clone(w.Exclude)
			wc.Brands = slices.Clone(w.Brands)
			wc.Notifiers = slices.Clone(w.Notifiers)
			if w.MinPrice != nil {
				v := *w.MinPrice
				wc.MinPrice = &v
			}
			if w.MaxPrice != nil {
				v := *w.MaxPrice
				wc.MaxPrice = &v
			}
			if w.ResalePrice != nil {
				v := *w.ResalePrice
				wc.ResalePrice = &v
			}
			if w.AutoSaveMinProfit != nil {
				v := *w.AutoSaveMinProfit
				wc.AutoSaveMinProfit = &v
			}
			if w.Query.PriceFrom != nil {
				v := *w.Query.PriceFrom
				wc.Query.PriceFrom = &v
			}
			if w.Query.PriceTo != nil {
				v := *w.Query.PriceTo
				wc.Query.PriceTo = &v
			}
			if w.Query.AttributeIDs != nil {
				wc.Query.AttributeIDs = maps.Clone(w.Query.AttributeIDs)
				for k, ids := range wc.Query.AttributeIDs {
					wc.Query.AttributeIDs[k] = slices.Clone(ids)
				}
			}
			cp.Watches[i] = wc
		}
	}
	return &cp
}

var catalogQueryParamToAttr = map[string]string{
	"brand_ids[]":    "brand",
	"brand_ids":      "brand",
	"brand_id":       "brand",
	"catalog[]":      "catalog",
	"catalog_ids[]":  "catalog",
	"catalog_ids":    "catalog",
	"catalog_id":     "catalog",
	"size_ids[]":     "size",
	"size_ids":       "size",
	"size_id":        "size",
	"status_ids[]":   "status",
	"status_ids":     "status",
	"status_id":      "status",
	"color_ids[]":    "color",
	"color_ids":      "color",
	"color_id":       "color",
	"material_ids[]": "material",
	"material_ids":   "material",
	"material_id":    "material",
}

// ParseCatalogURL converts a Vinted catalog or member profile URL into a WatchConfig.
func ParseCatalogURL(rawURL string) (WatchConfig, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return WatchConfig{}, fmt.Errorf("catalog URL is empty")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return WatchConfig{}, fmt.Errorf("invalid catalog URL: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return WatchConfig{}, fmt.Errorf("catalog URL must use http or https")
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if !strings.Contains(host, ".") {
		return WatchConfig{}, fmt.Errorf("catalog URL host %q must be a full Vinted domain", host)
	}
	market, err := vinted.LookupMarket(host)
	if err != nil {
		return WatchConfig{}, fmt.Errorf("unsupported Vinted domain %q: %w", host, err)
	}

	params := u.Query()
	cleanPath := strings.TrimSpace(u.Path)
	if member, ok := strings.CutPrefix(cleanPath, "/member/"); ok {
		return sellerWatch(market, member)
	}
	isCatalogPath := cleanPath == "/catalog" || strings.HasPrefix(cleanPath, "/catalog/")
	isRootWithQuery := (cleanPath == "" || cleanPath == "/") && len(params) > 0
	if !isCatalogPath && !isRootWithQuery {
		return WatchConfig{}, fmt.Errorf("URL path %q is not a Vinted catalog page", u.Path)
	}

	var q QueryConfig
	attrSets := make(map[string][]int)

	var catalogSlug string
	if strings.HasPrefix(cleanPath, "/catalog/") {
		segments := strings.Split(strings.TrimPrefix(cleanPath, "/catalog/"), "/")
		for i := len(segments) - 1; i >= 0; i-- {
			seg := strings.TrimSpace(segments[i])
			if seg == "" {
				continue
			}
			if id, slug, ok := extractLeadingCatalogID(seg); ok {
				attrSets["catalog"] = append(attrSets["catalog"], id)
				catalogSlug = slug
				break
			}
		}
	}

	for key, vals := range params {
		switch key {
		case "search_text":
			if v := firstNonEmptyTrimmed(vals); v != "" {
				q.SearchText = v
			}
		case "price_from":
			if v := firstNonEmptyTrimmed(vals); v != "" {
				f, err := strconv.ParseFloat(v, 64)
				if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
					return WatchConfig{}, fmt.Errorf("invalid price_from %q", v)
				}
				q.PriceFrom = &f
			}
		case "price_to":
			if v := firstNonEmptyTrimmed(vals); v != "" {
				f, err := strconv.ParseFloat(v, 64)
				if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
					return WatchConfig{}, fmt.Errorf("invalid price_to %q", v)
				}
				q.PriceTo = &f
			}
		case "currency":
			if v := firstNonEmptyTrimmed(vals); v != "" {
				q.Currency = strings.ToUpper(v)
			}
		default:
			attrKey := catalogQueryParamToAttr[key]
			if attrKey == "" && strings.HasPrefix(key, "attribute_ids[") && strings.HasSuffix(key, "]") {
				attrKey = strings.ToLower(strings.TrimSpace(key[len("attribute_ids[") : len(key)-1]))
			}
			if attrKey == "" {
				continue
			}
			ids, err := parseAttributeIDList(vals)
			if err != nil {
				return WatchConfig{}, fmt.Errorf("invalid %s: %w", key, err)
			}
			if len(ids) > 0 {
				attrSets[attrKey] = append(attrSets[attrKey], ids...)
			}
		}
	}

	if q.PriceFrom != nil && q.PriceTo != nil && *q.PriceFrom > *q.PriceTo {
		return WatchConfig{}, fmt.Errorf("price_from (%v) cannot exceed price_to (%v)", *q.PriceFrom, *q.PriceTo)
	}

	if len(attrSets) > 0 {
		q.AttributeIDs = make(map[string][]int, len(attrSets))
		for k, ids := range attrSets {
			slices.Sort(ids)
			ids = slices.Compact(ids)
			if len(ids) > 0 {
				q.AttributeIDs[k] = ids
			}
		}
		if len(q.AttributeIDs) == 0 {
			q.AttributeIDs = nil
		}
	}

	mode := ModeBroad
	if q.SearchText != "" || q.PriceFrom != nil || q.PriceTo != nil || q.Currency != "" || len(q.AttributeIDs) > 0 {
		mode = ModeQuery
	} else {
		q = QueryConfig{}
	}

	namePart := "import"
	if slug := slugifyWatchName(q.SearchText); slug != "" {
		namePart = slug
	} else if slug := slugifyWatchName(catalogSlug); slug != "" {
		namePart = slug
	}

	enabled := true
	return WatchConfig{
		Name:    market.Code + "-" + namePart,
		Market:  market.Code,
		Enabled: &enabled,
		Mode:    mode,
		PerPage: DefaultPerPage,
		Query:   q,
	}, nil
}

// sellerWatch builds a watch from the "<id>-<login>" part of a member profile URL.
func sellerWatch(market vinted.Market, member string) (WatchConfig, error) {
	member, _, _ = strings.Cut(member, "/")
	id, login, ok := extractLeadingCatalogID(member)
	if !ok {
		return WatchConfig{}, fmt.Errorf("member URL must look like /member/<id>-<name>")
	}
	name := slugifyWatchName(login)
	if name == "" {
		name = strconv.Itoa(id)
	}
	enabled := true
	return WatchConfig{
		Name:     market.Code + "-seller-" + name,
		Market:   market.Code,
		Enabled:  &enabled,
		Mode:     ModeSeller,
		SellerID: int64(id),
		PerPage:  DefaultSellerPerPage,
	}, nil
}

func extractLeadingCatalogID(segment string) (int, string, bool) {
	i := 0
	for i < len(segment) && segment[i] >= '0' && segment[i] <= '9' {
		i++
	}
	if i == 0 {
		return 0, "", false
	}
	if i < len(segment) && segment[i] != '-' {
		return 0, "", false
	}
	id, err := strconv.Atoi(segment[:i])
	if err != nil || id <= 0 {
		return 0, "", false
	}
	slug := ""
	if i < len(segment) && segment[i] == '-' {
		slug = segment[i+1:]
	}
	return id, slug, true
}

func firstNonEmptyTrimmed(vals []string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func parseAttributeIDList(vals []string) ([]int, error) {
	var ids []int
	for _, raw := range vals {
		for _, part := range strings.Split(raw, ",") {
			tok := strings.TrimSpace(part)
			if tok == "" {
				continue
			}
			id, err := strconv.Atoi(tok)
			if err != nil || id <= 0 {
				return nil, fmt.Errorf("expected positive integer ID, got %q", tok)
			}
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func slugifyWatchName(s string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		isAlnum := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
		if isAlnum {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash && b.Len() > 0 {
			b.WriteByte('-')
			lastDash = true
		}
		if b.Len() >= 36 {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

// EncodeQuery builds canonical query parameters for /svc-catalogue/items.
// Broad watches omit query filters so they can safely share one feed.
func (w WatchConfig) EncodeQuery() string {
	values := url.Values{}
	values.Set("page", "1")
	values.Set("per_page", strconv.Itoa(w.PerPage))
	values.Set("order", "newest_first")

	if w.Mode == ModeQuery {
		if s := strings.TrimSpace(w.Query.SearchText); s != "" {
			values.Set("search_text", s)
		}
		if w.Query.PriceFrom != nil {
			values.Set("price_from", strconv.FormatFloat(*w.Query.PriceFrom, 'f', -1, 64))
		}
		if w.Query.PriceTo != nil {
			values.Set("price_to", strconv.FormatFloat(*w.Query.PriceTo, 'f', -1, 64))
		}
		if w.Query.Currency != "" {
			values.Set("currency", w.Query.Currency)
		}
		for key, ids := range w.Query.AttributeIDs {
			cleanKey := strings.TrimSpace(key)
			if cleanKey == "" || len(ids) == 0 {
				continue
			}
			sorted := slices.Clone(ids)
			slices.Sort(sorted)
			parts := make([]string, len(sorted))
			for i, id := range sorted {
				parts[i] = strconv.Itoa(id)
			}
			values.Set("attribute_ids["+cleanKey+"]", strings.Join(parts, ","))
		}
	}

	return values.Encode()
}

// FeedKey identifies a shareable upstream catalog feed across watches.
func (w WatchConfig) FeedKey() string {
	if w.Mode == ModeSeller {
		return w.Market + "|seller|" + strconv.FormatInt(w.SellerID, 10)
	}
	return w.Market + "|" + w.EncodeQuery()
}
