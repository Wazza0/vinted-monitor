package main

import (
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/Wazza0/vinted-monitor/internal/hub"
)

// seedStore fills the hub with a believable small reselling business.
func seedStore(store *hub.Store) error {
	rng := rand.New(rand.NewPCG(3, 5))
	price := func(v float64) *float64 { return &v }
	photo := func(kind string, color int) string { return fmt.Sprintf("/demo/img/%s-%d.svg", kind, color) }

	deals := []hub.SavedDeal{
		{ItemID: 7100000101, Title: "Arcteryx Beta LT shell", Brand: "Arc'teryx", Details: "L · Very good", Seller: "northside_vtg", ListedPrice: 95, TotalPrice: 100.45, EstResalePrice: price(165), Status: "offered", Watch: "Arc'teryx shells", ImageURL: photo("jacket", 1)},
		{ItemID: 7100000102, Title: "Carhartt chore coat with cord collar", Brand: "Carhartt", Details: "M · Good", Seller: "tom_declutters", ListedPrice: 30, TotalPrice: 32.2, EstResalePrice: price(72), Status: "watching", Watch: "Carhartt jackets", ImageURL: photo("jacket", 0)},
		{ItemID: 7100000103, Title: "Patagonia Synchilla Snap-T", Brand: "Patagonia", Details: "XL · Very good", Seller: "juniperfinds", ListedPrice: 38, TotalPrice: 40.6, EstResalePrice: price(58), Status: "watching", ImageURL: photo("hoodie", 2)},
		{ItemID: 7100000104, Title: "Vintage Nike centre swoosh hoodie", Brand: "Nike", Details: "L · Good", Seller: "oldstock.co", ListedPrice: 16, TotalPrice: 17.5, EstResalePrice: price(34), Status: "bought", Watch: "Nike under £30", ImageURL: photo("hoodie", 5)},
		{ItemID: 7100000105, Title: "Carhartt Detroit jacket, washed brown", Brand: "Carhartt", Details: "L · Very good", Seller: "second.act", ListedPrice: 42, TotalPrice: 44.8, EstResalePrice: price(78), Status: "bought", Watch: "Carhartt jackets", ImageURL: photo("jacket", 0)},
		{ItemID: 7100000106, Title: "Adidas Samba OG", Brand: "Adidas", Details: "UK 9 · Satisfactory", Seller: "harbourthrift", ListedPrice: 45, TotalPrice: 47.95, EstResalePrice: price(46), Status: "passed", ImageURL: photo("shoe", 5)},
	}
	for _, d := range deals {
		d.Market, d.Currency = "uk", "GBP"
		if _, err := store.SaveDeal(d); err != nil {
			return err
		}
	}

	stock := []struct {
		title, brand, category, size, kind string
		color                              int
		buy, list                          float64
		views, favs, days                  int
		status                             string
	}{
		{"North Face Denali fleece", "The North Face", "Men > Outerwear & Jackets", "S", "hoodie", 5, 25, 54, 39, 2, 74, "active"},
		{"Leather satchel bag, tan", "Fossil", "Women > Bags", "One size", "bag", 0, 22, 48, 140, 16, 41, "active"},
		{"Nike ACG fleece quarter zip", "Nike", "Men > Hoodies & Sweatshirts", "XL", "hoodie", 4, 18, 42, 61, 5, 26, "active"},
		{"Levi's 501 straight jeans", "Levi's", "Men > All", "W32 L32", "jeans", 7, 14.5, 38, 88, 7, 19, "active"},
		{"Patagonia Retro-X fleece", "Patagonia", "Men > Outerwear & Jackets", "M", "hoodie", 6, 36, 85, 164, 19, 9, "active"},
		{"Carhartt Detroit jacket, washed brown", "Carhartt", "Men > Outerwear & Jackets", "L", "jacket", 0, 44.8, 78, 212, 24, 5, "active"},
		{"Stussy 8 ball t-shirt", "Stüssy", "Men > Tops & T-shirts", "L", "tee", 5, 15, 36, 0, 0, 0, "draft"},
		{"Adidas Samba OG", "Adidas", "Men > Shoes & Trainers", "UK 8", "shoe", 1, 28, 58, 0, 0, 0, "draft"},
	}
	now := time.Now().UTC()
	for i, it := range stock {
		listed := now.AddDate(0, 0, -it.days)
		if _, err := store.CreateInventory(hub.InventoryItem{
			Title: it.title, Brand: it.brand, Category: it.category, Size: it.size, Price: it.list, BuyPrice: price(it.buy),
			Views: it.views, Favourites: it.favs, Status: it.status, SKU: fmt.Sprintf("A-%02d", i+1), Market: "uk", Photos: []string{photo(it.kind, it.color)}, ListedAt: &listed,
		}); err != nil {
			return err
		}
	}
	// Synced listings arrive without a buy cost, which the inventory view asks for.
	if _, err := store.SyncWardrobe([]hub.WardrobeSyncItem{
		{VintedItemID: "7100000201", Title: "Barbour Bedale wax jacket", Brand: "Barbour", Category: "Men > Outerwear & Jackets", Size: "42", Price: 92, Views: 301, Favourites: 41, VintedURL: "https://www.vinted.co.uk/items/7100000201", Market: "uk", Photos: []string{photo("jacket", 2)}},
		{VintedItemID: "7100000202", Title: "Ganni wrap dress", Brand: "Ganni", Category: "Women > Dresses", Size: "M", Price: 44, Views: 73, Favourites: 9, VintedURL: "https://www.vinted.co.uk/items/7100000202", Market: "uk", Photos: []string{photo("tee", 4)}},
	}); err != nil {
		return err
	}

	buyers := []string{"ellie_m", "craig.wears", "studio_nine", "paulah", "ravi.k", "nora_b"}
	sold := []struct {
		title, category, kind string
		low                   float64
	}{
		{"Carhartt WIP active jacket", "Men > Outerwear & Jackets", "jacket", 24},
		{"Nike spellout t-shirt, 90s", "Men > Tops & T-shirts", "tee", 7},
		{"Levi's trucker jacket", "Men > Outerwear & Jackets", "jacket", 16},
		{"Patagonia Synchilla Snap-T", "Men > Hoodies & Sweatshirts", "hoodie", 22},
		{"Arcteryx Atom hoody", "Men > Hoodies & Sweatshirts", "hoodie", 48},
		{"Vintage Levi's 505, light wash", "Men > All", "jeans", 11},
	}
	for day := 118; day >= 0; day-- {
		if rng.Float64() > 0.42-float64(day)*0.0016 {
			continue
		}
		it := sold[rng.IntN(len(sold))]
		image := photo(it.kind, rng.IntN(len(garmentColors)))
		cost := it.low * (1 + rng.Float64()*0.5)
		sale := cost*(1.35+rng.Float64()*0.9) + 4
		if rng.IntN(11) == 0 {
			sale = cost * 0.85
		}
		status := "completed"
		if day <= 1 {
			status = "pending_shipment"
		} else if day <= 5 {
			status = "shipped"
		}
		listed := now.AddDate(0, 0, -day-2-rng.IntN(20))
		inv, err := store.CreateInventory(hub.InventoryItem{
			Title: it.title, Category: it.category, Price: sale, BuyPrice: price(cost), Status: "active", Market: "uk", Photos: []string{image}, ListedAt: &listed,
		})
		if err != nil {
			return err
		}
		if _, err := store.CreateOrder(hub.OrderRecord{
			InventoryItemID: inv.ID, ItemTitle: it.title, ItemPhoto: image, BuyerUsername: buyers[rng.IntN(len(buyers))], Market: "uk", Currency: "GBP",
			SalePrice: sale, Status: status, CreatedAt: now.AddDate(0, 0, -day).Add(-time.Hour),
		}); err != nil {
			return err
		}
	}
	// Guarantee something to ship, whatever the random history produced.
	_, err := store.CreateOrder(hub.OrderRecord{ItemTitle: "Barbour Beaufort jacket", ItemPhoto: photo("jacket", 2), BuyerUsername: "ellie_m", Market: "uk",
		Currency: "GBP", SalePrice: 74, BuyPriceAtSale: price(41), Status: "pending_shipment", CreatedAt: now.Add(-3 * time.Hour)})
	return err
}
