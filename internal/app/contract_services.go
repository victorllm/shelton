package app

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"shelton/internal/contract"
	"shelton/internal/model"
)

// ContractSessionService returns the internal SessionService implementation.
func (r *Runtime) ContractSessionService() contract.SessionService {
	return contractSessionService{runtime: r}
}

// ContractCommandService returns the internal CommandService implementation.
func (r *Runtime) ContractCommandService() contract.CommandService {
	return &contractCommandService{runtime: r}
}

// ContractModelService returns the internal ModelService implementation.
func (r *Runtime) ContractModelService() contract.ModelService {
	return contractModelService{runtime: r}
}

type contractSessionService struct{ runtime *Runtime }

func (s contractSessionService) Resolve(ctx context.Context, identifier string) (contract.SessionRef, error) {
	state, err := s.runtime.resolveSessionState(ctx, identifier)
	if err != nil {
		return contract.SessionRef{}, err
	}
	return contractRefFromState(state), nil
}

func contractRefFromState(state sessionState) contract.SessionRef {
	return contract.SessionRef{
		ID:                  state.ID,
		Key:                 state.Key,
		Workspace:           state.Workspace,
		Model:               state.Model,
		Status:              state.Status,
		Source:              state.Source,
		Archived:            state.Archived,
		State:               state.State,
		QueueMode:           state.QueueMode,
		Queued:              state.Queued,
		MessageCount:        state.MessageCount,
		Active:              state.Active,
		PendingApprovals:    state.PendingApprovals,
		Created:             state.Created,
		FollowedCompression: state.FollowedCompression,
	}
}

func (s contractSessionService) Open(ctx context.Context, key, workspace string) (contract.SessionRef, error) {
	if _, err := s.runtime.OpenSession(ctx, key, workspace); err != nil {
		return contract.SessionRef{}, err
	}
	state, err := s.runtime.activeSessionState(ctx, key)
	if err != nil {
		return contract.SessionRef{}, err
	}
	state.Active = true
	return contractRefFromState(state), nil
}

func (s contractSessionService) Submit(ctx context.Context, key string, input contract.SessionInput) (contract.Submission, error) {
	parts := make([]model.ContentPart, 0, len(input.Attachments))
	for _, ref := range input.Attachments {
		parts = append(parts, model.ContentPart{Type: model.ContentFile, Ref: ref})
	}
	submitted, err := s.runtime.SubmitContent(ctx, key, input.Text, parts, input.Queue)
	if err != nil {
		return contract.Submission{}, err
	}
	return contract.Submission{Key: submitted.Key, ID: submitted.SessionID,
		Queued: submitted.Queued}, nil
}

func (s contractSessionService) Subscribe(ctx context.Context, key string) (contract.EventStream, error) {
	internal, err := s.SubscribeInternal(ctx, key)
	if err != nil {
		return nil, err
	}
	return newPublicEventStream(internal), nil
}

// SubscribeInternal exposes the runtime's internal segment identity to
// trusted delivery adapters without serializing it on public streams.
func (s contractSessionService) SubscribeInternal(ctx context.Context, key string) (contract.InternalEventStream, error) {
	resolve := func(event model.Event) string {
		queryCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		id, err := s.runtime.sessionStableEventID(queryCtx, event.SessionID, event.ConversationID)
		if err != nil {
			return ""
		}
		return id
	}
	return s.runtime.contractSubscribeInternal(ctx, key, resolve)
}

func (s contractSessionService) Stop(ctx context.Context, key string) (bool, error) {
	return s.runtime.Interrupt(ctx, key)
}

func (s contractSessionService) Status(ctx context.Context, key string) (contract.SessionRef, error) {
	state, stateErr := s.runtime.activeSessionState(ctx, key)
	if stateErr == nil {
		return contractRefFromState(state), nil
	}
	binding, bindErr := s.runtime.sessionBinding(ctx, key)
	if bindErr != nil {
		return contract.SessionRef{}, stateErr
	}
	stored, sessionErr := s.runtime.sessionRecord(ctx, binding.ActiveSessionID)
	if sessionErr != nil {
		return contract.SessionRef{}, stateErr
	}
	stableID, stableErr := s.runtime.sessionStableID(ctx, stored.ConversationID)
	if stableErr != nil {
		return contract.SessionRef{}, stableErr
	}
	ref := contract.SessionRef{ID: stableID, Key: key, Model: stored.Model,
		Status: string(stored.Status), Source: string(stored.Source)}
	if conversation, convErr := s.runtime.sessionConversation(ctx, stored.ConversationID); convErr == nil {
		ref.Archived = conversation.ArchivedAt != nil
		if ws := strings.TrimSpace(conversation.Metadata["workspace"]); ws != "" {
			ref.Workspace = ws
		}
	}
	return ref, nil
}

func (s contractSessionService) Messages(ctx context.Context, identifier string, limit int) (contract.Messages, error) {
	page, err := s.runtime.Messages(ctx, identifier, limit)
	if err != nil {
		return contract.Messages{}, err
	}
	out := contract.Messages{ID: page.SessionID,
		Messages: make([]contract.Message, 0, len(page.Messages))}
	for _, item := range page.Messages {
		out.Messages = append(out.Messages, contract.Message{ID: item.ID, Role: item.Role,
			Text: item.Text, HasToolCalls: item.HasToolCalls, CreatedAt: item.CreatedAt})
	}
	return out, nil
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
	history, err := s.runtime.sessionMessages(ctx, sessionID)
	if err != nil {
		return contract.Messages{}, err
	}
	stableID := sessionID
	if stored, getErr := s.runtime.sessionRecord(ctx, sessionID); getErr == nil {
		if id, stableErr := s.runtime.sessionStableID(ctx, stored.ConversationID); stableErr == nil {
			stableID = id
		}
	}
	out := contract.Messages{ID: stableID,
		Messages: make([]contract.Message, 0, len(history))}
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
	commands, err := s.runtime.contractCommandPlane()
	if err != nil {
		return "", err
	}
	response, err := commands.Command(ctx, key, "/compact", false)
	if err != nil {
		return "", err
	}
	return response.Text, nil
}

func (s contractSessionService) Resume(ctx context.Context, identifier string, request contract.ResumeRequest) (contract.SessionRef, error) {
	key, sessionID, err := s.runtime.contractResume(ctx, identifier, request.Key, request.Switch)
	if err != nil {
		return contract.SessionRef{}, err
	}
	return s.refForKey(ctx, key, sessionID, ""), nil
}

func (s contractSessionService) Fork(ctx context.Context, identifier string, request contract.ForkRequest) (contract.SessionRef, error) {
	key, sessionID, err := s.runtime.contractFork(ctx, identifier, request.Key, request.Title, request.BeforeMessageID)
	if err != nil {
		return contract.SessionRef{}, err
	}
	return s.refForKey(ctx, key, sessionID, ""), nil
}

func (s contractSessionService) Archive(ctx context.Context, identifier string, request contract.ArchiveRequest) (contract.SessionRef, error) {
	key, sessionID, err := s.runtime.contractArchive(ctx, identifier, request.Reason)
	if err != nil {
		return contract.SessionRef{}, err
	}
	ref := s.refForKey(ctx, key, sessionID, "")
	ref.Archived = true
	return ref, nil
}

func (s contractSessionService) Unarchive(ctx context.Context, identifier string) (contract.SessionRef, error) {
	key, sessionID, err := s.runtime.contractUnarchive(ctx, identifier)
	if err != nil {
		return contract.SessionRef{}, err
	}
	return s.refForKey(ctx, key, sessionID, ""), nil
}

func (s contractSessionService) refForKey(ctx context.Context, key, sessionID, conversationID string) contract.SessionRef {
	ref := contract.SessionRef{ID: sessionID, Key: key}
	if key != "" {
		if binding, err := s.runtime.sessionBinding(ctx, key); err == nil {
			if conversationID == "" {
				conversationID = binding.ConversationID
			}
			if stored, err := s.runtime.sessionRecord(ctx, binding.ActiveSessionID); err == nil {
				ref.Model = stored.Model
				if ref.ID == "" {
					ref.ID = stored.ID
				}
			}
		}
	}
	if conversation, err := s.runtime.sessionConversation(ctx, conversationID); err == nil {
		ref.Archived = conversation.ArchivedAt != nil
		if ws := strings.TrimSpace(conversation.Metadata["workspace"]); ws != "" {
			ref.Workspace = ws
		}
	}
	if conversationID != "" {
		if stableID, err := s.runtime.sessionStableID(ctx, conversationID); err == nil {
			ref.ID = stableID
		}
	}
	return ref
}

// publicEventStream drops internal segment/conversation identity.
type publicEventStream struct {
	inner contract.InternalEventStream
	out   chan contract.Event
	done  chan struct{}
	once  sync.Once
}

func newPublicEventStream(inner contract.InternalEventStream) *publicEventStream {
	s := &publicEventStream{inner: inner, out: make(chan contract.Event, 64), done: make(chan struct{})}
	go func() {
		defer close(s.out)
		defer close(s.done)
		for event := range inner.Events() {
			s.out <- event.Event
		}
	}()
	return s
}
func (s *publicEventStream) Events() <-chan contract.Event { return s.out }
func (s *publicEventStream) Err() error                    { return s.inner.Err() }
func (s *publicEventStream) Close() {
	s.once.Do(func() {
		s.inner.Close()
		<-s.done
	})
}

type contractCommandService struct {
	runtime *Runtime
	once    sync.Once
	plane   *localCommandPlane
	err     error
}

func (s *contractCommandService) Execute(ctx context.Context, request contract.CommandRequest) (contract.CommandResult, error) {
	s.once.Do(func() { s.plane, s.err = newLocalCommandPlane(s.runtime) })
	if s.err != nil {
		return contract.CommandResult{}, s.err
	}
	key := request.Session.Key
	if key == "" {
		key = request.Session.ID
	}
	response, err := s.plane.Command(ctx, key, request.Text, request.Queue)
	if err != nil {
		return contract.CommandResult{}, err
	}
	outcome := contract.CommandOutcome(response.Outcome)
	stableID := response.SessionID
	if stableID == "" && key != "" {
		stableID, _ = s.runtime.sessionPublicID(ctx, key)
	}
	return contract.CommandResult{Outcome: outcome, Text: response.Text,
		Name: response.Name, Rejection: response.Rejection, ID: stableID,
		QueueMode: response.QueueMode, Queued: response.Queued,
		ErrorCode: response.ErrorCode, RetryAfterMS: response.RetryAfterMS}, nil
}

func (r *Runtime) contractCommandPlane() (*localCommandPlane, error) {
	r.contractMu.Lock()
	defer r.contractMu.Unlock()
	if r.contractPlane != nil {
		return r.contractPlane, nil
	}
	plane, err := newLocalCommandPlane(r)
	if err != nil {
		return nil, err
	}
	r.contractPlane = plane
	return plane, nil
}

type contractModelService struct{ runtime *Runtime }

func (s contractModelService) Catalog(ctx context.Context) (contract.ModelCatalog, error) {
	catalog, err := s.runtime.ModelCatalog(ctx)
	if err != nil {
		return contract.ModelCatalog{}, err
	}
	out := contract.ModelCatalog{Default: catalog.Default, Models: make([]contract.ModelInfo, 0, len(catalog.Models))}
	for _, item := range catalog.Models {
		out.Models = append(out.Models, contract.ModelInfo{ID: item.ID, Provider: item.Provider,
			Model: item.Model, DisplayName: item.DisplayName, ContextWindow: item.ContextWindow,
			MaxOutputTokens: item.MaxOutputTokens, SupportsTools: item.SupportsTools,
			SupportsVision: item.SupportsVision, SupportsReasoning: item.SupportsReasoning,
			Priced: item.Priced, Available: item.Available})
	}
	return out, nil
}

func (s contractModelService) State(ctx context.Context, key string) (contract.ModelState, error) {
	return s.runtime.contractModelState(ctx, key)
}

func (s contractModelService) Switch(ctx context.Context, key, modelSpec string) (contract.ModelState, error) {
	if _, err := s.runtime.SwitchModel(ctx, key, modelSpec); err != nil {
		return contract.ModelState{}, err
	}
	return s.State(ctx, key)
}

var _ contract.SessionService = contractSessionService{}
var _ contract.CommandService = (*contractCommandService)(nil)
var _ contract.ModelService = contractModelService{}
var _ = errors.New
