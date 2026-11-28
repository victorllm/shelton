package config

import (
	"fmt"
	"sort"
	"strings"
)

var (
	providerTypes = map[string]bool{
		"openai_chat":        true,
		"openai_responses":   true,
		"anthropic_messages": true,
	}
	approvalModes = map[string]bool{
		"manual": true,
		"smart":  true,
		"off":    true,
	}
	interruptBehaviors = map[string]bool{
		"interrupt": true,
		"queue":     true,
	}
	logLevels = map[string]bool{
		"debug": true,
		"info":  true,
		"warn":  true,
		"error": true,
	}
	logFormats = map[string]bool{
		"text": true,
		"json": true,
	}
)

// ValidationError aggregates all semantic configuration problems.
type ValidationError struct {
	Problems []string
}

func (e *ValidationError) Error() string {
	return "invalid configuration:\n  - " + strings.Join(e.Problems, "\n  - ")
}

// Validate checks semantic constraints. It returns all discovered problems,
// not just the first one.
func (c *Config) Validate() error {
	var problems []string
	add := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf(format, args...))
	}

	if c.ConfigVersion != ConfigVersion {
		add("config_version must be %d (got %d)", ConfigVersion, c.ConfigVersion)
	}
	if strings.TrimSpace(c.Server.Socket) == "" {
		add("server.socket must not be empty")
	}

	if c.Model.MaxOutputTokens <= 0 {
		add("model.max_output_tokens must be > 0")
	}
	if c.Model.Temperature < 0 || c.Model.Temperature > 2 {
		add("model.temperature must be between 0 and 2")
	}

	for _, name := range sortedKeys(c.Providers) {
		p := c.Providers[name]
		if strings.TrimSpace(name) == "" {
			add("providers: provider name must not be empty")
		}
		if !providerTypes[p.Type] {
			add("providers.%s.type must be one of openai_chat, openai_responses, anthropic_messages", name)
		}
	}

	if c.Agent.MaxIterations <= 0 {
		add("agent.max_iterations must be > 0")
	}
	if c.Agent.MaxTokensPerTurn <= 0 {
		add("agent.max_tokens_per_turn must be > 0")
	}
	if c.Agent.MaxCostPerSessionUSD < 0 {
		add("agent.max_cost_per_session_usd must be >= 0")
	}
	if !interruptBehaviors[c.Agent.InterruptBehavior] {
		add("agent.interrupt_behavior must be interrupt or queue")
	}
	if strings.TrimSpace(c.Agent.Workspace) == "" {
		add("agent.workspace must not be empty")
	}

	if c.Context.PreflightThreshold <= 0 || c.Context.PreflightThreshold >= 1 {
		add("context.preflight_threshold must be > 0 and < 1")
	}
	if c.Context.GatewayThreshold <= 0 || c.Context.GatewayThreshold > 1 {
		add("context.gateway_threshold must be > 0 and <= 1")
	}
	if c.Context.ProtectLastN <= 0 {
		add("context.protect_last_n must be > 0")
	}
	if c.Context.MicroCompactChars <= 0 {
		add("context.micro_compact_chars must be > 0")
	}
	if c.Context.ArtifactTTLDays < 0 {
		add("context.artifact_ttl_days must be >= 0")
	}

	if c.Memory.MemoryLimitChars <= 0 {
		add("memory.memory_limit_chars must be > 0")
	}
	if c.Memory.UserLimitChars <= 0 {
		add("memory.user_limit_chars must be > 0")
	}
	if c.Skills.IndexTokenBudget <= 0 {
		add("skills.index_token_budget must be > 0")
	}

	switch c.Terminal.Backend {
	case "local":
	case "docker":
		if strings.TrimSpace(c.Terminal.Docker.Image) == "" {
			add("terminal.docker.image must not be empty when terminal.backend is docker")
		}
	case "ssh":
		if strings.TrimSpace(c.Terminal.SSH.Host) == "" {
			add("terminal.ssh.host must not be empty when terminal.backend is ssh")
		}
		if strings.TrimSpace(c.Terminal.SSH.User) == "" {
			add("terminal.ssh.user must not be empty when terminal.backend is ssh")
		}
	default:
		add("terminal.backend must be local, docker or ssh")
	}
	if c.Terminal.TimeoutSeconds <= 0 {
		add("terminal.timeout_seconds must be > 0")
	}
	if c.Terminal.MaxOutputChars <= 0 {
		add("terminal.max_output_chars must be > 0")
	}

	if !approvalModes[c.Approvals.Mode] {
		add("approvals.mode must be manual, smart or off")
	}
	if c.Approvals.TimeoutSeconds <= 0 {
		add("approvals.timeout_seconds must be > 0")
	}
	if c.Gateway.Enabled && c.Gateway.Telegram.Enabled && strings.TrimSpace(c.Gateway.Telegram.TokenEnv) == "" {
		add("gateway.telegram.token_env must not be empty when Telegram is enabled")
	}
	if c.Gateway.Enabled && c.Gateway.Webhook.Enabled {
		if strings.TrimSpace(c.Gateway.Webhook.Listen) == "" {
			add("gateway.webhook.listen must not be empty when the webhook adapter is enabled")
		}
		if strings.TrimSpace(c.Gateway.Webhook.SharedSecretEnv) == "" {
			add("gateway.webhook.shared_secret_env must not be empty when the webhook adapter is enabled")
		}
	}

	if c.Cron.MaxParallelJobs <= 0 {
		add("cron.max_parallel_jobs must be > 0")
	}
	if c.Cron.DefaultTimeoutSeconds <= 0 {
		add("cron.default_timeout_seconds must be > 0")
	}
	if c.Cron.CatchUpGraceSeconds < 0 {
		add("cron.catch_up_grace_seconds must be >= 0")
	}

	if c.Delegation.MaxConcurrentChildren <= 0 {
		add("delegation.max_concurrent_children must be > 0")
	}
	if c.Delegation.MaxIterations <= 0 {
		add("delegation.max_iterations must be > 0")
	}
	if c.Delegation.MaxSpawnDepth < 0 {
		add("delegation.max_spawn_depth must be >= 0")
	}

	for _, name := range sortedKeys(c.MCP.Servers) {
		server := c.MCP.Servers[name]
		if strings.TrimSpace(name) == "" {
			add("mcp.servers: server name must not be empty")
		}
		if server.Enabled && strings.TrimSpace(server.Command) == "" {
			add("mcp.servers.%s.command must not be empty when enabled", name)
		}
	}

	if !logLevels[c.Logging.Level] {
		add("logging.level must be one of debug, info, warn, error")
	}
	if !logFormats[c.Logging.Format] {
		add("logging.format must be text or json")
	}

	if len(problems) == 0 {
		return nil
	}
	return &ValidationError{Problems: problems}
}

// Warnings returns non-fatal configuration concerns.
func (c *Config) Warnings() []string {
	var warnings []string
	add := func(format string, args ...any) {
		warnings = append(warnings, fmt.Sprintf(format, args...))
	}

	if strings.TrimSpace(c.Model.Default) == "" {
		add("model.default is empty; chat will fail until a model is configured")
	}

	for _, name := range sortedKeys(c.Providers) {
		p := c.Providers[name]
		if strings.TrimSpace(p.BaseURL) == "" {
			add("providers.%s.base_url is empty; the provider default may be used", name)
		}
		if p.APIKey != "" {
			add("providers.%s.api_key is set in config; prefer api_key_env or .env", name)
		}
		if strings.TrimSpace(p.APIKeyEnv) == "" && p.APIKey == "" {
			add("providers.%s has no api_key_env/api_key; local endpoints may still work", name)
		}
	}
	for _, name := range sortedKeys(c.Auxiliary) {
		aux := c.Auxiliary[name]
		if strings.TrimSpace(aux.Model) == "" && strings.TrimSpace(aux.Provider) == "" {
			add("auxiliary.%s is empty; it will inherit the primary model", name)
		}
	}

	if c.Terminal.Backend == "ssh" && strings.TrimSpace(c.Terminal.SSH.Key) == "" {
		add("terminal.ssh.key is empty; SSH agent or default keys will be used")
	}

	if c.Approvals.Mode == "off" {
		add("approvals.mode=off disables dangerous-command prompts; only use in trusted environments")
	}
	if !c.Gateway.DefaultDeny {
		add("gateway.default_deny=false allows unknown users; verify allowlists and pairing")
	}
	if c.Gateway.Enabled && !c.Gateway.Telegram.Enabled && !c.Gateway.Webhook.Enabled {
		add("gateway is enabled but no messaging adapter is enabled")
	}
	if c.Gateway.Telegram.AllowAllUsers {
		add("gateway.telegram.allow_all_users=true allows every Telegram user; prefer allowlists or pairing")
	}
	if c.Gateway.AllowAllUsers {
		add("gateway.allow_all_users=true authorizes every user on every platform; prefer allowlists or pairing")
	}

	if !c.Security.ScanContextFiles {
		add("security.scan_context_files=false disables prompt-injection scanning for project files")
	}
	if !c.Security.ScanSkills {
		add("security.scan_skills=false disables skill scanning")
	}
	if !c.Security.ScanMemory {
		add("security.scan_memory=false disables memory scanning")
	}
	if !c.Security.RedactSecrets {
		add("security.redact_secrets=false may expose secrets in logs/tool results")
	}
	if !c.Security.SSRFProtection {
		add("security.ssrf_protection=false allows tools to reach private network addresses")
	}

	return warnings
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
