package app

import (
	"context"
	"errors"
	"reflect"
	"shelton/internal/app/kernel"
	"shelton/internal/approval"
	"shelton/internal/config"
	"shelton/internal/contract"
	"shelton/internal/localapi"
	"shelton/internal/model"
	"shelton/internal/observability"
	"strings"
	"time"
)

type sessionState = kernel.SessionState

func (r *Runtime) resolveSessionState(ctx context.Context, identifier string) (sessionState, error) {
	return r.sessionLifecycle.ResolveState(ctx, identifier)
}

func (r *Runtime) activeSessionState(ctx context.Context, key string) (sessionState, error) {
	return r.core.ActiveSessionState(ctx, key, r.session, func() []approval.Request {
		if r.approvals == nil {
			return nil
		}
		return r.approvals.Pending()
	})
}

// Session resolver helpers keep all direct store lookups out of the contract
// services and entry adapters.
func (r *Runtime) sessionBinding(ctx context.Context, key string) (kernel.Binding, error) {
	return r.sessionLifecycle.Binding(ctx, key)
}
func (r *Runtime) sessionRecord(ctx context.Context, id string) (model.Session, error) {
	return r.sessionLifecycle.Record(ctx, id)
}
func (r *Runtime) sessionConversation(ctx context.Context, id string) (model.Conversation, error) {
	return r.sessionLifecycle.Conversation(ctx, id)
}
func (r *Runtime) sessionStableID(ctx context.Context, conversationID string) (string, error) {
	return r.sessionLifecycle.StableID(ctx, conversationID)
}
func (r *Runtime) sessionStableEventID(ctx context.Context, sessionID, conversationID string) (string, error) {
	return r.sessionLifecycle.StableEventID(ctx, sessionID, conversationID)
}
func (r *Runtime) sessionPublicID(ctx context.Context, identifier string) (string, error) {
	return r.sessionLifecycle.PublicID(ctx, identifier)
}
func (r *Runtime) sessionMessages(ctx context.Context, sessionID string) ([]model.Message, error) {
	return r.sessionLifecycle.Messages(ctx, sessionID)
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

// ContractSessionService returns the internal SessionService implementation.
func (r *Runtime) ContractSessionService() contract.SessionService {
	return kernel.NewContractSessionService(kernel.ContractSessionDeps{
		ResolveState: r.resolveSessionState,
		ActiveState:  r.activeSessionState,
		OpenState: func(ctx context.Context, key, workspace string) (kernel.SessionState, error) {
			if _, err := r.OpenSession(ctx, key, workspace); err != nil {
				return kernel.SessionState{}, err
			}
			return r.activeSessionState(ctx, key)
		},
		SubmitRaw: func(ctx context.Context, key, text string, parts []model.ContentPart,
			queue bool, queueID string, delivery *model.TurnDelivery) (contract.Submission, error) {
			submitted, qid, err := r.submitContent(ctx, key, text, parts, queue, queueID, delivery)
			if err != nil {
				return contract.Submission{}, err
			}
			return contract.Submission{Key: submitted.Key, ID: submitted.SessionID,
				Queued: submitted.Queued, QueueID: qid}, nil
		},
		Subscribe: r.Subscribe,
		Stop:      r.Interrupt,
		Messages: func(ctx context.Context, identifier string, limit int) (contract.Messages, error) {
			page, err := r.Messages(ctx, identifier, limit)
			if err != nil {
				return contract.Messages{}, err
			}
			out := contract.Messages{ID: page.SessionID, Messages: make([]contract.Message, 0, len(page.Messages))}
			for _, item := range page.Messages {
				out.Messages = append(out.Messages, contract.Message{ID: item.ID, Role: item.Role,
					Text: item.Text, HasToolCalls: item.HasToolCalls, CreatedAt: item.CreatedAt})
			}
			return out, nil
		},
		MessagesRaw: r.sessionMessages,
		Compact: func(ctx context.Context, key string) (string, error) {
			commands, err := r.contractCommandPlane()
			if err != nil {
				return "", err
			}
			response, err := commands.Command(ctx, key, "/compact", false)
			if err != nil {
				return "", err
			}
			return response.Text, nil
		},
		Resume:       r.resumeSession,
		Fork:         r.forkSession,
		Archive:      r.archiveSession,
		Unarchive:    r.unarchiveSession,
		Binding:      r.sessionBinding,
		Record:       r.sessionRecord,
		Conversation: r.sessionConversation,
		StableID:     r.sessionStableID,
	})
}

// ContractCommandService returns the internal CommandService implementation.
func (r *Runtime) ContractCommandService() contract.CommandService {
	return kernel.NewContractCommandService(runtimeCommandPlaneProvider{runtime: r}, r.sessionLifecycle)
}

// ContractModelService returns the internal ModelService implementation.
func (r *Runtime) ContractModelService() contract.ModelService {
	return kernel.NewContractModelService(kernel.ModelServiceDeps{
		Catalog: func(ctx context.Context) (contract.ModelCatalog, error) {
			catalog, err := r.ModelCatalog(ctx)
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
		},
		State: r.contractModelState,
		Switch: func(ctx context.Context, key, modelSpec string) error {
			_, err := r.SwitchModel(ctx, key, modelSpec)
			return err
		},
	})
}

var _ = errors.New

func pendingViewsToContract(views []kernel.PendingApprovalView) []contract.PendingApproval {
	out := make([]contract.PendingApproval, 0, len(views))
	for _, view := range views {
		out = append(out, contract.PendingApproval{ID: view.ID, ToolName: view.ToolName, Command: view.Command})
	}
	return out
}
