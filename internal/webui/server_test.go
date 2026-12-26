package webui

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wazza0/vinted-monitor/internal/config"
	"github.com/Wazza0/vinted-monitor/internal/monitor"
	"github.com/Wazza0/vinted-monitor/internal/vinted"
)

type fakeRunner struct {
	mu           sync.Mutex
	watchesCalls [][]config.WatchConfig
	pacingCalls  []config.PacingConfig
	reloadErr    error
	statuses     []monitor.FeedStatus
}

func (f *fakeRunner) ReloadWatches(watches []config.WatchConfig) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.reloadErr != nil {
		return f.reloadErr
	}
	cp := make([]config.WatchConfig, len(watches))
	copy(cp, watches)
	f.watchesCalls = append(f.watchesCalls, cp)
	return nil
}

func (f *fakeRunner) ReloadPacing(pacing config.PacingConfig, _ time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pacingCalls = append(f.pacingCalls, pacing)
}

func (f *fakeRunner) Status() []monitor.FeedStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]monitor.FeedStatus, len(f.statuses))
	copy(out, f.statuses)
	return out
}

type fakeNotifier struct {
	mu          sync.Mutex
	cfgs        []config.NotifierConfig
	updateCalls int
	testCalls   []config.NotifierConfig
	testErr     error
	dropped     int64
}

func (f *fakeNotifier) UpdateNotifiers(cfgs []config.NotifierConfig) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updateCalls++
	f.cfgs = make([]config.NotifierConfig, len(cfgs))
	for i, c := range cfgs {
		f.cfgs[i] = config.CloneNotifier(c)
	}
}

func (f *fakeNotifier) TestNotifier(_ context.Context, cfg config.NotifierConfig) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.testCalls = append(f.testCalls, config.CloneNotifier(cfg))
	return f.testErr
}

func (f *fakeNotifier) Dropped() int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.dropped
}

func (f *fakeNotifier) Notifiers() []config.NotifierConfig {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]config.NotifierConfig, len(f.cfgs))
	for i, c := range f.cfgs {
		out[i] = config.CloneNotifier(c)
	}
	return out
}

func newTestConfig() *config.Config {
	cfg := &config.Config{
		Notifiers: []config.NotifierConfig{
			{Name: "console", Type: "stdout", Format: "text"},
			{
				Name:     "discord-main",
				Type:     "discord",
				URL:      "https://discord.com/api/webhooks/111/super-secret-token",
				ChatID:   "",
				BotToken: "",
			},
			{
				Name:     "tg-main",
				Type:     "telegram",
				BotToken: "123456:SECRET_BOT_TOKEN",
				ChatID:   "-100999",
			},
		},
		Watches: []config.WatchConfig{
			{Name: "uk-all", Market: "uk", Mode: config.ModeBroad, PerPage: 96},
		},
	}
	cfg.ApplyDefaults()
	return cfg
}

func newTestServer(t *testing.T, cfgPath string) (*Server, *fakeRunner, *fakeNotifier, *History) {
	t.Helper()
	cfg := newTestConfig()
	runner := &fakeRunner{
		statuses: []monitor.FeedStatus{
			{Key: "uk|broad", Market: "uk", Endpoint: "https://api.vinted.co.uk/svc-catalogue/items", LastStatus: "ok"},
		},
	}
	notifier := &fakeNotifier{cfgs: cfg.Notifiers, dropped: 2}
	history := NewHistory(5)
	srv, err := NewServer(ServerOptions{
		Config:     cfg,
		ConfigPath: cfgPath,
		Runner:     runner,
		Notifier:   notifier,
		History:    history,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	return srv, runner, notifier, history
}

func doReq(t *testing.T, h http.Handler, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, r)
	req.Host = "127.0.0.1:8080"
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestStaticAssetsAndHealthAndState(t *testing.T) {
	srv, _, _, history := newTestServer(t, "")
	h := srv.Handler()

	rec := doReq(t, h, http.MethodGet, "/", "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "vinted-monitor") {
		t.Fatalf("GET / unexpected response: %d %q", rec.Code, rec.Body.String())
	}

	for _, asset := range []string{"/assets/styles.css", "/assets/app.js"} {
		r := doReq(t, h, http.MethodGet, asset, "", nil)
		if r.Code != http.StatusOK || r.Body.Len() == 0 {
			t.Fatalf("GET %s failed: %d", asset, r.Code)
		}
	}

	health := doReq(t, h, http.MethodGet, "/api/health", "", nil)
	if health.Code != http.StatusOK || !strings.Contains(health.Body.String(), `"ok"`) {
		t.Fatalf("GET /api/health failed: %d %s", health.Code, health.Body.String())
	}

	history.Emit(monitor.Event{
		Watch:      "uk-all",
		Market:     "uk",
		Domain:     "vinted.co.uk",
		Item:       vinted.Item{ID: 42, Title: "Test Coat", Price: vinted.Money{Amount: "20.00", CurrencyCode: "GBP"}},
		ItemURL:    "https://www.vinted.co.uk/items/42",
		DetectedAt: time.Now().UTC(),
	})

	st := doReq(t, h, http.MethodGet, "/api/state", "", nil)
	if st.Code != http.StatusOK {
		t.Fatalf("GET /api/state failed: %d", st.Code)
	}
	var payload map[string]any
	if err := json.Unmarshal(st.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode state: %v", err)
	}
	if int(payload["total_matches"].(float64)) != 1 || int(payload["notifier_dropped"].(float64)) != 2 {
		t.Fatalf("unexpected state counters: %+v", payload)
	}
	if markets, ok := payload["markets"].([]any); !ok || len(markets) != 28 {
		t.Fatalf("expected 28 markets in state, got %T len=%d", payload["markets"], len(markets))
	}
}

func TestConfigSecretMaskingAndImportURL(t *testing.T) {
	srv, _, _, _ := newTestServer(t, "")
	h := srv.Handler()

	rec := doReq(t, h, http.MethodGet, "/api/config", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/config status %d", rec.Code)
	}
	raw := rec.Body.String()
	if strings.Contains(raw, "super-secret-token") || strings.Contains(raw, "SECRET_BOT_TOKEN") {
		t.Fatalf("GET /api/config leaked secret: %s", raw)
	}
	var parsed struct {
		Watches []struct {
			Name    string `json:"name"`
			Enabled bool   `json:"enabled"`
		} `json:"watches"`
		Notifiers []struct {
			Name               string `json:"name"`
			Enabled            bool   `json:"enabled"`
			URLConfigured      bool   `json:"url_configured"`
			URLPreview         string `json:"url_preview"`
			BotTokenConfigured bool   `json:"bot_token_configured"`
		} `json:"notifiers"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("decode config: %v", err)
	}
	if !parsed.Watches[0].Enabled {
		t.Fatalf("expected watch enabled=true")
	}
	if !parsed.Notifiers[1].URLConfigured || parsed.Notifiers[1].URLPreview != "https://discord.com/..." {
		t.Fatalf("unexpected discord masking: %+v", parsed.Notifiers[1])
	}
	if !parsed.Notifiers[2].BotTokenConfigured {
		t.Fatalf("expected telegram bot_token_configured=true")
	}

	imp := doReq(t, h, http.MethodPost, "/api/watches/import-url",
		`{"url":"https://www.vinted.co.uk/catalog/5-men?search_text=nike&price_to=40&brand_ids[]=53"}`, nil)
	if imp.Code != http.StatusOK {
		t.Fatalf("import-url failed: %d %s", imp.Code, imp.Body.String())
	}
	var impResp struct {
		Watch config.WatchConfig `json:"watch"`
	}
	if err := json.Unmarshal(imp.Body.Bytes(), &impResp); err != nil {
		t.Fatalf("decode import: %v", err)
	}
	if impResp.Watch.Market != "uk" || impResp.Watch.Mode != config.ModeQuery || impResp.Watch.Query.SearchText != "nike" {
		t.Fatalf("unexpected imported watch: %+v", impResp.Watch)
	}
	// Importing should not mutate config.
	after := doReq(t, h, http.MethodGet, "/api/config", "", nil)
	if strings.Contains(after.Body.String(), "uk-nike") {
		t.Fatalf("import-url mutated saved config")
	}

	badImp := doReq(t, h, http.MethodPost, "/api/watches/import-url", `{"url":"https://example.com/catalog"}`, nil)
	if badImp.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid URL, got %d", badImp.Code)
	}
}

func TestPutWatchesPersistenceToggleAndRollback(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	srv, runner, _, _ := newTestServer(t, cfgPath)
	h := srv.Handler()

	rec := doReq(t, h, http.MethodPut, "/api/watches", `{
		"watches": [
			{"name":"uk-all","market":"uk","enabled":false,"mode":"broad","per_page":96},
			{"name":"fr-nike","market":"fr","enabled":true,"mode":"broad","per_page":48,"brands":["Nike"]}
		]
	}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/watches failed: %d %s", rec.Code, rec.Body.String())
	}
	loaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("Load persisted config: %v", err)
	}
	if len(loaded.Watches) != 2 || loaded.Watches[0].IsEnabled() || !loaded.Watches[1].IsEnabled() {
		t.Fatalf("persisted watches mismatch: %+v", loaded.Watches)
	}

	// Test rollback when persistence fails.
	srv.writeMu.Lock()
	srv.configPath = filepath.Join(dir, "missing-subdir", "config.json")
	srv.writeMu.Unlock()

	failRec := doReq(t, h, http.MethodPut, "/api/watches", `{
		"watches": [{"name":"de-all","market":"de","enabled":true,"mode":"broad","per_page":96}]
	}`, nil)
	if failRec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on persist failure, got %d", failRec.Code)
	}
	runner.mu.Lock()
	lastCall := runner.watchesCalls[len(runner.watchesCalls)-1]
	runner.mu.Unlock()
	if len(lastCall) != 2 || lastCall[0].Name != "uk-all" {
		t.Fatalf("expected runner watches rollback to prior state, got %+v", lastCall)
	}

	// Invalid market returns 400.
	badMarket := doReq(t, h, http.MethodPut, "/api/watches", `{
		"watches": [{"name":"bad","market":"mars","enabled":true,"mode":"broad","per_page":96}]
	}`, nil)
	if badMarket.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid market, got %d", badMarket.Code)
	}
}

func TestPutNotifiersSecretPreservationAndEnvOverrideClearing(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	t.Setenv("DISCORD_ENV_URL", "https://discord.com/api/webhooks/env/override")
	t.Setenv("TG_ENV_TOKEN", "999:ENV_TOKEN")

	srv, _, notifier, _ := newTestServer(t, cfgPath)
	h := srv.Handler()

	// 1. Preserve inline secrets when both inline and *_env are empty; toggle enabled=false on discord-main.
	rec := doReq(t, h, http.MethodPut, "/api/notifiers", `{
		"notifiers": [
			{"name":"console","type":"stdout","format":"text","enabled":true},
			{"name":"discord-main","type":"discord","enabled":false},
			{"name":"tg-main","type":"telegram","chat_id":"-100999","enabled":true}
		]
	}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/notifiers preserve failed: %d %s", rec.Code, rec.Body.String())
	}
	loaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("Load config: %v", err)
	}
	if loaded.Notifiers[1].URL != "https://discord.com/api/webhooks/111/super-secret-token" || loaded.Notifiers[1].IsEnabled() {
		t.Fatalf("discord secret/enabled mismatch: %+v", loaded.Notifiers[1])
	}
	if loaded.Notifiers[2].BotToken != "123456:SECRET_BOT_TOKEN" {
		t.Fatalf("telegram token was not preserved: %+v", loaded.Notifiers[2])
	}

	// 2. Switching to url_env / bot_token_env clears prior inline secrets so Resolved* doesn't shadow env vars.
	rec2 := doReq(t, h, http.MethodPut, "/api/notifiers", `{
		"notifiers": [
			{"name":"console","type":"stdout","format":"text","enabled":true},
			{"name":"discord-main","type":"discord","url_env":"DISCORD_ENV_URL","enabled":true},
			{"name":"tg-main","type":"telegram","bot_token_env":"TG_ENV_TOKEN","chat_id":"-100999","enabled":true}
		]
	}`, nil)
	if rec2.Code != http.StatusOK {
		t.Fatalf("PUT /api/notifiers env override failed: %d %s", rec2.Code, rec2.Body.String())
	}
	loaded2, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("Load config 2: %v", err)
	}
	if loaded2.Notifiers[1].URL != "" || loaded2.Notifiers[1].ResolvedURL() != "https://discord.com/api/webhooks/env/override" {
		t.Fatalf("expected inline discord URL cleared in favor of url_env, got %+v", loaded2.Notifiers[1])
	}
	if loaded2.Notifiers[2].BotToken != "" || loaded2.Notifiers[2].ResolvedBotToken() != "999:ENV_TOKEN" {
		t.Fatalf("expected inline telegram BotToken cleared in favor of bot_token_env, got %+v", loaded2.Notifiers[2])
	}

	// 3. Persistence failure must happen BEFORE UpdateNotifiers is called.
	notifier.mu.Lock()
	callsBefore := notifier.updateCalls
	notifier.mu.Unlock()

	srv.writeMu.Lock()
	srv.configPath = filepath.Join(dir, "missing-subdir", "config.json")
	srv.writeMu.Unlock()

	failRec := doReq(t, h, http.MethodPut, "/api/notifiers", `{
		"notifiers": [{"name":"console","type":"stdout","format":"text"}]
	}`, nil)
	if failRec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on persist failure, got %d", failRec.Code)
	}
	notifier.mu.Lock()
	callsAfter := notifier.updateCalls
	notifier.mu.Unlock()
	if callsAfter != callsBefore {
		t.Fatalf("UpdateNotifiers should not be called when persistence fails")
	}
}

func TestPostNotifierTestValidationAndDispatch(t *testing.T) {
	srv, _, notifier, _ := newTestServer(t, "")
	h := srv.Handler()

	// Named notifier success
	rec := doReq(t, h, http.MethodPost, "/api/notifiers/test", `{"name":"tg-main"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/notifiers/test by name failed: %d %s", rec.Code, rec.Body.String())
	}

	// Unknown name -> 404
	notFound := doReq(t, h, http.MethodPost, "/api/notifiers/test", `{"name":"nope"}`, nil)
	if notFound.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", notFound.Code)
	}

	// Invalid inline draft (missing chat_id) -> 400
	badDraft := doReq(t, h, http.MethodPost, "/api/notifiers/test", `{"notifier":{"name":"tg","type":"telegram","bot_token":"1:abc"}}`, nil)
	if badDraft.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid draft, got %d %s", badDraft.Code, badDraft.Body.String())
	}

	// Inline draft matching existing name preserves secret
	goodDraft := doReq(t, h, http.MethodPost, "/api/notifiers/test", `{"notifier":{"name":"tg-main","type":"telegram","chat_id":"-100999"}}`, nil)
	if goodDraft.Code != http.StatusOK {
		t.Fatalf("expected 200 for draft with preserved secret, got %d %s", goodDraft.Code, goodDraft.Body.String())
	}
	notifier.mu.Lock()
	lastTest := notifier.testCalls[len(notifier.testCalls)-1]
	notifier.testErr = errors.New("upstream 500")
	notifier.mu.Unlock()
	if lastTest.BotToken != "123456:SECRET_BOT_TOKEN" {
		t.Fatalf("expected preserved bot token on draft test, got %q", lastTest.BotToken)
	}

	// Delivery failure -> 502
	errResp := doReq(t, h, http.MethodPost, "/api/notifiers/test", `{"name":"console"}`, nil)
	if errResp.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 on delivery failure, got %d", errResp.Code)
	}
}

func TestPutPacingAndValidation(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	srv, runner, _, _ := newTestServer(t, cfgPath)
	h := srv.Handler()

	rec := doReq(t, h, http.MethodPut, "/api/pacing", `{
		"pacing": {
			"interval": "3s",
			"max_interval": "45s",
			"jitter_ratio": 0.2,
			"step_down_after": 4,
			"adaptive_per_page": true,
			"min_per_page": 16
		},
		"challenge_cooldown": "10m"
	}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/pacing failed: %d %s", rec.Code, rec.Body.String())
	}
	loaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("Load config: %v", err)
	}
	if !loaded.Pacing.AdaptivePerPage || loaded.Pacing.MinPerPage != 16 || loaded.ChallengeCooldown.Duration != 10*time.Minute {
		t.Fatalf("persisted pacing mismatch: %+v %v", loaded.Pacing, loaded.ChallengeCooldown)
	}
	runner.mu.Lock()
	if len(runner.pacingCalls) != 1 || runner.pacingCalls[0].MinPerPage != 16 {
		t.Fatalf("runner ReloadPacing not called properly: %+v", runner.pacingCalls)
	}
	runner.mu.Unlock()

	bad := doReq(t, h, http.MethodPut, "/api/pacing", `{
		"pacing": {"interval":"10s","max_interval":"5s","jitter_ratio":0.1,"step_down_after":3}
	}`, nil)
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for max_interval < interval, got %d", bad.Code)
	}
}

func TestMatchesAndSSENonBlockingDropAndNoWriteTimeout(t *testing.T) {
	srv, _, _, history := newTestServer(t, "")
	httpSrv := srv.NewHTTPServer("127.0.0.1:0")
	if httpSrv.WriteTimeout != 0 {
		t.Fatalf("expected WriteTimeout=0 for SSE, got %v", httpSrv.WriteTimeout)
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Subscribe a slow client that never reads to verify Emit never blocks.
	slowCh, slowUnsub := history.Subscribe()
	defer slowUnsub()
	for i := 1; i <= subscriberBufferSize+10; i++ {
		history.Emit(monitor.Event{
			Watch:      fmt.Sprintf("w%d", i%2),
			Market:     "uk",
			Domain:     "vinted.co.uk",
			Item:       vinted.Item{ID: int64(i), Title: fmt.Sprintf("Item %d", i), Price: vinted.Money{Amount: "10.00", CurrencyCode: "GBP"}},
			ItemURL:    fmt.Sprintf("https://www.vinted.co.uk/items/%d", i),
			DetectedAt: time.Now().UTC(),
		})
	}
	if len(slowCh) != subscriberBufferSize {
		t.Fatalf("expected slow subscriber buffer capped at %d, got %d", subscriberBufferSize, len(slowCh))
	}

	// Bounded history size=5, newest-first ordering.
	mRes, err := http.Get(ts.URL + "/api/matches?limit=3&watch=w0&market=UK")
	if err != nil {
		t.Fatalf("GET /api/matches: %v", err)
	}
	defer mRes.Body.Close()
	var mData struct {
		Total   int64         `json:"total"`
		Matches []MatchRecord `json:"matches"`
	}
	if err := json.NewDecoder(mRes.Body).Decode(&mData); err != nil {
		t.Fatalf("decode matches: %v", err)
	}
	if mData.Total != subscriberBufferSize+10 {
		t.Fatalf("expected total=%d, got %d", subscriberBufferSize+10, mData.Total)
	}
	if len(mData.Matches) == 0 || mData.Matches[0].ItemID != 42 {
		t.Fatalf("expected newest matching item ID 42, got %+v", mData.Matches)
	}

	// Live SSE stream test.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/events", nil)
	sseRes, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /api/events: %v", err)
	}
	defer sseRes.Body.Close()
	if ct := sseRes.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("unexpected SSE Content-Type: %q", ct)
	}

	reader := bufio.NewReader(sseRes.Body)
	// Read initial ": connected" comment.
	line, err := reader.ReadString('\n')
	if err != nil || !strings.Contains(line, "connected") {
		t.Fatalf("expected initial SSE connected comment, got %q err=%v", line, err)
	}

	history.Emit(monitor.Event{
		Watch:      "uk-all",
		Market:     "uk",
		Domain:     "vinted.co.uk",
		Item:       vinted.Item{ID: 9999, Title: "Live SSE Item", Price: vinted.Money{Amount: "15.00", CurrencyCode: "GBP"}},
		ItemURL:    "https://www.vinted.co.uk/items/9999",
		DetectedAt: time.Now().UTC(),
	})

	var sawData string
	for {
		l, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read SSE event: %v", err)
		}
		if strings.HasPrefix(l, "data: ") {
			sawData = strings.TrimPrefix(l, "data: ")
			break
		}
	}
	if !strings.Contains(sawData, `"item_id":9999`) {
		t.Fatalf("unexpected SSE data payload: %s", sawData)
	}
}

func TestSecurityCSRFAndMaxBodySize(t *testing.T) {
	srv, _, _, _ := newTestServer(t, "")
	h := srv.Handler()

	// Cross-origin POST -> 403
	cross := doReq(t, h, http.MethodPost, "/api/watches/import-url", `{"url":"https://www.vinted.co.uk/catalog"}`, map[string]string{
		"Origin": "https://evil.example",
	})
	if cross.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on cross-origin POST, got %d", cross.Code)
	}

	// Same-origin POST -> allowed
	same := doReq(t, h, http.MethodPost, "/api/watches/import-url", `{"url":"https://www.vinted.co.uk/catalog"}`, map[string]string{
		"Origin": "http://127.0.0.1:8080",
	})
	if same.Code != http.StatusOK {
		t.Fatalf("expected 200 on same-origin POST, got %d %s", same.Code, same.Body.String())
	}

	// Oversized body (> 1 MiB) -> 413
	huge := `{"url":"` + strings.Repeat("a", maxJSONBodyBytes+128) + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/watches/import-url", bytes.NewBufferString(huge))
	req.Host = "127.0.0.1:8080"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 on >1MiB JSON body, got %d", rec.Code)
	}
}

func TestSaveConfigAtomicWindowsSafe(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := newTestConfig()
	if err := saveConfigAtomic(cfgPath, cfg); err != nil {
		t.Fatalf("saveConfigAtomic initial: %v", err)
	}
	cfg.UserAgent = "vinted-monitor/2.0"
	if err := saveConfigAtomic(cfgPath, cfg); err != nil {
		t.Fatalf("saveConfigAtomic overwrite: %v", err)
	}
	loaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load after atomic overwrite: %v", err)
	}
	if loaded.UserAgent != "vinted-monitor/2.0" {
		t.Fatalf("expected updated user_agent, got %q", loaded.UserAgent)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "config.json" {
		t.Fatalf("expected no leftover temp files, got %v", entries)
	}
}
