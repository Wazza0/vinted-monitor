package vinted

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sync"
	"time"
)

// SlotState is a slot's position in the circuit breaker.
type SlotState string

const (
	// SlotHealthy takes traffic normally.
	SlotHealthy SlotState = "healthy"
	// SlotCooldown is resting after a failure and gets no traffic at all.
	SlotCooldown SlotState = "cooldown"
	// SlotHalfOpen has finished resting. One request decides whether it recovers.
	SlotHalfOpen SlotState = "half_open"
)

// probePoll is how long a caller waits when another request is already probing a slot.
const probePoll = time.Second

// CoolingDownError reports that nothing was sent, because every slot is still resting.
type CoolingDownError struct {
	Until time.Time
	// Kind is the block that caused the rest, or BlockNone after ordinary failures.
	Kind BlockKind
}

func (e *CoolingDownError) Error() string {
	return fmt.Sprintf("%s; next attempt in %s", e.Reason(), max(time.Until(e.Until), 0).Round(time.Second))
}

// Reason says why the client is resting, without the remaining time.
func (e *CoolingDownError) Reason() string {
	reason := "repeated errors"
	switch {
	case e.Kind.IsChallenge():
		reason = "a verification challenge"
	case e.Kind == BlockRateLimit:
		reason = "a rate limit"
	case e.Kind != BlockNone:
		reason = "a refused session"
	}
	return "paused after " + reason
}

// ProxySlotStatus reports live health and telemetry for one client slot in a ClientPool.
type ProxySlotStatus struct {
	Label string `json:"label"`
	// Healthy is true whenever the slot can be used, including for its recovery probe.
	Healthy       bool       `json:"healthy"`
	State         SlotState  `json:"state"`
	Requests      int64      `json:"requests"`
	Errors        int64      `json:"errors"`
	LastLatencyMS int64      `json:"last_latency_ms,omitempty"`
	LastStatus    string     `json:"last_status"`
	CooldownUntil *time.Time `json:"cooldown_until,omitempty"`
	// BlockKind is the block behind the current streak, and is empty once a request succeeds.
	BlockKind      BlockKind `json:"block_kind,omitempty"`
	ConsecBlocks   int       `json:"consec_blocks,omitempty"`
	BlocksTotal    int64     `json:"blocks_total,omitempty"`
	LastError      string    `json:"last_error,omitempty"`
	TokenRefreshes int64     `json:"token_refreshes,omitempty"`
}

// PoolStatus summarizes the active client pool for one market or feed.
type PoolStatus struct {
	Total   int               `json:"total"`
	Healthy int               `json:"healthy"`
	Proxied bool              `json:"proxied"`
	Blocks  int64             `json:"blocks_total,omitempty"`
	Slots   []ProxySlotStatus `json:"slots,omitempty"`
}

type poolSlot struct {
	client  *Client
	label   string
	proxied bool
	// key identifies the exit address across reloads. It can hold credentials, so it is
	// never logged or returned.
	key     string
	probing bool
	slotHealth
}

// slotHealth is the part of a slot that belongs to its exit address and so survives a reload.
type slotHealth struct {
	requests     int64
	errCount     int64
	consecErrors int
	lastLatency  time.Duration
	lastStatus   string
	lastError    string
	cooldownEnd  time.Time
	blockKind    BlockKind
	consecBlocks int
	blocksTotal  int64
}

func (s *poolSlot) state(now time.Time) SlotState {
	switch {
	case s.cooldownEnd.IsZero():
		return SlotHealthy
	case now.Before(s.cooldownEnd):
		return SlotCooldown
	default:
		return SlotHalfOpen
	}
}

// ClientPool manages one or more *Client instances (direct or per-proxy) for a
// single market, distributing polls round-robin across healthy slots while keeping
// each proxy's HTTP/2 transport, session cookies, and rate/challenge cooldown isolated.
type ClientPool struct {
	market Market

	mu    sync.Mutex
	slots []*poolSlot
	next  int
	// benched remembers resting addresses that a reload removed, so that switching proxies
	// off and on again cannot cut a cooldown short.
	benched map[string]slotHealth
}

// NewSingleClientPool wraps one existing *Client as a 1-slot direct pool.
func NewSingleClientPool(c *Client) *ClientPool {
	return &ClientPool{
		market: c.Market(),
		slots: []*poolSlot{{
			client:     c,
			label:      "direct",
			key:        "direct",
			slotHealth: slotHealth{lastStatus: "ready"},
		}},
	}
}

// NewProxyClientPool creates one persistent Client per proxy URL, each with its
// own HTTP/2 transport and session cookie jar.
func NewProxyClientPool(baseCfg ClientConfig, proxyURLs []string) (*ClientPool, error) {
	if len(proxyURLs) == 0 {
		c, err := NewClient(baseCfg)
		if err != nil {
			return nil, err
		}
		return NewSingleClientPool(c), nil
	}

	slots := make([]*poolSlot, 0, len(proxyURLs))
	for _, raw := range proxyURLs {
		tr, err := NewTransportForProxy(raw)
		if err != nil {
			return nil, fmt.Errorf("proxy %q: %w", RedactProxyURL(raw), err)
		}
		cfg := baseCfg
		cfg.Transport = tr
		cfg.HTTPClient = nil
		c, err := NewClient(cfg)
		if err != nil {
			return nil, fmt.Errorf("proxy %q client: %w", RedactProxyURL(raw), err)
		}
		slots = append(slots, &poolSlot{
			client:     c,
			label:      RedactProxyURL(raw),
			proxied:    true,
			key:        raw,
			slotHealth: slotHealth{lastStatus: "ready"},
		})
	}
	return &ClientPool{
		market: baseCfg.Market,
		slots:  slots,
	}, nil
}

// InheritCooldowns carries every unfinished cooldown over from the pool this one replaces.
func (p *ClientPool) InheritCooldowns(old *ClientPool) {
	if old == nil || old == p {
		return
	}
	now := time.Now()
	resting := make(map[string]slotHealth)
	old.mu.Lock()
	for key, health := range old.benched {
		if now.Before(health.cooldownEnd) {
			resting[key] = health
		}
	}
	for _, s := range old.slots {
		if s.state(now) == SlotCooldown {
			resting[s.key] = s.slotHealth
		}
	}
	old.mu.Unlock()

	p.mu.Lock()
	defer p.mu.Unlock()
	for _, s := range p.slots {
		if health, ok := resting[s.key]; ok {
			s.slotHealth = health
			delete(resting, s.key)
		}
	}
	p.benched = resting
}

// Market returns the market bound to this pool.
func (p *ClientPool) Market() Market {
	return p.market
}

// WebBaseURL returns the canonical web origin for item URLs.
func (p *ClientPool) WebBaseURL() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.slots) == 0 {
		return p.market.WebBaseURL()
	}
	return p.slots[0].client.WebBaseURL()
}

// CatalogEndpoint returns the active catalogue endpoint URL from the primary healthy slot.
func (p *ClientPool) CatalogEndpoint() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	for _, s := range p.slots {
		if s.state(now) != SlotCooldown {
			return s.client.CatalogEndpoint()
		}
	}
	if len(p.slots) > 0 {
		return p.slots[0].client.CatalogEndpoint()
	}
	return p.market.APIBaseURL() + "/svc-catalogue/items"
}

// Size returns the total number of client slots in the pool.
func (p *ClientPool) Size() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.slots)
}

// IsProxied reports whether the pool routes traffic through configured proxies.
func (p *ClientPool) IsProxied() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.slots) > 0 && p.slots[0].proxied
}

// HealthyCount returns how many slots are currently outside cooldown.
func (p *ClientPool) HealthyCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	n := 0
	for _, s := range p.slots {
		if s.state(now) != SlotCooldown {
			n++
		}
	}
	return n
}

// Status returns a race-safe snapshot of all pool slots.
func (p *ClientPool) Status() PoolStatus {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	out := PoolStatus{
		Total:   len(p.slots),
		Proxied: len(p.slots) > 0 && p.slots[0].proxied,
		Slots:   make([]ProxySlotStatus, len(p.slots)),
	}
	for i, s := range p.slots {
		out.Slots[i] = s.status(now)
		out.Blocks += s.blocksTotal
		if out.Slots[i].Healthy {
			out.Healthy++
		}
	}
	return out
}

// SlotStatus returns a snapshot of one slot.
func (p *ClientPool) SlotStatus(slotIndex int) (ProxySlotStatus, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if slotIndex < 0 || slotIndex >= len(p.slots) {
		return ProxySlotStatus{}, false
	}
	return p.slots[slotIndex].status(time.Now()), true
}

func (s *poolSlot) status(now time.Time) ProxySlotStatus {
	st := ProxySlotStatus{
		Label:          s.label,
		State:          s.state(now),
		Requests:       s.requests,
		Errors:         s.errCount,
		LastLatencyMS:  s.lastLatency.Milliseconds(),
		LastStatus:     s.lastStatus,
		BlockKind:      s.blockKind,
		ConsecBlocks:   s.consecBlocks,
		BlocksTotal:    s.blocksTotal,
		LastError:      s.lastError,
		TokenRefreshes: s.client.TokenRefreshes(),
	}
	st.Healthy = st.State != SlotCooldown
	if !st.Healthy {
		until := s.cooldownEnd.UTC()
		st.CooldownUntil = &until
	}
	return st
}

// acquire picks the next usable slot round-robin and marks a half-open one as being probed.
// When nothing is usable it returns a *CoolingDownError and the caller must not send.
func (p *ClientPool) acquire() (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.slots) == 0 {
		return -1, errors.New("proxy pool has no clients")
	}
	now := time.Now()
	rest := &CoolingDownError{}
	for i := range p.slots {
		idx := (p.next + i) % len(p.slots)
		s := p.slots[idx]
		until := s.cooldownEnd
		switch s.state(now) {
		case SlotHealthy:
			p.next = (idx + 1) % len(p.slots)
			return idx, nil
		case SlotHalfOpen:
			if !s.probing {
				s.probing = true
				p.next = (idx + 1) % len(p.slots)
				return idx, nil
			}
			until = now.Add(probePoll)
		}
		if rest.Until.IsZero() || until.Before(rest.Until) {
			rest.Until, rest.Kind = until, s.blockKind
		}
	}
	return -1, rest
}

// Do runs one request on the next usable slot and updates that slot's health.
// It returns the slot index, or -1 with a *CoolingDownError when every slot is resting.
func (p *ClientPool) Do(
	ctx context.Context,
	challengeCooldown time.Duration,
	request func(context.Context, *Client) (PollMetrics, error),
) (PollMetrics, int, error) {
	idx, err := p.acquire()
	if err != nil {
		return PollMetrics{}, -1, err
	}
	metrics, err := p.runOnSlot(ctx, idx, challengeCooldown, request)
	return metrics, idx, err
}

func (p *ClientPool) runOnSlot(
	ctx context.Context,
	slotIndex int,
	challengeCooldown time.Duration,
	request func(context.Context, *Client) (PollMetrics, error),
) (PollMetrics, error) {
	p.mu.Lock()
	if slotIndex < 0 || slotIndex >= len(p.slots) {
		p.mu.Unlock()
		return PollMetrics{}, fmt.Errorf("invalid proxy slot index %d", slotIndex)
	}
	slot := p.slots[slotIndex]
	if now := time.Now(); slot.state(now) == SlotCooldown {
		// Another request was blocked since this slot was chosen.
		rest := &CoolingDownError{Until: slot.cooldownEnd, Kind: slot.blockKind}
		slot.probing = false
		p.mu.Unlock()
		return PollMetrics{}, rest
	}
	client := slot.client
	p.mu.Unlock()

	metrics, err := request(ctx, client)
	// A caller that gave up says nothing about the health of the slot.
	abandoned := err != nil && errors.Is(ctx.Err(), context.Canceled)
	p.recordResult(slotIndex, metrics, err, challengeCooldown, abandoned)
	return metrics, err
}

// FetchCatalogDetailed executes a single catalog GET on the next healthy slot,
// updating that slot's isolated cooldown and telemetry. Returns the chosen slot
// index so follow-up catch-up pages stay pinned to the same slot/session.
func (p *ClientPool) FetchCatalogDetailed(
	ctx context.Context,
	encodedQuery string,
	challengeCooldown time.Duration,
) (resp *CatalogResponse, metrics PollMetrics, slotIndex int, err error) {
	metrics, slotIndex, err = p.Do(ctx, challengeCooldown, func(ctx context.Context, c *Client) (m PollMetrics, err error) {
		resp, m, err = c.FetchCatalogDetailed(ctx, encodedQuery)
		return m, err
	})
	return resp, metrics, slotIndex, err
}

// FetchOnSlot executes a catalog GET on a specific slot index (used to pin
// pagination.time catch-up pages to the same proxy session as page 1).
func (p *ClientPool) FetchOnSlot(
	ctx context.Context,
	slotIndex int,
	encodedQuery string,
	challengeCooldown time.Duration,
) (resp *CatalogResponse, metrics PollMetrics, err error) {
	metrics, err = p.runOnSlot(ctx, slotIndex, challengeCooldown, func(ctx context.Context, c *Client) (m PollMetrics, err error) {
		resp, m, err = c.FetchCatalogDetailed(ctx, encodedQuery)
		return m, err
	})
	return resp, metrics, err
}

func (p *ClientPool) recordResult(slotIndex int, metrics PollMetrics, err error, challengeCooldown time.Duration, abandoned bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.slots[slotIndex]
	s.probing = false
	if abandoned {
		return
	}
	s.requests++
	if metrics.Latency > 0 {
		s.lastLatency = metrics.Latency
	}
	kind := ClassifyBlock(err)
	if s.state(time.Now()) == SlotCooldown {
		// This request left before the block that the slot is resting from, so it neither
		// ends that rest nor makes it longer, unless the server asks for more time.
		if err != nil {
			s.errCount++
		}
		if kind != BlockNone {
			s.blocksTotal++
			if until := time.Now().Add(RetryAfterOf(err)); until.After(s.cooldownEnd) {
				s.cooldownEnd = until
			}
		}
		return
	}
	if err == nil {
		s.lastStatus = "ok"
		s.lastError = ""
		s.consecErrors = 0
		s.consecBlocks = 0
		s.blockKind = BlockNone
		s.cooldownEnd = time.Time{}
		return
	}

	s.errCount++
	s.consecErrors++
	s.lastError = RedactError(err)
	if kind != BlockNone {
		s.blockKind = kind
		s.consecBlocks++
		s.blocksTotal++
	}
	var apiErr *APIError
	switch {
	case kind.IsChallenge():
		s.lastStatus = "challenge"
	case kind == BlockRateLimit:
		s.lastStatus = "throttled"
	case errors.As(err, &apiErr):
		s.lastStatus = fmt.Sprintf("http %d", apiErr.StatusCode)
	default:
		s.lastStatus = "error"
	}

	rest := s.restAfter(err, kind, challengeCooldown, len(p.slots) == 1)
	if rest > 0 {
		s.cooldownEnd = time.Now().Add(rest)
	} else if !s.cooldownEnd.IsZero() {
		// The probe reached Vinted but failed for an unrelated reason, so the slot is usable.
		s.cooldownEnd = time.Time{}
	}
}

// restAfter decides how long a slot rests after a failure. Zero leaves it in use.
//
// A lone slot has nothing to hand over to, so its feeds slow down through their own pacer
// and it only rests when a pause was asked for or the same refusal keeps coming back.
func (s *poolSlot) restAfter(err error, kind BlockKind, challengeCooldown time.Duration, alone bool) time.Duration {
	retryAfter := RetryAfterOf(err)
	switch {
	case kind.IsChallenge():
		if challengeCooldown <= 0 {
			challengeCooldown = 5 * time.Minute
		}
		return max(escalate(challengeCooldown, s.consecBlocks), retryAfter)
	case alone && kind == BlockRateLimit:
		return retryAfter
	case alone && kind != BlockNone:
		if s.consecBlocks < 3 {
			return 0
		}
		return max(escalate(time.Minute, s.consecBlocks-2), retryAfter)
	case alone:
		return 0
	case kind != BlockNone:
		return max(escalate(15*time.Second, s.consecBlocks), retryAfter)
	}

	var apiErr *APIError
	if errors.As(err, &apiErr) {
		if apiErr.StatusCode < 500 {
			return 0 // The request itself was wrong, which no other slot would fix.
		}
		return max(time.Duration(min(s.consecErrors, 4))*10*time.Second, retryAfter)
	}
	// An unreachable proxy: 5s, 10s, 20s, 40s, then every minute.
	return min(5*time.Second<<min(s.consecErrors-1, 4), time.Minute)
}

// RedactError shortens an error for logs and display. It drops the request URL, which holds
// the user's search, and masks any credentials.
func RedactError(err error) string {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		err = urlErr.Err
	}
	return compactBody([]byte(credentialPattern.ReplaceAllString(err.Error(), "://***@")))
}

var credentialPattern = regexp.MustCompile(`://[^/\s@]+@`)

// CloseIdleConnections closes idle sockets across every slot transport.
func (p *ClientPool) CloseIdleConnections() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, s := range p.slots {
		if s.client != nil && s.client.httpClient != nil {
			s.client.httpClient.CloseIdleConnections()
		}
	}
}
