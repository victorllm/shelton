package tool_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"shelton/internal/tool"
)

func artifactRegistry(t *testing.T, root string, maxRunes int, output string) (*tool.Registry, tool.Call) {
	t.Helper()
	probe := &fakeTool{
		name:        "probe",
		description: "probe tool",
		toolset:     "agent",
		schema:      emptyObjectSchema,
		execute: func(context.Context, tool.Call) (tool.Result, error) {
			return tool.Result{Content: output}, nil
		},
	}
	registry := newRegistry(tool.Options{
		ArtifactsDir:   root,
		MaxResultRunes: maxRunes,
	})
	registerAll(t, registry, probe)
	return registry, tool.Call{ID: "call-1", Name: "probe", Arguments: json.RawMessage(`{}`)}
}

func TestExecuteSpillsOversizedResultToScopedArtifact(t *testing.T) {
	root := filepath.Join(t.TempDir(), "artifacts")
	output := "HEAD-" + strings.Repeat("x", 4_000) + "-TAIL"
	registry, call := artifactRegistry(t, root, 1_000, output)
	call.ID = "../../escape call"
	ctx := tool.WithResultScope(context.Background(), "../../conversation", "../turn")

	result, err := registry.Execute(ctx, call)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if result.IsError {
		t.Fatalf("result = %#v", result)
	}
	if result.CallID != call.ID || result.Name != "probe" {
		t.Fatalf("result identity = %q/%q", result.CallID, result.Name)
	}
	if utf8.RuneCountInString(result.Content) > 1_000 {
		t.Fatalf("inline result is %d runes, want <= 1000", utf8.RuneCountInString(result.Content))
	}
	if !strings.HasPrefix(result.Content, "HEAD-") || !strings.HasSuffix(result.Content, "-TAIL") {
		t.Fatalf("preview is missing head/tail: %q", result.Content)
	}
	if !strings.Contains(result.Content, "full output saved to artifact") {
		t.Fatalf("preview is missing the artifact marker: %q", result.Content)
	}
	if len(result.Artifacts) != 1 {
		t.Fatalf("artifacts = %v", result.Artifacts)
	}
	path := result.Artifacts[0]
	absRoot, err := filepath.Abs(root)
	if err != nil {
		t.Fatalf("abs root: %v", err)
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		t.Fatalf("abs path: %v", err)
	}
	rel, err := filepath.Rel(absRoot, absPath)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		t.Fatalf("artifact path %q escapes root %q (rel=%q, err=%v)", absPath, absRoot, rel, err)
	}
	stored, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read artifact: %v", err)
	}
	if string(stored) != output {
		t.Fatalf("artifact content = %d bytes, want %d", len(stored), len(output))
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat artifact: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("artifact mode = %o, want 600", info.Mode().Perm())
	}
}

func TestExecuteLeavesSmallResultsInline(t *testing.T) {
	root := filepath.Join(t.TempDir(), "artifacts")
	registry, call := artifactRegistry(t, root, 1_000, `{"ok":true}`)

	result, err := registry.Execute(context.Background(), call)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if result.Content != `{"ok":true}` || len(result.Artifacts) != 0 {
		t.Fatalf("result = %#v", result)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("artifact root was created for a small result: %v", err)
	}
}

func TestExecuteTruncatesWhenArtifactWriteFails(t *testing.T) {
	rootFile := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(rootFile, []byte("x"), 0o600); err != nil {
		t.Fatalf("prepare artifact root file: %v", err)
	}
	output := strings.Repeat("y", 500)
	registry, call := artifactRegistry(t, rootFile, 100, output)

	result, err := registry.Execute(context.Background(), call)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if result.IsError {
		t.Fatalf("result = %#v, want a successful truncated result", result)
	}
	if len(result.Artifacts) != 0 {
		t.Fatalf("artifacts = %v, want none", result.Artifacts)
	}
	if utf8.RuneCountInString(result.Content) > 100 {
		t.Fatalf("fallback content is %d runes, want <= 100", utf8.RuneCountInString(result.Content))
	}
}

func TestExecuteRedactsSecretsInResults(t *testing.T) {
	secret := "sk-or-v1-abcdefghijklmnopqrstuvwxyz0123456789"
	registry, call := artifactRegistry(t, "", 0, `{"api_key":"`+secret+`"}`)

	result, err := registry.Execute(context.Background(), call)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if strings.Contains(result.Content, secret) {
		t.Fatalf("result leaked a secret: %q", result.Content)
	}
	if !strings.Contains(result.Content, "REDACTED") {
		t.Fatalf("result = %q, want a redaction marker", result.Content)
	}
}

func TestExecuteStructuresEmptyErrorResults(t *testing.T) {
	probe := &fakeTool{
		name:        "probe",
		description: "probe tool",
		toolset:     "agent",
		schema:      emptyObjectSchema,
		execute: func(context.Context, tool.Call) (tool.Result, error) {
			return tool.Result{IsError: true}, nil
		},
	}
	registry := newRegistry(tool.Options{})
	registerAll(t, registry, probe)
	result, err := registry.Execute(context.Background(),
		tool.Call{ID: "call-1", Name: "probe", Arguments: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if !result.IsError {
		t.Fatalf("result = %#v, want an error result", result)
	}
	var payload struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	if err := json.Unmarshal([]byte(result.Content), &payload); err != nil {
		t.Fatalf("result content is not JSON: %q", result.Content)
	}
	if payload.Error == "" || payload.Code == "" {
		t.Fatalf("payload = %#v", payload)
	}
}
