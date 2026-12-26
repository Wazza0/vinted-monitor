package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Wazza0/vinted-monitor/internal/config"
	"github.com/Wazza0/vinted-monitor/internal/hub"
	"github.com/Wazza0/vinted-monitor/internal/monitor"
	"github.com/Wazza0/vinted-monitor/internal/vinted"
	"github.com/Wazza0/vinted-monitor/internal/webui"
)

const testToken = "agent-token"

// newVinted is a local stand-in for the Vinted endpoints that the tools reach.
func newVinted(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
		case "/svc-catalogue/items":
			if r.URL.Query().Get("search_text") == "blocked" {
				w.Header().Set("X-DataDome", "protected")
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprint(w, `{"url":"https://geo.captcha-delivery.com/captcha/"}`)
				return
			}
			fmt.Fprint(w, `{"items":[
				{"id":9007199254740993,"title":"Detroit jacket & hood","url":"/items/1","price":{"amount":"30.00","currency_code":"GBP"},
				 "total_item_price":{"amount":"32.20","currency_code":"GBP"},"user":{"id":7,"login":"alex"},"photo":{"url":"https://img.example/1.jpg"},
				 "item_box":{"first_line":"Carhartt","second_line":"L \u00b7 Très bon état"}},
				{"id":2,"title":"Chore coat","url":"/items/2","price":{"amount":"50.00","currency_code":"GBP"},"user":{"id":8,"login":"sam"}}]}`)
		case "/svc-filters/filters/search":
			fmt.Fprint(w, `{"code":0,"options":[{"id":"53","title":"Nike","items_count":12}]}`)
		case "/svc-navigation/navigation_catalogs":
			fmt.Fprint(w, `{"catalogs":[{"id":5,"title":"Men","catalogs":[{"id":1206,"title":"Outerwear"}]}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// newHub builds a real hub, with its web API, on top of the local Vinted.
func newHub(t *testing.T) http.Handler {
	t.Helper()
	market := newVinted(t)
	resale := 60.0
	cfg := &config.Config{
		EmitInitial: true,
		Watches:     []config.WatchConfig{{Name: "jackets", Market: "uk", IncludeAny: []string{"jacket"}, ResalePrice: &resale}},
		Proxies:     config.ProxyConfig{Mode: config.ProxyModeDirect, URLs: []string{"http://user:hunter2@127.0.0.1:1"}},
		Mute:        config.MuteConfig{Sellers: []string{"spamshop"}},
	}
	cfg.ApplyDefaults()
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	quiet := slog.New(slog.DiscardHandler)
	history := webui.NewHistory(50)
	runner, err := monitor.NewRunner(cfg, history, quiet, func(m vinted.Market) (*vinted.Client, error) {
		return vinted.NewClient(vinted.ClientConfig{Market: m, WebBaseURL: market.URL, APIBaseURL: market.URL, HTTPClient: market.Client()})
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	store, err := hub.NewStore("")
	if err != nil {
		t.Fatal(err)
	}
	srv, err := webui.NewServer(webui.ServerOptions{
		Config: cfg, Runner: runner, History: history, Hub: store, Logger: quiet, Headless: true, APIToken: testToken,
	})
	if err != nil {
		t.Fatal(err)
	}
	return srv.Handler()
}

// client drives a server over pipes, as an MCP host does.
type client struct {
	t      *testing.T
	in     *io.PipeWriter
	out    *bufio.Reader
	done   chan error
	nextID int
}

func connect(t *testing.T, backend Backend) *client {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	c := &client{t: t, in: inW, out: bufio.NewReader(outR), done: make(chan error, 1)}
	go func() {
		c.done <- NewServer(Options{Backend: backend, Version: "1.2.3"}).Serve(context.Background(), inR, outW)
		outW.Close()
	}()
	t.Cleanup(func() { inW.Close(); outR.Close() })
	return c
}

func (c *client) write(line string) {
	c.t.Helper()
	if _, err := io.WriteString(c.in, line+"\n"); err != nil {
		c.t.Fatalf("write: %v", err)
	}
}

type reply struct {
	JSONRPC string
	ID      json.RawMessage
	Result  json.RawMessage
	Error   *struct {
		Code    int
		Message string
		Data    json.RawMessage
	}
}

func (c *client) read() reply {
	c.t.Helper()
	line, err := c.out.ReadBytes('\n')
	if err != nil {
		c.t.Fatalf("read: %v", err)
	}
	var out reply
	if err := json.Unmarshal(line, &out); err != nil || out.JSONRPC != "2.0" {
		c.t.Fatalf("not a JSON-RPC message: %q (%v)", line, err)
	}
	return out
}

func (c *client) request(method string, params any) reply {
	c.t.Helper()
	c.nextID++
	msg := map[string]any{"jsonrpc": "2.0", "id": c.nextID, "method": method}
	if params != nil {
		msg["params"] = params
	}
	data, err := json.Marshal(msg)
	if err != nil {
		c.t.Fatal(err)
	}
	c.write(string(data))
	got := c.read()
	if string(got.ID) != fmt.Sprint(c.nextID) {
		c.t.Fatalf("%s: reply has ID %s, want %d", method, got.ID, c.nextID)
	}
	return got
}

func (c *client) result(method string, params any) map[string]any {
	c.t.Helper()
	got := c.request(method, params)
	if got.Error != nil {
		c.t.Fatalf("%s failed: %+v", method, got.Error)
	}
	var out map[string]any
	if err := json.Unmarshal(got.Result, &out); err != nil {
		c.t.Fatal(err)
	}
	return out
}

func (c *client) tool(name string, args map[string]any) (body string, isError bool) {
	c.t.Helper()
	got := c.request("tools/call", map[string]any{"name": name, "arguments": args})
	if got.Error != nil {
		c.t.Fatalf("%s: protocol error %+v", name, got.Error)
	}
	var res struct {
		Content []struct{ Type, Text string }
		IsError bool
	}
	if err := json.Unmarshal(got.Result, &res); err != nil || len(res.Content) != 1 || res.Content[0].Type != "text" {
		c.t.Fatalf("%s: malformed result %s", name, got.Result)
	}
	return res.Content[0].Text, res.IsError
}

// --- Protocol ---

func TestLegacyHandshake(t *testing.T) {
	for asked, want := range map[string]string{
		"2025-11-25": "2025-11-25", "2025-06-18": "2025-06-18", "2024-11-05": "2024-11-05", "1999-01-01": "2025-11-25", "": "2025-11-25",
	} {
		c := connect(t, NewHandlerBackend(http.NotFoundHandler(), ""))
		got := c.result("initialize", map[string]any{
			"protocolVersion": asked, "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test", "version": "1"},
		})
		info := got["serverInfo"].(map[string]any)
		caps := got["capabilities"].(map[string]any)
		if got["protocolVersion"] != want || info["name"] != serverName || info["version"] != "1.2.3" || caps["tools"] == nil || caps["resources"] == nil {
			t.Fatalf("initialize %q = %v", asked, got)
		}
		if got["resultType"] != nil {
			t.Fatal("a legacy reply carries fields from the newer protocol")
		}
		// A notification has no reply, so the next message must answer the ping.
		c.write(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
		if pong := c.result("ping", nil); len(pong) != 0 {
			t.Fatalf("ping = %v", pong)
		}
	}
}

func TestModernRequestsNeedNoHandshake(t *testing.T) {
	c := connect(t, NewHandlerBackend(newHub(t), testToken))
	meta := func(version string) map[string]any {
		return map[string]any{"_meta": map[string]any{
			"io.modelcontextprotocol/protocolVersion": version, "io.modelcontextprotocol/clientCapabilities": map[string]any{},
		}}
	}
	discover := c.result("server/discover", meta(modernVersion))
	if discover["resultType"] != "complete" || fmt.Sprint(discover["supportedVersions"]) != "["+modernVersion+"]" ||
		discover["cacheScope"] != "public" || discover["ttlMs"] == nil || discover["capabilities"] == nil {
		t.Fatalf("discover = %v", discover)
	}
	if list := c.result("tools/list", meta(modernVersion)); list["resultType"] != "complete" || list["ttlMs"] == nil || list["cacheScope"] != "public" {
		t.Fatalf("tools/list lacks cache fields: %v", list["ttlMs"])
	}
	read := meta(modernVersion)
	read["uri"] = "vinted://deals"
	if got := c.result("resources/read", read); got["cacheScope"] != "private" || got["ttlMs"] != 0.0 || got["resultType"] != "complete" {
		t.Fatalf("resources/read = %v", got)
	}
	call := meta(modernVersion)
	call["name"] = "get_mute"
	if got := c.result("tools/call", call); got["resultType"] != "complete" || got["ttlMs"] != nil {
		t.Fatalf("tools/call = %v", got)
	}
	got := c.request("tools/list", meta("2031-01-01"))
	if got.Error == nil || got.Error.Code != codeUnsupportedVersion || !strings.Contains(string(got.Error.Data), modernVersion) ||
		!strings.Contains(string(got.Error.Data), `"requested":"2031-01-01"`) {
		t.Fatalf("unsupported version = %+v", got.Error)
	}
}

func TestProtocolErrors(t *testing.T) {
	tests := []struct {
		name, line string
		code       int
		id         string
	}{
		{"broken JSON", `{"jsonrpc":"2.0","id":1,`, codeParse, "null"},
		{"not an object", `"hello"`, codeInvalidRequest, "null"},
		{"wrong version", `{"jsonrpc":"1.0","id":1,"method":"ping"}`, codeInvalidRequest, "null"},
		{"null ID", `{"jsonrpc":"2.0","id":null,"method":"ping"}`, codeInvalidRequest, "null"},
		{"object ID", `{"jsonrpc":"2.0","id":{},"method":"ping"}`, codeInvalidRequest, "null"},
		{"no method", `{"jsonrpc":"2.0","id":1}`, codeInvalidRequest, "1"},
		{"unknown method", `{"jsonrpc":"2.0","id":"a","method":"prompts/list"}`, codeMethodNotFound, `"a"`},
		{"params not an object", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":[1]}`, codeInvalidParams, "2"},
		{"unknown tool", `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"buy_now"}}`, codeInvalidParams, "3"},
		{"arguments not an object", `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"get_mute","arguments":"x"}}`, codeInvalidParams, "4"},
		{"unknown resource", `{"jsonrpc":"2.0","id":5,"method":"resources/read","params":{"uri":"vinted://nope"}}`, codeInvalidParams, "5"},
		{"empty batch", `[]`, codeInvalidRequest, "null"},
	}
	c := connect(t, NewHandlerBackend(http.NotFoundHandler(), ""))
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c.t = t
			c.write(tc.line)
			got := c.read()
			if got.Error == nil || got.Error.Code != tc.code || string(got.ID) != tc.id {
				t.Fatalf("got ID %s error %+v, want ID %s code %d", got.ID, got.Error, tc.id, tc.code)
			}
		})
	}
	c.t = t
	// Stray replies and unknown notifications are ignored, and the server is still alive.
	c.write(`{"jsonrpc":"2.0","id":9,"result":{}}`)
	c.write(`{"jsonrpc":"2.0","method":"notifications/unknown"}`)
	c.write("")
	c.result("ping", nil)
}

func TestBatchIsAnsweredTogether(t *testing.T) {
	c := connect(t, NewHandlerBackend(newHub(t), testToken))
	c.write(`[{"jsonrpc":"2.0","id":1,"method":"ping"},{"jsonrpc":"2.0","method":"notifications/initialized"},` +
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_mute"}}]`)
	line, err := c.out.ReadBytes('\n')
	var got []reply
	if err != nil || json.Unmarshal(line, &got) != nil || len(got) != 2 || string(got[0].ID) != "1" || string(got[1].ID) != "2" {
		t.Fatalf("batch reply = %s (%v)", line, err)
	}
}

// blockingBackend holds every call until it is cancelled or released.
type blockingBackend struct {
	started chan struct{}
	release chan struct{}
}

func (b *blockingBackend) Call(ctx context.Context, _, _ string, _ any) ([]byte, error) {
	b.started <- struct{}{}
	select {
	case <-b.release:
		return []byte(`{"mute":{}}`), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestSlowCallsDoNotBlockTheConnection(t *testing.T) {
	b := &blockingBackend{started: make(chan struct{}), release: make(chan struct{})}
	c := connect(t, b)
	c.write(`{"jsonrpc":"2.0","id":"slow","method":"tools/call","params":{"name":"get_mute"}}`)
	<-b.started
	c.result("ping", nil)

	// A cancelled call gets no reply, so the next one read must be the ping's.
	c.write(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"slow"}}`)
	c.result("ping", nil)

	// Closing stdin still lets a running call finish.
	c.write(`{"jsonrpc":"2.0","id":"last","method":"tools/call","params":{"name":"get_mute"}}`)
	<-b.started
	c.in.Close()
	close(b.release)
	if got := c.read(); string(got.ID) != `"last"` || got.Error != nil {
		t.Fatalf("last reply = %+v", got)
	}
	if err := <-c.done; err != nil {
		t.Fatalf("Serve: %v", err)
	}
}

func TestServeStopsOnShutdownWhileInputIsOpen(t *testing.T) {
	inR, inW := io.Pipe()
	defer inW.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- NewServer(Options{Backend: NewHandlerBackend(http.NotFoundHandler(), "")}).Serve(ctx, inR, io.Discard)
	}()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Serve ignored the shutdown")
	}
}

// --- Tools ---

var wantTools = []string{
	"search_vinted", "lookup_vinted_filters", "get_status", "list_matches",
	"list_watches", "save_watch", "delete_watch", "preview_watch", "import_watch_url",
	"list_deals", "save_deal", "update_deal", "promote_deal",
	"list_inventory", "create_inventory", "update_inventory",
	"list_orders", "create_order", "get_analytics",
	"get_proxies", "set_proxy_mode", "test_proxy", "get_mute", "set_mute",
	"list_queue", "enqueue_action",
}

func TestToolSchemas(t *testing.T) {
	c := connect(t, NewHandlerBackend(http.NotFoundHandler(), ""))
	var list struct {
		Tools []struct {
			Name, Title, Description string
			InputSchema              struct {
				Type                 string
				Properties           map[string]map[string]any
				Required             []string
				AdditionalProperties *bool
			}
			Annotations map[string]any
		}
	}
	if err := json.Unmarshal(c.request("tools/list", nil).Result, &list); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range list.Tools {
		names = append(names, tool.Name)
		s := tool.InputSchema
		if tool.Title == "" || len(tool.Description) < 30 || s.Type != "object" || s.Properties == nil || s.AdditionalProperties == nil || *s.AdditionalProperties {
			t.Errorf("%s: incomplete definition", tool.Name)
		}
		for _, name := range s.Required {
			if s.Properties[name] == nil {
				t.Errorf("%s requires %s, which it does not describe", tool.Name, name)
			}
		}
		for name, prop := range s.Properties {
			if prop["type"] == nil || (prop["type"] == "array" && prop["items"] == nil) {
				t.Errorf("%s.%s has no usable type: %v", tool.Name, name, prop)
			}
			if desc, _ := prop["description"].(string); desc == "" && name != "query" {
				t.Errorf("%s.%s has no description", tool.Name, name)
			}
		}
		for _, hint := range []string{"readOnlyHint", "destructiveHint", "idempotentHint", "openWorldHint"} {
			if _, ok := tool.Annotations[hint].(bool); !ok {
				t.Errorf("%s lacks %s", tool.Name, hint)
			}
		}
		if tool.Annotations["readOnlyHint"] == true && tool.Annotations["destructiveHint"] == true {
			t.Errorf("%s is both read-only and destructive", tool.Name)
		}
	}
	if !slices.Equal(names, wantTools) {
		t.Fatalf("tools = %v", names)
	}
	// Watch settings must match what the hub accepts, or save_watch would be refused.
	var watch map[string]any
	data, _ := json.Marshal(config.WatchConfig{Name: "x"})
	_ = json.Unmarshal(data, &watch)
	for name := range watch {
		if watchArgs()[name] == nil {
			t.Errorf("save_watch does not describe %s", name)
		}
	}
}

// TestEveryToolInBothModes runs one session of an agent against an in-process hub and
// against a hub reached over HTTP.
func TestEveryToolInBothModes(t *testing.T) {
	modes := map[string]func(*testing.T) Backend{
		"standalone": func(t *testing.T) Backend { return NewHandlerBackend(newHub(t), testToken) },
		"attached": func(t *testing.T) Backend {
			srv := httptest.NewServer(newHub(t))
			t.Cleanup(srv.Close)
			b, err := NewHTTPBackend(srv.URL+"/", testToken)
			if err != nil {
				t.Fatal(err)
			}
			return b
		},
	}
	for mode, backend := range modes {
		t.Run(mode, func(t *testing.T) {
			c := connect(t, backend(t))
			used := map[string]bool{}
			ok := func(name string, args map[string]any, contains ...string) string {
				t.Helper()
				used[name] = true
				body, isError := c.tool(name, args)
				if isError {
					t.Fatalf("%s: %s", name, body)
				}
				for _, want := range contains {
					if !strings.Contains(body, want) {
						t.Fatalf("%s: %q is missing from %s", name, want, body)
					}
				}
				return body
			}

			body := ok("search_vinted", map[string]any{"query": "jacket", "brand_ids": []int{53}, "limit": 1},
				`"median":40`, `"item_id":9007199254740993`, `"condition":"Very good"`, `jacket & hood`, `"returned":1`)
			if strings.Contains(body, "image_url") || strings.Contains(body, "Chore coat") {
				t.Fatalf("search results were not trimmed: %s", body)
			}
			ok("lookup_vinted_filters", map[string]any{"type": "brand", "query": "nike"}, `"id":53`, `"attribute":"brand"`)
			ok("lookup_vinted_filters", map[string]any{"type": "category", "query": "outerwear"}, `"id":1206`, `Men > Outerwear`)
			ok("lookup_vinted_filters", map[string]any{"type": "color", "query": "red"}, `"source":"built_in"`)
			ok("get_status", nil, `"last_status":"ok"`, `"queue_stats"`, `"supported_markets"`, `"blocks_total":0`)
			ok("list_matches", map[string]any{"min_profit": 20}, `"est_profit":27.8`)
			ok("list_matches", map[string]any{"min_profit": 28}, `"matches":[]`)

			ok("save_watch", map[string]any{"name": "coats", "include_any": []string{"coat"}, "max_price": 40, "resale_price": 70, "auto_save_deal": true}, `"created":true`)
			ok("save_watch", map[string]any{"name": "coats", "clear": []string{"max_price"}, "enabled": false}, `"created":false`, `"auto_save_deal":true`)
			if body := ok("list_watches", nil, `"coats"`, `"jackets"`); strings.Contains(body, "max_price") {
				t.Fatalf("max_price was not cleared: %s", body)
			}
			ok("preview_watch", map[string]any{"include_any": []string{"coat"}}, `"matched":1`)
			ok("import_watch_url", map[string]any{"url": "https://www.vinted.co.uk/catalog?search_text=arc&brand_ids[]=53"}, `"saved":false`, `"search_text":"arc"`)
			ok("import_watch_url", map[string]any{"url": "https://www.vinted.co.uk/member/42-alex", "name": "coats", "save": true}, `"saved":true`, `"coats-2"`, `"seller_id":42`)
			ok("delete_watch", map[string]any{"name": "coats-2"}, `"ok":true`)

			ok("save_deal", map[string]any{"title": "Jacket", "listed_price": 30, "item_id": 1, "est_resale_price": 60, "target_buy_price": 32}, `"est_profit":28`)
			ok("update_deal", map[string]any{"id": 1, "status": "offered", "clear": []string{"target_buy_price"}}, `"status":"offered"`, `"est_profit":30`)
			ok("list_deals", map[string]any{"status": "offered"}, `"total":1`)
			ok("promote_deal", map[string]any{"id": 1, "buy_price": 25.5}, `"buy_price":25.5`)

			ok("create_inventory", map[string]any{"title": "Coat", "price": 80, "status": "active"}, `"id":2`)
			ok("update_inventory", map[string]any{"id": 2, "buy_price": 20}, `"buy_price":20`)
			ok("list_inventory", map[string]any{"query": "coat"}, `"total":1`)
			ok("create_order", map[string]any{"item_title": "Coat", "sale_price": 75, "inventory_item_id": 2}, `"profit":55`)
			ok("list_orders", nil, `"total":1`)
			ok("get_analytics", map[string]any{"days": 7}, `"total_profit":55`)

			if body := ok("get_proxies", nil, `"mode":"direct"`); strings.Contains(body, "hunter2") {
				t.Fatalf("get_proxies reveals a password: %s", body)
			}
			ok("set_proxy_mode", map[string]any{"mode": "proxy"}, `"mode":"proxy"`, `"count":1`)
			ok("set_proxy_mode", map[string]any{"mode": "direct"}, `"mode":"direct"`, `"count":1`)
			used["test_proxy"] = true
			if body, isError := c.tool("test_proxy", nil); !isError || strings.Contains(body, "hunter2") {
				t.Fatalf("test_proxy on a dead proxy = %v %s", isError, body)
			}
			ok("set_mute", map[string]any{"keywords": []string{"replica"}}, `"spamshop"`, `"replica"`)
			ok("get_mute", nil, `"spamshop"`, `"replica"`)

			ok("enqueue_action", map[string]any{"action": "update_price", "payload": map[string]any{"item_id": 5, "price": 9}}, `"status":"draft"`)
			ok("enqueue_action", map[string]any{"action": "send_offer", "payload": map[string]any{"item_id": 6, "offer_price": 9}}, `"missing":["transaction_id"]`)
			ok("list_queue", map[string]any{"status": "pending"}, `"items":[]`, `"draft":2`)

			for _, name := range wantTools {
				if !used[name] {
					t.Errorf("%s was never called", name)
				}
			}

			for _, r := range describeResources() {
				res := c.result("resources/read", map[string]any{"uri": r["uri"]})
				entry := res["contents"].([]any)[0].(map[string]any)
				if entry["uri"] != r["uri"] || entry["mimeType"] != "application/json" || !json.Valid([]byte(entry["text"].(string))) {
					t.Errorf("resource %v = %v", r["uri"], entry)
				}
			}
		})
	}
}

func TestToolFailuresAreReadable(t *testing.T) {
	c := connect(t, NewHandlerBackend(newHub(t), testToken))
	tests := []struct {
		name, tool string
		args       map[string]any
		want       string
	}{
		{"missing argument", "delete_watch", nil, "name is required"},
		{"unknown argument", "search_vinted", map[string]any{"brand": "Nike"}, `unknown argument "brand"`},
		{"wrong type", "promote_deal", map[string]any{"id": "one"}, "id must be of type integer"},
		{"fraction as an integer", "promote_deal", map[string]any{"id": 1.5}, "id must be of type integer"},
		{"wrong list entry", "search_vinted", map[string]any{"brand_ids": []any{"Nike"}}, "brand_ids[0] must be of type integer"},
		{"not in the list of values", "set_proxy_mode", map[string]any{"mode": "tor"}, "mode must be one of direct, proxy"},
		{"nothing to change", "update_deal", map[string]any{"id": 1}, "at least one field"},
		{"record not found", "update_deal", map[string]any{"id": 99, "notes": "x"}, "not found"},
		{"refused by the hub", "save_watch", map[string]any{"name": "x", "auto_save_deal": true}, "resale_price"},
		{"watch not found", "delete_watch", map[string]any{"name": "nope"}, "no watch"},
		{"disallowed action", "enqueue_action", map[string]any{"action": "mass_follow", "payload": map[string]any{}}, "action must be one of"},
		{"size without a category", "lookup_vinted_filters", map[string]any{"type": "size"}, "catalog_id"},
		{"blocked by Vinted", "search_vinted", map[string]any{"query": "blocked"}, "challenge"},
		{"resting after a block", "search_vinted", map[string]any{"query": "jacket"}, "paused after a verification challenge"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c.t = t
			body, isError := c.tool(tc.tool, tc.args)
			if !isError || !strings.Contains(body, tc.want) {
				t.Fatalf("isError=%v %q, want an error containing %q", isError, body, tc.want)
			}
		})
	}
}

func TestAttachErrors(t *testing.T) {
	for _, bad := range []string{"", "127.0.0.1:8080", "ftp://host", "http://", "http://user:pass@host", "http://host/?x=1"} {
		if _, err := NewHTTPBackend(bad, ""); err == nil {
			t.Errorf("address %q was accepted", bad)
		}
	}

	hubSrv := httptest.NewServer(newHub(t))
	defer hubSrv.Close()
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" && r.URL.Path == "/stolen" {
			t.Error("the token followed a redirect")
		}
		http.Redirect(w, r, "/stolen", http.StatusFound)
	}))
	defer elsewhere.Close()
	webpage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "<html>") }))
	defer webpage.Close()

	for _, tc := range []struct{ name, url, token, want string }{
		{"wrong token", hubSrv.URL, "nope", "API token"},
		{"no token", hubSrv.URL, "", "VINTED_MONITOR_API_TOKEN"},
		{"nothing listening", closed.URL, "", "no hub is running at"},
		{"redirect", elsewhere.URL, "secret", "redirects elsewhere"},
		{"another web server", webpage.URL, "", "not JSON"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, err := NewHTTPBackend(tc.url, tc.token)
			if err != nil {
				t.Fatal(err)
			}
			body, isError := connect(t, b).tool("get_mute", nil)
			if !isError || !strings.Contains(body, tc.want) || (tc.token != "" && strings.Contains(body, tc.token)) {
				t.Fatalf("isError=%v %q, want %q", isError, body, tc.want)
			}
		})
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("pipe closed") }

func TestServeReportsAClosedOutput(t *testing.T) {
	in := bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n")
	err := NewServer(Options{Backend: NewHandlerBackend(http.NotFoundHandler(), "")}).Serve(context.Background(), in, failingWriter{})
	if err == nil || !strings.Contains(err.Error(), "pipe closed") {
		t.Fatalf("err = %v", err)
	}
}
