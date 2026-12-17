package policy

import "time"

// Metrics receives bounded policy decision counters. Implementations must not
// use raw commands, paths, URLs or arguments as labels.
type Metrics interface {
	MismatchObserver
	ObservePolicyDecision(decision, risk, ruleID string)
	ObservePolicyApprovalWait(decision string, duration time.Duration)
	ObservePolicyHashMismatch(tool string)
}
