package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"shelton/internal/config"
	"shelton/internal/gateway"
	"shelton/internal/gateway/platform/webhook"
	"shelton/internal/localapi"
	"shelton/internal/model"
	"shelton/internal/observability"
)

const (
	// gatewayStopTimeout bounds adapter shutdown during serve shutdown.
	gatewayStopTimeout = 10 * time.Second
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

// gatewayRunner owns the started gateway routers for graceful shutdown, the
// per-platform deliveries cron jobs use to report results on the legacy path,
// and the outbox senders used when the control plane is enabled.
type gatewayRunner struct {
	routers    []*gateway.Router
	deliveries map[gateway.Platform]*gateway.Delivery
	senders    map[string]gateway.OutboxSender
}

// SenderForChannel implements gateway.OutboxSenderResolver. The sender wraps
// the same Delivery used by the legacy path, so outbox retries inherit text
// splitting and Markdown fallback. Adapter lifecycle stays with the router.
func (g *gatewayRunner) SenderForChannel(channel string) (gateway.OutboxSender, bool) {
	if g == nil {
		return nil, false
	}
	sender, ok := g.senders[strings.ToLower(strings.TrimSpace(channel))]
	return sender, ok
}

// Stop stops every adapter and closes session subscriptions.
func (g *gatewayRunner) Stop(ctx context.Context) error {
	if g == nil {
		return nil
	}
	var errs []error
	for _, router := range g.routers {
		if router == nil {
			continue
		}
		if err := router.Stop(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Deliver implements the cron deliverer by routing a run result to the
// adapter for its platform.
func (g *gatewayRunner) Deliver(ctx context.Context, platform, chatID, threadID, text string) error {
	if g == nil {
		return model.NewError(model.CodeUnavailable, "app.gateway.deliver", "gateway is not running")
	}
	name := gateway.Platform(strings.ToLower(strings.TrimSpace(platform)))
	delivery := g.deliveries[name]
	if delivery == nil {
		return model.NewError(model.CodeUnavailable, "app.gateway.deliver",
			fmt.Sprintf("no %q gateway adapter is running", platform))
	}
	return delivery.SendText(ctx, chatID, threadID, "", text)
}

// startGateway starts the configured messaging adapters on the legacy v1
// routing path. It returns nil without an error when no adapter is enabled.
// Startup fails fast for an enabled adapter with missing credentials so
// `shelton serve` does not run half-alive.
func startGateway(ctx context.Context, runtime *Runtime) (*gatewayRunner, error) {
	if runtime == nil {
		return nil, model.NewError(model.CodeInvalidInput, "app.gateway", "runtime is nil")
	}
	runtime.RecordDeprecatedPath(DeprecatedLegacyGatewayRouter)
	specs, err := enabledChannelSpecs(runtime)
	if err != nil {
		return nil, err
	}
	if len(specs) == 0 {
		return nil, nil
	}

	runner := &gatewayRunner{
		deliveries: make(map[gateway.Platform]*gateway.Delivery),
		senders:    make(map[string]gateway.OutboxSender),
	}
	for _, spec := range specs {
		router, delivery, err := startLegacyRouter(ctx, runtime, spec)
		if err != nil {
			stopRouters(runner.routers)
			return nil, err
		}
		runner.routers = append(runner.routers, router)
		runner.deliveries[spec.platform] = delivery
		runner.senders[strings.ToLower(spec.channel)] = newDeliveryOutboxSender(spec.channel, delivery)
	}
	return runner, nil
}

// startLegacyRouter wires one spec into the v1 Router. The control plane uses
// PlatformChannel instead; both share the same spec construction.
func startLegacyRouter(ctx context.Context, runtime *Runtime,
	spec *externalChannelSpec,
) (*gateway.Router, *gateway.Delivery, error) {
	router, err := gateway.NewRouter(gateway.RouterOptions{
		Platform:   spec.platform,
		Adapter:    spec.adapter,
		Runtime:    gatewayRuntime{runtime: runtime},
		Authorizer: spec.authorizer,
		Delivery:   spec.delivery,
		Logger:     spec.logger,
		InboxDir:   spec.inboxDir,
		Importer:   gatewayAttachmentImporter{runtime: runtime},
		MediaRoots: spec.mediaRoots,
		Audit:      runtime.audit,
	})
	if err != nil {
		return nil, nil, err
	}
	if err := router.Start(ctx); err != nil {
		router.Close()
		return nil, nil, err
	}
	runtime.Logger().Info("gateway adapter started",
		observability.Component("app.gateway"),
		slog.String("platform", string(spec.platform)))
	return router, spec.delivery, nil
}

func stopRouters(routers []*gateway.Router) {
	ctx, cancel := context.WithTimeout(context.Background(), gatewayStopTimeout)
	defer cancel()
	for _, router := range routers {
		_ = router.Stop(ctx)
	}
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

// stopGateway stops the gateway within a bounded timeout.
func stopGateway(runner *gatewayRunner) error {
	if runner == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), gatewayStopTimeout)
	defer cancel()
	return runner.Stop(ctx)
}

var _ gateway.Runtime = gatewayRuntime{}
