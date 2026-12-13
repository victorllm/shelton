package sqlite

import (
	"context"
	"testing"
	"time"

	"shelton/internal/model"
)

func TestArchiveHidesConversationByDefault(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	conversation := testConversation()
	session := testSession()
	mustCreateConversation(t, store, conversation)
	mustCreateSession(t, store, session)

	if err := store.ArchiveConversation(ctx, session.ID, "test", time.Now()); err != nil {
		t.Fatalf("ArchiveConversation: %v", err)
	}
	visible, err := store.ListSessionSummaries(ctx, model.SessionListQuery{Limit: 10})
	if err != nil {
		t.Fatalf("ListSessionSummaries: %v", err)
	}
	if len(visible.Sessions) != 0 {
		t.Fatalf("visible sessions = %d, want 0", len(visible.Sessions))
	}
	all, err := store.ListSessionSummaries(ctx, model.SessionListQuery{Limit: 10, IncludeArchived: true})
	if err != nil {
		t.Fatalf("ListSessionSummaries(include): %v", err)
	}
	if len(all.Sessions) != 1 {
		t.Fatalf("all sessions = %d, want 1", len(all.Sessions))
	}
	if err := store.UnarchiveConversation(ctx, conversation.ID); err != nil {
		t.Fatalf("UnarchiveConversation: %v", err)
	}
	visible, err = store.ListSessionSummaries(ctx, model.SessionListQuery{Limit: 10})
	if err != nil || len(visible.Sessions) != 1 {
		t.Fatalf("visible after unarchive = %d err=%v", len(visible.Sessions), err)
	}
}

func TestResumeEndedConversationCreatesContinuation(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	conversation := testConversation()
	ended := testSession()
	ended.Status = model.SessionEnded
	ended.EndedAt = timePtr(time.Now().UTC())
	ended.EndReason = "test"
	mustCreateConversation(t, store, conversation)
	mustCreateSession(t, store, ended)

	result, err := store.ResumeConversation(ctx, ended.ID, "web:local:resume", "sess-cont", false, time.Now())
	if err != nil {
		t.Fatalf("ResumeConversation: %v", err)
	}
	if !result.Created || result.SessionID != "sess-cont" {
		t.Fatalf("result = %+v", result)
	}
	old, err := store.GetSession(ctx, ended.ID)
	if err != nil {
		t.Fatalf("GetSession old: %v", err)
	}
	if old.Status != model.SessionEnded {
		t.Fatalf("old status = %s, want ended", old.Status)
	}
	active, err := store.ActiveSession(ctx, conversation.ID)
	if err != nil || active.ID != "sess-cont" || active.Source != model.SourceResume {
		t.Fatalf("active = %+v err=%v", active, err)
	}
	binding, err := store.Binding(ctx, "web:local:resume")
	if err != nil || binding.ActiveSessionID != "sess-cont" {
		t.Fatalf("binding = %+v err=%v", binding, err)
	}
}

func TestResumeInterruptedReactivates(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	conversation := testConversation()
	interrupted := testSession()
	interrupted.Status = model.SessionInterrupted
	mustCreateConversation(t, store, conversation)
	mustCreateSession(t, store, interrupted)

	result, err := store.ResumeConversation(ctx, interrupted.ID, "web:local:resume", "unused", false, time.Now())
	if err != nil {
		t.Fatalf("ResumeConversation: %v", err)
	}
	if result.Created || result.SessionID != interrupted.ID {
		t.Fatalf("result = %+v", result)
	}
	active, err := store.ActiveSession(ctx, conversation.ID)
	if err != nil || active.ID != interrupted.ID {
		t.Fatalf("active = %+v err=%v", active, err)
	}
}

func TestForkConversationCopiesTranscriptOnly(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	conversation := testConversation()
	session := testSession()
	mustCreateConversation(t, store, conversation)
	mustCreateSession(t, store, session)
	if _, err := store.AppendMessage(ctx, session.ID, model.UserMessage("hello")); err != nil {
		t.Fatalf("AppendMessage user: %v", err)
	}
	if _, err := store.AppendMessage(ctx, session.ID, model.AssistantMessage("world")); err != nil {
		t.Fatalf("AppendMessage assistant: %v", err)
	}

	forked, err := store.ForkConversation(ctx, session.ID, "conv-fork", "sess-fork",
		"web:local:fork", "forked", 0, time.Now())
	if err != nil {
		t.Fatalf("ForkConversation: %v", err)
	}
	if forked.MessageCount != 2 || forked.SessionKey != "web:local:fork" {
		t.Fatalf("forked = %+v", forked)
	}
	messages, err := store.Messages(ctx, "sess-fork")
	if err != nil || len(messages) != 2 {
		t.Fatalf("messages = %d err=%v", len(messages), err)
	}
	if messages[0].Text() != "hello" || messages[1].Text() != "world" {
		t.Fatalf("messages = %#v", messages)
	}
	original, err := store.Messages(ctx, session.ID)
	if err != nil || len(original) != 2 {
		t.Fatalf("original messages = %d err=%v", len(original), err)
	}
	forkedConversation, err := store.GetConversation(ctx, "conv-fork")
	if err != nil || forkedConversation.ParentConversationID != conversation.ID {
		t.Fatalf("forked conversation = %+v err=%v", forkedConversation, err)
	}
}

func timePtr(value time.Time) *time.Time { return &value }
