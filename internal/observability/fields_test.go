package observability

import (
	"errors"
	"log/slog"
	"testing"
)

func TestFieldHelpers(t *testing.T) {
	cases := []struct {
		attr  slog.Attr
		key   string
		value string
	}{
		{Component("agent"), FieldComponent, "agent"},
		{SessionID("sess-1"), FieldSessionID, "sess-1"},
		{TurnID("turn-1"), FieldTurnID, "turn-1"},
		{ToolCallID("call-1"), FieldToolCallID, "call-1"},
		{ToolName("terminal"), FieldToolName, "terminal"},
	}
	for _, tc := range cases {
		if tc.attr.Key != tc.key || tc.attr.Value.String() != tc.value {
			t.Errorf("attr = (%q, %q), want (%q, %q)", tc.attr.Key, tc.attr.Value.String(), tc.key, tc.value)
		}
	}
}

func TestErrField(t *testing.T) {
	attr := Err(errors.New("password=secret"))
	if attr.Key != FieldError {
		t.Fatalf("key = %q, want %q", attr.Key, FieldError)
	}
	if attr.Value.String() == "password=secret" {
		t.Fatal("Err did not redact the error")
	}
	if attr := Err(nil); attr.Value.String() != "" {
		t.Fatalf("Err(nil) = %v", attr)
	}
}
