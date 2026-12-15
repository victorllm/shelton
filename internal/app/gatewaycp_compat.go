package app

import (
	"context"

	"shelton/internal/app/gatewaycp"
	"shelton/internal/config"
	"shelton/internal/gateway"
	"shelton/internal/gateway/platform/webhook"
	"shelton/internal/localapi"
)

const gatewayInboxDir = gatewaycp.GatewayInboxDir

func webhookRoutes(routes []config.WebhookRouteConfig) ([]webhook.Route, error) {
	return gatewaycp.WebhookRoutes(routes)
}
func secureInboxDir(workspace string) (string, error) { return gatewaycp.SecureInboxDir(workspace) }

func writeGatewayEndpoint(paths config.Paths, ep endpoint) error {
	return gatewaycp.WriteEndpoint(paths, gatewaycp.Endpoint{Network: ep.network, Address: ep.address})
}
func removeGatewayEndpoint(paths config.Paths) { gatewaycp.RemoveEndpoint(paths) }
func readGatewayEndpoint(paths config.Paths) (network, address string, found bool, err error) {
	return gatewaycp.ReadEndpoint(paths)
}

type localGatewayEventReader struct{ cursor *gateway.EventCursor }

func (r localGatewayEventReader) Read(ctx context.Context, cursor, sessionKey string, limit int) (localapi.GatewayEventPage, error) {
	return gatewaycp.NewEventReader(r.cursor).Read(ctx, cursor, sessionKey, limit)
}
