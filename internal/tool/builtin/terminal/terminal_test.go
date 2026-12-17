package terminal_test

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"strings"
	"sync"
	"testing"
	"time"

	"shelton/internal/env"
	"shelton/internal/model"
	"shelton/internal/policy"
	"shelton/internal/tool"
	"shelton/internal/tool/builtin/process"
	"shelton/internal/tool/builtin/terminal"
)

type fakeHandle struct {
	pid        int
	done       chan struct{}
	finishOnce sync.Once
	exitCode   int
}

func newFakeHandle(pid int) *fakeHandle {
	return &fakeHandle{pid: pid, done: make(chan struct{}), exitCode: -1}
}

func (h *fakeHandle) PID() int                  { return h.pid }
func (h *fakeHandle) Done() <-chan struct{}     { return h.done }
func (h *fakeHandle) ExitCode() int             { return h.exitCode }
func (h *fakeHandle) Output() env.ProcessOutput { return env.ProcessOutput{} }

func (h *fakeHandle) Kill() error {
	h.finishOnce.Do(func() { close(h.done) })
	return nil
}

type unsupportedFiles struct{}

func (unsupportedFiles) ReadFile(context.Context, string, int64, int64) ([]byte, error) {
	return nil, errors.New("file operations are not implemented")
}

func (unsupportedFiles) WriteFile(context.Context, string, []byte, fs.FileMode) error {
	return errors.New("file operations are not implemented")
}

func (unsupportedFiles) Stat(context.Context, string) (env.FileInfo, error) {
	return env.FileInfo{}, errors.New("file operations are not implemented")
}

func (unsupportedFiles) Glob(context.Context, string) ([]string, error) {
	return nil, errors.New("file operations are not implemented")
}

func (unsupportedFiles) Grep(context.Context, string, string, env.GrepOptions) ([]env.Match, error) {
	return nil, errors.New("file operations are not implemented")
}

type fakeEnvironment struct {
	unsupportedFiles
	mu         sync.Mutex
	execResult env.ExecResult
	execErr    error
	execSpec   env.ExecSpec
	startErr   error
	handle     *fakeHandle
	startSpec  env.ExecSpec
}

func (f *fakeEnvironment) Exec(_ context.Context, spec env.ExecSpec) (env.ExecResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.execSpec = spec
	return f.execResult, f.execErr
}

func (f *fakeEnvironment) Start(_ context.Context, spec env.ExecSpec) (env.ProcessHandle, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.startSpec = spec
	if f.startErr != nil {
		return nil, f.startErr
	}
	if f.handle == nil {
		f.handle = newFakeHandle(123)
	}
	return f.handle, nil
}

func (f *fakeEnvironment) Close() error { return nil }

func (f *fakeEnvironment) lastExecSpec() env.ExecSpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.execSpec
}

func (f *fakeEnvironment) lastStartSpec() env.ExecSpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.startSpec
}

func newTestTool(t *testing.T, options terminal.Options) *terminal.Tool {
	t.Helper()
	instance, err := terminal.New(options)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return instance
}

func execute(t *testing.T, instance *terminal.Tool, ctx context.Context, arguments string) (tool.Result, error) {
	t.Helper()
	if ctx != nil {
		// Unit tests that exercise execution behavior bypass only the
		// authorization gate; execution-time hard-blacklist defense still runs.
		ctx = policy.WithEvaluated(ctx)
	}
	return instance.Execute(ctx, tool.Call{
		ID:        "call-1",
		Name:      "terminal",
		Arguments: json.RawMessage(arguments),
	})
}

func mustExecute(t *testing.T, instance *terminal.Tool, arguments string) tool.Result {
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

func TestNewRequiresEnvironment(t *testing.T) {
	if _, err := terminal.New(terminal.Options{}); err == nil {
		t.Fatal("New without an environment should fail")
	}
	registry := tool.NewRegistry(tool.Options{})
	if err := terminal.Register(registry, terminal.Options{}); err == nil {
		t.Fatal("Register without an environment should fail")
	}
}

func TestForegroundResult(t *testing.T) {
	environment := &fakeEnvironment{execResult: env.ExecResult{
		ExitCode: 0,
		Stdout:   "hello",
		Stderr:   "warning",
		Duration: 1500 * time.Millisecond,
	}}
	instance := newTestTool(t, terminal.Options{Environment: environment})
	result := mustExecute(t, instance, `{"command":"  echo hello  ","cwd":"/tmp"}`)
	if result.IsError {
		t.Fatalf("result is an error: %s", result.Content)
	}
	spec := environment.lastExecSpec()
	if spec.Command != "echo hello" {
		t.Fatalf("command = %q", spec.Command)
	}
	if spec.Cwd != "/tmp" {
		t.Fatalf("cwd = %q", spec.Cwd)
	}
	if spec.Timeout != 120*time.Second {
		t.Fatalf("timeout = %v, want default", spec.Timeout)
	}
	var payload struct {
		ExitCode   int    `json:"exit_code"`
		Stdout     string `json:"stdout"`
		Stderr     string `json:"stderr"`
		DurationMS int64  `json:"duration_ms"`
		TimedOut   bool   `json:"timed_out"`
		Truncated  bool   `json:"truncated"`
	}
	if err := json.Unmarshal([]byte(result.Content), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if payload.ExitCode != 0 || payload.Stdout != "hello" || payload.Stderr != "warning" {
		t.Fatalf("payload = %+v", payload)
	}
	if payload.DurationMS != 1500 {
		t.Fatalf("duration_ms = %d, want 1500", payload.DurationMS)
	}
	if payload.TimedOut || payload.Truncated {
		t.Fatalf("flags = %+v", payload)
	}
}

func TestForegroundNonZeroExitIsNotToolError(t *testing.T) {
	environment := &fakeEnvironment{execResult: env.ExecResult{ExitCode: 3, Stderr: "bad"}}
	instance := newTestTool(t, terminal.Options{Environment: environment})
	result := mustExecute(t, instance, `{"command":"false"}`)
	if result.IsError {
		t.Fatalf("non-zero exit should not set IsError: %s", result.Content)
	}
	if !strings.Contains(result.Content, `"exit_code":3`) {
		t.Fatalf("content = %s", result.Content)
	}
}

func TestForegroundTimeoutResult(t *testing.T) {
	environment := &fakeEnvironment{execResult: env.ExecResult{ExitCode: -1, TimedOut: true}}
	instance := newTestTool(t, terminal.Options{Environment: environment})
	result, err := execute(t, instance, context.Background(), `{"command":"sleep 10"}`)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !result.IsError {
		t.Fatal("a timed out command should be marked as an error result")
	}
	if !strings.Contains(result.Content, `"timed_out":true`) {
		t.Fatalf("content = %s", result.Content)
	}
}

func TestForegroundTimeoutArguments(t *testing.T) {
	cases := []struct {
		name      string
		options   terminal.Options
		arguments string
		want      time.Duration
	}{
		{name: "default", arguments: `{"command":"true"}`, want: 120 * time.Second},
		{name: "explicit", arguments: `{"command":"true","timeout":2.5}`, want: 2500 * time.Millisecond},
		{name: "custom default", options: terminal.Options{DefaultTimeout: 5 * time.Second, MaxTimeout: 10 * time.Second}, arguments: `{"command":"true"}`, want: 5 * time.Second},
		{name: "custom maximum", options: terminal.Options{DefaultTimeout: 5 * time.Second, MaxTimeout: 10 * time.Second}, arguments: `{"command":"true","timeout":10}`, want: 10 * time.Second},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			environment := &fakeEnvironment{}
			testCase.options.Environment = environment
			instance := newTestTool(t, testCase.options)
			mustExecute(t, instance, testCase.arguments)
			if spec := environment.lastExecSpec(); spec.Timeout != testCase.want {
				t.Fatalf("timeout = %v, want %v", spec.Timeout, testCase.want)
			}
		})
	}

	invalid := []string{
		`{"command":"true","timeout":0}`,
		`{"command":"true","timeout":-1}`,
		`{"command":"true","timeout":601}`,
	}
	instance := newTestTool(t, terminal.Options{Environment: &fakeEnvironment{}})
	for _, arguments := range invalid {
		_, err := execute(t, instance, context.Background(), arguments)
		requireToolError(t, err, tool.CodeInvalidArguments)
	}
}

func TestForegroundEmptyCommand(t *testing.T) {
	instance := newTestTool(t, terminal.Options{Environment: &fakeEnvironment{}})
	_, err := execute(t, instance, context.Background(), `{"command":"   "}`)
	requireToolError(t, err, tool.CodeInvalidArguments)
}

func TestBackgroundReturnsProcessID(t *testing.T) {
	environment := &fakeEnvironment{}
	manager := process.NewManager(process.ManagerOptions{})
	t.Cleanup(func() { _ = manager.Close(context.Background()) })
	instance := newTestTool(t, terminal.Options{Environment: environment, Processes: manager})
	result := mustExecute(t, instance, `{"command":"sleep 10","cwd":"work","background":true}`)
	if result.IsError {
		t.Fatalf("result is an error: %s", result.Content)
	}
	var payload struct {
		ProcessID string `json:"process_id"`
		PID       int    `json:"pid"`
		Command   string `json:"command"`
		Running   bool   `json:"running"`
	}
	if err := json.Unmarshal([]byte(result.Content), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if payload.ProcessID != "proc-1" {
		t.Fatalf("process_id = %q", payload.ProcessID)
	}
	if payload.PID != 123 {
		t.Fatalf("pid = %d, want 123", payload.PID)
	}
	if payload.Command != "sleep 10" {
		t.Fatalf("command = %q", payload.Command)
	}
	if !payload.Running {
		t.Fatal("background process should be running")
	}
	spec := environment.lastStartSpec()
	if spec.Command != "sleep 10" || spec.Cwd != "work" {
		t.Fatalf("start spec = %+v", spec)
	}
	if spec.Timeout != 0 {
		t.Fatalf("background timeout = %v, want 0", spec.Timeout)
	}
}

func TestBackgroundRequiresManager(t *testing.T) {
	instance := newTestTool(t, terminal.Options{Environment: &fakeEnvironment{}})
	_, err := execute(t, instance, context.Background(), `{"command":"sleep 10","background":true}`)
	requireToolError(t, err, tool.CodeToolError)
}

func TestBackgroundRejectsTimeout(t *testing.T) {
	environment := &fakeEnvironment{}
	manager := process.NewManager(process.ManagerOptions{})
	t.Cleanup(func() { _ = manager.Close(context.Background()) })
	instance := newTestTool(t, terminal.Options{Environment: environment, Processes: manager})
	_, err := execute(t, instance, context.Background(), `{"command":"sleep 10","background":true,"timeout":5}`)
	requireToolError(t, err, tool.CodeInvalidArguments)
}

func TestEnvironmentErrorMapping(t *testing.T) {
	canceled := context.Canceled
	cases := []struct {
		name    string
		execErr error
		check   func(t *testing.T, err error)
	}{
		{
			name:    "context",
			execErr: canceled,
			check: func(t *testing.T, err error) {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("error = %v, want canceled", err)
				}
			},
		},
		{
			name:    "invalid input",
			execErr: model.NewError(model.CodeInvalidInput, "test", "bad cwd"),
			check: func(t *testing.T, err error) {
				requireToolError(t, err, tool.CodeInvalidArguments)
			},
		},
		{
			name:    "generic",
			execErr: errors.New("boom"),
			check: func(t *testing.T, err error) {
				requireToolError(t, err, tool.CodeToolError)
			},
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			environment := &fakeEnvironment{execErr: testCase.execErr}
			instance := newTestTool(t, terminal.Options{Environment: environment})
			_, err := execute(t, instance, context.Background(), `{"command":"true"}`)
			testCase.check(t, err)
		})
	}
}

func TestInvalidArguments(t *testing.T) {
	instance := newTestTool(t, terminal.Options{Environment: &fakeEnvironment{}})
	if _, err := execute(t, instance, nil, `{"command":"true"}`); !isToolCode(err, tool.CodeInvalidArguments) {
		t.Fatalf("nil context error = %v", err)
	}
	if _, err := execute(t, instance, context.Background(), `{`); !isToolCode(err, tool.CodeInvalidArguments) {
		t.Fatalf("invalid JSON error = %v", err)
	}
}

func TestRegisterAndFreezeValidatesSchema(t *testing.T) {
	environment := &fakeEnvironment{execResult: env.ExecResult{Stdout: "ok"}}
	registry := tool.NewRegistry(tool.Options{})
	if err := terminal.Register(registry, terminal.Options{Environment: environment}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	set, err := registry.Freeze(context.Background(), "core")
	if err != nil {
		t.Fatalf("Freeze: %v", err)
	}
	call := func(id, arguments string) tool.Result {
		t.Helper()
		result, err := set.Execute(context.Background(), tool.Call{
			ID:        id,
			Name:      "terminal",
			Arguments: json.RawMessage(arguments),
		})
		if err != nil {
			t.Fatalf("Execute %s: %v", id, err)
		}
		return result
	}

	result := call("call-1", `{"command":"true"}`)
	if result.IsError {
		t.Fatalf("valid call failed: %s", result.Content)
	}
	if !strings.Contains(result.Content, `"stdout":"ok"`) {
		t.Fatalf("content = %s", result.Content)
	}

	for id, arguments := range map[string]string{
		"missing": `{}`,
		"unknown": `{"command":"true","extra":1}`,
		"zero":    `{"command":"true","timeout":0}`,
	} {
		result := call("invalid-"+id, arguments)
		if !result.IsError || !strings.Contains(result.Content, string(tool.CodeInvalidArguments)) {
			t.Fatalf("invalid call %s result = %+v", id, result)
		}
	}
}

func isToolCode(err error, code tool.ErrorCode) bool {
	var toolError *tool.Error
	return errors.As(err, &toolError) && toolError.Code == code
}

func TestTimeoutLimitsMatchSchema(t *testing.T) {
	environment := &fakeEnvironment{}
	instance, err := terminal.New(terminal.Options{
		Environment: environment,
		MaxTimeout:  700 * time.Second,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	for _, arguments := range []string{
		`{"command":"true","timeout":601}`,
		`{"command":"true","timeout":1e-12}`,
	} {
		_, err := execute(t, instance, context.Background(), arguments)
		requireToolError(t, err, tool.CodeInvalidArguments)
	}
}

func TestBackgroundAfterManagerClose(t *testing.T) {
	environment := &fakeEnvironment{}
	manager := process.NewManager(process.ManagerOptions{})
	if err := manager.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	instance := newTestTool(t, terminal.Options{Environment: environment, Processes: manager})
	_, err := execute(t, instance, context.Background(), `{"command":"sleep 10","background":true}`)
	requireToolError(t, err, tool.CodeToolError)
}
