package agentops

import (
	"context"
	"testing"

	"shelton/internal/config"
	"shelton/internal/policy"
)

type testMismatchObserver struct{ count int }

func (o *testMismatchObserver) ObservePolicyMismatch(string, string, string) { o.count++ }

func pathEscapePolicyRequest() policy.PolicyRequest {
	return policy.PolicyRequest{
		Scope:      policy.ExecutionScope{SessionID: "s1", Workspace: "/workspace"},
		ToolCallID: "call-1", ToolName: "write_file", Toolset: "core",
		Descriptor: policy.Descriptor{
			Capabilities: []policy.Capability{{Name: "file.write", ResourceKind: "path", Operation: "write"}},
			SideEffect:   true, Provenance: policy.ProvenanceBuiltin,
		},
		Resources: policy.Resources{Paths: []policy.PathRef{{Path: "../escape.txt", Operation: "write"}}},
		Backend:   policy.HostBackend(), RequestHash: "ph_test",
	}
}

func TestNewPolicyAuthorizerRolloutModes(t *testing.T) {
	observer := &testMismatchObserver{}
	cfg := &config.Config{Approvals: config.ApprovalsConfig{PolicyRollout: "shadow"}}
	authorizer := NewPolicyAuthorizer(cfg, config.Paths{}, "/workspace", policy.HostBackend(),
		nil, nil, nil, observer, nil)
	decision, err := authorizer.Authorize(context.Background(), pathEscapePolicyRequest())
	if err != nil || decision.Kind != policy.DecisionBlocked {
		t.Fatalf("shadow decision = %+v err=%v", decision, err)
	}
	if observer.count != 1 {
		t.Fatalf("shadow mismatches = %d, want 1", observer.count)
	}

	enforceCfg := &config.Config{Approvals: config.ApprovalsConfig{PolicyRollout: "enforce"}}
	enforce := NewPolicyAuthorizer(enforceCfg, config.Paths{}, "/workspace", policy.HostBackend(),
		nil, nil, nil, observer, nil)
	decision, err = enforce.Authorize(context.Background(), pathEscapePolicyRequest())
	if err != nil || decision.Kind != policy.DecisionBlocked || observer.count != 1 {
		t.Fatalf("enforce decision = %+v err=%v mismatches=%d", decision, err, observer.count)
	}
}
