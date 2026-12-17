package config

import (
	"strings"
	"testing"
)

func validConfig(t *testing.T) *Config {
	t.Helper()
	paths, err := ResolvePaths(PathOptions{Home: t.TempDir(), Environ: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	cfg := Defaults(paths)
	cfg.Model.Default = "test/model"
	return &cfg
}

func TestValidateDefaults(t *testing.T) {
	cfg := validConfig(t)
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if cfg.Checkpoint.Enabled {
		t.Error("checkpoint.enabled should default to false")
	}
	if cfg.Checkpoint.MaxFileBytes != 8<<20 || cfg.Checkpoint.MaxRepoBytes != 512<<20 {
		t.Errorf("checkpoint size defaults = %d/%d", cfg.Checkpoint.MaxFileBytes, cfg.Checkpoint.MaxRepoBytes)
	}
	if cfg.Checkpoint.MaxCheckpoints != 200 {
		t.Errorf("checkpoint.max_checkpoints default = %d", cfg.Checkpoint.MaxCheckpoints)
	}
	if cfg.Server.SessionCacheSize != 128 || cfg.Server.SessionIdleTimeoutSeconds != 2700 {
		t.Errorf("session cache defaults = %d/%d, want 128/2700",
			cfg.Server.SessionCacheSize, cfg.Server.SessionIdleTimeoutSeconds)
	}
	if cfg.Logging.AuditRetentionDays != 30 {
		t.Errorf("logging.audit_retention_days default = %d, want 30", cfg.Logging.AuditRetentionDays)
	}
	if cfg.Cron.RunRetentionDays != 90 {
		t.Errorf("cron.run_retention_days default = %d, want 90", cfg.Cron.RunRetentionDays)
	}
	if cfg.Context.ArtifactTTLDays != 30 {
		t.Errorf("context.artifact_ttl_days default = %d, want 30", cfg.Context.ArtifactTTLDays)
	}
}

func TestValidateRetentionZeroSelectsDefaults(t *testing.T) {
	cfg := validConfig(t)
	cfg.Logging.AuditRetentionDays = 0
	cfg.Cron.RunRetentionDays = 0
	cfg.Context.ArtifactTTLDays = 0
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() with zero retention values: %v", err)
	}
}

func TestValidateWorkspaceRoots(t *testing.T) {
	cfg := validConfig(t)
	cfg.Agent.WorkspaceRoots = []string{t.TempDir()}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestValidateSSHBackend(t *testing.T) {
	cfg := validConfig(t)
	cfg.Terminal.Backend = "ssh"
	cfg.Terminal.SSH.Host = "host.example.com"
	cfg.Terminal.SSH.Port = 2222
	cfg.Terminal.SSH.User = "shelton"
	cfg.Terminal.SSH.Workspace = "/srv/app"
	cfg.Terminal.SSH.Key = "~/.ssh/id_ed25519"
	cfg.Terminal.SSH.KnownHosts = "~/.ssh/known_hosts"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestValidateApprovalPolicyRollout(t *testing.T) {
	for _, mode := range []string{"", "legacy", "shadow", "enforce"} {
		cfg := validConfig(t)
		cfg.Approvals.PolicyRollout = mode
		if err := cfg.Validate(); err != nil {
			t.Fatalf("Validate(%q): %v", mode, err)
		}
	}
	cfg := validConfig(t)
	cfg.Approvals.PolicyRollout = "yolo"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "policy_rollout") {
		t.Fatalf("invalid rollout error = %v", err)
	}
}

func TestValidateApprovalPolicy(t *testing.T) {
	cfg := validConfig(t)
	cfg.Approvals.Policy = []ApprovalPolicyRule{{
		Name: "allow-git", Tool: "terminal", CommandPrefix: "git status", Action: "allow",
	}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	tests := []struct {
		name string
		rule ApprovalPolicyRule
		want string
	}{
		{"tool", ApprovalPolicyRule{Tool: "", Action: "allow"}, "tool"},
		{"glob", ApprovalPolicyRule{Tool: "[", Action: "allow"}, "glob"},
		{"action", ApprovalPolicyRule{Tool: "terminal", Action: "yolo"}, "action"},
		{"both", ApprovalPolicyRule{Tool: "terminal", CommandPrefix: "x", CommandGlob: "x*", Action: "allow"}, "both"},
		{"cwd", ApprovalPolicyRule{Tool: "terminal", CwdPrefix: "relative", Action: "deny"}, "absolute"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			local := validConfig(t)
			local.Approvals.Policy = []ApprovalPolicyRule{test.rule}
			err := local.Validate()
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Validate error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestValidateAttachments(t *testing.T) {
	cfg := validConfig(t)
	cfg.Attachments = AttachmentsConfig{
		Enabled: true, MaxPerMessage: 4, MaxImageBytes: 10 << 20,
		MaxFileBytes: 1 << 20, MaxTotalBytes: 2 << 30,
		AllowedImageTypes: []string{"image/png", "image/jpeg"},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	tests := []struct {
		name   string
		mutate func(*AttachmentsConfig)
		want   string
	}{
		{"count", func(c *AttachmentsConfig) { c.MaxPerMessage = 17 }, "max_per_message"},
		{"image", func(c *AttachmentsConfig) { c.MaxImageBytes = 65 << 20 }, "max_image_bytes"},
		{"file", func(c *AttachmentsConfig) { c.MaxFileBytes = 9 << 20 }, "max_file_bytes"},
		{"type", func(c *AttachmentsConfig) { c.AllowedImageTypes = []string{"image/svg+xml"} }, "allowed_image_types"},
		{"retention", func(c *AttachmentsConfig) { c.RetentionDays = 3651 }, "retention_days"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			local := validConfig(t)
			attachments := AttachmentsConfig{Enabled: true}
			test.mutate(&attachments)
			local.Attachments = attachments
			err := local.Validate()
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Validate error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestValidateProviderTimeoutRetry(t *testing.T) {
	cfg := validConfig(t)
	cfg.Providers["local"] = ProviderConfig{
		Type:                     "openai_chat",
		BaseURL:                  "http://127.0.0.1:1/v1",
		TimeoutSeconds:           30,
		StreamIdleTimeoutSeconds: 15,
		Retry:                    ProviderRetryConfig{MaxAttempts: 2, InitialBackoffMS: 10, MaxBackoffMS: 100},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}

	tests := []struct {
		name   string
		mutate func(*ProviderConfig)
		want   string
	}{
		{"timeout", func(p *ProviderConfig) { p.TimeoutSeconds = 901 }, "timeout_seconds"},
		{"idle", func(p *ProviderConfig) { p.StreamIdleTimeoutSeconds = 601 }, "stream_idle_timeout_seconds"},
		{"attempts", func(p *ProviderConfig) { p.Retry.MaxAttempts = 6 }, "max_attempts"},
		{"initial", func(p *ProviderConfig) { p.Retry.InitialBackoffMS = 60001 }, "initial_backoff_ms"},
		{"max", func(p *ProviderConfig) { p.Retry.MaxBackoffMS = 300001 }, "max_backoff_ms"},
		{"order", func(p *ProviderConfig) { p.Retry.InitialBackoffMS = 1000; p.Retry.MaxBackoffMS = 100 }, "must not be less"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := validConfig(t)
			provider := ProviderConfig{Type: "openai_chat", BaseURL: "http://127.0.0.1:1/v1"}
			test.mutate(&provider)
			cfg.Providers["local"] = provider
			err := cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Validate error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestValidateModelMetadata(t *testing.T) {
	cfg := validConfig(t)
	cfg.Model.Metadata = map[string]ModelMetadata{
		"anthropic/claude-opus-5-5": {
			ContextWindow:   1000000,
			MaxOutputTokens: 128000,
		},
		"anthropic/unknown": {
			ContextWindow: 200000,
		},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}

	tests := []struct {
		name  string
		spec  string
		value ModelMetadata
		want  string
	}{
		{"empty", "anthropic/unknown", ModelMetadata{}, "at least one field"},
		{"negative", "anthropic/unknown", ModelMetadata{ContextWindow: -1}, "must be >= 0"},
		{"output over context", "anthropic/unknown", ModelMetadata{ContextWindow: 1000, MaxOutputTokens: 2000}, "must not exceed"},
		{"space key", " anthropic/unknown", ModelMetadata{ContextWindow: 1000}, "surrounding whitespace"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := validConfig(t)
			cfg.Model.Metadata = map[string]ModelMetadata{test.spec: test.value}
			err := cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Validate error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestValidateWebDefaults(t *testing.T) {
	cfg := validConfig(t)
	if cfg.Web.Enabled {
		t.Fatal("web.enabled should default to false")
	}
	if cfg.Web.TimeoutSeconds != 20 || cfg.Web.MaxBytes != 2<<20 || cfg.Web.MaxChars != 20000 {
		t.Fatalf("web defaults = %+v", cfg.Web)
	}
	if cfg.Web.Search.TimeoutSeconds != 10 || cfg.Web.Search.MaxResults != 5 {
		t.Fatalf("web search defaults = %+v", cfg.Web.Search)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestValidateWebEnabledRequiresSSRFProtection(t *testing.T) {
	cfg := validConfig(t)
	cfg.Web.Enabled = true
	cfg.Security.SSRFProtection = false
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "web.enabled=true requires security.ssrf_protection=true") {
		t.Fatalf("Validate error = %v, want SSRF requirement", err)
	}
}

func TestValidateWebValues(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{"timeout", func(c *Config) { c.Web.TimeoutSeconds = 0 }, "web.timeout_seconds"},
		{"max bytes", func(c *Config) { c.Web.MaxBytes = 1024 }, "web.max_bytes"},
		{"max chars", func(c *Config) { c.Web.MaxChars = 10 }, "web.max_chars"},
		{"allowed domain", func(c *Config) { c.Web.AllowedDomains = []string{"https://example.com"} }, "web.allowed_domains"},
		{"denied domain", func(c *Config) { c.Web.DeniedDomains = []string{"*.example.com"} }, "web.denied_domains"},
		{"provider", func(c *Config) { c.Web.Search.Provider = "google" }, "web.search.provider"},
		{"search timeout", func(c *Config) { c.Web.Search.TimeoutSeconds = 0 }, "web.search.timeout_seconds"},
		{"max results", func(c *Config) { c.Web.Search.MaxResults = 0 }, "web.search.max_results"},
		{"searxng url", func(c *Config) { c.Web.Search.Provider = "searxng" }, "web.search.base_url"},
		{"brave key", func(c *Config) { c.Web.Search.Provider = "brave" }, "web.search.api_key_env"},
		{"bad env", func(c *Config) {
			c.Web.Search.Provider = "brave"
			c.Web.Search.APIKeyEnv = "bad-name"
		}, "web.search.api_key_env"},
		{"http remote", func(c *Config) {
			c.Web.Search.Provider = "searxng"
			c.Web.Search.BaseURL = "http://search.example.com"
		}, "web.search.base_url"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := validConfig(t)
			test.mutate(cfg)
			err := cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Validate error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestValidateWebValidSearchProviders(t *testing.T) {
	cfg := validConfig(t)
	cfg.Web.Enabled = true
	cfg.Web.Search.Provider = "searxng"
	cfg.Web.Search.BaseURL = "http://127.0.0.1:8888"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("searxng loopback: %v", err)
	}
	cfg.Web.Search.Provider = "brave"
	cfg.Web.Search.BaseURL = "https://api.search.brave.com/res/v1/web/search"
	cfg.Web.Search.APIKeyEnv = "BRAVE_API_KEY"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("brave: %v", err)
	}
	cfg.Web.Search.BaseURL = "http://api.search.brave.com"
	if err := cfg.Validate(); err == nil {
		t.Fatal("brave over http should fail")
	}
}

func TestValidateMCPHTTPTransport(t *testing.T) {
	cfg := validConfig(t)
	cfg.MCP.Servers["remote"] = MCPServerConfig{
		Enabled:   true,
		Transport: "http",
		URL:       "http://127.0.0.1:1234/mcp",
		Headers:   map[string]string{"Authorization": "Bearer token"},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestValidateMCPTransportErrors(t *testing.T) {
	tests := []struct {
		name   string
		server MCPServerConfig
		want   string
	}{
		{"http url", MCPServerConfig{Enabled: true, Transport: "http"}, "url must not be empty"},
		{"http command", MCPServerConfig{Enabled: true, Transport: "http", URL: "http://127.0.0.1:1/mcp", Command: "npx"}, "does not accept command"},
		{"stdio url", MCPServerConfig{Enabled: true, Command: "npx", URL: "https://example.com/mcp"}, "only valid with transport=http"},
		{"unknown", MCPServerConfig{Enabled: true, Transport: "tcp"}, "must be stdio or http"},
		{"remote http", MCPServerConfig{Enabled: true, Transport: "http", URL: "http://example.com/mcp"}, "must use https"},
		{"userinfo", MCPServerConfig{Enabled: true, Transport: "http", URL: "https://user:pass@example.com/mcp"}, "without userinfo"},
		{"fragment", MCPServerConfig{Enabled: true, Transport: "http", URL: "https://example.com/mcp#x"}, "without userinfo"},
		{"forbidden header", MCPServerConfig{Enabled: true, Transport: "http", URL: "http://127.0.0.1:1/mcp", Headers: map[string]string{"Mcp-Session-Id": "x"}}, "managed by the client"},
		{"bad header name", MCPServerConfig{Enabled: true, Transport: "http", URL: "http://127.0.0.1:1/mcp", Headers: map[string]string{"Bad Header": "x"}}, "invalid header name"},
		{"header newline", MCPServerConfig{Enabled: true, Transport: "http", URL: "http://127.0.0.1:1/mcp", Headers: map[string]string{"Authorization": "x\r\ny"}}, "invalid value"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := validConfig(t)
			cfg.MCP.Servers["remote"] = test.server
			err := cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Validate error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestValidateControlPlaneLimits(t *testing.T) {
	cfg := validConfig(t)
	cfg.Gateway.ControlPlane.Limits = ControlPlaneLimits{
		PrincipalPerMinute:          30,
		ChannelPerMinute:            60,
		LimiterMaxKeys:              500,
		InboxCapacity:               2_000,
		OutboxCapacity:              3_000,
		BacklogWarn:                 1_500,
		OldestPendingWarnSeconds:    120,
		InboxTerminalRetentionDays:  3,
		InboxUnknownRetentionDays:   14,
		OutboxSentRetentionDays:     5,
		OutboxTerminalRetentionDays: 21,
		EventRetentionDays:          10,
		EventMaxRows:                50_000,
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate with explicit limits: %v", err)
	}

	for _, tc := range []struct {
		name string
		edit func(*ControlPlaneLimits)
	}{
		{"principal_per_minute", func(l *ControlPlaneLimits) { l.PrincipalPerMinute = -1 }},
		{"channel_per_minute", func(l *ControlPlaneLimits) { l.ChannelPerMinute = 10_001 }},
		{"limiter_max_keys", func(l *ControlPlaneLimits) { l.LimiterMaxKeys = -1 }},
		{"inbox_capacity", func(l *ControlPlaneLimits) { l.InboxCapacity = 200_001 }},
		{"outbox_capacity", func(l *ControlPlaneLimits) { l.OutboxCapacity = -1 }},
		{"backlog_warn", func(l *ControlPlaneLimits) { l.BacklogWarn = 200_001 }},
		{"oldest_pending_warn_seconds", func(l *ControlPlaneLimits) { l.OldestPendingWarnSeconds = 86_401 }},
		{"inbox_terminal_retention_days", func(l *ControlPlaneLimits) { l.InboxTerminalRetentionDays = -1 }},
		{"inbox_unknown_retention_days", func(l *ControlPlaneLimits) { l.InboxUnknownRetentionDays = 3_651 }},
		{"outbox_sent_retention_days", func(l *ControlPlaneLimits) { l.OutboxSentRetentionDays = -1 }},
		{"outbox_terminal_retention_days", func(l *ControlPlaneLimits) { l.OutboxTerminalRetentionDays = 3_651 }},
		{"event_retention_days", func(l *ControlPlaneLimits) { l.EventRetentionDays = -1 }},
		{"event_max_rows", func(l *ControlPlaneLimits) { l.EventMaxRows = 1_000_001 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validConfig(t)
			tc.edit(&cfg.Gateway.ControlPlane.Limits)
			err := cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), "gateway.control_plane.limits."+tc.name) {
				t.Fatalf("Validate error = %v, want %s problem", err, tc.name)
			}
		})
	}
}

func TestValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		want string
		edit func(*Config)
	}{
		{"config version", "config_version", func(c *Config) { c.ConfigVersion = 2 }},
		{"server socket", "server.socket", func(c *Config) { c.Server.Socket = "" }},
		{"session cache negative", "server.session_cache_size", func(c *Config) {
			c.Server.SessionCacheSize = -1
		}},
		{"session cache too large", "server.session_cache_size", func(c *Config) {
			c.Server.SessionCacheSize = 10001
		}},
		{"session idle too short", "server.session_idle_timeout_seconds", func(c *Config) {
			c.Server.SessionIdleTimeoutSeconds = 59
		}},
		{"session idle too long", "server.session_idle_timeout_seconds", func(c *Config) {
			c.Server.SessionIdleTimeoutSeconds = 86401
		}},
		{"model output", "model.max_output_tokens", func(c *Config) { c.Model.MaxOutputTokens = 0 }},
		{"model temperature", "model.temperature", func(c *Config) { c.Model.Temperature = 3 }},
		{"agent iterations", "agent.max_iterations", func(c *Config) { c.Agent.MaxIterations = 0 }},
		{"agent tokens", "agent.max_tokens_per_turn", func(c *Config) { c.Agent.MaxTokensPerTurn = -1 }},
		{"agent interrupt", "agent.interrupt_behavior", func(c *Config) { c.Agent.InterruptBehavior = "steer" }},
		{"agent workspace", "agent.workspace", func(c *Config) { c.Agent.Workspace = "" }},
		{"agent workspace root empty", "agent.workspace_roots[0] must not be empty", func(c *Config) {
			c.Agent.WorkspaceRoots = []string{" "}
		}},
		{"agent workspace root relative", "agent.workspace_roots[0] must be an absolute path", func(c *Config) {
			c.Agent.WorkspaceRoots = []string{"relative/dir"}
		}},
		{"preflight", "context.preflight_threshold", func(c *Config) { c.Context.PreflightThreshold = 1 }},
		{"gateway threshold", "context.gateway_threshold", func(c *Config) { c.Context.GatewayThreshold = 1.1 }},
		{"protect last n", "context.protect_last_n", func(c *Config) { c.Context.ProtectLastN = 0 }},
		{"micro compact", "context.micro_compact_chars", func(c *Config) { c.Context.MicroCompactChars = 0 }},
		{"memory limit", "memory.memory_limit_chars", func(c *Config) { c.Memory.MemoryLimitChars = 0 }},
		{"user limit", "memory.user_limit_chars", func(c *Config) { c.Memory.UserLimitChars = 0 }},
		{"skills budget", "skills.index_token_budget", func(c *Config) { c.Skills.IndexTokenBudget = 0 }},
		{"terminal backend", "terminal.backend", func(c *Config) { c.Terminal.Backend = "podman" }},
		{"terminal timeout", "terminal.timeout_seconds", func(c *Config) { c.Terminal.TimeoutSeconds = 0 }},
		{"terminal output", "terminal.max_output_chars", func(c *Config) { c.Terminal.MaxOutputChars = 0 }},
		{"docker image", "terminal.docker.image", func(c *Config) {
			c.Terminal.Backend = "docker"
			c.Terminal.Docker.Image = ""
		}},
		{"docker image injection", "terminal.docker.image contains unsupported characters", func(c *Config) {
			c.Terminal.Backend = "docker"
			c.Terminal.Docker.Image = "--privileged"
		}},
		{"docker network", "terminal.docker.network contains unsupported characters", func(c *Config) {
			c.Terminal.Backend = "docker"
			c.Terminal.Docker.Network = "bridge; rm -rf /"
		}},
		{"ssh host", "terminal.ssh.host", func(c *Config) {
			c.Terminal.Backend = "ssh"
			c.Terminal.SSH.User = "user"
			c.Terminal.SSH.Workspace = "/srv/app"
		}},
		{"ssh host injection", "terminal.ssh.host contains unsupported characters", func(c *Config) {
			c.Terminal.Backend = "ssh"
			c.Terminal.SSH.Host = "-oProxyCommand=bad"
			c.Terminal.SSH.User = "user"
			c.Terminal.SSH.Workspace = "/srv/app"
		}},
		{"ssh port", "terminal.ssh.port", func(c *Config) {
			c.Terminal.Backend = "ssh"
			c.Terminal.SSH.Host = "host.example.com"
			c.Terminal.SSH.User = "user"
			c.Terminal.SSH.Workspace = "/srv/app"
			c.Terminal.SSH.Port = 0
		}},
		{"ssh workspace empty", "terminal.ssh.workspace", func(c *Config) {
			c.Terminal.Backend = "ssh"
			c.Terminal.SSH.Host = "host.example.com"
			c.Terminal.SSH.User = "user"
			c.Terminal.SSH.Workspace = ""
		}},
		{"ssh relative workspace", "terminal.ssh.workspace must be an absolute remote path", func(c *Config) {
			c.Terminal.Backend = "ssh"
			c.Terminal.SSH.Host = "host.example.com"
			c.Terminal.SSH.User = "user"
			c.Terminal.SSH.Workspace = "srv/app"
		}},
		{"approval mode", "approvals.mode", func(c *Config) { c.Approvals.Mode = "yolo" }},
		{"approval timeout", "approvals.timeout_seconds", func(c *Config) { c.Approvals.TimeoutSeconds = 0 }},
		{"telegram token", "gateway.telegram.token_env", func(c *Config) {
			c.Gateway.Enabled = true
			c.Gateway.Telegram.Enabled = true
			c.Gateway.Telegram.TokenEnv = ""
		}},
		{"webhook secret", "gateway.webhook.shared_secret_env", func(c *Config) {
			c.Gateway.Enabled = true
			c.Gateway.Webhook.Enabled = true
			c.Gateway.Webhook.SharedSecretEnv = ""
		}},
		{"webhook listen", "gateway.webhook.listen", func(c *Config) {
			c.Gateway.Enabled = true
			c.Gateway.Webhook.Enabled = true
			c.Gateway.Webhook.Listen = ""
		}},
		{"webhook routes", "gateway.webhook.routes", func(c *Config) {
			c.Gateway.Enabled = true
			c.Gateway.Webhook.Enabled = true
		}},
		{"webhook path", "gateway.webhook.routes[0].path", func(c *Config) {
			c.Gateway.Enabled = true
			c.Gateway.Webhook.Enabled = true
			c.Gateway.Webhook.Routes = []WebhookRouteConfig{{Path: "hooks/build", ChatID: "ci"}}
		}},
		{"webhook duplicate path", "gateway.webhook.routes[1].path duplicates", func(c *Config) {
			c.Gateway.Enabled = true
			c.Gateway.Webhook.Enabled = true
			c.Gateway.Webhook.Routes = []WebhookRouteConfig{
				{Path: "/hooks/build", ChatID: "a"},
				{Path: "/hooks/build", ChatID: "b"},
			}
		}},
		{"webhook chat id", "gateway.webhook.routes[0].chat_id", func(c *Config) {
			c.Gateway.Enabled = true
			c.Gateway.Webhook.Enabled = true
			c.Gateway.Webhook.Routes = []WebhookRouteConfig{{Path: "/hooks/build", ChatID: "ci/../x"}}
		}},
		{"webhook chat type", "gateway.webhook.routes[0].chat_type", func(c *Config) {
			c.Gateway.Enabled = true
			c.Gateway.Webhook.Enabled = true
			c.Gateway.Webhook.Routes = []WebhookRouteConfig{{Path: "/hooks/build", ChatID: "ci", ChatType: "forum"}}
		}},
		{"webhook duplicate chat", "gateway.webhook.routes[1] duplicates", func(c *Config) {
			c.Gateway.Enabled = true
			c.Gateway.Webhook.Enabled = true
			c.Gateway.Webhook.Routes = []WebhookRouteConfig{
				{Path: "/hooks/build", ChatID: "ci", ThreadID: "t1"},
				{Path: "/hooks/deploy", ChatID: "ci", ThreadID: "t1"},
			}
		}},
		{"webhook callback", "gateway.webhook.routes[0].callback_url", func(c *Config) {
			c.Gateway.Enabled = true
			c.Gateway.Webhook.Enabled = true
			c.Gateway.Webhook.Routes = []WebhookRouteConfig{{
				Path: "/hooks/build", ChatID: "ci", CallbackURL: "https://example.com/cb#frag",
			}}
		}},
		{"cron concurrency", "cron.max_parallel_jobs", func(c *Config) { c.Cron.MaxParallelJobs = 0 }},
		{"delegation concurrency", "delegation.max_concurrent_children", func(c *Config) {
			c.Delegation.MaxConcurrentChildren = 0
		}},
		{"logging level", "logging.level", func(c *Config) { c.Logging.Level = "verbose" }},
		{"logging format", "logging.format", func(c *Config) { c.Logging.Format = "xml" }},
		{"audit retention negative", "logging.audit_retention_days", func(c *Config) {
			c.Logging.AuditRetentionDays = -1
		}},
		{"audit retention too large", "logging.audit_retention_days", func(c *Config) {
			c.Logging.AuditRetentionDays = 3651
		}},
		{"cron run retention negative", "cron.run_retention_days", func(c *Config) {
			c.Cron.RunRetentionDays = -1
		}},
		{"cron run retention too large", "cron.run_retention_days", func(c *Config) {
			c.Cron.RunRetentionDays = 3651
		}},
		{"provider type", "providers.bad.type", func(c *Config) {
			c.Providers["bad"] = ProviderConfig{Type: "unknown"}
		}},
		{"cache ttl value", "providers.anthropic.cache_ttl", func(c *Config) {
			c.Providers["anthropic"] = ProviderConfig{Type: "anthropic_messages", CacheTTL: "2h"}
		}},
		{"cache ttl on other provider", "providers.local.cache_ttl", func(c *Config) {
			c.Providers["local"] = ProviderConfig{Type: "openai_chat", CacheTTL: "1h"}
		}},
		{"fallback empty", "model.fallbacks[0] must not be empty", func(c *Config) {
			c.Model.Fallbacks = []string{" "}
		}},
		{"fallback whitespace", "model.fallbacks[0] must not have surrounding whitespace", func(c *Config) {
			c.Model.Fallbacks = []string{" other/model"}
		}},
		{"fallback repeats default", "model.fallbacks[0] repeats model.default", func(c *Config) {
			c.Model.Fallbacks = []string{"test/model"}
		}},
		{"fallback duplicate", "model.fallbacks[1] duplicates", func(c *Config) {
			c.Model.Fallbacks = []string{"other/a", "other/a"}
		}},
		{"api key env name", "providers.local.api_key_env[0] must be a valid environment variable name", func(c *Config) {
			c.Providers["local"] = ProviderConfig{
				Type: "openai_chat", BaseURL: "http://127.0.0.1:8080/v1", APIKeyEnv: StringList{"BAD-NAME"},
			}
		}},
		{"api key env whitespace", "providers.local.api_key_env[0] must not have surrounding whitespace", func(c *Config) {
			c.Providers["local"] = ProviderConfig{
				Type: "openai_chat", BaseURL: "http://127.0.0.1:8080/v1", APIKeyEnv: StringList{" KEY"},
			}
		}},
		{"api key env duplicate", "providers.local.api_key_env[1] duplicates KEY", func(c *Config) {
			c.Providers["local"] = ProviderConfig{
				Type: "openai_chat", BaseURL: "http://127.0.0.1:8080/v1", APIKeyEnv: StringList{"KEY", "KEY"},
			}
		}},
		{"provider key empty", "providers.local.keys[0] must not be empty", func(c *Config) {
			c.Providers["local"] = ProviderConfig{
				Type: "openai_chat", BaseURL: "http://127.0.0.1:8080/v1", APIKeys: []string{" "},
			}
		}},
		{"provider key whitespace", "providers.local.keys[0] must not have surrounding whitespace", func(c *Config) {
			c.Providers["local"] = ProviderConfig{
				Type: "openai_chat", BaseURL: "http://127.0.0.1:8080/v1", APIKeys: []string{" key"},
			}
		}},
		{"provider key duplicate", "providers.local.keys[1] duplicates an earlier key", func(c *Config) {
			c.Providers["local"] = ProviderConfig{
				Type: "openai_chat", BaseURL: "http://127.0.0.1:8080/v1", APIKeys: []string{"key", "key"},
			}
		}},
		{"provider key newline", "providers.local.keys[0] contains an unsupported character", func(c *Config) {
			c.Providers["local"] = ProviderConfig{
				Type: "openai_chat", BaseURL: "http://127.0.0.1:8080/v1", APIKeys: []string{"a\nb"},
			}
		}},
		{"auxiliary reserved endpoint", "auxiliary.compression.base_url/api_key_env are reserved", func(c *Config) {
			c.Auxiliary["compression"] = AuxModelConfig{Model: "test/model", BaseURL: "https://example.com"}
		}},
		{"auxiliary fallback empty", "auxiliary.compression.fallbacks[0] must not be empty", func(c *Config) {
			c.Auxiliary["compression"] = AuxModelConfig{Model: "test/model", Fallbacks: []string{""}}
		}},
		{"auxiliary fallback whitespace", "auxiliary.compression.fallbacks[0] must not have surrounding whitespace", func(c *Config) {
			c.Auxiliary["compression"] = AuxModelConfig{Model: "test/model", Fallbacks: []string{" backup/model"}}
		}},
		{"auxiliary fallback duplicate", "auxiliary.compression.fallbacks[1] duplicates", func(c *Config) {
			c.Auxiliary["compression"] = AuxModelConfig{
				Model: "test/model", Fallbacks: []string{"backup/model", "backup/model"},
			}
		}},
		{"mcp command", "mcp.servers.local.command", func(c *Config) {
			c.MCP.Servers["local"] = MCPServerConfig{Enabled: true}
		}},
		{"mcp name", "mcp.servers.Bad Name", func(c *Config) {
			c.MCP.Servers["Bad Name"] = MCPServerConfig{Enabled: true, Command: "server"}
		}},
		{"mcp timeout", "mcp.servers.local.timeout_seconds", func(c *Config) {
			c.MCP.Servers["local"] = MCPServerConfig{Enabled: true, Command: "server", TimeoutSeconds: 3601}
		}},
		{"mcp env name", "mcp.servers.local.env", func(c *Config) {
			c.MCP.Servers["local"] = MCPServerConfig{
				Enabled: true, Command: "server", Env: map[string]string{"BAD=NAME": "x"},
			}
		}},
		{"mcp arg NUL", "mcp.servers.local.args", func(c *Config) {
			c.MCP.Servers["local"] = MCPServerConfig{Enabled: true, Command: "server", Args: []string{"a\x00b"}}
		}},
		{"mcp env NUL", "mcp.servers.local.env.VALUE", func(c *Config) {
			c.MCP.Servers["local"] = MCPServerConfig{
				Enabled: true, Command: "server", Env: map[string]string{"VALUE": "a\x00b"},
			}
		}},
		{"checkpoint file bytes", "checkpoint.max_file_bytes", func(c *Config) {
			c.Checkpoint.MaxFileBytes = 0
		}},
		{"checkpoint repo bytes", "checkpoint.max_repo_bytes", func(c *Config) {
			c.Checkpoint.MaxRepoBytes = 0
		}},
		{"checkpoint file exceeds repo", "checkpoint.max_file_bytes must not exceed", func(c *Config) {
			c.Checkpoint.MaxFileBytes = c.Checkpoint.MaxRepoBytes + 1
		}},
		{"checkpoint count", "checkpoint.max_checkpoints", func(c *Config) {
			c.Checkpoint.MaxCheckpoints = 501
		}},
		{"checkpoint exclude empty", "checkpoint.exclude[0] must not be empty", func(c *Config) {
			c.Checkpoint.Exclude = []string{""}
		}},
		{"checkpoint exclude whitespace", "checkpoint.exclude[0] must not have surrounding whitespace", func(c *Config) {
			c.Checkpoint.Exclude = []string{" build/"}
		}},
		{"checkpoint exclude absolute", "checkpoint.exclude[0] must be a workspace-relative pattern", func(c *Config) {
			c.Checkpoint.Exclude = []string{"/etc/passwd"}
		}},
		{"checkpoint exclude escape", "checkpoint.exclude[0] must be a workspace-relative pattern", func(c *Config) {
			c.Checkpoint.Exclude = []string{"../outside"}
		}},
		{"checkpoint exclude glob", "checkpoint.exclude[0] is not a valid glob pattern", func(c *Config) {
			c.Checkpoint.Exclude = []string{"[bad"}
		}},
		{"checkpoint exclude duplicate", "checkpoint.exclude[1] duplicates", func(c *Config) {
			c.Checkpoint.Exclude = []string{"tmp/*", "tmp/*"}
		}},
		{"checkpoint ssh backend", "checkpoint.enabled is not supported with the ssh terminal backend", func(c *Config) {
			c.Checkpoint.Enabled = true
			c.Terminal.Backend = "ssh"
			c.Terminal.SSH.Host = "host.example.com"
			c.Terminal.SSH.User = "shelton"
			c.Terminal.SSH.Workspace = "/srv/app"
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validConfig(t)
			tc.edit(cfg)
			err := cfg.Validate()
			if err == nil {
				t.Fatalf("Validate succeeded, want error containing %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want containing %q", err, tc.want)
			}
		})
	}
}

func TestWarnings(t *testing.T) {
	cfg := validConfig(t)
	cfg.Model.Default = ""
	cfg.Approvals.Mode = "off"
	cfg.Gateway.DefaultDeny = false
	cfg.Gateway.AllowAllUsers = true
	cfg.Gateway.Telegram.AllowAllUsers = true
	cfg.Gateway.Webhook.Enabled = true
	cfg.Terminal.Backend = "ssh"
	cfg.Terminal.EnvPassthrough = []string{"PATH"}
	cfg.Security.ScanMemory = false
	cfg.Security.RedactSecrets = false
	cfg.Providers["local"] = ProviderConfig{
		Type:    "openai_chat",
		BaseURL: "http://127.0.0.1:8080/v1",
		APIKey:  "super-secret",
	}

	joined := strings.Join(cfg.Warnings(), "\n")
	for _, want := range []string{
		"model.default is empty",
		"approvals.mode=off",
		"gateway.default_deny=false",
		"gateway.allow_all_users=true",
		"gateway.telegram.allow_all_users=true",
		"gateway.webhook is enabled; HMAC-authenticated routes bypass user allowlists",
		"terminal.env_passthrough is not supported by the ssh backend",
		"terminal.ssh.key is empty",
		"security.scan_memory=false",
		"security.redact_secrets=false",
		"providers.local has a literal api_key/keys value",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("warnings missing %q:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "super-secret") {
		t.Fatalf("warnings leaked a secret value:\n%s", joined)
	}
}

func TestValidationErrorAggregatesAndDoesNotLeakSecret(t *testing.T) {
	cfg := validConfig(t)
	cfg.ConfigVersion = 9
	cfg.Server.Socket = ""
	cfg.Providers["bad"] = ProviderConfig{
		Type:    "unknown",
		BaseURL: "http://127.0.0.1",
		APIKey:  "super-secret",
	}
	err := cfg.Validate()
	if err == nil {
		t.Fatal("Validate succeeded, want error")
	}
	ve, ok := err.(*ValidationError)
	if !ok {
		t.Fatalf("error type = %T, want *ValidationError", err)
	}
	if len(ve.Problems) < 2 {
		t.Fatalf("problems = %#v, want multiple", ve.Problems)
	}
	if strings.Contains(err.Error(), "super-secret") {
		t.Fatalf("validation error leaked secret: %v", err)
	}
	if !strings.Contains(err.Error(), "invalid configuration") {
		t.Fatalf("error = %q", err)
	}
}

func TestValidateAlwaysGrantTTL(t *testing.T) {
	cfg := validConfig(t)
	cfg.Approvals.AlwaysGrantTTLHours = 720
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid TTL: %v", err)
	}
	cfg.Approvals.AlwaysGrantTTLHours = 721
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "always_grant_ttl_hours") {
		t.Fatalf("TTL error = %v", err)
	}
}
