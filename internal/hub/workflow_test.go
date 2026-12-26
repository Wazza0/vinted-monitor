package hub

import (
	"bytes"
	"encoding/csv"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := NewStore("")
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	return s
}

func ptr[T any](v T) *T { return &v }

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestDealCostBasis(t *testing.T) {
	tests := []struct {
		name string
		deal SavedDeal
		want float64
	}{
		{"own figure wins", SavedDeal{ListedPrice: 20, TotalPrice: 21.70, TargetBuyPrice: ptr(15.0)}, 35},
		{"then total with buyer protection", SavedDeal{ListedPrice: 20, TotalPrice: 21.70}, 28.30},
		{"then listed price", SavedDeal{ListedPrice: 20}, 30},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.deal.Title = "Fleece"
			tt.deal.EstResalePrice = ptr(50.0)
			s := newTestStore(t)
			d := must(s.SaveDeal(tt.deal))
			if d.EstProfit == nil || *d.EstProfit != tt.want {
				t.Fatalf("EstProfit = %v, want %v", d.EstProfit, tt.want)
			}
			inv, _, err := s.PromoteDealToInventory(d.ID, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := 50 - *inv.BuyPrice; round2(got) != tt.want {
				t.Fatalf("promoted buy price %v implies profit %v, want %v", *inv.BuyPrice, got, tt.want)
			}
		})
	}
}

func TestListedAt(t *testing.T) {
	s := newTestStore(t)
	past := time.Now().Add(-40 * 24 * time.Hour).UTC().Truncate(time.Second)

	if got := must(s.CreateInventory(InventoryItem{Title: "a", Status: "active", ListedAt: &past})); !got.ListedAt.Equal(past) {
		t.Errorf("a past listing date should be kept: got %v, want %v", got.ListedAt, past)
	}
	future := time.Now().Add(time.Hour)
	if got := must(s.CreateInventory(InventoryItem{Title: "b", Status: "active", ListedAt: &future})); got.ListedAt.After(time.Now()) {
		t.Errorf("a future listing date should not be kept: %v", got.ListedAt)
	}

	draft := must(s.CreateInventory(InventoryItem{Title: "c", Status: "draft"}))
	if draft.ListedAt != nil {
		t.Errorf("drafts are not listed yet, got %v", draft.ListedAt)
	}
	if got := must(s.UpdateInventory(draft.ID, InventoryPatch{Status: ptr("active")})); got.ListedAt == nil {
		t.Error("listing a draft should set ListedAt")
	}
}

func TestCounts(t *testing.T) {
	s := newTestStore(t)
	for _, status := range []string{"watching", "offered", "bought", "passed"} {
		must(s.SaveDeal(SavedDeal{Title: status, Status: status, ListedPrice: 5}))
	}
	must(s.CreateOrder(OrderRecord{ItemTitle: "a", Status: "pending_shipment", SalePrice: 10}))
	must(s.CreateOrder(OrderRecord{ItemTitle: "b", Status: "completed", SalePrice: 10}))
	must(s.CreateInventory(InventoryItem{Title: "a", NeedsReview: true}))
	must(s.CreateInventory(InventoryItem{Title: "b"}))

	if got, want := s.Counts(), (Counts{OpenDeals: 2, ToShip: 1, NeedsCost: 1}); got != want {
		t.Fatalf("Counts() = %+v, want %+v", got, want)
	}
}

func TestAnalyticsNeverMixesCurrencies(t *testing.T) {
	s := newTestStore(t)
	for _, o := range []OrderRecord{
		{ItemTitle: "a", Currency: "EUR", SalePrice: 30, BuyPriceAtSale: ptr(10.0)},
		{ItemTitle: "b", Currency: "EUR", SalePrice: 20, BuyPriceAtSale: ptr(5.0)},
		{ItemTitle: "c", Currency: "PLN", SalePrice: 400, BuyPriceAtSale: ptr(100.0)},
		{ItemTitle: "d", Currency: "EUR", SalePrice: 999, Status: "cancelled"},
	} {
		must(s.CreateOrder(o))
	}
	must(s.CreateInventory(InventoryItem{Title: "e", Status: "active", Currency: "EUR", Price: 25}))
	must(s.CreateInventory(InventoryItem{Title: "f", Status: "active", Currency: "PLN", Price: 300}))

	rep := s.ComputeAnalytics(30)
	if rep.Currency != "EUR" || rep.OtherCurrencyOrders != 1 {
		t.Fatalf("currency %q with %d other orders, want EUR with 1", rep.Currency, rep.OtherCurrencyOrders)
	}
	if rep.Revenue != 50 || rep.TotalProfit != 35 || rep.SalesCount != 2 {
		t.Fatalf("revenue %v, profit %v, sales %d; want 50, 35, 2", rep.Revenue, rep.TotalProfit, rep.SalesCount)
	}
	if rep.InventoryListValue != 25 || rep.ActiveInventory != 2 {
		t.Fatalf("list value %v over %d active, want 25 (EUR only) over 2", rep.InventoryListValue, rep.ActiveInventory)
	}
}

func TestAnalyticsAgingBuckets(t *testing.T) {
	s := newTestStore(t)
	for _, days := range []int{0, 14, 15, 30, 31, 60, 61, 400} {
		at := time.Now().Add(-time.Duration(days)*24*time.Hour - time.Minute)
		must(s.CreateInventory(InventoryItem{Title: "x", Status: "active", Price: 10, ListedAt: &at}))
	}
	must(s.CreateInventory(InventoryItem{Title: "draft", Status: "draft", Price: 10}))

	for _, b := range s.ComputeAnalytics(30).Aging {
		if b.Count != 2 || b.ListValue != 20 {
			t.Errorf("bucket %q has %d items worth %v, want 2 worth 20", b.Label, b.Count, b.ListValue)
		}
	}
}

func TestAnalyticsWatchPerformance(t *testing.T) {
	s := newTestStore(t)
	must(s.SaveDeal(SavedDeal{Title: "a", Watch: "nike", ListedPrice: 10, EstResalePrice: ptr(30.0), Status: "bought"}))
	must(s.SaveDeal(SavedDeal{Title: "b", Watch: "nike", ListedPrice: 10, EstResalePrice: ptr(99.0), Status: "passed"}))
	must(s.SaveDeal(SavedDeal{Title: "c", Watch: "arc", ListedPrice: 10}))
	must(s.SaveDeal(SavedDeal{Title: "from search", ListedPrice: 10}))

	got := s.ComputeAnalytics(30).Watches
	want := []WatchPerformance{{Watch: "nike", Saved: 2, Bought: 1, EstProfit: 20}, {Watch: "arc", Saved: 1}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("Watches = %+v, want %+v", got, want)
	}
}

func TestExportCSV(t *testing.T) {
	s := newTestStore(t)
	must(s.SaveDeal(SavedDeal{Title: `=HYPERLINK("https://evil.example","x")`, Seller: "@cmd", Notes: "size 9, \"boxed\"", ListedPrice: 12.5}))
	must(s.CreateInventory(InventoryItem{Title: "Écharpe", SKU: "+44", Price: 20, Status: "active"}))
	must(s.CreateOrder(OrderRecord{ItemTitle: "-10% sale", SalePrice: 30, BuyPriceAtSale: ptr(12.0)}))

	column := func(kind, name string) string {
		t.Helper()
		var buf bytes.Buffer
		if err := s.ExportCSV(&buf, kind); err != nil {
			t.Fatalf("ExportCSV(%s): %v", kind, err)
		}
		text, hadBOM := strings.CutPrefix(buf.String(), "\ufeff")
		if !hadBOM {
			t.Errorf("%s export has no byte order mark, so Excel misreads accents", kind)
		}
		rows, err := csv.NewReader(strings.NewReader(text)).ReadAll()
		if err != nil || len(rows) != 2 {
			t.Fatalf("%s export: %d rows, err %v; want a header and one record", kind, len(rows), err)
		}
		for i, h := range rows[0] {
			if h == name {
				return rows[1][i]
			}
		}
		t.Fatalf("%s export has no %q column: %q", kind, name, rows[0])
		return ""
	}

	for _, tt := range []struct{ kind, column, want string }{
		{"deals", "title", `'=HYPERLINK("https://evil.example","x")`},
		{"deals", "seller", "'@cmd"},
		{"deals", "notes", `size 9, "boxed"`},
		{"deals", "listed_price", "12.50"},
		{"inventory", "title", "Écharpe"},
		{"inventory", "sku", "'+44"},
		{"inventory", "buy_price", ""},
		{"orders", "item", "'-10% sale"},
		{"orders", "profit", "18.00"},
	} {
		if got := column(tt.kind, tt.column); got != tt.want {
			t.Errorf("%s.%s = %q, want %q", tt.kind, tt.column, got, tt.want)
		}
	}

	if err := s.ExportCSV(&bytes.Buffer{}, "secrets"); err == nil {
		t.Error("an unknown export kind should be an error")
	}
}

func TestExportJSONRestores(t *testing.T) {
	s := newTestStore(t)
	deal := must(s.SaveDeal(SavedDeal{Title: "Fleece", ListedPrice: 20, EstResalePrice: ptr(45.0)}))
	must(s.CreateInventory(InventoryItem{Title: "Boots", BuyPrice: ptr(9.0)}))

	path := filepath.Join(t.TempDir(), "backup.json")
	if err := os.WriteFile(path, must(s.ExportJSON()), 0o600); err != nil {
		t.Fatal(err)
	}
	restored, err := NewStore(path)
	if err != nil {
		t.Fatalf("backup does not load: %v", err)
	}
	deals, items := restored.ListDeals("", ""), restored.ListInventory("", "")
	if len(deals) != 1 || deals[0].Title != "Fleece" || *deals[0].EstProfit != 25 || len(items) != 1 || *items[0].BuyPrice != 9 {
		t.Fatalf("restored data differs: %+v %+v", deals, items)
	}
	if next := must(restored.SaveDeal(SavedDeal{Title: "next"})); next.ID <= deal.ID {
		t.Fatalf("restored store reused ID %d", next.ID)
	}
}
