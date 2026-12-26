package webui

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Wazza0/vinted-monitor/internal/config"
	"github.com/Wazza0/vinted-monitor/internal/vinted"
)

func (s *Server) handlePutProxies(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Mode           string              `json:"mode"`
		URLs           []string            `json:"urls"`
		MarketURLs     map[string][]string `json:"market_urls"`
		File           string              `json:"file"`
		ScaleInterval  *bool               `json:"scale_interval"`
		MinInterval    *config.Duration    `json:"min_interval"`
		KeepURLs       bool                `json:"keep_urls"`
		KeepMarketURLs bool                `json:"keep_market_urls"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	s.cfgMu.RLock()
	prevCfg := s.cfg.Clone()
	s.cfgMu.RUnlock()

	nextCfg := prevCfg.Clone()
	nextProxies := config.ProxyConfig{
		Mode:          strings.ToLower(strings.TrimSpace(req.Mode)),
		URLs:          req.URLs,
		MarketURLs:    req.MarketURLs,
		File:          strings.TrimSpace(req.File),
		ScaleInterval: req.ScaleInterval,
	}
	if req.KeepURLs {
		nextProxies.URLs = slices.Clone(prevCfg.Proxies.URLs)
	}
	if req.KeepMarketURLs && prevCfg.Proxies.MarketURLs != nil {
		nextProxies.MarketURLs = make(map[string][]string, len(prevCfg.Proxies.MarketURLs))
		for k, v := range prevCfg.Proxies.MarketURLs {
			nextProxies.MarketURLs[k] = slices.Clone(v)
		}
	}
	if nextProxies.ScaleInterval == nil && prevCfg.Proxies.ScaleInterval != nil {
		v := *prevCfg.Proxies.ScaleInterval
		nextProxies.ScaleInterval = &v
	}
	if req.MinInterval != nil && req.MinInterval.Duration > 0 {
		nextProxies.MinInterval = *req.MinInterval
	} else {
		nextProxies.MinInterval = prevCfg.Proxies.MinInterval
	}

	nextCfg.Proxies = nextProxies
	nextCfg.ApplyDefaults()
	if err := nextCfg.Validate(); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	if pc, ok := s.runner.(ProxyController); ok {
		if err := pc.ReloadProxies(nextCfg.Proxies); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
	}

	if s.configPath != "" {
		if err := saveConfigAtomic(s.configPath, nextCfg); err != nil {
			if pc, ok := s.runner.(ProxyController); ok {
				_ = pc.ReloadProxies(prevCfg.Proxies)
			}
			writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("persist config: %v", err))
			return
		}
	}

	s.cfgMu.Lock()
	s.cfg = nextCfg
	s.cfgMu.Unlock()

	writeJSON(w, http.StatusOK, buildSanitizedConfig(nextCfg))
}

func (s *Server) handleTestProxy(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ProxyURL string `json:"proxy_url"`
		Market   string `json:"market"`
	}
	if !decodeJSONBody(w, r, &req) {
		return
	}
	marketCode := strings.TrimSpace(req.Market)
	if marketCode == "" {
		marketCode = "uk"
	}
	market, err := vinted.LookupMarket(marketCode)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	rawProxy := strings.TrimSpace(req.ProxyURL)
	if rawProxy == "" {
		// Fall back to first saved proxy for this market when user tests the active pool.
		s.cfgMu.RLock()
		proxies := s.cfg.Proxies
		s.cfgMu.RUnlock()
		list, err := proxies.ResolveForMarket(market.Code)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		if len(list) == 0 && len(proxies.URLs) > 0 {
			list = proxies.URLs
		}
		if len(list) == 0 {
			writeJSONError(w, http.StatusBadRequest, "enter a proxy URL or save at least one proxy first")
			return
		}
		rawProxy = list[0]
	}

	tr, err := vinted.NewTransportForProxy(rawProxy)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	defer tr.CloseIdleConnections()

	s.cfgMu.RLock()
	ua := s.cfg.UserAgent
	useEdge := s.cfg.APIHostMode == config.APIHostModeEdge
	s.cfgMu.RUnlock()

	client, err := vinted.NewClient(vinted.ClientConfig{
		Market:    market,
		UserAgent: ua,
		Timeout:   8 * time.Second,
		UseEdge:   useEdge,
		Transport: tr,
	})
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	resp, metrics, err := client.FetchCatalogDetailed(ctx, "page=1&per_page=1&order=newest_first")
	if err != nil {
		writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("%s: %v", vinted.RedactProxyURL(rawProxy), err))
		return
	}
	currency := ""
	if len(resp.Items) > 0 {
		currency = resp.Items[0].Price.CurrencyCode
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"proxy":      vinted.RedactProxyURL(rawProxy),
		"market":     market.Code,
		"endpoint":   client.CatalogEndpoint(),
		"status":     metrics.StatusCode,
		"latency_ms": metrics.Latency.Milliseconds(),
		"items":      len(resp.Items),
		"currency":   currency,
	})
}
