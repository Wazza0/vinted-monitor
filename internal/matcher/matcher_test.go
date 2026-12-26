package matcher

import (
	"testing"

	"github.com/Wazza0/vinted-monitor/internal/config"
	"github.com/Wazza0/vinted-monitor/internal/vinted"
)

func TestSeenSetEvictionAndOutOfOrderIDs(t *testing.T) {
	s := NewSeenSet(3)
	if !s.Mark(100) || !s.Mark(95) || !s.Mark(105) {
		t.Fatal("expected out-of-order IDs to all be accepted as new")
	}
	if s.Mark(95) {
		t.Fatal("expected duplicate ID 95 to be rejected")
	}
	// Adding a 4th item evicts 100 (FIFO oldest).
	if !s.Mark(110) {
		t.Fatal("expected 110 to be accepted")
	}
	if !s.Mark(100) {
		t.Fatal("expected evicted ID 100 to be treated as new again")
	}
	if s.Len() != 3 {
		t.Fatalf("expected len 3, got %d", s.Len())
	}
}

func TestRuleMatching(t *testing.T) {
	maxPrice := 45.0
	minPrice := 10.0
	rule := NewRule(config.WatchConfig{
		Name:            "nike-hoodie",
		Brands:          []string{"Nike"},
		IncludeAll:      []string{"hoodie"},
		IncludeAny:      []string{"black", "grey"},
		Exclude:         []string{"kids"},
		MinPrice:        &minPrice,
		MaxPrice:        &maxPrice,
		Currency:        "GBP",
		ExcludePromoted: true,
	})

	good := vinted.Item{
		Title:   "Vintage Black Hoodie",
		Price:   vinted.Money{Amount: "30.00", CurrencyCode: "GBP"},
		ItemBox: vinted.ItemBox{FirstLine: "Nike", SecondLine: "L · Very good"},
	}
	if !rule.Match(good) {
		t.Fatal("expected matching item to pass")
	}

	promoted := good
	promoted.Promoted = true
	if rule.Match(promoted) {
		t.Fatal("expected promoted item to be excluded")
	}

	kids := good
	kids.Title = "Kids Black Hoodie"
	if rule.Match(kids) {
		t.Fatal("expected excluded keyword to reject item")
	}

	tooPricey := good
	tooPricey.Price.Amount = "50.00"
	if rule.Match(tooPricey) {
		t.Fatal("expected item above max_price to be rejected")
	}

	wrongBrand := good
	wrongBrand.ItemBox.FirstLine = "Adidas"
	if rule.Match(wrongBrand) {
		t.Fatal("expected wrong brand to be rejected")
	}
}

func TestMuteList(t *testing.T) {
	item := vinted.Item{
		Title:   "Nike Tech Fleece",
		User:    vinted.User{Login: "SpamShop"},
		ItemBox: vinted.ItemBox{FirstLine: "Nike", SecondLine: "L · Very good"},
	}
	tests := []struct {
		name string
		mute *MuteList
		want bool
	}{
		{"nil list", nil, false},
		{"empty list", NewMuteList(config.MuteConfig{}), false},
		{"seller, any case and @", NewMuteList(config.MuteConfig{Sellers: []string{"@spamSHOP"}}), true},
		{"seller must match whole name", NewMuteList(config.MuteConfig{Sellers: []string{"spam"}}), false},
		{"keyword in title", NewMuteList(config.MuteConfig{Keywords: []string{"TECH"}}), true},
		{"keyword in details", NewMuteList(config.MuteConfig{Keywords: []string{"very good"}}), true},
		{"unrelated keyword", NewMuteList(config.MuteConfig{Keywords: []string{"kids"}}), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.mute.Match(item); got != tt.want {
				t.Errorf("Match() = %v, want %v", got, tt.want)
			}
		})
	}
}
