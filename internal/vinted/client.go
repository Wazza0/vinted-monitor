package vinted

import (
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const maxResponseBytes = 8 << 20

var gzipReaderPool sync.Pool

// NewDefaultTransport returns a tuned persistent HTTP/2 transport with TLS 1.3
// session resumption and explicit compression handling for accurate wire metrics.
// Callers may share one transport across multiple per-market clients so markets
// targeting api.edge.vinted.com multiplex over a single warm HTTP/2 pool.
func NewDefaultTransport() *http.Transport {
	return &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   5 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		MaxIdleConns:        64,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     90 * time.Second,
		ReadBufferSize:      64 << 10,
		WriteBufferSize:     16 << 10,
		ForceAttemptHTTP2:   true,
		DisableCompression:  true,
		TLSClientConfig: &tls.Config{
			MinVersion:         tls.VersionTLS12,
			ClientSessionCache: tls.NewLRUClientSessionCache(64),
		},
	}
}

// ClientConfig configures a per-market HTTP client.
type ClientConfig struct {
	Market        Market
	UserAgent     string
	Timeout       time.Duration
	RefreshMargin time.Duration
	// UseEdge routes catalogue requests through EdgeAPIBaseURL (api.edge.vinted.com)
	// with Authorization: Bearer <access_token_web> and falls back automatically to
	// the market API host if edge returns an unexpected error. Ignored when APIBaseURL is set.
	UseEdge bool
	// Optional overrides for testing or sharing a pooled HTTP/2 transport.
	WebBaseURL string
	APIBaseURL string
	EdgeURL    string
	Transport  http.RoundTripper
	HTTPClient *http.Client
}

// APIError represents a non-2xx HTTP response from Vinted.
type APIError struct {
	StatusCode int
	RetryAfter time.Duration
	Message    string
}

// PollMetrics captures HTTP telemetry from a single catalog fetch attempt.
type PollMetrics struct {
	Latency       time.Duration
	StatusCode    int
	ResponseBytes int
}

func (e *APIError) Error() string {
	if e.RetryAfter > 0 {
		return fmt.Sprintf("vinted HTTP %d (retry after %s): %s", e.StatusCode, e.RetryAfter, e.Message)
	}
	return fmt.Sprintf("vinted HTTP %d: %s", e.StatusCode, e.Message)
}

// ChallengeError signals that an upstream bot/verification challenge was returned.
// Callers must pause cleanly rather than attempting to bypass or solve it.
type ChallengeError struct {
	StatusCode int
}

func (e *ChallengeError) Error() string {
	return fmt.Sprintf("vinted returned verification challenge (HTTP %d); pausing", e.StatusCode)
}

// Client manages anonymous session tokens/cookies and polls /svc-catalogue/items.
type Client struct {
	market           Market
	webBaseURL       string
	marketAPIBaseURL string
	userAgent        string
	refreshMargin    time.Duration
	httpClient       *http.Client
	jar              http.CookieJar

	mu             sync.Mutex
	apiBaseURL     string
	usingEdge      bool
	accessToken    string
	tokenExpiresAt time.Time
	hasSession     bool
	lastBootstrap  time.Time
}

// NewClient constructs a persistent keep-alive client for one Vinted market.
func NewClient(cfg ClientConfig) (*Client, error) {
	defaultJar, err := cookiejar.New(nil)
	if err != nil {
		return nil, fmt.Errorf("create cookie jar: %w", err)
	}
	var jar http.CookieJar = defaultJar

	httpClient := cfg.HTTPClient
	if httpClient == nil {
		timeout := cfg.Timeout
		if timeout <= 0 {
			timeout = 8 * time.Second
		}
		transport := cfg.Transport
		if transport == nil {
			transport = NewDefaultTransport()
		}
		httpClient = &http.Client{
			Timeout:   timeout,
			Jar:       jar,
			Transport: transport,
		}
	} else if httpClient.Jar == nil {
		copyClient := *httpClient
		copyClient.Jar = jar
		httpClient = &copyClient
	} else {
		jar = httpClient.Jar
	}

	webBase := strings.TrimRight(cfg.WebBaseURL, "/")
	if webBase == "" {
		webBase = cfg.Market.WebBaseURL()
	}

	explicitAPI := strings.TrimRight(cfg.APIBaseURL, "/")
	marketAPI := explicitAPI
	if marketAPI == "" {
		marketAPI = cfg.Market.APIBaseURL()
	}

	apiBase := marketAPI
	usingEdge := false
	if cfg.UseEdge && explicitAPI == "" {
		edgeBase := strings.TrimRight(cfg.EdgeURL, "/")
		if edgeBase == "" {
			edgeBase = EdgeAPIBaseURL
		}
		apiBase = edgeBase
		usingEdge = true
	}

	ua := cfg.UserAgent
	if ua == "" {
		ua = "vinted-monitor/1.0"
	}
	margin := cfg.RefreshMargin
	if margin <= 0 {
		margin = 5 * time.Minute
	}

	return &Client{
		market:           cfg.Market,
		webBaseURL:       webBase,
		marketAPIBaseURL: marketAPI,
		apiBaseURL:       apiBase,
		usingEdge:        usingEdge,
		userAgent:        ua,
		refreshMargin:    margin,
		httpClient:       httpClient,
		jar:              jar,
	}, nil
}

// Market returns the market configuration bound to this client.
func (c *Client) Market() Market {
	return c.market
}

// WebBaseURL returns the resolved web origin used for item links.
func (c *Client) WebBaseURL() string {
	return c.webBaseURL
}

// CatalogEndpoint returns the active /svc-catalogue/items endpoint URL for this client.
func (c *Client) CatalogEndpoint() string {
	c.mu.Lock()
	base := c.apiBaseURL
	c.mu.Unlock()
	return base + "/svc-catalogue/items"
}

// FetchCatalog requests one page from /svc-catalogue/items using the encoded query string.
// Returns items, server latency, and any error (including typed *APIError or *ChallengeError).
func (c *Client) FetchCatalog(ctx context.Context, encodedQuery string) (*CatalogResponse, time.Duration, error) {
	resp, metrics, err := c.FetchCatalogDetailed(ctx, encodedQuery)
	return resp, metrics.Latency, err
}

// FetchCatalogDetailed requests one page from /svc-catalogue/items and returns detailed HTTP telemetry.
func (c *Client) FetchCatalogDetailed(ctx context.Context, encodedQuery string) (*CatalogResponse, PollMetrics, error) {
	if err := c.ensureSession(ctx); err != nil {
		return nil, PollMetrics{StatusCode: statusCodeFromError(err)}, err
	}

	resp, metrics, err := c.doCatalogGET(ctx, encodedQuery)
	if err == nil {
		return resp, metrics, nil
	}

	// Retry once after session refresh on auth-style 401/403 (never on challenges).
	var apiErr *APIError
	if errors.As(err, &apiErr) && (apiErr.StatusCode == http.StatusUnauthorized || apiErr.StatusCode == http.StatusForbidden) {
		if rerr := c.refreshOrBootstrap(ctx, true); rerr != nil {
			var chErr *ChallengeError
			if errors.As(rerr, &chErr) {
				metrics.StatusCode = chErr.StatusCode
				return nil, metrics, rerr
			}
			var rAPI *APIError
			if errors.As(rerr, &rAPI) {
				metrics.StatusCode = rAPI.StatusCode
			}
			return nil, metrics, err
		}
		resp, metrics, err = c.doCatalogGET(ctx, encodedQuery)
		if err == nil {
			return resp, metrics, nil
		}
	}

	// If edge returned an unexpected HTTP error (never on challenges or 429),
	// fall back cleanly to the regional market API host and retry once.
	if c.shouldFallbackFromEdge(err) && c.fallbackToMarketHost() {
		return c.doCatalogGET(ctx, encodedQuery)
	}
	return nil, metrics, err
}

func (c *Client) shouldFallbackFromEdge(err error) bool {
	if err == nil {
		return false
	}
	var chErr *ChallengeError
	if errors.As(err, &chErr) {
		return false
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		if apiErr.StatusCode == http.StatusTooManyRequests {
			return false
		}
		return apiErr.StatusCode == http.StatusUnauthorized ||
			apiErr.StatusCode == http.StatusForbidden ||
			apiErr.StatusCode == http.StatusNotFound ||
			apiErr.StatusCode == http.StatusBadRequest ||
			apiErr.StatusCode >= 500
	}
	return false
}

func (c *Client) fallbackToMarketHost() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.usingEdge || c.apiBaseURL == c.marketAPIBaseURL {
		return false
	}
	c.usingEdge = false
	c.apiBaseURL = c.marketAPIBaseURL
	return true
}

type countingReader struct {
	r io.Reader
	n int
}

func (cr *countingReader) Read(p []byte) (int, error) {
	n, err := cr.r.Read(p)
	cr.n += n
	return n, err
}

func (c *Client) doCatalogGET(ctx context.Context, encodedQuery string) (*CatalogResponse, PollMetrics, error) {
	c.mu.Lock()
	base := c.apiBaseURL
	usingEdge := c.usingEdge
	token := c.accessToken
	c.mu.Unlock()

	target := base + "/svc-catalogue/items?" + encodedQuery
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, PollMetrics{}, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Encoding", "gzip")
	req.Header.Set("Accept-Language", c.market.Locale)
	req.Header.Set("User-Agent", c.userAgent)
	if usingEdge && token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	start := time.Now()
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, PollMetrics{Latency: time.Since(start)}, err
	}
	defer resp.Body.Close()

	if isChallenge(resp) {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, PollMetrics{
			Latency:       time.Since(start),
			StatusCode:    resp.StatusCode,
			ResponseBytes: len(body),
		}, &ChallengeError{StatusCode: resp.StatusCode}
	}

	wireCounter := &countingReader{r: io.LimitReader(resp.Body, maxResponseBytes)}
	isGzip := strings.EqualFold(strings.TrimSpace(resp.Header.Get("Content-Encoding")), "gzip")

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, err := readPossiblyGzipped(wireCounter, isGzip)
		metrics := PollMetrics{
			Latency:       time.Since(start),
			StatusCode:    resp.StatusCode,
			ResponseBytes: wireCounter.n,
		}
		if err != nil {
			return nil, metrics, fmt.Errorf("read catalog error body: %w", err)
		}
		return nil, metrics, &APIError{
			StatusCode: resp.StatusCode,
			RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After")),
			Message:    compactBody(body),
		}
	}

	var parsed CatalogResponse
	decodeErr := decodeCatalogJSON(wireCounter, isGzip, &parsed)
	metrics := PollMetrics{
		Latency:       time.Since(start),
		ResponseBytes: wireCounter.n,
	}
	if decodeErr != nil {
		return nil, metrics, fmt.Errorf("decode catalog JSON: %w", decodeErr)
	}
	metrics.StatusCode = resp.StatusCode
	return &parsed, metrics, nil
}

func decodeCatalogJSON(wire io.Reader, isGzip bool, dst *CatalogResponse) error {
	if !isGzip {
		err := json.NewDecoder(wire).Decode(dst)
		_, _ = io.Copy(io.Discard, wire)
		return err
	}
	gr, pooled, err := acquireGzipReader(wire)
	if err != nil {
		_, _ = io.Copy(io.Discard, wire)
		return err
	}
	defer releaseGzipReader(gr, pooled)

	err = json.NewDecoder(gr).Decode(dst)
	_, _ = io.Copy(io.Discard, gr)
	_, _ = io.Copy(io.Discard, wire)
	return err
}

func readPossiblyGzipped(wire io.Reader, isGzip bool) ([]byte, error) {
	if !isGzip {
		return io.ReadAll(wire)
	}
	gr, pooled, err := acquireGzipReader(wire)
	if err != nil {
		raw, _ := io.ReadAll(wire)
		return raw, nil
	}
	defer releaseGzipReader(gr, pooled)
	data, err := io.ReadAll(io.LimitReader(gr, 4096))
	_, _ = io.Copy(io.Discard, wire)
	return data, err
}

func acquireGzipReader(r io.Reader) (*gzip.Reader, bool, error) {
	if v := gzipReaderPool.Get(); v != nil {
		gr := v.(*gzip.Reader)
		if err := gr.Reset(r); err != nil {
			gzipReaderPool.Put(gr)
			return nil, false, err
		}
		return gr, true, nil
	}
	gr, err := gzip.NewReader(r)
	if err != nil {
		return nil, false, err
	}
	return gr, true, nil
}

func releaseGzipReader(gr *gzip.Reader, pooled bool) {
	_ = gr.Close()
	if pooled {
		gzipReaderPool.Put(gr)
	}
}

func statusCodeFromError(err error) int {
	var chErr *ChallengeError
	if errors.As(err, &chErr) {
		return chErr.StatusCode
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.StatusCode
	}
	return 0
}

func (c *Client) ensureSession(ctx context.Context) error {
	c.mu.Lock()
	hasSession := c.hasSession
	exp := c.tokenExpiresAt
	c.mu.Unlock()

	if !hasSession {
		return c.bootstrap(ctx)
	}
	if !exp.IsZero() && time.Until(exp) <= c.refreshMargin {
		return c.refreshOrBootstrap(ctx, false)
	}
	return nil
}

func (c *Client) refreshOrBootstrap(ctx context.Context, forceBootstrapOnFail bool) error {
	if err := c.refresh(ctx); err == nil {
		return nil
	} else {
		var chErr *ChallengeError
		if errors.As(err, &chErr) {
			return err
		}
		if !forceBootstrapOnFail {
			return c.bootstrap(ctx)
		}
	}
	return c.bootstrap(ctx)
}

// bootstrap uses HEAD / to obtain anonymous session cookies without downloading HTML.
func (c *Client) bootstrap(ctx context.Context) error {
	c.mu.Lock()
	if !c.lastBootstrap.IsZero() && time.Since(c.lastBootstrap) < 2*time.Second && c.hasSession {
		c.mu.Unlock()
		return nil
	}
	c.lastBootstrap = time.Now()
	c.mu.Unlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodHead, c.webBaseURL+"/", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept-Language", c.market.Locale)
	req.Header.Set("User-Agent", c.userAgent)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("session bootstrap: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	if isChallenge(resp) {
		return &ChallengeError{StatusCode: resp.StatusCode}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &APIError{
			StatusCode: resp.StatusCode,
			RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After")),
			Message:    "session bootstrap failed",
		}
	}

	c.recordTokenExpiry()
	return nil
}

func (c *Client) refresh(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.webBaseURL+"/web/api/auth/refresh", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Accept-Language", c.market.Locale)
	req.Header.Set("User-Agent", c.userAgent)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("session refresh: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	if isChallenge(resp) {
		return &ChallengeError{StatusCode: resp.StatusCode}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &APIError{
			StatusCode: resp.StatusCode,
			RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After")),
			Message:    "session refresh failed",
		}
	}

	c.recordTokenExpiry()
	return nil
}

func (c *Client) recordTokenExpiry() {
	var token string
	var exp time.Time
	for _, rawURL := range []string{c.webBaseURL, c.marketAPIBaseURL} {
		u, err := url.Parse(rawURL)
		if err != nil {
			continue
		}
		for _, ck := range c.jar.Cookies(u) {
			if ck.Name == "access_token_web" && ck.Value != "" {
				token = ck.Value
				exp = parseJWTExp(ck.Value)
				break
			}
		}
		if token != "" {
			break
		}
	}
	c.mu.Lock()
	c.hasSession = true
	if token != "" {
		c.accessToken = token
	}
	c.tokenExpiresAt = exp
	c.mu.Unlock()
}

func parseJWTExp(token string) time.Time {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return time.Time{}
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil || claims.Exp <= 0 {
		return time.Time{}
	}
	return time.Unix(claims.Exp, 0)
}

func isChallenge(resp *http.Response) bool {
	return strings.EqualFold(resp.Header.Get("Cf-Mitigated"), "challenge")
}

func parseRetryAfter(val string) time.Duration {
	val = strings.TrimSpace(val)
	if val == "" {
		return 0
	}
	if secs, err := strconv.Atoi(val); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	if when, err := http.ParseTime(val); err == nil {
		if d := time.Until(when); d > 0 {
			return d
		}
	}
	return 0
}

func compactBody(body []byte) string {
	s := strings.Join(strings.Fields(string(body)), " ")
	if len(s) > 160 {
		return s[:160] + "..."
	}
	return s
}
