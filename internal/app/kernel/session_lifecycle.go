// SessionLifecycle owns the canonical resolution of public session
// identifiers. Entry adapters and Runtime delegate here instead of composing
// conversation/segment/binding lookups themselves.
package kernel

import (
	"context"

	"shelton/internal/contract"
)

// Resolver is the consumer-side session resolution port.
type SessionResolverPort interface {
	Resolve(ctx context.Context, identifier string) (SessionState, error)
	ResolveConversation(ctx context.Context, identifier string) (string, string, string, error)
	Binding(ctx context.Context, key string) (Binding, error)
	StableID(ctx context.Context, conversationID string) (string, error)
	PublicID(ctx context.Context, identifier string) (string, error)
}

// Service is the single session identity facade.
type SessionLifecycleService struct {
	resolver SessionResolverPort
}

func NewSessionLifecycle(resolver SessionResolverPort) *SessionLifecycleService {
	return &SessionLifecycleService{resolver: resolver}
}

func (s *SessionLifecycleService) ResolveState(ctx context.Context, identifier string) (SessionState, error) {
	return s.resolver.Resolve(ctx, identifier)
}

func (s *SessionLifecycleService) Resolve(ctx context.Context, identifier string) (contract.SessionRef, error) {
	state, err := s.resolver.Resolve(ctx, identifier)
	if err != nil {
		return contract.SessionRef{}, err
	}
	return state.ContractRef(), nil
}

func (s *SessionLifecycleService) ResolveConversation(ctx context.Context, identifier string) (string, string, string, error) {
	return s.resolver.ResolveConversation(ctx, identifier)
}

func (s *SessionLifecycleService) Binding(ctx context.Context, key string) (Binding, error) {
	return s.resolver.Binding(ctx, key)
}

func (s *SessionLifecycleService) StableID(ctx context.Context, conversationID string) (string, error) {
	return s.resolver.StableID(ctx, conversationID)
}

func (s *SessionLifecycleService) PublicID(ctx context.Context, identifier string) (string, error) {
	return s.resolver.PublicID(ctx, identifier)
}
