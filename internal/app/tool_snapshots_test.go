package app

import (
	"context"
	"testing"
)

func TestRuntimePublishesWorkspaceSnapshots(t *testing.T) {
	home := t.TempDir()
	writeChatConfig(t, home, newFakeChatServer(t).URL)
	runtime := openTestRuntime(t, home)
	snapshot := runtime.ToolSnapshot(runtime.defaultWorkspace)
	if snapshot == nil || snapshot.Version == 0 || snapshot.Set == nil {
		t.Fatalf("default snapshot = %+v", snapshot)
	}
	other := runtime.ToolSnapshot("/other-workspace")
	if other != nil {
		t.Fatalf("unexpected snapshot for other workspace: %+v", other)
	}
}

func TestSessionBindsSnapshotAndRefreshesOnNextTurn(t *testing.T) {
	home := t.TempDir()
	writeChatConfig(t, home, newFakeChatServer(t).URL)
	runtime := openTestRuntime(t, home)
	ctx := context.Background()
	key := "cli:local:snapshot-switch"
	if _, err := runtime.SessionStatus(ctx, key); err != nil {
		t.Fatalf("SessionStatus: %v", err)
	}
	managed := runtime.lookupSession(key)
	if managed == nil {
		t.Fatal("no managed session")
	}
	if managed.state.ToolVersion() == 0 {
		t.Fatalf("toolVersion = 0")
	}
	current := runtime.ToolSnapshot(runtime.defaultWorkspace)
	next, err := runtime.toolRuntime.Snapshots().Publish(context.Background(), runtime.defaultWorkspace, current.Set, nil, nil)
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
	runtime.markSessionToolsStale(runtime.defaultWorkspace)
	if err := runtime.refreshSessionToolsForTurn(ctx, managed); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if managed.state.ToolVersion() != next.Version {
		t.Fatalf("toolVersion=%d want %d", managed.state.ToolVersion(), next.Version)
	}
	if runtime.sessionToolsStale(managed) {
		t.Fatal("toolsStale remains set")
	}
}
