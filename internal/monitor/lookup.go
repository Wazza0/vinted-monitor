package monitor

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Wazza0/vinted-monitor/internal/vinted"
)

const (
	catalogTTL       = 24 * time.Hour
	filterTTL        = 6 * time.Hour
	maxLookupEntries = 400
	maxLookupResults = 100
)

// ErrInvalidLookup marks a lookup that was refused before any request was sent.
var ErrInvalidLookup = errors.New("invalid lookup")

// LookupTypes lists the filter types that LookupFilters accepts.
var LookupTypes = []string{"brand", "category", "size", "color", "condition", "material"}

// FilterLookup selects the values of one Vinted search filter.
type FilterLookup struct {
	Market string
	// Type is one of LookupTypes.
	Type string
	// Text narrows the results by name. Brand lookups need it.
	Text string
	// CatalogID limits the results to one category. Size lookups need it.
	CatalogID int
}

// FilterLookupResult lists matching values and the attribute_ids key they belong to.
type FilterLookupResult struct {
	Attribute string                `json:"attribute"`
	Options   []vinted.FilterOption `json:"options"`
}

// lookupCache keeps slow-changing reference data so that editing watches does not add traffic.
type lookupCache struct {
	mu      sync.Mutex
	entries map[string]lookupEntry
}

type lookupEntry struct {
	value   any
	expires time.Time
}

func (c *lookupCache) get(key string) (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok || time.Now().After(e.expires) {
		return nil, false
	}
	return e.value, true
}

func (c *lookupCache) put(key string, value any, ttl time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil || len(c.entries) >= maxLookupEntries {
		c.entries = make(map[string]lookupEntry)
	}
	c.entries[key] = lookupEntry{value: value, expires: time.Now().Add(ttl)}
}

// cachedLookup returns a cached value or fetches it through the market's client pool, so
// lookups respect the same proxies and cooldowns as polling.
func cachedLookup[T any](
	ctx context.Context,
	r *Runner,
	market vinted.Market,
	key string,
	ttl time.Duration,
	fetch func(context.Context, *vinted.Client) (T, vinted.PollMetrics, error),
) (value T, err error) {
	key = market.Code + "|" + key
	if hit, ok := r.lookups.get(key); ok {
		return hit.(T), nil
	}
	pool, err := r.poolFor(market)
	if err != nil {
		return value, err
	}
	_, cooldown, _, _ := r.snapshotSettings()
	_, _, err = pool.Do(ctx, cooldown, func(ctx context.Context, c *vinted.Client) (m vinted.PollMetrics, err error) {
		value, m, err = fetch(ctx, c)
		return m, err
	})
	if err == nil {
		r.lookups.put(key, value, ttl)
	}
	return value, err
}

// Catalogs returns a market's category tree, cached for a day.
func (r *Runner) Catalogs(ctx context.Context, marketCode string) ([]vinted.Catalog, error) {
	market, err := vinted.LookupMarket(marketCode)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidLookup, err)
	}
	return cachedLookup(ctx, r, market, "catalogs", catalogTTL,
		func(ctx context.Context, c *vinted.Client) ([]vinted.Catalog, vinted.PollMetrics, error) {
			return c.Catalogs(ctx)
		})
}

// SearchCatalogs filters a category tree by name. Whole-title matches come first, then
// broader categories before narrower ones.
func SearchCatalogs(all []vinted.Catalog, text string, limit int) []vinted.Catalog {
	text = strings.ToLower(strings.TrimSpace(text))
	matched := make([]vinted.Catalog, 0, min(limit, len(all)))
	for _, cat := range all {
		if vinted.MatchesText(cat.Path, text) {
			matched = append(matched, cat)
		}
	}
	if text != "" {
		words := strings.Fields(text)
		last := words[len(words)-1]
		rank := func(cat vinted.Catalog) int {
			title := strings.ToLower(cat.Title)
			switch {
			case title == text || title == last:
				return 0
			case strings.Contains(title, last):
				return 1
			default:
				return 2
			}
		}
		slices.SortStableFunc(matched, func(a, b vinted.Catalog) int {
			return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(a.Depth, b.Depth))
		})
	}
	return matched[:min(limit, len(matched))]
}

// LookupFilters resolves names to the IDs Vinted's search uses.
func (r *Runner) LookupFilters(ctx context.Context, q FilterLookup) (*FilterLookupResult, error) {
	market, err := vinted.LookupMarket(q.Market)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidLookup, err)
	}
	text := strings.Join(strings.Fields(strings.ToLower(q.Text)), " ")
	kind := strings.ToLower(strings.TrimSpace(q.Type))
	switch kind {
	case "", "brand":
		if text == "" {
			return nil, fmt.Errorf("%w: brand lookups need a name to search for", ErrInvalidLookup)
		}
		options, err := cachedLookup(ctx, r, market, "brand|"+text, filterTTL,
			func(ctx context.Context, c *vinted.Client) ([]vinted.FilterOption, vinted.PollMetrics, error) {
				return c.SearchBrands(ctx, text)
			})
		if err != nil {
			return nil, err
		}
		return lookupResult("brand", options), nil

	case "category", "catalog":
		all, err := r.Catalogs(ctx, market.Code)
		if err != nil {
			return nil, err
		}
		found := SearchCatalogs(all, text, maxLookupResults)
		options := make([]vinted.FilterOption, len(found))
		for i, cat := range found {
			options[i] = vinted.FilterOption{ID: cat.ID, Title: cat.Path}
		}
		return lookupResult("catalog", options), nil

	case "condition", "status":
		options, _ := vinted.LocalFilterOptions("status", text)
		return lookupResult("status", options), nil

	case "color", "colour":
		options, _ := vinted.LocalFilterOptions("color", text)
		return lookupResult("color", options), nil

	case "size", "material":
		if kind == "size" && q.CatalogID <= 0 {
			return nil, fmt.Errorf("%w: size lookups need a catalog_id, because each category has its own sizes", ErrInvalidLookup)
		}
		all, err := cachedLookup(ctx, r, market, kind+"|"+strconv.Itoa(q.CatalogID), filterTTL,
			func(ctx context.Context, c *vinted.Client) ([]vinted.FilterOption, vinted.PollMetrics, error) {
				return c.FilterFacets(ctx, kind, q.CatalogID)
			})
		if err != nil {
			return nil, err
		}
		var options []vinted.FilterOption
		for _, opt := range all {
			if vinted.MatchesText(opt.Title+" "+opt.Group, text) {
				options = append(options, opt)
			}
		}
		return lookupResult(kind, options), nil
	}
	return nil, fmt.Errorf("%w: unknown filter type %q (use %s)", ErrInvalidLookup, q.Type, strings.Join(LookupTypes, ", "))
}

func lookupResult(attribute string, options []vinted.FilterOption) *FilterLookupResult {
	if options == nil {
		options = []vinted.FilterOption{}
	}
	return &FilterLookupResult{Attribute: attribute, Options: options[:min(len(options), maxLookupResults)]}
}
