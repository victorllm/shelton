(() => {
  "use strict";

  const TOKEN_KEY = "shelton.token";
  const state = {
    token: "",
    tab: "overview",
    liveAbort: null,
    sessionID: "",
  };

  const $ = (selector, root = document) => root.querySelector(selector);
  const $$ = (selector, root = document) => Array.from(root.querySelectorAll(selector));

  function el(tag, props = {}, ...children) {
    const node = document.createElement(tag);
    for (const [key, value] of Object.entries(props)) {
      if (value === undefined || value === null || value === false) continue;
      if (key === "class") {
        node.className = value;
      } else if (key === "text") {
        node.textContent = value;
      } else if (key === "dataset") {
        Object.assign(node.dataset, value);
      } else if (key.startsWith("on") && typeof value === "function") {
        node.addEventListener(key.slice(2), value);
      } else {
        node.setAttribute(key, value === true ? "" : String(value));
      }
    }
    for (const child of children.flat(Infinity)) {
      if (child === undefined || child === null || child === false) continue;
      node.append(child instanceof Node ? child : document.createTextNode(String(child)));
    }
    return node;
  }

  function card(title, ...children) {
    return el("section", { class: "card" }, title ? el("h3", { text: title }) : null, ...children);
  }

  function empty(message) {
    return el("p", { class: "empty", text: message });
  }

  function formatTime(value) {
    if (!value) return "—";
    const date = new Date(value);
    if (Number.isNaN(date.getTime()) || date.getUTCFullYear() < 1970) return "—";
    return date.toLocaleString();
  }

  function formatDate(value) {
    if (!value) return "—";
    const date = new Date(value);
    if (Number.isNaN(date.getTime()) || date.getUTCFullYear() < 1970) return "—";
    return date.toLocaleString(undefined, { dateStyle: "short", timeStyle: "short" });
  }

  function compactNumber(value) {
    const number = Number(value || 0);
    if (!Number.isFinite(number)) return "0";
    if (Math.abs(number) >= 1e9) return (number / 1e9).toFixed(1) + "B";
    if (Math.abs(number) >= 1e6) return (number / 1e6).toFixed(1) + "M";
    if (Math.abs(number) >= 1e4) return (number / 1e3).toFixed(1) + "K";
    return number.toLocaleString();
  }

  function formatCost(value) {
    const number = Number(value || 0);
    if (!Number.isFinite(number) || number === 0) return "$0";
    if (number < 0.01) return "$" + number.toFixed(6);
    return "$" + number.toFixed(4);
  }

  function duration(start, end) {
    if (!start) return "—";
    const from = new Date(start).getTime();
    const to = end ? new Date(end).getTime() : Date.now();
    if (!Number.isFinite(from) || !Number.isFinite(to) || to < from) return "—";
    const seconds = Math.round((to - from) / 1000);
    if (seconds < 60) return seconds + "s";
    const minutes = Math.floor(seconds / 60);
    if (minutes < 60) return minutes + "m";
    return Math.floor(minutes / 60) + "h " + (minutes % 60) + "m";
  }

  function statusBadge(status) {
    const value = String(status || "unknown");
    const kind = ["ok", "success", "active", "running", "good"].includes(value)
      ? "good"
      : ["error", "failed", "critical", "timeout"].includes(value)
        ? "error"
        : ["degraded", "warn", "warning", "paused", "interrupted"].includes(value)
          ? "warn"
          : "";
    return el("span", { class: "badge " + kind, text: value });
  }

  function stat(label, value, detail) {
    return el("div", { class: "stat" },
      el("div", { class: "stat-label", text: label }),
      el("div", { class: "stat-value", text: value }),
      detail ? el("div", { class: "stat-detail", text: detail }) : null);
  }

  function statGrid(tiles) {
    return el("div", { class: "stat-grid" }, tiles);
  }

  function usageTiles(summary) {
    const usage = summary?.usage || {};
    return statGrid([
      stat("Calls", compactNumber(summary?.calls || 0)),
      stat("Input tokens", compactNumber(usage.input_tokens || 0),
        "cache read " + compactNumber(usage.cache_read_tokens || 0)),
      stat("Output tokens", compactNumber(usage.output_tokens || 0),
        "reasoning " + compactNumber(usage.reasoning_tokens || 0)),
      stat("Estimated cost", formatCost(usage.cost_usd || 0), "from model.pricing"),
    ]);
  }

  function makeTable(headers, rows, options = {}) {
    const table = el("table");
    const head = el("thead");
    const headRow = el("tr");
    for (const header of headers) {
      headRow.append(el("th", { class: header.num ? "num" : "", text: header.label }));
    }
    head.append(headRow);
    const body = el("tbody");
    if (rows.length === 0) {
      const row = el("tr");
      row.append(el("td", { colspan: String(headers.length) },
        el("span", { class: "hint", text: options.empty || "No records." })));
      body.append(row);
    }
    for (const cells of rows) {
      const row = el("tr", { class: options.onRow ? "clickable" : "" });
      if (options.onRow) {
        row.tabIndex = 0;
        row.setAttribute("role", "button");
      }
      for (let index = 0; index < cells.length; index++) {
        const header = headers[index] || {};
        const value = cells[index];
        const cell = el("td", { class: header.num ? "num" : "" });
        cell.append(value instanceof Node ? value : document.createTextNode(String(value ?? "")));
        row.append(cell);
      }
      if (options.onRow) {
        const activate = () => options.onRow(row);
        row.addEventListener("click", activate);
        row.addEventListener("keydown", (event) => {
          if (event.key === "Enter" || event.key === " ") {
            event.preventDefault();
            activate();
          }
        });
      }
      body.append(row);
    }
    table.append(head, body);
    return el("div", { class: "table-wrap" }, table);
  }

  function clearError() {
    const banner = $("#error-banner");
    banner.hidden = true;
    banner.textContent = "";
  }

  function showError(message) {
    const banner = $("#error-banner");
    banner.hidden = false;
    banner.textContent = message;
  }

  function setStatus(text, kind) {
    const pill = $("#conn-status");
    pill.textContent = text;
    pill.className = "pill " + (kind || "");
  }

  function unauthorized() {
    state.token = "";
    sessionStorage.removeItem(TOKEN_KEY);
    setStatus("Token required", "warn");
    openTokenDialog("Token rejected. Enter the current token.");
  }

  async function api(path, options = {}) {
    const headers = Object.assign({}, options.headers || {});
    if (state.token) headers.Authorization = "Bearer " + state.token;
    if (options.method && options.method !== "GET") {
      headers["X-Shelton-Dashboard"] = "1";
      if (options.body !== undefined) headers["Content-Type"] = "application/json";
    }
    const response = await fetch(path, Object.assign({}, options, { headers }));
    let payload = null;
    const contentType = response.headers.get("Content-Type") || "";
    if (contentType.includes("application/json")) {
      payload = await response.json().catch(() => null);
    }
    if (response.status === 401) {
      unauthorized();
      const error = new Error("unauthorized");
      error.unauthorized = true;
      throw error;
    }
    if (!response.ok) {
      const message = payload?.error?.message || "Request failed (" + response.status + ")";
      throw new Error(message);
    }
    return payload;
  }

  async function publicJSON(path) {
    const response = await fetch(path, { headers: { Accept: "application/json" } });
    if (!response.ok) throw new Error("Request failed (" + response.status + ")");
    return response.json();
  }

  function openTokenDialog(message) {
    const dialog = $("#token-dialog");
    const error = $("#token-error");
    error.hidden = !message;
    error.textContent = message || "";
    $("#token-input").value = "";
    if (!dialog.open) dialog.showModal();
    setTimeout(() => $("#token-input").focus(), 0);
  }

  async function verifyToken() {
    if (!state.token) {
      setStatus("Token required", "warn");
      openTokenDialog("");
      return false;
    }
    try {
      await api("/local/dashboard/sessions?limit=1");
      setStatus("Connected", "ok");
      return true;
    } catch (error) {
      if (!error.unauthorized) {
        setStatus("Disconnected", "error");
        showError(error.message);
      }
      return false;
    }
  }

  function healthBadge(status) {
    switch (status) {
      case "ok":
        return el("span", { class: "badge good", text: "ok" });
      case "degraded":
        return el("span", { class: "badge warn", text: "degraded" });
      case "error":
        return el("span", { class: "badge error", text: "error" });
      case "disabled":
        return el("span", { class: "badge", text: "disabled" });
      default:
        return el("span", { class: "badge", text: status || "unknown" });
    }
  }

  async function renderHealth(target) {
    const report = await publicJSON("/healthz");
    const checks = report.checks || [];
    target.replaceChildren(card("Health",
      el("div", { class: "meta" },
        el("span", {}, "Overall ", healthBadge(report.status)),
        report.version ? el("span", { text: "version " + report.version }) : null),
      makeTable([
        { label: "Check" },
        { label: "Status" },
        { label: "Detail" },
      ], checks.map((check) => [
        check.name,
        healthBadge(check.status),
        check.detail || "—",
      ]), { empty: "No health checks reported." })));
  }

  async function loadOverview() {
    clearError();
    try {
      await renderHealth($("#overview-health"));
    } catch (error) {
      $("#overview-health").replaceChildren(card("Health", el("p", { class: "banner error", text: error.message })));
    }
    const usageTarget = $("#overview-usage");
    if (!state.token) {
      usageTarget.replaceChildren(card("Usage", empty("Enter the local API token to load usage.")));
      return;
    }
    try {
      const summary = await api("/local/dashboard/usage");
      usageTarget.replaceChildren(card("Usage", usageTiles(summary)));
    } catch (error) {
      if (!error.unauthorized) usageTarget.replaceChildren(card("Usage", el("p", { class: "banner error", text: error.message })));
    }
  }

  async function loadSessions() {
    clearError();
    stopLive();
    const limit = Math.max(1, Math.min(200, Number($("#session-limit").value) || 100));
    const sessions = await api("/local/dashboard/sessions?limit=" + limit);
    const detail = $("#session-detail");
    detail.hidden = true;
    const rows = sessions.map((session) => [
      formatDate(session.started_at),
      el("div", {},
        el("div", { class: "cell-title", text: session.conversation_title || session.id }),
        el("div", { class: "cell-sub", text: session.id + (session.session_key ? " · " + session.session_key : "") })),
      session.conversation_kind || "—",
      session.source || "—",
      session.model || "—",
      statusBadge(session.status),
      el("span", { class: "mono", text: String(session.message_count || 0) }),
      formatCost(session.usage?.cost_usd || 0),
    ]);
    const table = makeTable([
      { label: "Started" },
      { label: "Session" },
      { label: "Kind" },
      { label: "Source" },
      { label: "Model" },
      { label: "Status" },
      { label: "Msgs", num: true },
      { label: "Cost", num: true },
    ], rows, {
      empty: "No sessions yet.",
      onRow: (row) => {
        const index = Array.from(row.parentNode.children).indexOf(row);
        openSession(sessions[index].id);
      },
    });
    $("#sessions-list").replaceChildren(table);
  }

  function renderMessages(messages) {
    if (!messages || messages.length === 0) return empty("No messages in this session segment.");
    const list = el("div", { class: "stack" });
    for (const message of messages) {
      const role = message.role || "unknown";
      const head = el("div", { class: "message-head" },
        el("span", { class: "badge", text: role }),
        message.tool_name ? el("span", { class: "mono", text: message.tool_name }) : null,
        message.has_tool_calls ? el("span", { text: "tool calls" }) : null,
        el("span", { text: formatTime(message.created_at) }));
      list.append(el("article", { class: "message role-" + role }, head,
        el("pre", { class: "message-text", text: message.text || "" })));
    }
    return list;
  }

  async function openSession(id) {
    clearError();
    stopLive();
    state.sessionID = id;
    const detail = await api("/local/dashboard/sessions/" + encodeURIComponent(id) + "?limit=300");
    const target = $("#session-detail");
    target.hidden = false;

    const overview = card("",
      el("div", { class: "detail-head" },
        el("div", {},
          el("h3", { text: detail.conversation_title || detail.id }),
          el("div", { class: "meta" },
            el("span", { class: "mono", text: detail.id }),
            el("span", { text: detail.conversation_kind || "—" }),
            el("span", { text: detail.source || "—" }),
            el("span", { text: detail.model || "—" }),
            statusBadge(detail.status))),
        el("button", {
          type: "button",
          class: "button ghost small",
          text: "Close",
          onclick: () => {
            stopLive();
            target.hidden = true;
          },
        })),
      el("div", { class: "meta" },
        el("span", { text: "Started " + formatTime(detail.started_at) }),
        el("span", { text: "Duration " + duration(detail.started_at, detail.ended_at) }),
        el("span", { text: "Messages " + (detail.message_count || 0) }),
        el("span", { text: "Tool calls " + (detail.tool_call_count || 0) }),
        el("span", { text: "Cost " + formatCost(detail.usage?.cost_usd || 0) })),
      el("div", { class: "stat-grid" },
        stat("Input tokens", compactNumber(detail.usage?.input_tokens || 0)),
        stat("Output tokens", compactNumber(detail.usage?.output_tokens || 0)),
        stat("Cache read", compactNumber(detail.usage?.cache_read_tokens || 0)),
        stat("Reasoning", compactNumber(detail.usage?.reasoning_tokens || 0))));

    const parts = [overview];
    if (detail.session_key) {
      parts.push(el("div", { class: "live", id: "live-box" },
        el("div", { class: "meta" },
          el("span", { class: "badge good", text: "live" }),
          el("span", { id: "live-state", text: "Connecting to event stream…" })),
        el("pre", { class: "live-output", id: "live-output", text: "" })));
    }
    if (detail.truncated) {
      parts.push(el("p", { class: "hint", text: "Showing the newest messages only." }));
    }
    parts.push(card("Transcript", renderMessages(detail.messages)));
    target.replaceChildren(...parts);
    if (detail.session_key) startLive(detail.session_key);
  }

  function stopLive() {
    if (state.liveAbort) {
      state.liveAbort.abort();
      state.liveAbort = null;
    }
  }

  function appendLive(text) {
    const output = $("#live-output");
    if (!output) return;
    output.textContent += text;
    output.scrollTop = output.scrollHeight;
  }

  async function startLive(key) {
    stopLive();
    const controller = new AbortController();
    state.liveAbort = controller;
    const setLiveState = (text) => {
      const node = $("#live-state");
      if (node) node.textContent = text;
    };
    try {
      const response = await fetch("/local/events?session=" + encodeURIComponent(key), {
        headers: state.token ? { Authorization: "Bearer " + state.token } : {},
        signal: controller.signal,
      });
      if (response.status === 401) {
        unauthorized();
        return;
      }
      if (!response.ok || !response.body) {
        setLiveState("Event stream unavailable (" + response.status + ")");
        return;
      }
      setLiveState("Listening for events");
      const reader = response.body.getReader();
      const decoder = new TextDecoder();
      let buffer = "";
      for (;;) {
        const { value, done } = await reader.read();
        if (done) break;
        buffer += decoder.decode(value, { stream: true });
        let boundary = buffer.indexOf("\n\n");
        while (boundary >= 0) {
          const block = buffer.slice(0, boundary);
          buffer = buffer.slice(boundary + 2);
          handleEventBlock(block, setLiveState);
          boundary = buffer.indexOf("\n\n");
        }
      }
      if (!controller.signal.aborted) setLiveState("Event stream closed");
    } catch (error) {
      if (!controller.signal.aborted) setLiveState("Event stream disconnected");
    }
  }

  function handleEventBlock(block, setLiveState) {
    let eventType = "message";
    const dataLines = [];
    for (const line of block.split("\n")) {
      if (line.startsWith("event: ")) eventType = line.slice(7);
      else if (line.startsWith("data: ")) dataLines.push(line.slice(6));
    }
    if (dataLines.length === 0) return;
    let event;
    try {
      event = JSON.parse(dataLines.join("\n"));
    } catch {
      return;
    }
    switch (event.type || eventType) {
      case "turn.started":
        setLiveState("Running turn " + (event.turn_id || ""));
        appendLive("\n[turn started]\n");
        break;
      case "model.delta":
        if (event.text) appendLive(event.text);
        break;
      case "tool.started":
        appendLive("\n[tool] " + (event.tool_name || "unknown") + "\n");
        break;
      case "tool.finished":
        appendLive("\n[tool finished] " + (event.tool_name || "unknown") + " " + (event.status || "") + "\n");
        break;
      case "turn.finished":
        setLiveState("Turn finished");
        appendLive("\n[turn finished]\n");
        if (state.sessionID) {
          const id = state.sessionID;
          setTimeout(() => {
            if (state.sessionID === id && !document.hidden) openSession(id).catch(() => {});
          }, 400);
        }
        break;
      case "session.error":
        setLiveState("Session error");
        appendLive("\n[error] " + (event.error?.message || "unknown error") + "\n");
        break;
      default:
        break;
    }
  }

  function progressBar(percent) {
    const value = Math.max(0, Math.min(100, Number(percent) || 0));
    const progress = el("progress", { max: "100", value: String(value) });
    progress.className = value >= 90 ? "error" : value >= 70 ? "warn" : "";
    return progress;
  }

  async function loadMemory() {
    clearError();
    const sections = await api("/local/dashboard/memory");
    const target = $("#memory-sections");
    if (!sections.length) {
      target.replaceChildren(empty("No memory files."));
      return;
    }
    target.replaceChildren(...sections.map((section) => card(section.target.toUpperCase(),
      el("div", { class: "meta" },
        el("span", { text: section.chars + " / " + section.limit + " chars" }),
        el("span", { text: section.remaining + " remaining" }),
        el("span", { text: section.percent + "%" })),
      progressBar(section.percent),
      section.entries.length
        ? el("div", {}, section.entries.map((entry) => el("div", { class: "memory-entry", text: entry })))
        : empty("No entries."))));
  }

  async function loadSkills() {
    clearError();
    const skills = await api("/local/dashboard/skills");
    const rows = skills.map((skill) => [
      el("div", {},
        el("div", { class: "cell-title", text: skill.name }),
        el("div", { class: "skill-desc", text: skill.description || "" })),
      skill.category || "—",
      skill.version || "—",
      skill.source || "—",
      skill.read_only ? "yes" : "no",
      (skill.tags || []).join(", ") || "—",
    ]);
    $("#skills-list").replaceChildren(makeTable([
      { label: "Skill" },
      { label: "Category" },
      { label: "Version" },
      { label: "Source" },
      { label: "Read-only" },
      { label: "Tags" },
    ], rows, { empty: "No skills discovered." }));
  }

  async function cronAction(id, action, name) {
    if (!window.confirm("Confirm " + action + " for cron job \"" + name + "\"?")) return;
    try {
      clearError();
      await api("/local/dashboard/cron/" + encodeURIComponent(id) + "/" + action, {
        method: "POST",
        body: JSON.stringify({ confirm: true }),
      });
      await loadCron();
    } catch (error) {
      if (!error.unauthorized) showError(error.message);
    }
  }

  async function showCronRuns(id) {
    clearError();
    const runs = await api("/local/dashboard/cron/" + encodeURIComponent(id) + "/runs?limit=20");
    const rows = runs.map((run) => [
      formatDate(run.started_at),
      run.ended_at ? duration(run.started_at, run.ended_at) : "—",
      statusBadge(run.status),
      run.session_id || "—",
      el("div", { class: "wrap-anywhere", text: run.error || run.output || "—" }),
    ]);
    const target = $("#cron-runs");
    target.hidden = false;
    target.replaceChildren(card("Recent runs",
      el("button", {
        type: "button",
        class: "button ghost small",
        text: "Close",
        onclick: () => { target.hidden = true; },
      }),
      makeTable([
        { label: "Started" },
        { label: "Duration" },
        { label: "Status" },
        { label: "Session" },
        { label: "Output / error" },
      ], rows, { empty: "No runs recorded." })));
  }

  async function loadCron() {
    clearError();
    const jobs = await api("/local/dashboard/cron");
    const rows = jobs.map((job) => [
      el("div", {},
        el("div", { class: "cell-title", text: job.name }),
        el("div", { class: "cell-sub mono", text: job.id })),
      el("div", {},
        el("div", { class: "mono", text: job.schedule_kind + " · " + job.schedule_expr }),
        job.script ? el("div", { class: "cell-sub", text: "script mode" }) : null),
      statusBadge(job.paused ? "paused" : (job.last_status || "scheduled")),
      formatTime(job.next_run_at),
      formatTime(job.last_run_at),
      el("div", { class: "actions" },
        el("button", {
          type: "button",
          class: "button ghost small",
          text: job.paused ? "Resume" : "Pause",
          onclick: () => cronAction(job.id, job.paused ? "resume" : "pause", job.name),
        }),
        el("button", {
          type: "button",
          class: "button ghost small",
          text: "Run now",
          onclick: () => cronAction(job.id, "run", job.name),
        }),
        el("button", {
          type: "button",
          class: "button ghost small",
          text: "Runs",
          onclick: () => showCronRuns(job.id).catch((error) => showError(error.message)),
        })),
    ]);
    $("#cron-list").replaceChildren(makeTable([
      { label: "Job" },
      { label: "Schedule" },
      { label: "Status" },
      { label: "Next run" },
      { label: "Last run" },
      { label: "Actions" },
    ], rows, { empty: "No cron jobs." }));
  }

  function kv(rows) {
    const list = el("dl", { class: "kv" });
    for (const [key, value] of rows) {
      list.append(el("dt", { text: key }));
      list.append(el("dd", {}, value instanceof Node ? value : document.createTextNode(String(value ?? "—"))));
    }
    return list;
  }

  async function loadConfig() {
    clearError();
    const config = await api("/local/dashboard/config");
    const providers = (config.providers || []).map((provider) => [
      el("div", {},
        el("div", { class: "cell-title", text: provider.name }),
        el("div", { class: "cell-sub", text: provider.type })),
      provider.base_url || "—",
      (provider.key_env || []).join(", ") || "—",
      provider.has_key ? "configured" : "missing",
      String(provider.key_count || 0),
    ]);
    const auxiliary = (config.auxiliary || []).map((aux) => [
      aux.task,
      aux.provider || "—",
      aux.model || "—",
      (aux.fallbacks || []).join(", ") || "—",
    ]);
    const target = $("#config-list");
    target.replaceChildren(
      card("Model", kv([
        ["Default", config.model.default || "—"],
        ["Fallbacks", (config.model.fallbacks || []).join(", ") || "—"],
        ["Max output tokens", config.model.max_output_tokens],
        ["Temperature", config.model.temperature],
      ])),
      card("Providers", makeTable([
        { label: "Provider" },
        { label: "Base URL" },
        { label: "Key env" },
        { label: "Credential" },
        { label: "Keys", num: true },
      ], providers, { empty: "No providers configured." })),
      card("Auxiliary routes", makeTable([
        { label: "Task" },
        { label: "Provider" },
        { label: "Model" },
        { label: "Fallbacks" },
      ], auxiliary, { empty: "No auxiliary routes configured." })),
      card("Agent", kv([
        ["Workspace", config.agent.workspace || "—"],
        ["Max iterations", config.agent.max_iterations],
        ["Max tokens / turn", config.agent.max_tokens_per_turn],
        ["Max cost / session", formatCost(config.agent.max_cost_per_session_usd)],
        ["Interrupt behavior", config.agent.interrupt_behavior],
      ])),
      card("Terminal", kv([
        ["Backend", config.terminal.backend],
        ["Timeout", config.terminal.timeout_seconds + "s"],
        ["Max output chars", config.terminal.max_output_chars],
        ["Docker image", config.terminal.docker_image || "—"],
        ["Docker network", config.terminal.docker_network || "—"],
        ["SSH host", config.terminal.ssh_host || "—"],
        ["SSH user", config.terminal.ssh_user || "—"],
        ["SSH workspace", config.terminal.ssh_workspace || "—"],
      ])),
      card("Approvals", kv([
        ["Mode", config.approvals.mode],
        ["Timeout", config.approvals.timeout_seconds + "s"],
        ["Headless cron mode", config.approvals.cron_mode],
        ["Allowlist entries", config.approvals.allowlist_entries],
      ])),
      card("Gateway and schedules", kv([
        ["Gateway enabled", String(config.gateway.enabled)],
        ["Default deny", String(config.gateway.default_deny)],
        ["Pairing", String(config.gateway.pairing)],
        ["Telegram", String(config.gateway.telegram_enabled)],
        ["Webhook", String(config.gateway.webhook_enabled)],
        ["Webhook routes", String(config.gateway.webhook_routes)],
        ["Cron enabled", String(config.cron.enabled)],
        ["Max parallel jobs", String(config.cron.max_parallel_jobs)],
        ["Cron timeout", config.cron.default_timeout_seconds + "s"],
        ["Delegation", String(config.delegation.enabled) + " · children " + config.delegation.max_concurrent_children],
      ])),
      card("Memory, skills and logging", kv([
        ["MEMORY.md limit", config.memory.memory_limit_chars + " chars"],
        ["USER.md limit", config.memory.user_limit_chars + " chars"],
        ["Auto curate", String(config.memory.auto_curate)],
        ["Skill index budget", String(config.skills.index_token_budget)],
        ["Agent may create skills", String(config.skills.allow_agent_create)],
        ["Log level / format", config.logging.level + " / " + config.logging.format],
        ["Log file", config.logging.file || "—"],
        ["Audit file", config.logging.audit_file || "—"],
      ])));
  }

  async function loadLogs() {
    clearError();
    const limit = Math.max(1, Math.min(500, Number($("#log-limit").value) || 200));
    const events = await api("/local/dashboard/logs?limit=" + limit);
    const rows = events.map((event) => [
      formatTime(event.time),
      el("span", { class: "mono", text: event.type || "—" }),
      statusBadge(event.status || "—"),
      el("span", { class: "mono", text: event.session_id || "—" }),
      el("span", { class: "mono", text: event.job_id || "—" }),
      el("div", { class: "wrap-anywhere", text: event.detail || "—" }),
    ]);
    $("#logs-list").replaceChildren(makeTable([
      { label: "Time" },
      { label: "Type" },
      { label: "Status" },
      { label: "Session" },
      { label: "Job" },
      { label: "Detail" },
    ], rows, { empty: "No audit events yet." }));
  }

  async function loadUsage() {
    clearError();
    const params = new URLSearchParams();
    const since = $("#usage-since").value.trim();
    const until = $("#usage-until").value.trim();
    const model = $("#usage-model").value.trim();
    const session = $("#usage-session").value.trim();
    if (since) params.set("since", since);
    if (until) params.set("until", until);
    if (model) params.set("model", model);
    if (session) params.set("session", session);
    const suffix = params.toString() ? "?" + params.toString() : "";
    const summary = await api("/local/dashboard/usage" + suffix);
    const byModel = (summary.by_model || []).map((group) => [
      el("span", { class: "mono", text: group.key || "—" }),
      String(group.calls || 0),
      compactNumber(group.usage?.input_tokens || 0),
      compactNumber(group.usage?.output_tokens || 0),
      formatCost(group.usage?.cost_usd || 0),
    ]);
    const byDay = (summary.by_day || []).map((group) => [
      group.key || "—",
      String(group.calls || 0),
      compactNumber(group.usage?.input_tokens || 0),
      compactNumber(group.usage?.output_tokens || 0),
      formatCost(group.usage?.cost_usd || 0),
    ]);
    const bySession = (summary.by_session || []).slice(0, 50).map((group) => [
      el("span", { class: "mono", text: group.key || "—" }),
      String(group.calls || 0),
      formatCost(group.usage?.cost_usd || 0),
    ]);
    $("#usage-summary").replaceChildren(
      card("Summary", usageTiles(summary)),
      card("By model", makeTable([
        { label: "Model" },
        { label: "Calls", num: true },
        { label: "Input", num: true },
        { label: "Output", num: true },
        { label: "Cost", num: true },
      ], byModel, { empty: "No usage events." })),
      card("By day (UTC)", makeTable([
        { label: "Day" },
        { label: "Calls", num: true },
        { label: "Input", num: true },
        { label: "Output", num: true },
        { label: "Cost", num: true },
      ], byDay, { empty: "No usage events." })),
      card("By session", makeTable([
        { label: "Session" },
        { label: "Calls", num: true },
        { label: "Cost", num: true },
      ], bySession, { empty: "No usage events." })));
  }

  const loaders = {
    overview: loadOverview,
    sessions: loadSessions,
    memory: loadMemory,
    skills: loadSkills,
    cron: loadCron,
    usage: loadUsage,
    logs: loadLogs,
    config: loadConfig,
    health: async () => {
      clearError();
      await renderHealth($("#health-list"));
    },
  };

  async function loadTab(name = state.tab) {
    const loader = loaders[name];
    if (!loader) return;
    const panel = $("#tab-" + name);
    if (!state.token && name !== "overview" && name !== "health") {
      if (!panel.querySelector("[data-requires-token]")) {
        panel.append(el("p", { class: "banner", "data-requires-token": true, text: "Enter the local API token to load this section." }));
      }
      return;
    }
    const hint = panel.querySelector("[data-requires-token]");
    if (hint) hint.remove();
    try {
      await loader();
    } catch (error) {
      if (!error.unauthorized) showError(error.message);
    }
  }

  function showTab(name) {
    state.tab = name;
    for (const button of $$(".tab")) {
      button.setAttribute("aria-selected", String(button.dataset.tab === name));
    }
    for (const panel of $$(".panel")) {
      panel.hidden = panel.id !== "tab-" + name;
    }
    loadTab(name);
  }

  function init() {
    const saved = sessionStorage.getItem(TOKEN_KEY);
    if (saved) state.token = saved;

    for (const button of $$(".tab")) {
      button.addEventListener("click", () => showTab(button.dataset.tab));
    }
    for (const button of $$("[data-refresh]")) {
      button.addEventListener("click", () => loadTab(button.dataset.refresh));
    }
    $("#token-button").addEventListener("click", () => openTokenDialog(""));
    $("#token-cancel").addEventListener("click", () => $("#token-dialog").close());
    $("#token-form").addEventListener("submit", (event) => {
      event.preventDefault();
      const value = $("#token-input").value.trim();
      if (!value) return;
      state.token = value;
      sessionStorage.setItem(TOKEN_KEY, value);
      $("#token-dialog").close();
      verifyToken().then((ok) => {
        if (ok) showTab(state.tab);
      });
    });
    $("#usage-form").addEventListener("submit", (event) => {
      event.preventDefault();
      loadUsage().catch((error) => {
        if (!error.unauthorized) showError(error.message);
      });
    });

    showTab("overview");
    if (!state.token) {
      setStatus("Token required", "warn");
      openTokenDialog("");
      return;
    }
    verifyToken();
  }

  init();
})();
