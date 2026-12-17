package web

import (
	"context"

	"shelton/internal/policy"
	"shelton/internal/tool"
)

func (*extractTool) PolicyDescriptor() policy.Descriptor {
	return policy.Descriptor{
		Capabilities: []policy.Capability{{
			Name: "web.fetch", ResourceKind: "url", Operation: "network",
		}},
		SideEffect: true, ReadOnly: true,
		Provenance: policy.ProvenanceBuiltin,
	}
}

func (t *extractTool) Prepare(ctx context.Context, call tool.Call, _ policy.ExecutionScope) (tool.Preparation, error) {
	if ctx == nil {
		return tool.Preparation{}, tool.NewError(tool.CodeInvalidArguments, "context is nil")
	}
	plan, err := t.preparePlan(call)
	if err != nil {
		return tool.Preparation{}, err
	}
	resources := policy.Resources{URLs: []policy.URLRef{{URL: plan.rawURL}}}
	return tool.NewPreparation(t.PolicyDescriptor(), resources, func(runCtx context.Context) (tool.Result, error) {
		if err := tool.VerifyExecutionResources(runCtx, resources); err != nil {
			return tool.Result{}, err
		}
		return t.executePlan(runCtx, call, plan)
	}), nil
}

func (*searchTool) PolicyDescriptor() policy.Descriptor {
	return policy.Descriptor{
		Capabilities: []policy.Capability{{
			Name: "web.search", ResourceKind: "network", Operation: "network",
		}},
		ReadOnly:   true,
		Provenance: policy.ProvenanceBuiltin,
	}
}

func (t *searchTool) Prepare(ctx context.Context, call tool.Call, _ policy.ExecutionScope) (tool.Preparation, error) {
	if ctx == nil {
		return tool.Preparation{}, tool.NewError(tool.CodeInvalidArguments, "context is nil")
	}
	plan, err := t.preparePlan(call)
	if err != nil {
		return tool.Preparation{}, err
	}
	resources := policy.Resources{}
	return tool.NewPreparation(t.PolicyDescriptor(), resources, func(runCtx context.Context) (tool.Result, error) {
		if err := tool.VerifyExecutionResources(runCtx, resources); err != nil {
			return tool.Result{}, err
		}
		return t.executePlan(runCtx, call, plan)
	}), nil
}
