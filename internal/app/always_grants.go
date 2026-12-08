package app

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
	alwaysGrantFileVersion = 1
	maxAlwaysGrants        = 1024
)

type alwaysGrantFile struct {
	Version int                    `json:"version"`
	Grants  []approval.AlwaysGrant `json:"grants"`
}

// fileAlwaysGrantStore stores only hashes and expiry timestamps. Raw commands
// never enter the file.
type fileAlwaysGrantStore struct {
	path string
	mu   sync.Mutex
}

func newFileAlwaysGrantStore(runDir string) *fileAlwaysGrantStore {
	return &fileAlwaysGrantStore{path: filepath.Join(runDir, "approval-always-grants.json")}
}

func alwaysGrantStoreFor(cfg *config.Config, runDir string) approval.AlwaysGrantStore {
	if cfg == nil || !cfg.Approvals.PersistAlways {
		return nil
	}
	return newFileAlwaysGrantStore(runDir)
}

// RevokeAlwaysGrantCLI removes one persisted shell always grant. It is only
// meaningful when approvals.persist_always is enabled.
func RevokeAlwaysGrantCLI(ctx context.Context, options SessionCLIOptions, command string) error {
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
	return newFileAlwaysGrantStore(res.Paths.RunDir()).Revoke(ctx, approval.GrantHash(command))
}

func alwaysGrantTTL(cfg *config.Config) time.Duration {
	if cfg == nil || cfg.Approvals.AlwaysGrantTTLHours <= 0 {
		return 24 * time.Hour
	}
	return time.Duration(cfg.Approvals.AlwaysGrantTTLHours) * time.Hour
}

func (s *fileAlwaysGrantStore) Load(ctx context.Context) ([]approval.AlwaysGrant, error) {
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

func (s *fileAlwaysGrantStore) Add(ctx context.Context, grant approval.AlwaysGrant) error {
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
	if len(file.Grants) > maxAlwaysGrants {
		file.Grants = append([]approval.AlwaysGrant(nil), file.Grants[len(file.Grants)-maxAlwaysGrants:]...)
	}
	return s.writeLocked(file)
}

func (s *fileAlwaysGrantStore) Revoke(ctx context.Context, hash string) error {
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

func (s *fileAlwaysGrantStore) readLocked() (alwaysGrantFile, error) {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return alwaysGrantFile{Version: alwaysGrantFileVersion}, nil
		}
		return alwaysGrantFile{}, model.WrapError(model.CodeStore, "app.always_grants", err)
	}
	var file alwaysGrantFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return alwaysGrantFile{}, model.WrapError(model.CodeStore, "app.always_grants", err)
	}
	if file.Version != alwaysGrantFileVersion {
		return alwaysGrantFile{}, model.NewError(model.CodeStore, "app.always_grants",
			"unsupported always grant file version")
	}
	return file, nil
}

func (s *fileAlwaysGrantStore) writeLocked(file alwaysGrantFile) error {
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
