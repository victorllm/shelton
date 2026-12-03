// Package acp implements the Agent Client Protocol (ACP) v1 bridge for
// Shelton. It is a thin stdio frontend: every session, prompt, tool call,
// approval and cancellation is delegated to a running `shelton serve` through
// the local API. The package never opens SQLite, never takes the profile lock
// and never starts a second runtime.
package acp
