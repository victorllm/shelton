package session

import (
	"context"

	"shelton/internal/model"
)

// QueuedSubmission is one restored durable queue item.
type QueuedSubmission struct {
	ID          string
	Text        string
	Attachments []model.ContentPart
}

// QueueStore persists actor queue entries. A nil store keeps the original
// in-memory mailbox behavior.
type QueueStore interface {
	Enqueue(ctx context.Context, text string, attachments []model.ContentPart) (string, error)
	Claim(ctx context.Context, id string) error
	Finish(ctx context.Context, id string, state model.SessionQueueState, errorCode, errorSummary string) error
}
