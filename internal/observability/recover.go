package observability

import (
	"fmt"
	"log/slog"
	"runtime/debug"
)

// PanicError is returned when a panic is recovered at a session or tool
// boundary. Stack contains the captured goroutine stack for diagnostics.
type PanicError struct {
	Value any
	Stack []byte
}

func (e *PanicError) Error() string {
	return "panic recovered: " + RedactString(fmt.Sprint(e.Value))
}

// Unwrap exposes an underlying error panic value, if any.
func (e *PanicError) Unwrap() error {
	if err, ok := e.Value.(error); ok {
		return err
	}
	return nil
}

// Recover converts a value returned by recover() into a *PanicError, logs it
// (redacted), and returns it. It must be called from a deferred function with
// the result of recover(); it does not call recover itself:
//
//	defer func() {
//		if value := recover(); value != nil {
//			err = observability.Recover(value, logger, "tool")
//		}
//	}()
//
// A nil value returns nil.
func Recover(value any, logger *slog.Logger, component string) error {
	if value == nil {
		return nil
	}

	panicErr := &PanicError{
		Value: value,
		Stack: debug.Stack(),
	}
	if logger != nil {
		logger.Error(
			"panic recovered",
			Component(component),
			Err(panicErr),
			slog.String("stack", string(panicErr.Stack)),
		)
	}
	return panicErr
}

// Protect runs fn and converts a panic into a *PanicError. It is a convenience
// wrapper for session and tool boundaries that prefer not to write their own
// deferred recover block.
func Protect(logger *slog.Logger, component string, fn func() error) (err error) {
	defer func() {
		if value := recover(); value != nil {
			err = Recover(value, logger, component)
		}
	}()
	return fn()
}
