// ux_scenario_harness.cjs drives a real Chromium-family browser through the
// DevTools protocol against a live Highbay uxplayer server. It steps through
// scripted real-server scenarios, synchronizes every unchanged-route update to
// Highbay's real wait_for_changes digest barrier (failing loudly if the page
// stops applying updates), measures desktop and phone geometry in light theme,
// captures light/dark filmstrips across viewports, and records layout-stability
// (CLS + horizontal/vertical/missing anchor diffs), per-worker checklist
// continuity, calm-time, leaked-plumbing, diagram-scale, and CSP facts.
// Requires Node 22+ built-in WebSocket and fetch; zero npm dependencies.
"use strict";

const fs = require("node:fs");
const path = require("node:path");
const buildHeadingCases = require("./build_heading_cases.cjs");

const STEP_TIMEOUT_MS = 20000;
const POLL_MS = 40;

const DEFAULT_VIEWPORTS = [
  { name: "desktop", width: 1440, height: 900, mobile: false },
  { name: "phone", width: 390, height: 844, mobile: true },
  { name: "wide", width: 1920, height: 1080, mobile: false },
  { name: "laptop", width: 1280, height: 820, mobile: false },
  { name: "phone-se", width: 390, height: 667, mobile: true },
];

const DEFAULT_THEMES = ["light", "dark"];
// DESIGN_CHECK_STAGES names each stage of Highbay's check of the Architect's
// draft. A scenario's check can be in any of them when the page reads it.
const DESIGN_CHECK_STAGES = [
  "Reading the draft", "Compiling the design", "Generating code from the design",
  "Finding each service’s code", "Finishing the check",
];
// runningDesignCheck reports whether the text names Highbay and then the stage
// its check is in, as the collapsed row does ("Highbay · stage").
const runningDesignCheck = (text) => `(${JSON.stringify(DESIGN_CHECK_STAGES)}
  .some((stage) => (${text} ?? "").replace(/[\\s·]+/g, " ").includes("Highbay " + stage)))`;

// BOOTSTRAP_COLLECTORS records CSP violations and real browser LayoutShift
// entries from document start so every live transition has objective CLS data.
const BOOTSTRAP_COLLECTORS =
  "(" +
  function initCollectors() {
    const violations = [];
    const shifts = [];
    Object.defineProperty(window, "__highbayViolations", { value: violations });
    Object.defineProperty(window, "__highbayLayoutShifts", { value: shifts });
    document.addEventListener("securitypolicyviolation", (event) => {
      violations.push({
        effective_directive: event.effectiveDirective,
        violated_directive: event.violatedDirective,
        blocked_uri: event.blockedURI,
        disposition: event.disposition,
        source_file: event.sourceFile,
      });
    });
    // stageShift scores the page boxes that moved in one frame the way the
    // Layout Instability specification scores the whole frame: the share of
    // the viewport they cover before and after, times their largest move as
    // a share of the viewport's longer side.
    const stageShift = (moved) => {
      const width = innerWidth;
      const height = innerHeight;
      const rects = moved.flatMap(({ previousRect, currentRect }) => [previousRect, currentRect])
        .map((rect) => [Math.max(0, rect.left), Math.min(width, rect.right), Math.max(0, rect.top), Math.min(height, rect.bottom)])
        .filter(([left, right, top, bottom]) => right > left && bottom > top);
      const edges = [...new Set(rects.flatMap(([left, right]) => [left, right]))].sort((a, b) => a - b);
      let area = 0;
      for (let index = 0; index + 1 < edges.length; index++) {
        const spans = rects.filter(([left, right]) => left <= edges[index] && right >= edges[index + 1])
          .map(([, , top, bottom]) => [top, bottom]).sort((a, b) => a[0] - b[0]);
        let covered = 0;
        let end = -Infinity;
        for (const [top, bottom] of spans) {
          if (bottom > end) {
            covered += bottom - Math.max(top, end);
            end = bottom;
          }
        }
        area += covered * (edges[index + 1] - edges[index]);
      }
      const distance = Math.max(...moved.map(({ previousRect, currentRect }) =>
        Math.max(Math.abs(currentRect.x - previousRect.x), Math.abs(currentRect.y - previousRect.y))));
      return (area / (width * height)) * (distance / Math.max(width, height));
    };
    if (typeof PerformanceObserver === "function") {
      try {
        const recordShifts = (entries) => {
          for (const entry of entries) {
            if (!entry.hadRecentInput) {
              const sources = entry.sources || [];
              const page = sources.filter(({ node }) =>
                !(node instanceof Element ? node : node?.parentElement)?.closest(".workspace-activity-panel"));
              // The closed Agents box and the page often change in the same
              // frame, since both show the same update. The box's own moves
              // never count as the page's: a frame that moved both scores the
              // page's sources alone. Chrome names at most five sources, so a
              // page box beyond them goes unscored in such a frame.
              const stageValue = page.length === sources.length ? entry.value || 0
                : page.length === 0 ? 0 : stageShift(page);
              // Each source names its element, how far it moved on each axis,
              // and its visible size before and after, so a reported shift says
              // what moved without a rerun.
              shifts.push({
                value: entry.value || 0,
                stage_value: stageValue,
                start_time: entry.startTime || 0,
                viewport: innerWidth + "×" + innerHeight,
                sources: sources.map(({ node, previousRect, currentRect }) => {
                  const moveX = Math.round(currentRect.x - previousRect.x);
                  const moveY = Math.round(currentRect.y - previousRect.y);
                  const size = (rect) => Math.round(rect.width) + "×" + Math.round(rect.height);
                  const element = node instanceof Element ? node : node?.parentElement;
                  const activity = element?.closest("[data-activity-role]")?.querySelector(".activity-panel-role-title strong");
                  const className = typeof node?.className === "string" ? node.className : node?.getAttribute?.("class") ?? "";
                  return node?.nodeName + "." + className + (moveX === 0 ? "" : " Δx=" + moveX) + (moveY === 0 ? "" : " Δy=" + moveY) +
                    " " + size(previousRect) + "→" + size(currentRect) +
                    (activity === null || activity === undefined ? "" : " (" + activity.textContent.trim() + ")");
                }),
              });
            }
          }
        };
        const observer = new PerformanceObserver((list) => recordShifts(list.getEntries()));
        observer.observe({ type: "layout-shift", buffered: true });
        Object.defineProperty(window, "__highbayDrainLayoutShifts", {
          value: () => recordShifts(observer.takeRecords()),
        });
      } catch {
        // LayoutShift entry type unavailable in this browser build.
      }
    }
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

async function openTab(dt, browserContextId) {
  const { targetId } = await dt.send("Target.createTarget", { url: "about:blank", browserContextId });
  const { sessionId } = await dt.send("Target.attachToTarget", { targetId, flatten: true });
  const tab = {
    dt,
    targetId,
    sessionId,
    console: [],
    exceptions: [],
    lastWaitSince: "",
    sentMessageRequests: 0,
    lastTeamReplyTo: undefined,
    // The last team message POST's request ID, and how the server answered it:
    // its HTTP status, or Chrome's network error when no response arrived.
    lastTeamRequestId: undefined,
    lastTeamStatus: undefined,
    lastTeamFailure: undefined,
    decisionAnswerRequests: 0,
    answerEditRequests: 0,
    terminalLineRequests: 0,
    allCSPViolations: [],
    seenCSPKeys: new Set(),
  };
  dt.on((message) => {
    if (message.sessionId !== sessionId) {
      return;
    }
    if (message.method === "Network.requestWillBeSent") {
      try {
        const u = new URL(message.params.request.url);
        if (u.pathname === "/change-updates") {
          const since = u.searchParams.get("since") || "";
          if (since) {
            tab.lastWaitSince = since;
          }
        } else if (
          u.pathname === "/team/messages" &&
          String(message.params.request.method || "").toUpperCase() === "POST"
        ) {
          tab.sentMessageRequests++;
          tab.lastTeamReplyTo = JSON.parse(message.params.request.postData || "{}").reply_to;
          tab.lastTeamRequestId = message.params.requestId;
          tab.lastTeamStatus = undefined;
          tab.lastTeamFailure = undefined;
        } else if (u.pathname.endsWith("/decisions/answers") && message.params.request.method === "POST") {
          tab.decisionAnswerRequests++;
        } else if (u.pathname.includes("/design-updates/") && u.pathname.endsWith("/answer") && message.params.request.method === "POST") {
          tab.answerEditRequests++;
        } else if (u.pathname.startsWith("/team/agents/") && u.pathname.endsWith("/terminal-output")) {
          tab.terminalLineRequests++;
        }
      } catch {
        // Non-HTTP URL.
      }
      return;
    }
    if (message.method === "Network.responseReceived" && message.params.requestId === tab.lastTeamRequestId) {
      tab.lastTeamStatus = message.params.response.status;
      return;
    }
    if (message.method === "Network.loadingFailed" && message.params.requestId === tab.lastTeamRequestId) {
      tab.lastTeamFailure = message.params.errorText;
      return;
    }
    if (message.method === "Runtime.consoleAPICalled" && message.params.type === "error") {
      tab.console.push(
        message.params.args.map((arg) => (arg.value !== undefined ? String(arg.value) : arg.description)).join(" ")
      );
    }
    if (message.method === "Runtime.exceptionThrown") {
      const d = message.params.exceptionDetails;
      tab.exceptions.push((d.exception && d.exception.description) || d.text || "uncaught exception");
    }
  });
  await dt.send("Page.enable", {}, sessionId);
  await dt.send("Page.addScriptToEvaluateOnNewDocument", { source: BOOTSTRAP_COLLECTORS }, sessionId);
  await dt.send("Network.enable", { maxPostDataSize: 16 * 1024 }, sessionId);
  await dt.send("Runtime.enable", {}, sessionId);
  await dt.send("Log.enable", {}, sessionId);
  return tab;
}

async function closeTab(tab) {
  await tab.dt.send("Target.closeTarget", { targetId: tab.targetId });
}

async function navigate(tab, url) {
  // Drain any CSP violations accumulated on the outgoing document before loading.
  try {
    await drainCSPViolations(tab);
  } catch {
    // Initial about:blank may not have collector installed yet.
  }
  tab.lastWaitSince = "";
  let unsubscribe;
  const loaded = new Promise(resolve => {
    unsubscribe = tab.dt.on((message) => {
      if (message.sessionId === tab.sessionId && message.method === "Page.loadEventFired") resolve();
    });
  });
  const page = new URL(url).pathname;
  try {
    const result = await tab.dt.send("Page.navigate", { url }, tab.sessionId);
    if (result.errorText) throw new Error(`navigating to ${page} failed: ${result.errorText}`);
    if (result.loaderId !== undefined) await withDeadline(loaded, "loading " + page);
    else await waitForPaint(tab);
  } finally {
    unsubscribe();
  }
}

// evaluate returns a serializable browser value. Keep DOM elements in the page
// and return a boolean or the fields the test needs.
async function evaluate(tab, expression) {
  const { result, exceptionDetails } = await tab.dt.send(
    "Runtime.evaluate",
    { expression, returnByValue: true, awaitPromise: true },
    tab.sessionId
  );
  if (exceptionDetails) {
    throw new Error(
      "page evaluation failed: " +
        ((exceptionDetails.exception && exceptionDetails.exception.description) || exceptionDetails.text)
    );
  }
  return result.value;
}

async function until(tab, expression, timeoutMs = STEP_TIMEOUT_MS) {
  const deadline = Date.now() + timeoutMs;
  for (;;) {
    try {
      const value = await evaluate(tab, expression);
      if (value) {
        return { value, timed_out: false };
      }
    } catch {
      // Document may be navigating.
    }
    if (Date.now() > deadline) {
      return { value: null, timed_out: true };
    }
    await sleep(POLL_MS);
  }
}

async function waitForPaint(tab) {
  await evaluate(tab, "new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))");
}

// Wait for finite transitions before a still capture without waiting on live status indicators.
async function waitForFiniteAnimations(tab, animations, label) {
  const finite = `${animations}.filter(animation => animation.effect?.getTiming().iterations !== Infinity)`;
  const finished = await until(tab, `${finite}.every(animation => animation.playState === "finished")`, 10000);
  if (finished.timed_out) {
    const running = await evaluate(tab, `${finite}
      .filter(animation => animation.playState !== "finished")
      .map(animation => animation.id || animation.animationName || animation.transitionProperty || "animation")`);
    throw new Error(`${label}: animations still running at capture: ${JSON.stringify(running)}`);
  }
}

async function drainCSPViolations(tab) {
  const current = await evaluate(tab, "(window.__highbayViolations || []).slice()");
  for (const v of current || []) {
    const key = JSON.stringify(v);
    if (!tab.seenCSPKeys.has(key)) {
      tab.seenCSPKeys.add(key);
      tab.allCSPViolations.push(v);
    }
  }
  return current || [];
}

// waitForRenderedVersion blocks until Highbay's follow() loop starts
// GET /change-updates?since=<digest> matching the server's current
// workspace_version (proving refresh() awaited conversation/build/findings and
// called render()), then waits two animation frames for browser paint.
// Fails loudly on timeout so a broken live-update loop cannot pass silently.
async function waitForRenderedVersion(tab, origin, contextLabel, timeoutMs = 15000) {
  const deadline = Date.now() + timeoutMs;
  let latestState = null;
  for (;;) {
    latestState = await uxRequest(origin, "GET", "/__ux/state");
    const serverVersion = latestState.workspace_version || "";
    if (serverVersion !== "" && tab.lastWaitSince === serverVersion) {
      await waitForPaint(tab);
      return latestState;
    }
    if (Date.now() >= deadline) {
      throw new Error(
        `timed out waiting for page to render workspace version during ${contextLabel}: ` +
          `server workspace_version=${JSON.stringify(serverVersion)}, ` +
          `page latest wait_for_changes since=${JSON.stringify(tab.lastWaitSince)}`
      );
    }
    await sleep(60);
  }
}

async function setViewportAndTheme(tab, viewport, theme, motion) {
  await tab.dt.send(
    "Emulation.setDeviceMetricsOverride",
    { width: viewport.width, height: viewport.height, deviceScaleFactor: 1, mobile: Boolean(viewport.mobile) },
    tab.sessionId
  );
  const features = [{ name: "prefers-color-scheme", value: theme }];
  if (motion !== undefined) features.push({ name: "prefers-reduced-motion", value: motion });
  await tab.dt.send("Emulation.setEmulatedMedia", { features }, tab.sessionId);
  await waitForPaint(tab);
  await waitForPaint(tab);
}

async function capturePNG(tab, filePath) {
  fs.mkdirSync(path.dirname(filePath), { recursive: true });
  const { data } = await tab.dt.send("Page.captureScreenshot", { format: "png" }, tab.sessionId);
  fs.writeFileSync(filePath, Buffer.from(data, "base64"));
  return filePath;
}

async function uxRequest(origin, method, endpoint, body) {
  const init = { method, headers: { Accept: "application/json" } };
  if (body !== undefined) {
    init.headers["Content-Type"] = "application/json";
    init.body = JSON.stringify(body);
  }
  const resp = await fetch(origin + endpoint, init);
  const text = await resp.text();
  let parsed = null;
  if (text) {
    try {
      parsed = JSON.parse(text);
    } catch {
      parsed = null;
    }
  }
  if (!resp.ok) {
    const detail = parsed && typeof parsed.error === "string" ? parsed.error : text;
    const err = new Error(method + " " + endpoint + " failed (" + resp.status + "): " + detail);
    err.status = resp.status;
    err.awaitingInput = Boolean(parsed && parsed.awaiting_input === true);
    throw err;
  }
  return parsed !== null ? parsed : {};
}

// advanceStep advances one scenario milestone. When the server answers 409
// with awaiting_input=true (for example while an asynchronous browser click or
// server auto-resume finishes writing), it retries until timeoutMs and then
// fails with that exact message. Any other error fails immediately.
async function advanceStep(origin, contextLabel, timeoutMs = 15000) {
  const deadline = Date.now() + timeoutMs;
  for (;;) {
    try {
      return await uxRequest(origin, "POST", "/__ux/step");
    } catch (err) {
      if (err && err.status === 409 && err.awaitingInput === true) {
        if (Date.now() >= deadline) {
          throw new Error(`timed out waiting for pending action during ${contextLabel}: ${err.message}`);
        }
        await sleep(150);
        continue;
      }
      throw err;
    }
  }
}

// collectMetrics inspects the live rendered DOM in Chromium and returns objective
// geometry, per-worker checklist, failure, stopwatch, plumbing, diagram, and CSP facts.
async function collectMetrics(tab, shiftSince = null) {
  const cspNow = await drainCSPViolations(tab);
  const measured = await evaluate(
    tab,
    `(() => {
      const visible = (el) => {
        if (!el) return false;
        const style = getComputedStyle(el);
        if (style.display === "none" || style.visibility === "hidden" || style.opacity === "0") return false;
        const rect = el.getBoundingClientRect();
        return rect.width > 0 && rect.height > 0;
      };
      const clean = (s) => String(s || "").replace(/\\s+/g, " ").trim();

      // Anchor rectangles for key structural regions to detect vertical, horizontal,
      // and disappeared-anchor layout jumps across live updates.
      const anchorSelectors = [
        { key: "project_name", selector: ".workspace-where > a" },
        { key: "needs_you", selector: "#highbay-needs-you-toggle" },
        { key: "stage_stepper", selector: ".workspace-journey, [aria-label='Request stages'], [aria-label='Stages']" },
        { key: "stage_heading", selector: "main h1, .stage-lead h1, .workspace-stage h1" },
        { key: "design_tabs", selector: "main nav.overview-tabs" },
        { key: "build_pipeline", selector: ".build-pipeline, .build-stages, .build-list" },
        { key: "build_services", selector: ".build-services, .build-list" },
        { key: "acceptance_tests", selector: "[aria-label='Acceptance tests'], [data-build-stage='tests']" },
        { key: "verification_card", selector: "[aria-label='Verification status'], [data-build-stage='verify']" },
        { key: "first_worker_card", selector: ".build-services > li, .build-worker-card, .agent-work-card, .build-detail" },
        { key: "primary_action", selector: "main button[data-variant='primary'], main a[data-variant='primary']" },
      ];
      const anchors = {};
      for (const item of anchorSelectors) {
        const el = document.querySelector(item.selector);
        if (visible(el)) {
          const r = el.getBoundingClientRect();
          anchors[item.key] = {
            top: Math.round(r.top),
            left: Math.round(r.left),
            width: Math.round(r.width),
            height: Math.round(r.height),
            text: clean(el.textContent).slice(0, 80),
          };
        }
      }

      // The open Agents panel leaves a distinct stage scrollport. Keep a
      // record of any overlap or movement seen during a live update.
      const activityViolations = [];
      let activityPanel = null;
      const panelEl = document.querySelector("#highbay-agents[data-state=open]:not([hidden])");
      const panelAny = panelEl ?? document.querySelector(".workspace-activity-panel");
      const panelReservedNow = panelEl !== null;
      if (window.__highbayPanelReserved !== undefined && window.__highbayPanelReserved !== panelReservedNow) {
        window.__highbayPanelToggles = (window.__highbayPanelToggles || 0) + 1;
        window.__highbayActivityColumn = undefined;
      }
      window.__highbayPanelReserved = panelReservedNow;
      const mainEl = document.querySelector("#highbay-workspace-view > main");
      const settling = mainEl && typeof mainEl.getAnimations === "function" &&
        mainEl.getAnimations().some((animation) => animation.id === "live-item-position");
      if (panelAny && (panelEl || panelReservedNow)) {
        const presenceRect = panelAny.getBoundingClientRect();
        activityPanel = {
          left: Math.round(presenceRect.left), right: Math.round(presenceRect.right),
          top: Math.round(presenceRect.top), bottom: Math.round(presenceRect.bottom),
          reserved: panelReservedNow,
        };
      }
      if (panelEl && visible(panelEl) && !settling) {
        const pr = panelEl.getBoundingClientRect();
        const overlaps = (r) => r.left < pr.right && r.right > pr.left && r.top < pr.bottom && r.bottom > pr.top;
        const geom = " viewport=" + window.innerWidth + "x" + window.innerHeight +
          " panelLeft=" + Math.round(pr.left) + " panelTop=" + Math.round(pr.top);
        if (visible(mainEl)) {
          const mr = mainEl.getBoundingClientRect();
          // The panel sits below the stage, or at its right from 1360 px.
          const atRight = getComputedStyle(panelEl).getPropertyValue("--dock-place").trim() === "right";
          if (atRight && mr.right > pr.left + 1) {
            activityViolations.push("stage right edge " + Math.round(mr.right) +
              " crosses open Agents panel left edge " + Math.round(pr.left) + geom);
          } else if (!atRight && mr.bottom > pr.top + 1 && mr.top < pr.bottom) {
            activityViolations.push("stage bottom edge " + Math.round(mr.bottom) +
              " crosses open Agents panel top edge " + Math.round(pr.top) + geom);
          }
          const columnKey = window.innerWidth + "x" + window.innerHeight + "|" + location.pathname;
          const recorded = window.__highbayActivityColumn;
          if (recorded && recorded.key === columnKey &&
              (Math.abs(recorded.left - mr.left) > 1 || Math.abs(recorded.width - mr.width) > 1)) {
            activityViolations.push("stage column moved while Activity panel stayed open without a toggle");
          }
          window.__highbayActivityColumn = { key: columnKey, left: mr.left, width: mr.width };
        } else {
          window.__highbayActivityColumn = undefined;
        }
        // Intersect with the stage's own box first: an element scrolled out of
        // the stage scrollport is clipped there, not covered by the panel.
        const visiblePart = (el) => {
          const r = el.getBoundingClientRect();
          if (!mainEl) return r;
          const mr = mainEl.getBoundingClientRect();
          return {
            left: Math.max(r.left, mr.left), right: Math.min(r.right, mr.right),
            top: Math.max(r.top, mr.top), bottom: Math.min(r.bottom, mr.bottom),
          };
        };
        for (const el of document.querySelectorAll("main [data-primary-action='true']")) {
          if (visible(el) && overlaps(visiblePart(el))) {
            const r = el.getBoundingClientRect();
            activityViolations.push("primary action covered by open Activity panel: " +
              clean(el.textContent).slice(0, 40) + " right=" + Math.round(r.right) + geom);
          }
        }
        const focused = document.activeElement;
        if (focused && mainEl?.contains(focused) && typeof focused.matches === "function" &&
            focused.matches("input, textarea, select, [contenteditable='true'], [role='textbox']") &&
            visible(focused) && overlaps(visiblePart(focused))) {
          activityViolations.push("focused field covered by open Activity panel" + geom);
        }
      } else if (!panelReservedNow) {
        window.__highbayActivityColumn = undefined;
      }
      const accumulatedViolations = window.__highbayActivityViolations || (window.__highbayActivityViolations = []);
      accumulatedViolations.push(...activityViolations);

      // Per-worker live checklist step counts keyed by card heading so settled
      // roles leaving the build do not create false positives for active workers.
      const checklistsByWorker = {};
      const workerContainers = Array.from(
        document.querySelectorAll(".build-services > li, .activity-panel-role")
      ).filter(visible);
      for (let i = 0; i < workerContainers.length; i++) {
        const card = workerContainers[i];
        const headingEl = card.querySelector(".build-worker-card-head strong, .activity-panel-role-title strong, h2, h3, strong");
        const key = clean(headingEl ? headingEl.textContent : "") || ("worker-" + i);
        const settled = card.getAttribute("data-checked") === "true" || card.getAttribute("data-settled") === "true";
        const steps = Array.from(card.querySelectorAll(".activity-panel-checklist li, [data-work-step]"))
          .filter(visible)
          .map((el) => ({ status: el.getAttribute("data-state") || el.getAttribute("data-status") || "", text: clean(el.textContent) }));
        checklistsByWorker[key] = { count: steps.length, settled, steps };
      }

      const stepEls = Array.from(document.querySelectorAll(".activity-panel-checklist li, [data-work-step]")).filter(visible);
      const checklistSteps = stepEls.map((el) => ({
        status: el.getAttribute("data-state") || el.getAttribute("data-status") || "",
        text: clean(el.textContent),
      }));

      // Compact stage-list rows in the List-Detail Build view keep per-worker step counts visible.
      const buildStageRows = Array.from(document.querySelectorAll(".build-list [role='tab'][data-build-stage]"))
        .filter(visible)
        .map((el) => ({
          id: el.id || "",
          stage: el.getAttribute("data-build-stage") || "",
          status: el.getAttribute("data-status") || "",
          settled: el.getAttribute("data-checked") === "true",
          selected: el.getAttribute("aria-selected") === "true",
          title: clean(el.querySelector(".build-list-copy strong")?.textContent || ""),
          summary: clean(el.querySelector(".build-list-copy span:last-child")?.textContent || ""),
          step: document.getElementById(el.getAttribute("aria-describedby"))?.textContent.trim() ?? "",
        }));
      for (const row of buildStageRows) {
        if ((row.stage !== "service" && row.stage !== "tests") || !row.title) continue;
        if (checklistsByWorker[row.title]) {
          if (row.settled) checklistsByWorker[row.title].settled = true;
          continue;
        }
        const panel = row.selected ? document.getElementById(document.getElementById(row.id)?.getAttribute("aria-controls")) : null;
        const steps = Array.from(panel?.querySelectorAll("[data-work-step]") ?? []).filter(visible)
          .map(el => ({ status: el.getAttribute("data-status") || "", text: clean(el.textContent) }));
        const tally = row.step.match(/\b(\d+)\s+of\s+(\d+)$/);
        checklistsByWorker[row.title] = {
          count: tally === null ? 0 : Number(tally[2]),
          settled: row.settled,
          steps,
          selected: row.selected,
        };
      }

      // Visible failure notices or verification-failed banners.
      const bodyText = clean(document.body ? document.body.innerText : "");
      const failedAttemptSelector = ".build-attempt-card[data-tone='failed']";
      const failedAttempts = Array.from(document.querySelectorAll(failedAttemptSelector)).filter(visible).map(card => {
        const title = card.querySelector(".build-attempt-title");
        const reasons = Array.from(card.querySelectorAll("[data-verification-reason]"))
          .filter(visible).map(item => clean(item.textContent)).filter(Boolean);
        return { title: visible(title) ? clean(title.textContent) : "", reasons };
      });
      const failureNotices = Array.from(
        document.querySelectorAll("[role='alert'], .ui-alert, .build-worker-card, .stage-banner, h1, h2, h3, p")
      )
        .filter(el => visible(el) && !el.closest(failedAttemptSelector))
        .map(el => clean(el.textContent))
        .filter(text => /verification fail(?:ed|ure)|attempt #\\d+ failed|did not pass|tests failed|scenarios? failed|unavailable|not running/i.test(text) &&
          text.length <= 240);
      const uniqueFailures = Array.from(new Set([...failedAttempts.flatMap(attempt => attempt.reasons), ...failureNotices])).slice(0, 12);

      // Ticking 1-second stopwatch patterns inside active status chrome.
      const statusEls = Array.from(
        document.querySelectorAll(
          ".workspace-bar, .workspace-activity-panel, .build-pipeline, .build-services, .build-list, .build-detail, .build-worker-card, .build-worker-inline, .stage-live-card, .live-team-card, [data-live-status]"
        )
      ).filter(visible);
      const statusText = statusEls.map((el) => clean(el.innerText)).join(" | ");
      const stopwatchMatches = Array.from(new Set(statusText.match(/\\b(?:\\d+m\\s+)?\\d+s\\b/g) || []));

      // Leaked internal plumbing: raw Chorus handles (including test_writer), unresolved
      // @service:/@flow: tokens, and raw snake_case branch labels outside code blocks.
      const rawHandles = Array.from(
        new Set(bodyText.match(/@(?:guide|builder|skeptic|test[_-]writer)-[a-z0-9-]+/gi) || [])
      );
      const rawAtTokens = Array.from(
        new Set(bodyText.match(/@(?:service|flow|method|type):[a-z0-9_./-]+/gi) || [])
      );
      const headingAndOutlineEls = Array.from(
        document.querySelectorAll(
          "h1, h2, h3, h4, .doc-outline a, .doc-outline button, .walk-branch-pill, .overview-tag, .flow-lane-case, .ui-flow-note"
        )
      ).filter(visible);
      const rawSnakeBranches = [];
      for (const el of headingAndOutlineEls) {
        if (el.closest("pre, code, .goa-source-code")) continue;
        const txt = clean(el.textContent);
        const found = txt.match(/\\b[a-z][a-z0-9]*(?:_[a-z0-9]+)+\\b/g);
        if (found) {
          for (const token of found) {
            if (!rawSnakeBranches.includes(token)) rawSnakeBranches.push(token);
          }
        }
      }

      // Clipped text inputs/textareas (e.g., Find a section input clipped on phone or desktop).
      const clippedInputs = [];
      for (const input of Array.from(document.querySelectorAll("input:not([type='hidden']), textarea")).filter(visible)) {
        const r = input.getBoundingClientRect();
        let parent = input.parentElement;
        while (parent && parent !== document.body) {
          const st = getComputedStyle(parent);
          const clipsX = st.overflowX === "hidden" || st.overflowX === "clip" || st.overflowX === "auto" || st.overflowX === "scroll";
          // Vertical scroll containers (overflow-y: auto|scroll) naturally hold
          // below-the-fold page inputs (for example above an open bottom dock on
          // a 390x667 phone); only non-scrollable overflow-y clipping is unreachable.
          const clipsY = st.overflowY === "hidden" || st.overflowY === "clip";
          if (clipsX || clipsY) {
            const pr = parent.getBoundingClientRect();
            const topClip = clipsY && r.top < pr.top - 1;
            const bottomClip = clipsY && r.bottom > pr.bottom + 1;
            const leftClip = clipsX && r.left < pr.left - 1;
            const rightClip = clipsX && r.right > pr.right + 1;
            if (topClip || bottomClip || leftClip || rightClip) {
              clippedInputs.push({
                placeholder: input.getAttribute("placeholder") || input.getAttribute("aria-label") || input.name || "",
                top_clip: topClip,
                bottom_clip: bottomClip,
                left_clip: leftClip,
                right_clip: rightClip,
              });
              break;
            }
          }
          parent = parent.parentElement;
        }
      }

      // Embedded diagram SVG typography proportionality and on-canvas visibility.
      const diagrams = [];
      for (const svg of Array.from(document.querySelectorAll(".ui-design-diagram-stage svg, .design-diagram svg, .doc-diagram svg, svg")).filter(visible)) {
        const r = svg.getBoundingClientRect();
        if (r.width < 120 || r.height < 60) continue;
        const texts = Array.from(svg.querySelectorAll("text"));
        if (texts.length === 0) continue;
        let maxFontPx = 0;
        let minPrimaryFontPx = Infinity;
        let boldCount = 0;
        for (const t of texts) {
          const glyph = t.querySelector("tspan") || t;
          const box = t.getBoundingClientRect();
          const st = getComputedStyle(glyph);
          let effectivePx = parseFloat(st.fontSize) || 0;
          try {
            const ctm = glyph.getScreenCTM();
            if (ctm) {
              const scale = Math.hypot(ctm.a, ctm.b);
              if (scale > 0) effectivePx = effectivePx * scale;
            }
          } catch {
            // Fall back to computed font size.
          }
          if (box.height > 0 && effectivePx > maxFontPx) maxFontPx = effectivePx;
          const field = t.getAttribute("data-field");
          const isPrimaryLabel = field === "name" || field === "label";
          if (box.height > 0 && isPrimaryLabel && effectivePx < minPrimaryFontPx) {
            minPrimaryFontPx = effectivePx;
          }
          if (st.fontWeight === "bold" || Number(st.fontWeight) >= 600) boldCount++;
        }
        const stage = svg.closest(".ui-design-diagram-stage");
        const drawing = svg.querySelector("g.zoom");
        let visibleOnCanvas = true;
        let wholeDrawingOnCanvas = false;
        let visibleEndpointCount = 0;
        let fittingEndpointCount = 0;
        if (stage && drawing) {
          const sr = stage.getBoundingClientRect();
          const dr = drawing.getBoundingClientRect();
          const overlapW = Math.max(0, Math.min(sr.right, dr.right) - Math.max(sr.left, dr.left));
          const overlapH = Math.max(0, Math.min(sr.bottom, dr.bottom) - Math.max(sr.top, dr.top));
          const needW = Math.min(dr.width * 0.55, sr.width * 0.45);
          const needH = Math.min(dr.height * 0.55, sr.height * 0.45);
          visibleOnCanvas = dr.width > 0 && dr.height > 0 && overlapW >= needW && overlapH >= needH;
          wholeDrawingOnCanvas = dr.width > 0 && dr.height > 0 &&
            overlapW >= dr.width - 2 && overlapH >= dr.height - 2;
          const inFrame = ({ left, right, top, bottom }) =>
            left >= sr.left - 1 && right <= sr.right + 1 && top >= sr.top - 1 && bottom <= sr.bottom + 1;
          const fitsFrame = (rects) => {
            const width = Math.max(...rects.map(rect => rect.right)) - Math.min(...rects.map(rect => rect.left));
            const height = Math.max(...rects.map(rect => rect.bottom)) - Math.min(...rects.map(rect => rect.top));
            return width + 2 <= stage.clientWidth && height + 2 <= stage.clientHeight;
          };
          const edges = [...drawing.querySelectorAll("g.edges > g.edge")];
          const destinations = new Set(edges.map(edge => edge.getAttribute("data-to")));
          let fittingEntry = false;
          let visibleEntryEndpointCount = 0;
          let fittingVisibleEntryEndpointCount = 0;
          for (const edge of edges) {
            const prefix = edge.id.match(/^g[0-9]+-/)?.[0];
            const call = edge.querySelector('text[data-field="label"]')?.getBoundingClientRect();
            if (!prefix || !call?.width) continue;
            const endpoints = ["data-from", "data-to"].map(attribute => {
              const key = edge.getAttribute(attribute);
              const node = key ? drawing.querySelector("#" + CSS.escape(prefix + key)) : null;
              const name = node?.querySelector('text[data-field="name"]');
              const type = name?.nextElementSibling;
              if (!type?.matches('text:not([data-field])')) return undefined;
              const selector = 'g:is(.mdl-badge, .mdl-diff-mark)[data-node="' + CSS.escape(key) + '"]';
              const badges = [...drawing.querySelectorAll(selector)].map(badge => badge.getBoundingClientRect());
              return {
                shape: [node.getBoundingClientRect(), ...badges],
                labels: [name.getBoundingClientRect(), type.getBoundingClientRect(), ...badges],
              };
            });
            for (const [index, endpoint] of endpoints.entries()) {
              if (!endpoint) continue;
              const connection = [call, ...endpoint.shape];
              const both = [...connection, ...(endpoints[1 - index]?.labels ?? [])];
              const entrySource = index === 0 && !destinations.has(edge.getAttribute("data-from"));
              if (entrySource && fitsFrame(connection)) fittingEntry = true;
              // Measure the available names for the exchange the reader can
              // see. A different call outside the opening can fit more names.
              if (!connection.every(inFrame)) continue;
              const fitting = both.length > connection.length && fitsFrame(both) ? 2 : 1;
              const visible = both.length > connection.length && both.every(inFrame) ? 2 : 1;
              if (entrySource) {
                fittingVisibleEntryEndpointCount = Math.max(fittingVisibleEntryEndpointCount, fitting);
                visibleEntryEndpointCount = Math.max(visibleEntryEndpointCount, visible);
              }
              fittingEndpointCount = Math.max(fittingEndpointCount, fitting);
              visibleEndpointCount = Math.max(visibleEndpointCount, visible);
            }
          }
          if (fittingEntry) {
            // An unrelated visible connection is not evidence that the view
            // opened on the source of a fitting entry.
            fittingEndpointCount = fittingVisibleEntryEndpointCount;
            visibleEndpointCount = visibleEntryEndpointCount;
          }
        }
        const read = stage?.closest("figure")?.querySelector("[data-diagram-read]")?.getBoundingClientRect();
        diagrams.push({
          width: Math.round(r.width),
          height: Math.round(r.height),
          text_nodes: texts.length,
          max_font_px: Math.round(maxFontPx * 10) / 10,
          min_primary_font_px: minPrimaryFontPx === Infinity ? 0 : Math.round(minPrimaryFontPx * 10) / 10,
          visible_on_canvas: visibleOnCanvas,
          whole_drawing_on_canvas: wholeDrawingOnCanvas,
          visible_endpoint_count: visibleEndpointCount,
          fitting_endpoint_count: fittingEndpointCount,
          full_details: Boolean(stage && stage.dataset.modelCompact !== "true"),
          visible_read_action: Boolean(read && read.height > 0 && read.top >= 0 && read.bottom <= innerHeight),
          bold_text_nodes: boldCount,
        });
      }

      const outlineCount = Array.from(document.querySelectorAll(".doc-outline a, .doc-outline button")).filter(visible).length;
      const openDiagramLinks = Array.from(document.querySelectorAll("a, button"))
        .filter(visible)
        .filter((el) => /open diagram/i.test(clean(el.textContent))).length;

      const shiftSince = ${JSON.stringify(shiftSince)};
      const shiftSampleAt = performance.timeOrigin + performance.now();
      // A shift belongs to the frame that moved, even when its observer
      // delivers the entry during the next operation.
      if (shiftSince !== null) window.__highbayDrainLayoutShifts?.();
      const layoutShifts = window.__highbayLayoutShifts ?? [];
      const shifts = shiftSince === null ? layoutShifts : layoutShifts.filter((shift) =>
        performance.timeOrigin + shift.start_time > shiftSince);
      const clsTotal = Math.round(shifts.reduce((acc, s) => acc + (s.value || 0), 0) * 10000) / 10000;
      const stageCLS = shifts.reduce((sum, shift) => sum + shift.stage_value, 0);

      return {
        url: location.href,
        route: location.pathname + location.search,
        title: document.title,
        viewport_width: document.documentElement.clientWidth,
        scroll_width: document.documentElement.scrollWidth,
        overflow_px: Math.max(0, document.documentElement.scrollWidth - document.documentElement.clientWidth),
        cls_total: clsTotal,
        cls_stage: Math.round(stageCLS * 10000) / 10000,
        shift_sample_at: shiftSampleAt,
        shift_since: shiftSince,
        layout_shift_count: shifts.length,
        anchors,
        needs_you_count: anchors.needs_you === undefined ? "" : clean(document.querySelector("#highbay-needs-you-toggle .workspace-count")?.textContent),
        checklist_count: checklistSteps.length,
        shift_sources: shifts.slice(-4).map((shift) =>
          (shift.value || 0).toFixed(4) + " at " + shift.viewport + ": " + (shift.sources || []).join(", ")),
        stage_scroll_top: Math.round(document.querySelector("main")?.scrollTop || 0),
        body_scroll_top: (document.body && document.body !== document.scrollingElement &&
          document.body.scrollTop !== document.scrollingElement?.scrollTop) ? Math.round(document.body.scrollTop || 0) : 0,
        document_scroll_top: Math.round(document.scrollingElement?.scrollTop || 0),
        checklist_steps: checklistSteps,
        build_stage_rows: buildStageRows,
        recovery_button: Array.from(document.querySelectorAll("main button")).filter(visible)
          .map((button) => clean(button.textContent)).find((label) => /^(Start the agents|Restart Builder)$/i.test(label)) || "",
        checklists_by_worker: checklistsByWorker,
        failed_attempts: failedAttempts,
        failure_notices: uniqueFailures,
        delivery_status: clean(Array.from(document.querySelectorAll(".delivery-status, .workspace-activity-panel .activity-panel-line"))
          .find(visible)?.textContent),
        stopwatch_matches: stopwatchMatches,
        status_snapshot: statusText.slice(0, 400),
        raw_handles: rawHandles,
        raw_at_tokens: rawAtTokens,
        raw_snake_branches: rawSnakeBranches,
        clipped_inputs: clippedInputs,
        diagrams,
        outline_count: outlineCount,
        open_diagram_links: openDiagramLinks,
        activity_violations: accumulatedViolations.slice(),
        activity_panel: activityPanel,
        panel_toggles: window.__highbayPanelToggles || 0,
        dock_present: document.querySelector(".ui-dock") !== null,
        journey_present: document.querySelector(".workspace-journey") !== null,
        main_overflow_y: mainEl ? getComputedStyle(mainEl).overflowY : "",
        main_class: mainEl ? mainEl.className : "",
        walk_ready: document.querySelector(".walk-ready-main") !== null,
        scroll_diag: [document.scrollingElement?.tagName, document.scrollingElement?.scrollTop,
          document.body?.scrollTop, document.documentElement?.scrollTop,
          document.getElementById("highbay-workspace-root")?.scrollTop,
          window.visualViewport?.offsetTop, window.visualViewport?.scale].join("/"),
      };
    })()`
  );
  measured.csp_violations = cspNow;
  return measured;
}

// requestHeaderCenter measures the request stepper in the space beside Agents.
// The global bar still fills the viewport when the request header gets narrower.
async function requestHeaderCenter(tab) {
  const layout = await evaluate(tab, `(() => {
    const workspace = document.getElementById("highbay-workspace-view")?.getBoundingClientRect();
    const bar = document.querySelector(".workspace-bar")?.getBoundingClientRect();
    const header = document.querySelector(".change-header")?.getBoundingClientRect();
    const stepper = document.querySelector(".change-header .workspace-journey")?.getBoundingClientRect();
    if (!workspace || !bar || !header || !stepper) return null;
    const dock = document.querySelector('#highbay-agents[data-state="open"]:not([hidden])');
    const right = dock !== null && getComputedStyle(dock).getPropertyValue("--dock-place").trim() === "right";
    const reserve = right ? dock.offsetWidth : 0;
    return {
      // The workspace spans the page's scrollport after it reserves the scrollbar gutter.
      workspace: [workspace.left, workspace.right],
      bar: [bar.left, bar.right],
      header: [header.left, header.right],
      reserve,
      center: (header.left + header.right) / 2,
      stepperCenter: (stepper.left + stepper.right) / 2,
    };
  })()`);
  if (layout === null || Math.abs(layout.bar[0] - layout.workspace[0]) > 1 ||
    Math.abs(layout.bar[1] - layout.workspace[1]) > 1 ||
    Math.abs(layout.header[0] - layout.bar[0]) > 1 || Math.abs(layout.header[1] + layout.reserve - layout.bar[1]) > 1 ||
    Math.abs(layout.center - layout.stepperCenter) > 1) {
    throw new Error("The request stepper must stay centered beside Agents under the full-width global bar: " +
      JSON.stringify(layout));
  }
  return layout.center;
}

// diffAnchors compares visible anchor rects before and after an unchanged-route
// live update, reporting vertical jumps, horizontal jumps (e.g., stepper drift),
// height shifts, and disappeared anchors.
function diffAnchors(before, after) {
  const deltas = [];
  for (const [key, b] of Object.entries(before || {})) {
    const a = (after || {})[key];
    if (!a) {
      deltas.push({
        anchor: key,
        disappeared: true,
        before_top: b.top,
        after_top: 0,
        delta_y: 0,
        before_left: b.left,
        after_left: 0,
        delta_x: 0,
        before_height: b.height,
        after_height: 0,
        delta_height: -b.height,
      });
      continue;
    }
    const dx = a.left - b.left;
    const dy = a.top - b.top;
    const dh = a.height - b.height;
    if (Math.abs(dx) >= 2 || Math.abs(dy) >= 2 || Math.abs(dh) >= 2) {
      deltas.push({
        anchor: key,
        disappeared: false,
        before_top: b.top,
        after_top: a.top,
        delta_y: dy,
        before_left: b.left,
        after_left: a.left,
        delta_x: dx,
        before_height: b.height,
        after_height: a.height,
        delta_height: dh,
      });
    }
  }
  return deltas;
}

// detectVanishedWorkers checks per-worker checklist retention on unsettled
// workers across an unchanged-route live update.
function detectVanishedWorkers(prevByWorker, currByWorker, stepName) {
  if (/finish|pass|complete|merged/i.test(String(stepName || ""))) {
    return [];
  }
  const vanished = [];
  for (const [workerKey, prev] of Object.entries(prevByWorker || {})) {
    if (!prev || (prev.count <= 0 && prev.steps.length === 0) || prev.settled) continue;
    const curr = (currByWorker || {})[workerKey];
    const sameChecklist = prev.selected === true && curr?.selected === true;
    const rowStillReports = curr !== undefined && (prev.selected === undefined || curr.count > 0);
    if (!curr || (!curr.settled && ((rowStillReports && curr.count < prev.count) ||
        (sameChecklist && curr.steps.length < prev.steps.length)))) {
      vanished.push({
        worker: workerKey,
        before_count: prev.count,
        after_count: curr ? curr.count : 0,
      });
    }
  }
  return vanished;
}

// openScenarioStart navigates from Project Home into the active change or Build
// view using normal links/tabs, waiting for the rendered workspace version.
async function openScenarioStart(tab, origin, scenarioName, state) {
  const ready = await until(tab, "document.querySelector('.workspace-bar') !== null");
  if (ready.timed_out) {
    throw new Error(`${scenarioName}: workspace bar never appeared on initial load`);
  }
  await waitForRenderedVersion(tab, origin, `${scenarioName}/initial-load`);

  const backgroundBuild = ["build-activity-overflow", "build-activity-recovery"].includes(scenarioName);
  if (state.change_id && !backgroundBuild) {
    const clicked = await evaluate(
      tab,
      `(() => {
        const id = ${JSON.stringify(state.change_id)};
        const links = Array.from(document.querySelectorAll("a[href]"));
        const buildLink = links.find((a) => a.href.includes(id) && a.href.includes("view=build"));
        const match = buildLink || links.find((a) => a.href.includes(id));
        if (match) { match.click(); return match.href; }
        return "";
      })()`
    );
    if (clicked) {
      await waitForPaint(tab);
    }
  }

  if (["build-turn-pause", "verify-repair-recovery"].includes(scenarioName)) {
    const onBuild = await evaluate(
      tab,
      `(() => {
        const links = Array.from(document.querySelectorAll("a, button"));
        const target = links.find((el) => /^build$/i.test((el.textContent || "").trim()));
        if (target && target.getAttribute("aria-current") !== "page") {
          target.click();
          return true;
        }
        return Boolean(target);
      })()`
    );
    if (!onBuild) {
      throw new Error(`${scenarioName}: could not locate Build stage navigation`);
    }
    // Wait for Build stage content (with loaded slices) and workspace version sync.
    const buildReady = await until(
      tab,
      "document.querySelector('.build-list [data-build-stage=\"service\"], .build-list [data-build-stage=\"prepare\"], .build-services, .build-pipeline, .build-prep-card') !== null"
    );
    if (buildReady.timed_out) {
      throw new Error(`${scenarioName}: Build view did not render`);
    }
    await waitForRenderedVersion(tab, origin, `${scenarioName}/open-build`);
  }
}

const quickMessageOpenChannel = 'Array.from(document.querySelectorAll(".quick-message-popover button"))' +
  '.find(button => button.textContent.trim() === "Open channel")';

// Open Project channel directly when Agents is closed, or select its tab.
async function openProjectChannel(tab) {
  const openTab = await evaluate(tab, 'document.querySelector("#highbay-agents[data-state=open]")?.dataset.tab ?? null');
  if (openTab === null) {
    await evaluate(tab, `document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "j", ctrlKey: true, bubbles: true }))`);
    if ((await until(tab, `Boolean(${quickMessageOpenChannel})`)).timed_out) {
      throw new Error("Quick message did not offer Open channel");
    }
    await evaluate(tab, `(${quickMessageOpenChannel}).click()`);
  } else if (openTab !== "channel") {
    await selectDockTab(tab, "Project channel");
  }
  const ready = await until(tab, 'document.querySelector(".workspace-channel-compose")?.getClientRects().length > 0');
  if (ready.timed_out) throw new Error("Project channel composer did not become visible");
  await waitForPaint(tab);
}

// measureAndCaptureViewports measures every configured viewport in themes[0]
// (light) and, when captureDir is set, captures PNG screenshots across every
// configured viewport and theme, then restores viewports[0] / themes[0].
async function measureAndCaptureViewports(tab, captureDir, scenarioName, prefix, viewports, themes, checkLayout) {
  const viewportMetrics = {};
  const captures = [];
  const activeThemes = captureDir ? themes : [themes[0]];
  for (const vp of viewports) {
    for (let tIdx = 0; tIdx < activeThemes.length; tIdx++) {
      const theme = activeThemes[tIdx];
      await setViewportAndTheme(tab, vp, theme);
      // Keep any active ArrivalToast hovered after viewport resizes so the 7 s
      // auto-tuck timer never races multi-viewport capture passes.
      await hoverArrivalToast(tab);
      await checkLayout?.(tab, `${scenarioName}/${prefix} (${vp.name}, ${theme})`);
      if (tIdx === 0) {
        await checkStageLinkRows(tab, `${scenarioName}/${prefix} (${vp.name})`);
        await checkCollapseEndsAgentsHeader(tab, `${scenarioName}/${prefix} (${vp.name})`);
        viewportMetrics[vp.name] = await collectMetrics(tab);
      }
      if (captureDir) {
        const rel = path.join(scenarioName, `${prefix}-${vp.name}-${theme}.png`);
        await capturePNG(tab, path.join(captureDir, rel));
        captures.push(rel);
      }
    }
  }
  await setViewportAndTheme(tab, viewports[0], themes[0]);
  await hoverArrivalToast(tab);
  return { viewportMetrics, captures };
}

// closeAgentsDock closes the bottom Agents dock cleanly if open so subsequent
// transitions measure an unobstructed stage.
async function closeAgentsDock(tab) {
  const isOpen = await evaluate(
    tab,
    `(() => {
      const dock = document.querySelector(".ui-dock");
      if (!dock) return false;
      const r = dock.getBoundingClientRect();
      return r.width > 0 && r.height > 0;
    })()`
  );
  if (!isOpen) return;
  const closedClicked = await evaluate(
    tab,
    `(() => {
      const close =
        document.querySelector("#highbay-dock-close") ||
        Array.from(document.querySelectorAll(".ui-dock button[aria-label], .ui-dock button")).find((el) =>
          /close|hide/i.test((el.getAttribute("aria-label") || el.textContent || "").trim())
        );
      if (!close) return false;
      close.click();
      return true;
    })()`
  );
  if (!closedClicked) {
    throw new Error("could not find Close button on .ui-dock");
  }
  const dockClosed = await until(
    tab,
    `(() => {
      const dock = document.querySelector(".ui-dock");
      if (!dock) return true;
      const r = dock.getBoundingClientRect();
      return r.width === 0 || r.height === 0;
    })()`,
    5000
  );
  if (dockClosed.timed_out) {
    throw new Error("failed to close .ui-dock");
  }
  await waitForPaint(tab);
}

// hoverArrivalToast moves the real DevTools mouse pointer over the toast header
// (non-interactive area) so Chromium fires genuine pointerenter/:hover events
// without introducing hover styling on buttons.
async function hoverArrivalToast(tab) {
  const pos = await evaluate(
    tab,
    `(() => {
      const head = document.querySelector("#highbay-arrival-toast .arrival-toast-head");
      if (!head) return null;
      const r = head.getBoundingClientRect();
      if (r.width === 0 || r.height === 0) return null;
      return { x: Math.round(r.left + Math.min(24, r.width / 4)), y: Math.round(r.top + r.height / 2) };
    })()`
  );
  if (!pos) return false;
  await tab.dt.send(
    "Input.dispatchMouseEvent",
    { type: "mouseMoved", x: pos.x, y: pos.y, pointerType: "mouse" },
    tab.sessionId
  );
  return true;
}

// movePointerAway moves the real DevTools mouse pointer to the top-left corner
// outside any overlay so Chromium fires a genuine pointerleave event.
async function movePointerAway(tab) {
  await tab.dt.send(
    "Input.dispatchMouseEvent",
    { type: "mouseMoved", x: 10, y: 10, pointerType: "mouse" },
    tab.sessionId
  );
}

// measureAndCaptureToastViewports captures the live ArrivalToast across all
// viewports while re-hovering its header after each viewport resize so the 7 s
// timer never races multi-viewport captures, and verifies phone (<= 680px)
// bottom-edge anchoring with zero overlap against the Discover heading.
async function measureAndCaptureToastViewports(tab, captureDir, scenarioName, prefix, viewports, themes) {
  const viewportMetrics = {};
  const captures = [];
  const phoneChecks = {};
  const activeThemes = captureDir ? themes : [themes[0]];
  for (const vp of viewports) {
    for (let tIdx = 0; tIdx < activeThemes.length; tIdx++) {
      const theme = activeThemes[tIdx];
      await setViewportAndTheme(tab, vp, theme);
      await hoverArrivalToast(tab);
      await waitForPaint(tab);
      if (tIdx === 0) {
        viewportMetrics[vp.name] = await collectMetrics(tab);
        if (vp.width <= 680) {
          phoneChecks[vp.name] = await evaluate(
            tab,
            `(() => {
              const toast = document.querySelector("#highbay-arrival-toast");
              const heading = document.querySelector("main h1, .stage-lead h1, .workspace-stage h1");
              if (!toast) return { visible: false };
              const tr = toast.getBoundingClientRect();
              const hr = heading ? heading.getBoundingClientRect() : null;
              return {
                visible: tr.width > 0 && tr.height > 0,
                at_bottom: tr.top > window.innerHeight / 2 && tr.bottom <= window.innerHeight + 1,
                within_width: tr.left >= -1 && tr.right <= window.innerWidth + 1,
                no_heading_overlap: hr === null || tr.top >= hr.bottom,
                toast_top: Math.round(tr.top),
                toast_bottom: Math.round(tr.bottom),
                heading_bottom: hr ? Math.round(hr.bottom) : 0,
              };
            })()`
          );
        }
      }
      if (captureDir) {
        const rel = path.join(scenarioName, `${prefix}-${vp.name}-${theme}.png`);
        await capturePNG(tab, path.join(captureDir, rel));
        captures.push(rel);
      }
    }
  }
  await setViewportAndTheme(tab, viewports[0], themes[0]);
  await hoverArrivalToast(tab);
  return { viewportMetrics, captures, phoneChecks };
}

// withCompactPhoneViewport appends the compact 390x667 phone viewport once when
// not already listed so Option 1 overlays are verified on tight vertical screens.
function withCompactPhoneViewport(viewports) {
  const hasCompact = viewports.some((vp) => vp.width === 390 && vp.height === 667);
  if (hasCompact) return viewports;
  return [...viewports, { name: "phone-se", width: 390, height: 667, mobile: true }];
}

// exerciseLongNoticeDismiss verifies the full Option 1 inbound attention journey
// on a person question with a long two-paragraph context: the Arrival Toast and
// NeedsYouTray show the typed question (never the context), real Chromium 7s
// hover-pause & pointer-leave auto-tuck, phone bottom-edge non-occluding
// geometry, anchored NeedsYouTray over intact Center Stage, labeled "Read
// message" opening Project channel without inline unfolding, silent
// server-owned Dismiss (zero wakes, calm "All caught up" without redundant
// subtitle), and full reload persistence.
async function exerciseLongNoticeDismiss(tab, origin, captureDir, scenarioName, viewports, themes) {
  const overlayViewports = withCompactPhoneViewport(viewports);
  const addressedQuestion = "Should all three branches use one uniform pickup window, or keep the current split?";
  const toastReady = await until(tab, "document.querySelector('#highbay-arrival-toast') !== null", 5000);
  if (toastReady.timed_out) {
    throw new Error("identity-wake-spoof: ArrivalToast did not appear on long-notice-posted");
  }
  // 1. Real Chromium hover-pause timing proof: hold real mouse pointer over
  //    ArrivalToast past its 7 s auto-tuck duration (7.5 s) and confirm it stays mounted.
  await setViewportAndTheme(tab, viewports[0], themes[0]);
  await hoverArrivalToast(tab);
  await sleep(7500);
  const toastInspect = await evaluate(
    tab,
    `(() => {
      const el = document.querySelector("#highbay-arrival-toast");
      if (!el) return null;
      const body = el.querySelector(".arrival-toast-body");
      const strong = body?.querySelector("strong");
      const text = (el.textContent || "").trim();
      return {
        visible: el.getBoundingClientRect().width > 0 && el.getBoundingClientRect().height > 0,
        formatted_bold: (strong?.textContent || "").trim() === "uniform pickup window",
        has_raw_asterisks: text.includes("**"),
        preview: body?.textContent?.trim(),
      };
    })()`
  );
  const hoverPausedPast7s = Boolean(toastInspect?.visible);
  if (!hoverPausedPast7s) {
    throw new Error("identity-wake-spoof: ArrivalToast did not stay visible while hovered past 7s");
  }
  if (toastInspect.preview !== addressedQuestion) {
    throw new Error(`identity-wake-spoof: ArrivalToast preview included text outside the addressed question: ${toastInspect.preview}`);
  }

  // 2. Capture ArrivalToast across all 5 viewports and assert phone (<= 680px)
  //    bottom-edge placement with zero overlap against the Discover heading.
  const toastMeasured = await measureAndCaptureToastViewports(
    tab,
    captureDir,
    scenarioName,
    "toast-arrival",
    overlayViewports,
    themes
  );

  // 3. Real pointer-leave auto-tuck proof: move pointer off toast on desktop
  //    and assert it auto-tucks on its own within 9.5 s with zero wakes / posts
  //    while leaving Needs you = 1 intact.
  const beforeAutoTuckState = await uxRequest(origin, "GET", "/__ux/state");
  const beforeAutoTuckWakes = (beforeAutoTuckState.wake_log || []).length;
  const beforeAutoTuckSent = tab.sentMessageRequests;
  await movePointerAway(tab);
  const autoTucked = await until(tab, "document.querySelector('#highbay-arrival-toast') === null", 9500);
  const autoTuckKept = await evaluate(
    tab,
    `(() => {
      const toggle = document.querySelector("#highbay-needs-you-toggle");
      return Boolean(toggle && /1/.test(toggle.textContent || ""));
    })()`
  );
  const afterAutoTuckState = await uxRequest(origin, "GET", "/__ux/state");
  const autoTuckWakeDelta = (afterAutoTuckState.wake_log || []).length - beforeAutoTuckWakes;
  const autoTuckSentDelta = tab.sentMessageRequests - beforeAutoTuckSent;

  // 4. Open anchored NeedsYouTray without leaving the active screen.
  const openedTray = await evaluate(
    tab,
    `(() => {
      const toggle = document.querySelector("#highbay-needs-you-toggle");
      if (!toggle) return false;
      toggle.click();
      return true;
    })()`
  );
  if (!openedTray) {
    throw new Error("identity-wake-spoof: #highbay-needs-you-toggle missing after auto-tuck");
  }
  const trayReady = await until(tab, "document.querySelector('#highbay-needs-you-tray') !== null", 5000);
  if (trayReady.timed_out) {
    throw new Error("identity-wake-spoof: anchored #highbay-needs-you-tray did not open");
  }
  await waitForPaint(tab);
  const trayInspect = await evaluate(
    tab,
    `(() => {
      const tray = document.querySelector("#highbay-needs-you-tray");
      const stage = document.querySelector("#highbay-workspace-view main, .workspace-stage, .stage-lead");
      if (!tray) return null;
      const summary = tray.querySelector(".needs-you-tray-summary");
      const strong = summary?.querySelector("strong");
      const stageRect = stage ? stage.getBoundingClientRect() : null;
      const text = (tray.textContent || "").trim();
      return {
        tray_opened: tray.getBoundingClientRect().width > 0 && tray.getBoundingClientRect().height > 0,
        center_stage_intact: Boolean(stageRect && stageRect.width > 0 && stageRect.height > 0),
        formatted_bold: (strong?.textContent || "").trim() === "uniform pickup window",
        has_raw_asterisks: text.includes("**"),
        no_show_full_message: !/show full message/i.test(text),
      };
    })()`
  );
  const trayMeasured = await measureAndCaptureViewports(
    tab,
    captureDir,
    scenarioName,
    "needs-you-tray",
    overlayViewports,
    themes
  );
  const phoneSEOverflow = Math.max(
    toastMeasured.viewportMetrics["phone-se"]?.overflow_px ?? 0,
    trayMeasured.viewportMetrics["phone-se"]?.overflow_px ?? 0
  );

  // 5. Click labeled "Read message" inside NeedsYouTray: must close the tray,
  //    open Project channel scrolled/focused on that exact context-plus-question
  //    message, and cause zero Chorus posts and zero agent wakes.
  const beforeReadState = await uxRequest(origin, "GET", "/__ux/state");
  const beforeReadWakes = (beforeReadState.wake_log || []).length;
  const beforeReadSent = tab.sentMessageRequests;
  const clickedRead = await evaluate(
    tab,
    `(() => {
      const tray = document.querySelector("#highbay-needs-you-tray");
      const btn = Array.from(tray?.querySelectorAll("button") || []).find((b) =>
        /^read message$/i.test((b.textContent || "").trim())
      );
      if (!btn) return false;
      btn.click();
      return true;
    })()`
  );
  if (!clickedRead) {
    throw new Error("identity-wake-spoof: Read message button missing in NeedsYouTray");
  }
  const readMessageOpened = await until(
    tab,
    `(() => {
      const trayClosed = document.querySelector("#highbay-needs-you-tray") === null;
      const messages = document.querySelector(".workspace-messages");
      const text = messages?.textContent || "";
      const highlighted = document.querySelector(".channel-line[data-highlighted='true']");
      return (
        trayClosed &&
        highlighted !== null &&
        text.includes("seventy-two hours") &&
        text.includes("limited locker capacity") &&
        text.includes("uniform pickup window")
      );
    })()`,
    8000
  );
  const afterReadState = await uxRequest(origin, "GET", "/__ux/state");
  const readMessageWakeDelta = (afterReadState.wake_log || []).length - beforeReadWakes;
  const readMessageSentDelta = tab.sentMessageRequests - beforeReadSent;
  await closeAgentsDock(tab);

  // 6. Re-open NeedsYouTray and silently Dismiss: must keep tray calmly open
  //    showing "All caught up" alone (no redundant subtitle), zero wakes, zero posts.
  await evaluate(tab, `document.querySelector("#highbay-needs-you-toggle")?.click(), true`);
  const trayReopened = await until(tab, "document.querySelector('#highbay-needs-you-tray') !== null", 5000);
  if (trayReopened.timed_out) {
    throw new Error("identity-wake-spoof: NeedsYouTray did not reopen for silent Dismiss");
  }
  const loadedPreview = await evaluate(tab, 'document.querySelector(".needs-you-tray-summary")?.textContent.trim()');
  if (loadedPreview !== addressedQuestion) {
    throw new Error(`identity-wake-spoof: the loaded Project channel post replaced the Needs you question: ${loadedPreview}`);
  }
  const beforeState = await uxRequest(origin, "GET", "/__ux/state");
  const beforeWakes = (beforeState.wake_log || []).length;
  const beforeSent = tab.sentMessageRequests;
  const dismissClicked = await evaluate(
    tab,
    `(() => {
      const btn = document.querySelector("#highbay-needs-you-tray button[aria-label='Dismiss from Needs you']");
      if (!btn) return false;
      btn.click();
      return true;
    })()`
  );
  if (!dismissClicked) {
    throw new Error("identity-wake-spoof: Dismiss button missing in NeedsYouTray");
  }
  await waitForRenderedVersion(tab, origin, `${scenarioName}/after-silent-dismiss`);
  const trayAllCaughtUp = await until(
    tab,
    `(() => {
      const tray = document.querySelector("#highbay-needs-you-tray");
      return Boolean(tray && /all caught up/i.test(tray.textContent || ""));
    })()`,
    5000
  );
  const emptyTrayNoRedundantSubtitle = await evaluate(
    tab,
    `(() => {
      const tray = document.querySelector("#highbay-needs-you-tray");
      return Boolean(tray && !/everything that needed you is handled/i.test(tray.textContent || ""));
    })()`
  );
  await evaluate(
    tab,
    `document.querySelector("#highbay-needs-you-tray button[aria-label='Close Needs you']")?.click(), true`
  );
  const needsYouCleared = await until(
    tab,
    "document.querySelector('#highbay-needs-you-toggle') === null",
    5000
  );
  const afterState = await uxRequest(origin, "GET", "/__ux/state");
  const wakeDelta = (afterState.wake_log || []).length - beforeWakes;
  const sentMessageDelta = tab.sentMessageRequests - beforeSent;

  // 7. Full page reload must preserve silent server-owned dismissal.
  await navigate(tab, origin + "/views");
  const reloadedBar = await until(tab, "document.querySelector('.workspace-bar') !== null", 10000);
  if (reloadedBar.timed_out) {
    throw new Error("identity-wake-spoof: workspace bar did not render after reload");
  }
  await waitForRenderedVersion(tab, origin, `${scenarioName}/after-dismiss-reload`);
  const persistedAfterReload = await evaluate(
    tab,
    "document.querySelector('#highbay-needs-you-toggle') === null && document.querySelector('#highbay-arrival-toast') === null"
  );

  return {
    toast_appeared: Boolean(toastInspect?.visible),
    toast_formatted_bold: Boolean(toastInspect?.formatted_bold),
    toast_has_raw_asterisks: Boolean(toastInspect?.has_raw_asterisks),
    hover_paused_past_7s: hoverPausedPast7s,
    auto_tucked_after_leave: !autoTucked.timed_out,
    auto_tuck_kept_in_needs_you: Boolean(autoTuckKept),
    auto_tuck_wake_delta: autoTuckWakeDelta,
    auto_tuck_sent_delta: autoTuckSentDelta,
    phone_toast_at_bottom: Boolean(toastMeasured.phoneChecks["phone-se"]?.at_bottom && toastMeasured.phoneChecks["phone"]?.at_bottom),
    phone_toast_no_heading_overlap: Boolean(
      toastMeasured.phoneChecks["phone-se"]?.no_heading_overlap && toastMeasured.phoneChecks["phone"]?.no_heading_overlap
    ),
    tray_opened: Boolean(trayInspect?.tray_opened),
    center_stage_intact: Boolean(trayInspect?.center_stage_intact),
    tray_formatted_bold: Boolean(trayInspect?.formatted_bold),
    tray_has_raw_asterisks: Boolean(trayInspect?.has_raw_asterisks),
    no_show_full_message: Boolean(trayInspect?.no_show_full_message),
    read_message_opened_channel: !readMessageOpened.timed_out,
    read_message_wake_delta: readMessageWakeDelta,
    read_message_sent_delta: readMessageSentDelta,
    tray_all_caught_up: !trayAllCaughtUp.timed_out,
    empty_tray_no_redundant_subtitle: Boolean(emptyTrayNoRedundantSubtitle),
    needs_you_cleared: !needsYouCleared.timed_out,
    wake_delta: wakeDelta,
    sent_message_delta: sentMessageDelta,
    persisted_after_reload: Boolean(persistedAfterReload),
    phone_se_overflow_px: phoneSEOverflow,
    captures: [...toastMeasured.captures, ...trayMeasured.captures],
  };
}

// probePhoneFocusedDraftSuppression verifies on a real 390x667 phone viewport
// that focusing Discover's brief textarea with unsent draft suppresses
// ArrivalToast on a live @You arrival, increments Needs you, preserves focus
// and draft text, accepts continued typing with CLS <= 0.01, and also runs the
// falsifiable reduced-motion check against #highbay-needs-you-toggle (which has
// a real CSS transition under no-preference and collapses to 0s under reduce).
async function probePhoneFocusedDraftSuppression(tab, origin, captureDir, scenarioName, themes, stepFn) {
  const phoneSE = { name: "phone-se", width: 390, height: 667, mobile: true };
  const initialDraft = "Keep holds for 48 hours at Northside";
  const continuedDraft = initialDraft + " and Westview.";
  await setViewportAndTheme(tab, phoneSE, themes[0]);
  const focused = await evaluate(
    tab,
    `(() => {
      const ta = document.querySelector("textarea[name='brief']");
      if (!ta) return false;
      ta.focus();
      const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value").set;
      setter.call(ta, ${JSON.stringify(initialDraft)});
      ta.dispatchEvent(new Event("input", { bubbles: true }));
      return document.activeElement === ta && ta.value === ${JSON.stringify(initialDraft)};
    })()`
  );
  if (!focused) {
    throw new Error("identity-wake-spoof: could not focus Discover textarea on 390x667 phone");
  }
  await waitForPaint(tab);
  const beforeMetrics = await collectMetrics(tab);
  const nextState = await stepFn();
  await waitForPaint(tab);
  const afterMetrics = await collectMetrics(tab);
  const clsDelta = Math.round((afterMetrics.cls_total - beforeMetrics.cls_total) * 10000) / 10000;

  const afterArrival = await evaluate(
    tab,
    `(() => {
      const ta = document.querySelector("textarea[name='brief']");
      const toast = document.querySelector("#highbay-arrival-toast");
      const toggle = document.querySelector("#highbay-needs-you-toggle");
      const focusPreserved = Boolean(ta && document.activeElement === ta);
      const draftPreserved = Boolean(ta && ta.value === ${JSON.stringify(initialDraft)});
      let typingContinued = false;
      if (ta && focusPreserved) {
        const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value").set;
        setter.call(ta, ${JSON.stringify(continuedDraft)});
        ta.dispatchEvent(new Event("input", { bubbles: true }));
        typingContinued = document.activeElement === ta && ta.value === ${JSON.stringify(continuedDraft)};
      }
      return {
        toast_suppressed: toast === null,
        badge_incremented: Boolean(toggle && /1/.test(toggle.textContent || "")),
        focus_preserved: focusPreserved,
        draft_preserved: draftPreserved,
        typing_continued: typingContinued,
      };
    })()`
  );

  const captures = [];
  if (captureDir) {
    for (const theme of themes) {
      await setViewportAndTheme(tab, phoneSE, theme);
      const rel = path.join(scenarioName, `phone-draft-suppressed-phone-se-${theme}.png`);
      await capturePNG(tab, path.join(captureDir, rel));
      captures.push(rel);
    }
    await setViewportAndTheme(tab, phoneSE, themes[0]);
  }

  // Falsifiable reduced-motion check against #highbay-needs-you-toggle (.needs-you-trigger),
  // which declares a real CSS transition under no-preference and must collapse to 0s under reduce.
  await tab.dt.send(
    "Emulation.setEmulatedMedia",
    {
      features: [
        { name: "prefers-color-scheme", value: themes[0] },
        { name: "prefers-reduced-motion", value: "no-preference" },
      ],
    },
    tab.sessionId
  );
  await waitForPaint(tab);
  const activeTransitionNonZero = await evaluate(
    tab,
    `(() => {
      const el = document.querySelector("#highbay-needs-you-toggle");
      if (!el) return false;
      const durations = getComputedStyle(el).transitionDuration.split(",").map((s) => parseFloat(s.trim()) || 0);
      return durations.some((d) => d > 0);
    })()`
  );
  await tab.dt.send(
    "Emulation.setEmulatedMedia",
    {
      features: [
        { name: "prefers-color-scheme", value: themes[0] },
        { name: "prefers-reduced-motion", value: "reduce" },
      ],
    },
    tab.sessionId
  );
  await waitForPaint(tab);
  const reducedMotionCollapsed = await evaluate(
    tab,
    `(() => {
      const st = getComputedStyle(document.documentElement);
      const isZero = (v) => v === "0ms" || v === "0s";
      const allZero = (csv) => csv.split(",").every((s) => isZero(s.trim()));
      const el = document.querySelector("#highbay-needs-you-toggle");
      const elStyle = el ? getComputedStyle(el) : null;
      return (
        isZero(st.getPropertyValue("--dur-micro").trim()) &&
        isZero(st.getPropertyValue("--dur-short").trim()) &&
        isZero(st.getPropertyValue("--dur-medium").trim()) &&
        isZero(st.getPropertyValue("--dur-panel").trim()) &&
        isZero(st.getPropertyValue("--dur-panel-exit").trim()) &&
        isZero(st.getPropertyValue("--dur-wash").trim()) &&
        st.getPropertyValue("--motion-y-sm").trim() === "0px" &&
        st.getPropertyValue("--motion-scale-in").trim() === "1" &&
        elStyle !== null &&
        allZero(elStyle.transitionDuration) &&
        allZero(elStyle.animationDuration)
      );
    })()`
  );
  await tab.dt.send(
    "Emulation.setEmulatedMedia",
    {
      features: [
        { name: "prefers-color-scheme", value: themes[0] },
        { name: "prefers-reduced-motion", value: "no-preference" },
      ],
    },
    tab.sessionId
  );
  await waitForPaint(tab);

  // Clear the temporary draft, blur the textarea, and silently dismiss the notice
  // so subsequent question-posted milestones start cleanly.
  await evaluate(
    tab,
    `(() => {
      const ta = document.querySelector("textarea[name='brief']");
      if (ta) {
        const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value").set;
        setter.call(ta, "");
        ta.dispatchEvent(new Event("input", { bubbles: true }));
        ta.blur();
      }
      document.querySelector("#highbay-needs-you-toggle")?.click();
      return true;
    })()`
  );
  await until(tab, "document.querySelector('#highbay-needs-you-tray button[aria-label=\"Dismiss from Needs you\"]') !== null", 5000);
  await evaluate(
    tab,
    `document.querySelector("#highbay-needs-you-tray button[aria-label='Dismiss from Needs you']")?.click(), true`
  );
  const dismissedState = await waitForRenderedVersion(tab, origin, `${scenarioName}/after-phone-draft-dismiss`);
  await evaluate(
    tab,
    `document.querySelector("#highbay-needs-you-tray button[aria-label='Close Needs you']")?.click(), true`
  );
  await until(tab, "document.querySelector('#highbay-needs-you-toggle') === null", 5000);

  return {
    nextState: dismissedState || nextState,
    check: {
      ...afterArrival,
      cls_delta: clsDelta,
      reduced_motion_active_nonzero: Boolean(activeTransitionNonZero),
      reduced_motion_collapsed: Boolean(reducedMotionCollapsed),
      captures,
    },
  };
}

// exerciseExplicitToastHide clicks the ✕ Hide notification control on an active
// ArrivalToast and verifies the toast unmounts while Needs you stays non-empty.
async function exerciseExplicitToastHide(tab) {
  const ready = await until(tab, "document.querySelector('#highbay-arrival-toast button[aria-label=\"Hide notification\"]') !== null", 5000);
  if (ready.timed_out) {
    return { hide_unmounted: false, hide_kept_in_needs_you: false };
  }
  await evaluate(
    tab,
    `document.querySelector("#highbay-arrival-toast button[aria-label='Hide notification']")?.click(), true`
  );
  const gone = await until(tab, "document.querySelector('#highbay-arrival-toast') === null", 5000);
  const kept = await evaluate(
    tab,
    `(() => {
      const toggle = document.querySelector("#highbay-needs-you-toggle");
      return Boolean(toggle && /1/.test(toggle.textContent || ""));
    })()`
  );
  return { hide_unmounted: !gone.timed_out, hide_kept_in_needs_you: Boolean(kept) };
}

// exerciseQueueScaleTray opens NeedsYouTray with 15+ pending waiting items across
// desktop, laptop, phone, and compact phone (390x667), proving viewport fit,
// independent body scrolling, pinned header/footer, and zero overflow/leaks.
async function exerciseQueueScaleTray(tab, origin, captureDir, scenarioName, viewports, themes) {
  await setViewportAndTheme(tab, viewports[0], themes[0]);
  // Read an existing brief while another change arrives. The tray is global
  // and the open brief stays the same through the mixed-request steps.
  const savedBriefLink = `Array.from(document.querySelectorAll('section[aria-label="Requests and designs"] a'))
    .find(link => link.textContent.includes("Make weekend book returns easier."))`;
  const saved = await until(tab, `Boolean(${savedBriefLink})`);
  if (saved.timed_out) throw new Error("Needs you: the existing brief did not appear in Requests and designs");
  await evaluate(tab, `(${savedBriefLink}).click()`);
  const brief = await until(tab, `document.querySelector('main[data-view="brief"]') !== null`);
  if (brief.timed_out) throw new Error("Needs you: the saved brief did not open");

  const toggleReady = await until(
    tab,
    `(() => {
      const t = document.querySelector("#highbay-needs-you-toggle");
      return Boolean(t && Number((t.querySelector(".workspace-count")?.textContent || "0").trim()) >= 15);
    })()`,
    8000
  );
  if (toggleReady.timed_out) {
    throw new Error("identity-wake-spoof: Needs you toggle did not reach 15+ pending items");
  }
  await evaluate(tab, `document.querySelector("#highbay-needs-you-toggle")?.click(), true`);
  const trayReady = await until(
    tab,
    "document.querySelectorAll('#highbay-needs-you-tray .needs-you-tray-item').length >= 15 && document.querySelector('#highbay-arrival-toast') === null",
    8000
  );
  if (trayReady.timed_out) {
    throw new Error("identity-wake-spoof: NeedsYouTray did not render 15+ pending items with ArrivalToast cleared");
  }
  await waitForPaint(tab);

  const previews = await evaluate(tab, `Array.from(document.querySelectorAll("#highbay-needs-you-tray .needs-you-tray-item"))
    .filter(item => Array.from(item.querySelectorAll("button")).some(button => button.textContent.trim() === "Read message"))
    .map(item => item.querySelector(".needs-you-tray-summary")?.textContent.trim())`);
  const expected = [
    "Should bookmobile stops share the nearest branch's hold shelf or maintain a separate pickup queue?",
    "Anything else to confirm?",
  ];
  const missing = expected.filter(preview => !previews.includes(preview));
  if (missing.length > 0) {
    throw new Error(`identity-wake-spoof: missing preview with Read message for minimal question post: ${JSON.stringify(missing)}`);
  }

  const scaleViewportNames = new Set(["desktop", "laptop", "phone", "phone-se"]);
  const scaleViewports = withCompactPhoneViewport(viewports).filter((vp) => scaleViewportNames.has(vp.name));
  const activeThemes = captureDir ? themes : [themes[0]];
  const checksByViewport = {};
  const captures = [];

  for (const vp of scaleViewports) {
    for (let tIdx = 0; tIdx < activeThemes.length; tIdx++) {
      const theme = activeThemes[tIdx];
      await setViewportAndTheme(tab, vp, theme);
      if (tIdx === 0) {
        const domMetrics = await collectMetrics(tab);
        const geom = await evaluate(
          tab,
          `(() => {
            const tray = document.querySelector("#highbay-needs-you-tray");
            const head = tray?.querySelector(".needs-you-tray-head");
            const body = tray?.querySelector(".needs-you-tray-body");
            const footer = tray?.querySelector(".needs-you-tray-footer");
            const items = tray ? tray.querySelectorAll(".needs-you-tray-item").length : 0;
            if (!tray || !head || !body || !footer) return { item_count: items, fits_viewport: false };
            const tr = tray.getBoundingClientRect();
            const hr = head.getBoundingClientRect();
            const fr = footer.getBoundingClientRect();
            return {
              item_count: items,
              fits_viewport:
                tr.top >= -1 &&
                tr.left >= -1 &&
                tr.right <= window.innerWidth + 1 &&
                tr.bottom <= window.innerHeight + 1,
              body_scrollable: body.scrollHeight > body.clientHeight,
              head_pinned_visible: hr.height > 0 && hr.top >= tr.top - 1,
              footer_pinned_visible: fr.height > 0 && fr.bottom <= tr.bottom + 1,
            };
          })()`
        );
        checksByViewport[vp.name] = {
          ...geom,
          overflow_px: domMetrics.overflow_px,
          clipped_inputs: domMetrics.clipped_inputs.length,
          raw_handles: domMetrics.raw_handles,
        };
      }
      if (captureDir) {
        const rel = path.join(scenarioName, `needs-you-tray-scale-${vp.name}-${theme}.png`);
        await capturePNG(tab, path.join(captureDir, rel));
        captures.push(rel);
      }
    }
  }

  await setViewportAndTheme(tab, viewports[0], themes[0]);
  const beforeSnapshot = await collectMetrics(tab);
  const beforeCapture = captureDir ? path.join(scenarioName, "needs-you-before-mixed-arrivals.png") : "";
  if (captureDir) await capturePNG(tab, path.join(captureDir, beforeCapture));
  const nextState = await checkTrayReplyPosition(tab, origin, scenarioName, captureDir);
  await evaluate(
    tab,
    `document.querySelector("#highbay-needs-you-tray button[aria-label='Close Needs you']")?.click(), true`
  );
  await waitForPaint(tab);
  return { nextState, beforeSnapshot, beforeCapture, check: { viewports: checksByViewport, captures } };
}

// checkTrayReplyPosition keeps Reply focused through three arrivals and then
// reopens the tray to check the server's initial order.
async function checkTrayReplyPosition(tab, origin, scenarioName, captureDir) {
  await evaluate(tab, `(() => {
    const row = document.querySelector('#highbay-needs-you-tray [data-kind="person_question"]');
    const reply = Array.from(row.querySelectorAll("button")).find(button => button.textContent.trim() === "Respond");
    window.__queueFocusedReply = reply;
    reply.focus({ preventScroll: true });
  })()`);
  const position = `(() => {
    const body = document.querySelector("#highbay-needs-you-tray .needs-you-tray-body");
    const rows = Array.from(body.querySelector(".needs-you-tray-list").children);
    const reply = window.__queueFocusedReply;
    return {
      focused: document.activeElement === reply,
      row: rows.indexOf(reply.closest("li")),
      top: reply.getBoundingClientRect().top,
      scroll: body.scrollTop,
      requests: rows.map(row => row.querySelector(".needs-you-tray-summary, .needs-you-tray-detail").textContent.trim()),
    };
  })()`;
  const before = await evaluate(tab, position);
  // The first person-question Reply may follow terminal attention rows; what
  // matters is that it is focused and then holds its row through arrivals.
  if (!before.focused) throw new Error(`Needs you could not focus its first Reply: ${JSON.stringify(before)}`);
  const arrivals = [
    ["queue-follow-up-posted", "Should library cards renew automatically after a move?"],
    ["queue-terminal-request", "Needs your input"],
    ["queue-proposal-question", "Should members be able to reserve more than one seat?"],
  ];
  const expected = [...before.requests];
  const failures = [];
  let next;
  for (const [step, request] of arrivals) {
    const name = `${scenarioName}/${step}`;
    await advanceStep(origin, name);
    next = await waitForRenderedVersion(tab, origin, name);
    expected.push(request);
    const after = await evaluate(tab, position);
    if (!after.focused || after.row !== before.row || Math.abs(after.top - before.top) > 1 ||
        after.scroll !== before.scroll || JSON.stringify(after.requests) !== JSON.stringify(expected)) {
      failures.push(`${step} moved Reply or inserted above it: ${JSON.stringify(after)}`);
    }
  }
  if (captureDir) await capturePNG(tab, path.join(captureDir, scenarioName, "needs-you-reply-stays-focused.png"));
  await evaluate(tab, `document.querySelector("#highbay-needs-you-tray button[aria-label='Close Needs you']").click()`);
  const closed = await until(tab, 'document.querySelector("#highbay-needs-you-tray") === null');
  if (closed.timed_out) throw new Error("Needs you did not close before checking its starting order");
  await evaluate(tab, 'document.querySelector("#highbay-needs-you-toggle").click()');
  const opened = await until(tab, 'document.querySelector("#highbay-needs-you-tray")?.getAnimations().length === 0');
  if (opened.timed_out) throw new Error("Needs you did not reopen after the new requests arrived");
  const reopened = await evaluate(tab, position);
  const initialOrder = [arrivals[2][1], arrivals[1][1], ...before.requests, arrivals[0][1]];
  if (JSON.stringify(reopened.requests) !== JSON.stringify(initialOrder)) {
    failures.push(`Needs you did not reopen in server order: ${JSON.stringify(reopened.requests)}`);
  }
  if (captureDir) await capturePNG(tab, path.join(captureDir, scenarioName, "needs-you-server-order-on-reopen.png"));
  await evaluate(tab, "delete window.__queueFocusedReply");
  if (failures.length > 0) {
    throw new Error(`Needs you changed the open queue:\n${failures.join("\n")}\nBefore: ${JSON.stringify(before)}`);
  }
  return next;
}

// checkLaunchModelsHandoff opens the Models dock from the launch settings
// without leaving the settings popover over its tabs or controls.
async function checkLaunchModelsHandoff(tab) {
  const launch = 'document.querySelector(".model-launch > button")';
  const launchReady = await until(tab, `Boolean(${launch})`);
  if (launchReady.timed_out) throw new Error("launch settings did not appear");
  await evaluate(tab, `${launch}.click()`);
  const models = 'Array.from(document.querySelectorAll(".ui-popover button"))' +
    '.find(button => button.textContent.trim() === "Models")';
  const modelsReady = await until(tab, `Boolean(${models})`);
  if (modelsReady.timed_out) throw new Error("launch settings did not offer Models");
  await openWithoutOverlay(tab, `${models}.click()`, ".ui-popover",
    "launch settings stayed over the Models dock after Models was opened");
  const dock = await until(tab, 'document.querySelector("#highbay-agents-models[open]") !== null');
  if (dock.timed_out) throw new Error("launch settings did not open Models");
  await closeModels(tab);
}

// checkChannelRecipientCloses returns to the composer on the first frame
// after a reader changes whom the channel will notify.
async function checkChannelRecipientCloses(tab) {
  const trigger = 'document.querySelector(".workspace-channel-compose button[aria-label=\'Notify agent\']")';
  await evaluate(tab, `${trigger}.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }))`);
  const skeptic = 'Array.from(document.querySelectorAll(".ui-select-content [role=option]"))' +
    '.find(option => option.textContent.trim().startsWith("Notify Skeptic"))';
  const ready = await until(tab, `Boolean(${skeptic})`);
  if (ready.timed_out) throw new Error("the Project channel picker did not offer Notify Skeptic");
  await openWithoutOverlay(tab, `${skeptic}.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }))`,
    ".ui-select-content", "the recipient picker stayed over the Project channel composer after selection");
  const selected = await evaluate(tab, `${trigger}.innerText.trim() === "Notify Skeptic"`);
  if (!selected) throw new Error("Project channel did not show that the Skeptic will be notified");
}

// openWorkspacePicker opens the real combobox and waits for its entry animation.
async function openWorkspacePicker(tab, label) {
  const trigger = `document.querySelector('button[aria-label="${label}"]')`;
  const active = await until(tab, `${trigger}?.disabled === false`);
  if (active.timed_out) throw new Error(`the ${label} picker did not enable`);
  await evaluate(tab, `(() => {
    const button = ${trigger};
    button.focus();
    button.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
  })()`);
  const opened = await until(tab, `document.querySelector(".ui-select-content") !== null`);
  if (opened.timed_out) {
    const details = await evaluate(tab, `(() => ({
      trigger: ${trigger}?.getAttribute("aria-expanded"),
      activeTab: document.querySelector("#highbay-agents")?.dataset.tab,
      focus: document.activeElement?.getAttribute("aria-label"),
    }))()`);
    throw new Error(`the ${label} picker did not open: ${JSON.stringify(details)}`);
  }
  await evaluate(tab, `Promise.allSettled(document.querySelector(".ui-select-content")
    .getAnimations().map(effect => effect.finished))`);
}

// closeWorkspacePicker closes the active combobox with Escape.
async function closeWorkspacePicker(tab) {
  const escape = { key: "Escape", code: "Escape", windowsVirtualKeyCode: 27 };
  await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", ...escape }, tab.sessionId);
  await tab.dt.send("Input.dispatchKeyEvent", { type: "keyUp", ...escape }, tab.sessionId);
  const closed = await until(tab, 'document.querySelector(".ui-select-content") === null');
  if (closed.timed_out) throw new Error("the workspace picker did not close");
}

// checkPickerEnd verifies keyboard access to a new choice below the opening height.
async function checkPickerEnd(tab) {
  const cue = 'document.querySelector(".ui-select-content > .ui-scroll-cue")';
  const announced = await until(tab, `getComputedStyle(${cue}).visibility === "visible"`);
  if (announced.timed_out) {
    const geometry = await evaluate(tab, `(() => {
      const menu = document.querySelector(".ui-select-content");
      const rows = menu.querySelector(".ui-select-viewport");
      return { side: menu.dataset.side, openingHeight: menu.style.getPropertyValue("--select-opening-height"),
        height: rows.clientHeight, scrollHeight: rows.scrollHeight, scrollTop: rows.scrollTop };
    })()`);
    throw new Error(`the menu did not show a cue for choices below the visible rows: ${JSON.stringify(geometry)}`);
  }
  const key = { key: "End", code: "End", windowsVirtualKeyCode: 35 };
  await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", ...key }, tab.sessionId);
  await tab.dt.send("Input.dispatchKeyEvent", { type: "keyUp", ...key }, tab.sessionId);
  const reached = await until(tab, `(() => {
    const menu = document.querySelector(".ui-select-content");
    const last = Array.from(menu.querySelectorAll("[role=option]")).at(-1);
    if (last !== document.activeElement) return false;
    const bounds = menu.getBoundingClientRect();
    const row = last.getBoundingClientRect();
    return row.top >= bounds.top && row.bottom <= bounds.bottom &&
      getComputedStyle(${cue}).visibility === "hidden";
  })()`);
  if (reached.timed_out) throw new Error("End did not bring the appended choice into view");
}

// selectDockTab opens a tab by its accessible name.
async function selectDockTab(tab, name) {
  await evaluate(tab, `Array.from(document.querySelectorAll("#highbay-agents [role=tab]"))
    .find(item => item.textContent.trim().startsWith(${JSON.stringify(name)}))
    .dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }))`);
  await waitForPaint(tab);
}

// openTerminalDockFromRespond takes a waiting agent from Respond to the normal terminal dock.
async function openTerminalDockFromRespond(tab) {
  const options = `document.querySelector('[data-detail-pane] [aria-label="Respond options"]')`;
  const fullTerminal = `Array.from(document.querySelectorAll('[role="menuitem"]:not([data-disabled])'))
    .find(item => /^(Open full terminal|View terminal)$/.test(item.textContent.trim()))`;
  const restore = `document.querySelector('#highbay-agents [aria-label="Restore terminal"]')`;
  if ((await until(tab, `Boolean(${options})`)).timed_out) throw new Error("Respond options did not open");
  await evaluate(tab, `(${options}).focus(), (${options}).dispatchEvent(
    new KeyboardEvent("keydown", { key: "Enter", bubbles: true }))`);
  if ((await until(tab, `Boolean(${fullTerminal})`)).timed_out) throw new Error("Respond did not offer the full terminal");
  const expanded = await evaluate(tab, `(() => {
    const action = ${fullTerminal};
    const willExpand = action.textContent.trim() === "Open full terminal";
    action.click();
    return willExpand;
  })()`);
  if (expanded) {
    if ((await until(tab, `Boolean(${restore})`)).timed_out) throw new Error("The full terminal did not offer Restore terminal");
    await evaluate(tab, `(${restore}).click()`);
  }
}

// openActivityTerminal follows an available terminal action inside Activity.
async function openActivityTerminal(tab) {
  await selectDockTab(tab, "Activity");
  const action = `Array.from(document.querySelectorAll('.activity-panel-content:not([hidden]) button'))
    .find(button => /^(Open .*terminal|Respond)$/.test(button.textContent.trim()))`;
  if ((await until(tab, `!!(${action})`)).timed_out) throw new Error("Activity did not offer a terminal");
  const responds = await evaluate(tab, `(() => {
    const button = ${action};
    const opensRespond = button.textContent.trim() === "Respond";
    button.click();
    return opensRespond;
  })()`);
  if (responds) await openTerminalDockFromRespond(tab);
  if ((await until(tab, 'document.querySelector(".workspace-terminal") !== null')).timed_out) {
    throw new Error("Activity did not open the terminal view");
  }
}

// rosterPosition reads live row identities and the focused button's location.
function rosterPosition(tab, selector) {
  return evaluate(tab, `(() => {
    const rows = Array.from(document.querySelectorAll(${JSON.stringify(selector)}));
    const node = window.__rosterFocus;
    const { x, y } = node.getBoundingClientRect();
    return { focused: document.activeElement === node, x, y, rows: rows.map(row => row.textContent.trim()) };
  })()`);
}

// checkLiveRosterMembership keeps each recipient menu or terminal list open
// in turn while a worker joins. Switching tabs would dismiss the menus.
async function checkLiveRosterMembership(tab, origin, viewports, theme, captureDir) {
  const option = ".ui-select-content [role=option]";
  const cases = [
    { mode: "notify", picker: "Notify agent", focus: "Notify everyone", selector: option, vp: viewports[0] },
    { mode: "quick-message", picker: "Notify agent", focus: "Notify everyone", selector: option, vp: viewports[0] },
    { mode: "terminals", picker: "Switch terminal", focus: "Tester", selector: option, vp: viewports[0] },
    { mode: "switcher", picker: "Switch terminal", focus: "Tester", selector: option, vp: viewports.find(vp => vp.mobile) },
  ];
  const failures = [];
  let next;
  let transition;
  for (const spec of cases) {
    await setViewportAndTheme(tab, spec.vp, theme);
    const name = `identity-wake-spoof/roster-${spec.mode}`;
    if (next !== undefined) {
      await advanceStep(origin, `${name}-tester-present`);
      await waitForRenderedVersion(tab, origin, `${name}-tester-present`);
    }
    if (spec.mode === "quick-message") {
      await evaluate(tab, 'document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "j", ctrlKey: true, bubbles: true }))');
    } else {
      await openProjectChannel(tab);
      if (spec.picker === "Switch terminal") await openActivityTerminal(tab);
    }
    // The dock may still be sliding into place; measure the list after it stops.
    await waitForFiniteAnimations(tab, '(document.getElementById("highbay-agents")?.getAnimations() ?? [])',
      `${spec.mode} dock opening`);
    await openWorkspacePicker(tab, spec.picker);
    const focused = await until(tab, `(() => {
      const node = Array.from(document.querySelectorAll(${JSON.stringify(spec.selector)}))
        .find(item => item.textContent.trim().startsWith(${JSON.stringify(spec.focus)}));
      node?.focus();
      window.__rosterFocus = node;
      return node !== undefined && document.activeElement === node;
    })()`);
    if (focused.timed_out) throw new Error(`could not focus ${spec.focus} in ${spec.mode}`);
    const before = await rosterPosition(tab, spec.selector);
    const beforeSnapshot = spec.mode === "switcher" ? await collectMetrics(tab) : undefined;
    const beforeCapture = beforeSnapshot && captureDir ? "identity-wake-spoof/switcher-before-builder-joins.png" : "";
    if (beforeCapture) await capturePNG(tab, path.join(captureDir, beforeCapture));

    await advanceStep(origin, `${name}-builder-joins`);
    next = await waitForRenderedVersion(tab, origin, `${name}-builder-joins`);
    const after = await rosterPosition(tab, spec.selector);
    const afterCapture = captureDir ? `identity-wake-spoof/${spec.mode}-after-builder-joins.png` : "";
    if (beforeSnapshot) {
      // Measure the server update with the same dock and viewport on both
      // sides. Reopening the dock deliberately moves the workspace.
      transition = { beforeSnapshot, beforeCapture, afterCapture, liveMetrics: await collectMetrics(tab) };
    }
    const moved = Math.abs(after.x - before.x) > 1 || Math.abs(after.y - before.y) > 1;
    if (!after.focused || moved ||
        after.rows.length !== before.rows.length + 1 || !after.rows.at(-1).includes("Builder") ||
        JSON.stringify(after.rows.slice(0, -1)) !== JSON.stringify(before.rows)) {
      failures.push(`${spec.mode}: ${JSON.stringify({ before, after })}`);
    }
    if (afterCapture) await capturePNG(tab, path.join(captureDir, afterCapture));
    await checkPickerEnd(tab);
    await closeWorkspacePicker(tab);
    await openWorkspacePicker(tab, spec.picker);
    const reopened = await rosterPosition(tab, spec.selector);
    const firstBuilder = reopened.rows.findIndex(row => row.includes("Builder"));
    const tester = reopened.rows.findIndex(row => row.includes("Tester"));
    if (firstBuilder < 0 || tester <= firstBuilder) {
      failures.push(`${spec.mode} did not reopen in roster order: ${JSON.stringify(reopened.rows)}`);
    }
    await closeWorkspacePicker(tab);
    if (spec.mode === "quick-message") {
      await evaluate(tab, "document.querySelector('button[aria-label=\"Close quick message\"]').click()");
    } else {
      await closeAgentsDock(tab);
    }
  }
  if (failures.length > 0) throw new Error(`Roster arrival changed an open list:\n${failures.join("\n")}`);
  await setViewportAndTheme(tab, viewports[0], theme);
  await openProjectChannel(tab);
  await openActivityTerminal(tab);
  await evaluate(tab, `document.querySelector('#highbay-agents [role="separator"]').focus({ preventScroll: true })`);
  await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", key: "Home", code: "Home", windowsVirtualKeyCode: 36 }, tab.sessionId);
  await tab.dt.send("Input.dispatchKeyEvent", { type: "keyUp", key: "Home", code: "Home", windowsVirtualKeyCode: 36 }, tab.sessionId);
  await openWorkspacePicker(tab, "Switch terminal");
  await evaluate(tab, `Array.from(document.querySelectorAll(${JSON.stringify(option)}))
    .find(item => item.textContent.trim().startsWith("Tester")).focus()`);
  await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", key: "Enter", code: "Enter", windowsVirtualKeyCode: 13 }, tab.sessionId);
  await tab.dt.send("Input.dispatchKeyEvent", { type: "keyUp", key: "Enter", code: "Enter", windowsVirtualKeyCode: 13 }, tab.sessionId);
  await verifyTightTerminal(tab, 360, "Tester", viewports[0], theme, captureDir);
  await closeAgentsDock(tab);
  return { nextState: next, ...transition };
}

// checkLiveVerificationPicker keeps the earlier result selected while another
// person starts a check of the same build.
async function checkLiveVerificationPicker(tab, origin, captureDir, scenarioName) {
  const pickerRows = ".ui-select-content [role=option]";
  const address = await evaluate(tab, "location.href");
  await openWorkspacePicker(tab, "Verification run");
  const selected = await until(tab, `(() => {
    const choice = document.querySelector('${pickerRows}[aria-selected=true]');
    choice?.focus({ preventScroll: true });
    window.__rosterFocus = choice;
    return choice !== null && document.activeElement === choice;
  })()`);
  if (selected.timed_out) throw new Error("could not focus the earlier run in the picker");
  const before = await rosterPosition(tab, pickerRows);
  const name = `${scenarioName}/another-verification-accepted`;
  await advanceStep(origin, name);
  const next = await waitForRenderedVersion(tab, origin, name);
  const after = await rosterPosition(tab, pickerRows);
  if (captureDir) await capturePNG(tab, path.join(captureDir, scenarioName, "run-picker-with-live-arrival.png"));
  await checkPickerEnd(tab);
  await closeWorkspacePicker(tab);
  await openWorkspacePicker(tab, "Verification run");
  const reopened = await rosterPosition(tab, pickerRows);
  await closeWorkspacePicker(tab);
  const runLabels = (rows) => JSON.stringify(rows.map(row => row.replace(/ · Current build$/, "")));
  if (!after.focused || Math.abs(after.x - before.x) > 1 || Math.abs(after.y - before.y) > 1 ||
      after.rows.length !== before.rows.length + 1 ||
      runLabels(after.rows.slice(0, -1)) !== runLabels(before.rows) ||
      runLabels(reopened.rows.slice(1)) !== runLabels(before.rows) ||
      await evaluate(tab, "location.href") !== address) {
    throw new Error(`a new verification moved the focused run or changed the selected evidence: ${JSON.stringify({ before, after, reopened })}`);
  }
  return next;
}

// Opening Project channel from a quick message switches the shared panel
// from Activity and removes the quick composer in the first frame.
async function checkQuickMessageHandoff(tab) {
  await selectDockTab(tab, "Activity");
  const height = await evaluate(tab, `document.querySelector("#highbay-agents").offsetHeight`);
  await evaluate(tab, `document.body.dispatchEvent(new KeyboardEvent("keydown", { key: "j", ctrlKey: true, bubbles: true }))`);
  const ready = await until(tab, `Boolean(${quickMessageOpenChannel})`);
  if (ready.timed_out) throw new Error("quick message did not offer Open channel");
  await openWithoutOverlay(tab, `(${quickMessageOpenChannel}).click()`, ".quick-message-popover",
    "quick message stayed over the Project channel composer after Open channel");
  const channel = await until(tab, 'document.querySelector("#highbay-agents[data-tab=channel]") !== null');
  if (channel.timed_out) throw new Error("quick message did not open Project channel");
  if (await evaluate(tab, `document.querySelector("#highbay-agents").offsetHeight`) !== height) {
    throw new Error("Switching to Project channel moved the panel");
  }
}

// Check that suggestions are reachable even above a short dock, and that
// dismissing or inserting one leaves the reader in the same draft.
async function checkChannelMentions(tab, viewports, themes) {
  const composer = 'document.querySelector(".workspace-channel-compose textarea")';
  const grip = 'document.querySelector("#highbay-agents .ui-dock-grip")';
  const menu = ".channel-mention-menu";
  const original = await evaluate(tab, `${composer}.value`);
  const writeDraft = (words) => evaluate(tab, `(() => {
    const field = ${composer};
    const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value").set;
    field.focus();
    setter.call(field, ${JSON.stringify(words)});
    field.dispatchEvent(new Event("input", { bubbles: true }));
  })()`);
  const phone = withCompactPhoneViewport(viewports).find(({ height, mobile }) => mobile && height === 667);
  await setViewportAndTheme(tab, phone, themes.at(-1), "reduce");
  await evaluate(tab, `${grip}.dispatchEvent(new KeyboardEvent("keydown", { key: "Home", bubbles: true }))`);
  for (const [key, query, expected] of [
    ["Escape", "@", "@"],
    ["Enter", "@Architect", "@Architect "],
  ]) {
    await writeDraft(query);
    const offers = await until(tab, 'document.querySelector(".channel-mention-menu [aria-selected=true]") !== null');
    if (offers.timed_out) throw new Error("the Project channel mention picker did not appear");
    await waitForPaint(tab);
    const hidden = await evaluate(tab, `Array.from(document.querySelectorAll("${menu} [role=option]")).flatMap(option => {
      const { left, right, top, bottom } = option.getBoundingClientRect();
      const hit = document.elementFromPoint((left + right) / 2, (top + bottom) / 2);
      return left < 0 || right > innerWidth || top < 0 || bottom > innerHeight || !option.contains(hit)
        ? [option.textContent] : [];
    })`);
    if (hidden.length > 0) throw new Error(`Project channel clipped mention choices: ${hidden.join(", ")}`);
    await openWithoutOverlay(tab, `${composer}.dispatchEvent(new KeyboardEvent("keydown", {
      key: ${JSON.stringify(key)}, bubbles: true, cancelable: true,
    }))`, menu, `mention suggestions stayed over Project channel after ${key}`);
    const continued = await evaluate(tab, `document.activeElement === ${composer} &&
      ${composer}.value === ${JSON.stringify(expected)} && !${composer}.hasAttribute("aria-activedescendant") &&
      document.querySelector("#highbay-agents[data-state=open][data-tab=channel]") !== null`);
    if (!continued) throw new Error(`Project channel did not keep the draft and composer focus after ${key}`);
  }
  await writeDraft(original);
  await evaluate(tab, `${grip}.dispatchEvent(new MouseEvent("dblclick", { bubbles: true }))`);
  await setViewportAndTheme(tab, viewports[0], themes[0]);
}

// exerciseIdentityReply responds to an Architect @You question via either the
// ArrivalToast or Needs you, checks the exact composer in Respond, and
// compares the sent reply_to with the original channel post.
async function exerciseIdentityReply(tab, question, answer, opts = {}) {
  const prefer = opts.prefer || "needs_you";
  let opened = "";
  async function openFromNeedsYou() {
    const toggleClicked = await evaluate(
      tab,
      `(() => {
        const toggle = document.querySelector("#highbay-needs-you-toggle");
        if (!toggle) return false;
        toggle.click();
        return true;
      })()`
    );
    if (!toggleClicked) {
      throw new Error("identity-wake-spoof: #highbay-needs-you-toggle missing");
    }
    const trayReady = await until(
      tab,
      "document.querySelector('#highbay-needs-you-tray .needs-you-tray-item[data-kind=\"person_question\"]') !== null",
      5000
    );
    if (trayReady.timed_out) {
      throw new Error("identity-wake-spoof: NeedsYouTray showed no waiting message item");
    }
    const clickedReply = await evaluate(
      tab,
      `(() => {
        const items = Array.from(document.querySelectorAll("#highbay-needs-you-tray .needs-you-tray-item[data-kind='person_question']"));
        const item = items.find((el) => el.querySelector(".needs-you-tray-summary")?.textContent.includes(${JSON.stringify(question)}));
        const btn = item?.querySelector("button[data-variant='secondary']");
        if (!btn || !/^(Respond|Continue)$/.test((btn.textContent || "").trim())) return false;
        btn.click();
        return true;
      })()`
    );
    if (!clickedReply) {
      throw new Error("identity-wake-spoof: NeedsYouTray had no Architect Reply button");
    }
  }
  if (prefer === "arrival_toast") {
    const toastReady = await until(tab, "document.querySelector('#highbay-arrival-toast') !== null", 5000);
    if (toastReady.timed_out) {
      throw new Error("identity-wake-spoof: ArrivalToast did not appear for question reply");
    }
    const reply = 'document.querySelector("#highbay-arrival-toast button[data-variant=primary]")';
    const canReply = await evaluate(tab, `(${reply})?.textContent.trim() === "Respond"`);
    if (!canReply) {
      throw new Error("identity-wake-spoof: Reply button missing on ArrivalToast");
    }
    await openWithoutOverlay(tab, `${reply}.click()`, "#highbay-arrival-toast",
      "identity-wake-spoof: the arrival notice stayed over Respond after Reply");
    opened = "arrival_toast";
  } else {
    await openFromNeedsYou();
    opened = "needs_you";
  }

  const scope = '[data-response-kind="question"]';
  const field = JSON.stringify(`${scope} textarea`);
  const send = JSON.stringify(`${scope} button[type=submit]:not(:disabled)`);
  const questionOpened = await until(tab, `(() => {
    const section = document.querySelector(${JSON.stringify(scope)});
    return section !== null && document.activeElement === document.querySelector(${field}) &&
      section.querySelector(".response-question .channel-body")?.textContent.includes(${JSON.stringify(question)});
  })()`);
  if (questionOpened.timed_out) throw new Error(`Reply from ${opened} did not focus the exact composer in Respond`);

  if (opts.captureDir && opts.capturePrefix && opts.viewports && opts.themes) {
    await measureAndCaptureViewports(
      tab, opts.captureDir, opts.scenarioName, opts.capturePrefix, withCompactPhoneViewport(opts.viewports), opts.themes
    );
  }

  const original = await evaluate(tab, `(() => {
    const section = document.querySelector(${JSON.stringify(scope)});
    const link = Array.from(section?.querySelectorAll("button") ?? [])
      .find(button => button.textContent.trim() === "Project channel");
    link?.click();
    return link !== undefined;
  })()`);
  if (!original) throw new Error("The reply did not keep a link to the original question");
  const source = await until(tab, `(() => {
    const row = document.activeElement;
    if (!row?.matches(".channel-line[data-highlighted]") ||
        !row.querySelector(".channel-body")?.textContent.includes(${JSON.stringify(question)})) return null;
    return { sender: row.querySelector(".channel-from")?.textContent.trim(), seq: Number(row.id.split(":").at(-1)) };
  })()`);
  if (source.timed_out || !source.value.sender || !Number.isInteger(source.value.seq) || source.value.seq < 1) {
    throw new Error("The reply's source link did not focus the exact question post");
  }
  await openFromNeedsYou();
  if ((await until(tab, `document.activeElement === document.querySelector(${field})`)).timed_out) {
    throw new Error("Reopening the question did not focus its reply field");
  }
  const typed = await evaluate(tab, `(() => {
    const ta = document.querySelector(${field});
    if (!ta) return false;
    ta.focus();
    const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value").set;
    setter.call(ta, ${JSON.stringify(answer)});
    ta.dispatchEvent(new Event("input", { bubbles: true }));
    return true;
  })()`);
  if (!typed) throw new Error("Respond did not keep the reply field after reading the original post");
  if ((await until(tab, `Boolean(document.querySelector(${send}))`, 3000)).timed_out) {
    throw new Error("Send did not enable after typing the reply");
  }
  const submitKey = { key: "Enter", code: "Enter", windowsVirtualKeyCode: 13, modifiers: 2 };
  const focusBeforeSubmit = await evaluate(tab, "document.activeElement?.tagName ?? null");
  await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", ...submitKey }, tab.sessionId);
  await tab.dt.send("Input.dispatchKeyEvent", { type: "keyUp", ...submitKey }, tab.sessionId);
  const posted = await until(tab, `(() => {
    const receipt = document.querySelector(".response-confirmation");
    return receipt?.textContent.includes("Sent to Architect") && document.activeElement === receipt &&
      document.querySelector(${field}) === null;
  })()`);
  if (posted.timed_out || tab.lastTeamReplyTo !== source.value.seq) {
    // Separate a refused or unanswered request, a missing receipt, and focus
    // that went elsewhere, from public fixture facts only.
    const page = await evaluate(tab, `(() => {
      const receipt = document.querySelector(".response-confirmation");
      const active = document.activeElement;
      const dock = document.getElementById("highbay-agents");
      return {
        receipt: receipt !== null, receiptSent: receipt?.textContent.includes("Sent to Architect") === true,
        field: document.querySelector(${field}) !== null,
        receiptFocused: receipt !== null && active === receipt, bodyFocused: active === document.body,
        activeTag: active?.tagName ?? null, activeClass: String(active?.className ?? "").split(" ")[0],
        dockTab: dock?.dataset.tab ?? null, dockState: dock?.dataset.state ?? null,
      };
    })()`);
    const diagnostic = {
      status: tab.lastTeamStatus ?? null, network: tab.lastTeamFailure ?? null, focusBeforeSubmit, ...page,
    };
    throw new Error(`Respond did not post a reply to question ${source.value.seq} and focus its receipt (sent ${tab.lastTeamReplyTo}): ${JSON.stringify(diagnostic)}`);
  }
  return { opened, sender: source.value.sender, sent: true, reply_prebound: true, composer_focused: true };
}

// Let Respond finish returning to the workspace before measuring the next server event.
async function waitForReplyReturn(tab) {
  const returned = await until(tab, 'document.querySelector("[data-response-pane]") === null');
  if (returned.timed_out) throw new Error("Respond did not return to the workspace after sending the answer");
  await waitForPaint(tab);
}

// exploreFailedDesignSubtabs visits all five Design Studio tabs on a broken Goa
// design, proving Design checks stay visible across All flows, Architecture,
// and Contracts with zero dead FLOWS 0 / Filter flows chrome while Goa source
// and Design doc remain readable.
async function exploreFailedDesignSubtabs(tab, captureDir, scenarioName, viewports, themes) {
  const specs = [
    { key: "overview", label: /^all flows$/i, ready: "document.body.innerText.includes('Design checks')" },
    { key: "architecture", label: /^architecture$/i, ready: "document.body.innerText.includes('Design checks')" },
    { key: "contracts", label: /^contracts$/i, ready: "document.body.innerText.includes('Design checks')" },
    { key: "goa_source", label: /^goa source$/i, ready: "document.body.innerText.includes('MissingStatusType')" },
    { key: "design_doc", label: /^design doc$/i, ready: "document.body.innerText.includes('Library design')" },
  ];
  const tabReports = [];
  const checks = {};
  for (const item of specs) {
    await setViewportAndTheme(tab, viewports[0], themes[0]);
    const clicked = await evaluate(
      tab,
      `(() => {
        const re = new RegExp(${JSON.stringify(item.label.source)}, "i");
        const candidates = Array.from(document.querySelectorAll(".view-tabs a, .view-tabs button, nav a, [role='tab']"));
        const el = candidates.find((n) => re.test((n.textContent || "").trim()));
        if (el) { el.click(); return true; }
        return false;
      })()`
    );
    if (!clicked) {
      throw new Error(`${scenarioName}: failed-design tab ${item.key} missing`);
    }
    const ready = await until(tab, item.ready, 10000);
    if (ready.timed_out) {
      throw new Error(`${scenarioName}: failed-design tab ${item.key} did not render expected content`);
    }
    await waitForPaint(tab);
    checks[item.key] = await evaluate(
      tab,
      `(() => {
        const text = document.body?.innerText || "";
        return {
          has_design_checks: text.includes("Design checks"),
          has_eval_failed_copy: text.includes("This design could not be evaluated."),
          has_diagnostic: text.includes("System design evaluation failed while compiling the design."),
          has_raw_diagnostic: text.includes("MissingStatusType"),
          has_quick_links: text.includes("Browse Goa source") && text.includes("Read Design doc"),
          has_dead_flows_chrome:
            text.includes("Filter flows") ||
            text.includes("The evaluation contains no flows") ||
            /\\bFLOWS\\s+0\\b/.test(text),
          has_dead_arch_placeholder: text.includes("Architecture is available after"),
          has_source_code: text.includes("services/catalog/design/design.go") && text.includes("MissingStatusType"),
          has_doc_prose: text.includes("Library design") && text.includes("catalog"),
        };
      })()`
    );
    const { viewportMetrics, captures } = await measureAndCaptureViewports(
      tab,
      captureDir,
      scenarioName,
      `failed-${item.key}`,
      viewports,
      themes
    );
    tabReports.push({
      tab: item.key,
      metrics: viewportMetrics[viewports[0].name],
      viewport_metrics: viewportMetrics,
      captures,
    });
  }
  return { tabs: tabReports, checks };
}

// checkStartupReviewPane gives the real Build one fixture proposal in a
// separate reader's tab. Only that tab's first workspace response is changed,
// so the existing repair journey keeps its real verification inputs.
async function checkStartupReviewPane(buildTab, origin, captureDir) {
  const tab = await openTab(buildTab.dt);
  const send = (method, params) => tab.dt.send(method, params, tab.sessionId);
  const opener = 'document.querySelector("[data-startup-resource]")';
  const pane = 'document.querySelector(".startup-review [data-detail-pane]")';
  try {
    await send("Fetch.enable", { patterns: [{
      urlPattern: origin + "/workspace/overview*", requestStage: "Response",
    }] });
    const [response] = await Promise.all([
      tab.dt.waitForEvent(event => event.sessionId === tab.sessionId && event.method === "Fetch.requestPaused",
        "the startup review workspace response"),
      navigate(tab, origin + "/views?view=build&focus=service-startup"),
    ]);
    const { requestId, responseStatusCode } = response.params;
    if (responseStatusCode !== 200) throw new Error("startup review: workspace request was refused");
    const body = await send("Fetch.getResponseBody", { requestId });
    const workspace = JSON.parse(Buffer.from(body.body, body.base64Encoded ? "base64" : "utf8").toString("utf8"));
    const progress = workspace.open_build?.target_progress;
    if (!progress) throw new Error("startup review: the fixture has no Build target");
    const source = ".env.example";
    progress.service_startup = { progress: { state: "first_review", proposal: {
      target_id: progress.target.id, source_commit: progress.target.project_commit, version: "startup-review-fixture",
      source_revisions: { [source]: "a".repeat(40) }, development_sources: { [source]: ["CATALOG_URL"] },
      commands: { catalog: "cmd/catalog" },
      setup: { dependencies: {}, services: { catalog: {
        args: [], env: { CATALOG_URL: [{ source: { kind: "development_env", value: "CATALOG_URL" } }] },
        listeners: ["http"], readiness: { listener: "http", check: { kind: "http", value: "/health" } },
        sources: [{ file: source, section: "Catalog development" }],
      } } },
    } } };
    await send("Fetch.fulfillRequest", {
      requestId, responseCode: 200, responseHeaders: [{ name: "Content-Type", value: "application/json" }],
      body: Buffer.from(JSON.stringify(workspace)).toString("base64"),
    });
    if ((await until(tab, opener + " !== null")).timed_out) {
      throw new Error("startup review: Verify did not show the proposal");
    }
    await send("Fetch.disable", {});

    for (const viewport of [{ name: "laptop", width: 1280, height: 820 }, { name: "phone", width: 390, height: 844, mobile: true }]) {
      for (const theme of ["light", "dark"]) {
        const name = "startup-review-" + viewport.name + "-" + theme;
        await setViewportAndTheme(tab, viewport, theme, "reduce");
        await evaluate(tab, opener + ".focus(), " + opener + ".click()");
        if ((await until(tab, pane + "?.querySelector('h2') === document.activeElement")).timed_out) {
          throw new Error(name + ": service details did not take focus");
        }
        await waitForPaint(tab);
        const geometry = await evaluate(tab, `(function () {
          const panel = ${pane};
          const box = panel.getBoundingClientRect();
          const back = panel.querySelector(".dp-back");
          return {
            paneLeft: box.left, paneRight: box.right, width: innerWidth,
            reviewRight: document.querySelector(".startup-review").getBoundingClientRect().right,
            controlsRight: document.querySelector(".build-stage-actions").getBoundingClientRect().right,
            backVisible: back.getClientRects().length > 0,
            detailText: panel.querySelector(".startup-resource-details").innerText,
          };
        })()`);
        if (Math.abs(geometry.paneRight - geometry.width) > 1 ||
            (viewport.mobile
              ? Math.abs(geometry.paneLeft) > 1 || !geometry.backVisible
              : geometry.backVisible || Math.max(geometry.reviewRight, geometry.controlsRight) > geometry.paneLeft + 1)) {
          throw new Error(name + ": service details have incorrect geometry or Back visibility " + JSON.stringify(geometry));
        }
        if (!geometry.detailText.includes("CATALOG_URL · from your launch environment")) {
          throw new Error(name + ": the same variable should appear once in its Environment row");
        }
        if (captureDir) await capturePNG(tab, path.join(captureDir, "verify-repair-recovery", name + ".png"));
        const close = viewport.mobile ? ".dp-back" : ".dp-close";
        await evaluate(tab, pane + ".querySelector(" + JSON.stringify(close) + ").click()");
        if ((await until(tab, pane + " === null && document.activeElement === " + opener)).timed_out) {
          throw new Error(name + ": closing the pane did not return to the review");
        }
      }
    }
  } finally {
    await closeTab(tab);
    await buildTab.dt.send("Page.bringToFront", {}, buildTab.sessionId);
  }
}

// requireCurrentEvidenceLink keeps one destination for the current run while
// permitting links to specific runs and flows.
async function requireCurrentEvidenceLink(tab) {
  const duplicates = await evaluate(tab, `(() => {
    const evidence = Array.from(document.querySelectorAll(".verdict-tabs a"))
      .find(link => link.textContent.trim() === "Evidence & runs");
    if (!evidence) throw new Error("Evidence & runs is missing from Validate");
    return Array.from(document.querySelectorAll("main a"))
      .filter(link => link !== evidence && link.href === evidence.href)
      .map(link => link.textContent.trim());
  })()`);
  if (duplicates.length > 0) {
    throw new Error(`Validate repeats the current evidence destination: ${duplicates.join(", ")}`);
  }
}

// checkFailedEvidenceKeyboard uses the adjacent tabs to open the failed run
// on a phone viewport and return to its scenario summary.
async function checkFailedEvidenceKeyboard(tab, viewport, theme) {
  await setViewportAndTheme(tab, viewport, theme);
  for (const { from, to, modifiers, ready } of [
    { from: "Overview", to: "Evidence & runs", modifiers: 0, ready: ".verification-evidence" },
    { from: "Evidence & runs", to: "Overview", modifiers: 8, ready: ".verification-record" },
  ]) {
    await evaluate(tab, `Array.from(document.querySelectorAll(".verdict-tabs a"))
      .find(link => link.textContent.trim() === ${JSON.stringify(from)}).focus()`);
    const press = async (key, windowsVirtualKeyCode, modifiers = 0) => {
      const event = { key, code: key, windowsVirtualKeyCode, modifiers };
      await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", ...event }, tab.sessionId);
      await tab.dt.send("Input.dispatchKeyEvent", { type: "keyUp", ...event }, tab.sessionId);
    };
    await press("Tab", 9, modifiers);
    const focused = await evaluate(tab, `document.activeElement.matches(".verdict-tabs a") &&
      document.activeElement.textContent.trim()`);
    if (focused !== to) throw new Error(`Validate keyboard order from ${from} reached ${focused}, expected ${to}`);
    await press("Enter", 13);
    const visible = await until(tab, `document.querySelector(${JSON.stringify(ready)}) !== null &&
      document.querySelector('.verdict-tabs [aria-current="page"]')?.textContent.trim() === ${JSON.stringify(to)}`);
    if (visible.timed_out) throw new Error(`Validate did not open ${to} from the keyboard`);
  }
}

// replyToFailedCheck reopens an attached draft, posts from Build, and leaves a
// separate unsent reply to recover when the same check later leaves Build.
async function replyToFailedCheck(tab, beforeAssignment, captureDir, viewports, themes) {
  if (beforeAssignment === undefined || !(await evaluate(tab, `performance.timeOrigin === ${beforeAssignment.timeOrigin} &&
      document.querySelector("#build-stage-detail")?.getAttribute("data-build-row") === "verify"`))) {
    throw new Error("Verify reopened or refreshed instead of observing the repair assignment on the open screen");
  }
  const row = `Array.from(document.querySelectorAll('main li[data-verification-check]')).find(line =>
    line.dataset.verificationRun === ${JSON.stringify(beforeAssignment.runID)} &&
    Array.from(line.querySelectorAll('button')).some(button => button.textContent.trim() === 'Reply'))`;
  if ((await until(tab, `Boolean(${row})`)).timed_out) {
    throw new Error("the assigned Builder's public failed check has no Reply action");
  }
  if ((await until(tab, `(() => {
    const summary = (${row})?.closest('[data-verification-summary]');
    if (!summary || summary.querySelectorAll('[data-verification-reason]').length !== 1) return false;
    const checks = [...summary.querySelectorAll('li[data-verification-check]')];
    const title = summary.querySelector('.build-failure-flow')?.textContent;
    const actions = checks.map(check => [...check.querySelectorAll('button')]
      .find(button => button.textContent.trim() === 'Reply')?.getAttribute('aria-label'));
    return title === 'See whether a book is available to reserve' &&
      checks.length === 3 && checks.every(check => !check.firstElementChild.textContent.includes(title)) &&
      actions.every(action => action?.startsWith('Reply about ') && action.endsWith(title)) &&
      new Set(actions).size === 3;
  })()`)).timed_out) {
    throw new Error("the shared diagnostic and flow title did not preserve three named reply destinations");
  }
  const { run, scenario, check, diagnostic, build } = await evaluate(tab, `(() => {
    const line = ${row};
    Array.from(line.querySelectorAll('button')).find(button => button.textContent.trim() === 'Reply').click();
    return { run: line.dataset.verificationRun, scenario: line.dataset.verificationScenario,
      check: line.dataset.verificationCheck, diagnostic: document.getElementById(line.getAttribute('aria-describedby'))?.textContent,
      build: location.href };
  })()`);
  const line = `Array.from(document.querySelectorAll('main li[data-verification-check]')).find(line =>
    line.dataset.verificationRun === ${JSON.stringify(run)} && line.dataset.verificationScenario === ${JSON.stringify(scenario)} &&
    line.dataset.verificationCheck === ${JSON.stringify(check)})`;
  if ((await until(tab, `document.activeElement === (${line})?.querySelector('textarea')`)).timed_out) {
    throw new Error("opening a failed-check reply did not focus its in-place composer");
  }
  const replyLabel = await evaluate(tab, `(() => {
    const form = (${line}).querySelector('form');
    const label = form?.querySelector('p')?.textContent;
    return !form?.closest('[role="alert"]') && form?.querySelector('textarea')?.getAttribute('aria-label') === label ? label : null;
  })()`);
  const replyDestination = " in Project channel";
  if (!replyLabel?.startsWith("Reply to Builder") || !replyLabel.endsWith(replyDestination)) {
    throw new Error("the composer did not name the Builder and Project channel before sending");
  }
  const words = "Please confirm the expected result for this check.";
  const fileName = "verification-notes-for-the-reservation-availability-check-after-update.txt";
  async function saveReplyDraft(text, attachment) {
    await tab.dt.send("Input.insertText", { text }, tab.sessionId);
    await evaluate(tab, `(() => {
      const input = (${line}).querySelector('input[type=file]');
      const selected = new DataTransfer();
      selected.items.add(new File(['Fixture notes about the failing check.'], ${JSON.stringify(attachment)}, {type: 'text/plain'}));
      input.files = selected.files;
      input.dispatchEvent(new Event('change', {bubbles: true}));
    })()`);
    const saved = await until(tab, `new Promise((resolve, reject) => {
      const open = indexedDB.open('highbay-verification-replies');
      open.onerror = () => reject(open.error);
      open.onsuccess = () => {
        const db = open.result;
        const read = db.transaction('drafts').objectStore('drafts').getAll();
        read.onerror = () => { db.close(); reject(read.error); };
        read.onsuccess = () => {
          const found = read.result.some(draft => draft.words === ${JSON.stringify(text)} &&
            draft.files.some(file => file.name === ${JSON.stringify(attachment)}));
          db.close();
          resolve(found);
        };
      };
    })`);
    if (saved.timed_out) throw new Error("the failed-check draft did not save both its words and its file");
  }

  await saveReplyDraft(words, fileName);
  await captureVerificationReplyViews(tab, line, captureDir, "reply-beside-check", viewports, themes);
  await reloadWorkspace(tab);
  const verifyTab = 'document.querySelector("[data-build-stage=verify]")';
  if ((await until(tab, `Boolean(${verifyTab})`)).timed_out) throw new Error("reload did not return to Build");
  await evaluate(tab, `${verifyTab}.click()`);
  const openDraft = `Array.from((${line})?.querySelectorAll('button') ?? [])
    .find(button => button.textContent.trim() === 'Open reply draft')`;
  if ((await until(tab, `Boolean(${openDraft})`)).timed_out) throw new Error("Build lost the saved reply on reload");
  await evaluate(tab, `(${openDraft}).click()`);
  const restored = await until(tab, `(() => {
    const exact = ${line};
    const editor = exact?.querySelector('textarea');
    return editor?.value === ${JSON.stringify(words)} && document.activeElement === editor &&
      exact.querySelector('[aria-label="Attached files"]').textContent.includes(${JSON.stringify(fileName)});
  })()`);
  if (restored.timed_out) throw new Error("the reopened check did not restore the same draft words and file");
  const sentBefore = tab.sentMessageRequests;
  await evaluate(tab, `(${line}).querySelector('button[type=submit]').click()`);
  const receipt = await until(tab, `(() => {
    const confirmation = (${line})?.querySelector('.verification-reply');
    return location.href === ${JSON.stringify(build)} && document.activeElement === confirmation &&
      confirmation?.querySelector('[role=status]')?.textContent.includes('Sent to Builder');
  })()`);
  if (receipt.timed_out || tab.sentMessageRequests !== sentBefore + 1) {
    throw new Error("the failed-check reply did not confirm one request in Build");
  }
  await evaluate(tab, `(${line}).querySelector('.verification-reply button').click()`);
  const showLine = `Array.from(document.querySelectorAll('#highbay-agents .channel-message')).filter(message =>
    message.textContent.includes(${JSON.stringify(words)}) &&
    message.querySelector('[aria-label="Attached files"]')?.textContent.includes(${JSON.stringify(fileName)}) &&
    message.querySelector('blockquote')?.textContent.trim() === ${JSON.stringify(diagnostic)}).flatMap(message =>
      Array.from(message.querySelectorAll('a')).filter(link => link.textContent.trim() === 'Show line'))`;
  if ((await until(tab, `(${showLine}).length === 1`)).timed_out) {
    throw new Error("Project channel did not show the exact posted reply once");
  }
  const reference = await evaluate(tab, `(() => {
    const link = (${showLine})[0];
    const query = new URL(link.href).searchParams;
    if (query.get('verdict') !== ${JSON.stringify(run)} || query.get('scenario') !== ${JSON.stringify(scenario)} ||
        query.get('check') !== ${JSON.stringify(check)}) throw new Error('Show line linked to a different failed check');
    link.click();
    return link.href;
  })()`);
  if ((await until(tab, `location.href === ${JSON.stringify(build)} && document.activeElement === (${line})`)).timed_out) {
    throw new Error("Show line did not return focus to the original failed check in Build");
  }
  const { result: { objectId } } = await tab.dt.send("Runtime.evaluate", { expression: line }, tab.sessionId);
  const { nodes: [accessibleCheck] } = await tab.dt.send("Accessibility.getPartialAXTree", {
    objectId, fetchRelatives: false,
  }, tab.sessionId);
  await tab.dt.send("Runtime.releaseObject", { objectId }, tab.sessionId);
  if (accessibleCheck?.description?.value !== diagnostic) {
    throw new Error("the focused failed check did not expose its shared diagnostic to assistive technology");
  }
  await closeAgentsDock(tab);

  await reloadWorkspace(tab);
  if ((await until(tab, `Boolean(${verifyTab})`)).timed_out) throw new Error("reload did not reopen the Build tabs");
  await evaluate(tab, `${verifyTab}.click()`);
  const reply = `Array.from((${line})?.querySelectorAll('button') ?? []).find(button => button.textContent.trim() === 'Reply')`;
  if ((await until(tab, `Boolean(${reply})`)).timed_out) throw new Error("the same check did not offer a new reply after posting");
  await evaluate(tab, `(${reply}).click()`);
  const followupEditor = `(${line})?.querySelector('textarea')`;
  if ((await until(tab, `document.activeElement === ${followupEditor}`)).timed_out) throw new Error("the new saved reply did not focus");
  const savedWords = "One more question about this failed check.";
  const savedFile = "verification-follow-up.txt";
  if ((await evaluate(tab, `(${followupEditor}).getAttribute('aria-label')`)) !== replyLabel) {
    throw new Error("the follow-up reopened with a different Builder or destination");
  }
  const savedRecipient = replyLabel.slice("Reply to ".length, -replyDestination.length);
  await saveReplyDraft(savedWords, savedFile);
  // Leave the draft available before the existing journey selects the Builder's
  // service row. The transition compares the same Verify controls on both sides.
  const postsBeforeClose = tab.sentMessageRequests;
  await evaluate(tab, `Array.from((${line}).querySelectorAll('button'))
    .find(button => button.textContent.trim() === 'Close').click()`);
  if ((await until(tab, `Boolean(${openDraft}) && document.activeElement === (${openDraft}) && !(${followupEditor})`)).timed_out ||
      tab.sentMessageRequests !== postsBeforeClose) {
    throw new Error("closing the composer did not keep the unsent reply on its original check");
  }
  return { reference, diagnostic, savedWords, savedFile, savedRecipient };
}

// checkFailedReplyInterruption loses a real post receipt and exercises the
// same failed check as its Builder assignment, stored draft and active tab change.
async function checkFailedReplyInterruption(buildTab, captureDir, viewports, themes, testDirectory) {
  const buildURL = await evaluate(buildTab, "location.href");
  const origin = new URL(buildURL).origin;
  const tab = await openTab(buildTab.dt);
  const send = (method, params) => tab.dt.send(method, params, tab.sessionId);
  const pauseResponse = (path, label) => {
    return tab.dt.waitForEvent(event => event.sessionId === tab.sessionId && event.method === "Fetch.requestPaused" &&
      new URL(event.params.request.url).pathname === path, label);
  };
  const respond = (requestId, responseCode, value) => send("Fetch.fulfillRequest", {
    requestId, responseCode, responseHeaders: [
      { name: "Content-Type", value: "application/json" },
      ...(responseCode === 502 ? [{ name: "goa-error", value: value.name }] : []),
    ],
    body: Buffer.from(JSON.stringify(value)).toString("base64"),
  });
  const verify = 'document.querySelector("[data-build-stage=verify]")';
  const openVerify = async (reader = tab) => {
    if ((await until(reader, `Boolean(${verify})`)).timed_out) throw new Error("the interrupted reply could not reopen Verify");
    await evaluate(reader, `${verify}.click()`);
  };
  const action = (row, name) => `Array.from((${row})?.querySelectorAll('button') ?? []).find(button =>
    button.textContent.trim() === ${JSON.stringify(name)})`;
  const words = "Please check why this service returned that result.";
  const fileName = "_".repeat(20) + "verification-followup-" + "é".repeat(40) + ".txt";
  const fileBytes = "Notes about the failed check.\nOne line for the Builder.\n";
  // Replace only this check's generation once the live workspace advances.
  // The real server still owns the accepted post and the original assignment.
  await send("Page.addScriptToEvaluateOnNewDocument", { source: `(() => {
    const read = window.fetch;
    window.fetch = async (...args) => {
      const response = await read(...args);
      const configured = sessionStorage.getItem("test-reply-assignment");
      if (!configured || !response.ok || new URL(response.url).pathname !== "/workspace/overview") return response;
      const { run, scenario, check, generation, previousVersion } = JSON.parse(configured);
      const workspace = await response.json();
      const verification = workspace.open_build?.target_progress?.verification;
      const attempts = [verification?.repair_attempt, verification?.latest_attempt].filter(attempt => attempt?.run_id === run);
      if (workspace.version !== previousVersion) {
        for (const attempt of attempts) {
          const failure = attempt.failure_reasons.find(item =>
            item.check?.scenario_id === scenario && item.check.check_index === check);
          if (failure?.builder) failure.builder.generation = generation;
        }
      }
      return new Response(JSON.stringify(workspace), { status: response.status, headers: response.headers });
    };
  })()` });
  try {
    await setViewportAndTheme(tab, viewports[0], themes[0]);
    await navigate(tab, buildURL);
    await openVerify();
    // Use a sibling check so the first check keeps its separate archive draft.
    const rows = `document.querySelectorAll('[data-verification-summary] li[data-verification-check]')`;
    if ((await until(tab, `Boolean(${action(`${rows}[1]`, "Reply")})`)).timed_out) {
      throw new Error("Verify did not offer a reply on the second public failed check");
    }
    const { verificationRun: run, verificationScenario: scenario, verificationCheck: check } =
      await evaluate(tab, `({ ...${rows}[1].dataset })`);
    const row = `Array.from(${rows}).find(line => line.dataset.verificationRun === ${JSON.stringify(run)} &&
      line.dataset.verificationScenario === ${JSON.stringify(scenario)} && line.dataset.verificationCheck === ${JSON.stringify(check)})`;
    const editor = `(${row})?.querySelector('textarea')`;
    const submit = `(${row})?.querySelector('button[type="submit"]')`;
    await evaluate(tab, `(${action(row, "Reply")}).click()`);
    if ((await until(tab, `document.activeElement === (${editor})`)).timed_out) throw new Error("the second reply did not focus");
    await send("Input.insertText", { text: words });
    await evaluate(tab, `(() => {
      const input = (${row}).querySelector('input[type=file]');
      const selected = new DataTransfer();
      selected.items.add(new File([${JSON.stringify(fileBytes)}], ${JSON.stringify(fileName)}, { type: 'text/plain' }));
      input.files = selected.files;
      input.dispatchEvent(new Event('change', { bubbles: true }));
    })()`);

    await send("Fetch.enable", { patterns: [{ urlPattern: origin + "/team/messages", requestStage: "Response" }] });
    const [post] = await Promise.all([
      pauseResponse("/team/messages", "the failed check's post receipt"), evaluate(tab, `(${submit}).click()`),
    ]);
    if (post.params.responseStatusCode !== 201) throw new Error("the server did not accept the test reply before receipt loss");
    await respond(post.params.requestId, 502, {
      id: "fixture-receipt-loss", name: "delivery_unknown", message: "Highbay could not confirm delivery.",
      temporary: false, timeout: false, fault: false,
    });
    const unknown = `(${row})?.textContent.includes('Your message may already have been sent.')`;
    const canRetry = `(${submit})?.textContent.trim() === 'Send again' && !(${submit}).disabled`;
    if ((await until(tab, `${unknown} && ${canRetry} && (${editor}).value === ${JSON.stringify(words)}`)).timed_out) {
      throw new Error("uncertain delivery did not keep an editable check reply and the explicit Send again action");
    }
    await send("Fetch.disable", {});
    await captureVerificationReplyViews(tab, row, captureDir, "reply-delivery-unknown", viewports, themes);
    await evaluate(tab, `(${action(row, "Open Project channel")}).click()`);
    const transcript = `Array.from(document.querySelectorAll('#highbay-agents .channel-message'))
      .filter(message => message.textContent.includes(${JSON.stringify(words)}) &&
        message.querySelector('[aria-label="Attached files"]')?.textContent.includes('.txt · ')).length === 1`;
    if ((await until(tab, transcript)).timed_out || tab.sentMessageRequests !== 1) {
      throw new Error("checking Project channel did not show the possibly delivered message exactly once");
    }
    await closeAgentsDock(tab);

    // Switch directly between two reply actions with the keyboard. Neither
    // check's composer should pull focus away from the newly opened one.
    const sibling = `${rows}[2]`;
    const siblingEditor = `(${sibling})?.querySelector('textarea')`;
    const openSaved = action(row, "Open saved reply");
    const openDraft = action(row, "Open reply draft");
    await pressEnterOn(tab, action(sibling, "Reply"));
    if ((await until(tab, `(${siblingEditor})?.value === "" && !(${editor}) &&
        document.activeElement === (${siblingEditor})`)).timed_out) {
      throw new Error("switching to a sibling reply did not focus its empty composer");
    }
    await pressEnterOn(tab, openDraft);
    if ((await until(tab, `(${editor})?.value === ${JSON.stringify(words)} && !(${editor}).readOnly &&
        !(${siblingEditor}) && document.activeElement === (${editor})`)).timed_out) {
      throw new Error("switching back did not focus the original Builder's saved reply");
    }

    const before = await waitForRenderedVersion(tab, origin, "the original Builder's reply");
    const lastGeneration = "2".repeat(64);
    const config = JSON.stringify({ run, scenario, check: Number(check), generation: lastGeneration, previousVersion: before.workspace_version });
    await evaluate(tab, `sessionStorage.setItem("test-reply-assignment", ${JSON.stringify(config)});
      void (window.__replyBeforeAssignment = (${row}));`);
    const addedDuringRefresh = " I am still typing.";
    const recoveredWords = words + addedDuringRefresh;
    await evaluate(tab, `(${editor}).setSelectionRange((${editor}).value.length, (${editor}).value.length)`);
    await send("Input.insertText", { text: addedDuringRefresh });
    const next = await advanceStep(origin, "verify-repair-recovery/repair-in-progress");
    const closeSaved = action(row, "Close saved reply");
    if ((await until(tab, `(${row}) === window.__replyBeforeAssignment &&
        document.activeElement === (${closeSaved}) && (${editor})?.readOnly &&
        (${editor}).value === ${JSON.stringify(recoveredWords)} && !(${submit})`)).timed_out) {
      throw new Error("live reassignment did not keep the focused reply and its latest words in recovery");
    }
    await requireSavedVerificationReply(tab, recoveredWords);
    await reloadWorkspace(tab);
    await openVerify();
    const download = action(row, "Download " + fileName);
    const openRecovery = async (expected) => {
      if ((await until(tab, `Boolean(${openSaved})`)).timed_out) throw new Error("reload did not retain the saved reply action");
      await pressEnterOn(tab, openSaved);
      const recovered = await until(tab, `(${editor})?.readOnly && (${editor}).value === ${JSON.stringify(expected)} &&
        (${row}).textContent.includes('Highbay couldn’t confirm whether this reply was sent') &&
        (${row}).textContent.includes('The original Builder assignment is no longer available') &&
        !(${submit}) && !(${action(row, "Attach files")}) && Boolean(${download}) &&
        document.activeElement === (${closeSaved})`);
      if (recovered.timed_out) throw new Error("the saved reply did not restore the original words, file and uncertain delivery without Send");
    };
    await openRecovery(recoveredWords);
    await captureVerificationReplyViews(tab, row, captureDir, "reply-assignment-changed", viewports, themes);
    await checkVerificationReplyDownload(tab, download, fileName, fileBytes, testDirectory);
    await pressEnterOn(tab, closeSaved);
    if ((await until(tab, `document.activeElement === (${openSaved})`)).timed_out) throw new Error("closing recovery did not focus its opener");
    await openRecovery(recoveredWords);
    const discard = action(row, "Discard draft");
    const undo = action(row, "Undo");

    // A second tab still sees the original Builder and saves new words. A
    // confirmed discard in the reader must leave that newer revision alone.
    const other = await openTab(tab.dt);
    const extra = " I checked in another tab.";
    try {
      await navigate(other, buildURL);
      await openVerify(other);
      const originalDraft = action(row, "Open reply draft");
      if ((await until(other, `Boolean(${originalDraft})`)).timed_out) throw new Error("the second tab did not find the draft");
      await pressEnterOn(other, originalDraft);
      if ((await until(other, `document.activeElement === (${editor}) && (${editor}).value === ${JSON.stringify(recoveredWords)}`)).timed_out) {
        throw new Error("the second tab did not open the original reply for editing");
      }
      await evaluate(other, `(${editor}).setSelectionRange((${editor}).value.length, (${editor}).value.length)`);
      await other.dt.send("Input.insertText", { text: extra }, other.sessionId);
      await requireSavedVerificationReply(other, recoveredWords + extra);
    } finally {
      await closeTab(other);
      await send("Page.bringToFront", {});
    }
    await pressEnterOn(tab, discard);
    if ((await until(tab, `(${row}).querySelector('[role="alert"]')?.textContent.includes('Another tab changed this reply') &&
        (${editor})?.value === ${JSON.stringify(recoveredWords)} && Boolean(${download}) && !(${undo})`)).timed_out) {
      throw new Error("a conflicting discard did not preserve the reader’s words and file");
    }
    await reloadWorkspace(tab);
    await openVerify();
    await openRecovery(recoveredWords + extra);
    await pressEnterOn(tab, discard);
    if ((await until(tab, `Boolean(${undo}) && document.activeElement === (${undo}) && !(${editor})`)).timed_out) {
      throw new Error("discarding the saved reply did not close it and focus Undo in Build");
    }
    const newReply = action(row, "Reply");
    // Hold the real IndexedDB open before the restore can start its transaction.
    await evaluate(tab, `(() => {
      const open = indexedDB.open;
      indexedDB.open = function(name, version) {
        const request = open.call(this, name, version);
        if (name !== 'highbay-verification-replies') return request;
        indexedDB.open = open;
        request.addEventListener('success', event => {
          const resume = request.onsuccess;
          request.onsuccess = null;
          window.releaseVerificationUndo = () => resume.call(request, event);
        }, { once: true });
        return request;
      };
    })()`);
    await pressEnterOn(tab, undo);
    if ((await until(tab, `Boolean(window.releaseVerificationUndo)`)).timed_out) {
      throw new Error("the Undo transaction did not reach the IndexedDB gate");
    }
    try {
      await pressEnterOn(tab, newReply);
      if (await evaluate(tab, `Boolean(${editor})`)) {
        throw new Error("Reply opened a composer while Undo was still restoring the previous Builder’s draft");
      }
    } finally {
      await evaluate(tab, `window.releaseVerificationUndo(); delete window.releaseVerificationUndo`);
    }
    if ((await until(tab, `Boolean(${openSaved}) && document.activeElement === (${openSaved})`)).timed_out) {
      throw new Error("Undo did not return focus to the saved reply opener in Build");
    }
    await openRecovery(recoveredWords + extra);
    await checkVerificationReplyDownload(tab, download, fileName, fileBytes, testDirectory);
    // Let the displayed assignment change while Discard still reads the file.
    await evaluate(tab, `(() => {
      const read = File.prototype.arrayBuffer;
      File.prototype.arrayBuffer = function() {
        File.prototype.arrayBuffer = read;
        return new Promise((resolve, reject) => {
          window.releaseVerificationDiscard = () => read.call(this).then(resolve, reject);
        });
      };
    })()`);
    await pressEnterOn(tab, discard);
    if ((await until(tab, `Boolean(window.releaseVerificationDiscard)`)).timed_out) {
      throw new Error("Discard did not reach the attachment read gate");
    }
    const assignmentUnavailable = `(${row})?.textContent.includes('The original Builder assignment is no longer available')`;
    try {
      await evaluate(tab, `sessionStorage.removeItem('test-reply-assignment'); document.dispatchEvent(new Event('visibilitychange'))`);
      if ((await until(tab, `!(${assignmentUnavailable})`)).timed_out) {
        throw new Error("the workspace did not show the assignment that owns the saved reply");
      }
      if (!(await evaluate(tab, `(${editor})?.readOnly && !(${submit}) && Boolean(${download})`))) {
        throw new Error("a returning Builder opened the composer while Discard was still reading the old attachment");
      }
    } finally {
      await evaluate(tab, `sessionStorage.setItem('test-reply-assignment', ${JSON.stringify(config)});
        document.dispatchEvent(new Event('visibilitychange'));
        window.releaseVerificationDiscard(); delete window.releaseVerificationDiscard`);
    }
    if ((await until(tab, `Boolean(${undo}) && Boolean(${newReply}) && !(${editor})`)).timed_out) {
      throw new Error("discarding again did not offer Undo and Reply for the current Builder");
    }

    // Another tab saves a newer reply while this one offers Undo. The old
    // words and file stay available without replacing the newer reply.
    const newTab = await openTab(tab.dt);
    const newerWords = "Another tab is already working on this check.";
    try {
      await navigate(newTab, buildURL);
      await openVerify(newTab);
      if ((await until(newTab, `Boolean(${newReply})`)).timed_out) throw new Error("the second tab could not start a fresh reply");
      await pressEnterOn(newTab, newReply);
      await newTab.dt.send("Input.insertText", { text: newerWords }, newTab.sessionId);
      await requireSavedVerificationReply(newTab, newerWords);
    } finally {
      await closeTab(newTab);
      await send("Page.bringToFront", {});
    }
    await pressEnterOn(tab, undo);
    const notice = `(${row})?.querySelector('.discarded-notice')`;
    const copy = action(row, "Copy discarded draft");
    if ((await until(tab, `(${notice})?.textContent.includes('You can still copy its words or download its files below.') &&
        Boolean(${copy}) && document.activeElement === (${copy}) && Boolean(${download})`)).timed_out) {
      throw new Error("Undo did not leave the discarded words and attachment available after a newer reply was saved");
    }
    await requireSavedVerificationReply(tab, newerWords);
    await setViewportAndTheme(tab, viewports.find(viewport => viewport.name === "phone"), "light");
    await evaluate(tab, `(${notice}).scrollIntoView({ block: 'center' })`);
    await waitForPaint(tab);
    if (!(await evaluate(tab, `(() => {
      const row = ${row};
      const notice = ${notice};
      return notice.getBoundingClientRect().width >= row.clientWidth - 24 &&
        notice.scrollWidth <= notice.clientWidth;
    })()`))) throw new Error("the recovery notice or attachment does not fit the phone’s failed check row");
    const recoveryCapture = process.env.HIGHBAY_TEST_UNDO_RECOVERY_CAPTURE;
    if (recoveryCapture) await capturePNG(tab, recoveryCapture);
    await setViewportAndTheme(tab, viewports[0], themes[0]);
    await checkVerificationReplyDownload(tab, download, fileName, fileBytes, testDirectory);
    if ((await until(tab, `Boolean(${openSaved})`)).timed_out) throw new Error("the newer saved reply’s opener did not appear");
    await pressEnterOn(tab, openSaved);
    if ((await until(tab, `(${editor})?.readOnly && (${editor}).value === ${JSON.stringify(newerWords)}`)).timed_out) {
      throw new Error("the newer reply did not reopen after the refused Undo");
    }
    await pressEnterOn(tab, discard);
    if ((await until(tab, `Boolean(${newReply}) && !(${editor})`)).timed_out) throw new Error("the check did not return to Reply");
    await pressEnterOn(tab, newReply);
    const freshWords = "A fresh reply for the current Builder.";
    if ((await until(tab, `document.activeElement === (${editor}) && (${editor}).value === "" &&
        !(${row}).querySelector('[aria-label="Attached files"]') && !(${undo})`)).timed_out) {
      throw new Error("the replacement Builder’s composer contained words or files from the previous assignment");
    }
    await send("Input.insertText", { text: freshWords });
    await requireSavedVerificationReply(tab, freshWords, lastGeneration);
    if (tab.sentMessageRequests !== 1) throw new Error("recovery, discard or reopening posted a message");
    return next;
  } finally {
    await closeTab(tab);
    await buildTab.dt.send("Page.bringToFront", {}, buildTab.sessionId);
  }
}

// requireSavedVerificationReply waits for the words to commit in IndexedDB.
async function requireSavedVerificationReply(tab, words, generation) {
  const saved = await until(tab, `new Promise((resolve, reject) => {
    const open = indexedDB.open('highbay-verification-replies');
    open.onerror = () => reject(open.error);
    open.onsuccess = () => {
      const db = open.result;
      const read = db.transaction('drafts').objectStore('drafts').getAll();
      read.onerror = () => { db.close(); reject(read.error); };
      read.onsuccess = () => {
        const generation = ${generation === undefined ? "undefined" : JSON.stringify(generation)};
        const found = read.result.some(draft => draft.words === ${JSON.stringify(words)} &&
          (generation === undefined || draft.builder.generation === generation));
        db.close();
        resolve(found);
      };
    };
  })`);
  if (saved.timed_out) throw new Error("the reply words did not commit for the displayed Builder assignment");
}

// checkVerificationReplyDownload exercises the visible download and compares
// the browser's suggested name and actual saved bytes.
async function checkVerificationReplyDownload(tab, control, fileName, fileBytes, testDirectory) {
  const directory = fs.mkdtempSync(path.join(testDirectory, "reply-download-"));
  await tab.dt.send("Browser.setDownloadBehavior", { behavior: "allowAndName", downloadPath: directory, eventsEnabled: true });
  try {
    let download;
    const events = tab.dt.waitForEvent((event) => {
      if (event.method === "Browser.downloadWillBegin" && event.params.suggestedFilename === fileName) download = event.params.guid;
      return event.method === "Browser.downloadProgress" && download !== undefined &&
        event.params.guid === download && event.params.state !== "inProgress";
    }, "recovering the original failed-check file");
    const [{ params }] = await Promise.all([events, pressEnterOn(tab, control)]);
    if (params.state !== "completed" || !fs.readFileSync(path.join(directory, download)).equals(Buffer.from(fileBytes))) {
      throw new Error("the recovered reply file did not contain the original bytes");
    }
  } finally {
    await tab.dt.send("Browser.setDownloadBehavior", { behavior: "default" });
  }
}

// checkSavedReplyLine opens the post's saved check after repair and recovers the
// separate unsent reply without posting to the previous assignment.
async function checkSavedReplyLine(tab, reply, captureDir, viewports, themes) {
  const reader = await openTab(tab.dt);
  try {
    await navigate(reader, reply.reference);
    const exact = await until(reader, `(() => {
      const line = document.querySelector('.verification-evidence [data-selected-check=true]');
      return line?.textContent === ${JSON.stringify(reply.diagnostic)} && document.activeElement === line;
    })()`);
    if (exact.timed_out) throw new Error("the posted link did not reopen and focus its saved failed check after repair");
    const selected = "document.querySelector('.verification-evidence [data-selected-check=true]')";
    const savedReply = `(${selected})?.nextElementSibling`;
    const button = (label) => `Array.from((${savedReply})?.querySelectorAll('button') ?? []).find(button =>
      button.textContent.trim() === ${JSON.stringify(label)})`;
    if ((await until(reader, `Boolean(${button("Open saved reply")})`)).timed_out) {
      throw new Error("Evidence did not offer the saved reply on the original check");
    }
    if (!(await evaluate(reader, `document.querySelector('.verification-run-picker')?.textContent.includes('Saved reply')`))) {
      throw new Error("the run picker did not identify the run that has the draft");
    }
    const sentBefore = reader.sentMessageRequests;
    await evaluate(reader, `(${button("Open saved reply")}).click()`);
    const recovery = `(() => {
      const draft = ${savedReply};
      const editor = draft?.querySelector('textarea');
      return {
        recipient: draft?.querySelector('p')?.textContent.trim() ?? null,
        wordsMatch: editor?.value === ${JSON.stringify(reply.savedWords)},
        readOnly: editor?.readOnly === true,
        fileMatches: draft?.querySelector('[aria-label="Saved reply files"]')?.textContent.includes(${JSON.stringify(reply.savedFile)}) === true,
        hasSubmit: Boolean(draft?.querySelector('button[type=submit]')),
        error: draft?.querySelector('[role=alert]')?.textContent.trim() ?? null,
      };
    })()`;
    const expectedRecipient = `Saved reply to ${reply.savedRecipient}`;
    const recovered = await until(reader, `(() => {
      const state = ${recovery};
      return state.recipient === ${JSON.stringify(expectedRecipient)} && state.wordsMatch &&
        state.readOnly && state.fileMatches && !state.hasSubmit;
    })()`);
    if (recovered.timed_out) {
      const observed = await evaluate(reader, recovery);
      if (captureDir) {
        await capturePNG(reader, path.join(captureDir, "verification-replies", "earlier-check-saved-reply-failure.png"));
      }
      throw new Error(`Evidence did not reopen the saved reply for ${expectedRecipient}: ${JSON.stringify(observed)}`);
    }
    await captureVerificationReplyViews(reader, savedReply, captureDir, "earlier-check-saved-reply", viewports, themes);
    const discard = button("Discard draft");
    const undo = button("Undo");
    const opener = button("Open saved reply");
    await pressEnterOn(reader, discard);
    const removed = await until(reader, `Boolean(${undo}) && document.activeElement === (${undo}) && !(${opener}) &&
      !(${savedReply})?.querySelector('textarea')`);
    if (removed.timed_out || reader.sentMessageRequests !== sentBefore) {
      throw new Error("discarding the saved reply lost the original check or posted a message");
    }
    const reviewSizes = viewports.filter(({ name }) => name === "desktop" || name === "phone");
    await captureVerificationReplyViews(reader, savedReply, captureDir, "saved-reply-before-undo", reviewSizes, themes);
    await pressEnterOn(reader, undo);
    if ((await until(reader, `Boolean(${opener}) && document.activeElement === (${opener})`)).timed_out) {
      throw new Error("Undo did not restore focus to the Evidence reply opener");
    }
    await pressEnterOn(reader, opener);
    if ((await until(reader, `(() => { const state = ${recovery}; return state.wordsMatch && state.fileMatches; })()`)).timed_out) {
      throw new Error("Undo did not restore the saved reply’s words and file on its original check");
    }
    await captureVerificationReplyViews(reader, savedReply, captureDir, "saved-reply-after-undo", reviewSizes, themes);
    await pressEnterOn(reader, discard);
    if ((await until(reader, `Boolean(${undo})`)).timed_out) throw new Error("Evidence did not discard the restored reply");
    await navigate(reader, reply.reference);
    if ((await until(reader, `Boolean(${selected}) && !Boolean(${button("Open saved reply")})`)).timed_out) {
      throw new Error("reopening Evidence did not keep the explicit discard");
    }
    const cleared = await evaluate(reader, `new Promise((resolve, reject) => {
      const open = indexedDB.open('highbay-verification-replies');
      open.onerror = () => reject(open.error);
      open.onsuccess = () => {
        const db = open.result;
        const read = db.transaction('drafts').objectStore('drafts').getAll();
        read.onerror = () => { db.close(); reject(read.error); };
        read.onsuccess = () => {
          const present = read.result.some(draft => draft.words === ${JSON.stringify(reply.savedWords)} &&
            draft.files.some(file => file.name === ${JSON.stringify(reply.savedFile)}));
          db.close();
          resolve(!present);
        };
      };
    })`);
    if (!cleared) throw new Error("the confirmed discard left the words and files in local storage");
  } finally {
    await closeTab(reader);
    await tab.dt.send("Page.bringToFront", {}, tab.sessionId);
  }
}

// captureVerificationReplyViews shows the normal composer and the earlier-run
// reader alongside their exact check at the journey's widths and themes.
async function captureVerificationReplyViews(tab, line, captureDir, name, viewports, themes) {
  const inPlaceReply = name === "reply-beside-check";
  const recovery = name === "reply-assignment-changed";
  if (!captureDir && !inPlaceReply && !recovery) return;
  const sizes = !captureDir && recovery ? viewports.filter(viewport => viewport.mobile).slice(0, 1) : viewports;
  const colors = !captureDir && recovery ? themes.slice(0, 1) : themes;
  for (const viewport of sizes) {
    for (const theme of colors) {
      await setViewportAndTheme(tab, viewport, theme);
      if (inPlaceReply && !await evaluate(tab, `(() => {
        const attachment = (${line}).querySelector('.brief-files li');
        const remove = attachment.querySelector('button');
        const label = document.createRange();
        label.selectNodeContents(remove);
        return label.getClientRects().length === 1 && attachment.scrollWidth <= attachment.clientWidth;
      })()`)) {
        throw new Error(`${viewport.name} ${theme}: the attachment row must fit and Remove must stay on one line`);
      }
      if (recovery && !await evaluate(tab, `(() => {
        const reader = (${line}).querySelector('.verification-reply');
        const download = reader.querySelector('[aria-label="Saved reply files"] li');
        return reader.scrollWidth <= reader.clientWidth && download.scrollWidth <= download.clientWidth;
      })()`)) {
        throw new Error(`${viewport.name} ${theme}: the saved reply and its file action must fit`);
      }
      if (captureDir) {
        await evaluate(tab, `(${line}).scrollIntoView({ block: 'center' })`);
        await waitForPaint(tab);
        await capturePNG(tab, path.join(captureDir, "verification-replies", `${name}-${viewport.name}-${theme}.png`));
      }
    }
  }
  await setViewportAndTheme(tab, viewports[0], themes[0]);
}

// visitFailedResult opens and captures a failed result before resuming the repair.
async function visitFailedResult(tab, origin, captureDir, scenarioName, viewports, themes) {
  const clicked = await evaluate(
    tab,
    `(() => {
      const link = Array.from(document.querySelectorAll('main[data-view="build"] a')).find((el) =>
        el.textContent.trim() === "Review result");
      if (link) { link.click(); return (link.textContent || "").trim(); }
      return "";
    })()`
  );
  if (!clicked) {
    throw new Error("verify-repair-recovery: Review result link missing on verification-failed");
  }
  const loaded = await until(tab, "/tests failed|failed/i.test(document.querySelector('main h1')?.textContent || '')", 8000);
  if (loaded.timed_out) {
    throw new Error("verify-repair-recovery: failed verification result page did not load");
  }
  await requireCurrentEvidenceLink(tab);
  await waitForPaint(tab);
  const { viewportMetrics, captures } = await measureAndCaptureViewports(
    tab,
    captureDir,
    scenarioName,
    "failed-result",
    viewports,
    themes
  );
  const phone = viewports.find(viewport => viewport.mobile);
  if (phone !== undefined) {
    for (const theme of themes) {
      await checkFailedEvidenceKeyboard(tab, phone, theme);
      if (captureDir) {
        // Keep a frame of the last failure after scrolling past the Activity shelf.
        await evaluate(tab, `document.querySelector('ul[aria-label="Agreed flows"] > li:last-child')
          .scrollIntoView({ block: "center", behavior: "instant" })`);
        await waitForPaint(tab);
        await capturePNG(tab, path.join(captureDir, scenarioName, `failed-result-scrolled-${phone.name}-${theme}.png`));
      }
    }
    await setViewportAndTheme(tab, viewports[0], themes[0]);
  }

  // Return to Build before continuing the repair lifecycle.
  const backToBuild = await evaluate(
    tab,
    `(() => {
      const link = Array.from(document.querySelectorAll("a, button")).find((el) =>
        /^(open current build|build)$/i.test((el.textContent || "").trim())
      );
      if (link) { link.click(); return true; }
      return false;
    })()`
  );
  if (!backToBuild) {
    throw new Error("verify-repair-recovery: could not navigate back to Build from failed result");
  }
  const buildReady = await until(
    tab,
    "document.querySelector('.build-services, .build-list, .build-pipeline') !== null",
    8000
  );
  if (buildReady.timed_out) {
    throw new Error("verify-repair-recovery: Build view did not reload after visiting failed result");
  }
  await waitForRenderedVersion(tab, origin, "verify-repair-recovery/return-to-build");
  return {
    tab: "failed_result",
    metrics: viewportMetrics[viewports[0].name],
    viewport_metrics: viewportMetrics,
    captures,
  };
}

// approveAndMergeInValidate navigates from Build completion into Validate,
// inspects all three Validate tabs (Overview, Try it live, Evidence & runs)
// across viewports/themes, and clicks "Approve and merge" so the real server
// lands the verified candidate onto main and returns home to Project Home.
async function approveAndMergeInValidate(tab, origin, captureDir, scenarioName, viewports, themes) {
  const opened = await evaluate(
    tab,
    `(() => {
      const target = Array.from(document.querySelectorAll('main[data-view="build"] a')).find((link) =>
        link.textContent.trim() === "Review result");
      if (!target?.search.includes("verdict=")) return "";
      document.getElementById("highbay-needs-you-toggle")?.click();
      return target.href;
    })()`
  );
  if (!opened) {
    throw new Error("verify-repair-recovery: could not open Validate from Build completion");
  }
  const review = `Array.from(document.querySelectorAll("#highbay-needs-you-tray .needs-you-tray-row a"))
    .find(link => link.href === ${JSON.stringify(opened)} && link.textContent.includes("Review result"))`;
  if ((await until(tab, `Boolean(${review})`)).timed_out) {
    throw new Error("verify-repair-recovery: Needs you must offer the same passed run as Review result");
  }
  const trayDetail = "Verification passed. Review result";
  const trayCopy = await evaluate(tab, `(() => {
    const link = (${review});
    return {
      title: link.querySelector(".needs-you-tray-meta strong")?.innerText.trim(),
      detail: link.querySelector(".needs-you-tray-detail")?.innerText.trim(),
    };
  })()`);
  if (trayCopy.detail !== trayDetail) {
    throw new Error(`verify-repair-recovery: Needs you must name the passed outcome, got ${JSON.stringify(trayCopy.detail)}`);
  }
  const { result: { objectId } } = await tab.dt.send("Runtime.evaluate", { expression: review }, tab.sessionId);
  const { nodes: [accessibleLink] } = await tab.dt.send("Accessibility.getPartialAXTree", {
    objectId, fetchRelatives: false,
  }, tab.sessionId);
  await tab.dt.send("Runtime.releaseObject", { objectId }, tab.sessionId);
  const name = accessibleLink?.name?.value;
  if (!trayCopy.title || accessibleLink?.role?.value !== "link" || name !== `Validate ${trayCopy.title} ${trayDetail}`) {
    throw new Error(`verify-repair-recovery: Needs you link must announce Validate, the request, and the passed result, got ${JSON.stringify(name)}`);
  }

  const activeThemes = captureDir ? themes : [themes[0]];
  for (const vp of viewports) {
    for (const theme of activeThemes) {
      await setViewportAndTheme(tab, vp, theme);
      const fits = await evaluate(tab, `(() => {
        const detail = (${review})?.querySelector(".needs-you-tray-detail");
        if (!detail) return false;
        const text = document.createRange();
        text.selectNodeContents(detail);
        const box = detail.getBoundingClientRect();
        return box.width > 0 && box.left >= -1 && box.right <= innerWidth + 1 &&
          box.top >= -1 && box.bottom <= innerHeight + 1 && Array.from(text.getClientRects()).every((line) =>
            line.left >= box.left - 1 && line.right <= box.right + 1 && line.bottom <= box.bottom + 1);
      })()`);
      if (!fits) throw new Error(`verify-repair-recovery: passed Needs you wording clipped on ${vp.name} ${theme}`);
      if (captureDir) await capturePNG(tab, path.join(captureDir, scenarioName, `needs-you-verdict-${vp.name}-${theme}.png`));
    }
  }
  await setViewportAndTheme(tab, viewports[0], themes[0]);
  await evaluate(tab, `(${review}).click()`);
  const mergeReady = await until(
    tab,
    `Array.from(document.querySelectorAll("button")).some((b) => /approve and merge/i.test((b.textContent || "").trim()))`,
    8000
  );
  if (mergeReady.timed_out) {
    throw new Error("verify-repair-recovery: Approve and merge button did not appear on Validate");
  }
  await requireCurrentEvidenceLink(tab);
  await waitForPaint(tab);
  const { viewportMetrics, captures } = await measureAndCaptureViewports(
    tab,
    captureDir,
    scenarioName,
    "validate-overview",
    viewports,
    themes
  );

  // Visit Try it live and Evidence & runs tabs inline before merging.
  const tabViews = [];
  for (const spec of [
    {
      key: "validate_try",
      slug: "validate-try",
      label: /^try it live$/i,
      ready: "(() => { const el = document.querySelector('#live-trial-panel'); return el !== null && !el.textContent.includes('Checking what is running'); })()",
    },
    { key: "validate_evidence", slug: "validate-evidence", label: /^evidence & runs$/i, ready: "document.querySelector('.verification-evidence') !== null" },
  ]) {
    const clickedTab = await evaluate(
      tab,
      `(() => {
        const re = new RegExp(${JSON.stringify(spec.label.source)}, "i");
        const el = Array.from(document.querySelectorAll(".verdict-tabs a")).find((n) => re.test((n.textContent || "").trim()));
        if (el) { el.click(); return true; }
        return false;
      })()`
    );
    if (!clickedTab) {
      throw new Error(`verify-repair-recovery: Validate tab ${spec.key} missing`);
    }
    const tabReady = await until(tab, spec.ready, 8000);
    if (tabReady.timed_out) {
      throw new Error(`verify-repair-recovery: Validate tab ${spec.key} did not render`);
    }
    await waitForPaint(tab);
    const measured = await measureAndCaptureViewports(tab, captureDir, scenarioName, spec.slug, viewports, themes);
    tabViews.push({
      tab: spec.key,
      metrics: measured.viewportMetrics[viewports[0].name],
      viewport_metrics: measured.viewportMetrics,
      captures: measured.captures,
    });
  }

  // Return to Overview tab, verify Approve and merge sits above the fold on desktop and phone,
  // verify Inspect earlier run keeps the Validate header and Try it live tab intact, then approve + merge.
  const returnToOverview = async () => {
    const backToOverview = await evaluate(
      tab,
      `(() => {
        const el = Array.from(document.querySelectorAll(".verdict-tabs a")).find((n) => /^overview$/i.test((n.textContent || "").trim()));
        if (el) { el.click(); return true; }
        return false;
      })()`
    );
    if (!backToOverview) {
      throw new Error("verify-repair-recovery: could not return to Validate Overview tab");
    }
    const overviewBack = await until(
      tab,
      `Array.from(document.querySelectorAll("button")).some((b) => !b.disabled && /approve and merge/i.test((b.textContent || "").trim()))`,
      8000
    );
    if (overviewBack.timed_out) {
      throw new Error("verify-repair-recovery: Approve and merge did not reappear on Overview tab");
    }
    await waitForPaint(tab);
  };
  await returnToOverview();

  for (const vp of viewports) {
    await setViewportAndTheme(tab, vp, themes[0]);
    const mergeRect = await evaluate(
      tab,
      `(() => {
        const btn = Array.from(document.querySelectorAll("button")).find((b) => /approve and merge/i.test((b.textContent || "").trim()));
        if (!btn) return null;
        const r = btn.getBoundingClientRect();
        return { top: Math.round(r.top), bottom: Math.round(r.bottom), vh: window.innerHeight };
      })()`
    );
    if (!mergeRect || mergeRect.bottom > mergeRect.vh) {
      throw new Error(`verify-repair-recovery: Approve and merge fell below the fold on ${vp.name}: ${JSON.stringify(mergeRect)}`);
    }
  }
  await setViewportAndTheme(tab, viewports[0], themes[0]);

  const clickedEarlier = await evaluate(
    tab,
    `(() => {
      const link = Array.from(document.querySelectorAll("a")).find((a) => /inspect earlier run/i.test((a.textContent || "").trim()));
      if (link) { link.click(); return true; }
      return false;
    })()`
  );
  if (!clickedEarlier) {
    throw new Error("verify-repair-recovery: Inspect earlier run link missing on Validate Overview");
  }
  const earlierLoaded = await until(
    tab,
    `document.querySelector(".verification-evidence-summary h2") !== null && /failed/i.test(document.querySelector(".verification-evidence-summary h2")?.textContent || "")`,
    8000
  );
  if (earlierLoaded.timed_out) {
    throw new Error("verify-repair-recovery: Inspect earlier run did not load failed run inside Evidence panel");
  }
  const earlierHeaderState = await evaluate(
    tab,
    `(() => ({
      h1: (document.querySelector(".verdict-title-row h1")?.textContent || "").trim(),
      hasTryTab: Array.from(document.querySelectorAll(".verdict-tabs a")).some((a) => /^try it live$/i.test((a.textContent || "").trim())),
    }))()`
  );
  if (!/passed/i.test(earlierHeaderState.h1) || !earlierHeaderState.hasTryTab) {
    throw new Error(`verify-repair-recovery: Inspect earlier run rewrote Validate header/tabs: ${JSON.stringify(earlierHeaderState)}`);
  }

  const nextState = await checkLiveVerificationPicker(tab, origin, captureDir, scenarioName);
  // Approval now belongs to the new run. Open it through the evidence banner
  // after its result arrives, while keeping the old evidence available.
  const currentResult = 'document.querySelector(".verdict-current-banner a")';
  const newResult = await until(tab, `${currentResult} !== null &&
    new URL(${currentResult}.href).searchParams.get("verdict") !== new URLSearchParams(location.search).get("verdict")`, 120000);
  if (newResult.timed_out) throw new Error("the new check did not appear as the current result");
  await evaluate(tab, `${currentResult}.click()`);
  // Approve and merge keeps focus while the merge comparison loads, so it
  // can act only once it no longer waits.
  const approvalReady = await until(tab, `Array.from(document.querySelectorAll("button"))
    .some(button => !button.disabled && button.getAttribute("aria-disabled") !== "true" &&
      button.textContent.trim() === "Approve and merge")`, 8000);
  if (approvalReady.timed_out) throw new Error("the new result did not offer Approve and merge");

  const reviewChanges = `Array.from(document.querySelectorAll("button"))
    .find(button => !button.disabled && button.textContent.trim() === "Review changes")`;
  if (!(await evaluate(tab, `Boolean(${reviewChanges})`))) {
    throw new Error("Validate did not offer Review changes beside the merge decision");
  }
  await evaluate(tab, `(${reviewChanges}).focus(), (${reviewChanges}).click()`);
  const firstPath = 'document.querySelector(".file-review-row button")';
  if ((await until(tab, `Boolean(${firstPath})`, 8000)).timed_out) {
    throw new Error("Validate did not show the prepared integration's changed paths");
  }
  await measureAndCaptureViewports(tab, captureDir, scenarioName, "validate-merge-files", viewports, themes, checkMergeReviewLayout);
  const initialPath = await evaluate(tab, `(${firstPath}).getAttribute("aria-label")`);
  const pageAction = label => `Array.from(document.querySelectorAll('.file-review-pager button'))
    .find(button => button.textContent.trim() === ${JSON.stringify(label)})`;
  await evaluate(tab, `(${pageAction("Next files")})?.click()`);
  if ((await until(tab, `${firstPath} !== null && (${firstPath}).getAttribute("aria-label") !== ${JSON.stringify(initialPath)}`, 8000)).timed_out) {
    throw new Error("Validate did not replace the first page with a new file window");
  }
  await evaluate(tab, `(${pageAction("Previous files")})?.click()`);
  if ((await until(tab, `${firstPath} !== null && (${firstPath}).getAttribute("aria-label") === ${JSON.stringify(initialPath)}`, 8000)).timed_out) {
    throw new Error("Validate did not return to the same first page");
  }
  await evaluate(tab, `(${firstPath}).click()`);
  const readyFile = 'document.querySelector(".merge-review-file section") !== null';
  if ((await until(tab, readyFile, 8000)).timed_out) {
    throw new Error("Validate did not show the exact selected path's proposed patch");
  }
  await measureAndCaptureViewports(tab, captureDir, scenarioName, "validate-merge-file", viewports, themes, checkMergeReviewLayout);
  await setViewportAndTheme(tab, viewports.find((viewport) => viewport.name === "laptop"), themes[0]);
  const stepperClear = await evaluate(tab, `(() => {
    const steps = Array.from(document.querySelectorAll('.workspace-journey li'));
    const pane = document.querySelector('[data-detail-pane]');
    if (steps.length !== 4 || pane === null) return false;
    const paneTop = pane.getBoundingClientRect().top;
    return steps.every(step => {
      const { left, right, top, bottom } = step.getBoundingClientRect();
      return top >= 0 && bottom <= paneTop + 1 && left >= 0 && right <= innerWidth;
    });
  })()`);
  if (!stepperClear) throw new Error("The comparison covers the request stepper at laptop width");
  await setViewportAndTheme(tab, viewports[0], themes[0]);
  for (const version of ["Before", "After"]) {
    const versionTab = `Array.from(document.querySelectorAll('.file-review-version-tabs [role="tab"]'))
      .find(button => button.textContent.trim() === ${JSON.stringify(version)})`;
    await evaluate(tab, `(${versionTab})?.focus()`);
    if ((await until(tab, `(${versionTab})?.getAttribute("aria-selected") === "true"`, 8000)).timed_out) {
      throw new Error(`Validate did not switch to the selected file's ${version} version`);
    }
    await measureAndCaptureViewports(tab, captureDir, scenarioName, `validate-merge-${version.toLowerCase()}`,
      viewports, themes, checkMergeReviewLayout);
  }
  await evaluate(tab, 'document.querySelector(\'button[aria-label="Back to files"]\')?.click()');
  if ((await until(tab, `${firstPath} !== null && document.activeElement === ${firstPath}`)).timed_out) {
    throw new Error("Returning to the merge file list lost the opened path");
  }
  await evaluate(tab, 'document.querySelector(\'button[aria-label="Close Review changes"]\')?.click()');
  if ((await until(tab, `document.activeElement === ${reviewChanges}`)).timed_out) {
    throw new Error("Closing the merge comparison lost the Review changes control");
  }

  const merged = await evaluate(
    tab,
    `(() => {
      for (const box of Array.from(document.querySelectorAll("input[type='checkbox']"))) {
        const r = box.getBoundingClientRect();
        if (r.width > 0 && r.height > 0 && !box.checked) {
          box.click();
        }
      }
      const btn = Array.from(document.querySelectorAll("button")).find((b) =>
        !b.disabled && b.getAttribute("aria-disabled") !== "true" && /approve and merge/i.test((b.textContent || "").trim())
      );
      if (!btn) return "";
      const txt = (btn.textContent || "").trim();
      btn.click();
      return txt;
    })()`
  );
  if (!merged) {
    throw new Error("verify-repair-recovery: could not click Approve and merge");
  }
  const mergedHome = await until(
    tab,
    `location.search === "" && document.querySelector('main[data-view="project"]') !== null && /merged into/i.test(document.querySelector('.project-merge-notice')?.textContent || '')`,
    12000
  );
  if (mergedHome.timed_out) {
    throw new Error("verify-repair-recovery: Approve and merge did not return directly to Project Home with merge confirmation");
  }
  await waitForPaint(tab);
  const action = {
    opened_via: opened,
    merge_button: merged,
    merged_clicked: true,
    metrics: viewportMetrics[viewports[0].name],
    viewport_metrics: viewportMetrics,
    captures,
    tab_views: tabViews,
  };
  return { action, nextState };
}

// visitProjectHomeAfterMerge verifies Project Home after auto-returning from merge
// and visits the sibling Current design tab via ProjectTabsHeader.
async function visitProjectHomeAfterMerge(tab, captureDir, scenarioName, viewports, themes) {
  const loaded = await until(
    tab,
    `location.search === "" && document.querySelector("section[aria-label='Merged']") !== null && document.querySelector(".project-tabs") !== null`,
    8000
  );
  if (loaded.timed_out) {
    throw new Error("verify-repair-recovery: Project Home did not display Merged band and Project tabs after merge");
  }
  await waitForPaint(tab);
  const home = await measureAndCaptureViewports(
    tab,
    captureDir,
    scenarioName,
    "project-home-merged",
    viewports,
    themes
  );

  // Measure Project header and tab left-edge alignment on desktop before switching tabs.
  const tabsBefore = await evaluate(
    tab,
    `(() => {
      const h1 = document.querySelector(".project-head h1");
      const work = Array.from(document.querySelectorAll(".project-tabs a")).find((a) => /^work$/i.test((a.textContent || "").trim()));
      const design = Array.from(document.querySelectorAll(".project-tabs a")).find((a) => /^current design$/i.test((a.textContent || "").trim()));
      return {
        h1X: h1 ? Math.round(h1.getBoundingClientRect().x) : -1,
        workX: work ? Math.round(work.getBoundingClientRect().x) : -1,
        designX: design ? Math.round(design.getBoundingClientRect().x) : -1,
      };
    })()`
  );

  // Switch to the sibling Current design tab from Project Home.
  const openedDesign = await evaluate(
    tab,
    `(() => {
      const link = Array.from(document.querySelectorAll(".project-tabs a")).find((a) => /^current design$/i.test((a.textContent || "").trim()));
      if (link) { link.click(); return true; }
      return false;
    })()`
  );
  if (!openedDesign) {
    throw new Error("verify-repair-recovery: Current design tab missing on Project Home after merge");
  }
  const designReady = await until(tab, "document.querySelector('.overview-tabs') !== null && document.querySelector('.project-tabs') !== null", 10000);
  if (designReady.timed_out) {
    throw new Error("verify-repair-recovery: Current design tab did not render sibling Project tabs and Design Studio");
  }
  await waitForPaint(tab);
  const tabsAfter = await evaluate(
    tab,
    `(() => {
      const h1 = document.querySelector(".project-head h1");
      const work = Array.from(document.querySelectorAll(".project-tabs a")).find((a) => /^work$/i.test((a.textContent || "").trim()));
      const design = Array.from(document.querySelectorAll(".project-tabs a")).find((a) => /^current design$/i.test((a.textContent || "").trim()));
      return {
        h1X: h1 ? Math.round(h1.getBoundingClientRect().x) : -1,
        workX: work ? Math.round(work.getBoundingClientRect().x) : -1,
        designX: design ? Math.round(design.getBoundingClientRect().x) : -1,
      };
    })()`
  );
  if (
    tabsBefore.h1X !== tabsAfter.h1X ||
    tabsBefore.workX !== tabsAfter.workX ||
    tabsBefore.designX !== tabsAfter.designX
  ) {
    throw new Error(
      `verify-repair-recovery: Project tabs shifted horizontally across Work -> Current design: before=${JSON.stringify(tabsBefore)} after=${JSON.stringify(tabsAfter)}`
    );
  }
  const currentDesign = await measureAndCaptureViewports(
    tab,
    captureDir,
    scenarioName,
    "project-current-design",
    viewports,
    themes
  );
  return [
    {
      tab: "project_home",
      metrics: home.viewportMetrics[viewports[0].name],
      viewport_metrics: home.viewportMetrics,
      captures: home.captures,
    },
    {
      tab: "project_current_design",
      metrics: currentDesign.viewportMetrics[viewports[0].name],
      viewport_metrics: currentDesign.viewportMetrics,
      captures: currentDesign.captures,
    },
  ];
}

// verifyDockTabs checks the same panel and keyboard separator as the reader
// moves between the channel, an empty or live terminal, and Models.
async function verifyDockTabs(tab, viewports, theme, liveTerminal, captureDir) {
  for (const vp of viewports) {
    await setViewportAndTheme(tab, vp, theme);
    await openProjectChannel(tab);
    await until(tab, `document.querySelector("#highbay-agents")?.getAnimations().length === 0`);
    // Activity follows Project channel's height while it shows one agent;
    // its list of agents keeps the opening's height, so it is measured too.
    const results = await evaluate(tab, `(async () => {
      const dock = document.querySelector("#highbay-agents");
      const results = [];
      for (const [id, label] of [["channel", "Project channel"], ["activity", "Activity"], ["activity", "All activity"]]) {
        if (label === "All activity") {
          const back = dock.querySelector(".activity-panel-selected [data-activity-back]");
          if (back === null) continue;
          back.click();
        } else {
          const button = Array.from(dock.querySelectorAll("[role='tab']"))
            .find((entry) => entry.textContent.trim().startsWith(label));
          button.focus();
          button.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
        }
        await new Promise(requestAnimationFrame);
        await new Promise(requestAnimationFrame);
        if (dock.dataset.tab !== id) throw new Error("Could not select " + label);
        if (label === "All activity" && dock.querySelector(".activity-panel-selected") !== null) {
          throw new Error("All activity did not return to the list of agents");
        }
        const grip = dock.querySelector("[role='separator']");
        const content = dock.querySelector(".ui-dock-content:not([hidden])");
        const stage = content.querySelector(".workspace-transcript-stage");
        results.push({
          label, top: dock.getBoundingClientRect().top, height: dock.offsetHeight,
          value: Number(grip.getAttribute("aria-valuenow")),
          right: getComputedStyle(dock).getPropertyValue("--dock-place").trim() === "right",
          unreachable: content.scrollHeight - content.clientHeight,
          reading: stage === null ? null : stage.getBoundingClientRect().height,
          line: stage === null ? null : Number.parseFloat(getComputedStyle(stage).lineHeight),
        });
      }
      return results;
    })()`);
    const [initial] = results;
    const defaultHeight = Math.min(300, Math.round(vp.height * 0.6));
    // From 1360 px the panel sits at the stage's right and runs the window's
    // height below the top bar, and a phone's sheet opens Project channel at
    // 72% of the screen, as tall as Activity's, so the conversation shows
    // above the composer. Below the stage the panel opens at its default
    // height, or taller by exactly what four and a half lines of conversation
    // and the composer need: never with the composer out of reach, and never
    // taller than that.
    if (initial.right !== vp.width >= 1360) throw new Error(`${vp.name}: the Agents panel is at the ${initial.right ? "right" : "bottom"}`);
    if (initial.right || vp.width <= 600) {
      const normalHeight = initial.right ? vp.height - initial.top : Math.floor(vp.height * 0.72);
      if (initial.height !== normalHeight) throw new Error(`${vp.name}: Project channel opened at ${initial.height}px instead of ${normalHeight}px`);
    } else {
      const fitted = Math.abs(initial.reading - 4.5 * initial.line) <= 1;
      if (initial.unreachable > 0 || initial.height < defaultHeight || (initial.height > defaultHeight && !fitted)) {
        throw new Error(`${vp.name}: Project channel opened at ${initial.height}px; expected ${defaultHeight}px, or taller only to show ` +
          `4.5 lines above its composer (${JSON.stringify({ reading: initial.reading, line: initial.line, unreachable: initial.unreachable })})`);
      }
    }
    for (const result of results) {
      if (result.top !== initial.top || result.height !== initial.height) {
        throw new Error(`${vp.name}: selecting ${result.label} moved the panel from ${initial.height}px to ${result.height}px`);
      }
      if (!result.right && result.value !== result.height) {
        throw new Error(`${vp.name}: ${result.label} reports ${result.value}px for a ${result.height}px dock`);
      }
    }
    if (liveTerminal) {
      await openActivityTerminal(tab);
      const rows = vp.name === "laptop" ? 10 : 1;
      const terminal = await until(tab, `(() => {
        const grid = document.querySelector(".workspace-terminal .xterm-rows");
        return grid?.childElementCount >= ${rows} && grid.textContent.includes("Highbay scripted agent");
      })()`);
      if (terminal.timed_out) throw new Error(`${vp.name}: the terminal has fewer than ${rows} visible rows or no output`);
      const height = await evaluate(tab, `document.querySelector("#highbay-agents").offsetHeight`);
      const expected = vp.mobile ? vp.height : initial.height;
      if (Math.abs(height - expected) > 1) {
        throw new Error(`${vp.name}: the terminal opened at ${height}px instead of ${expected}px`);
      }
      if (captureDir) {
        const settled = await until(tab, `Array.from(document.querySelectorAll(".ui-dock-content"))
          .every((panel) => panel.getAnimations().length === 0)`);
        if (settled.timed_out) throw new Error("the dock tab transition did not finish");
        await capturePNG(tab, path.join(captureDir, "reopen-architect-delivery", `dock-terminal-${vp.name}-${theme}.png`));
        if (vp.name === "phone" || vp.name === "laptop") {
          await setViewportAndTheme(tab, vp, "dark");
          await capturePNG(tab, path.join(captureDir, "reopen-architect-delivery", `dock-terminal-${vp.name}-dark.png`));
          await setViewportAndTheme(tab, vp, theme);
        }
      }
      if (vp.mobile) {
        await evaluate(tab, 'document.getElementById("highbay-terminal-back").click()');
        const returned = await until(tab, `(() => {
          const dock = document.getElementById("highbay-agents");
          return !dock.querySelector(".workspace-terminal") && dock.dataset.tab === "activity" &&
            dock.querySelector(".ui-dock-header").getClientRects().length > 0 &&
            dock.offsetHeight === ${initial.height};
        })()`);
        if (returned.timed_out) throw new Error(`${vp.name}: All agents did not restore the Activity tabs and opening height`);
        await openProjectChannel(tab);
        await closeAgentsDock(tab);
        continue;
      }
      const switched = await evaluate(tab, `(async () => {
        const dock = document.querySelector("#highbay-agents");
        const panel = dock.querySelector(".workspace-terminal").closest("[role='tabpanel']");
        const channel = Array.from(dock.querySelectorAll("[role='tab']"))
          .find(entry => entry.textContent.trim() === "Project channel");
        return new Promise(resolve => {
          const observer = new MutationObserver(() => {
            if (!panel.hidden) return;
            observer.disconnect();
            clearTimeout(timeout);
            requestAnimationFrame(() => resolve({ connected: panel.isConnected, display: getComputedStyle(panel).display }));
          });
          const timeout = setTimeout(() => { observer.disconnect(); resolve(null); }, 2000);
          observer.observe(panel, { attributes: true, attributeFilter: ["hidden"] });
          channel.focus();
          channel.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
        });
      })()`);
      if (!switched?.connected || switched.display !== "none") {
        throw new Error(`${vp.name}: switching to Project channel must hide the mounted terminal before the first frame (${JSON.stringify(switched)})`);
      }
      // Activity fits its height to a short list. A terminal opened from
      // there in a new opening of the panel still gets the normal height:
      // the default below the stage, since Project channel has not shown in
      // this opening, or the window's height at the right. It shows the
      // agent's output.
      await closeAgentsDock(tab);
      await openActivityWithPointer(tab);
      await openActivityTerminal(tab);
      const terminalHeight = initial.right ? initial.height : defaultHeight;
      const fitted = await until(tab, `(() => {
        const dock = document.querySelector("#highbay-agents");
        const host = dock?.querySelector(".workspace-terminal .highbay-terminal-host");
        return dock?.offsetHeight === ${terminalHeight} && host?.clientHeight > 0 &&
          dock.querySelector(".workspace-terminal .xterm-rows")?.textContent.includes("Highbay scripted agent");
      })()`);
      if (captureDir) {
        await waitForFiniteAnimations(tab, 'document.getElementById("highbay-agents").getAnimations({ subtree: true })',
          `${vp.name} terminal from Activity`);
        await capturePNG(tab, path.join(captureDir, "reopen-architect-delivery", `dock-terminal-from-activity-${vp.name}-${theme}.png`));
      }
      if (fitted.timed_out) {
        const actual = await evaluate(tab, `(() => {
          const dock = document.querySelector("#highbay-agents");
          return { dock: dock?.offsetHeight, host: dock?.querySelector(".highbay-terminal-host")?.clientHeight,
            output: Boolean(dock?.querySelector(".workspace-terminal .xterm-rows")?.textContent.includes("Highbay scripted agent")) };
        })()`);
        if (actual.dock !== terminalHeight) {
          throw new Error(`${vp.name}: a terminal opened from Activity's fitted height opened at ${actual.dock}px instead of ${terminalHeight}px`);
        }
        throw new Error(`${vp.name}: a terminal opened from Activity's fitted height showed no output (${JSON.stringify(actual)})`);
      }
    }
    await closeAgentsDock(tab);
  }
  await setViewportAndTheme(tab, viewports[0], theme);
}

// verifyTightTerminal keeps the role and its actions legible at the chosen
// width, including a visible shortcut when the terminal has live input.
async function verifyTightTerminal(tab, width, name, viewport, theme, captureDir) {
  const toolbar = `(() => {
    const pane = document.querySelector("#highbay-agents");
    const bar = pane?.querySelector(".workspace-terminal-toolbar");
    const name = bar?.querySelector(".ui-select-value, :scope > strong");
    const hint = bar?.querySelector(".terminal-escape-hint");
    const expand = bar?.querySelector("[data-terminal-size]");
    return { width: pane?.offsetWidth, name: name?.textContent.trim(),
      nameFits: name !== null && name !== undefined && name.scrollWidth <= name.clientWidth + 1,
      shortcut: (hint?.getBoundingClientRect().width ?? 0) > 0,
      action: expand?.getAttribute("aria-label"), actionFits: expand && expand.getBoundingClientRect().right <= bar.getBoundingClientRect().right + 1 };
  })()`;
  const fits = await until(tab, `(() => {
    const t = ${toolbar};
    return t.width === ${width} && t.name === ${JSON.stringify(name)} && t.nameFits && t.actionFits &&
      t.action === "Expand terminal" && t.shortcut;
  })()`);
  if (captureDir) {
    for (const appearance of ["light", "dark"]) {
      await setViewportAndTheme(tab, viewport, appearance);
      await capturePNG(tab, path.join(captureDir, `terminal-toolbar-${width}-${name.toLowerCase()}-${appearance}.png`));
    }
    await setViewportAndTheme(tab, viewport, theme);
  }
  if (fits.timed_out) throw new Error(`terminal toolbar at ${width}px: ${JSON.stringify(await evaluate(tab, toolbar))}`);
}

// verifyDockPreference checks pointer and keyboard resize, close, reload and
// reset through the same separator, with independent width and height.
async function verifyDockPreference(tab, viewports, theme, captureDir) {
  const desktop = viewports.find((vp) => vp.name === "desktop");
  const laptop = viewports.find((vp) => vp.name === "laptop");
  const phone = viewports.find((vp) => vp.name === "phone-se");
  const selector = '#highbay-agents [role="separator"]';
  const grip = JSON.stringify(selector);
  const pixels = `document.querySelector("#highbay-agents")?.offsetHeight`;
  const key = async (name, virtualCode, { modifiers = 0, repeats = 0 } = {}) => {
    const params = { key: name, code: name, windowsVirtualKeyCode: virtualCode, modifiers };
    await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", ...params }, tab.sessionId);
    for (let index = 0; index < repeats; index++) {
      await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", autoRepeat: true, ...params }, tab.sessionId);
    }
    await tab.dt.send("Input.dispatchKeyEvent", { type: "keyUp", ...params }, tab.sessionId);
  };
  const verifyUnchangedDock = async (label) => {
    await dragAgentsDock(tab, label, { motion: "press" });
    await dragAgentsDock(tab, label, { motion: "return" });
  };
  await setViewportAndTheme(tab, laptop, theme);
  await openProjectChannel(tab);
  await verifyUnchangedDock("bottom Project channel at its opening height");
  const initial = await evaluate(tab, pixels);
  const heightIs = (expected) => `${pixels} === ${expected} &&
    Number(document.querySelector(${grip}).getAttribute("aria-valuenow")) === ${expected}`;
  await evaluate(tab, `document.querySelector(${grip}).focus({ preventScroll: true })`);
  await key("ArrowUp", 38, { repeats: 2 });
  if ((await until(tab, heightIs(initial + 72))).timed_out) throw new Error("the bottom separator lost repeated arrow keys");
  const draggedHeight = await dragAgentsDock(tab, "bottom Project channel separator");
  await key("ArrowUp", 38);
  if ((await until(tab, heightIs(draggedHeight + 24))).timed_out) {
    throw new Error("the bottom separator did not resize from the height set by dragging");
  }
  const preferred = await evaluate(tab, `Number(document.querySelector(${grip}).getAttribute("aria-valuemax"))`);
  await key("End", 35);
  if ((await until(tab, `${pixels} === ${preferred}`)).timed_out) throw new Error("End did not set the maximum dock height");
  await closeAgentsDock(tab);
  await openProjectChannel(tab);
  if ((await evaluate(tab, pixels)) !== preferred) throw new Error("closing the dock lost the chosen height");
  await reloadWorkspace(tab);
  await openProjectChannel(tab);
  if ((await evaluate(tab, pixels)) !== preferred) throw new Error("reloading lost the chosen dock height");
  // Opening Activity fits its cards even after the person chose more room
  // in Project channel. The next channel visit still uses the chosen height.
  await closeAgentsDock(tab);
  await openActivityWithPointer(tab);
  const activitySize = `(() => {
    const content = document.querySelector('#highbay-agents[data-tab="activity"] .ui-dock-content:not([hidden])');
    const cards = content?.querySelector('.activity-panel-details');
    return { actual: ${pixels}, content: content?.clientHeight, cards: cards?.scrollHeight,
      saved: localStorage.getItem("highbay.agents.dock-height") };
  })()`;
  const fitted = await until(tab, `(() => {
    const size = ${activitySize};
    return size.actual < ${preferred} && Math.abs(size.content - size.cards) <= 1 && size.saved === "${preferred}";
  })()`);
  if (fitted.timed_out) throw new Error(`Activity did not fit its cards at the chosen height: ${JSON.stringify(await evaluate(tab, activitySize))}`);
  await verifyUnchangedDock("bottom Activity fitted below its saved height");
  await closeAgentsDock(tab);
  await openProjectChannel(tab);
  if ((await evaluate(tab, pixels)) !== preferred) throw new Error("opening Activity lost the chosen height");
  await setViewportAndTheme(tab, phone, theme);
  const clamp = `(() => {
    const size = document.querySelector(${grip});
    return { actual: ${pixels}, maximum: Number(size.getAttribute("aria-valuemax")) };
  })()`;
  if ((await until(tab, `(() => {
    const current = ${clamp};
    return current.actual === current.maximum && current.actual < ${preferred};
  })()`)).timed_out) {
    throw new Error(`The small viewport did not clamp the displayed dock: ${JSON.stringify(await evaluate(tab, clamp))}`);
  }
  await setViewportAndTheme(tab, laptop, theme);
  if ((await until(tab, `${pixels} === ${preferred}`)).timed_out) throw new Error("a small viewport overwrote the chosen dock height");

  const dockWidth = `document.querySelector("#highbay-agents")?.offsetWidth`;
  const orientation = `document.querySelector(${grip})?.getAttribute("aria-orientation")`;
  const rightGrip = `${orientation} === "vertical"`;
  const rightBreakpoint = { ...laptop, width: 1360 };
  const widestDock = `(document.querySelector("#highbay-workspace-view").clientWidth - 920)`;
  const widthPreference = `localStorage.getItem("highbay.agents.dock-width")`;
  const heightPreference = `localStorage.getItem("highbay.agents.dock-height")`;
  const focusDockClose = `document.getElementById("highbay-dock-close").focus({ preventScroll: true })`;
  const dockGeometry = `(() => {
    const workspace = document.querySelector("#highbay-workspace-view");
    const dock = document.querySelector("#highbay-agents");
    const control = document.querySelector(${grip});
    const style = dock && getComputedStyle(dock);
    const reservedWidth = workspace && parseFloat(getComputedStyle(workspace).paddingInlineEnd);
    const bounds = (element) => {
      if (!element) return null;
      const { left, right, top, bottom, width, height } = element.getBoundingClientRect();
      return { left, right, top, bottom, width, height };
    };
    return {
      innerWidth, clientWidth: document.documentElement.clientWidth,
      body: bounds(document.body), workspace: bounds(workspace), dock: bounds(dock),
      stage: bounds(workspace?.querySelector(":scope > main")),
      reservedWidth, availableWidth: workspace && workspace.clientWidth - reservedWidth,
      scrollbarGutter: getComputedStyle(document.body).scrollbarGutter,
      dockWidth: dock?.offsetWidth ?? null, dragging: dock?.dataset.dragging === "true",
      position: style?.position ?? null,
      placement: style?.getPropertyValue("--dock-place").trim() ?? null,
      rightBreakpoint: matchMedia("(min-width: 1360px)").matches,
      orientation: control?.getAttribute("aria-orientation") ?? null,
      minimum: control?.getAttribute("aria-valuemin") ?? null,
      maximum: control?.getAttribute("aria-valuemax") ?? null,
      value: control?.getAttribute("aria-valuenow") ?? null,
      savedWidth: ${widthPreference}, savedHeight: ${heightPreference},
    };
  })()`;
  const expectDock = async (condition, message) => {
    if ((await until(tab, condition)).timed_out) {
      throw new Error(`${message}: ${JSON.stringify(await evaluate(tab, dockGeometry))}`);
    }
  };
  const clampHeldDrag = async (axis, previousMaximum) => {
    const clamped = await until(tab, `(() => {
      const geometry = ${dockGeometry};
      const drawn = geometry.dock?.${axis};
      const maximum = Number(geometry.maximum);
      return geometry.dragging && maximum < ${previousMaximum} && drawn === maximum &&
        Number(geometry.value) === drawn ? drawn : null;
    })()`);
    if (!clamped.timed_out) return clamped.value;
    throw new Error(`the held ${axis} drag did not use its new limit: ${JSON.stringify(await evaluate(tab, dockGeometry))}`);
  };
  await setViewportAndTheme(tab, { ...laptop, width: 1359 }, theme);
  await expectDock(`${orientation} === "horizontal"`, "the ordinary dock lacked its bottom separator at 1359 pixels");
  await expectDock(`(() => {
    const { workspace, dock } = ${dockGeometry};
    return workspace && dock && dock.left === workspace.left && dock.right === workspace.right;
  })()`, "the bottom dock did not span the usable workspace at 1359 pixels");
  // Discover centers a capped stage inside the width reserved for it, so
  // measure the available workspace as well as the stage's rendered edge.
  const rightStageFits = `(() => {
    const { availableWidth, reservedWidth, stage, dock, dockWidth, minimum, maximum, value } = ${dockGeometry};
    return stage && dock && availableWidth >= 920 && reservedWidth === dock.width &&
      stage.right <= dock.left && Number(minimum) === 360 && Number(maximum) === ${widestDock} &&
      Number(value) === dockWidth;
  })()`;
  await setViewportAndTheme(tab, rightBreakpoint, theme);
  await expectDock(rightGrip, "the ordinary dock lacked its right separator at 1360 pixels");
  await expectDock(`${dockWidth} === Math.min(440, ${widestDock}) && ${rightStageFits}`,
    "the default right dock did not leave 920 pixels for the workspace at 1360 pixels");
  await setViewportAndTheme(tab, desktop, theme);
  await expectDock(rightGrip, "the right edge did not offer a vertical resize separator");
  const initialWidth = await evaluate(tab, dockWidth);
  await closeAgentsDock(tab);
  await openActivityWithPointer(tab);
  await verifyUnchangedDock("right Activity at its opening width");
  await closeAgentsDock(tab);
  await openProjectChannel(tab);
  await evaluate(tab, `document.querySelector(${grip}).focus({ preventScroll: true })`);
  await key("Home", 36);
  await expectDock(`${dockWidth} === 360`, "Home did not set the right minimum width");
  await key("End", 35);
  await expectDock(`${dockWidth} === ${widestDock} && ${rightStageFits}`,
    "End did not set the right maximum width and leave 920 pixels for the workspace");
  const widestPreference = await evaluate(tab, dockWidth);
  await setViewportAndTheme(tab, rightBreakpoint, theme);
  await expectDock(`${rightGrip} && ${dockWidth} === ${widestDock} && ${rightStageFits} &&
    ${widthPreference} === "${widestPreference}"`, "clamping the right dock overwrote its saved width");
  await evaluate(tab, focusDockClose);
  await verifyUnchangedDock("right Project channel clamped below its saved width");
  await setViewportAndTheme(tab, desktop, theme);
  await expectDock(`${dockWidth} === ${widestPreference} && ${rightStageFits}`,
    "widening the window did not recover the saved right dock width");
  await key("Enter", 13);
  await key("ArrowLeft", 37, { repeats: 1 });
  await expectDock(`${dockWidth} === ${initialWidth + 48} && ${rightStageFits}`,
    "the right separator lost an arrow key immediately after resetting the width");
  await key("Home", 36);
  await expectDock(`${dockWidth} === 360 && ${rightStageFits}`, "the right dock did not reach its minimum before dragging");
  await evaluate(tab, focusDockClose);
  let releasedWidth;
  await dragAgentsDock(tab, "right separator while the workspace narrows", {
    target: widestPreference,
    beforeRelease: async () => {
      await setViewportAndTheme(tab, rightBreakpoint, theme);
      releasedWidth = await clampHeldDrag("width", widestPreference);
    },
  });
  await expectDock(`${dockWidth} === ${releasedWidth} && ${widthPreference} === "${releasedWidth}" && ${rightStageFits}`,
    "the released drag did not save its displayed width");
  await setViewportAndTheme(tab, desktop, theme);
  await expectDock(`${dockWidth} === ${releasedWidth} && ${rightStageFits}`, "widening applied a width the person never chose");
  await evaluate(tab, focusDockClose);
  await dragAgentsDock(tab, "right separator while the dock moves below the stage", {
    target: widestPreference,
    beforeRelease: async () => {
      await setViewportAndTheme(tab, laptop, theme);
      await expectDock(`${orientation} === "horizontal" && document.querySelector("#highbay-agents").dataset.dragging !== "true"`,
        "the right drag continued after the dock moved below the stage");
    },
  });
  await expectDock(`${widthPreference} === "${releasedWidth}"`, "changing sides saved a canceled right drag");
  await setViewportAndTheme(tab, desktop, theme);
  await expectDock(`${dockWidth} === ${releasedWidth} && ${rightStageFits}`, "returning to the right lost the saved width");

  const terminalLayout = `(() => {
    const dock = document.querySelector("#highbay-agents");
    const host = dock?.querySelector(".highbay-terminal-host");
    return {
      viewport: innerWidth, paneWidth: dock?.offsetWidth, hostWidth: host?.clientWidth,
      gridWidth: host?.querySelector(".xterm-screen")?.clientWidth,
    };
  })()`;
  const terminalInput = `document.querySelector("#highbay-agents .xterm-helper-textarea")`;
  const sockets = new Set();
  const resizeFrames = [];
  let connected = false;
  const stopObserving = tab.dt.on((message) => {
    if (message.sessionId !== tab.sessionId) return;
    const id = message.params?.requestId;
    if (message.method === "Network.webSocketCreated" && /\/team\/roles\/[^/]+\/terminal$/.test(new URL(message.params.url).pathname)) {
      sockets.add(id);
    }
    if (message.method === "Network.webSocketHandshakeResponseReceived" && sockets.has(id)) connected = true;
    if (message.method === "Network.webSocketClosed" && sockets.has(id)) connected = false;
    if (message.method === "Network.webSocketFrameSent" && sockets.has(id)) {
      const payload = message.params.response.payloadData;
      if (!payload.startsWith("{")) return;
      const frame = JSON.parse(payload).client_frame;
      if (frame?.kind === "resize") resizeFrames.push({ cols: frame.cols, rows: frame.rows });
    }
  });
  const expectTerminalFit = async (condition, message, before) => {
    const fitted = await until(tab, `(() => {
      const size = ${terminalLayout};
      return size.gridWidth > 0 && size.gridWidth <= size.hostWidth && (${condition}) ? size : null;
    })()`);
    if (!fitted.timed_out) return fitted.value;
    const after = await evaluate(tab, terminalLayout);
    throw new Error(`${message}: ${JSON.stringify({ before, after, resizeFrames })}`);
  };
  let chosenWidth;
  try {
    await openActivityTerminal(tab);
    await expectTerminalFit('document.querySelector("#highbay-agents .xterm-rows")?.textContent.includes("Highbay scripted agent")',
      "the connected terminal did not fit the right pane");
    await evaluate(tab, `document.querySelector(${grip}).focus({ preventScroll: true })`);
    await key("Home", 36);
    await verifyTightTerminal(tab, 360, "Architect", desktop, theme, captureDir);
    await evaluate(tab, `(${terminalInput}).focus({ preventScroll: true })`);
    const described = await evaluate(tab, `document.getElementById((${terminalInput}).getAttribute("aria-describedby"))
      ?.textContent.includes("Control Shift Escape") === true`);
    if (!described) throw new Error("the terminal input did not explain its keyboard escape");
    await key("Escape", 27, { modifiers: 10 });
    if ((await until(tab, `document.activeElement?.id === "highbay-terminal-back"`)).timed_out) {
      throw new Error("Control Shift Escape did not move focus to All agents");
    }
    await setViewportAndTheme(tab, phone, theme);
    const phoneLayout = await expectTerminalFit("size.paneWidth === size.viewport", "the same terminal did not fit the compact phone");
    await setViewportAndTheme(tab, desktop, theme);
    await evaluate(tab, `document.querySelector(${grip}).focus({ preventScroll: true })`);
    await key("Enter", 13);
    await verifyTightTerminal(tab, 440, "Architect", desktop, theme, captureDir);
    // The toolbar can reach desktop width before xterm has resized its grid.
    // A fitted grid wider than the phone's entire host proves it has refit.
    const beforeDrag = await expectTerminalFit(`size.gridWidth > ${phoneLayout.hostWidth}`,
      "the terminal grid did not grow to fit the right pane again", phoneLayout);
    await evaluate(tab, `document.getElementById("highbay-terminal-back").focus({ preventScroll: true })`);
    const draggedWidth = await dragAgentsDock(tab, "right terminal separator");
    chosenWidth = draggedWidth - 24;
    await key("ArrowRight", 39);
    await expectDock(`${dockWidth} === ${chosenWidth} && ${rightStageFits}`,
      "the right separator did not resize from the width set by dragging");
    await expectTerminalFit(`size.paneWidth === ${chosenWidth} && size.gridWidth < ${beforeDrag.gridWidth}`,
      "the terminal did not refit its columns as the right pane narrowed", beforeDrag);
    await evaluate(tab, `document.querySelector('#highbay-agents [aria-label="Expand terminal"]').click()`);
    await expectDock(`document.querySelector('#highbay-agents[data-expanded="true"]')?.offsetWidth === innerWidth`,
      "expanding the resized terminal did not fill the window");
    await evaluate(tab, `document.querySelector('#highbay-agents [aria-label="Restore terminal"]').click()`);
    await expectDock(`${rightGrip} && ${dockWidth} === ${chosenWidth}`, "restoring the terminal lost the chosen right width");
    await expectDock(rightStageFits, "restoring the terminal did not leave 920 pixels for the workspace");
    if (sockets.size !== 1 || !connected) {
      throw new Error(`resizing and restoring the right terminal changed its connection: ${JSON.stringify({ sockets: sockets.size, connected })}`);
    }
  } finally {
    stopObserving();
  }
  await reloadWorkspace(tab);
  await openProjectChannel(tab);
  if ((await until(tab, `${rightGrip} && ${dockWidth} === ${chosenWidth}`)).timed_out) {
    throw new Error("reloading lost the chosen right width");
  }
  await evaluate(tab, `document.querySelector(${grip}).focus({ preventScroll: true })`);
  await key("Enter", 13);
  if ((await until(tab, `${dockWidth} === ${initialWidth} && ${widthPreference} === null`)).timed_out) {
    throw new Error("Enter did not reset the right width");
  }
  await setViewportAndTheme(tab, laptop, theme);
  if ((await until(tab, `${pixels} === ${preferred}`)).timed_out) throw new Error("changing right width overwrote the chosen bottom height");

  await evaluate(tab, `document.querySelector(${grip}).dispatchEvent(new MouseEvent("dblclick", { bubbles: true }))`);
  const reset = await until(tab, heightIs(initial));
  if (reset.timed_out) throw new Error("double-click did not reset the dock to its default");
  const tallest = await evaluate(tab, `Number(document.querySelector(${grip}).getAttribute("aria-valuemax"))`);
  let releasedHeight;
  await dragAgentsDock(tab, "bottom separator while the window gets shorter", {
    target: tallest,
    beforeRelease: async () => {
      await setViewportAndTheme(tab, { ...laptop, height: laptop.height - 120 }, theme);
      releasedHeight = await clampHeldDrag("height", tallest);
    },
  });
  await expectDock(`${heightPreference} === "${releasedHeight}" && ${heightIs(releasedHeight)}`,
    "the released drag did not save its displayed height");
  await setViewportAndTheme(tab, laptop, theme);
  await expectDock(heightIs(releasedHeight), "making the window taller applied a height the person never chose");
  // A drag from a short fitted Activity list can save a height with no room
  // for terminal rows. A terminal opened there takes the terminal minimum,
  // which the resize control also reports, shows at least the 5 rows it asks
  // the agent's screen for, and leaves the saved height to Activity.
  const small = 110;
  await evaluate(tab, `localStorage.setItem("highbay.agents.dock-height", "${small}"), true`);
  await reloadWorkspace(tab);
  await openProjectChannel(tab);
  await openActivityTerminal(tab);
  const roomy = `(() => {
    const dock = document.querySelector("#highbay-agents");
    const rows = dock.querySelector(".workspace-terminal .xterm-rows");
    return {
      height: dock.offsetHeight,
      minimum: parseFloat(getComputedStyle(dock).getPropertyValue("--dock-terminal-minimum")),
      reported: Number(document.querySelector(${grip}).getAttribute("aria-valuemin")),
      rows: rows?.childElementCount ?? 0,
      output: rows?.textContent.includes("Highbay scripted agent") ?? false,
      saved: localStorage.getItem("highbay.agents.dock-height"),
    };
  })()`;
  const fits = await until(tab, `(() => {
    const r = ${roomy};
    return r.height === r.minimum && r.reported === r.minimum && r.rows >= 5 && r.output && r.saved === "${small}";
  })()`);
  if (fits.timed_out) {
    throw new Error(`a terminal opened at a saved ${small}px dock height lacks room for 5 rows: ${JSON.stringify(await evaluate(tab, roomy))}`);
  }
  // Keys that cannot move the dock below the terminal minimum leave the
  // saved height alone, as an unmoved pointer drag does.
  for (const key of ["ArrowDown", "Home"]) {
    await evaluate(tab, `document.querySelector(${grip}).dispatchEvent(new KeyboardEvent("keydown", { key: "${key}", bubbles: true }))`);
    await waitForPaint(tab);
    const pressed = await evaluate(tab, roomy);
    if (pressed.height !== pressed.minimum || pressed.saved !== `${small}`) {
      throw new Error(`${key} at the terminal minimum replaced the saved dock height: ${JSON.stringify(pressed)}`);
    }
  }
  // The same minimum holds at the compact widths above the phone layout.
  for (const width of [901, 601]) {
    await setViewportAndTheme(tab, { name: `compact-${width}`, width, height: laptop.height }, theme);
    const compact = await until(tab, `(() => {
      const r = ${roomy};
      return r.height === r.minimum && r.reported === r.minimum && r.rows >= 5 && r.output && r.saved === "${small}";
    })()`);
    if (compact.timed_out) {
      throw new Error(`a ${width}px-wide terminal at the dock minimum lacks room for 5 rows: ${JSON.stringify(await evaluate(tab, roomy))}`);
    }
  }
  await setViewportAndTheme(tab, laptop, theme);
  await evaluate(tab, 'document.getElementById("highbay-terminal-back").click()');
  const kept = await until(tab, `${pixels} === ${small} &&
    localStorage.getItem("highbay.agents.dock-height") === "${small}"`);
  if (kept.timed_out) throw new Error("returning to Activity lost the saved dock height");
  await evaluate(tab, `document.querySelector(${grip}).dispatchEvent(new MouseEvent("dblclick", { bubbles: true }))`);
  const cleared = await until(tab, `localStorage.getItem("highbay.agents.dock-height") === null`);
  if (cleared.timed_out) throw new Error("double-click did not clear the saved dock height");
  await closeAgentsDock(tab);
  await setViewportAndTheme(tab, viewports[0], theme);
}

// reloadWorkspace reloads the page and waits for the workspace to return.
async function reloadWorkspace(tab) {
  const loaded = tab.dt.waitForEvent(
    (message) => message.sessionId === tab.sessionId && message.method === "Page.loadEventFired",
    "reloading the workspace",
  );
  await tab.dt.send("Page.reload", {}, tab.sessionId);
  await loaded;
  const ready = await until(tab, `document.querySelector("#highbay-agents-toggle, #highbay-agents[data-state=open]") !== null`);
  if (ready.timed_out) throw new Error("the workspace did not reopen after reloading");
}

// terminalRoom reads the open terminal's dock edge and bottom row. The bottom
// row holds the agent's prompt or input, so it stays inside the terminal area.
const terminalRoom = `(() => {
  const dock = document.querySelector("#highbay-agents");
  const host = dock?.querySelector(".workspace-terminal .highbay-terminal-host");
  const grid = dock?.querySelector(".workspace-terminal .xterm-rows");
  const bottom = grid?.lastElementChild?.getBoundingClientRect().bottom;
  const limit = host ? Math.min(host.getBoundingClientRect().bottom, innerHeight) : 0;
  return {
    top: Math.round(dock?.getBoundingClientRect().top ?? -1),
    height: dock?.offsetHeight ?? 0,
    minimum: parseFloat(getComputedStyle(document.documentElement).getPropertyValue("--dock-terminal-minimum")),
    rows: grid?.childElementCount ?? 0,
    inside: bottom !== undefined && bottom <= limit + 0.5,
    waiting: dock?.querySelector(".workspace-terminal .highbay-terminal-notice[data-tone='attention']") != null,
    output: grid?.textContent.includes("Highbay scripted agent") ?? false,
  };
})()`;

// recordTerminalRoom keeps every rendered frame where the terminal's room changed.
async function recordTerminalRoom(reader) {
  await evaluate(reader, `(() => {
    const frames = window.__terminalRoomFrames = [];
    const sample = () => {
      if (window.__terminalRoomFrames !== frames) return;
      const room = ${terminalRoom};
      if (JSON.stringify(room) !== JSON.stringify(frames.at(-1))) frames.push(room);
      requestAnimationFrame(sample);
    };
    requestAnimationFrame(sample);
    return true;
  })()`);
}

// openBuilderTerminal opens the catalog Builder's terminal from its Build row
// and requires the dock minimum with 5 rows and the bottom row in view.
async function openBuilderTerminal(reader, label) {
  await evaluate(reader, 'document.getElementById("build-tab-service:catalog")?.click()');
  const action = `Array.from(document.querySelector('[data-build-row="service:catalog"]')?.querySelectorAll("button") ?? [])
    .find(button => button.textContent.trim() === "Open terminal")`;
  if ((await until(reader, `Boolean(${action})`)).timed_out) throw new Error(`${label}: Builder · catalog has no Open terminal action`);
  await evaluate(reader, `(${action}).click(), true`);
  const room = await until(reader, `(() => {
    const r = ${terminalRoom};
    return r.height === r.minimum && r.rows >= 5 && r.inside && r.output;
  })()`);
  if (room.timed_out) {
    throw new Error(`${label}: the Builder terminal at the dock minimum lacks room: ${JSON.stringify(await evaluate(reader, terminalRoom))}`);
  }
}

// openMinimumBuilderTerminal opens the Builder's terminal at the dock minimum
// in its own browser context, with a saved height below the minimum. The
// reader keeps recording while the Builder starts and stops waiting for input.
async function openMinimumBuilderTerminal(tab, origin, viewport, theme) {
  const { dt } = tab;
  const { browserContextId } = await dt.send("Target.createBrowserContext", { disposeOnDetach: true });
  const reader = await openTab(dt, browserContextId);
  reader.browserContextId = browserContextId;
  try {
    await dt.send("Target.activateTarget", { targetId: reader.targetId });
    await setViewportAndTheme(reader, viewport, theme);
    const { url } = await uxRequest(origin, "POST", "/__ux/link");
    const link = new URL(url);
    link.search = await evaluate(tab, "location.search");
    await navigate(reader, link.href);
    await waitForRenderedVersion(reader, origin, "Build before the Builder waits");
    await evaluate(reader, 'localStorage.setItem("highbay.agents.dock-height", "110"), true');
    await reloadWorkspace(reader);
    await openBuilderTerminal(reader, "before waiting");
    await waitForFiniteAnimations(reader, '(document.getElementById("highbay-agents")?.getAnimations({ subtree: true }) ?? [])',
      "the Builder terminal opening");
    await recordTerminalRoom(reader);
    return reader;
  } catch (error) {
    await closeMinimumBuilderTerminal(tab, reader);
    throw error;
  } finally {
    await dt.send("Target.activateTarget", { targetId: tab.targetId });
  }
}

// checkTerminalRoomChange waits for the Builder's waiting notice to appear
// or clear. Every frame since recording began keeps the dock edge still and
// the bottom row, with at least 5 rows, inside the terminal area.
async function checkTerminalRoomChange(tab, reader, waiting, label, capture) {
  const { dt } = tab;
  try {
    await dt.send("Target.activateTarget", { targetId: reader.targetId });
    const settled = await until(reader, `${terminalRoom}.waiting === ${waiting}`);
    await waitForPaint(reader);
    await waitForPaint(reader);
    const frames = await evaluate(reader, "(() => { const frames = window.__terminalRoomFrames; window.__terminalRoomFrames = null; return frames; })()");
    const [first] = frames;
    const moved = frames.filter((room) => room.top !== first.top || room.height !== room.minimum || room.rows < 5 || !room.inside || !room.output);
    if (settled.timed_out || moved.length > 0 || !frames.some((room) => room.waiting === waiting)) {
      throw new Error(`${label}: the Builder terminal lost its bottom row or moved the dock: ${JSON.stringify(frames)}`);
    }
    if (capture) await capturePNG(reader, capture);
  } finally {
    await dt.send("Target.activateTarget", { targetId: tab.targetId });
  }
}

// checkTerminalOpenedWaiting reopens the Builder's terminal while it waits
// for input, at the normal and compact widths, then records again.
async function checkTerminalOpenedWaiting(tab, reader, viewport, theme, captureDir) {
  const { dt } = tab;
  try {
    await dt.send("Target.activateTarget", { targetId: reader.targetId });
    await evaluate(reader, 'document.getElementById("highbay-terminal-back").click()');
    for (const width of [viewport.width, 901, 601]) {
      await setViewportAndTheme(reader, { name: `waiting-${width}`, width, height: viewport.height }, theme);
      if (width === viewport.width) {
        const respond = `Array.from(document.querySelectorAll('[data-build-row="service:catalog"] button'))
          .find(button => button.textContent.trim() === "Respond")`;
        const close = `Array.from(document.querySelectorAll('[data-build-row="service:catalog"] button'))
          .find(button => button.textContent.trim() === "Close terminal")`;
        if ((await until(reader, `Boolean(${respond})`)).timed_out) {
          throw new Error("Builder · catalog has no Respond action while waiting");
        }
        await evaluate(reader, `(${respond}).click()`);
        await openTerminalDockFromRespond(reader);
        if ((await until(reader, `Boolean(${close})`)).timed_out) {
          throw new Error("The waiting Builder's full terminal did not offer Close terminal from Build");
        }
        await evaluate(reader, `(${close}).click()`);
        if ((await until(reader, `Boolean(${respond}) && !document.querySelector('[data-response-pane]') &&
          !document.querySelector('#highbay-agents[data-state="open"] .workspace-terminal')`)).timed_out) {
          throw new Error("Close terminal reopened Respond or left the Builder terminal open");
        }
        await evaluate(reader, `(${respond}).click()`);
        await openTerminalDockFromRespond(reader);

        const needsYou = 'document.querySelector("#highbay-needs-you-toggle")';
        const trayResponse = `Array.from(document.querySelectorAll('#highbay-needs-you-tray .needs-you-tray-row button'))
          .find(button => button.querySelector('strong')?.textContent.trim() === "Builder · catalog")`;
        await evaluate(reader, `(${needsYou}).click()`);
        if ((await until(reader, `Boolean(${trayResponse})`)).timed_out) {
          throw new Error("Needs you did not offer the waiting Builder while its terminal was open");
        }
        await evaluate(reader, `(${trayResponse}).click()`);
        if ((await until(reader, "document.querySelector('[data-response-pane]') !== null")).timed_out) {
          throw new Error("Needs you closed the Builder's terminal without opening Respond");
        }
        await openTerminalDockFromRespond(reader);
      }
      const room = await until(reader, `(() => {
        const r = ${terminalRoom};
        return r.waiting && r.height === r.minimum && r.rows >= 5 && r.inside && r.output;
      })()`);
      if (room.timed_out) {
        throw new Error(`${width}px: a terminal opened while waiting lacks room: ${JSON.stringify(await evaluate(reader, terminalRoom))}`);
      }
      if (captureDir) {
        await capturePNG(reader, path.join(captureDir, "build-turn-pause", `builder-terminal-waiting-minimum-${width}-${theme}.png`));
      }
    }
    await setViewportAndTheme(reader, viewport, theme);
    await waitForFiniteAnimations(reader, '(document.getElementById("highbay-agents")?.getAnimations({ subtree: true }) ?? [])',
      "the waiting Builder terminal");
    await recordTerminalRoom(reader);
  } finally {
    await dt.send("Target.activateTarget", { targetId: tab.targetId });
  }
}

// closeMinimumBuilderTerminal closes the reader and its browser context.
async function closeMinimumBuilderTerminal(tab, reader) {
  await closeTab(reader);
  await tab.dt.send("Target.disposeBrowserContext", { browserContextId: reader.browserContextId });
  await tab.dt.send("Target.activateTarget", { targetId: tab.targetId });
}

// dragAgentsDock verifies the visible preview and the layout when the pointer
// stays or returns to where it started.
async function dragAgentsDock(tab, label, { target, beforeRelease, motion = "resize" } = {}) {
  const settled = await until(tab, `document.querySelector("#highbay-agents")?.getAnimations().length === 0`, 3000);
  if (settled.timed_out) throw new Error(`${label}: dock entry did not finish`);
  const drag = await evaluate(tab, `(() => {
      const pane = document.querySelector("#highbay-agents");
      const handle = pane.querySelector("[role='separator']");
      const grip = handle.getBoundingClientRect();
      const x = grip.x + grip.width / 2;
      const y = grip.y + grip.height / 2;
      const hit = document.elementFromPoint(x, y);
      const right = handle.getAttribute("aria-orientation") === "vertical";
      return { x, y, right, pixels: right ? pane.offsetWidth : pane.offsetHeight,
        minimum: Number(handle.getAttribute("aria-valuemin")), hit: handle.contains(hit), cursor: getComputedStyle(handle).cursor };
    })()`);
  if (!drag.hit || drag.cursor !== (drag.right ? "ew-resize" : "ns-resize")) {
    throw new Error(`${label}: the edge did not expose its resize cursor: ${JSON.stringify(drag)}`);
  }
  if (drag.right && motion === "resize") {
    const edgeColor = `getComputedStyle(document.querySelector("#highbay-agents [role='separator']"), "::before").backgroundColor`;
    await tab.dt.send("Input.dispatchMouseEvent", { type: "mouseMoved", x: drag.x - 40, y: drag.y }, tab.sessionId);
    const rest = await evaluate(tab, edgeColor);
    await tab.dt.send("Input.dispatchMouseEvent", { type: "mouseMoved", x: drag.x, y: drag.y }, tab.sessionId);
    const hover = await evaluate(tab, edgeColor);
    if (rest !== "rgba(0, 0, 0, 0)" || hover === rest) throw new Error(`${label}: the plain border did not highlight on hover`);
  }
  const towardMinimum = drag.pixels - 32 >= drag.minimum ? 32 : -32;
  const movement = target === undefined ? towardMinimum : drag.pixels - target;
  let x = drag.x;
  let y = drag.y;
  const layout = `(() => {
    const pane = document.querySelector("#highbay-agents");
    const stage = pane.parentElement.querySelector(":scope > main");
    const grip = pane.querySelector("[role='separator']");
    return {
      dock: pane.getBoundingClientRect().toJSON(), stage: stage.getBoundingClientRect().toJSON(),
      announced: Number(grip.getAttribute("aria-valuenow")),
      savedWidth: localStorage.getItem("highbay.agents.dock-width"),
      savedHeight: localStorage.getItem("highbay.agents.dock-height"),
    };
  })()`;
  const opening = motion === "resize" ? undefined : await evaluate(tab, layout);
  const expectOpening = async (phase) => {
    await waitForPaint(tab);
    const current = await evaluate(tab, layout);
    if (JSON.stringify(current) !== JSON.stringify(opening)) {
      throw new Error(`${label}: ${phase} changed the dock: ${JSON.stringify({ opening, current })}`);
    }
  };
  await tab.dt.send("Input.dispatchMouseEvent", {
    type: "mousePressed", button: "left", buttons: 1, clickCount: 1, x, y,
  }, tab.sessionId);
  let resizedPixels = drag.pixels;
  try {
    if (opening !== undefined) await expectOpening("holding the separator before moving");
    if (motion !== "press") {
      x += drag.right ? movement : 0;
      y += drag.right ? 0 : movement;
      await tab.dt.send("Input.dispatchMouseEvent", { type: "mouseMoved", buttons: 1, x, y }, tab.sessionId);
      await waitForPaint(tab);
      const resized = await evaluate(tab, `(() => {
        const pane = document.querySelector("#highbay-agents");
        return { dragging: pane.dataset.dragging, pixels: pane.${drag.right ? "offsetWidth" : "offsetHeight"},
          transition: getComputedStyle(pane).transitionProperty, selected: !getSelection().isCollapsed };
      })()`);
      if (resized.dragging !== "true" || Math.abs(resized.pixels - (drag.pixels - movement)) > 1 ||
          resized.transition !== "none" || (drag.right && resized.selected)) {
        throw new Error(`${label}: dock drag did not resize immediately: ${JSON.stringify({ drag, resized })}`);
      }
      resizedPixels = resized.pixels;
    }
    if (motion === "return") {
      x = drag.x;
      y = drag.y;
      await tab.dt.send("Input.dispatchMouseEvent", { type: "mouseMoved", buttons: 1, x, y }, tab.sessionId);
      await expectOpening("returning to the starting point with the separator held");
    }
    await beforeRelease?.();
  } finally {
    await tab.dt.send("Input.dispatchMouseEvent", {
      type: "mouseReleased", button: "left", clickCount: 1, x, y: drag.right ? 1 : y,
    }, tab.sessionId);
  }
  const released = await until(tab, `document.querySelector("#highbay-agents")?.dataset.dragging === undefined`, 1000);
  if (released.timed_out) throw new Error(`${label}: releasing the pointer left the dock in drag mode`);
  if (opening !== undefined) await expectOpening("releasing the separator");
  return resizedPixels;
}

// verifyAgentsDockMotion exercises the same close, reopen, and resize controls
// people use, including the short phone layout and an active exit transition.
async function verifyAgentsDockMotion(tab, viewports, theme) {
  const dock = "#highbay-agents";
  const toggle = "#highbay-agents-toggle";
  const atRight = `getComputedStyle(document.querySelector("${dock}")).getPropertyValue("--dock-place").trim() === "right"`;
  for (const vp of viewports) {
    await setViewportAndTheme(tab, vp, theme);
    await evaluate(tab, `document.querySelector("${toggle}").focus()`);
    await openProjectChannel(tab);
    const right = await evaluate(tab, atRight);
    if (right !== vp.width >= 1360) throw new Error(`${vp.name}: the Agents panel is at the ${right ? "right" : "bottom"}`);
    let resizedHeight;
    if (right) {
      const fills = await evaluate(tab, `(() => {
        const pane = document.querySelector("${dock}");
        const rect = pane.getBoundingClientRect();
        return rect.right >= innerWidth - 1 && rect.bottom >= innerHeight - 1 && rect.height > innerHeight / 2 &&
          pane.querySelector("[role='separator']").getAttribute("aria-orientation") === "vertical";
      })()`);
      if (!fills) throw new Error(`${vp.name}: the right Agents panel did not fill the height with a resize edge`);
    } else {
      resizedHeight = await dragAgentsDock(tab, vp.name + " Project channel");
    }

    const exit = await evaluate(tab, `(async () => {
      document.querySelector("#highbay-dock-close").click();
      await new Promise(requestAnimationFrame);
      const pane = document.querySelector("${dock}");
      const trigger = document.querySelector("${toggle}");
      const correctExit = pane?.inert === true && getComputedStyle(pane).position === "fixed" &&
        trigger.getAttribute("aria-expanded") === "false" && trigger === document.activeElement;
      trigger.click();
      await new Promise(requestAnimationFrame);
      // The Agents box leaves while the panel shows.
      return correctExit && document.querySelector("${dock}") === pane && !pane.inert &&
        document.querySelector("${toggle}") === null;
    })()`);
    if (!exit) throw new Error(`${vp.name}: dock exit, focus return, or rapid reopen lost its state`);
    await closeAgentsDock(tab);
    if (right) continue;
    await openProjectChannel(tab);
    const persistedHeight = await evaluate(tab, `document.querySelector("${dock}").offsetHeight`);
    if (persistedHeight !== resizedHeight) throw new Error(`${vp.name}: reopening lost the pointer resize`);
    await evaluate(tab, `document.querySelector("${dock} [role='separator']")
      .dispatchEvent(new MouseEvent("dblclick", { bubbles: true }))`);
    await closeAgentsDock(tab);
    if (!vp.mobile) {
      await openActivityWithPointer(tab);
      await dragAgentsDock(tab, vp.name + " Activity");
      await evaluate(tab, `document.querySelector("${dock} [role='separator']")
        .dispatchEvent(new MouseEvent("dblclick", { bubbles: true }))`);
      await closeAgentsDock(tab);
    }
  }

  await setViewportAndTheme(tab, viewports[0], theme);
  await tab.dt.send("Emulation.setEmulatedMedia", {
    features: [
      { name: "prefers-color-scheme", value: theme },
      { name: "prefers-reduced-motion", value: "reduce" },
    ],
  }, tab.sessionId);
  await openProjectChannel(tab);
  const noMotion = await evaluate(tab, `(() => {
    const pane = document.querySelector("${dock}");
    const grip = pane.querySelector("[role='separator']");
    const control = grip.getClientRects().length > 0 ? grip : pane.querySelector("[role='tab'][aria-selected='true']");
    control.focus();
    return pane.getAnimations().length === 0 && document.activeElement === control;
  })()`);
  await tab.dt.send("Input.dispatchKeyEvent", {
    type: "keyDown", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27,
  }, tab.sessionId);
  await tab.dt.send("Input.dispatchKeyEvent", {
    type: "keyUp", key: "Escape", code: "Escape", windowsVirtualKeyCode: 27,
  }, tab.sessionId);
  const closed = await until(tab, `document.querySelector("${dock}") === null &&
    document.activeElement === document.querySelector("${toggle}")`, 1500);
  if (!noMotion || closed.timed_out) throw new Error("reduced-motion dock did not close cleanly with Escape");
  await setViewportAndTheme(tab, viewports[0], theme);
}

// Reopen the browser link after approval completes and exercise the saved
// result, its evidence, and the Architect's error before any new work arrives.
async function reopenCompletedProject(tab, origin, captureDir, scenarioName, viewports, themes) {
  const { url } = await uxRequest(origin, "POST", "/__ux/link");
  await navigate(tab, url);
  const mergedLink = "section[aria-label='Merged'] .workspace-rows a";
  const home = await until(tab, `document.querySelector(${JSON.stringify(mergedLink)}) !== null`, 10000);
  if (home.timed_out) {
    throw new Error("verify-repair-recovery: a fresh workspace lost the saved merge");
  }
  await evaluate(tab, `document.querySelector(${JSON.stringify(mergedLink)}).click()`);
  const verdict = await until(tab,
    `/^merged into /i.test(document.querySelector(".verdict-title-row h1")?.textContent?.trim() ?? "")`, 10000);
  if (verdict.timed_out) {
    throw new Error("verify-repair-recovery: the saved result did not reopen as merged");
  }
  await waitForPaint(tab);
  const result = await measureAndCaptureViewports(
    tab, captureDir, scenarioName, "reopened-merged-result", viewports, themes
  );

  await evaluate(tab, `Array.from(document.querySelectorAll(".verdict-tabs a"))
    .find((link) => link.textContent.trim() === "Evidence & runs")?.click()`);
  const evidenceReady = await until(tab, `(() => {
    const rendered = document.querySelector(".verification-evidence");
    const headings = Array.from(rendered?.querySelectorAll("h2") ?? [], (item) => item.textContent.trim());
    return headings.includes("Approval on record") &&
      (headings.some((item) => /scenarios? passed/.test(item)) ||
        Array.from(rendered.querySelectorAll("button")).some((button) => button.textContent.trim() === "Copy technical details")) &&
      !Array.from(rendered.querySelectorAll("button")).some((button) => /^check again$/i.test(button.textContent.trim()));
  })()`, 10000);
  if (evidenceReady.timed_out) {
    throw new Error("verify-repair-recovery: the reopened merge did not show its saved verification and approval");
  }
  await waitForPaint(tab);
  const evidence = await measureAndCaptureViewports(
    tab, captureDir, scenarioName, "reopened-merged-evidence", viewports, themes
  );
  await evaluate(tab, `Array.from(document.querySelectorAll(".verdict-tabs a"))
    .find((link) => link.textContent.trim() === "Overview")?.click()`);
  const overview = await until(tab, `document.querySelector(".verdict-tabs [aria-current='page']")?.textContent.trim() === "Overview"`, 10000);
  if (overview.timed_out) {
    throw new Error("verify-repair-recovery: could not return to the merged overview");
  }

  await verifyAgentsDockMotion(tab, viewports, themes[0]);
  await openProjectChannel(tab);
  await evaluate(tab, `Promise.allSettled(
    document.querySelector(".ui-dock").getAnimations().map((animation) => animation.finished)
  )`);
  await openModels(tab);
  await requireArchitectModelStatus(tab, "Reported an error");
  if (await evaluate(tab, 'document.querySelector("#highbay-needs-you-toggle") !== null')) {
    throw new Error("verify-repair-recovery: the Architect's error needs no action in a completed project");
  }
  await waitForFiniteAnimations(tab, 'document.getElementById("highbay-agents-models").getAnimations({ subtree: true })',
    "Models opening on the merged project");
  await waitForPaint(tab);
  const models = await measureAndCaptureViewports(
    tab, captureDir, scenarioName, "reopened-architect-reported-error", viewports, themes
  );
  await closeModels(tab);
  await selectDockTab(tab, "Activity");
  if (await evaluate(tab, `Array.from(document.querySelectorAll(".activity-panel-role"))
    .some(row => row.querySelector(".activity-panel-role-title")?.textContent.trim().startsWith("Architect") &&
      Array.from(row.querySelectorAll("button")).some(button => button.textContent.trim().startsWith("Restart")))`)) {
    throw new Error("verify-repair-recovery: Activity offered recovery for a completed Architect assignment");
  }
  await openModels(tab);
  return [
    {
      tab: "reopened_merged_result",
      metrics: result.viewportMetrics[viewports[0].name],
      viewport_metrics: result.viewportMetrics,
      captures: result.captures,
    },
    {
      tab: "reopened_merged_evidence",
      metrics: evidence.viewportMetrics[viewports[0].name],
      viewport_metrics: evidence.viewportMetrics,
      captures: evidence.captures,
    },
    {
      tab: "reopened_architect_reported_error",
      metrics: models.viewportMetrics[viewports[0].name],
      viewport_metrics: models.viewportMetrics,
      captures: models.captures,
    },
  ];
}

// verifyCustomModelLayout edits a saved choice while its Architect is running
// and checks the field, every role name, and the restart action on phones.
async function verifyCustomModelLayout(tab, viewports, themes, captureDir) {
  const selectedViewports = withCompactPhoneViewport(viewports).filter(({ width, height }) =>
    width === 1440 && height === 900 || width === 390 && (height === 844 || height === 667));
  await setViewportAndTheme(tab, viewports[0], themes[0]);
  await openProjectChannel(tab);
  await openModels(tab);
  const panel = '#highbay-agents-models[open] .highbay-modal-body';
  const row = panel + ' .model-control-row[aria-label="Architect"]';
  const picker = row + " .model-picker button";
  const edit = row + " .model-edit-id:not(:disabled)";
  const input = row + " .model-id-field input";
  const ready = await until(tab, `Boolean(document.querySelector(${JSON.stringify(picker)}))`);
  if (ready.timed_out) throw new Error("Models did not display the Architect's model picker");
  await evaluate(tab, `document.querySelector(${JSON.stringify(picker)}).click()`);
  const custom = `Array.from(document.querySelectorAll(".model-choice-menu[data-state=open] [role=option]"))
    .find(option => option.textContent.trim().startsWith("Custom model ID"))`;
  const offered = await until(tab, `Boolean(${custom})`);
  if (offered.timed_out) throw new Error("Models did not offer Custom model ID");
  await evaluate(tab, `(${custom}).click()`);
  const focused = await until(tab, `document.activeElement?.matches(${JSON.stringify(input)})`);
  if (focused.timed_out) throw new Error("Models did not focus the custom ID field");
  await tab.dt.send("Input.insertText", { text: "fixture-custom-model" }, tab.sessionId);
  await evaluate(tab, `document.activeElement.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }))`);
  const saved = await until(tab, `(() => {
    const architect = document.querySelector(${JSON.stringify(row)});
    return document.querySelector(${JSON.stringify(edit)}) !== null &&
      Array.from(architect.querySelectorAll(".model-pending button"))
        .some(button => button.textContent.trim() === "Restart Architect" && !button.disabled);
  })()`);
  if (saved.timed_out) throw new Error("The custom model choice did not offer Restart Architect");

  const failures = [];
  for (const viewport of selectedViewports) {
    await setViewportAndTheme(tab, viewport, themes[0]);
    const canEdit = await until(tab, `Boolean(document.querySelector(${JSON.stringify(edit)}))`);
    if (canEdit.timed_out) throw new Error(`Models did not make Edit ID available at ${viewport.name}`);
    await evaluate(tab, `(() => {
      document.querySelector(${JSON.stringify(panel)}).scrollLeft = 0;
      document.querySelector(${JSON.stringify(edit)}).click();
    })()`);
    const editing = await until(tab, `Boolean(document.querySelector(${JSON.stringify(input)}))`);
    if (editing.timed_out) throw new Error(`Models did not reopen the Model ID field at ${viewport.name}`);
    for (const theme of themes) {
      await setViewportAndTheme(tab, viewport, theme);
      const metrics = await evaluate(tab, `(() => {
        const models = document.querySelector(${JSON.stringify(panel)});
        const bounds = models.getBoundingClientRect();
        const select = document.querySelector(${JSON.stringify(picker)}).getBoundingClientRect();
        const field = document.querySelector(${JSON.stringify(input)}).getBoundingClientRect();
        const clipped = Array.from(models.querySelectorAll(".model-identity h3, .model-control-row button, .model-control-row input"))
          .filter(control => {
            const box = control.getBoundingClientRect();
            return box.width > 0 && (box.left < bounds.left - 1 || box.right > bounds.left + models.clientWidth + 1);
          }).map(control => control.getAttribute("aria-label") || control.placeholder || control.textContent.trim());
        return {
          scrollWidth: models.scrollWidth, clientWidth: models.clientWidth, scrollLeft: models.scrollLeft,
          pickerBottom: select.bottom, fieldTop: field.top,
          pickerLeft: select.left, fieldLeft: field.left, pickerRight: select.right, fieldRight: field.right, clipped,
        };
      })()`);
      if (captureDir) {
        await capturePNG(tab, path.join(captureDir, "reopen-architect-delivery",
          `custom-model-${viewport.name}-${theme}.png`));
      }
      if (metrics.scrollWidth > metrics.clientWidth || metrics.scrollLeft !== 0 || metrics.clipped.length > 0 ||
          (viewport.mobile && (metrics.fieldTop < metrics.pickerBottom - 1 ||
            Math.abs(metrics.fieldLeft - metrics.pickerLeft) > 1 ||
            Math.abs(metrics.fieldRight - metrics.pickerRight) > 1))) {
        failures.push({ viewport: viewport.name, theme, ...metrics });
      }
    }
    await evaluate(tab, `document.querySelector(${JSON.stringify(input)})
      .dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }))`);
    const closed = await until(tab, `document.querySelector(${JSON.stringify(input)}) === null`);
    if (closed.timed_out) throw new Error(`Models did not close the Model ID editor at ${viewport.name}`);
  }
  if (failures.length > 0) throw new Error("The custom Model ID editor must keep the Models controls in view: " + JSON.stringify(failures));
  await closeModels(tab);
  await closeAgentsDock(tab);
}

// Open Models from its labeled action and check its keyboard return.
async function openModels(tab) {
  const trigger = `Array.from(document.querySelectorAll("#highbay-agents button"))
    .find(button => button.textContent.trim() === "Models")`;
  await evaluate(tab, `(${trigger}).focus(); (${trigger}).click()`);
  const opened = await until(tab, 'document.querySelector("#highbay-agents-models[open]") !== null');
  if (opened.timed_out) throw new Error("Models did not open from the Agents panel");
}

async function closeModels(tab) {
  await evaluate(tab, 'document.querySelector("#highbay-agents-models-close")?.click()');
  const closed = await until(tab, '!document.querySelector("#highbay-agents-models[open]")');
  if (closed.timed_out) throw new Error("Models did not close");
}

// requireArchitectModelStatus waits for Models to reflect the server decision
// for the same role before and after a new request is accepted.
async function requireArchitectModelStatus(tab, status) {
  const model = await until(tab, `(() => {
    const row = document.querySelector('#highbay-agents-models[open] .model-control-row[aria-label="Architect"]');
    if (!row || row.getBoundingClientRect().width === 0) return false;
    return row.querySelector(".model-status")?.textContent?.trim() === ${JSON.stringify(status)} &&
      row.querySelector(".model-pending button") === null &&
      !/stopped before finishing its assignment/i.test(row.textContent);
  })()`, 10000);
  if (model.timed_out) {
    const observed = await evaluate(tab, `({
      tab: document.querySelector(".ui-dock")?.dataset.tab,
      architect: document.querySelector('#highbay-agents-models[open] .model-control-row[aria-label="Architect"]')?.innerText,
    })`);
    throw new Error(`verify-repair-recovery: Models did not show the Architect as "${status}": ${JSON.stringify(observed)}`);
  }
}

// checkFlowSearchWithAgentsOpen scrolls the long flow list to its end while the
// Agents panel is open, when the stage scrolls on its own below the project tabs.
// The focused search field must stay whole, with its focus ring, inside the stage.
async function checkFlowSearchWithAgentsOpen(tab, viewport, theme) {
  const opened = 'document.querySelector("#highbay-agents[data-state=open]:not([hidden])") !== null';
  const wasOpen = await evaluate(tab, opened);
  await setViewportAndTheme(tab, { width: 1280, height: 820 }, theme);
  if (!wasOpen) await evaluate(tab, 'document.querySelector(".workspace-activity-panel button").click(), true');
  if ((await until(tab, opened)).timed_out) throw new Error("the Agents panel did not open beside the flow list");
  await waitForPaint(tab);
  const field = await evaluate(tab, `(() => {
    const stage = document.querySelector("#highbay-workspace-view > main");
    const rail = document.querySelector(".fl-rail");
    const search = rail.querySelector("input[type=search]");
    search.focus({ preventScroll: true });
    stage.scrollTop = stage.scrollHeight;
    rail.scrollTop = rail.scrollHeight;
    const ring = 3;
    return {
      focused: document.activeElement === search,
      scrolled: stage.scrollTop,
      overflows: rail.scrollHeight - rail.clientHeight,
      above: search.getBoundingClientRect().top - ring - stage.getBoundingClientRect().top,
      beside: search.getBoundingClientRect().left - ring - rail.getBoundingClientRect().left,
    };
  })()`);
  if (!field.focused || field.scrolled < 40 || field.overflows < 40 || field.above < 0 || field.beside < 0) {
    throw new Error(`the flow search field did not stay in view above the open Agents panel: ${JSON.stringify(field)}`);
  }
  await evaluate(tab, `document.activeElement.blur(), document.querySelector(".fl-rail").scrollTop = 0,
    document.querySelector("#highbay-workspace-view > main").scrollTop = 0, true`);
  if (!wasOpen) await closeAgentsDock(tab);
  await setViewportAndTheme(tab, viewport, theme);
}

// exploreDesignSubtabs visits all 5 Design Studio tabs in Scenario 4 and fails
// loudly if any expected tab cannot be opened.
async function exploreDesignSubtabs(tab, captureDir, scenarioName, viewports, themes) {
  const tabReports = [];
  let selectedFlowURL;
  const tabsToVisit = [
    { key: "overview", pattern: /^(overview|all flows)$/i, readyExpr: "document.querySelector('.fl-body, .overview-flows, main h2') !== null" },
    { key: "design_doc", pattern: /^design doc$/i, readyExpr: "document.querySelector('.doc-nav, .doc-paper') !== null" },
    { key: "goa_source", pattern: /^goa source$/i, readyExpr: "document.querySelector('.goa-source[data-source-ready=\"true\"] .goa-source-code, .goa-source-empty') !== null" },
    { key: "architecture", pattern: /^architecture$/i, readyExpr: "document.querySelector('.ui-design-diagram-stage svg g.zoom') !== null" },
    { key: "contracts", pattern: /^contracts$/i, readyExpr: "document.querySelector('.contracts-view, input[placeholder*=\"contract\" i], main h2') !== null" },
  ];
  for (const item of tabsToVisit) {
    const switched = await evaluate(
      tab,
      `(() => {
        const re = new RegExp(${JSON.stringify(item.pattern.source)}, "i");
        const el = Array.from(document.querySelectorAll("a, button, [role='tab']")).find((n) => re.test((n.textContent || "").trim()));
        if (el) { el.click(); return true; }
        return false;
      })()`
    );
    if (!switched) {
      throw new Error(`${scenarioName}: expected Design tab ${item.key} was not found`);
    }
    const ready = await until(tab, item.readyExpr, 10000);
    if (ready.timed_out) {
      throw new Error(`${scenarioName}: Design tab ${item.key} did not render`);
    }

    if (item.key === "design_doc") {
      const openedFlows = await evaluate(
        tab,
        `(() => {
          const flowLink = Array.from(document.querySelectorAll(".doc-nav a, .doc-nav button, a, button")).find((n) =>
            /^flows(\\.md)?$/i.test((n.textContent || "").trim()) || /flows\\.md/i.test(n.getAttribute("href") || "")
          );
          if (flowLink) { flowLink.click(); return true; }
          return false;
        })()`
      );
      if (!openedFlows) {
        throw new Error(`${scenarioName}: Flows link missing in Design doc navigation`);
      }
      const flowsReady = await until(tab, "location.search.includes('flows.md') || /flows\\.md/i.test(document.body.innerText)", 8000);
      if (flowsReady.timed_out) {
        throw new Error(`${scenarioName}: flows.md did not open inside Design doc`);
      }
      // Wait for embedded multi-participant flow SVGs to render.
      await until(tab, "document.querySelectorAll('.doc-paper svg g.zoom').length > 0", 6000);
    }
    if (item.key === "overview") await checkFlowSearchWithAgentsOpen(tab, viewports[0], themes[0]);
    let sourceRailCheck = null;
    if (item.key === "goa_source") {
      await waitForPaint(tab);
      sourceRailCheck = await evaluate(
        tab,
        `(() => {
          const rail = document.querySelector(".goa-source-rail");
          const code = document.querySelector(".goa-source-code");
          const outline = document.querySelector(".goa-source-outline");
          const railRect = rail ? rail.getBoundingClientRect() : null;
          return {
            rail_visible: Boolean(railRect && railRect.width > 120 && railRect.height > 80),
            default_file: code ? (code.getAttribute("aria-label") || "") : "",
            file_count: document.querySelectorAll(".goa-source-file-list a").length,
            outline_count: outline ? outline.querySelectorAll("a").length : 0,
          };
        })()`
      );
    }
    let resizeZoomCheck = null;
    if (item.key === "architecture" && viewports.length >= 2) {
      await waitForPaint(tab);
      const readingURL = await evaluate(tab, "location.href");
      const readScaleAndVisibility = `(() => {
        const stage = document.querySelector(".ui-design-diagram-stage");
        const drawing = stage?.querySelector("svg g.zoom");
        if (!stage || !drawing) return { scale: 0, visible: false };
        const raw = drawing.getAttribute("transform") || "";
        const m = raw.match(/scale\\(([^)]+)\\)/);
        const scale = m ? parseFloat(m[1]) || 0 : 0;
        const sr = stage.getBoundingClientRect();
        const dr = drawing.getBoundingClientRect();
        const overlapW = Math.max(0, Math.min(sr.right, dr.right) - Math.max(sr.left, dr.left));
        const overlapH = Math.max(0, Math.min(sr.bottom, dr.bottom) - Math.max(sr.top, dr.top));
        const needW = Math.min(dr.width * 0.55, sr.width * 0.45);
        const needH = Math.min(dr.height * 0.55, sr.height * 0.45);
        return { scale: Math.round(scale * 1000) / 1000, visible: dr.width > 0 && dr.height > 0 && overlapW >= needW && overlapH >= needH };
      })()`;
      await setViewportAndTheme(tab, viewports[0], themes[0]);
      await evaluate(tab, `document.querySelector(".ui-design-diagram-stage .mdl-zoom-in")?.click(), true`);
      await waitForPaint(tab);
      const zoomedDesktop = await evaluate(tab, readScaleAndVisibility);
      await setViewportAndTheme(tab, viewports[1], themes[0]);
      await sleep(80);
      await waitForPaint(tab);
      const zoomedPhone = await evaluate(tab, readScaleAndVisibility);
      await setViewportAndTheme(tab, viewports[0], themes[0]);
      await sleep(80);
      await waitForPaint(tab);
      const zoomedBackDesktop = await evaluate(tab, readScaleAndVisibility);
      // Fit the entire drawing to exercise the separate reading zoom action.
      await evaluate(tab, `document.querySelector(".ui-design-diagram-stage .mdl-zoom-whole")?.click(), true`);
      await waitForPaint(tab);
      // Probe dark boundary label contrast, multi-step zoom centering, and real scroll reachability.
      await setViewportAndTheme(tab, viewports[0], "dark");
      const boundaryContrast = await evaluate(
        tab,
        `(() => {
          const stage = document.querySelector(".ui-design-diagram-stage");
          const label = stage?.querySelector("g.groups > g.group > text, g.boundary text");
          if (!stage || !label) return null;
          const lum = (color) => {
            const nums = (color || "").match(/[0-9.]+/g);
            if (!nums || nums.length < 3) return 0;
            const [r, g, b] = nums.slice(0, 3).map((v) => {
              const c = Number(v) / 255;
              return c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
            });
            return 0.2126 * r + 0.7152 * g + 0.0722 * b;
          };
          const fg = getComputedStyle(label).fill;
          const bg = getComputedStyle(stage).backgroundColor;
          const l1 = lum(fg);
          const l2 = lum(bg);
          const ratio = (Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05);
          return { text: (label.textContent || "").trim(), fg, bg, ratio: Math.round(ratio * 100) / 100 };
        })()`
      );
      const pressEnter = async () => {
        const enter = { key: "Enter", code: "Enter", windowsVirtualKeyCode: 13 };
        await tab.dt.send("Input.dispatchKeyEvent", { ...enter, type: "keyDown", text: "\r", unmodifiedText: "\r" }, tab.sessionId);
        await tab.dt.send("Input.dispatchKeyEvent", { ...enter, type: "keyUp" }, tab.sessionId);
      };
      const oneClickReading = async (viewport) => {
        await setViewportAndTheme(tab, viewport, "dark");
        const transform = 'document.querySelector(".ui-design-diagram-stage g.zoom").getAttribute("transform")';
        const wholeScale = await evaluate(tab, transform);
        const action = 'document.querySelector(".ui-diagram-head [data-diagram-read]")';
        await evaluate(tab, `${action}.focus({ preventScroll: true })`);
        await pressEnter();
        if ((await until(tab, `document.activeElement?.matches(".mdl-zoom-whole") && ${action} === null`)).timed_out) {
          throw new Error("Reading zoom did not focus the existing Show whole diagram button");
        }
        await waitForPaint(tab);
        const { diagrams } = await collectMetrics(tab);
        const readable = diagrams.find((diagram) => diagram.full_details);
        if (captureDir) {
          await capturePNG(tab, path.join(captureDir, scenarioName, `tab-architecture-${viewport.name}-dark-reading.png`));
        }
        await pressEnter();
        if ((await until(tab, `${action} !== null && ${transform} === ${JSON.stringify(wholeScale)}`)).timed_out) {
          throw new Error("Show whole diagram did not restore the original fit after reading zoom");
        }
        return readable?.min_primary_font_px ?? 0;
      };
      const desktopReadingFontPx = await oneClickReading(viewports[0]);
      const phoneReadingFontPx = await oneClickReading(viewports[1]);
      await setViewportAndTheme(tab, viewports[0], themes[0]);
      const zoomForOverflow = async (steps) => {
        for (let i = 0; i < steps; i++) {
          await evaluate(tab, `document.querySelector(".ui-design-diagram-stage .mdl-zoom-in").click(), true`);
        }
        await waitForPaint(tab);
      };
      await zoomForOverflow(8);
      const desktopZoomProbe = await evaluate(
        tab,
        `(() => {
          const stage = document.querySelector(".ui-design-diagram-stage");
          const scroller = stage?.querySelector(".ui-diagram-scroll");
          const viewer = stage?.querySelector(".mdl-viewer");
          const svg = stage?.querySelector("svg");
          const drawing = svg?.querySelector("g.zoom");
          if (!stage || !scroller || !viewer || !svg || !drawing) return null;
          const sr = stage.getBoundingClientRect();
          const dr = drawing.getBoundingClientRect();
          const scrollRangeX = scroller.scrollWidth - scroller.clientWidth;
          const scrollRangeY = scroller.scrollHeight - scroller.clientHeight;
          const csScroll = getComputedStyle(scroller);
          const csViewer = getComputedStyle(viewer);
          const csSvg = getComputedStyle(svg);
          const beforeCenter = dr.left + dr.width / 2;
          let reachesLeft = dr.left >= sr.left - 4;
          let reachesRight = dr.right <= sr.right + 4;
          let reachesTop = dr.top >= sr.top - 4;
          let reachesBottom = dr.bottom <= sr.bottom + 4;
          if (scrollRangeX > 0) {
            scroller.scrollLeft = 0;
            reachesLeft = drawing.getBoundingClientRect().left >= sr.left - 4;
            scroller.scrollLeft = scrollRangeX;
            reachesRight = drawing.getBoundingClientRect().right <= sr.right + 4;
          }
          if (scrollRangeY > 0) {
            scroller.scrollTop = 0;
            reachesTop = drawing.getBoundingClientRect().top >= sr.top - 4;
            scroller.scrollTop = scrollRangeY;
            reachesBottom = drawing.getBoundingClientRect().bottom <= sr.bottom + 4;
          }
          return {
            stageW: Math.round(sr.width),
            stageH: Math.round(sr.height),
            drawW: Math.round(dr.width),
            drawH: Math.round(dr.height),
            stageCx: Math.round(sr.left + sr.width / 2),
            drawCx: Math.round(beforeCenter),
            driftX: Math.round(beforeCenter - (sr.left + sr.width / 2)),
            scrollRangeX,
            scrollRangeY,
            reachesLeft,
            reachesRight,
            reachesTop,
            reachesBottom,
            dataScrollX: stage.dataset.scrollX || "",
            dataScrollY: stage.dataset.scrollY || "",
            scrollCSS: csScroll.overflowX + "/" + csScroll.overflowY,
            viewerW: csViewer.width + " pos=" + csViewer.position + " ov=" + csViewer.overflow,
            svgAttr: svg.getAttribute("width") + "x" + svg.getAttribute("height") + " css=" + csSvg.width + "x" + csSvg.height + " pos=" + csSvg.position,
          };
        })()`
      );
      await evaluate(tab, `document.querySelector(".ui-design-diagram-stage .mdl-zoom-whole")?.click(), true`);
      await setViewportAndTheme(tab, viewports[1], themes[0]);
      await sleep(80);
      await waitForPaint(tab);
      await zoomForOverflow(10);
      const phoneScrollProbe = await evaluate(
        tab,
        `(() => {
          const stage = document.querySelector(".ui-design-diagram-stage");
          const scroller = stage?.querySelector(".ui-diagram-scroll");
          const viewer = stage?.querySelector(".mdl-viewer");
          const svg = stage?.querySelector("svg");
          const drawing = svg?.querySelector("g.zoom");
          if (!stage || !scroller || !viewer || !svg || !drawing) return null;
          const sr = stage.getBoundingClientRect();
          const dr = drawing.getBoundingClientRect();
          const scrollRangeX = scroller.scrollWidth - scroller.clientWidth;
          const scrollRangeY = scroller.scrollHeight - scroller.clientHeight;
          let reachesLeft = dr.left >= sr.left - 4;
          let reachesRight = dr.right <= sr.right + 4;
          let reachesTop = dr.top >= sr.top - 4;
          let reachesBottom = dr.bottom <= sr.bottom + 4;
          if (scrollRangeX > 0) {
            scroller.scrollLeft = 0;
            reachesLeft = drawing.getBoundingClientRect().left >= sr.left - 4;
            scroller.scrollLeft = scrollRangeX;
            reachesRight = drawing.getBoundingClientRect().right <= sr.right + 4;
          }
          if (scrollRangeY > 0) {
            scroller.scrollTop = 0;
            reachesTop = drawing.getBoundingClientRect().top >= sr.top - 4;
            scroller.scrollTop = scrollRangeY;
            reachesBottom = drawing.getBoundingClientRect().bottom <= sr.bottom + 4;
          }
          const csViewer = getComputedStyle(viewer);
          const csSvg = getComputedStyle(svg);
          return {
            stageW: Math.round(sr.width),
            stageH: Math.round(sr.height),
            drawW: Math.round(dr.width),
            drawH: Math.round(dr.height),
            scrollRangeX,
            scrollRangeY,
            reachesLeft,
            reachesRight,
            reachesTop,
            reachesBottom,
            dataScrollX: stage.dataset.scrollX || "",
            dataScrollY: stage.dataset.scrollY || "",
            viewerBox: Math.round(viewer.getBoundingClientRect().width) + "x" + Math.round(viewer.getBoundingClientRect().height) + " css=" + csViewer.width + "x" + csViewer.height + " pos=" + csViewer.position,
            svgAttr: svg.getAttribute("width") + "x" + svg.getAttribute("height") + " css=" + csSvg.width + "x" + csSvg.height + " pos=" + csSvg.position,
          };
        })()`
      );
      await evaluate(tab, `document.querySelector(".ui-design-diagram-stage .mdl-zoom-whole").click(), true`);
      await setViewportAndTheme(tab, viewports[0], themes[0]);
      await sleep(80);
      await waitForPaint(tab);
      const fitted = (await collectMetrics(tab)).diagrams.find(diagram => diagram.full_details);
      resizeZoomCheck = {
        scale_desktop_zoomed: zoomedDesktop.scale,
        scale_phone: zoomedPhone.scale,
        scale_desktop_after: zoomedBackDesktop.scale,
        visible_phone: zoomedPhone.visible,
        visible_desktop_after: zoomedBackDesktop.visible,
        zoom_preserved:
          zoomedDesktop.scale > 0 &&
          Math.abs(zoomedPhone.scale - zoomedDesktop.scale) <= 0.02 &&
          Math.abs(zoomedBackDesktop.scale - zoomedDesktop.scale) <= 0.02,
        desktop_reading_font_px: desktopReadingFontPx,
        phone_reading_font_px: phoneReadingFontPx,
        boundary_contrast: boundaryContrast,
        desktop_zoom_probe: desktopZoomProbe,
        phone_scroll_probe: phoneScrollProbe,
        fit_shows_whole: fitted?.whole_drawing_on_canvas ?? false,
      };
      await navigate(tab, readingURL);
      if ((await until(tab, 'document.querySelector(".ui-design-diagram-stage svg g.zoom") !== null')).timed_out) {
        throw new Error(`${scenarioName}: Architecture did not reopen at reading size`);
      }
    }
    if (item.key === "architecture" && selectedFlowURL !== undefined) {
      const architectureURL = await evaluate(tab, "location.href");
      const focused = new URL(architectureURL);
      const flow = new URL(selectedFlowURL).searchParams.get("flow");
      if (!flow) throw new Error("The open flow has no URL key");
      focused.searchParams.set("diagram", "services");
      focused.searchParams.set("flow", flow);
      await navigate(tab, focused.href);
      const highlighted = ".ui-design-diagram-stage g.node.mdl-highlighted";
      if ((await until(tab, `document.querySelector(${JSON.stringify(highlighted)}) !== null`)).timed_out) {
        throw new Error("The selected flow was not highlighted on the services diagram");
      }
      const neighbors = await evaluate(tab, `Array.from(
        document.querySelectorAll(".ui-design-diagram-stage g.node:not(.mdl-highlighted)"),
        (node) => ({ label: node.querySelector("text[data-field=name]")?.textContent, opacity: getComputedStyle(node).opacity })
      ).filter((node) => node.label)`);
      if (neighbors.length === 0 || neighbors.some((node) => node.opacity !== "1")) {
        throw new Error("An open flow must keep other services readable: " + JSON.stringify(neighbors));
      }
      await navigate(tab, architectureURL);
      if ((await until(tab, item.readyExpr)).timed_out) {
        throw new Error("The architecture diagram did not restore after checking the highlighted flow");
      }
    }
    let storyHeadings = null;
    let outlineLevels = null;
    if (item.key === "overview" || item.key === "design_doc") {
      await setViewportAndTheme(tab, viewports[0], themes[0]);
      const selector = item.key === "overview" ? ".fl-group-head" : ".doc-paper h2:not(.doc-h1)";
      storyHeadings = await evaluate(
        tab,
        `Array.from(document.querySelectorAll(${JSON.stringify(selector)})).map((el) => (el.textContent || "").trim()).filter(Boolean)`
      );
      if (item.key === "design_doc") {
        outlineLevels = await evaluate(
          tab,
          `Array.from(new Set(Array.from(document.querySelectorAll(".doc-outline-item")).map((el) => el.dataset.level || ""))).filter(Boolean)`
        );
      }
    }
    await waitForPaint(tab);
    const { viewportMetrics, captures } = await measureAndCaptureViewports(
      tab,
      captureDir,
      scenarioName,
      `tab-${item.key}`,
      viewports,
      themes
    );
    tabReports.push({
      tab: item.key,
      metrics: viewportMetrics[viewports[0].name],
      viewport_metrics: viewportMetrics,
      captures,
      source_rail_check: sourceRailCheck || undefined,
      resize_zoom_check: resizeZoomCheck || undefined,
      story_headings: storyHeadings || undefined,
      outline_levels: outlineLevels || undefined,
    });
    if (item.key === "overview") {
      // Also open a multi-service flow inside All flows so its sequence diagram,
      // humanized branches, and step actors are captured and checked across viewports.
      const selectedMulti = await evaluate(
        tab,
        `(() => {
          const links = Array.from(document.querySelectorAll(".fl-list a"));
          const target = links.find((a) => /confirm a book is available/i.test(a.textContent || "")) || links[1];
          if (!target) return false;
          target.click();
          return true;
        })()`
      );
      if (!selectedMulti) {
        throw new Error(`${scenarioName}: could not select a multi-service flow inside All flows`);
      }
      const multiReady = await until(tab, "document.querySelector('.fl-detail .ui-design-diagram-stage svg g.zoom') !== null", 8000);
      if (multiReady.timed_out) {
        throw new Error(`${scenarioName}: multi-service flow in All flows did not render its sequence diagram`);
      }
      selectedFlowURL = await evaluate(tab, "location.href");
      await waitForPaint(tab);
      const multiMeasured = await measureAndCaptureViewports(
        tab,
        captureDir,
        scenarioName,
        "tab-overview-multi",
        viewports,
        themes
      );
      const phone = viewports.find(viewport => viewport.mobile);
      if (phone !== undefined) {
        await setViewportAndTheme(tab, phone, themes[0]);
        const opener = '.fl-detail .ui-diagram-expand button[aria-label="Maximize diagram"]';
        const beforeMaximize = await evaluate(tab, `(() => {
          const button = document.querySelector(${JSON.stringify(opener)});
          button.scrollIntoView({ block: "center" });
          button.focus({ preventScroll: true });
          const top = document.scrollingElement.scrollTop;
          const width = button.closest(".ui-design-diagram-stage").clientWidth;
          button.click();
          return { top, width };
        })()`);
        const restore = '.ui-design-diagram[data-maximized="true"] button[aria-label="Restore diagram size"]';
        if ((await until(tab, `document.activeElement?.matches(${JSON.stringify(restore)})`)).timed_out) {
          throw new Error(`${scenarioName}: the expanded sequence did not focus Restore`);
        }
        const expandedWidth = await evaluate(tab, 'document.querySelector(".ui-design-diagram[data-maximized=true] .ui-design-diagram-stage").clientWidth');
        if (expandedWidth < beforeMaximize.width) {
          throw new Error(`${scenarioName}: Maximize narrowed the sequence from ${beforeMaximize.width} to ${expandedWidth}px`);
        }
        const sequenceScroll = 'document.querySelector(".ui-design-diagram[data-maximized=true] .ui-diagram-scroll")';
        let initialScroll = 0;
        for (const [key, windowsVirtualKeyCode] of [["Tab", 9], ["ArrowRight", 39]]) {
          await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", key, code: key, windowsVirtualKeyCode }, tab.sessionId);
          await tab.dt.send("Input.dispatchKeyEvent", { type: "keyUp", key, code: key, windowsVirtualKeyCode }, tab.sessionId);
          if (key === "Tab") {
            if (!await evaluate(tab, `document.activeElement === ${sequenceScroll}`)) {
              throw new Error(`${scenarioName}: Tab did not reach the scrollable sequence`);
            }
            initialScroll = await evaluate(tab, `${sequenceScroll}.scrollLeft`);
          }
        }
        if ((await until(tab, `${sequenceScroll}.scrollLeft > ${initialScroll}`)).timed_out) {
          throw new Error(`${scenarioName}: ArrowRight did not reveal the later sequence steps`);
        }
        const escape = { key: "Escape", code: "Escape", windowsVirtualKeyCode: 27 };
        await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", ...escape }, tab.sessionId);
        await tab.dt.send("Input.dispatchKeyEvent", { type: "keyUp", ...escape }, tab.sessionId);
        const returned = await until(tab, `document.activeElement?.matches(${JSON.stringify(opener)}) &&
          Math.abs(document.scrollingElement.scrollTop - ${beforeMaximize.top}) < 2`);
        if (returned.timed_out) throw new Error(`${scenarioName}: Escape lost the sequence opener or page position`);
      }
      tabReports.push({
        tab: "overview_multi",
        metrics: multiMeasured.viewportMetrics[viewports[0].name],
        viewport_metrics: multiMeasured.viewportMetrics,
        captures: multiMeasured.captures,
      });
    }
  }
  return tabReports;
}

// probeDraftPreservation opens Project channel, types an unsent draft, advances
// one live transition via stepFn, and asserts focus and draft text survive
// untouched before closing the dock cleanly.
async function probeDraftPreservation(tab, stepFn) {
  const draftText = "Hold off on webhook retries until we confirm idempotency.";
  await openProjectChannel(tab);
  const typed = await evaluate(
    tab,
    `(() => {
      const ta = document.querySelector(".workspace-channel-compose textarea");
      if (!ta) return false;
      ta.focus();
      const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value").set;
      setter.call(ta, ${JSON.stringify(draftText)});
      ta.dispatchEvent(new Event("input", { bubbles: true }));
      return document.activeElement === ta && ta.value === ${JSON.stringify(draftText)};
    })()`
  );
  if (!typed) {
    throw new Error("draft preservation probe could not type into Project channel composer");
  }
  await evaluate(tab, `Promise.allSettled(
    document.querySelector(".ui-dock").getAnimations().map((animation) => animation.finished)
  )`);
  await waitForPaint(tab);
  const beforeMetrics = await collectMetrics(tab);
  const nextState = await stepFn();
  const afterMetrics = await collectMetrics(tab);
  const after = await evaluate(
    tab,
    `(() => {
      const ta = document.querySelector(".workspace-channel-compose textarea");
      return {
        draft_preserved: Boolean(ta && ta.value === ${JSON.stringify(draftText)}),
        focus_preserved: Boolean(ta && document.activeElement === ta),
      };
    })()`
  );
  // Close the Agents/Project channel dock cleanly and fail loudly if it stays
  // open so subsequent Build transitions measure the unobstructed stage.
  const closedClicked = await evaluate(
    tab,
    `(() => {
      const close =
        document.querySelector("#highbay-dock-close") ||
        Array.from(document.querySelectorAll(".ui-dock button[aria-label], .ui-dock button")).find((el) =>
          /close|hide/i.test((el.getAttribute("aria-label") || el.textContent || "").trim())
        );
      if (!close) return false;
      close.click();
      return true;
    })()`
  );
  if (!closedClicked) {
    throw new Error("draft preservation probe could not find Close button on .ui-dock");
  }
  const dockClosed = await until(
    tab,
    `(() => {
      const dock = document.querySelector(".ui-dock");
      if (!dock) return true;
      const r = dock.getBoundingClientRect();
      return r.width === 0 || r.height === 0;
    })()`,
    5000
  );
  if (dockClosed.timed_out) {
    throw new Error("draft preservation probe failed to close .ui-dock");
  }
  await waitForPaint(tab);
  return { nextState, beforeMetrics, afterMetrics, probe: { exercised: typed, ...after } };
}

// Read related positions in the same frame at each size and theme. Each
// selector gets its own series so callers can compare across live changes.
async function elementAnchors(tab, viewports, themes, ...selectors) {
  const anchors = selectors.map(() => []);
  for (const viewport of viewports) {
    for (const theme of themes) {
      await setViewportAndTheme(tab, viewport, theme);
      const points = await evaluate(tab, `${JSON.stringify(selectors)}.map(selector => {
        const element = document.querySelector(selector);
        const rect = element?.getBoundingClientRect();
        const buildLayout = element?.closest("#build-stage-detail") == null ? undefined : Object.fromEntries(
          [".workspace-bar", ".change-header", ".build-stage-header", ".build-stage-title h1",
            ".build-stage-actions", ".build-list", "#build-stage-detail"].map(selector => {
            const bounds = document.querySelector(selector)?.getBoundingClientRect();
            return [selector, bounds === undefined ? null : { top: bounds.top, height: bounds.height }];
          })
        );
        const root = document.documentElement;
        return {
          rect: rect?.toJSON() ?? null, clientWidth: root.clientWidth, scrollWidth: root.scrollWidth,
          heading: document.querySelector("main h1")?.textContent ?? "",
          scrollTop: document.scrollingElement.scrollTop,
          buildLayout,
        };
      })`);
      points.forEach((point, index) => {
        const selector = selectors[index];
        if (point.rect === null) {
          throw new Error(`${selector} is missing at ${viewport.name}/${theme}: ${JSON.stringify(point)}`);
        }
        const overflow = Math.max(0, point.scrollWidth - point.clientWidth);
        if (overflow > 0) {
          throw new Error(`The page overflows by ${overflow}px while measuring ${selector} at ${viewport.name}/${theme}: ${JSON.stringify(point)}`);
        }
        anchors[index].push({ viewport: viewport.name, theme, left: point.rect.left, top: point.rect.top + point.scrollTop,
          overflow, buildLayout: point.buildLayout });
      });
    }
  }
  return anchors;
}

function sameAnchors(before, after, label) {
  after.forEach((point, index) => {
    const original = before[index];
    if (Math.abs(point.left - original.left) > 1 || Math.abs(point.top - original.top) > 1) {
      const { buildLayout: beforeLayout, ...beforeAnchor } = original;
      const { buildLayout: afterLayout, ...afterAnchor } = point;
      const shifted = Object.entries(afterLayout ?? {}).flatMap(([selector, bounds]) => {
        const previous = beforeLayout?.[selector];
        if (previous?.top === bounds?.top && previous?.height === bounds?.height) return [];
        return [{ selector, before: previous, after: bounds }];
      });
      throw new Error(`${label} moved at ${point.viewport}/${point.theme}: ${JSON.stringify([beforeAnchor, afterAnchor])}` +
        (shifted.length === 0 ? "" : `\nBuild layout changed: ${JSON.stringify(shifted)}`));
    }
  });
}

// hasSavedRepairEvidence checks that the held repair's diagnostic is visible
// in the failed attempt that produced it.
function hasSavedRepairEvidence(metrics) {
  return metrics.failed_attempts.some(attempt => attempt.title.includes("Run #1") &&
    attempt.reasons.some(reason => reason.includes('"Available"') && reason.includes('"Awaiting confirmation"')));
}

// checkMobileBuildHeader checks each production heading with the largest action
// group, an empty action row, and a Paused badge in the real page's styles.
// The title always has space for two lines as the system font varies.
async function checkMobileBuildHeader(tab, themes) {
  await evaluate(tab, 'document.querySelector("[data-build-stage=service]").click()');
  const resultAction = await until(tab, 'document.querySelector(".build-stage-actions a[data-variant=primary]") !== null');
  if (resultAction.timed_out) throw new Error("Build header fixture needs the review action beside the other run controls");
  for (const width of [320, 390]) {
    for (const theme of themes) {
      await setViewportAndTheme(tab, { width, height: 844, mobile: true }, theme);
      const layout = await evaluate(tab, `(() => {
        const live = document.querySelector(".build-stage-header");
        const header = live.cloneNode(true);
        header.inert = true;
        Object.assign(header.style, {position: "absolute", visibility: "hidden",
          inlineSize: live.getBoundingClientRect().width + "px"});
        live.parentElement.append(header);
        const title = header.querySelector("h1");
        const actions = header.querySelector(".build-stage-actions");
        const buttons = Array.from(actions.children);
        const badge = document.createElement("span");
        badge.className = "ui-badge";
        badge.dataset.variant = "default";
        badge.textContent = "Paused";
        const failures = [];
        const headerStyle = getComputedStyle(header);
        const titleStyle = getComputedStyle(title);
        const lineHeight = Number.parseFloat(titleStyle.lineHeight);
        const titleFrameHeight = 2 * lineHeight;
        const expectedHeaderHeight = titleFrameHeight + Number.parseFloat(headerStyle.rowGap) + 44;
        for (const titleText of ${JSON.stringify(buildHeadingCases.map(({ title }) => title))}) {
          title.textContent = titleText;
          for (const mode of ["actions", "empty", "paused"]) {
            actions.replaceChildren(...(mode === "empty" ? [] : buttons));
            if (mode === "paused") title.after(badge);
            else badge.remove();
            const frameBounds = header.getBoundingClientRect();
            const titleBounds = title.getBoundingClientRect();
            const actionBounds = actions.getBoundingClientRect();
            const fits = Array.from(actions.children).every(control => {
              const rect = control.getBoundingClientRect();
              return rect.height >= 44 && rect.left >= frameBounds.left - 1 && rect.right <= frameBounds.right + 1 &&
                Math.abs(rect.top - actionBounds.top) <= 1 && Math.abs(rect.bottom - actionBounds.bottom) <= 1;
            });
            if (Math.abs(titleBounds.height - titleFrameHeight) > 1 || title.scrollWidth > title.clientWidth ||
                Math.abs(frameBounds.height - expectedHeaderHeight) > 1 || !fits ||
                (mode === "paused" && badge.getBoundingClientRect().right > actionBounds.left)) {
              failures.push({ title: titleText, mode, lineHeight, titleHeight: titleBounds.height,
                titleWidth: titleBounds.width, titleScrollWidth: title.scrollWidth, headerHeight: frameBounds.height,
                expectedHeaderHeight, actionsFit: fits });
            }
          }
        }
        const layout = { viewportWidth: window.innerWidth, gridColumns: headerStyle.gridTemplateColumns,
          titleFont: titleStyle.font, failures };
        header.remove();
        return layout;
      })()`);
      if (layout.failures.length > 0 || layout.viewportWidth !== width) {
        throw new Error(`Build header at ${width}px/${theme}: ${JSON.stringify(layout)}`);
      }
    }
  }
  await evaluate(tab, 'document.querySelector("[data-build-stage=verify]").click()');
}

// checkDesignCheckOffStage adds a question while no Architect card is on the
// stage. While Highbay checks the draft, the collapsed row names the
// check's stage, not the waiting Architect, and drops it once the check ends.
async function checkDesignCheckOffStage(tab, origin, captureDir) {
  const summary = 'document.querySelector(".workspace-activity-panel .activity-panel-line")?.textContent';
  // Read the row and capture it while the check is still running.
  const seen = async () => {
    const checking = await until(tab, `document.querySelector("main .architect-work") === null && ${runningDesignCheck(summary)}`, 15000);
    const label = await evaluate(tab, summary);
    if (!checking.timed_out && captureDir) {
      await capturePNG(tab, path.join(captureDir, "answer-receipt", "design-check-off-stage-desktop.png"));
    }
    return { timedOut: checking.timed_out, label };
  };
  const [stepped, checking] = await Promise.all([advanceStep(origin, "answer-receipt/after-answers-applied"), seen()]);
  if (checking.timedOut) {
    throw new Error("answer-receipt: the collapsed Activity row did not name Highbay's design check while the Architect was off the stage: " +
      JSON.stringify(checking.label));
  }
  if (/·\s*Project\b/.test(checking.label)) {
    throw new Error(`answer-receipt: the design check row repeated the project: ${checking.label}`);
  }
  const next = await waitForRenderedVersion(tab, origin, `answer-receipt/${stepped.step_name}`);
  const ended = await until(tab, `!${runningDesignCheck('document.querySelector(".workspace-activity-panel")?.innerText')}`, 5000);
  if (ended.timed_out) throw new Error("answer-receipt: the design check stayed in Activity after it ended");
  if (captureDir) await capturePNG(tab, path.join(captureDir, "answer-receipt", "design-check-ended-desktop.png"));
  return next;
}

// checkDesignCheckOnBrief starts design from the saved request. The Architect
// opens the request and keeps its card on the stage while Highbay checks its
// first draft, and Activity shows that check in view: the collapsed row names
// it, or the open panel shows its card where the reader can see it.
async function checkDesignCheckOnBrief(tab, origin, captureDir) {
  const panel = 'document.querySelector("#highbay-agents[data-state=open], .workspace-activity-panel")?.innerText ?? null';
  const seen = async () => {
    const shown = await until(tab, `(() => {
      if (document.querySelector("main .architect-work") === null) return false;
      if (${runningDesignCheck('document.querySelector(".workspace-activity-panel .activity-panel-line")?.textContent')}) return true;
      const card = document.querySelector("#highbay-agents[data-state=open][data-tab=activity] [data-activity-role=design_check]");
      const state = card?.querySelector(".activity-panel-state")?.textContent.trim();
      if (!${JSON.stringify(DESIGN_CHECK_STAGES)}.includes(state)) return false;
      const title = card.querySelector(".activity-panel-role-title").getBoundingClientRect();
      return card.contains(document.elementFromPoint(title.x + title.width / 2, title.y + title.height / 2));
    })()`, 45000);
    const text = await evaluate(tab, panel);
    if (!shown.timed_out && captureDir) {
      await capturePNG(tab, path.join(captureDir, "answer-receipt", "design-check-brief-desktop.png"));
    }
    return { timedOut: shown.timed_out, text };
  };
  const [, checking] = await Promise.all([advanceStep(origin, "answer-receipt/skeptic-starting", 45000), seen()]);
  if (checking.timedOut) {
    throw new Error("answer-receipt: Activity did not show Highbay's first design check in view while the Architect's card was on the saved request: " +
      JSON.stringify(checking.text));
  }
}

// checkQuestionFlowList opens a flow from the proposal's flow list while a
// question about that flow is open, then returns with All flows. The list
// shows only what the person picked: the question's flow stays beside the
// question and is not repeated, and the question stays open throughout. Each
// press keeps the reader with it: the flow's heading, then the flow's title.
// The person then returns to the top of the proposal for the next checks.
async function checkQuestionFlowList(tab) {
  const flowTitle = "Check a reservation after the pickup deadline";
  const section = `Array.from(document.querySelectorAll("main .proposal-section"))
    .find((node) => node.querySelector('ul[aria-label="Flows"]') !== null ||
      Array.from(node.querySelectorAll(".section-heading button")).some((button) => button.textContent.trim() === "All flows"))`;
  const shows = (heading, listed) => `(() => {
    const flows = ${section};
    return document.querySelector(".ui-question-card") !== null &&
      document.querySelector('aside.stage-rail[aria-label="This is about"]')?.innerText.includes(${JSON.stringify(flowTitle)}) === true &&
      flows?.querySelector(".section-heading h2")?.textContent.trim() === ${JSON.stringify(heading)} &&
      (flows.querySelector('ul[aria-label="Flows"]') !== null) === ${listed};
  })()`;
  const heading = `(${section})?.querySelector(".section-heading h2")?.textContent.trim() ?? null`;
  if ((await until(tab, shows("Flows", true))).timed_out) {
    throw new Error("answer-receipt: with a question about a flow open, the proposal must list every flow instead of repeating the flow beside the question: " +
      JSON.stringify(await evaluate(tab, heading)));
  }
  const title = `(${section}).querySelector('button[aria-label=${JSON.stringify(flowTitle)}]')`;
  const focusedOnScreen = (element) => `(() => {
    const target = ${element};
    const box = target?.getBoundingClientRect();
    return target === document.activeElement && box.top >= 0 && box.bottom <= innerHeight;
  })()`;
  await evaluate(tab, `(${title}).click()`);
  if ((await until(tab, shows(flowTitle, false))).timed_out) {
    throw new Error("answer-receipt: choosing a flow from the list did not open it while answering: " + JSON.stringify(await evaluate(tab, heading)));
  }
  if ((await until(tab, focusedOnScreen(`(${section}).querySelector(".section-heading h2")`))).timed_out) {
    throw new Error("answer-receipt: the opened flow's heading did not take focus on screen");
  }
  await evaluate(tab, `Array.from((${section}).querySelectorAll(".section-heading button")).find((button) => button.textContent.trim() === "All flows").click()`);
  if ((await until(tab, shows("Flows", true))).timed_out) {
    throw new Error("answer-receipt: All flows did not return to the flow list while answering: " + JSON.stringify(await evaluate(tab, heading)));
  }
  if ((await until(tab, focusedOnScreen(title))).timed_out) {
    throw new Error("answer-receipt: All flows did not return focus to the flow's title on screen");
  }
  // The person scrolls back up with the mouse wheel over the flow list.
  const studioHeadInView = `(document.querySelector("main .design-studio-head")?.getBoundingClientRect().top ?? -1) >= 0`;
  for (let turn = 0; turn < 10 && !(await evaluate(tab, studioHeadInView)); turn++) {
    const point = await evaluate(tab, `(() => {
      const box = (${section}).getBoundingClientRect();
      return { x: Math.round(box.left + box.width / 2), y: Math.round(Math.min(Math.max(box.top, 0) + 40, innerHeight - 40)) };
    })()`);
    await tab.dt.send("Input.dispatchMouseEvent", { type: "mouseWheel", x: point.x, y: point.y, deltaX: 0, deltaY: -600 }, tab.sessionId);
    await until(tab, studioHeadInView, 500);
  }
  if (!(await evaluate(tab, studioHeadInView))) {
    throw new Error("answer-receipt: scrolling up with the mouse wheel did not return to the top of the proposal");
  }
}

// holdProposalOverviews delays two real workspace responses after the browser
// reads the running evaluation. The next proposal publication can then happen
// between the first workspace read and the Change Card read that follows it.
async function holdProposalOverviews(tab, changeID) {
  await evaluate(tab, `(() => {
    const fetchPage = window.fetch;
    const revisions = [];
    const release = [];
    let observedEvaluation = false;
    window.__proposalOverviewHold = {
      revisions,
      arm: () => { observedEvaluation = true; },
      release: index => release[index](),
      finish: () => {
        window.fetch = fetchPage;
        release.forEach(resume => resume());
      },
    };
    window.fetch = async (...args) => {
      const response = await fetchPage(...args);
      if (!response.ok) return response;
      const path = new URL(response.url).pathname;
      if (path === "/workspace/overview" && observedEvaluation && revisions.length < 2) {
        const overview = await response.clone().json();
        revisions.push(overview.designing.find(item => item.change_id === ${JSON.stringify(changeID)})?.request_revision);
        await new Promise(resolve => release.push(resolve));
      }
      return response;
    };
  })()`);
}

// observeWorkspaceMotion measures real Web Animations before their first frame.
async function observeWorkspaceMotion(tab) {
  await evaluate(tab, `(() => {
    const animate = Element.prototype.animate;
    const effects = {};
    const sampleReveal = (arrival, slides, duration, kept) => {
      const group = arrival.closest(".build-waiting");
      const reveal = arrival.getAnimations().find(effect => effect.id === "reveal-after-move") ??
        group?.getAnimations().find(effect => effect.id === "reveal-after-move");
      const revealTiming = reveal?.effect.getTiming();
      const fade = revealTiming?.duration ?? 0;
      const slideTimes = slides.map(slide => slide.currentTime);
      const revealTime = reveal?.currentTime;
      slides.forEach(slide => slide.pause());
      reveal?.pause();
      const overlaps = (a, b) => a.top < b.bottom && a.bottom > b.top;
      const sample = (time) => {
        slides.forEach(slide => { slide.currentTime = time; });
        if (reveal !== undefined) reveal.currentTime = time;
        const style = getComputedStyle(arrival);
        const opacity = Number(style.opacity) * (group === null ? 1 : Number(getComputedStyle(group).opacity));
        const entering = arrival.getBoundingClientRect();
        const membership = slides.find(slide => slide.effect.target.matches(".build-agreement-card"));
        const heading = kept?.closest(".build-waiting").querySelector("h2");
        return {
          opacity,
          visibility: style.visibility,
          coversVisibleArrival: opacity > 0 && style.visibility === "visible" &&
            slides.some(slide => overlaps(slide.effect.target.getBoundingClientRect(), entering)),
            keptVisible: kept === undefined ||
              (getComputedStyle(kept).visibility === "visible" && getComputedStyle(kept).opacity === "1" &&
              getComputedStyle(heading).visibility === "visible" && getComputedStyle(heading).opacity === "1" &&
              getComputedStyle(kept.closest(".build-waiting")).opacity === "1" &&
              !overlaps(membership.effect.target.getBoundingClientRect(), kept.getBoundingClientRect())),
        };
      };
      try {
        const samples = [0, duration / 2, duration - 1, duration + fade / 2, duration + fade].map(sample);
        return {
          delay: revealTiming?.delay,
          fade,
          initial: samples[0],
          midpoint: samples[1],
          entering: samples[3],
          settled: samples[4],
          overlap: samples.some(point => point.coversVisibleArrival),
        };
      } finally {
        slides.forEach((slide, index) => {
          slide.currentTime = slideTimes[index];
          slide.play();
        });
        if (reveal !== undefined) {
          reveal.currentTime = revealTime;
          reveal.play();
        }
      }
    };
    Element.prototype.animate = function (frames, options) {
      const animation = animate.call(this, frames, options);
      const id = options?.id;
      const name = id === "live-item-position"
        ? this.matches("[data-activity-role]") ? "activity-row-position"
          : this.matches(".build-agreement-card") ? "build-membership-position" : ""
        : id ?? (this.matches("main[data-view=build]") ? "stage" : "");
      if (name === "reveal-after-move") {
        effects[name] = { duration: animation.effect.getTiming().duration };
        return animation;
      }
      if (!["stage", "activity-row-position", "build-membership-position"].includes(name)) return animation;
      const duration = animation.effect.getTiming().duration;
      const value = () => {
        const style = getComputedStyle(this);
        if (name === "stage") return Number(style.opacity);
        return style.transform === "none" ? 0 : new DOMMatrixReadOnly(style.transform).m42;
      };
      animation.pause();
      animation.currentTime = 0;
      const from = value();
      animation.currentTime = duration / 2;
      const middle = value();
      animation.currentTime = duration;
      const to = value();
      animation.currentTime = 0;
      animation.play();
      effects[name] = { duration, from, middle, to };
      if (name === "build-membership-position") {
        queueMicrotask(() => {
          const group = this.parentElement.querySelector(".build-waiting");
          if (group === null) return;
          if (window.__buildProposalReveal === undefined) {
            const card = group.querySelector(".build-proposal-card");
            const heading = group.querySelector("h2");
            if (card !== null && heading !== null) {
              window.__buildProposalReveal = {
                card: sampleReveal(card, [animation], duration),
                heading: sampleReveal(heading, [animation], duration),
              };
            }
          }
          const kept = window.__keptProposalBeforeArrival;
          if (kept === undefined || !group.contains(kept) || window.__additionalProposalReveal !== undefined) return;
          const arrival = Array.from(group.querySelectorAll(".build-proposal-card"))
            .find(card => card.querySelector("p")?.textContent === "Show which titles are available at the current branch");
          if (arrival !== undefined) {
            const keptSlide = kept.getAnimations().find(effect => effect.id === "live-item-position");
            const slides = keptSlide === undefined ? [animation] : [animation, keptSlide];
            window.__additionalProposalReveal = sampleReveal(arrival, slides, duration, kept);
          }
        });
      }
      return animation;
    };
    window.__workspaceMotion = effects;
  })()`);
}

// assertRevealAfterSlide checks the real opacity, focus visibility, and
// overlap during a held arrival, while entering, and after it settles.
function assertRevealAfterSlide(reveal, duration, surface) {
  if (reveal?.midpoint.opacity !== 0 || reveal.midpoint.visibility !== "hidden" || reveal.overlap ||
    !reveal.initial.keptVisible || !reveal.midpoint.keptVisible ||
    reveal.delay !== duration || reveal.fade !== 150 ||
    !(reveal.entering.opacity > 0 && reveal.entering.opacity < 1) || reveal.settled.opacity !== 1) {
    throw new Error(`build-turn-pause: ${surface} must appear after its previous occupant moves: ${JSON.stringify(reveal)}`);
  }
}

// selectBuildStage opens a different row while keeping the live build in view.
async function selectBuildStage(tab) {
  const changed = await evaluate(tab, `(() => {
    const row = document.querySelector('.build-list [role=tab][aria-selected=false]');
    row?.click();
    return row?.id;
  })()`);
  if (changed === undefined) throw new Error("build-turn-pause: a different stage was unavailable");
  const selected = await until(tab, `document.getElementById(${JSON.stringify(changed)})?.getAttribute("aria-selected") === "true"`);
  if (selected.timed_out) throw new Error("build-turn-pause: the stage tab did not open");
}

// openActivityReader watches background Build work from the Work page.
async function openActivityReader(tab, dt, origin, viewport, theme, motion) {
  const reader = await openTab(dt);
  try {
    await dt.send("Target.activateTarget", { targetId: reader.targetId });
    await setViewportAndTheme(reader, viewport, theme, motion);
    await navigate(reader, origin + "/views");
    await waitForRenderedVersion(reader, origin, "background work on the Work page");
    await observeWorkspaceMotion(reader);
    await setQuestionActivity(reader, true);
    await waitForPaint(reader);
    return reader;
  } catch (error) {
    await closeTab(reader);
    throw error;
  } finally {
    await dt.send("Target.activateTarget", { targetId: tab.targetId });
  }
}

// testerActivityOffset measures the surviving Activity row before and after a Builder finishes.
const testerActivityOffset = `Array.from(document.querySelectorAll(".activity-panel-details:not([hidden]) [data-activity-role]"))
  .find(row => row.querySelector(".activity-panel-role-title")?.textContent.startsWith("Tester"))?.offsetTop`;

// focusedActivityPosition measures the exact action the reader was on.
const focusedActivityPosition = `(() => {
  const list = document.querySelector(".activity-panel-details:not([hidden])");
  const rows = Array.from(list.querySelectorAll("[data-activity-role]"));
  const action = window.__focusedActivityAction;
  const { x, y, right, bottom } = action.getBoundingClientRect();
  const bounds = list.getBoundingClientRect();
  return {
    focused: document.activeElement === action,
    index: rows.indexOf(action.closest("[data-activity-role]")),
    subject: Array.from(new Set(rows.map(row => row.dataset.activitySubject)))
      .indexOf(action.closest("[data-activity-subject]").dataset.activitySubject),
    visible: x >= bounds.left - 1 && right <= bounds.right + 1 && y >= bounds.top - 1 && bottom <= bounds.bottom + 1,
    cueHeight: document.querySelector("[data-activity-above]")?.parentElement.offsetHeight ?? 0,
    scroll: list.scrollTop,
    x,
    y,
  };
})()`;

// focusActivityAction puts a reader at the named action in the open panel.
async function focusActivityAction(tab, title, label, reveal = false) {
  const settled = await until(tab, `(() => {
    const list = document.querySelector(".activity-panel-details:not([hidden])");
    return list !== null && [list, list.closest("#highbay-agents")]
      .every(element => element.getAnimations().length === 0);
  })()`);
  if (settled.timed_out) throw new Error(`Activity did not settle before focusing the ${title}`);
  const focused = await evaluate(tab, `(() => {
    const rows = document.querySelectorAll(".activity-panel-details:not([hidden]) [data-activity-role]");
    const row = Array.from(rows).find(item => item.querySelector("strong").innerText === ${JSON.stringify(title)});
    const action = Array.from(row?.querySelectorAll("button") ?? [])
      .find(item => item.textContent.trim() === ${JSON.stringify(label)});
    if (${reveal}) action?.scrollIntoView({ block: "nearest" });
    action?.focus({ preventScroll: true });
    window.__focusedActivityAction = action;
    return action !== undefined && document.activeElement === action;
  })()`);
  if (!focused) throw new Error(`could not focus ${label} for ${title}`);
  if (reveal) await waitForPaint(tab);
  return evaluate(tab, focusedActivityPosition);
}

// checkLiveBuildUpdate keeps a reader in each viewport while the same proposal arrives.
async function checkLiveBuildUpdate(tab, reducedTab, dt, origin, viewports, captureDir) {
  const phone = viewports.find(viewport => viewport.mobile) ?? viewports[0];
  const activate = reader => dt.send("Target.activateTarget", { targetId: reader.targetId });
  const snapshot = reader => evaluate(reader, `(() => {
    const main = document.querySelector("main");
    const detail = document.querySelector(".build-detail").getBoundingClientRect();
    return { page: scrollY, stage: main.scrollTop, focus: document.activeElement?.id,
      detail: [detail.x, detail.y, detail.width, detail.height] };
  })()`);
  try {
    const readers = [tab, reducedTab];
    const before = [];
    for (const reader of readers) {
      await activate(reader);
      await selectBuildStage(reader);
      await evaluate(reader, `(async () => {
        await document.fonts.ready;
        window.scrollTo(0, 120);
        document.querySelector(".build-list [aria-selected=true]").focus({preventScroll: true});
      })()`);
      await waitForPaint(reader);
      before.push(await snapshot(reader));
    }
    const milestone = "build-turn-pause/first-update-ready";
    await activate(tab);
    await advanceStep(origin, milestone);
    let state;
    for (let i = 0; i < readers.length; i++) {
      await activate(readers[i]);
      state = await waitForRenderedVersion(readers[i], origin, milestone);
      const after = await snapshot(readers[i]);
      if (JSON.stringify(after) !== JSON.stringify(before[i])) {
        throw new Error(`proposal arrival moved Build focus, scroll, or detail at ${[viewports[0], phone][i].name}: ${JSON.stringify({before: before[i], after})}`);
      }
    }
    // Read each tab's recorded motion while it is the visible tab.
    await activate(tab);
    const effects = await evaluate(tab, "window.__workspaceMotion");
    const expected = { stage: 150, "build-membership-position": 200 };
    const incorrect = Object.entries(expected).filter(([name, duration]) => {
      const effect = effects[name];
      return effect?.duration !== duration || !(effect.middle > Math.min(effect.from, effect.to) &&
        effect.middle < Math.max(effect.from, effect.to));
    });
    if (incorrect.length > 0) {
      throw new Error(`build-turn-pause: expected animation durations and intermediate positions ${JSON.stringify(expected)}, got ${JSON.stringify(effects)}`);
    }
    const reveal = await evaluate(tab, "window.__buildProposalReveal");
    assertRevealAfterSlide(reveal?.card, expected["build-membership-position"], "the first proposal card");
    assertRevealAfterSlide(reveal?.heading, expected["build-membership-position"], "the first proposal heading");
    await activate(reducedTab);
    const reduced = await evaluate(reducedTab, `(() => {
      const style = getComputedStyle(document.querySelector("main"));
      const items = document.querySelectorAll(".build-waiting h2, .build-waiting .build-proposal-card");
      return {
        effects: window.__workspaceMotion,
        tokens: ["--dur-short", "--dur-medium"].map(token => style.getPropertyValue(token)),
        visible: items.length === 2 && Array.from(items).every(item => {
          const appearance = getComputedStyle(item);
          return appearance.opacity === "1" && appearance.visibility === "visible";
        }),
      };
    })()`);
    if (Object.keys(reduced.effects).length !== 0 || reduced.tokens.some((token) => !/^0(?:ms|s)$/.test(token.trim())) ||
        !reduced.visible) {
      throw new Error(`build-turn-pause: reduced motion must show the proposal immediately without effects: ${JSON.stringify(reduced)}`);
    }
    if (captureDir !== "") {
      fs.writeFileSync(path.join(captureDir, "build-turn-pause", "motion-timings.json"),
        JSON.stringify({ effects, reveal, reduced }, null, 2));
    }
    return state;
  } finally {
    await closeTab(reducedTab);
    await activate(tab);
  }
}

// exerciseBuildUpdate opens an exact replacement and verifies its focused
// outcome without changing the build's accepted design.
async function exerciseBuildUpdate(tab, agree, viewports, themes, captureDir, origin) {
  const phone = viewports.find((viewport) => viewport.mobile) ?? viewports[0];
  await setViewportAndTheme(tab, phone, themes[0]);
  const activityWasExpanded = await evaluate(tab, `(() => {
    const toggle = document.querySelector("#highbay-agents[data-tab=activity] #highbay-dock-close");
    toggle?.click();
    return toggle !== null;
  })()`);
  const membership = 'section[aria-label="In this build"]';
  const accepted = await evaluate(tab, `document.querySelector(${JSON.stringify(membership)})?.innerText`);
  const click = async (selector, label, keyboard = false) => {
    const clicked = await until(tab, `(() => {
      const action = Array.from(document.querySelectorAll(${JSON.stringify(selector)}))
        .find(element => element.innerText.trim() === ${JSON.stringify(label)} && !element.disabled);
      action?.${keyboard ? "focus" : "click"}();
      return action !== undefined;
    })()`);
    if (clicked.timed_out) throw new Error(`build update: could not activate ${label}`);
    if (keyboard) {
      const enter = { key: "Enter", code: "Enter", windowsVirtualKeyCode: 13 };
      await tab.dt.send("Input.dispatchKeyEvent", { ...enter, type: "keyDown", text: "\r", unmodifiedText: "\r" }, tab.sessionId);
      await tab.dt.send("Input.dispatchKeyEvent", { ...enter, type: "keyUp" }, tab.sessionId);
    }
  };
  const checkArrival = async (kind, label) => {
    const arrived = await until(tab, `(() => {
      const card = document.activeElement;
      const expected = ${kind === "agreed"
        ? `card.matches("li") && card.closest('section[aria-label="Waiting requests"]') !== null &&
           getComputedStyle(card).outlineStyle === "solid" && parseFloat(getComputedStyle(card).outlineWidth) >= 2`
        : `card.querySelector("h3")?.innerText === ${JSON.stringify(label)}`};
      return card?.dataset.proposalArrival?.startsWith(${JSON.stringify(kind + ":")}) &&
        expected &&
        document.querySelector(${JSON.stringify(membership)})?.innerText === ${JSON.stringify(accepted)};
    })()`);
    if (arrived.timed_out) {
      if (captureDir !== "") {
        await capturePNG(tab, path.join(captureDir, "build-turn-pause", `proposal-${kind}-phone-unfocused.png`));
      }
      throw new Error(`build update: ${label} did not receive focus alongside the accepted build`);
    }
    const visible = await until(tab, `(() => {
      const card = document.activeElement;
      const bounds = card.getBoundingClientRect();
      const shelf = document.querySelector(".workspace-activity-panel")?.getBoundingClientRect().top ?? innerHeight;
      return bounds.top >= 0 && bounds.bottom <= shelf + 1 &&
        card.getAnimations().every(animation => animation.playState !== "running");
    })()`);
    if (visible.timed_out) {
      const geometry = await evaluate(tab, `(() => {
        const card = document.activeElement.getBoundingClientRect();
        const shelf = document.querySelector(".workspace-activity-panel")?.getBoundingClientRect();
        return { card: [card.top, card.bottom], shelf: shelf?.top, height: innerHeight, scroll: scrollY };
      })()`);
      if (captureDir !== "") {
        await capturePNG(tab, path.join(captureDir, "build-turn-pause", `proposal-${kind}-phone-covered.png`));
      }
      throw new Error(`build update: the focused ${label} is covered by the phone shelf: ${JSON.stringify(geometry)}`);
    }
    const link = kind === "agreed" ? await evaluate(tab, `(() => {
      const anchor = document.activeElement.querySelector("a");
      return anchor === null ? null : { href: anchor.href, title: anchor.textContent.trim() };
    })()`) : null;
    if (captureDir !== "") {
      await capturePNG(tab, path.join(captureDir, "build-turn-pause", `proposal-${kind}-phone-arrival.png`));
      await measureAndCaptureViewports(tab, captureDir, "build-turn-pause", `proposal-${kind}`, viewports, themes);
    }
    return link;
  };
  await click(".build-proposal-card a", "Read the update");
  if (!agree) {
    const ready = await until(tab, 'Boolean(document.querySelector(".walk-ready-main") && document.querySelector(".proposal-agreement"))');
    if (ready.timed_out) throw new Error("build update: the proposal preview or its agreement actions did not open");
    const compact = viewports.filter(({ name }) => name === "laptop" || name === "phone");
    const [preview, actions] = await elementAnchors(tab, compact, themes, ".walk-ready-main", ".proposal-agreement");
    actions.forEach((row, index) => {
      if (Math.abs(row.left - preview[index].left) > 1) {
        throw new Error(`build update: agreement actions start at ${row.left} and preview content at ${preview[index].left} on ${row.viewport}/${row.theme}`);
      }
    });
    await setViewportAndTheme(tab, phone, themes[0]);
  }
  let observed;
  if (agree) {
    const confirmation = tab.dt.waitForEvent(event => event.sessionId === tab.sessionId &&
      event.method === "Network.responseReceived" && event.params.response.status === 200 &&
      new URL(event.params.response.url).pathname === "/changes/confirm", "saving the waiting agreement");
    const [saved] = await Promise.all([confirmation, click("main button", "Agree for after this build", true)]);
    const link = await checkArrival("agreed", "waiting request");
    const { body } = await tab.dt.send("Network.getResponseBody", { requestId: saved.params.requestId }, tab.sessionId);
    const agreement = JSON.parse(body);
    const address = link === null ? null : new URL(link.href).searchParams;
    if (address === null || address.get("change") !== agreement.change_id || address.get("revision") !== agreement.request_revision ||
        address.get("version") !== "saved" || link.title !== agreement.summary) {
      throw new Error("build update: the focused waiting request did not open the exact saved agreement");
    }
  } else {
    await click("main button", "Not now");
    await checkArrival("deferred", "Kept for later");
    await evaluate(tab, 'window.__keptProposalBeforeArrival = document.activeElement, true');
    const milestone = "another-proposal-ready";
    await advanceStep(origin, milestone);
    observed = await waitForRenderedVersion(tab, origin, milestone);
    const arrival = await evaluate(tab, "window.__additionalProposalReveal");
    assertRevealAfterSlide(arrival, 200, "another proposal beside the kept one");
    if (captureDir !== "") {
      fs.writeFileSync(path.join(captureDir, "build-turn-pause", "additional-proposal-motion.json"),
        JSON.stringify(arrival, null, 2));
    }
    await evaluate(tab, "delete window.__keptProposalBeforeArrival");
    await click('[data-proposal-arrival^="deferred:"] a', "Read the update");
    await click("main button", "Discard update");
    await click("dialog[open] button", "Discard update");
    await checkArrival("discarded", "Discarded");
  }
  if (activityWasExpanded) {
    await setViewportAndTheme(tab, phone, themes[0]);
    await evaluate(tab, 'document.querySelector(".activity-panel-header > button[aria-expanded=false]")?.click()');
  }
  await setViewportAndTheme(tab, viewports[0], themes[0]);
  return observed;
}

// checkAddToBuildRail clicks Add to this build now through the real button
// while an in-page sampler records the rail through the target switch and
// the renders the new build streams, then samples the settled sidebar:
// no stage button or card may cover its neighbour, and no card may keep a
// large live-layout displacement, once the transition should have settled.
// A brief slide may cross a neighbour; a displacement that persists across
// samples is the defect.
async function checkAddToBuildRail(tab, viewports, themes, captureDir) {
  const membership = 'section[aria-label="In this build"]';
  const railGeometry = `(() => {
    const rail = document.querySelector(".build-sidebar");
    if (rail === null) return { covered: [], items: [] };
    const items = Array.from(rail.querySelectorAll(".build-list > li, .build-waiting > h2, .build-proposal-card, .build-agreement-card"))
      .map(element => ({
        name: element.querySelector("strong, h2, h3")?.textContent?.trim() ?? element.className,
        rect: element.getBoundingClientRect().toJSON(),
        transform: getComputedStyle(element).transform,
        animations: element.getAnimations().map(animation => ({
          id: animation.id, playState: animation.playState, currentTime: animation.currentTime,
        })),
      }));
    const covered = [];
    for (let i = 0; i < items.length; i++) {
      for (let j = i + 1; j < items.length; j++) {
        const a = items[i].rect, b = items[j].rect;
        if (a.top < b.bottom - 1 && b.top < a.bottom - 1) covered.push([items[i].name, items[j].name]);
      }
    }
    return { covered, items };
  })()`;
  await setViewportAndTheme(tab, viewports[0], themes[0]);
  const translateY = (transform) => {
    const matrix = /matrix\(([^)]+)\)/.exec(transform);
    if (matrix !== null) return Number(matrix[1].split(",").pop());
    const slide = /translateY\((-?[\d.]+)px\)/.exec(transform);
    return slide === null ? 0 : Number(slide[1]);
  };
  const agreedTitle = await evaluate(tab, `document.querySelector('[data-proposal-arrival^="agreed:"] a')?.textContent?.trim() ?? ""`);
  if (captureDir !== "") {
    await capturePNG(tab, path.join(captureDir, "build-turn-pause", "proposal-agreed-before-add.png"));
  }
  // Sample the rail from inside the page from the add click onwards, so
  // the samples span the target switch and the renders the new build
  // streams while it prepares, the way an active build does for a reader.
  await evaluate(tab, `(() => {
    window.__b74Samples = [];
    window.__b74Sampler = setInterval(() => {
      const list = document.querySelector(".build-list");
      const scope = document.querySelector(".build-agreement-card");
      if (list === null || scope === null) return;
      const listRect = list.getBoundingClientRect();
      const scopeRect = scope.getBoundingClientRect();
      const matrix = /matrix\\(([^)]+)\\)/.exec(getComputedStyle(scope).transform);
      window.__b74Samples.push({
        t: Date.now(),
        scopeTop: Math.round(scopeRect.top),
        scopeBottom: Math.round(scopeRect.bottom),
        listBottom: Math.round(listRect.bottom),
        ty: matrix === null ? 0 : Math.round(Number(matrix[1].split(",").pop())),
        scopeOverlapList: scopeRect.top < listRect.bottom - 1 && scopeRect.bottom > listRect.top + 1,
      });
      if (window.__b74Samples.length > 1200) window.__b74Samples.splice(0, 200);
    }, 50);
    Array.from(document.querySelectorAll("main button"))
      .find(button => button.innerText.trim() === "Add to this build now" && !button.disabled)?.click();
    return true;
  })()`);
  const moved = await until(tab, `(() => {
    const scope = document.querySelector(${JSON.stringify(membership)});
    return scope !== null && !document.querySelector('[data-proposal-arrival^="agreed:"]') &&
      scope.innerText.includes(${JSON.stringify(agreedTitle)});
  })()`);
  if (moved.timed_out) {
    const stuck = await evaluate(tab, `(() => ({
      agreed: document.querySelector('[data-proposal-arrival^="agreed:"]')?.innerText ?? null,
      scope: document.querySelector(${JSON.stringify(membership)})?.innerText ?? null,
    }))()`);
    throw new Error(`add-to-build: the agreed change did not join this build: ${JSON.stringify(stuck)}`);
  }
  await waitForFiniteAnimations(tab, "document.querySelector('.build-sidebar').getAnimations({ subtree: true })", "add-to-build");
  const samplerCount = await evaluate(tab, `(() => {
    clearInterval(window.__b74Sampler);
    return window.__b74Samples?.length ?? 0;
  })()`);
  if (samplerCount === 0) {
    throw new Error("add-to-build: the in-page rail sampler never ran");
  }
  const samplerSamples = await evaluate(tab, "window.__b74Samples");
  const baseT = samplerSamples[0].t;
  const sampler = samplerSamples.map(sample => ({ ...sample, at: sample.t - baseT }));
  if (captureDir !== "") {
    fs.writeFileSync(path.join(captureDir, "build-turn-pause", "add-to-build-sampler.json"),
      JSON.stringify(sampler, null, 2));
  }
  const settledStart = Date.now();
  const samples = [];
  for (let i = 0; i < 10; i++) {
    samples.push({ at: Date.now() - settledStart, geometry: await evaluate(tab, railGeometry) });
    if (i < 9) await sleep(250);
  }
  if (captureDir !== "") {
    fs.writeFileSync(path.join(captureDir, "build-turn-pause", "add-to-build-rail-samples.json"),
      JSON.stringify(samples, null, 2));
    await capturePNG(tab, path.join(captureDir, "build-turn-pause", "proposal-agreed-added.png"));
    await measureAndCaptureViewports(tab, captureDir, "build-turn-pause", "proposal-agreed-added", viewports, themes);
  }
  const persistentCover = samples.some((sample, index) =>
    sample.geometry.covered.length > 0 && samples.slice(index).some((later, offset) =>
      later.geometry.covered.length > 0 && later.at - sample.at >= 750));
  const sustainedTransform = samples.flatMap((sample, index) => {
    if (index + 2 >= samples.length) return [];
    return sample.geometry.items
      .filter(item => Math.abs(translateY(item.transform)) > 24)
      .filter(item => samples.slice(index, index + 3).every(later =>
        Math.abs(translateY(later.geometry.items.find(candidate => candidate.name === item.name)?.transform ?? "none")) > 24))
      .map(item => ({ at: sample.at, name: item.name, ty: translateY(item.transform) }));
  });
  const spanOf = (predicate) => {
    let first = null;
    let last = null;
    for (const sample of sampler) {
      if (!predicate(sample)) continue;
      first ??= sample.at;
      last = sample.at;
    }
    return first === null ? 0 : last - first;
  };
  const overlapSpanMs = spanOf(sample => sample.scopeOverlapList);
  const overshootSpanMs = spanOf(sample => Math.abs(sample.ty) > 200);
  // A same-build slide is bounded by the height of the arriving or leaving
  // neighbour (a proposal card, well under 250px). Any larger displacement
  // in the switch window can only come from the previous build positions.
  const overshoot = sampler.filter(sample => Math.abs(sample.ty) > 250);
  const maxTy = sampler.reduce((max, sample) => Math.max(max, Math.abs(sample.ty)), 0);
  const displaced = sampler.filter(sample => sample.scopeOverlapList || Math.abs(sample.ty) > 200);
  if (persistentCover || sustainedTransform.length > 0 || overlapSpanMs >= 750 || overshootSpanMs >= 750 || overshoot.length > 0) {
    throw new Error(`add-to-build: sidebar items cover each other or keep a transform after the transition: ${JSON.stringify({ persistentCover, sustainedTransform, overlapSpanMs, overshootSpanMs, overshootCount: overshoot.length, maxTy, displaced: displaced.slice(0, 5), samples: samples.map(s => ({ at: s.at, covered: s.geometry.covered })) })}`);
  }
}

// Open or collapse Activity through the Agents box and the panel's controls.
// With inlineAllowed, a closed panel stays closed while the stage shows the
// agent's work itself: the Architect's card, or the Build.
async function setQuestionActivity(tab, expanded, inlineAllowed = false) {
  const ready = await until(tab, `(() => {
    const panel = document.querySelector("#highbay-agents[data-state=open]");
    const open = panel?.dataset.tab === "activity";
    if (open === ${expanded} && (open || panel === null)) return true;
    if (panel) {
      if (!${expanded}) panel.querySelector("#highbay-dock-close")?.click();
      else Array.from(panel.querySelectorAll("[role=tab]"))
        .find(button => button.textContent.trim().startsWith("Activity"))
        ?.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
      return false;
    }
    if (${inlineAllowed} && document.querySelector(".architect-work, main[data-view=build]")) return true;
    document.getElementById("highbay-agents-toggle")?.click();
    return false;
  })()`);
  if (ready.timed_out) throw new Error("answer-receipt: the Activity disclosure did not change");
}

// Open the Activity disclosure with trusted pointer input so focus styling
// reflects the way a person clicked the panel.
async function openActivityWithPointer(tab) {
  const point = await until(tab, `(() => {
    const button = document.getElementById("highbay-agents-toggle");
    if (!button) return null;
    const bounds = button.getBoundingClientRect();
    const x = bounds.left + bounds.width / 2;
    const y = bounds.top + bounds.height / 2;
    return button.contains(document.elementFromPoint(x, y)) ? { x, y } : null;
  })()`);
  if (point.timed_out) throw new Error("Activity did not offer a clickable disclosure");
  for (const type of ["mousePressed", "mouseReleased"]) {
    await tab.dt.send("Input.dispatchMouseEvent", { ...point.value, type, button: "left", clickCount: 1 }, tab.sessionId);
  }
  if ((await until(tab, `document.querySelector('#highbay-agents[data-state="open"][data-tab="activity"]') !== null`)).timed_out) {
    throw new Error("The pointer did not open Activity");
  }
}

// checkActivityChannelPost opens the Skeptic's post from the selected role
// and returns to the same Activity control and scroll position.
async function checkActivityChannelPost(tab, viewports, themes, captureDir) {
  const review = '.activity-panel-role:has([data-milestone="review_submitted"])';
  const card = `.activity-panel-selected ${review}`;
  const action = `${card} .activity-panel-actions button:last-child`;
  const excerpt = "I reviewed the reservation design and recorded two findings for the Architect.";
  const dock = '#highbay-agents[data-state="open"]';
  const activityTab = `${dock}[data-tab="channel"] [role="tab"][aria-selected="false"]`;
  const viewportAndDock = `const dock = document.querySelector(${JSON.stringify(dock)});
    const viewport = dock.querySelector(".activity-panel-selected .activity-panel-details");`;
  const geometry = `(() => {
    ${viewportAndDock}
    const main = document.querySelector("#highbay-workspace-view > main");
    return { height: dock.offsetHeight, stageBottom: main.getBoundingClientRect().bottom,
      top: viewport.scrollTop, left: viewport.scrollLeft };
  })()`;
  async function click(selector) {
    const point = await evaluate(tab, `(() => {
      const button = document.querySelector(${JSON.stringify(selector)});
      if (button === null) return null;
      const bounds = button.getBoundingClientRect();
      const x = (bounds.left + bounds.right) / 2;
      const y = (bounds.top + bounds.bottom) / 2;
      return button.contains(document.elementFromPoint(x, y)) ? { x, y } : null;
    })()`);
    if (point === null) throw new Error(`answer-receipt: ${selector} was clipped`);
    for (const type of ["mousePressed", "mouseReleased"]) {
      await tab.dt.send("Input.dispatchMouseEvent", { ...point, type, button: "left", clickCount: 1 }, tab.sessionId);
    }
  }

  // Opening the exact post must leave the details and their opener intact.
  async function visitPost() {
    const before = await evaluate(tab, geometry);
    await click(action);
    const post = await until(tab, `(() => {
      const selected = document.activeElement;
      return selected?.matches(".channel-line[data-highlighted]") && selected.textContent.includes(${JSON.stringify(excerpt)});
    })()`);
    if (post.timed_out) throw new Error("answer-receipt: Activity did not focus the displayed channel post");
    await click(activityTab);
    const returned = await until(tab, `document.activeElement === document.querySelector(${JSON.stringify(action)})`);
    if (returned.timed_out) {
      const focus = await evaluate(tab, `(() => {
        const current = document.activeElement;
        return { tag: current?.tagName, role: current?.getAttribute("role"),
          name: current?.getAttribute("role") === "tab" ? current.textContent.trim() : undefined,
          visible: current?.matches(":focus-visible"), tab: document.querySelector("#highbay-agents")?.dataset.tab };
      })()`);
      throw new Error(`answer-receipt: Activity did not restore focus to the post action: ${JSON.stringify(focus)}`);
    }
    const after = await evaluate(tab, geometry);
    if (Math.abs(after.top - before.top) > 1 || Math.abs(after.left - before.left) > 1 ||
        Math.abs(after.height - before.height) > 1 || Math.abs(after.stageBottom - before.stageBottom) > 1) {
      throw new Error(`answer-receipt: visiting the post moved Activity or the stage: ${JSON.stringify({ before, after })}`);
    }
  }

  await setQuestionActivity(tab, true);
  const openReview = `${review} .activity-panel-role-title button`;
  if ((await until(tab, `Boolean(document.querySelector(${JSON.stringify(openReview)}))`)).timed_out) {
    throw new Error("answer-receipt: the completed Skeptic card is missing");
  }
  await evaluate(tab, `document.querySelector(${JSON.stringify(openReview)}).click()`);
  if ((await until(tab, `Boolean(document.querySelector(${JSON.stringify(action)}))`)).timed_out) {
    throw new Error("answer-receipt: the selected Skeptic card did not offer Project channel");
  }
  const widths = captureDir ? viewports : viewports.filter(({ name }) => ["wide", "laptop", "phone"].includes(name));
  for (const viewport of widths) {
    for (const theme of captureDir ? themes : [themes[0]]) {
      await setViewportAndTheme(tab, viewport, theme);
      await evaluate(tab, `(() => {
        ${viewportAndDock}
        const card = viewport.querySelector(${JSON.stringify(card)});
        viewport.scrollTo({ top: card.offsetTop, left: card.offsetLeft, behavior: "instant" });
      })()`);
      await waitForPaint(tab);
      const heading = await evaluate(tab, `(() => {
        const card = document.querySelector(${JSON.stringify(card)});
        const action = document.querySelector(${JSON.stringify(action)});
        return action.textContent.trim() === "Find Skeptic in Project channel" &&
          card.querySelector(".activity-panel-state") === null &&
          !card.textContent.includes(${JSON.stringify(excerpt)});
      })()`);
      if (!heading) throw new Error("answer-receipt: the outcome and channel post are not distinct in Activity");
      // On a phone this state shows no count after the tabs, where Collapse once followed them.
      await checkCollapseEndsAgentsHeader(tab, `answer-receipt/activity-channel-post (${viewport.name})`);
      if (captureDir) {
        await capturePNG(tab, path.join(captureDir, "answer-receipt", `activity-channel-post-${viewport.name}-${theme}.png`));
      }
      await visitPost();
    }
  }
  for (const viewport of [{ width: 320, height: 568, mobile: true }, { width: 390, height: 844, mobile: true }]) {
    for (const theme of captureDir ? themes : [themes[0]]) {
      await setViewportAndTheme(tab, viewport, theme);
      const actionSelector = JSON.stringify(action);
      await evaluate(tab, `(() => {
        const nodes = Array.from(document.querySelectorAll(".workspace-bar a, .workspace-bar button, .workspace-journey a, .ui-dock-tab, .activity-panel-role-title strong, .activity-panel-selected .activity-panel-actions button"));
        const fonts = nodes.map(node => ({ node, prior: node.style.fontSize, size: parseFloat(getComputedStyle(node).fontSize) }));
        window.__restoreActivityText = () => {
          for (const { node, prior } of fonts) node.style.fontSize = prior;
          delete window.__restoreActivityText;
        };
        for (const { node, size } of fonts) node.style.fontSize = size * 2 + "px";
      })()`);
      const label = `answer-receipt/activity-shell-${viewport.width}-200`;
      // reach reads where the action rests in its pane, with the pane's scroll
      // extent and what is under the action's centre, for every failure below.
      const reach = `(() => {
        const action = document.querySelector(${actionSelector});
        const pane = action.closest(".activity-panel-details");
        const frame = pane.getBoundingClientRect();
        const button = action.getBoundingClientRect();
        const hit = document.elementFromPoint((button.left + button.right) / 2, (button.top + button.bottom) / 2);
        return { buttonTop: button.top, buttonBottom: button.bottom, frameTop: frame.top, frameBottom: frame.bottom,
          scrollTop: pane.scrollTop, clientHeight: pane.clientHeight, scrollHeight: pane.scrollHeight,
          panelHeight: document.getElementById("highbay-agents").offsetHeight,
          inside: button.top >= frame.top - 1 && button.bottom <= frame.bottom + 1,
          hit: hit !== null && action.contains(hit), focused: document.activeElement === action };
      })()`;
      try {
        // Measure the settled panel: the doubled text first, then the scroll.
        await waitForFiniteAnimations(tab, "document.getAnimations()", label);
        await evaluate(tab, `document.querySelector(${actionSelector}).scrollIntoView({ block: "nearest", inline: "nearest" })`);
        await waitForPaint(tab);
        await waitForFiniteAnimations(tab, "document.getAnimations()", label);
        const layout = await evaluate(tab, `(() => {
          const action = document.querySelector(${actionSelector});
          const row = action.closest(".activity-panel-actions");
          const pane = row.closest(".activity-panel-details");
          const frame = pane.getBoundingClientRect();
          const rowBounds = row.getBoundingClientRect();
          const button = action.getBoundingClientRect();
          const clipped = [...row.querySelectorAll("button")].flatMap(control => {
            const bounds = control.getBoundingClientRect();
            const range = document.createRange();
            range.selectNodeContents(control);
            const labels = [...range.getClientRects()];
            const fits = bounds.left >= rowBounds.left - 1 && bounds.right <= rowBounds.right + 1 &&
              labels.every(label => label.left >= bounds.left - 1 && label.right <= bounds.right + 1 &&
                label.top >= bounds.top - 1 && label.bottom <= bounds.bottom + 1);
            return fits ? [] : [control.textContent.trim()];
          });
          return { clipped, rowWidth: rowBounds.width, buttonWidth: button.width,
            actionVisible: button.top >= frame.top - 1 && button.bottom <= frame.bottom + 1,
            horizontalOverflow: pane.scrollWidth - pane.clientWidth, scrollLeft: pane.scrollLeft };
        })()`);
        if (captureDir) {
          await capturePNG(tab, path.join(captureDir, "answer-receipt", `activity-shell-${viewport.width}-${theme}-200.png`));
        }
        if (layout.clipped.length > 0 || !layout.actionVisible || layout.horizontalOverflow > 1 || layout.scrollLeft > 1) {
          const geometry = await evaluate(tab, reach);
          throw new Error(`answer-receipt: Activity actions need to fit at ${viewport.width}px and 200% text: ${JSON.stringify({ ...layout, ...geometry })}`);
        }
        // The pointer reaches the action: the click hits its centre.
        await visitPost();
        // The keyboard reaches it from the pane's top: Tab from the control
        // before it focuses it and scrolls it fully into view. Focus then
        // leaves, so the next width's pointer visit starts without a ring.
        await waitForFiniteAnimations(tab, "document.getAnimations()", label);
        const previous = await evaluate(tab, `(() => {
          const action = document.querySelector(${actionSelector});
          action.closest(".activity-panel-details").scrollTop = 0;
          const tabbable = [...document.querySelectorAll('a[href], button:not([disabled]), textarea, input, [tabindex]:not([tabindex="-1"])')]
            .filter(node => node.getClientRects().length > 0);
          const before = tabbable[tabbable.indexOf(action) - 1];
          before?.focus({ preventScroll: true });
          return before?.textContent.trim() ?? null;
        })()`);
        for (const type of ["keyDown", "keyUp"]) {
          await tab.dt.send("Input.dispatchKeyEvent", { type, key: "Tab", code: "Tab", windowsVirtualKeyCode: 9 }, tab.sessionId);
        }
        await waitForPaint(tab);
        await waitForFiniteAnimations(tab, "document.getAnimations()", label);
        const keyboard = await evaluate(tab, reach);
        await evaluate(tab, "document.activeElement?.blur()");
        if (!keyboard.focused || !keyboard.inside || !keyboard.hit) {
          throw new Error(`answer-receipt: Tab from ${JSON.stringify(previous)} did not bring the Activity action fully into view at ${viewport.width}px and 200% text: ${JSON.stringify(keyboard)}`);
        }
      } finally {
        await evaluate(tab, "window.__restoreActivityText()");
      }
    }
  }
  await evaluate(tab, 'document.querySelector(".activity-panel-selected [data-activity-back]").click()');
  await setQuestionActivity(tab, false);
  await setViewportAndTheme(tab, viewports[0], themes[0]);
}

// checkActivityOverflow keeps Activity open in two real readers while the
// Tester joins below the visible Builder, then exercises the scroll cue. It
// returns the published state and the desktop reader's metrics taken just
// before the Tester's next report, after the panel it opened has settled, so
// the transition's stage checks compare the server's update, not the reader's
// own opening of Activity beside the stage. joins carries the same before and
// after readings across the Tester joining, for the loop to record.
async function checkActivityOverflow(tab, dt, origin, scenario, state, viewports, themes, captureDir) {
  const phone = viewports.find(viewport => viewport.mobile);
  if (phone === undefined) throw new Error("Activity overflow requires a phone viewport");
  const activate = reader => dt.send("Target.activateTarget", { targetId: reader.targetId });
  const measure = `(() => {
    const panel = document.querySelector("#highbay-agents[data-tab=activity]");
    const list = panel.querySelector(".activity-panel-details");
    const bounds = list.getBoundingClientRect();
    const builder = list.querySelector(".activity-panel-role-title").getBoundingClientRect();
    const title = Array.from(list.querySelectorAll(".activity-panel-role-title strong"))
      .find(node => node.textContent === "Tester");
    const tester = title?.getBoundingClientRect();
    const cue = Array.from(panel.querySelectorAll("button"))
      .find(button => button.textContent.trim() === "Tester below");
    const cueBounds = cue?.getBoundingClientRect();
    const unreachable = Array.from(list.querySelectorAll(".activity-panel-actions button")).flatMap(button => {
      const rect = button.getBoundingClientRect();
      const x = (rect.left + rect.right) / 2;
      const y = (rect.top + rect.bottom) / 2;
      return y >= bounds.top && y < bounds.bottom && document.elementFromPoint(x, y)?.closest("button") !== button
        ? [button.textContent.trim()] : [];
    });
    return {
      top: panel.getBoundingClientRect().top,
      panelHeight: panel.offsetHeight,
      height: list.clientHeight,
      footerHeight: panel.querySelector(".activity-panel-overflow")?.offsetHeight ?? 0,
      naturalHeight: panel.offsetHeight - list.clientHeight + Math.ceil(
        list.lastElementChild.getBoundingClientRect().bottom - bounds.top + list.scrollTop +
        parseFloat(getComputedStyle(list).paddingBottom)),
      heightLimit: Math.floor(innerHeight * 0.72),
      firstActionsVisible: Array.from(list.firstElementChild.querySelectorAll(".activity-panel-actions button")).every(button => {
        const rect = button.getBoundingClientRect();
        return rect.top >= bounds.top && rect.bottom <= bounds.bottom;
      }),
      builderTop: builder.top,
      builderOffset: builder.top - bounds.top + list.scrollTop,
      contentHeight: list.scrollHeight,
      scroll: list.scrollTop,
      listTop: bounds.top,
      listBottom: bounds.bottom,
      testerOffset: tester === undefined ? null : tester.top - bounds.top + list.scrollTop,
      testerBelow: tester !== undefined && tester.top >= bounds.bottom - 1,
      testerVisible: tester !== undefined && tester.top >= bounds.top && tester.bottom <= bounds.bottom,
      testerFocused: title?.closest("[data-activity-role]") === document.activeElement,
      cue: cueBounds !== undefined && cueBounds.height > 0 && cueBounds.bottom <= innerHeight &&
        getComputedStyle(cue).visibility === "visible",
      unreachable,
    };
  })()`;
  // Keep each reader's disclosure preference independent while toggling it.
  const { browserContextId } = await dt.send("Target.createBrowserContext");
  const reader = await openTab(dt, browserContextId);
  const capture = async (target, name) => {
    if (captureDir === "") return;
    await capturePNG(target, path.join(captureDir, scenario, name + ".png"));
  };
  try {
    const { url } = await uxRequest(origin, "POST", "/__ux/link");
    await setViewportAndTheme(reader, phone, themes[0]);
    await navigate(reader, url);
    await openScenarioStart(reader, origin, scenario, state);
    const readers = [[tab, viewports[0]], [reader, phone]];
    const before = [];
    for (const [target, viewport] of readers) {
      await activate(target);
      await setQuestionActivity(target, true);
      const ready = await until(target, `document.querySelectorAll(".activity-panel-checklist").length === 1`);
      if (ready.timed_out) throw new Error("Activity overflow requires one visible Builder checklist");
      await waitForFiniteAnimations(target, "document.getAnimations()", "Activity overflow opening");
      const opened = await evaluate(target, measure);
      if (viewport.mobile && (Math.abs(opened.panelHeight - Math.min(opened.naturalHeight, opened.heightLimit)) > 1 ||
          !opened.firstActionsVisible)) {
        throw new Error(`The phone opened without fitting the first Builder card: ${JSON.stringify(opened)}`);
      }
      before.push(opened);
    }
    // The desktop reader's stage, read once its Activity has settled, is
    // compared across the Tester joining like any other server update.
    await activate(tab);
    const joinsBefore = await collectMetrics(tab);
    let joins;
    await advanceStep(origin, scenario + "/tester-joins");
    for (const [index, [target, viewport]] of readers.entries()) {
      await activate(target);
      const joined = await waitForRenderedVersion(target, origin, scenario + "/tester-joins");
      if (target === tab) {
        await waitForFiniteAnimations(tab, "document.getAnimations()", "the Tester joining");
        joins = { state: joined, beforeSnapshot: joinsBefore, liveMetrics: await collectMetrics(tab) };
      }
      const size = viewport.name;
      for (const theme of themes) {
        await setViewportAndTheme(target, viewport, theme);
        const after = await evaluate(target, measure);
        await capture(target, `${size}-tester-arrived-${theme}`);
        const opened = before[index];
        if (!viewport.mobile) {
          if (!after.testerVisible || after.cue || Math.abs(opened.top - after.top) > 1 ||
              opened.panelHeight !== after.panelHeight || after.unreachable.length !== 0) {
            throw new Error(`Activity (${size}, ${theme}) must show the Tester beside the Builder: ${JSON.stringify({ opened, after })}`);
          }
          continue;
        }
        if (!after.testerBelow || !after.cue || after.footerHeight === 0 ||
            Math.abs(opened.top - after.top) > 1 || opened.panelHeight !== after.panelHeight ||
            Math.abs(opened.height - after.height - after.footerHeight) > 1 ||
            Math.abs(opened.builderTop - after.builderTop) > 1 || opened.scroll !== after.scroll ||
            after.unreachable.length !== 0) {
          throw new Error(`Activity overflow (${size}, ${theme}) must announce the hidden Tester without moving the panel:
            before ${JSON.stringify(before[index])}; after ${JSON.stringify(after)}`);
        }
      }
      if (!viewport.mobile) continue;
      await setViewportAndTheme(target, viewport, themes[0]);
      // A moving row becomes the title's offset parent. Scrolling during that
      // move must still count a Tester whose title lies below the viewport.
      await evaluate(target, `(() => {
        const list = document.querySelector(".activity-panel-details");
        const title = Array.from(list.querySelectorAll(".activity-panel-role-title strong"))
          .find(node => node.textContent === "Tester");
        const move = title.closest("[data-activity-role]").animate([
          { transform: "translateY(4px)" }, { transform: "none" },
        ], { duration: 200 });
        move.pause();
        move.currentTime = 0;
        window.__overflowMove = move;
        list.scrollTop = 1;
      })()`);
      await waitForPaint(target);
      const moving = await evaluate(target, measure);
      if (!moving.testerBelow || !moving.cue) {
        throw new Error(`Activity overflow (${size}) lost the cue while scrolling during a row move: ${JSON.stringify(moving)}`);
      }
      await evaluate(target, `(() => {
        window.__overflowMove.cancel();
        delete window.__overflowMove;
      })()`);
      const message = `Array.from(document.querySelectorAll(".activity-panel-role .activity-panel-actions button"))
        .find(button => button.textContent.trim() === "Message")`;
      await evaluate(target, `(() => {
        const button = ${message};
        const list = button.closest(".activity-panel-details");
        list.scrollTop += button.getBoundingClientRect().bottom - list.getBoundingClientRect().bottom + 2;
      })()`);
      const reachable = await until(target, `(() => {
        const button = ${message};
        const rect = button.getBoundingClientRect();
        return document.elementFromPoint((rect.left + rect.right) / 2, (rect.top + rect.bottom) / 2)
          ?.closest("button") === button;
      })()`);
      if (reachable.timed_out) throw new Error(`Activity overflow (${size}) blocked the Builder's Message action`);
      await evaluate(target, 'document.querySelector(".activity-panel-details").scrollTop = 0');
      const returnedCue = await until(target, `(${measure}).cue`);
      if (returnedCue.timed_out) throw new Error(`Activity overflow (${size}) did not restore the cue on scrolling back`);
      await evaluate(target, `Array.from(document.querySelectorAll("#highbay-agents[data-tab=activity] button"))
        .find(button => button.textContent.trim() === "Tester below").click()`);
      const revealed = await until(target, `(() => {
        const state = ${measure};
        return state.testerVisible && state.testerFocused && !state.cue &&
          state.panelHeight === ${before[index].panelHeight} && state.height === ${before[index].height} &&
          Math.abs(state.builderOffset - ${before[index].builderOffset}) <= 1 && state.unreachable.length === 0;
      })()`);
      if (revealed.timed_out) throw new Error(`Activity overflow (${size}) did not scroll to and focus the Tester`);
      await capture(target, size + "-tester-revealed");
      await setQuestionActivity(target, false);
      await setQuestionActivity(target, true);
      const reopened = await until(target,
        `(() => { const state = ${measure};
          return Math.abs(state.panelHeight - Math.min(state.naturalHeight, state.heightLimit)) <= 1 &&
            (state.testerVisible || state.cue);
        })()`);
      if (reopened.timed_out) {
        throw new Error(`Activity overflow (${size}) lost the Tester on reopening: ${JSON.stringify(await evaluate(target, measure))}`);
      }
      await capture(target, size + "-reopened");
      if (viewport.mobile) {
        // A height fitted to the phone's stacked cards is fitted again below
        // the stage, where the same cards sit side by side with no empty
        // band under them, and again on the phone. Below the stage the moved
        // panel matches Activity opened there afresh, the product's own fit
        // for the same cards and window.
        for (const next of [viewports.find(entry => entry.name === "laptop"), phone]) {
          await setViewportAndTheme(target, next, themes[0]);
          const refitted = await until(target, `(() => {
            const state = ${measure};
            return state.panelHeight <= state.naturalHeight + 1 &&
              (${next.mobile} ? Math.abs(state.panelHeight - Math.min(state.naturalHeight, state.heightLimit)) <= 1 : true);
          })()`);
          if (refitted.timed_out) {
            throw new Error(`Activity kept another place's height at ${next.name}: ${JSON.stringify(await evaluate(target, measure))}`);
          }
          if (next.mobile) continue;
          await waitForFiniteAnimations(target, "document.getAnimations()", `Activity moved to ${next.name}`);
          const moved = await evaluate(target, measure);
          await setQuestionActivity(target, false);
          await setQuestionActivity(target, true);
          await waitForFiniteAnimations(target, "document.getAnimations()", `Activity reopened at ${next.name}`);
          const opened = await evaluate(target, measure);
          if (Math.abs(moved.panelHeight - opened.panelHeight) > 1) {
            throw new Error(`Activity kept another place's height at ${next.name}: ` + JSON.stringify({ moved, opened }));
          }
        }
        // Widened past 1360 px the panel docks at the stage's right and still
        // lists agents top to bottom, so its cue follows the panel, not the
        // window: it names the Tester exactly while the Tester is below the
        // list's visible part. Both states are set on purpose, from the top
        // of the list: the docked panel spans the window's height, so the
        // window is shortened by what the measured Tester row needs to start
        // below the list; then the cue itself brings the Tester into view.
        const docked = viewports.find(entry => entry.width >= 1360);
        const dockAt = async height => {
          await setViewportAndTheme(target, { ...docked, height }, themes[0]);
          await waitForFiniteAnimations(target, "document.getAnimations()", `Activity at ${docked.width}×${height}`);
          await evaluate(target, 'document.querySelector("#highbay-agents[data-tab=activity] .activity-panel-details").scrollTop = 0');
          const follows = await until(target, `(() => { const state = ${measure}; return state.scroll === 0 && state.cue === state.testerBelow; })()`);
          if (follows.timed_out) {
            throw new Error(`Activity's cue disagreed with the Tester's place at ${docked.width}×${height}: ` +
              JSON.stringify(await evaluate(target, measure)));
          }
          return evaluate(target, measure);
        };
        const full = await dockAt(docked.height);
        if (full.testerOffset === null) throw new Error(`Activity at ${docked.width} px listed no Tester: ${JSON.stringify(full)}`);
        const short = docked.height - Math.max(0, Math.ceil(full.listBottom - full.listTop - full.testerOffset) + 24);
        const hidden = await dockAt(short);
        if (!hidden.testerBelow || !hidden.cue) {
          throw new Error(`The Tester was not below Activity's list, named by its cue, at ${docked.width}×${short}: ` +
            JSON.stringify({ full, hidden }));
        }
        await evaluate(target, `Array.from(document.querySelectorAll("#highbay-agents[data-tab=activity] button"))
          .find(button => button.textContent.trim() === "Tester below").click()`);
        const shown = await until(target, `(() => { const state = ${measure}; return state.testerVisible && !state.cue; })()`);
        if (shown.timed_out) {
          throw new Error(`Activity kept its cue once the Tester was in view at ${docked.width}×${short}: ` +
            JSON.stringify(await evaluate(target, measure)));
        }
        await setViewportAndTheme(target, phone, themes[0]);
        // The person writes to the Builder on the phone and widens to 1280
        // and back: the editor itself keeps focus, its words and the caret,
        // and stays whole and uncovered in the panel each time.
        const words = "Check the catalog before loans";
        await evaluate(target, `Array.from(document.querySelectorAll("#highbay-agents[data-tab=activity] [data-activity-role]"))
          .find(row => row.querySelector(".activity-panel-role-title strong")?.textContent.startsWith("Builder"))
          .querySelectorAll("button").forEach(button => { if (button.textContent.trim() === "Message") button.click(); })`);
        const field = `document.querySelector("#highbay-agents .activity-panel-composer textarea")`;
        if ((await until(target, `document.activeElement === ${field}`)).timed_out) {
          throw new Error("Message did not focus the Builder's editor on the phone");
        }
        const fieldAudience = await evaluate(target, `document.getElementById(${field}.getAttribute("aria-describedby"))?.textContent.trim()`);
        if (!/^Notify Builder( · \S.*)? and anyone you @mention\. Everyone in Project channel can read your message\.$/.test(fieldAudience ?? "")) {
          throw new Error(`The focused Builder editor was described as ${JSON.stringify(fieldAudience)}, not by who reads and is notified by the message`);
        }
        await target.dt.send("Input.insertText", { text: words }, target.sessionId);
        const editor = `(() => {
          const field = ${field};
          const list = field?.closest(".activity-panel-details");
          if (field === null || list === null || document.activeElement !== field) return { focused: false };
          const box = field.getBoundingClientRect();
          const area = list.getBoundingClientRect();
          return { focused: true, words: field.value, caret: field.selectionStart,
            whole: box.top >= area.top - 1 && box.bottom <= Math.min(area.bottom, innerHeight) + 1,
            uncovered: field.contains(document.elementFromPoint((box.left + box.right) / 2, (box.top + box.bottom) / 2)) };
        })()`;
        for (const next of [viewports.find(entry => entry.name === "laptop"), phone]) {
          await setViewportAndTheme(target, next, themes[0]);
          await waitForFiniteAnimations(target, "document.getAnimations()", `the editor at ${next.name}`);
          const kept = await until(target, `(() => { const state = ${editor};
            return state.focused && state.words === ${JSON.stringify(words)} && state.caret === ${words.length} &&
              state.whole && state.uncovered; })()`);
          if (kept.timed_out) {
            throw new Error(`The Builder's editor lost focus, words or view at ${next.name}: ${JSON.stringify(await evaluate(target, editor))}`);
          }
        }
        // A height the person chose below the stage stays theirs through a
        // visit to the phone: only an automatic fit is fitted again.
        const laptop = viewports.find(entry => entry.name === "laptop");
        await setViewportAndTheme(target, laptop, themes[0]);
        const height = 'document.getElementById("highbay-agents").offsetHeight';
        // The grip steps from the height it reports, so each press waits
        // until the grip reports the panel's height, and the next press waits
        // for that one to show. It grows the panel, or shrinks it when there
        // is no room to grow.
        const grip = `(() => {
          const grip = document.querySelector("#highbay-agents .ui-dock-grip");
          return { height: ${height}, now: Number(grip.getAttribute("aria-valuenow")),
            minimum: Number(grip.getAttribute("aria-valuemin")), maximum: Number(grip.getAttribute("aria-valuemax")) };
        })()`;
        if ((await until(target, `(() => { const state = ${grip}; return state.now === state.height; })()`)).timed_out) {
          throw new Error(`Activity's resize control at ${laptop.name} did not report its height: ${JSON.stringify(await evaluate(target, grip))}`);
        }
        const automatic = await evaluate(target, grip);
        const step = automatic.now + 48 <= automatic.maximum ? 24 : automatic.now - 48 >= automatic.minimum ? -24 : 0;
        if (step === 0) throw new Error(`Activity at ${laptop.name} had no room to resize: ${JSON.stringify(automatic)}`);
        const [key, code] = step > 0 ? ["ArrowUp", 38] : ["ArrowDown", 40];
        await evaluate(target, 'document.querySelector("#highbay-agents .ui-dock-grip").focus()');
        for (const presses of [1, 2]) {
          for (const type of ["keyDown", "keyUp"]) {
            await target.dt.send("Input.dispatchKeyEvent", { type, key, code: key, windowsVirtualKeyCode: code }, target.sessionId);
          }
          const expected = automatic.now + presses * step;
          if ((await until(target, `(() => { const state = ${grip}; return state.now === ${expected} && state.height === ${expected}; })()`)).timed_out) {
            throw new Error(`${key} ${presses}× at ${laptop.name} did not resize Activity from ${automatic.now} to ${expected} px: ` +
              JSON.stringify(await evaluate(target, grip)));
          }
        }
        await waitForFiniteAnimations(target, "document.getAnimations()", "the chosen height");
        const chosen = await evaluate(target, height);
        await setViewportAndTheme(target, phone, themes[0]);
        await setViewportAndTheme(target, laptop, themes[0]);
        if ((await until(target, `Math.abs(${height} - ${chosen}) <= 1`)).timed_out) {
          throw new Error(`Activity lost the chosen ${chosen} px height after a visit to the phone: ${await evaluate(target, height)} px`);
        }
      }
    }
    // A later Tester report must not move the checklist the reader focused.
    await activate(tab);
    await evaluate(tab, `(() => {
      const list = document.querySelector(".activity-panel-details");
      list.scrollTop = 0;
      list.querySelector("[data-activity-role]").focus({preventScroll: true});
    })()`);
    const readingPosition = `(() => {
      const panel = document.querySelector("#highbay-agents[data-tab=activity]");
      const list = panel.querySelector(".activity-panel-details");
      const rows = Array.from(list.querySelectorAll("[data-activity-role]"));
      const title = row => row.querySelector(".activity-panel-role-title strong").textContent;
      const focused = document.activeElement?.closest("[data-activity-role]");
      const tester = rows.find(row => title(row) === "Tester");
      return {
        headline: panel.querySelector("#highbay-agents [role=tab][aria-selected=true]")?.textContent.trim(),
        roles: rows.map(title),
        builderTop: rows.find(row => title(row).startsWith("Builder")).offsetTop,
        focused: focused === null ? null : title(focused),
        scroll: list.scrollTop,
        testerStep: tester.querySelector('[data-state="in_progress"]').textContent,
      };
    })()`;
    const reading = await evaluate(tab, readingPosition);
    const beforeMetrics = await collectMetrics(tab);
    await advanceStep(origin, scenario + "/tester-reports-next-step");
    const published = await waitForRenderedVersion(tab, origin, scenario + "/tester-reports-next-step");
    const updated = await evaluate(tab, readingPosition);
    if (!reading.focused?.startsWith("Builder") || updated.headline !== reading.headline ||
        JSON.stringify(updated.roles) !== JSON.stringify(reading.roles) ||
        updated.builderTop !== reading.builderTop || updated.focused !== reading.focused ||
        updated.scroll !== reading.scroll || updated.testerStep === reading.testerStep) {
      throw new Error(`A Tester update moved the focused Builder or the panel headline:
        before ${JSON.stringify(reading)}; after ${JSON.stringify(updated)}`);
    }
    await capture(tab, "desktop-tester-reported-next-step");
    return { nextState: published, beforeMetrics, joins };
  } finally {
    await closeTab(reader);
    await dt.send("Target.disposeBrowserContext", { browserContextId });
    await activate(tab);
  }
}

const builderRecoveryPosition = `(() => {
    const panel = document.querySelector("#highbay-agents[data-tab=activity]");
    const viewport = panel.querySelector(".activity-panel-details");
    const role = Array.from(viewport.querySelectorAll("[data-activity-role]"))
      .find(row => row.querySelector("strong").textContent.startsWith("Builder"));
    const action = role?.querySelector("[data-activity-recovery]:not(:disabled)");
    const button = action?.getBoundingClientRect();
    const bounds = viewport.getBoundingClientRect();
    return {
      expanded: panel.dataset.state === "open",
      below: button !== undefined && button.top >= bounds.bottom,
      visible: button !== undefined && button.top >= bounds.top && button.bottom <= bounds.bottom &&
        getComputedStyle(role).visibility === "visible" && getComputedStyle(role).opacity === "1",
      focused: action !== undefined && action === document.activeElement,
      held: role?.getAnimations().some(animation => animation.id === "reveal-after-move") ?? false,
      geometry: button ? { top: button.top, bottom: button.bottom, clipTop: bounds.top, clipBottom: bounds.bottom,
        scroll: viewport.scrollTop, overflow: viewport.scrollHeight - viewport.clientHeight,
        appearance: [getComputedStyle(role).visibility, getComputedStyle(role).opacity] } : undefined,
    };
  })()`;

// dockHeaderRow reads the Agents header row: the tabs' positions, the shown
// buttons' labels, the status count as seen (text the styles clip out is not
// seen) and as spoken, and whether every item fits the row unclipped, the
// count starting after the last tab, with room between it and what follows.
const dockHeaderRow = `(() => {
  const header = document.querySelector("#highbay-agents .ui-dock-header");
  const bounds = header.getBoundingClientRect();
  const buttons = Array.from(header.querySelectorAll("button")).filter(button => button.getClientRects().length > 0);
  const tabs = buttons.filter(button => button.getAttribute("role") === "tab");
  const status = header.querySelector(".ui-dock-status");
  const shown = status === null ? buttons : [...buttons, status];
  const row = tabs[0]?.getBoundingClientRect();
  let seen = "";
  const walker = document.createTreeWalker(status ?? header, NodeFilter.SHOW_TEXT);
  for (let node = walker.nextNode(); status !== null && node !== null; node = walker.nextNode()) {
    let hidden = false;
    for (let element = node.parentElement; element !== null && element !== header; element = element.parentElement) {
      const style = getComputedStyle(element);
      hidden ||= style.display === "none" || style.clipPath !== "none";
    }
    if (!hidden) seen += node.textContent;
  }
  const after = status === null ? undefined : buttons.find(button => button.getBoundingClientRect().left >= status.getBoundingClientRect().right);
  const lastTab = tabs.at(-1)?.getBoundingClientRect();
  const oneRow = tabs.length === 2 && row.top === tabs[1].getBoundingClientRect().top && status !== null &&
    status.getBoundingClientRect().top < row.bottom && status.getBoundingClientRect().bottom > row.top;
  return {
    panel: [Math.round(bounds.left), Math.round(bounds.width)],
    labels: buttons.map(button => button.innerText.replace(/\\s+/g, "")),
    tabs: tabs.map(tab => [Math.round(tab.getBoundingClientRect().left), Math.round(tab.getBoundingClientRect().top)]),
    visible: seen.replace(/\\s+/g, " ").trim(),
    spoken: status?.textContent.replace(/\\s+/g, " ").trim(),
    fits: oneRow && header.scrollWidth <= header.clientWidth && status.getBoundingClientRect().left >= lastTab.right &&
      (after === undefined || after.getBoundingClientRect().left - status.getBoundingClientRect().right >= 8) &&
      shown.every(item => {
        const rect = item.getBoundingClientRect();
        return rect.left >= bounds.left && rect.right <= bounds.right && item.scrollWidth <= item.clientWidth;
      }),
  };
})()`;

// checkActivityRecovery follows Needs you to the Builder below the visible
// cards in the phone panel, then opens the same recovery action in Build. It
// returns the published state and the reader's metrics once the Activity it
// opened has settled, so the transition's stage checks start from there.
async function checkActivityRecovery(tab, origin, captureDir, theme) {
  await setQuestionActivity(tab, true);
  const entry = await evaluate(tab, "({ name: 'entry', width: innerWidth, height: innerHeight })");
  // Beside the stage the panel slides in when it takes the right; measure
  // the header where it settles.
  const dockAnimations = '(document.getElementById("highbay-agents")?.getAnimations({ subtree: true }) ?? [])';
  await setViewportAndTheme(tab, { name: "header-1440", width: 1440, height: 900 }, theme);
  await waitForFiniteAnimations(tab, dockAnimations, "Agents header before the recovery");
  const tabsBefore = (await evaluate(tab, dockHeaderRow)).tabs;
  await setViewportAndTheme(tab, entry, theme);
  await waitForFiniteAnimations(tab, "document.getAnimations()", "Activity open before the recovery");
  const beforeMetrics = await collectMetrics(tab);
  const scenario = "build-activity-recovery";
  const phone = await openTab(tab.dt);
  const recoveryStep = scenario + "/builder-recovery-needed";
  try {
    await setViewportAndTheme(phone, { name: "short-phone", width: 390, height: 667, mobile: true }, theme);
    await navigate(phone, origin + "/views");
    await waitForRenderedVersion(phone, origin, "Tester in the phone reader");
    await setQuestionActivity(phone, true);
    const tester = await until(phone, `(() => {
      const roles = document.querySelectorAll(".activity-panel-role-title strong");
      return roles.length === 1 && roles[0].innerText === "Tester";
    })()`);
    if (tester.timed_out) throw new Error("Activity recovery requires the Tester alone in the open panel");
    await advanceStep(origin, recoveryStep);
    await waitForRenderedVersion(phone, origin, recoveryStep);
    const before = await evaluate(phone, builderRecoveryPosition);
    if (!before.expanded || !before.below) {
      throw new Error(`the Builder’s recovery action must arrive below the visible rows: ${JSON.stringify(before)}`);
    }
    // The priority count is a status after the tabs, so a changing count
    // never moves them; it shares their row and is never cut off.
    const tabRow = await evaluate(phone, dockHeaderRow);
    if (!tabRow.fits || tabRow.labels.join("|") !== "Activity|Projectchannel|" ||
        !tabRow.visible.startsWith("1 blocked") || !tabRow.spoken?.startsWith("1 agent blocked")) {
      throw new Error(`Phone Activity did not fit its two tabs and priority count: ${JSON.stringify(tabRow)}`);
    }
    // At 320 px the row keeps the most urgent count, after the tabs.
    await setViewportAndTheme(phone, { name: "narrow-phone", width: 320, height: 667, mobile: true }, theme);
    const narrowRow = await evaluate(phone, dockHeaderRow);
    if (!narrowRow.fits || narrowRow.visible !== "1 blocked" || !narrowRow.spoken?.startsWith("1 agent blocked")) {
      throw new Error(`A 320 px phone's Activity did not fit its two tabs and most urgent count: ${JSON.stringify(narrowRow)}`);
    }
    await setViewportAndTheme(phone, { name: "short-phone", width: 390, height: 667, mobile: true }, theme);
    await focusBuilderRecovery(phone);
    if (captureDir) await capturePNG(phone, path.join(captureDir, scenario, "builder-recovery-focused.png"));
  } finally {
    await closeTab(phone);
    await tab.dt.send("Target.activateTarget", { targetId: tab.targetId });
  }
  const state = await waitForRenderedVersion(tab, origin, recoveryStep);
  // Below the stage the header row shows both counts after the tabs. Beside
  // it, where Models shares the row, it shows the most urgent one, "1
  // blocked", and still speaks both. No count is cut off, and none moved a tab.
  await setViewportAndTheme(tab, { name: "header-1280", width: 1280, height: 820 }, theme);
  const both = await until(tab, `(${dockHeaderRow}).spoken === "1 agent blocked · 1 working"`);
  await waitForFiniteAnimations(tab, dockAnimations, "Agents header below the stage");
  const below = await evaluate(tab, dockHeaderRow);
  if (both.timed_out || !below.fits || below.visible !== "1 blocked · 1 working") {
    throw new Error(`Below the stage the Agents header did not show both counts after the tabs: ${JSON.stringify(below)}`);
  }
  await setViewportAndTheme(tab, { name: "header-1440", width: 1440, height: 900 }, theme);
  await waitForFiniteAnimations(tab, dockAnimations, "Agents header beside the stage");
  const beside = await evaluate(tab, dockHeaderRow);
  if (!beside.fits || beside.visible !== "1 blocked" || beside.spoken !== below.spoken ||
      JSON.stringify(beside.tabs) !== JSON.stringify(tabsBefore)) {
    throw new Error(`Beside the stage the Agents header did not show "1 blocked" alone beside still tabs: ${JSON.stringify({ beside, tabsBefore })}`);
  }
  await setViewportAndTheme(tab, entry, theme);
  const buildReader = await openTab(tab.dt);
  try {
    await tab.dt.send("Target.activateTarget", { targetId: buildReader.targetId });
    await setViewportAndTheme(buildReader, { name: "compact-landscape", width: 756, height: 469, mobile: false }, "dark");
    await navigate(buildReader, origin + "/views");
    await waitForRenderedVersion(buildReader, origin, "Work before opening the blocked Build");
    await evaluate(buildReader, 'document.querySelector(".project-build-heading a").click()');
    const build = await until(buildReader, 'document.querySelector(".build-list [data-build-stage=service]") !== null');
    if (build.timed_out) throw new Error("the blocked current Build did not open");
    await waitForRenderedVersion(buildReader, origin, "the blocked Build and its service details");
    await evaluate(buildReader, 'document.getElementById("build-tab-tests")?.click()');
    await openBuilderActivityFromNeedsYou(buildReader);
    const focused = await until(buildReader, `(() => {
      const detail = document.querySelector('[data-build-row="service:catalog"]');
      const restart = detail?.querySelector('[data-activity-recovery]');
      if (restart == null || restart !== document.activeElement || restart.textContent.trim() !== "Restart") return false;
      const bounds = restart.getBoundingClientRect();
      const reachable = document.elementFromPoint(bounds.x + bounds.width / 2, bounds.y + bounds.height / 2);
      return restart.contains(reachable) && document.querySelector('.activity-panel-details [data-activity-subject^="build:"]') === null;
    })()`);
    if (focused.timed_out) {
      const observed = await evaluate(buildReader, `(() => ({
        focus: document.activeElement?.textContent.trim().slice(0, 80),
        row: document.getElementById("build-stage-detail")?.dataset.buildRow,
        actions: Array.from(document.querySelectorAll(".build-detail button"), button => button.textContent.trim()),
        activity: Array.from(document.querySelectorAll(".activity-panel-role-title"), item => item.textContent.trim())
      }))()`);
      if (captureDir) await capturePNG(buildReader, path.join(captureDir, scenario, "builder-recovery-build-probe.png"));
      throw new Error(`Needs you must open the exact Build row and focus Restart: ${JSON.stringify(observed)}`);
    }
    if (captureDir) await capturePNG(buildReader, path.join(captureDir, scenario, "builder-recovery-in-build.png"));
  } finally {
    await closeTab(buildReader);
    await tab.dt.send("Target.activateTarget", { targetId: tab.targetId });
  }
  return { nextState: state, beforeMetrics };
}

// openBuilderCopyReview follows the saved request from Needs you to Build
// and captures the same evidence at the fixture's supported viewports.
async function openBuilderCopyReview(tab, captureDir, scenario, viewports, themes, pathCount = 1) {
  const trigger = await until(tab, 'document.querySelector("#highbay-needs-you-toggle") !== null');
  if (trigger.timed_out) throw new Error("The Builder's copy review did not appear in Needs you");
  await evaluate(tab, 'document.querySelector("#highbay-needs-you-toggle").click()');
  const waitingCount = `${pathCount} uncommitted file${pathCount === 1 ? "" : "s"}`;
  const needsYou = await until(tab, `(() => {
    const tray = document.querySelector("#highbay-needs-you-tray");
    return [...(tray?.querySelectorAll("a") ?? [])].some(link =>
      link.textContent.includes("working copy") && link.textContent.includes(${JSON.stringify(waitingCount)}));
  })()`);
  if (needsYou.timed_out) throw new Error("Needs you did not show the saved path count");
  // The tray fades in over the page: capture it once it is opaque.
  await waitForFiniteAnimations(tab, "document.getAnimations()", "Needs you opening");
  const trayView = await measureAndCaptureViewports(tab, captureDir, scenario, "copy-review-needs-you", viewports, themes);
  await evaluate(tab, `[...document.querySelectorAll("#highbay-needs-you-tray a")]
    .find(link => link.textContent.includes("working copy")).click()`);
  const sampleSize = Math.min(pathCount, 5);
  const observedCount = sampleSize < pathCount ? `${sampleSize} of ${pathCount} paths from the last check`
    : `${pathCount} ${pathCount === 1 ? "path" : "paths"} from the last check`;
  const build = await until(tab, `(() => {
    const review = document.querySelector("[data-copy-review]");
    const files = review?.querySelector('[aria-label="Files from the last check"]');
    const file = files?.querySelector("li button code");
    return review?.textContent.includes(${JSON.stringify(observedCount)}) &&
      files?.querySelectorAll("li button").length === ${sampleSize} && file?.textContent === "library-notes.txt" &&
      document.querySelector(".build-detail-head") &&
      document.activeElement === review.querySelector('[data-copy-review-heading]');
  })()`);
  if (build.timed_out) throw new Error("Build did not show the same working copy evidence");
  await setQuestionActivity(tab, false);
  const buildView = await measureAndCaptureViewports(tab, captureDir, scenario, "copy-review-build", viewports, themes);
  for (const measured of [trayView, buildView]) {
    if (Object.values(measured.viewportMetrics).some(view => view.overflow_px > 0)) {
      throw new Error("The working copy review overflowed the viewport");
    }
  }
}

// checkCopyFilesFromPhone follows a saved path back to the full live list when
// scrolling the warning has carried the service's Review files above the view.
async function checkCopyFilesFromPhone(tab, captureDir, scenario, phone, theme) {
  const saved = 'document.querySelector(\'[aria-label="Files from the last check"] button[aria-label="Open local-note-04.txt"]\')';
  await evaluate(tab, `(${saved}).scrollIntoView({ block: "center" }), true`);
  const exposed = await until(tab, `(() => {
    const path = ${saved};
    const opener = [...document.querySelectorAll("main button")].find(button => button.textContent.trim() === "Review files");
    if (!path || !opener) return false;
    const bounds = path.getBoundingClientRect();
    const bar = document.querySelector(".workspace-bar").getBoundingClientRect();
    return opener.getBoundingClientRect().bottom <= bar.bottom &&
      path.contains(document.elementFromPoint(bounds.left + bounds.width / 2, bounds.top + bounds.height / 2));
  })()`);
  if (exposed.timed_out) throw new Error("The saved path is not reachable with Review files above the phone viewport");
  if (captureDir) await capturePNG(tab, path.join(captureDir, scenario, `copy-review-saved-path-${phone.name}-${theme}.png`));
  const back = 'document.querySelector(\'.dp button[aria-label="Back to files"]\')';
  async function expectCurrentFile(name) {
    const text = JSON.stringify(`Keep this note in ${name}.\n`);
    const file = await until(tab, `(() => {
      const detail = document.querySelector(".build-copy-file-detail");
      return detail?.querySelector("h3")?.textContent === ${JSON.stringify(name)} &&
        detail.querySelector("pre code")?.textContent === ${text};
    })()`);
    if (file.timed_out) {
      const observed = await evaluate(tab, `(() => {
        const detail = document.querySelector(".build-copy-file-detail");
        return { title: detail?.querySelector("h3")?.textContent, text: detail?.querySelector("pre code")?.textContent,
          pane: document.querySelector(".dp")?.innerText.slice(0, 400), focus: document.activeElement?.outerHTML.slice(0, 220) };
      })()`);
      throw new Error(`The current list did not open the exact file ${name}. Observed ${JSON.stringify(observed)}`);
    }
  }
  await pressEnterOn(tab, saved);
  // The title renders before the read releases the Builder's copy.
  await expectCurrentFile("local-note-04.txt");
  for (const name of ["review-a/rate.txt", "review-b/rate.txt"]) {
    await pressEnterOn(tab, back);
    const row = `document.querySelector(${JSON.stringify(`.dp button[aria-label="Open ${name}"]`)})`;
    if ((await until(tab, `Boolean(${row})`)).timed_out) throw new Error("Back to files omitted " + name);
    await pressEnterOn(tab, row);
    await expectCurrentFile(name);
  }
}

// pressEnterOn focuses a control, as Tab would, and presses Enter on it.
async function pressEnterOn(tab, control) {
  const focused = await evaluate(tab, `(() => { const element = ${control}; element?.focus(); return document.activeElement === element; })()`);
  if (!focused) throw new Error(`could not focus ${control}`);
  const enter = { key: "Enter", code: "Enter", windowsVirtualKeyCode: 13 };
  await tab.dt.send("Input.dispatchKeyEvent", { ...enter, type: "keyDown", text: "\r" }, tab.sessionId);
  await tab.dt.send("Input.dispatchKeyEvent", { ...enter, type: "keyUp" }, tab.sessionId);
}

// buildFilesAction opens the selected service's working copy file list.
const buildFilesAction = `Array.from(document.querySelectorAll("#build-stage-detail button"))
  .find(button => button.textContent.trim() === "Review files")`;

// checkFilesFocusAcrossUpdate opens the working copy files from the keyboard
// at 1440 px and lets the next scenario step arrive while they are open. The
// files keep focus through the update, and Escape still returns it to the
// action that opened them. It returns the new step's state.
async function checkFilesFocusAcrossUpdate(tab, origin, viewport, theme) {
  const opener = buildFilesAction;
  const describe = `({ slot: document.documentElement.dataset.paneSlot ?? null,
    files: document.querySelector(".dp") !== null,
    focus: document.activeElement?.tagName + " " + (document.activeElement?.textContent ?? "").trim().slice(0, 40) })`;
  await setViewportAndTheme(tab, { name: "desktop", width: 1440, height: 900 }, theme);
  await pressEnterOn(tab, opener);
  const opened = await until(tab, 'document.activeElement?.matches(".dp h2") === true');
  if (opened.timed_out) throw new Error(`the files did not take focus: ${JSON.stringify(await evaluate(tab, describe))}`);
  const stepped = await advanceStep(origin, "build-activity-recovery/files open across an update");
  const state = await waitForRenderedVersion(tab, origin, `build-activity-recovery/${stepped.step_name}`);
  await waitForFiniteAnimations(tab, "document.getAnimations()", "the update under the open files");
  const kept = await evaluate(tab, 'document.activeElement?.matches(".dp h2") === true');
  if (!kept) throw new Error(`the update moved focus out of the open files: ${JSON.stringify(await evaluate(tab, describe))}`);
  const escape = { key: "Escape", code: "Escape", windowsVirtualKeyCode: 27 };
  await tab.dt.send("Input.dispatchKeyEvent", { ...escape, type: "keyDown" }, tab.sessionId);
  await tab.dt.send("Input.dispatchKeyEvent", { ...escape, type: "keyUp" }, tab.sessionId);
  const returned = await until(tab, `document.querySelector(".dp") === null && document.activeElement === (${opener})`);
  if (returned.timed_out) {
    throw new Error(`closing the files after the update did not return focus to their action: ${JSON.stringify(await evaluate(tab, describe))}`);
  }
  await setViewportAndTheme(tab, viewport, theme);
  return state;
}

// checkDetailSharesAgentsPlace opens the working copy files while a Project
// channel draft is open at 1440 px, where a detail and the Agents panel share
// the right-hand place. It crosses 1360 px both ways, brings the files back
// with their own action and with the way back, and closes them, checking the
// draft, focus and overlap each time.
async function checkDetailSharesAgentsPlace(tab, viewport, theme) {
  const desktop = { name: "desktop", width: 1440, height: 900 };
  const draft = "Keep this draft beside the files";
  const shown = (selector) => `(document.querySelector(${JSON.stringify(selector)})?.getClientRects().length ?? 0) > 0`;
  const composer = 'document.querySelector("#highbay-agents .workspace-channel textarea")';
  const opener = buildFilesAction;
  // The Agents box shows while the panel waits behind the files, and leaves
  // while the panel shows.
  const box = shown("#highbay-agents-toggle");
  const kept = `(${composer})?.value === ${JSON.stringify(draft)}`;
  const filesFocused = 'document.activeElement?.matches(".dp h2") === true';
  const expect = async (label, condition) => {
    if (!(await until(tab, condition)).timed_out) return;
    const observed = await evaluate(tab, `({ slot: document.documentElement.dataset.paneSlot ?? null,
      width: innerWidth, dock: ${shown("#highbay-agents")}, files: ${shown(".dp")},
      back: document.querySelector("#highbay-agents .ui-dock-return")?.innerText ?? null,
      draft: (${composer})?.value ?? null, box: ${box},
      focus: document.activeElement?.tagName + " " + (document.activeElement?.textContent ?? "").trim().slice(0, 40) })`);
    throw new Error(`${label}: ${JSON.stringify(observed)}`);
  };
  // press clicks the control's centre with the pointer, so it must be the
  // element there, uncovered by the panel or the files.
  const press = async (label, control) => {
    const point = await evaluate(tab, `(() => {
      const element = ${control};
      const rect = element?.getBoundingClientRect();
      if (!rect || rect.width === 0) return null;
      const x = rect.left + rect.width / 2;
      const y = rect.top + rect.height / 2;
      return element.contains(document.elementFromPoint(x, y)) ? { x, y } : null;
    })()`);
    if (point === null) throw new Error(`${label} was hidden or covered at ${await evaluate(tab, "innerWidth")} px`);
    const click = { ...point, button: "left", clickCount: 1 };
    await tab.dt.send("Input.dispatchMouseEvent", { ...click, type: "mousePressed" }, tab.sessionId);
    await tab.dt.send("Input.dispatchMouseEvent", { ...click, type: "mouseReleased" }, tab.sessionId);
  };
  // settled waits for the panes' motion to end and checks the condition again.
  const settled = async (label, condition) => {
    await waitForFiniteAnimations(tab, "document.getAnimations()", label);
    await expect(`${label}, once the panes settled`, condition);
  };
  const before = await evaluate(tab, 'document.querySelector("#highbay-agents[data-state=open]")?.dataset.tab ?? null');
  await setViewportAndTheme(tab, desktop, theme);
  await openProjectChannel(tab);
  await evaluate(tab, `(${composer}).focus()`);
  await tab.dt.send("Input.insertText", { text: draft }, tab.sessionId);
  await expect("the channel draft was not written", kept);

  await pressEnterOn(tab, opener);
  await settled("opening the files with the keyboard did not take the panel's place and focus the files",
    `${shown(".dp")} && !${shown("#highbay-agents")} && ${box} && ${filesFocused}`);
  await press("Agents", 'document.getElementById("highbay-agents-toggle")');
  await expect("Agents did not bring back the waiting panel with its draft and a way back to the files",
    `${shown("#highbay-agents")} && !${shown(".dp")} && ${kept} && !${box} &&
      document.querySelector("#highbay-agents .ui-dock-return")?.innerText.includes("Builder’s files")`);
  await setViewportAndTheme(tab, { name: "laptop", width: 1280, height: 820 }, theme);
  await expect("below 1360 px the files and the panel did not both show without overlapping",
    `${shown("#highbay-agents")} && ${shown(".dp")} && ${kept} &&
      document.querySelector(".dp").getBoundingClientRect().bottom <= document.getElementById("highbay-agents").getBoundingClientRect().top + 1`);
  await setViewportAndTheme(tab, desktop, theme);
  await expect("back at 1440 px the panel did not keep the place it had",
    `${shown("#highbay-agents .ui-dock-return")} && !${shown(".dp")} && ${kept}`);
  // The files' own action, pressed while they wait behind the panel, brings
  // them back rather than leaving them hidden or closing them.
  await press("The files' action", opener);
  await settled("the files' action did not bring back the waiting files",
    `${shown(".dp")} && !${shown("#highbay-agents")} && ${filesFocused}`);
  await press("Agents", 'document.getElementById("highbay-agents-toggle")');
  await settled("Agents did not come back in front of the files",
    `${shown("#highbay-agents .ui-dock-return")} && !${shown(".dp")} && ${kept}`);
  await press("The way back to the files", 'document.querySelector("#highbay-agents .ui-dock-return")');
  await settled("the way back did not show and focus the files",
    `${shown(".dp")} && !${shown("#highbay-agents")} && ${filesFocused}`);
  const escape = { key: "Escape", code: "Escape", windowsVirtualKeyCode: 27 };
  await tab.dt.send("Input.dispatchKeyEvent", { ...escape, type: "keyDown" }, tab.sessionId);
  await tab.dt.send("Input.dispatchKeyEvent", { ...escape, type: "keyUp" }, tab.sessionId);
  await settled("closing the files did not return focus to their action and show the panel with its draft",
    `document.querySelector(".dp") === null && document.activeElement === (${opener}) &&
      ${shown("#highbay-agents")} && ${kept}`);

  // Leave the step as it was: no draft, and the panel on its earlier tab or closed.
  await evaluate(tab, `(${composer}).focus(), (${composer}).select()`);
  const backspace = { key: "Backspace", code: "Backspace", windowsVirtualKeyCode: 8 };
  await tab.dt.send("Input.dispatchKeyEvent", { ...backspace, type: "keyDown" }, tab.sessionId);
  await tab.dt.send("Input.dispatchKeyEvent", { ...backspace, type: "keyUp" }, tab.sessionId);
  await expect("the test draft was not cleared", `(${composer})?.value === ""`);
  if (before === null) await closeAgentsDock(tab);
  else if (before === "activity") await selectDockTab(tab, "Activity");
  await setViewportAndTheme(tab, viewport, theme);
}

// recheckBuilderCopy drives the owner's check of real Git changes and holds
// the request long enough to inspect the pending action with keyboard focus.
async function recheckBuilderCopy(tab, origin, remaining, checkingCapture) {
  const reviewID = await evaluate(tab, 'document.querySelector("[data-copy-review]")?.dataset.copyReview');
  const action = 'document.querySelector("[data-copy-review-check]")';
  const hit = `(node) => {
    const bounds = node.getBoundingClientRect();
    const x = bounds.left + bounds.width / 2;
    return bounds.height > 4 && [bounds.top + 2, bounds.bottom - 2].every(y =>
      node.contains(document.elementFromPoint(x, y)));
  }`;
  if (!await evaluate(tab, `(${action}) !== null && !(${action}).disabled && (${hit})(${action})`)) {
    throw new Error("Build did not offer a fully visible recheck for the saved review");
  }
  await tab.dt.send("Fetch.enable", { patterns: [{
    urlPattern: origin + "/build/target/*/working-copy-reviews/*/check", requestStage: "Request",
  }] }, tab.sessionId);
  try {
    const [{ params }] = await Promise.all([
      tab.dt.waitForEvent(event => event.sessionId === tab.sessionId && event.method === "Fetch.requestPaused" &&
        event.params.request.method === "POST", "the owner's working copy recheck"),
      pressEnterOn(tab, action),
    ]);
    const pending = await until(tab, `(() => {
      const button = ${action};
      return button === document.activeElement && button.getAttribute("aria-busy") === "true" &&
        (button.disabled || button.getAttribute("aria-disabled") === "true") && button.textContent.trim() === "Checking…" &&
        (${hit})(button);
    })()`);
    if (pending.timed_out) throw new Error("Checking… did not keep focus and remain fully visible while the request was held");
    if (checkingCapture !== undefined) await capturePNG(tab, checkingCapture);
    await tab.dt.send("Fetch.continueRequest", { requestId: params.requestId }, tab.sessionId);
    const sampleSize = Math.min(remaining, 5);
    const count = sampleSize < remaining ? `${sampleSize} of ${remaining} paths from the last check`
      : `${remaining} ${remaining === 1 ? "path" : "paths"} from the last check`;
    const savedPaths = ["library-notes.txt", "local-note-01.txt", "local-note-02.txt", "local-note-03.txt", "local-note-04.txt"];
    const expectedPaths = savedPaths.slice(0, sampleSize).map(path => "Open " + path);
    const expected = remaining === 0 ? `document.querySelector("[data-copy-review]") === null &&
      document.activeElement === document.querySelector("#build-stage-detail h2")` : `(() => {
      const review = document.querySelector("[data-copy-review]");
      const files = review?.querySelector('[aria-label="Files from the last check"]');
      const recheck = review?.querySelector("[data-copy-review-check]");
      const location = review?.querySelector('[aria-controls][aria-expanded]');
      const paths = Array.from(files?.querySelectorAll("li button") ?? [], path => path.getAttribute("aria-label"));
      const expectedPaths = ${JSON.stringify(expectedPaths)};
      return review?.dataset.copyReview === ${JSON.stringify(reviewID)} && review.textContent.includes(${JSON.stringify(count)}) &&
        paths.length === expectedPaths.length && paths.every((path, index) => path === expectedPaths[index]) &&
        recheck === document.activeElement && (${hit})(recheck) && !recheck.disabled &&
        recheck.getAttribute("aria-disabled") !== "true" && recheck.textContent.trim() === "Check again" &&
        recheck.dataset.primaryAction === "true" &&
        Array.from(review.querySelectorAll("button")).every(button => button.textContent.trim() !== "Review files") &&
        (recheck.compareDocumentPosition(files) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0 &&
        (files.compareDocumentPosition(location) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0;
    })()`;
    const checked = await until(tab, expected);
    if (checked.timed_out) throw new Error("The working copy recheck did not show the expected saved state");
    await waitForRenderedVersion(tab, origin, "copy recheck settled");
  } finally {
    // Disabling interception before the continued request settles can cancel it.
    await tab.dt.send("Fetch.disable", {}, tab.sessionId);
  }
}

// checkHeldActivityRecovery pauses a real entrance while a later subject moves
// down. The recovery link must interrupt the animation and focus the Builder.
async function checkHeldActivityRecovery(tab, origin, captureDir) {
  const scenario = "build-activity-recovery";
  const step = scenario + "/builder-recovery-during-slide";
  await setQuestionActivity(tab, true);
  const twoSubjects = await until(tab, `(() => {
    const list = document.querySelector(".activity-panel-details:not([hidden])");
    const groups = list?.querySelectorAll("[data-activity-subject]");
    return groups?.length === 2 && groups[0].querySelector("strong")?.textContent === "Tester" &&
      groups[1].querySelector("strong")?.textContent === "Architect";
  })()`);
  if (twoSubjects.timed_out) throw new Error("Activity recovery did not show two separate subjects");
  await evaluate(tab, `(() => {
    document.querySelector('#highbay-agents [role="tab"][aria-selected="true"]').focus({ preventScroll: true });
    const animate = Element.prototype.animate;
    Element.prototype.animate = function (frames, options) {
      const animation = animate.call(this, frames, options);
      if (options?.id === "reveal-after-move" && this.matches("[data-activity-role]") &&
          this.querySelector("strong")?.textContent.startsWith("Builder")) {
        animation.pause();
        animation.currentTime = 0;
      }
      return animation;
    };
    window.__restoreActivityAnimation = () => { Element.prototype.animate = animate; };
  })()`);
  try {
    await advanceStep(origin, step);
    const state = await waitForRenderedVersion(tab, origin, step);
    const before = await evaluate(tab, builderRecoveryPosition);
    if (!before.expanded || !before.held || before.visible || before.focused) {
      throw new Error(`the earlier Builder’s real entrance must hold its recovery button: ${JSON.stringify(before)}`);
    }
    await focusBuilderRecovery(tab);
    if (captureDir) await capturePNG(tab, path.join(captureDir, scenario, "builder-recovery-from-held-row.png"));
    return state;
  } finally {
    await evaluate(tab, "window.__restoreActivityAnimation()");
  }
}

// focusBuilderRecovery uses the actual Needs you handoff and checks the action.
async function focusBuilderRecovery(tab) {
  await openBuilderActivityFromNeedsYou(tab);
  const focused = await until(tab, `(() => {
    const activity = ${builderRecoveryPosition};
    return activity.expanded && activity.focused && activity.visible && !activity.held;
  })()`);
  if (focused.timed_out) {
    throw new Error(`Open activity must reveal and focus the Builder’s recovery action: ${JSON.stringify(await evaluate(tab, builderRecoveryPosition))}`);
  }
}

// openBuilderActivityFromNeedsYou activates the same recovery link in Work and Build.
async function openBuilderActivityFromNeedsYou(tab) {
  await evaluate(tab, 'document.querySelector("#highbay-needs-you-toggle").click()');
  const point = await until(tab, `(() => {
    const action = Array.from(document.querySelectorAll('.needs-you-tray-item[data-kind="error"] button'))
      .find(button => !button.disabled && button.textContent.trim() === "Open activity");
    if (!action) return null;
    const rect = action.getBoundingClientRect();
    const x = rect.left + rect.width / 2;
    const y = rect.top + rect.height / 2;
    return action.contains(document.elementFromPoint(x, y)) ? { x, y } : null;
  })()`);
  if (point.timed_out) throw new Error("Needs you did not offer Open activity for the Builder");
  for (const type of ["mousePressed", "mouseReleased"]) {
    await tab.dt.send("Input.dispatchMouseEvent", { ...point.value, type, button: "left", clickCount: 1 }, tab.sessionId);
  }
}

// armQuestionArrival samples Activity on the first frame with answer controls.
async function armQuestionArrival(tab) {
  await evaluate(tab, `(() => {
    window.__questionArrival = null;
    const frame = new MutationObserver(() => {
      if (!document.querySelector(".ui-question-pick:not(:disabled)")) return;
      frame.disconnect();
      requestAnimationFrame(() => {
        const open = document.querySelector("#highbay-agents[data-state=open][data-tab=activity], .workspace-activity-panel[data-expanded=true]");
        window.__questionArrival = {
          expanded: open ? "true" : document.querySelector(".workspace-activity-panel") ? "false" : "missing",
          width: innerWidth,
          question: document.querySelector("[data-activity-question]")?.dataset.activityQuestion,
          preference: localStorage.getItem("highbay.activity-panel"),
        };
      });
    });
    frame.observe(document.querySelector("#highbay-workspace-view"), { childList: true, subtree: true });
  })()`);
}

// stageActivityGeometry checks the cards and the shared stage's end clearance.
function stageActivityGeometry(cards) {
  return `(() => {
    const dock = document.querySelector('#highbay-agents[data-state=open]');
    const activity = dock ?? document.querySelector(".workspace-activity-panel");
    const stage = document.querySelector("#highbay-workspace-view > main");
    const bounds = activity?.getBoundingClientRect();
    const stageBounds = stage?.getBoundingClientRect();
    const shown = Array.from(document.querySelectorAll(${JSON.stringify(cards)}), card => card.getBoundingClientRect());
    const style = stage && getComputedStyle(stage);
    const margin = style ? parseFloat(style.marginBlockEnd) : 0;
    const padding = parseFloat(getComputedStyle(document.body).scrollPaddingBlockEnd);
    const height = activity?.offsetHeight ?? 0;
    const roles = Array.from(activity?.querySelectorAll('.activity-panel-role-title strong, .activity-panel-line strong') ?? [],
      title => title.textContent);
    const place = dock !== null && getComputedStyle(dock).getPropertyValue("--dock-place").trim() === "right" ? "right" : "bottom";
    const clear = height > 0 && shown.length > 0 && (dock !== null
      ? (place === "right" ? stageBounds.right <= bounds.left + 1 : stageBounds.bottom <= bounds.top + 1)
      : margin >= height && shown.every(card => card.bottom <= bounds.top || card.right <= bounds.left || card.left >= bounds.right));
    return { clear, place, margin, padding, height, roles, viewport: [innerWidth, innerHeight],
      panel: bounds?.toJSON(), stage: stageBounds?.toJSON(), cards: shown.map(card => card.toJSON()) };
  })()`;
}

// checkCollapseEndsAgentsHeader fails when the open Agents panel's Collapse
// control does not end its header row, so it stays under the pointer whether
// or not a count or Models shows after the tabs.
async function checkCollapseEndsAgentsHeader(tab, stage) {
  const at = await evaluate(tab, `(() => {
    const header = document.querySelector('#highbay-agents[data-state="open"] .ui-dock-header');
    const close = header?.querySelector("#highbay-dock-close");
    if (!header || !close || header.getClientRects().length === 0) return null;
    return { end: header.getBoundingClientRect().right - parseFloat(getComputedStyle(header).paddingInlineEnd),
      collapse: close.getBoundingClientRect().right, status: header.querySelector(".ui-dock-status")?.textContent ?? null };
  })()`);
  if (at !== null && Math.abs(at.end - at.collapse) > 1) {
    throw new Error(`${stage}: Collapse does not end the Agents header row: ${JSON.stringify(at)}`);
  }
}

// Section actions should share the row with the content they open. Check the
// rendered width of the link's wrapper so an inline link in its own row fails too.
// The walk and the row comparison follow the boxes the page lays out: an element
// with display: contents has no box, so its children are laid out, and compared,
// as children of its nearest ancestor that has one. Only visible elements and
// visible text count as content beside the link.
async function checkStageLinkRows(tab, stage) {
  const detached = await evaluate(tab, `(() => {
    const visible = element => {
      const bounds = element.getBoundingClientRect();
      return bounds.width > 2 && bounds.height > 2 && getComputedStyle(element).visibility !== "hidden";
    };
    const boxless = node => node.nodeType === Node.ELEMENT_NODE && getComputedStyle(node).display === "contents";
    const layoutParent = (node, section) => {
      let parent = node.parentElement;
      while (parent !== section && boxless(parent)) parent = parent.parentElement;
      return parent;
    };
    const layoutChildren = element => Array.from(element.childNodes).flatMap(node =>
      boxless(node) ? layoutChildren(node) : [node]);
    // shownBox returns the box of a visible element or of visible text, else null.
    const shownBox = node => {
      if (node.nodeType === Node.ELEMENT_NODE) return visible(node) ? node.getBoundingClientRect() : null;
      if (node.nodeType !== Node.TEXT_NODE || !node.textContent.trim() ||
        getComputedStyle(node.parentElement).visibility === "hidden") return null;
      const range = document.createRange();
      range.selectNodeContents(node);
      const bounds = range.getBoundingClientRect();
      return bounds.width > 0 && bounds.height > 0 ? bounds : null;
    };
    const peerBoxes = (parent, row) => layoutChildren(parent).flatMap(node => {
      const bounds = node === row ? null : shownBox(node);
      return bounds === null ? [] : [bounds];
    });
    const problems = [];
    for (const section of document.querySelectorAll("main")) {
      for (const action of section.querySelectorAll("a.workspace-link, button.ui-link-button")) {
        if (!visible(action) || action.closest("h1, h2, h3, h4, h5, h6, li, dl, table, nav, [role=tablist], .section-heading")) continue;
        let row = action;
        let parent = layoutParent(row, section);
        let peers = peerBoxes(parent, row);
        while (parent !== section && peers.length === 0) {
          row = parent;
          parent = layoutParent(row, section);
          peers = peerBoxes(parent, row);
        }
        const bounds = row.getBoundingClientRect();
        const style = getComputedStyle(parent);
        const width = parent.clientWidth - parseFloat(style.paddingLeft) - parseFloat(style.paddingRight);
        const sharesRow = peers.some(other => other.top < bounds.bottom - 1 && bounds.top < other.bottom - 1);
        if (!sharesRow && bounds.width >= width - 2) problems.push(action.textContent.trim());
      }
    }
    return problems;
  })()`);
  if (detached.length > 0) throw new Error(`${stage} has links sitting on their own full-width row: ${detached.join(", ")}`);
}

// checkMergeReviewLayout keeps paths, status, and version controls inside the pane's scrollport.
async function checkMergeReviewLayout(tab, stage) {
  const problems = await evaluate(tab, `(() => {
    const pane = document.querySelector('main[data-view="verdict"] [data-detail-pane]');
    const body = pane?.querySelector('.dp-body');
    if (!body) return ['missing comparison pane'];
    const bounds = pane.getBoundingClientRect();
    const bodyBounds = body.getBoundingClientRect();
    const failures = [];
    if (bounds.left < -1 || bounds.right > innerWidth + 1 || bounds.height <= 0) {
      failures.push('comparison pane outside the viewport');
    }
    if (body.scrollWidth > body.clientWidth + 1) failures.push('comparison body scrolls horizontally');
    for (const control of body.querySelectorAll('button, input')) {
      const rect = control.getBoundingClientRect();
      if (rect.width > 0 && (rect.left < bodyBounds.left - 1 || rect.right > bodyBounds.right + 1)) {
        failures.push(control.getAttribute('aria-label') ?? control.textContent.trim());
      }
    }
    for (const disabled of body.querySelectorAll('.file-review-pager button[aria-disabled="true"]')) {
      if (disabled.getBoundingClientRect().width > 0 && getComputedStyle(disabled).cursor !== 'not-allowed') {
        failures.push(disabled.textContent.trim() + ' appears available');
      }
    }
    for (const row of body.querySelectorAll('.file-review-row')) {
      const nameEl = row.querySelector('.file-review-name');
      const name = nameEl.getBoundingClientRect();
      if (name.width === 0 && name.height === 0) continue;
      const parent = row.querySelector('button .file-review-parent')?.getBoundingClientRect();
      const folder = row.querySelector('.file-review-folder')?.getBoundingClientRect();
      const kindEl = row.querySelector('.file-review-kind');
      const kind = kindEl?.getBoundingClientRect();
      const lineHeight = parseFloat(getComputedStyle(nameEl).lineHeight) || 20;
      const belowName = kind && kind.top >= Math.max(name.bottom, parent?.bottom ?? 0) - 1;
      const besideName = kind && !belowName;
      const overlapsKind = besideName && Math.max(name.right, parent?.right ?? 0) > kind.left + 1;
      const crushedBeside = besideName && name.height > lineHeight * 1.6 && name.width < Math.min(bodyBounds.width * 0.45, 160);
      const detailBeside = Boolean(row.querySelector('[data-file-detail]')) && besideName;
      if (name.left < bodyBounds.left - 1 || name.right > bodyBounds.right + 1 ||
          (folder && (folder.bottom > name.top + 1 || folder.left < bodyBounds.left - 1 ||
            folder.right > bodyBounds.right + 1)) ||
          (parent && (parent.top < name.bottom - 1 || parent.left < bodyBounds.left - 1 ||
            parent.right > bodyBounds.right + 1)) ||
          (kind && (kind.left < bodyBounds.left - 1 || kind.right > bodyBounds.right + 1)) ||
          overlapsKind || crushedBeside || detailBeside) {
        failures.push(row.querySelector('button')?.getAttribute('aria-label') ?? nameEl.textContent.trim());
      }
    }
    return failures;
  })()`);
  if (problems.length > 0) throw new Error(`${stage} does not fit the file review: ${problems.join(', ')}`);
}

// checkBuildWorkerTerminal follows the stage action to the assigned worker's terminal.
async function checkBuildWorkerTerminal(tab, row, role, capture) {
  const action = `Array.from(document.querySelector('[data-build-row="${row}"]')?.querySelectorAll("button") ?? [])
    .find(button => button.textContent.trim() === "Open terminal")`;
  if ((await until(tab, `Boolean(${action})`)).timed_out) throw new Error(`${role} has no Open terminal action`);
  await evaluate(tab, `(${action}).click()`);
  const terminal = await until(tab, `(() => {
    const pane = document.querySelector('#highbay-agents[data-terminal] .workspace-terminal');
    return pane?.getAttribute("aria-label") === ${JSON.stringify(role + " terminal")} &&
      pane.querySelector(".xterm-rows")?.textContent.includes("Highbay scripted agent");
  })()`);
  if (terminal.timed_out) throw new Error(`${role} did not show its terminal output in Agents`);
  if (tab.terminalLineRequests !== 0) throw new Error("Build requested an inline terminal line");
  if (capture) {
    await waitForFiniteAnimations(tab, 'document.getElementById("highbay-agents").getAnimations({ subtree: true })',
      `${role} terminal opening`);
    await capturePNG(tab, capture);
  }
  await evaluate(tab, 'document.getElementById("highbay-terminal-back").click()');
  if ((await until(tab, 'document.querySelector("#highbay-agents[data-terminal]") === null')).timed_out) {
    throw new Error(`All agents did not close the ${role} terminal`);
  }
  await closeAgentsDock(tab);
}

// checkBuildActivityControls opens Build without a saved disclosure preference,
// then checks desktop dismissal and phone selection in the separate reader.
async function checkBuildActivityControls(tab, origin, viewports, theme, captureDir) {
  const { dt } = tab;
  const { browserContextId } = await dt.send("Target.createBrowserContext", { disposeOnDetach: true });
  const reader = await openTab(dt, browserContextId);
  const geometry = stageActivityGeometry("main .build-detail, main .build-agreement-card");
  const disclosure = 'document.querySelector(".activity-panel-header button[aria-expanded]")';
  const resting = `(() => {
    const result = ${geometry};
    return result.roles.includes("Architect") && result.clear &&
      (${disclosure})?.getAttribute("aria-expanded") === "false";
  })()`;
  try {
    await dt.send("Target.activateTarget", { targetId: reader.targetId });
    await setViewportAndTheme(reader, viewports[0], theme);
    const { url } = await uxRequest(origin, "POST", "/__ux/link");
    const link = new URL(url);
    link.search = await evaluate(tab, "location.search");
    await navigate(reader, link.href);
    await waitForRenderedVersion(reader, origin, "Build with background Architect activity");
    await evaluate(reader, 'document.getElementById("build-tab-service:catalog")?.click()');
    const clear = await until(reader, `document.querySelector('[data-build-row="service:catalog"] [aria-label="Builder checklist"]') !== null && ${resting}`);
    if (captureDir) await capturePNG(reader, path.join(captureDir, "build-turn-pause", "build-with-background-work.png"));
    if (clear.timed_out) {
      throw new Error(`Resting Activity covered the Build cards: ${JSON.stringify(await evaluate(reader, geometry))}`);
    }
    await openActivityWithPointer(reader);
    const selectedTab = `document.querySelector('#highbay-agents [role="tab"][aria-selected="true"]')`;
    if ((await until(reader, `(${selectedTab}) === document.activeElement && !(${selectedTab}).matches(":focus-visible")`)).timed_out) {
      throw new Error("Activity showed a keyboard focus ring after a pointer open");
    }
    const opened = await until(reader, 'document.querySelector(".activity-panel-details:not([hidden]) .activity-panel-actions button") !== null');
    if (opened.timed_out) throw new Error("the Architect's background activity did not expand");
    const room = (place) => `(() => {
      const result = ${geometry};
      const panel = document.getElementById("highbay-agents");
      const action = panel?.querySelector(".activity-panel-actions button");
      return result.clear && result.place === "${place}" && result.roles.includes("Architect") &&
        (result.place === "right" || panel.offsetHeight < 300) &&
        action?.getBoundingClientRect().bottom <= panel.getBoundingClientRect().bottom;
    })()`;
    for (const [viewport, place] of [[viewports[0], "right"], [{ name: "laptop", width: 1280, height: 820 }, "bottom"], [viewports[0], "right"]]) {
      await setViewportAndTheme(reader, viewport, theme);
      if ((await until(reader, room(place))).timed_out) {
        throw new Error(`Build did not keep a separate stage scrollport ${place === "right" ? "beside" : "above"} the Activity card at ${viewport.width}px: ${JSON.stringify(await evaluate(reader, geometry))}`);
      }
    }
    await evaluate(reader, `(() => {
      const action = document.querySelector(".activity-panel-details:not([hidden]) .activity-panel-actions button");
      action.focus();
      action.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    })()`);
    const closed = await until(reader, `${resting} && document.activeElement === (${disclosure})`);
    if (closed.timed_out) throw new Error("Escape did not collapse Activity and return focus to its disclosure");
    const enter = { key: "Enter", code: "Enter", windowsVirtualKeyCode: 13 };
    await dt.send("Input.dispatchKeyEvent", { ...enter, type: "keyDown", text: "\r", unmodifiedText: "\r" }, reader.sessionId);
    await dt.send("Input.dispatchKeyEvent", { ...enter, type: "keyUp" }, reader.sessionId);
    if ((await until(reader, `(${selectedTab}) === document.activeElement && (${selectedTab}).matches(":focus-visible")`)).timed_out) {
      const focus = await evaluate(reader, `({ tab: (${selectedTab})?.textContent.trim(),
        active: document.activeElement?.id || document.activeElement?.getAttribute("role"),
        focusVisible: document.activeElement?.matches(":focus-visible") })`);
      throw new Error(`Activity did not show the keyboard focus ring after Enter: ${JSON.stringify(focus)}`);
    }
    await setQuestionActivity(reader, false);
    await checkBuildWorkerTerminal(reader, "service:catalog", "Builder · catalog",
      captureDir && path.join(captureDir, "build-turn-pause", "builder-terminal-desktop.png"));
    const phone = viewports.find(viewport => viewport.mobile);
    await setViewportAndTheme(reader, phone, theme);
    const headline = await until(reader, `(() => {
      const line = document.querySelector(".activity-panel-line");
      const phrase = "Reviewing pickup questions";
      if (line?.querySelector("strong")?.textContent !== "Architect") return false;
      const words = Array.from(line.childNodes).find(node => node.nodeType === Node.TEXT_NODE && node.textContent.includes(phrase));
      if (words === undefined) return false;
      const start = words.textContent.indexOf(phrase);
      const range = document.createRange();
      range.setStart(words, start);
      range.setEnd(words, start + phrase.length);
      return range.getBoundingClientRect().right <= line.getBoundingClientRect().right;
    })()`);
    if (headline.timed_out) throw new Error("the Architect and the start of the current step must fit in phone Activity");
    if (captureDir) await capturePNG(reader, path.join(captureDir, "build-turn-pause", "phone-activity-headline.png"));
    await setQuestionActivity(reader, true);
    const selected = await until(reader, `(() => {
      const row = document.getElementById("build-tab-tests");
      if (!row) return false;
      if (row.getAttribute("aria-selected") !== "true") row.click();
      const heading = document.activeElement;
      if (!heading?.matches('[data-build-row="tests"] h2')) return false;
      const bounds = heading.getBoundingClientRect();
      return heading.contains(document.elementFromPoint(bounds.x + bounds.width / 2, bounds.y + bounds.height / 2)) &&
        document.querySelector("#highbay-agents[data-state=open][data-tab=activity]") === null;
    })()`);
    if (selected.timed_out) throw new Error("a phone tap must focus the visible Build detail heading and clear the expanded shelf");
    if (captureDir) await capturePNG(reader, path.join(captureDir, "build-turn-pause", "phone-selected-tests.png"));
    await checkBuildWorkerTerminal(reader, "tests", "Tester",
      captureDir && path.join(captureDir, "build-turn-pause", "tester-terminal-phone.png"));
  } finally {
    await closeTab(reader);
    await dt.send("Target.disposeBrowserContext", { browserContextId });
    await dt.send("Target.activateTarget", { targetId: tab.targetId });
  }
}

// checkQuestionArrival checks both the first frame and the reachable answer controls.
async function checkQuestionArrival(tab, label, expanded) {
  const firstFrame = await until(tab, "window.__questionArrival !== null");
  if (firstFrame.timed_out) throw new Error(`answer-receipt: ${label} did not show a new question`);
  const first = await evaluate(tab, "window.__questionArrival");
  const actual = first.expanded;
  const saved = await evaluate(tab, 'localStorage.getItem("highbay.activity-panel")');
  const inline = actual === "missing" && (!expanded || saved === "open");
  if (actual !== String(expanded) && !inline) {
    throw new Error(`answer-receipt: ${label} first frame expected Activity expanded=${expanded}, got ${JSON.stringify(first)}`);
  }
  if (expanded) return;
  const obstruction = await evaluate(tab, `(() => {
    const option = document.querySelector(".ui-question-pick:not(:disabled)");
    option.scrollIntoView({ block: "center", behavior: "instant" });
    const bounds = option.getBoundingClientRect();
    const shelf = document.querySelector(".workspace-activity-panel")?.getBoundingClientRect();
    if (bounds.top < 0 || bounds.bottom > (shelf?.top ?? innerHeight) + 1) {
      return "the first answer is outside the visible space above Activity";
    }
    const hit = document.elementFromPoint(bounds.x + bounds.width / 2, bounds.y + bounds.height / 2);
    if (option.contains(hit)) return null;
    const blocker = hit?.closest("[id]") ?? hit;
    return "the first answer's center hit " +
      (blocker === null ? "no element" : (blocker.id ? "#" + blocker.id : blocker.tagName));
  })()`);
  if (obstruction !== null) throw new Error(`answer-receipt: ${label}: ${obstruction}`);
}

// exerciseInspectionQuestion shares an intentionally selected passage from a saved proposal.
async function exerciseInspectionQuestion(tab, proposalURL, viewports, themes, captureDir) {
  const doc = new URL(proposalURL);
  const revision = doc.searchParams.get("revision");
  doc.search = new URLSearchParams({ change: doc.searchParams.get("change"), revision, view: "document", file: "docs/design/reservation-pickup.md" });
  await setViewportAndTheme(tab, viewports[0], themes[0]);
  await navigate(tab, doc.href);
  const paragraphs = "document.querySelectorAll('.doc-paper [data-document-paragraph]')";
  const ready = await until(tab, `${paragraphs}.length === 2 && document.querySelector('.doc-outline a') !== null`);
  if (ready.timed_out) throw new Error("The proposal's two authored pickup paragraphs did not open");
  await evaluate(tab, `(() => {
    const first = (${paragraphs})[0];
    const control = document.querySelector('.doc-outline a');
    window.getSelection().setBaseAndExtent(first, 0, control, control.childNodes.length);
  })()`);
  const recovery = await until(tab, `document.querySelector('.document-selection-notice')?.textContent.includes('Select only authored design text') &&
    document.querySelector('.document-question button') === null`);
  if (recovery.timed_out) throw new Error("Crossing into a navigation control did not explain how to select a passage");

  const passage = await evaluate(tab, `(() => {
    const [first, last] = ${paragraphs};
    const selected = window.getSelection();
    selected.setBaseAndExtent(last, last.childNodes.length, first, 0);
    return selected.toString();
  })()`);
  if (!passage.includes("Members collect a hold") || !passage.includes("The label `@all` & the pickup date")) {
    throw new Error("The selection did not span both authored paragraphs");
  }
  const ask = await until(tab, "document.querySelector('.document-question button')?.textContent === 'Ask Architect'");
  if (ask.timed_out) throw new Error("Reselecting authored text did not restore Ask Architect");
  await evaluate(tab, "document.querySelector('.document-question button').click()");
  const modal = "document.querySelector('#workspace-design-note[open]')";
  const preview = await until(tab, `${modal}?.querySelector('figure blockquote')?.textContent === ${JSON.stringify(passage)} &&
    ${modal}?.querySelector('figcaption')?.textContent.trim() === 'Selected passage, included with your message' &&
    (${modal}?.querySelector('textarea')?.getAttribute('aria-describedby') ?? '').split(' ')
      .map(id => document.getElementById(id)?.textContent.trim()).join(' | ') ===
      'Notify Architect and anyone you @mention. Everyone in Project channel can read your message. | Selected passage, included with your message'`);
  if (preview.timed_out) throw new Error("The send dialog did not show exactly what it shares and where");
  const phone = viewports.filter(viewport => viewport.mobile).at(-1) ?? viewports[0];
  await setViewportAndTheme(tab, phone, themes[0]);
  const inputVisible = await evaluate(tab, `(() => {
    const body = ${modal}.querySelector('.highbay-modal-body').getBoundingClientRect();
    const input = ${modal}.querySelector('textarea').getBoundingClientRect();
    return input.height > 0 && input.top >= body.top && input.bottom <= body.bottom + 1;
  })()`);
  if (!inputVisible) throw new Error("The long passage hid the question editor on the phone");
  if (captureDir) {
    for (const viewport of viewports) {
      for (const theme of themes) {
        await setViewportAndTheme(tab, viewport, theme);
        await capturePNG(tab, path.join(captureDir, "answer-receipt", `inspection-question-${viewport.name}-${theme}.png`));
      }
    }
  }
  const question = "Which pickup obligation applies after a retry?\n".repeat(80).slice(0, 3000);
  await evaluate(tab, `${modal}.querySelector('textarea').focus()`);
  await tab.dt.send("Input.insertText", { text: question }, tab.sessionId);
  const postedRequest = tab.dt.waitForEvent(event => event.sessionId === tab.sessionId &&
    event.method === "Network.requestWillBeSent" && event.params.request.method === "POST" &&
    new URL(event.params.request.url).pathname === "/team/messages", "sending the inspection question");
  await evaluate(tab, `${modal}.querySelector('button[type=submit]').click()`);
  const { requestId } = (await postedRequest).params;
  const { postData } = await tab.dt.send("Network.getRequestPostData", { requestId }, tab.sessionId);
  const { text, context } = JSON.parse(postData);
  if (text !== question || context.type !== "design_note" || context.value.quotation !== passage) {
    throw new Error("The send did not preserve the complete question and selected passage separately");
  }
  const reference = new URL(context.value.reference.slice("Design document: ".length), doc.origin);
  if (reference.searchParams.get("revision") !== revision || reference.searchParams.get("version") !== "saved" ||
      reference.searchParams.get("file") !== doc.searchParams.get("file") ||
      reference.searchParams.get("section") !== "pickup-instructions") {
    throw new Error("The inspection question did not retain the exact saved document section");
  }
  const sent = await until(tab, "document.querySelector('#highbay-workspace-status')?.textContent === 'Question sent to the Architect.'");
  if (sent.timed_out) throw new Error("Project channel did not accept the complete inspection question");
  const { body } = await tab.dt.send("Network.getResponseBody", { requestId }, tab.sessionId);
  const message = JSON.parse(body);
  if (message.mentions.length !== 1 || message.mentions[0].role !== "guide" || message.text.includes("@all")) {
    throw new Error("The selected passage routed the question to another role");
  }
  return reference.href;
}

// openWithoutOverlay checks the old surface has left on the first frame of a handoff.
async function openWithoutOverlay(tab, action, overlay, failure) {
  const remained = await evaluate(tab, `new Promise(resolve => {
    const outgoing = document.querySelector(${JSON.stringify(overlay)});
    ${action};
    requestAnimationFrame(() => resolve(outgoing.isConnected));
  })`);
  if (remained) throw new Error(failure);
}

// openNeedsYouQuestion follows the first Decision link in Needs you and checks
// that the tray leaves before the browser can draw over the destination.
async function openNeedsYouQuestion(tab) {
  await evaluate(tab, 'document.querySelector("#highbay-needs-you-toggle").click()');
  const link = 'document.querySelector("#highbay-needs-you-tray a[href*=decision]")';
  const ready = await until(tab, `Boolean(${link})`);
  if (ready.timed_out) throw new Error("the Needs you question link did not render");
  await openWithoutOverlay(tab, `${link}.click()`, "#highbay-needs-you-tray",
    "Needs you stayed over the destination after opening a question");
}

// checkBuildQuestionReentry returns to the exact question from its own Build.
// The Build has a change address, but shows the accepted design's work.
async function checkBuildQuestionReentry(tab, changeID, viewports, themes, captureDir) {
  const phones = withCompactPhoneViewport(viewports).filter(({ width, height }) =>
    width === 390 && (height === 844 || height === 667));
  for (const phone of phones) {
    await setViewportAndTheme(tab, phone, phone.height === 667 ? themes.at(-1) : themes[0]);
    await setQuestionActivity(tab, true, true);
    await armQuestionArrival(tab);
    await openNeedsYouQuestion(tab);
    await checkQuestionArrival(tab, `first Build question at ${phone.height}px`, false);
    const identity = await evaluate(tab, 'document.querySelector("[data-activity-question]").dataset.activityQuestion');
    await evaluate(tab, 'Array.from(document.querySelectorAll(".workspace-journey a")).find(a => a.textContent.trim() === "Build").click()');
    const build = await until(tab, `document.querySelector("main[data-view=build]") !== null &&
      location.search === "?change=" + encodeURIComponent(${JSON.stringify(changeID)})`);
    if (build.timed_out) throw new Error("the question's single-change Build did not open");
    await setQuestionActivity(tab, true, true);
    await armQuestionArrival(tab);
    await openNeedsYouQuestion(tab);
    await checkQuestionArrival(tab, `return from the same Build at ${phone.height}px`, false);
    const returned = await evaluate(tab, 'document.querySelector("[data-activity-question]").dataset.activityQuestion');
    if (returned !== identity) throw new Error("Needs you returned to a different question");
    if (captureDir) await capturePNG(tab, path.join(captureDir, "build-turn-pause", `question-return-${phone.height}.png`));
    await evaluate(tab, 'Array.from(document.querySelectorAll(".workspace-journey a")).find(a => a.textContent.trim() === "Build").click()');
    const reopened = await until(tab, 'document.querySelector("main[data-view=build]") !== null');
    if (reopened.timed_out) throw new Error("the Build did not reopen after reading its question");
  }
  await setViewportAndTheme(tab, viewports[0], themes[0]);
}

// The open Agents panel leaves Work and Design in place below the stage. From
// 1360 px it takes its width from the right: the stage's side margins go
// first, then the stage narrows, centered in the space left of the panel. At
// 1440 the full-width stage narrows in place; at 1920 the 1520 px stage loses
// its 200 px margins and 40 px of width. The stage's first heading in view stays
// on screen and uncovered when the panel opens and again when it closes.
// Moving the Architect into Design takes its row out of Activity without
// resizing the panel.
async function checkStageBesideAgentsPanel(tab, viewports, themes, captureDir) {
  const stageGeometry = `(() => {
    const stage = document.querySelector("#highbay-workspace-view > main");
    const panel = document.querySelector("#highbay-agents[data-state=open], .workspace-activity-panel[data-expanded=true]");
    const main = stage.getBoundingClientRect();
    const agents = panel?.getBoundingClientRect();
    return {
      x: main.x, width: main.width, right: main.right, bottom: main.bottom,
      panelTop: agents?.top, panelLeft: agents?.left, panelBottom: agents?.bottom,
      panelWidth: agents?.width, panelHeight: agents?.height,
      atRight: panel !== null && getComputedStyle(panel).getPropertyValue("--dock-place").trim() === "right",
      workspaceLeft: document.getElementById("highbay-workspace-view").getBoundingClientRect().left,
      workspaceWidth: document.getElementById("highbay-workspace-view").getBoundingClientRect().width,
    };
  })()`;
  // readingAnchor reports the stage heading named text, or else the first one
  // in view, and whether a person can see it: inside the window and not under
  // the bar or the panel.
  const readingAnchor = (text = null) => `(() => {
    const headings = Array.from(document.querySelectorAll("#highbay-workspace-view > main :is(h1, h2)"))
      .filter(heading => heading.getClientRects().length > 0);
    const inView = heading => {
      const bounds = heading.getBoundingClientRect();
      return bounds.top >= 0 && bounds.bottom <= innerHeight;
    };
    const wanted = ${JSON.stringify(text)};
    const heading = wanted === null ? headings.find(inView) : headings.find(h => h.textContent.trim() === wanted);
    if (!heading) return null;
    const bounds = heading.getBoundingClientRect();
    const hit = document.elementFromPoint(bounds.left + Math.min(bounds.width, 40) / 2, bounds.top + bounds.height / 2);
    return {
      text: heading.textContent.trim(), left: Math.round(bounds.left), top: Math.round(bounds.top),
      visible: inView(heading) && heading.contains(hit),
    };
  })()`;
  const desktopSizes = viewports.filter(({ width }) => width === 1280 || width === 1440 || width === 1920);
  async function checkStage(stage) {
    for (const theme of themes) {
      for (const viewport of desktopSizes) {
        const label = `${stage}-${viewport.name}-${theme}`;
        await setViewportAndTheme(tab, viewport, theme);
        await setQuestionActivity(tab, false);
        await waitForFiniteAnimations(tab, "document.getAnimations()", `Collapsed Agents on ${label}`);
        const closed = await evaluate(tab, stageGeometry);
        const anchor = await evaluate(tab, readingAnchor());
        if (anchor === null) throw new Error(`No stage heading was in view before Agents opened on ${label}`);
        await openActivityWithPointer(tab);
        await waitForFiniteAnimations(tab, "document.getAnimations()", `Open Agents on ${label}`);
        const opened = await evaluate(tab, stageGeometry);
        const anchorOpened = await evaluate(tab, readingAnchor(anchor.text));
        if (!anchorOpened?.visible) {
          throw new Error(`Opening Agents hid the stage heading on ${label}: ${JSON.stringify({ anchor, anchorOpened, opened })}`);
        }
        if (opened.atRight !== viewport.width >= 1360) {
          throw new Error(`Agents opened at the ${opened.atRight ? "right" : "bottom"} on ${label}: ${JSON.stringify(opened)}`);
        }
        // The closed stage is at its maximum width whenever the window is wider
        // than that, and at least as wide as the room beside the panel otherwise.
        const room = opened.workspaceWidth - (opened.atRight ? opened.panelWidth : 0);
        const width = Math.min(closed.width, room);
        const x = opened.atRight ? opened.workspaceLeft + (room - width) / 2 : closed.x;
        if (Math.abs(opened.x - x) > 1 || Math.abs(opened.width - width) > 1) {
          throw new Error(`Opening Agents did not leave the stage centered in the space beside it on ${label}: ${JSON.stringify({ closed, opened })}`);
        }
        if (opened.atRight) {
          if (opened.right > opened.panelLeft + 1 || Math.abs(opened.panelBottom - viewport.height) > 1 ||
              Math.abs(opened.panelWidth - 440) > 1) {
            throw new Error(`Agents did not sit beside the stage for the window's height on ${label}: ${JSON.stringify(opened)}`);
          }
        } else if (opened.bottom > opened.panelTop + 1 || Math.abs(opened.panelWidth - opened.workspaceWidth) > 1 ||
            opened.panelHeight <= 0 || opened.panelHeight > 301) {
          throw new Error(`Agents did not leave a full-width stage above the content-sized panel on ${label}: ${JSON.stringify(opened)}`);
        }
        if (captureDir) await capturePNG(tab, path.join(captureDir, "answer-receipt", `activity-${label}.png`));
        await setQuestionActivity(tab, false);
        await waitForFiniteAnimations(tab, "document.getAnimations()", `Closed Agents on ${label}`);
        const reclosed = await evaluate(tab, stageGeometry);
        const anchorClosed = await evaluate(tab, readingAnchor(anchor.text));
        if (Math.abs(reclosed.x - closed.x) > 1 || Math.abs(reclosed.width - closed.width) > 1 || !anchorClosed?.visible) {
          throw new Error(`Closing Agents did not restore the stage with its heading in view on ${label}: ${JSON.stringify({ closed, reclosed, anchor, anchorClosed })}`);
        }
        // Leave Agents open, as the person last had it.
        await openActivityWithPointer(tab);
        await waitForFiniteAnimations(tab, "document.getAnimations()", `Reopened Agents on ${label}`);
      }
    }
  }

  async function checkDesignOwnership() {
    const inline = await until(tab, `(() => {
      const roles = document.querySelectorAll(".activity-panel-role-title");
      return roles.length === 1 && roles[0].textContent.includes("Skeptic") &&
        document.querySelector("main .architect-work")?.textContent.includes("Trace how reservations expire");
    })()`);
    if (inline.timed_out) {
      const state = await evaluate(tab, `(() => ({
        view: document.querySelector("main")?.dataset.view,
        width: innerWidth,
        stage: document.querySelector("main .architect-work")?.textContent,
        heading: document.querySelector("main h1")?.textContent,
        dock: document.querySelector("#highbay-agents")?.dataset.tab,
        disclosure: localStorage.getItem("highbay.activity-panel"),
        cards: Array.from(document.querySelectorAll("#highbay-agents .activity-panel-role"), card => ({
          title: card.querySelector(".activity-panel-role-title")?.textContent,
          status: card.dataset.status,
          words: card.querySelector(".activity-panel-state")?.textContent,
        })),
      }))()`);
      if (captureDir) await capturePNG(tab, path.join(captureDir, "answer-receipt", "activity-design-ownership-failed.png"));
      throw new Error(`Design did not move the Architect into the stage beside the Skeptic: ${JSON.stringify(state)}`);
    }
    const duplicateDoc = await evaluate(tab, `document.querySelector('nav[aria-label="Design details"]')?.textContent.includes("Design doc") === true`);
    if (duplicateDoc) throw new Error("Design duplicated the Design doc tab");
  }

  await checkDesignOwnership();
  await evaluate(tab, 'document.querySelector(".workspace-where > a").click()');
  const work = await until(tab, 'document.querySelector("main[data-view=project]") !== null');
  if (work.timed_out) throw new Error("Agents panel: could not return to Work");
  const workRoles = await until(tab, 'document.querySelectorAll(".activity-panel-role").length === 2');
  if (workRoles.timed_out) throw new Error("Agents did not show the Architect and Skeptic on Work");
  const before = await evaluate(tab, stageGeometry);
  const link = `Array.from(document.querySelectorAll(".project-band a")).find(link => link.textContent.includes("Question open"))`;
  const proposal = await until(tab, `Boolean(${link})`);
  if (proposal.timed_out) throw new Error("Agents panel: the proposal link did not render");
  await evaluate(tab, `${link}.click()`);
  await checkDesignOwnership();
  const after = await evaluate(tab, stageGeometry);
  if (before.panelHeight === undefined || after.panelHeight === undefined || Math.abs(after.panelHeight - before.panelHeight) > 1) {
    throw new Error(`Moving the Architect into Design resized Activity: ${JSON.stringify({ before, after })}`);
  }
  await checkStage("design");
  await evaluate(tab, 'document.querySelector(".workspace-where > a").click()');
  const returned = await until(tab, 'document.querySelector("main[data-view=project]") !== null');
  if (returned.timed_out) throw new Error("Agents panel: could not reopen Work");
  await checkStage("work");
  await evaluate(tab, `${link}.click()`);
}

// checkPhoneQuestionEntries publishes once to independent readers, then follows
// the two visible links while each phone reader starts with Activity expanded.
async function checkPhoneQuestionEntries(tab, dt, origin, state, viewports, themes, captureDir) {
  const phoneSizes = withCompactPhoneViewport(viewports).filter(({ width, height }) =>
    width === 390 && (height === 844 || height === 667));
  const phones = [];
  const activate = reader => dt.send("Target.activateTarget", { targetId: reader.targetId });
  const brief = address => {
    const url = new URL(address);
    url.searchParams.set("change", state.change_id);
    return url.href;
  };
  const prepare = async (reader, url) => {
    await activate(reader);
    const selected = new URL(url);
    const project = new URL(selected);
    project.searchParams.delete("change");
    await navigate(reader, project.href);
    await waitForRenderedVersion(reader, origin, "the project while the Architect works");
    await setQuestionActivity(reader, true);
    selected.hash = "";
    await navigate(reader, selected.href);
    await waitForRenderedVersion(reader, origin, "the saved brief before the proposal");
    const ready = await until(reader, 'document.querySelector("main[data-view=brief]") !== null');
    if (ready.timed_out) throw new Error("answer-receipt: the saved brief did not open");
    // The Agents box stays quiet: the stage already shows this Architect's work.
    const inline = await until(reader, `document.querySelector(".architect-work")?.textContent.includes("Trace how reservations expire") &&
      document.querySelector(".workspace-activity-panel:not([data-quiet])") === null`);
    if (inline.timed_out) throw new Error("answer-receipt: the saved request must contain only its own Architect's progress");
    await armQuestionArrival(reader);
  };
  try {
    for (const viewport of phoneSizes) {
      const { browserContextId } = await dt.send("Target.createBrowserContext", { disposeOnDetach: true });
      const entry = { browserContextId, viewport };
      phones.push(entry);
      entry.reader = await openTab(dt, browserContextId);
      await activate(entry.reader);
      await setViewportAndTheme(entry.reader, viewport, viewport.height === 667 ? themes.at(-1) : themes[0]);
      const { url } = await uxRequest(origin, "POST", "/__ux/link");
      await prepare(entry.reader, brief(url));
    }
    await prepare(tab, brief(origin + "/views"));
    const started = await evaluate(tab, `(() => {
      const start = Array.from(document.querySelectorAll("main .brief-delivery button"))
        .find(button => button.textContent.trim() === "Start designing" && !button.disabled);
      if (!start) return false;
      start.click();
      return true;
    })()`);
    if (!started) throw new Error("answer-receipt: the saved request did not offer to start design");
    await checkDesignCheckOnBrief(tab, origin, captureDir);
    await checkQuestionArrival(tab, "live publication on desktop", true);
    let desktopFailure;
    try {
      await checkStageBesideAgentsPanel(tab, viewports, themes, captureDir);
    } catch (error) {
      desktopFailure = error;
      console.error(error.message);
    }
    await setViewportAndTheme(tab, viewports[0], themes[0]);
    const proposal = await advanceStep(origin, "answer-receipt/proposal-with-choices");
    await waitForRenderedVersion(tab, origin, "the reviewed proposal");
    const reviewAction = 'Array.from(document.querySelectorAll("main button")).find(button => button.textContent.trim() === "2 review findings")';
    // The scripted Skeptic recorded a checked finding and a kept
    // dissent on this proposal; open its review record beside the
    // focused question, check where it sits, and capture the pane at
    // every size and theme when captures are on.
    const reviewOffered = await until(tab, `Boolean(${reviewAction})`);
    if (reviewOffered.timed_out) throw new Error("answer-receipt: the proposal header did not offer both saved findings");
    await evaluate(tab, `${reviewAction}.click(), true`);
    if ((await until(tab, "document.querySelector('.dp') !== null")).timed_out) {
      throw new Error("answer-receipt: the review pane did not open beside the proposal");
    }
    if ((await evaluate(tab, "document.querySelectorAll('dialog[open]').length")) !== 0) {
      throw new Error("answer-receipt: a modal dialog opened instead of the rail pane");
    }
    if ((await until(tab, "document.activeElement?.tagName === 'H2' && document.activeElement.closest('.dp') !== null")).timed_out) {
      throw new Error("answer-receipt: opening the review pane did not move focus to its heading");
    }
    // At 1360 px and wider the open Agents panel docks at the stage's
    // right. The rail pane belongs to the stage, so it ends beside the
    // panel and both stay readable.
    const railBeside = `(() => {
      const pane = document.querySelector('.dp[data-place="rail"]')?.getBoundingClientRect();
      const dock = document.getElementById("highbay-agents");
      const panel = dock?.getBoundingClientRect();
      return { open: dock?.dataset.state === "open" && (panel?.width ?? 0) > 0,
        paneLeft: pane?.left, paneRight: pane?.right, panelLeft: panel?.left };
    })()`;
    for (const viewport of viewports.filter((entry) => entry.width >= 1360)) {
      await setViewportAndTheme(tab, viewport, themes[0]);
      const beside = await until(tab, `(() => {
        const at = ${railBeside};
        return at.open && at.paneRight <= at.panelLeft + 1 && at.paneRight - at.paneLeft >= 320;
      })()`);
      if (beside.timed_out) {
        throw new Error(`answer-receipt: the review pane and the open Agents panel overlap at ${viewport.width}px: ` +
          JSON.stringify(await evaluate(tab, railBeside)));
      }
    }
    await setViewportAndTheme(tab, viewports[0], themes[0]);
    if (captureDir) await measureAndCaptureViewports(tab, captureDir, "answer-receipt", "detail-review", viewports, themes);
    // The same record stays open over the Architecture diagram: switch
    // tabs without closing it and capture the overlay place.
    const reviewOverview = await evaluate(tab, "location.href");
    const architectureTab = 'Array.from(document.querySelectorAll(".overview-tabs a")).find((el) => el.textContent.trim() === "Architecture")';
    const overlayHeading = 'document.querySelector(\'.dp[data-place="overlay"] h2\')';
    const clickReaderControl = async (target, label) => {
      const point = await until(tab, `(() => {
        const control = (${target});
        if (!control) return null;
        control.scrollIntoView({ block: "nearest" });
        const rect = control.getBoundingClientRect();
        const x = rect.left + rect.width / 2;
        const y = rect.top + rect.height / 2;
        return control.contains(document.elementFromPoint(x, y)) ? { x, y } : null;
      })()`);
      if (point.timed_out) throw new Error(`answer-receipt: could not click ${label}`);
      for (const type of ["mousePressed", "mouseReleased"]) {
        await tab.dt.send("Input.dispatchMouseEvent", { ...point.value, type, button: "left", clickCount: 1 }, tab.sessionId);
      }
    };
    const pressEscape = async () => {
      const escape = { key: "Escape", code: "Escape", windowsVirtualKeyCode: 27 };
      for (const type of ["keyDown", "keyUp"]) {
        await tab.dt.send("Input.dispatchKeyEvent", { type, ...escape }, tab.sessionId);
      }
    };
    await clickReaderControl(architectureTab, "the Architecture tab");
    if ((await until(tab, "document.querySelector('.dp[data-place=\"overlay\"] h2')?.textContent.includes('Independent review')")).timed_out) {
      throw new Error("answer-receipt: the review record did not stay open over Architecture: " +
        await evaluate(tab, `JSON.stringify({ url: location.href, panes: Array.from(document.querySelectorAll('.dp')).map((el) => el.dataset.place), tabs: Array.from(document.querySelectorAll('.overview-tabs a')).map((el) => el.textContent.trim() + (el.getAttribute('aria-current') ? '[current]' : '')), main: document.querySelector('main')?.innerText?.slice(0, 300) })`));
    }
    // The overlay belongs to the stage: at desktop widths it starts at
    // the app bar's bottom (the same top edge the side pane uses) and
    // ends above the docks, whose heights they publish, so nothing
    // readable is covered at either end. At 1360 px and wider it takes
    // the right side and the open Agents panel waits behind it. The
    // resized-dock check grows the Agents dock below the stage and
    // re-reads the same edges.
    const overlayGeometry = `(() => {
      const pane = document.querySelector('.dp[data-place="overlay"]')?.getBoundingClientRect();
      const bar = document.querySelector('.workspace-bar')?.getBoundingClientRect();
      const docks = [document.querySelector('.workspace-activity-panel:not([hidden])'), document.querySelector('.ui-dock:not([hidden])')]
        .filter((el) => el !== null).map((el) => el.getBoundingClientRect()).filter((rect) => rect.height > 0);
      return { paneTop: pane?.top, paneBottom: pane?.bottom, barBottom: bar?.bottom,
        dockTop: docks.length ? Math.min(...docks.map((rect) => rect.top)) : undefined };
    })()`;
    const checkOverlayGeometry = async (label) => {
      const geometry = await evaluate(tab, overlayGeometry);
      if (geometry.paneTop === undefined || geometry.barBottom === undefined || geometry.paneTop < geometry.barBottom) {
        throw new Error(`answer-receipt: the review overlay covers the app bar ${label}: ${JSON.stringify(geometry)}`);
      }
      if (geometry.dockTop !== undefined && geometry.paneBottom > geometry.dockTop) {
        throw new Error(`answer-receipt: the review overlay covers a dock ${label}: ${JSON.stringify(geometry)}`);
      }
      return geometry;
    };
    let resizedDockViewport;
    const visibleGrip = "document.querySelector('.ui-dock:not([hidden]) .ui-dock-grip')";
    for (const viewport of viewports.filter((entry) => entry.width >= 1280)) {
      await setViewportAndTheme(tab, viewport, themes[0]);
      if ((await until(tab, "document.querySelector('.dp[data-place=\"overlay\"]') !== null")).timed_out) {
        throw new Error(`answer-receipt: the review overlay is missing at ${viewport.width}px`);
      }
      if (viewport.width >= 1360 && (await until(tab, `(document.querySelector('.dp[data-place="overlay"]')?.getClientRects().length ?? 0) > 0 &&
          (document.getElementById("highbay-agents")?.getClientRects().length ?? 0) === 0`)).timed_out) {
        throw new Error(`answer-receipt: the review overlay did not take the right side from Agents at ${viewport.width}px`);
      }
      const before = await checkOverlayGeometry(`at ${viewport.width}px`);
      // The diagram, its toolbar and its zoom buttons end before the review.
      const underReview = `(() => {
        const figure = document.querySelector('main .ui-design-diagram');
        const review = document.querySelector('.dp[data-place="overlay"]').getBoundingClientRect();
        return [figure.querySelector('.ui-design-diagram-stage'), ...figure.querySelectorAll('button')]
          .filter((part) => part.getClientRects().length > 0 && part.getBoundingClientRect().right > review.left)
          .map((part) => part.matches('button') ? part.getAttribute('aria-label') || part.textContent.trim() : 'the drawing');
      })()`;
      if ((await until(tab, `${underReview}.length === 0`)).timed_out) {
        throw new Error(`answer-receipt: the review covers parts of the diagram at ${viewport.width}px: ` +
          JSON.stringify(await evaluate(tab, underReview)));
      }
      if (viewport.width === 1280 && before.dockTop !== undefined) {
        const gripReady = await until(tab, `${visibleGrip} !== null`);
        if (!gripReady.timed_out) {
          // Resize the dock either way it can move (it may already sit
          // at its maximum height), prove the pane still ends above
          // it, then put the height back.
          const sendArrow = async (key, code, virtualKeyCode) => {
            await tab.dt.send("Input.dispatchKeyEvent", { type: "keyDown", key, code, windowsVirtualKeyCode: virtualKeyCode }, tab.sessionId);
            await tab.dt.send("Input.dispatchKeyEvent", { type: "keyUp", key, code, windowsVirtualKeyCode: virtualKeyCode }, tab.sessionId);
          };
          const dockHeight = "document.querySelector('.ui-dock:not([hidden])')?.getBoundingClientRect().height ?? 0";
          const dockHeightBefore = await evaluate(tab, dockHeight);
          await evaluate(tab, `document.querySelector('.ui-dock:not([hidden]) .ui-dock-grip')?.focus(), true`);
          let restoreArrow = null;
          for (let i = 0; i < 3; i++) await sendArrow("ArrowUp", "ArrowUp", 38);
          if ((await until(tab, `${dockHeight} > ${dockHeightBefore} + 40`)).timed_out) {
            for (let i = 0; i < 3; i++) await sendArrow("ArrowDown", "ArrowDown", 40);
            if ((await until(tab, `${dockHeight} < ${dockHeightBefore} - 40`)).timed_out) {
              throw new Error("answer-receipt: resizing the Agents dock by keyboard did not change its height");
            }
            restoreArrow = ["ArrowUp", "ArrowUp", 38];
          } else {
            restoreArrow = ["ArrowDown", "ArrowDown", 40];
          }
          await checkOverlayGeometry("with the Agents dock resized at 1280px");
          for (let i = 0; i < 3; i++) await sendArrow(...restoreArrow);
          await until(tab, `${dockHeight} >= ${dockHeightBefore} - 40 && ${dockHeight} <= ${dockHeightBefore} + 40`);
          resizedDockViewport = viewport;
        }
      }
    }
    if (captureDir) {
      await measureAndCaptureViewports(tab, captureDir, "answer-receipt", "detail-review-architecture", viewports, themes);
    }
    if (resizedDockViewport !== undefined) {
      await setViewportAndTheme(tab, resizedDockViewport, themes[0]);
      await clickReaderControl(visibleGrip, "the Agents resize grip");
      if (!await evaluate(tab, `document.activeElement === ${visibleGrip}`)) {
        throw new Error("answer-receipt: clicking the Agents resize grip did not give it focus");
      }
      await pressEscape();
      if ((await until(tab, `document.querySelector('#highbay-agents[data-state="open"]') === null
          && document.activeElement === document.getElementById('highbay-agents-toggle')`)).timed_out) {
        throw new Error("answer-receipt: Escape from the grip did not close Agents and return to its opener");
      }
      if (!await evaluate(tab, `Boolean(${overlayHeading})`)) {
        throw new Error("answer-receipt: closing Agents also closed the review overlay");
      }
    }
    // The phone diagram has the same usable width while its review waits
    // behind Agents as it does after the review closes.
    const diagramFrame = `(() => {
      const stage = document.querySelector('main .ui-design-diagram-stage');
      const scroll = stage?.querySelector('.ui-diagram-scroll');
      const drawing = scroll?.querySelector('svg g.zoom')?.getBoundingClientRect();
      if (!stage?.checkVisibility({ visibilityProperty: true }) || !drawing?.width) return null;
      return { width: stage.clientWidth, scrollWidth: scroll.scrollWidth,
        center: drawing.left + drawing.width / 2 - stage.getBoundingClientRect().left + scroll.scrollLeft };
    })()`;
    await setViewportAndTheme(tab, { width: 1440, height: 900 }, themes[0]);
    await clickReaderControl("document.getElementById('highbay-agents-toggle')", "Agents over the wide review");
    await setViewportAndTheme(tab, { width: 390, height: 844, mobile: true }, themes[0]);
    const parked = await until(tab, `(() => {
      const pane = (${overlayHeading})?.closest('.dp');
      const agents = document.querySelector('#highbay-agents[data-state=open]');
      if (!agents?.checkVisibility({ visibilityProperty: true }) || !pane?.getClientRects().length ||
          pane.checkVisibility({ visibilityProperty: true })) return null;
      return ${diagramFrame};
    })()`);
    if (parked.timed_out) throw new Error("answer-receipt: Agents did not reveal the phone diagram while the review waited");
    await clickReaderControl(`document.querySelector('#highbay-agents .ui-dock-return[title="Independent review"]')`, "the return to Independent review");
    if ((await until(tab, `(${overlayHeading})?.checkVisibility({ visibilityProperty: true }) &&
        document.activeElement === (${overlayHeading}) && ${diagramFrame} === null`)).timed_out) {
      throw new Error("answer-receipt: returning to the review did not focus it above the diagram");
    }
    await clickReaderControl(overlayHeading, "the review heading");
    if (!await evaluate(tab, `document.activeElement === ${overlayHeading}`)) {
      throw new Error("answer-receipt: clicking the review heading did not give it focus");
    }
    await pressEscape();
    if ((await until(tab, "document.querySelector('.dp') === null")).timed_out) {
      throw new Error("answer-receipt: Escape did not close the review pane");
    }
    if ((await until(tab, `document.activeElement === (${architectureTab})`)).timed_out) {
      throw new Error("answer-receipt: Escape from the review did not return to the Architecture tab");
    }
    const compared = await until(tab, `(() => {
      const open = ${diagramFrame};
      const parked = ${JSON.stringify(parked.value)};
      return open && open.width === parked.width && Math.abs(open.scrollWidth - parked.scrollWidth) <= 1 &&
        Math.abs(open.center - parked.center) <= 1;
    })()`);
    if (compared.timed_out) {
      throw new Error("answer-receipt: the hidden review changed the phone diagram's usable area: " +
        JSON.stringify({ parked: parked.value, closed: await evaluate(tab, diagramFrame) }));
    }
    await setViewportAndTheme(tab, viewports[0], themes[0]);
    await evaluate(tab, "history.back(), true");
    if ((await until(tab, `location.href === ${JSON.stringify(reviewOverview)}
        && document.querySelector('.ui-question-pick') !== null && document.querySelector('.dp') === null`)).timed_out) {
      throw new Error("answer-receipt: Back did not restore the saved Overview with the review closed");
    }
    // Back restored the original history entry. Use the Architecture tab
    // and its Overview link to visit the proposal's explicit revision.
    await clickReaderControl(architectureTab, "Architecture after Back");
    if ((await until(tab, "document.querySelector('main[data-view=inspect][data-section=architecture]') !== null")).timed_out) {
      throw new Error("answer-receipt: Architecture did not reopen after Back");
    }
    const overviewTab = 'Array.from(document.querySelectorAll(".overview-tabs a")).find((el) => el.textContent.trim() === "Overview")';
    const proposalOverview = await evaluate(tab, `(${overviewTab})?.href`);
    if (proposalOverview === undefined || !new URL(proposalOverview).searchParams.has("revision")) {
      throw new Error("answer-receipt: Architecture did not link to the proposal’s exact Overview");
    }
    await clickReaderControl(overviewTab, "the proposal’s exact Overview");
    if ((await until(tab, `location.href === ${JSON.stringify(proposalOverview)}
        && document.querySelector('.ui-question-pick') !== null`)).timed_out) {
      throw new Error("answer-receipt: clicking Overview did not open the explicit proposal revision");
    }
    for (const { reader, viewport } of phones) {
      await activate(reader);
      await waitForRenderedVersion(reader, origin, "the live proposal on the open brief");
      await checkQuestionArrival(reader, `live publication at ${viewport.height}px`, false);
      const takePicture = async (name) => {
        if (captureDir) await capturePNG(reader, path.join(captureDir, "answer-receipt", `question-${name}-${viewport.height}.png`));
      };
      await takePicture("arrives");
      for (const entry of ["work", "needs-you"]) {
        await evaluate(reader, 'document.querySelector(".workspace-where > a").click()');
        const work = await until(reader, 'document.querySelector("main[data-view=project]") !== null');
        if (work.timed_out) throw new Error("answer-receipt: the project link did not return to Work");
        await waitForRenderedVersion(reader, origin, "Work before opening a question");
        await setQuestionActivity(reader, true);
        await armQuestionArrival(reader);
        if (entry === "needs-you") {
          await openNeedsYouQuestion(reader);
        } else {
          const link = 'Array.from(document.querySelectorAll(".project-band a")).find(link => link.textContent.includes("Question open"))';
          const ready = await until(reader, `Boolean(${link})`);
          if (ready.timed_out) throw new Error("answer-receipt: the Work question link did not render");
          await evaluate(reader, `${link}.click()`);
        }
        // Check the arrival position before the existing choice check scrolls the answer into view.
        const reviewVisible = await until(reader, `(() => {
          const button = ${reviewAction};
          if (!button) return false;
          const rect = button.getBoundingClientRect();
          const hit = document.elementFromPoint((rect.left + rect.right) / 2, (rect.top + rect.bottom) / 2);
          return rect.left >= 0 && rect.right <= innerWidth && rect.top >= 0 && rect.bottom <= innerHeight &&
            button.contains(hit);
        })()`);
        if (reviewVisible.timed_out) throw new Error(`answer-receipt: the findings action was clipped at ${viewport.height}px from ${entry}`);
        await takePicture("findings-" + entry);
        await checkQuestionArrival(reader, `${entry} at ${viewport.height}px`, false);
        await takePicture(entry);
      }
      await openActivityWithPointer(reader);
      if (captureDir && viewport.height === 844) {
        for (const theme of themes) {
          await setViewportAndTheme(reader, viewport, theme);
          await capturePNG(reader, path.join(captureDir, "answer-receipt", `question-activity-open-phone-${theme}.png`));
        }
        await setViewportAndTheme(reader, viewport, themes[0]);
      }
      await typeAnswerDraft(reader, "Keep the hold through closing time.");
      await waitForPaint(reader);
      const remainedOpen = await evaluate(reader, `document.querySelector("#highbay-agents[data-state=open][data-tab=activity]") !== null &&
        document.querySelector(".ui-question-card textarea")?.value === "Keep the hold through closing time."`);
      if (!remainedOpen) throw new Error("answer-receipt: editing the same question folded Activity a second time");
      const exactQuestion = await evaluate(reader, 'document.querySelector("[data-activity-question]")?.dataset.activityQuestion');
      if (!exactQuestion) throw new Error("answer-receipt: the open question had no revision identity");
      if ((await until(reader, `Boolean(${reviewAction})`)).timed_out) {
        throw new Error("answer-receipt: the focused question did not offer both saved findings");
      }
      await evaluate(reader, `${reviewAction}.click(), true`);
      const reviewOpened = await until(reader, `document.activeElement?.textContent === "Independent review" &&
        document.activeElement.closest('.dp')?.textContent.includes("Unclaimed reservations expire") &&
        document.activeElement.closest('.dp')?.textContent.includes("Staff approval for every reservation")`);
      if (reviewOpened.timed_out) throw new Error("answer-receipt: the focused question did not open the saved review");
      if (captureDir) {
        await waitForFiniteAnimations(reader, "document.getAnimations().filter(a => a.timeline instanceof DocumentTimeline)",
          `focused review at ${viewport.height}px`);
      }
      await takePicture("focused-review");
      await evaluate(reader, 'document.querySelector(".dp .dp-back").click(), true');
      const reviewClosed = await until(reader, `document.activeElement === ${reviewAction} &&
        document.querySelector(".ui-question-card textarea")?.value === "Keep the hold through closing time." &&
        document.querySelector("[data-activity-question]")?.dataset.activityQuestion === ${JSON.stringify(exactQuestion)}`);
      if (reviewClosed.timed_out) throw new Error("answer-receipt: Back did not restore the review action and answer draft");
      await holdProposalOverviews(reader, state.change_id);
      try {
        await evaluate(reader, `window.__proposalOverviewHold.arm();
          window.dispatchEvent(new PopStateEvent("popstate"));`);
        const loading = await until(reader, `window.__proposalOverviewHold.revisions.length > 0 &&
          document.querySelector(".ui-question-card") === null`);
        if (loading.timed_out) throw new Error("answer-receipt: the refresh did not remove the question while loading");
        await armQuestionArrival(reader);
      } finally {
        await evaluate(reader, "window.__proposalOverviewHold.finish()");
      }
      await checkQuestionArrival(reader, `same-question refresh at ${viewport.height}px`, true);
      const refreshed = await evaluate(reader, 'document.querySelector("[data-activity-question]")?.dataset.activityQuestion');
      if (refreshed !== exactQuestion) throw new Error("answer-receipt: the refresh changed the question identity");
      if (viewport.height === 844) {
        await checkDecisionPreviewResize(reader, viewports[0], viewport, themes[0], captureDir);
      }
    }
    if (desktopFailure !== undefined) throw desktopFailure;
    return proposal;
  } finally {
    for (const { browserContextId, reader } of phones) {
      if (reader) await closeTab(reader);
      await dt.send("Target.disposeBrowserContext", { browserContextId });
    }
    await activate(tab);
  }
}

// checkDecisionPreviewResize follows the same preview and unsent answer
// across the breakpoint in the reader's isolated browser context.
async function checkDecisionPreviewResize(tab, wide, narrow, theme, captureDir) {
  const trigger = 'document.querySelector(\'button[aria-label="See what changes with The pickup desk"]\')';
  const rail = 'document.querySelector(\'[aria-label="Architecture impact preview"]\')';
  const sheet = 'document.querySelector("dialog#workspace-decision-preview:modal")';
  const editor = 'document.querySelector(\'textarea[aria-label="Your answer"]\')';
  const previewFocused = (pane) =>
    `(${pane})?.contains(document.activeElement) && (${pane}).querySelector("svg g.zoom") !== null`;
  const editing = (words, caret) => `(() => {
    const field = ${editor};
    return field === document.activeElement && field.value === ${JSON.stringify(words)} &&
      field.selectionStart === ${caret} && field.selectionEnd === ${caret} && ${sheet} === null;
  })()`;
  const shot = async (name) => {
    if (!captureDir) return;
    await waitForFiniteAnimations(tab, "document.getAnimations().filter(a => a.timeline instanceof DocumentTimeline)", name);
    await capturePNG(tab, path.join(captureDir, "answer-receipt", `${name}-${theme}.png`));
  };
  await closeAgentsDock(tab);
  await setViewportAndTheme(tab, wide, theme);
  const skipped = await evaluate(tab, `(() => {
    const button = [...document.querySelectorAll(".ui-question-card button")]
      .find(action => action.textContent.trim() === "Skip for now");
    if (!button) return false;
    button.click();
    return true;
  })()`);
  if (!skipped) throw new Error("answer-receipt: the first question did not offer Skip for now");
  if ((await until(tab, `${trigger} !== null`)).timed_out) {
    throw new Error("answer-receipt: the structural option did not offer its diagram preview");
  }
  await evaluate(tab, `(${trigger}).focus(); (${trigger}).click()`);
  if ((await until(tab, previewFocused(rail))).timed_out) {
    throw new Error("answer-receipt: the wide preview did not receive focus");
  }
  // On a short window the options scroll. The preview stays below the top bar, even at the end of the page.
  await setViewportAndTheme(tab, { width: wide.width, height: 600 }, theme);
  const scrolled = await evaluate(tab, `(() => {
    const before = (${trigger}).getBoundingClientRect().top;
    document.body.scrollTop = document.body.scrollHeight;
    return {
      moved: before - (${trigger}).getBoundingClientRect().top,
      room: (${rail}).getBoundingClientRect().top - document.querySelector(".workspace-top").getBoundingClientRect().bottom,
    };
  })()`);
  if (scrolled.moved < 40 || scrolled.room < 0) {
    throw new Error(`answer-receipt: the preview scrolled away from its option: ${JSON.stringify(scrolled)}`);
  }
  await setViewportAndTheme(tab, narrow, theme);
  if ((await until(tab, previewFocused(sheet))).timed_out) {
    throw new Error("answer-receipt: narrowing did not transfer the preview reader to the sheet");
  }
  await shot("preview-reader-narrow");
  await setViewportAndTheme(tab, wide, theme);
  if ((await until(tab, previewFocused(rail))).timed_out) {
    throw new Error("answer-receipt: widening did not return the preview reader to the rail");
  }
  const draft = "Notify the pickup desk when the hold expires.";
  await typeAnswerDraft(tab, draft);
  await evaluate(tab, `(${editor}).focus(); (${editor}).setSelectionRange(6, 6)`);
  if (!await evaluate(tab, `${editing(draft, 6)} && ${rail} !== null`)) {
    throw new Error("answer-receipt: the wide layout did not keep the preview beside the answer editor");
  }
  await setViewportAndTheme(tab, narrow, theme);
  if (!await evaluate(tab, editing(draft, 6))) {
    throw new Error("answer-receipt: narrowing interrupted the answer or moved its caret");
  }
  await tab.dt.send("Input.insertText", { text: "X" }, tab.sessionId);
  const typed = "NotifyX the pickup desk when the hold expires.";
  if ((await until(tab, editing(typed, 7))).timed_out) {
    throw new Error("answer-receipt: the next keystroke did not reach the answer");
  }
  await shot("answer-editor-after-resize");
  await checkQuestionAnswerFoot(tab, wide, narrow, theme, captureDir);
  await setViewportAndTheme(tab, wide, theme);
  if (!await evaluate(tab, `${editing(typed, 7)} && ${rail} === null`)) {
    throw new Error("answer-receipt: widening moved the editor or reopened its preview");
  }
}

// checkQuestionAnswerFoot proves the custom-answer footer preserves desktop
// side-by-side placement while stacking at phone widths (390px and 320px) so
// placeholder text and real multi-line answers stay unclipped and Send stays
// keyboard- and touch-reachable even at keyboard-tight phone heights.
async function checkQuestionAnswerFoot(tab, wide, narrow, theme, captureDir) {
  const editor = 'document.querySelector(\'textarea[aria-label="Your answer"]\')';
  const send = 'document.querySelector(\'.ui-question-foot button[type="submit"]\')';
  const box = 'document.querySelector(\'.ui-question-card .ui-question-box\')';
  const measure = () => evaluate(tab, `(() => {
    const field = ${editor};
    const button = ${send};
    const card = ${box};
    if (!field || !button || !card) return null;
    const f = field.getBoundingClientRect();
    const b = button.getBoundingClientRect();
    const c = card.getBoundingClientRect();
    const cx = b.left + b.width / 2;
    const cy = b.top + b.height / 2;
    const hit = document.elementFromPoint(cx, cy);
    return {
      field: { left: f.left, right: f.right, top: f.top, bottom: f.bottom, width: f.width, height: f.height,
        clientHeight: field.clientHeight, scrollHeight: field.scrollHeight },
      send: { left: b.left, right: b.right, top: b.top, bottom: b.bottom, width: b.width, height: b.height,
        disabled: button.disabled, hit: hit === button || button.contains(hit) },
      box: { width: c.width },
      scrollWidth: document.documentElement.scrollWidth,
      innerWidth: window.innerWidth,
      innerHeight: window.innerHeight,
    };
  })()`);
  const savedValue = await evaluate(tab, `(${editor})?.value ?? ""`);
  const multiLine = "Notify the pickup desk when the hold expires.\nInclude the order number and customer name.\nKeep expired holds for 24 hours before cancelling.";

  await setViewportAndTheme(tab, wide, theme);
  const desktop = await measure();
  if (!desktop || desktop.send.left < desktop.field.right - 1 || Math.abs(desktop.send.top - desktop.field.top) > 4) {
    throw new Error(`answer-receipt: desktop answer foot did not keep Send beside the textarea: ${JSON.stringify(desktop)}`);
  }

  for (const viewport of [narrow, { name: "small-phone", width: 320, height: 844, mobile: true }]) {
    await setViewportAndTheme(tab, viewport, theme);
    await typeAnswerDraft(tab, "");
    await evaluate(tab, 'document.querySelector(".ui-question-foot")?.scrollIntoView({ block: "nearest" })');
    const empty = await measure();
    if (!empty || empty.scrollWidth > empty.innerWidth + 1) {
      throw new Error(`answer-receipt: empty answer foot overflowed at ${viewport.width}px: ${JSON.stringify(empty)}`);
    }
    if (empty.send.top < empty.field.bottom - 1 || empty.field.width < empty.box.width - 44) {
      throw new Error(`answer-receipt: narrow answer foot did not stack full-width at ${viewport.width}px: ${JSON.stringify(empty)}`);
    }
    if (empty.field.scrollHeight > empty.field.clientHeight + 1 || empty.field.height < 54) {
      throw new Error(`answer-receipt: narrow answer placeholder clipped at ${viewport.width}px: ${JSON.stringify(empty)}`);
    }
    if (empty.send.height < 44 || empty.send.right > empty.innerWidth + 1) {
      throw new Error(`answer-receipt: narrow Send target is undersized or clipped at ${viewport.width}px: ${JSON.stringify(empty)}`);
    }
    if (captureDir) {
      await capturePNG(tab, path.join(captureDir, "answer-receipt", `answer-foot-empty-${viewport.width}-${theme}.png`));
    }

    await typeAnswerDraft(tab, multiLine);
    await evaluate(tab, `(${send}).scrollIntoView({ block: "nearest" })`);
    const grown = await measure();
    if (!grown || grown.scrollWidth > grown.innerWidth + 1) {
      throw new Error(`answer-receipt: multi-line answer overflowed at ${viewport.width}px: ${JSON.stringify(grown)}`);
    }
    if (grown.field.height <= empty.field.height + 16 || grown.field.height > Math.round(viewport.height * 0.35)) {
      throw new Error(`answer-receipt: multi-line answer height out of bounds at ${viewport.width}px: ${JSON.stringify({ empty: empty.field, grown: grown.field })}`);
    }
    if (grown.send.disabled || !grown.send.hit || grown.send.bottom > grown.innerHeight + 1) {
      throw new Error(`answer-receipt: Send was not reachable after multi-line typing at ${viewport.width}px: ${JSON.stringify(grown)}`);
    }
    await evaluate(tab, `(${editor}).focus()`);
    for (const type of ["rawKeyDown", "keyUp"]) {
      await tab.dt.send("Input.dispatchKeyEvent", { type, key: "Tab", code: "Tab", windowsVirtualKeyCode: 9 }, tab.sessionId);
    }
    if ((await until(tab, `document.activeElement === (${send})`)).timed_out) {
      throw new Error(`answer-receipt: Tab from narrow answer textarea did not reach Send at ${viewport.width}px`);
    }
    if (captureDir) {
      await capturePNG(tab, path.join(captureDir, "answer-receipt", `answer-foot-multiline-${viewport.width}-${theme}.png`));
    }
  }

  // Keyboard-tight phone viewport height: multi-line answer stays bounded and Send stays hit-testable.
  await setViewportAndTheme(tab, { name: "small-phone-keyboard", width: 320, height: 420, mobile: true }, theme);
  await evaluate(tab, `(${send}).scrollIntoView({ block: "nearest" })`);
  const tight = await measure();
  if (!tight || tight.scrollWidth > tight.innerWidth + 1 || tight.field.height > Math.round(420 * 0.35) ||
    !tight.send.hit || tight.send.bottom > tight.innerHeight + 1) {
    throw new Error(`answer-receipt: Send was not reachable at keyboard-tight 320x420 height: ${JSON.stringify(tight)}`);
  }

  await typeAnswerDraft(tab, savedValue);
  await evaluate(tab, `(${editor}).focus(); (${editor}).setSelectionRange(7, 7)`);
}

// keepAndReopenProposal uses the focused proposal's Not now control and
// checks that the browser can reopen the exact saved questions from Work.
async function keepAndReopenProposal(tab, viewports, themes, captureDir = "") {
  const phone = viewports.find((viewport) => viewport.mobile) ?? viewports[0];
  await setViewportAndTheme(tab, phone, themes[0]);
  const expectedCount = await evaluate(tab, 'Number(document.querySelector(".workspace-count")?.textContent ?? "0") - 2');
  const sent = tab.decisionAnswerRequests;
  await evaluate(tab, `Array.from(document.querySelectorAll(".ui-question-header button"))
    .find(button => button.textContent.trim() === "Not now")?.click()`);
  const row = '.workspace-rows [data-proposal-arrival^="deferred:"]';
  const ready = await until(tab, `(() => {
    const kept = document.querySelector(${JSON.stringify(row)});
    return kept?.innerText.includes("Kept for later · 2 questions") &&
      document.activeElement === kept &&
      Number(document.querySelector(".workspace-count")?.textContent ?? "0") === ${expectedCount};
  })()`);
  if (ready.timed_out || tab.decisionAnswerRequests !== sent) {
    throw new Error("answer-receipt: Not now did not focus the Work row and remove just its questions from Needs you");
  }
  if (captureDir !== "") {
    await measureAndCaptureViewports(tab, captureDir, "answer-receipt", "kept-proposal-work", viewports, themes);
  }
  await navigate(tab, await evaluate(tab, "location.href"));
  const reopenedRow = await until(tab, `document.querySelector(${JSON.stringify(row)})?.innerText.includes("Kept for later · 2 questions")`);
  if (reopenedRow.timed_out) throw new Error("answer-receipt: the Work row did not keep its saved questions on reopen");
  await evaluate(tab, `document.querySelector(${JSON.stringify(row + " a")})?.click()`);
  const available = await until(tab, `document.querySelector(".proposal-deferred")?.innerText === "Kept for later" &&
    document.querySelector(".ui-question-pick:not(:disabled)") !== null`);
  if (available.timed_out) throw new Error("answer-receipt: the first kept question did not reopen for answering");
}

// exerciseAnswerReceipt activates actual controls and reopens the saved receipt.
async function exerciseAnswerReceipt(tab, viewports, themes) {
  const [before] = await elementAnchors(tab, viewports, themes, ".ui-question-card");
  const phone = viewports.find((viewport) => viewport.mobile) ?? viewports[0];
  await setViewportAndTheme(tab, phone, themes[0]);
  await setQuestionActivity(tab, true, true);
  const sent = tab.decisionAnswerRequests;
  const focusMoved = await evaluate(tab, `(() => {
    const [first, second] = document.querySelectorAll(".ui-question-pick");
    first.focus();
    first.dispatchEvent(new KeyboardEvent("keydown", {key:"ArrowDown", bubbles:true, cancelable:true}));
    return document.activeElement === second;
  })()`);
  if (!focusMoved || tab.decisionAnswerRequests !== sent) throw new Error("answer-receipt: arrows must move focus without sending");
  await evaluate(tab, 'document.querySelector(".ui-question-pick").click()');
  const next = await until(tab, `document.querySelector(".answer-receipt")?.innerText.includes("One full day") &&
    document.querySelector(".ui-question-card h2")?.innerText.includes("expired reservation notice") &&
    document.querySelector(".proposal-deferred") === null &&
    document.querySelector("#highbay-agents[data-state=open][data-tab=activity]") === null`);
  if (next.timed_out || tab.decisionAnswerRequests !== sent + 1) {
    const visible = await evaluate(tab, `({
      receipt: document.querySelector(".answer-receipt")?.innerText,
      question: document.querySelector(".ui-question-card h2")?.innerText,
      workspaceExpanded: document.querySelector(".activity-panel-header button")?.getAttribute("aria-expanded"),
    })`);
    throw new Error(`answer-receipt: one pick must send once and open the next question beside its receipt: ${JSON.stringify(visible)}`);
  }
  const update = await evaluate(tab, 'document.querySelector(".answer-receipt").dataset.answerUpdate');
  if (!update) throw new Error("answer-receipt: no exact saved update");
  await evaluate(tab, 'document.querySelector(".ui-question-pick").click()');
  const completed = await until(tab, `document.querySelector(".answer-receipt")?.innerText.includes("The library member") &&
    !document.querySelector(".ui-question-card")`);
  if (completed.timed_out || tab.decisionAnswerRequests !== sent + 2) {
    throw new Error("answer-receipt: the second pick did not join the saved receipt");
  }
  await checkAnswerPickup(tab, viewports, themes, false);
  const [receipt] = await elementAnchors(tab, viewports, themes, ".answer-receipt");
  sameAnchors(before, receipt, "The question");
  const url = await evaluate(tab, "location.href");
  await setViewportAndTheme(tab, phone, themes[0]);
  await navigate(tab, url);
  const reopened = await until(tab, `document.querySelector(".answer-receipt")?.dataset.answerUpdate === ${JSON.stringify(update)} &&
    document.querySelector(".answer-receipt").innerText.includes("The library member") &&
    document.querySelector(".answer-receipt").innerText.includes("One full day") &&
    document.querySelector("#highbay-agents[data-state=open][data-tab=activity]") === null`);
  if (reopened.timed_out || tab.decisionAnswerRequests !== sent + 2) {
    throw new Error("answer-receipt: reopening lost or repeated the saved choices");
  }
  await setViewportAndTheme(tab, viewports[0], themes[0]);
  // The remaining desktop journey inspects the Architect's expanded checklist.
  await setQuestionActivity(tab, true, true);
  return before;
}

// checkAppliedDesignLinks opens the results from the receipt and checks that
// Escape restores keyboard focus without leaving the saved answer.
async function checkAppliedDesignLinks(tab, viewports, themes, captureDir) {
  const trigger = '.answer-receipt-result[data-outcome="applied"] button';
  const links = 'nav[aria-label="Applied design changes"]';
  const url = await evaluate(tab, "location.href");
  const compactPhone = { name: "compact-phone", width: 320, height: 844, mobile: true };
  if (captureDir !== "") {
    for (const theme of themes) {
      await setViewportAndTheme(tab, compactPhone, theme);
      await capturePNG(tab, path.join(captureDir, "answer-receipt", `applied-design-links-closed-320x844-${theme}.png`));
    }
    await setViewportAndTheme(tab, viewports[0], themes[0]);
  }
  await evaluate(tab, `document.querySelector(${JSON.stringify(trigger)}).focus()`);
  const enter = { key: "Enter", code: "Enter", windowsVirtualKeyCode: 13 };
  await tab.dt.send("Input.dispatchKeyEvent", { ...enter, type: "keyDown", text: "\r" }, tab.sessionId);
  await tab.dt.send("Input.dispatchKeyEvent", { ...enter, type: "keyUp" }, tab.sessionId);
  const result = await until(tab, `Array.from(document.querySelectorAll(${JSON.stringify(links + " a")}))
    .some(link => link.textContent.includes("Reservation holds") &&
      new URL(link.href).searchParams.get("file") === "docs/design/reservation-holds.md")`);
  if (result.timed_out) throw new Error("answer-receipt: View changes did not open the exact saved design link");
  if (captureDir !== "") {
    const captureViewports = [...viewports, compactPhone];
    await measureAndCaptureViewports(tab, captureDir, "answer-receipt", "applied-design-links", captureViewports, themes);
  }
  await setViewportAndTheme(tab, viewports[0], themes[0]);
  const escape = { key: "Escape", code: "Escape", windowsVirtualKeyCode: 27 };
  await tab.dt.send("Input.dispatchKeyEvent", { ...escape, type: "keyDown" }, tab.sessionId);
  await tab.dt.send("Input.dispatchKeyEvent", { ...escape, type: "keyUp" }, tab.sessionId);
  const closed = await until(tab, `document.querySelector(${JSON.stringify(links)}) === null &&
    document.activeElement === document.querySelector(${JSON.stringify(trigger)}) && location.href === ${JSON.stringify(url)}`);
  if (closed.timed_out) throw new Error("answer-receipt: Escape did not close the changes and return to their receipt control");
}

// checkLongAppliedDesignLinks expands the real receipt in a separate tab with
// a larger first result. It scrolls the result without moving the design behind it.
async function checkLongAppliedDesignLinks(reader, captureDir) {
  const address = new URL(await evaluate(reader, "location.href"));
  const change = address.searchParams.get("change");
  const update = await evaluate(reader, 'document.querySelector(".answer-receipt").dataset.answerUpdate');
  const tab = await openTab(reader.dt);
  const send = (method, params) => tab.dt.send(method, params, tab.sessionId);
  const documentPath = "docs/design/reservation-holds.md";
  try {
    await setViewportAndTheme(tab, { name: "compact-phone", width: 320, height: 420, mobile: true }, "dark");
    await send("Fetch.enable", { patterns: [{
      urlPattern: `${address.origin}/changes/${encodeURIComponent(change)}`, requestStage: "Response",
    }] });
    const [response] = await Promise.all([
      tab.dt.waitForEvent(event => event.sessionId === tab.sessionId && event.method === "Fetch.requestPaused",
        "the long receipt's saved Change Card"),
      navigate(tab, address.href),
    ]);
    const { requestId, responseStatusCode } = response.params;
    if (responseStatusCode !== 200) throw new Error("answer-receipt: the long result's Change Card request failed");
    const body = await send("Fetch.getResponseBody", { requestId });
    const detail = JSON.parse(Buffer.from(body.body, body.base64Encoded ? "base64" : "utf8").toString("utf8"));
    const saved = detail.card.design_updates.items.find(item => item.update_id === update);
    const designDoc = saved?.status.state === "applied"
      ? saved.status.changes.find(item => item.kind === "doc" && item.key === documentPath) : undefined;
    if (designDoc === undefined) throw new Error("answer-receipt: the long result has no saved reservation document");
    const more = Array.from({ length: 16 }, (_, i) => ({ ...designDoc,
      key: `docs/design/reservation-policy-${i + 1}.md`, title: `Reservation policy ${i + 1} for library pickup and expiry`,
    }));
    saved.status.changes.push(...more);
    await send("Fetch.fulfillRequest", {
      requestId, responseCode: 200, responseHeaders: [{ name: "Content-Type", value: "application/json" }],
      body: Buffer.from(JSON.stringify(detail)).toString("base64"),
    });
    await send("Fetch.disable", {});
    const trigger = 'document.querySelector(\'.answer-receipt-result[data-outcome="applied"] button\')';
    if ((await until(tab, `${trigger}?.textContent.includes("View ${saved.status.changes.length} changes")`)).timed_out) {
      throw new Error("answer-receipt: the long result did not show its actual number of changed places");
    }
    await evaluate(tab, `${trigger}.scrollIntoView({ block: "center" }); ${trigger}.click()`);
    const menu = 'document.querySelector(".answer-receipt-links")';
    if ((await until(tab, `${menu}?.querySelectorAll("a").length === ${saved.status.changes.length}`)).timed_out) {
      throw new Error("answer-receipt: the long result did not show every changed place");
    }
    await waitForFiniteAnimations(tab, `${menu}.closest(".ui-popover").getAnimations()`, "long applied design changes");
    const retained = await evaluate(tab, `(() => {
      const panel = ${menu}.closest(".ui-popover");
      const page = document.scrollingElement;
      const before = page.scrollTop;
      const last = ${menu}.querySelector("a:last-child");
      last.focus();
      const link = last.getBoundingClientRect();
      const hit = document.elementFromPoint(link.left + link.width / 2, link.top + link.height / 2);
      return { width: innerWidth, height: visualViewport.height, scroll: panel.scrollTop,
        pageStill: page.scrollTop === before, reachable: last.contains(hit), title: last.innerText.trim() };
    })()`);
    if (retained.width !== 320 || retained.height !== 420 || retained.scroll <= 0 || !retained.pageStill || !retained.reachable ||
        !retained.title.includes("Reservation policy 16 for library pickup and expiry")) {
      throw new Error(`answer-receipt: the last applied link cannot be read in the short phone result: ${JSON.stringify(retained)}`);
    }
    if (captureDir !== "") await capturePNG(tab, path.join(captureDir, "answer-receipt", "applied-design-links-long-320x420-dark.png"));
    await evaluate(tab, `Array.from(${menu}.querySelectorAll("a")).find(link =>
      new URL(link.href).searchParams.get("file") === ${JSON.stringify(documentPath)}).focus()`);
    const enter = { key: "Enter", code: "Enter", windowsVirtualKeyCode: 13 };
    await send("Input.dispatchKeyEvent", { ...enter, type: "keyDown", text: "\r" });
    await send("Input.dispatchKeyEvent", { ...enter, type: "keyUp" });
    if ((await until(tab, `new URL(location.href).searchParams.get("file") === ${JSON.stringify(documentPath)} &&
      ${menu} === null && document.body.innerText.includes("Reservation holds")`)).timed_out) {
      throw new Error("answer-receipt: the action did not close the links and open the saved reservation document");
    }
  } finally {
    await closeTab(tab);
  }
}

// readAnswerReceipts reads the saved card using the current browser session.
async function readAnswerReceipts(tab) {
  return evaluate(tab, `(async () => {
    const change = new URL(location.href).searchParams.get("change");
    const session = localStorage.getItem("highbay.session");
    const response = await fetch("/changes/" + encodeURIComponent(change), {
      headers: { authorization: "Bearer " + session },
    });
    if (!response.ok) throw new Error("Could not read the saved Change Card (HTTP " + response.status + ")");
    const { card } = await response.json();
    return { revision: card.request_revision, updates: card.design_updates.items };
  })()`);
}

// receiptDraftAction finds an enabled dialog action by the label the reader sees.
function receiptDraftAction(dialog, label) {
  return `Array.from((${dialog})?.querySelectorAll(".highbay-modal-footer button:not(:disabled)") ?? [])
    .find(button => button.innerText.trim() === ${JSON.stringify(label)})`;
}

// submitDraftWithPendingAnswer proves the old draft cannot replace the
// waiting answer until the person reviews and confirms that exact receipt.
async function submitDraftWithPendingAnswer(tab, dialog, appliedID, pendingID, words, captureDir) {
  const before = await readAnswerReceipts(tab);
  const applied = before.updates.find(item => item.update_id === appliedID);
  const waiting = before.updates.find(item => item.update_id === pendingID);
  if (applied?.status.state !== "applied" || waiting?.status.state !== "pending" ||
      !applied.input.choices.some(choice => choice.decision_key === "hold_window" && choice.answer === "One full day") ||
      !waiting.input.choices.some(choice => choice.decision_key === "hold_window" && choice.answer === "Three full days")) {
    throw new Error("answer-receipt: the Change Card does not have the original and waiting answers expected by this scenario");
  }
  const sends = tab.decisionAnswerRequests;
  const edits = tab.answerEditRequests;
  const submit = receiptDraftAction(dialog, "Send as a new answer");
  const reviewAction = receiptDraftAction(dialog, "Review saved answer");
  await evaluate(tab, `(${submit}).click()`);
  const review = await until(tab, `(${reviewAction}) !== undefined &&
    ${dialog}?.querySelector("textarea")?.value === ${JSON.stringify(words)} &&
    !${dialog}?.innerText.includes("Sending starts a new design update")`);
  if (review.timed_out || tab.decisionAnswerRequests !== sends + 1 || tab.answerEditRequests !== edits) {
    throw new Error("answer-receipt: the waiting choice must be reviewed before sending the old draft again");
  }
  if (JSON.stringify(await readAnswerReceipts(tab)) !== JSON.stringify(before)) {
    throw new Error("answer-receipt: the refused draft changed a saved record");
  }
  if (captureDir !== "") await capturePNG(tab, path.join(captureDir, "answer-receipt", "saved-draft-refused-desktop-light.png"));
  await evaluate(tab, `(${reviewAction}).click()`);
  const comparison = await until(tab, `(() => {
    const receipt = document.querySelector(".answer-receipt");
    const conflict = receipt?.querySelector(".answer-conflict");
    return receipt?.dataset.answerUpdate === ${JSON.stringify(pendingID)} &&
      conflict?.innerText.includes("Three full days") && conflict.innerText.includes(${JSON.stringify(words)});
  })()`);
  if (comparison.timed_out || tab.decisionAnswerRequests !== sends + 1 || tab.answerEditRequests !== edits) {
    throw new Error("answer-receipt: Review saved answer did not compare the draft with its exact waiting choice");
  }
  if (captureDir !== "") await capturePNG(tab, path.join(captureDir, "answer-receipt", "saved-draft-review-waiting-answer.png"));
  const replace = 'Array.from(document.querySelectorAll(".answer-receipt-editor button")).find(button => button.textContent.trim() === "Replace with your answer")';
  await evaluate(tab, `${replace}.click()`);
  const replaced = `(() => {
    const receipt = document.querySelector(".answer-receipt");
    return receipt?.dataset.answerUpdate === ${JSON.stringify(pendingID)} &&
      receipt.innerText.includes(${JSON.stringify(words)}) && !receipt.querySelector(".answer-receipt-editor");
  })()`;
  if ((await until(tab, replaced)).timed_out || tab.answerEditRequests !== edits + 1 || tab.decisionAnswerRequests !== sends + 1) {
    throw new Error("answer-receipt: the explicit replacement did not update the same waiting receipt");
  }
  await navigate(tab, await evaluate(tab, "location.href"));
  if ((await until(tab, replaced)).timed_out) throw new Error("answer-receipt: the updated waiting receipt did not reopen");
  const after = await readAnswerReceipts(tab);
  const result = after.updates.find(item => item.update_id === pendingID);
  if (!result?.input.choices.some(choice => choice.decision_key === "hold_window" && choice.answer === words &&
      choice.seen_revision === before.revision) || after.updates.length !== before.updates.length ||
      JSON.stringify(after.updates.find(item => item.update_id === appliedID)) !== JSON.stringify(applied)) {
    throw new Error("answer-receipt: reopening did not show the current replacement and the unchanged original receipt");
  }
}

// checkAppliedReceiptBack follows a separate question after the live
// proposal checks, then returns to the saved answers without sending a choice.
async function checkAppliedReceiptBack(tab, receiptAddress, showsApplied, captureDir) {
  const sent = tab.decisionAnswerRequests;
  await evaluate(tab, 'document.querySelector("#highbay-needs-you-toggle")?.click()');
  const questions = `Array.from(document.querySelectorAll("#highbay-needs-you-tray a"))`;
  const historyQuestion = `(${questions}).find(link => new URL(link.href).searchParams.get("decision") === "history_visibility")`;
  if ((await until(tab, `Boolean(${historyQuestion})`)).timed_out) {
    throw new Error("answer-receipt: Needs you did not show the new reservation history question");
  }
  if (await evaluate(tab, `(${questions}).some(link => ["hold_window", "expiry_notice"]
    .includes(new URL(link.href).searchParams.get("decision")))`)) {
    throw new Error("answer-receipt: Needs you reopened an answer that the Architect finalized");
  }
  await evaluate(tab, `(${historyQuestion}).click()`);
  if ((await until(tab, `new URL(location.href).searchParams.get("decision") === "history_visibility" &&
    document.querySelector(".ui-question-card h2")?.textContent.includes("expired hold in reservation history")`)).timed_out) {
    throw new Error("answer-receipt: Needs you did not open the exact new question");
  }
  if (captureDir) await capturePNG(tab, path.join(captureDir, "answer-receipt", "new-question-from-needs-you.png"));
  await evaluate(tab, "history.back()");
  if ((await until(tab, `location.href === ${JSON.stringify(receiptAddress)} && ${showsApplied}`)).timed_out ||
      tab.decisionAnswerRequests !== sent) {
    throw new Error("answer-receipt: Back must keep the original receipt without sending an answer");
  }
  if (captureDir) await capturePNG(tab, path.join(captureDir, "answer-receipt", "applied-receipt-after-back.png"));
}

// Follow repository references from a saved proposal and return to both the
// nested link and the original paragraph in the same proposal version.
async function readSavedProposalReferences(tab, inspection, viewports, themes, captureDir) {
  const inspectionParams = new URL(inspection).searchParams;
  const revision = inspectionParams.get("revision");
  const saved = inspectionParams.get("version");
  if (!revision) throw new Error("The proposal document did not address an exact revision");
  const reference = "document.querySelector('.doc-paper a[href*=\"file=docs%2Fpickup-reference.md\"]')";
  const authored = "document.querySelector('.doc-paper a[href*=\"section=retries--recovery\"]')";
  const repeated = "document.querySelector('.doc-paper a[href*=\"section=hours--holidays-1\"]')";
  const desk = "document.querySelector('.doc-paper a[href*=\"section=pickup-steps\"]')";
  const missing = "document.querySelector('.doc-paper a[href*=\"section=old-schedule\"]')";
  const headingIsFocused = (id) => "document.activeElement?.id === " + JSON.stringify("design-section-" + id);
  const headingIsHighlighted = (id) => "document.getElementById(" + JSON.stringify("design-section-" + id) +
    ")?.hasAttribute('data-jump-highlight')";
  const scope = (commit) => "new URLSearchParams(location.search).get('revision') === " + JSON.stringify(revision) +
    " && new URLSearchParams(location.search).get('repository-document') === " + JSON.stringify(commit);

  async function ready(expression, message) {
    if ((await until(tab, expression)).timed_out) throw new Error(message);
  }
  async function place(link) {
    await evaluate(tab, "(" + link + ").scrollIntoView({ block: 'center' })");
    await waitForPaint(tab);
    return evaluate(tab, "(" + link + ").getBoundingClientRect().top");
  }
  async function backTo(link, top, description) {
    await evaluate(tab, "history.back()");
    await ready("document.activeElement === (" + link + ") && " +
      "Math.abs((" + link + ").getBoundingClientRect().top - " + JSON.stringify(top) + ") <= 2",
      "Back did not restore the " + description + " link and reading position");
  }
  const desktop = viewports.find((viewport) => !viewport.mobile) ?? viewports[0];
  const phone = viewports.find((viewport) => viewport.mobile);
  for (const viewport of [desktop, phone].filter(Boolean)) {
    await setViewportAndTheme(tab, viewport, themes[0]);
    async function capture(state) {
      if (!captureDir || viewport !== desktop) return;
      for (const size of viewports) {
        for (const theme of themes) {
          await setViewportAndTheme(tab, size, theme);
          const dimensions = await evaluate(tab, `(() => {
            const paper = document.querySelector(".doc-paper");
            const box = paper?.getBoundingClientRect();
            const linkOutside = Array.from(paper?.querySelectorAll("a[data-document-link]") ?? []).some(link => {
              const rect = link.getBoundingClientRect();
              return rect.width > 0 && (rect.left < 0 || rect.right > innerWidth + 1);
            });
            return { left: box?.left, right: box?.right, viewport: innerWidth,
              pageWidth: document.documentElement.scrollWidth, linkOutside };
          })()`);
          const prefix = saved === null ? "current-" : "";
          await capturePNG(tab, path.join(captureDir, "answer-receipt", prefix + state + "-" + size.name + "-" + theme + ".png"));
          if (dimensions.left === undefined || dimensions.left < 0 || dimensions.right > dimensions.viewport + 1 ||
              dimensions.pageWidth > dimensions.viewport + 1 || dimensions.linkOutside) {
            throw new Error(state + " overflowed at " + size.name + " in " + theme + ": " + JSON.stringify(dimensions));
          }
        }
      }
      await setViewportAndTheme(tab, viewport, themes[0]);
    }
    await navigate(tab, inspection);
    await ready("document.querySelector('.doc-paper')?.textContent.includes('Members collect a hold')",
      "The source proposal did not open before following its reference");
    await capture("proposal-repository-link");
    await place(authored);
    await evaluate(tab, "(" + authored + ").click()");
    await ready(headingIsFocused("retries-recovery") + " && " + headingIsHighlighted("retries-recovery") +
      " && !document.querySelector('.doc-paper [role=status]')?.textContent.includes('linked section is missing')",
      "The authored link did not focus and highlight its compatible heading");
    await capture("authored-compatible-section");
    await evaluate(tab, "history.back()");
    await ready("!new URLSearchParams(location.search).has('section') || new URLSearchParams(location.search).get('section') === " +
      JSON.stringify(inspectionParams.get("section")), "Back did not reopen the source proposal section");
    await ready("Boolean(" + reference + ")", "The saved proposal did not link to its committed pickup reference");
    const originTop = await place(reference);
    const referenceURL = await evaluate(tab, "(" + reference + ").href");
    const commit = new URL(referenceURL).searchParams.get("repository-document");
    if (!commit || new URL(referenceURL).searchParams.get("version") !== saved) {
      throw new Error("The reference link did not preserve the saved design and document baseline");
    }
    await evaluate(tab, "(" + reference + ").click()");
    await ready(scope(commit) + " && " + headingIsFocused("hours-holidays") + " && " + headingIsHighlighted("hours-holidays"),
      "The committed reference did not open at its exact repository heading");
    const versionLink = await evaluate(tab, `(() => {
      const eyebrow = document.querySelector(".design-studio-eyebrow");
      return { text: eyebrow?.textContent.trim(), href: eyebrow?.querySelector("a")?.href };
    })()`);
    if (saved === null && versionLink.text?.includes("Agreed version")) {
      throw new Error("A reference made the unagreed proposal look agreed");
    }
    if (versionLink.href && new URL(versionLink.href).searchParams.has("repository-document")) {
      throw new Error("Go to latest carried the previous repository document binding");
    }
    await capture("saved-repository-reference");
    const repeatTop = await place(repeated);
    await evaluate(tab, "(" + repeated + ").click()");
    await ready(scope(commit) + " && " + headingIsFocused("hours-holidays-1") + " && " + headingIsHighlighted("hours-holidays-1"),
      "The repeated repository heading did not open its exact second section");
    await backTo(repeated, repeatTop, "repeated heading");
    const nestedTop = await place(desk);
    await evaluate(tab, "(" + desk + ").click()");
    await ready(scope(commit) + " && " + headingIsFocused("pickup-steps") +
      " && document.querySelector('.doc-paper').textContent.includes('Bring your reservation number')",
      "The nested reference did not read from the same saved repository baseline");
    await capture("nested-repository-reference");
    await backTo(desk, nestedTop, "nested");
    await evaluate(tab, "(" + missing + ").click()");
    await ready(scope(commit) + " && document.querySelector('.doc-paper [role=status]')?.textContent.includes('linked section is missing') && " +
      "document.querySelector('.doc-paper').textContent.includes('Bring your reservation number')",
      "A missing section must keep the committed document readable and explain the missing target");
    await capture("repository-section-missing");
    await evaluate(tab, "history.back()");
    await ready("document.activeElement === (" + missing + ")", "Back did not restore the missing-section link");
    await backTo(reference, originTop, "original proposal");
    await evaluate(tab, "history.forward()");
    await ready(scope(commit) + " && Boolean(" + desk + ")", "Forward did not reopen the saved repository reference");
    await navigate(tab, referenceURL);
    await ready(scope(commit) + " && " + headingIsFocused("hours-holidays"),
      "A direct reference reopened a different design, baseline, or heading");

    const stale = new URL(referenceURL);
    stale.searchParams.set("repository-document", "a".repeat(40));
    await navigate(tab, stale.href);
    const reopen = "Array.from(document.querySelectorAll('.doc-paper [role=status] a')).find(link => link.textContent === 'Reopen document')";
    const staleNotice = "document.querySelector('.doc-paper [role=status]')?.textContent.includes(" +
      "'This design now uses a different version of the repository.') && Boolean(" + reopen + ")";
    await ready(staleNotice, "The stale reference did not explain the changed repository version and offer to reopen");
    await capture("repository-reference-stale");
    const markdown = "Array.from(document.querySelectorAll('.doc-mode a')).find(link => link.textContent === 'Markdown')";
    await evaluate(tab, "(" + markdown + ").click()");
    await ready("(" + markdown + ").getAttribute('aria-current') !== null && " + staleNotice +
      " && document.querySelector('.doc-markdown-source') === null",
      "The stale Markdown tab did not keep the repository warning and recovery action visible");
    await capture("repository-markdown-stale");
    await evaluate(tab, "(" + reopen + ").click()");
    await ready(scope(commit) + " && " + headingIsFocused("hours-holidays") +
      " && document.querySelector('.doc-markdown-source')?.textContent.includes('## Hours & holidays')",
      "Reopening the stale Markdown did not restore the committed source and focus its heading");
    await capture("saved-repository-markdown");
  }
}

// Check the finalized proposal and its recorded answers at every capture
// size and theme, including when the run does not save screenshots.
async function captureFinalizedAnswers(tab, viewports, themes, captureDir) {
  const overview = `Array.from(document.querySelectorAll("a")).find(link =>
    link.textContent.trim() === "Overview" && new URL(link.href).searchParams.has("revision"))`;
  const opener = `Array.from(document.querySelectorAll(".walk-foot button")).find(button =>
    /answers?$|decisions$/.test(button.textContent.trim()))`;

  // This revision has saved answers, even if a question also appears.
  async function openOverview(label) {
    await evaluate(tab, `(${overview})?.click()`);
    const ready = await until(tab, `new URL(location.href).searchParams.has("revision") && Boolean(${opener})`);
    if (ready.timed_out) throw new Error(`answer-receipt: the finalized proposal offers no answers link on ${label}`);
  }

  // A pressed link must reveal the saved entries in the rail beside the proposal.
  async function openAnswers(label) {
    await evaluate(tab, `(${opener}).click()`);
    const opened = await until(tab, `(${opener})?.getAttribute("aria-pressed") === "true" &&
      document.querySelector('.dp[data-place="rail"] .dp-entry') !== null`);
    if (opened.timed_out) throw new Error(`answer-receipt: the answers pane did not open on ${label}`);
  }

  // One reading detail at a time: opening the review record clears the
  // answers detail, so closing the review returns to the rail instead
  // of resurrecting the answers pane under it.
  await openOverview("the first visit");
  await openAnswers("the first visit");
  const reviewAction = 'Array.from(document.querySelectorAll("main button")).find(button => /^\\d+ review findings?$/.test(button.textContent.trim()))';
  if ((await until(tab, `Boolean(${reviewAction})`)).timed_out) {
    throw new Error("answer-receipt: the finalized proposal offers no review findings action");
  }
  await evaluate(tab, `${reviewAction}.click(), true`);
  if ((await until(tab, "document.querySelector('.dp[data-place=\"rail\"] h2')?.textContent.includes('Independent review')")).timed_out) {
    throw new Error("answer-receipt: the review record did not replace the answers pane");
  }
  await evaluate(tab, `document.querySelector('.dp [aria-label="Close Independent review"]')?.click(), true`);
  if ((await until(tab, `document.querySelector('.dp') === null && document.activeElement === ${reviewAction}`)).timed_out) {
    throw new Error("answer-receipt: closing the review did not return focus to the proposal action");
  }
  if ((await evaluate(tab, `(${opener})?.getAttribute('aria-pressed')`)) !== "false") {
    throw new Error("answer-receipt: the answers link stayed pressed after the review opened over it");
  }
  for (const viewport of viewports.filter(({ name }) =>
    ["wide", "desktop", "laptop", "phone"].includes(name))) {
    for (const theme of themes) {
      await setViewportAndTheme(tab, viewport, theme);
      const label = `${viewport.name}-${theme}`;
      await openOverview(label);
      if (captureDir) await capturePNG(tab, path.join(captureDir, "answer-receipt", `finalized-decision-${label}.png`));
      await openAnswers(label);
      // The rail's top follows scrolling. Only time-based animations, including
      // the pane's entrance, can finish while the person is reading it.
      await waitForFiniteAnimations(tab, "document.getAnimations().filter(a => a.timeline instanceof DocumentTimeline)", label);
      if (captureDir) await capturePNG(tab, path.join(captureDir, "answer-receipt", `finalized-answers-${label}.png`));
      await evaluate(tab, `document.querySelector(".dp .dp-back").click()`);
      const closed = await until(tab, `document.querySelector(".dp") === null && (${opener})?.getAttribute("aria-pressed") === "false"`);
      if (closed.timed_out) throw new Error(`answer-receipt: Back did not close the answers pane on ${label}`);
    }
  }
  await setViewportAndTheme(tab, viewports[0], themes[0]);
}

// Check the saved update's status on the layouts where the person can act on it.
async function checkAnswerPickup(tab, viewports, themes, taken) {
  const label = taken ? "The Architect has taken your answers" : "Saved · waiting for the Architect to pick it up";
  for (const viewport of viewports.filter(({width}) => width === 1440 || width === 390)) {
    for (const theme of themes) {
      await setViewportAndTheme(tab, viewport, theme);
      const receipt = await until(tab, `document.querySelector(".answer-receipt-result [role=status]")?.textContent === ${JSON.stringify(label)}`);
      if (receipt.timed_out) throw new Error(`answer-receipt: expected ${label} at ${viewport.width}px in ${theme}`);
    }
  }
  await setViewportAndTheme(tab, viewports[0], themes[0]);
}

// typeAnswerDraft edits words in the open answer field without submitting them.
async function typeAnswerDraft(tab, words) {
  await evaluate(tab, `(() => {
    const field = document.querySelector(".ui-question-card textarea");
    const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value").set;
    setter.call(field, ${JSON.stringify(words)});
    field.dispatchEvent(new Event("input", { bubbles: true }));
  })()`);
}

// changeTakenAnswer requires explicit permission to send a second update.
async function changeTakenAnswer(tab) {
  const action = (label) => `[...document.querySelectorAll(".answer-receipt-editor .workspace-actions button")]
    .find(button => button.textContent.trim() === ${JSON.stringify(label)})`;
  const holdAction = (label) => `Array.from(document.querySelectorAll(
    '.answer-receipt li[data-answer-key="hold_window"] > button:not(:disabled)'))
    .find(button => button.innerText.trim() === ${JSON.stringify(label)})`;
  const change = holdAction("Change");
  const url = await evaluate(tab, "location.href");
  const first = await evaluate(tab, 'document.querySelector(".answer-receipt").dataset.answerUpdate');
  const before = tab.decisionAnswerRequests;
  const editsBefore = tab.answerEditRequests;
  await evaluate(tab, `(${change}).click()`);
  const editor = await until(tab, 'document.querySelectorAll(".ui-question-pick").length === 2');
  if (editor.timed_out) throw new Error("answer-receipt: the accepted answer could not be changed");
  await evaluate(tab, 'document.querySelectorAll(".ui-question-pick")[1].click()');
  const staged = await until(tab, `(${action("Save answer")})?.matches(":enabled")`);
  if (staged.timed_out || tab.decisionAnswerRequests !== before || tab.answerEditRequests !== editsBefore) {
    throw new Error("answer-receipt: choosing a replacement must stage it without posting");
  }
  await evaluate(tab, `(${action("Save answer")}).click()`);
  const offer = await until(tab, `(${action("Send as a new answer")})?.matches(":enabled") &&
    document.querySelector(".answer-receipt-editor")?.innerText.includes("The Architect has started on these answers.")`);
  if (offer.timed_out || tab.decisionAnswerRequests !== before || tab.answerEditRequests !== editsBefore + 1) {
    throw new Error("answer-receipt: an already-taken update must wait for the person's confirmation before sending again");
  }
  await evaluate(tab, `(${action("Send as a new answer")}).click()`);
  const second = await until(tab, `(() => {
    const receipt = document.querySelector(".answer-receipt");
    return receipt?.dataset.answerUpdate && receipt.dataset.answerUpdate !== ${JSON.stringify(first)} &&
      receipt.innerText.includes("Three full days");
  })()`);
  if (second.timed_out || tab.decisionAnswerRequests !== before + 1) {
    throw new Error("answer-receipt: confirming the change did not queue a different saved update");
  }
  const laterURL = await evaluate(tab, "location.href");
  const later = await evaluate(tab, 'document.querySelector(".answer-receipt").dataset.answerUpdate');
  await evaluate(tab, `(${change}).click()`);
  const editLater = await until(tab, 'document.querySelector(".ui-question-card textarea") !== null');
  if (editLater.timed_out) throw new Error("answer-receipt: the later answer cannot be edited");
  await typeAnswerDraft(tab, "Check branch hours.");
  await navigate(tab, url);
  const reopened = await until(tab, `document.querySelector(".answer-receipt")?.dataset.answerUpdate === ${JSON.stringify(first)} &&
    document.querySelector(".answer-receipt").innerText.includes("One full day")`);
  if (reopened.timed_out) throw new Error("answer-receipt: changing a taken answer replaced its original receipt");
  await evaluate(tab, `(${change}).click()`);
  const originalEditor = await until(tab, 'document.querySelector(".ui-question-card textarea") !== null');
  if (originalEditor.timed_out || await evaluate(tab, 'document.querySelector(".ui-question-card textarea").value') !== "") {
    throw new Error("answer-receipt: the later update's draft leaked into the original update");
  }
  const originalSelection = await evaluate(tab,
    'document.querySelector(".answer-receipt-editor .ui-question-pick[aria-pressed=true] strong")?.textContent');
  if (originalSelection !== "One full day") {
    throw new Error("answer-receipt: the original editor showed the other update's answer");
  }
  await navigate(tab, laterURL);
  const laterReceipt = await until(tab, 'document.querySelector(".answer-receipt")?.innerText.includes("Three full days")');
  if (laterReceipt.timed_out) throw new Error("answer-receipt: the later update did not reopen");
  await evaluate(tab, `(${holdAction("Unsent change · Open")}).click()`);
  const restoredDraft = await until(tab, 'document.querySelector(".ui-question-card textarea")?.value === "Check branch hours."');
  if (restoredDraft.timed_out) throw new Error("answer-receipt: the later draft was lost on reopen");
  await navigate(tab, url);
  const originalReceipt = await until(tab, `document.querySelector(".answer-receipt")?.dataset.answerUpdate === ${JSON.stringify(first)}`);
  if (originalReceipt.timed_out) throw new Error("answer-receipt: the original update did not reopen");
  await evaluate(tab, `(${change}).click()`);
  const editOriginal = await until(tab, 'document.querySelector(".ui-question-card textarea") !== null');
  if (editOriginal.timed_out) throw new Error("answer-receipt: the original editor did not open");
  await typeAnswerDraft(tab, "Check how long the original hold lasts.");
  await evaluate(tab, `(${action("Cancel")}).click()`);
  const closed = await until(tab, '!document.querySelector(".answer-receipt-editor")');
  if (closed.timed_out) throw new Error("answer-receipt: closing the editor kept it open");
  return later;
}

async function runScenario(dt, input, activeOrigin, scenarioName) {
  const viewports = input.viewports && input.viewports.length ? input.viewports : DEFAULT_VIEWPORTS;
  const themes = input.themes && input.themes.length ? input.themes : DEFAULT_THEMES;
  const captureDir = input.capture_directory || "";
  const primaryVP = viewports[0];
  const primaryTheme = themes[0];
  const reviewUpdatedProposal = `Array.from(document.querySelectorAll("main button:not(:disabled)"))
    .find(button => button.textContent.trim() === "Review updated proposal" && button.getClientRects().length > 0)`;

  // Reuse the active server if freshly initialized at step 0 for this scenario;
  // otherwise switch to a fresh project server on a new loopback origin.
  const setupStarted = performance.now();
  let state = await uxRequest(activeOrigin, "GET", "/__ux/state");
  if (state.scenario !== scenarioName || state.step_index !== 0) {
    state = await uxRequest(activeOrigin, "POST", "/__ux/scenario", { name: scenarioName });
  }
  const origin = state.origin || activeOrigin;
  const journeyStarted = performance.now();
  const { url } = await uxRequest(origin, "POST", "/__ux/link");

  const tab = await openTab(dt);
  await setViewportAndTheme(tab, primaryVP, primaryTheme);
  await navigate(tab, url);
  if (scenarioName === "identity-wake-spoof") await checkLaunchModelsHandoff(tab);
  await openScenarioStart(tab, origin, scenarioName, state);
  if (scenarioName === "verify-repair-recovery") await checkStartupReviewPane(tab, origin, captureDir);
  if (scenarioName === "build-turn-pause") await observeWorkspaceMotion(tab);

  const stepsReport = [];
  const extraViews = [];
  let prevWorkers = {};
  let sawFailureBeforePass = false;
  let replyAction = null;
  let replacementReply = null;
  let dismissCheck = null;
  let phoneDraftCheck = null;
  let hideCheck = null;
  let queueScaleCheck = null;
  let failedDesignChecks = null;
  let lookalikeSender = "";
  let draftPreservation = null;
  let activityReader = null;
  let minimumTerminal = null;
  let reducedBuildReader = null;
  let validateAction = null;

  // recordStep reports one transition. A composite check or deliberate click
  // can supply its own metrics without running the viewport loop.
  const recordStep = async (
    currentState, phaseLabel, beforeSnapshot, beforeCapture, afterCapture, liveMetrics,
    { measureViewports = true, expectedStepperDeltaX } = {},
  ) => {
    const metrics = liveMetrics ?? await collectMetrics(tab);
    const { viewportMetrics, captures } = !measureViewports ? { viewportMetrics: {}, captures: [] } : await measureAndCaptureViewports(
      tab,
      captureDir,
      scenarioName,
      String(currentState.step_index).padStart(2, "0") + "-" + String(currentState.step_name || "step").replace(/[^a-z0-9_-]+/gi, "-"),
      viewports,
      themes
    );

    // Check 1-second stopwatch ticking by sampling status text 1.15s apart when a stopwatch pattern appears.
    let tickedOverOneSecond = false;
    if (metrics.stopwatch_matches.length > 0) {
      const firstStatus = metrics.status_snapshot;
      await sleep(1150);
      const second = await collectMetrics(tab);
      tickedOverOneSecond = second.status_snapshot !== firstStatus;
    }

    const routeChanged = Boolean(beforeSnapshot && beforeSnapshot.route !== metrics.route);
    const anchorDeltas = beforeSnapshot && !routeChanged ? diffAnchors(beforeSnapshot.anchors, metrics.anchors) : [];
    if (expectedStepperDeltaX !== undefined) {
      const stepper = anchorDeltas.find((delta) => delta.anchor === "stage_stepper");
      if (stepper !== undefined) stepper.expected_delta_x = expectedStepperDeltaX;
      else if (Math.abs(expectedStepperDeltaX) > 1) throw new Error("The request stepper did not move with its header");
    }
    const scopedShifts = metrics.shift_since === beforeSnapshot?.shift_sample_at && beforeSnapshot !== null;
    const clsDelta = beforeSnapshot && !routeChanged
      ? Math.round((metrics.cls_total - (scopedShifts ? 0 : beforeSnapshot.cls_total)) * 10000) / 10000 : 0;
    const stageCLSDelta = beforeSnapshot && !routeChanged
      ? Math.round((metrics.cls_stage - (scopedShifts ? 0 : beforeSnapshot.cls_stage)) * 10000) / 10000 : 0;

    const vanishedWorkers = routeChanged
      ? []
      : detectVanishedWorkers(prevWorkers, metrics.checklists_by_worker, currentState.step_name);
    const checklistVanished = vanishedWorkers.length > 0;

    if (metrics.failure_notices.length > 0) {
      sawFailureBeforePass = true;
    }
    const failureVanished =
      !routeChanged &&
      sawFailureBeforePass &&
      !/pass|complete|merged|validate/i.test(String(currentState.step_name || "")) &&
      metrics.failure_notices.length === 0;
    if (scenarioName === "verify-repair-recovery" &&
        ["repair-assignment-read", "repair-in-progress", "repair-workers-idle"].includes(currentState.step_name)) {
      if (!hasSavedRepairEvidence(metrics)) {
        throw new Error(`verify-repair-recovery: the saved run and its diagnostic must stay visible during ${currentState.step_name}`);
      }
    }

    prevWorkers = metrics.checklists_by_worker || {};

    stepsReport.push({
      step_index: currentState.step_index,
      step_name: currentState.step_name,
      phase: phaseLabel,
      summary: currentState.summary || "",
      workspace_version: currentState.workspace_version || "",
      route_changed: routeChanged,
      cls_delta: clsDelta,
      stage_cls_delta: stageCLSDelta,
      stage_scroll_delta: beforeSnapshot ? metrics.stage_scroll_top - beforeSnapshot.stage_scroll_top : 0,
      body_scroll_delta: beforeSnapshot ? metrics.body_scroll_top - beforeSnapshot.body_scroll_top : 0,
      document_scroll_delta: beforeSnapshot ? metrics.document_scroll_top - beforeSnapshot.document_scroll_top : 0,
      anchor_deltas: anchorDeltas,
      checklist_vanished: checklistVanished,
      vanished_workers: vanishedWorkers,
      failure_vanished: failureVanished,
      ticked_over_1s: tickedOverOneSecond,
      activity_open_before: beforeSnapshot ? beforeSnapshot.activity_panel?.reserved === true : false,
      activity_open_after: metrics.activity_panel?.reserved === true,
      viewport_width_before: beforeSnapshot ? beforeSnapshot.viewport_width : 0,
      panel_toggles_before: beforeSnapshot ? beforeSnapshot.panel_toggles : 0,
      panel_toggles_after: metrics.panel_toggles,
      journey_before: beforeSnapshot ? beforeSnapshot.journey_present : false,
      main_class_before: beforeSnapshot ? beforeSnapshot.main_class : "",
      walk_ready_before: beforeSnapshot ? beforeSnapshot.walk_ready : false,
      scroll_diag_before: beforeSnapshot ? beforeSnapshot.scroll_diag : "",

      before_capture: beforeCapture || undefined,
      after_capture: afterCapture || undefined,
      metrics,
      viewport_metrics: viewportMetrics,
      captures,
    });
  };

  if (scenarioName === "reopen-architect-delivery") {
    const savedBrief = await until(tab, `document.querySelector("main")?.innerText.includes(
      "Add draft reservations to the library service.")`);
    if (savedBrief.timed_out) {
      throw new Error("The reopened project lost the saved brief");
    }
    await setQuestionActivity(tab, true);
    const report = await until(tab, `(() => {
      const role = document.querySelector('.activity-panel-role[aria-label="Architect"][data-status="stopped"]');
      const status = role?.querySelector(".activity-panel-state");
      const history = status?.querySelector("span")?.textContent.trim() ?? "";
      const actions = Array.from(role?.querySelectorAll("button") ?? [], button => button.textContent.trim());
      return role?.getClientRects().length > 0 && status?.firstChild?.textContent.trim() === "Stopped before finishing" &&
        /Last report.+Compare expiry options \\(2 of 2\\)/s.test(history) &&
        !role.hasAttribute("data-activity-working") && !role.querySelector(".activity-panel-checklist") &&
        actions.includes("Restart") && !actions.includes("Open terminal");
    })()`);
    if (report.timed_out) {
      const cards = await evaluate(tab, `Array.from(document.querySelectorAll(".activity-panel-role"), role => ({
        text: role.innerText,
        visible: role.getClientRects().length > 0,
        working: role.hasAttribute("data-activity-working"),
        actions: Array.from(role.querySelectorAll("button"), button => button.textContent.trim()),
      }))`);
      throw new Error("The stopped Architect must show the saved step and count as past work, without a terminal: " + JSON.stringify(cards));
    }
    await measureAndCaptureViewports(tab, captureDir, scenarioName, "stopped-report", viewports, themes);
    await setQuestionActivity(tab, false);
    await verifyDockTabs(tab, viewports, primaryTheme, false, captureDir);
  }

  let answerBefore;
  let answerDetailsBefore;
  let waitingAnswerID;
  let repairAttemptBefore;
  const repairAttempt = "#build-stage-detail .build-attempt-card[data-tone='failed']";
  const repairViewports = [...viewports, { name: "narrow-phone", width: 340, height: 800, mobile: true }];
  if (scenarioName === "answer-receipt") {
    await recordStep(state, "initial", null, "", "");
    state = await checkPhoneQuestionEntries(tab, dt, origin, state, viewports, themes, captureDir);
    const question = await until(tab, 'document.querySelector(".ui-question-pick") !== null');
    if (question.timed_out) throw new Error("answer-receipt: the saved proposal did not open");
    // Open the exact proposal before the refresh so a focused choice can
    // remain on the revision the person is reading.
    await evaluate(tab, `Array.from(document.querySelectorAll("a")).find(link =>
      link.textContent.trim() === "Overview" && new URL(link.href).searchParams.has("revision"))?.click()`);
    const exact = await until(tab, `new URL(location.href).searchParams.has("revision") &&
      document.querySelector(".ui-question-pick") !== null`);
    if (exact.timed_out) throw new Error("answer-receipt: could not open the exact proposal");
    await keepAndReopenProposal(tab, viewports, themes, captureDir);
    await recordStep(state, "live", null, "", "");
  }

  // Step 0 (initial rendered state).
  let inspectionReference;
  let failedCheckReply;
  let verificationBeforeAssignment;
  if (scenarioName !== "answer-receipt") await recordStep(state, "initial", null, "", "");

  // Step through every subsequent milestone cleanly.
  while (!state.done) {
    if (scenarioName === "verify-repair-recovery" && state.step_name === "repair-assignment-read") {
      failedCheckReply = await replyToFailedCheck(tab, verificationBeforeAssignment, captureDir, viewports, themes);
    }
    // 1. Perform any user browser gesture required BEFORE advancing the server milestone,
    // so the pre-step snapshot reflects the clean state immediately before POST /__ux/step.
    if (scenarioName === "answer-receipt" && state.step_name === "proposal-with-choices") {
      await checkActivityChannelPost(tab, viewports, themes, captureDir);
      await setViewportAndTheme(tab, primaryVP, primaryTheme);
      await checkQuestionFlowList(tab);
    }
    if (scenarioName === "answer-receipt" && state.step_name === "answers-taken") {
      await checkAnswerPickup(tab, viewports, themes, true);
      waitingAnswerID = await changeTakenAnswer(tab);
      [answerDetailsBefore] = await elementAnchors(tab, viewports, themes, ".walk-foot");
    }
    if (scenarioName === "verify-repair-recovery" && state.step_name === "repair-awaiting-worker") {
      await evaluate(tab, 'document.querySelector("[data-build-stage=verify]").click()');
      const blocked = await until(tab, `(() => {
        const pane = document.querySelector("#build-stage-detail");
        const activity = document.querySelector(".workspace-activity-panel");
        return pane?.querySelector(".build-attempt-card[data-tone=failed]")?.innerText.includes("Run #1") &&
          /Builder.*loans/.test(activity?.textContent ?? "") &&
          Array.from(activity.querySelectorAll("button")).some(button => button.textContent.trim() === "Respond");
      })()`);
      if (blocked.timed_out) throw new Error("Verify must show the failed attempt while Activity offers the blocked Loans Builder's terminal");
      const stageTerminal = await evaluate(tab, `Array.from(document.querySelectorAll("#build-stage-detail button"))
        .some(button => ["Open terminal", "Respond"].includes(button.textContent.trim()))`);
      if (stageTerminal) throw new Error("Verify duplicated the terminal action from Activity and Needs you");
      await evaluate(tab, 'document.querySelector("#highbay-needs-you-toggle").click()');
      const needsYouWorker = `Array.from(document.querySelectorAll("#highbay-needs-you-tray .needs-you-tray-row button"))
        .find(button => /Builder.*loans/.test(button.textContent))`;
      const needsYou = await until(tab, `Boolean(${needsYouWorker})`);
      if (needsYou.timed_out) throw new Error("Needs you must include the same blocked Loans Builder");
      await evaluate(tab, `(${needsYouWorker}).click()`);
      const terminal = await until(tab, `(() => {
        const title = document.getElementById("build-tab-service:loans")?.getAttribute("aria-label");
        const pane = document.querySelector('[data-detail-pane]:has([data-response-kind="terminal"])');
        return pane?.querySelector("h2")?.textContent === "Builder · " + title &&
          pane.querySelector(".xterm-rows")?.textContent.includes("Highbay scripted agent");
      })()`);
      if (terminal.timed_out) throw new Error("Needs you must open Respond on the blocked Loans Builder's terminal");
      await evaluate(tab, `Array.from(document.querySelectorAll('[data-detail-pane]:has([data-response-pane]) .dp-close, [data-detail-pane]:has([data-response-pane]) .dp-back'))
        .find(button => button.getClientRects().length > 0)?.click()`);
      // The repair waits on the person: Verify names the Builder whose terminal
      // waits for them and opens its row, which says why beside its terminal.
      const waiting = await until(tab, `(() => {
        const title = document.getElementById("build-tab-service:loans")?.getAttribute("aria-label");
        const note = Array.from(document.querySelectorAll("#build-stage-detail .build-detail-note"))
          .find(item => item.textContent.includes(" is waiting for you."));
        const open = Array.from(note?.querySelectorAll("button") ?? [])
          .filter(button => button.textContent.trim().startsWith("Open "));
        return typeof title === "string" && note !== undefined &&
          note.textContent.includes("Builder · " + title + " is waiting for you.") &&
          !note.textContent.includes("Builders are repairing") &&
          open.length === 1 && open[0].textContent.trim() === "Open " + title;
      })()`);
      if (waiting.timed_out) throw new Error("Verify must name the Loans Builder that waits for the person and open its row");
      const phone = viewports.find(viewport => viewport.mobile);
      if (captureDir && phone !== undefined) {
        // On a phone the note sits below the list: keep a frame of it in view,
        // then put back every pane it scrolled so later anchors stay comparable.
        const note = `Array.from(document.querySelectorAll("#build-stage-detail .build-detail-note"))
          .find(item => item.textContent.includes(" is waiting for you."))`;
        await evaluate(tab, `(() => {
          const panes = [];
          for (let pane = (${note}).parentElement; pane !== null; pane = pane.parentElement) panes.push([pane, pane.scrollTop]);
          window.__noteScrollPanes = panes;
        })()`);
        for (const theme of themes) {
          await setViewportAndTheme(tab, phone, theme);
          await evaluate(tab, `(${note}).scrollIntoView({ block: "center", behavior: "instant" })`);
          await waitForPaint(tab);
          await capturePNG(tab, path.join(captureDir, scenarioName, `repair-awaiting-worker-note-${phone.name}-${theme}.png`));
        }
        await setViewportAndTheme(tab, primaryVP, primaryTheme);
        await evaluate(tab, `window.__noteScrollPanes.forEach(([pane, top]) => { pane.scrollTop = top; });
          delete window.__noteScrollPanes`);
        await waitForPaint(tab);
      }
      // The page scrolls in body, not the document element: compare where the
      // list sits on screen, which moves whichever element scrolls.
      const listTop = 'document.querySelector(".build-list").getBoundingClientRect().top';
      const listBefore = await evaluate(tab, listTop);
      await evaluate(tab, `Array.from(document.querySelectorAll("#build-stage-detail .build-detail-note button"))
        .find(button => button.textContent.trim().startsWith("Open ")).click()`);
      const reason = await until(tab, `(() => {
        const pane = document.querySelector("#build-stage-detail");
        return pane?.getAttribute("data-build-row") === "service:loans" &&
          pane.textContent.includes("Waiting for your input");
      })()`);
      if (reason.timed_out) {
        throw new Error("the Loans row opened from Verify must say it waits for the person's input");
      }
      await waitForPaint(tab);
      const listAfter = await evaluate(tab, listTop);
      if (Math.abs(listAfter - listBefore) > 1) {
        const bodyScroll = await evaluate(tab, "document.body.scrollTop");
        throw new Error(`opening the Loans row from Verify moved the page from ${listBefore} to ${listAfter} ` +
          `(body scrolled to ${bodyScroll}) while the detail sits beside the list`);
      }
      await evaluate(tab, 'document.querySelector("[data-build-stage=verify]").click()');
      const verifyAgain = await until(tab, `document.querySelector("#build-stage-detail")?.getAttribute("data-build-row") === "verify"`);
      if (verifyAgain.timed_out) throw new Error("Verify did not reopen after the Loans row");
      [repairAttemptBefore] = await elementAnchors(tab, repairViewports, themes, repairAttempt);
      verificationBeforeAssignment = await evaluate(tab, `(() => {
        const rows = Array.from(document.querySelectorAll('#build-stage-detail li[data-verification-check]'));
        const hasReply = rows.some(row => Array.from(row.querySelectorAll('button'))
          .some(button => button.textContent.trim() === 'Reply'));
        if (rows.length === 0 || hasReply) throw new Error('Verify must show the public checks before offering a reply to a Builder');
        return { runID: rows[0].dataset.verificationRun, timeOrigin: performance.timeOrigin };
      })()`);
    }
    if (scenarioName === "reopen-architect-delivery" && state.step_name === "project-reopened") {
      const sentBefore = tab.sentMessageRequests;
      replyAction = await exerciseIdentityReply(
        tab,
        "Should reservations expire at closing time or after 24 hours?",
        "Expire reservations after 24 hours.",
        { prefer: "needs_you" }
      );
      replyAction.request_count = tab.sentMessageRequests - sentBefore;
      const opened = await evaluate(tab, `(() => {
        const link = Array.from(document.querySelectorAll(".response-confirmation button"))
          .find(button => button.textContent.trim() === "View reply in Project channel");
        link?.click();
        return link !== undefined;
      })()`);
      if (!opened) throw new Error("Respond did not offer a link to the posted answer");
      const channel = await until(tab, 'document.querySelector("#highbay-agents[data-tab=channel] .channel-line[data-highlighted]")?.textContent.includes("Expire reservations after 24 hours.")');
      if (channel.timed_out) throw new Error("The reopened project's reply receipt did not open the posted answer");
      await waitForRenderedVersion(tab, origin, `${scenarioName}/after-reply`);
    }
    if (scenarioName === "identity-wake-spoof" && state.step_name === "long-notice-posted" && dismissCheck === null) {
      dismissCheck = await exerciseLongNoticeDismiss(tab, origin, captureDir, scenarioName, viewports, themes);
    }
    if (scenarioName === "identity-wake-spoof" && state.step_name === "question-posted" && replyAction === null) {
      replyAction = await exerciseIdentityReply(
        tab,
        "Should reservations expire at closing time or after 24 hours?",
        "Expire reservations after 24 hours.",
        {
          prefer: "arrival_toast",
          captureDir,
          capturePrefix: "reply-prebound",
          scenarioName,
          viewports,
          themes,
        }
      );
      await waitForRenderedVersion(tab, origin, `${scenarioName}/after-user-reply`);
      await waitForReplyReturn(tab);
    }
    if (scenarioName === "identity-wake-spoof" && state.step_name === "answer-observed") {
      await selectDockTab(tab, "Project channel");
      await checkChannelRecipientCloses(tab);
      await checkQuickMessageHandoff(tab);
      await checkChannelMentions(tab, viewports, themes);
      // Close the Agents dock before replacement Architect posts so the replacement
      // arrival measures an unobstructed stage and tests explicit Hide + NeedsYouTray.
      await closeAgentsDock(tab);
    }
    if (scenarioName === "identity-wake-spoof" && state.step_name === "architect-replaced" && replacementReply === null) {
      hideCheck = await exerciseExplicitToastHide(tab);
      replacementReply = await exerciseIdentityReply(
        tab,
        "Should the reminder name the branch library?",
        "Include the branch library in the reminder.",
        { prefer: "needs_you" }
      );
      await waitForRenderedVersion(tab, origin, `${scenarioName}/after-replacement-reply`);
      await waitForReplyReturn(tab);
    }
    if (scenarioName === "identity-wake-spoof" && state.step_name === "lookalike-posted") {
      // Close the Agents dock before queue-scale-posted so the 16-item NeedsYouTray
      // opens cleanly over an unobstructed stage without lookalike channel noise.
      await closeAgentsDock(tab);
    }
    if (scenarioName === "verify-repair-recovery" && state.step_name === "verification-failed") {
      extraViews.push(await visitFailedResult(tab, origin, captureDir, scenarioName, viewports, themes));
    }
    if (scenarioName === "verify-repair-recovery" && state.step_name === "verification-passed" && validateAction === null) {
      await checkSavedReplyLine(tab, failedCheckReply, captureDir, viewports, themes);
      const { action, nextState } = await approveAndMergeInValidate(tab, origin, captureDir, scenarioName, viewports, themes);
      if (Array.isArray(action.tab_views)) {
        extraViews.push(...action.tab_views);
      }
      state = nextState;
      validateAction = action;
      await waitForRenderedVersion(tab, origin, `${scenarioName}/after-approve-merge`);
    }
    if (scenarioName === "verify-repair-recovery" && state.step_name === "merged") {
      extraViews.push(...(await visitProjectHomeAfterMerge(tab, captureDir, scenarioName, viewports, themes)));
      extraViews.push(...(await reopenCompletedProject(tab, origin, captureDir, scenarioName, viewports, themes)));
    }
    if (scenarioName === "build-turn-pause" && state.step_name === "workers-between-turns") {
      await checkTerminalRoomChange(tab, minimumTerminal, false, "the Builder stops waiting",
        captureDir && path.join(captureDir, scenarioName, `builder-terminal-stops-waiting-${primaryTheme}.png`));
      await closeMinimumBuilderTerminal(tab, minimumTerminal);
      minimumTerminal = null;
      const work = await openTab(dt);
      try {
        await setViewportAndTheme(work, primaryVP, primaryTheme);
        await navigate(work, origin + "/views");
        await waitForRenderedVersion(work, origin, "workers between turns on Work");
        await setQuestionActivity(work, true);
        const activity = await evaluate(work, `(() => ({
          headline: document.querySelector('#highbay-agents [role=tab][aria-selected=true]')?.innerText ?? "",
          statuses: Array.from(document.querySelectorAll(".activity-panel-role [data-checklist-status]"), row => row.innerText),
          working: document.querySelector("#highbay-agents-toggle .activity-panel-dot")?.dataset.beacon === "working",
          checklists: Array.from(document.querySelectorAll(".activity-panel-details:not([hidden]) .activity-panel-checklist"),
            list => list.querySelectorAll("li").length),
        }))()`);
        if (activity.working || /\b\d+ working\b/.test(activity.headline) ||
          activity.statuses.filter(status => status.includes("Between steps")).length !== 2 ||
          JSON.stringify(activity.checklists) !== "[6,6]") {
          throw new Error(`build-turn-pause: two idle roles must keep their checklists without claiming work: ${JSON.stringify(activity)}`);
        }
        if (captureDir !== "") {
          await evaluate(work, 'document.querySelector(".activity-panel-header button[aria-expanded=false]")?.click()');
          await measureAndCaptureViewports(work, captureDir, scenarioName, "work-between-steps", viewports, themes);
        }
      } finally {
        await closeTab(work);
        await dt.send("Target.activateTarget", { targetId: tab.targetId });
      }
    }

    await setViewportAndTheme(tab, primaryVP, primaryTheme);
    if (scenarioName === "answer-receipt" && state.step_name === "proposal-with-choices") {
      // The two terminal actions each change how much room Agents takes.
      // Measure them before starting the background design check.
      const terminal = `Array.from(document.querySelectorAll("main .architect-work button"))
        .find(button => /^(Open|Close) terminal$/.test(button.textContent.trim()))`;
      const headerBefore = await requestHeaderCenter(tab);
      const beforeOpen = await collectMetrics(tab);
      await evaluate(tab, `(${terminal})?.click()`);
      const opened = await until(tab, `document.querySelector('#highbay-agents[data-state=open] .workspace-terminal[aria-label="Architect terminal"]') !== null &&
        (${terminal})?.textContent.trim() === "Close terminal"`);
      if (opened.timed_out) throw new Error("Design did not open its Architect terminal");
      await waitForPaint(tab);
      const headerOpen = await requestHeaderCenter(tab);
      const openMetrics = await collectMetrics(tab, beforeOpen.shift_sample_at);
      if (openMetrics.activity_panel?.reserved !== true || openMetrics.panel_toggles - beforeOpen.panel_toggles !== 1) {
        throw new Error("Opening the Architect terminal must reserve space for Agents once");
      }
      await recordStep({ ...state, step_name: "architect-terminal-opened" }, "transition", beforeOpen, "", "", openMetrics, {
        measureViewports: false, expectedStepperDeltaX: headerOpen - headerBefore,
      });

      await evaluate(tab, `(${terminal})?.click()`);
      const closed = await until(tab, `document.getElementById("highbay-agents") === null &&
        document.activeElement === (${terminal}) && document.activeElement.textContent.trim() === "Open terminal"`);
      if (closed.timed_out) throw new Error("Design did not close its terminal on a second click and return focus");
      await waitForPaint(tab);
      const headerClosed = await requestHeaderCenter(tab);
      const closeMetrics = await collectMetrics(tab, openMetrics.shift_sample_at);
      if (closeMetrics.activity_panel?.reserved || closeMetrics.panel_toggles - openMetrics.panel_toggles !== 1) {
        throw new Error("Closing the Architect terminal must release the space for Agents once");
      }
      await recordStep({ ...state, step_name: "architect-terminal-closed" }, "transition", openMetrics, "", "", closeMetrics, {
        measureViewports: false, expectedStepperDeltaX: headerClosed - headerOpen,
      });
    }

    // 2. Capture the exact pre-step snapshot and frame immediately before POST /__ux/step.
    let beforeSnapshot = await collectMetrics(tab);
    let liveMetrics;
    let beforeCapture = "";
    let afterCapture = "";
    if (captureDir) {
      const preSlug = String(state.step_index).padStart(2, "0") + "-" + String(state.step_name || "step").replace(/[^a-z0-9_-]+/gi, "-");
      beforeCapture = path.join(scenarioName, `${preSlug}-before-next-${primaryVP.name}-${primaryTheme}.png`);
      await capturePNG(tab, path.join(captureDir, beforeCapture));
    }

    // 3. Advance the real server milestone and synchronize via Highbay's real wait_for_changes digest barrier.
    if (scenarioName === "build-turn-pause" && state.step_name === "tester-reports-first") {
      activityReader = await openActivityReader(tab, dt, origin, primaryVP, primaryTheme);
      const phone = viewports.find(viewport => viewport.mobile) ?? primaryVP;
      reducedBuildReader = await openActivityReader(tab, dt, origin, phone, primaryTheme, "reduce");
      await dt.send("Target.activateTarget", { targetId: activityReader.targetId });
      const testerOnly = await until(activityReader, `(() => {
        const roles = document.querySelectorAll(
          '.activity-panel-details:not([hidden]) [data-activity-subject^="build:"]');
        return roles.length === 1 && roles[0].querySelector("strong").innerText === "Tester";
      })()`);
      if (testerOnly.timed_out) throw new Error("build-turn-pause: expected the Tester to be alone in the build group");
      const arrived = await advanceStep(origin, "build-turn-pause/architect-reports-next");
      await dt.send("Target.activateTarget", { targetId: tab.targetId });
      state = await waitForRenderedVersion(tab, origin, `${scenarioName}/${arrived.step_name}`);
    } else if (scenarioName === "build-turn-pause" && state.step_name === "architect-reports-next") {
      const phone = viewports.find(viewport => viewport.mobile) ?? primaryVP;
      await dt.send("Target.activateTarget", { targetId: reducedBuildReader.targetId });
      await waitForRenderedVersion(reducedBuildReader, origin, "the Architect arrives in reduced motion");
      const architectBefore = await focusActivityAction(reducedBuildReader, "Architect", "Message", true);
      if (architectBefore.subject !== 1 || !architectBefore.visible) {
        throw new Error(`the reader needs the Architect visible in the second subject: ${JSON.stringify(architectBefore)}`);
      }
      await dt.send("Target.activateTarget", { targetId: activityReader.targetId });
      await waitForRenderedVersion(activityReader, origin, "the Architect arrives beside the Tester");
      const testerBefore = await focusActivityAction(activityReader, "Tester", "Message");
      const joined = await advanceStep(origin, "build-turn-pause/workers-report-progress");
      await dt.send("Target.activateTarget", { targetId: tab.targetId });
      state = await waitForRenderedVersion(tab, origin, `${scenarioName}/${joined.step_name}`);
      await dt.send("Target.activateTarget", { targetId: activityReader.targetId });
      await waitForRenderedVersion(activityReader, origin, "Builder arrives beside the Tester");
      const testerAfter = await evaluate(activityReader, focusedActivityPosition);
      if (JSON.stringify(testerAfter) !== JSON.stringify(testerBefore)) {
        throw new Error(`the Builder's arrival moved the focused Tester: ${JSON.stringify({ testerBefore, testerAfter })}`);
      }
      await dt.send("Target.activateTarget", { targetId: reducedBuildReader.targetId });
      await waitForRenderedVersion(reducedBuildReader, origin, "Builder arrives in reduced motion");
      const architectAfter = await evaluate(reducedBuildReader, focusedActivityPosition);
      if (captureDir) await capturePNG(reducedBuildReader, path.join(captureDir, scenarioName, "activity-later-subject.png"));
      if (!architectAfter.focused || architectAfter.subject !== architectBefore.subject ||
          architectAfter.index !== architectBefore.index + 1 || !architectAfter.visible ||
          Math.round(architectAfter.x) !== Math.round(architectBefore.x) ||
          Math.abs(architectAfter.y - architectBefore.y) > architectAfter.cueHeight + 1) {
        throw new Error(`an earlier subject grew and moved the Architect: ${JSON.stringify({ architectBefore, architectAfter })}`);
      }
      const revealed = await until(reducedBuildReader, `(() => {
        const button = document.querySelector("[data-activity-above]");
        if (!button?.textContent.includes("Builder")) return false;
        button.click();
        return true;
      })()`);
      if (revealed.timed_out) throw new Error("the Builder who started above the reader must have a jump action");
      const focusedArrival = await until(reducedBuildReader, `(() => {
        const row = document.activeElement;
        const title = row?.querySelector(".activity-panel-role-title");
        const viewport = row?.closest(".activity-panel-details");
        return row?.matches("[data-activity-role]") && title?.textContent.startsWith("Builder") &&
          title.getBoundingClientRect().top >= viewport.getBoundingClientRect().top &&
          document.querySelector("[data-activity-above]") === null;
      })()`);
      if (focusedArrival.timed_out) throw new Error("the jump action must reveal and focus the new Builder row");
      await setViewportAndTheme(reducedBuildReader, phone, primaryTheme, "reduce");
      const reduced = await evaluate(reducedBuildReader, `(() => {
        const rows = document.querySelectorAll(
          '.activity-panel-details:not([hidden]) [data-activity-subject^="build:"]');
        return { roles: Array.from(rows, row => ({
          title: row.querySelector("strong").innerText,
          opacity: getComputedStyle(row).opacity,
          visibility: getComputedStyle(row).visibility,
        })), effects: window.__workspaceMotion };
      })()`);
      if (Object.keys(reduced.effects).length !== 0 || reduced.roles.length !== 2 ||
        reduced.roles[0].title !== "Tester" || !reduced.roles[1].title.startsWith("Builder") ||
        reduced.roles.some(role => role.opacity !== "1" || role.visibility !== "visible")) {
        throw new Error(`build-turn-pause: reduced motion must show both roles immediately: ${JSON.stringify(reduced)}`);
      }
      await dt.send("Target.activateTarget", { targetId: tab.targetId });
      if (captureDir !== "") {
        fs.mkdirSync(path.join(captureDir, scenarioName), { recursive: true });
        fs.writeFileSync(path.join(captureDir, scenarioName, "activity-entry-motion.json"),
          JSON.stringify({ testerBefore, testerAfter, architectBefore, architectAfter, reduced }, null, 2));
      }
    } else if (scenarioName === "build-turn-pause" && state.step_name === "workers-report-progress") {
      // The dock minimum exists below the stage; from 1360 px the panel sits
      // at the stage's right and runs the window's height.
      const belowStage = { name: "laptop", width: 1280, height: 820 };
      minimumTerminal = await openMinimumBuilderTerminal(tab, origin, belowStage, primaryTheme);
      await dt.send("Target.activateTarget", { targetId: activityReader.targetId });
      const before = await focusActivityAction(activityReader, "Tester", "Message", true);
      const blocked = await advanceStep(origin, "build-turn-pause/builder-needs-input");
      await dt.send("Target.activateTarget", { targetId: tab.targetId });
      state = await waitForRenderedVersion(tab, origin, `${scenarioName}/${blocked.step_name}`);
      await checkTerminalRoomChange(tab, minimumTerminal, true, "the Builder starts waiting",
        captureDir && path.join(captureDir, scenarioName, `builder-terminal-starts-waiting-${primaryTheme}.png`));
      await checkTerminalOpenedWaiting(tab, minimumTerminal, belowStage, primaryTheme, captureDir);
      await dt.send("Target.activateTarget", { targetId: activityReader.targetId });
      await waitForRenderedVersion(activityReader, origin, "the Builder needs input");
      const after = await evaluate(activityReader, focusedActivityPosition);
      const builder = `Array.from(document.querySelectorAll(".activity-panel-details [data-activity-role]"))
        .find(row => row.querySelector("strong").innerText.startsWith("Builder"))`;
      const showsAttention = await evaluate(activityReader, `(() => {
        const row = ${builder};
        return row?.querySelector(".activity-panel-state").textContent.includes("Needs your input") &&
          row.dataset.activityWorking === undefined;
      })()`);
      if (!showsAttention || JSON.stringify(after) !== JSON.stringify(before)) {
        throw new Error(`a Builder needing input changed the focused Tester: ${JSON.stringify({ before, after, showsAttention })}`);
      }
      if (captureDir) await capturePNG(activityReader, path.join(captureDir, scenarioName, "activity-attention-keeps-tester-in-place.png"));
      await setQuestionActivity(activityReader, false);
      await setQuestionActivity(activityReader, true);
      const first = await evaluate(activityReader, 'document.querySelector(\'.activity-panel-details [data-activity-subject^="build:"] strong\')?.innerText');
      if (!first?.startsWith("Builder")) throw new Error("reopening Activity did not bring the Builder needing input to the top of its group");
      await evaluate(activityReader, "delete window.__focusedActivityAction");
      await dt.send("Target.activateTarget", { targetId: tab.targetId });
    } else if (scenarioName === "identity-wake-spoof" && state.step_name === "roster-tester-present") {
      ({ nextState: state, beforeSnapshot, beforeCapture, afterCapture, liveMetrics } =
        await checkLiveRosterMembership(tab, origin, viewports, primaryTheme, captureDir));
    } else if (scenarioName === "answer-receipt" && state.step_name === "proposal-with-choices") {
      await holdProposalOverviews(tab, state.change_id);
      const [stepped, evaluating] = await Promise.all([
        advanceStep(origin, "answer-receipt/architect-evaluated-draft"),
        until(tab, `(() => {
          // The closed Agents box names the check once it runs; an open panel
          // shows it as Highbay's card. Opening the panel here would move the
          // stage at desktop widths.
          const card = document.querySelector("#highbay-agents[data-state=open][data-tab=activity] [data-activity-role=design_check]");
          const shown = card === null ? document.getElementById("highbay-agents-toggle")?.textContent
            : "Highbay " + card.querySelector(".activity-panel-state")?.textContent;
          if (!${runningDesignCheck("shown")}) return false;
          const evaluating = document.querySelector(".proposal-agreement-reason")?.innerText.includes("Highbay is checking the design…") &&
            !document.querySelector(".proposal-agreement-reason")?.innerText.includes("View design checks") &&
            document.querySelector(".proposal-agreement button:disabled") !== null &&
            document.querySelector(".answer-receipt") === null;
          if (evaluating) window.__proposalOverviewHold.arm();
          return evaluating;
        })()`, 15000),
      ]);
      if (evaluating.timed_out) throw new Error("answer-receipt: an ordinary Architect revision must show evaluation in Activity and checks beside disabled Agree");
      const held = await until(tab, "window.__proposalOverviewHold.revisions.length === 1");
      if (held.timed_out) throw new Error("answer-receipt: the previous workspace response did not arrive before publication");
      state = stepped;
    } else if (scenarioName === "answer-receipt" && state.step_name === "architect-evaluated-draft") {
      const question = ".ui-question-card";
      const [before] = await elementAnchors(tab, [primaryVP], [primaryTheme], question);
      const focusedQuestion = await evaluate(tab, `(() => {
        const option = document.querySelector(".ui-question-pick");
        option?.focus({ preventScroll: true });
        return option !== null && document.activeElement === option
          ? document.querySelector(".ui-question-card > h2")?.textContent.trim() : null;
      })()`);
      if (!focusedQuestion) throw new Error("answer-receipt: could not focus an open Decision");
      let newerRevision;
      const published = await advanceStep(origin, "answer-receipt/architect-revised-proposal");
      try {
        await evaluate(tab, "window.__proposalOverviewHold.release(0)");
        const fresh = await until(tab, "window.__proposalOverviewHold.revisions.length === 2");
        if (fresh.timed_out) throw new Error("answer-receipt: the updated workspace response did not arrive after publication");
        const revisions = await evaluate(tab, "window.__proposalOverviewHold.revisions");
        if (revisions.some(revision => !revision) || revisions[0] === revisions[1]) {
          throw new Error("answer-receipt: expected workspace responses on both sides of proposal publication");
        }
        newerRevision = revisions[1];
        const stillReading = await evaluate(tab, 'document.querySelector(".ui-question-pick") !== null');
        if (!stillReading) throw new Error("answer-receipt: a workspace response for the earlier revision removed the open question");
        const [after] = await elementAnchors(tab, [primaryVP], [primaryTheme], question);
        sameAnchors(before, after, "The open question");
      } finally {
        await evaluate(tab, "window.__proposalOverviewHold.finish()");
      }
      state = await waitForRenderedVersion(tab, origin, `${scenarioName}/${published.step_name}`);
      const retained = await evaluate(tab, `(() => {
        const decision = document.querySelector(".ui-question-card");
        const status = document.querySelector("main")?.innerText ?? "";
        return {
          question: decision?.querySelector("h2")?.textContent.trim(),
          earlierQuestionIsReadOnly: Boolean(decision?.querySelector(".ui-question-pick:disabled")),
          updatedProposalCanBeOpened: (${reviewUpdatedProposal}) !== undefined,
          stillShowsUpdating: status.includes("The Architect is updating the proposal for: How long does the library hold"),
        };
      })()`);
      if (retained.question !== focusedQuestion || !retained.earlierQuestionIsReadOnly ||
        !retained.updatedProposalCanBeOpened || retained.stillShowsUpdating) {
        throw new Error(`answer-receipt: publishing a newer proposal changed the focused question or its review action: ${JSON.stringify(retained)}`);
      }
      if (captureDir !== "") {
        await measureAndCaptureViewports(tab, captureDir, scenarioName, "older-proposal-question", viewports, themes);
      }
      await evaluate(tab, `(${reviewUpdatedProposal}).click()`);
      const reopened = await until(tab, `new URL(location.href).searchParams.get("revision") === ${JSON.stringify(newerRevision)} &&
        document.querySelector(".ui-question-pick:not(:disabled)") !== null &&
        document.querySelector(".proposal-deferred") === null`);
      if (reopened.timed_out) throw new Error("answer-receipt: the revised proposal did not reopen for answering");
    } else if (scenarioName === "build-turn-pause" && state.step_name === "workers-finish") {
      state = await checkLiveBuildUpdate(tab, reducedBuildReader, dt, origin, viewports, captureDir);
    } else if (scenarioName === "build-turn-pause" && draftPreservation === null && state.step_name === "workers-resume") {
      await dt.send("Target.activateTarget", { targetId: reducedBuildReader.targetId });
      const reducedBefore = await evaluate(reducedBuildReader, testerActivityOffset);
      const activityBounds = `document.querySelector("#highbay-agents[data-state=open][data-tab=activity]")
        ?.getBoundingClientRect().toJSON()`;
      // Measure each reader while it is the visible tab, as after the Builders
      // finish: a background tab's renderer can wait longer than a step allows.
      // The Builders still finish while both readers are in the background.
      await dt.send("Target.activateTarget", { targetId: activityReader.targetId });
      const activityBefore = await evaluate(activityReader, activityBounds);
      if (captureDir) await capturePNG(activityReader, path.join(captureDir, scenarioName, "activity-before-builders-finish.png"));
      await dt.send("Target.activateTarget", { targetId: tab.targetId });
      const res = await probeDraftPreservation(tab, async () => {
        await advanceStep(origin, `${scenarioName}/workers-finish`);
        return waitForRenderedVersion(tab, origin, `${scenarioName}/workers-finish`);
      });
      const buildAddress = await evaluate(tab, "location.href");
      await dt.send("Target.activateTarget", { targetId: activityReader.targetId });
      await waitForRenderedVersion(activityReader, origin, "workers finished in the background");
      const activityAfter = await evaluate(activityReader, activityBounds);
      if (captureDir) await capturePNG(activityReader, path.join(captureDir, scenarioName, "activity-after-builders-finish.png"));
      if (!activityBefore || !activityAfter || activityAfter.height !== activityBefore.height ||
          Math.abs(activityAfter.bottom - activityBefore.bottom) > 1) {
        throw new Error(`build-turn-pause: Agents must keep its height when Builders finish:
          ${JSON.stringify({ before: activityBefore, after: activityAfter })}`);
      }
      await closeTab(activityReader);
      const finishShift = res.afterMetrics.cls_total - res.beforeMetrics.cls_total;
      if (finishShift > 0.01) {
        throw new Error(`build-turn-pause: finishing workers shifted the Activity or channel content by ${finishShift.toFixed(4)}`);
      }
      await dt.send("Target.activateTarget", { targetId: reducedBuildReader.targetId });
      await waitForRenderedVersion(reducedBuildReader, origin, "workers finished in reduced motion");
      const reducedAfter = await evaluate(reducedBuildReader, testerActivityOffset);
      if (typeof reducedBefore !== "number" || typeof reducedAfter !== "number" || reducedBefore !== reducedAfter) {
        throw new Error(`build-turn-pause: finishing the Builder moved the Tester's earlier row: ${reducedBefore} → ${reducedAfter}`);
      }
      await navigate(reducedBuildReader, buildAddress);
      await waitForRenderedVersion(reducedBuildReader, origin, "completed workers in the phone Build reader");
      await observeWorkspaceMotion(reducedBuildReader);
      await dt.send("Target.activateTarget", { targetId: tab.targetId });
      state = res.nextState;
      draftPreservation = res.probe;
      beforeSnapshot = res.beforeMetrics;
      liveMetrics = res.afterMetrics;
    } else if (
      scenarioName === "identity-wake-spoof" &&
      phoneDraftCheck === null &&
      state.step_name === "long-notice-posted"
    ) {
      const res = await probePhoneFocusedDraftSuppression(tab, origin, captureDir, scenarioName, themes, async () => {
        await advanceStep(origin, `${scenarioName}/phone-draft-notice-posted`);
        return waitForRenderedVersion(tab, origin, `${scenarioName}/phone-draft-notice-posted`);
      });
      state = res.nextState;
      phoneDraftCheck = res.check;
      await setViewportAndTheme(tab, primaryVP, primaryTheme);
    } else if (scenarioName === "build-activity-overflow" && state.step_name === "builder-reports-first") {
      // These steps open Activity themselves, so they report where the stage
      // settled beside it before the server's update.
      let joins;
      ({ nextState: state, beforeMetrics: beforeSnapshot, joins } =
        await checkActivityOverflow(tab, dt, origin, scenarioName, state, viewports, themes, captureDir));
      await recordStep(joins.state, "transition", joins.beforeSnapshot, "", "", joins.liveMetrics, { measureViewports: false });
    } else if (scenarioName === "build-activity-recovery" && state.step_name === "tester-reports-first") {
      ({ nextState: state, beforeMetrics: beforeSnapshot } = await checkActivityRecovery(tab, origin, captureDir, primaryTheme));
    } else if (scenarioName === "build-activity-recovery" && state.step_name === "tester-and-architect-working") {
      state = await checkHeldActivityRecovery(tab, origin, captureDir);
    } else if (scenarioName === "build-activity-recovery" && state.step_name === "builder-copy-review") {
      state = await checkFilesFocusAcrossUpdate(tab, origin, primaryVP, primaryTheme);
    } else if (scenarioName === "verify-repair-recovery" && state.step_name === "repair-assignment-read") {
      const stepped = await checkFailedReplyInterruption(tab, captureDir, viewports, themes, input.testDirectory);
      state = await waitForRenderedVersion(tab, origin, `${scenarioName}/${stepped.step_name}`);
    } else if (scenarioName === "answer-receipt" && state.step_name === "answers-applied") {
      state = await checkDesignCheckOffStage(tab, origin, captureDir);
    } else {
      const stepped = await advanceStep(origin, `${scenarioName}/after-${state.step_name}`).catch((error) => {
        if (scenarioName !== "reopen-architect-delivery" || state.step_name !== "project-reopened") {
          throw error;
        }
        throw new Error(`${error.message}; browser sent ${replyAction.request_count} request(s) and showed "${beforeSnapshot.delivery_status}"`,
          { cause: error });
      });
      state = await waitForRenderedVersion(tab, origin, `${scenarioName}/${stepped.step_name}`);
    }

    if (scenarioName === "build-activity-recovery" && state.step_name === "builder-copy-review") {
      await openBuilderCopyReview(tab, captureDir, scenarioName, viewports, themes);
      await checkDetailSharesAgentsPlace(tab, primaryVP, primaryTheme);
      const phone = viewports.find(viewport => viewport.name === "phone");
      const phoneReader = await openTab(dt);
      try {
        await setViewportAndTheme(phoneReader, phone, primaryTheme);
        await navigate(phoneReader, origin + "/views");
        await waitForRenderedVersion(phoneReader, origin, "open the phone from the project home");
        await openBuilderCopyReview(phoneReader, "", scenarioName, [phone], [primaryTheme]);
        const visible = await until(phoneReader, `(() => {
          const review = document.querySelector('[data-copy-review]');
          const heading = review?.querySelector('[data-copy-review-heading]');
          const file = review?.querySelector('[aria-label="Files from the last check"] button');
          const button = review?.querySelector('[data-copy-review-check]');
          if (!heading || !file || !button || document.activeElement !== heading) return false;
          const bounds = heading.getBoundingClientRect();
          const path = file.getBoundingClientRect();
          const action = button.getBoundingClientRect();
          const actionX = action.left + action.width / 2;
          return file.textContent.trim() === "library-notes.txt" &&
            Boolean(button.compareDocumentPosition(file) & Node.DOCUMENT_POSITION_FOLLOWING) &&
            heading.contains(document.elementFromPoint(bounds.left + bounds.width / 2, bounds.top + bounds.height / 2)) &&
            file.contains(document.elementFromPoint(path.left + path.width / 2, path.top + path.height / 2)) &&
            button.contains(document.elementFromPoint(actionX, action.top + 2)) &&
            button.contains(document.elementFromPoint(actionX, action.bottom - 2));
        })()`);
        if (visible.timed_out) throw new Error("The phone review did not keep its heading focused with Check again and the first saved path visible");
        if (captureDir) {
          await capturePNG(phoneReader, path.join(captureDir, scenarioName, "copy-review-phone-opened-from-needs-you-light.png"));
        }
      } finally {
        await closeTab(phoneReader);
        await dt.send("Target.activateTarget", { targetId: tab.targetId });
      }
    }
    if (scenarioName === "build-activity-recovery" && state.step_name === "builder-copy-more-work") {
      const checking = captureDir ? path.join(captureDir, scenarioName, "copy-review-checking-desktop-light.png") : undefined;
      await recheckBuilderCopy(tab, origin, 15, checking);
      if (captureDir) {
        await capturePNG(tab, path.join(captureDir, scenarioName, "copy-review-still-blocked-desktop-light.png"));
      }
      await evaluate(tab, 'document.querySelector("#highbay-needs-you-toggle").click()');
      const tray = await until(tab, 'document.querySelector("#highbay-needs-you-tray")?.textContent.includes("15 uncommitted files")');
      if (tray.timed_out) throw new Error("Needs you and Build disagreed on the number of uncommitted files");
      if (captureDir) {
        await capturePNG(tab, path.join(captureDir, scenarioName, "copy-review-still-blocked-needs-you-desktop-light.png"));
      }
      await evaluate(tab, 'document.querySelector("#highbay-needs-you-toggle").click()');
      const phone = viewports.find(viewport => viewport.name === "phone");
      const phoneReader = await openTab(dt);
      try {
        await setViewportAndTheme(phoneReader, phone, primaryTheme);
        await navigate(phoneReader, origin + "/views");
        await waitForRenderedVersion(phoneReader, origin, "open the updated warning on the phone");
        await openBuilderCopyReview(phoneReader, "", scenarioName, [phone], [primaryTheme], 15);
        await checkCopyFilesFromPhone(phoneReader, captureDir, scenarioName, phone, primaryTheme);
      } finally {
        await closeTab(phoneReader);
        await dt.send("Target.activateTarget", { targetId: tab.targetId });
      }
    }
    if (scenarioName === "build-activity-recovery" && state.step_name === "builder-copy-one-file-left") {
      const phone = viewports.find(viewport => viewport.name === "phone");
      await setViewportAndTheme(tab, phone, primaryTheme);
      try {
        await evaluate(tab, 'document.querySelector("[data-copy-review-check]").scrollIntoView({ block: "center" })');
        await waitForPaint(tab);
        const before = await collectMetrics(tab);
        await recheckBuilderCopy(tab, origin, 1);
        await waitForPaint(tab);
        const after = await collectMetrics(tab, before.shift_sample_at);
        if (after.cls_stage > 0.01) {
          throw new Error(`The phone working-copy recheck shifted the stage by ${after.cls_stage}: ${after.shift_sources.join("; ")}`);
        }
        if (captureDir) {
          await capturePNG(tab, path.join(captureDir, scenarioName, "copy-review-one-file-left-phone-light.png"));
        }
      } finally {
        await setViewportAndTheme(tab, primaryVP, primaryTheme);
      }
    }
    if (scenarioName === "build-activity-recovery" && state.step_name === "builder-copy-preserved") {
      const measuredRecheck = await evaluate(tab, `document.querySelector("main button[data-variant='primary'], main a[data-variant='primary']") ===
        document.querySelector("[data-copy-review-check]") && document.querySelector("[data-copy-review-check]") !== null`);
      await recheckBuilderCopy(tab, origin, 0);
      // The explicit owner action cleared its own button. Keep measuring the
      // remaining Build anchors and layout shift across that same transition.
      if (measuredRecheck) delete beforeSnapshot.anchors.primary_action;
      if (captureDir) {
        await capturePNG(tab, path.join(captureDir, scenarioName, "copy-review-cleared-desktop-light.png"));
      }
    }

    if (scenarioName === "verify-repair-recovery" && state.step_name === "repair-assignment-read") {
      const cleared = await until(tab, 'document.querySelector("#highbay-needs-you-toggle") === null');
      if (cleared.timed_out) throw new Error("Verify must remove the blocked input prompt once the Builder resumes");
      const stale = await evaluate(tab, `document.querySelector('.activity-panel-checklist, [aria-label="Builder checklist"], [aria-label="Tester checklist"]') !== null`);
      if (stale) throw new Error("reading the repair assignment must not bring back earlier checklists");
      const [repairAttemptAfter] = await elementAnchors(tab, repairViewports, themes, repairAttempt);
      sameAnchors(repairAttemptBefore, repairAttemptAfter, "The saved Verify failure");
      await setViewportAndTheme(tab, primaryVP, primaryTheme);
      // Hide only the diagnostic, leaving both the card and failed Verify row
      // in place. The same transition check must reject that visible loss.
      const repairReasons = `document.querySelector(${JSON.stringify(repairAttempt + " .build-failure-list")})`;
      const visibility = await evaluate(tab, `(() => {
        const reasons = ${repairReasons};
        const previous = reasons.style.visibility;
        reasons.style.visibility = "hidden";
        return previous;
      })()`);
      try {
        const obscured = await collectMetrics(tab);
        if (!obscured.build_stage_rows.some(row => row.stage === "verify" && row.status === "failed") ||
            !obscured.failed_attempts.some(attempt => attempt.title.includes("Run #1")) ||
            hasSavedRepairEvidence(obscured)) {
          throw new Error("the repair visibility check must reject a hidden diagnostic even with the failed row and run title visible");
        }
      } finally {
        await evaluate(tab, `(${repairReasons}).style.visibility = ${JSON.stringify(visibility)}`);
        await waitForPaint(tab);
      }
    }

    if (scenarioName === "verify-repair-recovery" && state.step_name === "repair-workers-idle") {
      const repairWait = await until(tab, `document.querySelector(".build-stage-note")?.textContent ===
        "Waiting for the Builders’ repair checks."`);
      if (repairWait.timed_out) throw new Error("the idle Build must name who Highbay is waiting for");
      const current = await evaluate(tab, 'document.querySelector(".build-list [aria-selected=true]")?.id');
      for (const id of ["build-tab-service:catalog", "build-tab-service:loans"]) {
        await evaluate(tab, `document.getElementById(${JSON.stringify(id)})?.click()`);
        const retained = await until(tab, `(() => {
          const detail = document.getElementById("build-stage-detail");
          return detail?.getAttribute("aria-labelledby") === ${JSON.stringify(id)} &&
            detail.querySelectorAll('[aria-label="Builder checklist"] [data-work-step]').length === 6 &&
            document.getElementById(${JSON.stringify(id)})?.textContent.includes("Between steps") &&
            detail.querySelector(".build-detail-head .build-status-mark")?.dataset.status === "pending";
        })()`);
        if (retained.timed_out) throw new Error(`the idle ${id} must keep its own repair checklist`);
      }
      await evaluate(tab, `document.getElementById(${JSON.stringify(current)})?.click()`);
    }

    if (scenarioName === "verify-repair-recovery" && state.step_name === "repair-in-progress") {
      for (const viewport of viewports.filter(({ width }) => width === 1280 || width === 1440)) {
        await setViewportAndTheme(tab, viewport, primaryTheme);
        const counts = await evaluate(tab, `(() => {
          const found = Array.from(document.querySelectorAll(".build-list-count"));
          return found.length > 0 && found.every(count => count.clientWidth >= count.scrollWidth &&
            count.getBoundingClientRect().right <= count.closest(".ui-button").getBoundingClientRect().right);
        })()`);
        if (!counts) throw new Error(`the current step count must fit at ${viewport.width}px`);
      }
      await setViewportAndTheme(tab, primaryVP, primaryTheme);
    }

    if (scenarioName === "answer-receipt" && ["architect-evaluated-draft", "answers-taken"].includes(state.step_name)) {
      if (state.step_name === "architect-evaluated-draft") {
        // Each condition fails on its own, so a report names the one that broke.
        const labeled = await until(tab, `(() => {
          const summary = document.getElementById("highbay-agents-toggle");
          return ${runningDesignCheck("summary?.textContent")} &&
            document.querySelector('main .architect-work [aria-label="Architect checklist"]') !== null;
        })()`);
        if (labeled.timed_out) {
          throw new Error("At 1440×900 the collapsed Activity row must name Highbay's current design check stage beside the Architect's checklist: " +
            JSON.stringify(await evaluate(tab, `document.querySelector(".workspace-activity-panel")?.innerText ?? null`)));
        }
        const controls = await evaluate(tab, `Array.from(document.querySelectorAll(".workspace-activity-panel button:not(#highbay-agents-toggle)"), (button) => button.innerText)`);
        if (controls.length !== 0) {
          throw new Error("An Agents box that only repeats one status must offer no control besides opening the panel: " + JSON.stringify(controls));
        }
        const clear = await until(tab, `${stageActivityGeometry("main .architect-work, main .ui-question-card")}.clear`);
        if (clear.timed_out) throw new Error("The collapsed Activity row must leave the Architect and question cards uncovered at 1440×900");
        if (tab.terminalLineRequests !== 0) throw new Error("Design requested an inline terminal line");
        await waitForPaint(tab);
        liveMetrics = await collectMetrics(tab, beforeSnapshot.shift_sample_at);
        if (liveMetrics.panel_toggles !== beforeSnapshot.panel_toggles || liveMetrics.activity_panel?.reserved) {
          throw new Error("Starting the design check changed whether Agents reserves space");
        }
      }
      const phone = viewports.find(({ width }) => width === 390);
      await setViewportAndTheme(tab, phone, primaryTheme);
      const visibleStep = await until(tab, `(() => {
        const step = document.querySelector("main .architect-work-summary");
        if (!step?.textContent.includes("Trace how reservations expire")) return false;
        const bounds = step.getBoundingClientRect();
        return bounds.top >= 0 && bounds.bottom <= innerHeight &&
          step.contains(document.elementFromPoint(bounds.x + bounds.width / 2, bounds.y + bounds.height / 2));
      })()`);
      if (visibleStep.timed_out) throw new Error(`the Architect’s design step must be in the first phone viewport during ${state.step_name}`);
      if (captureDir) await capturePNG(tab, path.join(captureDir, scenarioName, `architect-${state.step_name}-phone.png`));
      await setViewportAndTheme(tab, primaryVP, primaryTheme);
    }

    if ((scenarioName === "build-turn-pause" && state.step_name === "workers-report-progress") ||
        (scenarioName === "verify-repair-recovery" && state.step_name === "repair-in-progress")) {
      if (scenarioName === "build-turn-pause") {
        const service = await evaluate(tab, `(() => {
          const row = document.getElementById("build-tab-service:catalog");
          const descriptionID = row?.getAttribute("aria-describedby");
          return {
            name: row?.getAttribute("aria-label"),
            step: descriptionID === null || descriptionID === undefined
              ? null : document.getElementById(descriptionID)?.textContent.trim(),
          };
        })()`);
        if (service.name !== "catalog" || service.step !== "Open the service contract · 2 of 6") {
          throw new Error(`the catalog row did not name its exact live step separately: ${JSON.stringify(service)}`);
        }
      }
      await evaluate(tab, 'document.getElementById("build-tab-service:catalog")?.click()');
      const buildChecklist = await until(tab, `(() => {
        const details = document.querySelector('[data-build-row="service:catalog"]');
        const panel = document.querySelector('#highbay-agents .activity-panel-content:not([hidden])');
        return details?.querySelector('[aria-label="Builder checklist"] [data-work-step]') !== null &&
          details?.querySelector('[aria-label="Builder checklist"] [data-work-step]') !== undefined &&
          panel?.querySelector('[data-activity-subject^="build:"]') == null;
      })()`);
      if (buildChecklist.timed_out) throw new Error("The Builder's checklist must appear only in its current Build row");
    }

    // 4. Hover ArrivalToast on new @You arrivals before multi-viewport captures so
    // the 7 s auto-tuck timer never races screenshot collection, and ensure Project
    // channel is open on lookalike-posted so peer attribution is captured.
    if (
      scenarioName === "identity-wake-spoof" &&
      (state.step_name === "long-notice-posted" ||
        state.step_name === "question-posted" ||
        state.step_name === "architect-replaced")
    ) {
      await hoverArrivalToast(tab);
    }
    if (scenarioName === "identity-wake-spoof" && state.step_name === "lookalike-posted") {
      await openProjectChannel(tab);
      lookalikeSender = await evaluate(tab, `Array.from(document.querySelectorAll(".channel-line")).find((line) =>
        line.querySelector(".channel-body")?.textContent.includes("Is this separate participant visible?")
      )?.querySelector(".channel-from")?.textContent.trim() ?? ""`);
    }
    if (scenarioName === "identity-wake-spoof" && state.step_name === "queue-scale-posted" && queueScaleCheck === null) {
      const result = await exerciseQueueScaleTray(tab, origin, captureDir, scenarioName, viewports, themes);
      state = result.nextState;
      beforeSnapshot = result.beforeSnapshot;
      beforeCapture = result.beforeCapture;
      queueScaleCheck = result.check;
    }

    // 5. Capture the immediate post-update frame at the primary viewport/theme.
    if (captureDir && afterCapture === "") {
      await setViewportAndTheme(tab, primaryVP, primaryTheme);
      const postSlug = String(state.step_index).padStart(2, "0") + "-" + String(state.step_name || "step").replace(/[^a-z0-9_-]+/gi, "-");
      afterCapture = path.join(scenarioName, `${postSlug}-after-update-${primaryVP.name}-${primaryTheme}.png`);
      await capturePNG(tab, path.join(captureDir, afterCapture));
    }

    await recordStep(state, "transition", beforeSnapshot, beforeCapture, afterCapture, liveMetrics);
    if (scenarioName === "build-turn-pause" && state.step_name === "workers-report-progress") {
      await checkBuildActivityControls(tab, origin, viewports, primaryTheme, captureDir);
    }
    if (scenarioName === "verify-repair-recovery" && state.step_name === "verification-passed") {
      await checkMobileBuildHeader(tab, themes);
    }
    if (scenarioName === "answer-receipt" && state.step_name === "architect-revised-proposal") {
      await keepAndReopenProposal(tab, viewports, themes);
      const proposalURL = await evaluate(tab, "location.href");
      answerBefore = await exerciseAnswerReceipt(tab, viewports, themes);
      // A second reader can ask about the just-viewed design without moving
      // the first reader's saved answers or its reading position.
      const reader = await openTab(tab.dt);
      try {
        inspectionReference = await exerciseInspectionQuestion(reader, proposalURL, viewports, themes, captureDir);
      } finally {
        await closeTab(reader);
      }
    }
    if (scenarioName === "build-turn-pause" && (state.step_name === "first-update-ready" || state.step_name === "second-update-ready")) {
      const observed = await exerciseBuildUpdate(tab, state.step_name === "second-update-ready", viewports, themes, captureDir, origin);
      state = observed ?? state;
    }
    if (scenarioName === "build-turn-pause" && state.step_name === "build-question-ready") {
      await checkBuildQuestionReentry(tab, state.change_id, viewports, themes, captureDir);
    }
  }

  if (scenarioName === "build-turn-pause") {
    await checkAddToBuildRail(tab, viewports, themes, captureDir);
  }
  if (scenarioName === "answer-receipt") {
    const showsApplied = `document.querySelector('.answer-receipt-result[data-outcome="applied"] button')
      ?.textContent.includes("View 3 changes")`;
    const applied = await until(tab, showsApplied);
    if (applied.timed_out) throw new Error("answer-receipt: the exact update did not offer its applied design changes");
    // Measure the live proposal while the changes are still closed.
    const [receipt, details] = await elementAnchors(tab, viewports, themes, ".answer-receipt", ".walk-foot");
    sameAnchors(answerBefore, receipt, "The question");
    sameAnchors(answerDetailsBefore, details, "Design details");
    await setViewportAndTheme(tab, primaryVP, primaryTheme);
    await checkAppliedDesignLinks(tab, viewports, themes, captureDir);
    await checkLongAppliedDesignLinks(tab, captureDir);
    const activityWasOpen = await evaluate(tab, `Boolean(document.querySelector('#highbay-agents[data-state=open][data-tab=activity]'))`);
    await setQuestionActivity(tab, true);
    const simultaneous = await evaluate(tab, `(() => {
      const receipt = document.querySelector(".answer-receipt")?.dataset.answerUpdate;
      return Array.from(document.querySelectorAll(".workspace-activity-panel [data-activity-update], #highbay-agents[data-tab=activity] [data-activity-update]"))
        .map(item => ({ sameUpdate: item.dataset.activityUpdate === receipt, label: item.textContent.trim() }));
    })()`);
    if (simultaneous.some(item => item.sameUpdate)) {
      throw new Error(`the applied answer still appeared as unfinished in Activity: ${JSON.stringify(simultaneous)}`);
    }
    if (!simultaneous.some(item => item.label.startsWith("More saved answers"))) {
      throw new Error(`the other queued answers need a separate label: ${JSON.stringify(simultaneous)}`);
    }
    if (!activityWasOpen) await setQuestionActivity(tab, false);
    if (await evaluate(tab, 'document.querySelector(".proposal-agreement-note")?.textContent.includes("when the Architect finishes")')) {
      throw new Error("answer-receipt: the applied receipt still says the Architect must finish");
    }
    const openDraft = `document.querySelector('.answer-receipt [aria-label^="Unsent change · Open"]')`;
    const dialog = 'document.querySelector("#workspace-receipt-unsent-change[open]")';
    const closeDraft = `${dialog}?.querySelector('button[aria-label="Close Unsent change"]')`;
    const sendDraft = receiptDraftAction(dialog, "Send as a new answer");
    const originalWords = "Check how long the original hold lasts.";
    const originalUpdate = await evaluate(tab, 'document.querySelector(".answer-receipt").dataset.answerUpdate');
    const requests = tab.decisionAnswerRequests;
    const edits = tab.answerEditRequests;
    const originalURL = await evaluate(tab, "location.href");
    for (const visit of ["live application", "reload"]) {
      if (visit === "reload") await navigate(tab, originalURL);
      const closedDraft = await until(tab, `${showsApplied} && ${openDraft} !== null && ${dialog} === null`);
      if (closedDraft.timed_out) throw new Error(`answer-receipt: the saved draft must stay closed after ${visit}`);
      if (visit === "reload") await checkAppliedReceiptBack(tab, originalURL, showsApplied, captureDir);
      await evaluate(tab, `${openDraft}.click()`);
      const draft = await until(tab, `${dialog}?.querySelector("textarea")?.value === ${JSON.stringify(originalWords)} &&
        (${sendDraft}) !== undefined`);
      if (draft.timed_out || tab.decisionAnswerRequests !== requests || tab.answerEditRequests !== edits) {
        const observed = await evaluate(tab, `(() => {
          const opened = ${dialog};
          return { words: opened?.querySelector("textarea")?.value,
            actions: Array.from(opened?.querySelectorAll(".highbay-modal-footer button") ?? [],
              button => ({ label: button.innerText.trim(), enabled: !button.disabled })) };
        })()`);
        throw new Error(`answer-receipt: the saved draft after ${visit} must show its original text without sending. ` +
          JSON.stringify({ ...observed, answerRequests: tab.decisionAnswerRequests - requests,
            editRequests: tab.answerEditRequests - edits }));
      }
      if (visit === "live application") {
        if (!await evaluate(tab, `document.activeElement === (${closeDraft})`)) {
          throw new Error("answer-receipt: opening the retained draft did not focus Close");
        }
        if (captureDir) await capturePNG(tab, path.join(captureDir, "answer-receipt", "saved-draft-open-desktop-light.png"));
        const enter = { key: "Enter", code: "Enter", windowsVirtualKeyCode: 13 };
        await tab.dt.send("Input.dispatchKeyEvent", { ...enter, type: "keyDown", text: "\r" }, tab.sessionId);
        await tab.dt.send("Input.dispatchKeyEvent", { ...enter, type: "keyUp" }, tab.sessionId);
        const dismissed = await until(tab, `${dialog} === null && ${openDraft} !== null`);
        if (dismissed.timed_out || tab.decisionAnswerRequests !== requests || tab.answerEditRequests !== edits) {
          throw new Error("answer-receipt: Enter on Close did not keep the unsent draft without sending");
        }
        const overview = `Array.from(document.querySelectorAll('nav[aria-label="Design studio"] a'))
          .find(link => link.textContent.trim() === "Overview")`;
        const overviewURL = await evaluate(tab, `${overview}?.href`);
        if (!overviewURL) throw new Error("answer-receipt: the proposal header has no Overview link");
        await evaluate(tab, `${overview}.click()`);
        const previous = await until(tab, `location.href === ${JSON.stringify(overviewURL)} &&
          !document.querySelector(".answer-receipt, .proposal-feedback button") &&
          (${reviewUpdatedProposal}) !== undefined`);
        if (previous.timed_out) {
          throw new Error("answer-receipt: Overview must preserve the earlier design without offering feedback on it");
        }
        await evaluate(tab, `(${reviewUpdatedProposal}).click()`);
        const earlier = new URL(overviewURL).searchParams;
        const current = await until(tab, `(() => {
          const address = new URLSearchParams(location.search);
          const actions = Array.from(document.querySelectorAll(".proposal-feedback button:not(:disabled)"),
            button => button.textContent.trim());
          return address.get("change") === ${JSON.stringify(earlier.get("change"))} &&
            address.has("revision") && address.get("revision") !== ${JSON.stringify(earlier.get("revision"))} &&
            !address.has("answer-update") && !document.querySelector(".answer-receipt") &&
            actions.includes("Ask the Architect") && actions.includes("Request a change");
        })()`);
        if (current.timed_out) throw new Error("answer-receipt: Review updated proposal did not reopen current feedback");
      } else {
        const editor = `${dialog}?.querySelector("textarea:not([readonly])")`;
        await evaluate(tab, `(${editor}).focus()`);
        const tabKey = { key: "Tab", code: "Tab", windowsVirtualKeyCode: 9 };
        await tab.dt.send("Input.dispatchKeyEvent", { ...tabKey, type: "rawKeyDown" }, tab.sessionId);
        await tab.dt.send("Input.dispatchKeyEvent", { ...tabKey, type: "keyUp" }, tab.sessionId);
        const primaryFocused = await until(tab, `document.activeElement === (${sendDraft})`);
        if (primaryFocused.timed_out || tab.decisionAnswerRequests !== requests || tab.answerEditRequests !== edits) {
          throw new Error("answer-receipt: Tab from the draft did not reach Send without submitting");
        }
      }
    }
    await submitDraftWithPendingAnswer(tab, dialog, originalUpdate, waitingAnswerID, originalWords, captureDir);
  }

  if (scenarioName === "answer-receipt") {
    await captureFinalizedAnswers(tab, viewports, themes, captureDir);
    const latest = new URL(await evaluate(tab, "location.href"));
    const currentInspection = new URL(inspectionReference);
    const latestRevision = latest.searchParams.get("revision");
    if (!latestRevision) throw new Error("The current proposal did not expose its revision");
    currentInspection.searchParams.set("revision", latestRevision);
    currentInspection.searchParams.delete("version");
    await readSavedProposalReferences(tab, currentInspection.href, viewports, themes, captureDir);
    await navigate(tab, inspectionReference);
    const source = new URL(inspectionReference);
    const saved = await until(tab, `new URLSearchParams(location.search).get('revision') === ${JSON.stringify(source.searchParams.get("revision"))} &&
      new URLSearchParams(location.search).get('version') === 'saved' &&
      document.querySelector('.doc-paper p')?.textContent.includes('Members collect a hold') &&
      document.getElementById('design-section-pickup-instructions') !== null`);
    if (saved.timed_out) throw new Error("A newer proposal retargeted the posted inspection reference: " +
      await evaluate(tab, "JSON.stringify({ route: location.search, visible: document.querySelector('main')?.innerText.slice(0, 400) })"));
    await readSavedProposalReferences(tab, inspectionReference, viewports, themes, captureDir);
  }

  // Explore post-scenario views (failing loudly if any expected surface is missing).
  if (scenarioName === "design-scale-reading" || scenarioName === "design-failed-eval") {
    const clickedDesign = await evaluate(
      tab,
      `(() => {
        const links = Array.from(document.querySelectorAll("a[href], button"));
        const target = links.find((el) => /^(all flows|system design|current design|inspect design|design)$/i.test((el.textContent || "").trim()));
        if (target) { target.click(); return true; }
        return false;
      })()`
    );
    if (!clickedDesign) {
      await navigate(tab, origin + "/views?view=overview");
    }
    const studioReady = await until(
      tab,
      `Array.from(document.querySelectorAll("a, button, [role='tab']")).some((n) => /^goa source$/i.test((n.textContent || "").trim()))`,
      12000
    );
    if (studioReady.timed_out) {
      throw new Error(`${scenarioName}: Design Studio did not open`);
    }
    await waitForPaint(tab);
    if (scenarioName === "design-scale-reading") {
      extraViews.push(...(await exploreDesignSubtabs(tab, captureDir, scenarioName, viewports, themes)));
    } else {
      const explored = await exploreFailedDesignSubtabs(tab, captureDir, scenarioName, viewports, themes);
      extraViews.push(...explored.tabs);
      failedDesignChecks = explored.checks;
    }
  } else if (scenarioName === "reopen-architect-delivery") {
    await closeAgentsDock(tab);
    await verifyDockTabs(tab, viewports, primaryTheme, true, captureDir);
    await verifyCustomModelLayout(tab, viewports, themes, captureDir);
    await verifyDockPreference(tab, viewports, primaryTheme, captureDir);
  } else if (scenarioName === "verify-repair-recovery") {
    await requireArchitectModelStatus(tab, "Reported an error");
    await closeModels(tab);
    await selectDockTab(tab, "Activity");
    const recovery = await until(tab, `(() => {
      const architect = Array.from(document.querySelectorAll(".activity-panel-role"))
        .find(row => row.querySelector(".activity-panel-role-title")?.textContent.trim().startsWith("Architect"));
      const actions = Array.from(architect?.querySelectorAll("button:not([disabled])") ?? [], button => button.textContent.trim());
      return architect?.querySelector(".activity-panel-state")?.textContent.includes("Reported an error") &&
        actions.includes("Restart") && actions.includes("Open terminal");
    })()`);
    if (recovery.timed_out) {
      throw new Error("verify-repair-recovery: Activity did not offer Restart and the live Architect terminal after new work arrived");
    }
    await closeAgentsDock(tab);
    const actionable = await until(tab, `(() => {
      const needsYou = Array.from(document.querySelectorAll("button, a")).some((item) =>
        /^needs you/i.test(item.textContent.trim()) && item.getBoundingClientRect().width > 0
      );
      return needsYou && document.querySelector(".stage-attention-stack") === null;
    })()`, 10000);
    if (actionable.timed_out) {
      throw new Error("verify-repair-recovery: new work did not stay actionable outside the archived result");
    }
  }

  await drainCSPViolations(tab);
  const finalState = await uxRequest(origin, "GET", "/__ux/state");
  const consoleErrors = tab.console.slice();
  const exceptions = tab.exceptions.slice();
  const allViolations = tab.allCSPViolations.slice();

  await closeTab(tab);

  return {
    scenario: scenarioName,
    origin,
    total_steps: stepsReport.length,
    workspace_setup_ms: Math.round(journeyStarted - setupStarted),
    journey_ms: Math.round(performance.now() - journeyStarted),
    wake_log: finalState.wake_log || [],
    dismiss_check: dismissCheck,
    phone_draft_check: phoneDraftCheck,
    hide_check: hideCheck,
    queue_scale_check: queueScaleCheck,
    reply_action: replyAction,
    replacement_reply: replacementReply,
    lookalike_sender: lookalikeSender,
    failed_design_checks: failedDesignChecks,
    draft_preservation: draftPreservation,
    validate_action: validateAction,
    steps: stepsReport,
    design_tabs: extraViews,
    console_errors: consoleErrors,
    exceptions,
    csp_violations: allViolations,
  };
}

async function main() {
  const inputPath = process.argv[2];
  if (!inputPath) {
    throw new Error("usage: node ux_scenario_harness.cjs <input.json>");
  }
  const input = JSON.parse(fs.readFileSync(inputPath, "utf8"));
  input.testDirectory = path.dirname(path.resolve(inputPath));
  const dt = await DevTools.connect(input.devtools);
  try {
    const version = await dt.send("Browser.getVersion");
    const results = [];
    let activeOrigin = input.origin;
    for (const name of input.scenarios) {
      const result = await runScenario(dt, input, activeOrigin, name);
      activeOrigin = result.origin || activeOrigin;
      results.push(result);
    }
    const report = {
      browser: {
        product: version.product || "",
        protocol: version.protocolVersion || "",
        user_agent: version.userAgent || "",
      },
      scenarios: results,
    };
    if (input.capture_directory) {
      fs.mkdirSync(input.capture_directory, { recursive: true });
      fs.writeFileSync(path.join(input.capture_directory, "report.json"), JSON.stringify(report, null, 2));
    }
    process.stdout.write(JSON.stringify(report) + "\n");
  } finally {
    dt.close();
  }
}

if (require.main === module) {
  main().catch((err) => {
    console.error((err && err.stack) || err);
    process.exit(1);
  });
}
