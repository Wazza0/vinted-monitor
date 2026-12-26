package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Wazza0/vinted-monitor/internal/config"
	"github.com/Wazza0/vinted-monitor/internal/monitor"
	"github.com/Wazza0/vinted-monitor/internal/vinted"
)

func sampleEvent(notifiers ...string) monitor.Event {
	return monitor.Event{
		Watch:  "uk-nike",
		Market: "uk",
		Domain: "vinted.co.uk",
		Item: vinted.Item{
			ID:             99,
			Title:          "Nike Windbreaker",
			URL:            "/items/99-nike-windbreaker",
			Price:          vinted.Money{Amount: "18.00", CurrencyCode: "GBP"},
			TotalItemPrice: vinted.Money{Amount: "19.60", CurrencyCode: "GBP"},
			User:           vinted.User{ID: 7, Login: "seller1"},
			Photo:          vinted.Photo{URL: "https://images1.vinted.net/example.webp"},
			ItemBox:        vinted.ItemBox{FirstLine: "Nike", SecondLine: "L · Very good"},
		},
		ItemURL:    "https://www.vinted.co.uk/items/99-nike-windbreaker",
		DetectedAt: time.Unix(1798246000, 0).UTC(),
		Notifiers:  notifiers,
	}
}

func TestStdoutTextAndJSON(t *testing.T) {
	var textBuf bytes.Buffer
	dText := NewDispatcher([]config.NotifierConfig{
		{Name: "t", Type: "stdout", Format: "text", Timeout: config.Duration{Duration: time.Second}},
	}, &textBuf, nil)
	dText.Emit(sampleEvent())
	dText.Close()

	if !strings.Contains(textBuf.String(), "[uk-nike] Nike Windbreaker") || !strings.Contains(textBuf.String(), "18.00 GBP") {
		t.Fatalf("unexpected text output: %q", textBuf.String())
	}

	var jsonBuf bytes.Buffer
	dJSON := NewDispatcher([]config.NotifierConfig{
		{Name: "j", Type: "stdout", Format: "json", Timeout: config.Duration{Duration: time.Second}},
	}, &jsonBuf, nil)
	dJSON.Emit(sampleEvent())
	dJSON.Close()

	var decoded map[string]any
	if err := json.Unmarshal(jsonBuf.Bytes(), &decoded); err != nil {
		t.Fatalf("invalid json output %q: %v", jsonBuf.String(), err)
	}
	if decoded["item_id"] != float64(99) || decoded["seller"] != "seller1" {
		t.Fatalf("unexpected json payload: %+v", decoded)
	}
}

func TestDiscordRetryAndRouting(t *testing.T) {
	var discordCalls, hookCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/discord":
			if discordCalls.Add(1) == 1 {
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"retry_after":0.02}`))
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case "/hook":
			hookCalls.Add(1)
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	d := NewDispatcher([]config.NotifierConfig{
		{Name: "discord", Type: "discord", URL: srv.URL + "/discord", Timeout: config.Duration{Duration: time.Second}},
		{Name: "hook", Type: "webhook", URL: srv.URL + "/hook", Timeout: config.Duration{Duration: time.Second}},
	}, nil, nil)
	d.Emit(sampleEvent("discord"))
	d.Close()

	if discordCalls.Load() != 2 {
		t.Fatalf("expected 1 retry on discord 429 (2 calls), got %d", discordCalls.Load())
	}
	if hookCalls.Load() != 0 {
		t.Fatalf("expected hook skipped by routing, got %d", hookCalls.Load())
	}
}

func TestWebhookPayloadAndError(t *testing.T) {
	var got webhookPayload
	var status atomic.Int32
	status.Store(http.StatusOK)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &got)
		w.WriteHeader(int(status.Load()))
		_, _ = w.Write([]byte("boom"))
	}))
	defer srv.Close()

	d := NewDispatcher(nil, nil, nil)
	defer d.Close()

	cfg := config.NotifierConfig{
		Name:    "hook",
		Type:    "webhook",
		URL:     srv.URL,
		Timeout: config.Duration{Duration: time.Second},
	}
	if err := d.TestNotifier(context.Background(), cfg); err != nil {
		t.Fatalf("unexpected webhook error: %v", err)
	}
	if got.Watch != "test-notifier" || got.Market != "uk" || got.Currency != "GBP" {
		t.Fatalf("unexpected webhook payload: %+v", got)
	}

	status.Store(http.StatusBadGateway)
	err := d.TestNotifier(context.Background(), cfg)
	if err == nil || !strings.Contains(err.Error(), "HTTP 502: boom") {
		t.Fatalf("expected HTTP 502 error, got %v", err)
	}
}

func TestTelegramSendPhotoFallbackRetryAndHTMLSafety(t *testing.T) {
	const token = "12345:secret+token/abc"

	var mu sync.Mutex
	var paths []string
	var photoPayloads []telegramPhotoPayload
	var msgPayloads []telegramMessagePayload
	var photoMode atomic.Int32 // 0=ok, 1=fail(400), 2=429-then-ok
	var photoCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/sendPhoto"):
			var p telegramPhotoPayload
			_ = json.Unmarshal(body, &p)
			mu.Lock()
			photoPayloads = append(photoPayloads, p)
			mu.Unlock()

			call := photoCalls.Add(1)
			mode := photoMode.Load()
			if mode == 1 {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: failed to get HTTP URL content"}`))
				return
			}
			if mode == 2 && call == 1 {
				w.Header().Set("Retry-After", "0.02")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"ok":false,"error_code":429,"description":"Too Many Requests"}`))
				return
			}
			_, _ = w.Write([]byte(`{"ok":true}`))
		case strings.HasSuffix(r.URL.Path, "/sendMessage"):
			var m telegramMessagePayload
			_ = json.Unmarshal(body, &m)
			mu.Lock()
			msgPayloads = append(msgPayloads, m)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"ok":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	d := NewDispatcher(nil, nil, nil)
	defer d.Close()

	cfg := config.NotifierConfig{
		Name:       "tg",
		Type:       "telegram",
		BotToken:   token,
		ChatID:     "-100999",
		ThreadID:   "77",
		APIBaseURL: srv.URL,
		Timeout:    config.Duration{Duration: time.Second},
	}

	// 1. sendPhoto succeeds with inline button, HTML escaping, and thread_id.
	ev := sampleEvent("tg")
	ev.Item.Title = strings.Repeat("&<>é", 350)
	ev.Item.ItemBox.SecondLine = strings.Repeat("<tag>&", 200)
	d.UpdateNotifiers([]config.NotifierConfig{cfg})
	d.Emit(ev)

	// Wait briefly for worker delivery.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(photoPayloads)
		mu.Unlock()
		if n >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	mu.Lock()
	if len(photoPayloads) != 1 || len(msgPayloads) != 0 {
		t.Fatalf("expected 1 sendPhoto and 0 sendMessage, got photo=%d msg=%d", len(photoPayloads), len(msgPayloads))
	}
	capRunes := utf8.RuneCountInString(photoPayloads[0].Caption)
	if capRunes > maxTelegramCaption {
		t.Fatalf("caption exceeded %d runes: %d", maxTelegramCaption, capRunes)
	}
	if strings.Contains(photoPayloads[0].Caption, "<tag>") {
		t.Fatalf("unescaped tag leaked into telegram caption: %q", photoPayloads[0].Caption)
	}
	if strings.HasSuffix(photoPayloads[0].Caption, "&") || strings.HasSuffix(photoPayloads[0].Caption, "&am") || strings.HasSuffix(photoPayloads[0].Caption, "<b") {
		t.Fatalf("truncated entity/tag in caption: %q", photoPayloads[0].Caption)
	}
	if photoPayloads[0].MessageThreadID != 77 || photoPayloads[0].ParseMode != "HTML" {
		t.Fatalf("unexpected telegram metadata: %+v", photoPayloads[0])
	}
	if photoPayloads[0].ReplyMarkup == nil || len(photoPayloads[0].ReplyMarkup.InlineKeyboard) != 1 || photoPayloads[0].ReplyMarkup.InlineKeyboard[0][0].URL != ev.ItemURL {
		t.Fatalf("missing inline URL button: %+v", photoPayloads[0].ReplyMarkup)
	}
	mu.Unlock()

	// 2. sendPhoto fails -> falls back to sendMessage.
	photoMode.Store(1)
	ev2 := sampleEvent("tg")
	ev2.Item.Title = strings.Repeat("A&B<C>", 900)
	if err := d.sendToSinkContext(context.Background(), newSink(cfg), ev2); err != nil {
		t.Fatalf("expected sendMessage fallback to succeed, got %v", err)
	}
	mu.Lock()
	if len(msgPayloads) != 1 {
		t.Fatalf("expected 1 fallback sendMessage, got %d", len(msgPayloads))
	}
	msgRunes := utf8.RuneCountInString(msgPayloads[0].Text)
	if msgRunes > maxTelegramText {
		t.Fatalf("sendMessage text exceeded %d runes: %d", maxTelegramText, msgRunes)
	}
	if msgPayloads[0].ReplyMarkup == nil || msgPayloads[0].LinkPreviewOptions.IsDisabled {
		t.Fatalf("unexpected sendMessage options: %+v", msgPayloads[0])
	}
	mu.Unlock()

	// 3. sendPhoto 429 Retry-After retry succeeds.
	photoCalls.Store(0)
	photoMode.Store(2)
	if err := d.sendToSinkContext(context.Background(), newSink(cfg), sampleEvent("tg")); err != nil {
		t.Fatalf("expected 429 retry to succeed, got %v", err)
	}
	if photoCalls.Load() != 2 {
		t.Fatalf("expected 2 sendPhoto calls on 429 retry, got %d", photoCalls.Load())
	}
}

func TestTelegramCustomURLOkFalseAndTokenRedaction(t *testing.T) {
	const rawToken = "999888:Secret_Token+XYZ"

	var paths []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":false,"error_code":401,"description":"Unauthorized bot` + rawToken + `"}`))
	}))
	defer srv.Close()

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, nil))
	d := NewDispatcher([]config.NotifierConfig{
		{
			Name:       "tg-send",
			Type:       "telegram",
			BotToken:   rawToken,
			ChatID:     "123",
			APIBaseURL: srv.URL,
			Timeout:    config.Duration{Duration: time.Second},
		},
	}, nil, logger)

	ev := sampleEvent("tg-send")
	ev.Item.Photo = vinted.Photo{} // direct sendMessage
	d.Emit(ev)
	d.Close()

	logged := logBuf.String()
	if strings.Contains(logged, rawToken) || strings.Contains(logged, url.QueryEscape(rawToken)) {
		t.Fatalf("token leaked into logger output: %s", logged)
	}

	// TestNotifier against closed server (forces *url.Error containing /bot<token>/sendMessage)
	// and against custom URL containing /bot<secret>/sendMessage without BotToken set.
	closedSrv := httptest.NewServer(http.NotFoundHandler())
	closedURL := closedSrv.URL
	closedSrv.Close()

	err1 := d.TestNotifier(context.Background(), config.NotifierConfig{
		Name:       "tg-err",
		Type:       "telegram",
		BotToken:   rawToken,
		ChatID:     "123",
		APIBaseURL: closedURL,
		Timeout:    config.Duration{Duration: 200 * time.Millisecond},
	})
	if err1 == nil {
		t.Fatal("expected error from closed server")
	}
	if strings.Contains(err1.Error(), rawToken) || strings.Contains(err1.Error(), url.QueryEscape(rawToken)) {
		t.Fatalf("token leaked in TestNotifier error: %v", err1)
	}

	const urlSecret = "555:CustomURLSecret"
	err2 := d.TestNotifier(context.Background(), config.NotifierConfig{
		Name:    "tg-custom-url",
		Type:    "telegram",
		URL:     closedURL + "/bot" + urlSecret + "/sendMessage",
		ChatID:  "123",
		Timeout: config.Duration{Duration: 200 * time.Millisecond},
	})
	if err2 == nil {
		t.Fatal("expected error from closed custom URL server")
	}
	if strings.Contains(err2.Error(), urlSecret) || !strings.Contains(err2.Error(), "/bot[REDACTED]/") {
		t.Fatalf("custom URL bot path segment was not redacted: %v", err2)
	}

	// Non-/sendMessage custom URL posts directly without deriving /sendPhoto.
	mu.Lock()
	paths = nil
	mu.Unlock()
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer okSrv.Close()

	err3 := d.TestNotifier(context.Background(), config.NotifierConfig{
		Name:    "tg-direct",
		Type:    "telegram",
		URL:     okSrv.URL + "/custom-hook",
		ChatID:  "123",
		Timeout: config.Duration{Duration: time.Second},
	})
	if err3 != nil {
		t.Fatalf("unexpected custom-hook error: %v", err3)
	}
	mu.Lock()
	if len(paths) != 1 || paths[0] != "/custom-hook" {
		t.Fatalf("expected direct POST to /custom-hook, got %v", paths)
	}
	mu.Unlock()
}

func TestSlackBlockKitAndRetry(t *testing.T) {
	var calls atomic.Int32
	var payloads []map[string]any
	var mu sync.Mutex

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var decoded map[string]any
		_ = json.Unmarshal(body, &decoded)
		mu.Lock()
		payloads = append(payloads, decoded)
		mu.Unlock()

		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "0.02")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte("rate_limited"))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	d := NewDispatcher(nil, nil, nil)
	defer d.Close()

	cfg := config.NotifierConfig{
		Name:    "slack",
		Type:    "slack",
		URL:     srv.URL,
		Timeout: config.Duration{Duration: time.Second},
	}

	ev := sampleEvent("slack")
	ev.Item.Title = "Nike & <ACG> Jacket"
	if err := d.sendToSinkContext(context.Background(), newSink(cfg), ev); err != nil {
		t.Fatalf("expected slack retry to succeed, got %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected 2 slack calls (1 retry), got %d", calls.Load())
	}

	mu.Lock()
	p := payloads[1]
	mu.Unlock()
	blocks, ok := p["blocks"].([]any)
	if !ok || len(blocks) != 4 {
		t.Fatalf("expected 4 slack blocks (header, fields, actions, context), got %#v", p["blocks"])
	}
	header := blocks[0].(map[string]any)
	headerText := header["text"].(map[string]any)["text"].(string)
	if !strings.Contains(headerText, "Nike &amp; &lt;ACG&gt; Jacket") {
		t.Fatalf("slack mrkdwn escaping missing: %q", headerText)
	}
	acc := header["accessory"].(map[string]any)
	if acc["type"] != "image" || acc["alt_text"] == "" {
		t.Fatalf("expected image accessory with non-empty alt_text: %+v", acc)
	}
	actions := blocks[2].(map[string]any)
	if actions["type"] != "actions" {
		t.Fatalf("expected actions block at index 2, got %+v", actions)
	}

	// Empty ItemURL falls back to *Title* without actions block.
	evNoURL := sampleEvent("slack")
	evNoURL.ItemURL = ""
	noURLPayload := buildSlackPayload(evNoURL)
	noURLBlocks := noURLPayload["blocks"].([]any)
	if len(noURLBlocks) != 3 {
		t.Fatalf("expected 3 blocks when ItemURL empty, got %d", len(noURLBlocks))
	}
	noURLHeaderText := noURLBlocks[0].(map[string]any)["text"].(map[string]any)["text"].(string)
	if noURLHeaderText != "*Nike Windbreaker*" {
		t.Fatalf("expected *Nike Windbreaker* fallback, got %q", noURLHeaderText)
	}
}

func TestUpdateNotifiersAndDisabledHandling(t *testing.T) {
	var firstCalls, secondCalls, disabledCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/first":
			firstCalls.Add(1)
		case "/second":
			secondCalls.Add(1)
		case "/disabled":
			disabledCalls.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	disabled := false
	d := NewDispatcher([]config.NotifierConfig{
		{Name: "a", Type: "webhook", URL: srv.URL + "/first", Timeout: config.Duration{Duration: time.Second}},
		{Name: "off", Type: "webhook", URL: srv.URL + "/disabled", Enabled: &disabled, Timeout: config.Duration{Duration: time.Second}},
	}, nil, nil)

	// Broadcast and targeted routing skip disabled notifier.
	d.Emit(sampleEvent())
	d.Emit(sampleEvent("off"))

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && firstCalls.Load() < 1 {
		time.Sleep(10 * time.Millisecond)
	}
	if firstCalls.Load() != 1 || disabledCalls.Load() != 0 {
		t.Fatalf("expected first=1 disabled=0, got first=%d disabled=%d", firstCalls.Load(), disabledCalls.Load())
	}

	// TestNotifier still tests a disabled notifier config directly.
	if err := d.TestNotifier(context.Background(), config.NotifierConfig{
		Name:    "off",
		Type:    "webhook",
		URL:     srv.URL + "/disabled",
		Enabled: &disabled,
		Timeout: config.Duration{Duration: time.Second},
	}); err != nil {
		t.Fatalf("TestNotifier on disabled config failed: %v", err)
	}
	if disabledCalls.Load() != 1 {
		t.Fatalf("expected disabled=1 from TestNotifier, got %d", disabledCalls.Load())
	}

	// Defensive copy check on Notifiers().
	snap := d.Notifiers()
	*snap[1].Enabled = true
	if d.Notifiers()[1].IsEnabled() {
		t.Fatal("Notifiers() leaked internal Enabled pointer")
	}

	// UpdateNotifiers replaces active sinks live without stopping worker.
	d.UpdateNotifiers([]config.NotifierConfig{
		{Name: "b", Type: "webhook", URL: srv.URL + "/second", Timeout: config.Duration{Duration: time.Second}},
	})
	d.Emit(sampleEvent())
	d.Close()

	if secondCalls.Load() != 1 {
		t.Fatalf("expected second=1 after UpdateNotifiers, got %d", secondCalls.Load())
	}
}
