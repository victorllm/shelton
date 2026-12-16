package app

import (
	"context"
	"sort"
	"strings"
	"time"

	"shelton/internal/contract"
	"shelton/internal/localapi"
	"shelton/internal/model"
	"shelton/internal/provider"
)

// ModelCatalog implements localapi.ModelCatalogRuntime.
func (r *Runtime) ModelCatalog(ctx context.Context) (localapi.ModelCatalogResponse, error) {
	if err := ctx.Err(); err != nil {
		return localapi.ModelCatalogResponse{}, model.WrapError(model.CodeCanceled, "app.model_catalog", err)
	}
	if r == nil || r.config() == nil || r.router == nil {
		return localapi.ModelCatalogResponse{}, model.NewError(model.CodeInternal, "app.model_catalog", "runtime is not configured")
	}
	specs := make(map[string]bool)
	add := func(spec string) {
		if spec = strings.TrimSpace(spec); spec != "" {
			specs[spec] = true
		}
	}
	defaultSpec := strings.TrimSpace(r.config().Model.Default)
	add(defaultSpec)
	for _, spec := range r.config().Model.Fallbacks {
		add(spec)
	}
	for spec := range r.config().Model.Metadata {
		add(spec)
	}
	for spec := range r.config().Model.Pricing {
		add(spec)
	}
	for _, aux := range r.config().Auxiliary {
		add(aux.Model)
		for _, spec := range aux.Fallbacks {
			add(spec)
		}
	}
	items := make([]localapi.ModelInfo, 0, len(specs))
	for spec := range specs {
		items = append(items, r.modelInfoForSpec(spec))
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].ID == defaultSpec {
			return true
		}
		if items[j].ID == defaultSpec {
			return false
		}
		if items[i].Provider != items[j].Provider {
			return items[i].Provider < items[j].Provider
		}
		return items[i].ID < items[j].ID
	})
	return localapi.ModelCatalogResponse{Default: defaultSpec, Models: items}, nil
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
	if r == nil || r.store == nil {
		return localapi.SessionModelResponse{}, model.NewError(model.CodeInternal, "app.model_state", "runtime is not configured")
	}
	status, statusErr := r.SessionStatus(ctx, key)
	response := localapi.SessionModelResponse{Source: "session"}
	activeSessionID := ""
	if statusErr == nil {
		response.SessionID = status.SessionID
		activeSessionID = status.SessionID
		if segment, segErr := r.store.ActiveSegment(ctx, key); segErr == nil {
			activeSessionID = segment.ID
		}
		response.Model = status.Model
		response.Busy = status.State != "idle" || status.Queued > 0
	} else {
		binding, bindErr := r.store.Binding(ctx, key)
		if bindErr != nil {
			return localapi.SessionModelResponse{}, statusErr
		}
		session, sessionErr := r.store.GetSession(ctx, binding.ActiveSessionID)
		if sessionErr != nil {
			return localapi.SessionModelResponse{}, statusErr
		}
		publicID, stableErr := r.store.StableSessionID(ctx, binding.ConversationID)
		if stableErr != nil {
			return localapi.SessionModelResponse{}, statusErr
		}
		response.SessionID = publicID
		activeSessionID = session.ID
		response.Model = session.Model
		if conversation, convErr := r.store.GetConversation(ctx, binding.ConversationID); convErr == nil {
			response.Archived = conversation.ArchivedAt != nil
		}
	}
	if strings.TrimSpace(response.Model) == "" && r.config() != nil {
		response.Model = strings.TrimSpace(r.config().Model.Default)
		response.Source = "default"
	}
	info := r.modelInfoForSpec(response.Model)
	response.Provider = info.Provider
	response.ModelInfo = &info
	if activeSessionID == "" {
		activeSessionID = response.SessionID
	}
	if record, err := r.store.LatestUsage(ctx, activeSessionID); err == nil {
		actual := strings.TrimSpace(record.Model)
		if record.Provider != "" && actual != "" {
			actual = record.Provider + "/" + actual
		}
		response.LastTurn = &localapi.SessionModelLastTurn{
			RequestedModel: response.Model,
			ActualProvider: record.Provider,
			ActualModel:    actual,
			FallbackUsed:   actual != "" && !sameModelSpec(info, record.Provider, record.Model),
			CompletedAt:    record.CreatedAt.UTC().Format(time.RFC3339),
		}
	}
	return response, nil
}

func sameModelSpec(info localapi.ModelInfo, providerName, modelName string) bool {
	actual := strings.TrimSpace(modelName)
	if strings.TrimSpace(providerName) != "" && actual != "" {
		actual = providerName + "/" + actual
	}
	if actual == "" {
		return true
	}
	if info.Provider != "" && info.Model != "" {
		return actual == info.Provider+"/"+info.Model || actual == info.Model
	}
	return actual == info.ID
}

var _ = provider.Target{}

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
