package tool_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"shelton/internal/model"
	"shelton/internal/tool"
)

func probeRegistry(t *testing.T, schema string, options tool.Options) (*tool.Registry, *fakeTool) {
	t.Helper()
	probe := &fakeTool{
		name:        "probe",
		description: "probe tool",
		toolset:     "agent",
		schema:      schema,
		execute: func(context.Context, tool.Call) (tool.Result, error) {
			return tool.Result{Content: `{"ok":true}`}, nil
		},
	}
	registry := newRegistry(options)
	registerAll(t, registry, probe)
	return registry, probe
}

func callWith(t *testing.T, raw string) tool.Call {
	t.Helper()
	return tool.Call{ID: "call-1", Name: "probe", Arguments: json.RawMessage(raw)}
}

func TestExecuteValidatesArguments(t *testing.T) {
	enumSchema := `{
		"type": "object",
		"properties": {"color": {"type": "string", "enum": ["red", "green"]}},
		"required": ["color"],
		"additionalProperties": false
	}`
	arraySchema := `{
		"type": "object",
		"properties": {
			"tags": {"type": "array", "items": {"type": "string"}, "minItems": 2, "uniqueItems": true}
		},
		"required": ["tags"],
		"additionalProperties": false
	}`
	nestedSchema := `{
		"type": "object",
		"properties": {
			"config": {
				"type": "object",
				"properties": {"enabled": {"type": "boolean"}},
				"required": ["enabled"],
				"additionalProperties": false
			}
		},
		"required": ["config"],
		"additionalProperties": false
	}`
	stringSchema := `{
		"type": "object",
		"properties": {
			"name": {"type": "string", "minLength": 2, "maxLength": 4, "pattern": "^[a-z]+$"}
		},
		"required": ["name"],
		"additionalProperties": false
	}`
	integerSchema := `{
		"type": "object",
		"properties": {"count": {"type": "integer", "minimum": 1, "maximum": 1000}},
		"required": ["count"],
		"additionalProperties": false
	}`

	tests := []struct {
		name     string
		schema   string
		args     string
		executed bool
		wantCode tool.ErrorCode
	}{
		{name: "valid", schema: echoSchema, args: `{"message":"hi"}`, executed: true},
		{name: "missing required", schema: echoSchema, args: `{}`, wantCode: tool.CodeInvalidArguments},
		{name: "wrong type", schema: echoSchema, args: `{"message":42}`, wantCode: tool.CodeInvalidArguments},
		{name: "null message", schema: echoSchema, args: `{"message":null}`, wantCode: tool.CodeInvalidArguments},
		{name: "unknown property", schema: echoSchema, args: `{"message":"hi","extra":1}`, wantCode: tool.CodeInvalidArguments},
		{name: "not an object", schema: echoSchema, args: `[]`, wantCode: tool.CodeInvalidArguments},
		{name: "malformed JSON", schema: echoSchema, args: `{`, wantCode: tool.CodeInvalidArguments},
		{name: "enum mismatch", schema: enumSchema, args: `{"color":"blue"}`, wantCode: tool.CodeInvalidArguments},
		{name: "enum valid", schema: enumSchema, args: `{"color":"red"}`, executed: true},
		{name: "array item type", schema: arraySchema, args: `{"tags":["a",2]}`, wantCode: tool.CodeInvalidArguments},
		{name: "array min items", schema: arraySchema, args: `{"tags":["a"]}`, wantCode: tool.CodeInvalidArguments},
		{name: "array duplicate", schema: arraySchema, args: `{"tags":["a","a"]}`, wantCode: tool.CodeInvalidArguments},
		{name: "array valid", schema: arraySchema, args: `{"tags":["a","b"]}`, executed: true},
		{name: "nested valid", schema: nestedSchema, args: `{"config":{"enabled":true}}`, executed: true},
		{name: "nested wrong type", schema: nestedSchema, args: `{"config":{"enabled":"yes"}}`, wantCode: tool.CodeInvalidArguments},
		{name: "nested unknown property", schema: nestedSchema, args: `{"config":{"enabled":true,"x":1}}`, wantCode: tool.CodeInvalidArguments},
		{name: "string too short", schema: stringSchema, args: `{"name":"a"}`, wantCode: tool.CodeInvalidArguments},
		{name: "string too long", schema: stringSchema, args: `{"name":"abcde"}`, wantCode: tool.CodeInvalidArguments},
		{name: "string pattern", schema: stringSchema, args: `{"name":"AB"}`, wantCode: tool.CodeInvalidArguments},
		{name: "string valid", schema: stringSchema, args: `{"name":"abc"}`, executed: true},
		{name: "integer valid", schema: integerSchema, args: `{"count":42}`, executed: true},
		{name: "integer exponent", schema: integerSchema, args: `{"count":1e2}`, executed: true},
		{name: "integer below minimum", schema: integerSchema, args: `{"count":0}`, wantCode: tool.CodeInvalidArguments},
		{name: "integer above maximum", schema: integerSchema, args: `{"count":1001}`, wantCode: tool.CodeInvalidArguments},
		{name: "integer fraction", schema: integerSchema, args: `{"count":1.5}`, wantCode: tool.CodeInvalidArguments},
		{name: "integer overflow", schema: integerSchema, args: `{"count":1e999999999}`, wantCode: tool.CodeInvalidArguments},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			registry, probe := probeRegistry(t, test.schema, tool.Options{})
			var executed atomic.Bool
			probe.execute = func(context.Context, tool.Call) (tool.Result, error) {
				executed.Store(true)
				return tool.Result{Content: `{"ok":true}`}, nil
			}
			set := freeze(t, registry, "agent")

			result, err := set.Execute(context.Background(), callWith(t, test.args))
			if err != nil {
				t.Fatalf("Set.Execute() error = %v", err)
			}
			if got := executed.Load(); got != test.executed {
				t.Errorf("executed = %v, want %v", got, test.executed)
			}
			if test.wantCode == "" {
				if result.IsError {
					t.Fatalf("result = %#v, want success", result)
				}
				return
			}
			if !result.IsError {
				t.Fatalf("result = %#v, want error", result)
			}
			assertErrorCode(t, result, test.wantCode)
		})
	}
}

func TestExecuteUnknownToolReturnsStructuredResult(t *testing.T) {
	registry := newRegistry(tool.Options{})
	registerAll(t, registry, newFakeTool("echo", "agent"))
	call, err := model.NewToolCall("call-1", "missing", map[string]any{})
	if err != nil {
		t.Fatalf("NewToolCall() error = %v", err)
	}

	result, err := registry.Execute(context.Background(), call)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if !result.IsError {
		t.Fatal("result.IsError = false, want true")
	}
	assertErrorCode(t, result, tool.CodeUnknownTool)
	if result.CallID != "call-1" || result.Name != "missing" {
		t.Errorf("result ids = %q/%q, want call-1/missing", result.CallID, result.Name)
	}
}

func TestExecuteRequiresValidCallIdentity(t *testing.T) {
	registry := newRegistry(tool.Options{})
	registerAll(t, registry, newFakeTool("echo", "agent"))

	tests := []tool.Call{
		{Name: "echo", Arguments: json.RawMessage(`{}`)},
		{ID: "call-1", Arguments: json.RawMessage(`{}`)},
	}
	for _, call := range tests {
		if _, err := registry.Execute(context.Background(), call); !model.IsCode(err, model.CodeInvalidInput) {
			t.Errorf("Execute(%#v) = %v, want invalid input", call, err)
		}
	}
	if _, err := registry.Execute(nil, tool.Call{ID: "call-1", Name: "echo", Arguments: json.RawMessage(`{}`)}); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("Execute(nil ctx) = %v, want invalid input", err)
	}
}

func TestExecuteStructuredToolError(t *testing.T) {
	registry := newRegistry(tool.Options{})
	probe := newFakeTool("probe", "agent")
	probe.execute = func(context.Context, tool.Call) (tool.Result, error) {
		return tool.Result{}, tool.Errorf("INVALID_PATH", "path %q is outside the workspace", "../x")
	}
	registerAll(t, registry, probe)

	result, err := registry.Execute(context.Background(), tool.Call{
		ID: "call-1", Name: "probe", Arguments: json.RawMessage(`{}`),
	})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if !result.IsError {
		t.Fatal("result.IsError = false, want true")
	}
	assertErrorCode(t, result, tool.ErrorCode("INVALID_PATH"))
}

func TestExecuteRecoversPanicWithoutLeakingValue(t *testing.T) {
	registry := newRegistry(tool.Options{})
	probe := newFakeTool("probe", "agent")
	probe.execute = func(context.Context, tool.Call) (tool.Result, error) {
		panic("top secret panic value")
	}
	registerAll(t, registry, probe)

	result, err := registry.Execute(context.Background(), tool.Call{
		ID: "call-1", Name: "probe", Arguments: json.RawMessage(`{}`),
	})
	if err != nil {
		t.Fatalf("Execute() error = %v, want structured result", err)
	}
	if !result.IsError {
		t.Fatal("result.IsError = false, want true")
	}
	assertErrorCode(t, result, tool.CodeToolPanic)
	if strings.Contains(result.Content, "top secret") {
		t.Errorf("panic value leaked to result: %s", result.Content)
	}
}

func TestExecuteCanceledContextIsNotReturnedToModel(t *testing.T) {
	registry := newRegistry(tool.Options{})
	probe := newFakeTool("probe", "agent")
	probe.execute = func(ctx context.Context, _ tool.Call) (tool.Result, error) {
		return tool.Result{}, ctx.Err()
	}
	registerAll(t, registry, probe)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := registry.Execute(ctx, tool.Call{
		ID: "call-1", Name: "probe", Arguments: json.RawMessage(`{}`),
	}); !model.IsCode(err, model.CodeCanceled) {
		t.Fatalf("Execute() = %v, want canceled", err)
	}
}

func TestExecuteArgumentsTooLarge(t *testing.T) {
	registry, _ := probeRegistry(t, emptyObjectSchema, tool.Options{MaxArgumentBytes: 32})
	result, err := registry.Execute(context.Background(), tool.Call{
		ID:        "call-1",
		Name:      "probe",
		Arguments: json.RawMessage(`{"message":"` + strings.Repeat("x", 100) + `"}`),
	})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if !result.IsError {
		t.Fatal("result.IsError = false, want true")
	}
	assertErrorCode(t, result, tool.CodeArgumentsTooLarge)
}

func TestExecuteTruncatesLongResults(t *testing.T) {
	registry, probe := probeRegistry(t, emptyObjectSchema, tool.Options{MaxResultRunes: 120})
	probe.execute = func(context.Context, tool.Call) (tool.Result, error) {
		return tool.Result{Content: strings.Repeat("a", 500)}, nil
	}
	result, err := registry.Execute(context.Background(), tool.Call{
		ID: "call-1", Name: "probe", Arguments: json.RawMessage(`{}`),
	})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if !strings.Contains(result.Content, "[truncated") {
		t.Errorf("result was not truncated: %q", result.Content)
	}
	if got := utf8.RuneCountInString(result.Content); got > 120 {
		t.Errorf("result length = %d runes, want <= 120", got)
	}
}

func TestExecuteRedactsSecretsFromResults(t *testing.T) {
	registry, probe := probeRegistry(t, emptyObjectSchema, tool.Options{})
	const secret = "sk-abcdefghijklmnopqrstuvwx"
	probe.execute = func(context.Context, tool.Call) (tool.Result, error) {
		return tool.Result{Content: "token is " + secret}, nil
	}
	result, err := registry.Execute(context.Background(), tool.Call{
		ID: "call-1", Name: "probe", Arguments: json.RawMessage(`{}`),
	})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if strings.Contains(result.Content, secret) {
		t.Errorf("secret leaked to tool result: %q", result.Content)
	}
	if !strings.Contains(result.Content, "[REDACTED]") {
		t.Errorf("result = %q, want redaction marker", result.Content)
	}
}

func TestExecuteConcurrentCalls(t *testing.T) {
	registry, _ := probeRegistry(t, emptyObjectSchema, tool.Options{})
	set := freeze(t, registry, "agent")

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				result, err := set.Execute(context.Background(), tool.Call{
					ID: "call-1", Name: "probe", Arguments: json.RawMessage(`{}`),
				})
				if err != nil || result.IsError {
					t.Errorf("Execute() = %#v, %v", result, err)
					return
				}
			}
		}()
	}
	wg.Wait()
}

type approvalProbe struct {
	*fakeTool
	required bool
	panics   bool
}

func (a *approvalProbe) RequiresApproval(context.Context, tool.Call) bool {
	if a.panics {
		panic("approval boom")
	}
	return a.required
}

func TestRequiresApproval(t *testing.T) {
	call := tool.Call{ID: "call-1", Name: "probe", Arguments: json.RawMessage(`{}`)}
	if tool.RequiresApproval(context.Background(), newFakeTool("probe", "agent"), call) {
		t.Error("tool without policy requires approval")
	}
	if !tool.RequiresApproval(context.Background(), &approvalProbe{fakeTool: newFakeTool("probe", "agent"), required: true}, call) {
		t.Error("policy result = false, want true")
	}
	if !tool.RequiresApproval(context.Background(), &approvalProbe{fakeTool: newFakeTool("probe", "agent"), panics: true}, call) {
		t.Error("panicking policy must fail closed")
	}
}

func TestExecuteToolErrorWrapsPlainError(t *testing.T) {
	registry, probe := probeRegistry(t, emptyObjectSchema, tool.Options{})
	probe.execute = func(context.Context, tool.Call) (tool.Result, error) {
		return tool.Result{}, errors.New("disk exploded")
	}
	result, err := registry.Execute(context.Background(), tool.Call{
		ID: "call-1", Name: "probe", Arguments: json.RawMessage(`{}`),
	})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if !result.IsError {
		t.Fatal("result.IsError = false, want true")
	}
	assertErrorCode(t, result, tool.CodeToolError)
	if !strings.Contains(result.Content, "disk exploded") {
		t.Errorf("result = %q, want tool error message", result.Content)
	}
}
