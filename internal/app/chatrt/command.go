package chatrt

// Action classifies one parsed interactive command result.
type Action int

const (
	ActionNotCommand Action = iota
	ActionHandled
	ActionSubmit
	ActionExit
)
