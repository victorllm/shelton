package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"shelton/internal/agent"
	"shelton/internal/command"
	"shelton/internal/config"
	"shelton/internal/localapi"
	"shelton/internal/model"
	"shelton/internal/session"
)

const (
	// attachHealthTimeout bounds the initial connectivity probe.
	attachHealthTimeout = 3 * time.Second
	// attachRequestTimeout bounds one non-streaming local API call.
	attachRequestTimeout = 15 * time.Second
	// attachCompactionTimeout bounds /compact, which may call the summary
	// model and can legitimately outlive a normal command request.
	attachCompactionTimeout = 5 * time.Minute
	// attachReconnectMaxDelay caps event-stream reconnect backoff.
	attachReconnectMaxDelay = 5 * time.Second
)

// AttachOptions configures the thin local API client. Attach never opens the
// profile database; every turn runs in the resident runtime.
type AttachOptions struct {
	Home       string
	Profile    string
	ConfigFile string
	Version    string
	// SessionKey defaults to cli:local:default.
	SessionKey string
	// ResumeSessionID resolves a persisted session id to its active segment's
	// key before attaching. It is mutually exclusive with SessionKey and never
	// creates a session.
	ResumeSessionID string
	// Socket overrides the Unix socket path.
	Socket string
	// ServerURL selects a TCP endpoint instead of the Unix socket.
	ServerURL string
	// Token is the TCP bearer token. Empty reads TokenFile.
	Token     string
	TokenFile string
	// In, Out and Err default to the process standard streams.
	In  io.Reader
	Out io.Writer
	Err io.Writer
}

// AttachResult reports the session attached to when the client exits.
type AttachResult struct {
	SessionKey string
	SessionID  string
	Turns      int
}

// Attach connects to a running `shelton serve` and runs the REPL over the
// local API. A disconnect leaves the turn and the session in the runtime; the
// client reconnects to the same session key.
func Attach(parent context.Context, options AttachOptions) (AttachResult, error) {
	result := AttachResult{}
	if parent == nil {
		return result, model.NewError(model.CodeInvalidInput, "app.attach", "context is nil")
	}
	ctx, stop := signal.NotifyContext(parent, terminationSignals()...)
	defer stop()

	in := options.In
	if in == nil {
		in = os.Stdin
	}
	out := options.Out
	if out == nil {
		out = os.Stdout
	}
	errOut := options.Err
	if errOut == nil {
		errOut = os.Stderr
	}

	requestedKey := strings.TrimSpace(options.SessionKey)
	resumeID := strings.TrimSpace(options.ResumeSessionID)
	if requestedKey != "" && resumeID != "" {
		return result, model.NewError(model.CodeInvalidInput, "app.attach",
			"--session and --resume are mutually exclusive")
	}
	key := ""
	if resumeID == "" {
		var err error
		key, err = normalizeAttachKey(requestedKey)
		if err != nil {
			return result, err
		}
		result.SessionKey = key
	}

	res, err := config.LoadAndValidate(config.Options{
		Home:       options.Home,
		Profile:    options.Profile,
		ConfigFile: options.ConfigFile,
	})
	if err != nil {
		return result, err
	}

	client, endpoint, err := attachClient(options, res)
	if err != nil {
		return result, err
	}
	defer client.CloseIdleConnections()

	healthCtx, cancelHealth := context.WithTimeout(ctx, attachHealthTimeout)
	health, healthErr := client.Health(healthCtx)
	cancelHealth()
	if healthErr != nil {
		return result, model.WrapErrorf(model.CodeUnavailable, "app.attach", healthErr,
			"no running Shelton runtime at %s; start `shelton serve` first", endpoint)
	}

	if resumeID != "" {
		resolveCtx, cancelResolve := context.WithTimeout(ctx, attachRequestTimeout)
		resolved, resolveErr := client.ResolveSession(resolveCtx, resumeID)
		cancelResolve()
		if resolveErr != nil {
			return result, resumeAttachError(resumeID, resolveErr)
		}
		key = strings.TrimSpace(resolved.SessionKey)
		if err := session.ValidateKey(key); err != nil {
			return result, model.WrapErrorf(model.CodeConflict, "app.attach", err,
				"session %q resolved to an unusable binding", resumeID)
		}
		result.SessionKey = key
	}

	stream, err := client.Subscribe(ctx, key)
	if err != nil {
		return result, err
	}
	defer stream.Close()

	status, err := client.SessionStatus(ctx, key)
	if err != nil {
		return result, err
	}
	result.SessionID = status.SessionID

	writeAttachBanner(out, options.Version, res.Paths.Profile, endpoint, key, status.SessionID)

	runtime := &attachRuntime{
		client:       client,
		key:          key,
		in:           in,
		out:          out,
		errOut:       errOut,
		renderer:     &streamRenderer{out: out, errOut: errOut},
		stream:       stream,
		events:       stream.Events(),
		seen:         make(map[string]bool),
		streamed:     make(map[string]bool),
		queueMode:    status.QueueMode,
		inFlight:     0,
		controlPlane: health.HasFeature(localapi.FeatureControlPlane),
	}
	if status.State == string(session.StateRunning) {
		runtime.inFlight = 1
	}
	// History is not replayed; seeding the seen set keeps a later terminal
	// sync from printing old assistant messages.
	runtime.seedSeen(ctx)
	result, runErr := runtime.run(ctx)
	runtime.closeStream()
	return result, runErr
}

// normalizeAttachKey applies the CLI default and validates the key shape.
func normalizeAttachKey(requested string) (string, error) {
	key := strings.TrimSpace(requested)
	if !strings.Contains(key, ":") {
		// A bare value is a local user name; the full key keeps the shape
		// required by design.md §13.2.
		normalized, err := session.LocalCLIKey(key)
		if err != nil {
			return "", err
		}
		key = normalized
	}
	if err := session.ValidateKey(key); err != nil {
		return "", err
	}
	return key, nil
}

// resumeAttachError turns a resolve failure into guidance the CLI can print.
// A missing session and a non-attachable session are terminal: retrying the
// same identifier will not help.
func resumeAttachError(identifier string, err error) error {
	var apiErr *localapi.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.StatusCode {
		case http.StatusNotFound:
			return model.WrapErrorf(model.CodeNotFound, "app.attach", err,
				"no persisted session matches %q; run `shelton session list` to find one", identifier)
		case http.StatusConflict:
			return model.WrapErrorf(model.CodeConflict, "app.attach", err,
				"session %q cannot be attached", identifier)
		}
	}
	return model.WrapErrorf(model.CodeUnavailable, "app.attach", err,
		"resolve session %q", identifier)
}

func attachClient(options AttachOptions, res *config.Result) (*localapi.Client, string, error) {
	if strings.TrimSpace(options.ServerURL) == "" && strings.TrimSpace(options.Socket) == "" {
		network, address, found, err := readGatewayEndpoint(res.Paths)
		if err != nil {
			return nil, "", model.WrapError(model.CodeUnavailable, "app.attach.discovery", err)
		}
		if found {
			if network == "tcp" {
				// Discovery records the listener transport; the HTTP client
				// expects an http(s) base URL.
				options.ServerURL = "http://" + address
			} else {
				options.Socket = address
			}
		}
	}
	if strings.TrimSpace(options.ServerURL) != "" {
		token := strings.TrimSpace(options.Token)
		tokenFile := strings.TrimSpace(options.TokenFile)
		usedTokenFile := ""
		if token == "" {
			if tokenFile == "" {
				tokenFile = filepath.Join(res.Paths.RunDir(), "api.token")
			}
			loaded, err := readTokenFile(tokenFile)
			if err != nil {
				return nil, "", model.WrapErrorf(model.CodeInvalidInput, "app.attach.token", err,
					"read TCP token from %s or pass --token", tokenFile)
			}
			token = loaded
			usedTokenFile = tokenFile
		}
		client, err := localapi.NewTCPClient(options.ServerURL, token)
		if err != nil {
			return nil, "", model.WrapError(model.CodeInvalidInput, "app.attach", err)
		}
		if usedTokenFile != "" {
			client.SetTokenFile(usedTokenFile)
		}
		return client, options.ServerURL, nil
	}
	socket, err := socketPathFor(res.Paths, res.Config, options.Socket)
	if err != nil {
		return nil, "", err
	}
	client, err := localapi.NewUnixClient(socket)
	if err != nil {
		return nil, "", model.WrapError(model.CodeInvalidInput, "app.attach", err)
	}
	return client, "unix:" + socket, nil
}

func writeAttachBanner(w io.Writer, version, profile, endpoint, key, sessionID string) {
	label := "Shelton"
	if version = strings.TrimSpace(version); version != "" {
		label += " " + version
	}
	fmt.Fprintf(w, "%s (attach)\n", label)
	fmt.Fprintf(w, "profile: %s\n", profile)
	fmt.Fprintf(w, "runtime: %s\n", endpoint)
	fmt.Fprintf(w, "session: %s\n", key)
	fmt.Fprintf(w, "session id: %s\n", sessionID)
	fmt.Fprintln(w, "Type /help for commands, /exit to quit.")
}

// attachRuntime is the attach REPL state. All HTTP calls are synchronous; the
// event loop is a single goroutine so rendered output stays ordered.
type attachRuntime struct {
	client   *localapi.Client
	key      string
	in       io.Reader
	out      io.Writer
	errOut   io.Writer
	renderer *streamRenderer

	stream *localapi.Subscription
	events <-chan model.Event

	// seen contains message ids already accounted for; streamed tracks turn
	// ids whose assistant text arrived live.
	seen     map[string]bool
	streamed map[string]bool
	// inFlight counts submitted turns that have not finished or been rendered.
	inFlight  int
	queueMode bool
	inputDone bool
	turns     int
	sessionID string
	// controlPlane routes every line except /exit through the runtime's unified
	// command service. Without it the pre-control-plane client-side handling
	// stays authoritative so older servers remain usable.
	controlPlane bool
}

func (a *attachRuntime) run(ctx context.Context) (AttachResult, error) {
	result := AttachResult{SessionKey: a.key, SessionID: a.sessionID}
	lines := readLines(ctx, a.in)
	for {
		select {
		case <-ctx.Done():
			return result, model.WrapError(model.CodeCanceled, "app.attach", ctx.Err())
		case event, ok := <-a.events:
			if !ok {
				if ctx.Err() != nil {
					return result, model.WrapError(model.CodeCanceled, "app.attach", ctx.Err())
				}
				a.events = nil
				fmt.Fprintln(a.errOut, "event stream disconnected; reconnecting...")
				if !a.reconnect(ctx) {
					return result, model.WrapError(model.CodeCanceled, "app.attach", ctx.Err())
				}
				// A turn may have finished (or been canceled by a runtime
				// restart) while the input was already closed. Exit rather than
				// waiting for an event that will never arrive.
				if a.inputDone && a.inFlight == 0 {
					result.SessionID = a.sessionID
					result.Turns = a.turns
					return result, nil
				}
				continue
			}
			a.handleEvent(ctx, event)
			result.SessionID = a.sessionID
			if a.inputDone && a.inFlight == 0 {
				result.Turns = a.turns
				return result, nil
			}
		case item, ok := <-lines:
			if !ok {
				lines = nil
				a.inputDone = true
				if a.inFlight == 0 {
					result.SessionID = a.sessionID
					result.Turns = a.turns
					return result, nil
				}
				continue
			}
			if item.err != nil {
				return result, item.err
			}
			line := strings.TrimSpace(item.line)
			if line == "" {
				continue
			}
			outcome, err := a.handleLine(ctx, line)
			if err != nil {
				return result, err
			}
			result.SessionID = a.sessionID
			if outcome == attachExit {
				result.Turns = a.turns
				return result, nil
			}
		}
	}
}

type attachAction int

const (
	attachHandled attachAction = iota
	attachSubmitted
	attachExit
)

func (a *attachRuntime) handleLine(ctx context.Context, line string) (attachAction, error) {
	if a.controlPlane {
		// /exit disconnects the client; it never reaches the runtime. Everything
		// else, including /help and approval commands, is classified by the
		// shared command service so attach semantics match every other channel.
		if isExitLine(line) {
			return attachExit, nil
		}
		return a.command(ctx, line)
	}

	// Deprecated legacy client-side command fallback used only against old
	// servers without the control_plane feature; v1.16 keeps it for wire
	// compatibility.
	registry := command.Default()
	invocation, err := registry.Parse(line)
	if err != nil {
		var ambiguous *command.AmbiguousCommandError
		switch {
		case errors.Is(err, command.ErrNotCommand):
			return a.submit(ctx, line, a.queueMode)
		case errors.As(err, &ambiguous):
			fmt.Fprintf(a.errOut, "ambiguous command %q\n", "/"+ambiguous.Prefix)
			return attachHandled, nil
		default:
			// Unknown slash commands may still be /<skill> invocations; the
			// runtime expands those before submitting.
			return a.submit(ctx, line, a.queueMode)
		}
	}
	switch invocation.Name {
	case command.NameExit:
		return attachExit, nil
	case command.NameHelp:
		writeAttachHelp(a.out)
		return attachHandled, nil
	case command.NameStop:
		return attachHandled, a.stop(ctx)
	case command.NameStatus:
		return attachHandled, a.status(ctx)
	case command.NameQueue:
		return a.queue(ctx, invocation.RawArgs)
	case command.NameApprove:
		return attachHandled, a.approve(ctx, invocation.RawArgs)
	case command.NameDeny:
		return attachHandled, a.deny(ctx, invocation.RawArgs)
	case command.NameNew:
		return attachHandled, a.newSession(ctx)
	default:
		fmt.Fprintf(a.errOut, "error: /%s is not available in attach mode\n", invocation.Name)
		return attachHandled, nil
	}
}

// isExitLine reports whether line resolves to the /exit command. Parse errors
// and unknown names are not exit so the runtime can reject them consistently.
func isExitLine(line string) bool {
	invocation, err := command.Default().Parse(strings.TrimSpace(line))
	if err != nil {
		return false
	}
	return invocation.Name == command.NameExit
}

// command sends one line through the Local API command endpoint. The response
// tells attach which local state to update and what to print; no command is
// interpreted client-side.
func (a *attachRuntime) command(ctx context.Context, line string) (attachAction, error) {
	timeout := attachRequestTimeout
	if invocation, err := command.Default().Parse(strings.TrimSpace(line)); err == nil &&
		invocation.Name == command.NameCompact {
		timeout = attachCompactionTimeout
	}
	requestCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	response, err := a.client.Command(requestCtx, a.key, line, a.queueMode)
	if err != nil {
		if ctx.Err() != nil {
			return attachHandled, model.WrapError(model.CodeCanceled, "app.attach", ctx.Err())
		}
		fmt.Fprintf(a.errOut, "error: %v\n", err)
		return attachHandled, nil
	}
	if response.SessionID != "" {
		a.sessionID = response.SessionID
	}
	a.queueMode = response.QueueMode
	switch response.Outcome {
	case localapi.CommandOutcomeMessage, localapi.CommandOutcomeSkill:
		a.inFlight++
		return attachSubmitted, nil
	case localapi.CommandOutcomeHandled:
		if response.Name == string(command.NameNew) {
			return a.afterNewSession(ctx, response.Text)
		}
		if response.Queued {
			a.inFlight++
		}
		if response.Text != "" {
			fmt.Fprintln(a.out, response.Text)
		}
		return attachHandled, nil
	case localapi.CommandOutcomeRejected:
		if response.Text != "" {
			fmt.Fprintln(a.errOut, response.Text)
		}
		return attachHandled, nil
	default:
		fmt.Fprintf(a.errOut, "error: unrecognized command outcome %q\n", response.Outcome)
		return attachHandled, nil
	}
}

// afterNewSession mirrors the legacy /new flow after the runtime has already
// created the session: drop stream state and resubscribe to the same key.
func (a *attachRuntime) afterNewSession(ctx context.Context, text string) (attachAction, error) {
	a.closeStream()
	a.seen = make(map[string]bool)
	a.streamed = make(map[string]bool)
	a.inFlight = 0
	a.events = nil
	if !a.reconnect(ctx) {
		return attachHandled, model.WrapError(model.CodeCanceled, "app.attach", ctx.Err())
	}
	if text != "" {
		fmt.Fprintln(a.out, text)
	}
	return attachHandled, nil
}

func (a *attachRuntime) submit(ctx context.Context, text string, queue bool) (attachAction, error) {
	submitCtx, cancel := context.WithTimeout(ctx, attachRequestTimeout)
	defer cancel()
	submitted, err := a.client.Submit(submitCtx, a.key, text, queue)
	if err != nil {
		if ctx.Err() != nil {
			return attachHandled, model.WrapError(model.CodeCanceled, "app.attach", ctx.Err())
		}
		fmt.Fprintf(a.errOut, "error: %v\n", err)
		return attachHandled, nil
	}
	a.sessionID = submitted.SessionID
	a.inFlight++
	return attachSubmitted, nil
}

func (a *attachRuntime) stop(ctx context.Context) error {
	requestCtx, cancel := context.WithTimeout(ctx, attachRequestTimeout)
	defer cancel()
	stopped, err := a.client.Interrupt(requestCtx, a.key)
	if err != nil {
		fmt.Fprintf(a.errOut, "error: %v\n", err)
		return nil
	}
	if stopped {
		fmt.Fprintln(a.out, "stopping the current turn...")
	} else {
		fmt.Fprintln(a.out, "nothing is running")
	}
	return nil
}

func (a *attachRuntime) status(ctx context.Context) error {
	requestCtx, cancel := context.WithTimeout(ctx, attachRequestTimeout)
	defer cancel()
	status, err := a.client.SessionStatus(requestCtx, a.key)
	if err != nil {
		fmt.Fprintf(a.errOut, "error: %v\n", err)
		return nil
	}
	a.sessionID = status.SessionID
	fmt.Fprintf(a.out, "session: %s\n", status.SessionID)
	fmt.Fprintf(a.out, "state: %s\n", status.State)
	fmt.Fprintf(a.out, "queue mode: %s\n", onOff(a.queueMode))
	fmt.Fprintf(a.out, "queued: %d\n", status.Queued)
	fmt.Fprintf(a.out, "model: %s\n", status.Model)
	fmt.Fprintf(a.out, "session status: %s\n", status.Status)
	fmt.Fprintf(a.out, "messages: %d\n", status.Messages)
	fmt.Fprintf(a.out, "pending approvals: %d\n", len(status.PendingApprovals))
	for _, pending := range status.PendingApprovals {
		fmt.Fprintf(a.out, "  %s: %s: %s\n", pending.ID, pending.ToolName,
			summarizeForStatus(pending.Command, commandSummaryRunes))
	}
	return nil
}

func (a *attachRuntime) queue(ctx context.Context, rawArgs string) (attachAction, error) {
	rawArgs = strings.TrimSpace(rawArgs)
	if rawArgs == "" {
		a.queueMode = !a.queueMode
		if a.queueMode {
			fmt.Fprintln(a.out, "queue mode on: new messages wait for the current turn")
		} else {
			fmt.Fprintln(a.out, "queue mode off: new messages interrupt the current turn")
		}
		return attachHandled, nil
	}
	return a.submit(ctx, rawArgs, true)
}

func (a *attachRuntime) approve(ctx context.Context, rawArgs string) error {
	fields := strings.Fields(rawArgs)
	if len(fields) == 0 || len(fields) > 2 {
		fmt.Fprintln(a.out, "usage: /approve <id> [session|always|confirm]")
		return nil
	}
	decision := "once"
	if len(fields) == 2 {
		decision = strings.ToLower(fields[1])
	}
	switch decision {
	case "once", "session", "always", "confirm":
	default:
		fmt.Fprintf(a.errOut, "error: unsupported approval decision %q\n", decision)
		return nil
	}
	requestCtx, cancel := context.WithTimeout(ctx, attachRequestTimeout)
	defer cancel()
	resolved, err := a.client.ResolveApproval(requestCtx, fields[0], decision)
	if err != nil {
		fmt.Fprintf(a.errOut, "error: %v\n", err)
		return nil
	}
	if resolved.ConfirmationRequired {
		fmt.Fprintf(a.out, "reply /approve %s confirm to persist this command\n", resolved.ApprovalID)
		return nil
	}
	fmt.Fprintf(a.out, "approval %s: %s\n", resolved.ApprovalID, resolved.Decision)
	return nil
}

func (a *attachRuntime) deny(ctx context.Context, rawArgs string) error {
	fields := strings.Fields(rawArgs)
	if len(fields) != 1 {
		fmt.Fprintln(a.out, "usage: /deny <id>")
		return nil
	}
	requestCtx, cancel := context.WithTimeout(ctx, attachRequestTimeout)
	defer cancel()
	resolved, err := a.client.ResolveApproval(requestCtx, fields[0], "deny")
	if err != nil {
		fmt.Fprintf(a.errOut, "error: %v\n", err)
		return nil
	}
	fmt.Fprintf(a.out, "approval %s: %s\n", resolved.ApprovalID, resolved.Decision)
	return nil
}

func (a *attachRuntime) newSession(ctx context.Context) error {
	requestCtx, cancel := context.WithTimeout(ctx, attachRequestTimeout)
	defer cancel()
	sessionID, err := a.client.NewSession(requestCtx, a.key)
	if err != nil {
		fmt.Fprintf(a.errOut, "error: %v\n", err)
		return nil
	}
	a.closeStream()
	a.seen = make(map[string]bool)
	a.streamed = make(map[string]bool)
	a.inFlight = 0
	a.sessionID = sessionID
	a.events = nil
	if !a.reconnect(ctx) {
		return model.WrapError(model.CodeCanceled, "app.attach", ctx.Err())
	}
	fmt.Fprintf(a.out, "new session: %s\n", sessionID)
	return nil
}

// reconnect re-subscribes to the same session key with bounded backoff.
func (a *attachRuntime) reconnect(ctx context.Context) bool {
	delay := 200 * time.Millisecond
	for {
		if ctx.Err() != nil {
			return false
		}
		stream, err := a.client.Subscribe(ctx, a.key)
		if err == nil {
			a.stream = stream
			a.events = stream.Events()
			if status, statusErr := a.client.SessionStatus(ctx, a.key); statusErr == nil {
				a.sessionID = status.SessionID
				a.queueMode = status.QueueMode
				if status.State != string(session.StateRunning) && status.Queued == 0 {
					a.inFlight = 0
				} else if a.inFlight == 0 {
					a.inFlight = 1
				}
			}
			fmt.Fprintln(a.errOut, "reconnected")
			a.syncMessages(ctx, false)
			return true
		}
		if !sleepContext(ctx, delay) {
			return false
		}
		if delay < attachReconnectMaxDelay {
			delay *= 2
			if delay > attachReconnectMaxDelay {
				delay = attachReconnectMaxDelay
			}
		}
	}
}

func (a *attachRuntime) handleEvent(ctx context.Context, event model.Event) {
	a.renderer.handle(event)
	switch event.Type {
	case model.EventTurnStarted:
		// Submit already counted this turn; adopt turns that started while
		// attached mid-flight so EOF waits for them.
		if a.inFlight == 0 {
			a.inFlight = 1
		}
		a.streamed[event.TurnID] = false
	case model.EventModelDelta:
		if event.Text != "" {
			a.streamed[event.TurnID] = true
		}
	case model.EventTurnFinished:
		a.finishTurn(ctx, event)
	}
}

func (a *attachRuntime) finishTurn(ctx context.Context, event model.Event) {
	if a.inFlight > 0 {
		a.inFlight--
	}
	a.turns++
	if event.Usage != nil {
		writeUsage(a.errOut, *event.Usage)
	}
	streamed := a.streamed[event.TurnID]
	delete(a.streamed, event.TurnID)
	switch event.Status {
	case string(agent.TurnStatusCanceled):
		fmt.Fprintln(a.errOut, "turn canceled")
	case string(agent.TurnStatusFailed):
		if event.Error != nil {
			fmt.Fprintf(a.errOut, "error: %s\n", eventErrorMessage(event.Error))
		}
	case string(agent.TurnStatusBudgetExceeded):
		fmt.Fprintln(a.errOut, "note: budget reached before a final answer")
		a.syncMessages(ctx, streamed)
	default:
		a.syncMessages(ctx, streamed)
	}
}

// syncMessages prints assistant messages that arrived since the last sync.
// skipLast suppresses the final message of a turn whose text was already
// streamed live.
func (a *attachRuntime) syncMessages(ctx context.Context, skipLast bool) {
	requestCtx, cancel := context.WithTimeout(ctx, attachRequestTimeout)
	defer cancel()
	page, err := a.client.Messages(requestCtx, a.key, 200)
	if err != nil {
		if ctx.Err() == nil {
			fmt.Fprintf(a.errOut, "error: refresh messages: %v\n", err)
		}
		return
	}
	if page.SessionID != "" {
		a.sessionID = page.SessionID
	}
	var unseen []localapi.Message
	for _, message := range page.Messages {
		if message.Role != string(model.RoleAssistant) || message.HasToolCalls ||
			strings.TrimSpace(message.Text) == "" || a.seen[message.ID] {
			continue
		}
		unseen = append(unseen, message)
	}
	if skipLast && len(unseen) > 0 {
		unseen = unseen[:len(unseen)-1]
	}
	for _, message := range unseen {
		writeAssistant(a.out, model.Message{Role: model.RoleAssistant,
			Content: []model.ContentPart{model.TextPart(message.Text)}})
	}
	for _, message := range page.Messages {
		a.seen[message.ID] = true
	}
}

// seedSeen marks existing history as accounted for without printing it.
func (a *attachRuntime) seedSeen(ctx context.Context) {
	requestCtx, cancel := context.WithTimeout(ctx, attachRequestTimeout)
	defer cancel()
	page, err := a.client.Messages(requestCtx, a.key, 200)
	if err != nil {
		return
	}
	if page.SessionID != "" {
		a.sessionID = page.SessionID
	}
	for _, message := range page.Messages {
		a.seen[message.ID] = true
	}
}

func (a *attachRuntime) closeStream() {
	if a.stream == nil {
		return
	}
	a.stream.Close()
	a.stream = nil
	a.events = nil
}

func sleepContext(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func writeAttachHelp(w io.Writer) {
	fmt.Fprint(w, `Attach commands:
  /help                     Show this help
  /new                      Start a new conversation session
  /stop                     Cancel the running turn
  /status                   Show runtime session status
  /queue                    Toggle queue mode for new messages
  /queue <message>          Queue a message without interrupting
  /approve <id> [session|always|confirm]
                            Approve a pending command
  /deny <id>                Deny a pending command
  /model [name]             Show or switch the session model (idle)
  /skills [reload]          List skills or rebuild the prompt snapshot (idle)
  /memory                   Show memory usage
  /compact                  Compact the conversation (idle)
  /<skill> [args]           Invoke a skill
  /exit                     Disconnect

/model, /skills, /memory and /compact require the gateway control plane.
/resume is available as the `+"`attach --resume <id>`"+` launch flag.
`)
}
