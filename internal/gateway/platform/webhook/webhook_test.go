package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"shelton/internal/gateway"
	"shelton/internal/model"
)

const testSecret = "0123456789abcdef"

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func testRoute() Route {
	return Route{Path: "/hooks/build", ChatID: "ci", ChatType: gateway.ChatGroup}
}

type recordingSink struct {
	mu     sync.Mutex
	events []gateway.MessageEvent
}

func (s *recordingSink) Deliver(_ context.Context, event gateway.MessageEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, event)
}

func (s *recordingSink) Events() []gateway.MessageEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]gateway.MessageEvent(nil), s.events...)
}

func newTestAdapter(t *testing.T, routes ...Route) *Adapter {
	t.Helper()
	if len(routes) == 0 {
		routes = []Route{testRoute()}
	}
	adapter, err := New(Options{
		Listen: "127.0.0.1:0",
		Secret: []byte(testSecret),
		Routes: routes,
		Logger: testLogger(),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return adapter
}

func newStartedAdapter(t *testing.T, routes ...Route) (*Adapter, *recordingSink) {
	t.Helper()
	adapter := newTestAdapter(t, routes...)
	sink := &recordingSink{}
	if err := adapter.Start(context.Background(), sink); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = adapter.Stop(ctx)
	})
	return adapter, sink
}

// unixNow returns the current Unix timestamp in the header's wire format.
func unixNow() string {
	return strconv.FormatInt(time.Now().Unix(), 10)
}

func unixAt(value time.Time) string {
	return strconv.FormatInt(value.UTC().Unix(), 10)
}

func sign(request *http.Request, secret, timestamp string, body []byte) {
	request.Header.Set(TimestampHeader, timestamp)
	request.Header.Set(SignatureHeader,
		encodeSignature(signature([]byte(secret), timestamp, request.URL.RequestURI(), body)))
}

func newSignedRequest(t *testing.T, method, rawURL string, body []byte) *http.Request {
	t.Helper()
	request, err := http.NewRequest(method, rawURL, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	sign(request, testSecret, unixNow(), body)
	return request
}

func TestSignatureWireFormat(t *testing.T) {
	body := []byte(`{"message_id":"m1","text":"hello"}`)
	got := encodeSignature(signature([]byte(testSecret), "1700000000", "/hooks/build", body))
	const want = "sha256=f5168cc5989bcae2b97be758b9b6fb9700676cf84f96a3f3b9e7e5c742cbd8c2"
	if got != want {
		t.Fatalf("signature = %q, want %q", got, want)
	}
}

func TestNewValidatesOptions(t *testing.T) {
	valid := testRoute()
	valid.CallbackURL = "https://example.com/callback"
	duplicatePath := valid
	duplicatePath.ChatID = "other"
	duplicateChat := valid
	duplicateChat.Path = "/hooks/other"
	tests := []struct {
		name   string
		option Options
	}{
		{
			name:   "short secret",
			option: Options{Secret: []byte("short"), Routes: []Route{valid}},
		},
		{
			name:   "no routes",
			option: Options{Secret: []byte(testSecret)},
		},
		{
			name:   "bad path",
			option: Options{Secret: []byte(testSecret), Routes: []Route{{Path: "hooks/build", ChatID: "ci"}}},
		},
		{
			name:   "path with query",
			option: Options{Secret: []byte(testSecret), Routes: []Route{{Path: "/hooks/build?x=1", ChatID: "ci"}}},
		},
		{
			name:   "path with traversal",
			option: Options{Secret: []byte(testSecret), Routes: []Route{{Path: "/hooks/../build", ChatID: "ci"}}},
		},
		{
			name:   "bad chat id",
			option: Options{Secret: []byte(testSecret), Routes: []Route{{Path: "/hooks/build", ChatID: "ci/../x"}}},
		},
		{
			name:   "bad chat type",
			option: Options{Secret: []byte(testSecret), Routes: []Route{{Path: "/hooks/build", ChatID: "ci", ChatType: "forum"}}},
		},
		{
			name:   "bad thread id",
			option: Options{Secret: []byte(testSecret), Routes: []Route{{Path: "/hooks/build", ChatID: "ci", ThreadID: "a b"}}},
		},
		{
			name:   "control characters in user name",
			option: Options{Secret: []byte(testSecret), Routes: []Route{{Path: "/hooks/build", ChatID: "ci", UserName: "bad\x01name"}}},
		},
		{
			name:   "callback with credentials",
			option: Options{Secret: []byte(testSecret), Routes: []Route{{Path: "/hooks/build", ChatID: "ci", CallbackURL: "https://user:pass@example.com/cb"}}},
		},
		{
			name:   "callback fragment",
			option: Options{Secret: []byte(testSecret), Routes: []Route{{Path: "/hooks/build", ChatID: "ci", CallbackURL: "https://example.com/cb#frag"}}},
		},
		{
			name:   "relative callback",
			option: Options{Secret: []byte(testSecret), Routes: []Route{{Path: "/hooks/build", ChatID: "ci", CallbackURL: "/cb"}}},
		},
		{
			name:   "duplicate path",
			option: Options{Secret: []byte(testSecret), Routes: []Route{valid, duplicatePath}},
		},
		{
			name:   "duplicate chat and thread",
			option: Options{Secret: []byte(testSecret), Routes: []Route{valid, duplicateChat}},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			adapter, err := New(test.option)
			if err == nil || adapter != nil {
				t.Fatalf("New() = %v, %v; want nil adapter and error", adapter, err)
			}
			if !model.IsCode(err, model.CodeInvalidInput) {
				t.Fatalf("error code = %v, want invalid_input (err: %v)", model.CodeOf(err), err)
			}
		})
	}
}

func TestNewAppliesDefaults(t *testing.T) {
	adapter, err := New(Options{Secret: []byte(testSecret), Routes: []Route{testRoute()}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if adapter.listen != DefaultListen {
		t.Fatalf("listen = %q, want %q", adapter.listen, DefaultListen)
	}
	if adapter.maxBody != DefaultMaxBodyBytes {
		t.Fatalf("maxBody = %d, want %d", adapter.maxBody, DefaultMaxBodyBytes)
	}
	if adapter.window != DefaultSignatureWindow {
		t.Fatalf("window = %v, want %v", adapter.window, DefaultSignatureWindow)
	}
	if adapter.client.CheckRedirect == nil || adapter.client.Timeout == 0 {
		t.Fatal("default HTTP client must bound time and redirects")
	}
	if got := adapter.Capabilities(); got.Media || got.Markdown || !got.Threads || got.MaxTextLength != 8000 {
		t.Fatalf("capabilities = %+v", got)
	}
	custom := &http.Client{}
	hardened, err := New(Options{
		Secret: []byte(testSecret), Routes: []Route{testRoute()}, HTTPClient: custom,
	})
	if err != nil {
		t.Fatalf("New with custom client: %v", err)
	}
	if hardened.client == custom {
		t.Fatal("injected HTTP client was used without hardening")
	}
	if custom.CheckRedirect != nil || custom.Timeout != 0 {
		t.Fatal("injected HTTP client was mutated")
	}
	if hardened.client.CheckRedirect == nil || hardened.client.Timeout == 0 {
		t.Fatal("copied HTTP client is not bounded")
	}
	// The same chat with a distinct thread is a distinct session.
	second := testRoute()
	second.Path = "/hooks/other"
	second.ThreadID = "t1"
	if _, err := New(Options{Secret: []byte(testSecret), Routes: []Route{testRoute(), second}}); err != nil {
		t.Fatalf("New with distinct thread: %v", err)
	}
}

func TestInboundAcceptsSignedRequest(t *testing.T) {
	adapter, sink := newStartedAdapter(t)
	body := []byte(`{"message_id":"evt-1","text":"hello there","user_id":"alice","user_name":"Alice"}`)
	request := newSignedRequest(t, http.MethodPost, "http://"+adapter.Addr()+"/hooks/build", body)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusAccepted {
		raw, _ := io.ReadAll(response.Body)
		t.Fatalf("status = %d (%s), want 202", response.StatusCode, raw)
	}
	events := sink.Events()
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	event := events[0]
	if event.Platform != gateway.PlatformWebhook || event.ChatType != gateway.ChatGroup ||
		event.ChatID != "ci" || event.MessageID != "evt-1" || event.Text != "hello there" ||
		event.UserID != "alice" || event.UserName != "Alice" {
		t.Fatalf("event = %+v", event)
	}
	if time.Since(event.ReceivedAt) > time.Minute {
		t.Fatalf("ReceivedAt = %v", event.ReceivedAt)
	}
}

func TestInboundUsesRouteIdentityDefaults(t *testing.T) {
	route := testRoute()
	route.UserID = "deploy-bot"
	route.UserName = "Deploy Bot"
	adapter, sink := newStartedAdapter(t, route)
	body := []byte(`{"message_id":"evt-1","text":"hello"}`)
	request := newSignedRequest(t, http.MethodPost, "http://"+adapter.Addr()+"/hooks/build", body)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	_ = response.Body.Close()
	events := sink.Events()
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	if events[0].UserID != "deploy-bot" || events[0].UserName != "Deploy Bot" {
		t.Fatalf("event identity = %+v", events[0])
	}
}

func TestInboundRejectsInvalidSignature(t *testing.T) {
	adapter, sink := newStartedAdapter(t)
	body := []byte(`{"message_id":"evt-1","text":"hello"}`)
	url := "http://" + adapter.Addr() + "/hooks/build"
	now := time.Now().UTC()

	tests := []struct {
		name      string
		timestamp string
		signature string
	}{
		{name: "wrong secret", timestamp: unixNow(), signature: encodeSignature(signature([]byte("another-secret-xx"), unixNow(), "/hooks/build", body))},
		{name: "missing timestamp", signature: encodeSignature(signature([]byte(testSecret), "", "/hooks/build", body))},
		{name: "missing signature", timestamp: unixNow()},
		{name: "malformed signature", timestamp: unixNow(), signature: "sha256=zzzz"},
		{name: "short signature", timestamp: unixNow(), signature: "sha256=abcd"},
		{name: "wrong algorithm", timestamp: unixNow(), signature: "sha1=" + strings.Repeat("ab", 20)},
		{name: "stale timestamp", timestamp: unixAt(now.Add(-10 * time.Minute)), signature: encodeSignature(signature([]byte(testSecret), unixAt(now.Add(-10*time.Minute)), "/hooks/build", body))},
		{name: "future timestamp", timestamp: unixAt(now.Add(10 * time.Minute)), signature: encodeSignature(signature([]byte(testSecret), unixAt(now.Add(10*time.Minute)), "/hooks/build", body))},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
			if err != nil {
				t.Fatalf("NewRequest: %v", err)
			}
			request.Header.Set("Content-Type", "application/json")
			if test.timestamp != "" {
				request.Header.Set(TimestampHeader, test.timestamp)
			}
			if test.signature != "" {
				request.Header.Set(SignatureHeader, test.signature)
			}
			response, err := http.DefaultClient.Do(request)
			if err != nil {
				t.Fatalf("Do: %v", err)
			}
			defer func() { _ = response.Body.Close() }()
			if response.StatusCode != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", response.StatusCode)
			}
		})
	}
	// A signature over the original body must fail when the body is altered.
	request, err := http.NewRequest(http.MethodPost, url, bytes.NewReader([]byte(`{"message_id":"evt-1","text":"tampered"}`)))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	request.Header.Set("Content-Type", "application/json")
	sign(request, testSecret, unixNow(), body)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("tampered body status = %d, want 401", response.StatusCode)
	}
	if events := sink.Events(); len(events) != 0 {
		t.Fatalf("delivered %d events after rejected signatures", len(events))
	}
}

func TestInboundRejectsOversizedBody(t *testing.T) {
	adapter := newTestAdapter(t)
	adapter.maxBody = 128
	body := []byte(`{"message_id":"evt-1","text":"` + strings.Repeat("a", 256) + `"}`)
	request := httptest.NewRequest(http.MethodPost, "/hooks/build", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.ContentLength = int64(len(body))
	sign(request, testSecret, unixNow(), body)
	recorder := httptest.NewRecorder()
	adapter.handleInbound(recorder, request)
	if recorder.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", recorder.Code)
	}
}

func TestInboundLimitsBodyWithoutContentLength(t *testing.T) {
	adapter := newTestAdapter(t)
	adapter.maxBody = 128
	body := []byte(`{"message_id":"evt-1","text":"` + strings.Repeat("a", 256) + `"}`)
	request := httptest.NewRequest(http.MethodPost, "/hooks/build", bytes.NewReader(body))
	request.ContentLength = -1
	request.Header.Set("Content-Type", "application/json")
	sign(request, testSecret, unixNow(), body)
	recorder := httptest.NewRecorder()
	adapter.handleInbound(recorder, request)
	if recorder.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", recorder.Code)
	}
}

func TestInboundIsIdempotentPerRoute(t *testing.T) {
	second := Route{Path: "/hooks/deploy", ChatID: "deploy", ChatType: gateway.ChatGroup}
	adapter, sink := newStartedAdapter(t, testRoute(), second)
	body := []byte(`{"message_id":"evt-1","text":"hello"}`)
	for i := 0; i < 2; i++ {
		request := newSignedRequest(t, http.MethodPost, "http://"+adapter.Addr()+"/hooks/build", body)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatalf("Do: %v", err)
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusAccepted {
			t.Fatalf("attempt %d status = %d, want 202", i, response.StatusCode)
		}
	}
	if events := sink.Events(); len(events) != 1 {
		t.Fatalf("events after replay = %d, want 1", len(events))
	}
	// The same message id on another route is a different integration.
	request := newSignedRequest(t, http.MethodPost, "http://"+adapter.Addr()+"/hooks/deploy", body)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("second route status = %d, want 202", response.StatusCode)
	}
	if events := sink.Events(); len(events) != 2 {
		t.Fatalf("events after second route = %d, want 2", len(events))
	}
}

func TestInboundRequestErrors(t *testing.T) {
	tests := []struct {
		name        string
		method      string
		path        string
		contentType string
		body        string
		validSign   bool
		wantStatus  int
	}{
		{name: "unknown route", method: http.MethodPost, path: "/hooks/nope", contentType: "application/json", body: `{"message_id":"1","text":"x"}`, validSign: true, wantStatus: http.StatusNotFound},
		{name: "unknown route unauthenticated", method: http.MethodPost, path: "/hooks/nope", contentType: "application/json", body: `{"message_id":"1","text":"x"}`, wantStatus: http.StatusUnauthorized},
		{name: "get method", method: http.MethodGet, path: "/hooks/build", contentType: "application/json", wantStatus: http.StatusMethodNotAllowed},
		{name: "missing content type", method: http.MethodPost, path: "/hooks/build", body: `{"message_id":"1","text":"x"}`, wantStatus: http.StatusUnsupportedMediaType},
		{name: "wrong content type", method: http.MethodPost, path: "/hooks/build", contentType: "text/plain", body: `{"message_id":"1","text":"x"}`, wantStatus: http.StatusUnsupportedMediaType},
		{name: "malformed json", method: http.MethodPost, path: "/hooks/build", contentType: "application/json", body: `{"message_id":`, validSign: true, wantStatus: http.StatusBadRequest},
		{name: "unknown field", method: http.MethodPost, path: "/hooks/build", contentType: "application/json", body: `{"message_id":"1","text":"x","secret":"y"}`, validSign: true, wantStatus: http.StatusBadRequest},
		{name: "trailing object", method: http.MethodPost, path: "/hooks/build", contentType: "application/json", body: `{"message_id":"1","text":"x"}{}`, validSign: true, wantStatus: http.StatusBadRequest},
		{name: "missing message id", method: http.MethodPost, path: "/hooks/build", contentType: "application/json", body: `{"text":"x"}`, validSign: true, wantStatus: http.StatusBadRequest},
		{name: "missing text", method: http.MethodPost, path: "/hooks/build", contentType: "application/json", body: `{"message_id":"1"}`, validSign: true, wantStatus: http.StatusBadRequest},
		{name: "control chars in user id", method: http.MethodPost, path: "/hooks/build", contentType: "application/json", body: `{"message_id":"1","text":"x","user_id":"a\u0001"}`, validSign: true, wantStatus: http.StatusBadRequest},
		{name: "control chars in message id", method: http.MethodPost, path: "/hooks/build", contentType: "application/json", body: `{"message_id":"a\u0001","text":"x"}`, validSign: true, wantStatus: http.StatusBadRequest},
		{name: "oversized message id", method: http.MethodPost, path: "/hooks/build", contentType: "application/json", body: `{"message_id":"` + strings.Repeat("m", 300) + `","text":"x"}`, validSign: true, wantStatus: http.StatusBadRequest},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			adapter := newTestAdapter(t)
			request := httptest.NewRequest(test.method, test.path, strings.NewReader(test.body))
			if test.contentType != "" {
				request.Header.Set("Content-Type", test.contentType)
			}
			if test.validSign {
				sign(request, testSecret, unixNow(), []byte(test.body))
			}
			recorder := httptest.NewRecorder()
			adapter.handleInbound(recorder, request)
			if recorder.Code != test.wantStatus {
				t.Fatalf("status = %d, want %d (body %s)", recorder.Code, test.wantStatus, recorder.Body.String())
			}
			if test.wantStatus == http.StatusMethodNotAllowed && recorder.Header().Get("Allow") != http.MethodPost {
				t.Fatalf("Allow = %q", recorder.Header().Get("Allow"))
			}
		})
	}
}

func TestInboundReturnsServiceUnavailableWithoutSink(t *testing.T) {
	adapter := newTestAdapter(t)
	body := []byte(`{"message_id":"1","text":"x"}`)
	request := httptest.NewRequest(http.MethodPost, "/hooks/build", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	sign(request, testSecret, unixNow(), body)
	recorder := httptest.NewRecorder()
	adapter.handleInbound(recorder, request)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", recorder.Code)
	}
}

func TestInboundRecoversSinkPanic(t *testing.T) {
	adapter := newTestAdapter(t)
	panicky := gateway.InboundSinkFunc(func(context.Context, gateway.MessageEvent) {
		panic("boom")
	})
	if err := adapter.Start(context.Background(), panicky); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = adapter.Stop(ctx)
	})
	body := []byte(`{"message_id":"evt-panic","text":"x"}`)
	request := newSignedRequest(t, http.MethodPost, "http://"+adapter.Addr()+"/hooks/build", body)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", response.StatusCode)
	}
}

func TestInboundRetryAfterSinkPanic(t *testing.T) {
	adapter := newTestAdapter(t)
	var calls atomic.Int64
	var delivered atomic.Int64
	sink := gateway.InboundSinkFunc(func(context.Context, gateway.MessageEvent) {
		if calls.Add(1) == 1 {
			panic("boom")
		}
		delivered.Add(1)
	})
	if err := adapter.Start(context.Background(), sink); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = adapter.Stop(ctx)
	})
	body := []byte(`{"message_id":"evt-panic","text":"x"}`)
	for attempt, want := range []int{http.StatusInternalServerError, http.StatusAccepted} {
		request := newSignedRequest(t, http.MethodPost, "http://"+adapter.Addr()+"/hooks/build", body)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatalf("attempt %d: %v", attempt, err)
		}
		_ = response.Body.Close()
		if response.StatusCode != want {
			t.Fatalf("attempt %d status = %d, want %d", attempt, response.StatusCode, want)
		}
	}
	if got := delivered.Load(); got != 1 {
		t.Fatalf("delivered = %d, want 1 after retry", got)
	}
}

func TestStartStopLifecycle(t *testing.T) {
	adapter := newTestAdapter(t)
	if err := adapter.Start(context.Background(), nil); err == nil || !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("Start(nil sink) error = %v", err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := adapter.Start(canceled, &recordingSink{}); err == nil || !model.IsCode(err, model.CodeCanceled) {
		t.Fatalf("Start(canceled) error = %v", err)
	}
	if err := adapter.Start(context.Background(), &recordingSink{}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if adapter.Addr() == "" {
		t.Fatal("Addr is empty after Start")
	}
	if err := adapter.Start(context.Background(), &recordingSink{}); err == nil || !model.IsCode(err, model.CodeConflict) {
		t.Fatalf("second Start error = %v", err)
	}
	if err := adapter.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if adapter.Addr() != "" {
		t.Fatalf("Addr = %q after Stop", adapter.Addr())
	}
	if err := adapter.Stop(context.Background()); err != nil {
		t.Fatalf("second Stop: %v", err)
	}
	if err := adapter.Start(context.Background(), &recordingSink{}); err != nil {
		t.Fatalf("restart: %v", err)
	}
	if err := adapter.Stop(context.Background()); err != nil {
		t.Fatalf("final Stop: %v", err)
	}
}

type callbackCapture struct {
	method    string
	path      string
	query     string
	event     string
	timestamp string
	signature string
	payload   outboundPayload
}

func TestSendSignsCallback(t *testing.T) {
	captured := make(chan callbackCapture, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, maxCallbackBody))
		if err != nil {
			t.Errorf("read body: %v", err)
		}
		item := callbackCapture{
			method:    r.Method,
			path:      r.URL.Path,
			query:     r.URL.RawQuery,
			event:     r.Header.Get(EventHeader),
			timestamp: r.Header.Get(TimestampHeader),
			signature: r.Header.Get(SignatureHeader),
		}
		_ = json.Unmarshal(body, &item.payload)
		if want := encodeSignature(signature([]byte(testSecret), item.timestamp, r.URL.RequestURI(), body)); item.signature != want {
			t.Errorf("callback signature = %q, want %q", item.signature, want)
		}
		captured <- item
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"message_id":"cb-1"}`)
	}))
	defer server.Close()

	route := testRoute()
	route.CallbackURL = server.URL + "/callback?token=abc"
	adapter := newTestAdapter(t, route)
	receipt, err := adapter.Send(context.Background(), gateway.OutboundMessage{
		ChatID: "ci", Text: "build ok", ReplyTo: "evt-1",
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if len(receipt.MessageIDs) != 1 || receipt.MessageIDs[0] != "cb-1" {
		t.Fatalf("receipt = %+v", receipt)
	}
	item := <-captured
	if item.method != http.MethodPost || item.path != "/callback" || item.query != "token=abc" {
		t.Fatalf("callback request = %+v", item)
	}
	if item.event != MessageEventName {
		t.Fatalf("event header = %q", item.event)
	}
	if item.payload.ChatID != "ci" || item.payload.Text != "build ok" || item.payload.ReplyTo != "evt-1" {
		t.Fatalf("payload = %+v", item.payload)
	}
}

func TestSendClassifiesErrors(t *testing.T) {
	var attempts atomic.Int64
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		switch r.URL.Path {
		case "/rate-limited":
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(http.StatusTooManyRequests)
		case "/bad-request":
			w.WriteHeader(http.StatusBadRequest)
		case "/redirect":
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(http.StatusFound)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer failing.Close()

	base := testRoute()
	tests := []struct {
		name        string
		callback    string
		message     gateway.OutboundMessage
		wantCode    model.ErrorCode
		retryable   bool
		retryAfter  time.Duration
		wantAttempt int64
	}{
		{
			name:     "no route",
			message:  gateway.OutboundMessage{ChatID: "unknown", Text: "x"},
			wantCode: model.CodeInvalidInput,
		},
		{
			name:     "empty text",
			callback: failing.URL + "/ok",
			message:  gateway.OutboundMessage{ChatID: "ci", Text: " "},
			wantCode: model.CodeInvalidInput,
		},
		{
			name:     "attachments",
			callback: failing.URL + "/ok",
			message:  gateway.OutboundMessage{ChatID: "ci", Text: "x", Attachments: []gateway.OutboundAttachment{{Path: "/etc/passwd"}}},
			wantCode: model.CodeUnavailable,
		},
		{
			name:        "server error",
			callback:    failing.URL + "/error",
			message:     gateway.OutboundMessage{ChatID: "ci", Text: "x"},
			retryable:   true,
			wantAttempt: 1,
		},
		{
			name:        "rate limited",
			callback:    failing.URL + "/rate-limited",
			message:     gateway.OutboundMessage{ChatID: "ci", Text: "x"},
			retryable:   true,
			retryAfter:  2 * time.Second,
			wantAttempt: 1,
		},
		{
			name:        "client error",
			callback:    failing.URL + "/bad-request",
			message:     gateway.OutboundMessage{ChatID: "ci", Text: "x"},
			wantAttempt: 1,
		},
		{
			name:        "redirect not followed",
			callback:    failing.URL + "/redirect",
			message:     gateway.OutboundMessage{ChatID: "ci", Text: "x"},
			wantAttempt: 1,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			attempts.Store(0)
			route := base
			route.Path = "/hooks/" + strings.ReplaceAll(test.name, " ", "-")
			route.CallbackURL = test.callback
			adapter := newTestAdapter(t, route)
			_, err := adapter.Send(context.Background(), test.message)
			if err == nil {
				t.Fatal("Send() error = nil")
			}
			if test.wantCode != "" && !model.IsCode(err, test.wantCode) {
				t.Fatalf("error code = %v, want %v (%v)", model.CodeOf(err), test.wantCode, err)
			}
			retryAfter, retryable := gateway.IsRetryable(err)
			if retryable != test.retryable {
				t.Fatalf("retryable = %v, want %v", retryable, test.retryable)
			}
			if retryAfter != test.retryAfter {
				t.Fatalf("retryAfter = %v, want %v", retryAfter, test.retryAfter)
			}
			if got := attempts.Load(); got != test.wantAttempt {
				t.Fatalf("attempts = %d, want %d", got, test.wantAttempt)
			}
			if strings.Contains(err.Error(), failing.URL) {
				t.Fatalf("error leaks callback url: %v", err)
			}
		})
	}

	t.Run("route without callback", func(t *testing.T) {
		adapter := newTestAdapter(t, testRoute())
		_, err := adapter.Send(context.Background(), gateway.OutboundMessage{ChatID: "ci", Text: "x"})
		if err == nil || !model.IsCode(err, model.CodeUnavailable) {
			t.Fatalf("Send error = %v", err)
		}
	})
}

func TestSendNetworkFailureIsRetryable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := server.URL
	server.Close()
	route := testRoute()
	route.CallbackURL = url + "/callback"
	adapter := newTestAdapter(t, route)
	_, err := adapter.Send(context.Background(), gateway.OutboundMessage{ChatID: "ci", Text: "x"})
	if err == nil {
		t.Fatal("Send() error = nil")
	}
	if _, retryable := gateway.IsRetryable(err); !retryable {
		t.Fatalf("network error is not retryable: %v", err)
	}
}

func TestDeliveryRetryIsBounded(t *testing.T) {
	var attempts atomic.Int64
	mode := atomic.Value{}
	mode.Store("fail")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count := attempts.Add(1)
		switch mode.Load().(string) {
		case "fail":
			w.WriteHeader(http.StatusInternalServerError)
		case "flaky":
			if count == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case "client":
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	route := testRoute()
	route.CallbackURL = server.URL + "/callback"
	adapter := newTestAdapter(t, route)
	delivery := gateway.NewDelivery(adapter, testLogger())
	delivery.Attempts = 3
	delivery.Backoff = time.Millisecond
	delivery.Sleep = func(context.Context, time.Duration) error { return nil }
	message := gateway.OutboundMessage{ChatID: "ci", Text: "x"}

	if err := delivery.Send(context.Background(), message); err == nil {
		t.Fatal("Send() error = nil")
	}
	if got := attempts.Load(); got != 3 {
		t.Fatalf("attempts = %d, want 3 (bounded retry)", got)
	}

	attempts.Store(0)
	mode.Store("flaky")
	if err := delivery.Send(context.Background(), message); err != nil {
		t.Fatalf("flaky Send: %v", err)
	}
	if got := attempts.Load(); got != 2 {
		t.Fatalf("flaky attempts = %d, want 2", got)
	}

	attempts.Store(0)
	mode.Store("client")
	if err := delivery.Send(context.Background(), message); err == nil {
		t.Fatal("client-error Send() error = nil")
	}
	if got := attempts.Load(); got != 1 {
		t.Fatalf("client-error attempts = %d, want 1", got)
	}
}

func TestSendUsesThreadRoute(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	root := testRoute()
	root.CallbackURL = server.URL + "/root"
	child := testRoute()
	child.Path = "/hooks/build/thread"
	child.ThreadID = "t1"
	child.CallbackURL = server.URL + "/thread"
	adapter := newTestAdapter(t, root, child)
	if _, err := adapter.Send(context.Background(), gateway.OutboundMessage{ChatID: "ci", Text: "root"}); err != nil {
		t.Fatalf("root Send: %v", err)
	}
	if _, err := adapter.Send(context.Background(), gateway.OutboundMessage{ChatID: "ci", ThreadID: "t1", Text: "thread"}); err != nil {
		t.Fatalf("thread Send: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(paths) != 2 || paths[0] != "/root" || paths[1] != "/thread" {
		t.Fatalf("callback paths = %v", paths)
	}
}

func TestSendRejectsCanceledContext(t *testing.T) {
	route := testRoute()
	route.CallbackURL = "http://127.0.0.1:1/cb"
	adapter := newTestAdapter(t, route)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := adapter.Send(ctx, gateway.OutboundMessage{ChatID: "ci", Text: "x"})
	if err == nil || !model.IsCode(err, model.CodeCanceled) {
		t.Fatalf("Send(canceled) error = %v", err)
	}
}
