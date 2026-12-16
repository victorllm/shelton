package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"shelton/internal/config"
	"shelton/internal/cron"
	"shelton/internal/dashboard"
	memorystore "shelton/internal/memory"
	"shelton/internal/model"
	"shelton/internal/observability"
	skillstore "shelton/internal/skill"
	"shelton/internal/store/sqlite"
)

// runtimeReadModel is the dashboard/read-only view over the runtime's durable
// state. It has no actor, queue or model execution responsibilities.
type runtimeReadModel struct {
	store       *sqlite.Store
	config      func() *config.Config
	paths       config.Paths
	memories    *memorystore.Manager
	skills      *skillstore.Manager
	cronService *cron.Service
	audit       *auditSink
}

var _ dashboard.Data = (*runtimeReadModel)(nil)

// DashboardSessions implements dashboard.Data.
func (m *runtimeReadModel) DashboardSessions(ctx context.Context, limit int) ([]dashboard.SessionInfo, error) {
	return m.dashboardSessions(ctx, limit, false)
}

// DashboardSessionsWithArchived is the archived-list extension.
func (m *runtimeReadModel) DashboardSessionsWithArchived(ctx context.Context, limit int, includeArchived bool) ([]dashboard.SessionInfo, error) {
	return m.dashboardSessions(ctx, limit, includeArchived)
}

func (m *runtimeReadModel) dashboardSessions(ctx context.Context, limit int, includeArchived bool) ([]dashboard.SessionInfo, error) {
	items, err := m.store.ListSessions(ctx, limit)
	if includeArchived {
		items, err = m.store.ListSessionsIncludingArchived(ctx, limit)
	}
	if err != nil {
		return nil, err
	}
	out := make([]dashboard.SessionInfo, 0, len(items))
	for _, item := range items {
		out = append(out, dashboard.SessionInfo{
			ID:                item.Session.ID,
			Archived:          item.Archived,
			ConversationID:    item.Session.ConversationID,
			ConversationKind:  string(item.ConversationKind),
			ConversationTitle: dashboardText(item.ConversationTitle, dashboardTextRunes),
			SessionKey:        item.SessionKey,
			Live:              item.SessionKey != "",
			Source:            string(item.Session.Source),
			Model:             item.Session.Model,
			Status:            string(item.Session.Status),
			StartedAt:         item.Session.StartedAt,
			EndedAt:           item.Session.EndedAt,
			EndReason:         item.Session.EndReason,
			MessageCount:      item.Session.MessageCount,
			ToolCallCount:     item.Session.ToolCallCount,
			Usage:             item.Session.Usage,
			Queue:             m.dashboardQueue(ctx, item.SessionKey),
		})
	}
	return out, nil
}

func (m *runtimeReadModel) dashboardQueue(ctx context.Context, key string) dashboard.QueueInfo {
	if m.store == nil || key == "" {
		return dashboard.QueueInfo{}
	}
	stats, err := m.store.SessionQueueKeyStats(ctx, key)
	if err != nil {
		return dashboard.QueueInfo{}
	}
	return dashboard.QueueInfo{
		Queued: stats.Queued, Dispatched: stats.Dispatched, Interrupted: stats.Interrupted,
		Terminal: stats.Terminal, OldestQueuedAt: stats.OldestQueuedAt,
	}
}

// DashboardSession implements dashboard.Data.
func (m *runtimeReadModel) DashboardSession(ctx context.Context, sessionID string, limit int) (dashboard.SessionDetail, error) {
	shown, err := m.store.ShowSession(ctx, sessionID)
	if err != nil {
		return dashboard.SessionDetail{}, err
	}
	activeID := shown.ActiveSessionID
	if activeID == "" {
		activeID = shown.Session.ID
	}
	stored, err := m.store.GetSession(ctx, activeID)
	if err != nil {
		return dashboard.SessionDetail{}, err
	}
	if limit <= 0 {
		limit = 200
	}
	if limit > 500 {
		limit = 500
	}
	title := ""
	kind := ""
	archived := false
	if conversation, err := m.store.GetConversation(ctx, stored.ConversationID); err == nil {
		title = conversation.Title
		kind = string(conversation.Kind)
		archived = conversation.ArchivedAt != nil
	} else if !model.IsCode(err, model.CodeNotFound) {
		return dashboard.SessionDetail{}, err
	}
	key, err := m.store.ActiveSessionKey(ctx, stored.ID)
	if err != nil {
		return dashboard.SessionDetail{}, err
	}
	history, err := m.store.RecentMessages(ctx, stored.ID, limit)
	if err != nil {
		return dashboard.SessionDetail{}, err
	}
	truncated := stored.MessageCount > len(history)
	messages := make([]dashboard.MessageInfo, 0, len(history))
	for _, message := range history {
		text := dashboardText(message.Text(), dashboardMessageRunes)
		if text == "" && message.HasToolCalls() {
			names := make([]string, 0, len(message.ToolCalls))
			for _, call := range message.ToolCalls {
				names = append(names, call.Name)
			}
			text = "[requested tools: " + strings.Join(names, ", ") + "]"
		}
		messages = append(messages, dashboard.MessageInfo{
			ID:           message.ID,
			Role:         string(message.Role),
			ToolName:     message.ToolName,
			Text:         text,
			HasToolCalls: message.HasToolCalls(),
			CreatedAt:    message.CreatedAt,
		})
	}
	return dashboard.SessionDetail{
		SessionInfo: dashboard.SessionInfo{
			ID:                shown.Session.ID,
			Archived:          archived,
			ConversationID:    stored.ConversationID,
			ConversationKind:  kind,
			ConversationTitle: dashboardText(title, dashboardTextRunes),
			SessionKey:        key,
			Live:              key != "",
			Source:            string(stored.Source),
			Model:             stored.Model,
			Status:            string(stored.Status),
			StartedAt:         stored.StartedAt,
			EndedAt:           stored.EndedAt,
			EndReason:         stored.EndReason,
			MessageCount:      stored.MessageCount,
			ToolCallCount:     stored.ToolCallCount,
			Usage:             stored.Usage,
			Queue:             m.dashboardQueue(ctx, key),
		},
		Messages:  messages,
		Truncated: truncated,
	}, nil
}

// DashboardMemory implements dashboard.Data.
func (m *runtimeReadModel) DashboardMemory(ctx context.Context) ([]dashboard.MemorySection, error) {
	if m.memories == nil {
		return nil, model.NewError(model.CodeUnavailable, "app.dashboard.memory", "memory manager is unavailable")
	}
	sections := make([]dashboard.MemorySection, 0, 2)
	for _, target := range []memorystore.Target{memorystore.TargetMemory, memorystore.TargetUser} {
		state, err := m.memories.State(target)
		if err != nil {
			return nil, err
		}
		entries := make([]string, 0, len(state.Entries))
		for _, entry := range state.Entries {
			entries = append(entries, dashboardText(entry, dashboardMessageRunes))
		}
		sections = append(sections, dashboard.MemorySection{
			Target:    string(state.Target),
			Entries:   entries,
			Chars:     state.Usage.Chars,
			Limit:     state.Usage.Limit,
			Remaining: state.Usage.Remaining,
			Percent:   state.Usage.Percent,
		})
	}
	return sections, nil
}

// DashboardSkills implements dashboard.Data.
func (m *runtimeReadModel) DashboardSkills(ctx context.Context) ([]dashboard.SkillInfo, error) {
	if m.skills == nil {
		return nil, model.NewError(model.CodeUnavailable, "app.dashboard.skills", "skill manager is unavailable")
	}
	entries, err := m.skills.List()
	if err != nil {
		return nil, err
	}
	out := make([]dashboard.SkillInfo, 0, len(entries))
	for _, entry := range entries {
		out = append(out, dashboard.SkillInfo{
			Name:        entry.Name,
			Description: dashboardText(entry.Description, dashboardTextRunes),
			Category:    entry.Category,
			Version:     entry.Version,
			Platforms:   append([]string(nil), entry.Platforms...),
			Tags:        append([]string(nil), entry.Tags...),
			Source:      string(entry.Source),
			ReadOnly:    entry.ReadOnly,
		})
	}
	return out, nil
}

// DashboardCron implements dashboard.Data.
func (m *runtimeReadModel) DashboardCron(ctx context.Context) ([]dashboard.CronJobInfo, error) {
	if m.cronService == nil {
		return nil, model.NewError(model.CodeUnavailable, "app.dashboard.cron", "cron service is unavailable")
	}
	jobs, err := m.cronService.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]dashboard.CronJobInfo, 0, len(jobs))
	for _, job := range jobs {
		out = append(out, dashboardCronJob(job))
	}
	return out, nil
}

// DashboardCronRuns implements dashboard.Data.
func (m *runtimeReadModel) DashboardCronRuns(ctx context.Context, ref string, limit int) ([]dashboard.CronRunInfo, error) {
	if m.cronService == nil {
		return nil, model.NewError(model.CodeUnavailable, "app.dashboard.cron", "cron service is unavailable")
	}
	runs, err := m.cronService.Runs(ctx, ref, limit)
	if err != nil {
		return nil, err
	}
	out := make([]dashboard.CronRunInfo, 0, len(runs))
	for _, run := range runs {
		out = append(out, dashboard.CronRunInfo{
			ID:        run.ID,
			JobID:     run.JobID,
			SessionID: run.SessionID,
			StartedAt: run.StartedAt,
			EndedAt:   run.EndedAt,
			Status:    string(run.Status),
			Output:    dashboardText(run.Output, dashboardMessageRunes),
			Error:     dashboardText(run.Error, dashboardMessageRunes),
		})
	}
	return out, nil
}

// DashboardCronAction implements dashboard.Data. The action is confirmed by
// the HTTP layer and recorded in the audit trail here.
func (m *runtimeReadModel) DashboardCronAction(ctx context.Context, action, ref string) (dashboard.CronJobInfo, error) {
	if m.cronService == nil {
		return dashboard.CronJobInfo{}, model.NewError(model.CodeUnavailable, "app.dashboard.cron", "cron service is unavailable")
	}
	var (
		job model.CronJob
		err error
	)
	switch action {
	case "pause":
		job, err = m.cronService.Pause(ctx, ref)
	case "resume":
		job, err = m.cronService.Resume(ctx, ref)
	case "run":
		job, err = m.cronService.RunNow(ctx, ref)
	default:
		return dashboard.CronJobInfo{}, model.NewError(model.CodeInvalidInput, "app.dashboard.cron",
			"unsupported cron action "+action)
	}
	if err != nil {
		detail := "failed: " + dashboardText(err.Error(), 240)
		m.audit.DashboardAction("cron."+action, ref, detail)
		return dashboard.CronJobInfo{}, err
	}
	m.audit.DashboardAction("cron."+action, job.ID, "job="+dashboardText(job.Name, 120))
	return dashboardCronJob(job), nil
}

func dashboardCronJob(job model.CronJob) dashboard.CronJobInfo {
	info := dashboard.CronJobInfo{
		ID:           job.ID,
		Name:         dashboardText(job.Name, dashboardTextRunes),
		ScheduleKind: string(job.ScheduleKind),
		ScheduleExpr: dashboardText(job.ScheduleExpr, dashboardTextRunes),
		Timezone:     job.Timezone,
		Prompt:       dashboardText(job.Prompt, dashboardMessageRunes),
		Skills:       append([]string(nil), job.Skills...),
		Workdir:      job.Workdir,
		Script:       strings.TrimSpace(job.Script) != "",
		Paused:       job.Paused,
		NextRunAt:    job.NextRunAt,
		LastRunAt:    job.LastRunAt,
		LastStatus:   job.LastStatus,
		LastError:    dashboardText(job.LastError, dashboardTextRunes),
		CreatedAt:    job.CreatedAt,
		UpdatedAt:    job.UpdatedAt,
	}
	if job.Delivery != nil {
		info.Delivery = &dashboard.DeliveryInfo{Platform: job.Delivery.Platform}
	}
	return info
}

// DashboardConfig implements dashboard.Data. Only non-secret fields are
// copied; literal API keys and provider key environment values never leave
// the config package.
func (m *runtimeReadModel) DashboardConfig(ctx context.Context) (dashboard.ConfigInfo, error) {
	cfg := m.config()
	if cfg == nil {
		return dashboard.ConfigInfo{}, model.NewError(model.CodeUnavailable, "app.dashboard.config",
			"configuration is unavailable")
	}
	info := dashboard.ConfigInfo{
		Profile: cfg.Profile,
		Model: dashboard.ModelInfo{
			Default:         cfg.Model.Default,
			Fallbacks:       append([]string(nil), cfg.Model.Fallbacks...),
			MaxOutputTokens: cfg.Model.MaxOutputTokens,
			Temperature:     cfg.Model.Temperature,
		},
		Agent: dashboard.AgentInfo{
			Workspace:            cfg.Agent.Workspace,
			MaxIterations:        cfg.Agent.MaxIterations,
			MaxTokensPerTurn:     cfg.Agent.MaxTokensPerTurn,
			MaxCostPerSessionUSD: cfg.Agent.MaxCostPerSessionUSD,
			InterruptBehavior:    cfg.Agent.InterruptBehavior,
		},
		Terminal: dashboard.TerminalInfo{
			Backend:        cfg.Terminal.Backend,
			TimeoutSeconds: cfg.Terminal.TimeoutSeconds,
			MaxOutputChars: cfg.Terminal.MaxOutputChars,
			DockerImage:    cfg.Terminal.Docker.Image,
			DockerNetwork:  cfg.Terminal.Docker.Network,
			SSHHost:        cfg.Terminal.SSH.Host,
			SSHUser:        cfg.Terminal.SSH.User,
			SSHWorkspace:   cfg.Terminal.SSH.Workspace,
		},
		Approvals: dashboard.ApprovalsInfo{
			Mode:             cfg.Approvals.Mode,
			TimeoutSeconds:   cfg.Approvals.TimeoutSeconds,
			CronMode:         cfg.Approvals.CronMode,
			AllowlistEntries: len(cfg.Approvals.CommandAllowlist),
		},
		Gateway: dashboard.GatewayInfo{
			Enabled:         cfg.Gateway.Enabled,
			DefaultDeny:     cfg.Gateway.DefaultDeny,
			Pairing:         cfg.Gateway.Pairing.Enabled,
			TelegramEnabled: cfg.Gateway.Telegram.Enabled,
			WebhookEnabled:  cfg.Gateway.Webhook.Enabled,
			WebhookRoutes:   len(cfg.Gateway.Webhook.Routes),
		},
		Cron: dashboard.CronInfo{
			Enabled:               cfg.Cron.Enabled,
			MaxParallelJobs:       cfg.Cron.MaxParallelJobs,
			DefaultTimeoutSeconds: cfg.Cron.DefaultTimeoutSeconds,
			CatchUpGraceSeconds:   cfg.Cron.CatchUpGraceSeconds,
		},
		Delegation: dashboard.DelegationInfo{
			Enabled:               cfg.Delegation.Enabled,
			MaxConcurrentChildren: cfg.Delegation.MaxConcurrentChildren,
			MaxIterations:         cfg.Delegation.MaxIterations,
			MaxSpawnDepth:         cfg.Delegation.MaxSpawnDepth,
			Model:                 cfg.Delegation.Model,
		},
		Memory: dashboard.MemoryInfo{
			MemoryLimitChars: cfg.Memory.MemoryLimitChars,
			UserLimitChars:   cfg.Memory.UserLimitChars,
			AutoCurate:       cfg.Memory.AutoCurate,
		},
		Skills: dashboard.SkillsInfo{
			ExternalDirs:     len(cfg.Skills.ExternalDirs),
			IndexTokenBudget: cfg.Skills.IndexTokenBudget,
			AllowAgentCreate: cfg.Skills.AllowAgentCreate,
		},
		Logging: dashboard.LoggingInfo{
			Level:     cfg.Logging.Level,
			Format:    cfg.Logging.Format,
			File:      cfg.Logging.File,
			AuditFile: cfg.Logging.AuditFile,
		},
	}
	names := make([]string, 0, len(cfg.Providers))
	for name := range cfg.Providers {
		names = append(names, name)
	}
	sort.Strings(names)
	info.Providers = make([]dashboard.ProviderInfo, 0, len(names))
	for _, name := range names {
		provider := cfg.Providers[name]
		keyCount := len(provider.APIKeys)
		if strings.TrimSpace(provider.APIKey) != "" {
			keyCount++
		}
		info.Providers = append(info.Providers, dashboard.ProviderInfo{
			Name:     name,
			Type:     provider.Type,
			BaseURL:  provider.BaseURL,
			KeyEnv:   append([]string(nil), provider.APIKeyEnv...),
			KeyCount: keyCount,
			HasKey:   keyCount > 0 || len(provider.APIKeyEnv) > 0,
		})
	}
	tasks := make([]string, 0, len(cfg.Auxiliary))
	for task := range cfg.Auxiliary {
		tasks = append(tasks, task)
	}
	sort.Strings(tasks)
	info.Auxiliary = make([]dashboard.AuxInfo, 0, len(tasks))
	for _, task := range tasks {
		aux := cfg.Auxiliary[task]
		info.Auxiliary = append(info.Auxiliary, dashboard.AuxInfo{
			Task:      task,
			Provider:  aux.Provider,
			Model:     aux.Model,
			Fallbacks: append([]string(nil), aux.Fallbacks...),
		})
	}
	return info, nil
}

// DashboardAudit implements dashboard.Data. It reads the newest daily audit
// file backwards and returns at most limit parsed events.
func (m *runtimeReadModel) DashboardAudit(ctx context.Context, limit int) ([]observability.AuditEvent, error) {
	if limit <= 0 {
		limit = 200
	}
	if limit > 500 {
		limit = 500
	}
	if err := ctx.Err(); err != nil {
		return nil, model.WrapError(model.CodeCanceled, "app.dashboard.audit", err)
	}
	path := m.dashboardAuditPath()
	if path == "" {
		return []observability.AuditEvent{}, nil
	}
	events, err := readAuditTail(path, limit)
	if err != nil {
		return nil, err
	}
	return events, nil
}

// dashboardAuditPath picks the newest daily audit file, falling back to the
// configured base path for custom non-daily writers.
func (m *runtimeReadModel) dashboardAuditPath() string {
	base := ""
	if m.config() != nil {
		base = strings.TrimSpace(m.config().Logging.AuditFile)
	}
	if base == "" {
		base = filepath.Join(m.paths.LogsDir(), "audit.jsonl")
	}
	ext := filepath.Ext(base)
	prefix := strings.TrimSuffix(filepath.Base(base), ext)
	pattern := filepath.Join(filepath.Dir(base), prefix+"-*"+ext)
	matches, _ := filepath.Glob(pattern)
	if len(matches) > 0 {
		sort.Strings(matches)
		return matches[len(matches)-1]
	}
	if _, err := os.Stat(base); err == nil {
		return base
	}
	return ""
}

func readAuditTail(path string, limit int) ([]observability.AuditEvent, error) {
	file, err := os.Open(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return []observability.AuditEvent{}, nil
		}
		return nil, model.WrapError(model.CodeInternal, "app.dashboard.audit", err)
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.dashboard.audit", err)
	}
	size := info.Size()
	start := int64(0)
	if size > dashboardAuditReadBytes {
		start = size - dashboardAuditReadBytes
	}
	buffer := make([]byte, size-start)
	if len(buffer) > 0 {
		if _, err := file.ReadAt(buffer, start); err != nil && !errors.Is(err, io.EOF) {
			return nil, model.WrapError(model.CodeInternal, "app.dashboard.audit", err)
		}
	}
	if start > 0 {
		// Drop the partial first line.
		if index := bytes.IndexByte(buffer, '\n'); index >= 0 {
			buffer = buffer[index+1:]
		} else {
			buffer = nil
		}
	}
	lines := bytes.Split(buffer, []byte{'\n'})
	events := make([]observability.AuditEvent, 0, limit)
	for _, line := range lines {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var event observability.AuditEvent
		if err := json.Unmarshal(line, &event); err != nil {
			continue
		}
		events = append(events, event)
	}
	if len(events) > limit {
		events = events[len(events)-limit:]
	}
	return events, nil
}

// DashboardUsage implements dashboard.Data.
func (m *runtimeReadModel) DashboardUsage(ctx context.Context, query dashboard.UsageQuery) (model.UsageSummary, error) {
	return m.store.QueryUsage(ctx, model.UsageFilter{
		Since:     query.Since,
		Until:     query.Until,
		SessionID: query.SessionID,
		Model:     query.Model,
	})
}

// dashboardText redacts common credential patterns, then bounds the value.
func dashboardText(value string, limit int) string {
	value = observability.RedactString(value)
	if limit <= 0 {
		return value
	}
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return strings.TrimSpace(string(runes[:limit])) + "…(truncated)"
}

// Runtime delegates the dashboard.Data surface to its isolated ReadModel so
// legacy callers and tests keep working while HTTP handlers depend on the
// smaller type.
func (r *Runtime) DashboardSessions(ctx context.Context, limit int) ([]dashboard.SessionInfo, error) {
	return r.readModel.DashboardSessions(ctx, limit)
}
func (r *Runtime) DashboardSessionsWithArchived(ctx context.Context, limit int, includeArchived bool) ([]dashboard.SessionInfo, error) {
	return r.readModel.DashboardSessionsWithArchived(ctx, limit, includeArchived)
}
func (r *Runtime) DashboardSession(ctx context.Context, sessionID string, limit int) (dashboard.SessionDetail, error) {
	return r.readModel.DashboardSession(ctx, sessionID, limit)
}
func (r *Runtime) DashboardMemory(ctx context.Context) ([]dashboard.MemorySection, error) {
	return r.readModel.DashboardMemory(ctx)
}
func (r *Runtime) DashboardSkills(ctx context.Context) ([]dashboard.SkillInfo, error) {
	return r.readModel.DashboardSkills(ctx)
}
func (r *Runtime) DashboardCron(ctx context.Context) ([]dashboard.CronJobInfo, error) {
	return r.readModel.DashboardCron(ctx)
}
func (r *Runtime) DashboardCronRuns(ctx context.Context, ref string, limit int) ([]dashboard.CronRunInfo, error) {
	return r.readModel.DashboardCronRuns(ctx, ref, limit)
}
func (r *Runtime) DashboardCronAction(ctx context.Context, action, ref string) (dashboard.CronJobInfo, error) {
	return r.readModel.DashboardCronAction(ctx, action, ref)
}
func (r *Runtime) DashboardConfig(ctx context.Context) (dashboard.ConfigInfo, error) {
	return r.readModel.DashboardConfig(ctx)
}
func (r *Runtime) DashboardAudit(ctx context.Context, limit int) ([]observability.AuditEvent, error) {
	return r.readModel.DashboardAudit(ctx, limit)
}
func (r *Runtime) DashboardUsage(ctx context.Context, query dashboard.UsageQuery) (model.UsageSummary, error) {
	return r.readModel.DashboardUsage(ctx, query)
}
