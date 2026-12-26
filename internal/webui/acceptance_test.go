package webui_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wazza0/vinted-monitor/internal/config"
	"github.com/Wazza0/vinted-monitor/internal/monitor"
	"github.com/Wazza0/vinted-monitor/internal/notify"
	"github.com/Wazza0/vinted-monitor/internal/vinted"
	"github.com/Wazza0/vinted-monitor/internal/webui"
)

func TestWebUIFullIntegrationEndToEnd(t *testing.T) {
	var mu sync.Mutex
	var discordHits, slackHits, tgPhotoHits, webhookHits atomic.Int32
	var vintedPolls atomic.Int32
	var itemSeq atomic.Int64
	itemSeq.Store(1000)

	mockBackend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			http.SetCookie(w, &http.Cookie{Name: "access_token_web", Value: "tok", Path: "/"})
			w.WriteHeader(http.StatusOK)
		case "/svc-catalogue/items":
			vintedPolls.Add(1)
			id := itemSeq.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(vinted.CatalogResponse{
				Items: []vinted.Item{{
					ID:             id,
					Title:          "Nike ACG Fleece",
					URL:            "/items/1001-nike-acg-fleece",
					Price:          vinted.Money{Amount: "35.00", CurrencyCode: "GBP"},
					TotalItemPrice: vinted.Money{Amount: "37.50", CurrencyCode: "GBP"},
					User:           vinted.User{ID: 7, Login: "seller1"},
					Photo:          vinted.Photo{URL: "https://images1.vinted.net/acg.webp"},
					ItemBox:        vinted.ItemBox{FirstLine: "Nike", SecondLine: "L · Very good"},
				}},
			})
		case "/discord":
			discordHits.Add(1)
			w.WriteHeader(http.StatusNoContent)
		case "/slack":
			slackHits.Add(1)
			w.WriteHeader(http.StatusOK)
		case "/botsecret-token/sendPhoto":
			tgPhotoHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/botsecret-token/sendMessage":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/webhook":
			webhookHits.Add(1)
			w.WriteHeader(http.StatusOK)
		default:
			mu.Lock()
			mu.Unlock()
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockBackend.Close()

	disabled := false
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	cfg := &config.Config{
		EmitInitial: true,
		Pacing: config.PacingConfig{
			Interval:        config.Duration{Duration: 25 * time.Millisecond},
			MaxInterval:     config.Duration{Duration: 100 * time.Millisecond},
			JitterRatio:     0,
			StepDownAfter:   2,
			AdaptivePerPage: false,
			MinPerPage:      24,
		},
		Notifiers: []config.NotifierConfig{
			{Name: "discord", Type: "discord", URL: mockBackend.URL + "/discord", Timeout: config.Duration{Duration: time.Second}},
			{Name: "slack", Type: "slack", URL: mockBackend.URL + "/slack", Timeout: config.Duration{Duration: time.Second}},
			{Name: "tg", Type: "telegram", BotToken: "secret-token", ChatID: "-1001", APIBaseURL: mockBackend.URL, Timeout: config.Duration{Duration: time.Second}},
			{Name: "hook", Type: "webhook", URL: mockBackend.URL + "/webhook", Enabled: &disabled, Timeout: config.Duration{Duration: time.Second}},
		},
		Watches: []config.WatchConfig{
			{Name: "uk-disabled", Market: "uk", Mode: config.ModeBroad, PerPage: 24, Enabled: &disabled},
		},
	}
	cfg.ApplyDefaults()

	history := webui.NewHistory(50)
	dispatcher := notify.NewDispatcher(cfg.Notifiers, io.Discard, nil)
	defer dispatcher.Close()
	emitter := monitor.NewMultiEmitter(dispatcher, history)

	runner, err := monitor.NewRunner(cfg, emitter, nil, func(m vinted.Market) (*vinted.Client, error) {
		return vinted.NewClient(vinted.ClientConfig{
			Market:     m,
			WebBaseURL: mockBackend.URL,
			APIBaseURL: mockBackend.URL,
			HTTPClient: mockBackend.Client(),
		})
	})
	if err != nil {
		t.Fatalf("NewRunner: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		runner.Run(ctx)
	}()

	srv, err := webui.NewServer(webui.ServerOptions{
		Config:     cfg,
		ConfigPath: cfgPath,
		Runner:     runner,
		Notifier:   dispatcher,
		History:    history,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Disabled watch should produce 0 polls initially.
	time.Sleep(60 * time.Millisecond)
	if vintedPolls.Load() != 0 {
		t.Fatalf("expected 0 polls for disabled watch, got %d", vintedPolls.Load())
	}

	// 2. Secret masking on GET /api/config.
	cfgResp, err := http.Get(ts.URL + "/api/config")
	if err != nil {
		t.Fatalf("GET /api/config: %v", err)
	}
	cfgBytes, _ := io.ReadAll(cfgResp.Body)
	cfgResp.Body.Close()
	if strings.Contains(string(cfgBytes), "secret-token") {
		t.Fatalf("bot token leaked in GET /api/config: %s", cfgBytes)
	}

	// 3. TestNotifier delivers even to disabled webhook notifier.
	testRes, err := http.Post(ts.URL+"/api/notifiers/test", "application/json", strings.NewReader(`{"name":"hook"}`))
	if err != nil {
		t.Fatalf("POST /api/notifiers/test: %v", err)
	}
	testRes.Body.Close()
	if testRes.StatusCode != http.StatusOK || webhookHits.Load() != 1 {
		t.Fatalf("expected TestNotifier to deliver to disabled webhook (status=%d hits=%d)", testRes.StatusCode, webhookHits.Load())
	}

	// 4. Import a Vinted catalog URL and enable it via PUT /api/watches while listening on SSE.
	impRes, err := http.Post(ts.URL+"/api/watches/import-url", "application/json",
		strings.NewReader(`{"url":"https://www.vinted.co.uk/catalog?search_text=nike&price_to=50&brand_ids[]=53"}`))
	if err != nil {
		t.Fatalf("POST /api/watches/import-url: %v", err)
	}
	var impBody struct {
		Watch config.WatchConfig `json:"watch"`
	}
	if err := json.NewDecoder(impRes.Body).Decode(&impBody); err != nil {
		t.Fatalf("decode import-url: %v", err)
	}
	impRes.Body.Close()

	// Subscribe to SSE before enabling watch.
	sseCtx, sseCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer sseCancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, ts.URL+"/api/events", nil)
	sseRes, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("GET /api/events: %v", err)
	}
	defer sseRes.Body.Close()
	reader := bufio.NewReader(sseRes.Body)
	if _, err := reader.ReadString('\n'); err != nil {
		t.Fatalf("read sse connected: %v", err)
	}

	putWatchesPayload, _ := json.Marshal(map[string]any{"watches": []config.WatchConfig{impBody.Watch}})
	putReq, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/watches", strings.NewReader(string(putWatchesPayload)))
	putReq.Header.Set("Content-Type", "application/json")
	putRes, err := http.DefaultClient.Do(putReq)
	if err != nil {
		t.Fatalf("PUT /api/watches: %v", err)
	}
	putRes.Body.Close()
	if putRes.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on PUT /api/watches, got %d", putRes.StatusCode)
	}

	// Wait for SSE match event.
	var sseLine string
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("SSE read failed: %v", err)
		}
		if strings.HasPrefix(line, "data: ") {
			sseLine = line
			break
		}
	}
	if !strings.Contains(sseLine, "Nike ACG Fleece") {
		t.Fatalf("expected Nike ACG Fleece in SSE stream, got %q", sseLine)
	}

	// Wait for all 3 enabled notifiers (discord, slack, telegram) to receive at least 1 hit,
	// while disabled webhook stayed at 1 (from TestNotifier only).
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if discordHits.Load() >= 1 && slackHits.Load() >= 1 && tgPhotoHits.Load() >= 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if discordHits.Load() == 0 || slackHits.Load() == 0 || tgPhotoHits.Load() == 0 {
		t.Fatalf("expected all enabled notifiers delivered: discord=%d slack=%d tg=%d",
			discordHits.Load(), slackHits.Load(), tgPhotoHits.Load())
	}
	if webhookHits.Load() != 1 {
		t.Fatalf("disabled webhook should not receive match broadcasts (got %d hits)", webhookHits.Load())
	}

	// 5. PUT /api/pacing updates live telemetry in GET /api/state.
	paceReq, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/pacing", strings.NewReader(`{
		"pacing": {"interval":"40ms","max_interval":"200ms","jitter_ratio":0,"step_down_after":3,"adaptive_per_page":true,"min_per_page":12},
		"challenge_cooldown": "2m"
	}`))
	paceReq.Header.Set("Content-Type", "application/json")
	paceRes, err := http.DefaultClient.Do(paceReq)
	if err != nil {
		t.Fatalf("PUT /api/pacing: %v", err)
	}
	paceRes.Body.Close()
	if paceRes.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/pacing status %d", paceRes.StatusCode)
	}

	stateRes, err := http.Get(ts.URL + "/api/state")
	if err != nil {
		t.Fatalf("GET /api/state: %v", err)
	}
	var st struct {
		TotalMatches int64                `json:"total_matches"`
		Feeds        []monitor.FeedStatus `json:"feeds"`
	}
	_ = json.NewDecoder(stateRes.Body).Decode(&st)
	stateRes.Body.Close()
	if st.TotalMatches == 0 || len(st.Feeds) != 1 || st.Feeds[0].FloorIntervalMS != 40 {
		t.Fatalf("unexpected live telemetry after pacing update: %+v", st)
	}

	// 6. GET /api/matches shows recorded matches.
	mRes, err := http.Get(ts.URL + "/api/matches?limit=5")
	if err != nil {
		t.Fatalf("GET /api/matches: %v", err)
	}
	var mData struct {
		Total   int64               `json:"total"`
		Matches []webui.MatchRecord `json:"matches"`
	}
	_ = json.NewDecoder(mRes.Body).Decode(&mData)
	mRes.Body.Close()
	if mData.Total == 0 || len(mData.Matches) == 0 || mData.Matches[0].Title != "Nike ACG Fleece" {
		t.Fatalf("unexpected /api/matches output: %+v", mData)
	}

	cancel()
	<-runDone
}
