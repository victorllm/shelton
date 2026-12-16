package sessionlifecycle

import (
	"context"
	"shelton/internal/app/kernel"
	"testing"
)

type fakeResolver struct{}

func (fakeResolver) Resolve(context.Context, string) (kernel.SessionState, error) {
	return kernel.SessionState{ID: "sess-root", Key: "cli:local:test", Source: "cli", Status: "active", Active: true}, nil
}
func (fakeResolver) ResolveConversation(context.Context, string) (string, string, string, error) {
	return "conv-1", "sess-1", "cli:local:test", nil
}
func (fakeResolver) Binding(context.Context, string) (kernel.Binding, error) {
	return kernel.Binding{}, nil
}
func (fakeResolver) StableID(context.Context, string) (string, error) { return "sess-root", nil }
func (fakeResolver) PublicID(context.Context, string) (string, error) { return "sess-root", nil }

func TestResolveProjectsCanonicalRef(t *testing.T) {
	svc := New(fakeResolver{})
	ref, err := svc.Resolve(context.Background(), "cli:local:test")
	if err != nil || ref.ID != "sess-root" || ref.Key != "cli:local:test" || !ref.Active {
		t.Fatalf("ref = %+v err=%v", ref, err)
	}
}
