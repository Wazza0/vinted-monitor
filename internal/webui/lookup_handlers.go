package webui

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/Wazza0/vinted-monitor/internal/monitor"
	"github.com/Wazza0/vinted-monitor/internal/vinted"
)

const (
	sourceLive    = "live"
	sourceBuiltIn = "built_in"

	defaultCatalogLimit = 100
	maxCatalogLimit     = 5000
)

func queryMarket(r *http.Request) string {
	if market := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("market"))); market != "" {
		return market
	}
	return "uk"
}

// handleFilterSearch resolves a brand, category, size, colour, condition or material name to
// the IDs that a watch's attribute_ids and /api/search take.
func (s *Server) handleFilterSearch(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	lookup := monitor.FilterLookup{
		Market: queryMarket(r),
		Type:   strings.ToLower(strings.TrimSpace(q.Get("type"))),
		Text:   strings.TrimSpace(q.Get("q")),
	}
	if lookup.Type == "" {
		lookup.Type = "brand"
	}
	if raw := strings.TrimSpace(q.Get("catalog_id")); raw != "" {
		id, err := strconv.Atoi(raw)
		if err != nil || id <= 0 {
			writeJSONError(w, http.StatusBadRequest, "catalog_id must be a positive integer")
			return
		}
		lookup.CatalogID = id
	}
	filters, ok := s.runner.(FilterSearcher)
	if !ok {
		writeJSONError(w, http.StatusServiceUnavailable, "filter lookup is unavailable")
		return
	}

	source := sourceLive
	if lookup.Type == "color" || lookup.Type == "colour" || lookup.Type == "condition" || lookup.Type == "status" {
		source = sourceBuiltIn
	}
	res, err := filters.LookupFilters(r.Context(), lookup)
	if err != nil {
		isCategory := lookup.Type == "category" || lookup.Type == "catalog"
		options := s.savedCategories(lookup.Text)
		if !isCategory || errors.Is(err, monitor.ErrInvalidLookup) || len(options) == 0 {
			writeSearchError(w, err)
			return
		}
		// The hub's own category list still answers while Vinted is unreachable.
		source, res = sourceBuiltIn, &monitor.FilterLookupResult{Attribute: "catalog", Options: options}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"market":    lookup.Market,
		"type":      lookup.Type,
		"attribute": res.Attribute,
		"source":    source,
		"options":   res.Options,
	})
}

func (s *Server) savedCategories(text string) []vinted.FilterOption {
	var out []vinted.FilterOption
	for _, cat := range s.hub.ListCategories() {
		if vinted.MatchesText(cat.Normalized, text) {
			out = append(out, vinted.FilterOption{ID: cat.CatalogID, Title: cat.Normalized})
		}
	}
	return out
}

// handleCatalogs searches a market's category tree.
func (s *Server) handleCatalogs(w http.ResponseWriter, r *http.Request) {
	filters, ok := s.runner.(FilterSearcher)
	if !ok {
		writeJSONError(w, http.StatusServiceUnavailable, "category lookup is unavailable")
		return
	}
	market := queryMarket(r)
	all, err := filters.Catalogs(r.Context(), market)
	if err != nil {
		writeSearchError(w, err)
		return
	}
	limit := min(parsePositiveInt(r.URL.Query().Get("limit"), defaultCatalogLimit), maxCatalogLimit)
	writeJSON(w, http.StatusOK, map[string]any{
		"market":   market,
		"total":    len(all),
		"catalogs": monitor.SearchCatalogs(all, r.URL.Query().Get("q"), limit),
	})
}
