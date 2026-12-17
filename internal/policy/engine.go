package policy

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

// PolicyAuthorizer is the single V2 policy decision interface used by the tool
// registry. Every invocation must pass through Authorize before execution.
type PolicyAuthorizer interface {
	Authorize(ctx context.Context, request PolicyRequest) (Decision, error)
}

// DecisionRecord is the canonical, secret-free policy audit projection. It
// intentionally contains no raw command, path, URL query or argument text.
type DecisionRecord struct {
	ID                  string
	SessionID           string
	TurnID              string
	ToolCallID          string
	ToolName            string
	Toolset             string
	Decision            DecisionKind
	RuleID              string
	ReasonCode          string
	Risk                Risk
	RequestHash         string
	ApprovalID          string
	ConfigRevision      uint64
	ToolSnapshotVersion uint64
	BackendKind         BackendKind
}

// DecisionSink receives exactly one canonical policy decision per Authorize
// call. Implementations must be safe for concurrent use.
type DecisionSink interface {
	RecordPolicyDecision(ctx context.Context, record DecisionRecord)
}

// EngineConfig configures the unique policy evaluation pipeline. Evaluators
// are independent rule families; aggregation is monotonic.
type EngineConfig struct {
	Evaluators []RuleEvaluator
	Approvals  ApprovalDecider
	Decisions  DecisionSink
	Metrics    Metrics
	NewID      func(prefix string) (string, error)
}

// Engine is the single policy decision point. It evaluates facts, applies
// backend isolation only to waivable approvals, invokes the approval service
// solely for approval interaction, and records one audit decision per call.
type Engine struct {
	evaluators []RuleEvaluator
	approvals  ApprovalDecider
	decisions  DecisionSink
	metrics    Metrics
	newID      func(string) (string, error)
}

// NewEngine creates an immutable engine.
func NewEngine(config EngineConfig) *Engine {
	newID := config.NewID
	if newID == nil {
		newID = randomPolicyID
	}
	return &Engine{
		evaluators: append([]RuleEvaluator(nil), config.Evaluators...),
		approvals:  config.Approvals,
		decisions:  config.Decisions,
		metrics:    config.Metrics,
		newID:      newID,
	}
}

// DefaultRuleEvaluators returns the production baseline evaluator order. Hard
// blocks always win through monotonic aggregation.
func DefaultRuleEvaluators() []RuleEvaluator {
	return []RuleEvaluator{
		ShellRiskEvaluator{},
		PathEvaluator{},
		WebPolicyEvaluator{},
		MCPPolicyEvaluator{},
		ApprovalPolicyEvaluator{},
		BuiltinToolEvaluator{},
	}
}

// DefaultEngine builds a fail-closed baseline engine with no approval UI. It
// is used by test registries and as an explicit fallback, never as an allow
// bypass: unrecognized capabilities are denied.
func DefaultEngine(approvals ApprovalDecider) *Engine {
	return NewEngine(EngineConfig{Evaluators: DefaultRuleEvaluators(), Approvals: approvals})
}

// BackendIsolationEvaluator applies container isolation to approval
// requirements explicitly marked waivable. Hard blocks and explicit denies
// never reach this stage; SSH has no suppression capability.
type BackendIsolationEvaluator struct{}

// Apply returns a possibly waived decision.
func (BackendIsolationEvaluator) Apply(decision Decision, chosen Constraint, backend BackendCapabilities) Decision {
	if decision.Kind != DecisionRequireApproval || !chosen.WaivableByIsolation {
		return decision
	}
	waived := WaiveHostApproval(decision, backend, true)
	if waived.Kind == DecisionAllow {
		waived.Code = "ISOLATION_WAIVED"
		waived.RuleID = chosen.RuleID
	}
	return waived
}

// Preview evaluates the policy pipeline without approval interaction or audit
// recording. It is used by shadow comparison; it never prompts a user.
func (e *Engine) Preview(ctx context.Context, request PolicyRequest) (Decision, error) {
	if ctx == nil {
		return Decision{Kind: DecisionDeny, Risk: RiskDangerous, Code: "POLICY_INVALID_REQUEST",
			Reason: "policy context is nil"}, nil
	}
	if err := ctx.Err(); err != nil {
		return Decision{}, err
	}
	if err := request.Validate(); err != nil {
		return Decision{Kind: DecisionDeny, Risk: RiskDangerous, Code: "POLICY_INVALID_REQUEST",
			Reason: "policy request is invalid", RequestHash: request.RequestHash}, nil
	}
	if e == nil {
		return Decision{Kind: DecisionDeny, Risk: RiskDangerous, Code: "POLICY_UNAVAILABLE",
			Reason: "policy engine is not configured"}, nil
	}
	decision, _, err := e.evaluateCore(ctx, request)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return Decision{}, ctxErr
		}
		return Decision{Kind: DecisionDeny, Risk: RiskDangerous, Code: "POLICY_EVALUATION_ERROR",
			Reason: "policy evaluation failed", RequestHash: request.RequestHash}, nil
	}
	decision.RequestHash = request.RequestHash
	return decision, nil
}

// Authorize implements PolicyAuthorizer.
func (e *Engine) Authorize(ctx context.Context, request PolicyRequest) (Decision, error) {
	decisionID, idErr := e.identifier("pd_")
	if idErr != nil {
		decisionID = "pd_unavailable"
	}
	if ctx == nil {
		return Decision{Kind: DecisionDeny, Risk: RiskDangerous, Code: "POLICY_INVALID_REQUEST",
			Reason: "policy context is nil", DecisionID: decisionID}, nil
	}
	if err := ctx.Err(); err != nil {
		return Decision{}, err
	}
	if err := request.Validate(); err != nil {
		return e.finish(ctx, request, Decision{
			DecisionID: decisionID, Kind: DecisionDeny, Risk: RiskDangerous,
			Code: "POLICY_INVALID_REQUEST", Reason: "policy request is invalid",
			RequestHash: request.RequestHash,
		}), nil
	}
	if e == nil {
		return Decision{Kind: DecisionDeny, Risk: RiskDangerous, Code: "POLICY_UNAVAILABLE",
			Reason: "policy engine is not configured", DecisionID: decisionID}, nil
	}

	decision, _, err := e.evaluateCore(ctx, request)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return Decision{}, ctxErr
		}
		return e.finish(ctx, request, Decision{
			DecisionID: decisionID, Kind: DecisionDeny, Risk: RiskDangerous,
			Code: "POLICY_EVALUATION_ERROR", Reason: "policy evaluation failed",
			RequestHash: request.RequestHash,
		}), nil
	}
	decision.DecisionID = decisionID
	decision.RequestHash = request.RequestHash

	if decision.Kind == DecisionRequireApproval {
		if e.approvals == nil {
			decision = Decision{
				DecisionID: decisionID, Kind: DecisionDeny, Risk: decision.Risk,
				Code: "APPROVAL_REQUIRED", RuleID: decision.RuleID,
				Reason:      "approval is required but no approval frontend is available",
				RequestHash: request.RequestHash,
			}
		} else {
			approvalID, err := e.identifier("ap_")
			if err != nil {
				approvalID = decisionID
			}
			readOnly := request.Descriptor.ReadOnly
			if request.Resources.MCP != nil {
				readOnly = request.Resources.MCP.ReadOnly
			}
			ticket := ApprovalTicket{
				ID: approvalID, Scope: request.Scope, ToolName: request.ToolName,
				ToolCallID: request.ToolCallID, Command: request.Resources.Command,
				Cwd: request.Resources.Cwd, Risk: decision.Risk,
				ReadOnly: readOnly,
				IsShell:  hasResourceKind(request.Descriptor, "command"),
				Reasons:  []string{decision.RuleID}, Summary: decision.Reason,
				RequestHash: request.RequestHash,
			}
			approvalStarted := time.Now()
			outcome, err := e.approvals.Decide(ctx, ticket)
			if e.metrics != nil {
				func() {
					defer func() { _ = recover() }()
					e.metrics.ObservePolicyApprovalWait(string(decision.Kind), time.Since(approvalStarted))
				}()
			}
			if err != nil {
				if ctxErr := ctx.Err(); ctxErr != nil {
					return Decision{}, ctxErr
				}
				decision = Decision{
					DecisionID: decisionID, Kind: DecisionDeny, Risk: decision.Risk,
					Code: "APPROVAL_FAILED", RuleID: decision.RuleID,
					Reason: "approval service failed", RequestHash: request.RequestHash,
				}
			} else {
				decision = outcomeDecision(outcome, decision, approvalID, request.RequestHash)
			}
		}
	}
	return e.finish(ctx, request, decision), nil
}

func (e *Engine) evaluateCore(ctx context.Context, request PolicyRequest) (Decision, Constraint, error) {
	var constraints []Constraint
	for _, evaluator := range e.evaluators {
		if evaluator == nil {
			continue
		}
		items, err := evaluator.Evaluate(ctx, request)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return Decision{}, Constraint{}, ctxErr
			}
			return Decision{}, Constraint{}, err
		}
		constraints = append(constraints, items...)
	}
	decision, chosen := AggregateConstraintsWithMeta(constraints)
	if decision.Kind == DecisionRequireApproval {
		decision = (BackendIsolationEvaluator{}).Apply(decision, chosen, request.Backend)
	}
	if decision.Kind == DecisionRequireApproval && request.Scope.Headless {
		decision = Decision{
			Kind: DecisionDeny, Risk: decision.Risk,
			Code: "APPROVAL_REQUIRED", RuleID: decision.RuleID,
			Reason: "approval is required in headless mode", RequestHash: request.RequestHash,
		}
	}
	return decision, chosen, nil
}

func outcomeDecision(outcome ApprovalOutcome, base Decision, fallbackID, hash string) Decision {
	approvalID := strings.TrimSpace(outcome.ApprovalID)
	if approvalID == "" {
		approvalID = fallbackID
	}
	switch {
	case outcome.Blocked || strings.EqualFold(outcome.Decision, "blocked"):
		reason := strings.TrimSpace(outcome.Reason)
		if reason == "" {
			reason = "operation was blocked"
		}
		return Decision{
			DecisionID: base.DecisionID, Kind: DecisionBlocked, Risk: RiskBlocked,
			Reason: reason, Code: "COMMAND_BLOCKED", RuleID: base.RuleID,
			ApprovalID: approvalID, RequestHash: hash,
		}
	case outcome.Allowed:
		reason := strings.TrimSpace(outcome.Reason)
		if reason == "" {
			reason = "operation was approved"
		}
		return Decision{
			DecisionID: base.DecisionID, Kind: DecisionAllow, Risk: base.Risk,
			Reason: reason, RuleID: base.RuleID, ApprovalID: approvalID, RequestHash: hash,
		}
	case outcome.Timeout || strings.EqualFold(outcome.Decision, "timeout"):
		return Decision{
			DecisionID: base.DecisionID, Kind: DecisionDeny, Risk: base.Risk,
			Reason: "approval timed out", Code: "APPROVAL_TIMEOUT", RuleID: base.RuleID,
			ApprovalID: approvalID, RequestHash: hash,
		}
	default:
		reason := strings.TrimSpace(outcome.Reason)
		if reason == "" {
			reason = "operation was not approved"
		}
		return Decision{
			DecisionID: base.DecisionID, Kind: DecisionDeny, Risk: base.Risk,
			Reason: reason, Code: "APPROVAL_DENIED", RuleID: base.RuleID,
			ApprovalID: approvalID, RequestHash: hash,
		}
	}
}

func (e *Engine) finish(ctx context.Context, request PolicyRequest, decision Decision) Decision {
	if decision.DecisionID == "" {
		decision.DecisionID, _ = e.identifier("pd_")
	}
	if decision.RequestHash == "" {
		decision.RequestHash = request.RequestHash
	}
	if e != nil && e.metrics != nil {
		func() {
			defer func() { _ = recover() }()
			e.metrics.ObservePolicyDecision(string(decision.Kind), string(decision.Risk), decision.RuleID)
		}()
	}
	if e != nil && e.decisions != nil {
		record := DecisionRecord{
			ID: decision.DecisionID, SessionID: request.Scope.SessionID,
			TurnID: request.Scope.TurnID, ToolCallID: request.ToolCallID,
			ToolName: request.ToolName, Toolset: request.Toolset,
			Decision: decision.Kind, RuleID: decision.RuleID,
			ReasonCode: decision.Code, Risk: decision.Risk,
			RequestHash: request.RequestHash, ApprovalID: decision.ApprovalID,
			ConfigRevision:      request.ConfigRevision,
			ToolSnapshotVersion: request.Scope.ToolSnapshotVersion,
			BackendKind:         request.Backend.Kind,
		}
		func() {
			defer func() { _ = recover() }()
			e.decisions.RecordPolicyDecision(ctx, record)
		}()
	}
	return decision
}

func (e *Engine) identifier(prefix string) (string, error) {
	fn := randomPolicyID
	if e != nil && e.newID != nil {
		fn = e.newID
	}
	return fn(prefix)
}

func randomPolicyID(prefix string) (string, error) {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("policy id: %w", err)
	}
	return prefix + hex.EncodeToString(raw[:]), nil
}

var _ PolicyAuthorizer = (*Engine)(nil)

type denyAllAuthorizer struct{}

func (denyAllAuthorizer) Authorize(_ context.Context, request PolicyRequest) (Decision, error) {
	return Decision{
		Kind: DecisionDeny, Risk: RiskDangerous, Code: "POLICY_UNAVAILABLE",
		Reason:      "no policy engine was configured for this tool registry",
		RequestHash: request.RequestHash,
	}, nil
}

// DenyAllAuthorizer is the explicit fail-closed fallback used when a registry
// is constructed without a policy engine. It never allows execution.
func DenyAllAuthorizer() PolicyAuthorizer { return denyAllAuthorizer{} }
