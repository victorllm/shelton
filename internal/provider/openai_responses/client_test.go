package openairesponses

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"shelton/internal/model"
	"shelton/internal/provider"
)

func TestResponsesEndpoint(t *testing.T) {
	cases := map[string]string{
		"https://api.openai.com/v1":              "https://api.openai.com/v1/responses",
		"https://proxy.example.com":              "https://proxy.example.com/v1/responses",
		"https://proxy.example.com/":             "https://proxy.example.com/v1/responses",
		"https://proxy.example.com/openai/v1/":   "https://proxy.example.com/openai/v1/responses",
		"https://proxy.example.com/v1/responses": "https://proxy.example.com/v1/responses",
	}
	for input, want := range cases {
		base, err := normalizeBaseURL(input)
		if err != nil {
			t.Fatalf("normalizeBaseURL(%q) error = %v", input, err)
		}
		if got := responsesEndpoint(base); got != want {
			t.Errorf("responsesEndpoint(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestNewValidation(t *testing.T) {
	cases := []struct {
		name    string
		options Options
	}{
		{name: "invalid scheme", options: Options{BaseURL: "ftp://example.com"}},
		{name: "missing host", options: Options{BaseURL: "https://"}},
		{name: "userinfo", options: Options{BaseURL: "https://user:pass@example.com"}},
		{name: "query", options: Options{BaseURL: "https://example.com/v1?x=1"}},
		{name: "fragment", options: Options{BaseURL: "https://example.com/v1#frag"}},
		{name: "negative timeout", options: Options{Timeout: -1}},
		{name: "negative max bytes", options: Options{MaxResponseBytes: -1}},
		{name: "key whitespace", options: Options{APIKey: " key"}},
		{name: "key newline", options: Options{APIKey: "key\nother"}},
		{name: "bad name", options: Options{Name: "bad name"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := New(tc.options); !model.IsCode(err, model.CodeInvalidInput) {
				t.Fatalf("New() = %v, want invalid input", err)
			}
		})
	}
}

func TestClientStringHidesAPIKey(t *testing.T) {
	client, err := New(Options{Name: "openai", BaseURL: "https://example.com/v1", APIKey: "super-secret-key"})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	for _, text := range []string{client.String(), client.GoString(), client.Endpoint()} {
		if strings.Contains(text, "super-secret-key") {
			t.Fatalf("client representation leaked the API key: %q", text)
		}
	}
}

func TestHTTPErrorSanitizesAPIKey(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":{"code":"invalid_api_key","message":"bad key super-secret-key"}}`)
	}))
	defer server.Close()
	client, err := New(Options{BaseURL: server.URL, APIKey: "super-secret-key"})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	_, err = client.Stream(context.Background(), provider.Request{
		Model:    "gpt-test",
		Messages: []model.Message{model.UserMessage("hi")},
	})
	if err == nil {
		t.Fatal("Stream() succeeded, want error")
	}
	if strings.Contains(err.Error(), "super-secret-key") {
		t.Fatalf("error leaked the API key: %v", err)
	}
	if !model.IsCode(err, model.CodeUnauthorized) {
		t.Errorf("code = %q, want unauthorized", model.CodeOf(err))
	}
}

func TestStreamRequiresContext(t *testing.T) {
	client := newTestClient(t)
	//lint:ignore SA1012 the nil-context guard is the behavior under test
	if _, err := client.Stream(nil, provider.Request{}); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("Stream(nil) = %v, want invalid input", err)
	}
}

func TestStreamCanceledContext(t *testing.T) {
	client := newTestClient(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := client.Stream(ctx, provider.Request{
		Model:    "gpt-test",
		Messages: []model.Message{model.UserMessage("hi")},
	})
	if !model.IsCode(err, model.CodeCanceled) {
		t.Fatalf("Stream(canceled) = %v, want canceled", err)
	}
}
