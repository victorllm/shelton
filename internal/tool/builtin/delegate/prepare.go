package delegate

import (
	"context"
	"encoding/json"

	"shelton/internal/policy"
	"shelton/internal/tool"
)

func (*delegateTool) PolicyDescriptor() policy.Descriptor {
	return policy.Descriptor{
		Capabilities: []policy.Capability{{
			Name: "subagent.delegate", ResourceKind: "subagent", Operation: "start",
		}},
		SideEffect: true,
		Provenance: policy.ProvenanceBuiltin,
	}
}

func (t *delegateTool) Prepare(ctx context.Context, call tool.Call, _ policy.ExecutionScope) (tool.Preparation, error) {
	if err := ctx.Err(); err != nil {
		return tool.Preparation{}, err
	}
	var args arguments
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return tool.Preparation{}, tool.Errorf(tool.CodeInvalidArguments, "invalid delegate_task arguments")
	}
	return tool.NewPreparation(t.PolicyDescriptor(), policy.Resources{}, func(runCtx context.Context) (tool.Result, error) {
		return t.executeArguments(runCtx, call, args)
	}), nil
}
