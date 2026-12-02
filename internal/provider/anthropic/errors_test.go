package anthropic

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"shelton/internal/model"
)

func TestHTTPErrorClassification(t *testing.T) {
	tests := []struct {
		name      string
		status    int
		body      string
		code      model.ErrorCode
		retryable bool
	}{
		{
			name:   "unauthorized",
			status: http.StatusUnauthorized,
			body:   `{"type":"error","error":{"type":"authentication_error","message":"invalid key"}}`,
			code:   model.CodeUnauthorized,
		},
		{
			name:   "forbidden",
			status: http.StatusForbidden,
			body:   `{"type":"error","error":{"type":"permission_error","message":"no access"}}`,
			code:   model.CodeForbidden,
		},
		{
			name:   "not found",
			status: http.StatusNotFound,
			body:   `{"type":"error","error":{"type":"not_found_error","message":"missing"}}`,
			code:   model.CodeNotFound,
		},
		{
			name:      "rate limited",
			status:    http.StatusTooManyRequests,
			body:      `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`,
			code:      model.CodeRateLimited,
			retryable: true,
		},
		{
			name:      "request timeout",
			status:    http.StatusRequestTimeout,
			body:      `{"type":"error","error":{"type":"timeout_error","message":"timeout"}}`,
			code:      model.CodeTimeout,
			retryable: true,
		},
		{
			name:      "server error",
			status:    http.StatusBadGateway,
			body:      `upstream unavailable`,
			code:      model.CodeProvider,
			retryable: true,
		},
		{
			name:   "request too large",
			status: http.StatusRequestEntityTooLarge,
			body:   `{"type":"error","error":{"type":"request_too_large","message":"too big"}}`,
			code:   model.CodeContextOverflow,
		},
		{
			name:   "context overflow marker",
			status: http.StatusBadRequest,
			body:   `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 210000 tokens > 200000 maximum"}}`,
			code:   model.CodeContextOverflow,
		},
		{
			name:   "invalid request",
			status: http.StatusBadRequest,
			body:   `{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens is required"}}`,
			code:   model.CodeProvider,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(test.status)
				_, _ = w.Write([]byte(test.body))
			}))
			defer server.Close()

			client, err := New(Options{BaseURL: server.URL, APIKey: testAPIKey})
			if err != nil {
				t.Fatalf("New() error = %v", err)
			}
			_, err = client.Stream(context.Background(), minimalRequest())
			if err == nil {
				t.Fatal("Stream() error = nil, want HTTP error")
			}
			typed, ok := err.(*model.Error)
			if !ok {
				t.Fatalf("error type = %T, want *model.Error (err = %v)", err, err)
			}
			if typed.Code != test.code {
				t.Errorf("error code = %q, want %q", typed.Code, test.code)
			}
			if typed.Retryable != test.retryable {
				t.Errorf("retryable = %v, want %v", typed.Retryable, test.retryable)
			}
		})
	}
}

func TestHTTPErrorDoesNotEchoAPIKey(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"authentication_error","message":"bad key ` + testAPIKey + `"}}`))
	}))
	defer server.Close()

	client, err := New(Options{BaseURL: server.URL, APIKey: testAPIKey})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	_, err = client.Stream(context.Background(), minimalRequest())
	if err == nil {
		t.Fatal("Stream() error = nil")
	}
	if strings.Contains(err.Error(), testAPIKey) {
		t.Fatalf("error leaked the API key: %v", err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) { return f(request) }

func TestTransportErrorClassification(t *testing.T) {
	client, err := New(Options{
		BaseURL: "https://example.invalid",
		APIKey:  testAPIKey,
		HTTPClient: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("connection reset")
		})},
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	_, err = client.Stream(context.Background(), minimalRequest())
	if err == nil {
		t.Fatal("Stream() error = nil")
	}
	typed, ok := err.(*model.Error)
	if !ok {
		t.Fatalf("error type = %T", err)
	}
	if typed.Code != model.CodeUnavailable || !typed.Retryable {
		t.Errorf("error = %#v, want unavailable retryable", typed)
	}
}

func TestStreamNilAndCanceledContext(t *testing.T) {
	client, err := New(Options{APIKey: testAPIKey})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	if _, err := client.Stream(nil, minimalRequest()); err == nil {
		t.Fatal("Stream(nil) error = nil")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := client.Stream(ctx, minimalRequest()); err == nil {
		t.Fatal("Stream(canceled) error = nil")
	}
}

func TestReadResponseBodyLimit(t *testing.T) {
	if _, err := readResponseBody(strings.NewReader("12345"), 4); err == nil {
		t.Fatal("readResponseBody() error = nil, want size error")
	}
	data, err := readResponseBody(strings.NewReader("1234"), 4)
	if err != nil || string(data) != "1234" {
		t.Fatalf("readResponseBody() = %q, %v", data, err)
	}
}
