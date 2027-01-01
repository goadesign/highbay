// The Agents controller defers focus until its destination has rendered.
const assert = require("node:assert/strict");
const { MessageChannel } = require("node:worker_threads");
const path = require("node:path");
const { buildSync } = require("esbuild");
const { JSDOM } = require("jsdom");

// Use the real Agents box, dock and Needs you tray with one saved decision.
const view = `
  import React, { act } from "react";
  import { createRoot } from "react-dom/client";
  import { createAgentsController } from "./src/workspace-agents-controller";
  import { ActivityDetails, AgentsBox } from "./src/ui/activity-panel";
  import { NeedsYouTray } from "./src/ui/attention";
  import { ModalDialog } from "./src/ui/dialog";
  import { Dock } from "./src/ui/dock";
  import { TerminalPane } from "./src/ui/terminal";
  import { QuickMessagePopover } from "./src/features/agents/quick-message";

  const root = createRoot(document.getElementById("highbay-workspace-view"));
  const waiting = [{
    request: { type: "question", value: {
      change_id: "synthetic-change", request_revision: "synthetic-revision",
      decision_key: "notify", summary: "Notification design",
      prompt: "When should the owner be notified?",
    } },
  }];
  const role = {
    handle: "architect", role: "guide", availability: "stopped", state: "error",
    attention: "none", has_terminal: false, managed_terminal_ids: [], terminal_managed: false, assignment: "unread",
    agent_state: { type: "recovery", value: { reason: "session_failed" } }, launch_action: { type: "restart", value: {} },
  };
  const alternateRole = { ...role, handle: "skeptic", role: "skeptic" };
  const replyMessage = {
    id: "m-reply-7", seq: 7, sender: "skeptic", sender_role: "skeptic", target: "#orders",
    text: "Keep the existing route?", sent_at_ms: 1766656800000, mentions: [],
    recipient: { type: "none", value: {} },
  };
  const idle = () => {};
  export let selectedDecision;
  export let quickSends = 0;
  let modelsButtonVisible = true;
  let quickAvailability = "available";
  let quickBusy = false;
  const agents = createAgentsController({
    draftScope: "sibling-focus-fixture",
    request: async (operation) => {
      if (operation !== "list_team_agent_options") throw new Error("Unexpected request: " + operation);
      return { ok: false, kind: "server", status: 500, message: "Fixture has no model discovery" };
    },
    refresh: async () => true,
    render,
    canAct: () => true,
    isSessionActive: () => true,
  });

  export function render() {
    const { state } = agents;
    root.render(<>
      <button id="quick-opener" onClick={() => agents.openQuickMessage()}>Quick message</button>
      <NeedsYouTray open={state.needsYouOpen} onOpenChange={agents.setNeedsYouOpen}
        waiting={waiting} changes={[]} unreadable={[]} roles={[]} messages={[]}
        statusUnknown={false} disconnected={false} showChannelLink={false}
        onNavigate={(address) => { selectedDecision = address.proposal?.decision; }}
        onOpenAgent={idle} onFocusAgent={idle} onOpenRecovery={idle}
        onOpenWorkingCopyReview={idle} onOpenChannel={idle}
        onReplyPersonQuestion={idle} onDismissQuestion={idle} onRetry={idle} />
      <QuickMessagePopover open={state.quickMessageOpen} stage="project" roles={[role, alternateRole]}
        working={new Set()} words={state.channelDraft.words} recipient={state.channelDraft.recipient}
        reply={state.channelDraft.replyTo === undefined ? undefined : {
          message: replyMessage, onRead: idle, cancel: agents.cancelChannelReply,
        }}
        busy={quickBusy} actionAvailability={quickAvailability} error={null} onClose={agents.closeQuickMessage}
        onWords={agents.setChannelWords} onRecipient={agents.setChannelRecipient}
        onSend={() => quickSends++} onOpenChannel={agents.openChannel} />
      <ModalDialog id="fixture-models" title="Models" variant="sheet"
        open={state.modelsOpen} onClose={agents.closeModels}
        returnFocusTo={() => document.querySelector(
          '#highbay-agents[data-state="open"]:not([hidden], [inert]) [role="tab"][aria-selected="true"]',
        ) ?? document.getElementById("highbay-agents-toggle")}>
        <p>Model settings</p>
      </ModalDialog>
      {state.open ? null : <AgentsBox beacon="idle" onOpen={agents.openPanel} onNewMessages={agents.openNewMessages}
        row={{ title: "Architect", detail: "Proposal ready", tone: "you", announcement: "" }} />}
      <Dock open={state.open} expanded={false} hidden={false}
        terminal={state.terminal !== null} label="Agents" value={state.tab}
        onChange={agents.selectTab} onClose={() => agents.close()}
        headerExtra={modelsButtonVisible ? <button id="models-opener"
          onClick={(event) => agents.openModels(event.currentTarget)}>Models</button> : undefined}
        tabs={[{ id: "channel", label: "Project channel", content: <p>Project channel</p> },
          { id: "activity", label: "Activity", content: state.terminal !== null
          ? <section className="workspace-terminal">
            <TerminalPane key={state.terminal.handle} role={state.terminal.role} roleState={state.terminal} working={false}
              changes={[]} autoFocus={false} restartSeq={0} disabled={false}
              restarting={false} showPaneLabel labelledByTab={false}
              dockControls={{
                navigation: <>
                  <button id="highbay-terminal-back" onClick={agents.returnToAgents}>All agents</button>
                  <button id="fixture-switch-terminal"
                    onClick={(event) => agents.openTerminal(alternateRole, event.currentTarget)}>Switch terminal</button>
                </>,
                resize: null,
              }}
              onConsumeAutoFocus={idle} onCreateTicket={agents.createTerminalTicket}
              onFocusEscape={idle} />
          </section>
          : <ActivityDetails active={state.open} hidden={false} focusHandle={null}
            onFocusHandled={idle} cards={[{ subjectID: "project", role: {
              handle: role.handle, title: "Architect",
              onOpen: state.selectedAgentActivity === undefined ? (event) =>
                agents.openAgentActivity({ role, subject: { type: "project", value: {} } }, event.currentTarget) : undefined,
              onBack: state.selectedAgentActivity === undefined ? undefined : agents.showAllActivity,
              actions: [{ id: "terminal", label: "Open terminal", onClick: (event) =>
                agents.openTerminal(role, event.currentTarget) }],
            } }]} /> }]}
      />
    </>);
  }

  export { act };
  export function unmount() { root.unmount(); }
  export function hideModelsOpener() { modelsButtonVisible = false; render(); }
  export function collapseAgents() { agents.collapse(); }
  export function setQuickAvailability(availability, busy = false) {
    quickAvailability = availability;
    quickBusy = busy;
    render();
  }
  export function startQuickReply() {
    agents.replyToMessage(replyMessage, [role, alternateRole]);
    agents.setChannelRecipient({ to: "skeptic" });
    agents.close();
    agents.openQuickMessage();
  }
  export function channelDraft() {
    return agents.state.channelDraft;
  }
`;

// Bundle once, then isolate state and focus for each interaction order.
async function testAgentsFocus(t) {
  const { outputFiles } = buildSync({
    stdin: { contents: view, loader: "tsx", resolveDir: path.join(__dirname, "..") },
    bundle: true, format: "iife", globalName: "focusView", write: false,
    define: { "process.env.NODE_ENV": '"development"' },
  });
  const agents = "#highbay-agents-toggle";
  const tab = '#highbay-agents [role="tab"][aria-selected="true"]';
  const terminal = ".activity-panel-actions button";
  const cases = [
    { name: "open Activity", action: agents, destination: tab },
    // The fixture's transcript never confirms a landing, as when it fails.
    { name: "open New messages", action: "#highbay-news-toggle", destination: tab },
    { name: "collapse Agents", setup: [agents], action: "#highbay-dock-close", destination: agents },
    { name: "collapse after New messages", setup: ["#highbay-news-toggle"], action: "#highbay-dock-close",
      destination: "#highbay-news-toggle" },
    { name: "close Quick Message", setup: ["#quick-opener"],
      action: 'button[aria-label="Close quick message"]', destination: "#quick-opener" },
    { name: "return to all Activity", setup: [agents, ".activity-panel-role-title strong button"],
      action: "[data-activity-back]", destination: tab },
    { name: "close Models", setup: [agents, "#models-opener"], action: "#fixture-models-close",
      destination: "#models-opener" },
    { name: "open terminal recovery", deferredOpener: agents, action: terminal, destination: "#highbay-terminal-back" },
    { name: "return from a terminal", setup: [agents, terminal], action: "#highbay-terminal-back",
      destination: tab },
  ];
  for (const scenario of cases) {
    await t.test(scenario.name + " yields to the newer Needs you interaction", () =>
      withView(outputFiles[0].text, async ({ win, fixture, find }) => {
        const runFocus = await interleaveAgentsAction(win, fixture, find, scenario);
        await fixture.act(async () => activate(find("#highbay-needs-you-toggle")));
        const tray = find("#highbay-needs-you-tray");
        const decision = find("#highbay-needs-you-tray a[href*=decision]");
        assert.equal(win.document.activeElement.id, tray.id);
        await fixture.act(runFocus);
        assert.equal(win.document.activeElement.id, tray.id, "the older focus callback moved focus");
        assert.equal(decision.isConnected, true, "the question link disappeared");
        assert.equal(find("#highbay-needs-you-toggle").getAttribute("aria-expanded"), "true");
        await fixture.act(() => decision.click());
        assert.equal(fixture.selectedDecision, "notify");
      }));
    await t.test(scenario.name + " moves keyboard focus when uninterrupted", () =>
      withView(outputFiles[0].text, async ({ win, fixture, find }) => {
        const runFocus = await interleaveAgentsAction(win, fixture, find, scenario);
        await fixture.act(runFocus);
        const active = win.document.activeElement;
        assert.ok(active === find(scenario.destination),
          `focus should reach the destination of the action (focused ${active?.id || active?.getAttribute("role") || active?.tagName})`);
      }));
  }
  await t.test("Quick message edits through a temporary reconnect without sending", () =>
    withView(outputFiles[0].text, async ({ win, fixture, find }) => {
      await fixture.act(() => activate(find("#quick-opener")));
      const input = find('textarea[aria-label="Quick message"]');
      const form = find(".quick-message-form");
      const notifySelect = find('button[aria-label="Notify agent"]');
      const send = find('.quick-message-form button[type="submit"]');
      const chips = () => Array.from(win.document.querySelectorAll(".quick-message-chips button"));
      const cancelReply = () => Array.from(win.document.querySelectorAll(".channel-reply-draft button"))
        .find((button) => button.textContent.trim() === "Cancel reply");
      const setValue = Object.getOwnPropertyDescriptor(win.HTMLTextAreaElement.prototype, "value").set;
      const typeDraft = (words) => fixture.act(() => {
        setValue.call(input, words);
        input.dispatchEvent(new win.Event("input", { bubbles: true }));
      });
      const enter = async (options = {}) => {
        const key = new win.KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true, ...options });
        await fixture.act(() => { input.dispatchEvent(key); });
        return key.defaultPrevented;
      };

      // Empty draft during reconnect: suggestion chips stay usable while Notify agent and Send disable;
      // busy and hard unavailable still disable the chips.
      assert.ok(chips().length > 0, "empty quick message renders suggestion chips");
      await fixture.act(() => fixture.setQuickAvailability("reconnecting"));
      assert.deepEqual([chips().every((chip) => !chip.disabled), notifySelect.disabled, send.disabled],
        [true, true, true], "suggestion chips stay enabled during reconnect while send controls disable");
      await fixture.act(() => fixture.setQuickAvailability("reconnecting", true));
      assert.equal(chips().every((chip) => chip.disabled), true, "suggestion chips disable while sending");
      await fixture.act(() => fixture.setQuickAvailability("unavailable"));
      assert.equal(chips().every((chip) => chip.disabled), true, "suggestion chips disable when unavailable");
      await fixture.act(() => fixture.setQuickAvailability("reconnecting"));
      const chipFrame = new Promise((resolve) => win.requestAnimationFrame(() => resolve()));
      await fixture.act(async () => {
        chips()[0].click();
        await chipFrame;
      });
      assert.equal(input.value.trim() !== "" && win.document.activeElement === input && fixture.quickSends === 0, true,
        "clicking a suggestion chip during reconnect fills the local draft and focuses the editor with zero sends");

      // Reply cancellation during reconnect clears only replyTo while keeping the chosen recipient and draft words.
      await typeDraft("");
      await fixture.act(() => fixture.setQuickAvailability("available"));
      await fixture.act(() => fixture.startQuickReply());
      await typeDraft("Plan the handoff");
      assert.deepEqual([fixture.channelDraft().replyTo, fixture.channelDraft().recipient.to], [7, "skeptic"],
        "starting a reply binds replyTo and the sender recipient in the real channel draft");
      input.setSelectionRange(5, 8);
      await fixture.act(() => fixture.setQuickAvailability("reconnecting"));
      assert.equal(win.document.activeElement === input, true, "the same editor keeps focus");
      assert.deepEqual([input.disabled, input.readOnly, input.selectionStart, input.selectionEnd, notifySelect.disabled, send.disabled],
        [false, false, 5, 8, true, true], "the draft remains editable while Notify agent and Send are disabled");
      await typeDraft("Plan the next handoff");
      assert.equal(await enter(), true, "Enter cannot insert a newline during reconnect");
      assert.equal(await enter({ shiftKey: true }), false, "Shift+Enter can insert a newline");
      assert.equal(await enter({ isComposing: true }), false, "Enter can finish composing");
      await fixture.act(() => {
        form.dispatchEvent(new win.Event("submit", { bubbles: true, cancelable: true }));
      });
      assert.equal(fixture.quickSends, 0, "the keyboard and form cannot submit during reconnect");

      await fixture.act(() => fixture.setQuickAvailability("reconnecting", true));
      assert.deepEqual([input.disabled, input.readOnly, win.document.activeElement === input, cancelReply().disabled],
        [false, true, true, true], "an in-flight message keeps the editor read-only/focused and disables Cancel reply");
      await fixture.act(() => fixture.setQuickAvailability("unavailable"));
      assert.deepEqual([input.disabled, cancelReply().disabled], [true, true],
        "a hard-unavailable session disables both editing and Cancel reply");
      await fixture.act(() => fixture.setQuickAvailability("reconnecting"));
      assert.deepEqual([cancelReply().disabled, notifySelect.disabled, send.disabled], [false, true, true],
        "Cancel reply stays enabled during reconnect while Notify agent and Send stay disabled");
      await fixture.act(() => cancelReply().click());
      assert.equal(cancelReply(), undefined, "clicking Cancel reply removes the reply banner");
      assert.deepEqual(
        [fixture.channelDraft().replyTo, fixture.channelDraft().recipient.to, fixture.channelDraft().words, input.value, fixture.quickSends],
        [undefined, "skeptic", "Plan the next handoff", "Plan the next handoff", 0],
        "Cancel reply clears replyTo while keeping the chosen recipient and unsent draft with zero sends",
      );
      assert.equal(win.document.activeElement === input, true, "Cancel reply returns focus to the editor");

      await fixture.act(() => fixture.setQuickAvailability("available"));
      assert.equal(input.value, "Plan the next handoff", "returning contact keeps the draft");
      assert.equal(fixture.quickSends, 0, "returning contact does not send anything");
      assert.equal(await enter(), true, "Enter sends again once connected");
      assert.equal(fixture.quickSends, 1);
      await fixture.act(() => fixture.setQuickAvailability("unavailable"));
      assert.equal(input.disabled, true, "a hard-unavailable session still disables editing");
    }));
  await t.test("Escape closes a dialog before the Quick message behind it", () =>
    withView(outputFiles[0].text, async ({ win, fixture, find }) => {
      const escape = async (target) => {
        const key = new win.KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true });
        await fixture.act(async () => { target.dispatchEvent(key); });
        return key.defaultPrevented;
      };
      await fixture.act(async () => activate(find(agents)));
      const models = find("#models-opener");
      await fixture.act(async () => activate(find("#quick-opener")));
      await fixture.act(async () => activate(models));
      // The browser closes a dialog only when the page leaves Escape alone.
      assert.equal(await escape(find("#fixture-models[open]")), false, "Quick message kept Escape from the dialog over it");
      find(".quick-message-popover");
      await fixture.act(async () => find("#fixture-models-close").click());
      assert.equal(await escape(find('textarea[aria-label="Quick message"]')), true);
      assert.equal(win.document.querySelector(".quick-message-popover"), null, "Escape no longer closes Quick message");
    }));
  await t.test("switching terminal before recovery focus leaves the new terminal in control", () =>
    withView(outputFiles[0].text, async ({ win, fixture, find }) => {
      const runRecovery = await interleaveAgentsAction(win, fixture, find, { deferredOpener: agents, action: terminal });
      await fixture.act(async () => activate(find("#fixture-switch-terminal")));
      find('.workspace-terminal [data-role="skeptic"]');
      const switcher = find("#fixture-switch-terminal");
      switcher.focus();
      await fixture.act(runRecovery);
      assert.ok(win.document.activeElement === switcher, "older focus callbacks should leave the new terminal alone");
      await fixture.act(await interleaveAgentsAction(win, fixture, find, { action: "#highbay-terminal-back" }));
      assert.ok(win.document.activeElement === find(tab), "Back from the switched terminal should return to Activity");
    }));
  for (const [description, makeOpenerUnavailable, expected] of [
    ["its opener unmounts", "hideModelsOpener", tab],
    ["Agents collapses", "collapseAgents", agents],
  ]) {
    await t.test("close Models after " + description, () =>
      withView(outputFiles[0].text, async ({ win, fixture, find }) => {
        await fixture.act(async () => activate(find(agents)));
        await fixture.act(async () => activate(find("#models-opener")));
        await fixture.act(async () => fixture[makeOpenerUnavailable]());
        const runFocus = await interleaveAgentsAction(win, fixture, find, { action: "#fixture-models-close" });
        await fixture.act(runFocus);
        assert.ok(win.document.activeElement === find(expected), "Models should use its visible fallback");
      }));
  }
  for (const [description, redirect, expected] of [
    ["its mounted opener cannot receive focus", null, tab],
    ["the opener moves focus to a different control", "#quick-opener", "#quick-opener"],
  ]) {
    await t.test("close Models when " + description, () =>
      withView(outputFiles[0].text, async ({ win, fixture, find }) => {
        await fixture.act(async () => activate(find(agents)));
        const opener = find("#models-opener");
        await fixture.act(async () => activate(opener));
        // jsdom does not lay out the responsive dock. Reproduce the browser's
        // failed focus attempt, with and without a newer focus destination.
        opener.focus = () => {
          if (redirect !== null) find(redirect).focus();
        };
        const runFocus = await interleaveAgentsAction(win, fixture, find, { action: "#fixture-models-close" });
        await fixture.act(runFocus);
        assert.ok(win.document.activeElement === find(expected),
          "Models should restore Activity only when focus is still lost");
      }));
  }
  await t.test("close Models after a pointer click that left focus elsewhere", () =>
    withView(outputFiles[0].text, async ({ win, fixture, find }) => {
      await fixture.act(async () => activate(find(agents)));
      await fixture.act(async () => {
        find("#quick-opener").focus();
        find("#models-opener").click();
      });
      const runFocus = await interleaveAgentsAction(win, fixture, find, { action: "#fixture-models-close" });
      await fixture.act(runFocus);
      assert.equal(win.document.activeElement.id, "models-opener");
    }));
}

// Hold only the controller's frame while the real React and Radix effects run.
async function interleaveAgentsAction(win, fixture, find, { setup = [], deferredOpener, action }) {
  for (const selector of setup) {
    if (selector === ".activity-panel-actions button") {
      await fixture.act(await interleaveAgentsAction(win, fixture, find, { action: selector }));
    } else {
      await fixture.act(async () => activate(find(selector)));
    }
  }
  // Hold the opener's earlier transfer through the next render. Then run
  // both callbacks in the order the browser queued them for the frame.
  const runOpenerFocus = deferredOpener === undefined ? undefined
    : await interleaveAgentsAction(win, fixture, find, { action: deferredOpener });
  const control = find(action);
  const callbacks = [];
  await fixture.act(async () => {
    control.focus();
    const raf = win.requestAnimationFrame;
    win.requestAnimationFrame = (callback) => callbacks.push(callback);
    try {
      control.click();
    } finally {
      win.requestAnimationFrame = raf;
    }
  });
  assert.ok(callbacks.length <= 1, "the action should queue at most one focus transfer");
  if (action !== "#fixture-models-close") assert.equal(callbacks.length, 1);
  // jsdom does not blur a newly inert node as browsers do.
  if (control.closest("[inert]") !== null && control === win.document.activeElement) control.blur();
  return () => {
    runOpenerFocus?.();
    callbacks[0]?.(win.performance.now());
  };
}

// Give programmatic activation the focus a keyboard user would already have.
function activate(control) {
  control.focus();
  control.click();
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
