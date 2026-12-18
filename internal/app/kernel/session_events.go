package kernel

import (
	"context"

	"shelton/internal/contract"
)

// InterruptSession interrupts the live actor for key and reports whether a
// running turn was interrupted. Subagent cancellation is an app adapter hook.
func (r *Runtime) InterruptSession(ctx context.Context, key string,
	resolve func(ctx context.Context, key string) (*SessionRuntimeState, error),
	cancelSubagents func(conversationID string),
) (bool, error) {
	managed, err := resolve(ctx, key)
	if err != nil {
		return false, err
	}
	interrupted := managed.Actor().Interrupt()
	if interrupted && cancelSubagents != nil {
		cancelSubagents(managed.ConversationID())
	}
	return interrupted, nil
}

// SubscribeSession returns a raw session event stream after a session
// operation check under the session lifecycle read lock.
func (r *Runtime) SubscribeSession(ctx context.Context, key string,
	resolve func(ctx context.Context, key string) (*SessionRuntimeState, error),
	checkOperation func(op, key string, state *SessionRuntimeState) error,
) (contract.ModelEventStream, error) {
	managed, err := resolve(ctx, key)
	if err != nil {
		return nil, err
	}
	managed.RLock()
	defer managed.RUnlock()
	if checkOperation != nil {
		if err := checkOperation("app.runtime.subscribe", key, managed); err != nil {
			return nil, err
		}
	}
	return managed.Events().Subscribe(), nil
}
