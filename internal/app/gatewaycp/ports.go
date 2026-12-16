package gatewaycp

import (
	"context"
	"time"

	"shelton/internal/gateway"
	"shelton/internal/model"
)

// Store is the persistence surface required by the gateway control plane and
// recovery workers. Concrete SQLite types live only in the composition adapter.
type Store interface {
	gateway.InboxStore
	gateway.OutboxStore
	gateway.RecoveryStore
	gateway.PrincipalStore
	gateway.BindingStore

	GatewayPrincipal(ctx context.Context, id string) (model.GatewayPrincipal, error)
	GatewayBinding(ctx context.Context, id string) (model.GatewayBinding, error)
	ClaimTurnDeliveries(ctx context.Context, owner string, now time.Time, lease time.Duration, limit int) ([]model.TurnDelivery, error)
	TransitionTurnDelivery(ctx context.Context, id string, from, to model.TurnDeliveryState, update model.TurnDeliveryUpdate, now time.Time) (model.TurnDelivery, error)
	MessagesByID(ctx context.Context, ids []string) ([]model.Message, error)
	ListApprovalNotifications(ctx context.Context, limit int) ([]model.ApprovalNotification, error)
	MarkApprovalNotificationSent(ctx context.Context, approvalID string, now time.Time) error
	MarkApprovalNotificationDone(ctx context.Context, approvalID string, now time.Time) error
	SubagentBatchJobs(ctx context.Context, batchID string) ([]model.SubagentJob, error)
	RecordGatewayEvent(ctx context.Context, event model.GatewayEvent) error
}
