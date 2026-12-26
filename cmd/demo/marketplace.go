package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Wazza0/vinted-monitor/internal/vinted"
)

type template struct {
	brand, title, kind string
	low, high          float64
	sizes              []string
}

var (
	clothing = []string{"S", "M", "L", "XL"}
	waists   = []string{"W30 L32", "W32 L32", "W34 L34"}
	shoes    = []string{"UK 7", "UK 8", "UK 9", "UK 10"}
	oneSize  = []string{"One size"}

	templates = []template{
		{"Carhartt", "Carhartt Detroit jacket, washed brown", "jacket", 32, 88, clothing},
		{"Carhartt", "Carhartt chore coat with cord collar", "jacket", 28, 74, clothing},
		{"Carhartt", "Carhartt WIP active jacket", "jacket", 34, 92, clothing},
		{"Nike", "Nike ACG fleece quarter zip", "hoodie", 14, 46, clothing},
		{"Nike", "Vintage Nike centre swoosh hoodie", "hoodie", 12, 42, clothing},
		{"Nike", "Nike Pegasus running trainers", "shoe", 16, 48, shoes},
		{"Nike", "Nike spellout t-shirt, 90s", "tee", 6, 24, clothing},
		{"Arc'teryx", "Arcteryx Beta LT shell", "jacket", 85, 210, clothing},
		{"Arc'teryx", "Arcteryx Atom hoody", "hoodie", 58, 140, clothing},
		{"Arc'teryx", "Arcteryx Gamma softshell jacket", "jacket", 62, 150, clothing},
		{"Levi's", "Levi's 501 straight jeans", "jeans", 12, 44, waists},
		{"Levi's", "Vintage Levi's 505, light wash", "jeans", 14, 48, waists},
		{"Levi's", "Levi's trucker jacket", "jacket", 18, 52, clothing},
		{"Patagonia", "Patagonia Synchilla Snap-T", "hoodie", 26, 78, clothing},
		{"The North Face", "North Face Denali fleece", "hoodie", 22, 66, clothing},
		{"Adidas", "Adidas Samba OG", "shoe", 24, 68, shoes},
		{"Fossil", "Leather satchel bag, tan", "bag", 18, 62, oneSize},
		{"Stüssy", "Stussy 8 ball t-shirt", "tee", 14, 46, clothing},
	}
	conditions = []string{"New without tags", "Very good", "Very good", "Good", "Satisfactory"}
	sellers    = []string{"mira.closet", "northside_vtg", "tom_declutters", "juniperfinds", "second.act", "lena_wardrobe", "oldstock.co", "harbourthrift"}
)

type listing struct {
	item vinted.Item
	text string
}

// marketplace is a tiny stand-in for Vinted's public catalogue API.
type marketplace struct {
	reference *http.ServeMux
	mu        sync.RWMutex
	rng       *rand.Rand
	nextID    int64
	listings  []listing // newest first
}

func newMarketplace() *marketplace {
	m := &marketplace{rng: rand.New(rand.NewPCG(7, 11)), nextID: 7_400_000_000, reference: referenceData()}
	for range 420 {
		m.add()
	}
	return m
}

func (m *marketplace) run(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(max(every, 200*time.Millisecond))
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.add()
		}
	}
}

func (m *marketplace) add() {
	m.mu.Lock()
	defer m.mu.Unlock()
	t := templates[m.rng.IntN(len(templates))]
	// Squaring skews prices towards the low end, like a real resale marketplace.
	skew := m.rng.Float64()
	price := float64(int(t.low+(t.high-t.low)*skew*skew)) + []float64{0, 0, 0.5, 0.99}[m.rng.IntN(4)]
	total := price*1.05 + 0.70
	size := t.sizes[m.rng.IntN(len(t.sizes))]
	m.nextID += int64(1 + m.rng.IntN(40))
	it := vinted.Item{
		ID:             m.nextID,
		Title:          t.title,
		URL:            fmt.Sprintf("/items/%d", m.nextID),
		Price:          vinted.Money{Amount: strconv.FormatFloat(price, 'f', 2, 64), CurrencyCode: "GBP"},
		TotalItemPrice: vinted.Money{Amount: strconv.FormatFloat(total, 'f', 2, 64), CurrencyCode: "GBP"},
		FavouriteCount: m.rng.IntN(12),
		User:           vinted.User{ID: int64(9000 + m.rng.IntN(len(sellers))), Login: sellers[m.rng.IntN(len(sellers))]},
		Photos:         make([]struct{}, 1+m.rng.IntN(8)),
		Photo:          vinted.Photo{URL: fmt.Sprintf("/demo/img/%s-%d.svg", t.kind, m.rng.IntN(len(garmentColors)))},
		ItemBox:        vinted.ItemBox{FirstLine: t.brand, SecondLine: size + " · " + conditions[m.rng.IntN(len(conditions))]},
	}
	entry := listing{item: it, text: strings.ReplaceAll(strings.ToLower(t.title+" "+t.brand), "'", "")}
	m.listings = append([]listing{entry}, m.listings...)
	if len(m.listings) > 800 {
		m.listings = m.listings[:800]
	}
}

func (m *marketplace) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/svc-filters/") || strings.HasPrefix(r.URL.Path, "/svc-navigation/") {
		m.reference.ServeHTTP(w, r)
		return
	}
	if r.URL.Path != "/svc-catalogue/items" {
		http.SetCookie(w, &http.Cookie{Name: "access_token_web", Value: "demo", Path: "/"})
		w.WriteHeader(http.StatusOK)
		return
	}
	time.Sleep(time.Duration(45+rand.IntN(60)) * time.Millisecond) // Realistic latency for the telemetry.

	q := r.URL.Query()
	from, _ := strconv.ParseFloat(q.Get("price_from"), 64)
	to, err := strconv.ParseFloat(q.Get("price_to"), 64)
	if err != nil {
		to = 1e9
	}
	perPage, _ := strconv.Atoi(q.Get("per_page"))
	perPage = min(max(perPage, 1), 96)
	page, _ := strconv.Atoi(q.Get("page"))
	terms := strings.Fields(strings.ToLower(q.Get("search_text")))

	m.mu.RLock()
	var found []vinted.Item
	for _, l := range m.listings {
		amount, _ := l.item.Price.Float()
		if amount < from || amount > to {
			continue
		}
		if !slices.ContainsFunc(terms, func(t string) bool { return !strings.Contains(l.text, t) }) {
			found = append(found, l.item)
		}
	}
	m.mu.RUnlock()

	byPrice := func(a, b vinted.Item) int {
		pa, _ := a.Price.Float()
		pb, _ := b.Price.Float()
		return int((pa - pb) * 100)
	}
	switch q.Get("order") {
	case "price_low_to_high":
		slices.SortStableFunc(found, byPrice)
	case "price_high_to_low":
		slices.SortStableFunc(found, func(a, b vinted.Item) int { return byPrice(b, a) })
	}

	total := len(found)
	start := min(max(page-1, 0)*perPage, total)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(vinted.CatalogResponse{
		Items: found[start:min(start+perPage, total)],
		Pagination: vinted.Pagination{
			CurrentPage: max(page, 1), PerPage: perPage, Time: time.Now().Unix(),
			TotalEntries: total, TotalPages: (total + perPage - 1) / perPage,
		},
	})
}
