package policy

import "testing"

func TestAggregateConstraintsMonotonic(t *testing.T) {
	decision := AggregateConstraints([]Constraint{
		{Kind: ConstraintAllow, RuleID: "allow-rule"},
		{Kind: ConstraintBlocked, RuleID: "hard-block", Risk: RiskBlocked, Code: "COMMAND_BLOCKED"},
		{Kind: ConstraintDeny, RuleID: "deny-rule"},
	})
	if decision.Kind != DecisionBlocked || decision.RuleID != "hard-block" {
		t.Fatalf("decision = %+v, want blocked hard-block", decision)
	}
}

func TestIsolationWaivesOnlyWaivableApproval(t *testing.T) {
	approval := Decision{Kind: DecisionRequireApproval, Risk: RiskDangerous, RuleID: "host-approval"}
	if got := WaiveHostApproval(approval, ContainerBackend(), true); got.Kind != DecisionAllow {
		t.Fatalf("waivable container = %+v, want allow", got)
	}
	if got := WaiveHostApproval(approval, SSHBackend(), true); got.Kind != DecisionRequireApproval {
		t.Fatalf("ssh = %+v, want require approval", got)
	}
	blocked := Decision{Kind: DecisionBlocked, Risk: RiskBlocked}
	if got := WaiveHostApproval(blocked, ContainerBackend(), true); got.Kind != DecisionBlocked {
		t.Fatalf("blocked waived = %+v, want blocked", got)
	}
}

func TestAggregateConstraintsExplicitAllowCannotClearBlockOrDeny(t *testing.T) {
	allowed := Constraint{Kind: ConstraintAllow, RuleID: "mode-off", WaiveApproval: true}
	require := Constraint{Kind: ConstraintRequireApproval, RuleID: "shell.risk", Risk: RiskDangerous}
	if got := AggregateConstraints([]Constraint{require, allowed}); got.Kind != DecisionAllow || got.RuleID != "mode-off" {
		t.Fatalf("waived approval = %+v, want allow mode-off", got)
	}
	deny := Constraint{Kind: ConstraintDeny, RuleID: "explicit-deny", Risk: RiskDangerous}
	if got := AggregateConstraints([]Constraint{deny, allowed}); got.Kind != DecisionDeny || got.RuleID != "explicit-deny" {
		t.Fatalf("allow overrode deny: %+v", got)
	}
	blocked := Constraint{Kind: ConstraintBlocked, RuleID: "hard-block", Risk: RiskBlocked}
	if got := AggregateConstraints([]Constraint{require, blocked, allowed}); got.Kind != DecisionBlocked {
		t.Fatalf("allow overrode hard block: %+v", got)
	}
}
