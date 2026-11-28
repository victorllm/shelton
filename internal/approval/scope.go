package approval

import "context"

type sessionKey struct{}

// WithSession attaches a session id to ctx. Tool execution sets this before
// calling tools so "session" approvals apply only to that session. A request
// without a session id cannot resolve as session-scoped.
func WithSession(ctx context.Context, sessionID string) context.Context {
	if ctx == nil {
		return ctx
	}
	return context.WithValue(ctx, sessionKey{}, sessionID)
}

// SessionFromContext returns the session id attached by WithSession, or "".
func SessionFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	sessionID, _ := ctx.Value(sessionKey{}).(string)
	return sessionID
}
