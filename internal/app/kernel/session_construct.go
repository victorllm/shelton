package kernel

import (
	"context"
	"log/slog"

	"shelton/internal/agent"
	agentevent "shelton/internal/agent/event"
	"shelton/internal/model"
	"shelton/internal/session"
	"shelton/internal/tool"
)

// SessionDeps is the dependency set used by kernel session construction.
// The app composition root supplies callbacks/adapters; kernel owns the
// session state, cache, actor, runner and watch lifecycle.
type SessionDeps struct {
	Key              string
	ConversationID   string
	SessionID        string
	ModelSpec        string
	Workspace        string
	QueueWhenRunning bool

	AcquireStack     func(ctx context.Context, workspace string) (ToolStackHandle, error)
	ReleaseStack     func(stack ToolStackHandle)
	BuildRunner      func(modelSpec string, sink agent.EventSink, workspace string, set *tool.Set) (*agent.Runner, error)
	Stamp            func(*model.Event)
	ObserveSession   func(state *SessionRuntimeState, sessionID string)
	TurnStore        TurnStateStore
	Logger           *slog.Logger
	Turns            *TurnCounters
	SnapshotVersion  func(workspace string) uint64
	ApprovalRegister func(sessionID string, events *agentevent.Bus)
	QueueStore       func(key, conversationID string) session.QueueStore
	ListQueued       func(ctx context.Context, key string) ([]session.QueuedSubmission, error)
	Adopt            func(state *SessionRuntimeState, sessionID string, rebind bool)
	NoteCurator      func(sessionID string)
	Titles           TitleScheduler
	EmitTitle        func(state *SessionRuntimeState, event model.Event)
	ScheduleCompact  func(state *SessionRuntimeState)
}

func ConstructSession(ctx context.Context, spec SessionDeps) (*SessionRuntimeState, error) {
	stack, err := spec.AcquireStack(ctx, spec.Workspace)
	if err != nil {
		return nil, err
	}
	cleanup := func(events *agentevent.Bus, actor *session.Actor) {
		if actor != nil {
			_ = actor.Close(context.Background())
		}
		if events != nil {
			events.Close()
		}
		spec.ReleaseStack(stack)
	}
	events := agentevent.NewBus(agentevent.Options{Buffer: 256})
	state := NewSessionRuntimeState(spec.SessionID, spec.ModelSpec)
	state.SetStack(stack)
	state.SetEvents(events)
	state.SetIdentity(spec.Key, spec.ConversationID)
	state.SetWorkspace(stack.WorkspacePath())
	if spec.SnapshotVersion != nil {
		state.SetToolVersion(spec.SnapshotVersion(stack.WorkspacePath()))
	}
	observe := func(sessionID string) {
		if spec.ObserveSession != nil {
			spec.ObserveSession(state, sessionID)
		}
	}
	runner, err := BuildSessionRunner(RunnerBuildSpec{
		ModelSpec: spec.ModelSpec, Bus: events, Workspace: stack.WorkspacePath(), ToolSet: stack.ToolSet(),
		Stamp: spec.Stamp, Observe: observe, OnTurn: state.ObserveTurnEvent,
		TurnStore: spec.TurnStore, Logger: spec.Logger, Turns: spec.Turns, Build: spec.BuildRunner,
	})
	if err != nil {
		cleanup(events, nil)
		return nil, err
	}
	state.SetRunner(runner)
	queueStore := spec.QueueStore(spec.Key, spec.ConversationID)
	actor, err := session.New(session.Options{
		SessionID: spec.SessionID, Key: spec.Key, Runner: runner,
		QueueWhenRunning: spec.QueueWhenRunning, Logger: spec.Logger, QueueStore: queueStore,
	})
	if err != nil {
		cleanup(events, nil)
		return nil, model.WrapError(model.CodeInternal, "app.runtime.actor", err)
	}
	if queueStore != nil && spec.ListQueued != nil {
		restored, listErr := spec.ListQueued(ctx, spec.Key)
		if listErr != nil {
			cleanup(events, actor)
			return nil, listErr
		}
		if err := actor.RestoreQueued(restored); err != nil {
			cleanup(events, actor)
			return nil, model.WrapError(model.CodeInternal, "app.runtime.queue", err)
		}
	}
	state.SetActor(actor)
	if spec.ApprovalRegister != nil {
		spec.ApprovalRegister(spec.SessionID, events)
	}
	go WatchSession(WatchSpec{
		Actor: actor, State: state, ConversationID: spec.ConversationID,
		WatchDone: state.WatchDoneChan(),
		Adopt: func(id string, rebind bool) {
			if spec.Adopt != nil {
				spec.Adopt(state, id, rebind)
			}
		},
		NoteCuratorActivity: spec.NoteCurator,
		Titles:              spec.Titles,
		EmitTitleEvent: func(event model.Event) {
			if spec.EmitTitle != nil {
				spec.EmitTitle(state, event)
			}
		},
		ScheduleBackgroundCompact: func() {
			if spec.ScheduleCompact != nil {
				spec.ScheduleCompact(state)
			}
		},
		Logger: spec.Logger,
	})
	return state, nil
}
