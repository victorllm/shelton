package agent

import (
	"fmt"
	"sync"

	"shelton/internal/model"
	"shelton/internal/prompt"
)

// promptSnapshotCache caches frozen prompt snapshots per session.
type promptSnapshotCache struct {
	mu        sync.Mutex
	snapshots map[string]prompt.Snapshot
}

func newPromptSnapshotCache() *promptSnapshotCache {
	return &promptSnapshotCache{snapshots: make(map[string]prompt.Snapshot)}
}

func (c *promptSnapshotCache) get(sessionID string) (prompt.Snapshot, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	snapshot, ok := c.snapshots[sessionID]
	return snapshot, ok
}

func (c *promptSnapshotCache) put(sessionID string, snapshot prompt.Snapshot) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.snapshots[sessionID] = snapshot
}

// activeTurnGuard enforces at most one active turn per session key.
type activeTurnGuard struct {
	mu     sync.Mutex
	active map[string]string
}

func newActiveTurnGuard() *activeTurnGuard {
	return &activeTurnGuard{active: make(map[string]string)}
}

func (g *activeTurnGuard) begin(sessionID string) (string, func(), error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if activeTurn, ok := g.active[sessionID]; ok {
		return "", nil, model.NewError(model.CodeConflict, "agent.turn",
			fmt.Sprintf("session %q already has an active turn (%s)", sessionID, activeTurn))
	}
	turnID := newTurnID()
	g.active[sessionID] = turnID
	release := func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		for id, activeTurn := range g.active {
			if activeTurn == turnID {
				delete(g.active, id)
			}
		}
	}
	return turnID, release, nil
}

func (g *activeTurnGuard) adopt(oldSessionID, newSessionID, turnID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.active[oldSessionID] == turnID {
		g.active[newSessionID] = turnID
	}
}

func (r *Runner) adoptTurn(oldSessionID, newSessionID, turnID string) {
	r.activeGuard.adopt(oldSessionID, newSessionID, turnID)
}

func (r *Runner) beginTurn(sessionID string) (string, func(), error) {
	return r.activeGuard.begin(sessionID)
}
