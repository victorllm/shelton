package app

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"shelton/internal/approval"
	"shelton/internal/config"
	"shelton/internal/gateway"
	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/store/sqlite"
)

const (
	// auditTimeout bounds one SQLite audit write. Audit is best-effort and
	// must never hold a turn open.
	auditTimeout = 2 * time.Second
	// auditCommandSummaryRunes bounds command text copied into the JSONL log.
	// The SQLite approvals row receives the broker's summary instead.
	auditCommandSummaryRunes = 240
)

// auditSink composes the durable approval/tool audit tables with the daily
// JSONL event log. It implements approval.AuditSink, agent.ToolAuditSink and
// gateway.AuditSink.
type auditSink struct {
	store  *sqlite.Store
	log    *observability.AuditLog
	logger *slog.Logger
}

func newAuditSink(auditFile string, paths config.Paths, store *sqlite.Store, logger *slog.Logger) (*auditSink, error) {
	if store == nil {
		return nil, model.NewError(model.CodeInvalidInput, "app.audit", "store is nil")
	}
	if logger == nil {
		logger = slog.Default()
	}
	if strings.TrimSpace(auditFile) == "" {
		auditFile = filepath.Join(paths.LogsDir(), "audit.jsonl")
	}
	log, err := observability.NewAuditLog(auditFile)
	if err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.audit", err)
	}
	return &auditSink{store: store, log: log, logger: logger}, nil
}

// RecordTool implements agent.ToolAuditSink.
func (a *auditSink) RecordTool(ctx context.Context, record model.ToolAuditRecord) {
	if a == nil {
		return
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), auditTimeout)
	defer cancel()
	if err := a.store.RecordToolAudit(writeCtx, record); err != nil {
		a.logger.Warn("tool audit persistence failed",
			observability.Component("app.audit"),
			observability.SessionID(record.SessionID),
			observability.ToolName(record.ToolName),
			observability.ToolCallID(record.ToolCallID),
			observability.Err(err))
	}
	a.write(observability.AuditEvent{
		Time:                record.CreatedAt,
		Type:                "tool.call",
		SessionID:           record.SessionID,
		TurnID:              record.TurnID,
		ToolCallID:          record.ToolCallID,
		ToolName:            record.ToolName,
		Status:              record.Status,
		DurationMS:          record.DurationMS,
		ApprovalID:          record.ApprovalID,
		Decision:            "",
		ConfigRevision:      record.ConfigRevision,
		ToolSnapshotVersion: record.ToolSnapshotVersion,
		RuntimeStartedAt:    record.RuntimeStartedAt,
	})
}

// Record implements approval.AuditSink.
func (a *auditSink) Record(ctx context.Context, record approval.Record) {
	if a == nil {
		return
	}
	reasons := make([]string, 0, len(record.Reasons))
	for _, reason := range record.Reasons {
		reasons = append(reasons, string(reason.Code))
	}
	persisted := model.ApprovalRecord{
		ID:             record.ID,
		SessionID:      record.SessionID,
		TurnID:         record.TurnID,
		ToolCallID:     record.ToolCallID,
		ToolName:       record.ToolName,
		CommandSummary: record.CommandSummary,
		Risk:           string(record.Risk),
		Decision:       record.Decision,
		CreatedAt:      record.CreatedAt,
		ResolvedAt:     record.ResolvedAt,
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), auditTimeout)
	defer cancel()
	if err := a.store.RecordApproval(writeCtx, persisted); err != nil {
		a.logger.Warn("approval audit persistence failed",
			observability.Component("app.audit"),
			observability.SessionID(record.SessionID),
			observability.ToolCallID(record.ToolCallID),
			slog.String("approval_id", record.ID),
			observability.Err(err))
	}
	a.write(observability.AuditEvent{
		Time:       record.ResolvedAt,
		Type:       "approval.decision",
		SessionID:  record.SessionID,
		TurnID:     record.TurnID,
		ToolCallID: record.ToolCallID,
		ToolName:   record.ToolName,
		ApprovalID: record.ID,
		Decision:   record.Decision,
		Status:     string(record.Risk),
		Detail:     "mode=" + string(record.Mode) + reasonDetail(reasons),
	})
}

// RecordApprovalRequest persists the pending approval and writes the request
// event. The decision audit later upserts the same row with its outcome.
func (a *auditSink) RecordApprovalRequest(ctx context.Context, event model.Event) {
	if a == nil {
		return
	}
	var payload struct {
		ApprovalID string   `json:"approval_id"`
		Command    string   `json:"command"`
		Risk       string   `json:"risk"`
		Reasons    []string `json:"reasons"`
	}
	if len(event.Data) > 0 {
		_ = json.Unmarshal(event.Data, &payload)
	}
	if payload.ApprovalID == "" {
		return
	}
	command := truncateAuditRunes(observability.RedactString(payload.Command), auditCommandSummaryRunes)
	record := model.ApprovalRecord{
		ID:             payload.ApprovalID,
		SessionID:      event.SessionID,
		TurnID:         event.TurnID,
		ToolCallID:     event.ToolCallID,
		ToolName:       event.ToolName,
		CommandSummary: command,
		Risk:           payload.Risk,
		CreatedAt:      event.At,
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), auditTimeout)
	defer cancel()
	if err := a.store.RecordApproval(writeCtx, record); err != nil {
		a.logger.Warn("approval request persistence failed",
			observability.Component("app.audit"),
			observability.SessionID(event.SessionID),
			slog.String("approval_id", payload.ApprovalID),
			observability.Err(err))
	}
	a.write(observability.AuditEvent{
		Time:       event.At,
		Type:       "approval.request",
		SessionID:  event.SessionID,
		TurnID:     event.TurnID,
		ToolCallID: event.ToolCallID,
		ToolName:   event.ToolName,
		ApprovalID: payload.ApprovalID,
		Status:     payload.Risk,
		Detail:     "command=" + command + reasonDetail(payload.Reasons),
	})
}

// RecordEvent writes turn, compaction and error events to the JSONL log.
func (a *auditSink) RecordEvent(event model.Event) {
	if a == nil {
		return
	}
	audit := observability.AuditEvent{
		Time:           event.At,
		Type:           auditEventType(event.Type),
		SessionID:      event.SessionID,
		ConversationID: event.ConversationID,
		TurnID:         event.TurnID,
		ToolCallID:     event.ToolCallID,
		ToolName:       event.ToolName,
		Status:         event.Status,
	}
	if audit.Type == "" {
		return
	}
	if event.Usage != nil {
		audit.Detail = fmt.Sprintf(
			"input=%d output=%d cache_read=%d cache_write=%d reasoning=%d cost_usd=%.6f",
			event.Usage.InputTokens,
			event.Usage.OutputTokens,
			event.Usage.CacheReadTokens,
			event.Usage.CacheWriteTokens,
			event.Usage.ReasoningTokens,
			event.Usage.CostUSD,
		)
	}
	if event.Error != nil {
		if audit.Detail != "" {
			audit.Detail += " "
		}
		audit.Detail += "error_code=" + string(event.Error.Code)
	}
	if len(event.Data) > 0 {
		var payload struct {
			Dimension string  `json:"dimension"`
			Used      float64 `json:"used"`
			Limit     float64 `json:"limit"`
			Percent   int     `json:"percent"`
		}
		if err := json.Unmarshal(event.Data, &payload); err == nil && payload.Dimension != "" {
			if audit.Detail != "" {
				audit.Detail += " "
			}
			audit.Detail += fmt.Sprintf("dimension=%s used=%g limit=%g percent=%d",
				payload.Dimension, payload.Used, payload.Limit, payload.Percent)
		}
	}
	a.write(audit)
}

// SessionStarted records a new session segment.
func (a *auditSink) SessionStarted(session model.Session) {
	if a == nil {
		return
	}
	a.write(observability.AuditEvent{
		Time:           session.StartedAt,
		Type:           "session.start",
		SessionID:      session.ID,
		ConversationID: session.ConversationID,
		Status:         string(session.Status),
		Detail:         "source=" + string(session.Source),
	})
}

// CronEvent records scheduler execution milestones.
func (a *auditSink) CronEvent(kind, jobID, runID, sessionID, status, detail string) {
	if a == nil {
		return
	}
	a.write(observability.AuditEvent{
		Time:      time.Now().UTC(),
		Type:      kind,
		SessionID: sessionID,
		JobID:     jobID,
		Status:    status,
		Detail:    "run_id=" + runID + " " + detail,
	})
}

// SubagentEvent records delegated child lifecycle and completion.
func (a *auditSink) SubagentEvent(kind, jobID, parentConversationID, sessionID, status, detail string) {
	if a == nil {
		return
	}
	a.write(observability.AuditEvent{
		Time:           time.Now().UTC(),
		Type:           kind,
		SessionID:      sessionID,
		ConversationID: parentConversationID,
		JobID:          jobID,
		Status:         status,
		Detail:         detail,
	})
}

// DashboardAction records one confirmed dashboard mutation. Detail is
// redacted and bounded before it reaches the JSONL trail.
func (a *auditSink) DashboardAction(action, jobID, detail string) {
	if a == nil {
		return
	}
	a.write(observability.AuditEvent{
		Time:     time.Now().UTC(),
		Type:     "dashboard.action",
		Platform: "dashboard",
		JobID:    jobID,
		Status:   action,
		Detail:   truncateAuditRunes(observability.RedactString(detail), auditCommandSummaryRunes),
	})
}

// GatewayDenied records an authorization denial without the message body.
func (a *auditSink) GatewayDenied(_ context.Context, event gateway.MessageEvent, reason string) {
	if a == nil {
		return
	}
	a.write(observability.AuditEvent{
		Time:      event.ReceivedAt,
		Type:      "gateway.denied",
		SessionID: "",
		Platform:  string(event.Platform),
		Status:    "denied",
		Detail:    "reason=" + reason + " chat_type=" + string(event.ChatType),
	})
}

// RecordCommandAudit records an unauthorized or rate-limited gateway command
// refusal. The event contains no message text, arguments or approval ids.
func (a *auditSink) RecordCommandAudit(_ context.Context, event gateway.CommandAuditEvent) {
	if a == nil {
		return
	}
	a.write(observability.AuditEvent{
		Time:     time.Now().UTC(),
		Type:     event.Type,
		Platform: event.Channel,
		Status:   string(event.Rejection),
		Detail: "rejection=" + string(event.Rejection) +
			" error_code=" + string(event.ErrorCode) +
			" session=" + event.SessionKey +
			" principal=" + event.PrincipalID,
	})
}

func (a *auditSink) write(event observability.AuditEvent) {
	if a == nil || a.log == nil {
		return
	}
	if err := a.log.Write(event); err != nil {
		a.logger.Warn("audit log write failed",
			observability.Component("app.audit"),
			slog.String("event_type", event.Type),
			observability.Err(err))
	}
}

func auditEventType(eventType model.EventType) string {
	switch eventType {
	case model.EventTurnStarted:
		return "turn.start"
	case model.EventTurnFinished:
		return "turn.end"
	case model.EventContextCompressed:
		return "context.compressed"
	case model.EventBudgetWarning:
		return "budget.warning"
	case model.EventBudgetExceeded:
		return "budget.exceeded"
	case model.EventBudgetCostUnknown:
		return "budget.cost_unknown"
	case model.EventSessionError:
		return "session.error"
	default:
		return ""
	}
}

func reasonDetail(reasons []string) string {
	if len(reasons) == 0 {
		return ""
	}
	return " reasons=" + strings.Join(reasons, ",")
}

func truncateAuditRunes(value string, limit int) string {
	if limit <= 0 || utf8.RuneCountInString(value) <= limit {
		return value
	}
	return string([]rune(value)[:limit]) + "..."
}

// auditEventSink forwards events to the normal fan-out and mirrors the
// auditable subset to the JSONL log. Forwarding happens first so a slow disk
// cannot delay a frontend update.
type auditEventSink struct {
	next  EventSink
	audit *auditSink
}

type EventSink interface {
	Emit(ctx context.Context, event model.Event)
}

func (s *auditEventSink) Emit(ctx context.Context, event model.Event) {
	if s == nil {
		return
	}
	if s.next != nil {
		s.next.Emit(ctx, event)
	}
	if s.audit == nil {
		return
	}
	switch event.Type {
	case model.EventTurnStarted, model.EventTurnFinished,
		model.EventContextCompressed, model.EventBudgetWarning,
		model.EventBudgetExceeded, model.EventBudgetCostUnknown,
		model.EventSessionError:
		s.audit.RecordEvent(event)
	case model.EventApprovalRequested:
		s.audit.RecordApprovalRequest(ctx, event)
	}
}

var _ approval.AuditSink = (*auditSink)(nil)
var _ gateway.AuditSink = (*auditSink)(nil)
var _ gateway.CommandAuditSink = (*auditSink)(nil)

// RecordAttachment records attachment import/rejection metadata without the
// original filename, path or content.
func (a *auditSink) RecordAttachment(ctx context.Context, eventType, ref, mimeType, source string, size int64, errCode string, findings []string) {
	if a == nil {
		return
	}
	detail := fmt.Sprintf("ref=%s mime=%s size=%d source=%s", ref, mimeType, size, source)
	if errCode != "" {
		detail += " error=" + errCode
	}
	if len(findings) > 0 {
		detail += fmt.Sprintf(" scan_findings=%d", len(findings))
	}
	a.write(observability.AuditEvent{
		Time:   time.Now().UTC(),
		Type:   eventType,
		Detail: detail,
	})
}
