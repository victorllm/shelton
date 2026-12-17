package kernel

import (
	"context"
	"shelton/internal/model"
	"testing"
)

type fakeResolver struct{}

func (fakeResolver) Resolve(context.Context, string) (SessionState, error) {
	return SessionState{ID: "sess-root", Key: "cli:local:test", Source: "cli", Status: "active", Active: true}, nil
}
func (fakeResolver) ResolveConversation(context.Context, string) (string, string, string, error) {
	return "conv-1", "sess-1", "cli:local:test", nil
}
func (fakeResolver) Binding(context.Context, string) (Binding, error) {
	return Binding{}, nil
}
func (fakeResolver) StableID(context.Context, string) (string, error) { return "sess-root", nil }
func (fakeResolver) PublicID(context.Context, string) (string, error) { return "sess-root", nil }
func (fakeResolver) Record(context.Context, string) (model.Session, error) {
	return model.Session{ID: "sess-1"}, nil
}
func (fakeResolver) Conversation(context.Context, string) (model.Conversation, error) {
	return model.Conversation{ID: "conv-1"}, nil
}
func (fakeResolver) Messages(context.Context, string) ([]model.Message, error) { return nil, nil }
func (fakeResolver) StableEventID(context.Context, string, string) (string, error) {
	return "sess-root", nil
}

func TestResolveProjectsCanonicalRef(t *testing.T) {
	svc := NewSessionLifecycle(fakeResolver{})
	ref, err := svc.Resolve(context.Background(), "cli:local:test")
	if err != nil || ref.ID != "sess-root" || ref.Key != "cli:local:test" || !ref.Active {
		t.Fatalf("ref = %+v err=%v", ref, err)
	}
}

func TestSessionLifecycleExistsAndPublicID(t *testing.T) {
	svc := NewSessionLifecycle(fakeResolver{})
	exists, err := svc.Exists(context.Background(), "cli:local:test")
	if err != nil || !exists {
		t.Fatalf("Exists = %v, %v", exists, err)
	}
	id, err := svc.PublicSessionID(context.Background(), "cli:local:test")
	if err != nil || id != "sess-root" {
		t.Fatalf("PublicSessionID = %q, %v", id, err)
	}
}

func TestSessionLifecycleQueryMethods(t *testing.T) {
	svc := NewSessionLifecycle(fakeResolver{})
	ctx := context.Background()
	if record, err := svc.Record(ctx, "sess-1"); err != nil || record.ID != "sess-1" {
		t.Fatalf("Record = %+v, %v", record, err)
	}
	if conv, err := svc.Conversation(ctx, "conv-1"); err != nil || conv.ID != "conv-1" {
		t.Fatalf("Conversation = %+v, %v", conv, err)
	}
	if _, err := svc.Messages(ctx, "sess-1"); err != nil {
		t.Fatalf("Messages: %v", err)
	}
	if id, err := svc.StableEventID(ctx, "sess-1", "conv-1"); err != nil || id != "sess-root" {
		t.Fatalf("StableEventID = %q, %v", id, err)
	}
}
