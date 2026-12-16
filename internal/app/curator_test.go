package app

import (
	"context"
	"os"
	"path/filepath"
	"shelton/internal/app/kernel"
	"strings"
	"testing"
	"time"

	"shelton/internal/curator"
)

func writeCuratorSkill(t *testing.T, home, name, body string) {
	t.Helper()
	dir := filepath.Join(home, "skills", name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir skill: %v", err)
	}
	content := "---\nname: " + name + "\ndescription: Curator test skill.\n" +
		"version: 1.0.0\n---\n\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o600); err != nil {
		t.Fatalf("write skill: %v", err)
	}
}

// TestRuntimeCuratorReviewsIdleSession covers the M3-07 wiring: skill loads
// must reach the usage file, and a successful turn arms the debounced review
// that turns memory pressure into a pending suggestion.
func TestRuntimeCuratorReviewsIdleSession(t *testing.T) {
	home := t.TempDir()
	fake := newFakeChatServer(t)
	writeChatConfig(t, home, fake.URL)
	writeCuratorSkill(t, home, "demo", "DEMO-SKILL-BODY")

	memoriesDir := filepath.Join(home, "memories")
	if err := os.MkdirAll(memoriesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(memoriesDir, "MEMORY.md"),
		[]byte(strings.Repeat("a", 1900)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	runtime, err := OpenRuntime(context.Background(), kernel.Options{
		Home:               home,
		Version:            "test",
		CuratorReviewDelay: 25 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("OpenRuntime() error = %v", err)
	}
	t.Cleanup(func() { _ = runtime.Close() })

	if _, err := runtime.skills.View("demo", ""); err != nil {
		t.Fatalf("skill View() error = %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, client := startTestAPI(t, runtime)
	stream, err := client.Subscribe(ctx, runtimeTestKey)
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer stream.Close()
	if _, err := client.Submit(ctx, runtimeTestKey, "hello", false); err != nil {
		t.Fatalf("Submit() error = %v", err)
	}
	waitTurnFinished(t, stream, 15*time.Second)

	store, err := curator.NewStore(filepath.Join(home, "curator"))
	if err != nil {
		t.Fatalf("curator.NewStore() error = %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		suggestions, err := store.ListSuggestions(ctx)
		if err != nil {
			t.Fatalf("ListSuggestions() error = %v", err)
		}
		for _, suggestion := range suggestions {
			if suggestion.Kind == curator.KindMemoryUsage && suggestion.Status == curator.StatusPending {
				stats, err := store.LoadUsage(ctx)
				if err != nil {
					t.Fatalf("LoadUsage() error = %v", err)
				}
				found := false
				for _, stat := range stats {
					if stat.Name == "demo" && stat.Loads >= 1 {
						found = true
					}
				}
				if !found {
					t.Fatalf("usage stats = %+v, want demo load", stats)
				}
				events, err := store.AuditTail(ctx, 50)
				if err != nil {
					t.Fatalf("AuditTail() error = %v", err)
				}
				reviewed := false
				for _, event := range events {
					if event.Event == "review.completed" {
						reviewed = true
					}
				}
				if !reviewed {
					t.Fatalf("audit events = %+v, want review.completed", events)
				}
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for a memory_usage suggestion; got %+v", suggestions)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
