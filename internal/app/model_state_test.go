package app

import (
	"context"
	"testing"

	"shelton/internal/localapi"
)

func TestModelCatalogAndSessionState(t *testing.T) {
	home := t.TempDir()
	writeChatConfig(t, home, newFakeChatServer(t).URL)
	runtime := openTestRuntime(t, home)
	ctx := context.Background()
	catalog, err := runtime.ModelCatalog(ctx)
	if err != nil {
		t.Fatalf("ModelCatalog: %v", err)
	}
	if catalog.Default != "local/test-model" || len(catalog.Models) != 1 {
		t.Fatalf("catalog = %+v", catalog)
	}
	item := catalog.Models[0]
	if !item.Available || item.Provider != "local" || item.Model != "test-model" {
		t.Fatalf("catalog item = %+v", item)
	}
	key := "cli:local:model-state"
	state, err := runtime.SessionModelState(ctx, key)
	if err != nil {
		t.Fatalf("SessionModelState: %v", err)
	}
	if state.Model != "local/test-model" || state.Provider != "local" || state.ModelInfo == nil {
		t.Fatalf("state = %+v", state)
	}
	if _, err := runtime.SwitchModel(ctx, key, "local/other-model"); err != nil {
		t.Fatalf("SwitchModel: %v", err)
	}
	state, err = runtime.SessionModelState(ctx, key)
	if err != nil || state.Model != "local/other-model" {
		t.Fatalf("state after switch = %+v err=%v", state, err)
	}
	if _, err := runtime.ArchiveSession(ctx, key, localapi.SessionArchiveRequest{Reason: "test"}); err != nil {
		t.Fatalf("ArchiveSession: %v", err)
	}
	state, err = runtime.SessionModelState(ctx, key)
	if err != nil || !state.Archived || state.Model != "local/other-model" {
		t.Fatalf("archived state = %+v err=%v", state, err)
	}
}
