package agentops

import (
	"context"
	"log/slog"
	"strings"

	"shelton/internal/agent"
	"shelton/internal/approval"
	"shelton/internal/config"
	mcpclient "shelton/internal/mcp"
	memorystore "shelton/internal/memory"
	"shelton/internal/model"
	"shelton/internal/policy"
	"shelton/internal/provider"
	"shelton/internal/provider/factory"
	skillstore "shelton/internal/skill"
	"shelton/internal/tool"
	cronjobtools "shelton/internal/tool/builtin/cronjob"
	sessionsearch "shelton/internal/tool/builtin/sessionsearch"
)

// StackStore is the persistence surface needed by an execution stack.
type StackStore interface {
	agent.Store
	agent.ConversationUsageReader
}

// StackProfile describes one explicitly configured execution mode. The
// differences between interactive, cron and subagent runners are declared
// here instead of being duplicated in each entry package.
type StackProfile struct {
	Name              string
	Workspace         string
	Home              string
	Memory            agent.MemorySnapshotProvider
	Skills            agent.SkillsIndexProvider
	Notices           agent.NoticeProvider
	Attachments       agent.AttachmentResolver
	EventSink         agent.EventSink
	ToolAudit         agent.ToolAuditSink
	Tools             *tool.Set
	BuildTools        bool
	ToolPreset        string
	AllowedToolNames  []string
	RegisterSkills    bool
	SharedMCP         bool
	MCP               *mcpclient.Manager
	CronManager       cronjobtools.Manager
	MaxIterations     int
	MaxTokens         int
	ToolParallelism   int
	ConversationUsage agent.ConversationUsageReader
	BudgetTree        *agent.BudgetTree
	// Headless marks cron/subagent/background stacks with no approval UI.
	Headless bool
}

// ExecutionStackFactory is the single assembly point for runners and their
// per-workspace tool stacks. Entry packages supply a StackProfile; they must
// not construct agent.Runner directly.
type ExecutionStackFactory struct {
	Cfg               *config.Config
	Paths             config.Paths
	Router            *provider.Router
	Store             StackStore
	ConversationUsage agent.ConversationUsageReader
	Memories          *memorystore.Manager
	SkillsManager     *skillstore.Manager
	Approvals         *approval.Service
	ProfileEnv        map[string]string
	Version           string
	Searcher          sessionsearch.Searcher
	Logger            *slog.Logger
	Audit             agent.ToolAuditSink
	BudgetCounters    *agent.BudgetCounters
	Metrics           agent.MetricsRecorder
	ConfigRevision    uint64
}

// NewChatTools builds an unfrozen tool stack for one workspace. Callers that
// need to register skills before freezing use this; otherwise BuildTools is the
// preferred entry point.
func (f *ExecutionStackFactory) NewChatTools(ctx context.Context, profile StackProfile) (*ChatTools, error) {
	if f == nil || f.Cfg == nil {
		return nil, model.NewError(model.CodeInternal, "app.stack", "factory is not configured")
	}
	if strings.TrimSpace(profile.Workspace) == "" {
		return nil, model.NewError(model.CodeInvalidInput, "app.stack", "workspace is empty")
	}
	var policyMetrics policy.Metrics
	if metrics, ok := f.Metrics.(policy.Metrics); ok {
		policyMetrics = metrics
	}
	var policyAudit policy.DecisionSink
	if audit, ok := f.Audit.(policy.DecisionSink); ok {
		policyAudit = audit
	}
	return NewChatTools(ctx, f.Cfg, f.Paths, f.Memories, f.Approvals,
		profile.CronManager, f.Searcher, f.ProfileEnv, f.Version, f.Logger,
		ChatToolsConfig{
			Workspace: profile.Workspace, SharedMCP: profile.SharedMCP, MCP: profile.MCP,
			Headless: profile.Headless, ConfigRevision: f.ConfigRevision,
			PolicyMetrics: policyMetrics, PolicyAudit: policyAudit,
		})
}

// BuildTools constructs one immutable workspace stack for the requested
// profile. The caller owns the returned ChatTools and must Close it.
func (f *ExecutionStackFactory) BuildTools(ctx context.Context, profile StackProfile) (*ChatTools, *tool.Set, error) {
	if f == nil || f.Cfg == nil {
		return nil, nil, model.NewError(model.CodeInternal, "app.stack", "factory is not configured")
	}
	if strings.TrimSpace(profile.Workspace) == "" {
		return nil, nil, model.NewError(model.CodeInvalidInput, "app.stack", "workspace is empty")
	}
	tools, err := f.NewChatTools(ctx, profile)
	if err != nil {
		return nil, nil, err
	}
	if profile.RegisterSkills && f.SkillsManager != nil {
		if err := tools.RegisterSkills(f.SkillsManager); err != nil {
			tools.Close()
			return nil, nil, err
		}
	}
	var set *tool.Set
	if len(profile.AllowedToolNames) > 0 {
		set, err = tools.Registry().FreezeNames(ctx, profile.AllowedToolNames)
	} else {
		preset := strings.TrimSpace(profile.ToolPreset)
		if preset == "" {
			preset = "cli"
		}
		set, err = tools.Registry().Freeze(ctx, preset)
	}
	if err != nil {
		tools.Close()
		return nil, nil, err
	}
	return tools, set, nil
}

// BuildRunner creates a fully configured Runner. When profile.BuildTools is
// true the returned ChatTools owns the workspace stack and must be closed by
// the caller; otherwise the caller supplied an immutable tool snapshot.
func (f *ExecutionStackFactory) BuildRunner(ctx context.Context, modelSpec string,
	profile StackProfile,
) (*agent.Runner, *ChatTools, error) {
	if f == nil || f.Cfg == nil || f.Router == nil || f.Store == nil {
		return nil, nil, model.NewError(model.CodeInternal, "app.stack", "factory is not configured")
	}
	var tools *ChatTools
	set := profile.Tools
	if profile.BuildTools {
		built, builtSet, err := f.BuildTools(ctx, profile)
		if err != nil {
			return nil, nil, err
		}
		tools = built
		set = builtSet
	}
	if set == nil {
		return nil, tools, model.NewError(model.CodeInvalidInput, "app.stack", "tool set is empty")
	}
	target, err := f.Router.Resolve(modelSpec)
	if err != nil {
		if tools != nil {
			tools.Close()
		}
		return nil, nil, err
	}
	summaryTarget, err := factory.AuxiliaryTarget(f.Router, f.Cfg.Auxiliary["compression"])
	if err != nil {
		if tools != nil {
			tools.Close()
		}
		return nil, nil, model.WrapError(model.CodeInvalidInput, "app.stack.auxiliary", err)
	}
	temperature := f.Cfg.Model.Temperature
	maxIterations := profile.MaxIterations
	if maxIterations <= 0 {
		maxIterations = f.Cfg.Agent.MaxIterations
	}
	maxTokens := profile.MaxTokens
	if maxTokens <= 0 {
		maxTokens = f.Cfg.Model.MaxOutputTokens
	}
	conversationUsage := profile.ConversationUsage
	if conversationUsage == nil {
		if f.ConversationUsage != nil {
			conversationUsage = f.ConversationUsage
		} else {
			conversationUsage = f.Store
		}
	}
	toolAudit := profile.ToolAudit
	if toolAudit == nil {
		toolAudit = f.Audit
	}
	metricsSource := strings.TrimSpace(profile.Name)
	if metricsSource == "" {
		metricsSource = "runtime"
	}
	runner, err := agent.NewRunner(f.Store, target, agent.Options{
		MaxIterations:          maxIterations,
		MaxTokens:              maxTokens,
		MaxTokensPerTurn:       f.Cfg.Agent.MaxTokensPerTurn,
		MaxConversationCostUSD: f.Cfg.Agent.MaxCostPerSessionUSD,
		ConversationUsage:      conversationUsage,
		BudgetCounters:         f.BudgetCounters,
		BudgetTree:             profile.BudgetTree,
		Metrics:                f.Metrics,
		MetricsSource:          metricsSource,
		Temperature:            &temperature,
		Logger:                 f.Logger,
		EventSink:              profile.EventSink,
		Workspace:              profile.Workspace,
		Home:                   profile.Home,
		Memory:                 profile.Memory,
		Skills:                 profile.Skills,
		Notices:                profile.Notices,
		Attachments:            profile.Attachments,
		ProtectLastN:           f.Cfg.Context.ProtectLastN,
		PreflightThreshold:     f.Cfg.Context.PreflightThreshold,
		MicroCompactChars:      f.Cfg.Context.MicroCompactChars,
		ArtifactsDir:           f.Paths.ArtifactsDir(),
		Tools:                  set,
		ToolParallelism:        profile.ToolParallelism,
		ToolAudit:              toolAudit,
		SummaryTarget:          summaryTarget,
	})
	if err != nil {
		if tools != nil {
			tools.Close()
		}
		return nil, nil, model.WrapError(model.CodeInternal, "app.stack.runner", err)
	}
	return runner, tools, nil
}

// DefaultProfile returns the interactive profile used by serve/chat.
func DefaultProfile(name, workspace, home string) StackProfile {
	return StackProfile{Name: name, Workspace: workspace, Home: home, ToolPreset: "cli"}
}
