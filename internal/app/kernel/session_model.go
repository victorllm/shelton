package kernel

import (
	"context"
	"log/slog"
	"strings"

	"shelton/internal/agent"
	"shelton/internal/model"
	"shelton/internal/session"
)

type SwitchModelSpec struct {
	Key               string
	ModelSpec         string
	Slog              *slog.Logger
	ResolveSession    func(ctx context.Context, key string) (*SessionRuntimeState, error)
	LookupSession     func(key string) *SessionRuntimeState
	ResolveModel      func(spec string) error
	NewRunner         func(state *SessionRuntimeState, modelSpec string) (*agent.Runner, error)
	SetSessionModel   func(ctx context.Context, sessionID, modelSpec string) error
	SwapRunner        func(state *SessionRuntimeState, runner *agent.Runner) error
	RecordModelChange func(sessionID, conversationID, from, to string)
}

func SwitchModel(ctx context.Context, spec SwitchModelSpec) (string, error) {
	modelSpec := strings.TrimSpace(spec.ModelSpec)
	if modelSpec == "" {
		return "", model.NewError(model.CodeInvalidInput, "app.runtime.model", "model is empty")
	}
	managed, err := spec.ResolveSession(ctx, spec.Key)
	if err != nil {
		return "", err
	}
	managed.Lock()
	defer managed.Unlock()
	managed.SetSwitching(true)
	defer managed.SetSwitching(false)
	if spec.LookupSession(spec.Key) != managed {
		return "", model.NewError(model.CodeConflict, "app.runtime.model", "session was replaced; retry")
	}
	if managed.Actor().State() != session.StateIdle || managed.Actor().Pending() > 0 {
		return "", model.NewError(model.CodeConflict, "app.runtime.model",
			"cannot switch model while a turn is running or queued")
	}
	previous := managed.CurrentModel()
	if modelSpec == previous {
		return previous, nil
	}
	if spec.ResolveModel != nil {
		if err := spec.ResolveModel(modelSpec); err != nil {
			return "", err
		}
	}
	runner, err := spec.NewRunner(managed, modelSpec)
	if err != nil {
		return "", err
	}
	sessionID := managed.Actor().SessionID()
	if err := spec.SetSessionModel(ctx, sessionID, modelSpec); err != nil {
		return "", err
	}
	if err := spec.SwapRunner(managed, runner); err != nil {
		if restoreErr := spec.SetSessionModel(ctx, sessionID, previous); restoreErr != nil && spec.Slog != nil {
			spec.Slog.Warn("restore session model after failed switch", slog.Any("error", restoreErr))
		}
		return "", err
	}
	managed.SetRunner(runner)
	managed.SetModel(modelSpec)
	if spec.RecordModelChange != nil {
		spec.RecordModelChange(sessionID, managed.ConversationID(), previous, modelSpec)
	}
	return modelSpec, nil
}
