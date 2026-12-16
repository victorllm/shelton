package localapi_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"shelton/internal/localapi"

	"shelton/internal/localapi/localapitest"
)

type fakeMetricsProvider struct{ body string }

func (f fakeMetricsProvider) Metrics(context.Context) string { return f.body }

func TestMetricsEndpointAuthFormatAndMethods(t *testing.T) {
	const body = "# HELP shelton_build_info Build and version information; always 1.\n" +
		"# TYPE shelton_build_info gauge\n" +
		"shelton_build_info{version=\"test\",commit=\"abc\"} 1\n"
	server, err := localapitest.NewLegacyServer(localapi.Options{
		Runtime: newFakeRuntime(),
		Token:   "secret-token",
		Metrics: fakeMetricsProvider{body: body},
	})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()

	response, err := http.Get(httpServer.URL + "/local/metrics")
	if err != nil {
		t.Fatalf("unauthenticated GET: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", response.StatusCode)
	}

	request, err := http.NewRequest(http.MethodGet, httpServer.URL+"/local/metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer secret-token")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("authenticated GET: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", response.StatusCode)
	}
	if got := response.Header.Get("Content-Type"); got != "text/plain; version=0.0.4; charset=utf-8" {
		t.Fatalf("Content-Type = %q", got)
	}
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != body {
		t.Fatalf("body = %q, want %q", data, body)
	}

	post, err := http.NewRequest(http.MethodPost, httpServer.URL+"/local/metrics",
		strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	post.Header.Set("Authorization", "Bearer secret-token")
	response, err = http.DefaultClient.Do(post)
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST status = %d, want 405", response.StatusCode)
	}
}

func TestMetricsEndpointMissingProviderIsNotFound(t *testing.T) {
	server, err := localapitest.NewLegacyServer(localapi.Options{
		Runtime: newFakeRuntime(),
		Token:   "secret-token",
	})
	if err != nil {
		t.Fatalf("NewServer() error = %v", err)
	}
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()

	request, err := http.NewRequest(http.MethodGet, httpServer.URL+"/local/metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer secret-token")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", response.StatusCode)
	}
}
