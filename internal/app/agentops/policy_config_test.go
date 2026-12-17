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
		nil, nil, nil, nil, observer, nil)
	decision, err := authorizer.Authorize(context.Background(), pathEscapePolicyRequest())
	if err != nil || decision.Kind != policy.DecisionBlocked {
		t.Fatalf("shadow decision = %+v err=%v", decision, err)
	}
	if observer.count != 1 {
		t.Fatalf("shadow mismatches = %d, want 1", observer.count)
	}

	enforceCfg := &config.Config{Approvals: config.ApprovalsConfig{PolicyRollout: "enforce"}}
	enforce := NewPolicyAuthorizer(enforceCfg, config.Paths{}, "/workspace", policy.HostBackend(),
		nil, nil, nil, nil, observer, nil)
	decision, err = enforce.Authorize(context.Background(), pathEscapePolicyRequest())
	if err != nil || decision.Kind != policy.DecisionBlocked || observer.count != 1 {
		t.Fatalf("enforce decision = %+v err=%v mismatches=%d", decision, err, observer.count)
	}
}

type testDecisionSink struct{ count int }

func (s *testDecisionSink) RecordPolicyDecision(context.Context, policy.DecisionRecord) {
	s.count++
}

func TestPolicyAuthorizerWiresDecisionSink(t *testing.T) {
	sink := &testDecisionSink{}
	authorizer := NewPolicyAuthorizer(&config.Config{}, config.Paths{}, "/workspace",
		policy.HostBackend(), nil, nil, sink, nil, nil, nil)
	request := policy.PolicyRequest{
		Scope:      policy.ExecutionScope{SessionID: "s1", Workspace: "/workspace"},
		ToolCallID: "call-1", ToolName: "echo", Toolset: "agent",
		Descriptor: policy.Descriptor{
			Capabilities: []policy.Capability{{Name: "echo.call", ResourceKind: "tool", Operation: "call"}},
			ReadOnly:     true, Provenance: policy.ProvenanceBuiltin,
		},
		Backend: policy.HostBackend(), RequestHash: "ph_test",
	}
	if _, err := authorizer.Authorize(context.Background(), request); err != nil {
		t.Fatalf("Authorize: %v", err)
	}
	if sink.count != 1 {
		t.Fatalf("decision sink count = %d, want 1", sink.count)
	}
}
