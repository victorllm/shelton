package model

import "time"

// AuditQuery narrows the read-only tool/approval audit view. Text fields are
// exact filters; no free-form SQL is accepted.
type AuditQuery struct {
	SessionID string
	ToolName  string
	Status    string
	Decision  string
	Since     time.Time
	Until     time.Time
	Limit     int
}

// Validate checks query bounds.
func (q AuditQuery) Validate() error {
	if q.Limit < 0 || q.Limit > 1000 {
		return NewError(CodeInvalidInput, "audit_query.validate", "limit must be between 0 and 1000")
	}
	if !q.Since.IsZero() && !q.Until.IsZero() && q.Since.After(q.Until) {
		return NewError(CodeInvalidInput, "audit_query.validate", "since must not be after until")
	}
	return nil
}

// PolicyDecisionRecord is the read-only projection of one canonical
// policy.decision audit row. It never carries raw commands, paths or arguments.
type PolicyDecisionRecord struct {
	ID                  string    `json:"decision_id"`
	CreatedAt           time.Time `json:"created_at"`
	SessionID           string    `json:"session_id,omitempty"`
	TurnID              string    `json:"turn_id,omitempty"`
	ToolCallID          string    `json:"tool_call_id,omitempty"`
	ToolName            string    `json:"tool_name,omitempty"`
	Toolset             string    `json:"toolset,omitempty"`
	Decision            string    `json:"decision"`
	RuleID              string    `json:"rule_id,omitempty"`
	ReasonCode          string    `json:"reason_code,omitempty"`
	Risk                string    `json:"risk,omitempty"`
	RequestHash         string    `json:"request_hash,omitempty"`
	ApprovalID          string    `json:"approval_id,omitempty"`
	BackendKind         string    `json:"backend_kind,omitempty"`
	ConfigRevision      uint64    `json:"config_revision,omitempty"`
	ToolSnapshotVersion uint64    `json:"tool_snapshot_version,omitempty"`
}

// AuditResult is one read-only audit page. All sections derive from canonical
// SQLite audit rows so CLI, Local API and Dashboard share one source of truth.
type AuditResult struct {
	ToolAudits      []ToolAuditRecord      `json:"tool_audits"`
	Approvals       []ApprovalRecord       `json:"approvals"`
	PolicyDecisions []PolicyDecisionRecord `json:"policy_decisions"`
	Limit           int                    `json:"limit"`
}
