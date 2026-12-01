package provider

import (
	"context"
	"strings"
	"testing"
	"time"

	"shelton/internal/model"
)

func unauthorizedError() error {
	return &model.Error{Code: model.CodeUnauthorized, Op: "test", Message: "invalid key"}
}

func TestCredentialPoolRotatesOnCredentialFailure(t *testing.T) {
	bad := errorProvider("bad", unauthorizedError())
	good := successProvider("good", "ok")
	now := time.Unix(1000, 0)
	pool, err := NewCredentialPool("pool", []Provider{bad, good}, CredentialPoolOptions{
		Cooldown: time.Minute,
		Now:      func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewCredentialPool() error = %v", err)
	}
	events, err := pool.Stream(context.Background(), testRequest())
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}
	response, err := Collect(context.Background(), events)
	if err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	if response.Message.Text() != "ok" {
		t.Errorf("text = %q", response.Message.Text())
	}
	stats := pool.CredentialStats()
	if len(stats) != 2 {
		t.Fatalf("stats = %#v", stats)
	}
	if stats[0].Failures != 1 || !stats[0].CoolingDown || stats[0].LastFailedAt.IsZero() {
		t.Errorf("failed slot stats = %#v", stats[0])
	}
	if stats[1].Failures != 0 || stats[1].CoolingDown {
		t.Errorf("healthy slot stats = %#v", stats[1])
	}

	// The cooling key is skipped on the next request.
	events, err = pool.Stream(context.Background(), testRequest())
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}
	if _, err := Collect(context.Background(), events); err != nil {
		t.Fatalf("Collect() error = %v", err)
	}
	if bad.Calls() != 1 {
		t.Errorf("failed key calls = %d, want 1 while cooling", bad.Calls())
	}
	if good.Calls() != 2 {
		t.Errorf("healthy key calls = %d, want 2", good.Calls())
	}
}

func TestCredentialPoolRotationCodes(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "unauthorized", err: &model.Error{Code: model.CodeUnauthorized}},
		{name: "forbidden", err: &model.Error{Code: model.CodeForbidden}},
		{name: "rate limited", err: &model.Error{Code: model.CodeRateLimited, Retryable: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := errorProvider("first", tc.err)
			second := successProvider("second", "ok")
			pool, err := NewCredentialPool("pool", []Provider{first, second}, CredentialPoolOptions{})
			if err != nil {
				t.Fatalf("NewCredentialPool() error = %v", err)
			}
			events, err := pool.Stream(context.Background(), testRequest())
			if err != nil {
				t.Fatalf("Stream() error = %v", err)
			}
			if _, err := Collect(context.Background(), events); err != nil {
				t.Fatalf("Collect() error = %v", err)
			}
			if second.Calls() != 1 {
				t.Errorf("second key calls = %d, want 1", second.Calls())
			}
		})
	}
}

func TestCredentialPoolDoesNotRotateOnServerError(t *testing.T) {
	first := errorProvider("first", retryableProviderError())
	second := successProvider("second", "ok")
	pool, err := NewCredentialPool("pool", []Provider{first, second}, CredentialPoolOptions{})
	if err != nil {
		t.Fatalf("NewCredentialPool() error = %v", err)
	}
	if _, err := pool.Stream(context.Background(), testRequest()); !model.IsCode(err, model.CodeProvider) {
		t.Fatalf("Stream() error = %v, want provider error", err)
	}
	if second.Calls() != 0 {
		t.Errorf("second key calls = %d, want 0", second.Calls())
	}
}

func TestCredentialPoolCooldownAndRecovery(t *testing.T) {
	bad := errorProvider("bad", unauthorizedError())
	now := time.Unix(2000, 0)
	pool, err := NewCredentialPool("pool", []Provider{bad}, CredentialPoolOptions{
		Cooldown: time.Minute,
		Now:      func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewCredentialPool() error = %v", err)
	}
	if _, err := pool.Stream(context.Background(), testRequest()); !model.IsCode(err, model.CodeUnauthorized) {
		t.Fatalf("first Stream() error = %v, want unauthorized", err)
	}
	if _, err := pool.Stream(context.Background(), testRequest()); !model.IsCode(err, model.CodeUnavailable) {
		t.Fatalf("cooling Stream() error = %v, want unavailable", err)
	}
	if bad.Calls() != 1 {
		t.Errorf("calls while cooling = %d, want 1", bad.Calls())
	}
	now = now.Add(2 * time.Minute)
	if stats := pool.CredentialStats(); stats[0].CoolingDown {
		t.Errorf("slot still cooling after the cooldown: %#v", stats[0])
	}
	if _, err := pool.Stream(context.Background(), testRequest()); !model.IsCode(err, model.CodeUnauthorized) {
		t.Fatalf("recovered Stream() error = %v, want unauthorized", err)
	}
	if bad.Calls() != 2 {
		t.Errorf("calls after cooldown = %d, want 2", bad.Calls())
	}
}

func TestCredentialPoolRoundRobin(t *testing.T) {
	clients := []Provider{
		successProvider("a", "a"),
		successProvider("b", "b"),
		successProvider("c", "c"),
	}
	pool, err := NewCredentialPool("pool", clients, CredentialPoolOptions{})
	if err != nil {
		t.Fatalf("NewCredentialPool() error = %v", err)
	}
	for i := 0; i < 6; i++ {
		events, err := pool.Stream(context.Background(), testRequest())
		if err != nil {
			t.Fatalf("Stream() error = %v", err)
		}
		if _, err := Collect(context.Background(), events); err != nil {
			t.Fatalf("Collect() error = %v", err)
		}
	}
	for i, client := range clients {
		if got := client.(*scriptProvider).Calls(); got != 2 {
			t.Errorf("client %d calls = %d, want 2", i, got)
		}
	}
}

func TestCredentialPoolStringHidesKeys(t *testing.T) {
	pool, err := NewCredentialPool("openai",
		[]Provider{successProvider("first-key", "a"), successProvider("second-key", "b")},
		CredentialPoolOptions{})
	if err != nil {
		t.Fatalf("NewCredentialPool() error = %v", err)
	}
	concrete := pool.(*credentialPool)
	for _, text := range []string{concrete.String(), concrete.GoString()} {
		if strings.Contains(text, "first-key") || strings.Contains(text, "second-key") {
			t.Fatalf("pool representation leaked a credential: %q", text)
		}
	}
	if pool.Name() != "openai" {
		t.Errorf("name = %q", pool.Name())
	}
}

func TestNewCredentialPoolValidation(t *testing.T) {
	if _, err := NewCredentialPool("pool", nil, CredentialPoolOptions{}); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("no clients = %v, want invalid input", err)
	}
	if _, err := NewCredentialPool("pool", []Provider{nil}, CredentialPoolOptions{}); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("nil client = %v, want invalid input", err)
	}
}

func TestCredentialPoolContextGuards(t *testing.T) {
	pool, err := NewCredentialPool("pool", []Provider{successProvider("a", "a")}, CredentialPoolOptions{})
	if err != nil {
		t.Fatalf("NewCredentialPool() error = %v", err)
	}
	if _, err := pool.Stream(nil, testRequest()); !model.IsCode(err, model.CodeInvalidInput) {
		t.Errorf("nil context = %v, want invalid input", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := pool.Stream(ctx, testRequest()); !model.IsCode(err, model.CodeCanceled) {
		t.Errorf("canceled context = %v, want canceled", err)
	}
}
