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

// Repeated 401s after a fresh session mean the session is being refused, so the client
// stops asking for new ones for a while.
const (
	authBackoffAfter = 2
	authBackoffBase  = time.Minute
	maxBlockCooldown = 30 * time.Minute
	maxRetryAfter    = 24 * time.Hour
)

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
	// TokenRefreshes counts the anonymous session renewals this fetch needed.
	TokenRefreshes int
}

func (e *APIError) Error() string {
	if e.RetryAfter > 0 {
		return fmt.Sprintf("vinted HTTP %d (retry after %s): %s", e.StatusCode, e.RetryAfter, e.Message)
	}
	return fmt.Sprintf("vinted HTTP %d: %s", e.StatusCode, e.Message)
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

	// sessionGate lets one goroutine renew the session while the others wait for the result.
	sessionGate chan struct{}

	mu             sync.Mutex
	apiBaseURL     string
	usingEdge      bool
	accessToken    string
	tokenExpiresAt time.Time
	hasSession     bool
	lastBootstrap  time.Time
	sessionGen     int
	tokenRefreshes int64
	refreshBlocks  int
	apiAuth        authState
	webAuth        authState
}

// authState tracks sessions refused in a row by one host family.
type authState struct {
	failures int
	retryAt  time.Time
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
		sessionGate:      make(chan struct{}, 1),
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
	return base + cataloguePath
}

// TokenRefreshes returns how many times the anonymous session has been renewed.
func (c *Client) TokenRefreshes() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.tokenRefreshes
}

// FetchCatalog requests one page from /svc-catalogue/items using the encoded query string.
// Returns items, server latency, and any error (including typed *APIError or *ChallengeError).
func (c *Client) FetchCatalog(ctx context.Context, encodedQuery string) (*CatalogResponse, time.Duration, error) {
	resp, metrics, err := c.FetchCatalogDetailed(ctx, encodedQuery)
	return resp, metrics.Latency, err
}

// FetchCatalogDetailed requests one page from /svc-catalogue/items and returns detailed HTTP telemetry.
func (c *Client) FetchCatalogDetailed(ctx context.Context, encodedQuery string) (*CatalogResponse, PollMetrics, error) {
	return fetchJSON[CatalogResponse](ctx, c, apiRequest{path: cataloguePath, query: encodedQuery, hostFallback: true})
}

const cataloguePath = "/svc-catalogue/items"

// apiRequest names one read-only JSON endpoint.
type apiRequest struct {
	path  string
	query string
	// web sends the request to the market website, which authenticates by cookie.
	web bool
	// hostFallback switches this client to the market API host when edge misbehaves.
	hostFallback bool
}

// apiReply is a decoded response body that can report Vinted's in-band error code.
type apiReply[T any] interface {
	*T
	apiError() (code int, message string)
}

// fetchJSON performs one logical GET. It sends at most two attempts per host, separated by
// a single session renewal, and never retries after a challenge or a 429.
func fetchJSON[T any, P apiReply[T]](ctx context.Context, c *Client, r apiRequest) (*T, PollMetrics, error) {
	refreshes, err := c.ensureSession(ctx)
	if err != nil {
		return nil, PollMetrics{StatusCode: statusCodeFromError(err), TokenRefreshes: refreshes}, err
	}

	get := func() (*T, PollMetrics, error) {
		dst := new(T)
		metrics, err := c.doGET(ctx, r, P(dst))
		metrics.TokenRefreshes = refreshes
		if err != nil {
			return nil, metrics, err
		}
		c.noteSessionAccepted(r.web)
		return dst, metrics, nil
	}

	gen := c.sessionGeneration()
	resp, metrics, err := get()
	if err == nil {
		return resp, metrics, nil
	}

	// Retry once with a renewed session, unless recent renewals did not help.
	if isAuthFailure(err) && !c.authBackingOff(r.web) {
		renewed, rerr := c.renewSession(ctx, gen)
		if renewed {
			refreshes++
			metrics.TokenRefreshes = refreshes
		}
		if rerr != nil {
			if ctx.Err() == nil {
				c.noteSessionRejected(r.web)
			}
			if code := statusCodeFromError(rerr); code != 0 {
				metrics.StatusCode = code
			}
			if kind := ClassifyBlock(rerr); kind.IsChallenge() || kind == BlockRateLimit {
				return nil, metrics, rerr
			}
			return nil, metrics, err
		}
		if resp, metrics, err = get(); err == nil {
			return resp, metrics, nil
		}
		if isAuthFailure(err) {
			c.noteSessionRejected(r.web)
		}
	}

	// If edge returned an unexpected HTTP error (never on challenges or 429),
	// fall back cleanly to the regional market API host and retry once.
	if r.hostFallback && c.shouldFallbackFromEdge(err) && c.fallbackToMarketHost() {
		return get()
	}
	return nil, metrics, err
}

func (c *Client) sessionGeneration() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sessionGen
}

// authLocked returns the refusal history for the website or the API. c.mu must be held.
func (c *Client) authLocked(web bool) *authState {
	if web {
		return &c.webAuth
	}
	return &c.apiAuth
}

func (c *Client) noteSessionAccepted(web bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	*c.authLocked(web) = authState{}
}

func (c *Client) noteSessionRejected(web bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	auth := c.authLocked(web)
	auth.failures++
	if over := auth.failures - authBackoffAfter; over >= 0 {
		auth.retryAt = time.Now().Add(escalate(authBackoffBase, over+1))
	}
}

func (c *Client) authBackingOff(web bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Before(c.authLocked(web).retryAt)
}

// escalate doubles base for every consecutive failure after the first, up to 30 minutes.
// A base above that cap is a deliberate setting and is used as it is.
func escalate(base time.Duration, consecutive int) time.Duration {
	if base >= maxBlockCooldown {
		return base
	}
	return min(base<<min(max(consecutive-1, 0), 10), maxBlockCooldown)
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

// doGET sends one request and decodes its JSON body into dst.
func (c *Client) doGET(ctx context.Context, r apiRequest, dst interface{ apiError() (int, string) }) (PollMetrics, error) {
	c.mu.Lock()
	base := c.apiBaseURL
	usingEdge := c.usingEdge
	token := c.accessToken
	c.mu.Unlock()
	if r.web {
		base, usingEdge = c.webBaseURL, false
	}

	target := base + r.path
	if r.query != "" {
		target += "?" + r.query
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return PollMetrics{}, err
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
		return PollMetrics{Latency: time.Since(start)}, err
	}
	defer resp.Body.Close()

	wireCounter := &countingReader{r: io.LimitReader(resp.Body, maxResponseBytes)}
	isGzip := strings.EqualFold(strings.TrimSpace(resp.Header.Get("Content-Encoding")), "gzip")
	telemetry := func(status int) PollMetrics {
		return PollMetrics{Latency: time.Since(start), StatusCode: status, ResponseBytes: wireCounter.n}
	}

	ok := resp.StatusCode >= 200 && resp.StatusCode < 300
	challenged := strings.EqualFold(strings.TrimSpace(resp.Header.Get("Cf-Mitigated")), "challenge")
	if !ok || challenged {
		body, err := readRefusal(wireCounter, isGzip)
		metrics := telemetry(resp.StatusCode)
		if chErr := detectChallenge(resp.StatusCode, resp.Header, body, true); chErr != nil {
			return metrics, chErr
		}
		if err != nil {
			return metrics, fmt.Errorf("read error body: %w", err)
		}
		return metrics, &APIError{
			StatusCode: resp.StatusCode,
			RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After")),
			Message:    compactBody(body),
		}
	}

	if head, err := decodeJSON(wireCounter, isGzip, dst); err != nil {
		if chErr := detectChallenge(resp.StatusCode, resp.Header, head, true); chErr != nil {
			return telemetry(resp.StatusCode), chErr
		}
		if isMalformedBody(err) {
			err = &SoftBlockError{StatusCode: resp.StatusCode, Detail: "decode response JSON", Err: err}
		} else {
			err = fmt.Errorf("read response: %w", err)
		}
		return telemetry(0), err
	}
	if code, message := dst.apiError(); code != CodeSuccess {
		return telemetry(resp.StatusCode), &SoftBlockError{
			StatusCode: resp.StatusCode,
			Code:       code,
			Detail:     compactBody([]byte(message)),
		}
	}
	return telemetry(resp.StatusCode), nil
}

// isMalformedBody separates an empty, cut-off or non-JSON body from a dropped connection.
func isMalformedBody(err error) bool {
	var syntax *json.SyntaxError
	var typed *json.UnmarshalTypeError
	return errors.As(err, &syntax) || errors.As(err, &typed) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, gzip.ErrHeader) || errors.Is(err, gzip.ErrChecksum)
}

// decodeJSON decodes a body and drains it so the connection can be reused. When decoding
// fails it also returns the unread start of the body, for telling a web page from bad JSON.
func decodeJSON(wire io.Reader, isGzip bool, dst any) (head []byte, err error) {
	body := wire
	if isGzip {
		gr, pooled, err := acquireGzipReader(wire)
		if err != nil {
			_, _ = io.Copy(io.Discard, wire)
			return nil, err
		}
		defer releaseGzipReader(gr, pooled)
		body = gr
	}
	dec := json.NewDecoder(body)
	if err = dec.Decode(dst); err != nil {
		head, _ = io.ReadAll(io.LimitReader(io.MultiReader(dec.Buffered(), body), blockSniffBytes))
	}
	_, _ = io.Copy(io.Discard, body)
	_, _ = io.Copy(io.Discard, wire)
	return head, err
}

// readRefusal reads the start of an error body, enough to classify and quote it.
func readRefusal(wire io.Reader, isGzip bool) ([]byte, error) {
	if !isGzip {
		return io.ReadAll(io.LimitReader(wire, blockSniffBytes))
	}
	gr, pooled, err := acquireGzipReader(wire)
	if err != nil {
		raw, _ := io.ReadAll(io.LimitReader(wire, blockSniffBytes))
		return raw, nil
	}
	defer releaseGzipReader(gr, pooled)
	return io.ReadAll(io.LimitReader(gr, blockSniffBytes))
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

// ensureSession obtains or renews the anonymous session when needed, and returns how many
// renewals that took.
func (c *Client) ensureSession(ctx context.Context) (refreshes int, err error) {
	c.mu.Lock()
	hasSession := c.hasSession
	exp := c.tokenExpiresAt
	gen := c.sessionGen
	c.mu.Unlock()

	if hasSession && (exp.IsZero() || time.Until(exp) > c.refreshMargin) {
		return 0, nil
	}
	renewed, err := c.renewSession(ctx, gen)
	if renewed {
		refreshes = 1
	}
	return refreshes, err
}

// renewSession replaces the session that seenGen identifies. Callers that arrive while
// another goroutine is renewing the same session wait and share its result.
// renewed is false for the very first session, which is not a renewal.
func (c *Client) renewSession(ctx context.Context, seenGen int) (renewed bool, err error) {
	select {
	case c.sessionGate <- struct{}{}:
		defer func() { <-c.sessionGate }()
	case <-ctx.Done():
		return false, ctx.Err()
	}

	c.mu.Lock()
	hadSession, current := c.hasSession, c.sessionGen
	c.mu.Unlock()
	if hadSession && current != seenGen {
		return false, nil
	}
	if !hadSession {
		err = c.bootstrap(ctx)
	} else {
		err = c.refreshOrBootstrap(ctx)
	}
	if err != nil {
		return false, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	c.sessionGen++
	if !hadSession && current == 0 {
		return false, nil
	}
	c.tokenRefreshes++
	return true, nil
}

// refreshOrBootstrap renews the token, or starts a new anonymous session when that fails.
// A challenge stops it at once: the caller has to pause.
func (c *Client) refreshOrBootstrap(ctx context.Context) error {
	err := c.refresh(ctx)
	if err == nil {
		return nil
	}
	if ClassifyBlock(err).IsChallenge() {
		// If renewal keeps being challenged, begin the next attempt with a new session.
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.refreshBlocks++; c.refreshBlocks >= 2 {
			c.refreshBlocks = 0
			c.hasSession = false
		}
		return err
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
	return c.acceptSession(resp, "session bootstrap failed")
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
	return c.acceptSession(resp, "session refresh failed")
}

// acceptSession stores the token a session request returned, or reports why it was refused.
// The website normally answers in HTML, so an HTML page only counts as a block on a refusal.
func (c *Client) acceptSession(resp *http.Response, failure string) error {
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, blockSniffBytes))
	if chErr := detectChallenge(resp.StatusCode, resp.Header, body, false); chErr != nil {
		return chErr
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &APIError{
			StatusCode: resp.StatusCode,
			RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After")),
			Message:    failure,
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
	c.refreshBlocks = 0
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

func parseRetryAfter(val string) time.Duration {
	val = strings.TrimSpace(val)
	if val == "" {
		return 0
	}
	if secs, err := strconv.Atoi(val); err == nil {
		return time.Duration(min(max(secs, 0), int(maxRetryAfter/time.Second))) * time.Second
	}
	if when, err := http.ParseTime(val); err == nil {
		return min(max(time.Until(when), 0), maxRetryAfter)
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
