package policy

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"strings"

	"shelton/internal/security/shell"
)

// ApprovalRuleAction is the deterministic effect of one configured approval
// policy rule.
type ApprovalRuleAction string

const (
	ApprovalRuleAllow   ApprovalRuleAction = "allow"
	ApprovalRuleDeny    ApprovalRuleAction = "deny"
	ApprovalRuleRequire ApprovalRuleAction = "require"
)

// ApprovalRule is the policy-owned form of approvals.policy. It never lives in
// the approval UI service: the policy engine evaluates it before any prompt.
type ApprovalRule struct {
	Name          string
	Tool          string
	CommandPrefix string
	CommandGlob   string
	CwdPrefix     string
	Action        ApprovalRuleAction
}

// Validate checks one rule.
func (r ApprovalRule) Validate() error {
	if strings.TrimSpace(r.Tool) == "" {
		return fmt.Errorf("approval policy tool is empty")
	}
	if _, err := path.Match(strings.TrimSpace(r.Tool), "probe"); err != nil {
		return fmt.Errorf("approval policy tool glob: %w", err)
	}
	switch r.Action {
	case ApprovalRuleAllow, ApprovalRuleDeny, ApprovalRuleRequire:
	default:
		return fmt.Errorf("unsupported approval policy action %q", r.Action)
	}
	if r.CommandPrefix != "" && r.CommandGlob != "" {
		return fmt.Errorf("approval policy %q sets both command prefix and glob", r.Name)
	}
	if r.CommandGlob != "" {
		if _, err := path.Match(strings.TrimSpace(r.CommandGlob), "probe"); err != nil {
			return fmt.Errorf("approval policy command glob: %w", err)
		}
	}
	if r.CwdPrefix != "" && !filepath.IsAbs(r.CwdPrefix) {
		return fmt.Errorf("approval policy cwd prefix must be absolute")
	}
	return nil
}

func (r ApprovalRule) matches(tool, command, cwd string) bool {
	if matched, _ := path.Match(strings.TrimSpace(r.Tool), tool); !matched {
		return false
	}
	if r.CommandPrefix != "" {
		if command == "" || !strings.HasPrefix(command, r.CommandPrefix) {
			return false
		}
	}
	if r.CommandGlob != "" {
		if command == "" {
			return false
		}
		if matched, _ := path.Match(strings.TrimSpace(r.CommandGlob), command); !matched {
			return false
		}
	}
	if r.CwdPrefix != "" {
		prefix := filepath.Clean(r.CwdPrefix)
		value := filepath.Clean(cwd)
		if value != prefix && !strings.HasPrefix(value, prefix+string(filepath.Separator)) {
			return false
		}
	}
	return true
}

func approvalRuleID(rule ApprovalRule) string {
	name := strings.TrimSpace(rule.Name)
	if name == "" {
		name = string(rule.Action)
	}
	return "approval.rule:" + name
}

func matchApprovalRules(rules []ApprovalRule, tool, command, cwd string) (ApprovalRule, bool) {
	var deny, require, allow ApprovalRule
	var hasDeny, hasRequire, hasAllow bool
	for _, rule := range rules {
		if !rule.matches(tool, command, cwd) {
			continue
		}
		switch rule.Action {
		case ApprovalRuleDeny:
			if !hasDeny {
				deny, hasDeny = rule, true
			}
		case ApprovalRuleRequire:
			if !hasRequire {
				require, hasRequire = rule, true
			}
		case ApprovalRuleAllow:
			if !hasAllow {
				allow, hasAllow = rule, true
			}
		}
	}
	switch {
	case hasDeny:
		return deny, true
	case hasRequire:
		return require, true
	case hasAllow:
		return allow, true
	default:
		return ApprovalRule{}, false
	}
}

// ApprovalPolicyEvaluator owns approvals.policy, command allowlist, mode off
// and headless rules. It never talks to a UI and never inspects a Broker.
type ApprovalPolicyEvaluator struct {
	Mode             string
	HeadlessMode     string // deny | allow_safe
	CommandAllowlist []string
	Rules            []ApprovalRule
}

// Evaluate implements RuleEvaluator.
func (e ApprovalPolicyEvaluator) Evaluate(ctx context.Context, request PolicyRequest) ([]Constraint, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if rule, matched := matchApprovalRules(e.Rules, request.ToolName, request.Resources.Command, request.Resources.Cwd); matched {
		ruleID := approvalRuleID(rule)
		switch rule.Action {
		case ApprovalRuleDeny:
			return []Constraint{{
				Kind: ConstraintDeny, RuleID: ruleID, Code: "POLICY_DENIED",
				Risk: RiskDangerous, Reason: "approval policy denied the request",
			}}, nil
		case ApprovalRuleRequire:
			return []Constraint{{
				Kind: ConstraintRequireApproval, RuleID: ruleID, Code: "APPROVAL_REQUIRED",
				Risk: RiskDangerous, Reason: "approval policy requires an interactive approval",
			}}, nil
		case ApprovalRuleAllow:
			return []Constraint{{
				Kind: ConstraintAllow, RuleID: ruleID, Risk: RiskSafe,
				Reason: "approval policy allowed the request", WaiveApproval: true,
			}}, nil
		}
	}
	if request.Scope.Headless {
		mode := strings.ToLower(strings.TrimSpace(e.HeadlessMode))
		if mode == "" {
			mode = "deny"
		}
		if mode == "allow_safe" {
			if e.commandAllowlisted(request.Resources.Command) {
				return []Constraint{{
					Kind: ConstraintAllow, RuleID: "approval.headless_allowlist", Risk: RiskSafe,
					Reason: "command is on the headless allowlist", WaiveApproval: true,
				}}, nil
			}
			// Server-supplied MCP annotations are untrusted and never qualify
			// as read-only here.
			if request.Resources.MCP == nil && request.Descriptor.ReadOnly {
				return []Constraint{{
					Kind: ConstraintAllow, RuleID: "approval.headless_readonly", Risk: RiskSafe,
					Reason: "read-only built-in tool is allowed in headless mode", WaiveApproval: true,
				}}, nil
			}
		}
		if e.wouldRequireApproval(request) {
			return []Constraint{{
				Kind: ConstraintDeny, RuleID: "approval.headless_deny", Code: "APPROVAL_REQUIRED",
				Risk: RiskDangerous, Reason: "operation requires approval in headless mode",
			}}, nil
		}
		return nil, nil
	}
	if e.commandAllowlisted(request.Resources.Command) {
		return []Constraint{{
			Kind: ConstraintAllow, RuleID: "approval.command_allowlist", Risk: RiskSafe,
			Reason: "command is on the configured allowlist", WaiveApproval: true,
		}}, nil
	}
	if strings.EqualFold(strings.TrimSpace(e.Mode), "off") {
		return []Constraint{{
			Kind: ConstraintAllow, RuleID: "approval.mode_off", Risk: RiskSafe,
			Reason: "approval mode is off", WaiveApproval: true,
		}}, nil
	}
	return nil, nil
}

func (e ApprovalPolicyEvaluator) commandAllowlisted(command string) bool {
	command = strings.TrimSpace(command)
	if command == "" {
		return false
	}
	for _, allowed := range e.CommandAllowlist {
		if strings.TrimSpace(allowed) == command {
			return true
		}
	}
	return false
}

func (e ApprovalPolicyEvaluator) wouldRequireApproval(request PolicyRequest) bool {
	if request.Resources.MCP != nil {
		return true
	}
	if hasResourceKind(request.Descriptor, "command") {
		if shell.AssessInDir(request.Resources.Command, request.Resources.Cwd).RequiresApproval() {
			return true
		}
	}
	return request.Descriptor.Destructive && !request.Descriptor.ReadOnly
}

// MCPPolicyEvaluator owns the default-deny posture for remote MCP calls.
// Server-supplied readOnly/destructive hints are untrusted and only add
// restrictions; they cannot create an allow decision.
type MCPPolicyEvaluator struct {
	AllowedServers         []string
	DeniedServers          []string
	AllowUntrustedReadOnly bool // opt-in only; false in production defaults
}

// Evaluate implements RuleEvaluator.
func (e MCPPolicyEvaluator) Evaluate(ctx context.Context, request PolicyRequest) ([]Constraint, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !hasResourceKind(request.Descriptor, "mcp_tool") && request.Resources.MCP == nil {
		return nil, nil
	}
	ref := request.Resources.MCP
	if ref == nil || strings.TrimSpace(ref.Server) == "" || strings.TrimSpace(ref.Tool) == "" {
		return []Constraint{{
			Kind: ConstraintDeny, RuleID: "mcp.invalid_target", Code: "INVALID_ARGUMENTS",
			Risk: RiskDangerous, Reason: "MCP call is missing server or tool facts",
		}}, nil
	}
	for _, denied := range e.DeniedServers {
		if strings.TrimSpace(denied) == ref.Server {
			return []Constraint{{
				Kind: ConstraintDeny, RuleID: "mcp.server_denied", Code: "POLICY_DENIED",
				Risk: RiskDangerous, Reason: "MCP server is denied by policy",
			}}, nil
		}
	}
	if len(e.AllowedServers) > 0 {
		allowed := false
		for _, server := range e.AllowedServers {
			if strings.TrimSpace(server) == ref.Server {
				allowed = true
				break
			}
		}
		if !allowed {
			return []Constraint{{
				Kind: ConstraintDeny, RuleID: "mcp.server_not_allowed", Code: "POLICY_DENIED",
				Risk: RiskDangerous, Reason: "MCP server is not allowed by policy",
			}}, nil
		}
	}
	trustedReadOnly := e.AllowUntrustedReadOnly && !ref.Untrusted && ref.ReadOnly && !ref.Destructive
	if request.Scope.Headless {
		if trustedReadOnly {
			return []Constraint{{
				Kind: ConstraintAllow, RuleID: "mcp.headless_readonly", Risk: RiskSafe,
				Reason: "trusted read-only MCP tool is allowed in headless mode", WaiveApproval: true,
			}}, nil
		}
		return []Constraint{{
			Kind: ConstraintDeny, RuleID: "mcp.headless_deny", Code: "APPROVAL_REQUIRED",
			Risk: RiskDangerous, Reason: "MCP tool calls require approval in headless mode",
		}}, nil
	}
	reason := "MCP tool call requires approval"
	if ref.Destructive {
		reason = "MCP tool declares destructive behavior and requires approval"
	}
	return []Constraint{{
		Kind: ConstraintRequireApproval, RuleID: "mcp.call", Code: "APPROVAL_REQUIRED",
		Risk: RiskDangerous, Reason: reason,
	}}, nil
}

var _ RuleEvaluator = ApprovalPolicyEvaluator{}
var _ RuleEvaluator = MCPPolicyEvaluator{}
