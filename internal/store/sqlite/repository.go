package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"shelton/internal/model"
)

// Binding links an external routing key (platform chat, CLI session name) to a
// conversation and its current session segment.
type Binding struct {
	SessionKey      string
	ConversationID  string
	ActiveSessionID string
	UserID          string
	UpdatedAt       time.Time
}

// MessageSearchHit is one full-text match. Hits may come from compressed
// session segments, so each carries its session and conversation id.
type MessageSearchHit struct {
	Message        model.Message
	SessionID      string
	ConversationID string
	CreatedAt      time.Time
}

// CreateConversation inserts a conversation. Zero timestamps default to now.
func (s *Store) CreateConversation(ctx context.Context, conversation model.Conversation) error {
	if err := conversation.Validate(); err != nil {
		return err
	}
	now := time.Now().UTC()
	created := normalizeTime(conversation.CreatedAt, now)
	updated := normalizeTime(conversation.UpdatedAt, now)
	if updated.Before(created) {
		updated = created
	}
	metadata, err := marshalStringMap(conversation.Metadata)
	if err != nil {
		return err
	}

	var archivedAt any
	if conversation.ArchivedAt != nil {
		archivedAt = normalizeTime(*conversation.ArchivedAt, now).Unix()
	}
	return s.withWriteTx(ctx, "store.create_conversation", func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO conversations
				(id, kind, title, parent_conversation_id, created_at, updated_at,
				 archived_at, archive_reason, forked_from_conversation_id, metadata)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			conversation.ID,
			string(conversation.Kind),
			nullString(conversation.Title),
			nullString(conversation.ParentConversationID),
			created.Unix(),
			updated.Unix(),
			archivedAt,
			nullString(conversation.ArchiveReason),
			nullString(conversation.ForkedFromConversationID),
			metadata,
		)
		return classifyError("store.create_conversation", err)
	})
}

// GetConversation loads a conversation by id.
func (s *Store) GetConversation(ctx context.Context, id string) (model.Conversation, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, kind, title, parent_conversation_id, created_at, updated_at,
		       archived_at, archive_reason, forked_from_conversation_id, metadata
		FROM conversations WHERE id = ?`, id)

	var (
		conversation  model.Conversation
		kind          string
		title         sql.NullString
		parentID      sql.NullString
		createdAt     int64
		updatedAt     int64
		archivedAt    sql.NullInt64
		archiveReason sql.NullString
		forkedFrom    sql.NullString
		metadata      sql.NullString
	)
	if err := row.Scan(&conversation.ID, &kind, &title, &parentID, &createdAt, &updatedAt,
		&archivedAt, &archiveReason, &forkedFrom, &metadata); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return model.Conversation{}, notFound("store.get_conversation", "conversation", id)
		}
		return model.Conversation{}, classifyError("store.get_conversation", err)
	}
	conversation.Kind = model.ConversationKind(kind)
	conversation.ParentConversationID = parentID.String
	conversation.ArchiveReason = archiveReason.String
	conversation.ForkedFromConversationID = forkedFrom.String
	if archivedAt.Valid {
		archived := timeFromUnix(archivedAt.Int64)
		conversation.ArchivedAt = &archived
	}
	conversation.CreatedAt = timeFromUnix(createdAt)
	conversation.UpdatedAt = timeFromUnix(updatedAt)
	decodedMetadata, err := unmarshalStringMap(metadata)
	if err != nil {
		return model.Conversation{}, err
	}
	conversation.Metadata = decodedMetadata
	conversation.Title = conversationDisplayTitle(title.String, decodedMetadata)
	return conversation, nil
}

// CreateSession inserts a session segment. Zero timestamps default to now.
func (s *Store) CreateSession(ctx context.Context, session model.Session) error {
	if err := session.Validate(); err != nil {
		return err
	}
	started := normalizeTime(session.StartedAt, time.Now().UTC())
	var endedAt any
	if session.EndedAt != nil {
		endedAt = normalizeTime(*session.EndedAt, started).Unix()
	}
	metadata, err := marshalStringMap(session.Metadata)
	if err != nil {
		return err
	}

	return s.withWriteTx(ctx, "store.create_session", func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO sessions (
				id, conversation_id, parent_session_id, source, model, model_config,
				prompt_snapshot, status, started_at, ended_at, end_reason,
				message_count, tool_call_count, input_tokens, output_tokens,
				cache_read_tokens, cache_write_tokens, reasoning_tokens, cost_usd, metadata
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			session.ID,
			session.ConversationID,
			nullString(session.ParentSessionID),
			string(session.Source),
			nullString(session.Model),
			nullBytes(session.ModelConfig),
			nullBytes(session.PromptSnapshot),
			string(session.Status),
			started.Unix(),
			endedAt,
			nullString(session.EndReason),
			session.MessageCount,
			session.ToolCallCount,
			session.Usage.InputTokens,
			session.Usage.OutputTokens,
			session.Usage.CacheReadTokens,
			session.Usage.CacheWriteTokens,
			session.Usage.ReasoningTokens,
			session.Usage.CostUSD,
			metadata,
		)
		return classifyError("store.create_session", err)
	})
}

// GetSession loads a session segment by id.
func (s *Store) GetSession(ctx context.Context, id string) (model.Session, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, conversation_id, parent_session_id, source, model, model_config,
		       prompt_snapshot, status, started_at, ended_at, end_reason,
		       message_count, tool_call_count, input_tokens, output_tokens,
		       cache_read_tokens, cache_write_tokens, reasoning_tokens, cost_usd, metadata
		FROM sessions WHERE id = ?`, id)

	session, err := scanSession(row)
	if errors.Is(err, sql.ErrNoRows) {
		return model.Session{}, notFound("store.get_session", "session", id)
	}
	if err != nil {
		return model.Session{}, classifyError("store.get_session", err)
	}
	return session, nil
}

// SessionPromptSnapshot returns the frozen system prompt stored for a session.
// A session without a snapshot returns nil, nil.
func (s *Store) SessionPromptSnapshot(ctx context.Context, sessionID string) (json.RawMessage, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, model.NewError(model.CodeInvalidInput, "store.session_prompt", "session id is empty")
	}
	var snapshot sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT prompt_snapshot FROM sessions WHERE id = ?`, sessionID).Scan(&snapshot)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFound("store.session_prompt", "session", sessionID)
	}
	if err != nil {
		return nil, classifyError("store.session_prompt", err)
	}
	if !snapshot.Valid || snapshot.String == "" {
		return nil, nil
	}
	if !json.Valid([]byte(snapshot.String)) {
		return nil, model.NewError(model.CodeStore, "store.session_prompt",
			fmt.Sprintf("session %q prompt snapshot is invalid JSON", sessionID))
	}
	return json.RawMessage(snapshot.String), nil
}

// SetSessionPromptSnapshot writes the frozen system prompt for a session. It
// overwrites an existing snapshot so a model/config change can rebuild at a
// session boundary; callers must not change it mid-session.
func (s *Store) SetSessionPromptSnapshot(ctx context.Context, sessionID string, snapshot json.RawMessage) error {
	if strings.TrimSpace(sessionID) == "" {
		return model.NewError(model.CodeInvalidInput, "store.set_session_prompt", "session id is empty")
	}
	if len(snapshot) == 0 || !json.Valid(snapshot) {
		return model.NewError(model.CodeInvalidInput, "store.set_session_prompt",
			"prompt snapshot must be valid JSON")
	}
	return s.withWriteTx(ctx, "store.set_session_prompt", func(ctx context.Context, tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx,
			`UPDATE sessions SET prompt_snapshot = ? WHERE id = ?`, string(snapshot), sessionID)
		if err != nil {
			return classifyError("store.set_session_prompt", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return classifyError("store.set_session_prompt", err)
		}
		if affected == 0 {
			return notFound("store.set_session_prompt", "session", sessionID)
		}
		return nil
	})
}

// SetSessionModel records the model selected for an active segment. The next
// turn uses it after the runtime rebuilds the session runner; historical
// segments keep the model they ran with.
func (s *Store) SetSessionModel(ctx context.Context, sessionID, modelSpec string) error {
	if strings.TrimSpace(sessionID) == "" {
		return model.NewError(model.CodeInvalidInput, "store.set_session_model", "session id is empty")
	}
	modelSpec = strings.TrimSpace(modelSpec)
	if modelSpec == "" {
		return model.NewError(model.CodeInvalidInput, "store.set_session_model", "model is empty")
	}
	return s.withWriteTx(ctx, "store.set_session_model", func(ctx context.Context, tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx,
			`UPDATE sessions SET model = ? WHERE id = ? AND status = ?`,
			modelSpec, sessionID, string(model.SessionActive))
		if err != nil {
			return classifyError("store.set_session_model", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return classifyError("store.set_session_model", err)
		}
		if affected == 0 {
			var status string
			lookupErr := tx.QueryRowContext(ctx,
				`SELECT status FROM sessions WHERE id = ?`, sessionID).Scan(&status)
			if errors.Is(lookupErr, sql.ErrNoRows) {
				return notFound("store.set_session_model", "session", sessionID)
			}
			if lookupErr != nil {
				return classifyError("store.set_session_model", lookupErr)
			}
			return model.NewError(model.CodeConflict, "store.set_session_model",
				fmt.Sprintf("session %q is not active", sessionID))
		}
		return nil
	})
}

// ActiveSession returns the most recent active segment of a conversation.
func (s *Store) ActiveSession(ctx context.Context, conversationID string) (model.Session, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, conversation_id, parent_session_id, source, model, model_config,
		       prompt_snapshot, status, started_at, ended_at, end_reason,
		       message_count, tool_call_count, input_tokens, output_tokens,
		       cache_read_tokens, cache_write_tokens, reasoning_tokens, cost_usd, metadata
		FROM sessions
		WHERE conversation_id = ? AND status = ?
		ORDER BY started_at DESC, id DESC
		LIMIT 1`, conversationID, string(model.SessionActive))

	session, err := scanSession(row)
	if errors.Is(err, sql.ErrNoRows) {
		return model.Session{}, notFound("store.active_session", "active session for conversation", conversationID)
	}
	if err != nil {
		return model.Session{}, classifyError("store.active_session", err)
	}
	return session, nil
}

// SessionListItem is one session segment joined with its conversation metadata
// and, for the active segment of a conversation, the session key that is bound
// to it. Dashboard and other read-only views use it without opening SQLite.
type SessionListItem struct {
	Session           model.Session
	ConversationKind  model.ConversationKind
	ConversationTitle string
	SessionKey        string
	Archived          bool
}

// ListSessions returns the most recent session segments across every
// conversation, newest first. limit is clamped to 1..200.
func (s *Store) ListSessions(ctx context.Context, limit int) ([]SessionListItem, error) {
	return s.listSessions(ctx, limit, false)
}

// ListSessionsIncludingArchived returns sessions including archived
// conversations for dashboard maintenance views.
func (s *Store) ListSessionsIncludingArchived(ctx context.Context, limit int) ([]SessionListItem, error) {
	return s.listSessions(ctx, limit, true)
}

func (s *Store) listSessions(ctx context.Context, limit int, includeArchived bool) ([]SessionListItem, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	archivedWhere := "WHERE c.archived_at IS NULL"
	if includeArchived {
		archivedWhere = "WHERE 1=1"
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT s.id, s.conversation_id, s.parent_session_id, s.source, s.model, s.model_config,
		       s.prompt_snapshot, s.status, s.started_at, s.ended_at, s.end_reason,
		       s.message_count, s.tool_call_count, s.input_tokens, s.output_tokens,
		       s.cache_read_tokens, s.cache_write_tokens, s.reasoning_tokens, s.cost_usd, s.metadata,
		       c.kind, c.title, c.metadata, c.archived_at IS NOT NULL,
		       (SELECT b.session_key FROM session_bindings b
		        WHERE b.active_session_id = s.id
		        ORDER BY b.updated_at DESC, b.session_key ASC LIMIT 1),
		       (SELECT r.id FROM sessions r
		        WHERE r.conversation_id = s.conversation_id
		        ORDER BY r.started_at ASC, r.rowid ASC LIMIT 1)
		FROM sessions s
		JOIN conversations c ON c.id = s.conversation_id
		`+archivedWhere+`
		  AND s.id = (SELECT l.id FROM sessions l
		              WHERE l.conversation_id = s.conversation_id
		              ORDER BY l.started_at DESC, l.id DESC LIMIT 1)
		ORDER BY s.started_at DESC, s.id DESC
		LIMIT ?`, limit)
	if err != nil {
		return nil, classifyError("store.list_sessions", err)
	}
	defer rows.Close()

	items := make([]SessionListItem, 0, limit)
	for rows.Next() {
		var (
			kind     string
			title    sql.NullString
			metadata sql.NullString
			key      sql.NullString
			archived bool
			stableID sql.NullString
		)
		session, err := scanSessionWith(rows, &kind, &title, &metadata, &archived, &key, &stableID)
		if err != nil {
			return nil, classifyError("store.list_sessions", err)
		}
		decoded, err := unmarshalStringMap(metadata)
		if err != nil {
			return nil, err
		}
		if stableID.Valid && stableID.String != "" {
			session.ID = stableID.String
		}
		items = append(items, SessionListItem{
			Session:           session,
			ConversationKind:  model.ConversationKind(kind),
			ConversationTitle: conversationDisplayTitle(title.String, decoded),
			SessionKey:        key.String,
			Archived:          archived,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, classifyError("store.list_sessions", err)
	}
	return items, nil
}

// ActiveSessionKey returns the session key whose binding points at sessionID,
// or "" when the segment is historical or unbound.
func (s *Store) ActiveSessionKey(ctx context.Context, sessionID string) (string, error) {
	if strings.TrimSpace(sessionID) == "" {
		return "", model.NewError(model.CodeInvalidInput, "store.active_session_key", "session id is empty")
	}
	var key string
	err := s.db.QueryRowContext(ctx,
		`SELECT session_key FROM session_bindings WHERE active_session_id = ? LIMIT 1`,
		sessionID).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", classifyError("store.active_session_key", err)
	}
	return key, nil
}

func scanSession(row interface{ Scan(...any) error }) (model.Session, error) {
	return scanSessionWith(row)
}

// scanSessionWith scans the standard session column list followed by any
// caller-specific columns (dashboard joins conversation and binding data).
func scanSessionWith(row interface{ Scan(...any) error }, extra ...any) (model.Session, error) {
	var (
		session     model.Session
		parentID    sql.NullString
		source      string
		modelName   sql.NullString
		modelConfig sql.NullString
		prompt      sql.NullString
		status      string
		startedAt   int64
		endedAt     sql.NullInt64
		endReason   sql.NullString
		metadata    sql.NullString
	)
	targets := []any{
		&session.ID,
		&session.ConversationID,
		&parentID,
		&source,
		&modelName,
		&modelConfig,
		&prompt,
		&status,
		&startedAt,
		&endedAt,
		&endReason,
		&session.MessageCount,
		&session.ToolCallCount,
		&session.Usage.InputTokens,
		&session.Usage.OutputTokens,
		&session.Usage.CacheReadTokens,
		&session.Usage.CacheWriteTokens,
		&session.Usage.ReasoningTokens,
		&session.Usage.CostUSD,
		&metadata,
	}
	targets = append(targets, extra...)
	if err := row.Scan(targets...); err != nil {
		return model.Session{}, err
	}
	session.ParentSessionID = parentID.String
	session.Source = model.Source(source)
	session.Model = modelName.String
	session.ModelConfig = rawOrNil(modelConfig)
	session.PromptSnapshot = rawOrNil(prompt)
	session.Status = model.SessionStatus(status)
	session.StartedAt = timeFromUnix(startedAt)
	if endedAt.Valid {
		ended := timeFromUnix(endedAt.Int64)
		session.EndedAt = &ended
	}
	session.EndReason = endReason.String
	metadataMap, err := unmarshalStringMap(metadata)
	if err != nil {
		return model.Session{}, err
	}
	session.Metadata = metadataMap
	if err := session.Validate(); err != nil {
		return model.Session{}, model.WrapError(model.CodeStore, "store.scan_session", err)
	}
	return session, nil
}

type preparedMessage struct {
	message   model.Message
	content   any
	toolCalls any
	reasoning any
	extras    any
}

func prepareMessage(message model.Message, fallback time.Time) (preparedMessage, error) {
	if err := message.Validate(); err != nil {
		return preparedMessage{}, err
	}
	message.CreatedAt = normalizeTime(message.CreatedAt, fallback)

	content, err := marshalRaw(message.Content)
	if err != nil {
		return preparedMessage{}, err
	}
	toolCalls, err := marshalRaw(message.ToolCalls)
	if err != nil {
		return preparedMessage{}, err
	}
	var reasoning any
	if message.Reasoning != nil {
		raw, err := model.MarshalStable(message.Reasoning)
		if err != nil {
			return preparedMessage{}, model.WrapError(model.CodeInvalidInput, "store.marshal", err)
		}
		reasoning = string(raw)
	}
	var extras any
	if len(message.Extras) > 0 {
		raw, err := model.MarshalStable(message.Extras)
		if err != nil {
			return preparedMessage{}, model.WrapError(model.CodeInvalidInput, "store.marshal", err)
		}
		extras = string(raw)
	}
	return preparedMessage{
		message:   message,
		content:   content,
		toolCalls: toolCalls,
		reasoning: reasoning,
		extras:    extras,
	}, nil
}

// AppendMessage appends a message to a session, assigning its sequence number
// and database id, and updates session counters. CreatedAt defaults to now and
// is stored with second precision.
func (s *Store) AppendMessage(ctx context.Context, sessionID string, message model.Message) (model.Message, error) {
	stored, err := s.AppendMessages(ctx, sessionID, []model.Message{message})
	if err != nil {
		return model.Message{}, err
	}
	return stored[0], nil
}

// AppendMessages appends a batch of messages in one transaction. Sequence
// numbers are contiguous and assigned in slice order, so callers can persist an
// assistant tool-call message and its tool results atomically. CreatedAt
// defaults to one shared timestamp for messages without an explicit time.
func (s *Store) AppendMessages(ctx context.Context, sessionID string, messages []model.Message) ([]model.Message, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, model.NewError(model.CodeInvalidInput, "store.append_messages", "session id is empty")
	}
	if len(messages) == 0 {
		return nil, model.NewError(model.CodeInvalidInput, "store.append_messages", "messages are empty")
	}

	now := time.Now().UTC()
	prepared := make([]preparedMessage, len(messages))
	toolCallCount := 0
	var newest int64
	for i, message := range messages {
		item, err := prepareMessage(message, now)
		if err != nil {
			return nil, err
		}
		prepared[i] = item
		toolCallCount += len(item.message.ToolCalls)
		if created := item.message.CreatedAt.Unix(); created > newest {
			newest = created
		}
	}

	var stored []model.Message
	err := s.withWriteTx(ctx, "store.append_messages", func(ctx context.Context, tx *sql.Tx) error {
		var err error
		stored, err = appendPreparedMessagesTx(ctx, tx, "store.append_messages", sessionID, prepared, toolCallCount, newest)
		return err
	})
	if err != nil {
		return nil, err
	}
	return stored, nil
}

// appendPreparedMessagesTx inserts prepared messages for one session and
// updates the session/conversation counters. It runs inside the caller's write
// transaction so specialized writes (such as subagent delivery) can append
// messages and their bookkeeping atomically.
func appendPreparedMessagesTx(ctx context.Context, tx *sql.Tx, op, sessionID string,
	prepared []preparedMessage, toolCallCount int, newest int64) ([]model.Message, error) {
	var conversationID string
	err := tx.QueryRowContext(ctx, `SELECT conversation_id FROM sessions WHERE id = ?`, sessionID).Scan(&conversationID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, notFound(op, "session", sessionID)
	}
	if err != nil {
		return nil, classifyError(op, err)
	}

	var seq int64
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(seq), 0) + 1 FROM messages WHERE session_id = ?`, sessionID,
	).Scan(&seq); err != nil {
		return nil, classifyError(op, err)
	}

	stored, err := insertPreparedMessages(ctx, tx, conversationID, sessionID, seq, prepared)
	if err != nil {
		return nil, err
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE sessions
		SET message_count = message_count + ?, tool_call_count = tool_call_count + ?
		WHERE id = ?`, len(prepared), toolCallCount, sessionID); err != nil {
		return nil, classifyError(op, err)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE conversations SET updated_at = MAX(updated_at, ?) WHERE id = ?`,
		newest, conversationID); err != nil {
		return nil, classifyError(op, err)
	}
	return stored, nil
}

// CompactSession starts a new compressed segment atomically. The child session
// must be active, belong to the parent's conversation, and name the parent in
// ParentSessionID. Tail messages are copied verbatim (same content and
// timestamps, new ids and sequence numbers) into the child. The parent is
// marked ended with SessionEndReasonCompressed and every binding that pointed
// at it is redirected to the child. Old messages remain untouched and
// full-text searchable.
func (s *Store) CompactSession(ctx context.Context, parentSessionID string, child model.Session, tail []model.Message) ([]model.Message, error) {
	if strings.TrimSpace(parentSessionID) == "" {
		return nil, model.NewError(model.CodeInvalidInput, "store.compact_session", "parent session id is empty")
	}
	if err := child.Validate(); err != nil {
		return nil, err
	}
	if child.ParentSessionID != parentSessionID {
		return nil, model.NewError(model.CodeInvalidInput, "store.compact_session",
			"child session does not reference the parent session")
	}
	if child.Status != model.SessionActive {
		return nil, model.NewError(model.CodeInvalidInput, "store.compact_session",
			"child session must be active")
	}
	if len(tail) == 0 {
		return nil, model.NewError(model.CodeInvalidInput, "store.compact_session", "tail messages are empty")
	}
	if err := model.ValidateSequence(tail); err != nil {
		return nil, model.WrapError(model.CodeInvalidSequence, "store.compact_session", err)
	}

	now := time.Now().UTC()
	started := normalizeTime(child.StartedAt, now)
	metadata, err := marshalStringMap(child.Metadata)
	if err != nil {
		return nil, err
	}
	prepared := make([]preparedMessage, len(tail))
	toolCallCount := 0
	for i, message := range tail {
		item, err := prepareMessage(message, now)
		if err != nil {
			return nil, err
		}
		prepared[i] = item
		toolCallCount += len(item.message.ToolCalls)
	}

	var stored []model.Message
	err = s.withWriteTx(ctx, "store.compact_session", func(ctx context.Context, tx *sql.Tx) error {
		var (
			parentConversationID string
			parentStatus         string
		)
		err := tx.QueryRowContext(ctx,
			`SELECT conversation_id, status FROM sessions WHERE id = ?`, parentSessionID).
			Scan(&parentConversationID, &parentStatus)
		if errors.Is(err, sql.ErrNoRows) {
			return notFound("store.compact_session", "session", parentSessionID)
		}
		if err != nil {
			return classifyError("store.compact_session", err)
		}
		if parentStatus != string(model.SessionActive) {
			return model.NewError(model.CodeConflict, "store.compact_session",
				fmt.Sprintf("session %q is not active", parentSessionID))
		}
		if parentConversationID != child.ConversationID {
			return model.NewError(model.CodeInvalidInput, "store.compact_session",
				"child session belongs to a different conversation")
		}

		_, err = tx.ExecContext(ctx, `
			INSERT INTO sessions (
				id, conversation_id, parent_session_id, source, model, model_config,
				prompt_snapshot, status, started_at, ended_at, end_reason,
				message_count, tool_call_count, input_tokens, output_tokens,
				cache_read_tokens, cache_write_tokens, reasoning_tokens, cost_usd, metadata
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			child.ID,
			child.ConversationID,
			parentSessionID,
			string(child.Source),
			nullString(child.Model),
			nullBytes(child.ModelConfig),
			nullBytes(child.PromptSnapshot),
			string(child.Status),
			started.Unix(),
			nil,
			nil,
			0,
			0,
			child.Usage.InputTokens,
			child.Usage.OutputTokens,
			child.Usage.CacheReadTokens,
			child.Usage.CacheWriteTokens,
			child.Usage.ReasoningTokens,
			child.Usage.CostUSD,
			metadata,
		)
		if err != nil {
			return classifyError("store.compact_session", err)
		}

		stored, err = insertPreparedMessages(ctx, tx, child.ConversationID, child.ID, 1, prepared)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE sessions
			SET message_count = message_count + ?, tool_call_count = tool_call_count + ?
			WHERE id = ?`, len(prepared), toolCallCount, child.ID); err != nil {
			return classifyError("store.compact_session", err)
		}

		if _, err := tx.ExecContext(ctx, `
			UPDATE sessions
			SET status = ?, ended_at = ?, end_reason = ?
			WHERE id = ?`, string(model.SessionEnded), now.Unix(), model.SessionEndReasonCompressed, parentSessionID); err != nil {
			return classifyError("store.compact_session", err)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE session_bindings
			SET active_session_id = ?, updated_at = ?
			WHERE active_session_id = ?`, child.ID, now.Unix(), parentSessionID); err != nil {
			return classifyError("store.compact_session", err)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE conversations SET updated_at = MAX(updated_at, ?) WHERE id = ?`,
			now.Unix(), child.ConversationID); err != nil {
			return classifyError("store.compact_session", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return stored, nil
}

func insertPreparedMessages(ctx context.Context, tx *sql.Tx, conversationID, sessionID string, startSeq int64, prepared []preparedMessage) ([]model.Message, error) {
	stored := make([]model.Message, 0, len(prepared))
	for i, item := range prepared {
		result, err := tx.ExecContext(ctx, `
			INSERT INTO messages (
				conversation_id, session_id, seq, role, content, tool_call_id,
				tool_calls, tool_name, reasoning, extras, token_count,
				finish_reason, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			conversationID,
			sessionID,
			startSeq+int64(i),
			string(item.message.Role),
			item.content,
			nullString(item.message.ToolCallID),
			item.toolCalls,
			nullString(item.message.ToolName),
			item.reasoning,
			item.extras,
			item.message.TokenCount,
			nullString(item.message.FinishReason),
			item.message.CreatedAt.Unix(),
		)
		if err != nil {
			return nil, classifyError("store.insert_messages", err)
		}
		id, err := result.LastInsertId()
		if err != nil {
			return nil, classifyError("store.insert_messages", err)
		}
		storedMessage := item.message
		storedMessage.ID = strconv.FormatInt(id, 10)
		stored = append(stored, storedMessage)
	}
	return stored, nil
}

// AddSessionUsage adds usage counters to a session's cumulative totals.
func (s *Store) AddSessionUsage(ctx context.Context, sessionID string, usage model.Usage) error {
	if strings.TrimSpace(sessionID) == "" {
		return model.NewError(model.CodeInvalidInput, "store.add_session_usage", "session id is empty")
	}
	if err := usage.Validate(); err != nil {
		return err
	}

	return s.withWriteTx(ctx, "store.add_session_usage", func(ctx context.Context, tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE sessions SET
				input_tokens = input_tokens + ?,
				output_tokens = output_tokens + ?,
				cache_read_tokens = cache_read_tokens + ?,
				cache_write_tokens = cache_write_tokens + ?,
				reasoning_tokens = reasoning_tokens + ?,
				cost_usd = cost_usd + ?
			WHERE id = ?`,
			usage.InputTokens,
			usage.OutputTokens,
			usage.CacheReadTokens,
			usage.CacheWriteTokens,
			usage.ReasoningTokens,
			usage.CostUSD,
			sessionID,
		)
		if err != nil {
			return classifyError("store.add_session_usage", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return classifyError("store.add_session_usage", err)
		}
		if affected == 0 {
			return notFound("store.add_session_usage", "session", sessionID)
		}
		return nil
	})
}

// Messages loads a session's messages in append order.
func (s *Store) Messages(ctx context.Context, sessionID string) ([]model.Message, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, role, content, tool_call_id, tool_calls, tool_name,
		       reasoning, extras, token_count, finish_reason, created_at
		FROM messages WHERE session_id = ? ORDER BY seq ASC`, sessionID)
	if err != nil {
		return nil, classifyError("store.messages", err)
	}
	defer rows.Close()

	messages := make([]model.Message, 0, 16)
	for rows.Next() {
		message, err := scanMessage(rows)
		if err != nil {
			return nil, classifyError("store.messages", err)
		}
		messages = append(messages, message)
	}
	if err := rows.Err(); err != nil {
		return nil, classifyError("store.messages", err)
	}
	return messages, nil
}

// RecentMessages loads at most limit newest messages from a session in append
// order. The dashboard uses it so opening a very long transcript stays bounded;
// callers that need the complete history use Messages.
func (s *Store) RecentMessages(ctx context.Context, sessionID string, limit int) ([]model.Message, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, model.NewError(model.CodeInvalidInput, "store.recent_messages", "session id is empty")
	}
	if limit <= 0 {
		limit = 200
	}
	if limit > 500 {
		limit = 500
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, role, content, tool_call_id, tool_calls, tool_name,
		       reasoning, extras, token_count, finish_reason, created_at
		FROM (
			SELECT id, role, content, tool_call_id, tool_calls, tool_name,
			       reasoning, extras, token_count, finish_reason, created_at, seq
			FROM messages WHERE session_id = ?
			ORDER BY seq DESC
			LIMIT ?
		)
		ORDER BY seq ASC`, sessionID, limit)
	if err != nil {
		return nil, classifyError("store.recent_messages", err)
	}
	defer rows.Close()

	messages := make([]model.Message, 0, limit)
	for rows.Next() {
		message, err := scanMessage(rows)
		if err != nil {
			return nil, classifyError("store.recent_messages", err)
		}
		messages = append(messages, message)
	}
	if err := rows.Err(); err != nil {
		return nil, classifyError("store.recent_messages", err)
	}
	return messages, nil
}

// SearchMessages searches message content across every session segment,
// including segments that were compressed away. Queries of at least three
// runes use the trigram index, which supports CJK and substring matches;
// shorter queries fall back to a bounded LIKE scan. Results are newest-first
// for LIKE and best-match-first for FTS.
func (s *Store) SearchMessages(ctx context.Context, query string, limit int) ([]MessageSearchHit, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, model.NewError(model.CodeInvalidInput, "store.search_messages", "query is empty")
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		limit = 200
	}

	const columns = `m.id, m.role, m.content, m.tool_call_id, m.tool_calls, m.tool_name,
		m.reasoning, m.extras, m.token_count, m.finish_reason, m.created_at,
		m.session_id, m.conversation_id`

	var (
		rows *sql.Rows
		err  error
	)
	if utf8.RuneCountInString(query) >= 3 {
		phrase := `"` + strings.ReplaceAll(query, `"`, `""`) + `"`
		rows, err = s.db.QueryContext(ctx, `
			SELECT `+columns+`
			FROM messages_fts_trigram JOIN messages m ON m.id = messages_fts_trigram.rowid
			WHERE messages_fts_trigram MATCH ?
			ORDER BY messages_fts_trigram.rank, m.id DESC
			LIMIT ?`, phrase, limit)
	} else {
		rows, err = s.db.QueryContext(ctx, `
			SELECT `+columns+`
			FROM messages m
			WHERE m.content LIKE ? ESCAPE '\'
			ORDER BY m.id DESC
			LIMIT ?`, "%"+escapeLike(query)+"%", limit)
	}
	if err != nil {
		return nil, classifyError("store.search_messages", err)
	}
	defer rows.Close()

	hits := make([]MessageSearchHit, 0, limit)
	for rows.Next() {
		var hit MessageSearchHit
		message, err := scanMessageWith(rows, &hit.SessionID, &hit.ConversationID)
		if err != nil {
			return nil, classifyError("store.search_messages", err)
		}
		hit.Message = message
		hit.CreatedAt = message.CreatedAt
		hits = append(hits, hit)
	}
	if err := rows.Err(); err != nil {
		return nil, classifyError("store.search_messages", err)
	}
	return hits, nil
}

func escapeLike(query string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return replacer.Replace(query)
}

func scanMessage(rows *sql.Rows) (model.Message, error) {
	return scanMessageWith(rows)
}

func scanMessageWith(rows *sql.Rows, extra ...any) (model.Message, error) {
	var (
		message      model.Message
		id           int64
		role         string
		content      sql.NullString
		toolCallID   sql.NullString
		toolCalls    sql.NullString
		toolName     sql.NullString
		reasoning    sql.NullString
		extras       sql.NullString
		tokenCount   sql.NullInt64
		finishReason sql.NullString
		createdAt    int64
	)
	targets := []any{
		&id, &role, &content, &toolCallID, &toolCalls, &toolName,
		&reasoning, &extras, &tokenCount, &finishReason, &createdAt,
	}
	targets = append(targets, extra...)
	if err := rows.Scan(targets...); err != nil {
		return model.Message{}, err
	}
	message.ID = strconv.FormatInt(id, 10)
	message.Role = model.Role(role)
	message.ToolCallID = toolCallID.String
	message.ToolName = toolName.String
	message.FinishReason = finishReason.String
	message.TokenCount = int(tokenCount.Int64)
	message.CreatedAt = timeFromUnix(createdAt)

	if content.Valid && content.String != "" {
		if err := json.Unmarshal([]byte(content.String), &message.Content); err != nil {
			return model.Message{}, fmt.Errorf("decode content for message %d: %w", id, err)
		}
	}
	if toolCalls.Valid && toolCalls.String != "" {
		if err := json.Unmarshal([]byte(toolCalls.String), &message.ToolCalls); err != nil {
			return model.Message{}, fmt.Errorf("decode tool calls for message %d: %w", id, err)
		}
	}
	if reasoning.Valid && reasoning.String != "" {
		var decoded model.Reasoning
		if err := json.Unmarshal([]byte(reasoning.String), &decoded); err != nil {
			return model.Message{}, fmt.Errorf("decode reasoning for message %d: %w", id, err)
		}
		message.Reasoning = &decoded
	}
	if extras.Valid && extras.String != "" {
		if err := json.Unmarshal([]byte(extras.String), &message.Extras); err != nil {
			return model.Message{}, fmt.Errorf("decode extras for message %d: %w", id, err)
		}
	}
	return message, nil
}

// BindSession upserts the binding for an external session key.
func (s *Store) BindSession(ctx context.Context, binding Binding) error {
	if strings.TrimSpace(binding.SessionKey) == "" {
		return model.NewError(model.CodeInvalidInput, "store.bind_session", "session key is empty")
	}
	if strings.TrimSpace(binding.ConversationID) == "" {
		return model.NewError(model.CodeInvalidInput, "store.bind_session", "conversation id is empty")
	}
	if strings.TrimSpace(binding.ActiveSessionID) == "" {
		return model.NewError(model.CodeInvalidInput, "store.bind_session", "active session id is empty")
	}
	updatedAt := normalizeTime(binding.UpdatedAt, time.Now().UTC())

	return s.withWriteTx(ctx, "store.bind_session", func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO session_bindings
				(session_key, conversation_id, active_session_id, user_id, updated_at)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(session_key) DO UPDATE SET
				conversation_id = excluded.conversation_id,
				active_session_id = excluded.active_session_id,
				user_id = excluded.user_id,
				updated_at = excluded.updated_at`,
			binding.SessionKey,
			binding.ConversationID,
			binding.ActiveSessionID,
			nullString(binding.UserID),
			updatedAt.Unix(),
		)
		return classifyError("store.bind_session", err)
	})
}

// Binding loads the binding for an external session key.
func (s *Store) Binding(ctx context.Context, sessionKey string) (Binding, error) {
	var (
		binding   Binding
		userID    sql.NullString
		updatedAt int64
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT session_key, conversation_id, active_session_id, user_id, updated_at
		FROM session_bindings WHERE session_key = ?`, sessionKey).
		Scan(&binding.SessionKey, &binding.ConversationID, &binding.ActiveSessionID, &userID, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Binding{}, notFound("store.binding", "binding", sessionKey)
	}
	if err != nil {
		return Binding{}, classifyError("store.binding", err)
	}
	binding.UserID = userID.String
	binding.UpdatedAt = timeFromUnix(updatedAt)
	return binding, nil
}

func normalizeTime(t time.Time, fallback time.Time) time.Time {
	if t.IsZero() {
		t = fallback
	}
	return t.UTC().Truncate(time.Second)
}

func timeFromUnix(seconds int64) time.Time {
	return time.Unix(seconds, 0).UTC()
}

func nullString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func nullBytes(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	return string(raw)
}

func rawOrNil(value sql.NullString) json.RawMessage {
	if !value.Valid || value.String == "" {
		return nil
	}
	return json.RawMessage(value.String)
}

func marshalRaw(value any) (any, error) {
	switch v := value.(type) {
	case []model.ContentPart:
		if len(v) == 0 {
			return nil, nil
		}
	case []model.ToolCall:
		if len(v) == 0 {
			return nil, nil
		}
	}
	raw, err := model.MarshalStable(value)
	if err != nil {
		return nil, model.WrapError(model.CodeInvalidInput, "store.marshal", err)
	}
	return string(raw), nil
}

func marshalStringMap(value map[string]string) (any, error) {
	if len(value) == 0 {
		return nil, nil
	}
	raw, err := model.MarshalStable(value)
	if err != nil {
		return nil, model.WrapError(model.CodeInvalidInput, "store.marshal", err)
	}
	return string(raw), nil
}

func unmarshalStringMap(value sql.NullString) (map[string]string, error) {
	if !value.Valid || value.String == "" {
		return nil, nil
	}
	var decoded map[string]string
	if err := json.Unmarshal([]byte(value.String), &decoded); err != nil {
		return nil, model.WrapError(model.CodeStore, "store.unmarshal", err)
	}
	if len(decoded) == 0 {
		return nil, nil
	}
	return decoded, nil
}

func notFound(op, kind, id string) error {
	return model.NewError(model.CodeNotFound, op, fmt.Sprintf("%s %q not found", kind, id))
}
