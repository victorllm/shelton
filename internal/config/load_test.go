package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func writeTestFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func TestLoadMissingConfigUsesDefaults(t *testing.T) {
	home := t.TempDir()
	res, err := Load(Options{Home: home, Environ: map[string]string{}})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if res.ConfigExists {
		t.Fatal("ConfigExists = true, want false")
	}
	if res.Config.Profile != "default" {
		t.Fatalf("Profile = %q, want default", res.Config.Profile)
	}
	if res.Config.Server.Socket != filepath.Join(home, "run", "shelton.sock") {
		t.Fatalf("Socket = %q", res.Config.Server.Socket)
	}
	if res.Config.Server.SessionCacheSize != 128 {
		t.Fatalf("SessionCacheSize = %d, want 128", res.Config.Server.SessionCacheSize)
	}
	if res.Config.Server.SessionIdleTimeoutSeconds != 2700 {
		t.Fatalf("SessionIdleTimeoutSeconds = %d, want 2700",
			res.Config.Server.SessionIdleTimeoutSeconds)
	}
	if len(res.Warnings) == 0 || !strings.Contains(strings.Join(res.Warnings, "\n"), "not found") {
		t.Fatalf("warnings = %#v, want missing-config warning", res.Warnings)
	}
	if err := res.Config.Validate(); err != nil {
		t.Fatalf("default config should validate, got: %v", err)
	}
	if !res.Config.Gateway.DefaultDeny {
		t.Error("Gateway.DefaultDeny = false, want true")
	}
	if !res.Config.Gateway.Pairing.Enabled {
		t.Error("Gateway.Pairing.Enabled = false, want true")
	}
	if !res.Config.Gateway.Telegram.GroupRequireMention {
		t.Error("Gateway.Telegram.GroupRequireMention = false, want true")
	}
	if len(res.Config.Gateway.AllowedUsers) != 0 || res.Config.Gateway.AllowAllUsers {
		t.Errorf("global gateway allowlist defaults = %v/%v, want empty/false",
			res.Config.Gateway.AllowedUsers, res.Config.Gateway.AllowAllUsers)
	}
	if !res.Config.Gateway.ControlPlane.Enabled {
		t.Error("Gateway.ControlPlane.Enabled = false, want true by default in v1.1")
	}
}

func TestLoadSessionCacheConfig(t *testing.T) {
	for _, tc := range []struct {
		name        string
		value       string
		wantSize    int
		wantTimeout int
	}{
		{name: "explicit values", value: "  session_cache_size: 7\n  session_idle_timeout_seconds: 90\n",
			wantSize: 7, wantTimeout: 90},
		{name: "zero uses defaults", value: "  session_cache_size: 0\n  session_idle_timeout_seconds: 0\n",
			wantSize: 0, wantTimeout: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			writeTestFile(t, filepath.Join(home, "config.yaml"),
				"config_version: 1\nmodel:\n  default: test/model\nserver:\n"+tc.value, 0o600)
			res, err := Load(Options{Home: home, Environ: map[string]string{}})
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if res.Config.Server.SessionCacheSize != tc.wantSize {
				t.Errorf("SessionCacheSize = %d, want %d",
					res.Config.Server.SessionCacheSize, tc.wantSize)
			}
			if res.Config.Server.SessionIdleTimeoutSeconds != tc.wantTimeout {
				t.Errorf("SessionIdleTimeoutSeconds = %d, want %d",
					res.Config.Server.SessionIdleTimeoutSeconds, tc.wantTimeout)
			}
			if err := res.Config.Validate(); err != nil {
				t.Fatalf("Validate: %v", err)
			}
		})
	}
}

func TestLoadGatewayControlPlane(t *testing.T) {
	for _, tc := range []struct {
		name    string
		value   string
		want    bool
		wantErr bool
	}{
		{name: "enabled", value: "true", want: true},
		{name: "disabled rejected in v1.17", value: "false", want: false, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			writeTestFile(t, filepath.Join(home, "config.yaml"), `
config_version: 1
gateway:
  control_plane:
    enabled: `+tc.value+`
`, 0o600)
			res, err := Load(Options{Home: home, Environ: map[string]string{}})
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if res.Config.Gateway.ControlPlane.Enabled != tc.want {
				t.Fatalf("Gateway.ControlPlane.Enabled = %v, want %v", res.Config.Gateway.ControlPlane.Enabled, tc.want)
			}
			err = res.Config.Validate()
			if tc.wantErr && err == nil {
				t.Fatal("Validate accepted legacy disabled control plane")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("Validate: %v", err)
			}
		})
	}
}
func TestLoadGatewayControlPlaneLimits(t *testing.T) {
	home := t.TempDir()
	writeTestFile(t, filepath.Join(home, "config.yaml"), `
config_version: 1
model:
  default: test/model
gateway:
  control_plane:
    enabled: true
    limits:
      principal_per_minute: 30
      channel_per_minute: 90
      limiter_max_keys: 500
      inbox_capacity: 2000
      outbox_capacity: 3000
      backlog_warn: 1500
      oldest_pending_warn_seconds: 120
      inbox_terminal_retention_days: 3
      inbox_unknown_retention_days: 14
      outbox_sent_retention_days: 5
      outbox_terminal_retention_days: 21
      event_retention_days: 10
      event_max_rows: 50000
`, 0o600)
	res, err := Load(Options{Home: home, Environ: map[string]string{}})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	got := res.Config.Gateway.ControlPlane.Limits
	want := ControlPlaneLimits{
		PrincipalPerMinute: 30, ChannelPerMinute: 90, LimiterMaxKeys: 500,
		InboxCapacity: 2_000, OutboxCapacity: 3_000, BacklogWarn: 1_500,
		OldestPendingWarnSeconds: 120, InboxTerminalRetentionDays: 3,
		InboxUnknownRetentionDays: 14, OutboxSentRetentionDays: 5,
		OutboxTerminalRetentionDays: 21, EventRetentionDays: 10,
		EventMaxRows: 50_000,
	}
	if got != want {
		t.Fatalf("limits = %+v, want %+v", got, want)
	}
	if err := res.Config.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestDefaultsProtectSensitivePaths(t *testing.T) {
	base := t.TempDir()
	profile := filepath.Join(base, "profiles", "work")
	cfg := Defaults(Paths{BaseHome: base, HomeDir: profile, Profile: "work"})
	required := map[string]bool{
		filepath.Join(profile, ".env"):        false,
		filepath.Join(profile, "config.yaml"): false,
		filepath.Join(profile, "memories"):    false,
		filepath.Join(base, ".env"):           false,
		filepath.Join(base, "config.yaml"):    false,
		"~/.ssh":                              false,
		"/etc":                                false,
	}
	for _, protected := range cfg.Security.ProtectedPaths {
		if _, ok := required[protected]; ok {
			required[protected] = true
		}
	}
	for protected, found := range required {
		if !found {
			t.Errorf("protected path %q missing from %v", protected, cfg.Security.ProtectedPaths)
		}
	}
}

func TestLoadValidConfigOverridesDefaults(t *testing.T) {
	home := t.TempDir()
	writeTestFile(t, filepath.Join(home, "config.yaml"), `
config_version: 1
server:
  socket: /tmp/shelton-test.sock
model:
  default: test/model
  max_output_tokens: 4096
context:
  preflight_threshold: 0.4
providers:
  test:
    type: openai_chat
    base_url: http://127.0.0.1:8080/v1
    api_key_env: TEST_API_KEY
`, 0o600)

	res, err := Load(Options{Home: home, Environ: map[string]string{}})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !res.ConfigExists {
		t.Fatal("ConfigExists = false, want true")
	}
	if res.Config.Server.Socket != "/tmp/shelton-test.sock" {
		t.Fatalf("Socket = %q", res.Config.Server.Socket)
	}
	if res.Config.Model.Default != "test/model" {
		t.Fatalf("Model.Default = %q", res.Config.Model.Default)
	}
	if res.Config.Model.MaxOutputTokens != 4096 {
		t.Fatalf("MaxOutputTokens = %d", res.Config.Model.MaxOutputTokens)
	}
	if res.Config.Context.PreflightThreshold != 0.4 {
		t.Fatalf("PreflightThreshold = %v", res.Config.Context.PreflightThreshold)
	}
	if res.Config.Context.ProtectLastN != 20 {
		t.Fatalf("ProtectLastN = %d, want default 20", res.Config.Context.ProtectLastN)
	}
	if err := res.Config.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestLoadAnthropicCacheTTL(t *testing.T) {
	home := t.TempDir()
	writeTestFile(t, filepath.Join(home, "config.yaml"), `
config_version: 1
providers:
  anthropic:
    type: anthropic_messages
    base_url: https://api.anthropic.com
    api_key_env: ANTHROPIC_API_KEY
    cache_ttl: 1h
`, 0o600)

	res, err := Load(Options{Home: home, Environ: map[string]string{}})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := res.Config.Providers["anthropic"].CacheTTL; got != "1h" {
		t.Fatalf("CacheTTL = %q, want 1h", got)
	}
	if err := res.Config.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestLoadSSHBackendConfig(t *testing.T) {
	home := t.TempDir()
	writeTestFile(t, filepath.Join(home, "config.yaml"), `
config_version: 1
model:
  default: test/model
terminal:
  backend: ssh
  ssh:
    host: host.example.com
    port: 2222
    user: shelton
    key: "~/.ssh/id_ed25519"
    known_hosts: "~/.ssh/known_hosts"
    workspace: /srv/app
`, 0o600)

	res, err := Load(Options{Home: home, Environ: map[string]string{}})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	ssh := res.Config.Terminal.SSH
	if res.Config.Terminal.Backend != "ssh" || ssh.Host != "host.example.com" || ssh.Port != 2222 ||
		ssh.User != "shelton" || ssh.Key != "~/.ssh/id_ed25519" ||
		ssh.KnownHosts != "~/.ssh/known_hosts" || ssh.Workspace != "/srv/app" {
		t.Fatalf("SSH config = %+v, backend %q", ssh, res.Config.Terminal.Backend)
	}
	if err := res.Config.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

func TestLoadGatewayAuthorizationConfig(t *testing.T) {
	home := t.TempDir()
	writeTestFile(t, filepath.Join(home, "config.yaml"), `
config_version: 1
model:
  default: test/model
providers:
  test:
    type: openai_chat
    base_url: http://127.0.0.1:8080/v1
    api_key_env: TEST_API_KEY
gateway:
  enabled: true
  default_deny: false
  allowed_users:
    - 42
    - telegram:alice
  allow_all_users: true
  telegram:
    enabled: true
    token_env: TELEGRAM_BOT_TOKEN
    allowed_users:
      - "123"
    allow_all_users: true
    group_require_mention: false
`, 0o600)

	res, err := Load(Options{Home: home, Environ: map[string]string{}})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	gateway := res.Config.Gateway
	if !gateway.Enabled || gateway.DefaultDeny {
		t.Errorf("gateway enabled/default_deny = %v/%v, want true/false", gateway.Enabled, gateway.DefaultDeny)
	}
	if !gateway.AllowAllUsers {
		t.Error("Gateway.AllowAllUsers = false, want true")
	}
	if got := strings.Join(gateway.AllowedUsers, ","); got != "42,telegram:alice" {
		t.Errorf("Gateway.AllowedUsers = %q", got)
	}
	if !gateway.Telegram.AllowAllUsers {
		t.Error("Gateway.Telegram.AllowAllUsers = false, want true")
	}
	if gateway.Telegram.GroupRequireMention {
		t.Error("Gateway.Telegram.GroupRequireMention = true, want false")
	}
	if got := strings.Join(gateway.Telegram.AllowedUsers, ","); got != "123" {
		t.Errorf("Gateway.Telegram.AllowedUsers = %q", got)
	}

	warnings := strings.Join(res.Config.Warnings(), "\n")
	for _, want := range []string{
		"gateway.default_deny=false",
		"gateway.allow_all_users=true",
		"gateway.telegram.allow_all_users=true",
	} {
		if !strings.Contains(warnings, want) {
			t.Errorf("warnings missing %q:\n%s", want, warnings)
		}
	}
}

func TestLoadWebhookGatewayConfig(t *testing.T) {
	home := t.TempDir()
	writeTestFile(t, filepath.Join(home, "config.yaml"), `
config_version: 1
model:
  default: test/model
providers:
  test:
    type: openai_chat
    base_url: http://127.0.0.1:8080/v1
    api_key_env: TEST_API_KEY
gateway:
  enabled: true
  webhook:
    enabled: true
    listen: 127.0.0.1:0
    shared_secret_env: WEBHOOK_SECRET
    routes:
      - path: /hooks/build
        chat_id: ci
        chat_type: group
        user_id: deploy-bot
        user_name: Deploy Bot
        callback_url: https://example.com/shelton/callback
      - path: /hooks/deploy
        chat_id: deploy
        thread_id: release
`, 0o600)

	res, err := Load(Options{Home: home, Environ: map[string]string{}})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	webhook := res.Config.Gateway.Webhook
	if !webhook.Enabled || webhook.Listen != "127.0.0.1:0" || webhook.SharedSecretEnv != "WEBHOOK_SECRET" {
		t.Fatalf("webhook config = %+v", webhook)
	}
	if len(webhook.Routes) != 2 {
		t.Fatalf("routes = %d, want 2", len(webhook.Routes))
	}
	first := webhook.Routes[0]
	if first.Path != "/hooks/build" || first.ChatID != "ci" || first.ChatType != "group" ||
		first.UserID != "deploy-bot" || first.UserName != "Deploy Bot" ||
		first.CallbackURL != "https://example.com/shelton/callback" {
		t.Fatalf("first route = %+v", first)
	}
	second := webhook.Routes[1]
	if second.Path != "/hooks/deploy" || second.ChatID != "deploy" || second.ThreadID != "release" ||
		second.ChatType != "" || second.CallbackURL != "" {
		t.Fatalf("second route = %+v", second)
	}
	if err := res.Config.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	warnings := strings.Join(res.Config.Warnings(), "\n")
	if !strings.Contains(warnings, "gateway.webhook is enabled; HMAC-authenticated routes bypass user allowlists") {
		t.Errorf("warnings missing webhook trust warning:\n%s", warnings)
	}
}

func TestLoadUnknownField(t *testing.T) {
	home := t.TempDir()
	writeTestFile(t, filepath.Join(home, "config.yaml"), `
config_version: 1
unknown_field: true
`, 0o600)

	_, err := Load(Options{Home: home, Environ: map[string]string{}})
	if err == nil {
		t.Fatal("Load succeeded, want unknown-field error")
	}
	if !strings.Contains(err.Error(), "unknown_field") {
		t.Fatalf("error = %q, want mention of unknown_field", err)
	}
}

func TestLoadUnknownNestedField(t *testing.T) {
	home := t.TempDir()
	writeTestFile(t, filepath.Join(home, "config.yaml"), `
config_version: 1
model:
  default: test/model
providers:
  test:
    type: openai_chat
    base_url: http://127.0.0.1:8080/v1
    unexpected: true
`, 0o600)

	_, err := Load(Options{Home: home, Environ: map[string]string{}})
	if err == nil {
		t.Fatal("Load succeeded, want unknown nested-field error")
	}
	if !strings.Contains(err.Error(), "unexpected") {
		t.Fatalf("error = %q, want mention of unexpected", err)
	}
}

func TestLoadEnvInterpolationAndDotEnvPrecedence(t *testing.T) {
	home := t.TempDir()
	socketPath := filepath.Join(home, "custom.sock")
	writeTestFile(t, filepath.Join(home, ".env"), "SOCKET_PATH="+socketPath+"\nMODEL_NAME=dotenv-model\n", 0o644)
	if err := os.Chmod(filepath.Join(home, ".env"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(home, "config.yaml"), `
config_version: 1
server:
  socket: "${SOCKET_PATH}"
model:
  default: "${MODEL_NAME}"
`, 0o600)

	res, err := Load(Options{
		Home:    home,
		Environ: map[string]string{"MODEL_NAME": "process-model"},
	})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if res.Config.Server.Socket != socketPath {
		t.Fatalf("Socket = %q, want %q", res.Config.Server.Socket, socketPath)
	}
	if res.Config.Model.Default != "process-model" {
		t.Fatalf("Model.Default = %q, want process-model", res.Config.Model.Default)
	}
	if res.Env["MODEL_NAME"] != "process-model" {
		t.Fatalf("Env[MODEL_NAME] = %q, want process-model", res.Env["MODEL_NAME"])
	}
	if res.Env["SOCKET_PATH"] != socketPath {
		t.Fatalf("Env[SOCKET_PATH] = %q, want %q", res.Env["SOCKET_PATH"], socketPath)
	}
	if runtime.GOOS != "windows" {
		joined := strings.Join(res.Warnings, "\n")
		if !strings.Contains(joined, "0600") && !strings.Contains(joined, "permissions") {
			t.Fatalf("warnings = %#v, want .env permission warning", res.Warnings)
		}
	}
}

func TestLoadProfileEnvOverridesBaseEnv(t *testing.T) {
	base := t.TempDir()
	writeTestFile(t, filepath.Join(base, ".env"), "MODEL_NAME=base-model\n", 0o600)
	profileHome := filepath.Join(base, "profiles", "coder")
	writeTestFile(t, filepath.Join(profileHome, ".env"), "MODEL_NAME=profile-model\n", 0o600)
	writeTestFile(t, filepath.Join(profileHome, "config.yaml"), `
config_version: 1
model:
  default: "${MODEL_NAME}"
`, 0o600)

	res, err := Load(Options{
		Home:    base,
		Profile: "coder",
		Environ: map[string]string{},
	})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if res.Config.Model.Default != "profile-model" {
		t.Fatalf("Model.Default = %q, want profile-model", res.Config.Model.Default)
	}
	if res.Config.Profile != "coder" {
		t.Fatalf("Profile = %q, want coder", res.Config.Profile)
	}
	if res.Env["MODEL_NAME"] != "profile-model" {
		t.Fatalf("Env[MODEL_NAME] = %q, want profile-model", res.Env["MODEL_NAME"])
	}
}

func TestLoadConfigProfileMismatchWarns(t *testing.T) {
	home := t.TempDir()
	writeTestFile(t, filepath.Join(home, "config.yaml"), `
config_version: 1
profile: someone-else
model:
  default: test/model
`, 0o600)

	res, err := Load(Options{
		Home:       home,
		Profile:    "coder",
		ConfigFile: filepath.Join(home, "config.yaml"),
		Environ:    map[string]string{},
	})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if res.Config.Profile != "coder" {
		t.Fatalf("Profile = %q, want active profile coder", res.Config.Profile)
	}
	if !strings.Contains(strings.Join(res.Warnings, "\n"), "does not match") {
		t.Fatalf("warnings = %#v, want profile mismatch warning", res.Warnings)
	}
}

func TestLoadExplicitMissingConfigIsError(t *testing.T) {
	home := t.TempDir()
	_, err := Load(Options{
		Home:       home,
		ConfigFile: filepath.Join(home, "missing.yaml"),
		Environ:    map[string]string{},
	})
	if err == nil {
		t.Fatal("Load succeeded, want missing explicit config error")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Fatalf("error = %q, want not found", err)
	}
}

func TestLoadCommentOnlyConfig(t *testing.T) {
	home := t.TempDir()
	writeTestFile(t, filepath.Join(home, "config.yaml"), "# only comments\n", 0o600)
	res, err := Load(Options{Home: home, Environ: map[string]string{}})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if res.Config.Model.MaxOutputTokens != 8192 {
		t.Fatalf("defaults were not applied: %+v", res.Config.Model)
	}
}

func TestLoadMultipleDocumentsIsError(t *testing.T) {
	home := t.TempDir()
	writeTestFile(t, filepath.Join(home, "config.yaml"), "config_version: 1\n---\nconfig_version: 1\n", 0o600)
	_, err := Load(Options{Home: home, Environ: map[string]string{}})
	if err == nil || !strings.Contains(err.Error(), "multiple YAML documents") {
		t.Fatalf("Load error = %v, want multiple documents", err)
	}
}

func TestLoadAndValidateInvalidValue(t *testing.T) {
	home := t.TempDir()
	writeTestFile(t, filepath.Join(home, "config.yaml"), `
config_version: 1
model:
  default: test/model
context:
  preflight_threshold: 1.5
`, 0o600)
	res, err := LoadAndValidate(Options{Home: home, Environ: map[string]string{}})
	if err == nil {
		t.Fatal("LoadAndValidate succeeded, want validation error")
	}
	if res == nil {
		t.Fatal("Result is nil, want result alongside validation error")
	}
	if !strings.Contains(err.Error(), "context.preflight_threshold") {
		t.Fatalf("error = %q, want preflight_threshold", err)
	}
}

func TestExampleConfigLoadsAndValidates(t *testing.T) {
	res, err := LoadAndValidate(Options{
		Home:       t.TempDir(),
		ConfigFile: filepath.Join("..", "..", "config.example.yaml"),
		Environ:    map[string]string{},
	})
	if err != nil {
		t.Fatalf("LoadAndValidate example: %v", err)
	}
	if res == nil || !res.ConfigExists {
		t.Fatal("example config was not loaded")
	}
	if warnings := res.AllWarnings(); len(warnings) != 0 {
		t.Fatalf("example config warnings = %#v, want none", warnings)
	}
}

func TestExampleConfigLoadsWithWindowsStyleHome(t *testing.T) {
	// Regression for the Windows release smoke failure: expanding a Windows
	// home such as C:\Users\... inside a YAML double-quoted scalar makes \U an
	// invalid escape. config.example.yaml quotes ${SHELTON_HOME} paths with
	// single quotes so interpolation stays literal on every platform.
	const windowsHome = `C:\Users\runneradmin\AppData\Local\shelton`
	res, err := LoadAndValidate(Options{
		Home:       windowsHome,
		ConfigFile: filepath.Join("..", "..", "config.example.yaml"),
		Environ:    map[string]string{},
	})
	if err != nil {
		t.Fatalf("LoadAndValidate example with Windows-style home: %v", err)
	}
	home := res.Env["SHELTON_HOME"]
	if !strings.Contains(home, windowsHome) {
		t.Fatalf("SHELTON_HOME = %q, want it to contain %q", home, windowsHome)
	}
	if got, want := res.Config.Server.Socket, home+"/run/shelton.sock"; got != want {
		t.Errorf("server.socket = %q, want %q", got, want)
	}
	if got, want := res.Config.Logging.File, home+"/logs/shelton.log"; got != want {
		t.Errorf("logging.file = %q, want %q", got, want)
	}
	if got, want := res.Config.Logging.AuditFile, home+"/logs/audit.jsonl"; got != want {
		t.Errorf("logging.audit_file = %q, want %q", got, want)
	}
	protected := strings.Join(res.Config.Security.ProtectedPaths, "\n")
	for _, want := range []string{
		home + "/.env",
		home + "/config.yaml",
		home + "/memories",
	} {
		if !strings.Contains(protected, want) {
			t.Errorf("security.protected_paths = %v, want %q", res.Config.Security.ProtectedPaths, want)
		}
	}
}

func TestLoadProviderCredentialsAndFallbacks(t *testing.T) {
	home := t.TempDir()
	writeTestFile(t, filepath.Join(home, "config.yaml"), `
config_version: 1
model:
  default: test/model
  fallbacks:
    - backup/model
providers:
  test:
    type: openai_chat
    base_url: http://127.0.0.1:8080/v1
    api_key_env: [KEY_ONE, KEY_TWO]
    keys: [literal-one, literal-two]
  scalar:
    type: openai_responses
    base_url: http://127.0.0.1:8081/v1
    api_key_env: SINGLE_KEY
    keys:
      - literal-three
auxiliary:
  compression:
    provider: test
    model: cheap-model
    fallbacks: [scalar/fallback-model]
`, 0o600)

	res, err := Load(Options{Home: home, Environ: map[string]string{}})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	testProvider := res.Config.Providers["test"]
	if got := testProvider.APIKeyEnv; len(got) != 2 || got[0] != "KEY_ONE" || got[1] != "KEY_TWO" {
		t.Errorf("test api_key_env = %v", got)
	}
	if got := testProvider.APIKeys; len(got) != 2 || got[0] != "literal-one" || got[1] != "literal-two" {
		t.Errorf("test keys = %v", got)
	}
	scalar := res.Config.Providers["scalar"]
	if got := scalar.APIKeyEnv; len(got) != 1 || got[0] != "SINGLE_KEY" {
		t.Errorf("scalar api_key_env = %v", got)
	}
	if got := res.Config.Model.Fallbacks; len(got) != 1 || got[0] != "backup/model" {
		t.Errorf("model fallbacks = %v", got)
	}
	aux := res.Config.Auxiliary["compression"]
	if aux.Provider != "test" || aux.Model != "cheap-model" {
		t.Errorf("auxiliary = %#v", aux)
	}
	if got := aux.Fallbacks; len(got) != 1 || got[0] != "scalar/fallback-model" {
		t.Errorf("auxiliary fallbacks = %v", got)
	}
	if err := res.Config.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}
