package model

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestTypedErrors(t *testing.T) {
	err := NewError(CodeTool, "tool.run", "failed")
	if err.Code != CodeTool || err.Op != "tool.run" || err.Message != "failed" {
		t.Fatalf("error = %+v", err)
	}
	if !IsCode(err, CodeTool) || CodeOf(err) != CodeTool {
		t.Fatal("code helpers failed")
	}
	if IsCode(err, CodeProvider) {
		t.Fatal("IsCode matched wrong code")
	}
	if IsRetryable(err) {
		t.Fatal("unexpected retryable")
	}

	wrapped := WrapError(CodeProvider, "provider.stream", err)
	if !IsCode(wrapped, CodeProvider) {
		t.Fatalf("wrapped error code = %q", CodeOf(wrapped))
	}
	if !errors.Is(wrapped, err) {
		t.Fatal("wrapped error does not unwrap")
	}
	if !strings.Contains(wrapped.Error(), "provider.stream") || !strings.Contains(wrapped.Error(), "tool.run") {
		t.Fatalf("wrapped error = %q", wrapped.Error())
	}

	if WrapError(CodeTool, "x", nil) != nil {
		t.Fatal("WrapError(nil) is non-nil")
	}
	if WrapErrorf(CodeTool, "x", nil, "ignored") != nil {
		t.Fatal("WrapErrorf(nil) is non-nil")
	}
}

func TestRetryableError(t *testing.T) {
	err := NewError(CodeProvider, "provider.stream", "temporary")
	err.Retryable = true
	if !IsRetryable(err) {
		t.Fatal("IsRetryable = false")
	}
	if IsRetryable(nil) {
		t.Fatal("IsRetryable(nil) = true")
	}
}

func TestErrorJSONDoesNotIncludeUnderlyingError(t *testing.T) {
	err := &Error{
		Code: CodeSecurity,
		Op:   "security.scan",
		Err:  errors.New("token=secret"),
	}
	raw, marshalErr := json.Marshal(err)
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	if strings.Contains(string(raw), "secret") {
		t.Fatalf("error JSON leaked underlying error: %s", raw)
	}
	if !strings.Contains(string(raw), "security_error") {
		t.Fatalf("error JSON missing code: %s", raw)
	}
}
