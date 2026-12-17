package main

// Browser acceptance for the dashboard's single-page navigation. It is opt-in
// for the same reason as TestWebChatBrowserSmoke: it needs local Chrome.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"shelton/internal/localapi"
)

func TestDashboardSinglePageBrowserSmoke(t *testing.T) {
	if os.Getenv("SHELTON_WEB_BROWSER_SMOKE") != "1" {
		t.Skip("set SHELTON_WEB_BROWSER_SMOKE=1 to run the headless Chrome acceptance")
	}
	chromePath := ""
	for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser"} {
		if path, err := exec.LookPath(name); err == nil {
			chromePath = path
			break
		}
	}
	if chromePath == "" {
		t.Skip("no Chrome or Chromium on PATH")
	}
	binary := buildE2EBinary(t)
	home := t.TempDir()
	workspace := t.TempDir()
	provider := newBrowserProvider(t, false, "unused")
	writeBrowserConfig(t, home, workspace, provider.URL, true)
	port := browserFreePort(t)
	listen := fmt.Sprintf("127.0.0.1:%d", port)
	baseURL := "http://" + listen
	process := startBrowserServe(t, binary, home, listen)
	defer stopBrowserProcess(t, process, "dashboard serve")
	waitBrowserHealth(t, baseURL)
	token := readBrowserToken(t, home)

	chrome := startBrowserCDP(t, chromePath)
	chrome.call("Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 1280, "height": 800, "deviceScaleFactor": 1, "mobile": false,
	})
	chrome.navigate(baseURL + "/dashboard/")
	script := `
  const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
  const waitFor = async (label, fn, ms = 15000) => {
    const end = Date.now() + ms;
    while (Date.now() < end) {
      if (fn()) return;
      await sleep(100);
    }
    throw new Error("timeout waiting for " + label);
  };
  document.querySelector("#token-input").value = TOKEN;
  document.querySelector("#token-form").requestSubmit();
  await waitFor("token accepted", () =>
    (document.querySelector("#conn-status").textContent || "").includes("Connected"));

  document.querySelector('[data-tab="sessions"]').click();
  await waitFor("sessions tab", () =>
    location.hash === "#/sessions" && !document.querySelector("#tab-sessions").hidden);
  const visibleAfterSessions = [...document.querySelectorAll(".panel")]
    .filter((panel) => !panel.hidden).map((panel) => panel.id);
  const empty = document.querySelector("#session-empty");
  const split = document.querySelector(".sessions-split");

  history.back();
  await waitFor("chat after back", () =>
    location.hash !== "#/sessions" && !document.querySelector("#tab-chat").hidden);
  const visibleAfterBack = [...document.querySelectorAll(".panel")]
    .filter((panel) => !panel.hidden).map((panel) => panel.id);

  return {
    visibleAfterSessions,
    visibleAfterBack,
    hash: location.hash,
    emptyVisible: empty ? !empty.hidden : false,
    hasSplit: !!split,
    bodyOverflow: getComputedStyle(document.body).overflow,
    documentHeight: document.documentElement.scrollHeight,
    viewportHeight: window.innerHeight,
    selectedTabs: [...document.querySelectorAll(".tab")]
      .filter((tab) => tab.getAttribute("aria-selected") === "true")
      .map((tab) => tab.dataset.tab),
  };
`
	value := chrome.evaluate(browserExpression(script, token))
	var report struct {
		VisibleAfterSessions []string `json:"visibleAfterSessions"`
		VisibleAfterBack     []string `json:"visibleAfterBack"`
		Hash                 string   `json:"hash"`
		EmptyVisible         bool     `json:"emptyVisible"`
		HasSplit             bool     `json:"hasSplit"`
		BodyOverflow         string   `json:"bodyOverflow"`
		DocumentHeight       int      `json:"documentHeight"`
		ViewportHeight       int      `json:"viewportHeight"`
		SelectedTabs         []string `json:"selectedTabs"`
	}
	if err := json.Unmarshal(value, &report); err != nil {
		t.Fatalf("decode page report %s: %v", value, err)
	}
	if len(report.VisibleAfterSessions) != 1 || report.VisibleAfterSessions[0] != "tab-sessions" {
		t.Errorf("visible panels after Sessions = %v, want [tab-sessions]", report.VisibleAfterSessions)
	}
	if len(report.VisibleAfterBack) != 1 || report.VisibleAfterBack[0] != "tab-chat" {
		t.Errorf("visible panels after Back = %v, want [tab-chat]", report.VisibleAfterBack)
	}
	if len(report.SelectedTabs) != 1 || report.SelectedTabs[0] != "chat" {
		t.Errorf("selected tabs after Back = %v, want [chat]", report.SelectedTabs)
	}
	if !report.EmptyVisible {
		t.Error("session detail placeholder is not visible")
	}
	if !report.HasSplit {
		t.Error("sessions page is missing its list/detail split")
	}
	if report.BodyOverflow != "hidden" {
		t.Errorf("body overflow = %q, want hidden", report.BodyOverflow)
	}
	if report.DocumentHeight > report.ViewportHeight+1 {
		t.Errorf("document height %d exceeds viewport %d; page still scrolls",
			report.DocumentHeight, report.ViewportHeight)
	}
}

func TestDashboardMobileBrowserSmoke(t *testing.T) {
	if os.Getenv("SHELTON_WEB_BROWSER_SMOKE") != "1" {
		t.Skip("set SHELTON_WEB_BROWSER_SMOKE=1 to run the headless Chrome acceptance")
	}
	chromePath := ""
	for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser"} {
		if path, err := exec.LookPath(name); err == nil {
			chromePath = path
			break
		}
	}
	if chromePath == "" {
		t.Skip("no Chrome or Chromium on PATH")
	}
	binary := buildE2EBinary(t)
	home := t.TempDir()
	workspace := t.TempDir()
	provider := newBrowserProvider(t, false, "unused")
	writeBrowserConfig(t, home, workspace, provider.URL, true)
	port := browserFreePort(t)
	listen := fmt.Sprintf("127.0.0.1:%d", port)
	baseURL := "http://" + listen
	process := startBrowserServe(t, binary, home, listen)
	defer stopBrowserProcess(t, process, "mobile dashboard serve")
	waitBrowserHealth(t, baseURL)
	token := readBrowserToken(t, home)

	chrome := startBrowserCDP(t, chromePath)
	chrome.call("Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 390, "height": 844, "deviceScaleFactor": 3, "mobile": true,
	})
	chrome.navigate(baseURL + "/dashboard/")
	script := `
  const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
  const waitFor = async (label, fn, ms = 15000) => {
    const end = Date.now() + ms;
    while (Date.now() < end) {
      if (fn()) return;
      await sleep(100);
    }
    throw new Error("timeout waiting for " + label);
  };
  document.querySelector("#token-input").value = TOKEN;
  document.querySelector("#token-form").requestSubmit();
  await waitFor("token accepted", () =>
    (document.querySelector("#conn-status").textContent || "").includes("Connected"));
  document.querySelector("#nav-toggle").click();
  await waitFor("drawer open", () => document.querySelector("#sidebar").classList.contains("open"));
  const drawerOpened = !document.querySelector("#drawer-backdrop").hidden;
  document.querySelector('[data-tab="sessions"]').click();
  await waitFor("drawer closed", () => !document.querySelector("#sidebar").classList.contains("open"));
  await waitFor("sessions tab", () => !document.querySelector("#tab-sessions").hidden);
  await waitFor("sessions table", () => document.querySelector("#sessions-list table"));
  const table = document.querySelector("#sessions-list table");
  const head = document.querySelector("#sessions-list thead");
  const overflow = document.documentElement.scrollWidth - window.innerWidth;
  const panel = document.querySelector("#tab-sessions");
  panel.classList.add("showing-detail");
  const listDisplay = getComputedStyle(document.querySelector(".sessions-list-pane")).display;
  const detailDisplay = getComputedStyle(document.querySelector(".sessions-detail-pane")).display;
  panel.classList.remove("showing-detail");
  return {
    tableDisplay: table ? getComputedStyle(table).display : "",
    headDisplay: head ? getComputedStyle(head).display : "",
    horizontalOverflow: overflow,
    viewportWidth: window.innerWidth,
    bodyOverflow: getComputedStyle(document.body).overflow,
    drawerOpened,
    drawerClosed: !document.querySelector("#drawer-backdrop").hidden,
    bottomNavDisplay: getComputedStyle(document.querySelector(".bottom-nav")).display,
    listDisplay,
    detailDisplay,
    selected: [...document.querySelectorAll(".tab")]
      .filter((tab) => tab.getAttribute("aria-selected") === "true")
      .map((tab) => tab.dataset.tab),
  };
`
	value := chrome.evaluate(browserExpression(script, token))
	var report struct {
		TableDisplay       string   `json:"tableDisplay"`
		HeadDisplay        string   `json:"headDisplay"`
		HorizontalOverflow int      `json:"horizontalOverflow"`
		ViewportWidth      int      `json:"viewportWidth"`
		BodyOverflow       string   `json:"bodyOverflow"`
		DrawerOpened       bool     `json:"drawerOpened"`
		DrawerClosed       bool     `json:"drawerClosed"`
		BottomNavDisplay   string   `json:"bottomNavDisplay"`
		ListDisplay        string   `json:"listDisplay"`
		DetailDisplay      string   `json:"detailDisplay"`
		Selected           []string `json:"selected"`
	}
	if err := json.Unmarshal(value, &report); err != nil {
		t.Fatalf("decode mobile page report %s: %v", value, err)
	}
	if report.TableDisplay != "block" || report.HeadDisplay != "none" {
		t.Errorf("mobile table display=%q head=%q, want card layout", report.TableDisplay, report.HeadDisplay)
	}
	if report.HorizontalOverflow > 1 {
		t.Errorf("mobile horizontal overflow = %d px at viewport %d", report.HorizontalOverflow, report.ViewportWidth)
	}
	if report.BodyOverflow != "hidden" {
		t.Errorf("mobile body overflow = %q, want hidden", report.BodyOverflow)
	}
	if !report.DrawerOpened || report.DrawerClosed {
		t.Errorf("mobile drawer opened=%v closed=%v, want true/false", report.DrawerOpened, report.DrawerClosed)
	}
	if report.BottomNavDisplay != "grid" {
		t.Errorf("mobile bottom nav display = %q, want grid", report.BottomNavDisplay)
	}
	if report.ListDisplay != "none" || report.DetailDisplay != "flex" {
		t.Errorf("mobile detail switch list=%q detail=%q, want none/flex", report.ListDisplay, report.DetailDisplay)
	}
	if len(report.Selected) != 1 || report.Selected[0] != "sessions" {
		t.Errorf("selected tabs = %v, want [sessions]", report.Selected)
	}
}

func TestDashboardSessionLifecycleBrowserSmoke(t *testing.T) {
	if os.Getenv("SHELTON_WEB_BROWSER_SMOKE") != "1" {
		t.Skip("set SHELTON_WEB_BROWSER_SMOKE=1 to run the headless Chrome acceptance")
	}
	chromePath := ""
	for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser"} {
		if path, err := exec.LookPath(name); err == nil {
			chromePath = path
			break
		}
	}
	if chromePath == "" {
		t.Skip("no Chrome or Chromium on PATH")
	}
	binary := buildE2EBinary(t)
	home := t.TempDir()
	workspace := t.TempDir()
	provider := newBrowserProvider(t, false, "reply")
	writeBrowserConfig(t, home, workspace, provider.URL, true)
	port := browserFreePort(t)
	listen := fmt.Sprintf("127.0.0.1:%d", port)
	baseURL := "http://" + listen
	process := startBrowserServe(t, binary, home, listen)
	defer stopBrowserProcess(t, process, "lifecycle dashboard serve")
	waitBrowserHealth(t, baseURL)
	token := readBrowserToken(t, home)

	client, err := localapi.NewTCPClient(baseURL, token)
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	sourceKey := "web:local:browser-life"
	if _, err := client.Submit(ctx, sourceKey, "seed", false); err != nil {
		t.Fatalf("submit: %v", err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := client.SessionStatus(ctx, sourceKey); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	sourceStatus, err := client.SessionStatus(ctx, sourceKey)
	if err != nil {
		t.Fatalf("source session: %v", err)
	}
	sourceID := sourceStatus.SessionID

	chrome := startBrowserCDP(t, chromePath)
	chrome.call("Emulation.setDeviceMetricsOverride", map[string]any{
		"width": 1280, "height": 900, "deviceScaleFactor": 1, "mobile": false,
	})
	chrome.navigate(baseURL + "/dashboard/")
	forkKey := "web:local:browser-fork"
	script := fmt.Sprintf(`
  const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
  const waitFor = async (label, fn, ms = 15000) => {
    const end = Date.now() + ms;
    while (Date.now() < end) {
      if (await fn()) return;
      await sleep(100);
    }
    throw new Error("timeout waiting for " + label);
  };
  document.querySelector("#token-input").value = TOKEN;
  document.querySelector("#token-form").requestSubmit();
  await waitFor("token accepted", () =>
    (document.querySelector("#conn-status").textContent || "").includes("Connected"));
  const confirm = window.confirm;
  window.confirm = () => true;
  const SOURCE_ID = %q;
  window.prompt = (msg, def) => {
    if ((msg || "").includes("New session key")) return %q;
    if ((msg || "").includes("Fork title")) return "Browser fork";
    return "";
  };
  document.querySelector('[data-tab="sessions"]').click();
  await waitFor("sessions tab", () => !document.querySelector("#tab-sessions").hidden);
  const archivedBox = document.querySelector("#session-archived");
  archivedBox.checked = true;
  document.querySelector('[data-refresh="sessions"]').click();
  await waitFor("session row", () => [...document.querySelectorAll("#sessions-list tr")]
    .some((row) => (row.textContent || "").includes(SOURCE_ID)));
  const sourceRow = [...document.querySelectorAll("#sessions-list tr")]
    .find((row) => (row.textContent || "").includes(SOURCE_ID));
  sourceRow.click();
  await waitFor("archive button", () => [...document.querySelectorAll("#session-detail button")]
    .some((b) => b.textContent === "Archive"));
  [...document.querySelectorAll("#session-detail button")].find((b) => b.textContent === "Archive").click();
  await waitFor("archived row", async () => {
    const rows = [...document.querySelectorAll("#sessions-list tr")];
    return rows.some((row) => (row.textContent || "").includes(SOURCE_ID) &&
      (row.textContent || "").includes("archived"));
  });
  const archivedRow = [...document.querySelectorAll("#sessions-list tr")]
    .find((row) => (row.textContent || "").includes(SOURCE_ID) &&
      (row.textContent || "").includes("archived"));
  archivedRow.click();
  await waitFor("unarchive button", () => [...document.querySelectorAll("#session-detail button")]
    .some((b) => b.textContent === "Unarchive"));
  const bannerVisible = [...document.querySelectorAll("#session-detail .banner")]
    .some((b) => (b.textContent || "").includes("archived"));
  [...document.querySelectorAll("#session-detail button")].find((b) => b.textContent === "Unarchive").click();
  await waitFor("archive button restored", () => [...document.querySelectorAll("#session-detail button")]
    .some((b) => b.textContent === "Archive"));
  [...document.querySelectorAll("#session-detail button")].find((b) => b.textContent === "Fork").click();
  await waitFor("fork chat key", () => location.hash.startsWith("#/chat") &&
    document.querySelector("#chat-key").value === %q);
  return {bannerVisible, forkKey: document.querySelector("#chat-key").value,
    archivedChecked: archivedBox.checked};
`, sourceID, forkKey, forkKey)
	value := chrome.evaluate(browserExpression(script, token))
	var report struct {
		BannerVisible   bool   `json:"bannerVisible"`
		ForkKey         string `json:"forkKey"`
		ArchivedChecked bool   `json:"archivedChecked"`
	}
	if err := json.Unmarshal(value, &report); err != nil {
		t.Fatalf("decode lifecycle report %s: %v", value, err)
	}
	if !report.BannerVisible {
		t.Error("archived banner was not visible")
	}
	if !report.ArchivedChecked {
		t.Error("archived filter was not preserved")
	}
	if report.ForkKey != forkKey {
		t.Errorf("fork key = %q, want %q", report.ForkKey, forkKey)
	}
	if exists, err := client.SessionExists(ctx, forkKey); err != nil || !exists {
		t.Fatalf("fork session exists=%v err=%v", exists, err)
	}
}

func TestDashboardModelSelectorBrowserSmoke(t *testing.T) {
	if os.Getenv("SHELTON_WEB_BROWSER_SMOKE") != "1" {
		t.Skip("set SHELTON_WEB_BROWSER_SMOKE=1 to run the headless Chrome acceptance")
	}
	chromePath := ""
	for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser"} {
		if path, err := exec.LookPath(name); err == nil {
			chromePath = path
			break
		}
	}
	if chromePath == "" {
		t.Skip("no Chrome or Chromium on PATH")
	}
	binary := buildE2EBinary(t)
	home := t.TempDir()
	workspace := t.TempDir()
	provider := newBrowserProvider(t, false, "reply")
	config := fmt.Sprintf(`config_version: 1
model:
  default: local/test-model
  fallbacks: [local/other-model]
providers:
  local:
    type: openai_chat
    base_url: %q
    api_key_env: E2E_API_KEY
agent:
  workspace: %q
gateway:
  control_plane:
    enabled: true
logging:
  level: warn
  format: text
  file: '${SHELTON_HOME}/logs/shelton.log'
`, provider.URL, workspace)
	writeE2EFile(t, filepath.Join(home, "config.yaml"), config, 0o600)
	writeE2EFile(t, filepath.Join(home, ".env"), "E2E_API_KEY="+e2eAPIKey+"\n", 0o600)
	port := browserFreePort(t)
	listen := fmt.Sprintf("127.0.0.1:%d", port)
	baseURL := "http://" + listen
	process := startBrowserServe(t, binary, home, listen)
	defer stopBrowserProcess(t, process, "model dashboard serve")
	waitBrowserHealth(t, baseURL)
	token := readBrowserToken(t, home)

	chrome := startBrowserCDP(t, chromePath)
	chrome.navigate(baseURL + "/dashboard/")
	script := `
  const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
  const waitFor = async (label, fn, ms = 15000) => {
    const end = Date.now() + ms;
    while (Date.now() < end) {
      if (await fn()) return;
      await sleep(100);
    }
    throw new Error("timeout waiting for " + label);
  };
  document.querySelector("#token-input").value = TOKEN;
  document.querySelector("#token-form").requestSubmit();
  await waitFor("token accepted", () =>
    (document.querySelector("#conn-status").textContent || "").includes("Connected"));
  const select = document.querySelector("#chat-model");
  await waitFor("model options", () => select && [...select.options].some((o) => o.value === "local/other-model"));
  await waitFor("default model selected", () => select.value === "local/test-model");
  select.value = "local/other-model";
  select.dispatchEvent(new Event("change", { bubbles: true }));
  await waitFor("model switched", () => select.value === "local/other-model" &&
    (document.querySelector("#chat-status").textContent || "").includes("Model: local/other-model"));
  return { value: select.value, options: [...select.options].map((o) => o.value) };
`
	value := chrome.evaluate(browserExpression(script, token))
	var report struct {
		Value   string   `json:"value"`
		Options []string `json:"options"`
	}
	if err := json.Unmarshal(value, &report); err != nil {
		t.Fatalf("decode model report %s: %v", value, err)
	}
	if report.Value != "local/other-model" {
		t.Fatalf("selected model = %q", report.Value)
	}
	client, err := localapi.NewTCPClient(baseURL, token)
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	state, err := client.SessionModel(ctx, "web:local:default")
	if err != nil || state.Model != "local/other-model" {
		t.Fatalf("session model state = %+v err=%v", state, err)
	}
}
