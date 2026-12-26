package webui

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Wazza0/vinted-monitor/internal/config"
	"github.com/Wazza0/vinted-monitor/internal/hub"
	"github.com/Wazza0/vinted-monitor/internal/monitor"
	"github.com/Wazza0/vinted-monitor/internal/vinted"
)

func TestHubExtensionCORSAndWatchURLImport(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	srv, runner, _, _ := newTestServer(t, cfgPath)
	h := srv.Handler()

	validExtOrigin := "chrome-extension://aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	// 1. Preflight OPTIONS allowed on /api/ext/* for valid chrome-extension origin.
	opt := doReq(t, h, http.MethodOptions, "/api/ext/connect", "", map[string]string{
		"Origin": validExtOrigin,
	})
	if opt.Code != http.StatusNoContent {
		t.Fatalf("expected 204 for valid extension preflight, got %d", opt.Code)
	}
	if opt.Header().Get("Access-Control-Allow-Origin") != validExtOrigin {
		t.Fatalf("missing CORS header for extension origin: %q", opt.Header().Get("Access-Control-Allow-Origin"))
	}

	// 2. Evil web origin rejected on /api/ext/connect.
	evil := doReq(t, h, http.MethodPost, "/api/ext/connect", `{"username":"attacker"}`, map[string]string{
		"Origin": "https://evil.example",
	})
	if evil.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin web POST on /api/ext/connect, got %d", evil.Code)
	}

	// 3. Malformed chrome-extension origin rejected.
	badExt := doReq(t, h, http.MethodPost, "/api/ext/connect", `{"username":"attacker"}`, map[string]string{
		"Origin": "chrome-extension://short",
	})
	if badExt.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for malformed chrome-extension origin, got %d", badExt.Code)
	}

	// 4. Extension origin NOT allowed on non-/api/ext/* mutating routes.
	extOnDeals := doReq(t, h, http.MethodPost, "/api/hub/deals", `{"title":"x","listed_price":10}`, map[string]string{
		"Origin": validExtOrigin,
	})
	if extOnDeals.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for chrome-extension origin on /api/hub/deals, got %d", extOnDeals.Code)
	}

	// 5. Valid extension connect + status + disconnect.
	conn := doReq(t, h, http.MethodPost, "/api/ext/connect", `{
		"username":"demo_seller","user_id":"100200300","market":"uk",
		"base_url":"https://www.vinted.co.uk","extension_version":"1.0.0","has_vinted_tab":true
	}`, map[string]string{"Origin": validExtOrigin})
	if conn.Code != http.StatusOK || !strings.Contains(conn.Body.String(), "demo_seller") {
		t.Fatalf("POST /api/ext/connect failed: %d %s", conn.Code, conn.Body.String())
	}

	// 6. One-click watch-url import adds a watch and deduplicates repeat calls.
	watchReq := `{"url":"https://www.vinted.co.uk/catalog?search_text=arcteryx&price_to=150&brand_ids[]=53"}`
	w1 := doReq(t, h, http.MethodPost, "/api/ext/watch-url", watchReq, map[string]string{"Origin": validExtOrigin})
	if w1.Code != http.StatusOK {
		t.Fatalf("POST /api/ext/watch-url #1 failed: %d %s", w1.Code, w1.Body.String())
	}
	var w1Resp struct {
		Created bool               `json:"created"`
		Watch   config.WatchConfig `json:"watch"`
	}
	if err := json.Unmarshal(w1.Body.Bytes(), &w1Resp); err != nil {
		t.Fatalf("decode watch-url #1: %v", err)
	}
	if !w1Resp.Created || w1Resp.Watch.Market != "uk" || w1Resp.Watch.Query.SearchText != "arcteryx" {
		t.Fatalf("unexpected watch-url #1 response: %+v", w1Resp)
	}

	w2 := doReq(t, h, http.MethodPost, "/api/ext/watch-url", watchReq, map[string]string{"Origin": validExtOrigin})
	if w2.Code != http.StatusOK || !strings.Contains(w2.Body.String(), `"created":false`) {
		t.Fatalf("expected deduplicated watch on repeat call, got %d %s", w2.Code, w2.Body.String())
	}
	runner.mu.Lock()
	reloadCount := len(runner.watchesCalls)
	runner.mu.Unlock()
	if reloadCount != 1 {
		t.Fatalf("expected runner ReloadWatches called once, got %d", reloadCount)
	}

	// 7. Extension zip download serves valid zip with all extension assets.
	dl := doReq(t, h, http.MethodGet, "/api/extension/download", "", nil)
	if dl.Code != http.StatusOK || dl.Header().Get("Content-Type") != "application/zip" {
		t.Fatalf("GET /api/extension/download failed: %d ct=%q", dl.Code, dl.Header().Get("Content-Type"))
	}
	zr, err := zip.NewReader(bytes.NewReader(dl.Body.Bytes()), int64(dl.Body.Len()))
	if err != nil || len(zr.File) < 8 {
		t.Fatalf("invalid downloaded extension zip: files=%d err=%v", len(zr.File), err)
	}

	// 8. Index page declares hub meta tag and serves hub.js asset.
	idx := doReq(t, h, http.MethodGet, "/", "", nil)
	if !strings.Contains(idx.Body.String(), `name="vinted-monitor-hub"`) {
		t.Fatalf("index.html missing vinted-monitor-hub meta tag")
	}
	hubJS := doReq(t, h, http.MethodGet, "/assets/hub.js", "", nil)
	if hubJS.Code != http.StatusOK || hubJS.Body.Len() == 0 {
		t.Fatalf("GET /assets/hub.js failed: %d", hubJS.Code)
	}
}

func TestHubLiveSearchAndPriceComps(t *testing.T) {
	mockVinted := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			http.SetCookie(w, &http.Cookie{Name: "access_token_web", Value: "tok", Path: "/"})
			w.WriteHeader(http.StatusOK)
		case "/svc-catalogue/items":
			q := r.URL.Query()
			if q.Get("search_text") != "nike" || q.Get("attribute_ids[status]") != "2" || q.Get("attribute_ids[color]") != "1" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte("unexpected query: " + r.URL.RawQuery))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(vinted.CatalogResponse{
				Items: []vinted.Item{
					{ID: 1, Title: "Nike Fleece 1", URL: "/items/1", Price: vinted.Money{Amount: "20.00", CurrencyCode: "GBP"}},
					{ID: 2, Title: "Nike Fleece 2", URL: "/items/2", Price: vinted.Money{Amount: "40.00", CurrencyCode: "GBP"}},
					{ID: 3, Title: "Nike Fleece 3", URL: "/items/3", Price: vinted.Money{Amount: "60.00", CurrencyCode: "GBP"}},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockVinted.Close()

	cfg := newTestConfig()
	runner, err := monitor.NewRunner(cfg, nil, nil, func(m vinted.Market) (*vinted.Client, error) {
		return vinted.NewClient(vinted.ClientConfig{
			Market:     m,
			WebBaseURL: mockVinted.URL,
			APIBaseURL: mockVinted.URL,
			HTTPClient: mockVinted.Client(),
		})
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}

	srv, err := NewServer(ServerOptions{Config: cfg, Runner: runner})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	rec := doReq(t, h, http.MethodGet, "/api/search?market=uk&q=nike&status_ids=2&color_ids=1&per_page=10", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/search failed: %d %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Market     string            `json:"market"`
		PriceComps vinted.PriceComps `json:"price_comps"`
		Items      []liveSearchItem  `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode /api/search: %v", err)
	}
	if payload.Market != "uk" || len(payload.Items) != 3 || payload.PriceComps.Median != 40 || payload.PriceComps.Min != 20 {
		t.Fatalf("unexpected search payload: %+v", payload)
	}

	// Invalid query validations.
	if r := doReq(t, h, http.MethodGet, "/api/search?market=mars", "", nil); r.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown market, got %d", r.Code)
	}
	if r := doReq(t, h, http.MethodGet, "/api/search?price_from=50&price_to=10", "", nil); r.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for price_from > price_to, got %d", r.Code)
	}
}

func TestHubFullResellerCRUDAnalyticsQueueAndSecurity(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "hub.json")
	store, err := hub.NewStore(storePath)
	if err != nil {
		t.Fatalf("hub.NewStore: %v", err)
	}
	cfg := newTestConfig()
	srv, err := NewServer(ServerOptions{Config: cfg, Hub: store})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	// Reference endpoint.
	ref := doReq(t, h, http.MethodGet, "/api/reference", "", nil)
	if ref.Code != http.StatusOK || !strings.Contains(ref.Body.String(), "new_with_tags") || !strings.Contains(ref.Body.String(), "api.edge.vinted.com") {
		t.Fatalf("GET /api/reference unexpected: %d %s", ref.Code, ref.Body.String())
	}

	// Save Deal -> Promote to Inventory.
	dRec := doReq(t, h, http.MethodPost, "/api/hub/deals", `{
		"item_id":701,"market":"uk","title":"Patagonia Fleece","listed_price":20,"est_resale_price":50,"currency":"GBP"
	}`, nil)
	if dRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/hub/deals failed: %d %s", dRec.Code, dRec.Body.String())
	}
	var deal hub.SavedDeal
	_ = json.Unmarshal(dRec.Body.Bytes(), &deal)

	// Cross-origin PATCH must be blocked by CSRF middleware.
	badPatch := doReq(t, h, http.MethodPatch, fmt.Sprintf("/api/hub/deals/%d", deal.ID), `{"status":"offered"}`, map[string]string{
		"Origin": "https://evil.example",
	})
	if badPatch.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on cross-origin PATCH, got %d", badPatch.Code)
	}

	prom := doReq(t, h, http.MethodPost, fmt.Sprintf("/api/hub/deals/%d/promote", deal.ID), `{}`, nil)
	if prom.Code != http.StatusCreated {
		t.Fatalf("POST promote failed: %d %s", prom.Code, prom.Body.String())
	}

	// Sync Wardrobe + Sync Orders + Backfill COGS via PATCH inventory -> Analytics.
	wSync := doReq(t, h, http.MethodPost, "/api/hub/sync/wardrobe", `{
		"items":[{"vinted_item_id":"v99","title":"Vintage Carhartt","price":65,"brand":"Carhartt","category":"Men > Outerwear","views":90,"favourites":14}]
	}`, nil)
	if wSync.Code != http.StatusOK {
		t.Fatalf("sync wardrobe failed: %d %s", wSync.Code, wSync.Body.String())
	}
	oSync := doReq(t, h, http.MethodPost, "/api/hub/sync/orders", `{
		"orders":[{"platform_order_id":"txn99","vinted_item_id":"v99","item_title":"Vintage Carhartt","buyer_username":"alex","sale_price":60,"status":"completed"}]
	}`, nil)
	if oSync.Code != http.StatusOK {
		t.Fatalf("sync orders failed: %d %s", oSync.Code, oSync.Body.String())
	}

	invList := doReq(t, h, http.MethodGet, "/api/hub/inventory?q=Carhartt", "", nil)
	var invPayload struct {
		Items []hub.InventoryItem `json:"items"`
	}
	_ = json.Unmarshal(invList.Body.Bytes(), &invPayload)
	if len(invPayload.Items) != 1 {
		t.Fatalf("expected 1 Carhartt inventory item, got %d", len(invPayload.Items))
	}

	patchInv := doReq(t, h, http.MethodPatch, fmt.Sprintf("/api/hub/inventory/%d", invPayload.Items[0].ID), `{"buy_price":25}`, nil)
	if patchInv.Code != http.StatusOK {
		t.Fatalf("PATCH inventory buy_price failed: %d %s", patchInv.Code, patchInv.Body.String())
	}

	an := doReq(t, h, http.MethodGet, "/api/hub/analytics?days=30", "", nil)
	if an.Code != http.StatusOK || !strings.Contains(an.Body.String(), `"total_profit":35`) {
		t.Fatalf("expected total_profit 35 in analytics, got %d %s", an.Code, an.Body.String())
	}

	// Offer calculate & evaluate.
	calc := doReq(t, h, http.MethodPost, "/api/hub/offers/calculate", `{"asking_price":50,"est_resale_price":80}`, nil)
	if calc.Code != http.StatusOK || !strings.Contains(calc.Body.String(), `"recommended_offer":40`) {
		t.Fatalf("POST /api/hub/offers/calculate unexpected: %d %s", calc.Code, calc.Body.String())
	}

	// Shipping label URL validation (SSRF / domain allowlist check).
	goodLbl := doReq(t, h, http.MethodPost, "/api/hub/shipping/validate-label", `{"url":"https://labels.vinted.net/123.pdf"}`, nil)
	if goodLbl.Code != http.StatusOK {
		t.Fatalf("expected trusted label URL 200, got %d %s", goodLbl.Code, goodLbl.Body.String())
	}
	badLbl := doReq(t, h, http.MethodPost, "/api/hub/shipping/validate-label", `{"url":"https://127.0.0.1/secret"}`, nil)
	if badLbl.Code != http.StatusBadRequest {
		t.Fatalf("expected untrusted label URL 400, got %d", badLbl.Code)
	}

	// Action queue allows update_price and blocks bump.
	badQ := doReq(t, h, http.MethodPost, "/api/hub/queue", `{"action":"bump","payload":{"item_id":"1"}}`, nil)
	if badQ.Code != http.StatusBadRequest {
		t.Fatalf("expected bump action rejected with 400, got %d", badQ.Code)
	}
	okQ := doReq(t, h, http.MethodPost, "/api/hub/queue", `{"action":"update_price","payload":{"item_id":"1","price":25}}`, nil)
	if okQ.Code != http.StatusCreated {
		t.Fatalf("expected update_price queued with 201, got %d %s", okQ.Code, okQ.Body.String())
	}

	// Activity log populated.
	act := doReq(t, h, http.MethodGet, "/api/hub/activity?limit=20", "", nil)
	if act.Code != http.StatusOK || !strings.Contains(act.Body.String(), "wardrobe_sync") {
		t.Fatalf("expected activity log entries, got %d %s", act.Code, act.Body.String())
	}

	// Category with slash works via query-param DELETE.
	addCat := doReq(t, h, http.MethodPost, "/api/hub/categories", `{"normalized":"Tops / Tees","catalog_id":76,"path":"Men > Tops"}`, nil)
	if addCat.Code != http.StatusOK {
		t.Fatalf("POST /api/hub/categories failed: %d %s", addCat.Code, addCat.Body.String())
	}
	delCat := doReq(t, h, http.MethodDelete, "/api/hub/categories?normalized=Tops%20%2F%20Tees", "", nil)
	if delCat.Code != http.StatusOK {
		t.Fatalf("DELETE /api/hub/categories?normalized=... failed: %d %s", delCat.Code, delCat.Body.String())
	}

	// Offer settings update + incoming offer evaluation.
	osPut := doReq(t, h, http.MethodPut, "/api/hub/offers/settings", `{
		"discount_min":10,"discount_max":20,"auto_accept_enabled":true,"auto_accept_min_percent":85,"default_currency":"GBP"
	}`, nil)
	if osPut.Code != http.StatusOK {
		t.Fatalf("PUT /api/hub/offers/settings failed: %d %s", osPut.Code, osPut.Body.String())
	}
	evalRes := doReq(t, h, http.MethodPost, "/api/hub/offers/evaluate", `{"asking_price":50,"offer_price":44}`, nil)
	if evalRes.Code != http.StatusOK || !strings.Contains(evalRes.Body.String(), `"should_accept":true`) {
		t.Fatalf("POST /api/hub/offers/evaluate unexpected: %d %s", evalRes.Code, evalRes.Body.String())
	}
}

func TestHubExtensionSecretAndSearchChallengeStatus(t *testing.T) {
	t.Setenv("VINTED_HUB_EXT_SECRET", "top-secret-ext")

	var searches atomic.Int64
	mockChallenged := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			http.SetCookie(w, &http.Cookie{Name: "access_token_web", Value: "tok", Path: "/"})
			w.WriteHeader(http.StatusOK)
		case "/svc-catalogue/items":
			searches.Add(1)
			if r.URL.Query().Get("search_text") == "challenge" {
				w.Header().Set("Cf-Mitigated", "challenge")
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.Header().Set("Retry-After", "10")
			w.WriteHeader(http.StatusTooManyRequests)
		}
	}))
	defer mockChallenged.Close()

	cfg := newTestConfig()
	runner, err := monitor.NewRunner(cfg, nil, nil, func(m vinted.Market) (*vinted.Client, error) {
		return vinted.NewClient(vinted.ClientConfig{
			Market:     m,
			WebBaseURL: mockChallenged.URL,
			APIBaseURL: mockChallenged.URL,
			HTTPClient: mockChallenged.Client(),
		})
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	srv, err := NewServer(ServerOptions{Config: cfg, Runner: runner})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	// Missing secret rejected on /api/ext/ping.
	if rec := doReq(t, h, http.MethodGet, "/api/ext/ping", "", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without extension secret, got %d", rec.Code)
	}
	// Correct secret accepted.
	if rec := doReq(t, h, http.MethodGet, "/api/ext/ping", "", map[string]string{
		"X-Extension-Secret": "top-secret-ext",
	}); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid extension secret, got %d %s", rec.Code, rec.Body.String())
	}

	// Upstream challenge maps to 503, upstream 429 maps to 429.
	if rec := doReq(t, h, http.MethodGet, "/api/search?market=uk&q=challenge", "", nil); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on challenge, got %d %s", rec.Code, rec.Body.String())
	}
	// Each market has its own connection, so the challenge above does not pause this one.
	if rec := doReq(t, h, http.MethodGet, "/api/search?market=fr&q=ratelimit", "", nil); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on throttle, got %d %s", rec.Code, rec.Body.String())
	}
	// Both markets are now resting: the hub answers for them without contacting Vinted.
	for market, want := range map[string]int{"uk": http.StatusServiceUnavailable, "fr": http.StatusTooManyRequests} {
		sent := searches.Load()
		rec := doReq(t, h, http.MethodGet, "/api/search?q=again&market="+market, "", nil)
		if rec.Code != want || rec.Header().Get("Retry-After") == "" || searches.Load() != sent {
			t.Fatalf("%s while resting: got %d (Retry-After %q, %d requests sent) %s", market, rec.Code,
				rec.Header().Get("Retry-After"), searches.Load()-sent, rec.Body.String())
		}
	}

	// Same-origin dashboard extension routes stay accessible even when VINTED_HUB_EXT_SECRET is set,
	// while cross-origin mutations on /api/hub/ext/* remain CSRF-blocked.
	if rec := doReq(t, h, http.MethodGet, "/api/hub/ext/status", "", nil); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/hub/ext/status with ext secret set, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := doReq(t, h, http.MethodPost, "/api/hub/ext/disconnect", `{}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on same-origin /api/hub/ext/disconnect, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := doReq(t, h, http.MethodPost, "/api/hub/ext/disconnect", `{}`, map[string]string{
		"Origin": "https://evil.example",
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on cross-origin /api/hub/ext/disconnect, got %d", rec.Code)
	}
}

func TestHubSearchNaNInfWatchDedupAndOrderLabelRejection(t *testing.T) {
	cfg := newTestConfig()
	// Replace default broad watch with a Nike-filtered broad watch plus a per_page=24 query watch.
	maxP := 250.0
	cfg.Watches = []config.WatchConfig{
		{
			Name:    "uk-nike-only",
			Market:  "uk",
			Mode:    config.ModeBroad,
			PerPage: 96,
			Brands:  []string{"Nike"},
		},
		{
			Name:    "uk-arcteryx-24",
			Market:  "uk",
			Mode:    config.ModeQuery,
			PerPage: 24,
			Query: config.QueryConfig{
				SearchText: "arcteryx",
				PriceTo:    &maxP,
			},
		},
	}
	cfg.ApplyDefaults()

	runner, err := monitor.NewRunner(cfg, nil, nil, func(m vinted.Market) (*vinted.Client, error) {
		return vinted.NewClient(vinted.ClientConfig{Market: m})
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	srv, err := NewServer(ServerOptions{Config: cfg, Runner: runner})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	// 1. /api/search rejects NaN and Inf price bounds.
	for _, qs := range []string{
		"market=uk&price_from=NaN",
		"market=uk&price_to=Inf",
		"market=uk&price_to=-Inf",
		"market=uk&price_from=-5",
	} {
		rec := doReq(t, h, http.MethodGet, "/api/search?"+qs, "", nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for /api/search?%s, got %d %s", qs, rec.Code, rec.Body.String())
		}
	}

	// 2. /api/hub/orders rejects untrusted javascript: label_url.
	badOrd := doReq(t, h, http.MethodPost, "/api/hub/orders", `{"item_title":"X","sale_price":20,"label_url":"javascript:alert(1)"}`, nil)
	if badOrd.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for untrusted order label_url, got %d %s", badOrd.Code, badOrd.Body.String())
	}

	// 3. /api/ext/watch-url does NOT falsely dedup unfiltered broad URL against filtered broad watch uk-nike-only.
	validExtOrigin := "chrome-extension://aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	broadRec := doReq(t, h, http.MethodPost, "/api/ext/watch-url", `{"url":"https://www.vinted.co.uk/catalog"}`, map[string]string{
		"Origin": validExtOrigin,
	})
	if broadRec.Code != http.StatusOK || !strings.Contains(broadRec.Body.String(), `"created":true`) {
		t.Fatalf("expected new broad watch created (not shadowed by filtered uk-nike-only), got %d %s", broadRec.Code, broadRec.Body.String())
	}

	// 4. /api/ext/watch-url DOES dedup equivalent query watch even though existing has per_page=24 vs imported default 96.
	queryRec := doReq(t, h, http.MethodPost, "/api/ext/watch-url", `{"url":"https://www.vinted.co.uk/catalog?search_text=arcteryx&price_to=250"}`, map[string]string{
		"Origin": validExtOrigin,
	})
	if queryRec.Code != http.StatusOK || !strings.Contains(queryRec.Body.String(), `"created":false`) {
		t.Fatalf("expected query watch deduped across different per_page, got %d %s", queryRec.Code, queryRec.Body.String())
	}
}
