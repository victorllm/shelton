package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"shelton/internal/app/ops/backup"
	"shelton/internal/config"
	"shelton/internal/model"
	"shelton/internal/observability"
	"shelton/internal/provider"
	"shelton/internal/provider/factory"
	"shelton/internal/store/sqlite"
)

const (
	// doctorTimeout bounds one full diagnostic run.
	doctorTimeout = 45 * time.Second
	// doctorConnectivityTimeout bounds the optional provider probe. Thinking
	// models may spend most of a small probe budget on reasoning.
	doctorConnectivityTimeout = 30 * time.Second
	// DoctorDiskErrorBytes is the free-space floor below which doctor fails.
	DoctorDiskErrorBytes = 100 << 20
	// DoctorDiskWarnBytes is the free-space level that produces a warning.
	DoctorDiskWarnBytes = 1 << 30
	// doctorCapacityWarnBytes is the total managed-data size (SQLite + WAL,
	// artifacts, audit files and checkpoints) above which doctor warns. The
	// report is read-only; nothing is deleted.
	doctorCapacityWarnBytes int64 = 2 << 30
	// doctorCapacityMaxEntries bounds the capacity walk so a large checkpoint
	// tree cannot stall doctor indefinitely.
	doctorCapacityMaxEntries = 200000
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
	DiskFree func(string) (int64, error)
	// capacityWarnBytes overrides the managed-data warning threshold for
	// tests; zero uses doctorCapacityWarnBytes.
	CapacityWarnBytes int64
	// ReadGatewayEndpoint is injected by the composition root so ops does not
	// depend on the gateway adapter package.
	ReadGatewayEndpoint func(config.Paths) (network, address string, found bool, err error)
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
	configValid := false
	if loadErr != nil {
		add("config", DoctorError, loadErr.Error())
	} else if validateErr := res.Config.Validate(); validateErr != nil {
		add("config", DoctorError, validateErr.Error())
	} else {
		configValid = true
		if warnings := res.AllWarnings(); len(warnings) > 0 {
			add("config", DoctorWarn, strings.Join(warnings, "; "))
		} else if !res.ConfigExists {
			add("config", DoctorWarn, "config.yaml not found; built-in defaults are in use")
		} else {
			add("config", DoctorOK, "config.yaml valid")
		}
	}
	if configValid {
		checkBudgetPricing(res.Config, add)
		checkModelMetadata(res.Config, add)
		checkSecurity(res.Config, add)
	} else {
		add("model", DoctorSkip, "config unavailable")
	}

	checkSecretFile(paths, add)
	if configValid && res != nil && res.Config != nil {
		checkMCPConfig(res.Config, add)
	} else {
		add("mcp", DoctorSkip, "config unavailable")
	}

	snapshot, dbStatus := checkDatabase(ctx, paths, add)
	if dbStatus {
		checkMigrations(snapshot, add)
	}
	checkLock(paths, add)
	checkGatewayDiscovery(paths, options.ReadGatewayEndpoint, add)
	checkDisk(paths, add, options.DiskFree)
	auditFile := filepath.Join(paths.LogsDir(), "audit.jsonl")
	if configValid && res != nil && res.Config != nil &&
		strings.TrimSpace(res.Config.Logging.AuditFile) != "" {
		auditFile = res.Config.Logging.AuditFile
	}
	checkCapacity(ctx, paths, auditFile, add, options.CapacityWarnBytes)
	checkSessionQueue(ctx, paths, add)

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

func checkSecurity(cfg *config.Config, add func(string, string, string)) {
	mode := strings.ToLower(strings.TrimSpace(cfg.Approvals.Mode))
	detail := fmt.Sprintf("approvals=%s policy_rules=%d cron=%s audit_retention_days=%d",
		mode, len(cfg.Approvals.Policy), cfg.Approvals.CronMode,
		cfg.Logging.AuditRetentionDays)
	status := DoctorOK
	if mode == "off" {
		status = DoctorWarn
		detail += "; approval mode off relies on the hard blacklist only"
	}
	add("security", status, detail)
}

func checkSessionQueue(ctx context.Context, paths config.Paths, add func(string, string, string)) {
	store, err := sqlite.OpenReadOnly(ctx, paths.StateDB())
	if err != nil {
		add("session_queue", DoctorSkip, "database unavailable")
		return
	}
	stats, err := store.SessionQueueStats(ctx)
	_ = store.Close()
	if err != nil {
		add("session_queue", DoctorWarn, err.Error())
		return
	}
	oldest := "none"
	if stats.OldestQueuedAt != nil {
		age := time.Since(*stats.OldestQueuedAt)
		if age < 0 {
			age = 0
		}
		oldest = age.Truncate(time.Second).String()
	}
	detail := fmt.Sprintf("queued=%d dispatched=%d interrupted=%d terminal=%d oldest_queued_age=%s",
		stats.Queued, stats.Dispatched, stats.Interrupted, stats.Terminal, oldest)
	status := DoctorOK
	if stats.Dispatched > 0 || stats.Interrupted > 0 {
		status = DoctorWarn
	}
	add("session_queue", status, detail)
}

// checkModelMetadata reports the resolved default model's context/output
// metadata, source and pricing status. Unknown metadata or missing pricing is
// a warning, not a start blocker.
func checkModelMetadata(cfg *config.Config, add func(string, string, string)) {
	spec := strings.TrimSpace(cfg.Model.Default)
	if spec == "" {
		add("model", DoctorSkip, "model.default is not configured")
		return
	}
	router, err := factory.MetadataRouter(cfg)
	if err != nil {
		add("model", DoctorError, "cannot resolve model metadata: "+err.Error())
		return
	}
	target, err := router.Resolve(spec)
	if err != nil {
		add("model", DoctorError, "model.default does not resolve: "+err.Error())
		return
	}
	info := target.Info
	detail := fmt.Sprintf("%s/%s source=%s context=%d output=%d vision=%t",
		target.ProviderName, target.Model, info.Source, info.ContextWindow,
		info.MaxOutputTokens, info.SupportsVision)
	if !info.Known {
		detail += "; using conservative metadata (configure model.metadata)"
	}
	if info.Pricing == nil {
		detail += "; unpriced (cost cap cannot trigger)"
	}
	if !info.Known || info.Pricing == nil {
		add("model", DoctorWarn, detail)
		return
	}
	add("model", DoctorOK, detail)
}

// checkBudgetPricing warns when the cost budget is enabled but a configured
// model has no pricing. EstimateCost returns zero for unpriced models, so the
// cost cap cannot trigger for them; the token cap still applies. This is a
// configuration heuristic: it compares the last path segment of each model
// spec and pricing key rather than resolving aliases.
func checkBudgetPricing(cfg *config.Config, add func(string, string, string)) {
	if cfg.Agent.MaxCostPerSessionUSD <= 0 {
		add("budget", DoctorSkip, "cost budget disabled (agent.max_cost_per_session_usd=0)")
		return
	}
	specs := make([]string, 0, 4+len(cfg.Model.Fallbacks)+len(cfg.Auxiliary))
	if spec := strings.TrimSpace(cfg.Model.Default); spec != "" {
		specs = append(specs, spec)
	}
	specs = append(specs, cfg.Model.Fallbacks...)
	for _, name := range sortedAuxiliaryNames(cfg.Auxiliary) {
		aux := cfg.Auxiliary[name]
		if spec, ok := factory.AuxiliarySpec(aux); ok {
			specs = append(specs, spec)
		}
		specs = append(specs, aux.Fallbacks...)
	}
	seen := make(map[string]bool, len(specs))
	missing := make([]string, 0, len(specs))
	for _, spec := range specs {
		spec = strings.TrimSpace(spec)
		if spec == "" || seen[spec] {
			continue
		}
		seen[spec] = true
		if !pricingCovers(cfg.Model.Pricing, spec) {
			missing = append(missing, spec)
		}
	}
	if len(missing) == 0 {
		add("budget", DoctorOK,
			fmt.Sprintf("cost budget of $%.2f is enabled and configured models have pricing",
				cfg.Agent.MaxCostPerSessionUSD))
		return
	}
	add("budget", DoctorWarn,
		"cost budget enabled but these models have no pricing, so it cannot trigger for them: "+
			strings.Join(missing, ", "))
}

func sortedAuxiliaryNames(auxiliary map[string]config.AuxModelConfig) []string {
	names := make([]string, 0, len(auxiliary))
	for name := range auxiliary {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// pricingCovers reports whether any pricing key names the same model. A key
// may be a bare model id, "provider/model", or an alias that resolves to the
// model; matching the last segment covers all three without a router.
func pricingCovers(pricing map[string]config.ModelPricing, spec string) bool {
	modelID := spec
	if index := strings.LastIndex(spec, "/"); index >= 0 {
		modelID = spec[index+1:]
	}
	for key := range pricing {
		key = strings.TrimSpace(key)
		if key == spec {
			return true
		}
		keyModel := key
		if index := strings.LastIndex(key, "/"); index >= 0 {
			keyModel = key[index+1:]
		}
		if keyModel != "" && keyModel == modelID {
			return true
		}
	}
	return false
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
	lock, err := backup.AcquireProfileLock(paths, "doctor")
	if err == nil {
		_ = lock.Close()
		add("lock", DoctorOK, "profile lock is available; no runtime is running")
		return
	}
	if model.IsCode(err, model.CodeConflict) {
		detail := "a runtime is serving this profile"
		var info backup.LockInfo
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
		probe = backup.DiskFreeBytes
	}
	free, err := probe(existingAncestor(paths.Home()))
	if err != nil {
		add("disk", DoctorSkip, "free-space check unavailable: "+err.Error())
		return
	}
	switch {
	case free < DoctorDiskErrorBytes:
		add("disk", DoctorError, fmt.Sprintf("only %s free; runtime writes will fail", humanBytes(free)))
	case free < DoctorDiskWarnBytes:
		add("disk", DoctorWarn, fmt.Sprintf("%s free; sessions and logs may fill the disk", humanBytes(free)))
	default:
		add("disk", DoctorOK, humanBytes(free)+" free")
	}
}

// capacityUsage summarizes one managed directory tree. largest is the size of
// the biggest immediate subdirectory (for example one checkpoint workspace).
type capacityUsage struct {
	total     int64
	largest   int64
	truncated bool
}

// checkCapacity reports the disk footprint of the profile's managed data. It
// is read-only and never deletes; crossing the threshold only produces a
// warning so an operator can decide what to prune.
func checkCapacity(ctx context.Context, paths config.Paths, auditFile string,
	add func(string, string, string), warnBytes int64) {
	if warnBytes <= 0 {
		warnBytes = doctorCapacityWarnBytes
	}
	dbBytes := regularFileSize(paths.StateDB()) +
		regularFileSize(paths.StateDB()+"-wal") +
		regularFileSize(paths.StateDB()+"-shm")
	artifacts, artifactsErr := measureTree(ctx, paths.ArtifactsDir())
	attachments, attachmentsErr := measureTree(ctx, paths.AttachmentsDir())
	checkpoints, checkpointsErr := measureTree(ctx, paths.CheckpointDir())
	auditBytes, auditErr := auditFilesSize(auditFile)
	total := dbBytes + artifacts.total + attachments.total + checkpoints.total + auditBytes

	parts := []string{
		"db " + humanBytes(dbBytes),
		"artifacts " + humanBytes(artifacts.total),
		"attachments " + humanBytes(attachments.total),
		"audit " + humanBytes(auditBytes),
		"checkpoints " + humanBytes(checkpoints.total),
		"total " + humanBytes(total),
	}
	if artifacts.largest > 0 {
		parts[1] += fmt.Sprintf(" (largest dir %s)", humanBytes(artifacts.largest))
	}
	if attachments.largest > 0 {
		parts[2] += fmt.Sprintf(" (largest dir %s)", humanBytes(attachments.largest))
	}
	if checkpoints.largest > 0 {
		parts[4] += fmt.Sprintf(" (largest dir %s)", humanBytes(checkpoints.largest))
	}
	detail := strings.Join(parts, "; ")

	status := DoctorOK
	if total > warnBytes {
		status = DoctorWarn
		detail += fmt.Sprintf("; exceeds warning threshold %s", humanBytes(warnBytes))
	}
	scanErr := errors.Join(artifactsErr, attachmentsErr, checkpointsErr, auditErr)
	if scanErr != nil {
		status = DoctorWarn
		detail += "; scan incomplete: " + scanErr.Error()
	}
	if artifacts.truncated || attachments.truncated || checkpoints.truncated {
		detail += fmt.Sprintf("; scan stopped after %d entries", doctorCapacityMaxEntries)
	}
	add("capacity", status, detail)
}

// measureTree sums regular files under root and tracks the largest immediate
// subdirectory. Symbolic links and non-regular files are skipped.
func measureTree(ctx context.Context, root string) (capacityUsage, error) {
	var usage capacityUsage
	info, err := os.Lstat(root)
	if err != nil {
		if os.IsNotExist(err) {
			return usage, nil
		}
		return usage, err
	}
	if !info.IsDir() {
		return usage, fmt.Errorf("%s is not a directory", root)
	}
	perDir := make(map[string]int64)
	entries := 0
	var firstErr error
	walkErr := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			if firstErr == nil {
				firstErr = walkErr
			}
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		entries++
		if entries > doctorCapacityMaxEntries {
			usage.truncated = true
			return fs.SkipAll
		}
		entryInfo, err := entry.Info()
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			return nil
		}
		if !entryInfo.Mode().IsRegular() {
			return nil
		}
		usage.total += entryInfo.Size()
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return nil
		}
		top := "."
		if index := strings.IndexRune(rel, filepath.Separator); index >= 0 {
			top = rel[:index]
		}
		perDir[top] += entryInfo.Size()
		return nil
	})
	for _, size := range perDir {
		if size > usage.largest {
			usage.largest = size
		}
	}
	if walkErr != nil {
		return usage, walkErr
	}
	return usage, firstErr
}

// regularFileSize returns a file's size when it is a regular file and zero
// otherwise (including missing paths and symbolic links).
func regularFileSize(path string) int64 {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return 0
	}
	return info.Size()
}

// auditFilesSize sums the daily audit files that the writer owns, matching the
// same <prefix>-YYYY-MM-DD.jsonl shape used by observability.PruneAuditLogs.
func auditFilesSize(auditFile string) (int64, error) {
	if strings.TrimSpace(auditFile) == "" {
		return 0, nil
	}
	dir, prefix, err := observability.AuditBase(auditFile)
	if err != nil {
		return 0, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	var total int64
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, prefix+"-") || !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return total, err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		total += info.Size()
	}
	return total, nil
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
		MaxTokens:   256,
	})
	if err != nil {
		add("provider", DoctorError, "provider request failed: "+err.Error())
		return
	}
	if err := ProbeProviderResponse(events); err != nil {
		add("provider", DoctorError, "provider response failed: "+err.Error())
		return
	}
	add("provider", DoctorOK,
		fmt.Sprintf("%s/%s responded", target.ProviderName, target.Model))
}

// probeProviderResponse drains one probe stream. A completed response with
// only reasoning (a thinking model that spent its small budget before writing
// text) still proves connectivity; an empty completion does not.
func ProbeProviderResponse(events <-chan provider.Event) error {
	visible := false
	for event := range events {
		switch event.Type {
		case provider.EventTextDelta, provider.EventReasoningDelta:
			if event.Text != "" {
				visible = true
			}
		case provider.EventToolCall:
			if event.ToolCall != nil {
				visible = true
			}
		case provider.EventError:
			if event.Err == nil {
				return model.NewError(model.CodeProvider, "doctor.probe", "provider error event has no error")
			}
			return event.Err
		case provider.EventCompleted:
			if event.Message == nil {
				return model.NewError(model.CodeProvider, "doctor.probe", "provider completed without a message")
			}
			if event.Message.Role != model.RoleAssistant {
				return model.NewError(model.CodeProvider, "doctor.probe", "provider completed with a non-assistant message")
			}
			if event.Message.Reasoning != nil || len(event.Message.Content) > 0 || len(event.Message.ToolCalls) > 0 || visible {
				return nil
			}
			return model.NewError(model.CodeProvider, "doctor.probe", "provider returned an empty response")
		}
	}
	return model.NewError(model.CodeProvider, "doctor.probe", "provider stream ended without a completed event")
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

func checkGatewayDiscovery(paths config.Paths, reader func(config.Paths) (network, address string, found bool, err error), add func(string, string, string)) {
	if reader == nil {
		add("gateway_discovery", DoctorSkip, "discovery reader unavailable")
		return
	}
	network, address, found, err := reader(paths)
	if err != nil {
		add("gateway_discovery", DoctorWarn, "invalid discovery file: "+err.Error())
		return
	}
	if !found {
		add("gateway_discovery", DoctorOK, "no active discovery file")
		return
	}
	add("gateway_discovery", DoctorOK, network+":"+address)
}

func checkMCPConfig(cfg *config.Config, add func(string, string, string)) {
	enabled := 0
	for _, server := range cfg.MCP.Servers {
		if server.Enabled {
			enabled++
		}
	}
	if enabled == 0 {
		add("mcp", DoctorOK, "no MCP servers enabled")
		return
	}
	add("mcp", DoctorOK, fmt.Sprintf("%d MCP server(s) configured", enabled))
}
