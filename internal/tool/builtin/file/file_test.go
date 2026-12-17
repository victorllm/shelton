package file_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"shelton/internal/env/local"
	"shelton/internal/policy/policytest"
	"shelton/internal/tool"
	"shelton/internal/tool/builtin/file"
)

type harness struct {
	workspace   string
	registry    *tool.Registry
	set         *tool.Set
	environment *local.Local
}

func newHarness(t *testing.T, configure func(*file.Options)) *harness {
	t.Helper()
	workspace := t.TempDir()
	environment, err := local.New(local.Options{
		WorkspaceRoot:  workspace,
		ProtectedPaths: []string{"protected.txt", "private"},
	})
	if err != nil {
		t.Fatalf("local.New: %v", err)
	}
	t.Cleanup(func() {
		if err := environment.Close(); err != nil {
			t.Errorf("environment.Close: %v", err)
		}
	})
	options := file.Options{Environment: environment}
	if configure != nil {
		configure(&options)
	}
	registry := tool.NewRegistry(tool.Options{Policy: policytest.AllowAll()})
	if err := file.Register(registry, options); err != nil {
		t.Fatalf("file.Register: %v", err)
	}
	set, err := registry.Freeze(context.Background(), "core")
	if err != nil {
		t.Fatalf("Freeze: %v", err)
	}
	return &harness{workspace: workspace, registry: registry, set: set, environment: environment}
}

func (h *harness) write(t *testing.T, relative, content string) string {
	t.Helper()
	path := filepath.Join(h.workspace, filepath.FromSlash(relative))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir for %s: %v", relative, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", relative, err)
	}
	return path
}

func (h *harness) read(t *testing.T, relative string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(h.workspace, filepath.FromSlash(relative)))
	if err != nil {
		t.Fatalf("read %s: %v", relative, err)
	}
	return string(data)
}

func (h *harness) call(t *testing.T, name string, arguments any) tool.Result {
	t.Helper()
	var encoded []byte
	var err error
	switch value := arguments.(type) {
	case string:
		encoded = []byte(value)
	case json.RawMessage:
		encoded = value
	default:
		encoded, err = json.Marshal(value)
		if err != nil {
			t.Fatalf("marshal arguments: %v", err)
		}
	}
	result, err := h.set.Execute(context.Background(), tool.Call{
		ID:        "call-" + name,
		Name:      name,
		Arguments: encoded,
	})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return result
}

func requireSuccess(t *testing.T, result tool.Result, operation string) {
	t.Helper()
	if result.IsError {
		t.Fatalf("%s returned an error: %s", operation, result.Content)
	}
}

func requireCode(t *testing.T, result tool.Result, code string) {
	t.Helper()
	if !result.IsError {
		t.Fatalf("result is not an error: %s", result.Content)
	}
	var payload struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal([]byte(result.Content), &payload); err != nil {
		t.Fatalf("decode error payload %q: %v", result.Content, err)
	}
	if payload.Code != code {
		t.Fatalf("code = %s, want %s (content: %s)", payload.Code, code, result.Content)
	}
}

func decode[T any](t *testing.T, result tool.Result) T {
	t.Helper()
	var value T
	if err := json.Unmarshal([]byte(result.Content), &value); err != nil {
		t.Fatalf("decode result %q: %v", result.Content, err)
	}
	return value
}

func symlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symbolic links are unavailable: %v", err)
	}
}
