package app

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"shelton/internal/config"
	"shelton/internal/model"
	"shelton/internal/provider"
	"shelton/internal/store/sqlite"
)

func doctorProfile(t *testing.T) (string, config.Paths) {
	t.Helper()
	home := t.TempDir()
	paths, err := config.ResolvePaths(config.PathOptions{Home: home})
	if err != nil {
		t.Fatalf("resolve paths: %v", err)
	}
	if err := paths.EnsureDirs(); err != nil {
		t.Fatalf("ensure dirs: %v", err)
	}
	return home, paths
}

func findDoctorCheck(t *testing.T, report DoctorReport, name string) DoctorCheck {
	t.Helper()
	for _, check := range report.Checks {
		if check.Name == name {
			return check
		}
	}
	t.Fatalf("doctor check %q not found in %+v", name, report.Checks)
	return DoctorCheck{}
}

func TestRunDoctorHealthyProfile(t *testing.T) {
	home, paths := doctorProfile(t)
	store, err := sqlite.Open(context.Background(), paths.StateDB())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	report, err := RunDoctor(context.Background(), DoctorOptions{Home: home})
	if err != nil {
		t.Fatalf("RunDoctor() error = %v", err)
	}
	if report.Profile != "default" {
		t.Errorf("profile = %q, want default", report.Profile)
	}
	for _, name := range []string{"profile", "config", "secrets", "database", "migrations", "lock", "disk", "capacity", "provider"} {
		_ = findDoctorCheck(t, report, name)
	}
	if check := findDoctorCheck(t, report, "database"); check.Status != DoctorOK {
		t.Errorf("database check = %+v, want ok", check)
	}
	if check := findDoctorCheck(t, report, "migrations"); check.Status != DoctorOK {
		t.Errorf("migrations check = %+v, want ok", check)
	}
	if check := findDoctorCheck(t, report, "lock"); check.Status != DoctorOK {
		t.Errorf("lock check = %+v, want ok", check)
	}
	if report.HasErrors() {
		t.Errorf("healthy profile has errors: %+v", report.Checks)
	}
}

func TestRunDoctorModelMetadata(t *testing.T) {
	home, paths := doctorProfile(t)
	configText := `config_version: 1
model:
  default: local/test-model
  metadata:
    local/test-model:
      context_window: 200000
      max_output_tokens: 64000
  pricing:
    local/test-model:
      input_per_million: 1
      output_per_million: 2
providers:
  local:
    type: openai_chat
    base_url: http://127.0.0.1:1/v1
`
	if err := os.WriteFile(paths.ConfigFile(), []byte(configText), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	report, err := RunDoctor(context.Background(), DoctorOptions{Home: home})
	if err != nil {
		t.Fatalf("RunDoctor() error = %v", err)
	}
	check := findDoctorCheck(t, report, "model")
	if check.Status != DoctorOK {
		t.Fatalf("model check = %+v", check)
	}
	for _, want := range []string{"source=config", "context=200000", "output=64000"} {
		if !strings.Contains(check.Detail, want) {
			t.Errorf("model detail = %q, want %q", check.Detail, want)
		}
	}
	if report.HasErrors() {
		t.Errorf("configured model has errors: %+v", report.Checks)
	}
}

func TestProbeProviderResponseAcceptsReasoningOnly(t *testing.T) {
	message := model.AssistantMessage("")
	message.Reasoning = &model.Reasoning{Text: "thinking"}
	events := make(chan provider.Event, 2)
	events <- provider.Event{Type: provider.EventReasoningDelta, Text: "thinking"}
	events <- provider.Event{Type: provider.EventCompleted, Message: &message}
	close(events)
	if err := probeProviderResponse(events); err != nil {
		t.Fatalf("probeProviderResponse: %v", err)
	}

	empty := make(chan provider.Event, 1)
	empty <- provider.Event{Type: provider.EventCompleted, Message: &model.Message{Role: model.RoleAssistant}}
	close(empty)
	if err := probeProviderResponse(empty); err == nil {
		t.Fatal("empty completion should fail")
	}
}

func TestRunDoctorFlagsInsecureEnvPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not report Unix permission bits")
	}
	home, paths := doctorProfile(t)
	store, err := sqlite.Open(context.Background(), paths.StateDB())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	if err := os.WriteFile(paths.EnvFile(), []byte("TELEGRAM_BOT_TOKEN=fake\n"), 0o600); err != nil {
		t.Fatalf("write .env: %v", err)
	}
	if err := os.Chmod(paths.EnvFile(), 0o644); err != nil {
		t.Fatalf("chmod .env: %v", err)
	}

	report, err := RunDoctor(context.Background(), DoctorOptions{Home: home})
	if err != nil {
		t.Fatalf("RunDoctor() error = %v", err)
	}
	check := findDoctorCheck(t, report, "secrets")
	if check.Status != DoctorError || !strings.Contains(check.Detail, "0600") {
		t.Errorf("secrets check = %+v, want an 0600 error", check)
	}
	if !report.HasErrors() {
		t.Error("insecure .env did not fail the report")
	}
}

func TestRunDoctorDetectsCorruptDatabase(t *testing.T) {
	home, paths := doctorProfile(t)
	if err := os.WriteFile(paths.StateDB(), []byte("not a sqlite database"), 0o600); err != nil {
		t.Fatalf("write corrupt database: %v", err)
	}
	report, err := RunDoctor(context.Background(), DoctorOptions{Home: home})
	if err != nil {
		t.Fatalf("RunDoctor() error = %v", err)
	}
	check := findDoctorCheck(t, report, "database")
	if check.Status != DoctorError || !strings.Contains(check.Detail, "integrity") {
		t.Errorf("database check = %+v, want integrity error", check)
	}
	if !report.HasErrors() {
		t.Error("corrupt database did not fail the report")
	}
	for _, candidate := range report.Checks {
		if candidate.Name == "migrations" {
			t.Errorf("migrations check should be skipped for a corrupt database: %+v", candidate)
		}
	}
}

func TestRunDoctorMissingDatabaseIsWarning(t *testing.T) {
	home, _ := doctorProfile(t)
	report, err := RunDoctor(context.Background(), DoctorOptions{Home: home})
	if err != nil {
		t.Fatalf("RunDoctor() error = %v", err)
	}
	check := findDoctorCheck(t, report, "database")
	if check.Status != DoctorWarn {
		t.Errorf("database check = %+v, want warn", check)
	}
	if report.HasErrors() {
		t.Errorf("missing fresh database should not fail: %+v", report.Checks)
	}
}

func TestRunDoctorReportsRunningLock(t *testing.T) {
	home, paths := doctorProfile(t)
	lock, err := acquireProfileLock(paths, "test")
	if err != nil {
		t.Fatalf("acquire lock: %v", err)
	}
	defer func() { _ = lock.Close() }()

	report, err := RunDoctor(context.Background(), DoctorOptions{Home: home})
	if err != nil {
		t.Fatalf("RunDoctor() error = %v", err)
	}
	check := findDoctorCheck(t, report, "lock")
	if check.Status != DoctorOK || !strings.Contains(check.Detail, "pid") {
		t.Errorf("lock check = %+v, want running pid", check)
	}
}

func TestRunDoctorContinuesAfterConfigError(t *testing.T) {
	home, paths := doctorProfile(t)
	store, err := sqlite.Open(context.Background(), paths.StateDB())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte("model: [\n"), 0o600); err != nil {
		t.Fatalf("write invalid config: %v", err)
	}
	report, err := RunDoctor(context.Background(), DoctorOptions{Home: home})
	if err != nil {
		t.Fatalf("RunDoctor() error = %v", err)
	}
	if check := findDoctorCheck(t, report, "config"); check.Status != DoctorError {
		t.Errorf("config check = %+v, want error", check)
	}
	if check := findDoctorCheck(t, report, "database"); check.Status != DoctorOK {
		t.Errorf("database check = %+v, want ok despite config error", check)
	}
}

func TestRunDoctorDiskThresholdsWithInjectedFreeSpace(t *testing.T) {
	home, _ := doctorProfile(t)
	cases := []struct {
		name   string
		free   int64
		status string
	}{
		{name: "error", free: doctorDiskErrorBytes - 1, status: DoctorError},
		{name: "warn", free: doctorDiskWarnBytes - 1, status: DoctorWarn},
		{name: "ok", free: doctorDiskWarnBytes, status: DoctorOK},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			report, err := RunDoctor(context.Background(), DoctorOptions{
				Home: home,
				diskFree: func(string) (int64, error) {
					return test.free, nil
				},
			})
			if err != nil {
				t.Fatalf("RunDoctor() error = %v", err)
			}
			check := findDoctorCheck(t, report, "disk")
			if check.Status != test.status {
				t.Errorf("disk check = %+v, want %s", check, test.status)
			}
		})
	}
}

func TestRunDoctorCapacityReportsManagedData(t *testing.T) {
	home, paths := doctorProfile(t)
	store, err := sqlite.Open(context.Background(), paths.StateDB())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	artifactPath := filepath.Join(paths.ArtifactsDir(), "conv", "turn", "out.txt")
	if err := os.MkdirAll(filepath.Dir(artifactPath), 0o700); err != nil {
		t.Fatalf("create artifact dir: %v", err)
	}
	if err := os.WriteFile(artifactPath, []byte(strings.Repeat("a", 4096)), 0o600); err != nil {
		t.Fatalf("write artifact: %v", err)
	}
	checkpointPath := filepath.Join(paths.CheckpointDir(), "workspace", "snapshot")
	if err := os.MkdirAll(filepath.Dir(checkpointPath), 0o700); err != nil {
		t.Fatalf("create checkpoint dir: %v", err)
	}
	if err := os.WriteFile(checkpointPath, []byte(strings.Repeat("b", 2048)), 0o600); err != nil {
		t.Fatalf("write checkpoint: %v", err)
	}
	auditPath := filepath.Join(paths.LogsDir(), "audit-2026-12-01.jsonl")
	if err := os.WriteFile(auditPath, []byte(strings.Repeat("c", 1024)), 0o600); err != nil {
		t.Fatalf("write audit file: %v", err)
	}

	report, err := RunDoctor(context.Background(), DoctorOptions{
		Home:              home,
		capacityWarnBytes: 1 << 40,
	})
	if err != nil {
		t.Fatalf("RunDoctor() error = %v", err)
	}
	check := findDoctorCheck(t, report, "capacity")
	if check.Status != DoctorOK {
		t.Errorf("capacity check = %+v, want ok", check)
	}
	for _, want := range []string{"db ", "artifacts ", "attachments ", "audit ", "checkpoints ", "total ", "largest dir"} {
		if !strings.Contains(check.Detail, want) {
			t.Errorf("capacity detail %q missing %q", check.Detail, want)
		}
	}
	for _, kept := range []string{artifactPath, checkpointPath, auditPath} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("doctor removed %s: %v", kept, err)
		}
	}
}

func TestRunDoctorCapacityWarnsWithoutDeleting(t *testing.T) {
	home, paths := doctorProfile(t)
	artifactPath := filepath.Join(paths.ArtifactsDir(), "conv", "turn", "out.txt")
	if err := os.MkdirAll(filepath.Dir(artifactPath), 0o700); err != nil {
		t.Fatalf("create artifact dir: %v", err)
	}
	if err := os.WriteFile(artifactPath, []byte("data"), 0o600); err != nil {
		t.Fatalf("write artifact: %v", err)
	}

	report, err := RunDoctor(context.Background(), DoctorOptions{
		Home:              home,
		capacityWarnBytes: 1,
	})
	if err != nil {
		t.Fatalf("RunDoctor() error = %v", err)
	}
	check := findDoctorCheck(t, report, "capacity")
	if check.Status != DoctorWarn || !strings.Contains(check.Detail, "warning threshold") {
		t.Errorf("capacity check = %+v, want warn over threshold", check)
	}
	if _, err := os.Stat(artifactPath); err != nil {
		t.Errorf("doctor removed %s: %v", artifactPath, err)
	}
	if report.HasErrors() {
		t.Errorf("capacity warning should not fail the report: %+v", report.Checks)
	}
}

func TestRunDoctorDiskProbeFailureSkips(t *testing.T) {
	home, _ := doctorProfile(t)
	report, err := RunDoctor(context.Background(), DoctorOptions{
		Home: home,
		diskFree: func(string) (int64, error) {
			return 0, os.ErrPermission
		},
	})
	if err != nil {
		t.Fatalf("RunDoctor() error = %v", err)
	}
	if check := findDoctorCheck(t, report, "disk"); check.Status != DoctorSkip {
		t.Errorf("disk check = %+v, want skip", check)
	}
}
