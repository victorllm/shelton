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

	preparer, ok := item.tool.(Preparer)
	if !ok {
		// Transitional compatibility for synthetic tools. v1.37-10 removes
		// this branch and rejects registrations without Preparer.
		return r.executeLegacy(ctx, item, call)
	}
	scope = r.trustedScope(ctx, scope)
	preparation, prepErr := preparer.Prepare(ctx, call, scope)
	if prepErr != nil {
		return r.mapToolError(ctx, call, prepErr)
	}
	if !reflect.DeepEqual(preparation.Descriptor, item.descriptor) {
		return newErrorResult(call, CodeToolError,
			"tool policy descriptor changed after registration", false), nil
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
		// Fail closed: an unconfigured registry never evaluates as allow.
		authorizer = policy.NewAuthorizer(nil)
	}
	decision, err := authorizer.Authorize(ctx, r.legacyRequestForInvocation(ctx, item, call, request))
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
	if decision.Code == "APPROVAL_TIMEOUT" {
		code = CodeApprovalTimeout
	} else if decision.Kind == policy.DecisionBlocked {
		code = CodeCommandBlocked
		if decision.Code != "" {
			code = ErrorCode(decision.Code)
		}
	} else if decision.Code == "APPROVAL_REQUIRED" {
		code = CodeApprovalRequired
	}
	message := strings.TrimSpace(decision.Reason)
	if message == "" {
		message = "operation was not approved"
	}
	return newErrorResult(call, code, message, false)
}

// legacyRequestForInvocation preserves the v1.36 analyzer behavior during the
// migration window. v1.37-07 replaces this adapter with the PolicyEngine.
func (r *Registry) legacyRequestForInvocation(ctx context.Context, item *frozenTool, call Call,
	request policy.PolicyRequest,
) policy.Request {
	legacy := legacyRequestFromV2(request)
	if provider, ok := item.tool.(PolicyRequestProvider); ok {
		if provided, err := provider.PolicyRequest(ctx, call); err == nil {
			legacy.IsShell = provided.IsShell
			legacy.Command = provided.Command
			legacy.Cwd = provided.Cwd
			legacy.ReadOnly = provided.ReadOnly
			legacy.RequiresApproval = provided.RequiresApproval
			if provided.AssessmentRisk != "" {
				legacy.AssessmentRisk = provided.AssessmentRisk
			}
			legacy.AssessmentSummary = provided.AssessmentSummary
		}
	}
	// Backend isolation is always supplied by the registry, never by the tool.
	legacy.Backend = request.Backend
	return legacy
}

// legacyRequestFromV2 adapts a V2 request to the transitional policy.Request.
// It is removed after the PolicyEngine cutover.
func legacyRequestFromV2(request policy.PolicyRequest) policy.Request {
	risk := policy.RiskSafe
	requiresApproval := false
	for _, capability := range request.Descriptor.Capabilities {
		if capability.ResourceKind == "command" {
			risk = policy.RiskDangerous
		}
	}
	if request.Resources.MCP != nil {
		requiresApproval = true
		risk = policy.RiskDangerous
	}
	if request.Descriptor.ReadOnly {
		requiresApproval = false
	}
	return policy.Request{
		SessionID: request.Scope.SessionID, TurnID: request.Scope.TurnID,
		ToolCallID: request.ToolCallID, ToolName: request.ToolName, Toolset: request.Toolset,
		IsShell: request.Resources.Command != "", Command: request.Resources.Command,
		Cwd: request.Resources.Cwd, ReadOnly: request.Descriptor.ReadOnly,
		RequiresApproval: requiresApproval, AssessmentRisk: risk,
		Backend: request.Backend,
	}
}
