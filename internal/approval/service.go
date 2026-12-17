package approval

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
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
	decisionSessionGrant = "session_allow"
	decisionAlwaysGrant  = "always_grant"
	decisionCanceled     = "canceled"
)

// Options configures the approval interaction service. It deliberately has no
// mode, allowlist, headless or policy fields: those are policy configuration.
type Options struct {
	Timeout time.Duration
	// EventSink receives approval.requested and approval.resolved events.
	EventSink EventSink
	Audit     AuditSink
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

type resolution struct {
	decision Decision
}

type pendingRequest struct {
	request    Request
	assessment Assessment
	createdAt  time.Time
	resolve    chan resolution
	grant      string
	tool       bool

	resolved        bool
	alwaysRequested bool
	confirming      bool
}

// Service serializes approval UI state and correlates tickets with decisions.
// It only displays, waits, records and manages grants. PolicyEngine decides
// whether an operation reaches the service at all.
type Service struct {
	timeout       time.Duration
	eventSink     EventSink
	audit         AuditSink
	sessionGrants SessionGrantStore
	alwaysGrants  AlwaysGrantStore
	alwaysTTL     time.Duration
	alwaysHashes  map[string]time.Time
	processGrants map[string]struct{}
	logger        *slog.Logger
	now           func() time.Time
	newID         func() (string, error)

	mu            sync.Mutex
	sessions      map[string]map[string]struct{}
	sessionHashes map[string]map[string]struct{}
	pending       map[string]*pendingRequest
}

// New validates options and creates an approval Service.
func New(options Options) (*Service, error) {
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
				observability.Component("approval"), observability.Err(loadErr))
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
	return &Service{
		timeout:       timeout,
		eventSink:     options.EventSink,
		audit:         options.Audit,
		sessionGrants: options.SessionGrantStore,
		alwaysGrants:  options.AlwaysGrantStore,
		alwaysTTL:     alwaysTTL,
		alwaysHashes:  alwaysHashes,
		processGrants: make(map[string]struct{}),
		logger:        logger,
		now:           now,
		newID:         newID,
		sessions:      make(map[string]map[string]struct{}),
		sessionHashes: sessionHashes,
		pending:       make(map[string]*pendingRequest),
	}, nil
}

// Decide implements policy.ApprovalDecider. It resolves existing session or
// always grants or prompts a human, then returns the interaction outcome. It
// cannot convert a policy deny/block into allow because PolicyEngine only
// invokes it after an aggregated require_approval decision.
func (s *Service) Decide(ctx context.Context, ticket policy.ApprovalTicket) (policy.ApprovalOutcome, error) {
	if s == nil {
		return policy.ApprovalOutcome{}, fmt.Errorf("approval: service is nil")
	}
	if ctx == nil {
		return policy.ApprovalOutcome{}, fmt.Errorf("%w: context is nil", ErrInvalidRequest)
	}
	if err := ctx.Err(); err != nil {
		return policy.ApprovalOutcome{}, err
	}
	ticket.ID = strings.TrimSpace(ticket.ID)
	ticket.ToolName = strings.TrimSpace(ticket.ToolName)
	ticket.Command = strings.TrimSpace(ticket.Command)
	ticket.Cwd = strings.TrimSpace(ticket.Cwd)
	if ticket.ToolName == "" {
		return policy.ApprovalOutcome{}, fmt.Errorf("%w: tool name is empty", ErrInvalidRequest)
	}
	if ticket.IsShell && ticket.Command == "" {
		return policy.ApprovalOutcome{}, fmt.Errorf("%w: command is empty", ErrInvalidRequest)
	}
	display := Request{
		ID: ticket.ID, SessionID: ticket.Scope.SessionID, TurnID: ticket.Scope.TurnID,
		ToolCallID: ticket.ToolCallID, ToolName: ticket.ToolName,
		Command: ticket.Command, Cwd: ticket.Cwd, Risk: Risk(ticket.Risk),
	}
	if display.Command == "" {
		display.Command = ticket.ToolName
	}
	reasonCode := ReasonPolicy
	if !ticket.IsShell {
		reasonCode = ReasonToolApproval
	}
	description := strings.TrimSpace(ticket.Summary)
	if description == "" {
		description = "policy requires approval"
	}
	assessment := Assessment{Risk: Risk(ticket.Risk), Reasons: []Reason{{
		Code: reasonCode, Description: description,
	}}}
	id, err := s.requestID(display.ID)
	if err != nil {
		return policy.ApprovalOutcome{}, err
	}
	display.ID = id
	now := s.now()
	grant := ticketGrantKey(ticket)
	if decision, ok := s.granted(ticket, grant, now); ok {
		s.auditDecision(ctx, display, assessment, decision, now, now)
		return policy.ApprovalOutcome{
			Allowed: true, ApprovalID: id, Decision: decision,
			Reason: "existing approval grant matched",
		}, nil
	}
	outcome, err := s.await(ctx, display, assessment, now, grant, !ticket.IsShell)
	if err != nil {
		return policy.ApprovalOutcome{}, err
	}
	return policy.ApprovalOutcome{
		Allowed: outcome.Allowed, ApprovalID: id, Decision: string(outcome.Decision),
		Reason: outcome.Reason, Timeout: outcome.Decision == DecisionTimeout,
	}, nil
}

func (s *Service) granted(ticket policy.ApprovalTicket, grant string, now time.Time) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ticket.IsShell {
		if expires, ok := s.alwaysHashes[hashGrant(ticket.Command)]; ok && now.Before(expires) {
			return decisionAlwaysGrant, true
		}
	}
	if !ticket.IsShell {
		if _, ok := s.processGrants[grant]; ok {
			return decisionAlwaysGrant, true
		}
	}
	sessionID := ticket.Scope.SessionID
	if sessionID != "" {
		if _, ok := s.sessions[sessionID][grant]; ok {
			return decisionSessionGrant, true
		}
		if _, ok := s.sessionHashes[sessionID][hashGrant(grant)]; ok {
			return decisionSessionGrant, true
		}
	}
	return "", false
}

func ticketGrantKey(ticket policy.ApprovalTicket) string {
	if ticket.IsShell {
		return ticket.Cwd + "\x00" + ticket.Command
	}
	return toolGrantKey(ticket.ToolName)
}

// await registers one pending request, emits approval.requested and blocks
// until a frontend resolves it, the fail-closed timeout expires, or ctx is
// canceled.
func (s *Service) await(ctx context.Context, request Request, assessment Assessment,
	now time.Time, grant string, isTool bool,
) (Outcome, error) {
	id, err := s.requestID(request.ID)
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

	s.mu.Lock()
	if _, exists := s.pending[request.ID]; exists {
		s.mu.Unlock()
		return Outcome{}, fmt.Errorf("%w: %s", ErrDuplicateRequest, request.ID)
	}
	s.pending[request.ID] = pending
	s.mu.Unlock()

	timer := time.NewTimer(s.timeout)
	defer timer.Stop()

	s.emitRequested(ctx, pending)
	s.logger.Info("approval requested",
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
		s.removePending(pending)
		s.finish(ctx, pending, result.decision)
		return outcomeFor(result.decision), nil
	case <-timer.C:
		if result, ok := s.resolutionOnTimeout(pending); ok {
			s.finish(ctx, pending, result.decision)
			return outcomeFor(result.decision), nil
		}
		s.finish(ctx, pending, DecisionTimeout)
		return Outcome{Allowed: false, Decision: DecisionTimeout, Reason: "approval timed out"}, nil
	case <-ctx.Done():
		if result, ok := s.resolutionOnCancellation(pending); ok {
			s.finish(ctx, pending, result.decision)
			return Outcome{}, ctx.Err()
		}
		s.auditDecision(context.WithoutCancel(ctx), pending.request, pending.assessment,
			decisionCanceled, pending.createdAt, s.now())
		s.logger.Info("approval canceled",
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
// make a second explicit ConfirmAlways call.
func (s *Service) Resolve(id string, decision Decision) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("%w: approval id is empty", ErrInvalidRequest)
	}
	if !decision.Valid() {
		return fmt.Errorf("%w: %q", ErrInvalidDecision, decision)
	}

	s.mu.Lock()
	pending, ok := s.pending[id]
	if !ok {
		s.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrUnknownRequest, id)
	}
	if pending.resolved {
		s.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrAlreadyResolved, id)
	}
	if pending.confirming {
		s.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrConfirmationPending, id)
	}

	var persistGrant *SessionGrant
	switch decision {
	case DecisionAlways:
		pending.alwaysRequested = true
		s.mu.Unlock()
		return fmt.Errorf("%w: call ConfirmAlways(%q) after the user confirms", ErrConfirmationRequired, id)
	case DecisionSession:
		if pending.request.SessionID == "" {
			s.mu.Unlock()
			return ErrSessionRequired
		}
		grants := s.sessions[pending.request.SessionID]
		if grants == nil {
			grants = make(map[string]struct{})
			s.sessions[pending.request.SessionID] = grants
		}
		grants[pending.grant] = struct{}{}
		if s.sessionGrants != nil {
			persistGrant = &SessionGrant{
				SessionID: pending.request.SessionID, GrantHash: hashGrant(pending.grant),
				CreatedAt: s.now().UTC().Format(time.RFC3339),
			}
		}
	case DecisionOnce, DecisionDeny, DecisionTimeout:
	}
	pending.resolved = true
	resolve := pending.resolve
	s.mu.Unlock()
	if persistGrant != nil {
		if err := s.sessionGrants.Add(context.Background(), *persistGrant); err != nil {
			s.logger.Warn("persist session approval grant failed",
				observability.Component("approval"),
				observability.SessionID(persistGrant.SessionID),
				observability.Err(err))
		}
	}
	resolve <- resolution{decision: decision}
	return nil
}

// ConfirmAlways completes an "always" decision that was first selected with
// Resolve(id, DecisionAlways). Shell grants persist through AlwaysGrantStore
// when configured; tool grants remain process-scoped.
func (s *Service) ConfirmAlways(ctx context.Context, id string) error {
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

	s.mu.Lock()
	pending, ok := s.pending[id]
	if !ok {
		s.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrUnknownRequest, id)
	}
	if pending.resolved {
		s.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrAlreadyResolved, id)
	}
	if pending.confirming {
		s.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrConfirmationPending, id)
	}
	if !pending.alwaysRequested {
		s.mu.Unlock()
		return fmt.Errorf("%w: select always before confirming", ErrConfirmationRequired)
	}
	pending.confirming = true
	command := pending.request.Command
	grant := pending.grant
	tool := pending.tool
	s.mu.Unlock()

	if !tool && s.alwaysGrants != nil {
		hash := hashGrant(command)
		expiresAt := s.now().UTC().Add(s.alwaysTTL)
		if err := s.alwaysGrants.Add(ctx, AlwaysGrant{Hash: hash, ExpiresAt: expiresAt}); err != nil {
			s.mu.Lock()
			if s.pending[id] == pending {
				pending.confirming = false
			}
			s.mu.Unlock()
			return fmt.Errorf("persist always approval grant: %w", err)
		}
		s.mu.Lock()
		s.alwaysHashes[hash] = expiresAt
		s.mu.Unlock()
	}

	s.mu.Lock()
	if tool {
		s.processGrants[grant] = struct{}{}
	} else {
		s.alwaysHashes[hashGrant(command)] = s.now().UTC().Add(s.alwaysTTL)
	}
	if current, exists := s.pending[id]; !exists || current != pending || pending.resolved {
		pending.confirming = false
		s.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrUnknownRequest, id)
	}
	pending.confirming = false
	pending.resolved = true
	resolve := pending.resolve
	s.mu.Unlock()

	resolve <- resolution{decision: DecisionAlways}
	return nil
}

// Pending returns a snapshot of unresolved requests, sorted by approval id.
func (s *Service) Pending() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make([]string, 0, len(s.pending))
	for id, pending := range s.pending {
		if !pending.resolved {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	requests := make([]Request, 0, len(ids))
	for _, id := range ids {
		requests = append(requests, s.pending[id].request)
	}
	return requests
}

// ClearSession drops every session-scoped approval for sessionID.
func (s *Service) ClearSession(sessionID string) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return
	}
	s.mu.Lock()
	delete(s.sessions, sessionID)
	s.mu.Unlock()
}

func hashGrant(grant string) string { return GrantHash(grant) }

// GrantHash returns the opaque hash used for persistent approval grants.
func GrantHash(grant string) string {
	sum := sha256.Sum256([]byte(grant))
	return hex.EncodeToString(sum[:])
}

func toolGrantKey(toolName string) string { return "tool\x00" + toolName }

func (s *Service) requestID(provided string) (string, error) {
	id := strings.TrimSpace(provided)
	if id == "" {
		generated, err := s.newID()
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

func (s *Service) removePending(pending *pendingRequest) {
	s.mu.Lock()
	if current, ok := s.pending[pending.request.ID]; ok && current == pending {
		delete(s.pending, pending.request.ID)
	}
	s.mu.Unlock()
}

func (s *Service) resolutionOnTimeout(pending *pendingRequest) (resolution, bool) {
	s.mu.Lock()
	if pending.resolved {
		s.mu.Unlock()
		return <-pending.resolve, true
	}
	if current, ok := s.pending[pending.request.ID]; ok && current == pending {
		delete(s.pending, pending.request.ID)
	}
	s.mu.Unlock()
	return resolution{}, false
}

func (s *Service) resolutionOnCancellation(pending *pendingRequest) (resolution, bool) {
	s.mu.Lock()
	if pending.resolved {
		s.mu.Unlock()
		return <-pending.resolve, true
	}
	if current, ok := s.pending[pending.request.ID]; ok && current == pending {
		delete(s.pending, pending.request.ID)
	}
	s.mu.Unlock()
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

func (s *Service) finish(ctx context.Context, pending *pendingRequest, decision Decision) {
	now := s.now()
	s.emitResolved(ctx, pending.request.ID, decision)
	s.auditDecision(ctx, pending.request, pending.assessment, string(decision), pending.createdAt, now)
}

func (s *Service) emitRequested(ctx context.Context, pending *pendingRequest) {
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
		s.logger.Warn("encode approval request event",
			observability.Component("approval"), observability.Err(err))
		return
	}
	s.emit(ctx, model.Event{
		Type:       model.EventApprovalRequested,
		At:         s.now(),
		SessionID:  pending.request.SessionID,
		TurnID:     pending.request.TurnID,
		ToolCallID: pending.request.ToolCallID,
		ToolName:   pending.request.ToolName,
		Data:       payload,
	})
}

func (s *Service) emitResolved(ctx context.Context, approvalID string, decision Decision) {
	payload, err := model.MarshalStable(approvalResolvedPayload{
		ApprovalID: approvalID, Decision: decision,
	})
	if err != nil {
		s.logger.Warn("encode approval resolved event",
			observability.Component("approval"), observability.Err(err))
		return
	}
	s.emit(ctx, model.Event{Type: model.EventApprovalResolved, At: s.now(), Data: payload})
}

func (s *Service) emit(ctx context.Context, event model.Event) {
	if s.eventSink == nil {
		return
	}
	defer func() {
		if value := recover(); value != nil {
			s.logger.Warn("approval event sink panicked",
				observability.Component("approval"), slog.Any("panic", value))
		}
	}()
	s.eventSink.Emit(ctx, event)
}

func (s *Service) auditDecision(ctx context.Context, request Request, assessment Assessment,
	decision string, createdAt, resolvedAt time.Time,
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
		CreatedAt:      createdAt,
		ResolvedAt:     resolvedAt,
	}
	if s.audit != nil {
		auditContext := context.WithoutCancel(ctx)
		func() {
			defer func() {
				if value := recover(); value != nil {
					s.logger.Warn("approval audit sink panicked",
						observability.Component("approval"), slog.Any("panic", value))
				}
			}()
			s.audit.Record(auditContext, record)
		}()
	}

	level := slog.LevelInfo
	switch decision {
	case string(DecisionDeny), string(DecisionTimeout), decisionCanceled:
		level = slog.LevelWarn
	}
	s.logger.Log(ctx, level, "approval decision",
		observability.Component("approval"),
		observability.SessionID(request.SessionID),
		observability.TurnID(request.TurnID),
		observability.ToolCallID(request.ToolCallID),
		observability.ToolName(request.ToolName),
		slog.String("approval_id", request.ID),
		slog.String("decision", decision),
		slog.String("risk", string(assessment.Risk)),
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
	value = strings.Join(strings.Fields(strings.TrimSpace(value)), " ")
	if limit <= 0 || len([]rune(value)) <= limit {
		return value
	}
	return string([]rune(value)[:limit-3]) + "..."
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

var _ policy.ApprovalDecider = (*Service)(nil)
