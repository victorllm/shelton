package kernel

import (
	"context"

	"shelton/internal/contract"
)

// QueueStore exposes durable queue status to the kernel runtime.
type QueueStore interface {
	QueueStatus(ctx context.Context, key string, limit int) (contract.QueueStatus, error)
}
