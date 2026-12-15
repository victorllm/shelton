package app

import (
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
