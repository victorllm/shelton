package provider

import (
	"context"
	"fmt"
	"sync"
	"time"

	"shelton/internal/model"
)

// DefaultCredentialCooldown is how long a key is skipped after an
// authentication or rate-limit failure.
const DefaultCredentialCooldown = 60 * time.Second

// CredentialPoolOptions configures key rotation. Zero values select the
// package defaults.
type CredentialPoolOptions struct {
	Cooldown time.Duration
	// Now overrides the clock for tests.
	Now func() time.Time
}

// CredentialStat is a credential-free view of one pool slot.
type CredentialStat struct {
	Index         int
	CoolingDown   bool
	CooldownUntil time.Time
	Failures      int
	LastFailedAt  time.Time
}

// CredentialPool is a provider that rotates between API keys.
type CredentialPool interface {
	Provider
	CredentialStats() []CredentialStat
}

// credentialPool rotates between clients built with different API keys. It
// retries the next key only when the failure is credential-related
// (401/403/429) and the previous attempt produced no stream. Key material is
// never stored in errors, stats or String output.
type credentialPool struct {
	name     string
	clients  []Provider
	cooldown time.Duration
	now      func() time.Time

	mu     sync.Mutex
	cursor int
	states []credentialState
}

type credentialState struct {
	cooldownUntil time.Time
	lastFailedAt  time.Time
	failures      int
}

// NewCredentialPool returns a Provider that spreads requests across clients in
// least-recently-failed order, falling back to round-robin. A single client is
// allowed; callers may skip the wrapper for that case.
func NewCredentialPool(name string, clients []Provider, options CredentialPoolOptions) (CredentialPool, error) {
	if len(clients) == 0 {
		return nil, model.NewError(model.CodeInvalidInput, "provider.pool", "credential pool has no clients")
	}
	for index, client := range clients {
		if client == nil {
			return nil, model.NewError(model.CodeInvalidInput, "provider.pool",
				fmt.Sprintf("credential pool client %d is nil", index))
		}
	}
	cooldown := options.Cooldown
	if cooldown <= 0 {
		cooldown = DefaultCredentialCooldown
	}
	now := options.Now
	if now == nil {
		now = time.Now
	}
	states := make([]credentialState, len(clients))
	return &credentialPool{
		name:     name,
		clients:  clients,
		cooldown: cooldown,
		now:      now,
		states:   states,
	}, nil
}

// Name implements provider.Provider.
func (p *credentialPool) Name() string { return p.name }

// String renders the pool for logs without exposing keys.
func (p *credentialPool) String() string {
	return fmt.Sprintf("credential_pool(%s keys=%d)", p.name, len(p.clients))
}

// GoString prevents %#v from dumping clients and their keys.
func (p *credentialPool) GoString() string { return p.String() }

// CredentialStats returns per-slot cooldown state without key material.
func (p *credentialPool) CredentialStats() []CredentialStat {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	stats := make([]CredentialStat, len(p.states))
	for index, state := range p.states {
		stats[index] = CredentialStat{
			Index:         index,
			CoolingDown:   !state.cooldownUntil.IsZero() && now.Before(state.cooldownUntil),
			CooldownUntil: state.cooldownUntil,
			Failures:      state.failures,
			LastFailedAt:  state.lastFailedAt,
		}
	}
	return stats
}

// Stream selects a key and returns its stream. Credential failures before a
// stream is established rotate to the next available key. A stream that fails
// after it starts is left to the fallback layer; rotating keys mid-stream
// would duplicate already-emitted output.
func (p *credentialPool) Stream(ctx context.Context, request Request) (<-chan Event, error) {
	if ctx == nil {
		return nil, model.NewError(model.CodeInvalidInput, "provider.pool", "context is nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, model.WrapError(model.CodeCanceled, "provider.pool", err)
	}

	excluded := make(map[int]bool, len(p.clients))
	var lastErr error
	for len(excluded) < len(p.clients) {
		index, ok := p.selectKey(excluded)
		if !ok {
			break
		}
		excluded[index] = true
		stream, err := p.clients[index].Stream(ctx, request)
		if err == nil {
			p.markSuccess(index)
			return stream, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return nil, model.WrapError(model.CodeCanceled, "provider.pool", ctx.Err())
		}
		if !credentialFailure(err) {
			return nil, err
		}
		p.markFailure(index)
	}

	if lastErr != nil {
		return nil, lastErr
	}
	return nil, model.NewError(model.CodeUnavailable, "provider.pool",
		"all credentials are cooling down")
}

// selectKey picks the available key with the oldest failure time, breaking
// ties by round-robin order from the cursor.
func (p *credentialPool) selectKey(excluded map[int]bool) (int, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	best := -1
	for offset := 0; offset < len(p.clients); offset++ {
		index := (p.cursor + offset) % len(p.clients)
		if excluded[index] {
			continue
		}
		state := p.states[index]
		if !state.cooldownUntil.IsZero() && now.Before(state.cooldownUntil) {
			continue
		}
		if best == -1 || state.lastFailedAt.Before(p.states[best].lastFailedAt) {
			best = index
		}
	}
	if best == -1 {
		return 0, false
	}
	p.cursor = (best + 1) % len(p.clients)
	return best, true
}

func (p *credentialPool) markSuccess(index int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.states[index].failures = 0
	p.states[index].cooldownUntil = time.Time{}
}

func (p *credentialPool) markFailure(index int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	state := &p.states[index]
	state.failures++
	state.lastFailedAt = now
	state.cooldownUntil = now.Add(p.cooldown)
}

// credentialFailure limits rotation to failures caused by the credential.
// Server errors and timeouts affect every key and belong to the fallback
// layer.
func credentialFailure(err error) bool {
	switch model.CodeOf(err) {
	case model.CodeUnauthorized, model.CodeForbidden, model.CodeRateLimited:
		return true
	default:
		return false
	}
}
