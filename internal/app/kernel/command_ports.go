package kernel

import "context"

// CommandPlane is the consumer-side port for the local command plane. It uses
// neutral result fields so kernel never depends on localapi transport DTOs.
type CommandPlane interface {
	Command(ctx context.Context, key, text string, queue bool) (CommandPlaneResult, error)
}

// CommandPlaneResult is the transport-neutral output of one command request.
type CommandPlaneResult struct {
	Key          string
	SessionID    string
	Outcome      string
	Name         string
	Text         string
	Rejection    string
	ErrorCode    string
	QueueMode    bool
	Queued       bool
	RetryAfterMS int64
}

// CommandPlaneProvider lazily supplies the command plane for one service.
type CommandPlaneProvider interface {
	CommandPlane() (CommandPlane, error)
}

// PublicSessionIDResolver resolves the stable public session id for a key.
type PublicSessionIDResolver interface {
	PublicSessionID(ctx context.Context, key string) (string, error)
}
