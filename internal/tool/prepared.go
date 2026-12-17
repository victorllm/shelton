package tool

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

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
		ToolName   string
		Toolset    string
		Descriptor policy.Descriptor
		Resources  policy.Resources
		Backend    policy.BackendCapabilities
		ConfigRev  uint64
	}{
		Scope: request.Scope, ToolName: request.ToolName, Toolset: request.Toolset,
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

// Invoke runs one tool through the prepared-operation path. During migration,
// tools without Preparer fall back to the legacy Execute path; v1.37-10 removes
// that compatibility path.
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
	preparer, ok := item.tool.(Preparer)
	if !ok {
		return r.Execute(ctx, call)
	}
	preparation, err := preparer.Prepare(ctx, call, scope)
	if err != nil {
		return Result{}, err
	}
	request := policy.PolicyRequest{
		Scope: scope, ToolName: call.Name, Toolset: item.toolset,
		Descriptor: preparation.Descriptor, Resources: preparation.Resources,
		Backend: scopeBackend(scope), ConfigRevision: scope.ConfigRevision,
	}
	request.RequestHash, err = RequestHash(request)
	if err != nil {
		return Result{}, err
	}
	if len(preparation.Descriptor.Capabilities) == 0 {
		return newErrorResult(call, CodeToolError, "tool has no policy descriptor", false), nil
	}
	authorizer := r.options.Policy
	if authorizer == nil {
		authorizer = policy.NewAuthorizer(nil)
	}
	decision, err := authorizer.Authorize(ctx, legacyRequestFromV2(request))
	if err != nil {
		return Result{}, toolContextError(operationExecute, err)
	}
	if decision.Kind != policy.DecisionAllow {
		code := CodeApprovalDenied
		switch decision.Kind {
		case policy.DecisionBlocked:
			code = CodeCommandBlocked
		case policy.DecisionRequireApproval:
			code = CodeApprovalRequired
		}
		if decision.Code == "APPROVAL_TIMEOUT" {
			code = CodeApprovalTimeout
		}
		return newErrorResult(call, code, strings.TrimSpace(decision.Reason), false), nil
	}
	if preparation.run == nil {
		return newErrorResult(call, CodeToolError, "tool preparation has no execution closure", false), nil
	}
	result, err := preparation.run(ctx)
	if err != nil {
		code, message, retryable := toolErrorDetails(err)
		return newErrorResult(call, code, message, retryable), nil
	}
	return finalizeResult(ctx, r.options, call, result), nil
}

func scopeBackend(scope policy.ExecutionScope) policy.BackendCapabilities { return scope.Backend }

// legacyRequestFromV2 adapts a V2 request to the transitional policy.Request.
// It is removed after the PolicyEngine cutover.
func legacyRequestFromV2(request policy.PolicyRequest) policy.Request {
	risk := policy.RiskSafe
	requiresApproval := false
	for _, capability := range request.Descriptor.Capabilities {
		if capability.ResourceKind == "command" {
			risk = policy.RiskDangerous
		}
		if request.Descriptor.Destructive {
			requiresApproval = true
		}
	}
	if request.Resources.MCP != nil {
		requiresApproval = true
	}
	if request.Descriptor.ReadOnly {
		requiresApproval = false
	}
	return policy.Request{
		SessionID: request.Scope.SessionID, TurnID: request.Scope.TurnID,
		ToolName: request.ToolName, Toolset: request.Toolset,
		IsShell: request.Resources.Command != "", Command: request.Resources.Command,
		Cwd: request.Resources.Cwd, ReadOnly: request.Descriptor.ReadOnly,
		RequiresApproval: requiresApproval, AssessmentRisk: risk,
		Backend: request.Backend,
	}
}
