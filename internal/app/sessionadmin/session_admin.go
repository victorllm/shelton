package sessionadmin

import (
	"context"
	"fmt"
	"shelton/internal/app/ops/backup"
	"strings"
	"time"

	"shelton/internal/config"
	"shelton/internal/contract"
	"shelton/internal/ctxmgr"
	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/prompt"
	"shelton/internal/session"
	"shelton/internal/store/sqlite"
)

// sessionDeleteOnlineTimeout bounds one live cascade delete. Large
// conversations may take longer than a normal command, but the transaction is
// finite and single-shot.
const sessionDeleteOnlineTimeout = 5 * time.Minute

// SessionListCLI lists session metadata from a read-only database connection.
// It does not take the profile lock, so it works while `shelton serve` is
// running. No message text is read.
func SessionListCLI(ctx context.Context, options SessionCLIOptions, query model.SessionListQuery) (model.SessionListResult, error) {
	var result model.SessionListResult
	err := WithReadOnlySessionStore(ctx, options, func(ctx context.Context, store *sqlite.Store) error {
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
	err := WithReadOnlySessionStore(ctx, options, func(ctx context.Context, store *sqlite.Store) error {
		shown, err := store.ShowSession(ctx, identifier)
		if err != nil {
			return err
		}
		if err := FillSessionContext(ctx, store, &shown); err != nil {
			// Context usage is an optional diagnostic; never fail session show
			// because an older snapshot is missing or malformed.
			shown.Context = nil
		}
		detail = shown
		return nil
	})
	if err != nil {
		return model.SessionDetail{}, err
	}
	return detail, nil
}

func FillSessionContext(ctx context.Context, store *sqlite.Store, detail *model.SessionDetail) error {
	if detail == nil {
		return nil
	}
	sessionID := detail.ActiveSessionID
	if sessionID == "" {
		sessionID = detail.Session.ID
	}
	if strings.TrimSpace(sessionID) == "" {
		return nil
	}
	session, err := store.GetSession(ctx, sessionID)
	if err != nil {
		return err
	}
	if len(session.PromptSnapshot) == 0 {
		return nil
	}
	snapshot, err := prompt.DecodeSnapshot(session.PromptSnapshot)
	if err != nil {
		return err
	}
	messages, err := store.Messages(ctx, sessionID)
	if err != nil {
		return err
	}
	estimated := snapshot.EstimatedTokens + ctxmgr.EstimateMessages(messages)
	percent := 0.0
	if snapshot.ContextWindow > 0 {
		percent = float64(estimated) / float64(snapshot.ContextWindow) * 100
	}
	detail.Context = &model.SessionContextInfo{
		EstimatedTokens: estimated,
		ContextWindow:   snapshot.ContextWindow,
		MaxOutputTokens: snapshot.MaxOutputTokens,
		Percent:         percent,
		Source:          "prompt_snapshot+messages",
	}
	return nil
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
	lock, err := backup.AcquireProfileLock(res.Paths, options.Version)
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
	WriteSessionDeletedAudit(res.Config.Logging.AuditFile, plan)
	return plan, nil
}

// SessionDeleteOnlineOptions configures a live delete through the running
// runtime's Local API. It never opens the profile database for writing and
// never takes the profile lock.
type SessionDeleteOnlineOptions struct {
	SessionCLIOptions
	// Socket overrides the runtime Unix socket path.
	Socket string
	// ServerURL selects a TCP endpoint instead of the Unix socket.
	ServerURL string
	// Token is the TCP bearer token. Empty reads TokenFile.
	Token     string
	TokenFile string
}

func WithReadOnlySessionStore(ctx context.Context, options SessionCLIOptions, fn func(context.Context, *sqlite.Store) error) error {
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
func WriteSessionDeletedAudit(auditFile string, plan model.SessionDeletePlan) {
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
				"cron_runs_cleared=%d gateway_inbox=%d gateway_outbox=%d session_queue=%d",
			counts.Conversations, counts.Sessions, counts.Messages, counts.UsageEvents,
			counts.SessionBindings, counts.GatewayBindings, counts.Approvals,
			counts.ToolAudit, counts.SubagentJobs, counts.CronRunsCleared,
			counts.GatewayInbox, counts.GatewayOutbox, counts.SessionQueue,
		),
	})
}

// SessionQueueCLI reads durable queue summaries over a read-only connection.
// It works while serve is running and never returns message text.
func SessionQueueCLI(ctx context.Context, options SessionCLIOptions, key string, limit int) (contract.QueueStatus, error) {
	if strings.TrimSpace(key) == "" {
		return contract.QueueStatus{}, model.NewError(model.CodeInvalidInput, "app.session.queue", "session key is empty")
	}
	if err := session.ValidateKey(key); err != nil {
		return contract.QueueStatus{}, model.WrapError(model.CodeInvalidInput, "app.session.queue", err)
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	var status contract.QueueStatus
	err := WithReadOnlySessionStore(ctx, options, func(ctx context.Context, store *sqlite.Store) error {
		messages, err := store.ListQueuedSessionMessages(ctx, key, limit)
		if err != nil {
			return err
		}
		depth, err := store.SessionQueueDepth(ctx, key)
		if err != nil {
			return err
		}
		status = contract.QueueStatus{Key: key, Queued: depth}
		for _, message := range messages {
			status.Items = append(status.Items, contract.QueueItem{
				ID: message.ID, Source: message.Source, CreatedAt: message.CreatedAt,
				AttachmentCount: len(message.Attachments), TextBytes: len(message.Text),
			})
		}
		return nil
	})
	return status, err
}

// CancelSessionQueueCLI cancels queued messages offline under the exclusive
// profile lock. It does not cancel a running turn (which requires stopping
// serve or an online control-plane action).
func CancelSessionQueueCLI(ctx context.Context, options SessionCLIOptions, key string, confirm bool) (int, error) {
	if !confirm {
		return 0, model.NewError(model.CodeInvalidInput, "app.session.queue", "confirm is required")
	}
	if err := session.ValidateKey(key); err != nil {
		return 0, model.WrapError(model.CodeInvalidInput, "app.session.queue", err)
	}
	res, err := config.LoadAndValidate(config.Options{
		Home: options.Home, Profile: options.Profile, ConfigFile: options.ConfigFile,
	})
	if err != nil {
		return 0, err
	}
	if err := res.Paths.EnsureDirs(); err != nil {
		return 0, model.WrapError(model.CodeInternal, "app.session.queue", err)
	}
	lock, err := backup.AcquireProfileLock(res.Paths, options.Version)
	if err != nil {
		return 0, err
	}
	defer func() { _ = lock.Close() }()
	store, err := sqlite.Open(ctx, res.Paths.StateDB())
	if err != nil {
		return 0, err
	}
	defer func() { _ = store.Close() }()
	return store.CancelQueuedSessionMessages(ctx, key, "manual_clear")
}
