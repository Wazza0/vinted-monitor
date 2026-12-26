package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wazza0/vinted-monitor/internal/config"
	"github.com/Wazza0/vinted-monitor/internal/vinted"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newMockVintedServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			http.SetCookie(w, &http.Cookie{Name: "access_token_web", Value: "tok", Path: "/"})
			w.WriteHeader(http.StatusOK)
		case "/svc-catalogue/items":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(vinted.CatalogResponse{
				Items: []vinted.Item{
					{
						ID:    101,
						Title: "Vintage Nike Jacket",
						URL:   "/items/101-vintage-nike-jacket",
						Price: vinted.Money{Amount: "25.00", CurrencyCode: "GBP"},
						User:  vinted.User{ID: 7, Login: "seller1"},
					},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

func TestApplyWebFlagsPrecedence(t *testing.T) {
	cfg := &config.Config{
		Watches: []config.WatchConfig{{Name: "uk", Market: "uk"}},
	}
	cfg.ApplyDefaults()
	if cfg.WebUI.Enabled || cfg.WebUI.Listen != config.DefaultWebUIListen {
		t.Fatalf("unexpected default WebUI: %+v", cfg.WebUI)
	}

	// -web enables WebUI with existing Listen address.
	cp1 := cfg.Clone()
	if err := applyWebFlags(cp1, true, ""); err != nil {
		t.Fatalf("applyWebFlags(-web): %v", err)
	}
	if !cp1.WebUI.Enabled || cp1.WebUI.Listen != config.DefaultWebUIListen {
		t.Fatalf("unexpected -web result: %+v", cp1.WebUI)
	}

	// -web-addr overrides Listen AND implies -web.
	cp2 := cfg.Clone()
	if err := applyWebFlags(cp2, false, "127.0.0.1:9090"); err != nil {
		t.Fatalf("applyWebFlags(-web-addr): %v", err)
	}
	if !cp2.WebUI.Enabled || cp2.WebUI.Listen != "127.0.0.1:9090" {
		t.Fatalf("unexpected -web-addr result: %+v", cp2.WebUI)
	}

	// Invalid -web-addr fails validation.
	cp3 := cfg.Clone()
	if err := applyWebFlags(cp3, false, "not-a-host-port"); err == nil {
		t.Fatalf("expected error for invalid -web-addr")
	}
}

func TestListenWebUIFailFastAndNonLoopbackWarning(t *testing.T) {
	// Occupy a local port so bind fails synchronously.
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("occupy port: %v", err)
	}
	defer occupied.Close()

	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	if _, err := listenWebUI(occupied.Addr().String(), false, logger); err == nil {
		t.Fatalf("expected fail-fast bind error on occupied address %s", occupied.Addr())
	}

	// Non-loopback bind emits warning.
	logs.Reset()
	ln, err := listenWebUI("0.0.0.0:0", false, logger)
	if err != nil {
		t.Fatalf("listenWebUI 0.0.0.0:0: %v", err)
	}
	_ = ln.Close()
	if !strings.Contains(logs.String(), "non-loopback") {
		t.Fatalf("expected non-loopback warning in logs, got %q", logs.String())
	}

	// Loopback bind does not warn.
	logs.Reset()
	ln2, err := listenWebUI("127.0.0.1:0", false, logger)
	if err != nil {
		t.Fatalf("listenWebUI 127.0.0.1:0: %v", err)
	}
	_ = ln2.Close()
	if strings.Contains(logs.String(), "non-loopback") {
		t.Fatalf("unexpected non-loopback warning for 127.0.0.1: %q", logs.String())
	}
}

func TestRunOnceExcludesWebUIAndRunStartsWebUI(t *testing.T) {
	vintedSrv := newMockVintedServer(t)
	defer vintedSrv.Close()

	factory := func(m vinted.Market) (*vinted.Client, error) {
		return vinted.NewClient(vinted.ClientConfig{
			Market:     m,
			WebBaseURL: vintedSrv.URL,
			APIBaseURL: vintedSrv.URL,
		})
	}

	// Occupy a port and pass it to -web-addr alongside -once: -once must NOT bind Web UI.
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("occupy port: %v", err)
	}
	defer occupied.Close()

	var stdout, stderr syncBuffer
	err = run(
		context.Background(),
		[]string{"-once", "-emit-initial", "-web", "-web-addr", occupied.Addr().String(), "-market", "uk"},
		strings.NewReader(""),
		&stdout,
		&stderr,
		factory,
	)
	if err != nil {
		t.Fatalf("run -once with -web failed (should have skipped Web UI bind): %v", err)
	}
	if !strings.Contains(stdout.String(), "Vintage Nike Jacket") {
		t.Fatalf("expected single poll output, got %q", stdout.String())
	}

	// Now verify Web UI starts from config web_ui.enabled=true without -web flag,
	// serves /api/health and /api/matches (via MultiEmitter), and shuts down cleanly.
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("probe port: %v", err)
	}
	addr := probe.Addr().String()
	_ = probe.Close()

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	cfgJSON := `{
		"emit_initial": true,
		"pacing": {"interval": "100ms", "max_interval": "1s", "jitter_ratio": 0, "step_down_after": 5},
		"web_ui": {"enabled": true, "listen": "` + addr + `", "history_size": 50},
		"notifiers": [{"name": "console", "type": "stdout", "format": "text"}],
		"watches": [{"name": "uk-all", "market": "uk", "mode": "broad", "per_page": 24}]
	}`
	if err := os.WriteFile(cfgPath, []byte(cfgJSON), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var runStdout, runStderr syncBuffer
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, []string{"-config", cfgPath}, strings.NewReader(""), &runStdout, &runStderr, factory)
	}()

	deadline := time.Now().Add(3 * time.Second)
	var matchesBody string
	for time.Now().Before(deadline) {
		resp, err := http.Get("http://" + addr + "/api/matches")
		if err == nil {
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK && strings.Contains(string(b), "Vintage Nike Jacket") {
				matchesBody = string(b)
				break
			}
		}
		time.Sleep(30 * time.Millisecond)
	}
	if matchesBody == "" {
		cancel()
		<-done
		t.Fatalf("Web UI never served live match; stderr=%s", runStderr.String())
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run returned error on shutdown: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("run did not shut down within 5s")
	}
}
