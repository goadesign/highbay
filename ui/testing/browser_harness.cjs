// browser_harness.cjs drives a real Chromium-family browser through the
// DevTools protocol for internal/project/views_browser_test.go (build tag
// `browser`). It needs only Node's built-in WebSocket and zero npm packages.
"use strict";

const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");

const STEP_TIMEOUT_MS = 15000;
const POLL_MS = 25;

const VIOLATION_COLLECTOR =
  "(" +
  function collect() {
    const seen = [];
    Object.defineProperty(window, "__highbayViolations", { value: seen });
    document.addEventListener("securitypolicyviolation", (event) => {
      seen.push({
        effective_directive: event.effectiveDirective,
        violated_directive: event.violatedDirective,
        blocked_uri: event.blockedURI,
        disposition: event.disposition,
        source_file: event.sourceFile,
      });
    });
  }.toString() +
  ")();";

class DevTools {
  static connect(url) {
    return withDeadline(
      new Promise((resolve, reject) => {
        const ws = new WebSocket(url);
        ws.addEventListener("open", () => resolve(new DevTools(ws)), { once: true });
        ws.addEventListener("error", () => reject(new Error("could not connect to DevTools at " + url)), {
          once: true,
        });
      }),
      "connecting to DevTools"
    );
  }

  constructor(ws) {
    this.ws = ws;
    this.nextId = 1;
    this.pending = new Map();
    this.listeners = new Set();
    ws.addEventListener("message", (event) => this.receive(JSON.parse(String(event.data))));
    ws.addEventListener("close", () => {
      for (const { reject, method } of this.pending.values()) {
        reject(new Error("DevTools connection closed during " + method));
      }
      this.pending.clear();
    });
  }

  send(method, params = {}, sessionId) {
    const id = this.nextId++;
    const message = { id, method, params };
    if (sessionId) {
      message.sessionId = sessionId;
    }
    const answered = new Promise((resolve, reject) => {
      this.pending.set(id, { resolve, reject, method });
      this.ws.send(JSON.stringify(message));
    });
    return withDeadline(answered, method).finally(() => this.pending.delete(id));
  }

  on(listener) {
    this.listeners.add(listener);
    return () => this.listeners.delete(listener);
  }

  waitForEvent(predicate, what) {
    let off = () => {};
    const seen = new Promise((resolve) => {
      off = this.on((message) => {
        if (predicate(message)) {
          resolve(message);
        }
      });
    });
    return withDeadline(seen, what).finally(() => off());
  }

  receive(message) {
    if (message.id !== undefined) {
      const call = this.pending.get(message.id);
      if (!call) {
        return;
      }
      if (message.error) {
        call.reject(new Error(call.method + ": " + message.error.message));
      } else {
        call.resolve(message.result);
      }
      return;
    }
    for (const listener of Array.from(this.listeners)) {
      listener(message);
    }
  }

  close() {
    this.ws.close();
  }
}

function withDeadline(promise, what) {
  let timer;
  const deadline = new Promise((_, reject) => {
    timer = setTimeout(() => reject(new Error("timed out after " + STEP_TIMEOUT_MS + "ms: " + what)), STEP_TIMEOUT_MS);
  });
  return Promise.race([promise, deadline]).finally(() => clearTimeout(timer));
}

function sleep(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

// openTab opens a new tab in the browser's window and observes it. The new
// tab is the one the window shows: the tab shown before it is hidden and
// draws no frames until it is shown again.
async function openTab(dt) {
  return observePage(dt, await dt.send("Target.createTarget", { url: "about:blank" }));
}

// openWindow opens a page in a window of its own and observes it. Unlike a
// tab, it is not hidden when another page opens, so that several pages can
// be driven at the same time. The browser must also keep drawing windows
// that others cover: it runs with --disable-backgrounding-occluded-windows.
async function openWindow(dt) {
  return observePage(dt, await dt.send("Target.createTarget", { url: "about:blank", newWindow: true }));
}

// observePage attaches to the page targetId names, records what it loads,
// logs and runs, and returns it as a tab the other helpers drive.
async function observePage(dt, { targetId }) {
  const { sessionId } = await dt.send("Target.attachToTarget", { targetId, flatten: true });
  const tab = {
    dt,
    targetId,
    sessionId,
    sessions: new Set([sessionId]),
    frameSessions: new Map(),
    requests: [],
    byId: new Map(),
    console: [],
    frames: [],
    contexts: [],
    session: null,
  };
  dt.on((message) => {
    if (!tab.sessions.has(message.sessionId)) {
      return;
    }
    if (message.method === "Target.attachedToTarget") {
      void attachChild(tab, message.params);
      return;
    }
    if (message.method === "Target.detachedFromTarget") {
      tab.console.push("detached " + message.params.sessionId);
      return;
    }
    observe(tab, message);
  });
  await enableDomains(tab, sessionId, true);
  await dt.send("Target.setAutoAttach", { autoAttach: true, waitForDebuggerOnStart: true, flatten: true }, sessionId);
  return tab;
}

async function enableDomains(tab, sessionId, isFrame) {
  if (isFrame) {
    await tab.dt.send("Page.enable", {}, sessionId);
    await tab.dt.send("Page.addScriptToEvaluateOnNewDocument", { source: VIOLATION_COLLECTOR }, sessionId);
  }
  await tab.dt.send("Runtime.enable", {}, sessionId);
  await tab.dt.send("Network.enable", {}, sessionId);
  await tab.dt.send("Log.enable", {}, sessionId);
}

async function attachChild(tab, { sessionId, targetInfo }) {
  tab.sessions.add(sessionId);
  if (targetInfo.type === "iframe") {
    tab.frameSessions.set(targetInfo.targetId, sessionId);
  }
  tab.console.push("attached " + targetInfo.type + " " + targetInfo.url);
  try {
    await enableDomains(tab, sessionId, targetInfo.type === "iframe");
    await tab.dt.send("Target.setAutoAttach", { autoAttach: true, waitForDebuggerOnStart: true, flatten: true }, sessionId);
  } catch (err) {
    tab.console.push("could not observe " + targetInfo.type + ": " + err.message);
  }
  try {
    await tab.dt.send("Runtime.runIfWaitingForDebugger", {}, sessionId);
  } catch (err) {
    tab.console.push("could not start " + targetInfo.type + ": " + err.message);
  }
}

function observe(tab, { method, params }) {
  switch (method) {
    case "Network.requestWillBeSent": {
      const entry = requestEntry(tab, params.requestId);
      entry.method = params.request.method;
      entry.url = params.request.url;
      if (!tab.requests.includes(entry)) {
        tab.requests.push(entry);
      }
      entry.type = params.type || "";
      entry.page_headers = headerMap(params.request.headers);
      const auth = params.request.headers.Authorization || params.request.headers.authorization;
      if (tab.session === null && auth && auth.startsWith("Bearer ")) {
        tab.session = auth;
      }
      break;
    }
    case "Network.requestWillBeSentExtraInfo":
      requestEntry(tab, params.requestId).sent_headers = headerMap(params.headers);
      break;
    case "Network.responseReceived": {
      const entry = requestEntry(tab, params.requestId);
      entry.status = entry.status || params.response.status;
      break;
    }
    case "Network.responseReceivedExtraInfo":
      requestEntry(tab, params.requestId).status = params.statusCode;
      break;
    case "Network.loadingFailed": {
      const parts = [params.errorText];
      if (params.blockedReason) {
        parts.push("blocked: " + params.blockedReason);
      }
      if (params.corsErrorStatus) {
        parts.push("cors: " + params.corsErrorStatus.corsError);
      }
      if (params.canceled) {
        parts.push("canceled");
      }
      requestEntry(tab, params.requestId).failure = parts.join("; ");
      break;
    }
    case "Runtime.consoleAPICalled":
      tab.console.push(
        "console." + params.type + ": " + params.args.map((arg) => (arg.value !== undefined ? String(arg.value) : arg.description)).join(" ")
      );
      break;
    case "Runtime.exceptionThrown":
      tab.console.push(
        "exception: " + ((params.exceptionDetails.exception && params.exceptionDetails.exception.description) || params.exceptionDetails.text)
      );
      break;
    case "Log.entryAdded":
      tab.console.push("log " + params.entry.source + "/" + params.entry.level + ": " + params.entry.text);
      break;
    case "Page.frameNavigated":
      tab.frames.push(frameFacts(params.frame));
      break;
    case "Runtime.executionContextCreated":
      tab.contexts.push({
        origin: params.context.origin,
        frame_id: (params.context.auxData && params.context.auxData.frameId) || "",
        is_default: Boolean(params.context.auxData && params.context.auxData.isDefault),
      });
      break;
    default:
  }
}

// Chrome can send a request's headers before its address. A request joins
// tab.requests only once its address is known, so every listed request can
// be parsed.
function requestEntry(tab, requestId) {
  let entry = tab.byId.get(requestId);
  if (!entry) {
    entry = { id: requestId, method: "", url: "", type: "", page_headers: {}, sent_headers: null, status: 0, failure: "" };
    tab.byId.set(requestId, entry);
  }
  return entry;
}

function headerMap(headers) {
  const out = {};
  for (const [name, value] of Object.entries(headers || {})) {
    const lower = name.toLowerCase();
    out[lower] = lower === "authorization" ? String(value).split(" ")[0] + " <redacted>" : String(value);
  }
  return out;
}

function frameFacts(frame) {
  return {
    id: frame.id,
    parent_id: frame.parentId || "",
    url: frame.url,
    security_origin: frame.securityOrigin || "",
    unreachable_url: frame.unreachableUrl || "",
  };
}

async function navigate(tab, url) {
  const loaded = tab.dt.waitForEvent(
    (message) => message.sessionId === tab.sessionId && message.method === "Page.loadEventFired",
    "loading " + url
  );
  const result = await tab.dt.send("Page.navigate", { url }, tab.sessionId);
  if (result.errorText) {
    throw new Error("navigating to " + url + " failed: " + result.errorText);
  }
  await loaded;
}

async function reload(tab) {
  const loaded = tab.dt.waitForEvent(
    (message) => message.sessionId === tab.sessionId && message.method === "Page.loadEventFired",
    "reloading the page"
  );
  // Unsaved text now survives link exchange, so Chrome can ask for
  // confirmation before this intentional reload.
  const stop = tab.dt.on((message) => {
    if (message.sessionId === tab.sessionId && message.method === "Page.javascriptDialogOpening" &&
      message.params.type === "beforeunload") {
      void tab.dt.send("Page.handleJavaScriptDialog", { accept: true }, tab.sessionId);
    }
  });
  try {
    await tab.dt.send("Page.reload", {}, tab.sessionId);
    await loaded;
  } finally {
    stop();
  }
}

async function evaluate(tab, expression, sessionId = tab.sessionId, contextId) {
  const params = { expression, returnByValue: true, awaitPromise: true };
  if (contextId !== undefined) {
    params.contextId = contextId;
  }
  const { result, exceptionDetails } = await tab.dt.send("Runtime.evaluate", params, sessionId);
  if (exceptionDetails) {
    throw new Error(
      "page evaluation failed: " + ((exceptionDetails.exception && exceptionDetails.exception.description) || exceptionDetails.text)
    );
  }
  return result.value;
}

// FOCUS_DESCRIPTION names the focused element for a failure message: its tag,
// then its role, id and aria-label when present. It never reads a field's
// value or an element's text.
const FOCUS_DESCRIPTION = `(() => {
  const active = document.activeElement;
  if (active === null || active === document.body) return "the page body";
  const parts = [active.tagName.toLowerCase()];
  for (const name of ["role", "id", "aria-label"]) {
    const value = active.getAttribute(name);
    if (value) parts.push(name + "=" + JSON.stringify(value));
  }
  return parts.join(" ");
})()`;

// waitOrFail waits for condition. On timeout it throws message, then the
// focused element and the page's visible text, each under its own label.
async function waitOrFail(tab, condition, message) {
  if (!(await until(tab, condition)).timed_out) return;
  const focused = await evaluate(tab, FOCUS_DESCRIPTION);
  const text = await evaluate(tab, "document.body.innerText");
  throw new Error(`${message}.\nFocused element: ${focused}\nPage text:\n${text}`);
}

async function until(tab, expression) {
  const deadline = Date.now() + STEP_TIMEOUT_MS;
  for (;;) {
    try {
      const value = await evaluate(tab, expression);
      if (value) {
        return { value, timed_out: false };
      }
    } catch {
      // Between documents during navigation.
    }
    if (Date.now() > deadline) {
      return { value: null, timed_out: true };
    }
    await sleep(POLL_MS);
  }
}

async function settle(tab, select, min, stillOpen = () => false) {
  const deadline = Date.now() + STEP_TIMEOUT_MS;
  const settled = (r) => r.failure !== "" || (r.sent_headers !== null && (r.status !== 0 || stillOpen(r)));
  for (;;) {
    const matching = tab.requests.filter(select);
    if (matching.length >= min && matching.every(settled)) {
      return true;
    }
    if (Date.now() > deadline) {
      return false;
    }
    await sleep(POLL_MS);
  }
}

// Close a tab opened beside the workspace tab, then bring the workspace
// tab back to the front and prove it is visible. Opening another tab
// hides the workspace tab, and the page pauses following while hidden,
// so later waits on live updates would time out until it is visible again.
async function closeTab(dt, views, tab) {
  await dt.send("Target.closeTarget", { targetId: tab.targetId });
  if (tab !== views) {
    await views.dt.send("Page.bringToFront", {}, views.sessionId);
    if ((await until(views, "document.visibilityState === 'visible'")).timed_out) {
      throw new Error("The workspace tab stayed hidden after a sibling tab closed");
    }
  }
}

function violationsSince(tab, count) {
  return until(tab, "window.__highbayViolations.length > " + count + " ? window.__highbayViolations.slice(" + count + ") : null");
}

async function frameView(tab, frameId, sessionId) {
  try {
    const { executionContextId } = await tab.dt.send(
      "Page.createIsolatedWorld",
      { frameId, worldName: "highbay-browser-test" },
      sessionId
    );
    return await evaluate(
      tab,
      "({ href: location.href, origin: location.origin, has_views_root: document.getElementById('highbay-workspace-root') !== null, text: (document.body ? document.body.innerText : '').slice(0, 300) })",
      sessionId,
      executionContextId
    );
  } catch (err) {
    return { error: err.message };
  }
}

function flattenFrames(node, out = []) {
  out.push(frameFacts(node.frame));
  for (const child of node.childFrames || []) {
    flattenFrames(child, out);
  }
  return out;
}

function fetchOutcome(url, init) {
  return (
    "fetch(" +
    JSON.stringify(url) +
    ", " +
    init +
    ").then((r) => 'answered: ' + r.type + ' ' + r.status, (e) => 'refused: ' + e.name + ': ' + e.message)"
  );
}

async function setViewport(tab, width, height, mobile = false) {
  await tab.dt.send(
    "Emulation.setDeviceMetricsOverride",
    { width, height, deviceScaleFactor: 1, mobile },
    tab.sessionId
  );
  await sleep(60);
}

async function captureScreenshot(tab, filePath) {
  const { data } = await tab.dt.send("Page.captureScreenshot", { format: "png" }, tab.sessionId);
  fs.writeFileSync(filePath, Buffer.from(data, "base64"));
}

// WORKSPACE_READY is true once the page has read the project.
const WORKSPACE_READY = "document.querySelector('.workspace-bar') !== null";

function listedChanges(count) {
  return `(() => {
    const links = Array.from(document.querySelectorAll(".workspace-rows a"));
    return links.length >= ${count} ? links.map((link) => new URL(link.href).searchParams.get("change")) : null;
  })()`;
}

// AGENTS_DOCK_SETTLED waits for the open panel to reach its place in the viewport.
const AGENTS_DOCK_SETTLED = `(() => {
  const dock = document.getElementById("highbay-agents");
  if (!dock || dock.dataset.state !== "open") return false;
  const bounds = dock.getBoundingClientRect();
  return getComputedStyle(dock).transform === "none" &&
    bounds.height > 0 && bounds.top >= -1 && bounds.bottom <= innerHeight + 1;
})()`;

async function runSessionAndSecurityScenario(dt, input, facts) {
  const views = await openTab(dt);
  const setDesktop = () => setViewport(views, 1280, 820);
  const captureSessionScreens = async (name) => {
    if (!input.capture_directory) return;
    await captureBriefScreens(views, input.capture_directory, name);
    // Reference's toolbar button is available at desktop widths.
    await setDesktop();
  };
  await setDesktop();
  await navigate(views, input.origin + "/views#link=" + input.link);

  const listed = await until(views, listedChanges(input.change_ids.length));

  const isWait = (r) => r.url.includes("/change-updates");
  const requestsSettled = await settle(
    views,
    (r) => r.type === "Fetch",
    3,
    isWait
  );

  const navHistory = await views.dt.send("Page.getNavigationHistory", {}, views.sessionId);
  const targets = await dt.send("Target.getTargets", {});
  const targetInfo = (targets.targetInfos || []).find((t) => t.targetId === views.targetId);
  const cookies = await views.dt.send("Network.getAllCookies", {}, views.sessionId);

  const pageFacts = await evaluate(
    views,
    `({
      href: location.href,
      // Key names only: values can hold the session credential.
      local_storage_keys: Array.from({ length: localStorage.length }, (_, index) => localStorage.key(index)).sort(),
      session_storage: sessionStorage.length,
      cookie: document.cookie,
      load_violations: window.__highbayViolations.slice()
    })`
  );
  const indexedDbs = await evaluate(views, "indexedDB.databases().then((d) => d.length)");

  // Probe CSP: injected inline script and cross-origin fetch must both be blocked.
  const vBeforeScript = pageFacts.load_violations.length;
  const injectedRan = await evaluate(
    views,
    `(() => {
      window.__injectedRan = false;
      const s = document.createElement("script");
      s.textContent = "window.__injectedRan = true;";
      document.head.appendChild(s);
      return Boolean(window.__injectedRan);
    })()`
  );
  const injectedViolations = await violationsSince(views, vBeforeScript);

  const vBeforeFetch = vBeforeScript + (injectedViolations.value ? injectedViolations.value.length : 0);
  const reqBeforeFetch = views.requests.length;
  const foreignFetch = await evaluate(views, fetchOutcome(input.same_site_origin + "/csp-probe", "{}"));
  const foreignViolations = await violationsSince(views, vBeforeFetch);
  await sleep(80);
  const foreignRequests = views.requests.slice(reqBeforeFetch);

  facts.views = {
    change_ids: listed.value || [],
    change_list_timed_out: listed.timed_out,
    href: pageFacts.href,
    history_urls: (navHistory.entries || []).map((e) => e.url),
    current_history_url: (navHistory.entries || [])[navHistory.currentIndex]?.url || "",
    target_url: targetInfo ? targetInfo.url : "",
    requests_settled: requestsSettled,
    requests: views.requests.slice(0, reqBeforeFetch),
    storage: {
      local_storage_keys: pageFacts.local_storage_keys,
      session_storage: pageFacts.session_storage,
      cookie: pageFacts.cookie,
      indexed_db: indexedDbs,
      browser_cookies: (cookies.cookies || []).length,
    },
    load_violations: pageFacts.load_violations,
    injected_script_ran: injectedRan,
    injected_violations: injectedViolations.value || [],
    foreign_fetch: foreignFetch,
    foreign_fetch_violations: foreignViolations.value || [],
    foreign_fetch_requests: foreignRequests,
    session_seen: views.session !== null,
    console: views.console.slice(),
  };

  const needsYou = await evaluate(views, "document.querySelector('.workspace-count')?.textContent");
  await evaluate(views, "document.querySelector('#highbay-needs-you-toggle').click(), true");
  const waiting = await until(views, `document.querySelectorAll('#highbay-needs-you-tray .needs-you-tray-list a').length === ${Number(needsYou)}`);
  if (waiting.timed_out || Number(needsYou) !== input.change_ids.length) {
    throw new Error("Needs you did not show the same requests as the workspace count");
  }
  await captureSessionScreens("needs-you");
  await evaluate(views, "document.querySelector('#highbay-needs-you-tray button[aria-label=\"Close Needs you\"]').click(), true");
  await until(views, "document.querySelector('#highbay-needs-you-tray') === null");

  // The project options menu must open and dismiss using a real keyboard.
  const vBeforeMenu = await evaluate(views, "window.__highbayViolations.length");
  await evaluate(views, "document.querySelector('[aria-label=\"Project options\"]').focus(), true");
  await views.dt.send("Input.dispatchKeyEvent", {
    type: "keyDown", key: "ArrowDown", code: "ArrowDown", windowsVirtualKeyCode: 40,
  }, views.sessionId);
  const openMenu = await until(views, "document.activeElement?.getAttribute('role') === 'menuitem'");
  if (openMenu.timed_out) throw new Error("ArrowDown did not open the project menu and focus an item");
  await views.dt.send("Input.dispatchKeyEvent", {
    type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27,
  }, views.sessionId);
  const menuClosed = await until(views, "document.activeElement?.getAttribute('aria-label') === 'Project options'");
  if (menuClosed.timed_out) throw new Error("Escape did not return focus to the project menu");
  const menuViolations = await evaluate(views, "window.__highbayViolations.slice(" + vBeforeMenu + ")");
  if (menuViolations.length > 0) throw new Error("The project menu violated the workspace's content security policy");

  await evaluate(views, "document.querySelector('.workspace-help').focus(), document.querySelector('.workspace-help').click(), true");
  const reference = await until(views,
    "document.querySelector('.dp[data-place=\"side\"] .workspace-reference')?.textContent.includes('Event Storming') && document.querySelectorAll('.workspace-reference section').length === 4");
  if (reference.timed_out) throw new Error("Reference did not open beside the work with the design and agent guidance");
  if ((await evaluate(views, "document.querySelectorAll('dialog[open]').length")) !== 0) {
    throw new Error("Reference opened a modal dialog instead of the side pane");
  }
  await captureSessionScreens("reference");
  const referenceSupport = "Array.from(document.querySelectorAll('.dp[data-place=\"side\"] button')).find((b) => b.textContent.trim() === 'Support info')";
  const backInReference = `!document.querySelector('#workspace-support[open]') &&
    document.querySelector('.dp[data-place="side"]') && document.activeElement === (${referenceSupport})`;
  await evaluate(views, `(${referenceSupport}).focus(), (${referenceSupport}).click(), true`);
  const support = await until(views, "document.querySelector('#workspace-support[open]') !== null");
  if (support.timed_out) throw new Error("Support info did not open from Reference");
  await captureSessionScreens("support-from-reference");
  await views.dt.send("Input.dispatchKeyEvent", {
    type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27,
  }, views.sessionId);
  if ((await until(views, backInReference)).timed_out) throw new Error("Escape did not return to the Reference Support info button");
  await evaluate(views, `(${referenceSupport}).click(), true`);
  await until(views, "document.querySelector('#workspace-support[open]') !== null");
  await evaluate(views, "document.querySelector('#workspace-support-close').click(), true");
  if ((await until(views, backInReference)).timed_out) throw new Error("Close did not return to the Reference Support info button");
  await evaluate(views, "document.querySelector('[aria-label=\"Close How Highbay designs your system\"]').click(), true");
  const backOnHelp = await until(views, "!document.querySelector('.dp[data-place=\"side\"]') && document.activeElement === document.querySelector('.workspace-help')");
  if (backOnHelp.timed_out) throw new Error("Closing Reference did not return focus to the How Highbay works button");

  // Opening Support info from the Project options dropdown must defer past menu
  // close so closing Support info restores focus to Project options, not BODY.
  await evaluate(views, "document.querySelector('[aria-label=\"Project options\"]').focus(), true");
  await views.dt.send("Input.dispatchKeyEvent", {
    type: "keyDown", key: "ArrowDown", code: "ArrowDown", windowsVirtualKeyCode: 40,
  }, views.sessionId);
  if ((await until(views, "Array.from(document.querySelectorAll('[role=menuitem]')).some((el) => el.textContent.includes('Support info'))")).timed_out) {
    throw new Error("Project options menu did not render Support info");
  }
  await evaluate(views, "Array.from(document.querySelectorAll('[role=menuitem]')).find((el) => el.textContent.includes('Support info'))?.click(), true");
  if ((await until(views, "document.querySelector('#workspace-support[open]') !== null")).timed_out) {
    throw new Error("Support info did not open from Project options");
  }
  await views.dt.send("Input.dispatchKeyEvent", {
    type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27,
  }, views.sessionId);
  if ((await until(views, "!document.querySelector('#workspace-support[open]') && document.activeElement?.getAttribute('aria-label') === 'Project options'")).timed_out) {
    throw new Error("Escape from Support info opened via Project options did not return focus to Project options");
  }

  // Open a saved change and measure the viewport without layout assumptions.
  const vBeforeChange = await evaluate(views, "window.__highbayViolations.length");
  await until(views, listedChanges(input.change_ids.length));
  await evaluate(
    views,
    `Array.from(document.querySelectorAll(".workspace-rows a")).find((link) =>
      new URL(link.href).searchParams.get("change") === ${JSON.stringify(input.open_change_id)})?.click(), true`
  );
  // The proposal split body is the opened-change marker: the submitted
  // request no longer lives in a closed modal's DOM, so brief-original
  // only appears when the rail fallback or the request pane shows it.
  const selectedReady = await until(views, "document.querySelector('.proposal-split-body') !== null");
  const selectedMeasured = selectedReady.timed_out
    ? { found: false, document_scroll_width: 0, viewport_width: 0, panes_right: 0, stage_right: 0 }
    : await evaluate(
        views,
        `(() => {
          const panes = document.querySelector("main[data-view]");
          const stage = document.getElementById("highbay-workspace-view");
          return {
            found: true,
            document_scroll_width: document.documentElement.scrollWidth,
            viewport_width: document.documentElement.clientWidth,
            panes_right: panes.getBoundingClientRect().right,
            stage_right: stage.getBoundingClientRect().right
          };
        })()`
      );
  if (!selectedReady.timed_out) await captureBriefScreens(views, input.capture_directory, "brief");

  // Reading beside the work: open each rail detail the seeded proposal
  // offers (answers, review, history), capture every viewport and theme
  // with the pane beside the work, then prove Escape closes it and
  // returns focus to the link that opened it. No modal dialog may open.
  if (input.capture_directory && !selectedReady.timed_out) {
    const detailSpecs = [
      ["detail-answers", ["Design decisions", "answers", "answer"]],
      ["detail-checks", ["View design checks"]],
      ["detail-request", ["Read your request"]],
      ["detail-history", ["History"]],
    ];
    for (const [name, labels] of detailSpecs) {
      const opener = `Array.from(document.querySelectorAll("main button")).find((el) => ${JSON.stringify(labels)}.some((label) => el.textContent.includes(label)))`;
      if (!(await evaluate(views, `Boolean(${opener})`))) continue;
      await evaluate(views, `(${opener}).focus(), (${opener}).click(), true`);
      if ((await until(views, "document.querySelector('.dp') !== null")).timed_out) {
        throw new Error(name + ": detail pane did not open beside the proposal");
      }
      if ((await evaluate(views, "document.querySelectorAll('dialog[open]').length")) !== 0) {
        throw new Error(name + ": a modal dialog opened instead of the rail pane");
      }
      if ((await until(views, "document.activeElement?.tagName === 'H2' && document.activeElement.closest('.dp') !== null")).timed_out) {
        throw new Error(name + ": opening the detail did not move focus to its heading");
      }
      await captureBriefScreens(views, input.capture_directory, name);
      await views.dt.send("Input.dispatchKeyEvent", {
        type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27,
      }, views.sessionId);
      if ((await until(views, "document.querySelector('.dp') === null")).timed_out) {
        throw new Error(name + ": Escape did not close the detail pane");
      }
      if ((await until(views, `document.activeElement === (${opener})`)).timed_out) {
        throw new Error(name + ": Escape did not return focus to the opener");
      }
    }
    await views.dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "light" }] }, views.sessionId);
  }

  // The seeded change carries an answered question, so its answers
  // pane must open here; a missing opener fails loudly instead
  // of being skipped like the unseeded proposal's details. The change
  // list is unmounted while a change is open, so open the seeded change
  // in a fresh tab by its URL, the way the obligations scenario opens
  // its seeded proposals.
  if (input.capture_directory && input.detail_change_id && !selectedReady.timed_out) {
    const detailTab = await openTab(dt);
    await navigate(detailTab, input.origin + "/views?change=" + input.detail_change_id);
    if ((await until(detailTab, "document.querySelector('.proposal-split-body') !== null")).timed_out) {
      throw new Error("detail-answers: the seeded proposal did not open");
    }
    // The review pane's capture lives in the build-turn-pause UX
    // scenario, whose scripted Skeptic files real findings through the
    // service; this seeded CP1 proposal has no evaluated design for
    // findings to target.
    const seededSpecs = [
      ["detail-answers", ["answer", "Design decisions"]],
    ];
    for (const [name, labels] of seededSpecs) {
      const opener = `Array.from(document.querySelectorAll("main button")).find((el) => ${JSON.stringify(labels)}.some((label) => el.textContent.includes(label)))`;
      if ((await until(detailTab, `Boolean(${opener})`)).timed_out) {
        throw new Error(name + ": the seeded proposal offers no opener (" + labels.join(", ") + ")");
      }
      await evaluate(detailTab, `(${opener}).focus(), (${opener}).click(), true`);
      if ((await until(detailTab, "document.querySelector('.dp') !== null")).timed_out) {
        throw new Error(name + ": detail pane did not open beside the proposal");
      }
      if ((await evaluate(detailTab, "document.querySelectorAll('dialog[open]').length")) !== 0) {
        throw new Error(name + ": a modal dialog opened instead of the rail pane");
      }
      if ((await until(detailTab, "document.activeElement?.tagName === 'H2' && document.activeElement.closest('.dp') !== null")).timed_out) {
        throw new Error(name + ": opening the detail did not move focus to its heading");
      }
      await captureBriefScreens(detailTab, input.capture_directory, name);
      await detailTab.dt.send("Input.dispatchKeyEvent", {
        type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27,
      }, detailTab.sessionId);
      if ((await until(detailTab, "document.querySelector('.dp') === null")).timed_out) {
        throw new Error(name + ": Escape did not close the detail pane");
      }
      if ((await until(detailTab, `document.activeElement === (${opener})`)).timed_out) {
        throw new Error(name + ": Escape did not return focus to the opener");
      }
    }
    await detailTab.dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "light" }] }, detailTab.sessionId);
    await closeTab(dt, views, detailTab);
  }
  // Rail pane geometry (runs with or without captures): with the
  // seeded answers pane open, scrolling the page scroller, resizing the
  // viewport, and toggling the dock each keep the pane's top flush
  // below the Design tabs at rest and under the app bar scrolled, with
  // its bottom at the viewport bottom. The pane records its resting
  // top through a ResizeObserver and CSS travels it on the named
  // --dp-scroll timeline while scrolling; no scroll listener runs.
  if (input.detail_change_id && !selectedReady.timed_out) {
    const geometryTab = await openTab(dt);
    await navigate(geometryTab, input.origin + "/views?change=" + input.detail_change_id);
    if ((await until(geometryTab, "document.querySelector('.proposal-split-body') !== null")).timed_out) {
      throw new Error("detail-geometry: the seeded proposal did not open");
    }
    // The seeded proposal fits the viewport; a spacer makes the page
    // scroller scrollable before the pane opens, so its scroll timeline
    // binds to the element that scrolls. Removed before closing.
    await evaluate(geometryTab, `(() => {
      const spacer = document.createElement("div");
      spacer.id = "detail-geometry-spacer";
      spacer.style.height = "900px";
      document.getElementById("highbay-workspace-view").appendChild(spacer);
      return true;
    })()`);
    const geometryOpener = `Array.from(document.querySelectorAll("main button")).find((el) => ["answer", "Design decisions"].some((label) => el.textContent.includes(label)))`;
    await evaluate(geometryTab, `(${geometryOpener}).focus(), (${geometryOpener}).click(), true`);
    if ((await until(geometryTab, "document.querySelector('.dp') !== null")).timed_out) {
      throw new Error("detail-geometry: detail pane did not open beside the proposal");
    }
    const name = "detail-geometry";
      // Geometry while the pane stays open (the measured-anchor cases):
      // at rest its top sits flush below the Design tabs; scrolling the
      // window travels its top flush under the app bar through the CSS
      // scroll timeline on top (no scroll listener runs); resizing and
      // toggling the dock re-record the resting top through the pane's
      // ResizeObserver. Its bottom stays at the viewport bottom at
      // every step.
      await setViewport(geometryTab, 1280, 820, false);
      const paneGeometry = () => evaluate(geometryTab, `(() => {
        const pane = document.querySelector(".dp")?.getBoundingClientRect();
        const tabs = document.querySelector(".overview-tabs")?.getBoundingClientRect();
        const topbarH = Number.parseFloat(getComputedStyle(document.documentElement).getPropertyValue("--topbar-h")) || 0;
        return { top: pane.top, bottom: pane.bottom, tabsBottom: tabs.bottom, topbarH, innerHeight: window.innerHeight };
      })()`);
      const settled = () => evaluate(geometryTab, "new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))))");
      const atRest = async (label) => {
        const g = await paneGeometry();
        if (!(g.top >= g.tabsBottom - 1 && g.top <= g.tabsBottom + 48)) {
          throw new Error(name + ": " + label + " pane top " + g.top + " is not flush below the tabs (tabs bottom " + g.tabsBottom + ")");
        }
        if (Math.abs(g.bottom - g.innerHeight) > 2) {
          throw new Error(name + ": " + label + " pane bottom " + g.bottom + " left the viewport bottom " + g.innerHeight);
        }
      };
      const atScrolled = async (label) => {
        const g = await paneGeometry();
        if (Math.abs(g.top - g.topbarH) > 3) {
          throw new Error(name + ": " + label + " scrolled pane top " + g.top + " is not flush under the app bar " + g.topbarH);
        }
        if (Math.abs(g.bottom - g.innerHeight) > 2) {
          throw new Error(name + ": " + label + " scrolled pane bottom " + g.bottom + " left the viewport bottom " + g.innerHeight);
        }
      };
      await evaluate(geometryTab, "document.body.scrollTop = 0, true");
      await settled();
      await atRest("resting");
      await evaluate(geometryTab, "document.body.scrollTop = 600, true");
      await settled();
      await atScrolled("window-scrolled");
      await setViewport(geometryTab, 1024, 768, false);
      await settled();
      await atScrolled("resized-while-scrolled");
      await setViewport(geometryTab, 1280, 820, false);
      await evaluate(geometryTab, "document.body.scrollTop = 0, true");
      await settled();
      await atRest("resized-back-at-rest");
      await evaluate(geometryTab, "document.getElementById('highbay-agents-toggle').click(), true");
      if ((await until(geometryTab, "document.querySelector('#highbay-agents [role=tab]') !== null")).timed_out) {
        throw new Error(name + ": the dock did not open");
      }
      await settled();
      await atRest("dock-open");
      // History shows pressed while its pane is open, and not after
      // Back or after clicking the button again (toggle-to-close).
      const historyButton = `Array.from(document.querySelectorAll("main button")).find((el) => el.textContent.trim().startsWith("History"))`;
      const historyPane = `Array.from(document.querySelectorAll(".dp")).find((el) => el.querySelector("h2")?.textContent === "History")`;
      const historyPressed = () => evaluate(geometryTab, `(${historyButton})?.getAttribute("aria-pressed")`);
      await evaluate(geometryTab, `(${historyButton}).click(), true`);
      if ((await until(geometryTab, `${historyPane} !== undefined`)).timed_out) {
        throw new Error(name + ": the History pane did not open");
      }
      if ((await historyPressed()) !== "true") {
        throw new Error(name + ": History did not show pressed while its pane is open");
      }
      await evaluate(geometryTab, `(${historyPane}).querySelector('button[aria-label="Back to your request"]').click(), true`);
      if ((await until(geometryTab, `${historyPane} === undefined && (${historyButton})?.getAttribute("aria-pressed") !== "true"`)).timed_out) {
        throw new Error(name + ": Back did not close History or unpress its button");
      }
      await evaluate(geometryTab, `(${historyButton}).click(), true`);
      if ((await until(geometryTab, `${historyPane} !== undefined && (${historyButton})?.getAttribute("aria-pressed") === "true"`)).timed_out) {
        throw new Error(name + ": History did not reopen pressed on toggle");
      }
      await evaluate(geometryTab, `(${historyButton}).click(), true`);
      if ((await until(geometryTab, `${historyPane} === undefined && (${historyButton})?.getAttribute("aria-pressed") !== "true"`)).timed_out) {
        throw new Error(name + ": clicking History again did not close its pane");
      }
      // The opened checks pane shows the person's sentence for the
      // unevaluated design, never the blocker's server message (which
      // carries the refresh_story instruction). This block runs with
      // or without captures, so regular CI enforces it.
      const checksOpener = `Array.from(document.querySelectorAll("main button")).find((el) => el.textContent.includes("View design checks"))`;
      if (!(await evaluate(geometryTab, `Boolean(${checksOpener})`))) {
        throw new Error(name + ": the seeded proposal offers no View design checks opener");
      }
      await evaluate(geometryTab, `(${checksOpener}).focus(), (${checksOpener}).click(), true`);
      const checksHeading = "document.querySelector('.dp h2')";
      if ((await until(geometryTab, `(${checksHeading})?.textContent === "Design checks"
          && document.activeElement === (${checksHeading})`)).timed_out) {
        throw new Error(name + ": switching from answers to Design checks did not focus the checks heading");
      }
      const checksPaneText = await evaluate(geometryTab, "document.querySelector('.dp')?.textContent ?? ''");
      if (checksPaneText.includes("system design has not been evaluated yet")) {
        throw new Error("detail-checks: the pane showed the blocker's server message instead of the person's sentence");
      }
      if (!checksPaneText.includes("Highbay hasn't checked the design yet.")) {
        throw new Error("detail-checks: the pane did not show the person's sentence for the unevaluated design");
      }
      if ((await until(geometryTab, `!document.querySelector('.dp').getAnimations()
          .some((animation) => animation.animationName === 'highbay-pane-in' && animation.playState === 'running')`)).timed_out) {
        throw new Error(name + ": the Design checks pane did not finish opening");
      }
      const selection = await evaluate(geometryTab, `(() => {
        const text = document.querySelector('.dp-body');
        const nodes = document.createTreeWalker(text, NodeFilter.SHOW_TEXT);
        for (let node = nodes.nextNode(); node !== null; node = nodes.nextNode()) {
          const start = node.data.indexOf("Highbay hasn't checked");
          if (start < 0) continue;
          const word = document.createRange();
          word.setStart(node, start);
          word.setEnd(node, start + "Highbay".length);
          const rect = word.getBoundingClientRect();
          const x = rect.left + rect.width / 2;
          const y = rect.top + rect.height / 2;
          return node.parentElement.contains(document.elementFromPoint(x, y)) ? { x, y } : null;
        }
        return null;
      })()`);
      if (selection === null) throw new Error(name + ": the checks sentence had no selectable text");
      for (const clickCount of [1, 2]) {
        for (const type of ["mousePressed", "mouseReleased"]) {
          await geometryTab.dt.send("Input.dispatchMouseEvent", { ...selection, type, button: "left", clickCount }, geometryTab.sessionId);
        }
      }
      const selectedText = await evaluate(geometryTab, "window.getSelection()?.toString() ?? ''");
      if (!selectedText.includes("Highbay")) {
        throw new Error(name + ": the checks pane did not select its text: " + JSON.stringify(selectedText));
      }
      const blankPoint = await evaluate(geometryTab, `(() => {
        const body = document.querySelector('.dp-body');
        const rect = body.getBoundingClientRect();
        const x = rect.left + rect.width * 0.6;
        for (const inset of [0.85, 0.7, 0.6]) {
          const y = rect.top + rect.height * inset;
          if (document.elementFromPoint(x, y) === body) return { x, y };
        }
        return null;
      })()`);
      if (blankPoint === null) throw new Error(name + ": the short checks pane offered no blank space to click");
      for (const type of ["mousePressed", "mouseReleased"]) {
        await geometryTab.dt.send("Input.dispatchMouseEvent", { ...blankPoint, type, button: "left", clickCount: 1 }, geometryTab.sessionId);
      }
      if ((await until(geometryTab, "document.activeElement.closest('.dp') !== null")).timed_out) {
        throw new Error(name + ": clicking blank space in Design checks moved focus outside the pane");
      }
      await geometryTab.dt.send("Input.dispatchKeyEvent", {
        type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27,
      }, geometryTab.sessionId);
      if ((await until(geometryTab, "document.querySelector('.dp') === null")).timed_out) {
        throw new Error(name + ": Escape did not close the checks pane");
      }
      if ((await until(geometryTab, `document.activeElement === (${checksOpener})`)).timed_out) {
        throw new Error(name + ": Escape did not return focus to View design checks");
      }
      await evaluate(geometryTab, "document.getElementById('highbay-dock-close')?.click(), document.body.scrollTop = 0, true");
      await evaluate(geometryTab, "document.getElementById('detail-geometry-spacer')?.remove(), true");
    await evaluate(geometryTab, "window.scrollTo(0, 0), true");
    await closeTab(dt, views, geometryTab);
  }
  const vAfterChange = await evaluate(views, "window.__highbayViolations.slice(" + vBeforeChange + ")");
  facts.selected = {
    ...selectedMeasured,
    violations: vAfterChange,
  };

  // Responsive widths [1440, 1280, 960, 768, 375, 320]: measure zero horizontal overflow and zero top-bar control overlap.
  facts.responsive = [];
  for (const width of [1440, 1280, 960, 768, 375, 320]) {
    await setViewport(views, width, 820, width < 1080);
    const measured = await evaluate(
      views,
      `(() => {
        const controls = Array.from(document.querySelectorAll(".workspace-nav > *"))
          .filter((el) => getComputedStyle(el).display !== "none")
          .map((el) => ({ label: el.getAttribute("aria-label") || el.textContent.trim(), rect: el.getBoundingClientRect() }))
          .filter(({ rect }) => rect.width > 0 && rect.height > 0);
        for (let i = 0; i < controls.length; i++) {
          const a = controls[i].rect;
          if (a.width < 24 || a.height < 24) {
            throw new Error("Crushed top-bar control at " + ${width} + "px: " + controls[i].label + " (" + a.width + "x" + a.height + ")");
          }
          for (let j = i + 1; j < controls.length; j++) {
            const b = controls[j].rect;
            const separated = a.right <= b.left + 0.5 || b.right <= a.left + 0.5 || a.bottom <= b.top + 0.5 || b.bottom <= a.top + 0.5;
            if (!separated) {
              throw new Error("Top-bar controls overlap at " + ${width} + "px: " + controls[i].label + " and " + controls[j].label);
            }
          }
        }
        return {
          width: ${width},
          document_scroll_width: document.documentElement.scrollWidth,
          viewport_width: document.documentElement.clientWidth
        };
      })()`
    );
    facts.responsive.push(measured);
  }
  await setViewport(views, 1280, 820, false);

  // Framing refusal check from another origin.
  const frameTab = await openTab(dt);
  // Listen during navigation. Keep the frame and console evidence if the
  // diagnostic doesn't arrive so the assertion can report what Chrome did.
  const refusal = frameTab.dt.waitForEvent((message) =>
    frameTab.sessions.has(message.sessionId) && message.method === "Log.entryAdded" &&
    message.params.entry.text.includes("frame-ancestors"), "the browser's framing refusal"
  ).catch((err) => frameTab.console.push(err.message));
  await Promise.all([navigate(frameTab, input.same_site_origin + "/frame"), refusal]);
  const tree = await frameTab.dt.send("Page.getFrameTree", {}, frameTab.sessionId);
  const flat = flattenFrames(tree.frameTree);
  for (const f of flat) {
    if (f.parent_id !== "") {
      const childSession = frameTab.frameSessions.get(f.id) || frameTab.sessionId;
      f.view = await frameView(frameTab, f.id, childSession);
    }
  }
  facts.framing = {
    frames: flat,
    navigated: frameTab.frames,
    contexts: frameTab.contexts,
    console: frameTab.console,
  };
  await closeTab(dt, views, frameTab);

  // Other origins (same-site different port & cross-site localhost) attempting reads & confirms.
  facts.other_pages = [];
  for (const otherOrigin of [input.same_site_origin, input.cross_site_origin]) {
    const otherTab = await openTab(dt);
    await navigate(otherTab, otherOrigin + "/blank");
    const reqStart = otherTab.requests.length;
    const withoutCreds = await evaluate(
      otherTab,
      fetchOutcome(input.origin + "/changes", "{ mode: 'no-cors' }")
    );
    const withSession = await evaluate(
      otherTab,
      fetchOutcome(
        input.origin + "/changes",
        JSON.stringify({ headers: { Authorization: views.session } })
      )
    );
    const confirmWithout = await evaluate(
      otherTab,
      fetchOutcome(
        input.origin + "/changes/confirm",
        JSON.stringify({ method: "POST", mode: "no-cors", body: input.confirm_body })
      )
    );
    const confirmWith = await evaluate(
      otherTab,
      fetchOutcome(
        input.origin + "/changes/confirm",
        JSON.stringify({
          method: "POST",
          headers: { "Content-Type": "application/json", Authorization: views.session },
          body: input.confirm_body,
        })
      )
    );
    const otherSettled = await settle(otherTab, () => true, reqStart + 4);
    facts.other_pages.push({
      origin: otherOrigin,
      without_credentials: withoutCreds,
      with_session: withSession,
      confirm_without_credentials: confirmWithout,
      confirm_with_session: confirmWith,
      requests_settled: otherSettled,
      requests: otherTab.requests.slice(reqStart),
      console: otherTab.console,
    });
    await closeTab(dt, views, otherTab);
  }

  // Exchange an explicitly opened new session without replacing the draft.
  await evaluate(views, "document.querySelector('.workspace-where a').click(), true");
  const mintLink = () =>
    fetch(input.origin + "/__test/link", { method: "POST" }).then((r) => r.text());
  const cleanLink = await mintLink();
  const cleanReqStart = views.requests.length;
  await evaluate(views, `location.hash = ${JSON.stringify("link=" + cleanLink)}, true`);
  const isExchange = (r) => r.method === "POST" && r.url.endsWith("/project/browser-session");
  const cleanReload = await settle(views, isExchange, 2);
  const cleanRequests = views.requests.slice(cleanReqStart);
  await until(views, WORKSPACE_READY);
  await until(views, "document.querySelector('textarea[name=brief]') !== null");
  await evaluate(
    views,
    `(() => {
      const field = document.querySelector("textarea[name=brief]");
      field.focus();
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value").set.call(field, "Unsaved browser draft");
      field.dispatchEvent(new Event("input", { bubbles: true }));
      field.setSelectionRange(2, 9);
      return true;
    })()`
  );
  const freshLink = await mintLink();
  const resReqStart = views.requests.length;
  const beforeExchange = views.requests.filter(isExchange).length;
  await evaluate(views, `window.previousSession = localStorage.getItem("highbay.session"),
    location.hash = ${JSON.stringify("link=" + freshLink)}, true`);
  const resolvedReload = await settle(views, isExchange, beforeExchange + 1);
  const rotated = await until(views, `location.hash === "" && localStorage.getItem("highbay.session") !== null &&
    localStorage.getItem("highbay.session") !== window.previousSession && !document.getElementById("highbay-pending-link")`);
  const draftPreserved = await evaluate(views, `(() => {
    delete window.previousSession;
    const field = document.querySelector("textarea[name=brief]");
    return field?.value === "Unsaved browser draft" && document.activeElement === field &&
      field.selectionStart === 2 && field.selectionEnd === 9;
  })()`);
  const resolvedRequests = views.requests.slice(resReqStart);
  // Reusing cleanLink in another tab is rejected as already used.
  const usedTab = await openTab(dt);
  await navigate(usedTab, input.origin + "/views#link=" + cleanLink);
  const usedReported = await until(usedTab, "document.getElementById('highbay-link-used') !== null");
  await closeTab(dt, views, usedTab);

  facts.link_recovery = {
    clean_reload: cleanReload,
    clean_requests: cleanRequests,
    rotated: !rotated.timed_out,
    draft_preserved: draftPreserved,
    no_submission: resolvedRequests.every((r) => r.method === "GET" || isExchange(r)),
    resolved_reload: resolvedReload,
    resolved_requests: resolvedRequests,
    used_link_reported: !usedReported.timed_out,
  };

  // Live reload, sibling tab session sharing, other-port isolation, and post-restart 401 sign-out.
  await reload(views);
  const stayedSignedIn = await until(views, "document.querySelector('textarea[name=brief]')?.value === 'Unsaved browser draft'");

  const siblingTab = await openTab(dt);
  await navigate(siblingTab, input.origin + "/views");
  const siblingSignedIn = await until(siblingTab, WORKSPACE_READY);
  await closeTab(dt, views, siblingTab);

  const otherPortTab = await openTab(dt);
  await navigate(otherPortTab, input.same_site_origin + "/blank");
  const otherPortStorage = await evaluate(otherPortTab, "localStorage.length");
  await closeTab(dt, views, otherPortTab);

  await evaluate(views, `(() => {
    const field = document.querySelector('textarea[name=brief]');
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value").set.call(field, "Draft to recover after restart");
    field.dispatchEvent(new Event("input", { bubbles: true }));
    return true;
  })()`);
  const [stayLink, openLink] = await fetch(input.origin + "/__test/replace-project", { method: "POST" }).then((r) => r.json());
  await evaluate(views, 'document.dispatchEvent(new Event("visibilitychange")), true');
  const ended = await until(views, "document.getElementById('highbay-session-ended-edits')?.textContent === 'Draft to recover after restart'");
  if (ended.timed_out) throw new Error("The ended session lost its draft");
  await captureBriefScreens(views, input.capture_directory, "ended");
  await evaluate(views, `location.hash = ${JSON.stringify("link=" + stayLink)}, true`);
  const stay = "Array.from(document.querySelectorAll('#highbay-pending-link button')).find((button) => button.textContent.trim() === 'Stay on this page')";
  if ((await until(views, stay + " != null")).timed_out) throw new Error("The other project did not offer to stay");
  await captureBriefScreens(views, input.capture_directory, "different-project");
  await evaluate(views, `(${stay}).focus(), (${stay}).click(), true`);
  const copyFocused = await until(views, `document.activeElement?.textContent.trim() === "Copy unsent text" &&
    !document.getElementById('highbay-pending-link') && localStorage.getItem('highbay.session') === null`);
  if (copyFocused.timed_out) throw new Error("Staying on the ended session did not focus Copy unsent text");
  await captureBriefScreens(views, input.capture_directory, "ended-session-stay");
  // With the Agents dock open on this short ended-session draft, rotating from
  // portrait to landscape keeps the open dock in view and keeps focused Copy
  // visible locally inside notices without moving body or stage scroll;
  // scrolling back to the banner preserves that manual reading position across
  // a later resize.
  await setViewport(views, 390, 844, true);
  await evaluate(views, `document.getElementById("highbay-agents-toggle").click(), true`);
  if ((await until(views, AGENTS_DOCK_SETTLED)).timed_out) {
    throw new Error("Agents dock did not settle open inside the viewport over the ended session");
  }
  const noticeLayout = () => evaluate(views, `(() => {
    const notices = document.getElementById("highbay-workspace-notices");
    const nr = notices.getBoundingClientRect();
    const copy = Array.from(notices.querySelectorAll("button")).find((b) => b.textContent.trim() === "Copy unsent text");
    const br = copy.getBoundingClientRect();
    const dockEl = document.getElementById("highbay-agents");
    const dock = dockEl.getBoundingClientRect();
    const main = document.querySelector("#highbay-workspace-view > main");
    return {
      active: document.activeElement === copy,
      copyInNotices: br.top >= nr.top - 1 && br.bottom <= nr.bottom + 1,
      copyInViewport: br.top >= -1 && br.bottom <= innerHeight + 1,
      dockOpen: dockEl.dataset.state === "open" && dock.height > 0 && dock.top >= -1 && dock.bottom <= innerHeight + 1,
      noticesScroll: Math.round(notices.scrollTop),
      noticesMax: Math.round(notices.scrollHeight - notices.clientHeight),
      bodyScroll: Math.round(document.body.scrollTop),
      mainScroll: main ? Math.round(main.scrollTop) : 0,
    };
  })()`);
  const settledFrame = () => evaluate(views, `new Promise((resolve) =>
    requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))))`);
  await evaluate(views, `(() => {
    const main = document.querySelector("#highbay-workspace-view > main");
    if (main) main.scrollTop = 40;
    Array.from(document.querySelectorAll("#highbay-workspace-notices button"))
      .find((b) => b.textContent.trim() === "Copy unsent text")?.focus();
    return true;
  })()`);
  await settledFrame();
  const beforeRotate = await noticeLayout();
  if (!beforeRotate.active || !beforeRotate.copyInNotices || !beforeRotate.copyInViewport || !beforeRotate.dockOpen) {
    throw new Error("Portrait ended-session dock layout failed: " + JSON.stringify(beforeRotate));
  }
  await setViewport(views, 844, 390, true);
  const rotatedNotice = await until(views, `(() => {
    const notices = document.getElementById("highbay-workspace-notices");
    const nr = notices.getBoundingClientRect();
    const copy = Array.from(notices.querySelectorAll("button")).find((b) => b.textContent.trim() === "Copy unsent text");
    const br = copy.getBoundingClientRect();
    const dockEl = document.getElementById("highbay-agents");
    const dock = dockEl.getBoundingClientRect();
    return document.activeElement === copy &&
      notices.scrollHeight > notices.clientHeight &&
      notices.scrollTop > 0 &&
      br.top >= nr.top - 1 && br.bottom <= nr.bottom + 1 &&
      br.top >= -1 && br.bottom <= innerHeight + 1 &&
      dockEl.dataset.state === "open" && dock.height > 0 &&
      dock.top >= -1 && dock.bottom <= innerHeight + 1;
  })()`);
  await settledFrame();
  const afterRotate = await noticeLayout();
  if (rotatedNotice.timed_out || !afterRotate.copyInNotices || !afterRotate.copyInViewport || !afterRotate.dockOpen ||
      afterRotate.noticesMax <= 0 || afterRotate.noticesScroll <= 0 ||
      afterRotate.bodyScroll !== 0 || afterRotate.mainScroll !== beforeRotate.mainScroll) {
    throw new Error("Landscape rotation lost Copy visibility, clipped dock, or shifted stage scroll: " +
      JSON.stringify({ beforeRotate, afterRotate }));
  }
  // Scroll back to the ended-session banner and wait for the real scroll event
  // and settled paint before resizing, confirming Copy is offscreen under real
  // overflow and stays untouched across resize.
  await evaluate(views, `new Promise((resolve, reject) => {
    const notices = document.getElementById("highbay-workspace-notices");
    if (notices.scrollTop <= 0) {
      reject(new Error("expected non-zero notices scrollTop before manual scroll-back"));
      return;
    }
    notices.addEventListener("scroll", () => requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))), { once: true });
    notices.scrollTop = 0;
  })`);
  const afterManualScroll = await noticeLayout();
  if (!afterManualScroll.active || afterManualScroll.noticesMax <= 0 || afterManualScroll.noticesScroll !== 0 ||
      afterManualScroll.copyInNotices) {
    throw new Error("Manual scroll-back did not place Copy offscreen under real notices overflow: " +
      JSON.stringify(afterManualScroll));
  }
  await setViewport(views, 800, 360, true);
  await settledFrame();
  const afterManualResize = await noticeLayout();
  if (!afterManualResize.active || !afterManualResize.dockOpen ||
      afterManualResize.noticesMax <= 0 || afterManualResize.noticesScroll !== 0) {
    throw new Error("Resize overrode manual reading scroll in notices: " + JSON.stringify(afterManualResize));
  }
  await evaluate(views, `document.getElementById("highbay-dock-close")?.click(), true`);
  await until(views, `document.getElementById("highbay-agents")?.hidden === true`);
  await setDesktop();
  await evaluate(views, `location.hash = ${JSON.stringify("link=" + openLink)}, true`);
  if ((await until(views, "document.getElementById('highbay-open-pending-link') !== null")).timed_out) throw new Error("The new tab action did not appear");
  const existingTargets = new Set((await dt.send("Target.getTargets", {})).targetInfos.map(({ targetId }) => targetId));
  await dt.send("Runtime.evaluate", { userGesture: true, expression: "document.getElementById('highbay-open-pending-link').click()" }, views.sessionId);
  const opened = (await dt.send("Target.getTargets", {})).targetInfos.find((item) => item.type === "page" && !existingTargets.has(item.targetId));
  if (!opened) throw new Error("Opening a different project did not create a separate tab");
  const otherProject = await observePage(dt, opened);
  const separate = await until(otherProject, `opener === null && location.pathname === '/views' && !location.hash &&
    document.querySelector('textarea[name=brief]')?.value === '' && !document.querySelector('.brief-files')`);
  if (separate.timed_out) throw new Error("The other project did not open with a separate draft");
  await closeTab(dt, views, otherProject);

  const restartServer = async () => {
    const restart = await fetch(input.origin + "/__test/restart", { method: "POST" });
    if (restart.status !== 204) throw new Error("The test restart returned " + restart.status + " instead of 204");
  };
  await restartServer();
  const recoveryLink = await mintLink();
  await evaluate(views, `location.hash = ${JSON.stringify("link=" + recoveryLink)}, true`);
  const restored = await until(views, `!document.getElementById("highbay-session-ended") &&
    document.querySelector('textarea[name=brief]')?.value === 'Draft to recover after restart'`);
  if (restored.timed_out) throw new Error("The original project did not recover its draft");
  await captureBriefScreens(views, input.capture_directory, "recovered");
  // A fresh link normally opens a sibling tab. Leave the original on a
  // change URL, with a real file still selected in its Work draft.
  await evaluate(views, `(() => {
    const input = document.querySelector('[data-brief-form] input[type=file]');
    const transfer = new DataTransfer();
    transfer.items.add(new File(["delivery details"], "delivery.txt", { type: "text/plain" }));
    input.files = transfer.files;
    input.dispatchEvent(new Event("change", { bubbles: true }));
    return true;
  })()`);
  if ((await until(views, "document.querySelector('.brief-files')?.textContent.includes('delivery.txt')")).timed_out) {
    throw new Error("The file did not attach to the original tab");
  }
  await evaluate(views, `Array.from(document.querySelectorAll(".workspace-rows a")).find((link) =>
    new URL(link.href).searchParams.get("change") === ${JSON.stringify(input.open_change_id)})?.click(), true`);
  const onChange = "location.search.includes('change=') && document.querySelector('.proposal-split-body') !== null";
  if ((await until(views, onChange)).timed_out) throw new Error("The saved change did not reopen");
  await restartServer();
  await evaluate(views, 'document.dispatchEvent(new Event("visibilitychange")), true');
  if ((await until(views, "document.getElementById('highbay-session-ended')?.textContent.includes('delivery.txt')")).timed_out) {
    throw new Error("The expired tab did not retain the attachment on a change page");
  }
  const recoveryTab = await openTab(dt);
  await navigate(recoveryTab, input.origin + "/views#link=" + await mintLink());
  const ready = await until(recoveryTab, "document.querySelector('textarea[name=brief]')?.value === 'Draft to recover after restart'");
  if (ready.timed_out) throw new Error("Reloading the original project did not recover the stored draft");
  // A second tab can edit the shared text without owning the original File.
  await evaluate(recoveryTab, `(() => {
    const field = document.querySelector("textarea[name=brief]");
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value").set.call(field, "A separate delivery request");
    field.dispatchEvent(new Event("input", { bubbles: true }));
    document.querySelector(".brief-file-message button").click();
    return true;
  })()`);
  await dt.send("Page.bringToFront", {}, views.sessionId);
  if ((await until(views, onChange + " && !document.getElementById('highbay-session-ended')")).timed_out) {
    throw new Error("The original change did not resume after sign-in in another tab");
  }
  await evaluate(views, "document.querySelector('.workspace-where a').click(), true");
  const intact = await until(views, `document.querySelector('[data-brief-form] .brief-files')?.textContent.includes('delivery.txt') &&
    document.querySelector('textarea[name=brief]')?.value === 'Draft to recover after restart'`);
  if (intact.timed_out) throw new Error("The renewed session lost the original text or selected file");
  const submitBrief = "document.querySelector('[data-brief-form] button[type=submit]')";
  if ((await until(views, submitBrief + "?.disabled === false")).timed_out) throw new Error("The recovered request could not be submitted");
  await evaluate(views, submitBrief + ".click(), true");
  const saved = await until(views, "location.search.startsWith('?change=') && document.querySelector('.brief-original')?.textContent.includes('delivery.txt')");
  if (saved.timed_out) throw new Error("The original tab did not save its own attachment");
  await dt.send("Page.bringToFront", {}, recoveryTab.sessionId);
  await reload(recoveryTab);
  const reopened = await until(recoveryTab, "document.querySelector('textarea[name=brief]') !== null");
  if (reopened.timed_out || !await evaluate(recoveryTab, `document.querySelector('textarea[name=brief]').value === 'A separate delivery request' &&
    !document.querySelector('.brief-file-message')`)) throw new Error("Saving the original request erased the sibling tab's draft on reload");
  await closeTab(dt, views, recoveryTab);
  await restartServer();
  await reload(views);
  const signedOut = await until(views, "document.getElementById('highbay-signed-out') !== null");
  const postRestartInfo = await evaluate(
    views,
    `({
      href: location.href,
      storage: localStorage.getItem("highbay.session") === null ? 0 : 1,
      text: document.getElementById("highbay-signed-out")?.innerText || ""
    })`
  );
  const dataStatus = await evaluate(
    views,
    `fetch(${JSON.stringify(input.origin + "/changes")}).then((r) => r.status, (e) => e.message)`
  );

  facts.reload = {
    stayed_signed_in: !stayedSignedIn.timed_out,
    sibling_signed_in: !siblingSignedIn.timed_out,
    other_port_storage: otherPortStorage,
    signed_out_text: postRestartInfo.text,
    signed_out_timed_out: signedOut.timed_out,
    post_restart_storage: postRestartInfo.storage,
    href: postRestartInfo.href,
    data_request_status: dataStatus,
  };

  await dt.send("Target.closeTarget", { targetId: views.targetId });
}

// runMilestonesScenario opens the Build stage of a change whose saved state
// already records accepted tests, a passed slice check, a running
// verification, and a submitted Skeptic review, then walks verification
// attempt 2 (failed) and attempt 3 (running) so each capture proves the
// current attempt's row replaced the previous one. The Go test flips run
// directories through the page server's /__test/act endpoint between phases.
async function runMilestonesScenario(dt, input, facts) {
  const tab = await openTab(dt);
  await setViewport(tab, 1440, 900);
  await navigate(tab, input.origin + "/views?view=build#link=" + input.link);
  const buildReady = await until(tab,
    `document.querySelector('[aria-label="Build stages"]') !== null ||
     Array.from(document.querySelectorAll("main button, main a")).some((el) => /Builder|Tester/.test(el.textContent || ""))`);
  if (buildReady.timed_out) {
    throw new Error("The Build stage did not open at " + (await evaluate(tab, "location.href")) + ": " +
      (await evaluate(tab, "document.body?.innerText?.slice(0, 2000) || ''")));
  }
  const panel = `document.querySelector("#highbay-agents[data-state=open][data-tab=activity]")`;
  const panelText = () => evaluate(tab, `(${panel})?.innerText || ""`);
  const expandPanel = async () => {
    if (!await evaluate(tab, `Boolean(${panel})`)) {
      await evaluate(tab, `document.getElementById("highbay-agents-toggle")?.click(), true`);
      if ((await until(tab, `Boolean(${panel})`)).timed_out) throw new Error("Agents did not open to Activity");
    }
  };
  const act = async (key) => {
    const response = await fetch(input.origin + "/__test/act", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ key }),
    });
    if (!response.ok) throw new Error("The milestone run action " + key + " failed with " + response.status);
  };
  const waitForPanel = async (shows, hides, label) => {
    const conditions = [
      ...shows.map((text) => `panel.includes(${JSON.stringify(text)})`),
      ...hides.map((text) => `!panel.includes(${JSON.stringify(text)})`),
    ];
    const ready = await until(tab,
      `(() => { const panel = (${panel})?.innerText || "";
         return ${conditions.join(" && ")}; })()`);
    if (ready.timed_out) {
      const state = await evaluate(tab,
        `(() => { const panel = ${panel};
           return { present: panel !== null, state: panel?.dataset.state || "",
             html: (panel?.outerHTML || "").slice(0, 1500),
             body: (document.body?.innerText || "").slice(0, 1500) }; })()`);
      if (input.capture_directory) {
        await captureScreenshot(tab, input.capture_directory + "/milestones-debug.png");
      }
      throw new Error(label + " did not appear in Activity. Panel present=" + state.present +
        " state=" + JSON.stringify(state.state) + " text=" + JSON.stringify(await panelText()) +
        " html=" + state.html + " body=" + state.body);
    }
  };

  await expandPanel();
  await waitForPanel(
    ["Tests accepted", "Slice check passed", "Verification", "Running", "Review submitted"],
    ["Review the design"],
    "The recorded milestone rows",
  );
  if (!await evaluate(tab, `Array.from(document.querySelectorAll('main button'))
    .some(button => button.textContent.includes('shop') && button.textContent.includes('Checked'))`)) {
    throw new Error("A stale Builder assignment hid the saved slice check in Build");
  }
  const initialText = await panelText();
  facts.milestones = {
    tests_accepted: initialText.includes("Tests accepted"),
    slice_check_passed: initialText.includes("Slice check passed"),
    verification_running: initialText.includes("Running"),
    review_submitted: initialText.includes("Review submitted"),
    skeptic_no_status: await evaluate(tab, `(() => {
      const row = (${panel})?.querySelector('[data-activity-role="skeptic-1"]');
      return row?.dataset.status === "done" && !row.hasAttribute("data-activity-working") &&
        row.querySelector(".activity-panel-state") === null;
    })()`),
  };
  await captureBriefScreens(tab, input.capture_directory, "milestones", expandPanel);

  // A read follow-up can leave the same terminal active after the review
  // ends. The action stays with the saved review and opens that terminal.
  const skepticRow = `(${panel})?.querySelector('[data-activity-role="skeptic-1"]')`;
  const terminalAction = `Array.from((${skepticRow})?.querySelectorAll('button') ?? [])
    .find(button => button.textContent.trim() === "Open terminal · Active")`;
  await setViewport(tab, 390, 844, true);
  await evaluate(tab, `(${terminalAction})?.focus(), true`);
  if (!await evaluate(tab, `(() => {
    const button = ${terminalAction};
    const bounds = button?.getBoundingClientRect();
    return document.activeElement === button && bounds?.left >= 0 && bounds.right <= innerWidth &&
      button.scrollWidth <= button.clientWidth;
  })()`)) throw new Error("The Skeptic's active terminal action did not fit or take focus");
  await pressEnter(tab);
  if ((await until(tab, `!!document.querySelector('.workspace-terminal[aria-label="Skeptic terminal"]')`)).timed_out) {
    throw new Error("The active terminal action did not open the Skeptic's terminal");
  }
  await evaluate(tab, "document.querySelector('#highbay-terminal-back')?.click(), true");
  if ((await until(tab, `document.activeElement === (${terminalAction})`)).timed_out) {
    throw new Error("Returning from the terminal did not restore the Skeptic's action focus");
  }
  const channelTab = `document.querySelector('#highbay-agents [role=tab][aria-controls$=content-channel]')`;
  await evaluate(tab, `(${channelTab}).focus(), true`);
  const readReceipt = `(() => {
    const receipt = document.querySelector('#highbay-agents[data-tab=channel] .delivery-status');
    return receipt?.querySelector('.delivery-summary')?.textContent === "Read by Skeptic · Terminal active" &&
      !receipt.hasAttribute("data-animated");
  })()`;
  if ((await until(tab, readReceipt)).timed_out) throw new Error("Project channel did not show the active terminal beside the read receipt");
  facts.milestones.skeptic_terminal_and_read = true;
  await captureBriefScreens(tab, input.capture_directory, "milestones-skeptic-receipt");
  await evaluate(tab, `document.querySelector('#highbay-agents [role=tab][aria-controls$=content-activity]')?.focus(), true`);
  await setViewport(tab, 1440, 900);

  await act("milestone-attempt-failed");
  await waitForPanel(["Did not pass"], [], "The failed verification row");
  if (!await evaluate(tab, `Array.from(document.querySelectorAll('main button'))
    .some(button => button.textContent.includes('shop') && button.textContent.includes('Repair assigned'))`)) {
    throw new Error("Build did not show the newly assigned repair beside the failed verification in Activity");
  }
  facts.milestones.verification_failed = true;
  await captureBriefScreens(tab, input.capture_directory, "milestones-verification-failed", expandPanel);

  await act("milestone-attempt-running");
  await waitForPanel(["Running"], ["Did not pass"], "The replacement running verification row");
  facts.milestones.verification_running_again = true;
  await captureBriefScreens(tab, input.capture_directory, "milestones-verification-running", expandPanel);
}

// UNCONFIRMED_CHECK_LABELS are the visible words of the notice for a check
// Highbay lost track of.
const UNCONFIRMED_CHECK_LABELS = {
  heading: "Check whether the earlier commands stopped",
  guide: "How to check",
  guideTitle: "How to check that the earlier commands stopped",
  confirm: "Confirm commands stopped",
  stale: "This check changed. Discover shows its current state.",
  request: "Let staff look up an order by its number.",
  save: "Save request",
  wait: "Saves your request only. Start it after you confirm the earlier commands stopped.",
  saved: "Your request is saved.",
  // unflushed is the server's whole answer to a confirmation whose save it
  // could not flush, and unflushedStart is how it begins.
  unflushed: "You confirmed the earlier commands stopped. You can continue now. A disk error means Highbay may " +
    "ask you again after this computer restarts.",
  unflushedStart: "You confirmed the earlier commands stopped.",
  retry: "Retry dependency check",
};

// runUnconfirmedCheckScenario opens Discover while an earlier check holds
// up baseline tests, then publishes that check's outcome. The confirmation
// is never focused on its own and the notice shows no
// folder or command. Keyboard users open How to check and return to it with
// Escape. Another tab confirming the check while the guide is open closes the
// guide with an announcement. A confirmation that reaches the server after
// another tab confirmed first is refused and announced the same way. A request
// saved while a check waits opens, and reopens, as the saved request that the
// paused step names. A confirmation from that request whose save cannot be
// flushed takes effect: its notice leaves, and the server's answer stays
// readable on the smallest phone and on a laptop, holds the focus, and is
// followed by the request's retry. A workspace read keeps that answer. Retrying
// replaces it with the new action, whether the server refuses or starts it.
async function runUnconfirmedCheckScenario(dt, input, facts) {
  const tab = await openTab(dt);
  await setViewport(tab, 1440, 900);
  await navigate(tab, input.origin + "/views#link=" + input.link);
  const fixture = async (name, body) => {
    const response = await fetch(input.origin + "/__test/" + name, {
      method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body),
    });
    if (!response.ok) throw new Error("The unconfirmed-check fixture " + name + " failed with " + response.status);
  };
  const act = (key) => fixture("act", { key });
  const control = (label) => `Array.from(document.querySelectorAll('button'))
    .find((item) => item.textContent.trim() === ${JSON.stringify(label)})`;
  const notice = `Array.from(document.querySelectorAll('section.adoption-card'))
    .find((item) => item.querySelector('h2')?.textContent.trim() === ${JSON.stringify(UNCONFIRMED_CHECK_LABELS.heading)})`;
  const guide = `document.querySelector('.adoption-check-guide')`;
  const status = `document.getElementById('highbay-workspace-status')`;
  const startedLabel = `(${notice})?.querySelector('time')?.textContent ?? ''`;
  const read = () => evaluate(tab, `(() => ({
    notice: (${notice})?.innerText ?? '',
    guide: Boolean(${guide}),
    focused: document.activeElement === document.body ? 'body' : document.activeElement?.id === 'highbay-workspace-view'
      ? 'stage' : document.activeElement?.textContent.trim().slice(0, 80) ?? '',
    status: ${status}?.textContent ?? '',
    main: document.querySelector('main')?.innerText.slice(0, 600) ?? '',
  }))()`);
  const fits = async () => {
    const overflow = await evaluate(tab, "document.documentElement.scrollWidth - innerWidth");
    if (overflow > 0) throw new Error("The page overflows by " + overflow + "px");
  };
  const capture = async (name) => {
    if (!input.capture_directory) return;
    await captureBriefScreens(tab, input.capture_directory, name, fits);
    await setViewport(tab, 1440, 900);
    await tab.dt.send("Emulation.setEmulatedMedia", {
      features: [{ name: "prefers-color-scheme", value: "light" }],
    }, tab.sessionId);
  };
  // Enter carries its text so that it activates the focused button.
  const press = async (key, code, windowsVirtualKeyCode) => {
    const text = key === "Enter" ? { text: "\r", unmodifiedText: "\r" } : {};
    await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", key, code, windowsVirtualKeyCode, ...text }, tab.sessionId);
    await tab.dt.send("Input.dispatchKeyEvent", { type: "keyUp", key, code, windowsVirtualKeyCode }, tab.sessionId);
  };
  const openGuide = async () => {
    await evaluate(tab, `(${control(UNCONFIRMED_CHECK_LABELS.guide)}).focus(), true`);
    await press("Enter", "Enter", 13);
    const pane = await until(tab, `document.activeElement?.textContent.trim() === ${JSON.stringify(UNCONFIRMED_CHECK_LABELS.guideTitle)}`);
    if (pane.timed_out) throw new Error("How to check did not open its pane: " + JSON.stringify(await read()));
  };
  // A notice that leaves the page hands focus to the page stage.
  const changed = `${status}?.textContent === ${JSON.stringify(UNCONFIRMED_CHECK_LABELS.stale)} && !(${notice}) && !(${guide})
    && document.activeElement?.id === 'highbay-workspace-view'`;

  // Discover shows the blocker before it can offer the owner's confirmation.
  const readiness = `document.querySelector('section[aria-label="Repository readiness"]')`;
  if ((await until(tab, `Boolean(${readiness})`)).timed_out) {
    throw new Error("Discover did not show the repository step: " + JSON.stringify(await read()));
  }
  await capture("waiting-for-earlier-check");
  const requestGoal = discoverGoal("Request a change");
  if (!(await evaluate(tab, `Boolean(${requestGoal}) && !${control(UNCONFIRMED_CHECK_LABELS.save)}`))) {
    throw new Error("Discover did not ask what to do before offering the request form: " + JSON.stringify(await read()));
  }
  await evaluate(tab, `(${requestGoal}).click()`);
  if ((await until(tab, `Boolean(${control(UNCONFIRMED_CHECK_LABELS.save)})`)).timed_out) {
    throw new Error("Request a change did not offer Save request: " + JSON.stringify(await read()));
  }
  const waiting = await evaluate(tab, `(${readiness}).innerText`);
  const check = `Highbay needs to finish the dependency check for ${input.waiting_check_module} at commit ${input.waiting_check_commit.slice(0, 7)}`;
  const offered = await evaluate(tab, `({
    save: Boolean(${control(UNCONFIRMED_CHECK_LABELS.save)}),
    test: Boolean(${control("Test this commit")} || ${control("Run tests now")}),
    confirm: Boolean(${control(UNCONFIRMED_CHECK_LABELS.confirm)}),
  })`);
  if (!waiting.includes(check) || !offered.save || offered.test || offered.confirm) {
    throw new Error("Discover did not offer to save while the earlier check occupied the repository step: " +
      JSON.stringify({ waiting, offered }));
  }
  await act("publish-check-outcome");

  // The notice names the check and nothing from its folder or commands, and
  // a check from an earlier day shows its date.
  if ((await until(tab, `Boolean(${notice})`)).timed_out) {
    throw new Error("Discover did not show the unconfirmed check: " + JSON.stringify(await read()));
  }
  facts.unconfirmed_check = { waiting, opened: await read() };
  if (facts.unconfirmed_check.opened.focused === UNCONFIRMED_CHECK_LABELS.confirm) {
    throw new Error("The confirmation took focus on its own");
  }
  const page = await evaluate(tab, "document.body.innerText");
  for (const text of input.forbidden_text) {
    if (page.includes(text)) throw new Error("The page shows " + JSON.stringify(text));
  }
  facts.unconfirmed_check.started_earlier = await evaluate(tab, startedLabel);
  if (!facts.unconfirmed_check.started_earlier.includes(",")) {
    throw new Error("A check from an earlier day did not show its date: " + facts.unconfirmed_check.started_earlier);
  }
  await capture("unconfirmed-check-earlier");

  // How to check opens the Detail pane; Escape returns to the link.
  await openGuide();
  facts.unconfirmed_check.guide = await evaluate(tab, `${guide}?.innerText ?? ''`);
  await capture("unconfirmed-check-guide");
  await press("Escape", "Escape", 27);
  if ((await until(tab, `document.activeElement === (${control(UNCONFIRMED_CHECK_LABELS.guide)})`)).timed_out) {
    throw new Error("Escape did not return focus to How to check: " + JSON.stringify(await read()));
  }

  // Another tab confirms the check while this tab reads the guide.
  await openGuide();
  await act("confirm-elsewhere");
  if ((await until(tab, changed)).timed_out) {
    throw new Error("The guide outlived its check: " + JSON.stringify(await read()));
  }
  facts.unconfirmed_check.replaced = await read();
  await capture("unconfirmed-check-replaced");

  // A check that started today shows its time alone.
  await evaluate(tab, `${status}.textContent = '', true`);
  await act("lose-check-today");
  if ((await until(tab, `Boolean(${notice}) && !(${startedLabel}).includes(',')`)).timed_out) {
    throw new Error("Discover did not show today's start time: " + JSON.stringify(await read()));
  }
  facts.unconfirmed_check.started_today = await evaluate(tab, startedLabel);
  await capture("unconfirmed-check-today");

  // Another tab confirms while this tab's confirmation is on its way.
  await act("hold-confirm");
  await evaluate(tab, `(${control(UNCONFIRMED_CHECK_LABELS.confirm)}).click(), true`);
  await act("wait-confirm-held");
  await act("confirm-elsewhere");
  await act("release-confirm");
  if ((await until(tab, changed)).timed_out) {
    throw new Error("The late confirmation was not announced: " + JSON.stringify(await read()));
  }
  facts.unconfirmed_check.stale = await read();
  await capture("unconfirmed-check-after");

  // While a third check waits, typed words are saved to wait for it.
  await evaluate(tab, `${status}.textContent = '', true`);
  await act("lose-check-again");
  if ((await until(tab, `Boolean(${notice})`)).timed_out) {
    throw new Error("Discover did not show the third check: " + JSON.stringify(await read()));
  }
  await evaluate(tab, `document.querySelector('form[data-brief-form] textarea').focus(), true`);
  await tab.dt.send("Input.insertText", { text: UNCONFIRMED_CHECK_LABELS.request }, tab.sessionId);
  const save = control(UNCONFIRMED_CHECK_LABELS.save);
  if ((await until(tab, `(${save})?.disabled === false &&
    document.body.innerText.includes(${JSON.stringify(UNCONFIRMED_CHECK_LABELS.wait)})`)).timed_out) {
    throw new Error("Save request was not offered: " + JSON.stringify(await read()));
  }
  await capture("unconfirmed-check-save");
  await evaluate(tab, `(${save}).click(), true`);
  const savedRequest = `Array.from(document.querySelectorAll('h1'))
    .some((item) => item.textContent.trim() === ${JSON.stringify(UNCONFIRMED_CHECK_LABELS.heading)}) &&
    document.body.innerText.includes(${JSON.stringify(UNCONFIRMED_CHECK_LABELS.saved)})`;
  if ((await until(tab, savedRequest)).timed_out) {
    throw new Error("The saved request did not open: " + JSON.stringify(await read()));
  }
  await act("check-saved-request");
  await reload(tab);
  if ((await until(tab, savedRequest)).timed_out) {
    throw new Error("The saved request did not reopen: " + JSON.stringify(await read()));
  }
  await act("check-saved-request");
  facts.unconfirmed_check.saved = await read();
  await capture("unconfirmed-check-saved");

  // The confirmation's save is in place but its flush fails. On the smallest
  // phone, the owner scrolls Confirm as far up the screen as it goes and
  // presses it. The notice leaves, and the server's answer takes the focus in
  // a visible alert that the page brings into view.
  await act("fail-flush");
  await setViewport(tab, 320, 844, true);
  await evaluate(tab, `(() => {
    const confirm = ${control(UNCONFIRMED_CHECK_LABELS.confirm)};
    confirm.scrollIntoView({ block: "start" });
    confirm.focus({ preventScroll: true });
    return true;
  })()`);
  await press("Enter", "Enter", 13);
  const answer = `Array.from(document.querySelectorAll('p.workspace-error[role="alert"]'))
    .find((item) => item.textContent.startsWith(${JSON.stringify(UNCONFIRMED_CHECK_LABELS.unflushedStart)}))`;
  const answered = await until(tab, `Boolean(${answer}) && !(${control(UNCONFIRMED_CHECK_LABELS.confirm)}) &&
    document.activeElement === (${answer})`);
  if (answered.timed_out) {
    throw new Error("The unflushed confirmation left no readable answer: " + JSON.stringify(await read()));
  }
  const answerText = await evaluate(tab, `(${answer}).textContent`);
  if (answerText !== UNCONFIRMED_CHECK_LABELS.unflushed) {
    throw new Error("The answer is not the server's whole message: " + JSON.stringify(answerText));
  }
  const answeredPage = await evaluate(tab, "document.body.innerText");
  for (const text of input.unflushed_forbidden_text) {
    if (answeredPage.includes(text)) throw new Error("The answer shows " + JSON.stringify(text));
  }
  if ((await read()).status === UNCONFIRMED_CHECK_LABELS.stale) {
    throw new Error("The unflushed confirmation was announced as a changed check");
  }
  await act("check-request-after-confirm");
  await act("restore-flush");
  // readAnswer reads the answer's place in the viewport and its reading size.
  const readAnswer = () => evaluate(tab, `(() => {
    const node = ${answer};
    const rect = node.getBoundingClientRect();
    return { left: rect.left, right: rect.right, top: rect.top, bottom: rect.bottom,
      fontSize: parseFloat(getComputedStyle(node).fontSize), overflow: document.documentElement.scrollWidth - innerWidth,
      innerWidth, innerHeight };
  })()`);
  // tabFromAnswer reports the control that Tab reaches from the answer.
  const tabFromAnswer = async () => {
    await press("Tab", "Tab", 9);
    return evaluate(tab, "document.activeElement?.textContent.trim() ?? ''");
  };
  // At each size the answer is readable in view where the page left it, and
  // Tab leaves it for the step the saved request offers next. The laptop
  // layout gets the focus back on the answer, as the browser places it.
  facts.unconfirmed_check.unflushed = { text: answerText, sizes: {} };
  for (const [width, height, viewport] of [[320, 844, "small-phone"], [1280, 820, "laptop"]]) {
    if (viewport === "laptop") {
      await setViewport(tab, width, height);
      await evaluate(tab, `(${answer}).focus(), true`);
    }
    const box = await readAnswer();
    if (box.left < 0 || box.right > box.innerWidth || box.top < 0 || box.bottom > box.innerHeight ||
        box.fontSize < 14 || box.overflow > 0) {
      throw new Error(`The answer is not readable in view on the ${viewport}: ` + JSON.stringify(box));
    }
    if (!(await evaluate(tab, `document.activeElement === (${answer})`))) {
      throw new Error(`The answer lost the focus on the ${viewport}: ` + JSON.stringify(await read()));
    }
    const next = await tabFromAnswer();
    if (next !== UNCONFIRMED_CHECK_LABELS.retry) {
      throw new Error(`Tab from the answer on the ${viewport} reached ` + JSON.stringify(next) + ", not the request's retry");
    }
    facts.unconfirmed_check.unflushed.sizes[viewport] = { ...box, next };
  }
  await evaluate(tab, `(${answer}).focus(), true`);
  await capture("unconfirmed-check-unflushed");
  if (!input.capture_directory) await setViewport(tab, 1440, 900);

  const retry = control(UNCONFIRMED_CHECK_LABELS.retry);
  const changeID = await evaluate(tab, "new URLSearchParams(location.search).get('change')");
  if (!changeID) throw new Error("The confirmation did not leave the saved request open");
  const retryPath = "/workspace/adoption/briefs/" + encodeURIComponent(changeID) + "/start";
  const isRetry = ({ method, url }) => method === "POST" && new URL(url).pathname === retryPath;
  const isOverview = ({ method, url }) => method === "GET" && new URL(url).pathname === "/workspace/overview";
  const beforeDiscover = new Set(tab.requests.filter(isOverview).map(({ id }) => id));
  const refreshedDiscover = (entry) => isOverview(entry) && !beforeDiscover.has(entry.id);
  const retries = tab.requests.filter(isRetry).length;

  // Open Discover within the same page session. Its fresh workspace read
  // leaves the answer and the saved request's Retry available.
  await evaluate(tab, "document.querySelector('.workspace-where > a').click(), true");
  if (!await settle(tab, refreshedDiscover, 1) ||
      !tab.requests.some((entry) => refreshedDiscover(entry) && entry.status === 200) ||
      (await until(tab, `document.querySelector('main[data-view="project"]') &&
        Boolean(${answer}) && (${retry})?.disabled === false`)).timed_out ||
      tab.requests.filter(isRetry).length !== retries) {
    const newReads = tab.requests.filter(refreshedDiscover).map(({ status, failure }) => ({ status, failure }));
    throw new Error("Reading Discover should keep the confirmation answer and start no check: " +
      JSON.stringify({ newReads, page: await read() }));
  }
  const retryKey = "POST " + retryPath;
  const refusal = "The workspace cannot start this dependency check.";
  await fixture("hold", { key: retryKey });
  await fixture("reply", {
    key: retryKey, status: 422,
    body: { name: "unprocessable", id: "retry-refused", message: refusal, temporary: false, timeout: false, fault: false },
  });
  await evaluate(tab, `(${retry}).click(), true`);
  await fixture("wait-held", { key: retryKey });
  const starting = control("Starting…");
  if (!await evaluate(tab, `(${starting})?.disabled === true && !(${answer})`)) {
    throw new Error("Discover's retry kept the previous answer or let the owner start it again: " + JSON.stringify(await read()));
  }
  await evaluate(tab, `(${starting}).click(), true`);
  await fixture("release", { key: retryKey });
  if ((await until(tab, `document.body.innerText.includes(${JSON.stringify(refusal)}) &&
      !(${answer}) && (${retry})?.disabled === false`)).timed_out ||
      tab.requests.filter(isRetry).length !== retries + 1) {
    throw new Error("Discover did not show just the new retry refusal: " + JSON.stringify(await read()));
  }

  // Recreate the held check so the saved request can also start a retry while
  // it shows the confirmation's answer. This call reaches the real server.
  await act("lose-check-again");
  await evaluate(tab, "history.back(), true");
  if ((await until(tab, savedRequest)).timed_out) {
    throw new Error("Back did not reopen the saved request with the check to confirm: " + JSON.stringify(await read()));
  }
  await act("fail-flush");
  await evaluate(tab, `(${control(UNCONFIRMED_CHECK_LABELS.confirm)}).click(), true`);
  if ((await until(tab, `Boolean(${answer}) && (${retry})?.disabled === false`)).timed_out) {
    throw new Error("The saved request has no answer before retrying: " + JSON.stringify(await read()));
  }
  await act("restore-flush");
  await evaluate(tab, `(${retry}).click(), true`);
  await act("check-retry-running");
  if (!await settle(tab, isRetry, retries + 2) ||
      tab.requests.filter(isRetry).at(-1).status !== 202 ||
      (await until(tab, `Boolean(${control("Stop dependency check")}) && !(${retry}) && !(${answer})`)).timed_out) {
    throw new Error("The saved request's retry did not replace the old warning with the running check: " + JSON.stringify(await read()));
  }
}

// CHECK_STOP_LABELS are the visible words the Stop journey reads and drives.
const CHECK_STOP_LABELS = {
  start: "Run tests now",
  stop: "Stop tests",
  stopping: "Stopping…",
  restart: "Restart tests",
  restarting: "Restarting…",
  stopped: "Tests stopped",
  stoppingHeading: "Stopping baseline tests",
  stoppedHeading: "Baseline tests stopped",
  request: "Let staff look up an order by its number.",
  save: "Save request",
  wait: "Saves your request only. Start it after you restart the tests.",
  heading: "Your request is saved",
  saved: "Your request is saved.",
  holdsCommit: "Drafting is on hold for all requests saved on this commit until you restart the tests.",
  holdsRequest: "Drafting for your request waits until you restart the tests.",
  otherCommit: "Restarting the tests won’t move your request to this commit.",
  stale: "This check changed. Discover shows its current state.",
  sent: "Sent to the Architect. It hasn’t been opened yet.",
};

// runRepositoryCheckStopScenario stops baseline tests whose dependency
// download outlives the local test budget. The person reaches Stop with Tab,
// stops with Enter and lands on Restart. Reload keeps the stop. A second
// commit's tests run at once and are stopped too. Restarted from the keyboard
// there, they leave the focus on the tests' heading, from which Tab reaches
// Stop, which stops them again. Checking out the first
// commit again shows its own stop. A request saved there waits, through a
// reload. With the second commit checked out again, the request's page shows
// that commit's stop and says restarting it won't move the request there.
// Restarted from that page, those tests pass, the page offers the request's
// start, and the request stays saved for the first commit. Its Restart reaches the server after another tab restarted the
// tests and only announces the change. The stopping state shows while the
// server ends the download. A Restart pressed from the keyboard leaves the
// focus on the tests' notice, from which Tab reaches Stop. A Stop that reaches
// the server after the tests passed is refused with an announcement, leaving
// the result and the request's single delivery in place. Then, in a window
// the size of 1280×820 at 200% zoom, scrolled to where a new request's
// choices first show whole, each choice and Agents take a press, and Tab
// shows each choice whole.
async function runRepositoryCheckStopScenario(dt, input, facts) {
  const tab = await openTab(dt);
  await setViewport(tab, 1440, 900);
  await navigate(tab, input.origin + "/views#link=" + input.link);
  const act = async (key) => {
    const response = await fetch(input.origin + "/__test/act", {
      method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ key }),
    });
    if (!response.ok) throw new Error("The check-stop action " + key + " failed with " + response.status);
  };
  const button = (label) => `Array.from(document.querySelectorAll('main button'))
    .find((item) => item.textContent.trim() === ${JSON.stringify(label)})`;
  const status = `document.getElementById('highbay-workspace-status')`;
  const section = `document.querySelector('.adoption-baseline')`;
  const shownCommit = `(() => {
    const opening = document.querySelector('.discover-repository code[title]');
    const readiness = Array.from(document.querySelectorAll('.adoption-meta span'))
      .find((item) => item.textContent.startsWith('Commit'))?.querySelector('code');
    return (opening ?? readiness)?.textContent.trim() ?? '';
  })()`;
  const read = (target = tab) => evaluate(target, `(() => {
    const section = ${section};
    const actions = Array.from(section?.querySelectorAll('.adoption-actions button') ?? []);
    return {
      heading: document.querySelector('main h1')?.textContent.trim() ?? '',
      commit: ${shownCommit},
      checked: section?.querySelector('.adoption-baseline-head')?.textContent.trim() ?? '',
      copy: section?.querySelector('.adoption-baseline-copy')?.textContent.trim() ?? '',
      actions: actions.map((item) => item.textContent.trim() + (item.disabled ? ' (disabled)' : '')),
      alert: section?.querySelector('[role=alert]')?.textContent.trim() ?? '',
      status: ${status}?.textContent ?? '',
      focused: document.activeElement === document.body ? 'body' : document.activeElement?.textContent.trim().slice(0, 80) ?? '',
    };
  })()`);
  const waitFor = async (label, predicate, target = tab) => {
    const shown = await until(target, `(() => {
      const section = ${section};
      const head = section?.querySelector('.adoption-baseline-head')?.textContent ?? '';
      const actions = Array.from(section?.querySelectorAll('.adoption-actions button') ?? [])
        .map((item) => item.textContent.trim());
      return ${predicate};
    })()`);
    if (shown.timed_out) throw new Error(label + ": " + JSON.stringify(await read(target)));
    return read(target);
  };
  // Every capture fits its viewport: no horizontal overflow at any size.
  const fits = async () => {
    const overflow = await evaluate(tab, "document.documentElement.scrollWidth - innerWidth");
    if (overflow > 0) throw new Error("The page overflows by " + overflow + "px");
  };
  const capture = async (name) => {
    if (!input.capture_directory) return;
    await captureBriefScreens(tab, input.capture_directory, name, fits);
    await setViewport(tab, 1440, 900);
    await tab.dt.send("Emulation.setEmulatedMedia", {
      features: [{ name: "prefers-color-scheme", value: "light" }],
    }, tab.sessionId);
  };
  const pressTab = async (target = tab) => {
    await target.dt.send("Input.dispatchKeyEvent", {
      type: "keyDown", key: "Tab", code: "Tab", windowsVirtualKeyCode: 9,
    }, target.sessionId);
    await target.dt.send("Input.dispatchKeyEvent", {
      type: "keyUp", key: "Tab", code: "Tab", windowsVirtualKeyCode: 9,
    }, target.sessionId);
  };
  const tabTo = async (label, target = tab) => {
    for (let presses = 0; presses < 80; presses++) {
      if (await evaluate(target, `document.activeElement === (${button(label)})`)) return presses;
      await pressTab(target);
    }
    throw new Error("Tab never reached " + label + ": " + JSON.stringify(await read(target)));
  };
  const click = (label) => evaluate(tab, `(${button(label)}).click(), true`);
  const running = `actions.includes(${JSON.stringify(CHECK_STOP_LABELS.stop)}) && head.includes('Running')`;
  const stopped = `head.includes(${JSON.stringify(CHECK_STOP_LABELS.stopped)}) &&
    actions.includes(${JSON.stringify(CHECK_STOP_LABELS.restart)}) && !actions.includes(${JSON.stringify(CHECK_STOP_LABELS.stop)})`;
  // The fixture holds the dependency download until the owner stops the check.
  if ((await until(tab, `Boolean(${button(CHECK_STOP_LABELS.start)})`)).timed_out) {
    throw new Error("Discover did not offer " + CHECK_STOP_LABELS.start + ": " +
      await evaluate(tab, "document.querySelector('main')?.innerText ?? ''"));
  }
  const first = await evaluate(tab, shownCommit);
  if (first === "") throw new Error("Discover did not show the first checked commit");
  await click(CHECK_STOP_LABELS.start);
  await act("wait-download-start");
  facts.check_stop = { running: await waitFor("The held download did not show Running with Stop", running) };
  await capture("check-stop-running");

  // Tab reaches Stop, Enter stops the check, and focus lands on Restart.
  facts.check_stop.tab_presses = await tabTo(CHECK_STOP_LABELS.stop);
  await pressEnter(tab);
  facts.check_stop.stopped = await waitFor("Stop did not end the check", stopped);
  if ((await until(tab, `document.activeElement === (${button(CHECK_STOP_LABELS.restart)})`)).timed_out) {
    throw new Error("Focus did not move to " + CHECK_STOP_LABELS.restart + ": " + JSON.stringify(await read()));
  }
  await capture("check-stop-stopped");

  // A reload keeps the stopped check and starts nothing.
  await reload(tab);
  facts.check_stop.reloaded = await waitFor("The reloaded page lost the stopped check", stopped);

  // Another commit offers its own tests, named by its commit since the
  // stopped check is on an earlier one; the owner stops them too.
  await act("advance");
  await waitFor("The next commit did not offer its own tests",
    `actions.some((label) => label.startsWith('Check commit '))`);
  const second = await evaluate(tab, shownCommit);
  if (second === "" || second === first) throw new Error("Discover did not show the next commit: " + JSON.stringify(await read()));
  facts.check_stop.next_commit = await read();
  if (!facts.check_stop.next_commit.copy.startsWith("The check on earlier commit " + first + " was stopped.")) {
    throw new Error("The next commit misnamed the earlier stop: " + JSON.stringify(facts.check_stop.next_commit));
  }
  await click("Check commit " + second);
  await waitFor("The next commit's tests did not run", running);
  await click(CHECK_STOP_LABELS.stop);
  facts.check_stop.second = await waitFor("The next commit's tests did not stop", stopped);

  // Discover's opening shows the held tests without a notice, so a Restart
  // pressed from the keyboard leaves the focus on the tests' heading, where a
  // repeated Enter does nothing and Tab reaches Stop. Stop then holds the
  // commit again.
  const onHeading = `document.activeElement === document.querySelector('.adoption-baseline h2[data-check-destination]')`;
  facts.check_stop.discover_restart_tab_presses = await tabTo(CHECK_STOP_LABELS.restart);
  await pressEnter(tab);
  await waitFor("A keyboard Restart on Discover did not run the next commit's tests", running);
  if ((await until(tab, onHeading)).timed_out) {
    throw new Error("A keyboard Restart on Discover did not leave the focus on the tests' heading: " + JSON.stringify(await read()));
  }
  await pressEnter(tab);
  await sleep(300);
  facts.check_stop.discover_keyboard_restart = await waitFor("A repeated Enter changed the tests on Discover", running);
  if (!(await evaluate(tab, onHeading))) {
    throw new Error("A repeated Enter on Discover moved the focus: " + JSON.stringify(facts.check_stop.discover_keyboard_restart));
  }
  await pressTab();
  if (!(await evaluate(tab, `document.activeElement === (${button(CHECK_STOP_LABELS.stop)})`))) {
    throw new Error("Tab from the tests' heading on Discover did not reach Stop: " + JSON.stringify(await read()));
  }
  await pressEnter(tab);
  facts.check_stop.second_again = await waitFor("Stop from the keyboard on Discover did not stop the next commit's tests", stopped);

  // Back on the first commit, its own stop is shown, and nothing ran.
  await act("return");
  if ((await until(tab, `${shownCommit} === ${JSON.stringify(first)}`)).timed_out) {
    throw new Error("Discover did not return to commit " + first + ": " + JSON.stringify(await read()));
  }
  facts.check_stop.returned = await waitFor("The first commit lost its stop", stopped);
  await act("check-no-run");
  await capture("check-stop-returned");

  // A request saved on the stopped commit waits there, through a reload.
  await activateLogControl(tab, discoverGoal("Request a change"));
  if ((await until(tab, `Boolean(document.querySelector('form[data-brief-form] textarea'))`)).timed_out) {
    throw new Error("Request a change did not open the form after tests stopped: " + JSON.stringify(await read()));
  }
  await evaluate(tab, `document.querySelector('form[data-brief-form] textarea').focus(), true`);
  await tab.dt.send("Input.insertText", { text: CHECK_STOP_LABELS.request }, tab.sessionId);
  const save = `Array.from(document.querySelectorAll('button'))
    .find((item) => item.textContent.trim() === ${JSON.stringify(CHECK_STOP_LABELS.save)})`;
  if ((await until(tab, `(${save})?.disabled === false &&
    document.body.innerText.includes(${JSON.stringify(CHECK_STOP_LABELS.wait)})`)).timed_out) {
    throw new Error("Save request was not offered: " + JSON.stringify(await read()));
  }
  await capture("check-stop-save");
  await evaluate(tab, `(${save}).click(), true`);
  const stoppedUnderHeading = `document.querySelector('main h1')?.textContent.trim() ===
    ${JSON.stringify(CHECK_STOP_LABELS.stoppedHeading)} && !head.includes(${JSON.stringify(CHECK_STOP_LABELS.stopped)}) &&
    actions.includes(${JSON.stringify(CHECK_STOP_LABELS.restart)}) && !actions.includes(${JSON.stringify(CHECK_STOP_LABELS.stop)})`;
  const savedRequest = `document.querySelector('main h1')?.textContent.trim() ===
    ${JSON.stringify(CHECK_STOP_LABELS.stoppedHeading)} &&
    document.body.innerText.includes(${JSON.stringify(CHECK_STOP_LABELS.saved)})`;
  if ((await until(tab, savedRequest)).timed_out) {
    throw new Error("The saved request did not open: " + JSON.stringify(await read()));
  }
  await act("check-saved-request");
  await reload(tab);
  if ((await until(tab, savedRequest)).timed_out) {
    throw new Error("The saved request did not reopen: " + JSON.stringify(await read()));
  }
  facts.check_stop.saved = await waitFor("The saved request lost the stopped check's Restart", stoppedUnderHeading);
  await act("check-saved-request");
  // An explicit Save while tests are stopped authorizes storage only, so the
  // page leads with Baseline tests stopped and states that the commit's stop
  // holds all requests saved on this commit until restart.
  if (facts.check_stop.saved.copy !== CHECK_STOP_LABELS.holdsCommit) {
    throw new Error(`The saved request's card misnamed what its stop holds: expected ${JSON.stringify(CHECK_STOP_LABELS.holdsCommit)}, got ${JSON.stringify(facts.check_stop.saved.copy)} (${JSON.stringify(facts.check_stop.saved)})`);
  }
  await capture("check-stop-saved");

  // With the second commit checked out, the request's page shows that
  // commit's stopped tests under its own commit. The page heading names the
  // stop, so the tests' row repeats no badge. Restarting them cannot advance
  // or move this request.
  await act("revisit");
  const otherCommit = `(${shownCommit} === ${JSON.stringify(second)})`;
  facts.check_stop.saved_elsewhere = await waitFor("The saved request did not show the second commit's stop",
    `${stoppedUnderHeading} && ${otherCommit}`);
  const requestWait = `document.querySelector('main').innerText.includes(${JSON.stringify(CHECK_STOP_LABELS.holdsRequest)})`;
  const showedRequestWait = await evaluate(tab, requestWait);
  if (facts.check_stop.saved_elsewhere.copy !== CHECK_STOP_LABELS.otherCommit || showedRequestWait) {
    throw new Error(`The second commit's stop misnamed what it means for the request: expected ${JSON.stringify(CHECK_STOP_LABELS.otherCommit)} without ${JSON.stringify(CHECK_STOP_LABELS.holdsRequest)}, got ${JSON.stringify(facts.check_stop.saved_elsewhere.copy)} (showedRequestWait=${showedRequestWait}; ${JSON.stringify(facts.check_stop.saved_elsewhere)})`);
  }
  await act("check-no-run");
  await capture("check-stop-saved-elsewhere");
  // Restarting the second commit's tests from the request's page, which then
  // pass, leaves the request saved and unsent, and offers its start there.
  await act("pass-next");
  await click(CHECK_STOP_LABELS.restart);
  await act("wait-next-passed");
  const startOffered = `Array.from(document.querySelectorAll('main button'))
    .some((item) => item.textContent.trim().startsWith('Start ')) &&
    !Array.from(document.querySelectorAll('main button')).some((item) => /^(Stop|Restart) tests$/.test(item.textContent.trim()))`;
  if ((await until(tab, startOffered)).timed_out) {
    throw new Error("The passed tests did not offer the request's start: " +
      await evaluate(tab, "document.querySelector('main')?.innerText ?? ''"));
  }
  facts.check_stop.start_elsewhere = await evaluate(tab, `({
    heading: document.querySelector('main h1')?.textContent.trim() ?? '',
    starts: Array.from(document.querySelectorAll('main button')).map((item) => item.textContent.trim())
      .filter((label) => label.startsWith('Start ')),
  })`);
  await act("check-saved-request");
  await capture("check-stop-start-elsewhere");
  await act("return");
  facts.check_stop.saved_returned = await waitFor("The saved request did not return to its own stop",
    `${stoppedUnderHeading} && ${shownCommit} === ${JSON.stringify(first)}`);
  if (facts.check_stop.saved_returned.copy !== CHECK_STOP_LABELS.holdsCommit) {
    throw new Error(`The returned stop card misnamed what its stop holds: expected ${JSON.stringify(CHECK_STOP_LABELS.holdsCommit)}, got ${JSON.stringify(facts.check_stop.saved_returned.copy)} (${JSON.stringify(facts.check_stop.saved_returned)})`);
  }
  await act("check-no-run");
  await act("check-saved-request");

  // A Restart that reaches the server after another tab restarted the tests
  // changes nothing: the page shows the running tests and says the check
  // changed, with no error.
  await evaluate(tab, `${status}.textContent = '', true`);
  await act("hold-restart");
  await click(CHECK_STOP_LABELS.restart);
  await act("wait-restart-held");
  await waitFor("The pending Restart did not show its progress",
    `actions.includes(${JSON.stringify(CHECK_STOP_LABELS.restarting)})`);
  await act("restart-elsewhere");
  await act("release-restart");
  if ((await until(tab, `${status}?.textContent === ${JSON.stringify(CHECK_STOP_LABELS.stale)}`)).timed_out) {
    throw new Error("The late Restart was not announced: " + JSON.stringify(await read()));
  }
  facts.check_stop.stale_restart = await waitFor("The page did not show the tests another tab restarted", running);
  if (facts.check_stop.stale_restart.alert !== "") {
    throw new Error("The late Restart showed an error: " + JSON.stringify(facts.check_stop.stale_restart));
  }
  await capture("check-stop-stale-restart");

  // While the server ends the download of a stop, the page heading names the
  // stopping check, the card's row repeats no Stopping badge, and no Stop or
  // Restart is offered.
  const stoppingUnderHeading = `document.querySelector('main h1')?.textContent.trim() ===
    ${JSON.stringify(CHECK_STOP_LABELS.stoppingHeading)} && !head.includes('Stopping') && actions.length === 0`;
  await act("stop-window");
  facts.check_stop.stopping = await waitFor("The page did not show the stop under way", stoppingUnderHeading);
  await capture("check-stop-stopping");
  await act("end-stop-window");
  await waitFor("The stop under way did not end in a stopped check", stoppedUnderHeading);

  // A Restart pressed from the keyboard leaves the focus on the tests'
  // notice, where a repeated Enter does nothing and Tab reaches Stop. Stop is
  // described first by that notice and then by what stopping holds, so only
  // the first id it names is the notice.
  facts.check_stop.restart_tab_presses = await tabTo(CHECK_STOP_LABELS.restart);
  await pressEnter(tab);
  await waitFor("The second restart did not run the tests", running);
  const onNotice = `(() => {
    const notice = ((${button(CHECK_STOP_LABELS.stop)})?.getAttribute('aria-describedby') ?? '').split(' ')[0];
    return notice !== '' && document.activeElement?.id === notice;
  })()`;
  if ((await until(tab, onNotice)).timed_out) {
    throw new Error("A keyboard Restart did not leave the focus on the tests' notice: " + JSON.stringify(await read()));
  }
  await pressEnter(tab);
  await sleep(300);
  facts.check_stop.keyboard_restart = await waitFor("A repeated Enter changed the restarted tests", running);
  if (!(await evaluate(tab, onNotice))) {
    throw new Error("A repeated Enter moved the focus: " + JSON.stringify(facts.check_stop.keyboard_restart));
  }
  await pressTab();
  if (!(await evaluate(tab, `document.activeElement === (${button(CHECK_STOP_LABELS.stop)})`))) {
    throw new Error("Tab from the notice did not reach Stop: " + JSON.stringify(await read()));
  }

  // A Stop that reaches the server after the tests passed changes nothing,
  // and the page says the check changed. While that same check is running,
  // open one Discover window with keyboard focus on Stop tests so one real
  // pass-download proves automatic-completion focus recovery across desktop
  // and phone widths alongside the late Stop without changing the saved record.
  await evaluate(tab, `${status}.textContent = '', true`);
  await act("hold-stop");
  await click(CHECK_STOP_LABELS.stop);
  await act("wait-stop-held");
  await waitFor("The pending Stop did not show its progress",
    `actions.some((label) => label === ${JSON.stringify(CHECK_STOP_LABELS.stopping)})`);
  const discoverWin = await openWindow(dt);
  await setViewport(discoverWin, 1440, 900);
  await navigate(discoverWin, input.origin + "/views");
  await waitFor("Discover window did not show running Stop", running, discoverWin);
  await discoverWin.dt.send("Page.bringToFront", {}, discoverWin.sessionId);
  await tabTo(CHECK_STOP_LABELS.stop, discoverWin);
  const before = await evaluate(discoverWin, `({
    scrollY: window.scrollY,
    maxScroll: Math.max(0, document.documentElement.scrollHeight - window.innerHeight),
  })`);
  await act("pass-download");
  await act("wait-passed");
  await waitFor("Discover window did not show Passed",
    `head.includes('Passed') && !actions.includes(${JSON.stringify(CHECK_STOP_LABELS.stop)})`, discoverWin);
  if ((await until(discoverWin, `document.activeElement === document.querySelector('.adoption-card h2')`)).timed_out) {
    throw new Error("Automatic completion lost focus: " + JSON.stringify(await read(discoverWin)));
  }
  const inspectFocus = (name) => evaluate(discoverWin, `(() => {
    const el = document.activeElement;
    const style = el ? getComputedStyle(el) : null;
    const rect = el ? el.getBoundingClientRect() : null;
    return {
      width: ${JSON.stringify(name)},
      text: el?.textContent.trim() ?? '',
      inMain: Boolean(el?.closest('main')),
      destinations: document.querySelectorAll('main [data-check-destination]').length,
      focusVisible: Boolean(el?.matches(':focus-visible')),
      outlineStyle: style?.outlineStyle ?? '',
      outlineWidth: parseFloat(style?.outlineWidth ?? '0'),
      scrollY: window.scrollY,
      maxScroll: Math.max(0, document.documentElement.scrollHeight - window.innerHeight),
      top: rect ? Math.round(rect.top) : -1,
      bottom: rect ? Math.round(rect.bottom) : -1,
      viewportHeight: window.innerHeight,
      overflow: document.documentElement.scrollWidth - innerWidth,
    };
  })()`);
  const assertFocus = (check, checkScroll) => {
    const clampedScroll = Math.min(before.scrollY, check.maxScroll);
    if (!check.inMain || check.text !== "Baseline tests" || check.destinations !== 1 ||
        !check.focusVisible || check.outlineStyle === "none" || !(check.outlineWidth >= 2) ||
        check.top < 0 || check.bottom > check.viewportHeight || check.overflow > 0 ||
        (checkScroll && Math.abs(check.scrollY - clampedScroll) > 2)) {
      throw new Error("Automatic completion focus check failed (" + check.width + "): " + JSON.stringify({ before, check }));
    }
  };
  const snapFocus = async (name) => {
    if (!input.capture_directory) return;
    const shot = await discoverWin.dt.send("Page.captureScreenshot", { format: "png" }, discoverWin.sessionId);
    fs.mkdirSync(input.capture_directory, { recursive: true });
    fs.writeFileSync(path.join(input.capture_directory, "check-stop-auto-pass-" + name + ".png"),
      Buffer.from(shot.data, "base64"));
  };
  const desktop = await inspectFocus("desktop");
  assertFocus(desktop, true);
  await snapFocus("desktop");
  await setViewport(discoverWin, 390, 844, true);
  const phone = await inspectFocus("phone");
  assertFocus(phone, false);
  await snapFocus("phone");
  await discoverWin.dt.send("Input.dispatchKeyEvent", {
    type: "keyDown", key: "Tab", code: "Tab", windowsVirtualKeyCode: 9,
  }, discoverWin.sessionId);
  await discoverWin.dt.send("Input.dispatchKeyEvent", {
    type: "keyUp", key: "Tab", code: "Tab", windowsVirtualKeyCode: 9,
  }, discoverWin.sessionId);
  const nextTab = await evaluate(discoverWin, `document.activeElement?.textContent.trim() ?? ''`);
  if (nextTab !== "View check output") {
    throw new Error("Next Tab after automatic completion did not reach View check output: " + nextTab);
  }
  facts.check_stop.auto_pass = { desktop, phone: { ...phone, nextTab } };
  await closeTab(dt, tab, discoverWin);
  await act("release-stop");
  if ((await until(tab, `${status}?.textContent === ${JSON.stringify(CHECK_STOP_LABELS.stale)}`)).timed_out) {
    throw new Error("The late Stop was not announced: " + JSON.stringify(await read()));
  }
  facts.check_stop.stale = await read();
  // Explicit Save stays saved after the restarted tests pass; only the person's
  // Start designing wakes the Architect.
  await act("check-saved-request");
  const startDesign = button("Start designing");
  if ((await until(tab, `Boolean(${startDesign}) && !(${startDesign}).disabled`)).timed_out) {
    throw new Error("Explicit Save did not wait for Start designing after tests passed: " + JSON.stringify(await read()));
  }
  await capture("check-stop-stale");
  await click("Start designing");
  // The page says the request was sent only after Highbay saved its notice as
  // sent, so the server's check reads a settled delivery.
  const sent = `Array.from(document.querySelectorAll('main .stage-subtitle'))
    .some((item) => item.textContent.trim() === ${JSON.stringify(CHECK_STOP_LABELS.sent)})`;
  if ((await until(tab, sent)).timed_out) {
    throw new Error("Start designing did not send the saved request to the Architect: " + JSON.stringify(await read()));
  }
  await act("check-delivered");

  // A new request on the passed commit offers Start designing beside Plan
  // change. In a 640×410 window (1280×820 at 200% zoom), scrolled to where
  // the request's choices first show whole, each choice takes a press at its
  // center and edges, and Agents takes a press. A bar across the page's width
  // is the fold; otherwise the window's bottom edge is. From there, Tab
  // shows each choice whole and uncovered, with visible focus.
  await navigate(tab, input.origin + "/views");
  const field = `document.querySelector('form[data-brief-form] textarea')`;
  const requestGoal = discoverGoal("Request a change");
  if ((await until(tab, `Boolean(${field}) || Boolean(${requestGoal})`)).timed_out) {
    throw new Error("The project page offered no new request: " + JSON.stringify(await read()));
  }
  if (!(await evaluate(tab, `Boolean(${field})`))) await activateLogControl(tab, requestGoal);
  if ((await until(tab, `Boolean(${field})`)).timed_out) {
    throw new Error("Request a change did not open the form: " + JSON.stringify(await read()));
  }
  await evaluate(tab, `${field}.focus(), true`);
  await tab.dt.send("Input.insertText", { text: CHECK_STOP_LABELS.request }, tab.sessionId);
  const choices = `Array.from(document.querySelectorAll('form[data-brief-form] .brief-submit button'))
    .filter((item) => item.getClientRects().length > 0)`;
  const choice = (label) => `${choices}.find((item) => item.textContent.trim() === ${JSON.stringify(label)})`;
  const offered = ["Start designing", "Plan change"].map((label) => `${choice(label)}?.disabled === false`).join(" && ");
  if ((await until(tab, offered)).timed_out) {
    throw new Error("A new request did not offer Start designing beside Plan change: " + JSON.stringify(
      await evaluate(tab, `${choices}.map((item) => item.textContent.trim() + (item.disabled ? " (disabled)" : ""))`)));
  }
  // reach names the first point of an element that is off screen or under
  // another element: its center, and with whole the midpoints of its four
  // edges, 2 px inside, where rounded corners still belong to it.
  const reach = `((element, whole) => {
    const box = element.getBoundingClientRect();
    const x = box.left + box.width / 2;
    const y = box.top + box.height / 2;
    const points = [[x, y]];
    if (whole) points.push([box.left + 2, y], [box.right - 2, y], [x, box.top + 2], [x, box.bottom - 2]);
    const miss = points.find(([x, y]) => !(x >= 0 && y >= 0 && x < innerWidth && y < innerHeight) ||
      !element.contains(document.elementFromPoint(x, y)));
    if (miss === undefined) return "";
    const named = document.elementFromPoint(miss[0], miss[1])?.closest("[id], [aria-label]");
    return Math.round(miss[0]) + "," + Math.round(miss[1]) + " shows " +
      (named == null ? "nothing named" : named.id ? "#" + named.id : named.getAttribute("aria-label"));
  })`;
  await setViewport(tab, 640, 410);
  await evaluate(tab, `new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))))`);
  // The element that scrolls the form moves from the top until the bottom of
  // the choices meets the fold, as a person scrolling down first sees them.
  const row = await evaluate(tab, `(() => {
    let scrolling = document.querySelector('form[data-brief-form]').parentElement;
    while (scrolling !== null && !(scrolling.scrollHeight > scrolling.clientHeight &&
      /auto|scroll/.test(getComputedStyle(scrolling).overflowY))) scrolling = scrolling.parentElement;
    scrolling ??= document.scrollingElement;
    const toggle = document.getElementById('highbay-agents-toggle');
    // The bar is the fold when it spans the width the page scrolls in, which
    // a classic scrollbar narrows below the window's.
    const fold = () => {
      const bar = toggle?.closest('section')?.getBoundingClientRect();
      const left = scrolling.getBoundingClientRect().left;
      return bar !== undefined && bar.left <= left + 1 && bar.right >= left + scrolling.clientWidth - 1
        ? bar.top : innerHeight;
    };
    const bottom = () => Math.max(...${choices}.map((item) => item.getBoundingClientRect().bottom));
    scrolling.scrollTop = 0;
    for (let step = 0; step < 3 && bottom() > fold(); step++) scrolling.scrollTop += Math.ceil(bottom() - fold());
    return {
      above_fold: bottom() <= fold(),
      missed: Object.fromEntries(${choices}.map((item) => [item.textContent.trim(), ${reach}(item, true)])
        .filter(([, miss]) => miss !== "")),
      agents: toggle === null ? "no Agents toggle" : ${reach}(toggle, false),
    };
  })()`);
  if (!row.above_fold || Object.keys(row.missed).length > 0 || row.agents !== "") {
    throw new Error("At 640x410, scrolled until the choices first show whole, a choice or Agents missed a press: " +
      JSON.stringify(row));
  }
  await evaluate(tab, `${field}.focus({ preventScroll: true }), true`);
  const labels = await evaluate(tab, `${choices}.map((item) => item.textContent.trim())`);
  const tabbed = {};
  for (const label of labels) {
    let presses = 0;
    while (!(await evaluate(tab, `document.activeElement === ${choice(label)}`))) {
      if (++presses > 20) throw new Error("Tab never reached " + label + " at 640x410");
      await pressTab();
    }
    tabbed[label] = await evaluate(tab, `(() => {
      const item = document.activeElement;
      return item.matches(':focus-visible') ? ${reach}(item, true) : "no visible focus";
    })()`);
  }
  if (Object.values(tabbed).some((miss) => miss !== "")) {
    throw new Error("At 640x410 Tab did not show a choice whole with visible focus: " + JSON.stringify(tabbed));
  }
  await setViewport(tab, 1440, 900);
}

// runMigrationPlanActionScenario opens a saved feature at each viewport and
// checks the entire primary action before moving focus or scrolling the page.
async function runMigrationPlanActionScenario(dt, input) {
  const change = encodeURIComponent(input.change);
  const url = input.origin + "/views?change=" + change;
  const primary = 'main[data-view="brief"] button[data-primary-action]';
  for (const [width, height, mobile] of [[1280, 820, false], [390, 844, true]]) {
    const tab = await openTab(dt);
    await setViewport(tab, width, height, mobile);
    await navigate(tab, url + "#link=" + input.link + "-" + width);
    const action = `document.querySelector(${JSON.stringify(primary)})`;
    const ready = `Boolean(${action} && !${action}.disabled &&
      document.getElementById("highbay-agents-toggle")?.getClientRects().length)`;
    const size = `${width}×${height}`;
    if ((await until(tab, ready)).timed_out) {
      throw new Error(`The saved feature did not show its enabled migration action and Agents at ${size}`);
    }
    const geometry = await evaluate(tab, `new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => {
      const button = ${action};
      const { left, top, right, bottom, width, height } = button.getBoundingClientRect();
      const x = left + width / 2;
      const y = top + height / 2;
      const inset = 3;
      const points = {
        center: [x, y], top: [x, top + inset], right: [right - inset, y],
        bottom: [x, bottom - inset], left: [left + inset, y],
      };
      const blocked = Object.entries(points).filter(([, [x, y]]) =>
        !button.contains(document.elementFromPoint(x, y))).map(([edge]) => edge);
      resolve({
        atStart: document.scrollingElement.scrollTop === 0 && document.body.scrollTop === 0,
        count: document.querySelectorAll(${JSON.stringify(primary)}).length,
        withinViewport: width > 2 * inset && height > 2 * inset && left >= 0 && top >= 0 &&
          right <= window.innerWidth && bottom <= window.innerHeight,
        blocked, bounds: { left, top, right, bottom }, tap: { x, y: bottom - inset },
      });
    })))`);
    if (!geometry.atStart || geometry.count !== 1 || !geometry.withinViewport || geometry.blocked.length > 0) {
      throw new Error(`The migration action was not fully reachable before scrolling at ${size}: ${JSON.stringify(geometry)}`);
    }

    // Click the lower inset on the phone, where Agents could cover the button.
    if (mobile) {
      for (const type of ["mousePressed", "mouseReleased"]) {
        await dt.send("Input.dispatchMouseEvent", { ...geometry.tap, type, button: "left", clickCount: 1 }, tab.sessionId);
      }
      const continues = (request) => request.method === "POST" &&
        request.url === input.origin + "/workspace/adoption/changes/" + change + "/continue";
      if (!await settle(tab, continues, 1)) {
        throw new Error("Clicking the migration action did not complete its request");
      }
      const statuses = tab.requests.filter(continues).map((request) => request.status);
      if (statuses.length !== 1 || statuses[0] !== 204) {
        throw new Error(`Expected one accepted request to plan the migration, got ${JSON.stringify(statuses)}`);
      }
    }
    await dt.send("Target.closeTarget", { targetId: tab.targetId });
  }
}

async function main() {
  const input = JSON.parse(fs.readFileSync(process.argv[2], "utf8"));
  const dt = await DevTools.connect(input.devtools);
  try {
    const version = await dt.send("Browser.getVersion");
    const facts = {
      browser: {
        product: version.product || "",
        protocol: version.protocolVersion || "",
        user_agent: version.userAgent || "",
      },
    };
    if (input.goa_source) await runGoaSourceScenario(dt, input, facts);
    else if (input.flow_actions) await runFlowActionsScenario(dt, input);
    else if (input.milestones) await runMilestonesScenario(dt, input, facts);
    else if (input.service_placement) await runServicePlacementScenario(dt, input);
    else if (input.working_copy_review) await runWorkingCopyReviewScenario(dt, input);
    else if (input.interrupted_copy_update) await runInterruptedCopyUpdateScenario(dt, input);
    else if (input.release_deleted_copy) await runDeletedCopyReleaseScenario(dt, input);
    else if (input.legacy_copy_update) await runLegacyCopyUpdateScenario(dt, input);
    else if (input.setup_copy_restore) await runSetupCopyRestoreScenario(dt, input);
    else if (input.diagram_export) await runDiagramExportScenario(dt, input, facts);
    else if (input.respond) await runRespondScenario(dt, input);
    else if (input.migration) await runMigrationScenario(dt, input, facts);
    else if (input.migration_plan_action) await runMigrationPlanActionScenario(dt, input);
    else if (input.test_repair) await runTestRepairScenario(dt, input, facts);
    else if (input.dependency_update) await runDesignUpdateScenario(dt, input);
    else if (input.adoption_cleanup) await runHeldBaselineCleanupScenario(dt, input, facts);
    else if (input.adoption_guide) await runRepositoryAdoptionScenario(dt, input, facts);
    else if (input.unconfirmed_check) await runUnconfirmedCheckScenario(dt, input, facts);
    else if (input.repository_check_stop) await runRepositoryCheckStopScenario(dt, input, facts);
    else if (input.brief_guide) await runFirstBriefScenario(dt, input, facts);
    else if (input.obligations) await runObligationsScenario(dt, input, facts);
    else if (input.architecture_repair) await runArchitectureRepairScenario(dt, input);
    else await runSessionAndSecurityScenario(dt, input, facts);
    process.stdout.write(JSON.stringify(facts));
  } finally {
    dt.close();
  }
}

// runRespondScenario verifies the real keystrokes at the terminal stream's
// other end. Once the last prompt is answered, the same key returns to a heading.
async function runRespondScenario(dt, input) {
  const tab = await openTab(dt);
  let step = "opening the workspace";
  try {
    await setViewport(tab, 390, 844, true);
    await navigate(tab, `${input.origin}/views#link=${input.link}`);
    const pane = `document.querySelector('[data-detail-pane]:has([data-response-pane])')`;
    const title = `(${pane})?.querySelector('h2')?.textContent`;
    const terminal = `(${pane})?.querySelector('[data-input-armed]')`;
    const ready = async (condition, message) => {
      step = message;
      if ((await until(tab, condition)).timed_out) {
        const page = await evaluate(tab, "document.body.innerText.slice(-1800)").catch(() => "Page text unavailable");
        throw new Error(message + ": " + page);
      }
    };
    const sendKeyEvent = (type, key, windowsVirtualKeyCode, modifiers = 0, autoRepeat = false) => {
      const text = type === "keyDown" && key === "Enter" && modifiers === 0 ? "\r" : undefined;
      return dt.send("Input.dispatchKeyEvent", {
        type, key, code: key, windowsVirtualKeyCode, modifiers, autoRepeat, text, unmodifiedText: text,
      }, tab.sessionId);
    };
    const sendKey = async (key, windowsVirtualKeyCode, modifiers = 0) => {
      await sendKeyEvent("keyDown", key, windowsVirtualKeyCode, modifiers);
      await sendKeyEvent("keyUp", key, windowsVirtualKeyCode, modifiers);
    };
    const enter = (modifiers = 0) => sendKey("Enter", 13, modifiers);
    const report = async (role, state) => {
      const response = await fetch(`${input.origin}/__test/response-ready?role=${role}&state=${state}`, { method: "POST" });
      if (!response.ok) throw new Error("Could not report the fixture's next turn: " + response.status);
    };
    const traffic = async () => {
      const response = await fetch(`${input.origin}/__test/response-traffic`);
      if (!response.ok) throw new Error("Could not read the fixture's terminal traffic: " + response.status);
      return response.json();
    };
    const expectInput = async (expected, message) => {
      const deadline = Date.now() + 3000;
      let observed = await traffic();
      while (observed.input.length < expected.length && Date.now() < deadline) {
        await sleep(25);
        observed = await traffic();
      }
      assert.equal(observed.input, expected, message);
    };
    const capture = async (name) => {
      if (!input.capture_directory) return;
      const viewports = [[1920, 1080, "wide"], [1440, 900, "desktop"], [1280, 820, "laptop"], [390, 844, "phone"]];
      await captureBriefScreens(tab, input.capture_directory, name,
        () => evaluate(tab, 'new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))))'), viewports);
      await setViewport(tab, 390, 844, true);
    };
    await ready(`document.querySelector('#highbay-needs-you-toggle') !== null`, "The workspace did not list the prompts");
    await enter(10);
    const reconnect = `(${pane})?.querySelector('#highbay-terminal-reconnect-guide')`;
    await ready(`${title} === 'Architect' && (${terminal})?.dataset.status === 'error' &&
      (${pane})?.textContent.includes('The terminal changed while Respond was opening.') && (${reconnect})?.disabled === false`,
      "Respond did not offer a retry for the stale terminal");
    assert.deepEqual(await traffic(), { upgrades: 0, attached: 0, input: "" },
      "Respond attempted to open the replacement terminal from a stale prompt");
    await capture("respond-terminal-retry");
    const restored = await fetch(`${input.origin}/__test/response-restore`, { method: "POST" });
    if (!restored.ok) throw new Error("Could not restore the displayed terminal: " + restored.status);
    await evaluate(tab, `(${reconnect}).click()`);
    await ready(`${title} === 'Architect' && (${terminal})?.dataset.inputArmed === 'true' &&
      (${terminal})?.dataset.status === 'connected' &&
      Boolean(document.activeElement?.closest('.xterm'))`, "Respond did not focus the Architect terminal");
    await ready(`(${pane})?.textContent.includes('Needs permission') && (${pane})?.textContent.includes('Read the working copy') &&
      (${pane})?.querySelector('.response-prompt-meta')?.textContent.startsWith('Codex · Waiting since ') &&
      (${terminal})?.querySelector('.xterm-rows')?.textContent.includes('Allow once')`,
      "Respond did not show the terminal's permission prompt");
    await capture("respond-permission");
    if (input.capture_directory) {
      const options = `(${pane}).querySelector('[aria-label="Respond options"]')`;
      await evaluate(tab, `(${options}).focus()`);
      await enter();
      await ready(`Boolean(document.querySelector('[role="menu"]'))`, "Respond did not open its options");
      await capture("respond-options");
      await sendKey("Escape", 27);
    }
    await setViewport(tab, 1280, 820);
    const resizeGrip = `(${pane})?.querySelector('[aria-label="Resize Respond pane"]')`;
    await ready(`(${resizeGrip})?.getBoundingClientRect().width > 0 && (${pane}).getBoundingClientRect().width === 560`,
      "Respond did not dock at its default desktop width");
    const xtermInput = `(${terminal})?.querySelector('.xterm-helper-textarea')`;
    await evaluate(tab, `(${xtermInput}).focus()`);
    await sendKey("Escape", 27, 10);
    await ready(`document.activeElement?.matches('.dp-close')`, "Control Shift Escape did not leave terminal focus");
    const gripPoint = await evaluate(tab, `(() => {
      const rect = (${resizeGrip}).getBoundingClientRect();
      return {x: Math.round(rect.left + rect.width / 2), y: Math.round(rect.top + 52)};
    })()`);
    await dt.send("Input.dispatchMouseEvent", { type: "mousePressed", ...gripPoint, button: "left", buttons: 1, clickCount: 1 }, tab.sessionId);
    const widerPoint = { ...gripPoint, x: gripPoint.x - 44 };
    await dt.send("Input.dispatchMouseEvent", { type: "mouseMoved", ...widerPoint, button: "left", buttons: 1 }, tab.sessionId);
    await dt.send("Input.dispatchMouseEvent", { type: "mouseReleased", ...widerPoint, button: "left", clickCount: 1 }, tab.sessionId);
    const savedWidth = await evaluate(tab, "Number(localStorage.getItem('highbay.respond.width'))");
    if (savedWidth <= 580 || savedWidth >= 630) throw new Error("Dragging the Respond separator did not save a wider pane");
    await setViewport(tab, 390, 844, true);
    await evaluate(tab, `(${pane}).querySelector('button[aria-label="Next agent"]').focus()`);
    await sendKeyEvent("keyDown", "Enter", 13);
    await ready(`${title} === 'Skeptic' && (${terminal})?.dataset.inputArmed === 'true' &&
      (${terminal})?.dataset.status === 'connected' && Boolean(document.activeElement?.closest('.xterm'))`,
      "Next did not arm the Skeptic's terminal");
    await sendKeyEvent("keyDown", "Enter", 13, 0, true);
    await sendKeyEvent("keyUp", "Enter", 13);
    await sendKey("ArrowUp", 38);
    await expectInput("\x1b[A", "the explicit Next sent a held Enter into the Skeptic terminal");
    await evaluate(tab, `(${pane}).querySelector('button[aria-label="Previous agent"]').click()`);
    await ready(`${title} === 'Architect' && (${terminal})?.dataset.inputArmed === 'true' &&
      (${terminal})?.dataset.status === 'connected' && Boolean(document.activeElement?.closest('.xterm'))`,
      "Previous did not arm the Architect's terminal");
    await sendKeyEvent("keyDown", "ArrowDown", 40);
    await sendKeyEvent("keyDown", "ArrowDown", 40, 0, true);
    await sendKeyEvent("keyUp", "ArrowDown", 40);
    await report("guide", "idle");
    await ready(`(${pane})?.querySelector('.response-confirmation')?.textContent.includes('Architect no longer needs input') &&
      (${pane})?.querySelector('.dp-head .ui-badge')?.textContent === 'Idle' &&
      (${pane})?.querySelector('.dp-head-meta')?.textContent.includes('Codex') &&
      !/Waiting since|Read the working copy/.test((${pane})?.querySelector('.dp-head-meta')?.textContent ?? '') &&
      !(${pane})?.querySelector('[data-response-advancing]') && (${terminal})?.dataset.status === 'connected'`,
      "An idle terminal did not keep its client and manual controls while removing the old prompt");
    await capture("respond-idle");
    await report("guide", "blocked");
    await ready(`(${pane})?.querySelector('.dp-head .ui-badge')?.textContent === 'Needs permission'`,
      "The same Architect terminal did not show its renewed prompt");

    await setViewport(tab, 1280, 820);
    await evaluate(tab, `(${xtermInput}).focus()`);
    await report("guide", "working");
    await ready(`Boolean((${pane})?.querySelector('[data-response-advancing]'))`,
      "The Architect's confirmed return to work did not start advancing");
    await sendKey("Escape", 27, 10);
    const stoppedOnClose = `${title} === 'Architect' && document.activeElement?.matches('.dp-close') &&
      !(${pane})?.querySelector('[data-response-advancing]')`;
    await ready(stoppedOnClose, "Control Shift Escape did not stop the move and focus Close");
    await sleep(1750);
    assert.equal(await evaluate(tab, stoppedOnClose), true, "Respond moved the focus after the terminal shortcut stopped advance");

    await setViewport(tab, 390, 844, true);
    await report("guide", "blocked");
    await ready(`(${pane})?.querySelector('.dp-head .ui-badge')?.textContent === 'Needs permission'`,
      "The Architect did not show the next prompt after staying");
    await evaluate(tab, `(${xtermInput}).focus()`);
    await sendKeyEvent("keyDown", "Enter", 13);
    await expectInput("\x1b[A\x1b[B\x1b[B\r", "the Architect did not receive its own repeated key and Enter");
    await report("guide", "working");
    await ready(`${title} === 'Skeptic' && (${terminal})?.dataset.inputArmed === 'false' &&
      Boolean(document.activeElement?.closest('.xterm'))`, "Respond did not protect the next prompt");
    await sendKeyEvent("keyDown", "Enter", 13, 0, true);
    const enterKey = `(${terminal})?.querySelector('button[aria-label="Enter"]')`;
    await ready(`(${enterKey})?.disabled === true`, "The phone Enter key was active during automatic advance");
    await ready(`(${enterKey})?.disabled === false && (${enterKey}).getBoundingClientRect().height >= 44 &&
      (${enterKey}).getBoundingClientRect().bottom <= innerHeight &&
      (${enterKey}).getBoundingClientRect().top - (${terminal}).querySelector('.highbay-terminal-viewport-wrap').getBoundingClientRect().bottom >= 6`,
      "The phone Enter key did not arm below the terminal and inside the viewport");
    await sendKeyEvent("keyDown", "Enter", 13, 0, true);
    await sendKeyEvent("keyUp", "Enter", 13);
    await evaluate(tab, `(${enterKey}).click()`);
    await expectInput("\x1b[A\x1b[B\x1b[B\r\r", "the automatic advance carried Enter into the Skeptic terminal");
    await report("skeptic", "working");
    await ready(`(${pane}) === null && document.activeElement?.matches('main h1')`, "Closing Respond did not restore the page heading");
    await enter();
    await ready(`(${pane}) === null && document.activeElement?.matches('main h1')`, "Late Enter acted after the last prompt closed");

    const posted = await fetch(`${input.origin}/__test/response-question`, { method: "POST" });
    if (!posted.ok) throw new Error("Could not post the fixture question: " + posted.status);
    await ready(`document.querySelector('#highbay-needs-you-toggle') !== null`, "The saved question did not appear");
    await enter(10);
    const question = `(${pane})?.querySelector('[data-response-kind="question"]')`;
    const words = `(${question})?.querySelector('textarea')`;
    const attachReplyFile = (name) => evaluate(tab, `(() => {
      const files = new DataTransfer();
      files.items.add(new File(['Threshold: 40'], ${JSON.stringify(name)}, { type: 'text/plain' }));
      const picker = (${question}).querySelector('input[type="file"]');
      picker.files = files.files;
      picker.dispatchEvent(new Event('change', { bubbles: true }));
    })()`);
    await ready(`(${question})?.textContent.includes('Which amount is allowed?') && document.activeElement === (${words})`,
      "Respond did not open the saved question and focus its reply");
    await evaluate(tab, `(() => {
      const field = ${words};
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value').set.call(field, 'Use the amount in these notes.');
      field.dispatchEvent(new Event('input', { bubbles: true }));
    })()`);
    await attachReplyFile("approval-notes.txt");
    await ready(`(${question})?.textContent.includes('approval-notes.txt')`, "The reply did not keep its selected file");
    await ready(`!window.dispatchEvent(new Event('beforeunload', { cancelable: true }))`,
      "The browser did not warn before reloading a reply with an attached file");
    await reload(tab);
    await ready(`(${pane}) === null && document.querySelector('#highbay-needs-you-toggle') !== null`, "The question did not survive reloading");
    await sendKeyEvent("keyDown", "Enter", 13, 10);
    await ready(`(${words})?.value === 'Use the amount in these notes.' &&
      !(${question})?.textContent.includes('approval-notes.txt')`, "The exact draft did not reopen with its saved words");
    await sendKeyEvent("keyDown", "Enter", 13, 10, true);
    await sendKeyEvent("keyDown", "Enter", 13, 2, true);
    await sendKeyEvent("keyUp", "Enter", 13, 10);
    await ready(`(${words})?.value === 'Use the amount in these notes.' &&
      (${pane})?.querySelector('.response-confirmation') === null &&
      !(${question})?.querySelector('button[type="submit"]')?.disabled`, "Holding the opener submitted the saved reply");
    await attachReplyFile("approval-notes.txt");
    await ready(`(() => {
      const panel = (${question});
      const reading = panel?.querySelector('.response-question-reading');
      const editor = (${words});
      const files = panel?.querySelector('.brief-files');
      const send = panel?.querySelector('button[type="submit"]');
      const audience = panel?.querySelector('.response-audience');
      return reading?.getBoundingClientRect().bottom < editor?.getBoundingClientRect().top &&
        editor?.getBoundingClientRect().bottom < files?.getBoundingClientRect().top &&
        files?.getBoundingClientRect().bottom < send?.getBoundingClientRect().top &&
        audience?.parentElement === send?.parentElement;
    })()`, "Respond did not keep the question and attachment above the send controls");
    await setViewport(tab, 1280, 820);
    await ready(`(${resizeGrip})?.getBoundingClientRect().width > 0 && (${pane}).getBoundingClientRect().width === ${savedWidth}`,
      "Respond did not restore its width after reload");
    await setViewport(tab, 390, 844, true);
    await capture("respond-saved-reply");
    await enter(2);
    await ready(`(${pane})?.querySelector('.response-confirmation')?.textContent.includes('Sent to Architect') &&
      (${pane})?.querySelector('.dp-head-meta time') !== null && !(${question})?.querySelector('.response-question-actions')`,
      "The receipt did not keep the question date and remove the original-post action");
    if (input.capture_directory) {
      const receipt = `Array.from((${pane}).querySelectorAll('.response-confirmation button'))
        .find(button => button.textContent.trim() === 'View reply in Project channel')`;
      await evaluate(tab, `(${receipt}).focus()`);
      await capture("respond-answer-receipt");
      await evaluate(tab, `Array.from((${pane}).querySelectorAll('.response-confirmation button'))
        .find(button => button.textContent.trim() === 'Done').click()`);
    }
    await ready(`(${pane}) === null`, "Respond did not return after the recorded answer");

    await report("skeptic", "blocked");
    await ready(`document.querySelector('#highbay-needs-you-toggle') !== null`, "The Skeptic's new prompt did not appear");
    await enter(10);
    await ready(`${title} === 'Skeptic' && (${terminal})?.dataset.status === 'connected'`,
      "Respond did not connect to the Skeptic's new prompt");
    await report("skeptic", "stopped");
    await ready(`(${pane})?.querySelector('.response-confirmation')?.textContent.includes('Skeptic · Stopped') &&
      (${terminal}) == null && !(${pane})?.querySelector('[data-response-advancing]')`,
      "A stopped terminal did not show its end with manual controls");
    await capture("respond-ended");
    await evaluate(tab, `Array.from((${pane}).querySelectorAll('button')).find(button => button.textContent === 'Done').click()`);

    const nextQuestion = await fetch(`${input.origin}/__test/response-question`, { method: "POST" });
    if (!nextQuestion.ok) throw new Error("Could not post another fixture question: " + nextQuestion.status);
    await ready(`(${pane}) === null && document.querySelector('#highbay-needs-you-toggle') !== null`,
      "The workspace did not show the new question");
    await enter(10);
    await ready(`Boolean(${words}) && (${words}).value === ''`, "The new question reused an earlier answer");
    await attachReplyFile("unsent-approval.txt");
    await ready(`!window.dispatchEvent(new Event('beforeunload', { cancelable: true }))`,
      "An attachment without words did not warn before reload");
    const dismissed = await fetch(`${input.origin}/__test/response-dismiss`, { method: "POST" });
    if (!dismissed.ok) throw new Error("Could not dismiss the fixture question: " + dismissed.status);
    await ready(`(${pane})?.querySelector('.response-confirmation')?.textContent.includes('This question is no longer open') &&
      (${words})?.readOnly && !(${words})?.hasAttribute('placeholder') &&
      (${question})?.querySelector('.response-question-actions button')?.textContent.trim() === 'Project channel' &&
      (${question})?.querySelector('button[type="submit"]')?.disabled`,
      "Respond did not keep a readable, closed question and its unsent file");
    await capture("respond-question-closed");
    await evaluate(tab, `Array.from((${pane}).querySelectorAll('button')).find(button => button.textContent === 'Done').click()`);
    await evaluate(tab, `document.querySelector('#highbay-agents-toggle').click()`);
    await ready(`document.querySelector('[data-activity-unsent]')?.textContent.includes('unsent-approval.txt')`,
      "Activity did not name the closed question's unsent file");
    await evaluate(tab, `Array.from(document.querySelectorAll('[data-activity-unsent] button'))
      .find(button => button.textContent === 'Discard draft').click()`);
    await ready(`document.querySelector('[data-activity-unsent]') === null`,
      "Discard did not remove the closed question's attachment draft");
  } catch (error) {
    throw new Error(`Respond journey stopped at ${step}: ${error.message}`, { cause: error });
  } finally {
    await dt.send("Target.closeTarget", { targetId: tab.targetId });
  }
}

// runFlowActionsScenario follows one approval action to its contract, checks
// the saved usage, and returns to the focused link with both navigation paths.
async function runFlowActionsScenario(dt, input) {
  const tab = await openTab(dt);
  try {
    await setViewport(tab, 1280, 820);
    const query = new URLSearchParams({ change: input.change, revision: input.revision, view: "overview", flow: input.flow });
    await navigate(tab, `${input.origin}/views?${query}#link=${input.link}`);
    const link = `Array.from(document.querySelectorAll("a[data-flow-link]")).find((el) => el.textContent.trim() === "Approve rollback")`;
    const focused = `document.activeElement === (${link})`;
    const ready = async (condition, message) => {
      if (!(await until(tab, condition)).timed_out) return;
      if (input.capture_directory) {
        fs.mkdirSync(input.capture_directory, { recursive: true });
        await captureScreenshot(tab, path.join(input.capture_directory, "flow-actions-debug.png"));
      }
      throw new Error(`${message}: ${await evaluate(tab, "document.body.innerText.slice(0, 1400)")}`);
    };
    const approval = `(${link})?.closest(".flow-actions")`;
    await ready(`(${approval})?.innerText.includes("Asks a person first") &&
      (${approval})?.innerText.includes("Handled by Research · steps not shown in this flow")`,
    "The saved step did not name its action, approval, and destination");
    const diagnostic = 'document.querySelector(".overview-step .flow-action-diagnostic")';
    await ready(`(${diagnostic})?.innerText.includes("does not ask for it")`, "The flow did not show the approval mismatch");
    const viewports = [[1920, 1080, "1920"], [1440, 900, "1440"], [1280, 820, "1280"], [390, 844, "390"]];
    const fits = async () => {
      assert.equal(await evaluate(tab, `Array.from(document.querySelectorAll(".flow-action")).every((row) => row.scrollWidth <= row.clientWidth + 1)`), true);
      assert.equal(await evaluate(tab, `(() => {
        const note = ${diagnostic};
        const right = note.closest(".overview-step").getBoundingClientRect().right + 1;
        const text = document.createRange();
        text.selectNodeContents(note);
        return note.getBoundingClientRect().right <= right && Array.from(text.getClientRects()).every(line => line.right <= right);
      })()`), true, "The approval diagnostic extends past its flow card");
    };
    for (const [width, height] of viewports) {
      await setViewport(tab, width, height, width <= 390);
      await fits();
    }
    await captureBriefScreens(tab, input.capture_directory, "flow-actions", undefined, viewports);
    await captureBriefScreens(tab, input.capture_directory, "flow-action-mismatch", async () => {
      await evaluate(tab, `(${diagnostic}).closest(".overview-step").scrollIntoView({ block: "center", inline: "center" }), true`);
      await fits();
    }, viewports);
    await setViewport(tab, 1280, 820);
    await evaluate(tab, `(${link}).click(), true`);
    const contract = `document.querySelector('section[aria-label="Approve rollback"]')`;
    await ready(`(${contract})?.innerText.includes("Ask the responder for permission to roll back the release.") &&
      (${contract})?.innerText.includes("Used in 1 flow")`, "The link did not open its exact contract and usage");
    await captureBriefScreens(tab, input.capture_directory, "flow-action-contract", undefined, viewports);
    await evaluate(tab, "history.back(), true");
    await ready(focused, "Browser Back did not restore the action link");
    await evaluate(tab, `(${link}).click(), true`);
    const back = `Array.from(document.querySelectorAll("a")).find((el) => el.textContent.trim() === "Back to flow")`;
    await ready(`Boolean(${back})`, "The contract did not offer a return to its flow");
    await evaluate(tab, `(${back}).click(), true`);
    await ready(focused, "Back to flow did not focus its step action");
    const unused = `document.querySelector(".flow-other-actions button")`;
    await evaluate(tab, `(${unused}).click(), true`);
    await ready(`document.querySelector(".flow-other-actions").innerText.includes("Publish summary")`,
      "The unused action did not open from its group");
    const unusedLink = `document.querySelector(".flow-other-actions a[data-flow-link]")`;
    await evaluate(tab, `(${unusedLink}).click(), true`);
    await ready(`document.querySelector('section[aria-label="Publish summary"]')?.innerText.includes("Not listed in a finished flow yet")`,
      "The unused action link did not open its contract");
    await evaluate(tab, "history.back(), true");
    await ready(`document.activeElement === (${unusedLink})`, "Browser Back did not reopen the unused action");
    await evaluate(tab, `(${unusedLink}).click(), true`);
    await ready(`Boolean(${back})`, "An unused action's contract did not offer Back to flow");
    await evaluate(tab, `(${back}).click(), true`);
    await ready(`document.activeElement === (${unusedLink})`, "Back to flow did not reopen the unused action");

    await setViewport(tab, 1280, 820);
    const walk = new URLSearchParams({ change: input.change, revision: input.revision, walk: "flow", flow: input.flow, step: input.step });
    await navigate(tab, `${input.origin}/views?${walk}`);
    const system = `Array.from(document.querySelectorAll('.walk-view-toggle button')).find((el) => el.textContent.trim() === 'System diagram')`;
    const systemSelected = `(${system})?.getAttribute('aria-pressed') === 'true'`;
    await ready(`Boolean(${link}) && (${system})?.getAttribute('aria-pressed') === 'false'`, "Walk did not offer a System diagram beside Sequence");
    await evaluate(tab, `(${system}).click(), true`);
    await ready(systemSelected, "Walk did not open the selected System diagram");
    await evaluate(tab, `(${link}).click(), true`);
    await ready(`Boolean(${contract}) && Boolean(${back})`, "Walk did not open the action contract with a return link");
    await evaluate(tab, `(${back}).click(), true`);
    await ready(`(${systemSelected}) && (${focused})`, "Back to flow did not restore the chosen Walk diagram and focus");
    await captureBriefScreens(tab, input.capture_directory, "flow-action-walk-return", undefined, viewports);
    await checkPendingRequestUndo(tab, input);
  } finally {
    await dt.send("Target.closeTarget", { targetId: tab.targetId });
  }
}

// checkPendingRequestUndo drives both inline discard hosts after a simulated
// lost reply. The server still supplies the proposal that owns each editor.
async function checkPendingRequestUndo(tab, input) {
  await tab.dt.send("Page.addScriptToEvaluateOnNewDocument", { source: `(() => {
    const send = window.fetch.bind(window);
    window.fetch = async (resource, options) => {
      const url = new URL(resource, location.origin);
      const response = await send(resource, options);
      if (url.pathname !== '/studio/snapshot' || !response.ok || !sessionStorage.getItem('test-proposal-refresh')) return response;
      if (url.searchParams.get('change_id') !== ${JSON.stringify(input.change)}) return response;
      const snapshot = await response.json();
      snapshot.proposal_recovery = {
        kind: 'request_updated_proposal', reason: 'The project has moved on since this proposal.',
        source: { project_commit: '8'.repeat(40), earlier_revisions: [] },
      };
      return new Response(JSON.stringify(snapshot), { status: response.status, headers: response.headers });
    };
  })()` }, tab.sessionId);
  await setViewport(tab, 1440, 900);
  const address = `${input.origin}/views?change=${encodeURIComponent(input.change)}&view=overview`;
  await navigate(tab, address);
  const button = (label, scope = "document") => `Array.from((${scope})?.querySelectorAll('button') ?? [])
    .find(button => button.textContent.trim() === ${JSON.stringify(label)} && button.getClientRects().length > 0)`;
  const click = async (control) => {
    await waitOrFail(tab, `Boolean(${control})`, "The Undo fixture action did not appear");
    await evaluate(tab, `(${control}).focus(), (${control}).click()`);
  };
  async function loseRequest(control, route) {
    await tab.dt.send("Fetch.enable", { patterns: [{ urlPattern: `${input.origin}/changes/*/${route}` }] }, tab.sessionId);
    try {
      const paused = tab.dt.waitForEvent((message) => message.sessionId === tab.sessionId &&
        message.method === "Fetch.requestPaused" && message.params.request.method === "POST", `the ${route} request`);
      await click(control);
      const { params } = await paused;
      await tab.dt.send("Fetch.failRequest", { requestId: params.requestId, errorReason: "ConnectionReset" }, tab.sessionId);
    } finally {
      await tab.dt.send("Fetch.disable", {}, tab.sessionId);
    }
  }
  const words = "Keep the existing escalation threshold.";
  const newer = "Keep the threshold for on-call responders.";
  const request = "document.querySelector('form.row-request')";
  const editor = `(${request})?.querySelector('textarea')`;
  await click(button("Request a change"));
  await waitOrFail(tab, `Boolean(${editor}) && document.activeElement === (${editor})`, "The request editor did not take focus");
  await tab.dt.send("Input.insertText", { text: words }, tab.sessionId);
  await loseRequest(button("Send change request", request), "design-change-requests");
  await waitOrFail(tab, `Boolean((${request})?.querySelector('[role=alert]'))`, "The fixture did not lose the request reply");
  await evaluate(tab, `(${editor}).focus(), (${editor}).setSelectionRange(0, (${editor}).value.length)`);
  await tab.dt.send("Input.insertText", { text: newer }, tab.sessionId);
  await checkDiscardedCopy(tab, request, "unconfirmed-request", input.capture_directory, true);
  await waitOrFail(tab, `(${editor})?.value === ${JSON.stringify(newer)} && (${request})?.textContent.includes(${JSON.stringify(words)})`,
    "Undo did not restore the request alongside the unchanged editor");
  const key = await evaluate(tab, `Object.keys(localStorage).find(key => key.includes('pending-request.v1:') &&
    localStorage.getItem(key) === ${JSON.stringify(words)})`);
  assert.ok(key, "Undo did not restore the pending request key");
  await click(button("Delete saved copy", request));
  const updatedAttempt = "A newer request saved in another tab.";
  const other = await openTab(tab.dt);
  try {
    await navigate(other, address);
    await evaluate(other, `localStorage.setItem(${JSON.stringify(key)}, ${JSON.stringify(updatedAttempt)})`);
  } finally {
    await tab.dt.send("Target.closeTarget", { targetId: other.targetId });
  }
  await click(button("Undo", request));
  await waitOrFail(tab, `Boolean(${button("Copy discarded draft", request)}) && !(${button("Undo", request)}) &&
    localStorage.getItem(${JSON.stringify(key)}) === ${JSON.stringify(updatedAttempt)}`,
  "Undo overwrote a newer copy saved by another tab or lost access to the discarded words");

  await evaluate(tab, `sessionStorage.setItem('test-proposal-refresh', '1')`);
  await reload(tab);
  await loseRequest(button("Request updated proposal"), "proposal-refreshes");
  const recovery = `(${button("Delete saved copy")})?.closest('.proposal-agreement')`;
  await checkDiscardedCopy(tab, recovery, "unconfirmed-proposal-refresh", input.capture_directory, false);
}

// checkDiscardedCopy verifies that the inline notice survives removal of its
// request and returns focus to the exact retry action when Undo brings it back.
async function checkDiscardedCopy(tab, host, name, directory, editorStaysOpen) {
  const button = (label) => `Array.from(document.querySelectorAll('main button'))
    .find(button => button.textContent.trim() === ${JSON.stringify(label)} && button.getClientRects().length > 0)`;
  const discard = button("Delete saved copy");
  await waitOrFail(tab, `Boolean(${discard})`, "The unconfirmed request did not offer Delete saved copy");
  await evaluate(tab, `window.undoReviewHost = ${host}, (${discard}).focus(), (${discard}).click()`);
  const undo = `window.undoReviewHost?.querySelector('.discarded-notice button')`;
  await waitOrFail(tab, `Boolean(${undo}) && document.activeElement === (${undo}) &&
    window.undoReviewHost.textContent.includes('Saved copy discarded.') && !(${discard})`,
  "Discard left the pending copy visible or did not focus Undo in its host");
  const sizes = [[1440, 900, "desktop"], [390, 844, "phone"]];
  const prepare = () => evaluate(tab, `(window.undoReviewHost.querySelector('.discarded-notice') ?? document.activeElement)
    .scrollIntoView({ block: 'center' })`);
  await captureBriefScreens(tab, directory, `${name}-before-undo`, prepare, sizes);
  await setViewport(tab, 1440, 900);
  await evaluate(tab, `(${undo}).click()`);
  await waitOrFail(tab, `Boolean(${discard}) && document.activeElement?.textContent.trim() === 'Retry sending' &&
    window.undoReviewHost.contains(document.activeElement) &&
    (${editorStaysOpen} === Boolean(window.undoReviewHost.querySelector('textarea')))`,
  "Undo did not bring the pending copy and keyboard focus back");
  await captureBriefScreens(tab, directory, `${name}-after-undo`, prepare, sizes);
}

// runArchitectureRepairScenario verifies proposal architecture evidence,
// inherited import file highlights, delayed Start settlement across two real
// windows, competing-tab stale-Start 409 refusal without stalling either tab,
// keyboard focus recovery, in-memory offer-scoped consent reset, and deliberate
// Agreement on unchanged evidence.
async function runArchitectureRepairScenario(dt, input) {
  const changeID = input.change;
  const revision = input.revision;
  if (!input.origin || !changeID || !revision) {
    throw new Error("architecture_repair input requires origin, change, and revision");
  }
  const control = async (action, body) => {
    const res = await fetch(input.origin + "/__test/" + action, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    });
    if (!res.ok) throw new Error(`/__test/${action} failed (${res.status}): ${await res.text()}`);
  };
  const pressEnter = async (tab) => {
    await tab.dt.send("Input.dispatchKeyEvent", {
      type: "keyDown", key: "Enter", code: "Enter", text: "\r", unmodifiedText: "\r",
      windowsVirtualKeyCode: 13, nativeVirtualKeyCode: 13,
    }, tab.sessionId);
    await tab.dt.send("Input.dispatchKeyEvent", {
      type: "keyUp", key: "Enter", code: "Enter", windowsVirtualKeyCode: 13, nativeVirtualKeyCode: 13,
    }, tab.sessionId);
  };
  const waitBriefSent = async (tab, repairID) => {
    const deadline = Date.now() + STEP_TIMEOUT_MS;
    let last = "";
    while (Date.now() < deadline) {
      if (tab.session) {
        const res = await fetch(input.origin + "/changes/briefs/" + encodeURIComponent(repairID), {
          headers: { Authorization: tab.session, Accept: "application/json", "Sec-Fetch-Site": "same-origin" },
        });
        if (res.ok) {
          const brief = await res.json();
          last = JSON.stringify(brief.delivery ?? null);
          if (brief.delivery?.state === "sent") return;
        } else {
          last = `HTTP ${res.status}`;
        }
      }
      await sleep(POLL_MS);
    }
    throw new Error(`Repair brief ${repairID} did not reach delivery.state=sent (last=${last})`);
  };
  const proposalURL = input.origin + "/views?change=" + encodeURIComponent(changeID);
  const startPath = "/changes/" + encodeURIComponent(changeID) + "/architecture-repair";
  const startKey = "POST " + startPath;
  const workCaptureViewports = BRIEF_VIEWPORTS.filter(([width]) => [1920, 1440, 1280, 390].includes(width));
  const openWorkViaBar = async (tab) => {
    if ((await until(tab, `Boolean(Array.from(document.querySelectorAll("header a")).find((a) => a.querySelector(".workspace-project-name")))`)).timed_out) {
      throw new Error("Top bar Work link was not rendered");
    }
    await evaluate(tab, `(() => {
      const link = Array.from(document.querySelectorAll("header a")).find((a) => a.querySelector(".workspace-project-name"));
      if (!link) throw new Error("Missing top bar Work link");
      link.click();
      return true;
    })()`);
    if ((await until(tab, `Boolean(document.querySelector('section[aria-label="Requests and designs"]'))`)).timed_out) {
      throw new Error("Work Requests and designs band did not render after clicking top-bar project link");
    }
  };
  const hasButton = (label) => `Array.from(document.querySelectorAll("section.proposal-architecture button"))
    .some((b) => b.textContent.trim() === ${JSON.stringify(label)} && !b.disabled)`;
  const clickArchButton = (label) => `(() => {
    const b = Array.from(document.querySelectorAll("section.proposal-architecture button"))
      .find((el) => el.textContent.trim() === ${JSON.stringify(label)});
    if (!b) throw new Error("Missing button: " + ${JSON.stringify(label)});
    b.focus();
    b.click();
    return true;
  })()`;

  const tabA = await openWindow(dt);
  const tabB = await openWindow(dt);
  try {
    await setViewport(tabA, 1440, 900);
    await setViewport(tabB, 1440, 900);
    await navigate(tabA, proposalURL + "#link=" + input.link);
    if ((await until(tabA, hasButton("Review drawings separately"))).timed_out) {
      throw new Error("Tab A did not render proposal architecture choice: " +
        await evaluate(tabA, "document.querySelector('main')?.innerText.slice(0, 800)"));
    }
    // Tab B reuses the browser's existing signed-in session (stored by Tab A),
    // matching how a user opens a second tab on the same project.
    await navigate(tabB, proposalURL);
    if ((await until(tabB, hasButton("Review drawings separately"))).timed_out) {
      throw new Error("Tab B did not render proposal architecture choice: " +
        await evaluate(tabB, "document.querySelector('main')?.innerText.slice(0, 800)"));
    }
    if (input.capture_directory) {
      await captureBriefScreens(tabA, input.capture_directory, "architecture-repair-choice");
      await setViewport(tabA, 1440, 900);
    }

    // Step 1: Delayed accepted Start reply on Tab A, Tab B observes saved drawing
    // review, wait for Architect delivery, release Tab A's 202, then Abandon target 1.
    await control("answer-later", { key: startKey });
    await evaluate(tabA, `(() => {
      const b = Array.from(document.querySelectorAll("section.proposal-architecture button"))
        .find((el) => el.textContent.trim() === "Review drawings separately");
      b.scrollIntoView({ block: "center" });
      b.focus();
      return true;
    })()`);
    await pressEnter(tabA);
    await control("wait-held", { key: startKey });
    const busyState = await evaluate(tabA, `(() => {
      const b = Array.from(document.querySelectorAll("section.proposal-architecture button"))
        .find((el) => el.textContent.includes("Starting drawing review"));
      return {
        busy: b?.getAttribute("aria-busy"),
        keptFocus: document.activeElement === b,
      };
    })()`);
    if (busyState.busy !== "true" || !busyState.keptFocus) {
      throw new Error("Tab A did not stay busy and focused while Start reply was delayed: " + JSON.stringify(busyState));
    }

    // Tab B observes real saved drawing review while Tab A's 202 response is still held.
    await reload(tabB);
    if ((await until(tabB, `document.querySelector("section.proposal-architecture")?.innerText.includes("Waiting on drawing review")`)).timed_out) {
      throw new Error("Tab B did not observe saved Waiting on drawing review while Tab A's reply waited");
    }
    const repair1ID = await evaluate(tabB, `(() => {
      const link = Array.from(document.querySelectorAll("section.proposal-architecture a"))
        .find((a) => a.textContent.trim() === "Open drawing review");
      return link ? new URL(link.href).searchParams.get("change") : null;
    })()`);
    if (!repair1ID) throw new Error("Tab B did not link to the saved drawing review");
    await waitBriefSent(tabB, repair1ID);

    // Release Tab A's real 202 response before any subsequent Start.
    await control("release", { key: startKey });
    if ((await until(tabA, `new URL(location.href).searchParams.get("change") === ${JSON.stringify(repair1ID)}`)).timed_out) {
      throw new Error("Tab A did not open the confirmed waiting drawing review after its delayed 202 arrived");
    }

    // Verify Work (reached via the real top-bar project link) shows both the
    // queued feature ("Waiting on drawing review") and the drawing review while
    // Needs you stays free of a feature continuation entry, and that opening
    // the queued feature opens its exact proposal revision.
    await openWorkViaBar(tabA);
    if ((await until(tabA, `(() => {
      const links = Array.from(document.querySelectorAll('section[aria-label="Requests and designs"] a'));
      const feature = links.find((a) => new URL(a.href).searchParams.get("change") === ${JSON.stringify(changeID)});
      const review = links.find((a) => new URL(a.href).searchParams.get("change") === ${JSON.stringify(repair1ID)});
      return Boolean(feature && review &&
        feature.textContent.includes("Waiting on drawing review") &&
        review.textContent.includes("Drawing review for Keep refunds bounded"));
    })()`)).timed_out) {
      throw new Error("Work did not show queued feature Waiting on drawing review alongside drawing review: " +
        await evaluate(tabA, "document.querySelector('main')?.innerText.slice(0, 800)"));
    }
    if (input.capture_directory) {
      await captureBriefScreens(tabA, input.capture_directory, "architecture-repair-work-waiting", undefined, workCaptureViewports);
      await setViewport(tabA, 1440, 900);
      await tabA.dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "light" }] }, tabA.sessionId);
    }
    const passiveNeedsYou = await evaluate(tabA, `(() => {
      const toggle = document.getElementById("highbay-needs-you-toggle");
      if (!toggle) return { hasToggle: false };
      toggle.click();
      return { hasToggle: true };
    })()`);
    if (passiveNeedsYou.hasToggle) {
      if ((await until(tabA, `Boolean(document.getElementById("highbay-needs-you-tray"))`)).timed_out) {
        throw new Error("Needs you tray failed to open during passive-wait check");
      }
      const featureInTray = await evaluate(tabA, `(() => {
        const tray = document.getElementById("highbay-needs-you-tray");
        const found = Array.from(tray?.querySelectorAll("a") ?? []).some((a) =>
          new URL(a.href).searchParams.get("change") === ${JSON.stringify(changeID)});
        document.getElementById("highbay-needs-you-toggle")?.click();
        return found;
      })()`);
      if (featureInTray) {
        throw new Error("Needs you unexpectedly listed the passively waiting feature");
      }
      await until(tabA, `!document.getElementById("highbay-needs-you-tray")`);
    }
    await evaluate(tabA, `(() => {
      const a = Array.from(document.querySelectorAll('section[aria-label="Requests and designs"] a'))
        .find((el) => new URL(el.href).searchParams.get("change") === ${JSON.stringify(changeID)});
      if (!a) throw new Error("Missing queued feature Work link");
      a.click();
      return true;
    })()`);
    if ((await until(tabA, `new URL(location.href).searchParams.get("change") === ${JSON.stringify(changeID)} && new URL(location.href).searchParams.get("revision") === ${JSON.stringify(revision)} && document.querySelector("section.proposal-architecture")?.innerText.includes("Waiting on drawing review")`)).timed_out) {
      throw new Error("Opening queued feature from Work did not show Waiting on drawing review on its exact proposal");
    }

    // Switch isolated repo branch at identical commit -> verify Work and Needs
    // you (reached via real links) both surface "Checkout changed" and open the
    // exact feature proposal without a shortcut Continue button, then restore.
    await control("act", { key: "drawing-review-compare-branch" });
    try {
      await openWorkViaBar(tabA);
      if ((await until(tabA, `(() => {
        const links = Array.from(document.querySelectorAll('section[aria-label="Requests and designs"] a'));
        const feature = links.find((a) => new URL(a.href).searchParams.get("change") === ${JSON.stringify(changeID)});
        return Boolean(feature && feature.textContent.includes("Checkout changed"));
      })()`)).timed_out) {
        throw new Error("Work did not show Checkout changed after switching branch: " +
          await evaluate(tabA, "document.querySelector('main')?.innerText.slice(0, 800)"));
      }
      if ((await until(tabA, `Boolean(document.getElementById("highbay-needs-you-toggle"))`)).timed_out) {
        throw new Error("Needs you trigger did not appear for Checkout changed");
      }
      await evaluate(tabA, `document.getElementById("highbay-needs-you-toggle").click(), true`);
      if ((await until(tabA, `(() => {
        const tray = document.getElementById("highbay-needs-you-tray");
        const link = Array.from(tray?.querySelectorAll("a") ?? []).find((a) =>
          new URL(a.href).searchParams.get("change") === ${JSON.stringify(changeID)});
        return Boolean(link && link.textContent.includes("Checkout changed"));
      })()`)).timed_out) {
        throw new Error("Needs you tray did not show Checkout changed for the queued feature");
      }
      const trayShortcut = await evaluate(tabA, `(() => {
        const tray = document.getElementById("highbay-needs-you-tray");
        return Array.from(tray?.querySelectorAll("button") ?? []).some((b) =>
          /continue this feature/i.test(b.textContent || ""));
      })()`);
      if (trayShortcut) {
        throw new Error("Needs you tray must not add a shortcut Continue button without reviewing");
      }
      if (input.capture_directory) {
        const keepTrayOpen = async () => {
          const open = await evaluate(tabA, `Boolean(document.getElementById("highbay-needs-you-tray"))`);
          if (!open) {
            await evaluate(tabA, `document.getElementById("highbay-needs-you-toggle")?.click(), true`);
            await until(tabA, `Boolean(document.getElementById("highbay-needs-you-tray"))`);
          }
        };
        await captureBriefScreens(tabA, input.capture_directory, "architecture-repair-work-checkout-changed", keepTrayOpen, workCaptureViewports);
        await setViewport(tabA, 1440, 900);
        await tabA.dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "light" }] }, tabA.sessionId);
        await keepTrayOpen();
      }
      await evaluate(tabA, `(() => {
        const tray = document.getElementById("highbay-needs-you-tray");
        const link = Array.from(tray?.querySelectorAll("a") ?? []).find((a) =>
          new URL(a.href).searchParams.get("change") === ${JSON.stringify(changeID)});
        if (!link) throw new Error("Missing Checkout changed link in Needs you tray");
        link.click();
        return true;
      })()`);
      if ((await until(tabA, `new URL(location.href).searchParams.get("change") === ${JSON.stringify(changeID)} && new URL(location.href).searchParams.get("revision") === ${JSON.stringify(revision)} && document.querySelector("section.proposal-architecture")?.innerText.includes("Checkout changed")`)).timed_out) {
        throw new Error("Needs you Checkout changed link did not open the exact feature proposal");
      }
      await openWorkViaBar(tabA);
      if ((await until(tabA, `(() => {
        const links = Array.from(document.querySelectorAll('section[aria-label="Requests and designs"] a'));
        const feature = links.find((a) => new URL(a.href).searchParams.get("change") === ${JSON.stringify(changeID)});
        return Boolean(feature && feature.textContent.includes("Checkout changed"));
      })()`)).timed_out) {
        throw new Error("Work did not show Checkout changed before clicking the Work row");
      }
      await evaluate(tabA, `(() => {
        const link = Array.from(document.querySelectorAll('section[aria-label="Requests and designs"] a'))
          .find((a) => new URL(a.href).searchParams.get("change") === ${JSON.stringify(changeID)});
        if (!link) throw new Error("Missing Checkout changed link in Work");
        link.click();
        return true;
      })()`);
      if ((await until(tabA, `new URL(location.href).searchParams.get("change") === ${JSON.stringify(changeID)} && new URL(location.href).searchParams.get("revision") === ${JSON.stringify(revision)} && document.querySelector("section.proposal-architecture")?.innerText.includes("Checkout changed")`)).timed_out) {
        throw new Error("Work Checkout changed link did not open the exact feature proposal");
      }
    } finally {
      await control("act", { key: "drawing-review-restore-branch" });
    }
    await reload(tabA);
    if ((await until(tabA, `document.querySelector("section.proposal-architecture")?.innerText.includes("Waiting on drawing review")`)).timed_out) {
      throw new Error("Tab A did not restore Waiting on drawing review after returning to original branch");
    }

    // Abandon target 1 from Tab B: verify Escape and Cancel return focus to the
    // surviving opener, then confirm Abandon and verify focus lands visibly on
    // the Architecture review heading above the renewed choice.
    await evaluate(tabB, clickArchButton("Abandon drawing review"));
    if ((await until(tabB, `Boolean(document.querySelector('#workspace-abandon-architecture-repair')?.open)`)).timed_out) {
      throw new Error("Abandon confirmation modal did not open on Tab B");
    }
    await tabB.dt.send("Input.dispatchKeyEvent", {
      type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27, nativeVirtualKeyCode: 27,
    }, tabB.sessionId);
    await tabB.dt.send("Input.dispatchKeyEvent", {
      type: "keyUp", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27, nativeVirtualKeyCode: 27,
    }, tabB.sessionId);
    if ((await until(tabB, `!document.querySelector('#workspace-abandon-architecture-repair')?.open && document.activeElement?.textContent?.trim() === "Abandon drawing review"`)).timed_out) {
      throw new Error("Escape on Abandon dialog did not return focus to the surviving Abandon drawing review button");
    }
    await evaluate(tabB, clickArchButton("Abandon drawing review"));
    if ((await until(tabB, `Boolean(document.querySelector('#workspace-abandon-architecture-repair')?.open)`)).timed_out) {
      throw new Error("Abandon confirmation modal did not reopen for Cancel check on Tab B");
    }
    await evaluate(tabB, `(() => {
      const keep = Array.from(document.querySelectorAll('#workspace-abandon-architecture-repair button'))
        .find((el) => el.textContent.trim() === "Keep waiting");
      if (!keep) throw new Error("Missing Keep waiting cancel button");
      keep.click();
      return true;
    })()`);
    if ((await until(tabB, `!document.querySelector('#workspace-abandon-architecture-repair')?.open && document.activeElement?.textContent?.trim() === "Abandon drawing review"`)).timed_out) {
      throw new Error("Canceling Abandon did not return focus to the surviving Abandon drawing review button");
    }
    await evaluate(tabB, clickArchButton("Abandon drawing review"));
    if ((await until(tabB, `Boolean(document.querySelector('#workspace-abandon-architecture-repair')?.open)`)).timed_out) {
      throw new Error("Abandon confirmation modal did not reopen on Tab B");
    }
    await evaluate(tabB, `(() => {
      const b = Array.from(document.querySelectorAll('#workspace-abandon-architecture-repair button'))
        .find((el) => el.textContent.trim() === "Abandon drawing review");
      if (!b) throw new Error("Missing Abandon drawing review confirm button");
      b.click();
      return true;
    })()`);
    if ((await until(tabB, hasButton("Review drawings separately"))).timed_out) {
      throw new Error("Tab B did not return to available architecture choice after Abandon");
    }
    const afterAbandonFocus = await evaluate(tabB, `(() => {
      const active = document.activeElement;
      const rect = active?.getBoundingClientRect?.();
      return {
        tag: active?.tagName ?? null,
        cls: active?.className || "",
        text: active?.textContent?.trim() ?? null,
        visible: Boolean(rect && rect.height > 0 && rect.top >= 0 && rect.bottom <= window.innerHeight),
      };
    })()`);
    if (afterAbandonFocus.tag !== "H3" || !afterAbandonFocus.cls.includes("proposal-architecture-title") || !afterAbandonFocus.visible) {
      throw new Error("Abandon did not move focus visibly to the Architecture review heading: " + JSON.stringify(afterAbandonFocus));
    }
    await reload(tabA);
    if ((await until(tabA, hasButton("Review drawings separately"))).timed_out) {
      throw new Error("Tab A did not refresh to target 2 after Abandon");
    }

    // Step 2: Hold Tab A's real Start gesture for target 2 locally in Tab A's
    // fetch wrapper (zero shared server gate), while Tab B starts and abandons
    // target 2. Then release Tab A and verify real 409, calm status, valid focus, and target 3.
    await evaluate(tabA, `(() => {
      const origFetch = window.fetch.bind(window);
      const targetPath = ${JSON.stringify(startPath)};
      window.__heldArchStart = null;
      window.fetch = function(resource, init) {
        const rawURL = typeof resource === "string" ? resource : resource?.url || "";
        const method = (init?.method || (typeof resource === "object" ? resource?.method : "GET") || "GET").toUpperCase();
        if (method === "POST" && new URL(rawURL, location.origin).pathname === targetPath && window.__heldArchStart === null) {
          let release;
          const gate = new Promise((resolve) => { release = resolve; });
          window.__heldArchStart = {
            body: typeof init?.body === "string" ? init.body : "",
            sendNow: () => {
              window.fetch = origFetch;
              release();
            },
          };
          return gate.then(() => origFetch(resource, init));
        }
        return origFetch(resource, init);
      };
      return true;
    })()`);
    await evaluate(tabA, `(() => {
      const b = Array.from(document.querySelectorAll("section.proposal-architecture button"))
        .find((el) => el.textContent.trim() === "Review drawings separately");
      b.scrollIntoView({ block: "center" });
      b.focus();
      return true;
    })()`);
    await pressEnter(tabA);
    if ((await until(tabA, `window.__heldArchStart !== null`)).timed_out) {
      throw new Error("Tab A did not hold target 2 Start request locally before send");
    }
    const offer2ID = await evaluate(tabA, `JSON.parse(window.__heldArchStart.body).repair_change_id`);
    if (!offer2ID || offer2ID === repair1ID) {
      throw new Error(`Expected distinct target 2 ID after Abandon (repair1=${repair1ID}, offer2=${offer2ID})`);
    }

    // Tab B cleanly starts and abandons target 2 while Tab A holds its stale gesture.
    await evaluate(tabB, clickArchButton("Review drawings separately"));
    if ((await until(tabB, `new URL(location.href).searchParams.get("change") === ${JSON.stringify(offer2ID)}`)).timed_out) {
      throw new Error("Tab B did not start and open target 2 (" + offer2ID + ")");
    }
    await waitBriefSent(tabB, offer2ID);
    await navigate(tabB, proposalURL);
    if ((await until(tabB, `document.querySelector("section.proposal-architecture")?.innerText.includes("Waiting on drawing review")`)).timed_out) {
      throw new Error("Tab B did not show Waiting on drawing review for target 2");
    }
    await evaluate(tabB, clickArchButton("Abandon drawing review"));
    if ((await until(tabB, `Boolean(document.querySelector('#workspace-abandon-architecture-repair'))`)).timed_out) {
      throw new Error("Abandon modal did not open for target 2 on Tab B");
    }
    await evaluate(tabB, `(() => {
      const b = Array.from(document.querySelectorAll('#workspace-abandon-architecture-repair button'))
        .find((el) => el.textContent.trim() === "Abandon drawing review");
      b.click();
      return true;
    })()`);
    if ((await until(tabB, hasButton("Review drawings separately"))).timed_out) {
      throw new Error("Tab B did not return to target 3 after abandoning target 2");
    }

    // Release Tab A's held stale Start request (target 2) and prove real 409 + calm status + recovery.
    const priorStarts = tabA.requests.filter((r) => r.method === "POST" && new URL(r.url).pathname === startPath).length;
    await evaluate(tabA, `window.__heldArchStart.sendNow(), true`);
    const staleStart = (r) => r.method === "POST" && new URL(r.url).pathname === startPath;
    if (!await settle(tabA, staleStart, priorStarts + 1)) {
      throw new Error("Tab A's released stale Start request did not complete");
    }
    const staleStatus = tabA.requests.filter(staleStart).at(-1)?.status;
    if (staleStatus !== 409) {
      throw new Error(`Expected 409 for stale Start on target 2, got ${staleStatus}`);
    }
    if ((await until(tabA, `Boolean(document.querySelector('section.proposal-architecture [role="status"]')) && ${hasButton("Review drawings separately")}`)).timed_out) {
      throw new Error("Tab A did not show calm superseded status and refreshed target 3");
    }
    const afterStale = await evaluate(tabA, `({
      waitingShown: document.querySelector("section.proposal-architecture")?.innerText.includes("Waiting on drawing review") || false,
      alertText: document.querySelector('section.proposal-architecture [role="alert"]')?.textContent?.trim() ?? null,
      statusText: document.querySelector('section.proposal-architecture [role="status"]')?.textContent?.trim() ?? null,
      reopenText: document.querySelector("section.proposal-architecture")?.innerText.includes("Reopen the current feature proposal") || false,
      consentChecked: document.querySelector('section.proposal-architecture input[type="checkbox"]')?.checked ?? null,
      activeTag: document.activeElement?.tagName ?? null,
      inBody: document.activeElement === document.body,
      localStorageKeys: Object.keys(window.localStorage),
      sessionStorageKeys: Object.keys(window.sessionStorage),
      overflowX: Math.max(0, document.documentElement.scrollWidth - window.innerWidth),
    })`);
    const leakedConsentKey = [...afterStale.localStorageKeys, ...afterStale.sessionStorageKeys]
      .find((k) => /arch|repair|consent/i.test(k));
    if (afterStale.waitingShown || afterStale.alertText !== null || afterStale.reopenText ||
        afterStale.statusText !== "The drawing review changed. Highbay couldn’t start that review." ||
        afterStale.consentChecked !== false || afterStale.inBody ||
        afterStale.overflowX > 0 || leakedConsentKey !== undefined) {
      throw new Error("Unexpected state after stale Start 409: " + JSON.stringify({ ...afterStale, leakedConsentKey }));
    }
    if (input.capture_directory) {
      await captureBriefScreens(tabA, input.capture_directory, "architecture-repair-stale-refusal");
      await setViewport(tabA, 1440, 900);
    }

    // Step 3: Inspect exact affected file & highlighted line, verify focus return,
    // toggle explicit consent, and deliberately Agree to unchanged evidence.
    await evaluate(tabA, `(() => {
      const b = Array.from(document.querySelectorAll("section.proposal-architecture button"))
        .find((el) => el.textContent.trim() === "Review affected files");
      if (!b) throw new Error("Missing Review affected files button");
      b.focus();
      return true;
    })()`);
    await pressEnter(tabA);
    if ((await until(tabA, `Array.from(document.querySelectorAll("aside button, [role='dialog'] button, .detail-pane button")).some((b) => b.textContent.includes("services/orders/worker.go"))`)).timed_out) {
      throw new Error("Affected files pane did not list services/orders/worker.go");
    }
    await evaluate(tabA, `(() => {
      const b = Array.from(document.querySelectorAll("button")).find((el) => el.textContent.includes("services/orders/worker.go"));
      b.click();
      return true;
    })()`);
    if ((await until(tabA, `Boolean(document.querySelector(".service-import-detail")?.innerText.includes("example.org/shop/gen/other"))`)).timed_out) {
      throw new Error("Affected file detail did not display example.org/shop/gen/other");
    }
    if (input.capture_directory) {
      await captureBriefScreens(tabA, input.capture_directory, "architecture-repair-affected-file");
      await setViewport(tabA, 1440, 900);
    }
    await evaluate(tabA, `(() => {
      const closeBtn = Array.from(document.querySelectorAll("button")).find((b) => b.getAttribute("aria-label")?.startsWith("Close ") || b.textContent.trim() === "Close");
      if (!closeBtn) throw new Error("Missing DetailPane close button");
      closeBtn.click();
      return true;
    })()`);
    if ((await until(tabA, `document.activeElement?.textContent?.trim() === "Review affected files"`)).timed_out) {
      throw new Error("Closing affected files pane did not return focus to Review affected files");
    }

    // Explicit consent unlocks Agreement; submit deliberate Agree on unchanged evidence.
    const agreeBeforeConsent = await evaluate(tabA, `(() => {
      const b = Array.from(document.querySelectorAll(".proposal-agreement button")).find((el) =>
        ["Agree and build", "Agree to design", "Agree and update build", "Agree without the Skeptic’s review"].includes(el.textContent.trim()));
      return b ? { label: b.textContent.trim(), disabled: b.disabled } : null;
    })()`);
    if (!agreeBeforeConsent || !agreeBeforeConsent.disabled) {
      throw new Error("Agree was not disabled before explicit architecture consent: " + JSON.stringify(agreeBeforeConsent));
    }
    await evaluate(tabA, `(() => {
      const box = document.querySelector('section.proposal-architecture input[type="checkbox"]');
      box.focus();
      box.click();
      return box.checked;
    })()`);
    if ((await until(tabA, `Array.from(document.querySelectorAll(".proposal-agreement button")).some((el) =>
      ["Agree and build", "Agree to design", "Agree and update build", "Agree without the Skeptic’s review"].includes(el.textContent.trim()) && !el.disabled)`)).timed_out) {
      throw new Error("Checking explicit architecture consent did not unlock Agreement");
    }
    const agreeLabel = await evaluate(tabA, `(() => {
      const b = Array.from(document.querySelectorAll(".proposal-agreement button")).find((el) =>
        ["Agree and build", "Agree to design", "Agree and update build", "Agree without the Skeptic’s review"].includes(el.textContent.trim()) && !el.disabled);
      b.click();
      return b.textContent.trim();
    })()`);
    if (agreeLabel === "Agree without the Skeptic’s review") {
      if ((await until(tabA, `Boolean(document.querySelector('#workspace-agree-early'))`)).timed_out) {
        throw new Error("Early agreement confirmation modal did not open");
      }
      await evaluate(tabA, `(() => {
        const b = Array.from(document.querySelectorAll('#workspace-agree-early button')).find((el) =>
          ["Start build", "Update build", "Agree without the Skeptic’s review"].includes(el.textContent.trim()));
        if (!b) throw new Error("Missing early agreement confirm button");
        b.click();
        return true;
      })()`);
    }
    const confirms = (r) => r.method === "POST" && new URL(r.url).pathname === "/changes/confirm";
    if (!await settle(tabA, confirms, 1)) {
      throw new Error("Deliberate Agreement POST /changes/confirm did not complete");
    }
    const confirmStatus = tabA.requests.filter(confirms).at(-1)?.status;
    if (confirmStatus < 200 || confirmStatus >= 300) {
      throw new Error(`Expected 2xx from POST /changes/confirm, got ${confirmStatus}`);
    }
    if ((await until(tabA, `document.body.innerText.includes("Your agreement is saved.") || document.body.innerText.includes("Agreed")`)).timed_out) {
      throw new Error("Page did not confirm saved Agreement after POST /changes/confirm");
    }
    const violations = await evaluate(tabA, `window.__highbayViolations || []`);
    if (violations.length > 0) {
      throw new Error("CSP violations during architecture repair scenario: " + JSON.stringify(violations));
    }
  } finally {
    await dt.send("Target.closeTarget", { targetId: tabB.targetId }).catch(() => {});
    await dt.send("Target.closeTarget", { targetId: tabA.targetId }).catch(() => {});
  }
}

// runDesignUpdateScenario checks the blocking fact and the same main
// action on both project views, before and after starting the update.
async function runDesignUpdateScenario(dt, input) {
  const tab = await openTab(dt);
  await setViewport(tab, 1440, 900);
  await navigate(tab, input.origin + "/views#link=" + input.link);
  const label = "Dependency update";
  const button = "Prepare dependency update";
  const reason = "goa.design/goa/v3";
  const capture = "dependency-update";
  const getButton = `Array.from(document.querySelectorAll("main button"))
    .filter((button) => button.textContent.trim() === ${JSON.stringify(button)})`;
  const showsBlock = `document.querySelector('[aria-label="${label}"]')?.innerText.includes(${JSON.stringify(reason)})
    && ${getButton}.length === 1`;
  const genericFailure = `document.querySelector("main")?.innerText.includes("This design could not be evaluated.")`;
  const words = "Add an order lookup.";
  const submit = "Array.from(document.querySelectorAll('[data-brief-form] button')).find((b) => b.textContent.trim() === 'Start designing')";
  if ((await until(tab, "Boolean(document.querySelector('textarea[name=brief]'))")).timed_out) {
    throw new Error("Discover did not open the request composer");
  }
  await evaluate(tab, `(() => {
    const field = document.querySelector('textarea[name=brief]');
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value").set.call(field, ${JSON.stringify(words)});
    field.dispatchEvent(new Event("input", { bubbles: true }));
    return true;
  })()`);
  const canStart = `${submit}?.textContent.trim() === "Start designing" && !${submit}.disabled`;
  if ((await until(tab, canStart)).timed_out || await evaluate(tab, `${getButton}.length !== 0`)) {
    throw new Error("Discover did not let the person save a request before checking dependencies");
  }
  await evaluate(tab, `${submit}.click(), true`);
  const saved = `location.search.startsWith("?change=") &&
    document.querySelector('.brief-original p')?.textContent === ${JSON.stringify(words)}`;
  if ((await until(tab, `(${saved}) && (${showsBlock})`)).timed_out) {
    throw new Error("The saved request did not show one dependency update action: " +
      await evaluate(tab, "document.querySelector('main')?.innerText.slice(0, 800)"));
  }
  await reload(tab);
  if ((await until(tab, `(${saved}) && (${showsBlock})`)).timed_out) {
    throw new Error("Reopening lost the saved words or the dependency update action");
  }
  await captureBriefScreens(tab, input.capture_directory, `${capture}-discover`);
  await navigate(tab, input.origin + "/views?view=current");
  if ((await until(tab, showsBlock)).timed_out) {
    throw new Error(`Current design did not show one ${button} action: ` +
      await evaluate(tab, "document.querySelector('main')?.innerText.slice(0, 800)"));
  }
  if (await evaluate(tab, genericFailure)) throw new Error("Current design repeated the failure the dependency card explains");
  await assertDesignNoticeInset(tab, `[aria-label="${label}"]`);
  await captureBriefScreens(tab, input.capture_directory, `${capture}-current`);
  await navigate(tab, input.origin + "/views?view=source&file=design%2Fdesign.go");
  const visibleSource = `Boolean(document.querySelector('.goa-source-code')?.textContent.includes('API')) && ${showsBlock}`;
  if ((await until(tab, visibleSource)).timed_out) {
    throw new Error("Goa source was unavailable while the dependency update was needed: " +
      await evaluate(tab, "document.querySelector('main')?.innerText.slice(0, 1000)"));
  }
  if (await evaluate(tab, genericFailure)) throw new Error("Goa source repeated the failure the dependency card explains");
  await assertDesignNoticeInset(tab, `[aria-label="${label}"]`);
  await captureBriefScreens(tab, input.capture_directory, `${capture}-source`);
  // Hold workspace reads after the click. The real server still admits the
  // operation, and the Work tab starts a new read that cancels the first one.
  await evaluate(tab, `(() => {
    const fetch = window.fetch.bind(window);
    const gate = Promise.withResolvers();
    const reads = { started: 0, aborted: 0, release: gate.resolve };
    window.dependencyUpdateReads = reads;
    window.fetch = async (url, options) => {
      if (new URL(url, location.origin).pathname === "/workspace/overview") {
        reads.started++;
        await Promise.race([gate.promise, new Promise((_, reject) => {
          options.signal.addEventListener("abort", () => {
            reads.aborted++;
            reject(options.signal.reason);
          }, { once: true });
        })]);
      }
      return fetch(url, options);
    };
    ${getButton}[0].click();
  })()`);
  const stillPreparing = `Boolean([...document.querySelectorAll("main button")].find((button) =>
    button.textContent.trim() === "Preparing update…" && button.disabled))`;
  if ((await until(tab, "window.dependencyUpdateReads.started > 0")).timed_out) {
    throw new Error("The admitted update did not request workspace state");
  }
  const afterRender = (check) => `new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve(${check}))))`;
  if (!await evaluate(tab, afterRender(stillPreparing))) throw new Error("Prepare reenabled before the workspace read");
  await captureBriefScreens(tab, input.capture_directory, `${capture}-preparing-source`);
  await evaluate(tab, `[...document.querySelectorAll("a")].find((link) => link.textContent.trim() === "Work").click(), true`);
  if ((await until(tab, "window.dependencyUpdateReads.started > 1 && window.dependencyUpdateReads.aborted > 0")).timed_out) {
    throw new Error("Work did not replace the first workspace read");
  }
  if (!await evaluate(tab, afterRender(stillPreparing))) throw new Error("Work offered Prepare during the superseding read");
  await captureBriefScreens(tab, input.capture_directory, `${capture}-preparing-work`);
  await evaluate(tab, "window.dependencyUpdateReads.release()");
  const active = `document.querySelector('.repair-card h2')?.textContent === ${JSON.stringify(label)} && ${getButton}.length === 0`;
  if ((await until(tab, active)).timed_out) {
    throw new Error("Starting the update did not show its isolated repair: " +
      await evaluate(tab, "document.querySelector('main')?.innerText.slice(0, 800)"));
  }
  await navigate(tab, input.origin + "/views?view=overview");
  if ((await until(tab, active)).timed_out) throw new Error("Reopening Current design did not show the active update");
  if ((await until(tab, `document.querySelector(".repair-card")?.textContent.includes("A separate agent is preparing")`)).timed_out) {
    throw new Error("The active card did not identify its separate update agent");
  }
  if (await evaluate(tab, genericFailure)) throw new Error("Reopening the active update repeated the design failure");
  await assertDesignNoticeInset(tab, ".repair-card");
  await captureBriefScreens(tab, input.capture_directory, `${capture}-active`);

}

// assertDesignNoticeInset compares the card to the first design content below
// it at every viewport size, even when screenshot capture is disabled.
async function assertDesignNoticeInset(tab, selector) {
  for (const [width, height] of BRIEF_VIEWPORTS) {
    await setViewport(tab, width, height, width <= 390);
    const edges = await evaluate(tab, `({
      notice: document.querySelector(${JSON.stringify(selector)})?.getBoundingClientRect().left ?? null,
      content: document.querySelector(".inspect-status.surface-card, .goa-source")?.getBoundingClientRect().left ?? null,
    })`);
    if (edges.notice === null || edges.content === null || Math.abs(edges.notice - edges.content) > 1) {
      throw new Error(`The design notice at ${width}px starts at ${edges.notice}; design content starts at ${edges.content}`);
    }
  }
  await setViewport(tab, 1440, 900);
}

// runWorkingCopyReviewScenario opens a working service's files from an unresolved Build review.
async function runWorkingCopyReviewScenario(dt, input) {
  const tab = await openTab(dt);
  await setViewport(tab, 1440, 900);
  // A Build of one change opens on that change's address, as after Start.
  await navigate(tab, input.origin + "/views?change=" + encodeURIComponent(input.change) + "#link=" + input.link);
  const browse = `Array.from(document.querySelectorAll('main button'))
    .find(button => button.textContent.trim() === 'Review files')`;
  const wait = (condition, message) => waitOrFail(tab, condition, message);
  // Select the service so the reader stays on its row when Verify becomes ready.
  const service = `document.querySelector('.build-list [data-build-stage="service"]')`;
  await wait(`Boolean(${service})`, "Build did not show its service");
  await evaluate(tab, `(${service}).click()`);
  await wait(`Boolean(${browse}) &&
    document.querySelector('[data-copy-review-check]')?.dataset.primaryAction === 'true' &&
    Array.from(document.querySelectorAll('main button')).filter(button => button.textContent.trim() === 'Review files').length === 1`,
    "The warning duplicated the service’s file route or lost its recheck");
  const savedPaths = `document.querySelector('[data-copy-review] [aria-label="Files from the last check"]')`;
  const checkAgain = `document.querySelector('[data-copy-review-check]')`;
  const checkout = `document.querySelector('[data-copy-review] [aria-controls][aria-expanded]')`;
  const checkoutDetails = `document.getElementById((${checkout})?.getAttribute('aria-controls'))`;
  await wait(`Boolean((${checkAgain})?.compareDocumentPosition(${savedPaths}) & Node.DOCUMENT_POSITION_FOLLOWING) &&
    Boolean((${savedPaths})?.compareDocumentPosition(${checkout}) & Node.DOCUMENT_POSITION_FOLLOWING) &&
    (${checkoutDetails})?.hidden && (${checkout})?.textContent.trim() === 'Folder and branches' &&
    !document.querySelector('[data-copy-review]').innerText.includes(${JSON.stringify(input.checkout_folder)})`,
    "The recheck must precede the saved paths and closed checkout details");
  await captureBriefScreens(tab, input.capture_directory, "build-working-copy-review", async () => {
    const fits = await evaluate(tab, `(() => {
      const warning = document.querySelector('[data-copy-review]');
      return warning.scrollWidth <= warning.clientWidth + 1;
    })()`);
    if (!fits) throw new Error("The saved checkout or working folder overflows the warning");
  });
  const stageScroll = `(document.body.scrollHeight > document.body.clientHeight + 1 ? document.body : document.scrollingElement)`;
  const scrollToEnd = `(${stageScroll}).scrollTop = (${stageScroll}).scrollHeight, true`;
  await setViewport(tab, 390, 844, true);
  await evaluate(tab, scrollToEnd);
  await wait(`(() => {
    const action = ${checkAgain};
    const rect = action.getBoundingClientRect();
    const agents = document.getElementById('highbay-agents-toggle').getBoundingClientRect();
    const scroll = ${stageScroll};
    return scroll.scrollTop > 0 && scroll.scrollHeight - scroll.clientHeight - scroll.scrollTop < 2 &&
      rect.top >= 0 && rect.bottom <= agents.top &&
      action.contains(document.elementFromPoint(rect.left + rect.width / 2, rect.top + rect.height / 2));
  })()`, "Recheck is not reachable above Agents at the end of the phone scroll");
  await captureBriefScreens(tab, input.capture_directory, "build-working-copy-recheck-reachable", async () => {
    await evaluate(tab, scrollToEnd);
  });
  await setViewport(tab, 1440, 900);
  await evaluate(tab, `(${stageScroll}).scrollTop = 0, true`);
  await evaluate(tab, `(${checkout}).focus()`);
  await pressEnter(tab);
  const clipboardPayloads = [input.checkout_folder, input.checkout_branch, input.build_branch];
  await wait(`!(${checkoutDetails})?.hidden && ${JSON.stringify(clipboardPayloads)}
    .every(value => (${checkoutDetails}).textContent.includes(value))`, "Checkout details did not show all exact values");
  await captureBriefScreens(tab, input.capture_directory, "build-working-copy-checkout-details");
  await setViewport(tab, 1440, 900);
  // Use a controlled clipboard in the fixture, keeping the real keyboard and focus behavior.
  await evaluate(tab, `Object.defineProperty(navigator, 'clipboard', { configurable: true, value: {
    writeText: async value => {
      (window.highbayCopiedCheckout ??= []).push(value);
      if (window.highbayDenyCheckoutCopy) throw new Error('fixture clipboard denial');
    },
  } }), true`);
  const copyAction = (name) => `Array.from((${checkoutDetails}).querySelectorAll('button'))
    .find(button => button.textContent.trim() === ${JSON.stringify(name)})`;
  for (const [index, label] of ["Copy folder", "Copy checked-out branch", "Copy Build branch"].entries()) {
    const action = copyAction(label);
    await evaluate(tab, `(${action}).focus()`);
    await pressEnter(tab);
    await wait(`window.highbayCopiedCheckout?.[${index}] === ${JSON.stringify(clipboardPayloads[index])} &&
      document.activeElement === (${action})`, "Copy did not preserve the exact checkout value and its focus");
  }
  const copyFolder = copyAction("Copy folder");
  await evaluate(tab, `window.highbayDenyCheckoutCopy = true, (${copyFolder}).focus()`);
  await pressEnter(tab);
  const manual = `document.querySelector('dialog[open] textarea[aria-label="Working copy folder"]')`;
  await wait(`(${manual})?.value === ${JSON.stringify(input.checkout_folder)} && document.activeElement === (${manual})`,
    "Denied copy did not offer the exact folder for manual copying");
  await setViewport(tab, 390, 844, true);
  await wait(`(() => {
    const close = document.querySelector('dialog[open] button[aria-label="Close Copy checkout value"]');
    if (!close) return false;
    const text = document.createRange();
    text.selectNodeContents(close);
    return text.getClientRects().length === 1;
  })()`, "The manual-copy Close label wrapped on the phone");
  await captureBriefScreens(tab, input.capture_directory, "build-working-copy-clipboard-recovery");
  await setViewport(tab, 1440, 900);
  await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27 }, tab.sessionId);
  await wait(`!(${manual}) && document.activeElement === (${copyFolder})`, "Closing copy recovery did not return to Copy folder");
  await evaluate(tab, `delete navigator.clipboard, (${checkout}).focus()`);
  await pressEnter(tab);
  await wait(`(${checkoutDetails})?.hidden && document.activeElement === (${checkout})`, "Closing checkout details moved focus");

  const gateRequest = async (key, action, reply) => {
    const response = await fetch(input.origin + "/__test/" + action, {
      method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ key, ...reply }),
    });
    if (!response.ok) throw new Error("The build fixture could not " + action + " " + key);
  };
  await gateRequest(input.working_copy_recheck, "answer-later");
  await evaluate(tab, `window.highbayRecheckOpener = (${checkAgain}), (${checkAgain}).focus(), true`);
  await pressEnter(tab);
  await gateRequest(input.working_copy_recheck, "wait-held");
  await wait(`document.activeElement === (${checkAgain}) && (${checkAgain})?.getAttribute('aria-busy') === 'true'`,
    "A pending recheck lost focus");
  await gateRequest(input.working_copy_recheck, "release");
  await wait(`(${checkAgain}) === window.highbayRecheckOpener && document.activeElement === (${checkAgain}) &&
    !(${checkAgain})?.hasAttribute('aria-busy')`, "A completed recheck replaced its action or lost focus");
  const nextReviewPath = `(${savedPaths})?.querySelector('button[aria-label="Open rate.txt"]')`;
  for (const type of ["keyDown", "keyUp"]) {
    await tab.dt.send("Input.dispatchKeyEvent", { type, key: "Tab", code: "Tab", windowsVirtualKeyCode: 9 }, tab.sessionId);
  }
  await wait(`document.activeElement === (${nextReviewPath})`, "Tab after the recheck did not reach the saved path");

  await evaluate(tab, `(${browse}).focus(), (${browse}).click()`);
  const row = `document.querySelector('.dp .file-review-rows button[aria-label="Open rate.txt"]')`;
  await wait(`new Set(Array.from(document.querySelectorAll('.dp li button'), (button) => button.getAttribute('aria-label'))).size === 20 &&
    Boolean(${row})`, "The live list did not show all affected paths apart");
  await setViewport(tab, 824, 900);
  await wait(`(() => {
    const action = ${checkAgain};
    if (!action?.checkVisibility({ visibilityProperty: true })) return false;
    // The label's own text: a busy label's span and its hidden reserve are
    // boxes of their own, not lines of the text a reader sees.
    const text = document.createRange();
    text.selectNodeContents(action.querySelector('.ui-button-label'));
    return action.textContent.trim() === 'Check again' && text.getClientRects().length === 1;
  })()`, "Check again did not fit on one line beside the open file list at 824px");
  await captureBriefScreens(tab, input.capture_directory, "build-working-copy-files");
  // Crossing either threshold should move focus only when its control disappears.
  const focusCases = [
    { before: 601, after: 600, control: ".change-header a[href]", lost: true },
    { before: 824, after: 823, control: ".build-list [data-build-stage='service']", lost: true },
    { before: 824, after: 823, control: ".dp .dp-close", lost: true },
    { before: 823, after: 824, control: ".dp .dp-back", lost: true },
    { before: 601, after: 600, control: ".workspace-bar button[aria-label='Project options']", lost: false },
  ];
  for (const [theme, motion] of [["light", "no-preference"], ["dark", "reduce"]]) {
    await tab.dt.send("Emulation.setEmulatedMedia", { features: [
      { name: "prefers-color-scheme", value: theme }, { name: "prefers-reduced-motion", value: motion },
    ] }, tab.sessionId);
    for (const { before, after, control, lost } of focusCases) {
      await setViewport(tab, before, 900);
      const target = `document.querySelector(${JSON.stringify(control)})`;
      if ((await until(tab, `(() => {
        const node = ${target};
        if (!node?.checkVisibility({ visibilityProperty: true })) return false;
        node.focus({ preventScroll: true });
        return document.activeElement === node;
      })()`)).timed_out) throw new Error(`The ${control} fixture could not focus its control at ${before}px`);
      await setViewport(tab, after, 900);
      const expected = lost ? "document.querySelector('.dp h2')" : target;
      if ((await until(tab, `document.activeElement === ${expected}`)).timed_out) {
        const result = await evaluate(tab, `document.activeElement === document.body ? 'body' :
          document.activeElement.getAttribute('aria-label') ?? document.activeElement.textContent.trim().slice(0, 60)`);
        throw new Error(`${theme} ${before} to ${after}px with ${control} focused ended at ${result}`);
      }
    }
    await setViewport(tab, 824, 900);
    await evaluate(tab, "document.activeElement.blur(), true");
    await setViewport(tab, 823, 900);
    if (!await evaluate(tab, "document.activeElement === document.body")) {
      throw new Error(`${theme} sheet took focus after the person had already left the visible control`);
    }
  }
  await tab.dt.send("Emulation.setEmulatedMedia", { features: [] }, tab.sessionId);
  // At 960 px the open pane leaves Build too narrow for two columns, so its
  // detail moves under the list instead of running past its own border.
  await setViewport(tab, 960, 800);
  await wait(`(() => {
    const detail = document.querySelector('.build-detail').getBoundingClientRect();
    return detail.right <= document.querySelector('.dp').getBoundingClientRect().left &&
      Array.from(document.querySelectorAll('.build-detail *')).every(node => node.getBoundingClientRect().right <= detail.right + 0.5);
  })()`, "Build's detail ran past its border beside the files pane");
  await setViewport(tab, 1440, 900);
  // A tab name and a typed backslash-t name stay two rows; each opens its own file.
  const slashLabel = String.raw`other/notes\\tone.txt`;
  const slashRow = `Array.from(document.querySelectorAll('.dp li button'))
    .find(button => button.getAttribute('aria-label') === ${JSON.stringify("Open " + slashLabel)})`;
  await evaluate(tab, `(${slashRow}).focus(), (${slashRow}).click()`);
  await wait(`document.querySelector('.build-copy-file-detail h3')?.textContent === ${JSON.stringify(slashLabel)} &&
    document.querySelector('.build-copy-file-detail pre code')?.textContent === ${JSON.stringify(`fixture text for ${slashLabel}\n`)}`,
    "The typed backslash-t row did not open its own file");
  await evaluate(tab, `document.querySelector('.dp-head button[aria-label="Back to files"]').click()`);
  await wait(`document.activeElement === (${slashRow})`, "Back did not return to the typed backslash-t row");
  await evaluate(tab, `(${row}).focus(), (${row}).click()`);
  const backToFiles = `document.querySelector('.dp-head button[aria-label="Back to files"]')`;
  const tabs = `Array.from(document.querySelectorAll('.dp [role="tab"]'))`;
  const currentText = `document.querySelector('.dp [role="tabpanel"]:not([hidden]) pre code')?.textContent`;
  await wait(`${currentText} === '7\\n' && document.activeElement === (${backToFiles})`,
    "Opening the file did not show Current and focus Back to files");
  await wait(`${tabs}.map(tab => tab.textContent.trim()).join('|') === 'Current|Staged|Unstaged'`,
    "A comparison with no changes offered an empty tab");
  await captureBriefScreens(tab, input.capture_directory, "build-working-copy-current");
  for (const [name, patch] of [
    ["Staged", "@@ -1 +1 @@\n-7\n+8\n"],
    ["Unstaged", "@@ -1 +1 @@\n-8\n+7\n"],
  ]) {
    await setViewport(tab, 1440, 900);
    const version = `${tabs}.find(tab => tab.textContent.trim() === ${JSON.stringify(name)})`;
    await evaluate(tab, `(${version}).focus(), (${version}).click()`);
    await wait(`(${version})?.getAttribute("aria-selected") === "true" &&
      ${currentText} === ${JSON.stringify(patch)} &&
      document.querySelectorAll('.dp [role="tabpanel"]:not([hidden]) pre code').length === 1`,
      "The file did not show only the " + name + " comparison");
    await captureBriefScreens(tab, input.capture_directory, "build-working-copy-" + name.toLowerCase());
  }
  await evaluate(tab, `(${backToFiles}).focus()`);
  await setViewport(tab, 390, 844, true);
  await wait(`document.activeElement === (${backToFiles}) &&
    Array.from(document.querySelectorAll('.dp-head button')).filter(button => button.offsetWidth > 0).length === 1`,
    "The phone did not preserve focus on its single Back to files action");
  await tab.dt.send("Input.dispatchKeyEvent", {
    type: "keyDown", key: "Enter", code: "Enter", windowsVirtualKeyCode: 13, text: "\r", unmodifiedText: "\r",
  }, tab.sessionId);
  await tab.dt.send("Input.dispatchKeyEvent", { type: "keyUp", key: "Enter", code: "Enter", windowsVirtualKeyCode: 13 }, tab.sessionId);
  await wait(`document.activeElement === (${row})`, "The phone did not restore focus to the file row");
  await setViewport(tab, 1440, 900);
  await evaluate(tab, `(${row}).click()`);
  await wait(`document.activeElement === (${backToFiles})`, "The reopened file did not focus Back to files");
  await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27 }, tab.sessionId);
  await wait(`!document.querySelector('.dp') && document.activeElement === (${browse})`, "Escape did not restore focus to the review");

  await setViewport(tab, 390, 844, true);
  const lastCheck = name => `Array.from(document.querySelectorAll('[data-copy-review] [aria-label="Files from the last check"] button'))
    .find(button => button.getAttribute('aria-label') === ${JSON.stringify("Open " + name)})`;
  const gone = lastCheck("prior/notes.txt");
  const saved = lastCheck("rate.txt");
  const backToBuild = `document.querySelector('.dp-head button[aria-label="Back to Build"]')`;
  await evaluate(tab, `(${gone}).focus(), (${gone}).click()`);
  const unrelated = `document.querySelector('.dp button[aria-label="Open other/notes.txt"]')`;
  await wait(`document.querySelector('.dp [role="status"]')?.textContent
    .includes('Highbay couldn’t match prior/notes.txt to a single current file.') &&
    !document.querySelector('.build-copy-file-detail') && !(${unrelated})?.getClientRects().length`,
    "A last-check link guessed an unrelated path or immediately showed the whole list");
  await captureBriefScreens(tab, input.capture_directory, "build-working-copy-missing-match");
  await setViewport(tab, 390, 844, true);
  const browseCurrent = `Array.from(document.querySelectorAll('.dp button'))
    .find(button => button.textContent.trim() === 'Browse current files')`;
  await evaluate(tab, `(${browseCurrent}).focus(), (${browseCurrent}).click()`);
  await wait(`(${unrelated}) && !(${unrelated}).closest('[hidden]') &&
    document.activeElement === document.querySelector('.dp input[aria-label="Search files"]')`,
    "Browsing did not reveal the full list and focus search");
  await evaluate(tab, `(${backToBuild}).click()`);
  await wait(`document.activeElement === (${gone})`, "Closing a missing match did not return to the last-check link");
  await evaluate(tab, `(${saved}).focus(), (${saved}).click()`);
  await wait(`document.querySelector('.build-copy-file-detail h3')?.textContent === 'rate.txt' &&
    document.querySelector('.build-copy-file-detail pre code')?.textContent === '7\\n' &&
    document.activeElement === (${backToFiles})`, "The exact last-check link did not open the live version");
  await evaluate(tab, `(${backToFiles}).click()`);
  await wait(`document.activeElement?.getAttribute('aria-label') === 'Search files'`,
    "Back to files did not focus the list");
  await evaluate(tab, `(${backToBuild}).click()`);
  await wait(`document.activeElement === (${saved})`, "Closing the pane did not return to the exact last-check link");

  // The saved check replaces the service's live source while the file is open.
  await setViewport(tab, 1440, 900);
  await evaluate(tab, `(${browse}).focus(), (${browse}).click()`);
  await wait(`Boolean(${row})`, "The service's review did not open its working files");
  await evaluate(tab, `document.querySelector('.dp input[aria-label="Search files"]').focus()`);
  await tab.dt.send("Input.insertText", { text: "txt" }, tab.sessionId);
  await pressEnter(tab);
  await wait(`document.querySelector('.dp .file-review-pager [role="status"]')?.textContent === '20 matching files'`,
    "The working files did not apply the search before opening a file");
  await evaluate(tab, `(${row}).click()`);
  await wait(`${currentText} === '7\\n' && document.activeElement === (${backToFiles})`,
    "The earlier working file was not open before the check finished");
  const checkedReads = () => tab.requests.filter(({ url }) => new URL(url).pathname.includes("/commit/"));
  const beforeCheck = checkedReads().length;
  const act = await fetch(input.origin + "/__test/act", {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ key: "finish-copy-check" }),
  });
  if (!act.ok) throw new Error("Could not complete the fixture's working-copy check");
  const updated = await fetch(input.origin + "/__test/reply", {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({
      key: "GET /change-updates", status: 200, body: { version: "copy-check-finished" },
    }),
  });
  if (!updated.ok) throw new Error("Could not publish the fixture's checked observation");
  const nextSource = `Array.from(document.querySelectorAll('.dp button')).find(button =>
    button.textContent.trim() === 'Open checked files')`;
  await wait(`Boolean(${nextSource}) && ${currentText} === '7\\n' &&
    document.querySelector('.dp [role="tab"][aria-selected="true"]')?.textContent === 'Earlier working copy' &&
    document.activeElement === (${backToFiles})`,
    "Completing the check changed the working file or took its focus");
  if (checkedReads().length !== beforeCheck) throw new Error("Finishing the service opened a checked file automatically");
  await captureBriefScreens(tab, input.capture_directory, "build-earlier-working-file");
  await setViewport(tab, 390, 844, true);
  await pressEnter(tab);
  await wait(`document.activeElement === (${nextSource}) && !document.querySelector('.dp .build-copy-file-detail')`,
    "Back from the earlier working file did not focus Open checked files");
  await wait(`(() => {
    const list = document.querySelector('.dp .file-review-rows');
    const paths = Array.from(list?.querySelectorAll('li > code.file-review-name') ?? []);
    return paths.length === 20 && paths.some(path => path.textContent === 'rate.txt') &&
      paths.every(path => getComputedStyle(path).textDecorationLine === 'none') &&
      !list.querySelector('button') && !document.querySelector('.dp input[aria-label="Search files"]') &&
      Array.from(document.querySelectorAll('.dp .build-copy-note')).some(note =>
        note.textContent === 'Earlier search for txt');
  })()`, "The earlier list did not retain its paths and search as readable evidence");
  await wait(`(() => {
    const control = (${nextSource});
    const rect = control.getBoundingClientRect();
    const body = control.closest('.dp-body').getBoundingClientRect();
    return rect.top >= body.top && rect.bottom <= Math.min(body.bottom, innerHeight) &&
      control.contains(document.elementFromPoint(rect.left + rect.width / 2, rect.top + rect.height / 2));
  })()`, "The checked files action was obscured after returning on the phone");
  await captureBriefScreens(tab, input.capture_directory, "build-earlier-working-files-back");
  await setViewport(tab, 1440, 900);
  await pressEnter(tab);
  await wait(`Boolean(${row}) && document.querySelector(".dp-sub")?.textContent.includes('Checked files')`,
    "Open checked files did not open the saved file listing");
  await captureBriefScreens(tab, input.capture_directory, "build-checked-files");
  await setViewport(tab, 1440, 900);
  await evaluate(tab, `(${row}).click()`);
  await wait(`${currentText} === '@@ -1 +1 @@\\n-7\\n+8\\n'`,
    "The checked file did not show its saved comparison");
  await captureBriefScreens(tab, input.capture_directory, "build-checked-file-diff");
  const rateTable = "RATE-LINE  zone 7   cents 988   tracked shipment\n".repeat(169);
  for (const [name, text] of [["Before", "7\n"], ["After", "8\n"]]) {
    await setViewport(tab, 1440, 900);
    const version = `${tabs}.find(tab => tab.textContent.trim() === ${JSON.stringify(name)})`;
    await evaluate(tab, `(${version}).focus()`);
    await pressEnter(tab);
    await wait(`(${version})?.getAttribute("aria-selected") === "true" &&
      ${currentText} === ${JSON.stringify(text + rateTable)}`, "The checked file did not show its saved " + name + " contents");
    await captureBriefScreens(tab, input.capture_directory, "build-checked-file-" + name.toLowerCase());
  }
  await setViewport(tab, 824, 900);
  const checkedLine = `document.querySelector('.dp [role="tabpanel"]:not([hidden]) [data-line="87"]')`;
  await evaluate(tab, `(() => {
    const line = ${checkedLine};
    const pane = line.closest('.dp-body');
    pane.scrollTop += line.getBoundingClientRect().top - pane.getBoundingClientRect().top - 35;
  })()`);
  const checkedLineVisible = `(() => {
    const line = ${checkedLine};
    const bounds = line.getBoundingClientRect();
    const pane = line.closest('.dp-body').getBoundingClientRect();
    return bounds.top >= pane.top && bounds.bottom <= pane.bottom &&
      document.activeElement === ${tabs}.find(tab => tab.textContent.trim() === 'After');
  })()`;
  await wait(checkedLineVisible, "The checked file did not start at line 87 with After focused");
  await evaluate(tab, `new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))))`);
  await setViewport(tab, 823, 900);
  await wait(checkedLineVisible, "Resizing the checked file hid line 87 or moved focus away from After");
  const reads = checkedReads().slice(beforeCheck).map(request => new URL(request.url));
  if (reads.length !== 2 || reads[1].searchParams.get("commit") !== input.checked_copy_commit) {
    throw new Error("Build did not request the selected file from the exact checked commit");
  }
  await setViewport(tab, 1440, 900);
  await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27 }, tab.sessionId);
  await wait(`!document.querySelector('.dp') && document.activeElement === (${browse})`,
    "Closing checked files did not restore the service's Review files focus");

  // A later target of the same build mounts Build's rows again. The focused
  // row gets focus back, and open files stay as the service's earlier files
  // until the owner closes them.
  const serviceTab = `document.getElementById('build-tab-service:shipments')`;
  const nextTarget = async (version) => {
    const moved = await fetch(input.origin + "/__test/act", {
      method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ key: "next-target" }),
    });
    if (!moved.ok) throw new Error("Could not give the fixture's build its next target");
    const published = await fetch(input.origin + "/__test/reply", {
      method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({
        key: "GET /change-updates", status: 200, body: { version },
      }),
    });
    if (!published.ok) throw new Error("Could not publish the fixture's next target");
  };
  await evaluate(tab, `(${serviceTab}).focus(), window.highbayFocusedRow = document.activeElement, true`);
  await nextTarget("next-target-row");
  await wait(`document.activeElement === (${serviceTab}) && !window.highbayFocusedRow.isConnected`,
    "The next target did not return focus to the row it displaced");
  await evaluate(tab, `(${browse}).focus(), (${browse}).click()`);
  await wait(`Boolean(${row})`, "Review files did not open the checked files");
  await evaluate(tab, `window.highbayFocusedRow = (${serviceTab}), true`);
  await nextTarget("next-target-files");
  await wait(`!window.highbayFocusedRow.isConnected && Array.from(document.querySelectorAll('.dp .build-copy-note'))
    .some(note => note.textContent.startsWith('These files are from an earlier state of this service.'))`,
    "The next target did not keep the checked files as earlier evidence");
  await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27 }, tab.sessionId);
  await wait(`!document.querySelector('.dp') && document.activeElement === (${browse})`,
    "Closing files after the next target did not return to Review files");

  const tapKey = async (key, windowsVirtualKeyCode, code = key) => {
    for (const type of ["keyDown", "keyUp"]) {
      await tab.dt.send("Input.dispatchKeyEvent", { type, key, code, windowsVirtualKeyCode }, tab.sessionId);
    }
  };
  const overview = "GET /workspace/overview";
  const unavailable = { status: 503, body: {
    name: "unavailable", id: "fixture", message: "Temporarily unavailable.", temporary: true, timeout: false, fault: false,
  } };
  const reconnecting = `Array.from(document.querySelectorAll('.recovery-banner')).some((banner) => banner.textContent.includes('Reconnecting to Highbay'))`;
  const beginBuildReconnect = async () => {
    await gateRequest(overview, "hold");
    await gateRequest("GET /change-updates", "reply", unavailable);
    await wait(reconnecting, "The failed change feed did not put the workspace into reconnect");
  };
  const finishBuildReconnect = async () => {
    await gateRequest(overview, "wait-held");
    await gateRequest(overview, "release");
    await wait(`!(${reconnecting})`, "The fresh overview did not restore the workspace");
  };

  // With the service's files open, the owner adds a ready change from Build.
  // The added change becomes the build's design source and the page moves
  // from the change's address to the Build address; the files and the
  // selected row stay, now as the service's earlier files.
  const earlierFiles = `Array.from(document.querySelectorAll('.dp .build-copy-note'))
    .some(note => note.textContent.startsWith('These files are from an earlier state of this service.'))`;
  const shipmentsSelected = `(${serviceTab})?.getAttribute('aria-selected') === 'true'`;
  const included = (title) => `Array.from(document.querySelectorAll('main li'))
    .some(item => item.textContent.includes(${JSON.stringify(title)}) && Boolean(item.querySelector('[aria-label="Actions for ' + ${JSON.stringify(title)} + '"]')))`;
  if (await evaluate(tab, `location.search`) !== "?change=" + encodeURIComponent(input.change)) {
    throw new Error("The one-change build did not stay on its change address");
  }
  await evaluate(tab, `(${browse}).focus(), (${browse}).click()`);
  await wait(`Boolean(${row}) && ${shipmentsSelected}`, "Review files did not open the current checked files");
  const offered = await fetch(input.origin + "/__test/act", {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ key: "offer-addition" }),
  });
  if (!offered.ok) throw new Error("Could not make the fixture's second change ready");
  const ready = await fetch(input.origin + "/__test/reply", {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({
      key: "GET /change-updates", status: 200, body: { version: "addition-ready" },
    }),
  });
  if (!ready.ok) throw new Error("Could not publish the fixture's ready change");
  const add = `Array.from(document.querySelectorAll('main button')).find(button => button.textContent.trim() === 'Add to this build now')`;
  await wait(`Boolean(${add})`, "Build did not offer the ready change");
  // A reconnect while Add is focused keeps the person's place, and no
  // press reaches the server until a fresh read restores the workspace.
  const additions = () => tab.requests.filter(({ method, url }) =>
    method === "POST" && new URL(url).pathname === "/build/target").length;
  const additionsBefore = additions();
  await evaluate(tab, `window.highbayAddOpener = (${add}), window.highbayAddOpener.focus(), true`);
  await beginBuildReconnect();
  const reconnectGeometry = await evaluate(tab, `(() => {
    const top = document.querySelector(".workspace-top")?.getBoundingClientRect();
    const bar = document.querySelector(".workspace-bar")?.getBoundingClientRect();
    const banners = Array.from(document.querySelectorAll('.recovery-banner')).filter((el) => el.textContent.includes('Reconnecting to Highbay'));
    const bannerEl = banners[0] ?? null;
    const bannerStyle = bannerEl ? getComputedStyle(bannerEl) : null;
    const banner = bannerEl?.getBoundingClientRect();
    const pane = document.querySelector(".dp")?.getBoundingClientRect();
    const btn = (${add})?.getBoundingClientRect();
    const hit = btn ? document.elementFromPoint(btn.left + btn.width / 2, btn.top + btn.height / 2) : null;
    return {
      topY: top ? Math.round(top.top) : null,
      topBottom: top ? Math.round(top.bottom) : null,
      barBottom: bar ? Math.round(bar.bottom) : null,
      bannerCount: banners.length,
      bannerVisible: Boolean(banner && bannerStyle && bannerStyle.display !== "none" && bannerStyle.visibility !== "hidden" && banner.height > 0),
      bannerTop: banner ? Math.round(banner.top) : null,
      bannerHeight: banner ? Math.round(banner.height) : null,
      paneTop: pane ? Math.round(pane.top) : null,
      btnTop: btn ? Math.round(btn.top) : null,
      btnHit: hit === (${add}) || Boolean(hit?.closest("button") === (${add})),
    };
  })()`);
  if (reconnectGeometry.topY !== 0 || reconnectGeometry.bannerCount !== 1 || !reconnectGeometry.bannerVisible ||
      reconnectGeometry.bannerTop === null ||
      reconnectGeometry.bannerTop < reconnectGeometry.barBottom - 1 ||
      reconnectGeometry.bannerHeight > 60 ||
      reconnectGeometry.paneTop < reconnectGeometry.topBottom - 1 ||
      reconnectGeometry.btnTop < reconnectGeometry.topBottom - 1 || !reconnectGeometry.btnHit) {
    throw new Error("Reconnect banner overlapped the files pane or hid the focused action: " + JSON.stringify(reconnectGeometry));
  }
  await wait(`(() => {
    const button = (${add});
    return button === window.highbayAddOpener && document.activeElement === button && !button.disabled &&
      button.getAttribute('aria-disabled') === 'true' && button.matches(':focus-visible');
  })()`, "Add to this build now lost focus during reconnect");
  await pressEnter(tab);
  await tapKey(" ", 32, "Space");
  await evaluate(tab, `(${add}).click(), true`);
  if (additions() !== additionsBefore || !await evaluate(tab, `document.activeElement === window.highbayAddOpener`)) {
    throw new Error("Add to this build now acted or lost focus before the overview returned");
  }
  await finishBuildReconnect();
  const recoveredTopbar = await evaluate(tab, `(() => ({
    topbar: Math.round(Number.parseFloat(getComputedStyle(document.documentElement).getPropertyValue("--topbar-h")) || 0),
    bar: Math.round(document.querySelector(".workspace-bar")?.offsetHeight || 0),
    paneTop: Math.round(document.querySelector(".dp")?.getBoundingClientRect().top || 0),
  }))()`);
  if (Math.abs(recoveredTopbar.topbar - recoveredTopbar.bar) > 1 || recoveredTopbar.paneTop < recoveredTopbar.bar - 1) {
    throw new Error("Clearing reconnect did not restore --topbar-h and files pane top: " + JSON.stringify(recoveredTopbar));
  }
  await wait(`document.activeElement === window.highbayAddOpener && !window.highbayAddOpener.hasAttribute('aria-disabled')`,
    "The fresh overview did not restore Add to this build now in place");
  await pressEnter(tab);
  await wait(`location.search === '?view=build' && ${included("Hold refunds for returns")}`,
    "Add did not move the page to the Build address with both changes");
  if (additions() !== additionsBefore + 1) throw new Error("Add to this build now did not send exactly one addition");
  await wait(`Boolean(document.querySelector('.dp')) && ${earlierFiles} && ${shipmentsSelected}`,
    "Adding a change closed the service's files or its selected row");

  // Setting the added change aside makes the first change the design source
  // again. The files and the selected row still stay.
  const actions = `document.querySelector('[aria-label="Actions for Hold refunds for returns"]')`;
  const dialogOpen = `Boolean(document.querySelector('#build-set-aside[open]'))`;
  const confirmSetAside = `Array.from(document.querySelectorAll('#build-set-aside[open] button')).find(button => button.textContent.trim() === 'Set aside')`;
  // Returning to the tab starts the fresh read without waiting for the
  // background retry. Use this only after checking focus while offline.
  const returnToBuildTab = async () => {
    const other = await openTab(dt);
    try {
      await wait("document.visibilityState === 'hidden'", "The Build tab did not become hidden");
    } finally {
      await closeTab(dt, tab, other);
    }
  };
  const retryableConfirmation = async (confirm, operation) => {
    const path = operation.slice("POST ".length);
    const submissions = () => tab.requests.filter(({ method, url }) =>
      method === "POST" && new URL(url).pathname === path).length;
    const before = submissions();
    await evaluate(tab, `window.highbayBuildConfirm = (${confirm}), window.highbayBuildConfirm.focus(), true`);
    await beginBuildReconnect();
    await wait(`(() => {
      const button = (${confirm});
      return button && button === window.highbayBuildConfirm && document.activeElement === button &&
        !button.disabled && button.getAttribute('aria-disabled') === 'true' && button.matches(':focus-visible');
    })()`, operation + " confirmation lost focus during reconnect");
    await pressEnter(tab);
    await tapKey(" ", 32, "Space");
    await evaluate(tab, `(${confirm}).click(), true`);
    if (!await evaluate(tab, `document.activeElement === (${confirm})`) || submissions() !== before) {
      throw new Error(operation + " confirmation acted before the overview returned");
    }
  };
  const openSetAside = async () => {
    await evaluate(tab, `(${actions}).focus()`);
    await tapKey("ArrowDown", 40);
    await wait(`document.activeElement?.getAttribute('role') === 'menuitem' && document.activeElement.textContent.trim() === 'Set aside'`,
      "The added change's actions did not offer Set aside");
    await pressEnter(tab);
    await wait(`Boolean(${confirmSetAside}) && !document.querySelector('#build-set-aside').inert`, "Set aside did not ask to confirm");
  };
  // verifySetAsideFocus checks where focus went once a Set aside removed its
  // request's row, and where the next Tab lands: target is the element that
  // takes focus, named for the failure, and next is the accessible name of
  // the control Tab reaches from there.
  const verifySetAsideFocus = async (result, target, targetName, next) => {
    const named = `(document.activeElement?.getAttribute('aria-label') ?? document.activeElement?.textContent.trim())`;
    await wait(`document.activeElement === (${target})`, `${result} Set aside did not move focus to ${targetName}`);
    await tapKey("Tab", 9);
    await wait(`${named} === ${JSON.stringify(next)}`, `Tab after ${result} Set aside did not reach ${next}`);
  };
  const buildHeading = `document.querySelector('main h1')`;
  await openSetAside();
  await tapKey("Escape", 27);
  await wait(`!(${dialogOpen}) && document.activeElement === (${actions}) && ${shipmentsSelected} && ${earlierFiles}`,
    "Canceling Set aside lost focus on the original action or changed the earlier files");

  await openSetAside();
  await retryableConfirmation(confirmSetAside, "POST /build/set-aside");
  const modalBannerHidden = await evaluate(tab, `(() => {
    const status = document.querySelector('#build-set-aside[open] .highbay-modal-status');
    const banner = document.querySelector('.workspace-top > .recovery-banner[data-tone="reconnecting"]');
    return {
      statusText: status?.textContent?.trim() ?? "",
      bannerVisibility: banner ? getComputedStyle(banner).visibility : "",
      bannerHeight: banner ? Math.round(banner.getBoundingClientRect().height) : 0,
      topbar: Math.round(Number.parseFloat(getComputedStyle(document.documentElement).getPropertyValue("--topbar-h")) || 0),
    };
  })()`);
  if (!modalBannerHidden.statusText.includes("Reconnecting to Highbay") ||
      modalBannerHidden.bannerVisibility !== "hidden" || modalBannerHidden.bannerHeight <= 0) {
    throw new Error("Open modal with reconnect status did not hide background banner while keeping its height: " + JSON.stringify(modalBannerHidden));
  }
  await tapKey("Escape", 27);
  const requestStillShown = `Array.from(document.querySelectorAll('main li a'))
    .some(link => link.textContent.trim() === 'Hold refunds for returns')`;
  await wait(`!(${dialogOpen}) && ${requestStillShown} && ${shipmentsSelected} && ${earlierFiles}`,
    "Escape during reconnect did not dismiss Set aside and preserve the request and earlier files");
  const afterModalBanner = await evaluate(tab, `(() => {
    const banner = document.querySelector('.workspace-top > .recovery-banner[data-tone="reconnecting"]');
    return {
      bannerVisibility: banner ? getComputedStyle(banner).visibility : "",
      topbar: Math.round(Number.parseFloat(getComputedStyle(document.documentElement).getPropertyValue("--topbar-h")) || 0),
    };
  })()`);
  if (afterModalBanner.bannerVisibility !== "visible" || Math.abs(afterModalBanner.topbar - modalBannerHidden.topbar) > 1) {
    throw new Error("Closing modal did not restore background reconnect banner with stable --topbar-h: " +
      JSON.stringify({ before: modalBannerHidden, after: afterModalBanner }));
  }
  // The request's actions stay through a reconnect, so focus returns to
  // them as it does when the page is current.
  await wait(`document.activeElement === (${actions})`,
    "Escape during reconnect did not return focus to the request's actions");
  await returnToBuildTab();
  await finishBuildReconnect();
  await wait(included("Hold refunds for returns"), "The fresh overview did not restore the request actions");

  const setAsideOpen = `document.querySelector('#build-set-aside[open]')`;
  const dialogButtons = `Array.from((${setAsideOpen})?.querySelectorAll('button') ?? [], (button) => button.textContent.trim()).join('|')`;
  const dialogAlert = `((${setAsideOpen})?.querySelector('[role="alert"]')?.textContent ?? '')`;
  const dialogChanged = `Boolean((${setAsideOpen})?.textContent.includes('This option is no longer available. Close this dialog and review the request again.'))`;
  const dialogHeading = `((${setAsideOpen})?.querySelector('h2')?.textContent ?? '')`;
  const setAsidePosts = () => tab.requests.filter(({ method, url }) =>
    method === "POST" && new URL(url).pathname === "/build/set-aside").length;
  const fixtureControl = async (action, body, what) => {
    const response = await fetch(input.origin + "/__test/" + action, {
      method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body),
    });
    if (!response.ok) throw new Error("Could not " + what);
  };
  // The page names Work as it shows it: Work once the project has a current
  // design, otherwise the project's name.
  const home = await evaluate(tab, `document.querySelector('nav[aria-label="Project views"]') ? 'Work' :
    document.querySelector('.workspace-project-name').textContent.trim()`);
  const devtools = (method, params = {}) => tab.dt.send(method, params, tab.sessionId);

  // Closing a pending Set aside hands its outcome to the page. On a phone the
  // service's files cover the stage. When the reply is then lost, the notice
  // reports over them, names the request and where to check, and keeps its
  // link and Dismiss reachable, while the files, the address and focus stay
  // as the person left them. Dismiss removes it at once.
  {
    const postsBefore = setAsidePosts();
    await devtools("Fetch.enable", { patterns: [{ urlPattern: input.origin + "/build/set-aside", requestStage: "Request" }] });
    try {
      const paused = tab.dt.waitForEvent((event) => event.sessionId === tab.sessionId && event.method === "Fetch.requestPaused",
        "The page did not send Set aside");
      await openSetAside();
      await evaluate(tab, `(${confirmSetAside}).focus(), true`);
      await pressEnter(tab);
      const { params } = await paused;
      await tapKey("Escape", 27);
      await wait(`!(${dialogOpen})`, "Escape did not close the pending Set aside");
      await setViewport(tab, 390, 844, true);
      await wait(`(() => {
        const pane = document.querySelector('.dp')?.getBoundingClientRect();
        return pane !== undefined && pane.left <= 1 && pane.right >= innerWidth - 1 && ${earlierFiles};
      })()`, "The service's files did not cover the stage on a phone");
      await evaluate(tab, `window.highbayNoticeFocus = document.activeElement, window.highbayNoticeSearch = location.search, true`);
      await devtools("Fetch.failRequest", { requestId: params.requestId, errorReason: "ConnectionReset" });
    } finally {
      await devtools("Fetch.disable");
    }
    const lost = "Highbay couldn’t confirm whether “Hold refunds for returns” was set aside. It’s now in the build.";
    const notice = `document.querySelector('.set-aside-notice[role="alert"]')`;
    await wait(`(() => {
      const notice = ${notice};
      if (!notice || notice.querySelector('p')?.textContent !== ${JSON.stringify(lost)}) return false;
      const box = notice.getBoundingClientRect();
      const link = notice.querySelector('a');
      const dismiss = Array.from(notice.querySelectorAll('button')).find((button) => button.textContent.trim() === 'Dismiss');
      const reachable = [link, dismiss].every((control) => {
        const r = control?.getBoundingClientRect();
        return r !== undefined && r.height >= 44 &&
          control.contains(document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2));
      });
      return box.left >= 0 && box.right <= innerWidth && box.top >= 0 && box.bottom <= innerHeight && reachable &&
        link.textContent.trim() === ${JSON.stringify("Open " + home)} &&
        document.querySelectorAll('.set-aside-notice').length === 1 &&
        document.activeElement === window.highbayNoticeFocus && location.search === window.highbayNoticeSearch &&
        ${earlierFiles} && ${included("Hold refunds for returns")};
    })()`, "A lost reply after Close did not report over the phone's files, reachable, with the files, address and focus kept");
    if (setAsidePosts() !== postsBefore + 1) throw new Error("A closed Set aside was sent again");
    await evaluate(tab, `Array.from((${notice}).querySelectorAll('button'))
      .find((button) => button.textContent.trim() === 'Dismiss').click(), true`);
    if (!await evaluate(tab, `document.querySelector('.set-aside-notice') === null`)) {
      throw new Error("Dismiss did not remove the notice at once");
    }
    await setViewport(tab, 1440, 900);
    await wait(`${shipmentsSelected} && ${earlierFiles} && ${included("Hold refunds for returns")}`,
      "Returning to the desktop width lost the files, the selected row or the request");
  }

  // A refusal stays in the confirmation with the server's reason. The read
  // after it still shows the same request in the same build, so Set aside
  // stays offered for an explicit second press.
  const refusedMessage = "Review the current Build before setting this request aside.";
  await fixtureControl("reply", {
    key: "POST /build/set-aside", status: 409, body: { name: "target_changed", message: refusedMessage },
  }, "queue the fixture's Set aside refusal");
  await evaluate(tab, `window.highbaySetAsideOpener = (${actions}), true`);
  await openSetAside();
  await evaluate(tab, `(${confirmSetAside}).focus(), true`);
  await pressEnter(tab);
  await wait(`${dialogAlert} === ${JSON.stringify(refusedMessage)} && ${dialogButtons} === 'Close|Keep in build|Set aside' &&
    document.activeElement === (${confirmSetAside}) && ${included("Hold refunds for returns")} && ${shipmentsSelected} && ${earlierFiles}`,
    "A refused Set aside did not keep the confirmation open with the refusal, the request and the earlier files");

  // Another person moves the build to its next target before the second
  // press, and the page has not read it yet. The server refuses, and the read
  // after the refusal shows the request changed: only Close is left, and it
  // takes Set aside's focus. The read replaced the request's actions, so
  // closing takes focus to the Build heading.
  await fixtureControl("act", { key: "next-target" }, "give the fixture's build its next target");
  await pressEnter(tab);
  await wait(`${dialogButtons} === 'Close' && document.activeElement?.id === 'build-set-aside-close' && ${dialogChanged} &&
    ${dialogHeading} === 'Request not set aside' && ![${JSON.stringify(refusedMessage)}, ''].includes(${dialogAlert}) &&
    ${included("Hold refunds for returns")}`,
    "A Set aside refused after another change did not leave only Close, focused, with the refusal");
  await tapKey("Escape", 27);
  await wait(`!(${dialogOpen}) && document.activeElement === document.querySelector("main h1")
    && (!window.highbaySetAsideOpener.isConnected || window.highbaySetAsideOpener.disabled)
    && ${shipmentsSelected} && ${earlierFiles}`,
  "Closing a changed request's confirmation did not take focus to the Build heading in place of its replaced actions");

  // A lost reply: the press reaches no server, as when the connection drops.
  // While it is outstanding, the confirmation stays open and busy, keeps
  // focus on Set aside and ignores more presses.
  await openSetAside();
  const postsBefore = setAsidePosts();
  let late;
  await devtools("Fetch.enable", { patterns: [{ urlPattern: input.origin + "/build/set-aside", requestStage: "Request" }] });
  try {
    const paused = tab.dt.waitForEvent((event) => event.sessionId === tab.sessionId && event.method === "Fetch.requestPaused",
      "The page did not send Set aside");
    await evaluate(tab, `window.highbaySetAsidePress = (${confirmSetAside}), window.highbaySetAsidePress.focus(), true`);
    await pressEnter(tab);
    const { params } = await paused;
    await wait(`(() => {
      const button = window.highbaySetAsidePress;
      return document.activeElement === button && button.getAttribute('aria-busy') === 'true' &&
        button.textContent.trim() === 'Setting aside…' && ${dialogButtons} === 'Close|Setting aside…';
    })()`, "A pending Set aside did not stay busy and focused with only the dialog's Close beside it");
    await pressEnter(tab);
    await tapKey(" ", 32, "Space");
    // The late copy goes from the page, after interception stops, so it
    // carries the page's session as the original would have.
    late = () => evaluate(tab, `fetch(${JSON.stringify(params.request.url)}, {
      method: "POST", credentials: "same-origin", headers: ${JSON.stringify(params.request.headers)},
      body: ${JSON.stringify(params.request.postData)},
    }).then((response) => response.status)`);
    await devtools("Fetch.failRequest", { requestId: params.requestId, errorReason: "ConnectionReset" });
  } finally {
    await devtools("Fetch.disable");
  }
  // The read after the lost reply still shows the request in the build, but
  // the request may still arrive, so the confirmation claims nothing, says
  // where to check and leaves only Close, which takes Set aside's focus.
  const unconfirmed = "The change may still go through. Before trying again, check in " + home +
    " whether this request is still in the build.";
  await wait(`${dialogAlert} === ${JSON.stringify(unconfirmed)} && ${dialogButtons} === 'Close' && ${dialogHeading} === 'No confirmation received' &&
    !${dialogChanged} && document.activeElement?.id === 'build-set-aside-close' && location.search === '?view=build' &&
    ${included("Hold refunds for returns")}`,
    "A lost Set aside reply did not leave only Close, focused, with the uncertain notice and where to check");
  if (setAsidePosts() !== postsBefore + 1) throw new Error("A pending or lost Set aside was sent again without a press");
  // The request arrives after that read. The next read lists the exact
  // request under Set aside, which confirms the press: the confirmation
  // closes, a notice says the request was set aside, and the page stays on
  // Build.
  const landed = await late();
  if (landed !== 200) throw new Error("The late Set aside did not reach the fixture: " + landed);
  await fixtureControl("reply", { key: "GET /change-updates", status: 200, body: { version: "set-aside-landed" } },
    "publish the late Set aside");
  await wait(`!(${dialogOpen}) && !(${included("Hold refunds for returns")}) && location.search === '?view=build' &&
    document.querySelector('.set-aside-notice[role="status"] p')?.textContent === '“Hold refunds for returns” was set aside from the build.'`,
    "A Set aside a later read confirmed did not close its confirmation with a notice and stay on Build");
  await wait(`Boolean(document.querySelector('.dp')) && ${earlierFiles} && ${shipmentsSelected} &&
    document.querySelector('[aria-label="Pause build"]:not(:disabled)') !== null`,
    "Setting the added change aside closed the service's files or its selected row");
  // The request's row left while its confirmation was open, so closing it
  // hands focus to the request now in that place, the build's remaining one,
  // and Tab goes on to that card's agreed design.
  await verifySetAsideFocus("a late",
    `document.querySelector('section[aria-label="In this build"] [data-request-row] a')`,
    "the build's remaining request", "Read design doc");

  // A person who moves on while a Set aside is pending keeps that place. With
  // the change added again, the person closes its pending confirmation and
  // moves to the service's row; when the press then lands, the build's next
  // target mounts the rows again, and focus returns to that row rather than
  // to the request in the removed one's place.
  await fixtureControl("act", { key: "offer-addition" }, "offer the change that was set aside again");
  await fixtureControl("reply", { key: "GET /change-updates", status: 200, body: { version: "addition-offered-again" } },
    "publish the change offered again");
  await wait(`(${add})?.checkVisibility({ visibilityProperty: true }) === true && !(${add}).hasAttribute('aria-disabled')`,
    "Build did not offer the change that was set aside again");
  await evaluate(tab, `(${add}).focus(), true`);
  await pressEnter(tab);
  await wait(`(${actions})?.checkVisibility({ visibilityProperty: true }) === true`,
    "Adding the change again did not list it in the build with its actions");
  {
    await devtools("Fetch.enable", { patterns: [{ urlPattern: input.origin + "/build/set-aside", requestStage: "Request" }] });
    try {
      const paused = tab.dt.waitForEvent((event) => event.sessionId === tab.sessionId && event.method === "Fetch.requestPaused",
        "The page did not send Set aside");
      await openSetAside();
      await evaluate(tab, `(${confirmSetAside}).focus(), true`);
      await pressEnter(tab);
      const { params } = await paused;
      await tapKey("Escape", 27);
      await wait(`!(${dialogOpen})`, "Escape did not close the pending Set aside");
      await evaluate(tab, `(${service}).focus(), true`);
      await devtools("Fetch.continueRequest", { requestId: params.requestId });
    } finally {
      await devtools("Fetch.disable");
    }
    await wait(`!(${included("Hold refunds for returns")}) && document.querySelector('.set-aside-notice[role="status"]') !== null`,
      "A Set aside that landed after Close did not leave the build and say so");
    await wait(`document.activeElement === (${service})`,
      "A Set aside that landed after the person moved to the service's row took focus from that row");
    await evaluate(tab, `Array.from(document.querySelectorAll('.set-aside-notice button'))
      .find((button) => button.textContent.trim() === 'Dismiss').click(), true`);
  }

  const waitingActions = `document.querySelector('[aria-label="Actions for waiting request Hold refunds for returns"]')`;

  // Setting aside the only waiting request empties Waiting, so no request
  // takes its place: the Build heading takes focus, and Tab reaches the next
  // Build action, Pause build.
  await fixtureControl("act", { key: "offer-addition" }, "resume the change that was set aside");
  await fixtureControl("reply", { key: "GET /change-updates", status: 200, body: { version: "addition-resumed" } },
    "publish the resumed change");
  // The arriving row fades in, and its actions take focus once shown.
  await wait(`(${waitingActions})?.checkVisibility({ visibilityProperty: true }) === true`,
    "Build did not show the resumed change under Waiting requests");
  await evaluate(tab, `(${waitingActions}).focus()`);
  await tapKey("ArrowDown", 40);
  await wait(`document.activeElement?.getAttribute('role') === 'menuitem' && document.activeElement.textContent.trim() === 'Set aside'`,
    "The waiting change's actions did not offer Set aside");
  await pressEnter(tab);
  await wait(`Boolean(${confirmSetAside}) && !document.querySelector('#build-set-aside').inert`, "Set aside did not ask to confirm");
  await evaluate(tab, `(${confirmSetAside}).focus(), true`);
  await pressEnter(tab);
  await wait(`!(${dialogOpen}) && !document.querySelector('section[aria-label="Waiting requests"]') && ${earlierFiles}`,
    "Setting aside the only waiting request did not close its confirmation and empty Waiting");
  await verifySetAsideFocus("the last waiting request's", buildHeading, "the Build heading", "Pause build");

  // Pending secondary Pause must keep full opacity over its opaque muted fill
  // so its keyboard focus ring stays at full contrast while unavailable.
  const pauseControl = `document.querySelector('main .build-stage-actions button[aria-label="Pause build"]')`;
  const confirmPause = `Array.from(document.querySelectorAll('#pause-build[open] button')).find(button => button.textContent.trim() === 'Pause build')`;
  const openPause = async () => {
    await pressEnter(tab);
    await wait(`Boolean(${confirmPause}) && !document.querySelector('#pause-build').inert`, "Pause did not ask to confirm");
    await evaluate(tab, `(${confirmPause}).focus(), true`);
  };
  const pauseIdleBg = await evaluate(tab, `getComputedStyle(${pauseControl}).backgroundColor`);
  await evaluate(tab, `window.highbayPauseOpener = (${pauseControl}), true`);
  await openPause();
  await retryableConfirmation(confirmPause, input.working_copy_pause);
  await returnToBuildTab();
  await finishBuildReconnect();
  await wait(`document.activeElement === window.highbayBuildConfirm && document.activeElement === (${confirmPause}) &&
    !document.activeElement.hasAttribute('aria-disabled')`, "The fresh overview lost the focused Pause confirmation");
  await gateRequest(input.working_copy_pause, "hold");
  await pressEnter(tab);
  await gateRequest(input.working_copy_pause, "wait-held");
  await wait(`(() => {
    const button = ${pauseControl};
    if (!button || document.querySelector('#pause-build[open]')) return false;
    return document.activeElement === button &&
      button.getAttribute('data-variant') === 'secondary' &&
      button.getAttribute('aria-busy') === 'true' &&
      button.getAttribute('aria-disabled') === 'true' &&
      button.matches(':focus-visible');
  })()`, "Pending secondary Pause did not keep keyboard focus");
  const pendingPauseStyle = await evaluate(tab, `(() => {
    const style = getComputedStyle(${pauseControl});
    return { opacity: style.opacity, backgroundColor: style.backgroundColor, cursor: style.cursor };
  })()`);
  if (pendingPauseStyle.opacity !== "1" || pendingPauseStyle.backgroundColor === pauseIdleBg ||
      pendingPauseStyle.cursor !== "not-allowed") {
    throw new Error("Pending secondary Pause faded or kept its idle fill: " + JSON.stringify({
      idleBackground: pauseIdleBg, pendingPauseStyle,
    }));
  }
  // Deliver the refusal after the feed fails and before the fresh read is
  // released. The button becomes idle while actions still await reconnect.
  await beginBuildReconnect();
  await gateRequest(input.working_copy_pause, "reply", unavailable);
  await gateRequest(input.working_copy_pause, "release");
  const sameFocusedPause = `(${pauseControl}) === window.highbayPauseOpener && document.activeElement === (${pauseControl})`;
  await wait(`${reconnecting} && ${sameFocusedPause} && !(${pauseControl}).disabled &&
    (${pauseControl}).getAttribute('aria-disabled') === 'true' && !(${pauseControl}).hasAttribute('aria-busy') &&
    (${pauseControl}).matches(':focus-visible')`, "A refused Pause lost keyboard focus while still reconnecting");
  await pressEnter(tab);
  await tapKey(" ", 32, "Space");
  await evaluate(tab, `(${pauseControl}).click(), true`);
  if (await evaluate(tab, `Boolean(${confirmPause})`)) throw new Error("Pause reopened its confirmation while reconnecting");
  await finishBuildReconnect();
  await wait(`!(${reconnecting}) && ${sameFocusedPause} && !(${pauseControl}).hasAttribute('aria-disabled')`,
    "The fresh overview did not restore the focused Pause");
  await openPause();
  await pressEnter(tab);
  await wait(`window.highbayPauseOpener.textContent.trim() === 'Resume build' &&
    document.activeElement === window.highbayPauseOpener && !window.highbayPauseOpener.hasAttribute('aria-busy')`,
    "Retrying Pause did not settle to a focused Resume build");

  // A new numbered build replaces this one while focus is in the files. The
  // files belong to the earlier build and close; the new build's heading
  // takes focus. The set-aside dialog returns focus after it closes, so the
  // files take focus once that has settled.
  await wait(`document.activeElement === (${nextSource}) || ((${nextSource}).focus(), false)`,
    "Focus did not move into the service's files");
  const rebuilt = await fetch(input.origin + "/__test/act", {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ key: "new-build" }),
  });
  if (!rebuilt.ok) throw new Error("Could not start the fixture's new build");
  const published = await fetch(input.origin + "/__test/reply", {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({
      key: "GET /change-updates", status: 200, body: { version: "new-build" },
    }),
  });
  if (!published.ok) throw new Error("Could not publish the fixture's new build");
  await wait(`!document.querySelector('.dp') && document.activeElement === document.querySelector('main h1')`,
    "A new build kept the earlier build's files or did not give its heading focus");

  // On a narrow phone (320x844, 390x844) from fresh load and after reload,
  // setting aside a waiting request while the follow-up overview fails keeps
  // the sticky Reconnecting banner, Set aside card, focused trigger, and
  // Agents toggle unobstructed. Reuses the existing tab and overview gates.
  for (const phase of ["fresh", "reload"]) {
    await fixtureControl("act", { key: "offer-addition" }, `offer waiting change for ${phase}`);
    await setViewport(tab, 320, 844, true);
    if (phase === "fresh") await navigate(tab, input.origin + "/views?view=build");
    else await tab.dt.send("Page.reload", { ignoreCache: true }, tab.sessionId);
    await wait(`(${waitingActions})?.checkVisibility({ visibilityProperty: true }) === true`,
      `Phone ${phase} load did not show the waiting request's Actions trigger`);
    await evaluate(tab, `(${waitingActions}).focus(), true`);
    await tapKey("ArrowDown", 40);
    await wait(`document.activeElement?.getAttribute('role') === 'menuitem' && document.activeElement.textContent.trim() === 'Set aside'`,
      `Phone ${phase} menu did not offer Set aside`);
    await pressEnter(tab);
    await wait(`Boolean(${confirmSetAside}) && !document.querySelector('#build-set-aside').inert`,
      `Phone ${phase} Set aside did not open confirmation`);
    const setAsideKey = "POST /build/set-aside";
    await gateRequest(setAsideKey, "hold");
    try {
      await evaluate(tab, `(${confirmSetAside}).focus(), true`);
      await pressEnter(tab);
      await gateRequest(setAsideKey, "wait-held");
      await gateRequest(overview, "reply", unavailable);
      await gateRequest("GET /change-updates", "reply", unavailable);
      await gateRequest(setAsideKey, "release");
      await wait(`!(${dialogOpen}) && Boolean(document.querySelector('.recovery-banner[data-tone="reconnecting"]')) &&
        Boolean(document.querySelector('.set-aside-notice')?.textContent.includes('The page hasn’t caught up yet.'))`,
        `Phone ${phase} held read did not show both Reconnecting banner and persistent Set aside card`);
      await gateRequest(overview, "hold");
      for (const [vpLabel, width, height] of [["320x844", 320, 844], ["390x844", 390, 844]]) {
        await setViewport(tab, width, height, true);
        const geom = await evaluate(tab, `(() => {
          const hit = (el, r) => Boolean(el && r && r.width > 0 && r.height > 0 &&
            el.contains(document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2)));
          const bar = document.querySelector(".workspace-bar")?.getBoundingClientRect();
          const bannerEl = document.querySelector('.recovery-banner[data-tone="reconnecting"]');
          const banner = bannerEl?.getBoundingClientRect();
          const cardEl = document.querySelector(".set-aside-notice");
          const card = cardEl?.getBoundingClientRect();
          const agentsEl = document.getElementById("highbay-agents-toggle");
          const agents = agentsEl?.getBoundingClientRect();
          const active = document.activeElement instanceof HTMLElement ? document.activeElement : null;
          const focus = active?.getBoundingClientRect();
          const controls = Array.from(cardEl?.querySelectorAll("a, button") ?? []).map((el) => {
            const r = el.getBoundingClientRect();
            return { inView: r.top >= 0 && r.bottom <= innerHeight && r.left >= 0 && r.right <= innerWidth, onTop: hit(el, r) };
          });
          return {
            innerHeight, innerWidth, barBottom: bar ? Math.round(bar.bottom) : null,
            banner: banner ? { top: Math.round(banner.top), bottom: Math.round(banner.bottom), onTop: hit(bannerEl, banner) } : null,
            card: card ? { top: Math.round(card.top), bottom: Math.round(card.bottom), left: Math.round(card.left), right: Math.round(card.right) } : null,
            agents: agents ? { top: Math.round(agents.top), onTop: hit(agentsEl, agents) } : null,
            focus: focus ? { top: Math.round(focus.top), bottom: Math.round(focus.bottom), inView: focus.top >= 0 && focus.bottom <= innerHeight, onTop: hit(active, focus) } : null,
            controls,
          };
        })()`);
        if (!geom.banner || geom.banner.top < 0 || geom.banner.top < geom.barBottom - 1 || geom.banner.bottom > geom.innerHeight || !geom.banner.onTop ||
            !geom.card || geom.card.top < geom.banner.bottom - 1 || geom.card.left < 0 || geom.card.right > geom.innerWidth ||
            !geom.agents || geom.card.bottom > geom.agents.top + 1 || !geom.agents.onTop ||
            !geom.focus || !geom.focus.inView || !geom.focus.onTop ||
            geom.focus.top < geom.banner.bottom - 1 || geom.focus.bottom > geom.card.top + 1 ||
            geom.controls.length < 2 || !geom.controls.every((c) => c.inView && c.onTop)) {
          throw new Error(`Phone ${phase} held-read geometry failed at ${vpLabel}: ` + JSON.stringify(geom));
        }
      }
    } finally {
      await gateRequest(setAsideKey, "release");
      await gateRequest(overview, "release");
    }
    await returnToBuildTab();
    await wait(`!document.querySelector('.recovery-banner[data-tone="reconnecting"]') &&
      !document.querySelector('.set-aside-notice')?.textContent.includes('The page hasn’t caught up yet.')`,
      `Phone ${phase} held read did not recover once overview resumed`);
    await evaluate(tab, `Array.from(document.querySelectorAll('.set-aside-notice button'))
      .find((button) => button.textContent.trim() === 'Dismiss')?.click(), true`);
    await wait(`document.querySelector('.set-aside-notice') === null`, `Phone ${phase} Dismiss did not remove Set aside notice`);
  }
  await dt.send("Target.closeTarget", { targetId: tab.targetId });
}

// runLegacyCopyUpdateScenario reviews an older hold with deliberate
// restoration readiness while missing, then releases it after the original
// returns — confirming earlier stopped-attempt preservation when present and
// settling only the exact pending report.
async function runLegacyCopyUpdateScenario(dt, input) {
  const tab = await openTab(dt);
  await setViewport(tab, 1440, 900);
  const project = input.origin + "/views";
  await navigate(tab, project + "#link=" + input.link);
  const button = (name, scope) => `Array.from(document.querySelectorAll(${JSON.stringify(scope + " button")}))
    .find(button => button.textContent.trim() === ${JSON.stringify(name)})`;
  const paneButton = (name) => `Array.from(document.querySelectorAll(".dp button"))
    .find(button => !button.closest("dialog") && button.textContent.trim() === ${JSON.stringify(name)})`;
  const review = button("Review working copy", "main");
  const again = paneButton("Check again");
  const release = paneButton("Release working copy");
  const recreateBranch = paneButton("Recreate copy");
  const retry = paneButton("Create new copy");
  const copyDestination = paneButton("Copy destination path");
  const copyPrevious = paneButton("Copy stopped attempt path");
  const confirmDialogSelector = "dialog[id^=copy-resolve-confirm-][open]";
  const confirmDialog = `document.querySelector(${JSON.stringify(confirmDialogSelector)})`;
  const cancelConfirm = button("Cancel", confirmDialogSelector);
  const submitConfirm = button("Release working copy", confirmDialogSelector);
  const openFile = `document.querySelector(${JSON.stringify('.dp button[aria-label="Open ' + input.affected + '"]')})`;
  const back = 'document.querySelector(\'.dp button[aria-label="Back to the working copy review"]\')';
  const wait = async (condition, message) => {
    if ((await until(tab, condition)).timed_out) throw new Error(message + ": " + await evaluate(tab, "document.body.innerText"));
  };
  const activate = async (node) => {
    await evaluate(tab, `(${node}).focus()`);
    await pressEnter(tab);
  };
  const viewports = BRIEF_VIEWPORTS.filter(([width]) => [1920, 1440, 1280, 390].includes(width));
  const capture = async (name, node) => {
    await captureBriefScreens(tab, input.capture_directory, name, async () => {
      await evaluate(tab, `(${node})?.scrollIntoView({ block: "nearest" }), true`);
    }, viewports);
    await setViewport(tab, 1440, 900);
  };

  await wait(`Boolean(${review})`, "Project did not show the saved working copy update after restart");
  await activate(review);
  if (input.previous_preparation) {
    await wait(`Boolean(${retry}) && Boolean(${again}) && Boolean(${openFile})
      && Boolean(${copyDestination}) && Boolean(${copyPrevious})
      && document.querySelector(".dp")?.textContent.includes(${JSON.stringify(input.previous_preparation)})
      && document.querySelector(".dp")?.textContent.includes("Staged changes in Git now")`,
    "The missing legacy copy with earlier preparation did not show retry, both copy paths, and staged section");
    await capture("legacy-copy-missing-with-preparation", retry);
    await activate(openFile);
    await wait(`document.querySelector(".dp [role='tabpanel']")?.textContent.includes("+package shipping")`,
      "The committed diff was not available while the copy was held");
    await capture("legacy-copy-committed-diff", back);
    await activate(back);
    await wait(`document.activeElement === (${openFile})`, "Back did not return focus to the changed file");
  } else {
    await wait(`Boolean(${recreateBranch}) && Boolean(${again}) && Boolean(${openFile})
      && Boolean(${copyDestination}) && !(${release})
      && document.querySelector(".dp")?.textContent.includes("Staged changes in Git now")`,
    "The missing legacy copy did not offer deliberate restoration from current staging");
    await capture("legacy-copy-missing-without-preparation", recreateBranch);
  }

  const moved = await fetch(input.origin + "/__test/act", {
    method: "POST", headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ key: "return-legacy-copy-folder" }),
  });
  assert.equal(moved.status, 204);
  const copyReviewReads = ({ method, url }) => method === "GET" && /\/working-copy-updates\/[^/?]+(?:\?|$)/.test(url);
  const newReads = tab.requests.filter(copyReviewReads).length + 1;
  await activate(again);
  assert.ok(await settle(tab, copyReviewReads, newReads), "Check again did not read the returned copy");
  await wait(`Boolean(${release}) &&
    document.getElementById((${release}).getAttribute("aria-describedby"))?.textContent.includes("reopens the Tester’s work for a new report")`,
  "Release did not show the required report warning");
  if (input.previous_preparation) {
    await wait(`Boolean(${copyPrevious}) && document.querySelector(".dp")?.textContent.includes(${JSON.stringify(input.previous_preparation)})`,
      "Returned legacy copy lost the earlier stopped attempt path");
    await capture("legacy-copy-returned-with-preparation", release);
    await activate(release);
    await wait(`Boolean(${confirmDialog}) && document.activeElement === (${cancelConfirm})
      && (${confirmDialog}).textContent.includes(${JSON.stringify(input.previous_preparation)})
      && (${confirmDialog}).textContent.includes("leaves this folder untouched")
      && (${confirmDialog}).textContent.includes("Could not run")`,
    "Release with earlier preparation did not open Cancel-first informed confirmation");
    await capture("legacy-copy-confirm-release-with-preparation", cancelConfirm);
    await pressEnter(tab);
    await wait(`!(${confirmDialog}) && document.activeElement === (${release})`,
      "Cancel did not return focus to Release working copy");
    await activate(release);
    await wait(`Boolean(${submitConfirm})`, "Reopening confirmation did not show Release working copy");
    await activate(submitConfirm);
  } else {
    await capture("legacy-copy-release-requires-report", release);
    await activate(release);
  }
  await wait(`!document.querySelector(".dp") && !(${review})`, "Release did not clear the review");
  await navigate(tab, project);
  await wait(`Boolean(document.querySelector('main[data-view="project"]')) && !(${review})`,
    "Reopening Project did not show the released state");
  await dt.send("Target.closeTarget", { targetId: tab.targetId });
}

// runSetupCopyRestoreScenario exercises missing setup-copy offer -> inspect
// staged file diff -> deliberate restoration -> stays held -> clean & release.
async function runSetupCopyRestoreScenario(dt, input) {
  const tab = await openTab(dt);
  await setViewport(tab, 1440, 900);
  const project = input.origin + "/views";
  await navigate(tab, project + "#link=" + input.link);
  const button = (name, scope = "main") => `Array.from(document.querySelectorAll(${JSON.stringify(scope + " button")}))
    .find(button => button.textContent.trim() === ${JSON.stringify(name)})`;
  const paneButton = (name) => `Array.from(document.querySelectorAll(".dp button"))
    .find(button => !button.closest("dialog") && button.textContent.trim() === ${JSON.stringify(name)})`;
  const review = button("Review working copy");
  const recreateStaged = paneButton("Recreate copy");
  const release = paneButton("Release working copy");
  const checkAgain = paneButton("Check again");
  const dialogSelector = "dialog[id^=copy-recreate-][open]";
  const confirmDialog = `document.querySelector(${JSON.stringify(dialogSelector)})`;
  const cancelRestore = button("Cancel", dialogSelector);
  const confirmRestore = button("Recreate copy", dialogSelector);
  const openStaged = `document.querySelector(${JSON.stringify('.dp button[aria-label="Open ' + input.staged_file + '"]')})`;
  const back = 'document.querySelector(\'.dp button[aria-label="Back to the working copy review"]\')';
  const wait = async (condition, message) => {
    if ((await until(tab, condition)).timed_out) throw new Error(message + ": " + await evaluate(tab, "document.body.innerText"));
  };
  const activate = async (node) => {
    await evaluate(tab, `(${node}).focus()`);
    await pressEnter(tab);
  };
  const viewports = BRIEF_VIEWPORTS.filter(([width]) => [1920, 1440, 1280, 390].includes(width));
  const capture = async (name, node) => {
    await captureBriefScreens(tab, input.capture_directory, name, async () => {
      await evaluate(tab, `(${node})?.scrollIntoView({ block: "nearest" }), true`);
    }, viewports);
    await setViewport(tab, 1440, 900);
  };

  await wait(`Boolean(${review})`, "Project did not show the missing setup working copy notice");
  await activate(review);
  await wait(`Boolean(${recreateStaged}) && Boolean(${openStaged})
    && document.querySelector(".dp")?.textContent.includes("Staged changes in Git now")`,
  "Setup copy review did not show staged file list and restore action");
  await capture("setup-copy-offer-staged", recreateStaged);

  await activate(openStaged);
  await wait(`document.querySelector(".dp [role='tabpanel']")?.textContent.includes("+kept staged draft")`,
    "Staged file diff could not be opened");
  await capture("setup-copy-staged-diff", back);
  await activate(back);
  await wait(`document.activeElement === (${openStaged})`, "Back did not return focus to staged file row");

  await activate(recreateStaged);
  await wait(`Boolean(${confirmDialog}) && document.activeElement === (${cancelRestore})
    && (${confirmDialog}).textContent.includes("Destination folder:")`,
  "Setup copy restoration did not open Cancel-first modal naming destination");
  // Verify on phone that the sheet sits cleanly below the wrapped header and
  // the confirmation modal's primary button fits on a single line.
  await setViewport(tab, 390, 844);
  const phoneRestoreCheck = await evaluate(tab, `(() => {
    const bar = document.querySelector(".workspace-bar")?.getBoundingClientRect();
    const dp = document.querySelector(".dp")?.getBoundingClientRect();
    const btn = (${confirmRestore})?.getBoundingClientRect();
    return { barBottom: bar?.bottom ?? 0, dpTop: dp?.top ?? 0, btnHeight: btn?.height ?? 0 };
  })()`);
  assert(phoneRestoreCheck.dpTop >= phoneRestoreCheck.barBottom - 1,
    `Phone detail sheet overlapped wrapped workspace bar: ${JSON.stringify(phoneRestoreCheck)}`);
  assert(phoneRestoreCheck.btnHeight > 0 && phoneRestoreCheck.btnHeight <= 48,
    `Phone modal primary button wrapped onto multiple lines: ${JSON.stringify(phoneRestoreCheck)}`);
  await setViewport(tab, 1440, 900);
  const desktopShrinkCheck = await evaluate(tab, `(() => {
    const bar = document.querySelector(".workspace-bar")?.getBoundingClientRect();
    const topbar = Number.parseFloat(getComputedStyle(document.documentElement).getPropertyValue("--topbar-h")) || 0;
    return { barHeight: bar?.height ?? 0, topbar };
  })()`);
  assert(desktopShrinkCheck.barHeight <= 60 && Math.abs(desktopShrinkCheck.topbar - desktopShrinkCheck.barHeight) <= 1,
    `WorkspaceBar did not shrink --topbar-h back on desktop resize: ${JSON.stringify(desktopShrinkCheck)}`);
  await capture("setup-copy-confirm-restore", cancelRestore);
  await activate(confirmRestore);
  await wait(`!(${confirmDialog}) && Boolean(${checkAgain}) && !(${recreateStaged}) && Boolean(${openStaged})`,
    "Restored staged setup copy did not stay open with Check again and inspectable staged file");
  const heldText = await evaluate(tab, '({ pane: document.querySelector(".dp")?.textContent ?? "", card: document.querySelector("section.adoption-card")?.textContent ?? "" })');
  assert(heldText.pane.includes("The folder has uncommitted changes, so build setup stays stopped."),
    `Restored setup pane did not lead with observable state: ${heldText.pane}`);
  assert(heldText.pane.includes("Review the staged changes below and check the folder for other edits")
    && heldText.pane.includes("Back up both outside this folder before restoring a clean checkout on the build branch")
    && heldText.pane.includes("Staged changes in Git now")
    && !heldText.pane.includes("clear your work")
    && !heldText.pane.includes("save or commit"),
  `Restored setup pane guidance mismatch: ${heldText.pane}`);
  assert(heldText.card.includes("Build setup needs a working copy review")
    && !heldText.card.includes("Working copy missing during build setup"),
  `Setup card title contradicted restored copy: ${heldText.card}`);
  // Close and reopen Review working copy to confirm the card title and staged
  // list remain consistent across reopen too.
  await activate('document.querySelector(".dp .dp-close")');
  await wait(`!document.querySelector(".dp") && Boolean(${review})`, "Closing held review did not return to Work");
  await activate(review);
  await wait(`Boolean(${checkAgain}) && Boolean(${openStaged})
    && document.querySelector(".dp")?.textContent.includes("Staged changes in Git now")
    && document.querySelector("section.adoption-card")?.textContent.includes("Build setup needs a working copy review")`,
  "Reopened restored setup copy did not keep truthful card title beside staged changes");
  await capture("setup-copy-held-reconciliation", checkAgain);
  await activate(openStaged);
  await wait(`document.querySelector(".dp [role='tabpanel']")?.textContent.includes("+kept staged draft")`,
    "Restored copy staged file diff could not be opened");
  await activate(back);
  await wait(`document.activeElement === (${openStaged})`,
    "Back from restored staged file did not return focus to staged row");

  const movedExternal = await fetch(input.origin + "/__test/act", {
    method: "POST", headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ key: "move-restored-to-external" }),
  });
  assert.equal(movedExternal.status, 204);
  await activate(checkAgain);
  const externalGuideLink = 'document.querySelector(\'.dp a[href="https://github.com/goadesign/highbay/blob/main/docs/REFERENCE.md#external-branch-recovery"]\')';
  await wait(`Boolean(${externalGuideLink})
    && document.querySelector(".dp")?.textContent.includes(${JSON.stringify(input.external_dir)})
    && (${externalGuideLink}).textContent.trim() === "How to free the branch"`,
  "External branch holder did not show the branch_in_use message and concise clickable Reference link");
  for (const [width, height] of viewports) {
    await setViewport(tab, width, height);
    const overflow = await evaluate(tab, `(() => {
      const pane = document.querySelector(".dp");
      const body = document.querySelector(".dp-body") ?? pane;
      const effect = document.querySelector('.dp [id^="copy-update-effect-"]');
      return {
        paneScroll: body?.scrollWidth ?? 0,
        paneClient: body?.clientWidth ?? 0,
        effectScroll: effect?.scrollWidth ?? 0,
        effectClient: effect?.clientWidth ?? 0,
      };
    })()`);
    assert(overflow.paneScroll <= overflow.paneClient + 1 && overflow.effectScroll <= overflow.effectClient + 1,
      `branch_in_use overflowed horizontally at ${width}x${height}: ${JSON.stringify(overflow)}`);
  }
  await setViewport(tab, 1440, 900);
  await capture("setup-copy-branch-in-use", externalGuideLink);

  const committed = await fetch(input.origin + "/__test/act", {
    method: "POST", headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ key: "return-and-commit-setup-copy" }),
  });
  assert.equal(committed.status, 204);
  await activate(checkAgain);
  await wait(`Boolean(${release}) && !(${externalGuideLink})`, "Check again after returning and committing did not enable Release working copy");
  await activate(release);
  await wait(`!document.querySelector(".dp") && !(${review})`, "Release did not clear the setup hold");
  await dt.send("Target.closeTarget", { targetId: tab.targetId });
}

// runServicePlacementScenario reads saved placements and opens Design checks
// for unresolved paths.
// runInterruptedCopyUpdateScenario keeps an open owner review across the
// build ending under it, recreates a deleted copy and restores its previous
// files.
async function runInterruptedCopyUpdateScenario(dt, input) {
  const tab = await openTab(dt);
  await setViewport(tab, 1440, 900);
  await navigate(tab, input.origin + "/views?change=" + encodeURIComponent(input.change) + "#link=" + input.link);
  const button = (name, scope = "main") => `Array.from(document.querySelectorAll(${JSON.stringify(scope + " button")}))
    .find(button => button.textContent.trim() === ${JSON.stringify(name)})`;
  const paneButton = (name) => `Array.from(document.querySelectorAll(".dp button"))
    .find(button => !button.closest("dialog") && button.textContent.trim() === ${JSON.stringify(name)})`;
  const review = button("Review working copy");
  const reviewInDetail = button("Review working copy", "#build-stage-detail");
  const finish = paneButton("Finish update");
  const release = paneButton("Release working copy");
  const restore = paneButton("Restore previous files");
  const recreate = paneButton("Recreate copy");
  const recreationDialog = 'document.querySelector("dialog[id^=copy-recreate-][open]")';
  const dismissRecreation = button("Cancel", "dialog[id^=copy-recreate-][open]");
  const confirmRecreation = button("Recreate copy", "dialog[id^=copy-recreate-][open]");
  const retryCopy = paneButton("Create new copy");
  const confirmRetry = button("Create new copy", "dialog[id^=copy-recreate-][open]");
  const resolutions = () => tab.requests.filter(({ method, url }) => method === "POST" &&
    (url.endsWith("/resolve") || url.endsWith("/restore-missing")));
  const openFile = `document.querySelector(${JSON.stringify('.dp section[aria-labelledby^="copy-update-files-"] button[aria-label="Open ' + input.affected + '"]')})`;
  const backToFiles = 'document.querySelector(\'.dp button[aria-label="Back to the working copy review"]\')';
  const wait = (condition, message) => waitOrFail(tab, condition, message);
  const act = async (key) => {
    const response = await fetch(input.origin + "/__test/act", {
      method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ key }),
    });
    assert.equal(response.status, 204, key);
  };
  const gateRequest = async (key, action) => {
    const response = await fetch(input.origin + "/__test/" + action, {
      method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ key }),
    });
    if (!response.ok) throw new Error("The copy update fixture could not " + action + " " + key);
  };
  const tapKey = async (key, windowsVirtualKeyCode, code = key) => {
    for (const type of ["keyDown", "keyUp"]) {
      await tab.dt.send("Input.dispatchKeyEvent", { type, key, code, windowsVirtualKeyCode }, tab.sessionId);
    }
  };
  const viewports = BRIEF_VIEWPORTS.filter(([, , label]) => label !== "tablet" && label !== "small-phone");
  const capture = async (name, node) => {
    await captureBriefScreens(tab, input.capture_directory, name, async () => {
      await evaluate(tab, `(${node})?.scrollIntoView({ block: "nearest" }), true`);
    }, viewports);
    await setViewport(tab, 1440, 900);
  };
  const selectBuildRow = async (name) => {
    const selector = `[role="tab"][aria-label="${name}"]`;
    await wait(`Boolean(document.querySelector(${JSON.stringify(selector)}))`, "Build row is missing");
    await evaluate(tab, `document.querySelector(${JSON.stringify(selector)}).click()`);
    await wait(`document.querySelector(${JSON.stringify(selector)})?.getAttribute("aria-selected") === "true"
      && Boolean(${reviewInDetail}) && document.querySelectorAll("main section[aria-labelledby^='copy-update-title-']").length === 1`,
    "The selected row did not show its sole recovery action");
  };
  await selectBuildRow("shop");
  await capture("build-builder-copy-update", reviewInDetail);
  await captureCopyUpdateReference(dt, input, "build-builder", viewports, "shop");
  await evaluate(tab, `(${reviewInDetail}).focus()`);
  await pressEnter(tab);
  await wait(`Boolean(${finish}) && document.querySelector(".dp")?.textContent.includes("Builder")`, "The Builder's saved copy cannot finish");
  await capture("build-builder-can-finish", finish);
  await evaluate(tab, `(${finish}).focus()`);
  await pressEnter(tab);
  await wait(`!document.querySelector(".dp") && !(${reviewInDetail})`, "The Builder's update did not resolve");
  await selectBuildRow("Acceptance tests");
  await capture("build-copy-update", reviewInDetail);
  await captureCopyUpdateReference(dt, input, "build-tester", viewports, "Acceptance tests");
  await evaluate(tab, `(${reviewInDetail}).focus()`);
  await pressEnter(tab);
  await wait(`Boolean(${finish}) && Boolean(${openFile})`, "The inspection did not show the current action and affected file");
  assert.equal(tab.requests.filter(({ method, url }) => method === "POST" && url.endsWith("/resolve")).length, 1);
  await capture("build-copy-update-can-finish", finish);

  // The person sets the build's request aside and closes the confirmation
  // while the request waits, then reads the affected file. The build ends
  // under the review, which keeps that file open with focus where it was.
  const actions = 'document.querySelector(\'section[aria-label="In this build"] button[aria-label^="Actions for "]\')';
  const setAsideDialog = 'document.querySelector("#build-set-aside[open]")';
  const confirmSetAside = button("Set aside", "#build-set-aside[open]");
  const fileShown = `document.querySelector(".dp [role='tabpanel']")?.textContent.includes("+package shipping")`;
  await evaluate(tab, `(window.highbaySetAsideOpener = ${actions}).focus(), true`);
  await tapKey("ArrowDown", 40);
  await wait(`document.activeElement?.getAttribute('role') === 'menuitem' && document.activeElement.textContent.trim() === 'Set aside'`,
    "The build's request did not offer Set aside");
  await pressEnter(tab);
  await wait(`Boolean(${confirmSetAside}) && !document.querySelector('#build-set-aside').inert`, "Set aside did not ask to confirm");
  await gateRequest("POST /build/set-aside", "hold");
  await evaluate(tab, `(${confirmSetAside}).focus()`);
  await pressEnter(tab);
  await gateRequest("POST /build/set-aside", "wait-held");
  await evaluate(tab, `document.getElementById("build-set-aside-close").focus()`);
  await pressEnter(tab);
  // While the request waits, its actions stay in place but disabled, so
  // closing takes focus to the Build heading.
  await wait(`!(${setAsideDialog}) && window.highbaySetAsideOpener === (${actions})
    && window.highbaySetAsideOpener.disabled && document.activeElement === document.querySelector("main h1")`,
  "Closing the waiting Set aside did not take focus to the Build heading");
  await evaluate(tab, `(${openFile}).focus()`);
  await pressEnter(tab);
  await wait(`${fileShown} && document.activeElement?.textContent === ${JSON.stringify(input.affected)}`,
    "The affected file did not open while Set aside waited");
  await evaluate(tab, `window.highbayCopyReview = document.querySelector(".dp"), window.highbayCopyFile = document.activeElement, true`);
  await gateRequest("POST /build/set-aside", "release");
  // The change's address shows the change once its build ends. The page's
  // review stays open above it, with the file and the reader's focus.
  await wait(`document.getElementById("highbay-workspace-view").dataset.stage === "change"
    && new URLSearchParams(location.search).get("change") === ${JSON.stringify(input.change)}
    && document.querySelector(".dp") === window.highbayCopyReview && ${fileShown}
    && document.activeElement === window.highbayCopyFile`,
  "The build ended without keeping the open file, its review and the reader's focus");
  assert.deepEqual(tab.requests.filter(({ method, url }) => method === "POST" && new URL(url).pathname === "/build/set-aside")
    .map(({ status }) => status), [200]);
  await capture("build-ended-copy-update-file", backToFiles);
  // The change's page shows no update notice, so closing focuses the stage
  // as moving to a page does.
  await tapKey("Escape", 27);
  await wait(`!document.querySelector(".dp") && document.activeElement === document.getElementById("highbay-workspace-view")`,
    "Closing the review did not return focus to the change's page");
  await act("delete-copy-update-folder");
  const project = input.origin + "/views";
  await navigate(tab, project);
  await wait(`Boolean(${review})`, "Project lost the update after the build ended");
  await capture("project-copy-update-after-drop", review);
  await captureCopyUpdateReference(dt, input, "project", viewports);
  await evaluate(tab, `(${review}).focus()`);
  await pressEnter(tab);
  await wait(`Boolean(${recreate}) && Boolean(${openFile}) && !(${finish}) && !(${release}) && !(${restore})`,
    "The missing copy did not show Recreate copy and the affected file list");
  const missingText = await evaluate(tab, 'document.querySelector(".dp")?.textContent ?? ""');
  assert(missingText.includes("The folder is missing.")
    && missingText.includes("If you moved it, put it back and choose Check again.")
    && missingText.includes("If you deleted it, review the staged changes below."),
  `The missing copy did not explain moved and deleted choices: ${missingText}`);
  await capture("project-copy-update-can-recreate", recreate);
  await evaluate(tab, `(${openFile}).focus()`);
  await pressEnter(tab);
  await wait(`document.querySelector(".dp [role='tabpanel']")?.textContent.includes("+package shipping")
    && document.activeElement?.textContent === ${JSON.stringify(input.affected)}`,
  "The committed diff could not be opened after Drop");
  await capture("project-copy-update-file-diff", backToFiles);
  const tabButton = (label) => `Array.from(document.querySelectorAll(".dp [role='tab']")).find(tab => tab.textContent === "${label}")`;
  await evaluate(tab, `(${tabButton("Before")}).focus()`);
  await pressEnter(tab);
  await wait(`document.querySelector(".dp [role='tabpanel'][data-state='active']")?.textContent.includes("This file is added.")`,
    "The committed before version is wrong");
  await capture("project-copy-update-file-before", backToFiles);
  await evaluate(tab, `(${tabButton("After")}).focus()`);
  await pressEnter(tab);
  await wait(`document.querySelector(".dp [role='tabpanel'][data-state='active']")?.textContent.includes("package shipping")`,
    "The committed after version is wrong");
  await capture("project-copy-update-file-after", backToFiles);
  await evaluate(tab, `(${backToFiles}).focus()`);
  await pressEnter(tab);
  await wait(`document.activeElement === (${openFile})`, "Back did not return focus to the opened file row");
  const openRecreation = async (trigger = recreate) => {
    await evaluate(tab, `(${trigger}).focus()`);
    await pressEnter(tab);
    await wait(`(${recreationDialog})?.textContent.includes("share the same Git state")
      && (${recreationDialog})?.textContent.includes("unstaged, untracked, and ignored")
      && document.activeElement === (${dismissRecreation})`, "Recreation did not require informed confirmation");
  };
  await openRecreation();
  await capture("project-copy-update-recreate-confirmation", dismissRecreation);
  await pressEnter(tab);
  await wait(`!(${recreationDialog}) && document.activeElement === (${recreate})`, "Cancel did not return focus to Recreate");
  assert.equal(resolutions().length, 1);
  await act("prepare-unverified-copy");
  await openRecreation();
  await evaluate(tab, `(${confirmRecreation}).focus()`);
  await pressEnter(tab);
  await wait(`!(${recreationDialog}) && Boolean(${retryCopy}) && document.querySelector(".dp")?.textContent.includes("highbay-preparation-")`,
    "Refusal did not identify the preserved preparation or offer a fresh attempt");
  assert.deepEqual(resolutions().map(({ status }) => status), [204, 409]);
  await capture("project-copy-update-can-retry-recreation", retryCopy);
  await openRecreation(retryCopy);
  await wait(`Boolean(${confirmRetry}) && (${recreationDialog})?.textContent.includes("leaves this folder untouched")
    && (${recreationDialog})?.textContent.includes("highbay-preparation-")`,
    "The retry did not name the actual earlier folder path and confirm leaving it untouched");
  await capture("project-copy-update-confirm-retry", dismissRecreation);
  await evaluate(tab, `(${confirmRetry}).focus()`);
  await pressEnter(tab);
  await wait(`Boolean(${restore}) && document.querySelector(".dp")?.textContent.includes("earlier assignment")
    && document.querySelector(".dp")?.textContent.includes("Stop editing this copy")
    && !(${finish}) && !(${release})`, "Recreation did not keep the obsolete update held for restoration");
  assert.deepEqual(resolutions().map(({ status }) => status), [204, 409, 200]);
  assert(resolutions().at(-1).url.endsWith("/restore-missing"));
  await wait(`document.activeElement === (${restore})`,
    "Recreation did not keep keyboard focus on the next recovery action");
  await capture("project-copy-update-can-restore", restore);
  await evaluate(tab, `(${restore}).focus()`);
  await pressEnter(tab);
  await wait(`!document.querySelector(".dp") && !(${review}) && document.activeElement.id === "highbay-workspace-view"`,
    "Restoring the copy did not return focus to the project");
  assert.deepEqual(resolutions().map(({ status }) => status), [204, 409, 200, 204]);
  await navigate(tab, project);
  await wait(`Boolean(document.querySelector("main")) && !(${review})`, "The resolved update returned after reload");
  await capture("project-copy-update-restored", 'document.getElementById("highbay-workspace-view")');
  await dt.send("Target.closeTarget", { targetId: tab.targetId });
}

// runDeletedCopyReleaseScenario verifies the blocked-by-open-build review,
// ending that build through the first included request's Set aside dialog,
// Cancel-first confirmation, wrong-state denial when the folder returns, and
// confirmed deleted-copy release across reload.
async function runDeletedCopyReleaseScenario(dt, input) {
  const tab = await openTab(dt);
  await setViewport(tab, 1440, 900);
  await navigate(tab, input.origin + "/views?change=" + encodeURIComponent(input.change) + "#link=" + input.link);
  const button = (name, scope = "main") => `Array.from(document.querySelectorAll(${JSON.stringify(scope + " button")}))
    .find(button => button.textContent.trim() === ${JSON.stringify(name)})`;
  const paneButton = (name) => `Array.from(document.querySelectorAll(".dp button"))
    .find(button => !button.closest("dialog") && button.textContent.trim() === ${JSON.stringify(name)})`;
  const paneCondition = 'document.querySelector(".dp section[aria-label=\'Working copy status\']")';
  const review = button("Review working copy");
  const reviewInDetail = button("Review working copy", "#build-stage-detail");
  const checkAgain = paneButton("Check again");
  const endBuildDirect = paneButton("Set aside…");
  const release = paneButton("Release working copy");
  const releaseDeleted = paneButton("Stop waiting for missing copy");
  const finish = paneButton("Finish update");
  const restore = paneButton("Restore previous files");
  const recreate = paneButton("Recreate copy");
  const dialogSelector = "dialog[id^=copy-release-deleted-][open]";
  const releaseDialog = `document.querySelector(${JSON.stringify(dialogSelector)})`;
  const dismissRelease = button("Cancel", dialogSelector);
  const confirmRelease = button("Stop waiting", dialogSelector);
  const firstActions = 'document.querySelector(\'section[aria-label="In this build"] button[aria-label^="Actions for "]\')';
  const setAsideDialog = 'document.querySelector("#build-set-aside[open]")';
  const cancelSetAside = button("Cancel", "#build-set-aside[open]");
  const confirmSetAside = button("Set aside", "#build-set-aside[open]");
  const openProject = 'Array.from(document.querySelectorAll("main a")).find(link => link.textContent.trim() === "Open project")';
  const openFile = `document.querySelector(${JSON.stringify('.dp button[aria-label="Open ' + input.affected + '"]')})`;
  const backToFiles = 'document.querySelector(\'.dp button[aria-label="Back to the working copy review"]\')';
  const resolutions = () => tab.requests.filter(({ method, url }) => method === "POST" && url.endsWith("/resolve"));
  const wait = (condition, message) => waitOrFail(tab, condition, message);
  const act = async (key) => {
    const response = await fetch(input.origin + "/__test/act", {
      method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ key }),
    });
    assert.equal(response.status, 204, key);
  };
  const gateRequest = async (key, action, reply) => {
    const response = await fetch(input.origin + "/__test/" + action, {
      method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ key, ...reply }),
    });
    if (!response.ok) throw new Error("The deleted-copy fixture could not " + action + " " + key);
  };
  const overview = "GET /workspace/overview";
  const unavailable = { status: 503, body: {
    name: "unavailable", id: "fixture", message: "Temporarily unavailable.", temporary: true, timeout: false, fault: false,
  } };
  const reconnecting = `Array.from(document.querySelectorAll('.recovery-banner')).some((banner) => banner.textContent.includes('Reconnecting to Highbay'))`;
  const beginBuildReconnect = async () => {
    // Let any earlier refresh finish before holding the recovery overview.
    const updates = "GET /change-updates";
    await gateRequest(updates, "hold");
    await gateRequest(updates, "wait-held");
    await gateRequest(overview, "hold");
    await gateRequest(updates, "reply", unavailable);
    await gateRequest(updates, "release");
    await wait(reconnecting, "The failed change feed did not put the workspace into reconnect");
  };
  const finishBuildReconnect = async () => {
    await gateRequest(overview, "wait-held");
    await gateRequest(overview, "release");
    await wait(`!(${reconnecting})`, "The fresh overview did not restore the workspace");
  };
  const returnToBuildTab = async () => {
    const other = await openTab(dt);
    try {
      await wait("document.visibilityState === 'hidden'", "The Build tab did not become hidden");
    } finally {
      await closeTab(dt, tab, other);
    }
  };
  const tapKey = async (key, windowsVirtualKeyCode, code = key) => {
    for (const type of ["keyDown", "keyUp"]) {
      await tab.dt.send("Input.dispatchKeyEvent", { type, key, code, windowsVirtualKeyCode }, tab.sessionId);
    }
  };
  // pointerPress presses and releases the mouse at the center of node.
  const pointerPress = async (node) => {
    const point = await evaluate(tab, `(() => {
      const button = (${node});
      button.scrollIntoView({ block: "center" });
      const box = button.getBoundingClientRect();
      return { x: box.left + box.width / 2, y: box.top + box.height / 2 };
    })()`);
    for (const type of ["mousePressed", "mouseReleased"]) {
      await tab.dt.send("Input.dispatchMouseEvent", { ...point, type, button: "left", clickCount: 1 }, tab.sessionId);
    }
  };
  const viewports = BRIEF_VIEWPORTS.filter(([, , label]) => label !== "tablet" && label !== "small-phone");
  const capture = async (name, node) => {
    await captureBriefScreens(tab, input.capture_directory, name, async () => {
      await evaluate(tab, `(${node})?.scrollIntoView({ block: "nearest" }), true`);
    }, viewports);
    await setViewport(tab, 1440, 900);
  };

  // Step 1: On the open Ready build, Acceptance tests shows the blocked review
  // naming the first included request's title, offering direct Set aside, and
  // keeping committed file diffs openable.
  const testsTab = '[role="tab"][aria-label="Acceptance tests"]';
  await wait(`Boolean(document.querySelector(${JSON.stringify(testsTab)})) && Boolean(${firstActions})`,
    "Build did not show Acceptance tests and the first included request's actions");
  const firstTitle = await evaluate(tab,
    `(${firstActions})?.getAttribute("aria-label")?.replace(/^Actions for /, "") || ""`);
  assert.ok(firstTitle.length > 0, "First included request title was missing");
  await evaluate(tab, `document.querySelector(${JSON.stringify(testsTab)}).click()`);
  await wait(`document.querySelector(${JSON.stringify(testsTab)})?.getAttribute("aria-selected") === "true" && Boolean(${reviewInDetail})`,
    "Acceptance tests did not show Review working copy");
  await evaluate(tab, `(${reviewInDetail}).focus()`);
  await pressEnter(tab);
  await wait(`Boolean(${endBuildDirect}) && Boolean(${checkAgain}) && Boolean(${openFile}) && !(${releaseDeleted}) && !(${release})
    && (${paneCondition})?.textContent.includes(${JSON.stringify(firstTitle)})
    && (${paneCondition})?.textContent.includes("When the build ends, reopen Review working copy.")`,
  "Blocked deleted-copy review did not name the first request and offer direct Set aside without release");
  await capture("deleted-copy-blocked-in-build", endBuildDirect);
  await evaluate(tab, `(${openFile}).focus()`);
  await pressEnter(tab);
  await wait(`Boolean(document.querySelector(".dp [role='tabpanel']")) && document.activeElement?.textContent === ${JSON.stringify(input.affected)}`,
    "Committed file diff could not be opened while blocked by the open build");
  await evaluate(tab, `(${backToFiles}).focus()`);
  await pressEnter(tab);
  await wait(`document.activeElement === (${openFile})`, "Back did not return focus to the affected file row");

  // Step 2: Cancel on desktop, then dismiss on the phone during reconnect.
  // Escape returns to the same review action, which can reopen the dialog
  // after recovery.
  await evaluate(tab, `(${endBuildDirect}).focus()`);
  await pressEnter(tab);
  await wait(`Boolean(${confirmSetAside}) && Boolean(${cancelSetAside}) && (${setAsideDialog})?.textContent.includes(${JSON.stringify(firstTitle)})
    && (${setAsideDialog}).getAnimations({ subtree: true }).every(a => a.playState !== 'running')`,
  "Direct Set aside action did not open the existing confirmation dialog for the first request");
  await capture("deleted-copy-set-aside-dialog", confirmSetAside);
  await evaluate(tab, `(${cancelSetAside}).focus()`);
  await pressEnter(tab);
  await wait(`!(${setAsideDialog}) && Boolean(document.querySelector(".dp")) && document.activeElement === (${endBuildDirect})`,
    "Canceling Set aside on desktop did not return focus to Set aside… inside the review");
  await setViewport(tab, 390, 844);
  const idleEndBuildBg = await evaluate(tab, `(() => {
    const button = (${endBuildDirect});
    button.focus();
    window.highbayEndBuildDirect = button;
    return getComputedStyle(button).backgroundColor;
  })()`);
  await pressEnter(tab);
  await wait(`Boolean(${confirmSetAside}) && Boolean(${cancelSetAside}) && (${setAsideDialog})?.textContent.includes(${JSON.stringify(firstTitle)})`,
    "Direct Set aside action did not open the confirmation dialog on phone");
  assert.equal(
    await evaluate(tab, `Boolean((${setAsideDialog})?.querySelector(".highbay-modal-status"))`),
    false,
    "Healthy Set aside dialog should not show reconnect status",
  );
  const blockedUnderBackdrop = await evaluate(tab, `document.elementFromPoint(24, 24)?.closest("#build-set-aside") !== null`);
  assert.equal(blockedUnderBackdrop, true, "Modal backdrop did not intercept background pointer hits on phone");
  await beginBuildReconnect();
  await wait(`(${confirmSetAside})?.getAttribute("aria-disabled") === "true" && !(${confirmSetAside})?.disabled`,
    "Set aside confirmation did not enter aria-disabled reconnect state");
  const modalStatus = await evaluate(tab, `(() => {
    const root = (${setAsideDialog});
    const status = root?.querySelector(".highbay-modal-status");
    const footer = root?.querySelector(".highbay-modal-footer");
    const close = root?.querySelector("#build-set-aside-close");
    const cancel = (${cancelSetAside});
    const bgBanner = document.querySelector('.workspace-top > .recovery-banner[data-tone="reconnecting"]');
    if (!status || !footer || !close || !cancel || !bgBanner) return { missing: true };
    const rect = status.getBoundingClientRect();
    const hit = document.elementFromPoint(rect.left + rect.width / 2, rect.top + rect.height / 2);
    return {
      text: status.textContent.trim(),
      inViewport: rect.width > 0 && rect.height > 0 && rect.top >= 0 && rect.bottom <= innerHeight,
      unobscured: status.contains(hit),
      aboveFooter: rect.bottom <= footer.getBoundingClientRect().top + 1,
      closeEnabled: !close.disabled, cancelEnabled: !cancel.disabled,
      bgHidden: getComputedStyle(bgBanner).visibility === "hidden",
      bgHeight: Math.round(bgBanner.getBoundingClientRect().height),
      topbarH: Math.round(Number.parseFloat(getComputedStyle(document.documentElement).getPropertyValue("--topbar-h")) || 0),
    };
  })()`);
  if (modalStatus.missing || !modalStatus.text.includes("Reconnecting to Highbay…") ||
      !modalStatus.inViewport || !modalStatus.unobscured || !modalStatus.aboveFooter ||
      !modalStatus.closeEnabled || !modalStatus.cancelEnabled ||
      !modalStatus.bgHidden || modalStatus.bgHeight <= 0) {
    throw new Error("Open Set aside dialog reconnect status or no-repeat background hide failed: " + JSON.stringify(modalStatus));
  }
  await tapKey("Escape", 27);
  await wait(`(() => {
    const button = (${endBuildDirect});
    return !(${setAsideDialog}) && button && button === window.highbayEndBuildDirect && document.activeElement === button &&
      !button.disabled && button.getAttribute("aria-disabled") === "true" && button.matches(":focus-visible") &&
      (${paneCondition})?.textContent.includes(${JSON.stringify(`Set “${firstTitle}” aside to end the build.`)});
  })()`, "Escape during reconnect did not return focus to the same Set aside… action and wording");
  for (const [label, width, height] of [["phone portrait", 390, 844], ["phone landscape", 844, 390]]) {
    await setViewport(tab, width, height);
    const phoneReconnect = await evaluate(tab, `(() => {
      const top = document.querySelector(".workspace-top")?.getBoundingClientRect();
      const bannerEl = document.querySelector('.workspace-top > .recovery-banner[data-tone="reconnecting"]');
      const banner = bannerEl?.getBoundingClientRect();
      const pane = document.querySelector(".dp")?.getBoundingClientRect();
      const btn = (${endBuildDirect})?.getBoundingClientRect();
      return {
        topY: top ? Math.round(top.top) : null, topBottom: top ? Math.round(top.bottom) : null,
        bannerVisible: bannerEl ? getComputedStyle(bannerEl).visibility === "visible" : false,
        bannerBottom: banner ? Math.round(banner.bottom) : null,
        paneTop: pane ? Math.round(pane.top) : null, btnTop: btn ? Math.round(btn.top) : null, vh: innerHeight,
        topbarH: Math.round(Number.parseFloat(getComputedStyle(document.documentElement).getPropertyValue("--topbar-h")) || 0),
      };
    })()`);
    if (phoneReconnect.topY !== 0 || !phoneReconnect.bannerVisible || phoneReconnect.bannerBottom > phoneReconnect.vh ||
        phoneReconnect.paneTop < phoneReconnect.topBottom - 1 || phoneReconnect.btnTop < phoneReconnect.topBottom - 1 ||
        (label === "phone portrait" && Math.abs(phoneReconnect.topbarH - modalStatus.topbarH) > 1)) {
      throw new Error(`Reconnect notice shifted or overlapped sheet on ${label}: ${JSON.stringify({ modalTopbarH: modalStatus.topbarH, phoneReconnect })}`);
    }
  }
  await setViewport(tab, 390, 844);
  const reconnectingEndBuildStyle = await evaluate(tab, `(() => {
    const style = getComputedStyle(${endBuildDirect});
    return { opacity: style.opacity, backgroundColor: style.backgroundColor, cursor: style.cursor };
  })()`);
  if (reconnectingEndBuildStyle.opacity !== "1" || reconnectingEndBuildStyle.backgroundColor === idleEndBuildBg ||
      reconnectingEndBuildStyle.cursor !== "not-allowed") {
    throw new Error("Reconnecting Set aside… faded or kept its active fill: " + JSON.stringify({
      idleBackground: idleEndBuildBg, reconnectingEndBuildStyle,
    }));
  }
  await pressEnter(tab);
  if (await evaluate(tab, `Boolean(${setAsideDialog}) || document.activeElement !== window.highbayEndBuildDirect`)) {
    throw new Error("Reconnecting Set aside… opened the dialog or lost focus");
  }
  await pointerPress(endBuildDirect);
  if (await evaluate(tab, `Boolean(${setAsideDialog}) || document.activeElement !== window.highbayEndBuildDirect`)) {
    throw new Error("A pointer press on reconnecting Set aside… opened the dialog or lost focus");
  }
  await returnToBuildTab();
  await finishBuildReconnect();
  await wait(`document.activeElement === window.highbayEndBuildDirect && !window.highbayEndBuildDirect.hasAttribute("aria-disabled")`,
    "Fresh overview did not restore the focused Set aside… action");

  await setViewport(tab, 1440, 900);
  await pointerPress(endBuildDirect);
  await wait(`Boolean(${confirmSetAside}) && !(${setAsideDialog}).inert`,
    "A pointer press on Set aside… after reconnect did not open its confirmation dialog");
  assert.equal(
    await evaluate(tab, `Boolean((${setAsideDialog})?.querySelector(".highbay-modal-status"))`),
    false,
    "Reopened Set aside dialog kept reconnect status after recovery",
  );
  // The server ends the build at once and its reply waits. The page reads the
  // ended build under the confirmation, which stays open and busy, keeps
  // focus on Set aside and ignores more presses until the reply settles it.
  const setAsidePosts = () => tab.requests.filter(({ method, url }) =>
    method === "POST" && new URL(url).pathname === "/build/set-aside").length;
  await gateRequest("POST /build/set-aside", "answer-later");
  await evaluate(tab, `window.highbaySetAsidePress = (${confirmSetAside}), window.highbaySetAsidePress.focus(), true`);
  await pressEnter(tab);
  await gateRequest("POST /build/set-aside", "wait-held");
  await wait(`(() => {
    const button = window.highbaySetAsidePress;
    return Boolean(${setAsideDialog}) && document.activeElement === button && button.getAttribute("aria-busy") === "true" &&
      Array.from((${setAsideDialog}).querySelectorAll("button"), (item) => item.textContent.trim()).join("|") === "Close|Setting aside…" &&
      !document.querySelector('section[aria-label="In this build"]');
  })()`, "Set aside did not stay open, busy and focused while the build ended under it");
  await pressEnter(tab);
  await tapKey(" ", 32, "Space");
  if (setAsidePosts() !== 1) throw new Error("A pending Set aside was sent again");
  await gateRequest("POST /build/set-aside", "release");
  // The person waited for it, so the page follows the ended build to Work.
  await wait(`!(${setAsideDialog}) && Boolean(${review}) && !(${openProject}) && document.activeElement !== document.body`,
    "Ending the build via Set aside did not take the person who waited to Work, with focus kept on the page");
  await capture("deleted-copy-after-set-aside", review);

  // Step 3: After the build ends, Review working copy offers the distinct deleted-copy release.
  await evaluate(tab, `(${review}).focus()`);
  await pressEnter(tab);
  await wait(`Boolean(${releaseDeleted}) && Boolean(${openFile}) && !(${release}) && !(${finish}) && !(${restore}) && !(${recreate})`,
    "Ended build did not offer Stop waiting for missing copy while keeping committed files");
  await capture("deleted-copy-ready-to-release", releaseDeleted);

  // Step 4: Confirmation focuses Cancel first and Cancel leaves the update untouched.
  const openReleaseConfirm = async () => {
    await evaluate(tab, `(${releaseDeleted}).focus()`);
    await pressEnter(tab);
    await wait(`Boolean(${releaseDialog}) && document.activeElement === (${dismissRelease})
      && (${releaseDialog}).textContent.includes("Commits on")
      && (${releaseDialog}).textContent.includes("stay in Git.")
      && (${releaseDialog}).textContent.includes("Highbay can’t recover uncommitted work")
      && (${releaseDialog}).textContent.includes("No files are deleted and no build starts.")`,
    "Deleted-copy release did not open a Cancel-first informed confirmation");
  };
  await openReleaseConfirm();
  await capture("deleted-copy-release-confirmation", dismissRelease);
  await pressEnter(tab);
  await wait(`!(${releaseDialog}) && document.activeElement === (${releaseDeleted})`,
    "Cancel did not close confirmation and return focus to Stop waiting for missing copy");
  assert.equal(resolutions().length, 0);

  // Step 5: Returning the folder before submitting a captured confirmation must refuse and reload.
  await openReleaseConfirm();
  await act("return-deleted-copy-folder");
  await evaluate(tab, `(${confirmRelease}).focus()`);
  await pressEnter(tab);
  await wait(`!(${releaseDialog}) && Boolean(${checkAgain}) && !(${releaseDeleted})
    && Boolean(document.querySelector(".dp [role='alert']"))
    && (${paneCondition})?.textContent.includes("Another file, folder, or working copy is now at this path")`,
  "Returned folder did not refuse stale release confirmation and reload into neutral occupied-path guidance");
  assert.deepEqual(resolutions().map(({ status }) => status), [409]);
  await capture("deleted-copy-returned-refusal", checkAgain);

  // Check again keeps its place through a reconnect: it stays focused and
  // announced unavailable, and a key or pointer press reads nothing until a
  // fresh overview makes it available again.
  const reviewReads = () => tab.requests.filter(({ method, url }) => method === "GET" &&
    url.includes("/workspace/working-copy-updates/")).length;
  const checkAgainHeld = `(() => {
    const button = (${checkAgain});
    return button === window.highbayCheckAgain && document.activeElement === button && !button.disabled &&
      button.getAttribute("aria-disabled") === "true";
  })()`;
  await evaluate(tab, `(window.highbayCheckAgain = ${checkAgain}).focus()`);
  await beginBuildReconnect();
  await wait(checkAgainHeld, "Reconnecting did not keep Check again focused and announced unavailable");
  const readsWhileReconnecting = reviewReads();
  await pressEnter(tab);
  await pointerPress(checkAgain);
  await wait(checkAgainHeld, "A key or pointer press on reconnecting Check again moved focus or made it available");
  assert.equal(reviewReads(), readsWhileReconnecting, "Reconnecting Check again read the working copy review");
  await returnToBuildTab();
  await finishBuildReconnect();
  await wait(`document.activeElement === window.highbayCheckAgain && !window.highbayCheckAgain.disabled &&
    !window.highbayCheckAgain.hasAttribute("aria-disabled")`, "Fresh overview did not restore the focused Check again");

  // Step 6: Removing the returned folder lets Check again recover, confirm release, and survive reload.
  await act("remove-returned-copy-folder");
  await evaluate(tab, `(${checkAgain}).focus()`);
  await pressEnter(tab);
  await wait(`Boolean(${releaseDeleted}) && !document.querySelector(".dp [role='alert']")`,
    "Check again did not restore Stop waiting for missing copy after removing the returned folder");
  await openReleaseConfirm();
  await evaluate(tab, `(${confirmRelease}).focus()`);
  await pressEnter(tab);
  await wait(`!document.querySelector(".dp") && !(${review}) && document.activeElement?.id === "highbay-workspace-view"`,
    "Confirmed release_deleted did not clear the review and return focus to Work");
  assert.deepEqual(resolutions().map(({ status }) => status), [409, 204]);
  const project = input.origin + "/views";
  await navigate(tab, project);
  await wait(`Boolean(document.querySelector("main")) && !(${review})`,
    "Cleared deleted-copy update returned after reload");
  await capture("deleted-copy-released", 'document.getElementById("highbay-workspace-view")');
  await dt.send("Target.closeTarget", { targetId: tab.targetId });
}

// captureCopyUpdateReference renders the exact baseline bundle against the
// same test project. The old schema predates working_copy_updates.
async function captureCopyUpdateReference(dt, input, stage, viewports, buildRow) {
  const file = process.env.HIGHBAY_TEST_COPY_UPDATE_REFERENCE;
  if (!file || !input.capture_directory) return;
  const http = require("node:http");
  const { createHash } = require("node:crypto");
  const html = fs.readFileSync(file, "utf8");
  const script = html.slice(html.indexOf("<script>") + "<script>".length, html.lastIndexOf("</script>"));
  const digest = createHash("sha256").update(script).digest("base64");
  const server = http.createServer(async (request, reply) => {
    const url = new URL(request.url, input.origin);
    if (url.pathname === "/views") {
      reply.writeHead(200, {
        "Content-Type": "text/html; charset=utf-8",
        "Content-Security-Policy": `default-src 'none'; script-src 'sha256-${digest}'; style-src 'unsafe-inline'; connect-src 'self'`,
      });
      reply.end(html);
      return;
    }
    try {
      const headers = { ...request.headers };
      delete headers.host;
      const chunks = [];
      for await (const chunk of request) chunks.push(chunk);
      const response = await fetch(url, {
        method: request.method, headers, body: chunks.length > 0 ? Buffer.concat(chunks) : undefined,
      });
      let body = await response.text();
      if (response.ok && url.pathname === "/workspace/overview") {
        const workspace = JSON.parse(body);
        delete workspace.working_copy_updates;
        body = JSON.stringify(workspace);
      }
      if (response.ok && url.pathname === "/project/browser-session") {
        body = JSON.stringify({ ...JSON.parse(body), ui_build: digest });
      }
      const responseHeaders = Object.fromEntries(response.headers);
      for (const header of ["content-length", "content-encoding", "transfer-encoding", "connection"]) {
        delete responseHeaders[header];
      }
      reply.writeHead(response.status, responseHeaders);
      reply.end(body);
    } catch (error) {
      reply.writeHead(502);
      reply.end(String(error));
    }
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  const tab = await openTab(dt);
  try {
    const address = "http://127.0.0.1:" + server.address().port + "/views";
    const change = buildRow === undefined ? "" : "?change=" + encodeURIComponent(input.change);
    await navigate(tab, address + change + "#link=" + input.link + "-reference-" + stage);
    const view = buildRow === undefined ? 'main[data-view="project"]' : 'main[data-view="build"]';
    if ((await until(tab, `Boolean(document.querySelector(${JSON.stringify(view)}))`)).timed_out) {
      throw new Error("The baseline bundle could not render " + stage + ": " + await evaluate(tab, "document.body.innerText"));
    }
    if (buildRow !== undefined) {
      const selector = `[role="tab"][aria-label="${buildRow}"]`;
      await evaluate(tab, `document.querySelector(${JSON.stringify(selector)})?.click()`);
      if ((await until(tab, `document.querySelector(${JSON.stringify(selector)})?.getAttribute("aria-selected") === "true"`)).timed_out) {
        throw new Error("The baseline bundle did not select " + buildRow);
      }
    }
    await captureBriefScreens(tab, input.capture_directory, "reference-" + stage, undefined, viewports);
  } finally {
    await dt.send("Target.closeTarget", { targetId: tab.targetId });
    server.closeAllConnections();
    server.close();
  }
}

async function runServicePlacementScenario(dt, input) {
  const tab = await openTab(dt);
  await setViewport(tab, 1440, 900);
  await navigate(tab, input.origin + "/views" + input.choosing_url + "#link=" + input.link);
  const showChecks = () => evaluate(tab, `Array.from(document.querySelectorAll("button"))
    .find((button) => button.textContent.trim() === "View design checks")?.click()`);
  if ((await until(tab, `Array.from(document.querySelectorAll("button"))
    .some((button) => button.textContent.trim() === "View design checks")`)).timed_out) {
    throw new Error("The proposal did not offer Design checks: " + await evaluate(tab, "document.body.innerText"));
  }
  await showChecks();
  const designChecksPane = `Array.from(document.querySelectorAll("[data-detail-pane]"))
    .find((pane) => pane.querySelector("h2")?.textContent === "Design checks")`;
  const personText = `(() => {
    const text = (${designChecksPane})?.innerText ?? "";
    return text.includes("Refunds") && text.includes("The Architect") && !/implementationPackage|commandPackage|no committed implementation/.test(text);
  })()`;
  if ((await until(tab, personText)).timed_out) {
    throw new Error("Design checks did not present the person's location diagnostic: " + await evaluate(tab, "document.body.innerText"));
  }
  await captureBriefScreens(tab, input.capture_directory, "service-placement-choosing", async () => {
    if (!await evaluate(tab, `Boolean(${designChecksPane})`)) await showChecks();
  });
  await navigate(tab, input.origin + "/views" + input.reserved_url);
  const placement = `(() => {
    const rows = Array.from(document.querySelectorAll('[aria-label="New service code"] li'), (row) => row.innerText);
    return rows.some((row) => row.includes("Refunds: new code in services/refudns-api") &&
      row.includes("Refunds: command in services/refudns-api/cmd/run")) &&
      rows.some((row) => row.includes("Receipts: new code in services/receipts-api") &&
      row.includes("Receipts: command in cmd/receipts"));
  })()`;
  if ((await until(tab, placement)).timed_out) {
    throw new Error("The reserved service paths did not appear: " + await evaluate(tab, "document.body.innerText"));
  }
  for (const [width, height] of BRIEF_VIEWPORTS) {
    await setViewport(tab, width, height, width <= 390);
    if (!await evaluate(tab, "document.documentElement.scrollWidth <= innerWidth")) {
      throw new Error("The reserved paths overflow at " + width + " pixels");
    }
  }
  await captureBriefScreens(tab, input.capture_directory, "service-placement-reserved", async () => {
    await evaluate(tab, 'document.querySelector("[aria-label=\\\"New service code\\\"]")?.scrollIntoView({ block: "center" })');
  });
}

// runGoaSourceScenario follows a real Markdown link into the committed Go files.
async function runGoaSourceScenario(dt, input, facts) {
  const tab = await openTab(dt);
  await setViewport(tab, 1440, 900);
  await navigate(tab, input.origin + "/views?view=document#link=" + input.link);
  const reference = `document.querySelector('section[aria-label="Repository docs"] a[title="docs/ARCHITECTURE.md"]')`;
  if ((await until(tab, `Boolean(${reference})`)).timed_out) {
    throw new Error("Design doc did not list the committed repository Markdown");
  }
  if ((await until(tab, `document.querySelector(".doc-paper")?.textContent.includes("Orders") &&
    Boolean(document.querySelector('.doc-desktop-nav a[aria-current="page"]'))`)).timed_out) {
    throw new Error("Design doc did not open on the managed System document");
  }
  await captureBriefScreens(tab, input.capture_directory, "repository-doc-system");
  await setViewport(tab, 1440, 900);
  const readReferences = () => tab.requests.filter((entry) => new URL(entry.url).pathname === "/studio/repository-document");
  if (readReferences().length !== 0) throw new Error("Design doc fetched a repository document before selection");
  await evaluate(tab, `${reference}.click(), true`);
  const opened = `document.querySelector(".doc-paper")?.textContent.includes("The order service owns its records.")`;
  if ((await until(tab, opened)).timed_out) throw new Error("Design doc did not open the committed Markdown");
  if (readReferences().length !== 1 || !new URL(readReferences()[0].url).searchParams.get("commit") ||
      await evaluate(tab, `Boolean(document.querySelector('.doc-paper [aria-label="Edit paragraph"]'))`)) {
    throw new Error("Repository Markdown must load once at the displayed commit and be read-only");
  }
  const groups = await evaluate(tab, `Array.from(document.querySelectorAll('section[aria-label="Repository docs"] h3'),
    heading => [heading.textContent.trim(), heading.parentElement.querySelectorAll("a").length])`);
  if (JSON.stringify(groups) !== JSON.stringify([["docs", 1], ["docs/adr", 45]])) {
    throw new Error("Repository docs lost paths or did not group them by folder");
  }
  for (const [width, height, mobile] of [[1280, 820, false], [1440, 900, false], [390, 844, true]]) {
    await setViewport(tab, width, height, mobile);
    const outline = await until(tab, `(() => {
      const block = document.querySelector(".doc-outline");
      const picker = document.querySelector('button[aria-label="Design document"]');
      const list = document.querySelector('section[aria-label="Repository docs"]');
      const item = ${mobile} ? block?.querySelector('button[aria-label="In this document"]')
        : block?.querySelector('a[title="Service ownership"]');
      if (!block || !item) return false;
      const bounds = item.getBoundingClientRect();
      return bounds.height > 0 && bounds.top >= 0 && bounds.bottom <= innerHeight && (${mobile}
        ? picker?.textContent.includes("docs/ARCHITECTURE.md") &&
          getComputedStyle(document.querySelector(".doc-filebar-info code")).display === "none" &&
          !document.querySelector('button[aria-label="Repository docs"]')
        : block.querySelector("h2")?.textContent === "In ARCHITECTURE.md" &&
          Boolean(block.compareDocumentPosition(list) & Node.DOCUMENT_POSITION_FOLLOWING));
    })()`);
    if (outline.timed_out) throw new Error(`The document outline was obscured by the repository list at ${width}px`);
  }
  const picker = `document.querySelector('button[aria-label="Design document"]')`;
  const keyDown = (key, code, windowsVirtualKeyCode) => tab.dt.send("Input.dispatchKeyEvent", {
    type: "keyDown", key, code, windowsVirtualKeyCode,
  }, tab.sessionId);
  const openDocumentPicker = async () => {
    await evaluate(tab, `(${picker}).focus(), true`);
    await keyDown("Enter", "Enter", 13);
    const groups = await until(tab, `Array.from(document.querySelectorAll('.ui-select-group-label'),
      label => label.textContent.trim()).join("|") === "Repository docs|docs|docs/adr"`);
    if (groups.timed_out) throw new Error("The phone document picker did not expose the repository folders");
  };
  await openDocumentPicker();
  if (input.capture_directory) {
    for (const theme of ["light", "dark"]) {
      await tab.dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: theme }] }, tab.sessionId);
      await captureScreenshot(tab, input.capture_directory + "/repository-doc-picker-phone-" + theme + ".png");
    }
  }
  await keyDown("End", "End", 35);
  if ((await until(tab, `document.activeElement?.textContent.trim() === "decision-45.md"`)).timed_out) {
    throw new Error("The phone document picker did not reach the last repository document");
  }
  await keyDown("Enter", "Enter", 13);
  if ((await until(tab, `(${picker})?.textContent.includes("docs/adr/decision-45.md") &&
    document.querySelector(".doc-paper")?.textContent.includes("Architecture decision")`)).timed_out) {
    throw new Error("The phone document picker did not open the full project-relative path");
  }
  await openDocumentPicker();
  await evaluate(tab, `Array.from(document.querySelectorAll('[role=option]'))
    .find(option => option.textContent.trim() === "ARCHITECTURE.md").click(), true`);
  if ((await until(tab, opened)).timed_out) throw new Error("The phone document picker did not return to the architecture document");
  await captureBriefScreens(tab, input.capture_directory, "repository-doc");
  await setViewport(tab, 1440, 900);
  const managed = `Array.from(document.querySelectorAll(".doc-desktop-nav a")).find(link => link.textContent.trim() === "System")`;
  await evaluate(tab, `${managed}.click(), true`);
  const authoredLink = "document.querySelector('.doc-paper a[href*=\"view=source\"]')";
  if ((await until(tab, authoredLink + " !== null")).timed_out) {
    throw new Error("Design doc did not link to its Go file: " + await evaluate(tab, "document.querySelector('main')?.innerText"));
  }
  if (tab.requests.some((entry) => entry.url.endsWith("/studio/source-index"))) {
    throw new Error("Design doc fetched the source index before it was opened");
  }
  await evaluate(tab, `(${authoredLink}).click(), true`);
  const definition = "document.querySelector('.goa-source-line a[href*=\"quantity.go\"]')";
  if ((await until(tab, definition + " !== null")).timed_out) {
    throw new Error("The use of defaultQuantity did not link to its definition: " +
      await evaluate(tab, "document.querySelector('main')?.innerText"));
  }
  await captureBriefScreens(tab, input.capture_directory, "goa-source");
  await evaluate(tab, `(${definition}).click(), true`);
  const target = `document.activeElement?.dataset.line === "3" &&
    document.querySelector(".goa-source-code").getAttribute("aria-label") === "design/quantity.go" &&
    document.activeElement.textContent === "const defaultQuantity = 1"`;
  if ((await until(tab, target)).timed_out) throw new Error("The cross-file jump did not focus its exact declaration");
  await navigate(tab, await evaluate(tab, "location.href"));
  if ((await until(tab, target)).timed_out) throw new Error("The definition link did not reopen after reload");

  const openSearch = () => tab.dt.send("Input.dispatchKeyEvent", {
    type: "keyDown", key: "k", code: "KeyK", modifiers: 2, windowsVirtualKeyCode: 75,
  }, tab.sessionId);
  await evaluate(tab, `document.activeElement.addEventListener("keydown", event => event.preventDefault(), { once: true }), true`);
  await openSearch();
  if (await evaluate(tab, `Boolean(document.querySelector("#goa-source-search[open]"))`)) {
    throw new Error("Goa source intercepted a keyboard shortcut already handled by the focused control");
  }
  await openSearch();
  const field = `document.querySelector('#goa-source-search input[type="search"]')`;
  if ((await until(tab, `document.activeElement === (${field})`)).timed_out) throw new Error("Control+K did not focus search");
  await tab.dt.send("Input.dispatchKeyEvent", {
    type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27,
  }, tab.sessionId);
  if ((await until(tab, `!document.querySelector("dialog[open]") && (${target})`)).timed_out) {
    throw new Error("Escape did not return focus to the source line that opened search");
  }
  await openSearch();
  if ((await until(tab, `document.activeElement === (${field})`)).timed_out) throw new Error("Search did not reopen");
  await tab.dt.send("Input.insertText", { text: 'Method("Lookup"' }, tab.sessionId);
  if ((await until(tab, `document.querySelector(".goa-source-results a")?.textContent.includes("design/orders.go:6")`)).timed_out) {
    throw new Error("Source search did not find the matching method line");
  }
  await captureBriefScreens(tab, input.capture_directory, "goa-source-search");
  await tab.dt.send("Input.dispatchKeyEvent", {
    type: "keyDown", key: "Enter", code: "Enter", windowsVirtualKeyCode: 13,
  }, tab.sessionId);
  if ((await until(tab, `!document.querySelector("dialog[open]") && document.activeElement?.dataset.line === "6" &&
    document.querySelector(".goa-source-code").getAttribute("aria-label") === "design/orders.go"`)).timed_out) {
    throw new Error("Enter did not close search and focus the matching source line");
  }

  await navigate(tab, input.origin + "/views?view=source&service=Orders&method=Lookup");
  if ((await until(tab, `document.activeElement?.dataset.line === "6" && !document.querySelector(".goa-source textarea")`)).timed_out) {
    throw new Error("A Goa method address did not open the matching read-only line");
  }
  for (const [width, height] of BRIEF_VIEWPORTS) {
    await setViewport(tab, width, height, width <= 390);
    if (await evaluate(tab, "document.documentElement.scrollWidth > window.innerWidth")) {
      throw new Error("Goa source overflowed the workspace at " + width + "px");
    }
  }
  await setViewport(tab, 390, 844, true);
  const filePicker = `document.querySelector('[aria-label="Goa source file"]')`;
  await evaluate(tab, `(${filePicker}).focus(), true`);
  await tab.dt.send("Input.dispatchKeyEvent", {
    type: "keyDown", key: "Enter", code: "Enter", windowsVirtualKeyCode: 13,
  }, tab.sessionId);
  const quantityFile = `Array.from(document.querySelectorAll('[role=option]'))
    .find(option => option.textContent.trim() === "design/quantity.go")`;
  if ((await until(tab, quantityFile + " != null")).timed_out) throw new Error("The file picker did not list the other saved file");
  if (input.capture_directory) await captureScreenshot(tab, input.capture_directory + "/goa-source-file-picker-phone.png");
  await evaluate(tab, `(${quantityFile}).click(), true`);
  if ((await until(tab, `document.querySelector(".goa-source-code")?.getAttribute("aria-label") === "design/quantity.go"`)).timed_out) {
    throw new Error("The file picker did not open the requested file");
  }
  await navigate(tab, input.origin + "/views?view=source&file=design%2Forders.go");
  if ((await until(tab, `document.querySelector(".goa-source-outline-action button") !== null`)).timed_out) {
    throw new Error("The phone outline is unavailable");
  }
  await evaluate(tab, "document.querySelector('.goa-source-outline-action button').click(), true");
  if ((await until(tab, `Boolean(document.querySelector("#goa-source-outline[open] a[href*='line=5']"))`)).timed_out) {
    throw new Error("Phone outline did not show the service and its declaration");
  }
  if (input.capture_directory) await captureScreenshot(tab, input.capture_directory + "/goa-source-outline-phone.png");
  await evaluate(tab, `document.querySelector("#goa-source-outline a[href*='line=5']").click(), true`);
  if ((await until(tab, `!document.querySelector("dialog[open]") && document.activeElement?.dataset.line === "5"`)).timed_out) {
    throw new Error("Selecting the phone outline did not focus the service");
  }
  facts.goa_source = true;
  await dt.send("Target.closeTarget", { targetId: tab.targetId });
}

// runDiagramExportScenario fits the actual SVG, refuses one export, then retries it.
async function runDiagramExportScenario(dt, input, facts) {
  const tab = await openTab(dt);
  await setViewport(tab, 960, 800);
  await navigate(tab, input.origin + "/views?view=architecture#link=" + input.link);
  const download = "Array.from(document.querySelectorAll('figure button')).find(button => button.textContent.trim() === 'Download SVG')";
  const ready = await until(tab, "Boolean(document.querySelector('figure svg') && (" + download + ")?.matches(':enabled'))");
  if (ready.timed_out) throw new Error("the diagram did not render: " + await evaluate(tab, "document.querySelector('main')?.innerText"));
  const servicesCaption = await evaluate(tab, "document.querySelector('figure[aria-label=\"Whole system\"] figcaption')?.textContent");
  if (servicesCaption !== "Whole system") throw new Error("The Services view lost its distinct Whole system caption");
  const width = await evaluate(tab, "document.querySelector('.ui-design-diagram-stage').getBoundingClientRect().width");
  await evaluate(tab, `(() => {
    window.originalDiagramURL = URL.createObjectURL;
    URL.createObjectURL = () => { throw new Error("Download refused by fixture"); };
    (${download}).click();
  })()`);
  const retained = await until(tab, `Boolean(document.querySelector('figure [role=alert]')?.textContent.includes('could not be downloaded') &&
    document.querySelector('figure svg') && document.querySelector('figure button[aria-label="Zoom in"]'))`);
  if (retained.timed_out) throw new Error("the failed export did not keep the viewer: " + await evaluate(tab, "document.querySelector('main')?.innerText"));
  await evaluate(tab, `(() => {
    const click = HTMLAnchorElement.prototype.click;
    // Read the browser's download intent without leaving an active download.
    HTMLAnchorElement.prototype.click = function() {
      if (this.download && this.protocol === "blob:") window.exportedDiagramName = this.download;
      else click.call(this);
    };
    URL.createObjectURL = blob => {
      blob.text().then(text => { window.exportedDiagram = text; });
      return window.originalDiagramURL(blob);
    };
    (${download}).click();
  })()`);
  const exported = await until(tab, "Boolean(window.exportedDiagramName === 'highbay-diagram.svg' && window.exportedDiagram?.includes('<svg') && !document.querySelector('figure [role=alert]'))");
  facts.diagram = { width, retained: retained.value === true, exported: exported.value === true };
  // The file must carry the font the page drew with, so it looks the same on another computer.
  if (exported.value === true && !await evaluate(tab, `/@font-face\\s*\\{[^}]*url\\(["']?data:font\\//.test(window.exportedDiagram)`)) {
    throw new Error("the downloaded diagram did not include the font the page draws with");
  }

  // Verify maximized diagram modal focus trap (Tab / Shift+Tab wrap) and Escape return,
  // plus phone collapsed-shelf two-Escape behavior (1st clears selection, 2nd restores).
  const maxBtn = "document.querySelector('figure button[aria-label=\"Maximize diagram\"]')";
  await evaluate(tab, `(${maxBtn}).click(), true`);
  if ((await until(tab, `document.querySelector('figure[data-maximized="true"][role="dialog"]') !== null &&
    document.activeElement?.getAttribute("aria-label") === "Restore diagram size"`)).timed_out) {
    throw new Error("Maximized diagram did not open as a modal dialog focused on Restore");
  }
  const focusBounds = await evaluate(tab, `(() => {
    const fig = document.querySelector('figure[data-maximized="true"]');
    const list = Array.from(fig.querySelectorAll('a[href], button:not(:disabled), [tabindex]:not([tabindex="-1"])'))
      .filter((el) => el.offsetParent !== null || el.getClientRects().length > 0);
    if (list.length < 2) return { count: list.length };
    list[0].focus();
    return { count: list.length };
  })()`);
  if (focusBounds.count < 2) throw new Error("Maximized diagram had fewer than 2 focusable controls");
  await tab.dt.send("Input.dispatchKeyEvent", {
    type: "keyDown", key: "Tab", code: "Tab", windowsVirtualKeyCode: 9, modifiers: 8,
  }, tab.sessionId);
  const wrappedBack = await evaluate(tab, `(() => {
    const fig = document.querySelector('figure[data-maximized="true"]');
    const list = Array.from(fig.querySelectorAll('a[href], button:not(:disabled), [tabindex]:not([tabindex="-1"])'))
      .filter((el) => el.offsetParent !== null || el.getClientRects().length > 0);
    return { inside: fig.contains(document.activeElement), isLast: document.activeElement === list[list.length - 1] };
  })()`);
  if (!wrappedBack.inside || !wrappedBack.isLast) {
    throw new Error("Shift+Tab from first maximized control did not wrap to the last control: " + JSON.stringify(wrappedBack));
  }
  await tab.dt.send("Input.dispatchKeyEvent", {
    type: "keyDown", key: "Tab", code: "Tab", windowsVirtualKeyCode: 9,
  }, tab.sessionId);
  const wrappedForward = await evaluate(tab, `(() => {
    const fig = document.querySelector('figure[data-maximized="true"]');
    const list = Array.from(fig.querySelectorAll('a[href], button:not(:disabled), [tabindex]:not([tabindex="-1"])'))
      .filter((el) => el.offsetParent !== null || el.getClientRects().length > 0);
    return { inside: fig.contains(document.activeElement), isFirst: document.activeElement === list[0] };
  })()`);
  if (!wrappedForward.inside || !wrappedForward.isFirst) {
    throw new Error("Tab from last maximized control did not wrap back to the first control: " + JSON.stringify(wrappedForward));
  }
  await tab.dt.send("Input.dispatchKeyEvent", {
    type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27,
  }, tab.sessionId);
  if ((await until(tab, `document.querySelector('figure[data-maximized="true"]') === null &&
    document.activeElement?.getAttribute("aria-label") === "Maximize diagram"`)).timed_out) {
    throw new Error("Escape did not restore maximized diagram and return focus to Maximize");
  }
  await setViewport(tab, 390, 667, true);
  await navigate(tab, input.origin + "/views?view=architecture");
  const zoomTargets = await until(tab, `(() => {
    const shelf = document.querySelector(".workspace-activity-panel .activity-panel-line");
    const buttons = [...document.querySelectorAll('main[data-section="architecture"] .mdl-zoom button')];
    if (!shelf || buttons.length !== 3) return null;
    return buttons.filter(button => {
      const box = button.getBoundingClientRect();
      return ![[box.left + 3, box.top + 3], [box.right - 3, box.bottom - 3],
        [box.x + box.width / 2, box.y + box.height / 2]].every(([x, y]) =>
        button.contains(document.elementFromPoint(x, y)));
    }).map(button => button.getAttribute("aria-label"));
  })()`);
  if (zoomTargets.timed_out) throw new Error("Phone Architecture did not show the zoom controls and active Agents box");
  if (zoomTargets.value.length > 0) {
    throw new Error("Phone Architecture had blocked zoom targets with the Agents box visible: " + zoomTargets.value.join(", "));
  }
  await setViewport(tab, 390, 844, true);
  await evaluate(tab, `(${maxBtn}).click(), true`);
  if ((await until(tab, `document.querySelector('figure[data-maximized="true"]') !== null`)).timed_out) {
    throw new Error("Phone maximized diagram did not open");
  }
  const phoneNode = await until(tab, `(() => {
    const node = document.querySelector('figure[data-maximized="true"] svg g[data-node], figure[data-maximized="true"] svg g.node');
    if (!node) return null;
    const r = node.getBoundingClientRect();
    return r.width > 0 && r.height > 0 ? { x: r.left + r.width / 2, y: r.top + r.height / 2 } : null;
  })()`);
  if (phoneNode.timed_out) throw new Error("Phone maximized diagram had no visible node");
  await evaluate(tab, `(() => {
    const main = document.querySelector("main");
    const animate = main.animate;
    window.__diagramStageAnimations = 0;
    main.animate = function (...args) {
      window.__diagramStageAnimations += 1;
      return animate.apply(this, args);
    };
  })()`);
  for (const type of ["mousePressed", "mouseReleased"]) {
    await tab.dt.send("Input.dispatchMouseEvent", { ...phoneNode.value, type, button: "left", clickCount: 1 }, tab.sessionId);
  }
  if ((await until(tab, `document.querySelector('.diagram-card-shelf') !== null`)).timed_out) {
    throw new Error("Clicking a node at 390px did not show the collapsed selection shelf");
  }
  const stageAnimations = await evaluate(tab, `(() => {
    delete document.querySelector("main").animate;
    return window.__diagramStageAnimations;
  })()`);
  if (stageAnimations !== 0) throw new Error("Selecting a diagram node animated the whole stage");
  // On a phone, the details take their room from the drawing and never cover it.
  await evaluate(tab, `document.querySelector(".diagram-card-shelf button").click(), true`);
  if ((await until(tab, `(() => {
    const figure = document.querySelector('figure[data-maximized="true"]');
    const panel = figure.querySelector('.diagram-card-panel[data-state="open"]')?.getBoundingClientRect();
    return panel !== undefined && panel.bottom <= figure.getBoundingClientRect().bottom &&
      figure.querySelector(".ui-design-diagram-stage").getBoundingClientRect().bottom <= panel.top;
  })()`)).timed_out) {
    throw new Error("Phone diagram details covered the maximized diagram");
  }
  await evaluate(tab, `document.querySelector('[aria-label="Close diagram details"]').click(), true`);
  if ((await until(tab, `document.activeElement === document.querySelector(".diagram-card-shelf button")`)).timed_out) {
    throw new Error("Closing phone diagram details did not return to Show details");
  }
  await tab.dt.send("Input.dispatchKeyEvent", {
    type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27,
  }, tab.sessionId);
  if ((await until(tab, `document.querySelector('.diagram-card-shelf') === null &&
    document.querySelector('figure[data-maximized="true"]') !== null`)).timed_out) {
    throw new Error("First Escape at 390px did not clear the collapsed selection shelf while keeping Maximize open");
  }
  await tab.dt.send("Input.dispatchKeyEvent", {
    type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27,
  }, tab.sessionId);
  if ((await until(tab, `document.querySelector('figure[data-maximized="true"]') === null &&
    document.activeElement?.getAttribute("aria-label") === "Maximize diagram"`)).timed_out) {
    throw new Error("Second Escape at 390px did not restore Maximize and return focus");
  }
  await checkArchitectRecoveryAndDiagramShelf(tab);
  await evaluate(tab, 'document.getElementById("highbay-dock-close")?.click()');
  if ((await until(tab, 'document.querySelector(\'#highbay-agents[data-state="open"]\') === null')).timed_out) {
    throw new Error("Closing Agents did not return to the diagram");
  }
  await navigate(tab, input.origin + "/views?view=architecture&diagram=services");
  await checkLandscapePicker(tab, input.capture_directory);
  await navigate(tab, input.origin + "/views?view=architecture&diagram=context");
  const contextHeader = await until(tab, `(() => {
    const picker = document.querySelector('[aria-label="Architecture view"]');
    const figure = document.querySelector('figure[aria-label="System context"]');
    const actions = [...figure?.querySelectorAll(".ui-diagram-head .workspace-actions button") ?? []];
    if (picker?.textContent.trim() !== "System context" || !figure?.querySelector("svg") ||
        actions.length !== 3 || actions.some(button => button.disabled)) return null;
    return { caption: figure.querySelector("figcaption")?.textContent ?? "", actions: actions.map(button => ({
      label: button.textContent.trim(), outlined: getComputedStyle(button).borderTopColor !== "rgba(0, 0, 0, 0)",
    })) };
  })()`);
  if (contextHeader.timed_out) throw new Error("System context did not render with a named figure and diagram actions");
  if (contextHeader.value.caption !== "") throw new Error("System context repeated the selected Architecture picker label");
  if (contextHeader.value.actions.some(action => !action.outlined)) {
    throw new Error("System context diagram actions lacked a visible outline: " + JSON.stringify(contextHeader.value.actions));
  }
  await evaluate(tab, `(${maxBtn}).click(), true`);
  if ((await until(tab, `document.querySelector('figure[role="dialog"][aria-label="System context"] figcaption')
    ?.textContent === "System context"`)).timed_out) {
    throw new Error("Maximized System context did not restore its own visible caption");
  }
  await setViewport(tab, 960, 800);

  await navigate(tab, input.origin + "/views?view=document");
  const context = await until(tab, `document.querySelectorAll('.doc-diagram').length === 1 &&
    document.querySelector('.doc-diagram figure[aria-label="System context"] .mdl-zoom') !== null &&
    document.querySelector('.doc-diagram a[href*="diagram="]') === null`);
  if (context.timed_out) throw new Error("The authored system context link did not render exactly one evaluated picture without redundant Open diagram links");
  const safeImages = await evaluate(tab, `!document.querySelector('.doc-paper img') &&
    document.querySelector('.doc-paper').textContent.includes("External illustration") &&
    document.querySelector('.doc-paper').textContent.includes("Unavailable sketch")`);
  if (!safeImages) throw new Error("Unrecognized diagrams did not remain as readable alt text");
  await captureBriefScreens(tab, input.capture_directory, "design-document-system-context");
  await evaluate(tab, "document.querySelector('.doc-nav a[href*=flows]').click(), true");
  const flows = await until(tab, `document.querySelectorAll('.doc-diagram .mdl-zoom').length === 2 &&
    document.querySelector('.doc-paper li')?.textContent === "Check available stock." &&
    document.querySelector('.doc-paper').textContent.includes("Show that the item is unavailable.")`);
  if (flows.timed_out) throw new Error("The generated Flows document lost evaluated steps, examples or sequence pictures");
  await captureBriefScreens(tab, input.capture_directory, "design-document-flow-sequence");
  await setViewport(tab, 390, 844, true);
  const sections = "document.querySelector('.doc-outline-picker [role=combobox]')";
  await evaluate(tab, `(${sections}).focus(), true`);
  await tab.dt.send("Input.dispatchKeyEvent", {
    type: "keyDown", key: "Enter", code: "Enter", windowsVirtualKeyCode: 13,
  }, tab.sessionId);
  const stockBranch = `Array.from(document.querySelectorAll('[role=option]'))
    .find((option) => option.textContent.trim() === "Stock changed")`;
  if ((await until(tab, stockBranch + " != null")).timed_out) throw new Error("The phone section picker did not list the branch");
  await tab.dt.send("Input.dispatchKeyEvent", {
    type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27,
  }, tab.sessionId);
  if ((await until(tab, `!document.querySelector('[role=listbox]') && document.activeElement === (${sections})`)).timed_out) {
    throw new Error("Escape did not restore focus to the section picker");
  }
  await tab.dt.send("Input.dispatchKeyEvent", {
    type: "keyDown", key: "Enter", code: "Enter", windowsVirtualKeyCode: 13,
  }, tab.sessionId);
  await until(tab, stockBranch + " != null");
  await evaluate(tab, `(${stockBranch}).focus(), true`);
  await tab.dt.send("Input.dispatchKeyEvent", {
    type: "keyDown", key: "Enter", code: "Enter", windowsVirtualKeyCode: 13,
  }, tab.sessionId);
  const sectionOpened = await until(tab, `location.search.includes("section=stock-changed") && !document.querySelector('[role=listbox]')`);
  if (sectionOpened.timed_out) throw new Error("The phone section picker did not open the addressed branch");
  const sectionFocus = await evaluate(tab, `new Promise((resolve) => requestAnimationFrame(() =>
    requestAnimationFrame(() => resolve(document.activeElement?.id))))`);
  if (sectionFocus !== "design-section-stock-changed") throw new Error("The section picker restored focus after opening the heading");

  await setViewport(tab, 320, 844, true);
  await tab.dt.send("Emulation.setEmulatedMedia", {
    features: [{ name: "prefers-color-scheme", value: "dark" }],
  }, tab.sessionId);
  const contrast = await evaluate(tab, `(() => {
    const stage = document.querySelector(".doc-diagram .ui-design-diagram-stage");
    const label = stage.querySelector("g.edge > text[data-field=label]");
    const luminance = (color) => {
      const rgb = color.match(/[0-9]+/g).slice(0, 3).map(Number).map((byte) => {
        const channel = byte / 255;
        return channel <= 0.04045 ? channel / 12.92 : ((channel + 0.055) / 1.055) ** 2.4;
      });
      return 0.2126 * rgb[0] + 0.7152 * rgb[1] + 0.0722 * rgb[2];
    };
    const fill = luminance(getComputedStyle(label).fill);
    const background = luminance(getComputedStyle(stage).backgroundColor);
    return { background, ratio: (Math.max(fill, background) + 0.05) / (Math.min(fill, background) + 0.05) };
  })()`);
  if (contrast.background > 0.1) throw new Error("The sequence contrast check did not use the dark theme");
  if (contrast.ratio < 4.5) throw new Error("The dark sequence label contrast is " + contrast.ratio.toFixed(2) + ", below 4.5");
  if (await evaluate(tab, `document.querySelector('.doc-diagram a[href*="diagram=stock-recheck"]') !== null`)) {
    throw new Error("The generated Flows document still rendered a redundant Open diagram link");
  }
  await navigate(tab, input.origin + "/views?view=architecture&diagram=services");
  if ((await until(tab, `document.querySelector('main[data-section="architecture"] g.groups > g.group > text') !== null`)).timed_out) {
    throw new Error("The Architecture Services view did not render its system boundary label");
  }
  const boundaryContrast = await evaluate(tab, `(() => {
    const stage = document.querySelector('main[data-section="architecture"] .ui-design-diagram-stage');
    const label = stage.querySelector('g.groups > g.group > text');
    const luminance = (color) => {
      const rgb = color.match(/[0-9]+/g).slice(0, 3).map(Number).map((byte) => {
        const channel = byte / 255;
        return channel <= 0.04045 ? channel / 12.92 : ((channel + 0.055) / 1.055) ** 2.4;
      });
      return 0.2126 * rgb[0] + 0.7152 * rgb[1] + 0.0722 * rgb[2];
    };
    const fill = luminance(getComputedStyle(label).fill);
    const background = luminance(getComputedStyle(stage).backgroundColor);
    return { background, ratio: (Math.max(fill, background) + 0.05) / (Math.min(fill, background) + 0.05) };
  })()`);
  if (boundaryContrast.background > 0.1) throw new Error("The boundary contrast check did not use the dark theme");
  if (boundaryContrast.ratio < 4.5) throw new Error("The dark boundary label contrast is " + boundaryContrast.ratio.toFixed(2) + ", below 4.5");
  await navigate(tab, input.origin + "/views?view=architecture&diagram=stock-recheck");
  if ((await until(tab, `new URL(location.href).searchParams.get("diagram") === "stock-recheck" &&
    document.querySelector('main[data-section="architecture"] figure[aria-label="Stock changed"] .mdl-zoom') !== null`)).timed_out) {
    throw new Error("The Architecture view did not open the exact evaluated branch with a readable name");
  }
  const readableStep = await evaluate(tab, `(() => {
    const frame = document.querySelector('.ui-design-diagram-stage').getBoundingClientRect();
    const step = document.querySelector('.ui-design-diagram-stage g.edge text[data-field=label]');
    const glyph = step.querySelector('tspan') ?? step;
    const matrix = glyph.getScreenCTM();
    const box = step.getBoundingClientRect();
    return {
      pixels: Number.parseFloat(getComputedStyle(glyph).fontSize) * Math.hypot(matrix.c, matrix.d),
      visible: box.left >= frame.left && box.right <= frame.right && box.top >= frame.top && box.bottom <= frame.bottom,
    };
  })()`);
  if (!readableStep.visible || readableStep.pixels < 12) {
    throw new Error("The evaluated branch did not open with its first step readable: " + JSON.stringify(readableStep));
  }
  await navigate(tab, input.origin + "/views?view=document&file=docs%2Fdesign%2Fflows.md&section=stock-changed&format=markdown");
  if ((await until(tab, `document.activeElement?.id === "design-section-stock-changed" &&
    document.querySelector('.doc-markdown-source').textContent.includes("![Stock changed](diagrams/stock-recheck.svg)") &&
    !document.querySelector('textarea[aria-label="Authored Markdown"]')`)).timed_out) {
    throw new Error("The generated branch did not reopen at its read-only Markdown section");
  }
  await dt.send("Target.closeTarget", { targetId: tab.targetId });
}

// checkLandscapePicker opens an authored Landscape and returns to Services
// through the real picker while the embedded viewer renders each drawing.
async function checkLandscapePicker(tab, captureDirectory) {
  const picker = `document.querySelector('button[aria-label="Architecture view"]')`;
  const viewports = BRIEF_VIEWPORTS.filter(([width]) => [1920, 1440, 1280, 390].includes(width));
  const choose = async (title, key, node) => {
    const option = `Array.from(document.querySelectorAll('[role=option]'))
      .find(item => item.textContent.trim() === ${JSON.stringify(title)})`;
    const open = async () => {
      if (await evaluate(tab, `Boolean(${option})`)) return;
      if ((await until(tab, `Boolean(${picker})`)).timed_out) throw new Error("Architecture view picker did not appear");
      await evaluate(tab, `${picker}.focus()`);
      await tab.dt.send("Input.dispatchKeyEvent", {
        type: "keyDown", key: "Enter", code: "Enter", windowsVirtualKeyCode: 13,
      }, tab.sessionId);
      if ((await until(tab, `Boolean(${option})`)).timed_out) throw new Error("Architecture view picker omitted " + title);
    };
    if (key === "landscape" && captureDirectory) {
      await captureBriefScreens(tab, captureDirectory, "architecture-view-picker", async () => {
        await open();
        if ((await until(tab, `document.querySelector('.ui-select-content[data-state="open"]')?.getAnimations()
          .every(animation => animation.playState === "finished")`)).timed_out) {
          throw new Error("The Architecture view picker did not settle for capture");
        }
      }, viewports);
    }
    await open();
    await evaluate(tab, `${option}.click()`);
    const drawn = `new URL(location.href).searchParams.get("diagram") === ${JSON.stringify(key)} &&
      Array.from(document.querySelectorAll("figure svg g.node")).some(node => node.textContent.includes(${JSON.stringify(node)}))`;
    if ((await until(tab, drawn)).timed_out) throw new Error("Architecture did not draw " + title);
  };

  await choose("Order landscape", "landscape", "Customer");
  const arrange = `Array.from(document.querySelectorAll('.arch-toolbar button'))
    .find(button => button.textContent.trim() === "Arrange layout")`;
  if ((await until(tab, `Boolean(${arrange})`)).timed_out) throw new Error("The Landscape offered no layout editor");
  await evaluate(tab, `${arrange}.click()`);
  if ((await until(tab, `Boolean(document.querySelector('.arch-toolbar button[aria-pressed="true"]') &&
      document.querySelector('figure[aria-label="Order landscape"] svg g.node'))`)).timed_out) {
    throw new Error("The Landscape did not open for layout editing");
  }
  await captureBriefScreens(tab, captureDirectory, "architecture-landscape", null, viewports);
  await checkArrangementUndo(tab, captureDirectory);
  if (captureDirectory) {
    await tab.dt.send("Emulation.setEmulatedMedia", { features: [] }, tab.sessionId);
  }
  await choose("Services", "services", "Order intake");
}

// checkArrangementUndo moves a real node. A second saved arrangement makes the
// arrangement picker available, just as with an independent draft in another tab.
async function checkArrangementUndo(tab, directory) {
  await setViewport(tab, 1440, 900);
  const node = `document.querySelector('figure[aria-label="Order landscape"] svg g.node')`;
  const spot = await until(tab, `(() => {
    const item = ${node};
    item?.closest('figure')?.scrollIntoView({ block: 'center' });
    const bounds = item?.getBoundingClientRect();
    if (!bounds) return null;
    const x = bounds.x + bounds.width / 2, y = bounds.y + bounds.height / 2;
    return item.contains(document.elementFromPoint(x, y)) ? { x, y } : null;
  })()`);
  if (spot.timed_out) throw new Error("The landscape node could not be dragged");
  const { x, y } = spot.value;
  for (const [type, dx, dy, buttons] of [["mousePressed", 0, 0, 1], ["mouseMoved", 18, 9, 1],
    ["mouseMoved", 36, 18, 1], ["mouseReleased", 36, 18, 0]]) {
    await tab.dt.send("Input.dispatchMouseEvent", {
      type, x: x + dx, y: y + dy, button: type === "mouseMoved" ? "none" : "left", buttons, clickCount: 1,
    }, tab.sessionId);
  }
  const original = await until(tab, `Object.keys(localStorage).find(key => key.includes('diagram-layout-v2:') && key.includes('landscape')) ?? null`);
  if (original.timed_out) throw new Error("Moving the landscape node did not save an arrangement");
  const key = JSON.stringify(original.value);
  await evaluate(tab, `(() => {
    const key = ${key};
    const start = key.indexOf('diagram-layout-v2:') + 'diagram-layout-v2:'.length;
    const [commit, view] = JSON.parse(key.slice(start));
    const other = key.slice(0, start) + JSON.stringify([commit, view, crypto.randomUUID()]);
    const raw = localStorage.getItem(key);
    window.undoReviewArrangement = { other, raw };
    localStorage.setItem(other, raw);
    window.dispatchEvent(new StorageEvent('storage', { key: other, newValue: raw }));
  })()`);
  const button = (label) => `Array.from(document.querySelectorAll('.arch-toolbar button'))
    .find(button => button.textContent.trim() === ${JSON.stringify(label)})`;
  const discard = button("Discard my arrangement");
  const undo = button("Undo");
  const save = button("Save layout");
  await waitOrFail(tab, `Boolean(${discard})`, "The second arrangement did not make Discard available");
  await evaluate(tab, `(${discard}).focus(), (${discard}).click()`);
  await waitOrFail(tab, `Boolean(${undo}) && document.activeElement === (${undo}) && !(${save}) && localStorage.getItem(${key}) === null`,
    "Discard did not return to the saved layout and focus Undo in the toolbar");
  const sizes = [[1440, 900, "desktop"], [390, 844, "phone"]];
  const prepare = () => evaluate(tab, `(() => {
    document.querySelector('figure[aria-label="Order landscape"] [aria-label="Show the whole diagram"]')?.click();
    document.querySelector('.arch-toolbar').scrollIntoView({ block: 'nearest' });
    return new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))));
  })()`);
  await captureBriefScreens(tab, directory, "arrangement-before-undo", prepare, sizes);
  await setViewport(tab, 1440, 900);
  await evaluate(tab, `(${undo}).click()`);
  await waitOrFail(tab, `Boolean(${save}) && document.activeElement === (${save}) &&
    localStorage.getItem(${key}) === window.undoReviewArrangement.raw`, "Undo did not restore the exact arrangement and focus Save layout");
  await captureBriefScreens(tab, directory, "arrangement-after-undo", prepare, sizes);
  await setViewport(tab, 1440, 900);
  await evaluate(tab, `(${discard}).click(), localStorage.removeItem(window.undoReviewArrangement.other)`);
}

// checkArchitectRecoveryAndDiagramShelf verifies Show details stays clickable
// above the folded Agents bar on a short 430x932 viewport, then opens the single
// recovery control and clicks diagram details with the activity sheet still expanded at 390px.
async function checkArchitectRecoveryAndDiagramShelf(tab) {
  const openDetailsAbove = async (surface, label) => {
    const shelf = await until(tab, `(() => {
      const bar = ${surface};
      const shelf = document.querySelector(".diagram-card-shelf");
      const button = shelf?.querySelector("button");
      if (!bar || !shelf || !button) return null;
      const barRect = bar.getBoundingClientRect();
      const bounds = button.getBoundingClientRect();
      const x = bounds.left + bounds.width / 2;
      const y = bounds.top + bounds.height / 2;
      if (Math.abs(window.innerHeight - barRect.bottom) > 1 ||
          shelf.getBoundingClientRect().bottom > barRect.top + 1 ||
          !button.contains(document.elementFromPoint(x, y))) return null;
      return { x, y };
    })()`);
    if (shelf.timed_out) throw new Error(`Show details did not stay clickable above ${label}`);
    for (const type of ["mousePressed", "mouseReleased"]) {
      await tab.dt.send("Input.dispatchMouseEvent", { ...shelf.value, type, button: "left", clickCount: 1 }, tab.sessionId);
    }
    if ((await until(tab, `(() => {
      const sheet = document.querySelector('.diagram-card-panel[data-state="open"]');
      const bar = ${surface};
      // A sheet that is still sliding in can pass the panel's edge on its way.
      return Boolean(sheet && bar && sheet.getAnimations().length === 0 &&
        sheet.getBoundingClientRect().bottom <= bar.getBoundingClientRect().top + 1);
    })()`)).timed_out) {
      throw new Error(`The selected diagram item's sheet did not open above ${label}`);
    }
  };

  await setViewport(tab, 430, 932, true);
  const node = await until(tab, `(() => {
    const item = document.querySelector("figure svg g[data-node], figure svg g.node");
    if (!item) return null;
    const bounds = item.getBoundingClientRect();
    return { x: bounds.left + bounds.width / 2, y: bounds.top + bounds.height / 2 };
  })()`);
  if (node.timed_out) throw new Error("The phone diagram did not show a selectable node");
  for (const type of ["mousePressed", "mouseReleased"]) {
    await tab.dt.send("Input.dispatchMouseEvent", { ...node.value, type, button: "left", clickCount: 1 }, tab.sessionId);
  }
  await openDetailsAbove(`document.querySelector(".workspace-activity-panel")`, "the folded Agents bar at 430x932");
  await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27 }, tab.sessionId);
  if ((await until(tab, `document.querySelector('.diagram-card-panel[data-state="open"]') === null &&
    document.querySelector('.diagram-card-shelf') !== null`)).timed_out) {
    throw new Error("Escape did not return from the sheet to Show details at 430x932");
  }
  await setViewport(tab, 390, 844, true);

  const panel = `document.querySelector("#highbay-agents[data-state=open][data-tab=activity]")`;
  await evaluate(tab, `document.getElementById("highbay-agents-toggle")?.click(), true`);
  if ((await until(tab, `(() => {
    const roles = Array.from((${panel})?.querySelectorAll(".activity-panel-role-title strong") ?? [], node => node.textContent.trim());
    return roles.includes("Architect") && roles.includes("Skeptic") && roles.indexOf("Skeptic") < roles.indexOf("Architect");
  })()`)).timed_out) {
    throw new Error("The activity panel did not keep the working Skeptic above the stopped Architect");
  }
  await evaluate(tab, `document.getElementById("highbay-needs-you-toggle")?.click(), true`);
  const recoveryRow = `Array.from(document.querySelectorAll('#highbay-needs-you-tray [data-kind="error"]'))
    .find((row) => row.querySelector("strong")?.textContent.trim() === "Architect")`;
  if ((await until(tab, `(${recoveryRow}) !== undefined`)).timed_out) {
    throw new Error("Needs you did not show the stopped Architect");
  }
  const recoveryButtons = `Array.from(document.querySelectorAll("button")).filter((button) =>
    !button.disabled && button.getClientRects().length > 0 && /^(Start|Restart)( Architect)?$/.test(button.textContent.trim()))`;
  const buttonCount = await evaluate(tab, `(${recoveryButtons}).length`);
  const panelOwnsRecovery = await evaluate(tab, `(${recoveryButtons}).every((button) => (${panel})?.contains(button))`);
  if (buttonCount !== 1 || !panelOwnsRecovery) {
    throw new Error(`Expected exactly one enabled Architect recovery action in Activity, found ${buttonCount} action(s), panel-owned=${panelOwnsRecovery}`);
  }
  await evaluate(tab, `(${recoveryRow}).querySelector("button")?.click(), true`);
  if ((await until(tab, `(${recoveryButtons}).length === 1 &&
    document.activeElement === (${recoveryButtons})[0] && document.activeElement.hasAttribute("data-activity-recovery")`)).timed_out) {
    throw new Error("Open activity did not focus the only Architect recovery action");
  }

  await openDetailsAbove(panel, "the activity panel at 390px");
  // When Agents opens over the details on a shorter phone, they still show two
  // lines of text and Close.
  await evaluate(tab, `document.getElementById("highbay-dock-close")?.click(), true`);
  if ((await until(tab, `(${panel}) === null`)).timed_out) throw new Error("The activity panel did not close at 390px");
  await setViewport(tab, 390, 667, true);
  await evaluate(tab, `document.getElementById("highbay-agents-toggle")?.click(), true`);
  if ((await until(tab, `(() => {
    const agents = ${panel};
    const sheet = document.querySelector('.diagram-card-panel[data-state="open"]');
    if (!agents || !sheet || agents.getAnimations().length + sheet.getAnimations().length > 0) return false;
    const text = sheet.querySelector(".diagram-card-content").getBoundingClientRect();
    const close = sheet.querySelector('[aria-label="Close diagram details"]');
    const bounds = close.getBoundingClientRect();
    return Boolean(text.height >= 40 && text.bottom <= agents.getBoundingClientRect().top + 1 &&
      close.contains(document.elementFromPoint(bounds.left + bounds.width / 2, bounds.top + bounds.height / 2)));
  })()`)).timed_out) {
    throw new Error("The diagram details did not keep two lines of text and Close above the activity panel at 390x667");
  }

  // The first whole line stays at the top while Agents closes and opens again,
  // although the details move, change their height and pin their heading.
  const details = `document.querySelector('.diagram-card-panel[data-state="open"] .diagram-card-content')`;
  const lineTop = `(window.highbayDetailsLine.getBoundingClientRect().top - (${details}).getBoundingClientRect().top)`;
  const read = await evaluate(tab, `(() => {
    const text = ${details};
    const description = text.querySelector(".diagram-card-heading")?.nextElementSibling?.firstChild;
    if (!(description instanceof Text)) return null;
    const line = window.highbayDetailsLine = document.createRange();
    line.setStart(description, 0);
    line.setEnd(description, 1);
    const start = line.getBoundingClientRect();
    // Leave the description's first lines above the details, and cut none.
    while (line.endOffset < description.length && line.getBoundingClientRect().top < start.top + 2 * start.height) {
      line.setEnd(description, line.endOffset + 1);
      line.setStart(description, line.endOffset - 1);
    }
    text.scrollTop += ${lineTop};
    return new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve({
      top: ${lineTop}, words: description.data.slice(line.startOffset, line.startOffset + 30),
    }))));
  })()`);
  if (read === null) throw new Error("The diagram details had no scrolled text to read at 390x667");
  for (const [button, open] of [["highbay-dock-close", false], ["highbay-agents-toggle", true]]) {
    await evaluate(tab, `document.getElementById("${button}")?.click(), true`);
    // The details take the diagram's place only while Agents is open.
    if ((await until(tab, `((${panel}) !== null) === ${open} && (${details}).scrollHeight > (${details}).clientHeight + 1 &&
      ((${details}).closest("figure").dataset.detailsLayout === "instead") === ${open} &&
      (${details}).closest(".diagram-card-panel").getAnimations().length === 0`)).timed_out) {
      throw new Error(`The diagram details did not change their place when the activity panel ${open ? "opened" : "closed"} at 390x667`);
    }
    const now = await evaluate(tab, `new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve(${lineTop}))))`);
    if (Math.abs(now - read.top) > 1) {
      throw new Error(`"${read.words}" moved from ${read.top}px to ${now}px when the activity panel ${open ? "opened" : "closed"} at 390x667`);
    }
  }
}

// checkCenteredModalSelectMotion verifies that a Radix Select inside a centered
// ModalDialog stays aligned with its trigger when opened during controlled
// entrance-animation progress and after settling, in both bottom and top-flip
// placements and under reduced motion, while preserving Escape, focus return,
// and outside-click dismissal.
async function checkCenteredModalSelectMotion(tab, dt, changeID) {
  const scope = await evaluate(tab, `fetch('/project/browser-session', { headers: { Authorization: ${JSON.stringify(tab.session)} } })
    .then(response => response.headers.get('Highbay-Draft-Scope') ?? '')`);
  if (!scope) throw new Error("Could not read Highbay-Draft-Scope for centered modal Select check");
  const keys = Array.from({ length: 5 }, (_, index) =>
    `highbay.${scope}.design-note:${changeID}:outcome ${index + 1}`);
  const draftsButton = `Array.from(document.querySelectorAll('main button'))
    .find(button => button.textContent.trim() === 'Earlier correction drafts')`;
  const press = async (key, code, keyCode) => {
    await dt.send("Input.dispatchKeyEvent", { type: "keyDown", key, code, windowsVirtualKeyCode: keyCode }, tab.sessionId);
    await dt.send("Input.dispatchKeyEvent", { type: "keyUp", key, code, windowsVirtualKeyCode: keyCode }, tab.sessionId);
  };
  const measureMenu = () => evaluate(tab, `(() => {
    const dialog = document.querySelector('dialog[open]');
    const trigger = dialog?.querySelector('[role="combobox"]');
    const wrapper = document.querySelector('[data-radix-popper-content-wrapper]');
    const content = wrapper?.querySelector('.ui-select-content');
    if (!dialog || !trigger || !wrapper) return null;
    const tr = trigger.getBoundingClientRect();
    const wr = wrapper.getBoundingClientRect();
    const side = content?.getAttribute('data-side');
    return {
      side,
      dxLeft: Math.round((wr.left - tr.left) * 10) / 10,
      dyGap: side === 'top'
        ? Math.round((tr.top - wr.bottom) * 10) / 10
        : Math.round((wr.top - tr.bottom) * 10) / 10,
      dialogTransform: getComputedStyle(dialog).transform,
      wrapperTransform: wrapper.style.transform,
    };
  })()`);
  const assertAligned = (label, expectedSide, state) => {
    if (!state || state.side !== expectedSide || Math.abs(state.dxLeft) > 2 || Math.abs(state.dyGap - 5) > 2) {
      throw new Error(`Centered modal Select misaligned (${label}): ${JSON.stringify(state)}`);
    }
  };
  try {
    await evaluate(tab, `(() => {
      for (const [index, key] of ${JSON.stringify(keys)}.entries()) {
        localStorage.setItem(key, 'Earlier draft ' + (index + 1) + ' wording.');
      }
      return true;
    })()`);
    await reload(tab);
    if ((await until(tab, `Boolean(${draftsButton})`)).timed_out) {
      throw new Error("Earlier correction drafts button did not appear for modal Select motion check");
    }
    for (const scenario of [
      { label: "bottom", forceTopFlip: false, reducedMotion: false, expectedSide: "bottom" },
      { label: "top-flip", forceTopFlip: true, reducedMotion: false, expectedSide: "top" },
      { label: "reduced-motion", forceTopFlip: false, reducedMotion: true, expectedSide: "bottom" },
    ]) {
      await dt.send("Emulation.setEmulatedMedia", {
        features: [{ name: "prefers-reduced-motion", value: scenario.reducedMotion ? "reduce" : "no-preference" }],
      }, tab.sessionId);
      await evaluate(tab, `(async () => {
        const opener = ${draftsButton};
        opener.focus();
        opener.click();
        await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
        const dialog = document.querySelector('dialog[open]');
        if (dialog) {
          dialog.style.marginTop = ${scenario.forceTopFlip ? "'auto'" : "''"};
          dialog.style.marginBottom = ${scenario.forceTopFlip ? "'24px'" : "''"};
          for (const animation of dialog.getAnimations({ subtree: true })) {
            if (!Number.isFinite(animation.effect?.getComputedTiming().endTime)) continue;
            animation.pause();
            animation.currentTime = 165;
          }
        }
        return true;
      })()`);
      if ((await until(tab, `document.querySelector('dialog[open] [role="combobox"]') !== null`)).timed_out) {
        throw new Error(`Centered modal Select did not open (${scenario.label})`);
      }
      await evaluate(tab, `document.querySelector('dialog[open] [role="combobox"]').focus(), true`);
      await press("Enter", "Enter", 13);
      if ((await until(tab, `document.querySelector('[data-radix-popper-content-wrapper] .ui-select-content') !== null`)).timed_out) {
        throw new Error(`Centered modal Select menu did not open (${scenario.label})`);
      }
      assertAligned(`${scenario.label}:paused`, scenario.expectedSide, await measureMenu());
      await evaluate(tab, `(async () => {
        const dialog = document.querySelector('dialog[open]');
        for (const animation of dialog?.getAnimations({ subtree: true }) ?? []) {
          if (Number.isFinite(animation.effect?.getComputedTiming().endTime)) animation.finish();
        }
        await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
        return true;
      })()`);
      assertAligned(`${scenario.label}:settled`, scenario.expectedSide, await measureMenu());
      await press("Escape", "Escape", 27);
      if ((await until(tab, `document.querySelector('[data-radix-popper-content-wrapper]') === null &&
          document.querySelector('dialog[open]') !== null &&
          document.activeElement?.getAttribute('role') === 'combobox'`)).timed_out) {
        throw new Error(`Escape did not close only the Select menu and return focus to combobox (${scenario.label})`);
      }
      const outside = await evaluate(tab, `(() => {
        const rect = document.querySelector('dialog[open]').getBoundingClientRect();
        return { x: Math.max(8, Math.round(rect.left / 2)), y: Math.max(8, Math.round(rect.top / 2)) };
      })()`);
      await dt.send("Input.dispatchMouseEvent", { type: "mousePressed", x: outside.x, y: outside.y, button: "left", clickCount: 1 }, tab.sessionId);
      await dt.send("Input.dispatchMouseEvent", { type: "mouseReleased", x: outside.x, y: outside.y, button: "left", clickCount: 1 }, tab.sessionId);
      if ((await until(tab, `document.querySelector('dialog[open]') === null && document.activeElement === (${draftsButton})`)).timed_out) {
        throw new Error(`Outside click did not close the modal and restore focus to its opener (${scenario.label})`);
      }
      await evaluate(tab, `for (const animation of document.getAnimations()) {
        if (Number.isFinite(animation.effect?.getComputedTiming().endTime)) animation.finish();
      } true`);
    }
  } finally {
    await dt.send("Emulation.setEmulatedMedia", {
      features: [{ name: "prefers-reduced-motion", value: "no-preference" }],
    }, tab.sessionId);
    await evaluate(tab, `(() => {
      for (const key of ${JSON.stringify(keys)}) localStorage.removeItem(key);
      return true;
    })()`);
    await reload(tab);
    if ((await until(tab, `document.querySelector('main button[aria-label="Request a change to system scope"]') !== null && !(${draftsButton})`)).timed_out) {
      throw new Error("Brief page did not finish reloading after centered modal Select motion check");
    }
  }
}

// runFirstBriefScenario opens a new project and uses the actual browser form
// to submit a file. The Architect uses the separate authenticated read.
async function runFirstBriefScenario(dt, input, facts) {
  const tab = await openTab(dt);
  await setViewport(tab, 1440, 900);
  await navigate(tab, input.origin + "/views#link=" + input.link);
  const empty = await until(tab,
    "document.querySelector('main h1')?.textContent === 'What do you want to build?' && document.querySelector('[data-brief-form] button[type=submit]').disabled");
  for (const theme of ["light", "dark"]) {
    await tab.dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: theme }] }, tab.sessionId);
    const contrast = await evaluate(tab, `(() => {
      const style = getComputedStyle(document.querySelector('.brief-submit button[type="submit"]'));
      const luminance = (rgb) => rgb.match(/\\d+/g).map((byte, index) => {
        const channel = Number(byte) / 255;
        const linear = channel <= 0.04045 ? channel / 12.92 : ((channel + 0.055) / 1.055) ** 2.4;
        return linear * [0.2126, 0.7152, 0.0722][index];
      }).reduce((total, part) => total + part, 0);
      const values = [luminance(style.color), luminance(style.backgroundColor)];
      return (Math.max(...values) + 0.05) / (Math.min(...values) + 0.05);
    })()`);
    if (!(contrast >= 4.5)) throw new Error("The disabled brief action had low contrast in " + theme + " mode: " + contrast);
  }
  await checkAttachmentButtonAtRest(tab, "[data-brief-form]");
  for (const [width, height] of BRIEF_VIEWPORTS) {
    await setViewport(tab, width, height, width <= 390);
    const fits = await evaluate(tab, `(() => {
      const field = document.querySelector('textarea[name=brief]');
      const style = getComputedStyle(field);
      const hint = getComputedStyle(field, "::placeholder");
      const context = document.createElement("canvas").getContext("2d");
      context.font = hint.fontStyle + " " + hint.fontWeight + " " + hint.fontSize + " " + hint.fontFamily;
      context.letterSpacing = hint.letterSpacing;
      const available = field.clientWidth - parseFloat(style.paddingInlineStart) - parseFloat(style.paddingInlineEnd);
      return !field.placeholder.includes("\\n") && context.measureText(field.placeholder).width <= available;
    })()`);
    if (!fits) throw new Error("The brief placeholder cannot fit on one line at " + width + "px");
  }
  await captureBriefScreens(tab, input.capture_directory, "cold-start");
  const designAgentsButton = `Array.from(document.querySelectorAll('[data-brief-form] button')).find((button) =>
    button.textContent.trim() === "Design agents")`;
  if ((await until(tab, designAgentsButton + " != null")).timed_out) throw new Error("Design agent settings were not available");
  const catalogReads = () => tab.requests.filter(({ url }) => new URL(url).pathname === "/team/agent-options");
  const draft = "Show warehouse staff which parcels arrive today.";
  const field = "document.querySelector('textarea[name=brief]')";
  await evaluate(tab, `(${field}).focus(), true`);
  await tab.dt.send("Input.insertText", { text: draft }, tab.sessionId);
  const enabledDraft = `(${field})?.value === ${JSON.stringify(draft)} &&
    (${field}).form.querySelector('button[type=submit]').disabled === false`;
  if ((await until(tab, enabledDraft)).timed_out) throw new Error("Installed agents did not enable the draft");
  const reopenStarted = performance.now();
  await reload(tab);
  if ((await until(tab, enabledDraft)).timed_out || catalogReads().length !== 0) {
    throw new Error("Reopening Work did not enable the same draft without requesting the model catalog");
  }
  if (input.capture_directory) {
    fs.writeFileSync(path.join(input.capture_directory, "work-action-reopen.json"),
      JSON.stringify({ elapsed_ms: Math.round(performance.now() - reopenStarted), catalog_requests: catalogReads().length }) + "\n");
  }
  await evaluate(tab, `(() => {
    const editor = ${field};
    editor.focus();
    editor.setSelectionRange(0, editor.value.length);
    return true;
  })()`);
  for (const type of ["keyDown", "keyUp"]) {
    await tab.dt.send("Input.dispatchKeyEvent", {
      type, key: "Backspace", code: "Backspace", windowsVirtualKeyCode: 8,
    }, tab.sessionId);
  }
  if ((await until(tab, `(${field})?.value === ''`)).timed_out) throw new Error("The draft did not clear");
  await evaluate(tab, `(${designAgentsButton}).focus(), true`);
  await pressEnter(tab);
  const designAgentsMenu = `document.querySelector('[role=dialog][aria-label="Design agents"]')`;
  if ((await until(tab, `(${designAgentsMenu})?.querySelector('.model-picker') != null`)).timed_out ||
      catalogReads().filter(({ status }) => status === 200).length !== 1) {
    throw new Error("Opening Design agent settings did not read the model catalog once");
  }
  const pickerFields = `(${designAgentsMenu}).querySelector('.models-controls')`;
  if (await evaluate(tab, `document.activeElement === ${pickerFields}`)) {
    for (const type of ["keyDown", "keyUp"]) {
      await tab.dt.send("Input.dispatchKeyEvent", {
        type, key: "Tab", code: "Tab", windowsVirtualKeyCode: 9,
      }, tab.sessionId);
    }
  }
  if (!await evaluate(tab, `document.activeElement === (${pickerFields}).querySelector('.model-picker button')`)) {
    throw new Error("The first Tab into the loaded picker did not reach its first model");
  }
  if (await evaluate(tab, `!!(${designAgentsMenu})?.querySelector('.model-permissions') ||
    /Permission (prompts|settings)/.test(document.querySelector('.model-launch')?.textContent ?? '')`)) {
    throw new Error("Discover showed permission settings outside Models");
  }
  await captureBriefScreens(tab, input.capture_directory, "brief-design-agents");
  await evaluate(tab, `(${designAgentsButton}).click(), true`);
  if ((await until(tab, `!document.querySelector('[role=dialog][aria-label="Design agents"]') &&
    document.activeElement === (${designAgentsButton})`)).timed_out) {
    throw new Error("Design agent settings did not close and retain focus on their button");
  }
  await evaluate(tab, `(${designAgentsButton}).click(), true`);
  const launchModels = `Array.from(document.querySelectorAll('[aria-label="Design agents"] button'))
    .find((button) => button.textContent.trim() === "Models")`;
  if ((await until(tab, launchModels + " != null")).timed_out) throw new Error("Design agent settings did not link to Models");
  await evaluate(tab, `(${launchModels}).focus(), (${launchModels}).click(), true`);
  const modelsFocused = `document.querySelector('#highbay-agents-models[open]')?.contains(document.activeElement) && !(${designAgentsMenu})`;
  if ((await until(tab, modelsFocused)).timed_out) {
    throw new Error("The Models shortcut did not close launch settings and focus the Models dialog");
  }
  const modelsPanel = `document.querySelector("#highbay-agents-models[open] .models-controls")`;
  const architectChoice = `${modelsPanel}?.querySelector('.model-control-row[aria-label="Architect"] .model-picker')`;
  const startArchitect = `Array.from(${modelsPanel}?.querySelectorAll("button") ?? [])
    .find(button => button.textContent.trim() === "Start Architect")`;
  const checkInstalledAgents = `Array.from(${modelsPanel}?.querySelectorAll("button") ?? [])
    .find(button => button.textContent.trim() === "Check installed agents")`;
  const hasCodex = `${architectChoice}?.textContent.includes("Codex")`;
  const unchecked = `${modelsPanel}?.textContent.includes("Couldn’t check launch options for Codex.")`;
  const architectPermissions = `${modelsPanel}?.querySelector('[aria-label="Architect: Skip permission prompts"]')`;
  if ((await until(tab, `(${hasCodex}) && (${unchecked}) && !(${startArchitect})?.disabled && !!(${startArchitect})`)).timed_out) {
    throw new Error("Models must keep Codex selected and explain the unavailable options");
  }
  const architectStatus = `${modelsPanel}?.querySelector('[aria-label="Architect"] .model-status')?.textContent`;
  if (!await evaluate(tab, `${architectStatus} === "Not started"`)) {
    throw new Error("Models called an Architect without a prior launch idle");
  }
  if (!(await evaluate(tab, `(${architectPermissions})?.checked === true`))) {
    throw new Error("Models hid the saved choice when its launch options could not be read");
  }
  await evaluate(tab, `(${startArchitect}).click(), true`);
  const retryMessage = `(${startArchitect})?.closest('.model-pending-line')?.querySelector('[role="alert"]')?.textContent
    .includes("Couldn't start Architect. Codex did not respond when Highbay checked its launch options. Try again.")`;
  if ((await until(tab, `(${retryMessage}) && (${hasCodex}) && (${startArchitect})?.disabled === false`)).timed_out) {
    throw new Error("A failed Start must give its cause beside Start Architect and leave the role ready to retry");
  }
  if (await evaluate(tab, `${modelsPanel}?.querySelectorAll('[role="alert"]').length !== 1`)) {
    throw new Error("Models repeated the failed Start outside its control");
  }
  if (!await evaluate(tab, `${modelsPanel}?.querySelector('.models-discovery')?.textContent.includes("Couldn’t check launch options for Codex.")`)) {
    throw new Error("Models did not place the option check next to Check installed agents");
  }
  await setViewport(tab, 320, 844, true);
  const discoveryGeometry = `(() => {
    const button = ${checkInstalledAgents};
    const buttonBounds = button?.getBoundingClientRect();
    const panelBounds = (${modelsPanel})?.getBoundingClientRect();
    return {
      viewport: innerWidth,
      variant: button?.dataset.variant,
      scrollWidth: button?.scrollWidth,
      clientWidth: button?.clientWidth,
      left: buttonBounds?.left,
      right: buttonBounds?.right,
      panelLeft: panelBounds?.left,
      panelRight: panelBounds?.right,
    };
  })()`;
  const discoveryFits = await until(tab, `(() => {
    const geometry = ${discoveryGeometry};
    return geometry.viewport === 320 && geometry.variant === "secondary" &&
      geometry.clientWidth > 0 && geometry.scrollWidth <= geometry.clientWidth &&
      geometry.left >= 0 && geometry.right <= geometry.viewport;
  })()`);
  if (discoveryFits.timed_out) {
    throw new Error("Check installed agents did not fit the 320px Models panel: " +
      JSON.stringify(await evaluate(tab, discoveryGeometry)));
  }
  await setViewport(tab, 1440, 900);
  await captureBriefScreens(tab, input.capture_directory, "models-options-unavailable");
  await evaluate(tab, `(${checkInstalledAgents}).click(), true`);
  if ((await until(tab, `(${hasCodex}) && !(${unchecked}) && (${retryMessage}) && !(${startArchitect})?.disabled`)).timed_out) {
    throw new Error("Refreshing Models must clear discovery feedback and leave the failed Start beside its retry");
  }
  await captureBriefScreens(tab, input.capture_directory, "models-options-recovered");
  const saveArchitectChoice = async (client) => {
    const savesChoice = (request) => request.method === "PUT" && request.url.endsWith("/team/roles/guide/choice");
    const count = tab.requests.filter(savesChoice).length;
    await evaluate(tab, `(${architectChoice}).querySelector("button").click(), true`);
    const option = `document.querySelector('[role=group][aria-label=${JSON.stringify(client)}] [role=option]')`;
    if ((await until(tab, `Boolean(${option})`)).timed_out) throw new Error(`Models did not offer ${client}`);
    await evaluate(tab, `${option}.click(), true`);
    if (!await settle(tab, savesChoice, count + 1) || tab.requests.filter(savesChoice).at(-1).status !== 204) {
      throw new Error(`Models did not save ${client}`);
    }
  };
  const closeModels = "document.getElementById('highbay-agents-models-close').click(), true";
  await saveArchitectChoice("Claude Code");
  // Unattended was saved for Codex. Claude Code supports the mode, but that
  // permission does not carry over; switching back to Codex below restores it.
  if ((await until(tab, `(${architectPermissions})?.checked === false`)).timed_out) {
    throw new Error("Models carried the Codex permission to Claude Code");
  }
  await captureBriefScreens(tab, input.capture_directory, "models-permission-switched-away");
  await evaluate(tab, closeModels);
  if ((await until(tab, `document.activeElement === (${designAgentsButton})`)).timed_out) {
    throw new Error("Closing Models did not return to the launch settings trigger");
  }
  await evaluate(tab, `(${designAgentsButton}).click(), true`);
  const briefArchitect = `document.querySelector('[role=dialog][aria-label="Design agents"] .model-control-row[aria-label="Architect"] .model-picker')`;
  const inherited = await until(tab, `${briefArchitect}?.textContent.includes("Claude Code")`);
  await captureBriefScreens(tab, input.capture_directory, "brief-saved-architect");
  if (inherited.timed_out) throw new Error("Design agents did not use the Architect saved in Models");
  await evaluate(tab, `(${launchModels}).focus(), (${launchModels}).click(), true`);
  if ((await until(tab, modelsFocused)).timed_out) throw new Error("Models did not reopen");
  await saveArchitectChoice("Codex");
  if ((await until(tab, `(${architectPermissions})?.checked === true`)).timed_out) {
    throw new Error("Switching back to Codex did not restore its saved permission");
  }
  await captureBriefScreens(tab, input.capture_directory, "models-permission-switched-back");
  // A Codex update can drop its unattended mode. The saved opt-in stays on,
  // and Models says the next start keeps the prompts.
  const reportPromptsKept = async (keeps) => {
    const response = await fetch(input.origin + "/__test/codex-keeps-prompts?keeps=" + keeps, { method: "POST" });
    if (!response.ok) throw new Error("Could not change the options the Codex fixture reports");
    if ((await until(tab, `Boolean(${checkInstalledAgents}) && !(${checkInstalledAgents}).disabled`)).timed_out) {
      throw new Error("Models did not finish the current check before it could check again.");
    }
    await evaluate(tab, `(${checkInstalledAgents}).click(), true`);
  };
  const promptsKept = `${modelsPanel}?.textContent.includes("Setting saved. Codex will still ask for permission.")`;
  await reportPromptsKept(true);
  if ((await until(tab, `(${promptsKept}) && (${architectPermissions})?.checked === true &&
      (${architectPermissions})?.disabled === false`)).timed_out) {
    throw new Error("Models did not keep the saved setting changeable and say that Codex will still ask for permission");
  }
  await captureBriefScreens(tab, input.capture_directory, "models-permission-prompts-kept");
  await reportPromptsKept(false);
  if ((await until(tab, `!(${promptsKept})`)).timed_out) throw new Error("Models kept the note after Codex reported its mode again");
  const savesPermissions = (request) => request.method === "PUT" && request.url.endsWith("/team/roles/guide/choice");
  for (const skip of [false, true, false]) {
    const count = tab.requests.filter(savesPermissions).length;
    if ((await until(tab, `(${architectPermissions})?.disabled === false && (${architectPermissions})?.checked === ${!skip}`)).timed_out) {
      throw new Error("The Architect’s permission preference was unavailable");
    }
    if (skip && !(await evaluate(tab, `(() => {
      const checkbox = (${architectPermissions});
      const effect = document.getElementById(checkbox?.getAttribute("aria-describedby"));
      const paragraphs = effect?.querySelectorAll("p");
      return effect?.getBoundingClientRect().height > 0 &&
        paragraphs?.[0]?.textContent === "Uses Codex’s permission settings." &&
        paragraphs?.[1]?.querySelector("strong")?.textContent === "When enabled" &&
        paragraphs[1].textContent.includes("runs commands without Codex sandboxing");
    })()`))) {
      throw new Error("Models did not distinguish current Codex settings from the effect of enabling the bypass");
    }
    await evaluate(tab, `(${architectPermissions}).click(), true`);
    if (!await settle(tab, savesPermissions, count + 1) || tab.requests.filter(savesPermissions).at(-1).status !== 204) {
      throw new Error("Models did not save the Architect’s permission preference");
    }
    if ((await until(tab, `(${architectPermissions})?.checked === ${skip}`)).timed_out) {
      throw new Error("Models did not reflect the saved permission preference");
    }
    if (skip && !(await evaluate(tab, `(() => {
      const checkbox = (${architectPermissions});
      const effect = document.getElementById(checkbox?.getAttribute("aria-describedby"));
      return effect?.textContent.includes("runs commands without Codex sandboxing") &&
        !effect.textContent.includes("Uses Codex’s permission settings.") &&
        effect.querySelector("strong") === null;
    })()`))) {
      throw new Error("Models did not show the active effect of the enabled choice");
    }
    await captureBriefScreens(tab, input.capture_directory, `models-permission-${skip ? "on" : "off"}`);
  }
  await evaluate(tab, closeModels);
  if ((await until(tab, `document.activeElement === (${designAgentsButton})`)).timed_out) {
    throw new Error("Closing Models after restoring the Architect did not return focus");
  }
  await evaluate(tab, `(${designAgentsButton}).click(), true`);
  if ((await until(tab, `${briefArchitect}?.textContent.includes("Codex")`)).timed_out) {
    throw new Error("Design agents did not show the restored Architect choice");
  }
  await evaluate(tab, `(${designAgentsButton}).click(), true`);
  await evaluate(tab, `(() => {
    const agents = document.getElementById("highbay-agents-toggle");
    agents.focus();
    agents.click();
    return true;
  })()`);
  const activityOpen = "document.querySelector('#highbay-agents[data-state=open][data-tab=activity]') !== null";
  if ((await until(tab, activityOpen)).timed_out) throw new Error("Agents did not open Activity");
  await evaluate(tab, `(${designAgentsButton}).click(), true`);
  await until(tab, launchModels + " != null");
  await evaluate(tab, `(${launchModels}).focus(), (${launchModels}).click(), true`);
  if ((await until(tab, modelsFocused)).timed_out) throw new Error("Models did not take focus with Activity open");
  if (!(await evaluate(tab, `(${architectPermissions})?.checked === false &&
      (${modelsPanel})?.textContent.includes('Uses Codex’s permission settings.')`))) {
    throw new Error("Reopening Models lost the Architect’s saved permission preference");
  }
  await evaluate(tab, "document.getElementById('highbay-agents-models-close').click(), true");
  if ((await until(tab, `${activityOpen} && document.activeElement === (${designAgentsButton})`)).timed_out) {
    throw new Error("Closing Models did not return to launch settings when Agents was already open");
  }
  await evaluate(tab, "document.getElementById('highbay-dock-close').click(), true");
  await setViewport(tab, 1440, 520);
  // Opening Activity can also come from the workspace while an editor holds focus.
  // The panel moves focus one frame after it opens, so the check waits two.
  await evaluate(tab, `document.querySelector('textarea[name=brief]').focus(),
    document.getElementById('highbay-agents-toggle').click(),
    new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve(true))))`);
  const visibleEditor = await until(tab, `(() => {
    const field = document.querySelector('textarea[name=brief]');
    const stage = field?.closest('main');
    if (!stage || !(${activityOpen}) || document.activeElement !== field) return false;
    return field.getBoundingClientRect().bottom <= stage.getBoundingClientRect().bottom + 1;
  })()`);
  if (visibleEditor.timed_out) throw new Error("Opening Activity covered the focused request editor");
  await evaluate(tab, "document.getElementById('highbay-dock-close').click(), true");
  await setViewport(tab, 1280, 820);
  const shortDraft = [
    "Show warehouse staff which parcels arrive today.",
    "Group the list by carrier and arrival window.",
    "Show the tracking number for each parcel.",
    "Flag parcels with missing scans.",
    "Keep the last scan visible when the list refreshes.",
    "Let staff open the shipment from the list.",
  ].join("\n");
  const longDraft = [
    "Show warehouse staff which parcels arrive today, and flag parcels with missing scans.",
    ...Array.from({ length: 30 }, (_, index) =>
      `Parcel row ${index + 1}: carrier, tracking number, arrival window and scan exceptions for warehouse staff.`),
  ].join("\n\n");
  for (const [index, words] of [shortDraft, longDraft].entries()) {
    const before = await evaluate(tab, `(() => {
      const field = document.querySelector('textarea[name=brief]');
      field.focus({ preventScroll: true });
      field.setSelectionRange(0, field.value.length);
      return { page: scrollY, stage: document.getElementById('highbay-workspace-view').scrollTop };
    })()`);
    await tab.dt.send("Input.insertText", { text: words }, tab.sessionId);
    const after = await evaluate(tab, `(() => {
      const field = document.querySelector('textarea[name=brief]');
      const start = field.form.querySelector('button[type=submit]');
      return {
        page: scrollY,
        stage: document.getElementById('highbay-workspace-view').scrollTop,
        focused: document.activeElement === field,
        caretAtEnd: field.selectionStart === field.value.length && field.selectionEnd === field.value.length,
        wordsKept: field.value === ${JSON.stringify(words)},
        fits: field.scrollHeight <= field.clientHeight + 1,
        top: field.scrollTop,
        startVisible: !start.disabled && start.getBoundingClientRect().bottom <= innerHeight,
      };
    })()`);
    if (after.page !== before.page || after.stage !== before.stage || !after.focused || !after.caretAtEnd ||
        !after.wordsKept || !after.startVisible || (index === 0 ? !after.fits || after.top !== 0 : after.fits || after.top <= 0)) {
      throw new Error("The request editor did not fit the draft with stable focus, caret and Start: " + JSON.stringify(after));
    }
    if (index === 0) {
      await captureBriefScreens(tab, input.capture_directory, "brief-six-lines");
      await setViewport(tab, 1280, 820);
    }
  }
  await setViewport(tab, 1440, 900);
  await evaluate(tab, `(() => {
    const picker = document.querySelector('[data-brief-form] input[type=file]');
    const files = new DataTransfer();
    files.items.add(new File(["Every parcel has a carrier and tracking number."], "parcel-notes.txt", { type: "text/plain" }));
    picker.files = files.files;
    picker.dispatchEvent(new Event("change", { bubbles: true }));
    return true;
  })()`);
  const files = await until(tab, "document.querySelector('.brief-files')?.textContent.includes('parcel-notes.txt')");
  await captureBriefScreens(tab, input.capture_directory, "brief-with-file");
  const canLaunch = await until(tab, "!document.querySelector('[data-brief-form] button[type=submit]').disabled");
  if (canLaunch.timed_out) throw new Error("Installed agent discovery did not enable Start designing");
  await evaluate(tab, "document.querySelector('[data-brief-form] button[type=submit]').click(), true");
  const saved = await until(tab, "document.querySelector('main h1')?.textContent === 'Your request' && location.search.startsWith('?change=')");
  const savedHeading = await briefHeadingPositions(tab);
  await captureBriefScreens(tab, input.capture_directory, "brief-saved");
  await checkFirstManagedTurnRecovery(tab, input);
  const id = await evaluate(tab, "new URLSearchParams(location.search).get('change')");
  if (!id) throw new Error("The submitted request has no address");
  await checkBriefReadingAcrossFirstRead(dt, tab, input, id);
  await checkActivityReceiptFit(tab, "Message sent");
  const runningTurn = await fetch(input.origin + "/__test/start-architect-turn", { method: "POST" });
  if (!runningTurn.ok) throw new Error("The managed Architect could not report a working turn");
  const read = await until(tab, `document.querySelector('main .architect-work')?.innerText.includes('Reading your request')`);
  const readHeading = await briefHeadingPositions(tab);
  await captureBriefScreens(tab, input.capture_directory, "brief-reading");
  await reportBriefActivity(input.origin, input.brief_guide, id);
  const step = await until(tab, `document.querySelector('main .architect-work')?.innerText.includes('Check the requested behavior')`);
  if (step.timed_out) {
    if (input.capture_directory) await captureScreenshot(tab, input.capture_directory + "/brief-progress-debug.png");
    throw new Error("The Architect's current step did not appear with the saved request");
  }
  const progressHeading = await briefHeadingPositions(tab);
  if (JSON.stringify(savedHeading) !== JSON.stringify(readHeading) ||
      JSON.stringify(savedHeading) !== JSON.stringify(progressHeading)) {
    throw new Error("Starting, reading, or reporting progress moved the Discover heading: " +
      JSON.stringify({ savedHeading, readHeading, progressHeading }));
  }
  if (!read.timed_out) {
    if (await evaluate(tab, `document.querySelector("#highbay-arrival-toast") !== null`)) {
      throw new Error("The Skeptic's routine review note appeared as a request for the user");
    }
    if (await evaluate(tab, `document.querySelector("#highbay-needs-you-toggle") !== null`)) {
      await evaluate(tab, `document.querySelector("#highbay-needs-you-toggle")?.click(), true`);
      const trayReady = await until(tab, `document.querySelector("#highbay-needs-you-tray") !== null`, 3000);
      if (!trayReady.timed_out) {
        const skepticInTray = await evaluate(tab, `(() => {
          const tray = document.querySelector("#highbay-needs-you-tray");
          if (!tray) return false;
          return tray.querySelector('.needs-you-tray-item[data-kind="message"]') !== null ||
            /without a scan|skeptic/i.test(tray.textContent || "");
        })()`);
        await evaluate(tab, `document.querySelector('#highbay-needs-you-tray button[aria-label="Close Needs you"]')?.click(), true`);
        await until(tab, `document.querySelector("#highbay-needs-you-tray") === null`, 3000);
        if (skepticInTray) {
          throw new Error("The Skeptic's routine review note appeared as a request for the user");
        }
      }
    }
    const channelBtnExpr = "document.getElementById('highbay-agents-toggle')";
    const channelTab = `document.querySelector('#highbay-agents [role=tab][aria-controls$="content-channel"]')`;
    const activity = `document.querySelector('#highbay-agents [role=tab][aria-controls$="content-activity"]')`;
    async function openChannelFromAgents() {
      await evaluate(tab, `(${channelBtnExpr}).focus(), (${channelBtnExpr}).click(), true`);
      if ((await until(tab, `!!(${channelTab})`)).timed_out) throw new Error("Agents did not reveal the Project channel tab");
      await evaluate(tab, `(${channelTab}).focus(), true`);
      if ((await until(tab, `(${channelTab}).getAttribute("aria-selected") === "true"`)).timed_out) {
        throw new Error("Project channel did not open");
      }
    }
    await openChannelFromAgents();
    const channel = await until(tab,
      `document.querySelector('#highbay-agents [aria-selected="true"][role="tab"]')?.textContent === "Project channel" &&
        document.querySelector('.workspace-transcript[aria-label="Channel messages"]') !== null &&
        document.querySelector('.workspace-channel textarea') !== null &&
        document.querySelector('.workspace-channel h2') === null`);
    if (channel.timed_out) throw new Error("Project channel did not show the transcript and composer");
    if ((await until(tab, `Array.from(document.querySelectorAll(".channel-line")).some((line) =>
      line.querySelector(".channel-from")?.textContent === "Skeptic" &&
      line.querySelector(".channel-body")?.textContent.includes("without a scan"))`)).timed_out) {
      throw new Error("The channel did not show the Skeptic's message with its sender. " +
        await evaluate(tab, 'document.querySelector(".workspace-messages")?.innerText'));
    }
    await checkAttachmentButtonAtRest(tab, ".workspace-channel-compose-actions");
    await setViewport(tab, 320, 844, true);
    const dockHeaderFits = `(() => {
      const header = document.querySelector(".ui-dock-header");
      const bounds = header.getBoundingClientRect();
      const buttons = Array.from(header.querySelectorAll("button")).filter(button => button.getClientRects().length > 0);
      const boxes = buttons.map((button) => button.getBoundingClientRect());
      return buttons.length === 3 && boxes.every((box, index) =>
        box.left >= bounds.left && box.right <= bounds.right &&
        buttons[index].scrollWidth <= buttons[index].clientWidth &&
        (index === 0 || boxes[index - 1].right <= box.left + 0.5));
    })()`;
    if (!await evaluate(tab, dockHeaderFits)) {
      const controls = await evaluate(tab, `Array.from(document.querySelectorAll(".ui-dock-header button"), (button) => {
        const { left, top, right } = button.getBoundingClientRect();
        return { label: button.textContent || button.getAttribute("aria-label"), left, top, right };
      })`);
      throw new Error("The Agents dock header overlapped at 320px: " + JSON.stringify(controls));
    }
    const composeFits = await evaluate(tab, `(() => {
      const bar = document.querySelector(".channel-compose-tools");
      const send = bar.querySelector('button[type="submit"]');
      return bar.scrollWidth === bar.clientWidth && send.getBoundingClientRect().right <= window.innerWidth;
    })()`);
    if (!composeFits) throw new Error("The channel composer overflowed at 320px");
    await captureBriefScreens(tab, input.capture_directory, "project-channel");
    // While the person writes in a short phone window at twice the text
    // size, the composer takes nearly all of the panel. Jump to latest keeps
    // its own row in the conversation's space, above the composer, rather
    // than painting over what follows it. Pressing the controls it covers
    // still works, so only its position shows the fault.
    await setViewport(tab, 320, 568, true);
    await evaluate(tab, `(() => {
      const scaled = Array.from(document.querySelectorAll("#highbay-agents *"),
        (el) => [el, el.style.fontSize, parseFloat(getComputedStyle(el).fontSize)]);
      window.__highbayRestoreText = () => scaled.forEach(([el, inline]) => { el.style.fontSize = inline; });
      scaled.forEach(([el, , size]) => { el.style.fontSize = size * 2 + "px"; });
      document.querySelector(".workspace-transcript").scrollTop = 0;
      return true;
    })()`);
    if ((await until(tab, `document.querySelector(".channel-jump button") !== null`)).timed_out) {
      throw new Error("Reading the top of the Skeptic's message at twice the text size did not offer Jump to latest");
    }
    await evaluate(tab, `document.querySelector(".workspace-channel-compose textarea").focus({ preventScroll: true }), true`);
    // The row slides in when it appears; measure where it settles.
    const jumpWhileWriting = await evaluate(tab, `Promise.all(document.querySelector(".channel-jump").getAnimations()
      .map((animation) => animation.finished)).then(() => new Promise((resolve) => requestAnimationFrame(() => {
      const box = (selector) => document.querySelector(selector).getBoundingClientRect();
      const jump = box(".channel-jump"), stage = box(".workspace-transcript-stage"), composer = box(".workspace-channel-compose");
      resolve({ jump: [jump.top, jump.bottom], stage: [stage.top, stage.bottom], composer: [composer.top, composer.bottom],
        inStage: jump.bottom <= stage.bottom + 0.5, clear: jump.bottom <= composer.top + 0.5 });
    })))`);
    if (!jumpWhileWriting.inStage || !jumpWhileWriting.clear) {
      throw new Error("Jump to latest left its own row above the composer while writing at 320x568 and twice the text size: " +
        JSON.stringify(jumpWhileWriting));
    }
    await evaluate(tab, `document.querySelector(".workspace-channel-compose textarea").blur(), window.__highbayRestoreText(), true`);
    await evaluate(tab, `(() => { const pane = document.querySelector(".workspace-transcript"); pane.scrollTop = pane.scrollHeight; return true; })()`);
    await setViewport(tab, 390, 844, true);
    const dockHeight = `document.getElementById("highbay-agents")?.offsetHeight`;
    const channelHeight = await evaluate(tab, dockHeight);
    await evaluate(tab, `(${activity}).focus(), true`);
    if ((await until(tab, `(${dockHeight}) < ${channelHeight}`)).timed_out) {
      throw new Error("Returning to Activity did not restore its short opening height");
    }
    await evaluate(tab, `(${channelTab}).focus(), true`);
    const resize = `document.querySelector('#highbay-agents [aria-label="Resize Agents"]')`;
    await evaluate(tab, `(${resize}).focus({ preventScroll: true }), true`);
    await tab.dt.send("Input.dispatchKeyEvent", {
      type: "keyDown", key: "ArrowUp", code: "ArrowUp", windowsVirtualKeyCode: 38,
    }, tab.sessionId);
    const resized = await until(tab, `(${dockHeight}) > ${channelHeight}`);
    if (resized.timed_out) throw new Error("The channel dock did not resize from the keyboard");
    const savedHeight = await evaluate(tab, dockHeight);
    const stage = `document.querySelector('#highbay-workspace-view > main')`;
    const stageTop = await evaluate(tab, `(${stage}).scrollTop = 40, (${stage}).scrollTop`);
    if (stageTop <= 0) throw new Error("The phone fixture could not scroll the stage above Project channel");
    const channelDraft = `document.querySelector('.workspace-channel-compose textarea')`;
    const draft = "Can we show the carrier next to each parcel? That would help staff route exceptions.\n\nThe tracking number should still be visible in the same row.";
    await evaluate(tab, `(${channelDraft}).focus({ preventScroll: true }), true`);
    await tab.dt.send("Input.insertText", { text: draft }, tab.sessionId);
    await evaluate(tab, `(${activity}).focus(), true`);
    if ((await until(tab, `(${dockHeight}) === ${savedHeight}`)).timed_out) {
      throw new Error("Returning to Activity did not keep the chosen dock height");
    }
    await evaluate(tab, `(${channelTab}).focus(), true`);
    const keptDraft = `(${channelDraft})?.value === ${JSON.stringify(draft)} && (${dockHeight}) === ${savedHeight}`;
    if ((await until(tab, `${keptDraft} && (${stage}).scrollTop === ${stageTop}`)).timed_out) {
      throw new Error("Switching tabs lost the draft, chosen height, or stage reading position");
    }
    await checkAttachmentButtonAtRest(tab, ".workspace-channel-compose-actions");
    await evaluate(tab, "document.getElementById('highbay-dock-close').click(), true");
    if ((await until(tab, `!document.querySelector('#highbay-agents') && document.activeElement === (${channelBtnExpr})`)).timed_out) {
      throw new Error("Closing Agents did not collapse the panel and return focus to the Agents box");
    }
    await openChannelFromAgents();
    if ((await until(tab, keptDraft)).timed_out) throw new Error("Reopening Project channel lost the draft or chosen height");
    await evaluate(tab, `(() => {
      const field = ${channelDraft};
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value").set.call(field, "");
      field.dispatchEvent(new Event("input", { bubbles: true }));
      (${resize}).dispatchEvent(new MouseEvent("dblclick", { bubbles: true }));
    })()`);
    if (await evaluate(tab, `document.querySelector('button[aria-label="Agent terminals"]') !== null`)) {
      throw new Error("Project channel rendered a duplicate Agent terminals dropdown");
    }
    const terminalAction = `Array.from(document.querySelectorAll('.activity-panel-content:not([hidden]) button'))
      .find(button => /^Open .*terminal$/.test(button.textContent.trim()))`;
    async function openActivityTerminal() {
      await evaluate(tab, `(${activity}).focus(), true`);
      if ((await until(tab, `!!(${terminalAction})`)).timed_out) throw new Error("Activity did not offer a terminal");
      await evaluate(tab, `window.__terminalOpener = (${terminalAction}); window.__terminalOpener.click(); true`);
    }
    async function switchTerminal(name) {
      const terminal = `document.querySelector('.workspace-terminal[aria-label="${name} terminal"]')`;
      if (await evaluate(tab, `!!${terminal}`)) return;
      const switcher = `document.querySelector('[role=combobox][aria-label="Switch terminal"]')`;
      await evaluate(tab, `(${switcher}).focus(); (${switcher}).dispatchEvent(new KeyboardEvent("keydown", {
        key: "Enter", bubbles: true, cancelable: true })); true`);
      const option = `Array.from(document.querySelectorAll('.ui-select-content [role=option]'))
        .find(item => item.textContent.trim() === ${JSON.stringify(name)})`;
      if ((await until(tab, `!!(${option})`)).timed_out) throw new Error("Terminal switcher did not list " + name);
      await evaluate(tab, `(${option}).dispatchEvent(new KeyboardEvent("keydown", {
        key: "Enter", bubbles: true, cancelable: true })), true`);
      if ((await until(tab, `!!${terminal}`)).timed_out) throw new Error("Selecting " + name + " did not switch terminals");
    }
    await openActivityTerminal();
    await switchTerminal("Skeptic");
    await switchTerminal("Architect");
    const terminal = await until(tab, `document.querySelector('.workspace-terminal[aria-label="Architect terminal"]') !== null &&
      document.querySelector('#highbay-terminal-back') !== null && document.querySelector('#highbay-terminal-close') === null &&
      document.querySelector('.highbay-terminal-pane-label .terminal-escape-hint') !== null`);
    if (terminal.timed_out) throw new Error("Selecting the Architect did not open its terminal");
    await captureBriefScreens(tab, input.capture_directory, "activity-terminal");
    await setViewport(tab, 1440, 900);
    const terminalInput = `document.querySelector('.workspace-terminal .xterm-helper-textarea')`;
    if ((await until(tab, `!!(${terminalInput})`)).timed_out) throw new Error("The terminal had no keyboard target");
    await evaluate(tab, `(${terminalInput}).focus(), true`);
    const escape = { key: "Escape", code: "Escape", windowsVirtualKeyCode: 27, modifiers: 10 };
    await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", ...escape }, tab.sessionId);
    await tab.dt.send("Input.dispatchKeyEvent", { type: "keyUp", ...escape }, tab.sessionId);
    if ((await until(tab, "document.activeElement?.id === 'highbay-terminal-back'")).timed_out) {
      throw new Error("Ctrl+Shift+Escape did not return keyboard focus to All agents");
    }
    const terminalSize = `document.querySelector('[data-terminal-size]')`;
    await evaluate(tab, `(${terminalSize}).click(), true`);
    if ((await until(tab, `document.querySelector('#highbay-agents[data-expanded=true]') !== null`)).timed_out) {
      throw new Error("Expand terminal did not grow the Agents panel");
    }
    await captureBriefScreens(tab, input.capture_directory, "activity-terminal-expanded");
    await setViewport(tab, 1440, 900);
    await evaluate(tab, `(${terminalSize}).click(), true`);
    if ((await until(tab, `document.querySelector('#highbay-agents[data-expanded=true]') === null`)).timed_out) {
      throw new Error("Restore terminal did not return to the Agents panel height");
    }
    await evaluate(tab, `document.querySelector('#highbay-terminal-back').click(), true`);
    if ((await until(tab, `!document.querySelector('.workspace-terminal') && document.activeElement === window.__terminalOpener`)).timed_out) {
      throw new Error("All agents did not return to the original terminal action");
    }
    // At 1440 px the panel sits beside the stage, but an expanded terminal
    // covers the stage and came up from below: closing it leaves the same
    // way, down at its full width, and without motion when motion is reduced.
    const darkScheme = await evaluate(tab, 'matchMedia("(prefers-color-scheme: dark)").matches');
    // Expand the terminal beside the stage (1440) and below it (1280), check
    // what the keyboard reaches, then close it; reduced motion has no exit.
    const exits = [];
    for (const { width, height, reduce } of [
      { width: 1440, height: 900, reduce: false },
      { width: 1280, height: 820, reduce: false },
      { width: 1440, height: 900, reduce: true },
    ]) {
      await setViewport(tab, width, height);
      await tab.dt.send("Emulation.setEmulatedMedia", { features: [
        { name: "prefers-color-scheme", value: darkScheme ? "dark" : "light" },
        { name: "prefers-reduced-motion", value: reduce ? "reduce" : "no-preference" },
      ] }, tab.sessionId);
      if (await evaluate(tab, `document.querySelector('#highbay-agents[data-state=open]') === null`)) {
        await evaluate(tab, 'document.getElementById("highbay-agents-toggle").click(), true');
        if ((await until(tab, `document.querySelector('#highbay-agents[data-state=open]') !== null`)).timed_out) {
          throw new Error("Agents did not reopen after the expanded terminal closed");
        }
      }
      await openActivityTerminal();
      if ((await until(tab, `document.querySelector('.workspace-terminal') !== null && !!(${terminalSize})`)).timed_out) {
        throw new Error("Activity did not reopen the terminal to expand");
      }
      await evaluate(tab, `(${terminalSize}).click(), true`);
      if ((await until(tab, `document.querySelector('#highbay-agents[data-expanded=true][data-state=open]') !== null`)).timed_out) {
        throw new Error("Expand terminal did not cover the stage again");
      }
      const settled = await until(tab, `document.getElementById("highbay-agents").getAnimations()
        .every(animation => animation.effect?.getComputedTiming().endTime === Infinity)`);
      if (settled.timed_out) throw new Error("The expanded terminal's motion did not finish");
      if (!reduce) await checkExpandedTerminalKeyboard(tab, escape);
      // The exit transition starts where the open panel is; halfway through
      // it keeps its left edge and full width and sits lower; then it finishes
      // and is removed. With reduced motion there is no transition at all.
      const exit = await evaluate(tab, `(async () => {
        const pane = document.getElementById("highbay-agents");
        const box = (element) => {
          const rect = element.getBoundingClientRect();
          return { left: Math.round(rect.left), top: Math.round(rect.top), width: Math.round(rect.width), bottom: Math.round(rect.bottom) };
        };
        const open = { ...box(pane), bar: Math.round((document.querySelector(".workspace-top") ?? document.querySelector(".workspace-bar")).getBoundingClientRect().bottom) };
        document.getElementById("highbay-dock-close").click();
        await new Promise(requestAnimationFrame);
        const motions = pane.getAnimations().map(animation => animation.transitionProperty ?? animation.animationName);
        const motion = pane.getAnimations().find(animation => animation.transitionProperty === "transform");
        let start = null;
        let halfway = null;
        if (motion !== undefined) {
          motion.pause();
          motion.currentTime = 0;
          start = box(pane);
          motion.currentTime = motion.effect.getComputedTiming().duration / 2;
          halfway = { ...box(pane), expanded: pane.dataset.expanded ?? null };
          motion.play();
          // Removal cancels the transition, which rejects its finished promise.
          await motion.finished.catch(() => undefined);
        }
        for (const deadline = performance.now() + 1500; pane.isConnected && performance.now() < deadline;) {
          await new Promise(requestAnimationFrame);
        }
        return { width: innerWidth, open, motions, start, halfway, removed: !pane.isConnected };
      })()`);
      // Open, it fills the window from the top bar down, so its last rows show.
      const covers = exit.open.top === exit.open.bar && exit.open.bottom === height;
      const down = covers && exit.start !== null && exit.halfway !== null &&
        Math.abs(exit.open.width - exit.width) <= 1 && [exit.start, exit.halfway].every(frame =>
          frame.left === exit.open.left && frame.width === exit.open.width) &&
        Math.abs(exit.start.top - exit.open.top) <= 1 && exit.halfway.top > exit.open.top;
      exits.push({ reduce, ok: exit.removed && (reduce ? covers && exit.motions.length === 0 : down), exit });
    }
    if (exits.some(({ ok }) => !ok)) {
      throw new Error(`The expanded terminal did not fill the window below the top bar and close down from there, or moved with reduced motion: ${JSON.stringify(exits)}`);
    }
    await setViewport(tab, 1440, 900);
    await tab.dt.send("Emulation.setEmulatedMedia", { features: [
      { name: "prefers-color-scheme", value: darkScheme ? "dark" : "light" },
    ] }, tab.sessionId);
    await evaluate(tab, 'document.getElementById("highbay-agents-toggle").click(), true');
    if ((await until(tab, `document.querySelector('#highbay-agents[data-state=open][data-tab=activity]') !== null`)).timed_out) {
      throw new Error("Agents did not reopen on Activity after the exit checks");
    }
    const stageForReading = 'document.querySelector("#highbay-workspace-view > main")';
    const scrollPosition = `(() => ({
      stage: (${stageForReading}).scrollTop,
      stageRange: (${stageForReading}).scrollHeight - (${stageForReading}).clientHeight,
      body: document.body.scrollTop,
      document: document.scrollingElement.scrollTop,
      bodyRange: document.body.scrollHeight - document.body.clientHeight,
      documentRange: document.scrollingElement.scrollHeight - document.scrollingElement.clientHeight,
    }))()`;
    await evaluate(tab, `(${stageForReading}).scrollTop = 400`);
    if ((await until(tab, `${scrollPosition}.stage > 0`)).timed_out) {
      throw new Error("Could not leave the request at a nonzero reading position before navigation");
    }
    await evaluate(tab, `window.__previousReadingStage = (${stageForReading}),
      document.querySelector('.workspace-where a').click(), true`);
    const projectWithDock = await until(tab, `(() => {
      const stage = ${stageForReading};
      return stage?.dataset.view === "project" && stage !== window.__previousReadingStage && stage.scrollTop === 0 &&
        document.querySelector('#highbay-agents[data-state=open]') !== null;
    })()`);
    if (projectWithDock.timed_out) throw new Error("Going to the project did not keep Agents open across the new stage");
    await evaluate(tab, "history.back(), true");
    const reopenedRequest = await until(tab, `(() => {
      const stage = ${stageForReading};
      return stage?.dataset.view === "brief" && !window.__previousReadingStage.isConnected &&
        stage.scrollTop === 0 && document.querySelector('#highbay-agents[data-state=open]') !== null;
    })()`);
    if (reopenedRequest.timed_out) throw new Error("Reopening the request with Agents open did not start its new stage at the top");
    // Closing grows the reading viewport. Near the end the larger page
    // clamps the offset, and opening must still return to the same passage.
    for (const { label, deltaY, ready } of [
      { label: "middle", deltaY: 1100, ready: `${scrollPosition}.stage > 700` },
      { label: "end", deltaY: 10000, ready: `(() => {
        const bounds = ${scrollPosition};
        return bounds.stageRange > 1100 && Math.abs(bounds.stage - bounds.stageRange) <= 1;
      })()` },
    ]) {
      const point = await evaluate(tab, `(() => {
        const bounds = (${stageForReading}).getBoundingClientRect();
        return { x: bounds.left + bounds.width / 2, y: bounds.top + bounds.height / 2 };
      })()`);
      await tab.dt.send("Input.dispatchMouseEvent", { type: "mouseWheel", ...point, deltaX: 0, deltaY }, tab.sessionId);
      if ((await until(tab, ready)).timed_out) throw new Error(`Could not scroll the request to the ${label}`);
      const beforeCollapse = await evaluate(tab, scrollPosition);
      if (input.capture_directory) {
        await captureScreenshot(tab, path.join(input.capture_directory, `agents-reading-${label}-open.png`));
      }
      await evaluate(tab, `document.querySelector('#highbay-agents [role="tab"][aria-selected="true"]').focus({ preventScroll: true })`);
      const escapeDock = { key: "Escape", code: "Escape", windowsVirtualKeyCode: 27 };
      await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", ...escapeDock }, tab.sessionId);
      await tab.dt.send("Input.dispatchKeyEvent", { type: "keyUp", ...escapeDock }, tab.sessionId);
      if ((await until(tab, `!document.querySelector('#highbay-agents') && document.activeElement === (${channelBtnExpr})`)).timed_out) {
        throw new Error("Closing Agents from the keyboard did not restore its button");
      }
      const collapsed = await evaluate(tab, scrollPosition);
      const collapsedTop = Math.max(collapsed.body, collapsed.document);
      const expectedTop = Math.min(beforeCollapse.stage, Math.max(collapsed.bodyRange, collapsed.documentRange));
      if (Math.abs(collapsedTop - expectedTop) > 1) {
        throw new Error(`Closing Agents lost the request reading position at the ${label}: ` +
          JSON.stringify({ beforeCollapse, collapsed }));
      }
      if (input.capture_directory) {
        await captureScreenshot(tab, path.join(input.capture_directory, `agents-reading-${label}-collapsed.png`));
      }
      let reopenTop = beforeCollapse.stage;
      if (label === "middle") {
        await tab.dt.send("Input.dispatchMouseEvent", {
          type: "mouseWheel", ...point, deltaX: 0, deltaY: -200,
        }, tab.sessionId);
        if ((await until(tab, `${scrollPosition}.body < ${collapsed.body}`)).timed_out) {
          throw new Error("The request could not scroll while Agents was closed");
        }
        reopenTop = (await evaluate(tab, scrollPosition)).body;
      }
      await evaluate(tab, `(${channelBtnExpr}).click(), true`);
      const resumed = await until(tab, `(() => {
        const bounds = ${scrollPosition};
        return !!(${activity}) && Math.abs(bounds.stage - Math.min(${reopenTop}, bounds.stageRange)) <= 1;
      })()`);
      if (resumed.timed_out) {
        throw new Error(`Reopening Agents lost the request reading position at the ${label}: ` +
          JSON.stringify(await evaluate(tab, scrollPosition)));
      }
    }
    await setViewport(tab, 390, 844, true);
    await openActivityTerminal();
    const fullPhoneTerminal = `(() => {
      const dock = document.querySelector("#highbay-agents[data-terminal]");
      const resize = ${terminalSize};
      const terminal = dock?.querySelector(".workspace-terminal");
      if (!terminal || !resize) return false;
      const bounds = dock.getBoundingClientRect();
      return bounds.bottom <= innerHeight + 1 && terminal.offsetHeight >= innerHeight * 0.8 &&
        dock.querySelector(".ui-dock-header").getClientRects().length === 0 &&
        getComputedStyle(resize).display === "none" && document.getElementById("highbay-terminal-back")?.offsetWidth > 0;
    })()`;
    if ((await until(tab, fullPhoneTerminal)).timed_out) throw new Error("Open terminal did not fill the phone panel immediately");
    await evaluate(tab, `document.getElementById('highbay-terminal-back').click(), true`);
    if ((await until(tab, `!document.querySelector('.workspace-terminal') && document.activeElement === window.__terminalOpener`)).timed_out) {
      throw new Error("All agents did not return to Activity and its terminal action on the phone");
    }
    await setViewport(tab, 1440, 900);
    const stageWork = await until(tab, `document.querySelector(".activity-panel-empty")?.textContent === "The Architect’s work is on this page." &&
      (${terminalAction})?.textContent.trim() === "Open Architect terminal"`);
    if (stageWork.timed_out) throw new Error("Activity did not direct the reader to their Architect's stage work");
    const modelsAction = `Array.from(document.querySelectorAll("#highbay-agents button"))
      .find(item => item.textContent.trim() === "Models")`;
    await evaluate(tab, `(${modelsAction}).focus(), (${modelsAction}).click(), true`);
    const models = await until(tab, `document.querySelector('#highbay-agents-models[open] [aria-label^="Architect model,"]') !== null`);
    if (models.timed_out) throw new Error("The Models action did not display the installed agent choices");
    if (!(await evaluate(tab, `(${architectPermissions})?.checked === false`))) {
      throw new Error("Models lost the Architect’s preference after the managed restart");
    }
    await setViewport(tab, 320, 844, true);
    if (!await evaluate(tab, dockHeaderFits)) throw new Error("The Agents panel header overlapped at 320px");
    await captureBriefScreens(tab, input.capture_directory, "agents-models");
    await setViewport(tab, 390, 844, true);
    await evaluate(tab, "document.querySelector('#highbay-agents-models-close').click(), true");
    const modelsClosed = await until(tab, `!document.querySelector("#highbay-agents-models[open]") && document.activeElement === (${activity})`);
    if (modelsClosed.timed_out) throw new Error("Closing Models after resizing to a phone did not return focus to Activity");
    await setViewport(tab, 1440, 900);
    if ((await until(tab, `(${modelsAction})?.getClientRects().length > 0`)).timed_out) {
      throw new Error("The desktop Models button did not return after resizing");
    }
    await evaluate(tab, `(${modelsAction}).focus(), (${modelsAction}).click(), true`);
    if ((await until(tab, `document.querySelector("#highbay-agents-models[open]") !== null`)).timed_out) {
      throw new Error("Models did not reopen");
    }
    await evaluate(tab, "document.querySelector('#highbay-agents-models-close').click(), true");
    if ((await until(tab, `document.activeElement === (${modelsAction})`)).timed_out) {
      throw new Error("Closing Models did not return focus to its button on desktop");
    }
    await evaluate(tab, "document.querySelector('#highbay-dock-close').click(), true");
    const restored = await until(tab, `document.activeElement === (${channelBtnExpr})`);
    if (restored.timed_out) throw new Error("The Agents pane did not return focus to its opener");
    const correctedOutcome = ("Find parcels with a missing scan.\nLabel: `@all` & @Skeptic, literally &#64;.\n" + "@all & vérifier.\n".repeat(25)).slice(0, 400).trimEnd();
    const reported = await fetch(input.origin + "/changes/briefs/" + encodeURIComponent(id) + "/outcomes", {
      method: "PUT",
      headers: { Authorization: "Bearer " + input.brief_guide, "Content-Type": "application/json" },
      body: JSON.stringify({
        previous_revision: 0,
        direction: {
          system_scope: "Track arriving parcels for warehouse staff.",
          outcomes: ["See which parcels should arrive today.", correctedOutcome],
          source_reads: [{
            label: "Carrier reference", locator: "/evidence/parcel-api.yaml",
            observed: "The delivery contract exposes only arrival scans.",
          }],
        },
      }),
    });
    if (!reported.ok) throw new Error("The Architect could not record outcomes: " + reported.status);
    const initialDirection = await reported.json();
    const outcomes = await until(tab, "document.querySelector('.ui-ledger')?.textContent.includes('Find parcels with a missing scan.')");
    if (outcomes.timed_out) throw new Error("The saved outcomes did not appear on the open Brief");
    const sourceAction = `Array.from(document.querySelectorAll('main button')).find((button) =>
      button.textContent === "Where the Architect looked")`;
    const sourceActionStyled = await evaluate(tab, `(() => {
      const style = getComputedStyle(${sourceAction});
      return style.borderTopWidth === "0px" && style.textDecorationLine === "underline";
    })()`);
    if (!sourceActionStyled) throw new Error("Opening source notes should look like a workspace text action");
    await checkActivityReceiptFit(tab, "No read receipt");
    await captureBriefScreens(tab, input.capture_directory, "brief-outcomes");
    const hasHealthyTerminalShortcut = await evaluate(tab, `Array.from(document.querySelectorAll('.brief-activity button')).some((button) =>
      button.textContent === "Architect terminal")`);
    if (hasHealthyTerminalShortcut) {
      throw new Error("The healthy Discover footer should stay channel-first instead of showing an Architect terminal shortcut");
    }
    await openChannelFromAgents();
    await openActivityTerminal();
    await switchTerminal("Architect");
    await captureBriefScreens(tab, input.capture_directory, "brief-architect-terminal");
    await evaluate(tab, `document.querySelector('#highbay-dock-close').click(), true`);
    await until(tab, "!document.querySelector('#highbay-agents')");
    await evaluate(tab, `(${sourceAction}).click(), true`);
    const evidence = await until(tab, `document.querySelector('#workspace-private-source-reads[open]')?.textContent.includes('/evidence/parcel-api.yaml')`);
    if (evidence.timed_out) throw new Error("The source evidence could not be reopened on the project page");
    await evaluate(tab, `document.querySelector('#workspace-private-source-reads-close').click(), true`);
    await until(tab, `!document.querySelector('#workspace-private-source-reads[open]')`);
    const correctOutcome = `document.querySelector('[aria-label^="Request a change to outcome 2: Find parcels with a missing scan."]')`;
    if ((await until(tab, `Boolean(${correctOutcome})`)).timed_out) {
      throw new Error("The second outcome did not offer its correction action");
    }
    await setViewport(tab, 320, 844, true);
    await dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "light" }] }, tab.sessionId);
    await evaluate(tab, `(${correctOutcome}).click(), true`);
    const correction = `(${correctOutcome})?.closest('li')?.querySelector('.row-request')`;
    const noteOpened = await until(tab, `Boolean((${correction})?.querySelector('textarea'))`);
    if (noteOpened.timed_out) throw new Error("The inline row correction box did not open beneath the selected outcome");
    const correctionWords = "Include only missed arrival scans.\n".repeat(100).slice(0, 3000);
    await evaluate(tab, `(() => {
      const field = (${correction}).querySelector('textarea');
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value").set.call(field, ${JSON.stringify(correctionWords)});
      field.dispatchEvent(new Event("input", { bubbles: true }));
      return true;
    })()`);
    const sendCorrection = `(${correction})?.querySelector('button[type="submit"]:enabled')`;
    if ((await until(tab, `Boolean(${sendCorrection})`)).timed_out) throw new Error("The second outcome's correction could not be saved");
    const beforeCorrection = tab.requests.length;
    const outgoing = dt.waitForEvent((event) => event.sessionId === tab.sessionId &&
      event.method === "Network.requestWillBeSent" && event.params.request.method === "POST" &&
      event.params.request.url === input.origin + "/changes/briefs/" + encodeURIComponent(id) + "/corrections",
      "saving the long Discover correction");
    await evaluate(tab, `(${sendCorrection}).focus(), true`);
    const enterCorrection = { key: "Enter", code: "Enter", windowsVirtualKeyCode: 13 };
    if (!await evaluate(tab, `document.activeElement === (${sendCorrection})`)) {
      throw new Error("Could not focus Save correction before submitting with Enter");
    }
    await dt.send("Input.dispatchKeyEvent", { type: "keyDown", ...enterCorrection, text: "\r", unmodifiedText: "\r" }, tab.sessionId);
    await dt.send("Input.dispatchKeyEvent", { type: "keyUp", ...enterCorrection }, tab.sessionId);
    const requestId = (await outgoing).params.requestId;
    const { postData } = await dt.send("Network.getRequestPostData", { requestId }, tab.sessionId);
    const correctionInput = JSON.parse(postData);
    if (correctionInput.text !== correctionWords || correctionInput.outcomes_revision !== initialDirection.revision ||
      correctionInput.subject?.target?.type !== "outcome" || correctionInput.subject.target.value.number !== 2 ||
      !correctionInput.idempotency_key) {
      throw new Error("Discover did not save the complete words against the exact viewed outcome revision");
    }
    const outcomeRow = `Array.from(document.querySelectorAll('main .ui-ledger-row')).find(row =>
      row.querySelector('.ui-ledger-index')?.textContent === '2' &&
      row.querySelector('.ui-ledger-body')?.textContent.includes('Find parcels with a missing scan.'))`;
    const receipt = `(${outcomeRow})?.querySelector('.brief-correction-receipt')`;
    const wordingButton = `(${receipt})?.querySelector('button[aria-haspopup="dialog"]')`;
    const requestedPreview = `(${receipt})?.querySelector('[data-brief-correction-preview]')`;
    const compactReceipt = `(${receipt})?.textContent.includes("Outcome 2 correction") &&
      (${receipt})?.textContent.includes("Waiting for the Architect") &&
      (${requestedPreview})?.textContent === "Include only missed arrival scans. …" &&
      (${outcomeRow})?.querySelector('.ui-ledger-body')?.textContent.includes("Find parcels with a missing scan. …") &&
      (${outcomeRow})?.querySelector('.ui-ledger-body')?.textContent.split("Find parcels with a missing scan.").length === 2 &&
      !(${receipt})?.querySelector('[data-brief-correction-words]') && Boolean(${wordingButton})`;
    const visibleReceipt = `(() => {
      const receipt = ${receipt};
      if (!receipt) return false;
      const status = document.getElementById(receipt.getAttribute('aria-describedby'));
      const elements = [receipt.querySelector('strong'), status, ${requestedPreview}, ...receipt.querySelectorAll('button')];
      return elements.every(element => {
        const bounds = element?.getBoundingClientRect();
        if (!bounds || bounds.top < 0 || bounds.bottom > innerHeight) return false;
        return element.contains(document.elementFromPoint(bounds.left + bounds.width / 2, bounds.top + bounds.height / 2));
      });
    })()`;
    const saved = await until(tab, `${compactReceipt} && document.activeElement === (${receipt}) && ${visibleReceipt}`);
    if (saved.timed_out) {
      if (input.capture_directory) {
        await captureScreenshot(tab, path.join(input.capture_directory, "brief-correction-landing-failure.png"));
      }
      const landing = await evaluate(tab, `({
        focused: document.activeElement?.getAttribute('id') || document.activeElement?.tagName,
        bounds: (${receipt})?.getBoundingClientRect().toJSON(),
        visible: ${visibleReceipt},
      })`);
      throw new Error("Saving a long correction did not land on the visible outcome, status and actions: " + JSON.stringify(landing));
    }
    if (input.capture_directory) {
      await captureScreenshot(tab, path.join(input.capture_directory, "brief-correction-landing-small-phone-light.png"));
    }
    const { body } = await dt.send("Network.getResponseBody", { requestId }, tab.sessionId);
    const received = JSON.parse(body);
    if (received.text !== correctionWords || received.original !== correctedOutcome ||
      received.outcomes_revision !== initialDirection.revision + 1 || received.disposition?.type !== "pending") {
      throw new Error("The saved correction did not preserve the exact person input and original outcome");
    }
    if (await evaluate(tab, `(${receipt}).id`) !== "highbay-brief-correction-" + received.correction_id) {
      throw new Error("Discover did not focus the correction returned by the save");
    }
    if (tab.requests.slice(beforeCorrection).some((request) => request.method === "POST" && request.url === input.origin + "/team/messages")) {
      throw new Error("Saving in Discover also posted a Project channel message");
    }
    await evaluate(tab, `(${wordingButton}).focus(), (${wordingButton}).click(), true`);
    const wordingDialog = `document.querySelector('dialog[open]')`;
    if ((await until(tab, `(${wordingDialog})?.querySelector('.brief-correction-words strong')?.textContent === "Requested correction" &&
      (${wordingDialog})?.querySelector('[data-brief-correction-words]')?.textContent === ${JSON.stringify(correctionWords)} &&
      (${wordingDialog})?.textContent.includes(${JSON.stringify(correctedOutcome)})`)).timed_out) {
      throw new Error("Reading the full correction did not show the exact original and requested wording");
    }
    const wordingHeader = await evaluate(tab, `(() => {
      const dialog = ${wordingDialog};
      const title = dialog?.querySelector('.highbay-modal-title');
      const close = dialog?.querySelector('.highbay-modal-header button');
      const tr = title?.getBoundingClientRect();
      const cr = close?.getBoundingClientRect();
      return {
        parentTag: dialog?.parentElement?.tagName ?? null,
        inMain: dialog?.closest('main') !== null,
        marginBottom: title ? getComputedStyle(title).marginBottom : null,
        centerOffset: tr && cr ? Math.abs((tr.top + tr.height / 2) - (cr.top + cr.height / 2)) : null,
      };
    })()`);
    if (wordingHeader.parentTag !== "BODY" || wordingHeader.inMain ||
        wordingHeader.marginBottom !== "0px" || wordingHeader.centerOffset === null || wordingHeader.centerOffset > 1) {
      throw new Error("The reading dialog inherited page layout or heading margin: " + JSON.stringify(wordingHeader));
    }
    await captureBriefScreens(tab, input.capture_directory, "brief-correction-full-wording");
    await evaluate(tab, `(${wordingDialog}).querySelector('[aria-label="Close Outcome 2 correction"]').click(), true`);
    if ((await until(tab, `!(${wordingDialog}) && document.activeElement === (${wordingButton})`)).timed_out) {
      throw new Error("Closing the full wording did not return focus to its action");
    }
    await setViewport(tab, 320, 844, true);
    await reload(tab);
    // On a narrow phone each offered request icon sits beside its wording
    // without covering it, and one line names the icon above the list.
    const requestIconsBesideWordings = `(() => {
      const requests = [...document.querySelectorAll('main .ui-ledger-row > button[aria-label^="Request a change to "]')];
      return requests.length === 2 && document.querySelectorAll('main .row-request-legend').length === 1 &&
        requests.every(button => button.querySelector('[data-icon="request"]') !== null &&
          button.getBoundingClientRect().left >= button.parentElement.querySelector('.ui-ledger-body').getBoundingClientRect().right);
    })()`;
    if ((await until(tab, `${compactReceipt} && !(${correctOutcome}) &&
      ${visibleReceipt} && ${requestIconsBesideWordings}`)).timed_out) {
      if (input.capture_directory) {
        await captureScreenshot(tab, path.join(input.capture_directory, "brief-correction-reload-failure.png"));
      }
      throw new Error("Discover did not reopen the correction and its actions above the long original on the phone");
    }
    if (input.capture_directory) {
      await captureScreenshot(tab, path.join(input.capture_directory, "brief-correction-reloaded-small-phone.png"));
    }
    await captureBriefScreens(tab, input.capture_directory, "brief-correction-saved", async () => {
      await evaluate(tab, `(${receipt})?.scrollIntoView({ block: 'center', inline: 'nearest', behavior: 'instant' }), true`);
    });
    await setViewport(tab, 1440, 900);
    await checkCenteredModalSelectMotion(tab, dt, id);
    const correctScope = `document.querySelector('main button[aria-label="Request a change to system scope"]')`;
    const scopeEditor = `(${correctScope})?.closest('li')?.querySelector('.row-request')`;
    const scopeField = `(${scopeEditor})?.querySelector('textarea')`;
    const scopeDraft = "Include scans that come from international carriers.";
    await evaluate(tab, `(${correctScope}).click(), true`);
    // Chrome may report the active textarea even when :focus does not match in
    // the test window. Require that exact field, then type without refocusing it.
    if ((await until(tab, `(() => {
      const field = ${scopeField};
      return field instanceof HTMLTextAreaElement && document.activeElement === field;
    })()`)).timed_out) {
      const focus = await evaluate(tab, `({
        editorPresent: Boolean(${scopeField}),
        activeTag: document.activeElement?.tagName,
        activeRole: document.activeElement?.getAttribute('role'),
      })`);
      throw new Error("Request a change did not focus the system scope editor: " + JSON.stringify(focus));
    }
    await dt.send("Input.insertText", { text: scopeDraft }, tab.sessionId);
    if (!await evaluate(tab, `(${scopeField})?.value === ${JSON.stringify(scopeDraft)}`)) {
      throw new Error("Typing after Request a change did not reach the system scope editor");
    }
    const replace = `Array.from((${receipt})?.querySelectorAll('button') ?? []).find(button => button.textContent.trim() === 'Replace correction')`;
    const replacedReceiptID = await evaluate(tab, `(${receipt}).id`);
    await evaluate(tab, `(${replace}).click(), true`);
    const replacementEditor = `(${outcomeRow})?.querySelector('.row-request')`;
    if ((await until(tab, `(${replacementEditor})?.querySelector('textarea')?.value === ${JSON.stringify(correctionWords)} &&
      (${replacementEditor})?.querySelector('button[type="submit"]')?.textContent.trim() === 'Save replacement'`)).timed_out) {
      throw new Error("Replace correction did not reopen the accepted words on the outcome");
    }
    await evaluate(tab, `Array.from((${replacementEditor}).querySelectorAll('button')).find(button => button.textContent.trim() === 'Cancel').click(), true`);
    await evaluate(tab, `(${correctScope}).click(), true`);
    if ((await until(tab, `(${scopeField})?.value === ${JSON.stringify(scopeDraft)}`)).timed_out) {
      throw new Error("Replacing an outcome removed the unsent scope words");
    }
    await evaluate(tab, `Array.from((${scopeEditor}).querySelectorAll('button')).find(button => button.textContent.trim() === 'Cancel').click(), true`);

    // Let the person move before the real correction request is released.
    const holdCorrection = () => evaluate(tab, `(() => {
      const fetch = window.fetch;
      window.__releaseCorrection = undefined;
      window.fetch = (input, options) => {
        if (typeof input !== "string" || !input.endsWith("/corrections") || options?.method !== "POST") {
          return fetch(input, options);
        }
        window.fetch = fetch;
        return new Promise(resolve => { window.__releaseCorrection = () => resolve(fetch(input, options)); });
      };
      return true;
    })()`);

    await evaluate(tab, `(${replace}).click(), true`);
    const replacementWords = "Include only the last confirmed carrier scan.";
    await evaluate(tab, `(() => {
      const field = (${replacementEditor}).querySelector('textarea');
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value").set.call(field, ${JSON.stringify(replacementWords)});
      field.dispatchEvent(new Event("input", { bubbles: true }));
      return true;
    })()`);
    await holdCorrection();
    await evaluate(tab, `(${replacementEditor}).querySelector('button[type="submit"]').focus(), true`);
    await dt.send("Input.dispatchKeyEvent", { type: "keyDown", ...enterCorrection, text: "\r", unmodifiedText: "\r" }, tab.sessionId);
    await dt.send("Input.dispatchKeyEvent", { type: "keyUp", ...enterCorrection }, tab.sessionId);
    if ((await until(tab, 'typeof window.__releaseCorrection === "function"')).timed_out) {
      throw new Error("The replacement did not start saving");
    }
    const readingAnchor = `document.querySelector(".workspace-where a")`;
    await evaluate(tab, `(${readingAnchor}).focus(), window.__releaseCorrection(), true`);
    if ((await until(tab, `(${receipt})?.id && (${receipt}).id !== ${JSON.stringify(replacedReceiptID)} &&
      document.activeElement === (${readingAnchor})`)).timed_out) {
      throw new Error("Saving the replacement did not preserve the reader's focus on the project link");
    }

    const briefURL = input.origin + "/changes/briefs/" + encodeURIComponent(id);
    const architectHeaders = { Authorization: "Bearer " + input.brief_guide, "Content-Type": "application/json" };
    const opened = await fetch(briefURL + "/open", { method: "POST", headers: architectHeaders });
    if (!opened.ok) throw new Error("The Architect could not reopen the direction: " + opened.status);
    const currentBrief = await opened.json();
    const clarification = await fetch(briefURL + "/correction-response", {
      method: "PUT",
      headers: architectHeaders,
      body: JSON.stringify({
        previous_revision: currentBrief.outcomes.revision,
        response: { type: "needs_clarification", value: { reason: "Which scan should warehouse staff see?" } },
      }),
    });
    if (!clarification.ok) throw new Error("The Architect could not request clarification: " + clarification.status);
    const { revision: clarificationRevision } = await clarification.json();
    const clarificationReceipt = `Array.from(document.querySelectorAll('section[aria-label="Corrections to this request"] .brief-correction-receipt'))
      .find(receipt => receipt.textContent.includes('Needs clarification'))`;
    const retarget = `Array.from((${clarificationReceipt})?.querySelectorAll('button') ?? [])
      .find(button => button.textContent.trim() === 'Replace correction')`;
    if ((await until(tab, `Boolean(${retarget})`)).timed_out) {
      throw new Error("The clarification did not offer a replacement in Corrections");
    }
    await evaluate(tab, `(${sourceAction}).click(), true`);
    const privateSources = `document.querySelector('#workspace-private-source-reads[open]')`;
    if ((await until(tab, `Boolean(${privateSources})`)).timed_out) {
      throw new Error("Discover did not open the private observations");
    }
    const lateSource = await fetch(briefURL + "/source-reads", {
      method: "POST",
      headers: architectHeaders,
      body: JSON.stringify({ source_reads: [{
        label: "Carrier timestamps", locator: "/evidence/carrier-timestamps.md",
        observed: "The carrier reports scans in local time.",
      }] }),
    });
    if (!lateSource.ok || (await lateSource.json()).added !== 1) {
      throw new Error("The Architect could not add a private source while waiting for clarification: " + lateSource.status);
    }
    if ((await until(tab, `(${privateSources})?.textContent.includes('/evidence/carrier-timestamps.md')`)).timed_out) {
      throw new Error("Discover did not show the new private observation");
    }
    await evaluate(tab, `document.querySelector('#workspace-private-source-reads-close').click(), true`);
    const clarificationReceiptID = await evaluate(tab, `(${clarificationReceipt}).id`);
    const correctionID = clarificationReceiptID.replace("highbay-brief-correction-", "");
    const useScope = `document.querySelector('main button[aria-label="Use scope for the replacement correction"]')`;
    const useOutcome = `document.querySelector('main button[aria-label^="Use outcome 1: See which parcels should arrive today."]')`;
    // On a short phone the clarification sits far below the rows it can move
    // to. The keyboard reaches the question above them and comes back.
    const replacementQuestion = `document.querySelector('main .brief-replacement-prompt > p')`;
    const cancelReplacement = `Array.from(document.querySelectorAll('main .brief-replacement-prompt button'))
      .find(button => button.textContent.trim() === 'Cancel replacement')`;
    const onScreen = (element) => `(() => {
      const box = (${element})?.getBoundingClientRect();
      return box !== undefined && box.top >= document.querySelector('.workspace-bar').getBoundingClientRect().bottom &&
        box.bottom <= innerHeight;
    })()`;
    const press = async (key, code, keyCode, text) => {
      const keyEvent = { key, code, windowsVirtualKeyCode: keyCode };
      await dt.send("Input.dispatchKeyEvent", { type: "keyDown", ...keyEvent, ...(text ? { text, unmodifiedText: text } : {}) }, tab.sessionId);
      await dt.send("Input.dispatchKeyEvent", { type: "keyUp", ...keyEvent }, tab.sessionId);
    };
    await setViewport(tab, 390, 667, true);
    await evaluate(tab, `(${retarget}).scrollIntoView({ block: "center" }), (${retarget}).focus(), true`);
    await press("Enter", "Enter", 13, "\r");
    if ((await until(tab, `document.activeElement === ${replacementQuestion} && ${onScreen(replacementQuestion)} &&
      ${onScreen(useOutcome)}`)).timed_out) {
      throw new Error("Replace correction did not bring the keyboard to the replacement question on a short phone");
    }
    await press("Tab", "Tab", 9);
    if (!(await evaluate(tab, `document.activeElement === (${cancelReplacement})`))) {
      throw new Error("Tab from the replacement question did not reach Cancel replacement");
    }
    await press("Enter", "Enter", 13, "\r");
    if ((await until(tab, `!(${retarget}).disabled && document.activeElement === (${retarget}) && ${onScreen(retarget)}`)).timed_out) {
      throw new Error("Cancel replacement did not return the keyboard to Replace correction");
    }
    await press("Enter", "Enter", 13, "\r");
    if ((await until(tab, `document.activeElement === ${replacementQuestion}`)).timed_out) {
      throw new Error("Replace correction did not reopen the replacement question");
    }
    await setViewport(tab, 1440, 900);
    if ((await until(tab, `(${useScope})?.textContent.trim() === 'Use scope' &&
      (${useOutcome})?.textContent.trim() === 'Use outcome'`)).timed_out) {
      throw new Error("The replacement choices did not include their visible words in their accessible names");
    }
    await captureBriefScreens(tab, input.capture_directory, "brief-replacement-target");
    await evaluate(tab, `(${useOutcome}).click(), true`);
    const newTargetRow = `Array.from(document.querySelectorAll('main .ui-ledger-row')).find(row =>
      row.querySelector('.ui-ledger-index')?.textContent === '1' &&
      row.querySelector('.ui-ledger-body')?.textContent.includes('See which parcels should arrive today.'))`;
    const newTargetEditor = `(${newTargetRow})?.querySelector('.row-request')`;
    const saveRetarget = `(${newTargetEditor})?.querySelector('button[type="submit"]:enabled')`;
    if ((await until(tab, `(${newTargetEditor})?.querySelector('textarea')?.value === ${JSON.stringify(replacementWords)} &&
      (${saveRetarget})?.textContent.trim() === 'Save replacement'`)).timed_out) {
      throw new Error("Choosing outcome 1 did not keep the earlier correction words in its editor");
    }
    await holdCorrection();
    await evaluate(tab, `(${saveRetarget}).focus(), true`);
    await press("Enter", "Enter", 13, "\r");
    if ((await until(tab, 'typeof window.__releaseCorrection === "function"')).timed_out) {
      throw new Error("The correction on outcome 1 did not start saving");
    }
    await evaluate(tab, `(${readingAnchor}).click(), true`);
    if ((await until(tab, `(${stageForReading})?.dataset.view === "project"`)).timed_out) {
      throw new Error("The person could not leave Discover during the correction save");
    }
    await evaluate(tab, "history.back(), true");
    if ((await until(tab, `(${stageForReading})?.dataset.view === "brief" && Boolean(${newTargetRow})`)).timed_out) {
      throw new Error("The person could not reopen the same request before the correction save finished");
    }
    const retargeted = dt.waitForEvent((event) => event.sessionId === tab.sessionId &&
      event.method === "Network.requestWillBeSent" && event.params.request.method === "POST" &&
      event.params.request.url === briefURL + "/corrections", "saving the replacement on outcome 1");
    await evaluate(tab, "window.__releaseCorrection(), true");
    const retargetedRequestID = (await retargeted).params.requestId;
    const { postData: retargetedData } = await dt.send("Network.getRequestPostData",
      { requestId: retargetedRequestID }, tab.sessionId);
    const retargetedInput = JSON.parse(retargetedData);
    if (retargetedInput.replaces !== correctionID || retargetedInput.outcomes_revision !== clarificationRevision ||
      retargetedInput.text !== replacementWords || retargetedInput.subject?.target?.type !== "outcome" ||
      retargetedInput.subject.target.value.number !== 1) {
      throw new Error("The replacement did not use the selected outcome and the saved clarification revision");
    }
    if ((await until(tab, `(${newTargetRow})?.querySelector('.brief-correction-receipt')?.textContent.includes('Waiting for the Architect') &&
      document.getElementById(${JSON.stringify(clarificationReceiptID)})?.textContent.includes('Replaced by a later correction')`)).timed_out) {
      throw new Error("Discover did not show the saved replacement on outcome 1 and keep the earlier receipt");
    }
    const keptReturnFocus = await evaluate(tab, `new Promise(resolve => {
      requestAnimationFrame(() => requestAnimationFrame(() => {
        resolve(document.activeElement !== (${newTargetRow})?.querySelector('.brief-correction-receipt'));
      }));
    })`);
    if (!keptReturnFocus) throw new Error("Saving the correction took focus after the person reopened Discover");

    // Read farther down the same request while each replacement is saving.
    // Keep focus on Save so a focus change cannot cancel either scroll case.
    await setViewport(tab, 390, 667, true);
    const targetReceipt = `(${newTargetRow})?.querySelector('.brief-correction-receipt')`;
    const targetReplace = `Array.from((${targetReceipt})?.querySelectorAll('button') ?? [])
      .find(button => button.textContent.trim() === 'Replace correction')`;
    const scrollTop = `(() => {
      const position = ${scrollPosition};
      return Math.max(position.stage, position.body, position.document);
    })()`;
    const scrollFailures = [];
    for (const [label, scroll] of [
      ["wheel", () => dt.send("Input.dispatchMouseEvent", {
        type: "mouseWheel", x: 190, y: 470, deltaX: 0, deltaY: 540,
      }, tab.sessionId)],
      ["Page Down", () => press("PageDown", "PageDown", 34)],
    ]) {
      const oldID = await evaluate(tab, `(${targetReceipt}).id`);
      await evaluate(tab, `(${targetReplace}).click(), true`);
      if ((await until(tab, `Boolean(${saveRetarget})`)).timed_out) {
        throw new Error("The correction did not reopen for the " + label + " check");
      }
      await dt.send("Input.insertText", { text: " " + label + " check." }, tab.sessionId);
      await holdCorrection();
      await evaluate(tab, `window.__scrollSave = (${saveRetarget}), window.__scrollSave.focus(), true`);
      await press("Enter", "Enter", 13, "\r");
      if ((await until(tab, `typeof window.__releaseCorrection === "function" &&
        document.activeElement === window.__scrollSave`)).timed_out) {
        throw new Error("Save did not keep keyboard focus before the " + label + " check");
      }
      const before = await evaluate(tab, scrollTop);
      await scroll();
      if ((await until(tab, `${scrollTop} > ${before} + 150 &&
        document.activeElement === window.__scrollSave`)).timed_out) {
        const after = await evaluate(tab, `({ position: ${scrollPosition}, focused: document.activeElement === window.__scrollSave,
          button: window.__scrollSave.getBoundingClientRect().toJSON() })`);
        throw new Error(label + " did not move the reading position while Save kept focus: " + JSON.stringify({ before, after }));
      }
      await evaluate(tab, "window.__releaseCorrection(), true");
      if ((await until(tab, `(${targetReceipt})?.id && (${targetReceipt}).id !== ${JSON.stringify(oldID)}`)).timed_out) {
        throw new Error("The replacement did not appear after " + label);
      }
      const reading = await evaluate(tab, `new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(() => {
        const receipt = ${targetReceipt};
        resolve({ focused: document.activeElement === receipt, top: receipt.getBoundingClientRect().top, scroll: ${scrollTop} });
      })))`);
      if (reading.focused || reading.scroll <= before + 75) {
        scrollFailures.push({ label, before, ...reading });
      }
    }
    if (scrollFailures.length > 0) {
      throw new Error("Saving a correction interrupted the reader's scroll: " + JSON.stringify(scrollFailures));
    }

    // Long quoted parents must ellipsize inside .channel-body without pushing
    // the reply prose into horizontal overflow at mid-width viewports (756px).
    await setViewport(tab, 756, 820, false);
    await openChannelFromAgents();
    const longParentText = "Long parent context describing parcel arrival scan rules and warehouse transfer checkpoints in detail. ".repeat(3).trim();
    await evaluate(tab, `(() => {
      const field = document.querySelector('.workspace-channel textarea');
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value").set.call(field, ${JSON.stringify(longParentText)});
      field.dispatchEvent(new Event("input", { bubbles: true }));
      return true;
    })()`);
    await until(tab, `!document.querySelector('.workspace-channel button[type="submit"]').disabled`);
    await evaluate(tab, `document.querySelector('.workspace-channel button[type="submit"]').click(), true`);
    const parentPosted = await until(tab, `Array.from(document.querySelectorAll('.channel-body')).some((el) => el.textContent.includes('warehouse transfer checkpoints'))`);
    if (parentPosted.timed_out) throw new Error("The long parent message did not appear in Project channel");
    await evaluate(tab, `(() => {
      const line = Array.from(document.querySelectorAll('.channel-line')).find((el) => el.textContent.includes('warehouse transfer checkpoints'));
      line?.querySelector('.channel-reply-action button')?.click();
      return true;
    })()`);
    const replyDraftReady = await until(tab, `document.querySelector('.channel-reply-draft') !== null`);
    if (replyDraftReady.timed_out) throw new Error("Reply did not open the quoted reply draft");
    await evaluate(tab, `(() => {
      const field = document.querySelector('.workspace-channel textarea');
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value").set.call(field, "Short quoted reply answer.");
      field.dispatchEvent(new Event("input", { bubbles: true }));
      return true;
    })()`);
    await until(tab, `!document.querySelector('.workspace-channel button[type="submit"]').disabled`);
    await evaluate(tab, `document.querySelector('.workspace-channel button[type="submit"]').click(), true`);
    const quotedRendered = await until(tab, `document.querySelector('.channel-quote .ui-link-button') !== null &&
      document.querySelector('.workspace-messages')?.textContent.includes('Short quoted reply answer.')`);
    if (quotedRendered.timed_out) throw new Error("The quoted reply did not appear in Project channel");
    const channelLayout = await evaluate(tab, `(() => {
      const transcript = document.querySelector('.workspace-transcript');
      const body = document.querySelector('.channel-quote')?.closest('.channel-body');
      return {
        scrollWidth: transcript.scrollWidth,
        clientWidth: transcript.clientWidth,
        bodyRight: body ? body.getBoundingClientRect().right : 0,
        transcriptRight: transcript.getBoundingClientRect().right,
      };
    })()`);
    if (channelLayout.scrollWidth > channelLayout.clientWidth + 1 || channelLayout.bodyRight > channelLayout.transcriptRight + 1) {
      throw new Error("Long quoted parent overflowed Project channel at 756px: " + JSON.stringify(channelLayout));
    }
    await setViewport(tab, 1280, 820, false);
    await navigate(tab, input.origin + "/views?change=" + encodeURIComponent(id));
    const reopened = await until(tab, `document.querySelector('.ui-ledger')?.textContent.includes('Find parcels with a missing scan.') &&
      document.querySelector('.brief-original')?.textContent.includes('parcel-notes.txt')`);
    if (reopened.timed_out) throw new Error("The outcomes and original brief did not reopen together");
  }
  facts.brief = { empty: !empty.timed_out, files: !files.timed_out, saved: !saved.timed_out, read: !read.timed_out };
  await dt.send("Target.closeTarget", { targetId: tab.targetId });
}

// confirmLiveRestart answers the confirmation a restart of a live managed
// terminal asks first, choosing the dialog's Restart action.
async function confirmLiveRestart(tab) {
  if ((await until(tab, `document.querySelector("#restart-role")?.open === true`)).timed_out) {
    throw new Error("Restarting a live terminal did not ask first");
  }
  await evaluate(tab, `Array.from(document.querySelectorAll("#restart-role button"))
    .find((button) => button.textContent.trim().startsWith("Restart "))?.click(), true`);
}

// checkFirstManagedTurnRecovery uses the first request's actual managed
// launch and restarts it through the workspace before the Architect opens it.
async function checkFirstManagedTurnRecovery(tab, input) {
  const completion = await fetch(input.origin + "/__test/finish-first-agent-turn", { method: "POST" });
  if (!completion.ok) throw new Error("Could not report the managed Architect's first completed turn");
  const needsYou = 'document.getElementById("highbay-needs-you-toggle")';
  const panel = 'document.querySelector("#highbay-agents[data-state=open][data-tab=activity]")';
  const restart = `Array.from((${panel})?.querySelectorAll("[data-activity-recovery]") ?? [])
    .find((button) => button.textContent.trim() === "Restart Architect")`;
  const openTray = async () => {
    if (!(await evaluate(tab, 'document.getElementById("highbay-needs-you-tray") !== null'))) {
      await evaluate(tab, `(${needsYou}).click(), true`);
    }
    if ((await until(tab, 'document.getElementById("highbay-needs-you-tray")?.textContent.includes("Finished the first turn without using Highbay")')).timed_out) {
      throw new Error("Needs you did not show the Architect's completed turn");
    }
  };
  if ((await until(tab, `(${needsYou}) !== null &&
    document.querySelector("main")?.textContent.includes("The Architect hasn’t opened this request")`)).timed_out) {
    throw new Error("The first turn without Highbay tools did not ask for recovery");
  }
  // workingShelf measures a hidden copy of the collapsed Agents box showing a
  // working agent's long status, beside the width the page has for it. Below
  // 1360 px the box is a bar across that width; wider, it floats at 384 px.
  const workingShelf = `(() => {
    const shelf = document.querySelector(".workspace-activity-panel");
    const working = shelf.cloneNode(true);
    working.dataset.tone = "working";
    working.style.visibility = "hidden";
    working.querySelector(".activity-panel-header").removeAttribute("data-compact-action");
    working.querySelector(".activity-panel-compact-action").closest("button").remove();
    working.querySelector(".activity-panel-line").textContent =
      "Architect · Reviewing the pickup questions and recovery choices for the next design revision";
    shelf.after(working);
    const width = working.getBoundingClientRect().width;
    working.remove();
    return { width, available: document.body.clientWidth };
  })()`;
  for (const [width, height, textScale] of [[1280, 820, 1], [390, 844, 1], [1280, 820, 1.25]]) {
    await setViewport(tab, width, height, width === 390);
    const shelf = ".workspace-activity-panel";
    if ((await until(tab, `window.innerWidth === ${width} &&
      document.querySelector("${shelf} .activity-panel-line")?.textContent.includes("Architect")`)).timed_out) {
      throw new Error(`The collapsed recovery shelf was missing at ${width}px`);
    }
    const label = await evaluate(tab, `(() => {
      const shelf = document.querySelector("${shelf}");
      const buttons = Array.from(shelf.querySelectorAll(".activity-panel-header > button"));
      const previous = buttons.map((button) => button.style.fontSize);
      if (${textScale} !== 1) {
        for (const button of buttons) {
          button.style.fontSize = parseFloat(getComputedStyle(button).fontSize) * ${textScale} + "px";
        }
      }
      try {
        const line = shelf.querySelector(".activity-panel-line");
        const title = line.querySelector("strong");
        const action = buttons[1];
        const caption = action.querySelector(".activity-panel-compact-action").getBoundingClientRect();
        const subject = action.querySelector(".activity-panel-compact-action > span").getBoundingClientRect();
        const fullActionVisible = subject.bottom <= caption.bottom + 1 && subject.right <= caption.right + 1;
        return {
          text: line.textContent.trim(),
          width: line.clientWidth,
          contentWidth: line.scrollWidth,
          titleFits: title.scrollWidth <= title.clientWidth,
          accessibleAction: action.getAttribute("aria-label"),
          fullActionVisible,
        };
      } finally {
        buttons.forEach((button, i) => { button.style.fontSize = previous[i]; });
      }
    })()`);
    if (label.contentWidth > label.width || label.width === 0 || !label.titleFits) {
      throw new Error(`The collapsed recovery label was truncated at ${width}px and ${textScale * 100}% text: ${JSON.stringify(label)}`);
    }
    // Needs you in the bar already says the person is needed; the box names
    // the agent once, beside its Restart action.
    if (label.text !== "Architect") {
      throw new Error(`The collapsed recovery label should name only the agent: ${label.text}`);
    }
    if (label.accessibleAction !== "Restart Architect" || (textScale === 1 && !label.fullActionVisible)) {
      throw new Error(`The shelf lost the named Restart action at ${width}px: ${JSON.stringify(label)}`);
    }
    if (width === 1280 && textScale === 1) {
      const working = await evaluate(tab, workingShelf);
      if (Math.abs(working.width - working.available) > 1) {
        throw new Error(`At 1280px a working agent's long status made the Agents bar ${working.width}px wide ` +
          `in a ${working.available}px page`);
      }
    }
  }
  await captureBriefScreens(tab, input.capture_directory, "first-turn-shelf");
  await setViewport(tab, 1440, 900);
  const floating = await evaluate(tab, workingShelf);
  if (floating.width > 385) {
    throw new Error(`A working agent's long status widened the 384 px Agents box to ${floating.width}px`);
  }
  await openTray();
  await captureBriefScreens(tab, input.capture_directory, "first-turn-needs-you", openTray);
  const beforeReload = await evaluate(tab, "performance.timeOrigin");
  await tab.dt.send("Page.reload", {}, tab.sessionId);
  if ((await until(tab, `performance.timeOrigin !== ${beforeReload} && (${needsYou}) !== null`)).timed_out) {
    throw new Error("The recovery notice disappeared when the request reopened");
  }
  await openTray();
  await evaluate(tab, `Array.from(document.querySelectorAll("#highbay-needs-you-tray button"))
    .find((button) => button.textContent.trim() === "Open activity").click(), true`);
  if ((await until(tab, `(${restart}) !== undefined && document.activeElement === (${restart}) &&
    (${panel})?.textContent.includes("The Architect finished its first turn without using Highbay")`)).timed_out) {
    throw new Error("Open activity did not reveal and focus Restart Architect");
  }
  await captureBriefScreens(tab, input.capture_directory, "first-turn-recovery");
  await evaluate(tab, `(${restart}).click(), true`);
  await confirmLiveRestart(tab);
  if ((await until(tab, `(${restart}) === undefined && (${needsYou}) === null`)).timed_out) {
    const details = await evaluate(tab, `(${panel})?.innerText`);
    throw new Error("Restart Architect did not clear the recovery notice. " + details);
  }
  await captureBriefScreens(tab, input.capture_directory, "first-turn-restarted");
  await checkManagedLaunchRefusal(tab, input);
  await evaluate(tab, 'document.getElementById("highbay-dock-close")?.click(), true');
  if ((await until(tab, 'document.querySelector("#highbay-agents[data-state=open]") === null')).timed_out) {
    throw new Error("Closing Agents after restart did not return to the request");
  }
  await setViewport(tab, 1440, 900);
}

// checkManagedLaunchRefusal exercises the retry controls after a failed replacement.
async function checkManagedLaunchRefusal(tab, input) {
  await setViewport(tab, 1440, 900);
  const modelsAction = `Array.from(document.querySelectorAll("#highbay-agents button"))
    .find(button => button.textContent.trim() === "Models")`;
  const modelsPanel = 'document.querySelector("#highbay-agents-models[open] .models-controls")';
  const architectPermissions = `${modelsPanel}?.querySelector('[aria-label="Architect: Skip permission prompts"]')`;
  const modelAction = (label) => `Array.from(${modelsPanel}?.querySelectorAll("button") ?? [])
    .find(button => button.textContent.trim() === ${JSON.stringify(label)})`;
  const restartInModels = modelAction("Restart Architect");
  const startArchitect = modelAction("Start Architect");
  await evaluate(tab, `(${modelsAction}).click(), true`);
  const changeArchitectPermissions = async (enabled) => {
    if ((await until(tab, `(${architectPermissions})?.disabled === false &&
      (${architectPermissions}).checked === ${!enabled}`)).timed_out) {
      throw new Error("The Architect’s permission preference was unavailable during restart recovery");
    }
    await evaluate(tab, `(${architectPermissions}).click(), true`);
    if ((await until(tab, `(${architectPermissions})?.disabled === false &&
      (${architectPermissions}).checked === ${enabled}`)).timed_out) {
      throw new Error("The Architect’s permission preference was not saved during restart recovery");
    }
  };
  const configureLaunch = async (refuse) => {
    const response = await fetch(input.origin + "/__test/architect-launch?refuse=" + refuse, { method: "POST" });
    if (!response.ok) throw new Error("The fixture could not set the launch result: " + response.status);
  };
  await changeArchitectPermissions(true);
  await configureLaunch(true);
  if ((await until(tab, `(${restartInModels})?.disabled === false`)).timed_out) {
    throw new Error("Models did not offer to restart the running Architect");
  }
  await evaluate(tab, `(${restartInModels}).click(), true`);
  await confirmLiveRestart(tab);
  if ((await until(tab, `(${startArchitect})?.closest('.model-pending-line')?.querySelector('[role="alert"]')
      ?.textContent.startsWith("Couldn't restart Architect.") && !(${restartInModels})`)).timed_out) {
    const models = await evaluate(tab, `(() => {
      const panel = ${modelsPanel};
      return { open: panel !== null, restart: !!(${restartInModels}), start: !!(${startArchitect}),
        pending: Array.from(panel?.querySelectorAll(".model-pending-line") ?? [], line => line.textContent.trim().slice(0, 160)),
        alerts: Array.from(panel?.querySelectorAll('[role="alert"]') ?? [], alert => alert.textContent.trim().slice(0, 160)) };
    })()`);
    throw new Error(`The restart refusal did not follow the stopped Architect to Start in Models: ${JSON.stringify(models)}`);
  }
  if (!await evaluate(tab, `${modelsPanel}?.querySelector('[aria-label="Architect"] .model-status')?.textContent === "Couldn’t start"`)) {
    throw new Error("Models did not report the confirmed launch refusal");
  }
  await captureBriefScreens(tab, input.capture_directory, "models-restart-refused");
  await setViewport(tab, 1440, 900);
  await changeArchitectPermissions(false);
  await evaluate(tab, "document.getElementById('highbay-agents-models-close').click(), true");
  const channelTab = 'document.querySelector("#highbay-agents [role=tab][aria-controls$=content-channel]")';
  await evaluate(tab, `(${channelTab}).focus(), true`);
  const channelReceipt = "document.querySelector('.workspace-channel .delivery-status')";
  const quickReceipt = "document.querySelector('.quick-message-popover .delivery-status')";
  const receiptButton = (receipt) => `(${receipt})?.querySelector(".delivery-actions button")`;
  const refusedReceipt = (receipt) => `(() => {
    const row = ${receipt};
    const button = ${receiptButton(receipt)};
    const error = document.getElementById(button?.getAttribute("aria-describedby"));
    return row?.querySelector(".delivery-summary")?.textContent.includes("Architect isn’t running") &&
      button?.textContent.trim() === "Start Architect" &&
      error?.textContent.startsWith("Couldn't start Architect.") &&
      error.scrollWidth <= error.clientWidth;
  })()`;
  if ((await until(tab, `(${receiptButton(channelReceipt)})?.textContent.trim() === "Start Architect"`)).timed_out) {
    throw new Error("Project channel did not offer Start beside the unread message");
  }
  await evaluate(tab, `(${receiptButton(channelReceipt)}).click(), true`);
  if ((await until(tab, refusedReceipt(channelReceipt))).timed_out) {
    throw new Error("Project channel lost the Start refusal or changed the delivery status");
  }
  await captureBriefScreens(tab, input.capture_directory, "channel-start-refused");
  await setViewport(tab, 1440, 900);
  const activityTab = 'document.querySelector("#highbay-agents [role=tab][aria-controls$=content-activity]")';
  const activityRole = 'document.querySelector(\'#highbay-agents[data-tab="activity"] [data-activity-role][aria-label="Architect"]\')';
  const activityStart = `(${activityRole})?.querySelector("[data-activity-recovery]")`;
  const activityRefusal = `(${activityRole})?.querySelector('[role="alert"]')?.textContent.startsWith("Couldn't start Architect.")`;
  await evaluate(tab, `(${activityTab}).focus(), true`);
  if ((await until(tab, `(${activityStart})?.textContent.trim() === "Start"`)).timed_out) {
    throw new Error("Activity did not have a Start control for the stopped Architect");
  }
  const activityStatus = await evaluate(tab, `(${activityRole}).querySelector(".activity-panel-state")?.textContent`);
  if (!activityStatus?.includes("Last report") || (activityStatus.match(/Couldn’t start/g) ?? []).length !== 1) {
    throw new Error("Activity did not show the launch refusal once before the Architect’s last report: " + activityStatus);
  }
  const toggleQuickMessage = async () => {
    const key = { key: "j", code: "KeyJ", windowsVirtualKeyCode: 74, modifiers: 2 };
    await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", ...key }, tab.sessionId);
    await tab.dt.send("Input.dispatchKeyEvent", { type: "keyUp", ...key }, tab.sessionId);
  };
  await toggleQuickMessage();
  if ((await until(tab, refusedReceipt(quickReceipt))).timed_out) {
    throw new Error("Quick message did not show the same unread message and Start refusal");
  }
  if (!await evaluate(tab, `(${activityStart})?.getClientRects().length > 0 && !(${activityRefusal})`)) {
    throw new Error("Quick message and the visible Activity row both reported the delivery refusal");
  }
  if (!await evaluate(tab, `(() => {
    const input = document.querySelector(".quick-message-popover textarea");
    const descriptionIDs = input?.getAttribute("aria-describedby")?.trim().split(/\\s+/) ?? [];
    const descriptions = descriptionIDs.map(id => document.getElementById(id)?.textContent.trim());
    const shortcutHint = "Enter to send · Shift+Enter for a new line · Esc to close";
    return input?.placeholder === "Write a message" &&
      descriptions.includes("Everyone in Project channel can read your message.") &&
      descriptions.filter(text => text === shortcutHint).length === 1;
  })()`)) {
    throw new Error("Quick message did not describe the channel audience and keep all shortcuts in one editor hint");
  }
  await setViewport(tab, 320, 844, true);
  if (!await evaluate(tab, `(() => {
    const foot = document.querySelector(".quick-message-foot");
    const hint = foot.querySelector(".quick-message-hint");
    const send = foot.querySelector('button[type="submit"]');
    const text = hint.getBoundingClientRect();
    const button = send.getBoundingClientRect();
    return hint.scrollWidth <= hint.clientWidth && text.right <= button.left &&
      Math.abs((text.top + text.bottom) / 2 - (button.top + button.bottom) / 2) <= 1;
  })()`)) {
    throw new Error("The Quick message shortcut hint pushed Send out of its row on a small phone");
  }
  await captureBriefScreens(tab, input.capture_directory, "quick-message-start-refused");
  await setViewport(tab, 1440, 900);
  await toggleQuickMessage();
  if ((await until(tab, `(${activityStart})?.disabled === false`)).timed_out) {
    throw new Error("Activity did not offer Start again after Quick message closed");
  }
  await evaluate(tab, `(${activityStart}).click(), true`);
  if ((await until(tab, activityRefusal)).timed_out) throw new Error("Activity lost its own Start refusal");
  await toggleQuickMessage();
  if ((await until(tab, `(${receiptButton(quickReceipt)})?.textContent.trim() === "Start Architect" &&
    !(${quickReceipt}).querySelector('[role="alert"]') && (${activityRefusal})`)).timed_out) {
    throw new Error("Quick message repeated the refusal from Activity's Start control");
  }
  await configureLaunch(false);
  await evaluate(tab, `(${receiptButton(quickReceipt)}).click(), true`);
  if ((await until(tab, `(${quickReceipt}) !== null && !(${receiptButton(quickReceipt)}) &&
    !(${quickReceipt}).querySelector('[role="alert"]')`)).timed_out) {
    throw new Error("A successful Start did not clear its failure and remove the retry control");
  }
  await toggleQuickMessage();
}

// Open the evidence for a named result, or the full retained run.
async function showBaselineLog(tab, test, pkg) {
  const name = test === undefined ? null : "View " + test + " in " + pkg;
  const show = `Array.from(document.querySelectorAll('[data-baseline-output] button'))
    .find(button => ${name === null
      ? "button.textContent.trim() === 'Full check log'"
      : "button.getAttribute('aria-label') === " + JSON.stringify(name)})`;
  if ((await until(tab, `Boolean(${show})`)).timed_out) throw new Error("The results did not offer the expected saved log");
  await evaluate(tab, `(${show}).click(), true`);
}

// Activate an evidence control with pointer input so the browser handles
// focus before opening or closing the pane.
async function activateLogControl(tab, control) {
  const target = await evaluate(tab, `(() => {
    const button = ${control};
    button.scrollIntoView({block:"center", behavior:"instant"});
    const bounds = button.getBoundingClientRect();
    return { x: bounds.x + bounds.width / 2, y: bounds.y + bounds.height / 2 };
  })()`);
  for (const type of ["mousePressed", "mouseReleased"]) {
    await tab.dt.send("Input.dispatchMouseEvent", { ...target, type, button: "left", clickCount: 1 }, tab.sessionId);
  }
}

// pressInAgents clicks one control of the Agents panel with real pointer input,
// after the panel is in place. A control pressed while the panel slides in can
// move before the release, and then the click goes to something else. name says
// which control was missed, and the error says where each event landed.
async function pressInAgents(tab, control, name) {
  if ((await until(tab, `(${AGENTS_DOCK_SETTLED}) && Boolean(${control})`)).timed_out) {
    throw new Error(`Agents did not settle open with ${name}.`);
  }
  const target = await evaluate(tab, `(() => {
    const button = ${control};
    if (!button || button.disabled || !(${AGENTS_DOCK_SETTLED})) return null;
    button.scrollIntoView({ block: 'center', behavior: 'instant' });
    const bounds = button.getBoundingClientRect();
    const x = bounds.left + bounds.width / 2;
    const y = bounds.top + bounds.height / 2;
    if (!button.contains(document.elementFromPoint(x, y))) return null;
    // Record whether this button received each event without measuring layout
    // or looking for a new button between the press and release.
    const recording = new AbortController();
    const seen = {};
    for (const type of ['pointerdown', 'pointerup', 'click']) {
      window.addEventListener(type, (event) => {
        seen[type] = {
          hit: event.target instanceof Node && button.contains(event.target),
          connected: button.isConnected,
        };
      }, { capture: true, once: true, signal: recording.signal });
    }
    window.__agentsPress = { button, seen, stop: () => recording.abort() };
    return { x, y };
  })()`);
  if (target === null) throw new Error(`A pointer cannot reach ${name} in the settled Agents panel.`);
  for (const type of ["mousePressed", "mouseReleased"]) {
    await tab.dt.send("Input.dispatchMouseEvent", { ...target, type, button: "left", clickCount: 1 }, tab.sessionId);
  }
  const landed = await evaluate(tab, `(() => {
    const { button, seen, stop } = window.__agentsPress;
    stop();
    delete window.__agentsPress;
    const bounds = button.getBoundingClientRect();
    return { ...seen, top: bounds.top, bottom: bounds.bottom, settled: ${AGENTS_DOCK_SETTLED} };
  })()`);
  if (!landed.click?.hit) {
    throw new Error(`The click on ${name} missed it: ${JSON.stringify({ pressedAt: target.y, ...landed })}`);
  }
}

// checkExpandedTerminalKeyboard proves an expanded terminal shows its last
// rows, that Ctrl+Shift+Escape leaves the terminal for All agents, and that
// Tab and Shift+Tab reach only what is in view: the panel and the top bar.
// The terminal itself takes Tab as input, so the forward walk ends there.
async function checkExpandedTerminalKeyboard(tab, escape, captureQuickMessage) {
  const screen = `(() => {
    const rect = document.querySelector("#highbay-agents .workspace-terminal .xterm-screen")?.getBoundingClientRect();
    return { bottom: rect === undefined ? null : Math.round(rect.bottom), height: innerHeight };
  })()`;
  const fitted = await until(tab, `(() => {
    const bounds = ${screen};
    return bounds.bottom !== null && bounds.bottom <= bounds.height;
  })()`);
  if (fitted.timed_out) {
    throw new Error(`The expanded terminal's last rows were outside the window: ${JSON.stringify(await evaluate(tab, screen))}`);
  }
  const terminalInput = `document.querySelector('#highbay-agents .workspace-terminal .xterm-helper-textarea')`;
  await evaluate(tab, `(${terminalInput}).focus(), true`);
  await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", ...escape }, tab.sessionId);
  await tab.dt.send("Input.dispatchKeyEvent", { type: "keyUp", ...escape }, tab.sessionId);
  if ((await until(tab, "document.activeElement?.id === 'highbay-terminal-back'")).timed_out) {
    throw new Error("Ctrl+Shift+Escape did not leave the expanded terminal for All agents");
  }
  const place = `(() => {
    const element = document.activeElement;
    if (element === null || element === document.body) return "outside the page";
    if (element.matches(".xterm-helper-textarea")) return "terminal";
    const shown = element.closest("#highbay-agents, .workspace-top, #highbay-skip-link") !== null &&
      getComputedStyle(element).visibility === "visible";
    return shown ? "in view" : "behind: " + (element.id || element.getAttribute("aria-label") || element.textContent.trim().slice(0, 40));
  })()`;
  const behind = [];
  for (const modifiers of [0, 8]) {
    await evaluate(tab, `document.getElementById("highbay-terminal-back").focus(), true`);
    for (let step = 0; step < 30; step++) {
      const tabKey = { key: "Tab", code: "Tab", windowsVirtualKeyCode: 9, modifiers };
      await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", ...tabKey }, tab.sessionId);
      await tab.dt.send("Input.dispatchKeyEvent", { type: "keyUp", ...tabKey }, tab.sessionId);
      const reached = await evaluate(tab, place);
      if (reached.startsWith("behind")) behind.push(reached);
      if (reached === "terminal") break;
    }
  }
  if (behind.length > 0) {
    throw new Error(`Keyboard focus moved behind the expanded terminal: ${JSON.stringify(behind)}`);
  }
  // A surface that floats above the terminal stays shown: Ctrl+J from All
  // agents opens the quick message in view with its editor focused, and the
  // same shortcut closes it.
  await evaluate(tab, `document.getElementById("highbay-terminal-back").focus(), true`);
  const quickMessage = async () => {
    const key = { key: "j", code: "KeyJ", windowsVirtualKeyCode: 74, modifiers: 2 };
    await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", ...key }, tab.sessionId);
    await tab.dt.send("Input.dispatchKeyEvent", { type: "keyUp", ...key }, tab.sessionId);
  };
  await quickMessage();
  const shown = `(() => {
    const popover = document.querySelector(".quick-message-popover");
    const input = popover?.querySelector("textarea");
    if (input === null || input === undefined || document.activeElement !== input) return false;
    const bounds = input.getBoundingClientRect();
    return getComputedStyle(popover).visibility === "visible" &&
      input.contains(document.elementFromPoint((bounds.left + bounds.right) / 2, (bounds.top + bounds.bottom) / 2));
  })()`;
  if ((await until(tab, shown)).timed_out) {
    throw new Error("The quick message opened hidden behind the expanded terminal");
  }
  if (captureQuickMessage) {
    const settled = await until(tab, `document.querySelector('.quick-message-popover')?.getAnimations()
      .every((animation) => !animation.pending && animation.playState !== 'running')`);
    if (settled.timed_out) throw new Error("Quick Message did not finish opening.");
    await captureQuickMessage();
  }
  await quickMessage();
  if ((await until(tab, `document.querySelector(".quick-message-popover") === null`)).timed_out) {
    throw new Error("Ctrl+J did not close the quick message it opened over the expanded terminal");
  }
}

// Ask the browser to activate whichever control actually has keyboard focus.
async function pressEnter(tab) {
  await tab.dt.send("Input.dispatchKeyEvent", {
    type: "keyDown", key: "Enter", code: "Enter", windowsVirtualKeyCode: 13, text: "\r", unmodifiedText: "\r",
  }, tab.sessionId);
  await tab.dt.send("Input.dispatchKeyEvent", { type: "keyUp", key: "Enter", code: "Enter", windowsVirtualKeyCode: 13 }, tab.sessionId);
}

// Find the name of a Discover goal separately from the description in its button.
function discoverGoal(label) {
  return `Array.from(document.querySelectorAll('.discover-goals button')).find(button =>
    button.querySelector('strong')?.textContent.trim() === ${JSON.stringify(label)})`;
}

// Opening the log menu through pointer input exercises Radix's focus transfer.
async function chooseLogOption(tab, label) {
  const option = `Array.from(document.querySelectorAll('[role=menuitem]'))
    .find(item => item.textContent.trim() === ${JSON.stringify(label)})`;
  await activateLogControl(tab, `document.querySelector('[aria-label="Check log options"]')`);
  if ((await until(tab, `Boolean(${option})`)).timed_out) throw new Error("Missing log option " + label);
  await evaluate(tab, `(${option}).click(), true`);
}

// Find in a named test can reveal a hit clipped by the outer evidence pane.
async function checkNamedTestFind(tab) {
  const reader = `document.querySelector('[data-baseline-output] .dp-body')`;
  await setViewport(tab, 390, 340, true);
  await chooseLogOption(tab, "Find in loaded output");
  const clipped = await until(tab, `(() => {
    const pane = ${reader};
    const search = pane.querySelector('input[type=search]');
    const output = pane.querySelector('.check-output-text').getBoundingClientRect();
    const frame = pane.getBoundingClientRect();
    return document.activeElement === search && search.getBoundingClientRect().bottom < frame.bottom &&
      output.bottom > frame.bottom;
  })()`);
  if (clipped.timed_out) throw new Error("The narrow pane did not clip the named test output below Find.");
  await tab.dt.send("Input.insertText", { text: "example.com/orders/internal/calc" }, tab.sessionId);
  const revealed = await until(tab, `(() => {
    const pane = ${reader};
    const hit = pane.querySelector('mark')?.getBoundingClientRect();
    const search = pane.querySelector('.check-output-search');
    const bounds = pane.getBoundingClientRect();
    return hit && hit.top >= Math.max(bounds.top, search.getBoundingClientRect().bottom) - 1 &&
      hit.bottom <= bounds.bottom + 1 && document.activeElement === search.querySelector('input');
  })()`);
  if (revealed.timed_out) throw new Error("Find left the named test match outside the evidence pane.");
  await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27 }, tab.sessionId);
  await setViewport(tab, 1440, 900);
}

// Interrupt the continuation only. Navigation must abort the held read,
// and retry after a server failure must continue from the retained cursor.
async function interruptBaselineLogRead(tab) {
  const readState = "window.__checkReadFixture";
  await evaluate(tab, `(() => {
    const original = window.fetch;
    const state = window.__checkReadFixture = { original, mode: 'hold', starts: 0, cursors: [] };
    window.fetch = (route, options) => {
      if (route !== '/workspace/check/output') return original(route, options);
      const request = JSON.parse(options.body);
      if (!request.cursor) {
        state.starts += 1;
        return original(route, options);
      }
      state.cursors.push(request.cursor);
      if (state.mode === 'hold') {
        return new Promise((resolve, reject) => {
          const abort = () => {
            state.aborted = true;
            delete state.deliver;
            reject(options.signal.reason);
          };
          options.signal.addEventListener('abort', abort, { once: true });
          state.deliver = () => {
            options.signal.removeEventListener('abort', abort);
            delete state.deliver;
            state.mode = 'read';
            original(route, options).then(resolve, reject);
          };
        });
      }
      if (state.mode === 'fail') {
        state.mode = 'read';
        return Promise.resolve(new Response('{}', { status: 502 }));
      }
      return original(route, options);
    };
    return true;
  })()`);
  try {
    await showBaselineLog(tab);
    if ((await until(tab, `${readState}.cursors.length === 1`)).timed_out) {
      throw new Error("The full log did not request the second saved page");
    }
    await activateLogControl(tab, `document.querySelector('[data-baseline-output] .dp-close')`);
    if ((await until(tab, `${readState}.aborted && document.activeElement?.textContent.trim() === 'View test results'`)).timed_out) {
      const actual = await evaluate(tab, `({
        aborted: ${readState}.aborted,
        focus: document.activeElement?.textContent.trim().slice(0, 60),
      })`);
      throw new Error("Closing the log did not abort the read and restore project focus: " + JSON.stringify(actual));
    }
    await evaluate(tab, `${readState}.mode = 'fail'; true`);
    await evaluate(tab, "document.activeElement.click(), true");
    await showBaselineLog(tab);
    const retry = `Array.from(document.querySelectorAll('[data-baseline-output] button'))
      .find(button => button.textContent.trim() === 'Retry log read')`;
    if ((await until(tab, `Boolean(${retry}) && document.querySelector('[data-baseline-output] pre')?.textContent.includes('Running Go tests')`)).timed_out) {
      throw new Error("A later read failure did not preserve available output and offer retry");
    }
    await evaluate(tab, `${readState}.mode = 'hold'; (${retry}).click(); true`);
    if ((await until(tab, `${readState}.starts === 2 && ${readState}.cursors.length === 3 &&
      ${readState}.cursors[1] === ${readState}.cursors[2] && Boolean(${readState}.deliver)`)).timed_out) {
      throw new Error("Retry did not resume the failed cursor");
    }
    const log = "document.querySelector('[data-baseline-output] .check-output-text')";
    const atEnd = `(() => {
      const log = ${log};
      const pane = log.closest('.dp-body');
      const bottom = log.lastElementChild.getBoundingClientRect().bottom;
      const bounds = pane.getBoundingClientRect();
      return document.activeElement === log && pane.scrollHeight - pane.clientHeight - pane.scrollTop <= 1 &&
        bottom >= bounds.top && bottom <= bounds.bottom + 1;
    })()`;
    const finalText = `(${log}).lastElementChild.textContent.trimEnd().endsWith('example.com/orders/integration/check23')`;
    await evaluate(tab, `(${log}).focus({ preventScroll: true }), true`);
    const end = { key: "End", code: "End", windowsVirtualKeyCode: 35 };
    await tab.dt.send("Input.dispatchKeyEvent", { ...end, type: "keyDown" }, tab.sessionId);
    await tab.dt.send("Input.dispatchKeyEvent", { ...end, type: "keyUp" }, tab.sessionId);
    if ((await until(tab, `${atEnd} && !${finalText}`)).timed_out) {
      throw new Error("End did not reach the last received line before the continuation arrived");
    }
    await evaluate(tab, `${readState}.deliver(), true`);
    if ((await until(tab, `${finalText} && ${atEnd}`)).timed_out) {
      throw new Error("End during a full-log read did not reveal the final saved line when it arrived");
    }
  } finally {
    await evaluate(tab, `window.fetch = ${readState}.original; delete ${readState}; true`);
  }
}

// Find locates text crossing saved output boundaries. Copy returns the
// whole run even when the page displays one reading section.
async function checkLoadedBaselineLog(tab, input) {
  const output = "document.querySelector('[data-baseline-output] .check-output-text')";
  const marker = "check-output-page-marker";
  const tail = "example.com/orders/integration/check23";
  const ready = await until(tab, `Boolean(${output}) &&
    !document.querySelector('[data-baseline-output] [role=status]')?.textContent.includes('Reading saved output')`);
  if (ready.timed_out) throw new Error("The full check log did not finish reading");
  if (!await evaluate(tab, `(() => {
    const log = ${output};
    const section = getComputedStyle(log.firstElementChild);
    return section.backgroundColor === 'rgba(0, 0, 0, 0)' && section.color === getComputedStyle(log).color;
  })()`)) throw new Error("A log section did not use the continuous log's text and background colors");
  if (!await evaluate(tab, `document.querySelector('[data-baseline-output]').textContent.includes('Original output truncated.')`)) {
    throw new Error("The saved log did not disclose output dropped during capture");
  }
  await evaluate(tab, `(${output}).focus(), true`);
  await tab.dt.send("Input.dispatchKeyEvent", {
    type: "keyDown", key: "End", code: "End", windowsVirtualKeyCode: 35,
  }, tab.sessionId);
  if ((await until(tab, `(() => {
    const log = ${output};
    const bounds = log.lastElementChild.getBoundingClientRect();
    const pane = log.closest('.dp-body').getBoundingClientRect();
    return bounds.bottom <= pane.bottom + 1 && bounds.bottom >= pane.top;
  })()`)).timed_out) throw new Error("End did not reach the last line of the continuous log");
  await chooseLogOption(tab, "Find in saved output");
  if ((await until(tab, `document.activeElement?.getAttribute('aria-label') === 'Find in check output'`)).timed_out) {
    throw new Error("Find did not focus its field");
  }
  async function setQuery(query) {
    await evaluate(tab, `(() => {
      const field = document.querySelector('[data-baseline-output] input[type="search"]');
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value").set.call(field, ${JSON.stringify(query)});
      field.dispatchEvent(new Event("input", { bubbles: true }));
      return true;
    })()`);
  }
  await setQuery(marker);
  if ((await until(tab, `(${output})?.querySelector('mark')?.textContent.startsWith('check-output')`)).timed_out) {
    throw new Error("Find lost a match crossing a retained output page");
  }
  await setQuery(tail);
  if ((await until(tab, `(${output})?.querySelector('mark')?.textContent === ${JSON.stringify(tail)}`)).timed_out) {
    throw new Error("Find did not reach the late package error in the saved log");
  }
  const visibleMatch = `(() => {
    const mark = (${output})?.querySelector('mark')?.getBoundingClientRect();
    const body = document.querySelector('[data-baseline-output] .dp-body').getBoundingClientRect();
    const search = document.querySelector('[data-baseline-output] .check-output-search');
    return mark && mark.top >= body.top - 1 && mark.bottom <= body.bottom + 1 &&
      search.getBoundingClientRect().top <= body.top + 1 &&
      getComputedStyle(search).backgroundColor !== 'rgba(0, 0, 0, 0)';
  })()`;
  for (const [width, height] of [[1280, 820], [390, 844]]) {
    await setViewport(tab, width, height, width === 390);
    if ((await until(tab, visibleMatch)).timed_out) throw new Error("The pane hid its search match after resize");
  }
  await captureBriefScreens(tab, input.capture_directory, "adoption-output-find");
  await setViewport(tab, 1440, 900);
  // Intercept this page's clipboard call without writing the user's clipboard.
  await evaluate(tab, `Object.defineProperty(navigator, 'clipboard', { configurable: true, value: {
    writeText: async text => { window.__copiedCheckLog = text; },
  } }), true`);
  try {
    await chooseLogOption(tab, "Copy saved output");
    if (!await evaluate(tab, `(() => {
      const text = window.__copiedCheckLog;
      return text?.startsWith('Running Go tests') && text.length > 1048576 &&
        text.includes(${JSON.stringify(marker)}) && text.trimEnd().endsWith(${JSON.stringify(tail)});
    })()`)) throw new Error("Copy did not include the first and last retained output pages");
  } finally {
    await evaluate(tab, `delete navigator.clipboard; delete window.__copiedCheckLog; true`);
  }
  await checkBaselineLogReadingPlace(tab, output);
}

// Follow the same text through reflow. A reader who scrolls away from a match
// keeps their place even when Find still has keyboard focus.
async function checkBaselineLogReadingPlace(tab, output) {
  const search = "document.querySelector('[data-baseline-output] input[type=search]')";
  const frame = `const log = ${output};
    const pane = log.closest('.dp-body');
    const bounds = pane.getBoundingClientRect();
    const searchBar = pane.querySelector('.check-output-search');
    const top = Math.max(bounds.top, searchBar?.getBoundingClientRect().bottom ?? bounds.top);`;
  const remember = `(() => {
    ${frame}
    const x = log.getBoundingClientRect().left + parseFloat(getComputedStyle(log).paddingLeft) + 1;
    const caret = document.caretPositionFromPoint(x, top + 5);
    if (!(caret?.offsetNode instanceof Text) || !log.contains(caret.offsetNode) || caret.offsetNode.length === 0) return false;
    const line = document.createRange();
    const offset = Math.min(caret.offset, caret.offsetNode.length - 1);
    line.setStart(caret.offsetNode, offset);
    line.setEnd(caret.offsetNode, offset + 1);
    const text = line.getBoundingClientRect();
    if (text.bottom <= top || text.top >= bounds.bottom) return false;
    const previous = window.highbayCheckReadingPlace;
    const place = { line, inset: text.top - top, focus: document.activeElement,
      scrollTop: pane.scrollTop, scrollHeight: pane.scrollHeight };
    window.highbayCheckReadingPlace = place;
    return previous?.line.startContainer === line.startContainer && previous.line.startOffset === line.startOffset &&
      previous.scrollTop === place.scrollTop && previous.scrollHeight === place.scrollHeight &&
      Math.abs(previous.inset - place.inset) < 1;
  })()`;
  const sameLine = `(() => {
    ${frame}
    const { line, inset, focus } = window.highbayCheckReadingPlace;
    const text = line.getBoundingClientRect();
    return log.contains(line.startContainer) && text.bottom > top && text.top < bounds.bottom &&
      Math.abs(text.top - top - inset) <= 19 && document.activeElement === focus;
  })()`;

  async function checkWidths(focus, widths, context) {
    await setViewport(tab, 824, 900);
    await evaluate(tab, `(() => {
      ${frame}
      delete window.highbayCheckReadingPlace;
      (${focus}).focus({ preventScroll: true });
      pane.scrollTop = Math.floor((pane.scrollHeight - pane.clientHeight) * 0.6);
      return true;
    })()`);
    if ((await until(tab, remember)).timed_out) {
      throw new Error("The reading fixture did not reach visible log text " + context);
    }
    for (const width of widths) {
      await setViewport(tab, width, 900, width < 600);
      if ((await until(tab, sameLine)).timed_out) {
        const actual = await evaluate(tab, `(() => {
          ${frame}
          const { line, inset, focus, scrollTop } = window.highbayCheckReadingPlace;
          return {
            beforeScrollTop: scrollTop, scrollTop: pane.scrollTop, logWidth: log.clientWidth, expectedInset: inset,
            actualInset: line.getBoundingClientRect().top - top, sameFocus: document.activeElement === focus,
          };
        })()`);
        throw new Error(`The visible log line or its focus moved at ${width}px ${context}: ${JSON.stringify(actual)}`);
      }
    }
  }

  try {
    await checkWidths(search, [823, 600, 824], "after scrolling away from the focused search");
    for (const type of ["keyDown", "keyUp"]) {
      await tab.dt.send("Input.dispatchKeyEvent", { type, key: "Escape", code: "Escape", windowsVirtualKeyCode: 27 }, tab.sessionId);
    }
    if ((await until(tab, `(${search}) === null && document.activeElement === (${output})`)).timed_out) {
      throw new Error("Escape in Find did not leave the saved log open and focused");
    }
    await checkWidths(output, [823, 390, 824], "with Find closed");
  } finally {
    await evaluate(tab, `delete window.highbayCheckReadingPlace; true`);
    await setViewport(tab, 1440, 900);
  }
}

// Verify the test output and checked source appear together, and that visiting
// the full log returns to this test and its original cursor.
async function checkStartingTestSource(tab, input, { test, pkg, path, expected, line, mark, capture, fullSourceEnd }) {
  await setViewport(tab, 1440, 900);
  const full = `Array.from(document.querySelectorAll('[data-baseline-output] button'))
    .find(button => button.textContent.trim() === 'Full check log' && button.offsetWidth > 0)`;
  const output = `document.querySelector('[data-baseline-output] .check-output-text')`;
  const checkedCommit = `document.querySelector('[data-baseline-output] .dp-sub code[title]')`;
  const fullCommit = `(${checkedCommit})?.title`;
  const testEvidence = `(() => {
    const pane = document.querySelector('[data-baseline-output] .dp');
    const source = pane?.querySelector('.baseline-source .source-code');
    const marked = source?.querySelector('[data-line="${line}"][data-mark="${mark}"]');
    return document.querySelectorAll('[data-baseline-output] [data-detail-pane]').length === 1 &&
      pane.querySelector('h2')?.textContent === ${JSON.stringify(test)} &&
      pane.querySelector('.dp-sub')?.textContent.includes(${JSON.stringify(pkg)}) &&
      pane.querySelector('.check-output-log h3')?.textContent === 'Saved test output' &&
      Boolean(${output}) && Boolean(${full}) &&
      source?.getAttribute("aria-label") === ${JSON.stringify(path)} &&
      marked?.textContent.includes(${JSON.stringify(expected)});
  })()`;
  if ((await until(tab, testEvidence)).timed_out) {
    const evidence = await evaluate(tab, `(() => {
      const pane = document.querySelector('[data-baseline-output] .dp');
      const source = pane?.querySelector('.baseline-source .source-code');
      return {
        heading: pane?.querySelector('h2')?.textContent, check: pane?.querySelector('.dp-sub')?.textContent,
        output: ${output}?.textContent.slice(0, 200), source: source?.getAttribute('aria-label'),
        marked: source?.querySelector('[data-mark]')?.textContent, fullLog: Boolean(${full}),
      };
    })()`);
    throw new Error("The pane did not show the selected test's output and marked source together: " + JSON.stringify(evidence));
  }
  const before = await evaluate(tab, `({ commit: ${fullCommit}, output: ${output}.textContent.slice(0, 200) })`);
  if (await evaluate(tab, `(${output}).scrollHeight > (${output}).clientHeight`)) {
    const body = `document.querySelector('[data-baseline-output] .dp-body')`;
    const readingPosition = await evaluate(tab, `(${output}).focus({ preventScroll: true }), (${body}).scrollTop`);
    for (const [key, windowsVirtualKeyCode] of [["End", 35], ["Home", 36]]) {
      for (const type of ["keyDown", "keyUp"]) {
        await tab.dt.send("Input.dispatchKeyEvent", { type, key, code: key, windowsVirtualKeyCode }, tab.sessionId);
      }
      const atEdge = key === "Home" ? `(${output}).scrollTop === 0`
        : `Math.abs((${output}).scrollHeight - (${output}).clientHeight - (${output}).scrollTop) <= 2`;
      if ((await until(tab, `${atEdge} && (${body}).scrollTop === ${readingPosition}`)).timed_out) {
        throw new Error(`${key} did not navigate inside the test output while keeping the source in place`);
      }
    }
    if (!await evaluate(tab, `(() => {
      const log = ${output};
      const style = getComputedStyle(log);
      return log.matches(':focus-visible') && style.outlineWidth === '2px' && style.outlineStyle === 'solid' &&
        style.outlineColor === getComputedStyle(${full}).color;
    })()`)) throw new Error("Keyboard focus on the test log did not use the workspace accent outline");
  }
  await captureBriefScreens(tab, input.capture_directory, capture);
  if (fullSourceEnd !== undefined) {
    const pathButton = `document.querySelector('[data-baseline-output] .baseline-source-file h4 button')`;
    const source = `document.querySelector('[data-baseline-output] .baseline-source .source-code')`;
    const closingLine = `${source}?.textContent.includes(${JSON.stringify(fullSourceEnd)})`;
    if (!await evaluate(tab, `(${pathButton})?.getAttribute('aria-expanded') === 'false' && !${closingLine}`)) {
      throw new Error("The checked file did not first show a short excerpt around the marked line");
    }
    await activateLogControl(tab, pathButton);
    if ((await until(tab, `(${pathButton})?.getAttribute('aria-expanded') === 'true' && ${closingLine}`)).timed_out) {
      throw new Error("The file path did not open the whole checked file");
    }
    await captureBriefScreens(tab, input.capture_directory, `${capture}-full-file`);
    await setViewport(tab, 1280, 820);
    const readBottom = `(() => {
      const code = ${source};
      const body = code.closest('.dp-body');
      code.scrollTop = code.scrollHeight;
      body.scrollTop = body.scrollHeight;
      const agents = document.querySelector('#highbay-agents-toggle')?.getBoundingClientRect();
      const last = Array.from(code.querySelectorAll('[data-line]')).at(-1).getBoundingClientRect();
      return last.bottom <= code.getBoundingClientRect().bottom + 1 &&
        last.bottom <= body.getBoundingClientRect().bottom + 1 &&
        (agents === undefined || agents.height === 0 || last.right <= agents.left || last.bottom <= agents.top);
    })()`;
    if (!await evaluate(tab, readBottom)) throw new Error("The last checked source line was clipped by the detail pane or Agents shelf");
    await captureBriefScreens(tab, input.capture_directory, `${capture}-full-file-end`, async () => {
      await evaluate(tab, readBottom);
    });
    await checkStartingSourceResize(tab, input, source, capture);
    await setViewport(tab, 1440, 900);
    await activateLogControl(tab, pathButton);
    if ((await until(tab, `${testEvidence} && !${closingLine}`)).timed_out) {
      throw new Error("Returning to the excerpt did not keep the reported mark and saved output");
    }
  }
  await setViewport(tab, 390, 844);
  const shownCommit = await evaluate(tab, `(() => {
    const commit = ${checkedCommit};
    if (!commit?.offsetWidth || !/^[a-f0-9]{7}$/.test(commit.textContent) ||
        ${fullCommit} !== ${JSON.stringify(before.commit)}) return false;
    const bounds = commit.getBoundingClientRect();
    return bounds.left >= 0 && bounds.right <= innerWidth && ${fullCommit}.startsWith(commit.textContent);
  })()`);
  if (!shownCommit) throw new Error("The phone source pane did not keep the checked commit visible in its header");
  const phoneActions = await evaluate(tab, `Array.from(document.querySelectorAll('[data-baseline-output] .dp-head button'))
    .filter((b) => b.offsetWidth > 0).map((b) => b.getAttribute("aria-label") || b.textContent.trim())`);
  if (!phoneActions.includes("Back to all failed tests") || !phoneActions.includes("Full check log") ||
      !phoneActions.some((label) => label.startsWith("Close "))) {
    throw new Error("The phone test evidence did not keep Back, Close and Full check log available");
  }
  if (mark === "both") {
    await setViewport(tab, 320, 844, true);
    const fits = await evaluate(tab, `(() => {
      const marker = document.querySelector('.baseline-source-file .adoption-actions button');
      if (!marker) return false;
      const label = document.createRange();
      label.selectNodeContents(marker);
      const rows = new Set(Array.from(label.getClientRects(), (rect) => Math.round(rect.top)));
      return rows.size === 1 && marker.getBoundingClientRect().right <= innerWidth;
    })()`);
    if (!fits) throw new Error("The combined source marker did not fit on one line at 320 px");
    const body = `document.querySelector('[data-baseline-output] .dp-body')`;
    const phonePosition = await evaluate(tab, `(() => {
      const log = ${output};
      log.scrollIntoView({ block: 'center', behavior: 'instant' });
      log.focus({ preventScroll: true });
      return (${body}).scrollTop;
    })()`);
    for (const type of ["keyDown", "keyUp"]) {
      await tab.dt.send("Input.dispatchKeyEvent", { type, key: "End", code: "End", windowsVirtualKeyCode: 35 }, tab.sessionId);
    }
    if ((await until(tab, `(() => {
      const log = ${output};
      const last = log.querySelector('[data-check-log-end]')?.previousSibling;
      if (!(last instanceof Text) || document.activeElement !== log || (${body}).scrollTop !== ${phonePosition}) return false;
      const end = last.data.trimEnd().length;
      if (end === 0) return false;
      const range = document.createRange();
      range.setStart(last, end - 1);
      range.setEnd(last, end);
      const glyph = range.getBoundingClientRect();
      const reading = log.getBoundingClientRect();
      const pane = (${body}).getBoundingClientRect();
      return log.scrollHeight - log.clientHeight - log.scrollTop <= 1 &&
        glyph.left >= reading.left && glyph.right <= reading.right &&
        glyph.top >= Math.max(reading.top, pane.top) && glyph.bottom <= Math.min(reading.bottom, pane.bottom) + 1;
    })()`)).timed_out) {
      throw new Error("The last loaded test output was clipped on a narrow phone after End");
    }
  }
  await setViewport(tab, 1440, 900);
  await tab.dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "light" }] }, tab.sessionId);
  const more = `Array.from(document.querySelectorAll('[data-baseline-output] button'))
    .find(button => button.textContent.trim() === 'Load more output')`;
  if (await evaluate(tab, `Boolean(${more})`)) {
    const previousLength = await evaluate(tab, `${output}.textContent.length`);
    await activateLogControl(tab, more);
    if ((await until(tab, `${output}.textContent.length > ${previousLength}`)).timed_out) {
      throw new Error("The test evidence did not read its next portion of saved output");
    }
  }
  const source = `document.querySelector('[data-baseline-output] .baseline-source .source-code')`;
  const file = `document.querySelector('[data-baseline-output] .baseline-source-file h4 button')`;
  if (fullSourceEnd !== undefined) await activateLogControl(tab, file);
  const positions = await evaluate(tab, `(() => {
    const output = ${output};
    const source = ${source};
    const logLineHeight = Number.parseFloat(getComputedStyle(output).lineHeight);
    output.scrollTop = Math.min(logLineHeight * 6, output.scrollHeight - output.clientHeight);
    source.scrollTop = Math.min(112, source.scrollHeight - source.clientHeight);
    return { output: output.scrollTop, source: source.scrollTop, length: output.textContent.length };
  })()`);
  if (fullSourceEnd !== undefined && positions.source === 0) throw new Error("The fixture did not scroll within the full checked file");
  await evaluate(tab, `(${full}).focus(), true`);
  await pressEnter(tab);
  const back = `document.querySelector('[data-baseline-output] button[aria-label="Back to test evidence"]')`;
  if ((await until(tab, `Boolean(${back}) && Boolean(${output}) &&
    document.querySelector('[data-baseline-output] h2')?.textContent === 'Full check log'`)).timed_out) {
    throw new Error("The test did not open the full saved check log");
  }
  await activateLogControl(tab, back);
  if ((await until(tab, `${testEvidence} && document.activeElement === (${full}) &&
    ${output}?.textContent.startsWith(${JSON.stringify(before.output)}) && ${output}.textContent.length === ${positions.length} &&
    Math.abs((${output}).scrollTop - ${positions.output}) <= 1 && Math.abs((${source}).scrollTop - ${positions.source}) <= 1 &&
    (${fullSourceEnd === undefined ? "true" : `(${file})?.getAttribute('aria-expanded') === 'true'`})`)).timed_out) {
    throw new Error("Back did not restore the exact test, loaded output, source position and full-log opener");
  }
}

// Keep the exact visible character inside the checked file's own scroller.
async function checkStartingSourceResize(tab, input, source, capture) {
  await setViewport(tab, 824, 844);
  const pane = "document.querySelector('[data-baseline-output] .dp')";
  if ((await until(tab, `(${pane})?.dataset.place === 'side'`)).timed_out) {
    throw new Error("The saved repair reader did not dock beside its request at 824px");
  }
  await evaluate(tab, `(() => {
    const code = ${source};
    const line = [...code.querySelectorAll('[data-line]')].find(row => row.textContent.includes('Compare the same saved inputs'));
    code.scrollIntoView({ block: 'end', behavior: 'instant' });
    code.focus({ preventScroll: true });
    code.scrollTop += line.getBoundingClientRect().top - code.getBoundingClientRect().top;
    return true;
  })()`);
  const sample = `(() => {
    const code = ${source};
    const viewport = code.getBoundingClientRect();
    const caret = document.caretPositionFromPoint(viewport.left + code.clientWidth / 2, viewport.top + 5);
    if (!(caret?.offsetNode instanceof Text) || !code.contains(caret.offsetNode) || caret.offsetNode.length === 0) return false;
    const offset = Math.min(caret.offset, caret.offsetNode.length - 1);
    const line = document.createRange();
    line.setStart(caret.offsetNode, offset);
    line.setEnd(caret.offsetNode, offset + 1);
    const bounds = line.getBoundingClientRect();
    if (bounds.top >= viewport.bottom || bounds.bottom <= viewport.top) return false;
    window.startingSourcePlace = { line, inset: bounds.top - viewport.top, width: code.clientWidth };
    return code.scrollTop > 0;
  })()`;
  const observe = `(() => {
    const code = ${source};
    const { line, inset, width } = window.startingSourcePlace;
    const viewport = code.getBoundingClientRect();
    const bounds = line.getBoundingClientRect();
    const caret = document.caretPositionFromPoint(viewport.left + code.clientWidth / 2, viewport.top + 5);
    return {
      placement: (${pane}).dataset.place,
      width: code.clientWidth, startingWidth: width, height: code.clientHeight,
      sourceOffset: code.scrollTop, paneOffset: code.closest('.dp-body').scrollTop,
      focus: document.activeElement === code ? 'checked source' : document.activeElement?.tagName,
      savedCharacter: line.toString(), savedInset: inset, currentInset: bounds.top - viewport.top,
      savedCharacterVisible: code.contains(line.startContainer) && bounds.bottom > viewport.top && bounds.top < viewport.bottom,
      firstVisibleLine: caret?.offsetNode.parentElement?.closest('[data-line]')?.dataset.line,
    };
  })()`;
  const record = {};
  async function resize(width, placement) {
    await setViewport(tab, width, 844);
    const immediate = await evaluate(tab, observe);
    const settled = await until(tab, `(() => {
      const place = ${observe};
      const measuredWidth = ${placement === "sheet"} ? place.width !== place.startingWidth : place.width === place.startingWidth;
      return place.placement === ${JSON.stringify(placement)} && measuredWidth && place.focus === 'checked source' &&
        place.savedCharacterVisible && Math.abs(place.currentInset - place.savedInset) <= 1;
    })()`);
    record[width] = { immediate, settled: await evaluate(tab, observe) };
    if (input.capture_directory) {
      await captureScreenshot(tab, path.join(input.capture_directory, `${capture}-${placement}-${width}.png`));
    }
    return !settled.timed_out;
  }
  try {
    if ((await until(tab, sample)).timed_out) throw new Error("The narrow checked file did not show a scrolled source line");
    record.before = await evaluate(tab, observe);
    if (input.capture_directory) await captureScreenshot(tab, path.join(input.capture_directory, `${capture}-side-before-824.png`));
    const sheet = await resize(823, "sheet");
    const side = await resize(824, "side");
    if (!sheet || !side) {
      throw new Error("Resizing changed the checked source reading position: " + JSON.stringify(record));
    }
  } finally {
    if (input.capture_directory) {
      fs.writeFileSync(path.join(input.capture_directory, `${capture}-resize.json`), JSON.stringify(record, null, 2));
    }
    await evaluate(tab, "delete window.startingSourcePlace; true");
  }
}

// Compare the same saved failure list or selected test in both 601px readers.
async function captureBaselineReaderAt601(tab, directory, name, ready) {
  if ((await until(tab, ready)).timed_out) {
    throw new Error("The reader did not load enough evidence to capture " + name);
  }
  await setViewport(tab, 601, 844);
  for (const theme of ["light", "dark"]) {
    await tab.dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: theme }] }, tab.sessionId);
    await captureScreenshot(tab, path.join(directory, `${name}-601-${theme}.png`));
  }
  await setViewport(tab, 1440, 900);
}

// Verify that a long name wraps at a separator and keeps its exact selectable
// text and a usable control on the smallest supported phone.
async function checkWrappedFailureName(tab) {
  await setViewport(tab, 320, 844, true);
  const result = await evaluate(tab, `(() => {
    const list = document.querySelector('.baseline-test-failure-list');
    const buttons = [...list.querySelectorAll('ul li button')].filter(row => row.offsetWidth > 0);
    const name = 'TestReport1/when_the_order_has_several_shipments_in_different_warehouses/and_the_worker_updates_the_requested_shipping_address';
    const button = buttons.find(row => row.querySelector('code')?.textContent === name);
    const code = button?.querySelector('code');
    if (!code) return { missingName: true };

    const range = document.createRange();
    const wrapsAtUnderscore = [...code.querySelectorAll('wbr')].some(point => {
      const before = point.previousSibling;
      const after = point.nextSibling;
      if (!before?.textContent.endsWith('_') || !after?.textContent) return false;
      range.setStart(before, before.length - 1);
      range.setEnd(before, before.length);
      const above = range.getBoundingClientRect().top;
      range.setStart(after, 0);
      range.setEnd(after, 1);
      return range.getBoundingClientRect().top > above;
    });

    range.selectNodeContents(code);
    const selection = window.getSelection();
    selection.removeAllRanges();
    selection.addRange(range);
    const exactSelection = selection.toString() === name;
    selection.removeAllRanges();

    return {
      wrapsAtUnderscore,
      exactSelection,
      distinctRoot: code.querySelector('strong')?.textContent === 'TestReport1',
      transparent: getComputedStyle(code).backgroundColor === 'rgba(0, 0, 0, 0)',
      controlsFit: buttons.every(row => !row.disabled && row.getBoundingClientRect().height >= 44) &&
        list.scrollWidth <= list.clientWidth,
    };
  })()`);
  if (!result.wrapsAtUnderscore || !result.exactSelection || !result.distinctRoot || !result.transparent || !result.controlsFit) {
    throw new Error("The long failure name did not wrap cleanly as an exact, usable link: " + JSON.stringify(result));
  }
}

// A docked Discover reader uses its own space and keeps focus through the sheet breakpoint.
async function checkDiscoverReaderFit(tab, selector) {
  await evaluate(tab, `Promise.all(document.querySelector(${JSON.stringify(selector)})
    .getAnimations().map(animation => animation.finished)).then(() => true)`);
  for (const [width, height] of [[1280, 820], [1920, 1080], [824, 900], [823, 900], [601, 844], [600, 844], [390, 844]]) {
    await setViewport(tab, width, height, width <= 390);
    const edges = await evaluate(tab, `(() => {
      const stage = document.querySelector('main[data-layout="project"]');
      const pane = document.querySelector(${JSON.stringify(selector)});
      const title = pane?.querySelector('h2');
      const frame = stage?.getBoundingClientRect();
      const reader = pane?.getBoundingClientRect();
      return {
        stageLeft: frame?.left, stageRight: frame?.right, paneLeft: reader?.left, paneRight: reader?.right,
        focused: title === document.activeElement, placement: pane?.dataset.place,
        stageVisible: stage?.checkVisibility({ visibilityProperty: true }),
      };
    })()`);
    const fits = width < 824
      ? edges.placement === "sheet" && !edges.stageVisible && Math.abs(edges.paneLeft) <= 1 && Math.abs(edges.paneRight - width) <= 1
      : edges.placement === "side" && edges.stageVisible && edges.stageLeft >= -1 &&
        edges.stageRight <= edges.paneLeft - 23 && Math.abs(edges.paneRight - width) <= 1;
    if (!fits || !edges.focused) {
      throw new Error(`Discover and its open reader did not fit with focus at ${width}px: ${JSON.stringify(edges)}`);
    }
  }
  await setViewport(tab, 1440, 900);
}

// checkFirstBaselineReadingPlace keeps the current draft and the next action
// in reading order when another saved request appears on Work.
async function checkFirstBaselineReadingPlace(tab, input, startButton, baselineButton, words) {
  const field = "document.querySelector('textarea[name=brief]')";
  const designing = "document.querySelector('section[aria-label=\"Requests and designs\"]')";
  await evaluate(tab, `(${field}).focus(), true`);
  await tab.dt.send("Input.insertText", { text: words }, tab.sessionId);
  const readingPlace = `({
    page: scrollY,
    stage: document.getElementById('highbay-workspace-view').scrollTop,
    editor: (${field}).getBoundingClientRect().top,
    caret: (${field}).selectionStart,
    focused: document.activeElement === (${field}),
    words: (${field}).value,
  })`;
  const before = await evaluate(tab, readingPlace);
  if (!before.focused || before.words !== words) throw new Error("Could not establish the request draft");
  const build = await evaluate(tab, `document.querySelector('meta[name="highbay-ui-build"]').content`);
  const added = await fetch(input.origin + "/changes/briefs", {
    method: "POST",
    headers: { Authorization: tab.session, Origin: input.origin, "Sec-Fetch-Site": "same-origin",
      "Content-Type": "application/json", "Highbay-UI-Build": build },
    body: JSON.stringify({
      submission_key: "bfa08ea4-0134-412a-a293-000000000016",
      brief: "A different saved request arrived.",
      attachments: [],
    }),
    signal: AbortSignal.timeout(STEP_TIMEOUT_MS),
  });
  if (!added.ok || (await until(tab, `(${designing})?.textContent.includes('A different saved request arrived.')`)).timed_out) {
    throw new Error("The new saved request did not appear in Requests and designs");
  }
  const after = await evaluate(tab, readingPlace);
  if (JSON.stringify(before) !== JSON.stringify(after)) {
    throw new Error("New work moved focus, changed the draft, or shifted its reading position: " + JSON.stringify(after));
  }
  let visitedStart = false;
  for (let step = 0; step < 16; step++) {
    await tab.dt.send("Input.dispatchKeyEvent", {
      type: "keyDown", key: "Tab", code: "Tab", windowsVirtualKeyCode: 9,
    }, tab.sessionId);
    const focus = await evaluate(tab, `({
      start: document.activeElement === (${startButton}),
      test: document.activeElement === (${baselineButton}),
      designing: (${designing}).contains(document.activeElement),
    })`);
    if (focus.designing) break;
    if (focus.start) visitedStart = true;
    if (focus.test && visitedStart) return;
  }
  throw new Error("Tab from the request must reach Start, then Run tests now, before Requests and designs");
}

// runRepositoryAdoptionScenario drives Discover on an existing Go repository
// with two main packages through Radix service selection, baseline evidence,
// scoped request submission, commit-change re-start, and Architect read.
async function runRepositoryAdoptionScenario(dt, input, facts) {
  const tab = await openTab(dt);
  await setViewport(tab, 1440, 900);
  await navigate(tab, input.origin + "/views#link=" + input.link);

  const classShown = await until(tab,
    `Boolean(document.querySelector('.discover-opening h1')?.textContent === 'This Go module has no Goa design' &&
      !document.querySelector('[data-brief-form]'))`);
  if (classShown.timed_out) {
    throw new Error("Discover did not show existing Go repository card: " + await evaluate(tab, "document.querySelector('main')?.innerText"));
  }

  const planGoDesign = `Array.from(document.querySelectorAll('.discover-goals button')).find((button) =>
    button.querySelector('strong')?.textContent.trim() === 'Plan a Goa design')`;
  if ((await until(tab, `Boolean(${planGoDesign})`)).timed_out) throw new Error("A module without a Goa design did not offer to plan one");
  await captureBriefScreens(tab, input.capture_directory, "discover-plain-go-opening");
  await setViewport(tab, 1440, 900);
  await evaluate(tab, `(${planGoDesign}).click()`);
  if (!await evaluate(tab, `document.querySelector('.discover-preview')?.textContent.includes('program you adopt or the new service you choose') &&
    document.querySelector('.discover-preview [data-primary-action]')?.disabled === true`)) {
    throw new Error("The plain Go preview did not explain its plan and require a service choice");
  }
  await captureBriefScreens(tab, input.capture_directory, "discover-plain-go-preview");
  await setViewport(tab, 1440, 900);
  await evaluate(tab, "document.querySelector('.discover-return button').click()");
  if (!await evaluate(tab, `document.activeElement === ${planGoDesign}`)) throw new Error("Back lost the plain Go planning choice");

  await evaluate(tab, `Array.from(document.querySelectorAll('.discover-goals button')).find((button) =>
    button.querySelector('strong')?.textContent.trim() === 'Request a change').click()`);
  const featureOpened = await until(tab, `Boolean(document.querySelector('[aria-label="Main package to adopt"]'))`);
  if (featureOpened.timed_out) throw new Error("Request a change did not offer the detected Go programs");
  await checkRepositoryFindingInDiscover(tab, input);

  // Select cmd/worker through the themed Radix Select popup via real keyboard navigation.
  await evaluate(tab, `document.querySelector('[aria-label="Main package to adopt"]').focus(), true`);
  await tab.dt.send("Input.dispatchKeyEvent", {
    type: "keyDown", key: "ArrowDown", code: "ArrowDown", windowsVirtualKeyCode: 40,
  }, tab.sessionId);
  const optionReady = await until(tab,
    `Boolean(document.activeElement?.getAttribute('role') === 'option' &&
      Array.from(document.querySelectorAll('[role=option]')).some((el) => el.textContent.trim() === 'cmd/worker'))`);
  if (optionReady.timed_out) {
    throw new Error("Radix Select did not open and focus an option: active=" +
      await evaluate(tab, "document.activeElement?.outerHTML") + " options=" +
      await evaluate(tab, "Array.from(document.querySelectorAll('[role=option]')).map(e => e.textContent)"));
  }
  await tab.dt.send("Input.dispatchKeyEvent", {
    type: "keyDown", key: "ArrowDown", code: "ArrowDown", windowsVirtualKeyCode: 40,
  }, tab.sessionId);
  const workerFocused = await until(tab, `document.activeElement?.textContent.trim() === 'cmd/worker'`);
  if (workerFocused.timed_out) {
    throw new Error("ArrowDown did not move focus to cmd/worker: active=" +
      await evaluate(tab, "document.activeElement?.textContent"));
  }
  await tab.dt.send("Input.dispatchKeyEvent", {
    type: "keyDown", key: "Enter", code: "Enter", windowsVirtualKeyCode: 13,
  }, tab.sessionId);
  const picked = await until(tab,
    `document.querySelector('[aria-label="Main package to adopt"]')?.textContent.includes('cmd/worker') && !document.querySelector('[role=listbox]')`);
  if (picked.timed_out) {
    throw new Error("Enter did not select cmd/worker: trigger=" +
      await evaluate(tab, "document.querySelector('[aria-label=\"Main package to adopt\"]')?.textContent"));
  }
  const serviceSelected = true;
  const startButton = "Array.from(document.querySelectorAll('[data-brief-form] button')).find((b) => b.textContent.trim() === 'Start designing')";
  const baselineButton = "Array.from(document.querySelectorAll('.adoption-actions button')).find(button => /^(Test this commit|Run tests now)$/.test(button.textContent.trim()))";
  const baselinePurpose = "Highbay runs your tests locally to catch existing failures before design. If they fail, your request stays saved and design waits.";
  const firstCommit = await evaluate(tab, `document.querySelector('.discover-repository code[title]')?.textContent`);
  const savedRequests = await evaluate(tab, `document.querySelectorAll('section[aria-label="Requests and designs"] .workspace-rows > li').length`);
  if (savedRequests < 16) throw new Error("Discover did not show the previously saved requests");
  await captureBriefScreens(tab, input.capture_directory, "adoption-discover");
  await setViewport(tab, 390, 844, true);
  const unsentWords = "Show orders that need a delivery update.";
  await checkFirstBaselineReadingPlace(tab, input, startButton, baselineButton, unsentWords);
  for (const theme of ["light", "dark"]) {
    await tab.dt.send("Emulation.setEmulatedMedia", {
      features: [{ name: "prefers-color-scheme", value: theme }],
    }, tab.sessionId);
    for (const [name, button, copy] of [
      ["check", baselineButton, "Run now to spot existing failures, or let Highbay check when you start."], ["start", startButton, baselinePurpose],
    ]) {
      await evaluate(tab, `(${button})?.scrollIntoView({ block: 'center', behavior: 'instant' })`);
      const checkGuidance = await until(tab, `(() => {
        const button = ${button};
        const notice = document.getElementById(button?.getAttribute('aria-describedby') ?? '');
        const shelf = document.querySelector('.workspace-activity-panel')?.getBoundingClientRect().top ?? innerHeight;
        const visible = (item) => {
          const bounds = item?.getBoundingClientRect();
          return bounds?.height > 0 && bounds.top >= 0 && bounds.bottom <= Math.min(shelf, innerHeight);
        };
        const guidance = Array.from(document.querySelectorAll('.brief-submit-note, .adoption-baseline-copy'))
          .filter(item => item.textContent.trim() === ${JSON.stringify(baselinePurpose)});
        const nextToAction = ${name === "check"} ? button?.closest('.adoption-baseline')?.contains(notice) : true;
        return nextToAction && guidance.length === 1 && notice?.textContent.trim() === ${JSON.stringify(copy)} &&
          (!notice || visible(notice)) && visible(button);
      })()`);
      if (checkGuidance.timed_out) throw new Error(`The ${name} action or its test guidance did not fit on the phone`);
      if (input.capture_directory) {
        await captureScreenshot(tab, path.join(input.capture_directory, `adoption-action-${name}-phone-${theme}.png`));
      }
    }
    const attach = `Array.from(document.querySelectorAll('[data-brief-form] button'))
      .find(button => button.textContent.trim() === 'Attach files')`;
    await evaluate(tab, `(${attach})?.scrollIntoView({ block: 'center', behavior: 'instant' })`);
    if (!await evaluate(tab, `(() => {
      const bounds = (${attach})?.getBoundingClientRect();
      const shelf = document.querySelector('.workspace-activity-panel')?.getBoundingClientRect().top ?? innerHeight;
      return bounds?.height > 0 && bounds.top >= 0 && bounds.bottom <= Math.min(shelf, innerHeight);
    })()`)) throw new Error("Attach files did not scroll clear of the Agents shelf");
  }
  await setViewport(tab, 1440, 900);
  await tab.dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "light" }] }, tab.sessionId);

  // Trigger standalone baseline check and observe failure + captured check output sheet.
  const beforeStandalone = tab.requests.length;
  await evaluate(tab,
    `Array.from(document.querySelectorAll('.adoption-actions button')).find((b) => /^(Test this commit|Run tests now)$/.test(b.textContent.trim()))?.click(), true`);
  try {
    const running = await until(tab,
      `document.querySelector('.adoption-baseline')?.textContent.includes('Copying the committed module.')`);
    if (running.timed_out) {
      throw new Error("Standalone baseline check did not show running guidance");
    }
    const composer = await evaluate(tab, `({
      words: document.querySelector('textarea[name=brief]')?.value,
      note: document.querySelector('[data-brief-form] .brief-submit-note')?.textContent ?? '',
      canStart: (${startButton})?.disabled === false,
    })`);
    const submitted = tab.requests.slice(beforeStandalone).some(({ method, url }) =>
      method === "POST" && (url.endsWith("/workspace/adoption/briefs") || url.endsWith("/workspace/briefs")));
    if (composer.words !== unsentWords || submitted || composer.note.includes(baselinePurpose) || !composer.canStart) {
      throw new Error("The standalone test must keep the draft unsent and Start designing available: " + JSON.stringify(composer));
    }
    await captureBriefScreens(tab, input.capture_directory, "adoption-baseline-running");
    await setViewport(tab, 1440, 900);
    await tab.dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "light" }] }, tab.sessionId);
  } finally {
    const finish = await fetch(input.origin + "/__test/finish-baseline", { method: "POST" });
    if (!finish.ok) throw new Error("failed to finish standalone baseline: " + finish.status);
  }
  const baselineFailed = await until(tab,
    `Boolean(document.querySelector('.adoption-baseline')?.textContent.includes('Tests failed') &&
      Array.from(document.querySelectorAll('.adoption-actions button')).some((b) => b.textContent.trim() === 'View test results'))`);
  if (baselineFailed.timed_out) {
    throw new Error("Standalone baseline check did not reach Tests failed: " +
      await evaluate(tab, "document.querySelector('.adoption-card')?.innerText") +
      " console=" + JSON.stringify(tab.console.slice(-5)));
  }
  const arrival = await openTab(dt);
  try {
    await setViewport(arrival, 1440, 900);
    await navigate(arrival, input.origin + "/views");
    const verdictBesideDraft = await until(arrival, `(() => {
      const composer = document.querySelector('.project-composer-card');
      const result = document.querySelector('.adoption-baseline-head');
      const designing = document.querySelector('section[aria-label="Requests and designs"]');
      return result?.textContent.includes('Tests failed') && composer !== null && designing !== null &&
        Boolean(composer.compareDocumentPosition(result) & Node.DOCUMENT_POSITION_FOLLOWING) &&
        Boolean(result.compareDocumentPosition(designing) & Node.DOCUMENT_POSITION_FOLLOWING);
    })()`);
    if (verdictBesideDraft.timed_out) throw new Error("Reopened Work did not keep the failed result beside the draft");
    await evaluate(arrival, `document.querySelector('.adoption-baseline-head')
      .scrollIntoView({ block: 'center', behavior: 'instant' }), true`);
    const verdictVisible = await until(arrival, `(() => {
      const verdict = document.querySelector('.adoption-baseline-head');
      const action = Array.from(document.querySelectorAll('.adoption-actions button'))
        .find(button => button.textContent.trim() === 'View test results');
      if (!verdict?.textContent.includes('Tests failed') || !action) return false;
      const header = document.querySelector('.workspace-topbar')?.getBoundingClientRect().bottom ?? 56;
      return verdict.getBoundingClientRect().top >= header && action.getBoundingClientRect().bottom <= innerHeight;
    })()`);
    if (verdictVisible.timed_out) throw new Error("Reopened Work did not show the failed result and its next action together");
    await captureBriefScreens(arrival, input.capture_directory, "adoption-baseline-verdict");
  } finally {
    await closeTab(dt, tab, arrival);
  }
  await setViewport(tab, 1440, 900);
  await tab.dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "light" }] }, tab.sessionId);

  await evaluate(tab, `(() => {
    const opener = Array.from(document.querySelectorAll('.adoption-actions button'))
      .find((button) => button.textContent.trim() === 'View test results');
    opener.focus({ preventScroll: true });
    opener.click();
    return true;
  })()`);
  const failureLink = `document.querySelector('[data-baseline-output] button[aria-label="View TestOrdersBaseline in example.com/orders/cmd/worker"]')`;
  if ((await until(tab, `Boolean(${failureLink})`)).timed_out) {
    const detail = await evaluate(tab, `document.querySelector('[data-baseline-output]')?.innerText.slice(0, 400)`);
    throw new Error("The starting check did not show its recorded failed test: " + detail);
  }
  await checkDiscoverReaderFit(tab, '[data-baseline-output] [data-detail-pane]');
  await checkWrappedFailureName(tab);
  await captureBriefScreens(tab, input.capture_directory, "adoption-test-results");
  await setViewport(tab, 1440, 900);
  await tab.dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "light" }] }, tab.sessionId);
  if (await evaluate(tab, `document.querySelector('.adoption-baseline-copy')?.textContent.includes('panic: startup failed before tests')`)) {
    throw new Error("The baseline verdict presented raw test output as its summary");
  }
  if (!await evaluate(tab, `(() => {
    const groups = document.querySelectorAll('.baseline-test-failure-list > li');
    return groups.length === 3 && groups[0].querySelector('h4')?.textContent === 'example.com/orders/cmd/worker' &&
      groups[0].querySelectorAll('.baseline-failure-row').length === 12 &&
      Boolean(groups[0].querySelector('[aria-label="View TestOrdersBaseline/missing_order in example.com/orders/cmd/worker"]')) &&
      !document.querySelector('[data-baseline-output] pre');
  })()`)) {
    throw new Error("Reported tests did not open grouped by package before loading the full check log");
  }
  const packageFilter = (name) => `Array.from(document.querySelectorAll('[aria-label="Filter by package"] button'))
    .find((button) => button.textContent.trim().startsWith(${JSON.stringify(name)}))`;
  await activateLogControl(tab, packageFilter("./cmd/worker"));
  if ((await until(tab, `document.querySelectorAll('.baseline-test-failure-list > li').length === 1 &&
    document.querySelector('.baseline-test-failure-list h4').textContent === 'example.com/orders/cmd/worker'`)).timed_out) {
    throw new Error("Filtering by a package did not show its reported tests");
  }
  await activateLogControl(tab, packageFilter("All packages"));
  await evaluate(tab, `Array.from(document.querySelectorAll('[data-baseline-output] button'))
    .find((button) => button.textContent.trim() === 'Load more failed tests').click(), true`);
  if ((await until(tab, `document.querySelectorAll('.baseline-failure-row').length === 34`)).timed_out) {
    throw new Error("The second page did not add to the existing package groups");
  }
  await evaluate(tab, `${failureLink}.click(), true`);
  const log = `document.querySelector('[data-baseline-output] pre')?.textContent`;
  if ((await until(tab, `${log}?.startsWith('--- FAIL: TestOrdersBaseline')`)).timed_out) {
    throw new Error("The failed test did not open the original log at that test");
  }
  const resultsOpener = `Array.from(document.querySelectorAll('.adoption-actions button'))
    .find(button => button.textContent.trim() === 'View test results')`;
  const reopenedResults = `(() => {
    const heading = document.querySelector('[data-baseline-output] h2');
    const failure = ${failureLink};
    return heading?.textContent === 'Baseline tests failed' && document.activeElement === heading &&
      failure && !failure.closest('[hidden]') && !document.querySelector('[data-baseline-output] [data-has-parent]');
  })()`;
  await activateLogControl(tab, resultsOpener);
  if ((await until(tab, reopenedResults)).timed_out) {
    throw new Error("Opening test results again did not restore a fresh list and focus its heading: " +
      await evaluate(tab, `document.querySelector('[data-baseline-output]')?.innerText.slice(0, 300)`));
  }
  await setViewport(tab, 1280, 820);
  await activateLogControl(tab, `document.querySelector('[data-baseline-output] .dp-close')`);
  const openerOffset = `(${resultsOpener}).getBoundingClientRect().top`;
  const readingOffset = await evaluate(tab, `(${resultsOpener}).scrollIntoView({block:'center',behavior:'instant'}), ${openerOffset}`);
  // A pointer activation need not move focus to its button in every browser.
  await evaluate(tab, `document.querySelector('textarea[name=brief]').focus({preventScroll:true}); (${resultsOpener}).click(); true`);
  if ((await until(tab, reopenedResults)).timed_out) throw new Error("Results did not take focus when opened without focusing their button");
  await activateLogControl(tab, `document.querySelector('[data-baseline-output] .dp-close')`);
  if ((await until(tab, `document.activeElement === (${resultsOpener}) &&
    Math.abs(${openerOffset} - ${readingOffset}) <= 2`)).timed_out) {
    throw new Error("Closing results did not restore focus and the opener's reading position");
  }
  await activateLogControl(tab, resultsOpener);
  await showBaselineLog(tab, "TestOrdersBaseline", "example.com/orders/cmd/worker");
  if ((await until(tab, `${log}?.startsWith('--- FAIL: TestOrdersBaseline')`)).timed_out) {
    throw new Error("The reopened results list did not open the selected test's saved log");
  }
  await checkStartingTestSource(tab, input, {
    test: "TestOrdersBaseline", pkg: "example.com/orders/cmd/worker",
    path: "cmd/worker/main_test.go", expected: 't.Fatal("starting failure")',
    line: 4, mark: "reported_failure", capture: "adoption-test-source",
  });
  await captureBriefScreens(tab, input.capture_directory, "adoption-test-failure");
  await setViewport(tab, 1440, 900);
  await tab.dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "light" }] }, tab.sessionId);
  await setViewport(tab, 390, 844, true);
  const returnedToTest = await evaluate(tab, `(() => {
    const body = document.querySelector('[data-baseline-output] .dp-body');
    body.scrollTop = body.scrollHeight;
    const back = document.querySelector('button[aria-label="Back to all failed tests"]');
    const close = document.querySelector('[data-baseline-output] .dp-close');
    if (!back || !close || back.getBoundingClientRect().bottom > innerHeight || close.getBoundingClientRect().bottom > innerHeight) return false;
    back.click();
    return true;
  })()`);
  if (!returnedToTest || (await until(tab, `document.activeElement === ${failureLink} &&
    Boolean((${failureLink}).closest('[data-returned]'))`)).timed_out) {
    throw new Error("Back from the deep log did not restore the selected test row and focus");
  }
  await captureBriefScreens(tab, input.capture_directory, "adoption-test-return");
  await setViewport(tab, 1440, 900);
  await evaluate(tab, `Array.from(document.querySelectorAll('[data-baseline-output] button'))
    .find(button => button.textContent.trim() === 'Load more failed tests').click(), true`);
  if ((await until(tab, `document.querySelectorAll('.baseline-failure-row').length === 34`)).timed_out) {
    throw new Error("The reopened list did not retain the ability to load the rest of the failed tests");
  }
  const deepFailure = `Array.from(document.querySelectorAll('.baseline-test-failure-list button[aria-label^="View "]')).at(-1)`;
  await activateLogControl(tab, deepFailure);
  if ((await until(tab, `document.querySelector('[data-baseline-output] h2')?.textContent.startsWith('TestReport')`)).timed_out) {
    throw new Error("The deep failure did not open its own log before resizing");
  }
  await setViewport(tab, 320, 844, true);
  await activateLogControl(tab, `document.querySelector('[data-baseline-output] button[aria-label="Back to all failed tests"]')`);
  const deepFailureVisible = `(() => {
    const row = ${deepFailure};
    if (document.activeElement !== row) return false;
    const visible = document.querySelector('[data-baseline-output] .dp-body').getBoundingClientRect();
    const bounds = row.getBoundingClientRect();
    return bounds.top >= visible.top - 1 && bounds.bottom <= visible.bottom + 1;
  })()`;
  if ((await until(tab, deepFailureVisible)).timed_out) {
    throw new Error("Back focused a deep result without keeping it visible after narrower wrapping");
  }
  await setViewport(tab, 1440, 900);
  // The focused row sits near the bottom of the list, below where the pane
  // will end once only the window's height shrinks, so Back must bring it
  // into view. The pane keeps the same distance from the window's bottom.
  const shorterHeight = 630;
  const desktopList = await evaluate(tab, `(() => {
    const body = document.querySelector('[data-baseline-output] .dp-body');
    const row = ${deepFailure};
    const visible = body.getBoundingClientRect();
    body.scrollTop += row.getBoundingClientRect().bottom - visible.bottom + 20;
    const bounds = row.getBoundingClientRect();
    const width = body.clientWidth;
    const height = body.clientHeight;
    row.focus({ preventScroll: true });
    return { width, height, visible: row === document.activeElement && bounds.bottom <= visible.bottom,
      hiddenWhenShorter: bounds.top > ${shorterHeight} - (innerHeight - visible.bottom) };
  })()`);
  if (!desktopList.visible || !desktopList.hiddenWhenShorter) {
    throw new Error("The height-only fixture did not focus a visible result near the bottom of the desktop list");
  }
  await pressEnter(tab);
  if ((await until(tab, `document.querySelector('[data-baseline-output] h2')?.textContent.startsWith('TestReport')`)).timed_out) {
    throw new Error("The height-only fixture did not open a result near the bottom of the desktop list");
  }
  await setViewport(tab, 1440, shorterHeight);
  if ((await until(tab, `(() => {
    const body = document.querySelector('[data-baseline-output] .dp-body');
    return body.clientWidth === ${desktopList.width} && body.clientHeight < ${desktopList.height};
  })()`)).timed_out) throw new Error("The height-only fixture changed the pane width or failed to shorten it");
  await activateLogControl(tab, `document.querySelector('[data-baseline-output] button[aria-label="Back to all failed tests"]')`);
  if ((await until(tab, deepFailureVisible)).timed_out) {
    throw new Error("Back focused a deep result below the shorter pane even though its width stayed the same");
  }
  await setViewport(tab, 1440, 900);
  await interruptBaselineLogRead(tab);
  if ((await until(tab, `${log}?.startsWith('Running Go tests')`)).timed_out) {
    throw new Error("The full check log did not begin with the original output");
  }
  await checkLoadedBaselineLog(tab, input);
  const outputOpened = true;
  const outputPressed = await evaluate(tab,
    `Array.from(document.querySelectorAll('.adoption-actions button')).find((b) => b.textContent.trim() === 'View test results')?.getAttribute('aria-pressed')`);
  if (outputPressed !== "true") throw new Error("View test results is not pressed while its pane is open: " + outputPressed);
  await captureBriefScreens(tab, input.capture_directory, "adoption-output-pane");
  await setViewport(tab, 1440, 900);
  await tab.dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "light" }] }, tab.sessionId);
  // Expanding the docked output takes the sheet place over the page:
  // capture that place too before Escape closes it.
  await evaluate(tab, `document.querySelector('[data-baseline-output] button[aria-label="Expand"]').click(), true`);
  if ((await until(tab, `Boolean(document.querySelector('[data-baseline-output] .dp[data-place="sheet"]'))`)).timed_out) {
    throw new Error("Expanding the baseline output did not open the sheet place");
  }
  if (!await evaluate(tab, `(() => {
    const title = document.querySelector('[data-baseline-output] .dp-head h2');
    const range = document.createRange();
    range.selectNodeContents(title);
    return range.getClientRects().length === 1;
  })()`)) throw new Error("The expanded log title did not fit on one line");
  await captureBriefScreens(tab, input.capture_directory, "adoption-output-sheet");
  await setViewport(tab, 824, 844);
  const collapse = `document.querySelector('[data-baseline-output] button[aria-label="Collapse"]')`;
  if ((await until(tab, `(${collapse})?.focus(), document.activeElement === (${collapse})`)).timed_out) {
    throw new Error("The expanded log did not allow focusing Collapse where the Discover split still fits");
  }
  await setViewport(tab, 823, 844);
  const expandedHeading = `document.querySelector('[data-baseline-output] .dp[data-place="sheet"] h2')`;
  if ((await until(tab, `document.activeElement === (${expandedHeading})`)).timed_out) {
    throw new Error("Hiding Collapse did not move focus into the expanded log");
  }
  await setViewport(tab, 1440, 900);
  if (!await evaluate(tab, `document.activeElement === (${expandedHeading})`)) {
    throw new Error("Showing Collapse again moved focus out of the expanded log");
  }
  await evaluate(tab, `document.querySelector('[data-baseline-output] button[aria-label="Collapse"]').click(), true`);
  if ((await until(tab, `Boolean(document.querySelector('[data-baseline-output] .dp[data-place="side"]'))`)).timed_out) {
    throw new Error("Collapsing the baseline output did not restore the docked pane");
  }
  await tab.dt.send("Input.dispatchKeyEvent", {
    type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27,
  }, tab.sessionId);
  await until(tab, `!document.querySelector('[data-baseline-output] .dp')`);

  // Save a request on the failing commit with the chosen cmd/worker scope.
  await evaluate(tab, `(() => {
    const field = document.querySelector('textarea[name=brief]');
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value").set.call(field,
      "Adopt the worker package and expose a Goa health and job status API.");
    field.dispatchEvent(new Event("input", { bubbles: true }));
    return true;
  })()`);
  await until(tab, `!document.querySelector('[data-brief-form] button[type=submit]').disabled`);
  await evaluate(tab, `document.querySelector('[data-brief-form] button[type=submit]').click(), true`);
  const savedWithScope = await until(tab,
    `Boolean(location.search.startsWith('?change=') &&
      document.querySelector('main h1')?.textContent === 'Existing tests failed' &&
      document.querySelector('.brief-scope')?.textContent.includes('cmd/worker') &&
      document.querySelector('.adoption-baseline')?.textContent.includes('These tests already fail on') &&
      !document.querySelector('.adoption-card')?.textContent.includes('No serving entrypoint detected'))`);
  if (savedWithScope.timed_out) {
    throw new Error("Plan change did not open the scoped brief on the failing commit: url=" +
      await evaluate(tab, "location.href") + " text=" + await evaluate(tab, "document.querySelector('main')?.innerText"));
  }
  await captureBriefScreens(tab, input.capture_directory, "adoption-brief-failed");
  await setViewport(tab, 1440, 900);
  await tab.dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "light" }] }, tab.sessionId);

  // Rerun the failed check without changing the saved request or its commit.
  const savedAddress = await evaluate(tab, "location.href");
  const savedCommit = await evaluate(tab, "document.querySelector('.brief-scope code').textContent");
  await checkBaselineAfterDeviceChange(tab, input, savedAddress);
  await checkBaselineRerunInDiscover(dt, tab, input, savedAddress, savedCommit);

  // A commit made while the tab is hidden appears when the saved request is visible again.
  const laterTab = await openTab(dt);
  try {
    if ((await until(tab, "document.visibilityState === 'hidden'")).timed_out) {
      throw new Error("The saved request tab did not become hidden");
    }
    const advanced = await fetch(input.origin + "/__test/commit-unfixed", { method: "POST" });
    if (!advanced.ok) throw new Error("could not advance to another failing commit: " + advanced.status);
  } finally {
    await closeTab(dt, tab, laterTab);
  }
  const newerCommit = await evaluate(tab,
    `fetch('/workspace/overview', { headers: { Authorization: ${JSON.stringify(tab.session)} } })
      .then(async (response) => {
        if (!response.ok) throw new Error('Could not read the newer commit');
        return (await response.json()).adoption.repository.commit;
      })`);
  if (newerCommit.slice(0, 7) === savedCommit) throw new Error("The fixture did not advance the repository");
  const checkNewCommit = `Array.from(document.querySelectorAll('.adoption-actions button'))
    .find((button) => button.textContent.trim() === ${JSON.stringify(`Check commit ${newerCommit.slice(0, 7)}`)})`;
  if ((await until(tab, `Boolean(${checkNewCommit})`)).timed_out) {
    throw new Error("The newer commit could not be checked: " + await evaluate(tab, "document.querySelector('main')?.innerText"));
  }
  await evaluate(tab, `(${checkNewCommit}).click()`);
  const failedAgain = `document.querySelector('main h1')?.textContent === 'Existing tests failed' &&
    Boolean(document.querySelector('.adoption-baseline button[data-variant="primary"]'))`;
  if ((await until(tab, failedAgain)).timed_out) throw new Error("The newer commit did not report its failed baseline");
  const recoveryCopy = await evaluate(tab, `(() => {
    const card = document.querySelector('.adoption-card');
    return card?.innerText.includes('Checked commit ' + ${JSON.stringify(newerCommit.slice(0, 7))}) &&
      card.innerText.includes('These tests already fail on') &&
      !card.innerText.includes('Check for repository changes') &&
      !card.innerText.includes('before starting a Build');
  })()`);
  if (!recoveryCopy) {
    throw new Error("Failed tests did not name the checked commit and why design waits");
  }
  const changeID = new URL(savedAddress).searchParams.get("change");
  const startPath = "/workspace/adoption/briefs/" + encodeURIComponent(changeID) + "/start";
  const startPayload = {
    commit: newerCommit,
    progress: "start",
    strategy: "adopt_with_request",
    service: { type: "existing", value: { package_dir: "cmd/worker" } },
  };
  const refused = await evaluate(tab, `fetch(${JSON.stringify(startPath)}, {
    method: "POST", headers: {
      Authorization: ${JSON.stringify(tab.session)},
      "Content-Type": "application/json",
      "Highbay-UI-Build": document.querySelector('meta[name="highbay-ui-build"]').content,
    },
    body: JSON.stringify(${JSON.stringify(startPayload)}),
  }).then(async (response) => ({ status: response.status, message: await response.text() }))`);
  if (refused.status !== 422 || !refused.message.includes("fix the baseline tests")) {
    throw new Error("The server did not refuse to start the saved request on the failed commit: " + refused.status);
  }
  await reload(tab);
  const planBtn = `Array.from(document.querySelectorAll('.brief-delivery button')).find((button) =>
    button.textContent.trim() === 'Plan change')`;
  const heldOnFailure = `location.href === ${JSON.stringify(savedAddress)} && (${failedAgain}) &&
    document.querySelector('.brief-scope code')?.textContent === ${JSON.stringify(savedCommit)} &&
    document.querySelector('.brief-original')?.textContent.includes('Adopt the worker package') &&
    Boolean(${planBtn}) &&
    !Array.from(document.querySelectorAll('.brief-delivery button')).some((button) =>
      button.textContent.trim() === 'Start designing') &&
    Array.from(document.querySelectorAll('.adoption-actions button')).some((button) =>
      button.textContent.trim() === 'View test results')`;
  if ((await until(tab, heldOnFailure)).timed_out) {
    throw new Error("Reopening did not keep the request and offer Plan change without Start designing: " +
      await evaluate(tab, "document.querySelector('main')?.innerText"));
  }
  await captureBriefScreens(tab, input.capture_directory, "adoption-brief-newer-failed");
  await setViewport(tab, 1440, 900);
  // Click Plan change on the newer failing commit: advances planning on that
  // commit without starting a repository check or authorizing design execution.
  await evaluate(tab, `(${planBtn}).click(), true`);
  if ((await until(tab, `!(${planBtn}) &&
    document.querySelector('.brief-scope code')?.textContent === ${JSON.stringify(newerCommit.slice(0, 7))}`)).timed_out) {
    throw new Error("Plan change on the newer failing commit did not update the request: " +
      await evaluate(tab, "document.querySelector('main')?.innerText"));
  }
  const plannedCheck = await evaluate(tab, `Promise.all([
    fetch('/changes/briefs/' + encodeURIComponent(${JSON.stringify(changeID)}), { headers: { Authorization: ${JSON.stringify(tab.session)} } }).then((r) => r.json()),
    fetch('/workspace/overview', { headers: { Authorization: ${JSON.stringify(tab.session)} } }).then((r) => r.json()),
  ]).then(([brief, overview]) => ({ delivery: brief.delivery, running_check: overview.adoption?.running_check ?? null }))`);
  if (plannedCheck.delivery?.commit !== newerCommit || plannedCheck.delivery?.planning !== true ||
      (plannedCheck.delivery?.state !== "sending" && plannedCheck.delivery?.state !== "sent") ||
      plannedCheck.running_check !== null) {
    throw new Error("Plan change did not record planning-only delivery without starting checks: " +
      JSON.stringify(plannedCheck));
  }

  // Drop the workspace read that follows the commit while scrolled down. The
  // sticky reconnect strip must stay visible at the viewport top, and reconnect
  // must show the new commit.
  const reconnecting = `Array.from(document.querySelectorAll('.recovery-banner')).some((banner) => banner.textContent.includes('Reconnecting to Highbay'))`;
  await evaluate(tab, `(() => {
    const spacer = document.createElement('div');
    spacer.id = 'highbay-reconnect-scroll-spacer';
    spacer.style.height = '1600px';
    document.getElementById('highbay-workspace-view')?.appendChild(spacer);
    document.body.scrollTop = 480;
    const read = window.fetch;
    window.__restoreAdoptionConnection = () => {
      window.fetch = read;
      document.getElementById('highbay-reconnect-scroll-spacer')?.remove();
      document.body.scrollTop = 0;
    };
    window.fetch = (route, options) => new URL(route, location.origin).pathname === '/workspace/overview'
      ? Promise.reject(new TypeError('The workspace connection dropped'))
      : read(route, options);
    return true;
  })()`);
  try {
    const fixResp = await fetch(input.origin + "/__test/commit-fix", { method: "POST" });
    if (!fixResp.ok) throw new Error("failed to commit fix: " + fixResp.status);
    if ((await until(tab, reconnecting)).timed_out) throw new Error("Discover did not show the dropped workspace connection");
    const scrolledReconnect = await evaluate(tab, `(() => {
      const top = document.querySelector('.workspace-top')?.getBoundingClientRect();
      const banners = Array.from(document.querySelectorAll('.recovery-banner')).filter((el) => el.textContent.includes('Reconnecting to Highbay'));
      const bannerEl = banners[0] ?? null;
      const bannerStyle = bannerEl ? getComputedStyle(bannerEl) : null;
      const banner = bannerEl?.getBoundingClientRect();
      return {
        bodyScrollTop: Math.round(document.body.scrollTop),
        topY: top ? Math.round(top.top) : null,
        bannerCount: banners.length,
        bannerVisible: Boolean(banner && bannerStyle && bannerStyle.display !== "none" && bannerStyle.visibility !== "hidden" && banner.height > 0),
        bannerTop: banner ? Math.round(banner.top) : null,
        bannerBottom: banner ? Math.round(banner.bottom) : null,
        vh: window.innerHeight,
      };
    })()`);
    if (scrolledReconnect.bodyScrollTop < 200 || scrolledReconnect.topY !== 0 || scrolledReconnect.bannerCount !== 1 ||
        !scrolledReconnect.bannerVisible || scrolledReconnect.bannerTop === null ||
        scrolledReconnect.bannerTop < 0 || scrolledReconnect.bannerBottom > scrolledReconnect.vh) {
      throw new Error("Scrolled page lost sticky reconnect banner: " + JSON.stringify(scrolledReconnect));
    }
  } finally {
    await evaluate(tab, "window.__restoreAdoptionConnection(); delete window.__restoreAdoptionConnection; true");
  }
  const staleCommitOffered = await until(tab,
    `Boolean(!(${reconnecting}) && location.href === ${JSON.stringify(savedAddress)} &&
      document.querySelector('main h1')?.textContent === 'Repository is at a different commit' &&
      Array.from(document.querySelectorAll('.brief-delivery button')).some((b) => b.textContent.trim() === 'Start designing'))`);
  if (staleCommitOffered.timed_out) {
    throw new Error("Commit fix did not offer Start designing on new commit: " +
      await evaluate(tab, "document.querySelector('main')?.innerText"));
  }
  const editStart = `Array.from(document.querySelectorAll('.brief-delivery button'))
    .find(button => button.textContent.trim() === 'Edit options')`;
  if ((await until(tab, `Boolean(${editStart} && document.querySelector('.discover-saved-options')?.textContent.includes('Adopt cmd/worker'))`)).timed_out) {
    throw new Error("The stale request did not preserve its valid service choice in the summary");
  }
  await captureBriefScreens(tab, input.capture_directory, "adoption-brief-stale");
  await setViewport(tab, 1440, 900);
  await tab.dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "light" }] }, tab.sessionId);
  await evaluate(tab, `(${editStart}).click()`);
  if ((await until(tab, `document.activeElement?.getAttribute('aria-label') === 'Start options' &&
    document.querySelector('[aria-label="Main package to adopt"]')?.textContent.includes('cmd/worker')`)).timed_out) {
    throw new Error("Editing the saved options did not focus the group and preserve cmd/worker");
  }

  // Start the saved request on the fixed commit; server runs passing baseline and wakes Architect.
  await evaluate(tab,
    `Array.from(document.querySelectorAll('.brief-delivery button')).find((b) => b.textContent.trim() === 'Start designing')?.click(), true`);
  const autoSent = await until(tab,
    `document.querySelector('main h1')?.textContent === 'Your request' &&
      (document.querySelector('main .architect-work')?.innerText.includes('Your request is waiting to be opened') ||
        document.querySelector('main .stage-subtitle')?.innerText.includes('Sent to the Architect'))`);
  if (autoSent.timed_out) {
    throw new Error("Passing baseline did not notify Architect automatically: " +
      await evaluate(tab, "document.querySelector('main')?.innerText"));
  }
  const manualSendShown = await evaluate(tab,
    `Array.from(document.querySelectorAll('main button')).some(button =>
      ['Send to Architect', 'Retry request delivery', 'Retry test result notice'].includes(button.textContent.trim()))`);
  const autoSentNoManual = !autoSent.timed_out && !manualSendShown;
  if (await evaluate(tab, `document.querySelector('main')?.textContent.includes(${JSON.stringify(baselinePurpose)})`)) {
    throw new Error("The saved request still explained the test check after it passed");
  }

  // Architect opens the brief; UI transitions cleanly to reading.
  const id = await evaluate(tab, `new URLSearchParams(location.search).get('change')`);
  let opened = false;
  if (id) {
    const openResp = await fetch(input.origin + "/changes/briefs/" + encodeURIComponent(id) + "/open", {
      method: "POST",
      headers: { Authorization: "Bearer " + input.adoption_guide },
    });
    opened = openResp.ok;
  }
  if (opened) await reportBriefActivity(input.origin, input.adoption_guide, id, "working");
  const read = await until(tab, `document.querySelector('main .architect-work')?.innerText.includes('Check the requested behavior')`);

  // Check responsive widths on the adoption view.
  const responsive = [];
  for (const width of [1440, 1280, 960, 390]) {
    await setViewport(tab, width, 844, width < 1080);
    const measured = await evaluate(tab, `({
      width: ${width},
      document_scroll_width: document.documentElement.scrollWidth,
      viewport_width: document.documentElement.clientWidth
    })`);
    responsive.push(measured);
  }
  const violations = await evaluate(tab, `window.__highbayViolations.slice()`);
  await checkBaselineEvidenceAvailability(tab, input, savedRequests);
  await checkStandaloneBaselineRecovery(tab, input);
  facts.adoption = {
    class_shown: !classShown.timed_out,
    service_selected: serviceSelected,
    baseline_failed: !baselineFailed.timed_out,
    output_opened: outputOpened,
    saved_with_scope: !savedWithScope.timed_out,
    stale_commit_offered: !staleCommitOffered.timed_out,
    auto_sent_no_manual: autoSentNoManual,
    read: opened && !read.timed_out,
    violations,
    responsive,
  };
  await dt.send("Target.closeTarget", { targetId: tab.targetId });
}

// Check the same saved cleanup hold through Work, a scoped saved request,
// and a reload. The server has to resolve retry and replacement itself.
async function runHeldBaselineCleanupScenario(dt, input, facts) {
  const tab = await openTab(dt);
  await setViewport(tab, 1440, 900);
  const work = input.origin + "/views";
  const action = (label) => `Array.from(document.querySelectorAll('.adoption-card button, [data-brief-form] button'))
    .find(button => button.textContent.trim() === ${JSON.stringify(label)})`;
  const retry = action("Retry cleanup");
  const fresh = action("Run a fresh check");
  const saved = "document.body.innerText.includes('Your request is saved.')";
  const noRunning = `!Array.from(document.querySelectorAll('.adoption-baseline-head [data-variant]'))
    .some(badge => ['success', 'accent'].includes(badge.dataset.variant))`;
  const check = "document.querySelector('.adoption-baseline-head')?.textContent";
  const pending = `Boolean(${check}?.includes('Waiting for cleanup') && (${retry}) && (${fresh}) && ${noRunning})`;
  const unavailable = `Boolean(${check}?.includes('Needs fresh check') && !(${retry}) && (${fresh}) && ${noRunning})`;
  // Explicit Save and requests on another commit both lead with the checkout's
  // cleanup step in the page heading, so the tests' row repeats no badge.
  const pendingUnderHeading = `Boolean(document.querySelector('main h1')?.textContent === 'Waiting for cleanup' &&
    (${check}) !== undefined && !${check}.includes('Waiting for cleanup') && (${retry}) && (${fresh}) && ${noRunning})`;
  const unavailableUnderHeading = `Boolean(document.querySelector('main h1')?.textContent === 'Needs fresh check' &&
    (${check}) !== undefined && !${check}.includes('Needs fresh check') && !(${retry}) && (${fresh}) && ${noRunning})`;
  const viewportSizes = BRIEF_VIEWPORTS.filter(([width]) => [1280, 390, 320].includes(width));
  async function expect(expression, message) {
    if ((await until(tab, expression)).timed_out) throw new Error(message);
  }
  async function putFixture(pathname) {
    const response = await fetch(input.origin + "/__test/" + pathname, { method: "POST" });
    if (!response.ok) throw new Error(`The cleanup fixture ${pathname} failed: ${response.status}`);
  }
  async function capture(name, ready) {
    await expect(ready, `The cleanup view did not open for ${name}`);
    await captureBriefScreens(tab, input.capture_directory, `adoption-cleanup-${name}`, async () => {
      const card = "document.querySelector('.adoption-baseline')";
      await evaluate(tab, `(${card}).scrollIntoView({ block: "center", behavior: "instant" }), true`);
      if (!await evaluate(tab, `document.documentElement.scrollWidth <= document.documentElement.clientWidth`)) {
        throw new Error(`The cleanup card overflowed for ${name}`);
      }
    }, viewportSizes);
  }
  async function checkCurrentCommit() {
    const start = `Array.from(document.querySelectorAll('.adoption-card button'))
      .find(button => /^(Check commit |Run tests now$|Test this commit$)/.test(button.textContent.trim()))`;
    await expect(`Boolean(${start})`, "Work did not offer a check of the current commit");
    await activateLogControl(tab, start);
  }
  // Hold only the outgoing browser request to inspect both busy actions.
  // Release it to the real server for the refusal or restored result.
  async function retryWithCapture(opID, name) {
    const route = `/workspace/adoption/checks/${opID}/retry-cleanup`;
    await evaluate(tab, `(() => {
      const send = window.fetch;
      const gate = new Promise(resolve => window.releaseCleanup = resolve);
      window.fetch = async (url, options) => {
        if (url === ${JSON.stringify(route)}) {
          await gate;
          window.fetch = send;
        }
        return send.call(window, url, options);
      };
    })()`);
    try {
      await activateLogControl(tab, retry);
      await capture(name, `(${action("Retrying cleanup…")})?.disabled && (${fresh})?.disabled`);
    } finally {
      await evaluate(tab, "window.releaseCleanup(), delete window.releaseCleanup, true");
    }
  }

  await putFixture("commit-unfixed?result=cleanup-fail");
  await navigate(tab, work + "#link=" + input.link);
  await checkCurrentCommit();
  await capture("work-failed", pending);
  const failed = (await readBrowserWorkspace(tab, input)).adoption.baseline;
  if (failed.verdict !== "tests_failed") throw new Error("The held check did not retain its failed verdict");
  await navigate(tab, work);
  await expect(pending, "Work lost the cleanup hold on reopen");
  await activateLogControl(tab, action("View test results"));
  await showBaselineLog(tab, "TestOrdersBaseline", "example.com/orders/cmd/worker");
  await expect(`document.querySelector('[data-baseline-output] pre')?.textContent.includes('starting failure')`,
    "The held check did not open the exact failed test output");
  await navigate(tab, work);
  const requestGoal = `Array.from(document.querySelectorAll('.discover-goals button'))
    .find(button => button.querySelector('strong')?.textContent.trim() === 'Request a change')`;
  await expect(`Boolean(${requestGoal})`, "Work did not offer the request goal during the cleanup hold");
  await activateLogControl(tab, requestGoal);
  const save = action("Save request");
  const request = "Keep tracking details in the next request.";
  const field = "document.querySelector('textarea[name=brief]')";
  await expect(`Boolean(${field})`, "Work did not offer a request next to the held baseline");
  await evaluate(tab, `(${field}).focus(), true`);
  await tab.dt.send("Input.insertText", { text: request }, tab.sessionId);
  await expect(`Boolean((${save}) && !(${save}).disabled)`, "A cleanup hold did not let the owner save a request");
  await activateLogControl(tab, save);
  await capture("request-failed", `${saved} && ${pendingUnderHeading}`);
  const savedURL = await evaluate(tab, "location.href");
  await navigate(tab, savedURL);
  await expect(`${saved} && ${pendingUnderHeading}`, "The saved request lost its cleanup hold on reopen");

  await retryWithCapture(failed.op_id, "request-retrying");
  await expect(`${pendingUnderHeading} && document.querySelector('.adoption-baseline [role=alert]')?.textContent.includes('temporary files')`,
    "The cleanup refusal did not leave the saved verdict and both actions available");
  await putFixture("finish-check-cleanup");
  await activateLogControl(tab, retry);
  await capture("request-unverified", `${saved} && ${unavailableUnderHeading}`);
  await navigate(tab, work);
  await capture("work-unverified", unavailable);
  await activateLogControl(tab, fresh);
  await expect(`Boolean(${action("Rerun tests")})`, "A fresh check did not replace the unverified verdict");
  const replacement = (await readBrowserWorkspace(tab, input)).adoption.baseline;
  if (replacement.op_id === failed.op_id || replacement.commit !== failed.commit) {
    throw new Error("The fresh check did not replace the displayed check on the same commit");
  }

  await putFixture("commit-fix?standalone=true&result=cleanup-pass");
  await navigate(tab, savedURL);
  const { repository } = (await readBrowserWorkspace(tab, input)).adoption;
  const newerCommit = `Boolean(${action("Check commit " + repository.commit.slice(0, 7))}) && !(${retry})`;
  await capture("request-newer-commit", newerCommit);
  await navigate(tab, work);
  await capture("work-newer-commit", newerCommit);
  await checkCurrentCommit();
  await capture("work-passed", pending);
  const passing = (await readBrowserWorkspace(tab, input)).adoption.baseline;
  if (passing.verdict !== "passed") throw new Error("Cleanup did not retain the passing verdict");
  await navigate(tab, savedURL);
  await capture("request-passed", pendingUnderHeading);
  await navigate(tab, work);
  await expect(pending, "Work lost the passing hold on reopen");
  await putFixture("finish-check-cleanup?restore=true");
  await retryWithCapture(passing.op_id, "work-retrying");
  await expect(`!(${retry}) && !(${fresh})`, "The verified cleanup did not remove its actions");
  const settled = (await readBrowserWorkspace(tab, input)).adoption.baseline;
  if (settled.state !== "passed" || settled.op_id !== passing.op_id || settled.verdict !== undefined) {
    throw new Error("Retry cleanup must use the existing result without starting a fresh check");
  }
  await navigate(tab, savedURL);
  await expect(`document.querySelector('main')?.innerText.includes(${JSON.stringify(request)}) && !(${retry})`,
    "The saved request did not reopen after the passing check was usable");
  facts.cleanup = true;
  await dt.send("Target.closeTarget", { targetId: tab.targetId });
}

// A standalone test can fail and pass on a fixed commit without moving the
// next action below the saved requests or submitting the current draft.
async function checkStandaloneBaselineRecovery(tab, input) {
  const advance = await fetch(input.origin + "/__test/commit-unfixed", { method: "POST" });
  if (!advance.ok) throw new Error("Could not prepare a failing commit for the Work recovery");
  await setViewport(tab, 390, 844, true);
  await navigate(tab, input.origin + "/views");
  const testCommit = `Array.from(document.querySelectorAll('.adoption-card button'))
    .find(button => button.textContent.trim().startsWith('Check commit '))`;
  const stateShown = (state) => `document.querySelector('.adoption-baseline-head')?.textContent.includes(${JSON.stringify(state)})`;
  const nextToRequest = `(() => {
    const composer = document.querySelector('.project-composer-card');
    const check = document.querySelector('.adoption-card');
    const rows = document.querySelector('section[aria-label="Requests and designs"]');
    return composer !== null && check !== null && rows !== null &&
      rows.querySelectorAll('.workspace-rows > li').length >= 16 &&
      Boolean(composer.compareDocumentPosition(check) & Node.DOCUMENT_POSITION_FOLLOWING) &&
      Boolean(check.compareDocumentPosition(rows) & Node.DOCUMENT_POSITION_FOLLOWING);
  })()`;
  const start = `(${testCommit}) ?? Array.from(document.querySelectorAll('.adoption-card button'))
    .find(button => /^(Test this commit|Run tests now)$/.test(button.textContent.trim()))`;
  if ((await until(tab, `Boolean(${start}) && ${nextToRequest}`)).timed_out) {
    throw new Error("Work did not offer a check on the failing commit");
  }
  const field = "document.querySelector('textarea[name=brief]')";
  const draft = "Keep tracking details in the next request.";
  await evaluate(tab, `(${field}).focus(), (${field}).select(), true`);
  await tab.dt.send("Input.insertText", { text: draft }, tab.sessionId);
  const editorTop = `(() => {
    let top = 0;
    for (let element = ${field}; element !== null; element = element.offsetParent) top += element.offsetTop;
    return top;
  })()`;
  const startTop = await evaluate(tab, editorTop);
  const sameDraft = `(${field}).value === ${JSON.stringify(draft)} && ${editorTop} === ${startTop}`;
  const context = async () => ({
    ...await evaluate(tab, `({
      editorTop: ${editorTop},
      sameDraft: (${field}).value === ${JSON.stringify(draft)},
      nextToRequest: ${nextToRequest},
      action: (${testCommit})?.textContent.trim(),
      result: document.querySelector('.adoption-baseline-head')?.textContent,
    })`),
    initialEditorTop: startTop,
  });
  const requestOffset = tab.requests.length;
  await activateLogControl(tab, start);
  if ((await until(tab, `${stateShown("Tests failed")} && ${nextToRequest} && ${sameDraft}`)).timed_out) {
    throw new Error("The standalone failure did not stay between the unchanged Work draft and Requests and designs: " +
      JSON.stringify(await context()));
  }

  await evaluate(tab, `(() => {
    const editor = ${field};
    editor.scrollIntoView({ block: 'center', behavior: 'instant' });
    editor.focus({ preventScroll: true });
    editor.setSelectionRange(editor.value.length, editor.value.length);
    return true;
  })()`);
  const editorOnScreen = `Math.round((${field}).getBoundingClientRect().top)`;
  const beforeFix = await evaluate(tab, editorOnScreen);
  const fix = await fetch(input.origin + "/__test/commit-fix?standalone=true", { method: "POST" });
  if (!fix.ok) throw new Error("Could not commit the standalone test fix");
  if ((await until(tab, `Boolean(${testCommit}) && ${nextToRequest} && ${sameDraft} &&
    ${editorOnScreen} === ${beforeFix} && document.activeElement === (${field}) &&
    (${field}).selectionStart === (${field}).value.length`)).timed_out) {
    throw new Error("The check for the fixed commit did not stay between the Work draft and Requests and designs: " +
      JSON.stringify(await context()));
  }
  await activateLogControl(tab, testCommit);
  if ((await until(tab, `${stateShown("Passed")} && ${nextToRequest} && ${sameDraft}`)).timed_out) {
    throw new Error("The standalone passing result did not stay between the Work draft and Requests and designs: " +
      JSON.stringify(await context()));
  }
  const { repository, baseline } = (await readBrowserWorkspace(tab, input)).adoption;
  const posted = tab.requests.slice(requestOffset).some(({ method, url }) =>
    method === "POST" && (url.endsWith("/workspace/adoption/briefs") ||
      url.endsWith("/workspace/briefs") || url.endsWith("/changes/briefs")));
  if (baseline.commit !== repository.commit || baseline.state !== "passed" ||
      posted || await evaluate(tab, `(${field}).value`) !== draft) {
    throw new Error("The standalone pass did not preserve the unsent Work draft and exact checked commit");
  }
  await captureBriefScreens(tab, input.capture_directory, "adoption-work-standalone-passed");
}

// Reopen checks with missing or partial evidence. The owner can read what
// was saved and see whether a complete test verdict was recorded.
async function checkBaselineEvidenceAvailability(tab, input, savedRequests) {
  const button = (label) => `Array.from(document.querySelectorAll('main button'))
    .find(button => button.textContent.trim() === ${JSON.stringify(label)})`;
  const paneButton = (label) => `Array.from(document.querySelectorAll('[data-baseline-output] button'))
    .find(button => button.textContent.trim() === ${JSON.stringify(label)})`;
  const visibleOutput = (text) => `Array.from(document.querySelectorAll('[data-baseline-output] pre:not([hidden])'))
    .some(pre => pre.textContent.includes(${JSON.stringify(text)}))`;
  const agentsSurface = '.workspace-activity-panel, #highbay-agents[data-state="open"]:not([hidden])';
  const incompleteList = "These tests failed. Other failures may not have been recorded.";
  for (const test of [
    { mode: "unnamed", state: "tests_failed", next: "Rerun tests", open: "View test results", detail: "panic: startup failed before tests" },
    { mode: "single", state: "tests_failed", next: "Rerun tests", open: "View test results" },
    { mode: "incomplete", state: "setup_failed", next: "Retry check", open: "View check details",
      diagnostic: "Go test ended before reporting a verdict.", log: "available", detail: "starting failure" },
    { mode: "partial", state: "tests_failed", next: "Rerun tests", open: "View test results", detail: "panic: startup failed before tests" },
    { mode: "setup", state: "setup_failed", next: "Retry check", open: "View check details",
      diagnostic: "Go toolchain unavailable.", remainder: "Install a Go toolchain and try again.", log: "absent" },
    { mode: "damaged", state: "setup_failed", next: "Retry check", open: "View check details",
      diagnostic: "The preparation command stopped.", remainder: "End of the original diagnostic.", log: "unreadable" },
  ]) {
    const commit = await fetch(input.origin + "/__test/commit-unfixed?result=" + test.mode, { method: "POST" });
    if (!commit.ok) throw new Error("Could not prepare the " + test.mode + " check");
    await navigate(tab, input.origin + "/views");
    const check = `Array.from(document.querySelectorAll('.adoption-actions button'))
      .find(button => button.textContent.trim().startsWith('Check commit '))`;
    if ((await until(tab, `Boolean(${check})`)).timed_out) throw new Error("The new commit was not offered for checking");
    await evaluate(tab, `(${check}).click(), true`);
    if ((await until(tab, `Boolean(${button(test.next)}) && Boolean(${button(test.open)})`)).timed_out) {
      throw new Error("The " + test.mode + " result did not show what to do next");
    }
    const settled = (await readBrowserWorkspace(tab, input)).adoption;
    if (settled.baseline.state !== test.state) throw new Error("The browser reached the wrong check result: " + settled.baseline.state);
    if (test.mode === "single") {
      await checkRetryingFirstFailurePage(tab, button(test.next), button(test.open));
      continue;
    }
    await reload(tab);
    if ((await until(tab, `Boolean(${button(test.next)}) && Boolean(${button(test.open)})`)).timed_out) {
      throw new Error("The saved " + test.mode + " result was not actionable after reload");
    }
    if (test.diagnostic !== undefined) {
      const ready = "document.querySelector('.adoption-baseline')";
      if (!await evaluate(tab, `(${ready})?.querySelector('.check-diagnostic-excerpt')?.textContent === ${JSON.stringify(test.diagnostic)} &&
        !(${ready})?.textContent.includes(${JSON.stringify(test.remainder ?? "read_check_output")})`)) {
        throw new Error("The " + test.mode + " result did not show just the first diagnostic line on Work");
      }
    }
    if (test.mode === "incomplete") {
      // Reopen the seeded Work list before testing how its Agents surface
      // shares the viewport with the saved evidence reader.
      const work = `({ saved: document.querySelectorAll('section[aria-label="Requests and designs"] .workspace-rows > li').length,
        boxPresent: Boolean(document.querySelector('.workspace-activity-panel')),
        dockState: document.getElementById('highbay-agents')?.dataset.state ?? null,
        agentsVisible: Array.from(document.querySelectorAll(${JSON.stringify(agentsSurface)}))
          .some(element => element.checkVisibility({ visibilityProperty: true })) })`;
      const workReady = `(() => {
        const ready = ${work};
        return ready.saved >= ${savedRequests} && ready.agentsVisible;
      })()`;
      if ((await until(tab, workReady)).timed_out) {
        throw new Error("Work did not show its saved requests and Agents before paging the incomplete check: " +
          JSON.stringify(await evaluate(tab, work)));
      }
    }
    await evaluate(tab, `(${button(test.open)}).click(), true`);
    if (test.mode === "unnamed") {
      if ((await until(tab, `document.querySelector('[data-baseline-output]')?.textContent.includes('Go did not identify an individual failed test.') &&
        !document.querySelector('[data-baseline-output] .check-output-text')`)).timed_out) {
        throw new Error("A package-only failure did not explain why its test list was empty before opening the full log");
      }
      await showBaselineLog(tab);
    }
    if (test.mode === "partial") {
      if ((await until(tab, `document.querySelector('[data-baseline-output]')?.textContent.includes(${JSON.stringify(incompleteList)}) &&
        !document.querySelector('[data-baseline-output] pre')`)).timed_out) {
        throw new Error("The partial check did not describe the scope of its evidence");
      }
      await captureBriefScreens(tab, input.capture_directory, "adoption-partial-result");
      await checkBaselineFailureOutline(tab, input);
      await showBaselineLog(tab);
    }
    if (test.mode === "incomplete") {
      const source = `document.querySelector('[data-baseline-output] button[aria-label="View TestOrdersBaseline/missing_order in example.com/orders/cmd/worker"]')`;
      if (settled.next_action !== "run_baseline" || await evaluate(tab, `Boolean(${button("Prepare a fix")})`) ||
          (await until(tab, `Boolean(${source})`)).timed_out) {
        throw new Error("An incomplete check did not offer its recorded subtest without offering repair");
      }
      await captureBriefScreens(tab, input.capture_directory, "adoption-incomplete-result");
      await evaluate(tab, `(${source}).click(), true`);
      if ((await until(tab, `document.querySelector('[data-baseline-output] .baseline-source-file')?.textContent.includes('main_test.go')`)).timed_out) {
        throw new Error("The source of the recorded subtest could not be opened");
      }
      await captureBriefScreens(tab, input.capture_directory, "adoption-incomplete-source");
      const back = `document.querySelector('[data-baseline-output] button[aria-label="Back to check details"]')`;
      await evaluate(tab, `(${back}).click(), true`);
      if ((await until(tab, `document.activeElement === (${source})`)).timed_out) {
        throw new Error("Returning from subtest source did not restore its opener");
      }
      await activateLogControl(tab, paneButton("Load more failed tests"));
      const lastTest = `document.querySelector('[data-baseline-output] button[aria-label^="View TestReport10/"][aria-label$=" in example.com/orders/shipping"]')`;
      if ((await until(tab, `Boolean(${lastTest}) && !(${paneButton("Load more failed tests")})`)).timed_out) {
        throw new Error("The incomplete check did not reach the last saved test");
      }
      await setViewport(tab, 1280, 820);
      const endGeometry = `(() => {
        const row = ${lastTest};
        const body = row?.closest('.dp-body');
        const box = document.querySelector('.workspace-activity-panel');
        const dock = document.getElementById('highbay-agents');
        const agentsState = { boxPresent: Boolean(box), dockState: dock?.dataset.state ?? null };
        if (!row || !body) return { rowPresent: Boolean(row), bodyPresent: Boolean(body), agentsState };
        body.scrollTop = body.scrollHeight;
        const bounds = row.getBoundingClientRect();
        const reader = body.getBoundingClientRect();
        // At 1280px Agents can be a compact box or an open bottom dock.
        const surfaces = Array.from(document.querySelectorAll(${JSON.stringify(agentsSurface)}))
          .filter(element => element.checkVisibility({ visibilityProperty: true }))
          .map(element => ({ element, rect: element.getBoundingClientRect() }))
          .filter(({ rect }) => rect.width > 0 && rect.height > 0 && rect.top < innerHeight && rect.bottom > 0 &&
            rect.left < reader.right && reader.left < rect.right)
          .sort((first, second) => first.rect.top - second.rect.top);
        const agents = surfaces[0];
        const x = bounds.left + 12;
        const y = bounds.bottom - 8;
        const hit = document.elementFromPoint(x, y);
        const below = document.elementFromPoint(reader.left + reader.width / 2, reader.bottom + 10);
        const focus = document.activeElement;
        const hasMovement = (element) => element?.getAnimations().some(animation =>
          animation.pending || animation.playState === 'running') ?? false;
        return {
          agentsVisible: agents !== undefined,
          aboveAgents: bounds.bottom <= agents?.rect.top,
          aboveReaderBottom: bounds.bottom <= reader.bottom + 1,
          hitsRow: row.contains(hit),
          viewport: [innerWidth, innerHeight],
          pane: body.closest('.dp')?.dataset.place,
          row: [bounds.top, bounds.bottom],
          reader: [reader.top, reader.bottom],
          agents: agents ? { kind: agents.element.id === 'highbay-agents' ? 'dock' : 'box',
            top: agents.rect.top, bottom: agents.rect.bottom } : null,
          agentsState,
          scroll: [body.scrollTop, body.scrollHeight - body.clientHeight],
          hit: { x, y, tag: hit?.tagName, inReader: body.contains(hit), inAgents: agents?.element.contains(hit) },
          belowReader: { tag: below?.tagName, inBox: box?.contains(below), inDock: dock?.contains(below) },
          focus: { tag: focus?.tagName, inReader: body.contains(focus), inRow: row.contains(focus) },
          movement: {
            pane: hasMovement(body.closest('.dp')),
            row: hasMovement(row),
            agents: hasMovement(agents?.element),
          },
        };
      })()`;
      const readEnd = `(() => {
        const end = ${endGeometry};
        return end.agentsVisible && end.aboveAgents && end.aboveReaderBottom && end.hitsRow;
      })()`;
      if ((await until(tab, readEnd)).timed_out) {
        throw new Error("The last saved test could not scroll above Agents: " +
          JSON.stringify(await evaluate(tab, endGeometry)));
      }
      await captureBriefScreens(tab, input.capture_directory, "adoption-incomplete-list-end", async () => {
        await evaluate(tab, readEnd);
      });
    }
    if (test.diagnostic !== undefined) {
      const summary = "document.querySelector('.check-output-diagnostic .check-diagnostic-excerpt')?.textContent";
      if ((await until(tab, `(${summary}) === ${JSON.stringify(test.diagnostic)}`)).timed_out) {
        throw new Error("The " + test.mode + " details hid the recovery information");
      }
      if (await evaluate(tab, `document.querySelector('[data-baseline-output] .baseline-test-failures')?.textContent.includes(
          'A list of failed tests is unavailable.')`)) {
        throw new Error("The " + test.mode + " details showed an unavailable failed-test list");
      }
      const stillLoading = "document.querySelector('[data-baseline-output] .baseline-test-failures [role=status]') !== null";
      const viewLog = paneButton("View saved log");
      const logFailed = "document.querySelector('.check-output-diagnostic [role=alert]')?.textContent.includes('couldn’t read the saved check log')";
      if ((await until(tab, `!(${stillLoading}) && Boolean(${viewLog}) === ${test.log === "available"} &&
        Boolean(${logFailed}) === ${test.log === "unreadable"}`)).timed_out) {
        throw new Error("The " + test.mode + " details showed the wrong saved log action");
      }
      await captureBriefScreens(tab, input.capture_directory, "adoption-" + test.mode + "-details");
      if (test.remainder !== undefined) {
        if (await evaluate(tab, `(${summary})?.includes(${JSON.stringify(test.remainder)}) || ${visibleOutput(test.remainder)}`)) {
          throw new Error("The full diagnostic appeared before opening it");
        }
        await evaluate(tab, `(${paneButton("Show original diagnostic")}).click(), true`);
        if ((await until(tab, visibleOutput(test.remainder))).timed_out) {
          throw new Error("The original " + test.mode + " diagnostic could not be opened");
        }
        await captureBriefScreens(tab, input.capture_directory, "adoption-" + test.mode + "-diagnostic");
      }
      if (test.log === "available") {
        const viewport = "document.querySelector('[data-baseline-output] .dp-body')";
        const position = await evaluate(tab, `(() => {
          (${viewLog}).focus();
          (${viewport}).scrollTop = 12;
          return (${viewport}).scrollTop;
        })()`);
        if (position === 0 || !await evaluate(tab, `document.activeElement === (${viewLog})`)) {
          throw new Error("The saved log round trip did not start on its focused opener above a scrolled test list");
        }
        await pressEnter(tab);
        if ((await until(tab, visibleOutput(test.detail))).timed_out) {
          throw new Error("The original check output could not be opened from Check details");
        }
        await captureBriefScreens(tab, input.capture_directory, "adoption-incomplete-output");
        const back = `document.querySelector('[data-baseline-output] button[aria-label="Back to check details"]')`;
        await evaluate(tab, `(${back}).focus()`);
        await pressEnter(tab);
        if ((await until(tab, `document.activeElement === (${viewLog}) && (${viewport}).scrollTop === ${position}`)).timed_out) {
          throw new Error("Back from the saved log did not restore focus to View saved log and the check details reading position");
        }
        await captureBriefScreens(tab, input.capture_directory, "adoption-incomplete-log-return");
        if (!await evaluate(tab, `document.querySelector('[data-baseline-output] .baseline-test-failures')?.textContent.includes(${JSON.stringify(incompleteList)})`)) {
          throw new Error("The incomplete check did not describe its recorded failures");
        }
        await setViewport(tab, 1440, 900);
        continue;
      }
    }
    if (test.detail !== undefined && (await until(tab, visibleOutput(test.detail))).timed_out) {
      throw new Error("The original " + test.mode + " output could not be opened");
    }
    await captureBriefScreens(tab, input.capture_directory, "adoption-" + test.mode + "-output");
    await setViewport(tab, 1440, 900);
  }
}

// A failed first read has no list yet. FailedBaselinePreview and
// BaselineOutputPane share page 1: reloading under a temporary 502 surfaces
// the outage on the card without duplicating the failed read when opening View
// test results, and a keyboard retry keeps focus while reading before offering
// the first result in both the pane and card preview.
async function checkRetryingFirstFailurePage(tab, nextAction, opener) {
  const { identifier } = await tab.dt.send("Page.addScriptToEvaluateOnNewDocument", {
    source: `(() => {
      const fetchPage = window.fetch.bind(window);
      let failureRequests = 0;
      window.firstFailureRequests = () => failureRequests;
      window.fetch = async (route, options) => {
        if (new URL(route, location.origin).pathname.endsWith('/failures')) {
          failureRequests += 1;
          if (failureRequests === 1) {
            return new Response('{}', { status: 502 });
          }
          if (failureRequests === 2) {
            await new Promise(resolve => { window.releaseFirstFailurePage = resolve; });
          }
        }
        return fetchPage(route, options);
      };
      window.restoreFirstFailureFetch = () => { window.fetch = fetchPage; };
    })()`,
  }, tab.sessionId);
  const previewAlert = "document.querySelector('.baseline-preview [role=alert]')";
  const previewRetry = `Array.from(document.querySelectorAll('.baseline-preview button'))
    .find(button => button.textContent.trim() === 'Try again')`;
  const retry = `Array.from(document.querySelectorAll('[data-baseline-output] button'))
    .find(button => button.textContent.trim() === 'Try again')`;
  try {
    await reload(tab);
    if ((await until(tab, `Boolean(${nextAction}) && Boolean(${opener})`)).timed_out) {
      throw new Error("The saved single result was not actionable after reload");
    }
    if ((await until(tab, `Boolean((${previewAlert})?.textContent.includes('Couldn’t load failed tests.')) && Boolean(${previewRetry}) && window.firstFailureRequests?.() === 1`)).timed_out) {
      throw new Error("A failed first preview read did not surface an explicit alert and Try again on Work");
    }
    await evaluate(tab, `(${opener}).click(), true`);
    if ((await until(tab, `Boolean(${retry}) && window.firstFailureRequests?.() === 1`)).timed_out) {
      throw new Error("A failed first read did not reuse its recorded error and offer a retry without a duplicate request");
    }
    await evaluate(tab, `(${retry}).focus(), true`);
    await pressEnter(tab);
    if ((await until(tab, "typeof window.releaseFirstFailurePage === 'function' && window.firstFailureRequests?.() === 2")).timed_out ||
        !await evaluate(tab, "document.activeElement?.textContent.trim() === 'Loading…'")) {
      throw new Error("The focused retry did not show the pending first-page read");
    }
    await evaluate(tab, "window.releaseFirstFailurePage(), true");
    const first = `document.querySelector('[data-baseline-output] button[aria-label="View TestOrdersBaseline in example.com/orders/cmd/worker"]')`;
    const previewFirst = `document.querySelector('.baseline-preview button[aria-label="View TestOrdersBaseline in example.com/orders/cmd/worker"]')`;
    if ((await until(tab, `Boolean(${first}) && document.activeElement === (${first}) && (${previewAlert}) === null && Boolean(${previewFirst}) && window.firstFailureRequests?.() === 2`)).timed_out) {
      throw new Error("The one-page retry did not transfer focus to its first saved result and recover the card preview");
    }
  } finally {
    await tab.dt.send("Page.removeScriptToEvaluateOnNewDocument", { identifier }, tab.sessionId);
    await evaluate(tab, `(() => {
      window.releaseFirstFailurePage?.();
      window.restoreFirstFailureFetch?.();
      delete window.releaseFirstFailurePage;
      delete window.restoreFirstFailureFetch;
      delete window.firstFailureRequests;
      return true;
    })()`);
  }
}

// Check the saved test outline at phone widths, including a failure that
// gains a sibling while the reader is still focused on its original row.
async function checkBaselineFailureOutline(tab, input) {
  const pane = "document.querySelector('[data-baseline-output]')";
  const body = `(${pane}).querySelector('.dp-body')`;
  const worker = "example.com/orders/cmd/worker";
  const root = "TestReconcileDelivery";
  const control = (label) => `(${pane}).querySelector(${JSON.stringify('button[aria-label="' + label + '"]')})`;
  const output = (name) => control("View " + name + " in " + worker);
  const group = (name) => `Array.from((${pane}).querySelectorAll('.baseline-failure-group > h5'))
    .find(heading => heading.querySelector('code').textContent === ${JSON.stringify(name)} &&
      heading.closest('.baseline-test-failure-list > li').querySelector('h4').textContent === ${JSON.stringify(worker)})`;
  const settle = async (condition, message) => {
    if ((await until(tab, condition)).timed_out) throw new Error(message);
  };
  const unavailableSource = (test) => settle(`(() => {
    const view = (${pane}).querySelector('.baseline-source');
    return (${pane}).querySelector('h2')?.textContent === ${JSON.stringify(test)} &&
      view?.querySelector('p')?.textContent === 'Highbay could not identify the exact source location in the checked commit.' &&
      view.querySelector('button') === null;
  })()`, "The empty source view did not preserve the test name or describe the missing source accurately");
  const back = control("Back to all failed tests");
  await setViewport(tab, 320, 844, true);
  await settle(`Boolean(${group(root)}) &&
    (${output("TestOrdersBaseline")})?.offsetWidth > 0 && (${group("TestOrdersBaseline")}) === undefined &&
    (${group(root)}).nextElementSibling.querySelectorAll('button').length === 17`,
    "The outline did not offer the first report directly and group the 17 later subtests");
  const attempted = output(root + "/first_attempt/network_timeout");
  const retried = output(root + "/retry/network_timeout");
  await settle(`(${attempted})?.querySelector('code').textContent === 'first_attempt/network_timeout' &&
    (${retried})?.querySelector('code').textContent === 'retry/network_timeout'`,
    "The outline did not show both full relative paths");
  await captureBriefScreens(tab, input.capture_directory, "adoption-failure-outline", async () => {
    await evaluate(tab, `(${group(root)}).scrollIntoView({block:'start',behavior:'instant'}), true`);
  });
  const lateGroupRow = output(root + "/delivery/no_driver");
  const stickyContext = (row, heading, label, pinned = false) => `(() => {
    const control = ${row};
    const context = ${heading};
    if (!control || !context?.textContent.includes(${JSON.stringify(label)})) return false;
    const visible = (${body}).getBoundingClientRect();
    const title = context.getBoundingClientRect();
    const bounds = control.getBoundingClientRect();
    return title.top >= visible.top - 1 && title.bottom <= bounds.top && bounds.bottom <= visible.bottom &&
      (!${pinned} || Math.abs(title.top - visible.top) <= 1) &&
      context.contains(document.elementFromPoint(title.left + 8, title.top + title.height / 2));
  })()`;
  for (const width of [320, 390]) {
    await setViewport(tab, width, 844, true);
    const fits = await evaluate(tab, `(() => {
      const list = (${group(root)}).nextElementSibling;
      const rows = [...list.querySelectorAll('button')];
      return rows.length === 17 && list.scrollWidth <= list.clientWidth &&
        rows.every(row => row.offsetHeight >= 44 && row.getBoundingClientRect().right <= innerWidth);
    })()`);
    if (!fits) throw new Error("The outline clipped a test name or control at " + width + " px");
    await evaluate(tab, `(${lateGroupRow}).scrollIntoView({block:'center',behavior:'instant'}), true`);
    await settle(stickyContext(lateGroupRow, group(root), "./cmd/worker", true),
      "A scrolled subtest lost its package or parent at " + width + " px");
  }
  await activateLogControl(tab, retried);
  await settle(`(${pane}).querySelector('h2')?.textContent === '${root}/retry/network_timeout' &&
    (${pane}).querySelector('pre')?.textContent.startsWith('--- FAIL: ${root}/retry/network_timeout')`,
    "The selected retry subtest did not open its own saved output");
  await unavailableSource(root + "/retry/network_timeout");
  await captureBriefScreens(tab, input.capture_directory, "adoption-failure-outline-source-from-log-unavailable");
  await setViewport(tab, 390, 844, true);
  await activateLogControl(tab, back);
  await settle(`document.activeElement === (${retried}) && Boolean(${group(root)})`,
    "Back from the subtest evidence did not restore its row and package group");

  const missingName = root + "/missing_order/when_the_customer_changes_the_delivery_window_and_pickup_address";
  const missing = output(missingName);
  await activateLogControl(tab, missing);
  await unavailableSource(missingName);
  await setViewport(tab, 320, 844, true);
  if (!await evaluate(tab, `(() => {
    const heading = (${pane}).querySelector('h2');
    const log = (${pane}).querySelector('.check-output-log');
    return heading.getBoundingClientRect().right <= innerWidth && heading.scrollWidth <= heading.clientWidth &&
      log.textContent.includes('The saved log has no starting point for this test.');
  })()`)) throw new Error("The exact test name overflowed the unavailable-source view");
  await captureBriefScreens(tab, input.capture_directory, "adoption-failure-outline-source-unavailable");
  await setViewport(tab, 390, 844, true);
  await activateLogControl(tab, back);
  await settle(`document.activeElement === (${missing})`, "Back did not restore the source-only row");

  const name = "TestReport2/when_the_order_has_several_shipments_in_different_warehouses/and_the_worker_updates_the_requested_shipping_address";
  const original = output(name);
  const newReport = output("TestReport2/after_another_attempt");
  const load = `Array.from((${pane}).querySelectorAll('button')).find(button => button.textContent.trim() === 'Load more failed tests')`;
  await evaluate(tab, `(() => {
    // Hold only the next request so focus is already on the original result
    // when the browser receives the next page.
    const fetchPage = window.fetch;
    window.fetch = async (route, options) => {
      const url = new URL(route, location.origin);
      if (url.pathname.endsWith('/failures') && url.searchParams.has('cursor')) {
        await new Promise(resolve => { window.releaseFailurePage = resolve; });
      }
      return fetchPage(route, options);
    };
    window.restoreFailureFetch = () => { window.fetch = fetchPage; };
    (${load}).focus();
    return true;
  })()`);
  try {
    if (!await evaluate(tab, `document.activeElement === (${load})`)) {
      throw new Error("The Load more action did not take keyboard focus");
    }
    await pressEnter(tab);
    await settle("typeof window.releaseFailurePage === 'function'", "Enter did not request the continuation");
    await settle(`document.activeElement?.textContent.trim() === 'Loading…'`,
      "The pagination control lost keyboard focus while waiting for the page");
    await evaluate(tab, `(() => {
      const opener = ${original};
      opener.scrollIntoView({block:'center',behavior:'instant'});
      opener.focus({preventScroll:true});
      window.baselineFailureAnchor = { opener, top: opener.getBoundingClientRect().top };
      return true;
    })()`);
    await evaluate(tab, "window.releaseFailurePage(), true");
    await settle(`(${newReport})?.offsetWidth > 0 && Boolean(${group("TestReport2")})`,
      "The next page did not show the group around its existing row");
    const anchor = await evaluate(tab, `(() => {
      const {opener, top} = window.baselineFailureAnchor;
      return {
        sameRow: opener === (${original}),
        focused: opener === document.activeElement,
        offset: opener.getBoundingClientRect().top - top,
      };
    })()`);
    if (!anchor.sameRow || !anchor.focused || Math.abs(anchor.offset) > 2) {
      throw new Error("The next page moved the reader off the focused test: " + JSON.stringify(anchor));
    }
    const originalScroll = await evaluate(tab, `(${body}).scrollTop`);
    await pressEnter(tab);
    await settle(`(${pane}).querySelector('pre')?.textContent.startsWith(${JSON.stringify("--- FAIL: " + name)})`,
      "The promoted row no longer opened its original saved output");
    await activateLogControl(tab, back);
    await settle(`window.baselineFailureAnchor.opener === document.activeElement &&
      Math.abs((${body}).scrollTop - ${originalScroll}) <= 2`,
      "Back did not restore the original row and scroll position after loading more");
    await captureBriefScreens(tab, input.capture_directory, "adoption-failure-outline-return");
  } finally {
    await evaluate(tab, `(() => {
      window.releaseFailurePage?.();
      window.restoreFailureFetch();
      delete window.releaseFailurePage;
      delete window.restoreFailureFetch;
      delete window.baselineFailureAnchor;
      return true;
    })()`);
  }

  // Leave focus on Load more this time. When the last page removes the
  // control, the next recorded test is the reader's direct way into the page.
  const open = `Array.from(document.querySelectorAll('.adoption-actions button'))
    .find(button => button.textContent.trim() === 'View test results')`;
  await activateLogControl(tab, control("Close Baseline tests failed"));
  await activateLogControl(tab, open);
  await settle(`Boolean(${load})`, "Reopening the saved results did not restore the first page");
  await evaluate(tab, `(${load}).focus(), true`);
  await pressEnter(tab);
  const nextTest = "TestReport3" + name.slice("TestReport2".length);
  const next = control("View " + nextTest + " in example.com/orders/inventory");
  const handedOff = await until(tab, `Boolean(${next}) && document.activeElement === (${next}) && !(${load})`);
  if (handedOff.timed_out) {
    const focus = await evaluate(tab, `(() => {
      const active = document.activeElement;
      return {
        active: active?.getAttribute('aria-label') ?? (active?.textContent.trim() ?? '').slice(0, 100),
        expected: (${next})?.getAttribute('aria-label') ?? null,
        firstNew: (${pane}).querySelector('[data-failure-index="32"] button')?.getAttribute('aria-label') ?? null,
        continuation: Boolean(${load}),
      };
    })()`);
    throw new Error("Keyboard focus did not reach the first new result: " + JSON.stringify(focus));
  }
  const nextPackage = `(${next}).closest('.baseline-test-failure-list > li').querySelector('h4')`;
  const readNext = async () => {
    await evaluate(tab, `(${next}).scrollIntoView({block:'center',behavior:'instant'}), true`);
    await settle(stickyContext(next, nextPackage, "example.com/orders/inventory"),
      "The next page lost its selected result's package context");
  };
  const previous = output(root + "/return/no_label");
  const lastWorker = output(root + "/return/unknown_shipment");
  const firstInventory = control("View TestReport0" + name.slice("TestReport2".length) + " in example.com/orders/inventory");
  const parentName = `(${group(root)}).querySelector('code')`;
  for (const width of [1280, 390, 320]) {
    await setViewport(tab, width, width === 1280 ? 820 : 844, width <= 390);
    // Narrow the parent text at 320 px to exercise a wrapped sticky heading.
    if (width === 320) {
      await evaluate(tab, `(${parentName}).style.maxInlineSize = '14ch', true`);
      const wrapped = await evaluate(tab, `(${parentName}).getBoundingClientRect().height > parseFloat(getComputedStyle(${parentName}).lineHeight) * 1.5`);
      if (!wrapped) throw new Error("The phone fixture did not wrap the parent name");
    }
    await evaluate(tab, `(${firstInventory}).focus(), true`);
    for (const [control, backward] of [[lastWorker, true], [previous, true], [lastWorker, false], [firstInventory, false]]) {
      for (const type of ["keyDown", "keyUp"]) {
        await tab.dt.send("Input.dispatchKeyEvent", {
          type, key: "Tab", code: "Tab", windowsVirtualKeyCode: 9, modifiers: backward ? 8 : 0,
        }, tab.sessionId);
      }
      await settle(`(() => {
        const row = ${control};
        if (row !== document.activeElement) return false;
        const bounds = row.getBoundingClientRect();
        const x = bounds.left + 16;
        return [bounds.top + 2, bounds.bottom - 2].every(y => row.contains(document.elementFromPoint(x, y)));
      })()`, "A sticky heading covered the focused test at " + width + " px");
    }
    if (width === 320) await evaluate(tab, `(${parentName}).style.removeProperty('max-inline-size'), true`);
  }
  await setViewport(tab, 320, 844, true);
  await evaluate(tab, `(${next}).focus({preventScroll:true}), true`);
  await readNext();
  await captureBriefScreens(tab, input.capture_directory, "adoption-failure-outline-next", readNext);
  await setViewport(tab, 1440, 900);
}

// Read the same browser-owned workspace while testing what was saved by a click.
async function readBrowserWorkspace(tab, input) {
  const response = await fetch(input.origin + "/workspace/overview", {
    headers: { Authorization: tab.session, "Sec-Fetch-Site": "same-origin" },
    signal: AbortSignal.timeout(STEP_TIMEOUT_MS),
  });
  if (!response.ok) throw new Error("Reading the browser workspace failed: " + response.status);
  return response.json();
}

// Reopening a saved request with an earlier device proof offers an ordinary
// check and keeps the failed operation inspectable after checking again.
async function checkBaselineAfterDeviceChange(tab, input, savedAddress) {
  const prior = (await readBrowserWorkspace(tab, input)).adoption.baseline;
  const stale = await fetch(input.origin + "/__test/stale-baseline-device", { method: "POST" });
  if (!stale.ok) throw new Error("Could not age the saved baseline device proof: " + await stale.text());
  await reload(tab);
  const action = (label) => `Array.from(document.querySelectorAll('main button'))
    .find((button) => button.textContent.trim() === ${JSON.stringify(label)})`;
  const normal = action("Test this commit");
  if ((await until(tab, `Boolean(${normal}) && !(${action("Rerun tests")})`)).timed_out) {
    throw new Error("Reopening an older device proof did not offer an ordinary baseline check");
  }
  const consequence = await evaluate(tab, `(() => {
    const description = document.getElementById((${normal}).getAttribute('aria-describedby'))?.textContent;
    return description?.includes("Runs your tests locally without starting design.") &&
      !description.includes("before sending your saved request to the Architect");
  })()`);
  if (!consequence) throw new Error("Testing this saved request did not explain what follows a pass");
  await captureBriefScreens(tab, input.capture_directory, "adoption-baseline-normal-check-ready");
  await setViewport(tab, 1440, 900);
  await tab.dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "light" }] }, tab.sessionId);
  const first = tab.requests.length;
  await evaluate(tab, `(${normal}).click()`);
  const started = ({ method, url }) => method === "POST" && url.endsWith("/workspace/adoption/baseline");
  await settle(tab, started, 1);
  const requests = tab.requests.slice(first).filter(started);
  if (requests.length !== 1 || requests[0].status !== 202) {
    throw new Error("The ordinary baseline check did not start");
  }
  const earlier = action("View earlier test results");
  if ((await until(tab, `Boolean(${earlier}) && Boolean(${action("Rerun tests")}) &&
    location.href === ${JSON.stringify(savedAddress)}`)).timed_out) {
    throw new Error("The ordinary check did not keep the earlier failed log on the saved request");
  }
  const restored = (await readBrowserWorkspace(tab, input)).adoption;
  if (restored.previous_baseline?.op_id !== prior.op_id || restored.baseline.op_id === prior.op_id ||
      restored.baseline.commit !== prior.commit) {
    throw new Error("The ordinary check did not save a fresh operation and the previous failure on the same commit");
  }
  await evaluate(tab, `(${earlier}).click()`);
  await showBaselineLog(tab, "TestOrdersBaseline", "example.com/orders/cmd/worker");
  if ((await until(tab, `document.querySelector('[data-baseline-output] pre')
    ?.textContent.includes('FAIL: TestOrdersBaseline')`)).timed_out) {
    throw new Error("The earlier failure log did not open after checking again");
  }
  await checkStartingTestSource(tab, input, {
    test: "TestOrdersBaseline", pkg: "example.com/orders/cmd/worker",
    path: "cmd/worker/main_test.go", expected: 't.Fatal("starting failure")',
    line: 4, mark: "reported_failure", capture: "adoption-baseline-normal-check-earlier-source",
  });
  await tab.dt.send("Input.dispatchKeyEvent", {
    type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27,
  }, tab.sessionId);
  if ((await until(tab, "!document.querySelector('[data-baseline-output] .dp')")).timed_out) {
    throw new Error("Closing the earlier failure did not return to the saved request");
  }
  await setViewport(tab, 1440, 900);
}

// checkBaselineRerunInDiscover lets another tab start a held check while the
// saved request has the previous output open and a request in flight.
async function checkBaselineRerunInDiscover(dt, tab, input, savedAddress, savedCommit) {
  const route = "/workspace/adoption/baseline/rerun";
  const rerun = `Array.from(document.querySelectorAll('.adoption-actions button'))
    .find((button) => button.textContent.trim() === 'Rerun tests')`;
  const earlier = `Array.from(document.querySelectorAll('main button'))
    .find((button) => button.textContent.trim() === 'View earlier test results')`;
  const readAdoption = `fetch('/workspace/overview', {
    headers: { Authorization: ${JSON.stringify(tab.session)} },
  }).then(async (response) => {
    if (!response.ok) throw new Error('Could not read adoption: ' + response.status);
    return (await response.json()).adoption;
  })`;
  const original = (await evaluate(tab, readAdoption)).baseline;
  if (original?.state !== "tests_failed" || original.commit.slice(0, 7) !== savedCommit) {
    throw new Error("The starting baseline must be a failure on the saved request's commit");
  }
  if ((await until(tab, `Boolean(${rerun})`)).timed_out) throw new Error("The saved request offers no baseline rerun");
  const rerunDescribesCommit = await evaluate(tab, `(() => {
    const description = document.getElementById((${rerun}).getAttribute('aria-describedby'));
    return description?.textContent.includes(${JSON.stringify(savedCommit)}) === true &&
      description.textContent.includes("locally");
  })()`);
  if (!rerunDescribesCommit) throw new Error("The baseline rerun did not identify which commit it checks");
  for (const [width, height] of [[1280, 820], [390, 844]]) {
    await setViewport(tab, width, height, width === 390);
    const fits = await evaluate(tab, `(() => {
      const bounds = (${rerun}).getBoundingClientRect();
      return bounds.width > 0 && bounds.left >= 0 && bounds.right <= innerWidth &&
        document.documentElement.scrollWidth <= document.documentElement.clientWidth;
    })()`);
    if (!fits) throw new Error("The baseline rerun action overflowed at " + width + "px");
  }
  await captureBriefScreens(tab, input.capture_directory, "adoption-baseline-rerun-ready");
  await setViewport(tab, 1440, 900);

  // Delay this tab's POST so the Home tab wins using the same displayed failure.
  await evaluate(tab, `(() => {
    const send = window.fetch.bind(window);
    const gate = new Promise((resolve) => { window.__releaseBaselineRerun = resolve; });
    window.fetch = async (url, options) => {
      if (url === ${JSON.stringify(route)}) await gate;
      return send(url, options);
    };
    const button = ${rerun};
    button.click();
    button.click();
    return true;
  })()`);
  if ((await until(tab, `Array.from(document.querySelectorAll('.adoption-actions button'))
    .some((button) => button.disabled && button.textContent.trim() === 'Starting check…')`)).timed_out) {
    throw new Error("The saved request did not block repeat clicks while its rerun was pending");
  }
  await evaluate(tab, `Array.from(document.querySelectorAll('.adoption-actions button'))
    .find((button) => button.textContent.trim() === 'View test results')?.click(), true`);
  await showBaselineLog(tab);
  const openedLog = `document.querySelector('[data-baseline-output] pre')?.textContent.includes('FAIL: TestOrdersBaseline')`;
  if ((await until(tab, openedLog)).timed_out) throw new Error("The prior baseline log could not be opened");

  const home = await openTab(dt);
  await setViewport(home, 1440, 900);
  await navigate(home, input.origin + "/views");
  if ((await until(home, `Boolean(${rerun})`)).timed_out) throw new Error("Project Home offers no baseline rerun");
  await captureBriefScreens(home, input.capture_directory, "adoption-home-rerun-ready");
  await setViewport(home, 1440, 900);
  const finishURL = input.origin + "/__test/finish-baseline";
  const hold = await fetch(finishURL + "?rerun=hold", { method: "POST" });
  if (!hold.ok) throw new Error("Could not hold the rerun verdict: " + hold.status);
  const posts = (page) => page.requests.filter((entry) => entry.method === "POST" && entry.url.endsWith(route));
  try {
    await evaluate(home, `(${rerun}).click(), true`);
    const running = await until(home, `document.querySelector('.adoption-baseline')?.textContent.includes('Running') &&
      !(${rerun}) && Boolean(${earlier})`);
    if (running.timed_out || posts(home).length !== 1 || posts(home)[0].status !== 202) {
      throw new Error("Project Home did not start exactly one rerun and keep the earlier failure accessible");
    }
    await dt.send("Page.bringToFront", {}, tab.sessionId);
    const retained = await until(tab, `(${openedLog}) && document.querySelector('[data-baseline-output] .dp-sub')
      ?.textContent.includes('Earlier check · commit')`);
    if (retained.timed_out) throw new Error("The other tab's open log lost its earlier check identity");
    await evaluate(tab, "window.__releaseBaselineRerun(), true");
    const rejected = await until(tab, `Boolean(document.querySelector('.adoption-baseline [role=alert]')) &&
      document.querySelector('main h1')?.textContent === 'Your request is saved' &&
      !Array.from(document.querySelectorAll('main button')).some((button) => button.textContent.trim() === 'Start designing') &&
      !(${rerun}) && (${openedLog})`);
    if (rejected.timed_out || posts(tab).length !== 1 || posts(tab)[0].status !== 409) {
      throw new Error("The stale tab did not show the refusal, preserve the earlier log, and hold the saved start");
    }
    await captureBriefScreens(tab, input.capture_directory, "adoption-baseline-rerun-running-output");
    await setViewport(tab, 1440, 900);
    await dt.send("Input.dispatchKeyEvent", {
      type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27,
    }, tab.sessionId);
    if ((await until(tab, "!document.querySelector('[data-baseline-output] .dp')")).timed_out) {
      throw new Error("The previous baseline output did not close");
    }
    await captureBriefScreens(tab, input.capture_directory, "adoption-baseline-rerun-conflict");
  } finally {
    const release = await fetch(finishURL, { method: "POST" });
    if (!release.ok) throw new Error("Could not release the rerun verdict: " + release.status);
    await closeTab(dt, tab, home);
  }

  await setViewport(tab, 1440, 900);
  await reload(tab);
  const reopened = await until(tab, `location.href === ${JSON.stringify(savedAddress)} &&
    document.querySelector('.brief-original')?.textContent.includes('Adopt the worker package') &&
    document.querySelector('.brief-scope code')?.textContent === ${JSON.stringify(savedCommit)} &&
    !(${rerun}) && Boolean(${earlier}) && !document.querySelector('.adoption-baseline [role=alert]')`);
  if (reopened.timed_out) throw new Error("The saved request did not reopen with access to the earlier result");
  const { value: settled } = await until(tab, `(${readAdoption})
    .then((adoption) => adoption.baseline?.state === 'passed' && adoption)`);
  if (!settled || settled.baseline.commit !== original.commit ||
      settled.baseline.op_id === original.op_id || settled.previous_baseline?.op_id !== original.op_id) {
    throw new Error("The rerun did not save a fresh passing result on the same commit with the original evidence");
  }
  await captureBriefScreens(tab, input.capture_directory, "adoption-baseline-rerun-passed");
  await setViewport(tab, 1440, 900);
  await evaluate(tab, `(${earlier}).click(), true`);
  await showBaselineLog(tab, "TestOrdersBaseline", "example.com/orders/cmd/worker");
  if ((await until(tab, openedLog)).timed_out) throw new Error("Reopening did not recover the original failure log");
  await checkStartingTestSource(tab, input, {
    test: "TestOrdersBaseline", pkg: "example.com/orders/cmd/worker",
    path: "cmd/worker/main_test.go", expected: 't.Fatal("starting failure")',
    line: 4, mark: "reported_failure", capture: "adoption-baseline-rerun-earlier-source",
  });
  await dt.send("Input.dispatchKeyEvent", {
    type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27,
  }, tab.sessionId);
  await setViewport(tab, 1440, 900);
}

// checkRepositoryFindingInDiscover opens the committed file from a blocker
// and verifies that fixing the commit brings the unsent request back.
async function checkRepositoryFindingInDiscover(tab, input) {
  const pendingWords = "Keep this unsent request while I fix the repository.";
  const setWords = (words) => evaluate(tab, `(() => {
    const field = document.querySelector('textarea[name=brief]');
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value').set.call(field, ${JSON.stringify(words)});
    field.dispatchEvent(new Event('input', { bubbles: true }));
    return true;
  })()`);
  await setWords(pendingWords);
  const blocked = await fetch(input.origin + "/__test/workspace-file", { method: "POST" });
  if (!blocked.ok) throw new Error("could not commit the Go workspace fixture: " + await blocked.text());
  await reload(tab);
  const blocker = await until(tab, `document.querySelector('.adoption-blockers')?.textContent.includes('Your draft will be here') &&
    !document.querySelector('textarea[name=brief]')`);
  if (blocker.timed_out) throw new Error("Discover did not keep the unsent request while the repository was blocked");
  const preview = await evaluate(tab, "document.querySelector('.adoption-blockers .adoption-file-group button code')?.textContent");
  if (preview !== "go.work") throw new Error("the workspace finding did not retain its regular example: " + preview);
  await captureBriefScreens(tab, input.capture_directory, "adoption-workspace-file-blocker");

  const openPaths = `Array.from(document.querySelectorAll('.adoption-blockers button'))
    .find((button) => button.textContent.trim() === 'Review affected paths')`;
  const recheck = `Array.from(document.querySelectorAll('.adoption-blockers button'))
    .find((button) => button.textContent.trim() === 'Check again')`;
  const closePane = () => evaluate(tab, "document.querySelector('.dp-close')?.click(), true");
  const showPaths = () => evaluate(tab, `(${openPaths}).focus(), (${openPaths}).click(), true`);
  const unavailablePaths = `(() => {
    const pane = document.querySelector('.dp');
    const reason = 'Highbay can show text from regular files only.';
    return pane?.querySelector('h2').textContent === 'Go workspace files' &&
      [...pane.querySelectorAll('.file-review-list > p')].filter((note) => note.textContent === reason).length === 1 &&
      [...pane.querySelectorAll('[data-non-regular]')].every((path) => path.nextElementSibling?.textContent === 'Unavailable');
  })()`;
  await showPaths();
  const paths = await until(tab, `(() => {
    const list = document.querySelector('.dp .file-review-rows');
    return list?.children.length === 7 && list.querySelectorAll('button').length === 1 &&
      Array.from(list.querySelectorAll('[data-non-regular]')).some((path) => path.textContent === 'link-6/go.work');
  })()`);
  if (paths.timed_out) throw new Error("the finding pane did not include the regular file and six non-regular paths");
  if (!await evaluate(tab, unavailablePaths)) throw new Error("the mixed list did not name the unavailable paths and explain them once");
  await captureBriefScreens(tab, input.capture_directory, "adoption-workspace-file-expanded");

  await evaluate(tab, 'document.querySelector(\'input[aria-label="Find a path"]\').focus(), true');
  await tab.dt.send("Input.insertText", { text: "LINK-6" }, tab.sessionId);
  await evaluate(tab, "document.querySelector('.discover-file-search button').click(), true");
  const match = await until(tab, `document.querySelectorAll('.dp .file-review-row').length === 1 &&
    document.querySelector('.dp [data-non-regular]')?.textContent === 'link-6/go.work'`);
  if (match.timed_out) throw new Error("the finding search did not apply a case-insensitive path query");
  await evaluate(tab, 'document.querySelector(\'input[aria-label="Find a path"]\').select(), true');
  await tab.dt.send("Input.insertText", { text: "a path that does not exist" }, tab.sessionId);
  await evaluate(tab, "document.querySelector('.discover-file-search button').click(), true");
  const empty = await until(tab, `document.querySelector('.dp')?.textContent.includes('No paths match this search.')`);
  if (empty.timed_out) throw new Error("the finding did not explain an empty search");
  await captureBriefScreens(tab, input.capture_directory, "adoption-workspace-file-no-matches");
  await evaluate(tab, `Array.from(document.querySelectorAll('.dp button'))
    .find((button) => button.textContent.trim() === 'Clear search').click(), true`);

  const fileButton = "document.querySelector('.dp .file-review-rows button[data-file-key=\"go.work\"]')";
  const restoredList = await until(tab, `${fileButton} && document.querySelectorAll('.dp .file-review-row').length === 7`);
  if (restoredList.timed_out) throw new Error("clearing search did not restore the full first page");
  await evaluate(tab, `${fileButton}.focus(), ${fileButton}.click(), true`);
  const workspaceSource = "go 1.27\n\nuse .\n" +
    "// Workspace notes explain which local modules developers use and why this committed workspace is checked.\n".repeat(60);
  const opened = await until(tab, `(() => {
    const code = document.querySelector('.source-code[aria-label="go.work"]');
    const commit = document.querySelector('.adoption-blockers .adoption-meta span code')?.textContent;
    return code?.textContent === ${JSON.stringify(workspaceSource)} && commit !== undefined &&
      document.querySelector('.dp-body > .adoption-baseline-copy')?.textContent === 'Commit ' + commit;
  })()`);
  if (opened.timed_out) throw new Error("the finding did not open exact committed go.work beside the blocked request");
  await captureBriefScreens(tab, input.capture_directory, "adoption-committed-workspace-file");
  await checkFindingSourceResize(tab);
  await evaluate(tab, 'document.querySelector(\'.dp button[aria-label="Back to affected paths"]\').click(), true');
  const returned = await until(tab, `document.activeElement === ${fileButton} && !document.querySelector('.source-code')`);
  if (returned.timed_out) throw new Error("Back did not return to the selected finding row");
  await captureBriefScreens(tab, input.capture_directory, "adoption-workspace-file-returned");
  await tab.dt.send("Input.dispatchKeyEvent", {
    type: "keyDown", code: "Escape", key: "Escape", windowsVirtualKeyCode: 27,
  }, tab.sessionId);
  const closed = await until(tab, `document.activeElement === (${openPaths}) && !document.querySelector('.dp')`);
  if (closed.timed_out) throw new Error("closing the finding did not return focus to Discover");

  const checkedCommit = "document.querySelector('.adoption-blockers .adoption-meta span code')?.textContent";
  const checkedExample = "document.querySelector('.adoption-blockers .adoption-path-only code')?.textContent";
  const oldCommit = await evaluate(tab, checkedCommit);
  const fixed = await fetch(input.origin + "/__test/untrack-workspace-file", { method: "POST" });
  if (!fixed.ok) throw new Error("could not untrack the regular Go workspace file: " + await fixed.text());
  await evaluate(tab, `(${recheck}).click(), true`);
  const rechecked = await until(tab, `Boolean(${openPaths}) && (${checkedCommit}) !== ${JSON.stringify(oldCommit)} &&
    (${checkedExample}) === 'link-1/go.work'`);
  if (rechecked.timed_out) {
    const current = await evaluate(tab, `({ commit: ${checkedCommit}, example: ${checkedExample}, review: Boolean(${openPaths}) })`);
    throw new Error("the repository did not return the newly checked finding: " + JSON.stringify(current));
  }
  await showPaths();
  const onlyLinks = await until(tab, `(() => {
    const list = document.querySelector('.dp .file-review-rows');
    return list?.children.length === 6 && list.querySelectorAll('button').length === 0 &&
      list.textContent.includes('link-1/go.work') && !document.querySelector('textarea[name=brief]');
  })()`);
  if (onlyLinks.timed_out) throw new Error("non-regular paths did not stay visible after the regular file was untracked");
  if (!await evaluate(tab, unavailablePaths)) throw new Error("the unavailable-only list did not keep the names and shared reason");
  await captureBriefScreens(tab, input.capture_directory, "adoption-workspace-file-only-links");
  await closePane();
  const untracked = await fetch(input.origin + "/__test/untrack-workspace-file?only=links", { method: "POST" });
  if (!untracked.ok) throw new Error("could not untrack the workspace links: " + await untracked.text());
  // An automatic workspace read can remove Check again after the commit.
  await evaluate(tab, `(${recheck})?.click(), true`);
  const recoveredDraft = `!document.querySelector('.adoption-blockers') &&
    document.querySelector('textarea[name=brief]')?.value === ${JSON.stringify(pendingWords)}`;
  const recovered = await until(tab, recoveredDraft);
  if (recovered.timed_out) throw new Error("the fixed repository did not clear the blocker and restore the unsent request");

  const unreadable = await fetch(input.origin + "/__test/unreadable-source", { method: "POST" });
  if (!unreadable.ok) throw new Error("could not commit the unreadable Go sources: " + await unreadable.text());
  await reload(tab);
  const sourceFinding = await until(tab, `(() => {
    const section = document.querySelector('.adoption-blockers');
    return section?.textContent.includes('Fix the Go files Highbay could not read') &&
      section.textContent.includes('For a-broken.go, Highbay first reported') &&
      !section.textContent.includes('Commit the fix, then check again.') &&
      section.querySelector('.adoption-file-group code')?.textContent === 'a-broken.go';
  })()`);
  if (sourceFinding.timed_out) throw new Error("the unreadable-source blocker did not retain its regular file example");
  await captureBriefScreens(tab, input.capture_directory, "adoption-incomplete-scan");
  await setViewport(tab, 1440, 900);
  await showPaths();
  const unreadablePaths = await until(tab, `document.querySelectorAll('.dp .file-review-row').length === 2 &&
    document.querySelector('.dp [data-file-key="a-broken.go"]') &&
    document.querySelector('.dp [data-non-regular]')?.textContent === 'z-linked.go'`);
  if (unreadablePaths.timed_out) throw new Error("the unreadable-source list did not distinguish the symlink");
  await captureBriefScreens(tab, input.capture_directory, "adoption-unreadable-source-paths");
  await closePane();
  const removed = await fetch(input.origin + "/__test/unreadable-source?fixed=true", { method: "POST" });
  if (!removed.ok) throw new Error("could not remove the unreadable Go sources: " + await removed.text());
  const sourceRecovered = await until(tab, recoveredDraft);
  if (sourceRecovered.timed_out) throw new Error("Discover did not automatically clear the source blocker and restore the unsent request");
  await setWords("");
  await setViewport(tab, 1440, 900);
  await tab.dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "light" }] }, tab.sessionId);
}

// Keep the committed file's visible character when it reflows or Agents covers it.
async function checkFindingSourceResize(tab) {
  const code = `document.querySelector('.source-code[aria-label="go.work"]')`;
  const setup = `const source = ${code}; const pane = source.closest('.dp-body');`;
  await setViewport(tab, 824, 844);
  if ((await until(tab, `(${code})?.closest('.dp').dataset.place === 'side'`)).timed_out) {
    throw new Error("The committed workspace source did not open beside Discover.");
  }
  const positioned = await evaluate(tab, `(() => {
    ${setup}
    const line = document.createRange();
    line.selectNodeContents(source.querySelector('[data-line="30"]'));
    const [first, ...fragments] = line.getClientRects();
    const continued = fragments.find((fragment) => fragment.width > 1 && fragment.top > first.top + 1);
    if (continued === undefined) return false;
    pane.scrollTop += continued.top - pane.getBoundingClientRect().top;
    return new Promise(resolve => requestAnimationFrame(() => resolve(true)));
  })()`);
  if (!positioned) throw new Error("The committed source fixture did not wrap the reader's starting line.");
  const readPlace = `(() => {
    ${setup}
    const frame = pane.getBoundingClientRect();
    const caret = document.caretPositionFromPoint(frame.left + pane.clientWidth / 2, frame.top + 5);
    if (!(caret?.offsetNode instanceof Text) || !source.contains(caret.offsetNode) || !caret.offsetNode.length) return false;
    const line = document.createRange();
    const offset = Math.min(caret.offset, caret.offsetNode.length - 1);
    line.setStart(caret.offsetNode, offset);
    line.setEnd(caret.offsetNode, offset + 1);
    window.__findingSourcePlace = { line, inset: line.getBoundingClientRect().top - frame.top };
    return caret.offsetNode.parentElement?.closest('[data-line]')?.dataset.line;
  })()`;
  const saved = await until(tab, `${readPlace} === '30'`);
  if (saved.timed_out) throw new Error("The committed file did not have visible scrolled source text.");
  async function checkPlace(place, action) {
    const retained = await until(tab, `(() => {
      ${setup}
      const { line, inset } = window.__findingSourcePlace;
      return pane.closest('.dp').dataset.place === ${JSON.stringify(place)} &&
        pane.checkVisibility({ visibilityProperty: true }) && source.contains(line.startContainer) &&
        Math.abs(line.getBoundingClientRect().top - pane.getBoundingClientRect().top - inset) <= 1;
    })()`);
    if (retained.timed_out) {
      const position = await evaluate(tab, `(() => {
        ${setup}
        const { line, inset } = window.__findingSourcePlace;
        return { character: line.toString(), startingInset: inset, scrollTop: pane.scrollTop,
          inset: line.getBoundingClientRect().top - pane.getBoundingClientRect().top };
      })()`);
      throw new Error(`The committed file lost its visible source ${action}: ${JSON.stringify(position)}.`);
    }
  }
  async function checkRoundTrip() {
    for (const [width, place] of [[823, "sheet"], [824, "side"]]) {
      await setViewport(tab, width, 844);
      await checkPlace(place, `going to the ${place}`);
    }
  }
  try {
    await checkRoundTrip();
    await setViewport(tab, 1440, 844);
    await checkPlace("side", "before opening Agents");
    await evaluate(tab, `(() => {
      ${setup}
      const saved = window.__findingSourcePlace;
      saved.parkObserver = new ResizeObserver(([entry]) => {
        if (entry.contentRect.width !== 0) return;
        saved.parked = true;
        saved.parkObserver.disconnect();
      });
      saved.parkObserver.observe(pane);
      return true;
    })()`);
    await activateLogControl(tab, "document.getElementById('highbay-agents-toggle')");
    const parked = await until(tab, `window.__findingSourcePlace.parked &&
      document.querySelector('#highbay-agents[data-state=open]')?.checkVisibility({ visibilityProperty: true })`);
    if (parked.timed_out) {
      throw new Error("Opening Agents did not cover the wide checked file with the dock.");
    }
    await setViewport(tab, 823, 844);
    await checkPlace("sheet", "when it returned as a sheet after Agents covered it");
    await pressInAgents(tab, "document.querySelector('#highbay-dock-close')", "Collapse");
    await setViewport(tab, 824, 844);
    await checkPlace("side", "returning to the side after closing Agents");
    const scroll = await evaluate(tab, `(() => {
      ${setup}
      const frame = pane.getBoundingClientRect();
      return { x: frame.left + pane.clientWidth / 2, y: frame.top + pane.clientHeight / 2, top: pane.scrollTop };
    })()`);
    await tab.dt.send("Input.dispatchMouseEvent", {
      type: "mouseWheel", x: scroll.x, y: scroll.y, deltaX: 0, deltaY: 150,
    }, tab.sessionId);
    const moved = await until(tab, `Math.abs((${code}).closest('.dp-body').scrollTop - ${scroll.top + 150}) <= 1`);
    const newLine = await evaluate(tab, readPlace);
    if (moved.timed_out || typeof newLine !== "string" || newLine === "30") {
      throw new Error("Scrolling did not establish a new reading position in the committed file.");
    }
    await checkRoundTrip();
  } finally {
    await evaluate(tab, "window.__findingSourcePlace.parkObserver?.disconnect(), delete window.__findingSourcePlace, true");
  }
}

// checkAgentsEscapeKeepsRepairFile reads the same checked source while Agents
// shares the desktop side slot or sits beneath the laptop's reader. Escape in
// Agents must leave the saved file mounted at the same scroll position.
async function checkAgentsEscapeKeepsRepairFile(tab) {
  const dock = "#highbay-agents[data-state=open]:not([hidden])";
  for (const [width, sharesSide] of [[1440, true], [1280, false]]) {
    await setViewport(tab, width, 900);
    if (await evaluate(tab, `document.querySelector(${JSON.stringify(dock)}) !== null`)) {
      await evaluate(tab, "document.querySelector('#highbay-dock-close').click(), true");
    }
    const ready = await until(tab, "document.querySelector('#highbay-agents-toggle')?.checkVisibility()");
    if (ready.timed_out) throw new Error(`The Agents opener did not return at ${width}px.`);
    const scrollTop = await evaluate(tab, `(() => {
      const reader = document.querySelector('.dp');
      const body = reader.querySelector('.dp-body');
      body.scrollTop = 900;
      window.__checkedFileWhileAgentsOpen = { reader, body, top: body.scrollTop, source: reader.querySelector('pre') };
      const toggle = document.querySelector('#highbay-agents-toggle');
      toggle.focus();
      toggle.click();
      return window.__checkedFileWhileAgentsOpen.top;
    })()`);
    if (scrollTop <= 0) throw new Error("The checked file did not have enough source to scroll.");
    const offered = await until(tab, `(() => {
      const reader = window.__checkedFileWhileAgentsOpen.reader;
      const dock = document.querySelector(${JSON.stringify(dock)});
      return dock !== null && reader.isConnected &&
        reader.checkVisibility({ visibilityProperty: true }) === ${!sharesSide};
    })()`);
    if (offered.timed_out) throw new Error(`Agents did not open beside the checked file at ${width}px.`);
    await evaluate(tab, "document.querySelector('#highbay-dock-close').focus(), true");
    await tab.dt.send("Input.dispatchKeyEvent", {
      type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27,
    }, tab.sessionId);
    await tab.dt.send("Input.dispatchKeyEvent", {
      type: "keyUp", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27,
    }, tab.sessionId);
    const returned = await until(tab, `(() => {
      const saved = window.__checkedFileWhileAgentsOpen;
      const target = ${sharesSide ? "saved.reader.querySelector('h2')" : "document.querySelector('#highbay-agents-toggle')"};
      return document.querySelector('#highbay-agents[data-state=open]') === null &&
        saved.reader === document.querySelector('.dp') && saved.source === saved.reader.querySelector('pre') &&
        saved.reader.checkVisibility({ visibilityProperty: true }) &&
        Math.abs(saved.body.scrollTop - saved.top) < 1 && document.activeElement === target;
    })()`);
    if (returned.timed_out) throw new Error(`Escape from Agents lost the checked file or its return focus at ${width}px.`);
    await evaluate(tab, "delete window.__checkedFileWhileAgentsOpen, true");
  }
  // The caller resumes reading and closing this file after the dock check.
  await evaluate(tab, "document.querySelector('.dp h2').focus({ preventScroll: true }), true");
}

// The phone terminal covers a nested evidence reader without discarding it.
async function checkPhoneTerminalOverSavedSource(tab, captureDirectory) {
  const capture = async (name) => {
    if (!captureDirectory) return;
    fs.mkdirSync(captureDirectory, { recursive: true });
    for (const theme of ["dark", "light"]) {
      await tab.dt.send("Emulation.setEmulatedMedia", {
        features: [{ name: "prefers-color-scheme", value: theme }],
      }, tab.sessionId);
      await captureScreenshot(tab, path.join(captureDirectory, `${name}-${theme}.png`));
    }
  };
  const reader = `document.querySelector('[data-baseline-output] .dp')`;
  const source = `(${reader})?.querySelector('pre.source-code')`;
  const results = `Array.from(document.querySelectorAll('.repair-card button'))
    .find((button) => button.textContent.trim() === 'View test results')`;
  await setViewport(tab, 1280, 820);
  await activateLogControl(tab, results);
  await showBaselineLog(tab, "TestTotal", "example.com/orders/internal/calc");
  const fullFile = `(${reader})?.querySelector('button[aria-label^="Show full checked file"]')`;
  if ((await until(tab, `Boolean(${fullFile})`)).timed_out) {
    throw new Error("The starting test did not show the checked source excerpt.");
  }
  await activateLogControl(tab, fullFile);
  const scrolled = await until(tab, `(() => {
    const source = ${source};
    if (!source?.textContent.includes('{60, 7, 67},') || source.scrollHeight <= source.clientHeight) return false;
    const row = Array.from(source.querySelectorAll('[data-line]')).find((line) =>
      line.textContent.includes('Compare the same saved inputs'));
    source.scrollIntoView({ block: 'end', behavior: 'instant' });
    source.scrollTop += row.getBoundingClientRect().top - source.getBoundingClientRect().top;
    return source.scrollTop > 0;
  })()`);
  if (scrolled.timed_out) throw new Error("The checked file did not open at a readable scroll position.");
  const noted = await until(tab, `(() => {
    const source = ${source};
    const viewport = source.getBoundingClientRect();
    const caret = document.caretPositionFromPoint(viewport.left + source.clientWidth / 2, viewport.top + 5);
    if (!(caret?.offsetNode instanceof Text) || !source.contains(caret.offsetNode) || !caret.offsetNode.length) return false;
    const offset = Math.min(caret.offset, caret.offsetNode.length - 1);
    const line = document.createRange();
    line.setStart(caret.offsetNode, offset);
    line.setEnd(caret.offsetNode, offset + 1);
    const bounds = line.getBoundingClientRect();
    window.__coveredStartingFile = { reader: ${reader}, source, text: source.textContent, line, inset: bounds.top - viewport.top };
    return bounds.bottom > viewport.top && bounds.top < viewport.bottom;
  })()`);
  if (noted.timed_out) throw new Error("The checked file did not expose an exact reading position.");

  const agents = `document.querySelector('#highbay-agents-toggle')`;
  if ((await until(tab, `Boolean((${agents})?.checkVisibility())`)).timed_out) {
    throw new Error("The Agents control did not appear beside the checked source.");
  }
  await activateLogControl(tab, agents);
  const terminalAction = `Array.from(document.querySelectorAll('#highbay-agents [data-activity-role] button'))
    .find((button) => button.textContent.trim() === 'Open terminal' &&
      button.closest('[data-activity-role]').textContent.includes('Test repair'))`;
  await pressInAgents(tab, terminalAction, "Open terminal");
  const liveTerminal = `document.querySelector('#highbay-agents[data-terminal][data-state="open"] .xterm-helper-textarea')`;
  const state = `(() => {
    const saved = window.__coveredStartingFile;
    const current = ${source};
    const line = saved.line.getBoundingClientRect();
    const box = current?.getBoundingClientRect();
    const body = current?.closest('.dp-body').getBoundingClientRect();
    const visibleCharacter = box && body && line.top >= Math.max(box.top, body.top) - 2 &&
      line.bottom <= Math.min(box.bottom, body.bottom) + 1;
    return { sameReader: saved.reader === (${reader}), sameSource: saved.source === current,
      sameText: saved.text === current?.textContent, sameCharacter: current?.contains(saved.line.startContainer),
      startingInset: saved.inset, inset: line.top - box?.top, visibleCharacter, top: current?.scrollTop, width: current?.clientWidth,
      focus: document.activeElement?.id || document.activeElement?.tagName,
      visibility: current && getComputedStyle(current).visibility };
  })()`;
  const sourceVisible = `(${reader})?.checkVisibility({ visibilityProperty: true }) === true`;
  if ((await until(tab, `Boolean(${liveTerminal}) && ${sourceVisible}`)).timed_out) {
    const observed = await evaluate(tab, `(() => {
      const dock = document.getElementById('highbay-agents');
      const pane = ${reader};
      const input = ${liveTerminal};
      const focus = document.activeElement;
      const focusArea = focus === null ? 'none' : focus === input ? 'terminal input' :
        dock?.contains(focus) ? 'Agents' : pane?.contains(focus) ? 'checked source' : 'elsewhere';
      return { width: innerWidth, height: innerHeight, dockState: dock?.dataset.state ?? 'absent',
        dockTab: dock?.dataset.tab ?? null, terminalSelected: dock?.hasAttribute('data-terminal') === true,
        terminalMounted: Boolean(dock?.querySelector('.workspace-terminal')), terminalInput: Boolean(input),
        sourcePresent: Boolean(pane), sourceVisible: ${sourceVisible}, focus: focusArea };
    })()`);
    throw new Error("The desktop repair terminal and checked source did not appear together: " + JSON.stringify(observed));
  }
  const besideTerminal = await evaluate(tab, state);

  await setViewport(tab, 390, 844, true);
  if ((await until(tab, `Boolean(${liveTerminal}) && document.querySelector('#highbay-agents').offsetHeight >= innerHeight * 0.95`)).timed_out) {
    throw new Error("The open terminal did not fill the phone viewport.");
  }
  await capture("repair-terminal-cover-390x844");
  if (await evaluate(tab, `(${reader})?.checkVisibility({ visibilityProperty: true })`)) {
    throw new Error("The full-screen phone terminal left the nested checked source visible.");
  }
  const behindTerminal = await evaluate(tab, state);
  await checkExpandedTerminalKeyboard(tab, { key: "Escape", code: "Escape", windowsVirtualKeyCode: 27, modifiers: 10 },
    () => capture("repair-terminal-quick-message-390x844"));

  await activateLogControl(tab, `document.querySelector('#highbay-terminal-back')`);
  const visibleAgentFocus = `(() => {
    const focused = document.activeElement;
    if (!focused?.closest('#highbay-agents') || !focused.checkVisibility({ visibilityProperty: true })) return false;
    const bounds = focused.getBoundingClientRect();
    return focused.contains(document.elementFromPoint(bounds.left + bounds.width / 2, bounds.top + bounds.height / 2));
  })()`;
  if ((await until(tab, `!(${liveTerminal}) && ${visibleAgentFocus}`)).timed_out) {
    throw new Error("All agents did not return focus to a visible Activity control.");
  }
  const afterTerminal = await evaluate(tab, state);
  const returnControl = `document.querySelector('#highbay-agents .ui-dock-return[title="TestTotal"]')`;
  const readerWaiting = `(() => {
    const control = ${returnControl};
    const bounds = control?.getBoundingClientRect();
    return (${reader})?.checkVisibility({ visibilityProperty: true }) === false &&
      bounds && control.contains(document.elementFromPoint(bounds.left + bounds.width / 2, bounds.top + bounds.height / 2));
  })()`;
  const atReadingPlace = `(() => {
    const current = ${state};
    return current.sameReader && current.sameSource && current.sameText && current.sameCharacter && current.visibleCharacter &&
      current.visibility === 'visible' && Math.abs(current.inset - current.startingInset) <= 1;
  })()`;
  const readerFocused = `document.activeElement === (${reader})?.querySelector('h2')`;
  for (const height of [844, 520]) {
    await setViewport(tab, 390, height, true);
    if ((await until(tab, `${readerWaiting} && ${visibleAgentFocus}`)).timed_out) {
      throw new Error(`Activity or its way back to the file was obscured at 390×${height}.`);
    }
    if (captureDirectory && (await until(tab, `document.querySelector('#highbay-agents').getAnimations({ subtree: true })
      .every((animation) => !Number.isFinite(animation.effect?.getComputedTiming().endTime) ||
        (!animation.pending && animation.playState !== 'running'))`)).timed_out) {
      throw new Error("Activity did not settle for the phone capture.");
    }
    await capture(`repair-terminal-all-agents-390x${height}`);
  }

  // The parked reader cannot receive keyboard focus from the visible Activity panel.
  for (const modifiers of [0, 8]) {
    await evaluate(tab, `(${returnControl}).focus(), true`);
    for (let step = 0; step < 18; step++) {
      const key = { key: "Tab", code: "Tab", windowsVirtualKeyCode: 9, modifiers };
      await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", ...key }, tab.sessionId);
      await tab.dt.send("Input.dispatchKeyEvent", { type: "keyUp", ...key }, tab.sessionId);
      if (await evaluate(tab, `Boolean(document.activeElement?.closest('[data-baseline-output] .dp'))`)) {
        throw new Error("Keyboard focus moved from Activity to the parked reader.");
      }
    }
  }

  await setViewport(tab, 390, 844, true);
  await activateLogControl(tab, returnControl);
  if ((await until(tab, `${atReadingPlace} && ${readerFocused}`)).timed_out) {
    throw new Error("Back to TestTotal did not restore the checked file and focus: " + JSON.stringify(await evaluate(tab, state)));
  }
  await capture("repair-terminal-return-390x844");

  await setViewport(tab, 1280, 820);
  if ((await until(tab, `${atReadingPlace} && ${readerFocused}`)).timed_out) {
    const afterResize = await evaluate(tab, state);
    throw new Error("Returning from the phone terminal lost the checked source or its reading position: " +
      JSON.stringify({ besideTerminal, behindTerminal, afterTerminal, afterResize }));
  }
  // Open Agents next to the desktop reader, then close it at phone width.
  const collapse = `document.querySelector('#highbay-dock-close')`;
  await pressInAgents(tab, collapse, "Collapse");
  if ((await until(tab, `document.activeElement === (${agents}) && ${atReadingPlace} &&
    !document.querySelector('#highbay-agents[data-state="closing"]')`)).timed_out) {
    throw new Error("The desktop dock did not return focus to Agents.");
  }
  await capture("repair-terminal-return-1280x820");
  await activateLogControl(tab, agents);
  await setViewport(tab, 390, 844, true);
  if ((await until(tab, `${readerWaiting} && ${visibleAgentFocus}`)).timed_out) {
    throw new Error("The open phone Activity panel did not keep its focused surface.");
  }
  await pressInAgents(tab, collapse, "Collapse");
  if ((await until(tab, `${atReadingPlace} && ${readerFocused} && !document.querySelector('#highbay-agents[data-state="closing"]')`)).timed_out) {
    throw new Error("Closing phone Agents did not restore the checked file and focus: " + JSON.stringify(await evaluate(tab, state)));
  }
  await capture("repair-activity-closed-return-390x844");
  await setViewport(tab, 1280, 820);
  await evaluate(tab, "delete window.__coveredStartingFile, true");
  await activateLogControl(tab, `(${reader}).querySelector('.dp-close')`);
  await setViewport(tab, 1440, 900);
}

// runTestRepairScenario drives Discover from a failed baseline through starting
// an isolated repair, inspecting dual test outputs and the candidate diff sheet,
// checking deliberate confirmation, and fast-forwarding the approved fix.
async function runTestRepairScenario(dt, input, facts) {
  const tab = await openTab(dt);
  await setViewport(tab, 1440, 900);
  await navigate(tab, input.origin + "/views#link=" + input.link);

  const requestGoal = `Array.from(document.querySelectorAll('.discover-goals button')).find((button) =>
    button.querySelector('strong')?.textContent.trim() === 'Request a change')`;
  const ready = await until(tab, `Boolean(${requestGoal} &&
      Array.from(document.querySelectorAll('.adoption-actions button')).some((b) => b.textContent.trim() === 'Run tests now'))`);
  if (ready.timed_out) {
    throw new Error("Discover did not show Test this commit: " + await evaluate(tab, "document.querySelector('main')?.innerText"));
  }

  await evaluate(tab,
    `Array.from(document.querySelectorAll('.adoption-actions button')).find((b) => /^(Test this commit|Run tests now)$/.test(b.textContent.trim()))?.click(), true`);
  const startOffered = await until(tab,
    `Boolean(document.querySelector('.adoption-baseline')?.textContent.includes('Tests failed') &&
      Array.from(document.querySelectorAll('.adoption-actions button')).some((b) => b.textContent.trim() === 'Prepare a fix'))`);
  if (startOffered.timed_out) {
    throw new Error("Failed baseline did not offer Prepare a fix: " +
      await evaluate(tab, "document.querySelector('.adoption-card')?.innerText"));
  }
  const startingRow = `Boolean(document.querySelector('[data-baseline-output] button[aria-label="View TestTotal in example.com/orders/internal/calc"]'))`;
  const startingSource = `document.querySelector('[data-baseline-output] .baseline-source-file')?.textContent.includes('t.Fatal("wrong")')`;
  if (input.capture_directory) {
    const baselineResults = `Array.from(document.querySelectorAll('.adoption-actions button'))
      .find(button => button.textContent.trim() === 'View test results')`;
    await activateLogControl(tab, baselineResults);
    await captureBaselineReaderAt601(tab, input.capture_directory, "starting-list-work", startingRow);
    await showBaselineLog(tab, "TestTotal", "example.com/orders/internal/calc");
    await captureBaselineReaderAt601(tab, input.capture_directory, "starting-reader-work", startingSource);
    await activateLogControl(tab, `document.querySelector('[data-baseline-output] .dp-close')`);
    if ((await until(tab, `document.activeElement === (${baselineResults})`)).timed_out) {
      throw new Error("Closing the starting result did not restore its Work control");
    }
  }
  await evaluate(tab, `(${requestGoal}).click()`);
  const planRequest = `Array.from(document.querySelectorAll('main [data-brief-form] button')).find((button) =>
    button.textContent.trim() === 'Plan change')`;
  if ((await until(tab, `Boolean(${planRequest})`)).timed_out) {
    throw new Error("A failing baseline did not offer Plan change");
  }

  await evaluate(tab,
    `Array.from(document.querySelectorAll('.adoption-actions button')).find((b) => b.textContent.trim() === 'Prepare a fix')?.click(), true`);
  const fixing = `document.querySelector('main h1')?.textContent === 'Highbay is fixing the failing tests' &&
    Boolean(document.querySelector('.repair-card[data-state=working]'))`;
  const workingShown = await until(tab, fixing);
  if (workingShown.timed_out) {
    throw new Error("Repair did not reach Fixing tests state: " +
      await evaluate(tab, "document.querySelector('main')?.innerText"));
  }
  await checkRepairActivity(tab, input.capture_directory);
  await checkPhoneTerminalOverSavedSource(tab, input.capture_directory);
  const strategiesVisible = await evaluate(tab,
    "Boolean(document.querySelector('main [data-brief-form] .discover-migration-timing input[type=checkbox]'))");
  if (!strategiesVisible) throw new Error("Saving during repair hid the request's strategy choice");
  await captureBriefScreens(tab, input.capture_directory, "repair-underway-draft");
  await setViewport(tab, 1440, 900);

  // Save a request while repair owns the failing baseline. Reopen the same
  // request, discard that attempt, then start another repair from its saved page.
  const words = "Show the exact total for each order before checkout. Preserve each order's tax rounding.";
  const savedWords = `(() => {
    const request = document.querySelector('[aria-label="Submitted request"]');
    return request?.textContent.includes(${JSON.stringify(words)}) && request.textContent.includes('rounding-notes.txt');
  })()`;
  await evaluate(tab, `(() => {
    const form = document.querySelector('main [data-brief-form]');
    const field = form.querySelector('textarea[name="brief"]');
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value').set.call(field, ${JSON.stringify(words)});
    field.dispatchEvent(new Event('input', { bubbles: true }));
    const file = form.querySelector('input[type="file"]');
    const transfer = new DataTransfer();
    transfer.items.add(new File(['Keep the existing tax rounding.'], 'rounding-notes.txt', { type: 'text/plain' }));
    file.files = transfer.files;
    file.dispatchEvent(new Event('change', { bubbles: true }));
  })()`);
  if ((await until(tab, `(${planRequest})?.disabled === false`)).timed_out) throw new Error("Repair did not enable Plan change");
  await evaluate(tab, `(${planRequest}).click()`);
  const saved = `(${fixing}) && (${savedWords}) && !document.querySelector('main [data-brief-form]')`;
  if ((await until(tab, `(${saved}) && document.activeElement?.id === 'highbay-saved-request'`)).timed_out) {
    throw new Error("Saving during repair did not focus the read-only request: " +
      await evaluate(tab, "document.querySelector('main')?.innerText"));
  }
  const savedAddress = await evaluate(tab, "location.href");
  await reload(tab);
  if ((await until(tab, saved)).timed_out) throw new Error("Reloading lost the saved request or its repair");
  await captureBriefScreens(tab, input.capture_directory, "repair-underway-saved");
  await setViewport(tab, 1440, 900);

  const editStarted = performance.now();
  const retained = await postRepairFixture(input, "edit-retained-repair");
  const editSeconds = (performance.now() - editStarted) / 1000;
  await evaluate(tab, `Array.from(document.querySelectorAll('.repair-card button'))
    .find((button) => button.textContent.trim() === 'Discard repair')?.click()`);
  const discarded = `document.querySelector('main h1')?.textContent === 'Existing tests failed' &&
    document.querySelector('[aria-label="Earlier repair"]')?.textContent.includes('Test repair discarded') &&
    (${savedWords})`;
  if ((await until(tab, discarded)).timed_out) {
    throw new Error("Discard did not return to the saved request: " + await evaluate(tab, "document.querySelector('main')?.innerText"));
  }
  await captureBriefScreens(tab, input.capture_directory, "repair-discarded-saved");
  await setViewport(tab, 1440, 900);
  const retentionStarted = performance.now();
  await checkRetainedRepairInBrowser(tab, input, { retained, savedAddress, fixing, saved });
  const retentionSeconds = editSeconds + (performance.now() - retentionStarted) / 1000;

  // Trigger the real isolated worker credential to edit, commit, and call check_test_repair.
  const workerResp = await fetch(input.origin + "/__test/worker-submit-repair", { method: "POST" });
  if (!workerResp.ok) throw new Error("worker submit failed: " + workerResp.status + " " + await workerResp.text());
  const { candidate_commit: candidateCommit } = await workerResp.json();

  // The fixture holds the test verdict until Chromium opens the saved patch.
  // While the fix's tests run, the card states the check's current step.
  const duringCheck = await until(tab, `(() => {
    const card = document.querySelector('.repair-card');
    const buttons = Array.from(card?.querySelectorAll('button') ?? []);
    return /^(Copying the committed module|Downloading Go modules|Running tests)/
      .test(card?.querySelector('.adoption-baseline-copy')?.textContent ?? '') &&
      buttons.some((button) => button.textContent.trim() === 'Review files' && !button.disabled) &&
      !buttons.some((button) => button.textContent.trim() === 'Approve and merge fix');
  })()`);
  if (duringCheck.timed_out) throw new Error("The saved patch was not offered during the running repair check: " +
    await evaluate(tab, "document.querySelector('.repair-card')?.innerText"));
  await openRepairFiles(tab);
  const fullDiff = reviewFilesAction("View full diff");
  await evaluate(tab, `(() => {
    document.activeElement?.blur();
    (${fullDiff}).click();
  })()`);
  const earlyDiff = await until(tab,
    `Boolean(document.querySelector('#workspace-repair-diff[open]')?.textContent.includes('internal/calc/calc.go'))`);
  if (earlyDiff.timed_out) throw new Error("The running repair's saved patch did not open");
  await captureRepairDiff(tab, input.capture_directory, "repair-diff-during-check");
  await setViewport(tab, 1440, 900);
  await tab.dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "light" }] }, tab.sessionId);
  await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27 }, tab.sessionId);
  if ((await until(tab, `!document.querySelector('#workspace-repair-diff[open]') &&
    document.activeElement === (${fullDiff})`)).timed_out) {
    throw new Error("Escape did not return to View full diff after opening with focus on the page body.");
  }
  const finderSearch = `document.querySelector('.dp input[type=search]')`;
  await evaluate(tab, `(${finderSearch}).focus()`);
  await tab.dt.send("Input.insertText", { text: "examples/" }, tab.sessionId);
  if ((await until(tab, `document.querySelector('.dp .file-review-pager [role=status]')?.textContent ===
    'Matching files 1–8 of 10'`)).timed_out) {
    throw new Error("The running check did not keep its file finder open after the full diff.");
  }
  const release = await fetch(input.origin + "/__test/finish-repair-check", { method: "POST" });
  if (!release.ok) throw new Error("finishing the repair check failed: " + release.status);

  const reviewShown = await until(tab, `(() => {
    const card = document.querySelector('.repair-card');
    if (!card) return false;
    const text = card.textContent || "";
    return text.includes('Ready to review') &&
      text.includes('Tests in the fix') &&
      text.includes('Original tests against the fix') &&
      text.includes('Changed tests and fixtures') &&
      text.includes('Module dependencies changed') &&
      text.includes('Changed production files') &&
      /Used the original tests from commit [a-f0-9]+[.]/.test(text) &&
      card.querySelector('[aria-label="Packages that could not build"] li') !== null &&
      card.querySelector('[aria-label="Packages with failing tests"] li') !== null &&
      !text.includes('test package(s)') &&
      text.includes('TestOriginalContract');
  })()`);
  if (reviewShown.timed_out) {
    throw new Error("Repair did not reach Ready to review with separate proof sections: " +
      await evaluate(tab, "document.querySelector('main')?.innerText"));
  }
  if (!await evaluate(tab, `document.activeElement === (${finderSearch}) &&
    (${finderSearch})?.value === 'examples/'`)) {
    throw new Error("Completing the same check reset the file finder query or focus.");
  }
  await closeRepairFiles(tab);
  const targetBranch = await evaluate(tab, "document.querySelector('.repair-card .adoption-meta span:first-child code').textContent");
  const repairFinished = await until(tab,
    `!document.querySelector('#highbay-agents-toggle')?.textContent.includes('Starting')`);
  if (repairFinished.timed_out) throw new Error("The repair terminal still shows Starting after submitting its checked result.");
  await checkRepairFileFinder(tab, input.capture_directory);

  // Reopening an unindexed check goes directly to the same saved log.
  const fixOutput = `Array.from(document.querySelectorAll('.repair-card button'))
    .find(button => button.textContent.trim() === 'View fix test output')`;
  await activateLogControl(tab, fixOutput);
  const directCheckLog = `document.querySelector('[data-baseline-output] h2')?.textContent === 'Test output for the fix' &&
    document.querySelector('[data-baseline-output] pre')?.textContent.includes('example.com/orders/internal/calc')`;
  const candOutput = await until(tab, directCheckLog);
  if (candOutput.timed_out) {
    throw new Error("Fix test output pane did not open: " +
      await evaluate(tab, "document.querySelector('[data-baseline-output] .dp')?.innerText"));
  }
  await activateLogControl(tab, fixOutput);
  if ((await until(tab, `${directCheckLog} && document.activeElement === document.querySelector('[data-baseline-output] h2')`)).timed_out) {
    throw new Error("Reopening a direct check did not restore its saved output and heading focus");
  }
  // The finder replaces the open output. Back from a file restores its row.
  await openRepairFiles(tab);
  const changedFile = '.dp button[data-file-key="internal/calc/calc.go"]';
  const openChangedFile = `(() => {
    const row = document.querySelector(${JSON.stringify(changedFile)});
    if (!row) throw new Error('The repair did not offer its changed production file.');
    row.focus();
    row.click();
  })()`;
  await evaluate(tab, openChangedFile);
  const fileOpened = await until(tab, `(() => {
    const pane = document.querySelector('.dp');
    const code = pane?.querySelector('pre.source-code code');
    return document.querySelectorAll('.dp').length === 1 &&
      !document.querySelector('[data-baseline-output] .dp') &&
      pane?.querySelector('h2')?.textContent === 'internal/calc/calc.go' &&
      document.activeElement === pane.querySelector('h2') &&
      code?.querySelector('[data-mark="removed"]')?.textContent.includes('-func Total(a, b int) int { return a - b }') &&
      code?.querySelector('[data-mark="added"]')?.textContent.includes('+func Total(a, b int) int { return a + b }') &&
      !code?.textContent.includes('func Zero()') &&
      !code?.textContent.includes('calc_test.go') &&
      !code?.textContent.includes('snapshot.bin');
  })()`);
  if (fileOpened.timed_out) {
    throw new Error("Repair detail did not replace output with the selected patch: " +
      await evaluate(tab, "document.querySelector('.dp')?.innerText"));
  }
  await captureBriefScreens(tab, input.capture_directory, "repair-file-comparison");
  await setViewport(tab, 1440, 900);
  await tab.dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "light" }] }, tab.sessionId);
  const closeFile = `document.activeElement?.matches(${JSON.stringify(changedFile)})`;
  const openComplete = `Array.from(document.querySelectorAll('.dp .dp-body button'))
    .find((button) => button.textContent.trim() === 'Open complete file')`;
  const fullSource = `Array.from(document.querySelectorAll('.dp pre.source-code [data-line]'))
    .some((line) => line.textContent.includes('func Zero() int')) &&
    document.querySelectorAll('.dp').length === 1 && document.querySelector('.dp')?.textContent.includes('Checked repair')`;
  await evaluate(tab, `(${openComplete}).click()`);
  if ((await until(tab, fullSource)).timed_out) throw new Error("The complete checked version omitted text outside the changed hunk.");
  await checkAgentsEscapeKeepsRepairFile(tab);
  await captureBriefScreens(tab, input.capture_directory, "repair-complete-checked-file");
  await setViewport(tab, 1440, 900);
  await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27 }, tab.sessionId);
  const rowFocused = await until(tab, closeFile);
  if (rowFocused.timed_out) throw new Error("Escape did not return focus to the selected file.");

  await setViewport(tab, 390, 844, true);
  await evaluate(tab, openChangedFile);
  const phonePane = await until(tab, `document.querySelector('.dp pre.source-code')?.textContent.includes('+func Total')`);
  if (phonePane.timed_out) throw new Error("The selected file did not reopen on a phone.");
  await evaluate(tab, `(${openComplete}).click()`);
  if ((await until(tab, fullSource)).timed_out) throw new Error("The complete checked file did not reopen on a phone.");
  await evaluate(tab, `document.querySelector('.dp button[aria-label="Back to file changes"]').click()`);
  const reopenedFile = await until(tab, `document.activeElement === (${openComplete}) &&
    document.querySelector('.dp pre.source-code')?.textContent.includes('+func Total')`);
  if (reopenedFile.timed_out) throw new Error("Back did not return to the same diff and its complete-file control.");
  await evaluate(tab, `document.querySelector('.dp button[aria-label="Back to files"]').click()`);
  const phoneRowFocused = await until(tab, closeFile);
  if (phoneRowFocused.timed_out) throw new Error("Back did not return focus to the selected file on a phone.");
  await setViewport(tab, 1440, 900);

  // A file without text keeps its path visible and opens the same saved diff.
  const binaryFile = '.dp button[data-file-key="internal/calc/snapshot.bin"]';
  await evaluate(tab, `(() => {
    const opener = document.querySelector(${JSON.stringify(binaryFile)});
    opener.focus();
    opener.click();
  })()`);
  const omittedFile = await until(tab,
    `document.querySelector('.dp h2')?.textContent === 'internal/calc/snapshot.bin' &&
      document.querySelector('.dp')?.textContent.includes('This version has no readable text.') &&
      !(${reviewFilesAction("Open complete file")})`);
  if (omittedFile.timed_out) throw new Error("The binary repair file did not explain why its text was unavailable.");
  await captureBriefScreens(tab, input.capture_directory, "repair-file-without-text");
  await setViewport(tab, 1440, 900);
  await tab.dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "light" }] }, tab.sessionId);
  await evaluate(tab, `(() => {
    const opener = Array.from(document.querySelectorAll('.dp button')).find((button) => button.textContent === 'Open saved diff');
    opener.focus();
    opener.click();
  })()`);
  const fileFallback = await until(tab, `document.querySelector('.dp h2')?.textContent === 'internal/calc/snapshot.bin' &&
    document.querySelector('#workspace-repair-diff[open]')?.textContent.includes('internal/calc/snapshot.bin')`);
  if (fileFallback.timed_out) throw new Error("Opening the saved diff from the binary file did not open the same repair patch.");
  await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27 }, tab.sessionId);
  const fallbackClosed = await until(tab, `!document.querySelector('#workspace-repair-diff[open]') &&
    document.activeElement?.closest('.dp') && document.activeElement.textContent === 'Open saved diff'`);
  if (fallbackClosed.timed_out) throw new Error("Escape did not return from the saved diff to the binary file.");
  await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27 }, tab.sessionId);
  const binaryRowFocused = await until(tab, `document.activeElement?.matches(${JSON.stringify(binaryFile)})`);
  if (binaryRowFocused.timed_out) throw new Error("Closing the binary file did not restore focus to its row.");
  await closeRepairFiles(tab);

  // Inspect original test output sheet.
  await evaluate(tab,
    `Array.from(document.querySelectorAll('.repair-card button')).find((b) => b.textContent.trim() === 'View original test output')?.click(), true`);
  const origOutput = await until(tab,
    `Boolean(document.querySelector('[data-baseline-output] .dp')?.textContent.includes('Original test output') &&
      document.querySelector('[data-baseline-output] .dp')?.textContent.includes('TestOriginalContract'))`);
  if (origOutput.timed_out) {
    throw new Error("Original test output pane did not open: " +
      await evaluate(tab, "document.querySelector('[data-baseline-output] .dp')?.innerText"));
  }
  await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27 }, tab.sessionId);
  await until(tab, `!document.querySelector('[data-baseline-output] .dp')`);

  // After reload, the repair opens the baseline saved before both repair checks.
  await reload(tab);
  const startingOutput = `Array.from(document.querySelectorAll('.repair-card button'))
    .find((b) => b.textContent.trim() === 'View starting test results')`;
  if ((await until(tab, `Boolean(${startingOutput})`)).timed_out) {
    throw new Error("The reopened repair lost its starting check");
  }
  await evaluate(tab, `(${startingOutput}).click(), true`);
  if (input.capture_directory) await captureBaselineReaderAt601(tab, input.capture_directory, "starting-list-request", startingRow);
  await showBaselineLog(tab, "TestTotal", "example.com/orders/internal/calc");
  if ((await until(tab, `Boolean(document.querySelector('[data-baseline-output] .check-output-text')?.textContent.includes('FAIL: TestTotal'))`)).timed_out) {
    const detail = await evaluate(tab, `document.querySelector('[data-baseline-output]')?.innerText.slice(0, 400)`);
    throw new Error("The repair did not reopen its starting check and saved log: " + detail);
  }
  await checkNamedTestFind(tab);
  if (input.capture_directory) await captureBaselineReaderAt601(tab, input.capture_directory, "starting-reader-request", startingSource);
  await checkStartingTestSource(tab, input, {
    test: "TestTotal", pkg: "example.com/orders/internal/calc",
    path: "internal/calc/calc_test.go", expected: 't.Fatal("wrong")',
    line: 3, mark: "both", capture: "repair-starting-test-source", fullSourceEnd: "{60, 7, 67},",
  });
  await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27 }, tab.sessionId);
  await until(tab, `!document.querySelector('[data-baseline-output] .dp')`);

  // Inspect real unified diff sheet and capture light/dark screenshots across viewports.
  await openRepairFiles(tab);
  await activateLogControl(tab, reviewFilesAction("View full diff"));
  const diffOpened = await until(tab,
    `Boolean(document.querySelector('#workspace-repair-diff[open]')?.textContent.includes('internal/calc/calc.go') &&
      document.querySelector('#workspace-repair-diff[open]')?.textContent.includes('internal/calc/calc_test.go'))`);
  if (diffOpened.timed_out) {
    throw new Error("Repair diff sheet did not show unified diff: " +
      await evaluate(tab, "document.querySelector('#workspace-repair-diff')?.innerText"));
  }
  await captureRepairDiff(tab, input.capture_directory, "repair-diff-sheet");
  await setViewport(tab, 1440, 900);
  await tab.dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "light" }] }, tab.sessionId);
  await checkSavedPatchFiles(tab, input.capture_directory);
  const firstPatch = await evaluate(tab, `document.querySelector('#workspace-repair-diff .saved-patch')?.textContent`);
  await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27 }, tab.sessionId);
  await until(tab, `!document.querySelector('#workspace-repair-diff[open]')`);
  await checkRestoredRepairDiff(tab, input, candidateCommit, firstPatch);

  // Capture review card light/dark screenshots across desktop, tablet, and phone.
  await captureBriefScreens(tab, input.capture_directory, "repair-review");
  await setViewport(tab, 1440, 900);
  await tab.dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "light" }] }, tab.sessionId);

  // Measure responsive widths on the full review screen before approving.
  const responsive = [];
  for (const width of [1440, 1280, 960, 390]) {
    await setViewport(tab, width, 844, width < 1080);
    const measured = await evaluate(tab, `({
      width: ${width},
      document_scroll_width: document.documentElement.scrollWidth,
      viewport_width: document.documentElement.clientWidth
    })`);
    responsive.push(measured);
  }
  await setViewport(tab, 1440, 900);

  // Verify deliberate confirmation gates Approve and merge fix.
  const disabledBeforeConfirm = await evaluate(tab,
    `Boolean(Array.from(document.querySelectorAll('.repair-card button')).find((b) => b.textContent.trim() === 'Approve and merge fix')?.disabled)`);
  await evaluate(tab, `document.querySelector('.repair-confirm input[type="checkbox"]')?.click(), true`);
  const enabledAfterConfirm = await until(tab,
    `Boolean(Array.from(document.querySelectorAll('.repair-card button')).find((b) => b.textContent.trim() === 'Approve and merge fix')?.disabled === false)`);
  const approveGated = disabledBeforeConfirm && !enabledAfterConfirm.timed_out;

  // Approve and merge the fix; verify Discover settles and shows Passed baseline.
  await evaluate(tab,
    `Array.from(document.querySelectorAll('.repair-card button')).find((b) => b.textContent.trim() === 'Approve and merge fix')?.click(), true`);
  const approvedAndPassed = await until(tab,
    `Boolean(!document.querySelector('.repair-card') &&
      document.querySelector('.adoption-baseline')?.textContent.includes('Passed') &&
      document.querySelector('.adoption-card')?.textContent.includes('${candidateCommit.slice(0, 7)}'))`);
  if (approvedAndPassed.timed_out) {
    throw new Error("Approving repair did not settle and show Passed baseline: " +
      await evaluate(tab, "document.querySelector('main')?.innerText"));
  }
  await reload(tab);
  const merged = `location.href === ${JSON.stringify(savedAddress)} && (${savedWords}) &&
    document.querySelector('main h1')?.textContent === 'Ready to start design' &&
    document.querySelector('main .brief-delivery')?.textContent.includes('Fix merged') &&
    document.querySelector('main .brief-delivery code')?.textContent === ${JSON.stringify(targetBranch)} &&
    Boolean(document.querySelector('main [data-kind=original][data-state=build_failed]')) &&
    Array.from(document.querySelectorAll('main button')).some((button) => button.textContent.trim() === 'Start designing')`;
  if ((await until(tab, merged)).timed_out) {
    throw new Error("Merging did not reopen the saved request with the original test result: " +
      await evaluate(tab, "document.querySelector('main')?.innerText"));
  }
  await setViewport(tab, 320, 844, true);
  if (!(await evaluate(tab, "document.documentElement.scrollWidth <= document.documentElement.clientWidth"))) {
    throw new Error("The merged repair outcome overflows a small phone with a long branch name");
  }
  await captureBriefScreens(tab, input.capture_directory, "repair-merged-with-divergence");
  await setViewport(tab, 1440, 900);
  await evaluate(tab, `Array.from(document.querySelectorAll('main [data-kind=original] button'))
    .find((button) => button.textContent.trim() === 'View original test output')?.click()`);
  if ((await until(tab, `document.querySelector('[data-baseline-output] .dp')?.textContent.includes('TestOriginalContract')`)).timed_out) {
    throw new Error("The merged request could not reopen the saved original test output");
  }
  await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27 }, tab.sessionId);
  await until(tab, `!document.querySelector('[data-baseline-output] .dp')`);
  await evaluate(tab, `Array.from(document.querySelectorAll('main .brief-delivery button'))
    .find((button) => button.textContent.trim() === 'Start designing')?.click()`);
  const started = `location.href === ${JSON.stringify(savedAddress)} && (${savedWords}) &&
    document.querySelector('main h1')?.textContent === 'Your request' &&
    document.querySelector('[aria-label="Submitted request"] .brief-scope code')?.textContent === ${JSON.stringify(candidateCommit.slice(0, 7))}`;
  if ((await until(tab, started)).timed_out) {
    throw new Error("Start designing did not resume the saved request on the repaired commit: " +
      await evaluate(tab, "document.querySelector('main')?.innerText"));
  }
  await reload(tab);
  if ((await until(tab, started)).timed_out) throw new Error("Reloading lost the request started on the repaired commit");

  const violations = await evaluate(tab, `window.__highbayViolations.slice()`);
  facts.test_repair = {
    start_offered: !startOffered.timed_out,
    working_shown: !workingShown.timed_out,
    review_shown: !reviewShown.timed_out,
    candidate_output_opened: !candOutput.timed_out,
    original_output_opened: !origOutput.timed_out,
    diff_opened: !diffOpened.timed_out,
    approve_gated: approveGated,
    approved_and_passed: !approvedAndPassed.timed_out,
    candidate_commit: candidateCommit,
    retention_seconds: retentionSeconds,
    kept_repair_folder: retained.folder,
    kept_repair_branch: retained.branch,
    violations,
    responsive,
  };
  await dt.send("Target.closeTarget", { targetId: tab.targetId });
}

// postRepairFixture prepares a Git directory or restarts the real test server.
// Discard and Reopen go through the browser controls.
async function postRepairFixture(input, action) {
  const reply = await fetch(input.origin + "/__test/" + action, { method: "POST" });
  if (!reply.ok) throw new Error(`${action} failed: ${reply.status} ${await reply.text()}`);
  return reply.status === 204 ? undefined : reply.json();
}

// checkRetainedRepairInBrowser reopens the original folder, discards a
// substituted folder, and verifies the list and the new attempt after restart.
async function checkRetainedRepairInBrowser(tab, input, { retained, savedAddress, fixing, saved }) {
  const row = (folder) => `Array.from(document.querySelectorAll('.discarded-repair')).find((row) =>
    Array.from(row.querySelectorAll('dd code')).some((code) => code.textContent === ${JSON.stringify(folder)}))`;
  const button = (scope, label) => `Array.from((${scope})?.querySelectorAll('button') ?? [])
    .find((button) => button.textContent.trim() === ${JSON.stringify(label)})`;
  const must = async (condition, message) => {
    if ((await until(tab, condition)).timed_out) {
      throw new Error(message + ": " + await evaluate(tab, "document.querySelector('main')?.innerText"));
    }
  };
  const press = async (control, message) => {
    await must(`(${control})?.disabled === false`, message);
    await evaluate(tab, `(${control}).click()`);
  };
  const openWork = async () => {
    const link = `Array.from(document.querySelectorAll('.repair-discard-notice a'))
      .find((link) => link.textContent.trim() === 'Discarded repairs')`;
    await must(`Boolean(${link})`, "Discard did not link to its saved copy");
    await evaluate(tab, `(${link}).click()`);
    await must(`document.activeElement?.textContent === 'Discarded repairs'`, "Work did not focus the discarded list");
  };
  const rowShows = (copy) => `(${row(copy.folder)})?.textContent.includes(${JSON.stringify(copy.branch)})`;
  const dialog = `document.querySelector('#discarded-repair-removal[open]')`;
  const captureDirectory = input.trash_capture_directory || input.capture_directory;
  const captureRemoval = (name, match) => captureBriefScreens(tab, captureDirectory, name, async () => {
    await evaluate(tab, `(${match})?.scrollIntoView({ block: 'center' })`);
    if (match === dialog) {
      await waitForDialogAnimation(tab, "#discarded-repair-removal[open]");
    } else {
      await evaluate(tab, "new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))");
    }
  }, [[1280, 820, "desktop"], [390, 844, "phone"]]);

  await openWork();
  await must(rowShows(retained), "Work omitted the retained folder or branch");
  const trash = button(row(retained.folder), "Move to Trash");
  await must(`Boolean(${trash})`, "Work offered no Trash action for the verified copy");
  await captureRemoval("discarded-repair-row", row(retained.folder));
  await press(trash, "The verified copy could not open its Trash confirmation");
  await must(`(${dialog})?.textContent.includes('Move copy to Trash?') &&
    document.activeElement === (${button(dialog, "Cancel")})`, "Trash confirmation did not focus Cancel");
  await captureRemoval("discarded-repair-trash-dialog", dialog);
  await setViewport(tab, 390, 350, true);
  const dialogBody = `(${dialog})?.querySelector('.highbay-modal-body')`;
  await evaluate(tab, `(() => { const body = ${dialogBody}; body.scrollTop = body.scrollHeight; })()`);
  await must(`(${dialogBody})?.scrollTop > 0`, "The short dialog did not scroll before the refusal test");
  await press(button(dialog, "Move to Trash"), "The Trash confirmation had no available action");
  await must(`(${dialogBody})?.scrollTop === 0 &&
    (${dialogBody})?.querySelector('.discarded-repair-removal-details')?.firstElementChild?.textContent.includes(
      'Highbay couldn’t move this folder to Trash (this volume has no available Trash). Nothing was changed.')`,
    "A refused move did not return the dialog to the reason above its details");
  await captureRemoval("discarded-repair-trash-refusal", dialog);
  await press(button(dialog, "Cancel"), "The Trash refusal could not be dismissed");
  await must(`!(${dialog}) && (${rowShows(retained)})`, "A refused Trash move removed the row");
  await setViewport(tab, 1440, 900);
  await press(button(row(retained.folder), "Reopen repair"), "The original copy could not reopen");
  await must(`(${fixing}) && Boolean(document.activeElement?.closest('.repair-card'))`, "Reopen did not focus the restored repair");
  await postRepairFixture(input, "replace-retained-repair");
  await press(button("document.querySelector('.repair-card')", "Discard repair"), "The reopened repair could not be discarded again");
  await openWork();
  const blocked = `(${rowShows(retained)}) && (${row(retained.folder)})?.textContent.includes('could not verify the original working copy') &&
    !(${button(row(retained.folder), "Reopen repair")})`;
  await must(blocked, "Work did not explain why the replacement cannot reopen");

  await navigate(tab, savedAddress);
  await press(button("document.querySelector('.adoption-actions')", "Prepare a fix"), "The discarded replacement still held the active slot");
  await must(saved, "A different repair did not start on the saved request");
  const active = await postRepairFixture(input, "active-repair");
  if (active.folder === retained.folder || active.branch === retained.branch) throw new Error("Start reused the discarded attempt");
  await navigate(tab, input.origin + "/views");
  const sameList = `document.querySelectorAll('.discarded-repair').length === 1 && (${blocked})`;
  await must(sameList, "Work changed the discarded list after the new repair started");

  await postRepairFixture(input, "restart-retained-repair");
  const link = await fetch(input.origin + "/__test/link", { method: "POST" });
  if (!link.ok) throw new Error(`Could not mint the restarted project's browser link: ${link.status}`);
  const requestStart = tab.requests.length;
  await evaluate(tab, `location.hash = ${JSON.stringify("link=" + await link.text())}`);
  const requestPath = (request) => new URL(request.url).pathname;
  const replayed = (request) => tab.requests.indexOf(request) >= requestStart &&
    (requestPath(request) === "/project/browser-session" && request.method === "POST" ||
      requestPath(request) === "/workspace/overview");
  if (!await settle(tab, replayed, 2) || !tab.requests.slice(requestStart).some((request) =>
    requestPath(request) === "/workspace/overview" && request.status === 200)) {
    throw new Error("The browser did not read the discarded copies from the restarted server");
  }
  await must(sameList, "Restart changed the discarded list");
  await navigate(tab, savedAddress);
  await must(saved, "Restart lost the new repair or saved request");
  const resumed = await postRepairFixture(input, "active-repair");
  if (resumed.folder !== active.folder || resumed.branch !== active.branch) throw new Error("Restart changed the active repair");

  await navigate(tab, input.origin + "/views");
  await must(sameList, "Work did not show the retained row after returning");
  await press(button(row(retained.folder), "Remove from list"), "Work did not offer list removal for the replacement copy");
  await must(`(${dialog})?.textContent.includes('Remove from Discarded repairs?') &&
    (${dialog})?.textContent.includes(${JSON.stringify(retained.folder)}) &&
    document.activeElement === (${button(dialog, "Cancel")})`, "List removal did not identify the folder and focus Cancel");
  await captureRemoval("discarded-repair-remove-dialog", dialog);
  await press(button(dialog, "Remove from list"), "The list removal confirmation had no available action");
  await must(`!(${row(retained.folder)}) && !(${dialog}) &&
    document.querySelector('[aria-label="Discarded repairs"]')?.textContent.includes('Removed entry from Discarded repairs.')`,
  "Removing the last entry did not keep a visible confirmation");
  if (captureDirectory) await setViewport(tab, 1440, 900);
  await navigate(tab, savedAddress);
  await must(saved, "Removing the discarded entry changed the saved request or active repair");
}

// captureRepairDiff waits for the sheet's finite transitions at each viewport.
async function captureRepairDiff(tab, directory, name) {
  await captureBriefScreens(tab, directory, name, () => waitForDialogAnimation(tab, "#workspace-repair-diff[open]"));
}

// waitForDialogAnimation lets the dialog and its contents finish opening
// before a capture at the current viewport and color scheme.
async function waitForDialogAnimation(tab, selector) {
  await evaluate(tab, "new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))");
  const settled = await until(tab, `(() => {
    const dialog = document.querySelector(${JSON.stringify(selector)});
    if (!dialog || getComputedStyle(dialog).opacity !== "1" || getComputedStyle(dialog, "::backdrop").opacity !== "1") return false;
    return dialog.getAnimations({ subtree: true }).every(animation =>
      !(animation.timeline instanceof DocumentTimeline) ||
      !Number.isFinite(animation.effect?.getComputedTiming().endTime) ||
      (!animation.pending && animation.playState !== 'running'));
  })()`);
  if (settled.timed_out) throw new Error(`The dialog ${selector} did not finish opening.`);
}

// checkRestoredRepairDiff restores the checked patch through the real server.
// After its reply is interrupted, dismissing and returning to the same repair
// reads the original patch without asking the server to restore it again.
async function checkRestoredRepairDiff(tab, input, candidateCommit, firstPatch) {
  const missing = await fetch(input.origin + "/__test/remove-saved-repair-diff", { method: "POST" });
  if (!missing.ok) throw new Error("Could not remove the settled fixture patch: " + await missing.text());
  const saved = await missing.json();
  if (saved.candidate_commit !== candidateCommit || !firstPatch) throw new Error("The removed patch was not the reviewed candidate");
  const first = tab.requests.length;
  const card = `document.querySelector(${JSON.stringify(`[data-checked-review="repair-${saved.repair_id}"]`)})`;
  const sheet = `document.querySelector('#workspace-repair-diff[open]')`;
  const action = (root, label) => `Array.from((${root})?.querySelectorAll('button[data-checked-diff-action]') ?? [])
    .find(button => button.textContent.trim() === ${JSON.stringify(label)} && !button.disabled && button.getClientRects().length > 0)`;
  const wait = async (condition, message) => {
    if ((await until(tab, condition)).timed_out) throw new Error(message);
  };
  const activate = async (control) => {
    await wait(`Boolean(${control})`, "The checked diff action was not available: " + control);
    await evaluate(tab, `(${control}).focus()`);
    await pressEnter(tab);
  };
  const close = `document.querySelector('#workspace-repair-diff-close')`;
  const closeTo = async (control, method = "Escape") => {
    if (method === "Close") {
      await activate(close);
    } else {
      await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27 }, tab.sessionId);
    }
    if ((await until(tab, `!(${sheet}) && document.activeElement === (${control})`)).timed_out) {
      throw new Error(method + " did not leave focus on the expected control. Focus: " +
        await evaluate(tab, "document.activeElement?.outerHTML.slice(0, 400)"));
    }
  };
  const patch = `(${sheet})?.querySelector('.saved-patch')?.textContent === ${JSON.stringify(firstPatch)}`;
  const read = action(card, "Check restored diff");
  const view = action(card, "Review files");
  const full = reviewFilesAction("View full diff");
  await reload(tab);
  await wait(`(${card})?.textContent.includes('The saved diff is unavailable.') &&
    !Array.from((${card})?.querySelectorAll('button') ?? []).some((button) => button.textContent.trim() === 'Approve and merge fix')`,
    "The missing diff did not block approval");
  await captureBriefScreens(tab, input.capture_directory, "repair-saved-diff-missing");
  await activate(action(card, "Restore diff"));
  await wait(`Boolean(${action(sheet, "Check restored diff")}) && !(${action(card, "Check restored diff")})`,
    "The interrupted restore did not leave recovery only in the open sheet");
  await captureRepairDiff(tab, input.capture_directory, "repair-saved-diff-unconfirmed");

  const sheetRead = action(sheet, "Check restored diff");
  const heading = `(${sheet})?.querySelector('h2')`;
  await evaluate(tab, `(() => {
    const fetchDiff = window.fetch;
    const probe = { fetchDiff, sheet: ${sheet} };
    window.__restoredDiffRead = probe;
    window.fetch = (route, options) => {
      const request = new URL(route, location.origin);
      if (request.pathname === ${JSON.stringify(`/workspace/adoption/repairs/${saved.repair_id}/diff`)}) {
        return new Promise(resolve => {
          probe.fail = () => resolve(new Response('{}', { status: 502 }));
        });
      }
      return fetchDiff(route, options);
    };
    return true;
  })()`);
  try {
    await activate(sheetRead);
    await wait(`typeof window.__restoredDiffRead.fail === 'function' &&
      (${sheet})?.textContent.includes('Loading the changes…')`, "The in-sheet read did not start");
    assert.ok(await evaluate(tab, `document.activeElement === (${heading}) &&
      window.__restoredDiffRead.sheet === (${sheet})`), "Reading the saved diff lost focus in the open sheet");
    await evaluate(tab, `(${close}).focus(), true`);
    assert.ok(await evaluate(tab, `document.activeElement === (${close})`));
    await evaluate(tab, "window.__restoredDiffRead.fail(), true");
    await wait(`Boolean(${reviewFilesAction("Try again", "#workspace-repair-diff[open]")}) &&
      (${sheet})?.querySelector('[role="alert"]')?.textContent === "Highbay couldn’t load the saved diff." &&
      (${sheet})?.querySelector('.technical-details pre[hidden]')?.textContent === "HTTP 502"`,
      "The in-sheet read failure did not offer retry with the technical status available separately");
    assert.ok(await evaluate(tab, `document.activeElement === (${close})`), "The failed read moved the reader's focus");
    await activate(reviewFilesAction("Technical details", "#workspace-repair-diff[open]"));
    await wait(`(${sheet})?.querySelector('.technical-details pre:not([hidden])')?.textContent === "HTTP 502"`,
      "Technical details did not disclose the exact HTTP status");
    await activate(reviewFilesAction("Technical details", "#workspace-repair-diff[open]"));
  } finally {
    await evaluate(tab, `(() => {
      const probe = window.__restoredDiffRead;
      probe.fail?.();
      window.fetch = probe.fetchDiff;
      delete window.__restoredDiffRead;
      return true;
    })()`);
  }

  await closeTo(read);
  await activate(read);
  await wait(patch, "Reading the restored patch changed the checked comparison");
  await closeTo(view);
  await openRepairFiles(tab);
  const search = `document.querySelector(".dp input[type=search]")`;
  const finderScroll = `document.querySelector(".dp .dp-body")`;
  const reviewScroll = `(() => {
    for (let parent = (${view}).parentElement; parent !== null; parent = parent.parentElement) {
      if (/auto|scroll/.test(getComputedStyle(parent).overflowY) && parent.scrollHeight > parent.clientHeight) return parent;
    }
    return document.scrollingElement;
  })()`;
  const position = (control) => evaluate(tab, `(() => {
    const element = (${control});
    const box = element.getBoundingClientRect();
    const clip = { left: 0, top: 0, right: innerWidth, bottom: innerHeight };
    const scroll = [scrollX, scrollY];
    for (let parent = element.parentElement; parent !== null; parent = parent.parentElement) {
      if (parent === document.scrollingElement) continue;
      const style = getComputedStyle(parent);
      const bounds = parent.getBoundingClientRect();
      if (/auto|scroll|hidden|clip/.test(style.overflowY)) {
        clip.top = Math.max(clip.top, bounds.top + parent.clientTop);
        clip.bottom = Math.min(clip.bottom, bounds.top + parent.clientTop + parent.clientHeight);
      }
      if (/auto|scroll|hidden|clip/.test(style.overflowX)) {
        clip.left = Math.max(clip.left, bounds.left + parent.clientLeft);
        clip.right = Math.min(clip.right, bounds.left + parent.clientLeft + parent.clientWidth);
      }
      scroll.push(parent.scrollLeft, parent.scrollTop);
    }
    const visible = box.width > 0 && box.height > 0 && box.left >= clip.left && box.top >= clip.top &&
      box.right <= clip.right && box.bottom <= clip.bottom;
    return { visible, scroll, box: box.toJSON(), clip };
  })()`);
  const openFromSearch = async () => {
    // Simulate a pointer activation that leaves focus on another control.
    await evaluate(tab, `(() => {
      (${search}).focus();
      (${full}).click();
    })()`);
    await wait(patch, "Reopening did not read the same first page");
  };
  const openWithKeyboard = async () => {
    await activate(full);
    await wait(patch, "Reopening with Enter did not read the same first page");
  };
  await openWithKeyboard();
  await captureRepairDiff(tab, input.capture_directory, "repair-saved-diff-reopened");
  await setViewport(tab, 1440, 900);
  const visibleBefore = await position(full);
  assert.ok(visibleBefore.visible, "The Finder opener should start in view");
  await closeTo(full, "Close");
  const visibleAfter = await position(full);
  assert.ok(visibleAfter.visible, "Close should leave the visible opener in view");
  assert.deepEqual(visibleAfter.scroll, visibleBefore.scroll, "Close does not scroll to an opener already in view");

  await setViewport(tab, 1440, 640);
  const reviewTop = await evaluate(tab, `(${reviewScroll}).scrollTop`);
  await evaluate(tab, `(${reviewScroll}).scrollTop = (${reviewScroll}).scrollHeight`);
  assert.equal((await position(view)).visible, false, "The repair action should start outside the viewport");
  await openFromSearch();
  await evaluate(tab, `(${full}).style.display = "none"`);
  let fallbackAfter;
  try {
    await closeTo(view);
    fallbackAfter = await position(view);
  } finally {
    await evaluate(tab, `(${full}).style.removeProperty("display")`);
    await evaluate(tab, `(${reviewScroll}).scrollTop = ${reviewTop}`);
    await setViewport(tab, 1440, 900);
  }

  await openWithKeyboard();
  await setViewport(tab, 1440, 460);
  await evaluate(tab, `(${finderScroll}).scrollTop = (${finderScroll}).scrollHeight`);
  const finderBeforeEscape = await evaluate(tab, `(${finderScroll}).scrollTop`);
  const offscreenOpener = await position(full);
  assert.equal(offscreenOpener.visible, false, "The resized Finder should clip its connected opener");
  await closeTo(full);
  const connectedAfter = await position(full);
  const finderAfterEscape = await evaluate(tab, `(${finderScroll}).scrollTop`);
  assert.ok(finderAfterEscape < finderBeforeEscape, "Escape should scroll the Finder to its focused opener");
  assert.deepEqual(connectedAfter.scroll.slice(0, 2), offscreenOpener.scroll.slice(0, 2),
    "Revealing an opener inside the Finder should leave the page in place");
  await setViewport(tab, 1440, 900);

  await openFromSearch();
  // Let a later focus action run when native close returns to the old search.
  const fileRow = `document.querySelector(".dp button[data-file-key]")`;
  await evaluate(tab, `(${search}).addEventListener("focus", () => (${fileRow}).focus(), { once: true })`);
  await closeTo(fileRow);
  await closeRepairFiles(tab);
  assert.ok(fallbackAfter.visible && connectedAfter.visible,
    "Escape should reveal the repair fallback and the connected opener: " +
    JSON.stringify({ fallback: fallbackAfter, beforeEscape: offscreenOpener, afterEscape: connectedAfter }));

  const requests = tab.requests.slice(first);
  const path = (request) => new URL(request.url).pathname;
  const restores = requests.filter((request) => request.method === "POST" && path(request) === "/workspace/adoption/review-diff/recover");
  const reads = requests.filter((request) => request.method === "GET" && path(request).endsWith(`/repairs/${saved.repair_id}/diff`));
  if (restores.length !== 1 || reads.length !== 5 || reads.some(({ url }) => new URL(url).search !== "")) {
    throw new Error(`The repair should restore once and read page one on each open. Observed ${restores.length} restores and ${reads.length} reads.`);
  }
  const { postData } = await tab.dt.send("Network.getRequestPostData", { requestId: restores[0].id }, tab.sessionId);
  assert.deepEqual(JSON.parse(postData), {
    review: { type: "repair", value: saved.repair_id }, candidate_commit: candidateCommit, check_op_id: saved.check_op_id,
  });
  for (const request of reads) {
    const { body, base64Encoded } = await tab.dt.send("Network.getResponseBody", { requestId: request.id }, tab.sessionId);
    const result = JSON.parse(base64Encoded ? Buffer.from(body, "base64").toString("utf8") : body);
    assert.equal(result.candidate_commit, candidateCommit);
    assert.equal(result.check_op_id, saved.check_op_id);
  }
}

function reviewFilesAction(label, root = ".dp") {
  return `Array.from(document.querySelectorAll(${JSON.stringify(root + " button")}))
    .find(button => button.textContent.trim() === ${JSON.stringify(label)} && !button.disabled)`;
}

async function openRepairFiles(tab) {
  const opener = reviewFilesAction("Review files", ".repair-card");
  if ((await until(tab, `Boolean(${opener})`)).timed_out) throw new Error("Review files was missing from the repair card.");
  await activateLogControl(tab, opener);
  if ((await until(tab, "Boolean(document.querySelector('.dp input[type=search]'))")).timed_out) {
    throw new Error("Review files did not open the finder.");
  }
}

async function closeRepairFiles(tab) {
  await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27 }, tab.sessionId);
  if ((await until(tab, `!document.querySelector('.dp') &&
    document.activeElement === (${reviewFilesAction("Review files", ".repair-card")})`)).timed_out) {
    throw new Error("Closing the finder did not restore focus to Review files.");
  }
}

// checkRepairFileFinder opens the seventeenth path and a filtered duplicate
// basename by keyboard, then checks the exact comparison and return position.
async function checkRepairFileFinder(tab, captureDirectory) {
  const firstRequest = tab.requests.length;
  const reviewAddress = await evaluate(tab, "location.href");
  const filter = `document.querySelector('.dp input[type=search]')`;
  const range = `document.querySelector('.dp .file-review-pager [role=status]')`;
  const status = `(${range})?.textContent`;
  const row = (path) => `document.querySelector(${JSON.stringify(`.dp button[data-file-key="${path}"]`)})`;
  const wait = async (condition, message) => {
    if ((await until(tab, condition)).timed_out) throw new Error(message);
  };
  const activate = async (control) => {
    await wait(`Boolean(${control})`, "The file finder control was missing: " + control);
    await evaluate(tab, `(${control}).focus()`);
    await pressEnter(tab);
  };
  const compare = (path, text) => `document.querySelector('.dp h2')?.textContent === ${JSON.stringify(path)} &&
    document.querySelector('.dp pre.source-code')?.textContent.includes(${JSON.stringify(text)})`;
  const next = reviewFilesAction("Next files");

  await openRepairFiles(tab);
  await wait(`${status} === 'Files 1–8 of 18'`, "The finder did not show the first eight paths.");
  await activate(next);
  await wait(`${status} === 'Files 9–16 of 18'`, "The finder did not show the second page.");
  await activate(next);
  const seventeenth = row("orders/price.go");
  await wait(`${status} === 'Files 17–18 of 18' && Boolean(${seventeenth}) &&
    document.querySelector('.dp .file-review-rows button[data-file-key]') === (${seventeenth})`,
    "The seventeenth file was missing.");
  assert.ok(await evaluate(tab, `document.activeElement === (${range})`),
    "The last page did not move focus from the unavailable Next button to its visible range.");
  await captureBriefScreens(tab, captureDirectory, "repair-file-finder-page-three");
  await setViewport(tab, 390, 844, true);
  const backToFiles = `document.querySelector('.dp button[aria-label="Back to files"]')`;
  const fileHeading = `document.querySelector('.dp h2')`;
  await evaluate(tab, `(() => {
    const fetchFile = window.fetch;
    const retry = { fetchFile, failed: false };
    window.__repairComparisonRetry = retry;
    window.fetch = async (route, options) => {
      const url = new URL(route, location.origin);
      if (url.pathname.endsWith('/file') && url.searchParams.get('path') === 'orders/price.go') {
        if (!retry.failed) {
          retry.failed = true;
          return new Response('{}', { status: 502 });
        }
        await new Promise(resolve => { retry.release = resolve; });
      }
      return fetchFile(route, options);
    };
    return true;
  })()`);
  try {
    await activate(seventeenth);
    await activate(reviewFilesAction("Try again"));
    await wait("typeof window.__repairComparisonRetry.release === 'function'", "The file retry did not start.");
    await wait(`document.activeElement === (${backToFiles})`, "Retry lost focus when it removed the focused button.");
    await evaluate(tab, `(${fileHeading}).focus(), true`);
    assert.ok(await evaluate(tab, `document.activeElement === (${fileHeading})`));
    await evaluate(tab, "window.__repairComparisonRetry.release(), true");
    await wait(compare("orders/price.go", "The orders package inside the orders module."), "File 17 opened a different comparison.");
    assert.ok(await evaluate(tab, `document.activeElement === (${fileHeading})`), "Completing the retry moved the reader's focus.");
  } finally {
    await evaluate(tab, `(() => {
      const retry = window.__repairComparisonRetry;
      retry.release?.();
      window.fetch = retry.fetchFile;
      delete window.__repairComparisonRetry;
      return true;
    })()`);
  }
  await activate(backToFiles);
  await wait(`document.activeElement === (${seventeenth}) && ${status} === 'Files 17–18 of 18'`,
    "Back on the phone lost the seventeenth row or its page.");
  await captureBriefScreens(tab, captureDirectory, "repair-file-finder-back");
  await setViewport(tab, 1440, 900);
  await tab.dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "light" }] }, tab.sessionId);
  await evaluate(tab, `(${filter}).focus()`);
  await tab.dt.send("Input.insertText", { text: "examples/" }, tab.sessionId);
  await wait(`${status} === 'Matching files 1–8 of 10'`, "The query did not narrow the files with repeated basenames.");
  await activate(next);
  const selected = "internal/calc/testdata/examples/09/case.json";
  await wait(`${status} === 'Matching files 9–10 of 10' && Boolean(${row(selected)})`, "The second query page lost a path.");
  await activate(row(selected));
  await wait(compare(selected, '+{"expected":9}'), "The repeated basename opened a different comparison.");
  await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27 }, tab.sessionId);
  await wait(`document.activeElement === (${row(selected)}) && (${filter})?.value === 'examples/' &&
    ${status} === 'Matching files 9–10 of 10'`, "Closing the comparison lost the exact row, query, or page.");
  await closeRepairFiles(tab);
  assert.equal(await evaluate(tab, "location.href"), reviewAddress);
  if (tab.requests.slice(firstRequest).some(({ url }) => /\/repairs\/[^/]+\/diff$/.test(new URL(url).pathname))) {
    throw new Error("Finding and comparing a file fetched the full saved diff.");
  }
}

// checkSavedPatchFiles opens files from the open repair diff sheet. The
// module sits in the repository's orders folder: Git's orders/orders/price.go
// is the module's orders/price.go, beside the module's root price.go, and the
// fix deletes internal/calc/legacy.go, which opens at the starting commit.
// Back returns to the patch where the reader left it, on the heading that
// opened the file.
async function checkSavedPatchFiles(tab, captureDirectory) {
  const sheet = `document.querySelector('#workspace-repair-diff[open]')`;
  const heading = (path) => `Array.from((${sheet})?.querySelectorAll('button[data-patch-file]') ?? [])
    .find((button) => button.dataset.patchFile === ${JSON.stringify(path)})`;
  const linked = await evaluate(tab, `Array.from((${sheet})?.querySelectorAll('.saved-patch-file .saved-patch-path') ?? [])
    .map((title) => [title.textContent, title.querySelector('button[data-patch-file]')?.dataset.patchFile ?? null])`);
  const expected = [["orders/price.go", "orders/price.go"], ["price.go", "price.go"],
    ["internal/calc/legacy.go", "internal/calc/legacy.go"]];
  for (const [text, path] of expected) {
    if (!linked.some(([shown, opens]) => shown === text && opens === path)) {
      throw new Error("The saved diff did not name and open " + path + " from its heading: " + JSON.stringify(linked));
    }
  }
  if (linked.some(([shown, opens]) => opens === null || shown !== opens)) {
    throw new Error("A saved diff heading did not open the module file it names: " + JSON.stringify(linked));
  }
  const body = `(${sheet})?.querySelector('.highbay-modal-body')`;
  const open = async (path, version, text, capture) => {
    const place = await evaluate(tab, `(() => {
      const button = ${heading(path)};
      button.scrollIntoView({ block: "center" });
      const place = ${body}.scrollTop;
      button.focus();
      button.click();
      return place;
    })()`);
    const shown = await until(tab, `(() => {
      const source = (${sheet})?.querySelector('.saved-patch-source');
      return source?.querySelector('.saved-patch-path')?.textContent === ${JSON.stringify(path)} &&
        source.querySelector('.adoption-output-meta')?.textContent.startsWith(${JSON.stringify(version)}) &&
        source.querySelector('pre.source-code')?.textContent.includes(${JSON.stringify(text)}) &&
        (${sheet}).querySelector('.saved-patch')?.closest('[hidden]') !== null &&
        !Array.from((${sheet}).querySelectorAll('button')).some((button) => button.textContent.trim() === 'Load more diff') &&
        document.activeElement?.textContent === 'Back to all changes';
    })()`);
    if (shown.timed_out) {
      throw new Error("Opening " + path + " from the saved diff did not show its " + version + " text: " +
        await evaluate(tab, `(${sheet})?.innerText`));
    }
    if (capture) {
      await captureBriefScreens(tab, captureDirectory, capture);
      await setViewport(tab, 1440, 900);
      await tab.dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "light" }] }, tab.sessionId);
    }
    await evaluate(tab, `Array.from((${sheet}).querySelectorAll('button')).find((button) => button.textContent === 'Back to all changes').click()`);
    const back = await until(tab, `!(${sheet})?.querySelector('.saved-patch-source') &&
      document.activeElement === ${heading(path)} && Math.abs(${body}.scrollTop - ${place}) <= 1`);
    if (back.timed_out) {
      throw new Error("Back from " + path + " did not return to its heading at scroll " + place + ": " +
        await evaluate(tab, `JSON.stringify({ active: document.activeElement?.outerHTML.slice(0, 160), scroll: ${body}?.scrollTop })`));
    }
  };
  await open("orders/price.go", "Checked repair", "The orders package inside the orders module.", "repair-diff-file");
  await open("price.go", "Checked repair", "The orders module's root package.");
  await open("internal/calc/legacy.go", "Starting version before deletion",
    "The starting version of a helper the fix removes.", "repair-diff-deleted-file");
}

// Check the dock after the project server observes the managed repair terminal.
async function checkRepairActivity(tab, captureDirectory) {
  const openDock = `document.querySelector('#highbay-agents[data-state=open][data-tab=activity]')`;
  const repairDock = `Array.from((${openDock})?.querySelectorAll('[data-activity-role]') ?? [])
    .some((row) => row.textContent.includes('Test repair') &&
      Array.from(row.querySelectorAll('button')).some((button) => button.textContent.trim() === 'Open terminal'))`;
  const expect = async (expression, message) => {
    if ((await until(tab, expression)).timed_out) {
      const observed = await evaluate(tab,
        `fetch('/workspace/overview', { headers: { Authorization: ${JSON.stringify(tab.session)} } })
          .then(async (response) => {
            if (!response.ok) return { status: response.status };
            const { team, activity, test_repair } = await response.json();
            return { roles: team.roles, activity, repairState: test_repair?.state,
              dockOpen: Boolean(${openDock}), shelfVisible: Boolean(document.querySelector('#highbay-agents-toggle')) };
          })`);
      throw new Error(message + ": " + JSON.stringify(observed) + "\n" + await evaluate(tab, "document.body.innerText"));
    }
  };
  const capture = async (state) => {
    if (!captureDirectory) return;
    fs.mkdirSync(captureDirectory, { recursive: true });
    for (const colorScheme of ["light", "dark"]) {
      await tab.dt.send("Emulation.setEmulatedMedia", {
        features: [{ name: "prefers-color-scheme", value: colorScheme }],
      }, tab.sessionId);
      await captureScreenshot(tab, path.join(captureDirectory, `repair-activity-${state}-${colorScheme}.png`));
    }
  };

  try {
    await expect(repairDock, "Desktop Discover did not open Agents for the observed repair terminal");
  } catch (error) {
    await capture("desktop-before-open");
    throw error;
  }
  if (captureDirectory) {
    for (const [width, height] of [[1920, 1080], [1440, 900], [1280, 820]]) {
      await setViewport(tab, width, height, false);
      await capture(`desktop-${width}-open`);
    }
    await setViewport(tab, 1440, 900, false);
  }
  await evaluate(tab, "document.querySelector('#highbay-dock-close').click()");
  const collapsed = `Boolean(document.querySelector('#highbay-agents-toggle')) &&
    !document.querySelector('#highbay-agents[data-state=open]')`;
  await reload(tab);
  await expect(collapsed, "Discover did not honor the saved collapse after reload");
  await capture("desktop-collapsed");

  await setViewport(tab, 390, 844, true);
  await evaluate(tab, "localStorage.removeItem('highbay.activity-panel')");
  await reload(tab);
  await expect(collapsed, "Phone Discover did not start with its compact Agents shelf");
  await capture("phone-shelf");
  await evaluate(tab, "document.querySelector('#highbay-agents-toggle').click()");
  await expect(repairDock, "Opening the phone shelf did not show the repair terminal action");
  await capture("phone-open");
  await evaluate(tab, "document.querySelector('#highbay-dock-close').click()");
  await tab.dt.send("Emulation.setEmulatedMedia", { features: [] }, tab.sessionId);
  await setViewport(tab, 1440, 900, false);
}

async function runMigrationScenario(dt, input, facts) {
  const tab = await openTab(dt);
  await setViewport(tab, 1440, 900, false);
  await navigate(tab, input.origin + "/views#link=" + input.link);

  const strategyShown = await until(tab, `Boolean(${discoverGoal("Request a change")} &&
    ${discoverGoal("Plan a move to the Golden Path")} &&
    document.querySelector('.discover-finding code')?.textContent === 'design/' &&
    !document.querySelector('textarea[name="brief"]'))`);
  if (strategyShown.timed_out) throw new Error("Discover did not show the reason and launch choices");
  await captureBriefScreens(tab, input.capture_directory, "discover-repository-layout");
  await setViewport(tab, 1440, 900, false);
  await evaluate(tab, `document.querySelector('.discover-finding button').click()`);
  const comparison = await until(tab, `document.querySelector('[aria-label="Compare layouts"]') ||
    Array.from(document.querySelectorAll('h2')).some((heading) => heading.textContent === 'Compare layouts')`);
  if (comparison.timed_out) throw new Error("Compare layouts did not open supporting evidence");
  await checkDiscoverReaderFit(tab, '.dp[data-detail-pane]');
  await captureBriefScreens(tab, input.capture_directory, "discover-compare-layouts");
  await setViewport(tab, 1440, 900, false);
  await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27 }, tab.sessionId);
  if (!await evaluate(tab, "document.activeElement === document.querySelector('.discover-finding button')")) {
    throw new Error("Closing Compare layouts did not return to its opener");
  }
  await activateLogControl(tab, discoverGoal("Request a change"));
  await captureBriefScreens(tab, input.capture_directory, "discover-feature-entry");
  await setViewport(tab, 1440, 900, false);
  const requestText = "Add overdue refund alerts for accounts payable.";
  await evaluate(tab, `(() => {
    const field = document.querySelector('textarea[name="brief"]');
    const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value').set;
    setter.call(field, ${JSON.stringify(requestText)});
    field.dispatchEvent(new Event('input', { bubbles: true }));
  })()`);
  await evaluate(tab, "document.querySelector('.discover-return button').click()");
  if (!await evaluate(tab, `document.activeElement === ${discoverGoal("Request a change")}`)) {
    throw new Error("Back did not return focus to Request a change");
  }

  await evaluate(tab, `Array.from(document.querySelectorAll('.adoption-actions button'))
    .find(button => button.textContent.trim() === 'Run tests now').click()`);
  const baseline = await until(tab, `document.querySelector('.adoption-baseline')?.textContent.includes('Passed')`);
  if (baseline.timed_out) throw new Error("The migration fixture did not save a passing baseline");
  await evaluate(tab, `${discoverGoal("Plan a move to the Golden Path")}.click()`);
  await captureBriefScreens(tab, input.capture_directory, "discover-standalone-preview");
  await setViewport(tab, 1440, 900, false);
  const migrationOverview = `fetch('/workspace/overview', { headers: { Authorization: ${JSON.stringify(tab.session)} } })
    .then(async (response) => {
      if (!response.ok) throw new Error('Reading Discover failed: ' + response.status);
      return response.json();
    })`;
  const previewState = await evaluate(tab, migrationOverview);
  if (previewState.migration !== undefined || previewState.designing.length !== 0) {
    throw new Error("Opening the preview accepted work");
  }
  // The tests passed, and the dependency check waits for the person's Start:
  // Discover owes it and has saved none.
  const testedBaseline = previewState.adoption?.baseline;
  if (testedBaseline?.state !== "passed" || previewState.adoption.next_action !== "check_design_dependencies" ||
      previewState.adoption.dependency_check !== undefined) {
    throw new Error("Opening the preview claimed a dependency check: " + JSON.stringify(previewState.adoption));
  }
  await evaluate(tab, `document.querySelector('.discover-preview [data-primary-action]').click()`);
  const standaloneStarted = await until(tab, `Boolean(document.querySelector('.repair-card')?.textContent.includes('Repository migration') &&
    Array.from(document.querySelectorAll('.repair-card button')).some((b) => b.textContent.trim() === 'Stop migration'))`);
  if (standaloneStarted.timed_out) throw new Error("Standalone migration did not reach its saved state");
  const standaloneState = await evaluate(tab, migrationOverview);
  if (!standaloneState.migration?.migration_change_id || standaloneState.migration.feature_change_id !== undefined ||
      standaloneState.designing.length !== 0) {
    throw new Error("Standalone migration created a feature or a premature brief");
  }
  // The Start is the person's consent to resolve the commit's dependencies:
  // Discover shows that check until it passes, then the tested baseline again.
  const baselineKept = await until(tab, `(() => {
    const baseline = document.querySelector('.adoption-card > .adoption-head ~ .adoption-baseline');
    const output = baseline?.querySelector('button[data-variant="secondary"]');
    return output?.textContent.trim() === 'View check output' &&
      getComputedStyle(baseline).borderBlockStartWidth === '1px';
  })()`);
  const { adoption: startedAdoption } = await evaluate(tab, migrationOverview);
  if (baselineKept.timed_out) {
    throw new Error("A baseline below the repository heading did not keep its divider and secondary output button: " +
      JSON.stringify({ next: startedAdoption.next_action, dependency: startedAdoption.dependency_check?.state }));
  }
  // The Start's dependency check passed on the tested commit: Discover owes
  // none and shows no running or failed check. The baseline is the same test
  // run, not a second one.
  if (startedAdoption.next_action !== "send_request" || startedAdoption.dependency_check !== undefined ||
      startedAdoption.repository.commit !== testedBaseline.commit ||
      startedAdoption.baseline?.op_id !== testedBaseline.op_id || startedAdoption.baseline.commit !== testedBaseline.commit) {
    throw new Error("Starting the migration did not check dependencies on the tested commit and keep its baseline: " +
      JSON.stringify({ before: testedBaseline, after: startedAdoption }));
  }
  await captureBriefScreens(tab, input.capture_directory, "discover-standalone-started");
  await setViewport(tab, 1440, 900, false);
  await evaluate(tab, `Array.from(document.querySelectorAll('button')).find((b) => b.textContent.trim() === 'Open your unsent feature draft').click()`);
  if (!await evaluate(tab, `document.querySelector('textarea[name="brief"]').value === ${JSON.stringify(requestText)} &&
    document.querySelector('[data-brief-form] button[type="submit"]').disabled`)) {
    throw new Error("The unrelated draft was lost or could start while migration was active");
  }
  await evaluate(tab, `Array.from(document.querySelectorAll('.repair-card button')).find((b) => b.textContent.trim() === 'Stop migration').click()`);
  const returned = await until(tab, `Boolean(${discoverGoal("Request a change")})`);
  if (returned.timed_out) throw new Error("Stopping migration did not return to the opening choices");

  await checkStandaloneBoundaryPreview(tab, input, migrationOverview);
  await evaluate(tab, `${discoverGoal("Request a change")}.click()`);
  await evaluate(tab, "document.querySelector('.discover-migration-timing input[type=checkbox]').click()");
  const jointAction = `Array.from(document.querySelectorAll('button[type="submit"]')).find((b) =>
    b.textContent.trim() === 'Migrate first, then design')`;
  const startMigrationLabel = await until(tab, `Boolean(${jointAction} &&
    document.querySelector('textarea[name="brief"]').value === ${JSON.stringify(requestText)})`);
  if (startMigrationLabel.timed_out) {
    throw new Error("Returning to the feature did not preserve the draft and offer the joint migration action");
  }
  await captureBriefScreens(tab, input.capture_directory, "discover-repository-migrate-first");
  await setViewport(tab, 1440, 900, false);
  await evaluate(tab, `${jointAction}.click()`);

  const holdingShown = await until(tab,
    `Boolean(document.querySelector('.repair-card')?.textContent.includes('Repository migration') &&
      document.querySelector('.repair-card')?.textContent.includes('Starting migration'))`);
  if (holdingShown.timed_out) {
    throw new Error("Migrate-first request did not transition to Starting migration hold: " +
      await evaluate(tab, "document.querySelector('main')?.innerText"));
  }

  // On another branch at the same commit, both places the owner can open the
  // request must show where the migration can continue before a separate card exists.
  const { feature_change_id: featureID, starting_commit: originalCommit } = await evaluate(tab,
    `fetch('/workspace/overview', { headers: { Authorization: ${JSON.stringify(tab.session)} } })
      .then(async response => {
        if (!response.ok) throw new Error('Reading the saved migration failed: ' + response.status);
        return (await response.json()).migration;
      })`);
  const switched = await fetch(input.origin + "/__test/migration-branch/review", { method: "POST" });
  if (!switched.ok) throw new Error("Could not switch the migration fixture branch: " + await switched.text());
  for (const [view, suffix] of [["home", ""], ["request", "?stage=discover&change=" + encodeURIComponent(featureID)]]) {
    await navigate(tab, input.origin + "/views" + suffix);
    // The owner reads the branch and the reviewed commit somewhere on the
    // migration card, and can check again from it.
    const recovery = await until(tab, `(() => {
      const card = document.querySelector('.repair-card[data-state="checkout_changed"]');
      if (card === null) return false;
      const visible = (node) => node.getClientRects().length > 0;
      const shown = Array.from(card.querySelectorAll('code')).filter(visible).map((code) => code.textContent);
      const checkAgain = Array.from(card.querySelectorAll('button')).find((button) => button.textContent.trim() === 'Check again');
      return shown.includes('main') && shown.includes(${JSON.stringify(originalCommit.slice(0, 7))}) &&
        checkAgain !== undefined && visible(checkAgain);
    })()`);
    if (recovery.timed_out) throw new Error(`Migration ${view} did not identify the original branch and reviewed commit`);
    await captureBriefScreens(tab, input.capture_directory, "migration-checkout-" + view);
  }
  const restored = await fetch(input.origin + "/__test/migration-branch/main", { method: "POST" });
  if (!restored.ok) throw new Error("Could not return to the migration fixture's branch: " + await restored.text());
  await navigate(tab, input.origin + "/views");
  await checkMigrationRerunCommit(tab, input, originalCommit);
  const migrationAssignment = await checkMigrationRestartWithImports(tab, input, featureID, originalCommit);
  // Restart can finish while dependencies are still being checked. The
  // Architect waits for this exact migration to be ready, so wait for the
  // same readiness here before framing it.
  const ready = await until(tab, `(${migrationOverview}).then((state) =>
    state.adoption?.next_action === 'send_request' &&
    state.adoption.baseline?.state === 'passed' &&
    state.adoption.baseline.commit === ${JSON.stringify(migrationAssignment.starting_commit)} &&
    state.migration?.starting_commit === ${JSON.stringify(migrationAssignment.starting_commit)} &&
    state.migration?.migration_change_id === ${JSON.stringify(migrationAssignment.migration_change_id)} && state)`);
  if (ready.timed_out) {
    const state = await evaluate(tab, migrationOverview);
    throw new Error("The restarted migration did not become ready for its Architect: " + JSON.stringify({
      next: state.adoption?.next_action, baseline: state.adoption?.baseline?.state,
      dependency: state.adoption?.dependency_check?.state, migration: state.migration?.state,
    }));
  }
  // Frame the exact migration and commit through the Architect's HTTP entry point.
  const migResp = await fetch(input.origin + "/__test/architect-begin-migration", {
    method: "POST",
    body: JSON.stringify({ change_id: migrationAssignment.migration_change_id,
      starting_commit: migrationAssignment.starting_commit,
      brief: "Preserve existing orders HTTP service behavior on the Golden Path." }),
  });
  if (!migResp.ok) throw new Error("begin_migration_change failed: " + migResp.status + " " + await migResp.text());
  const { request } = await migResp.json();
  if (request.type !== "opened") throw new Error("The saved migration did not open.");
  const migrationChangeID = request.value.change_id;

  const designingLinkShown = await until(tab, `(() => {
    const card = document.querySelector('.repair-card');
    if (!card) return false;
    const text = card.textContent || "";
    const link = Array.from(card.querySelectorAll('a')).find((a) => a.textContent.trim() === 'Open migration');
    return text.includes('Migrating first') && Boolean(link && link.getAttribute('href')?.includes(${JSON.stringify(migrationChangeID)}));
  })()`);
  if (designingLinkShown.timed_out) {
    throw new Error("Discover did not show Migrating first and Open migration link: " +
      await evaluate(tab, "document.querySelector('main')?.innerText"));
  }

  const responsive = [];
  for (const width of [1440, 1280, 960, 390]) {
    await setViewport(tab, width, 844, width < 1080);
    const measured = await evaluate(tab, `({
      width: ${width},
      document_scroll_width: document.documentElement.scrollWidth,
      viewport_width: document.documentElement.clientWidth
    })`);
    responsive.push(measured);
  }
  await setViewport(tab, 1440, 900);

  const violations = await evaluate(tab, `window.__highbayViolations.slice()`);
  facts.migration = {
    strategy_shown: !strategyShown.timed_out,
    start_migration_label: !startMigrationLabel.timed_out,
    holding_shown: !holdingShown.timed_out,
    designing_link_shown: !designingLinkShown.timed_out,
    migration_change_id: migrationChangeID,
    violations,
    responsive,
  };
  await dt.send("Target.closeTarget", { targetId: tab.targetId });
}

// Project Home credits the commit that failed and then passed its rerun while
// the saved migration still names an older starting commit.
async function checkMigrationRerunCommit(tab, input, originalCommit) {
  const advanced = await fetch(input.origin + "/__test/migration-branch/advance-rerun", { method: "POST" });
  if (!advanced.ok) throw new Error("Could not advance the rerun fixture: " + await advanced.text());
  await reload(tab);
  const commit = (await readBrowserWorkspace(tab, input)).adoption.repository.commit;
  if (commit === originalCommit) throw new Error("The rerun fixture needs a different commit from the saved migration");
  const short = commit.slice(0, 7);
  const action = (label) => `Array.from(document.querySelectorAll('main button')).find(button =>
    button.textContent.trim() === ${JSON.stringify(label)})`;
  const check = action("Check commit " + short);
  if ((await until(tab, `Boolean(${check})`)).timed_out) throw new Error("The rerun fixture commit could not be checked");
  await evaluate(tab, `(${check}).click()`);
  const rerun = action("Rerun tests");
  if ((await until(tab, `Boolean(${rerun})`)).timed_out) throw new Error("The newer failure did not offer a rerun");
  const failed = await readBrowserWorkspace(tab, input);
  if (failed.adoption?.baseline?.commit !== commit || failed.adoption.baseline.state !== "tests_failed" ||
      failed.migration?.state !== "waiting_for_baseline" || failed.migration.starting_commit !== originalCommit) {
    throw new Error("The saved migration fixture did not hold the original commit while the newer baseline failed");
  }
  const failedSummary = await evaluate(tab, `document.querySelector('.repair-card[data-state="waiting_for_baseline"] .repair-copy')?.textContent`);
  await captureBriefScreens(tab, input.capture_directory, "migration-rerun-failed-home");
  await setViewport(tab, 1440, 900, false);
  await evaluate(tab, `(${rerun}).click()`);
  const reviewCard = `document.querySelector('.repair-card[data-state="review_service_imports"]')`;
  if ((await until(tab, `Boolean(${reviewCard})`)).timed_out) throw new Error("The passing rerun did not open import review");
  const passed = await readBrowserWorkspace(tab, input);
  if (passed.adoption?.baseline?.commit !== commit || passed.adoption.baseline.state !== "passed" ||
      passed.adoption.previous_baseline?.op_id !== failed.adoption.baseline.op_id ||
      passed.migration?.starting_commit !== originalCommit || passed.migration.checkout_commit !== commit) {
    throw new Error("The reviewed migration fixture did not record the newer passing baseline and its earlier failure");
  }
  const passedSummary = await evaluate(tab, `(${reviewCard}).querySelector('.repair-copy')?.textContent`);
  await captureBriefScreens(tab, input.capture_directory, "migration-rerun-passed-home");
  await setViewport(tab, 1440, 900, false);
  const oldCommit = originalCommit.slice(0, 7);
  if (!failedSummary?.includes(`commit ${short}`) || failedSummary.includes(oldCommit) ||
      !passedSummary?.includes(`commit ${short}`) || passedSummary.includes(oldCommit)) {
    throw new Error(`Project Home did not name the checked commit ${short}. Failed: ${failedSummary} Passed: ${passedSummary}`);
  }
  if (!await evaluate(tab, `Array.from((${reviewCard}).querySelectorAll('a')).some(link => link.textContent.trim() === 'Open saved request') &&
    document.querySelector('main')?.innerText.includes('Review existing service boundaries')`)) {
    throw new Error("Project Home and Work did not point to the same saved import review");
  }
}

// A passing check with assignable imports can open an independent repair plan.
// The decision reuses that check, and leaving the plan restores the feature draft.
async function checkStandaloneBoundaryPreview(tab, input, overview) {
  const button = (label) => `Array.from(document.querySelectorAll('main button')).find(button =>
    button.textContent.trim() === ${JSON.stringify(label)})`;
  const checkBranch = async (path) => {
    const switched = await fetch(input.origin + "/__test/migration-branch/" + path, { method: "POST" });
    if (!switched.ok) throw new Error("Could not switch the migration fixture: " + await switched.text());
    await reload(tab);
    const state = await evaluate(tab, overview);
    const check = button("Check commit " + state.adoption.repository.commit.slice(0, 7));
    if ((await until(tab, `Boolean(${check})`)).timed_out) throw new Error("Discover did not offer to check the selected commit");
    await evaluate(tab, `(${check}).click()`);
  };

  await checkBranch("import-opening");
  const fixImports = discoverGoal("Fix imports first");
  const settled = await until(tab, `(${overview}).then(state => state.adoption.next_action === 'review_service_imports' && state)`);
  if (settled.timed_out) {
    const { adoption, migration, designing } = await evaluate(tab, overview);
    throw new Error("The ordinary baseline did not lead to import review: " + JSON.stringify({
      next: adoption.next_action, baseline: adoption.baseline?.state, dependency: adoption.dependency_check?.state,
      findings: adoption.service_imports?.total, branch: adoption.repository.branch, migration: migration?.state,
      requests: designing.length,
    }));
  }
  if ((await until(tab, `Boolean(${fixImports} && ${discoverGoal("Request a change")}) &&
    document.querySelector('main [aria-label="Service boundary findings"] .adoption-finding') !== null`)).timed_out) {
    const state = await evaluate(tab, overview);
    throw new Error("Discover did not offer the reviewed import choices and evidence: " +
      JSON.stringify({ next: state.adoption.next_action, findings: state.adoption.service_imports?.total,
        migrationChoices: state.adoption.service_imports?.migration.type,
        visible: await evaluate(tab, "document.querySelector('main')?.innerText.slice(0, 800)") }));
  }
  const before = settled.value;
  const importOutput = `Array.from(document.querySelectorAll('main button')).filter(button =>
    button.textContent.trim() === 'View check output' && button.getClientRects().length > 0)`;
  if (!await evaluate(tab, `(${importOutput}).length === 1 &&
    (${importOutput})[0].dataset.variant === 'secondary' &&
    (${importOutput})[0].closest('.adoption-boundary-review') !== null && !document.querySelector('.adoption-baseline')`)) {
    throw new Error("Discover did not show the reviewed check's output once, with its import evidence");
  }
  await captureBriefScreens(tab, input.capture_directory, "discover-import-review");
  await setViewport(tab, 1440, 900, false);
  await activateLogControl(tab, fixImports);
  if (!await evaluate(tab, `(() => {
    const preview = document.querySelector('.discover-preview')?.textContent;
    return preview?.includes('Highbay plans how each affected service can resolve') && preview.includes('Tests passed.');
  })()`)) throw new Error("The preview did not describe resolving the reviewed exceptions on the passing check");
  const previewHeading = "document.querySelector('.discover-opening h1[tabindex=\"-1\"]')";
  if (!await evaluate(tab, `document.activeElement === ${previewHeading} &&
    getComputedStyle(${previewHeading}).outlineStyle === 'none'`)) {
    throw new Error("Opening the preview with a pointer did not quietly focus its heading");
  }
  if ((await evaluate(tab, overview)).migration !== undefined) throw new Error("Previewing the import plan authorized a migration");
  if (!await evaluate(tab, `(() => {
    const controls = ${importOutput};
    const output = controls[0];
    const review = output?.closest('.adoption-boundary-review');
    if (controls.length !== 1 || output.dataset.variant !== 'secondary' ||
      review?.parentElement?.matches('.discover-preview') !== true) return false;
    const style = getComputedStyle(review);
    return style.borderBlockStartWidth === '0px' && style.paddingBlockStart === '0px' &&
      document.querySelector('.adoption-baseline') === null &&
      !Array.from(document.querySelectorAll('.discover-return button')).some(button => button.textContent === 'Compare layouts');
  })()`)) {
    throw new Error("The import preview did not show one secondary output button in its own boundary review, without a top divider, a second check card or a layout detour");
  }
  await captureBriefScreens(tab, input.capture_directory, "discover-import-migration-preview");
  await setViewport(tab, 1440, 900, false);
  await activateLogControl(tab, "document.querySelector('.discover-return button')");
  if (!await evaluate(tab, `document.activeElement === ${fixImports}`)) throw new Error("Back did not return to the import goal");
  for (const modifiers of [8, 0]) {
    for (const type of ["keyDown", "keyUp"]) {
      await tab.dt.send("Input.dispatchKeyEvent", { type, key: "Tab", code: "Tab", windowsVirtualKeyCode: 9, modifiers }, tab.sessionId);
    }
  }
  if (!await evaluate(tab, `document.activeElement === ${fixImports} && document.activeElement.matches(':focus-visible')`)) {
    throw new Error("Tab did not return visible keyboard focus to the import goal");
  }
  await pressEnter(tab);
  if ((await until(tab, `(() => {
    const heading = ${previewHeading};
    if (document.activeElement !== heading || !heading.matches(':focus-visible')) return false;
    const style = getComputedStyle(heading);
    return style.outlineStyle === 'solid' && style.outlineWidth === '2px' &&
      heading.getBoundingClientRect().width < heading.parentElement.getBoundingClientRect().width;
  })()`)).timed_out) {
    const appearance = await evaluate(tab, `(() => {
      const heading = ${previewHeading};
      const style = heading === null ? null : getComputedStyle(heading);
      return { focused: document.activeElement === heading, focusVisible: heading?.matches(':focus-visible'),
        outline: style?.outlineStyle, width: style?.outlineWidth };
    })()`);
    throw new Error("Opening the preview with Enter did not visibly focus the heading: " + JSON.stringify(appearance));
  }
  await captureBriefScreens(tab, input.capture_directory, "discover-import-migration-preview-keyboard");
  await setViewport(tab, 1440, 900, false);
  await evaluate(tab, `(${importOutput})[0].click()`);
  if ((await until(tab, `document.querySelector('[data-baseline-output] h2')?.textContent === 'Service boundary exceptions and test output'`)).timed_out) {
    throw new Error("The import preview did not open its boundary review's check output");
  }
  await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27 }, tab.sessionId);
  if ((await until(tab, `document.activeElement === (${importOutput})[0]`)).timed_out) {
    throw new Error("Closing the passing check output did not return to its opener");
  }
  await evaluate(tab, `(${button("Start planning boundary fixes")}).click()`);
  if ((await until(tab, `Boolean(${button("Stop migration")})`)).timed_out) throw new Error("The import plan did not offer Stop migration");
  const after = await evaluate(tab, overview);
  if (after.migration?.starting_commit !== before.adoption.baseline.commit || after.migration.feature_change_id !== undefined ||
      after.adoption.baseline.op_id !== before.adoption.baseline.op_id || after.designing.length !== 0) {
    throw new Error("Accepting the import plan did not retain the exact passing check and standalone scope");
  }
  await evaluate(tab, `(${button("Stop migration")}).click()`);
  if ((await until(tab, `Boolean(${fixImports})`)).timed_out) throw new Error("Stopping returned no import review choices");
  await checkBranch("main");
  if ((await until(tab, `document.querySelector('.adoption-baseline')?.textContent.includes('Passed') &&
    Boolean(${discoverGoal("Request a change")})`)).timed_out) {
    throw new Error("Returning from the import plan did not recover Discover on the original branch");
  }
}

// The newer commit has a boundary exception a service owns. The saved
// migration can restart on it without another strategy choice.
async function checkMigrationRestartWithImports(tab, input, featureID, originalCommit) {
  const advanced = await fetch(input.origin + "/__test/migration-branch/advance", { method: "POST" });
  if (!advanced.ok) throw new Error("Could not advance the migration fixture: " + await advanced.text());
  await reload(tab);
  const newerCommit = (await readBrowserWorkspace(tab, input)).adoption.repository.commit;
  if (newerCommit === originalCommit) throw new Error("The migration fixture did not advance to another commit");
  const button = (label) => `Array.from(document.querySelectorAll('main button')).find(button =>
    button.textContent.trim() === ${JSON.stringify(label)})`;
  const check = button("Check commit " + newerCommit.slice(0, 7));
  if ((await until(tab, `Boolean(${check})`)).timed_out) throw new Error("The newer commit could not be checked");
  await evaluate(tab, `(${check}).click()`);
  const open = `Array.from(document.querySelectorAll('.repair-card[data-state="restart"] a'))
    .find(link => link.textContent.trim() === 'Open saved request')`;
  if ((await until(tab, `Boolean(${open})`)).timed_out) {
    throw new Error("Project Home did not link to the saved migration restart: " +
      await evaluate(tab, "document.querySelector('main')?.innerText"));
  }
  const held = await readBrowserWorkspace(tab, input);
  if (held.adoption?.next_action !== "review_service_imports" ||
      held.adoption.service_imports?.migration.type !== "available" ||
      held.migration?.starting_commit !== originalCommit) {
    throw new Error("The held migration fixture did not have assignable exceptions on the newer commit");
  }
  await captureBriefScreens(tab, input.capture_directory, "migration-restart-imports-home");
  await setViewport(tab, 1440, 900, false);
  await evaluate(tab, `(${open}).click()`);
  const restart = button("Restart migration");
  if ((await until(tab, `Boolean(${restart} || ${button("Fix imports first")})`)).timed_out) {
    throw new Error("Opening the saved migration did not reveal its available action");
  }
  await captureBriefScreens(tab, input.capture_directory, "migration-restart-imports-request");
  await setViewport(tab, 1440, 900, false);
  if (!await evaluate(tab, `Boolean(${restart}) && !(${button("Fix imports first")}) &&
    !(${button("Keep and start design")})`)) {
    throw new Error("The saved request offered service decisions instead of restarting the migration");
  }
  const first = tab.requests.length;
  await evaluate(tab, `(${restart}).click()`);
  const selectsRestart = ({method, url}) =>
    method === "POST" && url.endsWith("/workspace/adoption/briefs/" + encodeURIComponent(featureID) + "/start");
  await settle(tab, selectsRestart, 1);
  const requests = tab.requests.slice(first).filter(selectsRestart);
  const saved = (await readBrowserWorkspace(tab, input)).migration;
  if (saved?.feature_change_id !== featureID || saved.starting_commit !== newerCommit ||
      requests.length !== 1 || requests[0].status !== 202) {
    throw new Error("Restart did not renew the original saved migration");
  }
  const { postData } = await tab.dt.send("Network.getRequestPostData", { requestId: requests[0].id }, tab.sessionId);
  const payload = JSON.parse(postData);
  if (payload.commit !== newerCommit || "strategy" in payload || "import_check_op_id" in payload) {
    throw new Error("Ordinary restart sent a service-boundary decision");
  }
  await navigate(tab, input.origin + "/views");
  return saved;
}

// Measure the same stage anchor at desktop and phone size before each transition.
async function briefHeadingPositions(tab) {
  const positions = [];
  for (const [width, height, mobile] of [[1280, 820, false], [390, 844, true]]) {
    await setViewport(tab, width, height, mobile);
    positions.push(await evaluate(tab, `Math.round(document.querySelector("main h1").getBoundingClientRect().top)`));
  }
  await setViewport(tab, 1440, 900);
  return positions;
}

// A long request stays readable at the same point when the Architect opens it.
// Exercise the ordinary route on desktop and the explicit Discover link on a phone.
async function checkBriefReadingAcrossFirstRead(dt, tab, input, id) {
  const deliveryStatus = 'document.querySelector(".brief-delivery-status")';
  const readStatus = `(${deliveryStatus})?.textContent === "The Architect read this request."`;
  // The phone shelf can add temporary scrollable space while sliding in.
  const pendingStatus = `(() => {
    const activity = document.querySelector(".workspace-activity-panel");
    return (${deliveryStatus})?.nextElementSibling?.matches(".brief-original") && !(${readStatus}) &&
      (activity === null || getComputedStyle(activity).transform === "none");
  })()`;
  const discoverURL = await evaluate(tab, 'document.querySelector(".workspace-journey a[aria-current=step]").href');
  await setViewport(tab, 1440, 900);
  if ((await until(tab, pendingStatus)).timed_out) throw new Error("The request did not put delivery status above the submitted words");
  const canonicalMark = await briefReadingMarks(tab, true);
  const discover = await openTab(dt);
  await setViewport(discover, 390, 844, true);
  await navigate(discover, discoverURL);
  await checkPhoneActivityEntrance(discover);
  if ((await until(discover, pendingStatus)).timed_out) throw new Error("Discover did not put delivery status above the submitted words");
  const statusFits = await evaluate(discover, `(() => {
    const status = ${deliveryStatus};
    status.style.fontSize = parseFloat(getComputedStyle(status).fontSize) * 2 + "px";
    const range = document.createRange();
    range.selectNodeContents(status);
    const text = range.getBoundingClientRect();
    const box = status.getBoundingClientRect();
    status.style.fontSize = "";
    return text.bottom <= box.bottom + 1 && text.right <= box.right + 1;
  })()`);
  if (!statusFits) throw new Error("The delivery status did not fit at 200% text size on a phone");
  const discoverMark = await briefReadingMarks(discover, true);
  const response = await fetch(input.origin + "/changes/briefs/" + encodeURIComponent(id) + "/open",
    { method: "POST", headers: { Authorization: "Bearer " + input.brief_guide } });
  if (!response.ok) throw new Error("The Architect could not open the saved request: " + response.status);
  await checkReadingMark(discover, discoverMark, "Explicit Discover");
  await closeTab(dt, tab, discover);
  await checkReadingMark(tab, canonicalMark, "The ordinary request");
  await evaluate(tab, `(() => {
    for (const scroller of [document.scrollingElement, document.body, document.getElementById("highbay-workspace-view"), document.querySelector("main")]) {
      scroller.scrollTop = 0;
    }
  })()`);

  async function checkReadingMark(view, before, label) {
    if ((await until(view, readStatus)).timed_out) throw new Error(`${label} did not show that the Architect read the request`);
    const after = await briefReadingMarks(view, false);
    if (before.positions.some((top, index) => Math.abs(top - after.positions[index]) > 2)) {
      throw new Error(`${label} moved the reader's words or attachment: ${JSON.stringify({ before, after })}`);
    }
  }
}

// Jump to the end of a long request while the phone Activity shelf enters.
// Finishing its actual transitions must keep the attachment and scroll limit in place.
async function checkPhoneActivityEntrance(tab) {
  const observed = await until(tab, `(() => {
    const activity = document.querySelector(".workspace-activity-panel");
    const attachment = document.querySelector(".brief-original .brief-files li");
    const transitions = activity?.getAnimations() ?? [];
    if (!attachment || !transitions.some(animation => animation.transitionProperty === "opacity")) return null;
    const body = document.body;
    const originalScroll = body.scrollTop;
    for (const transition of transitions) {
      transition.pause();
      transition.currentTime = 0;
    }
    const range = () => body.scrollHeight - body.clientHeight;
    body.scrollTop = range();
    const entering = { range: range(), attachmentTop: attachment.getBoundingClientRect().top };
    for (const transition of transitions) transition.finish();
    const settled = { range: range(), attachmentTop: attachment.getBoundingClientRect().top };
    body.scrollTop = originalScroll;
    return { entering, settled };
  })()`);
  if (observed.timed_out) throw new Error("The phone Activity shelf did not start its entry fade");
  const { entering, settled } = observed.value;
  if (entering.range !== settled.range || Math.abs(entering.attachmentTop - settled.attachmentTop) > 2) {
    throw new Error("The phone Activity shelf moved the end of the request during entry: " + JSON.stringify(observed.value));
  }
}

// Measure text near the attachment while both are in view, so the check
// catches a move even when the scroll offset changes to keep the same words visible.
async function briefReadingMarks(tab, scrollToAttachment) {
  return evaluate(tab, `(() => {
    const attachment = document.querySelector(".brief-original .brief-files li");
    const words = document.querySelector(".brief-original > p").firstChild;
    const offset = words.textContent.indexOf("Parcel row 28:");
    if (!attachment?.textContent.includes("parcel-notes.txt") || offset < 0) throw new Error("The long request lost its text or attachment");
    if (${scrollToAttachment}) attachment.scrollIntoView({ block: "center", behavior: "instant" });
    const anchor = document.createRange();
    anchor.setStart(words, offset);
    anchor.setEnd(words, offset + "Parcel row 28:".length);
    const positions = [anchor.getBoundingClientRect().top, attachment.getBoundingClientRect().top];
    if (positions.some(top => top <= 100 || top >= window.innerHeight - 54)) {
      throw new Error("Reading marks are out of view: " + positions);
    }
    const status = document.querySelector(".brief-delivery-status");
    const activity = document.querySelector(".workspace-activity-panel");
    const main = document.querySelector("main");
    const scrollers = [document.scrollingElement, document.body, document.getElementById("highbay-workspace-view"), main];
    return {
      positions,
      scroll: scrollers.map(el => [el.scrollTop, el.scrollHeight - el.clientHeight]),
      statusHeight: status.offsetHeight, activityHeight: activity?.offsetHeight,
      blocks: Array.from(main.querySelector(".stage-lead").children, el => [el.className, el.offsetHeight]),
    };
  })()`);
}

// Publish progress as the managed Architect, using the terminal and program
// ID from the launch the fixture observed.
async function reportBriefActivity(origin, credential, id, state) {
  const launch = await fetch(origin + "/__test/architect-terminal" + (state === undefined ? "" : "?state=" + state));
  if (!launch.ok) throw new Error("The browser fixture could not find the managed Architect's launch: " + launch.status);
  const { terminal, program } = await launch.json();
  const headers = {
    Authorization: "Bearer " + credential,
    "Content-Type": "application/json",
    "X-Highbay-Terminal": terminal,
    "X-Highbay-Program": program,
  };
  const response = await fetch(origin + "/team/progress", {
    method: "POST",
    headers,
    body: JSON.stringify({
      change_id: id, stage: "discovering", headline: "Reviewing the saved request",
      steps: [
        { title: "Open the saved request", status: "done" },
        { title: "Check the requested behavior", status: "in_progress" },
      ],
    }),
  });
  if (!response.ok) throw new Error("The browser fixture could not report Architect progress: " + response.status);
}

const BRIEF_VIEWPORTS = [
  [1920, 1080, "wide"],
  [1440, 900, "desktop"],
  [1280, 820, "laptop"],
  [960, 800, "tablet"],
  [320, 844, "small-phone"],
  [390, 844, "phone"],
];

// checkAttachmentButtonAtRest checks the visible label and outline in the
// composer, before any pointer or keyboard interaction with the button. In
// the Agents panel, the whole composer and its actions show inside the panel
// and the window.
async function checkAttachmentButtonAtRest(tab, composer) {
  for (const [width, height, viewport] of BRIEF_VIEWPORTS) {
    await setViewport(tab, width, height, width <= 390);
    for (const theme of ["light", "dark"]) {
      await tab.dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: theme }] }, tab.sessionId);
      const problem = await evaluate(tab, `(async () => {
        const area = document.querySelector(${JSON.stringify(composer)});
        const panel = area?.closest(".ui-dock");
        if (panel) {
          // A fast runner can reach the assertion while the dock is still
          // sliding into the viewport. Measure after that motion settles.
          await new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
          await Promise.allSettled(panel.getAnimations().map((animation) => animation.finished));
        }
        const button = Array.from(area?.querySelectorAll('button[type="button"]') ?? [])
          .find((item) => item.innerText.trim() === "Attach files");
        if (!button || button.disabled || !button.getClientRects().length) return "Attach files is missing, disabled, or hidden";
        const style = getComputedStyle(button);
        if (style.borderTopStyle !== "solid" || parseFloat(style.borderTopWidth) < 1 ||
            style.borderTopColor === "rgba(0, 0, 0, 0)") return "Attach files has no visible outline";
        const dock = button.closest(".ui-dock-content");
        if (!dock) return null;
        const bounds = dock.getBoundingClientRect();
        const send = area.querySelector('button[type="submit"]');
        if (!send) return "Send is missing";
        const actions = [button, send, area.closest("form")].map((action) => action.getBoundingClientRect());
        const fits = actions.every((rect) =>
          rect.left >= bounds.left && rect.right <= bounds.right && rect.top >= bounds.top &&
            rect.bottom <= Math.min(bounds.bottom, window.innerHeight)
        );
        return fits ? null : {
          bounds: bounds.toJSON(), actions: actions.map((rect) => rect.toJSON()), viewportHeight: window.innerHeight,
        };
      })()`);
      if (problem !== null) {
        throw new Error(`Attachment controls in ${composer}, ${viewport}, ${theme}: ${JSON.stringify(problem)}`);
      }
    }
  }
}

// runObligationsScenario opens each seeded proposal's agreed-obligations
// step, records its heading and rows, and captures it across viewports and
// themes when a capture directory is set. A target with an answer label
// also clicks that response and captures the settled step afterwards.
async function runObligationsScenario(dt, input, facts) {
  const tab = await openTab(dt);
  await setViewport(tab, 1440, 900);
  await navigate(tab, input.origin + "/views?view=document#link=" + input.link);
  await until(tab, WORKSPACE_READY);
  facts.obligations = { captures: [], answered: [] };
  for (const target of input.obligations_targets || []) {
    const proposal = new URL("/views", input.origin);
    proposal.searchParams.set("change", target.change_id);
    if (target.answer_label) {
      await checkAgreementNavigation(tab, proposal, target, false, input.capture_directory);
    }
    proposal.searchParams.set("revision", target.revision);
    proposal.searchParams.set("decision", "earlier-agreements");
    await checkAgreementNavigation(tab, proposal, target, true);
    await until(tab, `document.querySelector(".decision-stepper h2")?.textContent === ${JSON.stringify(target.heading)}`);
    const seen = await evaluate(tab, `(() => {
      const text = document.querySelector(".decision-stepper")?.textContent ?? "";
      return {
        boxes: document.querySelectorAll(".decision-stepper .ui-question-box").length,
        hasKeep: text.includes("Keep this example") || text.includes("Keep this behavior"),
      };
    })()`);
    facts.obligations.captures.push({
      name: target.name, heading: target.heading, boxes: seen.boxes, has_keep: seen.hasKeep,
    });
    if (input.capture_directory) {
      await captureBriefScreens(tab, input.capture_directory, "obligations-" + target.name, null);
    }
    if (target.answer_label) {
      await setViewport(tab, 1440, 900);
      await evaluate(tab, `document.querySelector(".decision-stepper")?.scrollIntoView()`);
      const route = `/changes/${target.change_id}/decisions/answers`;
      const replyPattern = { urlPattern: input.origin + route, requestStage: "Response" };
      const submissions = () => tab.requests.filter(({ url, method }) =>
        method === "POST" && url !== undefined && new URL(url).pathname === route).length;
      const priorSubmissions = submissions();
      await dt.send("Fetch.enable", { patterns: [replyPattern] }, tab.sessionId);
      const savedReply = dt.waitForEvent(({ method, sessionId }) =>
        method === "Fetch.requestPaused" && sessionId === tab.sessionId, "the obligation answer's saved reply");
      const clicked = await evaluate(tab, `(() => {
        const button = [...document.querySelectorAll(".decision-stepper button")]
          .find((candidate) => candidate.textContent.trim() === ${JSON.stringify(target.answer_label)});
        if (!button) return false;
        button.focus();
        button.click();
        return true;
      })()`);
      if (!clicked) throw new Error("obligations answer button not found: " + target.answer_label);
      const { params: reply } = await savedReply;
      if (reply.responseStatusCode !== 200) throw new Error("Highbay did not save the obligation answer");
      await dt.send("Fetch.failRequest", { requestId: reply.requestId, errorReason: "ConnectionReset" }, tab.sessionId);
      await dt.send("Fetch.disable", {}, tab.sessionId);
      const recovery = `[...document.querySelectorAll('[data-obligation-answer] button')]
        .find((button) => button.textContent.trim() === 'Check saved answer')`;
      if ((await until(tab, `Boolean((${recovery}) && document.activeElement === (${recovery}))`)).timed_out) {
        throw new Error("the obligation with the lost reply did not focus its own saved-answer check");
      }
      if (input.capture_directory) {
        await captureBriefScreens(tab, input.capture_directory, "obligations-" + target.name + "-lost-reply", null);
      }
      await evaluate(tab, `(${recovery}).click(), true`);
      // The step unmounts once the saved receipt replaces it; waiting on the
      // rows themselves (not the button label, which the receipt also shows)
      // is the settled state.
      const settledWait = await until(tab, `document.querySelector(".answer-receipt") !== null &&
        document.querySelectorAll(".decision-stepper .ui-question-box").length === 0`);
      if (settledWait.timed_out) throw new Error("obligations step did not settle after answering: " + target.answer_label);
      if (submissions() !== priorSubmissions + 1) throw new Error("checking the saved obligation resubmitted the answer");
      const settled = await evaluate(tab, `(() => {
        const text = document.querySelector(".decision-stepper")?.textContent ?? "";
        return {
          boxes: document.querySelectorAll(".decision-stepper .ui-question-box").length,
          hasKeep: text.includes("Keep this example") || text.includes("Keep this behavior"),
        };
      })()`);
      const receipt = await evaluate(tab, 'document.querySelector(".answer-receipt").textContent');
      facts.obligations.answered.push({ name: target.name, boxes: settled.boxes, has_keep: settled.hasKeep, receipt });
      if (input.capture_directory) {
        await captureBriefScreens(tab, input.capture_directory, "obligations-" + target.name + "-answered", null);
      }
    }
    if (target.replace_proposal) {
      proposal.searchParams.delete("decision");
      proposal.searchParams.delete("revision");
      await checkAgreementNavigation(tab, proposal, target, false, undefined, true);
    }
  }
}

// checkActivityReceiptFit checks the narrowest Brief viewport even without
// screenshot capture. It measures the actual receipt and the other labels
// in the same role row, then restores the desktop viewport.
async function checkActivityReceiptFit(tab, expected) {
  await setViewport(tab, 320, 844, true);
  try {
    const clipped = await evaluate(tab, `(() => {
      if (innerWidth !== 320) return ["Expected 320px, got " + innerWidth + "px"];
      const line = document.querySelector(".workspace-activity-panel .activity-panel-line");
      const detail = line?.lastChild;
      if (!(detail instanceof Text) || !detail.textContent.includes(${JSON.stringify(expected)})) {
        return ["Missing collapsed receipt: " + line?.textContent];
      }
      const receipt = detail.textContent;
      const clipped = [];
      try {
        for (const sample of [receipt, "Message unread", "Agent not running"]) {
          detail.textContent = sample;
          if (line.scrollWidth > line.clientWidth + 1) clipped.push(innerWidth + "px: " + line.textContent);
        }
      } finally {
        detail.textContent = receipt;
      }
      return clipped;
    })()`);
    if (clipped.length > 0) throw new Error("Activity obscures the message receipt: " + clipped.join(", "));
  } finally {
    await setViewport(tab, 1440, 900);
  }
}

// checkAgreementNavigation follows the comparison link with the keyboard and
// returns to its exact question. A replacement proposal can render the same
// link, but it cannot claim focus from the previous revision.
async function checkAgreementNavigation(tab, proposal, target, focused, captureDirectory, replaceProposal = false) {
  await setViewport(tab, 390, 667, true);
  await navigate(tab, proposal.href);
  const comparison = 'document.querySelector("[data-agreement-comparison] a")';
  if ((await until(tab, `${comparison}?.textContent === "Read agreed design"`)).timed_out) {
    throw new Error("The comparison did not offer the agreed design");
  }
  if (!focused && !replaceProposal) {
    const tabs = await evaluate(tab, `(() => {
      const nav = document.querySelector('nav[aria-label="Design studio"]');
      const links = [...nav.querySelectorAll('a')];
      const doc = links.find(link => link.textContent === "Design doc");
      const documentRevision = new URL(doc.href).searchParams.get("revision");
      nav.style.fontSize = parseFloat(getComputedStyle(nav).fontSize) * 2 + "px";
      const bounds = nav.getBoundingClientRect();
      const fits = links.every(link => {
        const box = link.getBoundingClientRect();
        return box.left >= bounds.left - 1 && box.right <= bounds.right + 1;
      });
      nav.style.removeProperty("font-size");
      return { fits, documentRevision, selected: nav.querySelector('[aria-current="page"]')?.textContent };
    })()`);
    if (!tabs.fits || tabs.documentRevision !== target.revision || tabs.selected !== "Overview") {
      throw new Error("Studio tabs did not fit and stay on the shown revision: " + JSON.stringify(tabs));
    }
    await captureBriefScreens(tab, captureDirectory, "obligations-" + target.name + "-inline", null);
    await setViewport(tab, 390, 667, true);
  }
  await evaluate(tab, `${comparison}.focus(), true`);
  const enter = { key: "Enter", code: "Enter", windowsVirtualKeyCode: 13 };
  await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", ...enter }, tab.sessionId);
  await tab.dt.send("Input.dispatchKeyEvent", { type: "keyUp", ...enter }, tab.sessionId);
  const showsSavedAgreement = `(() => {
    const address = new URL(location.href);
    return address.searchParams.get("version") === "saved" &&
      address.searchParams.get("revision") === ${JSON.stringify(target.agreed_revision)} &&
      document.querySelector('main[data-view="inspect"][data-section="overview"]') !== null;
  })()`;
  if ((await until(tab, showsSavedAgreement)).timed_out) {
    throw new Error("The comparison did not open its exact saved agreement");
  }
  let replacementRevision;
  if (replaceProposal) {
    const response = await fetch(new URL("/__test/replace-agreement-proposal", proposal), { method: "POST" });
    replacementRevision = await response.text();
    if (!response.ok || !replacementRevision || replacementRevision === target.revision) {
      throw new Error("Could not publish the newer proposal: " + replacementRevision);
    }
  }
  await evaluate(tab, "history.back(), true");
  if (replacementRevision !== undefined) {
    const replaced = await until(tab, `location.href === ${JSON.stringify(proposal.href)} &&
      ${comparison} !== null && new URL(${comparison}.href).searchParams.get("revision") === ${JSON.stringify(target.agreed_revision)} &&
      [...document.querySelectorAll('nav[aria-label="Design studio"] a')].some(link =>
        link.textContent === "Design doc" && new URL(link.href).searchParams.get("revision") === ${JSON.stringify(replacementRevision)})`);
    if (replaced.timed_out) throw new Error("Back did not open the newer live proposal");
    if (await evaluate(tab, `document.activeElement === ${comparison}`)) {
      throw new Error("Back focused a comparison from a proposal the person had not opened");
    }
    return;
  }
  const returnedToComparison = `location.href === ${JSON.stringify(proposal.href)} &&
    ${comparison} !== null`;
  const focusedComparison = `${returnedToComparison} &&
    document.activeElement === ${comparison} && ${comparison}.getBoundingClientRect().top >= 0 &&
    ${comparison}.getBoundingClientRect().bottom <= window.innerHeight`;
  if ((await until(tab, focusedComparison)).timed_out) {
    throw new Error("Back did not restore the visible comparison link and its focus");
  }
  if (!focused) {
    await evaluate(tab, "history.forward(), true");
    if ((await until(tab, showsSavedAgreement)).timed_out) {
      throw new Error("Forward did not reopen the exact saved agreement");
    }
    await evaluate(tab, "history.back(), true");
    if ((await until(tab, focusedComparison)).timed_out) {
      throw new Error("Back after Forward lost the comparison's focus");
    }
    const designDoc = `document.querySelector('nav[aria-label="Design studio"] a[href*="view=document"]')`;
    await evaluate(tab, `${designDoc}.click(), true`);
    if ((await until(tab, `document.querySelector('main[data-view="inspect"][data-section="document"]') !== null`)).timed_out) {
      throw new Error("The Design doc tab did not open the proposal's document");
    }
    await evaluate(tab, "history.back(), true");
    if ((await until(tab, `${returnedToComparison} && document.activeElement === ${designDoc}`)).timed_out) {
      throw new Error("Back from the Design doc tab did not restore focus on that tab");
    }
    if (await evaluate(tab, `history.state?.comparisonRevision !== undefined`)) {
      throw new Error("Opening Design doc reused the comparison link's history marker");
    }
  }
  await setViewport(tab, 1440, 900);
}

async function captureBriefScreens(tab, directory, name, prepare, viewports = BRIEF_VIEWPORTS) {
  if (!directory) return;
  fs.mkdirSync(directory, { recursive: true });
  for (const [width, height, viewport] of viewports) {
    await setViewport(tab, width, height, width <= 390);
    for (const theme of ["light", "dark"]) {
      await tab.dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: theme }] }, tab.sessionId);
      await prepare?.();
      await captureScreenshot(tab, directory + "/" + name + "-" + viewport + "-" + theme + ".png");
    }
  }
}

module.exports = { observe };

if (require.main === module) {
  main().catch((err) => {
    console.error((err && err.stack) || err);
    process.exit(1);
  });
}
