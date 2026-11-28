// Package app is the composition root for the Shelton runtime.
//
// It wires configuration, storage, providers, tools, sessions, gateways and
// the scheduler together, then owns their lifecycle. M0 exposes the standalone
// chat frontend; the resident runtime is added in later milestones.
package app
