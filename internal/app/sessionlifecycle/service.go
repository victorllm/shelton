// Package sessionlifecycle owns the canonical resolution of public session
// identifiers. Entry adapters and Runtime delegate here instead of composing
// conversation/segment/binding lookups themselves.
package sessionlifecycle

import (
	"context"

	"shelton/internal/app/kernel"
	"shelton/internal/contract"
)

// Resolver is the consumer-side session resolution port.
type Resolver interface {
	Resolve(ctx context.Context, identifier string) (kernel.SessionState, error)
	ResolveConversation(ctx context.Context, identifier string) (string, string, string, error)
	Binding(ctx context.Context, key string) (kernel.Binding, error)
	StableID(ctx context.Context, conversationID string) (string, error)
	PublicID(ctx context.Context, identifier string) (string, error)
}

// Service is the single session identity facade.
type Service struct {
	resolver Resolver
}

func New(resolver Resolver) *Service {
	return &Service{resolver: resolver}
}

func (s *Service) ResolveState(ctx context.Context, identifier string) (kernel.SessionState, error) {
	return s.resolver.Resolve(ctx, identifier)
}

func (s *Service) Resolve(ctx context.Context, identifier string) (contract.SessionRef, error) {
	state, err := s.resolver.Resolve(ctx, identifier)
	if err != nil {
		return contract.SessionRef{}, err
	}
	return state.ContractRef(), nil
}

func (s *Service) ResolveConversation(ctx context.Context, identifier string) (string, string, string, error) {
	return s.resolver.ResolveConversation(ctx, identifier)
}

func (s *Service) Binding(ctx context.Context, key string) (kernel.Binding, error) {
	return s.resolver.Binding(ctx, key)
}

func (s *Service) StableID(ctx context.Context, conversationID string) (string, error) {
	return s.resolver.StableID(ctx, conversationID)
}

func (s *Service) PublicID(ctx context.Context, identifier string) (string, error) {
	return s.resolver.PublicID(ctx, identifier)
}
