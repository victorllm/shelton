// Package factory builds a provider router from Shelton configuration. It is
// the single place where provider adapters are registered from config; other
// packages must not construct adapters from environment variables directly.
package factory

import (
	"fmt"
	"sort"
	"strings"

	"shelton/internal/config"
	"shelton/internal/model"
	"shelton/internal/provider"
	"shelton/internal/provider/anthropic"
	"shelton/internal/provider/openai_chat"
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
		switch strings.TrimSpace(providerConfig.Type) {
		case "openai_chat":
			apiKey, err := resolveAPIKey(name, providerConfig, lookupEnv)
			if err != nil {
				return nil, err
			}
			client, err := openaichat.New(openaichatOptions(name, providerConfig, apiKey))
			if err != nil {
				return nil, wrapProviderError(name, err)
			}
			if err := router.Register(name, client); err != nil {
				return nil, err
			}
		case "anthropic_messages":
			apiKey, err := resolveAPIKey(name, providerConfig, lookupEnv)
			if err != nil {
				return nil, err
			}
			client, err := anthropic.New(anthropic.Options{
				Name:     name,
				BaseURL:  providerConfig.BaseURL,
				APIKey:   apiKey,
				CacheTTL: providerConfig.CacheTTL,
			})
			if err != nil {
				return nil, wrapProviderError(name, err)
			}
			if err := router.Register(name, client); err != nil {
				return nil, err
			}
		case "openai_responses":
			reason := fmt.Sprintf("provider type %q is not implemented in this build", providerConfig.Type)
			if err := router.RegisterUnavailable(name, reason); err != nil {
				return nil, err
			}
		default:
			return nil, model.NewError(model.CodeInvalidInput, "factory.provider",
				fmt.Sprintf("provider %q has unsupported type %q", name, providerConfig.Type))
		}
	}

	if len(router.Providers()) == 0 {
		return nil, model.NewError(model.CodeUnavailable, "factory.router",
			"no supported provider is configured; openai_chat or anthropic_messages is required in this build")
	}
	if err := applyDefaultModel(router, cfg.Model.Default); err != nil {
		return nil, err
	}
	if err := applyPricing(router, cfg.Model.Pricing); err != nil {
		return nil, err
	}
	return router, nil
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
		Name:    name,
		BaseURL: cfg.BaseURL,
		APIKey:  apiKey,
	}
}

// resolveAPIKey prefers api_key_env. A configured env name that is missing is
// an error because it usually indicates a typo or an incomplete .env file.
// Literal api_key values are supported for local endpoints and tests.
func resolveAPIKey(name string, cfg config.ProviderConfig, lookupEnv func(string) string) (string, error) {
	envName := strings.TrimSpace(cfg.APIKeyEnv)
	if envName == "" {
		return cfg.APIKey, nil
	}
	if lookupEnv == nil {
		return "", model.NewError(model.CodeInvalidInput, "factory.api_key",
			fmt.Sprintf("provider %q: no environment lookup is available for %s", name, envName))
	}
	value := lookupEnv(envName)
	if strings.TrimSpace(value) == "" {
		return "", model.NewError(model.CodeInvalidInput, "factory.api_key",
			fmt.Sprintf("provider %q: environment variable %s is not set", name, envName))
	}
	return value, nil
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
