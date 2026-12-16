package localplane

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"shelton/internal/approval"
	"shelton/internal/gateway"
)

// ApprovalGate binds approval decisions to a session key and verified principal.
type ApprovalGate struct {
	Pending         func() []approval.Request
	Lookup          func(sessionKey string) (known map[string]struct{}, ok bool)
	ResolveDecision func(id string, decision approval.Decision) error
	ConfirmAlways   func(ctx context.Context, id string) error
}

func (g *ApprovalGate) PendingApprovals(ctx context.Context, sessionKey string) ([]gateway.CommandApproval, error) {
	if err := ctx.Err(); err != nil {
		return nil, gateway.WrapError(gateway.ErrorCodeInternal, "app.local_command.approval",
			"context ended before listing approvals", err)
	}
	principalID := ApprovalPrincipalFromContext(ctx)
	if principalID == "" {
		return nil, gateway.NewError(gateway.ErrorCodeUnauthorized, "app.local_command.approval",
			"principal has not been verified for this call")
	}
	if g == nil || g.Lookup == nil || g.Pending == nil {
		return nil, nil
	}
	known, ok := g.Lookup(sessionKey)
	if !ok {
		return nil, nil
	}
	pending := g.Pending()
	approvals := make([]gateway.CommandApproval, 0, len(pending))
	for _, request := range pending {
		if _, found := known[request.SessionID]; !found {
			continue
		}
		approvals = append(approvals, gateway.CommandApproval{
			ID: request.ID, SessionKey: sessionKey, PrincipalID: principalID,
			ToolName: request.ToolName, Command: request.Command,
		})
	}
	return approvals, nil
}

func (g *ApprovalGate) ResolveApproval(ctx context.Context, sessionKey, principalID, approvalID, decision string) (gateway.CommandApprovalDecision, error) {
	const op = "app.local_command.approval"
	if err := ctx.Err(); err != nil {
		return gateway.CommandApprovalDecision{}, gateway.WrapError(gateway.ErrorCodeInternal, op,
			"context ended before resolving the approval", err)
	}
	if principalID == "" || principalID != ApprovalPrincipalFromContext(ctx) {
		return gateway.CommandApprovalDecision{}, gateway.NewError(gateway.ErrorCodeUnauthorized, op,
			"approval does not belong to the verified principal")
	}
	if g == nil || g.Lookup == nil || g.Pending == nil || g.ResolveDecision == nil {
		return gateway.CommandApprovalDecision{}, gateway.NewError(gateway.ErrorCodeNotFound, op, "no such session")
	}
	known, ok := g.Lookup(sessionKey)
	if !ok {
		return gateway.CommandApprovalDecision{}, gateway.NewError(gateway.ErrorCodeNotFound, op, "no such session")
	}
	request, found := FindPendingApproval(g.Pending(), approvalID)
	if !found {
		return gateway.CommandApprovalDecision{}, gateway.NewError(gateway.ErrorCodeNotFound, op,
			"approval is no longer pending")
	}
	if _, found := known[request.SessionID]; !found {
		return gateway.CommandApprovalDecision{}, gateway.NewError(gateway.ErrorCodeUnauthorized, op,
			"approval does not belong to this session")
	}
	decision = strings.ToLower(strings.TrimSpace(decision))
	switch decision {
	case string(approval.DecisionOnce), string(approval.DecisionSession), string(approval.DecisionDeny):
		if err := g.ResolveDecision(approvalID, approval.Decision(decision)); err != nil {
			return gateway.CommandApprovalDecision{}, MapApprovalGatewayError(err)
		}
		return gateway.CommandApprovalDecision{ApprovalID: approvalID, Decision: decision}, nil
	case string(approval.DecisionAlways):
		err := g.ResolveDecision(approvalID, approval.DecisionAlways)
		if errors.Is(err, approval.ErrConfirmationRequired) {
			return gateway.CommandApprovalDecision{ApprovalID: approvalID, Decision: decision, ConfirmationRequired: true}, nil
		}
		if err != nil {
			return gateway.CommandApprovalDecision{}, MapApprovalGatewayError(err)
		}
		return gateway.CommandApprovalDecision{ApprovalID: approvalID, Decision: decision}, nil
	case "confirm":
		if g.ConfirmAlways == nil {
			return gateway.CommandApprovalDecision{}, gateway.NewError(gateway.ErrorCodeNotFound, op, "confirmation unavailable")
		}
		if err := g.ConfirmAlways(ctx, approvalID); err != nil {
			return gateway.CommandApprovalDecision{}, MapApprovalGatewayError(err)
		}
		return gateway.CommandApprovalDecision{ApprovalID: approvalID, Decision: string(approval.DecisionAlways)}, nil
	default:
		return gateway.CommandApprovalDecision{}, gateway.NewError(gateway.ErrorCodeInvalidEnvelope, op,
			fmt.Sprintf("unsupported approval decision %q", decision))
	}
}
