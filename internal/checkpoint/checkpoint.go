// Package checkpoint keeps a shadow git repository of the workspace so file
// writes and terminal commands can be rolled back. The repository lives under
// the profile home and never contains sensitive files such as .env, private
// keys or files larger than the configured limit.
//
// A checkpoint is created before a modifying operation. Begin stores the
// pre-operation tree; Finish records which paths the operation changed (either
// from the caller's hint or by diffing a post-operation tree). Rolling back a
// checkpoint restores exactly those paths to their pre-operation contents.
// Session rollback restores every path touched during a session to the
// session's earliest checkpoint.
package checkpoint

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"shelton/internal/model"
)

const (
	// DefaultMaxFileBytes skips files larger than 8 MiB. Large build artifacts
	// and databases must not make checkpoints expensive.
	DefaultMaxFileBytes int64 = 8 << 20
	// DefaultMaxRepoBytes bounds the shadow repository after pruning. The
	// manager also refuses a single snapshot whose candidate files exceed it.
	DefaultMaxRepoBytes int64 = 512 << 20
	// DefaultMaxCheckpoints bounds metadata and history. Pruning removes the
	// oldest closed checkpoints in batches.
	DefaultMaxCheckpoints = 200
	// MaxListLimit bounds List results.
	MaxListLimit = 500
	// maxWorkspaceFiles bounds one snapshot's candidate file count.
	maxWorkspaceFiles = 50_000
	// maxRestorePaths bounds one rollback invocation.
	maxRestorePaths = 5_000
	// maxPathRunes and maxReasonRunes bound persisted metadata.
	maxPathRunes   = 4_096
	maxReasonRunes = 500
	// maxAuditBytes bounds the tail read by Audit.
	maxAuditBytes = 8 << 20
)

// Meta describes the operation a checkpoint protects. SessionID usually comes
// from approval.SessionFromContext; Tool is the tool name. Reason must not
// contain command text or secrets.
type Meta struct {
	SessionID string
	Tool      string
	Reason    string
}

// Snapshot is one persisted checkpoint. ID is the shadow repository's root
// commit hash. Paths lists the files the protected operation changed and is
// only populated by Finish.
type Snapshot struct {
	ID        string    `json:"id"`
	Commit    string    `json:"commit"`
	Tree      string    `json:"tree"`
	CreatedAt time.Time `json:"created_at"`
	SessionID string    `json:"session_id,omitempty"`
	Tool      string    `json:"tool,omitempty"`
	Reason    string    `json:"reason,omitempty"`
	FileCount int       `json:"file_count"`
	Paths     []string  `json:"paths,omitempty"`
	Open      bool      `json:"open,omitempty"`
}

// Handle identifies an open checkpoint. Call Finish or Abort exactly once.
type Handle struct {
	snapshot Snapshot
	finished bool
	// skipped names files omitted from the pre-operation tree because they
	// exceed the per-file limit. Their pre-operation contents are unavailable,
	// so they must not be recorded as rollback targets.
	skipped map[string]bool
}

// ID returns the checkpoint ID.
func (h *Handle) ID() string {
	if h == nil {
		return ""
	}
	return h.snapshot.ID
}

// RestoreResult reports a rollback outcome. Errors lists per-path failures;
// the remaining paths are still attempted.
type RestoreResult struct {
	CheckpointID string   `json:"checkpoint_id,omitempty"`
	SessionID    string   `json:"session_id,omitempty"`
	Restored     []string `json:"restored,omitempty"`
	Deleted      []string `json:"deleted,omitempty"`
	Skipped      []string `json:"skipped,omitempty"`
	Errors       []string `json:"errors,omitempty"`
	Incomplete   bool     `json:"incomplete,omitempty"`
}

// AuditEvent is one JSONL audit record.
type AuditEvent struct {
	Time       time.Time `json:"time"`
	Event      string    `json:"event"`
	SnapshotID string    `json:"snapshot_id,omitempty"`
	SessionID  string    `json:"session_id,omitempty"`
	Tool       string    `json:"tool,omitempty"`
	Paths      int       `json:"paths,omitempty"`
	Detail     string    `json:"detail,omitempty"`
}

// Options configures a Manager. Dir is the profile's checkpoint root; the
// manager derives one isolated repository per canonical workspace below it.
type Options struct {
	Dir       string
	Workspace string
	// GitPath is the git executable. Empty uses "git" from PATH.
	GitPath string
	// MaxFileBytes, MaxRepoBytes and MaxCheckpoints override the defaults.
	MaxFileBytes   int64
	MaxRepoBytes   int64
	MaxCheckpoints int
	// Exclude adds workspace-relative glob patterns to the built-in
	// exclusions. A directory pattern may end in "/".
	Exclude []string
	Logger  *slog.Logger
	Clock   func() time.Time
}

// Manager serializes shadow-repository mutations for one workspace. It is safe
// for concurrent use; cross-process access is serialized with a file lock
// around state updates and pruning.
type Manager struct {
	dir            string
	workspace      string
	repoDir        string
	git            *gitRunner
	guard          *workspaceGuard
	maxFileBytes   int64
	maxRepoBytes   int64
	maxCheckpoints int
	excludes       []string
	logger         *slog.Logger
	now            func() time.Time
}

// New creates a Manager for workspace. It validates the workspace and
// prepares the private state directory; git is initialized lazily on the first
// snapshot so a disabled/never-used checkpoint feature costs nothing.
func New(options Options) (*Manager, error) {
	workspace := strings.TrimSpace(options.Workspace)
	if workspace == "" {
		return nil, model.NewError(model.CodeInvalidInput, "checkpoint.new", "workspace is empty")
	}
	absolute, err := filepath.Abs(workspace)
	if err != nil {
		return nil, model.WrapErrorf(model.CodeInvalidInput, "checkpoint.new", err, "resolve workspace %q", workspace)
	}
	guard, err := newWorkspaceGuard(absolute)
	if err != nil {
		return nil, err
	}
	dir := strings.TrimSpace(options.Dir)
	if dir == "" {
		return nil, model.NewError(model.CodeInvalidInput, "checkpoint.new", "checkpoint directory is empty")
	}
	stateDir := filepath.Join(dir, WorkspaceKey(guard.root))
	if err := ensurePrivateDir(stateDir); err != nil {
		return nil, err
	}
	maxFileBytes := options.MaxFileBytes
	if maxFileBytes <= 0 {
		maxFileBytes = DefaultMaxFileBytes
	}
	maxRepoBytes := options.MaxRepoBytes
	if maxRepoBytes <= 0 {
		maxRepoBytes = DefaultMaxRepoBytes
	}
	maxCheckpoints := options.MaxCheckpoints
	if maxCheckpoints <= 0 {
		maxCheckpoints = DefaultMaxCheckpoints
	}
	if maxCheckpoints > MaxListLimit {
		maxCheckpoints = MaxListLimit
	}
	excludes, err := normalizeExcludes(options.Exclude)
	if err != nil {
		return nil, err
	}
	manager := &Manager{
		dir:            stateDir,
		workspace:      guard.root,
		repoDir:        filepath.Join(stateDir, "repo.git"),
		guard:          guard,
		maxFileBytes:   maxFileBytes,
		maxRepoBytes:   maxRepoBytes,
		maxCheckpoints: maxCheckpoints,
		excludes:       excludes,
		logger:         options.Logger,
		now:            options.Clock,
	}
	manager.git = newGitRunner(options.GitPath, manager.repoDir, manager.workspace, stateDir)
	return manager, nil
}

// Workspace returns the canonical workspace root.
func (m *Manager) Workspace() string { return m.workspace }

// Dir returns the per-workspace state directory.
func (m *Manager) Dir() string { return m.dir }

// WorkspaceKey returns the stable directory name used for a workspace. It
// resolves the workspace when possible so equivalent paths share a repository.
func WorkspaceKey(workspace string) string {
	canonical := filepath.Clean(workspace)
	if absolute, err := filepath.Abs(canonical); err == nil {
		canonical = absolute
	}
	if resolved, err := filepath.EvalSymlinks(canonical); err == nil {
		canonical = resolved
	}
	return shortHash([]byte(filepath.Clean(canonical)))
}

// Begin snapshots the current workspace and returns an open checkpoint. The
// snapshot must succeed before the caller performs the protected operation.
func (m *Manager) Begin(ctx context.Context, meta Meta) (*Handle, error) {
	if m == nil {
		return nil, model.NewError(model.CodeUnavailable, "checkpoint.begin", "checkpoint manager is not configured")
	}
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	now := m.clock()
	meta.SessionID = strings.TrimSpace(meta.SessionID)
	meta.Tool = trimRunes(strings.TrimSpace(meta.Tool), 100)
	meta.Reason = trimRunes(cleanLine(meta.Reason), maxReasonRunes)
	var snapshot Snapshot
	var skipped map[string]bool
	err := m.withLock(ctx, func() error {
		if err := m.git.ensureRepo(ctx); err != nil {
			return err
		}
		files, omitted, err := m.scanWorkspace(ctx)
		if err != nil {
			return err
		}
		skipped = omitted
		tree, commit, err := m.git.snapshot(ctx, files)
		if err != nil {
			return err
		}
		if err := m.git.addRef(ctx, commit); err != nil {
			return err
		}
		snapshot = Snapshot{
			ID:        commit,
			Commit:    commit,
			Tree:      tree,
			CreatedAt: now.UTC(),
			SessionID: meta.SessionID,
			Tool:      meta.Tool,
			Reason:    meta.Reason,
			FileCount: len(files),
			Open:      true,
		}
		state, err := m.loadState()
		if err != nil {
			_ = m.git.deleteRef(ctx, commit)
			return err
		}
		state.Snapshots = append(state.Snapshots, snapshot)
		if err := m.saveStateWithPrune(ctx, &state); err != nil {
			_ = m.git.deleteRef(ctx, commit)
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	m.audit(ctx, AuditEvent{
		Event:      eventCreated,
		SnapshotID: snapshot.ID,
		SessionID:  snapshot.SessionID,
		Tool:       snapshot.Tool,
		Detail:     fmt.Sprintf("files=%d", snapshot.FileCount),
	})
	return &Handle{snapshot: snapshot, skipped: skipped}, nil
}

// Finish closes a checkpoint. When knownPaths is non-nil the caller already
// knows what it modified (file tools); otherwise a post-operation tree is
// built and diffed against the checkpoint to discover terminal changes.
func (m *Manager) Finish(ctx context.Context, handle *Handle, knownPaths []string) error {
	if m == nil || handle == nil {
		return model.NewError(model.CodeInvalidInput, "checkpoint.finish", "checkpoint handle is nil")
	}
	if handle.finished {
		return model.NewError(model.CodeConflict, "checkpoint.finish", "checkpoint handle is already closed")
	}
	id := handle.snapshot.ID
	var changed []string
	var updated Snapshot
	err := m.withLock(ctx, func() error {
		if knownPaths != nil {
			changed = m.filterPaths(knownPaths)
			if len(handle.skipped) > 0 {
				kept := changed[:0]
				for _, relative := range changed {
					if !handle.skipped[relative] {
						kept = append(kept, relative)
					}
				}
				changed = kept
			}
		} else {
			files, _, err := m.scanWorkspace(ctx)
			if err != nil {
				return err
			}
			postTree, err := m.git.writeTree(ctx, files)
			if err != nil {
				return err
			}
			changed, err = m.git.diffTrees(ctx, handle.snapshot.Tree, postTree)
			if err != nil {
				return err
			}
			changed = m.filterPaths(changed)
		}
		state, err := m.loadState()
		if err != nil {
			return err
		}
		index := snapshotIndex(state.Snapshots, id)
		if index < 0 {
			return model.NewError(model.CodeNotFound, "checkpoint.finish",
				fmt.Sprintf("checkpoint %s is no longer retained", id))
		}
		state.Snapshots[index].Paths = changed
		state.Snapshots[index].Open = false
		updated = state.Snapshots[index]
		return m.saveStateWithPrune(ctx, &state)
	})
	if err != nil {
		m.audit(ctx, AuditEvent{Event: eventFailed, SnapshotID: id, Detail: "record paths: " + err.Error()})
		return err
	}
	handle.snapshot = updated
	handle.finished = true
	m.audit(ctx, AuditEvent{
		Event:      eventCompleted,
		SnapshotID: id,
		SessionID:  handle.snapshot.SessionID,
		Tool:       handle.snapshot.Tool,
		Paths:      len(changed),
	})
	return nil
}

// Abort closes a checkpoint that protected an operation which did not modify
// anything or failed before doing so.
func (m *Manager) Abort(ctx context.Context, handle *Handle) error {
	return m.Finish(ctx, handle, []string{})
}

// List returns checkpoints newest first, optionally filtered by session.
func (m *Manager) List(ctx context.Context, sessionID string, limit int) ([]Snapshot, error) {
	if m == nil {
		return nil, model.NewError(model.CodeUnavailable, "checkpoint.list", "checkpoint manager is not configured")
	}
	if err := ctxErr(ctx); err != nil {
		return nil, err
	}
	state, err := m.readState(ctx)
	if err != nil {
		return nil, err
	}
	sessionID = strings.TrimSpace(sessionID)
	if limit <= 0 || limit > MaxListLimit {
		limit = MaxListLimit
	}
	result := make([]Snapshot, 0, limit)
	for index := len(state.Snapshots) - 1; index >= 0; index-- {
		snapshot := state.Snapshots[index]
		if sessionID != "" && snapshot.SessionID != sessionID {
			continue
		}
		result = append(result, snapshot)
		if len(result) >= limit {
			break
		}
	}
	return result, nil
}

// Get resolves an exact checkpoint ID or a unique prefix.
func (m *Manager) Get(ctx context.Context, id string) (Snapshot, error) {
	state, err := m.readState(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	return resolveSnapshot(state.Snapshots, id)
}

// Rollback restores the paths changed by the operation protected by id. When
// paths is non-empty it restricts the rollback to those workspace-relative
// files. It returns a per-path result; a partial failure is reported in
// RestoreResult.Errors and as an error.
func (m *Manager) Rollback(ctx context.Context, id string, paths []string) (RestoreResult, error) {
	if m == nil {
		return RestoreResult{}, model.NewError(model.CodeUnavailable, "checkpoint.rollback", "checkpoint manager is not configured")
	}
	if err := ctxErr(ctx); err != nil {
		return RestoreResult{}, err
	}
	snapshot, err := m.Get(ctx, id)
	if err != nil {
		return RestoreResult{}, err
	}
	selected := paths
	if len(selected) == 0 {
		if snapshot.Open {
			return RestoreResult{}, model.NewError(model.CodeConflict, "checkpoint.rollback",
				fmt.Sprintf("checkpoint %s is incomplete; specify paths explicitly or use the next checkpoint", snapshot.ID))
		}
		selected = snapshot.Paths
	} else {
		selected, err = m.explicitPaths(paths)
		if err != nil {
			return RestoreResult{}, err
		}
	}
	selected = m.filterPaths(selected)
	if len(selected) > maxRestorePaths {
		return RestoreResult{}, model.NewError(model.CodeInvalidInput, "checkpoint.rollback",
			fmt.Sprintf("too many paths to restore (%d; maximum %d)", len(selected), maxRestorePaths))
	}
	result := RestoreResult{CheckpointID: snapshot.ID}
	if len(selected) == 0 {
		return result, nil
	}
	m.restore(ctx, snapshot, selected, &result)
	if len(result.Errors) > 0 {
		m.audit(ctx, AuditEvent{
			Event:      eventRollbackFailed,
			SnapshotID: snapshot.ID,
			SessionID:  snapshot.SessionID,
			Paths:      len(result.Errors),
			Detail:     strings.Join(result.Errors, "; "),
		})
		return result, model.NewError(model.CodeTool, "checkpoint.rollback",
			fmt.Sprintf("restored %d path(s), %d failed", len(result.Restored)+len(result.Deleted), len(result.Errors)))
	}
	m.audit(ctx, AuditEvent{
		Event:      eventRolledBack,
		SnapshotID: snapshot.ID,
		SessionID:  snapshot.SessionID,
		Paths:      len(result.Restored) + len(result.Deleted),
	})
	return result, nil
}

// RollbackSession restores every path touched by sessionID to the session's
// earliest checkpoint. Paths that did not exist at session start are deleted.
func (m *Manager) RollbackSession(ctx context.Context, sessionID string, paths []string) (RestoreResult, error) {
	if m == nil {
		return RestoreResult{}, model.NewError(model.CodeUnavailable, "checkpoint.rollback_session", "checkpoint manager is not configured")
	}
	if err := ctxErr(ctx); err != nil {
		return RestoreResult{}, err
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return RestoreResult{}, model.NewError(model.CodeInvalidInput, "checkpoint.rollback_session", "session id is empty")
	}
	state, err := m.readState(ctx)
	if err != nil {
		return RestoreResult{}, err
	}
	if state.PrunedSessions[sessionID] {
		return RestoreResult{}, model.NewError(model.CodeConflict, "checkpoint.rollback_session",
			fmt.Sprintf("earlier checkpoints for session %s were pruned; use file-level rollback instead", sessionID))
	}
	var sessionSnapshots []Snapshot
	for _, snapshot := range state.Snapshots {
		if snapshot.SessionID == sessionID {
			sessionSnapshots = append(sessionSnapshots, snapshot)
		}
	}
	if len(sessionSnapshots) == 0 {
		return RestoreResult{}, model.NewError(model.CodeNotFound, "checkpoint.rollback_session",
			fmt.Sprintf("no checkpoints for session %s", sessionID))
	}
	earliest := sessionSnapshots[0]
	touched := make(map[string]bool)
	incomplete := false
	for _, snapshot := range sessionSnapshots {
		if snapshot.Open {
			incomplete = true
			continue
		}
		for _, path := range snapshot.Paths {
			touched[path] = true
		}
	}
	selected := make([]string, 0, len(touched))
	for path := range touched {
		selected = append(selected, path)
	}
	if len(paths) > 0 {
		explicit, err := m.explicitPaths(paths)
		if err != nil {
			return RestoreResult{}, err
		}
		filter := make(map[string]bool, len(explicit))
		for _, path := range explicit {
			filter[path] = true
		}
		kept := selected[:0]
		for _, path := range selected {
			if filter[path] {
				kept = append(kept, path)
			}
		}
		selected = kept
	}
	sort.Strings(selected)
	if len(selected) > maxRestorePaths {
		return RestoreResult{}, model.NewError(model.CodeInvalidInput, "checkpoint.rollback_session",
			fmt.Sprintf("too many paths to restore (%d; maximum %d)", len(selected), maxRestorePaths))
	}
	result := RestoreResult{CheckpointID: earliest.ID, SessionID: sessionID, Incomplete: incomplete}
	m.restore(ctx, earliest, selected, &result)
	if len(result.Errors) > 0 {
		m.audit(ctx, AuditEvent{
			Event:      eventRollbackFailed,
			SnapshotID: earliest.ID,
			SessionID:  sessionID,
			Paths:      len(result.Errors),
			Detail:     strings.Join(result.Errors, "; "),
		})
		return result, model.NewError(model.CodeTool, "checkpoint.rollback_session",
			fmt.Sprintf("restored %d path(s), %d failed", len(result.Restored)+len(result.Deleted), len(result.Errors)))
	}
	m.audit(ctx, AuditEvent{
		Event:      eventRolledBack,
		SnapshotID: earliest.ID,
		SessionID:  sessionID,
		Paths:      len(result.Restored) + len(result.Deleted),
		Detail:     "session rollback",
	})
	return result, nil
}

// Audit returns the newest audit events.
func (m *Manager) Audit(ctx context.Context, limit int) ([]AuditEvent, error) {
	if m == nil {
		return nil, model.NewError(model.CodeUnavailable, "checkpoint.audit", "checkpoint manager is not configured")
	}
	return m.readAudit(ctx, limit)
}

func (m *Manager) restore(ctx context.Context, snapshot Snapshot, selected []string, result *RestoreResult) {
	for _, relative := range selected {
		if err := ctxErr(ctx); err != nil {
			result.Errors = append(result.Errors, err.Error())
			return
		}
		entry, err := m.git.lookup(ctx, snapshot.Commit, relative)
		if err != nil {
			result.Errors = append(result.Errors, relative+": "+err.Error())
			continue
		}
		if entry == nil {
			deleted, err := m.deletePath(relative)
			if err != nil {
				result.Errors = append(result.Errors, relative+": "+err.Error())
				continue
			}
			if deleted {
				result.Deleted = append(result.Deleted, relative)
			} else {
				result.Skipped = append(result.Skipped, relative)
			}
			continue
		}
		if err := m.restorePath(ctx, relative, *entry); err != nil {
			result.Errors = append(result.Errors, relative+": "+err.Error())
			continue
		}
		result.Restored = append(result.Restored, relative)
	}
}

// explicitPaths validates user-supplied rollback paths instead of silently
// dropping invalid, excluded or escaping entries.
func (m *Manager) explicitPaths(paths []string) ([]string, error) {
	seen := make(map[string]bool, len(paths))
	result := make([]string, 0, len(paths))
	for _, raw := range paths {
		relative, err := normalizeRelativePath(raw)
		if err != nil {
			return nil, err
		}
		if m.excluded(relative, false) {
			return nil, model.NewError(model.CodeSecurity, "checkpoint.path",
				fmt.Sprintf("refusing to roll back excluded path %q", relative))
		}
		if seen[relative] {
			continue
		}
		seen[relative] = true
		result = append(result, relative)
	}
	return result, nil
}

func (m *Manager) filterPaths(paths []string) []string {
	seen := make(map[string]bool, len(paths))
	result := make([]string, 0, len(paths))
	for _, raw := range paths {
		relative, err := normalizeRelativePath(raw)
		if err != nil {
			continue
		}
		if seen[relative] || m.excluded(relative, false) {
			continue
		}
		seen[relative] = true
		result = append(result, relative)
	}
	return result
}

func (m *Manager) clock() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

func (m *Manager) audit(ctx context.Context, event AuditEvent) {
	if m == nil {
		return
	}
	if event.Time.IsZero() {
		event.Time = m.clock().UTC()
	}
	event.Detail = trimRunes(cleanLine(event.Detail), maxReasonRunes)
	if err := m.appendAudit(ctx, event); err != nil && m.logger != nil {
		m.logger.Warn("write checkpoint audit event",
			slog.String("component", "checkpoint"),
			slog.String("event", event.Event),
			slog.String("error", err.Error()))
	}
}

func snapshotIndex(snapshots []Snapshot, id string) int {
	for index := range snapshots {
		if snapshots[index].ID == id {
			return index
		}
	}
	return -1
}

func resolveSnapshot(snapshots []Snapshot, id string) (Snapshot, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return Snapshot{}, model.NewError(model.CodeInvalidInput, "checkpoint.get", "checkpoint id is empty")
	}
	var matches []Snapshot
	for _, snapshot := range snapshots {
		if snapshot.ID == id {
			return snapshot, nil
		}
		if strings.HasPrefix(snapshot.ID, strings.ToLower(id)) {
			matches = append(matches, snapshot)
		}
	}
	switch len(matches) {
	case 0:
		return Snapshot{}, model.NewError(model.CodeNotFound, "checkpoint.get",
			fmt.Sprintf("checkpoint %q was not found", id))
	case 1:
		return matches[0], nil
	default:
		return Snapshot{}, model.NewError(model.CodeConflict, "checkpoint.get",
			fmt.Sprintf("checkpoint prefix %q is ambiguous", id))
	}
}

func normalizeRelativePath(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsRune(raw, 0) {
		return "", model.NewError(model.CodeInvalidInput, "checkpoint.path", "path is empty or contains NUL")
	}
	slashed := filepath.ToSlash(raw)
	if strings.HasPrefix(slashed, "/") || filepath.IsAbs(raw) || filepath.VolumeName(raw) != "" {
		return "", model.NewError(model.CodeSecurity, "checkpoint.path", "path must be workspace-relative")
	}
	cleaned := path.Clean(slashed)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.ContainsRune(cleaned, 0) {
		return "", model.NewError(model.CodeSecurity, "checkpoint.path", "path escapes the workspace")
	}
	if len([]rune(cleaned)) > maxPathRunes {
		return "", model.NewError(model.CodeInvalidInput, "checkpoint.path", "path is too long")
	}
	return cleaned, nil
}

func normalizeExcludes(patterns []string) ([]string, error) {
	result := make([]string, 0, len(patterns))
	for _, raw := range patterns {
		pattern := strings.TrimSpace(raw)
		if pattern == "" {
			continue
		}
		if strings.ContainsAny(pattern, "\x00\r\n") {
			return nil, model.NewError(model.CodeInvalidInput, "checkpoint.exclude", "exclude pattern contains unsupported characters")
		}
		result = append(result, filepath.ToSlash(pattern))
	}
	return result, nil
}

func ctxErr(ctx context.Context) error {
	if ctx == nil {
		return model.NewError(model.CodeInvalidInput, "checkpoint", "context is nil")
	}
	if err := ctx.Err(); err != nil {
		return model.WrapError(model.CodeCanceled, "checkpoint", err)
	}
	return nil
}

func ensurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return model.WrapError(model.CodeStore, "checkpoint.dir", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return model.WrapError(model.CodeStore, "checkpoint.dir", err)
	}
	return nil
}

func cleanLine(value string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(value, "\r", " ")), " ")
}

func trimRunes(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit])
}
