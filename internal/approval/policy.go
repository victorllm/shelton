package approval

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"
)

// PolicyAction is the effect of a matching approval policy rule.
type PolicyAction string

const (
	PolicyAllow   PolicyAction = "allow"
	PolicyDeny    PolicyAction = "deny"
	PolicyRequire PolicyAction = "require"
)

// PolicyRule is one deterministic approval rule. Empty command/cwd selectors
// match every shell command for the selected tool.
type PolicyRule struct {
	Name          string
	Tool          string
	CommandPrefix string
	CommandGlob   string
	CwdPrefix     string
	Action        PolicyAction
}

// Validate checks one rule without touching the hard blacklist.
func (r PolicyRule) Validate() error {
	if strings.TrimSpace(r.Tool) == "" {
		return fmt.Errorf("approval policy tool is empty")
	}
	if _, err := path.Match(strings.TrimSpace(r.Tool), "probe"); err != nil {
		return fmt.Errorf("approval policy tool glob: %w", err)
	}
	switch r.Action {
	case PolicyAllow, PolicyDeny, PolicyRequire:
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

// PolicyDecision is the result of evaluating all policy rules. Deny wins over
// require, and require wins over allow.
type PolicyDecision struct {
	Matched bool
	Action  PolicyAction
	Rule    string
}

// EvaluatePolicy evaluates rules in deterministic precedence order.
func EvaluatePolicy(rules []PolicyRule, tool, command, cwd string) PolicyDecision {
	var allow, require, deny PolicyRule
	var hasAllow, hasRequire, hasDeny bool
	for _, rule := range rules {
		if !rule.matches(tool, command, cwd) {
			continue
		}
		switch rule.Action {
		case PolicyDeny:
			if !hasDeny {
				deny, hasDeny = rule, true
			}
		case PolicyRequire:
			if !hasRequire {
				require, hasRequire = rule, true
			}
		case PolicyAllow:
			if !hasAllow {
				allow, hasAllow = rule, true
			}
		}
	}
	switch {
	case hasDeny:
		return PolicyDecision{Matched: true, Action: PolicyDeny, Rule: ruleName(deny)}
	case hasRequire:
		return PolicyDecision{Matched: true, Action: PolicyRequire, Rule: ruleName(require)}
	case hasAllow:
		return PolicyDecision{Matched: true, Action: PolicyAllow, Rule: ruleName(allow)}
	default:
		return PolicyDecision{}
	}
}

func (r PolicyRule) matches(tool, command, cwd string) bool {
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

func ruleName(rule PolicyRule) string {
	if name := strings.TrimSpace(rule.Name); name != "" {
		return name
	}
	return string(rule.Action)
}
