package telemetry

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
	"shelton/internal/policy"
	"shelton/internal/store"
)

const (
	// auditTimeout bounds one SQLite audit write. Audit is best-effort and
	// must never hold a turn open.
	auditTimeout = 2 * time.Second
	// auditCommandSummaryRunes bounds command text copied into the JSONL log.
	// The SQLite approvals row receives the broker's summary instead.
	auditCommandSummaryRunes = 240
)

// AuditSink persists the canonical approval/tool audit rows in SQLite and
// mirrors events to the daily JSONL export. SQLite is the only read source;
// JSONL is a best-effort operator export and never a competing truth source.
// It implements approval.AuditSink, agent.ToolAuditSink and gateway.AuditSink.
type AuditSink struct {
	store      store.AuditStore
	log        *observability.AuditLog
	logger     *slog.Logger
	syncExport bool
}

func NewAuditSink(auditFile string, paths config.Paths, store store.AuditStore, logger *slog.Logger) (*AuditSink, error) {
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
	return &AuditSink{store: store, log: log, logger: logger, syncExport: true}, nil
}

// SetAsync switches JSONL from synchronous compatibility export to the
// background cursor exporter. Production runtimes call it after construction.
func (a *AuditSink) SetAsync(enabled bool) {
	if a != nil {
		a.syncExport = !enabled
	}
}

// RecordTool implements agent.ToolAuditSink.
func (a *AuditSink) RecordTool(ctx context.Context, record model.ToolAuditRecord) {
	if a == nil {
		return
	}
	event := observability.AuditEvent{
		Time: record.CreatedAt, Type: "tool.call", SessionID: record.SessionID,
		TurnID: record.TurnID, ToolCallID: record.ToolCallID, ToolName: record.ToolName,
		Status: record.Status, DurationMS: record.DurationMS, ApprovalID: record.ApprovalID,
		DecisionID:     record.DecisionID,
		ConfigRevision: record.ConfigRevision, ToolSnapshotVersion: record.ToolSnapshotVersion,
		RuntimeStartedAt: record.RuntimeStartedAt,
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), auditTimeout)
	defer cancel()
	if err := a.store.RecordToolAuditWithEvent(writeCtx, record, event); err != nil {
		a.logger.Warn("tool audit persistence failed",
			observability.Component("app.audit"),
			observability.SessionID(record.SessionID),
			observability.ToolName(record.ToolName),
			observability.ToolCallID(record.ToolCallID),
			observability.Err(err))
		return
	}
	if a.syncExport {
		if err := a.log.Write(event); err != nil {
			a.logger.Warn("audit log write failed", observability.Component("app.audit"),
				slog.String("event_type", event.Type), observability.Err(err))
		}
	}
}

// RecordPolicyDecision implements policy.DecisionSink and writes one canonical
// policy.decision row. DecisionRecord contains only safe identifiers and
// bounded labels, never raw commands, paths, URLs or arguments.
func (a *AuditSink) RecordPolicyDecision(ctx context.Context, record policy.DecisionRecord) {
	if a == nil {
		return
	}
	event := observability.AuditEvent{
		Time: time.Now().UTC(), Type: "policy.decision",
		SessionID: record.SessionID, TurnID: record.TurnID,
		ToolCallID: record.ToolCallID, ToolName: record.ToolName, Toolset: record.Toolset,
		DecisionID: record.ID, Decision: string(record.Decision), Status: string(record.Risk),
		RuleID: record.RuleID, ReasonCode: record.ReasonCode, RequestHash: record.RequestHash,
		ApprovalID: record.ApprovalID, BackendKind: string(record.BackendKind),
		ConfigRevision: record.ConfigRevision, ToolSnapshotVersion: record.ToolSnapshotVersion,
	}
	a.Write(event)
}

// Record implements approval.AuditSink.
func (a *AuditSink) Record(ctx context.Context, record approval.Record) {
	if a == nil {
		return
	}
	reasons := make([]string, 0, len(record.Reasons))
	for _, reason := range record.Reasons {
		reasons = append(reasons, string(reason.Code))
	}
	persisted := model.ApprovalRecord{
		ID: record.ID, SessionID: record.SessionID, TurnID: record.TurnID,
		ToolCallID: record.ToolCallID, ToolName: record.ToolName,
		CommandSummary: record.CommandSummary, Risk: string(record.Risk),
		Decision: record.Decision, CreatedAt: record.CreatedAt, ResolvedAt: record.ResolvedAt,
	}
	event := observability.AuditEvent{
		Time: record.ResolvedAt, Type: "approval.decision", SessionID: record.SessionID,
		TurnID: record.TurnID, ToolCallID: record.ToolCallID, ToolName: record.ToolName,
		ApprovalID: record.ID, Decision: record.Decision, Status: string(record.Risk),
		Detail: "decision=" + record.Decision + reasonDetail(reasons),
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), auditTimeout)
	defer cancel()
	if err := a.store.RecordApprovalWithEvent(writeCtx, persisted, event); err != nil {
		a.logger.Warn("approval audit persistence failed",
			observability.Component("app.audit"),
			observability.SessionID(record.SessionID),
			observability.ToolCallID(record.ToolCallID),
			slog.String("approval_id", record.ID),
			observability.Err(err))
		return
	}
	if a.syncExport {
		if err := a.log.Write(event); err != nil {
			a.logger.Warn("audit log write failed", observability.Component("app.audit"),
				slog.String("event_type", event.Type), observability.Err(err))
		}
	}
}

// RecordApprovalRequest persists the pending approval and writes the request
// event. The decision audit later upserts the same row with its outcome.
func (a *AuditSink) RecordApprovalRequest(ctx context.Context, event model.Event) {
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
	audit := observability.AuditEvent{
		Time: event.At, Type: "approval.request", SessionID: event.SessionID,
		TurnID: event.TurnID, ToolCallID: event.ToolCallID, ToolName: event.ToolName,
		ApprovalID: payload.ApprovalID, Status: payload.Risk,
		Detail: "command=" + command + reasonDetail(payload.Reasons),
	}
	if err := a.store.RecordApprovalWithEvent(writeCtx, record, audit); err != nil {
		a.logger.Warn("approval request persistence failed",
			observability.Component("app.audit"),
			observability.SessionID(event.SessionID),
			slog.String("approval_id", payload.ApprovalID),
			observability.Err(err))
	} else if a.syncExport {
		if err := a.log.Write(audit); err != nil {
			a.logger.Warn("audit log write failed", observability.Component("app.audit"),
				slog.String("event_type", audit.Type), observability.Err(err))
		}
	}
	_ = a.store.RecordApprovalNotification(writeCtx, payload.ApprovalID, event.SessionID, event.At)
}

// RecordEvent writes turn, compaction and error events to the JSONL log.
func (a *AuditSink) RecordEvent(event model.Event) {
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
	a.Write(audit)
}

// SessionStarted records a new session segment.
func (a *AuditSink) SessionStarted(session model.Session) {
	if a == nil {
		return
	}
	a.Write(observability.AuditEvent{
		Time:           session.StartedAt,
		Type:           "session.start",
		SessionID:      session.ID,
		ConversationID: session.ConversationID,
		Status:         string(session.Status),
		Detail:         "source=" + string(session.Source),
	})
}

// CronEvent records scheduler execution milestones.
func (a *AuditSink) CronEvent(kind, jobID, runID, sessionID, status, detail string) {
	if a == nil {
		return
	}
	a.Write(observability.AuditEvent{
		Time:      time.Now().UTC(),
		Type:      kind,
		SessionID: sessionID,
		JobID:     jobID,
		Status:    status,
		Detail:    "run_id=" + runID + " " + detail,
	})
}

// SubagentEvent records delegated child lifecycle and completion.
func (a *AuditSink) SubagentEvent(kind, jobID, parentConversationID, sessionID, status, detail string) {
	if a == nil {
		return
	}
	a.Write(observability.AuditEvent{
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
func (a *AuditSink) DashboardAction(action, jobID, detail string) {
	if a == nil {
		return
	}
	a.Write(observability.AuditEvent{
		Time:     time.Now().UTC(),
		Type:     "dashboard.action",
		Platform: "dashboard",
		JobID:    jobID,
		Status:   action,
		Detail:   truncateAuditRunes(observability.RedactString(detail), auditCommandSummaryRunes),
	})
}

// GatewayDenied records an authorization denial without the message body.
func (a *AuditSink) GatewayDenied(_ context.Context, event gateway.MessageEvent, reason string) {
	if a == nil {
		return
	}
	a.Write(observability.AuditEvent{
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
func (a *AuditSink) RecordCommandAudit(_ context.Context, event gateway.CommandAuditEvent) {
	if a == nil {
		return
	}
	a.Write(observability.AuditEvent{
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

func (a *AuditSink) Write(event observability.AuditEvent) {
	if a == nil {
		return
	}
	writeCtx, cancel := context.WithTimeout(context.Background(), auditTimeout)
	defer cancel()
	if err := a.store.RecordAuditEvent(writeCtx, event); err != nil {
		a.logger.Warn("audit event persistence failed",
			observability.Component("app.audit"),
			slog.String("event_type", event.Type),
			observability.Err(err))
		return
	}
	if a.syncExport {
		if err := a.log.Write(event); err != nil {
			a.logger.Warn("audit log write failed",
				observability.Component("app.audit"),
				slog.String("event_type", event.Type),
				observability.Err(err))
		}
	}
}

// ExportPending writes canonical SQLite audit rows to the JSONL export and
// advances the export cursor. It is safe to retry after a partial export.
func (a *AuditSink) ExportPending(ctx context.Context) error {
	if a == nil || a.store == nil || a.log == nil {
		return nil
	}
	rows, err := a.store.ListUnexportedAuditEvents(ctx, 200)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return nil
	}
	ids := make([]int64, 0, len(rows))
	for _, row := range rows {
		if err := a.log.Write(row.Event); err != nil {
			return err
		}
		ids = append(ids, row.ID)
	}
	markCtx, cancel := context.WithTimeout(context.Background(), auditTimeout)
	defer cancel()
	return a.store.MarkAuditEventsExported(markCtx, ids, time.Now().UTC())
}

// RunExporter drains the canonical audit cursor until ctx is canceled.
func (a *AuditSink) RunExporter(ctx context.Context) {
	if a == nil {
		return
	}
	a.ExportPending(ctx)
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			_ = a.ExportPending(context.Background())
			return
		case <-ticker.C:
			if err := a.ExportPending(ctx); err != nil && ctx.Err() == nil {
				a.logger.Warn("audit JSONL export failed",
					observability.Component("app.audit"), observability.Err(err))
			}
		}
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

// RetentionEvent records one prune pass without paths or content.
func (a *AuditSink) RetentionEvent(status, detail string) {
	if a == nil {
		return
	}
	a.Write(observability.AuditEvent{
		Time:   time.Now().UTC(),
		Type:   "retention.prune",
		Status: status,
		Detail: detail,
	})
}

var _ approval.AuditSink = (*AuditSink)(nil)
var _ policy.DecisionSink = (*AuditSink)(nil)
var _ gateway.AuditSink = (*AuditSink)(nil)
var _ gateway.CommandAuditSink = (*AuditSink)(nil)

// RecordAttachment records attachment import/rejection metadata without the
// original filename, path or content.
func (a *AuditSink) RecordAttachment(ctx context.Context, eventType, ref, mimeType, source string, size int64, errCode string, findings []string) {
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
	a.Write(observability.AuditEvent{
		Time:   time.Now().UTC(),
		Type:   eventType,
		Detail: detail,
	})
}
