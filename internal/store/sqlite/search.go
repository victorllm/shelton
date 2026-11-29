package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"shelton/internal/model"
)

const (
	searchDefaultLimit = 10
	searchMaxLimit     = 200
	searchMaxContext   = 10
	searchMaxQueryRune = 512
	searchMaxTerms     = 16
	searchMaxScrollLen = 2048

	scrollNext = "next"
	scrollPrev = "prev"
)

const searchColumns = `m.id, m.role, m.content, m.tool_call_id, m.tool_calls, m.tool_name,
	m.reasoning, m.extras, m.token_count, m.finish_reason, m.created_at,
	m.session_id, m.conversation_id, s.source`

// searchTerm is one parsed query piece. Prefix is only honored by the
// unicode61 FTS table; trigram and LIKE fallback treat it as a plain term.
type searchTerm struct {
	Text   string
	Prefix bool
}

// searchScroll is the decoded form of an opaque pagination cursor.
type searchScroll struct {
	Version     int    `json:"v"`
	ID          int64  `json:"id"`
	Direction   string `json:"dir"`
	Fingerprint string `json:"q"`
}

// SearchSessionMessages searches raw message content across every session
// segment in this profile database and returns the matched messages plus a
// bounded context window. Results are always newest-first; opaque scroll
// cursors page toward newer or older matches.
//
// Queries containing non-ASCII text use the trigram index (falling back to a
// bounded LIKE scan when any term is shorter than three runes). ASCII queries
// use the unicode61 FTS index. User input is never interpolated as FTS syntax:
// every term is emitted as a quoted phrase.
func (s *Store) SearchSessionMessages(ctx context.Context, query model.SessionSearchQuery) (model.SessionSearchResult, error) {
	if ctx == nil {
		return model.SessionSearchResult{}, model.NewError(model.CodeInvalidInput, "store.search_sessions", "context is nil")
	}
	prepared, terms, err := prepareSessionSearch(query)
	if err != nil {
		return model.SessionSearchResult{}, err
	}

	fingerprint := searchFingerprint(prepared)
	direction := ""
	if prepared.Scroll != "" {
		cursor, err := decodeSearchScroll(prepared.Scroll, fingerprint)
		if err != nil {
			return model.SessionSearchResult{}, err
		}
		direction = cursor.Direction
		prepared.cursorID = cursor.ID
	}

	from, conditions, args, err := sessionSearchWhere(terms)
	if err != nil {
		return model.SessionSearchResult{}, err
	}
	switch direction {
	case scrollNext:
		conditions = append(conditions, "m.id < ?")
		args = append(args, prepared.cursorID)
	case scrollPrev:
		conditions = append(conditions, "m.id > ?")
		args = append(args, prepared.cursorID)
	}
	if prepared.After != nil {
		conditions = append(conditions, "m.created_at >= ?")
		args = append(args, prepared.After.Unix())
	}
	if prepared.Before != nil {
		conditions = append(conditions, "m.created_at < ?")
		args = append(args, prepared.Before.Unix())
	}
	if prepared.Source != "" {
		conditions = append(conditions, "s.source = ?")
		args = append(args, string(prepared.Source))
	}
	if prepared.SessionID != "" {
		conditions = append(conditions, "m.session_id = ?")
		args = append(args, prepared.SessionID)
	}

	order := "DESC"
	if direction == scrollPrev {
		order = "ASC"
	}
	statement := "SELECT " + searchColumns + " FROM " + from +
		" WHERE " + strings.Join(conditions, " AND ") +
		" ORDER BY m.id " + order + " LIMIT ?"
	args = append(args, prepared.Limit+1)

	rows, err := s.db.QueryContext(ctx, statement, args...)
	if err != nil {
		return model.SessionSearchResult{}, classifyError("store.search_sessions", err)
	}
	hits, err := scanSessionSearchHits(rows, prepared.Limit)
	if err != nil {
		return model.SessionSearchResult{}, classifyError("store.search_sessions", err)
	}

	hasMore := len(hits) > prepared.Limit
	if hasMore {
		hits = hits[:prepared.Limit]
	}
	if direction == scrollPrev {
		reverseSessionSearchHits(hits)
	}
	result := model.SessionSearchResult{Hits: hits}
	if len(hits) == 0 {
		return result, nil
	}

	newest := hits[0].Message.ID
	oldest := hits[len(hits)-1].Message.ID
	switch direction {
	case scrollPrev:
		result.NextScroll = encodeSearchScroll(oldest, scrollNext, fingerprint)
		if hasMore {
			result.PrevScroll = encodeSearchScroll(newest, scrollPrev, fingerprint)
		}
	case scrollNext:
		result.PrevScroll = encodeSearchScroll(newest, scrollPrev, fingerprint)
		if hasMore {
			result.NextScroll = encodeSearchScroll(oldest, scrollNext, fingerprint)
		}
	default:
		if hasMore {
			result.NextScroll = encodeSearchScroll(oldest, scrollNext, fingerprint)
		}
	}

	if prepared.Context > 0 {
		for i := range result.Hits {
			id, err := strconv.ParseInt(result.Hits[i].Message.ID, 10, 64)
			if err != nil {
				return model.SessionSearchResult{}, model.NewError(model.CodeInternal,
					"store.search_sessions", "message id is not numeric")
			}
			before, err := s.sessionContextMessages(ctx, result.Hits[i].SessionID, id, prepared.Context, true)
			if err != nil {
				return model.SessionSearchResult{}, err
			}
			after, err := s.sessionContextMessages(ctx, result.Hits[i].SessionID, id, prepared.Context, false)
			if err != nil {
				return model.SessionSearchResult{}, err
			}
			result.Hits[i].Before = before
			result.Hits[i].After = after
		}
	}
	return result, nil
}

type preparedSearch struct {
	model.SessionSearchQuery
	cursorID int64
}

func prepareSessionSearch(query model.SessionSearchQuery) (preparedSearch, []searchTerm, error) {
	text := strings.TrimSpace(query.Query)
	if text == "" {
		return preparedSearch{}, nil, model.NewError(model.CodeInvalidInput, "store.search_sessions", "query is empty")
	}
	if utf8.RuneCountInString(text) > searchMaxQueryRune {
		return preparedSearch{}, nil, model.NewError(model.CodeInvalidInput, "store.search_sessions",
			fmt.Sprintf("query exceeds %d runes", searchMaxQueryRune))
	}
	if strings.ContainsRune(text, '\x00') {
		return preparedSearch{}, nil, model.NewError(model.CodeInvalidInput, "store.search_sessions",
			"query contains NUL")
	}
	terms, err := parseSearchTerms(text)
	if err != nil {
		return preparedSearch{}, nil, err
	}

	limit := query.Limit
	if limit <= 0 {
		limit = searchDefaultLimit
	}
	if limit > searchMaxLimit {
		limit = searchMaxLimit
	}
	contextSize := query.Context
	if contextSize < 0 {
		return preparedSearch{}, nil, model.NewError(model.CodeInvalidInput, "store.search_sessions",
			"context must not be negative")
	}
	if contextSize > searchMaxContext {
		contextSize = searchMaxContext
	}
	if query.Source != "" && !query.Source.Valid() {
		return preparedSearch{}, nil, model.NewError(model.CodeInvalidInput, "store.search_sessions",
			fmt.Sprintf("invalid source %q", query.Source))
	}
	prepared := preparedSearch{SessionSearchQuery: query}
	prepared.Query = text
	prepared.Limit = limit
	prepared.Context = contextSize
	prepared.Source = model.Source(strings.TrimSpace(string(query.Source)))
	prepared.SessionID = strings.TrimSpace(query.SessionID)
	prepared.Scroll = strings.TrimSpace(query.Scroll)
	if query.After != nil {
		after := query.After.UTC()
		prepared.After = &after
	}
	if query.Before != nil {
		before := query.Before.UTC()
		prepared.Before = &before
	}
	if prepared.After != nil && prepared.Before != nil && !prepared.After.Before(*prepared.Before) {
		return preparedSearch{}, nil, model.NewError(model.CodeInvalidInput, "store.search_sessions",
			"after must be earlier than before")
	}
	return prepared, terms, nil
}

// parseSearchTerms extracts quoted phrases and whitespace-separated terms. A
// trailing '*' on an unquoted term requests an FTS prefix match. Operators and
// quotes never reach SQLite as syntax: the builders below quote every term.
func parseSearchTerms(input string) ([]searchTerm, error) {
	runes := []rune(input)
	terms := make([]searchTerm, 0, 4)
	for i := 0; i < len(runes); {
		for i < len(runes) && unicode.IsSpace(runes[i]) {
			i++
		}
		if i >= len(runes) {
			break
		}
		if runes[i] == '"' {
			i++
			var value strings.Builder
			for i < len(runes) {
				r := runes[i]
				if r == '\\' && i+1 < len(runes) {
					value.WriteRune(runes[i+1])
					i += 2
					continue
				}
				if r == '"' {
					if i+1 < len(runes) && runes[i+1] == '"' {
						value.WriteRune('"')
						i += 2
						continue
					}
					i++
					break
				}
				value.WriteRune(r)
				i++
			}
			prefix := false
			if i < len(runes) && runes[i] == '*' {
				prefix = true
				i++
			}
			if text := strings.TrimSpace(value.String()); text != "" {
				terms = append(terms, searchTerm{Text: text, Prefix: prefix})
			}
			continue
		}
		start := i
		for i < len(runes) && !unicode.IsSpace(runes[i]) {
			i++
		}
		token := string(runes[start:i])
		prefix := false
		if strings.HasSuffix(token, "*") && strings.TrimSuffix(token, "*") != "" {
			token = strings.TrimSuffix(token, "*")
			prefix = true
		}
		if text := strings.TrimSpace(token); text != "" {
			terms = append(terms, searchTerm{Text: text, Prefix: prefix})
		}
	}
	if len(terms) == 0 {
		return nil, model.NewError(model.CodeInvalidInput, "store.search_sessions", "query has no searchable terms")
	}
	if len(terms) > searchMaxTerms {
		terms = terms[:searchMaxTerms]
	}
	return terms, nil
}

func sessionSearchWhere(terms []searchTerm) (string, []string, []any, error) {
	nonASCII := false
	shortest := utf8.RuneCountInString(terms[0].Text)
	for _, term := range terms {
		if n := utf8.RuneCountInString(term.Text); n < shortest {
			shortest = n
		}
		for _, r := range term.Text {
			if r > unicode.MaxASCII {
				nonASCII = true
				break
			}
		}
	}

	switch {
	case nonASCII && shortest >= 3:
		expression := ftsExpression(terms, false)
		return "messages_fts_trigram JOIN messages m ON m.id = messages_fts_trigram.rowid" +
				" JOIN sessions s ON s.id = m.session_id",
			[]string{"messages_fts_trigram MATCH ?"}, []any{expression}, nil
	case !nonASCII:
		expression := ftsExpression(terms, true)
		return "messages_fts JOIN messages m ON m.id = messages_fts.rowid" +
				" JOIN sessions s ON s.id = m.session_id",
			[]string{"messages_fts MATCH ?"}, []any{expression}, nil
	default:
		conditions := make([]string, 0, len(terms))
		args := make([]any, 0, len(terms))
		for _, term := range terms {
			conditions = append(conditions, `m.content LIKE ? ESCAPE '\'`)
			args = append(args, "%"+escapeLike(term.Text)+"%")
		}
		return "messages m JOIN sessions s ON s.id = m.session_id", conditions, args, nil
	}
}

func ftsExpression(terms []searchTerm, allowPrefix bool) string {
	parts := make([]string, 0, len(terms))
	for _, term := range terms {
		quoted := `"` + strings.ReplaceAll(term.Text, `"`, `""`) + `"`
		if allowPrefix && term.Prefix {
			quoted += "*"
		}
		parts = append(parts, quoted)
	}
	return strings.Join(parts, " AND ")
}

func scanSessionSearchHits(rows *sql.Rows, capacity int) ([]model.SessionSearchHit, error) {
	defer rows.Close()
	hits := make([]model.SessionSearchHit, 0, capacity)
	for rows.Next() {
		var (
			hit    model.SessionSearchHit
			source string
		)
		message, err := scanMessageWith(rows, &hit.SessionID, &hit.ConversationID, &source)
		if err != nil {
			return nil, err
		}
		hit.Message = message
		hit.Source = model.Source(source)
		hits = append(hits, hit)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return hits, nil
}

func reverseSessionSearchHits(hits []model.SessionSearchHit) {
	for i, j := 0, len(hits)-1; i < j; i, j = i+1, j-1 {
		hits[i], hits[j] = hits[j], hits[i]
	}
}

// sessionContextMessages loads up to limit messages immediately before or
// after the matched message inside the same session segment.
func (s *Store) sessionContextMessages(ctx context.Context, sessionID string, id int64, limit int, before bool) ([]model.Message, error) {
	if limit <= 0 || strings.TrimSpace(sessionID) == "" {
		return nil, nil
	}
	comparison, order := ">", "ASC"
	if before {
		comparison, order = "<", "DESC"
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, role, content, tool_call_id, tool_calls, tool_name,
		       reasoning, extras, token_count, finish_reason, created_at
		FROM messages WHERE session_id = ? AND id `+comparison+` ?
		ORDER BY id `+order+` LIMIT ?`, sessionID, id, limit)
	if err != nil {
		return nil, classifyError("store.search_sessions", err)
	}
	defer rows.Close()

	messages := make([]model.Message, 0, limit)
	for rows.Next() {
		message, err := scanMessage(rows)
		if err != nil {
			return nil, classifyError("store.search_sessions", err)
		}
		messages = append(messages, message)
	}
	if err := rows.Err(); err != nil {
		return nil, classifyError("store.search_sessions", err)
	}
	if before {
		for i, j := 0, len(messages)-1; i < j; i, j = i+1, j-1 {
			messages[i], messages[j] = messages[j], messages[i]
		}
	}
	return messages, nil
}

func searchFingerprint(query preparedSearch) string {
	after, before := int64(0), int64(0)
	if query.After != nil {
		after = query.After.Unix()
	}
	if query.Before != nil {
		before = query.Before.Unix()
	}
	payload, _ := json.Marshal(struct {
		Version   int    `json:"v"`
		Query     string `json:"query"`
		Context   int    `json:"context"`
		After     int64  `json:"after"`
		Before    int64  `json:"before"`
		Source    string `json:"source"`
		SessionID string `json:"session_id"`
	}{
		Version:   1,
		Query:     query.Query,
		Context:   query.Context,
		After:     after,
		Before:    before,
		Source:    string(query.Source),
		SessionID: query.SessionID,
	})
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])[:16]
}

func encodeSearchScroll(id string, direction, fingerprint string) string {
	numeric, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return ""
	}
	payload, err := json.Marshal(searchScroll{
		Version:     1,
		ID:          numeric,
		Direction:   direction,
		Fingerprint: fingerprint,
	})
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(payload)
}

func decodeSearchScroll(token, fingerprint string) (searchScroll, error) {
	if len(token) == 0 || len(token) > searchMaxScrollLen {
		return searchScroll{}, model.NewError(model.CodeInvalidInput, "store.search_sessions", "invalid scroll token")
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return searchScroll{}, model.NewError(model.CodeInvalidInput, "store.search_sessions", "invalid scroll token")
	}
	var cursor searchScroll
	if err := json.Unmarshal(raw, &cursor); err != nil {
		return searchScroll{}, model.NewError(model.CodeInvalidInput, "store.search_sessions", "invalid scroll token")
	}
	if cursor.Version != 1 || cursor.ID <= 0 ||
		(cursor.Direction != scrollNext && cursor.Direction != scrollPrev) {
		return searchScroll{}, model.NewError(model.CodeInvalidInput, "store.search_sessions", "invalid scroll token")
	}
	if cursor.Fingerprint != fingerprint {
		return searchScroll{}, model.NewError(model.CodeInvalidInput, "store.search_sessions",
			"scroll token does not match this query")
	}
	return cursor, nil
}
