package agent_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"shelton/internal/agent"
	"shelton/internal/model"
	"shelton/internal/policy"
	"shelton/internal/policy/policytest"
	"shelton/internal/provider"
	"shelton/internal/provider/fake"
	"shelton/internal/tool"
)

type testTool struct {
	name        string
	toolset     string
	interactive bool
	execute     func(ctx context.Context, call tool.Call) (tool.Result, error)
}

func (t *testTool) Name() string        { return t.name }
func (t *testTool) Description() string { return "Test tool " + t.name }
func (t *testTool) Toolset() string     { return t.toolset }
func (t *testTool) IsAvailable(context.Context) bool {
	return true
}

func (t *testTool) Interactive() bool { return t.interactive }

func (t *testTool) Schema() json.RawMessage {
	return json.RawMessage(`{
		"type": "object",
		"properties": {
			"value": {"type": "string"},
			"index": {"type": "integer"},
			"size": {"type": "integer"}
		},
		"additionalProperties": false
	}`)
}

func (t *testTool) PolicyDescriptor() policy.Descriptor {
	return policy.Descriptor{
		Capabilities: []policy.Capability{{Name: "echo.call", ResourceKind: "tool", Operation: "call"}},
		ReadOnly:     true,
		Provenance:   policy.ProvenanceBuiltin,
	}
}

func (t *testTool) Prepare(ctx context.Context, call tool.Call, _ policy.ExecutionScope) (tool.Preparation, error) {
	return tool.NewPreparation(t.PolicyDescriptor(), policy.Resources{}, func(runCtx context.Context) (tool.Result, error) {
		return t.Execute(runCtx, call)
	}), nil
}

func (t *testTool) Execute(ctx context.Context, call tool.Call) (tool.Result, error) {
	return t.execute(ctx, call)
}

func newToolSet(t *testing.T, artifactsDir string, maxRunes int, tools ...tool.Tool) *tool.Set {
	t.Helper()
	registry := tool.NewRegistry(tool.Options{
		ArtifactsDir:   artifactsDir,
		MaxResultRunes: maxRunes,
		Logger:         discardLogger(),
		Policy:         policytest.AllowAll(),
	})
	for _, item := range tools {
		if err := registry.Register(item); err != nil {
			t.Fatalf("register %s: %v", item.Name(), err)
		}
	}
	set, err := registry.Freeze(context.Background(), "test")
	if err != nil {
		t.Fatalf("freeze tools: %v", err)
	}
	return set
}

func assistantToolCalls(t *testing.T, calls ...model.ToolCall) model.Message {
	t.Helper()
	message := model.Message{Role: model.RoleAssistant, ToolCalls: calls}
	if err := message.Validate(); err != nil {
		t.Fatalf("build tool-call message: %v", err)
	}
	return message
}

func toolCall(t *testing.T, id, name string, args any) model.ToolCall {
	t.Helper()
	call, err := model.NewToolCall(id, name, args)
	if err != nil {
		t.Fatalf("new tool call: %v", err)
	}
	return call
}

func TestRunnerAdvertisesAndExecutesTools(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	echo := &testTool{
		name:    "lookup",
		toolset: "test",
		execute: func(ctx context.Context, call tool.Call) (tool.Result, error) {
			return tool.Result{Content: `{"value":"found"}`}, nil
		},
	}
	set := newToolSet(t, "", 0, echo)
	call := toolCall(t, "call-1", "lookup", map[string]string{"value": "key"})
	fakeProvider := fake.New("fake",
		provider.Response{Message: assistantToolCalls(t, call)},
		provider.Response{Message: model.AssistantMessage("final answer")},
	)
	runner := newTestRunner(t, store, fakeProvider, agent.Options{Tools: set})

	result, err := runner.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: "use the tool"})
	if err != nil {
		t.Fatalf("RunTurn() error = %v", err)
	}
	if result.Status != agent.TurnStatusCompleted || result.Message.Text() != "final answer" {
		t.Fatalf("result = %#v", result)
	}
	requests := fakeProvider.Requests()
	if len(requests) != 2 {
		t.Fatalf("provider requests = %d, want 2", len(requests))
	}
	if len(requests[0].Tools) != 1 || requests[0].Tools[0].Name != "lookup" {
		t.Fatalf("advertised tools = %#v", requests[0].Tools)
	}
	var system strings.Builder
	for _, block := range requests[0].System {
		system.WriteString(block.Text)
		system.WriteByte('\n')
	}
	if !strings.Contains(system.String(), "The following tools are available") ||
		!strings.Contains(system.String(), "lookup") {
		t.Fatalf("system prompt is missing tool guidance: %q", system.String())
	}
	if len(requests[1].Messages) < 3 {
		t.Fatalf("second request messages = %d", len(requests[1].Messages))
	}

	history, err := store.Messages(ctx, testSessionID)
	if err != nil {
		t.Fatalf("Messages() error = %v", err)
	}
	if err := model.ValidateSequence(history); err != nil {
		t.Fatalf("persisted history is invalid: %v", err)
	}
	var toolMessages []model.Message
	for _, message := range history {
		if message.Role == model.RoleTool {
			toolMessages = append(toolMessages, message)
		}
	}
	if len(toolMessages) != 1 {
		t.Fatalf("tool messages = %d, want 1", len(toolMessages))
	}
	if toolMessages[0].ToolCallID != "call-1" || toolMessages[0].Text() != `{"value":"found"}` {
		t.Fatalf("tool message = %#v", toolMessages[0])
	}
}

func TestRunnerParallelToolResultsPreserveCallOrder(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	gates := []chan struct{}{make(chan struct{}), make(chan struct{}), make(chan struct{})}
	started := make(chan int, len(gates))
	finished := make(chan int, len(gates))
	var active int32
	var maxActive int32
	ordered := &testTool{
		name:    "ordered",
		toolset: "test",
		execute: func(ctx context.Context, call tool.Call) (tool.Result, error) {
			var args struct {
				Index int `json:"index"`
			}
			if err := json.Unmarshal(call.Arguments, &args); err != nil {
				return tool.Result{}, err
			}
			current := atomic.AddInt32(&active, 1)
			for {
				observed := atomic.LoadInt32(&maxActive)
				if current <= observed || atomic.CompareAndSwapInt32(&maxActive, observed, current) {
					break
				}
			}
			started <- args.Index
			select {
			case <-gates[args.Index]:
			case <-ctx.Done():
				atomic.AddInt32(&active, -1)
				return tool.Result{}, ctx.Err()
			}
			atomic.AddInt32(&active, -1)
			finished <- args.Index
			return tool.Result{Content: fmt.Sprintf("result-%d", args.Index)}, nil
		},
	}
	set := newToolSet(t, "", 0, ordered)

	calls := make([]model.ToolCall, 0, 3)
	for i := 0; i < 3; i++ {
		calls = append(calls, toolCall(t, fmt.Sprintf("call-%d", i), "ordered", map[string]int{"index": i}))
	}
	fakeProvider := fake.New("fake",
		provider.Response{Message: assistantToolCalls(t, calls...)},
		provider.Response{Message: model.AssistantMessage("done")},
	)
	runner := newTestRunner(t, store, fakeProvider, agent.Options{Tools: set, ToolParallelism: 3})

	type outcome struct {
		result agent.TurnResult
		err    error
	}
	resultCh := make(chan outcome, 1)
	go func() {
		result, err := runner.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: "run three"})
		resultCh <- outcome{result: result, err: err}
	}()

	for i := 0; i < len(gates); i++ {
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("tool calls did not start concurrently")
		}
	}
	if got := atomic.LoadInt32(&maxActive); got != 3 {
		t.Fatalf("max concurrent tools = %d, want 3", got)
	}
	// Release in reverse call order so completion order differs from call order.
	for index := len(gates) - 1; index >= 0; index-- {
		close(gates[index])
		select {
		case observed := <-finished:
			if observed != index {
				t.Fatalf("finished %d first, want %d", observed, index)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("tool call did not finish")
		}
	}
	select {
	case got := <-resultCh:
		if got.err != nil || got.result.Status != agent.TurnStatusCompleted {
			t.Fatalf("turn outcome = %#v", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("turn did not finish")
	}

	history, err := store.Messages(ctx, testSessionID)
	if err != nil {
		t.Fatalf("Messages() error = %v", err)
	}
	var toolMessages []model.Message
	for _, message := range history {
		if message.Role == model.RoleTool {
			toolMessages = append(toolMessages, message)
		}
	}
	if len(toolMessages) != 3 {
		t.Fatalf("tool messages = %d, want 3", len(toolMessages))
	}
	for index, message := range toolMessages {
		wantID := fmt.Sprintf("call-%d", index)
		wantContent := fmt.Sprintf("result-%d", index)
		if message.ToolCallID != wantID || message.Text() != wantContent {
			t.Fatalf("tool message %d = %q (%s), want %q (%s)",
				index, message.Text(), message.ToolCallID, wantContent, wantID)
		}
	}
}

func TestRunnerInteractiveBatchRunsSerially(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	var active int32
	var maxActive int32
	interactive := &testTool{
		name:        "ask",
		toolset:     "test",
		interactive: true,
		execute: func(ctx context.Context, call tool.Call) (tool.Result, error) {
			current := atomic.AddInt32(&active, 1)
			for {
				observed := atomic.LoadInt32(&maxActive)
				if current <= observed || atomic.CompareAndSwapInt32(&maxActive, observed, current) {
					break
				}
			}
			time.Sleep(10 * time.Millisecond)
			atomic.AddInt32(&active, -1)
			return tool.Result{Content: `{"ok":true}`}, nil
		},
	}
	set := newToolSet(t, "", 0, interactive)

	calls := []model.ToolCall{
		toolCall(t, "call-a", "ask", map[string]string{"value": "a"}),
		toolCall(t, "call-b", "ask", map[string]string{"value": "b"}),
		toolCall(t, "call-c", "ask", map[string]string{"value": "c"}),
	}
	fakeProvider := fake.New("fake",
		provider.Response{Message: assistantToolCalls(t, calls...)},
		provider.Response{Message: model.AssistantMessage("done")},
	)
	runner := newTestRunner(t, store, fakeProvider, agent.Options{Tools: set})

	if _, err := runner.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: "ask three"}); err != nil {
		t.Fatalf("RunTurn() error = %v", err)
	}
	if got := atomic.LoadInt32(&maxActive); got != 1 {
		t.Fatalf("max concurrent interactive tools = %d, want 1", got)
	}
}

func TestRunnerCancellationPersistsInterruptedToolResults(t *testing.T) {
	store := newTestStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	started := make(chan struct{})
	var once sync.Once
	blocking := &testTool{
		name:    "block",
		toolset: "test",
		execute: func(ctx context.Context, call tool.Call) (tool.Result, error) {
			once.Do(func() { close(started) })
			<-ctx.Done()
			return tool.Result{}, ctx.Err()
		},
	}
	set := newToolSet(t, "", 0, blocking)
	calls := []model.ToolCall{
		toolCall(t, "call-block-1", "block", map[string]string{"value": "one"}),
		toolCall(t, "call-block-2", "block", map[string]string{"value": "two"}),
	}
	fakeProvider := fake.New("fake",
		provider.Response{Message: assistantToolCalls(t, calls...)},
		provider.Response{Message: model.AssistantMessage("should not be stored")},
	)
	runner := newTestRunner(t, store, fakeProvider, agent.Options{Tools: set})

	type outcome struct {
		result agent.TurnResult
		err    error
	}
	resultCh := make(chan outcome, 1)
	go func() {
		result, err := runner.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: "block"})
		resultCh <- outcome{result: result, err: err}
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("blocking tool did not start")
	}
	cancel()
	select {
	case got := <-resultCh:
		if !model.IsCode(got.err, model.CodeCanceled) || got.result.Status != agent.TurnStatusCanceled {
			t.Fatalf("turn outcome = %#v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("turn did not finish after cancellation")
	}

	history, err := store.Messages(context.Background(), testSessionID)
	if err != nil {
		t.Fatalf("Messages() error = %v", err)
	}
	if err := model.ValidateSequence(history); err != nil {
		t.Fatalf("persisted history is invalid: %v", err)
	}
	if len(history) != 4 {
		t.Fatalf("persisted messages = %d, want 4: %#v", len(history), history)
	}
	if history[0].Role != model.RoleUser || history[1].Role != model.RoleAssistant {
		t.Fatalf("unexpected prefix roles: %v, %v", history[0].Role, history[1].Role)
	}
	if len(history[1].ToolCalls) != 2 {
		t.Fatalf("assistant tool calls = %d, want 2", len(history[1].ToolCalls))
	}
	for index, message := range history[2:] {
		if message.Role != model.RoleTool {
			t.Fatalf("message %d role = %q, want tool (no partial assistant)", index+2, message.Role)
		}
		if !strings.Contains(message.Text(), `"code":"CANCELED"`) {
			t.Fatalf("tool message %d = %q, want canceled marker", index, message.Text())
		}
	}
	if got := fakeProvider.Calls(); got != 1 {
		t.Fatalf("provider calls = %d, want 1 (no model call after cancel)", got)
	}
}

func TestRunnerSpillsOversizedToolOutput(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	artifactsDir := t.TempDir()
	output := strings.Repeat("A", 5_000) + "-tail-marker"
	large := &testTool{
		name:    "large",
		toolset: "test",
		execute: func(ctx context.Context, call tool.Call) (tool.Result, error) {
			return tool.Result{Content: output}, nil
		},
	}
	set := newToolSet(t, artifactsDir, 1_000, large)
	call := toolCall(t, "call-large", "large", map[string]string{"value": "x"})
	fakeProvider := fake.New("fake",
		provider.Response{Message: assistantToolCalls(t, call)},
		provider.Response{Message: model.AssistantMessage("done")},
	)
	runner := newTestRunner(t, store, fakeProvider, agent.Options{Tools: set})

	if _, err := runner.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: "large output"}); err != nil {
		t.Fatalf("RunTurn() error = %v", err)
	}
	history, err := store.Messages(ctx, testSessionID)
	if err != nil {
		t.Fatalf("Messages() error = %v", err)
	}
	var toolMessage *model.Message
	for i := range history {
		if history[i].Role == model.RoleTool {
			toolMessage = &history[i]
			break
		}
	}
	if toolMessage == nil {
		t.Fatal("tool message was not persisted")
	}
	content := toolMessage.Text()
	if !strings.Contains(content, "full output saved to artifact") {
		t.Fatalf("tool content is not a preview: %q", content)
	}
	if !strings.Contains(content, "-tail-marker") {
		t.Fatalf("tool content is missing the tail preview: %q", content)
	}
	rawArtifacts, ok := toolMessage.Extras["artifacts"]
	if !ok {
		t.Fatal("tool message has no artifacts extras")
	}
	var artifacts []string
	if err := json.Unmarshal(rawArtifacts, &artifacts); err != nil {
		t.Fatalf("decode artifacts: %v", err)
	}
	if len(artifacts) != 1 {
		t.Fatalf("artifacts = %v", artifacts)
	}
	stored, err := os.ReadFile(artifacts[0])
	if err != nil {
		t.Fatalf("read artifact: %v", err)
	}
	if string(stored) != output {
		t.Fatalf("artifact content = %d bytes, want full output %d bytes", len(stored), len(output))
	}
	info, err := os.Stat(artifacts[0])
	if err != nil {
		t.Fatalf("stat artifact: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("artifact mode = %o, want 600", info.Mode().Perm())
	}
	if !strings.HasPrefix(artifacts[0], artifactsDir) {
		t.Fatalf("artifact %q is outside %q", artifacts[0], artifactsDir)
	}
}

func TestRunnerPersistsStructuredToolErrors(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	set := newToolSet(t, "", 0, &testTool{
		name:    "known",
		toolset: "test",
		execute: func(ctx context.Context, call tool.Call) (tool.Result, error) {
			return tool.Result{Content: `{"ok":true}`}, nil
		},
	})
	call := toolCall(t, "call-missing", "missing", map[string]string{})
	fakeProvider := fake.New("fake",
		provider.Response{Message: assistantToolCalls(t, call)},
		provider.Response{Message: model.AssistantMessage("done")},
	)
	runner := newTestRunner(t, store, fakeProvider, agent.Options{Tools: set})

	if _, err := runner.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: "unknown tool"}); err != nil {
		t.Fatalf("RunTurn() error = %v", err)
	}
	history, err := store.Messages(ctx, testSessionID)
	if err != nil {
		t.Fatalf("Messages() error = %v", err)
	}
	var toolMessage *model.Message
	for i := range history {
		if history[i].Role == model.RoleTool {
			toolMessage = &history[i]
			break
		}
	}
	if toolMessage == nil {
		t.Fatal("tool message was not persisted")
	}
	var payload struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	if err := json.Unmarshal([]byte(toolMessage.Text()), &payload); err != nil {
		t.Fatalf("tool content is not structured JSON: %q", toolMessage.Text())
	}
	if payload.Code != string(tool.CodeUnknownTool) || payload.Error == "" {
		t.Fatalf("tool error payload = %#v", payload)
	}
	var isError bool
	if raw, ok := toolMessage.Extras["is_error"]; ok {
		if err := json.Unmarshal(raw, &isError); err != nil {
			t.Fatalf("decode is_error: %v", err)
		}
	}
	if !isError {
		t.Fatalf("tool message extras = %#v, want is_error=true", toolMessage.Extras)
	}
}

type recordingSink struct {
	mu     sync.Mutex
	events []model.Event
}

func (s *recordingSink) Emit(ctx context.Context, event model.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, event)
}

func (s *recordingSink) toolEvents() []model.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	var events []model.Event
	for _, event := range s.events {
		if event.Type == model.EventToolStarted || event.Type == model.EventToolFinished {
			events = append(events, event)
		}
	}
	return events
}

func TestRunnerEmitsToolEvents(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	echo := &testTool{
		name:    "echo",
		toolset: "test",
		execute: func(ctx context.Context, call tool.Call) (tool.Result, error) {
			return tool.Result{Content: `{"ok":true}`}, nil
		},
	}
	set := newToolSet(t, "", 0, echo)
	call := toolCall(t, "call-echo", "echo", map[string]string{"value": "secret-value"})
	fakeProvider := fake.New("fake",
		provider.Response{Message: assistantToolCalls(t, call)},
		provider.Response{Message: model.AssistantMessage("done")},
	)
	sink := &recordingSink{}
	runner := newTestRunner(t, store, fakeProvider, agent.Options{Tools: set, EventSink: sink})

	if _, err := runner.RunTurn(ctx, agent.TurnInput{SessionID: testSessionID, Text: "emit"}); err != nil {
		t.Fatalf("RunTurn() error = %v", err)
	}
	events := sink.toolEvents()
	if len(events) != 2 {
		t.Fatalf("tool events = %d, want 2", len(events))
	}
	if events[0].Type != model.EventToolStarted || events[1].Type != model.EventToolFinished {
		t.Fatalf("tool event order = %v, %v", events[0].Type, events[1].Type)
	}
	if events[1].Status != "ok" || events[0].ToolCallID != "call-echo" {
		t.Fatalf("tool events = %#v", events)
	}
	var argsPreview struct {
		ArgsPreview string `json:"args_preview"`
	}
	if err := json.Unmarshal(events[0].Data, &argsPreview); err != nil {
		t.Fatalf("decode tool.started data: %v", err)
	}
	if !strings.Contains(argsPreview.ArgsPreview, "value") {
		t.Fatalf("args preview = %q", argsPreview.ArgsPreview)
	}
}
