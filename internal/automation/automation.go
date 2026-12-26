// Package automation applies a watch's hub rules to its matches: saving profitable listings
// as deals and drafting offers. Everything stays in the local hub. Nothing is sent to Vinted,
// and a drafted offer waits until the user approves it.
package automation

import (
	"log/slog"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wazza0/vinted-monitor/internal/hub"
	"github.com/Wazza0/vinted-monitor/internal/monitor"
)

const (
	queueSize       = 256
	dropLogInterval = time.Minute
)

// Engine is a monitor.Emitter that works through matches in the background, so a slow disk
// never delays polling.
type Engine struct {
	store  *hub.Store
	logger *slog.Logger

	mu      sync.RWMutex
	closed  bool
	events  chan monitor.Event
	done    chan struct{}
	dropped atomic.Int64
	lastLog atomic.Int64
}

// New starts an engine that writes to store.
func New(store *hub.Store, logger *slog.Logger) *Engine {
	if logger == nil {
		logger = slog.Default()
	}
	e := &Engine{
		store:  store,
		logger: logger,
		events: make(chan monitor.Event, queueSize),
		done:   make(chan struct{}),
	}
	go func() {
		defer close(e.done)
		for ev := range e.events {
			e.apply(ev)
		}
	}()
	return e
}

// Emit queues a match if its watch has any rules. It never blocks.
func (e *Engine) Emit(ev monitor.Event) {
	if !ev.Automation.SaveDeal && !ev.Automation.QueueOffer {
		return
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.closed {
		return
	}
	select {
	case e.events <- ev:
	default:
		dropped := e.dropped.Add(1)
		now := time.Now().UnixNano()
		if last := e.lastLog.Load(); now-last > int64(dropLogInterval) && e.lastLog.CompareAndSwap(last, now) {
			e.logger.Warn("automation queue is full, skipping matches", "skipped_total", dropped)
		}
	}
}

// Close finishes the queued matches and stops the engine.
func (e *Engine) Close() {
	e.mu.Lock()
	if !e.closed {
		e.closed = true
		close(e.events)
	}
	e.mu.Unlock()
	<-e.done
}

func (e *Engine) apply(ev monitor.Event) {
	rules := ev.Automation
	if rules.SaveDeal {
		if profit, ok := ev.EstimatedProfit(); ok && profit >= rules.MinProfit {
			e.saveDeal(ev)
		}
	}
	if rules.QueueOffer {
		e.draftOffer(ev)
	}
}

func (e *Engine) saveDeal(ev monitor.Event) {
	price, _ := ev.Item.Price.Float()
	cost, ok := ev.Cost()
	if !ok {
		return
	}
	_, created, err := e.store.SaveDealIfNew(hub.SavedDeal{
		ItemID:         ev.Item.ID,
		Market:         ev.Market,
		Title:          ev.Item.Title,
		Brand:          ev.Item.ItemBox.FirstLine,
		Details:        ev.Item.Details(),
		Seller:         ev.Item.User.Login,
		URL:            ev.ItemURL,
		ImageURL:       ev.Item.ImageURL(),
		ListedPrice:    price,
		TotalPrice:     cost,
		Currency:       ev.Item.Price.CurrencyCode,
		TargetBuyPrice: &cost,
		EstResalePrice: ev.ResalePrice,
		Watch:          ev.Watch,
	})
	switch {
	case err != nil:
		e.logger.Warn("could not save a matched deal", "watch", ev.Watch, "item_id", ev.Item.ID, "error", err)
	case created:
		e.logger.Debug("saved a matched deal", "watch", ev.Watch, "item_id", ev.Item.ID)
	}
}

// draftOffer queues the hub's recommended offer when buying at that price would still make
// the watch's minimum profit.
func (e *Engine) draftOffer(ev monitor.Event) {
	price, ok := ev.Item.Price.Float()
	cost, hasCost := ev.Cost()
	if !ok || !hasCost || price <= 0 || ev.ResalePrice == nil {
		return
	}
	offer, err := hub.CalculateOffer(hub.OfferCalculationRequest{
		AskingPrice: price,
		Views:       ev.Item.ViewCount,
		Favourites:  ev.Item.FavouriteCount,
	}, e.store.OfferSettings())
	if err != nil {
		e.logger.Warn("could not price an offer", "watch", ev.Watch, "item_id", ev.Item.ID, "error", err)
		return
	}
	// Buyer protection falls slightly with the price, so keeping today's fee errs on the safe side.
	fee := math.Max(cost-price, 0)
	profit := math.Round((*ev.ResalePrice-offer.RecommendedOffer-fee)*100) / 100
	if profit < ev.Automation.MinProfit {
		return
	}
	_, _, err = e.store.DraftAction("send_offer", hub.SourceWatch, map[string]any{
		"item_id":          ev.Item.ID,
		"market":           ev.Market,
		"title":            ev.Item.Title,
		"url":              ev.ItemURL,
		"image_url":        ev.Item.ImageURL(),
		"currency":         ev.Item.Price.CurrencyCode,
		"listed_price":     price,
		"offer_price":      offer.RecommendedOffer,
		"est_resale_price": *ev.ResalePrice,
		"est_profit":       profit,
		"watch":            ev.Watch,
	})
	if err != nil {
		e.logger.Warn("could not draft an offer", "watch", ev.Watch, "item_id", ev.Item.ID, "error", err)
	}
}
