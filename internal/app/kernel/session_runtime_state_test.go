package kernel

import (
	"testing"
	"time"

	"shelton/internal/approval"
	"shelton/internal/model"
)

func TestSessionRuntimeStateLifecycleAndApprovals(t *testing.T) {
	state := NewSessionRuntimeState("sess-1", "local/model")
	if state.CurrentModel() != "local/model" || state.CurrentSessionID() != "sess-1" {
		t.Fatalf("initial state = %q %q", state.CurrentModel(), state.CurrentSessionID())
	}
	state.SetModel("local/other")
	if state.CurrentModel() != "local/other" {
		t.Fatalf("model = %q", state.CurrentModel())
	}
	if !state.ObserveSessionID("sess-2") || !state.HasSessionID("sess-2") || state.CurrentSessionID() != "sess-2" {
		t.Fatal("observe session failed")
	}
	if state.ObserveSessionID("sess-2") {
		t.Fatal("duplicate session should not be new")
	}
	if !state.HasAnySessionID(map[string]struct{}{"missing": {}, "sess-1": {}}) {
		t.Fatal("HasAnySessionID false")
	}
	known := state.KnownSessionIDs()
	known["mutated"] = struct{}{}
	if state.HasSessionID("mutated") {
		t.Fatal("KnownSessionIDs must return a copy")
	}
	now := time.Unix(100, 0).UTC()
	state.Touch(now)
	if !state.LastUsed().Equal(now) {
		t.Fatalf("lastUsed = %v", state.LastUsed())
	}
	state.ObserveTurnEvent(model.Event{Type: model.EventTurnFinished, Status: "completed", At: now})
	views := state.PendingApprovalViews([]approval.Request{{ID: "ap-1", SessionID: "sess-1", ToolName: "terminal"}})
	if len(views) != 1 || views[0].ID != "ap-1" {
		t.Fatalf("approval views = %+v", views)
	}
	state.BeginClose()
	if !state.IsClosed() || state.ObserveSessionID("sess-3") {
		t.Fatal("closed state should reject new session ids")
	}
}

func TestSessionRuntimeStateConcurrentAccess(t *testing.T) {
	state := NewSessionRuntimeState("sess-1", "m")
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 100; i++ {
			state.SetModel("m")
			state.ObserveSessionID("sess-1")
			state.Touch(time.Now())
			_, _, _, _ = state.BudgetSnapshot()
		}
	}()
	for i := 0; i < 100; i++ {
		_ = state.CurrentModel()
		_ = state.KnownSessionIDs()
		_ = state.ToolsStale()
	}
	<-done
}
