package acp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"shelton/internal/localapi"
)

const testTimeout = 5 * time.Second

func TestInitializeContract(t *testing.T) {
	fake := newFakeAPI(t)
	h := newHarness(t, fake)

	id := h.sendRequest("initialize", map[string]any{
		"protocolVersion": 1,
		"clientInfo":      map[string]any{"name": "test-editor", "version": "1.0"},
	})
	frame, notifications := h.readResponse(id, testTimeout)
	if len(notifications) != 0 {
		t.Fatalf("initialize produced notifications: %+v", notifications)
	}
	result := decodeResult[initializeResult](t, frame)
	if result.ProtocolVersion != 1 {
		t.Fatalf("protocolVersion = %d, want 1", result.ProtocolVersion)
	}
	if result.AgentInfo.Name != "Shelton" || result.AgentInfo.Version != "1.2.3-test" {
		t.Fatalf("agentInfo = %+v", result.AgentInfo)
	}
	if !result.AgentCapabilities.LoadSession {
		t.Fatalf("loadSession must be true")
	}
	promptCaps := result.AgentCapabilities.PromptCapabilities
	if promptCaps.Image || promptCaps.Audio || promptCaps.EmbeddedContext {
		t.Fatalf("unsupported prompt capabilities advertised: %+v", promptCaps)
	}
	if result.AgentCapabilities.MCPCapabilities.HTTP || result.AgentCapabilities.MCPCapabilities.SSE {
		t.Fatalf("MCP capabilities must be false")
	}
	if !strings.Contains(string(frame.Result), `"authMethods":[]`) {
		t.Fatalf("authMethods must be an empty array, got %s", frame.Result)
	}

	id = h.sendRequest("initialize", map[string]any{"protocolVersion": 2})
	requireError(t, mustResponse(t, h, id), codeInvalidParams)

	id = h.sendRequest("initialize", nil)
	requireError(t, mustResponse(t, h, id), codeInvalidParams)
}

func TestUnknownMethodAndProtocolErrors(t *testing.T) {
	fake := newFakeAPI(t)
	h := newHarness(t, fake)

	id := h.sendRequest("workspace/unknown", map[string]any{})
	requireError(t, mustResponse(t, h, id), codeMethodNotFound)

	h.sendRaw(`{"jsonrpc":"2.0","id":99,`)
	frame := h.nextFrame(testTimeout)
	requireError(t, frame, codeInvalidRequest)
	if string(frame.ID) != "null" {
		t.Fatalf("malformed frame response id = %s, want null", frame.ID)
	}

	h.sendRaw(`[{"jsonrpc":"2.0","id":1,"method":"initialize"}]`)
	frame = h.nextFrame(testTimeout)
	requireError(t, frame, codeInvalidRequest)
	if !strings.Contains(frame.Error.Message, "batch") {
		t.Fatalf("batch error = %q", frame.Error.Message)
	}

	h.sendRaw(`{"jsonrpc":"2.0","id":{},"method":"initialize"}`)
	requireError(t, h.nextFrame(testTimeout), codeInvalidRequest)

	// A notification with the wrong version is ignored without a response.
	h.sendRaw(`{"jsonrpc":"1.0","method":"session/cancel","params":{"sessionId":"x"}}`)
	// Unknown notifications are ignored too.
	h.sendNotification("session/unknown", map[string]any{})

	id = h.sendRequest("initialize", map[string]any{"protocolVersion": 1})
	mustResponse(t, h, id)
}

func TestOversizedFrameRejected(t *testing.T) {
	fake := newFakeAPI(t)
	h := newHarness(t, fake)

	oversized := strings.Repeat("a", maxFrameBytes+16)
	h.write([]byte(oversized + "\n"))
	frame := h.nextFrame(10 * time.Second)
	requireError(t, frame, codeInvalidParams)
	if string(frame.ID) != "null" {
		t.Fatalf("oversized frame response id = %s, want null", frame.ID)
	}

	id := h.sendRequest("initialize", map[string]any{"protocolVersion": 1})
	mustResponse(t, h, id)
}

func TestSessionNewContract(t *testing.T) {
	fake := newFakeAPI(t)
	workspace := t.TempDir()
	resolvedWorkspace, err := resolveExistingPath(workspace)
	if err != nil {
		t.Fatalf("resolve workspace: %v", err)
	}
	fake.workspace = workspace
	fake.features = []string{localapi.FeatureControlPlane}
	h := newHarness(t, fake)

	first := newSession(t, h, workspace)
	if matched, _ := regexp.MatchString(`^acp_[0-9a-f]{32}$`, first.SessionID); !matched {
		t.Fatalf("sessionId %q does not match acp_<32 hex>", first.SessionID)
	}
	if !strings.HasPrefix(first.Metadata.SessionKey, "acp:local:") {
		t.Fatalf("session key %q", first.Metadata.SessionKey)
	}
	if first.Metadata.SessionKey != "acp:local:"+strings.TrimPrefix(first.SessionID, "acp_") {
		t.Fatalf("session key %q does not match session id %q", first.Metadata.SessionKey, first.SessionID)
	}
	if first.Metadata.Workspace != resolvedWorkspace {
		t.Fatalf("workspace = %q, want %q", first.Metadata.Workspace, resolvedWorkspace)
	}

	second := newSession(t, h, workspace)
	if second.SessionID == first.SessionID || second.Metadata.SessionKey == first.Metadata.SessionKey {
		t.Fatalf("two session/new calls returned the same identity: %+v", second)
	}

	// A symlinked path to the workspace resolves to the same directory.
	linkParent := t.TempDir()
	link := filepath.Join(linkParent, "workspace-link")
	if err := os.Symlink(workspace, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	symlinked := newSession(t, h, link)
	if symlinked.Metadata.Workspace != resolvedWorkspace {
		t.Fatalf("symlinked workspace = %q, want %q", symlinked.Metadata.Workspace, resolvedWorkspace)
	}

	// Each allowed directory gets its own workspace: another root and a
	// subdirectory both open sessions in place instead of being rejected.
	other := t.TempDir()
	resolvedOther, err := resolveExistingPath(other)
	if err != nil {
		t.Fatalf("resolve other workspace: %v", err)
	}
	openedOther := newSession(t, h, other)
	if openedOther.Metadata.Workspace != resolvedOther {
		t.Fatalf("other workspace = %q, want %q", openedOther.Metadata.Workspace, resolvedOther)
	}
	if openedOther.Metadata.SessionKey == first.Metadata.SessionKey {
		t.Fatalf("different workspaces reused a session key")
	}

	subdir := filepath.Join(workspace, "sub")
	if err := os.MkdirAll(subdir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	resolvedSubdir, err := resolveExistingPath(subdir)
	if err != nil {
		t.Fatalf("resolve subdir: %v", err)
	}
	openedSubdir := newSession(t, h, subdir)
	if openedSubdir.Metadata.Workspace != resolvedSubdir {
		t.Fatalf("subdir workspace = %q, want %q", openedSubdir.Metadata.Workspace, resolvedSubdir)
	}

	// The bridge forwards the cwd; the runtime owns the allowlist and rejects
	// directories outside it.
	opensBefore := len(fake.openSnapshot())
	fake.mu.Lock()
	fake.openStatus = 400
	fake.openMessage = "workspace is outside agent.workspace and agent.workspace_roots"
	fake.mu.Unlock()
	id := h.sendRequest("session/new", map[string]any{"cwd": other})
	frame := mustResponse(t, h, id)
	requireError(t, frame, codeInvalidParams)
	if !strings.Contains(frame.Error.Message, "outside") {
		t.Fatalf("rejection message = %q", frame.Error.Message)
	}
	opens := fake.openSnapshot()
	if len(opens) != opensBefore+1 || opens[len(opens)-1].Workspace != other {
		t.Fatalf("open calls = %+v", opens)
	}
	fake.mu.Lock()
	fake.openStatus = 0
	fake.openMessage = ""
	fake.mu.Unlock()

	id = h.sendRequest("session/new", map[string]any{"cwd": "relative"})
	requireError(t, mustResponse(t, h, id), codeInvalidParams)

	id = h.sendRequest("session/new", map[string]any{
		"cwd":        workspace,
		"mcpServers": []map[string]any{{"name": "server"}},
	})
	requireError(t, mustResponse(t, h, id), codeInvalidParams)

	id = h.sendRequest("session/new", map[string]any{})
	requireError(t, mustResponse(t, h, id), codeInvalidParams)

	id = h.sendRequest("session/new", nil)
	requireError(t, mustResponse(t, h, id), codeInvalidParams)

	missing := filepath.Join(t.TempDir(), "missing")
	id = h.sendRequest("session/new", map[string]any{"cwd": missing})
	requireError(t, mustResponse(t, h, id), codeInvalidParams)

	if fake.indexOf("command:") >= 0 || fake.indexOf("message:") >= 0 {
		t.Fatalf("session/new submitted content: %v", fake.orderSnapshot())
	}
}

func TestSessionNewRejectsRemoteWorkspace(t *testing.T) {
	fake := newFakeAPI(t)
	fake.workspace = ""
	h := newHarness(t, fake)

	id := h.sendRequest("session/new", map[string]any{"cwd": t.TempDir()})
	requireError(t, mustResponse(t, h, id), codeUnsupported)
}

// TestSessionNewLegacyRuntimeSingleWorkspace keeps the bridge usable with a
// serve binary from before per-session workspaces: its one workspace is
// accepted, any other cwd is reported as unsupported rather than silently
// ignored.
func TestSessionNewLegacyRuntimeSingleWorkspace(t *testing.T) {
	fake := newFakeAPI(t)
	workspace := t.TempDir()
	resolvedWorkspace, err := resolveExistingPath(workspace)
	if err != nil {
		t.Fatalf("resolve workspace: %v", err)
	}
	fake.workspace = workspace
	fake.openDisabled = true
	h := newHarness(t, fake)

	opened := newSession(t, h, workspace)
	if opened.Metadata.Workspace != resolvedWorkspace {
		t.Fatalf("workspace = %q, want %q", opened.Metadata.Workspace, resolvedWorkspace)
	}

	id := h.sendRequest("session/new", map[string]any{"cwd": t.TempDir()})
	frame := mustResponse(t, h, id)
	requireError(t, frame, codeUnsupported)
	if !strings.Contains(frame.Error.Message, "per-session") {
		t.Fatalf("error message = %q", frame.Error.Message)
	}
	if calls := fake.openSnapshot(); len(calls) != 2 {
		t.Fatalf("open calls = %+v", calls)
	}
}

func TestSessionNewRuntimeUnreachable(t *testing.T) {
	client, err := localapi.NewUnixClient(filepath.Join(t.TempDir(), "absent.sock"))
	if err != nil {
		t.Fatalf("new unix client: %v", err)
	}
	h := newHarnessWithClient(t, nil, client)

	id := h.sendRequest("initialize", map[string]any{"protocolVersion": 1})
	mustResponse(t, h, id)

	id = h.sendRequest("session/new", map[string]any{"cwd": t.TempDir()})
	requireError(t, mustResponse(t, h, id), codeServerUnavailable)
}

func mustResponse(t *testing.T, h *harness, id int) wireFrame {
	t.Helper()
	frame, _ := h.readResponse(id, testTimeout)
	return frame
}

func newSession(t *testing.T, h *harness, cwd string) newSessionResult {
	t.Helper()
	id := h.sendRequest("session/new", map[string]any{"cwd": cwd})
	return decodeResult[newSessionResult](t, mustResponse(t, h, id))
}

func TestFrameRoundTripPreservesRequestID(t *testing.T) {
	fake := newFakeAPI(t)
	h := newHarness(t, fake)

	// String ids are legal JSON-RPC and must be echoed byte-for-byte.
	h.write([]byte(`{"jsonrpc":"2.0","id":"req-7","method":"initialize","params":{"protocolVersion":1}}` + "\n"))
	frame := h.nextFrame(testTimeout)
	if string(frame.ID) != `"req-7"` {
		t.Fatalf("id = %s, want %q", frame.ID, `"req-7"`)
	}
	if frame.Error != nil {
		t.Fatalf("initialize failed: %+v", frame.Error)
	}
}

func TestSessionCancelNotificationUnknownSessionIsIgnored(t *testing.T) {
	fake := newFakeAPI(t)
	h := newHarness(t, fake)

	h.sendNotification("session/cancel", map[string]any{"sessionId": "acp_missing"})
	id := h.sendRequest("initialize", map[string]any{"protocolVersion": 1})
	frame := mustResponse(t, h, id)
	if frame.Error != nil {
		t.Fatalf("notification produced a response: %+v", frame.Error)
	}

	// A cancel *request* with an unknown session is an error.
	id = h.sendRequest("session/cancel", map[string]any{"sessionId": "acp_missing"})
	requireError(t, mustResponse(t, h, id), codeInvalidParams)
}

func TestInitializeResultJSONShape(t *testing.T) {
	fake := newFakeAPI(t)
	h := newHarness(t, fake)

	id := h.sendRequest("initialize", map[string]any{"protocolVersion": 1})
	frame := mustResponse(t, h, id)
	var raw map[string]any
	if err := json.Unmarshal(frame.Result, &raw); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, key := range []string{"protocolVersion", "agentInfo", "agentCapabilities", "authMethods"} {
		if _, ok := raw[key]; !ok {
			t.Fatalf("initialize result missing %q: %s", key, frame.Result)
		}
	}
}
