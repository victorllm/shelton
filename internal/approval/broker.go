package approval

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/policy"
)

// DefaultTimeout is the fail-closed approval timeout from design.md §17.3.
const DefaultTimeout = 300 * time.Second

const (
	maxApprovalIDBytes = 128
	commandSummaryLen  = 240
	cwdSummaryLen      = 120
)

const (
	decisionOff           = "off"
	decisionAllowlist     = "allowlist"
	decisionSessionGrant  = "session_allow"
	decisionBlocked       = "blocked"
	decisionCanceled      = "canceled"
	decisionHeadlessDeny  = "headless_deny"
	decisionHeadlessAllow = "headless_allow"
	decisionPolicyAllow   = "policy_allow"
	decisionPolicyDeny    = "policy_deny"
)

// HeadlessMode controls approval for callers without a frontend, such as cron.
// The hard blacklist is enforced before this policy in every mode.
type HeadlessMode string

const (
	// HeadlessDeny rejects every command that would require approval.
	HeadlessDeny HeadlessMode = "deny"
	// HeadlessAllowSafe additionally permits commands that auto-allow, which
	// in a fresh cron session means the configured command allowlist.
	HeadlessAllowSafe HeadlessMode = "allow_safe"
)

// Valid reports whether mode is a supported headless policy.
func (m HeadlessMode) Valid() bool {
	switch m {
	case HeadlessDeny, HeadlessAllowSafe:
		return true
	default:
		return false
	}
}

type resolution struct {
	decision Decision
}

type pendingRequest struct {
	request    Request
	assessment Assessment
	createdAt  time.Time
	resolve    chan resolution
	// grant is the session/allowlist key. Command approvals include the
	// working directory so a relative destructive command cannot inherit a
	// grant from another directory; tool approvals use toolGrantKey.
	grant string
	// tool marks a non-shell request, which is never persisted to the command
	// allowlist and can be resolved as a session grant by tool name.
	tool bool

	resolved        bool
	alwaysRequested bool
	confirming      bool
}

// Options configures a Broker. Zero values select manual mode, a 300-second
// timeout and an in-process allowlist.
type Options struct {
	Mode      Mode
	Timeout   time.Duration
	Allowlist []string
	Policy    []PolicyRule
	// Headless applies a no-frontend policy after the hard blacklist and safe
	// commands. Empty keeps normal interactive behavior.
	Headless  HeadlessMode
	EventSink EventSink
	Audit     AuditSink
	// AllowlistStore persists "always" decisions. Nil keeps them for the
	// lifetime of this Broker only.
	AllowlistStore AllowlistStore
	// SessionGrantStore persists session-scoped grants by hashed key.
	SessionGrantStore SessionGrantStore
	// AlwaysGrantStore persists shell always grants when explicitly enabled.
	AlwaysGrantStore AlwaysGrantStore
	// AlwaysGrantTTL bounds a persisted always grant. Zero means 24h.
	AlwaysGrantTTL time.Duration
	Logger         *slog.Logger
	Now            func() time.Time
	NewID          func() (string, error)
}

// Broker serializes approval state and correlates requests with decisions.
// Request blocks the calling tool goroutine; Resolve is called by the CLI, TUI
// or gateway without going through the agent's session mailbox.
type Broker struct {
	mode           Mode
	headless       HeadlessMode
	timeout        time.Duration
	eventSink      EventSink
	audit          AuditSink
	allowlistStore AllowlistStore
	sessionGrants  SessionGrantStore
	alwaysGrants   AlwaysGrantStore
	alwaysTTL      time.Duration
	alwaysHashes   map[string]time.Time
	policy         []PolicyRule
	logger         *slog.Logger
	now            func() time.Time
	newID          func() (string, error)

	mu            sync.Mutex
	allowlist     map[string]struct{}
	sessions      map[string]map[string]struct{}
	sessionHashes map[string]map[string]struct{}
	pending       map[string]*pendingRequest
}

// New validates options and creates a Broker.
func New(options Options) (*Broker, error) {
	mode := Mode(strings.ToLower(strings.TrimSpace(string(options.Mode))))
	if mode == "" {
		mode = ModeManual
	}
	if !mode.Valid() {
		return nil, fmt.Errorf("approval: unsupported mode %q", options.Mode)
	}
	headless := HeadlessMode(strings.ToLower(strings.TrimSpace(string(options.Headless))))
	if headless != "" && !headless.Valid() {
		return nil, fmt.Errorf("approval: unsupported headless mode %q", options.Headless)
	}
	timeout := options.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	now := options.Now
	if now == nil {
		now = time.Now
	}
	newID := options.NewID
	if newID == nil {
		newID = randomID
	}
	for _, rule := range options.Policy {
		if err := rule.Validate(); err != nil {
			return nil, fmt.Errorf("approval: %w", err)
		}
	}
	allowlist := make(map[string]struct{}, len(options.Allowlist))
	for _, command := range options.Allowlist {
		if command = strings.TrimSpace(command); command != "" {
			allowlist[command] = struct{}{}
		}
	}
	alwaysHashes := make(map[string]time.Time)
	if options.AlwaysGrantStore != nil {
		grants, loadErr := options.AlwaysGrantStore.Load(context.Background())
		if loadErr != nil {
			logger.Warn("could not load persistent always grants; starting without them",
				observability.Component("approval"), observability.Err(loadErr))
		}
		now := time.Now()
		for _, grant := range grants {
			if grant.Hash == "" || !grant.ExpiresAt.After(now) {
				continue
			}
			alwaysHashes[grant.Hash] = grant.ExpiresAt
		}
	}
	alwaysTTL := 24 * time.Hour
	if options.AlwaysGrantTTL > 0 {
		alwaysTTL = options.AlwaysGrantTTL
	}
	sessionHashes := make(map[string]map[string]struct{})
	if options.SessionGrantStore != nil {
		grants, loadErr := options.SessionGrantStore.Load(context.Background())
		if loadErr != nil {
			logger.Warn("could not load persistent approval grants; starting without them",
				observability.Component("approval"),
				observability.Err(loadErr))
		}
		for _, grant := range grants {
			if strings.TrimSpace(grant.SessionID) == "" || strings.TrimSpace(grant.GrantHash) == "" {
				continue
			}
			if sessionHashes[grant.SessionID] == nil {
				sessionHashes[grant.SessionID] = make(map[string]struct{})
			}
			sessionHashes[grant.SessionID][grant.GrantHash] = struct{}{}
		}
	}
	if mode == ModeSmart {
		logger.Warn("approval mode smart is not implemented; falling back to manual prompts",
			observability.Component("approval"))
	}
	return &Broker{
		mode:           mode,
		headless:       headless,
		timeout:        timeout,
		eventSink:      options.EventSink,
		audit:          options.Audit,
		allowlistStore: options.AllowlistStore,
		sessionGrants:  options.SessionGrantStore,
		alwaysGrants:   options.AlwaysGrantStore,
		alwaysTTL:      alwaysTTL,
		policy:         append([]PolicyRule(nil), options.Policy...),
		logger:         logger,
		now:            now,
		newID:          newID,
		allowlist:      allowlist,
		sessions:       make(map[string]map[string]struct{}),
		sessionHashes:  sessionHashes,
		alwaysHashes:   alwaysHashes,
		pending:        make(map[string]*pendingRequest),
	}, nil
}

// Decide implements policy.ApprovalDecider. During the v1.37 migration it
// delegates to the legacy Request/RequestTool interaction paths; v1.37-08
// removes their policy/classification responsibilities so this method only
// prompts and resolves grants.
func (b *Broker) Decide(ctx context.Context, ticket policy.ApprovalTicket) (policy.ApprovalOutcome, error) {
	if b == nil {
		return policy.ApprovalOutcome{}, fmt.Errorf("approval: broker is nil")
	}
	var (
		outcome Outcome
		err     error
	)
	if ticket.IsShell {
		outcome, err = b.Request(ctx, Request{
			ID: ticket.ID, SessionID: ticket.Scope.SessionID, TurnID: ticket.Scope.TurnID,
			ToolCallID: ticket.ToolCallID, ToolName: ticket.ToolName,
			Command: ticket.Command, Cwd: ticket.Cwd,
		})
	} else {
		outcome, err = b.RequestTool(ctx, ToolRequest{
			ID: ticket.ID, SessionID: ticket.Scope.SessionID, TurnID: ticket.Scope.TurnID,
			ToolCallID: ticket.ToolCallID, ToolName: ticket.ToolName,
			ReadOnly: ticket.ReadOnly,
		})
	}
	if err != nil {
		var blocked *BlockedError
		if errors.As(err, &blocked) {
			return policy.ApprovalOutcome{
				Allowed: false, Blocked: true, ApprovalID: ticket.ID,
				Decision: "blocked", Reason: blocked.Assessment.Summary(),
			}, nil
		}
		return policy.ApprovalOutcome{}, err
	}
	return policy.ApprovalOutcome{
		Allowed: outcome.Allowed, ApprovalID: ticket.ID,
		Decision: string(outcome.Decision), Reason: outcome.Reason,
		Timeout: outcome.Decision == DecisionTimeout,
	}, nil
}

// Request authorizes one command. If the command is dangerous and manual
// approval is required, Request emits approval.requested and blocks until a
// frontend resolves it, the configured timeout expires, or ctx is canceled.
func (b *Broker) Request(ctx context.Context, request Request) (Outcome, error) {
	if ctx == nil {
		return Outcome{}, fmt.Errorf("%w: context is nil", ErrInvalidRequest)
	}
	if err := ctx.Err(); err != nil {
		return Outcome{}, err
	}
	request.Command = strings.TrimSpace(request.Command)
	request.Cwd = strings.TrimSpace(request.Cwd)
	request.SessionID = strings.TrimSpace(request.SessionID)
	request.ToolName = strings.TrimSpace(request.ToolName)
	if request.Command == "" {
		return Outcome{}, fmt.Errorf("%w: command is empty", ErrInvalidRequest)
	}
	assessment := AssessInDir(request.Command, request.Cwd)
	now := b.now()

	switch assessment.Risk {
	case RiskBlocked:
		b.auditDecision(ctx, request, assessment, decisionBlocked, now, now)
		return Outcome{}, &BlockedError{Assessment: assessment}
	}
	toolName := strings.TrimSpace(request.ToolName)
	if toolName == "" {
		toolName = "terminal"
	}
	if decision := EvaluatePolicy(b.policy, toolName, request.Command, request.Cwd); decision.Matched {
		return b.applyPolicy(ctx, request, assessment, decision, false, now)
	}
	if assessment.Risk == RiskSafe {
		return Outcome{Allowed: true, Reason: "command does not require approval"}, nil
	}

	if b.headless != "" {
		if b.headless == HeadlessAllowSafe {
			if decision, ok := b.automaticAllow(request); ok {
				b.auditDecision(ctx, request, assessment, decision, now, now)
				return Outcome{Allowed: true, Decision: Decision(decision), Reason: automaticReason(decision)}, nil
			}
		}
		b.auditDecision(ctx, request, assessment, decisionHeadlessDeny, now, now)
		return Outcome{
			Allowed:  false,
			Decision: DecisionDeny,
			Reason:   "command requires approval in headless mode",
		}, nil
	}

	if b.mode == ModeOff {
		b.auditDecision(ctx, request, assessment, decisionOff, now, now)
		return Outcome{Allowed: true, Reason: "approval mode is off"}, nil
	}

	if decision, ok := b.automaticAllow(request); ok {
		b.auditDecision(ctx, request, assessment, decision, now, now)
		return Outcome{Allowed: true, Decision: Decision(decision), Reason: automaticReason(decision)}, nil
	}

	return b.await(ctx, request, assessment, now, grantKey(request), false)
}

// RequestTool authorizes one non-shell operation. Unlike Request it never
// classifies a shell command: every interactive call prompts (subject to a
// session or in-process "always" grant), mode off allows, and headless modes
// deny unless allow_safe receives a read-only tool annotation.
func (b *Broker) RequestTool(ctx context.Context, request ToolRequest) (Outcome, error) {
	if ctx == nil {
		return Outcome{}, fmt.Errorf("%w: context is nil", ErrInvalidRequest)
	}
	if err := ctx.Err(); err != nil {
		return Outcome{}, err
	}
	request.ID = strings.TrimSpace(request.ID)
	request.SessionID = strings.TrimSpace(request.SessionID)
	request.TurnID = strings.TrimSpace(request.TurnID)
	request.ToolCallID = strings.TrimSpace(request.ToolCallID)
	request.ToolName = strings.TrimSpace(request.ToolName)
	if request.ToolName == "" {
		return Outcome{}, fmt.Errorf("%w: tool name is empty", ErrInvalidRequest)
	}
	if len(request.ToolName) > 128 {
		return Outcome{}, fmt.Errorf("%w: tool name is too long", ErrInvalidRequest)
	}

	now := b.now()
	assessment := Assessment{
		Risk: RiskDangerous,
		Reasons: []Reason{{
			Code:        ReasonToolApproval,
			Description: "external tool requires approval",
		}},
	}
	display := Request{
		ID:         request.ID,
		SessionID:  request.SessionID,
		TurnID:     request.TurnID,
		ToolCallID: request.ToolCallID,
		ToolName:   request.ToolName,
		Command:    request.ToolName,
	}
	grant := toolGrantKey(request.ToolName)
	if decision := EvaluatePolicy(b.policy, request.ToolName, "", ""); decision.Matched {
		return b.applyPolicy(ctx, display, assessment, decision, true, now)
	}

	if b.headless != "" {
		if b.headless == HeadlessAllowSafe && request.ReadOnly {
			b.auditDecision(ctx, display, assessment, decisionHeadlessAllow, now, now)
			return Outcome{Allowed: true, Reason: "read-only tool is allowed in headless mode"}, nil
		}
		b.auditDecision(ctx, display, assessment, decisionHeadlessDeny, now, now)
		return Outcome{
			Allowed:  false,
			Decision: DecisionDeny,
			Reason:   "tool requires approval in headless mode",
		}, nil
	}
	if b.mode == ModeOff {
		b.auditDecision(ctx, display, assessment, decisionOff, now, now)
		return Outcome{Allowed: true, Reason: "approval mode is off"}, nil
	}
	if decision, ok := b.toolGranted(grant, request.SessionID); ok {
		b.auditDecision(ctx, display, assessment, decision, now, now)
		return Outcome{Allowed: true, Decision: Decision(decision), Reason: automaticReason(decision)}, nil
	}
	return b.await(ctx, display, assessment, now, grant, true)
}

func (b *Broker) applyPolicy(ctx context.Context, request Request, assessment Assessment,
	decision PolicyDecision, isTool bool, now time.Time,
) (Outcome, error) {
	reason := Reason{Code: ReasonPolicy, Description: "policy rule " + decision.Rule}
	switch decision.Action {
	case PolicyDeny:
		assessment.Reasons = append(assessment.Reasons, reason)
		b.auditDecision(ctx, request, assessment, decisionPolicyDeny, now, now)
		return Outcome{Allowed: false, Decision: DecisionDeny, Reason: "approval policy denied the request"}, nil
	case PolicyAllow:
		assessment.Reasons = append(assessment.Reasons, reason)
		b.auditDecision(ctx, request, assessment, decisionPolicyAllow, now, now)
		return Outcome{Allowed: true, Decision: Decision(decisionPolicyAllow), Reason: "approval policy allowed the request"}, nil
	case PolicyRequire:
		assessment.Reasons = append(assessment.Reasons, reason)
		if b.headless != "" || b.mode == ModeOff {
			b.auditDecision(ctx, request, assessment, decisionPolicyDeny, now, now)
			return Outcome{Allowed: false, Decision: DecisionDeny, Reason: "approval policy requires an interactive approval"}, nil
		}
		grant := grantKey(request)
		if isTool {
			grant = toolGrantKey(request.ToolName)
		}
		return b.await(ctx, request, assessment, now, grant, isTool)
	default:
		return Outcome{}, fmt.Errorf("%w: unknown policy action", ErrInvalidRequest)
	}
}

// await registers one pending request, emits approval.requested and blocks
// until a frontend resolves it, the fail-closed timeout expires, or ctx is
// canceled. request.ID is validated or generated here.
func (b *Broker) await(ctx context.Context, request Request, assessment Assessment,
	now time.Time, grant string, isTool bool) (Outcome, error) {
	id, err := b.requestID(request.ID)
	if err != nil {
		return Outcome{}, err
	}
	request.ID = id
	pending := &pendingRequest{
		request:    request,
		assessment: assessment,
		createdAt:  now,
		resolve:    make(chan resolution, 1),
		grant:      grant,
		tool:       isTool,
	}

	b.mu.Lock()
	if _, exists := b.pending[request.ID]; exists {
		b.mu.Unlock()
		return Outcome{}, fmt.Errorf("%w: %s", ErrDuplicateRequest, request.ID)
	}
	b.pending[request.ID] = pending
	b.mu.Unlock()

	// Start the timeout before emitting so a slow frontend cannot extend the
	// fail-closed deadline.
	timer := time.NewTimer(b.timeout)
	defer timer.Stop()

	b.emitRequested(ctx, pending)
	b.logger.Info("approval requested",
		observability.Component("approval"),
		observability.SessionID(request.SessionID),
		observability.TurnID(request.TurnID),
		observability.ToolCallID(request.ToolCallID),
		observability.ToolName(request.ToolName),
		slog.String("approval_id", request.ID),
		slog.String("risk", string(assessment.Risk)),
		slog.String("reasons", reasonCodes(assessment.Reasons)),
		slog.String("command_summary", summarize(request.Command, commandSummaryLen)),
	)

	select {
	case result := <-pending.resolve:
		b.removePending(pending)
		b.finish(ctx, pending, result.decision)
		return outcomeFor(result.decision), nil
	case <-timer.C:
		if result, ok := b.resolutionOnTimeout(pending); ok {
			b.finish(ctx, pending, result.decision)
			return outcomeFor(result.decision), nil
		}
		b.finish(ctx, pending, DecisionTimeout)
		return Outcome{
			Allowed:  false,
			Decision: DecisionTimeout,
			Reason:   "approval timed out",
		}, nil
	case <-ctx.Done():
		if result, ok := b.resolutionOnCancellation(pending); ok {
			b.finish(ctx, pending, result.decision)
			return Outcome{}, ctx.Err()
		}
		b.auditDecision(context.WithoutCancel(ctx), pending.request, pending.assessment,
			decisionCanceled, pending.createdAt, b.now())
		b.logger.Info("approval canceled",
			observability.Component("approval"),
			observability.SessionID(pending.request.SessionID),
			observability.ToolName(pending.request.ToolName),
			slog.String("approval_id", pending.request.ID),
		)
		return Outcome{}, ctx.Err()
	}
}

// Resolve delivers a frontend decision. "always" intentionally does not
// resolve the request: it returns ErrConfirmationRequired and the caller must
// make a second explicit ConfirmAlways call. A session decision requires a
// request with a session id.
func (b *Broker) Resolve(id string, decision Decision) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("%w: approval id is empty", ErrInvalidRequest)
	}
	if !decision.Valid() {
		return fmt.Errorf("%w: %q", ErrInvalidDecision, decision)
	}

	b.mu.Lock()
	pending, ok := b.pending[id]
	if !ok {
		b.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrUnknownRequest, id)
	}
	if pending.resolved {
		b.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrAlreadyResolved, id)
	}
	if pending.confirming {
		b.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrConfirmationPending, id)
	}

	var persistGrant *SessionGrant
	switch decision {
	case DecisionAlways:
		pending.alwaysRequested = true
		b.mu.Unlock()
		return fmt.Errorf("%w: call ConfirmAlways(%q) after the user confirms", ErrConfirmationRequired, id)
	case DecisionSession:
		if pending.request.SessionID == "" {
			b.mu.Unlock()
			return ErrSessionRequired
		}
		grants := b.sessions[pending.request.SessionID]
		if grants == nil {
			grants = make(map[string]struct{})
			b.sessions[pending.request.SessionID] = grants
		}
		grants[pending.grant] = struct{}{}
		if b.sessionGrants != nil {
			persistGrant = &SessionGrant{
				SessionID: pending.request.SessionID, GrantHash: hashGrant(pending.grant),
				CreatedAt: b.now().UTC().Format(time.RFC3339),
			}
		}
	case DecisionOnce, DecisionDeny, DecisionTimeout:
	}
	pending.resolved = true
	resolve := pending.resolve
	b.mu.Unlock()
	if persistGrant != nil {
		if err := b.sessionGrants.Add(context.Background(), *persistGrant); err != nil {
			b.logger.Warn("persist session approval grant failed",
				observability.Component("approval"),
				observability.SessionID(persistGrant.SessionID),
				observability.Err(err))
		}
	}
	resolve <- resolution{decision: decision}
	return nil
}

// ConfirmAlways completes an "always" decision that was first selected with
// Resolve(id, DecisionAlways). It persists through AllowlistStore when one is
// configured, then keeps the exact command in the in-process allowlist.
func (b *Broker) ConfirmAlways(ctx context.Context, id string) error {
	if ctx == nil {
		return fmt.Errorf("%w: context is nil", ErrInvalidRequest)
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("%w: approval id is empty", ErrInvalidRequest)
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	b.mu.Lock()
	pending, ok := b.pending[id]
	if !ok {
		b.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrUnknownRequest, id)
	}
	if pending.resolved {
		b.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrAlreadyResolved, id)
	}
	if pending.confirming {
		b.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrConfirmationPending, id)
	}
	if !pending.alwaysRequested {
		b.mu.Unlock()
		return fmt.Errorf("%w: select always before confirming", ErrConfirmationRequired)
	}
	pending.confirming = true
	command := pending.request.Command
	grant := pending.grant
	tool := pending.tool
	store := b.allowlistStore
	b.mu.Unlock()

	// Tool approvals are never written to the shell command allowlist. The
	// "always" decision lasts for this process only; a durable grant would let
	// a server silently widen its own authority across sessions.
	if store != nil && !tool {
		if err := store.Add(ctx, command); err != nil {
			b.mu.Lock()
			if b.pending[id] == pending {
				pending.confirming = false
			}
			b.mu.Unlock()
			return fmt.Errorf("persist approval allowlist: %w", err)
		}
	}

	if !tool && b.alwaysGrants != nil {
		hash := hashGrant(command)
		expiresAt := b.now().UTC().Add(b.alwaysTTL)
		if err := b.alwaysGrants.Add(ctx, AlwaysGrant{Hash: hash, ExpiresAt: expiresAt}); err != nil {
			b.mu.Lock()
			if b.pending[id] == pending {
				pending.confirming = false
			}
			b.mu.Unlock()
			return fmt.Errorf("persist always approval grant: %w", err)
		}
		b.mu.Lock()
		b.alwaysHashes[hash] = expiresAt
		b.mu.Unlock()
	}

	b.mu.Lock()
	if tool {
		b.allowlist[grant] = struct{}{}
	} else {
		b.allowlist[command] = struct{}{}
	}
	if current, exists := b.pending[id]; !exists || current != pending || pending.resolved {
		pending.confirming = false
		b.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrUnknownRequest, id)
	}
	pending.confirming = false
	pending.resolved = true
	resolve := pending.resolve
	b.mu.Unlock()

	resolve <- resolution{decision: DecisionAlways}
	return nil
}

// Pending returns a snapshot of unresolved requests, sorted by approval id.
// It is intended for /status and frontend reconnect logic.
func (b *Broker) Pending() []Request {
	b.mu.Lock()
	defer b.mu.Unlock()
	ids := make([]string, 0, len(b.pending))
	for id, pending := range b.pending {
		if !pending.resolved {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	requests := make([]Request, 0, len(ids))
	for _, id := range ids {
		requests = append(requests, b.pending[id].request)
	}
	return requests
}

// ClearSession drops every session-scoped approval for sessionID. The session
// actor calls this when a session ends so grants cannot outlive it.
func (b *Broker) ClearSession(sessionID string) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return
	}
	b.mu.Lock()
	delete(b.sessions, sessionID)
	b.mu.Unlock()
}

func (b *Broker) automaticAllow(request Request) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.allowlist[request.Command]; ok {
		return decisionAllowlist, true
	}
	if expires, ok := b.alwaysHashes[hashGrant(request.Command)]; ok && time.Now().Before(expires) {
		return decisionAllowlist, true
	}
	if request.SessionID != "" {
		grant := grantKey(request)
		if _, ok := b.sessions[request.SessionID][grant]; ok {
			return decisionSessionGrant, true
		}
		if _, ok := b.sessionHashes[request.SessionID][hashGrant(grant)]; ok {
			return decisionSessionGrant, true
		}
	}
	return "", false
}

func (b *Broker) toolGranted(grant, sessionID string) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.allowlist[grant]; ok {
		return decisionAllowlist, true
	}
	if sessionID != "" {
		if _, ok := b.sessions[sessionID][grant]; ok {
			return decisionSessionGrant, true
		}
		if _, ok := b.sessionHashes[sessionID][hashGrant(grant)]; ok {
			return decisionSessionGrant, true
		}
	}
	return "", false
}

func automaticReason(decision string) string {
	switch decision {
	case decisionAllowlist:
		return "command is allowlisted"
	case decisionSessionGrant:
		return "command is approved for this session"
	default:
		return "command is automatically approved"
	}
}

func hashGrant(grant string) string {
	return GrantHash(grant)
}

// GrantHash returns the opaque hash used for persistent approval grants.
func GrantHash(grant string) string {
	sum := sha256.Sum256([]byte(grant))
	return hex.EncodeToString(sum[:])
}

func grantKey(request Request) string {
	return request.Cwd + "\x00" + request.Command
}

func toolGrantKey(toolName string) string {
	return "tool\x00" + toolName
}

func (b *Broker) requestID(provided string) (string, error) {
	id := strings.TrimSpace(provided)
	if id == "" {
		generated, err := b.newID()
		if err != nil {
			return "", fmt.Errorf("generate approval id: %w", err)
		}
		id = strings.TrimSpace(generated)
	}
	if id == "" {
		return "", fmt.Errorf("%w: approval id is empty", ErrInvalidRequest)
	}
	if len(id) > maxApprovalIDBytes {
		return "", fmt.Errorf("%w: approval id is too long", ErrInvalidRequest)
	}
	for index := 0; index < len(id); index++ {
		if id[index] < 0x20 || id[index] == 0x7f {
			return "", fmt.Errorf("%w: approval id contains a control character", ErrInvalidRequest)
		}
	}
	return id, nil
}

func randomID() (string, error) {
	var buffer [16]byte
	if _, err := rand.Read(buffer[:]); err != nil {
		return "", err
	}
	return "ap-" + hex.EncodeToString(buffer[:]), nil
}

func (b *Broker) removePending(pending *pendingRequest) {
	b.mu.Lock()
	if current, ok := b.pending[pending.request.ID]; ok && current == pending {
		delete(b.pending, pending.request.ID)
	}
	b.mu.Unlock()
}

// resolutionOnTimeout prefers a decision that landed at the deadline. The
// pending map is only removed when no decision was accepted.
func (b *Broker) resolutionOnTimeout(pending *pendingRequest) (resolution, bool) {
	b.mu.Lock()
	if pending.resolved {
		b.mu.Unlock()
		return <-pending.resolve, true
	}
	if current, ok := b.pending[pending.request.ID]; ok && current == pending {
		delete(b.pending, pending.request.ID)
	}
	b.mu.Unlock()
	return resolution{}, false
}

// resolutionOnCancellation mirrors the timeout race handling. The turn context
// still wins, so the tool does not execute after cancellation even if a user
// approved concurrently.
func (b *Broker) resolutionOnCancellation(pending *pendingRequest) (resolution, bool) {
	b.mu.Lock()
	if pending.resolved {
		b.mu.Unlock()
		return <-pending.resolve, true
	}
	if current, ok := b.pending[pending.request.ID]; ok && current == pending {
		delete(b.pending, pending.request.ID)
	}
	b.mu.Unlock()
	return resolution{}, false
}

func outcomeFor(decision Decision) Outcome {
	switch decision {
	case DecisionOnce, DecisionSession, DecisionAlways:
		return Outcome{Allowed: true, Decision: decision, Reason: "approved by user"}
	case DecisionDeny:
		return Outcome{Allowed: false, Decision: decision, Reason: "denied by user"}
	case DecisionTimeout:
		return Outcome{Allowed: false, Decision: decision, Reason: "approval timed out"}
	default:
		return Outcome{Allowed: false, Decision: decision, Reason: "unsupported approval decision"}
	}
}

func (b *Broker) finish(ctx context.Context, pending *pendingRequest, decision Decision) {
	now := b.now()
	b.emitResolved(ctx, pending.request.ID, decision)
	b.auditDecision(ctx, pending.request, pending.assessment, string(decision), pending.createdAt, now)
}

func (b *Broker) emitRequested(ctx context.Context, pending *pendingRequest) {
	reasons := make([]ReasonCode, 0, len(pending.assessment.Reasons))
	for _, reason := range pending.assessment.Reasons {
		reasons = append(reasons, reason.Code)
	}
	payload, err := model.MarshalStable(approvalRequestedPayload{
		ApprovalID: pending.request.ID,
		Command:    pending.request.Command,
		Risk:       pending.assessment.Risk,
		Reasons:    reasons,
	})
	if err != nil {
		b.logger.Warn("encode approval request event",
			observability.Component("approval"),
			observability.Err(err))
		return
	}
	b.emit(ctx, model.Event{
		Type:       model.EventApprovalRequested,
		At:         b.now(),
		SessionID:  pending.request.SessionID,
		TurnID:     pending.request.TurnID,
		ToolCallID: pending.request.ToolCallID,
		ToolName:   pending.request.ToolName,
		Data:       payload,
	})
}

func (b *Broker) emitResolved(ctx context.Context, approvalID string, decision Decision) {
	payload, err := model.MarshalStable(approvalResolvedPayload{
		ApprovalID: approvalID,
		Decision:   decision,
	})
	if err != nil {
		b.logger.Warn("encode approval resolved event",
			observability.Component("approval"),
			observability.Err(err))
		return
	}
	b.emit(ctx, model.Event{
		Type: model.EventApprovalResolved,
		At:   b.now(),
		Data: payload,
	})
}

func (b *Broker) emit(ctx context.Context, event model.Event) {
	if b.eventSink == nil {
		return
	}
	defer func() {
		if value := recover(); value != nil {
			b.logger.Warn("approval event sink panicked",
				observability.Component("approval"),
				slog.Any("panic", value))
		}
	}()
	b.eventSink.Emit(ctx, event)
}

func (b *Broker) auditDecision(
	ctx context.Context,
	request Request,
	assessment Assessment,
	decision string,
	createdAt, resolvedAt time.Time,
) {
	record := Record{
		ID:             request.ID,
		SessionID:      request.SessionID,
		TurnID:         request.TurnID,
		ToolCallID:     request.ToolCallID,
		ToolName:       request.ToolName,
		CommandSummary: summarize(request.Command, commandSummaryLen),
		CwdSummary:     summarize(request.Cwd, cwdSummaryLen),
		Risk:           assessment.Risk,
		Reasons:        append([]Reason(nil), assessment.Reasons...),
		Decision:       decision,
		Mode:           b.mode,
		CreatedAt:      createdAt,
		ResolvedAt:     resolvedAt,
	}
	if b.audit != nil {
		auditContext := context.WithoutCancel(ctx)
		func() {
			defer func() {
				if value := recover(); value != nil {
					b.logger.Warn("approval audit sink panicked",
						observability.Component("approval"),
						slog.Any("panic", value))
				}
			}()
			b.audit.Record(auditContext, record)
		}()
	}

	level := slog.LevelInfo
	switch decision {
	case decisionBlocked, decisionHeadlessDeny, string(DecisionDeny),
		string(DecisionTimeout), decisionCanceled:
		level = slog.LevelWarn
	}
	b.logger.Log(ctx, level, "approval decision",
		observability.Component("approval"),
		observability.SessionID(record.SessionID),
		observability.TurnID(record.TurnID),
		observability.ToolCallID(record.ToolCallID),
		observability.ToolName(record.ToolName),
		slog.String("approval_id", record.ID),
		slog.String("risk", string(record.Risk)),
		slog.String("decision", record.Decision),
		slog.String("reasons", reasonCodes(record.Reasons)),
		slog.String("command_summary", record.CommandSummary),
	)
}

func reasonCodes(reasons []Reason) string {
	if len(reasons) == 0 {
		return ""
	}
	codes := make([]string, 0, len(reasons))
	for _, reason := range reasons {
		codes = append(codes, string(reason.Code))
	}
	return strings.Join(codes, ",")
}

func summarize(value string, limit int) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	return observability.TrimForLog(observability.RedactString(value), limit)
}

type approvalRequestedPayload struct {
	ApprovalID string       `json:"approval_id"`
	Command    string       `json:"command"`
	Risk       Risk         `json:"risk"`
	Reasons    []ReasonCode `json:"reasons,omitempty"`
}

type approvalResolvedPayload struct {
	ApprovalID string   `json:"approval_id"`
	Decision   Decision `json:"decision"`
}
