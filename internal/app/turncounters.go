package app

import (
	"sync/atomic"

	"shelton/internal/agent"
)

// turnCounters aggregates terminal turn outcomes for /local/metrics. The
// labels exposed by the metric are the frozen TurnStatus values plus an
// "unknown" bucket, so no user-controlled string ever becomes a label.
type turnCounters struct {
	completed      atomic.Uint64
	canceled       atomic.Uint64
	budgetExceeded atomic.Uint64
	failed         atomic.Uint64
	unknown        atomic.Uint64
}

// turnStatusCounts is a read-only snapshot of turnCounters.
type turnStatusCounts struct {
	Completed      uint64
	Canceled       uint64
	BudgetExceeded uint64
	Failed         uint64
	Unknown        uint64
}

func (c *turnCounters) observe(status string) {
	if c == nil {
		return
	}
	switch agent.TurnStatus(status) {
	case agent.TurnStatusCompleted:
		c.completed.Add(1)
	case agent.TurnStatusCanceled:
		c.canceled.Add(1)
	case agent.TurnStatusBudgetExceeded:
		c.budgetExceeded.Add(1)
	case agent.TurnStatusFailed:
		c.failed.Add(1)
	default:
		c.unknown.Add(1)
	}
}

func (c *turnCounters) snapshot() turnStatusCounts {
	if c == nil {
		return turnStatusCounts{}
	}
	return turnStatusCounts{
		Completed:      c.completed.Load(),
		Canceled:       c.canceled.Load(),
		BudgetExceeded: c.budgetExceeded.Load(),
		Failed:         c.failed.Load(),
		Unknown:        c.unknown.Load(),
	}
}
