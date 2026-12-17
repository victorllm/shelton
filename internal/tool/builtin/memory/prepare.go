package memory

import (
	"context"
	"encoding/json"

	"shelton/internal/policy"
	"shelton/internal/tool"
)

func (*memoryTool) PolicyDescriptor() policy.Descriptor {
	return policy.Descriptor{
		Capabilities: []policy.Capability{{
			Name: "memory.write", ResourceKind: "memory", Operation: "write",
		}},
		SideEffect: true,
		Provenance: policy.ProvenanceBuiltin,
	}
}

func (t *memoryTool) Prepare(ctx context.Context, call tool.Call, _ policy.ExecutionScope) (tool.Preparation, error) {
	if err := ctx.Err(); err != nil {
		return tool.Preparation{}, err
	}
	var args arguments
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return tool.Preparation{}, tool.Errorf(tool.CodeInvalidArguments, "invalid memory arguments")
	}
	resources := policy.Resources{}
	return tool.NewPreparation(t.PolicyDescriptor(), resources, func(runCtx context.Context) (tool.Result, error) {
		if err := tool.VerifyExecutionResources(runCtx, resources); err != nil {
			return tool.Result{}, err
		}
		return t.executeArguments(runCtx, call, args)
	}), nil
}
