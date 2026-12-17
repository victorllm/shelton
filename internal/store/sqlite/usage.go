package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"shelton/internal/model"
)

const (
	// maxAuditSummaryRunes bounds audit previews even if a caller ignores the
	// documented limits. Full payloads remain in messages/artifacts.
	maxAuditSummaryRunes = 2000
)

// RecordUsage atomically adds one model call to the session totals and its
// per-call history row. Either both writes commit or neither does.
func (s *Store) RecordUsage(ctx context.Context, record model.UsageRecord) error {
	if err := record.Validate(); err != nil {
		return err
	}
	createdAt := record.CreatedAt.UTC()
	if record.CreatedAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	provider := strings.TrimSpace(record.Provider)
	modelID := strings.TrimSpace(record.Model)

	return s.withWriteTx(ctx, "store.record_usage", func(ctx context.Context, tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE sessions SET
				input_tokens = input_tokens + ?,
				output_tokens = output_tokens + ?,
				cache_read_tokens = cache_read_tokens + ?,
				cache_write_tokens = cache_write_tokens + ?,
				reasoning_tokens = reasoning_tokens + ?,
				cost_usd = cost_usd + ?
			WHERE id = ?`,
			record.Usage.InputTokens,
			record.Usage.OutputTokens,
			record.Usage.CacheReadTokens,
			record.Usage.CacheWriteTokens,
			record.Usage.ReasoningTokens,
			record.Usage.CostUSD,
			record.SessionID,
		)
		if err != nil {
			return classifyError("store.record_usage", err)
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return classifyError("store.record_usage", err)
		}
		if affected == 0 {
			return notFound("store.record_usage", "session", record.SessionID)
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO usage_events (
				session_id, provider, model, input_tokens, output_tokens,
				cache_read_tokens, cache_write_tokens, reasoning_tokens,
				cost_usd, latency_ms, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			record.SessionID,
			provider,
			modelID,
			record.Usage.InputTokens,
			record.Usage.OutputTokens,
			record.Usage.CacheReadTokens,
			record.Usage.CacheWriteTokens,
			record.Usage.ReasoningTokens,
			record.Usage.CostUSD,
			record.LatencyMS,
			createdAt.Unix(),
		); err != nil {
			return classifyError("store.record_usage", err)
		}
		return nil
	})
}

// ConversationUsage returns the accumulated usage of one conversation and its
// delegated child conversations. Compaction segments share the conversation
// id; subagent children link through sessions.parent_session_id. The recursive
// UNION deduplicates compressed segments that are already in the root set. It
// is the cost-budget baseline read by the agent runner at turn start.
func (s *Store) ConversationUsage(ctx context.Context, conversationID string) (model.Usage, error) {
	conversationID = strings.TrimSpace(conversationID)
	if conversationID == "" {
		return model.Usage{}, model.NewError(model.CodeInvalidInput,
			"store.conversation_usage", "conversation id is empty")
	}
	var usage model.Usage
	err := s.db.QueryRowContext(ctx, `
		WITH RECURSIVE tree(session_id) AS (
			SELECT id FROM sessions WHERE conversation_id = ?
			UNION
			SELECT s.id FROM sessions s JOIN tree t ON s.parent_session_id = t.session_id
		)
		SELECT COALESCE(SUM(u.input_tokens),0), COALESCE(SUM(u.output_tokens),0),
		       COALESCE(SUM(u.cache_read_tokens),0), COALESCE(SUM(u.cache_write_tokens),0),
		       COALESCE(SUM(u.reasoning_tokens),0), COALESCE(SUM(u.cost_usd),0)
		FROM usage_events u
		JOIN tree t ON t.session_id = u.session_id`, conversationID).Scan(
		&usage.InputTokens,
		&usage.OutputTokens,
		&usage.CacheReadTokens,
		&usage.CacheWriteTokens,
		&usage.ReasoningTokens,
		&usage.CostUSD,
	)
	if err != nil {
		return model.Usage{}, classifyError("store.conversation_usage", err)
	}
	return usage, nil
}

// usageWhere builds the shared predicate for usage queries. Callers must keep
// the placeholders in the same order as the arguments.
func usageWhere(filter model.UsageFilter) (string, []any) {
	clauses := make([]string, 0, 4)
	args := make([]any, 0, 4)
	if filter.Since != nil {
		clauses = append(clauses, "created_at >= ?")
		args = append(args, filter.Since.UTC().Unix())
	}
	if filter.Until != nil {
		clauses = append(clauses, "created_at < ?")
		args = append(args, filter.Until.UTC().Unix())
	}
	if sessionID := strings.TrimSpace(filter.SessionID); sessionID != "" {
		clauses = append(clauses, "session_id = ?")
		args = append(args, sessionID)
	}
	if modelID := strings.TrimSpace(filter.Model); modelID != "" {
		clauses = append(clauses, "model = ?")
		args = append(args, modelID)
	}
	if len(clauses) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(clauses, " AND "), args
}

// QueryUsage aggregates per-call usage records. The result always includes the
// total, per-model, per-session and per-day buckets so `shelton usage` can
// print a full report from one query.
func (s *Store) QueryUsage(ctx context.Context, filter model.UsageFilter) (model.UsageSummary, error) {
	if err := filter.Validate(); err != nil {
		return model.UsageSummary{}, err
	}
	where, args := usageWhere(filter)

	var summary model.UsageSummary
	err := s.queryUsageRow(ctx,
		`SELECT COUNT(*), COALESCE(SUM(input_tokens),0), COALESCE(SUM(output_tokens),0),
		        COALESCE(SUM(cache_read_tokens),0), COALESCE(SUM(cache_write_tokens),0),
		        COALESCE(SUM(reasoning_tokens),0), COALESCE(SUM(cost_usd),0)
		 FROM usage_events`+where, args,
		&summary.Calls, &summary.Usage)
	if err != nil {
		return model.UsageSummary{}, err
	}

	summary.ByModel, err = s.queryUsageGroups(ctx,
		`SELECT COALESCE(model,''), COUNT(*), COALESCE(SUM(input_tokens),0),
		        COALESCE(SUM(output_tokens),0), COALESCE(SUM(cache_read_tokens),0),
		        COALESCE(SUM(cache_write_tokens),0), COALESCE(SUM(reasoning_tokens),0),
		        COALESCE(SUM(cost_usd),0)
		 FROM usage_events`+where+`
		 GROUP BY model
		 ORDER BY SUM(cost_usd) DESC, model ASC`, args)
	if err != nil {
		return model.UsageSummary{}, err
	}
	summary.BySession, err = s.queryUsageGroups(ctx,
		`SELECT session_id, COUNT(*), COALESCE(SUM(input_tokens),0),
		        COALESCE(SUM(output_tokens),0), COALESCE(SUM(cache_read_tokens),0),
		        COALESCE(SUM(cache_write_tokens),0), COALESCE(SUM(reasoning_tokens),0),
		        COALESCE(SUM(cost_usd),0)
		 FROM usage_events`+where+`
		 GROUP BY session_id
		 ORDER BY SUM(cost_usd) DESC, session_id ASC`, args)
	if err != nil {
		return model.UsageSummary{}, err
	}
	summary.ByDay, err = s.queryUsageGroups(ctx,
		`SELECT strftime('%Y-%m-%d', created_at, 'unixepoch'), COUNT(*),
		        COALESCE(SUM(input_tokens),0), COALESCE(SUM(output_tokens),0),
		        COALESCE(SUM(cache_read_tokens),0), COALESCE(SUM(cache_write_tokens),0),
		        COALESCE(SUM(reasoning_tokens),0), COALESCE(SUM(cost_usd),0)
		 FROM usage_events`+where+`
		 GROUP BY strftime('%Y-%m-%d', created_at, 'unixepoch')
		 ORDER BY 1 ASC`, args)
	if err != nil {
		return model.UsageSummary{}, err
	}
	return summary, nil
}

func (s *Store) queryUsageRow(ctx context.Context, query string, args []any, calls *int, usage *model.Usage) error {
	err := s.db.QueryRowContext(ctx, query, args...).Scan(
		calls,
		&usage.InputTokens,
		&usage.OutputTokens,
		&usage.CacheReadTokens,
		&usage.CacheWriteTokens,
		&usage.ReasoningTokens,
		&usage.CostUSD,
	)
	if err != nil {
		return classifyError("store.query_usage", err)
	}
	return nil
}

func (s *Store) queryUsageGroups(ctx context.Context, query string, args []any) ([]model.UsageGroup, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, classifyError("store.query_usage", err)
	}
	defer rows.Close()

	groups := make([]model.UsageGroup, 0, 8)
	for rows.Next() {
		var group model.UsageGroup
		if err := rows.Scan(
			&group.Key,
			&group.Calls,
			&group.Usage.InputTokens,
			&group.Usage.OutputTokens,
			&group.Usage.CacheReadTokens,
			&group.Usage.CacheWriteTokens,
			&group.Usage.ReasoningTokens,
			&group.Usage.CostUSD,
		); err != nil {
			return nil, classifyError("store.query_usage", err)
		}
		groups = append(groups, group)
	}
	if err := rows.Err(); err != nil {
		return nil, classifyError("store.query_usage", err)
	}
	return groups, nil
}

// RecordToolAudit appends one redacted tool-call audit row.
func (s *Store) RecordToolAudit(ctx context.Context, record model.ToolAuditRecord) error {
	if err := record.Validate(); err != nil {
		return err
	}
	createdAt := record.CreatedAt.UTC()
	if record.CreatedAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	return s.withWriteTx(ctx, "store.record_tool_audit", func(ctx context.Context, tx *sql.Tx) error {
		return recordToolAuditTx(ctx, tx, record, createdAt)
	})
}

// RecordApproval inserts an approval request or updates its final decision.
// The first call usually has an empty decision; the broker's decision audit
// then upserts the same id.
func (s *Store) RecordApproval(ctx context.Context, record model.ApprovalRecord) error {
	if err := record.Validate(); err != nil {
		return err
	}
	createdAt := record.CreatedAt.UTC()
	if record.CreatedAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	var resolvedAt any
	if !record.ResolvedAt.IsZero() {
		resolvedAt = record.ResolvedAt.UTC().Unix()
	}
	return s.withWriteTx(ctx, "store.record_approval", func(ctx context.Context, tx *sql.Tx) error {
		return recordApprovalTx(ctx, tx, record, createdAt, resolvedAt)
	})
}

// ToolAuditRecords returns one session's tool audit rows in execution order.
// It is used by diagnostics and tests.
func (s *Store) ToolAuditRecords(ctx context.Context, sessionID string) ([]model.ToolAuditRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT session_id, turn_id, tool_call_id, tool_name, args_redacted,
		       result_summary, status, duration_ms, approval_id, decision_id, created_at
		FROM tool_audit WHERE session_id = ? ORDER BY id ASC`, sessionID)
	if err != nil {
		return nil, classifyError("store.tool_audit_records", err)
	}
	defer rows.Close()

	records := make([]model.ToolAuditRecord, 0, 8)
	for rows.Next() {
		var record model.ToolAuditRecord
		var createdAt int64
		if err := rows.Scan(
			&record.SessionID,
			&record.TurnID,
			&record.ToolCallID,
			&record.ToolName,
			&record.ArgsRedacted,
			&record.ResultSummary,
			&record.Status,
			&record.DurationMS,
			&record.ApprovalID,
			&record.DecisionID,
			&createdAt,
		); err != nil {
			return nil, classifyError("store.tool_audit_records", err)
		}
		record.CreatedAt = time.Unix(createdAt, 0).UTC()
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, classifyError("store.tool_audit_records", err)
	}
	return records, nil
}

// ApprovalRecords returns one session's approvals in creation order.
func (s *Store) ApprovalRecords(ctx context.Context, sessionID string) ([]model.ApprovalRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, session_id, turn_id, tool_call_id, tool_name,
		       command, risk, decision, created_at, resolved_at
		FROM approvals WHERE session_id = ? ORDER BY created_at ASC, id ASC`, sessionID)
	if err != nil {
		return nil, classifyError("store.approval_records", err)
	}
	defer rows.Close()

	records := make([]model.ApprovalRecord, 0, 4)
	for rows.Next() {
		var record model.ApprovalRecord
		var createdAt int64
		var resolvedAt sql.NullInt64
		if err := rows.Scan(
			&record.ID,
			&record.SessionID,
			&record.TurnID,
			&record.ToolCallID,
			&record.ToolName,
			&record.CommandSummary,
			&record.Risk,
			&record.Decision,
			&createdAt,
			&resolvedAt,
		); err != nil {
			return nil, classifyError("store.approval_records", err)
		}
		record.CreatedAt = time.Unix(createdAt, 0).UTC()
		if resolvedAt.Valid {
			record.ResolvedAt = time.Unix(resolvedAt.Int64, 0).UTC()
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, classifyError("store.approval_records", err)
	}
	return records, nil
}

func truncateAudit(value string) string {
	if utf8.RuneCountInString(value) <= maxAuditSummaryRunes {
		return value
	}
	return string([]rune(value)[:maxAuditSummaryRunes]) + "..."
}

// HealthSnapshot is the read-only database state reported by /healthz and
// `shelton doctor`.
type HealthSnapshot struct {
	Path          string
	SchemaVersion int
	LatestVersion int
	SizeBytes     int64
	WALBytes      int64
}

// Ping verifies that the database is reachable.
func (s *Store) Ping(ctx context.Context) error {
	if s == nil || s.db == nil {
		return model.NewError(model.CodeUnavailable, "store.ping", "store is closed")
	}
	if err := s.db.PingContext(ctx); err != nil {
		return classifyError("store.ping", err)
	}
	return nil
}

// SchemaVersion returns the database's recorded schema version.
func (s *Store) SchemaVersion(ctx context.Context) (int, error) {
	return s.schemaVersion(ctx)
}

// SupportedSchemaVersion returns the newest embedded migration version.
func (s *Store) SupportedSchemaVersion() (int, error) { return LatestSchemaVersion() }

// LatestSchemaVersion returns the newest embedded migration version.
func LatestSchemaVersion() (int, error) {
	migrations, err := loadMigrations()
	if err != nil {
		return 0, model.WrapError(model.CodeInternal, "store.latest_schema", err)
	}
	return migrations[len(migrations)-1].version, nil
}

// Inspect opens the database read-only without running migrations and checks
// its integrity. It returns an error when the file is missing, corrupt or its
// schema is newer than this binary supports.
func Inspect(ctx context.Context, path string) (HealthSnapshot, error) {
	if strings.TrimSpace(path) == "" {
		return HealthSnapshot{}, model.NewError(model.CodeInvalidInput, "store.inspect", "database path is empty")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return HealthSnapshot{}, model.WrapErrorf(model.CodeInvalidInput, "store.inspect", err, "%q", path)
	}
	info, err := os.Stat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return HealthSnapshot{}, model.NewError(model.CodeNotFound, "store.inspect",
				fmt.Sprintf("database %q does not exist", abs))
		}
		return HealthSnapshot{}, model.WrapErrorf(model.CodeStore, "store.inspect", err, "%s", abs)
	}

	store, err := OpenReadOnly(ctx, abs)
	if err != nil {
		return HealthSnapshot{}, err
	}
	defer func() { _ = store.Close() }()

	var check string
	if err := store.db.QueryRowContext(ctx, `PRAGMA quick_check(1)`).Scan(&check); err != nil {
		return HealthSnapshot{}, model.WrapErrorf(model.CodeStore, "store.inspect", err,
			"integrity check failed")
	}
	if strings.TrimSpace(check) != "ok" {
		return HealthSnapshot{}, model.NewError(model.CodeStore, "store.inspect",
			"database integrity check failed: "+check)
	}
	version, err := store.schemaVersion(ctx)
	if err != nil {
		return HealthSnapshot{}, err
	}
	latest, err := LatestSchemaVersion()
	if err != nil {
		return HealthSnapshot{}, err
	}
	if version > latest {
		return HealthSnapshot{}, model.NewError(model.CodeStore, "store.inspect",
			fmt.Sprintf("database schema version %d is newer than supported version %d", version, latest))
	}

	snapshot := HealthSnapshot{
		Path:          abs,
		SchemaVersion: version,
		LatestVersion: latest,
		SizeBytes:     info.Size(),
	}
	if wal, walErr := os.Stat(abs + "-wal"); walErr == nil {
		snapshot.WALBytes = wal.Size()
	}
	return snapshot, nil
}

// LatestUsage returns the most recent recorded model call for one session.
func (s *Store) LatestUsage(ctx context.Context, sessionID string) (model.UsageRecord, error) {
	var record model.UsageRecord
	var created int64
	err := s.db.QueryRowContext(ctx, `
		SELECT session_id, provider, model, input_tokens, output_tokens,
		       cache_read_tokens, cache_write_tokens, reasoning_tokens, cost_usd,
		       latency_ms, created_at
		FROM usage_events WHERE session_id = ? ORDER BY created_at DESC, id DESC LIMIT 1`, sessionID).
		Scan(&record.SessionID, &record.Provider, &record.Model,
			&record.Usage.InputTokens, &record.Usage.OutputTokens,
			&record.Usage.CacheReadTokens, &record.Usage.CacheWriteTokens,
			&record.Usage.ReasoningTokens, &record.Usage.CostUSD,
			&record.LatencyMS, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return model.UsageRecord{}, model.NewError(model.CodeNotFound, "store.latest_usage", "no usage recorded")
	}
	if err != nil {
		return model.UsageRecord{}, classifyError("store.latest_usage", err)
	}
	record.CreatedAt = time.Unix(created, 0).UTC()
	return record, nil
}

func auditStartedAt(value time.Time) any {
	if value.IsZero() {
		return nil
	}
	return value.UTC().Unix()
}

func recordToolAuditTx(ctx context.Context, tx *sql.Tx, record model.ToolAuditRecord, createdAt time.Time) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO tool_audit (
			session_id, turn_id, tool_call_id, tool_name, args_redacted,
			result_summary, status, duration_ms, approval_id, decision_id, created_at,
			config_revision, tool_snapshot_version, runtime_started_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		record.SessionID, record.TurnID, record.ToolCallID, record.ToolName,
		truncateAudit(record.ArgsRedacted), truncateAudit(record.ResultSummary),
		record.Status, record.DurationMS, strings.TrimSpace(record.ApprovalID),
		strings.TrimSpace(record.DecisionID),
		createdAt.Unix(), record.ConfigRevision, record.ToolSnapshotVersion,
		auditStartedAt(record.RuntimeStartedAt))
	return classifyError("store.record_tool_audit", err)
}

func recordApprovalTx(ctx context.Context, tx *sql.Tx, record model.ApprovalRecord,
	createdAt time.Time, resolvedAt any,
) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO approvals (
			id, session_id, turn_id, tool_call_id, tool_name,
			command, risk, decision, created_at, resolved_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			decision = excluded.decision,
			resolved_at = excluded.resolved_at`,
		record.ID, record.SessionID, record.TurnID, record.ToolCallID, record.ToolName,
		truncateAudit(record.CommandSummary), record.Risk, record.Decision,
		createdAt.Unix(), resolvedAt)
	return classifyError("store.record_approval", err)
}
