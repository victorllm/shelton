package tool

import (
	"context"
	"reflect"

	"shelton/internal/policy"
)

// ExecutionBinding is the immutable resource decision attached to an
// authorized tool execution context. The execution closure must use exactly
// these normalized resources; execution may tighten a decision, never widen it.
type ExecutionBinding struct {
	Scope       policy.ExecutionScope
	Resources   policy.Resources
	RequestHash string
	// OnViolation is called when execution detects a policy mismatch. It only
	// increments bounded metrics and never changes the fail-closed result.
	OnViolation func()
}

type executionBindingKey struct{}

// WithExecutionBinding attaches the authorized resources to ctx.
func WithExecutionBinding(ctx context.Context, binding ExecutionBinding) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, executionBindingKey{}, binding)
}

// ExecutionBindingFromContext returns the binding attached by Registry.Invoke.
func ExecutionBindingFromContext(ctx context.Context) (ExecutionBinding, bool) {
	if ctx == nil {
		return ExecutionBinding{}, false
	}
	binding, ok := ctx.Value(executionBindingKey{}).(ExecutionBinding)
	return binding, ok
}

// VerifyExecutionResources checks that the execution closure is operating on
// the exact normalized resources the policy gate authorized. Any mismatch is a
// SECURITY_VIOLATION and fails closed.
func VerifyExecutionResources(ctx context.Context, expected policy.Resources) error {
	binding, ok := ExecutionBindingFromContext(ctx)
	if !ok || binding.RequestHash == "" {
		return NewError(CodeSecurityViolation, "tool execution has no policy binding")
	}
	notify := func() {
		if binding.OnViolation != nil {
			defer func() { _ = recover() }()
			binding.OnViolation()
		}
	}
	if session := SessionFromContext(ctx); session != "" && binding.Scope.SessionID != "" && binding.Scope.SessionID != session {
		notify()
		return NewError(CodeSecurityViolation, "execution session does not match the authorized scope")
	}
	if !reflect.DeepEqual(binding.Resources, expected) {
		notify()
		return NewError(CodeSecurityViolation, "execution resources do not match the authorized policy request")
	}
	return nil
}
