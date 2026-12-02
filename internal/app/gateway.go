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
	"shelton/internal/gateway/pairing"
	"shelton/internal/gateway/platform/telegram"
	"shelton/internal/gateway/platform/webhook"
	"shelton/internal/localapi"
	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/security"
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

// startGateway starts the configured messaging adapters. It returns nil without
// an error when no adapter is enabled. Startup fails fast for an enabled
// adapter with missing credentials so `shelton serve` does not run half-alive.
func startGateway(ctx context.Context, runtime *Runtime) (*gatewayRunner, error) {
	if runtime == nil {
		return nil, model.NewError(model.CodeInvalidInput, "app.gateway", "runtime is nil")
	}
	cfg := runtime.Config()
	if cfg == nil || !cfg.Gateway.Enabled {
		return nil, nil
	}

	runner := &gatewayRunner{
		deliveries: make(map[gateway.Platform]*gateway.Delivery),
		senders:    make(map[string]gateway.OutboxSender),
	}
	if cfg.Gateway.Telegram.Enabled {
		router, delivery, err := startTelegramGateway(ctx, runtime)
		if err != nil {
			return nil, err
		}
		runner.routers = append(runner.routers, router)
		runner.deliveries[gateway.PlatformTelegram] = delivery
		runner.senders[string(gateway.PlatformTelegram)] = newDeliveryOutboxSender(string(gateway.PlatformTelegram), delivery)
	}
	if cfg.Gateway.Webhook.Enabled {
		router, delivery, err := startWebhookGateway(ctx, runtime)
		if err != nil {
			stopRouters(runner.routers)
			return nil, err
		}
		runner.routers = append(runner.routers, router)
		runner.deliveries[gateway.PlatformWebhook] = delivery
		runner.senders[string(gateway.PlatformWebhook)] = newDeliveryOutboxSender(string(gateway.PlatformWebhook), delivery)
	}
	if len(runner.routers) == 0 {
		return nil, nil
	}
	return runner, nil
}

func stopRouters(routers []*gateway.Router) {
	ctx, cancel := context.WithTimeout(context.Background(), gatewayStopTimeout)
	defer cancel()
	for _, router := range routers {
		_ = router.Stop(ctx)
	}
}

func startTelegramGateway(ctx context.Context, runtime *Runtime) (*gateway.Router, *gateway.Delivery, error) {
	cfg := runtime.Config()
	tokenEnv := strings.TrimSpace(cfg.Gateway.Telegram.TokenEnv)
	token := strings.TrimSpace(runtime.env[tokenEnv])
	if token == "" {
		return nil, nil, model.NewError(model.CodeInvalidInput, "app.gateway",
			fmt.Sprintf("gateway.telegram is enabled but %s is empty; set it in the profile .env", tokenEnv))
	}

	workspace := strings.TrimSpace(cfg.Agent.Workspace)
	absoluteWorkspace, err := filepath.Abs(workspace)
	if err != nil {
		return nil, nil, model.WrapErrorf(model.CodeInvalidInput, "app.gateway", err,
			"agent.workspace %q", workspace)
	}
	if info, err := os.Stat(absoluteWorkspace); err != nil || !info.IsDir() {
		return nil, nil, model.NewError(model.CodeInvalidInput, "app.gateway",
			fmt.Sprintf("agent.workspace %q is not a directory", cfg.Agent.Workspace))
	}

	// Media roots intentionally use no extra protected list: containment plus
	// symlink resolution constrain reads to these exact directories, and the
	// outbound parser additionally blocks credential-looking file names.
	workspaceGuard, err := security.NewPathGuard(absoluteWorkspace, []string{})
	if err != nil {
		return nil, nil, model.WrapError(model.CodeInvalidInput, "app.gateway.media", err)
	}
	artifactsGuard, err := security.NewPathGuard(runtime.Paths().ArtifactsDir(), []string{})
	if err != nil {
		return nil, nil, model.WrapError(model.CodeInternal, "app.gateway.media", err)
	}

	var pairingStore gateway.PairingStore
	if cfg.Gateway.Pairing.Enabled {
		store, err := pairing.Open(runtime.Paths().PairingFile())
		if err != nil {
			return nil, nil, model.WrapError(model.CodeInternal, "app.gateway.pairing", err)
		}
		pairingStore = store
	}

	adapter, err := telegram.New(telegram.Options{
		Token:               token,
		GroupRequireMention: cfg.Gateway.Telegram.GroupRequireMention,
		Logger:              runtime.Logger(),
	})
	if err != nil {
		return nil, nil, err
	}
	authorizer := gateway.NewAuthorizer(gateway.AuthOptions{
		Platform:      string(gateway.PlatformTelegram),
		AllowAllUsers: cfg.Gateway.Telegram.AllowAllUsers,
		AllowedUsers:  cfg.Gateway.Telegram.AllowedUsers,
		// default_deny=false is the documented opt-out from the final deny rule;
		// the default stays true so an unconfigured gateway rejects everyone.
		GlobalAllowAllUsers: cfg.Gateway.AllowAllUsers || !cfg.Gateway.DefaultDeny,
		GlobalAllowedUsers:  cfg.Gateway.AllowedUsers,
		PairingEnabled:      cfg.Gateway.Pairing.Enabled,
	}, pairingStore)
	delivery := gateway.NewDelivery(adapter, runtime.Logger())
	inboxDir, err := secureInboxDir(absoluteWorkspace)
	if err != nil {
		return nil, nil, err
	}
	router, err := gateway.NewRouter(gateway.RouterOptions{
		Platform:   gateway.PlatformTelegram,
		Adapter:    adapter,
		Runtime:    gatewayRuntime{runtime: runtime},
		Authorizer: authorizer,
		Delivery:   delivery,
		Logger:     runtime.Logger(),
		InboxDir:   inboxDir,
		MediaRoots: []*security.PathGuard{workspaceGuard, artifactsGuard},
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
		slog.String("platform", string(gateway.PlatformTelegram)))
	return router, delivery, nil
}

func startWebhookGateway(ctx context.Context, runtime *Runtime) (*gateway.Router, *gateway.Delivery, error) {
	cfg := runtime.Config()
	secretEnv := strings.TrimSpace(cfg.Gateway.Webhook.SharedSecretEnv)
	if secretEnv == "" {
		return nil, nil, model.NewError(model.CodeInvalidInput, "app.gateway.webhook",
			"gateway.webhook.shared_secret_env must not be empty when the webhook adapter is enabled")
	}
	secret := runtime.env[secretEnv]
	if strings.TrimSpace(secret) == "" || len(secret) < webhook.MinSecretBytes {
		return nil, nil, model.NewError(model.CodeInvalidInput, "app.gateway.webhook",
			fmt.Sprintf("gateway.webhook is enabled but %s is missing or shorter than %d bytes; set it in the profile .env",
				secretEnv, webhook.MinSecretBytes))
	}
	routes, err := webhookRoutes(cfg.Gateway.Webhook.Routes)
	if err != nil {
		return nil, nil, err
	}
	adapter, err := webhook.New(webhook.Options{
		Listen: cfg.Gateway.Webhook.Listen,
		Secret: []byte(secret),
		Routes: routes,
		Logger: runtime.Logger(),
	})
	if err != nil {
		return nil, nil, err
	}
	authorizer := gateway.NewAuthorizer(gateway.AuthOptions{
		Platform: string(gateway.PlatformWebhook),
		// HMAC verification happens in the adapter before routing. The shared
		// secret is the credential, and every session is operator-configured.
		AllowAllUsers: true,
	}, nil)
	delivery := gateway.NewDelivery(adapter, runtime.Logger())
	router, err := gateway.NewRouter(gateway.RouterOptions{
		Platform:   gateway.PlatformWebhook,
		Adapter:    adapter,
		Runtime:    gatewayRuntime{runtime: runtime},
		Authorizer: authorizer,
		Delivery:   delivery,
		Logger:     runtime.Logger(),
		// No inbox and no media roots: webhook callbacks carry JSON text and
		// must never receive local files or absolute paths.
		Audit: runtime.audit,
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
		slog.String("platform", string(gateway.PlatformWebhook)))
	return router, delivery, nil
}

func webhookRoutes(routes []config.WebhookRouteConfig) ([]webhook.Route, error) {
	converted := make([]webhook.Route, 0, len(routes))
	for _, route := range routes {
		chatType := gateway.ChatType(strings.TrimSpace(route.ChatType))
		if chatType == "" {
			chatType = gateway.ChatPrivate
		}
		if !chatType.Valid() {
			return nil, model.NewError(model.CodeInvalidInput, "app.gateway.webhook",
				fmt.Sprintf("route %q has unsupported chat_type %q", route.Path, route.ChatType))
		}
		converted = append(converted, webhook.Route{
			Path:        route.Path,
			ChatID:      route.ChatID,
			ChatType:    chatType,
			ThreadID:    route.ThreadID,
			UserID:      route.UserID,
			UserName:    route.UserName,
			CallbackURL: route.CallbackURL,
		})
	}
	return converted, nil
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
