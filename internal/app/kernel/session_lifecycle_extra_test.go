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

func TestSessionLifecycleStableIdentifiers(t *testing.T) {
	svc := NewSessionLifecycle(fakeResolver{})
	ctx := context.Background()
	if id, err := svc.StableID(ctx, "conv-1"); err != nil || id != "sess-root" {
		t.Fatalf("StableID = %q, %v", id, err)
	}
	if id, err := svc.PublicID(ctx, "cli:local:test"); err != nil || id != "sess-root" {
		t.Fatalf("PublicID = %q, %v", id, err)
	}
}

func TestSessionLifecyclePortErrors(t *testing.T) {
	svc := NewSessionLifecycle(nil)
	if _, err := svc.Exists(context.Background(), "cli:local:test"); err == nil {
		t.Fatal("Exists with nil resolver should fail")
	}
}
