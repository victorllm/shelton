package observability

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestRecoverReturnsRedactedPanicError(t *testing.T) {
	var buf bytes.Buffer
	logger, _, err := NewLogger(LoggerOptions{Level: "debug", Format: "text", Writer: &buf})
	if err != nil {
		t.Fatalf("NewLogger: %v", err)
	}

	got := func() (err error) {
		defer func() {
			if value := recover(); value != nil {
				err = Recover(value, logger, "tool")
			}
		}()
		panic("panic token=panic-secret")
	}()

	if got == nil {
		t.Fatal("Recover returned nil")
	}
	if !strings.Contains(got.Error(), "panic recovered") {
		t.Fatalf("error = %q", got)
	}
	if strings.Contains(got.Error(), "panic-secret") {
		t.Fatalf("panic error leaked secret: %v", got)
	}
	var panicErr *PanicError
	if !errors.As(got, &panicErr) {
		t.Fatalf("error type = %T, want *PanicError", got)
	}
	if len(panicErr.Stack) == 0 {
		t.Fatal("PanicError.Stack is empty")
	}
	if strings.Contains(buf.String(), "panic-secret") {
		t.Fatalf("panic log leaked secret:\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), "panic recovered") {
		t.Fatalf("panic log missing message:\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), "stack=") {
		t.Fatalf("panic log missing stack:\n%s", buf.String())
	}
}

func TestRecoverWithoutPanic(t *testing.T) {
	if err := Recover(nil, nil, "session"); err != nil {
		t.Fatalf("Recover(nil) = %v, want nil", err)
	}
}

func TestProtectWithoutPanic(t *testing.T) {
	if err := Protect(nil, "session", func() error { return nil }); err != nil {
		t.Fatalf("Protect = %v, want nil", err)
	}
}

func TestProtectRecoversPanic(t *testing.T) {
	err := Protect(nil, "session", func() error {
		panic("token=protect-secret")
	})
	if err == nil {
		t.Fatal("Protect returned nil")
	}
	if strings.Contains(err.Error(), "protect-secret") {
		t.Fatalf("Protect leaked secret: %v", err)
	}
}

func TestRecoverUnwrapsErrorPanic(t *testing.T) {
	base := errors.New("base token=base-secret")
	got := func() (err error) {
		defer func() {
			if value := recover(); value != nil {
				err = Recover(value, nil, "session")
			}
		}()
		panic(base)
	}()

	var panicErr *PanicError
	if !errors.As(got, &panicErr) {
		t.Fatalf("error type = %T, want *PanicError", got)
	}
	if !errors.Is(got, base) {
		t.Fatalf("errors.Is(got, base) = false; got = %v", got)
	}
	if strings.Contains(got.Error(), "base-secret") {
		t.Fatalf("panic error leaked secret: %v", got)
	}
}
