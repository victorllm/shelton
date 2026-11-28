package prompt

import (
	"os"
	"path/filepath"
	"testing"

	"shelton/internal/provider"
)

func TestGoldenSystemPrompt(t *testing.T) {
	snapshot, err := fixedBuilder().Build(BuildOptions{Model: testModel()})
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	checkGolden(t, "system_prompt.golden", snapshot.SystemText()+"\n")
}

func TestGoldenFullPrompt(t *testing.T) {
	home := t.TempDir()
	workspace := t.TempDir()
	writePromptTestFile(t, filepath.Join(workspace, ".git", "keep"), "")
	writePromptTestFile(t, filepath.Join(home, "SOUL.md"),
		"Prefer explicit verification over confident guesses.")
	writePromptTestFile(t, filepath.Join(workspace, "AGENTS.md"),
		"Run go test ./... before reporting a change as complete.")

	snapshot, err := fixedBuilder().Build(BuildOptions{
		Model: testModel(),
		Tools: []provider.ToolDefinition{
			readTool("read_file", "Read a file from the workspace.",
				`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`),
		},
		Home:           home,
		Workspace:      workspace,
		MemorySnapshot: "The user's project is a Go service using SQLite.",
		SkillsIndex:    "fix-go-test: diagnose and fix failing Go tests",
		Transient:      "Context usage is high; prefer compact tool output.",
	})
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	checkGolden(t, "system_prompt_full.golden", snapshot.SystemText()+"\n")
}

func checkGolden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatalf("write golden file: %v", err)
		}
	}

	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden file: %v", err)
	}
	if string(want) != got {
		t.Fatalf("system prompt differs from golden file\n--- want ---\n%s\n--- got ---\n%s", want, got)
	}
}
