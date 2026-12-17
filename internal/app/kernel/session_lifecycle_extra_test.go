package kernel

import (
	"context"
	"testing"
)

func TestSessionLifecycleConversationAndBinding(t *testing.T) {
	svc := NewSessionLifecycle(fakeResolver{})
	ctx := context.Background()
	convID, sessID, key, err := svc.ResolveConversation(ctx, "cli:local:test")
	if err != nil || convID != "conv-1" || sessID != "sess-1" || key != "cli:local:test" {
		t.Fatalf("ResolveConversation = %q %q %q %v", convID, sessID, key, err)
	}
	if _, err := svc.Binding(ctx, "cli:local:test"); err != nil {
		t.Fatalf("Binding: %v", err)
	}
}
