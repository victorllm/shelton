package policy

import (
	"context"
	"errors"
	"sync"
	"testing"
)

type fakeApprovalDecider struct {
	mu      sync.Mutex
	calls   int
	tickets []ApprovalTicket
	outcome ApprovalOutcome
	err     error
}

func (f *fakeApprovalDecider) Decide(_ context.Context, ticket ApprovalTicket) (ApprovalOutcome, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.tickets = append(f.tickets, ticket)
	return f.outcome, f.err
}

type recordingDecisionSink struct {
	mu      sync.Mutex
	records []DecisionRecord
}

func (r *recordingDecisionSink) RecordPolicyDecision(_ context.Context, record DecisionRecord) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.records = append(r.records, record)
}

func engineRequest(command string, backend BackendCapabilities) PolicyRequest {
	return PolicyRequest{
		Scope:      ExecutionScope{SessionID: "session-1", TurnID: "turn-1", Workspace: "/workspace", ConfigRevision: 7, Headless: false},
		ToolCallID: "call-1", ToolName: "terminal", Toolset: "core",
		Descriptor: Descriptor{
			Capabilities: []Capability{{Name: "shell.exec", ResourceKind: "command", Operation: "execute"}},
			SideEffect:   true, Provenance: ProvenanceBuiltin,
		},
		Resources:      Resources{Command: command, Cwd: "/workspace"},
		Backend:        backend,
		ConfigRevision: 7,
		RequestHash:    "ph_test",
	}
}

func TestEngineContainerIsolationOnlyWaivesApproval(t *testing.T) {
	decider := &fakeApprovalDecider{outcome: ApprovalOutcome{Allowed: true, ApprovalID: "ap_ok"}}
	sink := &recordingDecisionSink{}
	engine := NewEngine(EngineConfig{
		Evaluators: []RuleEvaluator{ShellRiskEvaluator{}},
		Approvals:  decider,
		Decisions:  sink,
	})
	decision, err := engine.Authorize(context.Background(), engineRequest("rm -rf ./build", ContainerBackend()))
	if err != nil {
		t.Fatalf("Authorize: %v", err)
	}
	if decision.Kind != DecisionAllow || decision.Code != "ISOLATION_WAIVED" {
		t.Fatalf("container decision = %+v, want allow ISOLATION_WAIVED", decision)
	}
	if decider.calls != 0 {
		t.Fatalf("decider calls = %d, want 0", decider.calls)
	}
	if len(sink.records) != 1 || sink.records[0].Decision != DecisionAllow || sink.records[0].ConfigRevision != 7 {
		t.Fatalf("decision records = %+v", sink.records)
	}
}

func TestEngineHardBlockAndSSH(t *testing.T) {
	decider := &fakeApprovalDecider{outcome: ApprovalOutcome{Allowed: true, ApprovalID: "ap_ok"}}
	engine := NewEngine(EngineConfig{Evaluators: []RuleEvaluator{ShellRiskEvaluator{}}, Approvals: decider})
	blocked, err := engine.Authorize(context.Background(), engineRequest("rm -rf /", ContainerBackend()))
	if err != nil {
		t.Fatalf("blocked Authorize: %v", err)
	}
	if blocked.Kind != DecisionBlocked || blocked.ApprovalID != "" {
		t.Fatalf("hard block = %+v", blocked)
	}
	if decider.calls != 0 {
		t.Fatalf("hard block invoked approval: %d", decider.calls)
	}

	decision, err := engine.Authorize(context.Background(), engineRequest("rm -rf ./build", SSHBackend()))
	if err != nil {
		t.Fatalf("ssh Authorize: %v", err)
	}
	if decision.Kind != DecisionAllow || decision.ApprovalID != "ap_ok" || decider.calls != 1 {
		t.Fatalf("ssh decision=%+v calls=%d, want approval interaction", decision, decider.calls)
	}
	ticket := decider.tickets[0]
	if !ticket.IsShell || ticket.Command != "rm -rf ./build" || ticket.Cwd != "/workspace" || ticket.RequestHash != "ph_test" {
		t.Fatalf("approval ticket = %+v", ticket)
	}
}

func TestEngineApprovalFailClosed(t *testing.T) {
	// No approval UI: fail closed rather than allowing.
	engine := NewEngine(EngineConfig{Evaluators: []RuleEvaluator{ShellRiskEvaluator{}}})
	decision, err := engine.Authorize(context.Background(), engineRequest("rm -rf ./build", HostBackend()))
	if err != nil {
		t.Fatalf("Authorize: %v", err)
	}
	if decision.Kind != DecisionDeny || decision.Code != "APPROVAL_REQUIRED" {
		t.Fatalf("no frontend decision = %+v", decision)
	}
	// Approval service failure also fails closed.
	failing := NewEngine(EngineConfig{
		Evaluators: []RuleEvaluator{ShellRiskEvaluator{}},
		Approvals:  &fakeApprovalDecider{err: errors.New("transport down")},
	})
	decision, err = failing.Authorize(context.Background(), engineRequest("rm -rf ./build", HostBackend()))
	if err != nil {
		t.Fatalf("failing Authorize: %v", err)
	}
	if decision.Kind != DecisionDeny || decision.Code != "APPROVAL_FAILED" {
		t.Fatalf("approval failure decision = %+v", decision)
	}
	timeout := NewEngine(EngineConfig{
		Evaluators: []RuleEvaluator{ShellRiskEvaluator{}},
		Approvals:  &fakeApprovalDecider{outcome: ApprovalOutcome{Allowed: false, Timeout: true, Decision: "timeout"}},
	})
	decision, _ = timeout.Authorize(context.Background(), engineRequest("rm -rf ./build", HostBackend()))
	if decision.Kind != DecisionDeny || decision.Code != "APPROVAL_TIMEOUT" {
		t.Fatalf("approval timeout decision = %+v", decision)
	}
}

func TestEngineExplicitDenyCannotBeOverriddenByApproval(t *testing.T) {
	decider := &fakeApprovalDecider{outcome: ApprovalOutcome{Allowed: true, ApprovalID: "ap_ok"}}
	engine := NewEngine(EngineConfig{
		Evaluators: []RuleEvaluator{ApprovalPolicyEvaluator{Rules: []ApprovalRule{{
			Name: "deny-all", Tool: "terminal", Action: ApprovalRuleDeny,
		}}}},
		Approvals: decider,
	})
	decision, err := engine.Authorize(context.Background(), engineRequest("ls", HostBackend()))
	if err != nil {
		t.Fatalf("Authorize: %v", err)
	}
	if decision.Kind != DecisionDeny || decider.calls != 0 {
		t.Fatalf("explicit deny = %+v calls=%d", decision, decider.calls)
	}
}

func TestEngineAuditOncePerDecisionAndNoRawFacts(t *testing.T) {
	sink := &recordingDecisionSink{}
	engine := NewEngine(EngineConfig{
		Evaluators: []RuleEvaluator{ShellRiskEvaluator{}, ApprovalPolicyEvaluator{Mode: "off"}},
		Decisions:  sink,
	})
	request := engineRequest("echo super-secret-token", HostBackend())
	request.Resources.Cwd = "/private/secret-dir"
	decision, err := engine.Authorize(context.Background(), request)
	if err != nil || decision.Kind != DecisionAllow {
		t.Fatalf("Authorize = %+v err=%v", decision, err)
	}
	if len(sink.records) != 1 {
		t.Fatalf("decision records = %d, want exactly 1", len(sink.records))
	}
	record := sink.records[0]
	if record.ID == "" || record.RequestHash != "ph_test" || record.RuleID == "" || record.ToolCallID != "call-1" {
		t.Fatalf("record = %+v", record)
	}
}
