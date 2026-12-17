package policy

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"

	"shelton/internal/security"
	"shelton/internal/security/shell"
)

// RuleEvaluator is one independent policy rule family. Evaluators report
// constraints; they never prompt, allow overrides, or mutate configuration.
type RuleEvaluator interface {
	Evaluate(ctx context.Context, request PolicyRequest) ([]Constraint, error)
}

func hasResourceKind(descriptor Descriptor, kind string) bool {
	for _, capability := range descriptor.Capabilities {
		if capability.ResourceKind == kind {
			return true
		}
	}
	return false
}

// ShellRiskEvaluator turns shell facts into risk constraints using the pure
// classifier shared with execution-time defense in depth.
type ShellRiskEvaluator struct{}

// Evaluate implements RuleEvaluator.
func (ShellRiskEvaluator) Evaluate(ctx context.Context, request PolicyRequest) ([]Constraint, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !hasResourceKind(request.Descriptor, "command") {
		return nil, nil
	}
	command := strings.TrimSpace(request.Resources.Command)
	if command == "" {
		return []Constraint{{
			Kind: ConstraintDeny, RuleID: "shell.empty", Code: "INVALID_ARGUMENTS",
			Risk: RiskDangerous, Reason: "shell command is empty",
		}}, nil
	}
	assessment := shell.AssessInDir(command, request.Resources.Cwd)
	summary := assessment.Summary()
	switch assessment.Risk {
	case shell.RiskBlocked:
		return []Constraint{{
			Kind: ConstraintBlocked, RuleID: "shell.hard_block", Code: "COMMAND_BLOCKED",
			Risk: RiskBlocked, Reason: summary,
		}}, nil
	case shell.RiskDangerous:
		return []Constraint{{
			Kind: ConstraintRequireApproval, RuleID: "shell.risk", Code: "APPROVAL_REQUIRED",
			Risk: RiskDangerous, Reason: summary, WaivableByIsolation: true,
		}}, nil
	default:
		return []Constraint{{
			Kind: ConstraintAllow, RuleID: "shell.safe", Risk: RiskSafe,
			Reason: "shell command is safe",
		}}, nil
	}
}

// PathResolver resolves a tool-supplied path for policy evaluation. Production
// may use a PathGuard-backed implementation; tests use fakes. Returning an
// error causes a blocked constraint.
type PathResolver func(path, operation string) (string, error)

// PathEvaluator enforces workspace containment and protected paths for every
// file capability. Execution-time PathGuard remains as defense in depth.
type PathEvaluator struct {
	Workspace            string
	ProtectedPaths       []string
	Resolver             PathResolver
	RequireWriteApproval bool
}

// Evaluate implements RuleEvaluator.
func (e PathEvaluator) Evaluate(ctx context.Context, request PolicyRequest) ([]Constraint, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !hasResourceKind(request.Descriptor, "path") {
		return nil, nil
	}
	workspace := strings.TrimSpace(e.Workspace)
	if workspace == "" {
		workspace = strings.TrimSpace(request.Scope.Workspace)
	}
	var constraints []Constraint
	for _, ref := range request.Resources.Paths {
		operation := strings.TrimSpace(ref.Operation)
		if operation == "" {
			operation = "write"
			if request.Descriptor.ReadOnly {
				operation = "read"
			}
		}
		constraints = append(constraints, e.checkPath(ref.Path, operation, workspace))
	}
	return constraints, nil
}

func (e PathEvaluator) checkPath(raw, operation, workspace string) Constraint {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsRune(raw, 0) {
		return Constraint{Kind: ConstraintDeny, RuleID: "path.invalid", Code: "INVALID_PATH",
			Risk: RiskDangerous, Reason: "path is empty or invalid"}
	}
	if workspace != "" {
		workspace = filepath.Clean(workspace)
	}
	candidate := raw
	if !filepath.IsAbs(candidate) && workspace != "" {
		candidate = filepath.Join(workspace, candidate)
	}
	candidate = filepath.Clean(candidate)
	if workspace != "" && !pathWithin(workspace, candidate) {
		return Constraint{Kind: ConstraintBlocked, RuleID: "path.escape", Code: "INVALID_PATH",
			Risk: RiskBlocked, Reason: "path escapes the workspace root"}
	}
	if e.isProtected(candidate, workspace) {
		return Constraint{Kind: ConstraintBlocked, RuleID: "path.protected", Code: "INVALID_PATH",
			Risk: RiskBlocked, Reason: "path is protected"}
	}
	if e.Resolver != nil {
		resolved, err := e.Resolver(raw, operation)
		if err != nil {
			return Constraint{Kind: ConstraintBlocked, RuleID: "path.resolve", Code: "INVALID_PATH",
				Risk: RiskBlocked, Reason: "path cannot be safely resolved"}
		}
		resolved = filepath.Clean(resolved)
		if workspace != "" && !pathWithin(workspace, resolved) {
			return Constraint{Kind: ConstraintBlocked, RuleID: "path.escape", Code: "INVALID_PATH",
				Risk: RiskBlocked, Reason: "resolved path escapes the workspace root"}
		}
		if e.isProtected(resolved, workspace) {
			return Constraint{Kind: ConstraintBlocked, RuleID: "path.protected", Code: "INVALID_PATH",
				Risk: RiskBlocked, Reason: "resolved path is protected"}
		}
	}
	if operation == "write" && e.RequireWriteApproval {
		return Constraint{Kind: ConstraintRequireApproval, RuleID: "path.write_approval",
			Code: "APPROVAL_REQUIRED", Risk: RiskDangerous,
			Reason: "file write requires approval", WaivableByIsolation: true}
	}
	return Constraint{Kind: ConstraintAllow, RuleID: "path.allowed", Risk: RiskSafe,
		Reason: "path is inside the workspace and not protected"}
}

func (e PathEvaluator) isProtected(candidate, workspace string) bool {
	for _, raw := range e.ProtectedPaths {
		entry := expandPolicyHome(strings.TrimSpace(raw))
		if entry == "" {
			continue
		}
		if !filepath.IsAbs(entry) && workspace != "" {
			entry = filepath.Join(workspace, entry)
		}
		entry = filepath.Clean(entry)
		if pathWithin(entry, candidate) {
			return true
		}
	}
	return false
}

func expandPolicyHome(raw string) string {
	if raw == "~" || strings.HasPrefix(raw, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if raw == "~" {
				return home
			}
			return filepath.Join(home, raw[2:])
		}
	}
	return raw
}

func pathWithin(root, candidate string) bool {
	relative, err := filepath.Rel(root, candidate)
	if err != nil {
		return false
	}
	if relative == "." {
		return true
	}
	return relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

// WebPolicyEvaluator enforces URL syntax, SSRF and domain policy. It does not
// fetch or mutate anything; NetGuard repeats the checks at execution time so a
// redirect or rebinding cannot bypass the decision.
type WebPolicyEvaluator struct {
	AllowedDomains []string
	DeniedDomains  []string
	// Resolve, when set, verifies every resolved address is public. Production
	// relies on NetGuard's pinned DNS check at execution time.
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error)
}

// Evaluate implements RuleEvaluator.
func (e WebPolicyEvaluator) Evaluate(ctx context.Context, request PolicyRequest) ([]Constraint, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !hasResourceKind(request.Descriptor, "url") && len(request.Resources.URLs) == 0 {
		return nil, nil
	}
	var constraints []Constraint
	for _, ref := range request.Resources.URLs {
		constraint, err := e.checkURL(ctx, ref.URL)
		if err != nil {
			return nil, err
		}
		constraints = append(constraints, constraint)
	}
	return constraints, nil
}

func (e WebPolicyEvaluator) checkURL(ctx context.Context, raw string) (Constraint, error) {
	host, err := security.PolicyURLHost(strings.TrimSpace(raw))
	if err != nil {
		return Constraint{Kind: ConstraintDeny, RuleID: "web.url_syntax", Code: "INVALID_URL",
			Risk: RiskDangerous, Reason: "url is invalid or uses a disallowed scheme"}, nil
	}
	if localHostname(host) {
		return Constraint{Kind: ConstraintBlocked, RuleID: "web.ssrf", Code: "URL_REJECTED",
			Risk: RiskBlocked, Reason: "target host is local or metadata"}, nil
	}
	if addr, ok := security.ParseIPLiteral(host); ok {
		if !security.IsPublicAddress(addr) {
			return Constraint{Kind: ConstraintBlocked, RuleID: "web.ssrf", Code: "URL_REJECTED",
				Risk: RiskBlocked, Reason: "target address is not public"}, nil
		}
	}
	allowed, denied := security.DomainPolicyAllows(host, e.AllowedDomains, e.DeniedDomains)
	if denied {
		return Constraint{Kind: ConstraintDeny, RuleID: "web.domain_denied", Code: "URL_REJECTED",
			Risk: RiskDangerous, Reason: "target host is denied by policy"}, nil
	}
	if !allowed {
		return Constraint{Kind: ConstraintDeny, RuleID: "web.domain_not_allowed", Code: "URL_REJECTED",
			Risk: RiskDangerous, Reason: "target host is not allowed by policy"}, nil
	}
	if e.Resolve != nil {
		addrs, err := e.Resolve(ctx, host)
		if err != nil || len(addrs) == 0 {
			return Constraint{Kind: ConstraintDeny, RuleID: "web.resolve", Code: "DNS_ERROR",
				Risk: RiskDangerous, Reason: "target host did not resolve to a public address"}, nil
		}
		for _, addr := range addrs {
			if !security.IsPublicAddress(addr.Unmap()) {
				return Constraint{Kind: ConstraintBlocked, RuleID: "web.ssrf", Code: "URL_REJECTED",
					Risk: RiskBlocked, Reason: "target resolves to a non-public address"}, nil
			}
		}
	}
	return Constraint{Kind: ConstraintAllow, RuleID: "web.allowed", Risk: RiskSafe,
		Reason: "url passed syntax and network policy checks"}, nil
}

func localHostname(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") ||
		host == "metadata.google.internal" || host == "metadata" {
		return true
	}
	return strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal")
}

var _ RuleEvaluator = ShellRiskEvaluator{}
var _ RuleEvaluator = PathEvaluator{}
var _ RuleEvaluator = WebPolicyEvaluator{}

// FormatConstraintReason is a helper for tests and diagnostics.
func FormatConstraintReason(c Constraint) string {
	if c.RuleID == "" {
		return strings.TrimSpace(c.Reason)
	}
	if strings.TrimSpace(c.Reason) == "" {
		return c.RuleID
	}
	return fmt.Sprintf("%s: %s", c.RuleID, c.Reason)
}

// BuiltinToolEvaluator recognizes the known, operator-trusted built-in tools
// that do not have a dedicated risk evaluator. Unknown capabilities are not
// allowed here, so an unclassified tool still fails closed.
type BuiltinToolEvaluator struct{}

var knownBuiltinCapabilities = map[string]bool{
	"process.manage":    true,
	"memory.write":      true,
	"session.search":    true,
	"skill.list":        true,
	"skill.read":        true,
	"skill.write":       true,
	"cron.manage":       true,
	"subagent.delegate": true,
	"echo.call":         true,
}

// Evaluate implements RuleEvaluator.
func (BuiltinToolEvaluator) Evaluate(ctx context.Context, request PolicyRequest) ([]Constraint, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if request.Descriptor.Provenance != ProvenanceBuiltin {
		return nil, nil
	}
	for _, capability := range request.Descriptor.Capabilities {
		if knownBuiltinCapabilities[capability.Name] {
			return []Constraint{{
				Kind: ConstraintAllow, RuleID: "builtin.known", Risk: RiskSafe,
				Reason: "recognized built-in capability",
			}}, nil
		}
	}
	return nil, nil
}

var _ RuleEvaluator = BuiltinToolEvaluator{}
