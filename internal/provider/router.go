package provider

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	"shelton/internal/model"
)

// maxAliasHops bounds alias-chain resolution so a cycle cannot hang a turn.
const maxAliasHops = 8

// Router resolves model specs to providers and model metadata.
//
// A spec is either "provider/model", a bare model id routed to the default
// provider, or an alias registered with RegisterAlias. Model ids that contain
// slashes are supported through the default provider; an explicit provider
// prefix always wins when the first segment names a registered provider.
type Router struct {
	mu              sync.RWMutex
	providers       map[string]Provider
	unavailable     map[string]string
	aliases         map[string]string
	models          map[string]ModelInfo
	pricing         map[string]Pricing
	defaultProvider string
}

// Target is a fully resolved model invocation target.
type Target struct {
	Provider     Provider
	ProviderName string
	Model        string
	Info         ModelInfo
}

// NewRouter returns an empty router preloaded with the built-in model catalog.
// The first provider registered becomes the default until SetDefaultProvider
// is called.
func NewRouter() *Router {
	return &Router{
		providers:   make(map[string]Provider),
		unavailable: make(map[string]string),
		aliases:     make(map[string]string),
		models:      BuiltinModels(),
		pricing:     make(map[string]Pricing),
	}
}

// Register adds a provider under name. Names are stable configuration keys and
// must not contain "/" or whitespace. Duplicate names and collisions with
// aliases are rejected.
func (r *Router) Register(name string, p Provider) error {
	if err := validateName("provider", name); err != nil {
		return err
	}
	if p == nil {
		return model.NewError(model.CodeInvalidInput, "router.register", "provider is nil")
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.providers[name]; exists {
		return model.NewError(model.CodeConflict, "router.register",
			fmt.Sprintf("provider %q is already registered", name))
	}
	if _, exists := r.aliases[name]; exists {
		return model.NewError(model.CodeConflict, "router.register",
			fmt.Sprintf("provider name %q is already an alias", name))
	}
	if _, exists := r.unavailable[name]; exists {
		return model.NewError(model.CodeConflict, "router.register",
			fmt.Sprintf("provider name %q is already reserved as unavailable", name))
	}
	r.providers[name] = p
	if r.defaultProvider == "" {
		r.defaultProvider = name
	}
	return nil
}

// RegisterUnavailable reserves a configured provider name whose implementation
// is not available in this build. Resolving an explicit "name/model" spec then
// fails clearly instead of routing the spec to the default provider.
func (r *Router) RegisterUnavailable(name, reason string) error {
	if err := validateName("provider", name); err != nil {
		return err
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "provider implementation is not available"
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.providers[name]; exists {
		return model.NewError(model.CodeConflict, "router.unavailable",
			fmt.Sprintf("provider %q is already registered", name))
	}
	if _, exists := r.aliases[name]; exists {
		return model.NewError(model.CodeConflict, "router.unavailable",
			fmt.Sprintf("provider name %q is already an alias", name))
	}
	if _, exists := r.unavailable[name]; exists {
		return model.NewError(model.CodeConflict, "router.unavailable",
			fmt.Sprintf("provider %q is already reserved as unavailable", name))
	}
	r.unavailable[name] = reason
	return nil
}

// RegisterAlias maps a bare alias to another model spec. Targets may be bare
// model ids, "provider/model" specs or other aliases.
func (r *Router) RegisterAlias(alias, target string) error {
	if err := validateName("alias", alias); err != nil {
		return err
	}
	target = strings.TrimSpace(target)
	if target == "" {
		return model.NewError(model.CodeInvalidInput, "router.alias",
			fmt.Sprintf("alias %q has an empty target", alias))
	}
	if target == alias {
		return model.NewError(model.CodeConflict, "router.alias",
			fmt.Sprintf("alias %q points to itself", alias))
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.providers[alias]; exists {
		return model.NewError(model.CodeConflict, "router.alias",
			fmt.Sprintf("alias %q collides with a provider name", alias))
	}
	if _, exists := r.unavailable[alias]; exists {
		return model.NewError(model.CodeConflict, "router.alias",
			fmt.Sprintf("alias %q collides with a provider name", alias))
	}
	if _, exists := r.aliases[alias]; exists {
		return model.NewError(model.CodeConflict, "router.alias",
			fmt.Sprintf("alias %q is already registered", alias))
	}
	r.aliases[alias] = target
	return nil
}

// RegisterModel adds or overrides model metadata. Provider-specific entries
// take precedence over bare ids; registering an entry marks it Known.
func (r *Router) RegisterModel(info ModelInfo) error {
	if err := info.Validate(); err != nil {
		return err
	}
	info.Known = true
	key := info.ID
	if info.Provider != "" {
		key = info.Provider + "/" + info.ID
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	r.models[key] = info
	return nil
}

// SetPricing attaches a per-million-token price table to the concrete
// provider/model target that modelSpec resolves to. It must be called after
// the provider and any alias are registered.
func (r *Router) SetPricing(modelSpec string, pricing Pricing) error {
	spec := strings.TrimSpace(modelSpec)
	if spec == "" {
		return model.NewError(model.CodeInvalidInput, "router.pricing", "model spec is empty")
	}
	if err := pricing.Validate(); err != nil {
		return err
	}
	target, err := r.Resolve(spec)
	if err != nil {
		return model.WrapErrorf(model.CodeInvalidInput, "router.pricing", err,
			"model spec %q", spec)
	}
	key := target.ProviderName + "/" + target.Model
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pricing[key] = pricing
	return nil
}

// SetDefaultProvider selects the provider for bare model ids. The provider must
// already be registered.
func (r *Router) SetDefaultProvider(name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.providers[name]; !exists {
		return model.NewError(model.CodeNotFound, "router.default",
			fmt.Sprintf("provider %q is not registered", name))
	}
	r.defaultProvider = name
	return nil
}

// DefaultProvider returns the provider name used for bare model ids, or an
// empty string when no provider is registered.
func (r *Router) DefaultProvider() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.defaultProvider
}

// Providers returns registered provider names in sorted order.
func (r *Router) Providers() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.providers))
	for name := range r.providers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Resolve maps a model spec to a provider and metadata. Unknown model ids are
// allowed and receive conservative metadata; unknown provider prefixes are
// treated as part of a bare model id routed to the default provider.
func (r *Router) Resolve(modelSpec string) (Target, error) {
	spec := strings.TrimSpace(modelSpec)
	if spec == "" {
		return Target{}, model.NewError(model.CodeInvalidInput, "router.resolve", "model is empty")
	}

	r.mu.RLock()
	defer r.mu.RUnlock()
	if len(r.providers) == 0 && len(r.unavailable) == 0 {
		return Target{}, model.NewError(model.CodeUnavailable, "router.resolve", "no provider is registered")
	}

	seen := make(map[string]bool, maxAliasHops)
	for depth := 0; depth < maxAliasHops; depth++ {
		if seen[spec] {
			return Target{}, model.NewError(model.CodeConflict, "router.resolve",
				fmt.Sprintf("alias cycle detected at %q", spec))
		}
		seen[spec] = true

		providerName, modelID, explicit, err := r.splitProvider(spec)
		if err != nil {
			return Target{}, err
		}
		if explicit {
			return r.target(providerName, modelID), nil
		}
		target, ok := r.aliases[spec]
		if !ok {
			if r.defaultProvider == "" {
				return Target{}, model.NewError(model.CodeUnavailable, "router.resolve", "no provider is registered")
			}
			return r.target(r.defaultProvider, spec), nil
		}
		spec = strings.TrimSpace(target)
		if spec == "" {
			return Target{}, model.NewError(model.CodeConflict, "router.resolve", "alias chain reaches an empty target")
		}
	}

	return Target{}, model.NewError(model.CodeConflict, "router.resolve",
		fmt.Sprintf("alias chain exceeds %d hops", maxAliasHops))
}

// splitProvider returns the provider name and model id when spec begins with a
// registered provider name. explicit=false means the caller should try aliases
// and then the default provider.
func (r *Router) splitProvider(spec string) (providerName, modelID string, explicit bool, err error) {
	idx := strings.Index(spec, "/")
	if idx < 0 {
		return "", "", false, nil
	}
	if idx == 0 {
		return "", "", false, model.NewError(model.CodeInvalidInput, "router.resolve",
			fmt.Sprintf("model spec %q starts with \"/\"", spec))
	}
	name := spec[:idx]
	if _, ok := r.providers[name]; !ok {
		if reason, unavailable := r.unavailable[name]; unavailable {
			return "", "", false, model.NewError(model.CodeUnavailable, "router.resolve",
				fmt.Sprintf("provider %q is unavailable: %s", name, reason))
		}
		return "", "", false, nil
	}
	modelID = strings.TrimSpace(spec[idx+1:])
	if modelID == "" {
		return "", "", false, model.NewError(model.CodeInvalidInput, "router.resolve",
			fmt.Sprintf("provider %q has an empty model id", name))
	}
	return name, modelID, true, nil
}

// target builds a Target for a resolved provider/model pair. The caller must
// hold at least a read lock.
func (r *Router) target(providerName, modelID string) Target {
	return Target{
		Provider:     r.providers[providerName],
		ProviderName: providerName,
		Model:        modelID,
		Info:         r.modelInfo(providerName, modelID),
	}
}

// modelInfo prefers a provider-specific catalog entry, then a bare entry, then
// conservative defaults. The caller must hold at least a read lock.
func (r *Router) modelInfo(providerName, modelID string) ModelInfo {
	info, ok := r.models[providerName+"/"+modelID]
	if !ok {
		if catalog, found := r.models[modelID]; found {
			info = catalog
			info.Provider = providerName
			ok = true
		}
	}
	if !ok {
		info = ConservativeModelInfo(modelID)
		info.Provider = providerName
	}
	if pricing, priced := r.pricing[providerName+"/"+modelID]; priced {
		value := pricing
		info.Pricing = &value
	}
	return info
}

// validateName rejects names that would make model specs ambiguous or produce
// surprising configuration keys.
func validateName(kind, name string) error {
	if strings.TrimSpace(name) == "" {
		return model.NewError(model.CodeInvalidInput, "validate_name", kind+" name is empty")
	}
	if name != strings.TrimSpace(name) {
		return model.NewError(model.CodeInvalidInput, "validate_name",
			fmt.Sprintf("%s name %q has surrounding whitespace", kind, name))
	}
	if strings.ContainsAny(name, "/ \t\r\n") {
		return model.NewError(model.CodeInvalidInput, "validate_name",
			fmt.Sprintf("%s name %q contains an invalid character", kind, name))
	}
	return nil
}
