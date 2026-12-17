package delegate

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"shelton/internal/model"
	"shelton/internal/policy/policytest"
	"shelton/internal/subagent"
	"shelton/internal/tool"
)

type fakeManager struct {
	requests []subagent.Request
	result   subagent.Submission
	err      error
}

func (m *fakeManager) Delegate(_ context.Context, request subagent.Request) (subagent.Submission, error) {
	m.requests = append(m.requests, request)
	return m.result, m.err
}

func toolContext() context.Context {
	ctx := tool.WithSession(context.Background(), "sess-parent")
	ctx = tool.WithResultScope(ctx, "conv-parent", "turn-1")
	return tool.WithAvailableTools(ctx, []string{"delegate_task", "terminal", "read_file", "memory"})
}

func callWith(t *testing.T, body string) tool.Call {
	t.Helper()
	if !json.Valid([]byte(body)) {
		t.Fatalf("invalid test JSON: %s", body)
	}
	return tool.Call{ID: "call-1", Name: "delegate_task", Arguments: json.RawMessage(body)}
}

func decodeResponse(t *testing.T, result tool.Result) response {
	t.Helper()
	if result.IsError {
		t.Fatalf("result is an error: %s", result.Content)
	}
	var payload response
	if err := json.Unmarshal([]byte(result.Content), &payload); err != nil {
		t.Fatalf("decode result: %v (%s)", err, result.Content)
	}
	return payload
}

func decodeErrorCode(t *testing.T, result tool.Result) tool.ErrorCode {
	t.Helper()
	if !result.IsError {
		t.Fatalf("result is not an error: %s", result.Content)
	}
	var payload tool.Error
	if err := json.Unmarshal([]byte(result.Content), &payload); err != nil {
		t.Fatalf("decode error: %v (%s)", err, result.Content)
	}
	return payload.Code
}

func TestSingleTaskDelegation(t *testing.T) {
	manager := &fakeManager{result: subagent.Submission{
		BatchID: "batch-1",
		Jobs:    []subagent.SubmittedJob{{ID: "job-1", TaskIndex: 0, Status: model.SubagentQueued}},
	}}
	registry := tool.NewRegistry(tool.Options{Policy: policytest.AllowAll()})
	if err := Register(registry, manager); err != nil {
		t.Fatalf("Register() error = %v", err)
	}
	set, err := registry.Freeze(context.Background(), "agent")
	if err != nil {
		t.Fatalf("Freeze() error = %v", err)
	}
	result, err := set.Execute(toolContext(), callWith(t,
		`{"goal":"research the API","context":"focus on retries"}`))
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	payload := decodeResponse(t, result)
	if !payload.OK || payload.BatchID != "batch-1" || len(payload.Jobs) != 1 {
		t.Fatalf("payload = %+v", payload)
	}
	if !strings.Contains(payload.Message, "completion notice") {
		t.Errorf("message = %q", payload.Message)
	}
	if len(manager.requests) != 1 {
		t.Fatalf("manager requests = %d", len(manager.requests))
	}
	request := manager.requests[0]
	if request.ParentConversationID != "conv-parent" || request.ParentSessionID != "sess-parent" {
		t.Errorf("request identity = %+v", request)
	}
	if len(request.InheritedTools) != 4 {
		t.Errorf("inherited tools = %v", request.InheritedTools)
	}
	if len(request.Tasks) != 1 || request.Tasks[0].Goal != "research the API" ||
		request.Tasks[0].Context != "focus on retries" {
		t.Errorf("tasks = %+v", request.Tasks)
	}
}

func TestBatchDelegationPreservesOrder(t *testing.T) {
	manager := &fakeManager{result: subagent.Submission{
		BatchID: "batch-2",
		Jobs: []subagent.SubmittedJob{
			{ID: "job-a", TaskIndex: 0, Status: model.SubagentQueued},
			{ID: "job-b", TaskIndex: 1, Status: model.SubagentQueued},
		},
	}}
	toolUnderTest := &delegateTool{manager: manager}
	result, err := toolUnderTest.Execute(toolContext(), callWith(t,
		`{"tasks":[{"goal":"first"},{"goal":"second","context":"detail"}]}`))
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	payload := decodeResponse(t, result)
	if len(payload.Jobs) != 2 || payload.Jobs[1].TaskIndex != 1 {
		t.Fatalf("payload = %+v", payload)
	}
	tasks := manager.requests[0].Tasks
	if len(tasks) != 2 || tasks[0].Goal != "first" || tasks[1].Goal != "second" ||
		tasks[1].Context != "detail" {
		t.Fatalf("tasks = %+v", tasks)
	}
}

func TestDelegationValidationFailures(t *testing.T) {
	toolUnderTest := &delegateTool{manager: &fakeManager{}}
	cases := []struct {
		name string
		body string
		ctx  context.Context
		code tool.ErrorCode
	}{
		{"both forms", `{"goal":"one","tasks":[{"goal":"two"}]}`, toolContext(), CodeDelegationInvalid},
		{"neither form", `{}`, toolContext(), CodeDelegationInvalid},
		{"empty tasks", `{"tasks":[]}`, toolContext(), CodeDelegationInvalid},
		{"no tool scope", `{"goal":"one"}`, context.Background(), CodeDelegationUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := toolUnderTest.Execute(tc.ctx, callWith(t, tc.body))
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			if code := decodeErrorCode(t, result); code != tc.code {
				t.Fatalf("error code = %s, want %s", code, tc.code)
			}
		})
	}
}

func TestDelegationManagerErrors(t *testing.T) {
	toolUnderTest := &delegateTool{}
	ctx := toolContext()
	call := callWith(t, `{"goal":"one"}`)

	toolUnderTest.manager = &fakeManager{
		err: model.NewError(model.CodeInvalidInput, "subagent.delegate", "goal is empty"),
	}
	result, err := toolUnderTest.Execute(ctx, call)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if code := decodeErrorCode(t, result); code != CodeDelegationInvalid {
		t.Fatalf("invalid input code = %s", code)
	}
	if !strings.Contains(result.Content, "goal is empty") {
		t.Errorf("error content = %s", result.Content)
	}

	toolUnderTest.manager = &fakeManager{
		err: model.NewError(model.CodeConflict, "subagent.delegate", "queue full"),
	}
	result, err = toolUnderTest.Execute(ctx, call)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if code := decodeErrorCode(t, result); code != CodeDelegationBusy {
		t.Fatalf("conflict code = %s", code)
	}

	toolUnderTest.manager = &fakeManager{err: errors.New("boom")}
	result, err = toolUnderTest.Execute(ctx, call)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if code := decodeErrorCode(t, result); code != tool.CodeToolError {
		t.Fatalf("generic code = %s", code)
	}
}

func TestDelegationCanceledContextReturnsError(t *testing.T) {
	toolUnderTest := &delegateTool{manager: &fakeManager{}}
	ctx, cancel := context.WithCancel(toolContext())
	cancel()
	if _, err := toolUnderTest.Execute(ctx, callWith(t, `{"goal":"one"}`)); !errors.Is(err, context.Canceled) {
		t.Fatalf("Execute() error = %v, want canceled", err)
	}
}

func TestRegisterRequiresDependencies(t *testing.T) {
	if err := Register(nil, &fakeManager{}); err == nil {
		t.Fatal("Register(nil) error = nil")
	}
	if err := Register(tool.NewRegistry(tool.Options{Policy: policytest.AllowAll()}), nil); err == nil {
		t.Fatal("Register(nil manager) error = nil")
	}
}
