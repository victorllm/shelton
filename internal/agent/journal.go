package agent

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/tool"
)

// turnJournal owns turn fact recording: events, logs, usage, tool audit and
// durable turn-delivery completion. It never decides turn flow.
type turnJournal struct {
	store     Store
	tools     *tool.Set
	toolAudit ToolAuditSink
	eventSink EventSink
	logger    *slog.Logger
}

func newTurnJournal(store Store, tools *tool.Set, audit ToolAuditSink, events EventSink, logger *slog.Logger) *turnJournal {
	return &turnJournal{store: store, tools: tools, toolAudit: audit, eventSink: events, logger: logger}
}

func (j *turnJournal) emitEvent(ctx context.Context, event model.Event) {
	if j.eventSink == nil {
		return
	}
	if event.At.IsZero() {
		event.At = time.Now().UTC()
	}
	j.eventSink.Emit(ctx, event)
}

func (j *turnJournal) logTurn(result TurnResult, err error) {
	attrs := []any{
		observability.Component("agent"),
		observability.SessionID(result.SessionID),
		observability.TurnID(result.TurnID),
		slog.String("status", string(result.Status)),
		slog.Int("iterations", result.Iterations),
		slog.Int("input_tokens", result.Usage.InputTokens),
		slog.Int("output_tokens", result.Usage.OutputTokens),
	}
	switch {
	case err == nil:
		j.logger.Info("turn finished", attrs...)
	case model.IsCode(err, model.CodeCanceled):
		attrs = append(attrs, observability.Err(err))
		j.logger.Info("turn canceled", attrs...)
	default:
		attrs = append(attrs, observability.Err(err))
		j.logger.Warn("turn failed", attrs...)
	}
}

// recordUsage prefers the store's atomic session+event recorder and falls
// back to session-only totals for simpler stores.
func (j *turnJournal) recordUsage(ctx context.Context, record model.UsageRecord) error {
	if recorder, ok := j.store.(UsageRecorder); ok {
		return recorder.RecordUsage(ctx, record)
	}
	return j.store.AddSessionUsage(ctx, record.SessionID, record.Usage)
}

// recordToolAudit writes one redacted audit record with a short deadline.
// Audit persistence is best-effort: a failure is logged and never changes the
// tool result or turn outcome.
func (j *turnJournal) recordToolAudit(ctx context.Context, session model.Session, turnID string, call model.ToolCall, result model.ToolResult, status string, startedAt time.Time, policyResult tool.PolicyResult) {
	if j.toolAudit == nil {
		return
	}
	versions := AuditVersionsFromContext(ctx)
	record := model.ToolAuditRecord{
		SessionID:           session.ID,
		ConfigRevision:      versions.ConfigRevision,
		ToolSnapshotVersion: versions.ToolSnapshotVersion,
		RuntimeStartedAt:    versions.RuntimeStartedAt,
		TurnID:              turnID,
		ToolCallID:          call.ID,
		ToolName:            call.Name,
		ArgsRedacted:        j.toolArgumentsPreview(call),
		ResultSummary:       j.toolResultAuditSummary(result),
		Status:              status,
		DurationMS:          time.Since(startedAt).Milliseconds(),
		DecisionID:          policyResult.DecisionID,
		ApprovalID:          policyResult.ApprovalID,
		CreatedAt:           startedAt.UTC(),
	}
	defer func() {
		if value := recover(); value != nil {
			j.logger.Warn("tool audit sink panicked",
				observability.Component("agent"),
				observability.SessionID(session.ID),
				observability.TurnID(turnID),
				observability.ToolName(call.Name),
				slog.Any("panic", value))
		}
	}()
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), toolAuditTimeout)
	defer cancel()
	j.toolAudit.RecordTool(auditCtx, record)
}

func (j *turnJournal) toolResultAuditSummary(result model.ToolResult) string {
	if j.tools != nil {
		if sanitized := strings.TrimSpace(j.tools.AuditResultSummary(result.Name, result)); sanitized != "" {
			return boundToolArgumentsPreview(sanitized)
		}
	}
	return toolResultAuditSummary(result)
}

func (j *turnJournal) emitToolEvent(ctx context.Context, eventType model.EventType, session model.Session, turnID string, call model.ToolCall, text, status string, data any) {
	event := model.Event{
		Type:           eventType,
		At:             time.Now().UTC(),
		SessionID:      session.ID,
		ConversationID: session.ConversationID,
		TurnID:         turnID,
		ToolCallID:     call.ID,
		ToolName:       call.Name,
		Text:           text,
		Status:         status,
	}
	if data != nil {
		if raw, err := model.MarshalStable(data); err == nil {
			event.Data = raw
		}
	}
	j.emitEvent(ctx, event)
}

func (j *turnJournal) toolArgumentsPreview(call model.ToolCall) string {
	if j.tools != nil {
		if sanitized := strings.TrimSpace(j.tools.AuditArguments(call.Name, call.Arguments)); sanitized != "" {
			return boundToolArgumentsPreview(sanitized)
		}
	}
	return toolArgumentsPreview(call.Arguments)
}

func (j *turnJournal) appendFinalMessage(ctx context.Context, queueID, sessionID string,
	message model.Message, status TurnStatus, errorCode, errorSummary string,
) (model.Message, error) {
	if queueID != "" {
		if recorder, ok := j.store.(TurnDeliveryRecorder); ok {
			return recorder.AppendMessageAndCompleteTurnDelivery(ctx, sessionID, message,
				queueID, string(status), errorCode, errorSummary)
		}
	}
	return j.store.AppendMessage(ctx, sessionID, message)
}

func (j *turnJournal) completeTurnDelivery(ctx context.Context, queueID string, result TurnResult, runErr error) {
	if strings.TrimSpace(queueID) == "" {
		return
	}
	recorder, ok := j.store.(TurnDeliveryRecorder)
	if !ok {
		return
	}
	errorCode := ""
	errorSummary := ""
	if runErr != nil {
		errorCode = string(model.CodeOf(runErr))
		errorSummary = boundDeliverySummary(observability.RedactString(runErr.Error()))
	}
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), toolResultPersistTimeout)
	defer cancel()
	if err := recorder.CompleteTurnDelivery(persistCtx, queueID, string(result.Status), errorCode, errorSummary); err != nil {
		j.logger.Warn("could not record turn delivery result",
			observability.Component("agent"),
			observability.SessionID(result.SessionID),
			observability.TurnID(result.TurnID),
			observability.Err(err))
	}
}
