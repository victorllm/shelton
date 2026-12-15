package sqlite

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"shelton/internal/model"
)

// QueryAudit returns redacted tool and approval records newest-first. It never
// reads prompt text, responses or raw tool arguments.
func (s *Store) QueryAudit(ctx context.Context, query model.AuditQuery) (model.AuditResult, error) {
	if ctx == nil {
		return model.AuditResult{}, model.NewError(model.CodeInvalidInput, "store.audit", "context is nil")
	}
	if err := query.Validate(); err != nil {
		return model.AuditResult{}, err
	}
	limit := query.Limit
	if limit <= 0 {
		limit = 100
	}

	toolSQL := strings.Builder{}
	toolSQL.WriteString(`SELECT session_id, turn_id, tool_call_id, tool_name, args_redacted,
		result_summary, status, duration_ms, approval_id, created_at,
		config_revision, tool_snapshot_version, runtime_started_at FROM tool_audit`)
	var toolWhere []string
	var toolArgs []any
	if query.SessionID != "" {
		toolWhere = append(toolWhere, "session_id = ?")
		toolArgs = append(toolArgs, query.SessionID)
	}
	if query.ToolName != "" {
		toolWhere = append(toolWhere, "tool_name = ?")
		toolArgs = append(toolArgs, query.ToolName)
	}
	if query.Status != "" {
		toolWhere = append(toolWhere, "status = ?")
		toolArgs = append(toolArgs, query.Status)
	}
	if !query.Since.IsZero() {
		toolWhere = append(toolWhere, "created_at >= ?")
		toolArgs = append(toolArgs, query.Since.UTC().Unix())
	}
	if !query.Until.IsZero() {
		toolWhere = append(toolWhere, "created_at < ?")
		toolArgs = append(toolArgs, query.Until.UTC().Unix())
	}
	if len(toolWhere) > 0 {
		toolSQL.WriteString(" WHERE " + strings.Join(toolWhere, " AND "))
	}
	toolSQL.WriteString(" ORDER BY created_at DESC, id DESC LIMIT ?")
	toolArgs = append(toolArgs, limit)
	toolRows, err := s.db.QueryContext(ctx, toolSQL.String(), toolArgs...)
	if err != nil {
		return model.AuditResult{}, classifyError("store.audit.tools", err)
	}
	result := model.AuditResult{Limit: limit}
	for toolRows.Next() {
		var record model.ToolAuditRecord
		var createdAt int64
		var runtimeStarted sql.NullInt64
		if err := toolRows.Scan(&record.SessionID, &record.TurnID, &record.ToolCallID,
			&record.ToolName, &record.ArgsRedacted, &record.ResultSummary, &record.Status,
			&record.DurationMS, &record.ApprovalID, &createdAt,
			&record.ConfigRevision, &record.ToolSnapshotVersion, &runtimeStarted); err != nil {
			_ = toolRows.Close()
			return model.AuditResult{}, classifyError("store.audit.tools", err)
		}
		record.CreatedAt = time.Unix(createdAt, 0).UTC()
		if runtimeStarted.Valid {
			record.RuntimeStartedAt = time.Unix(runtimeStarted.Int64, 0).UTC()
		}
		result.ToolAudits = append(result.ToolAudits, record)
	}
	if err := toolRows.Err(); err != nil {
		_ = toolRows.Close()
		return model.AuditResult{}, classifyError("store.audit.tools", err)
	}
	_ = toolRows.Close()

	approvalSQL := strings.Builder{}
	approvalSQL.WriteString(`SELECT id, session_id, turn_id, tool_call_id, tool_name,
		command, risk, decision, created_at, resolved_at FROM approvals`)
	var approvalWhere []string
	var approvalArgs []any
	if query.SessionID != "" {
		approvalWhere = append(approvalWhere, "session_id = ?")
		approvalArgs = append(approvalArgs, query.SessionID)
	}
	if query.ToolName != "" {
		approvalWhere = append(approvalWhere, "tool_name = ?")
		approvalArgs = append(approvalArgs, query.ToolName)
	}
	if query.Decision != "" {
		approvalWhere = append(approvalWhere, "decision = ?")
		approvalArgs = append(approvalArgs, query.Decision)
	}
	if !query.Since.IsZero() {
		approvalWhere = append(approvalWhere, "created_at >= ?")
		approvalArgs = append(approvalArgs, query.Since.UTC().Unix())
	}
	if !query.Until.IsZero() {
		approvalWhere = append(approvalWhere, "created_at < ?")
		approvalArgs = append(approvalArgs, query.Until.UTC().Unix())
	}
	if len(approvalWhere) > 0 {
		approvalSQL.WriteString(" WHERE " + strings.Join(approvalWhere, " AND "))
	}
	approvalSQL.WriteString(" ORDER BY created_at DESC, id DESC LIMIT ?")
	approvalArgs = append(approvalArgs, limit)
	approvalRows, err := s.db.QueryContext(ctx, approvalSQL.String(), approvalArgs...)
	if err != nil {
		return model.AuditResult{}, classifyError("store.audit.approvals", err)
	}
	defer func() { _ = approvalRows.Close() }()
	for approvalRows.Next() {
		var record model.ApprovalRecord
		var createdAt int64
		var resolvedAt sql.NullInt64
		if err := approvalRows.Scan(&record.ID, &record.SessionID, &record.TurnID,
			&record.ToolCallID, &record.ToolName, &record.CommandSummary, &record.Risk,
			&record.Decision, &createdAt, &resolvedAt); err != nil {
			return model.AuditResult{}, classifyError("store.audit.approvals", err)
		}
		record.CreatedAt = time.Unix(createdAt, 0).UTC()
		if resolvedAt.Valid {
			record.ResolvedAt = time.Unix(resolvedAt.Int64, 0).UTC()
		}
		result.Approvals = append(result.Approvals, record)
	}
	if err := approvalRows.Err(); err != nil {
		return model.AuditResult{}, classifyError("store.audit.approvals", err)
	}
	return result, nil
}
