package agentops

import (
	"context"
	"log/slog"
	"time"

	"shelton/internal/app/localplane"
	"shelton/internal/gateway"
	"shelton/internal/model"
	"shelton/internal/observability"
	storeport "shelton/internal/store"
	"shelton/internal/subagent"
)

const (
	// subagentInternalChannel is the internal origin channel name for delegated
	// child agents.
	subagentInternalChannel = "subagent"
	// subagentInternalExternalID is the stable system identity in that channel.
	// It never comes from parent or child data, so every batch shares one
	// system principal with no scopes.
	subagentInternalExternalID = "subagent"
	// subagentRecoveryTimeout bounds the startup inbox recovery pass.
	subagentRecoveryTimeout = 10 * time.Second
)

// subagentNoticeDeliverer implements subagent.NoticeDeliverer over the gateway
// control plane. Parent sessions that a gateway owns resolve to their canonical
// session key and go through the durable inbox; unbound sessions (standalone
// chat) keep the direct SQLite path so chat and its tests are unchanged.
type NoticeDeliverer struct {
	store  SubagentNoticeStore
	router *gateway.SubagentOriginRouter
	direct subagent.StoreNoticeDeliverer
	logger *slog.Logger
}

// newSubagentNoticeDeliverer builds the gateway-side path for completion
// notices. The system principal owns a binding whose session key is the parent
// session key; the parent-session append stays in the store, the gateway only
// admits the event and tracks its lifecycle.
func NewNoticeDeliverer(store SubagentNoticeStore, logger *slog.Logger) (*NoticeDeliverer, error) {
	const op = "app.subagent_control_plane"
	if storeport.IsNil(store) {
		return nil, model.NewError(model.CodeInvalidInput, op, "store is nil")
	}
	if logger == nil {
		logger = slog.Default()
	}
	principals, err := gateway.NewStorePrincipalResolver(gateway.StorePrincipalResolverOptions{
		Store: store,
	})
	if err != nil {
		return nil, localplane.GatewayToModelError(op, err)
	}
	bindings, err := gateway.NewStoreBindingResolver(gateway.StoreBindingResolverOptions{
		Store: store,
		Policy: func(_ gateway.Principal, origin gateway.Origin) (gateway.BindingPolicy, error) {
			// The parent session key is already canonical; the system binding
			// must point at exactly that key.
			return gateway.BindingPolicy{
				SessionKey:   origin.Peer,
				AgentProfile: "default",
			}, nil
		},
	})
	if err != nil {
		return nil, localplane.GatewayToModelError(op, err)
	}
	inbox, err := gateway.NewInboxManager(gateway.InboxManagerOptions{Store: store})
	if err != nil {
		return nil, localplane.GatewayToModelError(op, err)
	}
	outbox, err := gateway.NewOutboxManager(gateway.OutboxManagerOptions{Store: store})
	if err != nil {
		return nil, localplane.GatewayToModelError(op, err)
	}
	router, err := gateway.NewSubagentOriginRouter(gateway.SubagentOriginRouterOptions{
		Channel:    subagentInternalChannel,
		ExternalID: subagentInternalExternalID,
		Principals: principals,
		Bindings:   bindings,
		Inbox:      inbox,
		Outbox:     outbox,
		Sink:       subagentNoticeStoreSink{store: store, logger: logger},
	})
	if err != nil {
		return nil, localplane.GatewayToModelError(op, err)
	}

	// Inbox recovery must run before this consumer starts. Rows left
	// dispatched/running by a crashed process become unknown; the parent-session
	// write is still guarded by subagent_jobs.delivered_at, so the next call can
	// deliver and close the row without duplicating messages.
	recoveryCtx, cancel := context.WithTimeout(context.Background(), subagentRecoveryTimeout)
	defer cancel()
	recovered, err := inbox.Recover(recoveryCtx)
	if err != nil {
		return nil, localplane.GatewayToModelError(op, err)
	}
	if recovered.Unknown > 0 || recovered.Expired > 0 {
		logger.Info("subagent notice inbox recovered",
			observability.Component("app.subagent"),
			slog.Int64("unknown", recovered.Unknown),
			slog.Int64("expired", recovered.Expired))
	}

	return &NoticeDeliverer{
		store:  store,
		router: router,
		direct: subagent.StoreNoticeDeliverer{Store: store},
		logger: logger,
	}, nil
}

// DeliverNotice implements subagent.NoticeDeliverer.
func (d *NoticeDeliverer) DeliverNotice(ctx context.Context, notice subagent.BatchNotice) (bool, error) {
	if d == nil || d.store == nil || d.router == nil {
		return false, model.NewError(model.CodeInternal, "app.subagent_control_plane",
			"notice deliverer is not initialized")
	}
	parentKey, err := d.store.ActiveSessionKey(ctx, notice.ParentSessionID)
	if err != nil {
		return false, err
	}
	if parentKey == "" {
		// Standalone chat and any other unbound session keep the direct path.
		return d.direct.DeliverNotice(ctx, notice)
	}
	delivered, err := d.router.DeliverNotice(ctx, gateway.SubagentNotice{
		BatchID:          notice.BatchID,
		ParentSessionID:  notice.ParentSessionID,
		ParentSessionKey: parentKey,
		CompletedAt:      notice.CompletedAt,
		Text:             notice.Text,
	})
	if err != nil {
		return false, localplane.GatewayToModelError("app.subagent_control_plane", err)
	}
	if delivered {
		d.logger.Debug("subagent notice delivered through gateway inbox",
			observability.Component("app.subagent"),
			observability.SessionID(notice.ParentSessionID),
			slog.String("batch_id", notice.BatchID),
			slog.String("session_key", parentKey))
	}
	return delivered, nil
}

// subagentNoticeStoreSink appends an admitted notice to the parent session.
// DeliverSubagentBatch is the single atomic write: it verifies the batch, adds
// the messages and stamps delivered_at, so retries are idempotent.
type subagentNoticeStoreSink struct {
	store  SubagentNoticeStore
	logger *slog.Logger
}

// DeliverSubagentNotice implements gateway.SubagentNoticeSink.
func (s subagentNoticeStoreSink) DeliverSubagentNotice(ctx context.Context,
	notice gateway.SubagentNotice,
) (bool, error) {
	if storeport.IsNil(s.store) {
		return false, model.NewError(model.CodeInternal, "app.subagent_control_plane",
			"notice sink has no store")
	}
	messages, err := subagent.NoticeMessages(notice.BatchID, notice.Text)
	if err != nil {
		return false, err
	}
	delivered, err := s.store.DeliverSubagentBatch(ctx, notice.BatchID,
		notice.ParentSessionID, messages, time.Now().UTC())
	if err != nil {
		return false, err
	}
	if delivered && s.logger != nil {
		s.logger.Debug("subagent notice appended to parent session",
			observability.Component("app.subagent"),
			observability.SessionID(notice.ParentSessionID),
			slog.String("batch_id", notice.BatchID))
	}
	return delivered, nil
}

var _ subagent.NoticeDeliverer = (*NoticeDeliverer)(nil)
var _ gateway.SubagentNoticeSink = subagentNoticeStoreSink{}
