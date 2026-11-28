// Package tool defines the tool contract, registry and schema validation used
// by the agent. Tools are registered explicitly by the composition root; they
// never self-register from init functions.
package tool

import (
	"context"
	"encoding/json"

	"shelton/internal/model"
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
