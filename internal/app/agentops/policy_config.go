package agentops

import (
	"errors"
	"log/slog"
	"path/filepath"
	"strings"

	"shelton/internal/approval"
	"shelton/internal/config"
	"shelton/internal/model"
	"shelton/internal/policy"
	"shelton/internal/security"
)

// ApprovalPolicyEvaluatorFromConfig builds the policy-owned approval evaluator
// from an immutable configuration snapshot. The approval UI service never
// consults these fields.
func ApprovalPolicyEvaluatorFromConfig(cfg *config.Config) policy.ApprovalPolicyEvaluator {
	if cfg == nil {
		return policy.ApprovalPolicyEvaluator{HeadlessMode: "deny"}
	}
	rules := make([]policy.ApprovalRule, 0, len(cfg.Approvals.Policy))
	for _, rule := range cfg.Approvals.Policy {
		rules = append(rules, policy.ApprovalRule{
			Name:          strings.TrimSpace(rule.Name),
			Tool:          strings.TrimSpace(rule.Tool),
			CommandPrefix: strings.TrimSpace(rule.CommandPrefix),
			CommandGlob:   strings.TrimSpace(rule.CommandGlob),
			CwdPrefix:     strings.TrimSpace(rule.CwdPrefix),
			Action:        policy.ApprovalRuleAction(strings.ToLower(strings.TrimSpace(rule.Action))),
		})
	}
	return policy.ApprovalPolicyEvaluator{
		Mode:             strings.ToLower(strings.TrimSpace(cfg.Approvals.Mode)),
		HeadlessMode:     strings.ToLower(strings.TrimSpace(cfg.Approvals.CronMode)),
		CommandAllowlist: append([]string(nil), cfg.Approvals.CommandAllowlist...),
		Rules:            rules,
	}
}

// WebPolicyEvaluatorFromConfig builds the URL policy evaluator from the
// web/domain configuration snapshot.
func WebPolicyEvaluatorFromConfig(cfg *config.Config) policy.WebPolicyEvaluator {
	if cfg == nil {
		return policy.WebPolicyEvaluator{}
	}
	return policy.WebPolicyEvaluator{
		AllowedDomains: append([]string(nil), cfg.Web.AllowedDomains...),
		DeniedDomains:  append([]string(nil), cfg.Web.DeniedDomains...),
	}
}

// PathPolicyEvaluatorFromConfig builds the workspace containment evaluator.
// Protected paths are additive and resolve relative entries against workspace.
func PathPolicyEvaluatorFromConfig(cfg *config.Config, paths config.Paths, workspace string,
	resolver policy.PathResolver,
) policy.PathEvaluator {
	protected := EffectiveProtectedPaths(cfg, paths)
	return policy.PathEvaluator{
		Workspace:      workspace,
		ProtectedPaths: protected,
		Resolver:       resolver,
	}
}

// NewPolicyEngine builds the single PolicyEngine for one workspace tool stack.
// Evaluators are constructed from the immutable config snapshot and capture no
// per-call mutable state. The approval broker supplies interaction only; it
// cannot override a policy deny or block.
func NewPolicyEngine(cfg *config.Config, paths config.Paths, workspace string,
	backend policy.BackendCapabilities, approvals *approval.Service,
	resolver policy.PathResolver, sink policy.DecisionSink, metrics policy.Metrics,
) *policy.Engine {
	var decider policy.ApprovalDecider
	if approvals != nil {
		decider = approvals
	}
	evaluators := []policy.RuleEvaluator{
		policy.ShellRiskEvaluator{},
		PathPolicyEvaluatorFromConfig(cfg, paths, workspace, resolver),
		WebPolicyEvaluatorFromConfig(cfg),
		policy.MCPPolicyEvaluator{},
		ApprovalPolicyEvaluatorFromConfig(cfg),
		policy.BuiltinToolEvaluator{},
	}
	return policy.NewEngine(policy.EngineConfig{
		Evaluators: evaluators,
		Approvals:  decider,
		Decisions:  sink,
		Metrics:    metrics,
	})
}

// NewLegacyBaselineEvaluator builds the v1.36-compatible evaluator used only
// for rollout rollback and shadow comparison.
func NewLegacyBaselineEvaluator(cfg *config.Config) policy.LegacyBaselineEvaluator {
	approvalPolicy := ApprovalPolicyEvaluatorFromConfig(cfg)
	return policy.LegacyBaselineEvaluator{
		Mode:             approvalPolicy.Mode,
		HeadlessMode:     approvalPolicy.HeadlessMode,
		CommandAllowlist: approvalPolicy.CommandAllowlist,
		Rules:            approvalPolicy.Rules,
	}
}

// NewPolicyAuthorizer builds the deployment-level PolicyAuthorizer including
// the temporary legacy/shadow/enforce rollout switch. Enforce and shadow both
// execute the primary PolicyEngine; shadow only records preview mismatches.
func NewPolicyAuthorizer(cfg *config.Config, paths config.Paths, workspace string,
	backend policy.BackendCapabilities, approvals *approval.Service,
	resolver policy.PathResolver, sink policy.DecisionSink,
	metrics policy.Metrics, observer policy.MismatchObserver, logger *slog.Logger,
) policy.PolicyAuthorizer {
	primary := NewPolicyEngine(cfg, paths, workspace, backend, approvals, resolver, sink, metrics)
	mode := policy.RolloutEnforce
	if cfg != nil {
		mode = policy.ParseRolloutMode(cfg.Approvals.PolicyRollout)
	}
	if mode == policy.RolloutEnforce {
		return primary
	}
	var decider policy.ApprovalDecider
	if approvals != nil {
		decider = approvals
	}
	legacy := policy.NewEngine(policy.EngineConfig{
		Evaluators: []policy.RuleEvaluator{NewLegacyBaselineEvaluator(cfg)},
		Approvals:  decider,
		Decisions:  sink,
		Metrics:    metrics,
	})
	return policy.NewRolloutAuthorizer(primary, legacy, mode, observer, logger)
}

// newPolicyPathResolver builds a PathGuard-backed resolver for local and
// container workspaces. SSH file operations are validated on the remote side
// by the environment, so no local resolver is installed.
func newPolicyPathResolver(cfg *config.Config, paths config.Paths, workspace string,
	backend policy.BackendCapabilities,
) policy.PathResolver {
	if backend.Kind == policy.BackendSSH || strings.TrimSpace(workspace) == "" {
		return nil
	}
	guard, err := security.NewPathGuard(workspace, EffectiveProtectedPaths(cfg, paths))
	if err != nil {
		return nil
	}
	return func(raw, operation string) (string, error) {
		mode := security.ReadPath
		if operation == "write" {
			mode = security.WritePath
		}
		resolved, err := guard.Resolve(raw, mode)
		if err == nil {
			return resolved, nil
		}
		// Missing paths are not a policy violation; the lexical containment
		// check in PathEvaluator still applies and the tool reports not-found.
		if model.IsCode(err, model.CodeNotFound) || errors.Is(err, security.ErrParentNotFound) {
			candidate := raw
			if !filepath.IsAbs(candidate) {
				candidate = filepath.Join(guard.Root(), candidate)
			}
			return filepath.Clean(candidate), nil
		}
		return "", err
	}
}
