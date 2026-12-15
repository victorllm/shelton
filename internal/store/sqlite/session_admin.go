package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"

	"shelton/internal/model"
)

// This file implements the offline session lifecycle surface (design.md §28.3):
// read-only listing/detail queries and a conversation-level delete cascade. The
// delete path is only used while the profile lock is held, so no runtime actor
// or queue worker can race it.

const (
	sessionAdminColumns = `s.id, s.conversation_id, s.parent_session_id, s.source,
		s.model, s.model_config, s.prompt_snapshot, s.status, s.started_at,
		s.ended_at, s.end_reason, s.message_count, s.tool_call_count,
		s.input_tokens, s.output_tokens, s.cache_read_tokens,
		s.cache_write_tokens, s.reasoning_tokens, s.cost_usd, s.metadata`

	sessionAdminMaxDepth = 16
)

// sessionQueryer is the common read surface of *sql.DB and *sql.Tx. The delete
// planner runs on both so --dry-run and the real transaction share one
// selection implementation.
type sessionQueryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// ListSessionSummaries returns session metadata newest-first without touching
// message text. It runs on read-only stores as well as the write store.
func (s *Store) ListSessionSummaries(ctx context.Context, query model.SessionListQuery) (model.SessionListResult, error) {
	if err := query.Validate(); err != nil {
		return model.SessionListResult{}, err
	}
	limit := query.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		limit = 200
	}
	where := " WHERE c.archived_at IS NULL"
	args := make([]any, 0, 2)
	if query.Source != "" {
		where += " AND s.source = ?"
		args = append(args, string(query.Source))
	}
	if query.IncludeArchived {
		where = " WHERE 1=1"
		if query.Source != "" {
			where += " AND s.source = ?"
			args = append(args, string(query.Source))
		}
	}
	args = append(args, limit)
	// One row per conversation: the latest segment supplies runtime metadata
	// while the root segment id is exposed as the stable public id.
	listSQL := `
		SELECT ` + sessionAdminColumns + `, c.kind, c.title, c.metadata,
		       (SELECT r.id FROM sessions r
		        WHERE r.conversation_id = s.conversation_id
		        ORDER BY r.started_at ASC, r.rowid ASC LIMIT 1)
		FROM sessions s
		JOIN conversations c ON c.id = s.conversation_id` + where + `
		  AND s.id = (SELECT l.id FROM sessions l
		              WHERE l.conversation_id = s.conversation_id
		              ORDER BY l.started_at DESC, l.id DESC LIMIT 1)
		ORDER BY s.started_at DESC, s.id DESC
		LIMIT ?`
	rows, err := s.db.QueryContext(ctx, listSQL, args...)
	if err != nil {
		return model.SessionListResult{}, classifyError("store.list_session_summaries", err)
	}
	defer rows.Close()

	result := model.SessionListResult{Sessions: make([]model.SessionSummary, 0, limit)}
	conversationIDs := make([]string, 0, limit)
	seen := make(map[string]bool, limit)
	for rows.Next() {
		var (
			kind     string
			title    sql.NullString
			metadata sql.NullString
			stableID sql.NullString
		)
		session, err := scanSessionWith(rows, &kind, &title, &metadata, &stableID)
		if err != nil {
			return model.SessionListResult{}, classifyError("store.list_session_summaries", err)
		}
		decoded, err := unmarshalStringMap(metadata)
		if err != nil {
			return model.SessionListResult{}, err
		}
		summary := sessionSummary(
			session, model.ConversationKind(kind), conversationDisplayTitle(title.String, decoded))
		if stableID.Valid && stableID.String != "" {
			summary.ID = stableID.String
		}
		result.Sessions = append(result.Sessions, summary)
		if !seen[session.ConversationID] {
			seen[session.ConversationID] = true
			conversationIDs = append(conversationIDs, session.ConversationID)
		}
	}
	if err := rows.Err(); err != nil {
		return model.SessionListResult{}, classifyError("store.list_session_summaries", err)
	}
	keys, err := sessionBindingKeys(ctx, s.db, conversationIDs)
	if err != nil {
		return model.SessionListResult{}, err
	}
	for index := range result.Sessions {
		result.Sessions[index].SessionKeys = keys[result.Sessions[index].ConversationID]
	}
	return result, nil
}

// ShowSession resolves a session id or binding key and returns metadata,
// conversation-wide usage and lineage without any transcript content.
func (s *Store) ShowSession(ctx context.Context, identifier string) (model.SessionDetail, error) {
	identifier = strings.TrimSpace(identifier)
	if identifier == "" {
		return model.SessionDetail{}, model.NewError(model.CodeInvalidInput,
			"store.show_session", "session id or key is empty")
	}
	conversationID, activeSessionID, err := resolveSessionIdentifier(ctx, s.db, identifier)
	if err != nil {
		return model.SessionDetail{}, err
	}

	var (
		conversation model.SessionConversationInfo
		kind         string
		title        sql.NullString
		parentConv   sql.NullString
		metadata     sql.NullString
		createdAt    int64
		updatedAt    int64
	)
	err = s.db.QueryRowContext(ctx, `
		SELECT id, kind, title, parent_conversation_id, created_at, updated_at, metadata
		FROM conversations WHERE id = ?`, conversationID).Scan(
		&conversation.ID, &kind, &title, &parentConv, &createdAt, &updatedAt, &metadata,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return model.SessionDetail{}, notFound("store.show_session", "conversation", conversationID)
	}
	if err != nil {
		return model.SessionDetail{}, classifyError("store.show_session", err)
	}
	conversation.Kind = model.ConversationKind(kind)
	conversation.ParentConversationID = parentConv.String
	conversation.CreatedAt = timeFromUnix(createdAt)
	conversation.UpdatedAt = timeFromUnix(updatedAt)
	metadataMap, err := unmarshalStringMap(metadata)
	if err != nil {
		return model.SessionDetail{}, err
	}
	conversation.Title = conversationDisplayTitle(title.String, metadataMap)
	conversation.Workspace = metadataMap[model.ConversationMetadataWorkspace]

	segments, err := s.conversationSegments(ctx, conversationID, conversation.Kind)
	if err != nil {
		return model.SessionDetail{}, err
	}
	if len(segments) == 0 {
		return model.SessionDetail{}, notFound("store.show_session", "session in conversation", conversationID)
	}
	target := segments[len(segments)-1]
	for _, segment := range segments {
		if segment.ID == activeSessionID {
			target = segment
			break
		}
	}
	keys, err := sessionBindingKeys(ctx, s.db, []string{conversationID})
	if err != nil {
		return model.SessionDetail{}, err
	}
	target.SessionKeys = keys[conversationID]
	stableID, err := s.StableSessionID(ctx, conversationID)
	if err != nil {
		return model.SessionDetail{}, err
	}
	activeDetailID := target.ID
	target.ID = stableID

	bindings, err := sessionBindings(ctx, s.db, conversationID)
	if err != nil {
		return model.SessionDetail{}, err
	}
	usage, err := s.ConversationUsage(ctx, conversationID)
	if err != nil {
		return model.SessionDetail{}, err
	}
	jobs, err := relatedSubagentJobs(ctx, s.db, conversationID)
	if err != nil {
		return model.SessionDetail{}, err
	}
	return model.SessionDetail{
		Session:         target,
		Conversation:    conversation,
		ActiveSessionID: activeDetailID,
		Segments:        segments,
		Bindings:        bindings,
		Usage:           usage,
		SubagentJobs:    jobs,
	}, nil
}

// StableSessionID returns the conversation's root session segment id. This is
// the stable public identity: compaction appends child segments and resume may
// append continuation segments, but the root row never changes.
func (s *Store) StableSessionID(ctx context.Context, conversationID string) (string, error) {
	conversationID = strings.TrimSpace(conversationID)
	if conversationID == "" {
		return "", model.NewError(model.CodeInvalidInput,
			"store.stable_session", "conversation id is empty")
	}
	var id string
	err := s.db.QueryRowContext(ctx, `
		SELECT id FROM sessions
		WHERE conversation_id = ?
		ORDER BY started_at ASC, rowid ASC
		LIMIT 1`, conversationID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", notFound("store.stable_session", "session for conversation", conversationID)
	}
	if err != nil {
		return "", classifyError("store.stable_session", err)
	}
	return id, nil
}

// PublicSessionID resolves any accepted session identifier (stable id, legacy
// segment id, binding key or conversation id) to the stable public id. It is
// the single read-only helper entry adapters should use instead of composing
// binding and session lookups themselves.
func (s *Store) PublicSessionID(ctx context.Context, identifier string) (string, error) {
	conversationID, _, _, err := resolveSessionTarget(ctx, s.db, strings.TrimSpace(identifier))
	if err != nil {
		return "", err
	}
	return s.StableSessionID(ctx, conversationID)
}

// StableSessionIDForSession resolves a session segment id (active, historical,
// compressed or archived) to its conversation's stable public id. It is used to
// tag live events independently of which binding or segment is currently active.
func (s *Store) StableSessionIDForSession(ctx context.Context, sessionID string) (string, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return "", model.NewError(model.CodeInvalidInput,
			"store.stable_session_for_session", "session id is empty")
	}
	var conversationID string
	err := s.db.QueryRowContext(ctx,
		`SELECT conversation_id FROM sessions WHERE id = ?`, sessionID).Scan(&conversationID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", notFound("store.stable_session_for_session", "session", sessionID)
	}
	if err != nil {
		return "", classifyError("store.stable_session_for_session", err)
	}
	return s.StableSessionID(ctx, conversationID)
}

// StableSessionIDForEvent resolves the stable public id for an event that may
// carry either a conversation id or only an internal segment id.
func (s *Store) StableSessionIDForEvent(ctx context.Context, sessionID, conversationID string) (string, error) {
	if strings.TrimSpace(conversationID) != "" {
		return s.StableSessionID(ctx, conversationID)
	}
	return s.StableSessionIDForSession(ctx, sessionID)
}

// ActiveSegment returns the conversation's current active (or attachable
// interrupted) segment for any accepted session identifier. Internal callers
// use it without touching the sessions/session_bindings tables directly.
func (s *Store) ActiveSegment(ctx context.Context, identifier string) (model.Session, error) {
	resolved, err := s.ResolveActiveSession(ctx, identifier)
	if err != nil {
		return model.Session{}, err
	}
	return s.GetSession(ctx, resolved.SessionID)
}

// ResolveActiveSession maps a session id or binding key to the conversation's
// current active segment. It is strictly read-only: a key whose binding was
// left on a compressed segment follows the active child, while a conversation
// without an active segment is a conflict rather than a new session. An
// interrupted segment stays attachable because the runtime reactivates it.
func (s *Store) ResolveActiveSession(ctx context.Context, identifier string) (model.SessionResolveResult, error) {
	identifier = strings.TrimSpace(identifier)
	if identifier == "" {
		return model.SessionResolveResult{}, model.NewError(model.CodeInvalidInput,
			"store.resolve_session", "session id or key is empty")
	}
	conversationID, boundSessionID, boundKey, err := resolveSessionTarget(ctx, s.db, identifier)
	if err != nil {
		return model.SessionResolveResult{}, err
	}
	stableID, err := s.StableSessionID(ctx, conversationID)
	if err != nil {
		return model.SessionResolveResult{}, err
	}
	if active, activeErr := s.ActiveSession(ctx, conversationID); activeErr == nil {
		key, keyErr := activeBindingKey(ctx, s.db, conversationID, active.ID, boundKey)
		if keyErr != nil {
			return model.SessionResolveResult{}, keyErr
		}
		if key == "" {
			return model.SessionResolveResult{}, model.NewError(model.CodeConflict,
				"store.resolve_session",
				"session has no binding that can attach to its active segment")
		}
		return model.SessionResolveResult{
			SessionID:       active.ID,
			StableSessionID: stableID,
			ConversationID:  conversationID,
			SessionKey:      key,
			Source:          active.Source,
			Status:          active.Status,
			Active:          true,
		}, nil
	} else if !model.IsCode(activeErr, model.CodeNotFound) {
		return model.SessionResolveResult{}, activeErr
	}

	if boundSessionID == "" {
		return model.SessionResolveResult{}, model.NewError(model.CodeConflict,
			"store.resolve_session", "session has no attachable active segment")
	}
	candidate, err := s.GetSession(ctx, boundSessionID)
	if err != nil {
		return model.SessionResolveResult{}, err
	}
	if candidate.Status != model.SessionInterrupted {
		return model.SessionResolveResult{}, model.NewError(model.CodeConflict,
			"store.resolve_session",
			"session is ended and cannot be attached")
	}
	key, err := activeBindingKey(ctx, s.db, conversationID, candidate.ID, boundKey)
	if err != nil {
		return model.SessionResolveResult{}, err
	}
	if key == "" {
		return model.SessionResolveResult{}, model.NewError(model.CodeConflict,
			"store.resolve_session", "session has no binding that can attach")
	}
	return model.SessionResolveResult{
		SessionID:       candidate.ID,
		StableSessionID: stableID,
		ConversationID:  conversationID,
		SessionKey:      key,
		Source:          candidate.Source,
		Status:          candidate.Status,
		Active:          false,
	}, nil
}

// activeBindingKey picks the requested key when it already belongs to the
// target segment, then any binding on the active segment, then any binding of
// the conversation. Empty means the conversation is unbound.
func activeBindingKey(ctx context.Context, q sessionQueryer, conversationID, sessionID,
	requestedKey string,
) (string, error) {
	if requestedKey != "" {
		var active string
		err := q.QueryRowContext(ctx,
			`SELECT active_session_id FROM session_bindings WHERE session_key = ?`,
			requestedKey).Scan(&active)
		if err == nil && active == sessionID {
			return requestedKey, nil
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", classifyError("store.resolve_session", err)
		}
	}
	var key string
	err := q.QueryRowContext(ctx, `
		SELECT session_key FROM session_bindings
		WHERE conversation_id = ? AND active_session_id = ?
		ORDER BY updated_at DESC, session_key ASC LIMIT 1`,
		conversationID, sessionID).Scan(&key)
	if err == nil {
		return key, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", classifyError("store.resolve_session", err)
	}
	err = q.QueryRowContext(ctx, `
		SELECT session_key FROM session_bindings
		WHERE conversation_id = ?
		ORDER BY updated_at DESC, session_key ASC LIMIT 1`,
		conversationID).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", classifyError("store.resolve_session", err)
	}
	return key, nil
}

// sessionDeletionSelection carries user-visible counts plus the internal row
// ids needed to execute the cascade.
type sessionDeletionSelection struct {
	plan   model.SessionDeletePlan
	jobIDs []string
}

// PreviewSessionDelete computes the same selection and conflict checks as the
// real delete without writing anything.
func (s *Store) PreviewSessionDelete(ctx context.Context, target model.SessionDeleteTarget) (model.SessionDeletePlan, error) {
	selection, err := buildSessionDeletionSelection(ctx, s.db, target)
	if err != nil {
		return model.SessionDeletePlan{}, err
	}
	return selection.plan, nil
}

// DeleteSessionConversation deletes the target conversation and its
// compression/subagent descendants in one transaction. Non-terminal subagent
// jobs or gateway queue rows abort the whole transaction.
func (s *Store) DeleteSessionConversation(ctx context.Context, target model.SessionDeleteTarget) (model.SessionDeletePlan, error) {
	var plan model.SessionDeletePlan
	err := s.withWriteTx(ctx, "store.delete_session", func(ctx context.Context, tx *sql.Tx) error {
		selection, err := buildSessionDeletionSelection(ctx, tx, target)
		if err != nil {
			return err
		}
		if err := executeSessionDeletion(ctx, tx, selection); err != nil {
			return err
		}
		if err := verifySessionDeletion(ctx, tx, selection); err != nil {
			return err
		}
		plan = selection.plan
		return nil
	})
	if err != nil {
		return model.SessionDeletePlan{}, err
	}
	return plan, nil
}

func buildSessionDeletionSelection(ctx context.Context, q sessionQueryer, target model.SessionDeleteTarget) (sessionDeletionSelection, error) {
	if err := target.Validate(); err != nil {
		return sessionDeletionSelection{}, err
	}
	conversationID, targetSessionID, err := resolveDeleteTarget(ctx, q, target)
	if err != nil {
		return sessionDeletionSelection{}, err
	}

	conversationIDs, err := affectedConversations(ctx, q, conversationID)
	if err != nil {
		return sessionDeletionSelection{}, err
	}
	sessionIDs, parentBySession, err := affectedSessions(ctx, q, conversationIDs)
	if err != nil {
		return sessionDeletionSelection{}, err
	}
	orderedSessionIDs := orderSessionsByDepth(sessionIDs, parentBySession)
	sessionKeys, err := affectedSessionKeys(ctx, q, conversationIDs)
	if err != nil {
		return sessionDeletionSelection{}, err
	}
	jobs, err := relatedJobStatuses(ctx, q, conversationIDs)
	if err != nil {
		return sessionDeletionSelection{}, err
	}
	for _, job := range jobs {
		if job.status == "queued" || job.status == "running" {
			return sessionDeletionSelection{}, model.NewError(model.CodeConflict,
				"store.delete_session",
				"delete refused: a related subagent job is still queued or running")
		}
	}
	inboxStatuses, err := gatewayQueueStatuses(ctx, q, "gateway_inbox", sessionKeys)
	if err != nil {
		return sessionDeletionSelection{}, err
	}
	for _, status := range inboxStatuses {
		if !model.GatewayInboxTerminal(status) {
			return sessionDeletionSelection{}, model.NewError(model.CodeConflict,
				"store.delete_session",
				"delete refused: a related gateway inbox row is not terminal")
		}
	}
	outboxStatuses, err := gatewayQueueStatuses(ctx, q, "gateway_outbox", sessionKeys)
	if err != nil {
		return sessionDeletionSelection{}, err
	}
	for _, status := range outboxStatuses {
		if !model.GatewayOutboxTerminal(status) {
			return sessionDeletionSelection{}, model.NewError(model.CodeConflict,
				"store.delete_session",
				"delete refused: a related gateway outbox row is not terminal")
		}
	}

	counts := model.SessionDeleteCounts{
		Conversations:   len(conversationIDs),
		Sessions:        len(orderedSessionIDs),
		SessionBindings: len(sessionKeys),
		SubagentJobs:    len(jobs),
		GatewayInbox:    len(inboxStatuses),
		GatewayOutbox:   len(outboxStatuses),
	}
	if counts.Messages, err = countRows(ctx, q, "messages", "session_id", orderedSessionIDs); err != nil {
		return sessionDeletionSelection{}, err
	}
	if counts.UsageEvents, err = countRows(ctx, q, "usage_events", "session_id", orderedSessionIDs); err != nil {
		return sessionDeletionSelection{}, err
	}
	if counts.Approvals, err = countRows(ctx, q, "approvals", "session_id", orderedSessionIDs); err != nil {
		return sessionDeletionSelection{}, err
	}
	if counts.ToolAudit, err = countRows(ctx, q, "tool_audit", "session_id", orderedSessionIDs); err != nil {
		return sessionDeletionSelection{}, err
	}
	if counts.SessionQueue, err = countRows(ctx, q, "session_queue", "conversation_id", conversationIDs); err != nil {
		return sessionDeletionSelection{}, err
	}
	if counts.CronRunsCleared, err = countRows(ctx, q, "cron_runs", "session_id", orderedSessionIDs); err != nil {
		return sessionDeletionSelection{}, err
	}
	if counts.GatewayBindings, err = countRows(ctx, q, "gateway_bindings", "session_key", sessionKeys); err != nil {
		return sessionDeletionSelection{}, err
	}

	jobIDs := make([]string, 0, len(jobs))
	for _, job := range jobs {
		jobIDs = append(jobIDs, job.id)
	}
	return sessionDeletionSelection{
		plan: model.SessionDeletePlan{
			TargetConversationID: conversationID,
			TargetSessionID:      targetSessionID,
			ConversationIDs:      conversationIDs,
			SessionIDs:           orderedSessionIDs,
			SessionKeys:          sessionKeys,
			Counts:               counts,
		},
		jobIDs: jobIDs,
	}, nil
}

func executeSessionDeletion(ctx context.Context, tx *sql.Tx, selection sessionDeletionSelection) error {
	plan := selection.plan
	exec := func(query string, args ...any) error {
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return classifyError("store.delete_session", err)
		}
		return nil
	}
	if len(plan.SessionIDs) > 0 {
		in := placeholders(len(plan.SessionIDs))
		ids := stringsToAny(plan.SessionIDs)
		if err := exec(`DELETE FROM approvals WHERE session_id IN (`+in+`)`, ids...); err != nil {
			return err
		}
		if err := exec(`DELETE FROM tool_audit WHERE session_id IN (`+in+`)`, ids...); err != nil {
			return err
		}
		if err := exec(`DELETE FROM usage_events WHERE session_id IN (`+in+`)`, ids...); err != nil {
			return err
		}
		if err := exec(`UPDATE cron_runs SET session_id = NULL WHERE session_id IN (`+in+`)`, ids...); err != nil {
			return err
		}
	}
	if len(plan.ConversationIDs) > 0 {
		in := placeholders(len(plan.ConversationIDs))
		if err := exec(`DELETE FROM session_queue WHERE conversation_id IN (`+in+`)`,
			stringsToAny(plan.ConversationIDs)...); err != nil {
			return err
		}
		if err := exec(`DELETE FROM session_bindings WHERE conversation_id IN (`+in+`)`,
			stringsToAny(plan.ConversationIDs)...); err != nil {
			return err
		}
	}
	if len(plan.SessionKeys) > 0 {
		in := placeholders(len(plan.SessionKeys))
		keys := stringsToAny(plan.SessionKeys)
		if err := exec(`DELETE FROM gateway_bindings WHERE session_key IN (`+in+`)`, keys...); err != nil {
			return err
		}
		if err := exec(`DELETE FROM gateway_inbox WHERE session_key IN (`+in+`)`, keys...); err != nil {
			return err
		}
		if err := exec(`DELETE FROM gateway_outbox WHERE session_key IN (`+in+`)`, keys...); err != nil {
			return err
		}
	}
	if len(selection.jobIDs) > 0 {
		in := placeholders(len(selection.jobIDs))
		if err := exec(`DELETE FROM subagent_jobs WHERE id IN (`+in+`)`,
			stringsToAny(selection.jobIDs)...); err != nil {
			return err
		}
	}
	if len(plan.SessionIDs) > 0 {
		in := placeholders(len(plan.SessionIDs))
		if err := exec(`DELETE FROM messages WHERE session_id IN (`+in+`)`,
			stringsToAny(plan.SessionIDs)...); err != nil {
			return err
		}
	}
	// Sessions are deleted deepest-first so the parent_session_id self
	// reference is never left pointing at a missing row, then conversations
	// follow the same child-first order.
	for _, sessionID := range plan.SessionIDs {
		if err := exec(`DELETE FROM sessions WHERE id = ?`, sessionID); err != nil {
			return err
		}
	}
	for _, conversationID := range plan.ConversationIDs {
		if err := exec(`DELETE FROM conversations WHERE id = ?`, conversationID); err != nil {
			return err
		}
	}
	return nil
}

func verifySessionDeletion(ctx context.Context, tx *sql.Tx, selection sessionDeletionSelection) error {
	plan := selection.plan
	checks := []struct {
		table  string
		column string
		ids    []string
	}{
		{"conversations", "id", plan.ConversationIDs},
		{"sessions", "id", plan.SessionIDs},
		{"messages", "session_id", plan.SessionIDs},
		{"usage_events", "session_id", plan.SessionIDs},
		{"approvals", "session_id", plan.SessionIDs},
		{"tool_audit", "session_id", plan.SessionIDs},
		{"session_queue", "conversation_id", plan.ConversationIDs},
		{"cron_runs", "session_id", plan.SessionIDs},
		{"session_bindings", "conversation_id", plan.ConversationIDs},
		{"gateway_bindings", "session_key", plan.SessionKeys},
		{"gateway_inbox", "session_key", plan.SessionKeys},
		{"gateway_outbox", "session_key", plan.SessionKeys},
		{"subagent_jobs", "id", selection.jobIDs},
	}
	for _, check := range checks {
		remaining, err := countRows(ctx, tx, check.table, check.column, check.ids)
		if err != nil {
			return err
		}
		if remaining != 0 {
			return model.NewError(model.CodeStore, "store.delete_session",
				fmt.Sprintf("session delete left %d row(s) in %s", remaining, check.table))
		}
	}
	return nil
}

func resolveDeleteTarget(ctx context.Context, q sessionQueryer, target model.SessionDeleteTarget) (conversationID, sessionID string, err error) {
	if target.Conversation != "" {
		var id string
		err := q.QueryRowContext(ctx, `SELECT id FROM conversations WHERE id = ?`, target.Conversation).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return "", "", notFound("store.delete_session", "conversation", target.Conversation)
		}
		if err != nil {
			return "", "", classifyError("store.delete_session", err)
		}
		return id, "", nil
	}
	conversationID, sessionID, err = resolveSessionIdentifier(ctx, q, target.Session)
	if err != nil {
		return "", "", err
	}
	return conversationID, sessionID, nil
}

// resolveSessionIdentifier returns the conversation for a session id or
// binding key and, when known, the concrete session id. A session id wins over
// a binding key with the same text.
func resolveSessionIdentifier(ctx context.Context, q sessionQueryer, identifier string) (conversationID, sessionID string, err error) {
	conversationID, sessionID, _, err = resolveSessionTarget(ctx, q, identifier)
	return conversationID, sessionID, err
}

// resolveSessionTarget resolves an identifier and also reports the key when
// the identifier itself was a binding key. Exactly one of sessionID (input was
// a session id) or sessionKey (input was a key) is non-empty.
func resolveSessionTarget(ctx context.Context, q sessionQueryer,
	identifier string,
) (conversationID, sessionID, sessionKey string, err error) {
	err = q.QueryRowContext(ctx,
		`SELECT conversation_id FROM sessions WHERE id = ?`, identifier).Scan(&conversationID)
	if err == nil {
		return conversationID, identifier, "", nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", "", "", classifyError("store.resolve_session", err)
	}
	err = q.QueryRowContext(ctx,
		`SELECT conversation_id, active_session_id FROM session_bindings WHERE session_key = ?`,
		identifier).Scan(&conversationID, &sessionID)
	if err == nil {
		var exists string
		err = q.QueryRowContext(ctx, `SELECT id FROM conversations WHERE id = ?`, conversationID).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return "", "", "", notFound("store.resolve_session", "conversation", conversationID)
		}
		if err != nil {
			return "", "", "", classifyError("store.resolve_session", err)
		}
		return conversationID, sessionID, identifier, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", "", "", classifyError("store.resolve_session", err)
	}
	// Legacy callers may still address a conversation directly. This is
	// read-only resolution: no segment or binding is created.
	err = q.QueryRowContext(ctx, `SELECT id FROM conversations WHERE id = ?`, identifier).Scan(&conversationID)
	if err == nil {
		return conversationID, "", "", nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", "", notFound("store.resolve_session", "session or key", identifier)
	}
	return "", "", "", classifyError("store.resolve_session", err)
}

func affectedConversations(ctx context.Context, q sessionQueryer, targetConversationID string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `
		WITH RECURSIVE affected(id, depth) AS (
			SELECT id, 0 FROM conversations WHERE id = ?
			UNION ALL
			SELECT edge.id, affected.depth + 1
			FROM affected
			JOIN (
				SELECT id, parent_conversation_id AS parent FROM conversations
				UNION ALL
				SELECT child_conversation_id, parent_conversation_id
				FROM subagent_jobs
				WHERE child_conversation_id IS NOT NULL AND child_conversation_id <> ''
			) AS edge ON edge.parent = affected.id
			WHERE affected.depth < ?
		)
		SELECT id FROM affected GROUP BY id ORDER BY MAX(depth) DESC, id ASC`,
		targetConversationID, sessionAdminMaxDepth)
	if err != nil {
		return nil, classifyError("store.delete_session", err)
	}
	defer rows.Close()
	ids := make([]string, 0, 4)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, classifyError("store.delete_session", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, classifyError("store.delete_session", err)
	}
	return ids, nil
}

func affectedSessions(ctx context.Context, q sessionQueryer, conversationIDs []string) ([]string, map[string]string, error) {
	if len(conversationIDs) == 0 {
		return nil, nil, nil
	}
	rows, err := q.QueryContext(ctx, `
		SELECT id, COALESCE(parent_session_id, '')
		FROM sessions WHERE conversation_id IN (`+placeholders(len(conversationIDs))+`)`,
		stringsToAny(conversationIDs)...)
	if err != nil {
		return nil, nil, classifyError("store.delete_session", err)
	}
	defer rows.Close()
	ids := make([]string, 0, 8)
	parents := make(map[string]string, 8)
	for rows.Next() {
		var id, parent string
		if err := rows.Scan(&id, &parent); err != nil {
			return nil, nil, classifyError("store.delete_session", err)
		}
		ids = append(ids, id)
		parents[id] = parent
	}
	if err := rows.Err(); err != nil {
		return nil, nil, classifyError("store.delete_session", err)
	}
	return ids, parents, nil
}

// orderSessionsByDepth sorts deletion targets deepest-first. Parent links that
// leave the affected set are ignored; cycles are bounded by the map size.
func orderSessionsByDepth(ids []string, parentBySession map[string]string) []string {
	depthOf := func(id string) int {
		depth := 0
		current := id
		for steps := 0; steps <= len(parentBySession); steps++ {
			parent := parentBySession[current]
			if parent == "" {
				return depth
			}
			if _, ok := parentBySession[parent]; !ok {
				return depth
			}
			current = parent
			depth++
		}
		return depth
	}
	sorted := append([]string(nil), ids...)
	sort.SliceStable(sorted, func(i, j int) bool {
		left, right := depthOf(sorted[i]), depthOf(sorted[j])
		if left != right {
			return left > right
		}
		return sorted[i] < sorted[j]
	})
	return sorted
}

func affectedSessionKeys(ctx context.Context, q sessionQueryer, conversationIDs []string) ([]string, error) {
	if len(conversationIDs) == 0 {
		return nil, nil
	}
	rows, err := q.QueryContext(ctx, `
		SELECT session_key FROM session_bindings
		WHERE conversation_id IN (`+placeholders(len(conversationIDs))+`)
		ORDER BY session_key ASC`, stringsToAny(conversationIDs)...)
	if err != nil {
		return nil, classifyError("store.delete_session", err)
	}
	defer rows.Close()
	keys := make([]string, 0, 4)
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, classifyError("store.delete_session", err)
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		return nil, classifyError("store.delete_session", err)
	}
	return keys, nil
}

type relatedJob struct {
	id     string
	status string
}

func relatedJobStatuses(ctx context.Context, q sessionQueryer, conversationIDs []string) ([]relatedJob, error) {
	if len(conversationIDs) == 0 {
		return nil, nil
	}
	rows, err := q.QueryContext(ctx, `
		SELECT id, status FROM subagent_jobs
		WHERE parent_conversation_id IN (`+placeholders(len(conversationIDs))+`)
		   OR child_conversation_id IN (`+placeholders(len(conversationIDs))+`)
		ORDER BY id ASC`,
		append(stringsToAny(conversationIDs), stringsToAny(conversationIDs)...)...)
	if err != nil {
		return nil, classifyError("store.delete_session", err)
	}
	defer rows.Close()
	jobs := make([]relatedJob, 0, 4)
	for rows.Next() {
		var job relatedJob
		if err := rows.Scan(&job.id, &job.status); err != nil {
			return nil, classifyError("store.delete_session", err)
		}
		jobs = append(jobs, job)
	}
	if err := rows.Err(); err != nil {
		return nil, classifyError("store.delete_session", err)
	}
	return jobs, nil
}

func gatewayQueueStatuses(ctx context.Context, q sessionQueryer, table string, sessionKeys []string) ([]string, error) {
	switch table {
	case "gateway_inbox", "gateway_outbox":
	default:
		return nil, model.NewError(model.CodeInternal, "store.delete_session",
			"unsupported gateway queue table")
	}
	if len(sessionKeys) == 0 {
		return nil, nil
	}
	rows, err := q.QueryContext(ctx,
		`SELECT status FROM `+table+` WHERE session_key IN (`+placeholders(len(sessionKeys))+`)`,
		stringsToAny(sessionKeys)...)
	if err != nil {
		return nil, classifyError("store.delete_session", err)
	}
	defer rows.Close()
	statuses := make([]string, 0, 4)
	for rows.Next() {
		var status string
		if err := rows.Scan(&status); err != nil {
			return nil, classifyError("store.delete_session", err)
		}
		statuses = append(statuses, status)
	}
	if err := rows.Err(); err != nil {
		return nil, classifyError("store.delete_session", err)
	}
	return statuses, nil
}

func countRows(ctx context.Context, q sessionQueryer, table, column string, ids []string) (int, error) {
	switch table {
	case "messages", "usage_events", "approvals", "tool_audit", "cron_runs":
		if column != "session_id" {
			return 0, model.NewError(model.CodeInternal, "store.delete_session", "invalid column")
		}
	case "conversations", "sessions":
		if column != "id" {
			return 0, model.NewError(model.CodeInternal, "store.delete_session", "invalid column")
		}
	case "session_bindings", "session_queue":
		if column != "conversation_id" {
			return 0, model.NewError(model.CodeInternal, "store.delete_session", "invalid column")
		}
	case "gateway_bindings", "gateway_inbox", "gateway_outbox":
		if column != "session_key" {
			return 0, model.NewError(model.CodeInternal, "store.delete_session", "invalid column")
		}
	case "subagent_jobs":
		if column != "id" {
			return 0, model.NewError(model.CodeInternal, "store.delete_session", "invalid column")
		}
	default:
		return 0, model.NewError(model.CodeInternal, "store.delete_session", "unsupported table")
	}
	if len(ids) == 0 {
		return 0, nil
	}
	var count int
	err := q.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM `+table+` WHERE `+column+` IN (`+placeholders(len(ids))+`)`,
		stringsToAny(ids)...).Scan(&count)
	if err != nil {
		return 0, classifyError("store.delete_session", err)
	}
	return count, nil
}

func sessionBindingKeys(ctx context.Context, q sessionQueryer, conversationIDs []string) (map[string][]string, error) {
	keys := make(map[string][]string, len(conversationIDs))
	if len(conversationIDs) == 0 {
		return keys, nil
	}
	rows, err := q.QueryContext(ctx, `
		SELECT session_key, conversation_id FROM session_bindings
		WHERE conversation_id IN (`+placeholders(len(conversationIDs))+`)
		ORDER BY session_key ASC`, stringsToAny(conversationIDs)...)
	if err != nil {
		return nil, classifyError("store.session_bindings", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key, conversationID string
		if err := rows.Scan(&key, &conversationID); err != nil {
			return nil, classifyError("store.session_bindings", err)
		}
		keys[conversationID] = append(keys[conversationID], key)
	}
	if err := rows.Err(); err != nil {
		return nil, classifyError("store.session_bindings", err)
	}
	return keys, nil
}

func sessionBindings(ctx context.Context, q sessionQueryer, conversationID string) ([]model.SessionBindingInfo, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT session_key, user_id, updated_at FROM session_bindings
		WHERE conversation_id = ? ORDER BY session_key ASC`, conversationID)
	if err != nil {
		return nil, classifyError("store.session_bindings", err)
	}
	defer rows.Close()
	bindings := make([]model.SessionBindingInfo, 0, 2)
	for rows.Next() {
		var (
			binding model.SessionBindingInfo
			userID  sql.NullString
			updated int64
		)
		if err := rows.Scan(&binding.SessionKey, &userID, &updated); err != nil {
			return nil, classifyError("store.session_bindings", err)
		}
		binding.UserID = userID.String
		binding.UpdatedAt = timeFromUnix(updated)
		bindings = append(bindings, binding)
	}
	if err := rows.Err(); err != nil {
		return nil, classifyError("store.session_bindings", err)
	}
	return bindings, nil
}

func relatedSubagentJobs(ctx context.Context, q sessionQueryer, conversationID string) ([]model.SessionSubagentInfo, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT id, status, parent_conversation_id, COALESCE(child_conversation_id, ''),
		       created_at, completed_at
		FROM subagent_jobs
		WHERE parent_conversation_id = ? OR child_conversation_id = ?
		ORDER BY created_at ASC, id ASC`, conversationID, conversationID)
	if err != nil {
		return nil, classifyError("store.session_subagents", err)
	}
	defer rows.Close()
	jobs := make([]model.SessionSubagentInfo, 0, 2)
	for rows.Next() {
		var (
			job         model.SessionSubagentInfo
			createdAt   int64
			completedAt sql.NullInt64
		)
		if err := rows.Scan(&job.ID, &job.Status, &job.ParentConversationID,
			&job.ChildConversationID, &createdAt, &completedAt); err != nil {
			return nil, classifyError("store.session_subagents", err)
		}
		job.CreatedAt = timeFromUnix(createdAt)
		if completedAt.Valid {
			completed := timeFromUnix(completedAt.Int64)
			job.CompletedAt = &completed
		}
		jobs = append(jobs, job)
	}
	if err := rows.Err(); err != nil {
		return nil, classifyError("store.session_subagents", err)
	}
	return jobs, nil
}

// conversationSegments returns every session segment of one conversation in
// chronological order, carrying the (already resolved) conversation kind.
func (s *Store) conversationSegments(ctx context.Context, conversationID string, kind model.ConversationKind) ([]model.SessionSummary, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+sessionAdminColumns+`
		FROM sessions s
		WHERE s.conversation_id = ?
		ORDER BY s.started_at ASC, s.id ASC`, conversationID)
	if err != nil {
		return nil, classifyError("store.conversation_segments", err)
	}
	defer rows.Close()
	segments := make([]model.SessionSummary, 0, 4)
	for rows.Next() {
		session, err := scanSessionWith(rows)
		if err != nil {
			return nil, classifyError("store.conversation_segments", err)
		}
		segments = append(segments, sessionSummary(session, kind, ""))
	}
	if err := rows.Err(); err != nil {
		return nil, classifyError("store.conversation_segments", err)
	}
	return segments, nil
}

func sessionSummary(session model.Session, kind model.ConversationKind, title string) model.SessionSummary {
	summary := model.SessionSummary{
		ID:               session.ID,
		ConversationID:   session.ConversationID,
		ConversationKind: kind,
		Title:            title,
		ParentSessionID:  session.ParentSessionID,
		Source:           session.Source,
		Model:            session.Model,
		Status:           session.Status,
		StartedAt:        session.StartedAt,
		EndReason:        session.EndReason,
		MessageCount:     session.MessageCount,
		ToolCallCount:    session.ToolCallCount,
		Usage:            session.Usage,
	}
	if session.EndedAt != nil {
		ended := *session.EndedAt
		summary.EndedAt = &ended
	}
	return summary
}

func placeholders(count int) string {
	if count <= 0 {
		return ""
	}
	return strings.TrimSuffix(strings.Repeat("?,", count), ",")
}

func stringsToAny(values []string) []any {
	args := make([]any, len(values))
	for index, value := range values {
		args[index] = value
	}
	return args
}
