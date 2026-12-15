package backup

import (
	"encoding/json"
	"os"
	"strconv"
	"time"

	"shelton/internal/model"
)

// profileLock is the exclusive per-profile runtime lock described in
// design.md §18.5. The underlying file handle is what makes the lock
// process-scoped: closing it (including on process exit) releases the lock.
type ProfileLock struct {
	file *os.File
	path string
}

type LockInfo struct {
	PID       int    `json:"pid"`
	StartedAt string `json:"started_at"`
	Version   string `json:"version,omitempty"`
}

// Path reports the lock file path (used by diagnostics and tests).
func (l *ProfileLock) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

// Close releases the runtime lock. Closing the descriptor releases an flock on
// Unix and the exclusive handle on Windows, so no platform-specific unlock is
// required.
func (l *ProfileLock) Close() error {
	if l == nil || l.file == nil {
		return nil
	}
	err := l.file.Close()
	l.file = nil
	if err != nil {
		return model.WrapErrorf(model.CodeInternal, "app.lock", err, "release %s", l.path)
	}
	return nil
}

// writeLockInfo records the holder so a competing process can report who owns
// the profile. A failed write does not invalidate the lock itself.
func (l *ProfileLock) writeLockInfo(version string) error {
	data, err := json.Marshal(LockInfo{
		PID:       os.Getpid(),
		StartedAt: time.Now().UTC().Format(time.RFC3339),
		Version:   version,
	})
	if err != nil {
		return model.WrapError(model.CodeInternal, "app.lock", err)
	}
	data = append(data, '\n')

	if err := l.file.Truncate(0); err != nil {
		return model.WrapErrorf(model.CodeInternal, "app.lock", err, "truncate %s", l.path)
	}
	if _, err := l.file.WriteAt(data, 0); err != nil {
		return model.WrapErrorf(model.CodeInternal, "app.lock", err, "write %s", l.path)
	}
	if err := l.file.Sync(); err != nil {
		return model.WrapErrorf(model.CodeInternal, "app.lock", err, "sync %s", l.path)
	}
	return nil
}

// lockConflictError reports a lock held by another process, including its PID
// and build version when the existing lock file is readable.
func lockConflictError(path string) error {
	message := "profile is already served by another Shelton process; " +
		"use `shelton attach` to connect to it or stop it before starting another runtime"
	data, err := os.ReadFile(path)
	if err == nil {
		var info LockInfo
		if json.Unmarshal(data, &info) == nil && info.PID > 0 {
			message = "profile is already served by pid " + strconv.Itoa(info.PID)
			if info.StartedAt != "" {
				message += " (started " + info.StartedAt
				if info.Version != "" {
					message += ", version " + info.Version
				}
				message += ")"
			}
			message += "; use `shelton attach` to connect to it or stop that process"
		}
	}
	return model.NewError(model.CodeConflict, "app.lock", message)
}

func lockError(op, path string, err error) error {
	return model.WrapErrorf(model.CodeInternal, op, err, "%s", path)
}
