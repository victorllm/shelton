// Package tooltest provides deterministic fake tools for integration tests.
// It is not part of the production tool set.
package tooltest

import (
	"context"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"shelton/internal/model"
	"shelton/internal/policy"
	"shelton/internal/tool"
)

const echoSchema = `{
	"type": "object",
	"properties": {
		"message": {"type": "string", "description": "Text to echo back."},
		"uppercase": {"type": "boolean", "description": "Convert the echoed text to upper case."}
	},
	"required": ["message"],
	"additionalProperties": false
}`

// Echo returns its message, optionally upper-cased. It exercises the full
// registry, schema validation and tool-history paths without external I/O.
type Echo struct{}

// Name implements tool.Tool.
func (*Echo) Name() string { return "echo" }

// Description implements tool.Tool.
func (*Echo) Description() string { return "Echo a message back, optionally in upper case." }

// Schema implements tool.Tool.
func (*Echo) Schema() json.RawMessage { return json.RawMessage(echoSchema) }

// Toolset implements tool.Tool.
func (*Echo) Toolset() string { return "agent" }

// IsAvailable implements tool.Tool.
func (*Echo) IsAvailable(context.Context) bool { return true }

type arguments struct {
	Message   string `json:"message"`
	Uppercase bool   `json:"uppercase"`
}

// PolicyDescriptor declares that echo is a read-only, side-effect-free tool.
func (*Echo) PolicyDescriptor() policy.Descriptor {
	return policy.Descriptor{
		Capabilities: []policy.Capability{{Name: "echo.call", ResourceKind: "tool", Operation: "call"}},
		ReadOnly:     true,
		Provenance:   policy.ProvenanceBuiltin,
	}
}

// Prepare parses arguments once and returns a closure bound to the parsed
// values. The registry executes it only after policy authorization.
func (t *Echo) Prepare(ctx context.Context, call tool.Call, _ policy.ExecutionScope) (tool.Preparation, error) {
	if err := ctx.Err(); err != nil {
		return tool.Preparation{}, err
	}
	var args arguments
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return tool.Preparation{}, tool.Errorf(tool.CodeInvalidArguments, "invalid echo arguments")
	}
	resources := policy.Resources{}
	return tool.NewPreparation(t.PolicyDescriptor(), resources, func(runCtx context.Context) (tool.Result, error) {
		if err := tool.VerifyExecutionResources(runCtx, resources); err != nil {
			return tool.Result{}, err
		}
		return echoResult(args)
	}), nil
}

// Execute implements tool.Tool for direct callers.
func (*Echo) Execute(ctx context.Context, call tool.Call) (tool.Result, error) {
	if err := ctx.Err(); err != nil {
		return tool.Result{}, err
	}
	var args arguments
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return tool.Result{}, tool.Errorf(tool.CodeInvalidArguments, "invalid echo arguments")
	}
	return echoResult(args)
}

func echoResult(args arguments) (tool.Result, error) {
	message := args.Message
	if args.Uppercase {
		message = strings.ToUpper(message)
	}
	payload, err := model.MarshalStable(struct {
		Message string `json:"message"`
		Length  int    `json:"length"`
	}{
		Message: message,
		Length:  utf8.RuneCountInString(message),
	})
	if err != nil {
		return tool.Result{}, tool.Errorf(tool.CodeToolError, "encode echo result")
	}
	return tool.Result{Content: string(payload)}, nil
}

// Register adds the echo tool to a registry.
func Register(registry *tool.Registry) error {
	return registry.Register(&Echo{})
}
