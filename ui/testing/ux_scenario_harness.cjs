// ux_scenario_harness.cjs drives a real Chromium-family browser through the
// DevTools protocol against a live Highbay uxplayer server. It steps through
// scripted real-server scenarios, captures before/after transition filmstrips
// across desktop and mobile viewports in both light and dark themes, and records
// mechanical UX invariants (layout stability/CLS, checklist and failure
// continuity, calm time, zero leaked plumbing, diagram scale, and input geometry).
// Requires Node 22+ built-in WebSocket and fetch; zero npm dependencies.
"use strict";

const fs = require("node:fs");
const path = require("node:path");

const STEP_TIMEOUT_MS = 20000;
const POLL_MS = 40;

const DEFAULT_VIEWPORTS = [
  { name: "desktop", width: 1440, height: 900, mobile: false },
  { name: "phone", width: 390, height: 844, mobile: true },
];

const DEFAULT_THEMES = ["light", "dark"];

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
    if (typeof PerformanceObserver === "function") {
      try {
        const observer = new PerformanceObserver((list) => {
          for (const entry of list.getEntries()) {
            if (!entry.hadRecentInput) {
              shifts.push({
                value: entry.value || 0,
                start_time: entry.startTime || 0,
              });
            }
          }
        });
        observer.observe({ type: "layout-shift", buffered: true });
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

async function openTab(dt) {
  const { targetId } = await dt.send("Target.createTarget", { url: "about:blank" });
  const { sessionId } = await dt.send("Target.attachToTarget", { targetId, flatten: true });
  const tab = {
    dt,
    targetId,
    sessionId,
    console: [],
    exceptions: [],
    pendingPaths: new Map(),
    workspaceOverviewDone: 0,
    buildOrChangeDone: 0,
  };
  dt.on((message) => {
    if (message.sessionId !== sessionId) {
      return;
    }
    if (message.method === "Network.requestWillBeSent") {
      try {
        const u = new URL(message.params.request.url);
        tab.pendingPaths.set(message.params.requestId, u.pathname);
      } catch {
        // Non-HTTP URL.
      }
      return;
    }
    if (message.method === "Network.loadingFinished") {
      const p = tab.pendingPaths.get(message.params.requestId);
      tab.pendingPaths.delete(message.params.requestId);
      if (p === "/workspace/overview") {
        tab.workspaceOverviewDone++;
      } else if (p && (p.startsWith("/builds/") || p.startsWith("/changes/") || p.startsWith("/studio/"))) {
        tab.buildOrChangeDone++;
      }
      return;
    }
    if (message.method === "Network.loadingFailed") {
      tab.pendingPaths.delete(message.params.requestId);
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
  await dt.send("Network.enable", {}, sessionId);
  await dt.send("Runtime.enable", {}, sessionId);
  await dt.send("Log.enable", {}, sessionId);
  return tab;
}

// waitForWorkspaceRefresh waits for the browser's live WaitForChanges loop to
// complete at least one fresh GET /workspace/overview response (plus a short
// settle window for any follow-up build/change read and React paint).
async function waitForWorkspaceRefresh(tab, beforeCount, timeoutMs = 8000) {
  const deadline = Date.now() + timeoutMs;
  while (tab.workspaceOverviewDone <= beforeCount && Date.now() < deadline) {
    await sleep(40);
  }
  // Allow any chained GetBuild / GetChange / GetConversation fetch triggered by
  // the new overview version to finish and paint.
  const followBefore = tab.buildOrChangeDone;
  const followDeadline = Date.now() + 400;
  while (tab.buildOrChangeDone === followBefore && Date.now() < followDeadline) {
    await sleep(40);
  }
  await evaluate(tab, "new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)))");
}

async function closeTab(tab) {
  await tab.dt.send("Target.closeTarget", { targetId: tab.targetId });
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

async function setViewportAndTheme(tab, viewport, theme) {
  await tab.dt.send(
    "Emulation.setDeviceMetricsOverride",
    { width: viewport.width, height: viewport.height, deviceScaleFactor: 1, mobile: Boolean(viewport.mobile) },
    tab.sessionId
  );
  await tab.dt.send(
    "Emulation.setEmulatedMedia",
    { features: [{ name: "prefers-color-scheme", value: theme }] },
    tab.sessionId
  );
  await sleep(90);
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
  if (!resp.ok) {
    throw new Error(method + " " + endpoint + " failed (" + resp.status + "): " + text);
  }
  return text ? JSON.parse(text) : {};
}

// collectMetrics inspects the live rendered DOM in Chromium and returns objective
// geometry, checklist, failure, stopwatch, plumbing, diagram, and overflow facts.
async function collectMetrics(tab) {
  return evaluate(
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

      // Anchor rectangles for key structural regions to detect vertical layout jumps.
      const anchorSelectors = [
        { key: "stage_heading", selector: "main h1, .stage-lead h1, .workspace-stage h1" },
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

      // Live checklist step items currently rendered.
      const stepEls = Array.from(document.querySelectorAll(".agent-work-steps li, [data-work-step]")).filter(visible);
      const checklistSteps = stepEls.map((el) => ({
        status: el.getAttribute("data-status") || "",
        text: clean(el.textContent),
      }));

      // Visible failure notices or verification-failed banners.
      const bodyText = clean(document.body ? document.body.innerText : "");
      const failureNotices = Array.from(
        document.querySelectorAll("[role='alert'], .ui-alert, .build-verify-card, .verify-card, .stage-banner, h1, h2, h3, p")
      )
        .filter(visible)
        .map((el) => clean(el.textContent))
        .filter((t) => /verification failed|did not pass|failed|unavailable|not running/i.test(t) && t.length <= 240);
      const uniqueFailures = Array.from(new Set(failureNotices)).slice(0, 12);

      // Ticking 1-second stopwatch patterns inside active status chrome.
      const statusEls = Array.from(
        document.querySelectorAll(
          ".workspace-bar, .agent-work-card, .agent-work-strip, .build-pipeline, .build-services, .build-worker-card, .build-worker-inline, .stage-live-card, .live-team-card, [data-live-status]"
        )
      ).filter(visible);
      const statusText = statusEls.map((el) => clean(el.innerText)).join(" | ");
      const stopwatchMatches = Array.from(
        new Set(statusText.match(/\\b(?:\\d+m\\s+)?\\d+s\\b/g) || [])
      );

      // Leaked internal plumbing: raw Chorus handles, unresolved @service:/@flow:, raw snake_case branch labels.
      const rawHandles = Array.from(
        new Set(bodyText.match(/@(?:guide|builder|skeptic|test-writer)-[a-z0-9-]+/gi) || [])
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

      // Clipped text inputs/textareas (e.g. Find a section input clipped at top/sides).
      const clippedInputs = [];
      for (const input of Array.from(document.querySelectorAll("input:not([type='hidden']), textarea")).filter(visible)) {
        const r = input.getBoundingClientRect();
        let parent = input.parentElement;
        while (parent && parent !== document.body) {
          const st = getComputedStyle(parent);
          const clipsX = st.overflowX === "hidden" || st.overflowX === "clip" || st.overflowX === "auto" || st.overflowX === "scroll";
          const clipsY = st.overflowY === "hidden" || st.overflowY === "clip" || st.overflowY === "auto" || st.overflowY === "scroll";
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

      // Embedded diagram SVG typography proportionality.
      const diagrams = [];
      for (const svg of Array.from(document.querySelectorAll(".design-diagram svg, .doc-diagram svg, svg")).filter(visible)) {
        const r = svg.getBoundingClientRect();
        if (r.width < 120 || r.height < 60) continue;
        const texts = Array.from(svg.querySelectorAll("text"));
        if (texts.length === 0) continue;
        let maxFontPx = 0;
        let boldCount = 0;
        for (const t of texts) {
          const box = t.getBoundingClientRect();
          const st = getComputedStyle(t);
          // Scale computed SVG font size by the effective CTM so zoomed SVGs report true screen px.
          let effectivePx = parseFloat(st.fontSize) || 0;
          try {
            const ctm = t.getScreenCTM();
            if (ctm) {
              const scale = Math.hypot(ctm.a, ctm.b);
              if (scale > 0) effectivePx = effectivePx * scale;
            }
          } catch {
            // Fall back to computed font size.
          }
          if (box.height > 0 && effectivePx > maxFontPx) maxFontPx = effectivePx;
          if (st.fontWeight === "bold" || Number(st.fontWeight) >= 600) boldCount++;
        }
        diagrams.push({
          width: Math.round(r.width),
          height: Math.round(r.height),
          text_nodes: texts.length,
          max_font_px: Math.round(maxFontPx * 10) / 10,
          bold_text_nodes: boldCount,
        });
      }

      const outlineCount = Array.from(document.querySelectorAll(".doc-outline a, .doc-outline button")).filter(visible).length;
      const openDiagramLinks = Array.from(document.querySelectorAll("a, button"))
        .filter(visible)
        .filter((el) => /open diagram/i.test(clean(el.textContent))).length;

      const shifts = (window.__highbayLayoutShifts || []).slice();
      const clsTotal = Math.round(shifts.reduce((acc, s) => acc + (s.value || 0), 0) * 10000) / 10000;

      return {
        url: location.href,
        title: document.title,
        viewport_width: document.documentElement.clientWidth,
        scroll_width: document.documentElement.scrollWidth,
        overflow_px: Math.max(0, document.documentElement.scrollWidth - document.documentElement.clientWidth),
        cls_total: clsTotal,
        layout_shift_count: shifts.length,
        anchors,
        checklist_count: checklistSteps.length,
        checklist_steps: checklistSteps,
        failure_notices: uniqueFailures,
        stopwatch_matches: stopwatchMatches,
        status_snapshot: statusText.slice(0, 400),
        raw_handles: rawHandles,
        raw_at_tokens: rawAtTokens,
        raw_snake_branches: rawSnakeBranches,
        clipped_inputs: clippedInputs,
        diagrams,
        outline_count: outlineCount,
        open_diagram_links: openDiagramLinks,
        csp_violations: (window.__highbayViolations || []).slice(),
      };
    })()`
  );
}

// diffAnchors compares visible anchor rects before and after a live update.
function diffAnchors(before, after) {
  const deltas = [];
  for (const [key, b] of Object.entries(before || {})) {
    const a = (after || {})[key];
    if (!a) continue;
    const dy = a.top - b.top;
    const dh = a.height - b.height;
    if (Math.abs(dy) >= 2 || Math.abs(dh) >= 2) {
      deltas.push({
        anchor: key,
        before_top: b.top,
        after_top: a.top,
        delta_y: dy,
        before_height: b.height,
        after_height: a.height,
        delta_height: dh,
      });
    }
  }
  return deltas;
}

// openScenarioStart navigates from Project Home into the active change or view
// that matches the scenario under test using normal links/tabs.
async function openScenarioStart(tab, scenarioName, state) {
  await until(tab, "document.querySelector('.workspace-bar') !== null");
  await sleep(180);

  if (state.change_id) {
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
      await sleep(250);
    }
  }

  // Navigate to Build for build/recovery scenarios, or stay on Project Home / active change.
  if (scenarioName === "build-turn-pause" || scenarioName === "verify-repair-recovery") {
    await evaluate(
      tab,
      `(() => {
        const links = Array.from(document.querySelectorAll("a, button"));
        const target = links.find((el) => /^build$/i.test((el.textContent || "").trim()));
        if (target && target.getAttribute("aria-current") !== "page") {
          target.click();
          return true;
        }
        return false;
      })()`
    );
    await sleep(300);
  }
}

// openProjectChannel ensures the Project channel dock is visible so channel
// attribution, raw handles, and lookalike messages are measured and captured.
async function openProjectChannel(tab) {
  await evaluate(
    tab,
    `(() => {
      const hasChannel = Boolean(document.querySelector(".workspace-channel, .channel-messages, [data-channel-messages]"));
      if (hasChannel) return true;
      const btn = Array.from(document.querySelectorAll("button, a")).find((el) =>
        /^agents|^project channel$/i.test((el.textContent || "").trim())
      );
      if (btn) btn.click();
      return Boolean(btn);
    })()`
  );
  await sleep(300);
}

// captureMatrix captures desktop & phone viewports in light & dark themes.
async function captureMatrix(tab, captureDir, scenarioName, prefix, viewports, themes) {
  if (!captureDir) return [];
  const files = [];
  for (const vp of viewports) {
    for (const theme of themes) {
      await setViewportAndTheme(tab, vp, theme);
      const rel = path.join(scenarioName, `${prefix}-${vp.name}-${theme}.png`);
      const full = path.join(captureDir, rel);
      await capturePNG(tab, full);
      files.push(rel);
    }
  }
  // Restore primary desktop light viewport for subsequent interaction/metrics.
  await setViewportAndTheme(tab, viewports[0], themes[0]);
  return files;
}

// exerciseIdentityReply opens Needs you, clicks the Architect's waiting message
// row to open Project channel, clicks Reply on the Architect's message, and
// sends an answer through the real composer.
async function exerciseIdentityReply(tab) {
  const opened = await evaluate(
    tab,
    `(() => {
      const clickByText = (re) => {
        const el = Array.from(document.querySelectorAll("a, button")).find((n) => re.test((n.textContent || "").trim()));
        if (el) { el.click(); return true; }
        return false;
      };
      if (clickByText(/^needs you/i)) return "needs_you";
      if (clickByText(/^reply$/i)) return "inline_reply";
      if (clickByText(/^agents/i)) return "agents";
      return "";
    })()`
  );
  await sleep(300);
  if (opened === "needs_you") {
    await until(tab, "document.querySelector('.workspace-waiting button, .workspace-waiting a') !== null", 5000);
    await evaluate(
      tab,
      `(() => {
        const row = Array.from(document.querySelectorAll(".workspace-waiting button, .workspace-waiting a")).find((n) =>
          /architect/i.test(n.textContent || "")
        );
        if (row) row.click();
      })()`
    );
    await until(tab, "document.querySelector('.workspace-channel-compose textarea') !== null", 5000);
    await sleep(150);
  }
  await evaluate(
    tab,
    `(() => {
      const replyBtn =
        document.querySelector("button[aria-label^='Reply to Architect']") ||
        Array.from(document.querySelectorAll(".workspace-channel button")).find((n) =>
          /^reply$/i.test((n.textContent || "").trim())
        );
      if (replyBtn) replyBtn.click();
    })()`
  );
  await sleep(150);
  const typed = await evaluate(
    tab,
    `(() => {
      const ta =
        document.querySelector(".workspace-channel-compose textarea") ||
        Array.from(document.querySelectorAll("textarea")).find((el) => {
          const r = el.getBoundingClientRect();
          return r.width > 0 && r.height > 0;
        });
      if (!ta) return false;
      ta.focus();
      const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value").set;
      setter.call(ta, "Expire reservations after 24 hours.");
      ta.dispatchEvent(new Event("input", { bubbles: true }));
      return true;
    })()`
  );
  if (!typed) {
    return { opened, sent: false };
  }
  // Let React flush the controlled textarea state so the Send button enables.
  await sleep(150);
  const sent = await evaluate(
    tab,
    `(() => {
      const form = document.querySelector(".workspace-channel-compose") || document.body;
      const send =
        form.querySelector("button[type='submit']:not(:disabled)") ||
        Array.from(form.querySelectorAll("button")).find(
          (b) => !b.disabled && /^(send|reply)/i.test((b.textContent || "").trim())
        );
      if (send) { send.click(); return true; }
      return false;
    })()`
  );
  if (sent) {
    await sleep(500);
  }
  return { opened, sent };
}

// clickRecoveryStart clicks the Build recovery button ("Start the agents" or
// "Restart ...") if present on screen, returning whether manual intervention
// was required to wake the ended managed Builder.
async function clickRecoveryStart(tab) {
  const label = await evaluate(
    tab,
    `(() => {
      const btn = Array.from(document.querySelectorAll("button")).find((b) =>
        !b.disabled && /^(start the agents|restart\\b|start agents)/i.test((b.textContent || "").trim())
      );
      if (!btn) return "";
      const txt = (btn.textContent || "").trim();
      btn.click();
      return txt;
    })()`
  );
  if (label) {
    await sleep(450);
  }
  return { clicked: Boolean(label), button_label: label };
}

// approveAndMergeInValidate navigates from Build completion into Validate,
// captures Validate Overview, and clicks "Approve and merge" so the real
// server lands the verified candidate onto the project's Git branch.
async function approveAndMergeInValidate(tab, captureDir, scenarioName, viewports, themes) {
  const opened = await evaluate(
    tab,
    `(() => {
      const target = Array.from(document.querySelectorAll("a, button")).find((el) =>
        /^(review result|review & ship|review and ship|validate)$/i.test((el.textContent || "").trim())
      );
      if (!target) return "";
      const txt = (target.textContent || "").trim();
      target.click();
      return txt;
    })()`
  );
  await sleep(450);
  const validateMetrics = await collectMetrics(tab);
  const validateCaptures = await captureMatrix(tab, captureDir, scenarioName, "validate-overview", viewports, themes);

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
        !b.disabled && /approve and merge/i.test((b.textContent || "").trim())
      );
      if (!btn) return "";
      const txt = (btn.textContent || "").trim();
      btn.click();
      return txt;
    })()`
  );
  if (merged) {
    await sleep(600);
  }
  return {
    opened_via: opened,
    merge_button: merged,
    merged_clicked: Boolean(merged),
    metrics: validateMetrics,
    captures: validateCaptures,
  };
}

// exploreDesignSubtabs visits Overview, Walk, Design doc (flows), Goa source,
// Contracts, and Architecture in Scenario 4 so captures and metrics cover every reading surface.
async function exploreDesignSubtabs(tab, captureDir, scenarioName, viewports, themes) {
  const tabReports = [];
  const tabsToVisit = [
    { key: "overview", pattern: /^(overview|all flows)$/i },
    { key: "walk", pattern: /^walk$/i },
    { key: "design_doc", pattern: /^design doc$/i },
    { key: "goa_source", pattern: /^goa source$/i },
    { key: "architecture", pattern: /^architecture$/i },
    { key: "contracts", pattern: /^contracts$/i },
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
    if (!switched) continue;
    await sleep(450);

    // On Design doc, select Flows (flows.md) from the left document navigation if present.
    if (item.key === "design_doc") {
      await evaluate(
        tab,
        `(() => {
          const flowLink = Array.from(document.querySelectorAll(".doc-nav a, .doc-nav button, a, button")).find((n) =>
            /^flows(\\.md)?$/i.test((n.textContent || "").trim()) || /flows\\.md/i.test(n.getAttribute("href") || "")
          );
          if (flowLink) flowLink.click();
        })()`
      );
      await sleep(450);
    }

    const metrics = await collectMetrics(tab);
    const captures = await captureMatrix(tab, captureDir, scenarioName, `tab-${item.key}`, viewports, themes);
    tabReports.push({ tab: item.key, metrics, captures });
  }
  return tabReports;
}

// probeDraftPreservation opens the Project channel / composer, types an unsent
// draft, advances one live transition via stepFn, and checks whether focus and
// draft text survive untouched before closing the dock cleanly.
async function probeDraftPreservation(tab, stepFn) {
  const draftText = "Hold off on webhook retries until we confirm idempotency.";
  const armed = await evaluate(
    tab,
    `(() => {
      const btn = Array.from(document.querySelectorAll("button, a")).find((el) =>
        /^agents|^project channel$|^message team$/i.test((el.textContent || "").trim())
      );
      if (btn) btn.click();
      return Boolean(btn);
    })()`
  );
  if (!armed) {
    const nextState = await stepFn();
    return { nextState, probe: { exercised: false, draft_preserved: false, focus_preserved: false } };
  }
  await sleep(250);
  const typed = await evaluate(
    tab,
    `(() => {
      const ta = Array.from(document.querySelectorAll("textarea")).find((el) => {
        const r = el.getBoundingClientRect();
        return r.width > 0 && r.height > 0;
      });
      if (!ta) return false;
      ta.focus();
      const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value").set;
      setter.call(ta, ${JSON.stringify(draftText)});
      ta.dispatchEvent(new Event("input", { bubbles: true }));
      return document.activeElement === ta && ta.value === ${JSON.stringify(draftText)};
    })()`
  );
  const nextState = await stepFn();
  await sleep(450);
  const after = await evaluate(
    tab,
    `(() => {
      const ta = Array.from(document.querySelectorAll("textarea")).find((el) => {
        const r = el.getBoundingClientRect();
        return r.width > 0 && r.height > 0;
      });
      return {
        draft_preserved: Boolean(ta && ta.value === ${JSON.stringify(draftText)}),
        focus_preserved: Boolean(ta && document.activeElement === ta),
      };
    })()`
  );
  // Close the dock/drawer so subsequent Build filmstrips capture the clean stage.
  await evaluate(
    tab,
    `(() => {
      const close = Array.from(document.querySelectorAll("button[aria-label], button")).find((el) =>
        /close|hide/i.test((el.getAttribute("aria-label") || el.textContent || "").trim()) &&
        el.closest(".workspace-dock, .dock, [role='dialog']")
      );
      if (close) close.click();
    })()`
  );
  await sleep(150);
  return { nextState, probe: { exercised: typed, ...after } };
}

async function runScenario(dt, input, activeOrigin, scenarioName) {
  const viewports = input.viewports && input.viewports.length ? input.viewports : DEFAULT_VIEWPORTS;
  const themes = input.themes && input.themes.length ? input.themes : DEFAULT_THEMES;
  const captureDir = input.capture_directory || "";

  // Reuse the active server if it is already freshly initialized at step 0 for
  // this scenario; otherwise switch to a fresh project server on a new loopback origin.
  let state = await uxRequest(activeOrigin, "GET", "/__ux/state");
  if (state.scenario !== scenarioName || state.step_index !== 0) {
    state = await uxRequest(activeOrigin, "POST", "/__ux/scenario", { name: scenarioName });
  }
  const origin = state.origin || activeOrigin;
  const { url } = await uxRequest(origin, "POST", "/__ux/link");

  const tab = await openTab(dt);
  await setViewportAndTheme(tab, viewports[0], themes[0]);
  await navigate(tab, url);
  await openScenarioStart(tab, scenarioName, state);

  const stepsReport = [];
  let prevMetrics = null;
  let prevChecklistCount = 0;
  let sawFailureBeforePass = false;
  let replyAction = null;
  let draftPreservation = null;
  let recoveryAction = null;
  let validateAction = null;

  const recordStep = async (currentState, phaseLabel, beforeSnapshot) => {
    const metrics = await collectMetrics(tab);

    // Check 1-second stopwatch ticking by sampling status text 1.1s apart when live work is shown.
    let tickedOverOneSecond = false;
    if (metrics.stopwatch_matches.length > 0) {
      const firstStatus = metrics.status_snapshot;
      await sleep(1150);
      const second = await collectMetrics(tab);
      tickedOverOneSecond = second.status_snapshot !== firstStatus;
    }

    const slug = String(currentState.step_index).padStart(2, "0") + "-" + String(currentState.step_name || "step").replace(/[^a-z0-9_-]+/gi, "-");
    const captures = await captureMatrix(tab, captureDir, scenarioName, slug, viewports, themes);

    const anchorDeltas = beforeSnapshot ? diffAnchors(beforeSnapshot.anchors, metrics.anchors) : [];
    const clsDelta = beforeSnapshot ? Math.round((metrics.cls_total - beforeSnapshot.cls_total) * 10000) / 10000 : metrics.cls_total;
    const checklistVanished =
      prevChecklistCount > 0 &&
      !/finish|pass|complete|merged/i.test(String(currentState.step_name || "")) &&
      metrics.checklist_count < prevChecklistCount;
    if (metrics.failure_notices.length > 0) {
      sawFailureBeforePass = true;
    }
    const failureVanished =
      sawFailureBeforePass &&
      !/pass|complete|merged|validate/i.test(String(currentState.step_name || "")) &&
      metrics.failure_notices.length === 0;

    prevChecklistCount = Math.max(prevChecklistCount, metrics.checklist_count);
    prevMetrics = metrics;

    stepsReport.push({
      step_index: currentState.step_index,
      step_name: currentState.step_name,
      phase: phaseLabel,
      summary: currentState.summary || "",
      cls_delta: clsDelta,
      anchor_deltas: anchorDeltas,
      checklist_vanished: checklistVanished,
      failure_vanished: failureVanished,
      ticked_over_1s: tickedOverOneSecond,
      metrics,
      captures,
    });
  };

  // Step 0 (initial rendered state).
  await recordStep(state, "initial", null);

  // Step through every subsequent milestone, capturing immediately BEFORE and AFTER each transition.
  while (!state.done) {
    const beforeSnapshot = await collectMetrics(tab);
    let beforeCapture = "";
    if (captureDir) {
      await setViewportAndTheme(tab, viewports[0], themes[0]);
      const preSlug = String(state.step_index).padStart(2, "0") + "-" + String(state.step_name || "step").replace(/[^a-z0-9_-]+/gi, "-");
      beforeCapture = path.join(scenarioName, `${preSlug}-before-next-desktop-light.png`);
      await capturePNG(tab, path.join(captureDir, beforeCapture));
    }

    // Before stepping past question-posted into answer-observed, reply via Needs you / inline reply.
    if (scenarioName === "identity-wake-spoof" && state.step_name === "question-posted" && replyAction === null) {
      replyAction = await exerciseIdentityReply(tab);
    }

    // Before stepping past repair-awaiting-worker, click manual recovery if present
    // (on v0.3.0 the ended managed Builder stalls until clicked; Wave 1 auto-resumes).
    if (scenarioName === "verify-repair-recovery" && state.step_name === "repair-awaiting-worker" && recoveryAction === null) {
      recoveryAction = await clickRecoveryStart(tab);
    }

    // Before stepping past verification-passed into merged, open Validate and click Approve and merge.
    if (scenarioName === "verify-repair-recovery" && state.step_name === "verification-passed" && validateAction === null) {
      validateAction = await approveAndMergeInValidate(tab, captureDir, scenarioName, viewports, themes);
    }

  // Measure clean unobstructed Build CLS across workers-report-progress -> workers-between-turns -> workers-resume,
    // then probe unsent draft & focus preservation across workers-resume -> workers-finish.
    const overviewBeforeStep = tab.workspaceOverviewDone;
    if (scenarioName === "build-turn-pause" && draftPreservation === null && state.step_name === "workers-resume") {
      const res = await probeDraftPreservation(tab, async () => {
        const next = await uxRequest(origin, "POST", "/__ux/step");
        await waitForWorkspaceRefresh(tab, overviewBeforeStep);
        return next;
      });
      state = res.nextState;
      draftPreservation = res.probe;
    } else {
      state = await uxRequest(origin, "POST", "/__ux/step");
      // Wait for the browser's real WaitForChanges -> GET /workspace/overview refresh to render.
      await waitForWorkspaceRefresh(tab, overviewBeforeStep);
    }

    // In Scenario 3, open Project channel after replacement/lookalike so channel
    // display attribution and raw handles are both captured and audited.
    if (
      scenarioName === "identity-wake-spoof" &&
      (state.step_name === "architect-replaced" || state.step_name === "lookalike-posted")
    ) {
      await openProjectChannel(tab);
    }

    // Capture the immediate post-update desktop-light frame to catch transient jumps/flickers.
    if (captureDir) {
      await setViewportAndTheme(tab, viewports[0], themes[0]);
      const postSlug = String(state.step_index).padStart(2, "0") + "-" + String(state.step_name || "step").replace(/[^a-z0-9_-]+/gi, "-");
      await capturePNG(tab, path.join(captureDir, scenarioName, `${postSlug}-after-update-desktop-light.png`));
    }

    // In Scenario 4, open Design via UI link when available, falling back to
    // the real bookmarked /views?view=overview route on v0.3.0 (where existing
    // adopted repos without merged changes omit the link from Project Home).
    if (scenarioName === "design-scale-reading" && state.step_name === "design-evaluated") {
      const clicked = await evaluate(
        tab,
        `(() => {
          const links = Array.from(document.querySelectorAll("a[href], button"));
          const target = links.find((el) => /^(all flows|system design|current design|inspect design|design)$/i.test((el.textContent || "").trim()));
          if (target) { target.click(); return true; }
          return false;
        })()`
      );
      if (!clicked) {
        await navigate(tab, origin + "/views?view=overview");
      }
      await until(
        tab,
        `Array.from(document.querySelectorAll("a, button, [role='tab']")).some((n) => /^goa source$/i.test((n.textContent || "").trim()))`,
        12000
      );
      await sleep(350);
    }

    await recordStep(state, "transition", beforeSnapshot);
    if (beforeCapture) {
      stepsReport[stepsReport.length - 1].before_capture = beforeCapture;
    }
  }

  let extraViews = [];
  if (scenarioName === "design-scale-reading") {
    extraViews = await exploreDesignSubtabs(tab, captureDir, scenarioName, viewports, themes);
  } else if (scenarioName === "verify-repair-recovery") {
    // Capture Validate and Project Home after verification/merge if reachable.
    for (const nav of [
      { key: "validate", pattern: /^validate$/i },
      { key: "project_home", pattern: /^project$/i },
    ]) {
      const switched = await evaluate(
        tab,
        `(() => {
          const re = new RegExp(${JSON.stringify(nav.pattern.source)}, "i");
          const el = Array.from(document.querySelectorAll("a, button")).find((n) => re.test((n.textContent || "").trim()));
          if (el) { el.click(); return true; }
          return false;
        })()`
      );
      if (!switched) continue;
      await sleep(350);
      const metrics = await collectMetrics(tab);
      const captures = await captureMatrix(tab, captureDir, scenarioName, `view-${nav.key}`, viewports, themes);
      extraViews.push({ tab: nav.key, metrics, captures });
    }
  }

  const finalState = await uxRequest(origin, "GET", "/__ux/state");
  const consoleErrors = tab.console.slice();
  const exceptions = tab.exceptions.slice();
  const violations = (prevMetrics && prevMetrics.csp_violations) || [];

  await closeTab(tab);

  return {
    scenario: scenarioName,
    origin,
    total_steps: stepsReport.length,
    wake_log: finalState.wake_log || [],
    reply_action: replyAction,
    draft_preservation: draftPreservation,
    recovery_action: recoveryAction,
    validate_action: validateAction,
    steps: stepsReport,
    design_tabs: extraViews,
    console_errors: consoleErrors,
    exceptions,
    csp_violations: violations,
  };
}

async function main() {
  const inputPath = process.argv[2];
  if (!inputPath) {
    throw new Error("usage: node ux_scenario_harness.cjs <input.json>");
  }
  const input = JSON.parse(fs.readFileSync(inputPath, "utf8"));
  const dt = await DevTools.connect(input.devtools);
  try {
    const version = await dt.send("Browser.getVersion");
    const scenarios = input.scenarios || [
      "build-turn-pause",
      "verify-repair-recovery",
      "identity-wake-spoof",
      "design-scale-reading",
    ];
    const results = [];
    let activeOrigin = input.origin;
    for (const name of scenarios) {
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
