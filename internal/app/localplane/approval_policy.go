package localplane

import (
	"strings"

	"shelton/internal/approval"
	"shelton/internal/config"
)

func ApprovalPolicyRules(cfg *config.Config) []approval.PolicyRule {
	if cfg == nil || len(cfg.Approvals.Policy) == 0 {
		return nil
	}
	rules := make([]approval.PolicyRule, 0, len(cfg.Approvals.Policy))
	for _, rule := range cfg.Approvals.Policy {
		rules = append(rules, approval.PolicyRule{
			Name: strings.TrimSpace(rule.Name), Tool: strings.TrimSpace(rule.Tool),
			CommandPrefix: strings.TrimSpace(rule.CommandPrefix),
			CommandGlob:   strings.TrimSpace(rule.CommandGlob),
			CwdPrefix:     strings.TrimSpace(rule.CwdPrefix),
			Action:        approval.PolicyAction(strings.ToLower(strings.TrimSpace(rule.Action))),
		})
	}
	return rules
}
