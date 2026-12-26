// Package mcp serves the Vinted Monitor Hub to AI agents over the Model Context Protocol:
// JSON-RPC 2.0 on stdin and stdout, one message per line. Every tool is a thin layer over the
// hub's own HTTP API, so an agent has the same checks and limits as the dashboard, whether
// the hub runs in this process or elsewhere.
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
	"slices"
	"sync"
	"time"
)

const (
	serverName  = "vinted-monitor"
	serverTitle = "Vinted Monitor Hub"

	// modernVersion has no handshake: each request names its version in _meta.
	modernVersion = "2026-07-28"

	maxConcurrentCalls = 8
	callTimeout        = 90 * time.Second
	// drainTimeout is how long running calls may finish after the client closes stdin.
	drainTimeout = 10 * time.Second
	listTTL      = time.Hour
)

// legacyVersions are the revisions that open with initialize, newest first.
var legacyVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

const instructions = "Vinted Monitor Hub watches Vinted for new listings and tracks deals, stock and sales. " +
	"Resolve brand, category and size names with lookup_vinted_filters before using their IDs. " +
	"Try a watch with preview_watch before save_watch. " +
	"Actions on Vinted are only ever drafted with enqueue_action: the user approves and runs them. " +
	"If a call reports that a connection is paused, wait for the time it gives instead of retrying."

// JSON-RPC and MCP error codes.
const (
	codeParse              = -32700
	codeInvalidRequest     = -32600
	codeMethodNotFound     = -32601
	codeInvalidParams      = -32602
	codeInternal           = -32603
	codeUnsupportedVersion = -32022
)

// Options configures a Server.
type Options struct {
	Backend Backend
	Version string
	Logger  *slog.Logger
}

// Server answers MCP requests by calling a Backend.
type Server struct {
	backend Backend
	version string
	logger  *slog.Logger
}

// NewServer creates an MCP server for the hub behind opts.Backend.
func NewServer(opts Options) *Server {
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.Version == "" {
		opts.Version = "dev"
	}
	return &Server{backend: opts.Backend, version: opts.Version, logger: opts.Logger}
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func (e *rpcError) Error() string { return e.Message }

// requestMeta is the part of _meta that newer clients put on every request.
type requestMeta struct {
	Meta struct {
		Version string `json:"io.modelcontextprotocol/protocolVersion"`
	} `json:"_meta"`
}

// connection is the state of one Serve call.
type connection struct {
	server *Server
	out    io.Writer
	outMu  sync.Mutex
	outErr error

	calls   sync.WaitGroup
	slots   chan struct{}
	mu      sync.Mutex
	running map[string]context.CancelFunc
}

// Serve answers requests until in is closed or ctx ends. Only protocol messages are written
// to out.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	c := &connection{
		server:  s,
		out:     out,
		slots:   make(chan struct{}, maxConcurrentCalls),
		running: make(map[string]context.CancelFunc),
	}

	// Reading in its own goroutine lets a shutdown signal end Serve while stdin stays open.
	lines, readErr := make(chan []byte), make(chan error, 1)
	go func() {
		defer close(lines)
		r := bufio.NewReader(in)
		for {
			line, err := r.ReadBytes('\n')
			if line = bytes.TrimSpace(line); len(line) > 0 {
				select {
				case lines <- line:
				case <-ctx.Done():
					return
				}
			}
			if err != nil {
				if !errors.Is(err, io.EOF) {
					readErr <- err
				}
				return
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return nil
		case line, open := <-lines:
			if !open {
				c.drain(cancel)
				select {
				case err := <-readErr:
					return fmt.Errorf("read MCP input: %w", err)
				default:
					return c.writeError()
				}
			}
			c.receive(ctx, line)
			if err := c.writeError(); err != nil {
				return err
			}
		}
	}
}

// drain waits for running calls, so that piped input still gets every answer.
func (c *connection) drain(cancel context.CancelFunc) {
	done := make(chan struct{})
	go func() {
		c.calls.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(drainTimeout):
		cancel()
		<-done
	}
}

func (c *connection) writeError() error {
	c.outMu.Lock()
	defer c.outMu.Unlock()
	if c.outErr != nil {
		return fmt.Errorf("write MCP output: %w", c.outErr)
	}
	return nil
}

func (c *connection) write(v any) {
	data, err := json.Marshal(v)
	if err != nil {
		c.server.logger.Error("could not encode an MCP message", "error", err)
		return
	}
	c.outMu.Lock()
	defer c.outMu.Unlock()
	if _, err := c.out.Write(append(data, '\n')); err != nil && c.outErr == nil {
		c.outErr = err
	}
}

func (c *connection) receive(ctx context.Context, line []byte) {
	if line[0] != '[' {
		if resp := c.message(ctx, line, true); resp != nil {
			c.write(resp)
		}
		return
	}
	// Protocol 2025-03-26 allows batches, which are answered together.
	var batch []json.RawMessage
	if err := json.Unmarshal(line, &batch); err != nil {
		c.write(failure(nil, &rpcError{Code: codeParse, Message: "Parse error"}))
		return
	}
	if len(batch) == 0 {
		c.write(failure(nil, &rpcError{Code: codeInvalidRequest, Message: "Invalid Request"}))
		return
	}
	var replies []*response
	for _, raw := range batch {
		if resp := c.message(ctx, raw, false); resp != nil {
			replies = append(replies, resp)
		}
	}
	if len(replies) > 0 {
		c.write(replies)
	}
}

// message handles one JSON-RPC message. It returns the reply, or nil when there is none or
// when the call goes on in the background, which needs async.
func (c *connection) message(ctx context.Context, raw []byte, async bool) *response {
	var req request
	if err := json.Unmarshal(raw, &req); err != nil {
		if !json.Valid(raw) {
			return failure(nil, &rpcError{Code: codeParse, Message: "Parse error"})
		}
		return failure(nil, &rpcError{Code: codeInvalidRequest, Message: "Invalid Request"})
	}
	if req.Method == "" {
		if req.ID != nil && !isReply(raw) {
			return failure(req.ID, &rpcError{Code: codeInvalidRequest, Message: "Invalid Request: method is required"})
		}
		return nil // A reply to something this server never asked.
	}
	if req.ID == nil {
		c.notification(req)
		return nil
	}
	if req.JSONRPC != "2.0" || !validID(req.ID) {
		return failure(nil, &rpcError{Code: codeInvalidRequest, Message: "Invalid Request"})
	}

	var meta requestMeta
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &meta); err != nil {
			return failure(req.ID, &rpcError{Code: codeInvalidParams, Message: "Invalid params: expected an object"})
		}
	}
	version := meta.Meta.Version
	if version != "" && version != modernVersion {
		return failure(req.ID, &rpcError{
			Code: codeUnsupportedVersion, Message: "Unsupported protocol version",
			Data: map[string]any{"supported": []string{modernVersion}, "requested": version},
		})
	}
	modern := version != ""

	if async && (req.Method == "tools/call" || req.Method == "resources/read") {
		c.background(ctx, req, modern)
		return nil
	}
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	return c.server.answer(callCtx, req, modern)
}

// background runs a slow request without holding up pings, cancellations or other calls.
func (c *connection) background(ctx context.Context, req request, modern bool) {
	callCtx, cancel := context.WithTimeout(ctx, callTimeout)
	id := string(req.ID)
	c.mu.Lock()
	c.running[id] = cancel
	c.mu.Unlock()

	c.calls.Add(1)
	go func() {
		defer c.calls.Done()
		defer cancel()
		var resp *response
		select {
		case c.slots <- struct{}{}:
			resp = c.server.answer(callCtx, req, modern)
			<-c.slots
		case <-callCtx.Done():
			resp = failure(req.ID, &rpcError{Code: codeInternal, Message: "The request timed out"})
		}
		c.mu.Lock()
		_, wanted := c.running[id]
		delete(c.running, id)
		c.mu.Unlock()
		if wanted {
			c.write(resp)
		}
	}()
}

func (c *connection) notification(req request) {
	if req.Method != "notifications/cancelled" {
		return
	}
	var params struct {
		RequestID json.RawMessage `json:"requestId"`
	}
	if json.Unmarshal(req.Params, &params) != nil {
		return
	}
	id := string(params.RequestID)
	c.mu.Lock()
	defer c.mu.Unlock()
	if cancel, ok := c.running[id]; ok {
		delete(c.running, id) // A cancelled request gets no answer.
		cancel()
	}
}

// validID accepts strings and numbers, the only ID types MCP allows.
func validID(id json.RawMessage) bool {
	return len(id) > 0 && (id[0] == '"' || id[0] == '-' || (id[0] >= '0' && id[0] <= '9'))
}

func isReply(raw []byte) bool {
	var reply struct {
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	return json.Unmarshal(raw, &reply) == nil && (reply.Result != nil || reply.Error != nil)
}

func failure(id json.RawMessage, err *rpcError) *response {
	if id == nil {
		id = json.RawMessage("null")
	}
	return &response{JSONRPC: "2.0", ID: id, Error: err}
}

// answer runs one request to completion.
func (s *Server) answer(ctx context.Context, req request, modern bool) (resp *response) {
	defer func() {
		if p := recover(); p != nil {
			s.logger.Error("MCP request panicked", "method", req.Method, "panic", p)
			resp = failure(req.ID, &rpcError{Code: codeInternal, Message: "Internal error"})
		}
	}()
	result, err := s.route(ctx, req)
	if err != nil {
		var rpcErr *rpcError
		if !errors.As(err, &rpcErr) {
			rpcErr = &rpcError{Code: codeInternal, Message: err.Error()}
		}
		return failure(req.ID, rpcErr)
	}
	if modern {
		result["resultType"] = "complete"
		switch req.Method {
		case "tools/list", "resources/list", "resources/templates/list":
			result["ttlMs"], result["cacheScope"] = listTTL.Milliseconds(), "public"
		case "resources/read":
			result["ttlMs"], result["cacheScope"] = 0, "private"
		}
	}
	return &response{JSONRPC: "2.0", ID: req.ID, Result: result}
}

func (s *Server) route(ctx context.Context, req request) (map[string]any, error) {
	switch req.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if err := decodeParams(req.Params, &params); err != nil {
			return nil, err
		}
		version := params.ProtocolVersion
		if !slices.Contains(legacyVersions, version) {
			version = legacyVersions[0]
		}
		return map[string]any{
			"protocolVersion": version,
			"capabilities":    capabilities(),
			"serverInfo":      map[string]any{"name": serverName, "title": serverTitle, "version": s.version},
			"instructions":    instructions,
		}, nil

	case "server/discover":
		return map[string]any{
			"resultType":        "complete",
			"supportedVersions": []string{modernVersion},
			"capabilities":      capabilities(),
			"instructions":      instructions,
			"ttlMs":             listTTL.Milliseconds(),
			"cacheScope":        "public",
			"_meta": map[string]any{
				"io.modelcontextprotocol/serverInfo": map[string]any{"name": serverName, "title": serverTitle, "version": s.version},
			},
		}, nil

	case "ping":
		return map[string]any{}, nil

	case "tools/list":
		return map[string]any{"tools": describeTools()}, nil

	case "tools/call":
		return s.callTool(ctx, req.Params)

	case "resources/list":
		return map[string]any{"resources": describeResources()}, nil

	case "resources/templates/list":
		return map[string]any{"resourceTemplates": []any{}}, nil

	case "resources/read":
		return s.readResource(ctx, req.Params)
	}
	return nil, &rpcError{Code: codeMethodNotFound, Message: "Method not found: " + req.Method}
}

func capabilities() map[string]any {
	return map[string]any{"tools": map[string]any{}, "resources": map[string]any{}}
}

// decodeParams reads numbers as json.Number, so large item IDs keep every digit.
func decodeParams(raw json.RawMessage, dst any) error {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(dst); err != nil {
		return &rpcError{Code: codeInvalidParams, Message: "Invalid params: " + err.Error()}
	}
	return nil
}
