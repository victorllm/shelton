package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"shelton/internal/config"
	"shelton/internal/model"
	"shelton/internal/provider"
	"shelton/internal/provider/factory"
	"shelton/internal/store/sqlite"
)

const (
	// doctorTimeout bounds one full diagnostic run.
	doctorTimeout = 20 * time.Second
	// doctorConnectivityTimeout bounds the optional provider probe. It is
	// intentionally short: doctor reports reachability, not answer quality.
	doctorConnectivityTimeout = 10 * time.Second
	// doctorDiskErrorBytes is the free-space floor below which doctor fails.
	doctorDiskErrorBytes = 100 << 20
	// doctorDiskWarnBytes is the free-space level that produces a warning.
	doctorDiskWarnBytes = 1 << 30
)

// Doctor status values.
const (
	DoctorOK    = "ok"
	DoctorWarn  = "warn"
	DoctorError = "error"
	DoctorSkip  = "skip"
)

// DoctorOptions configures the offline diagnostic.
type DoctorOptions struct {
	Home         string
	Profile      string
	ConfigFile   string
	Connectivity bool
	// diskFree overrides the filesystem free-space probe. Tests use it to
	// exercise warning/error thresholds without filling a real disk.
	diskFree func(string) (int64, error)
}

// DoctorCheck is one diagnostic result.
type DoctorCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

// DoctorReport is the ordered result of one doctor run.
type DoctorReport struct {
	Profile string        `json:"profile"`
	Checks  []DoctorCheck `json:"checks"`
}

// HasErrors reports whether any check failed. Warnings do not fail a run.
func (r DoctorReport) HasErrors() bool {
	for _, check := range r.Checks {
		if check.Status == DoctorError {
			return true
		}
	}
	return false
}

// RunDoctor inspects the profile without starting the runtime. A broken
// config does not stop the filesystem and database checks: they only need the
// resolved profile paths.
func RunDoctor(ctx context.Context, options DoctorOptions) (DoctorReport, error) {
	if ctx == nil {
		return DoctorReport{}, model.NewError(model.CodeInvalidInput, "app.doctor", "context is nil")
	}
	ctx, cancel := context.WithTimeout(ctx, doctorTimeout)
	defer cancel()

	paths, err := config.ResolvePaths(config.PathOptions{
		Home:    options.Home,
		Profile: options.Profile,
	})
	if err != nil {
		return DoctorReport{}, err
	}
	report := DoctorReport{Profile: paths.Profile}
	add := func(name, status, detail string) {
		report.Checks = append(report.Checks, DoctorCheck{Name: name, Status: status, Detail: detail})
	}

	checkProfileDir(paths, add)

	var (
		res      *config.Result
		loadErr  error
		loadDone bool
	)
	res, loadErr = config.Load(config.Options{
		Home:       options.Home,
		Profile:    options.Profile,
		ConfigFile: options.ConfigFile,
	})
	loadDone = true
	if loadErr != nil {
		add("config", DoctorError, loadErr.Error())
	} else if validateErr := res.Config.Validate(); validateErr != nil {
		add("config", DoctorError, validateErr.Error())
	} else if warnings := res.AllWarnings(); len(warnings) > 0 {
		add("config", DoctorWarn, strings.Join(warnings, "; "))
	} else if !res.ConfigExists {
		add("config", DoctorWarn, "config.yaml not found; built-in defaults are in use")
	} else {
		add("config", DoctorOK, "config.yaml valid")
	}

	checkSecretFile(paths, add)

	snapshot, dbStatus := checkDatabase(ctx, paths, add)
	if dbStatus {
		checkMigrations(snapshot, add)
	}
	checkLock(paths, add)
	checkDisk(paths, add, options.diskFree)

	if options.Connectivity {
		if !loadDone || loadErr != nil || res == nil || res.Config == nil {
			add("provider", DoctorSkip, "config unavailable")
		} else {
			checkProviderConnectivity(ctx, res, add)
		}
	} else {
		add("provider", DoctorSkip, "use --connectivity to probe the default model")
	}
	return report, nil
}

// checkProfileDir verifies the profile home exists and is not readable by
// other users. Missing directories are normal before the first run.
func checkProfileDir(paths config.Paths, add func(string, string, string)) {
	info, err := os.Stat(paths.Home())
	if err != nil {
		if os.IsNotExist(err) {
			add("profile", DoctorWarn, "profile directory does not exist yet; it is created on first run")
			return
		}
		add("profile", DoctorError, "cannot stat profile directory: "+err.Error())
		return
	}
	if !info.IsDir() {
		add("profile", DoctorError, "profile path is not a directory")
		return
	}
	detail := "profile directory exists"
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		add("profile", DoctorWarn,
			fmt.Sprintf("profile directory permissions are %04o; expected 0700", info.Mode().Perm()))
		return
	}
	add("profile", DoctorOK, detail)
}

// checkSecretFile verifies .env is restricted to the current user. The file is
// optional; its contents are never read here.
func checkSecretFile(paths config.Paths, add func(string, string, string)) {
	info, err := os.Stat(paths.EnvFile())
	if err != nil {
		if os.IsNotExist(err) {
			add("secrets", DoctorSkip, ".env not present")
			return
		}
		add("secrets", DoctorError, "cannot stat .env: "+err.Error())
		return
	}
	if info.IsDir() {
		add("secrets", DoctorError, ".env is a directory")
		return
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		add("secrets", DoctorError,
			fmt.Sprintf(".env permissions are %04o; expected 0600 to protect credentials", info.Mode().Perm()))
		return
	}
	add("secrets", DoctorOK, ".env permissions are private")
}

// checkDatabase verifies the SQLite file, its permissions and its integrity.
// It returns the snapshot and whether the database was usable.
func checkDatabase(ctx context.Context, paths config.Paths, add func(string, string, string)) (sqlite.HealthSnapshot, bool) {
	path := paths.StateDB()
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			add("database", DoctorWarn, "state.db does not exist yet; it is created on first run")
			return sqlite.HealthSnapshot{}, false
		}
		add("database", DoctorError, "cannot stat state.db: "+err.Error())
		return sqlite.HealthSnapshot{}, false
	}
	permDetail := ""
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		permDetail = fmt.Sprintf("; permissions are %04o, expected 0600", info.Mode().Perm())
	}
	snapshot, inspectErr := sqlite.Inspect(ctx, path)
	if inspectErr != nil {
		status := DoctorError
		if model.IsCode(inspectErr, model.CodeNotFound) {
			status = DoctorWarn
		}
		add("database", status, "integrity check failed: "+inspectErr.Error()+permDetail)
		return sqlite.HealthSnapshot{}, false
	}
	detail := fmt.Sprintf("integrity ok; schema %d; %s", snapshot.SchemaVersion, humanBytes(snapshot.SizeBytes))
	if snapshot.WALBytes > 0 {
		detail += fmt.Sprintf(" (WAL %s)", humanBytes(snapshot.WALBytes))
	}
	status := DoctorOK
	if permDetail != "" {
		status = DoctorWarn
	}
	add("database", status, detail+permDetail)
	return snapshot, true
}

func checkMigrations(snapshot sqlite.HealthSnapshot, add func(string, string, string)) {
	switch {
	case snapshot.SchemaVersion > snapshot.LatestVersion:
		add("migrations", DoctorError, fmt.Sprintf(
			"database schema %d is newer than supported %d", snapshot.SchemaVersion, snapshot.LatestVersion))
	case snapshot.SchemaVersion < snapshot.LatestVersion:
		add("migrations", DoctorWarn, fmt.Sprintf(
			"schema %d has %d pending migration(s); they apply on the next runtime start",
			snapshot.SchemaVersion, snapshot.LatestVersion-snapshot.SchemaVersion))
	default:
		add("migrations", DoctorOK, fmt.Sprintf("schema %d is current", snapshot.SchemaVersion))
	}
}

// checkLock tries the profile lock without waiting. A conflict means a serve
// process is running, which is informational; a permission error is not.
func checkLock(paths config.Paths, add func(string, string, string)) {
	path := paths.LockFile()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			add("lock", DoctorOK, "profile is not in use")
			return
		}
		add("lock", DoctorError, "cannot read lock file: "+err.Error())
		return
	}
	lock, err := acquireProfileLock(paths, "doctor")
	if err == nil {
		_ = lock.Close()
		add("lock", DoctorOK, "profile lock is available; no runtime is running")
		return
	}
	if model.IsCode(err, model.CodeConflict) {
		detail := "a runtime is serving this profile"
		var info lockInfo
		if json.Unmarshal(data, &info) == nil && info.PID > 0 {
			detail = fmt.Sprintf("a runtime is serving this profile (pid %d)", info.PID)
			if info.Version != "" {
				detail += ", version " + info.Version
			}
		}
		add("lock", DoctorOK, detail)
		return
	}
	add("lock", DoctorError, err.Error())
}

// checkDisk reports free space on the filesystem that holds the profile.
func checkDisk(paths config.Paths, add func(string, string, string),
	probe func(string) (int64, error)) {
	if probe == nil {
		probe = diskFreeBytes
	}
	free, err := probe(existingAncestor(paths.Home()))
	if err != nil {
		add("disk", DoctorSkip, "free-space check unavailable: "+err.Error())
		return
	}
	switch {
	case free < doctorDiskErrorBytes:
		add("disk", DoctorError, fmt.Sprintf("only %s free; runtime writes will fail", humanBytes(free)))
	case free < doctorDiskWarnBytes:
		add("disk", DoctorWarn, fmt.Sprintf("%s free; sessions and logs may fill the disk", humanBytes(free)))
	default:
		add("disk", DoctorOK, humanBytes(free)+" free")
	}
}

// checkProviderConnectivity performs one tiny non-streamed request against the
// configured default model. It is opt-in so doctor never spends tokens by
// accident.
func checkProviderConnectivity(ctx context.Context, res *config.Result, add func(string, string, string)) {
	cfg := res.Config
	if strings.TrimSpace(cfg.Model.Default) == "" {
		add("provider", DoctorError, "model.default is not configured")
		return
	}
	router, err := factory.NewRouter(cfg, func(key string) string {
		return res.Env[key]
	})
	if err != nil {
		add("provider", DoctorError, "provider configuration invalid: "+err.Error())
		return
	}
	target, err := router.Resolve(cfg.Model.Default)
	if err != nil {
		add("provider", DoctorError, err.Error())
		return
	}
	probeCtx, cancel := context.WithTimeout(ctx, doctorConnectivityTimeout)
	defer cancel()
	temperature := 0.0
	events, err := target.Provider.Stream(probeCtx, provider.Request{
		Model:       target.Model,
		Messages:    []model.Message{model.UserMessage("Reply with the single word: ok")},
		Temperature: &temperature,
		MaxTokens:   8,
	})
	if err != nil {
		add("provider", DoctorError, "provider request failed: "+err.Error())
		return
	}
	if _, err := provider.Collect(probeCtx, events); err != nil {
		add("provider", DoctorError, "provider response failed: "+err.Error())
		return
	}
	add("provider", DoctorOK,
		fmt.Sprintf("%s/%s responded", target.ProviderName, target.Model))
}

// existingAncestor returns path when it exists, otherwise its closest existing
// parent. Disk checks need a real mount point even for a fresh profile.
func existingAncestor(path string) string {
	current := filepath.Clean(path)
	for {
		if _, err := os.Stat(current); err == nil {
			return current
		}
		parent := filepath.Dir(current)
		if parent == current {
			return current
		}
		current = parent
	}
}

func humanBytes(bytes int64) string {
	const unit = 1024
	if bytes < unit {
		return fmt.Sprintf("%d B", bytes)
	}
	div, exp := int64(unit), 0
	for n := bytes / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(bytes)/float64(div), "KMGTPE"[exp])
}
