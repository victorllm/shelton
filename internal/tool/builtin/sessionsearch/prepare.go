package sessionsearch

import (
	"context"
	"encoding/json"

	"shelton/internal/policy"
	"shelton/internal/tool"
)

func (*sessionSearchTool) PolicyDescriptor() policy.Descriptor {
	return policy.Descriptor{
		Capabilities: []policy.Capability{{
			Name: "session.search", ResourceKind: "session", Operation: "read",
		}},
		ReadOnly:   true,
		Provenance: policy.ProvenanceBuiltin,
	}
}

func (t *sessionSearchTool) Prepare(ctx context.Context, call tool.Call, _ policy.ExecutionScope) (tool.Preparation, error) {
	if err := ctx.Err(); err != nil {
		return tool.Preparation{}, err
	}
	var args arguments
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return tool.Preparation{}, tool.Errorf(tool.CodeInvalidArguments, "invalid session_search arguments")
	}
	resources := policy.Resources{}
	return tool.NewPreparation(t.PolicyDescriptor(), resources, func(runCtx context.Context) (tool.Result, error) {
		if err := tool.VerifyExecutionResources(runCtx, resources); err != nil {
			return tool.Result{}, err
		}
		return t.executeArguments(runCtx, call, args)
	}), nil
}
