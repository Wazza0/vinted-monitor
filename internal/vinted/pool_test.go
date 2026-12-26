package vinted

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// newProxiedPool routes one slot through each fake server, which answers as if it were Vinted.
func newProxiedPool(t *testing.T, exits ...*fakeVinted) *ClientPool {
	t.Helper()
	uk, _ := LookupMarket("uk")
	urls := make([]string, len(exits))
	for i, f := range exits {
		u, _ := url.Parse(f.URL)
		u.User = url.UserPassword("user", "hunter2")
		urls[i] = u.String()
	}
	pool, err := NewProxyClientPool(ClientConfig{Market: uk, WebBaseURL: "http://vinted.test", APIBaseURL: "http://vinted.test"}, urls)
	if err != nil {
		t.Fatal(err)
	}
	return pool
}

// expireCooldown fast-forwards one slot to the end of its rest.
func expireCooldown(p *ClientPool, slot int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.slots[slot].cooldownEnd = time.Now().Add(-time.Millisecond)
}

func fetch(p *ClientPool) (int, error) {
	_, _, idx, err := p.FetchCatalogDetailed(context.Background(), "page=1", 10*time.Minute)
	return idx, err
}

func restOf(p *ClientPool, slot int) time.Duration {
	st, _ := p.SlotStatus(slot)
	if st.CooldownUntil == nil {
		return 0
	}
	return time.Until(*st.CooldownUntil).Round(time.Minute)
}

func TestPoolQuarantinesAndRecoversThroughHalfOpen(t *testing.T) {
	bad, good := newFakeVinted(t), newFakeVinted(t)
	bad.catalogue = reply{403, map[string]string{"Content-Type": "application/json"}, dataDomeJSON}
	pool := newProxiedPool(t, bad, good)

	if idx, err := fetch(pool); idx != 0 || ClassifyBlock(err) != BlockDataDome {
		t.Fatalf("slot %d: %v", idx, err)
	}
	st, _ := pool.SlotStatus(0)
	if st.State != SlotCooldown || st.Healthy || st.BlockKind != BlockDataDome || st.ConsecBlocks != 1 || st.BlocksTotal != 1 || st.LastStatus != "challenge" {
		t.Fatalf("unexpected quarantine status: %+v", st)
	}
	if strings.Contains(st.Label+st.LastError, "hunter2") {
		t.Fatalf("status leaks the proxy password: %+v", st)
	}

	// While it rests, every request goes to the other proxy.
	sent := bad.catalogueN.Load()
	for range 5 {
		if idx, err := fetch(pool); idx != 1 || err != nil {
			t.Fatalf("slot %d: %v", idx, err)
		}
	}
	if bad.catalogueN.Load() != sent {
		t.Fatal("a resting proxy received traffic")
	}

	// Each failed probe doubles the rest: 10m, 20m, then the 30m cap.
	if got := restOf(pool, 0); got != 10*time.Minute {
		t.Fatalf("first rest = %s", got)
	}
	for i, want := range []time.Duration{20 * time.Minute, 30 * time.Minute, 30 * time.Minute} {
		expireCooldown(pool, 0)
		if st, _ := pool.SlotStatus(0); st.State != SlotHalfOpen || !st.Healthy {
			t.Fatalf("expected half_open after the rest, got %+v", st)
		}
		before := bad.catalogueN.Load()
		for range 4 {
			_, _ = fetch(pool)
		}
		if got := bad.catalogueN.Load() - before; got != 1 {
			t.Fatalf("round %d sent %d probes, want 1", i, got)
		}
		if got := restOf(pool, 0); got != want {
			t.Fatalf("rest after failed probe %d = %s, want %s", i+1, got, want)
		}
	}

	// A successful probe clears the streak but keeps the lifetime total.
	bad.set(func() { bad.catalogue = okReply })
	expireCooldown(pool, 0)
	for range 2 {
		if _, err := fetch(pool); err != nil {
			t.Fatal(err)
		}
	}
	st, _ = pool.SlotStatus(0)
	if st.State != SlotHealthy || st.ConsecBlocks != 0 || st.BlockKind != BlockNone || st.LastError != "" || st.BlocksTotal != 4 {
		t.Fatalf("unexpected status after recovery: %+v", st)
	}
	if total := pool.Status().Blocks; total != 4 {
		t.Fatalf("pool blocks total = %d, want 4", total)
	}
}

func TestHalfOpenAllowsOneProbeAtATime(t *testing.T) {
	f := newFakeVinted(t)
	pool := NewSingleClientPool(f.client(t))
	f.catalogue = reply{403, map[string]string{"Cf-Mitigated": "challenge"}, ""}
	if _, err := fetch(pool); ClassifyBlock(err) != BlockCloudflare {
		t.Fatal(err)
	}
	expireCooldown(pool, 0)

	before := f.catalogueN.Load()
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = fetch(pool)
		}()
	}
	wg.Wait()
	if got := f.catalogueN.Load() - before; got != 1 {
		t.Fatalf("10 callers sent %d probes, want 1", got)
	}
}

func TestDirectPoolSendsNothingWhileResting(t *testing.T) {
	for name, tc := range map[string]struct {
		reply reply
		kind  BlockKind
		rest  time.Duration
	}{
		"challenge":              {reply{403, map[string]string{"Cf-Mitigated": "challenge"}, ""}, BlockCloudflare, 10 * time.Minute},
		"longer retry after":     {reply{403, map[string]string{"Cf-Mitigated": "challenge", "Retry-After": "2700"}, ""}, BlockCloudflare, 45 * time.Minute},
		"rate limit with a wait": {reply{429, map[string]string{"Retry-After": "120"}, ""}, BlockRateLimit, 2 * time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeVinted(t)
			pool := NewSingleClientPool(f.client(t))
			f.catalogue = tc.reply
			if _, err := fetch(pool); ClassifyBlock(err) != tc.kind {
				t.Fatal(err)
			}
			if got := restOf(pool, 0); got != tc.rest {
				t.Fatalf("rest = %s, want %s", got, tc.rest)
			}
			sent := f.catalogueN.Load()
			idx, err := fetch(pool)
			var cooling *CoolingDownError
			if !errors.As(err, &cooling) || idx != -1 || cooling.Kind != tc.kind || f.catalogueN.Load() != sent {
				t.Fatalf("expected a hold without a request, got slot %d, %v", idx, err)
			}
			if ClassifyBlock(err) != BlockNone {
				t.Fatal("holding must not count as a new block")
			}
		})
	}
}

func TestDirectPoolToleratesIsolatedFailures(t *testing.T) {
	f := newFakeVinted(t)
	pool := NewSingleClientPool(f.client(t))
	f.catalogue = reply{200, nil, `{"code":99,"message":"Try later"}`}
	for i, want := range []time.Duration{0, 0, time.Minute} {
		if _, err := fetch(pool); ClassifyBlock(err) != BlockSoft {
			t.Fatal(err)
		}
		if got := restOf(pool, 0); got != want {
			t.Fatalf("rest after soft block %d = %s, want %s", i+1, got, want)
		}
	}
}

func TestBadRequestDoesNotBenchProxies(t *testing.T) {
	first, second := newFakeVinted(t), newFakeVinted(t)
	first.catalogue, second.catalogue = reply{status: 400}, reply{status: 400}
	pool := newProxiedPool(t, first, second)
	for range 4 {
		_, _ = fetch(pool)
	}
	if pool.HealthyCount() != 2 {
		t.Fatalf("a bad query rested %d proxies", 2-pool.HealthyCount())
	}
}

func TestCancelledRequestIsNotHeldAgainstTheSlot(t *testing.T) {
	f := newFakeVinted(t)
	pool := NewSingleClientPool(f.client(t))
	f.catalogue = reply{403, map[string]string{"Cf-Mitigated": "challenge"}, ""}
	_, _ = fetch(pool)
	expireCooldown(pool, 0)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, _, err := pool.FetchCatalogDetailed(ctx, "page=1", time.Minute); err == nil {
		t.Fatal("expected a cancelled request to fail")
	}
	if st, _ := pool.SlotStatus(0); st.State != SlotHalfOpen || st.BlocksTotal != 1 || st.Requests != 1 {
		t.Fatalf("cancelled probe changed the slot: %+v", st)
	}
	f.set(func() { f.catalogue = okReply })
	if _, err := fetch(pool); err != nil {
		t.Fatalf("the cancelled probe was never released: %v", err)
	}
}

func TestReloadKeepsCooldowns(t *testing.T) {
	exit := newFakeVinted(t)
	exit.catalogue = reply{403, map[string]string{"Cf-Mitigated": "challenge"}, ""}
	proxied := newProxiedPool(t, exit)
	_, _ = fetch(proxied)

	// Saving the proxy settings again keeps the rest.
	again := newProxiedPool(t, exit)
	again.InheritCooldowns(proxied)
	if again.HealthyCount() != 0 {
		t.Fatal("reload cleared a cooldown")
	}

	// So does switching to direct and back.
	direct := NewSingleClientPool(newFakeVinted(t).client(t))
	direct.InheritCooldowns(again)
	if direct.HealthyCount() != 1 {
		t.Fatal("a proxy's cooldown was applied to the direct connection")
	}
	back := newProxiedPool(t, exit)
	back.InheritCooldowns(direct)
	if back.HealthyCount() != 0 {
		t.Fatal("switching to direct and back cleared a cooldown")
	}
}

func TestRedactError(t *testing.T) {
	err := &url.Error{Op: "Get", URL: "https://api.test/items?search_text=private", Err: errors.New("dial socks5://user:hunter2@10.0.0.1:1080: refused")}
	got := RedactError(err)
	if strings.Contains(got, "hunter2") || strings.Contains(got, "private") || !strings.Contains(got, "refused") {
		t.Fatalf("RedactError = %q", got)
	}
}

func TestLateRepliesDoNotChangeARest(t *testing.T) {
	f := newFakeVinted(t)
	pool := NewSingleClientPool(f.client(t))
	challenge := &ChallengeError{StatusCode: 403, Provider: ProviderDataDome}
	record := func(err error) {
		pool.recordResult(0, PollMetrics{StatusCode: 200}, err, 10*time.Minute, false)
	}
	record(challenge)
	record(challenge) // Both requests left before the first reply came back.
	record(nil)
	st, _ := pool.SlotStatus(0)
	if st.State != SlotCooldown || st.ConsecBlocks != 1 || st.BlocksTotal != 2 || restOf(pool, 0) != 10*time.Minute {
		t.Fatalf("late replies changed the rest: %+v", st)
	}
	record(&APIError{StatusCode: 429, RetryAfter: 20 * time.Minute})
	if got := restOf(pool, 0); got != 20*time.Minute {
		t.Fatalf("a longer Retry-After was ignored: %s", got)
	}

	sent := f.catalogueN.Load()
	_, _, err := pool.FetchOnSlot(context.Background(), 0, "page=2", time.Minute)
	var cooling *CoolingDownError
	if !errors.As(err, &cooling) || f.catalogueN.Load() != sent {
		t.Fatalf("a catch-up page was sent during a rest: %v", err)
	}
}
