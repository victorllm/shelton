package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"shelton/internal/config"
	"shelton/internal/cron"
	"shelton/internal/dashboard"
	"shelton/internal/gateway"
	"shelton/internal/localapi"
	"shelton/internal/model"
	"shelton/internal/observability"
)

const (
	// serveShutdownTimeout bounds HTTP shutdown before the runtime is closed.
	serveShutdownTimeout = 10 * time.Second
	// serveReadHeaderTimeout bounds slow request headers.
	serveReadHeaderTimeout = 10 * time.Second
)

// ServeOptions configures the resident runtime frontend.
type ServeOptions struct {
	Home       string
	Profile    string
	ConfigFile string
	Version    string
	// Commit is the injected VCS revision exposed by shelton_build_info.
	Commit string
	// Socket overrides the Unix socket path. Ignored when Listen is set.
	Socket string
	// Listen selects the transport. Empty means the Unix socket; otherwise
	// "unix:/path" or "tcp://127.0.0.1:port". TCP always requires a token.
	Listen string
	// TokenFile overrides the TCP token file path. Defaults to
	// <profile>/run/api.token.
	TokenFile string
	// RotateToken forces generation of a new TCP bearer token even when an
	// existing valid token file is present.
	RotateToken bool
	// Err defaults to the process standard error stream.
	Err io.Writer
}

// Serve runs the resident runtime until ctx is canceled or a signal arrives.
// It holds the profile lock for its whole lifetime and serves the local API.
func Serve(parent context.Context, options ServeOptions) error {
	if parent == nil {
		return model.NewError(model.CodeInvalidInput, "app.serve", "context is nil")
	}
	ctx, stop := signal.NotifyContext(parent, terminationSignals()...)
	defer stop()

	errOut := options.Err
	if errOut == nil {
		errOut = os.Stderr
	}

	runtime, err := OpenRuntime(ctx, RuntimeOptions{
		Home:       options.Home,
		Profile:    options.Profile,
		ConfigFile: options.ConfigFile,
		Version:    options.Version,
	})
	if err != nil {
		return err
	}
	defer func() {
		if err := runtime.Close(); err != nil {
			fmt.Fprintf(errOut, "shelton serve: runtime shutdown: %v\n", err)
		}
	}()

	// Recovery runs before any channel is allowed to receive or any worker is
	// started, so in-flight rows from the previous process are reclassified
	// first. While the control-plane flag is off there is no durable work to
	// recover and the legacy path is untouched.
	var recovery *gatewayRecoveryRuntime
	if runtime.cfg.Gateway.ControlPlane.Enabled {
		recovery, err = startGatewayRecovery(ctx, runtime)
		if err != nil {
			return model.WrapError(model.CodeUnavailable, "app.serve.recovery", err)
		}
		defer func() {
			if err := stopGatewayRecovery(recovery); err != nil {
				fmt.Fprintf(errOut, "shelton serve: recovery shutdown: %v\n", err)
			}
		}()
	}

	// Retention cleanup starts once the runtime owns the profile and recovery
	// has finished, so background pruning cannot race startup recovery. Its
	// first pass runs immediately; later passes are best-effort.
	janitor := newRuntimeRetentionJanitor(runtime)
	janitor.start()
	defer janitor.stop()

	// External channels have exactly one owner. With the flag on they hand
	// every verified event to the durable inbox and the legacy routers are not
	// started at all; with it off the v1.0 routing path is untouched.
	var (
		messaging    *gatewayRunner
		plane        *localCommandPlane
		controlPlane *gatewayControlPlane
	)
	if runtime.cfg.Gateway.ControlPlane.Enabled {
		plane, err = newLocalCommandPlane(runtime)
		if err != nil {
			return model.WrapError(model.CodeInternal, "app.serve.control_plane", err)
		}
		controlPlane, err = startGatewayControlPlane(ctx, runtime, plane)
		if err != nil {
			return model.WrapError(model.CodeUnavailable, "app.serve.gateway", err)
		}
		defer func() {
			if err := controlPlane.stop(); err != nil {
				fmt.Fprintf(errOut, "shelton serve: gateway control plane shutdown: %v\n", err)
			}
		}()
	} else {
		messaging, err = startGateway(ctx, runtime)
		if err != nil {
			return model.WrapError(model.CodeUnavailable, "app.serve.gateway", err)
		}
		defer func() {
			if err := stopGateway(messaging); err != nil {
				fmt.Fprintf(errOut, "shelton serve: gateway shutdown: %v\n", err)
			}
		}()
	}

	// Durable outbound delivery belongs to the control plane. It starts after
	// the adapters so outbox senders target a live channel, and before cron so
	// recovered results can send immediately. While the flag is off the legacy
	// gateway deliverer stays authoritative and no outbox worker runs.
	var outbox *outboxRuntime
	if runtime.cfg.Gateway.ControlPlane.Enabled {
		var senders gateway.OutboxSenderResolver
		switch {
		case controlPlane != nil:
			senders = controlPlane
		case messaging != nil:
			senders = messaging
		}
		outbox, err = startOutbox(ctx, runtime, senders)
		if err != nil {
			return model.WrapError(model.CodeUnavailable, "app.serve.outbox", err)
		}
		defer func() {
			if err := stopOutbox(outbox); err != nil {
				fmt.Fprintf(errOut, "shelton serve: outbox shutdown: %v\n", err)
			}
		}()
	}

	// The scheduler starts after the gateway so cron delivery targets are
	// available, and stops before it on shutdown.
	var deliverer cron.Deliverer
	if runtime.cfg.Gateway.ControlPlane.Enabled && runtime.cfg.Cron.Enabled {
		internal, err := newCronInternalDeliverer(runtime)
		if err != nil {
			return model.WrapError(model.CodeInternal, "app.serve.control_plane", err)
		}
		if err := recoverCronDeliveries(ctx, runtime, internal); err != nil {
			return model.WrapError(model.CodeUnavailable, "app.serve.cron_recovery", err)
		}
		deliverer = internal
	} else if messaging != nil {
		deliverer = messaging
	}
	scheduler, err := startCron(ctx, runtime, deliverer)
	if err != nil {
		return model.WrapError(model.CodeUnavailable, "app.serve.cron", err)
	}
	defer func() {
		if err := stopCron(scheduler); err != nil {
			fmt.Fprintf(errOut, "shelton serve: cron shutdown: %v\n", err)
		}
	}()

	endpoint, err := resolveEndpoint(runtime, options.Socket, options.Listen)
	if err != nil {
		return err
	}

	listener, token, tokenFile, err := openEndpoint(runtime, endpoint, options.TokenFile, options.RotateToken)
	if err != nil {
		return err
	}
	defer func() { _ = listener.Close() }()
	if err := writeGatewayEndpoint(runtime.Paths(), endpoint); err != nil {
		return err
	}
	defer removeGatewayEndpoint(runtime.Paths())

	dash, err := dashboard.New(dashboard.Options{Data: runtime, Logger: runtime.Logger()})
	if err != nil {
		return model.WrapError(model.CodeInternal, "app.serve.dashboard", err)
	}

	// The Local API only routes through the unified command service when the
	// control plane is enabled. While the flag is off, the old protocol stays
	// authoritative and the command endpoint is not advertised. The plane is
	// shared with the external gateway so both entries derive identity from the
	// same resolvers.
	var (
		commands      localapi.CommandRuntime
		gatewayEvents localapi.GatewayEventReader
		limiter       inboundLimiterStats
	)
	if plane != nil {
		commands = plane
		limiter = plane.limiter
		// The events cursor reads only the observation projection. It is
		// mounted together with the control plane; with the flag off the route
		// answers 404 and no projection is read.
		cursor, err := gateway.NewEventCursor(runtime.store)
		if err != nil {
			return model.WrapError(model.CodeInternal, "app.serve.gateway_events", err)
		}
		gatewayEvents = localGatewayEventReader{cursor: cursor}
	}

	var channels channelHealthSource
	if controlPlane != nil {
		channels = controlPlane
	}
	limits := runtime.controlPlaneLimits()
	metrics := newMetricsCollector(metricsOptions{
		runtime:    runtime,
		store:      runtime.store,
		gateway:    runtime.cfg.Gateway.ControlPlane.Enabled,
		channels:   channels,
		limiter:    limiter,
		cron:       runtime.cfg.Cron.Enabled,
		version:    options.Version,
		commit:     options.Commit,
		histograms: runtime.metrics,
	})
	api, err := localapi.NewServer(localapi.Options{
		Runtime:         runtime,
		Commands:        commands,
		ContractSession: runtime.ContractSessionService(),
		ContractModel:   runtime.ContractModelService(),
		ContractCommand: runtime.ContractCommandService(),
		GatewayEvents:   gatewayEvents,
		Metrics:         metrics,
		Token:           token,
		Version:         options.Version,
		Logger:          runtime.Logger(),
		Workspace:       localHealthWorkspace(runtime.cfg),
		Health: healthReporter{
			runtime:          runtime,
			gateway:          messaging,
			scheduler:        scheduler,
			controlPlane:     runtime.cfg.Gateway.ControlPlane.Enabled,
			controlPlaneLive: controlPlane,
			outbox:           outbox,
			recovery:         recovery,
			limiter:          limiter,
			inboxQueue: queueThresholds{
				Capacity:   limits.inboxCapacity,
				Warn:       limits.backlogWarn,
				OldestWarn: limits.oldestPendingWarn,
			},
			outboxQueue: queueThresholds{
				Capacity:   limits.outboxCapacity,
				Warn:       limits.backlogWarn,
				OldestWarn: limits.oldestPendingWarn,
			},
		},
		Dashboard: dash,
	})
	if err != nil {
		return model.WrapError(model.CodeInternal, "app.serve", err)
	}

	server := &http.Server{
		Handler:           api.Handler(),
		ReadHeaderTimeout: serveReadHeaderTimeout,
		IdleTimeout:       2 * time.Minute,
		// Request contexts inherit the serve context so SSE handlers exit when
		// shutdown starts; otherwise Shutdown would wait on live event streams.
		BaseContext: func(net.Listener) context.Context { return ctx },
	}

	fmt.Fprintf(errOut, "shelton serve: profile %q listening on %s\n",
		runtime.Paths().Profile, listener.Addr())
	if tokenFile != "" {
		fmt.Fprintf(errOut, "shelton serve: TCP token file %s (mode 0600)\n", tokenFile)
	}
	if endpoint.network == "tcp" {
		fmt.Fprintf(errOut, "shelton serve: dashboard http://%s/dashboard/ (bearer token required)\n",
			listener.Addr())
	} else {
		fmt.Fprintf(errOut, "shelton serve: dashboard mounted at /dashboard/ on the Unix socket "+
			"(use --listen tcp://127.0.0.1:PORT for browser access)\n")
	}

	serveErr := make(chan error, 1)
	go func() {
		serveErr <- server.Serve(listener)
	}()

	select {
	case err := <-serveErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return model.WrapError(model.CodeInternal, "app.serve", err)
		}
		return nil
	case <-ctx.Done():
		runtime.Logger().Info("local API shutting down",
			observability.Component("app.serve"))
		shutdownCtx, cancel := context.WithTimeout(context.Background(), serveShutdownTimeout)
		defer cancel()
		if err := stopCron(scheduler); err != nil {
			runtime.Logger().Warn("cron shutdown",
				observability.Component("app.serve"),
				observability.Err(err))
		}
		if err := stopOutbox(outbox); err != nil {
			runtime.Logger().Warn("outbox shutdown",
				observability.Component("app.serve"),
				observability.Err(err))
		}
		if err := controlPlane.stop(); err != nil {
			runtime.Logger().Warn("gateway control plane shutdown",
				observability.Component("app.serve"),
				observability.Err(err))
		}
		if err := stopGateway(messaging); err != nil {
			runtime.Logger().Warn("gateway shutdown",
				observability.Component("app.serve"),
				observability.Err(err))
		}
		if err := stopGatewayRecovery(recovery); err != nil {
			runtime.Logger().Warn("recovery shutdown",
				observability.Component("app.serve"),
				observability.Err(err))
		}
		if err := server.Shutdown(shutdownCtx); err != nil {
			_ = server.Close()
			return model.WrapError(model.CodeInternal, "app.serve", err)
		}
		return nil
	}
}

// endpoint describes the resolved local API transport.
type endpoint struct {
	network string
	address string
}

// resolveEndpoint applies options and config defaults to the listener.
func resolveEndpoint(runtime *Runtime, socketOverride, listen string) (endpoint, error) {
	listen = strings.TrimSpace(listen)
	if listen == "" {
		socket, err := resolveSocketPath(runtime, socketOverride)
		if err != nil {
			return endpoint{}, err
		}
		return endpoint{network: "unix", address: socket}, nil
	}
	parsed, err := url.Parse(listen)
	if err != nil {
		return endpoint{}, model.WrapErrorf(model.CodeInvalidInput, "app.serve.listen", err, "%q", listen)
	}
	switch parsed.Scheme {
	case "unix":
		if parsed.Host != "" {
			return endpoint{}, model.NewError(model.CodeInvalidInput, "app.serve.listen",
				"unix listen address must use unix:/absolute/path")
		}
		path := parsed.Path
		if !strings.HasPrefix(path, "/") {
			return endpoint{}, model.NewError(model.CodeInvalidInput, "app.serve.listen",
				"unix listen address must be absolute")
		}
		return endpoint{network: "unix", address: path}, nil
	case "tcp":
		address := parsed.Host
		if address == "" {
			return endpoint{}, model.NewError(model.CodeInvalidInput, "app.serve.listen",
				"tcp listen address must be host:port")
		}
		if err := requireLoopback(address); err != nil {
			return endpoint{}, err
		}
		return endpoint{network: "tcp", address: address}, nil
	default:
		return endpoint{}, model.NewError(model.CodeInvalidInput, "app.serve.listen",
			fmt.Sprintf("unsupported listen scheme %q; use unix:/path or tcp://127.0.0.1:port", parsed.Scheme))
	}
}

// localHealthWorkspace reports the absolute workspace a local-editor client may
// attach to. The ssh backend's workspace is remote, so it is deliberately not
// advertised.
func localHealthWorkspace(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	switch strings.TrimSpace(cfg.Terminal.Backend) {
	case "", "local", "docker":
	default:
		return ""
	}
	workspace, err := filepath.Abs(strings.TrimSpace(cfg.Agent.Workspace))
	if err != nil {
		return ""
	}
	return workspace
}

// resolveSocketPath returns the Unix socket the runtime should use. It must
// match the path attach derives from the same config.
func resolveSocketPath(runtime *Runtime, override string) (string, error) {
	return socketPathFor(runtime.Paths(), runtime.Config(), override)
}

// socketPathFor applies the shared socket precedence used by serve and attach.
func socketPathFor(paths config.Paths, cfg *config.Config, override string) (string, error) {
	path := strings.TrimSpace(override)
	if path == "" {
		cfgSocket := ""
		if cfg != nil {
			cfgSocket = strings.TrimSpace(cfg.Server.Socket)
		}
		if cfgSocket != "" {
			expanded, err := config.ExpandPath(cfgSocket)
			if err != nil {
				return "", model.WrapError(model.CodeInvalidInput, "app.socket", err)
			}
			path = expanded
		} else {
			path = paths.SocketFile()
		}
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", model.WrapErrorf(model.CodeInvalidInput, "app.socket", err, "%q", path)
	}
	return absolute, nil
}

// openEndpoint creates the listener and, for TCP, a random bearer token.
func openEndpoint(runtime *Runtime, resolved endpoint, tokenFileOverride string, rotate bool) (net.Listener, string, string, error) {
	switch resolved.network {
	case "unix":
		listener, err := listenUnix(resolved.address)
		if err != nil {
			return nil, "", "", model.WrapErrorf(model.CodeUnavailable, "app.serve.listen", err,
				"%s", resolved.address)
		}
		return listener, "", "", nil
	case "tcp":
		listener, err := net.Listen("tcp", resolved.address)
		if err != nil {
			return nil, "", "", model.WrapErrorf(model.CodeUnavailable, "app.serve.listen", err,
				"%s", resolved.address)
		}
		tokenFile := strings.TrimSpace(tokenFileOverride)
		if tokenFile == "" {
			tokenFile = filepath.Join(runtime.Paths().RunDir(), "api.token")
		}
		token := ""
		if !rotate {
			token = reuseTokenFile(tokenFile)
		}
		if token == "" {
			token, err = randomToken()
			if err != nil {
				_ = listener.Close()
				return nil, "", "", err
			}
			if err := writeTokenFile(tokenFile, token); err != nil {
				_ = listener.Close()
				return nil, "", "", err
			}
		}
		return listener, token, tokenFile, nil
	default:
		return nil, "", "", model.NewError(model.CodeInternal, "app.serve.listen",
			fmt.Sprintf("unsupported network %q", resolved.network))
	}
}

func requireLoopback(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return model.WrapError(model.CodeInvalidInput, "app.serve.listen", err)
	}
	if strings.EqualFold(host, "localhost") {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return model.NewError(model.CodeInvalidInput, "app.serve.listen",
			fmt.Sprintf("tcp host %q must be an IP literal or localhost", host))
	}
	if !ip.IsLoopback() {
		return model.NewError(model.CodeInvalidInput, "app.serve.listen",
			fmt.Sprintf("tcp host %q is not loopback; refusing to expose the local API", host))
	}
	return nil
}

// reuseTokenFile returns the token when the existing file is a private regular
// file with a usable token. Any unsafe or malformed file is ignored and will be
// replaced by a newly generated token.
func reuseTokenFile(path string) string {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return ""
	}
	if info.Size() > 4096 {
		return ""
	}
	token, err := readTokenFile(path)
	if err != nil || len(token) < 16 {
		return ""
	}
	return token
}

func randomToken() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", model.WrapError(model.CodeInternal, "app.serve.token", err)
	}
	return hex.EncodeToString(raw[:]), nil
}

// writeTokenFile stores the TCP bearer token with 0600 permissions.
func writeTokenFile(path, token string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return model.NewError(model.CodeInvalidInput, "app.serve.token", "token file path is empty")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return model.WrapError(model.CodeInternal, "app.serve.token", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return model.WrapError(model.CodeInternal, "app.serve.token", err)
	}
	tmp, err := os.CreateTemp(dir, ".api-token-*")
	if err != nil {
		return model.WrapError(model.CodeInternal, "app.serve.token", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return model.WrapError(model.CodeInternal, "app.serve.token", err)
	}
	if _, err := tmp.WriteString(token + "\n"); err != nil {
		cleanup()
		return model.WrapError(model.CodeInternal, "app.serve.token", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return model.WrapError(model.CodeInternal, "app.serve.token", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return model.WrapError(model.CodeInternal, "app.serve.token", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return model.WrapError(model.CodeInternal, "app.serve.token", err)
	}
	return nil
}

func readTokenFile(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", model.WrapError(model.CodeInvalidInput, "app.serve.token", err)
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", model.NewError(model.CodeInvalidInput, "app.serve.token",
			"token file is empty")
	}
	return token, nil
}
