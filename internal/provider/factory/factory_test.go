package factory

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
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
			APIKeyEnv: config.StringList{"TEST_API_KEY"},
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
			APIKeyEnv: config.StringList{"MISSING_PROVIDER_KEY"},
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
			APIKeyEnv: config.StringList{"ANTHROPIC_API_KEY"},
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

func TestNewRouterRegistersResponses(t *testing.T) {
	type requestInfo struct {
		path string
		auth string
		body map[string]any
	}
	recorded := make(chan requestInfo, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		recorded <- requestInfo{path: r.URL.Path, auth: r.Header.Get("Authorization"), body: body}
		_, _ = io.WriteString(w, `{
			"id":"resp_1","object":"response","status":"completed","model":"gpt-test",
			"output":[{"type":"message","id":"msg_1","role":"assistant",
				"content":[{"type":"output_text","text":"ok"}]}],
			"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}
		}`)
	}))
	defer server.Close()

	cfg := testConfig("responses/gpt-test", map[string]config.ProviderConfig{
		"responses": {
			Type:      "openai_responses",
			BaseURL:   server.URL + "/v1",
			APIKeyEnv: config.StringList{"OPENAI_API_KEY"},
		},
	})
	router, err := NewRouter(cfg, func(name string) string {
		if name == "OPENAI_API_KEY" {
			return "responses-key"
		}
		return ""
	})
	if err != nil {
		t.Fatalf("NewRouter() error = %v", err)
	}
	if names := router.Providers(); len(names) != 1 || names[0] != "responses" {
		t.Fatalf("providers = %v, want [responses]", names)
	}
	target, err := router.Resolve("responses/gpt-test")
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
	info := <-recorded
	if info.path != "/v1/responses" {
		t.Errorf("path = %q, want /v1/responses", info.path)
	}
	if info.auth != "Bearer responses-key" {
		t.Errorf("Authorization = %q", info.auth)
	}
	if info.body["model"] != "gpt-test" {
		t.Errorf("model = %v", info.body["model"])
	}
	if info.body["store"] != false {
		t.Errorf("store = %v, want false", info.body["store"])
	}
	if info.body["stream"] != true {
		t.Errorf("stream = %v, want true (the endpoint chose JSON)", info.body["stream"])
	}
}

func TestNewRouterResponsesCredentialPoolRotates(t *testing.T) {
	var (
		mu    sync.Mutex
		auths []string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		mu.Lock()
		auths = append(auths, auth)
		mu.Unlock()
		if auth == "Bearer bad-key" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"code":"invalid_api_key","message":"bad key"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"status":"completed","model":"gpt-test","output":[
			{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}`)
	}))
	defer server.Close()

	cfg := testConfig("", map[string]config.ProviderConfig{
		"responses": {
			Type:    "openai_responses",
			BaseURL: server.URL + "/v1",
			APIKeys: []string{"bad-key", "good-key"},
		},
	})
	router, err := NewRouter(cfg, nil)
	if err != nil {
		t.Fatalf("NewRouter() error = %v", err)
	}
	target, err := router.Resolve("responses/gpt-test")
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
	mu.Lock()
	defer mu.Unlock()
	if len(auths) != 2 || auths[0] != "Bearer bad-key" || auths[1] != "Bearer good-key" {
		t.Fatalf("auth sequence = %v, want both keys in order", auths)
	}
}

func TestNewRouterFallbacksAndAuxiliary(t *testing.T) {
	cfg := testConfig("local/primary", map[string]config.ProviderConfig{
		"local":  {Type: "openai_chat", BaseURL: "http://127.0.0.1:1/v1"},
		"backup": {Type: "openai_responses", BaseURL: "http://127.0.0.1:1/v1"},
	})
	cfg.Model.Fallbacks = []string{"backup/gpt-test"}
	cfg.Auxiliary = map[string]config.AuxModelConfig{
		"compression": {Provider: "backup", Model: "gpt-test", Fallbacks: []string{"local/compressor"}},
	}
	router, err := NewRouter(cfg, nil)
	if err != nil {
		t.Fatalf("NewRouter() error = %v", err)
	}
	if got := router.Fallbacks(); len(got) != 1 || got[0] != "backup/gpt-test" {
		t.Errorf("fallbacks = %v", got)
	}
	target, err := AuxiliaryTarget(router, cfg.Auxiliary["compression"])
	if err != nil {
		t.Fatalf("AuxiliaryTarget() error = %v", err)
	}
	if target == nil || target.ProviderName != "backup" || target.Model != "gpt-test" {
		t.Errorf("auxiliary target = %#v", target)
	}
}

func TestNewRouterAppliesModelMetadata(t *testing.T) {
	cfg := testConfig("local/claude-opus-5-5", map[string]config.ProviderConfig{
		"local": {Type: "openai_chat", BaseURL: "http://127.0.0.1:1/v1"},
	})
	cfg.Model.Metadata = map[string]config.ModelMetadata{
		"claude-opus-5-5": {ContextWindow: 250000, MaxOutputTokens: 32000},
	}
	router, err := NewRouter(cfg, nil)
	if err != nil {
		t.Fatalf("NewRouter() error = %v", err)
	}
	target, err := router.Resolve("local/claude-opus-5-5")
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if target.Info.ContextWindow != 250000 || target.Info.MaxOutputTokens != 32000 ||
		target.Info.Source != "config" || !target.Info.Known {
		t.Fatalf("metadata = %#v", target.Info)
	}

	cfg.Model.Metadata = map[string]config.ModelMetadata{
		"local/claude-opus-5-5": {MaxOutputTokens: 2000000},
	}
	if _, err := NewRouter(cfg, nil); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("NewRouter(invalid metadata) = %v, want invalid input", err)
	}
}

func TestNewRouterRetriesProviderRequests(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`)
	}))
	defer server.Close()

	cfg := testConfig("local/test-model", map[string]config.ProviderConfig{
		"local": {
			Type:    "openai_chat",
			BaseURL: server.URL + "/v1",
			Retry: config.ProviderRetryConfig{
				MaxAttempts:      2,
				InitialBackoffMS: 1,
				MaxBackoffMS:     2,
			},
		},
	})
	router, err := NewRouter(cfg, nil)
	if err != nil {
		t.Fatalf("NewRouter() error = %v", err)
	}
	target, err := router.Resolve("local/test-model")
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	stream, err := target.Provider.Stream(context.Background(), provider.Request{
		Model:     target.Model,
		MaxTokens: 10,
		Messages:  []model.Message{model.UserMessage("hi")},
	})
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}
	response, err := provider.Collect(context.Background(), stream)
	if err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	if response.Message.Text() != "ok" || calls.Load() != 2 {
		t.Fatalf("response = %q calls = %d", response.Message.Text(), calls.Load())
	}
}

func TestNewRouterRejectsInvalidFallbacks(t *testing.T) {
	cfg := testConfig("local/primary", map[string]config.ProviderConfig{
		"local": {Type: "openai_chat", BaseURL: "http://127.0.0.1:1/v1"},
	})
	cfg.Model.Fallbacks = []string{"", "local/primary"}
	if _, err := NewRouter(cfg, nil); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("NewRouter() = %v, want invalid input", err)
	}
	cfg.Model.Fallbacks = []string{"local/primary"}
	cfg.Auxiliary = map[string]config.AuxModelConfig{"compression": {Model: "local/missing"}}
	// A valid default plus a resolvable auxiliary target must not fail; the
	// auxiliary name is still routed through the local provider.
	if _, err := NewRouter(cfg, nil); err != nil {
		t.Fatalf("NewRouter() error = %v", err)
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
