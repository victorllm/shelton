package factory

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"shelton/internal/config"
	"shelton/internal/model"
	"shelton/internal/provider"
)

func testConfig(defaultModel string, providers map[string]config.ProviderConfig) *config.Config {
	return &config.Config{
		Model:     config.ModelConfig{Default: defaultModel},
		Providers: providers,
	}
}

func TestNewRouterOpenAIChat(t *testing.T) {
	recorded := make(chan http.Header, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("path = %q", r.URL.Path)
		}
		recorded <- r.Header.Clone()
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`)
	}))
	defer server.Close()

	cfg := testConfig("local/gpt-test", map[string]config.ProviderConfig{
		"local": {
			Type:      "openai_chat",
			BaseURL:   server.URL + "/v1",
			APIKeyEnv: "TEST_API_KEY",
		},
	})
	router, err := NewRouter(cfg, func(name string) string {
		if name == "TEST_API_KEY" {
			return "secret-key-value"
		}
		return ""
	})
	if err != nil {
		t.Fatalf("NewRouter() error = %v", err)
	}
	if router.DefaultProvider() != "local" {
		t.Errorf("default provider = %q, want local", router.DefaultProvider())
	}

	target, err := router.Resolve("local/gpt-test")
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	events, err := target.Provider.Stream(context.Background(), provider.Request{
		Model:    target.Model,
		Messages: []model.Message{model.UserMessage("hi")},
	})
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}
	response, err := provider.Collect(context.Background(), events)
	if err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	if response.Message.Text() != "ok" {
		t.Errorf("response = %q", response.Message.Text())
	}
	header := <-recorded
	if header.Get("Authorization") != "Bearer secret-key-value" {
		t.Errorf("Authorization header = %q", header.Get("Authorization"))
	}
}

func TestNewRouterLiteralAPIKey(t *testing.T) {
	recorded := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recorded <- r.Header.Get("Authorization")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`)
	}))
	defer server.Close()

	cfg := testConfig("", map[string]config.ProviderConfig{
		"local": {
			Type:    "openai_chat",
			BaseURL: server.URL,
			APIKey:  "literal-key",
		},
	})
	router, err := NewRouter(cfg, nil)
	if err != nil {
		t.Fatalf("NewRouter() error = %v", err)
	}
	target, err := router.Resolve("some-model")
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	events, err := target.Provider.Stream(context.Background(), provider.Request{
		Model:    target.Model,
		Messages: []model.Message{model.UserMessage("hi")},
	})
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}
	if _, err := provider.Collect(context.Background(), events); err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	if auth := <-recorded; auth != "Bearer literal-key" {
		t.Errorf("Authorization = %q", auth)
	}
}

func TestNewRouterMissingAPIKeyEnv(t *testing.T) {
	cfg := testConfig("", map[string]config.ProviderConfig{
		"local": {
			Type:      "openai_chat",
			BaseURL:   "http://127.0.0.1:1/v1",
			APIKeyEnv: "MISSING_PROVIDER_KEY",
		},
	})
	_, err := NewRouter(cfg, func(string) string { return "" })
	if !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("NewRouter() = %v, want invalid input", err)
	}
	if !strings.Contains(err.Error(), "MISSING_PROVIDER_KEY") {
		t.Errorf("error = %v, want env name", err)
	}

	if _, err := NewRouter(cfg, nil); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("NewRouter(nil lookup) = %v, want invalid input", err)
	}
}

func TestNewRouterRegistersAnthropic(t *testing.T) {
	cfg := testConfig("anthropic/claude-sonnet-5-5", map[string]config.ProviderConfig{
		"anthropic": {
			Type:      "anthropic_messages",
			BaseURL:   "https://api.anthropic.com",
			APIKeyEnv: "ANTHROPIC_API_KEY",
			CacheTTL:  "1h",
		},
	})
	router, err := NewRouter(cfg, func(name string) string {
		if name != "ANTHROPIC_API_KEY" {
			t.Errorf("lookup env = %q, want ANTHROPIC_API_KEY", name)
		}
		return "sk-ant-test"
	})
	if err != nil {
		t.Fatalf("NewRouter() error = %v", err)
	}
	if names := router.Providers(); len(names) != 1 || names[0] != "anthropic" {
		t.Errorf("providers = %v, want [anthropic]", names)
	}
	resolved, err := router.Resolve("anthropic/claude-sonnet-5-5")
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if resolved.Provider.Name() != "anthropic" || resolved.Model != "claude-sonnet-5-5" {
		t.Errorf("resolved = %#v", resolved)
	}
}

func TestNewRouterRejectsInvalidAnthropicCacheTTL(t *testing.T) {
	cfg := testConfig("anthropic/claude", map[string]config.ProviderConfig{
		"anthropic": {Type: "anthropic_messages", CacheTTL: "2h"},
	})
	if _, err := NewRouter(cfg, nil); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("NewRouter() = %v, want invalid input", err)
	}
}

func TestNewRouterSkipsUnimplementedProviders(t *testing.T) {
	cfg := testConfig("local/model", map[string]config.ProviderConfig{
		"local": {
			Type:    "openai_chat",
			BaseURL: "http://127.0.0.1:1/v1",
		},
		"responses": {
			Type:      "openai_responses",
			APIKeyEnv: "OPENAI_API_KEY",
		},
	})
	router, err := NewRouter(cfg, func(string) string { return "unused" })
	if err != nil {
		t.Fatalf("NewRouter() error = %v", err)
	}
	if names := router.Providers(); len(names) != 1 || names[0] != "local" {
		t.Errorf("providers = %v, want [local]", names)
	}
	if _, err := router.Resolve("responses/model"); !model.IsCode(err, model.CodeUnavailable) {
		t.Fatalf("resolve unimplemented provider = %v, want unavailable", err)
	}
}

func TestNewRouterRequiresSupportedProvider(t *testing.T) {
	cfg := testConfig("", map[string]config.ProviderConfig{
		"responses": {Type: "openai_responses"},
	})
	_, err := NewRouter(cfg, nil)
	if !model.IsCode(err, model.CodeUnavailable) {
		t.Fatalf("NewRouter() = %v, want unavailable", err)
	}
}

func TestNewRouterRejectsDefaultOnUnavailableProvider(t *testing.T) {
	cfg := testConfig("responses/model", map[string]config.ProviderConfig{
		"local":     {Type: "openai_chat", BaseURL: "http://127.0.0.1:1/v1"},
		"responses": {Type: "openai_responses"},
	})
	_, err := NewRouter(cfg, nil)
	if !model.IsCode(err, model.CodeUnavailable) {
		t.Fatalf("NewRouter() = %v, want unavailable", err)
	}
}

func TestNewRouterValidation(t *testing.T) {
	if _, err := NewRouter(nil, nil); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("nil config = %v, want invalid input", err)
	}
	if _, err := NewRouter(testConfig("", nil), nil); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("no providers = %v, want invalid input", err)
	}
	unknown := testConfig("", map[string]config.ProviderConfig{
		"weird": {Type: "carrier_pigeon"},
	})
	if _, err := NewRouter(unknown, nil); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("unknown type = %v, want invalid input", err)
	}
	badURL := testConfig("", map[string]config.ProviderConfig{
		"local": {Type: "openai_chat", BaseURL: "ftp://example.com"},
	})
	if _, err := NewRouter(badURL, nil); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("bad base URL = %v, want invalid input", err)
	}
}

func TestNewRouterDeterministicDefaultProvider(t *testing.T) {
	cfg := testConfig("", map[string]config.ProviderConfig{
		"zeta":  {Type: "openai_chat", BaseURL: "http://127.0.0.1:1/v1"},
		"alpha": {Type: "openai_chat", BaseURL: "http://127.0.0.1:1/v1"},
	})
	router, err := NewRouter(cfg, nil)
	if err != nil {
		t.Fatalf("NewRouter() error = %v", err)
	}
	if router.DefaultProvider() != "alpha" {
		t.Errorf("default provider = %q, want alpha", router.DefaultProvider())
	}
}
