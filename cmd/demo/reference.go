package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

type option struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

type category struct {
	ID       int        `json:"id"`
	Title    string     `json:"title"`
	Catalogs []category `json:"catalogs,omitempty"`
}

var (
	demoCategories = []category{
		{ID: 1904, Title: "Women", Catalogs: []category{{ID: 4, Title: "Clothing"}, {ID: 16, Title: "Shoes"}, {ID: 19, Title: "Bags"}}},
		{ID: 5, Title: "Men", Catalogs: []category{{ID: 2050, Title: "Clothing", Catalogs: []category{{ID: 1206, Title: "Outerwear"}}}, {ID: 1231, Title: "Shoes"}}},
	}
	demoFacets = map[string][]option{
		"size":     {{"206", "S"}, {"207", "M"}, {"208", "L"}, {"209", "XL"}},
		"material": {{"44", "Cotton"}, {"43", "Leather"}, {"46", "Wool"}},
	}
)

// referenceData answers the filter and category lookups with a small made-up set.
func referenceData() *http.ServeMux {
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, key string, value any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, key: value})
	}
	mux.HandleFunc("GET /svc-filters/filters/search", func(w http.ResponseWriter, r *http.Request) {
		text := strings.ToLower(r.URL.Query().Get("filter_search_text"))
		var brands []string
		for _, t := range templates {
			if !slices.Contains(brands, t.brand) {
				brands = append(brands, t.brand)
			}
		}
		found := []option{}
		for i, brand := range brands {
			if strings.Contains(strings.ToLower(brand), text) {
				found = append(found, option{strconv.Itoa(i + 1), brand})
			}
		}
		reply(w, "options", found)
	})
	mux.HandleFunc("GET /svc-filters/filters/facets", func(w http.ResponseWriter, r *http.Request) {
		reply(w, "options", demoFacets[r.URL.Query().Get("filter_code")])
	})
	mux.HandleFunc("GET /svc-navigation/navigation_catalogs", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, "catalogs", demoCategories)
	})
	return mux
}
