(() => {
  "use strict";

  const TOKEN_KEY = "shelton.token";
  const CHAT_DEFAULT_KEY = "web:local:default";
  const CHAT_MAX_PROMPT_BYTES = 64 * 1024;
  const CHAT_REFRESH_DELAY = 400;
  const state = {
    token: "",
    tab: "overview",
    liveAbort: null,
    sessionID: "",
  };

  // The chat panel is a thin Local API client: it never talks to SQLite and
  // everything it renders is plain text. The token stays in sessionStorage.
  const chatState = {
    key: "",
    connected: false,
    feature: false,
    workspace: "",
    knownSessions: new Set(),
    abort: null,
    reconnectTimer: 0,
    reconnectDelay: 1000,
    generation: 0,
    streaming: false,
    turn: null,
    activeSessionID: "",
    approvals: new Map(),
    attachmentsFeature: false,
    pendingAttachments: [],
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

  function safeLink(url) {
    const raw = String(url || "").trim();
    if (!raw) return "";
    try {
      const parsed = new URL(raw, location.origin);
      if (parsed.origin === location.origin) return parsed.pathname + parsed.search + parsed.hash;
      if (parsed.protocol === "http:" || parsed.protocol === "https:" || parsed.protocol === "mailto:") {
        return raw;
      }
    } catch {
      return "";
    }
    return "";
  }

  function inlineMarkdown(text) {
    const fragment = document.createDocumentFragment();
    let plain = "";
    const flush = () => {
      if (!plain) return;
      fragment.append(document.createTextNode(plain));
      plain = "";
    };
    const append = (node) => {
      flush();
      fragment.append(node);
    };
    const source = String(text || "");
    for (let i = 0; i < source.length;) {
      if (source[i] === "\\" && i + 1 < source.length) {
        plain += source[i + 1];
        i += 2;
        continue;
      }
      if (source[i] === "`") {
        const close = source.indexOf("`", i + 1);
        if (close > i) {
          append(el("code", { text: source.slice(i + 1, close) }));
          i = close + 1;
          continue;
        }
      }
      if (source.startsWith("![", i)) {
        const labelEnd = source.indexOf("](", i + 2);
        const urlEnd = labelEnd >= 0 ? source.indexOf(")", labelEnd + 2) : -1;
        if (labelEnd > i && urlEnd > labelEnd) {
          plain += source.slice(i + 2, labelEnd);
          i = urlEnd + 1;
          continue;
        }
      }
      if (source[i] === "[" && !source.startsWith("[^", i)) {
        const labelEnd = source.indexOf("](", i + 1);
        const urlEnd = labelEnd >= 0 ? source.indexOf(")", labelEnd + 2) : -1;
        if (labelEnd > i && urlEnd > labelEnd) {
          const href = safeLink(source.slice(labelEnd + 2, urlEnd));
          const label = source.slice(i + 1, labelEnd);
          if (href) {
            const link = el("a", { href, target: "_blank", rel: "noopener noreferrer" },
              inlineMarkdown(label));
            append(link);
            i = urlEnd + 1;
            continue;
          }
        }
      }
      const strong = source.startsWith("**", i) || source.startsWith("__", i);
      if (strong) {
        const marker = source.slice(i, i + 2);
        const close = source.indexOf(marker, i + 2);
        if (close > i + 2) {
          append(el("strong", {}, inlineMarkdown(source.slice(i + 2, close))));
          i = close + 2;
          continue;
        }
      }
      if (source.startsWith("~~", i)) {
        const close = source.indexOf("~~", i + 2);
        if (close > i + 2) {
          append(el("del", {}, inlineMarkdown(source.slice(i + 2, close))));
          i = close + 2;
          continue;
        }
      }
      if (source[i] === "*" || source[i] === "_") {
        const marker = source[i];
        const close = source.indexOf(marker, i + 1);
        if (close > i + 1 && source[i + 1] !== " " && source[close - 1] !== " ") {
          append(el("em", {}, inlineMarkdown(source.slice(i + 1, close))));
          i = close + 1;
          continue;
        }
      }
      plain += source[i];
      i += 1;
    }
    flush();
    return fragment;
  }

  function isBlockStart(line) {
    return /^\s*(```|#{1,6}\s|>\s?|[-*+]\s+|\d+[.)]\s+)/.test(line) ||
      /^\s*([-*_])\1\1+\s*$/.test(line);
  }

  function markdownBlocks(text) {
    const fragment = document.createDocumentFragment();
    const lines = String(text || "").replace(/\r\n?/g, "\n").split("\n");
    let i = 0;
    while (i < lines.length) {
      const line = lines[i];
      if (!line.trim()) {
        i += 1;
        continue;
      }
      const fence = line.match(/^\s*```([A-Za-z0-9_.+-]*)\s*$/);
      if (fence) {
        const body = [];
        i += 1;
        while (i < lines.length && !/^\s*```\s*$/.test(lines[i])) {
          body.push(lines[i]);
          i += 1;
        }
        if (i < lines.length) i += 1;
        const code = el("code", { text: body.join("\n") });
        if (fence[1]) code.className = "language-" + fence[1];
        fragment.append(el("pre", {}, code));
        continue;
      }
      const heading = line.match(/^(#{1,6})\s+(.+?)\s*#*\s*$/);
      if (heading) {
        const level = Math.min(6, heading[1].length);
        fragment.append(el("h" + level, {}, inlineMarkdown(heading[2])));
        i += 1;
        continue;
      }
      if (/^\s*([-*_])\1\1+\s*$/.test(line)) {
        fragment.append(el("hr"));
        i += 1;
        continue;
      }
      if (/^\s*>\s?/.test(line)) {
        const quoted = [];
        while (i < lines.length && /^\s*>\s?/.test(lines[i])) {
          quoted.push(lines[i].replace(/^\s*>\s?/, ""));
          i += 1;
        }
        fragment.append(el("blockquote", {}, markdownBlocks(quoted.join("\n"))));
        continue;
      }
      const list = line.match(/^\s*([-*+]|\d+[.)])\s+(.*)$/);
      if (list) {
        const ordered = /^\d/.test(list[1]);
        const listNode = el(ordered ? "ol" : "ul");
        while (i < lines.length) {
          const item = lines[i].match(/^\s*([-*+]|\d+[.)])\s+(.*)$/);
          if (!item || /^\d/.test(item[1]) !== ordered) break;
          const li = el("li");
          const task = item[2].match(/^\[([ xX])\]\s+(.*)$/);
          if (task) {
            li.append(el("input", { type: "checkbox", disabled: true }));
            if (task[1].toLowerCase() === "x") li.firstChild.checked = true;
            li.append(inlineMarkdown(task[2]));
          } else {
            li.append(inlineMarkdown(item[2]));
          }
          listNode.append(li);
          i += 1;
        }
        fragment.append(listNode);
        continue;
      }
      if (line.includes("|") && i + 1 < lines.length &&
          /^\s*\|?[\s:|-]+\|?\s*$/.test(lines[i + 1])) {
        const cells = (row) => row.replace(/^\s*\|/, "").replace(/\|\s*$/, "").split("|").map((cell) => cell.trim());
        const table = el("table");
        const headRow = el("tr");
        for (const cell of cells(line)) headRow.append(el("th", {}, inlineMarkdown(cell)));
        table.append(el("thead", {}, headRow));
        const body = el("tbody");
        i += 2;
        while (i < lines.length && lines[i].includes("|") && lines[i].trim()) {
          const row = el("tr");
          for (const cell of cells(lines[i])) row.append(el("td", {}, inlineMarkdown(cell)));
          body.append(row);
          i += 1;
        }
        table.append(body);
        fragment.append(table);
        continue;
      }
      const paragraph = [];
      while (i < lines.length && lines[i].trim() && !isBlockStart(lines[i])) {
        paragraph.push(lines[i].trim());
        i += 1;
      }
      if (paragraph.length === 0) {
        paragraph.push(lines[i].trim());
        i += 1;
      }
      const p = el("p");
      paragraph.forEach((part, index) => {
        if (index) p.append(el("br"));
        p.append(inlineMarkdown(part));
      });
      fragment.append(p);
    }
    return fragment;
  }

  function markdownBody(text, extraClass = "") {
    const body = el("div", { class: "message-text markdown-body" + (extraClass ? " " + extraClass : "") });
    body.append(markdownBlocks(text));
    return body;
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

  function queueSummary(queue) {
    if (!queue) return "—";
    const parts = [];
    if (queue.queued) parts.push("queued " + queue.queued);
    if (queue.dispatched) parts.push("running " + queue.dispatched);
    if (queue.interrupted) parts.push("interrupted " + queue.interrupted);
    if (!parts.length) return "—";
    if (queue.oldest_queued_at) parts.push("oldest " + duration(queue.oldest_queued_at));
    return parts.join(" · ");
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
        const cell = el("td", {
          class: header.num ? "num" : "",
          "data-label": header.label || "",
        });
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
    for (const selector of ["#conn-status", "#sidebar-status"]) {
      const pill = $(selector);
      if (!pill) continue;
      pill.textContent = text;
      pill.className = "pill " + (kind || "");
    }
  }

  async function loadSidebarHealth() {
    try {
      const report = await publicJSON("/healthz");
      const version = $("#sidebar-version");
      if (version) version.textContent = report.version || "";
    } catch {
      // The connection status already reports an unreachable runtime.
    }
  }

  function unauthorized() {
    state.token = "";
    sessionStorage.removeItem(TOKEN_KEY);
    chatResetForToken();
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
      const error = new Error(message);
      error.status = response.status;
      error.payload = payload;
      throw error;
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
      await loadSidebarRecent();
      return true;
    } catch (error) {
      if (!error.unauthorized) {
        setStatus("Disconnected", "error");
        showError(error.message);
      }
      return false;
    }
  }

  async function loadSidebarRecent() {
    const group = $("#sidebar-recent-group");
    const target = $("#sidebar-recent");
    if (!group || !target) return;
    if (!state.token) {
      group.hidden = true;
      target.replaceChildren();
      return;
    }
    try {
      const sessions = await api("/local/dashboard/sessions?limit=6");
      if (!sessions.length) {
        group.hidden = true;
        target.replaceChildren();
        return;
      }
      target.replaceChildren(...sessions.map((session) => el("button", {
        type: "button",
        class: "sidebar-recent-item",
        title: session.id,
        text: session.conversation_title || session.id.slice(0, 18),
        onclick: () => {
          openSessionFromSidebar(session.id).catch((error) => {
            if (!error.unauthorized) showError(error.message);
          });
        },
      })));
      group.hidden = false;
    } catch (error) {
      if (error.unauthorized) {
        group.hidden = true;
        target.replaceChildren();
      }
    }
  }

  async function openSessionFromSidebar(id) {
    showTab("sessions", { skipLoad: true });
    await loadSessions();
    await openSession(id);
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
    const includeArchived = $("#session-archived") && $("#session-archived").checked;
    const sessions = await api("/local/dashboard/sessions?limit=" + limit +
      (includeArchived ? "&include_archived=true" : ""));
    const detail = $("#session-detail");
    detail.hidden = true;
    const empty = $("#session-empty");
    if (empty) empty.hidden = false;
    const panel = $("#tab-sessions");
    if (panel) panel.classList.remove("showing-detail");
    const rows = sessions.map((session) => [
      formatDate(session.started_at),
      el("div", {},
        el("div", { class: "cell-title", text: session.conversation_title || session.id }),
        el("div", { class: "cell-sub", text: session.id + (session.session_key ? " · " + session.session_key : "") })),
      session.conversation_kind || "—",
      session.source || "—",
      session.model || "—",
      el("span", {}, statusBadge(session.status),
        session.archived ? el("span", { class: "badge", text: " archived" }) : null),
      el("span", { class: "mono", text: queueSummary(session.queue) }),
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
      { label: "Queue" },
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

  async function resumeSessionFromDashboard(id, existingKey) {
    const key = window.prompt("Session key to resume into", existingKey || "web:local:default");
    if (!key) return;
    try {
      await api("/local/sessions/" + encodeURIComponent(id) + "/resume", {
        method: "POST",
        body: JSON.stringify({ key: key.trim(), switch: true }),
      });
      const input = $("#chat-key");
      if (input) input.value = key.trim();
      showTab("chat");
      await loadChat();
      chatSetStatus("Resumed session " + id);
    } catch (error) {
      if (!error.unauthorized) showError(error.message);
    }
  }

  async function forkSessionFromDashboard(id) {
    const suffix = Date.now().toString(36);
    const key = window.prompt("New session key for the fork", "web:local:fork-" + suffix);
    if (!key) return;
    const title = window.prompt("Fork title (optional)", "Forked conversation") || "";
    const before = window.prompt("Fork before message id (optional; empty = latest)", "") || "";
    const payload = { key: key.trim(), title };
    if (before.trim()) payload.before_message_id = before.trim();
    try {
      const result = await api("/local/sessions/" + encodeURIComponent(id) + "/fork", {
        method: "POST",
        body: JSON.stringify(payload),
      });
      const input = $("#chat-key");
      if (input) input.value = result.session_key || key.trim();
      showTab("chat");
      await loadChat();
      chatSetStatus("Forked to " + (result.session_key || key.trim()));
    } catch (error) {
      if (!error.unauthorized) showError(error.message);
    }
  }

  async function archiveSessionFromDashboard(id) {
    if (!window.confirm("Archive this conversation? History is kept and can be unarchived.")) return;
    try {
      await api("/local/sessions/" + encodeURIComponent(id) + "/archive", {
        method: "POST",
        body: JSON.stringify({ reason: "dashboard" }),
      });
      showTab("sessions");
      await loadSessions();
    } catch (error) {
      if (!error.unauthorized) showError(error.message);
    }
  }

  async function unarchiveSessionFromDashboard(id) {
    if (!window.confirm("Restore this archived conversation?")) return;
    try {
      await api("/local/sessions/" + encodeURIComponent(id) + "/unarchive", {
        method: "POST",
        body: JSON.stringify({}),
      });
      await openSession(id);
      await loadSessions();
    } catch (error) {
      if (!error.unauthorized) showError(error.message);
    }
  }

  function messageArticle(message) {
    const role = message.role || "unknown";
    const head = el("div", { class: "message-head" },
      el("span", { class: "badge", text: role }),
      message.tool_name ? el("span", { class: "mono", text: message.tool_name }) : null,
      message.has_tool_calls ? el("span", { text: "tool calls" }) : null,
      el("span", { text: formatTime(message.created_at) }));
    const text = message.text || "";
    const body = role === "user" || role === "assistant"
      ? markdownBody(text)
      : el("pre", { class: "message-text", text });
    return el("article", { class: "message role-" + role }, head, body);
  }

  function renderMessages(messages) {
    if (!messages || messages.length === 0) return empty("No messages in this session segment.");
    const list = el("div", { class: "stack" });
    for (const message of messages) {
      list.append(messageArticle(message));
    }
    return list;
  }

  async function openSession(id) {
    clearError();
    stopLive();
    state.sessionID = id;
    const detail = await api("/local/dashboard/sessions/" + encodeURIComponent(id) + "?limit=300");
    const target = $("#session-detail");
    const empty = $("#session-empty");
    if (empty) empty.hidden = true;
    target.hidden = false;
    const panel = $("#tab-sessions");
    if (panel) panel.classList.add("showing-detail");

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
        el("div", { class: "detail-actions" },
          el("button", {
            type: "button", class: "button small", text: "Resume",
            onclick: () => resumeSessionFromDashboard(detail.id, detail.session_key),
          }),
          el("button", {
            type: "button", class: "button ghost small", text: "Fork",
            onclick: () => forkSessionFromDashboard(detail.id),
          }),
          detail.archived
            ? el("button", {
                type: "button", class: "button small", text: "Unarchive",
                onclick: () => unarchiveSessionFromDashboard(detail.id),
              })
            : el("button", {
                type: "button", class: "button danger small", text: "Archive",
                onclick: () => archiveSessionFromDashboard(detail.id),
              }),
          el("button", {
            type: "button",
            class: "button ghost small",
            text: "Close",
            onclick: () => {
              stopLive();
              target.hidden = true;
              if (empty) empty.hidden = false;
              if (panel) panel.classList.remove("showing-detail");
              state.sessionID = "";
            },
          }))),
      el("div", { class: "meta" },
        el("span", { text: "Started " + formatTime(detail.started_at) }),
        el("span", { text: "Duration " + duration(detail.started_at, detail.ended_at) }),
        el("span", { text: "Messages " + (detail.message_count || 0) }),
        el("span", { text: "Tool calls " + (detail.tool_call_count || 0) }),
        el("span", { text: "Queue " + queueSummary(detail.queue) }),
        el("span", { text: "Cost " + formatCost(detail.usage?.cost_usd || 0) })),
      el("div", { class: "stat-grid" },
        stat("Input tokens", compactNumber(detail.usage?.input_tokens || 0)),
        stat("Output tokens", compactNumber(detail.usage?.output_tokens || 0)),
        stat("Cache read", compactNumber(detail.usage?.cache_read_tokens || 0)),
        stat("Reasoning", compactNumber(detail.usage?.reasoning_tokens || 0))));

    const parts = [];
    if (detail.archived) {
      parts.push(el("p", { class: "banner", role: "status",
        text: "This conversation is archived. Unarchive it to continue chatting." }));
    }
    parts.push(overview);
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

  // --- Chat panel ---------------------------------------------------------
  //
  // The panel talks only to /local/* endpoints. History is reloaded after
  // reconnects and after every finished turn; individual SSE frames are never
  // treated as durable delivery.

  function chatTextBytes(value) {
    return new TextEncoder().encode(value).length;
  }

  function validChatKey(value) {
    const key = String(value || "").trim();
    if (!key || chatTextBytes(key) > 200) return false;
    const parts = key.split(":");
    if (parts.length < 2) return false;
    return parts.every((part) => /^[A-Za-z0-9._-]+$/.test(part));
  }

  function chatSetMode(text, kind) {
    const badge = $("#chat-mode");
    badge.textContent = text;
    badge.className = "badge " + (kind || "");
  }

  function chatSetStatus(text, kind) {
    const node = $("#chat-status");
    node.textContent = text;
    node.className = kind === "error" ? "banner error" : "hint";
  }

  function chatClearError() {
    const node = $("#chat-error");
    node.hidden = true;
    node.textContent = "";
  }

  function chatShowError(message) {
    const node = $("#chat-error");
    node.hidden = false;
    node.textContent = String(message || "Request failed.");
  }

  function chatScroll() {
    const log = $("#chat-log");
    log.scrollTop = log.scrollHeight;
  }

  function chatRenderHistory(messages) {
    chatState.turn = null;
    const log = $("#chat-log");
    if (!messages || messages.length === 0) {
      log.replaceChildren(empty("No messages in this session yet."));
    } else {
      log.replaceChildren(...messages.map(messageArticle));
    }
    chatScroll();
  }

  function chatAppendMessage(role, text) {
    $("#chat-log").append(messageArticle({ role, text }));
    chatScroll();
  }

  function chatNotice(text) {
    $("#chat-log").append(el("article", { class: "message chat-notice" },
      el("div", { class: "message-head" }, el("span", { class: "badge", text: "local" })),
      el("pre", { class: "message-text", text: String(text || "") })));
    chatScroll();
  }

  function chatTurnNode() {
    if (chatState.turn && chatState.turn.finished) chatState.turn = null;
    if (chatState.turn) return chatState.turn;
    const status = el("span", { class: "hint", text: "Running…" });
    const thinking = el("pre", { class: "chat-thinking", text: "" });
    const thinkingBox = el("details", { class: "chat-thinking-box" },
      el("summary", { text: "Thinking" }), thinking);
    thinkingBox.hidden = true;
    const tools = el("div", { class: "chat-tools" });
    const toolsSummary = el("summary", { text: "Tool activity" });
    const toolsBox = el("details", { class: "chat-tool-box" }, toolsSummary, tools);
    toolsBox.hidden = true;
    const body = el("pre", { class: "message-text chat-text", text: "" });
    const article = el("article", { class: "message role-assistant chat-turn" },
      el("div", { class: "message-head" },
        el("span", { class: "badge", text: "assistant" }), status),
      thinkingBox, toolsBox, body);
    $("#chat-log").append(article);
    chatScroll();
    chatState.turn = {
      article, status, thinking, thinkingBox, tools, toolsSummary, toolsBox, body,
      toolMap: new Map(), finished: false,
    };
    return chatState.turn;
  }

  function chatToolUpdate(event, stateText, outputText) {
    const turn = chatTurnNode();
    const id = event.tool_call_id || event.tool_name || "tool";
    let row = turn.toolMap.get(id);
    if (!row) {
      row = {
        status: el("span", { class: "hint", text: "" }),
        output: el("pre", { class: "chat-tool-output", text: "" }),
      };
      turn.tools.append(el("div", { class: "chat-tool" },
        el("div", { class: "chat-tool-name mono", text: event.tool_name || "tool" }),
        row.status, row.output));
      turn.toolMap.set(id, row);
      turn.toolsBox.hidden = false;
      turn.toolsSummary.textContent = "Tool activity (" + turn.toolMap.size + ")";
    }
    row.status.textContent = stateText;
    if (outputText) row.output.textContent = String(outputText).slice(0, 8192);
    chatScroll();
  }

  function chatApprovalCard(event) {
    const data = event.data || {};
    const id = data.approval_id;
    if (!id || chatState.approvals.has(id)) return;
    const reasons = Array.isArray(data.reasons) ? data.reasons : [];
    const summary = el("p", { class: "meta", text: [data.risk, ...reasons].filter(Boolean).join(" · ") });
    const actions = el("div", { class: "chat-approval-actions" });
    const status = el("p", { class: "hint", text: "Waiting for your decision." });
    const record = { id, actions, status, busy: false, resolved: false };
    const option = (label, decision, kind) => el("button", {
      type: "button",
      class: "button " + (kind || ""),
      text: label,
      onclick: () => { chatResolveApproval(record, decision); },
    });
    actions.append(
      option("Allow once", "once"),
      option("Allow session", "session"),
      option("Deny", "deny", "danger"));
    chatState.approvals.set(id, record);
    $("#chat-log").append(el("article", { class: "card chat-approval" },
      el("h3", { text: "Approval required" }),
      el("pre", { class: "chat-approval-command", text: data.command || "(command unavailable)" }),
      summary, actions, status));
    chatScroll();
  }

  async function chatResolveApproval(record, decision) {
    if (!record || record.busy || record.resolved) return;
    record.busy = true;
    for (const button of record.actions.querySelectorAll("button")) button.disabled = true;
    record.status.textContent = "Submitting " + decision + "…";
    try {
      await api("/local/approvals/" + encodeURIComponent(record.id), {
        method: "POST",
        body: JSON.stringify({ decision }),
      });
      record.resolved = true;
      record.status.textContent = "Resolved: " + decision;
    } catch (error) {
      if (error.unauthorized) return;
      if (error.status === 404 || error.status === 409) {
        record.resolved = true;
        record.status.textContent = "Already resolved elsewhere.";
        return;
      }
      record.busy = false;
      for (const button of record.actions.querySelectorAll("button")) button.disabled = false;
      record.status.textContent = "Failed: " + error.message;
      chatShowError(error.message);
    }
  }

  function chatApprovalResolved(event) {
    const data = event.data || {};
    const record = chatState.approvals.get(data.approval_id);
    if (!record) return;
    record.resolved = true;
    for (const button of record.actions.querySelectorAll("button")) button.disabled = true;
    record.status.textContent = data.decision ? "Resolved: " + data.decision : "Resolved.";
  }

  function chatRenderTurnMarkdown(turn) {
    if (!turn || !turn.body || turn.body.classList.contains("markdown-body")) return;
    const body = markdownBody(turn.body.textContent || "", "chat-text");
    turn.article.replaceChild(body, turn.body);
    turn.body = body;
  }

  function chatFinishTurn(event, generation) {
    const status = event.status || "completed";
    if (chatState.turn) {
      chatState.turn.status.textContent = "Finished: " + status;
      if (!chatState.turn.body.textContent && status === "canceled") {
        chatState.turn.body.textContent = "[canceled before a reply]";
      }
      chatRenderTurnMarkdown(chatState.turn);
      chatState.turn.finished = true;
    }
    chatState.streaming = false;
    chatSetStatus("Connected to " + chatState.key + " · turn " + status);
    chatScheduleRefresh(generation);
    loadSidebarRecent().catch(() => {});
  }

  function chatSessionError(event, generation) {
    const message = String(event.error?.message || "Session failed.").slice(0, 2000);
    chatShowError(message);
    if (chatState.turn) {
      chatState.turn.status.textContent = "Error";
      chatRenderTurnMarkdown(chatState.turn);
      chatState.turn.finished = true;
    }
    chatState.streaming = false;
    chatScheduleRefresh(generation);
  }

  function chatHandleEvent(event, generation) {
    if (generation !== chatState.generation) return;
    const type = event.type || "";
    const sid = typeof event.session_id === "string" ? event.session_id : "";
    // Terminal events are always adopted so a missed turn.started cannot wedge
    // the panel; compression switches to a new child session id.
    const adopted = type === "turn.started" || type === "context.compressed" ||
      type === "turn.finished" || type === "session.error";
    if (sid && !adopted && chatState.knownSessions.size > 0 && !chatState.knownSessions.has(sid)) return;
    if (sid && adopted) chatState.knownSessions.add(sid);
    switch (type) {
      case "turn.started":
        chatState.streaming = true;
        chatTurnNode().status.textContent = "Running…";
        break;
      case "model.delta": {
        if (!event.text) break;
        const turn = chatTurnNode();
        turn.body.textContent += event.text;
        chatScroll();
        break;
      }
      case "model.reasoning": {
        if (!event.text) break;
        const turn = chatTurnNode();
        turn.thinking.textContent += event.text;
        turn.thinkingBox.hidden = false;
        chatScroll();
        break;
      }
      case "tool.started":
        chatToolUpdate(event, event.status || "running", "");
        break;
      case "tool.progress":
        chatToolUpdate(event, event.status || "running", event.text || "");
        break;
      case "tool.finished":
        chatToolUpdate(event, event.status || "finished", event.text || "");
        break;
      case "approval.requested":
        chatApprovalCard(event);
        break;
      case "approval.resolved":
        chatApprovalResolved(event);
        break;
      case "context.compressed":
        chatNotice(event.text || "Context compacted; continuing in a new session segment.");
        break;
      case "turn.finished":
        chatFinishTurn(event, generation);
        break;
      case "session.error":
        chatSessionError(event, generation);
        break;
      default:
        break;
    }
  }

  function chatHandleBlock(block, generation) {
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
    if (!event.type) event.type = eventType;
    chatHandleEvent(event, generation);
  }

  async function chatLoadModels() {
    const select = $("#chat-model");
    if (!select) return;
    const catalog = await api("/local/models");
    const current = select.value;
    select.replaceChildren();
    const items = catalog.models || [];
    const seen = new Set();
    for (const item of items) {
      if (seen.has(item.id)) continue;
      seen.add(item.id);
      const option = el("option", { value: item.id, text: item.id });
      if (item.id === catalog.default) option.dataset.default = "true";
      select.append(option);
    }
    if (current && seen.has(current)) select.value = current;
    else if (catalog.default && seen.has(catalog.default)) select.value = catalog.default;
  }

  async function chatLoadModelState() {
    if (!chatState.key || !state.token) return;
    const response = await api("/local/sessions/" + encodeURIComponent(chatState.key) + "/model");
    const select = $("#chat-model");
    if (select && response.model) {
      chatState.currentModel = response.model;
      if (![...select.options].some((option) => option.value === response.model)) {
        select.append(el("option", { value: response.model, text: response.model }));
      }
      select.value = response.model;
      select.disabled = Boolean(response.busy || response.archived);
    }
    const note = $("#chat-model-note");
    if (note) {
      if (response.last_turn && response.last_turn.fallback_used) {
        note.textContent = "fallback: " + (response.last_turn.actual_model || "unknown");
      } else if (response.archived) {
        note.textContent = "archived";
      } else {
        note.textContent = "";
      }
    }
  }

  async function chatSwitchModel(event) {
    const select = event.target;
    const model = select.value;
    try {
      const response = await api("/local/sessions/" + encodeURIComponent(chatState.key) + "/model", {
        method: "POST",
        body: JSON.stringify({ model }),
      });
      chatSetStatus("Model: " + (response.model || model));
      await chatLoadModelState();
    } catch (error) {
      select.value = chatState.currentModel || select.value;
      if (!error.unauthorized) chatShowError(error.message);
    }
  }

  async function chatRefresh(generation) {
    if (!chatState.key || generation !== chatState.generation) return;
    const key = chatState.key;
    const status = await api("/local/sessions/" + encodeURIComponent(key));
    if (generation !== chatState.generation) return;
    if (status.session_id) {
      chatState.activeSessionID = status.session_id;
      chatState.knownSessions.add(status.session_id);
    }
    const messages = await api("/local/sessions/" + encodeURIComponent(key) + "/messages?limit=100");
    if (generation !== chatState.generation) return;
    if (messages.session_id) chatState.knownSessions.add(messages.session_id);
    if (chatState.streaming) return; // a live turn owns the DOM
    chatRenderHistory(messages.messages || []);
    await chatLoadModels().catch(() => {});
    await chatLoadModelState().catch(() => {});
    chatSetStatus("Connected to " + key + " · " + (chatState.feature ? "control plane" : "legacy messages"));
  }

  function chatScheduleRefresh(generation) {
    setTimeout(() => {
      if (generation !== chatState.generation || chatState.streaming) return;
      chatRefresh(generation).catch(() => {});
    }, CHAT_REFRESH_DELAY);
  }

  function chatStopStream() {
    chatState.generation++;
    if (chatState.abort) {
      chatState.abort.abort();
      chatState.abort = null;
    }
    if (chatState.reconnectTimer) {
      clearTimeout(chatState.reconnectTimer);
      chatState.reconnectTimer = 0;
    }
  }

  function chatResetForToken() {
    chatStopStream();
    chatState.connected = false;
    chatState.feature = false;
    chatState.streaming = false;
    chatState.turn = null;
    chatState.activeSessionID = "";
    chatState.approvals.clear();
    chatSetMode("not connected", "");
    chatSetStatus("Enter the local API token to chat.", "warn");
  }

  function chatReconnect(generation) {
    if (generation !== chatState.generation || chatState.reconnectTimer) return;
    const delay = chatState.reconnectDelay;
    chatState.reconnectDelay = Math.min(delay * 2, 5000);
    chatState.reconnectTimer = setTimeout(() => {
      chatState.reconnectTimer = 0;
      if (generation !== chatState.generation) return;
      chatRefresh(generation).catch(() => {}).finally(() => {
        if (generation === chatState.generation) startChatStream(generation);
      });
    }, delay);
  }

  async function startChatStream(generation) {
    if (generation !== chatState.generation || !state.token) return;
    const controller = new AbortController();
    chatState.abort = controller;
    let response;
    try {
      response = await fetch("/local/events?session=" + encodeURIComponent(chatState.key), {
        headers: { Authorization: "Bearer " + state.token },
        cache: "no-store",
        signal: controller.signal,
      });
    } catch {
      if (!controller.signal.aborted && generation === chatState.generation) chatReconnect(generation);
      return;
    }
    if (generation !== chatState.generation) {
      controller.abort();
      return;
    }
    if (response.status === 401) {
      unauthorized();
      return;
    }
    if (!response.ok || !response.body) {
      chatSetStatus("Event stream unavailable (" + response.status + "); reconnecting…", "warn");
      chatReconnect(generation);
      return;
    }
    chatState.reconnectDelay = 1000;
    chatSetStatus("Connected to " + chatState.key + " · listening for events");
    const reader = response.body.getReader();
    const decoder = new TextDecoder();
    let buffer = "";
    try {
      for (;;) {
        const { value, done } = await reader.read();
        if (done) break;
        buffer += decoder.decode(value, { stream: true });
        let boundary = buffer.indexOf("\n\n");
        while (boundary >= 0) {
          const block = buffer.slice(0, boundary);
          buffer = buffer.slice(boundary + 2);
          chatHandleBlock(block, generation);
          boundary = buffer.indexOf("\n\n");
        }
      }
    } catch {
      // Aborts and network failures are handled below.
    }
    if (controller.signal.aborted || generation !== chatState.generation) return;
    chatState.abort = null;
    if (chatState.turn) {
      chatState.turn.status.textContent = "Connection lost";
      chatState.turn.finished = true;
    }
    chatState.streaming = false;
    chatSetStatus("Event stream disconnected; reconnecting…", "warn");
    chatReconnect(generation);
  }

  async function chatConnect(key) {
    chatStopStream();
    const generation = chatState.generation;
    chatState.key = key;
    chatState.connected = false;
    chatState.feature = false;
    chatState.workspace = "";
    chatState.streaming = false;
    chatState.turn = null;
    chatState.activeSessionID = "";
    chatState.approvals.clear();
    chatState.knownSessions = new Set();
    chatState.reconnectDelay = 1000;
    chatClearError();
    chatSetMode("connecting", "");
    chatSetStatus("Connecting to " + key + "…");
    $("#chat-log").replaceChildren(empty("Loading history…"));
    try {
      const health = await api("/local/health");
      if (generation !== chatState.generation) return;
      chatState.feature = Array.isArray(health.features) && health.features.includes("control_plane");
      chatState.attachmentsFeature = Array.isArray(health.features) && health.features.includes("attachments");
      $("#chat-files").disabled = !chatState.attachmentsFeature;
      chatState.workspace = health.workspace || "";
      $("#chat-workspace").textContent = chatState.workspace ? "workspace " + chatState.workspace : "";
      chatSetMode(chatState.feature ? "control plane" : "legacy", chatState.feature ? "good" : "warn");
      const status = await api("/local/sessions/" + encodeURIComponent(key));
      if (generation !== chatState.generation) return;
      if (status.session_id) {
        chatState.activeSessionID = status.session_id;
        chatState.knownSessions.add(status.session_id);
      }
      const messages = await api("/local/sessions/" + encodeURIComponent(key) + "/messages?limit=100");
      if (generation !== chatState.generation) return;
      if (messages.session_id) chatState.knownSessions.add(messages.session_id);
      chatRenderHistory(messages.messages || []);
      await chatLoadModels().catch(() => {});
      await chatLoadModelState().catch(() => {});
      chatState.connected = true;
      chatSetStatus("Connected to " + key + " · " + (chatState.feature ? "control plane" : "legacy messages"));
      startChatStream(generation);
    } catch (error) {
      if (error.unauthorized) return;
      if (generation !== chatState.generation) return;
      chatState.connected = false;
      chatSetMode("offline", "error");
      chatSetStatus("Could not connect.", "error");
      chatShowError(error.message);
    }
  }

  async function loadChat() {
    clearError();
    if (!state.token) {
      chatSetStatus("Enter the local API token to chat.", "warn");
      return;
    }
    const input = $("#chat-key");
    const key = (input.value || CHAT_DEFAULT_KEY).trim();
    if (!validChatKey(key)) {
      chatShowError("Session key needs at least 2 colon-separated segments " +
        "using only A-Z, a-z, 0-9, dot, underscore or dash (max 200 bytes).");
      return;
    }
    input.value = key;
    if (chatState.connected && chatState.key === key) return;
    await chatConnect(key);
  }

  function chatRenderAttachments() {
    const box = $("#chat-attachments");
    box.replaceChildren();
    chatState.pendingAttachments.forEach((part, index) => {
      const label = part.name || part.mime_type || ("attachment " + (index + 1));
      box.append(el("span", { class: "badge" },
        el("span", { text: label }),
        el("button", {
          type: "button", class: "button ghost", text: "Remove",
          onclick: () => {
            chatState.pendingAttachments.splice(index, 1);
            chatRenderAttachments();
          },
        })));
    });
  }

  function chatReadFile(file) {
    return new Promise((resolve, reject) => {
      const reader = new FileReader();
      reader.onerror = () => reject(reader.error || new Error("could not read file"));
      reader.onload = () => {
        const value = String(reader.result || "");
        const comma = value.indexOf(",");
        if (comma < 0) {
          reject(new Error("could not encode file"));
          return;
        }
        resolve(value.slice(comma + 1));
      };
      reader.readAsDataURL(file);
    });
  }

  async function chatAttachFiles(files) {
    if (!chatState.attachmentsFeature) {
      chatShowError("This runtime does not support attachments.");
      return;
    }
    for (const file of Array.from(files || [])) {
      if (chatState.pendingAttachments.length >= 4) {
        chatShowError("At most 4 attachments per message.");
        return;
      }
      try {
        const data = await chatReadFile(file);
        const part = await api("/local/sessions/" + encodeURIComponent(chatState.key) + "/attachments", {
          method: "POST",
          body: JSON.stringify({ name: file.name, mime_type: file.type, data }),
        });
        chatState.pendingAttachments.push(part);
        chatRenderAttachments();
      } catch (error) {
        if (error.unauthorized) return;
        chatShowError(error.message);
      }
    }
  }

  async function chatSend(event) {
    event.preventDefault();
    chatClearError();
    if (!state.token) {
      openTokenDialog("");
      return;
    }
    if (!chatState.connected) {
      await loadChat();
      if (!chatState.connected) return;
    }
    const input = $("#chat-input");
    const text = input.value;
    const attachments = chatState.pendingAttachments.slice();
    if (!text.trim() && attachments.length === 0) {
      chatShowError("Message is empty.");
      return;
    }
    if (attachments.length > 0 && text.trimStart().startsWith("/")) {
      chatShowError("Slash commands cannot carry attachments; remove them or send plain text.");
      return;
    }
    if (chatTextBytes(text) > CHAT_MAX_PROMPT_BYTES) {
      chatShowError("Message exceeds 64 KiB.");
      return;
    }
    const queue = $("#chat-queue").checked;
    const isCommand = text.trimStart().startsWith("/");
    if (chatState.streaming && !queue && !isCommand) {
      chatShowError("A turn is running. Enable queueing or press Stop first.");
      return;
    }
    const key = chatState.key;
    const generation = chatState.generation;
    try {
      if (attachments.length > 0) {
        await api("/local/sessions/" + encodeURIComponent(key) + "/messages", {
          method: "POST",
          body: JSON.stringify({ text, queue, attachments }),
        });
        if (generation !== chatState.generation) return;
        chatState.streaming = true;
        chatState.pendingAttachments = [];
        chatRenderAttachments();
        chatAppendMessage("user", text || "[attachments]");
        chatSetStatus(queue ? "Queued." : "Running…");
      } else if (chatState.feature) {
        const response = await api("/local/sessions/" + encodeURIComponent(key) + "/commands", {
          method: "POST",
          body: JSON.stringify({ text, queue }),
        });
        if (generation !== chatState.generation) return;
        if (response.outcome === "message" || response.outcome === "skill") {
          // The command endpoint already submitted this turn; never call
          // /messages here or the model would run the same prompt twice.
          chatState.streaming = true;
          if (response.session_id) chatState.knownSessions.add(response.session_id);
          chatAppendMessage("user", text);
          chatSetStatus(response.queued ? "Queued; it will run after the current turn." : "Running…");
        } else if (response.outcome === "handled" || response.outcome === "rejected") {
          chatAppendMessage("user", text);
          chatNotice(response.text || (response.outcome === "rejected" ? "Command rejected." : "Done."));
          if (response.session_id) {
            chatState.knownSessions.add(response.session_id);
            if (response.outcome === "handled" && response.session_id !== chatState.activeSessionID) {
              // /new and friends switch the active segment; clear the transcript
              // without guessing which command ran.
              chatState.activeSessionID = response.session_id;
              chatState.turn = null;
              chatState.approvals.clear();
              chatRenderHistory([]);
              chatSetStatus("Started a new session.");
            }
          }
        } else {
          throw new Error("unexpected command outcome: " + String(response.outcome || "unknown"));
        }
      } else {
        if (isCommand) {
          chatShowError("Control plane is disabled; slash commands are unavailable. Use plain text.");
          return;
        }
        await api("/local/sessions/" + encodeURIComponent(key) + "/messages", {
          method: "POST",
          body: JSON.stringify({ text, queue }),
        });
        if (generation !== chatState.generation) return;
        chatState.streaming = true;
        chatAppendMessage("user", text);
        chatSetStatus(queue ? "Queued." : "Running…");
      }
      input.value = "";
    } catch (error) {
      if (error.unauthorized) return;
      const retry = Number(error.payload?.retry_after_ms || 0);
      const suffix = retry > 0 ? " Retry after " + Math.ceil(retry / 1000) + "s." : "";
      chatShowError(error.message + suffix);
    }
  }

  async function chatStop() {
    if (!state.token || !chatState.key) return;
    chatClearError();
    try {
      const result = await api("/local/sessions/" + encodeURIComponent(chatState.key) + "/stop", {
        method: "POST",
      });
      chatSetStatus(result?.stopped ? "Stop requested; waiting for the turn to end." : "No turn is running.");
    } catch (error) {
      if (!error.unauthorized) chatShowError(error.message);
    }
  }

  async function chatNew() {
    if (!state.token) {
      openTokenDialog("");
      return;
    }
    if (!chatState.connected) {
      chatShowError("Connect to a session before starting a new one.");
      return;
    }
    chatClearError();
    try {
      const result = await api("/local/sessions/" + encodeURIComponent(chatState.key) + "/new", {
        method: "POST",
      });
      if (result?.session_id) {
        chatState.activeSessionID = result.session_id;
        chatState.knownSessions.add(result.session_id);
      }
      chatState.streaming = false;
      chatState.turn = null;
      chatState.approvals.clear();
      chatRenderHistory([]);
      chatSetStatus("Started a new session.");
      loadSidebarRecent().catch(() => {});
    } catch (error) {
      if (!error.unauthorized) chatShowError(error.message);
    }
  }

  const loaders = {
    overview: loadOverview,
    chat: loadChat,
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

  function tabFromHash() {
    const raw = (location.hash || "").replace(/^#\/?/, "").split("/")[0];
    return Object.prototype.hasOwnProperty.call(loaders, raw) ? raw : "chat";
  }

  function showTab(name, options = {}) {
    if (!Object.prototype.hasOwnProperty.call(loaders, name)) name = "chat";
    state.tab = name;
    for (const button of $$(".tab")) {
      const selected = button.dataset.tab === name;
      button.setAttribute("aria-selected", String(selected));
      button.tabIndex = selected ? 0 : -1;
      if (selected) button.scrollIntoView({ block: "nearest", inline: "nearest" });
    }
    for (const button of $$(".mobile-tab[data-tab]")) {
      const selected = button.dataset.tab === name;
      if (selected) button.setAttribute("aria-current", "page");
      else button.removeAttribute("aria-current");
    }
    for (const panel of $$(".panel")) {
      panel.hidden = panel.id !== "tab-" + name;
    }
    closeSidebar();
    if (options.syncHash !== false) {
      const target = "#/" + name;
      if (location.hash !== target) history.pushState(null, "", target);
    }
    document.title = "Shelton Dashboard · " + name;
    if (options.skipLoad !== true) loadTab(name);
  }

  function closeSidebar() {
    const sidebar = $("#sidebar");
    const backdrop = $("#drawer-backdrop");
    if (!sidebar) return;
    sidebar.classList.remove("open");
    if (backdrop) backdrop.hidden = true;
    const toggle = $("#nav-toggle");
    if (toggle) toggle.setAttribute("aria-expanded", "false");
  }

  function openSidebar() {
    const sidebar = $("#sidebar");
    const backdrop = $("#drawer-backdrop");
    if (!sidebar) return;
    sidebar.classList.add("open");
    if (backdrop) backdrop.hidden = false;
    const toggle = $("#nav-toggle");
    if (toggle) toggle.setAttribute("aria-expanded", "true");
    const first = sidebar.querySelector(".tab");
    if (first) setTimeout(() => first.focus(), 0);
  }

  function init() {
    const saved = sessionStorage.getItem(TOKEN_KEY);
    if (saved) state.token = saved;

    for (const button of $$(".tab, .mobile-tab[data-tab]")) {
      button.addEventListener("click", () => showTab(button.dataset.tab));
    }
    $(".sidebar-nav").addEventListener("keydown", (event) => {
      const tabs = $$(".tab");
      const current = tabs.indexOf(document.activeElement);
      if (current < 0) return;
      let next = current;
      if (event.key === "ArrowRight") next = (current + 1) % tabs.length;
      else if (event.key === "ArrowLeft") next = (current - 1 + tabs.length) % tabs.length;
      else if (event.key === "Home") next = 0;
      else if (event.key === "End") next = tabs.length - 1;
      else return;
      event.preventDefault();
      tabs[next].focus();
      showTab(tabs[next].dataset.tab);
    });
    window.addEventListener("hashchange", () => showTab(tabFromHash(), { syncHash: false }));
    $("#nav-toggle").addEventListener("click", openSidebar);
    $("#nav-more").addEventListener("click", openSidebar);
    $("#sidebar-close").addEventListener("click", closeSidebar);
    $("#drawer-backdrop").addEventListener("click", closeSidebar);
    document.addEventListener("keydown", (event) => {
      if (event.key === "Escape") closeSidebar();
    });
    window.addEventListener("resize", () => {
      if (window.innerWidth > 900) closeSidebar();
    });
    $("#sidebar-new-chat").addEventListener("click", () => {
      showTab("chat");
      if (!state.token) {
        openTokenDialog("");
        return;
      }
      chatNew().catch((error) => {
        if (!error.unauthorized) chatShowError(error.message);
      });
    });
    loadSidebarHealth();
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
    $("#chat-key-form").addEventListener("submit", (event) => {
      event.preventDefault();
      loadChat().catch((error) => {
        if (!error.unauthorized) chatShowError(error.message);
      });
    });
    $("#chat-form").addEventListener("submit", (event) => {
      chatSend(event).catch((error) => {
        if (!error.unauthorized) chatShowError(error.message);
      });
    });
    $("#chat-files").addEventListener("change", (event) => {
      chatAttachFiles(event.target.files).finally(() => { event.target.value = ""; });
    });
    $("#chat-new").addEventListener("click", () => {
      chatNew().catch((error) => {
        if (!error.unauthorized) chatShowError(error.message);
      });
    });
    $("#chat-stop").addEventListener("click", () => {
      chatStop().catch((error) => {
        if (!error.unauthorized) chatShowError(error.message);
      });
    });
    $("#chat-model").addEventListener("change", (event) => {
      chatSwitchModel(event).catch((error) => {
        if (!error.unauthorized) chatShowError(error.message);
      });
    });

    showTab(tabFromHash(), { syncHash: false });
    if (!state.token) {
      setStatus("Token required", "warn");
      openTokenDialog("");
      return;
    }
    verifyToken();
  }

  init();
})();
