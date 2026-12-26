package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const maxReplyBytes = 32 << 20

// Backend sends one request to the hub's HTTP API and returns its JSON reply. Error replies
// come back as an *APIError.
type Backend interface {
	Call(ctx context.Context, method, path string, body any) ([]byte, error)
}

// APIError is an error reply from the hub.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string { return e.Message }

func newRequest(ctx context.Context, method, target string, body any, token string) (*http.Request, error) {
	var payload io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		payload = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, payload)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return req, nil
}

func checkReply(status int, data []byte) ([]byte, error) {
	if status < http.StatusBadRequest {
		return data, nil
	}
	var reply struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(data, &reply) != nil || reply.Error == "" {
		reply.Error = fmt.Sprintf("the hub answered HTTP %d", status)
	}
	return nil, &APIError{Status: status, Message: reply.Error}
}

// --- In-process hub ---

type handlerBackend struct {
	handler http.Handler
	token   string
}

// NewHandlerBackend calls a hub that runs in this process, without opening a port.
func NewHandlerBackend(handler http.Handler, token string) Backend {
	return &handlerBackend{handler: handler, token: token}
}

func (b *handlerBackend) Call(ctx context.Context, method, path string, body any) ([]byte, error) {
	req, err := newRequest(ctx, method, "http://hub.internal"+path, body, b.token)
	if err != nil {
		return nil, err
	}
	reply := replyBuffer{header: make(http.Header), status: http.StatusOK}
	b.handler.ServeHTTP(&reply, req)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return checkReply(reply.status, reply.body.Bytes())
}

// replyBuffer collects a handler's reply in memory.
type replyBuffer struct {
	header http.Header
	body   bytes.Buffer
	status int
	wrote  bool
}

func (r *replyBuffer) Header() http.Header { return r.header }

func (r *replyBuffer) WriteHeader(status int) {
	if !r.wrote {
		r.status, r.wrote = status, true
	}
}

func (r *replyBuffer) Write(p []byte) (int, error) {
	r.wrote = true
	return r.body.Write(p)
}

// --- Running hub ---

type httpBackend struct {
	base   string
	token  string
	client *http.Client
}

// NewHTTPBackend calls a hub that is already running at baseURL.
func NewHTTPBackend(baseURL, token string) (Backend, error) {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("MCP hub address must look like http://127.0.0.1:8080, got %q", baseURL)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("MCP hub address must not contain a user, query or fragment")
	}
	return &httpBackend{
		base:  strings.TrimRight(u.String(), "/"),
		token: token,
		client: &http.Client{
			Timeout: callTimeout,
			// The hub never redirects, and following one could hand the token to another host.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport: &http.Transport{
				DialContext:     (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
				IdleConnTimeout: 60 * time.Second,
			},
		},
	}, nil
}

func (b *httpBackend) Call(ctx context.Context, method, path string, body any) ([]byte, error) {
	req, err := newRequest(ctx, method, b.base+path, body, b.token)
	if err != nil {
		return nil, err
	}
	resp, err := b.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var opErr *net.OpError
		if errors.As(err, &opErr) && opErr.Op == "dial" {
			return nil, fmt.Errorf("no hub is running at %s; start vinted-monitor there first", b.base)
		}
		return nil, fmt.Errorf("could not reach the hub at %s: %w", b.base, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxReplyBytes))
	if err != nil {
		return nil, fmt.Errorf("could not read the hub's reply: %w", err)
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return nil, &APIError{Status: resp.StatusCode, Message: "the hub refused the API token; set -api-token or VINTED_MONITOR_API_TOKEN to the token it was started with"}
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return nil, &APIError{Status: resp.StatusCode, Message: fmt.Sprintf("%s redirects elsewhere; use the hub's own address", b.base)}
	}
	return checkReply(resp.StatusCode, data)
}
