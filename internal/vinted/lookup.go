package vinted

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// FilterOption is one value of a Vinted search filter.
type FilterOption struct {
	ID    int    `json:"id"`
	Title string `json:"title"`
	// Group names the parent list, such as the sizing system a size belongs to.
	Group string `json:"group,omitempty"`
	// Count is the number of live listings, when Vinted reports it.
	Count int `json:"count,omitempty"`
}

// rawFilterOption is one node of the filter endpoints. Groups nest their values and use
// text IDs, while selectable values always have numeric ones.
type rawFilterOption struct {
	ID         string            `json:"id"`
	Title      string            `json:"title"`
	ItemsCount int               `json:"items_count"`
	Options    []rawFilterOption `json:"options"`
}

type filterReply struct {
	Envelope
	Options []rawFilterOption `json:"options"`
}

func flattenOptions(raw []rawFilterOption, group string, out []FilterOption) []FilterOption {
	for _, opt := range raw {
		if len(opt.Options) > 0 {
			out = flattenOptions(opt.Options, opt.Title, out)
			continue
		}
		if id, err := strconv.Atoi(opt.ID); err == nil && id > 0 {
			out = append(out, FilterOption{ID: id, Title: opt.Title, Group: group, Count: opt.ItemsCount})
		}
	}
	return out
}

// SearchBrands finds brands by name through Vinted's own filter search.
func (c *Client) SearchBrands(ctx context.Context, text string) ([]FilterOption, PollMetrics, error) {
	query := url.Values{"filter_search_code": {"brand"}, "filter_search_text": {text}}
	resp, metrics, err := fetchJSON[filterReply](ctx, c, apiRequest{
		path: "/svc-filters/filters/search", query: query.Encode(),
	})
	if err != nil {
		return nil, metrics, err
	}
	return flattenOptions(resp.Options, "", nil), metrics, nil
}

// FilterFacets lists the values of one filter with live listing counts. A catalogID of
// zero covers every category; sizes are only returned within one.
func (c *Client) FilterFacets(ctx context.Context, code string, catalogID int) ([]FilterOption, PollMetrics, error) {
	query := url.Values{"filter_code": {code}}
	if catalogID > 0 {
		query.Set("attribute_ids[catalog]", strconv.Itoa(catalogID))
	}
	resp, metrics, err := fetchJSON[filterReply](ctx, c, apiRequest{
		path: "/svc-filters/filters/facets", query: query.Encode(),
	})
	if err != nil {
		return nil, metrics, err
	}
	return flattenOptions(resp.Options, "", nil), metrics, nil
}

// Catalog is one category in a market's tree, flattened with its full path.
type Catalog struct {
	ID       int    `json:"id"`
	Title    string `json:"title"`
	Path     string `json:"path"`
	ParentID int    `json:"parent_id,omitempty"`
	Depth    int    `json:"depth"`
	// Leaf is true when the category has no subcategories.
	Leaf bool `json:"leaf"`
}

type rawCatalog struct {
	ID       int          `json:"id"`
	Title    string       `json:"title"`
	Catalogs []rawCatalog `json:"catalogs"`
}

type catalogReply struct {
	Envelope
	Catalogs []rawCatalog `json:"catalogs"`
}

func flattenCatalogs(raw []rawCatalog, parent Catalog, out []Catalog) []Catalog {
	for _, node := range raw {
		cat := Catalog{ID: node.ID, Title: node.Title, Path: node.Title, Leaf: len(node.Catalogs) == 0}
		if parent.ID > 0 {
			cat.ParentID, cat.Depth, cat.Path = parent.ID, parent.Depth+1, parent.Path+" > "+node.Title
		}
		out = append(out, cat)
		out = flattenCatalogs(node.Catalogs, cat, out)
	}
	return out
}

// Catalogs returns the market's category tree in display order.
func (c *Client) Catalogs(ctx context.Context) ([]Catalog, PollMetrics, error) {
	resp, metrics, err := fetchJSON[catalogReply](ctx, c, apiRequest{path: "/svc-navigation/navigation_catalogs"})
	if err != nil {
		return nil, metrics, err
	}
	return flattenCatalogs(resp.Catalogs, Catalog{}, nil), metrics, nil
}

// wardrobeItem is a listing on a seller's profile. The website names some fields
// differently from the catalogue API and adds the sale state.
type wardrobeItem struct {
	Item
	Photos         []Photo `json:"photos"`
	IsBusinessUser bool    `json:"is_business_user"`
	IsDraft        bool    `json:"is_draft"`
	IsClosed       bool    `json:"is_closed"`
	IsReserved     bool    `json:"is_reserved"`
	IsHidden       bool    `json:"is_hidden"`
	IsProcessing   bool    `json:"is_processing"`
}

type wardrobeReply struct {
	Envelope
	Items      []wardrobeItem `json:"items"`
	Pagination Pagination     `json:"pagination"`
}

// SellerItems returns a seller's newest listings that can still be bought.
func (c *Client) SellerItems(ctx context.Context, sellerID int64, perPage int) (*CatalogResponse, PollMetrics, error) {
	if sellerID <= 0 {
		return nil, PollMetrics{}, fmt.Errorf("invalid seller ID %d", sellerID)
	}
	query := url.Values{
		"page":     {"1"},
		"per_page": {strconv.Itoa(min(max(perPage, 1), 96))},
		"order":    {"newest_first"},
	}
	resp, metrics, err := fetchJSON[wardrobeReply](ctx, c, apiRequest{
		path: SellerItemsPath(sellerID), query: query.Encode(), web: true,
	})
	if err != nil {
		return nil, metrics, err
	}
	out := &CatalogResponse{Pagination: resp.Pagination, Items: make([]Item, 0, len(resp.Items))}
	for _, raw := range resp.Items {
		if raw.IsDraft || raw.IsClosed || raw.IsReserved || raw.IsHidden || raw.IsProcessing {
			continue
		}
		it := raw.Item
		it.Photos = make([]struct{}, len(raw.Photos))
		if it.Photo.URL == "" && len(raw.Photos) > 0 {
			it.Photo = raw.Photos[0]
		}
		it.User.Business = it.User.Business || raw.IsBusinessUser
		out.Items = append(out.Items, it)
	}
	return out, metrics, nil
}

// SellerItemsPath is the website route that lists one seller's items.
func SellerItemsPath(sellerID int64) string {
	return "/api/v2/wardrobe/" + strconv.FormatInt(sellerID, 10) + "/items"
}

// LocalFilterOptions answers a condition or colour lookup from the built-in tables.
// ok is false for filters that only Vinted can list.
func LocalFilterOptions(code, text string) (options []FilterOption, ok bool) {
	var table []AttributeOption
	switch code {
	case "status":
		table = ConditionOptions
	case "color":
		table = ColorOptions
	default:
		return nil, false
	}
	// "with tags" should not also offer "without tags", so whole phrases win over words.
	phrase := strings.ToLower(strings.Join(strings.Fields(text), " "))
	for _, matches := range []func(AttributeOption) bool{
		func(o AttributeOption) bool {
			return o.Key == phrase || strings.Contains(strings.ToLower(o.Label), phrase)
		},
		func(o AttributeOption) bool { return MatchesText(o.Label, phrase) },
	} {
		for _, opt := range table {
			if matches(opt) {
				options = append(options, FilterOption{ID: opt.ID, Title: opt.Label})
			}
		}
		if len(options) > 0 {
			break
		}
	}
	return options, true
}

// MatchesText reports whether every word of text appears in title, ignoring case.
func MatchesText(title, text string) bool {
	title = strings.ToLower(title)
	for _, word := range strings.Fields(strings.ToLower(text)) {
		if !strings.Contains(title, word) {
			return false
		}
	}
	return true
}
