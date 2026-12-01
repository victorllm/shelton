package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"shelton/internal/curator"
)

func runCuratorForTest(t *testing.T, home string, args ...string) (int, string, string) {
	t.Helper()
	full := []string{args[0], "--home", home}
	full = append(full, args[1:]...)
	var out, errOut bytes.Buffer
	code := runCurator(full, &out, &errOut)
	return code, out.String(), errOut.String()
}

func curatorStoreForTest(t *testing.T, home string) *curator.Store {
	t.Helper()
	store, err := curator.NewStore(filepath.Join(home, "curator"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	return store
}

func TestCuratorCLIStatusFreshProfile(t *testing.T) {
	home := t.TempDir()
	code, out, errOut := runCuratorForTest(t, home, "status")
	if code != 0 {
		t.Fatalf("status exit = %d, stderr = %s", code, errOut)
	}
	for _, want := range []string{"Curator:", "MEMORY.md", "USER.md", "Skills: none recorded yet", "0 pending"} {
		if !strings.Contains(out, want) {
			t.Errorf("status output is missing %q:\n%s", want, out)
		}
	}

	code, out, errOut = runCuratorForTest(t, home, "status", "--json")
	if code != 0 {
		t.Fatalf("status --json exit = %d, stderr = %s", code, errOut)
	}
	var snapshot curator.Snapshot
	if err := json.Unmarshal([]byte(out), &snapshot); err != nil {
		t.Fatalf("decode snapshot: %v\n%s", err, out)
	}
	if snapshot.Pending != 0 || len(snapshot.Skills) != 0 || len(snapshot.Memory) != 2 {
		t.Fatalf("snapshot = %+v", snapshot)
	}
}

func TestCuratorCLISuggestionsApplyAndRollback(t *testing.T) {
	home := t.TempDir()
	store := curatorStoreForTest(t, home)
	added, err := store.AddSuggestions(t.Context(), []curator.Suggestion{{
		Kind:   curator.KindMemoryAdd,
		Target: "memory",
		Entry:  "prefers table-driven tests",
		Reason: "stable preference",
		Source: curator.SourceModel,
	}})
	if err != nil || len(added) != 1 {
		t.Fatalf("AddSuggestions = %v, %v", added, err)
	}
	id := added[0].ID

	code, out, errOut := runCuratorForTest(t, home, "suggestions")
	if code != 0 || !strings.Contains(out, id) || !strings.Contains(out, "memory_add") || !strings.Contains(out, "prefers table-driven tests") {
		t.Fatalf("suggestions exit = %d, out = %s, stderr = %s", code, out, errOut)
	}

	code, out, errOut = runCuratorForTest(t, home, "apply", id)
	if code != 0 || !strings.Contains(out, "applied") {
		t.Fatalf("apply exit = %d, out = %s, stderr = %s", code, out, errOut)
	}
	memoryData, err := os.ReadFile(filepath.Join(home, "memories", "MEMORY.md"))
	if err != nil {
		t.Fatalf("read MEMORY.md: %v", err)
	}
	if string(memoryData) != "prefers table-driven tests\n" {
		t.Fatalf("MEMORY.md = %q", memoryData)
	}

	code, out, errOut = runCuratorForTest(t, home, "suggestions")
	if code != 0 || !strings.Contains(out, "No suggestions") {
		t.Fatalf("pending suggestions after apply = %q, stderr = %s", out, errOut)
	}
	code, out, errOut = runCuratorForTest(t, home, "suggestions", "--all")
	if code != 0 || !strings.Contains(out, "applied") {
		t.Fatalf("all suggestions = %q, stderr = %s", out, errOut)
	}

	code, out, errOut = runCuratorForTest(t, home, "audit", "--json")
	if code != 0 {
		t.Fatalf("audit exit = %d, stderr = %s", code, errOut)
	}
	var events []curator.AuditEvent
	if err := json.Unmarshal([]byte(out), &events); err != nil {
		t.Fatalf("decode audit: %v\n%s", err, out)
	}
	var appliedSeen bool
	for _, event := range events {
		if event.Event == "suggestion.applied" && event.SuggestionID == id {
			appliedSeen = true
		}
	}
	if !appliedSeen {
		t.Fatalf("audit events = %+v", events)
	}

	code, out, errOut = runCuratorForTest(t, home, "rollback", id)
	if code != 0 || !strings.Contains(out, "rolled_back") {
		t.Fatalf("rollback exit = %d, out = %s, stderr = %s", code, out, errOut)
	}
	memoryData, err = os.ReadFile(filepath.Join(home, "memories", "MEMORY.md"))
	if err != nil {
		t.Fatalf("read MEMORY.md: %v", err)
	}
	if len(memoryData) != 0 {
		t.Fatalf("MEMORY.md after rollback = %q", memoryData)
	}
}

func seedCuratorPressureMemory(t *testing.T, home string) {
	t.Helper()
	memories := filepath.Join(home, "memories")
	if err := os.MkdirAll(memories, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(memories, "MEMORY.md"),
		[]byte(strings.Repeat("a", 1900)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCuratorCLIReviewDeterministic(t *testing.T) {
	t.Run("json", func(t *testing.T) {
		home := t.TempDir()
		seedCuratorPressureMemory(t, home)
		code, out, errOut := runCuratorForTest(t, home, "review", "--json")
		if code != 0 {
			t.Fatalf("review exit = %d, stderr = %s", code, errOut)
		}
		var result curator.ReviewResult
		if err := json.Unmarshal([]byte(out), &result); err != nil {
			t.Fatalf("decode review: %v\n%s", err, out)
		}
		if result.ModelUsed || result.ModelError != "" {
			t.Fatalf("model state = used:%v error:%q", result.ModelUsed, result.ModelError)
		}
		if len(result.Suggestions) != 1 || result.Suggestions[0].Kind != curator.KindMemoryUsage {
			t.Fatalf("suggestions = %+v", result.Suggestions)
		}

		// A second run deduplicates the pending suggestion.
		code, out, errOut = runCuratorForTest(t, home, "review", "--json")
		if code != 0 {
			t.Fatalf("second review exit = %d, stderr = %s", code, errOut)
		}
		var second curator.ReviewResult
		if err := json.Unmarshal([]byte(out), &second); err != nil {
			t.Fatalf("decode second review: %v\n%s", err, out)
		}
		if len(second.Suggestions) != 0 {
			t.Fatalf("second review suggestions = %+v", second.Suggestions)
		}
	})

	t.Run("text", func(t *testing.T) {
		home := t.TempDir()
		seedCuratorPressureMemory(t, home)
		code, out, errOut := runCuratorForTest(t, home, "review")
		if code != 0 || !strings.Contains(out, "1 new suggestion(s)") || !strings.Contains(out, "memory_usage") {
			t.Fatalf("review text exit = %d, out = %s, stderr = %s", code, out, errOut)
		}
		code, out, errOut = runCuratorForTest(t, home, "review")
		if code != 0 || !strings.Contains(out, "0 new suggestion(s)") {
			t.Fatalf("second review exit = %d, out = %s, stderr = %s", code, out, errOut)
		}
	})
}

func TestCuratorCLIErrors(t *testing.T) {
	home := t.TempDir()
	code, _, errOut := runCuratorForTest(t, home, "apply", "missing")
	if code != 1 || !strings.Contains(errOut, "not_found") {
		t.Fatalf("missing apply exit = %d, stderr = %s", code, errOut)
	}
	code, _, errOut = runCuratorForTest(t, home, "apply")
	if code != 2 || !strings.Contains(errOut, "usage:") {
		t.Fatalf("no-id apply exit = %d, stderr = %s", code, errOut)
	}
	code, _, errOut = runCuratorForTest(t, home, "bogus")
	if code != 2 || !strings.Contains(errOut, "unknown curator command") {
		t.Fatalf("bogus command exit = %d, stderr = %s", code, errOut)
	}
}
