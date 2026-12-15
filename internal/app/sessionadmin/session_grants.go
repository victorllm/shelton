package sessionadmin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"

	"shelton/internal/approval"
	"shelton/internal/model"
)

const (
	sessionGrantFileVersion = 1
	maxSessionGrants        = 4096
)

type sessionGrantFile struct {
	Version int                     `json:"version"`
	Grants  []approval.SessionGrant `json:"grants"`
}

// fileSessionGrantStore stores only session IDs and opaque grant hashes. The
// file lives under run/ and is excluded from backups.
type FileSessionGrantStore struct {
	path string
	mu   sync.Mutex
}

func NewFileSessionGrantStore(runDir string) *FileSessionGrantStore {
	return &FileSessionGrantStore{path: filepath.Join(runDir, "approval-session-grants.json")}
}

func (s *FileSessionGrantStore) Load(ctx context.Context) ([]approval.SessionGrant, error) {
	if ctx == nil {
		return nil, model.NewError(model.CodeInvalidInput, "app.session_grants", "context is nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, model.WrapError(model.CodeCanceled, "app.session_grants", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	file, err := s.readLocked()
	if err != nil {
		return nil, err
	}
	return file.Grants, nil
}

func (s *FileSessionGrantStore) Add(ctx context.Context, grant approval.SessionGrant) error {
	if ctx == nil {
		return model.NewError(model.CodeInvalidInput, "app.session_grants", "context is nil")
	}
	if err := ctx.Err(); err != nil {
		return model.WrapError(model.CodeCanceled, "app.session_grants", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	file, err := s.readLocked()
	if err != nil {
		return err
	}
	for _, existing := range file.Grants {
		if existing.SessionID == grant.SessionID && existing.GrantHash == grant.GrantHash {
			return nil
		}
	}
	file.Grants = append(file.Grants, grant)
	if len(file.Grants) > maxSessionGrants {
		file.Grants = append([]approval.SessionGrant(nil), file.Grants[len(file.Grants)-maxSessionGrants:]...)
	}
	encoded, err := json.Marshal(file)
	if err != nil {
		return model.WrapError(model.CodeInternal, "app.session_grants", err)
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return model.WrapError(model.CodeStore, "app.session_grants", err)
	}
	temp, err := os.CreateTemp(dir, ".session-grants-*")
	if err != nil {
		return model.WrapError(model.CodeStore, "app.session_grants", err)
	}
	tempPath := temp.Name()
	defer func() { _ = os.Remove(tempPath) }()
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return model.WrapError(model.CodeStore, "app.session_grants", err)
	}
	if _, err := temp.Write(append(encoded, '\n')); err != nil {
		_ = temp.Close()
		return model.WrapError(model.CodeStore, "app.session_grants", err)
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return model.WrapError(model.CodeStore, "app.session_grants", err)
	}
	if err := temp.Close(); err != nil {
		return model.WrapError(model.CodeStore, "app.session_grants", err)
	}
	if err := os.Rename(tempPath, s.path); err != nil {
		return model.WrapError(model.CodeStore, "app.session_grants", err)
	}
	return nil
}

func (s *FileSessionGrantStore) readLocked() (sessionGrantFile, error) {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return sessionGrantFile{Version: sessionGrantFileVersion}, nil
		}
		return sessionGrantFile{}, model.WrapError(model.CodeStore, "app.session_grants", err)
	}
	var file sessionGrantFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return sessionGrantFile{}, model.WrapError(model.CodeStore, "app.session_grants", err)
	}
	if file.Version != sessionGrantFileVersion {
		return sessionGrantFile{}, model.NewError(model.CodeStore, "app.session_grants",
			"unsupported session grant file version")
	}
	return file, nil
}
