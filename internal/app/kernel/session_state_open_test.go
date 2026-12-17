package kernel

import "testing"

func TestSessionRuntimeStateOpenDefaults(t *testing.T) {
	state := NewSessionRuntimeState("sess-1", "local/model")
	if state.CurrentSessionID() != "sess-1" || !state.HasSessionID("sess-1") {
		t.Fatal("initial session id not tracked")
	}
	if state.ToolsStale() || state.ToolVersion() != 0 {
		t.Fatal("new state must start with clean tool state")
	}
}
