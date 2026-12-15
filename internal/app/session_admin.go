package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"shelton/internal/config"
	"shelton/internal/ctxmgr"
	"shelton/internal/localapi"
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
		if err := fillSessionContext(ctx, store, &shown); err != nil {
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

func fillSessionContext(ctx context.Context, store *sqlite.Store, detail *model.SessionDetail) error {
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

// SessionDeleteOnline previews or deletes one conversation through a running
// `shelton serve`. A session id is resolved to its binding key with the
// read-only `session show` path before the request; an unknown identifier and
// an unreachable runtime are reported distinctly so the CLI can point at the
// offline mode.
func SessionDeleteOnline(ctx context.Context, options SessionDeleteOnlineOptions, identifier string,
	dryRun, confirm bool,
) (localapi.SessionDeleteResult, error) {
	if ctx == nil {
		return localapi.SessionDeleteResult{}, model.NewError(model.CodeInvalidInput,
			"app.session.delete_online", "context is nil")
	}
	identifier = strings.TrimSpace(identifier)
	if identifier == "" {
		return localapi.SessionDeleteResult{}, model.NewError(model.CodeInvalidInput,
			"app.session.delete_online", "session id or key is empty")
	}
	if !dryRun && !confirm {
		return localapi.SessionDeleteResult{}, model.NewError(model.CodeInvalidInput,
			"app.session.delete_online", "confirm is required to delete a session")
	}
	key, err := resolveOnlineDeleteKey(ctx, options, identifier)
	if err != nil {
		return localapi.SessionDeleteResult{}, err
	}
	res, err := config.LoadAndValidate(config.Options{
		Home:       options.Home,
		Profile:    options.Profile,
		ConfigFile: options.ConfigFile,
	})
	if err != nil {
		return localapi.SessionDeleteResult{}, err
	}
	client, endpoint, err := attachClient(AttachOptions{
		Home:       options.Home,
		Profile:    options.Profile,
		ConfigFile: options.ConfigFile,
		Version:    options.Version,
		Socket:     options.Socket,
		ServerURL:  options.ServerURL,
		Token:      options.Token,
		TokenFile:  options.TokenFile,
	}, res)
	if err != nil {
		return localapi.SessionDeleteResult{}, err
	}
	defer client.CloseIdleConnections()

	healthCtx, cancelHealth := context.WithTimeout(ctx, attachHealthTimeout)
	_, healthErr := client.Health(healthCtx)
	cancelHealth()
	if healthErr != nil {
		return localapi.SessionDeleteResult{}, model.WrapErrorf(model.CodeUnavailable,
			"app.session.delete_online", healthErr,
			"no running Shelton runtime at %s; stop `shelton serve` and delete offline without --online, or start serve",
			endpoint)
	}

	requestCtx, cancel := context.WithTimeout(ctx, sessionDeleteOnlineTimeout)
	defer cancel()
	result, err := client.DeleteSession(requestCtx, key, localapi.SessionDeleteRequest{
		Confirm: confirm,
		DryRun:  dryRun,
	})
	if err != nil {
		code := model.CodeUnavailable
		var apiErr *localapi.APIError
		if errors.As(err, &apiErr) && apiErr.Code != "" {
			code = model.ErrorCode(apiErr.Code)
		}
		return localapi.SessionDeleteResult{}, model.WrapErrorf(code,
			"app.session.delete_online", err, "delete session %q through %s", key, endpoint)
	}
	return result, nil
}

// resolveOnlineDeleteKey turns a session id or binding key into the key the
// runtime endpoint addresses. A valid key is used as-is; anything else is
// looked up read-only, which also works while serve is running.
func resolveOnlineDeleteKey(ctx context.Context, options SessionDeleteOnlineOptions,
	identifier string,
) (string, error) {
	if err := session.ValidateKey(identifier); err == nil {
		return identifier, nil
	}
	detail, err := SessionShowCLI(ctx, options.SessionCLIOptions, identifier)
	if err != nil {
		return "", err
	}
	keys := append([]string(nil), detail.Session.SessionKeys...)
	if len(keys) == 0 {
		for _, binding := range detail.Bindings {
			keys = append(keys, binding.SessionKey)
		}
	}
	for _, key := range keys {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		if err := session.ValidateKey(key); err != nil {
			continue
		}
		return key, nil
	}
	return "", model.NewError(model.CodeConflict, "app.session.delete_online",
		fmt.Sprintf("session %q has no usable binding key; stop `shelton serve` and delete offline with --conversation %s",
			identifier, detail.Conversation.ID))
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
func SessionQueueCLI(ctx context.Context, options SessionCLIOptions, key string, limit int) (localapi.QueueStatus, error) {
	if strings.TrimSpace(key) == "" {
		return localapi.QueueStatus{}, model.NewError(model.CodeInvalidInput, "app.session.queue", "session key is empty")
	}
	if err := session.ValidateKey(key); err != nil {
		return localapi.QueueStatus{}, model.WrapError(model.CodeInvalidInput, "app.session.queue", err)
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	var status localapi.QueueStatus
	err := withReadOnlySessionStore(ctx, options, func(ctx context.Context, store *sqlite.Store) error {
		messages, err := store.ListQueuedSessionMessages(ctx, key, limit)
		if err != nil {
			return err
		}
		depth, err := store.SessionQueueDepth(ctx, key)
		if err != nil {
			return err
		}
		status = localapi.QueueStatus{Key: key, Queued: depth}
		for _, message := range messages {
			status.Items = append(status.Items, localapi.QueueItem{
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
	lock, err := acquireProfileLock(res.Paths, options.Version)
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
