package localplane

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"shelton/internal/approval"
	"shelton/internal/config"
	"shelton/internal/model"
)

const (
	AlwaysGrantFileVersion = 1
	MaxAlwaysGrants        = 1024
)

type AlwaysGrantFile struct {
	Version int                    `json:"version"`
	Grants  []approval.AlwaysGrant `json:"grants"`
}

// FileAlwaysGrantStore stores only hashes and expiry timestamps. Raw commands
// never enter the file.
type FileAlwaysGrantStore struct {
	path string
	mu   sync.Mutex
}

func NewFileAlwaysGrantStore(runDir string) *FileAlwaysGrantStore {
	return &FileAlwaysGrantStore{path: filepath.Join(runDir, "approval-always-grants.json")}
}

func AlwaysGrantStoreFor(cfg *config.Config, runDir string) approval.AlwaysGrantStore {
	if cfg == nil || !cfg.Approvals.PersistAlways {
		return nil
	}
	return NewFileAlwaysGrantStore(runDir)
}

// RevokeOptions configures one persisted shell always-grant revocation.
type RevokeOptions struct {
	Home, Profile, ConfigFile string
}

// RevokeAlwaysGrantCLI removes one persisted shell always grant. It is only
// meaningful when approvals.persist_always is enabled.
func RevokeAlwaysGrantCLI(ctx context.Context, options RevokeOptions, command string) error {
	command = strings.TrimSpace(command)
	if command == "" {
		return model.NewError(model.CodeInvalidInput, "app.always_grants", "command is empty")
	}
	res, err := config.Load(config.Options{
		Home: options.Home, Profile: options.Profile, ConfigFile: options.ConfigFile,
	})
	if err != nil {
		return err
	}
	if !res.Config.Approvals.PersistAlways {
		return model.NewError(model.CodeInvalidInput, "app.always_grants",
			"approvals.persist_always is disabled")
	}
	return NewFileAlwaysGrantStore(res.Paths.RunDir()).Revoke(ctx, approval.GrantHash(command))
}

func AlwaysGrantTTL(cfg *config.Config) time.Duration {
	if cfg == nil || cfg.Approvals.AlwaysGrantTTLHours <= 0 {
		return 24 * time.Hour
	}
	return time.Duration(cfg.Approvals.AlwaysGrantTTLHours) * time.Hour
}

func (s *FileAlwaysGrantStore) Load(ctx context.Context) ([]approval.AlwaysGrant, error) {
	if ctx == nil {
		return nil, model.NewError(model.CodeInvalidInput, "app.always_grants", "context is nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, model.WrapError(model.CodeCanceled, "app.always_grants", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	file, err := s.readLocked()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	out := make([]approval.AlwaysGrant, 0, len(file.Grants))
	for _, grant := range file.Grants {
		if grant.Hash != "" && grant.ExpiresAt.After(now) {
			out = append(out, grant)
		}
	}
	return out, nil
}

func (s *FileAlwaysGrantStore) Add(ctx context.Context, grant approval.AlwaysGrant) error {
	if ctx == nil {
		return model.NewError(model.CodeInvalidInput, "app.always_grants", "context is nil")
	}
	if err := ctx.Err(); err != nil {
		return model.WrapError(model.CodeCanceled, "app.always_grants", err)
	}
	if grant.Hash == "" || !grant.ExpiresAt.After(time.Now().UTC()) {
		return model.NewError(model.CodeInvalidInput, "app.always_grants", "grant is empty or expired")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	file, err := s.readLocked()
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	kept := file.Grants[:0]
	for _, existing := range file.Grants {
		if existing.ExpiresAt.After(now) && existing.Hash != grant.Hash {
			kept = append(kept, existing)
		}
	}
	file.Grants = append(kept, grant)
	if len(file.Grants) > MaxAlwaysGrants {
		file.Grants = append([]approval.AlwaysGrant(nil), file.Grants[len(file.Grants)-MaxAlwaysGrants:]...)
	}
	return s.writeLocked(file)
}

func (s *FileAlwaysGrantStore) Revoke(ctx context.Context, hash string) error {
	if ctx == nil {
		return model.NewError(model.CodeInvalidInput, "app.always_grants", "context is nil")
	}
	if err := ctx.Err(); err != nil {
		return model.WrapError(model.CodeCanceled, "app.always_grants", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	file, err := s.readLocked()
	if err != nil {
		return err
	}
	kept := file.Grants[:0]
	for _, grant := range file.Grants {
		if grant.Hash != hash {
			kept = append(kept, grant)
		}
	}
	file.Grants = kept
	return s.writeLocked(file)
}

func (s *FileAlwaysGrantStore) readLocked() (AlwaysGrantFile, error) {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return AlwaysGrantFile{Version: AlwaysGrantFileVersion}, nil
		}
		return AlwaysGrantFile{}, model.WrapError(model.CodeStore, "app.always_grants", err)
	}
	var file AlwaysGrantFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return AlwaysGrantFile{}, model.WrapError(model.CodeStore, "app.always_grants", err)
	}
	if file.Version != AlwaysGrantFileVersion {
		return AlwaysGrantFile{}, model.NewError(model.CodeStore, "app.always_grants",
			"unsupported always grant file version")
	}
	return file, nil
}

func (s *FileAlwaysGrantStore) writeLocked(file AlwaysGrantFile) error {
	encoded, err := json.Marshal(file)
	if err != nil {
		return model.WrapError(model.CodeInternal, "app.always_grants", err)
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return model.WrapError(model.CodeStore, "app.always_grants", err)
	}
	temp, err := os.CreateTemp(dir, ".always-grants-*")
	if err != nil {
		return model.WrapError(model.CodeStore, "app.always_grants", err)
	}
	tempPath := temp.Name()
	defer func() { _ = os.Remove(tempPath) }()
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return model.WrapError(model.CodeStore, "app.always_grants", err)
	}
	if _, err := temp.Write(append(encoded, '\n')); err != nil {
		_ = temp.Close()
		return model.WrapError(model.CodeStore, "app.always_grants", err)
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return model.WrapError(model.CodeStore, "app.always_grants", err)
	}
	if err := temp.Close(); err != nil {
		return model.WrapError(model.CodeStore, "app.always_grants", err)
	}
	if err := os.Rename(tempPath, s.path); err != nil {
		return model.WrapError(model.CodeStore, "app.always_grants", err)
	}
	return nil
}
