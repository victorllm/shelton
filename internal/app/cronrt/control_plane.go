package cronrt

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"shelton/internal/app/localplane"
	"shelton/internal/cron"
	"shelton/internal/gateway"
	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/session"
	storeport "shelton/internal/store"
)

const (
	// cronInternalChannel is the internal origin channel name for the scheduler.
	cronInternalChannel = "cron"
	// cronInternalExternalID is the stable system identity in that channel. It
	// never comes from job data, so every scheduled job shares one system
	// principal with no scopes.
	cronInternalExternalID = "scheduler"
	// cronRecoveryWindow bounds startup re-delivery. Outbox retention is at
	// least 7 days, so every re-enqueued run still dedupes against its original
	// outbox row.
	cronRecoveryWindow = 24 * time.Hour
	// cronRecoveryLimit bounds one recovery pass.
	cronRecoveryLimit = 500
)

// InternalDeliverer hands finished cron runs to the gateway internal
// origin. It implements both cron interfaces: the engine prefers DeliverRun so
// the outbox idempotency key includes the run identity, and the plain Deliver
// method exists only to fail loudly if a caller bypasses that path.
type InternalDeliverer struct {
	router *gateway.InternalOriginRouter
	logger *slog.Logger
}

// newCronInternalDeliverer builds the gateway-side path for cron results. The
// system principal owns a job-scoped binding (`cron:<job id>`); the job's
// delivery target travels on the outbound Envelope, so the gateway never
// mints a binding on the external route.
func NewInternalDeliverer(store ControlPlaneStore, logger *slog.Logger) (*InternalDeliverer, error) {
	if storeport.IsNil(store) {
		return nil, model.NewError(model.CodeInternal, "app.cron_control_plane", "store is nil")
	}
	principals, err := gateway.NewStorePrincipalResolver(gateway.StorePrincipalResolverOptions{
		Store: store,
	})
	if err != nil {
		return nil, localplane.GatewayToModelError("app.cron_control_plane", err)
	}
	bindings, err := gateway.NewStoreBindingResolver(gateway.StoreBindingResolverOptions{
		Store: store,
		Policy: func(_ gateway.Principal, origin gateway.Origin) (gateway.BindingPolicy, error) {
			key, err := session.BuildKey(origin.Channel, origin.Peer)
			if err != nil {
				return gateway.BindingPolicy{}, err
			}
			return gateway.BindingPolicy{
				SessionKey:   key,
				AgentProfile: "default",
			}, nil
		},
	})
	if err != nil {
		return nil, localplane.GatewayToModelError("app.cron_control_plane", err)
	}
	manager, err := gateway.NewOutboxManager(gateway.OutboxManagerOptions{Store: store})
	if err != nil {
		return nil, localplane.GatewayToModelError("app.cron_control_plane", err)
	}
	router, err := gateway.NewInternalOriginRouter(gateway.InternalOriginRouterOptions{
		Channel:    cronInternalChannel,
		ExternalID: cronInternalExternalID,
		Principals: principals,
		Bindings:   bindings,
		Outbox:     manager,
	})
	if err != nil {
		return nil, localplane.GatewayToModelError("app.cron_control_plane", err)
	}
	return &InternalDeliverer{router: router, logger: logger}, nil
}

// Deliver implements cron.Deliverer. Control-plane delivery needs the job and
// run identity for a stable idempotency key, so this legacy shape is refused
// instead of guessing one.
func (d *InternalDeliverer) Deliver(ctx context.Context, platform, chatID, threadID, text string) error {
	return model.NewError(model.CodeInternal, "app.cron_control_plane",
		"cron delivery requires the run identity; use DeliverRun")
}

// DeliverRun implements cron.RunDeliverer. The outbox row is written before
// any send attempt; a duplicate completion (live attempt plus startup
// recovery) resolves to the same idempotency key and never sends twice.
func (d *InternalDeliverer) DeliverRun(ctx context.Context, job model.CronJob, run model.CronRun, text string) error {
	if d == nil || d.router == nil {
		return model.NewError(model.CodeInternal, "app.cron_control_plane", "deliverer is not initialized")
	}
	if job.Delivery == nil {
		return nil
	}
	target, err := cronDeliveryTarget(job)
	if err != nil {
		return err
	}
	completed := run.StartedAt
	if run.EndedAt != nil {
		completed = *run.EndedAt
	}
	_, _, err = d.router.EnqueueResult(ctx, gateway.InternalResult{
		JobID:       job.ID,
		RunID:       run.ID,
		CompletedAt: completed,
		Text:        text,
		Delivery:    target,
	})
	if err != nil {
		return err
	}
	if d.logger != nil {
		d.logger.Debug("cron result enqueued in gateway outbox",
			observability.Component("app.cron"),
			slog.String("job_id", job.ID),
			slog.String("run_id", run.ID),
			slog.String("platform", target.Channel))
	}
	return nil
}

// cronDeliveryTarget normalizes the job's delivery fields into an Envelope
// delivery target. Channel names are lower-case by contract; the cron service
// already trims user input, but recovery reads raw rows.
func cronDeliveryTarget(job model.CronJob) (gateway.DeliveryTarget, error) {
	if job.Delivery == nil {
		return gateway.DeliveryTarget{}, model.NewError(model.CodeInvalidInput,
			"app.cron_control_plane", "job has no delivery target")
	}
	target := gateway.DeliveryTarget{
		Channel: strings.ToLower(strings.TrimSpace(job.Delivery.Platform)),
		Peer:    strings.TrimSpace(job.Delivery.ChatID),
		Thread:  strings.TrimSpace(job.Delivery.ThreadID),
	}
	if err := target.Validate(); err != nil {
		return gateway.DeliveryTarget{}, model.WrapErrorf(model.CodeInvalidInput,
			"app.cron_control_plane", localplane.GatewayToModelError("app.cron_control_plane", err),
			"job %q delivery target", job.ID)
	}
	return target, nil
}

// recoverCronDeliveries re-enqueues recent finished runs that may not have
// reached the outbox before a crash: the run row is persisted before delivery
// is attempted, and the outbox idempotency key is derived from the job/run
// pair. Runs that never executed (skipped/missed/interrupted) are excluded by
// the store query and are never re-run.
//
// Caveat: runs completed under the legacy flag-off path have no outbox row.
// Enabling the control plane with such a run inside the recovery window can
// deliver it once through the new path. The flag is a development switch until
// the M5-12 release cutover.
func RecoverCronDeliveries(ctx context.Context, store ControlPlaneStore, logger *slog.Logger, deliverer cron.RunDeliverer) error {
	if storeport.IsNil(store) {
		return model.NewError(model.CodeInternal, "app.cron_recovery", "store is nil")
	}
	if deliverer == nil {
		return nil
	}
	since := time.Now().UTC().Add(-cronRecoveryWindow)
	runs, err := store.RecoverableCronRuns(ctx, since, cronRecoveryLimit)
	if err != nil {
		return err
	}
	if len(runs) == 0 {
		return nil
	}
	jobs, err := store.ListCronJobs(ctx)
	if err != nil {
		return err
	}
	byID := make(map[string]model.CronJob, len(jobs))
	for _, job := range jobs {
		byID[job.ID] = job
	}
	var failed int
	for _, run := range runs {
		if ctx.Err() != nil {
			return model.WrapError(model.CodeCanceled, "app.cron_recovery", ctx.Err())
		}
		job, ok := byID[run.JobID]
		if !ok {
			// The job was deleted; its recorded result has no destination.
			continue
		}
		if job.Delivery == nil {
			continue
		}
		text := cron.DeliveryText(job, run.Status, run.Output, run.Error)
		if err := deliverer.DeliverRun(ctx, job, run, text); err != nil {
			failed++
			logger.Warn("recover cron delivery failed",
				observability.Component("app.cron"),
				slog.String("job_id", job.ID),
				slog.String("run_id", run.ID),
				observability.Err(err))
		}
	}
	logger.Info("cron delivery recovery finished",
		observability.Component("app.cron"),
		slog.Int("runs", len(runs)),
		slog.Int("failed", failed))
	return nil
}

var _ cron.RunDeliverer = (*InternalDeliverer)(nil)
var _ cron.Deliverer = (*InternalDeliverer)(nil)
