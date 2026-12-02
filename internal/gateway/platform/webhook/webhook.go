// Package webhook implements the generic HMAC-authenticated HTTP adapter
// (design.md §13.7). Inbound requests are signed shared-secret webhooks that
// map to a configured gateway session; outbound assistant messages are POSTed
// to the route's callback URL.
package webhook

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"shelton/internal/gateway"
	"shelton/internal/model"
	"shelton/internal/observability"
)

const (
	// PlatformName is the adapter name used in session keys.
	PlatformName = "webhook"
	// DefaultListen is the loopback address used when Options.Listen is empty.
	DefaultListen = "127.0.0.1:8787"
	// DefaultMaxBodyBytes bounds inbound request bodies.
	DefaultMaxBodyBytes = 64 << 10
	// DefaultSignatureWindow bounds clock skew and request replay.
	DefaultSignatureWindow = 5 * time.Minute

	// TimestampHeader carries the Unix timestamp bound into the signature.
	TimestampHeader = "X-Shelton-Timestamp"
	// SignatureHeader carries "sha256=<hex HMAC-SHA256>".
	SignatureHeader = "X-Shelton-Signature"

	// MinSecretBytes rejects trivially weak shared secrets.
	MinSecretBytes = 16

	readHeaderLimit = 5 * time.Second
	readLimit       = 30 * time.Second
	writeLimit      = 30 * time.Second
	idleLimit       = 60 * time.Second
	maxHeaderBytes  = 16 << 10
	maxMessageID    = 256
	maxIdentity     = 128
)

// Route maps one inbound URL path to a gateway session and callback endpoint.
// ChatType defaults to private when empty.
type Route struct {
	Path        string
	ChatID      string
	ChatType    gateway.ChatType
	ThreadID    string
	UserID      string
	UserName    string
	CallbackURL string
}

// Options configures the adapter.
type Options struct {
	// Listen is the TCP address for the inbound HTTP server.
	Listen string
	// Secret authenticates inbound requests and signs outbound callbacks.
	Secret []byte
	// Routes must contain at least one route; paths and chat/thread pairs are
	// unique.
	Routes []Route
	// HTTPClient is used for outbound callbacks. Redirects are never followed.
	HTTPClient *http.Client
	Logger     *slog.Logger
	// Now defaults to time.Now.
	Now func() time.Time
	// MaxBodyBytes defaults to DefaultMaxBodyBytes.
	MaxBodyBytes int64
	// SignatureWindow defaults to DefaultSignatureWindow.
	SignatureWindow time.Duration
}

type compiledRoute struct {
	Route
	callback *url.URL
}

// Adapter is one inbound/outbound webhook endpoint.
type Adapter struct {
	listen  string
	secret  []byte
	routes  []Route
	byPath  map[string]compiledRoute
	byChat  map[string]compiledRoute
	client  *http.Client
	logger  *slog.Logger
	now     func() time.Time
	maxBody int64
	window  time.Duration
	dedupe  *gateway.Dedupe

	mu       sync.Mutex
	state    adapterState
	server   *http.Server
	listener net.Listener
	sink     gateway.InboundSink
	addr     string
	started  chan struct{}
	done     chan struct{}
}

type adapterState int

const (
	stateStopped adapterState = iota
	stateStarting
	stateRunning
)

// New validates options and builds an adapter. It performs no network I/O.
func New(options Options) (*Adapter, error) {
	if len(options.Secret) < MinSecretBytes {
		return nil, model.NewError(model.CodeInvalidInput, "webhook.new",
			fmt.Sprintf("shared secret must be at least %d bytes", MinSecretBytes))
	}
	listen := strings.TrimSpace(options.Listen)
	if listen == "" {
		listen = DefaultListen
	}
	if len(options.Routes) == 0 {
		return nil, model.NewError(model.CodeInvalidInput, "webhook.new",
			"at least one webhook route is required")
	}
	adapter := &Adapter{
		listen:  listen,
		secret:  append([]byte(nil), options.Secret...),
		client:  options.HTTPClient,
		logger:  options.Logger,
		now:     options.Now,
		maxBody: options.MaxBodyBytes,
		window:  options.SignatureWindow,
		byPath:  make(map[string]compiledRoute, len(options.Routes)),
		byChat:  make(map[string]compiledRoute, len(options.Routes)),
		dedupe:  gateway.NewDedupe(10*time.Minute, 4096),
		state:   stateStopped,
	}
	if adapter.logger == nil {
		adapter.logger = slog.Default()
	}
	if adapter.now == nil {
		adapter.now = time.Now
	}
	if adapter.maxBody <= 0 {
		adapter.maxBody = DefaultMaxBodyBytes
	}
	if adapter.window <= 0 {
		adapter.window = DefaultSignatureWindow
	}
	if adapter.client == nil {
		adapter.client = &http.Client{}
	} else {
		// Copy before hardening so an injected client is never mutated.
		client := *adapter.client
		adapter.client = &client
	}
	// Redirects could carry the signed payload and URL to another host.
	adapter.client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	if adapter.client.Timeout <= 0 {
		adapter.client.Timeout = 15 * time.Second
	}

	for index, route := range options.Routes {
		compiled, err := compileRoute(route)
		if err != nil {
			return nil, model.WrapErrorf(model.CodeInvalidInput, "webhook.new", err,
				"route %d", index)
		}
		if existing, ok := adapter.byPath[compiled.Path]; ok {
			return nil, model.NewError(model.CodeInvalidInput, "webhook.new",
				fmt.Sprintf("route path %q collides with chat %q", compiled.Path, existing.ChatID))
		}
		chatKey := routeKey(compiled.ChatID, compiled.ThreadID)
		if existing, ok := adapter.byChat[chatKey]; ok {
			return nil, model.NewError(model.CodeInvalidInput, "webhook.new",
				fmt.Sprintf("route chat %q collides with path %q", compiled.ChatID, existing.Path))
		}
		adapter.routes = append(adapter.routes, compiled.Route)
		adapter.byPath[compiled.Path] = compiled
		adapter.byChat[chatKey] = compiled
	}
	return adapter, nil
}

func compileRoute(route Route) (compiledRoute, error) {
	route.Path = strings.TrimSpace(route.Path)
	route.ChatID = strings.TrimSpace(route.ChatID)
	route.ThreadID = strings.TrimSpace(route.ThreadID)
	route.UserID = strings.TrimSpace(route.UserID)
	route.UserName = strings.TrimSpace(route.UserName)
	route.CallbackURL = strings.TrimSpace(route.CallbackURL)
	if !validPath(route.Path) {
		return compiledRoute{}, fmt.Errorf("path %q must be a clean absolute path", route.Path)
	}
	if !validIdentifier(route.ChatID) {
		return compiledRoute{}, fmt.Errorf("chat id %q is not a safe session segment", route.ChatID)
	}
	if route.ChatType == "" {
		route.ChatType = gateway.ChatPrivate
	}
	if !route.ChatType.Valid() {
		return compiledRoute{}, fmt.Errorf("unsupported chat type %q", route.ChatType)
	}
	if route.ThreadID != "" && !validIdentifier(route.ThreadID) {
		return compiledRoute{}, fmt.Errorf("thread id %q is not a safe session segment", route.ThreadID)
	}
	if !validIdentity(route.UserID) || !validIdentity(route.UserName) {
		return compiledRoute{}, errors.New("user id/name must be printable and at most 128 bytes")
	}
	compiled := compiledRoute{Route: route}
	if route.CallbackURL != "" {
		parsed, err := url.Parse(route.CallbackURL)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") ||
			parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" {
			return compiledRoute{}, fmt.Errorf("callback url %q must be absolute http(s) without credentials", route.CallbackURL)
		}
		compiled.callback = parsed
	}
	return compiled, nil
}

func validPath(value string) bool {
	if value == "" || len(value) > 256 || !strings.HasPrefix(value, "/") {
		return false
	}
	if strings.ContainsAny(value, "?#") {
		return false
	}
	if strings.IndexFunc(value, func(r rune) bool { return r <= ' ' || r == 0x7f }) >= 0 {
		return false
	}
	return path.Clean(value) == value
}

func validIdentifier(value string) bool {
	if value == "" || len(value) > maxIdentity {
		return false
	}
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '.', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

func validIdentity(value string) bool {
	if value == "" {
		return true
	}
	if len(value) > maxIdentity {
		return false
	}
	return strings.IndexFunc(value, func(r rune) bool { return r < ' ' || r == 0x7f }) < 0
}

func validMessageID(value string) bool {
	if value == "" || len(value) > maxMessageID {
		return false
	}
	return strings.IndexFunc(value, func(r rune) bool { return r < ' ' || r == 0x7f }) < 0
}

func routeKey(chatID, threadID string) string {
	return chatID + "\x00" + threadID
}

// Name implements gateway.PlatformAdapter.
func (a *Adapter) Name() string { return PlatformName }

// Capabilities implements gateway.PlatformAdapter. Webhook callbacks carry
// plain JSON text; media and editing are not supported.
func (a *Adapter) Capabilities() gateway.Capabilities {
	return gateway.Capabilities{
		// 8000 runes (up to 4 bytes each, and JSON-escaped) stays below the
		// 64 KiB inbound limit when a callback is chained into another
		// Shelton webhook.
		MaxTextLength: 8000,
		Markdown:      false,
		Media:         false,
		Threads:       true,
		Edit:          false,
		Typing:        false,
		// Approvals and commands are carried as callback text and parsed by
		// the gateway.
		Approval: true,
		Commands: true,
	}
}

// Start binds the configured address and begins serving inbound requests.
func (a *Adapter) Start(ctx context.Context, sink gateway.InboundSink) error {
	if ctx == nil {
		return model.NewError(model.CodeInvalidInput, "webhook.start", "context is nil")
	}
	if sink == nil {
		return model.NewError(model.CodeInvalidInput, "webhook.start", "inbound sink is nil")
	}
	if err := ctx.Err(); err != nil {
		return model.WrapError(model.CodeCanceled, "webhook.start", err)
	}

	a.mu.Lock()
	if a.state != stateStopped {
		a.mu.Unlock()
		return model.NewError(model.CodeConflict, "webhook.start", "webhook adapter is already running")
	}
	a.state = stateStarting
	a.started = make(chan struct{})
	a.mu.Unlock()

	listener, err := net.Listen("tcp", a.listen)
	if err != nil {
		a.resetStart(err)
		return model.WrapErrorf(model.CodeUnavailable, "webhook.start", err, "listen %s", a.listen)
	}
	server := &http.Server{
		Handler:           http.HandlerFunc(a.handleInbound),
		ReadHeaderTimeout: readHeaderLimit,
		ReadTimeout:       readLimit,
		WriteTimeout:      writeLimit,
		IdleTimeout:       idleLimit,
		MaxHeaderBytes:    maxHeaderBytes,
	}
	done := make(chan struct{})
	a.mu.Lock()
	a.server = server
	a.listener = listener
	a.sink = sink
	a.addr = listener.Addr().String()
	a.done = done
	a.state = stateRunning
	a.mu.Unlock()

	go a.serve(server, listener, done)
	a.finishStart()
	a.logger.Info("webhook adapter started",
		observability.Component("gateway.webhook"),
		slog.String("addr", listener.Addr().String()),
		slog.Int("routes", len(a.routes)))
	return nil
}

func (a *Adapter) resetStart(cause error) {
	if cause != nil && !errors.Is(cause, context.Canceled) {
		a.logger.Warn("webhook adapter start failed",
			observability.Component("gateway.webhook"),
			observability.Err(cause))
	}
	a.mu.Lock()
	a.state = stateStopped
	a.mu.Unlock()
	a.finishStart()
}

func (a *Adapter) finishStart() {
	a.mu.Lock()
	started := a.started
	a.started = nil
	a.mu.Unlock()
	if started != nil {
		close(started)
	}
}

func (a *Adapter) serve(server *http.Server, listener net.Listener, done chan struct{}) {
	defer close(done)
	if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		a.logger.Error("webhook server stopped unexpectedly",
			observability.Component("gateway.webhook"),
			observability.Err(err))
	}
}

// Stop shuts down the HTTP server and waits for in-flight requests. It is safe
// to call when the adapter never started.
func (a *Adapter) Stop(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	a.mu.Lock()
	if a.state == stateStopped {
		a.mu.Unlock()
		return nil
	}
	server := a.server
	started := a.started
	done := a.done
	a.mu.Unlock()

	if started != nil {
		select {
		case <-started:
		case <-ctx.Done():
			return model.WrapError(model.CodeCanceled, "webhook.stop", ctx.Err())
		}
	}
	if server != nil {
		if err := server.Shutdown(ctx); err != nil {
			_ = server.Close()
			if done != nil {
				<-done
			}
			a.mu.Lock()
			if a.server == server {
				a.state = stateStopped
				a.server, a.listener, a.sink, a.addr, a.done = nil, nil, nil, "", nil
			}
			a.mu.Unlock()
			return model.WrapError(model.CodeCanceled, "webhook.stop", err)
		}
	}
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return model.WrapError(model.CodeCanceled, "webhook.stop", ctx.Err())
		}
	}
	a.mu.Lock()
	if a.server == server {
		a.state = stateStopped
		a.server, a.listener, a.sink, a.addr, a.done = nil, nil, nil, "", nil
	}
	a.mu.Unlock()
	return nil
}

// Addr returns the address bound by Start, or an empty string before Start.
// Diagnostics and tests use it; the gateway itself does not need it.
func (a *Adapter) Addr() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.addr
}

func (a *Adapter) currentSink() (gateway.InboundSink, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.state != stateRunning || a.sink == nil {
		return nil, false
	}
	return a.sink, true
}
