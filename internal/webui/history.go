package webui

import (
	"strings"
	"sync"
	"time"

	"github.com/Wazza0/vinted-monitor/internal/config"
	"github.com/Wazza0/vinted-monitor/internal/monitor"
)

const subscriberBufferSize = 32

// MatchRecord is a JSON/SSE representation of a matched Vinted listing.
type MatchRecord struct {
	Watch      string    `json:"watch"`
	Market     string    `json:"market"`
	Domain     string    `json:"domain"`
	ItemID     int64     `json:"item_id"`
	Title      string    `json:"title"`
	Price      string    `json:"price"`
	TotalPrice string    `json:"total_price,omitempty"`
	Currency   string    `json:"currency"`
	Brand      string    `json:"brand,omitempty"`
	Details    string    `json:"details,omitempty"`
	Size       string    `json:"size,omitempty"`
	Condition  string    `json:"condition,omitempty"`
	Seller     string    `json:"seller,omitempty"`
	SellerID   int64     `json:"seller_id,omitempty"`
	Business   bool      `json:"business,omitempty"`
	ServiceFee string    `json:"service_fee,omitempty"`
	PhotoCount int       `json:"photo_count,omitempty"`
	URL        string    `json:"url"`
	ImageURL   string    `json:"image_url,omitempty"`
	Promoted   bool      `json:"promoted"`
	Favourites int       `json:"favourite_count"`
	DetectedAt time.Time `json:"detected_at"`
	// ResalePrice and EstProfit are set when the matching watch has a resale_price.
	ResalePrice *float64 `json:"resale_price,omitempty"`
	EstProfit   *float64 `json:"est_profit,omitempty"`
}

// History stores recent matched items in a bounded buffer and fans them out to SSE subscribers.
type History struct {
	mu          sync.RWMutex
	capacity    int
	records     []MatchRecord
	total       int64
	nextSubID   uint64
	subscribers map[uint64]chan MatchRecord
}

// NewHistory creates a bounded match history store.
func NewHistory(capacity int) *History {
	if capacity <= 0 {
		capacity = config.DefaultWebUIHistorySize
	}
	return &History{
		capacity:    capacity,
		records:     make([]MatchRecord, 0, min(capacity, 256)),
		subscribers: make(map[uint64]chan MatchRecord),
	}
}

// Emit implements monitor.Emitter without blocking callers or slow SSE clients.
func (h *History) Emit(ev monitor.Event) {
	if h == nil {
		return
	}
	size, condition := ev.Item.SizeAndCondition()
	rec := MatchRecord{
		Watch:      ev.Watch,
		Market:     ev.Market,
		Domain:     ev.Domain,
		ItemID:     ev.Item.ID,
		Title:      ev.Item.Title,
		Price:      ev.Item.Price.Amount,
		TotalPrice: ev.Item.TotalItemPrice.Amount,
		Currency:   ev.Item.Price.CurrencyCode,
		Brand:      ev.Item.ItemBox.FirstLine,
		Details:    ev.Item.Details(),
		Size:       size,
		Condition:  condition,
		Seller:     ev.Item.User.Login,
		SellerID:   ev.Item.User.ID,
		Business:   ev.Item.User.Business,
		ServiceFee: ev.Item.ServiceFee.Amount,
		PhotoCount: len(ev.Item.Photos),
		URL:        ev.ItemURL,
		ImageURL:   ev.Item.ImageURL(),
		Promoted:   ev.Item.Promoted,
		Favourites: ev.Item.FavouriteCount,
		DetectedAt: ev.DetectedAt.UTC(),
	}
	if profit, ok := ev.EstimatedProfit(); ok {
		resale := *ev.ResalePrice
		rec.ResalePrice = &resale
		rec.EstProfit = &profit
	}

	h.mu.Lock()
	if len(h.records) >= h.capacity {
		copy(h.records, h.records[1:])
		h.records[len(h.records)-1] = rec
	} else {
		h.records = append(h.records, rec)
	}
	h.total++
	for _, ch := range h.subscribers {
		select {
		case ch <- rec:
		default:
		}
	}
	h.mu.Unlock()
}

// List returns matching records ordered newest-first.
func (h *History) List(limit int, watch, market string) []MatchRecord {
	if h == nil {
		return []MatchRecord{}
	}
	watch = strings.TrimSpace(watch)
	market = strings.TrimSpace(market)

	h.mu.RLock()
	defer h.mu.RUnlock()

	out := make([]MatchRecord, 0, len(h.records))
	for i := len(h.records) - 1; i >= 0; i-- {
		rec := h.records[i]
		if watch != "" && rec.Watch != watch {
			continue
		}
		if market != "" && !strings.EqualFold(rec.Market, market) {
			continue
		}
		out = append(out, rec)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

// Total returns the cumulative number of matches observed since startup.
func (h *History) Total() int64 {
	if h == nil {
		return 0
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.total
}

// Subscribe registers a buffered channel for live match notifications and returns a cleanup callback.
func (h *History) Subscribe() (<-chan MatchRecord, func()) {
	ch := make(chan MatchRecord, subscriberBufferSize)

	h.mu.Lock()
	h.nextSubID++
	id := h.nextSubID
	h.subscribers[id] = ch
	h.mu.Unlock()

	var once sync.Once
	cancel := func() {
		once.Do(func() {
			h.mu.Lock()
			if sub, ok := h.subscribers[id]; ok {
				delete(h.subscribers, id)
				close(sub)
			}
			h.mu.Unlock()
		})
	}
	return ch, cancel
}
