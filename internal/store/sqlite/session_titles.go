package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"shelton/internal/model"
)

// This file implements the storage side of automatic conversation titles
// (design.md §30.7). Titles live in conversations.metadata["title"]; the legacy
// conversations.title column is only read as a fallback when present.

const (
	openingUserScanLimit      = 200
	openingAssistantScanLimit = 500
)

// conversationDisplayTitle prefers the automatic metadata title over the
// legacy conversations.title column.
func conversationDisplayTitle(legacy string, metadata map[string]string) string {
	if title := strings.TrimSpace(metadata[model.ConversationMetadataTitle]); title != "" {
		return title
	}
	return strings.TrimSpace(legacy)
}

// ConversationOpeningTexts returns the first non-empty user text and the first
// non-empty assistant text across every segment of a conversation. Compressed
// parent segments are included because messages are never deleted on
// compression. Tool-call-only assistant messages are skipped.
func (s *Store) ConversationOpeningTexts(ctx context.Context, conversationID string) (string, string, error) {
	conversationID = strings.TrimSpace(conversationID)
	if conversationID == "" {
		return "", "", model.NewError(model.CodeInvalidInput,
			"store.conversation_opening_texts", "conversation id is empty")
	}
	userText, err := s.firstMessageText(ctx, conversationID, model.RoleUser, openingUserScanLimit)
	if err != nil {
		return "", "", err
	}
	assistantText, err := s.firstMessageText(ctx, conversationID, model.RoleAssistant, openingAssistantScanLimit)
	if err != nil {
		return "", "", err
	}
	return userText, assistantText, nil
}

func (s *Store) firstMessageText(ctx context.Context, conversationID string, role model.Role, limit int) (string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT content FROM messages
		WHERE conversation_id = ? AND role = ?
		ORDER BY created_at ASC, id ASC
		LIMIT ?`, conversationID, string(role), limit)
	if err != nil {
		return "", classifyError("store.conversation_opening_texts", err)
	}
	defer rows.Close()
	for rows.Next() {
		var content sql.NullString
		if err := rows.Scan(&content); err != nil {
			return "", classifyError("store.conversation_opening_texts", err)
		}
		if !content.Valid || content.String == "" {
			continue
		}
		var parts []model.ContentPart
		if err := json.Unmarshal([]byte(content.String), &parts); err != nil {
			return "", model.WrapError(model.CodeStore, "store.conversation_opening_texts", err)
		}
		text := model.Message{Content: parts}.Text()
		if strings.TrimSpace(text) != "" {
			return text, nil
		}
	}
	if err := rows.Err(); err != nil {
		return "", classifyError("store.conversation_opening_texts", err)
	}
	return "", nil
}

// SetConversationTitleIfEmpty stores an automatic title once. It reports
// whether it wrote: an existing legacy title or metadata title is never
// overwritten, and a missing conversation is a not-found error.
func (s *Store) SetConversationTitleIfEmpty(ctx context.Context, conversationID, title string) (bool, error) {
	conversationID = strings.TrimSpace(conversationID)
	if conversationID == "" {
		return false, model.NewError(model.CodeInvalidInput,
			"store.set_conversation_title", "conversation id is empty")
	}
	title = strings.TrimSpace(title)
	if title == "" {
		return false, model.NewError(model.CodeInvalidInput,
			"store.set_conversation_title", "title is empty")
	}
	wrote := false
	err := s.withWriteTx(ctx, "store.set_conversation_title", func(ctx context.Context, tx *sql.Tx) error {
		var (
			legacy   sql.NullString
			metadata sql.NullString
		)
		err := tx.QueryRowContext(ctx,
			`SELECT title, metadata FROM conversations WHERE id = ?`, conversationID).Scan(&legacy, &metadata)
		if errors.Is(err, sql.ErrNoRows) {
			return notFound("store.set_conversation_title", "conversation", conversationID)
		}
		if err != nil {
			return classifyError("store.set_conversation_title", err)
		}
		decoded, err := unmarshalStringMap(metadata)
		if err != nil {
			return err
		}
		if strings.TrimSpace(legacy.String) != "" ||
			strings.TrimSpace(decoded[model.ConversationMetadataTitle]) != "" {
			return nil
		}
		if decoded == nil {
			decoded = make(map[string]string, 1)
		}
		decoded[model.ConversationMetadataTitle] = title
		encoded, err := marshalStringMap(decoded)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE conversations SET metadata = ? WHERE id = ?`, encoded, conversationID); err != nil {
			return classifyError("store.set_conversation_title", err)
		}
		wrote = true
		return nil
	})
	if err != nil {
		return false, err
	}
	return wrote, nil
}
