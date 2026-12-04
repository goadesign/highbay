// browser_harness.cjs drives a real Chromium-family browser through the
// DevTools protocol for internal/project/views_browser_test.go (build tag
// `browser`). It needs only Node's built-in WebSocket and zero npm packages.
"use strict";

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

function requestEntry(tab, requestId) {
  let entry = tab.byId.get(requestId);
  if (!entry) {
    entry = { id: requestId, method: "", url: "", type: "", page_headers: {}, sent_headers: null, status: 0, failure: "" };
    tab.byId.set(requestId, entry);
    tab.requests.push(entry);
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
  await tab.dt.send("Page.reload", {}, tab.sessionId);
  await loaded;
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
      "({ href: location.href, origin: location.origin, has_views_root: document.getElementById('highbay-checkpoint-root') !== null, text: (document.body ? document.body.innerText : '').slice(0, 300) })",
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

// STUDIO_READY is true once the page shows the Studio for what it read (not
// the frame that holds the page's parts until the Studio's first read).
const STUDIO_READY = "document.querySelector('#highbay-checkpoint-view[data-stage=\"studio\"] .studio[data-subject]') !== null";

// listedChanges opens the Studio's Workstreams drawer when it is closed and
// returns the IDs of the changes it lists, or null until it lists at least
// count of them.
function listedChanges(count) {
  return (
    "(() => { const button = document.querySelector('.studio-workstreams');" +
    " if (button && !document.querySelector('.studio-workstreams-drawer')) { button.click(); }" +
    " const rows = Array.from(document.querySelectorAll('.studio-workstreams-drawer .studio-change'), (el) => el.dataset.changeId);" +
    " return rows.length >= " +
    count +
    " ? rows : null; })()"
  );
}

// closeDrawer closes the Studio drawer open over the stage, as Escape does.
const CLOSE_DRAWER =
  "(() => { const drawer = document.querySelector('.studio-drawer'); if (drawer) { drawer.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true })); } return true; })()";

// runSessionAndSecurityScenario exercises CSP, same-origin headers, zero cookies,
// framing refusal, cross-origin refusal, vertical Story layout without overflow,
// live reload, restart sign-out, and deferred #link= reload.
async function runSessionAndSecurityScenario(dt, input, facts) {
  const views = await openTab(dt);
  await setViewport(views, 1280, 820, false);
  await navigate(views, input.origin + "/views#link=" + input.link);

  const listed = await until(views, listedChanges(input.change_ids.length));
  await evaluate(views, CLOSE_DRAWER);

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
      local_storage: localStorage.length,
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
      local_storage: pageFacts.local_storage,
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

  // The Studio for the story's change, opened from the Workstreams drawer:
  // measure zero horizontal overflow.
  const vBeforeStory = await evaluate(views, "window.__highbayViolations.length");
  await until(views, listedChanges(input.change_ids.length));
  await evaluate(
    views,
    `document.querySelector(${JSON.stringify('.studio-workstreams-drawer .studio-change[data-change-id="' + input.story_change_id + '"] .studio-change-open')})?.click(), true`
  );
  const storyReady = await until(
    views,
    `document.querySelector(${JSON.stringify('.studio[data-subject="' + input.story_change_id + '"]')}) !== null`
  );
  const storyMeasured = storyReady.timed_out
    ? { found: false, document_scroll_width: 0, viewport_width: 0, panes_right: 0, stage_right: 0 }
    : await evaluate(
        views,
        `(() => {
          const panes = document.querySelector(".studio-panes") || document.querySelector(".studio-stage");
          const stage = document.getElementById("highbay-checkpoint-view");
          return {
            found: true,
            document_scroll_width: document.documentElement.scrollWidth,
            viewport_width: document.documentElement.clientWidth,
            panes_right: panes.getBoundingClientRect().right,
            stage_right: stage.getBoundingClientRect().right
          };
        })()`
      );
  const vAfterStory = await evaluate(views, "window.__highbayViolations.slice(" + vBeforeStory + ")");
  facts.story = {
    ...storyMeasured,
    violations: vAfterStory,
  };

  // Responsive widths [1440, 1280, 960, 768, 375, 320]: measure zero horizontal overflow everywhere.
  facts.responsive = [];
  for (const width of [1440, 1280, 960, 768, 375, 320]) {
    await setViewport(views, width, 820, width < 1080);
    const measured = await evaluate(
      views,
      `({
        width: ${width},
        document_scroll_width: document.documentElement.scrollWidth,
        viewport_width: document.documentElement.clientWidth,
        mobile_tabs_visible: (() => {
          const el = document.querySelector(".studio-surfaces");
          return el !== null && getComputedStyle(el).display !== "none";
        })()
      })`
    );
    facts.responsive.push(measured);
  }
  await setViewport(views, 1280, 820, false);

  // Framing refusal check from another origin.
  const frameTab = await openTab(dt);
  await navigate(frameTab, input.same_site_origin + "/frame");
  await sleep(250);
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
    requests: frameTab.requests,
    console: frameTab.console,
  };
  await dt.send("Target.closeTarget", { targetId: frameTab.targetId });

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
    await dt.send("Target.closeTarget", { targetId: otherTab.targetId });
  }

  // Deferred #link= recovery in the same tab (clean reload vs dirty deferred reload).
  const mintLink = () =>
    fetch(input.origin + "/__test/link", { method: "POST" }).then((r) => r.text());
  const cleanLink = await mintLink();
  await evaluate(views, "window.__beforeCleanReload = true");
  const cleanReqStart = views.requests.length;
  const cleanLoaded = views.dt.waitForEvent(
    (m) => m.sessionId === views.sessionId && m.method === "Page.loadEventFired",
    "clean hashchange reload"
  );
  await evaluate(views, `location.hash = ${JSON.stringify("link=" + cleanLink)}, true`);
  await cleanLoaded;
  await until(views, STUDIO_READY);
  await settle(views, (r) => r.type === "Fetch", 3, isWait);
  const cleanReload = await evaluate(views, "!window.__beforeCleanReload");
  const cleanRequests = views.requests.slice(cleanReqStart);

  // Write words to the Architect and leave them unsent, then navigate to #link=<fresh>.
  await until(views, "document.getElementById('highbay-composer-input') !== null");
  await evaluate(
    views,
    `(() => {
      const inputEl = document.getElementById("highbay-composer-input");
      inputEl.focus();
      const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value").set;
      setter.call(inputEl, "Unsaved browser draft");
      inputEl.dispatchEvent(new Event("input", { bubbles: true }));
      inputEl.setSelectionRange(2, 9);
      return true;
    })()`
  );
  const deferredLink = await mintLink();
  const exchBeforeDefer = views.requests.filter((r) => r.method === "POST" && r.url.endsWith("/project/browser-session")).length;
  await evaluate(views, `location.hash = ${JSON.stringify("link=" + deferredLink)}, true`);
  const pendingShown = await until(views, "document.getElementById('highbay-pending-link') !== null && location.hash === ''");
  const exchAfterDefer = views.requests.filter((r) => r.method === "POST" && r.url.endsWith("/project/browser-session")).length;
  const draftPreserved = await evaluate(
    views,
    `(() => {
      const inputEl = document.getElementById("highbay-composer-input");
      return inputEl !== null && inputEl.value === "Unsaved browser draft" && document.activeElement === inputEl && inputEl.selectionStart === 2 && inputEl.selectionEnd === 9;
    })()`
  );

  // Discard and click Open link -> reloads and exchanges deferredLink once.
  await evaluate(views, "document.getElementById('highbay-discard-draft').click(), true");
  await until(views, "!document.getElementById('highbay-open-pending-link').disabled");
  const resReqStart = views.requests.length;
  const resolvedLoaded = views.dt.waitForEvent(
    (m) => m.sessionId === views.sessionId && m.method === "Page.loadEventFired",
    "resolved pending link reload"
  );
  await evaluate(views, "document.getElementById('highbay-open-pending-link').click(), true");
  await resolvedLoaded;
  await until(views, STUDIO_READY);
  await settle(views, (r) => r.type === "Fetch", 3, isWait);
  const resolvedRequests = views.requests.slice(resReqStart);

  // Reusing cleanLink in another tab is rejected as already used.
  const usedTab = await openTab(dt);
  await navigate(usedTab, input.origin + "/views#link=" + cleanLink);
  const usedReported = await until(usedTab, "document.getElementById('highbay-link-used') !== null");
  await dt.send("Target.closeTarget", { targetId: usedTab.targetId });

  facts.link_recovery = {
    clean_reload: cleanReload,
    clean_requests: cleanRequests,
    deferred: !pendingShown.timed_out,
    draft_preserved: draftPreserved,
    no_early_exchange: exchAfterDefer === exchBeforeDefer,
    resolved_reload: true,
    resolved_requests: resolvedRequests,
    used_link_reported: !usedReported.timed_out,
  };

  // Live reload, sibling tab session sharing, other-port isolation, and post-restart 401 sign-out.
  const liveReqStart = views.requests.length;
  await reload(views);
  const stayedSignedIn = await until(views, STUDIO_READY);
  await settle(views, (r) => r.type === "Fetch", 2, isWait);
  const liveRequests = views.requests.slice(liveReqStart);

  const siblingTab = await openTab(dt);
  await navigate(siblingTab, input.origin + "/views");
  const siblingSignedIn = await until(siblingTab, STUDIO_READY);
  await dt.send("Target.closeTarget", { targetId: siblingTab.targetId });

  const otherPortTab = await openTab(dt);
  await navigate(otherPortTab, input.same_site_origin + "/blank");
  const otherPortStorage = await evaluate(otherPortTab, "localStorage.length");
  await dt.send("Target.closeTarget", { targetId: otherPortTab.targetId });

  await fetch(input.origin + "/__test/restart", { method: "POST" });
  const restartReqStart = views.requests.length;
  await reload(views);
  const signedOut = await until(views, "document.getElementById('highbay-signed-out') !== null");
  await settle(views, (r) => r.url.endsWith("/project/browser-session"), 1);
  const postRestartInfo = await evaluate(
    views,
    `({
      href: location.href,
      storage: localStorage.length,
      text: document.getElementById("highbay-signed-out")?.innerText || ""
    })`
  );
  const pageRequests = views.requests.slice(restartReqStart);
  const dataReqStart = views.requests.length;
  const dataStatus = await evaluate(
    views,
    `fetch(${JSON.stringify(input.origin + "/changes")}).then((r) => r.status, (e) => e.message)`
  );
  await settle(views, () => true, dataReqStart + 1);

  facts.reload = {
    stayed_signed_in: !stayedSignedIn.timed_out,
    sibling_signed_in: !siblingSignedIn.timed_out,
    other_port_storage: otherPortStorage,
    live_requests: liveRequests,
    signed_out_text: postRestartInfo.text,
    signed_out_timed_out: signedOut.timed_out,
    post_restart_storage: postRestartInfo.storage,
    href: postRestartInfo.href,
    page_requests: pageRequests,
    data_request_status: dataStatus,
    data_request: views.requests.slice(dataReqStart),
  };

  await dt.send("Target.closeTarget", { targetId: views.targetId });
}

// runStudioLayoutAndTerminalScenario verifies the Studio's welcome, at
// 1280x820 the first question to settle in the initial viewport and an
// Architect message log >= 60% of the conversation's height, at 375x800 the
// Studio's surface tabs and touch targets, dark/light screenshots, and the
// live WebSocket TerminalDrawer opened from the Team rail with
// Ctrl+Shift+Escape focus escape.
async function runStudioLayoutAndTerminalScenario(dt, input, facts) {
  const tab = await openTab(dt);
  await setViewport(tab, 1280, 820, false);
  await navigate(tab, input.origin + "/views#link=" + input.link);
  await until(tab, "document.querySelector('.studio-welcome') !== null");

  // On a phone, the welcome's bar has no button: the page's menu still
  // keeps the bar's right edge.
  await setViewport(tab, 375, 800, true);
  const welcomePhone = await evaluate(
    tab,
    `(async () => {
      await new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
      const bar = document.querySelector(".studio-bar");
      const summary = document.querySelector("#highbay-more-menu summary");
      if (bar === null || summary === null) {
        return { without_primary: false, menu_flush_right: false };
      }
      const edge = bar.getBoundingClientRect().right - parseFloat(getComputedStyle(bar).paddingRight);
      return {
        without_primary: document.querySelector(".studio-primary") === null,
        menu_flush_right: Math.abs(summary.getBoundingClientRect().right - edge) <= 2
      };
    })()`
  );
  await setViewport(tab, 1280, 820, false);

  if (input.capture_directory) {
    // Before this, the scheme is the machine's own, which may be dark. Each
    // capture also asks for reduced motion, which makes the page's color
    // transitions instant, so that a capture never lands mid-way between
    // the two schemes.
    await tab.dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "light" }, { name: "prefers-reduced-motion", value: "reduce" }] }, tab.sessionId);
    await sleep(40);
    await captureScreenshot(tab, path.join(input.capture_directory, "welcome-desktop-light.png"));
    await tab.dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "dark" }, { name: "prefers-reduced-motion", value: "reduce" }] }, tab.sessionId);
    await sleep(40);
    await captureScreenshot(tab, path.join(input.capture_directory, "welcome-desktop-dark.png"));
    await setViewport(tab, 375, 800, true);
    await captureScreenshot(tab, path.join(tab.targetId ? input.capture_directory : "", "welcome-phone-dark.png"));
    await tab.dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "light" }, { name: "prefers-reduced-motion", value: "reduce" }] }, tab.sessionId);
    await sleep(40);
    await captureScreenshot(tab, path.join(input.capture_directory, "welcome-phone-light.png"));
    await setViewport(tab, 1280, 820, false);
  }

  // Propose the first Change Card as the Architect while the page watches.
  if (input.onboarding) {
    const res = await fetch(input.origin + "/changes/propose", {
      method: "POST",
      headers: {
        "Content-Type": "application/json",
        Accept: "application/json",
        Authorization: "Bearer " + input.onboarding.guide,
      },
      body: JSON.stringify(input.onboarding.proposal),
    });
    if (!res.ok) {
      throw new Error("proposing onboarding change failed: " + res.status);
    }
  }

  // The only change opens by itself; a notice above the design says its
  // question of the earlier card format.
  await until(tab, "document.querySelector('.studio-questions-notice li') !== null && " + STUDIO_READY);
  await sleep(80);

  // Measure 1280x820 desktop geometry: 2-column Studio, first open question inside
  // initial 820px viewport without scroll, and Architect chat feed >= 60% of rail height.
  const desktopGeometry = await evaluate(
    tab,
    `(() => {
      const qCard = document.querySelector(".studio-questions-notice li");
      const qRect = qCard ? qCard.getBoundingClientRect() : null;
      const rail = document.getElementById("highbay-conversation-panel");
      const feed = document.getElementById("highbay-conversation-messages");
      const railRect = rail ? rail.getBoundingClientRect() : null;
      const feedRect = feed ? feed.getBoundingClientRect() : null;
      const primaryButtons = document.querySelectorAll("button.shadcn-btn-primary").length;
      return {
        viewport_width: document.documentElement.clientWidth,
        viewport_height: window.innerHeight,
        document_scroll_width: document.documentElement.scrollWidth,
        question_visible_in_initial_viewport: qRect !== null && qRect.top >= 0 && qRect.bottom <= window.innerHeight,
        question_bottom: qRect ? Math.round(qRect.bottom) : 0,
        rail_height: railRect ? Math.round(railRect.height) : 0,
        feed_height: feedRect ? Math.round(feedRect.height) : 0,
        feed_share: railRect && railRect.height > 0 && feedRect ? feedRect.height / railRect.height : 0,
        primary_button_count: primaryButtons,
        composer_right: Math.round(document.getElementById("highbay-composer-form")?.getBoundingClientRect().right ?? 0),
        rail_right: Math.round(document.querySelector(".studio-rail")?.getBoundingClientRect().right ?? 0),
        terminal_beside_name: (() => {
          const name = document.querySelector('.studio-role[data-role="guide"] .studio-role-name');
          const button = document.querySelector('.studio-role[data-role="guide"] .studio-role-terminal');
          return name !== null && button !== null && Math.abs(name.getBoundingClientRect().top - button.getBoundingClientRect().top) < 12;
        })()
      };
    })()`
  );

  // A rail the user widened still collapses to its strip of agents, from
  // the button on its edge.
  const railCollapse = await evaluate(
    tab,
    `(async () => {
      const frames = () => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
      const resizer = document.getElementById("highbay-conversation-resizer");
      const toggle = document.querySelector(".studio-rail-toggle");
      if (resizer === null || toggle === null) {
        return { widened: false, collapsed_width: -1, toggle_found: false };
      }
      // The button lies over the conversation's own edge, which drags the
      // rail's width: the browser finds the button at both of its sides.
      const box = toggle.getBoundingClientRect();
      const found = [box.left + 2, box.right - 2].every((x) => {
        const hit = document.elementFromPoint(x, box.top + box.height / 2);
        return hit !== null && toggle.contains(hit);
      });
      for (let step = 0; step < 4; step++) {
        resizer.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowLeft", bubbles: true, cancelable: true }));
      }
      await frames();
      const widened = document.querySelector(".studio").style.getPropertyValue("--studio-rail-custom-width") !== "";
      toggle.click();
      await frames();
      const collapsed = document.querySelector(".studio-rail").getBoundingClientRect().width;
      document.querySelector(".studio-rail-toggle").click();
      await frames();
      document.getElementById("highbay-conversation-resizer")?.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true })
      );
      await frames();
      return { widened, collapsed_width: Math.round(collapsed), toggle_found: found };
    })()`
  );
  desktopGeometry.rail_widened = railCollapse.widened;
  desktopGeometry.collapsed_rail_width = railCollapse.collapsed_width;
  desktopGeometry.rail_toggle_found = railCollapse.toggle_found;

  if (input.capture_directory) {
    await captureScreenshot(tab, path.join(input.capture_directory, "agree-desktop-light.png"));
    await tab.dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "dark" }, { name: "prefers-reduced-motion", value: "reduce" }] }, tab.sessionId);
    await sleep(40);
    await captureScreenshot(tab, path.join(input.capture_directory, "agree-desktop-dark.png"));
    await setViewport(tab, 375, 800, true);
    await captureScreenshot(tab, path.join(input.capture_directory, "agree-phone-dark.png"));
    await tab.dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "light" }, { name: "prefers-reduced-motion", value: "reduce" }] }, tab.sessionId);
    await sleep(40);
    await captureScreenshot(tab, path.join(input.capture_directory, "agree-phone-light.png"));
  } else {
    await setViewport(tab, 375, 800, true);
  }

  // Measure 375x800 phone surface tabs and touch targets.
  const phoneGeometry = await evaluate(
    tab,
    `(async () => {
      const frames = () => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)));
      const tabs = Array.from(document.querySelectorAll(".studio-surface-tab"));
      const named = (label) => tabs.find((button) => button.textContent.startsWith(label));
      const tabWork = named("Design");
      const tabArch = named("Chat & team");
      const tabAgents = named("Terminals");
      const minTabHeight = Math.min(
        tabWork?.getBoundingClientRect().height || 0,
        tabArch?.getBoundingClientRect().height || 0,
        tabAgents?.getBoundingClientRect().height || 0
      );
      tabArch?.click();
      await frames();
      const archVisible = document.getElementById("highbay-conversation-panel")?.getBoundingClientRect().height > 200;
      tabWork?.click();
      await frames();
      // The page's menu keeps the bar's first row, at its right, and its
      // popover opens inside the screen.
      const menu = document.getElementById("highbay-more-menu");
      const identity = document.querySelector(".studio-bar-identity");
      const menuRect = menu?.querySelector("summary")?.getBoundingClientRect();
      const identityRect = identity?.getBoundingClientRect();
      let popoverInside = false;
      if (menu) {
        menu.open = true;
        await frames();
        const popover = menu.querySelector(".highbay-more-popover")?.getBoundingClientRect();
        popoverInside = popover !== undefined && popover.left >= 0 && popover.right <= document.documentElement.clientWidth + 1;
        menu.open = false;
        await frames();
      }
      return {
        document_scroll_width: document.documentElement.scrollWidth,
        viewport_width: document.documentElement.clientWidth,
        min_tab_height: Math.round(minTabHeight),
        architect_tab_switched: Boolean(archVisible),
        menu_in_first_row:
          menuRect !== undefined && identityRect !== undefined && Math.abs(menuRect.top - identityRect.top) < 16 && menuRect.left > identityRect.right,
        menu_popover_inside: popoverInside,
        workstreams_width: Math.round(document.querySelector(".studio-workstreams")?.getBoundingClientRect().width ?? 0)
      };
    })()`
  );

  await setViewport(tab, 1280, 820, false);

  // Verify end-to-end composer attachment privacy against real project.Server +
  // real Chromium soft-wrap ArrowUp line navigation vs. first-line history recall (#255.2 & #254).
  await evaluate(
    tab,
    `(() => {
      const fileInput = document.getElementById("highbay-composer-file-input");
      const envFile = new File(["SECRET_TOKEN=never-inline-in-chorus\\n"], ".env", { type: "text/plain" });
      const dt = new DataTransfer();
      dt.items.add(envFile);
      fileInput.files = dt.files;
      fileInput.dispatchEvent(new Event("change", { bubbles: true }));
      const input = document.getElementById("highbay-composer-input");
      const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value").set;
      setter.call(input, "Audit production env handling");
      input.dispatchEvent(new Event("input", { bubbles: true }));
      return true;
    })()`
  );
  await until(
    tab,
    `document.querySelector('.highbay-composer-attachment-chip[data-attachment-name=".env"]') !== null && !document.getElementById("highbay-composer-send").disabled`
  );
  await evaluate(tab, `document.getElementById("highbay-composer-send").click(), true`);
  await until(
    tab,
    `(document.getElementById("highbay-conversation-messages")?.innerText || "").includes("Audit production env handling") && document.querySelector(".highbay-attachment-pill") !== null`
  );
  const softWrapText =
    "This is a deliberately long single-paragraph draft without any hard newline characters so Chromium soft-wraps it across at least three visual lines inside the Studio conversation composer box while the user edits.";
  await evaluate(
    tab,
    `(() => {
      const input = document.getElementById("highbay-composer-input");
      const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value").set;
      setter.call(input, ${JSON.stringify(softWrapText)});
      input.dispatchEvent(new Event("input", { bubbles: true }));
      input.focus();
      input.setSelectionRange(input.value.length, input.value.length);
      return true;
    })()`
  );
  await sleep(40);
  await tab.dt.send(
    "Input.dispatchKeyEvent",
    { type: "rawKeyDown", key: "ArrowUp", code: "ArrowUp", windowsVirtualKeyCode: 38 },
    tab.sessionId
  );
  await tab.dt.send(
    "Input.dispatchKeyEvent",
    { type: "keyUp", key: "ArrowUp", code: "ArrowUp", windowsVirtualKeyCode: 38 },
    tab.sessionId
  );
  await sleep(40);
  const afterWrappedArrowUp = await evaluate(
    tab,
    `(() => {
      const input = document.getElementById("highbay-composer-input");
      return {
        value: input.value,
        selection_start: input.selectionStart,
        history_open: document.getElementById("highbay-composer-history-hint") !== null
      };
    })()`
  );
  await evaluate(
    tab,
    `(() => {
      const input = document.getElementById("highbay-composer-input");
      input.focus();
      input.setSelectionRange(0, 0);
      return true;
    })()`
  );
  await tab.dt.send(
    "Input.dispatchKeyEvent",
    { type: "rawKeyDown", key: "ArrowUp", code: "ArrowUp", windowsVirtualKeyCode: 38 },
    tab.sessionId
  );
  await tab.dt.send(
    "Input.dispatchKeyEvent",
    { type: "keyUp", key: "ArrowUp", code: "ArrowUp", windowsVirtualKeyCode: 38 },
    tab.sessionId
  );
  await sleep(40);
  const composerFacts = await evaluate(
    tab,
    `(() => {
      const input = document.getElementById("highbay-composer-input");
      const bodyText = document.body ? document.body.innerText : "";
      const pillText = document.querySelector(".highbay-attachment-pill")?.innerText || "";
      return {
        attachment_pill_rendered: pillText.includes(".env"),
        leaked_secret_in_dom: bodyText.includes("never-inline-in-chorus"),
        preserved_soft_wrap_draft: ${JSON.stringify(afterWrappedArrowUp.value === softWrapText && !afterWrappedArrowUp.history_open)},
        caret_moved_up_in_wrap: ${JSON.stringify(afterWrappedArrowUp.selection_start < softWrapText.length)},
        recalled_on_first_line: input.value === "Audit production env handling"
      };
    })()`
  );
  // Restore clean composer state before opening terminal drawer.
  await evaluate(
    tab,
    `(() => {
      const input = document.getElementById("highbay-composer-input");
      const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value").set;
      setter.call(input, "");
      input.dispatchEvent(new Event("input", { bubbles: true }));
      return true;
    })()`
  );

  // If terminal WebSocket fixture is active, open Architect terminal, verify PTY
  // output arrives, controls fit inside viewport, and Ctrl+Shift+Escape escapes focus.
  let terminalFacts = null;
  if (input.terminal_ws) {
    await evaluate(tab, "document.querySelector('.studio-role[data-role=\"guide\"] .studio-role-terminal')?.click(), true");
    const connected = await until(
      tab,
      "document.querySelector('.highbay-terminal-pane[data-role=\"guide\"][data-status=\"connected\"]') !== null"
    );
    await until(
      tab,
      "(document.getElementById('highbay-terminal-host-guide')?.innerText || '').includes('STUDIO-PTY-READY')"
    );
    if (input.capture_directory) {
      await captureScreenshot(tab, path.join(input.capture_directory, "terminal-desktop-light.png"));
      await tab.dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "dark" }, { name: "prefers-reduced-motion", value: "reduce" }] }, tab.sessionId);
      await sleep(40);
      await captureScreenshot(tab, path.join(input.capture_directory, "terminal-desktop-dark.png"));
      await tab.dt.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "light" }, { name: "prefers-reduced-motion", value: "reduce" }] }, tab.sessionId);
    }
    await evaluate(tab, "document.querySelector('#highbay-terminal-host-guide .xterm-helper-textarea')?.focus(), true");
    await tab.dt.send(
      "Input.dispatchKeyEvent",
      {
        type: "rawKeyDown",
        key: "Escape",
        code: "Escape",
        windowsVirtualKeyCode: 27,
        modifiers: 2 | 8, // Ctrl (2) + Shift (8)
      },
      tab.sessionId
    );
    await tab.dt.send(
      "Input.dispatchKeyEvent",
      { type: "keyUp", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27 },
      tab.sessionId
    );
    terminalFacts = await evaluate(
      tab,
      `(() => {
        const drawer = document.getElementById("highbay-terminal-drawer");
        const rect = drawer ? drawer.getBoundingClientRect() : null;
        return {
          connected: ${!connected.timed_out},
          rendered_output: (document.getElementById("highbay-terminal-host-guide")?.innerText || "").includes("STUDIO-PTY-READY"),
          fits_viewport: rect !== null && rect.bottom <= window.innerHeight + 1 && rect.right <= document.documentElement.clientWidth + 1,
          has_resize_sash: document.getElementById("highbay-terminal-resize")?.getAttribute("role") === "separator",
          has_interrupt: document.getElementById("highbay-terminal-interrupt") !== null,
          has_restart: document.getElementById("highbay-terminal-restart") !== null,
          has_stop: document.getElementById("highbay-terminal-stop") !== null,
          escaped_focus_id: document.activeElement?.id || ""
        };
      })()`
    );
    // Narrower than the drawer needs for them, its resize handle and Split
    // toggle hide.
    await setViewport(tab, 1000, 820, false);
    terminalFacts.narrow_hides_resize = await evaluate(
      tab,
      "(() => { const sash = document.getElementById('highbay-terminal-resize'); return sash !== null && getComputedStyle(sash).display === 'none'; })()"
    );
    await setViewport(tab, 1280, 820, false);
    await evaluate(tab, "document.querySelector('.studio-role[data-role=\"guide\"] .studio-role-terminal')?.click(), true");
    const closedToggle = await until(tab, "document.getElementById('highbay-terminal-drawer') === null");
    terminalFacts.toggled_closed = !closedToggle.timed_out;
  }

  facts.studio = {
    desktop: desktopGeometry,
    phone: { ...phoneGeometry, welcome_without_primary: welcomePhone.without_primary, welcome_menu_flush_right: welcomePhone.menu_flush_right },
    composer: composerFacts,
    terminal: terminalFacts,
  };

  await dt.send("Target.closeTarget", { targetId: tab.targetId });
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
    if (input.studio_layout) {
      await runStudioLayoutAndTerminalScenario(dt, input, facts);
    } else {
      await runSessionAndSecurityScenario(dt, input, facts);
    }
    process.stdout.write(JSON.stringify(facts));
  } finally {
    dt.close();
  }
}

// The Studio frame harness (studio_frame_harness.cjs) drives the browser with
// the same DevTools helpers; the scenarios above run only when this file is
// the script node was started with.
module.exports = { DevTools, openTab, openWindow, navigate, evaluate, setViewport, captureScreenshot };

if (require.main === module) {
  main().catch((err) => {
    console.error((err && err.stack) || err);
    process.exit(1);
  });
}
