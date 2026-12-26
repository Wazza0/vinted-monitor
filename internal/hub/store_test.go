package hub

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestStorePersistenceDealsInventoryOrdersAndProfitBackfill(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub-data.json")
	st, err := NewStore(path)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	// 1. Save deal & verify estimated profit/ROI calculation.
	target := 20.0
	resale := 45.0
	deal, err := st.SaveDeal(SavedDeal{
		ItemID:         9001,
		Market:         "uk",
		Title:          "Arc'teryx Fleece",
		Brand:          "Arc'teryx",
		ListedPrice:    25,
		Currency:       "GBP",
		TargetBuyPrice: &target,
		EstResalePrice: &resale,
		URL:            "https://www.vinted.co.uk/items/9001",
	})
	if err != nil {
		t.Fatalf("SaveDeal: %v", err)
	}
	if deal.EstProfit == nil || *deal.EstProfit != 25 || deal.EstROIPercent == nil || *deal.EstROIPercent != 125 {
		t.Fatalf("unexpected deal profit/ROI: %+v", deal)
	}

	// Saving the same ItemID+Market updates in place rather than duplicating.
	dup, err := st.SaveDeal(SavedDeal{
		ItemID:      9001,
		Market:      "uk",
		Title:       "Arc'teryx Fleece Updated",
		ListedPrice: 22,
		Currency:    "GBP",
	})
	if err != nil {
		t.Fatalf("SaveDeal dedup: %v", err)
	}
	if dup.ID != deal.ID || len(st.ListDeals("", "")) != 1 {
		t.Fatalf("expected in-place deal update, got id=%d len=%d", dup.ID, len(st.ListDeals("", "")))
	}

	// 2. Promote deal to inventory.
	inv, updatedDeal, err := st.PromoteDealToInventory(deal.ID, nil)
	if err != nil {
		t.Fatalf("PromoteDealToInventory: %v", err)
	}
	if updatedDeal.Status != "bought" || updatedDeal.InventoryID != inv.ID {
		t.Fatalf("expected deal marked bought & linked, got %+v", updatedDeal)
	}
	if inv.BuyPrice == nil || *inv.BuyPrice != 20 || inv.Price != 45 {
		t.Fatalf("unexpected promoted inventory: %+v", inv)
	}

	// 3. Sync wardrobe from extension (new item needs review; existing item preserves buy_price).
	syncRes, err := st.SyncWardrobe([]WardrobeSyncItem{
		{
			VintedItemID: "555",
			Title:        "Nike ACG Jacket",
			Price:        60,
			Currency:     "GBP",
			Brand:        "Nike",
			Category:     "Men > Outerwear & Jackets",
			Views:        120,
			Favourites:   18,
		},
	})
	if err != nil || syncRes.Created != 1 {
		t.Fatalf("SyncWardrobe: %+v err=%v", syncRes, err)
	}
	items := st.ListInventory("needs_review", "")
	if len(items) != 1 || items[0].VintedItemID != "555" {
		t.Fatalf("expected synced item flagged needs_review, got %+v", items)
	}
	syncedID := items[0].ID

	// 4. Sync sold order matching VintedItemID=555 (buy_price not set yet -> profit nil).
	now := time.Now().UTC()
	ordSync, err := st.SyncOrders([]OrderSyncItem{
		{
			PlatformOrderID: "txn-777",
			VintedItemID:    "555",
			ItemTitle:       "Nike ACG Jacket",
			BuyerUsername:   "buyer_uk",
			SalePrice:       58,
			ShippingCost:    3,
			Currency:        "GBP",
			Status:          "completed",
			CreatedAt:       &now,
		},
	})
	if err != nil || ordSync.Created != 1 {
		t.Fatalf("SyncOrders: %+v err=%v", ordSync, err)
	}
	orders := st.ListOrders("")
	if len(orders) != 1 || orders[0].NetRevenue != 55 || orders[0].Profit != nil {
		t.Fatalf("expected net=55 and nil profit before COGS, got %+v", orders)
	}

	// 5. Updating buy_price on inventory item backfills linked order profit & clears needs_review.
	newBP := 25.0
	updatedInv, err := st.UpdateInventory(syncedID, InventoryPatch{BuyPrice: &newBP})
	if err != nil {
		t.Fatalf("UpdateInventory: %v", err)
	}
	if updatedInv.NeedsReview {
		t.Fatalf("expected needs_review cleared once buy_price set")
	}
	ordersAfter := st.ListOrders("")
	if ordersAfter[0].Profit == nil || *ordersAfter[0].Profit != 30 {
		t.Fatalf("expected backfilled profit=30 (58-3-25), got %+v", ordersAfter[0])
	}

	// 6. Analytics overview verifies profit, ROI, sell-through, and daily series.
	rep := st.ComputeAnalytics(7)
	if rep.Revenue != 58 || rep.NetRevenue != 55 || rep.TotalBuyCost != 25 || rep.TotalProfit != 30 || rep.ROIPercent != 120 {
		t.Fatalf("unexpected analytics metrics: %+v", rep)
	}
	if len(rep.Daily) != 7 || rep.Daily[6].Sales != 1 || rep.Daily[6].Profit != 30 {
		t.Fatalf("unexpected daily chart data: %+v", rep.Daily)
	}

	// 7. Reload from disk to confirm atomic persistence.
	reloaded, err := NewStore(path)
	if err != nil {
		t.Fatalf("reload store: %v", err)
	}
	if len(reloaded.ListDeals("", "")) != 1 || len(reloaded.ListInventory("", "")) != 2 || len(reloaded.ListOrders("")) != 1 {
		t.Fatalf("reloaded counts mismatch: deals=%d inv=%d orders=%d",
			len(reloaded.ListDeals("", "")), len(reloaded.ListInventory("", "")), len(reloaded.ListOrders("")))
	}
}

func TestOfferCalculatorAndAutoAcceptEvaluator(t *testing.T) {
	maxP := 35.0
	settings := OfferSettings{
		DiscountMin:          15,
		DiscountMax:          25,
		MaxPrice:             &maxP,
		MinListingAgeDays:    7,
		AutoAcceptEnabled:    true,
		AutoAcceptMinPercent: 85,
		DefaultCurrency:      "GBP",
	}

	resale := 60.0
	calc, err := CalculateOffer(OfferCalculationRequest{
		AskingPrice:    50,
		EstResalePrice: &resale,
		ListingAgeDays: 20,
		Favourites:     2,
	}, settings)
	if err != nil {
		t.Fatalf("CalculateOffer: %v", err)
	}
	if !calc.CappedByMaxPrice || calc.RecommendedOffer != 35 {
		t.Fatalf("expected offer capped at 35, got %+v", calc)
	}
	if calc.EstProfit == nil || *calc.EstProfit != 25 {
		t.Fatalf("expected est profit 25, got %+v", calc)
	}

	evalOK, err := EvaluateIncomingOffer(OfferEvaluationRequest{
		AskingPrice: 40,
		OfferPrice:  35,
	}, settings)
	if err != nil || !evalOK.ShouldAccept {
		t.Fatalf("expected 35/40 (87.5%%) accepted at 85%% threshold, got %+v err=%v", evalOK, err)
	}

	evalLow, err := EvaluateIncomingOffer(OfferEvaluationRequest{
		AskingPrice: 40,
		OfferPrice:  28,
	}, settings)
	if err != nil || evalLow.ShouldAccept || evalLow.SuggestedCounter < 34 {
		t.Fatalf("expected 28/40 rejected with counter >= 34, got %+v err=%v", evalLow, err)
	}
}

func TestActionQueueAllowlistAndExtensionSession(t *testing.T) {
	st, err := NewStore("")
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	// Disallowed actions (bump, mass follow) must be rejected.
	for _, forbidden := range []string{"bump", "auto_bump", "follow_user", "unfollow_user"} {
		if _, err := st.EnqueueAction(forbidden, map[string]any{"item_id": "1"}); err == nil {
			t.Fatalf("expected disallowed action %q to fail", forbidden)
		}
	}

	item, err := st.EnqueueAction("update_price", map[string]any{"item_id": "123", "price": 19.5})
	if err != nil {
		t.Fatalf("EnqueueAction: %v", err)
	}
	_, stats := st.ListQueue("")
	if stats.Pending != 1 || stats.Total != 1 {
		t.Fatalf("unexpected queue stats: %+v", stats)
	}

	failed, err := st.UpdateQueueStatus(item.ID, "failed", "tab not open")
	if err != nil || failed.RetryCount != 1 || failed.Status != "failed" {
		t.Fatalf("UpdateQueueStatus failed: %+v err=%v", failed, err)
	}
	done, err := st.UpdateQueueStatus(item.ID, "completed", "")
	if err != nil || done.Status != "completed" || done.CompletedAt == nil {
		t.Fatalf("UpdateQueueStatus completed: %+v err=%v", done, err)
	}
	if _, err := st.UpdateQueueStatus(9999, "completed", ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}

	sess, err := st.ConnectExtension(ExtensionSession{
		Username:         "demo_seller",
		UserID:           "100200300",
		Market:           "uk",
		BaseURL:          "https://www.vinted.co.uk",
		ExtensionVersion: "1.0.0",
		HasVintedTab:     true,
	})
	if err != nil || !sess.Connected || sess.Username != "demo_seller" {
		t.Fatalf("ConnectExtension: %+v err=%v", sess, err)
	}
	disc, err := st.DisconnectExtension()
	if err != nil || disc.Connected {
		t.Fatalf("DisconnectExtension: %+v err=%v", disc, err)
	}
}

func TestStoreLabelValidationMultiUnitStockClearFieldsAndIDRepair(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub-edge.json")
	st, err := NewStore(path)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	// 1. Untrusted label_url rejected on CreateOrder and UpdateOrder; trusted accepted.
	if _, err := st.CreateOrder(OrderRecord{
		ItemTitle: "Bad Label",
		SalePrice: 20,
		LabelURL:  "javascript:alert(1)",
	}); err == nil {
		t.Fatalf("expected untrusted label_url rejected on CreateOrder")
	}
	ord, err := st.CreateOrder(OrderRecord{
		ItemTitle: "Good Label",
		SalePrice: 25,
		LabelURL:  "https://labels.vinted.net/lbl-1.pdf",
	})
	if err != nil {
		t.Fatalf("CreateOrder trusted label: %v", err)
	}
	evil := "https://evil.example/label.pdf"
	if _, err := st.UpdateOrder(ord.ID, OrderPatch{LabelURL: &evil}); err == nil {
		t.Fatalf("expected untrusted label_url rejected on UpdateOrder")
	}

	// 2. Multi-unit inventory does not mark sold after 1 of 3 sells, and repeated SyncOrders
	// for the same platform_order_id does not double-decrement QuantityAvailable.
	bp := 10.0
	inv, err := st.CreateInventory(InventoryItem{
		Title:             "Multi-Pack Tees",
		Price:             25,
		BuyPrice:          &bp,
		Quantity:          3,
		QuantityAvailable: 3,
		Status:            "active",
		VintedItemID:      "multi-1",
	})
	if err != nil {
		t.Fatalf("CreateInventory: %v", err)
	}
	syncReq := []OrderSyncItem{{
		PlatformOrderID: "txn-m1",
		VintedItemID:    "multi-1",
		ItemTitle:       "Multi-Pack Tees",
		SalePrice:       25,
		Status:          "Transaction completed",
		LabelURL:        "https://evil.example/dropme.pdf",
	}}
	if _, err := st.SyncOrders(syncReq); err != nil {
		t.Fatalf("SyncOrders #1: %v", err)
	}
	// Repeat sync of the exact same order must be idempotent on stock.
	if _, err := st.SyncOrders(syncReq); err != nil {
		t.Fatalf("SyncOrders #2: %v", err)
	}
	items := st.ListInventory("", "Multi-Pack")
	if len(items) != 1 || items[0].QuantityAvailable != 2 || items[0].Status != "active" {
		t.Fatalf("expected qty_available=2 and status=active after 1 of 3 sold, got %+v", items)
	}
	// Untrusted label URL was stripped on sync and status normalized to completed.
	orders := st.ListOrders("completed")
	if len(orders) != 1 || orders[0].LabelURL != "" {
		t.Fatalf("expected normalized completed order with stripped untrusted label_url, got %+v", orders)
	}

	// 3. Clearing BuyPrice via ClearBuyPrice clears linked order BuyPriceAtSale/Profit instead of setting 0.
	clearedInv, err := st.UpdateInventory(inv.ID, InventoryPatch{ClearBuyPrice: true})
	if err != nil || clearedInv.BuyPrice != nil {
		t.Fatalf("expected nil BuyPrice after ClearBuyPrice, got %+v err=%v", clearedInv, err)
	}
	ordersAfterClear := st.ListOrders("completed")
	if ordersAfterClear[0].BuyPriceAtSale != nil || ordersAfterClear[0].Profit != nil {
		t.Fatalf("expected linked order cost/profit cleared, got %+v", ordersAfterClear[0])
	}

	// 4. SaveDeal dedup preserves TotalPrice when update omits TotalPrice, and ClearTargetBuyPrice/ClearEstResalePrice work.
	target, resale := 15.0, 40.0
	d1, err := st.SaveDeal(SavedDeal{
		ItemID: 42, Market: "uk", Title: "Deal", ListedPrice: 20, TotalPrice: 23.5,
		TargetBuyPrice: &target, EstResalePrice: &resale,
	})
	if err != nil {
		t.Fatalf("SaveDeal #1: %v", err)
	}
	d2, err := st.SaveDeal(SavedDeal{ItemID: 42, Market: "uk", Title: "Deal Updated", ListedPrice: 19})
	if err != nil || d2.TotalPrice != 23.5 {
		t.Fatalf("expected TotalPrice preserved on dedup update, got %+v err=%v", d2, err)
	}
	d3, err := st.UpdateDeal(d1.ID, DealPatch{ClearTargetBuyPrice: true, ClearEstResalePrice: true})
	if err != nil || d3.TargetBuyPrice != nil || d3.EstResalePrice != nil || d3.EstProfit != nil {
		t.Fatalf("expected cleared target/resale/profit, got %+v err=%v", d3, err)
	}

	// 5. NaN / +Inf prices in SyncWardrobe/SyncOrders do not corrupt JSON persistence.
	if _, err := st.SyncWardrobe([]WardrobeSyncItem{{VintedItemID: "inf1", Title: "Inf Item", Price: math.Inf(1)}}); err != nil {
		t.Fatalf("SyncWardrobe +Inf should sanitize safely, got err=%v", err)
	}
	if _, err := st.SyncOrders([]OrderSyncItem{{PlatformOrderID: "inf-ord", ItemTitle: "Inf Order", SalePrice: math.NaN()}}); err != nil {
		t.Fatalf("SyncOrders NaN should sanitize safely, got err=%v", err)
	}

	// 6. Stale Next*ID counters in persisted JSON are repaired on NewStore load.
	repairPath := filepath.Join(t.TempDir(), "stale-ids.json")
	rawJSON := `{"version":1,"next_inv_id":0,"inventory":[{"id":10,"title":"Existing","price":15,"currency":"GBP","quantity":1,"quantity_available":1,"status":"active"}]}`
	if err := os.WriteFile(repairPath, []byte(rawJSON), 0o600); err != nil {
		t.Fatalf("write stale json: %v", err)
	}
	repaired, err := NewStore(repairPath)
	if err != nil {
		t.Fatalf("NewStore repair: %v", err)
	}
	created, err := repaired.CreateInventory(InventoryItem{Title: "New Item", Price: 20})
	if err != nil || created.ID != 11 {
		t.Fatalf("expected repaired NextInvID to allocate ID 11, got %+v err=%v", created, err)
	}
}

func TestDraftsWaitForApproval(t *testing.T) {
	st, err := NewStore("")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.DraftAction("mass_follow", SourceAgent, nil); err == nil {
		t.Fatal("a disallowed action was drafted")
	}
	draft, created, err := st.DraftAction("update_price", SourceAgent, map[string]any{"item_id": 5.0, "price": 12.5})
	if err != nil || !created || draft.Status != QueueDraft || len(draft.Missing) != 0 {
		t.Fatalf("draft = %+v created=%v err=%v", draft, created, err)
	}
	if again, created, err := st.DraftAction("update_price", SourceAgent, map[string]any{"item_id": "5", "price": 11}); err != nil || created || again.ID != draft.ID {
		t.Fatalf("the same item was drafted twice: %+v created=%v err=%v", again, created, err)
	}
	if _, err := st.UpdateQueueStatus(draft.ID, QueueDraft, ""); err == nil {
		t.Fatal("status draft was accepted as an update")
	}
	approved, err := st.UpdateQueueStatus(draft.ID, QueuePending, "")
	if err != nil || approved.Status != QueuePending {
		t.Fatalf("approve: %+v err=%v", approved, err)
	}

	blocked, _, err := st.DraftAction("send_offer", SourceAgent, map[string]any{"item_id": 6, "offer_price": 10})
	if err != nil || !slices.Equal(blocked.Missing, []string{"transaction_id"}) {
		t.Fatalf("missing fields = %v err=%v", blocked.Missing, err)
	}
	if _, err := st.UpdateQueueStatus(blocked.ID, QueuePending, ""); err == nil {
		t.Fatal("an incomplete draft was approved")
	}
	if done, err := st.UpdateQueueStatus(blocked.ID, QueueCompleted, ""); err != nil || done.CompletedAt == nil {
		t.Fatalf("a draft the user handled on Vinted could not be completed: %v", err)
	}
}

func TestDraftLimits(t *testing.T) {
	st, err := NewStore("")
	if err != nil {
		t.Fatal(err)
	}
	for i := range maxAutoDrafts + 3 {
		if _, _, err := st.DraftAction("send_offer", SourceWatch, map[string]any{"item_id": i + 1}); err != nil {
			t.Fatal(err)
		}
	}
	items, stats := st.ListQueue(QueueDraft)
	if stats.Draft != maxAutoDrafts || payloadText(items[0].Payload, "item_id") != "4" {
		t.Fatalf("kept %d drafts starting at item %v, want the newest %d", stats.Draft, items[0].Payload["item_id"], maxAutoDrafts)
	}
	for i := range maxAgentDrafts {
		if _, _, err := st.DraftAction("delete_listing", SourceAgent, map[string]any{"item_id": i + 1}); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := st.DraftAction("delete_listing", SourceAgent, map[string]any{"item_id": 9999}); err == nil {
		t.Fatal("agent drafts have no limit")
	}
}
