package localapitest

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"shelton/internal/contract"
	"shelton/internal/localapi"
	"shelton/internal/model"
)

// NewLegacyServer is the explicit test/embedding compatibility constructor.
// Production code must use localapi.NewServer with explicit contract services.
func NewLegacyServer(options localapi.Options) (*localapi.Server, error) {
	if options.Runtime == nil {
		return nil, errors.New("localapi: runtime is nil")
	}
	if options.ContractSession == nil {
		options.ContractSession = runtimeSessionAdapter{runtime: options.Runtime}
	}
	if options.ContractModel == nil {
		options.ContractModel = runtimeModelAdapter{runtime: options.Runtime}
	}
	if options.ContractCommand == nil && options.Commands != nil {
		options.ContractCommand = commandRuntimeAdapter{inner: options.Commands}
	}
	return localapi.NewServer(options)
}

// runtimeSessionAdapter keeps localapi.Runtime-only callers (old tests and embedded
// clients) on the single contract path during the v1.24 transition.
type runtimeSessionAdapter struct{ runtime localapi.Runtime }

func pendingFromLocal(items []localapi.PendingApproval) []contract.PendingApproval {
	out := make([]contract.PendingApproval, 0, len(items))
	for _, item := range items {
		out = append(out, contract.PendingApproval{ID: item.ID, ToolName: item.ToolName, Command: item.Command})
	}
	return out
}

func refFromStatus(status localapi.SessionStatus) contract.SessionRef {
	return contract.SessionRef{PendingApprovals: pendingFromLocal(status.PendingApprovals),
		ID: status.SessionID, Key: status.Key,
		Workspace: status.Workspace, Model: status.Model, Status: status.Status,
		State: status.State, QueueMode: status.QueueMode, Queued: status.Queued,
		MessageCount: status.Messages, Active: true}
}
func refFromResolve(r localapi.SessionResolve) contract.SessionRef {
	return contract.SessionRef{ID: r.SessionID, Key: r.SessionKey,
		Source: r.Source, Status: r.Status, Active: r.Active}
}
func refFromLifecycle(r localapi.SessionLifecycleResult) contract.SessionRef {
	return contract.SessionRef{ID: r.SessionID, Key: r.SessionKey,
		Archived: r.Archived, Created: r.Created, FollowedCompression: r.FollowedCompression,
		MessageCount: r.MessageCount, Active: true}
}

func (a runtimeSessionAdapter) Resolve(ctx context.Context, id string) (contract.SessionRef, error) {
	r, err := a.runtime.ResolveSession(ctx, id)
	if err != nil {
		return contract.SessionRef{}, err
	}
	return refFromResolve(r), nil
}
func (a runtimeSessionAdapter) Open(ctx context.Context, key, ws string) (contract.SessionRef, error) {
	s, err := a.runtime.OpenSession(ctx, key, ws)
	if err != nil {
		return contract.SessionRef{}, err
	}
	return refFromStatus(s), nil
}
func (a runtimeSessionAdapter) Submit(ctx context.Context, key string, input contract.SessionInput) (contract.Submission, error) {
	if len(input.Attachments) > 0 {
		if cr, ok := a.runtime.(localapi.ContentRuntime); ok {
			parts := make([]model.ContentPart, 0, len(input.Attachments))
			for _, ref := range input.Attachments {
				parts = append(parts, model.ContentPart{Type: model.ContentFile, Ref: ref})
			}
			r, err := cr.SubmitContent(ctx, key, input.Text, parts, input.Queue)
			if err != nil {
				return contract.Submission{}, err
			}
			return contract.Submission{Key: r.Key, ID: r.SessionID, Queued: r.Queued}, nil
		}
		return contract.Submission{}, model.NewError(model.CodeInvalidInput, "localapi.contract", "runtime does not support attachments")
	}
	r, err := a.runtime.Submit(ctx, key, input.Text, input.Queue)
	if err != nil {
		return contract.Submission{}, err
	}
	return contract.Submission{Key: r.Key, ID: r.SessionID, Queued: r.Queued}, nil
}
func (a runtimeSessionAdapter) Subscribe(ctx context.Context, key string) (contract.EventStream, error) {
	s, err := a.runtime.Subscribe(ctx, key)
	if err != nil {
		return nil, err
	}
	return newContractStreamAdapter(s), nil
}
func (a runtimeSessionAdapter) Stop(ctx context.Context, key string) (bool, error) {
	return a.runtime.Interrupt(ctx, key)
}
func (a runtimeSessionAdapter) Status(ctx context.Context, key string) (contract.SessionRef, error) {
	s, err := a.runtime.SessionStatus(ctx, key)
	if err != nil {
		return contract.SessionRef{}, err
	}
	return refFromStatus(s), nil
}
func (a runtimeSessionAdapter) Messages(ctx context.Context, id string, limit int) (contract.Messages, error) {
	page, err := a.runtime.Messages(ctx, id, limit)
	if err != nil {
		return contract.Messages{}, err
	}
	out := contract.Messages{ID: page.SessionID,
		Messages: make([]contract.Message, 0, len(page.Messages))}
	for _, m := range page.Messages {
		out.Messages = append(out.Messages, contract.Message{ID: m.ID, Role: m.Role, Text: m.Text, HasToolCalls: m.HasToolCalls, CreatedAt: m.CreatedAt})
	}
	return out, nil
}
func (a runtimeSessionAdapter) MessagesForSession(ctx context.Context, id string, limit int) (contract.Messages, error) {
	return a.Messages(ctx, id, limit)
}
func (a runtimeSessionAdapter) Compact(context.Context, string) (string, error) {
	return "", errors.New("localapi.contract: compact is not available on legacy runtime adapter")
}
func (a runtimeSessionAdapter) Resume(ctx context.Context, id string, req contract.ResumeRequest) (contract.SessionRef, error) {
	r, err := a.runtime.ResumeSession(ctx, id, localapi.SessionResumeRequest{Key: req.Key, Switch: req.Switch})
	if err != nil {
		return contract.SessionRef{}, err
	}
	return refFromLifecycle(r), nil
}
func (a runtimeSessionAdapter) Fork(ctx context.Context, id string, req contract.ForkRequest) (contract.SessionRef, error) {
	r, err := a.runtime.ForkSession(ctx, id, localapi.SessionForkRequest{Key: req.Key, Title: req.Title, BeforeMessageID: req.BeforeMessageID})
	if err != nil {
		return contract.SessionRef{}, err
	}
	return refFromLifecycle(r), nil
}
func (a runtimeSessionAdapter) Archive(ctx context.Context, id string, req contract.ArchiveRequest) (contract.SessionRef, error) {
	r, err := a.runtime.ArchiveSession(ctx, id, localapi.SessionArchiveRequest{Reason: req.Reason})
	if err != nil {
		return contract.SessionRef{}, err
	}
	return refFromLifecycle(r), nil
}
func (a runtimeSessionAdapter) Unarchive(ctx context.Context, id string) (contract.SessionRef, error) {
	r, err := a.runtime.UnarchiveSession(ctx, id)
	if err != nil {
		return contract.SessionRef{}, err
	}
	return refFromLifecycle(r), nil
}

type contractStreamAdapter struct {
	inner localapi.EventStream
	out   chan contract.Event
	done  chan struct{}
	once  sync.Once
}

func newContractStreamAdapter(inner localapi.EventStream) *contractStreamAdapter {
	s := &contractStreamAdapter{inner: inner, out: make(chan contract.Event, 64), done: make(chan struct{})}
	go func() {
		defer close(s.out)
		defer close(s.done)
		for e := range inner.Events() {
			ce := contract.Event{Type: string(e.Type),
				TurnID: e.TurnID, ToolCallID: e.ToolCallID,
				ToolName: e.ToolName, Text: e.Text, Status: e.Status, Data: e.Data,
				Usage: e.Usage, Error: e.Error, CreatedAt: e.At}
			if len(e.Data) > 0 {
				var p struct {
					ApprovalID string `json:"approval_id"`
				}
				_ = json.Unmarshal(e.Data, &p)
				ce.ApprovalID = p.ApprovalID
			}
			s.out <- ce
		}
	}()
	return s
}
func (s *contractStreamAdapter) Events() <-chan contract.Event { return s.out }
func (s *contractStreamAdapter) Close()                        { s.once.Do(func() { s.inner.Close(); <-s.done }) }
func (s *contractStreamAdapter) Err() error                    { return nil }

type runtimeModelAdapter struct{ runtime localapi.Runtime }

func (a runtimeModelAdapter) Catalog(ctx context.Context) (contract.ModelCatalog, error) {
	r, ok := a.runtime.(localapi.ModelCatalogRuntime)
	if !ok {
		return contract.ModelCatalog{}, model.NewError(model.CodeNotFound, "localapi.contract", "model catalog unavailable")
	}
	c, err := r.ModelCatalog(ctx)
	if err != nil {
		return contract.ModelCatalog{}, err
	}
	out := contract.ModelCatalog{Default: c.Default, Models: make([]contract.ModelInfo, 0, len(c.Models))}
	for _, m := range c.Models {
		out.Models = append(out.Models, contract.ModelInfo{ID: m.ID, Provider: m.Provider, Model: m.Model, DisplayName: m.DisplayName, ContextWindow: m.ContextWindow, MaxOutputTokens: m.MaxOutputTokens, SupportsTools: m.SupportsTools, SupportsVision: m.SupportsVision, SupportsReasoning: m.SupportsReasoning, Priced: m.Priced, Available: m.Available})
	}
	return out, nil
}
func (a runtimeModelAdapter) State(ctx context.Context, key string) (contract.ModelState, error) {
	if sr, ok := a.runtime.(localapi.SessionModelStateRuntime); ok {
		st, err := sr.SessionModelState(ctx, key)
		if err != nil {
			return contract.ModelState{}, err
		}
		return contractModelState(st), nil
	}
	st, err := a.runtime.SessionStatus(ctx, key)
	if err != nil {
		return contract.ModelState{}, err
	}
	return contract.ModelState{Model: st.Model, SessionID: st.SessionID, Busy: st.State != "idle" || st.Queued > 0, Source: "session"}, nil
}
func (a runtimeModelAdapter) Switch(ctx context.Context, key, spec string) (contract.ModelState, error) {
	r, ok := a.runtime.(localapi.ModelRuntime)
	if !ok {
		return contract.ModelState{}, model.NewError(model.CodeNotFound, "localapi.contract", "model switching unavailable")
	}
	if _, err := r.SwitchModel(ctx, key, spec); err != nil {
		return contract.ModelState{}, err
	}
	return a.State(ctx, key)
}
func contractModelState(s localapi.SessionModelResponse) contract.ModelState {
	out := contract.ModelState{Model: s.Model, SessionID: s.SessionID, Provider: s.Provider, Source: s.Source, Busy: s.Busy, Archived: s.Archived}
	if s.ModelInfo != nil {
		out.Info = &contract.ModelInfo{ID: s.ModelInfo.ID, Provider: s.ModelInfo.Provider, Model: s.ModelInfo.Model, DisplayName: s.ModelInfo.DisplayName, ContextWindow: s.ModelInfo.ContextWindow, MaxOutputTokens: s.ModelInfo.MaxOutputTokens, SupportsTools: s.ModelInfo.SupportsTools, SupportsVision: s.ModelInfo.SupportsVision, SupportsReasoning: s.ModelInfo.SupportsReasoning, Priced: s.ModelInfo.Priced, Available: s.ModelInfo.Available}
	}
	if s.LastTurn != nil {
		out.LastTurn = &contract.LastTurn{RequestedModel: s.LastTurn.RequestedModel, ActualProvider: s.LastTurn.ActualProvider, ActualModel: s.LastTurn.ActualModel, FallbackUsed: s.LastTurn.FallbackUsed, CompletedAt: s.LastTurn.CompletedAt}
	}
	return out
}

type commandRuntimeAdapter struct{ inner localapi.CommandRuntime }

func (a commandRuntimeAdapter) Execute(ctx context.Context, req contract.CommandRequest) (contract.CommandResult, error) {
	key := req.Session.Key
	if key == "" {
		key = req.Session.ID
	}
	r, err := a.inner.Command(ctx, key, req.Text, req.Queue)
	if err != nil {
		return contract.CommandResult{}, err
	}
	return contract.CommandResult{Outcome: contract.CommandOutcome(r.Outcome), Text: r.Text, Name: r.Name, Rejection: r.Rejection, ID: r.SessionID, QueueMode: r.QueueMode, Queued: r.Queued, ErrorCode: r.ErrorCode, RetryAfterMS: r.RetryAfterMS}, nil
}

var _ contract.SessionService = runtimeSessionAdapter{}
var _ contract.ModelService = runtimeModelAdapter{}
var _ contract.CommandService = commandRuntimeAdapter{}
var _ = strings.TrimSpace
var _ = time.Now
