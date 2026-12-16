package model

import "time"

// ApprovalNotification is the durable external-channel prompt for one pending
// approval. Routing fields are derived from the session binding at read time.
type ApprovalNotification struct {
	ApprovalID   string
	SessionID    string
	ToolName     string
	Command      string
	Risk         string
	Decision     string
	State        string
	Resolved     bool
	Channel      string
	AccountID    string
	PeerID       string
	ThreadID     string
	PrincipalID  string
	BindingID    string
	SessionKey   string
	AgentProfile string
	CreatedAt    time.Time
	SentAt       *time.Time
}
