package terminal_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"shelton/internal/approval"
	"shelton/internal/env"
	"shelton/internal/policy"
	"shelton/internal/tool"
	"shelton/internal/tool/builtin/process"
	"shelton/internal/tool/builtin/terminal"
)

type execution struct {
	result tool.Result
	err    error
}

func newApprovalService(t *testing.T, timeout time.Duration, audit approval.AuditSink) *approval.Service {
	t.Helper()
	service, err := approval.New(approval.Options{
		Timeout: timeout, Audit: audit,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("approval.New: %v", err)
	}
	return service
}

func terminalPolicyEngine(service *approval.Service, mode string) *policy.Engine {
	var decider policy.ApprovalDecider
	if service != nil {
		decider = service
	}
	return policy.NewEngine(policy.EngineConfig{
		Evaluators: []policy.RuleEvaluator{
			policy.ShellRiskEvaluator{},
			policy.ApprovalPolicyEvaluator{Mode: mode},
		},
		Approvals: decider,
	})
}

func executeThroughPolicy(t *testing.T, instance *terminal.Tool, backend policy.BackendCapabilities,
	engine *policy.Engine, ctx context.Context, arguments string,
) <-chan execution {
	t.Helper()
	registry := tool.NewRegistry(tool.Options{
		Policy: engine, Backend: backend, Workspace: "/workspace",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err := registry.Register(instance); err != nil {
		t.Fatalf("Register: %v", err)
	}
	set, err := registry.Freeze(context.Background(), "core")
	if err != nil {
		t.Fatalf("Freeze: %v", err)
	}
	results := make(chan execution, 1)
	go func() {
		result, err := set.Execute(ctx, tool.Call{
			ID: "call-approval", Name: "terminal", Arguments: []byte(arguments),
		})
		results <- execution{result: result, err: err}
	}()
	return results
}

func waitExecution(t *testing.T, results <-chan execution) execution {
	t.Helper()
	select {
	case result := <-results:
		return result
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for terminal execution")
		return execution{}
	}
}

func waitForApproval(t *testing.T, service *approval.Service) approval.Request {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		pending := service.Pending()
		if len(pending) == 1 {
			return pending[0]
		}
		if len(pending) > 1 {
			t.Fatalf("unexpected multiple pending approvals: %v", pending)
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("terminal did not request approval")
	return approval.Request{}
}

func TestTerminalHardBlacklistBlocksInExecutionDefense(t *testing.T) {
	for _, container := range []bool{false, true} {
		container := container
		t.Run(map[bool]string{false: "host", true: "container"}[container], func(t *testing.T) {
			environment := &fakeEnvironment{}
			instance := newTestTool(t, terminal.Options{
				Environment:      environment,
				ContainerBackend: container,
			})
			_, err := execute(t, instance, context.Background(), `{"command":"rm -rf /"}`)
			requireToolError(t, err, tool.CodeCommandBlocked)
			if spec := environment.lastExecSpec(); spec.Command != "" {
				t.Fatalf("blocked command executed: %+v", spec)
			}
		})
	}
}

func TestTerminalHardBlacklistBlocksThroughPolicyUnderOffMode(t *testing.T) {
	environment := &fakeEnvironment{}
	instance := newTestTool(t, terminal.Options{Environment: environment})
	engine := terminalPolicyEngine(nil, "off")
	result := waitExecution(t, executeThroughPolicy(t, instance, policy.HostBackend(), engine,
		context.Background(), `{"command":"rm -rf /"}`))
	if result.err != nil {
		t.Fatalf("Execute: %v", result.err)
	}
	requireToolError(t, toolResultError(t, result.result), tool.CodeCommandBlocked)
	if spec := environment.lastExecSpec(); spec.Command != "" {
		t.Fatalf("blocked command executed: %+v", spec)
	}
}

func TestTerminalBackgroundHardBlacklistDoesNotStart(t *testing.T) {
	manager := process.NewManager(process.ManagerOptions{MaxProcesses: 2})
	t.Cleanup(func() {
		if err := manager.Close(context.Background()); err != nil {
			t.Errorf("manager.Close: %v", err)
		}
	})
	environment := &fakeEnvironment{}
	instance := newTestTool(t, terminal.Options{Environment: environment, Processes: manager})
	engine := terminalPolicyEngine(nil, "off")
	result := waitExecution(t, executeThroughPolicy(t, instance, policy.HostBackend(), engine,
		context.Background(), `{"command":"rm -rf /","background":true}`))
	if result.err != nil {
		t.Fatalf("Execute: %v", result.err)
	}
	requireToolError(t, toolResultError(t, result.result), tool.CodeCommandBlocked)
	if spec := environment.lastStartSpec(); spec.Command != "" {
		t.Fatalf("blocked background command started: %+v", spec)
	}
}

func TestTerminalDangerousWithoutApprovalServiceFailsClosed(t *testing.T) {
	environment := &fakeEnvironment{}
	instance := newTestTool(t, terminal.Options{Environment: environment})
	engine := terminalPolicyEngine(nil, "")
	result := waitExecution(t, executeThroughPolicy(t, instance, policy.HostBackend(), engine,
		context.Background(), `{"command":"chmod 777 file"}`))
	if result.err != nil {
		t.Fatalf("Execute: %v", result.err)
	}
	requireToolError(t, toolResultError(t, result.result), tool.CodeApprovalRequired)
	if spec := environment.lastExecSpec(); spec.Command != "" {
		t.Fatalf("unapproved command executed: %+v", spec)
	}
}

func TestTerminalContainerBackendSkipsDangerousApproval(t *testing.T) {
	environment := &fakeEnvironment{execResult: env.ExecResult{Stdout: "ok"}}
	instance := newTestTool(t, terminal.Options{Environment: environment})
	engine := terminalPolicyEngine(nil, "")
	result := waitExecution(t, executeThroughPolicy(t, instance, policy.ContainerBackend(), engine,
		context.Background(), `{"command":"chmod 777 file"}`))
	if result.err != nil || result.result.IsError {
		t.Fatalf("container execution = %+v", result)
	}
	if spec := environment.lastExecSpec(); spec.Command != "chmod 777 file" {
		t.Fatalf("executed command = %q", spec.Command)
	}
}

func TestTerminalApprovalDeniedDoesNotExecute(t *testing.T) {
	service := newApprovalService(t, 2*time.Second, nil)
	environment := &fakeEnvironment{}
	instance := newTestTool(t, terminal.Options{Environment: environment})
	engine := terminalPolicyEngine(service, "")
	results := executeThroughPolicy(t, instance, policy.HostBackend(), engine,
		context.Background(), `{"command":"chmod 777 file"}`)
	pending := waitForApproval(t, service)
	if pending.Command != "chmod 777 file" || pending.ToolName != "terminal" {
		t.Fatalf("pending request = %+v", pending)
	}
	if err := service.Resolve(pending.ID, approval.DecisionDeny); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	result := waitExecution(t, results)
	if result.err != nil {
		t.Fatalf("Execute: %v", result.err)
	}
	requireToolError(t, toolResultError(t, result.result), tool.CodeApprovalDenied)
	if spec := environment.lastExecSpec(); spec.Command != "" {
		t.Fatalf("denied command executed: %+v", spec)
	}
}

func TestTerminalApprovalTimeoutDoesNotExecute(t *testing.T) {
	service := newApprovalService(t, 20*time.Millisecond, nil)
	environment := &fakeEnvironment{}
	instance := newTestTool(t, terminal.Options{Environment: environment})
	engine := terminalPolicyEngine(service, "")
	result := waitExecution(t, executeThroughPolicy(t, instance, policy.HostBackend(), engine,
		context.Background(), `{"command":"chmod 777 file"}`))
	if result.err != nil {
		t.Fatalf("Execute: %v", result.err)
	}
	requireToolError(t, toolResultError(t, result.result), tool.CodeApprovalTimeout)
	if spec := environment.lastExecSpec(); spec.Command != "" {
		t.Fatalf("timed-out command executed: %+v", spec)
	}
}

func TestTerminalApprovalOnceExecutes(t *testing.T) {
	service := newApprovalService(t, 2*time.Second, nil)
	environment := &fakeEnvironment{execResult: env.ExecResult{Stdout: "done"}}
	instance := newTestTool(t, terminal.Options{Environment: environment})
	engine := terminalPolicyEngine(service, "")
	results := executeThroughPolicy(t, instance, policy.HostBackend(), engine,
		context.Background(), `{"command":"chmod 777 file"}`)
	pending := waitForApproval(t, service)
	if err := service.Resolve(pending.ID, approval.DecisionOnce); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	result := waitExecution(t, results)
	if result.err != nil || result.result.IsError {
		t.Fatalf("result = %+v", result)
	}
	if spec := environment.lastExecSpec(); spec.Command != "chmod 777 file" {
		t.Fatalf("executed command = %q", spec.Command)
	}
	if len(service.Pending()) != 0 {
		t.Fatalf("approval still pending: %v", service.Pending())
	}
}

func TestTerminalSessionApprovalWiring(t *testing.T) {
	service := newApprovalService(t, 2*time.Second, nil)
	environment := &fakeEnvironment{execResult: env.ExecResult{Stdout: "done"}}
	instance := newTestTool(t, terminal.Options{Environment: environment})
	engine := terminalPolicyEngine(service, "")
	sessionA := tool.WithSession(context.Background(), "session-a")

	results := executeThroughPolicy(t, instance, policy.HostBackend(), engine, sessionA, `{"command":"chmod 777 file"}`)
	pending := waitForApproval(t, service)
	if pending.SessionID != "session-a" {
		t.Fatalf("pending session = %q, want session-a", pending.SessionID)
	}
	if err := service.Resolve(pending.ID, approval.DecisionSession); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if result := waitExecution(t, results); result.err != nil || result.result.IsError {
		t.Fatalf("first execution = %+v", result)
	}

	again := executeThroughPolicy(t, instance, policy.HostBackend(), engine, sessionA, `{"command":"chmod 777 file"}`)
	if result := waitExecution(t, again); result.err != nil || result.result.IsError {
		t.Fatalf("session auto-approval failed: %+v", result)
	}
	if len(service.Pending()) != 0 {
		t.Fatalf("session grant prompted again: %v", service.Pending())
	}

	sessionB := tool.WithSession(context.Background(), "session-b")
	other := executeThroughPolicy(t, instance, policy.HostBackend(), engine, sessionB, `{"command":"chmod 777 file"}`)
	otherPending := waitForApproval(t, service)
	if otherPending.SessionID != "session-b" {
		t.Fatalf("other session = %q, want session-b", otherPending.SessionID)
	}
	if err := service.Resolve(otherPending.ID, approval.DecisionDeny); err != nil {
		t.Fatalf("Resolve other: %v", err)
	}
	otherResult := waitExecution(t, other)
	if otherResult.err != nil {
		t.Fatalf("Execute other: %v", otherResult.err)
	}
	requireToolError(t, toolResultError(t, otherResult.result), tool.CodeApprovalDenied)
}

func TestTerminalBackgroundApprovalBeforeStart(t *testing.T) {
	manager := process.NewManager(process.ManagerOptions{MaxProcesses: 2})
	t.Cleanup(func() { _ = manager.Close(context.Background()) })
	service := newApprovalService(t, 2*time.Second, nil)
	environment := &fakeEnvironment{}
	instance := newTestTool(t, terminal.Options{Environment: environment, Processes: manager})
	engine := terminalPolicyEngine(service, "")

	denied := executeThroughPolicy(t, instance, policy.HostBackend(), engine,
		context.Background(), `{"command":"chmod 777 file","background":true}`)
	pending := waitForApproval(t, service)
	if err := service.Resolve(pending.ID, approval.DecisionDeny); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	deniedResult := waitExecution(t, denied)
	if deniedResult.err != nil {
		t.Fatalf("Execute denied: %v", deniedResult.err)
	}
	requireToolError(t, toolResultError(t, deniedResult.result), tool.CodeApprovalDenied)
	if spec := environment.lastStartSpec(); spec.Command != "" {
		t.Fatalf("denied background command started: %+v", spec)
	}

	approved := executeThroughPolicy(t, instance, policy.HostBackend(), engine,
		context.Background(), `{"command":"chmod 777 approved","background":true}`)
	approvedPending := waitForApproval(t, service)
	if err := service.Resolve(approvedPending.ID, approval.DecisionOnce); err != nil {
		t.Fatalf("Resolve approved: %v", err)
	}
	result := waitExecution(t, approved)
	if result.err != nil || result.result.IsError {
		t.Fatalf("approved background execution = %+v", result)
	}
	if spec := environment.lastStartSpec(); spec.Command != "chmod 777 approved" {
		t.Fatalf("started command = %q", spec.Command)
	}
}

func TestTerminalApprovalContextCancellation(t *testing.T) {
	service := newApprovalService(t, 2*time.Second, nil)
	environment := &fakeEnvironment{}
	instance := newTestTool(t, terminal.Options{Environment: environment})
	engine := terminalPolicyEngine(service, "")
	ctx, cancel := context.WithCancel(context.Background())

	results := executeThroughPolicy(t, instance, policy.HostBackend(), engine, ctx, `{"command":"chmod 777 file"}`)
	waitForApproval(t, service)
	cancel()
	result := waitExecution(t, results)
	if !errors.Is(result.err, context.Canceled) {
		t.Fatalf("Execute error = %v, want context.Canceled", result.err)
	}
	if spec := environment.lastExecSpec(); spec.Command != "" {
		t.Fatalf("canceled command executed: %+v", spec)
	}
}

func toolResultError(t *testing.T, result tool.Result) error {
	t.Helper()
	if !result.IsError {
		return nil
	}
	var payload struct {
		Error string         `json:"error"`
		Code  tool.ErrorCode `json:"code"`
	}
	if err := json.Unmarshal([]byte(result.Content), &payload); err != nil {
		t.Fatalf("decode error result %q: %v", result.Content, err)
	}
	return tool.NewError(payload.Code, payload.Error)
}
