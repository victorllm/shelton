package gatewaycp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"shelton/internal/app/localplane"
	"shelton/internal/app/ops"
	"shelton/internal/config"
	"shelton/internal/contract"
	"shelton/internal/gateway"
	"shelton/internal/model"
	"shelton/internal/observability"
	storeport "shelton/internal/store"
)

// EventSource is the internal event stream shape needed by gateway subscriptions.
type EventSource interface {
	Events() <-chan model.Event
	Close()
}

// CommandPlane executes command requests through the shared local command service.
type CommandPlane interface {
	Execute(ctx context.Context, request gateway.CommandRequest, effect *localplane.Effect) (gateway.CommandResult, error)
}

// Host is the consumer-side port implemented by the composition root.
type Host struct {
	Store          Store
	Config         func() *config.Config
	SettingsEnv    func() map[string]string
	Paths          config.Paths
	Logger         *slog.Logger
	Limits         func() ops.ControlPlaneLimits
	SessionService contract.SessionService
	Subscribe      func(ctx context.Context, key string) (EventSource, error)
	SubmitContent  func(ctx context.Context, key, text string, parts []model.ContentPart, queue bool) (string, bool, error)
	Audit          interface {
		GatewayDenied(ctx context.Context, event gateway.MessageEvent, reason string)
	}
	AttachmentImporter gateway.AttachmentImporter
}

const (
	// controlPlaneMessagePage is the assistant history window scanned after a
	// completed turn, matching the legacy bridge.
	controlPlaneMessagePage = 50
	// controlPlaneSeedPage is the assistant history window used to suppress
	// replay when a subscription is created.
	controlPlaneSeedPage = 200
	// controlPlaneDeliveredLimit bounds the per-session duplicate-delivery
	// memory, matching the legacy bridge.
	controlPlaneDeliveredLimit = 500
	// controlPlaneSendTimeout bounds one attachment download / direct reply.
	controlPlaneSendTimeout = 10 * time.Second
	// controlPlaneStopTimeout bounds subscription and channel shutdown.
	controlPlaneStopTimeout = 10 * time.Second
	// controlPlaneEnqueueTimeout bounds one outbox enqueue from a subscription.
	controlPlaneEnqueueTimeout = 10 * time.Second
	// controlPlaneDeliveryPoll is how often ready durable turn deliveries are
	// converted into outbox rows.
	controlPlaneDeliveryPoll  = 250 * time.Millisecond
	controlPlaneDeliveryLease = 30 * time.Second
)

// ControlPlane is the v1.1 composition root for external channels. It
// turns authenticated platform events into durable inbound Envelopes, executes
// them through the shared CommandService/Runtime path, and writes every final
// reply to the durable outbox. Channels never call the Runtime directly.
type ControlPlane struct {
	host     Host
	plane    CommandPlane
	sessions contract.SessionService

	principals *gateway.StorePrincipalResolver
	inbox      *gateway.InboxManager
	outbox     *gateway.OutboxManager

	// workspace is the binding workspace hint. Chat type is carried per event
	// in content metadata, so binding policy is applied per admission.
	workspace string

	specs    map[string]*ExternalChannelSpec
	channels map[string]*gateway.PlatformChannel
	order    []string

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	logger *slog.Logger

	stopMu   sync.Mutex
	stopDone bool
	stopErr  error
}

// startGatewayControlPlane assembles resolvers, recovers the durable inbox,
// starts every configured external Channel, and launches the single inbox
// worker. The caller starts the outbox worker with this value as the sender
// resolver. It returns (nil, nil) when no external channel is enabled.
func StartControlPlane(ctx context.Context, host Host, plane CommandPlane) (*ControlPlane, error) {
	if storeport.IsNil(host.Store) {
		return nil, model.NewError(model.CodeInvalidInput, "app.gateway_control_plane", "runtime is nil")
	}
	if ctx == nil {
		return nil, model.NewError(model.CodeInvalidInput, "app.gateway_control_plane", "context is nil")
	}
	specs, err := EnabledChannelSpecs(host)
	if err != nil {
		return nil, err
	}
	if len(specs) == 0 {
		return nil, nil
	}
	return NewControlPlane(ctx, host, plane, specs)
}

// NewControlPlane starts the given channel specs. Tests inject fake
// adapters through it; production always comes from enabledChannelSpecs.
func NewControlPlane(ctx context.Context, host Host, plane CommandPlane, specs []*ExternalChannelSpec) (*ControlPlane, error) {
	if host.Store == nil {
		return nil, model.NewError(model.CodeInvalidInput, "app.gateway_control_plane",
			"runtime is nil")
	}
	if ctx == nil {
		return nil, model.NewError(model.CodeInvalidInput, "app.gateway_control_plane",
			"context is nil")
	}
	if len(specs) == 0 {
		return nil, nil
	}
	if plane == nil {
		return nil, model.NewError(model.CodeInternal, "app.gateway_control_plane",
			"local command plane is required")
	}

	principals, err := gateway.NewStorePrincipalResolver(gateway.StorePrincipalResolverOptions{
		Store: host.Store,
	})
	if err != nil {
		return nil, GatewayToModelError("app.gateway_control_plane", err)
	}
	limits := host.Limits()
	inbox, err := gateway.NewInboxManager(gateway.InboxManagerOptions{
		Store:    host.Store,
		Capacity: limits.InboxCapacity,
	})
	if err != nil {
		return nil, GatewayToModelError("app.gateway_control_plane", err)
	}
	outbox, err := gateway.NewOutboxManager(gateway.OutboxManagerOptions{
		Store:    host.Store,
		Capacity: limits.OutboxCapacity,
	})
	if err != nil {
		return nil, GatewayToModelError("app.gateway_control_plane", err)
	}

	// Recovery must complete before any Channel can deliver an event. The
	// serve startup coordinator normally did this already; recovering again is
	// idempotent and keeps the control plane safe when used without it.
	if recovery, err := inbox.Recover(ctx); err != nil {
		return nil, GatewayToModelError("app.gateway_control_plane", err)
	} else if recovery.Unknown > 0 {
		host.Logger.Warn("recovered ambiguous inbox items",
			observability.Component("app.gateway_control_plane"),
			slog.Int64("unknown", recovery.Unknown))
	}
	if _, err := inbox.ExpireLeases(ctx); err != nil {
		return nil, GatewayToModelError("app.gateway_control_plane", err)
	}

	cpCtx, cancel := context.WithCancel(ctx)
	cp := &ControlPlane{
		host:       host,
		plane:      plane,
		sessions:   host.SessionService,
		principals: principals,
		inbox:      inbox,
		outbox:     outbox,
		workspace:  strings.TrimSpace(host.Config().Agent.Workspace),
		specs:      make(map[string]*ExternalChannelSpec, len(specs)),
		channels:   make(map[string]*gateway.PlatformChannel, len(specs)),
		ctx:        cpCtx,
		cancel:     cancel,
		logger:     host.Logger,
	}
	for _, spec := range specs {
		channel, err := gateway.NewPlatformChannel(gateway.PlatformChannelOptions{
			Adapter:     spec.Adapter,
			Channel:     spec.Channel,
			AuthKind:    spec.AuthKind,
			MediaRoots:  spec.MediaRoots,
			MediaMounts: spec.MediaMounts,
			Logger:      spec.Logger,
		})
		if err != nil {
			cp.stopChannels(context.Background())
			cancel()
			return nil, GatewayToModelError("app.gateway_control_plane", err)
		}
		cp.specs[spec.Channel] = spec
		cp.channels[spec.Channel] = channel
		cp.order = append(cp.order, spec.Channel)
	}
	for _, name := range cp.order {
		if err := cp.channels[name].Start(cpCtx, cp); err != nil {
			cp.stopChannels(context.Background())
			cancel()
			return nil, err
		}
	}

	cp.wg.Add(1)
	go func() {
		defer cp.wg.Done()
		cp.runDeliveryWorker(cpCtx)
	}()

	owner := fmt.Sprintf("app-inbox-%d-%d", os.Getpid(), time.Now().UTC().UnixNano())
	worker, err := gateway.NewInboxWorker(gateway.InboxWorkerOptions{
		Manager: inbox,
		Handler: cp,
		Owner:   owner,
		Logger:  host.Logger,
	})
	if err != nil {
		cp.stopChannels(context.Background())
		cancel()
		return nil, GatewayToModelError("app.gateway_control_plane", err)
	}
	cp.wg.Add(1)
	go func() {
		defer cp.wg.Done()
		if err := worker.Run(cpCtx); err != nil {
			host.Logger.Warn("gateway inbox worker stopped",
				observability.Component("app.gateway_control_plane"),
				observability.Err(err))
		}
	}()
	host.Logger.Info("gateway control plane started",
		observability.Component("app.gateway_control_plane"),
		slog.String("channels", strings.Join(cp.order, ",")))
	return cp, nil
}

// Stop cancels subscriptions and the inbox worker, then stops channels in
// reverse start order. It is safe to call more than once.
func (cp *ControlPlane) Stop() error {
	if cp == nil {
		return nil
	}
	cp.stopMu.Lock()
	if cp.stopDone {
		err := cp.stopErr
		cp.stopMu.Unlock()
		return err
	}
	cp.stopDone = true
	cp.stopMu.Unlock()
	err := cp.stopInternal()
	cp.stopMu.Lock()
	cp.stopErr = err
	cp.stopMu.Unlock()
	return err
}

func (cp *ControlPlane) stopInternal() error {
	cp.cancel()

	done := make(chan struct{})
	go func() {
		cp.wg.Wait()
		close(done)
	}()
	timer := time.NewTimer(controlPlaneStopTimeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		return model.NewError(model.CodeTimeout, "app.gateway_control_plane.stop",
			"gateway control plane did not stop in time")
	}
	ctx, cancel := context.WithTimeout(context.Background(), controlPlaneStopTimeout)
	defer cancel()
	return cp.stopChannels(ctx)
}

func (cp *ControlPlane) stopChannels(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	var errs []error
	for index := len(cp.order) - 1; index >= 0; index-- {
		channel := cp.channels[cp.order[index]]
		if channel == nil {
			continue
		}
		if err := channel.Stop(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Channels returns the started external channel names in start order.
func (cp *ControlPlane) Channels() []string {
	if cp == nil {
		return nil
	}
	return append([]string(nil), cp.order...)
}

// ChannelHealth snapshots the running external channels for /healthz. Only the
// normalized status is surfaced; adapter error text stays in the logs because
// it may contain platform identifiers.
func (cp *ControlPlane) ChannelHealth() map[string]gateway.Health {
	if cp == nil {
		return nil
	}
	health := make(map[string]gateway.Health, len(cp.channels))
	for name, channel := range cp.channels {
		health[name] = channel.Health()
	}
	return health
}

// SenderForChannel implements gateway.OutboxSenderResolver. Only channels the
// control plane started can receive outbound traffic.
func (cp *ControlPlane) SenderForChannel(channel string) (gateway.OutboxSender, bool) {
	if cp == nil {
		return nil, false
	}
	name := strings.ToLower(strings.TrimSpace(channel))
	target, ok := cp.channels[name]
	if !ok || target == nil {
		return nil, false
	}
	return &controlPlaneChannelSender{channel: target, name: name}, true
}

// Deliver implements gateway.InboundEventSink. It performs the pre-admission
// checks the legacy router performed (bounds, authorization), resolves the
// verified principal and binding, and persists the immutable inbound Envelope.
// A nil return means the channel may acknowledge the platform event.
func (cp *ControlPlane) Deliver(ctx context.Context, inbound gateway.Inbound) error {
	if cp == nil {
		return model.NewError(model.CodeUnavailable, "app.gateway_control_plane", "control plane is not running")
	}
	if ctx == nil {
		return model.NewError(model.CodeInvalidInput, "app.gateway_control_plane", "context is nil")
	}
	if err := inbound.Validate(); err != nil {
		return nil
	}
	if inbound.Origin.ChannelKind != gateway.ChannelExternal {
		return nil
	}
	spec, ok := cp.specs[inbound.Origin.Channel]
	if !ok {
		return model.NewError(model.CodeNotFound, "app.gateway_control_plane",
			"event belongs to an unknown channel")
	}
	chatType, err := ChatTypeFromContent(inbound.Content)
	if err != nil {
		cp.logger.Warn("discarding an inbound event with no chat type",
			observability.Component("app.gateway_control_plane"),
			slog.String("channel", inbound.Origin.Channel),
			observability.Err(err))
		return nil
	}
	event := MessageEventFromInbound(inbound, chatType)
	if utf8.RuneCountInString(event.Text) > gateway.DefaultMaxInboundRunes {
		cp.replyDirect(ctx, spec, event, fmt.Sprintf("Message is too long (limit %d characters).",
			gateway.DefaultMaxInboundRunes))
		return nil
	}
	if len(event.Attachments) > gateway.DefaultMaxInboundAttachments {
		cp.replyDirect(ctx, spec, event, fmt.Sprintf("Too many attachments (limit %d).",
			gateway.DefaultMaxInboundAttachments))
		return nil
	}
	for _, attachment := range event.Attachments {
		limit := int64(gateway.DefaultDocumentBytes)
		if attachment.Kind == gateway.AttachmentImage {
			limit = int64(gateway.DefaultImageBytes)
		}
		if attachment.Size > limit {
			cp.replyDirect(ctx, spec, event, fmt.Sprintf("Attachment %q exceeds the %d MB limit.",
				attachment.FileName, limit>>20))
			return nil
		}
	}

	decision := spec.Authorizer.Authorize(ctx, event)
	if decision.Cause != nil {
		cp.logger.Warn("gateway authorization degraded",
			observability.Component("app.gateway_control_plane"),
			slog.String("channel", inbound.Origin.Channel),
			slog.String("reason", decision.Reason),
			observability.Err(decision.Cause))
	}
	if !decision.Allowed {
		if cp.host.Audit != nil {
			cp.host.Audit.GatewayDenied(context.WithoutCancel(ctx), event, decision.Reason)
		}
		if decision.Reply != "" {
			// Pairing codes are secrets. Pre-admission replies are sent
			// directly and never enter the outbox.
			cp.replyDirect(ctx, spec, event, decision.Reply)
		}
		return nil
	}

	authorized := inbound
	authorized.Claims.AuthKind = authKindForDecision(spec, decision)
	principal, err := cp.principals.Resolve(ctx, authorized.Claims, authorized.Origin)
	if err != nil {
		if gateway.CodeOf(err) == gateway.ErrorCodeUnauthorized {
			cp.logger.Warn("gateway identity could not be resolved",
				observability.Component("app.gateway_control_plane"),
				slog.String("channel", inbound.Origin.Channel),
				observability.Err(err))
			if chatType == gateway.ChatPrivate {
				cp.replyDirect(ctx, spec, event, "This conversation is not available.")
			}
			return nil
		}
		return err
	}
	binding, err := cp.resolveBinding(ctx, principal, authorized.Origin, chatType, spec)
	if err != nil {
		if gateway.CodeOf(err) == gateway.ErrorCodeUnauthorized {
			cp.logger.Warn("gateway route is not available for this user",
				observability.Component("app.gateway_control_plane"),
				slog.String("channel", inbound.Origin.Channel),
				observability.Err(err))
			if chatType == gateway.ChatPrivate {
				cp.replyDirect(ctx, spec, event, "This conversation is not available.")
			}
			return nil
		}
		return err
	}
	envelope, err := gateway.NewInboundEnvelope(authorized, principal, binding)
	if err != nil {
		return err
	}
	kind, priority := InboundKindAndPriority(envelope.Content.Text)
	envelope.Kind = kind
	item, duplicate, err := cp.inbox.Enqueue(ctx, envelope, priority)
	if err != nil {
		return err
	}
	if duplicate {
		cp.logger.Info("gateway inbound event is a duplicate",
			observability.Component("app.gateway_control_plane"),
			slog.String("idempotency_key", envelope.IdempotencyKey))
		return nil
	}
	// Admission is purely local: the channel already verified the credential
	// and the authorizer admitted the route. Advancing to queued makes the row
	// visible to the single inbox worker.
	if _, err := cp.inbox.Transition(ctx, item.ID,
		model.GatewayInboxReceived, model.GatewayInboxAdmitted, "", "", ""); err != nil {
		return err
	}
	if _, err := cp.inbox.Transition(ctx, item.ID,
		model.GatewayInboxAdmitted, model.GatewayInboxQueued, "", "", ""); err != nil {
		return err
	}
	return nil
}

// resolveBinding applies the per-route policy for the observed chat type. A
// private chat stays bound to the principal that first claimed it; shared
// group conversations and operator-configured webhook routes may be reassigned
// to another verified member and keep the same session key.
func (cp *ControlPlane) resolveBinding(ctx context.Context, principal gateway.Principal,
	origin gateway.Origin, chatType gateway.ChatType, spec *ExternalChannelSpec,
) (gateway.Binding, error) {
	sessionKey, err := gateway.RouteSessionKey(origin, chatType)
	if err != nil {
		return gateway.Binding{}, err
	}
	policy := gateway.BindingPolicy{
		SessionKey:   sessionKey,
		AgentProfile: "default",
		Workspace:    cp.workspace,
		AllowCrossPrincipal: chatType != gateway.ChatPrivate ||
			spec.Platform == gateway.PlatformWebhook,
	}
	resolver, err := gateway.NewStoreBindingResolver(gateway.StoreBindingResolverOptions{
		Store: cp.host.Store,
		Policy: func(gateway.Principal, gateway.Origin) (gateway.BindingPolicy, error) {
			return policy, nil
		},
	})
	if err != nil {
		return gateway.Binding{}, GatewayToModelError("app.gateway_control_plane", err)
	}
	return resolver.Resolve(ctx, principal, origin)
}

// authKindForDecision records which proof the channel verified. The channel
// claims allowlist generically; a paired user is upgraded to pairing proof so
// the principal resolver persists the matching trust level.
func authKindForDecision(spec *ExternalChannelSpec, decision gateway.AuthDecision) gateway.AuthKind {
	if spec.Platform == gateway.PlatformWebhook {
		return gateway.AuthHMAC
	}
	if decision.Reason == "pairing" {
		return gateway.AuthPairing
	}
	return gateway.AuthAllowlist
}

// Handle implements gateway.InboxHandler. The worker has already leased the
// row; any error records the item as failed, so only contexts and
// infrastructure failures propagate.
func (cp *ControlPlane) Handle(ctx context.Context, item model.GatewayInbox) error {
	if ctx == nil {
		return model.NewError(model.CodeInvalidInput, "app.gateway_control_plane", "context is nil")
	}
	envelope, err := gateway.DecodeInboxEnvelope(item)
	if err != nil {
		return err
	}
	if envelope.Origin.ChannelKind != gateway.ChannelExternal {
		return model.NewError(model.CodeInvalidInput, "app.gateway_control_plane",
			"inbox item is not an external event")
	}
	spec, ok := cp.specs[envelope.Origin.Channel]
	if !ok {
		return model.NewError(model.CodeNotFound, "app.gateway_control_plane",
			"inbox item belongs to an unknown channel")
	}
	principalRecord, err := cp.host.Store.GatewayPrincipal(ctx, envelope.Principal.ID)
	if err != nil {
		return err
	}
	principal := gateway.PrincipalFromRecord(principalRecord)
	if principal.Status != gateway.PrincipalActive {
		return model.NewError(model.CodeForbidden, "app.gateway_control_plane",
			"principal is no longer active")
	}
	bindingRecord, err := cp.host.Store.GatewayBinding(ctx, envelope.Target.BindingID)
	if err != nil {
		return err
	}
	binding := gateway.BindingFromRecord(bindingRecord)
	if binding.Status != gateway.BindingActive {
		return model.NewError(model.CodeForbidden, "app.gateway_control_plane",
			"binding is no longer active")
	}
	if binding.Channel != envelope.Origin.Channel ||
		binding.AccountID != envelope.Origin.Account ||
		binding.PeerID != envelope.Origin.Peer ||
		(binding.ThreadID != envelope.Origin.Thread && binding.ThreadID != "") {
		return model.NewError(model.CodeInvalidInput, "app.gateway_control_plane",
			"binding route no longer matches the queued envelope")
	}
	if binding.SessionKey != envelope.Target.SessionKey {
		return model.NewError(model.CodeConflict, "app.gateway_control_plane",
			"binding session changed after admission")
	}
	if binding.Mode == gateway.BindingIsolated && binding.PrincipalID != principal.ID {
		// A shared group route may have been reassigned to another verified
		// member after this item was admitted. The route was authorized for
		// this principal at admission, so execute on the same session key
		// with the envelope's principal.
		binding.PrincipalID = principal.ID
	}

	effect := &localplane.Effect{}
	result, err := cp.plane.Execute(ctx,
		gateway.CommandRequest{Envelope: envelope, Principal: principal, Binding: binding}, effect)
	if err != nil {
		return cp.replyFailure(ctx, spec, envelope, binding,
			"The agent could not process that message. Try again.", err)
	}

	switch result.Outcome {
	case gateway.CommandOutcomeRejected:
		return cp.enqueueReply(ctx, spec, envelope, principal, binding,
			gateway.KindMessage, result.Text, nil, envelope.Origin.PlatformMessageID,
			gateway.Trace{}, "command:"+item.ID)
	case gateway.CommandOutcomeHandled:
		return cp.enqueueReply(ctx, spec, envelope, principal, binding,
			gateway.KindMessage, result.Text, nil, envelope.Origin.PlatformMessageID,
			gateway.Trace{}, "command:"+item.ID)
	case gateway.CommandOutcomeMessage, gateway.CommandOutcomeSkill:
		return cp.dispatchMessage(ctx, spec, envelope, principal, binding, result.Text)
	default:
		return nil
	}
}

func (cp *ControlPlane) submitMessage(ctx context.Context, key, text string, parts []model.ContentPart,
	delivery *contract.DeliveryTarget,
) (contract.Submission, error) {
	if cp.sessions == nil {
		_, _, err := cp.host.SubmitContent(ctx, key, text, parts, false)
		return contract.Submission{}, err
	}
	refs := make([]string, 0, len(parts))
	for _, part := range parts {
		if strings.TrimSpace(part.Ref) != "" {
			refs = append(refs, part.Ref)
		}
	}
	return cp.sessions.Submit(ctx, key, contract.SessionInput{
		Text: text, Attachments: refs, Delivery: delivery,
	})
}

// dispatchMessage prepares attachments and submits the user message. The
// outbox receives the eventual assistant reply through the subscription.
func (cp *ControlPlane) dispatchMessage(ctx context.Context, spec *ExternalChannelSpec,
	envelope gateway.Envelope, principal gateway.Principal, binding gateway.Binding, text string,
) error {
	event, err := MessageEventFromEnvelope(envelope, principal)
	if err != nil {
		return cp.replyFailure(ctx, spec, envelope, binding,
			"The agent could not process that message. Try again.", err)
	}
	if strings.TrimSpace(text) == "" && len(event.Attachments) == 0 {
		return cp.enqueueReply(ctx, spec, envelope, principal, binding,
			gateway.KindMessage, "Send a message or attach a file.", nil,
			envelope.Origin.PlatformMessageID, gateway.Trace{}, "empty:"+envelope.EventID)
	}
	prepared, parts, err := gateway.PrepareInboundContent(ctx, event, text, gateway.InboundAttachmentOptions{
		Fetcher:  spec.Fetcher,
		InboxDir: spec.InboxDir,
		Importer: cp.host.AttachmentImporter,
		Logger:   spec.Logger,
	})
	if err != nil {
		return cp.replyFailure(ctx, spec, envelope, binding,
			"The agent could not process that message. Try again.", err)
	}
	if strings.TrimSpace(prepared) == "" && len(parts) == 0 {
		return cp.enqueueReply(ctx, spec, envelope, principal, binding,
			gateway.KindMessage, "Send a message or attach a file.", nil,
			envelope.Origin.PlatformMessageID, gateway.Trace{}, "empty:"+envelope.EventID)
	}
	target := &contract.DeliveryTarget{
		Channel: envelope.Origin.Channel, Account: envelope.Origin.Account,
		Peer: envelope.Origin.Peer, Thread: envelope.Origin.Thread,
		ReplyTo:     envelope.Origin.PlatformMessageID,
		PrincipalID: principal.ID, BindingID: binding.ID,
	}
	if _, err := cp.submitMessage(ctx, binding.SessionKey, prepared, parts, target); err != nil {
		message := "The agent could not accept this message: " + ShortGatewayError(err)
		return cp.replyFailure(ctx, spec, envelope, binding, message, err)
	}
	return nil
}

// replyFailure turns an infrastructure failure into a best-effort outbox
// reply. A canceled context is returned so the worker records the item as
// unknown instead of losing it silently.
func (cp *ControlPlane) replyFailure(ctx context.Context, spec *ExternalChannelSpec,
	envelope gateway.Envelope, binding gateway.Binding, text string, cause error,
) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	cp.logger.Warn("gateway inbound handling failed",
		observability.Component("app.gateway_control_plane"),
		slog.String("channel", envelope.Origin.Channel),
		slog.String("session_key", binding.SessionKey),
		observability.Err(cause))
	return cp.enqueueReply(ctx, spec, envelope, envelope.Principal, binding,
		gateway.KindMessage, text, nil, envelope.Origin.PlatformMessageID,
		gateway.Trace{}, "error:"+envelope.EventID)
}

// enqueueReply persists one outbound reply. Failures are logged: the turn's
// final reply is recoverable from history on the next turn, and a failed
// enqueue must not fail the inbox item after the side effect happened.
func (cp *ControlPlane) enqueueReply(ctx context.Context, spec *ExternalChannelSpec,
	envelope gateway.Envelope, principal gateway.Principal, binding gateway.Binding,
	kind gateway.EnvelopeKind, text string, attachments []gateway.ContentAttachment,
	replyTo string, trace gateway.Trace, idempotencyKey string,
) error {
	_, err := cp.enqueueReplyMode(ctx, spec, envelope, principal, binding, kind, text,
		attachments, replyTo, trace, idempotencyKey, false)
	return err
}

// enqueueReplyStrict is used by the durable delivery worker: an outbox write
// failure must leave the delivery pending for a retry instead of being lost.
func (cp *ControlPlane) enqueueReplyStrict(ctx context.Context, spec *ExternalChannelSpec,
	envelope gateway.Envelope, principal gateway.Principal, binding gateway.Binding,
	kind gateway.EnvelopeKind, text string, attachments []gateway.ContentAttachment,
	replyTo string, trace gateway.Trace, idempotencyKey string,
) error {
	_, err := cp.enqueueReplyMode(ctx, spec, envelope, principal, binding, kind, text,
		attachments, replyTo, trace, idempotencyKey, true)
	return err
}

func (cp *ControlPlane) enqueueReplyStrictID(ctx context.Context, spec *ExternalChannelSpec,
	envelope gateway.Envelope, principal gateway.Principal, binding gateway.Binding,
	kind gateway.EnvelopeKind, text string, attachments []gateway.ContentAttachment,
	replyTo string, trace gateway.Trace, idempotencyKey string,
) (string, error) {
	return cp.enqueueReplyMode(ctx, spec, envelope, principal, binding, kind, text,
		attachments, replyTo, trace, idempotencyKey, true)
}

func (cp *ControlPlane) enqueueReplyMode(ctx context.Context, spec *ExternalChannelSpec,
	envelope gateway.Envelope, principal gateway.Principal, binding gateway.Binding,
	kind gateway.EnvelopeKind, text string, attachments []gateway.ContentAttachment,
	replyTo string, trace gateway.Trace, idempotencyKey string, strict bool,
) (string, error) {
	if ctx == nil {
		ctx = cp.ctx
	}
	text = gateway.SanitizeOutboundText(text)
	if strings.TrimSpace(text) == "" && len(attachments) == 0 {
		return "", nil
	}
	channel := cp.channels[envelope.Origin.Channel]
	if channel == nil {
		return "", model.NewError(model.CodeUnavailable, "app.gateway_control_plane",
			"reply channel is not running")
	}
	eventID, err := gateway.NewEventID()
	if err != nil {
		return "", err
	}
	outbound := gateway.Envelope{
		EventID:        eventID,
		IdempotencyKey: idempotencyKey,
		DeliveryID:     envelope.DeliveryID,
		Direction:      gateway.DirectionOutbound,
		Kind:           kind,
		Origin:         OutboundOrigin(envelope.Origin, eventID),
		Principal:      principal,
		Target: gateway.Target{
			BindingID:    binding.ID,
			SessionKey:   binding.SessionKey,
			AgentProfile: binding.AgentProfile,
			Delivery: gateway.DeliveryTarget{
				Channel: envelope.Origin.Channel,
				Peer:    envelope.Origin.Peer,
				Thread:  envelope.Origin.Thread,
			},
		},
		Content: gateway.Content{
			Text:        text,
			Attachments: attachments,
			ReplyTo:     replyTo,
		},
		Capabilities: channel.Capabilities(),
		Trace:        trace,
	}
	enqueueCtx, cancel := context.WithTimeout(ctx, controlPlaneEnqueueTimeout)
	defer cancel()
	outboxID, err := cp.outbox.Enqueue(enqueueCtx, outbound)
	if err != nil {
		cp.logger.Warn("could not enqueue the gateway reply",
			observability.Component("app.gateway_control_plane"),
			slog.String("channel", envelope.Origin.Channel),
			slog.String("session_key", binding.SessionKey),
			observability.Err(err))
		if strict {
			return "", err
		}
		return "", nil
	}
	return outboxID, nil
}

// replyDirect sends a pre-admission response through the legacy delivery
// helper. Pairing replies and refusals deliberately bypass the outbox so a
// pairing code is never persisted.
func (cp *ControlPlane) replyDirect(ctx context.Context, spec *ExternalChannelSpec,
	event gateway.MessageEvent, text string,
) {
	if spec == nil || spec.Delivery == nil || strings.TrimSpace(text) == "" {
		return
	}
	sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), controlPlaneSendTimeout)
	defer cancel()
	if err := spec.Delivery.SendText(sendCtx, event.ChatID, event.ThreadID, event.MessageID, text); err != nil {
		cp.logger.Warn("could not send a gateway refusal",
			observability.Component("app.gateway_control_plane"),
			slog.String("channel", spec.Channel),
			observability.Err(err))
	}
}

func (cp *ControlPlane) runDeliveryWorker(ctx context.Context) {
	cp.processReadyDeliveries(ctx)
	ticker := time.NewTicker(controlPlaneDeliveryPoll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			cp.processReadyDeliveries(ctx)
			cp.processApprovalNotifications(ctx)
		}
	}
}

func (cp *ControlPlane) processApprovalNotifications(ctx context.Context) {
	items, err := cp.host.Store.ListApprovalNotifications(ctx, 50)
	if err != nil {
		if ctx.Err() == nil {
			cp.logger.Warn("could not list approval notifications", observability.Component("app.gateway_control_plane"), observability.Err(err))
		}
		return
	}
	for _, item := range items {
		if item.Resolved {
			_ = cp.host.Store.MarkApprovalNotificationDone(ctx, item.ApprovalID, time.Now().UTC())
			_ = cp.host.Store.RecordGatewayEvent(ctx, model.GatewayEvent{
				Type: "gateway.approval.resolved", Channel: item.Channel,
				PrincipalID: item.PrincipalID, SessionKey: item.SessionKey,
				Summary: item.ApprovalID + " " + item.Decision,
			})
			continue
		}
		if item.State != "pending" {
			continue
		}
		spec := cp.specs[strings.ToLower(item.Channel)]
		if spec == nil {
			continue
		}
		principalRecord, err := cp.host.Store.GatewayPrincipal(ctx, item.PrincipalID)
		if err != nil {
			continue
		}
		bindingRecord, err := cp.host.Store.GatewayBinding(ctx, item.BindingID)
		if err != nil {
			continue
		}
		principal := gateway.PrincipalFromRecord(principalRecord)
		binding := gateway.BindingFromRecord(bindingRecord)
		text := fmt.Sprintf("Approval required for %s", item.ToolName)
		if item.Risk != "" {
			text += " (risk: " + item.Risk + ")"
		}
		text += ":\n"
		if item.Command != "" {
			text += TruncateGatewayRunes(strings.TrimSpace(item.Command), 1500) + "\n"
		}
		text += fmt.Sprintf("\nApprove: /approve %s [once|session|always]\nDeny: /deny %s",
			item.ApprovalID, item.ApprovalID)
		envelope := gateway.Envelope{
			DeliveryID: item.ApprovalID,
			Origin: gateway.Origin{Channel: item.Channel, ChannelKind: gateway.ChannelExternal,
				Account: item.AccountID, Peer: item.PeerID, Thread: item.ThreadID,
				PlatformMessageID: item.ApprovalID, ReceivedAt: time.Now().UTC()},
			Principal: principal,
			Target: gateway.Target{BindingID: binding.ID, SessionKey: item.SessionKey,
				AgentProfile: item.AgentProfile, Delivery: gateway.DeliveryTarget{
					Channel: item.Channel, Peer: item.PeerID, Thread: item.ThreadID}},
		}
		if _, err := cp.enqueueReplyStrictID(ctx, spec, envelope, principal, binding,
			gateway.KindApprovalRequest, text, nil, "", gateway.Trace{},
			"approval:"+item.ApprovalID); err != nil {
			cp.logger.Warn("could not enqueue approval notification",
				observability.Component("app.gateway_control_plane"),
				slog.String("approval_id", item.ApprovalID), observability.Err(err))
			continue
		}
		_ = cp.host.Store.MarkApprovalNotificationSent(ctx, item.ApprovalID, time.Now().UTC())
		_ = cp.host.Store.RecordGatewayEvent(ctx, model.GatewayEvent{
			Type: "gateway.approval.requested", Channel: item.Channel,
			PrincipalID: item.PrincipalID, SessionKey: item.SessionKey,
			Summary: item.ApprovalID + " " + item.ToolName,
		})
	}
}

func (cp *ControlPlane) processReadyDeliveries(ctx context.Context) {
	owner := fmt.Sprintf("delivery-%d-%d", os.Getpid(), time.Now().UnixNano())
	deliveries, err := cp.host.Store.ClaimTurnDeliveries(ctx, owner, time.Now().UTC(),
		controlPlaneDeliveryLease, 50)
	if err != nil {
		if ctx.Err() == nil {
			cp.logger.Warn("could not list ready turn deliveries",
				observability.Component("app.gateway_control_plane"),
				observability.Err(err))
		}
		return
	}
	for _, delivery := range deliveries {
		if err := cp.deliverTurnDelivery(ctx, delivery); err != nil && ctx.Err() == nil {
			cp.logger.Warn("could not deliver turn result",
				observability.Component("app.gateway_control_plane"),
				slog.String("delivery_id", delivery.ID),
				observability.Err(err))
		}
	}
}

func (cp *ControlPlane) deliverTurnDelivery(ctx context.Context, delivery model.TurnDelivery) error {
	target := delivery.Target
	spec := cp.specs[strings.ToLower(strings.TrimSpace(target.Channel))]
	if spec == nil {
		cp.markDeliveryFailed(ctx, delivery, "channel_unavailable", "delivery target channel is not configured")
		return nil
	}
	principalRecord, err := cp.host.Store.GatewayPrincipal(ctx, target.PrincipalID)
	if err != nil {
		cp.markDeliveryFailed(ctx, delivery, "principal_unavailable", "delivery principal no longer exists")
		return nil
	}
	bindingRecord, err := cp.host.Store.GatewayBinding(ctx, target.BindingID)
	if err != nil {
		cp.markDeliveryFailed(ctx, delivery, "binding_unavailable", "delivery binding no longer exists")
		return nil
	}
	principal := gateway.PrincipalFromRecord(principalRecord)
	binding := gateway.BindingFromRecord(bindingRecord)
	origin := gateway.Origin{
		Channel: target.Channel, ChannelKind: gateway.ChannelExternal,
		Account: target.Account, Peer: target.Peer, Thread: target.Thread,
		PlatformMessageID: target.ReplyTo, ReceivedAt: time.Now().UTC(),
	}
	envelope := gateway.Envelope{
		Origin: origin, Principal: principal, DeliveryID: delivery.ID,
		Target: gateway.Target{
			BindingID: binding.ID, SessionKey: delivery.SessionKey,
			AgentProfile: binding.AgentProfile,
			Delivery: gateway.DeliveryTarget{
				Channel: target.Channel, Peer: target.Peer, Thread: target.Thread,
			},
		},
	}
	messages, err := cp.host.Store.MessagesByID(ctx, delivery.ResultMessageIDs)
	if err != nil {
		return err
	}
	deliveredAny := false
	for _, message := range messages {
		if message.Role != model.RoleAssistant || message.HasToolCalls() {
			continue
		}
		text, attachments := gateway.ParseOutboundContent(message.Text(), spec.MediaMounts,
			gateway.DefaultImageBytes, gateway.DefaultDocumentBytes)
		if strings.TrimSpace(text) == "" && len(attachments) == 0 {
			continue
		}
		outboxID, err := cp.enqueueReplyStrictID(ctx, spec, envelope, principal, binding,
			gateway.KindMessage, text, attachments, "", gateway.Trace{},
			"reply:"+delivery.ID+":"+message.ID)
		if err != nil {
			return err
		}
		if outboxID != "" {
			delivery.OutboxID = outboxID
		}
		deliveredAny = true
	}
	if !deliveredAny {
		switch delivery.TerminalStatus {
		case "canceled":
			_, err := cp.host.Store.TransitionTurnDelivery(ctx, delivery.ID,
				model.TurnDeliveryResultReady, model.TurnDeliveryCanceled,
				model.TurnDeliveryUpdate{TerminalStatus: "canceled"}, time.Now().UTC())
			return err
		case "failed":
			text := "The turn failed."
			if strings.TrimSpace(delivery.ErrorSummary) != "" {
				text = "The turn failed: " + delivery.ErrorSummary
			}
			outboxID, err := cp.enqueueReplyStrictID(ctx, spec, envelope, principal, binding,
				gateway.KindMessage, text, nil, "", gateway.Trace{},
				"reply:"+delivery.ID+":failed")
			if err != nil {
				return err
			}
			delivery.OutboxID = outboxID
		case "budget_exceeded":
			outboxID, err := cp.enqueueReplyStrictID(ctx, spec, envelope, principal, binding,
				gateway.KindMessage,
				"The turn stopped because it reached its configured budget.", nil,
				"", gateway.Trace{}, "reply:"+delivery.ID+":budget")
			if err != nil {
				return err
			}
			delivery.OutboxID = outboxID
		default:
			cp.markDeliveryFailed(ctx, delivery, "empty_result", "turn produced no deliverable reply")
			return nil
		}
	}
	_, err = cp.host.Store.TransitionTurnDelivery(ctx, delivery.ID,
		model.TurnDeliveryResultReady, model.TurnDeliveryOutboxQueued,
		model.TurnDeliveryUpdate{OutboxID: delivery.OutboxID}, time.Now().UTC())
	return err
}

func (cp *ControlPlane) markDeliveryFailed(ctx context.Context, delivery model.TurnDelivery,
	code, summary string,
) {
	_, err := cp.host.Store.TransitionTurnDelivery(ctx, delivery.ID,
		delivery.State, model.TurnDeliveryFailed, model.TurnDeliveryUpdate{
			TerminalStatus: "failed", ErrorCode: code, ErrorSummary: summary,
		}, time.Now().UTC())
	if err != nil {
		cp.logger.Warn("could not mark turn delivery failed",
			observability.Component("app.gateway_control_plane"),
			slog.String("delivery_id", delivery.ID),
			observability.Err(err))
	}
}

type controlPlaneChannelSender struct {
	channel *gateway.PlatformChannel
	name    string
}

func (s *controlPlaneChannelSender) Health() gateway.Health {
	if s == nil || s.channel == nil {
		return gateway.Health{Status: gateway.HealthUnavailable}
	}
	return s.channel.Health()
}

func (s *controlPlaneChannelSender) Send(ctx context.Context, envelope gateway.Envelope) (gateway.Receipt, error) {
	if s == nil || s.channel == nil {
		return gateway.Receipt{}, gateway.NewChannelError(gateway.ChannelErrorPermanent,
			"channel sender is not running", nil)
	}
	if err := envelope.Validate(); err != nil {
		return gateway.Receipt{}, err
	}
	if envelope.Direction != gateway.DirectionOutbound {
		return gateway.Receipt{}, gateway.NewChannelError(gateway.ChannelErrorPermanent,
			"sender only accepts outbound envelopes", nil)
	}
	if !strings.EqualFold(strings.TrimSpace(envelope.Target.Delivery.Channel), s.name) {
		return gateway.Receipt{}, gateway.NewChannelError(gateway.ChannelErrorPermanent,
			"delivery target belongs to another channel", nil)
	}
	receipt, err := s.sendContent(ctx, envelope, true)
	if err == nil {
		return receipt, nil
	}
	var channelErr *gateway.ChannelError
	if errors.As(err, &channelErr) && channelErr.Kind == gateway.ChannelErrorPermanent &&
		envelope.Capabilities.Markdown {
		plain, plainErr := s.sendContent(ctx, envelope, false)
		if plainErr == nil {
			return plain, nil
		}
	}
	return gateway.Receipt{}, err
}

func (s *controlPlaneChannelSender) sendContent(ctx context.Context,
	envelope gateway.Envelope, markdown bool,
) (gateway.Receipt, error) {
	limit := s.channel.Capabilities().MaxTextLength
	chunks := gateway.SplitText(envelope.Content.Text, limit)
	ids := make([]string, 0, len(chunks)+len(envelope.Content.Attachments))
	sent := 0
	for index, chunk := range chunks {
		message := envelope
		message.Content.Text = chunk
		message.Content.Attachments = nil
		if index > 0 {
			message.Content.ReplyTo = ""
		}
		receipt, err := s.sendOne(ctx, message, markdown)
		if err != nil {
			return gateway.Receipt{}, PartialSendError(err, sent)
		}
		sent++
		ids = append(ids, receipt.MessageIDs...)
		if len(ids) > 64 {
			ids = ids[:64]
		}
	}
	for _, attachment := range envelope.Content.Attachments {
		message := envelope
		message.Content.Text = ""
		message.Content.Attachments = []gateway.ContentAttachment{attachment}
		message.Content.ReplyTo = ""
		receipt, err := s.sendOne(ctx, message, false)
		if err != nil {
			return gateway.Receipt{}, PartialSendError(err, sent)
		}
		sent++
		ids = append(ids, receipt.MessageIDs...)
		if len(ids) > 64 {
			ids = ids[:64]
		}
	}
	if sent == 0 {
		return gateway.Receipt{}, gateway.NewChannelError(gateway.ChannelErrorPermanent,
			"outbound message is empty", nil)
	}
	return gateway.Receipt{MessageIDs: ids}, nil
}

func (s *controlPlaneChannelSender) sendOne(ctx context.Context, envelope gateway.Envelope,
	markdown bool,
) (gateway.Receipt, error) {
	if markdown {
		return s.channel.Send(ctx, envelope)
	}
	return s.channel.SendPlain(ctx, envelope)
}

var _ gateway.InboundEventSink = (*ControlPlane)(nil)
var _ gateway.InboxHandler = (*ControlPlane)(nil)
var _ gateway.OutboxSenderResolver = (*ControlPlane)(nil)
var _ gateway.OutboxSender = (*controlPlaneChannelSender)(nil)
var _ gateway.OutboxChannelHealth = (*controlPlaneChannelSender)(nil)

func (cp *ControlPlane) seedMessages(ctx context.Context, key string) ([]gateway.Message, error) {
	if cp.sessions == nil {
		return nil, model.NewError(model.CodeInternal, "app.gateway_control_plane", "session contract is nil")
	}
	page, err := cp.sessions.Messages(ctx, key, controlPlaneSeedPage)
	if err != nil {
		return nil, err
	}
	out := make([]gateway.Message, 0, len(page.Messages))
	for _, item := range page.Messages {
		out = append(out, gateway.Message{ID: item.ID, Role: item.Role, Text: item.Text,
			HasToolCalls: item.HasToolCalls})
	}
	return out, nil
}

type contractGatewayStream struct {
	inner contract.EventStream
	out   chan model.Event
	done  chan struct{}
	once  sync.Once
}

type contractGatewayInternalStream struct {
	inner contract.InternalEventStream
	out   chan model.Event
	done  chan struct{}
	once  sync.Once
}

func newContractGatewayInternalStream(inner contract.InternalEventStream) *contractGatewayInternalStream {
	s := &contractGatewayInternalStream{inner: inner, out: make(chan model.Event, 64), done: make(chan struct{})}
	go func() {
		defer close(s.out)
		defer close(s.done)
		for event := range inner.Events() {
			s.out <- model.Event{Type: model.EventType(event.Type), At: event.CreatedAt,
				SessionID: event.SegmentID, ConversationID: event.ConversationID,
				TurnID: event.TurnID, ToolCallID: event.ToolCallID, ToolName: event.ToolName,
				Text: event.Text, Status: event.Status, Usage: event.Usage, Error: event.Error,
				Data: event.Data}
		}
	}()
	return s
}
func (s *contractGatewayInternalStream) Events() <-chan model.Event { return s.out }
func (s *contractGatewayInternalStream) Close()                     { s.once.Do(func() { s.inner.Close(); <-s.done }) }

func newContractGatewayStream(inner contract.EventStream) *contractGatewayStream {
	s := &contractGatewayStream{inner: inner, out: make(chan model.Event, 64), done: make(chan struct{})}
	go func() {
		defer close(s.out)
		defer close(s.done)
		for event := range inner.Events() {
			s.out <- model.Event{Type: model.EventType(event.Type), At: event.CreatedAt,
				SessionID: event.ID,
				TurnID:    event.TurnID, ToolCallID: event.ToolCallID, ToolName: event.ToolName,
				Text: event.Text, Status: event.Status, Usage: event.Usage, Error: event.Error,
				Data: event.Data}
		}
	}()
	return s
}
func (s *contractGatewayStream) Events() <-chan model.Event { return s.out }
func (s *contractGatewayStream) Close()                     { s.once.Do(func() { s.inner.Close(); <-s.done }) }

func GatewayToModelError(op string, err error) error { return localplane.GatewayToModelError(op, err) }
