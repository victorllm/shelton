package kernel

import (
	"context"
	"time"
)

// RecoverSessionQueue executes durable queue recovery and retention pruning.
func RecoverSessionQueue(ctx context.Context, now time.Time, retentionDays int,
	recover func(ctx context.Context, at time.Time) (int, error),
	prune func(ctx context.Context, before time.Time) error,
	onInterrupted func(count int),
) error {
	interrupted, err := recover(ctx, now)
	if err != nil {
		return err
	}
	if interrupted > 0 && onInterrupted != nil {
		onInterrupted(interrupted)
	}
	if retentionDays <= 0 {
		retentionDays = 30
	}
	return prune(ctx, now.AddDate(0, 0, -retentionDays))
}
