package localplane

import (
	"context"
	"encoding/json"
	"errors"

	"shelton/internal/approval"
	"shelton/internal/gateway"
	"shelton/internal/model"
)

const approvalPrincipalKeyType = 0

type approvalPrincipalKey struct{}

// WithApprovalPrincipal attaches the verified principal to command execution.
func WithApprovalPrincipal(ctx context.Context, principalID string) context.Context {
	return context.WithValue(ctx, approvalPrincipalKey{}, principalID)
}

// ApprovalPrincipalFromContext returns the verified principal, if any.
func ApprovalPrincipalFromContext(ctx context.Context) string {
	principalID, _ := ctx.Value(approvalPrincipalKey{}).(string)
	return principalID
}

// PrivateOnlyAllowed reports whether a content-bearing command may run on this
// channel. Local, ACP and Web chat events are not external; external channels
// must prove a private chat through gateway-normalized metadata.
func PrivateOnlyAllowed(request gateway.CommandRequest) bool {
	origin := request.Envelope.Origin
	if origin.ChannelKind != gateway.ChannelExternal {
		return origin.ChannelKind == gateway.ChannelLocal
	}
	var metadata struct {
		ChatType gateway.ChatType `json:"chat_type"`
	}
	if err := json.Unmarshal(request.Envelope.Content.Metadata, &metadata); err != nil {
		return false
	}
	return metadata.ChatType == gateway.ChatPrivate
}

// MapApprovalGatewayError maps approval broker errors to gateway errors.
func MapApprovalGatewayError(err error) error {
	const op = "app.local_command.approval"
	switch {
	case err == nil:
		return nil
	case errors.Is(err, approval.ErrUnknownRequest):
		return gateway.WrapError(gateway.ErrorCodeNotFound, op, "approval not found", err)
	case errors.Is(err, approval.ErrAlreadyResolved),
		errors.Is(err, approval.ErrConfirmationPending),
		errors.Is(err, approval.ErrDuplicateRequest):
		return gateway.WrapError(gateway.ErrorCodeInvalidTransition, op,
			"approval is no longer pending", err)
	case errors.Is(err, approval.ErrSessionRequired),
		errors.Is(err, approval.ErrInvalidDecision),
		errors.Is(err, approval.ErrInvalidRequest):
		return gateway.WrapError(gateway.ErrorCodeInvalidEnvelope, op,
			"approval decision is invalid", err)
	default:
		return gateway.WrapError(gateway.ErrorCodeInternal, op, "approval resolution failed", err)
	}
}

// GatewayToModelError maps gateway error codes to model error codes.
func GatewayToModelError(op string, err error) error {
	if err == nil {
		return nil
	}
	code := gateway.CodeOf(err)
	modelCode := model.CodeInternal
	switch code {
	case gateway.ErrorCodeInvalidEnvelope:
		modelCode = model.CodeInvalidInput
	case gateway.ErrorCodeUnauthorized:
		modelCode = model.CodeForbidden
	case gateway.ErrorCodeNotFound:
		modelCode = model.CodeNotFound
	case gateway.ErrorCodeUnsupported:
		modelCode = model.CodeInvalidInput
	case gateway.ErrorCodeRateLimited:
		modelCode = model.CodeRateLimited
	case gateway.ErrorCodeQueueFull, gateway.ErrorCodeChannelUnavailable:
		modelCode = model.CodeUnavailable
	case gateway.ErrorCodeInvalidTransition, gateway.ErrorCodeLeaseLost,
		gateway.ErrorCodeDuplicate, gateway.ErrorCodeExpired:
		modelCode = model.CodeConflict
	}
	return model.NewError(modelCode, op, err.Error())
}

// FindPendingApproval returns one pending approval by id.
func FindPendingApproval(pending []approval.Request, id string) (approval.Request, bool) {
	for _, request := range pending {
		if request.ID == id {
			return request, true
		}
	}
	return approval.Request{}, false
}

// IsApprovalMode reports whether value is an explicit approval decision mode.
func IsApprovalMode(value string) bool {
	switch value {
	case string(approval.DecisionOnce), string(approval.DecisionSession),
		string(approval.DecisionAlways), "confirm":
		return true
	default:
		return false
	}
}

// SkillExpander adapts the runtime skill manager to the command plane.
type SkillExpander struct {
	Expand func(ctx context.Context, name, args string) (string, bool, error)
}

func (e SkillExpander) ExpandSkill(ctx context.Context, name, args string) (string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, model.WrapError(model.CodeCanceled, "app.local_command.skill", err)
	}
	if e.Expand == nil {
		return "", false, nil
	}
	return e.Expand(ctx, name, args)
}

// CommandState resolves idle-only policy against the live session actor.
type CommandState struct {
	Lookup func(sessionKey string) (busy bool, queued int, known bool)
}

func (s CommandState) CommandSessionState(_ context.Context, sessionKey string) (gateway.CommandSessionState, error) {
	if s.Lookup == nil {
		return gateway.CommandSessionState{}, nil
	}
	busy, queued, known := s.Lookup(sessionKey)
	if !known {
		return gateway.CommandSessionState{}, nil
	}
	return gateway.CommandSessionState{Running: busy, Queued: queued}, nil
}
