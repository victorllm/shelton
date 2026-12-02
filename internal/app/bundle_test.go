package app

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestBundleExpansionKeepsSystemPromptStable verifies the M3-06 acceptance
// criterion: invoking a bundle expands into a user message, takes precedence
// over a same-named skill, skips missing skills with a note, and leaves the
// system prompt byte-identical so the prompt cache stays valid.
func TestBundleExpansionKeepsSystemPromptStable(t *testing.T) {
	home := t.TempDir()
	server := newFakeChatServer(t)
	writeChatConfig(t, home, server.URL)

	writeSkill := func(name, category, body string) {
		t.Helper()
		dir := filepath.Join(home, "skills", category, name)
		if category == "" {
			dir = filepath.Join(home, "skills", name)
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("mkdir skill: %v", err)
		}
		content := "---\nname: " + name + "\ndescription: Test skill " + name + ".\n" +
			"version: 1.0.0\nmetadata:\n  shelton:\n    category: " + category + "\n---\n\n" + body + "\n"
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o600); err != nil {
			t.Fatalf("write skill: %v", err)
		}
	}
	writeSkill("demo", "testing", "DEMO-SKILL-BODY")
	writeSkill("research", "testing", "RESEARCH-SKILL-BODY")

	bundleDir := filepath.Join(home, "skill-bundles")
	if err := os.MkdirAll(bundleDir, 0o700); err != nil {
		t.Fatalf("mkdir bundles: %v", err)
	}
	bundle := `name: Research
description: Research workflow
skills:
  - demo
  - missing
instruction: BUNDLE-MARKER
`
	if err := os.WriteFile(filepath.Join(bundleDir, "research.yaml"), []byte(bundle), 0o600); err != nil {
		t.Fatalf("write bundle: %v", err)
	}

	var out, errOut bytes.Buffer
	if _, err := Chat(context.Background(), ChatOptions{
		Home:    home,
		OneShot: true,
		Version: "test",
		In:      strings.NewReader("plain message"),
		Out:     &out,
		Err:     &errOut,
	}); err != nil {
		t.Fatalf("plain Chat: %v", err)
	}

	out.Reset()
	errOut.Reset()
	if _, err := Chat(context.Background(), ChatOptions{
		Home:    home,
		OneShot: true,
		Version: "test",
		In:      strings.NewReader("/research explain this"),
		Out:     &out,
		Err:     &errOut,
	}); err != nil {
		t.Fatalf("bundle Chat: %v", err)
	}

	requests := server.captured()
	if len(requests) != 2 {
		t.Fatalf("provider requests = %d, want 2", len(requests))
	}
	firstSystem := m1SystemPrompt(requests[0])
	secondSystem := m1SystemPrompt(requests[1])
	if firstSystem == "" || secondSystem == "" {
		t.Fatal("missing system prompt")
	}
	if firstSystem != secondSystem {
		t.Fatalf("system prompt changed after bundle expansion:\n--- before ---\n%s\n--- after ---\n%s",
			firstSystem, secondSystem)
	}
	if strings.Contains(firstSystem, "BUNDLE-MARKER") {
		t.Fatal("bundle instruction leaked into the system prompt")
	}
	if !strings.Contains(firstSystem, "demo") || !strings.Contains(firstSystem, "research") {
		t.Fatalf("skill index is missing skills:\n%s", firstSystem)
	}

	userMessage := ""
	for _, message := range requests[1] {
		if message.Role == "user" {
			userMessage = message.Content
		}
	}
	for _, want := range []string{
		"<bundle name=\"research\">",
		"BUNDLE-MARKER",
		"<skill name=\"demo\">",
		"DEMO-SKILL-BODY",
		"Skills not installed or not available: missing",
		"User arguments: explain this",
	} {
		if !strings.Contains(userMessage, want) {
			t.Fatalf("bundle user message is missing %q:\n%s", want, userMessage)
		}
	}
	if strings.Contains(userMessage, "RESEARCH-SKILL-BODY") {
		t.Fatal("same-named skill body was included instead of taking bundle precedence")
	}
}
