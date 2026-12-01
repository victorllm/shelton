package hub

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"shelton/internal/skill"
)

const (
	lockVersion  = 1
	maxLockBytes = 4 << 20
)

// LockedFile is one file recorded for an installed skill.
type LockedFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// ScannerRecord records which scanner produced a clean verdict.
type ScannerRecord struct {
	Version  string   `json:"version"`
	Clean    bool     `json:"clean"`
	Findings []string `json:"findings,omitempty"`
}

// LockedSkill is the reproducible record of one installed skill.
type LockedSkill struct {
	Name        string        `json:"name"`
	Path        string        `json:"path"`
	Source      string        `json:"source"`
	Kind        string        `json:"kind"`
	SHA256      string        `json:"sha256"`
	Files       []LockedFile  `json:"files"`
	Scanner     ScannerRecord `json:"scanner"`
	InstalledAt string        `json:"installed_at"`
}

// LockFile is the content of skills/.hub/lock.json. InstalledAt and UpdatedAt
// are metadata; the tree hash covers only file paths and contents.
type LockFile struct {
	Version   int           `json:"version"`
	UpdatedAt string        `json:"updated_at"`
	Skills    []LockedSkill `json:"skills"`
}

// VerifyResult reports whether one locked skill still matches its record.
type VerifyResult struct {
	Name     string   `json:"name"`
	Path     string   `json:"path"`
	OK       bool     `json:"ok"`
	Expected string   `json:"expected"`
	Actual   string   `json:"actual,omitempty"`
	Missing  []string `json:"missing,omitempty"`
	Extra    []string `json:"extra,omitempty"`
	Modified []string `json:"modified,omitempty"`
}

// LockPath returns the path of lock.json.
func (i *Installer) LockPath() string { return i.lockPath }

// AuditPath returns the path of the append-only hub audit log.
func (i *Installer) AuditPath() string { return i.auditPath }

// Lock reads and validates lock.json. The zero-value layout is returned when
// the file does not exist yet.
func (i *Installer) Lock(ctx context.Context) (LockFile, error) {
	if ctx == nil {
		return LockFile{}, &Error{Code: CodeInvalidInput, Message: "context is nil"}
	}
	release, err := acquireFileLock(ctx, i.lockPath+".lock")
	if err != nil {
		return LockFile{}, err
	}
	defer release()
	return i.readLock()
}

func (i *Installer) readLock() (LockFile, error) {
	data, err := os.ReadFile(i.lockPath)
	if err != nil {
		if os.IsNotExist(err) {
			return LockFile{Version: lockVersion, Skills: []LockedSkill{}}, nil
		}
		return LockFile{}, &Error{Code: skill.CodeIO, Message: "read lock file", Err: err}
	}
	if len(data) > maxLockBytes {
		return LockFile{}, &Error{Code: skill.CodeLimitExceeded, Message: "lock file is too large"}
	}
	var lock LockFile
	if err := json.Unmarshal(data, &lock); err != nil {
		return LockFile{}, &Error{Code: skill.CodeInvalidContent, Message: "lock file is not valid JSON", Err: err}
	}
	if lock.Version != lockVersion {
		return LockFile{}, &Error{
			Code:    skill.CodeInvalidContent,
			Message: fmt.Sprintf("lock file version %d is not supported", lock.Version),
		}
	}
	seenName := make(map[string]bool, len(lock.Skills))
	seenPath := make(map[string]bool, len(lock.Skills))
	for _, entry := range lock.Skills {
		if entry.Name == "" || entry.Path == "" || seenName[entry.Name] || seenPath[entry.Path] {
			return LockFile{}, &Error{Code: skill.CodeInvalidContent, Message: "lock file has invalid or duplicate entries"}
		}
		if !validRelativeParts(strings.Split(entry.Path, "/")) {
			return LockFile{}, &Error{Code: skill.CodeInvalidContent, Message: "lock file has an invalid skill path"}
		}
		seenName[entry.Name] = true
		seenPath[entry.Path] = true
	}
	sort.Slice(lock.Skills, func(a, b int) bool { return lock.Skills[a].Path < lock.Skills[b].Path })
	return lock, nil
}

func (i *Installer) updateLock(ctx context.Context, entry lockEntry) error {
	release, err := acquireFileLock(ctx, i.lockPath+".lock")
	if err != nil {
		return err
	}
	defer release()
	lock, err := i.readLock()
	if err != nil {
		return err
	}
	kept := make([]LockedSkill, 0, len(lock.Skills)+1)
	for _, existing := range lock.Skills {
		if existing.Name == entry.Name || existing.Path == entry.Path {
			continue
		}
		kept = append(kept, existing)
	}
	locked := LockedSkill{
		Name:        entry.Name,
		Path:        entry.Path,
		Source:      entry.Source,
		Kind:        entry.Kind,
		SHA256:      entry.SHA256,
		Files:       make([]LockedFile, 0, len(entry.Files)),
		Scanner:     ScannerRecord{Version: entry.Scanner.Version, Clean: entry.Scanner.Clean, Findings: entry.Scanner.Findings},
		InstalledAt: entry.InstalledAt.UTC().Format("2006-01-02T15:04:05Z"),
	}
	for _, file := range entry.Files {
		locked.Files = append(locked.Files, LockedFile{Path: file.Path, SHA256: file.SHA256, Size: file.Size})
	}
	kept = append(kept, locked)
	sort.Slice(kept, func(a, b int) bool { return kept[a].Path < kept[b].Path })
	lock.Version = lockVersion
	lock.UpdatedAt = i.now().UTC().Format("2006-01-02T15:04:05Z")
	lock.Skills = kept
	return i.writeLock(lock)
}

func (i *Installer) writeLock(lock LockFile) error {
	data, err := json.MarshalIndent(lock, "", "  ")
	if err != nil {
		return &Error{Code: skill.CodeIO, Message: "encode lock file", Err: err}
	}
	data = append(data, '\n')
	if err := atomicFile(i.lockPath, data); err != nil {
		return &Error{Code: skill.CodeIO, Message: "write lock file", Err: err}
	}
	return nil
}

// Verify recomputes every locked tree hash and compares the installed file set
// with the lock. It does not modify anything.
func (i *Installer) Verify(ctx context.Context) ([]VerifyResult, error) {
	lock, err := i.Lock(ctx)
	if err != nil {
		return nil, err
	}
	results := make([]VerifyResult, 0, len(lock.Skills))
	for _, entry := range lock.Skills {
		if err := ctx.Err(); err != nil {
			return nil, &Error{Code: CodeCanceled, Message: "verify canceled", Err: err}
		}
		result := VerifyResult{Name: entry.Name, Path: entry.Path, Expected: entry.SHA256}
		root := filepath.Join(i.skillsDir, filepath.FromSlash(entry.Path))
		if !within(i.skillsDir, root) {
			result.Missing = []string{"invalid path"}
			results = append(results, result)
			continue
		}
		locked := make(map[string]LockedFile, len(entry.Files))
		for _, file := range entry.Files {
			locked[file.Path] = file
		}
		actualFiles := make([]lockedFile, 0, len(entry.Files))
		seen := make(map[string]bool, len(entry.Files))
		for _, file := range entry.Files {
			data, err := readInstalledFile(root, file.Path)
			if err != nil {
				result.Missing = append(result.Missing, file.Path)
				continue
			}
			seen[file.Path] = true
			hash := sha256.Sum256(data)
			actual := hex.EncodeToString(hash[:])
			if actual != file.SHA256 || int64(len(data)) != file.Size {
				result.Modified = append(result.Modified, file.Path)
			}
			actualFiles = append(actualFiles, lockedFile{Path: file.Path, SHA256: actual, Size: int64(len(data))})
		}
		collectExtraFiles(root, locked, seen, &result)
		sort.Slice(actualFiles, func(a, b int) bool { return actualFiles[a].Path < actualFiles[b].Path })
		result.Actual = treeHash(actualFiles)
		result.OK = len(result.Missing) == 0 && len(result.Extra) == 0 &&
			len(result.Modified) == 0 && result.Actual == entry.SHA256
		results = append(results, result)
	}
	return results, nil
}

func collectExtraFiles(root string, locked map[string]LockedFile, seen map[string]bool, result *VerifyResult) {
	walkErr := filepath.WalkDir(root, func(current string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 || !entry.Type().IsRegular() {
			return nil
		}
		relative, err := filepath.Rel(root, current)
		if err != nil {
			return err
		}
		relative = filepath.ToSlash(relative)
		if seen[relative] {
			return nil
		}
		if _, ok := locked[relative]; !ok {
			result.Extra = append(result.Extra, relative)
			return nil
		}
		// A locked file that could not be read is already reported as missing;
		// this branch only runs for unreadable-but-present duplicates.
		return nil
	})
	if walkErr != nil {
		result.Extra = append(result.Extra, "unreadable directory")
	}
	sort.Strings(result.Extra)
}

func readInstalledFile(root, relative string) ([]byte, error) {
	if !validRelativeParts(strings.Split(relative, "/")) {
		return nil, &Error{Code: skill.CodeInvalidPath, Message: "locked file path is invalid"}
	}
	current := root
	for _, part := range strings.Split(relative, "/") {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, &Error{Code: skill.CodeInvalidPath, Message: "installed file path contains a symlink"}
		}
	}
	target := filepath.Join(root, filepath.FromSlash(relative))
	info, err := os.Lstat(target)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, &Error{Code: skill.CodeInvalidPath, Message: "installed file is not a regular file"}
	}
	if info.Size() > maxSupportFileSize {
		return nil, &Error{Code: skill.CodeLimitExceeded, Message: "installed file is too large"}
	}
	return os.ReadFile(target)
}

// atomicFile writes data to path with 0600 permissions via a temporary file in
// the same directory.
func atomicFile(path string, data []byte) (err error) {
	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, ".shelton-hub-*")
	if err != nil {
		return err
	}
	name := temp.Name()
	closed := false
	defer func() {
		if !closed {
			_ = temp.Close()
		}
		_ = os.Remove(name)
	}()
	if _, err = temp.Write(data); err != nil {
		return err
	}
	if err = temp.Chmod(0o600); err != nil {
		return err
	}
	if err = temp.Sync(); err != nil {
		return err
	}
	if err = temp.Close(); err != nil {
		closed = true
		return err
	}
	closed = true
	return os.Rename(name, path)
}
