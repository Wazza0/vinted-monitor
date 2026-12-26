package monitor

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/Wazza0/vinted-monitor/internal/config"
	"github.com/Wazza0/vinted-monitor/internal/vinted"
)

func TestRunnerSearchCatalogCachesClientsAndHandlesErrors(t *testing.T) {
	var factoryCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			http.SetCookie(w, &http.Cookie{Name: "access_token_web", Value: "tok", Path: "/"})
			w.WriteHeader(http.StatusOK)
		case "/svc-catalogue/items":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(vinted.CatalogResponse{
				Items: []vinted.Item{
					{ID: 501, Title: "Arc'teryx Beta", Price: vinted.Money{Amount: "120.00", CurrencyCode: "GBP"}},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := &config.Config{
		Watches: []config.WatchConfig{{Name: "uk-all", Market: "uk"}},
	}
	cfg.ApplyDefaults()

	runner, err := NewRunner(cfg, nil, nil, func(m vinted.Market) (*vinted.Client, error) {
		factoryCalls.Add(1)
		return vinted.NewClient(vinted.ClientConfig{
			Market:     m,
			WebBaseURL: srv.URL,
			APIBaseURL: srv.URL,
			HTTPClient: srv.Client(),
		})
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	if factoryCalls.Load() != 1 {
		t.Fatalf("expected 1 initial client (uk), got %d", factoryCalls.Load())
	}

	// Search UK should reuse existing client.
	resUK, err := runner.SearchCatalog(context.Background(), "uk", "page=1&per_page=5")
	if err != nil {
		t.Fatalf("SearchCatalog uk: %v", err)
	}
	if len(resUK.Response.Items) != 1 || resUK.Market.Code != "uk" || factoryCalls.Load() != 1 {
		t.Fatalf("unexpected UK search result/caching: %+v factoryCalls=%d", resUK, factoryCalls.Load())
	}

	// Search FR should lazily construct and cache FR client.
	resFR1, err := runner.SearchCatalog(context.Background(), "fr", "page=1&per_page=5")
	if err != nil || resFR1.Market.Code != "fr" {
		t.Fatalf("SearchCatalog fr #1: %+v err=%v", resFR1, err)
	}
	_, err = runner.SearchCatalog(context.Background(), "fr", "page=1&per_page=5")
	if err != nil {
		t.Fatalf("SearchCatalog fr #2: %v", err)
	}
	if factoryCalls.Load() != 2 {
		t.Fatalf("expected cached FR client (2 total factory calls), got %d", factoryCalls.Load())
	}

	// Unknown market returns error without invoking factory.
	if _, err := runner.SearchCatalog(context.Background(), "mars", "page=1"); err == nil {
		t.Fatalf("expected error for unknown market")
	}
}
