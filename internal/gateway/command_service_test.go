package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"shelton/internal/command"
	"shelton/internal/model"
)

func testTelegramPrincipal() Principal {
	return Principal{
		ID:          "gwp_22222222222222222222222222222222",
		Kind:        PrincipalExternalUser,
		Channel:     "telegram",
		ExternalID:  "100",
		DisplayName: "telegram-user",
		Trust:       TrustPaired,
		Status:      PrincipalActive,
	}
}

func testTelegramBinding() Binding {
	return Binding{
		ID:           "gwb_33333333333333333333333333333333",
		Channel:      "telegram",
		AccountID:    "bot",
		PeerID:       "100",
		PrincipalID:  "gwp_22222222222222222222222222222222",
		SessionKey:   "gw:telegram:private:100",
		AgentProfile: "default",
		Mode:         BindingIsolated,
		Status:       BindingActive,
	}
}

func testTelegramInbound() Inbound {
	return Inbound{
		Kind: KindMessage,
		Origin: Origin{
			Channel:           "telegram",
			ChannelKind:       ChannelExternal,
			Account:           "bot",
			Peer:              "100",
			PlatformMessageID: "42",
			ReceivedAt:        time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC),
		},
		Claims: PrincipalClaims{
			Channel:    "telegram",
			ExternalID: "100",
			AuthKind:   AuthPairing,
		},
		Content: Content{
			Text:     "hello",
			Metadata: json.RawMessage(`{}`),
		},
		Capabilities: Capabilities{MaxTextLength: 4096},
	}
}

func testCommandRequest(t *testing.T, inbound Inbound, principal Principal,
	binding Binding, kind EnvelopeKind, text string,
) CommandRequest {
	t.Helper()
	inbound.Kind = kind
	inbound.Content.Text = text
	envelope, err := NewInboundEnvelope(inbound, principal, binding)
	if err != nil {
		t.Fatalf("NewInboundEnvelope: %v", err)
	}
	return CommandRequest{Envelope: envelope, Principal: principal, Binding: binding}
}

func testLocalRequest(t *testing.T, text string) CommandRequest {
	t.Helper()
	return testCommandRequest(t, testInbound(), testPrincipal(), testBinding(),
		KindMessage, text)
}

func testTelegramRequest(t *testing.T, text string) CommandRequest {
	t.Helper()
	return testCommandRequest(t, testTelegramInbound(), testTelegramPrincipal(),
		testTelegramBinding(), KindMessage, text)
}

type commandCall struct {
	name       command.Name
	rawArgs    string
	sessionKey string
}

type recordingCommandHandlers struct {
	mu    sync.Mutex
	calls []commandCall
}

func (r *recordingCommandHandlers) handlers(names ...command.Name) map[command.Name]CommandHandler {
	handlers := make(map[command.Name]CommandHandler, len(names))
	for _, name := range names {
		name := name
		handlers[name] = CommandHandlerFunc(func(_ context.Context,
			request CommandRequest, invocation command.Invocation,
		) (string, error) {
			r.mu.Lock()
			r.calls = append(r.calls, commandCall{
				name:       invocation.Name,
				rawArgs:    invocation.RawArgs,
				sessionKey: request.Binding.SessionKey,
			})
			r.mu.Unlock()
			text := "handled:" + string(name)
			if invocation.RawArgs != "" {
				text += ":" + invocation.RawArgs
			}
			return text, nil
		})
	}
	return handlers
}

func (r *recordingCommandHandlers) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

func (r *recordingCommandHandlers) snapshot() []commandCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]commandCall(nil), r.calls...)
}

type fakeCommandState struct {
	state CommandSessionState
	err   error
	keys  []string
}

func (f *fakeCommandState) CommandSessionState(_ context.Context, sessionKey string) (CommandSessionState, error) {
	f.keys = append(f.keys, sessionKey)
	return f.state, f.err
}

type approvalResolveCall struct {
	sessionKey  string
	principalID string
	approvalID  string
	decision    string
}

// fakeApprovalGate deliberately returns every pending approval regardless of
// session so the command service's own binding checks are exercised.
type fakeApprovalGate struct {
	pending  []CommandApproval
	resolves []approvalResolveCall
}

func (f *fakeApprovalGate) PendingApprovals(context.Context, string) ([]CommandApproval, error) {
	return append([]CommandApproval(nil), f.pending...), nil
}

func (f *fakeApprovalGate) ResolveApproval(_ context.Context, sessionKey,
	principalID, approvalID, decision string,
) (CommandApprovalDecision, error) {
	f.resolves = append(f.resolves, approvalResolveCall{
		sessionKey:  sessionKey,
		principalID: principalID,
		approvalID:  approvalID,
		decision:    decision,
	})
	for _, approval := range f.pending {
		if approval.ID == approvalID && approval.SessionKey == sessionKey &&
			approval.PrincipalID == principalID {
			return CommandApprovalDecision{ApprovalID: approvalID, Decision: decision}, nil
		}
	}
	return CommandApprovalDecision{}, errors.New("approval is not bound to this session and principal")
}

type fakeSkillExpander struct {
	found map[string]string
	err   error
	calls []string
}

func (f *fakeSkillExpander) ExpandSkill(_ context.Context, name, args string) (string, bool, error) {
	f.calls = append(f.calls, name+"|"+args)
	if f.err != nil {
		return "", false, f.err
	}
	text, ok := f.found[name]
	if !ok {
		return "", false, nil
	}
	if args != "" {
		text += " " + args
	}
	return text, true, nil
}

func newTestCommandService(t *testing.T, options CommandServiceOptions) *CommandService {
	t.Helper()
	service, err := NewCommandService(options)
	if err != nil {
		t.Fatalf("NewCommandService: %v", err)
	}
	return service
}

func TestCommandServiceParityAcrossChannels(t *testing.T) {
	handlers := &recordingCommandHandlers{}
	state := &fakeCommandState{}
	approvals := &fakeApprovalGate{pending: []CommandApproval{
		{
			ID:          "appr-1",
			SessionKey:  testBinding().SessionKey,
			PrincipalID: testPrincipal().ID,
			ToolName:    "terminal",
			Command:     "rm -rf ./tmp",
		},
		{
			ID:          "appr-1",
			SessionKey:  testTelegramBinding().SessionKey,
			PrincipalID: testTelegramPrincipal().ID,
			ToolName:    "terminal",
			Command:     "rm -rf ./tmp",
		},
	}}
	service := newTestCommandService(t, CommandServiceOptions{
		Handlers:  handlers.handlers(command.NameNew, command.NameStop, command.NameStatus, command.NameQueue, command.NameCompact),
		Approvals: approvals,
		State:     state,
	})

	cases := []string{
		"/status",
		"/queue hello world",
		"/compact",
		"/approve once",
		"/deny",
		"/help",
		"/nope",
		"/s",
		"hello there",
	}
	for _, line := range cases {
		t.Run(strings.ReplaceAll(strings.TrimPrefix(line, "/"), " ", "_"), func(t *testing.T) {
			local, err := service.Execute(context.Background(), testLocalRequest(t, line))
			if err != nil {
				t.Fatalf("local Execute(%q): %v", line, err)
			}
			telegram, err := service.Execute(context.Background(), testTelegramRequest(t, line))
			if err != nil {
				t.Fatalf("telegram Execute(%q): %v", line, err)
			}
			assertCommandParity(t, local, telegram)
		})
	}

	if len(approvals.resolves) != 4 {
		t.Fatalf("resolves = %+v, want approve and deny on both channels", approvals.resolves)
	}
	for _, resolve := range approvals.resolves {
		if resolve.decision != "once" && resolve.decision != "deny" {
			t.Errorf("unexpected decision %q", resolve.decision)
		}
		if resolve.approvalID != "appr-1" {
			t.Errorf("resolve approval = %q", resolve.approvalID)
		}
		switch resolve.sessionKey {
		case testBinding().SessionKey:
			if resolve.principalID != testPrincipal().ID {
				t.Errorf("local resolve principal = %q", resolve.principalID)
			}
		case testTelegramBinding().SessionKey:
			if resolve.principalID != testTelegramPrincipal().ID {
				t.Errorf("telegram resolve principal = %q", resolve.principalID)
			}
		default:
			t.Errorf("unexpected resolve session %q", resolve.sessionKey)
		}
	}
}

func assertCommandParity(t *testing.T, first, second CommandResult) {
	t.Helper()
	if first.Outcome != second.Outcome ||
		first.Name != second.Name ||
		first.Invocation.Name != second.Invocation.Name ||
		first.Invocation.RawArgs != second.Invocation.RawArgs ||
		strings.Join(first.Invocation.Args, "\x00") != strings.Join(second.Invocation.Args, "\x00") ||
		first.Text != second.Text ||
		first.Priority != second.Priority ||
		first.Bypass != second.Bypass ||
		first.Policy != second.Policy ||
		first.Rejection != second.Rejection ||
		first.ErrorCode != second.ErrorCode {
		t.Fatalf("command results differ by channel:\nlocal:    %+v\ntelegram: %+v",
			first, second)
	}
}

func TestCommandServiceSkillFallback(t *testing.T) {
	handlers := &recordingCommandHandlers{}
	skills := &fakeSkillExpander{found: map[string]string{"deploy": "Run the deploy skill."}}
	service := newTestCommandService(t, CommandServiceOptions{
		Handlers: handlers.handlers(command.NameQueue),
		Skills:   skills,
	})

	local, err := service.Execute(context.Background(), testLocalRequest(t, "/deploy production"))
	if err != nil {
		t.Fatalf("local Execute: %v", err)
	}
	telegram, err := service.Execute(context.Background(), testTelegramRequest(t, "/deploy production"))
	if err != nil {
		t.Fatalf("telegram Execute: %v", err)
	}
	assertCommandParity(t, local, telegram)
	if local.Outcome != CommandOutcomeSkill || local.Text != "Run the deploy skill. production" {
		t.Fatalf("skill result = %+v", local)
	}
	if local.Priority != InboxPriorityMessage || local.Bypass {
		t.Fatalf("skill result must enter admission as a message: %+v", local)
	}
	if handlers.count() != 0 {
		t.Fatalf("handlers ran for a skill command: %+v", handlers.snapshot())
	}

	unknown, err := service.Execute(context.Background(), testLocalRequest(t, "/missing arg"))
	if err != nil {
		t.Fatalf("unknown Execute: %v", err)
	}
	if unknown.Outcome != CommandOutcomeRejected ||
		unknown.Rejection != CommandRejectionUnknownCommand ||
		unknown.ErrorCode != ErrorCodeNotFound {
		t.Fatalf("unknown result = %+v", unknown)
	}
	if handlers.count() != 0 {
		t.Fatalf("handlers ran for unknown command")
	}
}

func TestCommandServiceSkillExpansionError(t *testing.T) {
	skills := &fakeSkillExpander{err: errors.New("hub unavailable")}
	service := newTestCommandService(t, CommandServiceOptions{Skills: skills})
	_, err := service.Execute(context.Background(), testLocalRequest(t, "/deploy"))
	if !IsCode(err, ErrorCodeInternal) {
		t.Fatalf("skill expansion error = %v, want internal", err)
	}
}

func TestCommandServiceRunningPolicy(t *testing.T) {
	handlers := &recordingCommandHandlers{}
	state := &fakeCommandState{state: CommandSessionState{Running: true, Queued: 2}}
	service := newTestCommandService(t, CommandServiceOptions{
		Handlers: handlers.handlers(command.NameNew, command.NameStop, command.NameStatus,
			command.NameQueue, command.NameCompact),
		State: state,
	})

	compact, err := service.Execute(context.Background(), testLocalRequest(t, "/compact"))
	if err != nil {
		t.Fatalf("compact Execute: %v", err)
	}
	if compact.Outcome != CommandOutcomeRejected ||
		compact.Rejection != CommandRejectionSessionBusy ||
		compact.ErrorCode != ErrorCodeInvalidTransition {
		t.Fatalf("busy compact = %+v", compact)
	}
	if handlers.count() != 0 {
		t.Fatalf("idle-only handler ran while busy: %+v", handlers.snapshot())
	}

	for _, line := range []string{"/status", "/stop", "/new", "/queue hello"} {
		result, err := service.Execute(context.Background(), testLocalRequest(t, line))
		if err != nil {
			t.Fatalf("Execute(%q): %v", line, err)
		}
		if result.Outcome != CommandOutcomeHandled {
			t.Fatalf("Execute(%q) = %+v, want handled while busy", line, result)
		}
	}

	state.state = CommandSessionState{}
	done, err := service.Execute(context.Background(), testLocalRequest(t, "/compact"))
	if err != nil {
		t.Fatalf("idle compact Execute: %v", err)
	}
	if done.Outcome != CommandOutcomeHandled {
		t.Fatalf("idle compact = %+v", done)
	}
}

func TestCommandServiceIdleOnlyFailsClosedWithoutState(t *testing.T) {
	handlers := &recordingCommandHandlers{}
	service := newTestCommandService(t, CommandServiceOptions{
		Handlers: handlers.handlers(command.NameCompact),
	})
	result, err := service.Execute(context.Background(), testLocalRequest(t, "/compact"))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if result.Outcome != CommandOutcomeRejected ||
		result.Rejection != CommandRejectionUnsupported ||
		result.ErrorCode != ErrorCodeUnsupported {
		t.Fatalf("result = %+v", result)
	}
	if handlers.count() != 0 {
		t.Fatalf("idle-only handler ran without state reader")
	}
}

func TestCommandServiceApprovalCannotCrossSessions(t *testing.T) {
	gate := &fakeApprovalGate{pending: []CommandApproval{
		{
			ID:          "local-approval",
			SessionKey:  testBinding().SessionKey,
			PrincipalID: testPrincipal().ID,
			ToolName:    "terminal",
		},
		{
			ID:          "foreign-approval",
			SessionKey:  testTelegramBinding().SessionKey,
			PrincipalID: testTelegramPrincipal().ID,
			ToolName:    "terminal",
		},
		{
			ID:          "other-principal-approval",
			SessionKey:  testBinding().SessionKey,
			PrincipalID: "gwp_ffffffffffffffffffffffffffffffff",
			ToolName:    "terminal",
		},
	}}
	service := newTestCommandService(t, CommandServiceOptions{Approvals: gate})
	ctx := context.Background()

	for _, line := range []string{"/approve foreign-approval once", "/deny foreign-approval"} {
		result, err := service.Execute(ctx, testLocalRequest(t, line))
		if err != nil {
			t.Fatalf("Execute(%q): %v", line, err)
		}
		if result.Outcome != CommandOutcomeRejected ||
			result.Rejection != CommandRejectionUnauthorized ||
			result.ErrorCode != ErrorCodeUnauthorized {
			t.Fatalf("cross-session %q = %+v", line, result)
		}
	}
	result, err := service.Execute(ctx, testLocalRequest(t, "/approve other-principal-approval once"))
	if err != nil {
		t.Fatalf("Execute cross-principal: %v", err)
	}
	if result.Rejection != CommandRejectionUnauthorized {
		t.Fatalf("cross-principal result = %+v", result)
	}
	if len(gate.resolves) != 0 {
		t.Fatalf("Broker was called for a foreign approval: %+v", gate.resolves)
	}

	resolved, err := service.Execute(ctx, testLocalRequest(t, "/approve local-approval session"))
	if err != nil {
		t.Fatalf("Execute local approval: %v", err)
	}
	if resolved.Outcome != CommandOutcomeHandled {
		t.Fatalf("local approval = %+v", resolved)
	}
	if len(gate.resolves) != 1 {
		t.Fatalf("resolves = %+v", gate.resolves)
	}
	call := gate.resolves[0]
	if call.sessionKey != testBinding().SessionKey ||
		call.principalID != testPrincipal().ID ||
		call.approvalID != "local-approval" ||
		call.decision != "session" {
		t.Fatalf("resolve call = %+v", call)
	}
}

func TestCommandServiceApprovalArguments(t *testing.T) {
	gate := &fakeApprovalGate{pending: []CommandApproval{
		{ID: "a1", SessionKey: testBinding().SessionKey, PrincipalID: testPrincipal().ID},
		{ID: "a2", SessionKey: testBinding().SessionKey, PrincipalID: testPrincipal().ID},
	}}
	service := newTestCommandService(t, CommandServiceOptions{Approvals: gate})
	ctx := context.Background()

	tests := []struct {
		line      string
		rejection CommandRejection
		code      ErrorCode
		text      string
	}{
		{"/approve", CommandRejectionInvalidArguments, ErrorCodeInvalidEnvelope,
			"More than one approval is pending; include the approval id."},
		{"/approve a1 once extra", CommandRejectionInvalidArguments, ErrorCodeInvalidEnvelope,
			"usage: /approve [id] [once|session|always|confirm]"},
		{"/deny a1 extra", CommandRejectionInvalidArguments, ErrorCodeInvalidEnvelope,
			"usage: /deny [id]"},
		{"/approve a1 sometimes", CommandRejectionInvalidArguments, ErrorCodeInvalidEnvelope,
			`Unsupported approval decision "sometimes".`},
		{"/approve missing once", CommandRejectionNotFound, ErrorCodeNotFound,
			"No pending approval with that id belongs to this session."},
	}
	for _, test := range tests {
		result, err := service.Execute(ctx, testLocalRequest(t, test.line))
		if err != nil {
			t.Fatalf("Execute(%q): %v", test.line, err)
		}
		if result.Outcome != CommandOutcomeRejected ||
			result.Rejection != test.rejection || result.ErrorCode != test.code ||
			result.Text != test.text {
			t.Errorf("Execute(%q) = %+v, want rejection %s/%s/%q",
				test.line, result, test.rejection, test.code, test.text)
		}
	}
	if len(gate.resolves) != 0 {
		t.Fatalf("Broker was called for invalid arguments: %+v", gate.resolves)
	}
}

func TestCommandServiceApprovalPresenter(t *testing.T) {
	presenter := &recordingPresenter{}
	gate := &fakeApprovalGate{pending: []CommandApproval{
		{ID: "a1", SessionKey: testBinding().SessionKey, PrincipalID: testPrincipal().ID,
			ToolName: "terminal", Command: "echo hi"},
	}}
	service := newTestCommandService(t, CommandServiceOptions{
		Approvals: gate,
		Presenter: presenter,
	})
	prompt := service.PresentApprovalRequest(ApprovalPrompt{
		ApprovalID:  "a1",
		SessionKey:  testBinding().SessionKey,
		PrincipalID: testPrincipal().ID,
		ToolName:    "terminal",
		Command:     "echo hi",
	})
	if prompt != "request:a1" {
		t.Fatalf("presented request = %q", prompt)
	}
	result, err := service.Execute(context.Background(), testLocalRequest(t, "/approve a1 once"))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if result.Text != "resolution:a1:once" {
		t.Fatalf("presented resolution = %q", result.Text)
	}
	if len(gate.resolves) != 1 || gate.resolves[0].decision != "once" {
		t.Fatalf("presenter changed the decision: %+v", gate.resolves)
	}
}

type recordingPresenter struct{}

func (recordingPresenter) FormatApprovalRequest(prompt ApprovalPrompt) string {
	return "request:" + prompt.ApprovalID
}

func (recordingPresenter) FormatApprovalResolution(decision CommandApprovalDecision) string {
	return "resolution:" + decision.ApprovalID + ":" + decision.Decision
}

func TestCommandServiceIdentityBinding(t *testing.T) {
	build := func(t *testing.T) CommandRequest {
		return testLocalRequest(t, "/status")
	}
	tests := []struct {
		name      string
		mutate    func(*CommandRequest)
		rejection CommandRejection
		code      ErrorCode
	}{
		{
			name: "outbound direction",
			mutate: func(request *CommandRequest) {
				request.Envelope.Direction = DirectionOutbound
			},
			rejection: CommandRejectionUnauthorized,
			code:      ErrorCodeUnauthorized,
		},
		{
			name: "paused binding",
			mutate: func(request *CommandRequest) {
				request.Binding.Status = BindingPaused
			},
			rejection: CommandRejectionUnauthorized,
			code:      ErrorCodeUnauthorized,
		},
		{
			name: "revoked principal",
			mutate: func(request *CommandRequest) {
				request.Principal.Status = PrincipalRevoked
			},
			rejection: CommandRejectionUnauthorized,
			code:      ErrorCodeUnauthorized,
		},
		{
			name: "envelope principal mismatch",
			mutate: func(request *CommandRequest) {
				request.Envelope.Principal.ID = "gwp_ffffffffffffffffffffffffffffffff"
			},
			rejection: CommandRejectionUnauthorized,
			code:      ErrorCodeUnauthorized,
		},
		{
			name: "envelope binding mismatch",
			mutate: func(request *CommandRequest) {
				request.Envelope.Target.BindingID = "gwb_ffffffffffffffffffffffffffffffff"
			},
			rejection: CommandRejectionUnauthorized,
			code:      ErrorCodeUnauthorized,
		},
		{
			name: "envelope session mismatch",
			mutate: func(request *CommandRequest) {
				request.Envelope.Target.SessionKey = "local:other:session"
			},
			rejection: CommandRejectionUnauthorized,
			code:      ErrorCodeUnauthorized,
		},
		{
			name: "envelope channel mismatch",
			mutate: func(request *CommandRequest) {
				request.Envelope.Origin.Channel = "slack"
			},
			rejection: CommandRejectionUnauthorized,
			code:      ErrorCodeUnauthorized,
		},
		{
			name: "binding principal mismatch",
			mutate: func(request *CommandRequest) {
				request.Binding.PrincipalID = "gwp_ffffffffffffffffffffffffffffffff"
			},
			rejection: CommandRejectionUnauthorized,
			code:      ErrorCodeUnauthorized,
		},
		{
			name: "principal kind does not match origin",
			mutate: func(request *CommandRequest) {
				request.Principal.Kind = PrincipalSystem
				request.Principal.Trust = TrustService
			},
			rejection: CommandRejectionUnauthorized,
			code:      ErrorCodeUnauthorized,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := build(t)
			test.mutate(&request)
			service := newTestCommandService(t, CommandServiceOptions{})
			result, err := service.Execute(context.Background(), request)
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if result.Outcome != CommandOutcomeRejected ||
				result.Rejection != test.rejection || result.ErrorCode != test.code {
				t.Fatalf("result = %+v, want %s/%s", result, test.rejection, test.code)
			}
		})
	}
}

func TestCommandServiceInternalOrigin(t *testing.T) {
	principal := Principal{
		ID:         "gwp_44444444444444444444444444444444",
		Kind:       PrincipalSystem,
		Channel:    "internal",
		ExternalID: "cron",
		Trust:      TrustService,
		Status:     PrincipalActive,
	}
	binding := Binding{
		ID:           "gwb_55555555555555555555555555555555",
		Channel:      "local",
		AccountID:    "cli",
		PeerID:       "default",
		PrincipalID:  principal.ID,
		SessionKey:   "local:cli:default",
		AgentProfile: "default",
		Mode:         BindingIsolated,
		Status:       BindingActive,
	}
	inbound := Inbound{
		Kind: KindSystemEvent,
		Origin: Origin{
			Channel:           "internal",
			ChannelKind:       ChannelInternal,
			Peer:              "system",
			PlatformMessageID: "job-1",
			ReceivedAt:        time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC),
		},
		Claims: PrincipalClaims{
			Channel:    "internal",
			ExternalID: "cron",
			AuthKind:   AuthInternal,
		},
		Content:      Content{Text: "/status"},
		Capabilities: Capabilities{MaxTextLength: 4096},
	}
	request := testCommandRequest(t, inbound, principal, binding, KindSystemEvent, "/status")
	// Internal origins may target a session without a binding row; the target
	// still has to name the same session.
	request.Envelope.Direction = DirectionInternal
	request.Envelope.Target.BindingID = ""
	if err := request.Envelope.Validate(); err != nil {
		t.Fatalf("internal envelope is invalid: %v", err)
	}

	handlers := &recordingCommandHandlers{}
	state := &fakeCommandState{}
	service := newTestCommandService(t, CommandServiceOptions{
		Handlers: handlers.handlers(command.NameStatus),
		State:    state,
	})
	result, err := service.Execute(context.Background(), request)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if result.Outcome != CommandOutcomeHandled || result.Text != "handled:status" {
		t.Fatalf("internal result = %+v", result)
	}
}

func TestCommandServiceCommandKindRequiresSlash(t *testing.T) {
	service := newTestCommandService(t, CommandServiceOptions{})
	for _, kind := range []EnvelopeKind{KindCommand, KindApprovalDecision} {
		result, err := service.Execute(context.Background(), testCommandRequest(
			t, testInbound(), testPrincipal(), testBinding(), kind, "not a command"))
		if err != nil {
			t.Fatalf("Execute(%s): %v", kind, err)
		}
		if result.Outcome != CommandOutcomeRejected ||
			result.Rejection != CommandRejectionInvalidEnvelope ||
			result.ErrorCode != ErrorCodeInvalidEnvelope {
			t.Fatalf("kind %s result = %+v", kind, result)
		}
	}
}

func TestCommandServiceSingleAction(t *testing.T) {
	handlers := &recordingCommandHandlers{}
	service := newTestCommandService(t, CommandServiceOptions{
		Handlers: handlers.handlers(command.NameQueue),
	})
	result, err := service.Execute(context.Background(), testLocalRequest(t, "/queue hello"))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if result.Outcome != CommandOutcomeHandled || result.Text != "handled:queue:hello" {
		t.Fatalf("queue result = %+v", result)
	}
	if handlers.count() != 1 {
		t.Fatalf("queue handler ran %d times", handlers.count())
	}

	message, err := service.Execute(context.Background(), testLocalRequest(t, "hello"))
	if err != nil {
		t.Fatalf("Execute message: %v", err)
	}
	if message.Outcome != CommandOutcomeMessage || message.Bypass {
		t.Fatalf("message result = %+v", message)
	}
	if handlers.count() != 1 {
		t.Fatalf("message reached a command handler")
	}

	unsupported, err := service.Execute(context.Background(), testLocalRequest(t, "/compact"))
	if err != nil {
		t.Fatalf("Execute unsupported: %v", err)
	}
	if unsupported.Outcome != CommandOutcomeRejected ||
		unsupported.Rejection != CommandRejectionUnsupported ||
		unsupported.ErrorCode != ErrorCodeUnsupported {
		t.Fatalf("unsupported result = %+v", unsupported)
	}
	if handlers.count() != 1 {
		t.Fatalf("unsupported command reached a handler")
	}
}

func TestCommandServiceHandlerError(t *testing.T) {
	service := newTestCommandService(t, CommandServiceOptions{
		Handlers: map[command.Name]CommandHandler{
			command.NameStatus: CommandHandlerFunc(func(context.Context,
				CommandRequest, command.Invocation,
			) (string, error) {
				return "", model.NewError(model.CodeForbidden, "test", "denied")
			}),
		},
	})
	_, err := service.Execute(context.Background(), testLocalRequest(t, "/status"))
	if !IsCode(err, ErrorCodeInternal) {
		t.Fatalf("handler error = %v, want internal", err)
	}

	gatewayErr := NewError(ErrorCodeUnauthorized, "test", "denied")
	service = newTestCommandService(t, CommandServiceOptions{
		Handlers: map[command.Name]CommandHandler{
			command.NameStatus: CommandHandlerFunc(func(context.Context,
				CommandRequest, command.Invocation,
			) (string, error) {
				return "", gatewayErr
			}),
		},
	})
	_, err = service.Execute(context.Background(), testLocalRequest(t, "/status"))
	if !IsCode(err, ErrorCodeUnauthorized) {
		t.Fatalf("gateway handler error = %v, want unauthorized", err)
	}
}

func TestCommandInboxPriority(t *testing.T) {
	tests := []struct {
		name command.Name
		want int
	}{
		{command.NameApprove, InboxPriorityApproval},
		{command.NameDeny, InboxPriorityApproval},
		{command.NameStop, InboxPriorityApproval},
		{command.NameStatus, InboxPriorityStatus},
		{command.NameHelp, InboxPriorityStatus},
		{command.NameQueue, InboxPriorityCommand},
		{command.NameNew, InboxPriorityCommand},
		{command.NameCompact, InboxPriorityCommand},
	}
	for _, test := range tests {
		if got := CommandInboxPriority(test.name); got != test.want {
			t.Errorf("priority(%s) = %d, want %d", test.name, got, test.want)
		}
	}
}

func TestCommandServiceHelpText(t *testing.T) {
	service := newTestCommandService(t, CommandServiceOptions{})
	help := service.HelpText()
	for _, want := range []string{
		"Shelton commands:",
		"/status - Show session, model, usage, tools and pending approvals",
		"/<skill> [args] - apply an installed skill",
	} {
		if !strings.Contains(help, want) {
			t.Errorf("help text missing %q:\n%s", want, help)
		}
	}
	if strings.Contains(help, "\n\n") {
		t.Errorf("help text without a suffix has a trailing block:\n%s", help)
	}
}

func TestCommandServiceHelpSuffix(t *testing.T) {
	service := newTestCommandService(t, CommandServiceOptions{
		HelpSuffix: "/model and /resume are only available in standalone chat.",
	})
	help := service.HelpText()
	if !strings.HasSuffix(help,
		"\n\n/model and /resume are only available in standalone chat.") {
		t.Errorf("help suffix missing or misplaced:\n%s", help)
	}
}

type fakeInboundLimiter struct {
	allowed bool
	retry   time.Duration
	calls   []string
}

func (f *fakeInboundLimiter) AllowInbound(channel, principalID string) InboundRateLimitDecision {
	f.calls = append(f.calls, channel+"|"+principalID)
	if f.allowed {
		return InboundRateLimitDecision{Allowed: true}
	}
	return InboundRateLimitDecision{RetryAfter: f.retry, Scope: "principal"}
}

func TestCommandServiceRateLimitsMessagesAndSkillsOnly(t *testing.T) {
	limiter := &fakeInboundLimiter{retry: 90 * time.Second}
	handlers := &recordingCommandHandlers{}
	skills := &fakeSkillExpander{found: map[string]string{"deploy": "expanded deploy"}}
	approvals := &fakeApprovalGate{pending: []CommandApproval{{
		ID:          "appr-rate",
		SessionKey:  testBinding().SessionKey,
		PrincipalID: testPrincipal().ID,
	}}}
	service := newTestCommandService(t, CommandServiceOptions{
		Handlers:  handlers.handlers(command.NameStatus),
		Skills:    skills,
		Approvals: approvals,
		State:     &fakeCommandState{},
		Limiter:   limiter,
	})

	message, err := service.Execute(t.Context(), testLocalRequest(t, "hello"))
	if err != nil {
		t.Fatalf("message: %v", err)
	}
	if message.Outcome != CommandOutcomeRejected ||
		message.Rejection != CommandRejectionRateLimited ||
		message.ErrorCode != ErrorCodeRateLimited {
		t.Fatalf("limited message = %+v", message)
	}
	if message.RetryAfter != 90*time.Second || !strings.Contains(message.Text, "1m30s") {
		t.Fatalf("retry fields = %v / %q", message.RetryAfter, message.Text)
	}

	skill, err := service.Execute(t.Context(), testLocalRequest(t, "/deploy now"))
	if err != nil {
		t.Fatalf("skill: %v", err)
	}
	if skill.Outcome != CommandOutcomeRejected ||
		skill.Rejection != CommandRejectionRateLimited {
		t.Fatalf("limited skill = %+v", skill)
	}
	if len(skills.calls) != 1 || skills.calls[0] != "deploy|now" {
		t.Fatalf("skill calls = %v", skills.calls)
	}

	// Registered commands bypass the message budget.
	status, err := service.Execute(t.Context(), testLocalRequest(t, "/status"))
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if status.Outcome != CommandOutcomeHandled || status.Text != "handled:status" {
		t.Fatalf("status = %+v", status)
	}
	// Approval decisions bypass it too, and remain the only path to the Broker.
	approve, err := service.Execute(t.Context(), testLocalRequest(t, "/approve appr-rate"))
	if err != nil {
		t.Fatalf("approve: %v", err)
	}
	if approve.Outcome != CommandOutcomeHandled || len(approvals.resolves) != 1 {
		t.Fatalf("approve = %+v resolves=%v", approve, approvals.resolves)
	}
	if len(limiter.calls) != 2 {
		t.Fatalf("limiter consulted %d times, want 2 (message+skill): %v",
			len(limiter.calls), limiter.calls)
	}

	limiter.allowed = true
	allowed, err := service.Execute(t.Context(), testLocalRequest(t, "hello again"))
	if err != nil {
		t.Fatalf("allowed message: %v", err)
	}
	if allowed.Outcome != CommandOutcomeMessage || allowed.Text != "hello again" {
		t.Fatalf("allowed message = %+v", allowed)
	}
}

type recordingCommandAudit struct {
	mu     sync.Mutex
	events []CommandAuditEvent
}

func (r *recordingCommandAudit) RecordCommandAudit(_ context.Context, event CommandAuditEvent) {
	r.mu.Lock()
	r.events = append(r.events, event)
	r.mu.Unlock()
}

func (r *recordingCommandAudit) snapshot() []CommandAuditEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]CommandAuditEvent(nil), r.events...)
}

func TestCommandServiceAuditsSecurityRejections(t *testing.T) {
	limiter := &fakeInboundLimiter{retry: time.Second}
	audit := &recordingCommandAudit{}
	service := newTestCommandService(t, CommandServiceOptions{
		Limiter: limiter,
		Audit:   audit,
	})

	if result, err := service.Execute(t.Context(), testLocalRequest(t, "hello")); err != nil ||
		result.Rejection != CommandRejectionRateLimited {
		t.Fatalf("rate-limited message = %+v err=%v", result, err)
	}

	// Forged envelope identity is rejected before any effect and audited.
	forged := testLocalRequest(t, "hello")
	forged.Envelope.Principal.ID = testTelegramPrincipal().ID
	if result, err := service.Execute(t.Context(), forged); err != nil ||
		result.Rejection != CommandRejectionUnauthorized {
		t.Fatalf("forged principal = %+v err=%v", result, err)
	}

	// Ordinary semantic refusals and allowed traffic are not audit events.
	if _, err := service.Execute(t.Context(), testLocalRequest(t, "/definitely-unknown")); err != nil {
		t.Fatalf("unknown command: %v", err)
	}
	limiter.allowed = true
	if _, err := service.Execute(t.Context(), testLocalRequest(t, "allowed")); err != nil {
		t.Fatalf("allowed message: %v", err)
	}

	events := audit.snapshot()
	if len(events) != 2 {
		t.Fatalf("audit events = %+v, want 2", events)
	}
	if events[0].Type != "gateway.command.rejected" ||
		events[0].Rejection != CommandRejectionRateLimited ||
		events[0].ErrorCode != ErrorCodeRateLimited {
		t.Fatalf("rate-limited audit = %+v", events[0])
	}
	if events[1].Rejection != CommandRejectionUnauthorized ||
		events[1].ErrorCode != ErrorCodeUnauthorized {
		t.Fatalf("unauthorized audit = %+v", events[1])
	}
	for _, event := range events {
		if strings.Contains(event.Type, "hello") || strings.Contains(event.SessionKey, "hello") {
			t.Fatalf("audit event leaked message text: %+v", event)
		}
	}
}
