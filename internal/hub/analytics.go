package hub

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// DailyPoint holds aggregated sales metrics for one UTC calendar day.
type DailyPoint struct {
	Date    string  `json:"date"`
	Revenue float64 `json:"revenue"`
	Profit  float64 `json:"profit"`
	Sales   int     `json:"sales"`
}

// CategorySellThrough summarizes sell-through rate per inventory category.
type CategorySellThrough struct {
	Category        string  `json:"category"`
	Total           int     `json:"total"`
	Sold            int     `json:"sold"`
	Active          int     `json:"active"`
	SellThroughRate float64 `json:"sell_through_rate"`
}

// TopInventoryEntry summarizes a top-performing active inventory listing.
type TopInventoryEntry struct {
	ID         int64   `json:"id"`
	Title      string  `json:"title"`
	Brand      string  `json:"brand,omitempty"`
	Price      float64 `json:"price"`
	Views      int     `json:"views"`
	Favourites int     `json:"favourites"`
	VintedURL  string  `json:"vinted_url,omitempty"`
}

// AgingBucket groups active stock by days since it was listed or first synced.
type AgingBucket struct {
	Label     string  `json:"label"`
	MinDays   int     `json:"min_days"`
	Count     int     `json:"count"`
	ListValue float64 `json:"list_value"`
}

// WatchPerformance shows which watches turn into saved and bought deals.
type WatchPerformance struct {
	Watch     string  `json:"watch"`
	Saved     int     `json:"saved"`
	Bought    int     `json:"bought"`
	EstProfit float64 `json:"est_profit"`
}

// AnalyticsReport aggregates seller revenue, COGS, ROI, sell-through, daily chart
// series, and inventory performance across a configurable rolling day window.
type AnalyticsReport struct {
	PeriodDays int `json:"period_days"`
	// Currency is the one every money figure uses: the most common order currency in
	// the period, else the default. Amounts in other currencies are never summed in.
	Currency            string             `json:"currency"`
	OtherCurrencyOrders int                `json:"other_currency_orders"`
	Aging               []AgingBucket      `json:"aging"`
	Watches             []WatchPerformance `json:"watches"`

	Revenue            float64               `json:"revenue"`
	ShippingCosts      float64               `json:"shipping_costs"`
	NetRevenue         float64               `json:"net_revenue"`
	TotalProfit        float64               `json:"total_profit"`
	TotalBuyCost       float64               `json:"total_buy_cost"`
	ROIPercent         float64               `json:"roi_percent"`
	SalesCount         int                   `json:"sales_count"`
	AvgSalePrice       float64               `json:"avg_sale_price"`
	AvgProfitPerSale   float64               `json:"avg_profit_per_sale"`
	OrdersMissingCost  int                   `json:"orders_missing_cost"`
	ActiveInventory    int                   `json:"active_inventory"`
	DraftInventory     int                   `json:"draft_inventory"`
	InventoryListValue float64               `json:"inventory_list_value"`
	InventoryCostBasis float64               `json:"inventory_cost_basis"`
	SoldItems          int                   `json:"sold_items"`
	SellThroughRate    float64               `json:"sell_through_rate"`
	ItemsNeedingReview int                   `json:"items_needing_review"`
	SavedDealsCount    int                   `json:"saved_deals_count"`
	Daily              []DailyPoint          `json:"daily"`
	Categories         []CategorySellThrough `json:"categories"`
	TopByViews         []TopInventoryEntry   `json:"top_by_views"`
	TopByFavourites    []TopInventoryEntry   `json:"top_by_favourites"`
}

// ComputeAnalytics calculates seller & inventory KPIs over the last `days` days (clamped 1..365).
func (s *Store) ComputeAnalytics(days int) AnalyticsReport {
	if days <= 0 {
		days = 30
	}
	if days > 365 {
		days = 365
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	now := time.Now().UTC()
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	cutoff := todayStart.AddDate(0, 0, -(days - 1))

	rep := AnalyticsReport{
		PeriodDays:      days,
		SavedDealsCount: len(s.state.Deals),
		Currency:        s.reportCurrencyLocked(cutoff),
		Aging: []AgingBucket{
			{Label: "0–14 days", MinDays: 0},
			{Label: "15–30 days", MinDays: 15},
			{Label: "31–60 days", MinDays: 31},
			{Label: "Over 60 days", MinDays: 61},
		},
	}

	dailyMap := make(map[string]*DailyPoint, days)
	for i := 0; i < days; i++ {
		d := cutoff.AddDate(0, 0, i).Format("2006-01-02")
		dailyMap[d] = &DailyPoint{Date: d}
	}

	var ordersWithProfit int
	for _, ord := range s.state.Orders {
		if ord.Status == "cancelled" || ord.CreatedAt.UTC().Before(cutoff) {
			continue
		}
		if normalizeCurrency(ord.Currency) != rep.Currency {
			rep.OtherCurrencyOrders++
			continue
		}
		rep.Revenue += ord.SalePrice
		rep.ShippingCosts += ord.ShippingCost
		rep.NetRevenue += ord.NetRevenue
		rep.SalesCount++
		if ord.BuyPriceAtSale != nil {
			rep.TotalBuyCost += *ord.BuyPriceAtSale
		} else {
			rep.OrdersMissingCost++
		}
		if ord.Profit != nil {
			rep.TotalProfit += *ord.Profit
			ordersWithProfit++
		}

		dayKey := ord.CreatedAt.UTC().Format("2006-01-02")
		if pt, ok := dailyMap[dayKey]; ok {
			pt.Revenue = round2(pt.Revenue + ord.SalePrice)
			pt.Sales++
			if ord.Profit != nil {
				pt.Profit = round2(pt.Profit + *ord.Profit)
			}
		}
	}

	rep.Revenue = round2(rep.Revenue)
	rep.ShippingCosts = round2(rep.ShippingCosts)
	rep.NetRevenue = round2(rep.NetRevenue)
	rep.TotalBuyCost = round2(rep.TotalBuyCost)
	rep.TotalProfit = round2(rep.TotalProfit)
	if rep.SalesCount > 0 {
		rep.AvgSalePrice = round2(rep.Revenue / float64(rep.SalesCount))
	}
	if ordersWithProfit > 0 {
		rep.AvgProfitPerSale = round2(rep.TotalProfit / float64(ordersWithProfit))
	}
	if rep.TotalBuyCost > 0 {
		rep.ROIPercent = round1((rep.TotalProfit / rep.TotalBuyCost) * 100)
	}

	rep.Daily = make([]DailyPoint, 0, days)
	for i := 0; i < days; i++ {
		d := cutoff.AddDate(0, 0, i).Format("2006-01-02")
		rep.Daily = append(rep.Daily, *dailyMap[d])
	}

	type catAgg struct {
		total  int
		sold   int
		active int
	}
	catMap := make(map[string]*catAgg)
	activeEntries := make([]TopInventoryEntry, 0, len(s.state.Inventory))

	for _, it := range s.state.Inventory {
		if it.NeedsReview {
			rep.ItemsNeedingReview++
		}
		switch it.Status {
		case "active":
			rep.ActiveInventory++
			units := float64(max(it.QuantityAvailable, 1))
			listValue := 0.0
			if normalizeCurrency(it.Currency) == rep.Currency {
				listValue = it.Price * units
				if it.BuyPrice != nil {
					rep.InventoryCostBasis += *it.BuyPrice * units
				}
			}
			rep.InventoryListValue += listValue

			since := it.CreatedAt
			if it.ListedAt != nil {
				since = *it.ListedAt
			}
			ageDays := int(now.Sub(since).Hours() / 24)
			for b := len(rep.Aging) - 1; b >= 0; b-- {
				if ageDays >= rep.Aging[b].MinDays || b == 0 {
					rep.Aging[b].Count++
					rep.Aging[b].ListValue = round2(rep.Aging[b].ListValue + listValue)
					break
				}
			}
			activeEntries = append(activeEntries, TopInventoryEntry{
				ID:         it.ID,
				Title:      it.Title,
				Brand:      it.Brand,
				Price:      it.Price,
				Views:      it.Views,
				Favourites: it.Favourites,
				VintedURL:  it.VintedURL,
			})
		case "draft":
			rep.DraftInventory++
		case "sold":
			if it.SoldAt == nil || !it.SoldAt.UTC().Before(cutoff) {
				rep.SoldItems++
			}
		}

		catName := strings.TrimSpace(it.Category)
		if catName == "" {
			catName = "Uncategorized"
		}
		agg, ok := catMap[catName]
		if !ok {
			agg = &catAgg{}
			catMap[catName] = agg
		}
		agg.total++
		if it.Status == "sold" {
			agg.sold++
		} else if it.Status == "active" {
			agg.active++
		}
	}

	rep.InventoryListValue = round2(rep.InventoryListValue)
	rep.InventoryCostBasis = round2(rep.InventoryCostBasis)
	if denom := rep.ActiveInventory + rep.SoldItems; denom > 0 {
		rep.SellThroughRate = round1((float64(rep.SoldItems) / float64(denom)) * 100)
	}

	rep.Categories = make([]CategorySellThrough, 0, len(catMap))
	for name, agg := range catMap {
		rate := 0.0
		if agg.total > 0 {
			rate = round1((float64(agg.sold) / float64(agg.total)) * 100)
		}
		rep.Categories = append(rep.Categories, CategorySellThrough{
			Category:        name,
			Total:           agg.total,
			Sold:            agg.sold,
			Active:          agg.active,
			SellThroughRate: rate,
		})
	}
	slices.SortFunc(rep.Categories, func(a, b CategorySellThrough) int {
		if b.SellThroughRate > a.SellThroughRate {
			return 1
		}
		if a.SellThroughRate > b.SellThroughRate {
			return -1
		}
		return strings.Compare(a.Category, b.Category)
	})

	byViews := slices.Clone(activeEntries)
	slices.SortFunc(byViews, func(a, b TopInventoryEntry) int {
		if b.Views != a.Views {
			return b.Views - a.Views
		}
		return b.Favourites - a.Favourites
	})
	if len(byViews) > 8 {
		byViews = byViews[:8]
	}
	rep.TopByViews = byViews

	byFavs := slices.Clone(activeEntries)
	slices.SortFunc(byFavs, func(a, b TopInventoryEntry) int {
		if b.Favourites != a.Favourites {
			return b.Favourites - a.Favourites
		}
		return b.Views - a.Views
	})
	if len(byFavs) > 8 {
		byFavs = byFavs[:8]
	}
	rep.TopByFavourites = byFavs
	rep.Watches = s.watchPerformanceLocked(rep.Currency)

	return rep
}

func (s *Store) reportCurrencyLocked(cutoff time.Time) string {
	best := normalizeCurrency(s.state.OfferSettings.DefaultCurrency)
	counts := make(map[string]int)
	for _, ord := range s.state.Orders {
		if ord.Status != "cancelled" && !ord.CreatedAt.UTC().Before(cutoff) {
			counts[normalizeCurrency(ord.Currency)]++
		}
	}
	for cur, n := range counts {
		if n > counts[best] || (n == counts[best] && counts[best] > 0 && cur < best) {
			best = cur
		}
	}
	return best
}

func (s *Store) watchPerformanceLocked(currency string) []WatchPerformance {
	byWatch := make(map[string]*WatchPerformance)
	for _, d := range s.state.Deals {
		if d.Watch == "" {
			continue
		}
		wp, ok := byWatch[d.Watch]
		if !ok {
			wp = &WatchPerformance{Watch: d.Watch}
			byWatch[d.Watch] = wp
		}
		wp.Saved++
		if d.Status == "bought" {
			wp.Bought++
			if d.EstProfit != nil && normalizeCurrency(d.Currency) == currency {
				wp.EstProfit = round2(wp.EstProfit + *d.EstProfit)
			}
		}
	}
	out := make([]WatchPerformance, 0, len(byWatch))
	for _, wp := range byWatch {
		out = append(out, *wp)
	}
	slices.SortFunc(out, func(a, b WatchPerformance) int {
		if a.Bought != b.Bought {
			return b.Bought - a.Bought
		}
		if a.Saved != b.Saved {
			return b.Saved - a.Saved
		}
		return strings.Compare(a.Watch, b.Watch)
	})
	return out
}

// OfferCalculationRequest inputs for rule-based offer calculation.
type OfferCalculationRequest struct {
	AskingPrice    float64  `json:"asking_price"`
	EstResalePrice *float64 `json:"est_resale_price,omitempty"`
	ListingAgeDays int      `json:"listing_age_days,omitempty"`
	Views          int      `json:"views,omitempty"`
	Favourites     int      `json:"favourites,omitempty"`
}

// OfferCalculationResult provides an actionable offer ladder and flip margin estimates.
type OfferCalculationResult struct {
	AskingPrice       float64  `json:"asking_price"`
	RecommendedOffer  float64  `json:"recommended_offer"`
	DiscountPercent   float64  `json:"discount_percent"`
	AggressiveOffer   float64  `json:"aggressive_offer"`
	FairOffer         float64  `json:"fair_offer"`
	ConservativeOffer float64  `json:"conservative_offer"`
	CappedByMaxPrice  bool     `json:"capped_by_max_price"`
	EstProfit         *float64 `json:"est_profit,omitempty"`
	EstROIPercent     *float64 `json:"est_roi_percent,omitempty"`
	Reasoning         string   `json:"reasoning"`
}

// CalculateOffer computes a deterministic, rule-based offer ladder using configured settings
// and engagement signals (listing age, views, favourites).
func CalculateOffer(req OfferCalculationRequest, settings OfferSettings) (OfferCalculationResult, error) {
	if req.AskingPrice <= 0 || req.AskingPrice > maxPriceValue {
		return OfferCalculationResult{}, fmt.Errorf("asking_price must be between 0 and %.0f", maxPriceValue)
	}
	if err := validateOptionalPrice("est_resale_price", req.EstResalePrice); err != nil {
		return OfferCalculationResult{}, err
	}

	minDisc := settings.DiscountMin
	maxDisc := settings.DiscountMax
	if maxDisc < minDisc {
		maxDisc = minDisc
	}
	midDisc := (minDisc + maxDisc) / 2

	// Adjust within [minDisc, maxDisc] using engagement/age heuristics:
	// older or low-interest listings justify leaning closer to maxDisc; hot listings lean toward minDisc.
	targetDisc := midDisc
	reason := "Midpoint of configured discount band"
	if req.Favourites >= 15 || req.Views >= 150 {
		targetDisc = minDisc + (maxDisc-minDisc)*0.25
		reason = "High buyer interest; leaned closer to minimum discount"
	} else if req.ListingAgeDays >= max(settings.MinListingAgeDays, 14) && req.Favourites <= 3 {
		targetDisc = minDisc + (maxDisc-minDisc)*0.85
		reason = "Older listing with low interest; leaned closer to maximum discount"
	}

	applyDisc := func(pct float64) float64 {
		p := round2(req.AskingPrice * (1 - pct/100))
		if p < 1 {
			p = 1
		}
		return p
	}

	recommended := applyDisc(targetDisc)
	capped := false
	if settings.MaxPrice != nil && *settings.MaxPrice > 0 && recommended > *settings.MaxPrice {
		recommended = round2(*settings.MaxPrice)
		capped = true
		reason += fmt.Sprintf(" (capped at max_price %.2f)", recommended)
	}

	actualDisc := round1((1 - recommended/req.AskingPrice) * 100)
	res := OfferCalculationResult{
		AskingPrice:       round2(req.AskingPrice),
		RecommendedOffer:  recommended,
		DiscountPercent:   actualDisc,
		AggressiveOffer:   applyDisc(maxDisc),
		FairOffer:         applyDisc(midDisc),
		ConservativeOffer: applyDisc(minDisc),
		CappedByMaxPrice:  capped,
		Reasoning:         reason,
	}

	if req.EstResalePrice != nil && *req.EstResalePrice > 0 && recommended > 0 {
		profit := round2(*req.EstResalePrice - recommended)
		roi := round1((profit / recommended) * 100)
		res.EstProfit = &profit
		res.EstROIPercent = &roi
	}
	return res, nil
}

// OfferEvaluationRequest inputs for evaluating an incoming buyer offer against seller rules.
type OfferEvaluationRequest struct {
	AskingPrice        float64  `json:"asking_price"`
	OfferPrice         float64  `json:"offer_price"`
	ItemMinAcceptPrice *float64 `json:"item_min_accept_price,omitempty"`
}

// OfferEvaluationResult reports whether an incoming offer meets seller auto-accept criteria.
type OfferEvaluationResult struct {
	ShouldAccept       bool    `json:"should_accept"`
	OfferPercent       float64 `json:"offer_percent"`
	ThresholdPercent   float64 `json:"threshold_percent"`
	MinAcceptablePrice float64 `json:"min_acceptable_price"`
	SuggestedCounter   float64 `json:"suggested_counter"`
	Reason             string  `json:"reason"`
}

// EvaluateIncomingOffer checks an incoming buyer offer against item-level or global thresholds.
func EvaluateIncomingOffer(req OfferEvaluationRequest, settings OfferSettings) (OfferEvaluationResult, error) {
	if req.AskingPrice <= 0 || req.AskingPrice > maxPriceValue {
		return OfferEvaluationResult{}, fmt.Errorf("asking_price must be between 0 and %.0f", maxPriceValue)
	}
	if req.OfferPrice <= 0 || req.OfferPrice > maxPriceValue {
		return OfferEvaluationResult{}, fmt.Errorf("offer_price must be between 0 and %.0f", maxPriceValue)
	}
	if err := validateOptionalPrice("item_min_accept_price", req.ItemMinAcceptPrice); err != nil {
		return OfferEvaluationResult{}, err
	}

	thresholdPct := settings.AutoAcceptMinPercent
	if thresholdPct <= 0 {
		thresholdPct = 85
	}
	minPrice := round2(req.AskingPrice * (thresholdPct / 100))
	if req.ItemMinAcceptPrice != nil && *req.ItemMinAcceptPrice > 0 {
		minPrice = round2(*req.ItemMinAcceptPrice)
		thresholdPct = round1((minPrice / req.AskingPrice) * 100)
	}

	offerPct := round1((req.OfferPrice / req.AskingPrice) * 100)
	meetsFloor := req.OfferPrice >= minPrice
	suggestedCounter := round2((req.AskingPrice + maxFloat(req.OfferPrice, minPrice)) / 2)
	if suggestedCounter < minPrice {
		suggestedCounter = minPrice
	}

	res := OfferEvaluationResult{
		OfferPercent:       offerPct,
		ThresholdPercent:   thresholdPct,
		MinAcceptablePrice: minPrice,
		SuggestedCounter:   suggestedCounter,
	}

	if !settings.AutoAcceptEnabled && req.ItemMinAcceptPrice == nil {
		res.ShouldAccept = false
		res.Reason = fmt.Sprintf("Auto-accept rule is disabled (offer is %.1f%% of asking; floor %.2f)", offerPct, minPrice)
		return res, nil
	}

	res.ShouldAccept = meetsFloor
	if meetsFloor {
		res.Reason = fmt.Sprintf("Offer %.2f (%.1f%%) meets minimum floor %.2f (%.1f%%)", req.OfferPrice, offerPct, minPrice, thresholdPct)
	} else {
		res.Reason = fmt.Sprintf("Offer %.2f (%.1f%%) is below floor %.2f (%.1f%%); consider countering at %.2f", req.OfferPrice, offerPct, minPrice, thresholdPct, suggestedCounter)
	}
	return res, nil
}
