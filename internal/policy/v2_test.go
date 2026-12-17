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
