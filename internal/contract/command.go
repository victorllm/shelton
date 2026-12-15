package contract

import "context"

type CommandOutcome string

const (
	CommandHandled  CommandOutcome = "handled"
	CommandMessage  CommandOutcome = "message"
	CommandSkill    CommandOutcome = "skill"
	CommandRejected CommandOutcome = "rejected"
)

type CommandRequest struct {
	Session     SessionRef
	Text        string
	Queue       bool
	Source      string
	PrivateOnly bool
	Attachments []string
}

type CommandResult struct {
	Outcome   CommandOutcome
	Text      string
	Name      string
	Rejection string
	// ID is the stable public session id.
	ID string
	// SessionID is the legacy active-segment id retained for internal callers.
	SessionID    string
	QueueMode    bool
	Queued       bool
	ErrorCode    string
	RetryAfterMS int64
}

type CommandService interface {
	Execute(ctx context.Context, request CommandRequest) (CommandResult, error)
}
