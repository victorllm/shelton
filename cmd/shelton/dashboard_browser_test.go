package main

// Browser acceptance for the dashboard's single-page navigation. It is opt-in
// for the same reason as TestWebChatBrowserSmoke: it needs local Chrome.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"testing"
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
	writeBrowserConfig(t, home, workspace, provider.URL, false)
	port := browserFreePort(t)
	listen := fmt.Sprintf("127.0.0.1:%d", port)
	baseURL := "http://" + listen
	process := startBrowserServe(t, binary, home, listen)
	defer stopBrowserProcess(t, process, "dashboard serve")
	waitBrowserHealth(t, baseURL)
	token := readBrowserToken(t, home)

	chrome := startBrowserCDP(t, chromePath)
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
  await waitFor("overview after back", () =>
    location.hash !== "#/sessions" && !document.querySelector("#tab-overview").hidden);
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
	if len(report.VisibleAfterBack) != 1 || report.VisibleAfterBack[0] != "tab-overview" {
		t.Errorf("visible panels after Back = %v, want [tab-overview]", report.VisibleAfterBack)
	}
	if len(report.SelectedTabs) != 1 || report.SelectedTabs[0] != "overview" {
		t.Errorf("selected tabs after Back = %v, want [overview]", report.SelectedTabs)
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
