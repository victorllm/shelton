package terminal

import (
	"context"

	"shelton/internal/policy"
	"shelton/internal/tool"
)

// PolicyDescriptor declares the fact that terminal executes shell commands.
// Command risk classification is performed by the central policy evaluator,
// never by the tool itself.
func (*Tool) PolicyDescriptor() policy.Descriptor {
	return policy.Descriptor{
		Capabilities: []policy.Capability{{
			Name: "shell.exec", ResourceKind: "command", Operation: "execute",
		}},
		SideEffect: true,
		Provenance: policy.ProvenanceBuiltin,
	}
}

// Prepare validates arguments once and returns normalized facts plus a private
// execution closure bound to those parsed values.
func (t *Tool) Prepare(ctx context.Context, call tool.Call, _ policy.ExecutionScope) (tool.Preparation, error) {
	if ctx == nil {
		return tool.Preparation{}, tool.NewError(tool.CodeInvalidArguments, "context is nil")
	}
	execution, err := t.parseExecution(call)
	if err != nil {
		return tool.Preparation{}, err
	}
	resources := policy.Resources{Command: execution.command, Cwd: execution.cwd}
	return tool.NewPreparation(t.PolicyDescriptor(), resources, func(runCtx context.Context) (tool.Result, error) {
		if err := tool.VerifyExecutionResources(runCtx, resources); err != nil {
			return tool.Result{}, err
		}
		return t.runExecution(runCtx, execution)
	}), nil
}
