package file

import (
	"context"

	"shelton/internal/policy"
	"shelton/internal/tool"
)

func (*readTool) PolicyDescriptor() policy.Descriptor {
	return policy.Descriptor{
		Capabilities: []policy.Capability{{
			Name: "file.read", ResourceKind: "path", Operation: "read",
		}},
		ReadOnly:   true,
		Provenance: policy.ProvenanceBuiltin,
	}
}

func (t *readTool) Prepare(ctx context.Context, call tool.Call, _ policy.ExecutionScope) (tool.Preparation, error) {
	if ctx == nil {
		return tool.Preparation{}, tool.NewError(tool.CodeInvalidArguments, "context is nil")
	}
	plan, err := t.preparePlan(call)
	if err != nil {
		return tool.Preparation{}, err
	}
	if err := requirePath(ctx, plan.path); err != nil {
		return tool.Preparation{}, err
	}
	resources := policy.Resources{Paths: []policy.PathRef{{Path: plan.path, Operation: "read"}}}
	return tool.NewPreparation(t.PolicyDescriptor(), resources, func(runCtx context.Context) (tool.Result, error) {
		if err := tool.VerifyExecutionResources(runCtx, resources); err != nil {
			return tool.Result{}, err
		}
		return t.executePlan(runCtx, plan)
	}), nil
}

func (*writeTool) PolicyDescriptor() policy.Descriptor {
	return policy.Descriptor{
		Capabilities: []policy.Capability{{
			Name: "file.write", ResourceKind: "path", Operation: "write",
		}},
		SideEffect: true,
		Provenance: policy.ProvenanceBuiltin,
	}
}

func (t *writeTool) Prepare(ctx context.Context, call tool.Call, _ policy.ExecutionScope) (tool.Preparation, error) {
	if ctx == nil {
		return tool.Preparation{}, tool.NewError(tool.CodeInvalidArguments, "context is nil")
	}
	plan, err := t.preparePlan(call)
	if err != nil {
		return tool.Preparation{}, err
	}
	if err := requirePath(ctx, plan.path); err != nil {
		return tool.Preparation{}, err
	}
	resources := policy.Resources{Paths: []policy.PathRef{{Path: plan.path, Operation: "write"}}}
	return tool.NewPreparation(t.PolicyDescriptor(), resources, func(runCtx context.Context) (tool.Result, error) {
		if err := tool.VerifyExecutionResources(runCtx, resources); err != nil {
			return tool.Result{}, err
		}
		return t.executePlan(runCtx, plan)
	}), nil
}

func (*patchTool) PolicyDescriptor() policy.Descriptor {
	return policy.Descriptor{
		Capabilities: []policy.Capability{{
			Name: "file.write", ResourceKind: "path", Operation: "write",
		}},
		SideEffect: true,
		Provenance: policy.ProvenanceBuiltin,
	}
}

func (t *patchTool) Prepare(ctx context.Context, call tool.Call, _ policy.ExecutionScope) (tool.Preparation, error) {
	if ctx == nil {
		return tool.Preparation{}, tool.NewError(tool.CodeInvalidArguments, "context is nil")
	}
	plan, err := t.preparePlan(call)
	if err != nil {
		return tool.Preparation{}, err
	}
	if err := requirePath(ctx, plan.path); err != nil {
		return tool.Preparation{}, err
	}
	resources := policy.Resources{Paths: []policy.PathRef{{Path: plan.path, Operation: "write"}}}
	return tool.NewPreparation(t.PolicyDescriptor(), resources, func(runCtx context.Context) (tool.Result, error) {
		if err := tool.VerifyExecutionResources(runCtx, resources); err != nil {
			return tool.Result{}, err
		}
		return t.executePlan(runCtx, plan)
	}), nil
}

func (*searchTool) PolicyDescriptor() policy.Descriptor {
	return policy.Descriptor{
		Capabilities: []policy.Capability{{
			Name: "file.read", ResourceKind: "path", Operation: "read",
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
	resources := policy.Resources{Paths: []policy.PathRef{{Path: plan.searchDir, Operation: "read"}}}
	return tool.NewPreparation(t.PolicyDescriptor(), resources, func(runCtx context.Context) (tool.Result, error) {
		if err := tool.VerifyExecutionResources(runCtx, resources); err != nil {
			return tool.Result{}, err
		}
		return t.executePlan(runCtx, plan)
	}), nil
}
