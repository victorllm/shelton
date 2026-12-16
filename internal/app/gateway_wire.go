package app

// Gateway endpoint/webhook/inbox wiring used by serve and attach.

import (
	"shelton/internal/app/gatewaycp"
	"shelton/internal/config"
	"shelton/internal/gateway/platform/webhook"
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
