package provider

import (
	"context"
	"errors"
	"sync"
	"testing"

	"shelton/internal/model"
)

type stubProvider struct {
	name string
}

func (s *stubProvider) Name() string { return s.name }

func (s *stubProvider) Stream(context.Context, Request) (<-chan Event, error) {
	return nil, errors.New("stub provider does not stream")
}

func newTestRouter(t *testing.T, names ...string) *Router {
	t.Helper()
	router := NewRouter()
	for _, name := range names {
		if err := router.Register(name, &stubProvider{name: name}); err != nil {
			t.Fatalf("register %q: %v", name, err)
		}
	}
	return router
}

func TestRouterFirstProviderIsDefault(t *testing.T) {
	router := newTestRouter(t, "alpha", "beta")
	if got := router.DefaultProvider(); got != "alpha" {
		t.Fatalf("default provider = %q, want alpha", got)
	}
	if err := router.SetDefaultProvider("beta"); err != nil {
		t.Fatalf("set default: %v", err)
	}
	if got := router.DefaultProvider(); got != "beta" {
		t.Fatalf("default provider = %q, want beta", got)
	}
	if err := router.SetDefaultProvider("missing"); !model.IsCode(err, model.CodeNotFound) {
		t.Fatalf("set missing default = %v, want not found", err)
	}
}

func TestRouterResolve(t *testing.T) {
	router := newTestRouter(t, "alpha", "beta")
	tests := []struct {
		name         string
		spec         string
		wantProvider string
		wantModel    string
		wantCode     model.ErrorCode
	}{
		{name: "bare model", spec: "some-model", wantProvider: "alpha", wantModel: "some-model"},
		{name: "provider prefix", spec: "beta/model-x", wantProvider: "beta", wantModel: "model-x"},
		{name: "provider prefix with slashes", spec: "beta/org/model-x", wantProvider: "beta", wantModel: "org/model-x"},
		{name: "unknown prefix stays in model id", spec: "google/gemini-2.5-flash", wantProvider: "alpha", wantModel: "google/gemini-2.5-flash"},
		{name: "empty spec", spec: "  ", wantCode: model.CodeInvalidInput},
		{name: "missing model", spec: "alpha/", wantCode: model.CodeInvalidInput},
		{name: "leading slash", spec: "/model", wantCode: model.CodeInvalidInput},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			target, err := router.Resolve(test.spec)
			if test.wantCode != "" {
				if !model.IsCode(err, test.wantCode) {
					t.Fatalf("Resolve(%q) = %v, want code %s", test.spec, err, test.wantCode)
				}
				return
			}
			if err != nil {
				t.Fatalf("Resolve(%q) error = %v", test.spec, err)
			}
			if target.ProviderName != test.wantProvider {
				t.Errorf("provider = %q, want %q", target.ProviderName, test.wantProvider)
			}
			if target.Model != test.wantModel {
				t.Errorf("model = %q, want %q", target.Model, test.wantModel)
			}
			if target.Provider == nil {
				t.Error("target provider is nil")
			}
			if target.Info.Provider != test.wantProvider {
				t.Errorf("info provider = %q, want %q", target.Info.Provider, test.wantProvider)
			}
		})
	}
}

func TestRouterAliases(t *testing.T) {
	router := newTestRouter(t, "alpha", "beta")
	if err := router.RegisterAlias("fast", "beta/gpt-4o-mini"); err != nil {
		t.Fatalf("register alias: %v", err)
	}
	if err := router.RegisterAlias("quick", "fast"); err != nil {
		t.Fatalf("register chained alias: %v", err)
	}

	target, err := router.Resolve("quick")
	if err != nil {
		t.Fatalf("resolve alias: %v", err)
	}
	if target.ProviderName != "beta" || target.Model != "gpt-4o-mini" {
		t.Errorf("alias target = %s/%s, want beta/gpt-4o-mini", target.ProviderName, target.Model)
	}
	if !target.Info.Known || target.Info.ContextWindow != 128000 {
		t.Errorf("alias model info = %#v, want known 128000 context", target.Info)
	}

	if err := router.RegisterAlias("bad target", "x"); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("invalid alias = %v, want invalid input", err)
	}
	if err := router.RegisterAlias("empty", " "); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("empty target alias = %v, want invalid input", err)
	}
	if err := router.RegisterAlias("self", "self"); !model.IsCode(err, model.CodeConflict) {
		t.Errorf("self alias = %v, want conflict", err)
	}
	if err := router.RegisterAlias("fast", "beta/x"); !model.IsCode(err, model.CodeConflict) {
		t.Errorf("duplicate alias = %v, want conflict", err)
	}
	if err := router.RegisterAlias("beta", "alpha/x"); !model.IsCode(err, model.CodeConflict) {
		t.Errorf("alias colliding with provider = %v, want conflict", err)
	}
}

func TestRouterAliasCycle(t *testing.T) {
	router := newTestRouter(t, "alpha")
	if err := router.RegisterAlias("a", "b"); err != nil {
		t.Fatalf("register a: %v", err)
	}
	if err := router.RegisterAlias("b", "a"); err != nil {
		t.Fatalf("register b: %v", err)
	}
	if _, err := router.Resolve("a"); !model.IsCode(err, model.CodeConflict) {
		t.Fatalf("cycle resolve = %v, want conflict", err)
	}
}

func TestRouterAliasChainLimit(t *testing.T) {
	router := newTestRouter(t, "alpha")
	for i := 0; i < 9; i++ {
		alias := "a" + string(rune('0'+i))
		target := "a" + string(rune('1'+i))
		if err := router.RegisterAlias(alias, target); err != nil {
			t.Fatalf("register %s: %v", alias, err)
		}
	}
	if _, err := router.Resolve("a0"); !model.IsCode(err, model.CodeConflict) {
		t.Fatalf("long chain resolve = %v, want conflict", err)
	}
}

func TestRouterModelMetadata(t *testing.T) {
	router := newTestRouter(t, "alpha")

	builtin, err := router.Resolve("gpt-4o")
	if err != nil {
		t.Fatalf("resolve builtin: %v", err)
	}
	if !builtin.Info.Known || builtin.Info.ContextWindow != 128000 {
		t.Errorf("builtin info = %#v, want known 128000 context", builtin.Info)
	}

	unknown, err := router.Resolve("never-heard-of-it")
	if err != nil {
		t.Fatalf("resolve unknown: %v", err)
	}
	if unknown.Info.Known {
		t.Error("unknown model should not be marked known")
	}
	if unknown.Info.ContextWindow != DefaultContextWindow {
		t.Errorf("unknown context = %d, want %d", unknown.Info.ContextWindow, DefaultContextWindow)
	}

	if err := router.RegisterModel(ModelInfo{
		Provider:        "alpha",
		ID:              "special",
		ContextWindow:   4096,
		MaxOutputTokens: 1024,
	}); err != nil {
		t.Fatalf("register model: %v", err)
	}
	special, err := router.Resolve("alpha/special")
	if err != nil {
		t.Fatalf("resolve special: %v", err)
	}
	if special.Info.ContextWindow != 4096 || !special.Info.Known {
		t.Errorf("provider-specific info = %#v, want 4096 known", special.Info)
	}
	bare, err := router.Resolve("special")
	if err != nil {
		t.Fatalf("resolve bare special: %v", err)
	}
	if bare.Info.ContextWindow != 4096 {
		t.Errorf("bare special context = %d, want 4096", bare.Info.ContextWindow)
	}

	if err := router.RegisterModel(ModelInfo{ID: "gpt-4o", ContextWindow: 9000, MaxOutputTokens: 1000}); err != nil {
		t.Fatalf("override builtin: %v", err)
	}
	overridden, err := router.Resolve("gpt-4o")
	if err != nil {
		t.Fatalf("resolve overridden: %v", err)
	}
	if overridden.Info.ContextWindow != 9000 {
		t.Errorf("overridden context = %d, want 9000", overridden.Info.ContextWindow)
	}

	if err := router.RegisterModel(ModelInfo{ID: "bad", ContextWindow: 0}); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("invalid model registration = %v, want invalid input", err)
	}
}

func TestRouterModelMetadataOverrides(t *testing.T) {
	router := newTestRouter(t, "alpha", "beta")
	if err := router.SetModelOverride("gpt-4o", ModelOverride{
		ContextWindow:   200000,
		MaxOutputTokens: 64000,
	}); err != nil {
		t.Fatalf("set metadata: %v", err)
	}
	target, err := router.Resolve("gpt-4o")
	if err != nil {
		t.Fatalf("resolve metadata: %v", err)
	}
	if target.ProviderName != "alpha" || target.Info.ContextWindow != 200000 ||
		target.Info.MaxOutputTokens != 64000 || !target.Info.Known || target.Info.Source != "config" {
		t.Fatalf("metadata target = %#v", target)
	}

	other, err := router.Resolve("beta/gpt-4o")
	if err != nil {
		t.Fatalf("resolve other provider: %v", err)
	}
	if other.Info.ContextWindow != 128000 || other.Info.Source != "builtin" {
		t.Fatalf("provider-specific metadata leaked: %#v", other.Info)
	}

	disabled := false
	if err := router.SetModelOverride("never-heard-of-it", ModelOverride{
		ContextWindow:   1000000,
		MaxOutputTokens: 128000,
		SupportsVision:  &disabled,
	}); err != nil {
		t.Fatalf("set unknown metadata: %v", err)
	}
	unknown, err := router.Resolve("never-heard-of-it")
	if err != nil {
		t.Fatalf("resolve unknown metadata: %v", err)
	}
	if !unknown.Info.Known || unknown.Info.Source != "config" ||
		unknown.Info.ContextWindow != 1000000 || unknown.Info.SupportsVision {
		t.Fatalf("unknown metadata = %#v", unknown.Info)
	}

	if err := router.RegisterAlias("fast", "gpt-4o"); err != nil {
		t.Fatalf("register alias: %v", err)
	}
	alias, err := router.Resolve("fast")
	if err != nil {
		t.Fatalf("resolve alias: %v", err)
	}
	if alias.Info.ContextWindow != 200000 || alias.Info.Source != "config" {
		t.Fatalf("alias metadata = %#v", alias.Info)
	}

	if err := router.SetModelOverride("", ModelOverride{ContextWindow: 1}); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("empty spec override = %v, want invalid input", err)
	}
	if err := router.SetModelOverride("gpt-4o", ModelOverride{}); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("empty override = %v, want invalid input", err)
	}
	if err := router.SetModelOverride("deepseek-chat", ModelOverride{MaxOutputTokens: 100000}); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("oversized output override = %v, want invalid input", err)
	}

	// Replacing an override validates against the base catalog, not the
	// previous override. A partial replacement must not inherit old fields.
	if err := router.SetModelOverride("gpt-4o", ModelOverride{MaxOutputTokens: 32000}); err != nil {
		t.Fatalf("replace metadata: %v", err)
	}
	replaced, err := router.Resolve("gpt-4o")
	if err != nil {
		t.Fatalf("resolve replaced metadata: %v", err)
	}
	if replaced.Info.ContextWindow != 128000 || replaced.Info.MaxOutputTokens != 32000 {
		t.Fatalf("replaced metadata = %#v, want base window and new output", replaced.Info)
	}
}

func TestRouterRegisterValidation(t *testing.T) {
	router := NewRouter()
	if err := router.Register("alpha", &stubProvider{name: "alpha"}); err != nil {
		t.Fatalf("register alpha: %v", err)
	}
	if err := router.Register("alpha", &stubProvider{name: "alpha"}); !model.IsCode(err, model.CodeConflict) {
		t.Errorf("duplicate provider = %v, want conflict", err)
	}
	if err := router.Register("bad name", &stubProvider{name: "bad"}); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("invalid provider name = %v, want invalid input", err)
	}
	if err := router.Register("nil", nil); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("nil provider = %v, want invalid input", err)
	}
	if err := router.RegisterAlias("alias", "alpha/x"); err != nil {
		t.Fatalf("register alias: %v", err)
	}
	if err := router.Register("alias", &stubProvider{name: "alias"}); !model.IsCode(err, model.CodeConflict) {
		t.Errorf("provider colliding with alias = %v, want conflict", err)
	}
}

func TestRouterUnavailableProvider(t *testing.T) {
	router := newTestRouter(t, "alpha")
	if err := router.RegisterUnavailable("future", "not implemented"); err != nil {
		t.Fatalf("register unavailable: %v", err)
	}
	if _, err := router.Resolve("future/model"); !model.IsCode(err, model.CodeUnavailable) {
		t.Fatalf("resolve unavailable = %v, want unavailable", err)
	}
	if err := router.RegisterUnavailable("future", "again"); !model.IsCode(err, model.CodeConflict) {
		t.Errorf("duplicate unavailable = %v, want conflict", err)
	}
	if err := router.Register("future", &stubProvider{name: "future"}); !model.IsCode(err, model.CodeConflict) {
		t.Errorf("register reserved provider = %v, want conflict", err)
	}
	if err := router.RegisterAlias("future", "alpha/x"); !model.IsCode(err, model.CodeConflict) {
		t.Errorf("alias over unavailable = %v, want conflict", err)
	}
	if err := router.RegisterAlias("old", "future/model"); err != nil {
		t.Fatalf("alias to unavailable: %v", err)
	}
	if _, err := router.Resolve("old"); !model.IsCode(err, model.CodeUnavailable) {
		t.Errorf("alias resolving to unavailable = %v, want unavailable", err)
	}
}

func TestRouterNoProviders(t *testing.T) {
	router := NewRouter()
	if _, err := router.Resolve("model"); !model.IsCode(err, model.CodeUnavailable) {
		t.Fatalf("resolve without providers = %v, want unavailable", err)
	}
}

func TestRouterProvidersSorted(t *testing.T) {
	router := newTestRouter(t, "zeta", "alpha", "middle")
	names := router.Providers()
	want := []string{"alpha", "middle", "zeta"}
	if len(names) != len(want) {
		t.Fatalf("providers = %v, want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("providers = %v, want %v", names, want)
		}
	}
}

func TestRouterConcurrentResolve(t *testing.T) {
	router := newTestRouter(t, "alpha", "beta")
	if err := router.RegisterAlias("fast", "beta/model"); err != nil {
		t.Fatalf("register alias: %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				if _, err := router.Resolve("fast"); err != nil {
					t.Errorf("concurrent resolve: %v", err)
					return
				}
				if _, err := router.Resolve("alpha/model"); err != nil {
					t.Errorf("concurrent resolve: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func TestRouterSetFallbacksAndResolveChain(t *testing.T) {
	primary := errorProvider("primary", retryableProviderError())
	backupOne := successProvider("backup-one", "one")
	backupTwo := successProvider("backup-two", "two")
	router := NewRouter()
	for name, p := range map[string]Provider{
		"primary":    primary,
		"backup-one": backupOne,
		"backup-two": backupTwo,
	} {
		if err := router.Register(name, p); err != nil {
			t.Fatalf("register %q: %v", name, err)
		}
	}
	if err := router.SetFallbacks([]string{"backup-one/model-one"}); err != nil {
		t.Fatalf("SetFallbacks() error = %v", err)
	}
	if got := router.Fallbacks(); len(got) != 1 || got[0] != "backup-one/model-one" {
		t.Errorf("Fallbacks() = %v", got)
	}

	target, err := router.Resolve("primary/model-primary")
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	events, err := target.Provider.Stream(context.Background(), testRequest())
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}
	response, err := Collect(context.Background(), events)
	if err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	if response.ProviderName != "backup-one" || response.Message.Text() != "one" {
		t.Errorf("served by %q with %q", response.ProviderName, response.Message.Text())
	}

	// ResolveChain uses an independent chain instead of the router-wide one.
	chainTarget, err := router.ResolveChain("primary/model-primary", []string{"backup-two/model-two"})
	if err != nil {
		t.Fatalf("ResolveChain() error = %v", err)
	}
	events, err = chainTarget.Provider.Stream(context.Background(), testRequest())
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}
	response, err = Collect(context.Background(), events)
	if err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	if response.ProviderName != "backup-two" {
		t.Errorf("chain served by %q, want backup-two", response.ProviderName)
	}
	if backupOne.Calls() != 1 || backupTwo.Calls() != 1 {
		t.Errorf("backup calls = %d/%d, want 1/1", backupOne.Calls(), backupTwo.Calls())
	}
}

func TestRouterSetFallbacksValidation(t *testing.T) {
	router := newTestRouter(t, "alpha", "beta")
	if err := router.SetFallbacks([]string{"", "beta/model"}); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("empty spec = %v, want invalid input", err)
	}
	if err := router.SetFallbacks([]string{"beta/model", "beta/model"}); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("duplicate spec = %v, want invalid input", err)
	}
	if err := router.SetFallbacks([]string{"/model"}); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("leading slash = %v, want invalid input", err)
	}
	if got := router.Fallbacks(); len(got) != 0 {
		t.Errorf("Fallbacks() = %v after rejected configuration", got)
	}
}

func TestRouterFallbacksCopy(t *testing.T) {
	router := newTestRouter(t, "alpha", "beta")
	if err := router.SetFallbacks([]string{"beta/model"}); err != nil {
		t.Fatalf("SetFallbacks() error = %v", err)
	}
	got := router.Fallbacks()
	got[0] = "mutated"
	if router.Fallbacks()[0] != "beta/model" {
		t.Error("Fallbacks() returned a shared slice")
	}
}
