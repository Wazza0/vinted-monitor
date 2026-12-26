package vinted

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// IsChallenge reports whether the kind came from bot protection, as opposed to an API limit.
func (k BlockKind) IsChallenge() bool {
	switch k {
	case BlockCloudflare, BlockDataDome, BlockHTML, BlockChallenge:
		return true
	}
	return false
}

// BlockKind classifies why Vinted, or the bot protection in front of it, refused a request.
type BlockKind string

const (
	BlockNone       BlockKind = ""
	BlockCloudflare BlockKind = "cloudflare"
	BlockDataDome   BlockKind = "datadome"
	BlockHTML       BlockKind = "waf_html"
	BlockChallenge  BlockKind = "challenge" // A challenge whose provider could not be identified.
	BlockRateLimit  BlockKind = "rate_limit"
	BlockSoft       BlockKind = "soft_block"
	BlockAuth       BlockKind = "auth"
)

// Provider names used by ChallengeError.
const (
	ProviderCloudflare = "cloudflare"
	ProviderDataDome   = "datadome"
	ProviderWAFHTML    = "waf_html"
	ProviderUnknown    = "unknown"
)

// ChallengeError signals that an upstream bot/verification challenge was returned.
// Callers must pause cleanly rather than attempting to bypass or solve it.
type ChallengeError struct {
	StatusCode int
	// Provider is one of the Provider constants.
	Provider string
	// RetryAfter is the pause the upstream asked for, or zero.
	RetryAfter time.Duration
	// Detail names the evidence that identified the challenge. It never holds page content.
	Detail string
}

func (e *ChallengeError) Error() string {
	var b strings.Builder
	b.WriteString("vinted returned verification challenge (")
	if e.Provider != "" && e.Provider != ProviderUnknown {
		b.WriteString(e.Provider + ", ")
	}
	fmt.Fprintf(&b, "HTTP %d", e.StatusCode)
	if e.Detail != "" {
		b.WriteString(", " + e.Detail)
	}
	b.WriteString("); pausing")
	return b.String()
}

// SoftBlockError reports a 2xx reply that carried no usable data: a non-zero API code,
// or a body that is empty, truncated or not the expected JSON.
type SoftBlockError struct {
	StatusCode int
	// Code is the API's own status code, or zero when the body could not be read.
	Code   int
	Detail string
	Err    error
}

func (e *SoftBlockError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s: %v", e.Detail, e.Err)
	}
	return fmt.Sprintf("vinted API code %d: %s", e.Code, e.Detail)
}

func (e *SoftBlockError) Unwrap() error { return e.Err }

// ClassifyBlock maps an error from Client to the kind of block it represents.
// Network failures and ordinary server errors are not blocks and return BlockNone.
func ClassifyBlock(err error) BlockKind {
	var chErr *ChallengeError
	if errors.As(err, &chErr) {
		switch chErr.Provider {
		case ProviderDataDome:
			return BlockDataDome
		case ProviderWAFHTML:
			return BlockHTML
		case ProviderCloudflare:
			return BlockCloudflare
		default:
			return BlockChallenge
		}
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		switch apiErr.StatusCode {
		case http.StatusTooManyRequests:
			return BlockRateLimit
		case http.StatusUnauthorized, http.StatusForbidden:
			return BlockAuth
		}
		return BlockNone
	}
	var soft *SoftBlockError
	if errors.As(err, &soft) {
		if soft.Code == CodeInvalidToken {
			return BlockAuth
		}
		return BlockSoft
	}
	return BlockNone
}

// isAuthFailure reports whether a fresh session could plausibly fix err.
func isAuthFailure(err error) bool {
	return ClassifyBlock(err) == BlockAuth
}

// ChallengeProvider names the bot protection behind err, or returns an empty string.
func ChallengeProvider(err error) string {
	var chErr *ChallengeError
	if !errors.As(err, &chErr) {
		return ""
	}
	if chErr.Provider == "" {
		return ProviderUnknown
	}
	return chErr.Provider
}

// RetryAfterOf returns the pause the upstream asked for, or zero.
func RetryAfterOf(err error) time.Duration {
	var chErr *ChallengeError
	if errors.As(err, &chErr) {
		return chErr.RetryAfter
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.RetryAfter
	}
	return 0
}

// blockSniffBytes is how much of a refused response is read to look for markers.
const blockSniffBytes = 16 << 10

var (
	cloudflareMarkers = [][]byte{
		[]byte("/cdn-cgi/challenge-platform"), []byte("cf-challenge"), []byte("cf_chl_"), []byte("cf-turnstile"),
		[]byte("<title>just a moment"), []byte("<title>attention required! | cloudflare"),
	}
	dataDomeMarkers = [][]byte{
		[]byte("captcha-delivery.com"), []byte("geo.captcha-delivery"), []byte("datadome"),
	}
)

func containsAny(body []byte, markers [][]byte) bool {
	for _, m := range markers {
		if bytes.Contains(body, m) {
			return true
		}
	}
	return false
}

func isHTML(header http.Header, body []byte) bool {
	if ct := strings.ToLower(header.Get("Content-Type")); strings.Contains(ct, "html") {
		return true
	}
	start := bytes.ToLower(bytes.TrimSpace(body))
	return bytes.HasPrefix(start, []byte("<!doctype html")) || bytes.HasPrefix(start, []byte("<html"))
}

// detectChallenge inspects one response for a bot challenge. wantJSON says the endpoint
// only ever answers in JSON, so an HTML page can only be an interstitial.
//
// Healthy Vinted responses also carry DataDome's cookie and, on some markets, its
// X-DataDome header, so those only count as evidence on a refused request.
func detectChallenge(status int, header http.Header, body []byte, wantJSON bool) *ChallengeError {
	found := func(provider, detail string) *ChallengeError {
		return &ChallengeError{
			StatusCode: status,
			Provider:   provider,
			RetryAfter: parseRetryAfter(header.Get("Retry-After")),
			Detail:     detail,
		}
	}
	if strings.EqualFold(strings.TrimSpace(header.Get("Cf-Mitigated")), "challenge") {
		return found(ProviderCloudflare, "cf-mitigated header")
	}

	// A plain 429 is a rate limit and a 502 is an outage, whatever page comes with them.
	refused := status == http.StatusForbidden || status == http.StatusServiceUnavailable
	html := isHTML(header, body)
	interstitial := html && wantJSON && status >= 200 && status < 300
	if !refused && !interstitial {
		return nil
	}

	lower := bytes.ToLower(body)
	switch {
	case containsAny(lower, dataDomeMarkers):
		return found(ProviderDataDome, "captcha page in body")
	case html && containsAny(lower, cloudflareMarkers):
		return found(ProviderCloudflare, "challenge page in body")
	case interstitial:
		return found(ProviderWAFHTML, "HTML instead of JSON")
	case header.Get("X-DD-B") != "":
		return found(ProviderDataDome, "x-dd-b header")
	}

	// From here the request was refused outright. A JSON error from the API itself wins over
	// DataDome's other headers, because an expired token also comes back as 403.
	if isAPIErrorBody(body) {
		return nil
	}
	if status == http.StatusForbidden {
		switch {
		case header.Get("X-DataDome") != "":
			return found(ProviderDataDome, "x-datadome header")
		case setsCookie(header, "datadome"):
			return found(ProviderDataDome, "datadome cookie")
		}
	}
	if html {
		return found(ProviderWAFHTML, "HTML refusal page")
	}
	return nil
}

// isAPIErrorBody reports whether body is one of Vinted's own JSON errors.
func isAPIErrorBody(body []byte) bool {
	var parsed map[string]json.RawMessage
	if json.Unmarshal(body, &parsed) != nil {
		return false
	}
	for _, key := range []string{"code", "message_code", "message", "error", "errors"} {
		if _, ok := parsed[key]; ok {
			return true
		}
	}
	return false
}

func setsCookie(header http.Header, name string) bool {
	for _, raw := range header.Values("Set-Cookie") {
		if key, _, ok := strings.Cut(raw, "="); ok && strings.EqualFold(strings.TrimSpace(key), name) {
			return true
		}
	}
	return false
}
