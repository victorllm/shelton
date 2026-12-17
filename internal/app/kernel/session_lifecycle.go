// SessionLifecycle owns the canonical resolution of public session
// identifiers. Entry adapters and Runtime delegate here instead of composing
// conversation/segment/binding lookups themselves.
package kernel

import (
	"context"
	"strings"

	"shelton/internal/contract"
	"shelton/internal/model"
	"shelton/internal/session"
)

// Resolver is the consumer-side session resolution port.
type SessionResolverPort interface {
	Resolve(ctx context.Context, identifier string) (SessionState, error)
	ResolveConversation(ctx context.Context, identifier string) (string, string, string, error)
	Binding(ctx context.Context, key string) (Binding, error)
	StableID(ctx context.Context, conversationID string) (string, error)
	PublicID(ctx context.Context, identifier string) (string, error)
	Record(ctx context.Context, id string) (model.Session, error)
	Conversation(ctx context.Context, id string) (model.Conversation, error)
	Messages(ctx context.Context, sessionID string) ([]model.Message, error)
	StableEventID(ctx context.Context, sessionID, conversationID string) (string, error)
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

// Exists reports whether a key has a persisted binding without creating one.
func (s *SessionLifecycleService) Exists(ctx context.Context, key string) (bool, error) {
	key = strings.TrimSpace(key)
	if err := session.ValidateKey(key); err != nil {
		return false, err
	}
	if s == nil || s.resolver == nil {
		return false, model.NewError(model.CodeInternal, "kernel.session_lifecycle", "resolver is not configured")
	}
	if _, err := s.resolver.Binding(ctx, key); err != nil {
		if model.IsCode(err, model.CodeNotFound) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// PublicSessionID resolves the stable public id for a session key.
func (s *SessionLifecycleService) PublicSessionID(ctx context.Context, key string) (string, error) {
	if s == nil || s.resolver == nil {
		return "", model.NewError(model.CodeInternal, "kernel.session_lifecycle", "resolver is not configured")
	}
	return s.resolver.PublicID(ctx, key)
}

func (s *SessionLifecycleService) Record(ctx context.Context, id string) (model.Session, error) {
	return s.resolver.Record(ctx, id)
}
func (s *SessionLifecycleService) Conversation(ctx context.Context, id string) (model.Conversation, error) {
	return s.resolver.Conversation(ctx, id)
}
func (s *SessionLifecycleService) Messages(ctx context.Context, sessionID string) ([]model.Message, error) {
	return s.resolver.Messages(ctx, sessionID)
}
func (s *SessionLifecycleService) StableEventID(ctx context.Context, sessionID, conversationID string) (string, error) {
	return s.resolver.StableEventID(ctx, sessionID, conversationID)
}
