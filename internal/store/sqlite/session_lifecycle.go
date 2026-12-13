package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"

	"shelton/internal/model"
)

// ResumeConversationResult describes the segment a key was bound to.
type ResumeConversationResult struct {
	ConversationID      string
	SessionID           string
	SessionKey          string
	Created             bool
	FollowedCompression bool
}

// ForkConversationResult describes the independent conversation copy.
type ForkConversationResult struct {
	ConversationID string
	SessionID      string
	SessionKey     string
	MessageCount   int
}

// ArchiveConversation hides a conversation without deleting history.
func (s *Store) ArchiveConversation(ctx context.Context, identifier, reason string, now time.Time) error {
	conversationID, err := resolveConversationIdentifier(ctx, s.db, strings.TrimSpace(identifier))
	if err != nil {
		return err
	}
	now = normalizeTime(now, time.Now().UTC())
	return s.withWriteTx(ctx, "store.archive_conversation", func(ctx context.Context, tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE conversations
			SET archived_at = COALESCE(archived_at, ?), archive_reason = COALESCE(NULLIF(?, ''), archive_reason)
			WHERE id = ?`, now.Unix(), strings.TrimSpace(reason), conversationID)
		if err != nil {
			return classifyError("store.archive_conversation", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return classifyError("store.archive_conversation", err)
		}
		if affected == 0 {
			return notFound("store.archive_conversation", "conversation", conversationID)
		}
		return nil
	})
}

// UnarchiveConversation makes an archived conversation visible again.
func (s *Store) UnarchiveConversation(ctx context.Context, identifier string) error {
	conversationID, err := resolveConversationIdentifier(ctx, s.db, strings.TrimSpace(identifier))
	if err != nil {
		return err
	}
	return s.withWriteTx(ctx, "store.unarchive_conversation", func(ctx context.Context, tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE conversations SET archived_at = NULL, archive_reason = NULL WHERE id = ?`,
			conversationID)
		if err != nil {
			return classifyError("store.unarchive_conversation", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return classifyError("store.unarchive_conversation", err)
		}
		if affected == 0 {
			return notFound("store.unarchive_conversation", "conversation", conversationID)
		}
		return nil
	})
}

// ResumeConversation binds a key to a conversation's active segment. An ended
// conversation gets a new active continuation segment; the old segment stays
// immutable.
func (s *Store) ResumeConversation(ctx context.Context, identifier, key, newSessionID string,
	switchKey bool, now time.Time,
) (ResumeConversationResult, error) {
	identifier = strings.TrimSpace(identifier)
	key = strings.TrimSpace(key)
	if identifier == "" || key == "" {
		return ResumeConversationResult{}, model.NewError(model.CodeInvalidInput,
			"store.resume_conversation", "session identifier and key are required")
	}
	conversationID, requestedSessionID, _, err := resolveSessionTarget(ctx, s.db, identifier)
	if err != nil {
		return ResumeConversationResult{}, err
	}
	conversation, err := s.GetConversation(ctx, conversationID)
	if err != nil {
		return ResumeConversationResult{}, err
	}
	if conversation.ArchivedAt != nil {
		return ResumeConversationResult{}, model.NewError(model.CodeConflict,
			"store.resume_conversation", "conversation is archived")
	}

	now = normalizeTime(now, time.Now().UTC())
	result := ResumeConversationResult{ConversationID: conversationID, SessionKey: key}
	active, activeErr := s.ActiveSession(ctx, conversationID)
	if activeErr == nil {
		result.SessionID = active.ID
		result.FollowedCompression = requestedSessionID != "" && requestedSessionID != active.ID
	} else if !model.IsCode(activeErr, model.CodeNotFound) {
		return ResumeConversationResult{}, activeErr
	} else {
		last, lastErr := latestSession(ctx, s.db, conversationID)
		if lastErr != nil {
			return ResumeConversationResult{}, lastErr
		}
		if last.Status == model.SessionInterrupted {
			reactivated, reactivateErr := s.ReactivateSession(ctx, last.ID)
			if reactivateErr != nil {
				return ResumeConversationResult{}, reactivateErr
			}
			result.SessionID = reactivated.ID
		} else {
			if strings.TrimSpace(newSessionID) == "" {
				return ResumeConversationResult{}, model.NewError(model.CodeInvalidInput,
					"store.resume_conversation", "new continuation session id is required")
			}
			continuation := model.Session{
				ID: newSessionID, ConversationID: conversationID, ParentSessionID: last.ID,
				Source: model.SourceResume, Model: last.Model, ModelConfig: append([]byte(nil), last.ModelConfig...),
				Status: model.SessionActive, StartedAt: now, Metadata: map[string]string{
					"resumed_from_session_id": last.ID,
				},
			}
			if err := s.CreateSession(ctx, continuation); err != nil {
				return ResumeConversationResult{}, err
			}
			result.SessionID = continuation.ID
			result.Created = true
			result.FollowedCompression = false
		}
	}

	existing, bindingErr := s.Binding(ctx, key)
	if bindingErr != nil && !model.IsCode(bindingErr, model.CodeNotFound) {
		return ResumeConversationResult{}, bindingErr
	}
	if bindingErr == nil && existing.ConversationID != conversationID {
		if !switchKey {
			return ResumeConversationResult{}, model.NewError(model.CodeConflict,
				"store.resume_conversation", "session key is bound to another conversation")
		}
		if err := s.endActiveSession(ctx, existing.ActiveSessionID, model.SessionEndReasonResumedOther, now); err != nil {
			return ResumeConversationResult{}, err
		}
	}
	if err := s.BindSession(ctx, Binding{
		SessionKey: key, ConversationID: conversationID, ActiveSessionID: result.SessionID, UpdatedAt: now,
	}); err != nil {
		return ResumeConversationResult{}, err
	}
	return result, nil
}

func (s *Store) endActiveSession(ctx context.Context, sessionID, reason string, now time.Time) error {
	if strings.TrimSpace(sessionID) == "" {
		return nil
	}
	return s.withWriteTx(ctx, "store.end_session", func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			UPDATE sessions SET status = ?, ended_at = ?, end_reason = ?
			WHERE id = ? AND status = ?`,
			string(model.SessionEnded), now.Unix(), reason, sessionID, string(model.SessionActive))
		return classifyError("store.end_session", err)
	})
}

// ForkConversation copies a completed transcript prefix into a new independent
// conversation and binds key to its active segment.
func (s *Store) ForkConversation(ctx context.Context, identifier, conversationID, sessionID, key, title string,
	boundaryMessageID int64, now time.Time,
) (ForkConversationResult, error) {
	identifier = strings.TrimSpace(identifier)
	if identifier == "" || conversationID == "" || sessionID == "" {
		return ForkConversationResult{}, model.NewError(model.CodeInvalidInput,
			"store.fork_conversation", "source, conversation id and session id are required")
	}
	sourceConversationID, _, _, err := resolveSessionTarget(ctx, s.db, identifier)
	if err != nil {
		return ForkConversationResult{}, err
	}
	source, err := s.GetConversation(ctx, sourceConversationID)
	if err != nil {
		return ForkConversationResult{}, err
	}
	last, err := latestSession(ctx, s.db, sourceConversationID)
	if err != nil {
		return ForkConversationResult{}, err
	}
	now = normalizeTime(now, time.Now().UTC())

	var copied []model.Message
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, role, content, tool_call_id, tool_calls, tool_name,
		       reasoning, extras, token_count, finish_reason, created_at
		FROM messages
		WHERE conversation_id = ? AND (? = 0 OR id <= ?)
		ORDER BY id ASC`, sourceConversationID, boundaryMessageID, boundaryMessageID)
	if err != nil {
		return ForkConversationResult{}, classifyError("store.fork_conversation", err)
	}
	for rows.Next() {
		message, scanErr := scanMessage(rows)
		if scanErr != nil {
			rows.Close()
			return ForkConversationResult{}, classifyError("store.fork_conversation", scanErr)
		}
		copied = append(copied, message)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return ForkConversationResult{}, classifyError("store.fork_conversation", err)
	}
	rows.Close()

	metadata := make(map[string]string, len(source.Metadata)+2)
	for k, v := range source.Metadata {
		metadata[k] = v
	}
	metadata["forked_from_session_id"] = last.ID
	if boundaryMessageID > 0 {
		metadata["forked_from_message_id"] = strconv.FormatInt(boundaryMessageID, 10)
	}
	forkedConversation := model.Conversation{
		ID: conversationID, Kind: source.Kind, Title: strings.TrimSpace(title),
		ParentConversationID: sourceConversationID, CreatedAt: now, UpdatedAt: now,
		ForkedFromConversationID: sourceConversationID, Metadata: metadata,
	}
	forkedSession := model.Session{
		ID: sessionID, ConversationID: conversationID, ParentSessionID: last.ID,
		Source: model.SourceFork, Model: last.Model, ModelConfig: append([]byte(nil), last.ModelConfig...),
		Status: model.SessionActive, StartedAt: now,
	}
	prepared := make([]preparedMessage, len(copied))
	toolCalls := 0
	for i, message := range copied {
		item, prepErr := prepareMessage(message, now)
		if prepErr != nil {
			return ForkConversationResult{}, prepErr
		}
		prepared[i] = item
		toolCalls += len(item.message.ToolCalls)
	}

	err = s.withWriteTx(ctx, "store.fork_conversation", func(ctx context.Context, tx *sql.Tx) error {
		conversationMetadata, marshalErr := marshalStringMap(forkedConversation.Metadata)
		if marshalErr != nil {
			return marshalErr
		}
		if _, txErr := tx.ExecContext(ctx, `
			INSERT INTO conversations
				(id, kind, title, parent_conversation_id, created_at, updated_at,
				 forked_from_conversation_id, metadata)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			forkedConversation.ID, string(forkedConversation.Kind), nullString(forkedConversation.Title),
			nullString(forkedConversation.ParentConversationID), now.Unix(), now.Unix(),
			sourceConversationID, conversationMetadata); txErr != nil {
			return classifyError("store.fork_conversation", txErr)
		}
		sessionMetadata, marshalErr := marshalStringMap(forkedSession.Metadata)
		if marshalErr != nil {
			return marshalErr
		}
		if _, txErr := tx.ExecContext(ctx, `
			INSERT INTO sessions
				(id, conversation_id, parent_session_id, source, model, model_config,
				 status, started_at, metadata)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			forkedSession.ID, forkedSession.ConversationID, nullString(forkedSession.ParentSessionID),
			string(forkedSession.Source), nullString(forkedSession.Model),
			nullBytes(forkedSession.ModelConfig), string(forkedSession.Status), now.Unix(),
			sessionMetadata); txErr != nil {
			return classifyError("store.fork_conversation", txErr)
		}
		if len(prepared) > 0 {
			if _, txErr := appendPreparedMessagesTx(ctx, tx, "store.fork_conversation", sessionID, prepared, toolCalls, now.Unix()); txErr != nil {
				return txErr
			}
		}
		if key != "" {
			if _, txErr := tx.ExecContext(ctx, `
				INSERT INTO session_bindings
					(session_key, conversation_id, active_session_id, updated_at)
				VALUES (?, ?, ?, ?)
				ON CONFLICT(session_key) DO UPDATE SET
					conversation_id = excluded.conversation_id,
					active_session_id = excluded.active_session_id,
					updated_at = excluded.updated_at`,
				key, conversationID, sessionID, now.Unix()); txErr != nil {
				return classifyError("store.fork_conversation", txErr)
			}
		}
		return nil
	})
	if err != nil {
		return ForkConversationResult{}, err
	}
	return ForkConversationResult{ConversationID: conversationID, SessionID: sessionID,
		SessionKey: key, MessageCount: len(copied)}, nil
}

func resolveConversationIdentifier(ctx context.Context, q sessionQueryer, identifier string) (string, error) {
	if identifier == "" {
		return "", model.NewError(model.CodeInvalidInput, "store.resolve_conversation", "identifier is empty")
	}
	var conversationID string
	err := q.QueryRowContext(ctx, `SELECT id FROM conversations WHERE id = ?`, identifier).Scan(&conversationID)
	if err == nil {
		return conversationID, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", classifyError("store.resolve_conversation", err)
	}
	conversationID, _, _, err = resolveSessionTarget(ctx, q, identifier)
	return conversationID, err
}

func latestSession(ctx context.Context, q sessionQueryer, conversationID string) (model.Session, error) {
	row := q.QueryRowContext(ctx, `
		SELECT id, conversation_id, parent_session_id, source, model, model_config,
		       prompt_snapshot, status, started_at, ended_at, end_reason,
		       message_count, tool_call_count, input_tokens, output_tokens,
		       cache_read_tokens, cache_write_tokens, reasoning_tokens, cost_usd, metadata
		FROM sessions WHERE conversation_id = ?
		ORDER BY started_at DESC, id DESC LIMIT 1`, conversationID)
	session, err := scanSession(row)
	if errors.Is(err, sql.ErrNoRows) {
		return model.Session{}, notFound("store.latest_session", "session for conversation", conversationID)
	}
	if err != nil {
		return model.Session{}, classifyError("store.latest_session", err)
	}
	return session, nil
}
