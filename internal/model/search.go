package model

import "time"

// SessionSearchQuery describes one cross-session message search. A zero Limit
// selects the store default; a zero Context means no surrounding messages.
// After and Before form a half-open time range: messages at or after After and
// strictly before Before are returned.
type SessionSearchQuery struct {
	Query     string
	Limit     int
	Context   int
	After     *time.Time
	Before    *time.Time
	Source    Source
	SessionID string
	// Scroll is an opaque cursor returned by a previous search. It is only
	// valid for the same query text, filters and context size.
	Scroll string
}

// SessionSearchHit is one matched message plus its surrounding messages from
// the same session segment.
type SessionSearchHit struct {
	Message        Message   `json:"message"`
	SessionID      string    `json:"session_id"`
	ConversationID string    `json:"conversation_id"`
	Source         Source    `json:"source"`
	Before         []Message `json:"before,omitempty"`
	After          []Message `json:"after,omitempty"`
}

// SessionSearchResult is one page of search hits in newest-first order.
// PrevScroll and NextScroll are opaque cursors for the newer and older page
// adjacent to this one; empty means no page exists in that direction.
type SessionSearchResult struct {
	Hits       []SessionSearchHit `json:"hits"`
	NextScroll string             `json:"next_scroll,omitempty"`
	PrevScroll string             `json:"prev_scroll,omitempty"`
}
