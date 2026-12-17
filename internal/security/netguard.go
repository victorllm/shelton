package security

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// NetGuardErrorCode classifies a rejected or failed web request.
type NetGuardErrorCode string

const (
	// NetCodeInvalidURL means the URL is malformed or uses a disallowed form.
	NetCodeInvalidURL NetGuardErrorCode = "invalid_url"
	// NetCodeBlocked means SSRF or domain policy rejected the target.
	NetCodeBlocked NetGuardErrorCode = "blocked_url"
	// NetCodeDNS means the target host could not be resolved.
	NetCodeDNS NetGuardErrorCode = "dns_error"
	// NetCodeTimeout means the request exceeded its deadline.
	NetCodeTimeout NetGuardErrorCode = "timeout"
	// NetCodeCanceled means the caller canceled the request.
	NetCodeCanceled NetGuardErrorCode = "canceled"
	// NetCodeTooManyRedirects means the redirect limit was exceeded.
	NetCodeTooManyRedirects NetGuardErrorCode = "too_many_redirects"
	// NetCodeResponseTooLarge means the body exceeded MaxBytes.
	NetCodeResponseTooLarge NetGuardErrorCode = "response_too_large"
	// NetCodeTransport means a connection or protocol failure occurred.
	NetCodeTransport NetGuardErrorCode = "transport_error"
)

// NetGuardError is a typed failure from NetGuard. Messages never include the
// raw URL, query string or resolved addresses.
type NetGuardError struct {
	Code    NetGuardErrorCode
	Message string
	Err     error
}

// Error implements error.
func (e *NetGuardError) Error() string {
	if e == nil {
		return "<nil>"
	}
	message := e.Message
	if message == "" {
		message = string(e.Code)
	}
	return "netguard: " + message
}

// Unwrap exposes the underlying transport error.
func (e *NetGuardError) Unwrap() error { return e.Err }

// NetGuardErrorCodeOf returns the first NetGuard error code in err.
func NetGuardErrorCodeOf(err error) (NetGuardErrorCode, bool) {
	var target *NetGuardError
	if errors.As(err, &target) {
		return target.Code, true
	}
	return "", false
}

func netError(code NetGuardErrorCode, message string, err error) *NetGuardError {
	return &NetGuardError{Code: code, Message: message, Err: err}
}

const (
	defaultNetGuardTimeout   = 20 * time.Second
	defaultNetGuardMaxBytes  = int64(2 << 20)
	defaultNetGuardRedirects = 5
	maxNetGuardURLBytes      = 2048
	maxNetGuardAddresses     = 8
	netGuardDialTimeout      = 10 * time.Second
	netGuardTLSHandshake     = 10 * time.Second
	netGuardHeaderTimeout    = 15 * time.Second
	netGuardIdleConnTimeout  = 90 * time.Second
)

// NetGuardConfig configures a NetGuard. Zero values select safe defaults.
type NetGuardConfig struct {
	// Timeout bounds one complete Get, including redirects and body reads.
	Timeout time.Duration
	// MaxBytes bounds the response body. Zero selects 2 MiB.
	MaxBytes int64
	// MaxRedirects bounds redirect hops. Zero selects 5.
	MaxRedirects int
	// AllowedDomains, when non-empty, restricts targets to exact hosts or
	// their subdomains. DeniedDomains always wins.
	AllowedDomains []string
	DeniedDomains  []string
	// UserAgent is sent on every request. Empty selects "Shelton/1.5".
	UserAgent string
	// LookupIP and DialContext are test hooks. Production callers leave them
	// nil so NetGuard uses the system resolver and dialer.
	LookupIP    func(ctx context.Context, host string) ([]netip.Addr, error)
	DialContext func(ctx context.Context, network, address string) (net.Conn, error)
}

// NetGuard performs bounded, SSRF-safe HTTP GET requests. It resolves a host
// once per hop and dials only the resolved public addresses, so a second DNS
// answer cannot redirect the connection to a private address.
type NetGuard struct {
	timeout      time.Duration
	maxBytes     int64
	maxRedirects int
	userAgent    string
	allowed      []string
	denied       []string
	lookupIP     func(ctx context.Context, host string) ([]netip.Addr, error)
	dialContext  func(ctx context.Context, network, address string) (net.Conn, error)
	transport    *http.Transport
	client       *http.Client
}

// NetResponse is a bounded HTTP response returned by NetGuard. Callers decide
// whether a non-2xx status is an error.
type NetResponse struct {
	StatusCode int
	Header     http.Header
	Body       []byte
	FinalURL   string
}

// NewNetGuard validates configuration and creates a guard.
func NewNetGuard(config NetGuardConfig) (*NetGuard, error) {
	timeout := config.Timeout
	if timeout == 0 {
		timeout = defaultNetGuardTimeout
	}
	if timeout < 0 {
		return nil, fmt.Errorf("netguard: timeout must not be negative")
	}
	maxBytes := config.MaxBytes
	if maxBytes == 0 {
		maxBytes = defaultNetGuardMaxBytes
	}
	if maxBytes < 0 {
		return nil, fmt.Errorf("netguard: max bytes must not be negative")
	}
	maxRedirects := config.MaxRedirects
	if maxRedirects == 0 {
		maxRedirects = defaultNetGuardRedirects
	}
	if maxRedirects < 0 {
		return nil, fmt.Errorf("netguard: max redirects must not be negative")
	}
	userAgent := strings.TrimSpace(config.UserAgent)
	if userAgent == "" {
		userAgent = "Shelton/1.5"
	}
	allowed, err := normalizeDomainEntries(config.AllowedDomains)
	if err != nil {
		return nil, fmt.Errorf("netguard: allowed domains: %w", err)
	}
	denied, err := normalizeDomainEntries(config.DeniedDomains)
	if err != nil {
		return nil, fmt.Errorf("netguard: denied domains: %w", err)
	}
	lookup := config.LookupIP
	if lookup == nil {
		lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	dial := config.DialContext
	if dial == nil {
		dialer := &net.Dialer{Timeout: netGuardDialTimeout, KeepAlive: 30 * time.Second}
		dial = dialer.DialContext
	}
	guard := &NetGuard{
		timeout:      timeout,
		maxBytes:     maxBytes,
		maxRedirects: maxRedirects,
		userAgent:    userAgent,
		allowed:      allowed,
		denied:       denied,
		lookupIP:     lookup,
		dialContext:  dial,
	}
	guard.transport = &http.Transport{
		Proxy:                 nil, // never route through an environment proxy
		DialContext:           guard.dialPinned,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          16,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       netGuardIdleConnTimeout,
		TLSHandshakeTimeout:   netGuardTLSHandshake,
		ResponseHeaderTimeout: netGuardHeaderTimeout,
		ExpectContinueTimeout: time.Second,
	}
	guard.client = &http.Client{
		Transport: guard.transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return guard, nil
}

// Close releases idle connections held by the guard.
func (g *NetGuard) Close() {
	if g != nil && g.transport != nil {
		g.transport.CloseIdleConnections()
	}
}

// Get fetches rawURL with a bounded GET request. Redirects are followed
// manually so each hop is revalidated. Non-2xx responses are returned to the
// caller rather than converted to errors.
func (g *NetGuard) Get(ctx context.Context, rawURL string) (*NetResponse, error) {
	if g == nil {
		return nil, netError(NetCodeTransport, "guard is not initialized", nil)
	}
	if ctx == nil {
		return nil, netError(NetCodeInvalidURL, "context is nil", nil)
	}
	ctx, cancel := context.WithTimeout(ctx, g.timeout)
	defer cancel()

	current, host, err := parseNetTarget(rawURL)
	if err != nil {
		return nil, err
	}
	if err := g.checkDomain(host); err != nil {
		return nil, err
	}
	redirects := 0
	for {
		addrs, err := g.resolve(ctx, host)
		if err != nil {
			return nil, err
		}
		pinned := pinnedTarget{host: host, addrs: addrs}
		requestCtx := context.WithValue(ctx, pinnedTargetKey{}, pinned)
		request, err := http.NewRequestWithContext(requestCtx, http.MethodGet, current.String(), nil)
		if err != nil {
			return nil, netError(NetCodeInvalidURL, "cannot build request", err)
		}
		request.Header.Set("User-Agent", g.userAgent)
		request.Header.Set("Accept", "text/html,application/xhtml+xml,text/plain,application/json,application/xml;q=0.9,*/*;q=0.8")

		response, err := g.client.Do(request)
		if err != nil {
			return nil, g.transportError(ctx, err)
		}
		if isFollowableRedirect(response.StatusCode) {
			location, locErr := response.Location()
			_ = response.Body.Close()
			if locErr != nil {
				return nil, netError(NetCodeTransport, "invalid redirect location", locErr)
			}
			redirects++
			if redirects > g.maxRedirects {
				return nil, netError(NetCodeTooManyRedirects, "redirect limit exceeded", nil)
			}
			next, nextHost, targetErr := parseNetTarget(location.String())
			if targetErr != nil {
				return nil, targetErr
			}
			if domainErr := g.checkDomain(nextHost); domainErr != nil {
				return nil, domainErr
			}
			current, host = next, nextHost
			continue
		}

		body, readErr := readNetBody(ctx, response, g.maxBytes)
		_ = response.Body.Close()
		if readErr != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return nil, netError(NetCodeTimeout, "request timed out", ctx.Err())
			}
			if errors.Is(ctx.Err(), context.Canceled) {
				return nil, netError(NetCodeCanceled, "request canceled", ctx.Err())
			}
			return nil, readErr
		}
		return &NetResponse{
			StatusCode: response.StatusCode,
			Header:     response.Header.Clone(),
			Body:       body,
			FinalURL:   current.String(),
		}, nil
	}
}

type pinnedTargetKey struct{}

type pinnedTarget struct {
	host  string
	addrs []netip.Addr
}

// dialPinned only dials the addresses resolved for the current hop.
func (g *NetGuard) dialPinned(ctx context.Context, network, address string) (net.Conn, error) {
	target, ok := ctx.Value(pinnedTargetKey{}).(pinnedTarget)
	if !ok || target.host == "" || len(target.addrs) == 0 {
		return nil, fmt.Errorf("netguard: unpinned dial refused")
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("netguard: invalid dial address: %w", err)
	}
	if normalizeHost(host) != target.host {
		return nil, fmt.Errorf("netguard: dial host does not match pinned target")
	}
	if port == "" {
		return nil, fmt.Errorf("netguard: dial port is empty")
	}
	var last error
	for _, addr := range target.addrs {
		conn, dialErr := g.dialContext(ctx, network, net.JoinHostPort(addr.String(), port))
		if dialErr == nil {
			return conn, nil
		}
		last = dialErr
	}
	if last == nil {
		last = fmt.Errorf("no resolved addresses")
	}
	return nil, last
}

func (g *NetGuard) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	var addrs []netip.Addr
	if parsed, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{parsed.Unmap()}
	} else {
		resolved, err := g.lookupIP(ctx, host)
		if err != nil {
			return nil, netError(NetCodeDNS, "cannot resolve target host", err)
		}
		for _, addr := range resolved {
			addrs = append(addrs, addr.Unmap())
		}
	}
	if len(addrs) == 0 {
		return nil, netError(NetCodeDNS, "target host has no addresses", nil)
	}
	for _, addr := range addrs {
		if !isPublicAddr(addr) {
			return nil, netError(NetCodeBlocked, "target resolves to a non-public address", nil)
		}
	}
	if len(addrs) > maxNetGuardAddresses {
		addrs = addrs[:maxNetGuardAddresses]
	}
	return addrs, nil
}

func (g *NetGuard) transportError(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return netError(NetCodeTimeout, "request timed out", err)
	}
	if errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, context.Canceled) {
		return netError(NetCodeCanceled, "request canceled", err)
	}
	return netError(NetCodeTransport, "request failed", err)
}

func readNetBody(ctx context.Context, response *http.Response, maxBytes int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if maxBytes <= 0 {
		return nil, netError(NetCodeResponseTooLarge, "response limit is not configured", nil)
	}
	if response.ContentLength > maxBytes {
		return nil, netError(NetCodeResponseTooLarge, "response exceeds the configured limit", nil)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxBytes+1))
	if err != nil {
		return nil, netError(NetCodeTransport, "cannot read response body", err)
	}
	if int64(len(body)) > maxBytes {
		return nil, netError(NetCodeResponseTooLarge, "response exceeds the configured limit", nil)
	}
	return body, nil
}

func isFollowableRedirect(status int) bool {
	switch status {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	default:
		return false
	}
}

func parseNetTarget(raw string) (*url.URL, string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, "", netError(NetCodeInvalidURL, "url is empty", nil)
	}
	if len(raw) > maxNetGuardURLBytes {
		return nil, "", netError(NetCodeInvalidURL, "url is too long", nil)
	}
	if strings.ContainsAny(raw, "\x00\r\n\t") {
		return nil, "", netError(NetCodeInvalidURL, "url contains control characters", nil)
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, "", netError(NetCodeInvalidURL, "url is malformed", err)
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, "", netError(NetCodeInvalidURL, "only http and https are allowed", nil)
	}
	if parsed.User != nil {
		return nil, "", netError(NetCodeBlocked, "url must not contain user information", nil)
	}
	if parsed.Opaque != "" {
		return nil, "", netError(NetCodeInvalidURL, "opaque urls are not allowed", nil)
	}
	host := normalizeHost(parsed.Hostname())
	if host == "" {
		return nil, "", netError(NetCodeInvalidURL, "url has no host", nil)
	}
	if !isASCII(host) || strings.Contains(host, "%") {
		return nil, "", netError(NetCodeInvalidURL, "host must be ASCII without a zone", nil)
	}
	port := parsed.Port()
	if port != "" {
		number, portErr := strconv.Atoi(port)
		if portErr != nil || number < 1 || number > 65535 {
			return nil, "", netError(NetCodeInvalidURL, "url has an invalid port", nil)
		}
	}
	parsed.Scheme = scheme
	if port == "" {
		if strings.Contains(host, ":") {
			parsed.Host = "[" + host + "]"
		} else {
			parsed.Host = host
		}
	} else {
		parsed.Host = net.JoinHostPort(host, port)
	}
	parsed.Fragment = ""
	parsed.RawFragment = ""
	return parsed, host, nil
}

func (g *NetGuard) checkDomain(host string) error {
	for _, denied := range g.denied {
		if domainMatches(denied, host) {
			return netError(NetCodeBlocked, "target host is denied by policy", nil)
		}
	}
	if len(g.allowed) == 0 {
		return nil
	}
	for _, allowed := range g.allowed {
		if domainMatches(allowed, host) {
			return nil
		}
	}
	return netError(NetCodeBlocked, "target host is not allowed by policy", nil)
}

func domainMatches(entry, host string) bool {
	return host == entry || strings.HasSuffix(host, "."+entry)
}

// PolicyURLHost validates URL syntax and returns the normalized hostname for
// policy evaluation. It does not resolve DNS or open a connection.
func PolicyURLHost(rawURL string) (string, error) {
	_, host, err := parseNetTarget(rawURL)
	if err != nil {
		return "", err
	}
	return host, nil
}

// ParseIPLiteral returns the normalized address when host is an IP literal.
func ParseIPLiteral(host string) (netip.Addr, bool) {
	addr, err := netip.ParseAddr(strings.TrimSpace(host))
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

// IsPublicAddress reports whether addr is a routable public address allowed by
// the SSRF baseline. Loopback, private, link-local, multicast and metadata
// ranges are rejected.
func IsPublicAddress(addr netip.Addr) bool {
	return isPublicAddr(addr)
}

// DomainPolicyAllows applies the same deny-wins domain allowlist matching used
// by NetGuard. Invalid entries never widen access.
func DomainPolicyAllows(host string, allowed, denied []string) (allowedOK, deniedHit bool) {
	host = normalizeHost(host)
	for _, entry := range denied {
		normalized, err := normalizeDomainEntry(entry)
		if err != nil {
			continue
		}
		if domainMatches(normalized, host) {
			return false, true
		}
	}
	if len(allowed) == 0 {
		return true, false
	}
	for _, entry := range allowed {
		normalized, err := normalizeDomainEntry(entry)
		if err != nil {
			continue
		}
		if domainMatches(normalized, host) {
			return true, false
		}
	}
	return false, false
}

// ValidateDomainEntry reports whether entry is a bare host or suffix accepted
// by NetGuard domain policy.
func ValidateDomainEntry(entry string) error {
	_, err := normalizeDomainEntry(entry)
	return err
}

func normalizeDomainEntries(entries []string) ([]string, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	result := make([]string, 0, len(entries))
	seen := make(map[string]bool, len(entries))
	for _, entry := range entries {
		normalized, err := normalizeDomainEntry(entry)
		if err != nil {
			return nil, err
		}
		if seen[normalized] {
			continue
		}
		seen[normalized] = true
		result = append(result, normalized)
	}
	return result, nil
}

func normalizeDomainEntry(entry string) (string, error) {
	normalized := normalizeHost(entry)
	normalized = strings.TrimPrefix(normalized, ".")
	if normalized == "" {
		return "", fmt.Errorf("domain entry is empty")
	}
	if len(normalized) > 253 {
		return "", fmt.Errorf("domain entry is too long")
	}
	if strings.ContainsAny(normalized, "/:@*? \t\r\n") {
		return "", fmt.Errorf("domain entry %q is not a bare host", normalized)
	}
	if strings.Contains(normalized, "..") {
		return "", fmt.Errorf("domain entry %q contains an empty label", normalized)
	}
	for _, label := range strings.Split(normalized, ".") {
		if label == "" || len(label) > 63 {
			return "", fmt.Errorf("domain entry %q has an invalid label", normalized)
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return "", fmt.Errorf("domain entry %q has an invalid label", normalized)
		}
		for _, r := range label {
			if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
				continue
			}
			return "", fmt.Errorf("domain entry %q has an invalid character", normalized)
		}
	}
	return normalized, nil
}

func normalizeHost(host string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
}

func isASCII(value string) bool {
	for _, r := range value {
		if r > 127 {
			return false
		}
	}
	return true
}

var blockedNetPrefixes = mustNetPrefixes(
	"0.0.0.0/8",
	"10.0.0.0/8",
	"100.64.0.0/10",
	"127.0.0.0/8",
	"169.254.0.0/16",
	"172.16.0.0/12",
	"192.0.0.0/24",
	"192.0.2.0/24",
	"192.168.0.0/16",
	"198.18.0.0/15",
	"198.51.100.0/24",
	"203.0.113.0/24",
	"224.0.0.0/4",
	"240.0.0.0/4",
	"::/128",
	"::1/128",
	"::ffff:0:0/96",
	"64:ff9b::/96",
	"100::/64",
	"2001:db8::/32",
	"2002::/16",
	"fc00::/7",
	"fe80::/10",
	"ff00::/8",
)

func mustNetPrefixes(values ...string) []netip.Prefix {
	prefixes := make([]netip.Prefix, 0, len(values))
	for _, value := range values {
		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			panic(fmt.Sprintf("security: invalid blocked prefix %q: %v", value, err))
		}
		prefixes = append(prefixes, prefix)
	}
	return prefixes
}

func isPublicAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return false
	}
	addr = addr.Unmap()
	if addr.IsUnspecified() || addr.IsLoopback() || addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() {
		return false
	}
	if !addr.IsGlobalUnicast() {
		return false
	}
	for _, prefix := range blockedNetPrefixes {
		if prefix.Contains(addr) {
			return false
		}
	}
	return true
}
