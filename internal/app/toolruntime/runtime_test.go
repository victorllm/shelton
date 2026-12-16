package toolruntime

import (
	"context"
	"testing"

	"shelton/internal/app/agentops"
	"shelton/internal/tool"
)

func TestAcquireReleaseAndDefaultStack(t *testing.T) {
	builds := 0
	runtime, err := New(Options{
		DefaultWorkspace: "/workspace/default",
		DefaultTools:     &agentops.ChatTools{},
		DefaultSet:       nil,
		Build: func(context.Context, string) (*agentops.ChatTools, *tool.Set, error) {
			builds++
			return &agentops.ChatTools{}, nil, nil
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// Default stack is rejected without a set, matching shutdown semantics.
	if _, err := runtime.Acquire(context.Background(), ""); err == nil {
		t.Fatal("Acquire accepted an incomplete default stack")
	}
	first, err := runtime.Acquire(context.Background(), "/workspace/one")
	if err != nil {
		t.Fatalf("Acquire one: %v", err)
	}
	second, err := runtime.Acquire(context.Background(), "/workspace/one")
	if err != nil || second != first || builds != 1 {
		t.Fatalf("second=%p first=%p builds=%d err=%v", second, first, builds, err)
	}
	runtime.Release(first)
	runtime.Release(second)
	again, err := runtime.Acquire(context.Background(), "/workspace/one")
	if err != nil || again == first || builds != 2 {
		t.Fatalf("again=%p first=%p builds=%d err=%v", again, first, builds, err)
	}
	runtime.Release(again)
	runtime.Close()
}
