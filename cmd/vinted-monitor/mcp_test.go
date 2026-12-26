package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Wazza0/vinted-monitor/internal/vinted"
)

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

func mockFactory(t *testing.T) func(vinted.Market) (*vinted.Client, error) {
	t.Helper()
	srv := newMockVintedServer(t)
	t.Cleanup(srv.Close)
	return func(m vinted.Market) (*vinted.Client, error) {
		return vinted.NewClient(vinted.ClientConfig{Market: m, WebBaseURL: srv.URL, APIBaseURL: srv.URL})
	}
}

func writeConfig(t *testing.T, extra string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	cfg := `{"emit_initial": true, ` + extra + `
		"pacing": {"interval": "100ms", "max_interval": "1s", "step_down_after": 5},
		"notifiers": [{"name": "console", "type": "stdout", "format": "text"}],
		"watches": [{"name": "uk-all", "market": "uk", "resale_price": 60, "auto_save_deal": true, "auto_queue_offer": true}]}`
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// agent runs the program with -mcp and talks to it over pipes.
type agent struct {
	t      *testing.T
	in     *io.PipeWriter
	out    *bufio.Reader
	stderr *syncBuffer
	done   chan error
}

func startAgent(t *testing.T, args ...string) *agent {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	a := &agent{t: t, in: inW, out: bufio.NewReader(outR), stderr: &syncBuffer{}, done: make(chan error, 1)}
	factory := mockFactory(t)
	go func() {
		err := run(context.Background(), args, inR, outW, a.stderr, factory)
		outW.Close()
		a.done <- err
	}()
	t.Cleanup(func() { inW.Close(); outR.Close() })
	return a
}

// send writes one request and returns the raw reply. Anything else on stdout fails the test.
func (a *agent) send(line string) string {
	a.t.Helper()
	if _, err := io.WriteString(a.in, line+"\n"); err != nil {
		a.t.Fatalf("write: %v; stderr=%s", err, a.stderr)
	}
	reply, err := a.out.ReadString('\n')
	if err != nil {
		a.t.Fatalf("read: %v; stderr=%s", err, a.stderr)
	}
	var msg struct{ JSONRPC string }
	if json.Unmarshal([]byte(reply), &msg) != nil || msg.JSONRPC != "2.0" {
		a.t.Fatalf("stdout carries something other than JSON-RPC: %q", reply)
	}
	return reply
}

func (a *agent) call(tool, args string) string {
	a.t.Helper()
	return a.send(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + tool + `","arguments":` + args + `}}`)
}

func (a *agent) stop() {
	a.t.Helper()
	a.in.Close()
	select {
	case err := <-a.done:
		if err != nil {
			a.t.Fatalf("exit: %v", err)
		}
	case <-time.After(5 * time.Second):
		a.t.Fatal("the program kept running after its client disconnected")
	}
}

func eventually(t *testing.T, what string, check func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if check() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestStandaloneMCP(t *testing.T) {
	cfg := writeConfig(t, `"web_ui": {"data_path": "hub.json"},`)
	a := startAgent(t, "-mcp", "-config", cfg)
	if got := a.send(`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`); !strings.Contains(got, `"serverInfo"`) {
		t.Fatalf("initialize = %s", got)
	}
	// The monitor runs in this process: it polls, matches, saves the deal and drafts the offer.
	eventually(t, "a match", func() bool { return strings.Contains(a.call("list_matches", "{}"), "Vintage Nike Jacket") })
	eventually(t, "the automatic deal", func() bool { return strings.Contains(a.call("list_deals", "{}"), `\"est_profit\":35`) })
	eventually(t, "the drafted offer", func() bool { return strings.Contains(a.call("list_queue", "{}"), `\"offer_price\":20`) })
	if got := a.call("list_queue", `{"status":"pending"}`); !strings.Contains(got, `\"items\":[]`) {
		t.Fatalf("a drafted offer is ready to run: %s", got)
	}
	// The console channel still works, on stderr.
	eventually(t, "the console alert", func() bool { return strings.Contains(a.stderr.String(), "Vintage Nike Jacket") })
	a.stop()
	// Clients choose the working folder, so a relative data file belongs beside the config.
	if _, err := os.Stat(filepath.Join(filepath.Dir(cfg), "hub.json")); err != nil {
		t.Fatalf("hub data was saved elsewhere: %v", err)
	}
}

func TestAttachedMCPAndHeadless(t *testing.T) {
	t.Setenv(apiTokenEnv, "s3cret")
	addr := freeAddr(t)
	ctx, cancel := context.WithCancel(context.Background())
	var stderr syncBuffer
	done := make(chan error, 1)
	cfg, factory := writeConfig(t, ""), mockFactory(t)
	go func() {
		done <- run(ctx, []string{"-headless", "-web-addr", addr, "-config", cfg}, strings.NewReader(""), io.Discard, &stderr, factory)
	}()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("headless exit: %v", err)
		}
	}()

	status := func(path, token string) int {
		req, _ := http.NewRequest(http.MethodGet, "http://"+addr+path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	eventually(t, "the headless API", func() bool { return status("/api/health", "") == 200 })
	for _, tc := range []struct {
		path, token string
		want        int
	}{{"/api/state", "", 401}, {"/api/state", "s3cret", 200}, {"/", "s3cret", 200}, {"/assets/app.js", "s3cret", 404}} {
		if got := status(tc.path, tc.token); got != tc.want {
			t.Errorf("%s with token %q = %d, want %d", tc.path, tc.token, got, tc.want)
		}
	}

	a := startAgent(t, "-mcp", "-mcp-url", "http://"+addr)
	eventually(t, "a match through the running monitor", func() bool {
		return strings.Contains(a.call("list_matches", "{}"), "Vintage Nike Jacket")
	})
	a.call("set_mute", `{"sellers":["spamshop"]}`)
	a.stop()

	saved, err := os.ReadFile(cfg)
	if err != nil || !strings.Contains(string(saved), "spamshop") {
		t.Fatalf("the change did not reach the running monitor: %v", err)
	}
	if strings.Contains(stderr.String(), "s3cret") || strings.Contains(string(saved), "s3cret") {
		t.Fatal("the API token was logged or saved")
	}
}

func TestMCPFlagErrors(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"with -once", []string{"-mcp", "-once"}, "cannot be used together"},
		{"bad address", []string{"-mcp-url", "localhost"}, "must look like"},
		{"port in use", []string{"-mcp", "-web-addr", occupied.Addr().String()}, "-mcp-url http://" + occupied.Addr().String()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := run(context.Background(), tc.args, strings.NewReader(""), io.Discard, io.Discard, mockFactory(t))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestTokenSilencesTheOpenAddressWarning(t *testing.T) {
	var logs syncBuffer
	ln, err := listenWebUI("0.0.0.0:0", true, slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ln.Close()
	if logs.String() != "" {
		t.Fatalf("unexpected warning: %s", logs.String())
	}
}
