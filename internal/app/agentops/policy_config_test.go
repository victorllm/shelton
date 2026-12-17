package agentops

import (
	"context"
	"testing"

	"shelton/internal/config"
	"shelton/internal/policy"
)

type testDecisionSink struct{ count int }

func (s *testDecisionSink) RecordPolicyDecision(context.Context, policy.DecisionRecord) {
	s.count++
}

func TestPolicyAuthorizerWiresDecisionSink(t *testing.T) {
	sink := &testDecisionSink{}
	authorizer := NewPolicyEngine(&config.Config{}, config.Paths{}, "/workspace",
		policy.HostBackend(), nil, nil, sink, nil)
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
