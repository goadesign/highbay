// The Agents controller defers focus until its destination has rendered.
const assert = require("node:assert/strict");
const { MessageChannel } = require("node:worker_threads");
const path = require("node:path");
const { buildSync } = require("esbuild");
const { JSDOM } = require("jsdom");

// Use the real opener, dock and Needs you tray with one saved decision.
const view = `
  import React, { act } from "react";
  import { createRoot } from "react-dom/client";
  import { createAgentsController } from "./src/workspace-agents-controller";
  import { ActivitySummary } from "./src/ui/activity-panel";
  import { NeedsYouTray } from "./src/ui/attention";
  import { Dock } from "./src/ui/dock";

  const root = createRoot(document.getElementById("highbay-workspace-view"));
  const waiting = [{ request: { type: "question", value: {
    change_id: "notifications",
    request_revision: "proposal",
    decision_key: "when",
    summary: "Notification design",
    prompt: "When should the owner be notified?",
  } } }];
  const idle = () => {};
  const agents = createAgentsController({
    draftScope: "focus-proof",
    request: async () => { throw new Error("Unexpected server request"); },
    refresh: async () => true,
    render,
    canAct: () => true,
    isSessionActive: () => true,
  });
  export let selectedDecision;
  export { act };
  export function unmount() { root.unmount(); }
  export function render() {
    root.render(<>
      <button id="highbay-agents-toggle" onClick={agents.toggle}>Agents</button>
      <NeedsYouTray open={agents.state.needsYouOpen} onOpenChange={agents.setNeedsYouOpen}
        waiting={waiting} changes={[]} unreadable={[]} roles={[]} messages={[]}
        statusUnknown={false} disconnected={false} showChannelLink={false}
        onNavigate={(address) => { selectedDecision = address.proposal?.decision; }}
        onOpenAgent={idle} onFocusAgent={idle} onOpenRecovery={idle}
        onOpenWorkingCopyReview={idle} onOpenChannel={idle}
        onReplyPersonQuestion={idle} onDismissQuestion={idle} onRetry={idle} />
      {agents.state.open ? null : <ActivitySummary details onOpen={agents.openActivity}
        row={{ title: "Architect", detail: "Proposal ready", tone: "you" }} />}
      <Dock open={agents.state.open} expanded={false} hidden={false} label="Agents"
        value={agents.state.tab} onChange={agents.selectTab} onClose={() => agents.close()}
        tabs={[{ id: "activity", label: "Activity", content: <p>Agent activity</p> }]} />
    </>);
  }
`;

// Bundle once, then isolate state and focus for each interaction order.
async function testAgentsFocus(t) {
  const { outputFiles } = buildSync({
    stdin: { contents: view, loader: "tsx", resolveDir: path.join(__dirname, "..") },
    bundle: true, format: "iife", globalName: "focusView", write: false,
    define: { "process.env.NODE_ENV": '"development"' },
  });
  for (const action of ["open Activity", "collapse Agents"]) {
    await t.test(action + " yields to the newer Needs you interaction", () =>
      withView(outputFiles[0].text, async ({ win, fixture, find }) => {
        const runFocus = await interleaveAgentsAction(win, fixture, find, action);
        await fixture.act(() => {
          const trigger = find("#highbay-needs-you-toggle");
          trigger.focus();
          trigger.click();
        });
        const tray = find("#highbay-needs-you-tray");
        const decision = find("#highbay-needs-you-tray a[href*=decision]");
        assert.equal(win.document.activeElement.id, tray.id);
        await fixture.act(runFocus);
        assert.equal(win.document.activeElement.id, tray.id, "the older focus callback moved focus");
        assert.equal(decision.isConnected, true, "the question link disappeared");
        assert.equal(find("#highbay-needs-you-toggle").getAttribute("aria-expanded"), "true");
        await fixture.act(() => decision.click());
        assert.equal(fixture.selectedDecision, "when");
      }));
    await t.test(action + " moves keyboard focus when uninterrupted", () =>
      withView(outputFiles[0].text, async ({ win, fixture, find }) => {
        const runFocus = await interleaveAgentsAction(win, fixture, find, action);
        await fixture.act(runFocus);
        assert.ok(win.document.activeElement === find(action === "open Activity"
          ? '#highbay-agents [role="tab"][aria-selected="true"]'
          : "#highbay-agents-toggle"), "focus should reach the destination of the action");
      }));
  }
}

// Hold only the controller's frame while the real React and Radix effects run.
async function interleaveAgentsAction(win, fixture, find, action) {
  if (action === "collapse Agents") {
    await fixture.act(() => {
      const trigger = find("#highbay-agents-toggle");
      trigger.focus();
      trigger.click();
    });
  }
  const control = find(action === "open Activity" ? "#highbay-activity-toggle" : "#highbay-dock-close");
  const callbacks = [];
  await fixture.act(() => {
    control.focus();
    const raf = win.requestAnimationFrame;
    win.requestAnimationFrame = (callback) => callbacks.push(callback);
    try {
      control.click();
    } finally {
      win.requestAnimationFrame = raf;
    }
  });
  assert.equal(callbacks.length, 1, "the action should queue a single focus transfer");
  // jsdom does not blur a newly inert node as browsers do.
  if (control.closest("[inert]") !== null && control === win.document.activeElement) control.blur();
  assert.ok(win.document.activeElement === win.document.body, "the old control released focus");
  return () => callbacks[0](win.performance.now());
}

// Run the real focus and popover events without a browser or a server.
async function withView(code, check) {
  const channels = [];
  const { window: win } = new JSDOM('<div id="highbay-workspace-view"></div>', {
    url: "http://fixture.test/views", pretendToBeVisual: true, runScripts: "outside-only",
    beforeParse(window) {
      window.IS_REACT_ACT_ENVIRONMENT = true;
      window.MessageChannel = class extends MessageChannel {
        constructor() { super(); channels.push(this); }
      };
      window.matchMedia = (media) => ({
        media, matches: media.includes("max-width"), addEventListener() {}, removeEventListener() {},
      });
      window.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
      window.HTMLCanvasElement.prototype.getContext = () => null;
      window.HTMLElement.prototype.scrollIntoView = () => {};
      window.TextEncoder = TextEncoder;
      window.TextDecoder = TextDecoder;
    },
  });
  win.eval(code + "\nwindow.focusView = focusView;");
  const fixture = win.focusView;
  const find = (selector) => {
    const node = win.document.querySelector(selector);
    assert.ok(node, selector);
    return node;
  };
  try {
    await fixture.act(fixture.render);
    await check({ win, fixture, find });
  } finally {
    await fixture.act(fixture.unmount);
    win.close();
    for (const { port1, port2 } of channels) {
      port1.close();
      port2.close();
    }
  }
}

module.exports = testAgentsFocus;
