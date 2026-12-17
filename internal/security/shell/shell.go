// Package shell provides pure shell command risk classification. It knows
// nothing about approval UI, policy decisions, or execution and is safe to
// use from policy evaluators and defense-in-depth checks.
package shell

import "strings"

// Risk is the classification of one shell command.
type Risk string

const (
	RiskSafe      Risk = "safe"
	RiskDangerous Risk = "dangerous"
	RiskBlocked   Risk = "blocked"
)

// ReasonCode is a stable identifier for one classification rule.
type ReasonCode string

const (
	ReasonRootDelete        ReasonCode = "root_delete"
	ReasonNoPreserveRoot    ReasonCode = "no_preserve_root"
	ReasonForkBomb          ReasonCode = "fork_bomb"
	ReasonFilesystemFormat  ReasonCode = "filesystem_format"
	ReasonBlockDeviceWrite  ReasonCode = "block_device_write"
	ReasonRecursiveDelete   ReasonCode = "recursive_delete"
	ReasonRootPathDelete    ReasonCode = "root_path_delete"
	ReasonPermissionChange  ReasonCode = "permission_change"
	ReasonDiskOperation     ReasonCode = "disk_operation"
	ReasonDestructiveSQL    ReasonCode = "destructive_sql"
	ReasonSensitivePath     ReasonCode = "sensitive_path"
	ReasonSensitiveWorkdir  ReasonCode = "sensitive_workdir"
	ReasonServiceControl    ReasonCode = "service_control"
	ReasonKillAll           ReasonCode = "kill_all"
	ReasonInterpreter       ReasonCode = "interpreter_execution"
	ReasonPipeToShell       ReasonCode = "pipe_to_shell"
	ReasonProcessSubstitute ReasonCode = "process_substitution"
	ReasonIndirectDelete    ReasonCode = "indirect_delete"
	ReasonInPlaceEdit       ReasonCode = "in_place_edit"
	ReasonPrivilege         ReasonCode = "privilege_escalation"
	ReasonSelfTermination   ReasonCode = "self_termination"
	ReasonBackgroundGateway ReasonCode = "background_gateway"
	ReasonToolApproval      ReasonCode = "tool_approval"
	ReasonPolicy            ReasonCode = "policy_rule"
)

// Reason is one human-readable explanation for a risk assessment.
type Reason struct {
	Code        ReasonCode `json:"code"`
	Description string     `json:"description"`
}

// Assessment is the classifier's verdict for one command.
type Assessment struct {
	Risk    Risk     `json:"risk"`
	Reasons []Reason `json:"reasons,omitempty"`
}

// Blocked reports whether the command matched the hard blacklist.
func (a Assessment) Blocked() bool { return a.Risk == RiskBlocked }

// RequiresApproval reports whether the command should be confirmed before it
// runs. Blocked commands never reach approval.
func (a Assessment) RequiresApproval() bool { return a.Risk == RiskDangerous }

// Summary renders the reasons for a tool error or log line without exposing
// the command itself.
func (a Assessment) Summary() string {
	if len(a.Reasons) == 0 {
		return string(a.Risk)
	}
	parts := make([]string, 0, len(a.Reasons))
	for _, reason := range a.Reasons {
		if reason.Description != "" {
			parts = append(parts, reason.Description)
			continue
		}
		parts = append(parts, string(reason.Code))
	}
	return strings.Join(parts, "; ")
}
