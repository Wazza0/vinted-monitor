package vinted

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	cloudflarePage = `<!DOCTYPE html><html><head><title>Just a moment...</title></head><body><script src="/cdn-cgi/challenge-platform/h/b/orchestrate/chl_page/v1"></script></body></html>`
	dataDomeJSON   = `{"url":"https://geo.captcha-delivery.com/captcha/?initialCid=abc"}`
	plainPage      = `<html><body>Access denied</body></html>`
)

// reply is one scripted response from the fake marketplace.
type reply struct {
	status int
	header map[string]string
	body   string
}

func (r reply) write(w http.ResponseWriter) {
	for k, v := range r.header {
		w.Header().Set(k, v)
	}
	w.WriteHeader(r.status)
	_, _ = io.WriteString(w, r.body)
}

const emptyCatalogue = `{"items":[],"pagination":{"current_page":1}}`

var okReply = reply{200, map[string]string{"Content-Type": "application/json"}, emptyCatalogue}

// fakeVinted serves scripted replies and counts what it was asked for.
type fakeVinted struct {
	*httptest.Server
	mu                          sync.Mutex
	home, refresh, catalogue    reply
	homeN, refreshN, catalogueN atomic.Int32
}

func newFakeVinted(t *testing.T) *fakeVinted {
	t.Helper()
	f := &fakeVinted{home: reply{status: 200}, refresh: reply{status: 200}, catalogue: okReply}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		home, refresh, catalogue := f.home, f.refresh, f.catalogue
		f.mu.Unlock()
		switch r.URL.Path {
		case "/":
			f.homeN.Add(1)
			if home.status == 200 {
				http.SetCookie(w, &http.Cookie{Name: "access_token_web", Value: makeFakeJWT(time.Now().Add(time.Hour)), Path: "/"})
			}
			home.write(w)
		case "/web/api/auth/refresh":
			f.refreshN.Add(1)
			refresh.write(w)
		default:
			f.catalogueN.Add(1)
			catalogue.write(w)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeVinted) set(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

func (f *fakeVinted) client(t *testing.T) *Client {
	t.Helper()
	uk, _ := LookupMarket("uk")
	c, err := NewClient(ClientConfig{Market: uk, WebBaseURL: f.URL, APIBaseURL: f.URL, HTTPClient: f.Server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestBlockClassification(t *testing.T) {
	html := map[string]string{"Content-Type": "text/html; charset=utf-8"}
	json := map[string]string{"Content-Type": "application/json"}
	inTwoMinutes := time.Now().Add(2 * time.Minute).UTC().Format(http.TimeFormat)

	for _, tc := range []struct {
		name       string
		reply      reply
		kind       BlockKind
		provider   string
		retryAfter time.Duration
	}{
		{"cloudflare header", reply{403, map[string]string{"Cf-Mitigated": "challenge", "Retry-After": "90"}, ""}, BlockCloudflare, ProviderCloudflare, 90 * time.Second},
		{"cloudflare page on 403", reply{403, html, cloudflarePage}, BlockCloudflare, ProviderCloudflare, 0},
		{"cloudflare page on 503", reply{503, html, cloudflarePage}, BlockCloudflare, ProviderCloudflare, 0},
		{"cloudflare page on 200", reply{200, html, cloudflarePage}, BlockCloudflare, ProviderCloudflare, 0},
		{"datadome JSON", reply{403, json, dataDomeJSON}, BlockDataDome, ProviderDataDome, 0},
		{"datadome block header", reply{403, map[string]string{"X-DD-B": "1"}, ""}, BlockDataDome, ProviderDataDome, 0},
		{"datadome header", reply{403, map[string]string{"X-DataDome": "protected"}, ""}, BlockDataDome, ProviderDataDome, 0},
		{"datadome cookie", reply{403, map[string]string{"Set-Cookie": "datadome=abc; Path=/"}, ""}, BlockDataDome, ProviderDataDome, 0},
		{"web page on 200", reply{200, html, plainPage}, BlockHTML, ProviderWAFHTML, 0},
		{"web page on 200 without a content type", reply{200, map[string]string{"Content-Type": ""}, plainPage}, BlockHTML, ProviderWAFHTML, 0},
		{"web page on 403", reply{403, html, plainPage}, BlockHTML, ProviderWAFHTML, 0},
		{"web page on 503", reply{503, html, plainPage}, BlockHTML, ProviderWAFHTML, 0},
		{"429 in seconds", reply{429, map[string]string{"Retry-After": "45"}, ""}, BlockRateLimit, "", 45 * time.Second},
		{"429 with a date", reply{429, map[string]string{"Retry-After": inTwoMinutes}, ""}, BlockRateLimit, "", 2 * time.Minute},
		{"429 with a web page", reply{429, html, plainPage}, BlockRateLimit, "", 0},
		{"API code on 200", reply{200, json, `{"code":106,"message":"Access denied"}`}, BlockSoft, "", 0},
		{"cut-off body", reply{200, json, `{"items":[{"id":1`}, BlockSoft, "", 0},
		{"empty body", reply{200, json, ``}, BlockSoft, "", 0},
		{"refused token", reply{403, map[string]string{"Set-Cookie": "datadome=abc; Path=/"}, `{"code":100,"message_code":"invalid_authentication_token"}`}, BlockAuth, "", 0},

		// Ordinary responses must not be mistaken for blocks.
		{"healthy response with datadome's cookie", reply{200, map[string]string{"Set-Cookie": "datadome=abc", "X-DataDome": "protected"}, emptyCatalogue}, BlockNone, "", 0},
		{"zero code", reply{200, json, `{"items":[],"code":0}`}, BlockNone, "", 0},
		{"code that is not a number", reply{200, json, `{"items":[],"code":"ok"}`}, BlockNone, "", 0},
		{"gateway outage page", reply{502, html, plainPage}, BlockNone, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeVinted(t)
			f.catalogue = tc.reply
			_, _, err := f.client(t).FetchCatalogDetailed(context.Background(), "page=1")
			if got := ClassifyBlock(err); got != tc.kind {
				t.Fatalf("kind = %q, want %q (error %v)", got, tc.kind, err)
			}
			if got := ChallengeProvider(err); got != tc.provider {
				t.Fatalf("provider = %q, want %q", got, tc.provider)
			}
			if got := RetryAfterOf(err); got.Round(5*time.Second) != tc.retryAfter {
				t.Fatalf("retry after = %s, want %s", got, tc.retryAfter)
			}
			if tc.kind.IsChallenge() && f.catalogueN.Load() != 1 {
				t.Fatalf("a challenge was retried: %d requests", f.catalogueN.Load())
			}
			if err != nil && strings.Contains(err.Error(), "captcha-delivery.com/captcha") {
				t.Fatalf("error quotes the challenge page: %v", err)
			}
		})
	}
}

func TestChallengeErrorKeepsItsOldShape(t *testing.T) {
	err := error(&ChallengeError{StatusCode: 403})
	var chErr *ChallengeError
	if !errors.As(err, &chErr) || chErr.StatusCode != 403 {
		t.Fatal("errors.As no longer finds ChallengeError")
	}
	if got, want := err.Error(), "vinted returned verification challenge (HTTP 403); pausing"; got != want {
		t.Fatalf("message = %q, want %q", got, want)
	}
	if ClassifyBlock(err) != BlockChallenge || ChallengeProvider(err) != ProviderUnknown {
		t.Fatalf("a provider-less challenge should be unknown, got %q %q", ClassifyBlock(err), ChallengeProvider(err))
	}
}

func TestGzippedChallengePageIsRecognised(t *testing.T) {
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	_, _ = gw.Write([]byte(cloudflarePage))
	_ = gw.Close()
	for _, status := range []int{200, 403} {
		f := newFakeVinted(t)
		f.catalogue = reply{status, map[string]string{"Content-Type": "text/html", "Content-Encoding": "gzip"}, buf.String()}
		_, metrics, err := f.client(t).FetchCatalogDetailed(context.Background(), "page=1")
		if ClassifyBlock(err) != BlockCloudflare || metrics.StatusCode != status {
			t.Fatalf("HTTP %d: got %v with metrics %+v", status, err, metrics)
		}
	}
}

func TestSessionRequestsDetectChallenges(t *testing.T) {
	html := map[string]string{"Content-Type": "text/html"}

	t.Run("bootstrap", func(t *testing.T) {
		for want, r := range map[BlockKind]reply{
			BlockDataDome:  {403, map[string]string{"X-DD-B": "1"}, ""},
			BlockHTML:      {503, html, ""},
			BlockRateLimit: {429, map[string]string{"Retry-After": "30"}, ""},
		} {
			f := newFakeVinted(t)
			f.home = r
			_, _, err := f.client(t).FetchCatalogDetailed(context.Background(), "page=1")
			if ClassifyBlock(err) != want || f.catalogueN.Load() != 0 {
				t.Fatalf("got %v after %d catalogue requests, want %q and none", err, f.catalogueN.Load(), want)
			}
		}
	})

	t.Run("a normal HTML home page is fine", func(t *testing.T) {
		f := newFakeVinted(t)
		f.home = reply{200, html, ""}
		if _, _, err := f.client(t).FetchCatalogDetailed(context.Background(), "page=1"); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("a challenged refresh stops, then starts a new session", func(t *testing.T) {
		f := newFakeVinted(t)
		c := f.client(t)
		if _, _, err := c.FetchCatalogDetailed(context.Background(), "page=1"); err != nil {
			t.Fatal(err)
		}
		f.set(func() { f.refresh = reply{403, html, plainPage} })
		for range 2 {
			c.mu.Lock()
			c.tokenExpiresAt = time.Now()
			c.mu.Unlock()
			if _, _, err := c.FetchCatalogDetailed(context.Background(), "page=1"); ClassifyBlock(err) != BlockHTML {
				t.Fatalf("expected waf_html from refresh, got %v", err)
			}
		}
		if f.homeN.Load() != 1 || f.catalogueN.Load() != 1 {
			t.Fatalf("kept sending after a challenge: home=%d catalogue=%d", f.homeN.Load(), f.catalogueN.Load())
		}
		c.mu.Lock()
		c.lastBootstrap = time.Time{}
		c.mu.Unlock()
		if _, _, err := c.FetchCatalogDetailed(context.Background(), "page=1"); err != nil {
			t.Fatalf("expected a new session after repeated refresh challenges: %v", err)
		}
	})
}

func TestAuthLoopEnds(t *testing.T) {
	for _, status := range []int{401, 403} {
		f := newFakeVinted(t)
		f.catalogue = reply{status: status}
		c := f.client(t)
		const polls = 25
		for range polls {
			if _, _, err := c.FetchCatalogDetailed(context.Background(), "page=1"); ClassifyBlock(err) != BlockAuth {
				t.Fatalf("expected an auth block, got %v", err)
			}
		}
		// Two polls try a new session. After that each poll sends a single request.
		if got := f.refreshN.Load(); got != authBackoffAfter {
			t.Fatalf("HTTP %d: refreshed %d times, want %d", status, got, authBackoffAfter)
		}
		if got := f.catalogueN.Load(); got != polls+authBackoffAfter {
			t.Fatalf("HTTP %d: sent %d catalogue requests, want %d", status, got, polls+authBackoffAfter)
		}
		if c.TokenRefreshes() != authBackoffAfter {
			t.Fatalf("token refreshes = %d", c.TokenRefreshes())
		}

		// Once a request works, renewals are allowed again.
		f.set(func() { f.catalogue = okReply })
		_, _, err := c.FetchCatalogDetailed(context.Background(), "page=1")
		if err != nil || c.authBackingOff(false) {
			t.Fatalf("client did not recover: %v", err)
		}
	}
}

func TestInvalidTokenCodeRenewsTheSessionOnce(t *testing.T) {
	f := newFakeVinted(t)
	c := f.client(t)
	if _, _, err := c.FetchCatalogDetailed(context.Background(), "page=1"); err != nil {
		t.Fatal(err)
	}
	f.set(func() { f.catalogue = reply{200, nil, `{"code":100,"message":"Invalid authentication token"}`} })
	_, metrics, err := c.FetchCatalogDetailed(context.Background(), "page=1")
	var soft *SoftBlockError
	if !errors.As(err, &soft) || soft.Code != CodeInvalidToken || metrics.TokenRefreshes != 1 || f.catalogueN.Load() != 3 {
		t.Fatalf("err=%v metrics=%+v catalogue requests=%d", err, metrics, f.catalogueN.Load())
	}
}

func TestConcurrentPollsShareOneRenewal(t *testing.T) {
	f := newFakeVinted(t)
	c := f.client(t)
	run := func() {
		var wg sync.WaitGroup
		for range 12 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, _, err := c.FetchCatalogDetailed(context.Background(), "page=1"); err != nil {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
	}
	run()
	if f.homeN.Load() != 1 {
		t.Fatalf("12 first polls started %d sessions, want 1", f.homeN.Load())
	}
	// Refresh sets no new cookie here, so the stored expiry is the original one hour.
	c.mu.Lock()
	c.tokenExpiresAt = time.Now()
	c.mu.Unlock()
	run()
	if f.refreshN.Load() != 1 || c.TokenRefreshes() != 1 {
		t.Fatalf("12 polls refreshed %d times (counted %d), want 1", f.refreshN.Load(), c.TokenRefreshes())
	}
}

func TestParseRetryAfter(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"": 0, "0": 0, "-5": 0, "soon": 0, " 7 ": 7 * time.Second,
		"99999999999999": maxRetryAfter, // Would overflow a Duration.
		time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat): 0,
	} {
		if got := parseRetryAfter(in); got != want {
			t.Errorf("parseRetryAfter(%q) = %s, want %s", in, got, want)
		}
	}
}
