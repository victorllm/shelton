package curator

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"shelton/internal/model"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	return store
}

func TestStoreUsageRoundTripAndPermissions(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	if err := store.SaveUsage(context.Background(), []SkillStat{
		{Name: "review", Loads: 3, Successes: 2, Failures: 1, Tokens: 120, LastUsedAt: now},
		{Name: "tests", Loads: 1, Successes: 1, Tokens: 10, LastUsedAt: now},
	}); err != nil {
		t.Fatalf("SaveUsage: %v", err)
	}
	reopened, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore reopen: %v", err)
	}
	stats, err := reopened.LoadUsage(context.Background())
	if err != nil {
		t.Fatalf("LoadUsage: %v", err)
	}
	if len(stats) != 2 || stats[0].Name != "review" || stats[1].Name != "tests" {
		t.Fatalf("stats = %+v", stats)
	}
	if stats[0].Loads != 3 || stats[0].Failures != 1 || stats[0].Tokens != 120 || !stats[0].LastUsedAt.Equal(now) {
		t.Fatalf("review stat = %+v", stats[0])
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(dir, "usage.json"))
		if err != nil {
			t.Fatalf("stat usage.json: %v", err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("usage.json permissions = %04o, want 0600", info.Mode().Perm())
		}
		dirInfo, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("stat curator dir: %v", err)
		}
		if dirInfo.Mode().Perm()&0o077 != 0 {
			t.Fatalf("curator dir permissions = %04o", dirInfo.Mode().Perm())
		}
	}
}

func TestStoreRejectsCorruptState(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "suggestions.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ListSuggestions(context.Background()); err == nil {
		t.Fatal("ListSuggestions succeeded on corrupt state")
	} else if model.CodeOf(err) != model.CodeStore {
		t.Fatalf("error code = %s, want store_error", model.CodeOf(err))
	}
}

func TestStoreAddSuggestionsDeduplicatesAndPersists(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	first := Suggestion{
		Kind:   KindMemoryAdd,
		Target: targetMemory,
		Entry:  "prefers table-driven tests",
		Reason: "stable preference",
		Source: SourceModel,
	}
	added, err := store.AddSuggestions(ctx, []Suggestion{first, first})
	if err != nil {
		t.Fatalf("AddSuggestions: %v", err)
	}
	if len(added) != 1 {
		t.Fatalf("added = %d, want 1", len(added))
	}
	if added[0].ID == "" || added[0].Status != StatusPending || added[0].CreatedAt.IsZero() {
		t.Fatalf("prepared suggestion = %+v", added[0])
	}
	added, err = store.AddSuggestions(ctx, []Suggestion{first})
	if err != nil {
		t.Fatalf("AddSuggestions duplicate: %v", err)
	}
	if len(added) != 0 {
		t.Fatalf("duplicate add returned %+v", added)
	}
	stored, err := store.ListSuggestions(ctx)
	if err != nil {
		t.Fatalf("ListSuggestions: %v", err)
	}
	if len(stored) != 1 || stored[0].Entry != first.Entry {
		t.Fatalf("stored = %+v", stored)
	}
}

func TestStorePendingPerKeyCap(t *testing.T) {
	store := newTestStore(t)
	var incoming []Suggestion
	for index := 0; index < MaxPendingPerKey+2; index++ {
		incoming = append(incoming, Suggestion{
			Kind:   KindMemoryAdd,
			Target: targetMemory,
			Entry:  strings.Repeat("a", index+1),
			Reason: "reason",
			Source: SourceModel,
		})
	}
	added, err := store.AddSuggestions(context.Background(), incoming)
	if err != nil {
		t.Fatalf("AddSuggestions: %v", err)
	}
	if len(added) != MaxPendingPerKey {
		t.Fatalf("added = %d, want %d", len(added), MaxPendingPerKey)
	}
}

func TestStoreUpdateSuggestionRejectsConflict(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	added, err := store.AddSuggestions(ctx, []Suggestion{{
		Kind: KindMemoryUsage, Target: targetMemory, Reason: "full", Source: SourceDeterministic,
	}})
	if err != nil || len(added) != 1 {
		t.Fatalf("AddSuggestions = %v, %v", added, err)
	}
	_, err = store.UpdateSuggestion(ctx, added[0].ID, func(current *Suggestion) error {
		current.Status = StatusDismissed
		return nil
	})
	if err != nil {
		t.Fatalf("UpdateSuggestion: %v", err)
	}
	_, err = store.UpdateSuggestion(ctx, added[0].ID, func(current *Suggestion) error {
		if current.Status != StatusPending {
			return model.NewError(model.CodeConflict, "test", "not pending")
		}
		current.Status = StatusApplied
		return nil
	})
	if model.CodeOf(err) != model.CodeConflict {
		t.Fatalf("second update error = %v, want conflict", err)
	}
	stored, err := store.GetSuggestion(ctx, added[0].ID)
	if err != nil {
		t.Fatalf("GetSuggestion: %v", err)
	}
	if stored.Status != StatusDismissed {
		t.Fatalf("status = %s, want dismissed", stored.Status)
	}
	if _, err := store.GetSuggestion(ctx, "missing"); model.CodeOf(err) != model.CodeNotFound {
		t.Fatalf("missing suggestion error = %v", err)
	}
}

func TestStoreAuditTailIsOrderedAndRedacted(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	for index := 0; index < 3; index++ {
		if err := store.AppendAudit(ctx, AuditEvent{
			Event:  "suggestion.created",
			Detail: strings.Repeat("d", index+1),
		}); err != nil {
			t.Fatalf("AppendAudit: %v", err)
		}
	}
	events, err := store.AuditTail(ctx, 2)
	if err != nil {
		t.Fatalf("AuditTail: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("events = %d, want 2", len(events))
	}
	if events[0].Detail != "dd" || events[1].Detail != "ddd" {
		t.Fatalf("events = %+v", events)
	}
	data, err := os.ReadFile(filepath.Join(store.Dir(), "audit.jsonl"))
	if err != nil {
		t.Fatalf("read audit: %v", err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var event AuditEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatalf("audit line is not JSON: %v", err)
		}
		if event.Event == "" || event.Time.IsZero() {
			t.Fatalf("audit event = %+v", event)
		}
	}
}

func TestStorePrunesResolvedSuggestions(t *testing.T) {
	suggestions := make([]Suggestion, 0, MaxSuggestions+10)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for index := 0; index < MaxSuggestions+10; index++ {
		status := StatusDismissed
		if index >= 20 {
			status = StatusPending
		}
		suggestions = append(suggestions, Suggestion{
			ID:        "id",
			Kind:      KindMemoryUsage,
			Target:    targetMemory,
			Reason:    "reason",
			Source:    SourceDeterministic,
			Status:    status,
			CreatedAt: base.Add(time.Duration(index) * time.Minute),
		})
	}
	pruned := pruneSuggestions(suggestions)
	if len(pruned) != MaxSuggestions {
		t.Fatalf("pruned = %d, want %d", len(pruned), MaxSuggestions)
	}
	pending := 0
	for _, suggestion := range pruned {
		if suggestion.Status == StatusPending {
			pending++
		}
	}
	if pending != MaxSuggestions-10 {
		t.Fatalf("pending = %d, want %d", pending, MaxSuggestions-10)
	}
	if !pruned[0].CreatedAt.Before(pruned[len(pruned)-1].CreatedAt) {
		t.Fatal("pruned suggestions are not in creation order")
	}
}
