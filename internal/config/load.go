package config

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"gopkg.in/yaml.v3"
)

var envRefRE = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// Options controls configuration loading. Environ is optional and primarily
// useful for tests; nil means use the process environment.
type Options struct {
	Home       string
	Profile    string
	ConfigFile string
	Environ    map[string]string
}

// Result contains the effective config and metadata about how it was loaded.
type Result struct {
	Config       *Config
	Paths        Paths
	ConfigPath   string
	ConfigExists bool
	Warnings     []string
	// Env is the resolved process+.env environment used for interpolation.
	// It may contain secrets and must never be logged or copied into prompts.
	Env map[string]string
}

// AllWarnings combines load-time warnings with content validation warnings.
func (r *Result) AllWarnings() []string {
	out := make([]string, 0, len(r.Warnings)+8)
	out = append(out, r.Warnings...)
	out = append(out, r.Config.Warnings()...)
	return out
}

// Load resolves paths, reads the profile .env and config.yaml, applies
// defaults, and decodes the YAML with strict unknown-field checking. It does
// not validate semantic values; call Validate or LoadAndValidate for that.
func Load(opts Options) (*Result, error) {
	paths, err := ResolvePaths(PathOptions{
		Home:    opts.Home,
		Profile: opts.Profile,
		Environ: opts.Environ,
	})
	if err != nil {
		return nil, err
	}

	env, warnings, err := loadEnvironment(paths, opts.Environ)
	if err != nil {
		return nil, err
	}

	configPath := paths.ConfigFile()
	explicit := strings.TrimSpace(opts.ConfigFile) != ""
	if explicit {
		expanded, err := ExpandPath(strings.TrimSpace(opts.ConfigFile))
		if err != nil {
			return nil, fmt.Errorf("resolve config file %q: %w", opts.ConfigFile, err)
		}
		configPath, err = filepath.Abs(expanded)
		if err != nil {
			return nil, fmt.Errorf("resolve config file %q: %w", opts.ConfigFile, err)
		}
	}

	raw, exists, err := readOptionalFile(configPath)
	if err != nil {
		return nil, err
	}
	if !exists && explicit {
		return nil, fmt.Errorf("config file %s not found", configPath)
	}

	cfg := Defaults(paths)
	if exists && len(raw) > 0 {
		expanded := expandEnvRefs(string(raw), env)
		decoder := yaml.NewDecoder(strings.NewReader(expanded))
		decoder.KnownFields(true)
		if err := decoder.Decode(&cfg); err != nil && err != io.EOF {
			return nil, fmt.Errorf("parse config %s: %w", configPath, err)
		}
		var extra any
		if err := decoder.Decode(&extra); err != io.EOF {
			if err == nil {
				return nil, fmt.Errorf("parse config %s: multiple YAML documents are not supported", configPath)
			}
			return nil, fmt.Errorf("parse config %s: %w", configPath, err)
		}
	}

	if cfg.Profile == "" {
		cfg.Profile = paths.Profile
	} else if cfg.Profile != paths.Profile {
		warnings = append(warnings, fmt.Sprintf(
			"config profile %q does not match active profile %q; active profile wins",
			cfg.Profile, paths.Profile,
		))
		cfg.Profile = paths.Profile
	}

	if !exists {
		warnings = append(warnings, fmt.Sprintf(
			"config file %s not found; using built-in defaults", configPath,
		))
	}

	return &Result{
		Config:       &cfg,
		Paths:        paths,
		ConfigPath:   configPath,
		ConfigExists: exists,
		Warnings:     warnings,
		Env:          env,
	}, nil
}

// LoadAndValidate loads the config and returns the first semantic validation
// error. The Result is still returned when validation fails so callers can
// display load-time warnings and paths.
func LoadAndValidate(opts Options) (*Result, error) {
	res, err := Load(opts)
	if err != nil {
		return nil, err
	}
	if err := res.Config.Validate(); err != nil {
		return res, err
	}
	return res, nil
}

func readOptionalFile(path string) ([]byte, bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("read %s: %w", path, err)
	}
	return data, true, nil
}

func loadEnvironment(paths Paths, environ map[string]string) (map[string]string, []string, error) {
	process := environ
	if process == nil {
		process = parseEnviron(os.Environ())
	}

	env := make(map[string]string, len(process)+8)
	for k, v := range process {
		env[k] = v
	}

	fileValues := make(map[string]string)
	warnings := []string{}

	load := func(path string) error {
		values, found, err := LoadDotEnv(path)
		if err != nil {
			return err
		}
		if !found {
			return nil
		}
		if runtime.GOOS != "windows" {
			info, err := os.Stat(path)
			if err == nil && info.Mode().Perm()&0o077 != 0 {
				warnings = append(warnings, fmt.Sprintf(
					"%s has permissions %04o; use 0600 to protect secrets",
					path, info.Mode().Perm(),
				))
			}
		}
		for k, v := range values {
			fileValues[k] = v
		}
		return nil
	}

	if err := load(filepath.Join(paths.BaseHome, ".env")); err != nil {
		return nil, nil, err
	}
	if paths.HomeDir != paths.BaseHome {
		if err := load(filepath.Join(paths.HomeDir, ".env")); err != nil {
			return nil, nil, err
		}
	}

	// Process environment wins over .env; the profile .env wins over the base
	// .env because it is loaded last.
	for k, v := range fileValues {
		if _, ok := process[k]; !ok {
			env[k] = v
		}
	}

	// Make the resolved locations available to ${VAR} interpolation regardless
	// of how the home was chosen.
	env["SHELTON_HOME"] = paths.HomeDir
	env["SHELTON_BASE_HOME"] = paths.BaseHome
	env["SHELTON_PROFILE"] = paths.Profile

	return env, warnings, nil
}

func parseEnviron(entries []string) map[string]string {
	env := make(map[string]string, len(entries))
	for _, entry := range entries {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || key == "" {
			continue
		}
		env[key] = value
	}
	return env
}

func expandEnvRefs(value string, env map[string]string) string {
	return envRefRE.ReplaceAllStringFunc(value, func(match string) string {
		key := match[2 : len(match)-1]
		if v, ok := env[key]; ok {
			return v
		}
		return match
	})
}
