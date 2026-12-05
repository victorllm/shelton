package localapi_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"shelton/internal/localapi"
	"shelton/internal/model"
)

type submitCall struct {
	key   string
	text  string
	queue bool
}

type approvalCall struct {
	id       string
	decision string
}

type fakeRuntime struct {
	mu sync.Mutex

	submissions  []submitCall
	approvals    []approvalCall
	newKeys      []string
	openCalls    []openCall
	status       localapi.SessionStatus
	messages     localapi.Messages
	submitErr    error
	openErr      error
	streams      []*fakeStream
	exists       bool
	existsErr    error
	statusCalls  int
	messageCalls int
}

type openCall struct {
	key       string
	workspace string
}

func newFakeRuntime() *fakeRuntime {
	return &fakeRuntime{
		status: localapi.SessionStatus{
			Key: "cli:local:test", SessionID: "sess-1", State: "idle",
			Model: "test-model", Status: "active", Messages: 2,
		},
		messages: localapi.Messages{
			Key: "cli:local:test", SessionID: "sess-1",
			Messages: []localapi.Message{
				{ID: "m1", Role: "user", Text: "hello"},
				{ID: "m2", Role: "assistant", Text: "reply"},
			},
		},
		exists: true,
	}
}

func (f *fakeRuntime) Submit(_ context.Context, key, text string, queue bool) (localapi.Submitted, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.submitErr != nil {
		return localapi.Submitted{}, f.submitErr
	}
	f.submissions = append(f.submissions, submitCall{key: key, text: text, queue: queue})
	return localapi.Submitted{Key: key, SessionID: "sess-1", Queued: queue}, nil
}

func (f *fakeRuntime) Subscribe(_ context.Context, key string) (localapi.EventStream, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	stream := &fakeStream{key: key, events: make(chan model.Event, 8), done: make(chan struct{})}
	f.streams = append(f.streams, stream)
	return stream, nil
}

func (f *fakeRuntime) ResolveApproval(_ context.Context, id, decision string) (localapi.ApprovalResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.approvals = append(f.approvals, approvalCall{id: id, decision: decision})
	result := localapi.ApprovalResult{ApprovalID: id, Decision: decision}
	if decision == "always" {
		result.ConfirmationRequired = true
	}
	return result, nil
}

func (f *fakeRuntime) SessionStatus(_ context.Context, key string) (localapi.SessionStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statusCalls++
	status := f.status
	status.Key = key
	return status, nil
}

func (f *fakeRuntime) SessionExists(_ context.Context, key string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.existsErr != nil {
		return false, f.existsErr
	}
	return f.exists && key == "cli:local:test", nil
}

func (f *fakeRuntime) OpenSession(_ context.Context, key, workspace string) (localapi.SessionStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.openCalls = append(f.openCalls, openCall{key: key, workspace: workspace})
	if f.openErr != nil {
		return localapi.SessionStatus{}, f.openErr
	}
	status := f.status
	status.Key = key
	if workspace != "" {
		status.Workspace = workspace
	}
	return status, nil
}

func (f *fakeRuntime) Interrupt(_ context.Context, key string) (bool, error) {
	return key == "cli:local:test", nil
}

func (f *fakeRuntime) NewSession(_ context.Context, key string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.newKeys = append(f.newKeys, key)
	return "sess-2", nil
}

func (f *fakeRuntime) Messages(_ context.Context, key string, limit int) (localapi.Messages, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.messageCalls++
	page := f.messages
	page.Key = key
	if limit > 0 && len(page.Messages) > limit {
		page.Messages = page.Messages[len(page.Messages)-limit:]
	}
	return page, nil
}

func (f *fakeRuntime) lastStream(t *testing.T) *fakeStream {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.streams) == 0 {
		t.Fatal("runtime has no subscriber")
	}
	return f.streams[len(f.streams)-1]
}

type fakeStream struct {
	key    string
	events chan model.Event
	done   chan struct{}
	once   sync.Once
}

func (s *fakeStream) Events() <-chan model.Event { return s.events }

func (s *fakeStream) Close() {
	s.once.Do(func() { close(s.done) })
}

func (s *fakeStream) finish() {
	s.once.Do(func() {
		close(s.events)
		close(s.done)
	})
}

type fakeHealth struct {
	report localapi.HealthReport
}

func (f fakeHealth) Health(context.Context) localapi.HealthReport { return f.report }

func TestHealthzIsUnauthenticatedAndReportsReadiness(t *testing.T) {
	tests := []struct {
		name       string
		reporter   localapi.HealthReporter
		wantStatus int
		wantState  string
	}{
		{
			name:       "no reporter",
			reporter:   nil,
			wantStatus: http.StatusOK,
			wantState:  localapi.HealthOK,
		},
		{
			name:       "healthy with token configured",
			reporter:   fakeHealth{report: localapi.HealthReport{Status: localapi.HealthOK, Checks: []localapi.HealthCheck{{Name: "database", Status: localapi.HealthOK}}}},
			wantStatus: http.StatusOK,
			wantState:  localapi.HealthOK,
		},
		{
			name:       "degraded stays ready",
			reporter:   fakeHealth{report: localapi.HealthReport{Status: localapi.HealthDegraded}},
			wantStatus: http.StatusOK,
			wantState:  localapi.HealthDegraded,
		},
		{
			name:       "database error is unhealthy",
			reporter:   fakeHealth{report: localapi.HealthReport{Status: localapi.HealthError}},
			wantStatus: http.StatusServiceUnavailable,
			wantState:  localapi.HealthError,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server, err := localapi.NewServer(localapi.Options{
				Runtime: newFakeRuntime(),
				Token:   "secret-token",
				Version: "test",
				Health:  test.reporter,
			})
			if err != nil {
				t.Fatalf("NewServer() error = %v", err)
			}
			httpServer := httptest.NewServer(server.Handler())
			defer httpServer.Close()

			// No Authorization header: /healthz must bypass bearer auth.
			response, err := http.Get(httpServer.URL + "/healthz")
			if err != nil {
				t.Fatalf("GET /healthz: %v", err)
			}
			defer response.Body.Close()
			if response.StatusCode != test.wantStatus {
				t.Fatalf("status = %d, want %d", response.StatusCode, test.wantStatus)
			}
			var report localapi.HealthReport
			if err := json.NewDecoder(response.Body).Decode(&report); err != nil {
				t.Fatalf("decode health report: %v", err)
			}
			if report.Status != test.wantState {
				t.Errorf("health status = %q, want %q", report.Status, test.wantState)
			}
			if report.Version != "test" {
				t.Errorf("health version = %q, want test", report.Version)
			}
		})
	}
}

func TestHealthAdvertisesWorkspace(t *testing.T) {
	server, err := localapi.NewServer(localapi.Options{
		Runtime: newFakeRuntime(), Version: "test", Workspace: "/tmp/workspace",
	})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()
	client, err := localapi.NewTCPClient(httpServer.URL, "")
	if err != nil {
		t.Fatalf("NewTCPClient() error = %v", err)
	}
	health, err := client.Health(context.Background())
	if err != nil {
		t.Fatalf("Health() error = %v", err)
	}
	if health.Workspace != "/tmp/workspace" {
		t.Errorf("workspace = %q, want /tmp/workspace", health.Workspace)
	}
}

func TestServerAuthSubmitAndErrorMapping(t *testing.T) {
	runtime := newFakeRuntime()
	server, err := localapi.NewServer(localapi.Options{Runtime: runtime, Token: "secret-token", Version: "test"})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()

	response, err := http.Get(httpServer.URL + "/local/health")
	if err != nil {
		t.Fatalf("unauthenticated health: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", response.StatusCode)
	}

	client, err := localapi.NewTCPClient(httpServer.URL, "secret-token")
	if err != nil {
		t.Fatalf("NewTCPClient() error = %v", err)
	}
	health, err := client.Health(context.Background())
	if err != nil {
		t.Fatalf("Health() error = %v", err)
	}
	if health.Status != "ok" || health.Version != "test" {
		t.Errorf("health = %+v, want ok/test", health)
	}

	submitted, err := client.Submit(context.Background(), "cli:local:test", "hello", true)
	if err != nil {
		t.Fatalf("Submit() error = %v", err)
	}
	if submitted.SessionID != "sess-1" || !submitted.Queued {
		t.Errorf("submitted = %+v", submitted)
	}
	runtime.mu.Lock()
	got := runtime.submissions
	runtime.mu.Unlock()
	if len(got) != 1 || got[0].key != "cli:local:test" || got[0].text != "hello" || !got[0].queue {
		t.Errorf("submit call = %+v", got)
	}

	status, err := client.SessionStatus(context.Background(), "cli:local:test")
	if err != nil {
		t.Fatalf("SessionStatus() error = %v", err)
	}
	if status.SessionID != "sess-1" || status.State != "idle" {
		t.Errorf("status = %+v", status)
	}

	page, err := client.Messages(context.Background(), "cli:local:test", 1)
	if err != nil {
		t.Fatalf("Messages() error = %v", err)
	}
	if len(page.Messages) != 1 || page.Messages[0].Text != "reply" {
		t.Errorf("messages = %+v", page.Messages)
	}

	stopped, err := client.Interrupt(context.Background(), "cli:local:test")
	if err != nil || !stopped {
		t.Errorf("Interrupt() = %v, %v; want true, nil", stopped, err)
	}
	sessionID, err := client.NewSession(context.Background(), "cli:local:test")
	if err != nil || sessionID != "sess-2" {
		t.Errorf("NewSession() = %q, %v", sessionID, err)
	}

	// Unknown JSON fields are rejected rather than silently ignored.
	request, _ := http.NewRequest(http.MethodPost,
		httpServer.URL+"/local/sessions/cli:local:test/messages",
		strings.NewReader(`{"text":"hello","extra":true}`))
	request.Header.Set("Authorization", "Bearer secret-token")
	request.Header.Set("Content-Type", "application/json")
	bad, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("bad request: %v", err)
	}
	defer bad.Body.Close()
	if bad.StatusCode != http.StatusBadRequest {
		t.Errorf("unknown field status = %d, want 400", bad.StatusCode)
	}
	var body struct {
		Error struct{ Code string } `json:"error"`
	}
	if err := json.NewDecoder(bad.Body).Decode(&body); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	if body.Error.Code != string(model.CodeInvalidInput) {
		t.Errorf("error code = %q", body.Error.Code)
	}

	// A bad limit is rejected before reaching the runtime.
	badLimit, err := http.NewRequest(http.MethodGet,
		httpServer.URL+"/local/sessions/cli:local:test/messages?limit=0", nil)
	if err != nil {
		t.Fatalf("build limit request: %v", err)
	}
	badLimit.Header.Set("Authorization", "Bearer secret-token")
	limitResponse, err := http.DefaultClient.Do(badLimit)
	if err != nil {
		t.Fatalf("limit request: %v", err)
	}
	defer limitResponse.Body.Close()
	if limitResponse.StatusCode != http.StatusBadRequest {
		t.Errorf("bad limit status = %d, want 400", limitResponse.StatusCode)
	}

	// A typed runtime error maps to its HTTP status.
	runtime.mu.Lock()
	runtime.submitErr = model.NewError(model.CodeInvalidInput, "test", "empty message")
	runtime.mu.Unlock()
	_, err = client.Submit(context.Background(), "cli:local:test", "", false)
	apiErr, ok := err.(*localapi.APIError)
	if !ok {
		t.Fatalf("Submit() error = %T %v, want *localapi.APIError", err, err)
	}
	if apiErr.StatusCode != http.StatusBadRequest || apiErr.Code != string(model.CodeInvalidInput) {
		t.Errorf("APIError = %+v", apiErr)
	}
}

func TestSessionExistsProbeDoesNotCreate(t *testing.T) {
	runtime := newFakeRuntime()
	server, err := localapi.NewServer(localapi.Options{Runtime: runtime})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()
	client, err := localapi.NewTCPClient(httpServer.URL, "")
	if err != nil {
		t.Fatalf("NewTCPClient() error = %v", err)
	}

	exists, err := client.SessionExists(context.Background(), "cli:local:test")
	if err != nil || !exists {
		t.Fatalf("SessionExists() = %v, %v; want true, nil", exists, err)
	}
	exists, err = client.SessionExists(context.Background(), "cli:local:missing")
	if err != nil || exists {
		t.Fatalf("SessionExists(missing) = %v, %v; want false, nil", exists, err)
	}

	runtime.mu.Lock()
	statusCalls, messageCalls := runtime.statusCalls, runtime.messageCalls
	runtime.mu.Unlock()
	if statusCalls != 0 || messageCalls != 0 {
		t.Fatalf("existence probe created or read a session: status=%d messages=%d",
			statusCalls, messageCalls)
	}

	runtime.mu.Lock()
	runtime.existsErr = model.NewError(model.CodeInvalidInput, "test", "invalid session key")
	runtime.mu.Unlock()
	_, err = client.SessionExists(context.Background(), "cli:local:test")
	apiErr, ok := err.(*localapi.APIError)
	if !ok || apiErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("SessionExists() error = %T %v, want 400", err, err)
	}
}

func TestOpenSessionRoute(t *testing.T) {
	runtime := newFakeRuntime()
	server, err := localapi.NewServer(localapi.Options{Runtime: runtime})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()
	client, err := localapi.NewTCPClient(httpServer.URL, "")
	if err != nil {
		t.Fatalf("NewTCPClient() error = %v", err)
	}

	status, err := client.OpenSession(context.Background(), "cli:local:test", "/tmp/project")
	if err != nil {
		t.Fatalf("OpenSession() error = %v", err)
	}
	if status.Key != "cli:local:test" || status.Workspace != "/tmp/project" {
		t.Fatalf("OpenSession() status = %+v", status)
	}
	runtime.mu.Lock()
	calls := append([]openCall(nil), runtime.openCalls...)
	runtime.mu.Unlock()
	if len(calls) != 1 || calls[0].workspace != "/tmp/project" {
		t.Fatalf("open calls = %+v", calls)
	}

	// Unknown JSON fields and a traversal error are rejected structurally.
	request, err := http.NewRequest(http.MethodPost,
		httpServer.URL+"/local/sessions/cli:local:test/open",
		strings.NewReader(`{"workspace":"/tmp/project","extra":true}`))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("POST /open: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown field status = %d, want 400", response.StatusCode)
	}

	runtime.mu.Lock()
	runtime.openErr = model.NewError(model.CodeConflict, "test", "different workspace")
	runtime.mu.Unlock()
	_, err = client.OpenSession(context.Background(), "cli:local:test", "/tmp/other")
	apiErr, ok := err.(*localapi.APIError)
	if !ok || apiErr.StatusCode != http.StatusConflict {
		t.Fatalf("OpenSession(conflict) error = %T %v, want 409", err, err)
	}
}

func TestMessagesBoundedTruncatesOnlyTheResponse(t *testing.T) {
	runtime := newFakeRuntime()
	long := strings.Repeat("a", 40) + "é" + strings.Repeat("b", 40)
	runtime.messages.Messages = []localapi.Message{
		{ID: "m1", Role: "user", Text: "short"},
		{ID: "m2", Role: "assistant", Text: long},
	}
	server, err := localapi.NewServer(localapi.Options{Runtime: runtime})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()
	client, err := localapi.NewTCPClient(httpServer.URL, "")
	if err != nil {
		t.Fatalf("NewTCPClient() error = %v", err)
	}

	page, err := client.MessagesBounded(context.Background(), "cli:local:test", 2, 41)
	if err != nil {
		t.Fatalf("MessagesBounded() error = %v", err)
	}
	if len(page.Messages) != 2 {
		t.Fatalf("messages = %+v", page.Messages)
	}
	if page.Messages[0].Text != "short" {
		t.Errorf("short text = %q, want unchanged", page.Messages[0].Text)
	}
	if page.Messages[1].Text != strings.Repeat("a", 40)+"..." {
		t.Errorf("long text = %q, want rune-safe truncation", page.Messages[1].Text)
	}
	runtime.mu.Lock()
	stored := runtime.messages.Messages[1].Text
	runtime.mu.Unlock()
	if stored != long {
		t.Error("bounded response modified the stored message")
	}

	full, err := client.Messages(context.Background(), "cli:local:test", 2)
	if err != nil {
		t.Fatalf("Messages() error = %v", err)
	}
	if full.Messages[1].Text != long {
		t.Error("unbounded Messages() was truncated")
	}

	bad, err := http.NewRequest(http.MethodGet,
		httpServer.URL+"/local/sessions/cli:local:test/messages?max_text_bytes=0", nil)
	if err != nil {
		t.Fatalf("build bounded request: %v", err)
	}
	response, err := http.DefaultClient.Do(bad)
	if err != nil {
		t.Fatalf("bounded request: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusBadRequest {
		t.Errorf("max_text_bytes=0 status = %d, want 400", response.StatusCode)
	}
}

func TestServerApprovalConfirmationUsesAccepted(t *testing.T) {
	runtime := newFakeRuntime()
	server, err := localapi.NewServer(localapi.Options{Runtime: runtime})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()
	client, err := localapi.NewTCPClient(httpServer.URL, "")
	if err != nil {
		t.Fatalf("NewTCPClient() error = %v", err)
	}

	result, err := client.ResolveApproval(context.Background(), "ap-1", "always")
	if err != nil {
		t.Fatalf("ResolveApproval() error = %v", err)
	}
	if !result.ConfirmationRequired {
		t.Errorf("result = %+v, want confirmation required", result)
	}
	runtime.mu.Lock()
	calls := append([]approvalCall(nil), runtime.approvals...)
	runtime.mu.Unlock()
	if len(calls) != 1 || calls[0].id != "ap-1" || calls[0].decision != "always" {
		t.Errorf("approval calls = %+v", calls)
	}
}

func TestServerSSEFramesEvents(t *testing.T) {
	runtime := newFakeRuntime()
	server, err := localapi.NewServer(localapi.Options{Runtime: runtime})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()

	response, err := http.Get(httpServer.URL + "/local/events?session=cli:local:test")
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("subscribe status = %d", response.StatusCode)
	}
	if contentType := response.Header.Get("Content-Type"); !strings.HasPrefix(contentType, "text/event-stream") {
		t.Errorf("Content-Type = %q", contentType)
	}
	reader := bufio.NewReader(response.Body)
	line, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read preamble: %v", err)
	}
	if line != ": connected\n" {
		t.Fatalf("preamble = %q", line)
	}

	stream := runtime.lastStream(t)
	stream.events <- model.Event{Type: model.EventTurnStarted, SessionID: "sess-1", TurnID: "turn-1"}

	var eventLine, dataLine string
	for i := 0; i < 4; i++ {
		line, err = reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read event: %v", err)
		}
		switch {
		case strings.HasPrefix(line, "event:"):
			eventLine = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			dataLine = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		}
	}
	if eventLine != string(model.EventTurnStarted) {
		t.Errorf("event line = %q", eventLine)
	}
	var event model.Event
	if err := json.Unmarshal([]byte(dataLine), &event); err != nil {
		t.Fatalf("decode event data: %v", err)
	}
	if event.Type != model.EventTurnStarted || event.TurnID != "turn-1" {
		t.Errorf("event = %+v", event)
	}
	stream.finish()
	_ = response.Body.Close()
}

func TestUnixClientAndRequestValidation(t *testing.T) {
	runtime := newFakeRuntime()
	server, err := localapi.NewServer(localapi.Options{Runtime: runtime})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	socket := filepath.Join(t.TempDir(), "local.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	httpServer := &http.Server{Handler: server.Handler()}
	go func() { _ = httpServer.Serve(listener) }()
	t.Cleanup(func() { _ = httpServer.Close() })

	client, err := localapi.NewUnixClient(socket)
	if err != nil {
		t.Fatalf("NewUnixClient() error = %v", err)
	}
	if _, err := client.Health(context.Background()); err != nil {
		t.Fatalf("Health() error = %v", err)
	}
	if _, err := client.Submit(context.Background(), "cli:local:test", "over unix", false); err != nil {
		t.Fatalf("Submit() error = %v", err)
	}
}

func TestClientSubscriptionDecodesSSE(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/local/events" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher := w.(http.Flusher)
		_, _ = io.WriteString(w, ": connected\n\n")
		flusher.Flush()
		payload, _ := json.Marshal(model.Event{Type: model.EventTurnFinished, TurnID: "turn-1", Status: "completed"})
		_, _ = fmt.Fprintf(w, "event: turn.finished\ndata: %s\n\n", payload)
		flusher.Flush()
	}))
	defer server.Close()

	client, err := localapi.NewTCPClient(server.URL, "")
	if err != nil {
		t.Fatalf("NewTCPClient() error = %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream, err := client.Subscribe(ctx, "cli:local:test")
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer stream.Close()
	select {
	case event, ok := <-stream.Events():
		if !ok {
			t.Fatal("event channel closed before an event")
		}
		if event.Type != model.EventTurnFinished || event.TurnID != "turn-1" {
			t.Errorf("event = %+v", event)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for the event")
	}
}

type commandCall struct {
	key   string
	text  string
	queue bool
}

type fakeCommandRuntime struct {
	mu       sync.Mutex
	calls    []commandCall
	response localapi.CommandResponse
	err      error
}

func (f *fakeCommandRuntime) Command(_ context.Context, key, text string, queue bool) (localapi.CommandResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, commandCall{key: key, text: text, queue: queue})
	if f.err != nil {
		return localapi.CommandResponse{}, f.err
	}
	response := f.response
	response.Key = key
	return response, nil
}

func TestServerAdvertisesControlPlaneOnlyWithCommands(t *testing.T) {
	legacy, err := localapi.NewServer(localapi.Options{Runtime: newFakeRuntime()})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	legacyServer := httptest.NewServer(legacy.Handler())
	defer legacyServer.Close()

	client, err := localapi.NewTCPClient(legacyServer.URL, "")
	if err != nil {
		t.Fatalf("NewTCPClient() error = %v", err)
	}
	health, err := client.Health(context.Background())
	if err != nil {
		t.Fatalf("Health() error = %v", err)
	}
	if health.HasFeature(localapi.FeatureControlPlane) {
		t.Fatalf("legacy health advertises control plane: %+v", health)
	}
	// Without a command runtime the endpoint fails closed rather than falling
	// back to the message path.
	_, err = client.Command(context.Background(), "cli:local:test", "/status", false)
	apiErr, ok := err.(*localapi.APIError)
	if !ok || apiErr.StatusCode != http.StatusNotFound || apiErr.Code != string(model.CodeNotFound) {
		t.Fatalf("command without runtime = %T %v, want 404 not_found", err, err)
	}

	commands := &fakeCommandRuntime{response: localapi.CommandResponse{
		Outcome: localapi.CommandOutcomeHandled, Text: "ok", QueueMode: true,
	}}
	modern, err := localapi.NewServer(localapi.Options{Runtime: newFakeRuntime(), Commands: commands})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	modernServer := httptest.NewServer(modern.Handler())
	defer modernServer.Close()
	modernClient, err := localapi.NewTCPClient(modernServer.URL, "")
	if err != nil {
		t.Fatalf("NewTCPClient() error = %v", err)
	}
	health, err = modernClient.Health(context.Background())
	if err != nil {
		t.Fatalf("Health() error = %v", err)
	}
	if !health.HasFeature(localapi.FeatureControlPlane) {
		t.Fatalf("modern health does not advertise control plane: %+v", health)
	}
}

func TestServerCommandEndpointForwardsAndValidates(t *testing.T) {
	commands := &fakeCommandRuntime{response: localapi.CommandResponse{
		Outcome:   localapi.CommandOutcomeRejected,
		Rejection: "unknown_command", ErrorCode: "unknown_command",
		Text: "unknown command",
	}}
	server, err := localapi.NewServer(localapi.Options{
		Runtime: newFakeRuntime(), Commands: commands, Token: "secret-token",
	})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()

	// The command endpoint inherits bearer authentication.
	anonymous, err := http.Post(httpServer.URL+"/local/sessions/cli:local:test/commands",
		"application/json", strings.NewReader(`{"text":"/status"}`))
	if err != nil {
		t.Fatalf("anonymous command: %v", err)
	}
	defer anonymous.Body.Close()
	if anonymous.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous status = %d, want 401", anonymous.StatusCode)
	}

	client, err := localapi.NewTCPClient(httpServer.URL, "secret-token")
	if err != nil {
		t.Fatalf("NewTCPClient() error = %v", err)
	}
	response, err := client.Command(context.Background(), "cli:local:test", "/status", true)
	if err != nil {
		t.Fatalf("Command() error = %v", err)
	}
	if response.Key != "cli:local:test" || response.Outcome != localapi.CommandOutcomeRejected ||
		response.Rejection != "unknown_command" || response.Text != "unknown command" {
		t.Fatalf("response = %+v", response)
	}
	commands.mu.Lock()
	calls := append([]commandCall(nil), commands.calls...)
	commands.mu.Unlock()
	if len(calls) != 1 || calls[0].key != "cli:local:test" || calls[0].text != "/status" || !calls[0].queue {
		t.Fatalf("command calls = %+v", calls)
	}

	// Strict JSON: unknown fields are rejected before reaching the service.
	request, _ := http.NewRequest(http.MethodPost,
		httpServer.URL+"/local/sessions/cli:local:test/commands",
		strings.NewReader(`{"text":"/status","principal":"local_owner"}`))
	request.Header.Set("Authorization", "Bearer secret-token")
	request.Header.Set("Content-Type", "application/json")
	bad, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("unknown field request: %v", err)
	}
	defer bad.Body.Close()
	if bad.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown field status = %d, want 400", bad.StatusCode)
	}
	commands.mu.Lock()
	if len(commands.calls) != 1 {
		t.Errorf("payload identity reached the command service: %+v", commands.calls)
	}
	commands.mu.Unlock()

	// Infrastructure failures map through the same typed error path.
	commands.mu.Lock()
	commands.err = model.NewError(model.CodeUnavailable, "test", "runtime is stopping")
	commands.mu.Unlock()
	_, err = client.Command(context.Background(), "cli:local:test", "/status", false)
	apiErr, ok := err.(*localapi.APIError)
	if !ok || apiErr.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("infrastructure error = %T %v, want 503", err, err)
	}
}

// chatCommandRuntime mimics app.localCommandPlane: a message outcome has
// already been submitted by the command endpoint. The web shell must therefore
// wait for SSE and never call /messages for the same input.
type chatCommandRuntime struct {
	runtime *fakeRuntime
}

func (c chatCommandRuntime) Command(ctx context.Context, key, text string, queue bool) (localapi.CommandResponse, error) {
	submitted, err := c.runtime.Submit(ctx, key, text, queue)
	if err != nil {
		return localapi.CommandResponse{}, err
	}
	return localapi.CommandResponse{
		Key:       key,
		SessionID: submitted.SessionID,
		Outcome:   localapi.CommandOutcomeMessage,
		Text:      text,
		Queued:    submitted.Queued,
	}, nil
}

func TestWebChatFlowFeatureAndDegradedPaths(t *testing.T) {
	runtime := newFakeRuntime()
	modern, err := localapi.NewServer(localapi.Options{
		Runtime:   runtime,
		Commands:  chatCommandRuntime{runtime: runtime},
		Token:     "secret-token",
		Workspace: "/tmp/workspace",
	})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	modernServer := httptest.NewServer(modern.Handler())
	defer modernServer.Close()

	get := func(base, path, token string) (int, []byte) {
		t.Helper()
		request, err := http.NewRequest(http.MethodGet, base+path, nil)
		if err != nil {
			t.Fatalf("build GET %s: %v", path, err)
		}
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		return response.StatusCode, body
	}
	post := func(base, path, token, body string) (int, []byte) {
		t.Helper()
		request, err := http.NewRequest(http.MethodPost, base+path, strings.NewReader(body))
		if err != nil {
			t.Fatalf("build POST %s: %v", path, err)
		}
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		request.Header.Set("Content-Type", "application/json")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		defer response.Body.Close()
		payload, _ := io.ReadAll(response.Body)
		return response.StatusCode, payload
	}

	// The browser must authenticate every chat request; only /healthz is public.
	if status, _ := get(modernServer.URL, "/local/health", ""); status != http.StatusUnauthorized {
		t.Fatalf("anonymous health status = %d, want 401", status)
	}
	status, body := get(modernServer.URL, "/local/health", "secret-token")
	if status != http.StatusOK {
		t.Fatalf("health status = %d body=%s", status, body)
	}
	var health localapi.Health
	if err := json.Unmarshal(body, &health); err != nil {
		t.Fatalf("decode health: %v", err)
	}
	if !health.HasFeature(localapi.FeatureControlPlane) || health.Workspace != "/tmp/workspace" {
		t.Fatalf("health = %+v, want control_plane and workspace", health)
	}
	if status, _ := get(modernServer.URL, "/local/sessions/cli:local:test", "secret-token"); status != http.StatusOK {
		t.Fatalf("status endpoint = %d", status)
	}
	if status, _ := get(modernServer.URL, "/local/sessions/cli:local:test/messages?limit=100", "secret-token"); status != http.StatusOK {
		t.Fatalf("messages endpoint = %d", status)
	}

	// Feature path: /commands submits once; the shell does not call /messages.
	status, body = post(modernServer.URL, "/local/sessions/cli:local:test/commands", "secret-token",
		`{"text":"hello from the web shell"}`)
	if status != http.StatusOK {
		t.Fatalf("command status = %d body=%s", status, body)
	}
	var command localapi.CommandResponse
	if err := json.Unmarshal(body, &command); err != nil {
		t.Fatalf("decode command: %v", err)
	}
	if command.Outcome != localapi.CommandOutcomeMessage || command.SessionID != "sess-1" {
		t.Fatalf("command response = %+v", command)
	}
	runtime.mu.Lock()
	submissions := append([]submitCall(nil), runtime.submissions...)
	runtime.mu.Unlock()
	if len(submissions) != 1 || submissions[0].text != "hello from the web shell" {
		t.Fatalf("submissions = %+v, want exactly the command submission", submissions)
	}

	// Degraded path: no command runtime advertises no feature, /commands fails
	// closed, and plain text goes through /messages (the only submission).
	legacyRuntime := newFakeRuntime()
	legacy, err := localapi.NewServer(localapi.Options{Runtime: legacyRuntime, Token: "secret-token"})
	if err != nil {
		t.Fatalf("legacy NewServer() error = %v", err)
	}
	legacyServer := httptest.NewServer(legacy.Handler())
	defer legacyServer.Close()
	status, body = get(legacyServer.URL, "/local/health", "secret-token")
	if status != http.StatusOK {
		t.Fatalf("legacy health status = %d body=%s", status, body)
	}
	health = localapi.Health{}
	if err := json.Unmarshal(body, &health); err != nil {
		t.Fatalf("decode legacy health: %v", err)
	}
	if health.HasFeature(localapi.FeatureControlPlane) {
		t.Fatalf("legacy health advertises control plane: %+v", health)
	}
	if status, _ := post(legacyServer.URL, "/local/sessions/cli:local:test/commands", "secret-token", `{"text":"hello"}`); status != http.StatusNotFound {
		t.Fatalf("legacy command status = %d, want 404", status)
	}
	if status, body := post(legacyServer.URL, "/local/sessions/cli:local:test/messages", "secret-token", `{"text":"hello"}`); status != http.StatusAccepted {
		t.Fatalf("legacy message status = %d body=%s", status, body)
	}
	legacyRuntime.mu.Lock()
	legacySubmissions := append([]submitCall(nil), legacyRuntime.submissions...)
	legacyRuntime.mu.Unlock()
	if len(legacySubmissions) != 1 || legacySubmissions[0].text != "hello" {
		t.Fatalf("legacy submissions = %+v", legacySubmissions)
	}
}

type gatewayEventCall struct {
	cursor     string
	sessionKey string
	limit      int
}

type fakeGatewayEventReader struct {
	mu    sync.Mutex
	calls []gatewayEventCall
	page  localapi.GatewayEventPage
	err   error
}

func (f *fakeGatewayEventReader) Read(_ context.Context, cursor, sessionKey string, limit int) (localapi.GatewayEventPage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, gatewayEventCall{cursor: cursor, sessionKey: sessionKey, limit: limit})
	return f.page, f.err
}

func (f *fakeGatewayEventReader) lastCall(t *testing.T) gatewayEventCall {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		t.Fatal("gateway event reader was not called")
	}
	return f.calls[len(f.calls)-1]
}

func TestGatewayEventsCursorEndpoint(t *testing.T) {
	createdAt := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	reader := &fakeGatewayEventReader{page: localapi.GatewayEventPage{
		Events: []localapi.GatewayEvent{{
			Seq: 4, EventID: "gwe_0123456789abcdef0123456789abcdef",
			Type: "gateway.inbound", Channel: "telegram",
			SessionKey: "gw:telegram:private:1", Summary: "inbound message",
			CreatedAt: createdAt,
		}},
		Cursor: "evt_4", HasMore: true, Reset: true, OldestSeq: 2, LatestSeq: 4,
	}}
	server, err := localapi.NewServer(localapi.Options{
		Runtime: newFakeRuntime(), Token: "secret-token", Version: "test",
		GatewayEvents: reader,
	})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()

	get := func(path, token string) (int, []byte) {
		t.Helper()
		request, err := http.NewRequest(http.MethodGet, httpServer.URL+path, nil)
		if err != nil {
			t.Fatalf("build request: %v", err)
		}
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer response.Body.Close()
		payload, _ := io.ReadAll(response.Body)
		return response.StatusCode, payload
	}

	const base = "/local/gateway/events?session=gw:telegram:private:1"
	if status, _ := get(base, ""); status != http.StatusUnauthorized {
		t.Fatalf("anonymous status = %d, want 401", status)
	}
	for name, path := range map[string]string{
		"missing session": "/local/gateway/events",
		"invalid session": "/local/gateway/events?session=bad",
		"zero limit":      base + "&limit=0",
		"too large limit": base + "&limit=1001",
		"non-numeric":     base + "&limit=ten",
	} {
		if status, body := get(path, "secret-token"); status != http.StatusBadRequest {
			t.Fatalf("%s status = %d body=%s, want 400", name, status, body)
		}
	}

	client, err := localapi.NewTCPClient(httpServer.URL, "secret-token")
	if err != nil {
		t.Fatalf("NewTCPClient() error = %v", err)
	}
	page, err := client.GatewayEvents(context.Background(), "gw:telegram:private:1", "evt_3", 50)
	if err != nil {
		t.Fatalf("GatewayEvents() error = %v", err)
	}
	if call := reader.lastCall(t); call.cursor != "evt_3" ||
		call.sessionKey != "gw:telegram:private:1" || call.limit != 50 {
		t.Fatalf("reader call = %+v", call)
	}
	if len(page.Events) != 1 || page.Events[0].Seq != 4 ||
		page.Events[0].EventID != "gwe_0123456789abcdef0123456789abcdef" ||
		page.Events[0].Summary != "inbound message" ||
		!page.Events[0].CreatedAt.Equal(createdAt) {
		t.Fatalf("page events = %+v", page.Events)
	}
	if page.Cursor != "evt_4" || !page.HasMore || !page.Reset ||
		page.OldestSeq != 2 || page.LatestSeq != 4 {
		t.Fatalf("page metadata = %+v", page)
	}

	// The client defaults an omitted limit to 100 and omits an empty cursor.
	if _, err := client.GatewayEvents(context.Background(), "gw:telegram:private:1", " ", 0); err != nil {
		t.Fatalf("default GatewayEvents() error = %v", err)
	}
	if call := reader.lastCall(t); call.cursor != "" || call.limit != 100 {
		t.Fatalf("default call = %+v, want empty cursor and limit 100", call)
	}

	// The response projection must not carry principal, queue or payload keys.
	status, body := get(base+"&cursor=evt_3&limit=1", "secret-token")
	if status != http.StatusOK {
		t.Fatalf("cursor status = %d body=%s", status, body)
	}
	for _, forbidden := range []string{"principal_id", "inbox_id", "outbox_id", "payload", "envelope"} {
		if strings.Contains(string(body), forbidden) {
			t.Fatalf("response leaks %q: %s", forbidden, body)
		}
	}

	// A reader error is surfaced through the normal error mapping.
	reader.err = model.NewError(model.CodeInvalidInput, "fake.cursor", "bad cursor")
	status, body = get(base+"&cursor=broken", "secret-token")
	if status != http.StatusBadRequest {
		t.Fatalf("reader error status = %d body=%s, want 400", status, body)
	}
	var problem struct {
		Error struct{ Code string } `json:"error"`
	}
	if err := json.Unmarshal(body, &problem); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	if problem.Error.Code != string(model.CodeInvalidInput) {
		t.Fatalf("error code = %q", problem.Error.Code)
	}

	// Without a reader (control plane disabled) the endpoint is unavailable.
	disabled, err := localapi.NewServer(localapi.Options{
		Runtime: newFakeRuntime(), Token: "secret-token",
	})
	if err != nil {
		t.Fatalf("disabled NewServer() error = %v", err)
	}
	disabledServer := httptest.NewServer(disabled.Handler())
	defer disabledServer.Close()
	request, _ := http.NewRequest(http.MethodGet, disabledServer.URL+base, nil)
	request.Header.Set("Authorization", "Bearer secret-token")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("disabled GET: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("disabled status = %d, want 404", response.StatusCode)
	}
}
