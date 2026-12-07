// Package factory builds a provider router from Shelton configuration. It is
// the single place where provider adapters are registered from config; other
// packages must not construct adapters from environment variables directly.
package factory

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"shelton/internal/config"
	"shelton/internal/model"
	"shelton/internal/provider"
	"shelton/internal/provider/anthropic"
	"shelton/internal/provider/openai_chat"
	"shelton/internal/provider/openai_responses"
)

// NewRouter registers every configured provider whose type is implemented in
// this build. Known-but-unimplemented provider types are reserved so resolving
// them fails clearly instead of falling through to the default provider.
//
// lookupEnv is supplied by the caller (usually config.Result.Env) so this
// package never reads process environment or logs secrets.
func NewRouter(cfg *config.Config, lookupEnv func(string) string) (*provider.Router, error) {
	if cfg == nil {
		return nil, model.NewError(model.CodeInvalidInput, "factory.router", "config is nil")
	}
	if len(cfg.Providers) == 0 {
		return nil, model.NewError(model.CodeInvalidInput, "factory.router", "no providers are configured")
	}

	names := make([]string, 0, len(cfg.Providers))
	for name := range cfg.Providers {
		names = append(names, name)
	}
	sort.Strings(names)

	router := provider.NewRouter()
	for _, name := range names {
		providerConfig := cfg.Providers[name]
		keys, err := resolveAPIKeys(name, providerConfig, lookupEnv)
		if err != nil {
			return nil, err
		}
		switch strings.TrimSpace(providerConfig.Type) {
		case "openai_chat":
			clients := make([]provider.Provider, 0, len(keys))
			for _, apiKey := range keys {
				client, err := openaichat.New(openaichatOptions(name, providerConfig, apiKey))
				if err != nil {
					return nil, wrapProviderError(name, err)
				}
				clients = append(clients, client)
			}
			registered, err := wrapCredentials(name, clients)
			if err != nil {
				return nil, wrapProviderError(name, err)
			}
			if err := registerProvider(router, name, registered, providerConfig); err != nil {
				return nil, err
			}
		case "anthropic_messages":
			clients := make([]provider.Provider, 0, len(keys))
			for _, apiKey := range keys {
				client, err := anthropic.New(anthropic.Options{
					Name:              name,
					BaseURL:           providerConfig.BaseURL,
					APIKey:            apiKey,
					CacheTTL:          providerConfig.CacheTTL,
					Timeout:           providerTimeout(providerConfig),
					StreamIdleTimeout: providerStreamIdleTimeout(providerConfig),
				})
				if err != nil {
					return nil, wrapProviderError(name, err)
				}
				clients = append(clients, client)
			}
			registered, err := wrapCredentials(name, clients)
			if err != nil {
				return nil, wrapProviderError(name, err)
			}
			if err := registerProvider(router, name, registered, providerConfig); err != nil {
				return nil, err
			}
		case "openai_responses":
			clients := make([]provider.Provider, 0, len(keys))
			for _, apiKey := range keys {
				client, err := openairesponses.New(openairesponses.Options{
					Name:              name,
					BaseURL:           providerConfig.BaseURL,
					APIKey:            apiKey,
					Timeout:           providerTimeout(providerConfig),
					StreamIdleTimeout: providerStreamIdleTimeout(providerConfig),
				})
				if err != nil {
					return nil, wrapProviderError(name, err)
				}
				clients = append(clients, client)
			}
			registered, err := wrapCredentials(name, clients)
			if err != nil {
				return nil, wrapProviderError(name, err)
			}
			if err := registerProvider(router, name, registered, providerConfig); err != nil {
				return nil, err
			}
		default:
			return nil, model.NewError(model.CodeInvalidInput, "factory.provider",
				fmt.Sprintf("provider %q has unsupported type %q", name, providerConfig.Type))
		}
	}

	if len(router.Providers()) == 0 {
		return nil, model.NewError(model.CodeUnavailable, "factory.router",
			"no supported provider is configured; openai_chat, openai_responses or anthropic_messages is required in this build")
	}
	if err := applyDefaultModel(router, cfg.Model.Default); err != nil {
		return nil, err
	}
	if err := applyModelMetadata(router, cfg.Model.Metadata); err != nil {
		return nil, err
	}
	if err := applyPricing(router, cfg.Model.Pricing); err != nil {
		return nil, err
	}
	if err := router.SetFallbacks(cfg.Model.Fallbacks); err != nil {
		return nil, model.WrapError(model.CodeInvalidInput, "factory.fallbacks", err)
	}
	if err := applyAuxiliary(router, cfg.Auxiliary); err != nil {
		return nil, err
	}
	return router, nil
}

// MetadataRouter builds a router with inert providers so callers can resolve
// model specs and metadata without credentials or network clients. It is for
// diagnostics and does not implement streaming.
func MetadataRouter(cfg *config.Config) (*provider.Router, error) {
	if cfg == nil {
		return nil, model.NewError(model.CodeInvalidInput, "factory.metadata", "config is nil")
	}
	router := provider.NewRouter()
	names := make([]string, 0, len(cfg.Providers))
	for name := range cfg.Providers {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if err := router.Register(name, metadataProvider{name: name}); err != nil {
			return nil, err
		}
	}
	if err := applyDefaultModel(router, cfg.Model.Default); err != nil {
		return nil, err
	}
	if err := applyModelMetadata(router, cfg.Model.Metadata); err != nil {
		return nil, err
	}
	if err := applyPricing(router, cfg.Model.Pricing); err != nil {
		return nil, err
	}
	return router, nil
}

type metadataProvider struct{ name string }

func (p metadataProvider) Name() string { return p.name }

func (metadataProvider) Stream(context.Context, provider.Request) (<-chan provider.Event, error) {
	return nil, model.NewError(model.CodeUnavailable, "factory.metadata",
		"metadata-only provider does not stream")
}

// applyModelMetadata resolves each configured spec after providers, aliases
// and the default provider are registered, then stores a partial override on
// the concrete provider/model target.
func applyModelMetadata(router *provider.Router, metadata map[string]config.ModelMetadata) error {
	specs := make([]string, 0, len(metadata))
	for spec := range metadata {
		specs = append(specs, spec)
	}
	sort.Strings(specs)
	for _, spec := range specs {
		value := metadata[spec]
		override := provider.ModelOverride{
			ContextWindow:     value.ContextWindow,
			MaxOutputTokens:   value.MaxOutputTokens,
			SupportsTools:     value.SupportsTools,
			SupportsVision:    value.SupportsVision,
			SupportsReasoning: value.SupportsReasoning,
			SupportsStreaming: value.SupportsStreaming,
		}
		if err := router.SetModelOverride(spec, override); err != nil {
			return model.WrapErrorf(model.CodeInvalidInput, "factory.metadata", err,
				"model.metadata[%s]", spec)
		}
	}
	return nil
}

// applyPricing resolves each configured spec after providers and aliases are
// registered, then attaches the price table to the concrete target.
func applyPricing(router *provider.Router, pricing map[string]config.ModelPricing) error {
	specs := make([]string, 0, len(pricing))
	for spec := range pricing {
		specs = append(specs, spec)
	}
	sort.Strings(specs)
	for _, spec := range specs {
		value := pricing[spec]
		if err := router.SetPricing(spec, provider.Pricing{
			InputPerMillion:      value.InputPerMillion,
			OutputPerMillion:     value.OutputPerMillion,
			CacheReadPerMillion:  value.CacheReadPerMillion,
			CacheWritePerMillion: value.CacheWritePerMillion,
		}); err != nil {
			return model.WrapErrorf(model.CodeInvalidInput, "factory.pricing", err,
				"model.pricing[%s]", spec)
		}
	}
	return nil
}

func openaichatOptions(name string, cfg config.ProviderConfig, apiKey string) openaichat.Options {
	return openaichat.Options{
		Name:              name,
		BaseURL:           cfg.BaseURL,
		APIKey:            apiKey,
		Timeout:           providerTimeout(cfg),
		StreamIdleTimeout: providerStreamIdleTimeout(cfg),
	}
}

func providerTimeout(cfg config.ProviderConfig) time.Duration {
	if cfg.TimeoutSeconds <= 0 {
		return 0
	}
	return time.Duration(cfg.TimeoutSeconds) * time.Second
}

func providerStreamIdleTimeout(cfg config.ProviderConfig) time.Duration {
	if cfg.StreamIdleTimeoutSeconds <= 0 {
		return 0
	}
	return time.Duration(cfg.StreamIdleTimeoutSeconds) * time.Second
}

func registerProvider(router *provider.Router, name string, inner provider.Provider, cfg config.ProviderConfig) error {
	wrapped, err := provider.NewRetryProvider(inner, provider.RetryOptions{
		MaxAttempts:    cfg.Retry.MaxAttempts,
		InitialBackoff: time.Duration(cfg.Retry.InitialBackoffMS) * time.Millisecond,
		MaxBackoff:     time.Duration(cfg.Retry.MaxBackoffMS) * time.Millisecond,
	})
	if err != nil {
		return wrapProviderError(name, err)
	}
	if err := router.Register(name, wrapped); err != nil {
		return err
	}
	return nil
}

// resolveAPIKeys collects every configured credential in order: environment
// names first, then literal api_key/keys. A configured env name that is
// missing is an error because it usually indicates a typo or an incomplete
// .env file. Duplicate values are collapsed so the pool never rotates between
// identical keys.
func resolveAPIKeys(name string, cfg config.ProviderConfig, lookupEnv func(string) string) ([]string, error) {
	keys := make([]string, 0, len(cfg.APIKeyEnv)+len(cfg.APIKeys)+1)
	for _, envName := range cfg.APIKeyEnv {
		envName = strings.TrimSpace(envName)
		if envName == "" {
			continue
		}
		if lookupEnv == nil {
			return nil, model.NewError(model.CodeInvalidInput, "factory.api_key",
				fmt.Sprintf("provider %q: no environment lookup is available for %s", name, envName))
		}
		value := lookupEnv(envName)
		if strings.TrimSpace(value) == "" {
			return nil, model.NewError(model.CodeInvalidInput, "factory.api_key",
				fmt.Sprintf("provider %q: environment variable %s is not set", name, envName))
		}
		keys = append(keys, value)
	}
	if cfg.APIKey != "" {
		keys = append(keys, cfg.APIKey)
	}
	keys = append(keys, cfg.APIKeys...)

	deduped := make([]string, 0, len(keys))
	seen := make(map[string]bool, len(keys))
	for _, key := range keys {
		if seen[key] {
			continue
		}
		seen[key] = true
		deduped = append(deduped, key)
	}
	if len(deduped) == 0 {
		// Unauthenticated local endpoints are valid.
		return []string{""}, nil
	}
	return deduped, nil
}

// wrapCredentials returns the single client directly and wraps multiple keys
// in a credential pool.
func wrapCredentials(name string, clients []provider.Provider) (provider.Provider, error) {
	if len(clients) == 1 {
		return clients[0], nil
	}
	return provider.NewCredentialPool(name, clients, provider.CredentialPoolOptions{})
}

// AuxiliarySpec converts an auxiliary configuration into a router model spec.
// ok is false when the task inherits the primary model.
func AuxiliarySpec(aux config.AuxModelConfig) (string, bool) {
	model := strings.TrimSpace(aux.Model)
	if model == "" {
		return "", false
	}
	providerName := strings.TrimSpace(aux.Provider)
	if providerName != "" && !strings.HasPrefix(model, providerName+"/") {
		model = providerName + "/" + model
	}
	return model, true
}

// AuxiliaryTarget resolves one auxiliary task. A task with no model inherits
// the primary target (nil, nil). The auxiliary fallback chain is independent
// from model.fallbacks.
func AuxiliaryTarget(router *provider.Router, aux config.AuxModelConfig) (*provider.Target, error) {
	spec, ok := AuxiliarySpec(aux)
	if !ok {
		return nil, nil
	}
	target, err := router.ResolveChain(spec, aux.Fallbacks)
	if err != nil {
		return nil, err
	}
	return &target, nil
}

func applyAuxiliary(router *provider.Router, auxiliary map[string]config.AuxModelConfig) error {
	for _, name := range sortedAuxiliaryKeys(auxiliary) {
		if _, err := AuxiliaryTarget(router, auxiliary[name]); err != nil {
			code := model.CodeOf(err)
			if code == "" || code == model.CodeUnknown {
				code = model.CodeInvalidInput
			}
			return model.WrapErrorf(code, "factory.auxiliary", err,
				"auxiliary.%s does not resolve", name)
		}
	}
	return nil
}

func sortedAuxiliaryKeys(auxiliary map[string]config.AuxModelConfig) []string {
	names := make([]string, 0, len(auxiliary))
	for name := range auxiliary {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// applyDefaultModel selects the default provider from a "provider/model" spec
// and verifies that model.default resolves. An empty default is left to config
// warnings; chat commands fail later with a clear message.
func applyDefaultModel(router *provider.Router, defaultModel string) error {
	spec := strings.TrimSpace(defaultModel)
	if spec == "" {
		return nil
	}
	if index := strings.Index(spec, "/"); index > 0 {
		if err := router.SetDefaultProvider(spec[:index]); err != nil && !model.IsCode(err, model.CodeNotFound) {
			return wrapProviderError(spec[:index], err)
		}
	}
	if _, err := router.Resolve(spec); err != nil {
		code := model.CodeOf(err)
		if code == "" || code == model.CodeUnknown {
			code = model.CodeInvalidInput
		}
		return model.WrapErrorf(code, "factory.default_model", err,
			"model.default %q does not resolve", spec)
	}
	return nil
}

func wrapProviderError(name string, err error) error {
	code := model.CodeOf(err)
	if code == "" || code == model.CodeUnknown {
		code = model.CodeInvalidInput
	}
	return model.WrapErrorf(code, "factory.provider", err, "provider %q", name)
}
