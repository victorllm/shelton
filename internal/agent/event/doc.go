// Package event provides the in-process event fan-out used by the agent and
// its frontends. Publishers never block on slow subscribers: each subscription
// has a bounded buffer, and buffers shed non-critical progress events first.
package event
