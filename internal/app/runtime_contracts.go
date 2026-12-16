package app

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"shelton/internal/app/kernel"
	"shelton/internal/config"
	"shelton/internal/contract"
	"shelton/internal/localapi"
	"shelton/internal/model"
	"shelton/internal/observability"
	"strings"
	"sync"
	"time"
)

type sessionState = kernel.SessionState

func (r *Runtime) resolveSessionState(ctx context.Context, identifier string) (sessionState, error) {
	return r.sessionLifecycle.ResolveState(ctx, identifier)
}

func (r *Runtime) activeSessionState(ctx context.Context, key string) (sessionState, error) {
	managed, err := r.session(ctx, key)
	if err != nil {
		return sessionState{}, err
	}
	activeID := managed.actor.SessionID()
	stableID, err := r.store.StableSessionID(ctx, managed.conversationID)
	if err != nil {
		return sessionState{}, err
	}
	stored, err := r.store.GetSession(ctx, activeID)
	if err != nil {
		return sessionState{}, err
	}
	return kernel.NewActiveSessionState(kernel.ActiveSessionInput{
		StableID: stableID, Key: managed.key, ActiveSegmentID: activeID,
		ConversationID: managed.conversationID, ParentSegmentID: stored.ParentSessionID,
		Workspace: managed.workspace, Model: managed.currentModel(),
		Status: string(stored.Status), Source: string(stored.Source),
		State: string(managed.actor.State()), QueueMode: managed.actor.QueueMode(),
		Queued: managed.actor.Pending(), MessageCount: stored.MessageCount,
		PendingApprovals: pendingContractFromLocal(managed.pendingApprovals(r.approvals.Pending())),
	}), nil
}

func pendingContractFromLocal(items []localapi.PendingApproval) []contract.PendingApproval {
	out := make([]contract.PendingApproval, 0, len(items))
	for _, item := range items {
		out = append(out, contract.PendingApproval{ID: item.ID, ToolName: item.ToolName, Command: item.Command})
	}
	return out
}

func pendingLocalFromContract(items []contract.PendingApproval) []localapi.PendingApproval {
	out := make([]localapi.PendingApproval, 0, len(items))
	for _, item := range items {
		out = append(out, localapi.PendingApproval{ID: item.ID, ToolName: item.ToolName, Command: item.Command})
	}
	return out
}

// Session resolver helpers keep all direct store lookups out of the contract
// services and entry adapters.
func (r *Runtime) sessionBinding(ctx context.Context, key string) (kernel.Binding, error) {
	return r.sessionResolver.Binding(ctx, key)
}
func (r *Runtime) sessionRecord(ctx context.Context, id string) (model.Session, error) {
	return r.sessionResolver.Record(ctx, id)
}
func (r *Runtime) sessionConversation(ctx context.Context, id string) (model.Conversation, error) {
	return r.sessionResolver.Conversation(ctx, id)
}
func (r *Runtime) sessionStableID(ctx context.Context, conversationID string) (string, error) {
	return r.sessionResolver.StableID(ctx, conversationID)
}
func (r *Runtime) sessionStableEventID(ctx context.Context, sessionID, conversationID string) (string, error) {
	return r.sessionResolver.StableEventID(ctx, sessionID, conversationID)
}
func (r *Runtime) sessionPublicID(ctx context.Context, identifier string) (string, error) {
	return r.sessionResolver.PublicID(ctx, identifier)
}
func (r *Runtime) sessionMessages(ctx context.Context, sessionID string) ([]model.Message, error) {
	return r.sessionResolver.Messages(ctx, sessionID)
}

// ReloadConfig reloads config.yaml/.env, classifies the diff and applies only
// hot-reloadable operational fields. Any restart/forbidden change rejects the
// entire reload without touching the running configuration.
func (r *Runtime) ReloadConfig(ctx context.Context) (localapi.ConfigReloadResponse, error) {
	if r == nil || r.config() == nil {
		return localapi.ConfigReloadResponse{}, model.NewError(model.CodeInternal, "app.config_reload", "runtime is not configured")
	}
	if ctx == nil {
		return localapi.ConfigReloadResponse{}, model.NewError(model.CodeInvalidInput, "app.config_reload", "context is nil")
	}
	if err := ctx.Err(); err != nil {
		return localapi.ConfigReloadResponse{}, model.WrapError(model.CodeCanceled, "app.config_reload", err)
	}
	r.contractMu.Lock()
	defer r.contractMu.Unlock()
	loaded, err := config.LoadAndValidate(config.Options{
		Home: r.paths.BaseHome, Profile: r.paths.Profile,
	})
	if err != nil {
		r.configReloadError.Add(1)
		return localapi.ConfigReloadResponse{}, model.WrapError(model.CodeInvalidInput, "app.config_reload", err)
	}
	current := r.settings()
	currentCfg := current.Config()
	currentEnv := current.Env()
	if len(currentEnv) > 0 && !reflect.DeepEqual(currentEnv, loaded.Env) {
		r.configReloadRejected.Add(1)
		return localapi.ConfigReloadResponse{Forbidden: []string{"env"}},
			model.NewError(model.CodeConflict, "app.config_reload", "environment/.env changes require restart")
	}
	plan := config.ClassifyChanges(currentCfg, loaded.Config)
	result := localapi.ConfigReloadResponse{Applied: append([]string(nil), plan.Hot...),
		RestartRequired: append([]string(nil), plan.RestartRequired...),
		Forbidden:       append([]string(nil), plan.Forbidden...)}
	if !plan.CanApply() {
		parts := make([]string, 0, 2)
		if len(result.RestartRequired) > 0 {
			parts = append(parts, "restart required: "+strings.Join(result.RestartRequired, ", "))
		}
		if len(result.Forbidden) > 0 {
			parts = append(parts, "forbidden online change: "+strings.Join(result.Forbidden, ", "))
		}
		r.configReloadRejected.Add(1)
		return result, model.NewError(model.CodeConflict, "app.config_reload", strings.Join(parts, "; "))
	}
	// Only hot operational fields are swapped. Sessions, tools, listener and
	// security policy remain untouched.
	level, levelErr := observability.ParseLevel(loaded.Config.Logging.Level)
	if levelErr != nil {
		return result, model.WrapError(model.CodeInvalidInput, "app.config_reload", levelErr)
	}
	r.publishSettings(kernel.NewSettings(loaded.Config, loaded.Env,
		current.Revision+1, current.StartedAt, time.Now().UTC()))
	if r.leveler != nil {
		r.leveler.Set(level)
	}
	r.configReloadOK.Add(1)
	return result, nil
}

// turnMarkerTimeout bounds the two small state_meta writes per turn. They are
// synchronous so a crash cannot outrun the "turn started" marker.
const turnMarkerTimeout = 2 * time.Second

// turnStateStore is the persistence needed to make crash recovery aware of
// in-flight turns. Implemented by the SQLite store.
type turnStateStore interface {
	MarkTurnRunning(ctx context.Context, turnID, sessionID string) error
	ClearTurnRunning(ctx context.Context, turnID string) error
}

type eventEmitter interface {
	Emit(ctx context.Context, event model.Event)
}

// turnStateSink records turn.start/finish markers before forwarding events to
// the UI bus. A failed marker write is logged but never fails the turn; a
// stale marker only causes a conservative "interrupted" status next startup.
type turnStateSink struct {
	next   eventEmitter
	store  turnStateStore
	logger *slog.Logger
	// turns is optional; the resident Runtime uses it to count terminal turn
	// states for /local/metrics.
	turns *kernel.TurnCounters
}

func (s *turnStateSink) Emit(ctx context.Context, event model.Event) {
	switch event.Type {
	case model.EventTurnStarted:
		if event.TurnID != "" && event.SessionID != "" {
			s.write(event, true)
		}
	case model.EventTurnFinished:
		if event.TurnID != "" {
			s.write(event, false)
		}
		s.turns.Observe(event.Status)
	}
	if s.next != nil {
		s.next.Emit(ctx, event)
	}
}

func (s *turnStateSink) write(event model.Event, mark bool) {
	if s.store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), turnMarkerTimeout)
	defer cancel()
	var err error
	if mark {
		err = s.store.MarkTurnRunning(ctx, event.TurnID, event.SessionID)
	} else {
		err = s.store.ClearTurnRunning(ctx, event.TurnID)
	}
	if err == nil || s.logger == nil {
		return
	}
	s.logger.Warn("record turn state",
		observability.Component("app.turnstate"),
		observability.SessionID(event.SessionID),
		observability.TurnID(event.TurnID),
		observability.Err(err))
}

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
	return state.ContractRef()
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
	var delivery *model.TurnDelivery
	if input.Delivery != nil {
		delivery = &model.TurnDelivery{Target: model.TurnDeliveryTarget{
			Channel: input.Delivery.Channel, Account: input.Delivery.Account,
			Peer: input.Delivery.Peer, Thread: input.Delivery.Thread,
			ReplyTo: input.Delivery.ReplyTo, PrincipalID: input.Delivery.PrincipalID,
			BindingID: input.Delivery.BindingID,
		}}
	}
	submitted, queueID, err := s.runtime.submitContent(ctx, key, input.Text, parts,
		input.Queue, input.QueueID, delivery)
	if err != nil {
		return contract.Submission{}, err
	}
	return contract.Submission{Key: submitted.Key, ID: submitted.SessionID,
		Queued: submitted.Queued, QueueID: queueID}, nil
}

func (s contractSessionService) Subscribe(ctx context.Context, key string) (contract.EventStream, error) {
	internal, err := s.SubscribeInternal(ctx, key)
	if err != nil {
		return nil, err
	}
	return kernel.NewPublicEventStream(internal), nil
}

// SubscribeInternal exposes the runtime's internal segment identity to
// trusted delivery adapters without serializing it on public streams.
func (s contractSessionService) SubscribeInternal(ctx context.Context, key string) (contract.InternalEventStream, error) {
	stream, err := s.runtime.Subscribe(ctx, key)
	if err != nil {
		return nil, err
	}
	return kernel.NewInternalEventStream(stream), nil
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
	result, err := s.runtime.resumeSession(ctx, identifier, request)
	key, sessionID := result.SessionKey, result.SessionID
	if err != nil {
		return contract.SessionRef{}, err
	}
	return s.refForKey(ctx, key, sessionID, ""), nil
}

func (s contractSessionService) Fork(ctx context.Context, identifier string, request contract.ForkRequest) (contract.SessionRef, error) {
	result, err := s.runtime.forkSession(ctx, identifier, request)
	key, sessionID := result.SessionKey, result.SessionID
	if err != nil {
		return contract.SessionRef{}, err
	}
	return s.refForKey(ctx, key, sessionID, ""), nil
}

func (s contractSessionService) Archive(ctx context.Context, identifier string, request contract.ArchiveRequest) (contract.SessionRef, error) {
	result, err := s.runtime.archiveSession(ctx, identifier, request)
	key, sessionID := result.SessionKey, result.SessionID
	if err != nil {
		return contract.SessionRef{}, err
	}
	ref := s.refForKey(ctx, key, sessionID, "")
	ref.Archived = true
	return ref, nil
}

func (s contractSessionService) Unarchive(ctx context.Context, identifier string) (contract.SessionRef, error) {
	result, err := s.runtime.unarchiveSession(ctx, identifier)
	key, sessionID := result.SessionKey, result.SessionID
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
