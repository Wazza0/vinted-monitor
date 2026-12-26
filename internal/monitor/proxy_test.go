package monitor

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wazza0/vinted-monitor/internal/config"
)

// TestFailingProxiesBackOff points a feed at local proxies that refuse every
// request, and checks that it slows down instead of retrying at failover speed.
func TestFailingProxiesBackOff(t *testing.T) {
	refuse := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	})
	first, second := httptest.NewServer(refuse), httptest.NewServer(refuse)
	t.Cleanup(first.Close)
	t.Cleanup(second.Close)

	for _, tc := range []struct {
		name  string
		urls  []string
		polls int64
	}{
		{"a lone proxy has nothing to fail over to", []string{first.URL}, 1},
		{"a pair tries each proxy once", []string{first.URL, second.URL}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := &config.Config{
				Pacing: config.PacingConfig{
					Interval:    config.Duration{Duration: 2 * time.Second},
					MaxInterval: config.Duration{Duration: time.Minute},
				},
				Proxies: config.ProxyConfig{Mode: config.ProxyModeProxy, URLs: tc.urls},
				Watches: []config.WatchConfig{{Name: "all", Market: "uk", Mode: config.ModeBroad}},
			}
			cfg.ApplyDefaults()
			runner, err := NewRunner(cfg, &captureEmitter{}, slog.New(slog.DiscardHandler), nil)
			if err != nil {
				t.Fatalf("new runner: %v", err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 900*time.Millisecond)
			defer cancel()
			runner.Run(ctx)
			if st := runner.Status()[0]; st.PollCount != tc.polls {
				t.Fatalf("polled %d times in 900ms, want %d (last error %q)", st.PollCount, tc.polls, st.LastError)
			}
		})
	}
}
