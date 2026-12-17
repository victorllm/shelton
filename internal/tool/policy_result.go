package tool

import (
	"context"
	"sync"

	"shelton/internal/policy"
)

// PolicyResult is the policy outcome attached to one tool invocation. Runner
// uses it to link tool_audit.decision_id and approval_id to canonical policy
// and approval audit rows.
type PolicyResult struct {
	DecisionID string
	ApprovalID string
	RuleID     string
	Kind       policy.DecisionKind
	Code       string
}

// PolicyResultHolder is a concurrency-safe slot placed in the tool execution
// context before Registry.Invoke. Registry records the authoritative decision;
// Runner reads it after execution, including denied/blocked calls.
type PolicyResultHolder struct {
	mu     sync.Mutex
	result PolicyResult
	set    bool
}

// Get returns the recorded policy result, if any.
func (h *PolicyResultHolder) Get() PolicyResult {
	if h == nil {
		return PolicyResult{}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.result
}

func (h *PolicyResultHolder) setResult(result PolicyResult) {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.result = result
	h.set = true
	h.mu.Unlock()
}

type policyResultKey struct{}

// WithPolicyResultHolder attaches a result slot to ctx.
func WithPolicyResultHolder(ctx context.Context) (context.Context, *PolicyResultHolder) {
	if ctx == nil {
		ctx = context.Background()
	}
	holder := &PolicyResultHolder{}
	return context.WithValue(ctx, policyResultKey{}, holder), holder
}

func recordPolicyResult(ctx context.Context, decision policy.Decision) {
	if ctx == nil {
		return
	}
	holder, _ := ctx.Value(policyResultKey{}).(*PolicyResultHolder)
	if holder == nil {
		return
	}
	holder.setResult(PolicyResult{
		DecisionID: decision.DecisionID, ApprovalID: decision.ApprovalID,
		RuleID: decision.RuleID, Kind: decision.Kind, Code: decision.Code,
	})
}

// AuditVersions carries immutable turn audit metadata into tool invocation.
type AuditVersions struct {
	ConfigRevision      uint64
	ToolSnapshotVersion uint64
}

type auditVersionsKey struct{}

// WithAuditVersions attaches turn audit versions to ctx.
func WithAuditVersions(ctx context.Context, versions AuditVersions) context.Context {
	if ctx == nil {
		return ctx
	}
	return context.WithValue(ctx, auditVersionsKey{}, versions)
}

// AuditVersionsFromContext returns attached turn audit versions.
func AuditVersionsFromContext(ctx context.Context) AuditVersions {
	if ctx == nil {
		return AuditVersions{}
	}
	versions, _ := ctx.Value(auditVersionsKey{}).(AuditVersions)
	return versions
}
