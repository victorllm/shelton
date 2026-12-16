package gatewaycp

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"shelton/internal/gateway"
	"shelton/internal/model"
	"shelton/internal/observability"
	storeport "shelton/internal/store"
)

const subagentInternalChannel = "subagent"

// NewRecoveryCoordinator assembles the store, managers and reconcilers.
// The subagent notice reconciler is the only automatic inbox reconciliation:
// other unknown rows cannot be proven finished without re-executing a turn.
func NewRecoveryCoordinator(store Store, retention gateway.RetentionPolicy,
	logger *slog.Logger,
) (*gateway.RecoveryCoordinator, error) {
	const op = "app.gateway_recovery"
	if storeport.IsNil(store) {
		return nil, model.NewError(model.CodeInvalidInput, op, "store is nil")
	}
	if logger == nil {
		logger = slog.Default()
	}
	inbox, err := gateway.NewInboxManager(gateway.InboxManagerOptions{Store: store})
	if err != nil {
		return nil, gatewayErrorToModel(op, err)
	}
	outbox, err := gateway.NewOutboxManager(gateway.OutboxManagerOptions{Store: store})
	if err != nil {
		return nil, gatewayErrorToModel(op, err)
	}
	coordinator, err := gateway.NewRecoveryCoordinator(gateway.RecoveryOptions{
		Store:           store,
		Inbox:           inbox,
		InboxReconciler: SubagentNoticeReconciler{Store: store},
		OutboxReplayer:  outbox,
		Retention:       retention,
		Logger:          logger,
	})
	if err != nil {
		return nil, gatewayErrorToModel(op, err)
	}
	return coordinator, nil
}

// SubagentNoticeReconciler closes an unknown subagent notice inbox row only
// when the durable subagent batch records prove every job was delivered. The
// delivered_at stamp is written in the same transaction as the parent-session
// messages, so this check never re-appends a notice.
type SubagentNoticeReconciler struct {
	Store Store
}

// ReconcileUnknownInbox implements gateway.InboxReconciler.
func (r SubagentNoticeReconciler) ReconcileUnknownInbox(ctx context.Context, item model.GatewayInbox) (gateway.InboxReconciliation, error) {
	if storeport.IsNil(r.Store) {
		return gateway.InboxReconciliation{}, model.NewError(model.CodeInternal,
			"app.gateway_recovery.reconcile", "store is nil")
	}
	envelope, err := gateway.DecodeInboxEnvelope(item)
	if err != nil {
		// A corrupt payload cannot be matched to a durable side effect.
		return gateway.InboxReconciliation{}, nil
	}
	if envelope.Kind != gateway.KindSubagentEvent ||
		envelope.Origin.Channel != subagentInternalChannel {
		return gateway.InboxReconciliation{}, nil
	}
	batchID := strings.TrimSpace(envelope.Origin.PlatformMessageID)
	if batchID == "" {
		return gateway.InboxReconciliation{}, nil
	}
	jobs, err := r.Store.SubagentBatchJobs(ctx, batchID)
	if err != nil {
		return gateway.InboxReconciliation{}, err
	}
	if len(jobs) == 0 {
		return gateway.InboxReconciliation{}, nil
	}
	for _, job := range jobs {
		if job.DeliveredAt == nil {
			// The next parent turn still owns delivery; never rerun the sink from
			// recovery.
			return gateway.InboxReconciliation{}, nil
		}
	}
	return gateway.InboxReconciliation{
		Resolved: true,
		Status:   model.GatewayInboxCompleted,
		Code:     "reconciled_delivered",
		Summary:  fmt.Sprintf("subagent batch %s was already delivered", batchID),
	}, nil
}

func LogRecoveryReport(logger *slog.Logger, message string, report gateway.RecoveryReport) {
	if logger == nil {
		return
	}
	logger.Info(message,
		observability.Component("app.gateway_recovery"),
		slog.Int64("inbox_unknown", report.InboxUnknown),
		slog.Int64("inbox_expired", report.InboxExpired),
		slog.Int64("outbox_unknown", report.OutboxUnknown),
		slog.Int64("inbox_leases_expired", report.InboxLeasesExpired),
		slog.Int64("outbox_leases_expired", report.OutboxLeasesExpired),
		slog.Int("inbox_reconciled", report.InboxReconciled),
		slog.Int("inbox_manual", report.InboxManual),
		slog.Int("outbox_replayed", report.OutboxReplayed),
		slog.Int("outbox_manual", report.OutboxManual),
		slog.Int64("inbox_pruned", report.InboxPruned),
		slog.Int64("outbox_pruned", report.OutboxPruned),
		slog.Int64("events_pruned", report.EventsPruned),
		slog.Int("errors", report.Errors))
}

var _ gateway.InboxReconciler = SubagentNoticeReconciler{}

func gatewayErrorToModel(op string, err error) error {
	if err == nil {
		return nil
	}
	code := gateway.CodeOf(err)
	modelCode := model.CodeInternal
	switch code {
	case gateway.ErrorCodeInvalidEnvelope, gateway.ErrorCodeUnsupported:
		modelCode = model.CodeInvalidInput
	case gateway.ErrorCodeUnauthorized:
		modelCode = model.CodeForbidden
	case gateway.ErrorCodeNotFound:
		modelCode = model.CodeNotFound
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
