package webui

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Wazza0/vinted-monitor/internal/config"
	"github.com/Wazza0/vinted-monitor/internal/hub"
	"github.com/Wazza0/vinted-monitor/internal/monitor"
	"github.com/Wazza0/vinted-monitor/internal/vinted"
)

// lookupRunner is a fakeRunner that also resolves filters and categories.
type lookupRunner struct {
	fakeRunner
	err     error
	lookups []monitor.FilterLookup
}

func (l *lookupRunner) LookupFilters(_ context.Context, q monitor.FilterLookup) (*monitor.FilterLookupResult, error) {
	l.lookups = append(l.lookups, q)
	if l.err != nil {
		return nil, l.err
	}
	return &monitor.FilterLookupResult{Attribute: "brand", Options: []vinted.FilterOption{{ID: 53, Title: "Nike"}}}, nil
}

func (l *lookupRunner) Catalogs(context.Context, string) ([]vinted.Catalog, error) {
	if l.err != nil {
		return nil, l.err
	}
	return []vinted.Catalog{
		{ID: 5, Title: "Men", Path: "Men", Depth: 0},
		{ID: 1206, Title: "Outerwear", Path: "Men > Clothing > Outerwear", ParentID: 5, Depth: 2, Leaf: true},
	}, nil
}

func TestFilterSearchAndCatalogs(t *testing.T) {
	runner := &lookupRunner{}
	h := newWorkflowServer(t, ServerOptions{Runner: runner})

	rec := doReq(t, h, http.MethodGet, "/api/filters/search?market=FR&q=nike", "", nil)
	got := decodeBody[struct {
		Market, Type, Attribute, Source string
		Options                         []vinted.FilterOption
	}](t, rec.Code, rec.Body.Bytes())
	if got.Market != "fr" || got.Type != "brand" || got.Attribute != "brand" || got.Source != "live" ||
		len(got.Options) != 1 || got.Options[0].ID != 53 {
		t.Fatalf("brand lookup = %+v", got)
	}
	doReq(t, h, http.MethodGet, "/api/filters/search?type=size&catalog_id=1206", "", nil)
	if last := runner.lookups[len(runner.lookups)-1]; last.CatalogID != 1206 || last.Market != "uk" || last.Type != "size" {
		t.Fatalf("size lookup = %+v", last)
	}

	rec = doReq(t, h, http.MethodGet, "/api/catalogs?q=outerwear", "", nil)
	tree := decodeBody[struct {
		Total    int
		Catalogs []vinted.Catalog
	}](t, rec.Code, rec.Body.Bytes())
	if tree.Total != 2 || len(tree.Catalogs) != 1 || tree.Catalogs[0].ID != 1206 {
		t.Fatalf("catalogs = %+v", tree)
	}
}

func TestFilterSearchErrors(t *testing.T) {
	challenge := &vinted.ChallengeError{StatusCode: 403, Provider: vinted.ProviderDataDome}
	tests := []struct {
		name, path string
		err        error
		status     int
		body       string
	}{
		{"invalid lookup", "/api/filters/search?type=size", monitor.ErrInvalidLookup, 400, "invalid lookup"},
		{"bad catalog id", "/api/filters/search?type=size&catalog_id=x", nil, 400, "catalog_id"},
		{"brand while challenged", "/api/filters/search?q=nike", challenge, 503, ""},
		{"catalogs while challenged", "/api/catalogs", challenge, 503, ""},
		{"category falls back to the hub's list", "/api/filters/search?type=category&q=outerwear", challenge, 200, `"source":"built_in"`},
		{"unknown market has no fallback", "/api/filters/search?type=category&q=outerwear&market=zz", monitor.ErrInvalidLookup, 400, ""},
		{"resting after a rate limit", "/api/catalogs", &vinted.CoolingDownError{Until: time.Now().Add(time.Minute), Kind: vinted.BlockRateLimit}, 429, "rate limit"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newWorkflowServer(t, ServerOptions{Runner: &lookupRunner{err: tc.err}})
			rec := doReq(t, h, http.MethodGet, tc.path, "", nil)
			if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.body) {
				t.Fatalf("got %d %s, want %d containing %q", rec.Code, rec.Body, tc.status, tc.body)
			}
		})
	}
	h := newWorkflowServer(t, ServerOptions{Runner: &fakeRunner{}})
	if rec := doReq(t, h, http.MethodGet, "/api/filters/search?q=nike", "", nil); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("without lookup support: %d", rec.Code)
	}
}

func TestSaveAndDeleteOneWatch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	runner := &fakeRunner{}
	h := newWorkflowServer(t, ServerOptions{Runner: runner, ConfigPath: path})

	type reply struct {
		Created bool
		Watch   sanitizedWatch
	}
	save := func(body string, status int) reply {
		t.Helper()
		rec := doReq(t, h, http.MethodPost, "/api/watches", body, nil)
		if rec.Code != status {
			t.Fatalf("POST %s: got %d %s, want %d", body, rec.Code, rec.Body, status)
		}
		var out reply
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}

	made := save(`{"watch":{"name":"A/B jackets","market":"uk","brands":["Carhartt"],"max_price":60,"resale_price":90,
		"auto_save_deal":true,"auto_save_min_profit":15,"auto_queue_offer":true}}`, http.StatusCreated)
	if !made.Created || !made.Watch.Enabled || !made.Watch.AutoSaveDeal || !made.Watch.AutoQueueOffer || *made.Watch.AutoSaveMinProfit != 15 {
		t.Fatalf("created = %+v", made)
	}
	changed := save(`{"watch":{"name":"A/B jackets","max_price":45,"auto_queue_offer":null}}`, http.StatusOK)
	if w := changed.Watch; changed.Created || *w.MaxPrice != 45 || w.AutoQueueOffer || !w.AutoSaveDeal || !slices.Equal(w.Brands, []string{"Carhartt"}) {
		t.Fatalf("changing one field lost others: %+v", changed)
	}

	save(`{"watch":{"market":"uk"}}`, http.StatusBadRequest)
	save(`{"watch":{"name":"typo","max_prise":5}}`, http.StatusBadRequest)
	save(`{"watch":{"name":"no resale","auto_save_deal":true}}`, http.StatusBadRequest)
	save(`{"watch":{"name":"bad market","market":"zz"}}`, http.StatusBadRequest)

	saved, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if w := saved.Watches[len(saved.Watches)-1]; w.Name != "A/B jackets" || !w.AutoSaveDeal || *w.AutoSaveMinProfit != 15 {
		t.Fatalf("the rules were not saved to disk: %+v", w)
	}

	if rec := doReq(t, h, http.MethodDelete, "/api/watches/A%2FB%20jackets", "", nil); rec.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
	if rec := doReq(t, h, http.MethodDelete, "/api/watches/A%2FB%20jackets", "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("second delete: %d %s", rec.Code, rec.Body)
	}
}

func TestDashboardRoundTripKeepsNewWatchFields(t *testing.T) {
	cfg := newTestConfig()
	resale, profit := 90.0, 20.0
	cfg.Watches = append(cfg.Watches, config.WatchConfig{
		Name: "seller", Market: "uk", Mode: config.ModeSeller, SellerID: 42, PerPage: 20,
		ResalePrice: &resale, AutoSaveDeal: true, AutoSaveMinProfit: &profit, AutoQueueOffer: true,
	})
	h := newWorkflowServer(t, ServerOptions{Config: cfg, Runner: &fakeRunner{}})
	read := func() sanitizedWatch {
		rec := doReq(t, h, http.MethodGet, "/api/config", "", nil)
		watches := decodeBody[struct{ Watches []sanitizedWatch }](t, rec.Code, rec.Body.Bytes()).Watches
		return watches[len(watches)-1]
	}
	before := read()
	rec := doReq(t, h, http.MethodGet, "/api/config", "", nil)
	if rec = doReq(t, h, http.MethodPut, "/api/watches", rec.Body.String(), nil); rec.Code != http.StatusOK {
		t.Fatalf("PUT: %d %s", rec.Code, rec.Body)
	}
	if after := read(); after.SellerID != 42 || !after.AutoSaveDeal || !after.AutoQueueOffer || *after.AutoSaveMinProfit != profit || after.Mode != before.Mode {
		t.Fatalf("saving from the dashboard dropped fields: %+v", after)
	}
}

type sellerSearcher struct {
	fakeSearcher
	sellers []int64
}

func (s *sellerSearcher) SearchSeller(ctx context.Context, market string, id int64, _ int) (*monitor.SearchResult, error) {
	s.sellers = append(s.sellers, id)
	return s.SearchCatalog(ctx, market, "seller")
}

func TestPreviewSellerWatchReadsTheProfile(t *testing.T) {
	searcher := &sellerSearcher{}
	searcher.items = []vinted.Item{{
		ID: 9, Title: "Coat", Price: vinted.Money{Amount: "10", CurrencyCode: "GBP"}, Photos: make([]struct{}, 3),
		User: vinted.User{ID: 42, Login: "alex", Business: true}, ItemBox: vinted.ItemBox{SecondLine: "M \u00b7 Très bon état"},
	}}
	h := newWorkflowServer(t, ServerOptions{Searcher: searcher})
	rec := doReq(t, h, http.MethodPost, "/api/watches/preview", `{"watch":{"market":"uk","seller_id":42}}`, nil)
	got := decodeBody[struct{ Items []liveSearchItem }](t, rec.Code, rec.Body.Bytes())
	if !slices.Equal(searcher.sellers, []int64{42}) || !slices.Equal(searcher.queries, []string{"seller"}) || len(got.Items) != 1 {
		t.Fatalf("preview used sellers %v and queries %v", searcher.sellers, searcher.queries)
	}
	if it := got.Items[0]; it.Size != "M" || it.Condition != "Very good" || it.PhotoCount != 3 || !it.Business || it.SellerID != 42 {
		t.Fatalf("item fields = %+v", it)
	}
}

func TestMatchesMinProfit(t *testing.T) {
	_, _, _, history := newTestServer(t, "")
	srv, err := NewServer(ServerOptions{Config: newTestConfig(), History: history})
	if err != nil {
		t.Fatal(err)
	}
	resale := 50.0
	for i, price := range []string{"45", "20", "10"} {
		history.Emit(monitor.Event{
			Watch: "w", Market: "uk", ResalePrice: &resale,
			Item: vinted.Item{ID: int64(i + 1), Price: vinted.Money{Amount: price, CurrencyCode: "GBP"}},
		})
	}
	history.Emit(monitor.Event{Watch: "w", Market: "uk", Item: vinted.Item{ID: 4}}) // No estimate.
	rec := doReq(t, srv.Handler(), http.MethodGet, "/api/matches?min_profit=30&limit=1", "", nil)
	got := decodeBody[struct{ Matches []MatchRecord }](t, rec.Code, rec.Body.Bytes())
	if len(got.Matches) != 1 || got.Matches[0].ItemID != 3 {
		t.Fatalf("matches = %+v", got.Matches)
	}
	if rec := doReq(t, srv.Handler(), http.MethodGet, "/api/matches?min_profit=lots", "", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad min_profit: %d", rec.Code)
	}
}

func TestQueueDraftsThroughTheAPI(t *testing.T) {
	h := newWorkflowServer(t, ServerOptions{})
	rec := doReq(t, h, http.MethodPost, "/api/hub/queue", `{"draft":true,"action":"update_price","payload":{"item_id":5,"price":9}}`, nil)
	var item hub.ActionQueueItem
	if err := json.Unmarshal(rec.Body.Bytes(), &item); err != nil || rec.Code != http.StatusCreated || item.Status != hub.QueueDraft {
		t.Fatalf("draft: %d %s", rec.Code, rec.Body)
	}
	rec = doReq(t, h, http.MethodGet, "/api/hub/queue?status=pending", "", nil)
	if got := decodeBody[struct{ Items []hub.ActionQueueItem }](t, rec.Code, rec.Body.Bytes()); len(got.Items) != 0 {
		t.Fatalf("the action runner can see a draft: %+v", got.Items)
	}
	if rec = doReq(t, h, http.MethodPatch, "/api/hub/queue/1", `{"status":"pending"}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("approve: %d %s", rec.Code, rec.Body)
	}
}

func TestHeadlessServesOnlyTheAPI(t *testing.T) {
	h := newWorkflowServer(t, ServerOptions{Headless: true, Runner: &fakeRunner{}})
	rec := doReq(t, h, http.MethodGet, "/", "", nil)
	if got := decodeBody[map[string]string](t, rec.Code, rec.Body.Bytes()); got["mode"] != "headless" {
		t.Fatalf("root = %v", got)
	}
	for path, want := range map[string]int{"/assets/app.js": 404, "/index.html": 404, "/api/health": 200, "/api/state": 200, "/api/config": 200} {
		if rec := doReq(t, h, http.MethodGet, path, "", nil); rec.Code != want {
			t.Errorf("%s = %d, want %d", path, rec.Code, want)
		}
	}
}

func TestAPIToken(t *testing.T) {
	t.Setenv("VINTED_HUB_EXT_SECRET", "ext-secret")
	basic := func(password string) map[string]string {
		return map[string]string{"Authorization": "Basic " + base64.StdEncoding.EncodeToString([]byte("me:"+password))}
	}
	bearer := func(token string) map[string]string { return map[string]string{"Authorization": "Bearer " + token} }
	for _, headless := range []bool{true, false} {
		h := newWorkflowServer(t, ServerOptions{Headless: headless, APIToken: "s3cret", Runner: &fakeRunner{}})
		tests := []struct {
			name, method, path string
			headers            map[string]string
			want               int
		}{
			{"no token", "GET", "/api/state", nil, 401},
			{"wrong token", "GET", "/api/state", bearer("s3cre"), 401},
			{"empty token", "GET", "/api/state", bearer(""), 401},
			{"root", "GET", "/", nil, 401},
			{"live events", "GET", "/api/events", nil, 401},
			{"write", "PUT", "/api/mute", nil, 401},
			{"bearer", "GET", "/api/state", bearer("s3cret"), 200},
			{"lower case scheme", "GET", "/api/state", map[string]string{"Authorization": "bearer s3cret"}, 200},
			{"basic password", "GET", "/api/state", basic("s3cret"), 200},
			{"wrong basic password", "GET", "/api/state", basic("nope"), 401},
			{"health needs none", "GET", "/api/health", nil, 200},
			{"extension with its secret", "GET", "/api/ext/ping", map[string]string{"X-Extension-Secret": "ext-secret"}, 200},
			{"extension without it", "GET", "/api/ext/ping", nil, 401},
			{"extension secret elsewhere", "GET", "/api/state", map[string]string{"X-Extension-Secret": "ext-secret"}, 401},
		}
		for _, tc := range tests {
			rec := doReq(t, h, tc.method, tc.path, "", tc.headers)
			if rec.Code != tc.want {
				t.Errorf("headless=%v %s: got %d, want %d", headless, tc.name, rec.Code, tc.want)
			}
			if tc.want == 401 && (rec.Header().Get("WWW-Authenticate") == "" || strings.Contains(rec.Body.String(), "s3cret")) {
				t.Errorf("headless=%v %s: bad 401: %v %s", headless, tc.name, rec.Header(), rec.Body)
			}
		}
	}
	// The secret itself must never be readable through the API.
	h := newWorkflowServer(t, ServerOptions{APIToken: "s3cret", Runner: &fakeRunner{}})
	for _, path := range []string{"/api/state", "/api/config", "/api/hub/backup"} {
		if rec := doReq(t, h, http.MethodGet, path, "", bearer("s3cret")); strings.Contains(rec.Body.String(), "s3cret") {
			t.Errorf("%s reveals the API token", path)
		}
	}
}

func TestSearchErrorKeepsOrdinaryFailures(t *testing.T) {
	h := newWorkflowServer(t, ServerOptions{Searcher: &fakeSearcher{err: errors.New("connection reset")}})
	if rec := doReq(t, h, http.MethodGet, "/api/search?q=x", "", nil); rec.Code != http.StatusBadGateway {
		t.Fatalf("got %d", rec.Code)
	}
}
