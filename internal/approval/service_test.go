package approval_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"shelton/internal/approval"
	"shelton/internal/model"
	"shelton/internal/policy"
)

func testLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func newService(t *testing.T, options approval.Options) *approval.Service {
	t.Helper()
	if options.Logger == nil {
		options.Logger = testLogger()
	}
	service, err := approval.New(options)
	if err != nil {
		t.Fatalf("approval.New: %v", err)
	}
	return service
}

func shellTicket(command, cwd, session string) policy.ApprovalTicket {
	return policy.ApprovalTicket{
		Scope:    policy.ExecutionScope{SessionID: session, TurnID: "turn-1"},
		ToolName: "terminal", ToolCallID: "call-1", Command: command, Cwd: cwd,
		Risk: policy.RiskDangerous, IsShell: true, Summary: "recursive file deletion",
		RequestHash: "ph_test",
	}
}

func toolTicket(toolName, session string) policy.ApprovalTicket {
	return policy.ApprovalTicket{
		Scope:    policy.ExecutionScope{SessionID: session, TurnID: "turn-1"},
		ToolName: toolName, ToolCallID: "call-tool", Risk: policy.RiskDangerous,
		Summary: "external tool requires approval", RequestHash: "ph_tool",
	}
}

type decisionResult struct {
	outcome policy.ApprovalOutcome
	err     error
}

func startDecision(service *approval.Service, ctx context.Context, ticket policy.ApprovalTicket) <-chan decisionResult {
	result := make(chan decisionResult, 1)
	go func() {
		outcome, err := service.Decide(ctx, ticket)
		result <- decisionResult{outcome: outcome, err: err}
	}()
	return result
}

func waitPending(t *testing.T, service *approval.Service) approval.Request {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		pending := service.Pending()
		if len(pending) == 1 {
			return pending[0]
		}
		if len(pending) > 1 {
			t.Fatalf("unexpected multiple pending approvals: %v", pending)
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("approval was not requested")
	return approval.Request{}
}

func waitResult(t *testing.T, ch <-chan decisionResult) decisionResult {
	t.Helper()
	select {
	case result := <-ch:
		return result
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for approval outcome")
		return decisionResult{}
	}
}

func TestServiceDecidePromptsAndResolves(t *testing.T) {
	for _, decision := range []approval.Decision{approval.DecisionOnce, approval.DecisionDeny} {
		t.Run(string(decision), func(t *testing.T) {
			service := newService(t, approval.Options{Timeout: 2 * time.Second})
			results := startDecision(service, context.Background(), shellTicket("rm -rf build", "/workspace", "sess-1"))
			pending := waitPending(t, service)
			if pending.ToolName != "terminal" || pending.Command != "rm -rf build" || pending.Risk != approval.RiskDangerous {
				t.Fatalf("pending = %+v", pending)
			}
			if err := service.Resolve(pending.ID, decision); err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			result := waitResult(t, results)
			if result.err != nil {
				t.Fatalf("Decide: %v", result.err)
			}
			if decision == approval.DecisionOnce {
				if !result.outcome.Allowed || result.outcome.ApprovalID != pending.ID {
					t.Fatalf("outcome = %+v", result.outcome)
				}
			} else if result.outcome.Allowed || result.outcome.Decision != string(approval.DecisionDeny) {
				t.Fatalf("denied outcome = %+v", result.outcome)
			}
			if len(service.Pending()) != 0 {
				t.Fatalf("pending after resolve = %v", service.Pending())
			}
		})
	}
}

func TestServiceSessionGrantScopedToSessionAndOperation(t *testing.T) {
	grants := &memorySessionGrants{}
	service := newService(t, approval.Options{Timeout: 2 * time.Second, SessionGrantStore: grants})
	results := startDecision(service, context.Background(), shellTicket("chmod 777 file", "/workspace", "sess-a"))
	pending := waitPending(t, service)
	if err := service.Resolve(pending.ID, approval.DecisionSession); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if result := waitResult(t, results); result.err != nil || !result.outcome.Allowed {
		t.Fatalf("first decision = %+v", result)
	}
	// Same session reuses the grant immediately.
	second, err := service.Decide(context.Background(), shellTicket("chmod 777 file", "/workspace", "sess-a"))
	if err != nil || !second.Allowed || second.Decision != "session_allow" {
		t.Fatalf("second decision = %+v err=%v", second, err)
	}
	if len(service.Pending()) != 0 {
		t.Fatalf("grant prompted again: %v", service.Pending())
	}
	// Another session must prompt.
	other := startDecision(service, context.Background(), shellTicket("chmod 777 file", "/workspace", "sess-b"))
	_ = waitPending(t, service)
	if err := service.Resolve(service.Pending()[0].ID, approval.DecisionDeny); err != nil {
		t.Fatalf("Resolve other: %v", err)
	}
	if result := waitResult(t, other); result.err != nil || result.outcome.Allowed {
		t.Fatalf("other session = %+v", result)
	}
	// Grants persist only hashes, never raw commands.
	if len(grants.added) != 1 || grants.added[0].SessionID != "sess-a" {
		t.Fatalf("persisted grants = %+v", grants.added)
	}
	if strings.Contains(grants.added[0].GrantHash, "chmod") {
		t.Fatalf("raw command persisted in grant hash: %q", grants.added[0].GrantHash)
	}
}

func TestServiceAlwaysRequiresConfirmationAndPersistsHash(t *testing.T) {
	always := &memoryAlwaysGrants{}
	service := newService(t, approval.Options{Timeout: 2 * time.Second, AlwaysGrantStore: always})
	results := startDecision(service, context.Background(), shellTicket("deploy prod", "/workspace", "sess-a"))
	pending := waitPending(t, service)
	if err := service.Resolve(pending.ID, approval.DecisionAlways); err == nil || !strings.Contains(err.Error(), "ConfirmAlways") {
		t.Fatalf("Resolve(always) = %v, want confirmation required", err)
	}
	if err := service.ConfirmAlways(context.Background(), pending.ID); err != nil {
		t.Fatalf("ConfirmAlways: %v", err)
	}
	if result := waitResult(t, results); result.err != nil || !result.outcome.Allowed {
		t.Fatalf("always outcome = %+v", result)
	}
	if len(always.added) != 1 || strings.Contains(always.added[0].Hash, "deploy") {
		t.Fatalf("persisted always grants = %+v", always.added)
	}
	again, err := service.Decide(context.Background(), shellTicket("deploy prod", "/workspace", "sess-b"))
	if err != nil || !again.Allowed || again.Decision != "always_grant" {
		t.Fatalf("always reuse = %+v err=%v", again, err)
	}
}

func TestServiceToolGrantIsProcessScoped(t *testing.T) {
	service := newService(t, approval.Options{Timeout: 2 * time.Second})
	results := startDecision(service, context.Background(), toolTicket("mcp__demo__write", "sess-a"))
	pending := waitPending(t, service)
	if err := service.Resolve(pending.ID, approval.DecisionAlways); err == nil {
		t.Fatal("Resolve(always) succeeded without confirmation")
	}
	if err := service.ConfirmAlways(context.Background(), pending.ID); err != nil {
		t.Fatalf("ConfirmAlways: %v", err)
	}
	if result := waitResult(t, results); result.err != nil || !result.outcome.Allowed {
		t.Fatalf("tool always = %+v", result)
	}
	again, err := service.Decide(context.Background(), toolTicket("mcp__demo__write", "sess-b"))
	if err != nil || !again.Allowed {
		t.Fatalf("tool process grant = %+v err=%v", again, err)
	}
}

func TestServiceTimeoutAndCancellationFailClosed(t *testing.T) {
	timeout := newService(t, approval.Options{Timeout: 20 * time.Millisecond})
	result := waitResult(t, startDecision(timeout, context.Background(), shellTicket("rm -rf build", "/workspace", "sess-a")))
	if result.err != nil || result.outcome.Allowed || !result.outcome.Timeout || result.outcome.Decision != "timeout" {
		t.Fatalf("timeout outcome = %+v err=%v", result, result.err)
	}

	cancelService := newService(t, approval.Options{Timeout: 2 * time.Second})
	ctx, cancel := context.WithCancel(context.Background())
	results := startDecision(cancelService, ctx, shellTicket("rm -rf build", "/workspace", "sess-a"))
	_ = waitPending(t, cancelService)
	cancel()
	result = waitResult(t, results)
	if result.err == nil || result.outcome.Allowed {
		t.Fatalf("canceled result = %+v", result)
	}
}

func TestServiceEmitsEventsAndAuditRecords(t *testing.T) {
	events := &captureEvents{ch: make(chan model.Event, 8)}
	audit := &captureAudit{}
	service := newService(t, approval.Options{Timeout: 2 * time.Second, EventSink: events, Audit: audit})
	results := startDecision(service, context.Background(), shellTicket("rm -rf build", "/workspace", "sess-a"))
	pending := waitPending(t, service)
	if err := service.Resolve(pending.ID, approval.DecisionOnce); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	_ = waitResult(t, results)
	var requested, resolved bool
	for len(events.ch) > 0 {
		event := <-events.ch
		switch event.Type {
		case model.EventApprovalRequested:
			requested = true
			var payload struct {
				ApprovalID string `json:"approval_id"`
				Command    string `json:"command"`
			}
			if err := json.Unmarshal(event.Data, &payload); err != nil || payload.ApprovalID != pending.ID {
				t.Fatalf("requested payload = %s err=%v", event.Data, err)
			}
		case model.EventApprovalResolved:
			resolved = true
		}
	}
	if !requested || !resolved {
		t.Fatalf("events requested=%v resolved=%v", requested, resolved)
	}
	if len(audit.records) != 1 {
		t.Fatalf("audit records = %+v", audit.records)
	}
	record := audit.records[0]
	if record.ID != pending.ID || record.Decision != "once" || record.Risk != approval.RiskDangerous ||
		len(record.Reasons) != 1 {
		t.Fatalf("audit record = %+v", record)
	}
}

func TestServiceValidationAndPendingSorting(t *testing.T) {
	service := newService(t, approval.Options{Timeout: 20 * time.Millisecond})
	if _, err := service.Decide(context.Background(), policy.ApprovalTicket{}); err == nil {
		t.Fatal("empty ticket accepted")
	}
	if _, err := service.Decide(context.Background(), policy.ApprovalTicket{
		ToolName: "terminal", IsShell: true, Command: "", Risk: policy.RiskDangerous,
	}); err == nil {
		t.Fatal("empty shell command accepted")
	}
	if err := service.Resolve("missing", approval.DecisionOnce); err == nil {
		t.Fatal("unknown approval resolved")
	}
	first := startDecision(service, context.Background(), shellTicket("echo a", "/workspace", "sess-a"))
	_ = waitPending(t, service)
	second := startDecision(service, context.Background(), shellTicket("echo b", "/workspace", "sess-a"))
	deadline := time.Now().Add(time.Second)
	for len(service.Pending()) < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	pending := service.Pending()
	if len(pending) != 2 || pending[0].ID >= pending[1].ID {
		t.Fatalf("pending not sorted: %+v", pending)
	}
	service.ClearSession("sess-a")
	_ = waitResult(t, first)
	_ = waitResult(t, second)
}

type memorySessionGrants struct {
	mu    sync.Mutex
	added []approval.SessionGrant
}

func (m *memorySessionGrants) Load(context.Context) ([]approval.SessionGrant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]approval.SessionGrant(nil), m.added...), nil
}
func (m *memorySessionGrants) Add(_ context.Context, grant approval.SessionGrant) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.added = append(m.added, grant)
	return nil
}

type memoryAlwaysGrants struct {
	mu    sync.Mutex
	added []approval.AlwaysGrant
}

func (m *memoryAlwaysGrants) Load(context.Context) ([]approval.AlwaysGrant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]approval.AlwaysGrant(nil), m.added...), nil
}
func (m *memoryAlwaysGrants) Add(_ context.Context, grant approval.AlwaysGrant) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.added = append(m.added, grant)
	return nil
}
func (m *memoryAlwaysGrants) Revoke(context.Context, string) error { return nil }

type captureEvents struct{ ch chan model.Event }

func (s *captureEvents) Emit(_ context.Context, event model.Event) { s.ch <- event }

type captureAudit struct{ records []approval.Record }

func (s *captureAudit) Record(_ context.Context, record approval.Record) {
	s.records = append(s.records, record)
}
