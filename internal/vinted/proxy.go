package vinted

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ParseProxyURL parses and normalizes an HTTP, HTTPS, or SOCKS5 proxy address.
// Accepted formats:
//   - http://[user:pass@]host:port
//   - https://[user:pass@]host:port
//   - socks5://[user:pass@]host:port  (and socks5h://)
//   - host:port                       (defaults to http://)
//   - user:pass@host:port             (defaults to http://)
//   - host:port:user:pass             (common reseller shorthand, defaults to http://)
func ParseProxyURL(raw string) (*url.URL, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, errors.New("proxy URL is empty")
	}
	if strings.ContainsAny(s, "\r\n\t ") {
		return nil, fmt.Errorf("proxy URL %q contains whitespace", RedactProxyURL(s))
	}

	if !strings.Contains(s, "://") {
		s = normalizeBareProxy(s)
	}

	u, err := url.Parse(s)
	if err != nil {
		return nil, fmt.Errorf("invalid proxy URL %q: %w", RedactProxyURL(raw), err)
	}
	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return nil, fmt.Errorf("unsupported proxy scheme %q (use http, https, or socks5)", u.Scheme)
	}
	u.Scheme = scheme

	host := u.Hostname()
	portStr := u.Port()
	if host == "" {
		return nil, fmt.Errorf("proxy URL %q is missing host", RedactProxyURL(raw))
	}
	if portStr == "" {
		return nil, fmt.Errorf("proxy URL %q is missing port", RedactProxyURL(raw))
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return nil, fmt.Errorf("proxy URL %q has invalid port %q", RedactProxyURL(raw), portStr)
	}
	u.Path = ""
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	return u, nil
}

// normalizeBareProxy turns scheme-less proxy strings (host:port, user:pass@host:port,
// or host:port:user:pass) into an http:// URL.
func normalizeBareProxy(s string) string {
	// Shorthand host:port:user:pass (only when there is no '@' and no IPv6 brackets).
	if !strings.Contains(s, "@") && !strings.HasPrefix(s, "[") {
		parts := strings.SplitN(s, ":", 4)
		if len(parts) == 4 && parts[0] != "" && parts[1] != "" {
			if p, err := strconv.Atoi(parts[1]); err == nil && p >= 1 && p <= 65535 {
				u := &url.URL{
					Scheme: "http",
					User:   url.UserPassword(parts[2], parts[3]),
					Host:   net.JoinHostPort(parts[0], parts[1]),
				}
				return u.String()
			}
		}
	}
	return "http://" + s
}

// RedactProxyURL masks credentials in a proxy URL for safe logging and UI display.
func RedactProxyURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	candidate := s
	if !strings.Contains(candidate, "://") {
		candidate = normalizeBareProxy(candidate)
	}
	u, err := url.Parse(candidate)
	if err != nil || u.Host == "" {
		// Best-effort fallback masking so raw passwords never leak even on invalid URLs.
		if at := strings.LastIndex(s, "@"); at >= 0 {
			prefix := ""
			if idx := strings.Index(s, "://"); idx >= 0 {
				prefix = s[:idx+3]
			}
			return prefix + "***@" + s[at+1:]
		}
		parts := strings.Split(s, ":")
		if len(parts) >= 4 {
			return parts[0] + ":" + parts[1] + ":***"
		}
		return s
	}
	scheme := strings.ToLower(u.Scheme)
	if u.User == nil {
		return scheme + "://" + u.Host
	}
	user := u.User.Username()
	if _, hasPass := u.User.Password(); hasPass {
		if user != "" {
			return scheme + "://" + user + ":***@" + u.Host
		}
		return scheme + "://***@" + u.Host
	}
	if user != "" {
		return scheme + "://" + user + "@" + u.Host
	}
	return scheme + "://" + u.Host
}

// NewTransportForProxy returns a tuned persistent HTTP/2 transport routed through
// the given HTTP, HTTPS, or SOCKS5 proxy URL (or direct/env when proxyURL is empty).
func NewTransportForProxy(proxyURL string) (*http.Transport, error) {
	if strings.TrimSpace(proxyURL) == "" {
		return NewDefaultTransport(), nil
	}
	parsed, err := ParseProxyURL(proxyURL)
	if err != nil {
		return nil, err
	}

	dialer := &net.Dialer{
		Timeout:   6 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	tr := &http.Transport{
		DialContext:         dialer.DialContext,
		MaxIdleConns:        64,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     90 * time.Second,
		ReadBufferSize:      64 << 10,
		WriteBufferSize:     16 << 10,
		ForceAttemptHTTP2:   true,
		DisableCompression:  true,
		TLSClientConfig: &tls.Config{
			MinVersion:         tls.VersionTLS12,
			ClientSessionCache: tls.NewLRUClientSessionCache(64),
		},
	}

	switch parsed.Scheme {
	case "http", "https":
		tr.Proxy = http.ProxyURL(parsed)
	case "socks5", "socks5h":
		tr.Proxy = nil
		tr.DialContext = newSOCKS5Dialer(parsed, dialer)
	default:
		return nil, fmt.Errorf("unsupported proxy scheme %q", parsed.Scheme)
	}
	return tr, nil
}

// newSOCKS5Dialer implements zero-dependency RFC 1928 / RFC 1929 SOCKS5 CONNECT
// tunneling over TCP with optional username/password authentication and remote DNS.
func newSOCKS5Dialer(proxyURL *url.URL, base *net.Dialer) func(ctx context.Context, network, addr string) (net.Conn, error) {
	proxyAddr := proxyURL.Host
	var username, password string
	var hasAuth bool
	if proxyURL.User != nil {
		username = proxyURL.User.Username()
		password, _ = proxyURL.User.Password()
		hasAuth = username != "" || password != ""
	}

	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if network != "tcp" && network != "tcp4" && network != "tcp6" {
			return nil, fmt.Errorf("socks5: unsupported network %q", network)
		}
		if len(username) > 255 || len(password) > 255 {
			return nil, errors.New("socks5: credentials exceed 255 bytes")
		}

		targetHost, targetPortStr, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("socks5: invalid target %q: %w", addr, err)
		}
		targetPort, err := strconv.Atoi(targetPortStr)
		if err != nil || targetPort < 1 || targetPort > 65535 {
			return nil, fmt.Errorf("socks5: invalid target port %q", targetPortStr)
		}

		conn, err := base.DialContext(ctx, "tcp", proxyAddr)
		if err != nil {
			return nil, fmt.Errorf("socks5 dial %s: %w", proxyAddr, err)
		}

		// Apply handshake deadline from context or 8s fallback; clear once established.
		deadline := time.Now().Add(8 * time.Second)
		if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
			deadline = d
		}
		_ = conn.SetDeadline(deadline)

		cleanup := func(cause error) (net.Conn, error) {
			_ = conn.Close()
			return nil, cause
		}

		// 1. Greeting & auth method negotiation (RFC 1928 §3).
		var greeting []byte
		if hasAuth {
			greeting = []byte{0x05, 0x02, 0x00, 0x02}
		} else {
			greeting = []byte{0x05, 0x01, 0x00}
		}
		if _, err := conn.Write(greeting); err != nil {
			return cleanup(fmt.Errorf("socks5 write greeting: %w", err))
		}
		var methodResp [2]byte
		if _, err := io.ReadFull(conn, methodResp[:]); err != nil {
			return cleanup(fmt.Errorf("socks5 read method: %w", err))
		}
		if methodResp[0] != 0x05 {
			return cleanup(fmt.Errorf("socks5: unexpected version 0x%02x", methodResp[0]))
		}

		switch methodResp[1] {
		case 0x00:
			// No authentication required.
		case 0x02:
			if !hasAuth {
				return cleanup(errors.New("socks5: proxy requires username/password authentication"))
			}
			// RFC 1929 username/password subnegotiation.
			authReq := make([]byte, 0, 3+len(username)+len(password))
			authReq = append(authReq, 0x01, byte(len(username)))
			authReq = append(authReq, username...)
			authReq = append(authReq, byte(len(password)))
			authReq = append(authReq, password...)
			if _, err := conn.Write(authReq); err != nil {
				return cleanup(fmt.Errorf("socks5 write auth: %w", err))
			}
			var authResp [2]byte
			if _, err := io.ReadFull(conn, authResp[:]); err != nil {
				return cleanup(fmt.Errorf("socks5 read auth: %w", err))
			}
			if authResp[1] != 0x00 {
				return cleanup(errors.New("socks5: authentication rejected"))
			}
		default:
			return cleanup(fmt.Errorf("socks5: no acceptable auth method (0x%02x)", methodResp[1]))
		}

		// 2. CONNECT request (RFC 1928 §4).
		req := make([]byte, 0, 7+len(targetHost))
		req = append(req, 0x05, 0x01, 0x00) // VER=5, CMD=CONNECT, RSV=0
		if ip := net.ParseIP(targetHost); ip != nil {
			if ip4 := ip.To4(); ip4 != nil {
				req = append(req, 0x01)
				req = append(req, ip4...)
			} else {
				req = append(req, 0x04)
				req = append(req, ip.To16()...)
			}
		} else {
			if len(targetHost) > 255 {
				return cleanup(errors.New("socks5: target hostname exceeds 255 bytes"))
			}
			req = append(req, 0x03, byte(len(targetHost)))
			req = append(req, targetHost...)
		}
		var portBuf [2]byte
		binary.BigEndian.PutUint16(portBuf[:], uint16(targetPort))
		req = append(req, portBuf[:]...)

		if _, err := conn.Write(req); err != nil {
			return cleanup(fmt.Errorf("socks5 write connect: %w", err))
		}

		// 3. CONNECT reply (RFC 1928 §6).
		var hdr [4]byte
		if _, err := io.ReadFull(conn, hdr[:]); err != nil {
			return cleanup(fmt.Errorf("socks5 read reply: %w", err))
		}
		if hdr[0] != 0x05 {
			return cleanup(fmt.Errorf("socks5: unexpected reply version 0x%02x", hdr[0]))
		}
		if hdr[1] != 0x00 {
			return cleanup(fmt.Errorf("socks5: connect failed (reply 0x%02x)", hdr[1]))
		}

		var discardLen int
		switch hdr[3] {
		case 0x01: // IPv4
			discardLen = 4 + 2
		case 0x04: // IPv6
			discardLen = 16 + 2
		case 0x03: // Domain
			var l [1]byte
			if _, err := io.ReadFull(conn, l[:]); err != nil {
				return cleanup(fmt.Errorf("socks5 read reply domain len: %w", err))
			}
			discardLen = int(l[0]) + 2
		default:
			return cleanup(fmt.Errorf("socks5: unsupported reply atyp 0x%02x", hdr[3]))
		}
		discardBuf := make([]byte, discardLen)
		if _, err := io.ReadFull(conn, discardBuf); err != nil {
			return cleanup(fmt.Errorf("socks5 read reply tail: %w", err))
		}

		_ = conn.SetDeadline(time.Time{})
		return conn, nil
	}
}
