package model

import "time"

// SessionListItem is one read-model row for session list screens.
type SessionListItem struct {
	Session           Session
	ConversationKind  ConversationKind
	ConversationTitle string
	SessionKey        string
	Archived          bool
}

// SessionQueueKeyStats reports non-content queue counts for one session key.
type SessionQueueKeyStats struct {
	Queued         int
	Dispatched     int
	Interrupted    int
	Terminal       int
	OldestQueuedAt *time.Time
}
