package policy

import (
	"context"
	"fmt"
	"strings"
)

// Capability describes one side effect a tool can perform.
type Capability struct {
	Name         string
	ResourceKind string // command | path | url | mcp_tool | process
	Operation    string // read | write | delete | execute | network | call
}

// Provenance identifies who supplied descriptor metadata.
type Provenance string

const (
	ProvenanceBuiltin       Provenance = "builtin"
	ProvenanceConfiguredMCP Provenance = "configured_mcp"
	ProvenanceUntrustedMCP  Provenance = "untrusted_mcp"
)

// Descriptor is immutable tool metadata captured by the registry at
// registration time. Risk and approval conclusions are intentionally absent.
type Descriptor struct {
	Capabilities []Capability
	SideEffect   bool
	ReadOnly     bool
	Destructive  bool
	Provenance   Provenance
}

// PathRef records a normalized path and intended operation.
type PathRef struct {
	Path      string
	Operation string
}

// URLRef records one normalized URL candidate.
type URLRef struct {
	URL string
}

// MCPRef records a remote MCP call target and server-supplied annotations.
type MCPRef struct {
	Server      string
	Tool        string
	ReadOnly    bool
	Destructive bool
	Untrusted   bool
}

// ProcessRef records a process management action.
type ProcessRef struct {
	ProcessID string
	Action    string
	SessionID string
}

// Resources is the fact-only normalized resource set produced by tool
// preparation. No RiskSafe/RiskDangerous/RequiresApproval field belongs here.
type Resources struct {
	Command string
	Cwd     string
	Paths   []PathRef
	URLs    []URLRef
	MCP     *MCPRef
	Process *ProcessRef
}

// ExecutionScope is the explicit security scope for one invocation.
type ExecutionScope struct {
	SessionID           string
	TurnID              string
	PrincipalID         string
	Origin              string
	Workspace           string
	ConfigRevision      uint64
	ToolSnapshotVersion uint64
	Backend             BackendCapabilities
	Headless            bool
}

// PolicyRequest is the complete trusted input to evaluators.
type PolicyRequest struct {
	Scope          ExecutionScope
	ToolCallID     string
	ToolName       string
	Toolset        string
	Descriptor     Descriptor
	Resources      Resources
	Backend        BackendCapabilities
	ConfigRevision uint64
	RequestHash    string
}

// Validate checks the minimum policy request invariants.
func (r PolicyRequest) Validate() error {
	if strings.TrimSpace(r.ToolName) == "" {
		return fmt.Errorf("policy: tool name is empty")
	}
	if strings.TrimSpace(r.ToolCallID) == "" {
		return fmt.Errorf("policy: tool call id is empty")
	}
	if len(r.Descriptor.Capabilities) == 0 {
		return fmt.Errorf("policy: tool descriptor has no capabilities")
	}
	if err := r.Backend.Validate(); err != nil {
		return err
	}
	if r.RequestHash == "" {
		return fmt.Errorf("policy: request hash is empty")
	}
	return nil
}

// ConstraintKind is one evaluator's independent requirement.
type ConstraintKind string

const (
	ConstraintAllow           ConstraintKind = "allow"
	ConstraintRequireApproval ConstraintKind = "require_approval"
	ConstraintDeny            ConstraintKind = "deny"
	ConstraintBlocked         ConstraintKind = "blocked"
)

// Constraint is an independent rule result. Constraints are aggregated
// monotonically; an allow cannot clear a block or deny.
type Constraint struct {
	Kind                ConstraintKind
	RuleID              string
	Reason              string
	Code                string
	Risk                Risk
	WaivableByIsolation bool
	// WaiveApproval marks an explicit configured allow/mode-off rule that
	// resolves a risk-derived approval requirement. It never clears block or
	// deny constraints.
	WaiveApproval bool
}

// ApprovalTicket carries the already-classified facts for an approval UI. It
// never asks the approval service to re-assess shell semantics.
type ApprovalTicket struct {
	ID          string
	Scope       ExecutionScope
	ToolName    string
	ToolCallID  string
	Command     string
	Cwd         string
	Risk        Risk
	ReadOnly    bool
	IsShell     bool
	Reasons     []string
	Summary     string
	RequestHash string
}

// ApprovalOutcome is the result of an approval interaction or grant lookup.
type ApprovalOutcome struct {
	Allowed    bool
	Blocked    bool
	ApprovalID string
	Decision   string
	Reason     string
	Timeout    bool
}

// ApprovalDecider is implemented by the approval service. It may resolve an
// existing grant or prompt a human, but it cannot override a non-approval
// policy constraint.
type ApprovalDecider interface {
	Decide(ctx context.Context, ticket ApprovalTicket) (ApprovalOutcome, error)
}

// Decision severity order: blocked > deny > require_approval > allow.
func constraintRank(k ConstraintKind) int {
	switch k {
	case ConstraintBlocked:
		return 4
	case ConstraintDeny:
		return 3
	case ConstraintRequireApproval:
		return 2
	case ConstraintAllow:
		return 1
	default:
		return 0
	}
}

// AggregateConstraints combines independent evaluator results monotonically.
// Hard blocks and explicit denies always win. A configured allow rule marked
// WaiveApproval may resolve a risk-derived approval requirement, but never a
// block or deny.
func AggregateConstraints(constraints []Constraint) Decision {
	decision, _ := AggregateConstraintsWithMeta(constraints)
	return decision
}

// AggregateConstraintsWithMeta returns both the aggregated decision and the
// winning constraint so the engine can apply backend-isolation waivers.
func AggregateConstraintsWithMeta(constraints []Constraint) (Decision, Constraint) {
	if len(constraints) == 0 {
		return Decision{Kind: DecisionDeny, Risk: RiskDangerous,
			Code: "POLICY_UNCLASSIFIED", Reason: "no policy evaluator accepted the operation"}, Constraint{}
	}
	var blocked, denied, required, allowed, waiver *Constraint
	for index := range constraints {
		item := constraints[index]
		switch item.Kind {
		case ConstraintBlocked:
			if blocked == nil {
				copied := item
				blocked = &copied
			}
		case ConstraintDeny:
			if denied == nil {
				copied := item
				denied = &copied
			}
		case ConstraintRequireApproval:
			if required == nil {
				copied := item
				required = &copied
			}
		case ConstraintAllow:
			if allowed == nil {
				copied := item
				allowed = &copied
			}
			if item.WaiveApproval && waiver == nil {
				copied := item
				waiver = &copied
			}
		}
	}
	chosen := Constraint{}
	switch {
	case blocked != nil:
		chosen = *blocked
	case denied != nil:
		chosen = *denied
	case required != nil:
		if waiver != nil {
			return Decision{Kind: DecisionAllow, Risk: required.Risk,
				Reason: waiver.Reason, Code: "APPROVAL_WAIVED", RuleID: waiver.RuleID}, *waiver
		}
		chosen = *required
	case allowed != nil:
		chosen = *allowed
	default:
		return Decision{Kind: DecisionDeny, Risk: RiskDangerous,
			Code: "POLICY_UNCLASSIFIED", Reason: "no policy evaluator accepted the operation"}, Constraint{}
	}
	decision := Decision{Risk: chosen.Risk, Reason: chosen.Reason, Code: chosen.Code,
		RuleID: chosen.RuleID}
	switch chosen.Kind {
	case ConstraintAllow:
		decision.Kind = DecisionAllow
	case ConstraintRequireApproval:
		decision.Kind = DecisionRequireApproval
	case ConstraintDeny:
		decision.Kind = DecisionDeny
	case ConstraintBlocked:
		decision.Kind = DecisionBlocked
	default:
		decision.Kind = DecisionDeny
		decision.Code = "POLICY_UNKNOWN"
	}
	return decision, chosen
}

// WaiveHostApproval applies backend isolation only to approval requirements
// explicitly marked waivable. Hard blocks and denies are never waived.
func WaiveHostApproval(decision Decision, backend BackendCapabilities, waivable bool) Decision {
	if decision.Kind != DecisionRequireApproval || !waivable {
		return decision
	}
	if !backend.SuppressesHostApproval {
		return decision
	}
	decision.Kind = DecisionAllow
	decision.Reason = "execution backend isolation substitutes for host approval"
	return decision
}
