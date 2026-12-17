// Package approval implements the approval interaction service. It displays
// approval tickets, waits for a human decision, manages session/always grants
// and emits approval events. It never classifies commands, evaluates policy,
// applies allowlists or decides whether an operation is allowed: those
// decisions belong to PolicyEngine.
package approval

import (
	"context"
	"errors"
	"time"

	"shelton/internal/model"
	"shelton/internal/security/shell"
)

// Risk, ReasonCode, Reason and Assessment are aliases of the pure shell
// classifier types retained for approval audit records. The approval service
// does not invoke the classifier.
type Risk = shell.Risk

const (
	RiskSafe      = shell.RiskSafe
	RiskDangerous = shell.RiskDangerous
	RiskBlocked   = shell.RiskBlocked
)

type ReasonCode = shell.ReasonCode

const (
	ReasonRootDelete        = shell.ReasonRootDelete
	ReasonNoPreserveRoot    = shell.ReasonNoPreserveRoot
	ReasonForkBomb          = shell.ReasonForkBomb
	ReasonFilesystemFormat  = shell.ReasonFilesystemFormat
	ReasonBlockDeviceWrite  = shell.ReasonBlockDeviceWrite
	ReasonRecursiveDelete   = shell.ReasonRecursiveDelete
	ReasonRootPathDelete    = shell.ReasonRootPathDelete
	ReasonPermissionChange  = shell.ReasonPermissionChange
	ReasonDiskOperation     = shell.ReasonDiskOperation
	ReasonDestructiveSQL    = shell.ReasonDestructiveSQL
	ReasonSensitivePath     = shell.ReasonSensitivePath
	ReasonSensitiveWorkdir  = shell.ReasonSensitiveWorkdir
	ReasonServiceControl    = shell.ReasonServiceControl
	ReasonKillAll           = shell.ReasonKillAll
	ReasonInterpreter       = shell.ReasonInterpreter
	ReasonPipeToShell       = shell.ReasonPipeToShell
	ReasonProcessSubstitute = shell.ReasonProcessSubstitute
	ReasonIndirectDelete    = shell.ReasonIndirectDelete
	ReasonInPlaceEdit       = shell.ReasonInPlaceEdit
	ReasonPrivilege         = shell.ReasonPrivilege
	ReasonSelfTermination   = shell.ReasonSelfTermination
	ReasonBackgroundGateway = shell.ReasonBackgroundGateway
	ReasonToolApproval      = shell.ReasonToolApproval
	ReasonPolicy            = shell.ReasonPolicy
)

type Reason = shell.Reason

type Assessment = shell.Assessment

// Decision is a response to one approval request. Timeout is produced by the
// service, but frontends may also resolve a request as timeout to fail closed.
type Decision string

const (
	DecisionOnce    Decision = "once"
	DecisionSession Decision = "session"
	DecisionAlways  Decision = "always"
	DecisionDeny    Decision = "deny"
	DecisionTimeout Decision = "timeout"
)

// Valid reports whether d is a supported resolution decision.
func (d Decision) Valid() bool {
	switch d {
	case DecisionOnce, DecisionSession, DecisionAlways, DecisionDeny, DecisionTimeout:
		return true
	default:
		return false
	}
}

// Request describes one classified operation awaiting approval. It is a UI
// display object; the approval service never evaluates it.
type Request struct {
	// ID is optional. The service generates a random id when empty.
	ID         string
	SessionID  string
	TurnID     string
	ToolCallID string
	ToolName   string
	Command    string
	Cwd        string
	Risk       Risk
}

// Outcome is the service's answer. Operational failures are returned as
// errors; a denied or timed-out request is a valid outcome with Allowed=false.
type Outcome struct {
	Allowed  bool
	Decision Decision
	Reason   string
}

// Record is one approval audit event. It records the UI/authorization state
// machine outcome, not a policy decision.
type Record struct {
	ID             string
	SessionID      string
	TurnID         string
	ToolCallID     string
	ToolName       string
	CommandSummary string
	CwdSummary     string
	Risk           Risk
	Reasons        []Reason
	Decision       string
	CreatedAt      time.Time
	ResolvedAt     time.Time
}

// AuditSink persists or forwards approval interaction records.
type AuditSink interface {
	Record(ctx context.Context, record Record)
}

// EventSink is the subset of the agent event bus used by the approval service.
type EventSink interface {
	Emit(ctx context.Context, event model.Event)
}

// SessionGrant is one persisted session-scoped grant. GrantHash is an opaque
// hash; raw commands and paths never enter the grant store.
type SessionGrant struct {
	SessionID string `json:"session_id"`
	GrantHash string `json:"grant_hash"`
	CreatedAt string `json:"created_at,omitempty"`
}

// SessionGrantStore persists session-scoped approvals across restarts.
type SessionGrantStore interface {
	Load(ctx context.Context) ([]SessionGrant, error)
	Add(ctx context.Context, grant SessionGrant) error
}

// AlwaysGrant is one persistent shell "always" grant. Only the hash is stored.
type AlwaysGrant struct {
	Hash      string    `json:"hash"`
	ExpiresAt time.Time `json:"expires_at"`
}

// AlwaysGrantStore persists shell "always" grants.
type AlwaysGrantStore interface {
	Load(ctx context.Context) ([]AlwaysGrant, error)
	Add(ctx context.Context, grant AlwaysGrant) error
	Revoke(ctx context.Context, hash string) error
}

var (
	// ErrInvalidRequest reports a malformed approval request.
	ErrInvalidRequest = errors.New("invalid approval request")
	// ErrInvalidDecision reports an unsupported resolution decision.
	ErrInvalidDecision = errors.New("invalid approval decision")
	// ErrUnknownRequest reports an id with no pending request.
	ErrUnknownRequest = errors.New("approval request not found")
	// ErrAlreadyResolved reports a duplicate resolution.
	ErrAlreadyResolved = errors.New("approval request already resolved")
	// ErrDuplicateRequest reports a reused pending id.
	ErrDuplicateRequest = errors.New("approval request id is already pending")
	// ErrConfirmationRequired reports that "always" must be confirmed with a
	// second explicit call to ConfirmAlways.
	ErrConfirmationRequired = errors.New("always approval requires explicit confirmation")
	// ErrConfirmationPending reports that a confirmation is being persisted.
	ErrConfirmationPending = errors.New("approval confirmation is already in progress")
	// ErrSessionRequired reports a session approval without a session id.
	ErrSessionRequired = errors.New("session approval requires a session id")
)
