package kernel

import "testing"

func TestActiveSessionStateProjection(t *testing.T) {
	state := NewActiveSessionState(ActiveSessionInput{
		StableID: "sess-root", Key: "cli:local:test", ActiveSegmentID: "sess-1",
		ConversationID: "conv-1", Model: "m", Status: "active", Source: "cli", State: "idle",
	})
	ref := state.ContractRef()
	if ref.ID != "sess-root" || ref.Key != "cli:local:test" || !ref.Active {
		t.Fatalf("ref = %+v", ref)
	}
}
