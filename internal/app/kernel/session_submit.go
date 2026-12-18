package kernel

import (
	"context"
	"strings"
	"time"

	"shelton/internal/agent"
	"shelton/internal/model"
)

type SubmitSessionSpec struct {
	Key         string
	Text        string
	Attachments []model.ContentPart
	Queue       bool
	QueueID     string
	Delivery    *model.TurnDelivery

	ResolveSession     func(ctx context.Context, key string) (*SessionRuntimeState, error)
	ExpandSkill        func(ctx context.Context, text string) (string, error)
	RefreshTools       func(ctx context.Context, state *SessionRuntimeState) error
	CheckOperation     func(op, key string, state *SessionRuntimeState) error
	StableSessionID    func(ctx context.Context, conversationID string) (string, error)
	Settings           func() *Settings
	NewID              func(prefix string) (string, error)
	Now                func() time.Time
	AcceptDelivery     func(ctx context.Context, message model.SessionQueueMessage, delivery model.TurnDelivery) error
	TransitionDelivery func(ctx context.Context, id string, from, to model.TurnDeliveryState, update model.TurnDeliveryUpdate, at time.Time) error
}

type SubmitSessionResult struct {
	Key       string
	SessionID string
	QueueID   string
	Queued    bool
}

func SubmitSession(ctx context.Context, spec SubmitSessionSpec,
	attachmentsEnabled bool, maxAttachments int,
) (SubmitSessionResult, error) {
	managed, err := spec.ResolveSession(ctx, spec.Key)
	if err != nil {
		return SubmitSessionResult{}, err
	}
	text := strings.TrimSpace(spec.Text)
	if text == "" && len(spec.Attachments) == 0 {
		return SubmitSessionResult{}, model.NewError(model.CodeInvalidInput, "app.runtime.submit", "message text is empty")
	}
	if len(spec.Attachments) > 0 {
		if !attachmentsEnabled {
			return SubmitSessionResult{}, model.NewError(model.CodeInvalidInput, "app.runtime.submit", "attachments are disabled")
		}
		if len(spec.Attachments) > maxAttachments {
			return SubmitSessionResult{}, model.NewError(model.CodeInvalidInput, "app.runtime.submit", "too many attachments")
		}
		for index := range spec.Attachments {
			part := &spec.Attachments[index]
			if strings.TrimSpace(part.Ref) == "" {
				return SubmitSessionResult{}, model.NewError(model.CodeInvalidInput, "app.runtime.submit",
					"attachments must use a stored attachment reference")
			}
			if err := part.Validate(); err != nil {
				return SubmitSessionResult{}, model.WrapErrorf(model.CodeInvalidInput,
					"app.runtime.submit", err, "attachment %d", index+1)
			}
		}
	}
	if spec.ExpandSkill != nil {
		text, err = spec.ExpandSkill(ctx, text)
		if err != nil {
			return SubmitSessionResult{}, err
		}
	}
	if managed.IsSwitching() {
		return SubmitSessionResult{}, model.NewError(model.CodeConflict, "app.runtime.submit",
			"session is switching model or reloading skills; retry")
	}
	if spec.RefreshTools != nil {
		if err := spec.RefreshTools(ctx, managed); err != nil {
			return SubmitSessionResult{}, err
		}
	}
	managed.RLock()
	defer managed.RUnlock()
	if spec.CheckOperation != nil {
		if err := spec.CheckOperation("app.runtime.submit", spec.Key, managed); err != nil {
			return SubmitSessionResult{}, err
		}
	}
	if managed.IsSwitching() {
		return SubmitSessionResult{}, model.NewError(model.CodeConflict, "app.runtime.submit",
			"session is switching model or reloading skills; retry")
	}
	publicID, err := spec.StableSessionID(ctx, managed.ConversationID())
	if err != nil {
		return SubmitSessionResult{}, err
	}
	settings := spec.Settings()
	if settings == nil {
		settings = &Settings{}
	}
	versions := agent.AuditVersions{ConfigRevision: settings.Revision,
		ToolSnapshotVersion: managed.ToolVersion(), RuntimeStartedAt: settings.StartedAt}
	actorCtx := agent.WithAuditVersions(ctx, versions)
	queueID := spec.QueueID
	var submitErr error
	if spec.Delivery != nil {
		now := spec.Now()
		if spec.Delivery.ID == "" {
			spec.Delivery.ID, err = spec.NewID("gwd")
			if err != nil {
				return SubmitSessionResult{}, err
			}
		}
		if queueID == "" {
			queueID, err = spec.NewID("q")
			if err != nil {
				return SubmitSessionResult{}, err
			}
		}
		if spec.Delivery.CreatedAt.IsZero() {
			spec.Delivery.CreatedAt = now
		}
		spec.Delivery.UpdatedAt = now
		spec.Delivery.State = model.TurnDeliveryAccepted
		spec.Delivery.QueueMessageID = queueID
		spec.Delivery.SessionKey = managed.Key()
		spec.Delivery.ConversationID = managed.ConversationID()
		queueMessage := model.SessionQueueMessage{
			ID: queueID, SessionKey: managed.Key(), ConversationID: managed.ConversationID(),
			Text: text, Attachments: append([]model.ContentPart(nil), spec.Attachments...),
			Source: QueueSourceFor(managed.Key()), State: model.SessionQueueQueued,
			Priority: 50, CreatedAt: now,
		}
		if err := spec.AcceptDelivery(ctx, queueMessage, *spec.Delivery); err != nil {
			return SubmitSessionResult{}, err
		}
		submitErr = managed.Actor().SubmitPreparedContent(actorCtx, queueID, text, spec.Attachments)
		if submitErr != nil && spec.TransitionDelivery != nil {
			failCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			code := string(model.CodeOf(submitErr))
			summary := submitErr.Error()
			if len([]rune(summary)) > 500 {
				summary = string([]rune(summary)[:500])
			}
			_ = spec.TransitionDelivery(failCtx, spec.Delivery.ID, model.TurnDeliveryAccepted,
				model.TurnDeliveryFailed, model.TurnDeliveryUpdate{TerminalStatus: "failed", ErrorCode: code, ErrorSummary: summary}, time.Now().UTC())
			cancel()
		}
	} else if spec.Queue {
		submitErr = managed.Actor().SubmitQueuedContent(actorCtx, text, spec.Attachments)
	} else {
		submitErr = managed.Actor().SubmitContent(actorCtx, text, spec.Attachments)
	}
	if submitErr != nil {
		return SubmitSessionResult{}, submitErr
	}
	return SubmitSessionResult{Key: managed.Key(), SessionID: publicID, QueueID: queueID, Queued: spec.Queue}, nil
}
