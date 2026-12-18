package kernel

import (
	"context"
	"sort"
	"strings"
	"time"

	"shelton/internal/config"
	"shelton/internal/model"
)

type ModelInfo struct {
	ID, Provider, Model, DisplayName                                                       string
	ContextWindow, MaxOutputTokens                                                         int
	SupportsTools, SupportsVision, SupportsReasoning, SupportsStreaming, Priced, Available bool
}

type ModelCatalogView struct {
	Default string
	Models  []ModelInfo
}

// BuildModelCatalog collects configured model specs and orders default first.
func BuildModelCatalog(cfg *config.Config, info func(spec string) ModelInfo) ModelCatalogView {
	if cfg == nil || info == nil {
		return ModelCatalogView{}
	}
	specs := make(map[string]bool)
	add := func(spec string) {
		if spec = strings.TrimSpace(spec); spec != "" {
			specs[spec] = true
		}
	}
	defaultSpec := strings.TrimSpace(cfg.Model.Default)
	add(defaultSpec)
	for _, spec := range cfg.Model.Fallbacks {
		add(spec)
	}
	for spec := range cfg.Model.Metadata {
		add(spec)
	}
	for spec := range cfg.Model.Pricing {
		add(spec)
	}
	for _, aux := range cfg.Auxiliary {
		add(aux.Model)
		for _, spec := range aux.Fallbacks {
			add(spec)
		}
	}
	items := make([]ModelInfo, 0, len(specs))
	for spec := range specs {
		items = append(items, info(spec))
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
	return ModelCatalogView{Default: defaultSpec, Models: items}
}

type SessionStatusSnapshot struct {
	SessionID, Model, State string
	Queued                  int
}

type ModelStateSpec struct {
	Key             string
	Status          func(ctx context.Context, key string) (SessionStatusSnapshot, error)
	ActiveSegment   func(ctx context.Context, key string) (string, error)
	Binding         func(ctx context.Context, key string) (Binding, error)
	GetSession      func(ctx context.Context, id string) (model.Session, error)
	StableID        func(ctx context.Context, conversationID string) (string, error)
	GetConversation func(ctx context.Context, id string) (model.Conversation, error)
	DefaultModel    func() string
	Info            func(spec string) ModelInfo
	LatestUsage     func(ctx context.Context, sessionID string) (model.UsageRecord, error)
}

type ModelStateView struct {
	Model, SessionID, Provider, Source string
	Busy, Archived                     bool
	ModelInfo                          *ModelInfo
	LastTurn                           *ModelLastTurn
}

type ModelLastTurn struct {
	RequestedModel, ActualProvider, ActualModel string
	FallbackUsed                                bool
	CompletedAt                                 string
}

func sameModelSpec(info ModelInfo, providerName, modelName string) bool {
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

// ReadSessionModelState produces the neutral model-state projection for a key.
func ReadSessionModelState(ctx context.Context, spec ModelStateSpec) (ModelStateView, error) {
	if spec.Status == nil {
		return ModelStateView{}, model.NewError(model.CodeInternal, "app.model_state", "runtime is not configured")
	}
	status, statusErr := spec.Status(ctx, spec.Key)
	response := ModelStateView{Source: "session"}
	activeSessionID := ""
	if statusErr == nil {
		response.SessionID = status.SessionID
		activeSessionID = status.SessionID
		if spec.ActiveSegment != nil {
			if segment, segErr := spec.ActiveSegment(ctx, spec.Key); segErr == nil {
				activeSessionID = segment
			}
		}
		response.Model = status.Model
		response.Busy = status.State != "idle" || status.Queued > 0
	} else {
		binding, bindErr := spec.Binding(ctx, spec.Key)
		if bindErr != nil {
			return ModelStateView{}, statusErr
		}
		stored, sessionErr := spec.GetSession(ctx, binding.ActiveSessionID)
		if sessionErr != nil {
			return ModelStateView{}, statusErr
		}
		publicID, stableErr := spec.StableID(ctx, binding.ConversationID)
		if stableErr != nil {
			return ModelStateView{}, statusErr
		}
		response.SessionID = publicID
		activeSessionID = stored.ID
		response.Model = stored.Model
		if spec.GetConversation != nil {
			if conversation, convErr := spec.GetConversation(ctx, binding.ConversationID); convErr == nil {
				response.Archived = conversation.ArchivedAt != nil
			}
		}
	}
	if strings.TrimSpace(response.Model) == "" && spec.DefaultModel != nil {
		response.Model = strings.TrimSpace(spec.DefaultModel())
		response.Source = "default"
	}
	if spec.Info != nil {
		info := spec.Info(response.Model)
		response.Provider = info.Provider
		response.ModelInfo = &info
	}
	if activeSessionID == "" {
		activeSessionID = response.SessionID
	}
	if spec.LatestUsage != nil {
		if record, err := spec.LatestUsage(ctx, activeSessionID); err == nil {
			actual := strings.TrimSpace(record.Model)
			if record.Provider != "" && actual != "" {
				actual = record.Provider + "/" + actual
			}
			var info ModelInfo
			if response.ModelInfo != nil {
				info = *response.ModelInfo
			}
			response.LastTurn = &ModelLastTurn{
				RequestedModel: response.Model, ActualProvider: record.Provider,
				ActualModel:  actual,
				FallbackUsed: actual != "" && !sameModelSpec(info, record.Provider, record.Model),
				CompletedAt:  record.CreatedAt.UTC().Format(time.RFC3339),
			}
		}
	}
	return response, nil
}
