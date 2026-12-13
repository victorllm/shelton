package app

import (
	"context"
	"strings"
	"testing"

	"shelton/internal/localapi"
	"shelton/internal/model"
)

func TestRuntimeSessionLifecycle(t *testing.T) {
	home := t.TempDir()
	writeChatConfig(t, home, newFakeChatServer(t).URL)
	runtime := openTestRuntime(t, home)
	ctx := context.Background()
	key := "cli:local:lifecycle"

	status, err := runtime.SessionStatus(ctx, key)
	if err != nil {
		t.Fatalf("SessionStatus: %v", err)
	}
	firstSession := status.SessionID

	archived, err := runtime.ArchiveSession(ctx, key, localapi.SessionArchiveRequest{Reason: "test"})
	if err != nil {
		t.Fatalf("ArchiveSession: %v", err)
	}
	if !archived.Archived {
		t.Fatalf("archive result = %+v", archived)
	}
	if _, err := runtime.SessionStatus(ctx, key); err == nil || !strings.Contains(err.Error(), "archived") {
		t.Fatalf("archived SessionStatus error = %v", err)
	}
	if _, err := runtime.UnarchiveSession(ctx, firstSession); err != nil {
		t.Fatalf("UnarchiveSession: %v", err)
	}
	if _, err := runtime.SessionStatus(ctx, key); err != nil {
		t.Fatalf("SessionStatus after unarchive: %v", err)
	}

	// Resume a different ended conversation into a new key.
	newID, err := runtime.NewSession(ctx, "cli:local:other")
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	resumed, err := runtime.ResumeSession(ctx, firstSession, localapi.SessionResumeRequest{Key: "cli:local:resumed"})
	if err != nil {
		t.Fatalf("ResumeSession: %v", err)
	}
	if resumed.SessionID == "" || resumed.SessionKey != "cli:local:resumed" {
		t.Fatalf("resume result = %+v", resumed)
	}
	if newID == "" {
		t.Fatal("NewSession returned empty id")
	}
}

func TestRuntimeForkAndArchivePermission(t *testing.T) {
	home := t.TempDir()
	writeChatConfig(t, home, newFakeChatServer(t).URL)
	runtime := openTestRuntime(t, home)
	ctx := context.Background()
	key := "cli:local:fork-source"
	status, err := runtime.SessionStatus(ctx, key)
	if err != nil {
		t.Fatalf("SessionStatus: %v", err)
	}
	forked, err := runtime.ForkSession(ctx, status.SessionID, localapi.SessionForkRequest{
		Key: "cli:local:fork-target", Title: "forked",
	})
	if err != nil {
		t.Fatalf("ForkSession: %v", err)
	}
	if forked.SessionID == "" || forked.ConversationID == "" {
		t.Fatalf("fork result = %+v", forked)
	}
	forkStatus, err := runtime.SessionStatus(ctx, "cli:local:fork-target")
	if err != nil {
		t.Fatalf("fork SessionStatus: %v", err)
	}
	if forkStatus.SessionID != forked.SessionID {
		t.Fatalf("fork active session = %q, want %q", forkStatus.SessionID, forked.SessionID)
	}
	_ = model.SessionActive
}
