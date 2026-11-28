package tooltest_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"shelton/internal/model"
	"shelton/internal/tool"
	"shelton/internal/tool/tooltest"
)

func TestEchoExecute(t *testing.T) {
	tests := []struct {
		name    string
		args    map[string]any
		message string
		length  int
	}{
		{name: "plain", args: map[string]any{"message": "hello"}, message: "hello", length: 5},
		{name: "upper case", args: map[string]any{"message": "hello", "uppercase": true}, message: "HELLO", length: 5},
		{name: "unicode runes", args: map[string]any{"message": "héllo", "uppercase": true}, message: "HÉLLO", length: 5},
		{name: "empty message", args: map[string]any{"message": ""}, message: "", length: 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			call, err := model.NewToolCall("call-1", "echo", test.args)
			if err != nil {
				t.Fatalf("NewToolCall() error = %v", err)
			}
			result, err := (&tooltest.Echo{}).Execute(context.Background(), call)
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			var echoed struct {
				Message string `json:"message"`
				Length  int    `json:"length"`
			}
			if err := json.Unmarshal([]byte(result.Content), &echoed); err != nil {
				t.Fatalf("unmarshal result: %v", err)
			}
			if echoed.Message != test.message || echoed.Length != test.length {
				t.Errorf("echoed = %#v, want %q/%d", echoed, test.message, test.length)
			}
		})
	}
}

func TestEchoExecuteRejectsMalformedArguments(t *testing.T) {
	_, err := (&tooltest.Echo{}).Execute(context.Background(), tool.Call{
		ID: "call-1", Name: "echo", Arguments: json.RawMessage(`{`),
	})
	var toolErr *tool.Error
	if !errors.As(err, &toolErr) || toolErr.Code != tool.CodeInvalidArguments {
		t.Fatalf("Execute() = %v, want INVALID_ARGUMENTS", err)
	}
}

func TestEchoMetadata(t *testing.T) {
	echo := &tooltest.Echo{}
	if got := echo.Name(); got != "echo" {
		t.Errorf("Name() = %q, want echo", got)
	}
	if got := echo.Toolset(); got != "agent" {
		t.Errorf("Toolset() = %q, want agent", got)
	}
	if !echo.IsAvailable(context.Background()) {
		t.Error("IsAvailable() = false, want true")
	}
	if echo.Description() == "" || len(echo.Schema()) == 0 {
		t.Error("Echo has an empty description or schema")
	}
}
