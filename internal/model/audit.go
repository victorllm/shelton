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

// AuditResult is one read-only audit page.
type AuditResult struct {
	ToolAudits []ToolAuditRecord `json:"tool_audits"`
	Approvals  []ApprovalRecord  `json:"approvals"`
	Limit      int               `json:"limit"`
}
