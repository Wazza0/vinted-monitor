package webui

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strings"
)

// requireToken protects every route when an API token is set. Health checks stay open so that
// Docker and systemd probes need no secret; they reveal nothing about the monitor.
func (s *Server) requireToken(next http.Handler) http.Handler {
	if s.apiToken == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/health" || s.hasToken(r) || s.isTrustedExtension(r) {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Add("WWW-Authenticate", `Bearer realm="vinted-monitor"`)
		if !s.headless {
			// Browsers answer this with a sign-in prompt, which covers live updates and
			// downloads as well as ordinary requests.
			w.Header().Add("WWW-Authenticate", `Basic realm="vinted-monitor", charset="UTF-8"`)
		}
		writeJSONError(w, http.StatusUnauthorized, "missing or wrong API token")
	})
}

// hasToken accepts the token as a bearer token, or as the password of basic authentication.
func (s *Server) hasToken(r *http.Request) bool {
	if scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " "); ok && strings.EqualFold(scheme, "Bearer") {
		return sameSecret(strings.TrimSpace(token), s.apiToken)
	}
	_, password, ok := r.BasicAuth()
	return ok && sameSecret(password, s.apiToken)
}

// isTrustedExtension lets the browser extension in with its own secret, because it cannot
// send the API token.
func (s *Server) isTrustedExtension(r *http.Request) bool {
	return s.extSecret != "" && strings.HasPrefix(r.URL.Path, "/api/ext/") &&
		sameSecret(strings.TrimSpace(r.Header.Get("X-Extension-Secret")), s.extSecret)
}

// sameSecret compares digests so that neither the length nor the content leaks through timing.
func sameSecret(got, want string) bool {
	a, b := sha256.Sum256([]byte(got)), sha256.Sum256([]byte(want))
	return subtle.ConstantTimeCompare(a[:], b[:]) == 1
}
