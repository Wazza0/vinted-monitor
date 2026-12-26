package vinted

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func makeFakeJWT(exp time.Time) string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`))
	payload := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"exp":%d}`, exp.Unix())))
	return header + "." + payload + ".sig"
}

func TestLookupMarketUSAndUK(t *testing.T) {
	uk, err := LookupMarket("uk")
	if err != nil {
		t.Fatalf("uk lookup: %v", err)
	}
	if uk.APIHost != "api.vinted.co.uk" {
		t.Fatalf("expected api.vinted.co.uk, got %q", uk.APIHost)
	}
	us, err := LookupMarket("us")
	if err != nil {
		t.Fatalf("us lookup: %v", err)
	}
	if us.APIHost != "api.www.vinted.com" {
		t.Fatalf("expected api.www.vinted.com, got %q", us.APIHost)
	}
}

func TestClientBootstrapsAndFetchesCatalog(t *testing.T) {
	var headCalls, apiCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodHead && r.URL.Path == "/":
			headCalls.Add(1)
			http.SetCookie(w, &http.Cookie{
				Name:  "access_token_web",
				Value: makeFakeJWT(time.Now().Add(time.Hour)),
				Path:  "/",
			})
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && r.URL.Path == "/svc-catalogue/items":
			apiCalls.Add(1)
			ck, err := r.Cookie("access_token_web")
			if err != nil || ck.Value == "" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(CatalogResponse{
				Items: []Item{{
					ID:    42,
					Title: "Nike Tee",
					URL:   "/items/42-nike-tee",
					Price: Money{Amount: "12.50", CurrencyCode: "GBP"},
				}},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	m, _ := LookupMarket("uk")
	client, err := NewClient(ClientConfig{
		Market:     m,
		WebBaseURL: srv.URL,
		APIBaseURL: srv.URL,
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}

	res, _, err := client.FetchCatalog(context.Background(), "page=1&per_page=10&order=newest_first")
	if err != nil {
		t.Fatalf("fetch 1: %v", err)
	}
	if len(res.Items) != 1 || res.Items[0].ID != 42 {
		t.Fatalf("unexpected items: %+v", res.Items)
	}
	if _, _, err := client.FetchCatalog(context.Background(), "page=1&per_page=10&order=newest_first"); err != nil {
		t.Fatalf("fetch 2: %v", err)
	}
	if headCalls.Load() != 1 || apiCalls.Load() != 2 {
		t.Fatalf("expected 1 bootstrap + 2 api calls, got head=%d api=%d", headCalls.Load(), apiCalls.Load())
	}
}

func TestClientRefreshesExpiringTokenAndDetectsChallenge(t *testing.T) {
	var refreshCalls atomic.Int32
	var sendChallenge atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sendChallenge.Load() {
			w.Header().Set("Cf-Mitigated", "challenge")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch {
		case r.Method == http.MethodHead && r.URL.Path == "/":
			http.SetCookie(w, &http.Cookie{
				Name:  "access_token_web",
				Value: makeFakeJWT(time.Now().Add(30 * time.Second)),
				Path:  "/",
			})
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/web/api/auth/refresh":
			refreshCalls.Add(1)
			http.SetCookie(w, &http.Cookie{
				Name:  "access_token_web",
				Value: makeFakeJWT(time.Now().Add(time.Hour)),
				Path:  "/",
			})
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && r.URL.Path == "/svc-catalogue/items":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"items":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	m, _ := LookupMarket("uk")
	client, err := NewClient(ClientConfig{
		Market:        m,
		WebBaseURL:    srv.URL,
		APIBaseURL:    srv.URL,
		RefreshMargin: 2 * time.Minute,
		HTTPClient:    srv.Client(),
	})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}

	if _, _, err := client.FetchCatalog(context.Background(), "page=1&per_page=10&order=newest_first"); err != nil {
		t.Fatalf("initial fetch: %v", err)
	}
	if _, _, err := client.FetchCatalog(context.Background(), "page=1&per_page=10&order=newest_first"); err != nil {
		t.Fatalf("refresh fetch: %v", err)
	}
	if refreshCalls.Load() != 1 {
		t.Fatalf("expected 1 refresh call, got %d", refreshCalls.Load())
	}

	sendChallenge.Store(true)
	_, _, err = client.FetchCatalog(context.Background(), "page=1&per_page=10&order=newest_first")
	var chErr *ChallengeError
	if !errors.As(err, &chErr) {
		t.Fatalf("expected ChallengeError, got %v", err)
	}
}

func TestClientCatalogEndpoint(t *testing.T) {
	us, err := LookupMarket("us")
	if err != nil {
		t.Fatalf("us lookup: %v", err)
	}
	c1, err := NewClient(ClientConfig{Market: us})
	if err != nil {
		t.Fatalf("new us client: %v", err)
	}
	if got := c1.CatalogEndpoint(); got != "https://api.www.vinted.com/svc-catalogue/items" {
		t.Fatalf("unexpected US endpoint: %q", got)
	}

	uk, _ := LookupMarket("uk")
	c2, err := NewClient(ClientConfig{Market: uk, APIBaseURL: "http://127.0.0.1:9999/"})
	if err != nil {
		t.Fatalf("new override client: %v", err)
	}
	if got := c2.CatalogEndpoint(); got != "http://127.0.0.1:9999/svc-catalogue/items" {
		t.Fatalf("unexpected overridden endpoint: %q", got)
	}
}

func TestFetchCatalogDetailedMetricsAndErrors(t *testing.T) {
	var mode atomic.Int32 // 0=ok, 1=429, 2=bad-json, 3=challenge
	const okPayload = `{"items":[{"id":7,"title":"Cap","url":"/items/7"}]}`
	const errPayload = `{"error":"rate limited"}`
	const badJSON = `{not-valid-json`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead && r.URL.Path == "/" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/svc-catalogue/items" {
			switch mode.Load() {
			case 0:
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(okPayload))
			case 1:
				w.Header().Set("Retry-After", "3")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(errPayload))
			case 2:
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(badJSON))
			case 3:
				w.Header().Set("Cf-Mitigated", "challenge")
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte("challenge"))
			}
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	m, _ := LookupMarket("uk")
	client, err := NewClient(ClientConfig{
		Market:     m,
		WebBaseURL: srv.URL,
		APIBaseURL: srv.URL,
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}

	// 200 OK
	res, metrics, err := client.FetchCatalogDetailed(context.Background(), "page=1&per_page=24")
	if err != nil {
		t.Fatalf("200 fetch: %v", err)
	}
	if len(res.Items) != 1 || metrics.StatusCode != http.StatusOK || metrics.ResponseBytes != len(okPayload) {
		t.Fatalf("unexpected 200 metrics: items=%d metrics=%+v", len(res.Items), metrics)
	}

	// 429 APIError
	mode.Store(1)
	_, metrics, err = client.FetchCatalogDetailed(context.Background(), "page=1&per_page=24")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusTooManyRequests || apiErr.RetryAfter != 3*time.Second {
		t.Fatalf("expected 429 APIError, got %v", err)
	}
	if metrics.StatusCode != http.StatusTooManyRequests || metrics.ResponseBytes != len(errPayload) {
		t.Fatalf("unexpected 429 metrics: %+v", metrics)
	}

	// Decode error -> StatusCode 0, ResponseBytes populated
	mode.Store(2)
	_, metrics, err = client.FetchCatalogDetailed(context.Background(), "page=1&per_page=24")
	if err == nil {
		t.Fatal("expected decode error")
	}
	if metrics.StatusCode != 0 || metrics.ResponseBytes != len(badJSON) {
		t.Fatalf("expected StatusCode=0 and ResponseBytes=%d on decode error, got %+v", len(badJSON), metrics)
	}

	// ChallengeError
	mode.Store(3)
	_, metrics, err = client.FetchCatalogDetailed(context.Background(), "page=1&per_page=24")
	var chErr *ChallengeError
	if !errors.As(err, &chErr) {
		t.Fatalf("expected ChallengeError, got %v", err)
	}
	if metrics.StatusCode != http.StatusForbidden {
		t.Fatalf("expected StatusCode=403 on challenge, got %+v", metrics)
	}

	// Transport/context cancel error -> StatusCode 0
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	_, metrics, err = client.FetchCatalogDetailed(canceledCtx, "page=1&per_page=24")
	if err == nil || metrics.StatusCode != 0 || metrics.ResponseBytes != 0 {
		t.Fatalf("expected transport error with zero metrics, got err=%v metrics=%+v", err, metrics)
	}
}

func TestFetchCatalogDetailedSessionFailureStatusCode(t *testing.T) {
	var headStatus atomic.Int32
	var headChallenge atomic.Bool
	headStatus.Store(http.StatusServiceUnavailable)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead && r.URL.Path == "/" {
			if headChallenge.Load() {
				w.Header().Set("Cf-Mitigated", "challenge")
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.WriteHeader(int(headStatus.Load()))
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/web/api/auth/refresh" {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/svc-catalogue/items" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	m, _ := LookupMarket("uk")
	client, err := NewClient(ClientConfig{
		Market:     m,
		WebBaseURL: srv.URL,
		APIBaseURL: srv.URL,
		HTTPClient: srv.Client(),
	})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}

	// ensureSession fails with 503 APIError
	_, metrics, err := client.FetchCatalogDetailed(context.Background(), "page=1")
	var apiErr *APIError
	if !errors.As(err, &apiErr) || metrics.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 from bootstrap failure, got err=%v metrics=%+v", err, metrics)
	}

	// ensureSession fails with 403 ChallengeError
	headChallenge.Store(true)
	_, metrics, err = client.FetchCatalogDetailed(context.Background(), "page=1")
	var chErr *ChallengeError
	if !errors.As(err, &chErr) || metrics.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 challenge from bootstrap failure, got err=%v metrics=%+v", err, metrics)
	}

	// Bootstrap succeeds, GET returns 401, then refreshOrBootstrap hits 502 on refresh+bootstrap.
	var headCalls atomic.Int32
	var refreshChallenge atomic.Bool
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodHead && r.URL.Path == "/":
			if headCalls.Add(1) == 1 {
				http.SetCookie(w, &http.Cookie{
					Name:  "access_token_web",
					Value: makeFakeJWT(time.Now().Add(time.Hour)),
					Path:  "/",
				})
				w.WriteHeader(http.StatusOK)
			} else {
				w.WriteHeader(http.StatusBadGateway)
			}
		case r.Method == http.MethodPost && r.URL.Path == "/web/api/auth/refresh":
			if refreshChallenge.Load() {
				w.Header().Set("Cf-Mitigated", "challenge")
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.WriteHeader(http.StatusTooManyRequests)
		case r.Method == http.MethodGet && r.URL.Path == "/svc-catalogue/items":
			w.WriteHeader(http.StatusUnauthorized)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv2.Close()

	c2, err := NewClient(ClientConfig{
		Market:     m,
		WebBaseURL: srv2.URL,
		APIBaseURL: srv2.URL,
		HTTPClient: srv2.Client(),
	})
	if err != nil {
		t.Fatalf("new c2: %v", err)
	}

	// Age lastBootstrap past the 2s debounce window after initial bootstrap so
	// refreshOrBootstrap exercises the fallback bootstrap error path.
	if err := c2.bootstrap(context.Background()); err != nil {
		t.Fatalf("initial bootstrap: %v", err)
	}
	c2.mu.Lock()
	c2.lastBootstrap = time.Now().Add(-5 * time.Second)
	c2.mu.Unlock()

	_, metrics, err = c2.FetchCatalogDetailed(context.Background(), "page=1")
	if !errors.As(err, &apiErr) || metrics.StatusCode != http.StatusBadGateway {
		t.Fatalf("expected 502 status from refreshOrBootstrap failure, got err=%v metrics=%+v", err, metrics)
	}

	// Challenge from refresh during 401 retry propagates ChallengeError and 403 status.
	refreshChallenge.Store(true)
	_, metrics, err = c2.FetchCatalogDetailed(context.Background(), "page=1")
	if !errors.As(err, &chErr) || metrics.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 challenge from refreshOrBootstrap failure, got err=%v metrics=%+v", err, metrics)
	}

	// Expiring token in ensureSession -> refresh returns ChallengeError -> StatusCode 403.
	c2.mu.Lock()
	c2.tokenExpiresAt = time.Now().Add(10 * time.Second)
	c2.mu.Unlock()
	_, metrics, err = c2.FetchCatalogDetailed(context.Background(), "page=1")
	if !errors.As(err, &chErr) || metrics.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 challenge from ensureSession refresh failure, got err=%v metrics=%+v", err, metrics)
	}
}

func TestClientEdgeBearerGzipWireBytesAndFallback(t *testing.T) {
	token := makeFakeJWT(time.Now().Add(time.Hour))
	var edgeCalls, marketCalls atomic.Int32
	var failEdge atomic.Bool

	webAndMarketSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodHead && r.URL.Path == "/":
			http.SetCookie(w, &http.Cookie{
				Name:  "access_token_web",
				Value: token,
				Path:  "/",
			})
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && r.URL.Path == "/svc-catalogue/items":
			marketCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"items":[{"id":99,"title":"Market Fallback","url":"/items/99"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer webAndMarketSrv.Close()

	// Build a large gzip payload so compressed wire bytes are dramatically smaller than raw JSON.
	rawJSON := fmt.Sprintf(`{"items":[{"id":88,"title":"Edge Item %s","url":"/items/88"}],"pagination":{"current_page":1,"per_page":24,"time":1700000123}}`, strings.Repeat("A", 2048))
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	_, _ = gw.Write([]byte(rawJSON))
	_ = gw.Close()
	compressed := gzBuf.Bytes()

	edgeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/svc-catalogue/items" {
			edgeCalls.Add(1)
			if r.Header.Get("Authorization") != "Bearer "+token {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
				w.WriteHeader(http.StatusNotAcceptable)
				return
			}
			if failEdge.Load() {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Encoding", "gzip")
			_, _ = w.Write(compressed)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer edgeSrv.Close()

	m, _ := LookupMarket("uk")
	client, err := NewClient(ClientConfig{
		Market:     m,
		UseEdge:    true,
		WebBaseURL: webAndMarketSrv.URL,
		EdgeURL:    edgeSrv.URL,
	})
	if err != nil {
		t.Fatalf("new edge client: %v", err)
	}
	// Point fallback market host to the local mock server.
	client.marketAPIBaseURL = webAndMarketSrv.URL

	if got := client.CatalogEndpoint(); got != edgeSrv.URL+"/svc-catalogue/items" {
		t.Fatalf("expected edge endpoint, got %q", got)
	}

	res, metrics, err := client.FetchCatalogDetailed(context.Background(), "page=1&per_page=24&order=newest_first")
	if err != nil {
		t.Fatalf("edge gzip fetch: %v", err)
	}
	if len(res.Items) != 1 || res.Items[0].ID != 88 || res.Pagination.Time != 1700000123 {
		t.Fatalf("unexpected edge response: %+v", res)
	}
	if metrics.ResponseBytes != len(compressed) || metrics.ResponseBytes >= len(rawJSON)/2 {
		t.Fatalf("expected compressed wire bytes %d (raw=%d), got %d", len(compressed), len(rawJSON), metrics.ResponseBytes)
	}

	// Simulate edge 502 -> client must automatically fall back to market host and succeed.
	failEdge.Store(true)
	res2, _, err := client.FetchCatalogDetailed(context.Background(), "page=1&per_page=24&order=newest_first")
	if err != nil {
		t.Fatalf("fallback fetch: %v", err)
	}
	if len(res2.Items) != 1 || res2.Items[0].ID != 99 {
		t.Fatalf("unexpected fallback items: %+v", res2.Items)
	}
	if got := client.CatalogEndpoint(); got != webAndMarketSrv.URL+"/svc-catalogue/items" {
		t.Fatalf("expected endpoint switched to market fallback, got %q", got)
	}
	if edgeCalls.Load() != 2 || marketCalls.Load() != 1 {
		t.Fatalf("expected edge=2 market=1, got edge=%d market=%d", edgeCalls.Load(), marketCalls.Load())
	}
}
