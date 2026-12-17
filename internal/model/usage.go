package model

import (
	"fmt"
	"strings"
	"time"
)

// UsageRecord is one model-call usage sample. Session totals are maintained
// separately in sessions; a record is the durable per-call history used for
// day/week/month and per-model aggregation.
type UsageRecord struct {
	SessionID string    `json:"session_id"`
	Provider  string    `json:"provider,omitempty"`
	Model     string    `json:"model,omitempty"`
	Usage     Usage     `json:"usage"`
	LatencyMS int64     `json:"latency_ms"`
	CreatedAt time.Time `json:"created_at"`
}

// Validate checks the identity and counter fields of a usage record.
func (r UsageRecord) Validate() error {
	if strings.TrimSpace(r.SessionID) == "" {
		return NewError(CodeInvalidInput, "usage_record.validate", "session id is empty")
	}
	if err := r.Usage.Validate(); err != nil {
		return err
	}
	if r.LatencyMS < 0 {
		return NewError(CodeInvalidInput, "usage_record.validate", "latency must be non-negative")
	}
	return nil
}

// UsageFilter narrows a usage query. Since is inclusive and Until is
// exclusive; zero values leave a bound open. SessionID and Model match
// exactly when set.
type UsageFilter struct {
	Since     *time.Time `json:"since,omitempty"`
	Until     *time.Time `json:"until,omitempty"`
	SessionID string     `json:"session_id,omitempty"`
	Model     string     `json:"model,omitempty"`
}

// Validate checks the time range and trims filters.
func (f UsageFilter) Validate() error {
	if f.Since != nil && f.Until != nil && !f.Since.Before(*f.Until) {
		return NewError(CodeInvalidInput, "usage_filter.validate",
			"since must be earlier than until")
	}
	return nil
}

// UsageGroup is one aggregate bucket keyed by model, session or day.
type UsageGroup struct {
	Key   string `json:"key"`
	Calls int    `json:"calls"`
	Usage Usage  `json:"usage"`
}

// UsageSummary is the result of one usage query.
type UsageSummary struct {
	Calls     int          `json:"calls"`
	Usage     Usage        `json:"usage"`
	ByModel   []UsageGroup `json:"by_model"`
	BySession []UsageGroup `json:"by_session"`
	ByDay     []UsageGroup `json:"by_day"`
}

// ToolAuditRecord is one redacted, bounded audit entry for an executed tool
// call. It is intentionally not the tool payload; arguments and results are
// previews so the audit trail never stores secrets or huge output.
type ToolAuditRecord struct {
	SessionID           string    `json:"session_id"`
	TurnID              string    `json:"turn_id,omitempty"`
	ToolCallID          string    `json:"tool_call_id"`
	ToolName            string    `json:"tool_name"`
	ArgsRedacted        string    `json:"args_redacted,omitempty"`
	ResultSummary       string    `json:"result_summary,omitempty"`
	Status              string    `json:"status"`
	DurationMS          int64     `json:"duration_ms"`
	ApprovalID          string    `json:"approval_id,omitempty"`
	DecisionID          string    `json:"decision_id,omitempty"`
	ConfigRevision      uint64    `json:"config_revision,omitempty"`
	ToolSnapshotVersion uint64    `json:"tool_snapshot_version,omitempty"`
	RuntimeStartedAt    time.Time `json:"runtime_started_at,omitempty"`
	CreatedAt           time.Time `json:"created_at"`
}

// ValidToolAuditStatus reports whether status is a known terminal tool state.
func ValidToolAuditStatus(status string) bool {
	switch status {
	case "ok", "error", "canceled":
		return true
	default:
		return false
	}
}

// Validate checks the minimum fields needed to trace a tool call.
func (r ToolAuditRecord) Validate() error {
	if strings.TrimSpace(r.SessionID) == "" {
		return NewError(CodeInvalidInput, "tool_audit.validate", "session id is empty")
	}
	if strings.TrimSpace(r.ToolCallID) == "" {
		return NewError(CodeInvalidInput, "tool_audit.validate", "tool call id is empty")
	}
	if strings.TrimSpace(r.ToolName) == "" {
		return NewError(CodeInvalidInput, "tool_audit.validate", "tool name is empty")
	}
	if !ValidToolAuditStatus(r.Status) {
		return NewError(CodeInvalidInput, "tool_audit.validate",
			fmt.Sprintf("invalid tool audit status %q", r.Status))
	}
	if r.DurationMS < 0 {
		return NewError(CodeInvalidInput, "tool_audit.validate", "duration must be non-negative")
	}
	return nil
}

// ApprovalRecord is the persisted form of one approval request. The store
// package cannot import approval, so app converts approval.Record into this
// model type.
type ApprovalRecord struct {
	ID             string    `json:"id"`
	SessionID      string    `json:"session_id,omitempty"`
	TurnID         string    `json:"turn_id,omitempty"`
	ToolCallID     string    `json:"tool_call_id,omitempty"`
	ToolName       string    `json:"tool_name,omitempty"`
	CommandSummary string    `json:"command_summary,omitempty"`
	Risk           string    `json:"risk,omitempty"`
	Decision       string    `json:"decision,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	ResolvedAt     time.Time `json:"resolved_at"`
}

// Validate checks the approval identity.
func (r ApprovalRecord) Validate() error {
	if strings.TrimSpace(r.ID) == "" {
		return NewError(CodeInvalidInput, "approval_record.validate", "approval id is empty")
	}
	return nil
}
