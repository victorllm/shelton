package kernel

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"shelton/internal/agent"
	agentevent "shelton/internal/agent/event"
	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/session"
	"shelton/internal/tool"
)

type RunnerBuildSpec struct {
	ModelSpec string
	Bus       *agentevent.Bus
	Workspace string
	ToolSet   *tool.Set
	Stamp     func(*model.Event)
	Observe   func(string)
	OnTurn    func(model.Event)
	TurnStore TurnStateStore
	Logger    *slog.Logger
	Turns     *TurnCounters
	Build     func(modelSpec string, sink agent.EventSink, workspace string, set *tool.Set) (*agent.Runner, error)
}

func BuildSessionRunner(spec RunnerBuildSpec) (*agent.Runner, error) {
	if spec.ToolSet == nil {
		return nil, model.NewError(model.CodeConflict, "app.runtime.model", "session tools are no longer available")
	}
	sink := &SessionEventSink{Stamp: spec.Stamp, Bus: spec.Bus, Observe: spec.Observe, OnEvent: spec.OnTurn}
	return spec.Build(spec.ModelSpec, &TurnStateSink{
		Next: sink, Store: spec.TurnStore, Logger: spec.Logger, Turns: spec.Turns,
	}, spec.Workspace, spec.ToolSet)
}

type WatchSpec struct {
	Actor                     *session.Actor
	State                     *SessionRuntimeState
	ConversationID            string
	WatchDone                 chan struct{}
	Adopt                     func(string, bool)
	NoteCuratorActivity       func(string)
	Titles                    TitleScheduler
	EmitTitleEvent            func(model.Event)
	ScheduleBackgroundCompact func()
	Logger                    *slog.Logger
}

func WatchSession(spec WatchSpec) {
	if spec.Actor == nil {
		return
	}
	if spec.WatchDone != nil {
		defer close(spec.WatchDone)
	}
	for outcome := range spec.Actor.Outcomes() {
		if outcome.Turn.SessionID != "" && spec.Adopt != nil {
			spec.Adopt(outcome.Turn.SessionID, true)
		}
		if outcome.Err != nil {
			if !model.IsCode(outcome.Err, model.CodeCanceled) && spec.Logger != nil {
				spec.Logger.Warn("session turn failed",
					observability.Component("app.runtime"),
					observability.SessionID(outcome.Turn.SessionID),
					observability.Err(outcome.Err))
			}
			continue
		}
		if spec.NoteCuratorActivity != nil {
			spec.NoteCuratorActivity(outcome.Turn.SessionID)
		}
		if spec.Titles != nil && outcome.Turn.Status == agent.TurnStatusCompleted &&
			strings.TrimSpace(outcome.Turn.Message.Text()) != "" {
			sessionID := outcome.Turn.SessionID
			if sessionID == "" && spec.State != nil {
				sessionID = spec.State.CurrentSessionID()
			}
			spec.Titles.Schedule(spec.ConversationID, sessionID, outcome.Turn.TurnID, spec.EmitTitleEvent)
		}
		if outcome.Turn.Status == agent.TurnStatusCompleted && spec.ScheduleBackgroundCompact != nil {
			spec.ScheduleBackgroundCompact()
		}
	}
}

type AdoptSpec struct {
	State          *SessionRuntimeState
	Key            string
	ConversationID string
	SessionID      string
	Rebind         bool
	Observe        func(string)
	IsCurrent      func() bool
	BindSession    func(ctx context.Context, key, conversationID, sessionID string) error
	Logger         *slog.Logger
}

func AdoptSession(ctx context.Context, spec AdoptSpec) {
	if spec.SessionID == "" {
		return
	}
	if spec.Observe != nil {
		spec.Observe(spec.SessionID)
	}
	if !spec.Rebind {
		return
	}
	if spec.State != nil && spec.State.IsClosed() {
		return
	}
	if spec.IsCurrent != nil && !spec.IsCurrent() {
		return
	}
	bindCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if spec.BindSession != nil {
		if err := spec.BindSession(bindCtx, spec.Key, spec.ConversationID, spec.SessionID); err != nil && spec.Logger != nil {
			spec.Logger.Warn("refresh session binding",
				observability.Component("app.runtime"),
				observability.SessionID(spec.SessionID),
				observability.Err(err))
		}
	}
	_ = ctx
}

type CloseSpec struct {
	State          *SessionRuntimeState
	Actor          *session.Actor
	Events         *agentevent.Bus
	WatchDone      chan struct{}
	ApprovalEvents *ApprovalEventRouter
	EventStableIDs *BoundedIDCache
	Key            string
	ConversationID string
	CloseProcesses func(ctx context.Context, ids []string) error
	ReleaseStack   func()
	Logger         *slog.Logger
}

func CloseSession(ctx context.Context, spec CloseSpec) error {
	if spec.State != nil {
		spec.State.BeginClose()
	}
	var closeErr error
	if spec.Actor != nil {
		if err := spec.Actor.Close(ctx); err != nil {
			closeErr = err
		}
	}
	var known map[string]struct{}
	if spec.State != nil {
		known = spec.State.KnownSessionIDs()
	}
	if spec.ApprovalEvents != nil {
		spec.ApprovalEvents.Unregister(known, spec.Events)
	}
	if spec.Events != nil {
		spec.Events.Close()
	}
	if spec.WatchDone != nil {
		select {
		case <-spec.WatchDone:
		case <-ctx.Done():
		}
	}
	if spec.EventStableIDs != nil {
		for id := range known {
			spec.EventStableIDs.Delete(id + "\x00" + spec.ConversationID)
		}
	}
	if spec.CloseProcesses != nil && len(known) > 0 {
		ids := make([]string, 0, len(known))
		for id := range known {
			ids = append(ids, id)
		}
		if err := spec.CloseProcesses(ctx, ids); err != nil && spec.Logger != nil {
			spec.Logger.Warn("close session background processes",
				observability.Component("app.runtime.session"),
				observability.SessionID(spec.Key),
				observability.Err(err))
		}
	}
	if spec.ReleaseStack != nil {
		spec.ReleaseStack()
	}
	return closeErr
}

// TitleEventSpec carries the session event/audit sinks used for title events.
type TitleEventSpec struct {
	Bus     *agentevent.Bus
	Stamp   func(*model.Event)
	Observe func(string)
	Audit   EventAuditor
}

// EventAuditor is the audit port for title events.
type EventAuditor interface {
	RecordEvent(event model.Event)
	RecordApprovalRequest(ctx context.Context, event model.Event)
}

func EmitTitleEvent(event model.Event, spec TitleEventSpec) {
	next := &SessionEventSink{Stamp: spec.Stamp, Bus: spec.Bus, Observe: spec.Observe}
	next.Emit(context.Background(), event)
	if spec.Audit == nil {
		return
	}
	switch event.Type {
	case model.EventTurnStarted, model.EventTurnFinished,
		model.EventContextCompressed, model.EventBudgetWarning,
		model.EventBudgetExceeded, model.EventBudgetCostUnknown,
		model.EventSessionError:
		spec.Audit.RecordEvent(event)
	case model.EventApprovalRequested:
		spec.Audit.RecordApprovalRequest(context.Background(), event)
	}
}
