// Package approval classifies shell commands by risk and brokers interactive
// decisions for dangerous operations.
//
// The classifier is deliberately conservative, but it is not a security
// boundary: shell static matching can be bypassed with encoding, aliases,
// generated scripts or lazy evaluation. Approval must be combined with path
// guards, least privilege and a container or remote sandbox. The hard blacklist
// is always evaluated before approval mode, so neither YOLO/off mode nor an
// allowlist can bypass it.
package approval

import (
	"context"
	"errors"
	"time"

	"shelton/internal/model"
	"shelton/internal/security/shell"
)

// Risk, ReasonCode, Reason and Assessment are aliases of the pure shell
// classifier types. The approval layer no longer owns or invokes the hard
// blacklist; they remain aliases only for approval UI records and transitional
// callers until v1.37-08 removes the legacy broker policy path.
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

// Assess classifies a command without a working directory.
func Assess(command string) shell.Assessment { return shell.Assess(command) }

// AssessInDir classifies a command in a working directory.
func AssessInDir(command, cwd string) shell.Assessment { return shell.AssessInDir(command, cwd) }

// Decision is a response to one approval request. Timeout is produced by the
// broker, but frontends may also resolve a request as timeout to fail closed.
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

// Mode selects how dangerous commands are handled.
type Mode string

const (
	// ModeManual prompts for every dangerous command.
	ModeManual Mode = "manual"
	// ModeSmart reserves the auxiliary-model assessment design. Until that
	// integration exists it behaves like ModeManual (fail closed).
	ModeSmart Mode = "smart"
	// ModeOff skips prompts. The hard blacklist remains active.
	ModeOff Mode = "off"
)

// Valid reports whether m is a configured approval mode.
func (m Mode) Valid() bool {
	switch m {
	case ModeManual, ModeSmart, ModeOff:
		return true
	default:
		return false
	}
}

// Request describes one command awaiting approval.
type Request struct {
	// ID is optional. The broker generates a random id when it is empty.
	ID         string
	SessionID  string
	TurnID     string
	ToolCallID string
	ToolName   string
	Command    string
	// Cwd is the command's working directory when the backend knows it. It is
	// used to resolve relative destructive targets such as "rm -rf ..".
	Cwd string
}

// Outcome is the broker's answer. Operational failures are returned as errors;
// a denied or timed-out request is a valid outcome with Allowed=false.
type Outcome struct {
	Allowed  bool
	Decision Decision
	Reason   string
}

// ToolRequest describes one non-shell operation that needs an approval
// decision, such as an MCP tool call. The broker never executes it; the caller
// runs the operation only when Outcome.Allowed is true. ToolName must be a
// short, secret-free label, because frontends and audit records display it.
type ToolRequest struct {
	ID         string
	SessionID  string
	TurnID     string
	ToolCallID string
	ToolName   string
	// ReadOnly reports the server's readOnlyHint annotation. It is advisory:
	// headless allow_safe mode may permit a read-only tool, while interactive
	// modes still prompt. A server can lie, so this never bypasses the hard
	// blacklist or shell classification (which do not apply to tool calls).
	ReadOnly bool
}

// Record is one approval audit event. CommandSummary is redacted and bounded;
// the raw command is never written to logs by the broker. Decision is one of
// the user decisions (once/session/always/deny/timeout) or a broker-generated
// value: off, allowlist, session_allow, blocked or canceled.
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
	Mode           Mode
	CreatedAt      time.Time
	ResolvedAt     time.Time
}

// AuditSink persists or forwards approval records. The broker invokes it for
// both user decisions and automatic allow/deny decisions. Implementations must
// be safe for concurrent use. Persistence of the SQLite approvals table and
// JSONL audit file belongs to M2-09; this package only defines the boundary.
type AuditSink interface {
	Record(ctx context.Context, record Record)
}

// EventSink is the subset of the agent event bus used by the broker. Emit must
// not block; the broker calls it synchronously before waiting for a decision.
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

// SessionGrantStore persists session-scoped approvals across process restarts.
// Implementations must be safe for concurrent use and must never store the raw
// command/path.
type SessionGrantStore interface {
	Load(ctx context.Context) ([]SessionGrant, error)
	Add(ctx context.Context, grant SessionGrant) error
}

// AlwaysGrant is one persistent shell "always" grant. Only the hash is stored.
type AlwaysGrant struct {
	Hash      string    `json:"hash"`
	ExpiresAt time.Time `json:"expires_at"`
}

// AlwaysGrantStore persists shell "always" grants. Tool grants are never
// written here; they remain process-scoped.
type AlwaysGrantStore interface {
	Load(ctx context.Context) ([]AlwaysGrant, error)
	Add(ctx context.Context, grant AlwaysGrant) error
	Revoke(ctx context.Context, hash string) error
}

// AllowlistStore persists an "always" decision, normally into the config
// allowlist. A nil store keeps the approval in memory for this process only.
// Implementations must write atomically and must not log the command.
type AllowlistStore interface {
	Add(ctx context.Context, command string) error
}

// BlockedError reports a hard-blacklist rejection. It intentionally does not
// include the command, which may contain secrets.
type BlockedError struct {
	Assessment Assessment
}

// Error implements error.
func (e *BlockedError) Error() string {
	if e == nil {
		return ErrBlocked.Error()
	}
	return "command blocked by hard blacklist: " + e.Assessment.Summary()
}

// Unwrap allows errors.Is(err, ErrBlocked).
func (e *BlockedError) Unwrap() error { return ErrBlocked }

var (
	// ErrBlocked reports a command on the hard blacklist.
	ErrBlocked = errors.New("command is blocked by the hard blacklist")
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
