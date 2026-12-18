package app

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"shelton/internal/app/agentops"
	"shelton/internal/app/toolruntime"
	"strings"
	"testing"
	"time"

	"shelton/internal/config"
	"shelton/internal/model"
	"shelton/internal/tool"
)

func TestWorkspacePolicyResolve(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "workspace")
	projects := filepath.Join(base, "projects")
	project := filepath.Join(projects, "alpha")
	nested := filepath.Join(project, "sub")
	outside := filepath.Join(base, "outside")
	file := filepath.Join(root, "file.txt")
	for _, dir := range []string{root, project, nested, outside} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}

	policy, err := agentops.NewWorkspacePolicy(&config.Config{Agent: config.AgentConfig{
		Workspace:      root,
		WorkspaceRoots: []string{projects},
	}})
	if err != nil {
		t.Fatalf("agentops.NewWorkspacePolicy: %v", err)
	}
	wantRoot, _ := filepath.EvalSymlinks(root)
	if policy.Default() != wantRoot {
		t.Fatalf("default = %q, want %q", policy.Default(), wantRoot)
	}

	cases := []struct {
		name      string
		requested string
		want      string
		wantErr   bool
	}{
		{name: "empty selects default", requested: "", want: wantRoot},
		{name: "default root", requested: root, want: wantRoot},
		{name: "allowlisted root", requested: project, want: project},
		{name: "subdirectory of allowed root", requested: nested, want: nested},
		{name: "outside every root", requested: outside, wantErr: true},
		{name: "relative path", requested: "relative/dir", wantErr: true},
		{name: "missing directory", requested: filepath.Join(base, "missing"), wantErr: true},
		{name: "regular file", requested: file, wantErr: true},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got, err := policy.Resolve(testCase.requested)
			if testCase.wantErr {
				if err == nil {
					t.Fatalf("Resolve(%q) = %q, want error", testCase.requested, got)
				}
				if !model.IsCode(err, model.CodeInvalidInput) {
					t.Fatalf("Resolve(%q) error code = %v, want invalid input", testCase.requested, model.CodeOf(err))
				}
				return
			}
			if err != nil {
				t.Fatalf("Resolve(%q): %v", testCase.requested, err)
			}
			if !agentops.SameWorkspace(got, testCase.want) {
				t.Fatalf("Resolve(%q) = %q, want %q", testCase.requested, got, testCase.want)
			}
		})
	}
}

// TestWorkspacePolicySymlinkEscape proves the containment check runs on the
// resolved target: a symlink inside an allowed root cannot select a directory
// outside it, while a symlinked alias of an allowed root is accepted.
func TestWorkspacePolicySymlinkEscape(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "workspace")
	outside := filepath.Join(base, "outside")
	for _, dir := range []string{root, outside} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
	}
	policy, err := agentops.NewWorkspacePolicy(&config.Config{Agent: config.AgentConfig{Workspace: root}})
	if err != nil {
		t.Fatalf("agentops.NewWorkspacePolicy: %v", err)
	}

	escape := filepath.Join(root, "escape")
	if err := os.Symlink(outside, escape); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if got, err := policy.Resolve(escape); err == nil {
		t.Fatalf("Resolve(escape) = %q, want rejection", got)
	}

	alias := filepath.Join(base, "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	resolved, err := policy.Resolve(alias)
	if err != nil {
		t.Fatalf("Resolve(alias): %v", err)
	}
	if !agentops.SameWorkspace(resolved, root) {
		t.Fatalf("Resolve(alias) = %q, want %q", resolved, root)
	}
}

func writeWorkspaceTestConfig(t *testing.T, home, baseURL, workspace string, roots []string) {
	t.Helper()
	quoted := make([]string, len(roots))
	for i, root := range roots {
		quoted[i] = fmt.Sprintf("%q", root)
	}
	content := fmt.Sprintf(`config_version: 1
model:
  default: local/test-model
providers:
  local:
    type: openai_chat
    base_url: %q
agent:
  workspace: %q
  workspace_roots: [%s]
approvals:
  mode: off
`, baseURL, workspace, strings.Join(quoted, ", "))
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
}

func runTerminal(t *testing.T, managed *runtimeSession, command string) string {
	t.Helper()
	if managed == nil || managed.state.Stack() == nil || managed.state.Stack().(*toolruntime.Stack).Set == nil {
		t.Fatal("session has no tool stack")
	}
	result, err := managed.state.Stack().(*toolruntime.Stack).Set.Execute(context.Background(), tool.Call{
		ID:        "call-workspace",
		Name:      "terminal",
		Arguments: json.RawMessage(fmt.Sprintf(`{"command":%q}`, command)),
	})
	if err != nil {
		t.Fatalf("terminal %q: %v", command, err)
	}
	if result.IsError {
		t.Fatalf("terminal %q failed: %s", command, result.Content)
	}
	return result.Content
}

// TestRuntimePerSessionWorkspace covers the Hermes-style model: one runtime
// serves sessions rooted in different directories; the cwd is persisted with
// the conversation, follows NewSession, survives a runtime restart, and is
// fixed once the session exists.
func TestRuntimePerSessionWorkspace(t *testing.T) {
	home := t.TempDir()
	defaultWorkspace := filepath.Join(home, "default")
	projects := filepath.Join(home, "projects")
	projectA := filepath.Join(projects, "alpha")
	projectB := filepath.Join(projects, "beta")
	subdir := filepath.Join(projectA, "sub")
	for _, dir := range []string{defaultWorkspace, projectA, projectB, subdir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	outside := t.TempDir()

	fake := newFakeChatServer(t)
	writeWorkspaceTestConfig(t, home, fake.URL, defaultWorkspace, []string{projects})
	runtime := openTestRuntime(t, home)
	ctx := context.Background()

	statusA, err := runtime.OpenSession(ctx, "cli:local:alpha", projectA)
	if err != nil {
		t.Fatalf("OpenSession(alpha): %v", err)
	}
	resolvedA, _ := filepath.EvalSymlinks(projectA)
	if !agentops.SameWorkspace(statusA.Workspace, resolvedA) {
		t.Fatalf("alpha workspace = %q, want %q", statusA.Workspace, resolvedA)
	}
	statusB, err := runtime.OpenSession(ctx, "cli:local:beta", projectB)
	if err != nil {
		t.Fatalf("OpenSession(beta): %v", err)
	}
	if agentops.SameWorkspace(statusA.Workspace, statusB.Workspace) {
		t.Fatalf("two sessions share workspace %q", statusA.Workspace)
	}

	managedA := runtime.lookupSession("cli:local:alpha")
	managedB := runtime.lookupSession("cli:local:beta")
	if managedA == nil || managedB == nil {
		t.Fatal("opened sessions are not resident")
	}
	if managedA.state.Stack() == managedB.state.Stack() {
		t.Fatal("sessions in different workspaces share a tool stack")
	}
	if managedA.state.Workspace() != statusA.Workspace || managedB.state.Workspace() != statusB.Workspace {
		t.Fatalf("session workspaces = %q/%q", managedA.state.Workspace(), managedB.state.Workspace())
	}
	if !strings.Contains(runTerminal(t, managedA, "pwd"), resolvedA) {
		t.Fatalf("alpha terminal did not run in %q", resolvedA)
	}
	resolvedB, _ := filepath.EvalSymlinks(projectB)
	if !strings.Contains(runTerminal(t, managedB, "pwd"), resolvedB) {
		t.Fatalf("beta terminal did not run in %q", resolvedB)
	}

	// The default workspace keeps using the stack built at startup.
	statusDefault, err := runtime.OpenSession(ctx, "cli:local:default", "")
	if err != nil {
		t.Fatalf("OpenSession(default): %v", err)
	}
	if !agentops.SameWorkspace(statusDefault.Workspace, runtime.defaultWorkspace) {
		t.Fatalf("default workspace = %q", statusDefault.Workspace)
	}
	managedDefault := runtime.lookupSession("cli:local:default")
	defaultStack := managedDefault.state.Stack().(*toolruntime.Stack)
	if !defaultStack.Shared() || defaultStack.Tools != runtime.toolRuntime.Default().Tools {
		t.Fatal("default workspace did not reuse the startup tool stack")
	}

	// The resolved workspace is persisted with the conversation (zero
	// migration: conversations.metadata already exists).
	conversation, err := runtime.store.GetConversation(ctx, managedA.state.ConversationID())
	if err != nil {
		t.Fatalf("GetConversation: %v", err)
	}
	if got := conversation.Metadata[model.ConversationMetadataWorkspace]; !agentops.SameWorkspace(got, resolvedA) {
		t.Fatalf("persisted workspace = %q, want %q", got, resolvedA)
	}

	// /new keeps the key's workspace instead of silently returning to the
	// default directory.
	newSessionID, err := runtime.NewSession(ctx, "cli:local:alpha")
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	statusANew, err := runtime.SessionStatus(ctx, "cli:local:alpha")
	if err != nil {
		t.Fatalf("SessionStatus after NewSession: %v", err)
	}
	if statusANew.SessionID != newSessionID || !agentops.SameWorkspace(statusANew.Workspace, resolvedA) {
		t.Fatalf("new session = %+v", statusANew)
	}
	if !strings.Contains(runTerminal(t, runtime.lookupSession("cli:local:alpha"), "pwd"), resolvedA) {
		t.Fatal("new session left the workspace")
	}

	// The workspace is fixed for the lifetime of the session.
	_, err = runtime.OpenSession(ctx, "cli:local:alpha", projectB)
	if !model.IsCode(err, model.CodeConflict) {
		t.Fatalf("OpenSession with a different workspace error = %v, want conflict", err)
	}
	// An empty request means "use the saved workspace", not "switch to the
	// default workspace".
	statusEmpty, err := runtime.OpenSession(ctx, "cli:local:alpha", "")
	if err != nil {
		t.Fatalf("OpenSession with an empty workspace: %v", err)
	}
	if !agentops.SameWorkspace(statusEmpty.Workspace, resolvedA) {
		t.Fatalf("empty-workspace reopen = %q, want %q", statusEmpty.Workspace, resolvedA)
	}

	// Containment is enforced by the runtime, not the ACP bridge.
	if _, err := runtime.OpenSession(ctx, "cli:local:outside", outside); !model.IsCode(err, model.CodeInvalidInput) {
		t.Fatalf("OpenSession(outside) error = %v, want invalid input", err)
	}
	statusSubdir, err := runtime.OpenSession(ctx, "cli:local:subdir", subdir)
	if err != nil {
		t.Fatalf("OpenSession(subdir): %v", err)
	}
	if !agentops.SameWorkspace(statusSubdir.Workspace, subdir) {
		t.Fatalf("subdir workspace = %q", statusSubdir.Workspace)
	}

	// A new runtime process restores the persisted workspace and runs tools
	// there.
	if err := runtime.Close(); err != nil {
		t.Fatalf("Runtime.Close: %v", err)
	}
	restarted := openTestRuntime(t, home)
	restored, err := restarted.SessionStatus(ctx, "cli:local:alpha")
	if err != nil {
		t.Fatalf("restarted SessionStatus: %v", err)
	}
	if !agentops.SameWorkspace(restored.Workspace, resolvedA) {
		t.Fatalf("restored workspace = %q, want %q", restored.Workspace, resolvedA)
	}
	if !strings.Contains(runTerminal(t, restarted.lookupSession("cli:local:alpha"), "pwd"), resolvedA) {
		t.Fatal("restored session did not run in the persisted workspace")
	}
	if _, err := restarted.OpenSession(ctx, "cli:local:alpha", projectA); err != nil {
		t.Fatalf("reopening with the persisted workspace: %v", err)
	}
	if _, err := restarted.OpenSession(ctx, "cli:local:alpha", projectB); !model.IsCode(err, model.CodeConflict) {
		t.Fatalf("restarted conflict error = %v, want conflict", err)
	}
	// An empty request resumes the persisted non-default workspace after a
	// restart as well.
	restartedEmpty, err := restarted.OpenSession(ctx, "cli:local:alpha", "")
	if err != nil {
		t.Fatalf("restarted empty-workspace reopen: %v", err)
	}
	if !agentops.SameWorkspace(restartedEmpty.Workspace, resolvedA) {
		t.Fatalf("restarted empty-workspace reopen = %q, want %q", restartedEmpty.Workspace, resolvedA)
	}
}

// TestWorkspaceStackReleasedOnEviction proves non-default stacks are closed
// when their last session is evicted, and rebuilt cleanly on reopen.
func TestWorkspaceStackReleasedOnEviction(t *testing.T) {
	home := t.TempDir()
	defaultWorkspace := filepath.Join(home, "default")
	projects := filepath.Join(home, "projects")
	projectA := filepath.Join(projects, "alpha")
	projectB := filepath.Join(projects, "beta")
	for _, dir := range []string{defaultWorkspace, projectA, projectB} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
	}

	fake := newFakeChatServer(t)
	writeWorkspaceTestConfig(t, home, fake.URL, defaultWorkspace, []string{projects})
	runtime := openTestRuntime(t, home)
	// Force synchronous capacity eviction; keep the idle reaper out of the
	// test's way.
	runtime.sessions.SetLimit(1)
	runtime.sessions.SetIdleTimeout(time.Hour)
	ctx := context.Background()

	statusA, err := runtime.OpenSession(ctx, "cli:local:alpha", projectA)
	if err != nil {
		t.Fatalf("OpenSession(alpha): %v", err)
	}
	first := runtime.lookupSession("cli:local:alpha")
	if first == nil {
		t.Fatal("alpha session is not resident")
	}
	if _, err := runtime.OpenSession(ctx, "cli:local:beta", projectB); err != nil {
		t.Fatalf("OpenSession(beta): %v", err)
	}
	if runtime.lookupSession("cli:local:alpha") != nil {
		t.Fatal("alpha session was not evicted at capacity")
	}
	if runtime.toolRuntime.Lookup(statusA.Workspace) != nil {
		t.Fatal("evicted session's workspace stack is still cached")
	}

	statusAgain, err := runtime.OpenSession(ctx, "cli:local:alpha", projectA)
	if err != nil {
		t.Fatalf("reopen alpha: %v", err)
	}
	reopened := runtime.lookupSession("cli:local:alpha")
	if reopened == nil || reopened.state.Stack() == first.state.Stack() {
		t.Fatal("reopened session did not get a fresh workspace stack")
	}
	if !strings.Contains(runTerminal(t, reopened, "pwd"), statusAgain.Workspace) {
		t.Fatal("reopened session runs in the wrong directory")
	}
}
