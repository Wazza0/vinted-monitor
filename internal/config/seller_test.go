package config

import (
	"strings"
	"testing"
)

func TestSellerWatchFromProfileURL(t *testing.T) {
	w, err := ParseCatalogURL("https://www.vinted.co.uk/member/187745662-traceytom2?tab=closet")
	if err != nil {
		t.Fatal(err)
	}
	if w.Mode != ModeSeller || w.SellerID != 187745662 || w.Market != "uk" || w.Name != "uk-seller-traceytom2" || w.PerPage != DefaultSellerPerPage {
		t.Fatalf("watch = %+v", w)
	}
	if got := w.FeedKey(); got != "uk|seller|187745662" {
		t.Fatalf("feed key = %q", got)
	}
	cfg := &Config{Watches: []WatchConfig{w}}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"https://www.vinted.co.uk/member/", "https://www.vinted.co.uk/member/tracey", "https://example.com/member/1-a"} {
		if _, err := ParseCatalogURL(bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func TestAutomationFields(t *testing.T) {
	price := func(v float64) *float64 { return &v }
	for _, tc := range []struct {
		name  string
		watch WatchConfig
		err   string
	}{
		{"profit rule", WatchConfig{ResalePrice: price(60), AutoSaveDeal: true, AutoSaveMinProfit: price(15), AutoQueueOffer: true}, ""},
		{"no resale price to work from", WatchConfig{AutoSaveDeal: true}, "need a resale_price"},
		{"offer without a resale price", WatchConfig{AutoQueueOffer: true}, "need a resale_price"},
		{"negative profit", WatchConfig{ResalePrice: price(60), AutoSaveMinProfit: price(-1)}, "auto_save_min_profit"},
		{"seller mode without a seller", WatchConfig{Mode: ModeSeller}, "go together"},
		{"seller on a broad watch", WatchConfig{Mode: ModeBroad, SellerID: 4}, "go together"},
	} {
		tc.watch.Name, tc.watch.Market = "w", "uk"
		cfg := &Config{Watches: []WatchConfig{tc.watch}}
		cfg.ApplyDefaults()
		err := cfg.Validate()
		if (tc.err == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.err)) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}

	cfg := &Config{Watches: []WatchConfig{{Name: "w", ResalePrice: price(60), AutoSaveDeal: true, AutoSaveMinProfit: price(15)}}}
	cp := cfg.Clone()
	*cp.Watches[0].AutoSaveMinProfit = 99
	if got := cfg.Watches[0].Automation(); got != (Automation{SaveDeal: true, MinProfit: 15}) {
		t.Fatalf("Clone shares the threshold: %+v", got)
	}
}
