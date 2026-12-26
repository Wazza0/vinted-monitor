package notify_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wazza0/vinted-monitor/internal/config"
	"github.com/Wazza0/vinted-monitor/internal/monitor"
	"github.com/Wazza0/vinted-monitor/internal/notify"
	"github.com/Wazza0/vinted-monitor/internal/vinted"
)

func TestDiscordEmbedPayloadAndErrorResponse(t *testing.T) {
	var mu sync.Mutex
	var gotBody map[string]any
	var status atomic.Int32
	status.Store(http.StatusNoContent)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var decoded map[string]any
		_ = json.Unmarshal(body, &decoded)
		mu.Lock()
		gotBody = decoded
		mu.Unlock()
		w.WriteHeader(int(status.Load()))
		if status.Load() >= 400 {
			_, _ = w.Write([]byte(`{"message":"bad webhook"}`))
		}
	}))
	defer srv.Close()

	d := notify.NewDispatcher([]config.NotifierConfig{
		{Name: "discord", Type: "discord", URL: srv.URL, Timeout: config.Duration{Duration: time.Second}},
	}, nil, nil)
	defer d.Close()

	ev := monitor.Event{
		Watch:  "uk-deals",
		Market: "uk",
		Domain: "vinted.co.uk",
		Item: vinted.Item{
			ID:             501,
			Title:          "Arc'teryx Beta LT",
			URL:            "/items/501-arcteryx",
			Price:          vinted.Money{Amount: "180.00", CurrencyCode: "GBP"},
			TotalItemPrice: vinted.Money{Amount: "189.50", CurrencyCode: "GBP"},
			User:           vinted.User{ID: 9, Login: "mountaineer"},
			Photo:          vinted.Photo{URL: "https://images1.vinted.net/501.webp"},
			ItemBox:        vinted.ItemBox{FirstLine: "Arc'teryx", SecondLine: "M · Very good"},
		},
		ItemURL:    "https://www.vinted.co.uk/items/501-arcteryx",
		DetectedAt: time.Unix(1798246000, 0).UTC(),
	}
	d.Emit(ev)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		hasBody := gotBody != nil
		mu.Unlock()
		if hasBody {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	mu.Lock()
	payload := gotBody
	mu.Unlock()
	if payload == nil {
		t.Fatal("expected discord embed payload")
	}
	embeds, ok := payload["embeds"].([]any)
	if !ok || len(embeds) != 1 {
		t.Fatalf("expected 1 discord embed, got %#v", payload["embeds"])
	}
	embed := embeds[0].(map[string]any)
	if embed["title"] != "Arc'teryx Beta LT" || embed["url"] != ev.ItemURL {
		t.Fatalf("unexpected discord embed header: %+v", embed)
	}
	thumb, _ := embed["thumbnail"].(map[string]any)
	if thumb["url"] != "https://images1.vinted.net/501.webp" {
		t.Fatalf("expected discord thumbnail url, got %+v", thumb)
	}
	fields, _ := embed["fields"].([]any)
	if len(fields) < 3 {
		t.Fatalf("expected discord embed fields, got %#v", fields)
	}

	// Non-2xx response returns error via TestNotifier.
	status.Store(http.StatusBadRequest)
	err := d.TestNotifier(context.Background(), config.NotifierConfig{
		Name:    "discord",
		Type:    "discord",
		URL:     srv.URL,
		Timeout: config.Duration{Duration: time.Second},
	})
	if err == nil || !strings.Contains(err.Error(), "HTTP 400") {
		t.Fatalf("expected HTTP 400 error from discord TestNotifier, got %v", err)
	}
}

func TestSlackAndTelegramDirectSendMessageErrors(t *testing.T) {
	var tgCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/slack-err":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("slack_down"))
		case "/botsecret/sendMessage":
			n := tgCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			if n == 1 {
				w.Header().Set("Retry-After", "0.02")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"ok":false,"error_code":429,"description":"Too Many Requests"}`))
				return
			}
			if n == 2 {
				_, _ = w.Write([]byte(`{"ok":true}`))
				return
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"chat not found"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	d := notify.NewDispatcher(nil, nil, nil)
	defer d.Close()

	// Slack HTTP 500 error.
	slackErr := d.TestNotifier(context.Background(), config.NotifierConfig{
		Name:    "slack",
		Type:    "slack",
		URL:     srv.URL + "/slack-err",
		Timeout: config.Duration{Duration: time.Second},
	})
	if slackErr == nil || !strings.Contains(slackErr.Error(), "HTTP 500: slack_down") {
		t.Fatalf("expected Slack HTTP 500 error, got %v", slackErr)
	}

	// Telegram sendMessage 429 retry via custom /sendMessage URL without BotToken,
	// with fallback test error on subsequent ok:false.
	tgCfg := config.NotifierConfig{
		Name:    "tg",
		Type:    "telegram",
		URL:     srv.URL + "/botsecret/sendMessage",
		ChatID:  "-1001",
		Timeout: config.Duration{Duration: time.Second},
	}
	// TestNotifier sends an event with a photo URL, which fails 404 on /sendPhoto and falls back to /sendMessage.
	if err := d.TestNotifier(context.Background(), tgCfg); err != nil {
		t.Fatalf("expected telegram fallback + 429 retry to succeed, got %v", err)
	}
	if tgCalls.Load() != 2 {
		t.Fatalf("expected 2 sendMessage calls (429 retry), got %d", tgCalls.Load())
	}

	err := d.TestNotifier(context.Background(), tgCfg)
	if err == nil || !strings.Contains(err.Error(), "chat not found") {
		t.Fatalf("expected telegram ok:false error, got %v", err)
	}
}
