package terminal_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"shelton/internal/approval"
	"shelton/internal/env"
	"shelton/internal/tool"
	"shelton/internal/tool/builtin/process"
	"shelton/internal/tool/builtin/terminal"
)

type auditRecorder struct {
	mu      sync.Mutex
	records []approval.Record
}

func (r *auditRecorder) Record(_ context.Context, record approval.Record) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.records = append(r.records, record)
}

func (r *auditRecorder) snapshot() []approval.Record {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]approval.Record(nil), r.records...)
}

type execution struct {
	result tool.Result
	err    error
}

func newApprovalBroker(t *testing.T, mode approval.Mode, timeout time.Duration, audit approval.AuditSink) *approval.Broker {
	t.Helper()
	broker, err := approval.New(approval.Options{
		Mode:    mode,
		Timeout: timeout,
		Audit:   audit,
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("approval.New: %v", err)
	}
	return broker
}

func executeAsync(instance *terminal.Tool, ctx context.Context, arguments string) <-chan execution {
	results := make(chan execution, 1)
	go func() {
		result, err := instance.Execute(ctx, tool.Call{
			ID:        "call-approval",
			Name:      "terminal",
			Arguments: []byte(arguments),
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

func waitForApproval(t *testing.T, broker *approval.Broker) approval.Request {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		pending := broker.Pending()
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

func TestTerminalHardBlacklistBlocksWithoutBroker(t *testing.T) {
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

func TestTerminalHardBlacklistAuditedUnderOffMode(t *testing.T) {
	audit := &auditRecorder{}
	broker := newApprovalBroker(t, approval.ModeOff, time.Second, audit)
	environment := &fakeEnvironment{}
	instance := newTestTool(t, terminal.Options{Environment: environment, Approvals: broker})

	_, err := execute(t, instance, context.Background(), `{"command":"rm -rf /"}`)
	requireToolError(t, err, tool.CodeCommandBlocked)
	records := audit.snapshot()
	if len(records) != 1 || records[0].Decision != "blocked" || records[0].Risk != approval.RiskBlocked {
		t.Fatalf("audit records = %+v", records)
	}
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
	broker := newApprovalBroker(t, approval.ModeOff, time.Second, nil)
	environment := &fakeEnvironment{}
	instance := newTestTool(t, terminal.Options{
		Environment: environment,
		Processes:   manager,
		Approvals:   broker,
	})

	_, err := execute(t, instance, context.Background(), `{"command":"rm -rf /","background":true}`)
	requireToolError(t, err, tool.CodeCommandBlocked)
	if spec := environment.lastStartSpec(); spec.Command != "" {
		t.Fatalf("blocked background command started: %+v", spec)
	}
}

func TestTerminalDangerousWithoutBrokerFailsClosed(t *testing.T) {
	environment := &fakeEnvironment{}
	instance := newTestTool(t, terminal.Options{Environment: environment})
	_, err := execute(t, instance, context.Background(), `{"command":"chmod 777 file"}`)
	requireToolError(t, err, tool.CodeApprovalRequired)
	if spec := environment.lastExecSpec(); spec.Command != "" {
		t.Fatalf("unapproved command executed: %+v", spec)
	}
}

func TestTerminalContainerBackendSkipsDangerousApproval(t *testing.T) {
	environment := &fakeEnvironment{execResult: env.ExecResult{Stdout: "ok"}}
	instance := newTestTool(t, terminal.Options{
		Environment:      environment,
		ContainerBackend: true,
	})
	result := mustExecute(t, instance, `{"command":"chmod 777 file"}`)
	if result.IsError {
		t.Fatalf("result is an error: %s", result.Content)
	}
	if spec := environment.lastExecSpec(); spec.Command != "chmod 777 file" {
		t.Fatalf("executed command = %q", spec.Command)
	}
}

func TestTerminalApprovalDeniedDoesNotExecute(t *testing.T) {
	broker := newApprovalBroker(t, approval.ModeManual, 2*time.Second, nil)
	environment := &fakeEnvironment{}
	instance := newTestTool(t, terminal.Options{Environment: environment, Approvals: broker})

	results := executeAsync(instance, context.Background(), `{"command":"chmod 777 file"}`)
	pending := waitForApproval(t, broker)
	if pending.Command != "chmod 777 file" || pending.ToolName != "terminal" {
		t.Fatalf("pending request = %+v", pending)
	}
	if err := broker.Resolve(pending.ID, approval.DecisionDeny); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	result := waitExecution(t, results)
	requireToolError(t, result.err, tool.CodeApprovalDenied)
	if spec := environment.lastExecSpec(); spec.Command != "" {
		t.Fatalf("denied command executed: %+v", spec)
	}
}

func TestTerminalApprovalTimeoutDoesNotExecute(t *testing.T) {
	broker := newApprovalBroker(t, approval.ModeManual, 20*time.Millisecond, nil)
	environment := &fakeEnvironment{}
	instance := newTestTool(t, terminal.Options{Environment: environment, Approvals: broker})

	_, err := execute(t, instance, context.Background(), `{"command":"chmod 777 file"}`)
	requireToolError(t, err, tool.CodeApprovalTimeout)
	if spec := environment.lastExecSpec(); spec.Command != "" {
		t.Fatalf("timed-out command executed: %+v", spec)
	}
}

func TestTerminalApprovalOnceExecutes(t *testing.T) {
	broker := newApprovalBroker(t, approval.ModeManual, 2*time.Second, nil)
	environment := &fakeEnvironment{execResult: env.ExecResult{Stdout: "done"}}
	instance := newTestTool(t, terminal.Options{Environment: environment, Approvals: broker})

	results := executeAsync(instance, context.Background(), `{"command":"chmod 777 file"}`)
	pending := waitForApproval(t, broker)
	if err := broker.Resolve(pending.ID, approval.DecisionOnce); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	result := waitExecution(t, results)
	if result.err != nil {
		t.Fatalf("Execute: %v", result.err)
	}
	if result.result.IsError {
		t.Fatalf("result is an error: %s", result.result.Content)
	}
	if spec := environment.lastExecSpec(); spec.Command != "chmod 777 file" {
		t.Fatalf("executed command = %q", spec.Command)
	}
	if len(broker.Pending()) != 0 {
		t.Fatalf("approval still pending: %v", broker.Pending())
	}
}

func TestTerminalSessionApprovalWiring(t *testing.T) {
	broker := newApprovalBroker(t, approval.ModeManual, 2*time.Second, nil)
	environment := &fakeEnvironment{execResult: env.ExecResult{Stdout: "done"}}
	instance := newTestTool(t, terminal.Options{Environment: environment, Approvals: broker})
	sessionA := approval.WithSession(context.Background(), "session-a")

	results := executeAsync(instance, sessionA, `{"command":"chmod 777 file"}`)
	pending := waitForApproval(t, broker)
	if pending.SessionID != "session-a" {
		t.Fatalf("pending session = %q, want session-a", pending.SessionID)
	}
	if err := broker.Resolve(pending.ID, approval.DecisionSession); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if result := waitExecution(t, results); result.err != nil || result.result.IsError {
		t.Fatalf("first execution = %+v", result)
	}

	// The same session is auto-approved without another prompt.
	again := executeAsync(instance, sessionA, `{"command":"chmod 777 file"}`)
	if result := waitExecution(t, again); result.err != nil || result.result.IsError {
		t.Fatalf("session auto-approval failed: %+v", result)
	}
	if len(broker.Pending()) != 0 {
		t.Fatalf("session grant prompted again: %v", broker.Pending())
	}

	// A different session must still prompt and can be denied.
	sessionB := approval.WithSession(context.Background(), "session-b")
	other := executeAsync(instance, sessionB, `{"command":"chmod 777 file"}`)
	otherPending := waitForApproval(t, broker)
	if otherPending.SessionID != "session-b" {
		t.Fatalf("other session = %q, want session-b", otherPending.SessionID)
	}
	if err := broker.Resolve(otherPending.ID, approval.DecisionDeny); err != nil {
		t.Fatalf("Resolve other: %v", err)
	}
	requireToolError(t, waitExecution(t, other).err, tool.CodeApprovalDenied)
}

func TestTerminalBackgroundApprovalBeforeStart(t *testing.T) {
	manager := process.NewManager(process.ManagerOptions{MaxProcesses: 2})
	t.Cleanup(func() {
		if err := manager.Close(context.Background()); err != nil {
			t.Errorf("manager.Close: %v", err)
		}
	})
	broker := newApprovalBroker(t, approval.ModeManual, 2*time.Second, nil)
	environment := &fakeEnvironment{}
	instance := newTestTool(t, terminal.Options{
		Environment: environment,
		Processes:   manager,
		Approvals:   broker,
	})

	denied := executeAsync(instance, context.Background(), `{"command":"chmod 777 file","background":true}`)
	pending := waitForApproval(t, broker)
	if err := broker.Resolve(pending.ID, approval.DecisionDeny); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	requireToolError(t, waitExecution(t, denied).err, tool.CodeApprovalDenied)
	if spec := environment.lastStartSpec(); spec.Command != "" {
		t.Fatalf("denied background command started: %+v", spec)
	}

	approved := executeAsync(instance, context.Background(), `{"command":"chmod 777 approved","background":true}`)
	approvedPending := waitForApproval(t, broker)
	if err := broker.Resolve(approvedPending.ID, approval.DecisionOnce); err != nil {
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
	broker := newApprovalBroker(t, approval.ModeManual, 2*time.Second, nil)
	environment := &fakeEnvironment{}
	instance := newTestTool(t, terminal.Options{Environment: environment, Approvals: broker})
	ctx, cancel := context.WithCancel(context.Background())

	results := executeAsync(instance, ctx, `{"command":"chmod 777 file"}`)
	waitForApproval(t, broker)
	cancel()
	result := waitExecution(t, results)
	if !errors.Is(result.err, context.Canceled) {
		t.Fatalf("Execute error = %v, want context.Canceled", result.err)
	}
	if spec := environment.lastExecSpec(); spec.Command != "" {
		t.Fatalf("canceled command executed: %+v", spec)
	}
}
