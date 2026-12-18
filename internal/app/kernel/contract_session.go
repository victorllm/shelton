package kernel

import (
	"context"
	"strings"

	"shelton/internal/contract"
	"shelton/internal/model"
)

type ContractSessionDeps struct {
	ResolveState func(ctx context.Context, identifier string) (SessionState, error)
	ActiveState  func(ctx context.Context, key string) (SessionState, error)
	OpenState    func(ctx context.Context, key, workspace string) (SessionState, error)
	SubmitRaw    func(ctx context.Context, key, text string, parts []model.ContentPart,
		queue bool, queueID string, delivery *model.TurnDelivery) (contract.Submission, error)
	Subscribe    func(ctx context.Context, key string) (contract.ModelEventStream, error)
	Stop         func(ctx context.Context, key string) (bool, error)
	Messages     func(ctx context.Context, identifier string, limit int) (contract.Messages, error)
	MessagesRaw  func(ctx context.Context, sessionID string) ([]model.Message, error)
	Compact      func(ctx context.Context, key string) (string, error)
	Resume       func(ctx context.Context, identifier string, request contract.ResumeRequest) (SessionLifecycleResult, error)
	Fork         func(ctx context.Context, identifier string, request contract.ForkRequest) (SessionLifecycleResult, error)
	Archive      func(ctx context.Context, identifier string, request contract.ArchiveRequest) (SessionLifecycleResult, error)
	Unarchive    func(ctx context.Context, identifier string) (SessionLifecycleResult, error)
	Binding      func(ctx context.Context, key string) (Binding, error)
	Record       func(ctx context.Context, id string) (model.Session, error)
	Conversation func(ctx context.Context, id string) (model.Conversation, error)
	StableID     func(ctx context.Context, conversationID string) (string, error)
}

type contractSessionService struct{ deps ContractSessionDeps }

func NewContractSessionService(deps ContractSessionDeps) contract.SessionService {
	return contractSessionService{deps: deps}
}

func (s contractSessionService) Resolve(ctx context.Context, identifier string) (contract.SessionRef, error) {
	state, err := s.deps.ResolveState(ctx, identifier)
	if err != nil {
		return contract.SessionRef{}, err
	}
	return state.ContractRef(), nil
}

func (s contractSessionService) Open(ctx context.Context, key, workspace string) (contract.SessionRef, error) {
	state, err := s.deps.OpenState(ctx, key, workspace)
	if err != nil {
		return contract.SessionRef{}, err
	}
	state.Active = true
	return state.ContractRef(), nil
}

func (s contractSessionService) Submit(ctx context.Context, key string, input contract.SessionInput) (contract.Submission, error) {
	parts := make([]model.ContentPart, 0, len(input.Attachments))
	for _, ref := range input.Attachments {
		parts = append(parts, model.ContentPart{Type: model.ContentFile, Ref: ref})
	}
	var delivery *model.TurnDelivery
	if input.Delivery != nil {
		delivery = &model.TurnDelivery{Target: model.TurnDeliveryTarget{
			Channel: input.Delivery.Channel, Account: input.Delivery.Account,
			Peer: input.Delivery.Peer, Thread: input.Delivery.Thread,
			ReplyTo: input.Delivery.ReplyTo, PrincipalID: input.Delivery.PrincipalID,
			BindingID: input.Delivery.BindingID,
		}}
	}
	return s.deps.SubmitRaw(ctx, key, input.Text, parts, input.Queue, input.QueueID, delivery)
}

func (s contractSessionService) Subscribe(ctx context.Context, key string) (contract.EventStream, error) {
	internal, err := s.SubscribeInternal(ctx, key)
	if err != nil {
		return nil, err
	}
	return NewPublicEventStream(internal), nil
}

func (s contractSessionService) SubscribeInternal(ctx context.Context, key string) (contract.InternalEventStream, error) {
	stream, err := s.deps.Subscribe(ctx, key)
	if err != nil {
		return nil, err
	}
	return NewInternalEventStream(stream), nil
}

func (s contractSessionService) Stop(ctx context.Context, key string) (bool, error) {
	return s.deps.Stop(ctx, key)
}

func (s contractSessionService) Status(ctx context.Context, key string) (contract.SessionRef, error) {
	state, stateErr := s.deps.ActiveState(ctx, key)
	if stateErr == nil {
		return state.ContractRef(), nil
	}
	binding, bindErr := s.deps.Binding(ctx, key)
	if bindErr != nil {
		return contract.SessionRef{}, stateErr
	}
	stored, sessionErr := s.deps.Record(ctx, binding.ActiveSessionID)
	if sessionErr != nil {
		return contract.SessionRef{}, stateErr
	}
	stableID, stableErr := s.deps.StableID(ctx, stored.ConversationID)
	if stableErr != nil {
		return contract.SessionRef{}, stableErr
	}
	ref := contract.SessionRef{ID: stableID, Key: key, Model: stored.Model,
		Status: string(stored.Status), Source: string(stored.Source)}
	if conversation, convErr := s.deps.Conversation(ctx, stored.ConversationID); convErr == nil {
		ref.Archived = conversation.ArchivedAt != nil
		if ws := strings.TrimSpace(conversation.Metadata["workspace"]); ws != "" {
			ref.Workspace = ws
		}
	}
	return ref, nil
}

func (s contractSessionService) Messages(ctx context.Context, identifier string, limit int) (contract.Messages, error) {
	return s.deps.Messages(ctx, identifier, limit)
}

func (s contractSessionService) MessagesForSession(ctx context.Context, sessionID string, limit int) (contract.Messages, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return contract.Messages{}, model.NewError(model.CodeInvalidInput, "app.contract.messages", "session id is empty")
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		limit = 200
	}
	history, err := s.deps.MessagesRaw(ctx, sessionID)
	if err != nil {
		return contract.Messages{}, err
	}
	stableID := sessionID
	if stored, getErr := s.deps.Record(ctx, sessionID); getErr == nil {
		if id, stableErr := s.deps.StableID(ctx, stored.ConversationID); stableErr == nil {
			stableID = id
		}
	}
	out := contract.Messages{ID: stableID, Messages: make([]contract.Message, 0, len(history))}
	for _, message := range history {
		if message.Role != model.RoleUser && message.Role != model.RoleAssistant {
			continue
		}
		out.Messages = append(out.Messages, contract.Message{ID: message.ID, Role: string(message.Role),
			Text: message.Text(), HasToolCalls: message.HasToolCalls(), CreatedAt: message.CreatedAt})
	}
	if len(out.Messages) > limit {
		out.Messages = out.Messages[len(out.Messages)-limit:]
	}
	return out, nil
}

func (s contractSessionService) Compact(ctx context.Context, key string) (string, error) {
	return s.deps.Compact(ctx, key)
}

func (s contractSessionService) Resume(ctx context.Context, identifier string, request contract.ResumeRequest) (contract.SessionRef, error) {
	result, err := s.deps.Resume(ctx, identifier, request)
	if err != nil {
		return contract.SessionRef{}, err
	}
	return s.refForKey(ctx, result.SessionKey, result.SessionID, ""), nil
}

func (s contractSessionService) Fork(ctx context.Context, identifier string, request contract.ForkRequest) (contract.SessionRef, error) {
	result, err := s.deps.Fork(ctx, identifier, request)
	if err != nil {
		return contract.SessionRef{}, err
	}
	return s.refForKey(ctx, result.SessionKey, result.SessionID, ""), nil
}

func (s contractSessionService) Archive(ctx context.Context, identifier string, request contract.ArchiveRequest) (contract.SessionRef, error) {
	result, err := s.deps.Archive(ctx, identifier, request)
	if err != nil {
		return contract.SessionRef{}, err
	}
	ref := s.refForKey(ctx, result.SessionKey, result.SessionID, "")
	ref.Archived = true
	return ref, nil
}

func (s contractSessionService) Unarchive(ctx context.Context, identifier string) (contract.SessionRef, error) {
	result, err := s.deps.Unarchive(ctx, identifier)
	if err != nil {
		return contract.SessionRef{}, err
	}
	return s.refForKey(ctx, result.SessionKey, result.SessionID, ""), nil
}

func (s contractSessionService) refForKey(ctx context.Context, key, sessionID, conversationID string) contract.SessionRef {
	ref := contract.SessionRef{ID: sessionID, Key: key}
	if key != "" {
		if binding, err := s.deps.Binding(ctx, key); err == nil {
			if conversationID == "" {
				conversationID = binding.ConversationID
			}
			if stored, err := s.deps.Record(ctx, binding.ActiveSessionID); err == nil {
				ref.Model = stored.Model
				if ref.ID == "" {
					ref.ID = stored.ID
				}
			}
		}
	}
	if conversation, err := s.deps.Conversation(ctx, conversationID); err == nil {
		ref.Archived = conversation.ArchivedAt != nil
		if ws := strings.TrimSpace(conversation.Metadata["workspace"]); ws != "" {
			ref.Workspace = ws
		}
	}
	if conversationID != "" {
		if stableID, err := s.deps.StableID(ctx, conversationID); err == nil {
			ref.ID = stableID
		}
	}
	return ref
}

var _ contract.SessionService = contractSessionService{}
