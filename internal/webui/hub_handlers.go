package webui

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Wazza0/vinted-monitor/extension"
	"github.com/Wazza0/vinted-monitor/internal/config"
	"github.com/Wazza0/vinted-monitor/internal/hub"
	"github.com/Wazza0/vinted-monitor/internal/monitor"
	"github.com/Wazza0/vinted-monitor/internal/vinted"
)

func (s *Server) registerHubRoutes() {
	// Reference & Live Catalogue Search (proxyless edge/market engine)
	s.mux.HandleFunc("GET /api/reference", s.handleReference)
	s.mux.HandleFunc("GET /api/search", s.handleLiveSearch)
	s.mux.HandleFunc("GET /api/filters/search", s.handleFilterSearch)
	s.mux.HandleFunc("GET /api/catalogs", s.handleCatalogs)

	// Chrome Extension Bridge & Embedded Extension Download
	s.mux.HandleFunc("GET /api/ext/ping", s.handleExtPing)
	s.mux.HandleFunc("GET /api/ext/status", s.handleExtStatus)
	s.mux.HandleFunc("POST /api/ext/connect", s.handleExtConnect)
	s.mux.HandleFunc("POST /api/ext/disconnect", s.handleExtDisconnect)
	s.mux.HandleFunc("POST /api/ext/watch-url", s.handleExtWatchURL)
	s.mux.HandleFunc("GET /api/hub/ext/status", s.handleHubExtStatus)
	s.mux.HandleFunc("POST /api/hub/ext/disconnect", s.handleHubExtDisconnect)
	s.mux.HandleFunc("GET /api/extension/version", s.handleExtensionVersion)
	s.mux.HandleFunc("GET /api/extension/download", s.handleExtensionDownload)

	// Watchlist / Saved Deals
	s.mux.HandleFunc("GET /api/hub/deals", s.handleListDeals)
	s.mux.HandleFunc("POST /api/hub/deals", s.handleSaveDeal)
	s.mux.HandleFunc("PATCH /api/hub/deals/{id}", s.handleUpdateDeal)
	s.mux.HandleFunc("DELETE /api/hub/deals/{id}", s.handleDeleteDeal)
	s.mux.HandleFunc("POST /api/hub/deals/{id}/promote", s.handlePromoteDeal)

	// Inventory & Wardrobe Sync
	s.mux.HandleFunc("GET /api/hub/inventory", s.handleListInventory)
	s.mux.HandleFunc("POST /api/hub/inventory", s.handleCreateInventory)
	s.mux.HandleFunc("PATCH /api/hub/inventory/{id}", s.handleUpdateInventory)
	s.mux.HandleFunc("DELETE /api/hub/inventory/{id}", s.handleDeleteInventory)
	s.mux.HandleFunc("POST /api/hub/sync/wardrobe", s.handleSyncWardrobe)

	// Orders & Shipping
	s.mux.HandleFunc("GET /api/hub/orders", s.handleListOrders)
	s.mux.HandleFunc("POST /api/hub/orders", s.handleCreateOrder)
	s.mux.HandleFunc("PATCH /api/hub/orders/{id}", s.handleUpdateOrder)
	s.mux.HandleFunc("DELETE /api/hub/orders/{id}", s.handleDeleteOrder)
	s.mux.HandleFunc("POST /api/hub/sync/orders", s.handleSyncOrders)
	s.mux.HandleFunc("POST /api/hub/shipping/validate-label", s.handleValidateLabelURL)

	// Offer Settings, Calculator, & Auto-Accept Evaluator
	s.mux.HandleFunc("GET /api/hub/offers/settings", s.handleGetOfferSettings)
	s.mux.HandleFunc("PUT /api/hub/offers/settings", s.handlePutOfferSettings)
	s.mux.HandleFunc("POST /api/hub/offers/calculate", s.handleCalculateOffer)
	s.mux.HandleFunc("POST /api/hub/offers/evaluate", s.handleEvaluateOffer)

	// Category Mappings
	s.mux.HandleFunc("GET /api/hub/categories", s.handleListCategories)
	s.mux.HandleFunc("POST /api/hub/categories", s.handleUpsertCategory)
	s.mux.HandleFunc("DELETE /api/hub/categories", s.handleDeleteCategory)
	s.mux.HandleFunc("DELETE /api/hub/categories/{normalized}", s.handleDeleteCategory)

	// Deferred User-Approved Extension Action Queue
	s.mux.HandleFunc("GET /api/hub/queue", s.handleListQueue)
	s.mux.HandleFunc("POST /api/hub/queue", s.handleEnqueueAction)
	s.mux.HandleFunc("PATCH /api/hub/queue/{id}", s.handleUpdateQueueStatus)
	s.mux.HandleFunc("DELETE /api/hub/queue/{id}", s.handleDeleteQueueItem)

	// Unified Analytics & Activity Log
	s.mux.HandleFunc("GET /api/hub/analytics", s.handleHubAnalytics)
	s.mux.HandleFunc("GET /api/hub/activity", s.handleHubActivity)

	// Spreadsheet Exports & Full Backup
	s.mux.HandleFunc("GET /api/hub/export/{file}", s.handleExportCSV)
	s.mux.HandleFunc("GET /api/hub/backup", s.handleBackup)
}

// --- Reference & Live Catalogue Search ---

func (s *Server) handleReference(w http.ResponseWriter, r *http.Request) {
	extInfo, _ := extension.Info()
	writeJSON(w, http.StatusOK, map[string]any{
		"conditions": vinted.ConditionOptions,
		"colors":     vinted.ColorOptions,
		"codes": map[int]string{
			vinted.CodeSuccess:      "success",
			vinted.CodeInvalidToken: "invalid_or_expired_token",
			vinted.CodeNotFound:     "not_found",
			vinted.CodeAccessDenied: "access_denied",
		},
		"api_reference": vinted.APIReference(),
		"categories":    s.hub.ListCategories(),
		"extension":     extInfo,
	})
}

type liveSearchItem struct {
	ItemID         int64  `json:"item_id"`
	Title          string `json:"title"`
	Price          string `json:"price"`
	TotalPrice     string `json:"total_price,omitempty"`
	Currency       string `json:"currency"`
	Brand          string `json:"brand,omitempty"`
	Details        string `json:"details,omitempty"`
	Size           string `json:"size,omitempty"`
	Condition      string `json:"condition,omitempty"`
	Seller         string `json:"seller,omitempty"`
	SellerID       int64  `json:"seller_id,omitempty"`
	Business       bool   `json:"business,omitempty"`
	ServiceFee     string `json:"service_fee,omitempty"`
	PhotoCount     int    `json:"photo_count,omitempty"`
	Promoted       bool   `json:"promoted"`
	ViewCount      int    `json:"view_count"`
	FavouriteCount int    `json:"favourite_count"`
	URL            string `json:"url"`
	ImageURL       string `json:"image_url,omitempty"`
}

func (s *Server) handleLiveSearch(w http.ResponseWriter, r *http.Request) {
	if s.searcher == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "catalogue search client unavailable")
		return
	}

	q := r.URL.Query()
	marketCode := strings.TrimSpace(q.Get("market"))
	if marketCode == "" {
		marketCode = "uk"
	}

	params := vinted.SearchParams{
		SearchText: strings.TrimSpace(firstQueryVal(q.Get("q"), q.Get("search_text"))),
		Currency:   strings.TrimSpace(q.Get("currency")),
		Order:      strings.TrimSpace(q.Get("order")),
		Page:       parsePositiveInt(q.Get("page"), 1),
		PerPage:    parsePositiveInt(q.Get("per_page"), 24),
	}

	if raw := strings.TrimSpace(q.Get("price_from")); raw != "" {
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			writeJSONError(w, http.StatusBadRequest, "price_from must be a non-negative finite number")
			return
		}
		params.PriceFrom = &v
	}
	if raw := strings.TrimSpace(q.Get("price_to")); raw != "" {
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			writeJSONError(w, http.StatusBadRequest, "price_to must be a non-negative finite number")
			return
		}
		params.PriceTo = &v
	}
	if params.PriceFrom != nil && params.PriceTo != nil && *params.PriceFrom > *params.PriceTo {
		writeJSONError(w, http.StatusBadRequest, "price_from cannot exceed price_to")
		return
	}

	attrs := make(map[string][]int)
	for paramName, attrKey := range map[string]string{
		"brand_ids":    "brand",
		"catalog_ids":  "catalog",
		"size_ids":     "size",
		"status_ids":   "status",
		"color_ids":    "color",
		"material_ids": "material",
	} {
		if raw := strings.TrimSpace(q.Get(paramName)); raw != "" {
			ids, err := parseCSVPositiveInts(raw)
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("invalid %s: %v", paramName, err))
				return
			}
			if len(ids) > 0 {
				attrs[attrKey] = ids
			}
		}
	}
	if len(attrs) > 0 {
		params.AttributeIDs = attrs
	}

	res, err := s.searcher.SearchCatalog(r.Context(), marketCode, params.Encode())
	if err != nil {
		writeSearchError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"market":         res.Market.Code,
		"domain":         res.Market.Domain,
		"endpoint":       res.Endpoint,
		"latency_ms":     res.Metrics.Latency.Milliseconds(),
		"response_bytes": res.Metrics.ResponseBytes,
		"pagination":     res.Response.Pagination,
		"price_comps":    vinted.ComputePriceComps(res.Response.Items),
		"items":          toLiveSearchItems(res.Response.Items, res.Market.WebBaseURL()),
	})
}

func toLiveSearchItems(in []vinted.Item, webBase string) []liveSearchItem {
	items := make([]liveSearchItem, 0, len(in))
	for _, it := range in {
		size, condition := it.SizeAndCondition()
		items = append(items, liveSearchItem{
			ItemID:         it.ID,
			Title:          it.Title,
			Price:          it.Price.Amount,
			TotalPrice:     it.TotalItemPrice.Amount,
			Currency:       it.Price.CurrencyCode,
			Brand:          it.ItemBox.FirstLine,
			Details:        it.Details(),
			Seller:         it.User.Login,
			SellerID:       it.User.ID,
			Size:           size,
			Condition:      condition,
			Business:       it.User.Business,
			ServiceFee:     it.ServiceFee.Amount,
			PhotoCount:     len(it.Photos),
			Promoted:       it.Promoted,
			ViewCount:      it.ViewCount,
			FavouriteCount: it.FavouriteCount,
			URL:            it.AbsoluteURL(webBase),
			ImageURL:       it.ImageURL(),
		})
	}
	return items
}

func writeSearchError(w http.ResponseWriter, err error) {
	var chErr *vinted.ChallengeError
	var apiErr *vinted.APIError
	var cooling *vinted.CoolingDownError
	switch {
	case errors.As(err, &cooling):
		// The connection is resting after a block, so nothing was sent.
		wait := max(int(math.Ceil(time.Until(cooling.Until).Seconds())), 1)
		w.Header().Set("Retry-After", strconv.Itoa(wait))
		status := http.StatusServiceUnavailable
		if cooling.Kind == vinted.BlockRateLimit {
			status = http.StatusTooManyRequests
		}
		writeJSONError(w, status, cooling.Error())
	case errors.Is(err, monitor.ErrInvalidLookup):
		writeJSONError(w, http.StatusBadRequest, err.Error())
	case errors.As(err, &chErr):
		writeJSONError(w, http.StatusServiceUnavailable, chErr.Error())
	case errors.As(err, &apiErr):
		status := http.StatusBadGateway
		if apiErr.StatusCode == http.StatusTooManyRequests {
			status = http.StatusTooManyRequests
		}
		writeJSONError(w, status, apiErr.Error())
	case strings.Contains(err.Error(), "unknown Vinted market"):
		writeJSONError(w, http.StatusBadRequest, err.Error())
	default:
		writeJSONError(w, http.StatusBadGateway, err.Error())
	}
}

// --- Chrome Extension Bridge & Embedded Download ---

func (s *Server) checkExtSecret(w http.ResponseWriter, r *http.Request) bool {
	if s.extSecret == "" {
		return true
	}
	provided := strings.TrimSpace(r.Header.Get("X-Extension-Secret"))
	if subtle.ConstantTimeCompare([]byte(provided), []byte(s.extSecret)) != 1 {
		writeJSONError(w, http.StatusForbidden, "invalid extension secret")
		return false
	}
	return true
}

func (s *Server) handleExtPing(w http.ResponseWriter, r *http.Request) {
	if !s.checkExtSecret(w, r) {
		return
	}
	info, _ := extension.Info()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                true,
		"hub":               "vinted-monitor",
		"extension_version": info.Version,
	})
}

func (s *Server) writeExtStatusJSON(w http.ResponseWriter) {
	info, _ := extension.Info()
	_, queueStats := s.hub.ListQueue("")
	writeJSON(w, http.StatusOK, map[string]any{
		"session":        s.hub.ExtensionStatus(),
		"latest_version": info.Version,
		"markets_count":  info.MarketsCount,
		"queue_stats":    queueStats,
	})
}

func (s *Server) handleExtStatus(w http.ResponseWriter, r *http.Request) {
	if !s.checkExtSecret(w, r) {
		return
	}
	s.writeExtStatusJSON(w)
}

func (s *Server) handleHubExtStatus(w http.ResponseWriter, r *http.Request) {
	s.writeExtStatusJSON(w)
}

func (s *Server) handleExtConnect(w http.ResponseWriter, r *http.Request) {
	if !s.checkExtSecret(w, r) {
		return
	}
	var req hub.ExtensionSession
	if !decodeJSONBody(w, r, &req) {
		return
	}
	sess, err := s.hub.ConnectExtension(req)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("save extension session: %v", err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "session": sess})
}

func (s *Server) handleExtDisconnect(w http.ResponseWriter, r *http.Request) {
	if !s.checkExtSecret(w, r) {
		return
	}
	s.handleHubExtDisconnect(w, r)
}

func (s *Server) handleHubExtDisconnect(w http.ResponseWriter, r *http.Request) {
	sess, err := s.hub.DisconnectExtension()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("disconnect extension: %v", err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "session": sess})
}

// handleExtWatchURL parses a Vinted catalog URL from the extension popup and adds it
// as an active watch (deduping if an identical FeedKey already exists).
func (s *Server) handleExtWatchURL(w http.ResponseWriter, r *http.Request) {
	if !s.checkExtSecret(w, r) {
		return
	}
	var req struct {
		URL  string `json:"url"`
		Name string `json:"name,omitempty"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}

	watch, err := config.ParseCatalogURL(req.URL)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if customName := strings.TrimSpace(req.Name); customName != "" {
		watch.Name = customName
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	s.cfgMu.RLock()
	prevCfg := s.cfg.Clone()
	s.cfgMu.RUnlock()

	// Avoid creating duplicate watches for semantically identical active watch filters.
	// Note: a broad watch with local brand/keyword/price filters is NOT equivalent to an
	// unfiltered catalog URL import, and per_page differences do not create distinct watches.
	existingNames := make(map[string]struct{}, len(prevCfg.Watches))
	for _, existing := range prevCfg.Watches {
		existingNames[existing.Name] = struct{}{}
		if existing.IsEnabled() && watchesSemanticallyEquivalent(existing, watch) {
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":      true,
				"created": false,
				"watch":   existing,
			})
			return
		}
	}

	baseName := watch.Name
	for suffix := 2; ; suffix++ {
		if _, dup := existingNames[watch.Name]; !dup {
			break
		}
		watch.Name = fmt.Sprintf("%s-%d", baseName, suffix)
	}

	nextCfg := prevCfg.Clone()
	nextCfg.Watches = append(nextCfg.Watches, watch)
	nextCfg.ApplyDefaults()
	if err := nextCfg.Validate(); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := monitor.BuildFeeds(nextCfg.Watches); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.runner != nil {
		if err := s.runner.ReloadWatches(nextCfg.Watches); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if s.configPath != "" {
		if err := saveConfigAtomic(s.configPath, nextCfg); err != nil {
			if s.runner != nil {
				_ = s.runner.ReloadWatches(prevCfg.Watches)
			}
			writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("persist config: %v", err))
			return
		}
	}

	s.cfgMu.Lock()
	s.cfg = nextCfg
	s.cfgMu.Unlock()

	s.hub.LogActivity("watch_imported", fmt.Sprintf("Added watch %q from browser extension", watch.Name), req.URL)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"created": true,
		"watch":   watch,
	})
}

func (s *Server) handleExtensionVersion(w http.ResponseWriter, r *http.Request) {
	info, err := extension.Info()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"name":             info.Name,
		"version":          info.Version,
		"description":      info.Description,
		"manifest_version": info.ManifestVersion,
		"markets_count":    info.MarketsCount,
		"download_url":     "/api/extension/download",
	})
}

func (s *Server) handleExtensionDownload(w http.ResponseWriter, r *http.Request) {
	archive, err := extension.BuildZip()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("build extension archive: %v", err))
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="vinted-monitor-extension.zip"`)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(archive)
}

// --- Saved Deals / Watchlist ---

func (s *Server) handleListDeals(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	deals := s.hub.ListDeals(q.Get("status"), q.Get("market"))
	writeJSON(w, http.StatusOK, map[string]any{"deals": deals, "total": len(deals)})
}

func (s *Server) handleSaveDeal(w http.ResponseWriter, r *http.Request) {
	var req hub.SavedDeal
	if !decodeJSONBody(w, r, &req) {
		return
	}
	deal, err := s.hub.SaveDeal(req)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, deal)
}

func (s *Server) handleUpdateDeal(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r.PathValue("id"))
	if !ok {
		return
	}
	var patch hub.DealPatch
	if !decodeJSONBody(w, r, &patch) {
		return
	}
	deal, err := s.hub.UpdateDeal(id, patch)
	if err != nil {
		writeHubErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, deal)
}

func (s *Server) handleDeleteDeal(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r.PathValue("id"))
	if !ok {
		return
	}
	if err := s.hub.DeleteDeal(id); err != nil {
		writeHubErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handlePromoteDeal(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r.PathValue("id"))
	if !ok {
		return
	}
	var req struct {
		BuyPrice *float64 `json:"buy_price,omitempty"`
	}
	if r.ContentLength != 0 {
		if !decodeJSONBody(w, r, &req) {
			return
		}
	}
	inv, deal, err := s.hub.PromoteDealToInventory(id, req.BuyPrice)
	if err != nil {
		writeHubErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"ok":        true,
		"inventory": inv,
		"deal":      deal,
	})
}

// --- Inventory & Wardrobe Sync ---

func (s *Server) handleListInventory(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	items := s.hub.ListInventory(q.Get("status"), firstQueryVal(q.Get("q"), q.Get("search")))
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

func (s *Server) handleCreateInventory(w http.ResponseWriter, r *http.Request) {
	var req hub.InventoryItem
	if !decodeJSONBody(w, r, &req) {
		return
	}
	item, err := s.hub.CreateInventory(req)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, item)
}

func (s *Server) handleUpdateInventory(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r.PathValue("id"))
	if !ok {
		return
	}
	var patch hub.InventoryPatch
	if !decodeJSONBody(w, r, &patch) {
		return
	}
	item, err := s.hub.UpdateInventory(id, patch)
	if err != nil {
		writeHubErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) handleDeleteInventory(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r.PathValue("id"))
	if !ok {
		return
	}
	if err := s.hub.DeleteInventory(id); err != nil {
		writeHubErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleSyncWardrobe(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Items []hub.WardrobeSyncItem `json:"items"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	summary, err := s.hub.SyncWardrobe(req.Items)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "summary": summary})
}

// --- Orders & Shipping ---

func (s *Server) handleListOrders(w http.ResponseWriter, r *http.Request) {
	orders := s.hub.ListOrders(r.URL.Query().Get("status"))
	writeJSON(w, http.StatusOK, map[string]any{"orders": orders, "total": len(orders)})
}

func (s *Server) handleCreateOrder(w http.ResponseWriter, r *http.Request) {
	var req hub.OrderRecord
	if !decodeJSONBody(w, r, &req) {
		return
	}
	ord, err := s.hub.CreateOrder(req)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, ord)
}

func (s *Server) handleUpdateOrder(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r.PathValue("id"))
	if !ok {
		return
	}
	var patch hub.OrderPatch
	if !decodeJSONBody(w, r, &patch) {
		return
	}
	ord, err := s.hub.UpdateOrder(id, patch)
	if err != nil {
		writeHubErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ord)
}

func (s *Server) handleDeleteOrder(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r.PathValue("id"))
	if !ok {
		return
	}
	if err := s.hub.DeleteOrder(id); err != nil {
		writeHubErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleSyncOrders(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Orders []hub.OrderSyncItem `json:"orders"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	summary, err := s.hub.SyncOrders(req.Orders)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "summary": summary})
}

func (s *Server) handleValidateLabelURL(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL string `json:"url"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	trusted := vinted.IsTrustedLabelURL(req.URL)
	if !trusted {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"trusted": false,
			"error":   "label URL must use HTTPS on a verified Vinted domain",
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"trusted": true,
		"url":     strings.TrimSpace(req.URL),
	})
}

// --- Offer Rules & Calculator ---

func (s *Server) handleGetOfferSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.hub.OfferSettings())
}

func (s *Server) handlePutOfferSettings(w http.ResponseWriter, r *http.Request) {
	var req hub.OfferSettings
	if !decodeJSONBody(w, r, &req) {
		return
	}
	updated, err := s.hub.UpdateOfferSettings(req)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) handleCalculateOffer(w http.ResponseWriter, r *http.Request) {
	var req hub.OfferCalculationRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	res, err := hub.CalculateOffer(req, s.hub.OfferSettings())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleEvaluateOffer(w http.ResponseWriter, r *http.Request) {
	var req hub.OfferEvaluationRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	res, err := hub.EvaluateIncomingOffer(req, s.hub.OfferSettings())
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// --- Categories ---

func (s *Server) handleListCategories(w http.ResponseWriter, r *http.Request) {
	cats := s.hub.ListCategories()
	writeJSON(w, http.StatusOK, map[string]any{"categories": cats, "total": len(cats)})
}

func (s *Server) handleUpsertCategory(w http.ResponseWriter, r *http.Request) {
	var req hub.CategoryMapping
	if !decodeJSONBody(w, r, &req) {
		return
	}
	cat, err := s.hub.UpsertCategory(req)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, cat)
}

func (s *Server) handleDeleteCategory(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PathValue("normalized"))
	if name == "" {
		name = strings.TrimSpace(r.URL.Query().Get("normalized"))
	}
	if name == "" {
		writeJSONError(w, http.StatusBadRequest, "normalized category name is required")
		return
	}
	if err := s.hub.DeleteCategory(name); err != nil {
		writeHubErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// --- Deferred Extension Action Queue ---

func (s *Server) handleListQueue(w http.ResponseWriter, r *http.Request) {
	items, stats := s.hub.ListQueue(r.URL.Query().Get("status"))
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "stats": stats})
}

func (s *Server) handleEnqueueAction(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Action  string         `json:"action"`
		Payload map[string]any `json:"payload"`
		// Draft holds the action back until the user approves it.
		Draft bool `json:"draft"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	if req.Draft {
		item, created, err := s.hub.DraftAction(req.Action, hub.SourceAgent, req.Payload)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		status := http.StatusCreated
		if !created {
			status = http.StatusOK
		}
		writeJSON(w, status, item)
		return
	}
	item, err := s.hub.EnqueueAction(req.Action, req.Payload)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, item)
}

func (s *Server) handleUpdateQueueStatus(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r.PathValue("id"))
	if !ok {
		return
	}
	var req struct {
		Status string `json:"status"`
		Error  string `json:"error,omitempty"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	item, err := s.hub.UpdateQueueStatus(id, req.Status, req.Error)
	if err != nil {
		writeHubErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) handleDeleteQueueItem(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r.PathValue("id"))
	if !ok {
		return
	}
	if err := s.hub.DeleteQueueItem(id); err != nil {
		writeHubErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// --- Analytics & Activity ---

func (s *Server) handleHubAnalytics(w http.ResponseWriter, r *http.Request) {
	days := parsePositiveInt(r.URL.Query().Get("days"), 30)
	report := s.hub.ComputeAnalytics(days)

	// Add live monitor match breakdown by watch & market from History.
	recent := s.history.List(0, "", "")
	byWatch := make(map[string]int)
	byMarket := make(map[string]int)
	for _, rec := range recent {
		byWatch[rec.Watch]++
		byMarket[strings.ToUpper(rec.Market)]++
	}

	var feeds []monitor.FeedStatus
	if s.runner != nil {
		feeds = s.runner.Status()
	}
	var avgLatencyMS int64
	var totalPolls, totalCatchup int64
	for _, f := range feeds {
		avgLatencyMS += f.AvgLatencyMS
		totalPolls += f.PollCount
		totalCatchup += f.CatchupPagesTotal
	}
	if len(feeds) > 0 {
		avgLatencyMS /= int64(len(feeds))
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"seller": report,
		"monitor": map[string]any{
			"total_matches":       s.history.Total(),
			"buffered_matches":    len(recent),
			"active_feeds":        len(feeds),
			"avg_latency_ms":      avgLatencyMS,
			"total_polls":         totalPolls,
			"catchup_pages_total": totalCatchup,
			"matches_by_watch":    byWatch,
			"matches_by_market":   byMarket,
		},
	})
}

func (s *Server) handleHubActivity(w http.ResponseWriter, r *http.Request) {
	limit := parsePositiveInt(r.URL.Query().Get("limit"), 100)
	entries := s.hub.ListActivity(limit)
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries, "total": len(entries)})
}

// --- Helpers ---

func parsePathID(w http.ResponseWriter, raw string) (int64, bool) {
	id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || id <= 0 {
		writeJSONError(w, http.StatusBadRequest, "id must be a positive integer")
		return 0, false
	}
	return id, true
}

func writeHubErr(w http.ResponseWriter, err error) {
	if errors.Is(err, hub.ErrNotFound) {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSONError(w, http.StatusBadRequest, err.Error())
}

func firstQueryVal(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func parsePositiveInt(raw string, fallback int) int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}

func parseCSVPositiveInts(raw string) ([]int, error) {
	parts := strings.Split(raw, ",")
	out := make([]int, 0, len(parts))
	for _, part := range parts {
		tok := strings.TrimSpace(part)
		if tok == "" {
			continue
		}
		n, err := strconv.Atoi(tok)
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("expected positive integer, got %q", tok)
		}
		out = append(out, n)
	}
	return out, nil
}

func watchesSemanticallyEquivalent(existing, imported config.WatchConfig) bool {
	if !strings.EqualFold(existing.Market, imported.Market) {
		return false
	}
	eMode := existing.Mode
	if eMode == "" {
		eMode = config.ModeBroad
	}
	iMode := imported.Mode
	if iMode == "" {
		iMode = config.ModeBroad
	}
	if eMode != iMode {
		return false
	}
	// Imported URLs carry no local filters; an existing watch with local filters
	// narrows the result set and is not equivalent.
	if len(existing.Brands) > 0 || len(existing.IncludeAll) > 0 || len(existing.IncludeAny) > 0 ||
		len(existing.Exclude) > 0 || existing.MinPrice != nil || existing.MaxPrice != nil ||
		strings.TrimSpace(existing.Currency) != "" || existing.ExcludePromoted {
		return false
	}
	switch iMode {
	case config.ModeBroad:
		return true
	case config.ModeSeller:
		return existing.SellerID == imported.SellerID
	}
	// Compare query filters independently of PerPage.
	a := existing
	b := imported
	a.PerPage = config.DefaultPerPage
	b.PerPage = config.DefaultPerPage
	return a.EncodeQuery() == b.EncodeQuery()
}
