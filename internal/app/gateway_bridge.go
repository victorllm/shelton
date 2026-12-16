package app

import (
	"context"
	"log/slog"
	"os"
	"time"

	"shelton/internal/app/gatewaycp"
	"shelton/internal/app/localplane"
	"shelton/internal/config"
	"shelton/internal/gateway"
	"shelton/internal/gateway/platform/webhook"
	"shelton/internal/localapi"
	"shelton/internal/model"
	"shelton/internal/security"
	"shelton/internal/store/sqlite"
)

const gatewayInboxDir = gatewaycp.GatewayInboxDir

// externalChannelSpec is the composition-root wrapper used by legacy tests and
// adapters; production specs are built inside gatewaycp.
type externalChannelSpec struct {
	platform    gateway.Platform
	channel     string
	adapter     gateway.PlatformAdapter
	authorizer  *gateway.Authorizer
	authKind    gateway.AuthKind
	delivery    *gateway.Delivery
	inboxDir    string
	fetcher     gateway.AttachmentFetcher
	mediaRoots  []*security.PathGuard
	mediaMounts []gateway.MediaMount
	logger      *slog.Logger
}

func (spec *externalChannelSpec) toGatewayCP() *gatewaycp.ExternalChannelSpec {
	if spec == nil {
		return nil
	}
	return &gatewaycp.ExternalChannelSpec{
		Platform: spec.platform, Channel: spec.channel, Adapter: spec.adapter,
		Authorizer: spec.authorizer, AuthKind: spec.authKind, Delivery: spec.delivery,
		InboxDir: spec.inboxDir, Fetcher: spec.fetcher, MediaRoots: spec.mediaRoots,
		MediaMounts: spec.mediaMounts, Logger: spec.logger,
	}
}

type gatewayHost = gatewaycp.Host

func runtimeGatewayHost(runtime *Runtime) gatewaycp.Host {
	return gatewaycp.Host{
		Store:  runtime.store,
		Config: runtime.config,
		SettingsEnv: func() map[string]string {
			if s := runtime.settings(); s != nil {
				return s.Env()
			}
			return nil
		},
		Paths:          runtime.Paths(),
		Logger:         runtime.Logger(),
		Limits:         runtime.controlPlaneLimits,
		SessionService: runtime.ContractSessionService(),
		Subscribe: func(ctx context.Context, key string) (gatewaycp.EventSource, error) {
			return runtime.Subscribe(ctx, key)
		},
		SubmitContent: func(ctx context.Context, key, text string, parts []model.ContentPart, queue bool) (string, bool, error) {
			s, err := runtime.SubmitContent(ctx, key, text, parts, queue)
			if err != nil {
				return "", false, err
			}
			return s.SessionID, s.Queued, nil
		},
		Audit:              runtime.audit,
		AttachmentImporter: gatewayAttachmentImporter{runtime: runtime},
	}
}

type localCommandPlaneBridge struct{}

func commandPlaneAdapter(plane *localCommandPlane) gatewaycp.CommandPlane {
	if plane == nil {
		return nil
	}
	return planeAdapter{plane: plane}
}

type planeAdapter struct{ plane *localCommandPlane }

func (p planeAdapter) Execute(ctx context.Context, request gateway.CommandRequest, effect *localplaneEffect) (gateway.CommandResult, error) {
	return p.plane.Execute(ctx, request, effect)
}

// localplaneEffect alias to keep bridge signatures concise.
type localplaneEffect = localplane.Effect

type gatewayControlPlane struct{ inner *gatewaycp.ControlPlane }

func (cp *gatewayControlPlane) stop() error {
	if cp == nil || cp.inner == nil {
		return nil
	}
	return cp.inner.Stop()
}
func (cp *gatewayControlPlane) Channels() []string {
	if cp == nil || cp.inner == nil {
		return nil
	}
	return cp.inner.Channels()
}
func (cp *gatewayControlPlane) ChannelHealth() map[string]gateway.Health {
	if cp == nil || cp.inner == nil {
		return nil
	}
	return cp.inner.ChannelHealth()
}
func (cp *gatewayControlPlane) SenderForChannel(channel string) (gateway.OutboxSender, bool) {
	if cp == nil || cp.inner == nil {
		return nil, false
	}
	return cp.inner.SenderForChannel(channel)
}

func startGatewayControlPlane(ctx context.Context, runtime *Runtime, plane *localCommandPlane) (*gatewayControlPlane, error) {
	if runtime == nil {
		return nil, model.NewError(model.CodeInvalidInput, "app.gateway_control_plane", "runtime is nil")
	}
	inner, err := gatewaycp.StartControlPlane(ctx, runtimeGatewayHost(runtime), commandPlaneAdapter(plane))
	if err != nil || inner == nil {
		return nil, err
	}
	return &gatewayControlPlane{inner: inner}, nil
}

func newGatewayControlPlane(ctx context.Context, runtime *Runtime, plane *localCommandPlane, specs []*externalChannelSpec) (*gatewayControlPlane, error) {
	if runtime == nil {
		return nil, model.NewError(model.CodeInvalidInput, "app.gateway_control_plane", "runtime is nil")
	}
	converted := make([]*gatewaycp.ExternalChannelSpec, 0, len(specs))
	for _, spec := range specs {
		converted = append(converted, spec.toGatewayCP())
	}
	inner, err := gatewaycp.NewControlPlane(ctx, runtimeGatewayHost(runtime), commandPlaneAdapter(plane), converted)
	if err != nil || inner == nil {
		return nil, err
	}
	return &gatewayControlPlane{inner: inner}, nil
}

type gatewayRecoveryRuntime struct {
	inner *gatewaycp.RecoveryRuntime
	done  chan struct{}
}

func startGatewayRecovery(ctx context.Context, runtime *Runtime) (*gatewayRecoveryRuntime, error) {
	if runtime == nil || runtime.store == nil {
		return nil, model.NewError(model.CodeInvalidInput, "app.gateway_recovery", "runtime is not open")
	}
	inner, err := gatewaycp.StartRecoveryWithHost(ctx, runtimeGatewayHost(runtime))
	if err != nil {
		return nil, err
	}
	return &gatewayRecoveryRuntime{inner: inner, done: inner.Done}, nil
}

func stopGatewayRecovery(recovery *gatewayRecoveryRuntime) error {
	if recovery == nil {
		return nil
	}
	if recovery.inner != nil {
		return recovery.inner.Stop()
	}
	if recovery.done != nil {
		<-recovery.done
		return nil
	}
	return nil
}

type outboxRuntime struct {
	inner   *gatewaycp.OutboxRuntime
	done    chan struct{}
	manager *gateway.OutboxManager
}

func startOutbox(ctx context.Context, runtime *Runtime, senders gateway.OutboxSenderResolver) (*outboxRuntime, error) {
	if runtime == nil {
		return nil, model.NewError(model.CodeInvalidInput, "app.outbox", "runtime is nil")
	}
	inner, err := gatewaycp.StartOutbox(ctx, runtimeGatewayHost(runtime), senders)
	if err != nil {
		return nil, err
	}
	return &outboxRuntime{inner: inner, done: inner.Done, manager: inner.Manager}, nil
}

func stopOutbox(outbox *outboxRuntime) error {
	if outbox == nil {
		return nil
	}
	if outbox.inner != nil {
		return outbox.inner.Stop()
	}
	if outbox.done != nil {
		<-outbox.done
	}
	return nil
}

func webhookRoutes(routes []config.WebhookRouteConfig) ([]webhook.Route, error) {
	return gatewaycp.WebhookRoutes(routes)
}
func secureInboxDir(workspace string) (string, error) { return gatewaycp.SecureInboxDir(workspace) }
func writeGatewayEndpoint(paths config.Paths, ep endpoint) error {
	return gatewaycp.WriteEndpoint(paths, gatewaycp.Endpoint{Network: ep.network, Address: ep.address})
}
func removeGatewayEndpoint(paths config.Paths) { gatewaycp.RemoveEndpoint(paths) }
func readGatewayEndpoint(paths config.Paths) (network, address string, found bool, err error) {
	return gatewaycp.ReadEndpoint(paths)
}

type localGatewayEventReader struct{ cursor *gateway.EventCursor }

var _ localapi.GatewayEventReader = localGatewayEventReader{}

func (r localGatewayEventReader) Read(ctx context.Context, cursor, sessionKey string, limit int) (localapi.GatewayEventPage, error) {
	page, err := r.cursor.Read(ctx, cursor, sessionKey, limit)
	if err != nil {
		return localapi.GatewayEventPage{}, mapLocalGatewayEventError(err)
	}
	events := make([]localapi.GatewayEvent, 0, len(page.Events))
	for _, event := range page.Events {
		events = append(events, localapi.GatewayEvent{Seq: event.Seq, EventID: event.EventID, Type: event.Type, Channel: event.Channel, SessionKey: event.SessionKey, Summary: event.Summary, CreatedAt: event.CreatedAt.UTC()})
	}
	return localapi.GatewayEventPage{Events: events, Cursor: page.Cursor, HasMore: page.HasMore, Reset: page.Reset, OldestSeq: page.OldestSeq, LatestSeq: page.LatestSeq}, nil
}
func mapLocalGatewayEventError(err error) error {
	if err == nil {
		return nil
	}
	switch gateway.CodeOf(err) {
	case gateway.ErrorCodeInvalidEnvelope:
		return model.WrapError(model.CodeInvalidInput, "app.gateway_events", err)
	case gateway.ErrorCodeNotFound:
		return model.WrapError(model.CodeNotFound, "app.gateway_events", err)
	default:
		return model.NewError(model.CodeInternal, "app.gateway_events", "gateway event cursor read failed")
	}
}

var _ = os.Getpid
var _ = slog.Default
var _ = time.Second

func newGatewayRecoveryCoordinator(store *sqlite.Store, retention gateway.RetentionPolicy, logger *slog.Logger) (*gateway.RecoveryCoordinator, error) {
	return gatewaycp.NewRecoveryCoordinator(store, retention, logger)
}

type subagentNoticeReconciler struct{ store *sqlite.Store }

func (r subagentNoticeReconciler) ReconcileUnknownInbox(ctx context.Context, item model.GatewayInbox) (gateway.InboxReconciliation, error) {
	return gatewaycp.SubagentNoticeReconciler{Store: r.store}.ReconcileUnknownInbox(ctx, item)
}
