package automation

import (
	"io"
	"log/slog"
	"testing"

	"github.com/Wazza0/vinted-monitor/internal/config"
	"github.com/Wazza0/vinted-monitor/internal/hub"
	"github.com/Wazza0/vinted-monitor/internal/monitor"
	"github.com/Wazza0/vinted-monitor/internal/vinted"
)

func newStore(t *testing.T) *hub.Store {
	t.Helper()
	store, err := hub.NewStore("")
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func match(id int64, price, total string, resale float64, rules config.Automation) monitor.Event {
	return monitor.Event{
		Watch: "jackets", Market: "uk", ItemURL: "https://www.vinted.co.uk/items/1",
		Item: vinted.Item{
			ID: id, Title: "Detroit jacket",
			Price:          vinted.Money{Amount: price, CurrencyCode: "GBP"},
			TotalItemPrice: vinted.Money{Amount: total, CurrencyCode: "GBP"},
			ItemBox:        vinted.ItemBox{FirstLine: "Carhartt"},
			User:           vinted.User{ID: 7, Login: "alex"},
		},
		ResalePrice: &resale,
		Automation:  rules,
	}
}

func apply(store *hub.Store, events ...monitor.Event) {
	e := New(store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	for _, ev := range events {
		e.Emit(ev)
	}
	e.Close()
	e.Emit(events[0]) // A late match after shutdown must not panic.
}

func TestSaveDealHonoursMinimumProfit(t *testing.T) {
	store := newStore(t)
	rules := config.Automation{SaveDeal: true, MinProfit: 10}
	apply(store,
		match(1, "20.00", "21.70", 31.70, rules), // Exactly 10.00 after buyer protection.
		match(2, "20.00", "21.70", 31.69, rules), // One penny short.
		match(3, "20.00", "21.70", 90, config.Automation{}),
	)
	deals := store.ListDeals("", "")
	if len(deals) != 1 {
		t.Fatalf("saved %d deals, want 1: %+v", len(deals), deals)
	}
	d := deals[0]
	if d.ItemID != 1 || d.Watch != "jackets" || d.Status != "watching" || d.Brand != "Carhartt" ||
		d.TargetBuyPrice == nil || *d.TargetBuyPrice != 21.70 ||
		d.EstResalePrice == nil || *d.EstResalePrice != 31.70 ||
		d.EstProfit == nil || *d.EstProfit != 10 {
		t.Fatalf("deal was not filled in: %+v", d)
	}
	if _, stats := store.ListQueue(""); stats.Total != 0 {
		t.Fatalf("saving a deal queued an action: %+v", stats)
	}
}

func TestSaveDealKeepsUserEdits(t *testing.T) {
	store := newStore(t)
	rules := config.Automation{SaveDeal: true}
	apply(store, match(1, "20.00", "21.70", 60, rules))
	status, notes, mine := "passed", "collar is worn", 12.0
	id := store.ListDeals("", "")[0].ID
	if _, err := store.UpdateDeal(id, hub.DealPatch{Status: &status, Notes: &notes, TargetBuyPrice: &mine}); err != nil {
		t.Fatal(err)
	}
	apply(store, match(1, "18.00", "19.60", 60, rules))
	deals := store.ListDeals("", "")
	if len(deals) != 1 || deals[0].Status != status || deals[0].Notes != notes || *deals[0].TargetBuyPrice != mine {
		t.Fatalf("automation changed a deal the user edited: %+v", deals)
	}
}

func TestQueueOfferOnlyDrafts(t *testing.T) {
	store := newStore(t)
	rules := config.Automation{QueueOffer: true, MinProfit: 10}
	// The default discount is 20%, so 20.00 becomes a 16.00 offer with a 1.70 fee.
	apply(store,
		match(1, "20.00", "21.70", 27.70, rules), // 10.00 at the offer price, 6.00 at full price.
		match(1, "20.00", "21.70", 27.70, rules), // The same listing again.
		match(2, "20.00", "21.70", 27.69, rules),
	)
	items, stats := store.ListQueue("")
	if stats.Draft != 1 || stats.Pending != 0 || stats.Total != 1 {
		t.Fatalf("queue stats = %+v, want one draft", stats)
	}
	q := items[0]
	if q.Action != "send_offer" || q.Status != hub.QueueDraft || q.Source != hub.SourceWatch ||
		q.Payload["offer_price"] != 16.0 || q.Payload["est_profit"] != 10.0 {
		t.Fatalf("draft = %+v", q)
	}
	if pending, _ := store.ListQueue(hub.QueuePending); len(pending) != 0 {
		t.Fatalf("a draft is visible to the action runner: %+v", pending)
	}
	if _, err := store.UpdateQueueStatus(q.ID, hub.QueuePending, ""); err == nil {
		t.Fatal("a draft without a Vinted transaction was approved")
	}
	if len(store.ListDeals("", "")) != 0 {
		t.Fatal("drafting an offer saved a deal")
	}
}

func TestEmitNeverBlocks(t *testing.T) {
	// Without a worker the queue fills up; the remaining matches must be skipped.
	e := &Engine{logger: slog.New(slog.NewTextHandler(io.Discard, nil)), events: make(chan monitor.Event, 1)}
	for i := range int64(5) {
		e.Emit(match(i+1, "20.00", "21.70", 60, config.Automation{SaveDeal: true}))
	}
	if got := e.dropped.Load(); got != 4 {
		t.Fatalf("skipped %d matches, want 4", got)
	}
}
