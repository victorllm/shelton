package approval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"shelton/internal/model"
)

type recordingAudit struct {
	mu      sync.Mutex
	records []Record
}

func (r *recordingAudit) Record(_ context.Context, record Record) {
	r.mu.Lock()
	defer r.mu.Unlock()
	record.Reasons = append([]Reason(nil), record.Reasons...)
	r.records = append(r.records, record)
}

func (r *recordingAudit) snapshot() []Record {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Record(nil), r.records...)
}

type recordingEvents struct {
	mu     sync.Mutex
	events []model.Event
}

func (r *recordingEvents) Emit(_ context.Context, event model.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	event.Data = append([]byte(nil), event.Data...)
	r.events = append(r.events, event)
}

func (r *recordingEvents) snapshot() []model.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]model.Event(nil), r.events...)
}

type recordingAllowlist struct {
	mu       sync.Mutex
	commands []string
	err      error
}

func (r *recordingAllowlist) Add(_ context.Context, command string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return r.err
	}
	r.commands = append(r.commands, command)
	return nil
}

func (r *recordingAllowlist) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.commands...)
}

type requestResult struct {
	outcome Outcome
	err     error
}

func testBroker(t *testing.T, options Options) *Broker {
	t.Helper()
	if options.Mode == "" {
		options.Mode = ModeManual
	}
	if options.Timeout == 0 {
		options.Timeout = 2 * time.Second
	}
	if options.Logger == nil {
		options.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	broker, err := New(options)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return broker
}

func startRequest(broker *Broker, ctx context.Context, request Request) <-chan requestResult {
	results := make(chan requestResult, 1)
	go func() {
		outcome, err := broker.Request(ctx, request)
		results <- requestResult{outcome: outcome, err: err}
	}()
	return results
}

func waitPending(t *testing.T, broker *Broker, id string) Request {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		for _, request := range broker.Pending() {
			if request.ID == id {
				return request
			}
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("approval %q did not become pending; pending=%v", id, broker.Pending())
	return Request{}
}

func waitResult(t *testing.T, results <-chan requestResult) requestResult {
	t.Helper()
	select {
	case result := <-results:
		return result
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for approval request result")
		return requestResult{}
	}
}

func requireOutcome(t *testing.T, result requestResult, allowed bool, decision Decision) {
	t.Helper()
	if result.err != nil {
		t.Fatalf("Request returned error: %v", result.err)
	}
	if result.outcome.Allowed != allowed {
		t.Fatalf("outcome allowed = %v, want %v (outcome: %+v)", result.outcome.Allowed, allowed, result.outcome)
	}
	if result.outcome.Decision != decision {
		t.Fatalf("outcome decision = %q, want %q", result.outcome.Decision, decision)
	}
}

func TestBrokerHardBlacklistIgnoresOffMode(t *testing.T) {
	t.Parallel()

	audit := &recordingAudit{}
	events := &recordingEvents{}
	broker := testBroker(t, Options{
		Mode:      ModeOff,
		Audit:     audit,
		EventSink: events,
	})

	_, err := broker.Request(context.Background(), Request{
		ID:       "ap-blocked",
		ToolName: "terminal",
		Command:  "rm -rf /",
	})
	if !errors.Is(err, ErrBlocked) {
		t.Fatalf("Request error = %v, want ErrBlocked", err)
	}
	var blocked *BlockedError
	if !errors.As(err, &blocked) {
		t.Fatalf("error type = %T, want *BlockedError", err)
	}
	if !blocked.Assessment.Blocked() {
		t.Fatalf("blocked assessment = %+v", blocked.Assessment)
	}
	if len(broker.Pending()) != 0 {
		t.Fatalf("blocked request is pending: %v", broker.Pending())
	}
	if events := events.snapshot(); len(events) != 0 {
		t.Fatalf("blocked request emitted events: %v", events)
	}
	records := audit.snapshot()
	if len(records) != 1 {
		t.Fatalf("audit records = %d, want 1", len(records))
	}
	if records[0].Decision != decisionBlocked || records[0].Risk != RiskBlocked {
		t.Fatalf("blocked audit record = %+v", records[0])
	}
}

func TestBrokerHardBlacklistIgnoresAllowlist(t *testing.T) {
	t.Parallel()

	broker := testBroker(t, Options{
		Mode:      ModeManual,
		Allowlist: []string{"rm -rf /"},
	})
	if _, err := broker.Request(context.Background(), Request{Command: "rm -rf /"}); !errors.Is(err, ErrBlocked) {
		t.Fatalf("Request error = %v, want ErrBlocked", err)
	}
}

func TestBrokerSafeAndAutomaticModes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		options  Options
		command  string
		decision string
	}{
		{name: "safe", options: Options{Mode: ModeManual}, command: "echo hello"},
		{name: "off", options: Options{Mode: ModeOff}, command: "chmod 777 file", decision: decisionOff},
		{name: "allowlist", options: Options{Mode: ModeManual, Allowlist: []string{"chmod 777 file"}}, command: "chmod 777 file", decision: decisionAllowlist},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			audit := &recordingAudit{}
			events := &recordingEvents{}
			test.options.Audit = audit
			test.options.EventSink = events
			broker := testBroker(t, test.options)
			result, err := broker.Request(context.Background(), Request{Command: test.command})
			if err != nil {
				t.Fatalf("Request: %v", err)
			}
			if !result.Allowed {
				t.Fatalf("outcome = %+v, want allowed", result)
			}
			records := audit.snapshot()
			if test.decision == "" {
				if len(records) != 0 {
					t.Fatalf("safe command audit records = %v", records)
				}
				return
			}
			if len(records) != 1 || records[0].Decision != test.decision {
				t.Fatalf("audit records = %+v, want decision %q", records, test.decision)
			}
			if len(events.snapshot()) != 0 {
				t.Fatalf("automatic approval emitted events: %v", events.snapshot())
			}
		})
	}
}

func TestBrokerTimeoutDenies(t *testing.T) {
	t.Parallel()

	audit := &recordingAudit{}
	events := &recordingEvents{}
	broker := testBroker(t, Options{
		Mode:      ModeManual,
		Timeout:   20 * time.Millisecond,
		Audit:     audit,
		EventSink: events,
	})
	results := startRequest(broker, context.Background(), Request{
		ID:        "ap-timeout",
		SessionID: "session-1",
		ToolName:  "terminal",
		Command:   "chmod 777 file",
	})
	waitPending(t, broker, "ap-timeout")
	result := waitResult(t, results)
	requireOutcome(t, result, false, DecisionTimeout)
	if len(broker.Pending()) != 0 {
		t.Fatalf("timed-out request still pending: %v", broker.Pending())
	}
	records := audit.snapshot()
	if len(records) != 1 || records[0].Decision != string(DecisionTimeout) {
		t.Fatalf("audit records = %+v", records)
	}
	emitted := events.snapshot()
	if len(emitted) != 2 {
		t.Fatalf("events = %v, want requested and resolved", eventTypes(emitted))
	}
	if emitted[0].Type != model.EventApprovalRequested || emitted[1].Type != model.EventApprovalResolved {
		t.Fatalf("event types = %v", eventTypes(emitted))
	}
	var resolved approvalResolvedPayload
	if err := json.Unmarshal(emitted[1].Data, &resolved); err != nil {
		t.Fatalf("decode resolved event: %v", err)
	}
	if resolved.ApprovalID != "ap-timeout" || resolved.Decision != DecisionTimeout {
		t.Fatalf("resolved payload = %+v", resolved)
	}
}

func TestBrokerOnceAndDeny(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		decision Decision
		allowed  bool
	}{
		{name: "once", decision: DecisionOnce, allowed: true},
		{name: "deny", decision: DecisionDeny, allowed: false},
	}
	for _, test := range tests {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			audit := &recordingAudit{}
			events := &recordingEvents{}
			broker := testBroker(t, Options{Audit: audit, EventSink: events})
			results := startRequest(broker, context.Background(), Request{
				ID:         "ap-" + string(test.decision),
				SessionID:  "session-1",
				TurnID:     "turn-1",
				ToolCallID: "call-1",
				ToolName:   "terminal",
				Command:    "chmod 777 file",
			})
			pending := waitPending(t, broker, "ap-"+string(test.decision))
			if pending.Command != "chmod 777 file" || pending.ToolName != "terminal" {
				t.Fatalf("pending request = %+v", pending)
			}
			if err := broker.Resolve(pending.ID, test.decision); err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			result := waitResult(t, results)
			requireOutcome(t, result, test.allowed, test.decision)
			if len(broker.Pending()) != 0 {
				t.Fatalf("resolved request still pending: %v", broker.Pending())
			}
			records := audit.snapshot()
			if len(records) != 1 || records[0].Decision != string(test.decision) {
				t.Fatalf("audit records = %+v", records)
			}
			emitted := events.snapshot()
			if len(emitted) != 2 {
				t.Fatalf("events = %v", eventTypes(emitted))
			}
			var requested approvalRequestedPayload
			if err := json.Unmarshal(emitted[0].Data, &requested); err != nil {
				t.Fatalf("decode requested event: %v", err)
			}
			if requested.ApprovalID != pending.ID || requested.Command != "chmod 777 file" {
				t.Fatalf("requested payload = %+v", requested)
			}
			if requested.Risk != RiskDangerous || !containsReasonCode(requested.Reasons, ReasonPermissionChange) {
				t.Fatalf("requested payload risk/reasons = %+v", requested)
			}
			if emitted[0].SessionID != "session-1" || emitted[0].TurnID != "turn-1" ||
				emitted[0].ToolCallID != "call-1" || emitted[0].ToolName != "terminal" {
				t.Fatalf("requested event metadata = %+v", emitted[0])
			}
		})
	}
}

func TestBrokerSessionGrantScope(t *testing.T) {
	t.Parallel()

	audit := &recordingAudit{}
	broker := testBroker(t, Options{Audit: audit})
	request := Request{SessionID: "session-a", Command: "chmod 777 file", Cwd: "/workspace"}

	results := startRequest(broker, context.Background(), Request{
		ID: "ap-session-a", SessionID: request.SessionID, Command: request.Command, Cwd: request.Cwd,
	})
	waitPending(t, broker, "ap-session-a")
	if err := broker.Resolve("ap-session-a", DecisionSession); err != nil {
		t.Fatalf("Resolve session: %v", err)
	}
	requireOutcome(t, waitResult(t, results), true, DecisionSession)

	// The same command in the same session is approved without a prompt.
	outcome, err := broker.Request(WithSession(context.Background(), "session-a"), request)
	if err != nil {
		t.Fatalf("session grant Request: %v", err)
	}
	if !outcome.Allowed {
		t.Fatalf("session grant outcome = %+v", outcome)
	}

	// A different session must still prompt.
	other := request
	other.SessionID = "session-b"
	otherResults := startRequest(broker, context.Background(), Request{
		ID: "ap-session-b", SessionID: other.SessionID, Command: other.Command, Cwd: other.Cwd,
	})
	waitPending(t, broker, "ap-session-b")
	if err := broker.Resolve("ap-session-b", DecisionDeny); err != nil {
		t.Fatalf("Resolve other session: %v", err)
	}
	requireOutcome(t, waitResult(t, otherResults), false, DecisionDeny)

	// Clearing the session removes its grant.
	broker.ClearSession("session-a")
	clearedResults := startRequest(broker, context.Background(), Request{
		ID: "ap-session-a-cleared", SessionID: request.SessionID, Command: request.Command, Cwd: request.Cwd,
	})
	waitPending(t, broker, "ap-session-a-cleared")
	if err := broker.Resolve("ap-session-a-cleared", DecisionDeny); err != nil {
		t.Fatalf("Resolve cleared session: %v", err)
	}
	requireOutcome(t, waitResult(t, clearedResults), false, DecisionDeny)

	decisions := make([]string, 0, len(audit.snapshot()))
	for _, record := range audit.snapshot() {
		decisions = append(decisions, record.Decision)
	}
	if !containsString(decisions, decisionSessionGrant) {
		t.Fatalf("audit decisions = %v, want %q", decisions, decisionSessionGrant)
	}
}

func TestBrokerSessionDecisionRequiresSession(t *testing.T) {
	t.Parallel()

	broker := testBroker(t, Options{})
	results := startRequest(broker, context.Background(), Request{
		ID:      "ap-no-session",
		Command: "chmod 777 file",
	})
	waitPending(t, broker, "ap-no-session")
	if err := broker.Resolve("ap-no-session", DecisionSession); !errors.Is(err, ErrSessionRequired) {
		t.Fatalf("Resolve(session) error = %v, want ErrSessionRequired", err)
	}
	if err := broker.Resolve("ap-no-session", DecisionDeny); err != nil {
		t.Fatalf("Resolve(deny): %v", err)
	}
	requireOutcome(t, waitResult(t, results), false, DecisionDeny)
}

func TestBrokerAlwaysRequiresConfirmation(t *testing.T) {
	t.Parallel()

	store := &recordingAllowlist{}
	broker := testBroker(t, Options{AllowlistStore: store})
	const command = "chmod 777 file"
	results := startRequest(broker, context.Background(), Request{
		ID: "ap-always", SessionID: "session-1", Command: command,
	})
	waitPending(t, broker, "ap-always")

	if err := broker.ConfirmAlways(context.Background(), "ap-always"); !errors.Is(err, ErrConfirmationRequired) {
		t.Fatalf("ConfirmAlways before always error = %v, want ErrConfirmationRequired", err)
	}
	if err := broker.Resolve("ap-always", DecisionAlways); !errors.Is(err, ErrConfirmationRequired) {
		t.Fatalf("Resolve(always) error = %v, want ErrConfirmationRequired", err)
	}
	if len(broker.Pending()) != 1 {
		t.Fatalf("request resolved before explicit confirmation: %v", broker.Pending())
	}
	if err := broker.ConfirmAlways(context.Background(), "ap-always"); err != nil {
		t.Fatalf("ConfirmAlways: %v", err)
	}
	requireOutcome(t, waitResult(t, results), true, DecisionAlways)
	if got := store.snapshot(); len(got) != 1 || got[0] != command {
		t.Fatalf("persisted allowlist = %v, want [%q]", got, command)
	}

	// The confirmed command is auto-approved for later requests.
	outcome, err := broker.Request(context.Background(), Request{Command: command})
	if err != nil {
		t.Fatalf("allowlisted Request: %v", err)
	}
	if !outcome.Allowed {
		t.Fatalf("allowlisted outcome = %+v", outcome)
	}
}

func TestBrokerAlwaysStoreFailureKeepsRequestPending(t *testing.T) {
	t.Parallel()

	store := &recordingAllowlist{err: errors.New("disk full")}
	broker := testBroker(t, Options{AllowlistStore: store})
	results := startRequest(broker, context.Background(), Request{
		ID: "ap-store-fail", Command: "chmod 777 file",
	})
	waitPending(t, broker, "ap-store-fail")
	if err := broker.Resolve("ap-store-fail", DecisionAlways); !errors.Is(err, ErrConfirmationRequired) {
		t.Fatalf("Resolve(always) error = %v", err)
	}
	if err := broker.ConfirmAlways(context.Background(), "ap-store-fail"); err == nil {
		t.Fatal("ConfirmAlways succeeded with a failing store")
	}
	if len(broker.Pending()) != 1 {
		t.Fatalf("pending after store failure = %v", broker.Pending())
	}
	if err := broker.Resolve("ap-store-fail", DecisionDeny); err != nil {
		t.Fatalf("Resolve(deny) after store failure: %v", err)
	}
	requireOutcome(t, waitResult(t, results), false, DecisionDeny)
}

func TestBrokerInvalidAndDuplicateRequests(t *testing.T) {
	t.Parallel()

	broker := testBroker(t, Options{})
	results := startRequest(broker, context.Background(), Request{
		ID: "ap-duplicate", Command: "chmod 777 file",
	})
	waitPending(t, broker, "ap-duplicate")

	if _, err := broker.Request(context.Background(), Request{
		ID: "ap-duplicate", Command: "chmod 777 other",
	}); !errors.Is(err, ErrDuplicateRequest) {
		t.Fatalf("duplicate Request error = %v, want ErrDuplicateRequest", err)
	}
	if err := broker.Resolve("", DecisionOnce); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("empty Resolve error = %v, want ErrInvalidRequest", err)
	}
	if err := broker.Resolve("ap-duplicate", Decision("maybe")); !errors.Is(err, ErrInvalidDecision) {
		t.Fatalf("invalid decision error = %v, want ErrInvalidDecision", err)
	}
	if err := broker.Resolve("missing", DecisionOnce); !errors.Is(err, ErrUnknownRequest) {
		t.Fatalf("unknown request error = %v, want ErrUnknownRequest", err)
	}
	if _, err := broker.Request(context.Background(), Request{Command: ""}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("empty command error = %v, want ErrInvalidRequest", err)
	}
	if err := broker.Resolve("ap-duplicate", DecisionDeny); err != nil {
		t.Fatalf("Resolve(deny): %v", err)
	}
	requireOutcome(t, waitResult(t, results), false, DecisionDeny)
	if err := broker.Resolve("ap-duplicate", DecisionDeny); !errors.Is(err, ErrUnknownRequest) {
		t.Fatalf("resolved Resolve error = %v, want ErrUnknownRequest", err)
	}
}

func TestBrokerContextCancellation(t *testing.T) {
	t.Parallel()

	audit := &recordingAudit{}
	events := &recordingEvents{}
	broker := testBroker(t, Options{Audit: audit, EventSink: events})
	ctx, cancel := context.WithCancel(context.Background())
	results := startRequest(broker, ctx, Request{
		ID: "ap-cancel", SessionID: "session-1", Command: "chmod 777 file",
	})
	waitPending(t, broker, "ap-cancel")
	cancel()
	result := waitResult(t, results)
	if !errors.Is(result.err, context.Canceled) {
		t.Fatalf("Request error = %v, want context.Canceled", result.err)
	}
	if len(broker.Pending()) != 0 {
		t.Fatalf("canceled request still pending: %v", broker.Pending())
	}
	records := audit.snapshot()
	if len(records) != 1 || records[0].Decision != decisionCanceled {
		t.Fatalf("audit records = %+v", records)
	}
	emitted := events.snapshot()
	if len(emitted) != 1 || emitted[0].Type != model.EventApprovalRequested {
		t.Fatalf("events = %v, want only approval.requested", eventTypes(emitted))
	}
}

func TestBrokerPendingSorted(t *testing.T) {
	t.Parallel()

	broker := testBroker(t, Options{})
	resultsB := startRequest(broker, context.Background(), Request{ID: "ap-b", Command: "chmod 777 b"})
	resultsA := startRequest(broker, context.Background(), Request{ID: "ap-a", Command: "chmod 777 a"})
	waitPending(t, broker, "ap-a")
	waitPending(t, broker, "ap-b")
	pending := broker.Pending()
	if len(pending) != 2 || pending[0].ID != "ap-a" || pending[1].ID != "ap-b" {
		t.Fatalf("Pending() = %+v, want ap-a then ap-b", pending)
	}
	if err := broker.Resolve("ap-a", DecisionDeny); err != nil {
		t.Fatal(err)
	}
	if err := broker.Resolve("ap-b", DecisionDeny); err != nil {
		t.Fatal(err)
	}
	requireOutcome(t, waitResult(t, resultsA), false, DecisionDeny)
	requireOutcome(t, waitResult(t, resultsB), false, DecisionDeny)
}

func TestBrokerAuditRedactsCommand(t *testing.T) {
	t.Parallel()

	var logs bytes.Buffer
	audit := &recordingAudit{}
	broker := testBroker(t, Options{
		Audit:  audit,
		Logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	results := startRequest(broker, context.Background(), Request{
		ID: "ap-secret", Command: "chmod 777 file password=supersecret",
	})
	waitPending(t, broker, "ap-secret")
	if err := broker.Resolve("ap-secret", DecisionDeny); err != nil {
		t.Fatal(err)
	}
	requireOutcome(t, waitResult(t, results), false, DecisionDeny)

	records := audit.snapshot()
	if len(records) != 1 {
		t.Fatalf("audit records = %d", len(records))
	}
	if strings.Contains(records[0].CommandSummary, "supersecret") {
		t.Fatalf("audit summary leaks secret: %q", records[0].CommandSummary)
	}
	if !strings.Contains(records[0].CommandSummary, "[REDACTED]") {
		t.Fatalf("audit summary was not redacted: %q", records[0].CommandSummary)
	}
	if strings.Contains(logs.String(), "supersecret") {
		t.Fatalf("logs leak secret: %s", logs.String())
	}
	if !strings.Contains(logs.String(), "[REDACTED]") {
		t.Fatalf("logs were not redacted: %s", logs.String())
	}
}

func TestNewBrokerValidation(t *testing.T) {
	t.Parallel()

	if _, err := New(Options{Mode: Mode("yolo")}); err == nil {
		t.Fatal("New accepted an invalid mode")
	}
	broker, err := New(Options{})
	if err != nil {
		t.Fatalf("New default: %v", err)
	}
	if broker.mode != ModeManual || broker.timeout != DefaultTimeout {
		t.Fatalf("default broker = mode %q timeout %v", broker.mode, broker.timeout)
	}
}

func eventTypes(events []model.Event) []string {
	types := make([]string, 0, len(events))
	for _, event := range events {
		types = append(types, string(event.Type))
	}
	return types
}

func containsReasonCode(reasons []ReasonCode, want ReasonCode) bool {
	for _, reason := range reasons {
		if reason == want {
			return true
		}
	}
	return false
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func TestBrokerHeadlessDeny(t *testing.T) {
	t.Parallel()

	audit := &recordingAudit{}
	events := &recordingEvents{}
	broker := testBroker(t, Options{
		Mode:      ModeOff,
		Allowlist: []string{"chmod 777 file"},
		Headless:  HeadlessDeny,
		Audit:     audit,
		EventSink: events,
	})

	outcome, err := broker.Request(context.Background(), Request{Command: "chmod 777 file"})
	if err != nil {
		t.Fatalf("Request: %v", err)
	}
	if outcome.Allowed || outcome.Decision != DecisionDeny {
		t.Fatalf("outcome = %+v, want denied", outcome)
	}
	if len(broker.Pending()) != 0 {
		t.Fatalf("headless request is pending: %v", broker.Pending())
	}
	if len(events.snapshot()) != 0 {
		t.Fatalf("headless denial emitted events: %v", events.snapshot())
	}
	records := audit.snapshot()
	if len(records) != 1 || records[0].Decision != decisionHeadlessDeny {
		t.Fatalf("audit records = %+v, want %q", records, decisionHeadlessDeny)
	}

	// Safe commands never need approval, even in headless deny mode.
	safe, err := broker.Request(context.Background(), Request{Command: "echo hello"})
	if err != nil || !safe.Allowed {
		t.Fatalf("safe request = %+v, %v", safe, err)
	}

	// The hard blacklist is checked before the headless policy and cannot be
	// allowlisted.
	if _, err := broker.Request(context.Background(), Request{Command: "rm -rf /"}); !errors.Is(err, ErrBlocked) {
		t.Fatalf("hard blacklist error = %v, want ErrBlocked", err)
	}
}

func TestBrokerHeadlessAllowSafe(t *testing.T) {
	t.Parallel()

	audit := &recordingAudit{}
	broker := testBroker(t, Options{
		Mode:      ModeManual,
		Allowlist: []string{"chmod 777 file"},
		Headless:  HeadlessAllowSafe,
		Audit:     audit,
	})
	outcome, err := broker.Request(context.Background(), Request{Command: "chmod 777 file"})
	if err != nil {
		t.Fatalf("allowlisted Request: %v", err)
	}
	if !outcome.Allowed {
		t.Fatalf("allowlisted outcome = %+v, want allowed", outcome)
	}
	records := audit.snapshot()
	if len(records) != 1 || records[0].Decision != decisionAllowlist {
		t.Fatalf("audit records = %+v, want %q", records, decisionAllowlist)
	}

	// Commands that need approval but are not allowlisted still fail closed.
	denied, err := broker.Request(context.Background(), Request{Command: "chmod 700 file"})
	if err != nil {
		t.Fatalf("denied Request: %v", err)
	}
	if denied.Allowed || denied.Decision != DecisionDeny {
		t.Fatalf("denied outcome = %+v", denied)
	}

	if _, err := broker.Request(context.Background(), Request{Command: "rm -rf /"}); !errors.Is(err, ErrBlocked) {
		t.Fatalf("blacklisted allow_safe error = %v, want ErrBlocked", err)
	}
}

func TestNewBrokerRejectsInvalidHeadlessMode(t *testing.T) {
	t.Parallel()

	if _, err := New(Options{Headless: HeadlessMode("yolo")}); err == nil {
		t.Fatal("New accepted an invalid headless mode")
	}
}

func startToolRequest(broker *Broker, ctx context.Context, request ToolRequest) <-chan requestResult {
	results := make(chan requestResult, 1)
	go func() {
		outcome, err := broker.RequestTool(ctx, request)
		results <- requestResult{outcome: outcome, err: err}
	}()
	return results
}

func TestRequestToolManualDecisions(t *testing.T) {
	t.Parallel()

	events := &recordingEvents{}
	broker := testBroker(t, Options{Mode: ModeManual, EventSink: events})
	ctx := context.Background()

	results := startToolRequest(broker, ctx, ToolRequest{ID: "tool-1", SessionID: "sess-1", ToolName: "mcp__demo__echo"})
	pending := waitPending(t, broker, "tool-1")
	if pending.ToolName != "mcp__demo__echo" || pending.Command != "mcp__demo__echo" {
		t.Fatalf("pending request = %+v", pending)
	}
	if err := broker.Resolve("tool-1", DecisionOnce); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	requireOutcome(t, waitResult(t, results), true, DecisionOnce)

	// A once decision is not a session grant: the next call prompts again.
	results = startToolRequest(broker, ctx, ToolRequest{ID: "tool-2", SessionID: "sess-1", ToolName: "mcp__demo__echo"})
	waitPending(t, broker, "tool-2")
	if err := broker.Resolve("tool-2", DecisionDeny); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	denied := waitResult(t, results)
	requireOutcome(t, denied, false, DecisionDeny)
	if denied.outcome.Reason == "" {
		t.Fatal("denied outcome has no reason")
	}
}

func TestRequestToolSessionGrant(t *testing.T) {
	t.Parallel()

	broker := testBroker(t, Options{Mode: ModeManual})
	ctx := context.Background()
	results := startToolRequest(broker, ctx, ToolRequest{ID: "tool-1", SessionID: "sess-1", ToolName: "mcp__demo__echo"})
	waitPending(t, broker, "tool-1")
	if err := broker.Resolve("tool-1", DecisionSession); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	requireOutcome(t, waitResult(t, results), true, DecisionSession)

	// The grant is scoped to this session.
	auto := waitResult(t, startToolRequest(broker, ctx, ToolRequest{SessionID: "sess-1", ToolName: "mcp__demo__echo"}))
	requireOutcome(t, auto, true, decisionSessionGrant)

	other := startToolRequest(broker, ctx, ToolRequest{ID: "tool-other", SessionID: "sess-2", ToolName: "mcp__demo__echo"})
	pending := waitPending(t, broker, "tool-other")
	if pending.ID != "tool-other" {
		t.Fatalf("other session request = %+v", pending)
	}
	if err := broker.Resolve("tool-other", DecisionDeny); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	requireOutcome(t, waitResult(t, other), false, DecisionDeny)
}

func TestRequestToolAlwaysDoesNotPersistCommandAllowlist(t *testing.T) {
	t.Parallel()

	store := &recordingAllowlist{}
	broker := testBroker(t, Options{Mode: ModeManual, AllowlistStore: store})
	ctx := context.Background()
	results := startToolRequest(broker, ctx, ToolRequest{ID: "tool-1", ToolName: "mcp__demo__echo"})
	waitPending(t, broker, "tool-1")
	if err := broker.Resolve("tool-1", DecisionAlways); !errors.Is(err, ErrConfirmationRequired) {
		t.Fatalf("Resolve(always) error = %v, want ErrConfirmationRequired", err)
	}
	if err := broker.ConfirmAlways(ctx, "tool-1"); err != nil {
		t.Fatalf("ConfirmAlways: %v", err)
	}
	requireOutcome(t, waitResult(t, results), true, DecisionAlways)
	if commands := store.snapshot(); len(commands) != 0 {
		t.Fatalf("tool grant was persisted as shell commands: %v", commands)
	}
	auto := waitResult(t, startToolRequest(broker, ctx, ToolRequest{ToolName: "mcp__demo__echo"}))
	requireOutcome(t, auto, true, decisionAllowlist)
}

func TestRequestToolHeadlessModes(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	deny := testBroker(t, Options{Mode: ModeManual, Headless: HeadlessDeny})
	requireOutcome(t, waitResult(t, startToolRequest(deny, ctx, ToolRequest{ToolName: "mcp__demo__echo", ReadOnly: true})),
		false, DecisionDeny)

	allowSafe := testBroker(t, Options{Mode: ModeManual, Headless: HeadlessAllowSafe})
	requireOutcome(t, waitResult(t, startToolRequest(allowSafe, ctx, ToolRequest{ToolName: "mcp__demo__echo", ReadOnly: true})),
		true, "")
	requireOutcome(t, waitResult(t, startToolRequest(allowSafe, ctx, ToolRequest{ToolName: "mcp__demo__write"})),
		false, DecisionDeny)
}

func TestRequestToolOffModeAllows(t *testing.T) {
	t.Parallel()

	broker := testBroker(t, Options{Mode: ModeOff})
	outcome, err := broker.RequestTool(context.Background(), ToolRequest{ToolName: "mcp__demo__write"})
	if err != nil {
		t.Fatalf("RequestTool: %v", err)
	}
	if !outcome.Allowed || outcome.Decision != "" {
		t.Fatalf("outcome = %+v, want allowed without a decision", outcome)
	}
}

func TestRequestToolValidatesName(t *testing.T) {
	t.Parallel()

	broker := testBroker(t, Options{Mode: ModeOff})
	if _, err := broker.RequestTool(context.Background(), ToolRequest{}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("empty name error = %v, want ErrInvalidRequest", err)
	}
	if _, err := broker.RequestTool(context.Background(), ToolRequest{ToolName: strings.Repeat("x", 129)}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("long name error = %v, want ErrInvalidRequest", err)
	}
}

type memoryGrantStore struct {
	mu     sync.Mutex
	grants []SessionGrant
}

func (s *memoryGrantStore) Load(context.Context) ([]SessionGrant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]SessionGrant(nil), s.grants...), nil
}

func (s *memoryGrantStore) Add(_ context.Context, grant SessionGrant) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.grants = append(s.grants, grant)
	return nil
}

func TestSessionGrantPersistsAcrossBrokers(t *testing.T) {
	store := &memoryGrantStore{}
	first := testBroker(t, Options{SessionGrantStore: store})
	results := startRequest(first, context.Background(), Request{
		ID: "persist-1", SessionID: "sess-persist", ToolName: "terminal", Command: "rm -rf build",
	})
	waitPending(t, first, "persist-1")
	if err := first.Resolve("persist-1", DecisionSession); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if result := <-results; result.err != nil || !result.outcome.Allowed {
		t.Fatalf("first outcome = %+v err=%v", result.outcome, result.err)
	}
	second := testBroker(t, Options{SessionGrantStore: store})
	results = startRequest(second, context.Background(), Request{
		SessionID: "sess-persist", ToolName: "terminal", Command: "rm -rf build",
	})
	select {
	case result := <-results:
		if result.err != nil || !result.outcome.Allowed {
			t.Fatalf("second outcome = %+v err=%v", result.outcome, result.err)
		}
	case <-time.After(time.Second):
		t.Fatal("persisted session grant did not auto-allow")
	}
}

type memoryAlwaysStore struct {
	mu     sync.Mutex
	grants []AlwaysGrant
}

func (s *memoryAlwaysStore) Load(context.Context) ([]AlwaysGrant, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]AlwaysGrant(nil), s.grants...), nil
}

func (s *memoryAlwaysStore) Add(_ context.Context, grant AlwaysGrant) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.grants = append(s.grants, grant)
	return nil
}

func (s *memoryAlwaysStore) Revoke(_ context.Context, hash string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := s.grants[:0]
	for _, grant := range s.grants {
		if grant.Hash != hash {
			kept = append(kept, grant)
		}
	}
	s.grants = kept
	return nil
}

func TestAlwaysGrantPersistsAcrossBrokers(t *testing.T) {
	store := &memoryAlwaysStore{}
	first := testBroker(t, Options{AlwaysGrantStore: store, AlwaysGrantTTL: time.Hour})
	results := startRequest(first, context.Background(), Request{
		ID: "ap-always-persist", Command: "chmod 777 file",
	})
	waitPending(t, first, "ap-always-persist")
	if err := first.Resolve("ap-always-persist", DecisionAlways); !errors.Is(err, ErrConfirmationRequired) {
		t.Fatalf("Resolve(always) error = %v", err)
	}
	if err := first.ConfirmAlways(context.Background(), "ap-always-persist"); err != nil {
		t.Fatalf("ConfirmAlways: %v", err)
	}
	requireOutcome(t, waitResult(t, results), true, DecisionAlways)

	second := testBroker(t, Options{AlwaysGrantStore: store, AlwaysGrantTTL: time.Hour})
	outcome, err := second.Request(context.Background(), Request{Command: "chmod 777 file"})
	if err != nil || !outcome.Allowed {
		t.Fatalf("persisted always grant = %+v err=%v", outcome, err)
	}
	if len(store.grants) != 1 || store.grants[0].Hash == "" {
		t.Fatalf("grant store = %+v", store.grants)
	}
}
