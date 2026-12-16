package agentops

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"strings"
	"time"

	"shelton/internal/agent"
	"shelton/internal/approval"
	"shelton/internal/config"
	"shelton/internal/model"
	"shelton/internal/observability"
)

// EventSink is the minimal event fan-out interface used by background runs.
type EventSink interface {
	Emit(ctx context.Context, event model.Event)
}

// EventAudit mirrors auditable runner events.
type EventAudit interface {
	RecordEvent(event model.Event)
	RecordApprovalRequest(ctx context.Context, event model.Event)
}

// AuditEventSink forwards to a next sink and mirrors auditable events.
type AuditEventSink struct {
	Next  EventSink
	Audit EventAudit
}

func (s *AuditEventSink) Emit(ctx context.Context, event model.Event) {
	if s == nil {
		return
	}
	if s.Next != nil {
		s.Next.Emit(ctx, event)
	}
	if s.Audit == nil {
		return
	}
	switch event.Type {
	case model.EventTurnStarted, model.EventTurnFinished,
		model.EventContextCompressed, model.EventBudgetWarning,
		model.EventBudgetExceeded, model.EventBudgetCostUnknown,
		model.EventSessionError:
		s.Audit.RecordEvent(event)
	case model.EventApprovalRequested:
		s.Audit.RecordApprovalRequest(ctx, event)
	}
}

// TurnStateStore persists in-flight turn markers.
type TurnStateStore interface {
	MarkTurnRunning(ctx context.Context, turnID, sessionID string) error
	ClearTurnRunning(ctx context.Context, turnID string) error
}

// TurnStateSink records turn markers before forwarding events.
type TurnStateSink struct {
	Next   EventSink
	Store  TurnStateStore
	Logger *slog.Logger
}

func (s *TurnStateSink) Emit(ctx context.Context, event model.Event) {
	switch event.Type {
	case model.EventTurnStarted:
		if event.TurnID != "" && event.SessionID != "" {
			s.write(event, true)
		}
	case model.EventTurnFinished:
		if event.TurnID != "" {
			s.write(event, false)
		}
	}
	if s.Next != nil {
		s.Next.Emit(ctx, event)
	}
}

func (s *TurnStateSink) write(event model.Event, mark bool) {
	if s.Store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var err error
	if mark {
		err = s.Store.MarkTurnRunning(ctx, event.TurnID, event.SessionID)
	} else {
		err = s.Store.ClearTurnRunning(ctx, event.TurnID)
	}
	if err != nil && s.Logger != nil {
		s.Logger.Warn("record turn state", observability.Component("app.turnstate"),
			observability.SessionID(event.SessionID), observability.TurnID(event.TurnID),
			observability.Err(err))
	}
}

// AgentAudit records session/subagent/cron lifecycle events.
type AgentAudit interface {
	SessionStarted(session model.Session)
	SubagentEvent(kind, jobID, parentConversationID, sessionID, status, detail string)
	CronEvent(kind, jobID, runID, sessionID, status, detail string)
}

// RuntimeMetrics combines runner and cron metrics.
type RuntimeMetrics interface {
	agent.MetricsRecorder
	ObserveCron(status string, duration time.Duration)
}

// NewID returns a random prefixed identifier.
func NewID(prefix string) (string, error) {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", model.WrapError(model.CodeInternal, "app.id", err)
	}
	return prefix + "-" + hex.EncodeToString(raw[:]), nil
}

// NewCronApprovalBroker builds the headless broker used by cron/subagent runs.
func NewCronApprovalBroker(cfg *config.Config, logger *slog.Logger, audit approval.AuditSink) (*approval.Broker, error) {
	mode := approval.HeadlessMode(strings.ToLower(strings.TrimSpace(cfg.Approvals.CronMode)))
	if mode == "" {
		mode = approval.HeadlessDeny
	}
	rules := make([]approval.PolicyRule, 0, len(cfg.Approvals.Policy))
	for _, rule := range cfg.Approvals.Policy {
		rules = append(rules, approval.PolicyRule{
			Name: strings.TrimSpace(rule.Name), Tool: strings.TrimSpace(rule.Tool),
			CommandPrefix: strings.TrimSpace(rule.CommandPrefix),
			CommandGlob:   strings.TrimSpace(rule.CommandGlob),
			CwdPrefix:     strings.TrimSpace(rule.CwdPrefix),
			Action:        approval.PolicyAction(strings.ToLower(strings.TrimSpace(rule.Action))),
		})
	}
	broker, err := approval.New(approval.Options{
		Mode:      approval.ModeManual,
		Timeout:   time.Duration(cfg.Approvals.TimeoutSeconds) * time.Second,
		Allowlist: cfg.Approvals.CommandAllowlist,
		Policy:    rules, Headless: mode, Audit: audit, Logger: logger,
	})
	if err != nil {
		return nil, model.WrapError(model.CodeInvalidInput, "app.cron.approval", err)
	}
	return broker, nil
}
