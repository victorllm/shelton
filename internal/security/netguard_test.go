package security

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
)

func publicLookup(_ context.Context, host string) ([]netip.Addr, error) {
	return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
}

func requireNetCode(t *testing.T, err error, want NetGuardErrorCode) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected NetGuard error %s, got nil", want)
	}
	got, ok := NetGuardErrorCodeOf(err)
	if !ok {
		t.Fatalf("expected NetGuard error %s, got %T: %v", want, err, err)
	}
	if got != want {
		t.Fatalf("error code = %s, want %s (err: %v)", got, want, err)
	}
}

func newGuardForServer(t *testing.T, config NetGuardConfig, handler http.Handler) (*NetGuard, *httptest.Server, func() []string) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	if config.LookupIP == nil {
		config.LookupIP = publicLookup
	}
	var mu sync.Mutex
	var seen []string
	config.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		mu.Lock()
		seen = append(seen, address)
		mu.Unlock()
		dialer := &net.Dialer{}
		return dialer.DialContext(ctx, network, server.Listener.Addr().String())
	}
	guard, err := NewNetGuard(config)
	if err != nil {
		t.Fatalf("NewNetGuard: %v", err)
	}
	t.Cleanup(guard.Close)
	return guard, server, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), seen...)
	}
}

func TestNetGuardRejectsNonPublicTargets(t *testing.T) {
	guard, err := NewNetGuard(NetGuardConfig{
		LookupIP: publicLookup,
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, errors.New("unexpected dial")
		},
	})
	if err != nil {
		t.Fatalf("NewNetGuard: %v", err)
	}
	t.Cleanup(guard.Close)

	targets := []string{
		"http://127.0.0.1/",
		"http://10.0.0.1/",
		"http://172.16.0.1/",
		"http://192.168.0.1/",
		"http://169.254.169.254/latest/meta-data",
		"http://0.0.0.0/",
		"http://100.64.0.1/",
		"http://192.0.2.1/",
		"http://198.18.0.1/",
		"http://224.0.0.1/",
		"http://255.255.255.255/",
		"http://[::1]/",
		"http://[::]/",
		"http://[fc00::1]/",
		"http://[fe80::1]/",
		"http://[ff02::1]/",
		"http://[::ffff:127.0.0.1]/",
		"http://[2001:db8::1]/",
		"http://[2002:7f00:1::]/",
		"http://[64:ff9b::7f00:1]/",
		"http://[100::1]/",
	}
	for _, target := range targets {
		t.Run(target, func(t *testing.T) {
			_, err := guard.Get(context.Background(), target)
			requireNetCode(t, err, NetCodeBlocked)
		})
	}
}

func TestNetGuardRejectsPrivateDNS(t *testing.T) {
	guard, err := NewNetGuard(NetGuardConfig{
		LookupIP: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("10.0.0.1")}, nil
		},
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, errors.New("unexpected dial")
		},
	})
	if err != nil {
		t.Fatalf("NewNetGuard: %v", err)
	}
	t.Cleanup(guard.Close)

	_, err = guard.Get(context.Background(), "http://intranet.example/")
	requireNetCode(t, err, NetCodeBlocked)
}

func TestNetGuardRejectsMixedDNS(t *testing.T) {
	guard, err := NewNetGuard(NetGuardConfig{
		LookupIP: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{
				netip.MustParseAddr("93.184.216.34"),
				netip.MustParseAddr("10.0.0.1"),
			}, nil
		},
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, errors.New("unexpected dial")
		},
	})
	if err != nil {
		t.Fatalf("NewNetGuard: %v", err)
	}
	t.Cleanup(guard.Close)

	_, err = guard.Get(context.Background(), "http://mixed.example/")
	requireNetCode(t, err, NetCodeBlocked)
}

func TestNetGuardReportsDNSFailures(t *testing.T) {
	guard, err := NewNetGuard(NetGuardConfig{
		LookupIP: func(context.Context, string) ([]netip.Addr, error) {
			return nil, errors.New("lookup failed")
		},
	})
	if err != nil {
		t.Fatalf("NewNetGuard: %v", err)
	}
	t.Cleanup(guard.Close)

	_, err = guard.Get(context.Background(), "http://missing.example/")
	requireNetCode(t, err, NetCodeDNS)

	empty, err := NewNetGuard(NetGuardConfig{
		LookupIP: func(context.Context, string) ([]netip.Addr, error) {
			return nil, nil
		},
	})
	if err != nil {
		t.Fatalf("NewNetGuard: %v", err)
	}
	t.Cleanup(empty.Close)
	_, err = empty.Get(context.Background(), "http://empty.example/")
	requireNetCode(t, err, NetCodeDNS)
}

func TestNetGuardFetchesPublicTargetAndPinsDNS(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("User-Agent"); got != "test-agent" {
			t.Errorf("User-Agent = %q, want test-agent", got)
		}
		_, _ = io.WriteString(w, "hello")
	})
	guard, _, seen := newGuardForServer(t, NetGuardConfig{
		Timeout:   time.Second,
		MaxBytes:  1024,
		UserAgent: "test-agent",
		LookupIP: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{
				netip.MustParseAddr("93.184.216.34"),
				netip.MustParseAddr("2606:4700:4700::1111"),
			}, nil
		},
	}, handler)

	response, err := guard.Get(context.Background(), "http://example.com/path?q=1")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.StatusCode)
	}
	if string(response.Body) != "hello" {
		t.Fatalf("body = %q, want hello", response.Body)
	}
	addresses := seen()
	if len(addresses) == 0 {
		t.Fatal("expected at least one dial")
	}
	if strings.Contains(addresses[0], "example.com") {
		t.Fatalf("dialed hostname %q instead of a pinned IP", addresses[0])
	}
	if addresses[0] != "93.184.216.34:80" && addresses[0] != "[2606:4700:4700::1111]:80" {
		t.Fatalf("dialed %q, want a pinned public address on port 80", addresses[0])
	}
}

func TestNetGuardFetchesPublicIPv6Literal(t *testing.T) {
	guard, _, seen := newGuardForServer(t, NetGuardConfig{Timeout: time.Second}, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "v6")
	}))
	response, err := guard.Get(context.Background(), "http://[2606:4700:4700::1111]/")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if string(response.Body) != "v6" {
		t.Fatalf("body = %q, want v6", response.Body)
	}
	addresses := seen()
	if len(addresses) != 1 || addresses[0] != "[2606:4700:4700::1111]:80" {
		t.Fatalf("dial addresses = %v, want [2606:4700:4700::1111]:80", addresses)
	}
}

func TestNetGuardFollowsAndRevalidatesRedirects(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/start":
			http.Redirect(w, r, "/next", http.StatusFound)
		case "/next":
			_, _ = io.WriteString(w, "done")
		default:
			http.NotFound(w, r)
		}
	})
	guard, _, _ := newGuardForServer(t, NetGuardConfig{Timeout: time.Second}, handler)

	response, err := guard.Get(context.Background(), "http://example.com/start")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if string(response.Body) != "done" {
		t.Fatalf("body = %q, want done", response.Body)
	}
	if response.FinalURL != "http://example.com/next" {
		t.Fatalf("FinalURL = %q, want http://example.com/next", response.FinalURL)
	}
}

func TestNetGuardRejectsRedirectToPrivateTarget(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "http://127.0.0.1/secret", http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, "secret")
	})
	guard, _, _ := newGuardForServer(t, NetGuardConfig{Timeout: time.Second}, handler)

	_, err := guard.Get(context.Background(), "http://example.com/start")
	requireNetCode(t, err, NetCodeBlocked)
}

func TestNetGuardLimitsRedirects(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/loop", http.StatusFound)
	})
	guard, _, _ := newGuardForServer(t, NetGuardConfig{Timeout: time.Second, MaxRedirects: 2}, handler)

	_, err := guard.Get(context.Background(), "http://example.com/loop")
	requireNetCode(t, err, NetCodeTooManyRedirects)
}

func TestNetGuardRejectsOversizedResponses(t *testing.T) {
	tests := []struct {
		name    string
		handler http.Handler
	}{
		{
			name: "content length",
			handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, strings.Repeat("x", 1025))
			}),
		},
		{
			name: "streaming",
			handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				flusher, ok := w.(http.Flusher)
				if ok {
					flusher.Flush()
				}
				_, _ = io.WriteString(w, strings.Repeat("x", 1025))
			}),
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			guard, _, _ := newGuardForServer(t, NetGuardConfig{Timeout: time.Second, MaxBytes: 1024}, test.handler)
			_, err := guard.Get(context.Background(), "http://example.com/big")
			requireNetCode(t, err, NetCodeResponseTooLarge)
		})
	}
}

func TestNetGuardTimesOut(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(150 * time.Millisecond)
		_, _ = io.WriteString(w, "late")
	})
	guard, _, _ := newGuardForServer(t, NetGuardConfig{Timeout: 25 * time.Millisecond}, handler)

	_, err := guard.Get(context.Background(), "http://example.com/slow")
	requireNetCode(t, err, NetCodeTimeout)
}

func TestNetGuardReportsCanceledContext(t *testing.T) {
	guard, _, _ := newGuardForServer(t, NetGuardConfig{Timeout: time.Second}, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := guard.Get(ctx, "http://example.com/")
	requireNetCode(t, err, NetCodeCanceled)
}

func TestNetGuardReturnsNon2xxResponses(t *testing.T) {
	guard, _, _ := newGuardForServer(t, NetGuardConfig{Timeout: time.Second}, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, "missing")
	}))
	response, err := guard.Get(context.Background(), "http://example.com/missing")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if response.StatusCode != http.StatusNotFound || string(response.Body) != "missing" {
		t.Fatalf("response = %d %q, want 404 missing", response.StatusCode, response.Body)
	}
}

func TestNetGuardDecompressesGzip(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		writer := gzip.NewWriter(w)
		_, _ = io.WriteString(writer, "hello gzip")
		_ = writer.Close()
	})
	guard, _, _ := newGuardForServer(t, NetGuardConfig{Timeout: time.Second}, handler)

	response, err := guard.Get(context.Background(), "http://example.com/gzip")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if string(response.Body) != "hello gzip" {
		t.Fatalf("body = %q, want hello gzip", response.Body)
	}
}

func TestNetGuardDomainPolicy(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	})
	tests := []struct {
		name    string
		config  NetGuardConfig
		target  string
		wantErr NetGuardErrorCode
	}{
		{
			name:   "allowed exact",
			config: NetGuardConfig{Timeout: time.Second, AllowedDomains: []string{" Example.COM. "}},
			target: "http://example.com/",
		},
		{
			name:   "allowed subdomain",
			config: NetGuardConfig{Timeout: time.Second, AllowedDomains: []string{"example.com"}},
			target: "http://sub.example.com/",
		},
		{
			name:    "not allowed",
			config:  NetGuardConfig{Timeout: time.Second, AllowedDomains: []string{"example.com"}},
			target:  "http://other.com/",
			wantErr: NetCodeBlocked,
		},
		{
			name:    "denied wins",
			config:  NetGuardConfig{Timeout: time.Second, AllowedDomains: []string{"example.com"}, DeniedDomains: []string{"sub.example.com"}},
			target:  "http://sub.example.com/",
			wantErr: NetCodeBlocked,
		},
		{
			name:    "denied exact",
			config:  NetGuardConfig{Timeout: time.Second, DeniedDomains: []string{"example.com"}},
			target:  "http://example.com/",
			wantErr: NetCodeBlocked,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			guard, _, seen := newGuardForServer(t, test.config, handler)
			response, err := guard.Get(context.Background(), test.target)
			if test.wantErr != "" {
				requireNetCode(t, err, test.wantErr)
				if len(seen()) != 0 {
					t.Fatalf("blocked request dialed %v", seen())
				}
				return
			}
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			if response.StatusCode != http.StatusOK || string(response.Body) != "ok" {
				t.Fatalf("response = %d %q, want 200 ok", response.StatusCode, response.Body)
			}
		})
	}
}

func TestNetGuardRejectsInvalidDomainEntries(t *testing.T) {
	tests := []string{
		"",
		"https://example.com",
		"example.com/path",
		"example.com:443",
		"*.example.com",
		"exa_mple.com",
		"-example.com",
		"example-.com",
		"example..com",
	}
	for _, entry := range tests {
		t.Run(entry, func(t *testing.T) {
			_, err := NewNetGuard(NetGuardConfig{AllowedDomains: []string{entry}})
			if err == nil {
				t.Fatalf("expected entry %q to be rejected", entry)
			}
		})
	}
}

func TestNetGuardRejectsInvalidURLs(t *testing.T) {
	guard, err := NewNetGuard(NetGuardConfig{
		LookupIP: publicLookup,
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, errors.New("unexpected dial")
		},
	})
	if err != nil {
		t.Fatalf("NewNetGuard: %v", err)
	}
	t.Cleanup(guard.Close)

	tests := []struct {
		name    string
		target  string
		wantErr NetGuardErrorCode
	}{
		{"empty", "", NetCodeInvalidURL},
		{"ftp", "ftp://example.com/", NetCodeInvalidURL},
		{"file", "file:///etc/passwd", NetCodeInvalidURL},
		{"userinfo", "http://user:pass@example.com/", NetCodeBlocked},
		{"bad port", "http://example.com:bad/", NetCodeInvalidURL},
		{"zero port", "http://example.com:0/", NetCodeInvalidURL},
		{"large port", "http://example.com:65536/", NetCodeInvalidURL},
		{"missing host", "http:///path", NetCodeInvalidURL},
		{"space host", "http://exa mple.com/", NetCodeInvalidURL},
		{"unicode host", "http://bücher.example/", NetCodeInvalidURL},
		{"zone", "http://[fe80::1%25eth0]/", NetCodeInvalidURL},
		{"long", "http://example.com/" + strings.Repeat("a", 3000), NetCodeInvalidURL},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := guard.Get(context.Background(), test.target)
			requireNetCode(t, err, test.wantErr)
		})
	}
}

func TestNetGuardRejectsOversizedConfigValues(t *testing.T) {
	if _, err := NewNetGuard(NetGuardConfig{Timeout: -time.Second}); err == nil {
		t.Fatal("negative timeout should be rejected")
	}
	if _, err := NewNetGuard(NetGuardConfig{MaxBytes: -1}); err == nil {
		t.Fatal("negative max bytes should be rejected")
	}
	if _, err := NewNetGuard(NetGuardConfig{MaxRedirects: -1}); err == nil {
		t.Fatal("negative redirects should be rejected")
	}
}

func TestNetGuardEmptyOptionsUseDefaults(t *testing.T) {
	guard, err := NewNetGuard(NetGuardConfig{})
	if err != nil {
		t.Fatalf("NewNetGuard: %v", err)
	}
	t.Cleanup(guard.Close)
	if guard.userAgent == "" || guard.timeout <= 0 || guard.maxBytes <= 0 || guard.maxRedirects <= 0 {
		t.Fatalf("defaults not applied: %+v", guard)
	}
}

func TestNetGuardErrorMessagesDoNotContainURL(t *testing.T) {
	guard, err := NewNetGuard(NetGuardConfig{
		LookupIP: func(context.Context, string) ([]netip.Addr, error) {
			return nil, fmt.Errorf("lookup failed")
		},
	})
	if err != nil {
		t.Fatalf("NewNetGuard: %v", err)
	}
	t.Cleanup(guard.Close)

	secret := "very-secret-query"
	_, err = guard.Get(context.Background(), "http://example.com/path?"+secret)
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("error leaked URL query: %v", err)
	}
}
