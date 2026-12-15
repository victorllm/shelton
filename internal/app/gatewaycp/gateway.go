package gatewaycp

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"shelton/internal/config"
	"shelton/internal/gateway"
	"shelton/internal/gateway/platform/webhook"
	"shelton/internal/model"
)

const (
	// GatewayInboxDir is the workspace-relative attachment inbox. Keeping it
	// inside the workspace lets the agent read downloads with its file tools.
	GatewayInboxDir = ".shelton/gateway-inbox"
)

func WebhookRoutes(routes []config.WebhookRouteConfig) ([]webhook.Route, error) {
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
func SecureInboxDir(workspace string) (string, error) {
	resolvedWorkspace, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return "", model.WrapError(model.CodeInvalidInput, "app.gateway.inbox", err)
	}
	inbox := filepath.Join(resolvedWorkspace, filepath.FromSlash(GatewayInboxDir))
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
