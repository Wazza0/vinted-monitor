package webui

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Wazza0/vinted-monitor/internal/config"
	"github.com/Wazza0/vinted-monitor/internal/matcher"
	"github.com/Wazza0/vinted-monitor/internal/monitor"
	"github.com/Wazza0/vinted-monitor/internal/vinted"
)

const maxPreviewItems = 24

// handlePreviewWatch runs an unsaved watch once against the newest live listings, so
// filters can be tuned before they are saved. It changes no configuration.
func (s *Server) handlePreviewWatch(w http.ResponseWriter, r *http.Request) {
	if s.searcher == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "catalogue search client unavailable")
		return
	}
	var req struct {
		Watch config.WatchConfig `json:"watch"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}

	watch := req.Watch
	if strings.TrimSpace(watch.Name) == "" {
		watch.Name = "preview"
	}
	watch.Notifiers = nil // Previews never alert, so notifier names need not resolve.
	draft := &config.Config{Watches: []config.WatchConfig{watch}}
	draft.ApplyDefaults()
	if err := draft.Validate(); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	watch = draft.Watches[0]

	var res *monitor.SearchResult
	var err error
	if watch.Mode == config.ModeSeller {
		sellers, ok := s.searcher.(SellerSearcher)
		if !ok {
			writeJSONError(w, http.StatusServiceUnavailable, "seller previews are unavailable")
			return
		}
		res, err = sellers.SearchSeller(r.Context(), watch.Market, watch.SellerID, watch.PerPage)
	} else {
		res, err = s.searcher.SearchCatalog(r.Context(), watch.Market, watch.EncodeQuery())
	}
	if err != nil {
		writeSearchError(w, err)
		return
	}

	s.cfgMu.RLock()
	mute := matcher.NewMuteList(s.cfg.Mute)
	s.cfgMu.RUnlock()

	rule := matcher.NewRule(watch)
	matched := make([]vinted.Item, 0, len(res.Response.Items))
	muted := 0
	for _, it := range res.Response.Items {
		if !rule.Match(it) {
			continue
		}
		if mute.Match(it) {
			muted++
			continue
		}
		matched = append(matched, it)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"market":      res.Market.Code,
		"fetched":     len(res.Response.Items),
		"matched":     len(matched),
		"muted":       muted,
		"latency_ms":  res.Metrics.Latency.Milliseconds(),
		"price_comps": vinted.ComputePriceComps(matched),
		"items":       toLiveSearchItems(matched[:min(len(matched), maxPreviewItems)], res.Market.WebBaseURL()),
	})
}

// handlePutMute replaces the global seller/keyword mute list and applies it live.
func (s *Server) handlePutMute(w http.ResponseWriter, r *http.Request) {
	var req config.MuteConfig
	if !decodeJSONBody(w, r, &req) {
		return
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	s.cfgMu.RLock()
	nextCfg := s.cfg.Clone()
	s.cfgMu.RUnlock()

	nextCfg.Mute = req.Normalize()
	if err := nextCfg.Validate(); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if s.configPath != "" {
		if err := saveConfigAtomic(s.configPath, nextCfg); err != nil {
			writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("persist config: %v", err))
			return
		}
	}
	if mc, ok := s.runner.(MuteController); ok {
		mc.ReloadMute(nextCfg.Mute)
	}

	s.cfgMu.Lock()
	s.cfg = nextCfg
	s.cfgMu.Unlock()

	writeJSON(w, http.StatusOK, buildSanitizedConfig(nextCfg))
}

// handleExportCSV serves /api/hub/export/{deals,inventory,orders}.csv.
func (s *Server) handleExportCSV(w http.ResponseWriter, r *http.Request) {
	kind, ok := strings.CutSuffix(r.PathValue("file"), ".csv")
	if !ok {
		writeJSONError(w, http.StatusNotFound, "exports are available as .csv")
		return
	}
	var buf bytes.Buffer
	if err := s.hub.ExportCSV(&buf, kind); err != nil {
		writeJSONError(w, http.StatusNotFound, err.Error())
		return
	}
	writeDownload(w, "text/csv; charset=utf-8", "vinted-"+kind, "csv", buf.Bytes())
}

// handleBackup serves the complete hub data file, loadable again via -hub-data.
func (s *Server) handleBackup(w http.ResponseWriter, r *http.Request) {
	data, err := s.hub.ExportJSON()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("export hub data: %v", err))
		return
	}
	writeDownload(w, "application/json; charset=utf-8", "vinted-hub-backup", "json", data)
}

func writeDownload(w http.ResponseWriter, contentType, name, ext string, data []byte) {
	filename := fmt.Sprintf("%s-%s.%s", name, time.Now().Format("2006-01-02"), ext)
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}
