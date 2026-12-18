package kernel

import "testing"

func TestSessionDepsDefaultsAndSessionState(t *testing.T) {
	var deps SessionRuntimePorts
	if deps.Store != nil || deps.Runner != nil || deps.Events != nil {
		t.Fatal("zero SessionRuntimePorts must be empty")
	}
	state := SessionState{ID: "sess-root", Key: "cli:local:test", Active: true}
	ref := state.ContractRef()
	if ref.ID != "sess-root" || ref.Key != "cli:local:test" || !ref.Active {
		t.Fatalf("contract ref = %+v", ref)
	}
}
