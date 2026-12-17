// Package config loads and validates Shelton configuration, resolves
// SHELTON_HOME and profiles, and exposes the resulting typed settings.
package config

import (
	"fmt"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

// ConfigVersion is the only configuration schema version understood by this
// build. Migrations for older versions are added when the schema changes.
const ConfigVersion = 1

// Config is the effective Shelton configuration after defaults and YAML
// overrides have been applied.
type Config struct {
	ConfigVersion int    `yaml:"config_version"`
	Profile       string `yaml:"profile,omitempty"`

	Server    ServerConfig              `yaml:"server"`
	Model     ModelConfig               `yaml:"model"`
	Providers map[string]ProviderConfig `yaml:"providers,omitempty"`
	Auxiliary map[string]AuxModelConfig `yaml:"auxiliary,omitempty"`

	Agent       AgentConfig       `yaml:"agent"`
	Context     ContextConfig     `yaml:"context"`
	Attachments AttachmentsConfig `yaml:"attachments"`
	Memory      MemoryConfig      `yaml:"memory"`
	Skills      SkillsConfig      `yaml:"skills"`
	Checkpoint  CheckpointConfig  `yaml:"checkpoint"`
	Terminal    TerminalConfig    `yaml:"terminal"`
	Approvals   ApprovalsConfig   `yaml:"approvals"`
	Gateway     GatewayConfig     `yaml:"gateway"`
	Cron        CronConfig        `yaml:"cron"`
	Delegation  DelegationConfig  `yaml:"delegation"`
	MCP         MCPConfig         `yaml:"mcp"`
	Web         WebConfig         `yaml:"web"`
	Security    SecurityConfig    `yaml:"security"`
	Logging     LoggingConfig     `yaml:"logging"`
}

// ServerConfig controls the local runtime endpoint and its in-memory session
// actor cache. The cache is not a data-retention policy: evicted sessions are
// reopened from SQLite on demand.
type ServerConfig struct {
	Socket    string `yaml:"socket"`
	AutoStart bool   `yaml:"auto_start"`
	// SessionCacheSize bounds resident session actors. Zero selects the
	// default (128); valid explicit values are 1–10000.
	SessionCacheSize int `yaml:"session_cache_size"`
	// SessionIdleTimeoutSeconds evicts idle actors after this many seconds.
	// Zero selects the default (2700, 45 minutes); valid explicit values are
	// 60–86400.
	SessionIdleTimeoutSeconds int `yaml:"session_idle_timeout_seconds"`
}

// ModelConfig selects the primary model and its sampling limits.
type ModelConfig struct {
	Default         string   `yaml:"default"`
	Fallbacks       []string `yaml:"fallbacks,omitempty"`
	MaxOutputTokens int      `yaml:"max_output_tokens"`
	Temperature     float64  `yaml:"temperature"`
	// Pricing maps a model spec ("provider/model", a bare model id, or an
	// alias) to per-million-token prices. Unpriced models report zero cost.
	Pricing map[string]ModelPricing `yaml:"pricing,omitempty"`
	// Metadata overrides catalog metadata for a model spec. Zero numeric
	// fields and nil capability pointers inherit the catalog/conservative
	// values.
	Metadata map[string]ModelMetadata `yaml:"metadata,omitempty"`
}

// ModelMetadata is a partial override for provider.ModelInfo. Numeric zero
// values and nil pointers mean "inherit"; explicit false capability values
// override a true catalog value.
type ModelMetadata struct {
	ContextWindow     int   `yaml:"context_window,omitempty"`
	MaxOutputTokens   int   `yaml:"max_output_tokens,omitempty"`
	SupportsTools     *bool `yaml:"supports_tools,omitempty"`
	SupportsVision    *bool `yaml:"supports_vision,omitempty"`
	SupportsReasoning *bool `yaml:"supports_reasoning,omitempty"`
	SupportsStreaming *bool `yaml:"supports_streaming,omitempty"`
}

// ModelPricing is one model's per-million-token price table. Cache prices are
// optional; a zero cache price means cached tokens are not charged.
type ModelPricing struct {
	InputPerMillion      float64 `yaml:"input_per_million"`
	OutputPerMillion     float64 `yaml:"output_per_million"`
	CacheReadPerMillion  float64 `yaml:"cache_read_per_million,omitempty"`
	CacheWritePerMillion float64 `yaml:"cache_write_per_million,omitempty"`
}

// StringList accepts either a YAML scalar or a sequence of scalars. Provider
// API key environment names use it so both `api_key_env: KEY` and
// `api_key_env: [KEY1, KEY2]` are valid.
type StringList []string

// UnmarshalYAML implements yaml.Unmarshaler.
func (l *StringList) UnmarshalYAML(value *yaml.Node) error {
	switch value.Kind {
	case yaml.ScalarNode:
		var single string
		if err := value.Decode(&single); err != nil {
			return err
		}
		*l = StringList{single}
		return nil
	case yaml.SequenceNode:
		var values []string
		if err := value.Decode(&values); err != nil {
			return err
		}
		*l = values
		return nil
	default:
		return fmt.Errorf("expected a string or a list of strings")
	}
}

// ProviderConfig describes one model provider endpoint.
type ProviderConfig struct {
	Type      string     `yaml:"type"`
	BaseURL   string     `yaml:"base_url"`
	APIKeyEnv StringList `yaml:"api_key_env,omitempty"`
	// APIKey is supported for local endpoints and tests. Prefer APIKeyEnv so
	// secrets are not stored in config.yaml.
	APIKey string `yaml:"api_key,omitempty"`
	// APIKeys is the credential pool's literal-key form. Prefer APIKeyEnv.
	APIKeys []string `yaml:"keys,omitempty"`
	// CacheTTL selects the prompt-cache lifetime for anthropic_messages:
	// "5m" (or empty) for the default lifetime, "1h" for the extended one.
	CacheTTL string `yaml:"cache_ttl,omitempty"`
	// TimeoutSeconds bounds one complete model request including streaming;
	// zero selects the adapter default (120 seconds).
	TimeoutSeconds int `yaml:"timeout_seconds,omitempty"`
	// StreamIdleTimeoutSeconds bounds the gap between SSE events; zero
	// selects the adapter default (120 seconds).
	StreamIdleTimeoutSeconds int                 `yaml:"stream_idle_timeout_seconds,omitempty"`
	Retry                    ProviderRetryConfig `yaml:"retry,omitempty"`
}

// ProviderRetryConfig controls bounded retries for one provider target.
// MaxAttempts zero or one disables retries.
type ProviderRetryConfig struct {
	MaxAttempts      int `yaml:"max_attempts,omitempty"`
	InitialBackoffMS int `yaml:"initial_backoff_ms,omitempty"`
	MaxBackoffMS     int `yaml:"max_backoff_ms,omitempty"`
}

// AuxModelConfig selects a provider/model pair for an auxiliary task such as
// compression, title generation, vision, approval assessment, or review.
// Fallbacks are independent from model.fallbacks. BaseURL and APIKeyEnv are
// reserved for a future standalone endpoint and are rejected for now.
type AuxModelConfig struct {
	Provider  string   `yaml:"provider,omitempty"`
	Model     string   `yaml:"model,omitempty"`
	Fallbacks []string `yaml:"fallbacks,omitempty"`
	BaseURL   string   `yaml:"base_url,omitempty"`
	APIKeyEnv string   `yaml:"api_key_env,omitempty"`
}

// AgentConfig controls the agent loop and its budgets.
type AgentConfig struct {
	MaxIterations        int     `yaml:"max_iterations"`
	MaxTokensPerTurn     int     `yaml:"max_tokens_per_turn"`
	MaxCostPerSessionUSD float64 `yaml:"max_cost_per_session_usd"`
	InterruptBehavior    string  `yaml:"interrupt_behavior"`
	QueueRetentionDays   int     `yaml:"queue_retention_days"`
	Workspace            string  `yaml:"workspace"`
	// WorkspaceRoots lists additional absolute directories that editor (ACP)
	// sessions may bind as their working directory. The agent workspace is
	// always allowed; subdirectories of an allowed root are allowed. Empty
	// means only agent.workspace is allowed.
	WorkspaceRoots []string `yaml:"workspace_roots,omitempty"`
}

// ContextConfig controls context compression and artifact retention.
type ContextConfig struct {
	PreflightThreshold float64 `yaml:"preflight_threshold"`
	GatewayThreshold   float64 `yaml:"gateway_threshold"`
	ProtectLastN       int     `yaml:"protect_last_n"`
	MicroCompactChars  int     `yaml:"micro_compact_chars"`
	ArtifactTTLDays    int     `yaml:"artifact_ttl_days"`
}

// AttachmentsConfig controls user-provided images and text files. Zero values
// select defaults; enabled defaults to true.
type AttachmentsConfig struct {
	Enabled            bool     `yaml:"enabled"`
	MaxPerMessage      int      `yaml:"max_per_message"`
	MaxImageBytes      int64    `yaml:"max_image_bytes"`
	MaxFileBytes       int64    `yaml:"max_file_bytes"`
	MaxTotalBytes      int64    `yaml:"max_total_bytes"`
	AllowedImageTypes  []string `yaml:"allowed_image_types,omitempty"`
	RetentionDays      int      `yaml:"retention_days"`
	StripImageMetadata bool     `yaml:"strip_image_metadata"`
}

// MemoryConfig controls the bounded MEMORY.md and USER.md files.
type MemoryConfig struct {
	MemoryLimitChars int  `yaml:"memory_limit_chars"`
	UserLimitChars   int  `yaml:"user_limit_chars"`
	AutoCurate       bool `yaml:"auto_curate"`
}

// SkillsConfig controls skill discovery and agent-managed skills.
type SkillsConfig struct {
	ExternalDirs     []string `yaml:"external_dirs,omitempty"`
	IndexTokenBudget int      `yaml:"index_token_budget"`
	AllowAgentCreate bool     `yaml:"allow_agent_create"`
}

// CheckpointConfig controls the shadow-git checkpoint repository used to roll
// back file writes and terminal changes.
type CheckpointConfig struct {
	Enabled        bool     `yaml:"enabled"`
	MaxFileBytes   int64    `yaml:"max_file_bytes"`
	MaxRepoBytes   int64    `yaml:"max_repo_bytes"`
	MaxCheckpoints int      `yaml:"max_checkpoints"`
	Exclude        []string `yaml:"exclude,omitempty"`
}

// TerminalConfig controls the command execution backend.
type TerminalConfig struct {
	Backend        string       `yaml:"backend"`
	TimeoutSeconds int          `yaml:"timeout_seconds"`
	MaxOutputChars int          `yaml:"max_output_chars"`
	EnvPassthrough []string     `yaml:"env_passthrough,omitempty"`
	Docker         DockerConfig `yaml:"docker"`
	SSH            SSHConfig    `yaml:"ssh"`
}

// DockerConfig configures the Docker terminal backend.
type DockerConfig struct {
	Image        string `yaml:"image"`
	ReadOnlyRoot bool   `yaml:"read_only_root"`
	Network      string `yaml:"network"`
}

// SSHConfig configures the SSH terminal backend.
type SSHConfig struct {
	Host string `yaml:"host"`
	Port int    `yaml:"port"`
	User string `yaml:"user"`
	// Key is a local private key path. Empty selects the SSH agent and
	// OpenSSH's default identities. The file contents are never read by
	// Shelton and never logged.
	Key string `yaml:"key"`
	// KnownHosts is a local known_hosts file. Empty uses OpenSSH's default.
	// Host key checking is always strict.
	KnownHosts string `yaml:"known_hosts"`
	// Workspace is the absolute remote directory used as the file/command
	// workspace. It must already exist on the remote host.
	Workspace string `yaml:"workspace"`
}

// ApprovalsConfig controls dangerous-command approval.
type ApprovalsConfig struct {
	Mode           string `yaml:"mode"`
	TimeoutSeconds int    `yaml:"timeout_seconds"`
	// CronMode controls headless cron approvals. deny rejects every command
	// that would require a prompt; allow_safe permits commands the classifier
	// considers safe and commands on command_allowlist. The hard blacklist is
	// always enforced.
	CronMode string `yaml:"cron_mode"`
	// PolicyRollout selects the v1.37 policy engine rollout stage:
	// "legacy" (rollback baseline), "shadow" (compare without changing result)
	// or "enforce" (PolicyEngine is authoritative). Default: enforce.
	PolicyRollout    string               `yaml:"policy_rollout,omitempty"`
	CommandAllowlist []string             `yaml:"command_allowlist,omitempty"`
	Policy           []ApprovalPolicyRule `yaml:"policy,omitempty"`
	// PersistAlways allows shell "always" decisions to survive restarts. It is
	// off by default; tool always decisions stay process-scoped regardless.
	PersistAlways bool `yaml:"persist_always"`
	// AlwaysGrantTTLHours bounds persisted shell grants. Zero selects 24h.
	AlwaysGrantTTLHours int `yaml:"always_grant_ttl_hours,omitempty"`
}

// ApprovalPolicyRule is one deterministic approval rule. Hard blacklist and
// explicit deny rules always win over allow rules.
type ApprovalPolicyRule struct {
	Name          string `yaml:"name,omitempty"`
	Tool          string `yaml:"tool"`
	CommandPrefix string `yaml:"command_prefix,omitempty"`
	CommandGlob   string `yaml:"command_glob,omitempty"`
	CwdPrefix     string `yaml:"cwd_prefix,omitempty"`
	Action        string `yaml:"action"`
}

// GatewayConfig controls messaging platform adapters.
type GatewayConfig struct {
	Enabled     bool `yaml:"enabled"`
	DefaultDeny bool `yaml:"default_deny"`
	// AllowedUsers is the global allowlist. Entries match a numeric user id
	// or username, either bare (any platform) or prefixed with "<platform>:".
	AllowedUsers []string `yaml:"allowed_users,omitempty"`
	// AllowAllUsers authorizes every user on every platform. It is the last
	// authorization rule and is intended only for trusted deployments.
	AllowAllUsers bool               `yaml:"allow_all_users"`
	Pairing       PairingConfig      `yaml:"pairing"`
	ControlPlane  ControlPlaneConfig `yaml:"control_plane"`
	Telegram      TelegramConfig     `yaml:"telegram"`
	Webhook       WebhookConfig      `yaml:"webhook"`
}

// ControlPlaneConfig selects the v1.1 Gateway control plane. It defaults to
// true as of v1.1.0, so every entry writes durable inbox rows and every
// outbound reply goes through the outbox. Setting it back to false keeps the
// legacy v1.0 paths authoritative and preserves persisted queue rows.
type ControlPlaneConfig struct {
	Enabled bool `yaml:"enabled"`
	// Limits tunes inbound rate limiting, durable queue capacity, health
	// thresholds and retention. Zero values select the v1.2 defaults so an
	// existing config keeps its behavior.
	Limits ControlPlaneLimits `yaml:"limits"`
}

// ControlPlaneLimits mirrors design.md §28.5. Every field uses zero to mean
// "documented default"; Validate rejects negative and out-of-range values.
type ControlPlaneLimits struct {
	PrincipalPerMinute          int `yaml:"principal_per_minute"`
	ChannelPerMinute            int `yaml:"channel_per_minute"`
	LimiterMaxKeys              int `yaml:"limiter_max_keys"`
	InboxCapacity               int `yaml:"inbox_capacity"`
	OutboxCapacity              int `yaml:"outbox_capacity"`
	BacklogWarn                 int `yaml:"backlog_warn"`
	OldestPendingWarnSeconds    int `yaml:"oldest_pending_warn_seconds"`
	InboxTerminalRetentionDays  int `yaml:"inbox_terminal_retention_days"`
	InboxUnknownRetentionDays   int `yaml:"inbox_unknown_retention_days"`
	OutboxSentRetentionDays     int `yaml:"outbox_sent_retention_days"`
	OutboxTerminalRetentionDays int `yaml:"outbox_terminal_retention_days"`
	EventRetentionDays          int `yaml:"event_retention_days"`
	EventMaxRows                int `yaml:"event_max_rows"`
}

// PairingConfig controls DM pairing authorization.
type PairingConfig struct {
	Enabled bool `yaml:"enabled"`
}

// TelegramConfig configures the Telegram adapter.
type TelegramConfig struct {
	Enabled       bool     `yaml:"enabled"`
	TokenEnv      string   `yaml:"token_env"`
	AllowedUsers  []string `yaml:"allowed_users,omitempty"`
	AllowAllUsers bool     `yaml:"allow_all_users"`
	// GroupRequireMention limits group chats to @mentions and commands. Set
	// it to false only for dedicated, access-controlled groups.
	GroupRequireMention bool `yaml:"group_require_mention"`
}

// WebhookConfig configures the generic inbound/outbound webhook adapter.
type WebhookConfig struct {
	Enabled         bool   `yaml:"enabled"`
	Listen          string `yaml:"listen"`
	SharedSecretEnv string `yaml:"shared_secret_env"`
	// Routes maps an inbound URL path to a fixed gateway session key. Each
	// route authenticates with the shared secret and can call back to one
	// configured HTTP endpoint.
	Routes []WebhookRouteConfig `yaml:"routes,omitempty"`
}

// WebhookRouteConfig is one inbound webhook route.
type WebhookRouteConfig struct {
	Path     string `yaml:"path"`
	ChatID   string `yaml:"chat_id"`
	ChatType string `yaml:"chat_type,omitempty"`
	ThreadID string `yaml:"thread_id,omitempty"`
	// UserID and UserName are defaults; signed payloads may override them.
	UserID      string `yaml:"user_id,omitempty"`
	UserName    string `yaml:"user_name,omitempty"`
	CallbackURL string `yaml:"callback_url,omitempty"`
}

// CronConfig controls the scheduler.
type CronConfig struct {
	Enabled               bool `yaml:"enabled"`
	MaxParallelJobs       int  `yaml:"max_parallel_jobs"`
	DefaultTimeoutSeconds int  `yaml:"default_timeout_seconds"`
	CatchUpGraceSeconds   int  `yaml:"catch_up_grace_seconds"`
	// RunRetentionDays deletes terminal cron runs older than this many days
	// while keeping each job's most recent run. Zero selects the default (90);
	// valid explicit values are 0–3650.
	RunRetentionDays int `yaml:"run_retention_days"`
}

// DelegationConfig controls child agents.
type DelegationConfig struct {
	Enabled               bool   `yaml:"enabled"`
	MaxConcurrentChildren int    `yaml:"max_concurrent_children"`
	MaxIterations         int    `yaml:"max_iterations"`
	MaxSpawnDepth         int    `yaml:"max_spawn_depth"`
	Model                 string `yaml:"model,omitempty"`
}

// MCPConfig configures Model Context Protocol servers.
type MCPConfig struct {
	Servers map[string]MCPServerConfig `yaml:"servers,omitempty"`
}

// MCPServerConfig describes one MCP server.
type MCPServerConfig struct {
	Enabled bool `yaml:"enabled"`
	// Transport is "stdio" (default) or "http" (Streamable HTTP).
	Transport string `yaml:"transport,omitempty"`
	// URL is the Streamable HTTP endpoint for transport=http.
	URL string `yaml:"url,omitempty"`
	// Headers are sent on every HTTP request. Values may reference ${VAR};
	// config loading resolves those references before YAML.
	Headers map[string]string `yaml:"headers,omitempty"`
	Command string            `yaml:"command"`
	Args    []string          `yaml:"args,omitempty"`
	// Env is an explicit allowlist of variables passed to the server. The
	// process does not inherit the rest of Shelton's environment. Values may
	// reference ${VAR}; config loading resolves those references before YAML.
	Env map[string]string `yaml:"env,omitempty"`
	// TimeoutSeconds bounds one MCP request. Zero uses the built-in default.
	TimeoutSeconds int           `yaml:"timeout_seconds,omitempty"`
	Tools          MCPToolFilter `yaml:"tools"`
}

// MCPToolFilter restricts the tools imported from one MCP server.
type MCPToolFilter struct {
	Include []string `yaml:"include,omitempty"`
	Exclude []string `yaml:"exclude,omitempty"`
}

// WebConfig controls the optional Web tools. Web is disabled by default; when
// enabled, every model-controlled URL still passes through the SSRF baseline.
type WebConfig struct {
	Enabled bool `yaml:"enabled"`
	// TimeoutSeconds bounds one web request including redirects and reads.
	TimeoutSeconds int `yaml:"timeout_seconds"`
	// MaxBytes bounds the response body size.
	MaxBytes int64 `yaml:"max_bytes"`
	// MaxChars is the default web_extract truncation limit.
	MaxChars int `yaml:"max_chars"`
	// AllowedDomains, when non-empty, restricts web_extract targets to exact
	// hosts or their subdomains. DeniedDomains always wins.
	AllowedDomains []string        `yaml:"allowed_domains,omitempty"`
	DeniedDomains  []string        `yaml:"denied_domains,omitempty"`
	Search         WebSearchConfig `yaml:"search"`
}

// WebSearchConfig configures the web_search provider.
type WebSearchConfig struct {
	Provider       string `yaml:"provider"`
	BaseURL        string `yaml:"base_url,omitempty"`
	APIKeyEnv      string `yaml:"api_key_env,omitempty"`
	TimeoutSeconds int    `yaml:"timeout_seconds"`
	MaxResults     int    `yaml:"max_results"`
}

// SecurityConfig controls content, network and secret protections.
type SecurityConfig struct {
	ScanContextFiles bool     `yaml:"scan_context_files"`
	ScanSkills       bool     `yaml:"scan_skills"`
	ScanMemory       bool     `yaml:"scan_memory"`
	RedactSecrets    bool     `yaml:"redact_secrets"`
	SSRFProtection   bool     `yaml:"ssrf_protection"`
	ProtectedPaths   []string `yaml:"protected_paths,omitempty"`
}

// LoggingConfig controls structured logs and audit output.
type LoggingConfig struct {
	Level     string `yaml:"level"`
	Format    string `yaml:"format"`
	File      string `yaml:"file"`
	AuditFile string `yaml:"audit_file"`
	// AuditRetentionDays deletes daily audit files older than this many days.
	// The current day's file is never removed. Zero selects the default (30);
	// valid explicit values are 0–3650.
	AuditRetentionDays int `yaml:"audit_retention_days"`
}

// Defaults returns the built-in configuration for the given profile home.
// YAML values are decoded on top of these defaults so omitted fields keep
// their documented defaults.
func Defaults(paths Paths) Config {
	protectedPaths := []string{
		filepath.Join(paths.HomeDir, ".env"),
		filepath.Join(paths.HomeDir, "config.yaml"),
		filepath.Join(paths.HomeDir, "memories"),
		"~/.ssh",
		"/etc",
	}
	if paths.BaseHome != paths.HomeDir {
		protectedPaths = append(protectedPaths,
			filepath.Join(paths.BaseHome, ".env"),
			filepath.Join(paths.BaseHome, "config.yaml"),
		)
	}
	return Config{
		ConfigVersion: ConfigVersion,
		Server: ServerConfig{
			Socket:                    filepath.Join(paths.HomeDir, "run", "shelton.sock"),
			SessionCacheSize:          128,
			SessionIdleTimeoutSeconds: 2700,
		},
		Model: ModelConfig{
			MaxOutputTokens: 8192,
			Temperature:     0.7,
		},
		Providers: map[string]ProviderConfig{},
		Auxiliary: map[string]AuxModelConfig{},
		Agent: AgentConfig{
			MaxIterations:        200,
			MaxTokensPerTurn:     120000,
			MaxCostPerSessionUSD: 5,
			InterruptBehavior:    "interrupt",
			QueueRetentionDays:   30,
			Workspace:            ".",
		},
		Context: ContextConfig{
			PreflightThreshold: 0.50,
			GatewayThreshold:   0.85,
			ProtectLastN:       20,
			MicroCompactChars:  50000,
			ArtifactTTLDays:    30,
		},
		Attachments: AttachmentsConfig{
			Enabled:           true,
			MaxPerMessage:     4,
			MaxImageBytes:     10 << 20,
			MaxFileBytes:      1 << 20,
			MaxTotalBytes:     2 << 30,
			AllowedImageTypes: []string{"image/png", "image/jpeg", "image/gif"},
		},
		Memory: MemoryConfig{
			MemoryLimitChars: 2200,
			UserLimitChars:   1375,
		},
		Skills: SkillsConfig{
			IndexTokenBudget: 3000,
			AllowAgentCreate: true,
		},
		Checkpoint: CheckpointConfig{
			MaxFileBytes:   8 << 20,
			MaxRepoBytes:   512 << 20,
			MaxCheckpoints: 200,
		},
		Terminal: TerminalConfig{
			Backend:        "local",
			TimeoutSeconds: 180,
			MaxOutputChars: 50000,
			Docker: DockerConfig{
				Image:        "debian:bookworm-slim",
				ReadOnlyRoot: true,
				Network:      "none",
			},
			SSH: SSHConfig{Port: 22},
		},
		Approvals: ApprovalsConfig{
			Mode:                "manual",
			TimeoutSeconds:      300,
			CronMode:            "deny",
			PolicyRollout:       "enforce",
			AlwaysGrantTTLHours: 24,
		},
		Gateway: GatewayConfig{
			Enabled:      true,
			DefaultDeny:  true,
			Pairing:      PairingConfig{Enabled: true},
			ControlPlane: ControlPlaneConfig{Enabled: true},
			Telegram: TelegramConfig{
				TokenEnv:            "TELEGRAM_BOT_TOKEN",
				GroupRequireMention: true,
			},
			Webhook: WebhookConfig{
				Listen:          "127.0.0.1:8787",
				SharedSecretEnv: "WEBHOOK_SECRET",
			},
		},
		Cron: CronConfig{
			Enabled:               true,
			MaxParallelJobs:       2,
			DefaultTimeoutSeconds: 1800,
			CatchUpGraceSeconds:   3600,
			RunRetentionDays:      90,
		},
		Delegation: DelegationConfig{
			Enabled:               true,
			MaxConcurrentChildren: 3,
			MaxIterations:         50,
			MaxSpawnDepth:         1,
		},
		MCP: MCPConfig{Servers: map[string]MCPServerConfig{}},
		Web: WebConfig{
			TimeoutSeconds: 20,
			MaxBytes:       2 << 20,
			MaxChars:       20000,
			Search: WebSearchConfig{
				TimeoutSeconds: 10,
				MaxResults:     5,
			},
		},
		Security: SecurityConfig{
			ScanContextFiles: true,
			ScanSkills:       true,
			ScanMemory:       true,
			RedactSecrets:    true,
			SSRFProtection:   true,
			ProtectedPaths:   protectedPaths,
		},
		Logging: LoggingConfig{
			Level:              "info",
			Format:             "text",
			File:               filepath.Join(paths.HomeDir, "logs", "shelton.log"),
			AuditFile:          filepath.Join(paths.HomeDir, "logs", "audit.jsonl"),
			AuditRetentionDays: 30,
		},
	}
}
