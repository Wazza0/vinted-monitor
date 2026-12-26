package vinted

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseAndRedactProxyURL(t *testing.T) {
	cases := []struct {
		raw        string
		wantScheme string
		wantHost   string
		wantUser   string
		wantPass   string
		wantRedact string
	}{
		{
			raw:        "http://1.2.3.4:8080",
			wantScheme: "http",
			wantHost:   "1.2.3.4:8080",
			wantRedact: "http://1.2.3.4:8080",
		},
		{
			raw:        "https://alice:secret@proxy.example.com:8443",
			wantScheme: "https",
			wantHost:   "proxy.example.com:8443",
			wantUser:   "alice",
			wantPass:   "secret",
			wantRedact: "https://alice:***@proxy.example.com:8443",
		},
		{
			raw:        "socks5://bob:pw123@10.0.0.5:1080",
			wantScheme: "socks5",
			wantHost:   "10.0.0.5:1080",
			wantUser:   "bob",
			wantPass:   "pw123",
			wantRedact: "socks5://bob:***@10.0.0.5:1080",
		},
		{
			raw:        "127.0.0.1:9000:user1:pass1",
			wantScheme: "http",
			wantHost:   "127.0.0.1:9000",
			wantUser:   "user1",
			wantPass:   "pass1",
			wantRedact: "http://user1:***@127.0.0.1:9000",
		},
		{
			raw:        "proxy.local:3128",
			wantScheme: "http",
			wantHost:   "proxy.local:3128",
			wantRedact: "http://proxy.local:3128",
		},
		{
			raw:        "u:p@proxy.local:3128",
			wantScheme: "http",
			wantHost:   "proxy.local:3128",
			wantUser:   "u",
			wantPass:   "p",
			wantRedact: "http://u:***@proxy.local:3128",
		},
	}

	for _, tc := range cases {
		u, err := ParseProxyURL(tc.raw)
		if err != nil {
			t.Fatalf("ParseProxyURL(%q): %v", tc.raw, err)
		}
		if u.Scheme != tc.wantScheme || u.Host != tc.wantHost {
			t.Fatalf("ParseProxyURL(%q) = %s://%s, want %s://%s", tc.raw, u.Scheme, u.Host, tc.wantScheme, tc.wantHost)
		}
		if tc.wantUser != "" {
			pass, _ := u.User.Password()
			if u.User.Username() != tc.wantUser || pass != tc.wantPass {
				t.Fatalf("ParseProxyURL(%q) creds mismatch", tc.raw)
			}
		}
		if got := RedactProxyURL(tc.raw); got != tc.wantRedact {
			t.Fatalf("RedactProxyURL(%q) = %q, want %q", tc.raw, got, tc.wantRedact)
		}
	}

	bad := []string{"", "ftp://1.2.3.4:8080", "http://1.2.3.4", "http://1.2.3.4:99999", "http://bad host:8080"}
	for _, b := range bad {
		if _, err := ParseProxyURL(b); err == nil {
			t.Fatalf("expected ParseProxyURL(%q) to fail", b)
		}
	}
}

func TestSOCKS5DialerAuthAndTunnel(t *testing.T) {
	// Target HTTP server behind our mock SOCKS5 proxy.
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.WriteHeader(http.StatusOK)
		case "/svc-catalogue/items":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(CatalogResponse{
				Items: []Item{{ID: 777, Title: "Via SOCKS5", URL: "/items/777"}},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer targetSrv.Close()

	// Minimal RFC 1928 + RFC 1929 SOCKS5 server requiring user "u1" / pass "p1".
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen socks5: %v", err)
	}
	defer ln.Close()

	var tunnels atomic.Int32
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				var greet [2]byte
				if _, err := io.ReadFull(conn, greet[:]); err != nil {
					return
				}
				methods := make([]byte, greet[1])
				if _, err := io.ReadFull(conn, methods); err != nil {
					return
				}
				// Require RFC 1929 username/password auth (0x02).
				_, _ = conn.Write([]byte{0x05, 0x02})

				var authHdr [2]byte
				if _, err := io.ReadFull(conn, authHdr[:]); err != nil {
					return
				}
				user := make([]byte, authHdr[1])
				if _, err := io.ReadFull(conn, user); err != nil {
					return
				}
				var plen [1]byte
				if _, err := io.ReadFull(conn, plen[:]); err != nil {
					return
				}
				pass := make([]byte, plen[0])
				if _, err := io.ReadFull(conn, pass); err != nil {
					return
				}
				if string(user) != "u1" || string(pass) != "p1" {
					_, _ = conn.Write([]byte{0x01, 0x01})
					return
				}
				_, _ = conn.Write([]byte{0x01, 0x00})

				var reqHdr [4]byte
				if _, err := io.ReadFull(conn, reqHdr[:]); err != nil {
					return
				}
				var host string
				switch reqHdr[3] {
				case 0x01:
					var ip [4]byte
					_, _ = io.ReadFull(conn, ip[:])
					host = net.IP(ip[:]).String()
				case 0x03:
					var l [1]byte
					_, _ = io.ReadFull(conn, l[:])
					b := make([]byte, l[0])
					_, _ = io.ReadFull(conn, b)
					host = string(b)
				default:
					return
				}
				var pbuf [2]byte
				_, _ = io.ReadFull(conn, pbuf[:])
				port := binary.BigEndian.Uint16(pbuf[:])

				upstream, err := net.DialTimeout("tcp", net.JoinHostPort(host, strings.TrimSpace(strconvItoa(int(port)))), 3*time.Second)
				if err != nil {
					_, _ = conn.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
					return
				}
				defer upstream.Close()
				tunnels.Add(1)
				_, _ = conn.Write([]byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0})

				done := make(chan struct{}, 2)
				go func() { _, _ = io.Copy(upstream, conn); done <- struct{}{} }()
				go func() { _, _ = io.Copy(conn, upstream); done <- struct{}{} }()
				<-done
			}(c)
		}
	}()

	tr, err := NewTransportForProxy("socks5://u1:p1@" + ln.Addr().String())
	if err != nil {
		t.Fatalf("NewTransportForProxy socks5: %v", err)
	}
	m, _ := LookupMarket("uk")
	client, err := NewClient(ClientConfig{
		Market:     m,
		WebBaseURL: targetSrv.URL,
		APIBaseURL: targetSrv.URL,
		Transport:  tr,
	})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	resp, _, err := client.FetchCatalog(context.Background(), "page=1&per_page=5")
	if err != nil {
		t.Fatalf("FetchCatalog via SOCKS5: %v", err)
	}
	if len(resp.Items) != 1 || resp.Items[0].ID != 777 || tunnels.Load() < 1 {
		t.Fatalf("unexpected SOCKS5 response=%+v tunnels=%d", resp, tunnels.Load())
	}

	// Wrong password must fail cleanly.
	badTr, _ := NewTransportForProxy("socks5://u1:wrong@" + ln.Addr().String())
	badClient, _ := NewClient(ClientConfig{
		Market:     m,
		WebBaseURL: targetSrv.URL,
		APIBaseURL: targetSrv.URL,
		Transport:  badTr,
	})
	if _, _, err := badClient.FetchCatalog(context.Background(), "page=1"); err == nil {
		t.Fatal("expected SOCKS5 auth rejection")
	}
}

func TestClientPoolRoundRobinAndIsolatedCooldown(t *testing.T) {
	var p1Calls, p2Calls atomic.Int32
	var challengeP1 atomic.Bool

	mkProxy := func(counter *atomic.Int32, chal *atomic.Bool, itemID int64) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusOK)
				return
			}
			counter.Add(1)
			if chal != nil && chal.Load() {
				w.Header().Set("Cf-Mitigated", "challenge")
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(CatalogResponse{
				Items: []Item{{ID: itemID, Title: "Item", URL: "/items/1"}},
			})
		}))
	}

	proxy1 := mkProxy(&p1Calls, &challengeP1, 101)
	defer proxy1.Close()
	proxy2 := mkProxy(&p2Calls, nil, 202)
	defer proxy2.Close()

	m, _ := LookupMarket("uk")
	pool, err := NewProxyClientPool(ClientConfig{
		Market:     m,
		WebBaseURL: "http://vinted.test",
		APIBaseURL: "http://vinted.test",
	}, []string{proxy1.URL, proxy2.URL})
	if err != nil {
		t.Fatalf("NewProxyClientPool: %v", err)
	}
	if pool.Size() != 2 || pool.HealthyCount() != 2 || !pool.IsProxied() {
		t.Fatalf("unexpected initial pool status: %+v", pool.Status())
	}

	// Poll 1 -> proxy1, Poll 2 -> proxy2 (round-robin).
	r1, _, idx1, err := pool.FetchCatalogDetailed(context.Background(), "page=1", time.Minute)
	if err != nil || idx1 != 0 || r1.Items[0].ID != 101 {
		t.Fatalf("poll 1 unexpected: idx=%d err=%v r=%+v", idx1, err, r1)
	}
	r2, _, idx2, err := pool.FetchCatalogDetailed(context.Background(), "page=1", time.Minute)
	if err != nil || idx2 != 1 || r2.Items[0].ID != 202 {
		t.Fatalf("poll 2 unexpected: idx=%d err=%v r=%+v", idx2, err, r2)
	}

	// Challenge proxy1 -> proxy1 enters cooldown, subsequent polls cleanly route to proxy2!
	challengeP1.Store(true)
	_, _, idx3, err := pool.FetchCatalogDetailed(context.Background(), "page=1", 30*time.Second)
	if err == nil || idx3 != 0 {
		t.Fatalf("expected challenge error on slot 0, got idx=%d err=%v", idx3, err)
	}
	if pool.HealthyCount() != 1 {
		t.Fatalf("expected 1 healthy proxy after slot 0 challenge, got %d", pool.HealthyCount())
	}

	for i := 0; i < 3; i++ {
		r, _, idx, err := pool.FetchCatalogDetailed(context.Background(), "page=1", 30*time.Second)
		if err != nil || idx != 1 || r.Items[0].ID != 202 {
			t.Fatalf("failover poll %d expected slot 1 ok, got idx=%d err=%v", i, idx, err)
		}
	}
}

func strconvItoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [12]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
