package gatewaycp

import (
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"shelton/internal/gateway"
	"shelton/internal/gateway/pairing"
	"shelton/internal/gateway/platform/telegram"
	"shelton/internal/gateway/platform/webhook"
	"shelton/internal/model"
	"shelton/internal/security"
)

// Media mount prefixes used by envelope attachment references. References are
// "<prefix>/<relative path>" so an Envelope never carries an absolute host
// path; PlatformChannel resolves the relative path under the matching
// PathGuard at send time.
const (
	gatewayWorkspaceMount = "workspace"
	gatewayArtifactsMount = "artifacts"
)

// ExternalChannelSpec is the configured, not-yet-started shape of one external
// messaging channel. The legacy Router and the v1.1 control plane consume the
// same spec so startup validation, authorization and media policy cannot drift
// between the two paths.
type ExternalChannelSpec struct {
	Platform    gateway.Platform
	Channel     string
	Adapter     gateway.PlatformAdapter
	Authorizer  *gateway.Authorizer
	AuthKind    gateway.AuthKind
	Delivery    *gateway.Delivery
	InboxDir    string
	Fetcher     gateway.AttachmentFetcher
	MediaRoots  []*security.PathGuard
	MediaMounts []gateway.MediaMount
	Logger      *slog.Logger
}

// newTelegramChannelSpec validates the Telegram configuration and builds the
// adapter. It performs no network I/O; the caller starts the adapter.
func NewTelegramChannelSpec(runtime Host) (*ExternalChannelSpec, error) {
	cfg := runtime.Config()
	tokenEnv := strings.TrimSpace(cfg.Gateway.Telegram.TokenEnv)
	token := strings.TrimSpace(runtime.SettingsEnv()[tokenEnv])
	if token == "" {
		return nil, model.NewError(model.CodeInvalidInput, "app.gateway",
			"gateway.telegram is enabled but "+tokenEnv+" is empty; set it in the profile .env")
	}

	workspace := strings.TrimSpace(cfg.Agent.Workspace)
	absoluteWorkspace, err := filepath.Abs(workspace)
	if err != nil {
		return nil, model.WrapErrorf(model.CodeInvalidInput, "app.gateway", err,
			"agent.workspace %q", workspace)
	}
	if info, err := os.Stat(absoluteWorkspace); err != nil || !info.IsDir() {
		return nil, model.NewError(model.CodeInvalidInput, "app.gateway",
			"agent.workspace "+cfg.Agent.Workspace+" is not a directory")
	}

	// Media roots intentionally use no extra protected list: containment plus
	// symlink resolution constrain reads to these exact directories, and the
	// outbound parser additionally blocks credential-looking file names.
	workspaceGuard, err := security.NewPathGuard(absoluteWorkspace, []string{})
	if err != nil {
		return nil, model.WrapError(model.CodeInvalidInput, "app.gateway.media", err)
	}
	artifactsGuard, err := security.NewPathGuard(runtime.Paths.ArtifactsDir(), []string{})
	if err != nil {
		return nil, model.WrapError(model.CodeInternal, "app.gateway.media", err)
	}

	var pairingStore gateway.PairingStore
	if cfg.Gateway.Pairing.Enabled {
		store, err := pairing.Open(runtime.Paths.PairingFile())
		if err != nil {
			return nil, model.WrapError(model.CodeInternal, "app.gateway.pairing", err)
		}
		pairingStore = store
	}

	adapter, err := telegram.New(telegram.Options{
		Token:               token,
		GroupRequireMention: cfg.Gateway.Telegram.GroupRequireMention,
		Logger:              runtime.Logger,
	})
	if err != nil {
		return nil, err
	}
	authorizer := gateway.NewAuthorizer(gateway.AuthOptions{
		Platform:      string(gateway.PlatformTelegram),
		AllowAllUsers: cfg.Gateway.Telegram.AllowAllUsers,
		AllowedUsers:  cfg.Gateway.Telegram.AllowedUsers,
		// default_deny=false is the documented opt-out from the final deny rule;
		// the default stays true so an unconfigured gateway rejects everyone.
		GlobalAllowAllUsers: cfg.Gateway.AllowAllUsers || !cfg.Gateway.DefaultDeny,
		GlobalAllowedUsers:  cfg.Gateway.AllowedUsers,
		PairingEnabled:      cfg.Gateway.Pairing.Enabled,
	}, pairingStore)
	inboxDir, err := SecureInboxDir(absoluteWorkspace)
	if err != nil {
		return nil, err
	}
	return &ExternalChannelSpec{
		Platform:   gateway.PlatformTelegram,
		Channel:    string(gateway.PlatformTelegram),
		Adapter:    adapter,
		Authorizer: authorizer,
		// Allowlist is the conservative default; the control plane replaces it
		// with pairing proof when the authorizer reports a paired user.
		AuthKind:   gateway.AuthAllowlist,
		Delivery:   gateway.NewDelivery(adapter, runtime.Logger),
		InboxDir:   inboxDir,
		Fetcher:    adapter,
		MediaRoots: []*security.PathGuard{workspaceGuard, artifactsGuard},
		MediaMounts: []gateway.MediaMount{
			{Prefix: gatewayWorkspaceMount, Guard: workspaceGuard},
			{Prefix: gatewayArtifactsMount, Guard: artifactsGuard},
		},
		Logger: runtime.Logger,
	}, nil
}

// newWebhookChannelSpec validates the webhook configuration and builds the
// adapter. It performs no network I/O; the caller starts the adapter.
func NewWebhookChannelSpec(runtime Host) (*ExternalChannelSpec, error) {
	cfg := runtime.Config()
	secretEnv := strings.TrimSpace(cfg.Gateway.Webhook.SharedSecretEnv)
	if secretEnv == "" {
		return nil, model.NewError(model.CodeInvalidInput, "app.gateway.webhook",
			"gateway.webhook.shared_secret_env must not be empty when the webhook adapter is enabled")
	}
	secret := runtime.SettingsEnv()[secretEnv]
	if strings.TrimSpace(secret) == "" || len(secret) < webhook.MinSecretBytes {
		return nil, model.NewError(model.CodeInvalidInput, "app.gateway.webhook",
			"gateway.webhook is enabled but "+secretEnv+" is missing or shorter than "+
				strconv.Itoa(webhook.MinSecretBytes)+" bytes; set it in the profile .env")
	}
	routes, err := WebhookRoutes(cfg.Gateway.Webhook.Routes)
	if err != nil {
		return nil, err
	}
	adapter, err := webhook.New(webhook.Options{
		Listen: cfg.Gateway.Webhook.Listen,
		Secret: []byte(secret),
		Routes: routes,
		Logger: runtime.Logger,
	})
	if err != nil {
		return nil, err
	}
	authorizer := gateway.NewAuthorizer(gateway.AuthOptions{
		Platform: string(gateway.PlatformWebhook),
		// HMAC verification happens in the adapter before routing. The shared
		// secret is the credential, and every session is operator-configured.
		AllowAllUsers: true,
	}, nil)
	return &ExternalChannelSpec{
		Platform:   gateway.PlatformWebhook,
		Channel:    string(gateway.PlatformWebhook),
		Adapter:    adapter,
		Authorizer: authorizer,
		AuthKind:   gateway.AuthHMAC,
		Delivery:   gateway.NewDelivery(adapter, runtime.Logger),
		// No inbox and no media roots: webhook callbacks carry JSON text and
		// must never receive local files or absolute paths.
		Logger: runtime.Logger,
	}, nil
}

// enabledChannelSpecs builds every enabled external channel in deterministic
// order. The returned specs are not started.
func EnabledChannelSpecs(runtime Host) ([]*ExternalChannelSpec, error) {
	cfg := runtime.Config()
	if cfg == nil || !cfg.Gateway.Enabled {
		return nil, nil
	}
	specs := make([]*ExternalChannelSpec, 0, 2)
	if cfg.Gateway.Telegram.Enabled {
		spec, err := NewTelegramChannelSpec(runtime)
		if err != nil {
			return nil, err
		}
		specs = append(specs, spec)
	}
	if cfg.Gateway.Webhook.Enabled {
		spec, err := NewWebhookChannelSpec(runtime)
		if err != nil {
			return nil, err
		}
		specs = append(specs, spec)
	}
	return specs, nil
}
