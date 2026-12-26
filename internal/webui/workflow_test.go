package webui

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Wazza0/vinted-monitor/internal/config"
	"github.com/Wazza0/vinted-monitor/internal/hub"
	"github.com/Wazza0/vinted-monitor/internal/monitor"
	"github.com/Wazza0/vinted-monitor/internal/vinted"
)

// muteRunner is a fakeRunner that also accepts a live mute list.
type muteRunner struct {
	fakeRunner
	mutes []config.MuteConfig
}

func (m *muteRunner) ReloadMute(mute config.MuteConfig) { m.mutes = append(m.mutes, mute) }

type fakeSearcher struct {
	items   []vinted.Item
	err     error
	queries []string
}

func (f *fakeSearcher) SearchCatalog(_ context.Context, market, query string) (*monitor.SearchResult, error) {
	f.queries = append(f.queries, query)
	if f.err != nil {
		return nil, f.err
	}
	m, err := vinted.LookupMarket(market)
	if err != nil {
		return nil, err
	}
	return &monitor.SearchResult{Market: m, Response: &vinted.CatalogResponse{Items: f.items}}, nil
}

func newWorkflowServer(t *testing.T, opts ServerOptions) http.Handler {
	t.Helper()
	if opts.Config == nil {
		opts.Config = newTestConfig()
	}
	srv, err := NewServer(opts)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	return srv.Handler()
}

func decodeBody[T any](t *testing.T, code int, body []byte) T {
	t.Helper()
	var out T
	if code != http.StatusOK {
		t.Fatalf("status %d: %s", code, body)
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return out
}

func TestPreviewWatchAppliesFiltersWithoutSaving(t *testing.T) {
	item := func(id int64, title, price, seller string) vinted.Item {
		return vinted.Item{
			ID: id, Title: title, URL: fmt.Sprintf("/items/%d", id), User: vinted.User{Login: seller},
			Price: vinted.Money{Amount: price, CurrencyCode: "GBP"}, ItemBox: vinted.ItemBox{FirstLine: "Nike"},
		}
	}
	searcher := &fakeSearcher{items: []vinted.Item{
		item(1, "Nike jacket", "20.00", "alex"),
		item(2, "Nike jacket", "90.00", "alex"),
		item(3, "Nike jacket kids", "10.00", "alex"),
		item(4, "Nike jacket", "15.00", "spamshop"),
	}}
	cfg := newTestConfig()
	cfg.Mute.Sellers = []string{"spamshop"}
	h := newWorkflowServer(t, ServerOptions{Config: cfg, Searcher: searcher})

	// The notifier does not exist and the watch has no name yet: a preview needs neither.
	rec := doReq(t, h, http.MethodPost, "/api/watches/preview",
		`{"watch":{"market":"uk","brands":["Nike"],"max_price":50,"exclude":["kids"],"notifiers":["not-created-yet"]}}`, nil)
	got := decodeBody[struct {
		Fetched, Matched, Muted int
		Items                   []liveSearchItem
	}](t, rec.Code, rec.Body.Bytes())
	if got.Fetched != 4 || got.Matched != 1 || got.Muted != 1 || len(got.Items) != 1 || got.Items[0].ItemID != 1 {
		t.Fatalf("preview = %+v, want 4 fetched, 1 matched (item 1), 1 muted", got)
	}
	if len(searcher.queries) != 1 {
		t.Fatalf("preview made %d catalogue requests, want 1", len(searcher.queries))
	}

	state := doReq(t, h, http.MethodGet, "/api/config", "", nil)
	if strings.Contains(state.Body.String(), "not-created-yet") {
		t.Fatal("a preview must not save the watch")
	}
}

func TestPreviewWatchErrors(t *testing.T) {
	body := `{"watch":{"market":"uk"}}`
	tests := []struct {
		name     string
		searcher CatalogSearcher
		body     string
		want     int
	}{
		{"no search client", nil, body, http.StatusServiceUnavailable},
		{"unknown market", &fakeSearcher{}, `{"watch":{"market":"narnia"}}`, http.StatusBadRequest},
		{"price range reversed", &fakeSearcher{}, `{"watch":{"market":"uk","min_price":50,"max_price":10}}`, http.StatusBadRequest},
		{"rate limited", &fakeSearcher{err: &vinted.APIError{StatusCode: http.StatusTooManyRequests}}, body, http.StatusTooManyRequests},
		{"network failure", &fakeSearcher{err: errors.New("connection refused")}, body, http.StatusBadGateway},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newWorkflowServer(t, ServerOptions{Searcher: tt.searcher})
			if rec := doReq(t, h, http.MethodPost, "/api/watches/preview", tt.body, nil); rec.Code != tt.want {
				t.Fatalf("status %d (%s), want %d", rec.Code, rec.Body.String(), tt.want)
			}
		})
	}
}

func TestPutMutePersistsAndReloads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	runner := &muteRunner{}
	h := newWorkflowServer(t, ServerOptions{ConfigPath: path, Runner: runner})

	rec := doReq(t, h, http.MethodPut, "/api/mute", `{"sellers":["@SpamShop","spamshop"],"keywords":["Kids"]}`, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"spamshop"`) {
		t.Fatalf("PUT /api/mute: %d %s", rec.Code, rec.Body.String())
	}
	check := func(where string, m config.MuteConfig) {
		t.Helper()
		if !slices.Equal(m.Sellers, []string{"spamshop"}) || !slices.Equal(m.Keywords, []string{"kids"}) {
			t.Fatalf("%s mute list = %+v", where, m)
		}
	}
	saved, err := config.Load(path)
	if err != nil {
		t.Fatalf("reload saved config: %v", err)
	}
	check("saved", saved.Mute)
	if len(runner.mutes) != 1 {
		t.Fatalf("runner reloaded %d times, want 1", len(runner.mutes))
	}
	check("live", runner.mutes[0])

	bad := doReq(t, h, http.MethodPut, "/api/mute", `{"keywords":["a"]}`, nil)
	if bad.Code != http.StatusBadRequest || len(runner.mutes) != 1 {
		t.Fatalf("a one-letter keyword should be refused and not applied: %d, %d reloads", bad.Code, len(runner.mutes))
	}
	evil := doReq(t, h, http.MethodPut, "/api/mute", `{}`, map[string]string{"Origin": "https://evil.example"})
	if evil.Code != http.StatusForbidden {
		t.Fatalf("cross-origin PUT /api/mute = %d, want 403", evil.Code)
	}
}

func TestWatchResalePriceRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	srv, _, _, _ := newTestServer(t, path)
	h := srv.Handler()

	rec := doReq(t, h, http.MethodPut, "/api/watches", `{"watches":[{"name":"nike","market":"uk","resale_price":45}]}`, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"resale_price":45`) {
		t.Fatalf("PUT /api/watches: %d %s", rec.Code, rec.Body.String())
	}
	saved, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if p := saved.Watches[0].ResalePrice; p == nil || *p != 45 {
		t.Fatalf("saved resale_price = %v, want 45", p)
	}
}

func TestMatchHistoryCarriesProfit(t *testing.T) {
	history := NewHistory(5)
	resale := 45.0
	history.Emit(monitor.Event{Watch: "nike", Market: "uk", ResalePrice: &resale, Item: vinted.Item{
		ID: 1, Title: "Nike jacket", FavouriteCount: 7,
		Price: vinted.Money{Amount: "20.00", CurrencyCode: "GBP"}, TotalItemPrice: vinted.Money{Amount: "21.70", CurrencyCode: "GBP"},
	}})
	h := newWorkflowServer(t, ServerOptions{History: history})

	body := doReq(t, h, http.MethodGet, "/api/matches", "", nil).Body.String()
	for _, want := range []string{`"est_profit":23.3`, `"resale_price":45`, `"favourite_count":7`} {
		if !strings.Contains(body, want) {
			t.Errorf("GET /api/matches is missing %s: %s", want, body)
		}
	}
}

func TestExportAndBackupDownloads(t *testing.T) {
	store, err := hub.NewStore("")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveDeal(hub.SavedDeal{Title: "=1+1", ListedPrice: 5}); err != nil {
		t.Fatal(err)
	}
	h := newWorkflowServer(t, ServerOptions{Hub: store})

	for _, kind := range hub.ExportKinds {
		rec := doReq(t, h, http.MethodGet, "/api/hub/export/"+kind+".csv", "", nil)
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/csv") {
			t.Fatalf("%s.csv: %d %q", kind, rec.Code, rec.Header().Get("Content-Type"))
		}
		if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "attachment") || !strings.Contains(cd, kind) {
			t.Errorf("%s.csv Content-Disposition = %q", kind, cd)
		}
		if _, err := csv.NewReader(rec.Body).ReadAll(); err != nil {
			t.Errorf("%s.csv does not parse: %v", kind, err)
		}
	}
	for _, path := range []string{"/api/hub/export/deals", "/api/hub/export/config.csv"} {
		if rec := doReq(t, h, http.MethodGet, path, "", nil); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, rec.Code)
		}
	}

	backup := doReq(t, h, http.MethodGet, "/api/hub/backup", "", nil)
	if backup.Code != http.StatusOK || !json.Valid(backup.Body.Bytes()) || !strings.Contains(backup.Body.String(), `"=1+1"`) {
		t.Fatalf("backup: %d %s", backup.Code, backup.Body.String())
	}
}
