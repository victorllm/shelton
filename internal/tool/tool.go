// Package tool defines the tool contract, registry and schema validation used
// by the agent. Tools are registered explicitly by the composition root; they
// never self-register from init functions.
package tool

import (
	"context"
	"encoding/json"

	"shelton/internal/model"
	"shelton/internal/policy"
)

// Call is one model-requested tool invocation.
type Call = model.ToolCall

// Result is the outcome of one tool invocation before it is converted into a
// tool-role message.
type Result = model.ToolResult

// Tool is one function exposed to the model.
type Tool interface {
	Name() string
	Description() string
	// Schema returns a JSON Schema object describing the arguments. The schema
	// must declare additionalProperties=false at every object level.
	Schema() json.RawMessage
	Toolset() string
	// IsAvailable reports whether the tool can run in the current environment.
	// It may check credentials, binaries or remote services; the registry calls
	// it once per frozen snapshot.
	IsAvailable(ctx context.Context) bool
	Execute(ctx context.Context, call Call) (Result, error)
}

// ApprovalPolicy is implemented by tools that sometimes need user approval.
type ApprovalPolicy interface {
	RequiresApproval(ctx context.Context, call Call) bool
}

// AuditSanitizer is implemented by tools whose arguments contain data that
// must not appear in events or audit logs (for example URL query strings).
// The returned string must already be safe to persist.
type AuditSanitizer interface {
	AuditArguments(args json.RawMessage) string
}

// AuditResultSummarizer is implemented by tools whose result contains data
// that must not be copied into audit logs (for example fetched page text).
type AuditResultSummarizer interface {
	AuditResultSummary(result Result) string
}

// InteractiveTool is implemented by tools that need exclusive interaction with
// the user, such as clarify. When a batch contains one interactive call, the
// whole batch runs serially so prompts cannot interleave.
type InteractiveTool interface {
	Interactive() bool
}

// IsInteractive reports whether t requires serial execution. Tools without an
// InteractiveTool implementation are not interactive; a panicking or nil tool
// is treated as interactive so it cannot run concurrently by accident.
func IsInteractive(t Tool) (interactive bool) {
	if t == nil {
		return true
	}
	marker, ok := t.(InteractiveTool)
	if !ok {
		return false
	}
	defer func() {
		if recover() != nil {
			interactive = true
		}
	}()
	return marker.Interactive()
}

// RequiresApproval reports whether a call needs approval. Tools without an
// ApprovalPolicy never require it. A panicking policy fails closed.
func RequiresApproval(ctx context.Context, t Tool, call Call) (required bool) {
	if t == nil {
		return true
	}
	policy, ok := t.(ApprovalPolicy)
	if !ok {
		return false
	}
	defer func() {
		if recover() != nil {
			required = true
		}
	}()
	return policy.RequiresApproval(ctx, call)
}

// PolicyRequestProvider is the legacy transitional interface. It is removed
// after Policy V2 enforcement; new tools must implement PolicyDescriptorProvider
// and Preparer instead.
type PolicyRequestProvider interface {
	PolicyRequest(ctx context.Context, call Call) (policy.Request, error)
}

// PolicyDescriptorProvider declares immutable capability facts. The registry
// captures and freezes the descriptor at registration time; descriptors never
// contain risk or approval conclusions.
type PolicyDescriptorProvider interface {
	PolicyDescriptor() policy.Descriptor
}
