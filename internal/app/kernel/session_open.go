package kernel

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"shelton/internal/model"
	"shelton/internal/observability"
)

type WorkspaceResolveSpec struct {
	GetConversation  func(ctx context.Context, id string) (model.Conversation, error)
	DefaultWorkspace string
	Resolve          func(raw string) (string, error)
}

func ResolveWorkspaceForConversation(ctx context.Context, conversationID string, spec WorkspaceResolveSpec) (string, error) {
	conversation, err := spec.GetConversation(ctx, conversationID)
	if err != nil {
		return "", err
	}
	raw := strings.TrimSpace(conversation.Metadata[model.ConversationMetadataWorkspace])
	if raw == "" {
		return spec.DefaultWorkspace, nil
	}
	resolved, err := spec.Resolve(raw)
	if err != nil {
		return "", model.WrapErrorf(model.CodeInvalidInput, "app.runtime.workspace", err,
			"persisted workspace %q", raw)
	}
	return resolved, nil
}

type CreateConversationSpec struct {
	NewID               func(prefix string) (string, error)
	CreateConversation  func(ctx context.Context, conversation model.Conversation) error
	CreateSession       func(ctx context.Context, session model.Session) error
	AuditSessionStarted func(session model.Session)
}

func CreateConversation(ctx context.Context, modelSpec string, now time.Time, parentSessionID, workspace string,
	spec CreateConversationSpec,
) (string, string, error) {
	conversationID, err := spec.NewID("conv")
	if err != nil {
		return "", "", err
	}
	conversation := model.Conversation{
		ID: conversationID, Kind: model.ConversationCLI, CreatedAt: now, UpdatedAt: now,
	}
	if workspace = strings.TrimSpace(workspace); workspace != "" {
		conversation.Metadata = map[string]string{model.ConversationMetadataWorkspace: workspace}
	}
	if err := spec.CreateConversation(ctx, conversation); err != nil {
		return "", "", err
	}
	sessionID, err := spec.NewID("sess")
	if err != nil {
		return "", "", err
	}
	created := model.Session{
		ID: sessionID, ConversationID: conversationID, ParentSessionID: parentSessionID,
		Source: model.SourceCLI, Model: modelSpec, Status: model.SessionActive, StartedAt: now,
	}
	if err := spec.CreateSession(ctx, created); err != nil {
		return "", "", err
	}
	if spec.AuditSessionStarted != nil {
		spec.AuditSessionStarted(created)
	}
	return conversationID, sessionID, nil
}

type ResolveActiveSegmentSpec struct {
	GetSession          func(ctx context.Context, id string) (model.Session, error)
	ReactivateSession   func(ctx context.Context, id string) (model.Session, error)
	ActiveSession       func(ctx context.Context, conversationID string) (model.Session, error)
	BindSession         func(ctx context.Context, binding Binding) error
	CreateSession       func(ctx context.Context, session model.Session) error
	AuditSessionStarted func(session model.Session)
	NewID               func(prefix string) (string, error)
	DefaultModel        func() string
	Logger              *slog.Logger
}

func ResolveActiveSegment(ctx context.Context, binding Binding, spec ResolveActiveSegmentSpec) (model.Session, error) {
	stored, err := spec.GetSession(ctx, binding.ActiveSessionID)
	if err == nil {
		switch stored.Status {
		case model.SessionActive:
			return stored, nil
		case model.SessionInterrupted:
			reactivated, reactivateErr := spec.ReactivateSession(ctx, stored.ID)
			if reactivateErr != nil {
				return model.Session{}, reactivateErr
			}
			if spec.Logger != nil {
				spec.Logger.Info("reopened interrupted session",
					observability.Component("app.runtime"),
					observability.SessionID(reactivated.ID))
			}
			return reactivated, nil
		}
	}
	if err != nil && !model.IsCode(err, model.CodeNotFound) {
		return model.Session{}, err
	}
	active, activeErr := spec.ActiveSession(ctx, binding.ConversationID)
	if activeErr == nil {
		if active.ID == binding.ActiveSessionID {
			return active, nil
		}
		if err := spec.BindSession(ctx, Binding{
			SessionKey: binding.SessionKey, ConversationID: binding.ConversationID,
			ActiveSessionID: active.ID, UserID: binding.UserID, UpdatedAt: time.Now().UTC(),
		}); err != nil {
			return model.Session{}, err
		}
		return active, nil
	}
	if !model.IsCode(activeErr, model.CodeNotFound) {
		return model.Session{}, activeErr
	}
	now := time.Now().UTC()
	sessionID, err := spec.NewID("sess")
	if err != nil {
		return model.Session{}, err
	}
	created := model.Session{
		ID: sessionID, ConversationID: binding.ConversationID, ParentSessionID: binding.ActiveSessionID,
		Source: model.SourceCLI, Model: spec.DefaultModel(), Status: model.SessionActive, StartedAt: now,
	}
	if err := spec.CreateSession(ctx, created); err != nil {
		return model.Session{}, err
	}
	if spec.AuditSessionStarted != nil {
		spec.AuditSessionStarted(created)
	}
	if err := spec.BindSession(ctx, Binding{
		SessionKey: binding.SessionKey, ConversationID: binding.ConversationID,
		ActiveSessionID: created.ID, UserID: binding.UserID, UpdatedAt: now,
	}); err != nil {
		return model.Session{}, err
	}
	return created, nil
}

type OpenSessionPlan struct {
	Key            string
	ConversationID string
	SessionID      string
	ModelSpec      string
	Workspace      string
}

type OpenPlanSpec struct {
	Binding                  func(ctx context.Context, key string) (Binding, error)
	GetConversation          func(ctx context.Context, id string) (model.Conversation, error)
	CreateConversation       func(ctx context.Context, modelSpec string, now time.Time, parent, workspace string) (string, string, error)
	ResolveActiveSegment     func(ctx context.Context, binding Binding) (model.Session, error)
	WorkspaceForConversation func(ctx context.Context, conversationID string) (string, error)
	BindSession              func(ctx context.Context, binding Binding) error
	DefaultWorkspace         string
	DefaultModel             func() string
	SameWorkspace            func(a, b string) bool
	Now                      func() time.Time
}

func PlanOpenSession(ctx context.Context, key, requestedWorkspace string, spec OpenPlanSpec) (OpenSessionPlan, error) {
	binding, err := spec.Binding(ctx, key)
	if err != nil {
		if !model.IsCode(err, model.CodeNotFound) {
			return OpenSessionPlan{}, err
		}
		workspace := strings.TrimSpace(requestedWorkspace)
		if workspace == "" {
			workspace = spec.DefaultWorkspace
		}
		now := spec.Now()
		modelSpec := spec.DefaultModel()
		conversationID, sessionID, err := spec.CreateConversation(ctx, modelSpec, now, "", workspace)
		if err != nil {
			return OpenSessionPlan{}, err
		}
		if err := spec.BindSession(ctx, Binding{
			SessionKey: key, ConversationID: conversationID, ActiveSessionID: sessionID, UpdatedAt: now,
		}); err != nil {
			return OpenSessionPlan{}, err
		}
		return OpenSessionPlan{Key: key, ConversationID: conversationID, SessionID: sessionID,
			ModelSpec: modelSpec, Workspace: workspace}, nil
	}
	conversation, err := spec.GetConversation(ctx, binding.ConversationID)
	if err != nil {
		return OpenSessionPlan{}, err
	}
	if conversation.ArchivedAt != nil {
		return OpenSessionPlan{}, model.NewError(model.CodeConflict, "app.runtime.archived_session",
			"conversation is archived; unarchive it before chatting")
	}
	active, err := spec.ResolveActiveSegment(ctx, binding)
	if err != nil {
		return OpenSessionPlan{}, err
	}
	workspace, err := spec.WorkspaceForConversation(ctx, binding.ConversationID)
	if err != nil {
		return OpenSessionPlan{}, err
	}
	if requested := strings.TrimSpace(requestedWorkspace); requested != "" && !spec.SameWorkspace(requested, workspace) {
		return OpenSessionPlan{}, model.NewError(model.CodeConflict, "app.runtime.workspace",
			"the session is already bound to a different workspace")
	}
	modelSpec := strings.TrimSpace(active.Model)
	if modelSpec == "" {
		modelSpec = spec.DefaultModel()
	}
	return OpenSessionPlan{Key: key, ConversationID: binding.ConversationID, SessionID: active.ID,
		ModelSpec: modelSpec, Workspace: workspace}, nil
}
