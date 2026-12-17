package tool

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"

	"shelton/internal/observability"
	"shelton/internal/policy"
)

// Preparation is the fact-only output of a tool's Prepare phase. The execution
// closure is package-private and can only be invoked by Registry.Invoke after
// PolicyEngine authorization.
type Preparation struct {
	Descriptor policy.Descriptor
	Resources  policy.Resources
	run        func(context.Context) (Result, error)
}

// NewPreparation constructs a preparation for a tool. The closure is retained
// privately; callers cannot execute it directly.
func NewPreparation(descriptor policy.Descriptor, resources policy.Resources,
	run func(context.Context) (Result, error),
) Preparation {
	return Preparation{Descriptor: descriptor, Resources: resources, run: run}
}

// Preparer is implemented by tools that describe normalized resources before
// execution.
type Preparer interface {
	Prepare(ctx context.Context, call Call, scope policy.ExecutionScope) (Preparation, error)
}

// RequestHash computes a stable hash over the policy request and normalized
// resources. The invoker rejects a decision whose hash does not match the
// prepared operation.
func RequestHash(request policy.PolicyRequest) (string, error) {
	canonical := struct {
		Scope      policy.ExecutionScope
		ToolCallID string
		ToolName   string
		Toolset    string
		Descriptor policy.Descriptor
		Resources  policy.Resources
		Backend    policy.BackendCapabilities
		ConfigRev  uint64
	}{
		Scope: request.Scope, ToolCallID: request.ToolCallID,
		ToolName: request.ToolName, Toolset: request.Toolset,
		Descriptor: request.Descriptor, Resources: request.Resources,
		Backend: request.Backend, ConfigRev: request.ConfigRevision,
	}
	raw, err := json.Marshal(canonical)
	if err != nil {
		return "", fmt.Errorf("hash policy request: %w", err)
	}
	sum := sha256.Sum256(raw)
	return "ph_" + hex.EncodeToString(sum[:]), nil
}

// Invoke runs one tool through the prepared-operation path. The scope carries
// trusted identity supplied by the execution stack; the registry overwrites
// backend and workspace fields from its own immutable options so a caller or
// tool cannot forge isolation capabilities.
func (r *Registry) Invoke(ctx context.Context, call Call, scope policy.ExecutionScope) (Result, error) {
	if err := validateCallIdentity(ctx, call); err != nil {
		return Result{}, err
	}
	if err := ctx.Err(); err != nil {
		return Result{}, toolContextError(operationExecute, err)
	}
	r.mu.RLock()
	item, ok := r.tools[call.Name]
	r.mu.RUnlock()
	if !ok {
		return newErrorResult(call, CodeUnknownTool,
			fmt.Sprintf("tool %q is not registered", call.Name), false), nil
	}
	if !r.isAvailable(ctx, item) {
		return newErrorResult(call, CodeUnknownTool,
			fmt.Sprintf("tool %q is not available", call.Name), false), nil
	}
	frozen := &frozenTool{tool: item.tool, schema: item.schema, descriptor: item.descriptor}
	return r.invokeFrozen(ctx, frozen, call, scope)
}

func (r *Registry) invokeFrozen(ctx context.Context, item *frozenTool, call Call,
	scope policy.ExecutionScope,
) (result Result, err error) {
	defer func() {
		if value := recover(); value != nil {
			_ = observability.Recover(value, r.options.Logger, componentName)
			result = newErrorResult(call, CodeToolPanic, "tool panicked", false)
			err = nil
		}
	}()

	if len(call.Arguments) > r.options.MaxArgumentBytes {
		return newErrorResult(call, CodeArgumentsTooLarge,
			fmt.Sprintf("arguments exceed %d bytes", r.options.MaxArgumentBytes), false), nil
	}
	if validationErr := validateArguments(item.schema, call.Arguments); validationErr != nil {
		return newErrorResult(call, CodeInvalidArguments, validationErr.Error(), false), nil
	}

	scope = r.trustedScope(ctx, scope)
	var preparation Preparation
	if preparer, ok := item.tool.(Preparer); ok {
		preparation, err = preparer.Prepare(ctx, call, scope)
		if err != nil {
			return r.mapToolError(ctx, call, err)
		}
		if !reflect.DeepEqual(preparation.Descriptor, item.descriptor) {
			return newErrorResult(call, CodeToolError,
				"tool policy descriptor changed after registration", false), nil
		}
	} else {
		// Transitional synthetic preparation for legacy test tools. The
		// frozen descriptor still governs policy; v1.37-10 rejects tools that
		// do not implement Preparer at registration time.
		preparation = Preparation{
			Descriptor: item.descriptor, Resources: policy.Resources{},
			run: func(runCtx context.Context) (Result, error) {
				return item.tool.Execute(runCtx, call)
			},
		}
	}
	request := policy.PolicyRequest{
		Scope: scope, ToolCallID: call.ID, ToolName: call.Name, Toolset: item.toolset,
		Descriptor: item.descriptor, Resources: preparation.Resources,
		Backend: r.options.Backend, ConfigRevision: requestConfigRevision(scope, r.options),
	}
	request.RequestHash, err = RequestHash(request)
	if err != nil {
		return Result{}, err
	}
	if err := request.Validate(); err != nil {
		return newErrorResult(call, CodeToolError, "policy request is invalid", false), nil
	}

	authorizer := r.options.Policy
	if authorizer == nil {
		// Never bypass policy: the baseline engine evaluates every call and
		// denies anything that requires approval without a frontend.
		authorizer = policy.DefaultEngine(nil)
	}
	decision, err := authorizer.Authorize(ctx, request)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return Result{}, toolContextError(operationExecute, ctxErr)
		}
		return newErrorResult(call, CodeToolError, "policy evaluation failed", false), nil
	}
	if decision.Kind != policy.DecisionAllow {
		return policyDecisionError(call, decision), nil
	}
	if preparation.run == nil {
		return newErrorResult(call, CodeToolError, "tool preparation has no execution closure", false), nil
	}
	execCtx := policy.WithEvaluated(ctx)
	result, err = preparation.run(execCtx)
	if err != nil {
		return r.mapToolError(ctx, call, err)
	}
	return finalizeResult(ctx, r.options, call, result), nil
}

func (r *Registry) trustedScope(ctx context.Context, scope policy.ExecutionScope) policy.ExecutionScope {
	if sessionID := SessionFromContext(ctx); sessionID != "" {
		scope.SessionID = sessionID
	}
	if turnID := TurnFromContext(ctx); turnID != "" {
		scope.TurnID = turnID
	}
	if scope.Workspace == "" {
		scope.Workspace = r.options.Workspace
	}
	if r.options.ConfigRevision != 0 {
		scope.ConfigRevision = r.options.ConfigRevision
	}
	if r.options.Backend.Kind != "" {
		scope.Backend = r.options.Backend
	} else if scope.Backend.Kind == "" {
		scope.Backend = policy.HostBackend()
	}
	if r.options.Headless {
		scope.Headless = true
	}
	return scope
}

func requestConfigRevision(scope policy.ExecutionScope, options Options) uint64 {
	if options.ConfigRevision != 0 {
		return options.ConfigRevision
	}
	return scope.ConfigRevision
}

func (r *Registry) mapToolError(ctx context.Context, call Call, err error) (Result, error) {
	if err == nil {
		return Result{}, nil
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return Result{}, toolContextError(operationExecute, ctxErr)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return Result{}, toolContextError(operationExecute, err)
	}
	code, message, retryable := toolErrorDetails(err)
	r.options.Logger.Warn("tool call failed",
		observability.Component(componentName),
		observability.ToolName(call.Name),
		observability.ToolCallID(call.ID),
		slog.String("code", string(code)),
	)
	return newErrorResult(call, code, message, retryable), nil
}

func policyDecisionError(call Call, decision policy.Decision) Result {
	code := CodeApprovalDenied
	switch decision.Code {
	case "APPROVAL_TIMEOUT":
		code = CodeApprovalTimeout
	case "APPROVAL_REQUIRED":
		code = CodeApprovalRequired
	case "APPROVAL_DENIED", "APPROVAL_FAILED", "":
		if decision.Kind == policy.DecisionBlocked {
			code = CodeCommandBlocked
		}
	default:
		if decision.Kind == policy.DecisionBlocked || decision.Kind == policy.DecisionDeny {
			code = ErrorCode(decision.Code)
		}
	}
	if decision.Kind == policy.DecisionBlocked && code == CodeApprovalDenied {
		code = CodeCommandBlocked
	}
	message := strings.TrimSpace(decision.Reason)
	if message == "" {
		if decision.Kind == policy.DecisionBlocked {
			message = "operation was blocked by policy"
		} else {
			message = "operation was not approved"
		}
	}
	return newErrorResult(call, code, message, false)
}
