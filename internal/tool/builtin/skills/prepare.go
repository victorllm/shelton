package skills

import (
	"context"
	"strings"

	"shelton/internal/policy"
	"shelton/internal/tool"
)

func (*listTool) PolicyDescriptor() policy.Descriptor {
	return policy.Descriptor{
		Capabilities: []policy.Capability{{
			Name: "skill.list", ResourceKind: "skill", Operation: "read",
		}},
		ReadOnly:   true,
		Provenance: policy.ProvenanceBuiltin,
	}
}

func (t *listTool) Prepare(ctx context.Context, call tool.Call, _ policy.ExecutionScope) (tool.Preparation, error) {
	if err := ctx.Err(); err != nil {
		return tool.Preparation{}, err
	}
	resources := policy.Resources{}
	return tool.NewPreparation(t.PolicyDescriptor(), resources, func(runCtx context.Context) (tool.Result, error) {
		if err := tool.VerifyExecutionResources(runCtx, resources); err != nil {
			return tool.Result{}, err
		}
		return t.Execute(runCtx, call)
	}), nil
}

func (*viewTool) PolicyDescriptor() policy.Descriptor {
	return policy.Descriptor{
		Capabilities: []policy.Capability{{
			Name: "skill.read", ResourceKind: "path", Operation: "read",
		}},
		ReadOnly:   true,
		Provenance: policy.ProvenanceBuiltin,
	}
}

func (t *viewTool) Prepare(ctx context.Context, call tool.Call, _ policy.ExecutionScope) (tool.Preparation, error) {
	if err := ctx.Err(); err != nil {
		return tool.Preparation{}, err
	}
	args, err := parseViewArguments(call)
	if err != nil {
		return tool.Preparation{}, err
	}
	var paths []policy.PathRef
	if path := strings.TrimSpace(args.Path); path != "" {
		paths = append(paths, policy.PathRef{Path: path, Operation: "read"})
	}
	resources := policy.Resources{Paths: paths}
	return tool.NewPreparation(t.PolicyDescriptor(), resources, func(runCtx context.Context) (tool.Result, error) {
		if err := tool.VerifyExecutionResources(runCtx, resources); err != nil {
			return tool.Result{}, err
		}
		return t.executeArguments(call, args)
	}), nil
}

func (*manageTool) PolicyDescriptor() policy.Descriptor {
	return policy.Descriptor{
		Capabilities: []policy.Capability{{
			Name: "skill.write", ResourceKind: "path", Operation: "write",
		}},
		SideEffect: true, Destructive: true,
		Provenance: policy.ProvenanceBuiltin,
	}
}

func (t *manageTool) Prepare(ctx context.Context, call tool.Call, _ policy.ExecutionScope) (tool.Preparation, error) {
	if err := ctx.Err(); err != nil {
		return tool.Preparation{}, err
	}
	args, err := parseManageArguments(call)
	if err != nil {
		return tool.Preparation{}, err
	}
	var paths []policy.PathRef
	if path := strings.TrimSpace(args.Path); path != "" {
		paths = append(paths, policy.PathRef{Path: path, Operation: "write"})
	}
	resources := policy.Resources{Paths: paths}
	return tool.NewPreparation(t.PolicyDescriptor(), resources, func(runCtx context.Context) (tool.Result, error) {
		if err := tool.VerifyExecutionResources(runCtx, resources); err != nil {
			return tool.Result{}, err
		}
		return t.executeArguments(call, args)
	}), nil
}
