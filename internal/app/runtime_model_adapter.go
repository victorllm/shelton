package app

import (
	"context"
	"fmt"
	"strings"
	"time"

	"shelton/internal/app/kernel"
	"shelton/internal/contract"
	"shelton/internal/localapi"
	"shelton/internal/model"
	"shelton/internal/observability"
)

// runtime_model_adapter.go concentrates provider/router and localapi model DTO adapters.

func (r *Runtime) recordModelChange(sessionID, conversationID, from, to string) {
	if r.audit == nil {
		return
	}
	r.audit.Write(observability.AuditEvent{
		Time:           time.Now().UTC(),
		Type:           "session.model.changed",
		SessionID:      sessionID,
		ConversationID: conversationID,
		Detail:         fmt.Sprintf("from=%s to=%s", from, to),
	})
}

// ModelCatalog implements localapi.ModelCatalogRuntime.
func (r *Runtime) ModelCatalog(ctx context.Context) (localapi.ModelCatalogResponse, error) {
	if err := ctx.Err(); err != nil {
		return localapi.ModelCatalogResponse{}, model.WrapError(model.CodeCanceled, "app.model_catalog", err)
	}
	if r == nil || r.config() == nil || r.router == nil {
		return localapi.ModelCatalogResponse{}, model.NewError(model.CodeInternal, "app.model_catalog", "runtime is not configured")
	}
	view := kernel.BuildModelCatalog(r.config(), func(spec string) kernel.ModelInfo {
		info := r.modelInfoForSpec(spec)
		return kernel.ModelInfo{ID: info.ID, Provider: info.Provider, Model: info.Model,
			DisplayName: info.DisplayName, ContextWindow: info.ContextWindow, MaxOutputTokens: info.MaxOutputTokens,
			SupportsTools: info.SupportsTools, SupportsVision: info.SupportsVision,
			SupportsReasoning: info.SupportsReasoning, SupportsStreaming: info.SupportsStreaming,
			Priced: info.Priced, Available: info.Available}
	})
	items := make([]localapi.ModelInfo, 0, len(view.Models))
	for _, info := range view.Models {
		items = append(items, localapi.ModelInfo{ID: info.ID, Provider: info.Provider, Model: info.Model,
			DisplayName: info.DisplayName, ContextWindow: info.ContextWindow, MaxOutputTokens: info.MaxOutputTokens,
			SupportsTools: info.SupportsTools, SupportsVision: info.SupportsVision,
			SupportsReasoning: info.SupportsReasoning, SupportsStreaming: info.SupportsStreaming,
			Priced: info.Priced, Available: info.Available})
	}
	return localapi.ModelCatalogResponse{Default: view.Default, Models: items}, nil
}

func (r *Runtime) modelInfoForSpec(spec string) localapi.ModelInfo {
	info := localapi.ModelInfo{ID: spec, Model: spec}
	target, err := r.router.Resolve(spec)
	if err != nil {
		if providerName, modelName, ok := strings.Cut(spec, "/"); ok {
			info.Provider, info.Model = providerName, modelName
		}
		return info
	}
	info.Provider = target.ProviderName
	info.Model = target.Model
	info.Available = true
	info.ContextWindow = target.Info.ContextWindow
	info.MaxOutputTokens = target.Info.MaxOutputTokens
	info.SupportsTools = target.Info.SupportsTools
	info.SupportsVision = target.Info.SupportsVision
	info.SupportsReasoning = target.Info.SupportsReasoning
	info.SupportsStreaming = target.Info.SupportsStreaming
	info.Priced = target.Info.Pricing != nil
	info.DisplayName = target.Info.ID
	if info.DisplayName == "" {
		info.DisplayName = spec
	}
	return info
}

// SessionModelState implements localapi.SessionModelStateRuntime.
func (r *Runtime) SessionModelState(ctx context.Context, key string) (localapi.SessionModelResponse, error) {
	view, err := kernel.ReadSessionModelState(ctx, kernel.ModelStateSpec{
		Key: key,
		Status: func(ctx context.Context, key string) (kernel.SessionStatusSnapshot, error) {
			status, err := r.SessionStatus(ctx, key)
			if err != nil {
				return kernel.SessionStatusSnapshot{}, err
			}
			return kernel.SessionStatusSnapshot{SessionID: status.SessionID, Model: status.Model,
				State: status.State, Queued: status.Queued}, nil
		},
		ActiveSegment: func(ctx context.Context, key string) (string, error) {
			segment, err := r.store.ActiveSegment(ctx, key)
			if err != nil {
				return "", err
			}
			return segment.ID, nil
		},
		Binding: func(ctx context.Context, key string) (kernel.Binding, error) {
			binding, err := r.store.Binding(ctx, key)
			if err != nil {
				return kernel.Binding{}, err
			}
			return toKernelBinding(binding), nil
		},
		GetSession:      r.store.GetSession,
		StableID:        r.store.StableSessionID,
		GetConversation: r.store.GetConversation,
		DefaultModel:    func() string { return r.config().Model.Default },
		Info: func(spec string) kernel.ModelInfo {
			info := r.modelInfoForSpec(spec)
			return kernel.ModelInfo{ID: info.ID, Provider: info.Provider, Model: info.Model,
				DisplayName: info.DisplayName, ContextWindow: info.ContextWindow, MaxOutputTokens: info.MaxOutputTokens,
				SupportsTools: info.SupportsTools, SupportsVision: info.SupportsVision,
				SupportsReasoning: info.SupportsReasoning, SupportsStreaming: info.SupportsStreaming,
				Priced: info.Priced, Available: info.Available}
		},
		LatestUsage: r.store.LatestUsage,
	})
	if err != nil {
		return localapi.SessionModelResponse{}, err
	}
	response := localapi.SessionModelResponse{Model: view.Model, SessionID: view.SessionID,
		Provider: view.Provider, Source: view.Source, Busy: view.Busy, Archived: view.Archived}
	if view.ModelInfo != nil {
		info := view.ModelInfo
		response.ModelInfo = &localapi.ModelInfo{ID: info.ID, Provider: info.Provider, Model: info.Model,
			DisplayName: info.DisplayName, ContextWindow: info.ContextWindow, MaxOutputTokens: info.MaxOutputTokens,
			SupportsTools: info.SupportsTools, SupportsVision: info.SupportsVision,
			SupportsReasoning: info.SupportsReasoning, SupportsStreaming: info.SupportsStreaming,
			Priced: info.Priced, Available: info.Available}
	}
	if view.LastTurn != nil {
		response.LastTurn = &localapi.SessionModelLastTurn{RequestedModel: view.LastTurn.RequestedModel,
			ActualProvider: view.LastTurn.ActualProvider, ActualModel: view.LastTurn.ActualModel,
			FallbackUsed: view.LastTurn.FallbackUsed, CompletedAt: view.LastTurn.CompletedAt}
	}
	return response, nil
}

func (r *Runtime) contractModelState(ctx context.Context, key string) (contract.ModelState, error) {
	state, err := r.SessionModelState(ctx, key)
	if err != nil {
		return contract.ModelState{}, err
	}
	return convertModelState(state), nil
}
