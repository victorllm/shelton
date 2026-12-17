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

func TestSessionStateContractRefFlags(t *testing.T) {
	state := SessionState{ID: "s", Archived: true, QueueMode: true, Queued: 2}
	ref := state.ContractRef()
	if !ref.Archived || !ref.QueueMode || ref.Queued != 2 {
		t.Fatalf("ref = %+v", ref)
	}
}
