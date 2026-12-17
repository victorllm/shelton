package policy

import (
	"context"
	"log/slog"
	"strings"

	"shelton/internal/security/shell"
)

// RolloutMode selects how the v1.37 policy migration is enforced. It is a
// migration control; enforce is the steady state.
type RolloutMode string

const (
	RolloutLegacy  RolloutMode = "legacy"
	RolloutShadow  RolloutMode = "shadow"
	RolloutEnforce RolloutMode = "enforce"
)

// ParseRolloutMode normalizes the configured rollout switch. Unknown/empty
// values select enforce so a typo cannot disable the authoritative engine.
func ParseRolloutMode(raw string) RolloutMode {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "legacy":
		return RolloutLegacy
	case "shadow":
		return RolloutShadow
	default:
		return RolloutEnforce
	}
}

// MismatchObserver records shadow comparisons without receiving raw commands,
// paths or arguments.
type MismatchObserver interface {
	ObservePolicyMismatch(tool, primary, baseline string)
}

// LegacyBaselineEvaluator reproduces the pre-v1.37 policy decision semantics:
// shell risk plus approval broker policy/allowlist/headless/mode rules, MCP
// default approval, and no policy-layer path/web checks. It exists only for
// rollback and shadow comparison during the v1.37 migration.
type LegacyBaselineEvaluator struct {
	Mode             string
	HeadlessMode     string
	CommandAllowlist []string
	Rules            []ApprovalRule
}

// Evaluate implements RuleEvaluator.
func (e LegacyBaselineEvaluator) Evaluate(ctx context.Context, request PolicyRequest) ([]Constraint, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if hasResourceKind(request.Descriptor, "command") {
		return e.evaluateShell(request), nil
	}
	if request.Resources.MCP != nil || hasResourceKind(request.Descriptor, "mcp_tool") {
		return e.evaluateMCP(request), nil
	}
	// Pre-v1.37 file/memory/skills/cron/process/delegate tools had no policy
	// gate; execution-time guards were their only boundary.
	return []Constraint{{
		Kind: ConstraintAllow, RuleID: "legacy.passthrough", Risk: RiskSafe,
		Reason: "legacy policy did not evaluate this capability",
	}}, nil
}

func (e LegacyBaselineEvaluator) evaluateShell(request PolicyRequest) []Constraint {
	assessment := shell.AssessInDir(request.Resources.Command, request.Resources.Cwd)
	if assessment.Risk == shell.RiskBlocked {
		return []Constraint{{
			Kind: ConstraintBlocked, RuleID: "legacy.shell.hard_block", Code: "COMMAND_BLOCKED",
			Risk: RiskBlocked, Reason: assessment.Summary(),
		}}
	}
	if rule, matched := matchApprovalRules(e.Rules, request.ToolName, request.Resources.Command, request.Resources.Cwd); matched {
		return e.ruleConstraint(rule, request.Scope.Headless)
	}
	if assessment.Risk == shell.RiskSafe {
		return []Constraint{{
			Kind: ConstraintAllow, RuleID: "legacy.shell.safe", Risk: RiskSafe,
			Reason: "command does not require approval",
		}}
	}
	if request.Scope.Headless {
		if e.headlessMode() == "allow_safe" && e.commandAllowlisted(request.Resources.Command) {
			return []Constraint{{
				Kind: ConstraintAllow, RuleID: "legacy.headless_allowlist", Risk: RiskSafe,
				Reason: "command is on the headless allowlist", WaiveApproval: true,
			}}
		}
		return []Constraint{{
			Kind: ConstraintDeny, RuleID: "legacy.headless_deny", Code: "APPROVAL_REQUIRED",
			Risk: RiskDangerous, Reason: "command requires approval in headless mode",
		}}
	}
	if strings.EqualFold(strings.TrimSpace(e.Mode), "off") {
		return []Constraint{{
			Kind: ConstraintAllow, RuleID: "legacy.mode_off", Risk: RiskSafe,
			Reason: "approval mode is off", WaiveApproval: true,
		}}
	}
	if e.commandAllowlisted(request.Resources.Command) {
		return []Constraint{{
			Kind: ConstraintAllow, RuleID: "legacy.allowlist", Risk: RiskSafe,
			Reason: "command is allowlisted", WaiveApproval: true,
		}}
	}
	return []Constraint{{
		Kind: ConstraintRequireApproval, RuleID: "legacy.shell.approval", Code: "APPROVAL_REQUIRED",
		Risk: RiskDangerous, Reason: assessment.Summary(), WaivableByIsolation: true,
	}}
}

func (e LegacyBaselineEvaluator) evaluateMCP(request PolicyRequest) []Constraint {
	ref := request.Resources.MCP
	if rule, matched := matchApprovalRules(e.Rules, request.ToolName, "", ""); matched {
		return e.ruleConstraint(rule, request.Scope.Headless)
	}
	if request.Scope.Headless {
		if e.headlessMode() == "allow_safe" && ref != nil && ref.ReadOnly {
			return []Constraint{{
				Kind: ConstraintAllow, RuleID: "legacy.mcp.headless_readonly", Risk: RiskSafe,
				Reason: "read-only tool is allowed in headless mode",
			}}
		}
		return []Constraint{{
			Kind: ConstraintDeny, RuleID: "legacy.mcp.headless_deny", Code: "APPROVAL_REQUIRED",
			Risk: RiskDangerous, Reason: "tool requires approval in headless mode",
		}}
	}
	if strings.EqualFold(strings.TrimSpace(e.Mode), "off") {
		return []Constraint{{
			Kind: ConstraintAllow, RuleID: "legacy.mode_off", Risk: RiskSafe,
			Reason: "approval mode is off",
		}}
	}
	return []Constraint{{
		Kind: ConstraintRequireApproval, RuleID: "legacy.mcp.approval", Code: "APPROVAL_REQUIRED",
		Risk: RiskDangerous, Reason: "external tool requires approval",
	}}
}

func (e LegacyBaselineEvaluator) ruleConstraint(rule ApprovalRule, headless bool) []Constraint {
	ruleID := "legacy." + approvalRuleID(rule)
	switch rule.Action {
	case ApprovalRuleDeny:
		return []Constraint{{
			Kind: ConstraintDeny, RuleID: ruleID, Code: "POLICY_DENIED",
			Risk: RiskDangerous, Reason: "approval policy denied the request",
		}}
	case ApprovalRuleAllow:
		return []Constraint{{
			Kind: ConstraintAllow, RuleID: ruleID, Risk: RiskSafe,
			Reason: "approval policy allowed the request", WaiveApproval: true,
		}}
	case ApprovalRuleRequire:
		if headless || strings.EqualFold(strings.TrimSpace(e.Mode), "off") {
			return []Constraint{{
				Kind: ConstraintDeny, RuleID: ruleID, Code: "POLICY_DENIED",
				Risk: RiskDangerous, Reason: "approval policy requires an interactive approval",
			}}
		}
		return []Constraint{{
			Kind: ConstraintRequireApproval, RuleID: ruleID, Code: "APPROVAL_REQUIRED",
			Risk: RiskDangerous, Reason: "approval policy requires an interactive approval",
		}}
	default:
		return nil
	}
}

func (e LegacyBaselineEvaluator) headlessMode() string {
	mode := strings.ToLower(strings.TrimSpace(e.HeadlessMode))
	if mode == "" {
		return "deny"
	}
	return mode
}

func (e LegacyBaselineEvaluator) commandAllowlisted(command string) bool {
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

// RolloutAuthorizer is the temporary v1.37 migration wrapper. Enforce and
// shadow always execute the primary PolicyEngine decision; legacy is a
// rollback path. Shadow compares the pre-approval decisions of the primary and
// legacy engines without prompting a user.
type RolloutAuthorizer struct {
	Primary  *Engine
	Legacy   *Engine
	Mode     RolloutMode
	Observer MismatchObserver
	Logger   *slog.Logger
}

// NewRolloutAuthorizer creates the migration wrapper.
func NewRolloutAuthorizer(primary, legacy *Engine, mode RolloutMode,
	observer MismatchObserver, logger *slog.Logger,
) *RolloutAuthorizer {
	return &RolloutAuthorizer{Primary: primary, Legacy: legacy, Mode: mode, Observer: observer, Logger: logger}
}

// Authorize implements PolicyAuthorizer.
func (r *RolloutAuthorizer) Authorize(ctx context.Context, request PolicyRequest) (Decision, error) {
	if r == nil || r.Primary == nil {
		return Decision{Kind: DecisionDeny, Risk: RiskDangerous, Code: "POLICY_UNAVAILABLE",
			Reason: "policy authorizer is not configured", RequestHash: request.RequestHash}, nil
	}
	if r.Mode == RolloutLegacy && r.Legacy != nil {
		return r.Legacy.Authorize(ctx, request)
	}
	decision, err := r.Primary.Authorize(ctx, request)
	if err != nil || r.Mode != RolloutShadow || r.Legacy == nil {
		return decision, err
	}
	primaryPreview, primaryErr := r.Primary.Preview(ctx, request)
	legacyPreview, legacyErr := r.Legacy.Preview(ctx, request)
	if primaryErr == nil && legacyErr == nil && primaryPreview.Kind != legacyPreview.Kind {
		r.recordMismatch(request, primaryPreview, legacyPreview)
	}
	return decision, nil
}

func (r *RolloutAuthorizer) recordMismatch(request PolicyRequest, primary, legacy Decision) {
	primaryKind := string(primary.Kind)
	legacyKind := string(legacy.Kind)
	if r.Observer != nil {
		func() {
			defer func() { _ = recover() }()
			r.Observer.ObservePolicyMismatch(request.ToolName, primaryKind, legacyKind)
		}()
	}
	if r.Logger != nil {
		r.Logger.Warn("policy shadow mismatch",
			slog.String("tool", request.ToolName),
			slog.String("primary_decision", primaryKind),
			slog.String("legacy_decision", legacyKind),
			slog.String("primary_rule", primary.RuleID),
			slog.String("legacy_rule", legacy.RuleID),
			slog.String("request_hash", request.RequestHash),
			slog.Uint64("config_revision", request.ConfigRevision),
		)
	}
}

var _ PolicyAuthorizer = (*RolloutAuthorizer)(nil)
var _ RuleEvaluator = LegacyBaselineEvaluator{}
