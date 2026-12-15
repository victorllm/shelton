package localplane

import "context"

// Effect carries per-call command side effects back to the transport adapter.
type Effect struct {
	SessionID string
	QueueMode *bool
	Queued    bool
}

type effectKey struct{}

func WithEffect(ctx context.Context, effect *Effect) context.Context {
	return context.WithValue(ctx, effectKey{}, effect)
}

func EffectFromContext(ctx context.Context) *Effect {
	effect, _ := ctx.Value(effectKey{}).(*Effect)
	return effect
}
