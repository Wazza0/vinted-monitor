package notify

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wazza0/vinted-monitor/internal/config"
)

func TestEstimatedProfitInChatAlerts(t *testing.T) {
	for _, kind := range []string{"discord", "slack", "telegram"} {
		t.Run(kind, func(t *testing.T) {
			bodies := make(chan string, 4)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				bodies <- string(b)
				_, _ = w.Write([]byte(`{"ok":true}`))
			}))
			defer srv.Close()

			cfg := config.NotifierConfig{Name: "n", Type: kind, URL: srv.URL, Timeout: config.Duration{Duration: time.Second}}
			if kind == "telegram" {
				cfg.BotToken, cfg.ChatID = "123:token", "42"
			}
			d := NewDispatcher([]config.NotifierConfig{cfg}, io.Discard, nil)
			resale := 40.0
			withResale := sampleEvent()
			withResale.ResalePrice = &resale
			d.Emit(withResale)
			d.Emit(sampleEvent())
			d.Close()
			close(bodies)

			var withProfit, without int
			for b := range bodies {
				if strings.Contains(b, "20.40") && strings.Contains(b, "before postage") {
					withProfit++
				} else {
					without++
				}
			}
			if withProfit != 1 || without != 1 {
				t.Fatalf("want the profit line only on the watch with a resale price; got %d with, %d without", withProfit, without)
			}
		})
	}
}

func TestEstimatedProfitInJSON(t *testing.T) {
	decode := func(resale *float64) map[string]any {
		t.Helper()
		var buf bytes.Buffer
		d := NewDispatcher([]config.NotifierConfig{
			{Name: "j", Type: "stdout", Format: "json", Timeout: config.Duration{Duration: time.Second}},
		}, &buf, nil)
		ev := sampleEvent()
		ev.ResalePrice = resale
		d.Emit(ev)
		d.Close()
		var out map[string]any
		if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
			t.Fatalf("invalid JSON %q: %v", buf.String(), err)
		}
		return out
	}

	resale := 40.0
	if got := decode(&resale); got["resale_price"] != 40.0 || got["est_profit"] != 20.40 {
		t.Errorf("resale_price, est_profit = %v, %v, want 40, 20.4", got["resale_price"], got["est_profit"])
	}
	if got := decode(nil); got["est_profit"] != nil || got["resale_price"] != nil {
		t.Errorf("payload without a resale price should be unchanged, got %v", got)
	}
}
