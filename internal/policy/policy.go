// Package policy defines the single capability decision model used before a
// model-requested tool is executed. It deliberately knows nothing about tool
// implementations or approval UI: tools describe the call, an execution
// backend describes its isolation, and one evaluator returns the decision.
package policy

import (
	"context"
	"fmt"
	"strings"
)

// BackendKind identifies the execution mechanism applying a tool call.
type BackendKind string

const (
	BackendHost      BackendKind = "host"
	BackendContainer BackendKind = "container"
	BackendSSH       BackendKind = "ssh"
)

// Valid reports whether the backend kind is known.
func (k BackendKind) Valid() bool {
	switch k {
	case BackendHost, BackendContainer, BackendSSH:
		return true
	default:
		return false
	}
}

// BackendCapabilities is the explicit isolation contract of an execution
// backend. A container may suppress host approval prompts because the
// container is the boundary; host and SSH do not.
type BackendCapabilities struct {
	Kind                   BackendKind
	Isolated               bool
	SuppressesHostApproval bool
}

// HostBackend returns the capability descriptor for direct host execution.
func HostBackend() BackendCapabilities {
	return BackendCapabilities{Kind: BackendHost}
}

// ContainerBackend returns the capability descriptor for container execution.
func ContainerBackend() BackendCapabilities {
	return BackendCapabilities{Kind: BackendContainer, Isolated: true, SuppressesHostApproval: true}
}

// SSHBackend returns the capability descriptor for remote SSH execution.
func SSHBackend() BackendCapabilities {
	return BackendCapabilities{Kind: BackendSSH}
}

// Validate checks backend capability invariants.
func (b BackendCapabilities) Validate() error {
	if !b.Kind.Valid() {
		return fmt.Errorf("policy: invalid backend kind %q", b.Kind)
	}
	if b.SuppressesHostApproval && !b.Isolated {
		return fmt.Errorf("policy: backend cannot suppress approval without isolation")
	}
	return nil
}

// Risk classifies the normalized argument assessment.
type Risk string

const (
	RiskSafe      Risk = "safe"
	RiskDangerous Risk = "dangerous"
	RiskBlocked   Risk = "blocked"
)

// Valid reports whether the risk value is known.
func (r Risk) Valid() bool {
	switch r {
	case RiskSafe, RiskDangerous, RiskBlocked:
		return true
	default:
		return false
	}
}

// Request is the normalized policy input for one capability invocation.
type Request struct {
	SessionID         string
	TurnID            string
	ToolCallID        string
	ToolName          string
	Toolset           string
	IsShell           bool
	Command           string
	Cwd               string
	ReadOnly          bool
	RequiresApproval  bool
	AssessmentRisk    Risk
	AssessmentSummary string
	Backend           BackendCapabilities
}

// Validate checks the minimum fields needed for a stable decision.
func (r Request) Validate() error {
	if strings.TrimSpace(r.ToolName) == "" {
		return fmt.Errorf("policy: tool name is empty")
	}
	if r.AssessmentRisk == "" {
		r.AssessmentRisk = RiskSafe
	}
	if !r.AssessmentRisk.Valid() {
		return fmt.Errorf("policy: invalid assessment risk %q", r.AssessmentRisk)
	}
	if err := r.Backend.Validate(); err != nil {
		return err
	}
	if r.IsShell && strings.TrimSpace(r.Command) == "" {
		return fmt.Errorf("policy: shell command is empty")
	}
	return nil
}

// DecisionKind is the single outcome of policy evaluation.
type DecisionKind string

const (
	DecisionAllow           DecisionKind = "allow"
	DecisionDeny            DecisionKind = "deny"
	DecisionRequireApproval DecisionKind = "require_approval"
	DecisionBlocked         DecisionKind = "blocked"
)

// Decision explains why a capability call was allowed or stopped.
type Decision struct {
	Kind   DecisionKind
	Risk   Risk
	Reason string
	// Code is an optional stable tool error code for the caller to surface.
	Code        string
	RuleID      string
	ApprovalID  string
	RequestHash string
}

// Evaluator is the single policy decision point.
type Evaluator interface {
	Evaluate(ctx context.Context, request Request) (Decision, error)
}

// Func adapts a function to Evaluator.
type Func func(context.Context, Request) (Decision, error)

// Evaluate implements Evaluator.
func (f Func) Evaluate(ctx context.Context, request Request) (Decision, error) {
	return f(ctx, request)
}

// DefaultEvaluator enforces the static capability rules shared by every entry
// point. Approval mode, allowlists, headless rules and UI remain the approval
// broker's responsibility after this evaluator returns RequireApproval.
type DefaultEvaluator struct{}

// Evaluate implements Evaluator.
func (DefaultEvaluator) Evaluate(ctx context.Context, request Request) (Decision, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return Decision{}, err
		}
	}
	if err := request.Validate(); err != nil {
		return Decision{}, err
	}
	risk := request.AssessmentRisk
	if risk == "" {
		risk = RiskSafe
	}
	if risk == RiskBlocked {
		return Decision{Kind: DecisionBlocked, Risk: risk,
			Reason: strings.TrimSpace(request.AssessmentSummary)}, nil
	}
	if request.Backend.SuppressesHostApproval {
		return Decision{Kind: DecisionAllow, Risk: risk,
			Reason: "execution backend isolation substitutes for host approval"}, nil
	}
	if request.IsShell {
		if risk == RiskDangerous || request.RequiresApproval {
			return Decision{Kind: DecisionRequireApproval, Risk: risk,
				Reason: strings.TrimSpace(request.AssessmentSummary)}, nil
		}
		return Decision{Kind: DecisionAllow, Risk: risk, Reason: "shell command is safe"}, nil
	}
	if request.RequiresApproval {
		return Decision{Kind: DecisionRequireApproval, Risk: risk,
			Reason: "tool requires an explicit approval decision"}, nil
	}
	return Decision{Kind: DecisionAllow, Risk: risk, Reason: "tool does not require approval"}, nil
}

var _ Evaluator = DefaultEvaluator{}

type evaluatedKey struct{}

// WithEvaluated marks a context whose capability decision was already made by
// the central policy gate. Tool-local fallback checks use it to avoid asking
// for approval twice.
func WithEvaluated(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, evaluatedKey{}, true)
}

// Evaluated reports whether the central policy gate already decided the call.
func Evaluated(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	value, _ := ctx.Value(evaluatedKey{}).(bool)
	return value
}
