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

	"shelton/internal/contract"
	"shelton/internal/localapi"
	"shelton/internal/localapi/localapitest"
	"shelton/internal/model"
	"shelton/internal/testutil"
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
	deleteCalls  []deleteCall
	status       localapi.SessionStatus
	messages     localapi.Messages
	resolve      localapi.SessionResolve
	submitErr    error
	openErr      error
	resolveErr   error
	deleteErr    error
	deleteResult localapi.SessionDeleteResult
	streams      []*fakeStream
	exists       bool
	existsErr    error
	statusCalls  int
	messageCalls int
}

type deleteCall struct {
	key     string
	request localapi.SessionDeleteRequest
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

func (f *fakeRuntime) Subscribe(_ context.Context, key string) (localapitest.EventStream, error) {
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

func (f *fakeRuntime) ResolveSession(_ context.Context, identifier string) (localapi.SessionResolve, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.resolveErr != nil {
		return localapi.SessionResolve{}, f.resolveErr
	}
	return f.resolve, nil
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

func (f *fakeRuntime) DeleteSession(_ context.Context, key string,
	request localapi.SessionDeleteRequest,
) (localapi.SessionDeleteResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleteCalls = append(f.deleteCalls, deleteCall{key: key, request: request})
	if f.deleteErr != nil {
		return localapi.SessionDeleteResult{}, f.deleteErr
	}
	result := f.deleteResult
	result.DryRun = request.DryRun
	if request.DryRun {
		result.Deleted = false
	}
	if result.TargetConversationID == "" {
		result.TargetConversationID = "conv-1"
	}
	return result, nil
}

func (f *fakeRuntime) ResumeSession(_ context.Context, identifier string,
	request localapi.SessionResumeRequest,
) (localapi.SessionLifecycleResult, error) {
	return localapi.SessionLifecycleResult{
		SessionID: "sess-2", SessionKey: request.Key,
		Created: true, FollowedCompression: false,
	}, nil
}

func (f *fakeRuntime) ForkSession(_ context.Context, identifier string,
	request localapi.SessionForkRequest,
) (localapi.SessionLifecycleResult, error) {
	return localapi.SessionLifecycleResult{
		SessionID: "sess-fork", SessionKey: request.Key,
		MessageCount: 2,
	}, nil
}

func (f *fakeRuntime) ArchiveSession(_ context.Context, key string,
	request localapi.SessionArchiveRequest,
) (localapi.SessionLifecycleResult, error) {
	return localapi.SessionLifecycleResult{SessionKey: key, Archived: true}, nil
}

func (f *fakeRuntime) UnarchiveSession(_ context.Context, key string) (localapi.SessionLifecycleResult, error) {
	return localapi.SessionLifecycleResult{SessionKey: key, Archived: false}, nil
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
			server, err := localapitest.NewLegacyServer(localapitest.Options{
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
	server, err := localapitest.NewLegacyServer(localapitest.Options{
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
	server, err := localapitest.NewLegacyServer(localapitest.Options{Runtime: runtime, Token: "secret-token", Version: "test"})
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
	server, err := localapitest.NewLegacyServer(localapitest.Options{Runtime: runtime})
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
	server, err := localapitest.NewLegacyServer(localapitest.Options{Runtime: runtime})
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

func TestDeleteSessionRouteRequiresConfirmAndMapsConflicts(t *testing.T) {
	runtime := newFakeRuntime()
	runtime.deleteResult = localapi.SessionDeleteResult{
		Deleted: true,
		SessionDeletePlan: model.SessionDeletePlan{
			TargetConversationID: "conv-1",
			Counts: model.SessionDeleteCounts{
				Conversations: 1, Sessions: 1, Messages: 2,
			},
		},
	}
	server, err := localapitest.NewLegacyServer(localapitest.Options{Runtime: runtime})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()
	client, err := localapi.NewTCPClient(httpServer.URL, "")
	if err != nil {
		t.Fatalf("NewTCPClient() error = %v", err)
	}
	ctx := context.Background()
	key := "cli:local:test"

	preview, err := client.DeleteSession(ctx, key, localapi.SessionDeleteRequest{DryRun: true})
	if err != nil {
		t.Fatalf("DeleteSession(dry_run) error = %v", err)
	}
	if !preview.DryRun || preview.Deleted {
		t.Fatalf("preview = %+v, want dry_run only", preview)
	}
	runtime.mu.Lock()
	calls := append([]deleteCall(nil), runtime.deleteCalls...)
	runtime.mu.Unlock()
	if len(calls) != 1 || calls[0].key != key || !calls[0].request.DryRun || calls[0].request.Confirm {
		t.Fatalf("delete calls = %+v", calls)
	}

	// A real delete without confirm is rejected before the runtime is called.
	_, err = client.DeleteSession(ctx, key, localapi.SessionDeleteRequest{})
	apiErr, ok := err.(*localapi.APIError)
	if !ok || apiErr.StatusCode != http.StatusBadRequest ||
		apiErr.Code != string(model.CodeInvalidInput) {
		t.Fatalf("DeleteSession(no confirm) error = %T %v, want 400 invalid_input", err, err)
	}
	runtime.mu.Lock()
	callCount := len(runtime.deleteCalls)
	runtime.mu.Unlock()
	if callCount != 1 {
		t.Fatalf("unconfirmed delete reached the runtime (%d calls)", callCount)
	}

	deleted, err := client.DeleteSession(ctx, key, localapi.SessionDeleteRequest{Confirm: true})
	if err != nil {
		t.Fatalf("DeleteSession(confirm) error = %v", err)
	}
	if !deleted.Deleted || deleted.TargetConversationID != "conv-1" ||
		deleted.Counts.Messages != 2 {
		t.Fatalf("deleted = %+v", deleted)
	}

	runtime.mu.Lock()
	runtime.deleteErr = model.NewError(model.CodeSessionDeleting, "test", "delete in flight")
	runtime.mu.Unlock()
	_, err = client.DeleteSession(ctx, key, localapi.SessionDeleteRequest{Confirm: true})
	apiErr, ok = err.(*localapi.APIError)
	if !ok || apiErr.StatusCode != http.StatusConflict ||
		apiErr.Code != string(model.CodeSessionDeleting) {
		t.Fatalf("DeleteSession(conflict) error = %T %v, want 409 session_deleting", err, err)
	}

	// Unknown JSON fields are rejected rather than silently ignored.
	request, err := http.NewRequest(http.MethodPost,
		httpServer.URL+"/local/sessions/cli:local:test/delete",
		strings.NewReader(`{"confirm":true,"extra":true}`))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("POST /delete: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown field status = %d, want 400", response.StatusCode)
	}
}

func TestResolveSessionRoute(t *testing.T) {
	runtime := newFakeRuntime()
	runtime.resolve = localapi.SessionResolve{
		SessionID:  "sess-2",
		SessionKey: "cli:local:resume",
		Source:     "cli",
		Status:     "interrupted",
		Active:     false,
	}
	server, err := localapitest.NewLegacyServer(localapitest.Options{Runtime: runtime})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()
	client, err := localapi.NewTCPClient(httpServer.URL, "")
	if err != nil {
		t.Fatalf("NewTCPClient() error = %v", err)
	}

	resolved, err := client.ResolveSession(context.Background(), "sess-2")
	if err != nil {
		t.Fatalf("ResolveSession() error = %v", err)
	}
	if resolved.SessionID != "sess-2" || resolved.SessionKey != "cli:local:resume" ||
		resolved.Status != "interrupted" || resolved.Active {
		t.Fatalf("ResolveSession() = %+v", resolved)
	}

	_, err = client.ResolveSession(context.Background(), "")
	apiErr, ok := err.(*localapi.APIError)
	if !ok || apiErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("ResolveSession(empty) error = %T %v, want 400", err, err)
	}

	runtime.mu.Lock()
	runtime.resolveErr = model.NewError(model.CodeConflict, "test", "not attachable")
	runtime.mu.Unlock()
	_, err = client.ResolveSession(context.Background(), "sess-ended")
	apiErr, ok = err.(*localapi.APIError)
	if !ok || apiErr.StatusCode != http.StatusConflict {
		t.Fatalf("ResolveSession(conflict) error = %T %v, want 409", err, err)
	}
}

func TestMessagesBoundedTruncatesOnlyTheResponse(t *testing.T) {
	runtime := newFakeRuntime()
	long := strings.Repeat("a", 40) + "é" + strings.Repeat("b", 40)
	runtime.messages.Messages = []localapi.Message{
		{ID: "m1", Role: "user", Text: "short"},
		{ID: "m2", Role: "assistant", Text: long},
	}
	server, err := localapitest.NewLegacyServer(localapitest.Options{Runtime: runtime})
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
	server, err := localapitest.NewLegacyServer(localapitest.Options{Runtime: runtime})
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
	runtime.resolve = localapi.SessionResolve{
		SessionID: "sess-stable", SessionKey: "cli:local:test",
	}
	server, err := localapitest.NewLegacyServer(localapitest.Options{Runtime: runtime})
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
	stream.events <- model.Event{Type: model.EventTurnStarted, SessionID: "sess-1",
		ConversationID: "conv-internal", TurnID: "turn-1"}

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
	sseEvent := testutil.AssertAllowedFields(t, []byte(dataLine),
		"type", "at", "session_id", "turn_id", "tool_call_id", "tool_name",
		"text", "status", "usage", "error", "data")
	testutil.AssertObjectNoFields(t, sseEvent, "conversation_id",
		"active_session_id", "parent_session_id", "session_keys", "segments", "bindings")
	var event model.Event
	if err := json.Unmarshal([]byte(dataLine), &event); err != nil {
		t.Fatalf("decode event data: %v", err)
	}
	if event.Type != model.EventTurnStarted || event.TurnID != "turn-1" ||
		event.SessionID != "sess-stable" || event.ConversationID != "" {
		t.Errorf("event = %+v", event)
	}
	stream.finish()
	_ = response.Body.Close()
}

func TestEventsAcceptStableSessionIdentifier(t *testing.T) {
	runtime := newFakeRuntime()
	runtime.resolve = localapi.SessionResolve{
		SessionID: "sess-stable", SessionKey: "cli:local:test",
	}
	server, err := localapitest.NewLegacyServer(localapitest.Options{Runtime: runtime})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()

	response, err := http.Get(httpServer.URL + "/local/events?session=sess-stable")
	if err != nil {
		t.Fatalf("subscribe by stable id: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", response.StatusCode)
	}
	reader := bufio.NewReader(response.Body)
	if _, err := reader.ReadString('\n'); err != nil {
		t.Fatalf("read preamble: %v", err)
	}
	stream := runtime.lastStream(t)
	if stream.key != "cli:local:test" {
		t.Fatalf("subscribed key = %q, want binding key cli:local:test", stream.key)
	}
	stream.finish()
}

func TestPublicSessionJSONFieldWhitelists(t *testing.T) {
	runtime := newFakeRuntime()
	runtime.resolve = localapi.SessionResolve{
		SessionID: "sess-1", SessionKey: "cli:local:test",
		Source: "cli", Status: "active", Active: true,
	}
	server, err := localapitest.NewLegacyServer(localapitest.Options{
		Runtime:       runtime,
		ContractModel: stubContractModel{},
		Commands: &fakeCommandRuntime{response: localapi.CommandResponse{
			Outcome: localapi.CommandOutcomeHandled, Text: "ok", QueueMode: true,
		}},
	})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()

	forbidden := []string{
		"conversation_id", "active_session_id", "parent_session_id",
		"session_keys", "segments", "bindings", "conversationId",
	}
	// Local helper to keep the per-endpoint whitelist explicit.
	check := func(payload []byte, allowed ...string) map[string]any {
		t.Helper()
		object := testutil.AssertAllowedFields(t, payload, allowed...)
		testutil.AssertObjectNoFields(t, object, forbidden...)
		return object
	}
	get := func(path string) []byte {
		t.Helper()
		response, err := http.Get(httpServer.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer response.Body.Close()
		payload, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatalf("read GET %s: %v", path, err)
		}
		if response.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d body=%s", path, response.StatusCode, payload)
		}
		return payload
	}
	post := func(path, body string, wantStatus int) []byte {
		t.Helper()
		response, err := http.Post(httpServer.URL+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		defer response.Body.Close()
		payload, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatalf("read POST %s: %v", path, err)
		}
		if response.StatusCode != wantStatus {
			t.Fatalf("POST %s status = %d, want %d body=%s", path, response.StatusCode, wantStatus, payload)
		}
		return payload
	}

	status := check(get("/local/sessions/cli:local:test"),
		"key", "session_id", "state", "queue_mode", "queued", "model",
		"workspace", "status", "messages", "pending_approvals")
	if status["session_id"] != "sess-1" {
		t.Fatalf("status body = %+v", status)
	}
	check(get("/local/sessions/resolve?session_id=sess-1"),
		"session_id", "session_key", "source", "status", "active")
	check(post("/local/sessions/cli:local:test/messages", `{"text":"hello"}`, http.StatusAccepted),
		"key", "session_id", "queued")
	check(get("/local/sessions/cli:local:test/messages"),
		"key", "session_id", "messages")
	lifecycleAllowed := []string{"session_id", "session_key", "created",
		"followed_compression", "message_count", "archived"}
	check(post("/local/sessions/cli:local:test/resume", `{"key":"cli:local:resumed"}`, http.StatusOK),
		lifecycleAllowed...)
	check(post("/local/sessions/cli:local:test/fork", `{"key":"cli:local:fork"}`, http.StatusOK),
		lifecycleAllowed...)
	check(post("/local/sessions/cli:local:test/archive", `{}`, http.StatusOK),
		lifecycleAllowed...)
	check(post("/local/sessions/cli:local:test/unarchive", `{}`, http.StatusOK),
		lifecycleAllowed...)
	check(get("/local/sessions/cli:local:test/model"),
		"model", "session_id", "provider", "source", "busy", "archived",
		"model_info", "last_turn")
	check(post("/local/sessions/cli:local:test/commands", `{"text":"/status"}`, http.StatusOK),
		"key", "session_id", "outcome", "name", "text", "rejection",
		"error_code", "retry_after_ms", "queued", "queue_mode")
}

func TestUnixClientAndRequestValidation(t *testing.T) {
	runtime := newFakeRuntime()
	server, err := localapitest.NewLegacyServer(localapitest.Options{Runtime: runtime})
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
	legacy, err := localapitest.NewLegacyServer(localapitest.Options{Runtime: newFakeRuntime()})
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
	modern, err := localapitest.NewLegacyServer(localapitest.Options{Runtime: newFakeRuntime(), Commands: commands})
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
	server, err := localapitest.NewLegacyServer(localapitest.Options{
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
	modern, err := localapitest.NewLegacyServer(localapitest.Options{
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
	legacy, err := localapitest.NewLegacyServer(localapitest.Options{Runtime: legacyRuntime, Token: "secret-token"})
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
	server, err := localapitest.NewLegacyServer(localapitest.Options{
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
	disabled, err := localapitest.NewLegacyServer(localapitest.Options{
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

// scriptedGatewayEventReader returns a fixed first page and then follow pages
// in order, recording every call so tests can assert cursor precedence. Once
// the script is exhausted it returns an empty page that keeps the last cursor.
type scriptedGatewayEventReader struct {
	mu      sync.Mutex
	initial localapi.GatewayEventPage
	follow  []localapi.GatewayEventPage
	err     error
	calls   []gatewayEventCall
}

func (f *scriptedGatewayEventReader) Read(_ context.Context, cursor, sessionKey string, limit int) (localapi.GatewayEventPage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, gatewayEventCall{cursor: cursor, sessionKey: sessionKey, limit: limit})
	index := len(f.calls) - 1
	if f.err != nil {
		return localapi.GatewayEventPage{}, f.err
	}
	if index == 0 {
		return f.initial, nil
	}
	if index-1 < len(f.follow) {
		return f.follow[index-1], nil
	}
	cursorValue := f.initial.Cursor
	for _, page := range f.follow {
		if page.Cursor != "" {
			cursorValue = page.Cursor
		}
	}
	return localapi.GatewayEventPage{Cursor: cursorValue}, nil
}

func (f *scriptedGatewayEventReader) callSnapshot() []gatewayEventCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]gatewayEventCall(nil), f.calls...)
}

func waitForGatewayEventCalls(t *testing.T, reader *scriptedGatewayEventReader, want int) []gatewayEventCall {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if calls := reader.callSnapshot(); len(calls) >= want {
			return calls
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("reader calls = %d, want at least %d", len(reader.callSnapshot()), want)
	return nil
}

type gatewaySSEFrame struct {
	id    string
	event string
	data  string
}

// readGatewaySSEFrame reads one SSE frame, skipping comment/ping lines.
func readGatewaySSEFrame(t *testing.T, reader *bufio.Reader) gatewaySSEFrame {
	t.Helper()
	frame := gatewaySSEFrame{}
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read SSE frame: %v (frame=%+v)", err, frame)
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			if frame.id != "" || frame.event != "" || frame.data != "" {
				return frame
			}
			continue
		}
		switch {
		case strings.HasPrefix(line, "id: "):
			frame.id = strings.TrimPrefix(line, "id: ")
		case strings.HasPrefix(line, "event: "):
			frame.event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			frame.data = strings.TrimPrefix(line, "data: ")
		}
	}
}

// openGatewayEventStream opens an authenticated stream and registers cleanup
// that cancels the request context and closes the body. The 10s safety timer
// stops a blocked read from hanging the whole test binary.
func openGatewayEventStream(t *testing.T, baseURL, query string, headers http.Header) *http.Response {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	request, err := http.NewRequestWithContext(ctx, http.MethodGet,
		baseURL+"/local/gateway/events/stream?"+query, nil)
	if err != nil {
		cancel()
		t.Fatalf("build stream request: %v", err)
	}
	request.Header.Set("Authorization", "Bearer secret-token")
	for name, values := range headers {
		request.Header[name] = values
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		cancel()
		t.Fatalf("open stream: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		response.Body.Close()
		cancel()
		t.Fatalf("stream status = %d body=%s", response.StatusCode, body)
	}
	timer := time.AfterFunc(10*time.Second, cancel)
	t.Cleanup(func() {
		timer.Stop()
		cancel()
		response.Body.Close()
	})
	return response
}

func TestGatewayEventStreamReplayFrames(t *testing.T) {
	createdAt := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	reader := &scriptedGatewayEventReader{initial: localapi.GatewayEventPage{
		Events: []localapi.GatewayEvent{{
			Seq: 4, EventID: "gwe_0123456789abcdef0123456789abcdef",
			Type: "gateway.inbound", Channel: "telegram",
			SessionKey: "gw:telegram:private:1", Summary: "inbound message",
			CreatedAt: createdAt,
		}},
		Cursor: "evt_4", Reset: true, OldestSeq: 2, LatestSeq: 4,
	}}
	server, err := localapitest.NewLegacyServer(localapitest.Options{
		Runtime: newFakeRuntime(), Token: "secret-token", GatewayEvents: reader,
	})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	httpServer := httptest.NewServer(server.Handler())
	t.Cleanup(httpServer.Close)

	response := openGatewayEventStream(t, httpServer.URL,
		"session=gw:telegram:private:1&cursor=evt_1", nil)
	if contentType := response.Header.Get("Content-Type"); contentType != "text/event-stream" {
		t.Fatalf("content type = %q, want text/event-stream", contentType)
	}
	if cacheControl := response.Header.Get("Cache-Control"); cacheControl != "no-cache" {
		t.Fatalf("cache control = %q, want no-cache", cacheControl)
	}
	stream := bufio.NewReader(response.Body)

	reset := readGatewaySSEFrame(t, stream)
	if reset.event != "reset" {
		t.Fatalf("first frame = %+v, want reset", reset)
	}
	var bounds struct {
		OldestSeq int64 `json:"oldest_seq"`
		LatestSeq int64 `json:"latest_seq"`
	}
	if err := json.Unmarshal([]byte(reset.data), &bounds); err != nil {
		t.Fatalf("decode reset: %v (%s)", err, reset.data)
	}
	if bounds.OldestSeq != 2 || bounds.LatestSeq != 4 {
		t.Fatalf("reset bounds = %+v", bounds)
	}

	event := readGatewaySSEFrame(t, stream)
	if event.event != "gateway.event" || event.id != "4" {
		t.Fatalf("event frame = %+v", event)
	}
	for _, forbidden := range []string{
		"principal_id", "inbox_id", "outbox_id", "payload", "envelope", "prn_", "gwi_", "gwo_",
	} {
		if strings.Contains(event.data, forbidden) {
			t.Fatalf("stream leaks %q: %s", forbidden, event.data)
		}
	}
	var projected localapi.GatewayEvent
	if err := json.Unmarshal([]byte(event.data), &projected); err != nil {
		t.Fatalf("decode event: %v (%s)", err, event.data)
	}
	if projected.Seq != 4 || projected.EventID != "gwe_0123456789abcdef0123456789abcdef" ||
		projected.Type != "gateway.inbound" || projected.Channel != "telegram" ||
		projected.SessionKey != "gw:telegram:private:1" ||
		projected.Summary != "inbound message" || !projected.CreatedAt.Equal(createdAt) {
		t.Fatalf("projected event = %+v", projected)
	}
	if call := waitForGatewayEventCalls(t, reader, 1)[0]; call.cursor != "evt_1" ||
		call.sessionKey != "gw:telegram:private:1" || call.limit != 100 {
		t.Fatalf("first read call = %+v", call)
	}
}

func TestGatewayEventStreamFollowsNewEvents(t *testing.T) {
	reader := &scriptedGatewayEventReader{
		initial: localapi.GatewayEventPage{Cursor: "evt_0", OldestSeq: 1, LatestSeq: 1},
		follow: []localapi.GatewayEventPage{{
			Events: []localapi.GatewayEvent{{
				Seq: 2, EventID: "gwe_ffffffffffffffffffffffffffffffff",
				Type: "gateway.delivery.sent", Channel: "telegram",
				SessionKey: "gw:telegram:private:1", Summary: "delivered",
				CreatedAt: time.Date(2026, 12, 6, 9, 1, 0, 0, time.UTC),
			}},
			Cursor: "evt_2", OldestSeq: 1, LatestSeq: 2,
		}},
	}
	server, err := localapitest.NewLegacyServer(localapitest.Options{
		Runtime: newFakeRuntime(), Token: "secret-token", GatewayEvents: reader,
	})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	httpServer := httptest.NewServer(server.Handler())
	t.Cleanup(httpServer.Close)

	response := openGatewayEventStream(t, httpServer.URL, "session=gw:telegram:private:1", nil)
	stream := bufio.NewReader(response.Body)
	event := readGatewaySSEFrame(t, stream)
	if event.event != "gateway.event" || event.id != "2" ||
		!strings.Contains(event.data, `"summary":"delivered"`) {
		t.Fatalf("follow frame = %+v", event)
	}
	calls := waitForGatewayEventCalls(t, reader, 2)
	if calls[0].cursor != "" {
		t.Fatalf("fresh cursor = %q, want empty", calls[0].cursor)
	}
	if calls[1].cursor != "evt_0" {
		t.Fatalf("follow cursor = %q, want evt_0", calls[1].cursor)
	}
}

func TestGatewayEventStreamCursorPrecedenceAndAuth(t *testing.T) {
	reader := &scriptedGatewayEventReader{initial: localapi.GatewayEventPage{Cursor: "evt_9"}}
	server, err := localapitest.NewLegacyServer(localapitest.Options{
		Runtime: newFakeRuntime(), Token: "secret-token", GatewayEvents: reader,
	})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	httpServer := httptest.NewServer(server.Handler())
	t.Cleanup(httpServer.Close)

	// Last-Event-ID carries the bare sequence we emit as the SSE id.
	first := openGatewayEventStream(t, httpServer.URL,
		"session=gw:telegram:private:1", http.Header{"Last-Event-Id": []string{"42"}})
	_ = first
	waitForGatewayEventCalls(t, reader, 1)
	if calls := reader.callSnapshot(); calls[0].cursor != "evt_42" {
		t.Fatalf("Last-Event-ID cursor = %q, want evt_42", calls[0].cursor)
	}

	// The query cursor wins over the header.
	second := openGatewayEventStream(t, httpServer.URL,
		"session=gw:telegram:private:1&cursor=evt_7", http.Header{"Last-Event-Id": []string{"42"}})
	_ = second
	calls := waitForGatewayEventCalls(t, reader, 2)
	if calls[1].cursor != "evt_7" {
		t.Fatalf("query cursor = %q, want evt_7", calls[1].cursor)
	}

	// Authentication and validation failures stay ordinary JSON responses.
	do := func(path string, auth bool) (int, string) {
		t.Helper()
		request, _ := http.NewRequest(http.MethodGet, httpServer.URL+path, nil)
		if auth {
			request.Header.Set("Authorization", "Bearer secret-token")
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		return response.StatusCode, string(body)
	}
	if status, _ := do("/local/gateway/events/stream?session=gw:telegram:private:1", false); status != http.StatusUnauthorized {
		t.Fatalf("anonymous status = %d, want 401", status)
	}
	for name, path := range map[string]string{
		"missing session": "/local/gateway/events/stream",
		"invalid session": "/local/gateway/events/stream?session=bad",
	} {
		if status, body := do(path, true); status != http.StatusBadRequest {
			t.Fatalf("%s status = %d body=%s, want 400", name, status, body)
		}
	}

	// An invalid cursor is rejected before any SSE header is written.
	reader.mu.Lock()
	reader.err = model.NewError(model.CodeInvalidInput, "fake.cursor", "bad cursor")
	reader.mu.Unlock()
	if status, body := do("/local/gateway/events/stream?session=gw:telegram:private:1&cursor=broken", true); status != http.StatusBadRequest {
		t.Fatalf("invalid cursor status = %d body=%s, want 400", status, body)
	}

	// Without a reader (control plane disabled) the endpoint answers 404.
	disabled, err := localapitest.NewLegacyServer(localapitest.Options{
		Runtime: newFakeRuntime(), Token: "secret-token",
	})
	if err != nil {
		t.Fatalf("disabled NewServer() error = %v", err)
	}
	disabledServer := httptest.NewServer(disabled.Handler())
	t.Cleanup(disabledServer.Close)
	request, _ := http.NewRequest(http.MethodGet,
		disabledServer.URL+"/local/gateway/events/stream?session=gw:telegram:private:1", nil)
	request.Header.Set("Authorization", "Bearer secret-token")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("disabled stream: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("disabled stream status = %d, want 404", response.StatusCode)
	}
}

func TestGatewayEventStreamConnectionCap(t *testing.T) {
	reader := &scriptedGatewayEventReader{initial: localapi.GatewayEventPage{Cursor: "evt_0"}}
	server, err := localapitest.NewLegacyServer(localapitest.Options{
		Runtime: newFakeRuntime(), Token: "secret-token", GatewayEvents: reader,
	})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	httpServer := httptest.NewServer(server.Handler())
	t.Cleanup(httpServer.Close)

	const streams = 16
	responses := make([]*http.Response, 0, streams)
	cancels := make([]context.CancelFunc, 0, streams)
	defer func() {
		for _, cancel := range cancels {
			cancel()
		}
		for _, response := range responses {
			response.Body.Close()
		}
	}()
	for index := 0; index < streams; index++ {
		ctx, cancel := context.WithCancel(context.Background())
		request, err := http.NewRequestWithContext(ctx, http.MethodGet,
			httpServer.URL+"/local/gateway/events/stream?session=gw:telegram:private:1", nil)
		if err != nil {
			t.Fatalf("build stream %d: %v", index, err)
		}
		request.Header.Set("Authorization", "Bearer secret-token")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatalf("open stream %d: %v", index, err)
		}
		if response.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(response.Body)
			response.Body.Close()
			t.Fatalf("stream %d status = %d body=%s", index, response.StatusCode, body)
		}
		// The slot is acquired before the first read; waiting for the
		// connected comment proves this connection is holding one.
		readerForStream := bufio.NewReader(response.Body)
		line, err := readerForStream.ReadString('\n')
		if err != nil || !strings.HasPrefix(line, ": connected") {
			t.Fatalf("stream %d first line = %q err=%v", index, line, err)
		}
		responses = append(responses, response)
		cancels = append(cancels, cancel)
	}

	request, _ := http.NewRequest(http.MethodGet,
		httpServer.URL+"/local/gateway/events/stream?session=gw:telegram:private:1", nil)
	request.Header.Set("Authorization", "Bearer secret-token")
	over, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("over-cap stream: %v", err)
	}
	defer over.Body.Close()
	if over.StatusCode != http.StatusTooManyRequests {
		body, _ := io.ReadAll(over.Body)
		t.Fatalf("over-cap status = %d body=%s, want 429", over.StatusCode, body)
	}
}

func TestGatewayEventStreamStopsOnContextCancel(t *testing.T) {
	reader := &scriptedGatewayEventReader{initial: localapi.GatewayEventPage{Cursor: "evt_0"}}
	server, err := localapitest.NewLegacyServer(localapitest.Options{
		Runtime: newFakeRuntime(), Token: "secret-token", GatewayEvents: reader,
	})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	request := httptest.NewRequest(http.MethodGet,
		"/local/gateway/events/stream?session=gw:telegram:private:1", nil).WithContext(ctx)
	request.Header.Set("Authorization", "Bearer secret-token")
	recorder := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		server.Handler().ServeHTTP(recorder, request)
		close(done)
	}()
	waitForGatewayEventCalls(t, reader, 1)
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("stream handler did not return after context cancellation")
	}
	if !strings.Contains(recorder.Body.String(), ": connected") {
		t.Fatalf("stream body = %q", recorder.Body.String())
	}
}

func TestGatewayEventStreamDrainsBacklogWithoutPollDelay(t *testing.T) {
	reader := &scriptedGatewayEventReader{
		initial: localapi.GatewayEventPage{
			Events: []localapi.GatewayEvent{{
				Seq: 1, EventID: "gwe_11111111111111111111111111111111",
				Type: "gateway.inbound", Channel: "telegram",
				SessionKey: "gw:telegram:private:1", Summary: "first",
				CreatedAt: time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC),
			}},
			Cursor: "evt_1", HasMore: true, OldestSeq: 1, LatestSeq: 2,
		},
		follow: []localapi.GatewayEventPage{{
			Events: []localapi.GatewayEvent{{
				Seq: 2, EventID: "gwe_22222222222222222222222222222222",
				Type: "gateway.delivery.sent", Channel: "telegram",
				SessionKey: "gw:telegram:private:1", Summary: "second",
				CreatedAt: time.Date(2026, 12, 6, 9, 1, 0, 0, time.UTC),
			}},
			Cursor: "evt_2", OldestSeq: 1, LatestSeq: 2,
		}},
	}
	server, err := localapitest.NewLegacyServer(localapitest.Options{
		Runtime: newFakeRuntime(), Token: "secret-token", GatewayEvents: reader,
	})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	httpServer := httptest.NewServer(server.Handler())
	t.Cleanup(httpServer.Close)

	response := openGatewayEventStream(t, httpServer.URL, "session=gw:telegram:private:1", nil)
	stream := bufio.NewReader(response.Body)
	first := readGatewaySSEFrame(t, stream)
	second := readGatewaySSEFrame(t, stream)
	if first.id != "1" || second.id != "2" {
		t.Fatalf("frames = %+v / %+v", first, second)
	}
	if calls := waitForGatewayEventCalls(t, reader, 2); calls[1].cursor != "evt_1" {
		t.Fatalf("drain cursor = %q, want evt_1", calls[1].cursor)
	}
}

type fakeContentRuntime struct {
	*fakeRuntime
	uploads []struct {
		key, name, mime string
		data            []byte
	}
	contents []localapi.Submitted
	parts    [][]model.ContentPart
}

func (f *fakeContentRuntime) ImportAttachment(_ context.Context, key, name, mimeType string, data []byte, _ string) (model.ContentPart, error) {
	f.uploads = append(f.uploads, struct {
		key, name, mime string
		data            []byte
	}{key, name, mimeType, append([]byte(nil), data...)})
	return model.ContentPart{Type: model.ContentImage, Ref: "att_" + strings.Repeat("a", 64), Name: name, MIMEType: mimeType}, nil
}

func (f *fakeContentRuntime) SubmitContent(_ context.Context, key, text string, attachments []model.ContentPart, queue bool) (localapi.Submitted, error) {
	f.contents = append(f.contents, localapi.Submitted{Key: key, SessionID: "sess-1", Queued: queue})
	f.parts = append(f.parts, append([]model.ContentPart(nil), attachments...))
	return f.contents[len(f.contents)-1], nil
}

func TestAttachmentUploadAndContentSubmit(t *testing.T) {
	runtime := &fakeContentRuntime{fakeRuntime: newFakeRuntime()}
	server, err := localapitest.NewLegacyServer(localapitest.Options{Runtime: runtime, Token: "secret-token", Version: "test"})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()
	client, err := localapi.NewTCPClient(httpServer.URL, "secret-token")
	if err != nil {
		t.Fatalf("NewTCPClient: %v", err)
	}
	health, err := client.Health(context.Background())
	if err != nil {
		t.Fatalf("Health: %v", err)
	}
	if !health.HasFeature(localapi.FeatureAttachments) {
		t.Fatalf("features = %v, want attachments", health.Features)
	}
	part, err := client.UploadAttachment(context.Background(), "web:local:test", "shot.png", "image/png", []byte("image"))
	if err != nil {
		t.Fatalf("UploadAttachment: %v", err)
	}
	if part.Ref == "" || part.Type != model.ContentImage || len(runtime.uploads) != 1 ||
		string(runtime.uploads[0].data) != "image" {
		t.Fatalf("upload = %+v / %+v", part, runtime.uploads)
	}
	if _, err := client.SubmitContent(context.Background(), "web:local:test", "look", []model.ContentPart{part}, false); err != nil {
		t.Fatalf("SubmitContent: %v", err)
	}
	if len(runtime.parts) != 1 || len(runtime.parts[0]) != 1 || runtime.parts[0][0].Ref != part.Ref {
		t.Fatalf("submitted parts = %+v", runtime.parts)
	}
}

type stubContractSession struct {
	ref    contract.SessionRef
	stream contract.EventStream
}

func (s stubContractSession) Resolve(context.Context, string) (contract.SessionRef, error) {
	return s.ref, nil
}
func (s stubContractSession) Open(context.Context, string, string) (contract.SessionRef, error) {
	return s.ref, nil
}
func (s stubContractSession) Submit(context.Context, string, contract.SessionInput) (contract.Submission, error) {
	return contract.Submission{Key: s.ref.Key, ID: s.ref.ID}, nil
}
func (s stubContractSession) Subscribe(context.Context, string) (contract.EventStream, error) {
	if s.stream != nil {
		return s.stream, nil
	}
	return nil, fmt.Errorf("unused")
}
func (s stubContractSession) Stop(context.Context, string) (bool, error) { return false, nil }
func (s stubContractSession) Status(context.Context, string) (contract.SessionRef, error) {
	return s.ref, nil
}
func (s stubContractSession) Messages(context.Context, string, int) (contract.Messages, error) {
	return contract.Messages{ID: s.ref.ID}, nil
}
func (s stubContractSession) MessagesForSession(context.Context, string, int) (contract.Messages, error) {
	return contract.Messages{ID: s.ref.ID}, nil
}
func (s stubContractSession) Compact(context.Context, string) (string, error) { return "", nil }
func (s stubContractSession) Resume(context.Context, string, contract.ResumeRequest) (contract.SessionRef, error) {
	return s.ref, nil
}
func (s stubContractSession) Fork(context.Context, string, contract.ForkRequest) (contract.SessionRef, error) {
	return s.ref, nil
}
func (s stubContractSession) Archive(context.Context, string, contract.ArchiveRequest) (contract.SessionRef, error) {
	return s.ref, nil
}
func (s stubContractSession) Unarchive(context.Context, string) (contract.SessionRef, error) {
	return s.ref, nil
}

type stubContractModel struct{}

func (stubContractModel) Catalog(context.Context) (contract.ModelCatalog, error) {
	return contract.ModelCatalog{Default: "contract/model"}, nil
}
func (stubContractModel) State(context.Context, string) (contract.ModelState, error) {
	return contract.ModelState{Model: "contract/state", SessionID: "sess-contract"}, nil
}
func (stubContractModel) Switch(context.Context, string, string) (contract.ModelState, error) {
	return contract.ModelState{Model: "contract/switched", SessionID: "sess-contract"}, nil
}

type stubContractCommand struct{}

func (stubContractCommand) Execute(context.Context, contract.CommandRequest) (contract.CommandResult, error) {
	return contract.CommandResult{Outcome: contract.CommandHandled, ID: "sess-command"}, nil
}

type testContractStream struct {
	events chan contract.Event
	closed chan struct{}
	once   sync.Once
}

func newTestContractStream() *testContractStream {
	return &testContractStream{events: make(chan contract.Event, 4), closed: make(chan struct{})}
}
func (s *testContractStream) Events() <-chan contract.Event { return s.events }
func (s *testContractStream) Close()                        { s.once.Do(func() { close(s.closed); close(s.events) }) }
func (s *testContractStream) Err() error                    { return nil }

func TestEventsUsePerEventStableSessionID(t *testing.T) {
	stream := newTestContractStream()
	server, err := localapitest.NewLegacyServer(localapitest.Options{
		Runtime: newFakeRuntime(),
		ContractSession: stubContractSession{
			ref:    contract.SessionRef{ID: "sess-initial", Key: "cli:local:test"},
			stream: stream,
		},
		ContractModel: stubContractModel{},
	})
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
	reader := bufio.NewReader(response.Body)
	if _, err := reader.ReadString('\n'); err != nil {
		t.Fatalf("read preamble: %v", err)
	}

	stream.events <- contract.Event{Type: contract.EventTurnStarted, ID: "sess-one",
		TurnID: "turn-1", CreatedAt: time.Now().UTC()}
	stream.events <- contract.Event{Type: contract.EventTurnFinished, ID: "sess-two",
		TurnID: "turn-2", CreatedAt: time.Now().UTC()}

	readData := func() map[string]any {
		t.Helper()
		var dataLine string
		for i := 0; i < 4; i++ {
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatalf("read SSE: %v", err)
			}
			if strings.HasPrefix(line, "data:") {
				dataLine = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
				if dataLine != "" {
					break
				}
			}
		}
		var body map[string]any
		if err := json.Unmarshal([]byte(dataLine), &body); err != nil {
			t.Fatalf("decode event %q: %v", dataLine, err)
		}
		return body
	}
	first := readData()
	second := readData()
	if first["session_id"] != "sess-one" || second["session_id"] != "sess-two" {
		t.Fatalf("event ids = %v, %v; want sess-one, sess-two", first["session_id"], second["session_id"])
	}
	for _, body := range []map[string]any{first, second} {
		if _, ok := body["conversation_id"]; ok {
			t.Fatalf("event exposes conversation_id: %+v", body)
		}
	}
	stream.Close()
}

func TestServerUsesContractAdaptersOverRuntimeFallback(t *testing.T) {
	runtime := newFakeRuntime()
	runtime.status.SessionID = "sess-runtime"
	server, err := localapitest.NewLegacyServer(localapitest.Options{
		Runtime: runtime,
		ContractSession: stubContractSession{ref: contract.SessionRef{
			ID: "sess-contract", Key: "cli:local:test", Status: "active",
		}},
		ContractModel:   stubContractModel{},
		ContractCommand: stubContractCommand{},
		Commands:        &fakeCommandRuntime{response: localapi.CommandResponse{Outcome: localapi.CommandOutcomeHandled, Text: "runtime fallback"}},
	})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()

	response, err := http.Get(httpServer.URL + "/local/sessions/cli:local:test")
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	defer response.Body.Close()
	var status localapi.SessionStatus
	if err := json.NewDecoder(response.Body).Decode(&status); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if status.SessionID != "sess-contract" {
		t.Fatalf("status session = %q, want contract adapter value", status.SessionID)
	}

	response, err = http.Get(httpServer.URL + "/local/sessions/cli:local:test/model")
	if err != nil {
		t.Fatalf("model: %v", err)
	}
	defer response.Body.Close()
	var modelState localapi.SessionModelResponse
	if err := json.NewDecoder(response.Body).Decode(&modelState); err != nil {
		t.Fatalf("decode model: %v", err)
	}
	if modelState.Model != "contract/state" || modelState.SessionID != "sess-contract" {
		t.Fatalf("model state = %+v, want contract adapter value", modelState)
	}

	response, err = http.Post(httpServer.URL+"/local/sessions/cli:local:test/commands",
		"application/json", strings.NewReader(`{"text":"/status"}`))
	if err != nil {
		t.Fatalf("command: %v", err)
	}
	defer response.Body.Close()
	var command localapi.CommandResponse
	if err := json.NewDecoder(response.Body).Decode(&command); err != nil {
		t.Fatalf("decode command: %v", err)
	}
	if command.SessionID != "sess-command" {
		t.Fatalf("command session = %q, want contract adapter value", command.SessionID)
	}
}

func TestNewServerRequiresContractAndLegacyConstructorInjectsAdapters(t *testing.T) {
	if _, err := localapi.NewServer(localapi.Options{}); err == nil {
		t.Fatal("NewServer accepted runtime-only options without contract services")
	}
	server, err := localapitest.NewLegacyServer(localapitest.Options{Runtime: newFakeRuntime()})
	if err != nil {
		t.Fatalf("NewLegacyServer: %v", err)
	}
	if server == nil {
		t.Fatal("server is nil")
	}
}
