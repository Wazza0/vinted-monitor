package monitor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wazza0/vinted-monitor/internal/config"
	"github.com/Wazza0/vinted-monitor/internal/vinted"
)

// marketplace is a local stand-in for Vinted whose catalogue answers through a swappable handler.
type marketplace struct {
	*httptest.Server
	catalogue atomic.Pointer[http.HandlerFunc]
	requests  atomic.Int32
	paths     chan string
}

func newMarketplace(t *testing.T, catalogue http.HandlerFunc) *marketplace {
	t.Helper()
	m := &marketplace{paths: make(chan string, 100)}
	m.catalogue.Store(&catalogue)
	m.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			return
		}
		m.requests.Add(1)
		select {
		case m.paths <- r.URL.String():
		default:
		}
		(*m.catalogue.Load())(w, r)
	}))
	t.Cleanup(m.Close)
	return m
}

func (m *marketplace) runner(t *testing.T, logger *slog.Logger, emitter Emitter, watches ...config.WatchConfig) *Runner {
	t.Helper()
	cfg := &config.Config{
		EmitInitial:       true,
		ChallengeCooldown: config.Duration{Duration: 5 * time.Minute},
		Pacing: config.PacingConfig{
			Interval:    config.Duration{Duration: 20 * time.Millisecond},
			MaxInterval: config.Duration{Duration: time.Second},
		},
		Watches: watches,
	}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	r, err := NewRunner(cfg, emitter, logger, func(mk vinted.Market) (*vinted.Client, error) {
		return vinted.NewClient(vinted.ClientConfig{Market: mk, WebBaseURL: m.URL, APIBaseURL: m.URL, HTTPClient: m.Client()})
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func okCatalogue(w http.ResponseWriter, _ *http.Request) {
	fmt.Fprint(w, `{"items":[{"id":1,"title":"Jacket","url":"/items/1"}]}`)
}

func dataDome(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusForbidden)
	fmt.Fprint(w, `{"url":"https://geo.captcha-delivery.com/captcha/?cid=1"}`)
}

var (
	broadWatch = config.WatchConfig{Name: "everything", Market: "uk"}
	queryWatch = config.WatchConfig{Name: "nike", Market: "uk", Mode: config.ModeQuery, Query: config.QueryConfig{SearchText: "nike"}}
)

func TestBlockPausesEveryFeedInTheMarketAndIsReported(t *testing.T) {
	m := newMarketplace(t, dataDome)
	var logs bytes.Buffer
	r := m.runner(t, slog.New(slog.NewTextHandler(&logs, nil)), nil, broadWatch, queryWatch)

	if err := r.RunOnce(context.Background()); vinted.ClassifyBlock(err) != vinted.BlockDataDome {
		t.Fatalf("expected a DataDome block, got %v", err)
	}
	if got := m.requests.Load(); got != 1 {
		t.Fatalf("sent %d requests after the first challenge, want 1", got)
	}

	first, second := r.Status()[0], r.Status()[1]
	if first.LastBlockKind != vinted.BlockDataDome || first.BlocksTotal != 1 || first.LastBlockAt == nil || first.PollCount != 1 {
		t.Fatalf("blocked feed: %+v", first)
	}
	if first.CooldownUntil == nil || time.Until(*first.CooldownUntil) < 4*time.Minute {
		t.Fatalf("cooldown deadline: %v", first.CooldownUntil)
	}
	if second.LastStatus != "challenge" || second.CooldownUntil == nil || second.PollCount != 0 || second.BlocksTotal != 0 {
		t.Fatalf("waiting feed: %+v", second)
	}

	for _, want := range []string{"level=WARN", "block_kind=datadome", "provider=datadome", "proxy=direct", "cooldown_until=", "blocks_in_a_row=1"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log is missing %s:\n%s", want, logs.String())
		}
	}
	if n := strings.Count(logs.String(), "level=WARN"); n != 1 {
		t.Errorf("logged %d warnings for one block", n)
	}
}

func TestLongCooldownSendsNoTraffic(t *testing.T) {
	m := newMarketplace(t, dataDome)
	r := m.runner(t, nil, nil, broadWatch, queryWatch)
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	r.Run(ctx)
	// Both feeds may already have a request in flight when the first block arrives.
	if got := m.requests.Load(); got > 2 {
		t.Fatalf("two feeds at a 20ms interval sent %d requests, want at most one each", got)
	}
	for _, slot := range r.ProxyStatus()["uk"].Slots {
		if slot.ConsecBlocks != 1 {
			t.Fatalf("simultaneous blocks counted as %d in a row", slot.ConsecBlocks)
		}
	}
}

func TestFeedRecoversAfterCooldown(t *testing.T) {
	m := newMarketplace(t, dataDome)
	var logs bytes.Buffer
	r := m.runner(t, slog.New(slog.NewTextHandler(&logs, nil)), nil, broadWatch)
	r.challengeCooldown = 60 * time.Millisecond

	if err := r.RunOnce(context.Background()); err == nil {
		t.Fatal("expected a block")
	}
	ok := http.HandlerFunc(okCatalogue)
	m.catalogue.Store(&ok)
	time.Sleep(80 * time.Millisecond)
	if err := r.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	st := r.Status()[0]
	if st.LastStatus != "ok" || st.CooldownUntil != nil || st.LastError != "" || st.BlocksTotal != 1 || st.LastBlockKind != vinted.BlockDataDome {
		t.Fatalf("after recovery: %+v", st)
	}
	if !strings.Contains(logs.String(), "feed recovered") {
		t.Fatalf("recovery was not logged:\n%s", logs.String())
	}
}

func TestTokenRefreshesAreCounted(t *testing.T) {
	m := newMarketplace(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) })
	r := m.runner(t, nil, nil, broadWatch)
	_ = r.RunOnce(context.Background())
	st := r.Status()[0]
	if st.TokenRefreshesTotal != 1 || st.LastBlockKind != vinted.BlockAuth || st.LastStatus != "error" {
		t.Fatalf("after a refused session: %+v", st)
	}
}

func TestReplacingClientsWakesAWaitingFeed(t *testing.T) {
	m := newMarketplace(t, dataDome)
	r := m.runner(t, nil, nil, broadWatch)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { r.Run(ctx); close(stopped) }()
	defer func() { cancel(); <-stopped }()

	waitFor(t, func() bool { return r.Status()[0].CooldownUntil != nil })
	ok := http.HandlerFunc(okCatalogue)
	m.catalogue.Store(&ok)
	// Rename the resting address, as switching to a proxy would.
	uk, _ := vinted.LookupMarket("uk")
	pool, err := r.buildPool(uk, config.ProxyConfig{})
	if err != nil {
		t.Fatal(err)
	}
	r.active["uk|broad"].setPool(pool)
	waitFor(t, func() bool { return r.Status()[0].LastStatus == "ok" })
}

func TestReloadProxiesKeepsTheDirectCooldown(t *testing.T) {
	m := newMarketplace(t, dataDome)
	r := m.runner(t, nil, nil, broadWatch)
	_ = r.RunOnce(context.Background())
	if err := r.ReloadProxies(config.ProxyConfig{Mode: config.ProxyModeDirect}); err != nil {
		t.Fatal(err)
	}
	var cooling *vinted.CoolingDownError
	if err := r.RunOnce(context.Background()); !errors.As(err, &cooling) || m.requests.Load() != 1 {
		t.Fatalf("saving proxy settings cut the cooldown short: %v after %d requests", err, m.requests.Load())
	}
}

func waitFor(t *testing.T, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if done() {
			return
		}
	}
	t.Fatal("timed out")
}

const wardrobe = `{"code":0,"items":[
	{"id":5,"title":"New coat","url":"https://www.vinted.co.uk/items/5","price":{"amount":"20.0","currency_code":"GBP"},"total_item_price":{"amount":"21.7","currency_code":"GBP"},
	 "user":{"id":77,"login":"seller"},"photos":[{"url":"https://img/1"},{"url":"https://img/2"}],"is_business_user":true,"item_box":{"first_line":"Barbour","second_line":"M \u00b7 Very good"}},
	{"id":4,"title":"Sold","url":"/items/4","is_closed":true},
	{"id":3,"title":"Reserved","url":"/items/3","is_reserved":true},
	{"id":2,"title":"Draft","url":"/items/2","is_draft":true},
	{"id":1,"title":"Hidden","url":"/items/1","is_hidden":true}
],"pagination":{"current_page":1,"total_entries":5}}`

func TestSellerWatchFollowsOneProfile(t *testing.T) {
	m := newMarketplace(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, wardrobe) })
	emitter := &captureEmitter{}
	seller := config.WatchConfig{Name: "favourite seller", Market: "uk", SellerID: 77}
	r := m.runner(t, nil, emitter, seller)
	if err := r.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := <-m.paths; got != "/api/v2/wardrobe/77/items?order=newest_first&page=1&per_page=20" {
		t.Fatalf("requested %s", got)
	}
	events := emitter.list()
	if len(events) != 1 {
		t.Fatalf("got %d events, want only the item that can be bought", len(events))
	}
	it := events[0].Item
	if it.ID != 5 || len(it.Photos) != 2 || it.ImageURL() != "https://img/1" || !it.User.Business || events[0].ItemURL != "https://www.vinted.co.uk/items/5" {
		t.Fatalf("item: %+v", it)
	}
	if size, condition := it.SizeAndCondition(); size != "M" || condition != "Very good" {
		t.Fatalf("size %q condition %q", size, condition)
	}

	st := r.Status()[0]
	if st.FloorIntervalMS != config.MinSellerInterval.Milliseconds() || st.SellerID != 77 || !strings.HasSuffix(st.Endpoint, "/api/v2/wardrobe/77/items") {
		t.Fatalf("status: %+v", st)
	}
	fast := config.PacingConfig{Interval: config.Duration{Duration: time.Millisecond}, MaxInterval: config.Duration{Duration: time.Second}}
	r.ReloadPacing(fast, time.Minute)
	if got := r.Status()[0].FloorIntervalMS; got != config.MinSellerInterval.Milliseconds() {
		t.Fatalf("reloading pacing sped a seller watch up to %dms", got)
	}
}

func TestLookupFilters(t *testing.T) {
	m := newMarketplace(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/svc-filters/filters/search":
			fmt.Fprint(w, `{"options":[{"id":"53","title":"Nike"},{"id":"2703","title":"Jordan"}]}`)
		case "/svc-filters/filters/facets":
			fmt.Fprint(w, `{"options":[{"id":"SHOES","title":"Men's shoes","options":[{"id":"776","title":"38","items_count":793},{"id":"778","title":"39","items_count":15}]}]}`)
		case "/svc-navigation/navigation_catalogs":
			fmt.Fprint(w, `{"catalogs":[{"id":5,"title":"Men","catalogs":[{"id":1231,"title":"Shoes","catalogs":[{"id":1242,"title":"Trainers"}]},{"id":80,"title":"Shoe care"}]}]}`)
		default:
			http.NotFound(w, r)
		}
	})
	r := m.runner(t, nil, nil, broadWatch)
	ctx := context.Background()

	for _, tc := range []struct {
		query     FilterLookup
		attribute string
		want      []vinted.FilterOption
	}{
		{FilterLookup{Market: "uk", Type: "brand", Text: " Nike "}, "brand", []vinted.FilterOption{{ID: 53, Title: "Nike"}, {ID: 2703, Title: "Jordan"}}},
		{FilterLookup{Market: "uk", Type: "category", Text: "shoes"}, "catalog", []vinted.FilterOption{{ID: 1231, Title: "Men > Shoes"}, {ID: 1242, Title: "Men > Shoes > Trainers"}}},
		{FilterLookup{Market: "uk", Type: "size", Text: "38", CatalogID: 1231}, "size", []vinted.FilterOption{{ID: 776, Title: "38", Group: "Men's shoes", Count: 793}}},
		{FilterLookup{Market: "uk", Type: "colour", Text: "navy"}, "color", []vinted.FilterOption{{ID: 27, Title: "Navy"}}},
		{FilterLookup{Market: "uk", Type: "condition", Text: "with tags"}, "status", []vinted.FilterOption{{ID: 6, Title: "New with tags"}}},
	} {
		res, err := r.LookupFilters(ctx, tc.query)
		if err != nil {
			t.Fatalf("%+v: %v", tc.query, err)
		}
		if res.Attribute != tc.attribute || fmt.Sprint(res.Options) != fmt.Sprint(tc.want) {
			t.Fatalf("%+v: got %s %v, want %s %v", tc.query, res.Attribute, res.Options, tc.attribute, tc.want)
		}
	}

	// Repeats come from the cache, and invalid lookups never leave the machine.
	sent := m.requests.Load()
	for _, q := range []FilterLookup{{Market: "uk", Type: "brand", Text: "NIKE"}, {Market: "uk", Type: "category", Text: "men"}, {Market: "uk", Type: "size", CatalogID: 1231}} {
		if _, err := r.LookupFilters(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []FilterLookup{{Market: "uk", Type: "brand"}, {Market: "uk", Type: "size"}, {Market: "uk", Type: "seller"}, {Market: "xx", Type: "brand", Text: "nike"}} {
		if _, err := r.LookupFilters(ctx, q); !errors.Is(err, ErrInvalidLookup) {
			t.Fatalf("%+v: expected ErrInvalidLookup, got %v", q, err)
		}
	}
	if m.requests.Load() != sent {
		t.Fatalf("sent %d extra requests", m.requests.Load()-sent)
	}
}
