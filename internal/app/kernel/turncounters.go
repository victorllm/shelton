package kernel

import (
	"sync/atomic"

	"shelton/internal/agent"
)

// TurnCounters aggregates terminal turn outcomes for /local/metrics.
type TurnCounters struct {
	completed      atomic.Uint64
	canceled       atomic.Uint64
	budgetExceeded atomic.Uint64
	failed         atomic.Uint64
	unknown        atomic.Uint64
}

// TurnStatusCounts is a read-only snapshot of TurnCounters.
type TurnStatusCounts struct {
	Completed      uint64
	Canceled       uint64
	BudgetExceeded uint64
	Failed         uint64
	Unknown        uint64
}

func (c *TurnCounters) Observe(status string) {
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

func (c *TurnCounters) Snapshot() TurnStatusCounts {
	if c == nil {
		return TurnStatusCounts{}
	}
	return TurnStatusCounts{
		Completed:      c.completed.Load(),
		Canceled:       c.canceled.Load(),
		BudgetExceeded: c.budgetExceeded.Load(),
		Failed:         c.failed.Load(),
		Unknown:        c.unknown.Load(),
	}
}
