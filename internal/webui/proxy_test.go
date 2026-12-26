package webui

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wazza0/vinted-monitor/internal/config"
	"github.com/Wazza0/vinted-monitor/internal/monitor"
)

func TestPutProxiesMaskingModeSwitchAndPersistence(t *testing.T) {
	cfg := &config.Config{
		Watches: []config.WatchConfig{{Name: "uk", Market: "uk"}},
	}
	cfg.ApplyDefaults()
	runner, err := monitor.NewRunner(cfg, nil, nil, nil)
	if err != nil {
		t.Fatalf("new runner: %v", err)
	}
	srv, err := NewServer(ServerOptions{Config: cfg, Runner: runner})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Save two proxies (including shorthand host:port:user:pass) in proxy mode.
	putBody := `{
		"mode": "proxy",
		"urls": ["http://alice:supersecret@127.0.0.1:18111", "127.0.0.1:18112:bob:pw999"],
		"market_urls": {"fr": ["socks5://fruser:frpass@127.0.0.1:18113"]},
		"scale_interval": true,
		"min_interval": "250ms"
	}`
	req, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/proxies", bytes.NewBufferString(putBody))
	req.Header.Set("Content-Type", "application/json")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("PUT /api/proxies: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	var sanitized sanitizedConfigResponse
	if err := json.NewDecoder(resp.Body).Decode(&sanitized); err != nil {
		t.Fatalf("decode sanitized config: %v", err)
	}
	rawJSON, _ := json.Marshal(sanitized)
	if strings.Contains(string(rawJSON), "supersecret") || strings.Contains(string(rawJSON), "pw999") || strings.Contains(string(rawJSON), "frpass") {
		t.Fatalf("proxy password leaked in GET/PUT config response: %s", rawJSON)
	}
	if sanitized.Proxies.Mode != config.ProxyModeProxy || sanitized.Proxies.Count != 3 || len(sanitized.Proxies.URLsMasked) != 2 {
		t.Fatalf("unexpected sanitized proxies: %+v", sanitized.Proxies)
	}

	// Runner should now have a 2-slot proxied pool for UK.
	pools := runner.ProxyStatus()
	if !pools["uk"].Proxied || pools["uk"].Total != 2 {
		t.Fatalf("expected live UK 2-proxy pool, got %+v", pools["uk"])
	}

	// 2. Toggle to direct mode with keep_urls=true -> pool switches back to direct while keeping saved proxies!
	req2, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/proxies", bytes.NewBufferString(`{"mode":"direct","keep_urls":true,"keep_market_urls":true}`))
	req2.Header.Set("Content-Type", "application/json")
	resp2, err := ts.Client().Do(req2)
	if err != nil {
		t.Fatalf("PUT direct mode: %v", err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on direct switch, got %d", resp2.StatusCode)
	}
	poolsAfter := runner.ProxyStatus()
	if poolsAfter["uk"].Proxied || poolsAfter["uk"].Total != 1 {
		t.Fatalf("expected UK pool switched back to direct, got %+v", poolsAfter["uk"])
	}

	// 3. Invalid proxy URL is rejected with 400.
	req3, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/proxies", bytes.NewBufferString(`{"mode":"proxy","urls":["ftp://1.2.3.4:21"]}`))
	req3.Header.Set("Content-Type", "application/json")
	resp3, err := ts.Client().Do(req3)
	if err != nil {
		t.Fatalf("PUT invalid proxy: %v", err)
	}
	resp3.Body.Close()
	if resp3.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid proxy scheme, got %d", resp3.StatusCode)
	}
}
