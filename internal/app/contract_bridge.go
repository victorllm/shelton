package app

import (
	"context"
	"encoding/json"
	"sync"

	"shelton/internal/contract"
	"shelton/internal/localapi"
	"shelton/internal/model"
)

func (r *Runtime) contractResume(ctx context.Context, identifier, key string, switchKey bool) (string, string, error) {
	result, err := r.ResumeSession(ctx, identifier, localapi.SessionResumeRequest{Key: key, Switch: switchKey})
	if err != nil {
		return "", "", err
	}
	return result.SessionKey, result.SessionID, nil
}

func (r *Runtime) contractFork(ctx context.Context, identifier, key, title, before string) (string, string, error) {
	result, err := r.ForkSession(ctx, identifier, localapi.SessionForkRequest{Key: key, Title: title, BeforeMessageID: before})
	if err != nil {
		return "", "", err
	}
	return result.SessionKey, result.SessionID, nil
}

func (r *Runtime) contractArchive(ctx context.Context, identifier, reason string) (string, string, error) {
	result, err := r.ArchiveSession(ctx, identifier, localapi.SessionArchiveRequest{Reason: reason})
	if err != nil {
		return "", "", err
	}
	return result.SessionKey, result.SessionID, nil
}

func (r *Runtime) contractUnarchive(ctx context.Context, identifier string) (string, string, error) {
	result, err := r.UnarchiveSession(ctx, identifier)
	if err != nil {
		return "", "", err
	}
	return result.SessionKey, result.SessionID, nil
}

func (r *Runtime) contractModelState(ctx context.Context, key string) (contract.ModelState, error) {
	state, err := r.SessionModelState(ctx, key)
	if err != nil {
		return contract.ModelState{}, err
	}
	return convertModelState(state), nil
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

type internalEventStream struct {
	inner   localapi.EventStream
	out     chan contract.InternalEvent
	done    chan struct{}
	closeCh chan struct{}
	once    sync.Once
	errMu   sync.Mutex
	err     error
	resolve func(model.Event) string
}

func newInternalEventStream(inner localapi.EventStream, resolve func(model.Event) string) *internalEventStream {
	stream := &internalEventStream{inner: inner, out: make(chan contract.InternalEvent, 64),
		done: make(chan struct{}), closeCh: make(chan struct{}), resolve: resolve}
	go stream.copy()
	return stream
}

func (r *Runtime) contractSubscribeInternal(ctx context.Context, key string,
	resolve func(model.Event) string,
) (contract.InternalEventStream, error) {
	stream, err := r.Subscribe(ctx, key)
	if err != nil {
		return nil, err
	}
	return newInternalEventStream(stream, resolve), nil
}

func (s *internalEventStream) copy() {
	defer close(s.out)
	defer close(s.done)
	cache := make(map[string]string)
	for event := range s.inner.Events() {
		converted := convertInternalEvent(event)
		if converted.ID == "" && event.StableSessionID != "" {
			converted.ID = event.StableSessionID
		}
		if converted.ID == "" && s.resolve != nil && (event.SessionID != "" || event.ConversationID != "") {
			cacheKey := event.SessionID + "\x00" + event.ConversationID
			if id, ok := cache[cacheKey]; ok {
				converted.ID = id
			} else if id := s.resolve(event); id != "" {
				cache[cacheKey] = id
				converted.ID = id
			}
		}
		select {
		case s.out <- converted:
		case <-s.closeCh:
			s.errMu.Lock()
			s.err = context.Canceled
			s.errMu.Unlock()
			return
		}
	}
}

func (s *internalEventStream) Events() <-chan contract.InternalEvent { return s.out }
func (s *internalEventStream) Err() error {
	s.errMu.Lock()
	defer s.errMu.Unlock()
	return s.err
}
func (s *internalEventStream) Close() {
	s.once.Do(func() {
		close(s.closeCh)
		s.inner.Close()
		<-s.done
	})
}

func convertInternalEvent(event model.Event) contract.InternalEvent {
	out := contract.InternalEvent{
		Event: contract.Event{
			ID:   event.StableSessionID,
			Type: string(event.Type), TurnID: event.TurnID,
			ToolCallID: event.ToolCallID, ToolName: event.ToolName, Text: event.Text,
			Status: event.Status, Data: append([]byte(nil), event.Data...),
			Usage: event.Usage, Error: event.Error, CreatedAt: event.At,
		},
		SegmentID:      event.SessionID,
		ConversationID: event.ConversationID,
	}
	if len(event.Data) > 0 {
		var payload struct {
			ApprovalID string `json:"approval_id"`
		}
		_ = json.Unmarshal(event.Data, &payload)
		out.ApprovalID = payload.ApprovalID
	}
	return out
}

func pendingContractFromLocal(items []localapi.PendingApproval) []contract.PendingApproval {
	out := make([]contract.PendingApproval, 0, len(items))
	for _, item := range items {
		out = append(out, contract.PendingApproval{ID: item.ID, ToolName: item.ToolName, Command: item.Command})
	}
	return out
}
