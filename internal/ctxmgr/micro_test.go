package ctxmgr

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"shelton/internal/model"
)

func largeToolMessage(content string) model.Message {
	return model.ToolResult{
		CallID:  "call-1",
		Name:    "terminal",
		Content: content,
	}.Message()
}

func TestMicroCompactorWritesArtifactAndPreview(t *testing.T) {
	root := t.TempDir()
	compactor, err := NewMicroCompactor(root, 100)
	if err != nil {
		t.Fatalf("NewMicroCompactor() error = %v", err)
	}
	content := "HEAD-" + strings.Repeat("a", 5000) + "-TAIL"
	messages := []model.Message{largeToolMessage(content)}
	compacted, artifacts, err := compactor.CompactMessages(messages, "conv-1", "turn-1")
	if err != nil {
		t.Fatalf("CompactMessages() error = %v", err)
	}
	if len(artifacts) != 1 {
		t.Fatalf("artifacts = %v, want one", artifacts)
	}
	wantPath := filepath.Join(root, "conv-1", "turn-1", "call-1.txt")
	if artifacts[0] != wantPath {
		t.Fatalf("artifact path = %q, want %q", artifacts[0], wantPath)
	}
	data, err := os.ReadFile(wantPath)
	if err != nil {
		t.Fatalf("read artifact: %v", err)
	}
	if string(data) != content {
		t.Fatalf("artifact content was not preserved verbatim")
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(wantPath)
		if err != nil {
			t.Fatalf("stat artifact: %v", err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("artifact mode = %v, want 0600", info.Mode().Perm())
		}
	}

	text := compacted[0].Text()
	for _, want := range []string{"HEAD-", "-TAIL", "output truncated", wantPath} {
		if !strings.Contains(text, want) {
			t.Errorf("preview missing %q: %q", want, text)
		}
	}
	if len([]rune(text)) >= len([]rune(content)) {
		t.Fatal("preview was not shorter than the original output")
	}
	if text := messages[0].Text(); text != content {
		t.Fatal("CompactMessages mutated the input message")
	}
	var extrasArtifacts []string
	if err := json.Unmarshal(compacted[0].Extras["artifacts"], &extrasArtifacts); err != nil {
		t.Fatalf("decode artifacts extras: %v", err)
	}
	if len(extrasArtifacts) != 1 || extrasArtifacts[0] != wantPath {
		t.Fatalf("extras artifacts = %v", extrasArtifacts)
	}
}

func TestMicroCompactorLeavesSmallResultsUntouched(t *testing.T) {
	root := t.TempDir()
	compactor, err := NewMicroCompactor(root, 1000)
	if err != nil {
		t.Fatalf("NewMicroCompactor() error = %v", err)
	}
	message := largeToolMessage("small output")
	compacted, artifacts, err := compactor.CompactMessages([]model.Message{message}, "conv", "turn")
	if err != nil {
		t.Fatalf("CompactMessages() error = %v", err)
	}
	if len(artifacts) != 0 || compacted[0].Text() != "small output" {
		t.Fatalf("small result changed: %+v artifacts=%v", compacted, artifacts)
	}
	if _, err := os.Stat(filepath.Join(root, "conv")); !os.IsNotExist(err) {
		t.Fatalf("artifact directory was created for a small result: %v", err)
	}
}

func TestMicroCompactorSanitizesPathComponents(t *testing.T) {
	root := t.TempDir()
	compactor, err := NewMicroCompactor(root, 1)
	if err != nil {
		t.Fatalf("NewMicroCompactor() error = %v", err)
	}
	message := largeToolMessage(strings.Repeat("x", 100))
	_, artifacts, err := compactor.CompactMessages([]model.Message{message}, "../../outside", "../turn")
	if err != nil {
		t.Fatalf("CompactMessages() error = %v", err)
	}
	if len(artifacts) != 1 {
		t.Fatalf("artifacts = %v", artifacts)
	}
	rel, err := filepath.Rel(root, artifacts[0])
	if err != nil {
		t.Fatalf("Rel: %v", err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		t.Fatalf("artifact escaped root: %q", artifacts[0])
	}
	if _, err := os.Stat(artifacts[0]); err != nil {
		t.Fatalf("artifact does not exist: %v", err)
	}
}

func TestMicroCompactorExistingArtifactsArePreserved(t *testing.T) {
	root := t.TempDir()
	compactor, err := NewMicroCompactor(root, 1)
	if err != nil {
		t.Fatalf("NewMicroCompactor() error = %v", err)
	}
	message := largeToolMessage(strings.Repeat("y", 100))
	message.Extras = map[string]json.RawMessage{
		"artifacts": json.RawMessage(`["prior-artifact"]`),
		"is_error":  json.RawMessage(`true`),
	}
	compacted, _, err := compactor.CompactMessages([]model.Message{message}, "conv", "turn")
	if err != nil {
		t.Fatalf("CompactMessages() error = %v", err)
	}
	var artifacts []string
	if err := json.Unmarshal(compacted[0].Extras["artifacts"], &artifacts); err != nil {
		t.Fatalf("decode artifacts: %v", err)
	}
	if len(artifacts) != 2 || artifacts[0] != "prior-artifact" {
		t.Fatalf("artifacts = %v", artifacts)
	}
	if string(compacted[0].Extras["is_error"]) != "true" {
		t.Fatalf("is_error was lost: %v", compacted[0].Extras)
	}
}

func TestNewMicroCompactorValidation(t *testing.T) {
	if _, err := NewMicroCompactor(" ", 1); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("empty dir = %v, want invalid input", err)
	}
}
