package webui

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Wazza0/vinted-monitor/internal/config"
	"github.com/Wazza0/vinted-monitor/internal/hub"
	"github.com/Wazza0/vinted-monitor/internal/monitor"
	"github.com/Wazza0/vinted-monitor/internal/vinted"
)

const (
	maxJSONBodyBytes = 1 << 20 // 1 MiB
	sseKeepalive     = 25 * time.Second
)

//go:embed assets/*
var embeddedAssets embed.FS

// RunnerController exposes the live monitor controls required by the Web UI.
type RunnerController interface {
	ReloadWatches(watches []config.WatchConfig) error
	ReloadPacing(pacing config.PacingConfig, challengeCooldown time.Duration)
	Status() []monitor.FeedStatus
}

// NotifierController exposes the live notifier controls required by the Web UI.
type NotifierController interface {
	UpdateNotifiers(cfgs []config.NotifierConfig)
	TestNotifier(ctx context.Context, cfg config.NotifierConfig) error
	Dropped() int64
	Notifiers() []config.NotifierConfig
}

// CatalogSearcher optionally executes on-demand public catalogue searches using
// the monitor's pooled HTTP/2 edge/market client cache.
type CatalogSearcher interface {
	SearchCatalog(ctx context.Context, marketCode string, encodedQuery string) (*monitor.SearchResult, error)
}

// SellerSearcher is optionally implemented by searchers that can list one member's items,
// which is what previews of seller watches show.
type SellerSearcher interface {
	SearchSeller(ctx context.Context, marketCode string, sellerID int64, perPage int) (*monitor.SearchResult, error)
}

// FilterSearcher is optionally implemented by runners that can resolve names to Vinted IDs.
type FilterSearcher interface {
	LookupFilters(ctx context.Context, q monitor.FilterLookup) (*monitor.FilterLookupResult, error)
	Catalogs(ctx context.Context, marketCode string) ([]vinted.Catalog, error)
}

// MuteController is optionally implemented by runners that can apply the global
// seller/keyword mute list live.
type MuteController interface {
	ReloadMute(mute config.MuteConfig)
}

// ProxyController is optionally implemented by runners that support live proxy
// pool reloading and per-market proxy telemetry.
type ProxyController interface {
	ReloadProxies(proxies config.ProxyConfig) error
	ProxyStatus() map[string]vinted.PoolStatus
}

// ServerOptions configures a Web UI server instance.
type ServerOptions struct {
	Config     *config.Config
	ConfigPath string
	Runner     RunnerController
	Searcher   CatalogSearcher
	Notifier   NotifierController
	History    *History
	Hub        *hub.Store
	Logger     *slog.Logger
	// Headless serves the API without the dashboard.
	Headless bool
	// APIToken, when set, is required on every request except health checks.
	APIToken string
}

// Server serves the embedded dashboard and REST/SSE API for live monitoring and configuration.
type Server struct {
	cfgMu   sync.RWMutex
	cfg     *config.Config
	writeMu sync.Mutex

	configPath string
	runner     RunnerController
	searcher   CatalogSearcher
	notifier   NotifierController
	history    *History
	hub        *hub.Store
	headless   bool
	apiToken   string
	extSecret  string
	logger     *slog.Logger
	startedAt  time.Time
	mux        *http.ServeMux
	assetsSub  fs.FS
}

// NewServer constructs a Web UI server and registers all HTTP routes.
func NewServer(opts ServerOptions) (*Server, error) {
	if opts.Config == nil {
		return nil, fmt.Errorf("webui: config is required")
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.History == nil {
		opts.History = NewHistory(opts.Config.WebUI.HistorySize)
	}
	hubStore := opts.Hub
	if hubStore == nil {
		var err error
		hubStore, err = hub.NewStore("")
		if err != nil {
			return nil, fmt.Errorf("webui: init hub store: %w", err)
		}
	}
	searcher := opts.Searcher
	if searcher == nil && opts.Runner != nil {
		if s, ok := opts.Runner.(CatalogSearcher); ok {
			searcher = s
		}
	}
	sub, err := fs.Sub(embeddedAssets, "assets")
	if err != nil {
		return nil, fmt.Errorf("webui: embed assets: %w", err)
	}

	s := &Server{
		cfg:        opts.Config.Clone(),
		configPath: strings.TrimSpace(opts.ConfigPath),
		runner:     opts.Runner,
		searcher:   searcher,
		notifier:   opts.Notifier,
		history:    opts.History,
		hub:        hubStore,
		headless:   opts.Headless,
		apiToken:   strings.TrimSpace(opts.APIToken),
		extSecret:  strings.TrimSpace(os.Getenv("VINTED_HUB_EXT_SECRET")),
		logger:     opts.Logger,
		startedAt:  time.Now().UTC(),
		mux:        http.NewServeMux(),
		assetsSub:  sub,
	}
	s.registerRoutes()
	s.registerHubRoutes()
	return s, nil
}

// Handler returns the HTTP handler with authentication, CSRF protection and security headers
// applied.
func (s *Server) Handler() http.Handler {
	return securityHeaders(s.csrfMiddleware(s.requireToken(s.mux)))
}

// contentSecurityPolicy keeps the dashboard self-contained: only embedded scripts and
// styles run, and the only remote content allowed is HTTPS listing photos.
const contentSecurityPolicy = "default-src 'self'; img-src 'self' https: data:; object-src 'none'; " +
	"base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		if r.URL.Path == "/" || strings.HasPrefix(r.URL.Path, "/assets/") {
			// Embedded files carry no modification time, so make browsers refetch after an upgrade.
			h.Set("Cache-Control", "no-cache")
		}
		next.ServeHTTP(w, r)
	})
}

// NewHTTPServer creates an http.Server with safe header/idle timeouts and no write timeout for SSE.
func (s *Server) NewHTTPServer(addr string) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
}

func (s *Server) registerRoutes() {
	if s.headless {
		s.mux.HandleFunc("GET /{$}", s.handleHeadlessIndex)
	} else {
		s.mux.HandleFunc("GET /{$}", s.handleIndex)
		s.mux.HandleFunc("GET /assets/{file}", s.handleAsset)
	}
	s.mux.HandleFunc("GET /api/health", s.handleHealth)
	s.mux.HandleFunc("GET /api/state", s.handleState)
	s.mux.HandleFunc("GET /api/matches", s.handleMatches)
	s.mux.HandleFunc("GET /api/events", s.handleEvents)
	s.mux.HandleFunc("GET /api/config", s.handleGetConfig)
	s.mux.HandleFunc("POST /api/watches/import-url", s.handleImportWatchURL)
	s.mux.HandleFunc("PUT /api/watches", s.handlePutWatches)
	s.mux.HandleFunc("POST /api/watches", s.handleSaveWatch)
	s.mux.HandleFunc("DELETE /api/watches/{name}", s.handleDeleteWatch)
	s.mux.HandleFunc("POST /api/watches/preview", s.handlePreviewWatch)
	s.mux.HandleFunc("PUT /api/mute", s.handlePutMute)
	s.mux.HandleFunc("PUT /api/notifiers", s.handlePutNotifiers)
	s.mux.HandleFunc("POST /api/notifiers/test", s.handleTestNotifier)
	s.mux.HandleFunc("PUT /api/pacing", s.handlePutPacing)
	s.mux.HandleFunc("PUT /api/proxies", s.handlePutProxies)
	s.mux.HandleFunc("POST /api/proxies/test", s.handleTestProxy)
}

func (s *Server) csrfMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := strings.TrimSpace(r.Header.Get("Origin"))
		isExtRoute := strings.HasPrefix(r.URL.Path, "/api/ext/")
		extOriginAllowed := isExtRoute && isChromeExtensionOrigin(origin)

		if extOriginAllowed {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-Vinted-Hub-Ext, X-Extension-Secret")
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}

		switch r.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
			if origin != "" && !extOriginAllowed {
				u, err := url.Parse(origin)
				if err != nil || u.Host == "" || !strings.EqualFold(u.Host, r.Host) {
					writeJSONError(w, http.StatusForbidden, "cross-origin mutating request forbidden")
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

func isChromeExtensionOrigin(origin string) bool {
	if origin == "" {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || !strings.EqualFold(u.Scheme, "chrome-extension") {
		return false
	}
	id := strings.ToLower(u.Host)
	if len(id) != 32 {
		return false
	}
	for i := 0; i < len(id); i++ {
		if id[i] < 'a' || id[i] > 'p' {
			return false
		}
	}
	return true
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	data, err := fs.ReadFile(s.assetsSub, "index.html")
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "index asset unavailable")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// assetTypes is explicit because mime.TypeByExtension consults the Windows registry, and
// browsers refuse module scripts and stylesheets served with the wrong type.
var assetTypes = map[string]string{
	".css": "text/css; charset=utf-8",
	".js":  "text/javascript; charset=utf-8",
	".svg": "image/svg+xml",
}

func (s *Server) handleAsset(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("file")
	contentType, ok := assetTypes[filepath.Ext(name)]
	data, err := fs.ReadFile(s.assetsSub, name)
	if !ok || err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", contentType)
	_, _ = w.Write(data)
}

// handleHeadlessIndex answers at the root so that a browser or probe can tell what is running.
func (s *Server) handleHeadlessIndex(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"name": "vinted-monitor", "mode": "headless", "status": "ok", "api": "/api/state"})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

type marketInfo struct {
	Code    string `json:"code"`
	Domain  string `json:"domain"`
	APIHost string `json:"api_host"`
	Locale  string `json:"locale"`
}

func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	s.cfgMu.RLock()
	cfg := s.cfg.Clone()
	s.cfgMu.RUnlock()

	var feeds []monitor.FeedStatus
	if s.runner != nil {
		feeds = s.runner.Status()
	}
	if feeds == nil {
		feeds = []monitor.FeedStatus{}
	}

	var dropped int64
	if s.notifier != nil {
		dropped = s.notifier.Dropped()
	}

	codes := vinted.SupportedMarketCodes()
	markets := make([]marketInfo, 0, len(codes))
	for _, code := range codes {
		m, err := vinted.LookupMarket(code)
		if err != nil {
			continue
		}
		markets = append(markets, marketInfo{
			Code:    m.Code,
			Domain:  m.Domain,
			APIHost: m.APIHost,
			Locale:  m.Locale,
		})
	}

	var proxyPools map[string]vinted.PoolStatus
	if pc, ok := s.runner.(ProxyController); ok {
		proxyPools = pc.ProxyStatus()
	}

	_, queueStats := s.hub.ListQueue("")
	writeJSON(w, http.StatusOK, map[string]any{
		"started_at":         s.startedAt,
		"config_path":        s.configPath,
		"config_persisted":   s.configPath != "",
		"hub_data_path":      s.hub.DataPath(),
		"hub_persisted":      s.hub.DataPath() != "",
		"headless":           s.headless,
		"api_host_mode":      cfg.APIHostMode,
		"emit_initial":       cfg.EmitInitial,
		"markets":            markets,
		"pacing":             cfg.Pacing,
		"challenge_cooldown": cfg.ChallengeCooldown,
		"feeds":              feeds,
		"proxy_pools":        proxyPools,
		"notifier_dropped":   dropped,
		"total_matches":      s.history.Total(),
		"extension":          s.hub.ExtensionStatus(),
		"queue_stats":        queueStats,
		"hub_counts":         s.hub.Counts(),
		"default_currency":   s.hub.OfferSettings().DefaultCurrency,
	})
}

func (s *Server) handleMatches(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := 0
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 0 {
			writeJSONError(w, http.StatusBadRequest, "limit must be a non-negative integer")
			return
		}
		limit = parsed
	}
	var matches []MatchRecord
	if raw := strings.TrimSpace(q.Get("min_profit")); raw != "" {
		minProfit, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(minProfit) {
			writeJSONError(w, http.StatusBadRequest, "min_profit must be a number")
			return
		}
		matches = slices.DeleteFunc(s.history.List(0, q.Get("watch"), q.Get("market")), func(rec MatchRecord) bool {
			return rec.EstProfit == nil || *rec.EstProfit < minProfit
		})
		if limit > 0 {
			matches = matches[:min(limit, len(matches))]
		}
	} else {
		matches = s.history.List(limit, q.Get("watch"), q.Get("market"))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"total":   s.history.Total(),
		"matches": matches,
	})
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSONError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ch, unsub := s.history.Subscribe()
	defer unsub()

	_, _ = fmt.Fprint(w, ": connected\n\n")
	flusher.Flush()

	ticker := time.NewTicker(sseKeepalive)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case rec, open := <-ch:
			if !open {
				return
			}
			payload, err := json.Marshal(rec)
			if err != nil {
				continue
			}
			if _, err := fmt.Fprintf(w, "event: match\ndata: %s\n\n", payload); err != nil {
				return
			}
			flusher.Flush()
		case <-ticker.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

type sanitizedWatch struct {
	Name            string             `json:"name"`
	Market          string             `json:"market"`
	Enabled         bool               `json:"enabled"`
	Mode            string             `json:"mode,omitempty"`
	PerPage         int                `json:"per_page,omitempty"`
	Query           config.QueryConfig `json:"query,omitempty"`
	IncludeAll      []string           `json:"include_all,omitempty"`
	IncludeAny      []string           `json:"include_any,omitempty"`
	Exclude         []string           `json:"exclude,omitempty"`
	Brands          []string           `json:"brands,omitempty"`
	MinPrice        *float64           `json:"min_price,omitempty"`
	MaxPrice        *float64           `json:"max_price,omitempty"`
	Currency        string             `json:"currency,omitempty"`
	ExcludePromoted bool               `json:"exclude_promoted,omitempty"`
	ResalePrice     *float64           `json:"resale_price,omitempty"`
	Notifiers       []string           `json:"notifiers,omitempty"`
	SellerID        int64              `json:"seller_id,omitempty"`

	AutoSaveDeal      bool     `json:"auto_save_deal,omitempty"`
	AutoSaveMinProfit *float64 `json:"auto_save_min_profit,omitempty"`
	AutoQueueOffer    bool     `json:"auto_queue_offer,omitempty"`
}

type sanitizedNotifier struct {
	Name               string          `json:"name"`
	Type               string          `json:"type"`
	Enabled            bool            `json:"enabled"`
	Format             string          `json:"format,omitempty"`
	URLConfigured      bool            `json:"url_configured"`
	URLPreview         string          `json:"url_preview,omitempty"`
	URLEnv             string          `json:"url_env,omitempty"`
	BotTokenConfigured bool            `json:"bot_token_configured"`
	BotTokenEnv        string          `json:"bot_token_env,omitempty"`
	ChatID             string          `json:"chat_id,omitempty"`
	ThreadID           string          `json:"thread_id,omitempty"`
	APIBaseURL         string          `json:"api_base_url,omitempty"`
	Timeout            config.Duration `json:"timeout,omitempty"`
}

type sanitizedProxies struct {
	Mode             string              `json:"mode"`
	URLsMasked       []string            `json:"urls_masked,omitempty"`
	MarketURLsMasked map[string][]string `json:"market_urls_masked,omitempty"`
	Count            int                 `json:"count"`
	File             string              `json:"file,omitempty"`
	ScaleInterval    bool                `json:"scale_interval"`
	MinInterval      config.Duration     `json:"min_interval"`
}

type sanitizedConfigResponse struct {
	Watches           []sanitizedWatch    `json:"watches"`
	Notifiers         []sanitizedNotifier `json:"notifiers"`
	Pacing            config.PacingConfig `json:"pacing"`
	Proxies           sanitizedProxies    `json:"proxies"`
	ChallengeCooldown config.Duration     `json:"challenge_cooldown"`
	EmitInitial       bool                `json:"emit_initial"`
	Mute              config.MuteConfig   `json:"mute"`
	WebUI             config.WebUIConfig  `json:"web_ui"`
}

func sanitizeWatch(w config.WatchConfig) sanitizedWatch {
	return sanitizedWatch{
		Name:              w.Name,
		Market:            w.Market,
		Enabled:           w.IsEnabled(),
		Mode:              w.Mode,
		PerPage:           w.PerPage,
		Query:             w.Query,
		IncludeAll:        w.IncludeAll,
		IncludeAny:        w.IncludeAny,
		Exclude:           w.Exclude,
		Brands:            w.Brands,
		MinPrice:          w.MinPrice,
		MaxPrice:          w.MaxPrice,
		Currency:          w.Currency,
		ExcludePromoted:   w.ExcludePromoted,
		ResalePrice:       w.ResalePrice,
		Notifiers:         w.Notifiers,
		SellerID:          w.SellerID,
		AutoSaveDeal:      w.AutoSaveDeal,
		AutoSaveMinProfit: w.AutoSaveMinProfit,
		AutoQueueOffer:    w.AutoQueueOffer,
	}
}

func buildSanitizedConfig(cfg *config.Config) sanitizedConfigResponse {
	watches := make([]sanitizedWatch, len(cfg.Watches))
	for i, w := range cfg.Watches {
		watches[i] = sanitizeWatch(w)
	}

	notifiers := make([]sanitizedNotifier, len(cfg.Notifiers))
	for i, n := range cfg.Notifiers {
		notifiers[i] = sanitizedNotifier{
			Name:               n.Name,
			Type:               n.Type,
			Enabled:            n.IsEnabled(),
			Format:             n.Format,
			URLConfigured:      n.URL != "",
			URLPreview:         maskURLPreview(n.URL),
			URLEnv:             n.URLEnv,
			BotTokenConfigured: n.BotToken != "",
			BotTokenEnv:        n.BotTokenEnv,
			ChatID:             n.ChatID,
			ThreadID:           n.ThreadID,
			APIBaseURL:         n.APIBaseURL,
			Timeout:            n.Timeout,
		}
	}

	return sanitizedConfigResponse{
		Watches:           watches,
		Notifiers:         notifiers,
		Pacing:            cfg.Pacing,
		Proxies:           buildSanitizedProxies(cfg.Proxies),
		ChallengeCooldown: cfg.ChallengeCooldown,
		EmitInitial:       cfg.EmitInitial,
		Mute:              cfg.Mute,
		WebUI:             cfg.WebUI,
	}
}

func buildSanitizedProxies(p config.ProxyConfig) sanitizedProxies {
	out := sanitizedProxies{
		Mode:          p.EffectiveMode(),
		File:          p.File,
		ScaleInterval: p.EffectiveScaleInterval(),
		MinInterval:   p.MinInterval,
	}
	if len(p.URLs) > 0 {
		out.URLsMasked = make([]string, len(p.URLs))
		for i, raw := range p.URLs {
			out.URLsMasked[i] = vinted.RedactProxyURL(raw)
		}
		out.Count += len(p.URLs)
	}
	if len(p.MarketURLs) > 0 {
		out.MarketURLsMasked = make(map[string][]string, len(p.MarketURLs))
		for mk, list := range p.MarketURLs {
			masked := make([]string, len(list))
			for i, raw := range list {
				masked[i] = vinted.RedactProxyURL(raw)
			}
			out.MarketURLsMasked[mk] = masked
			out.Count += len(list)
		}
	}
	return out
}

func maskURLPreview(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "***"
	}
	return u.Scheme + "://" + u.Host + "/..."
}

func (s *Server) handleGetConfig(w http.ResponseWriter, r *http.Request) {
	s.cfgMu.RLock()
	cfg := s.cfg.Clone()
	s.cfgMu.RUnlock()

	writeJSON(w, http.StatusOK, buildSanitizedConfig(cfg))
}

func (s *Server) handleImportWatchURL(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL string `json:"url"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}

	watch, err := config.ParseCatalogURL(req.URL)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if watch.PerPage <= 0 {
		watch.PerPage = config.DefaultPerPage
	}
	if watch.Enabled == nil {
		enabled := true
		watch.Enabled = &enabled
	}

	writeJSON(w, http.StatusOK, map[string]any{"watch": watch})
}

// NotifierInput represents a notifier update or draft sent from the Web UI.
type NotifierInput struct {
	Name          string          `json:"name"`
	Type          string          `json:"type"`
	Enabled       *bool           `json:"enabled,omitempty"`
	Format        string          `json:"format,omitempty"`
	URL           string          `json:"url,omitempty"`
	URLEnv        string          `json:"url_env,omitempty"`
	ClearURL      bool            `json:"clear_url,omitempty"`
	BotToken      string          `json:"bot_token,omitempty"`
	BotTokenEnv   string          `json:"bot_token_env,omitempty"`
	ClearBotToken bool            `json:"clear_bot_token,omitempty"`
	ChatID        string          `json:"chat_id,omitempty"`
	ThreadID      string          `json:"thread_id,omitempty"`
	APIBaseURL    string          `json:"api_base_url,omitempty"`
	Timeout       config.Duration `json:"timeout,omitempty"`
}

func resolveNotifierInput(in NotifierInput, existing map[string]config.NotifierConfig) config.NotifierConfig {
	out := config.NotifierConfig{
		Name:        strings.TrimSpace(in.Name),
		Type:        strings.ToLower(strings.TrimSpace(in.Type)),
		Format:      strings.ToLower(strings.TrimSpace(in.Format)),
		URLEnv:      strings.TrimSpace(in.URLEnv),
		BotTokenEnv: strings.TrimSpace(in.BotTokenEnv),
		ChatID:      strings.TrimSpace(in.ChatID),
		ThreadID:    strings.TrimSpace(in.ThreadID),
		APIBaseURL:  strings.TrimSpace(in.APIBaseURL),
		Timeout:     in.Timeout,
	}
	if in.Enabled != nil {
		b := *in.Enabled
		out.Enabled = &b
	}

	prev, hasPrev := existing[out.Name]

	if trimmedURL := strings.TrimSpace(in.URL); trimmedURL != "" {
		out.URL = trimmedURL
	} else if !in.ClearURL && out.URLEnv == "" && hasPrev {
		out.URL = prev.URL
	}

	if trimmedToken := strings.TrimSpace(in.BotToken); trimmedToken != "" {
		out.BotToken = trimmedToken
	} else if !in.ClearBotToken && out.BotTokenEnv == "" && hasPrev {
		out.BotToken = prev.BotToken
	}

	return out
}

func existingNotifierMap(cfgs []config.NotifierConfig) map[string]config.NotifierConfig {
	out := make(map[string]config.NotifierConfig, len(cfgs))
	for _, n := range cfgs {
		out[n.Name] = config.CloneNotifier(n)
	}
	return out
}

func (s *Server) handlePutNotifiers(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Notifiers []NotifierInput `json:"notifiers"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	if len(req.Notifiers) == 0 {
		writeJSONError(w, http.StatusBadRequest, "at least one notifier is required")
		return
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	s.cfgMu.RLock()
	prevCfg := s.cfg.Clone()
	s.cfgMu.RUnlock()

	existing := existingNotifierMap(prevCfg.Notifiers)
	resolved := make([]config.NotifierConfig, len(req.Notifiers))
	for i, in := range req.Notifiers {
		resolved[i] = resolveNotifierInput(in, existing)
	}

	nextCfg := prevCfg.Clone()
	nextCfg.Notifiers = resolved
	nextCfg.ApplyDefaults()
	if err := nextCfg.Validate(); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	if s.configPath != "" {
		if err := saveConfigAtomic(s.configPath, nextCfg); err != nil {
			writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("persist config: %v", err))
			return
		}
	}

	if s.notifier != nil {
		s.notifier.UpdateNotifiers(nextCfg.Notifiers)
	}

	s.cfgMu.Lock()
	s.cfg = nextCfg
	s.cfgMu.Unlock()

	writeJSON(w, http.StatusOK, buildSanitizedConfig(nextCfg))
}

func (s *Server) handleTestNotifier(w http.ResponseWriter, r *http.Request) {
	if s.notifier == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "notifier controller unavailable")
		return
	}

	var req struct {
		Name     string         `json:"name"`
		Notifier *NotifierInput `json:"notifier"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}

	name := strings.TrimSpace(req.Name)
	if name == "" && req.Notifier == nil {
		writeJSONError(w, http.StatusBadRequest, "notifier name or draft is required")
		return
	}
	if name != "" && req.Notifier != nil {
		writeJSONError(w, http.StatusBadRequest, "specify either name or notifier, not both")
		return
	}

	s.cfgMu.RLock()
	cfgSnap := s.cfg.Clone()
	s.cfgMu.RUnlock()

	existing := existingNotifierMap(cfgSnap.Notifiers)
	var target config.NotifierConfig

	if req.Notifier != nil {
		target = resolveNotifierInput(*req.Notifier, existing)
		if target.Name == "" {
			target.Name = "test-draft"
		}
		if target.Timeout.Duration <= 0 {
			target.Timeout.Duration = config.DefaultRequestTimeout
		}
		if target.Type == "stdout" && target.Format == "" {
			target.Format = "text"
		}
		if err := target.Validate(); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
	} else {
		found, ok := existing[name]
		if !ok {
			for _, n := range s.notifier.Notifiers() {
				if n.Name == name {
					found = n
					ok = true
					break
				}
			}
		}
		if !ok {
			writeJSONError(w, http.StatusNotFound, fmt.Sprintf("notifier %q not found", name))
			return
		}
		target = found
	}

	if err := s.notifier.TestNotifier(r.Context(), target); err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handlePutPacing(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Pacing            config.PacingConfig `json:"pacing"`
		ChallengeCooldown *config.Duration    `json:"challenge_cooldown,omitempty"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	if req.Pacing.Interval.Duration <= 0 {
		writeJSONError(w, http.StatusBadRequest, "pacing.interval must be positive")
		return
	}
	if req.Pacing.MaxInterval.Duration < req.Pacing.Interval.Duration {
		writeJSONError(w, http.StatusBadRequest, "pacing.max_interval must be >= pacing.interval")
		return
	}
	if req.Pacing.StepDownAfter <= 0 {
		writeJSONError(w, http.StatusBadRequest, "pacing.step_down_after must be positive")
		return
	}
	if req.ChallengeCooldown != nil && req.ChallengeCooldown.Duration <= 0 {
		writeJSONError(w, http.StatusBadRequest, "challenge_cooldown must be positive")
		return
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	s.cfgMu.RLock()
	prevCfg := s.cfg.Clone()
	s.cfgMu.RUnlock()

	nextCfg := prevCfg.Clone()
	if req.Pacing.MaxCatchupPages == nil && prevCfg.Pacing.MaxCatchupPages != nil {
		v := *prevCfg.Pacing.MaxCatchupPages
		req.Pacing.MaxCatchupPages = &v
	}
	if req.Pacing.CacheBust == nil && prevCfg.Pacing.CacheBust != nil {
		v := *prevCfg.Pacing.CacheBust
		req.Pacing.CacheBust = &v
	}
	nextCfg.Pacing = req.Pacing
	if req.ChallengeCooldown != nil {
		nextCfg.ChallengeCooldown = *req.ChallengeCooldown
	}
	nextCfg.ApplyDefaults()
	if err := nextCfg.Validate(); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	if s.configPath != "" {
		if err := saveConfigAtomic(s.configPath, nextCfg); err != nil {
			writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("persist config: %v", err))
			return
		}
	}

	if s.runner != nil {
		s.runner.ReloadPacing(nextCfg.Pacing, nextCfg.ChallengeCooldown.Duration)
	}

	s.cfgMu.Lock()
	s.cfg = nextCfg
	s.cfgMu.Unlock()

	writeJSON(w, http.StatusOK, buildSanitizedConfig(nextCfg))
}

func saveConfigAtomic(path string, cfg *config.Config) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".vinted-monitor-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	_ = tmp.Chmod(0o600)
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	// Close the handle before renaming so Windows Replace/Rename succeeds cleanly.
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeJSONError(w, http.StatusRequestEntityTooLarge, "request body exceeds 1 MiB limit")
			return false
		}
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("invalid JSON body: %v", err))
		return false
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeJSONError(w, http.StatusBadRequest, "unexpected trailing data in JSON body")
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
