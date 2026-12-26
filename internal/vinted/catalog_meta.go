package vinted

import (
	"fmt"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// Vinted API status codes observed on web/mobile JSON responses.
const (
	CodeSuccess      = 0
	CodeInvalidToken = 100
	CodeNotFound     = 104
	CodeAccessDenied = 106
)

// AttributeOption describes a Vinted numeric filter ID and its normalized key/label.
type AttributeOption struct {
	ID    int    `json:"id"`
	Key   string `json:"key"`
	Label string `json:"label"`
}

// ConditionOptions lists Vinted item condition status_id values (attribute_ids[status]).
var ConditionOptions = []AttributeOption{
	{ID: 6, Key: "new_with_tags", Label: "New with tags"},
	{ID: 1, Key: "new_without_tags", Label: "New without tags"},
	{ID: 2, Key: "very_good", Label: "Very good"},
	{ID: 3, Key: "good", Label: "Good"},
	{ID: 4, Key: "satisfactory", Label: "Satisfactory"},
}

// ColorOptions lists Vinted's color_id values (attribute_ids[color]), checked against the
// live colour filter.
var ColorOptions = []AttributeOption{
	{ID: 1, Key: "black", Label: "Black"},
	{ID: 2, Key: "brown", Label: "Brown"},
	{ID: 3, Key: "grey", Label: "Grey"},
	{ID: 4, Key: "beige", Label: "Beige"},
	{ID: 5, Key: "fuchsia", Label: "Fuchsia"},
	{ID: 6, Key: "purple", Label: "Purple"},
	{ID: 7, Key: "red", Label: "Red"},
	{ID: 8, Key: "yellow", Label: "Yellow"},
	{ID: 9, Key: "blue", Label: "Blue"},
	{ID: 10, Key: "green", Label: "Green"},
	{ID: 11, Key: "orange", Label: "Orange"},
	{ID: 12, Key: "white", Label: "White"},
	{ID: 13, Key: "silver", Label: "Silver"},
	{ID: 14, Key: "gold", Label: "Gold"},
	{ID: 15, Key: "multicolour", Label: "Multicolour"},
	{ID: 16, Key: "khaki", Label: "Khaki"},
	{ID: 17, Key: "turquoise", Label: "Turquoise"},
	{ID: 20, Key: "cream", Label: "Cream"},
	{ID: 21, Key: "apricot", Label: "Apricot"},
	{ID: 22, Key: "coral", Label: "Coral"},
	{ID: 23, Key: "burgundy", Label: "Burgundy"},
	{ID: 24, Key: "pink", Label: "Pink"},
	{ID: 25, Key: "lilac", Label: "Lilac"},
	{ID: 26, Key: "light_blue", Label: "Light blue"},
	{ID: 27, Key: "navy", Label: "Navy"},
	{ID: 28, Key: "dark_green", Label: "Dark green"},
	{ID: 29, Key: "mustard", Label: "Mustard"},
	{ID: 30, Key: "mint", Label: "Mint"},
	{ID: 32, Key: "clear", Label: "Clear"},
}

// ConditionID resolves a normalized condition name (e.g. "very_good", "new") to its Vinted status_id.
func ConditionID(key string) (int, bool) {
	norm := strings.ToLower(strings.TrimSpace(key))
	if norm == "new" {
		norm = "new_without_tags"
	} else if norm == "fair" {
		norm = "satisfactory"
	}
	for _, opt := range ConditionOptions {
		if opt.Key == norm {
			return opt.ID, true
		}
	}
	return 0, false
}

// ConditionKey resolves a Vinted status_id to its normalized condition key.
func ConditionKey(id int) (string, bool) {
	for _, opt := range ConditionOptions {
		if opt.ID == id {
			return opt.Key, true
		}
	}
	return "", false
}

// ColorID resolves a normalized colour name (e.g. "black", "gray") to its Vinted color_id.
func ColorID(key string) (int, bool) {
	norm := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(key)), " ", "_")
	if norm == "gray" {
		norm = "grey"
	} else if norm == "multicolor" {
		norm = "multicolour"
	}
	for _, opt := range ColorOptions {
		if opt.Key == norm {
			return opt.ID, true
		}
	}
	return 0, false
}

// ColorKey resolves a Vinted color_id to its normalized colour key.
func ColorKey(id int) (string, bool) {
	for _, opt := range ColorOptions {
		if opt.ID == id {
			return opt.Key, true
		}
	}
	return "", false
}

// SearchParams defines filters for an on-demand GET /svc-catalogue/items search.
type SearchParams struct {
	SearchText   string
	PriceFrom    *float64
	PriceTo      *float64
	Currency     string
	Order        string
	Page         int
	PerPage      int
	AttributeIDs map[string][]int
}

// Encode serializes SearchParams into canonical /svc-catalogue/items query parameters.
func (p SearchParams) Encode() string {
	page := p.Page
	if page <= 0 {
		page = 1
	}
	perPage := p.PerPage
	if perPage <= 0 {
		perPage = 24
	}
	if perPage > 96 {
		perPage = 96
	}
	order := strings.TrimSpace(p.Order)
	switch order {
	case "newest_first", "price_low_to_high", "price_high_to_low", "relevance":
	default:
		order = "newest_first"
	}

	values := url.Values{}
	values.Set("page", strconv.Itoa(page))
	values.Set("per_page", strconv.Itoa(perPage))
	values.Set("order", order)

	if s := strings.TrimSpace(p.SearchText); s != "" {
		values.Set("search_text", s)
	}
	if p.PriceFrom != nil && !math.IsNaN(*p.PriceFrom) && !math.IsInf(*p.PriceFrom, 0) && *p.PriceFrom >= 0 {
		values.Set("price_from", strconv.FormatFloat(*p.PriceFrom, 'f', -1, 64))
	}
	if p.PriceTo != nil && !math.IsNaN(*p.PriceTo) && !math.IsInf(*p.PriceTo, 0) && *p.PriceTo >= 0 {
		values.Set("price_to", strconv.FormatFloat(*p.PriceTo, 'f', -1, 64))
	}
	if cur := strings.ToUpper(strings.TrimSpace(p.Currency)); cur != "" {
		values.Set("currency", cur)
	}
	for key, ids := range p.AttributeIDs {
		cleanKey := strings.ToLower(strings.TrimSpace(key))
		if cleanKey == "" || len(ids) == 0 {
			continue
		}
		filtered := make([]int, 0, len(ids))
		for _, id := range ids {
			if id > 0 {
				filtered = append(filtered, id)
			}
		}
		if len(filtered) == 0 {
			continue
		}
		slices.Sort(filtered)
		filtered = slices.Compact(filtered)
		parts := make([]string, len(filtered))
		for i, id := range filtered {
			parts[i] = strconv.Itoa(id)
		}
		values.Set("attribute_ids["+cleanKey+"]", strings.Join(parts, ","))
	}
	return values.Encode()
}

// PriceComps summarizes the price distribution of a catalogue search result set
// so resellers can spot underpriced deals immediately.
type PriceComps struct {
	Count    int     `json:"count"`
	Currency string  `json:"currency,omitempty"`
	Min      float64 `json:"min"`
	P25      float64 `json:"p25"`
	Median   float64 `json:"median"`
	Avg      float64 `json:"avg"`
	P75      float64 `json:"p75"`
	Max      float64 `json:"max"`
}

// ComputePriceComps calculates min, quartiles, median, mean, and max prices from items.
func ComputePriceComps(items []Item) PriceComps {
	prices := make([]float64, 0, len(items))
	currencyCounts := make(map[string]int)
	for _, it := range items {
		amt, ok := it.Price.Float()
		if !ok || amt <= 0 {
			continue
		}
		prices = append(prices, amt)
		if cur := strings.ToUpper(strings.TrimSpace(it.Price.CurrencyCode)); cur != "" {
			currencyCounts[cur]++
		}
	}
	if len(prices) == 0 {
		return PriceComps{}
	}
	slices.Sort(prices)

	var sum float64
	for _, p := range prices {
		sum += p
	}
	topCurrency := ""
	topCount := 0
	for cur, cnt := range currencyCounts {
		if cnt > topCount || (cnt == topCount && cur < topCurrency) {
			topCurrency = cur
			topCount = cnt
		}
	}

	return PriceComps{
		Count:    len(prices),
		Currency: topCurrency,
		Min:      round2(prices[0]),
		P25:      round2(percentile(prices, 0.25)),
		Median:   round2(percentile(prices, 0.50)),
		Avg:      round2(sum / float64(len(prices))),
		P75:      round2(percentile(prices, 0.75)),
		Max:      round2(prices[len(prices)-1]),
	}
}

func percentile(sorted []float64, q float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if n == 1 {
		return sorted[0]
	}
	pos := q * float64(n-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	if lo == hi {
		return sorted[lo]
	}
	frac := pos - float64(lo)
	return sorted[lo]*(1-frac) + sorted[hi]*frac
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

// IsTrustedLabelURL validates that a shipping label URL uses HTTPS and points to a
// legitimate Vinted market or CDN host (preventing SSRF or untrusted redirects).
func IsTrustedLabelURL(rawURL string) bool {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return false
	}
	u, err := url.Parse(trimmed)
	if err != nil || !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return false
	}
	if host == "vinted.net" || strings.HasSuffix(host, ".vinted.net") {
		return true
	}
	for _, m := range markets {
		if host == m.Domain || strings.HasSuffix(host, "."+m.Domain) {
			return true
		}
	}
	return false
}

// APIReferenceEntry documents a verified Vinted API endpoint or operational quirk.
type APIReferenceEntry struct {
	Category string `json:"category"`
	Endpoint string `json:"endpoint"`
	Notes    string `json:"notes"`
}

// APIReference returns verified Vinted API findings from live benchmarks and extension integration.
func APIReference() []APIReferenceEntry {
	return []APIReferenceEntry{
		{
			Category: "Public Catalogue (Fastest Proxyless)",
			Endpoint: fmt.Sprintf("GET %s/svc-catalogue/items", EdgeAPIBaseURL),
			Notes:    "Global edge gateway accepting Bearer access_token_web from zero-body HEAD /; ~17-32% faster than regional api.<domain> with automatic fallback.",
		},
		{
			Category: "Public Catalogue Filters",
			Endpoint: "attribute_ids[brand|catalog|size|status|color|material]=id1,id2",
			Notes:    "Legacy brand_ids=53 is ignored on /svc-catalogue/items; use attribute_ids[...] and sub-unit price micro-stepping for live cache-busting.",
		},
		{
			Category: "Brand lookup",
			Endpoint: "GET /svc-filters/filters/search?filter_search_code=brand&filter_search_text=<text>",
			Notes:    "Up to 10 brands with their IDs. Works with the anonymous session.",
		},
		{
			Category: "Filter values",
			Endpoint: "GET /svc-filters/filters/facets?filter_code=<size|color|material|status>&attribute_ids[catalog]=<id>",
			Notes:    "IDs and live listing counts. Sizes need a category. Labels follow the anonymous session, which is French.",
		},
		{
			Category: "Category tree",
			Endpoint: "GET /svc-navigation/navigation_catalogs",
			Notes:    "The full category tree in the market's language, about 90 KB compressed.",
		},
		{
			Category: "Seller wardrobe",
			Endpoint: "GET https://www.<domain>/api/v2/wardrobe/<uid>/items?order=newest_first",
			Notes:    "Works anonymously with the session cookie. user_ids[] on /svc-catalogue/items is ignored.",
		},
		{
			Category: "Pagination Catch-up",
			Endpoint: "GET /svc-catalogue/items?page=2&time=<pagination.time>",
			Notes:    "Snapshot-aligned catch-up prevents missed listings during high-velocity bursts when page 1 is 100% unseen.",
		},
		{
			Category: "Authenticated User Listings & Updates (Extension)",
			Endpoint: "GET /api/v2/wardrobe/<uid>/items  |  GET/PUT /api/v2/item_upload/items/<id>",
			Notes:    "Fallback GET /api/v2/catalog/items?user_ids[]=<uid> requires array syntax (user_id=X returns unrelated items). PUT item updates must GET first to preserve color_ids (from color1_id/color2_id) and assigned_photos.",
		},
		{
			Category: "Orders, Offers & Shipping (Extension)",
			Endpoint: "GET /api/v2/my_orders?type=sold  |  POST /api/v2/transactions/<id>/(accept|reject|offer_requests)",
			Notes:    "Order objects use transaction_id; legacy /api/v2/items/<id>/offers is removed (use /transactions/<id>/offer_requests). Labels resolve via /transactions/<id> -> /shipments/<id>/label_url or PUT /transactions/<id>/shipment/order. Seller fee is 0%.",
		},
		{
			Category: "Inbox & Reviews (Extension)",
			Endpoint: "GET /api/v2/inbox  |  GET /api/v2/user_feedbacks?user_id=<uid>&by=all",
			Notes:    "Conversations live at /inbox (not /conversations); following list is /followed_users (not /following).",
		},
		{
			Category: "Session Hygiene",
			Endpoint: "POST /web/api/auth/refresh",
			Notes:    "Browser refresh_token_web is single-use; never exchange it server-side or it logs out the user's browser session. Response codes: 0=ok, 100=auth, 104=not found, 106=denied.",
		},
	}
}
