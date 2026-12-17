package process

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"shelton/internal/env"
	"shelton/internal/policy/policytest"
	"shelton/internal/tool"
)

func newTestProcessTool(t *testing.T, maxProcesses int) (*Tool, *Manager, *fakeEnvironment) {
	t.Helper()
	environment := &fakeEnvironment{}
	manager := NewManager(ManagerOptions{MaxProcesses: maxProcesses})
	instance, err := New(Options{Processes: manager})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = manager.Close(context.Background()) })
	return instance, manager, environment
}

func execute(t *testing.T, instance *Tool, ctx context.Context, arguments string) (tool.Result, error) {
	t.Helper()
	return instance.Execute(ctx, tool.Call{
		ID:        "call-1",
		Name:      "process",
		Arguments: json.RawMessage(arguments),
	})
}

func decodeResult[T any](t *testing.T, result tool.Result) T {
	t.Helper()
	var value T
	if err := json.Unmarshal([]byte(result.Content), &value); err != nil {
		t.Fatalf("decode result %q: %v", result.Content, err)
	}
	return value
}

func requireToolError(t *testing.T, err error, code tool.ErrorCode) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected tool error %s", code)
	}
	var toolError *tool.Error
	if !errors.As(err, &toolError) {
		t.Fatalf("error = %T %v, want *tool.Error", err, err)
	}
	if toolError.Code != code {
		t.Fatalf("code = %s, want %s (message: %s)", toolError.Code, code, toolError.Message)
	}
}

func TestNewRequiresManager(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Fatal("New without a manager should fail")
	}
	registry := tool.NewRegistry(tool.Options{Policy: policytest.AllowAll()})
	if err := Register(registry, Options{}); err == nil {
		t.Fatal("Register without a manager should fail")
	}
}

func TestListEmpty(t *testing.T) {
	instance, _, _ := newTestProcessTool(t, 0)
	result, err := execute(t, instance, context.Background(), `{"action":"list"}`)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if result.IsError {
		t.Fatalf("result is an error: %s", result.Content)
	}
	if result.Content != `{"processes":[]}` {
		t.Fatalf("content = %s", result.Content)
	}
}

func TestPollLogKillLifecycle(t *testing.T) {
	instance, manager, environment := newTestProcessTool(t, 0)
	handle := newFakeHandle(777)
	handle.output = env.ProcessOutput{Stdout: "stdout", Stderr: "stderr", Truncated: true}
	environment.pending = []*fakeHandle{handle}
	status, err := manager.Start(context.Background(), environment, env.ExecSpec{Command: "sleep 10"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	polled := decodeResult[singlePayload](t, mustExecute(t, instance, `{"action":"poll","process_id":"`+status.ID+`"}`))
	if !polled.Process.Running {
		t.Fatal("polled process should be running")
	}
	if polled.Process.Stdout != "" || polled.Process.Stderr != "" {
		t.Fatalf("poll should omit output: %+v", polled.Process)
	}
	if polled.Process.ExitCode != nil {
		t.Fatalf("running process should omit exit code: %+v", polled.Process)
	}

	logged := decodeResult[singlePayload](t, mustExecute(t, instance, `{"action":"log","process_id":"`+status.ID+`"}`))
	if logged.Process.Stdout != "stdout" || logged.Process.Stderr != "stderr" || !logged.Process.Truncated {
		t.Fatalf("log status = %+v", logged.Process)
	}

	killed := decodeResult[singlePayload](t, mustExecute(t, instance, `{"action":"kill","process_id":"`+status.ID+`"}`))
	if killed.Process.Running {
		t.Fatal("killed process should not be running")
	}
	if killed.Process.ExitCode == nil || *killed.Process.ExitCode != -1 {
		t.Fatalf("exit code = %v, want -1", killed.Process.ExitCode)
	}

	listed := decodeResult[listPayload](t, mustExecute(t, instance, `{"action":"list"}`))
	if len(listed.Processes) != 1 {
		t.Fatalf("processes = %d, want 1", len(listed.Processes))
	}
	if listed.Processes[0].Stdout != "" {
		t.Fatalf("list should omit output: %+v", listed.Processes[0])
	}
}

func TestWaitCompletes(t *testing.T) {
	instance, manager, environment := newTestProcessTool(t, 0)
	handle := newFakeHandle(888)
	handle.output = env.ProcessOutput{Stdout: "done"}
	environment.pending = []*fakeHandle{handle}
	status, err := manager.Start(context.Background(), environment, env.ExecSpec{Command: "job"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	go func() {
		time.Sleep(10 * time.Millisecond)
		handle.finish(0)
	}()
	payload := decodeResult[waitPayload](t, mustExecute(t, instance,
		`{"action":"wait","process_id":"`+status.ID+`","timeout":2}`))
	if payload.WaitTimedOut {
		t.Fatal("wait should not have timed out")
	}
	if payload.Process.Running {
		t.Fatal("process should be finished")
	}
	if payload.Process.ExitCode == nil || *payload.Process.ExitCode != 0 {
		t.Fatalf("exit code = %v, want 0", payload.Process.ExitCode)
	}
	if payload.Process.Stdout != "done" {
		t.Fatalf("stdout = %q", payload.Process.Stdout)
	}
}

func TestWaitTimesOut(t *testing.T) {
	instance, manager, environment := newTestProcessTool(t, 0)
	environment.pending = []*fakeHandle{newFakeHandle(999)}
	status, err := manager.Start(context.Background(), environment, env.ExecSpec{Command: "sleep 10"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	payload := decodeResult[waitPayload](t, mustExecute(t, instance,
		`{"action":"wait","process_id":"`+status.ID+`","timeout":0.02}`))
	if !payload.WaitTimedOut {
		t.Fatal("wait should have timed out")
	}
	if !payload.Process.Running {
		t.Fatal("process should still be running")
	}
	if payload.Process.Stdout != "" {
		t.Fatalf("timed out wait should omit output: %+v", payload.Process)
	}
}

func TestProcessToolErrors(t *testing.T) {
	instance, _, _ := newTestProcessTool(t, 0)
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	cases := []struct {
		name      string
		ctx       context.Context
		arguments string
		code      tool.ErrorCode
	}{
		{name: "invalid json", ctx: context.Background(), arguments: `{`, code: tool.CodeInvalidArguments},
		{name: "unknown action", ctx: context.Background(), arguments: `{"action":"explode"}`, code: tool.CodeInvalidArguments},
		{name: "missing process id", ctx: context.Background(), arguments: `{"action":"poll"}`, code: tool.CodeInvalidArguments},
		{name: "unknown process", ctx: context.Background(), arguments: `{"action":"poll","process_id":"proc-404"}`, code: "PROCESS_NOT_FOUND"},
		{name: "zero timeout", ctx: context.Background(), arguments: `{"action":"wait","process_id":"proc-1","timeout":0}`, code: tool.CodeInvalidArguments},
		{name: "negative timeout", ctx: context.Background(), arguments: `{"action":"wait","process_id":"proc-1","timeout":-1}`, code: tool.CodeInvalidArguments},
		{name: "timeout too large", ctx: context.Background(), arguments: `{"action":"wait","process_id":"proc-1","timeout":301}`, code: tool.CodeInvalidArguments},
		{name: "nil context", ctx: nil, arguments: `{"action":"list"}`, code: tool.CodeInvalidArguments},
		{name: "canceled context", ctx: canceled, arguments: `{"action":"list"}`, code: tool.CodeInvalidArguments},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			_, err := execute(t, instance, testCase.ctx, testCase.arguments)
			if testCase.name == "canceled context" {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("error = %v, want canceled", err)
				}
				return
			}
			requireToolError(t, err, testCase.code)
		})
	}
}

func TestWaitParentCancellation(t *testing.T) {
	instance, manager, environment := newTestProcessTool(t, 0)
	environment.pending = []*fakeHandle{newFakeHandle(1234)}
	status, err := manager.Start(context.Background(), environment, env.ExecSpec{Command: "sleep 10"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err = execute(t, instance, ctx, `{"action":"wait","process_id":"`+status.ID+`","timeout":10}`)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want deadline exceeded", err)
	}
}

func TestWaitTimeoutAboveConfiguredMaximum(t *testing.T) {
	environment := &fakeEnvironment{}
	manager := NewManager(ManagerOptions{})
	t.Cleanup(func() { _ = manager.Close(context.Background()) })
	instance, err := New(Options{Processes: manager, DefaultWait: time.Second, MaxWait: 2 * time.Second})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	environment.pending = []*fakeHandle{newFakeHandle(1)}
	status, err := manager.Start(context.Background(), environment, env.ExecSpec{Command: "sleep 10"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	_, err = execute(t, instance, ctx, `{"action":"wait","process_id":"`+status.ID+`","timeout":3}`)
	requireToolError(t, err, tool.CodeInvalidArguments)
}

func TestRegisterAndFreeze(t *testing.T) {
	manager := NewManager(ManagerOptions{})
	t.Cleanup(func() { _ = manager.Close(context.Background()) })
	registry := tool.NewRegistry(tool.Options{Policy: policytest.AllowAll()})
	if err := Register(registry, Options{Processes: manager}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	set, err := registry.Freeze(context.Background(), "cli")
	if err != nil {
		t.Fatalf("Freeze: %v", err)
	}
	result, err := set.Execute(context.Background(), tool.Call{
		ID:        "call-1",
		Name:      "process",
		Arguments: json.RawMessage(`{"action":"list"}`),
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if result.IsError {
		t.Fatalf("result is an error: %s", result.Content)
	}
	if !strings.Contains(result.Content, `"processes"`) {
		t.Fatalf("content = %s", result.Content)
	}

	result, err = set.Execute(context.Background(), tool.Call{
		ID:        "call-2",
		Name:      "process",
		Arguments: json.RawMessage(`{"action":"list","unknown":true}`),
	})
	if err != nil {
		t.Fatalf("Execute invalid: %v", err)
	}
	if !result.IsError || !strings.Contains(result.Content, string(tool.CodeInvalidArguments)) {
		t.Fatalf("invalid result = %+v", result)
	}
}

func mustExecute(t *testing.T, instance *Tool, arguments string) tool.Result {
	t.Helper()
	result, err := execute(t, instance, context.Background(), arguments)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if result.IsError {
		t.Fatalf("result is an error: %s", result.Content)
	}
	return result
}

func TestWaitTimeoutLimitsMatchSchema(t *testing.T) {
	manager := NewManager(ManagerOptions{})
	t.Cleanup(func() { _ = manager.Close(context.Background()) })
	instance, err := New(Options{Processes: manager, MaxWait: 700 * time.Second})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for _, arguments := range []string{
		`{"action":"wait","process_id":"proc-1","timeout":601}`,
		`{"action":"wait","process_id":"proc-1","timeout":1e-12}`,
	} {
		_, err := execute(t, instance, context.Background(), arguments)
		requireToolError(t, err, tool.CodeInvalidArguments)
	}
}

func TestProcessToolRejectsCrossSessionAccess(t *testing.T) {
	manager := NewManager(ManagerOptions{RequireOwner: true, MaxProcesses: 2})
	t.Cleanup(func() { _ = manager.Close(context.Background()) })
	environment := &fakeEnvironment{pending: []*fakeHandle{newFakeHandle(4242)}}
	sessionA := tool.WithSession(context.Background(), "session-a")
	status, err := manager.Start(sessionA, environment, env.ExecSpec{Command: "sleep 10"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	registry := tool.NewRegistry(tool.Options{Policy: policytest.AllowAll()})
	if err := Register(registry, Options{Processes: manager}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	set, err := registry.Freeze(context.Background(), "cli")
	if err != nil {
		t.Fatalf("Freeze: %v", err)
	}
	sessionB := tool.WithSession(context.Background(), "session-b")
	result, err := set.Execute(sessionB, tool.Call{
		ID: "call-cross", Name: "process",
		Arguments: json.RawMessage(`{"action":"kill","process_id":"` + status.ID + `"}`),
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !result.IsError || !strings.Contains(result.Content, "PROCESS_NOT_FOUND") {
		t.Fatalf("cross-session kill = %s, want PROCESS_NOT_FOUND", result.Content)
	}
	allowed, err := set.Execute(sessionA, tool.Call{
		ID: "call-owner", Name: "process",
		Arguments: json.RawMessage(`{"action":"poll","process_id":"` + status.ID + `"}`),
	})
	if err != nil || allowed.IsError {
		t.Fatalf("owner poll = %+v err=%v", allowed, err)
	}
}
