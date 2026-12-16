// Package contract defines the internal service interfaces shared by every
// Shelton entry adapter. Implementations live in internal/app; adapters in
// localapi/acp/gateway depend only on this package.
package contract

import (
	"context"
	"time"
)

type PendingApproval struct {
	ID, ToolName, Command string
}

type SessionRef struct {
	// ID is the stable public session id. It identifies the logical session
	// for its whole lifetime and does not change when compaction creates a
	// new internal segment or resume creates a continuation segment.
	ID                  string
	Key                 string
	Workspace           string
	Model               string
	Status              string
	Archived            bool
	Source              string
	State               string
	QueueMode           bool
	Queued              int
	MessageCount        int
	Active              bool
	PendingApprovals    []PendingApproval
	Created             bool
	FollowedCompression bool
}

type Submission struct {
	Key string
	// ID is the stable public session id.
	ID      string
	Queued  bool
	QueueID string
}

type Message struct {
	ID           string
	Role         string
	Text         string
	HasToolCalls bool
	CreatedAt    time.Time
}

type Messages struct {
	// ID is the stable public session id.
	ID       string
	Messages []Message
}

// DeliveryTarget is the internal correlation carried by an external channel
// submission. It is never serialized on public HTTP/ACP responses.
type DeliveryTarget struct {
	Channel     string
	Account     string
	Peer        string
	Thread      string
	ReplyTo     string
	PrincipalID string
	BindingID   string
}

type SessionInput struct {
	Text        string
	Queue       bool
	Attachments []string
	QueueID     string
	Delivery    *DeliveryTarget
}

type ResumeRequest struct {
	Key    string
	Switch bool
}

type ForkRequest struct {
	Key             string
	Title           string
	BeforeMessageID string
}

type ArchiveRequest struct {
	Reason string
}

type SessionService interface {
	Resolve(ctx context.Context, identifier string) (SessionRef, error)
	Open(ctx context.Context, key, workspace string) (SessionRef, error)
	Submit(ctx context.Context, key string, input SessionInput) (Submission, error)
	Subscribe(ctx context.Context, key string) (EventStream, error)
	Stop(ctx context.Context, key string) (bool, error)
	Status(ctx context.Context, key string) (SessionRef, error)
	Messages(ctx context.Context, identifier string, limit int) (Messages, error)
	MessagesForSession(ctx context.Context, sessionID string, limit int) (Messages, error)
	Compact(ctx context.Context, key string) (string, error)
	Resume(ctx context.Context, identifier string, request ResumeRequest) (SessionRef, error)
	Fork(ctx context.Context, identifier string, request ForkRequest) (SessionRef, error)
	Archive(ctx context.Context, identifier string, request ArchiveRequest) (SessionRef, error)
	Unarchive(ctx context.Context, identifier string) (SessionRef, error)
}

// QueueItem is one durable queued-message summary shared by CLI and API adapters.
type QueueItem struct {
	ID              string
	Source          string
	CreatedAt       time.Time
	AttachmentCount int
	TextBytes       int
}

// QueueStatus is the read-only durable queue view for one session key.
type QueueStatus struct {
	Key    string
	Queued int
	Items  []QueueItem
}
