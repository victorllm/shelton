package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"shelton/internal/config"
	"shelton/internal/gateway"
	"shelton/internal/gateway/platform/webhook"
	"shelton/internal/localapi"
	"shelton/internal/model"
)

const (
	// gatewayInboxDir is the workspace-relative attachment inbox. Keeping it
	// inside the workspace lets the agent read downloads with its file tools.
	gatewayInboxDir = ".shelton/gateway-inbox"
)

// gatewayRuntime adapts *Runtime to the gateway's consumer interface. The
// gateway never opens the database or the provider router directly.
type gatewayRuntime struct {
	runtime *Runtime
}

func (g gatewayRuntime) Submit(ctx context.Context, key, text string, queue bool) (gateway.Submitted, error) {
	submitted, err := g.runtime.Submit(ctx, key, text, queue)
	return gateway.Submitted{SessionID: submitted.SessionID, Queued: submitted.Queued}, err
}

func (g gatewayRuntime) SubmitContent(ctx context.Context, key, text string,
	attachments []model.ContentPart, queue bool,
) (gateway.Submitted, error) {
	submitted, err := g.runtime.SubmitContent(ctx, key, text, attachments, queue)
	return gateway.Submitted{SessionID: submitted.SessionID, Queued: submitted.Queued}, err
}

func (g gatewayRuntime) Subscribe(ctx context.Context, key string) (gateway.EventStream, error) {
	return g.runtime.Subscribe(ctx, key)
}

func (g gatewayRuntime) Interrupt(ctx context.Context, key string) (bool, error) {
	return g.runtime.Interrupt(ctx, key)
}

func (g gatewayRuntime) NewSession(ctx context.Context, key string) (string, error) {
	return g.runtime.NewSession(ctx, key)
}

func (g gatewayRuntime) SessionStatus(ctx context.Context, key string) (gateway.SessionStatus, error) {
	status, err := g.runtime.SessionStatus(ctx, key)
	if err != nil {
		return gateway.SessionStatus{}, err
	}
	pending := make([]gateway.PendingApproval, 0, len(status.PendingApprovals))
	for _, item := range status.PendingApprovals {
		pending = append(pending, gateway.PendingApproval{
			ID:       item.ID,
			ToolName: item.ToolName,
			Command:  item.Command,
		})
	}
	return gateway.SessionStatus{
		SessionID:        status.SessionID,
		ConversationID:   status.ConversationID,
		State:            status.State,
		Status:           status.Status,
		Model:            status.Model,
		QueueMode:        status.QueueMode,
		Queued:           status.Queued,
		Messages:         status.Messages,
		PendingApprovals: pending,
	}, nil
}

func (g gatewayRuntime) ResolveApproval(ctx context.Context, id, decision string) (gateway.ApprovalResult, error) {
	result, err := g.runtime.ResolveApproval(ctx, id, decision)
	return gateway.ApprovalResult{
		ApprovalID:           result.ApprovalID,
		Decision:             result.Decision,
		ConfirmationRequired: result.ConfirmationRequired,
	}, err
}

func (g gatewayRuntime) Messages(ctx context.Context, key string, limit int) (gateway.Messages, error) {
	page, err := g.runtime.Messages(ctx, key, limit)
	if err != nil {
		return gateway.Messages{}, err
	}
	return toGatewayMessages(page), nil
}

func (g gatewayRuntime) MessagesForSession(ctx context.Context, sessionID string, limit int) (gateway.Messages, error) {
	if err := ctx.Err(); err != nil {
		return gateway.Messages{}, model.WrapError(model.CodeCanceled, "app.gateway.messages", err)
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return gateway.Messages{}, model.NewError(model.CodeInvalidInput, "app.gateway.messages",
			"session id is empty")
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		limit = 200
	}
	history, err := g.runtime.store.Messages(ctx, sessionID)
	if err != nil {
		return gateway.Messages{}, err
	}
	page := localapi.Messages{SessionID: sessionID}
	for _, message := range history {
		if message.Role != model.RoleUser && message.Role != model.RoleAssistant {
			continue
		}
		page.Messages = append(page.Messages, localapi.Message{
			ID:           message.ID,
			Role:         string(message.Role),
			Text:         message.Text(),
			HasToolCalls: message.HasToolCalls(),
		})
	}
	if len(page.Messages) > limit {
		page.Messages = page.Messages[len(page.Messages)-limit:]
	}
	return toGatewayMessages(page), nil
}

func toGatewayMessages(page localapi.Messages) gateway.Messages {
	messages := make([]gateway.Message, 0, len(page.Messages))
	for _, message := range page.Messages {
		messages = append(messages, gateway.Message{
			ID:           message.ID,
			Role:         message.Role,
			Text:         message.Text,
			HasToolCalls: message.HasToolCalls,
		})
	}
	return gateway.Messages{SessionID: page.SessionID, Messages: messages}
}

func (g gatewayRuntime) SkillCommand(ctx context.Context, name, args string) (string, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, model.WrapError(model.CodeCanceled, "app.gateway.skill", err)
	}
	if g.runtime.skills == nil {
		return "", false, nil
	}
	return g.runtime.skills.Command(name, args)
}

func webhookRoutes(routes []config.WebhookRouteConfig) ([]webhook.Route, error) {
	converted := make([]webhook.Route, 0, len(routes))
	for _, route := range routes {
		routesChatType := routesChatTypeOrDefault(route.ChatType)
		if !routesChatType.Valid() {
			return nil, model.NewError(model.CodeInvalidInput, "app.gateway.webhook",
				fmt.Sprintf("route %q has unsupported chat_type %q", route.Path, route.ChatType))
		}
		converted = append(converted, webhook.Route{
			Path:        route.Path,
			ChatID:      route.ChatID,
			ChatType:    routesChatType,
			ThreadID:    route.ThreadID,
			UserID:      route.UserID,
			UserName:    route.UserName,
			CallbackURL: route.CallbackURL,
		})
	}
	return converted, nil
}

func routesChatTypeOrDefault(value string) gateway.ChatType {
	chatType := gateway.ChatType(strings.TrimSpace(value))
	if chatType == "" {
		return gateway.ChatPrivate
	}
	return chatType
}

// secureInboxDir creates the workspace attachment inbox and refuses a path
// that resolves outside the workspace (for example a planted symlink).
func secureInboxDir(workspace string) (string, error) {
	resolvedWorkspace, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return "", model.WrapError(model.CodeInvalidInput, "app.gateway.inbox", err)
	}
	inbox := filepath.Join(resolvedWorkspace, filepath.FromSlash(gatewayInboxDir))
	if err := os.MkdirAll(inbox, 0o700); err != nil {
		return "", model.WrapError(model.CodeInternal, "app.gateway.inbox", err)
	}
	resolvedInbox, err := filepath.EvalSymlinks(inbox)
	if err != nil {
		return "", model.WrapError(model.CodeInternal, "app.gateway.inbox", err)
	}
	relative, err := filepath.Rel(resolvedWorkspace, resolvedInbox)
	if err != nil || relative == ".." ||
		strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", model.NewError(model.CodeInvalidInput, "app.gateway.inbox",
			"gateway inbox resolves outside the workspace")
	}
	if err := os.Chmod(resolvedInbox, 0o700); err != nil {
		return "", model.WrapError(model.CodeInternal, "app.gateway.inbox", err)
	}
	return resolvedInbox, nil
}

var _ gateway.Runtime = gatewayRuntime{}
