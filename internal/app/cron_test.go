package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"shelton/internal/app/agentops"
	"shelton/internal/app/kernel"
	"shelton/internal/config"
	"shelton/internal/cron"
	"shelton/internal/model"
	"shelton/internal/policy"
)

func newTestCronExecutor(t *testing.T, runtime *Runtime) *cronExecutor {
	t.Helper()
	broker, err := newCronApprovalBroker(runtime.Config(), runtime.Logger(), nil)
	if err != nil {
		t.Fatalf("newCronApprovalBroker() error = %v", err)
	}
	return &cronExecutor{
		Cfg:       runtime.Config(),
		Paths:     runtime.Paths(),
		Store:     runtime.store,
		Router:    runtime.router,
		Skills:    runtime.skills,
		Approvals: broker,
		Logger:    runtime.Logger(),
	}
}

func TestCronExecutorScriptMode(t *testing.T) {
	home := t.TempDir()
	writeChatConfig(t, home, "http://127.0.0.1:1")
	runtime := openTestRuntime(t, home)
	executor := newTestCronExecutor(t, runtime)

	workdir := t.TempDir()
	job := model.CronJob{
		ID:      "job-script",
		Script:  `printf 'cwd:%s\n' "$PWD"; printf marker > ran.txt`,
		Workdir: workdir,
	}
	execution, err := executor.Execute(context.Background(), job, "run-1")
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if execution.SessionID != "" {
		t.Errorf("script run session id = %q, want empty", execution.SessionID)
	}
	if !strings.Contains(execution.Output, "cwd:"+workdir) {
		t.Errorf("output = %q, want workdir %q", execution.Output, workdir)
	}
	if data, err := os.ReadFile(filepath.Join(workdir, "ran.txt")); err != nil || string(data) != "marker" {
		t.Errorf("script side effect = %q, %v", data, err)
	}

	// A nonzero exit reports stderr so the run history explains the failure.
	job.Script = `printf 'boom' >&2; exit 3`
	if _, err := executor.Execute(context.Background(), job, "run-2"); err == nil ||
		!strings.Contains(err.Error(), "boom") {
		t.Fatalf("nonzero script error = %v, want stderr", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := executor.Execute(ctx, job, "run-3"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Execute() error = %v, want context.Canceled", err)
	}
}

func TestCronExecutorAgentModeCreatesCronSession(t *testing.T) {
	home := t.TempDir()
	server := newFakeChatServer(t)
	writeChatConfig(t, home, server.URL)
	runtime := openTestRuntime(t, home)
	executor := newTestCronExecutor(t, runtime)

	workdir := t.TempDir()
	execution, err := executor.Execute(context.Background(), model.CronJob{
		ID:      "job-agent",
		Prompt:  "summarize the day",
		Workdir: workdir,
	}, "run-1")
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if execution.SessionID == "" || execution.Output != "reply-1" {
		t.Fatalf("execution = %+v", execution)
	}

	session, err := runtime.store.GetSession(context.Background(), execution.SessionID)
	if err != nil {
		t.Fatalf("GetSession() error = %v", err)
	}
	if session.Source != model.SourceCron {
		t.Errorf("session source = %q, want cron", session.Source)
	}
	conversation, err := runtime.store.GetConversation(context.Background(), session.ConversationID)
	if err != nil {
		t.Fatalf("GetConversation() error = %v", err)
	}
	if conversation.Kind != model.ConversationCron {
		t.Errorf("conversation kind = %q, want cron", conversation.Kind)
	}
	messages, err := runtime.store.Messages(context.Background(), execution.SessionID)
	if err != nil {
		t.Fatalf("Messages() error = %v", err)
	}
	if len(messages) != 2 || messages[0].Text() != "summarize the day" ||
		messages[1].Role != model.RoleAssistant || messages[1].Text() != "reply-1" {
		t.Fatalf("messages = %#v", messages)
	}

	requests := server.captured()
	if len(requests) != 1 {
		t.Fatalf("provider requests = %d, want 1", len(requests))
	}
	sawSystem := false
	for _, message := range requests[0] {
		if message.Role == "system" && strings.TrimSpace(message.Content) != "" {
			sawSystem = true
		}
		if message.Role == "user" && message.Content != "summarize the day" {
			t.Errorf("user message = %q", message.Content)
		}
	}
	if !sawSystem {
		t.Error("provider request has no system prompt")
	}
}

func TestCronExecutorInjectsSkills(t *testing.T) {
	home := t.TempDir()
	server := newFakeChatServer(t)
	writeChatConfig(t, home, server.URL)
	skillDir := filepath.Join(home, "skills", "greeter")
	if err := os.MkdirAll(skillDir, 0o700); err != nil {
		t.Fatalf("mkdir skill: %v", err)
	}
	skillBody := "Always greet the user in French."
	skill := "---\nname: greeter\ndescription: Greets in French\n---\n# Greeter\n" + skillBody + "\n"
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(skill), 0o600); err != nil {
		t.Fatalf("write skill: %v", err)
	}
	runtime := openTestRuntime(t, home)
	executor := newTestCronExecutor(t, runtime)

	if _, err := executor.Execute(context.Background(), model.CronJob{
		ID:      "job-skill",
		Prompt:  "say hi",
		Skills:  []string{"greeter"},
		Workdir: t.TempDir(),
	}, "run-1"); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	requests := server.captured()
	if len(requests) != 1 {
		t.Fatalf("provider requests = %d, want 1", len(requests))
	}
	var user string
	for _, message := range requests[0] {
		if message.Role == "user" {
			user = message.Content
		}
	}
	for _, want := range []string{"procedural guidance", `<skill name="greeter">`, skillBody, "Task:\nsay hi"} {
		if !strings.Contains(user, want) {
			t.Errorf("user message is missing %q:\n%s", want, user)
		}
	}
}

func TestCronExecutorMissingSkillFailsBeforeSession(t *testing.T) {
	home := t.TempDir()
	writeChatConfig(t, home, "http://127.0.0.1:1")
	runtime := openTestRuntime(t, home)
	executor := newTestCronExecutor(t, runtime)

	_, err := executor.Execute(context.Background(), model.CronJob{
		ID: "job-missing", Prompt: "task", Skills: []string{"no-such-skill"},
	}, "run-1")
	if !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("Execute() error = %v, want invalid input", err)
	}
}

func TestCronExecutorBuildToolsExcludesCronAutomation(t *testing.T) {
	home := t.TempDir()
	writeChatConfig(t, home, "http://127.0.0.1:1")
	runtime := openTestRuntime(t, home)
	executor := newTestCronExecutor(t, runtime)

	set, cleanup, err := executor.BuildTools(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("buildTools() error = %v", err)
	}
	defer cleanup()
	names := set.Names()
	present := make(map[string]bool, len(names))
	for _, name := range names {
		present[name] = true
	}
	for _, excluded := range []string{"cronjob", "memory"} {
		if present[excluded] {
			t.Errorf("cron tool set includes %q", excluded)
		}
	}
	for _, included := range []string{"terminal", "read_file", "write_file", "search_files", "skills_list", "skill_view", "session_search"} {
		if !present[included] {
			t.Errorf("cron tool set is missing %q: %v", included, names)
		}
	}
}

func TestCronExecutorRejectsUnsupportedBackend(t *testing.T) {
	home := t.TempDir()
	writeChatConfig(t, home, "http://127.0.0.1:1")
	runtime := openTestRuntime(t, home)
	executor := newTestCronExecutor(t, runtime)
	executor.Cfg.Terminal.Backend = "firecracker"
	_, err := executor.Execute(context.Background(), model.CronJob{
		ID: "job-unsupported", Prompt: "task", Workdir: t.TempDir(),
	}, "run-1")
	if !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("Execute() error = %v, want invalid input", err)
	}
}

func TestCronHeadlessPolicyComesFromPolicyEvaluator(t *testing.T) {
	cfg := &config.Config{Approvals: config.ApprovalsConfig{
		CronMode:         "",
		CommandAllowlist: []string{"chmod 777 file"},
	}}
	deny := agentops.ApprovalPolicyEvaluatorFromConfig(cfg)
	req := policy.PolicyRequest{
		Scope:      policy.ExecutionScope{SessionID: "cron", Headless: true},
		ToolCallID: "call-1", ToolName: "terminal", Toolset: "core",
		Descriptor: policy.Descriptor{Capabilities: []policy.Capability{{Name: "shell.exec", ResourceKind: "command", Operation: "execute"}}, SideEffect: true},
		Resources:  policy.Resources{Command: "chmod 777 file", Cwd: "/workspace"},
		Backend:    policy.HostBackend(), RequestHash: "test",
	}
	constraints, err := deny.Evaluate(context.Background(), req)
	if err != nil || len(constraints) != 1 || constraints[0].Kind != policy.ConstraintDeny {
		t.Fatalf("default cron policy = %+v err=%v, want deny", constraints, err)
	}
	safeReq := req
	safeReq.Resources.Command = "echo ok"
	constraints, err = deny.Evaluate(context.Background(), safeReq)
	if err != nil || len(constraints) != 0 {
		t.Fatalf("safe cron policy = %+v err=%v, want no override", constraints, err)
	}

	cfg.Approvals.CronMode = "allow_safe"
	allowSafe := agentops.ApprovalPolicyEvaluatorFromConfig(cfg)
	constraints, err = allowSafe.Evaluate(context.Background(), req)
	if err != nil || len(constraints) != 1 || constraints[0].Kind != policy.ConstraintAllow || !constraints[0].WaiveApproval {
		t.Fatalf("allow_safe policy = %+v err=%v, want waivable allow", constraints, err)
	}

	// The approval service itself carries no cron mode or allowlist.
	broker, err := newCronApprovalBroker(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), nil)
	if err != nil || broker == nil {
		t.Fatalf("newCronApprovalBroker() = %v, %v", broker, err)
	}
}

type cronDelivery struct {
	Platform string
	ChatID   string
	ThreadID string
	Text     string
}

type recordingCronDeliverer struct {
	mu    sync.Mutex
	calls []cronDelivery
	done  chan cronDelivery
}

func newRecordingCronDeliverer() *recordingCronDeliverer {
	return &recordingCronDeliverer{done: make(chan cronDelivery, 4)}
}

func (d *recordingCronDeliverer) Deliver(_ context.Context, platform, chatID, threadID, text string) error {
	call := cronDelivery{Platform: platform, ChatID: chatID, ThreadID: threadID, Text: text}
	d.mu.Lock()
	d.calls = append(d.calls, call)
	d.mu.Unlock()
	d.done <- call
	return nil
}

func (d *recordingCronDeliverer) snapshot() []cronDelivery {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]cronDelivery(nil), d.calls...)
}

func TestStartCronDisabledAndScriptDelivery(t *testing.T) {
	home := t.TempDir()
	writeChatConfig(t, home, "http://127.0.0.1:1")
	runtime := openTestRuntime(t, home)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	originalSettings := runtime.settings()
	disabledCfg := originalSettings.Config()
	disabledCfg.Cron.Enabled = false
	runtime.publishSettings(kernel.NewSettings(disabledCfg, originalSettings.Env(), originalSettings.Revision+1,
		originalSettings.StartedAt, time.Now().UTC()))
	engine, err := startCron(ctx, runtime, nil)
	if err != nil || engine != nil {
		t.Fatalf("disabled startCron() = %v, %v", engine, err)
	}
	runtime.publishSettings(originalSettings)

	job, err := runtime.cronService.Create(ctx, cron.CreateRequest{
		Name:         "delivery script",
		ScheduleKind: model.CronScheduleEvery,
		ScheduleExpr: "every 1h",
		Script:       "printf 'cron-delivery\\n'",
		Workdir:      t.TempDir(),
		Delivery:     &model.CronDelivery{Platform: "telegram", ChatID: "42", ThreadID: "7"},
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if _, err := runtime.cronService.RunNow(ctx, job.ID); err != nil {
		t.Fatalf("RunNow() error = %v", err)
	}

	deliverer := newRecordingCronDeliverer()
	engine, err = startCron(ctx, runtime, deliverer)
	if err != nil {
		t.Fatalf("startCron() error = %v", err)
	}
	if engine == nil {
		t.Fatal("enabled startCron() returned nil engine")
	}
	defer func() {
		if err := stopCron(engine); err != nil {
			t.Errorf("stopCron() error = %v", err)
		}
	}()

	var delivery cronDelivery
	select {
	case delivery = <-deliverer.done:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for cron delivery")
	}
	if delivery.Platform != "telegram" || delivery.ChatID != "42" || delivery.ThreadID != "7" {
		t.Errorf("delivery target = %+v", delivery)
	}
	if !strings.Contains(delivery.Text, "cron-delivery") {
		t.Errorf("delivery text = %q", delivery.Text)
	}

	runs, err := runtime.store.CronRuns(ctx, job.ID, 10)
	if err != nil {
		t.Fatalf("CronRuns() error = %v", err)
	}
	if len(runs) != 1 || runs[0].Status != model.CronRunSuccess ||
		!strings.Contains(runs[0].Output, "cron-delivery") {
		t.Fatalf("runs = %+v", runs)
	}
	loaded, err := runtime.cronService.Get(ctx, job.ID)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if loaded.LastStatus != string(model.CronRunSuccess) || loaded.LastRunAt.IsZero() {
		t.Errorf("job last result = %+v", loaded)
	}
	if len(deliverer.snapshot()) != 1 {
		t.Errorf("delivery calls = %+v", deliverer.snapshot())
	}
}
