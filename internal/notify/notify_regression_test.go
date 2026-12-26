package notify

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wazza0/vinted-monitor/internal/config"
)

// Regression test: custom Telegram URLs containing /bot<token> without a trailing
// slash (e.g. /bot<token> or /bot<token>?...) must still redact the token on error.
func TestTelegramCustomURLRedactsBotSegmentWithoutTrailingSlash(t *testing.T) {
	closedSrv := httptest.NewServer(http.NotFoundHandler())
	closedURL := closedSrv.URL
	closedSrv.Close()

	d := NewDispatcher(nil, nil, nil)
	defer d.Close()

	cases := []struct {
		name   string
		suffix string
		secret string
	}{
		{
			name:   "end of URL",
			suffix: "/bot12345:SECRET_NO_SLASH",
			secret: "12345:SECRET_NO_SLASH",
		},
		{
			name:   "followed by query string",
			suffix: "/bot67890:SECRET_QUERY?foo=bar",
			secret: "67890:SECRET_QUERY",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := d.TestNotifier(context.Background(), config.NotifierConfig{
				Name:    "tg-custom",
				Type:    "telegram",
				URL:     closedURL + tc.suffix,
				ChatID:  "123",
				Timeout: config.Duration{Duration: 200 * time.Millisecond},
			})
			if err == nil {
				t.Fatal("expected delivery error from closed server")
			}
			if strings.Contains(err.Error(), tc.secret) {
				t.Fatalf("bot token leaked in error: %v", err)
			}
			if !strings.Contains(err.Error(), "/bot[REDACTED]") {
				t.Fatalf("expected /bot[REDACTED] placeholder in error, got: %v", err)
			}
		})
	}
}
