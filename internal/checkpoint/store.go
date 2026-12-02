package checkpoint

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"shelton/internal/model"
)

const stateVersion = 1

const (
	eventCreated        = "checkpoint.created"
	eventCompleted      = "checkpoint.completed"
	eventFailed         = "checkpoint.failed"
	eventRolledBack     = "checkpoint.rolled_back"
	eventRollbackFailed = "checkpoint.rollback_failed"
)

// stateFile is the per-workspace checkpoint index. The git repository is the
// source of tree contents; this file only names retained checkpoints and the
// paths each protected operation changed.
type stateFile struct {
	Version   int        `json:"version"`
	Workspace string     `json:"workspace"`
	UpdatedAt time.Time  `json:"updated_at"`
	Snapshots []Snapshot `json:"snapshots"`
	// PrunedSessions names sessions that lost a checkpoint to quota pruning.
	// Session rollback cannot be complete for them because a pruned record may
	// be the earliest state or the only record of a changed path.
	PrunedSessions map[string]bool `json:"pruned_sessions,omitempty"`
}

func (m *Manager) statePath() string { return filepath.Join(m.dir, "state.json") }
func (m *Manager) auditPath() string { return filepath.Join(m.dir, "audit.jsonl") }
func (m *Manager) lockPath() string  { return filepath.Join(m.dir, "state.lock") }

func (m *Manager) withLock(ctx context.Context, fn func() error) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	release, err := acquireFileLock(ctx, m.lockPath())
	if err != nil {
		return err
	}
	defer release()
	return fn()
}

// readState reads the checkpoint index without taking the lock. Atomic renames
// make a concurrent read safe; mutations always go through withLock.
func (m *Manager) readState(ctx context.Context) (stateFile, error) {
	if err := ctxErr(ctx); err != nil {
		return stateFile{}, err
	}
	return m.loadState()
}

func (m *Manager) loadState() (stateFile, error) {
	state := stateFile{Version: stateVersion, Workspace: m.workspace}
	data, err := os.ReadFile(m.statePath())
	if err != nil {
		if os.IsNotExist(err) {
			return state, nil
		}
		return stateFile{}, model.WrapError(model.CodeStore, "checkpoint.state.read", err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return state, nil
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return stateFile{}, model.WrapErrorf(model.CodeStore, "checkpoint.state.read", err,
			"checkpoint state %s is corrupt", m.statePath())
	}
	if state.Version > stateVersion {
		return stateFile{}, model.NewError(model.CodeStore, "checkpoint.state.read",
			fmt.Sprintf("checkpoint state version %d is newer than this binary supports", state.Version))
	}
	state.Version = stateVersion
	if state.Workspace == "" {
		state.Workspace = m.workspace
	}
	return state, nil
}

func (m *Manager) saveState(ctx context.Context, state stateFile) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	state.Version = stateVersion
	state.Workspace = m.workspace
	state.UpdatedAt = m.clock().UTC()
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return model.WrapError(model.CodeInternal, "checkpoint.state.write", err)
	}
	data = append(data, '\n')
	return writeStateFileAtomic(m.statePath(), data)
}

// saveStateWithPrune persists state, then deletes refs for checkpoints removed
// to satisfy the count and size quotas. State is always written before refs are
// deleted so a crash never leaves the index pointing at missing objects.
func (m *Manager) saveStateWithPrune(ctx context.Context, state *stateFile) error {
	saved := false
	for attempt := 0; attempt < 4; attempt++ {
		removed, err := m.selectPrune(ctx, state)
		if err != nil {
			if saved {
				// The checkpoint has already been recorded; a failed size
				// measurement must not make the caller delete its ref.
				m.warn("prune checkpoint repository", err)
				return nil
			}
			return err
		}
		if err := m.saveState(ctx, *state); err != nil {
			return err
		}
		saved = true
		if len(removed) == 0 {
			return nil
		}
		for _, snapshot := range removed {
			if err := m.git.deleteRef(ctx, snapshot.Commit); err != nil {
				m.warn("delete checkpoint ref", err)
			}
		}
		if err := m.git.gc(ctx); err != nil {
			m.warn("garbage collect checkpoint repository", err)
		}
	}
	if size, err := m.git.countObjects(ctx); err == nil && size > m.maxRepoBytes {
		m.warn("checkpoint repository remains above max_repo_bytes", nil)
	}
	return nil
}

// selectPrune removes the oldest closed checkpoints from state. It never
// removes open checkpoints; when an open checkpoint is the only thing left the
// size limit is treated as a warning rather than an error.
func (m *Manager) selectPrune(ctx context.Context, state *stateFile) ([]Snapshot, error) {
	var removed []Snapshot
	for len(state.Snapshots) > m.maxCheckpoints {
		index := oldestClosed(state.Snapshots)
		if index < 0 {
			break
		}
		removed = append(removed, m.removeSnapshot(state, index))
	}
	if len(removed) > 0 {
		return removed, nil
	}
	size, err := m.git.countObjects(ctx)
	if err != nil {
		return nil, err
	}
	if size <= m.maxRepoBytes {
		return nil, nil
	}
	closed := 0
	for _, snapshot := range state.Snapshots {
		if !snapshot.Open {
			closed++
		}
	}
	if closed == 0 {
		m.warn("checkpoint repository exceeds max_repo_bytes", nil)
		return nil, nil
	}
	batch := closed / 2
	if batch < 1 {
		batch = 1
	}
	// Keep the newest closed checkpoint unless it is the only option.
	if closed > 1 && batch > closed-1 {
		batch = closed - 1
	}
	for count := 0; count < batch; count++ {
		index := oldestClosed(state.Snapshots)
		if index < 0 {
			break
		}
		removed = append(removed, m.removeSnapshot(state, index))
	}
	return removed, nil
}

// removeSnapshot deletes one record from state and remembers that the session
// lost history, so a later session rollback fails closed instead of restoring
// a partial view.
func (m *Manager) removeSnapshot(state *stateFile, index int) Snapshot {
	snapshot := state.Snapshots[index]
	state.Snapshots = append(state.Snapshots[:index], state.Snapshots[index+1:]...)
	if snapshot.SessionID != "" {
		if state.PrunedSessions == nil {
			state.PrunedSessions = make(map[string]bool)
		}
		state.PrunedSessions[snapshot.SessionID] = true
	}
	return snapshot
}

func oldestClosed(snapshots []Snapshot) int {
	for index := range snapshots {
		if !snapshots[index].Open {
			return index
		}
	}
	return -1
}

func writeStateFileAtomic(path string, data []byte) (err error) {
	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, ".shelton-checkpoint-*")
	if err != nil {
		return model.WrapError(model.CodeStore, "checkpoint.state.write", err)
	}
	tempName := temp.Name()
	closed := false
	defer func() {
		if !closed {
			_ = temp.Close()
		}
		if err != nil {
			_ = os.Remove(tempName)
		}
	}()
	if _, err = temp.Write(data); err != nil {
		return model.WrapError(model.CodeStore, "checkpoint.state.write", err)
	}
	if err = temp.Chmod(0o600); err != nil {
		return model.WrapError(model.CodeStore, "checkpoint.state.write", err)
	}
	if err = temp.Sync(); err != nil {
		return model.WrapError(model.CodeStore, "checkpoint.state.write", err)
	}
	closeErr := temp.Close()
	closed = true
	if closeErr != nil {
		return model.WrapError(model.CodeStore, "checkpoint.state.write", closeErr)
	}
	if err = os.Rename(tempName, path); err != nil {
		return model.WrapError(model.CodeStore, "checkpoint.state.write", err)
	}
	return nil
}

func (m *Manager) appendAudit(ctx context.Context, event AuditEvent) error {
	if err := ctxErr(ctx); err != nil {
		return err
	}
	if event.Time.IsZero() {
		event.Time = m.clock().UTC()
	} else {
		event.Time = event.Time.UTC()
	}
	event.Detail = trimRunes(cleanLine(event.Detail), maxReasonRunes)
	data, err := json.Marshal(event)
	if err != nil {
		return model.WrapError(model.CodeInternal, "checkpoint.audit", err)
	}
	data = append(data, '\n')
	return m.withLock(ctx, func() error {
		file, err := os.OpenFile(m.auditPath(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return model.WrapError(model.CodeStore, "checkpoint.audit", err)
		}
		defer file.Close()
		if _, err := file.Write(data); err != nil {
			return model.WrapError(model.CodeStore, "checkpoint.audit", err)
		}
		return nil
	})
}

func (m *Manager) readAudit(ctx context.Context, limit int) ([]AuditEvent, error) {
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > MaxListLimit {
		limit = MaxListLimit
	}
	file, err := os.Open(m.auditPath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, model.WrapError(model.CodeStore, "checkpoint.audit", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, model.WrapError(model.CodeStore, "checkpoint.audit", err)
	}
	offset := int64(0)
	if info.Size() > maxAuditBytes {
		offset = info.Size() - maxAuditBytes
	}
	if _, err := file.Seek(offset, 0); err != nil {
		return nil, model.WrapError(model.CodeStore, "checkpoint.audit", err)
	}
	events := make([]AuditEvent, 0, limit)
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
	first := offset > 0
	for scanner.Scan() {
		line := scanner.Bytes()
		if first {
			first = false
			if offset > 0 {
				// The first line may be a partial record after seeking.
				continue
			}
		}
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var event AuditEvent
		if err := json.Unmarshal(line, &event); err != nil {
			continue
		}
		events = append(events, event)
		if len(events) > limit {
			events = events[1:]
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, model.WrapError(model.CodeStore, "checkpoint.audit", err)
	}
	return events, nil
}

func shortHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:8])
}

func (m *Manager) warn(message string, err error) {
	if m == nil || m.logger == nil {
		return
	}
	if err != nil {
		m.logger.Warn(message, "error", err.Error())
		return
	}
	m.logger.Warn(message)
}
