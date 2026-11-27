package prompt

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGoldenSystemPrompt(t *testing.T) {
	snapshot, err := fixedBuilder().Build(BuildOptions{Model: testModel()})
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	got := snapshot.SystemText() + "\n"

	path := filepath.Join("testdata", "system_prompt.golden")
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
