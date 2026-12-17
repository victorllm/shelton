package config

import (
	"fmt"
	"math"
	"net"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"shelton/internal/security"
)

var (
	mcpServerName     = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,23}$`)
	mcpEnvName        = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	mcpHTTPHeaderName = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+\\-.^_`|~]+$")
	dockerImage       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,511}$`)
	dockerNetworkName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
	sshHostName       = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._:%-]{0,252}$`)
	sshBracketedHost  = regexp.MustCompile(`^\[[0-9A-Fa-f:.]+\]$`)
	sshUser           = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$`)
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
	cronApprovalModes = map[string]bool{
		"deny":       true,
		"allow_safe": true,
	}
	interruptBehaviors = map[string]bool{
		"interrupt": true,
		"queue":     true,
	}
	mcpForbiddenHTTPHeaders = map[string]bool{
		"host":              true,
		"content-length":    true,
		"content-type":      true,
		"accept":            true,
		"connection":        true,
		"transfer-encoding": true,
		"keep-alive":        true,
		"proxy-connection":  true,
		"te":                true,
		"trailer":           true,
		"upgrade":           true,
		"mcp-session-id":    true,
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
	if c.Server.SessionCacheSize != 0 &&
		(c.Server.SessionCacheSize < 1 || c.Server.SessionCacheSize > 10000) {
		add("server.session_cache_size must be 0 (default) or between 1 and 10000")
	}
	if c.Server.SessionIdleTimeoutSeconds != 0 &&
		(c.Server.SessionIdleTimeoutSeconds < 60 || c.Server.SessionIdleTimeoutSeconds > 86400) {
		add("server.session_idle_timeout_seconds must be 0 (default) or between 60 and 86400")
	}

	if c.Model.MaxOutputTokens <= 0 {
		add("model.max_output_tokens must be > 0")
	}
	if c.Model.Temperature < 0 || c.Model.Temperature > 2 {
		add("model.temperature must be between 0 and 2")
	}
	seenFallbacks := make(map[string]bool, len(c.Model.Fallbacks))
	for index, raw := range c.Model.Fallbacks {
		spec := strings.TrimSpace(raw)
		if spec == "" {
			add("model.fallbacks[%d] must not be empty", index)
			continue
		}
		if spec != raw {
			add("model.fallbacks[%d] must not have surrounding whitespace", index)
		}
		if spec == strings.TrimSpace(c.Model.Default) {
			add("model.fallbacks[%d] repeats model.default", index)
		}
		if seenFallbacks[spec] {
			add("model.fallbacks[%d] duplicates %q", index, spec)
		}
		seenFallbacks[spec] = true
	}
	for _, spec := range sortedKeys(c.Model.Pricing) {
		if spec != strings.TrimSpace(spec) || spec == "" {
			add("model.pricing keys must be non-empty model specs without surrounding whitespace")
			continue
		}
		pricing := c.Model.Pricing[spec]
		values := map[string]float64{
			"input_per_million":       pricing.InputPerMillion,
			"output_per_million":      pricing.OutputPerMillion,
			"cache_read_per_million":  pricing.CacheReadPerMillion,
			"cache_write_per_million": pricing.CacheWritePerMillion,
		}
		for _, field := range []string{"input_per_million", "output_per_million", "cache_read_per_million", "cache_write_per_million"} {
			value := values[field]
			if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
				add("model.pricing[%s].%s must be a non-negative finite number", spec, field)
			}
		}
	}
	for _, spec := range sortedKeys(c.Model.Metadata) {
		if spec != strings.TrimSpace(spec) || spec == "" {
			add("model.metadata keys must be non-empty model specs without surrounding whitespace")
			continue
		}
		metadata := c.Model.Metadata[spec]
		if metadata.ContextWindow == 0 && metadata.MaxOutputTokens == 0 &&
			metadata.SupportsTools == nil && metadata.SupportsVision == nil &&
			metadata.SupportsReasoning == nil && metadata.SupportsStreaming == nil {
			add("model.metadata[%s] must set at least one field", spec)
		}
		if metadata.ContextWindow < 0 || metadata.MaxOutputTokens < 0 {
			add("model.metadata[%s].context_window/max_output_tokens must be >= 0", spec)
		}
		if metadata.ContextWindow > 0 && metadata.MaxOutputTokens > metadata.ContextWindow {
			add("model.metadata[%s].max_output_tokens must not exceed context_window", spec)
		}
	}

	for _, name := range sortedKeys(c.Providers) {
		p := c.Providers[name]
		if strings.TrimSpace(name) == "" {
			add("providers: provider name must not be empty")
		}
		if !providerTypes[p.Type] {
			add("providers.%s.type must be one of openai_chat, openai_responses, anthropic_messages", name)
		}
		if p.CacheTTL != "" {
			if p.Type != "anthropic_messages" {
				add("providers.%s.cache_ttl is only supported for anthropic_messages", name)
			} else if p.CacheTTL != "5m" && p.CacheTTL != "1h" {
				add("providers.%s.cache_ttl must be \"5m\" or \"1h\"", name)
			}
		}
		if p.TimeoutSeconds != 0 && (p.TimeoutSeconds < 1 || p.TimeoutSeconds > 900) {
			add("providers.%s.timeout_seconds must be 0 (default) or between 1 and 900", name)
		}
		if p.StreamIdleTimeoutSeconds != 0 &&
			(p.StreamIdleTimeoutSeconds < 1 || p.StreamIdleTimeoutSeconds > 600) {
			add("providers.%s.stream_idle_timeout_seconds must be 0 (default) or between 1 and 600", name)
		}
		if p.Retry.MaxAttempts < 0 || p.Retry.MaxAttempts > 5 {
			add("providers.%s.retry.max_attempts must be between 0 and 5", name)
		}
		if p.Retry.InitialBackoffMS < 0 || p.Retry.InitialBackoffMS > 60000 {
			add("providers.%s.retry.initial_backoff_ms must be between 0 and 60000", name)
		}
		if p.Retry.MaxBackoffMS < 0 || p.Retry.MaxBackoffMS > 300000 {
			add("providers.%s.retry.max_backoff_ms must be between 0 and 300000", name)
		}
		if p.Retry.InitialBackoffMS > 0 && p.Retry.MaxBackoffMS > 0 &&
			p.Retry.MaxBackoffMS < p.Retry.InitialBackoffMS {
			add("providers.%s.retry.max_backoff_ms must not be less than initial_backoff_ms", name)
		}
		seenEnv := make(map[string]bool, len(p.APIKeyEnv))
		for index, raw := range p.APIKeyEnv {
			envName := strings.TrimSpace(raw)
			if !mcpEnvName.MatchString(envName) {
				add("providers.%s.api_key_env[%d] must be a valid environment variable name", name, index)
				continue
			}
			if envName != raw {
				add("providers.%s.api_key_env[%d] must not have surrounding whitespace", name, index)
			}
			if seenEnv[envName] {
				add("providers.%s.api_key_env[%d] duplicates %s", name, index, envName)
			}
			seenEnv[envName] = true
		}
		seenKeys := make(map[string]bool, len(p.APIKeys))
		for index, key := range p.APIKeys {
			if strings.TrimSpace(key) == "" {
				add("providers.%s.keys[%d] must not be empty", name, index)
				continue
			}
			if key != strings.TrimSpace(key) {
				add("providers.%s.keys[%d] must not have surrounding whitespace", name, index)
			}
			if strings.ContainsAny(key, "\x00\r\n") {
				add("providers.%s.keys[%d] contains an unsupported character", name, index)
			}
			if seenKeys[key] {
				add("providers.%s.keys[%d] duplicates an earlier key", name, index)
			}
			seenKeys[key] = true
		}
	}

	for _, name := range sortedKeys(c.Auxiliary) {
		aux := c.Auxiliary[name]
		if strings.TrimSpace(aux.BaseURL) != "" || strings.TrimSpace(aux.APIKeyEnv) != "" {
			add("auxiliary.%s.base_url/api_key_env are reserved; register a provider and use provider/model instead", name)
		}
		seen := make(map[string]bool, len(aux.Fallbacks))
		for index, raw := range aux.Fallbacks {
			spec := strings.TrimSpace(raw)
			if spec == "" {
				add("auxiliary.%s.fallbacks[%d] must not be empty", name, index)
				continue
			}
			if spec != raw {
				add("auxiliary.%s.fallbacks[%d] must not have surrounding whitespace", name, index)
			}
			if seen[spec] {
				add("auxiliary.%s.fallbacks[%d] duplicates %q", name, index, spec)
			}
			seen[spec] = true
		}
	}

	if c.Agent.MaxIterations <= 0 {
		add("agent.max_iterations must be > 0")
	}
	if c.Agent.MaxTokensPerTurn < 0 {
		add("agent.max_tokens_per_turn must be >= 0 (0 disables the cap)")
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
	for index, raw := range c.Agent.WorkspaceRoots {
		root := strings.TrimSpace(raw)
		if root == "" {
			add("agent.workspace_roots[%d] must not be empty", index)
			continue
		}
		if !filepath.IsAbs(root) {
			add("agent.workspace_roots[%d] must be an absolute path", index)
		}
	}

	if c.Context.PreflightThreshold <= 0 || c.Context.PreflightThreshold >= 1 {
		add("context.preflight_threshold must be > 0 and < 1")
	}
	if c.Context.GatewayThreshold < 0 || c.Context.GatewayThreshold > 1 {
		add("context.gateway_threshold must be between 0 and 1 (0 disables background compaction)")
	}
	if c.Context.ProtectLastN <= 0 {
		add("context.protect_last_n must be > 0")
	}
	if c.Attachments.MaxPerMessage < 0 || c.Attachments.MaxPerMessage > 16 {
		add("attachments.max_per_message must be between 0 and 16 (0 uses the default)")
	}
	if c.Attachments.MaxImageBytes < 0 || c.Attachments.MaxImageBytes > 64<<20 {
		add("attachments.max_image_bytes must be between 0 and 67108864 (0 uses the default)")
	}
	if c.Attachments.MaxFileBytes < 0 || c.Attachments.MaxFileBytes > 8<<20 {
		add("attachments.max_file_bytes must be between 0 and 8388608 (0 uses the default)")
	}
	if c.Attachments.MaxTotalBytes < 0 {
		add("attachments.max_total_bytes must not be negative")
	}
	if c.Attachments.RetentionDays < 0 || c.Attachments.RetentionDays > 3650 {
		add("attachments.retention_days must be between 0 and 3650")
	}
	allowedImages := map[string]bool{"image/png": true, "image/jpeg": true, "image/gif": true}
	for _, mimeType := range c.Attachments.AllowedImageTypes {
		if !allowedImages[strings.ToLower(strings.TrimSpace(mimeType))] {
			add("attachments.allowed_image_types contains unsupported type %q", mimeType)
		}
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

	if c.Checkpoint.MaxFileBytes <= 0 {
		add("checkpoint.max_file_bytes must be > 0")
	}
	if c.Checkpoint.MaxRepoBytes <= 0 {
		add("checkpoint.max_repo_bytes must be > 0")
	}
	if c.Checkpoint.MaxFileBytes > 0 && c.Checkpoint.MaxRepoBytes > 0 &&
		c.Checkpoint.MaxFileBytes > c.Checkpoint.MaxRepoBytes {
		add("checkpoint.max_file_bytes must not exceed checkpoint.max_repo_bytes")
	}
	if c.Checkpoint.MaxCheckpoints <= 0 || c.Checkpoint.MaxCheckpoints > 500 {
		add("checkpoint.max_checkpoints must be between 1 and 500")
	}
	if len(c.Checkpoint.Exclude) > 100 {
		add("checkpoint.exclude must contain at most 100 patterns")
	}
	seenExcludes := make(map[string]bool, len(c.Checkpoint.Exclude))
	for index, raw := range c.Checkpoint.Exclude {
		pattern := strings.TrimSpace(raw)
		if pattern == "" {
			add("checkpoint.exclude[%d] must not be empty", index)
			continue
		}
		if pattern != raw {
			add("checkpoint.exclude[%d] must not have surrounding whitespace", index)
		}
		if len([]rune(pattern)) > 256 {
			add("checkpoint.exclude[%d] is too long", index)
		}
		if strings.ContainsAny(pattern, "\x00\r\n") {
			add("checkpoint.exclude[%d] contains unsupported characters", index)
			continue
		}
		if seenExcludes[pattern] {
			add("checkpoint.exclude[%d] duplicates %q", index, pattern)
		}
		seenExcludes[pattern] = true
		if path.IsAbs(pattern) || strings.HasPrefix(pattern, "../") || strings.Contains(pattern, "/../") {
			add("checkpoint.exclude[%d] must be a workspace-relative pattern", index)
			continue
		}
		if _, err := path.Match(strings.TrimSuffix(pattern, "/"), "probe"); err != nil {
			add("checkpoint.exclude[%d] is not a valid glob pattern", index)
		}
	}
	if c.Checkpoint.Enabled && c.Terminal.Backend == "ssh" {
		add("checkpoint.enabled is not supported with the ssh terminal backend")
	}

	switch c.Terminal.Backend {
	case "local":
	case "docker":
		image := strings.TrimSpace(c.Terminal.Docker.Image)
		if image == "" {
			add("terminal.docker.image must not be empty when terminal.backend is docker")
		} else if !dockerImage.MatchString(image) {
			add("terminal.docker.image contains unsupported characters")
		}
		network := strings.TrimSpace(c.Terminal.Docker.Network)
		if network != "" && !dockerNetworkName.MatchString(network) {
			add("terminal.docker.network contains unsupported characters")
		}
	case "ssh":
		host := strings.TrimSpace(c.Terminal.SSH.Host)
		if host == "" {
			add("terminal.ssh.host must not be empty when terminal.backend is ssh")
		} else if !sshHostName.MatchString(host) && !sshBracketedHost.MatchString(host) {
			add("terminal.ssh.host contains unsupported characters")
		}
		if strings.TrimSpace(c.Terminal.SSH.User) == "" {
			add("terminal.ssh.user must not be empty when terminal.backend is ssh")
		} else if !sshUser.MatchString(strings.TrimSpace(c.Terminal.SSH.User)) {
			add("terminal.ssh.user contains unsupported characters")
		}
		if c.Terminal.SSH.Port < 1 || c.Terminal.SSH.Port > 65535 {
			add("terminal.ssh.port must be between 1 and 65535")
		}
		workspace := strings.TrimSpace(c.Terminal.SSH.Workspace)
		if workspace == "" {
			add("terminal.ssh.workspace must be set to an absolute remote directory when terminal.backend is ssh")
		} else if !path.IsAbs(workspace) {
			add("terminal.ssh.workspace must be an absolute remote path")
		} else if strings.ContainsAny(workspace, "\x00\r\n") {
			add("terminal.ssh.workspace contains unsupported characters")
		}
		if c.Terminal.SSH.Key != "" && strings.ContainsAny(c.Terminal.SSH.Key, "\x00\r\n") {
			add("terminal.ssh.key contains unsupported characters")
		}
		if c.Terminal.SSH.KnownHosts != "" && strings.ContainsAny(c.Terminal.SSH.KnownHosts, "\x00\r\n") {
			add("terminal.ssh.known_hosts contains unsupported characters")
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
	if !cronApprovalModes[c.Approvals.CronMode] {
		add("approvals.cron_mode must be deny or allow_safe")
	}
	switch strings.ToLower(strings.TrimSpace(c.Approvals.PolicyRollout)) {
	case "", "legacy", "shadow", "enforce":
	default:
		add("approvals.policy_rollout must be legacy, shadow or enforce")
	}
	if c.Approvals.AlwaysGrantTTLHours < 0 || c.Approvals.AlwaysGrantTTLHours > 720 {
		add("approvals.always_grant_ttl_hours must be between 0 and 720")
	}
	policyNames := make(map[string]bool)
	for index, rule := range c.Approvals.Policy {
		prefix := fmt.Sprintf("approvals.policy[%d]", index)
		tool := strings.TrimSpace(rule.Tool)
		if tool == "" {
			add("%s.tool must not be empty", prefix)
		} else if _, err := path.Match(tool, "probe"); err != nil {
			add("%s.tool has an invalid glob", prefix)
		}
		action := strings.ToLower(strings.TrimSpace(rule.Action))
		if action != "allow" && action != "deny" && action != "require" {
			add("%s.action must be allow, deny or require", prefix)
		}
		if rule.CommandPrefix != "" && rule.CommandGlob != "" {
			add("%s must not set both command_prefix and command_glob", prefix)
		}
		if rule.CommandGlob != "" {
			if _, err := path.Match(strings.TrimSpace(rule.CommandGlob), "probe"); err != nil {
				add("%s.command_glob has an invalid glob", prefix)
			}
		}
		if rule.CwdPrefix != "" && !filepath.IsAbs(rule.CwdPrefix) {
			add("%s.cwd_prefix must be absolute", prefix)
		}
		name := strings.TrimSpace(rule.Name)
		if name != "" {
			if policyNames[name] {
				add("%s.name %q is duplicated", prefix, name)
			}
			policyNames[name] = true
		}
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
		addWebhookRouteProblems(c.Gateway.Webhook.Routes, add)
	}
	if !c.Gateway.ControlPlane.Enabled {
		add("gateway.control_plane.enabled=false is no longer supported; remove the setting or set it to true")
	}
	validateControlPlaneLimits(c.Gateway.ControlPlane.Limits, add)

	if c.Cron.MaxParallelJobs <= 0 {
		add("cron.max_parallel_jobs must be > 0")
	}
	if c.Cron.DefaultTimeoutSeconds <= 0 {
		add("cron.default_timeout_seconds must be > 0")
	}
	if c.Cron.CatchUpGraceSeconds < 0 {
		add("cron.catch_up_grace_seconds must be >= 0")
	}
	if c.Cron.RunRetentionDays < 0 || c.Cron.RunRetentionDays > 3650 {
		add("cron.run_retention_days must be between 0 and 3650 (0 selects the default)")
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
		if !mcpServerName.MatchString(name) {
			add("mcp.servers.%s: server name must match %s", name, mcpServerName.String())
		}
		transport := strings.ToLower(strings.TrimSpace(server.Transport))
		if transport == "" {
			transport = "stdio"
		}
		switch transport {
		case "stdio":
			if server.Enabled && strings.TrimSpace(server.Command) == "" {
				add("mcp.servers.%s.command must not be empty when enabled", name)
			}
			if strings.TrimSpace(server.URL) != "" || len(server.Headers) > 0 {
				add("mcp.servers.%s.url/headers are only valid with transport=http", name)
			}
		case "http":
			if strings.TrimSpace(server.Command) != "" || len(server.Args) > 0 || len(server.Env) > 0 {
				add("mcp.servers.%s http transport does not accept command/args/env", name)
			}
			if server.Enabled && strings.TrimSpace(server.URL) == "" {
				add("mcp.servers.%s.url must not be empty when transport=http", name)
			}
			validateMCPHTTPURL(name, server.URL, add)
			validateMCPHTTPHeaders(name, server.Headers, add)
		default:
			add("mcp.servers.%s.transport must be stdio or http", name)
		}
		if strings.ContainsRune(server.Command, '\x00') {
			add("mcp.servers.%s.command must not contain NUL", name)
		}
		if server.TimeoutSeconds < 0 || server.TimeoutSeconds > 3600 {
			add("mcp.servers.%s.timeout_seconds must be between 0 and 3600", name)
		}
		for _, raw := range server.Args {
			if strings.ContainsRune(raw, '\x00') {
				add("mcp.servers.%s.args must not contain NUL", name)
				break
			}
		}
		for envName, envValue := range server.Env {
			if !mcpEnvName.MatchString(envName) {
				add("mcp.servers.%s.env contains invalid variable name %q", name, envName)
			}
			if strings.ContainsRune(envValue, '\x00') {
				add("mcp.servers.%s.env.%s must not contain NUL", name, envName)
			}
		}
	}

	validateWeb(c, add)

	if !logLevels[c.Logging.Level] {
		add("logging.level must be one of debug, info, warn, error")
	}
	if !logFormats[c.Logging.Format] {
		add("logging.format must be text or json")
	}
	if c.Logging.AuditRetentionDays < 0 || c.Logging.AuditRetentionDays > 3650 {
		add("logging.audit_retention_days must be between 0 and 3650 (0 selects the default)")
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

	if c.Terminal.Backend == "ssh" && len(c.Terminal.EnvPassthrough) > 0 {
		add("terminal.env_passthrough is not supported by the ssh backend and will be ignored")
	}

	for _, name := range sortedKeys(c.Providers) {
		p := c.Providers[name]
		if strings.TrimSpace(p.BaseURL) == "" {
			add("providers.%s.base_url is empty; the provider default may be used", name)
		}
		if p.APIKey != "" || len(p.APIKeys) > 0 {
			add("providers.%s has a literal api_key/keys value in config; prefer api_key_env or .env", name)
		}
		if len(p.APIKeyEnv) == 0 && p.APIKey == "" && len(p.APIKeys) == 0 {
			add("providers.%s has no api_key_env/api_key; local endpoints may still work", name)
		}
		if len(p.APIKeyEnv)+len(p.APIKeys) > 1 || p.APIKey != "" && len(p.APIKeyEnv)+len(p.APIKeys) > 0 {
			add("providers.%s uses multiple credentials; the pool rotates on 401/403/429", name)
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
	if c.Gateway.Enabled && c.Gateway.Webhook.Enabled {
		add("gateway.webhook is enabled; HMAC-authenticated routes bypass user allowlists and run as trusted integrations")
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

func addWebhookRouteProblems(routes []WebhookRouteConfig, add func(string, ...any)) {
	if len(routes) == 0 {
		add("gateway.webhook.routes must contain at least one route when the webhook adapter is enabled")
		return
	}
	paths := make(map[string]bool, len(routes))
	sessions := make(map[string]bool, len(routes))
	for index, route := range routes {
		label := fmt.Sprintf("gateway.webhook.routes[%d]", index)
		if !validWebhookPath(route.Path) {
			add(label + ".path must be a clean absolute path without a query or fragment")
		} else if paths[route.Path] {
			add(label + ".path duplicates another webhook route")
		}
		paths[route.Path] = true
		if !validRouteIdentifier(route.ChatID) {
			add(label + ".chat_id must be 1-128 characters from A-Z, a-z, 0-9, '.', '_' or '-'")
		}
		switch strings.TrimSpace(route.ChatType) {
		case "", "private", "group", "channel":
		default:
			add(label + ".chat_type must be private, group or channel")
		}
		if route.ThreadID != "" && !validRouteIdentifier(route.ThreadID) {
			add(label + ".thread_id must be 1-128 characters from A-Z, a-z, 0-9, '.', '_' or '-'")
		}
		if route.UserID != "" && !validRouteText(route.UserID, 128) {
			add(label + ".user_id must be 1-128 printable characters")
		}
		if route.UserName != "" && !validRouteText(route.UserName, 128) {
			add(label + ".user_name must be 1-128 printable characters")
		}
		if route.CallbackURL != "" {
			parsed, err := url.Parse(route.CallbackURL)
			if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") ||
				parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" {
				add(label + ".callback_url must be an absolute http(s) URL without credentials or a fragment")
			}
		}
		key := route.ChatID + "\x00" + route.ThreadID
		if sessions[key] {
			add(label + " duplicates another webhook route's chat_id/thread_id")
		}
		sessions[key] = true
	}
}

func validWebhookPath(value string) bool {
	if value == "" || len(value) > 256 || !strings.HasPrefix(value, "/") {
		return false
	}
	if strings.ContainsAny(value, "?#") {
		return false
	}
	if strings.IndexFunc(value, func(r rune) bool { return r <= ' ' || r == 0x7f }) >= 0 {
		return false
	}
	return path.Clean(value) == value
}

func validRouteIdentifier(value string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '.', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

func validRouteText(value string, limit int) bool {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > limit {
		return false
	}
	return strings.IndexFunc(value, func(r rune) bool { return r < ' ' || r == 0x7f }) < 0
}

// validateControlPlaneLimits enforces the §28.5 ranges. Zero keeps meaning
// "use the documented default", so only explicit values are range-checked.
func validateMCPHTTPURL(name, raw string, add func(string, ...any)) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" {
		add("mcp.servers.%s.url must be an absolute HTTP(S) URL without userinfo or fragment", name)
		return
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		add("mcp.servers.%s.url must use http or https", name)
		return
	}
	if scheme == "http" && !isLoopbackHost(parsed.Hostname()) {
		add("mcp.servers.%s.url must use https unless the host is loopback", name)
	}
}

func validateMCPHTTPHeaders(name string, headers map[string]string, add func(string, ...any)) {
	if len(headers) > 16 {
		add("mcp.servers.%s.headers must contain at most 16 entries", name)
	}
	for headerName, value := range headers {
		trimmed := strings.TrimSpace(headerName)
		if !mcpHTTPHeaderName.MatchString(trimmed) {
			add("mcp.servers.%s.headers contains invalid header name %q", name, headerName)
			continue
		}
		if trimmed != headerName {
			add("mcp.servers.%s.headers.%s must not have surrounding whitespace", name, trimmed)
		}
		if mcpForbiddenHTTPHeaders[strings.ToLower(trimmed)] {
			add("mcp.servers.%s.headers.%s is managed by the client", name, trimmed)
		}
		if len(value) > 4096 || strings.ContainsAny(value, "\r\n\x00") {
			add("mcp.servers.%s.headers.%s has an invalid value", name, trimmed)
		}
	}
}

func validateWeb(c *Config, add func(string, ...any)) {
	if c.Web.Enabled && !c.Security.SSRFProtection {
		add("web.enabled=true requires security.ssrf_protection=true; the SSRF baseline cannot be disabled")
	}
	if c.Web.TimeoutSeconds < 1 || c.Web.TimeoutSeconds > 120 {
		add("web.timeout_seconds must be between 1 and 120")
	}
	if c.Web.MaxBytes < 64<<10 || c.Web.MaxBytes > 8<<20 {
		add("web.max_bytes must be between 65536 and 8388608")
	}
	if c.Web.MaxChars < 1000 || c.Web.MaxChars > 100000 {
		add("web.max_chars must be between 1000 and 100000")
	}
	validateDomainList := func(field string, values []string) {
		for index, entry := range values {
			if err := security.ValidateDomainEntry(entry); err != nil {
				add("%s[%d]: %v", field, index, err)
			}
		}
	}
	validateDomainList("web.allowed_domains", c.Web.AllowedDomains)
	validateDomainList("web.denied_domains", c.Web.DeniedDomains)

	provider := strings.ToLower(strings.TrimSpace(c.Web.Search.Provider))
	if provider != "" && provider != "searxng" && provider != "brave" {
		add("web.search.provider must be empty, searxng, or brave")
	}
	if c.Web.Search.TimeoutSeconds < 1 || c.Web.Search.TimeoutSeconds > 60 {
		add("web.search.timeout_seconds must be between 1 and 60")
	}
	if c.Web.Search.MaxResults < 1 || c.Web.Search.MaxResults > 10 {
		add("web.search.max_results must be between 1 and 10")
	}
	baseURL := strings.TrimSpace(c.Web.Search.BaseURL)
	if provider == "searxng" && baseURL == "" {
		add("web.search.base_url is required when provider is searxng")
	}
	if provider == "brave" && strings.TrimSpace(c.Web.Search.APIKeyEnv) == "" {
		add("web.search.api_key_env is required when provider is brave")
	}
	if envName := strings.TrimSpace(c.Web.Search.APIKeyEnv); envName != "" && !mcpEnvName.MatchString(envName) {
		add("web.search.api_key_env must be a valid environment variable name")
	}
	if baseURL != "" {
		parsed, err := url.Parse(baseURL)
		if err != nil || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" {
			add("web.search.base_url must be an absolute HTTP(S) URL without userinfo or fragment")
		} else {
			scheme := strings.ToLower(parsed.Scheme)
			if scheme != "http" && scheme != "https" {
				add("web.search.base_url must use http or https")
			}
			if scheme == "http" && !isLoopbackHost(parsed.Hostname()) {
				add("web.search.base_url must use https unless the host is loopback")
			}
		}
	}
	if provider == "brave" && baseURL != "" {
		parsed, err := url.Parse(baseURL)
		if err == nil && strings.ToLower(parsed.Scheme) != "https" {
			add("web.search.base_url must use https for brave")
		}
	}
}

func isLoopbackHost(host string) bool {
	host = strings.TrimSpace(strings.ToLower(host))
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func validateControlPlaneLimits(limits ControlPlaneLimits, add func(string, ...any)) {
	check := func(name string, value, min, max int) {
		if value == 0 {
			return
		}
		if value < min || value > max {
			add("gateway.control_plane.limits.%s must be 0 (default) or between %d and %d",
				name, min, max)
		}
	}
	check("principal_per_minute", limits.PrincipalPerMinute, 1, 10_000)
	check("channel_per_minute", limits.ChannelPerMinute, 1, 10_000)
	check("limiter_max_keys", limits.LimiterMaxKeys, 1, 1_000_000)
	check("inbox_capacity", limits.InboxCapacity, 1, 200_000)
	check("outbox_capacity", limits.OutboxCapacity, 1, 200_000)
	check("backlog_warn", limits.BacklogWarn, 1, 200_000)
	check("oldest_pending_warn_seconds", limits.OldestPendingWarnSeconds, 1, 86_400)
	check("inbox_terminal_retention_days", limits.InboxTerminalRetentionDays, 1, 3_650)
	check("inbox_unknown_retention_days", limits.InboxUnknownRetentionDays, 1, 3_650)
	check("outbox_sent_retention_days", limits.OutboxSentRetentionDays, 1, 3_650)
	check("outbox_terminal_retention_days", limits.OutboxTerminalRetentionDays, 1, 3_650)
	check("event_retention_days", limits.EventRetentionDays, 1, 3_650)
	check("event_max_rows", limits.EventMaxRows, 1, 1_000_000)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
