package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"shelton/internal/localapi"
	"shelton/internal/model"
)

// The soak test is opt-in because the release gate wants a multi-hour run
// while `make check` must stay fast. scripts/soak.sh sets these variables.
const (
	soakDurationEnv = "SHELTON_SOAK_DURATION"
	soakIntervalEnv = "SHELTON_SOAK_INTERVAL"
	soakWorkersEnv  = "SHELTON_SOAK_WORKERS"
	soakReportEnv   = "SHELTON_SOAK_REPORT"
)

type soakSample struct {
	ElapsedMS  int64  `json:"elapsed_ms"`
	Turns      int64  `json:"turns"`
	Failures   int64  `json:"failures"`
	RSSBytes   int64  `json:"rss_bytes,omitempty"`
	Threads    int    `json:"threads,omitempty"`
	Goroutines int    `json:"goroutines,omitempty"`
	FDs        int    `json:"fds,omitempty"`
	DBSize     int64  `json:"db_bytes"`
	WALSize    int64  `json:"wal_bytes"`
	Health     string `json:"health"`
}

type soakReport struct {
	StartedAt time.Time         `json:"started_at"`
	Duration  string            `json:"duration"`
	Interval  string            `json:"interval"`
	Workers   int               `json:"workers"`
	GoVersion string            `json:"go_version"`
	OS        string            `json:"os"`
	Arch      string            `json:"arch"`
	Samples   []soakSample      `json:"samples"`
	Summary   soakSummary       `json:"summary"`
	Checks    map[string]string `json:"checks"`
}

type soakSummary struct {
	Turns           int64 `json:"turns"`
	Failures        int64 `json:"failures"`
	UsageCalls      int   `json:"usage_calls"`
	CronRuns        int   `json:"cron_runs"`
	CronFailures    int   `json:"cron_failures"`
	FinalDBSize     int64 `json:"final_db_bytes"`
	FinalWALSize    int64 `json:"final_wal_bytes"`
	FinalRSSBytes   int64 `json:"final_rss_bytes,omitempty"`
	FinalThreads    int   `json:"final_threads,omitempty"`
	FinalGoroutines int   `json:"final_goroutines,omitempty"`
	FinalFDs        int   `json:"final_fds,omitempty"`
	ElapsedSeconds  int64 `json:"elapsed_seconds"`
}

func soakEnvDuration(t *testing.T, name, fallback string) time.Duration {
	t.Helper()
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		raw = fallback
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value <= 0 {
		t.Fatalf("%s=%q is not a positive duration", name, raw)
	}
	return value
}

// TestM2ServeSoak runs the resident runtime under continuous conversations and
// samples process, database and health metrics. Set SHELTON_SOAK_DURATION to
// enable it (for example 10m locally or 72h for the release gate).
func TestM2ServeSoak(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("soak relies on Unix signals, /proc metrics and Unix sockets")
	}
	rawDuration := strings.TrimSpace(os.Getenv(soakDurationEnv))
	if rawDuration == "" {
		t.Skip("set " + soakDurationEnv + " (e.g. 10m or 72h) to run the soak")
	}
	duration, err := time.ParseDuration(rawDuration)
	if err != nil || duration < 10*time.Second {
		t.Fatalf("%s=%q must be a duration of at least 10s", soakDurationEnv, rawDuration)
	}
	interval := soakEnvDuration(t, soakIntervalEnv, "1s")
	if interval > duration {
		interval = time.Second
	}
	workers := 2
	if raw := strings.TrimSpace(os.Getenv(soakWorkersEnv)); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 16 {
			t.Fatalf("%s=%q must be an integer between 1 and 16", soakWorkersEnv, raw)
		}
		workers = parsed
	}

	home := t.TempDir()
	workspace := t.TempDir()
	provider := newSoakProvider(t)
	writeSoakConfig(t, home, workspace, provider.URL)

	binary := buildE2EBinary(t)
	if run := runE2EBinary(t, binary, home, "", "cron", "add", "soak-tick",
		"--schedule-kind", "every", "--schedule", "every 1m",
		"--prompt", "soak cron tick"); run.code != 0 {
		t.Fatalf("cron add failed (%d):\n%s", run.code, run.stderr)
	}

	socket := filepath.Join(home, "shelton.sock")
	process := startCrashServe(t, binary, home, socket)
	client := waitForCrashHealth(t, socket)

	startedAt := time.Now()
	deadline := startedAt.Add(duration)
	report := soakReport{
		StartedAt: startedAt,
		Duration:  duration.String(),
		Interval:  interval.String(),
		Workers:   workers,
		GoVersion: runtime.Version(),
		OS:        runtime.GOOS,
		Arch:      runtime.GOARCH,
		Checks:    map[string]string{},
	}

	var (
		turns    atomic.Int64
		failures atomic.Int64
	)
	workerCtx, stopWorkers := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		key := fmt.Sprintf("cli:local:soak-%d", i)
		stream, err := client.Subscribe(workerCtx, key)
		if err != nil {
			stopWorkers()
			t.Fatalf("Subscribe(%s) error = %v", key, err)
		}
		wg.Add(1)
		go func(key string, stream *localapi.Subscription) {
			defer wg.Done()
			defer stream.Close()
			for time.Now().Before(deadline) {
				turnCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				_, submitErr := client.Submit(turnCtx, key, fmt.Sprintf("soak turn %d", turns.Load()+1), false)
				cancel()
				if submitErr != nil {
					failures.Add(1)
					return
				}
				event, ok := waitSoakTurn(stream, 30*time.Second)
				if !ok || event.Status != "completed" {
					failures.Add(1)
				} else {
					turns.Add(1)
				}
				if !sleepUntil(deadline, interval) {
					return
				}
			}
		}(key, stream)
	}

	samplingDone := make(chan struct{})
	go func() {
		defer close(samplingDone)
		sampleEvery := duration / 20
		if sampleEvery < time.Second {
			sampleEvery = time.Second
		}
		if sampleEvery > 30*time.Second {
			sampleEvery = 30 * time.Second
		}
		ticker := time.NewTicker(sampleEvery)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				report.Samples = append(report.Samples, collectSoakSample(process.cmd.Process.Pid, home, client,
					time.Since(startedAt), turns.Load(), failures.Load()))
			case <-workerCtx.Done():
				return
			}
		}
	}()

	wg.Wait()
	stopWorkers()
	<-samplingDone
	report.Samples = append(report.Samples, collectSoakSample(process.cmd.Process.Pid, home, client,
		time.Since(startedAt), turns.Load(), failures.Load()))
	report.Summary.Turns = turns.Load()
	report.Summary.Failures = failures.Load()
	report.Summary.ElapsedSeconds = int64(time.Since(startedAt).Seconds())

	if failures.Load() > 0 {
		t.Errorf("soak had %d failed turns", failures.Load())
	}
	if turns.Load() == 0 {
		t.Fatal("soak completed no turns")
	}
	checkSoakHealth(t, report.Samples)
	checkSoakResources(t, report, duration)

	if err := process.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("SIGTERM serve: %v", err)
	}
	if code, waitErr := waitCrashProcess(t, process); code != 0 {
		t.Fatalf("serve exit code = %d (%v), want 0; stderr:\n%s", code, waitErr, process.stderr.String())
	}

	dbPath := filepath.Join(home, "state.db")
	finalDB, finalWAL := soakDBSizes(dbPath)
	report.Summary.FinalDBSize = finalDB
	report.Summary.FinalWALSize = finalWAL
	if finalWAL > 1<<20 {
		t.Errorf("WAL after graceful shutdown = %d bytes, want a checkpointed database", finalWAL)
	}
	if len(report.Samples) > 0 {
		last := report.Samples[len(report.Samples)-1]
		report.Summary.FinalRSSBytes = last.RSSBytes
		report.Summary.FinalThreads = last.Threads
		report.Summary.FinalGoroutines = last.Goroutines
		report.Summary.FinalFDs = last.FDs
	}

	usageRun := runE2EBinary(t, binary, home, "", "usage", "--json")
	if usageRun.code != 0 {
		t.Fatalf("usage --json failed (%d):\n%s", usageRun.code, usageRun.stderr)
	}
	var usage model.UsageSummary
	if err := json.Unmarshal([]byte(usageRun.stdout), &usage); err != nil {
		t.Fatalf("decode usage JSON: %v\n%s", err, usageRun.stdout)
	}
	report.Summary.UsageCalls = usage.Calls
	if usage.Calls < int(turns.Load()) {
		t.Errorf("usage calls = %d, want at least %d completed turns", usage.Calls, turns.Load())
	}
	if usage.Usage.InputTokens == 0 || usage.Usage.OutputTokens == 0 {
		t.Errorf("usage tokens = %+v, want non-zero totals", usage.Usage)
	}

	cronRun := runE2EBinary(t, binary, home, "", "cron", "runs", "soak-tick", "--limit", "100")
	if cronRun.code != 0 {
		t.Fatalf("cron runs failed (%d):\n%s", cronRun.code, cronRun.stderr)
	}
	report.Summary.CronRuns, report.Summary.CronFailures = countCronRuns(cronRun.stdout)
	if duration >= 2*time.Minute && report.Summary.CronRuns == 0 {
		t.Errorf("cron produced no runs after %s:\n%s", duration, cronRun.stdout)
	}
	if report.Summary.CronFailures > 0 {
		t.Errorf("cron failures = %d:\n%s", report.Summary.CronFailures, cronRun.stdout)
	}

	report.Checks["usage"] = fmt.Sprintf("%d calls >= %d turns", usage.Calls, turns.Load())
	report.Checks["cron"] = fmt.Sprintf("%d runs, %d failures", report.Summary.CronRuns, report.Summary.CronFailures)
	report.Checks["wal_checkpoint"] = fmt.Sprintf("%d bytes", finalWAL)
	if path := strings.TrimSpace(os.Getenv(soakReportEnv)); path != "" {
		writeSoakReport(t, path, report)
	}
	t.Logf("soak summary: turns=%d failures=%d usage_calls=%d cron_runs=%d db=%s wal=%d",
		turns.Load(), failures.Load(), usage.Calls, report.Summary.CronRuns,
		humanBytes(finalDB), finalWAL)
}

type soakProcStats struct {
	rss     int64
	threads int
	fds     int
}

func newSoakProvider(t *testing.T) *httptest.Server {
	t.Helper()
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		call := calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{
			"id": "chatcmpl-soak-%d",
			"model": "test-model",
			"choices": [{"index": 0, "message": {"role": "assistant", "content": "soak-ok-%d"}, "finish_reason": "stop"}],
			"usage": {"prompt_tokens": 8, "completion_tokens": 3, "total_tokens": 11}
		}`, call, call)
	}))
	t.Cleanup(server.Close)
	return server
}

func writeSoakConfig(t *testing.T, home, workspace, baseURL string) {
	t.Helper()
	content := fmt.Sprintf(`config_version: 1
model:
  default: local/test-model
providers:
  local:
    type: openai_chat
    base_url: %q
    api_key_env: E2E_API_KEY
agent:
  workspace: %q
logging:
  level: info
  format: text
  file: '${SHELTON_HOME}/logs/shelton.log'
  audit_file: '${SHELTON_HOME}/logs/audit.jsonl'
gateway:
  enabled: false
`, baseURL, workspace)
	writeE2EFile(t, filepath.Join(home, "config.yaml"), content, 0o600)
	writeE2EFile(t, filepath.Join(home, ".env"), "E2E_API_KEY="+e2eAPIKey+"\n", 0o600)
}

func waitSoakTurn(stream *localapi.Subscription, timeout time.Duration) (model.Event, bool) {
	deadline := time.After(timeout)
	for {
		select {
		case event, ok := <-stream.Events():
			if !ok {
				return model.Event{}, false
			}
			if event.Type == model.EventTurnFinished {
				return event, true
			}
		case <-deadline:
			return model.Event{}, false
		}
	}
}

func sleepUntil(deadline time.Time, interval time.Duration) bool {
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return false
	}
	if interval > remaining {
		time.Sleep(remaining)
		return false
	}
	time.Sleep(interval)
	return time.Now().Before(deadline)
}

func collectSoakSample(pid int, home string, client *localapi.Client, elapsed time.Duration,
	turns, failures int64) soakSample {
	sample := soakSample{
		ElapsedMS: elapsed.Milliseconds(),
		Turns:     turns,
		Failures:  failures,
		Health:    "unknown",
	}
	sample.DBSize, sample.WALSize = soakDBSizes(filepath.Join(home, "state.db"))
	if stats, ok := readSoakProcStats(pid); ok {
		sample.RSSBytes = stats.rss
		sample.Threads = stats.threads
		sample.FDs = stats.fds
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	report, err := client.HealthReport(ctx)
	if err != nil {
		sample.Health = "error: " + err.Error()
	} else {
		sample.Health = report.Status
		sample.Goroutines = healthGoroutines(report)
	}
	return sample
}

func healthGoroutines(report localapi.HealthReport) int {
	for _, check := range report.Checks {
		if check.Name != "runtime" {
			continue
		}
		value, ok := strings.CutPrefix(check.Detail, "goroutines ")
		if !ok {
			return 0
		}
		count, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil {
			return 0
		}
		return count
	}
	return 0
}

func soakDBSizes(path string) (db, wal int64) {
	if info, err := os.Stat(path); err == nil {
		db = info.Size()
	}
	if info, err := os.Stat(path + "-wal"); err == nil {
		wal = info.Size()
	}
	return db, wal
}

func readSoakProcStats(pid int) (soakProcStats, bool) {
	if pid <= 0 || runtime.GOOS != "linux" {
		return soakProcStats{}, false
	}
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return soakProcStats{}, false
	}
	var stats soakProcStats
	for _, line := range strings.Split(string(data), "\n") {
		if value, ok := strings.CutPrefix(line, "VmRSS:"); ok {
			fields := strings.Fields(value)
			if len(fields) > 0 {
				kb, _ := strconv.ParseInt(fields[0], 10, 64)
				stats.rss = kb << 10
			}
		}
		if value, ok := strings.CutPrefix(line, "Threads:"); ok {
			stats.threads, _ = strconv.Atoi(strings.TrimSpace(value))
		}
	}
	if entries, err := os.ReadDir(fmt.Sprintf("/proc/%d/fd", pid)); err == nil {
		stats.fds = len(entries)
	}
	return stats, stats.threads > 0
}

func checkSoakHealth(t *testing.T, samples []soakSample) {
	t.Helper()
	for _, sample := range samples {
		if sample.Health != "ok" {
			t.Errorf("health at %d ms = %q, want ok", sample.ElapsedMS, sample.Health)
		}
	}
}

func checkSoakResources(t *testing.T, report soakReport, duration time.Duration) {
	t.Helper()
	samples := report.Samples
	if len(samples) < 3 {
		t.Log("too few samples for resource trend checks")
		return
	}
	warmup := duration / 4
	if warmup < time.Second {
		warmup = time.Second
	}
	baseline := samples[0]
	for _, sample := range samples {
		if time.Duration(sample.ElapsedMS)*time.Millisecond >= warmup {
			baseline = sample
			break
		}
	}
	final := samples[len(samples)-1]
	if !strings.Contains(final.Health, "ok") {
		return
	}
	if baseline.Threads > 0 && final.Threads > baseline.Threads+32 {
		t.Errorf("threads grew from %d to %d over %s", baseline.Threads, final.Threads, duration)
	}
	if baseline.FDs > 0 && final.FDs > baseline.FDs+32 {
		t.Errorf("file descriptors grew from %d to %d over %s", baseline.FDs, final.FDs, duration)
	}
	if baseline.Goroutines > 0 && final.Goroutines > baseline.Goroutines+64 {
		t.Errorf("goroutines grew from %d to %d over %s", baseline.Goroutines, final.Goroutines, duration)
	}
	rssSlack := int64(256 << 20)
	if duration >= 6*time.Hour {
		rssSlack = 512 << 20
	}
	if baseline.RSSBytes > 0 && final.RSSBytes > baseline.RSSBytes+rssSlack {
		t.Errorf("RSS grew from %s to %s over %s", humanBytes(baseline.RSSBytes),
			humanBytes(final.RSSBytes), duration)
	}
	turnsInWindow := final.Turns - baseline.Turns
	dbGrowth := final.DBSize - baseline.DBSize
	if turnsInWindow > 0 && dbGrowth > 0 && dbGrowth/turnsInWindow > 256<<10 {
		t.Errorf("database grew %s over %d turns (%s/turn), want < 256 KiB/turn",
			humanBytes(dbGrowth), turnsInWindow, humanBytes(dbGrowth/turnsInWindow))
	}
}

func countCronRuns(output string) (runs, failures int) {
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		switch fields[1] {
		case "success":
			runs++
		case "error", "timeout", "interrupted":
			runs++
			failures++
		case "missed", "skipped_overlap":
			// A missed tick means the scheduler fell behind; overlap means one
			// run outlived the 1m interval. Both are soak failures even though
			// they are expected states during a real backlog.
			failures++
		}
	}
	return runs, failures
}

func writeSoakReport(t *testing.T, path string, report soakReport) {
	t.Helper()
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		t.Fatalf("marshal soak report: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("create soak report dir: %v", err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		t.Fatalf("write soak report: %v", err)
	}
	t.Logf("soak report written to %s", path)
}

func humanBytes(value int64) string {
	const unit = 1024
	if value < unit {
		return fmt.Sprintf("%d B", value)
	}
	div, exp := int64(unit), 0
	for n := value / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(value)/float64(div), "KMGTPE"[exp])
}
