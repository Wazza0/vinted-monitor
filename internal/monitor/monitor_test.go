package monitor

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wazza0/vinted-monitor/internal/config"
	"github.com/Wazza0/vinted-monitor/internal/matcher"
	"github.com/Wazza0/vinted-monitor/internal/vinted"
)

type captureEmitter struct {
	mu     sync.Mutex
	events []Event
}

func (c *captureEmitter) Emit(ev Event) {
	c.mu.Lock()
	c.events = append(c.events, ev)
	c.mu.Unlock()
}

func (c *captureEmitter) list() []Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]Event, len(c.events))
	copy(out, c.events)
	return out
}

func TestBuildFeedsConsolidatesBroadPerMarket(t *testing.T) {
	watches := []config.WatchConfig{
		{Name: "w1", Market: "uk", Mode: config.ModeBroad, PerPage: 24, Brands: []string{"Nike"}},
		{Name: "w2", Market: "uk", Mode: config.ModeBroad, PerPage: 96, Brands: []string{"Adidas"}},
		{Name: "w3", Market: "fr", Mode: config.ModeBroad, PerPage: 48},
		{Name: "w4", Market: "uk", Mode: config.ModeQuery, PerPage: 24, Query: config.QueryConfig{SearchText: "stussy"}},
	}
	feeds, err := BuildFeeds(watches)
	if err != nil {
		t.Fatalf("build feeds: %v", err)
	}
	if len(feeds) != 3 {
		t.Fatalf("expected 3 feeds (uk-broad, fr-broad, uk-query), got %d", len(feeds))
	}
	if feeds[0].PerPage != 96 || len(feeds[0].Rules) != 2 {
		t.Fatalf("expected consolidated uk broad feed per_page=96 rules=2, got %+v", feeds[0])
	}
}

func TestPacerBackoffAndRecovery(t *testing.T) {
	p := NewPacer(100*time.Millisecond, 500*time.Millisecond, 0, 2)
	if got := p.OnThrottle(0); got != 200*time.Millisecond {
		t.Fatalf("expected 200ms backoff, got %s", got)
	}
	if got := p.OnThrottle(350 * time.Millisecond); got != 400*time.Millisecond {
		t.Fatalf("expected 400ms backoff (larger than Retry-After), got %s", got)
	}
	if got := p.OnThrottle(900 * time.Millisecond); got != 900*time.Millisecond {
		t.Fatalf("expected Retry-After 900ms honored, got %s", got)
	}
	if p.Current() != 500*time.Millisecond {
		t.Fatalf("expected current clamped at 500ms, got %s", p.Current())
	}
	p.OnSuccess()
	if got := p.OnSuccess(); got >= 500*time.Millisecond {
		t.Fatalf("expected interval step-down after streak, got %s", got)
	}
}

func TestRunnerSeedsThenFansOutNewItems(t *testing.T) {
	var call atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.WriteHeader(http.StatusOK)
		case "/svc-catalogue/items":
			n := call.Add(1)
			items := []vinted.Item{{
				ID:      1,
				Title:   "Old Nike Tee",
				URL:     "/items/1-old",
				Price:   vinted.Money{Amount: "15.00", CurrencyCode: "GBP"},
				ItemBox: vinted.ItemBox{FirstLine: "Nike"},
			}}
			if n >= 2 {
				items = append([]vinted.Item{{
					ID:      2,
					Title:   "New Nike Jacket",
					URL:     "/items/2-new",
					Price:   vinted.Money{Amount: "25.00", CurrencyCode: "GBP"},
					ItemBox: vinted.ItemBox{FirstLine: "Nike"},
				}}, items...)
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(vinted.CatalogResponse{Items: items})
		}
	}))
	defer srv.Close()

	cfg := &config.Config{
		Watches: []config.WatchConfig{
			{Name: "all-nike", Market: "uk", Brands: []string{"Nike"}},
			{Name: "jackets", Market: "uk", IncludeAny: []string{"jacket"}},
		},
	}
	cfg.ApplyDefaults()
	cfg.Pacing.Interval.Duration = 15 * time.Millisecond
	cfg.Pacing.MaxInterval.Duration = 50 * time.Millisecond
	cfg.Pacing.JitterRatio = 0

	emitter := &captureEmitter{}
	runner, err := NewRunner(cfg, emitter, nil, func(m vinted.Market) (*vinted.Client, error) {
		return vinted.NewClient(vinted.ClientConfig{
			Market:     m,
			WebBaseURL: srv.URL,
			APIBaseURL: srv.URL,
			HTTPClient: srv.Client(),
		})
	})
	if err != nil {
		t.Fatalf("new runner: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Millisecond)
	defer cancel()
	runner.Run(ctx)

	events := emitter.list()
	if len(events) != 2 {
		t.Fatalf("expected 2 fanned-out events for item 2 (no seeded item 1), got %d: %+v", len(events), events)
	}
	if events[0].Item.ID != 2 || events[1].Item.ID != 2 {
		t.Fatalf("expected only item 2 emitted, got %+v", events)
	}
}

func TestPacerUpdateAndSnapshot(t *testing.T) {
	p := NewPacer(100*time.Millisecond, 1000*time.Millisecond, 0, 2)
	p.OnThrottle(0) // current -> 200ms
	p.OnThrottle(0) // current -> 400ms

	// Raise floor above current -> current clamps up to 500ms.
	p.Update(500*time.Millisecond, 800*time.Millisecond, 0, 3)
	snap := p.Snapshot()
	if snap.Current != 500*time.Millisecond || snap.Floor != 500*time.Millisecond || snap.Ceiling != 800*time.Millisecond {
		t.Fatalf("unexpected snapshot after floor raise: %+v", snap)
	}

	// Lower ceiling below current -> current clamps down to 300ms.
	p.Update(50*time.Millisecond, 300*time.Millisecond, 0, 2)
	snap = p.Snapshot()
	if snap.Current != 300*time.Millisecond || snap.Ceiling != 300*time.Millisecond {
		t.Fatalf("unexpected snapshot after ceiling lower: %+v", snap)
	}
}

func TestAdaptivePerPageLifecycle(t *testing.T) {
	var seenPerPages []int
	var nextMode atomic.Int32 // 0=low-churn, 1=429-error, 2=high-saturation
	var idSeq atomic.Int64
	idSeq.Store(100)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.WriteHeader(http.StatusOK)
		case "/svc-catalogue/items":
			pp, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
			seenPerPages = append(seenPerPages, pp)

			switch nextMode.Load() {
			case 1:
				w.WriteHeader(http.StatusTooManyRequests)
				return
			case 2:
				// Return >= activePerPage items, all brand new (100% saturation).
				items := make([]vinted.Item, 0, pp)
				for i := 0; i < pp; i++ {
					id := idSeq.Add(1)
					items = append(items, vinted.Item{
						ID:    id,
						Title: fmt.Sprintf("Item %d", id),
						URL:   fmt.Sprintf("/items/%d", id),
						Price: vinted.Money{Amount: "10.00", CurrencyCode: "GBP"},
					})
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(vinted.CatalogResponse{Items: items})
				return
			default:
				// Low churn: return 1 constant item (ID 1).
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(vinted.CatalogResponse{
					Items: []vinted.Item{{
						ID:    1,
						Title: "Static Item",
						URL:   "/items/1",
						Price: vinted.Money{Amount: "10.00", CurrencyCode: "GBP"},
					}},
				})
			}
		}
	}))
	defer srv.Close()

	cfg := &config.Config{
		Pacing: config.PacingConfig{
			Interval:        config.Duration{Duration: 10 * time.Millisecond},
			MaxInterval:     config.Duration{Duration: 50 * time.Millisecond},
			JitterRatio:     0,
			StepDownAfter:   2,
			AdaptivePerPage: true,
			MinPerPage:      4,
		},
		Watches: []config.WatchConfig{
			{Name: "w1", Market: "uk", Mode: config.ModeBroad, PerPage: 16},
		},
	}
	cfg.ApplyDefaults()

	runner, err := NewRunner(cfg, &captureEmitter{}, nil, func(m vinted.Market) (*vinted.Client, error) {
		return vinted.NewClient(vinted.ClientConfig{
			Market:     m,
			WebBaseURL: srv.URL,
			APIBaseURL: srv.URL,
			HTTPClient: srv.Client(),
		})
	})
	if err != nil {
		t.Fatalf("new runner: %v", err)
	}

	af := runner.active["uk|broad"]
	seen := matcher.NewSeenSet(100)
	ctx := context.Background()

	poll := func(emit bool) error {
		pacing, _, dedupCap, _ := runner.snapshotSettings()
		_, _, err := runner.pollOnce(ctx, af, seen, emit, pacing, dedupCap)
		return err
	}

	// Poll 1 (seed): uses configured 16; does not increment lowChurnStreak.
	if err := poll(false); err != nil {
		t.Fatalf("seed poll: %v", err)
	}
	// Poll 2 (low churn 1/2): stays 16.
	if err := poll(true); err != nil {
		t.Fatalf("poll 2: %v", err)
	}
	// Poll 3 (low churn 2/2): steps down 16 -> 8.
	if err := poll(true); err != nil {
		t.Fatalf("poll 3: %v", err)
	}
	if st := runner.Status()[0]; st.ActivePerPage != 8 {
		t.Fatalf("expected ActivePerPage=8 after first step-down, got %d", st.ActivePerPage)
	}

	// Poll 4 (low churn 1/2 at 8), then Poll 5 (429 error) resets lowChurnStreak.
	if err := poll(true); err != nil {
		t.Fatalf("poll 4: %v", err)
	}
	nextMode.Store(1)
	if err := poll(true); err == nil {
		t.Fatal("expected 429 error on poll 5")
	}
	// Poll 6 (low churn 1/2 again because streak was reset): must still be 8.
	nextMode.Store(0)
	if err := poll(true); err != nil {
		t.Fatalf("poll 6: %v", err)
	}
	if st := runner.Status()[0]; st.ActivePerPage != 8 {
		t.Fatalf("expected ActivePerPage=8 (streak reset on error), got %d", st.ActivePerPage)
	}
	// Poll 7 (low churn 2/2): steps down 8 -> 4 (MinPerPage).
	if err := poll(true); err != nil {
		t.Fatalf("poll 7: %v", err)
	}
	if st := runner.Status()[0]; st.ActivePerPage != 4 {
		t.Fatalf("expected ActivePerPage=4, got %d", st.ActivePerPage)
	}

	// Poll 8 (high saturation at 4): steps up 4 -> 8 immediately.
	nextMode.Store(2)
	if err := poll(true); err != nil {
		t.Fatalf("poll 8: %v", err)
	}
	if st := runner.Status()[0]; st.ActivePerPage != 8 {
		t.Fatalf("expected ActivePerPage=8 after saturation step-up, got %d", st.ActivePerPage)
	}

	// ReloadPacing with higher MinPerPage clamps ActivePerPage up to 12.
	p2 := cfg.Pacing
	p2.MinPerPage = 12
	runner.ReloadPacing(p2, cfg.ChallengeCooldown.Duration)
	if st := runner.Status()[0]; st.ActivePerPage != 12 {
		t.Fatalf("expected ActivePerPage clamped to 12, got %d", st.ActivePerPage)
	}

	// ReloadPacing disabling AdaptivePerPage resets ActivePerPage back to 16.
	p3 := p2
	p3.AdaptivePerPage = false
	runner.ReloadPacing(p3, cfg.ChallengeCooldown.Duration)
	if st := runner.Status()[0]; st.ActivePerPage != 16 {
		t.Fatalf("expected ActivePerPage reset to 16 when disabled, got %d", st.ActivePerPage)
	}

	wantPerPages := []int{16, 16, 16, 8, 8, 8, 8, 4}
	if len(seenPerPages) != len(wantPerPages) {
		t.Fatalf("unexpected poll count %d vs %d (%v)", len(seenPerPages), len(wantPerPages), seenPerPages)
	}
	for i, want := range wantPerPages {
		if seenPerPages[i] != want {
			t.Fatalf("poll %d per_page = %d, want %d (all=%v)", i+1, seenPerPages[i], want, seenPerPages)
		}
	}
}

func TestRunnerStatusTelemetryAndCooldown(t *testing.T) {
	var mode atomic.Int32 // 0=ok, 1=429+Retry-After, 2=challenge
	var requests atomic.Int32
	const okBody = `{"items":[{"id":10,"title":"Nike Cap","url":"/items/10","price":{"amount":"12.00","currency_code":"GBP"},"item_box":{"first_line":"Nike"}}]}`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.WriteHeader(http.StatusOK)
		case "/svc-catalogue/items":
			requests.Add(1)
			switch mode.Load() {
			case 0:
				time.Sleep(15 * time.Millisecond)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(okBody))
			case 1:
				w.Header().Set("Retry-After", "2")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte("slow down"))
			case 2:
				w.Header().Set("Cf-Mitigated", "challenge")
				w.WriteHeader(http.StatusForbidden)
			}
		}
	}))
	defer srv.Close()

	cfg := &config.Config{
		EmitInitial:       true,
		DedupCapacity:     500,
		ChallengeCooldown: config.Duration{Duration: 30 * time.Millisecond},
		Pacing: config.PacingConfig{
			Interval:      config.Duration{Duration: 10 * time.Millisecond},
			MaxInterval:   config.Duration{Duration: 100 * time.Millisecond},
			JitterRatio:   0,
			StepDownAfter: 2,
		},
		Watches: []config.WatchConfig{
			{Name: "caps", Market: "uk", Mode: config.ModeBroad, PerPage: 24, Brands: []string{"Nike"}},
		},
	}
	cfg.ApplyDefaults()

	emitter := &captureEmitter{}
	factory := func(m vinted.Market) (*vinted.Client, error) {
		return vinted.NewClient(vinted.ClientConfig{
			Market:     m,
			WebBaseURL: srv.URL,
			APIBaseURL: srv.URL,
			HTTPClient: srv.Client(),
		})
	}
	runner, err := NewRunner(cfg, emitter, nil, factory)
	if err != nil {
		t.Fatalf("new runner: %v", err)
	}

	// Initial pending status
	initSt := runner.Status()
	if len(initSt) != 1 || initSt[0].LastStatus != "pending" || initSt[0].DedupCapacity != 500 {
		t.Fatalf("unexpected initial status: %+v", initSt)
	}

	// Poll 1: ok + match emitted
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run once ok: %v", err)
	}
	st := runner.Status()[0]
	if st.LastStatus != "ok" || st.LastHTTPStatus != 200 || st.LastResponseBytes != len(okBody) {
		t.Fatalf("unexpected ok telemetry: %+v", st)
	}
	if st.DedupSize != 1 || st.MatchesTotal != 1 || st.PollCount != 1 || st.AvgLatencyMS < 10 {
		t.Fatalf("unexpected counters/latency: %+v", st)
	}
	if st.CooldownUntil != nil {
		t.Fatalf("expected nil CooldownUntil on ok poll, got %v", st.CooldownUntil)
	}

	// Poll 2: 429 with Retry-After -> throttled + CooldownUntil set
	mode.Store(1)
	if err := runner.RunOnce(context.Background()); err == nil {
		t.Fatal("expected 429 error")
	}
	st = runner.Status()[0]
	if st.LastStatus != "throttled" || st.LastHTTPStatus != 429 || st.CooldownUntil == nil {
		t.Fatalf("unexpected throttled status: %+v", st)
	}

	// Polling again inside the Retry-After window sends nothing and keeps the status.
	sent := requests.Load()
	if err := runner.RunOnce(context.Background()); err == nil {
		t.Fatal("expected the feed to hold until Retry-After passes")
	}
	st = runner.Status()[0]
	if requests.Load() != sent || st.PollCount != 2 || st.LastStatus != "throttled" || st.CooldownUntil == nil {
		t.Fatalf("expected no request during Retry-After, sent %d more: %+v", requests.Load()-sent, st)
	}

	// A new runner via the runFeed loop: challenge -> challenge status + CooldownUntil set
	mode.Store(2)
	if runner, err = NewRunner(cfg, emitter, nil, factory); err != nil {
		t.Fatalf("new runner: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Millisecond)
	defer cancel()
	runner.Run(ctx)
	st = runner.Status()[0]
	if st.LastStatus != "challenge" || st.LastHTTPStatus != 403 || st.CooldownUntil == nil {
		t.Fatalf("unexpected challenge status: %+v", st)
	}
}

func TestRunnerReloadWatchesPreservesSeenSetAndReconcilesFeeds(t *testing.T) {
	var ukCalls, frCalls atomic.Int32
	var emitItem2 atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.URL.Path != "/svc-catalogue/items" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		market := r.Header.Get("Accept-Language")
		if market == "fr-FR" {
			frCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"items":[]}`))
			return
		}
		ukCalls.Add(1)
		items := []vinted.Item{{
			ID:      1,
			Title:   "Seed Nike Tee",
			URL:     "/items/1",
			Price:   vinted.Money{Amount: "10.00", CurrencyCode: "GBP"},
			ItemBox: vinted.ItemBox{FirstLine: "Nike"},
		}}
		if emitItem2.Load() {
			items = append([]vinted.Item{{
				ID:      2,
				Title:   "Fresh Nike Jacket",
				URL:     "/items/2",
				Price:   vinted.Money{Amount: "20.00", CurrencyCode: "GBP"},
				ItemBox: vinted.ItemBox{FirstLine: "Nike"},
			}}, items...)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(vinted.CatalogResponse{Items: items})
	}))
	defer srv.Close()

	cfg := &config.Config{
		Pacing: config.PacingConfig{
			Interval:    config.Duration{Duration: 15 * time.Millisecond},
			MaxInterval: config.Duration{Duration: 50 * time.Millisecond},
			JitterRatio: 0,
		},
		Watches: []config.WatchConfig{
			{Name: "w1", Market: "uk", Mode: config.ModeBroad, PerPage: 24, Brands: []string{"Nike"}},
		},
	}
	cfg.ApplyDefaults()

	emitter := &captureEmitter{}
	runner, err := NewRunner(cfg, emitter, nil, func(m vinted.Market) (*vinted.Client, error) {
		return vinted.NewClient(vinted.ClientConfig{
			Market:     m,
			WebBaseURL: srv.URL,
			APIBaseURL: srv.URL,
			HTTPClient: srv.Client(),
		})
	})
	if err != nil {
		t.Fatalf("new runner: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runner.Run(ctx)
	}()

	// Wait until uk feed has completed at least 1 seed poll.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if sts := runner.Status(); len(sts) == 1 && sts[0].PollCount >= 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if sts := runner.Status(); sts[0].DedupSize != 1 {
		cancel()
		<-done
		t.Fatalf("expected uk DedupSize=1 after seed, got %+v", sts[0])
	}

	// Invalid reload leaves active feeds intact.
	if err := runner.ReloadWatches([]config.WatchConfig{{Name: "bad", Market: "zz"}}); err == nil {
		t.Fatal("expected error on unknown market in ReloadWatches")
	}

	// Reload: add second UK watch (same Key & PerPage -> keeps SeenSet) + new FR feed.
	err = runner.ReloadWatches([]config.WatchConfig{
		{Name: "w1", Market: "uk", Mode: config.ModeBroad, PerPage: 24, Brands: []string{"Nike"}},
		{Name: "w2", Market: "uk", Mode: config.ModeBroad, PerPage: 24, IncludeAny: []string{"jacket"}},
		{Name: "w3", Market: "fr", Mode: config.ModeBroad, PerPage: 24},
	})
	if err != nil {
		t.Fatalf("reload add watches: %v", err)
	}

	emitItem2.Store(true)
	deadline = time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if len(emitter.list()) >= 2 && frCalls.Load() >= 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Item 1 must NOT have been re-emitted; item 2 should emit for w1 and w2.
	events := emitter.list()
	for _, ev := range events {
		if ev.Item.ID == 1 {
			t.Fatalf("seed item 1 should not re-emit after ReloadWatches preserved SeenSet")
		}
	}
	if len(events) < 2 {
		t.Fatalf("expected at least 2 events for item 2 across w1 & w2, got %d", len(events))
	}

	// Reload removing FR and resizing UK PerPage -> FR stops, UK updates to 48.
	if err := runner.ReloadWatches([]config.WatchConfig{
		{Name: "w1", Market: "uk", Mode: config.ModeBroad, PerPage: 48, Brands: []string{"Nike"}},
	}); err != nil {
		t.Fatalf("reload resize/remove: %v", err)
	}
	frAfterStop := frCalls.Load()
	time.Sleep(50 * time.Millisecond)
	if frCalls.Load() != frAfterStop {
		t.Fatalf("expected FR feed stopped after reload, calls grew %d -> %d", frAfterStop, frCalls.Load())
	}
	sts := runner.Status()
	if len(sts) != 1 || sts[0].ConfiguredPerPage != 48 {
		t.Fatalf("expected single UK feed with ConfiguredPerPage=48, got %+v", sts)
	}

	cancel()
	<-done
}

func TestMultiEmitter(t *testing.T) {
	c1 := &captureEmitter{}
	c2 := &captureEmitter{}
	me := NewMultiEmitter(c1, nil, c2)
	ev := Event{Watch: "w1", Market: "uk"}
	me.Emit(ev)

	if len(c1.list()) != 1 || len(c2.list()) != 1 {
		t.Fatalf("expected both emitters to receive event, got c1=%d c2=%d", len(c1.list()), len(c2.list()))
	}

	var nilME *MultiEmitter
	nilME.Emit(ev) // should not panic
}

func boolPtr(v bool) *bool {
	return &v
}

func TestBuildFeedsSkipsDisabledWatches(t *testing.T) {
	watches := []config.WatchConfig{
		{Name: "enabled-default", Market: "uk", Mode: config.ModeBroad, PerPage: 24},
		{Name: "disabled", Market: "fr", Mode: config.ModeBroad, PerPage: 24, Enabled: boolPtr(false)},
		{Name: "enabled-explicit", Market: "uk", Mode: config.ModeQuery, PerPage: 24, Enabled: boolPtr(true), Query: config.QueryConfig{SearchText: "nike"}},
	}
	feeds, err := BuildFeeds(watches)
	if err != nil {
		t.Fatalf("build feeds: %v", err)
	}
	if len(feeds) != 2 {
		t.Fatalf("expected 2 feeds (disabled fr skipped), got %d: %+v", len(feeds), feeds)
	}
	for _, f := range feeds {
		if f.Market.Code == "fr" {
			t.Fatalf("disabled fr watch should not produce a feed")
		}
	}

	none, err := BuildFeeds([]config.WatchConfig{
		{Name: "disabled-only", Market: "uk", Mode: config.ModeBroad, PerPage: 24, Enabled: boolPtr(false)},
	})
	if err != nil {
		t.Fatalf("build feeds all disabled: %v", err)
	}
	if len(none) != 0 {
		t.Fatalf("expected 0 feeds when all watches disabled, got %d", len(none))
	}
}

func TestRunnerZeroActiveFeedsAndToggleViaReload(t *testing.T) {
	var ukCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.WriteHeader(http.StatusOK)
		case "/svc-catalogue/items":
			ukCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"items":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := &config.Config{
		Pacing: config.PacingConfig{
			Interval:    config.Duration{Duration: 15 * time.Millisecond},
			MaxInterval: config.Duration{Duration: 50 * time.Millisecond},
			JitterRatio: 0,
		},
		Watches: []config.WatchConfig{
			{Name: "w1", Market: "uk", Mode: config.ModeBroad, PerPage: 24, Enabled: boolPtr(false)},
		},
	}
	cfg.ApplyDefaults()

	runner, err := NewRunner(cfg, &captureEmitter{}, nil, func(m vinted.Market) (*vinted.Client, error) {
		return vinted.NewClient(vinted.ClientConfig{
			Market:     m,
			WebBaseURL: srv.URL,
			APIBaseURL: srv.URL,
			HTTPClient: srv.Client(),
		})
	})
	if err != nil {
		t.Fatalf("new runner: %v", err)
	}
	if len(runner.Status()) != 0 {
		t.Fatalf("expected 0 initial active feeds, got %d", len(runner.Status()))
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runner.Run(ctx)
	}()

	// Run must stay alive with 0 active feeds until ctx is cancelled.
	select {
	case <-done:
		t.Fatal("Runner.Run exited prematurely with 0 active feeds")
	case <-time.After(50 * time.Millisecond):
	}
	if ukCalls.Load() != 0 {
		t.Fatalf("expected 0 polls while disabled, got %d", ukCalls.Load())
	}

	// Enable the watch via ReloadWatches -> starts polling.
	if err := runner.ReloadWatches([]config.WatchConfig{
		{Name: "w1", Market: "uk", Mode: config.ModeBroad, PerPage: 24, Enabled: boolPtr(true)},
	}); err != nil {
		t.Fatalf("reload enable: %v", err)
	}

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if ukCalls.Load() >= 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if ukCalls.Load() == 0 {
		cancel()
		<-done
		t.Fatal("expected polling to start after enabling watch")
	}

	// Disable again via ReloadWatches -> stops polling, Run remains alive.
	if err := runner.ReloadWatches([]config.WatchConfig{
		{Name: "w1", Market: "uk", Mode: config.ModeBroad, PerPage: 24, Enabled: boolPtr(false)},
	}); err != nil {
		t.Fatalf("reload disable: %v", err)
	}
	callsAfterDisable := ukCalls.Load()
	time.Sleep(50 * time.Millisecond)
	if ukCalls.Load() != callsAfterDisable {
		t.Fatalf("expected polling stopped after disabling watch, calls grew %d -> %d", callsAfterDisable, ukCalls.Load())
	}
	if len(runner.Status()) != 0 {
		t.Fatalf("expected 0 active feeds after disabling, got %d", len(runner.Status()))
	}
	select {
	case <-done:
		t.Fatal("Runner.Run exited prematurely after disabling all watches")
	default:
	}

	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Runner.Run did not exit after ctx cancel")
	}
}

func TestPaginationCatchupWithSnapshotTimeAndCacheStreak(t *testing.T) {
	var round atomic.Int32
	var seenQueries []string
	var mu sync.Mutex

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.URL.Path != "/svc-catalogue/items" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		mu.Lock()
		seenQueries = append(seenQueries, r.URL.RawQuery)
		mu.Unlock()

		q := r.URL.Query()
		page, _ := strconv.Atoi(q.Get("page"))
		snapTime := q.Get("time")

		var resp vinted.CatalogResponse
		switch round.Load() {
		case 0:
			// Seed poll: items 2, 1.
			resp = vinted.CatalogResponse{
				Items: []vinted.Item{
					{ID: 2, Title: "Nike 2", URL: "/items/2", Price: vinted.Money{Amount: "10", CurrencyCode: "GBP"}},
					{ID: 1, Title: "Nike 1", URL: "/items/1", Price: vinted.Money{Amount: "10", CurrencyCode: "GBP"}},
				},
				Pagination: vinted.Pagination{CurrentPage: 1, PerPage: 2, Time: 1700000100},
			}
		case 1:
			// Cached repeat: identical top item (ID 2), 0 new items -> CacheStreak increments.
			resp = vinted.CatalogResponse{
				Items: []vinted.Item{
					{ID: 2, Title: "Nike 2", URL: "/items/2", Price: vinted.Money{Amount: "10", CurrencyCode: "GBP"}},
					{ID: 1, Title: "Nike 1", URL: "/items/1", Price: vinted.Money{Amount: "10", CurrencyCode: "GBP"}},
				},
				Pagination: vinted.Pagination{CurrentPage: 1, PerPage: 2, Time: 1700000105},
			}
		case 2:
			// Burst poll: 5 new items arrived (7,6 on p1; 5,4 on p2; 3,2 on p3 where 2 is already seen).
			switch page {
			case 1:
				resp = vinted.CatalogResponse{
					Items: []vinted.Item{
						{ID: 7, Title: "Nike 7", URL: "/items/7", Price: vinted.Money{Amount: "10", CurrencyCode: "GBP"}},
						{ID: 6, Title: "Nike 6", URL: "/items/6", Price: vinted.Money{Amount: "10", CurrencyCode: "GBP"}},
					},
					Pagination: vinted.Pagination{CurrentPage: 1, PerPage: 2, Time: 1700000220},
				}
			case 2:
				if snapTime != "1700000220" {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				resp = vinted.CatalogResponse{
					Items: []vinted.Item{
						{ID: 5, Title: "Nike 5", URL: "/items/5", Price: vinted.Money{Amount: "10", CurrencyCode: "GBP"}},
						{ID: 4, Title: "Nike 4", URL: "/items/4", Price: vinted.Money{Amount: "10", CurrencyCode: "GBP"}},
					},
					Pagination: vinted.Pagination{CurrentPage: 2, PerPage: 2, Time: 1700000220},
				}
			case 3:
				if snapTime != "1700000220" {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				resp = vinted.CatalogResponse{
					Items: []vinted.Item{
						{ID: 3, Title: "Nike 3", URL: "/items/3", Price: vinted.Money{Amount: "10", CurrencyCode: "GBP"}},
						{ID: 2, Title: "Nike 2", URL: "/items/2", Price: vinted.Money{Amount: "10", CurrencyCode: "GBP"}},
					},
					Pagination: vinted.Pagination{CurrentPage: 3, PerPage: 2, Time: 1700000220},
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	maxCatchup := 3
	cfg := &config.Config{
		Pacing: config.PacingConfig{
			Interval:        config.Duration{Duration: 50 * time.Millisecond},
			MaxInterval:     config.Duration{Duration: 200 * time.Millisecond},
			JitterRatio:     0,
			StepDownAfter:   5,
			MaxCatchupPages: &maxCatchup,
		},
		Watches: []config.WatchConfig{
			{Name: "w1", Market: "uk", Mode: config.ModeBroad, PerPage: 2},
		},
	}
	cfg.ApplyDefaults()

	emitter := &captureEmitter{}
	runner, err := NewRunner(cfg, emitter, nil, func(m vinted.Market) (*vinted.Client, error) {
		return vinted.NewClient(vinted.ClientConfig{
			Market:     m,
			WebBaseURL: srv.URL,
			APIBaseURL: srv.URL,
			HTTPClient: srv.Client(),
		})
	})
	if err != nil {
		t.Fatalf("new runner: %v", err)
	}

	af := runner.active["uk|broad"]
	seen := matcher.NewSeenSet(100)
	ctx := context.Background()
	pacing, _, dedupCap, _ := runner.snapshotSettings()

	// Round 0: seed (no emit).
	if _, _, err := runner.pollOnce(ctx, af, seen, false, pacing, dedupCap); err != nil {
		t.Fatalf("seed poll: %v", err)
	}
	if st := runner.Status()[0]; st.CacheStreak != 0 || st.LastFreshAt == nil {
		t.Fatalf("expected fresh seed telemetry, got %+v", st)
	}

	// Round 1: identical cached snapshot -> CacheStreak becomes 1.
	round.Store(1)
	if _, _, err := runner.pollOnce(ctx, af, seen, true, pacing, dedupCap); err != nil {
		t.Fatalf("cached poll: %v", err)
	}
	if st := runner.Status()[0]; st.CacheStreak != 1 {
		t.Fatalf("expected CacheStreak=1 on unchanged top item, got %+v", st)
	}

	// Round 2: saturated page 1 -> catches up pages 2 & 3 with time=1700000220, stops when item 2 is seen,
	// and emits items 3, 4, 5, 6, 7 in oldest-to-newest publication order!
	round.Store(2)
	if _, _, err := runner.pollOnce(ctx, af, seen, true, pacing, dedupCap); err != nil {
		t.Fatalf("burst poll: %v", err)
	}
	st := runner.Status()[0]
	if st.CacheStreak != 0 || st.CatchupPagesTotal != 2 || st.LastNewItems != 5 {
		t.Fatalf("unexpected burst telemetry: %+v", st)
	}

	events := emitter.list()
	wantIDs := []int64{3, 4, 5, 6, 7}
	if len(events) != len(wantIDs) {
		t.Fatalf("expected %d events, got %d: %+v", len(wantIDs), len(events), events)
	}
	for i, want := range wantIDs {
		if events[i].Item.ID != want {
			t.Fatalf("event[%d] ID=%d, want %d (oldest-to-newest order)", i, events[i].Item.ID, want)
		}
	}
}

func TestAdjustWaitForElapsed(t *testing.T) {
	if got := adjustWaitForElapsed(2*time.Second, 80*time.Millisecond); got != 1920*time.Millisecond {
		t.Fatalf("expected 1920ms, got %s", got)
	}
	// Clamps to 50ms floor if elapsed exceeds target.
	if got := adjustWaitForElapsed(100*time.Millisecond, 150*time.Millisecond); got != 50*time.Millisecond {
		t.Fatalf("expected 50ms floor, got %s", got)
	}
	// Small test intervals clamp to half target.
	if got := adjustWaitForElapsed(20*time.Millisecond, 15*time.Millisecond); got != 10*time.Millisecond {
		t.Fatalf("expected 10ms floor for 20ms target, got %s", got)
	}
}

func TestWithCacheBustModesAndCatchupConsistency(t *testing.T) {
	// 1. No price bounds -> rotates price_from in 0.001..0.999.
	q0, _ := url.ParseQuery(withCacheBust("order=newest_first&page=1&per_page=96", 0))
	q1, _ := url.ParseQuery(withCacheBust("order=newest_first&page=1&per_page=96", 1))
	q998, _ := url.ParseQuery(withCacheBust("order=newest_first&page=1&per_page=96", 998))
	if q0.Get("price_from") != "0.001" || q1.Get("price_from") != "0.002" || q998.Get("price_from") != "0.999" {
		t.Fatalf("unexpected broad cache-bust price_from: %q %q %q", q0.Get("price_from"), q1.Get("price_from"), q998.Get("price_from"))
	}

	// 2. price_from already set -> rotates price_to in 9990001..9990999.
	f0, _ := url.ParseQuery(withCacheBust("order=newest_first&page=1&per_page=24&price_from=15", 0))
	f1, _ := url.ParseQuery(withCacheBust("order=newest_first&page=1&per_page=24&price_from=15", 1))
	if f0.Get("price_from") != "15" || f0.Get("price_to") != "9990001" || f1.Get("price_to") != "9990002" {
		t.Fatalf("unexpected price_from-set cache-bust: %v vs %v", f0, f1)
	}

	// 3. Both price_from and price_to set -> sub-penny bump on price_to (< next 0.01).
	b0, _ := url.ParseQuery(withCacheBust("order=newest_first&page=1&per_page=24&price_from=10&price_to=50", 0))
	b1, _ := url.ParseQuery(withCacheBust("order=newest_first&page=1&per_page=24&price_from=10&price_to=50", 1))
	if b0.Get("price_from") != "10" || b0.Get("price_to") != "50.0001" || b1.Get("price_to") != "50.0002" {
		t.Fatalf("unexpected both-bounds cache-bust: %v vs %v", b0, b1)
	}

	// 4. End-to-end pollOnce: consecutive polls get distinct price_from when CacheBust=true,
	// and omit price_from when CacheBust=false.
	var seenPF []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			w.WriteHeader(http.StatusOK)
			return
		}
		mu.Lock()
		seenPF = append(seenPF, r.URL.Query().Get("price_from"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[]}`))
	}))
	defer srv.Close()

	cfg := &config.Config{
		Watches: []config.WatchConfig{{Name: "w1", Market: "uk", Mode: config.ModeBroad, PerPage: 24}},
	}
	cfg.ApplyDefaults()
	runner, err := NewRunner(cfg, &captureEmitter{}, nil, func(m vinted.Market) (*vinted.Client, error) {
		return vinted.NewClient(vinted.ClientConfig{
			Market:     m,
			WebBaseURL: srv.URL,
			APIBaseURL: srv.URL,
			HTTPClient: srv.Client(),
		})
	})
	if err != nil {
		t.Fatalf("new runner: %v", err)
	}
	af := runner.active["uk|broad"]
	seen := matcher.NewSeenSet(100)
	pacing, _, dedupCap, _ := runner.snapshotSettings()
	if _, _, err := runner.pollOnce(context.Background(), af, seen, false, pacing, dedupCap); err != nil {
		t.Fatalf("poll 1: %v", err)
	}
	if _, _, err := runner.pollOnce(context.Background(), af, seen, true, pacing, dedupCap); err != nil {
		t.Fatalf("poll 2: %v", err)
	}
	noBust := false
	pacing.CacheBust = &noBust
	if _, _, err := runner.pollOnce(context.Background(), af, seen, true, pacing, dedupCap); err != nil {
		t.Fatalf("poll 3: %v", err)
	}
	if len(seenPF) != 3 || seenPF[0] == "" || seenPF[1] == "" || seenPF[0] == seenPF[1] || seenPF[2] != "" {
		t.Fatalf("unexpected cache-bust price_from sequence: %v", seenPF)
	}
}
