package policy

import (
	"context"
	"testing"
)

type mismatchRecorder struct {
	items [][3]string
}

func (m *mismatchRecorder) ObservePolicyMismatch(tool, primary, baseline string) {
	m.items = append(m.items, [3]string{tool, primary, baseline})
}

func primaryTestEngine(approvalMode string) *Engine {
	return NewEngine(EngineConfig{Evaluators: []RuleEvaluator{
		ShellRiskEvaluator{},
		PathEvaluator{Workspace: "/workspace", ProtectedPaths: []string{"/workspace/secret"}},
		WebPolicyEvaluator{AllowedDomains: []string{"example.com"}},
		MCPPolicyEvaluator{},
		ApprovalPolicyEvaluator{Mode: approvalMode, HeadlessMode: "allow_safe"},
		BuiltinToolEvaluator{},
	}})
}

func legacyTestEngine(approvalMode string) *Engine {
	return NewEngine(EngineConfig{Evaluators: []RuleEvaluator{LegacyBaselineEvaluator{
		Mode: approvalMode, HeadlessMode: "allow_safe",
	}}})
}

func TestRolloutShadowMatchesCoreDecisions(t *testing.T) {
	recorder := &mismatchRecorder{}
	rollout := NewRolloutAuthorizer(primaryTestEngine("manual"), legacyTestEngine("manual"), RolloutShadow, recorder, nil)
	cases := []struct {
		name    string
		request PolicyRequest
		want    DecisionKind
	}{
		{"safe shell", commandRequest("ls -la", "/workspace"), DecisionAllow},
		{"dangerous shell without frontend fails closed", commandRequest("rm -rf ./build", "/workspace"), DecisionDeny},
		{"hard block", commandRequest("rm -rf /", "/workspace"), DecisionBlocked},
		{"ssh fails closed without frontend", func() PolicyRequest {
			req := commandRequest("rm -rf ./build", "/workspace")
			req.Backend = SSHBackend()
			return req
		}(), DecisionDeny},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			decision, err := rollout.Authorize(context.Background(), test.request)
			if err != nil {
				t.Fatalf("Authorize: %v", err)
			}
			if decision.Kind != test.want {
				t.Fatalf("decision = %+v, want %s", decision, test.want)
			}
		})
	}
	if len(recorder.items) != 0 {
		t.Fatalf("unexpected mismatches: %+v", recorder.items)
	}
}

func TestRolloutContainerIsolationMatchesLegacy(t *testing.T) {
	recorder := &mismatchRecorder{}
	rollout := NewRolloutAuthorizer(primaryTestEngine("manual"), legacyTestEngine("manual"), RolloutShadow, recorder, nil)
	request := commandRequest("rm -rf ./build", "/workspace")
	request.Backend = ContainerBackend()
	decision, err := rollout.Authorize(context.Background(), request)
	if err != nil || decision.Kind != DecisionAllow || decision.Code != "ISOLATION_WAIVED" {
		t.Fatalf("container decision = %+v err=%v", decision, err)
	}
	if len(recorder.items) != 0 {
		t.Fatalf("container isolation mismatch: %+v", recorder.items)
	}
}

func TestRolloutModeOffAndHeadlessMatchLegacy(t *testing.T) {
	recorder := &mismatchRecorder{}
	off := NewRolloutAuthorizer(primaryTestEngine("off"), legacyTestEngine("off"), RolloutShadow, recorder, nil)
	decision, _ := off.Authorize(context.Background(), commandRequest("rm -rf ./build", "/workspace"))
	if decision.Kind != DecisionAllow {
		t.Fatalf("mode off decision = %+v", decision)
	}
	headless := NewRolloutAuthorizer(primaryTestEngine("manual"), legacyTestEngine("manual"), RolloutShadow, recorder, nil)
	request := commandRequest("rm -rf ./build", "/workspace")
	request.Scope.Headless = true
	decision, _ = headless.Authorize(context.Background(), request)
	if decision.Kind != DecisionDeny {
		t.Fatalf("headless decision = %+v", decision)
	}
	if len(recorder.items) != 0 {
		t.Fatalf("unexpected mismatches: %+v", recorder.items)
	}
}

func TestRolloutShadowRecordsHardeningMismatches(t *testing.T) {
	recorder := &mismatchRecorder{}
	rollout := NewRolloutAuthorizer(primaryTestEngine("manual"), legacyTestEngine("manual"), RolloutShadow, recorder, nil)

	pathDecision, _ := rollout.Authorize(context.Background(), pathRequest("../escape", "write"))
	if pathDecision.Kind != DecisionBlocked {
		t.Fatalf("path shadow result = %+v, want primary blocked", pathDecision)
	}

	webDecision, _ := rollout.Authorize(context.Background(), urlRequest("http://127.0.0.1/admin"))
	if webDecision.Kind != DecisionBlocked {
		t.Fatalf("web shadow result = %+v, want primary blocked", webDecision)
	}

	mcpReq := mcpRequest(true)
	mcpReq.Scope.Headless = true
	mcpDecision, _ := rollout.Authorize(context.Background(), mcpReq)
	if mcpDecision.Kind != DecisionDeny {
		t.Fatalf("MCP headless shadow result = %+v, want primary deny", mcpDecision)
	}
	if len(recorder.items) != 3 {
		t.Fatalf("mismatches = %+v, want 3", recorder.items)
	}
	for _, item := range recorder.items {
		if item[1] != string(DecisionBlocked) && item[1] != string(DecisionDeny) {
			t.Fatalf("mismatch primary = %+v", item)
		}
		if item[2] != string(DecisionAllow) {
			t.Fatalf("mismatch legacy = %+v", item)
		}
	}
}

func TestRolloutLegacyModeIsRollbackOnly(t *testing.T) {
	rollout := NewRolloutAuthorizer(primaryTestEngine("manual"), legacyTestEngine("manual"), RolloutLegacy, nil, nil)
	decision, err := rollout.Authorize(context.Background(), pathRequest("../escape", "write"))
	if err != nil || decision.Kind != DecisionAllow {
		t.Fatalf("legacy rollback decision = %+v err=%v, want legacy allow", decision, err)
	}
}
