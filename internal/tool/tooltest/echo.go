// Package tooltest provides deterministic fake tools for integration tests.
// It is not part of the production tool set.
package tooltest

import (
	"context"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"shelton/internal/model"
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

// Execute implements tool.Tool.
func (*Echo) Execute(ctx context.Context, call tool.Call) (tool.Result, error) {
	if err := ctx.Err(); err != nil {
		return tool.Result{}, err
	}
	var arguments struct {
		Message   string `json:"message"`
		Uppercase bool   `json:"uppercase"`
	}
	if err := json.Unmarshal(call.Arguments, &arguments); err != nil {
		return tool.Result{}, tool.Errorf(tool.CodeInvalidArguments, "invalid echo arguments")
	}
	message := arguments.Message
	if arguments.Uppercase {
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
