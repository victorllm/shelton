package app

import (
	"context"
	"fmt"
	"strings"
	"time"

	"shelton/internal/config"
	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/store/sqlite"
)

// SessionListCLI lists session metadata from a read-only database connection.
// It does not take the profile lock, so it works while `shelton serve` is
// running. No message text is read.
func SessionListCLI(ctx context.Context, options SessionCLIOptions, query model.SessionListQuery) (model.SessionListResult, error) {
	var result model.SessionListResult
	err := withReadOnlySessionStore(ctx, options, func(ctx context.Context, store *sqlite.Store) error {
		listed, err := store.ListSessionSummaries(ctx, query)
		if err != nil {
			return err
		}
		result = listed
		return nil
	})
	if err != nil {
		return model.SessionListResult{}, err
	}
	return result, nil
}

// SessionShowCLI resolves one session id or binding key over a read-only
// connection. It returns metadata, usage and lineage but never transcript
// messages.
func SessionShowCLI(ctx context.Context, options SessionCLIOptions, identifier string) (model.SessionDetail, error) {
	var detail model.SessionDetail
	err := withReadOnlySessionStore(ctx, options, func(ctx context.Context, store *sqlite.Store) error {
		shown, err := store.ShowSession(ctx, identifier)
		if err != nil {
			return err
		}
		detail = shown
		return nil
	})
	if err != nil {
		return model.SessionDetail{}, err
	}
	return detail, nil
}

// SessionDeleteOptions configures the offline delete cascade.
type SessionDeleteOptions struct {
	SessionCLIOptions
	Target model.SessionDeleteTarget
	DryRun bool
}

// SessionDeleteCLI deletes one conversation cascade while holding the
// exclusive profile lock. Dry-run computes the same selection without writing.
// After a committed delete it writes one `session.deleted` JSONL audit line
// containing ids and per-table counts only.
func SessionDeleteCLI(ctx context.Context, options SessionDeleteOptions) (model.SessionDeletePlan, error) {
	if ctx == nil {
		return model.SessionDeletePlan{}, model.NewError(model.CodeInvalidInput,
			"app.session.delete", "context is nil")
	}
	res, err := config.LoadAndValidate(config.Options{
		Home:       options.Home,
		Profile:    options.Profile,
		ConfigFile: options.ConfigFile,
	})
	if err != nil {
		return model.SessionDeletePlan{}, err
	}
	if err := res.Paths.EnsureDirs(); err != nil {
		return model.SessionDeletePlan{}, model.WrapError(model.CodeInternal, "app.session.delete", err)
	}
	lock, err := acquireProfileLock(res.Paths, options.Version)
	if err != nil {
		return model.SessionDeletePlan{}, err
	}
	defer func() { _ = lock.Close() }()

	store, err := sqlite.Open(ctx, res.Paths.StateDB())
	if err != nil {
		return model.SessionDeletePlan{}, err
	}
	defer func() { _ = store.Close() }()

	if options.DryRun {
		return store.PreviewSessionDelete(ctx, options.Target)
	}
	plan, err := store.DeleteSessionConversation(ctx, options.Target)
	if err != nil {
		return model.SessionDeletePlan{}, err
	}
	writeSessionDeletedAudit(res.Config.Logging.AuditFile, plan)
	return plan, nil
}

func withReadOnlySessionStore(ctx context.Context, options SessionCLIOptions, fn func(context.Context, *sqlite.Store) error) error {
	if ctx == nil {
		return model.NewError(model.CodeInvalidInput, "app.session.cli", "context is nil")
	}
	if fn == nil {
		return model.NewError(model.CodeInvalidInput, "app.session.cli", "callback is nil")
	}
	// Load (not LoadAndValidate): listing metadata should still work when a
	// provider key or gateway setting is temporarily broken.
	res, err := config.Load(config.Options{
		Home:       options.Home,
		Profile:    options.Profile,
		ConfigFile: options.ConfigFile,
	})
	if err != nil {
		return err
	}
	store, err := sqlite.OpenReadOnly(ctx, res.Paths.StateDB())
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()
	return fn(ctx, store)
}

// writeSessionDeletedAudit is best-effort: the delete already committed and
// must not be reported as failed because the audit trail is unavailable.
func writeSessionDeletedAudit(auditFile string, plan model.SessionDeletePlan) {
	auditFile = strings.TrimSpace(auditFile)
	if auditFile == "" {
		return
	}
	log, err := observability.NewAuditLog(auditFile)
	if err != nil {
		return
	}
	counts := plan.Counts
	_ = log.Write(observability.AuditEvent{
		Time:           time.Now().UTC(),
		Type:           "session.deleted",
		SessionID:      plan.TargetSessionID,
		ConversationID: plan.TargetConversationID,
		Status:         "deleted",
		Detail: fmt.Sprintf(
			"conversations=%d sessions=%d messages=%d usage_events=%d session_bindings=%d "+
				"gateway_bindings=%d approvals=%d tool_audit=%d subagent_jobs=%d "+
				"cron_runs_cleared=%d gateway_inbox=%d gateway_outbox=%d",
			counts.Conversations, counts.Sessions, counts.Messages, counts.UsageEvents,
			counts.SessionBindings, counts.GatewayBindings, counts.Approvals,
			counts.ToolAudit, counts.SubagentJobs, counts.CronRunsCleared,
			counts.GatewayInbox, counts.GatewayOutbox,
		),
	})
}
