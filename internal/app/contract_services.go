package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"

	"shelton/internal/contract"
	"shelton/internal/localapi"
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
	resolved, err := s.runtime.ResolveSession(ctx, identifier)
	if err != nil {
		return contract.SessionRef{}, err
	}
	activeID := resolved.ActiveSessionID
	if activeID == "" {
		activeID = resolved.SessionID
	}
	ref := contract.SessionRef{ID: resolved.SessionID, Key: resolved.SessionKey,
		SessionID: activeID, ActiveSessionID: activeID,
		ConversationID: resolved.ConversationID,
		Source:         resolved.Source, Status: resolved.Status, Active: resolved.Active}
	if stored, err := s.runtime.store.GetSession(ctx, activeID); err == nil {
		ref.ConversationID = stored.ConversationID
		ref.Model = stored.Model
		ref.ParentSessionID = stored.ParentSessionID
	}
	if binding, err := s.runtime.store.Binding(ctx, resolved.SessionKey); err == nil {
		if ref.ConversationID == "" {
			ref.ConversationID = binding.ConversationID
		}
		if stored, err := s.runtime.store.GetSession(ctx, binding.ActiveSessionID); err == nil && ref.Model == "" {
			ref.Model = stored.Model
		}
	}
	if conversation, err := s.runtime.store.GetConversation(ctx, ref.ConversationID); err == nil {
		ref.Archived = conversation.ArchivedAt != nil
		if ws := strings.TrimSpace(conversation.Metadata["workspace"]); ws != "" {
			ref.Workspace = ws
		}
	}
	return ref, nil
}

func (s contractSessionService) Open(ctx context.Context, key, workspace string) (contract.SessionRef, error) {
	status, err := s.runtime.OpenSession(ctx, key, workspace)
	if err != nil {
		return contract.SessionRef{}, err
	}
	stableID, err := s.runtime.store.StableSessionID(ctx, status.ConversationID)
	if err != nil {
		return contract.SessionRef{}, err
	}
	return contract.SessionRef{ID: stableID, Key: status.Key, SessionID: status.SessionID,
		ActiveSessionID: status.SessionID, ConversationID: status.ConversationID,
		Workspace: status.Workspace, Model: status.Model, Status: status.Status,
		State: status.State, QueueMode: status.QueueMode, Queued: status.Queued,
		MessageCount: status.Messages, Active: true}, nil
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
	stableID := submitted.SessionID
	if resolved, resolveErr := s.runtime.ResolveSession(ctx, key); resolveErr == nil {
		stableID = resolved.SessionID
	}
	return contract.Submission{Key: submitted.Key, ID: stableID,
		SessionID: submitted.SessionID, Queued: submitted.Queued}, nil
}

func (s contractSessionService) Subscribe(ctx context.Context, key string) (contract.EventStream, error) {
	stream, err := s.runtime.Subscribe(ctx, key)
	if err != nil {
		return nil, err
	}
	return newContractEventStream(stream), nil
}

func (s contractSessionService) Stop(ctx context.Context, key string) (bool, error) {
	return s.runtime.Interrupt(ctx, key)
}

func (s contractSessionService) Status(ctx context.Context, key string) (contract.SessionRef, error) {
	status, err := s.runtime.SessionStatus(ctx, key)
	if err == nil {
		stableID, stableErr := s.runtime.store.StableSessionID(ctx, status.ConversationID)
		if stableErr != nil {
			return contract.SessionRef{}, stableErr
		}
		ref := contract.SessionRef{ID: stableID, Key: status.Key, SessionID: status.SessionID,
			ActiveSessionID: status.SessionID, ConversationID: status.ConversationID,
			Workspace: status.Workspace, Model: status.Model, Status: status.Status,
			State: status.State, QueueMode: status.QueueMode, Queued: status.Queued,
			MessageCount: status.Messages, Active: true}
		if conversation, convErr := s.runtime.store.GetConversation(ctx, status.ConversationID); convErr == nil {
			ref.Archived = conversation.ArchivedAt != nil
		}
		return ref, nil
	}
	binding, bindErr := s.runtime.store.Binding(ctx, key)
	if bindErr != nil {
		return contract.SessionRef{}, err
	}
	stored, sessionErr := s.runtime.store.GetSession(ctx, binding.ActiveSessionID)
	if sessionErr != nil {
		return contract.SessionRef{}, err
	}
	stableID, stableErr := s.runtime.store.StableSessionID(ctx, stored.ConversationID)
	if stableErr != nil {
		return contract.SessionRef{}, stableErr
	}
	ref := contract.SessionRef{ID: stableID, Key: key, SessionID: stored.ID, ActiveSessionID: stored.ID,
		ConversationID: stored.ConversationID, Model: stored.Model, Status: string(stored.Status)}
	if conversation, convErr := s.runtime.store.GetConversation(ctx, stored.ConversationID); convErr == nil {
		ref.Archived = conversation.ArchivedAt != nil
		if ws := strings.TrimSpace(conversation.Metadata["workspace"]); ws != "" {
			ref.Workspace = ws
		}
	}
	return ref, nil
}

func pendingContractFromLocal(items []localapi.PendingApproval) []contract.PendingApproval {
	out := make([]contract.PendingApproval, 0, len(items))
	for _, item := range items {
		out = append(out, contract.PendingApproval{ID: item.ID, ToolName: item.ToolName, Command: item.Command})
	}
	return out
}

func (s contractSessionService) Messages(ctx context.Context, identifier string, limit int) (contract.Messages, error) {
	page, err := s.runtime.Messages(ctx, identifier, limit)
	if err != nil {
		return contract.Messages{}, err
	}
	stableID := page.SessionID
	if resolved, resolveErr := s.runtime.ResolveSession(ctx, identifier); resolveErr == nil {
		stableID = resolved.SessionID
	}
	out := contract.Messages{ID: stableID, SessionID: page.SessionID,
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
	history, err := s.runtime.store.Messages(ctx, sessionID)
	if err != nil {
		return contract.Messages{}, err
	}
	stableID := sessionID
	if stored, getErr := s.runtime.store.GetSession(ctx, sessionID); getErr == nil {
		if id, stableErr := s.runtime.store.StableSessionID(ctx, stored.ConversationID); stableErr == nil {
			stableID = id
		}
	}
	out := contract.Messages{ID: stableID, SessionID: sessionID,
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
	result, err := s.runtime.ResumeSession(ctx, identifier, localapi.SessionResumeRequest{Key: request.Key, Switch: request.Switch})
	if err != nil {
		return contract.SessionRef{}, err
	}
	return s.refForKey(ctx, result.SessionKey, result.SessionID, result.ConversationID), nil
}

func (s contractSessionService) Fork(ctx context.Context, identifier string, request contract.ForkRequest) (contract.SessionRef, error) {
	result, err := s.runtime.ForkSession(ctx, identifier, localapi.SessionForkRequest{Key: request.Key, Title: request.Title, BeforeMessageID: request.BeforeMessageID})
	if err != nil {
		return contract.SessionRef{}, err
	}
	return s.refForKey(ctx, result.SessionKey, result.SessionID, result.ConversationID), nil
}

func (s contractSessionService) Archive(ctx context.Context, identifier string, request contract.ArchiveRequest) (contract.SessionRef, error) {
	result, err := s.runtime.ArchiveSession(ctx, identifier, localapi.SessionArchiveRequest{Reason: request.Reason})
	if err != nil {
		return contract.SessionRef{}, err
	}
	ref := s.refForKey(ctx, result.SessionKey, result.SessionID, result.ConversationID)
	ref.Archived = true
	return ref, nil
}

func (s contractSessionService) Unarchive(ctx context.Context, identifier string) (contract.SessionRef, error) {
	result, err := s.runtime.UnarchiveSession(ctx, identifier)
	if err != nil {
		return contract.SessionRef{}, err
	}
	return s.refForKey(ctx, result.SessionKey, result.SessionID, result.ConversationID), nil
}

func (s contractSessionService) refForKey(ctx context.Context, key, sessionID, conversationID string) contract.SessionRef {
	ref := contract.SessionRef{Key: key, SessionID: sessionID, ActiveSessionID: sessionID, ConversationID: conversationID}
	if key != "" {
		if binding, err := s.runtime.store.Binding(ctx, key); err == nil {
			if ref.ConversationID == "" {
				ref.ConversationID = binding.ConversationID
			}
			if stored, err := s.runtime.store.GetSession(ctx, binding.ActiveSessionID); err == nil {
				ref.Model = stored.Model
				if ref.SessionID == "" {
					ref.SessionID, ref.ActiveSessionID = stored.ID, stored.ID
				}
			}
		}
	}
	if conversation, err := s.runtime.store.GetConversation(ctx, ref.ConversationID); err == nil {
		ref.Archived = conversation.ArchivedAt != nil
		if ws := strings.TrimSpace(conversation.Metadata["workspace"]); ws != "" {
			ref.Workspace = ws
		}
	}
	ref.ID = ref.SessionID
	if ref.ConversationID != "" {
		if stableID, err := s.runtime.store.StableSessionID(ctx, ref.ConversationID); err == nil {
			ref.ID = stableID
		}
	}
	return ref
}

// contractEventStream adapts the existing SSE event stream to contract.Event.
type contractEventStream struct {
	inner localapi.EventStream
	out   chan contract.Event
	done  chan struct{}
	once  sync.Once
	errMu sync.Mutex
	err   error
}

func newContractEventStream(inner localapi.EventStream) *contractEventStream {
	stream := &contractEventStream{inner: inner, out: make(chan contract.Event, 64), done: make(chan struct{})}
	go stream.copy()
	return stream
}

func (s *contractEventStream) copy() {
	defer close(s.out)
	defer close(s.done)
	for event := range s.inner.Events() {
		s.out <- convertEvent(event)
	}
}

func (s *contractEventStream) Events() <-chan contract.Event { return s.out }
func (s *contractEventStream) Err() error                    { s.errMu.Lock(); defer s.errMu.Unlock(); return s.err }
func (s *contractEventStream) Close() {
	s.once.Do(func() {
		s.inner.Close()
		<-s.done
	})
}

func convertEvent(event model.Event) contract.Event {
	out := contract.Event{Type: string(event.Type), SessionID: event.SessionID,
		ConversationID: event.ConversationID, TurnID: event.TurnID,
		ToolCallID: event.ToolCallID, ToolName: event.ToolName, Text: event.Text,
		Status: event.Status, Data: append([]byte(nil), event.Data...),
		Usage: event.Usage, Error: event.Error, CreatedAt: event.At}
	if len(event.Data) > 0 {
		var payload struct {
			ApprovalID string `json:"approval_id"`
		}
		_ = json.Unmarshal(event.Data, &payload)
		out.ApprovalID = payload.ApprovalID
	}
	return out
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
		key = request.Session.ActiveSessionID
	}
	response, err := s.plane.Command(ctx, key, request.Text, request.Queue)
	if err != nil {
		return contract.CommandResult{}, err
	}
	outcome := contract.CommandOutcome(response.Outcome)
	stableID := response.SessionID
	if resolved, resolveErr := s.runtime.ResolveSession(ctx, key); resolveErr == nil {
		stableID = resolved.SessionID
	}
	return contract.CommandResult{Outcome: outcome, Text: response.Text,
		Name: response.Name, Rejection: response.Rejection, ID: stableID,
		SessionID: response.SessionID, QueueMode: response.QueueMode, Queued: response.Queued,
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
	state, err := s.runtime.SessionModelState(ctx, key)
	if err != nil {
		return contract.ModelState{}, err
	}
	return convertModelState(state), nil
}

func (s contractModelService) Switch(ctx context.Context, key, modelSpec string) (contract.ModelState, error) {
	if _, err := s.runtime.SwitchModel(ctx, key, modelSpec); err != nil {
		return contract.ModelState{}, err
	}
	return s.State(ctx, key)
}

func convertModelState(state localapi.SessionModelResponse) contract.ModelState {
	out := contract.ModelState{Model: state.Model, SessionID: state.SessionID,
		Provider: state.Provider, Source: state.Source, Busy: state.Busy, Archived: state.Archived}
	if state.ModelInfo != nil {
		out.Info = &contract.ModelInfo{ID: state.ModelInfo.ID, Provider: state.ModelInfo.Provider,
			Model: state.ModelInfo.Model, DisplayName: state.ModelInfo.DisplayName,
			ContextWindow: state.ModelInfo.ContextWindow, MaxOutputTokens: state.ModelInfo.MaxOutputTokens,
			SupportsTools: state.ModelInfo.SupportsTools, SupportsVision: state.ModelInfo.SupportsVision,
			SupportsReasoning: state.ModelInfo.SupportsReasoning, Priced: state.ModelInfo.Priced,
			Available: state.ModelInfo.Available}
	}
	if state.LastTurn != nil {
		out.LastTurn = &contract.LastTurn{RequestedModel: state.LastTurn.RequestedModel,
			ActualProvider: state.LastTurn.ActualProvider, ActualModel: state.LastTurn.ActualModel,
			FallbackUsed: state.LastTurn.FallbackUsed, CompletedAt: state.LastTurn.CompletedAt}
	}
	return out
}

var _ contract.SessionService = contractSessionService{}
var _ contract.CommandService = (*contractCommandService)(nil)
var _ contract.ModelService = contractModelService{}
var _ = errors.New
