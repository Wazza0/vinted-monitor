// Package hub provides the local persistent data store and business logic for
// the Vinted Monitor Hub: saved deals/watchlist, inventory & wardrobe sync,
// orders & profit tracking, offer rules & calculator, category mappings,
// deferred extension action queue, extension connection metadata, and activity log.
package hub

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Wazza0/vinted-monitor/internal/vinted"
)

const (
	maxActivityEntries = 300
	maxPriceValue      = 100000.0

	// Automation replaces its oldest open draft beyond maxAutoDrafts, because old listings
	// have usually sold. Agents are refused beyond maxAgentDrafts until the user catches up.
	maxAutoDrafts  = 50
	maxAgentDrafts = 100
)

// Statuses of a queued action. Drafts never run until the user approves them.
const (
	QueueDraft     = "draft"
	QueuePending   = "pending"
	QueueCompleted = "completed"
	QueueFailed    = "failed"
)

// Sources of a drafted action.
const (
	SourceWatch = "watch"
	SourceAgent = "agent"
)

// ErrNotFound is returned when a requested record ID does not exist.
var ErrNotFound = errors.New("record not found")

// AllowedActionTypes defines the explicit user-triggered Vinted actions supported by
// the deferred action queue. Auto-bump and mass-follow actions are deliberately excluded.
var AllowedActionTypes = map[string]bool{
	"update_price":   true,
	"send_offer":     true,
	"send_message":   true,
	"reply_review":   true,
	"accept_offer":   true,
	"reject_offer":   true,
	"generate_label": true,
	"delete_listing": true,
}

// requiredPayload lists what the extension needs to run each action.
var requiredPayload = map[string][]string{
	"update_price":   {"item_id", "price"},
	"send_offer":     {"transaction_id", "offer_price"},
	"send_message":   {"conversation_id", "message"},
	"reply_review":   {"review_id", "reply"},
	"accept_offer":   {"transaction_id"},
	"reject_offer":   {"transaction_id"},
	"generate_label": {"transaction_id"},
	"delete_listing": {"item_id"},
}

// SavedDeal represents a monitored listing or search result bookmarked for flip analysis.
type SavedDeal struct {
	ID             int64     `json:"id"`
	ItemID         int64     `json:"item_id"`
	Market         string    `json:"market"`
	Title          string    `json:"title"`
	Brand          string    `json:"brand,omitempty"`
	Details        string    `json:"details,omitempty"`
	Seller         string    `json:"seller,omitempty"`
	URL            string    `json:"url"`
	ImageURL       string    `json:"image_url,omitempty"`
	ListedPrice    float64   `json:"listed_price"`
	TotalPrice     float64   `json:"total_price,omitempty"`
	Currency       string    `json:"currency"`
	TargetBuyPrice *float64  `json:"target_buy_price,omitempty"`
	EstResalePrice *float64  `json:"est_resale_price,omitempty"`
	EstProfit      *float64  `json:"est_profit,omitempty"`
	EstROIPercent  *float64  `json:"est_roi_percent,omitempty"`
	Status         string    `json:"status"` // watching, offered, bought, passed
	Watch          string    `json:"watch,omitempty"`
	Notes          string    `json:"notes,omitempty"`
	InventoryID    int64     `json:"inventory_id,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// InventoryItem represents an owned, drafted, listed, or sold item in the hub inventory.
type InventoryItem struct {
	ID                 int64      `json:"id"`
	Title              string     `json:"title"`
	Description        string     `json:"description,omitempty"`
	Price              float64    `json:"price"`
	BuyPrice           *float64   `json:"buy_price,omitempty"`
	Currency           string     `json:"currency"`
	Brand              string     `json:"brand,omitempty"`
	Category           string     `json:"category,omitempty"`
	Condition          string     `json:"condition,omitempty"`
	Size               string     `json:"size,omitempty"`
	Color              string     `json:"color,omitempty"`
	SKU                string     `json:"sku,omitempty"`
	WeightG            int        `json:"weight_g,omitempty"`
	Quantity           int        `json:"quantity"`
	QuantityAvailable  int        `json:"quantity_available"`
	Status             string     `json:"status"` // draft, active, sold, archived
	NeedsReview        bool       `json:"needs_review"`
	Notes              string     `json:"notes,omitempty"`
	VintedItemID       string     `json:"vinted_item_id,omitempty"`
	VintedURL          string     `json:"vinted_url,omitempty"`
	Market             string     `json:"market,omitempty"`
	Views              int        `json:"views"`
	Favourites         int        `json:"favourites"`
	Photos             []string   `json:"photos,omitempty"`
	AutoAcceptMinPrice *float64   `json:"auto_accept_min_price,omitempty"`
	ListedAt           *time.Time `json:"listed_at,omitempty"`
	SoldAt             *time.Time `json:"sold_at,omitempty"`
	SoldPrice          *float64   `json:"sold_price,omitempty"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
}

// OrderRecord tracks a completed or in-progress sale with COGS and profit math.
// Vinted charges 0% seller fees, so NetRevenue = SalePrice - ShippingCost.
type OrderRecord struct {
	ID              int64      `json:"id"`
	InventoryItemID int64      `json:"inventory_item_id,omitempty"`
	PlatformOrderID string     `json:"platform_order_id,omitempty"`
	VintedItemID    string     `json:"vinted_item_id,omitempty"`
	ItemTitle       string     `json:"item_title"`
	ItemPhoto       string     `json:"item_photo,omitempty"`
	Market          string     `json:"market,omitempty"`
	BuyerName       string     `json:"buyer_name,omitempty"`
	BuyerUsername   string     `json:"buyer_username,omitempty"`
	SalePrice       float64    `json:"sale_price"`
	ShippingCost    float64    `json:"shipping_cost"`
	NetRevenue      float64    `json:"net_revenue"`
	BuyPriceAtSale  *float64   `json:"buy_price_at_sale,omitempty"`
	Profit          *float64   `json:"profit,omitempty"`
	Currency        string     `json:"currency"`
	Status          string     `json:"status"` // pending_shipment, shipped, delivered, completed, cancelled
	TrackingNumber  string     `json:"tracking_number,omitempty"`
	ShipmentID      string     `json:"shipment_id,omitempty"`
	LabelURL        string     `json:"label_url,omitempty"`
	ShippedAt       *time.Time `json:"shipped_at,omitempty"`
	DeliveredAt     *time.Time `json:"delivered_at,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// OfferSettings configures rule-based offer calculations and incoming offer thresholds.
type OfferSettings struct {
	DiscountMin          float64  `json:"discount_min"`
	DiscountMax          float64  `json:"discount_max"`
	MaxPrice             *float64 `json:"max_price,omitempty"`
	MinListingAgeDays    int      `json:"min_listing_age_days"`
	AutoAcceptEnabled    bool     `json:"auto_accept_enabled"`
	AutoAcceptMinPercent float64  `json:"auto_accept_min_percent"`
	DefaultCurrency      string   `json:"default_currency"`
}

// DefaultOfferSettings returns sensible starting thresholds for offer calculations.
func DefaultOfferSettings() OfferSettings {
	return OfferSettings{
		DiscountMin:          15,
		DiscountMax:          25,
		MinListingAgeDays:    7,
		AutoAcceptEnabled:    false,
		AutoAcceptMinPercent: 85,
		DefaultCurrency:      "GBP",
	}
}

// CategoryMapping maps a human-readable normalized category to a Vinted catalog_id.
type CategoryMapping struct {
	Normalized string `json:"normalized"`
	CatalogID  int    `json:"catalog_id"`
	Path       string `json:"path"`
}

// ActionQueueItem represents a Vinted action that runs via the extension bridge once the user
// has approved it.
type ActionQueueItem struct {
	ID      int64          `json:"id"`
	Action  string         `json:"action"`
	Payload map[string]any `json:"payload"`
	Status  string         `json:"status"` // draft, pending, completed, failed
	// Source says who drafted the action; it is empty for actions the user queued.
	Source string `json:"source,omitempty"`
	// Missing lists payload fields that a draft still needs before it can be approved.
	Missing     []string   `json:"missing,omitempty"`
	Error       string     `json:"error,omitempty"`
	RetryCount  int        `json:"retry_count"`
	CreatedAt   time.Time  `json:"created_at"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
}

// QueueStats summarizes action queue counts by status.
type QueueStats struct {
	Draft     int `json:"draft"`
	Pending   int `json:"pending"`
	Completed int `json:"completed"`
	Failed    int `json:"failed"`
	Total     int `json:"total"`
}

// ExtensionSession stores non-secret connection metadata reported by the Chrome extension.
// Raw session cookies and refresh tokens are never accepted or persisted by the Hub backend.
type ExtensionSession struct {
	Connected        bool       `json:"connected"`
	Username         string     `json:"username,omitempty"`
	UserID           string     `json:"user_id,omitempty"`
	Market           string     `json:"market,omitempty"`
	BaseURL          string     `json:"base_url,omitempty"`
	ExtensionVersion string     `json:"extension_version,omitempty"`
	HasVintedTab     bool       `json:"has_vinted_tab"`
	ConnectedAt      *time.Time `json:"connected_at,omitempty"`
	LastSeenAt       *time.Time `json:"last_seen_at,omitempty"`
}

// ActivityEntry records a timestamped Hub audit event.
type ActivityEntry struct {
	ID        int64     `json:"id"`
	Type      string    `json:"type"`
	Message   string    `json:"message"`
	Details   string    `json:"details,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// WardrobeSyncItem represents a Vinted listing pushed from the Chrome extension bridge.
type WardrobeSyncItem struct {
	VintedItemID string   `json:"vinted_item_id"`
	Title        string   `json:"title"`
	Description  string   `json:"description,omitempty"`
	Price        float64  `json:"price"`
	Currency     string   `json:"currency,omitempty"`
	Brand        string   `json:"brand,omitempty"`
	Category     string   `json:"category,omitempty"`
	Condition    string   `json:"condition,omitempty"`
	Size         string   `json:"size,omitempty"`
	Color        string   `json:"color,omitempty"`
	VintedURL    string   `json:"vinted_url,omitempty"`
	Market       string   `json:"market,omitempty"`
	Views        int      `json:"views"`
	Favourites   int      `json:"favourites"`
	Status       string   `json:"status,omitempty"`
	Photos       []string `json:"photos,omitempty"`
}

// OrderSyncItem represents a Vinted order pushed from the Chrome extension bridge.
type OrderSyncItem struct {
	PlatformOrderID string     `json:"platform_order_id"`
	VintedItemID    string     `json:"vinted_item_id,omitempty"`
	ItemTitle       string     `json:"item_title"`
	ItemPhoto       string     `json:"item_photo,omitempty"`
	Market          string     `json:"market,omitempty"`
	BuyerName       string     `json:"buyer_name,omitempty"`
	BuyerUsername   string     `json:"buyer_username,omitempty"`
	SalePrice       float64    `json:"sale_price"`
	ShippingCost    float64    `json:"shipping_cost,omitempty"`
	Currency        string     `json:"currency,omitempty"`
	Status          string     `json:"status,omitempty"`
	TrackingNumber  string     `json:"tracking_number,omitempty"`
	ShipmentID      string     `json:"shipment_id,omitempty"`
	LabelURL        string     `json:"label_url,omitempty"`
	CreatedAt       *time.Time `json:"created_at,omitempty"`
}

// SyncSummary reports created/updated counts from a wardrobe or order sync batch.
type SyncSummary struct {
	Created int `json:"created"`
	Updated int `json:"updated"`
	Total   int `json:"total"`
}

type persistedState struct {
	Version       int               `json:"version"`
	NextDealID    int64             `json:"next_deal_id"`
	NextInvID     int64             `json:"next_inv_id"`
	NextOrderID   int64             `json:"next_order_id"`
	NextQueueID   int64             `json:"next_queue_id"`
	NextActID     int64             `json:"next_act_id"`
	Deals         []SavedDeal       `json:"deals"`
	Inventory     []InventoryItem   `json:"inventory"`
	Orders        []OrderRecord     `json:"orders"`
	OfferSettings OfferSettings     `json:"offer_settings"`
	Categories    []CategoryMapping `json:"categories"`
	ActionQueue   []ActionQueueItem `json:"action_queue"`
	Activity      []ActivityEntry   `json:"activity"`
	Extension     ExtensionSession  `json:"extension"`
}

// Store manages all Hub entities in memory with optional atomic JSON persistence.
type Store struct {
	mu       sync.RWMutex
	filePath string
	state    persistedState
}

// NewStore creates a Hub Store, loading existing data from filePath if present.
// When filePath is empty, the store runs strictly in memory.
func NewStore(filePath string) (*Store, error) {
	s := &Store{
		filePath: strings.TrimSpace(filePath),
		state: persistedState{
			Version:       1,
			OfferSettings: DefaultOfferSettings(),
			Categories:    defaultCategoryMappings(),
		},
	}
	if s.filePath != "" {
		raw, err := os.ReadFile(s.filePath)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("read hub store %q: %w", s.filePath, err)
			}
		} else if len(strings.TrimSpace(string(raw))) > 0 {
			var loaded persistedState
			if err := json.Unmarshal(raw, &loaded); err != nil {
				return nil, fmt.Errorf("parse hub store %q: %w", s.filePath, err)
			}
			if loaded.OfferSettings.DiscountMin == 0 && loaded.OfferSettings.DiscountMax == 0 && loaded.OfferSettings.AutoAcceptMinPercent == 0 {
				loaded.OfferSettings = DefaultOfferSettings()
			}
			if len(loaded.Categories) == 0 {
				loaded.Categories = defaultCategoryMappings()
			}
			if loaded.Version == 0 {
				loaded.Version = 1
			}
			repairNextIDs(&loaded)
			s.state = loaded
		}
	}
	return s, nil
}

// DataPath returns the configured persistence file path (empty if in-memory).
func (s *Store) DataPath() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.filePath
}

func (s *Store) persistLocked() error {
	if s.filePath == "" {
		return nil
	}
	dir := filepath.Dir(s.filePath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create hub data dir: %w", err)
	}
	data, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	tmp, err := os.CreateTemp(dir, ".vinted-hub-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	_ = tmp.Chmod(0o600)
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, s.filePath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func (s *Store) appendActivityLocked(kind, message, details string) {
	s.state.NextActID++
	entry := ActivityEntry{
		ID:        s.state.NextActID,
		Type:      kind,
		Message:   message,
		Details:   details,
		CreatedAt: time.Now().UTC(),
	}
	s.state.Activity = append(s.state.Activity, entry)
	if len(s.state.Activity) > maxActivityEntries {
		s.state.Activity = slices.Clone(s.state.Activity[len(s.state.Activity)-maxActivityEntries:])
	}
}

// LogActivity records an external Hub event (e.g. watch update or sync).
func (s *Store) LogActivity(kind, message, details string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.appendActivityLocked(kind, message, details)
	_ = s.persistLocked()
}

// ListActivity returns recent activity log entries ordered newest-first.
func (s *Store) ListActivity(limit int) []ActivityEntry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if limit <= 0 || limit > len(s.state.Activity) {
		limit = len(s.state.Activity)
	}
	out := make([]ActivityEntry, 0, limit)
	for i := len(s.state.Activity) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, s.state.Activity[i])
	}
	return out
}

// Counts summarizes work waiting on the user, for navigation badges.
type Counts struct {
	OpenDeals int `json:"open_deals"`
	ToShip    int `json:"to_ship"`
	NeedsCost int `json:"needs_cost"`
}

// Counts returns open deals, orders awaiting shipment, and stock without a buy cost.
func (s *Store) Counts() Counts {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var c Counts
	for _, d := range s.state.Deals {
		if d.Status == "watching" || d.Status == "offered" {
			c.OpenDeals++
		}
	}
	for _, o := range s.state.Orders {
		if o.Status == "pending_shipment" {
			c.ToShip++
		}
	}
	for _, it := range s.state.Inventory {
		if it.NeedsReview {
			c.NeedsCost++
		}
	}
	return c
}

// --- Extension Session ---

// ExtensionStatus returns a copy of the current extension connection metadata.
func (s *Store) ExtensionStatus() ExtensionSession {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneExtensionSession(s.state.Extension)
}

// ConnectExtension updates non-secret extension connection metadata.
func (s *Store) ConnectExtension(in ExtensionSession) (ExtensionSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now().UTC()
	sess := s.state.Extension
	sess.Connected = true
	if v := strings.TrimSpace(in.Username); v != "" {
		sess.Username = v
	}
	if v := strings.TrimSpace(in.UserID); v != "" {
		sess.UserID = v
	}
	if v := strings.ToLower(strings.TrimSpace(in.Market)); v != "" {
		sess.Market = v
	}
	if v := strings.TrimSpace(in.BaseURL); v != "" {
		sess.BaseURL = v
	}
	if v := strings.TrimSpace(in.ExtensionVersion); v != "" {
		sess.ExtensionVersion = v
	}
	sess.HasVintedTab = in.HasVintedTab || sess.BaseURL != ""
	if sess.ConnectedAt == nil {
		t := now
		sess.ConnectedAt = &t
	}
	t := now
	sess.LastSeenAt = &t
	s.state.Extension = sess

	label := sess.Username
	if label == "" {
		label = "browser extension"
	}
	s.appendActivityLocked("extension_connect", fmt.Sprintf("Extension connected (%s)", label), sess.BaseURL)
	if err := s.persistLocked(); err != nil {
		return ExtensionSession{}, err
	}
	return cloneExtensionSession(sess), nil
}

// DisconnectExtension clears the connected state for the extension.
func (s *Store) DisconnectExtension() (ExtensionSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.state.Extension.Connected = false
	s.state.Extension.HasVintedTab = false
	s.appendActivityLocked("extension_disconnect", "Extension disconnected", "")
	if err := s.persistLocked(); err != nil {
		return ExtensionSession{}, err
	}
	return cloneExtensionSession(s.state.Extension), nil
}

// --- Saved Deals / Watchlist ---

// ListDeals returns saved deals ordered newest-first, optionally filtered by status and market.
func (s *Store) ListDeals(status, market string) []SavedDeal {
	s.mu.RLock()
	defer s.mu.RUnlock()

	status = strings.ToLower(strings.TrimSpace(status))
	market = strings.ToLower(strings.TrimSpace(market))
	out := make([]SavedDeal, 0, len(s.state.Deals))
	for i := len(s.state.Deals) - 1; i >= 0; i-- {
		d := s.state.Deals[i]
		if status != "" && d.Status != status {
			continue
		}
		if market != "" && !strings.EqualFold(d.Market, market) {
			continue
		}
		out = append(out, cloneDeal(d))
	}
	return out
}

// SaveDeal adds or updates a deal in the watchlist (deduping by ItemID+Market when ItemID > 0).
func (s *Store) SaveDeal(in SavedDeal) (SavedDeal, error) {
	deal, _, err := s.saveDeal(in, false)
	return deal, err
}

// SaveDealIfNew saves a listing that is not in the watchlist yet. A deal that exists already
// is returned unchanged, so automation never overwrites the user's prices, status or notes.
func (s *Store) SaveDealIfNew(in SavedDeal) (deal SavedDeal, created bool, err error) {
	return s.saveDeal(in, true)
}

func (s *Store) saveDeal(in SavedDeal, onlyNew bool) (deal SavedDeal, created bool, err error) {
	title := strings.TrimSpace(in.Title)
	if title == "" {
		return SavedDeal{}, false, fmt.Errorf("title is required")
	}
	if err := validateOptionalPrice("listed_price", &in.ListedPrice); err != nil {
		return SavedDeal{}, false, err
	}
	if err := validateOptionalPrice("total_price", &in.TotalPrice); err != nil {
		return SavedDeal{}, false, err
	}
	if err := validateOptionalPrice("target_buy_price", in.TargetBuyPrice); err != nil {
		return SavedDeal{}, false, err
	}
	if err := validateOptionalPrice("est_resale_price", in.EstResalePrice); err != nil {
		return SavedDeal{}, false, err
	}
	status := normalizeDealStatus(in.Status)
	currency := normalizeCurrency(in.Currency)
	market := strings.ToLower(strings.TrimSpace(in.Market))
	if market == "" {
		market = "uk"
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now().UTC()
	// Update existing deal if the same Vinted ItemID+Market is already saved.
	if in.ItemID > 0 {
		for i := range s.state.Deals {
			if s.state.Deals[i].ItemID == in.ItemID && strings.EqualFold(s.state.Deals[i].Market, market) {
				d := s.state.Deals[i]
				if onlyNew {
					return cloneDeal(d), false, nil
				}
				d.Title = title
				if in.Brand != "" {
					d.Brand = strings.TrimSpace(in.Brand)
				}
				if in.Details != "" {
					d.Details = strings.TrimSpace(in.Details)
				}
				if in.Seller != "" {
					d.Seller = strings.TrimSpace(in.Seller)
				}
				if in.URL != "" {
					d.URL = strings.TrimSpace(in.URL)
				}
				if in.ImageURL != "" {
					d.ImageURL = strings.TrimSpace(in.ImageURL)
				}
				d.ListedPrice = round2(in.ListedPrice)
				if in.TotalPrice > 0 {
					d.TotalPrice = round2(in.TotalPrice)
				}
				d.Currency = currency
				if in.TargetBuyPrice != nil {
					v := round2(*in.TargetBuyPrice)
					d.TargetBuyPrice = &v
				}
				if in.EstResalePrice != nil {
					v := round2(*in.EstResalePrice)
					d.EstResalePrice = &v
				}
				if in.Notes != "" {
					d.Notes = strings.TrimSpace(in.Notes)
				}
				if in.Status != "" {
					d.Status = status
				}
				recomputeDealMetrics(&d)
				d.UpdatedAt = now
				s.state.Deals[i] = d
				if err := s.persistLocked(); err != nil {
					return SavedDeal{}, false, err
				}
				return cloneDeal(d), false, nil
			}
		}
	}

	s.state.NextDealID++
	d := SavedDeal{
		ID:             s.state.NextDealID,
		ItemID:         in.ItemID,
		Market:         market,
		Title:          title,
		Brand:          strings.TrimSpace(in.Brand),
		Details:        strings.TrimSpace(in.Details),
		Seller:         strings.TrimSpace(in.Seller),
		URL:            strings.TrimSpace(in.URL),
		ImageURL:       strings.TrimSpace(in.ImageURL),
		ListedPrice:    round2(in.ListedPrice),
		TotalPrice:     round2(in.TotalPrice),
		Currency:       currency,
		TargetBuyPrice: cloneFloatPtrRound(in.TargetBuyPrice),
		EstResalePrice: cloneFloatPtrRound(in.EstResalePrice),
		Status:         status,
		Watch:          strings.TrimSpace(in.Watch),
		Notes:          strings.TrimSpace(in.Notes),
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	recomputeDealMetrics(&d)
	s.state.Deals = append(s.state.Deals, d)
	s.appendActivityLocked("deal_saved", fmt.Sprintf("Saved deal: %s", d.Title), fmt.Sprintf("%.2f %s", d.ListedPrice, d.Currency))
	if err := s.persistLocked(); err != nil {
		return SavedDeal{}, false, err
	}
	return cloneDeal(d), true, nil
}

// DealPatch defines mutable fields on a saved deal.
type DealPatch struct {
	TargetBuyPrice      *float64 `json:"target_buy_price,omitempty"`
	ClearTargetBuyPrice bool     `json:"clear_target_buy_price,omitempty"`
	EstResalePrice      *float64 `json:"est_resale_price,omitempty"`
	ClearEstResalePrice bool     `json:"clear_est_resale_price,omitempty"`
	Status              *string  `json:"status,omitempty"`
	Notes               *string  `json:"notes,omitempty"`
}

// UpdateDeal updates an existing saved deal by ID.
func (s *Store) UpdateDeal(id int64, patch DealPatch) (SavedDeal, error) {
	if err := validateOptionalPrice("target_buy_price", patch.TargetBuyPrice); err != nil {
		return SavedDeal{}, err
	}
	if err := validateOptionalPrice("est_resale_price", patch.EstResalePrice); err != nil {
		return SavedDeal{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	for i := range s.state.Deals {
		if s.state.Deals[i].ID != id {
			continue
		}
		d := s.state.Deals[i]
		if patch.ClearTargetBuyPrice {
			d.TargetBuyPrice = nil
		} else if patch.TargetBuyPrice != nil {
			v := round2(*patch.TargetBuyPrice)
			d.TargetBuyPrice = &v
		}
		if patch.ClearEstResalePrice {
			d.EstResalePrice = nil
		} else if patch.EstResalePrice != nil {
			v := round2(*patch.EstResalePrice)
			d.EstResalePrice = &v
		}
		if patch.Status != nil {
			d.Status = normalizeDealStatus(*patch.Status)
		}
		if patch.Notes != nil {
			d.Notes = strings.TrimSpace(*patch.Notes)
		}
		recomputeDealMetrics(&d)
		d.UpdatedAt = time.Now().UTC()
		s.state.Deals[i] = d
		if err := s.persistLocked(); err != nil {
			return SavedDeal{}, err
		}
		return cloneDeal(d), nil
	}
	return SavedDeal{}, ErrNotFound
}

// DeleteDeal removes a saved deal by ID.
func (s *Store) DeleteDeal(id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.Deals {
		if s.state.Deals[i].ID == id {
			s.state.Deals = append(s.state.Deals[:i], s.state.Deals[i+1:]...)
			return s.persistLocked()
		}
	}
	return ErrNotFound
}

// PromoteDealToInventory creates a draft inventory item from a bought deal and links them.
func (s *Store) PromoteDealToInventory(dealID int64, buyPriceOverride *float64) (InventoryItem, SavedDeal, error) {
	if err := validateOptionalPrice("buy_price", buyPriceOverride); err != nil {
		return InventoryItem{}, SavedDeal{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	idx := -1
	for i := range s.state.Deals {
		if s.state.Deals[i].ID == dealID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return InventoryItem{}, SavedDeal{}, ErrNotFound
	}
	d := s.state.Deals[idx]
	now := time.Now().UTC()

	buyPrice := d.costBasis()
	if buyPriceOverride != nil {
		buyPrice = *buyPriceOverride
	}
	bp := round2(buyPrice)

	listPrice := bp
	if d.EstResalePrice != nil && *d.EstResalePrice > 0 {
		listPrice = round2(*d.EstResalePrice)
	}

	var photos []string
	if d.ImageURL != "" {
		photos = []string{d.ImageURL}
	}

	s.state.NextInvID++
	inv := InventoryItem{
		ID:                s.state.NextInvID,
		Title:             d.Title,
		Price:             listPrice,
		BuyPrice:          &bp,
		Currency:          normalizeCurrency(d.Currency),
		Brand:             d.Brand,
		Condition:         "very_good",
		Quantity:          1,
		QuantityAvailable: 1,
		Status:            "draft",
		Notes:             d.Notes,
		Market:            d.Market,
		Photos:            photos,
		CreatedAt:         now,
		UpdatedAt:         now,
	}
	s.state.Inventory = append(s.state.Inventory, inv)

	d.Status = "bought"
	d.InventoryID = inv.ID
	d.UpdatedAt = now
	s.state.Deals[idx] = d

	s.appendActivityLocked("deal_promoted", fmt.Sprintf("Promoted deal #%d to inventory #%d", d.ID, inv.ID), inv.Title)
	if err := s.persistLocked(); err != nil {
		return InventoryItem{}, SavedDeal{}, err
	}
	return cloneInventory(inv), cloneDeal(d), nil
}

// --- Inventory Management ---

// ListInventory returns inventory items ordered most-recently-updated first.
func (s *Store) ListInventory(status, query string) []InventoryItem {
	s.mu.RLock()
	defer s.mu.RUnlock()

	status = strings.ToLower(strings.TrimSpace(status))
	q := strings.ToLower(strings.TrimSpace(query))

	out := make([]InventoryItem, 0, len(s.state.Inventory))
	for _, it := range s.state.Inventory {
		if status == "needs_review" {
			if !it.NeedsReview {
				continue
			}
		} else if status != "" && it.Status != status {
			continue
		}
		if q != "" {
			haystack := strings.ToLower(it.Title + " " + it.Brand + " " + it.Category + " " + it.SKU + " " + it.Notes)
			if !strings.Contains(haystack, q) {
				continue
			}
		}
		out = append(out, cloneInventory(it))
	}
	slices.SortFunc(out, func(a, b InventoryItem) int {
		if b.UpdatedAt.After(a.UpdatedAt) {
			return 1
		}
		if a.UpdatedAt.After(b.UpdatedAt) {
			return -1
		}
		if b.ID > a.ID {
			return 1
		}
		if a.ID > b.ID {
			return -1
		}
		return 0
	})
	return out
}

// CreateInventory creates a new inventory item.
func (s *Store) CreateInventory(in InventoryItem) (InventoryItem, error) {
	title := strings.TrimSpace(in.Title)
	if title == "" {
		return InventoryItem{}, fmt.Errorf("title is required")
	}
	if err := validateOptionalPrice("price", &in.Price); err != nil {
		return InventoryItem{}, err
	}
	if err := validateOptionalPrice("buy_price", in.BuyPrice); err != nil {
		return InventoryItem{}, err
	}
	if err := validateOptionalPrice("auto_accept_min_price", in.AutoAcceptMinPrice); err != nil {
		return InventoryItem{}, err
	}

	qty := in.Quantity
	if qty <= 0 {
		qty = 1
	}
	avail := in.QuantityAvailable
	if avail <= 0 {
		avail = qty
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now().UTC()
	s.state.NextInvID++
	it := InventoryItem{
		ID:                 s.state.NextInvID,
		Title:              title,
		Description:        strings.TrimSpace(in.Description),
		Price:              round2(in.Price),
		BuyPrice:           cloneFloatPtrRound(in.BuyPrice),
		Currency:           normalizeCurrency(in.Currency),
		Brand:              strings.TrimSpace(in.Brand),
		Category:           strings.TrimSpace(in.Category),
		Condition:          strings.TrimSpace(in.Condition),
		Size:               strings.TrimSpace(in.Size),
		Color:              strings.TrimSpace(in.Color),
		SKU:                strings.TrimSpace(in.SKU),
		WeightG:            max(in.WeightG, 0),
		Quantity:           qty,
		QuantityAvailable:  avail,
		Status:             normalizeInventoryStatus(in.Status),
		NeedsReview:        in.NeedsReview,
		Notes:              strings.TrimSpace(in.Notes),
		VintedItemID:       strings.TrimSpace(in.VintedItemID),
		VintedURL:          strings.TrimSpace(in.VintedURL),
		Market:             strings.ToLower(strings.TrimSpace(in.Market)),
		Views:              max(in.Views, 0),
		Favourites:         max(in.Favourites, 0),
		Photos:             slices.Clone(in.Photos),
		AutoAcceptMinPrice: cloneFloatPtrRound(in.AutoAcceptMinPrice),
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	if it.Status == "active" {
		t := now
		if in.ListedAt != nil && in.ListedAt.Before(now) {
			t = in.ListedAt.UTC()
		}
		it.ListedAt = &t
	}
	s.state.Inventory = append(s.state.Inventory, it)
	s.appendActivityLocked("inventory_created", fmt.Sprintf("Added inventory #%d: %s", it.ID, it.Title), "")
	if err := s.persistLocked(); err != nil {
		return InventoryItem{}, err
	}
	return cloneInventory(it), nil
}

// InventoryPatch defines mutable fields on an inventory item.
type InventoryPatch struct {
	Title              *string  `json:"title,omitempty"`
	Description        *string  `json:"description,omitempty"`
	Price              *float64 `json:"price,omitempty"`
	BuyPrice           *float64 `json:"buy_price,omitempty"`
	ClearBuyPrice      bool     `json:"clear_buy_price,omitempty"`
	Currency           *string  `json:"currency,omitempty"`
	Brand              *string  `json:"brand,omitempty"`
	Category           *string  `json:"category,omitempty"`
	Condition          *string  `json:"condition,omitempty"`
	Size               *string  `json:"size,omitempty"`
	Color              *string  `json:"color,omitempty"`
	SKU                *string  `json:"sku,omitempty"`
	WeightG            *int     `json:"weight_g,omitempty"`
	Quantity           *int     `json:"quantity,omitempty"`
	QuantityAvailable  *int     `json:"quantity_available,omitempty"`
	Status             *string  `json:"status,omitempty"`
	NeedsReview        *bool    `json:"needs_review,omitempty"`
	Notes              *string  `json:"notes,omitempty"`
	VintedItemID       *string  `json:"vinted_item_id,omitempty"`
	VintedURL          *string  `json:"vinted_url,omitempty"`
	AutoAcceptMinPrice *float64 `json:"auto_accept_min_price,omitempty"`
}

// UpdateInventory updates an inventory item and recalculates profit on linked orders
// whenever buy_price changes (preserving the Sellaio profit-backfill behavior).
func (s *Store) UpdateInventory(id int64, patch InventoryPatch) (InventoryItem, error) {
	if err := validateOptionalPrice("price", patch.Price); err != nil {
		return InventoryItem{}, err
	}
	if err := validateOptionalPrice("buy_price", patch.BuyPrice); err != nil {
		return InventoryItem{}, err
	}
	if err := validateOptionalPrice("auto_accept_min_price", patch.AutoAcceptMinPrice); err != nil {
		return InventoryItem{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	for i := range s.state.Inventory {
		if s.state.Inventory[i].ID != id {
			continue
		}
		it := s.state.Inventory[i]
		if patch.Title != nil {
			t := strings.TrimSpace(*patch.Title)
			if t == "" {
				return InventoryItem{}, fmt.Errorf("title cannot be empty")
			}
			it.Title = t
		}
		if patch.Description != nil {
			it.Description = strings.TrimSpace(*patch.Description)
		}
		if patch.Price != nil {
			it.Price = round2(*patch.Price)
		}
		if patch.Currency != nil {
			it.Currency = normalizeCurrency(*patch.Currency)
		}
		if patch.Brand != nil {
			it.Brand = strings.TrimSpace(*patch.Brand)
		}
		if patch.Category != nil {
			it.Category = strings.TrimSpace(*patch.Category)
		}
		if patch.Condition != nil {
			it.Condition = strings.TrimSpace(*patch.Condition)
		}
		if patch.Size != nil {
			it.Size = strings.TrimSpace(*patch.Size)
		}
		if patch.Color != nil {
			it.Color = strings.TrimSpace(*patch.Color)
		}
		if patch.SKU != nil {
			it.SKU = strings.TrimSpace(*patch.SKU)
		}
		if patch.WeightG != nil && *patch.WeightG >= 0 {
			it.WeightG = *patch.WeightG
		}
		if patch.Quantity != nil && *patch.Quantity > 0 {
			it.Quantity = *patch.Quantity
		}
		if patch.QuantityAvailable != nil && *patch.QuantityAvailable >= 0 {
			it.QuantityAvailable = *patch.QuantityAvailable
		}
		if patch.Status != nil {
			it.Status = normalizeInventoryStatus(*patch.Status)
			if it.Status == "sold" && it.SoldAt == nil {
				now := time.Now().UTC()
				it.SoldAt = &now
			}
			if it.Status == "active" && it.ListedAt == nil {
				now := time.Now().UTC()
				it.ListedAt = &now
			}
		}
		if patch.Notes != nil {
			it.Notes = strings.TrimSpace(*patch.Notes)
		}
		if patch.VintedItemID != nil {
			it.VintedItemID = strings.TrimSpace(*patch.VintedItemID)
		}
		if patch.VintedURL != nil {
			it.VintedURL = strings.TrimSpace(*patch.VintedURL)
		}
		if patch.AutoAcceptMinPrice != nil {
			v := round2(*patch.AutoAcceptMinPrice)
			it.AutoAcceptMinPrice = &v
		}
		if patch.ClearBuyPrice {
			it.BuyPrice = nil
			for j := range s.state.Orders {
				ord := &s.state.Orders[j]
				if ord.InventoryItemID == it.ID || (it.VintedItemID != "" && ord.VintedItemID == it.VintedItemID) {
					ord.BuyPriceAtSale = nil
					recomputeOrderFinancials(ord)
					ord.UpdatedAt = time.Now().UTC()
				}
			}
		} else if patch.BuyPrice != nil {
			bp := round2(*patch.BuyPrice)
			it.BuyPrice = &bp
			if it.NeedsReview && patch.NeedsReview == nil {
				it.NeedsReview = false
			}
			// Recalculate profit on any orders linked to this inventory item.
			for j := range s.state.Orders {
				ord := &s.state.Orders[j]
				if ord.InventoryItemID == it.ID || (it.VintedItemID != "" && ord.VintedItemID == it.VintedItemID) {
					ord.InventoryItemID = it.ID
					bpCopy := bp
					ord.BuyPriceAtSale = &bpCopy
					recomputeOrderFinancials(ord)
					ord.UpdatedAt = time.Now().UTC()
				}
			}
		}
		if patch.NeedsReview != nil {
			it.NeedsReview = *patch.NeedsReview
		}

		it.UpdatedAt = time.Now().UTC()
		s.state.Inventory[i] = it
		if err := s.persistLocked(); err != nil {
			return InventoryItem{}, err
		}
		return cloneInventory(it), nil
	}
	return InventoryItem{}, ErrNotFound
}

// DeleteInventory deletes an inventory item by ID.
func (s *Store) DeleteInventory(id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.Inventory {
		if s.state.Inventory[i].ID == id {
			s.state.Inventory = append(s.state.Inventory[:i], s.state.Inventory[i+1:]...)
			return s.persistLocked()
		}
	}
	return ErrNotFound
}

// SyncWardrobe idempotently upserts Vinted wardrobe listings pushed from the Chrome extension,
// preserving existing buy_price, SKU, notes, and auto-accept thresholds.
func (s *Store) SyncWardrobe(items []WardrobeSyncItem) (SyncSummary, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now().UTC()
	var summary SyncSummary
	for _, incoming := range items {
		vid := strings.TrimSpace(incoming.VintedItemID)
		title := strings.TrimSpace(incoming.Title)
		if vid == "" || title == "" {
			continue
		}
		foundIdx := -1
		for i := range s.state.Inventory {
			if s.state.Inventory[i].VintedItemID == vid {
				foundIdx = i
				break
			}
		}
		status := normalizeInventoryStatus(incoming.Status)
		if incoming.Status == "" {
			status = "active"
		}
		if foundIdx >= 0 {
			it := s.state.Inventory[foundIdx]
			it.Title = title
			if incoming.Description != "" {
				it.Description = strings.TrimSpace(incoming.Description)
			}
			if isValidPrice(incoming.Price) {
				it.Price = round2(incoming.Price)
			}
			if incoming.Currency != "" {
				it.Currency = normalizeCurrency(incoming.Currency)
			}
			if incoming.Brand != "" {
				it.Brand = strings.TrimSpace(incoming.Brand)
			}
			if incoming.Category != "" {
				it.Category = strings.TrimSpace(incoming.Category)
			}
			if incoming.Condition != "" {
				it.Condition = strings.TrimSpace(incoming.Condition)
			}
			if incoming.Size != "" {
				it.Size = strings.TrimSpace(incoming.Size)
			}
			if incoming.Color != "" {
				it.Color = strings.TrimSpace(incoming.Color)
			}
			if incoming.VintedURL != "" {
				it.VintedURL = strings.TrimSpace(incoming.VintedURL)
			}
			if incoming.Market != "" {
				it.Market = strings.ToLower(strings.TrimSpace(incoming.Market))
			}
			it.Views = max(incoming.Views, 0)
			it.Favourites = max(incoming.Favourites, 0)
			if len(incoming.Photos) > 0 {
				it.Photos = slices.Clone(incoming.Photos)
			}
			if it.Status != "sold" {
				it.Status = status
			}
			it.UpdatedAt = now
			s.state.Inventory[foundIdx] = it
			summary.Updated++
		} else {
			s.state.NextInvID++
			t := now
			it := InventoryItem{
				ID:                s.state.NextInvID,
				Title:             title,
				Description:       strings.TrimSpace(incoming.Description),
				Price:             round2(sanitizePrice(incoming.Price)),
				Currency:          normalizeCurrency(incoming.Currency),
				Brand:             strings.TrimSpace(incoming.Brand),
				Category:          strings.TrimSpace(incoming.Category),
				Condition:         strings.TrimSpace(incoming.Condition),
				Size:              strings.TrimSpace(incoming.Size),
				Color:             strings.TrimSpace(incoming.Color),
				Quantity:          1,
				QuantityAvailable: 1,
				Status:            status,
				NeedsReview:       true, // Needs buy_price entry for profit tracking.
				VintedItemID:      vid,
				VintedURL:         strings.TrimSpace(incoming.VintedURL),
				Market:            strings.ToLower(strings.TrimSpace(incoming.Market)),
				Views:             max(incoming.Views, 0),
				Favourites:        max(incoming.Favourites, 0),
				Photos:            slices.Clone(incoming.Photos),
				ListedAt:          &t,
				CreatedAt:         now,
				UpdatedAt:         now,
			}
			s.state.Inventory = append(s.state.Inventory, it)
			summary.Created++
		}
	}
	summary.Total = summary.Created + summary.Updated
	if summary.Total > 0 {
		s.appendActivityLocked("wardrobe_sync",
			fmt.Sprintf("Synced %d Vinted listings (%d new, %d updated)", summary.Total, summary.Created, summary.Updated), "")
		if err := s.persistLocked(); err != nil {
			return SyncSummary{}, err
		}
	}
	return summary, nil
}

// --- Orders Management ---

// ListOrders returns orders ordered newest-first, optionally filtered by status.
func (s *Store) ListOrders(status string) []OrderRecord {
	s.mu.RLock()
	defer s.mu.RUnlock()

	status = strings.ToLower(strings.TrimSpace(status))
	out := make([]OrderRecord, 0, len(s.state.Orders))
	for _, ord := range s.state.Orders {
		if status != "" && ord.Status != status {
			continue
		}
		out = append(out, cloneOrder(ord))
	}
	slices.SortFunc(out, func(a, b OrderRecord) int {
		if b.CreatedAt.After(a.CreatedAt) {
			return 1
		}
		if a.CreatedAt.After(b.CreatedAt) {
			return -1
		}
		if b.ID > a.ID {
			return 1
		}
		if a.ID > b.ID {
			return -1
		}
		return 0
	})
	return out
}

// CreateOrder records a manual or synced order and computes net revenue & profit.
func (s *Store) CreateOrder(in OrderRecord) (OrderRecord, error) {
	title := strings.TrimSpace(in.ItemTitle)
	if title == "" {
		return OrderRecord{}, fmt.Errorf("item_title is required")
	}
	if err := validateOptionalPrice("sale_price", &in.SalePrice); err != nil {
		return OrderRecord{}, err
	}
	if err := validateOptionalPrice("shipping_cost", &in.ShippingCost); err != nil {
		return OrderRecord{}, err
	}
	if err := validateOptionalPrice("buy_price_at_sale", in.BuyPriceAtSale); err != nil {
		return OrderRecord{}, err
	}
	labelURL := strings.TrimSpace(in.LabelURL)
	if labelURL != "" && !vinted.IsTrustedLabelURL(labelURL) {
		return OrderRecord{}, fmt.Errorf("label_url must use HTTPS on a verified Vinted domain")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now().UTC()
	created := now
	if !in.CreatedAt.IsZero() {
		created = in.CreatedAt.UTC()
	}

	s.state.NextOrderID++
	ord := OrderRecord{
		ID:              s.state.NextOrderID,
		InventoryItemID: in.InventoryItemID,
		PlatformOrderID: strings.TrimSpace(in.PlatformOrderID),
		VintedItemID:    strings.TrimSpace(in.VintedItemID),
		ItemTitle:       title,
		ItemPhoto:       strings.TrimSpace(in.ItemPhoto),
		Market:          strings.ToLower(strings.TrimSpace(in.Market)),
		BuyerName:       strings.TrimSpace(in.BuyerName),
		BuyerUsername:   strings.TrimSpace(in.BuyerUsername),
		SalePrice:       round2(in.SalePrice),
		ShippingCost:    round2(in.ShippingCost),
		BuyPriceAtSale:  cloneFloatPtrRound(in.BuyPriceAtSale),
		Currency:        normalizeCurrency(in.Currency),
		Status:          normalizeOrderStatus(in.Status),
		TrackingNumber:  strings.TrimSpace(in.TrackingNumber),
		ShipmentID:      strings.TrimSpace(in.ShipmentID),
		LabelURL:        labelURL,
		CreatedAt:       created,
		UpdatedAt:       now,
	}

	// Link to matching inventory item to pull buy_price if unset.
	s.linkOrderToInventoryLocked(&ord, now, true)
	recomputeOrderFinancials(&ord)

	s.state.Orders = append(s.state.Orders, ord)
	s.appendActivityLocked("order_created", fmt.Sprintf("Recorded order #%d: %s", ord.ID, ord.ItemTitle),
		fmt.Sprintf("%.2f %s", ord.SalePrice, ord.Currency))
	if err := s.persistLocked(); err != nil {
		return OrderRecord{}, err
	}
	return cloneOrder(ord), nil
}

// OrderPatch defines mutable fields on an order.
type OrderPatch struct {
	Status              *string  `json:"status,omitempty"`
	TrackingNumber      *string  `json:"tracking_number,omitempty"`
	ShippingCost        *float64 `json:"shipping_cost,omitempty"`
	BuyPriceAtSale      *float64 `json:"buy_price_at_sale,omitempty"`
	ClearBuyPriceAtSale bool     `json:"clear_buy_price_at_sale,omitempty"`
	SalePrice           *float64 `json:"sale_price,omitempty"`
	ShipmentID          *string  `json:"shipment_id,omitempty"`
	LabelURL            *string  `json:"label_url,omitempty"`
}

// UpdateOrder updates an existing order and recalculates net revenue & profit.
func (s *Store) UpdateOrder(id int64, patch OrderPatch) (OrderRecord, error) {
	if err := validateOptionalPrice("shipping_cost", patch.ShippingCost); err != nil {
		return OrderRecord{}, err
	}
	if err := validateOptionalPrice("buy_price_at_sale", patch.BuyPriceAtSale); err != nil {
		return OrderRecord{}, err
	}
	if err := validateOptionalPrice("sale_price", patch.SalePrice); err != nil {
		return OrderRecord{}, err
	}
	if patch.LabelURL != nil {
		lbl := strings.TrimSpace(*patch.LabelURL)
		if lbl != "" && !vinted.IsTrustedLabelURL(lbl) {
			return OrderRecord{}, fmt.Errorf("label_url must use HTTPS on a verified Vinted domain")
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	for i := range s.state.Orders {
		if s.state.Orders[i].ID != id {
			continue
		}
		ord := s.state.Orders[i]
		now := time.Now().UTC()
		if patch.Status != nil {
			ord.Status = normalizeOrderStatus(*patch.Status)
			if ord.Status == "shipped" && ord.ShippedAt == nil {
				t := now
				ord.ShippedAt = &t
			} else if ord.Status == "delivered" && ord.DeliveredAt == nil {
				t := now
				ord.DeliveredAt = &t
			}
		}
		if patch.TrackingNumber != nil {
			ord.TrackingNumber = strings.TrimSpace(*patch.TrackingNumber)
		}
		if patch.ShippingCost != nil {
			ord.ShippingCost = round2(*patch.ShippingCost)
		}
		if patch.ClearBuyPriceAtSale {
			ord.BuyPriceAtSale = nil
		} else if patch.BuyPriceAtSale != nil {
			v := round2(*patch.BuyPriceAtSale)
			ord.BuyPriceAtSale = &v
		}
		if patch.SalePrice != nil {
			ord.SalePrice = round2(*patch.SalePrice)
		}
		if patch.ShipmentID != nil {
			ord.ShipmentID = strings.TrimSpace(*patch.ShipmentID)
		}
		if patch.LabelURL != nil {
			ord.LabelURL = strings.TrimSpace(*patch.LabelURL)
		}
		recomputeOrderFinancials(&ord)
		ord.UpdatedAt = now
		s.state.Orders[i] = ord
		if err := s.persistLocked(); err != nil {
			return OrderRecord{}, err
		}
		return cloneOrder(ord), nil
	}
	return OrderRecord{}, ErrNotFound
}

// DeleteOrder deletes an order by ID.
func (s *Store) DeleteOrder(id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.Orders {
		if s.state.Orders[i].ID == id {
			s.state.Orders = append(s.state.Orders[:i], s.state.Orders[i+1:]...)
			return s.persistLocked()
		}
	}
	return ErrNotFound
}

// SyncOrders idempotently upserts sold orders fetched via the Chrome extension,
// linking them to inventory items and backfilling profit from buy_price.
func (s *Store) SyncOrders(orders []OrderSyncItem) (SyncSummary, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now().UTC()
	var summary SyncSummary
	for _, incoming := range orders {
		oid := strings.TrimSpace(incoming.PlatformOrderID)
		title := strings.TrimSpace(incoming.ItemTitle)
		if oid == "" && title == "" {
			continue
		}
		if title == "" {
			title = "Order #" + oid
		}

		foundIdx := -1
		if oid != "" {
			for i := range s.state.Orders {
				if s.state.Orders[i].PlatformOrderID == oid {
					foundIdx = i
					break
				}
			}
		}

		if foundIdx >= 0 {
			ord := s.state.Orders[foundIdx]
			ord.ItemTitle = title
			if incoming.VintedItemID != "" {
				ord.VintedItemID = strings.TrimSpace(incoming.VintedItemID)
			}
			if incoming.ItemPhoto != "" {
				ord.ItemPhoto = strings.TrimSpace(incoming.ItemPhoto)
			}
			if incoming.BuyerName != "" {
				ord.BuyerName = strings.TrimSpace(incoming.BuyerName)
			}
			if incoming.BuyerUsername != "" {
				ord.BuyerUsername = strings.TrimSpace(incoming.BuyerUsername)
			}
			if isValidPrice(incoming.SalePrice) {
				ord.SalePrice = round2(incoming.SalePrice)
			}
			if incoming.ShippingCost > 0 && isValidPrice(incoming.ShippingCost) {
				ord.ShippingCost = round2(incoming.ShippingCost)
			}
			if incoming.Status != "" {
				ord.Status = normalizeOrderStatus(incoming.Status)
			}
			if incoming.TrackingNumber != "" {
				ord.TrackingNumber = strings.TrimSpace(incoming.TrackingNumber)
			}
			if incoming.ShipmentID != "" {
				ord.ShipmentID = strings.TrimSpace(incoming.ShipmentID)
			}
			if lbl := strings.TrimSpace(incoming.LabelURL); lbl != "" && vinted.IsTrustedLabelURL(lbl) {
				ord.LabelURL = lbl
			}
			s.linkOrderToInventoryLocked(&ord, now, ord.InventoryItemID == 0)
			recomputeOrderFinancials(&ord)
			ord.UpdatedAt = now
			s.state.Orders[foundIdx] = ord
			summary.Updated++
		} else {
			s.state.NextOrderID++
			created := now
			if incoming.CreatedAt != nil && !incoming.CreatedAt.IsZero() {
				created = incoming.CreatedAt.UTC()
			}
			trustedLabel := ""
			if lbl := strings.TrimSpace(incoming.LabelURL); lbl != "" && vinted.IsTrustedLabelURL(lbl) {
				trustedLabel = lbl
			}
			ord := OrderRecord{
				ID:              s.state.NextOrderID,
				PlatformOrderID: oid,
				VintedItemID:    strings.TrimSpace(incoming.VintedItemID),
				ItemTitle:       title,
				ItemPhoto:       strings.TrimSpace(incoming.ItemPhoto),
				Market:          strings.ToLower(strings.TrimSpace(incoming.Market)),
				BuyerName:       strings.TrimSpace(incoming.BuyerName),
				BuyerUsername:   strings.TrimSpace(incoming.BuyerUsername),
				SalePrice:       round2(sanitizePrice(incoming.SalePrice)),
				ShippingCost:    round2(sanitizePrice(incoming.ShippingCost)),
				Currency:        normalizeCurrency(incoming.Currency),
				Status:          normalizeOrderStatus(incoming.Status),
				TrackingNumber:  strings.TrimSpace(incoming.TrackingNumber),
				ShipmentID:      strings.TrimSpace(incoming.ShipmentID),
				LabelURL:        trustedLabel,
				CreatedAt:       created,
				UpdatedAt:       now,
			}
			s.linkOrderToInventoryLocked(&ord, now, true)
			recomputeOrderFinancials(&ord)
			s.state.Orders = append(s.state.Orders, ord)
			summary.Created++
		}
	}
	summary.Total = summary.Created + summary.Updated
	if summary.Total > 0 {
		s.appendActivityLocked("orders_sync",
			fmt.Sprintf("Synced %d Vinted orders (%d new, %d updated)", summary.Total, summary.Created, summary.Updated), "")
		if err := s.persistLocked(); err != nil {
			return SyncSummary{}, err
		}
	}
	return summary, nil
}

func (s *Store) linkOrderToInventoryLocked(ord *OrderRecord, now time.Time, decrementStock bool) {
	for i := range s.state.Inventory {
		it := &s.state.Inventory[i]
		matched := (ord.InventoryItemID > 0 && it.ID == ord.InventoryItemID) ||
			(ord.VintedItemID != "" && it.VintedItemID == ord.VintedItemID)
		if !matched {
			continue
		}
		ord.InventoryItemID = it.ID
		if ord.BuyPriceAtSale == nil && it.BuyPrice != nil {
			bp := *it.BuyPrice
			ord.BuyPriceAtSale = &bp
		}
		if decrementStock && ord.Status != "cancelled" && it.Status != "sold" {
			if it.QuantityAvailable > 0 {
				it.QuantityAvailable--
			}
			if it.QuantityAvailable <= 0 {
				it.Status = "sold"
				sp := ord.SalePrice
				it.SoldPrice = &sp
				t := ord.CreatedAt
				it.SoldAt = &t
			}
			it.UpdatedAt = now
		}
		break
	}
}

// --- Offer Settings ---

// OfferSettings returns the current offer rule configuration.
func (s *Store) OfferSettings() OfferSettings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cp := s.state.OfferSettings
	cp.MaxPrice = cloneFloatPtrRound(cp.MaxPrice)
	return cp
}

// UpdateOfferSettings validates and saves offer rule settings.
func (s *Store) UpdateOfferSettings(in OfferSettings) (OfferSettings, error) {
	if in.DiscountMin < 0 || in.DiscountMin > 90 || in.DiscountMax < 0 || in.DiscountMax > 90 {
		return OfferSettings{}, fmt.Errorf("discount_min and discount_max must be between 0 and 90")
	}
	if in.DiscountMin > in.DiscountMax {
		return OfferSettings{}, fmt.Errorf("discount_min cannot exceed discount_max")
	}
	if in.AutoAcceptMinPercent < 1 || in.AutoAcceptMinPercent > 100 {
		return OfferSettings{}, fmt.Errorf("auto_accept_min_percent must be between 1 and 100")
	}
	if err := validateOptionalPrice("max_price", in.MaxPrice); err != nil {
		return OfferSettings{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.OfferSettings = OfferSettings{
		DiscountMin:          round2(in.DiscountMin),
		DiscountMax:          round2(in.DiscountMax),
		MaxPrice:             cloneFloatPtrRound(in.MaxPrice),
		MinListingAgeDays:    max(in.MinListingAgeDays, 0),
		AutoAcceptEnabled:    in.AutoAcceptEnabled,
		AutoAcceptMinPercent: round2(in.AutoAcceptMinPercent),
		DefaultCurrency:      normalizeCurrency(in.DefaultCurrency),
	}
	if err := s.persistLocked(); err != nil {
		return OfferSettings{}, err
	}
	cp := s.state.OfferSettings
	cp.MaxPrice = cloneFloatPtrRound(cp.MaxPrice)
	return cp, nil
}

// --- Category Mappings ---

// ListCategories returns all Vinted category mappings sorted alphabetically.
func (s *Store) ListCategories() []CategoryMapping {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := slices.Clone(s.state.Categories)
	slices.SortFunc(out, func(a, b CategoryMapping) int {
		return strings.Compare(strings.ToLower(a.Normalized), strings.ToLower(b.Normalized))
	})
	return out
}

// UpsertCategory creates or updates a category mapping.
func (s *Store) UpsertCategory(m CategoryMapping) (CategoryMapping, error) {
	norm := strings.TrimSpace(m.Normalized)
	if norm == "" {
		return CategoryMapping{}, fmt.Errorf("normalized category name is required")
	}
	if m.CatalogID <= 0 {
		return CategoryMapping{}, fmt.Errorf("catalog_id must be a positive integer")
	}
	clean := CategoryMapping{
		Normalized: norm,
		CatalogID:  m.CatalogID,
		Path:       strings.TrimSpace(m.Path),
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.Categories {
		if strings.EqualFold(s.state.Categories[i].Normalized, norm) {
			s.state.Categories[i] = clean
			if err := s.persistLocked(); err != nil {
				return CategoryMapping{}, err
			}
			return clean, nil
		}
	}
	s.state.Categories = append(s.state.Categories, clean)
	if err := s.persistLocked(); err != nil {
		return CategoryMapping{}, err
	}
	return clean, nil
}

// DeleteCategory deletes a category mapping by normalized name.
func (s *Store) DeleteCategory(normalized string) error {
	norm := strings.TrimSpace(normalized)
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.Categories {
		if strings.EqualFold(s.state.Categories[i].Normalized, norm) {
			s.state.Categories = append(s.state.Categories[:i], s.state.Categories[i+1:]...)
			return s.persistLocked()
		}
	}
	return ErrNotFound
}

// --- Deferred Action Queue ---

// ListQueue returns queued actions (oldest pending first, or all filtered by status) and summary stats.
func (s *Store) ListQueue(status string) ([]ActionQueueItem, QueueStats) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	status = strings.ToLower(strings.TrimSpace(status))
	var stats QueueStats
	out := make([]ActionQueueItem, 0, len(s.state.ActionQueue))
	for _, q := range s.state.ActionQueue {
		stats.Total++
		switch q.Status {
		case QueueDraft:
			stats.Draft++
		case QueuePending:
			stats.Pending++
		case QueueCompleted:
			stats.Completed++
		case QueueFailed:
			stats.Failed++
		}
		if status == "" || q.Status == status {
			out = append(out, cloneQueueItem(q))
		}
	}
	return out, stats
}

// EnqueueAction adds an allowlisted user action to the deferred extension queue.
func (s *Store) EnqueueAction(action string, payload map[string]any) (ActionQueueItem, error) {
	act, err := allowedAction(action)
	if err != nil {
		return ActionQueueItem{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.enqueueLocked(act, payload, QueuePending, "")
}

// DraftAction adds an action that waits for the user's approval. A listing that already has
// the same action in the queue is not drafted twice.
func (s *Store) DraftAction(action, source string, payload map[string]any) (item ActionQueueItem, created bool, err error) {
	act, err := allowedAction(action)
	if err != nil {
		return ActionQueueItem{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	itemID, market := payloadText(payload, "item_id"), payloadText(payload, "market")
	oldest, open := -1, 0
	for i, q := range s.state.ActionQueue {
		sameItem := itemID != "" && q.Action == act && payloadText(q.Payload, "item_id") == itemID &&
			strings.EqualFold(payloadText(q.Payload, "market"), market)
		if sameItem && (q.Status == QueueDraft || source == SourceWatch) {
			return cloneQueueItem(q), false, nil
		}
		if q.Status == QueueDraft && q.Source == source {
			if open++; oldest < 0 {
				oldest = i
			}
		}
	}
	switch {
	case source == SourceWatch && open >= maxAutoDrafts:
		s.state.ActionQueue = slices.Delete(s.state.ActionQueue, oldest, oldest+1)
	case source != SourceWatch && open >= maxAgentDrafts:
		return ActionQueueItem{}, false, fmt.Errorf("%d drafts are already waiting for approval; review those first", open)
	}
	item, err = s.enqueueLocked(act, payload, QueueDraft, source)
	return item, err == nil, err
}

func allowedAction(action string) (string, error) {
	act := strings.ToLower(strings.TrimSpace(action))
	if !AllowedActionTypes[act] {
		return "", fmt.Errorf("unsupported or disallowed action %q", action)
	}
	return act, nil
}

func (s *Store) enqueueLocked(act string, payload map[string]any, status, source string) (ActionQueueItem, error) {
	if payload == nil {
		payload = map[string]any{}
	}
	s.state.NextQueueID++
	item := ActionQueueItem{
		ID:        s.state.NextQueueID,
		Action:    act,
		Payload:   cloneMap(payload),
		Status:    status,
		Source:    source,
		CreatedAt: time.Now().UTC(),
	}
	s.state.ActionQueue = append(s.state.ActionQueue, item)
	verb := "Queued"
	if status == QueueDraft {
		verb = "Drafted"
	}
	s.appendActivityLocked("queue_enqueued", fmt.Sprintf("%s action #%d: %s", verb, item.ID, item.Action), "")
	if err := s.persistLocked(); err != nil {
		return ActionQueueItem{}, err
	}
	return cloneQueueItem(item), nil
}

// payloadText reads a payload field as text, whether it was sent as a string or a number.
func payloadText(payload map[string]any, field string) string {
	switch v := payload[field].(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	default:
		return fmt.Sprint(v)
	}
}

func missingFields(q ActionQueueItem) []string {
	var missing []string
	for _, field := range requiredPayload[q.Action] {
		if payloadText(q.Payload, field) == "" {
			missing = append(missing, field)
		}
	}
	return missing
}

// UpdateQueueStatus updates a queued action's status (pending, completed, failed). Moving a
// draft to pending is the user's approval, and needs everything the action runs with.
func (s *Store) UpdateQueueStatus(id int64, status, errMsg string) (ActionQueueItem, error) {
	st := strings.ToLower(strings.TrimSpace(status))
	switch st {
	case QueuePending, QueueCompleted, QueueFailed:
	default:
		return ActionQueueItem{}, fmt.Errorf("invalid queue status %q", status)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	for i := range s.state.ActionQueue {
		if s.state.ActionQueue[i].ID != id {
			continue
		}
		q := s.state.ActionQueue[i]
		if q.Status == QueueDraft && st == QueuePending {
			if missing := missingFields(q); len(missing) > 0 {
				return ActionQueueItem{}, fmt.Errorf("this draft cannot run yet: it needs %s", strings.Join(missing, " and "))
			}
			s.appendActivityLocked("queue_approved", fmt.Sprintf("Approved action #%d: %s", q.ID, q.Action), "")
		}
		q.Status = st
		q.Error = strings.TrimSpace(errMsg)
		if st == "completed" {
			t := time.Now().UTC()
			q.CompletedAt = &t
			q.Error = ""
		} else if st == "failed" {
			q.RetryCount++
		}
		s.state.ActionQueue[i] = q
		if err := s.persistLocked(); err != nil {
			return ActionQueueItem{}, err
		}
		return cloneQueueItem(q), nil
	}
	return ActionQueueItem{}, ErrNotFound
}

// DeleteQueueItem removes an action from the queue.
func (s *Store) DeleteQueueItem(id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.state.ActionQueue {
		if s.state.ActionQueue[i].ID == id {
			s.state.ActionQueue = append(s.state.ActionQueue[:i], s.state.ActionQueue[i+1:]...)
			return s.persistLocked()
		}
	}
	return ErrNotFound
}

// --- Helpers ---

// costBasis is what the deal costs to buy: the user's own figure, else the total
// including Vinted's buyer protection fee, else the bare listed price.
func (d SavedDeal) costBasis() float64 {
	if d.TargetBuyPrice != nil && *d.TargetBuyPrice > 0 {
		return *d.TargetBuyPrice
	}
	if d.TotalPrice > 0 {
		return d.TotalPrice
	}
	return d.ListedPrice
}

func recomputeDealMetrics(d *SavedDeal) {
	if d.EstResalePrice == nil || *d.EstResalePrice <= 0 {
		d.EstProfit = nil
		d.EstROIPercent = nil
		return
	}
	cost := d.costBasis()
	if cost <= 0 {
		d.EstProfit = nil
		d.EstROIPercent = nil
		return
	}
	profit := round2(*d.EstResalePrice - cost)
	roi := round1((profit / cost) * 100)
	d.EstProfit = &profit
	d.EstROIPercent = &roi
}

func recomputeOrderFinancials(ord *OrderRecord) {
	ord.NetRevenue = round2(ord.SalePrice - ord.ShippingCost)
	if ord.BuyPriceAtSale != nil {
		p := round2(ord.NetRevenue - *ord.BuyPriceAtSale)
		ord.Profit = &p
	} else {
		ord.Profit = nil
	}
}

func isValidPrice(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v <= maxPriceValue
}

func sanitizePrice(v float64) float64 {
	if !isValidPrice(v) {
		return 0
	}
	return v
}

func repairNextIDs(st *persistedState) {
	for _, d := range st.Deals {
		if d.ID > st.NextDealID {
			st.NextDealID = d.ID
		}
	}
	for _, it := range st.Inventory {
		if it.ID > st.NextInvID {
			st.NextInvID = it.ID
		}
	}
	for _, ord := range st.Orders {
		if ord.ID > st.NextOrderID {
			st.NextOrderID = ord.ID
		}
	}
	for _, q := range st.ActionQueue {
		if q.ID > st.NextQueueID {
			st.NextQueueID = q.ID
		}
	}
	for _, a := range st.Activity {
		if a.ID > st.NextActID {
			st.NextActID = a.ID
		}
	}
}

func validateOptionalPrice(field string, v *float64) error {
	if v == nil {
		return nil
	}
	if !isValidPrice(*v) {
		return fmt.Errorf("%s must be between 0 and %.0f", field, maxPriceValue)
	}
	return nil
}

func normalizeCurrency(cur string) string {
	c := strings.ToUpper(strings.TrimSpace(cur))
	if c == "" {
		return "GBP"
	}
	return c
}

func normalizeDealStatus(st string) string {
	switch strings.ToLower(strings.TrimSpace(st)) {
	case "watching", "offered", "bought", "passed":
		return strings.ToLower(strings.TrimSpace(st))
	default:
		return "watching"
	}
}

func normalizeInventoryStatus(st string) string {
	switch strings.ToLower(strings.TrimSpace(st)) {
	case "draft", "active", "sold", "archived":
		return strings.ToLower(strings.TrimSpace(st))
	default:
		return "draft"
	}
}

func normalizeOrderStatus(st string) string {
	norm := strings.ToLower(strings.TrimSpace(st))
	switch norm {
	case "pending_shipment", "shipped", "delivered", "completed", "cancelled":
		return norm
	case "current", "new", "waiting", "in_progress", "waiting_for_shipment":
		return "pending_shipment"
	case "in_transit", "sent":
		return "shipped"
	case "done", "finished", "transaction completed":
		return "completed"
	case "canceled", "refunded":
		return "cancelled"
	default:
		switch {
		case strings.Contains(norm, "cancel") || strings.Contains(norm, "refund"):
			return "cancelled"
		case strings.Contains(norm, "complete"):
			return "completed"
		case strings.Contains(norm, "deliver"):
			return "delivered"
		case strings.Contains(norm, "ship") || strings.Contains(norm, "transit"):
			return "shipped"
		default:
			return "pending_shipment"
		}
	}
}

func defaultCategoryMappings() []CategoryMapping {
	return []CategoryMapping{
		{Normalized: "Men > All", CatalogID: 5, Path: "Men"},
		{Normalized: "Men > Outerwear & Jackets", CatalogID: 1206, Path: "Men > Clothing > Outerwear"},
		{Normalized: "Men > Hoodies & Sweatshirts", CatalogID: 79, Path: "Men > Clothing > Jumpers & sweaters"},
		{Normalized: "Men > Tops & T-shirts", CatalogID: 76, Path: "Men > Clothing > Tops & t-shirts"},
		{Normalized: "Men > Shoes & Trainers", CatalogID: 1231, Path: "Men > Shoes"},
		{Normalized: "Women > All", CatalogID: 1904, Path: "Women"},
		{Normalized: "Women > Dresses", CatalogID: 10, Path: "Women > Clothing > Dresses"},
		{Normalized: "Women > Outerwear", CatalogID: 1037, Path: "Women > Clothing > Outerwear"},
		{Normalized: "Women > Shoes", CatalogID: 16, Path: "Women > Shoes"},
		{Normalized: "Women > Bags", CatalogID: 19, Path: "Women > Bags"},
		{Normalized: "Electronics", CatalogID: 2994, Path: "Electronics"},
		{Normalized: "Video Games & Consoles", CatalogID: 3026, Path: "Electronics > Video games & consoles"},
	}
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func round1(v float64) float64 {
	return math.Round(v*10) / 10
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

func cloneFloatPtrRound(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := round2(*p)
	return &v
}

func cloneTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	cp := *t
	return &cp
}

func cloneDeal(d SavedDeal) SavedDeal {
	d.TargetBuyPrice = cloneFloatPtrRound(d.TargetBuyPrice)
	d.EstResalePrice = cloneFloatPtrRound(d.EstResalePrice)
	d.EstProfit = cloneFloatPtrRound(d.EstProfit)
	if d.EstROIPercent != nil {
		v := *d.EstROIPercent
		d.EstROIPercent = &v
	}
	return d
}

func cloneInventory(it InventoryItem) InventoryItem {
	it.BuyPrice = cloneFloatPtrRound(it.BuyPrice)
	it.AutoAcceptMinPrice = cloneFloatPtrRound(it.AutoAcceptMinPrice)
	it.SoldPrice = cloneFloatPtrRound(it.SoldPrice)
	it.ListedAt = cloneTimePtr(it.ListedAt)
	it.SoldAt = cloneTimePtr(it.SoldAt)
	it.Photos = slices.Clone(it.Photos)
	return it
}

func cloneOrder(o OrderRecord) OrderRecord {
	o.BuyPriceAtSale = cloneFloatPtrRound(o.BuyPriceAtSale)
	o.Profit = cloneFloatPtrRound(o.Profit)
	o.ShippedAt = cloneTimePtr(o.ShippedAt)
	o.DeliveredAt = cloneTimePtr(o.DeliveredAt)
	return o
}

func cloneExtensionSession(e ExtensionSession) ExtensionSession {
	e.ConnectedAt = cloneTimePtr(e.ConnectedAt)
	e.LastSeenAt = cloneTimePtr(e.LastSeenAt)
	return e
}

func cloneQueueItem(q ActionQueueItem) ActionQueueItem {
	if q.Status == QueueDraft {
		q.Missing = missingFields(q)
	}
	q.Payload = cloneMap(q.Payload)
	q.CompletedAt = cloneTimePtr(q.CompletedAt)
	return q
}

func cloneMap(src map[string]any) map[string]any {
	if src == nil {
		return nil
	}
	raw, err := json.Marshal(src)
	if err != nil {
		cp := make(map[string]any, len(src))
		for k, v := range src {
			cp[k] = v
		}
		return cp
	}
	var dst map[string]any
	if err := json.Unmarshal(raw, &dst); err != nil {
		return map[string]any{}
	}
	return dst
}
