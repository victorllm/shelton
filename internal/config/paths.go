package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

const defaultProfile = "default"

var profileNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// PathOptions controls home and profile resolution. Environ is optional and
// primarily useful for tests; nil means use the process environment.
type PathOptions struct {
	Home    string
	Profile string
	Environ map[string]string
}

// Paths describes the effective filesystem locations for one profile.
type Paths struct {
	BaseHome string
	HomeDir  string
	Profile  string
}

// Home returns the profile home directory.
func (p Paths) Home() string { return p.HomeDir }

// IsDefaultProfile reports whether this is the root/default profile.
func (p Paths) IsDefaultProfile() bool { return p.Profile == defaultProfile }

// ConfigFile returns the profile's config.yaml path.
func (p Paths) ConfigFile() string { return filepath.Join(p.HomeDir, "config.yaml") }

// EnvFile returns the profile's .env path.
func (p Paths) EnvFile() string { return filepath.Join(p.HomeDir, ".env") }

// StateDB returns the profile's SQLite database path.
func (p Paths) StateDB() string { return filepath.Join(p.HomeDir, "state.db") }

// MemoriesDir returns the directory containing MEMORY.md and USER.md.
func (p Paths) MemoriesDir() string { return filepath.Join(p.HomeDir, "memories") }

// MemoryFile returns the MEMORY.md path.
func (p Paths) MemoryFile() string { return filepath.Join(p.MemoriesDir(), "MEMORY.md") }

// UserFile returns the USER.md path.
func (p Paths) UserFile() string { return filepath.Join(p.MemoriesDir(), "USER.md") }

// SkillsDir returns the primary skills directory.
func (p Paths) SkillsDir() string { return filepath.Join(p.HomeDir, "skills") }

// SkillBundlesDir returns the skill bundle directory.
func (p Paths) SkillBundlesDir() string { return filepath.Join(p.HomeDir, "skill-bundles") }

// CuratorDir returns the memory/skill curator state directory (usage,
// suggestions, backups and its JSONL audit log).
func (p Paths) CuratorDir() string { return filepath.Join(p.HomeDir, "curator") }

// CheckpointDir returns the shadow git checkpoint state directory.
func (p Paths) CheckpointDir() string { return filepath.Join(p.HomeDir, "checkpoints") }

// ArtifactsDir returns the large tool output/artifact directory.
func (p Paths) ArtifactsDir() string { return filepath.Join(p.HomeDir, "artifacts") }

// AttachmentsDir returns the user attachment content-addressed store.
func (p Paths) AttachmentsDir() string { return filepath.Join(p.HomeDir, "attachments") }

// GatewayDir returns the persistent gateway state directory (pairing grants).
func (p Paths) GatewayDir() string { return filepath.Join(p.HomeDir, "gateway") }

// PairingFile returns the gateway pairing state file. It contains user ids and
// approved grants, never platform tokens.
func (p Paths) PairingFile() string { return filepath.Join(p.GatewayDir(), "pairings.json") }

// CacheDir returns the profile cache directory.
func (p Paths) CacheDir() string { return filepath.Join(p.HomeDir, "cache") }

// LogsDir returns the profile log directory.
func (p Paths) LogsDir() string { return filepath.Join(p.HomeDir, "logs") }

// RunDir returns the directory for sockets, locks and PID files.
func (p Paths) RunDir() string { return filepath.Join(p.HomeDir, "run") }

// SocketFile returns the local runtime Unix socket path.
func (p Paths) SocketFile() string { return filepath.Join(p.RunDir(), "shelton.sock") }

// GatewayEndpointFile returns the discovery file describing the active
// listener. It contains only the endpoint, never credentials.
func (p Paths) GatewayEndpointFile() string {
	return filepath.Join(p.RunDir(), "gateway.endpoint")
}

// LockFile returns the profile runtime lock path.
func (p Paths) LockFile() string { return filepath.Join(p.RunDir(), "runtime.lock") }

// PIDFile returns the runtime PID file path.
func (p Paths) PIDFile() string { return filepath.Join(p.RunDir(), "shelton.pid") }

// ResolvePaths determines the effective profile home from flags, environment
// and platform defaults. Profiles other than "default" live under
// <base>/profiles/<name>/.
func ResolvePaths(opts PathOptions) (Paths, error) {
	base, err := resolveBaseHome(opts)
	if err != nil {
		return Paths{}, err
	}
	profile := strings.TrimSpace(opts.Profile)
	if profile == "" {
		profile = defaultProfile
	}
	if err := validateProfileName(profile); err != nil {
		return Paths{}, err
	}

	home := base
	if profile != defaultProfile {
		home = filepath.Join(base, "profiles", profile)
	}

	return Paths{
		BaseHome: filepath.Clean(base),
		HomeDir:  filepath.Clean(home),
		Profile:  profile,
	}, nil
}

func resolveBaseHome(opts PathOptions) (string, error) {
	home := strings.TrimSpace(opts.Home)
	if home == "" {
		home = strings.TrimSpace(lookupEnv(opts.Environ, "SHELTON_HOME"))
	}
	if home == "" {
		def, err := defaultHome(opts.Environ)
		if err != nil {
			return "", err
		}
		home = def
	}
	expanded, err := ExpandPath(home)
	if err != nil {
		return "", fmt.Errorf("resolve home: %w", err)
	}
	abs, err := filepath.Abs(expanded)
	if err != nil {
		return "", fmt.Errorf("resolve home %q: %w", home, err)
	}
	return abs, nil
}

// DefaultHome returns the platform default Shelton home using the process
// environment.
func DefaultHome() (string, error) {
	return defaultHome(nil)
}

func defaultHome(environ map[string]string) (string, error) {
	if runtime.GOOS == "windows" {
		if dir := lookupEnv(environ, "LOCALAPPDATA"); dir != "" {
			return filepath.Join(dir, "shelton"), nil
		}
		if dir, err := os.UserConfigDir(); err == nil {
			return filepath.Join(dir, "shelton"), nil
		}
	}
	if home := lookupEnv(environ, "HOME"); home != "" {
		return filepath.Join(home, ".shelton"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("determine user home: %w", err)
	}
	return filepath.Join(home, ".shelton"), nil
}

func validateProfileName(name string) error {
	if !profileNameRE.MatchString(name) {
		return fmt.Errorf("invalid profile name %q: use letters, digits, dot, underscore or hyphen, starting with a letter or digit", name)
	}
	if name == "." || name == ".." || strings.HasSuffix(name, ".") {
		return fmt.Errorf("invalid profile name %q", name)
	}
	return nil
}

// ExpandPath expands a leading ~ or ~/ using the current user's home
// directory. It does not resolve environment variables.
func ExpandPath(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", nil
	}
	if path == "~" || strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("expand %q: %w", path, err)
		}
		if path == "~" {
			return home, nil
		}
		return filepath.Join(home, path[2:]), nil
	}
	return path, nil
}

// EnsureDirs creates the profile directory skeleton with private permissions.
// It does not create the database or any files.
func (p Paths) EnsureDirs() error {
	dirs := []string{
		p.HomeDir,
		p.MemoriesDir(),
		p.SkillsDir(),
		p.SkillBundlesDir(),
		p.CuratorDir(),
		p.CheckpointDir(),
		p.ArtifactsDir(),
		p.AttachmentsDir(),
		p.CacheDir(),
		p.LogsDir(),
		p.RunDir(),
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("create %s: %w", dir, err)
		}
	}
	return nil
}

func lookupEnv(environ map[string]string, key string) string {
	if environ != nil {
		return environ[key]
	}
	return os.Getenv(key)
}
