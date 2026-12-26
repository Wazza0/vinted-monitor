package monitor

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/Wazza0/vinted-monitor/internal/config"
	"github.com/Wazza0/vinted-monitor/internal/matcher"
	"github.com/Wazza0/vinted-monitor/internal/vinted"
)

func TestEstimatedProfit(t *testing.T) {
	resale := 40.0
	zero := 0.0
	tests := []struct {
		name   string
		price  string
		total  string
		resale *float64
		want   float64
		ok     bool
	}{
		{"uses total including buyer protection", "18.00", "19.60", &resale, 20.40, true},
		{"falls back to the listed price", "18.00", "", &resale, 22, true},
		{"can be a loss", "50.00", "53.20", &resale, -13.20, true},
		{"no resale price", "18.00", "19.60", nil, 0, false},
		{"zero resale price", "18.00", "19.60", &zero, 0, false},
		{"unreadable price", "", "", &resale, 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev := Event{ResalePrice: tt.resale, Item: vinted.Item{
				Price: vinted.Money{Amount: tt.price}, TotalItemPrice: vinted.Money{Amount: tt.total},
			}}
			if got, ok := ev.EstimatedProfit(); got != tt.want || ok != tt.ok {
				t.Errorf("EstimatedProfit() = %v, %v, want %v, %v", got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestRunnerSkipsMutedItemsAndReloadsLive(t *testing.T) {
	var poll atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/svc-catalogue/items" {
			return
		}
		n := poll.Add(1)
		items := make([]vinted.Item, 0, 3)
		for i, seller := range []string{"spamshop", "alex", "sam"} {
			title := "Nike Jacket"
			if seller == "sam" {
				title = "Nike Jacket kids"
			}
			id := n*10 + int64(i)
			items = append(items, vinted.Item{
				ID: id, Title: title, URL: fmt.Sprintf("/items/%d", id),
				Price: vinted.Money{Amount: "20.00", CurrencyCode: "GBP"}, User: vinted.User{Login: seller},
			})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(vinted.CatalogResponse{Items: items})
	}))
	defer srv.Close()

	resale := 45.0
	noCatchup := 0
	cfg := &config.Config{
		Pacing:  config.PacingConfig{MaxCatchupPages: &noCatchup},
		Mute:    config.MuteConfig{Sellers: []string{"@SpamShop"}, Keywords: []string{"kids"}},
		Watches: []config.WatchConfig{{Name: "nike", Market: "uk", ResalePrice: &resale}},
	}
	cfg.ApplyDefaults()

	emitter := &captureEmitter{}
	runner, err := NewRunner(cfg, emitter, nil, func(m vinted.Market) (*vinted.Client, error) {
		return vinted.NewClient(vinted.ClientConfig{Market: m, WebBaseURL: srv.URL, APIBaseURL: srv.URL, HTTPClient: srv.Client()})
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}
	seen := matcher.NewSeenSet(100)
	pollOnce := func() {
		t.Helper()
		pacing, _, dedupCap, _ := runner.snapshotSettings()
		if _, _, err := runner.pollOnce(context.Background(), runner.active["uk|broad"], seen, true, pacing, dedupCap); err != nil {
			t.Fatalf("pollOnce: %v", err)
		}
	}

	pollOnce()
	events := emitter.list()
	if len(events) != 1 || events[0].Item.User.Login != "alex" {
		t.Fatalf("want only alex's item while spamshop and kids are muted, got %+v", events)
	}
	if events[0].ResalePrice == nil || *events[0].ResalePrice != resale {
		t.Fatalf("event should carry the watch's resale price, got %v", events[0].ResalePrice)
	}
	if got := runner.Status()[0].MutedTotal; got != 2 {
		t.Fatalf("MutedTotal = %d, want 2", got)
	}

	runner.ReloadMute(config.MuteConfig{})
	pollOnce()
	if got := len(emitter.list()); got != 4 {
		t.Fatalf("want all 3 new items after clearing the mute list, got %d events in total", got)
	}
	if got := runner.Status()[0].MutedTotal; got != 2 {
		t.Fatalf("MutedTotal = %d after unmuting, want it to stay 2", got)
	}
}
