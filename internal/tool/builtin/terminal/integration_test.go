//go:build !windows

package terminal_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"shelton/internal/env/local"
	"shelton/internal/policy/policytest"
	"shelton/internal/tool"
	"shelton/internal/tool/builtin/process"
	"shelton/internal/tool/builtin/terminal"
)

type integration struct {
	set       *tool.Set
	manager   *process.Manager
	workspace string
}

func newIntegration(t *testing.T) *integration {
	t.Helper()
	workspace := t.TempDir()
	environment, err := local.New(local.Options{
		WorkspaceRoot:  workspace,
		MaxOutputBytes: 256,
	})
	if err != nil {
		t.Fatalf("local.New: %v", err)
	}
	manager := process.NewManager(process.ManagerOptions{MaxProcesses: 8})
	registry := tool.NewRegistry(tool.Options{Policy: policytest.AllowAll()})
	if err := terminal.Register(registry, terminal.Options{
		Environment: environment,
		Processes:   manager,
	}); err != nil {
		t.Fatalf("register terminal: %v", err)
	}
	if err := process.Register(registry, process.Options{Processes: manager}); err != nil {
		t.Fatalf("register process: %v", err)
	}
	set, err := registry.Freeze(context.Background(), "cli")
	if err != nil {
		t.Fatalf("Freeze: %v", err)
	}
	t.Cleanup(func() {
		if err := manager.Close(context.Background()); err != nil {
			t.Errorf("manager.Close: %v", err)
		}
		if err := environment.Close(); err != nil {
			t.Errorf("environment.Close: %v", err)
		}
	})
	return &integration{set: set, manager: manager, workspace: workspace}
}

func (i *integration) call(t *testing.T, name, arguments string) tool.Result {
	t.Helper()
	result, err := i.set.Execute(context.Background(), tool.Call{
		ID:        "call-" + name,
		Name:      name,
		Arguments: json.RawMessage(arguments),
	})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return result
}

func TestTerminalForegroundThroughRegistry(t *testing.T) {
	harness := newIntegration(t)
	result := harness.call(t, "terminal", `{"command":"printf hello"}`)
	if result.IsError {
		t.Fatalf("result is an error: %s", result.Content)
	}
	if !strings.Contains(result.Content, `"exit_code":0`) ||
		!strings.Contains(result.Content, `"stdout":"hello"`) {
		t.Fatalf("content = %s", result.Content)
	}
}

func TestTerminalTimeoutKillsDescendantsThroughRegistry(t *testing.T) {
	harness := newIntegration(t)
	marker := filepath.Join(harness.workspace, "survived")
	command := fmt.Sprintf(`(sleep 0.5; printf alive > %q) & wait`, marker)
	arguments, err := json.Marshal(map[string]any{
		"command": command,
		"timeout": 0.1,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	result := harness.call(t, "terminal", string(arguments))
	if !result.IsError {
		t.Fatalf("timed out command should be an error result: %s", result.Content)
	}
	if !strings.Contains(result.Content, `"timed_out":true`) {
		t.Fatalf("content = %s", result.Content)
	}
	time.Sleep(700 * time.Millisecond)
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("descendant survived the timeout (stat error: %v)", err)
	}
}

func TestBackgroundProcessLifecycleThroughRegistry(t *testing.T) {
	harness := newIntegration(t)
	start := harness.call(t, "terminal", `{"command":"printf started; sleep 5","background":true}`)
	if start.IsError {
		t.Fatalf("background start failed: %s", start.Content)
	}
	var started struct {
		ProcessID string `json:"process_id"`
		PID       int    `json:"pid"`
	}
	if err := json.Unmarshal([]byte(start.Content), &started); err != nil {
		t.Fatalf("decode start: %v", err)
	}
	if started.ProcessID == "" || started.PID <= 0 {
		t.Fatalf("start payload = %+v", started)
	}

	deadline := time.Now().Add(2 * time.Second)
	var logContent string
	for time.Now().Before(deadline) {
		result := harness.call(t, "process", `{"action":"log","process_id":"`+started.ProcessID+`"}`)
		if result.IsError {
			t.Fatalf("log failed: %s", result.Content)
		}
		if strings.Contains(result.Content, "started") {
			logContent = result.Content
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if logContent == "" {
		t.Fatal("background output was never captured")
	}
	if !strings.Contains(logContent, `"running":true`) {
		t.Fatalf("background process should be running: %s", logContent)
	}

	kill := harness.call(t, "process", `{"action":"kill","process_id":"`+started.ProcessID+`"}`)
	if kill.IsError {
		t.Fatalf("kill failed: %s", kill.Content)
	}
	if !strings.Contains(kill.Content, `"running":false`) {
		t.Fatalf("killed process should not be running: %s", kill.Content)
	}

	list := harness.call(t, "process", `{"action":"list"}`)
	if list.IsError || !strings.Contains(list.Content, started.ProcessID) {
		t.Fatalf("list = %s", list.Content)
	}
}

func TestBackgroundWaitReturnsOutput(t *testing.T) {
	harness := newIntegration(t)
	start := harness.call(t, "terminal", `{"command":"printf done","background":true}`)
	if start.IsError {
		t.Fatalf("background start failed: %s", start.Content)
	}
	var started struct {
		ProcessID string `json:"process_id"`
	}
	if err := json.Unmarshal([]byte(start.Content), &started); err != nil {
		t.Fatalf("decode start: %v", err)
	}
	wait := harness.call(t, "process", `{"action":"wait","process_id":"`+started.ProcessID+`","timeout":2}`)
	if wait.IsError {
		t.Fatalf("wait failed: %s", wait.Content)
	}
	if !strings.Contains(wait.Content, `"exit_code":0`) ||
		!strings.Contains(wait.Content, `"stdout":"done"`) {
		t.Fatalf("wait content = %s", wait.Content)
	}
	if strings.Contains(wait.Content, `"wait_timed_out":true`) {
		t.Fatalf("wait unexpectedly timed out: %s", wait.Content)
	}
}

func TestBackgroundKillKillsDescendants(t *testing.T) {
	harness := newIntegration(t)
	marker := filepath.Join(harness.workspace, "survived-background")
	command := fmt.Sprintf(`(sleep 0.5; printf alive > %q) & wait`, marker)
	arguments, err := json.Marshal(map[string]any{
		"command":    command,
		"background": true,
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	start := harness.call(t, "terminal", string(arguments))
	if start.IsError {
		t.Fatalf("background start failed: %s", start.Content)
	}
	var started struct {
		ProcessID string `json:"process_id"`
	}
	if err := json.Unmarshal([]byte(start.Content), &started); err != nil {
		t.Fatalf("decode start: %v", err)
	}
	kill := harness.call(t, "process", `{"action":"kill","process_id":"`+started.ProcessID+`"}`)
	if kill.IsError {
		t.Fatalf("kill failed: %s", kill.Content)
	}
	time.Sleep(700 * time.Millisecond)
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("descendant survived kill (stat error: %v)", err)
	}
}
