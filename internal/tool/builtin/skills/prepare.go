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
	return tool.NewPreparation(t.PolicyDescriptor(), policy.Resources{}, func(runCtx context.Context) (tool.Result, error) {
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
	return tool.NewPreparation(t.PolicyDescriptor(), policy.Resources{Paths: paths}, func(runCtx context.Context) (tool.Result, error) {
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
	return tool.NewPreparation(t.PolicyDescriptor(), policy.Resources{Paths: paths}, func(runCtx context.Context) (tool.Result, error) {
		return t.executeArguments(call, args)
	}), nil
}
