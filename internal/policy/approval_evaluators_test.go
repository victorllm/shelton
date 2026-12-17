package policy

import (
	"context"
	"testing"
)

func approvalRequest(command string, headless bool) PolicyRequest {
	req := commandRequest(command, "/workspace")
	req.Scope.Headless = headless
	return req
}

func mcpRequest(headless bool) PolicyRequest {
	return PolicyRequest{
		Scope:      ExecutionScope{SessionID: "s1", Headless: headless},
		ToolCallID: "call-mcp", ToolName: "mcp__demo__write", Toolset: "mcp:demo",
		Descriptor: Descriptor{
			Capabilities: []Capability{{Name: "mcp.call", ResourceKind: "mcp_tool", Operation: "call"}},
			SideEffect:   true, Destructive: true, Provenance: ProvenanceUntrustedMCP,
		},
		Resources: Resources{MCP: &MCPRef{
			Server: "demo", Tool: "write", ReadOnly: true, Untrusted: true,
		}},
		Backend: HostBackend(), RequestHash: "test",
	}
}

func TestApprovalPolicyEvaluatorRules(t *testing.T) {
	evaluator := ApprovalPolicyEvaluator{Rules: []ApprovalRule{
		{Name: "allow-build", Tool: "terminal", CommandPrefix: "make ", Action: ApprovalRuleAllow},
		{Name: "deny-secret", Tool: "terminal", CommandGlob: "cat /etc/*", Action: ApprovalRuleDeny},
		{Name: "require-deploy", Tool: "terminal", CommandPrefix: "deploy ", Action: ApprovalRuleRequire},
	}}
	tests := []struct {
		command string
		kind    ConstraintKind
		ruleID  string
	}{
		{"make test", ConstraintAllow, "approval.rule:allow-build"},
		{"cat /etc/shadow", ConstraintDeny, "approval.rule:deny-secret"},
		{"deploy prod", ConstraintRequireApproval, "approval.rule:require-deploy"},
	}
	for _, test := range tests {
		constraints, err := evaluator.Evaluate(context.Background(), approvalRequest(test.command, false))
		if err != nil {
			t.Fatalf("Evaluate(%q): %v", test.command, err)
		}
		if len(constraints) != 1 || constraints[0].Kind != test.kind || constraints[0].RuleID != test.ruleID {
			t.Fatalf("Evaluate(%q) = %+v, want %s %s", test.command, constraints, test.kind, test.ruleID)
		}
	}
}

func TestApprovalPolicyEvaluatorAllowlistAndModeOff(t *testing.T) {
	allowlist := ApprovalPolicyEvaluator{CommandAllowlist: []string{"rm -rf ./build"}}
	constraints, err := allowlist.Evaluate(context.Background(), approvalRequest("rm -rf ./build", false))
	if err != nil || len(constraints) != 1 || constraints[0].Kind != ConstraintAllow || !constraints[0].WaiveApproval {
		t.Fatalf("allowlist constraints=%+v err=%v", constraints, err)
	}
	off := ApprovalPolicyEvaluator{Mode: "off"}
	constraints, err = off.Evaluate(context.Background(), approvalRequest("sudo reboot", false))
	if err != nil || len(constraints) != 1 || constraints[0].Kind != ConstraintAllow || !constraints[0].WaiveApproval {
		t.Fatalf("mode off constraints=%+v err=%v", constraints, err)
	}
}

func TestApprovalPolicyEvaluatorHeadless(t *testing.T) {
	deny := ApprovalPolicyEvaluator{HeadlessMode: "deny"}
	constraints, err := deny.Evaluate(context.Background(), approvalRequest("rm -rf ./build", true))
	if err != nil || len(constraints) != 1 || constraints[0].Kind != ConstraintDeny || constraints[0].RuleID != "approval.headless_deny" {
		t.Fatalf("headless deny constraints=%+v err=%v", constraints, err)
	}
	// Safe shell commands remain allowed in headless deny mode.
	constraints, err = deny.Evaluate(context.Background(), approvalRequest("ls -la", true))
	if err != nil || len(constraints) != 0 {
		t.Fatalf("headless safe constraints=%+v err=%v", constraints, err)
	}
	allowSafe := ApprovalPolicyEvaluator{HeadlessMode: "allow_safe", CommandAllowlist: []string{"rm -rf ./build"}}
	constraints, err = allowSafe.Evaluate(context.Background(), approvalRequest("rm -rf ./build", true))
	if err != nil || len(constraints) != 1 || constraints[0].Kind != ConstraintAllow || !constraints[0].WaiveApproval {
		t.Fatalf("headless allowlist constraints=%+v err=%v", constraints, err)
	}
}

func TestMCPPolicyEvaluatorUntrustedAndHeadless(t *testing.T) {
	evaluator := MCPPolicyEvaluator{}
	req := mcpRequest(false)
	constraints, err := evaluator.Evaluate(context.Background(), req)
	if err != nil || len(constraints) != 1 || constraints[0].Kind != ConstraintRequireApproval {
		t.Fatalf("interactive MCP constraints=%+v err=%v", constraints, err)
	}
	// readOnlyHint is untrusted and cannot auto-allow.
	req.Scope.Headless = true
	constraints, err = evaluator.Evaluate(context.Background(), req)
	if err != nil || len(constraints) != 1 || constraints[0].Kind != ConstraintDeny {
		t.Fatalf("headless MCP constraints=%+v err=%v", constraints, err)
	}
	// A policy allow rule can waive the MCP approval requirement because the
	// MCP evaluator did not emit a deny constraint in interactive mode.
	req.Scope.Headless = false
	constraints, err = evaluator.Evaluate(context.Background(), req)
	if err != nil {
		t.Fatalf("interactive MCP: %v", err)
	}
	allow := ApprovalPolicyEvaluator{Rules: []ApprovalRule{{Name: "allow-mcp", Tool: "mcp__demo__*", Action: ApprovalRuleAllow}}}
	approvalConstraints, _ := allow.Evaluate(context.Background(), req)
	combined := AggregateConstraints(append(constraints, approvalConstraints...))
	if combined.Kind != DecisionAllow {
		t.Fatalf("combined = %+v, want allow via explicit policy rule", combined)
	}
}

func TestMCPPolicyEvaluatorDeniedServer(t *testing.T) {
	evaluator := MCPPolicyEvaluator{DeniedServers: []string{"demo"}}
	constraints, err := evaluator.Evaluate(context.Background(), mcpRequest(false))
	if err != nil || len(constraints) != 1 || constraints[0].Kind != ConstraintDeny {
		t.Fatalf("denied server constraints=%+v err=%v", constraints, err)
	}
}
