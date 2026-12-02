package cron

import (
	"context"
	"fmt"
	"strings"

	"shelton/internal/model"
)

// RunDeliverer is the optional durable-delivery extension of Deliverer. The
// gateway control plane needs the job and run identity to derive a stable
// outbox idempotency key and delivery route. Implementations must enqueue the
// result and must not call a platform adapter directly. Engines fall back to
// Deliverer when the configured deliverer does not implement this interface.
type RunDeliverer interface {
	DeliverRun(ctx context.Context, job model.CronJob, run model.CronRun, text string) error
}

// DeliveryText formats the user-visible result of a finished run. It is shared
// by live delivery and startup recovery so a re-enqueued run has the same
// content as the original attempt.
func DeliveryText(job model.CronJob, status model.CronRunStatus, output, errText string) string {
	text := strings.TrimSpace(output)
	if errText != "" {
		if text != "" {
			text += "\n\n"
		}
		text += fmt.Sprintf("cron job %q failed (%s): %s", job.Name, status, errText)
	}
	if text == "" {
		text = fmt.Sprintf("cron job %q finished with status %s", job.Name, status)
	}
	return text
}
