package kernel

import (
	"context"
	"testing"
	"time"

	"shelton/internal/model"
)

func TestResolveWorkspaceForConversation(t *testing.T) {
	workspace, err := ResolveWorkspaceForConversation(context.Background(), "conv-1", WorkspaceResolveSpec{
		GetConversation: func(context.Context, string) (model.Conversation, error) {
			return model.Conversation{ID: "conv-1"}, nil
		},
		DefaultWorkspace: "/workspace",
		Resolve:          func(raw string) (string, error) { return raw, nil },
	})
	if err != nil || workspace != "/workspace" {
		t.Fatalf("workspace = %q, %v", workspace, err)
	}
}

func TestPlanOpenSessionNewKey(t *testing.T) {
	now := time.Unix(100, 0).UTC()
	plan, err := PlanOpenSession(context.Background(), "cli:local:new", "/ws", OpenPlanSpec{
		Binding: func(context.Context, string) (Binding, error) {
			return Binding{}, model.NewError(model.CodeNotFound, "test", "missing")
		},
		CreateConversation: func(context.Context, string, time.Time, string, string) (string, string, error) {
			return "conv-1", "sess-1", nil
		},
		BindSession:      func(context.Context, Binding) error { return nil },
		DefaultWorkspace: "/default",
		DefaultModel:     func() string { return "local/model" },
		Now:              func() time.Time { return now },
	})
	if err != nil || plan.ConversationID != "conv-1" || plan.SessionID != "sess-1" || plan.Workspace != "/ws" {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
}
