package vinted

import (
	"net/url"
	"testing"
)

func TestConditionAndColorLookups(t *testing.T) {
	if id, ok := ConditionID("new_with_tags"); !ok || id != 6 {
		t.Fatalf("expected new_with_tags=6, got %d %v", id, ok)
	}
	if id, ok := ConditionID("new"); !ok || id != 1 {
		t.Fatalf("expected alias new=1, got %d %v", id, ok)
	}
	if id, ok := ConditionID("fair"); !ok || id != 4 {
		t.Fatalf("expected alias fair=4, got %d %v", id, ok)
	}
	if key, ok := ConditionKey(2); !ok || key != "very_good" {
		t.Fatalf("expected 2=very_good, got %q %v", key, ok)
	}
	if _, ok := ConditionID("unknown"); ok {
		t.Fatalf("expected unknown condition to fail")
	}

	if id, ok := ColorID("gray"); !ok || id != 3 {
		t.Fatalf("expected alias gray=3, got %d %v", id, ok)
	}
	for name, want := range map[string]int{"multicolor": 15, "red": 7, "blue": 9, "Light blue": 26} {
		if id, ok := ColorID(name); !ok || id != want {
			t.Fatalf("expected %s=%d, got %d %v", name, want, id, ok)
		}
	}
	if key, ok := ColorKey(1); !ok || key != "black" {
		t.Fatalf("expected 1=black, got %q %v", key, ok)
	}
	if _, ok := ColorKey(999); ok {
		t.Fatalf("expected unknown color id to fail")
	}
}

func TestSearchParamsEncode(t *testing.T) {
	from := 10.0
	to := 45.5
	encoded := (SearchParams{
		SearchText: "nike acg",
		PriceFrom:  &from,
		PriceTo:    &to,
		Currency:   "gbp",
		Order:      "price_low_to_high",
		Page:       2,
		PerPage:    200, // clamped to 96
		AttributeIDs: map[string][]int{
			"brand":  {53, 14, 53, 0, -1},
			"status": {2, 6},
		},
	}).Encode()

	vals, err := url.ParseQuery(encoded)
	if err != nil {
		t.Fatalf("ParseQuery: %v", err)
	}
	if vals.Get("page") != "2" || vals.Get("per_page") != "96" || vals.Get("order") != "price_low_to_high" {
		t.Fatalf("unexpected paging/order: %v", vals)
	}
	if vals.Get("search_text") != "nike acg" || vals.Get("price_from") != "10" || vals.Get("price_to") != "45.5" || vals.Get("currency") != "GBP" {
		t.Fatalf("unexpected filter params: %v", vals)
	}
	if vals.Get("attribute_ids[brand]") != "14,53" || vals.Get("attribute_ids[status]") != "2,6" {
		t.Fatalf("unexpected attribute_ids: %v", vals)
	}
}

func TestComputePriceComps(t *testing.T) {
	empty := ComputePriceComps(nil)
	if empty.Count != 0 {
		t.Fatalf("expected empty comps, got %+v", empty)
	}

	items := []Item{
		{Price: Money{Amount: "10.00", CurrencyCode: "GBP"}},
		{Price: Money{Amount: "20.00", CurrencyCode: "GBP"}},
		{Price: Money{Amount: "30.00", CurrencyCode: "GBP"}},
		{Price: Money{Amount: "40.00", CurrencyCode: "GBP"}},
		{Price: Money{Amount: "bad", CurrencyCode: "GBP"}},
		{Price: Money{Amount: "0", CurrencyCode: "GBP"}},
	}
	comps := ComputePriceComps(items)
	if comps.Count != 4 || comps.Currency != "GBP" {
		t.Fatalf("unexpected count/currency: %+v", comps)
	}
	if comps.Min != 10 || comps.Max != 40 || comps.Median != 25 || comps.Avg != 25 || comps.P25 != 17.5 || comps.P75 != 32.5 {
		t.Fatalf("unexpected price stats: %+v", comps)
	}
}

func TestIsTrustedLabelURL(t *testing.T) {
	valid := []string{
		"https://www.vinted.co.uk/shipments/123/label.pdf",
		"https://labels.vinted.net/abc.pdf",
		"https://api.vinted.com.au/label.pdf",
		"https://www.vinted.fr/label",
	}
	for _, u := range valid {
		if !IsTrustedLabelURL(u) {
			t.Errorf("expected trusted URL %q", u)
		}
	}

	invalid := []string{
		"",
		"http://www.vinted.co.uk/label.pdf", // must be https
		"https://evil-vinted.co.uk/label.pdf",
		"https://vinted.co.uk.evil.com/label.pdf",
		"javascript:alert(1)",
		"https://127.0.0.1/internal",
	}
	for _, u := range invalid {
		if IsTrustedLabelURL(u) {
			t.Errorf("expected untrusted URL %q to be rejected", u)
		}
	}
}
