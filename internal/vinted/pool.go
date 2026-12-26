package vinted

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"
)

// ProxySlotStatus reports live health and telemetry for one client slot in a ClientPool.
type ProxySlotStatus struct {
	Label         string     `json:"label"`
	Healthy       bool       `json:"healthy"`
	Requests      int64      `json:"requests"`
	Errors        int64      `json:"errors"`
	LastLatencyMS int64      `json:"last_latency_ms,omitempty"`
	LastStatus    string     `json:"last_status"`
	CooldownUntil *time.Time `json:"cooldown_until,omitempty"`
}

// PoolStatus summarizes the active client pool for one market or feed.
type PoolStatus struct {
	Total   int               `json:"total"`
	Healthy int               `json:"healthy"`
	Proxied bool              `json:"proxied"`
	Slots   []ProxySlotStatus `json:"slots,omitempty"`
}

type poolSlot struct {
	client       *Client
	label        string
	proxied      bool
	requests     int64
	errCount     int64
	consecErrors int
	lastLatency  time.Duration
	lastStatus   string
	cooldownEnd  time.Time
}

// ClientPool manages one or more *Client instances (direct or per-proxy) for a
// single market, distributing polls round-robin across healthy slots while keeping
// each proxy's HTTP/2 transport, session cookies, and rate/challenge cooldown isolated.
type ClientPool struct {
	market Market

	mu    sync.Mutex
	slots []*poolSlot
	next  int
}

// NewSingleClientPool wraps one existing *Client as a 1-slot direct pool.
func NewSingleClientPool(c *Client) *ClientPool {
	return &ClientPool{
		market: c.Market(),
		slots: []*poolSlot{{
			client:     c,
			label:      "direct",
			lastStatus: "ready",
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
			lastStatus: "ready",
		})
	}
	return &ClientPool{
		market: baseCfg.Market,
		slots:  slots,
	}, nil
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
		if now.After(s.cooldownEnd) {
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
		if !now.Before(s.cooldownEnd) {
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
		healthy := !now.Before(s.cooldownEnd)
		if healthy {
			out.Healthy++
		}
		var cd *time.Time
		if !healthy {
			t := s.cooldownEnd.UTC()
			cd = &t
		}
		out.Slots[i] = ProxySlotStatus{
			Label:         s.label,
			Healthy:       healthy,
			Requests:      s.requests,
			Errors:        s.errCount,
			LastLatencyMS: s.lastLatency.Milliseconds(),
			LastStatus:    s.lastStatus,
			CooldownUntil: cd,
		}
	}
	return out
}

// Acquire picks the next healthy client round-robin. If every slot is in cooldown,
// it returns the slot whose cooldown expires soonest along with remaining wait time.
func (p *ClientPool) Acquire() (client *Client, slotIndex int, allCoolingDown bool, minWait time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.slots) == 0 {
		return nil, -1, false, 0
	}
	now := time.Now()
	n := len(p.slots)
	for i := 0; i < n; i++ {
		idx := (p.next + i) % n
		s := p.slots[idx]
		if !now.Before(s.cooldownEnd) {
			p.next = (idx + 1) % n
			return s.client, idx, false, 0
		}
	}

	// All slots are cooling down: select the soonest to recover.
	bestIdx := 0
	bestWait := p.slots[0].cooldownEnd.Sub(now)
	for i := 1; i < n; i++ {
		if w := p.slots[i].cooldownEnd.Sub(now); w < bestWait {
			bestIdx = i
			bestWait = w
		}
	}
	if bestWait < 0 {
		bestWait = 0
	}
	p.next = (bestIdx + 1) % n
	return p.slots[bestIdx].client, bestIdx, true, bestWait
}

// FetchCatalogDetailed executes a single catalog GET on the next healthy slot,
// updating that slot's isolated cooldown and telemetry. Returns the chosen slot
// index so follow-up catch-up pages stay pinned to the same slot/session.
func (p *ClientPool) FetchCatalogDetailed(
	ctx context.Context,
	encodedQuery string,
	challengeCooldown time.Duration,
) (*CatalogResponse, PollMetrics, int, error) {
	client, idx, _, _ := p.Acquire()
	if client == nil {
		return nil, PollMetrics{}, -1, errors.New("proxy pool has no clients")
	}
	resp, metrics, err := p.FetchOnSlot(ctx, idx, encodedQuery, challengeCooldown)
	return resp, metrics, idx, err
}

// FetchOnSlot executes a catalog GET on a specific slot index (used to pin
// pagination.time catch-up pages to the same proxy session as page 1).
func (p *ClientPool) FetchOnSlot(
	ctx context.Context,
	slotIndex int,
	encodedQuery string,
	challengeCooldown time.Duration,
) (*CatalogResponse, PollMetrics, error) {
	p.mu.Lock()
	if slotIndex < 0 || slotIndex >= len(p.slots) {
		p.mu.Unlock()
		return nil, PollMetrics{}, fmt.Errorf("invalid proxy slot index %d", slotIndex)
	}
	client := p.slots[slotIndex].client
	p.mu.Unlock()

	resp, metrics, err := client.FetchCatalogDetailed(ctx, encodedQuery)
	p.recordResult(slotIndex, metrics, err, challengeCooldown)
	return resp, metrics, err
}

func (p *ClientPool) recordResult(slotIndex int, metrics PollMetrics, err error, challengeCooldown time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if slotIndex < 0 || slotIndex >= len(p.slots) {
		return
	}
	s := p.slots[slotIndex]
	s.requests++
	if metrics.Latency > 0 {
		s.lastLatency = metrics.Latency
	}
	if err == nil {
		s.consecErrors = 0
		s.lastStatus = "ok"
		s.cooldownEnd = time.Time{}
		return
	}

	s.errCount++
	s.consecErrors++

	// Only isolate per-slot cooldowns when the pool has multiple slots; single-slot
	// pacing is already handled cleanly by the feed's AIMD pacer.
	multi := len(p.slots) > 1
	var chErr *ChallengeError
	var apiErr *APIError
	switch {
	case errors.As(err, &chErr):
		s.lastStatus = "challenge"
		if multi {
			cd := challengeCooldown
			if cd <= 0 {
				cd = 5 * time.Minute
			}
			s.cooldownEnd = time.Now().Add(cd)
		}
	case errors.As(err, &apiErr):
		if apiErr.StatusCode == http.StatusTooManyRequests {
			s.lastStatus = "throttled"
			if multi {
				cd := apiErr.RetryAfter
				if cd < 15*time.Second {
					cd = time.Duration(min(s.consecErrors, 4)) * 15 * time.Second
				}
				s.cooldownEnd = time.Now().Add(cd)
			}
		} else {
			s.lastStatus = fmt.Sprintf("http %d", apiErr.StatusCode)
			if multi && apiErr.StatusCode >= 500 {
				cd := time.Duration(min(s.consecErrors, 4)) * 10 * time.Second
				s.cooldownEnd = time.Now().Add(cd)
			}
		}
	default:
		s.lastStatus = "error"
		if multi {
			// Progressive cooldown for dead/unreachable proxy: 5s, 10s, 20s, 40s, 60s.
			shift := min(s.consecErrors-1, 4)
			cd := min(5*time.Second<<shift, 60*time.Second)
			s.cooldownEnd = time.Now().Add(cd)
		}
	}
}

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
