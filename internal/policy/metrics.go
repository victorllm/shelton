package policy

import "time"

// Metrics receives bounded policy counters. Implementations must not use raw
// commands, paths, URLs or arguments as labels.
type Metrics interface {
	ObservePolicyDecision(decision, risk, ruleID string)
	ObservePolicyApprovalWait(decision string, duration time.Duration)
	ObservePolicyHashMismatch(tool string)
	ObservePolicyMismatch(tool, primary, baseline string)
}
