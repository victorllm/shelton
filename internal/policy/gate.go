package policy

import (
	"context"
	"errors"
	"strings"

	"shelton/internal/approval"
)

// Authorizer is the single entry point used by the tool execution registry.
type Authorizer interface {
	Authorize(ctx context.Context, request Request) (Decision, error)
}

// Gate combines the static capability evaluator with the approval broker. The
// broker owns mode, allowlists, session grants, headless policy and UI; the
// gate is the only caller that invokes it for model tool calls.
type Gate struct {
	Evaluator Evaluator
	Approvals *approval.Broker
}

// NewAuthorizer creates the default gate with the standard evaluator.
func NewAuthorizer(approvals *approval.Broker) Gate {
	return Gate{Evaluator: DefaultEvaluator{}, Approvals: approvals}
}

// Authorize implements Authorizer.
func (g Gate) Authorize(ctx context.Context, request Request) (Decision, error) {
	evaluator := g.Evaluator
	if evaluator == nil {
		evaluator = DefaultEvaluator{}
	}
	decision, err := evaluator.Evaluate(ctx, request)
	if err != nil {
		return Decision{}, err
	}
	if decision.Kind != DecisionRequireApproval {
		return decision, nil
	}
	if g.Approvals == nil {
		return Decision{Kind: DecisionDeny, Risk: decision.Risk,
			Reason: "approval is required but no approval frontend is available",
			Code:   "APPROVAL_REQUIRED"}, nil
	}
	if request.IsShell {
		outcome, requestErr := g.Approvals.Request(ctx, approval.Request{
			SessionID: request.SessionID, TurnID: request.TurnID,
			ToolCallID: request.ToolCallID, ToolName: request.ToolName,
			Command: request.Command, Cwd: request.Cwd,
		})
		if requestErr != nil {
			var blocked *approval.BlockedError
			if errors.As(requestErr, &blocked) {
				return Decision{Kind: DecisionBlocked, Risk: RiskBlocked,
					Reason: blocked.Assessment.Summary(), Code: "COMMAND_BLOCKED"}, nil
			}
			return Decision{}, requestErr
		}
		return outcomeDecision(outcome, decision), nil
	}
	outcome, requestErr := g.Approvals.RequestTool(ctx, approval.ToolRequest{
		SessionID: request.SessionID, TurnID: request.TurnID,
		ToolCallID: request.ToolCallID, ToolName: request.ToolName,
		ReadOnly: request.ReadOnly,
	})
	if requestErr != nil {
		return Decision{}, requestErr
	}
	return outcomeDecision(outcome, decision), nil
}

func outcomeDecision(outcome approval.Outcome, base Decision) Decision {
	if outcome.Allowed {
		return Decision{Kind: DecisionAllow, Risk: base.Risk,
			Reason: strings.TrimSpace(outcome.Reason)}
	}
	if outcome.Decision == approval.DecisionTimeout {
		return Decision{Kind: DecisionDeny, Risk: base.Risk,
			Reason: "approval timed out", Code: "APPROVAL_TIMEOUT"}
	}
	reason := strings.TrimSpace(outcome.Reason)
	if reason == "" {
		reason = "operation was not approved"
	}
	return Decision{Kind: DecisionDeny, Risk: base.Risk, Reason: reason, Code: "APPROVAL_DENIED"}
}
