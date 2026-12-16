package policy_test

import (
	"context"
	"testing"

	"shelton/internal/policy"
)

func TestDefaultEvaluatorCapabilities(t *testing.T) {
	ctx := context.Background()
	evaluator := policy.DefaultEvaluator{}
	cases := []struct {
		name    string
		request policy.Request
		want    policy.DecisionKind
	}{
		{
			name: "safe host shell is allowed",
			request: policy.Request{
				ToolName: "terminal", IsShell: true, Command: "ls",
				AssessmentRisk: policy.RiskSafe, Backend: policy.HostBackend(),
			},
			want: policy.DecisionAllow,
		},
		{
			name: "dangerous host shell requires approval",
			request: policy.Request{
				ToolName: "terminal", IsShell: true, Command: "rm -rf ./x",
				AssessmentRisk: policy.RiskDangerous, Backend: policy.HostBackend(),
			},
			want: policy.DecisionRequireApproval,
		},
		{
			name: "container isolation substitutes approval after blacklist",
			request: policy.Request{
				ToolName: "terminal", IsShell: true, Command: "rm -rf ./x",
				AssessmentRisk: policy.RiskDangerous, Backend: policy.ContainerBackend(),
			},
			want: policy.DecisionAllow,
		},
		{
			name: "hard blacklist always blocks even in container",
			request: policy.Request{
				ToolName: "terminal", IsShell: true, Command: "rm -rf /",
				AssessmentRisk: policy.RiskBlocked, Backend: policy.ContainerBackend(),
			},
			want: policy.DecisionBlocked,
		},
		{
			name: "read-only MCP still requires approval unless flagged safe",
			request: policy.Request{
				ToolName: "mcp__s__read", ReadOnly: true, RequiresApproval: true,
				AssessmentRisk: policy.RiskDangerous, Backend: policy.HostBackend(),
			},
			want: policy.DecisionRequireApproval,
		},
		{
			name: "ssh backend keeps host approval",
			request: policy.Request{
				ToolName: "terminal", IsShell: true, Command: "rm -rf ./x",
				AssessmentRisk: policy.RiskDangerous, Backend: policy.SSHBackend(),
			},
			want: policy.DecisionRequireApproval,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := evaluator.Evaluate(ctx, tc.request)
			if err != nil {
				t.Fatalf("Evaluate: %v", err)
			}
			if got.Kind != tc.want {
				t.Fatalf("decision = %q, want %q", got.Kind, tc.want)
			}
		})
	}
}

func TestBackendCapabilitiesRejectUnsafeSuppression(t *testing.T) {
	if err := (policy.BackendCapabilities{
		Kind: policy.BackendContainer, Isolated: false, SuppressesHostApproval: true,
	}).Validate(); err == nil {
		t.Fatal("Validate accepted approval suppression without isolation")
	}
}
