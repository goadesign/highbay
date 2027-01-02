// The Agents controller defers focus until its destination has rendered.
const assert = require("node:assert/strict");
const { MessageChannel } = require("node:worker_threads");
const path = require("node:path");
const { buildSync } = require("esbuild");
const { JSDOM } = require("jsdom");

// Use Team, Activity, and the terminal with one saved decision.
const view = `
  import React, { act } from "react";
  import { createRoot } from "react-dom/client";
  import { createAgentsController } from "./src/workspace-agents-controller";
  import { WorkspaceActivity } from "./src/workspace-activity";
  import { TeamBar, TeamPanel } from "./src/features/agents/team-panel";
  import { ModalDialog } from "./src/ui/dialog";
  import { TerminalPane } from "./src/ui/terminal";

  const root = createRoot(document.getElementById("highbay-workspace-view"));
  const waiting = [{
    key: "notify", title: "Notification design", detail: "When should the owner be notified?",
    action: () => <a href="?decision=notify" onClick={(event) => {
      event.preventDefault();
      selectedDecision = "notify";
      teamOpen = false;
      render();
    }}>Answer</a>,
  }];
  const role = {
    handle: "architect", role: "guide", availability: "running", state: "working",
    attention: "none", has_terminal: true, managed_terminal_ids: [], terminal_managed: false, assignment: "unread",
    agent_state: { type: "working", value: {} }, launch_action: { type: "none", value: {} },
  };
  const alternateRole = { ...role, handle: "skeptic", role: "skeptic" };
  const idle = () => {};
  export let selectedDecision;
  let activityViewKey = 0;
  let disconnected = false;
  let teamOpen = false;
  const teamButton = { current: null };
  const activity = [{
    subject: { type: "project", value: {} },
    work: [{ actor: { type: "agent", value: { handle: role.handle,
      state: { type: "current", value: { status: "working", steps: [] } } } } }],
  }];
  const workspace = { activity, waiting: [],
    team: { team: "fixture", channel: "#fixture", roles: [role, alternateRole], recent_messages: [] } };
  let holdVisiblePanel;

  const agents = createAgentsController({
    draftScope: "sibling-focus-fixture",
    request: async (operation) => {
      if (operation !== "list_team_agent_options" && operation !== "create_terminal_ticket") {
        throw new Error("Unexpected request: " + operation);
      }
      return { ok: false, kind: "server", status: 500, message: "Fixture does not connect to a server" };
    },
    refresh: async () => true,
    render,
    canAct: () => true,
    isSessionActive: () => true,
  });

  const focusVisiblePanel = agents.focusVisibleActivity;
  agents.focusVisibleActivity = (tab) => {
    if (holdVisiblePanel === undefined) focusVisiblePanel(tab);
    else holdVisiblePanel(tab);
  };

  export function render() {
    const { state } = agents;
    root.render(<>
      <button id="project-activity" onClick={(event) => agents.openActivity(event.currentTarget)}>Activity</button>
      <TeamBar draftScope="fixture" waiting={waiting} agents={[]} newMessages={false}
        teamButton={teamButton} stageHasPrimaryAction={false} teamOpen={teamOpen}
        paneOpen={teamOpen || state.open} onToggleTeam={() => { teamOpen = !teamOpen; render(); }}
        onOpenMessages={idle} />
      {teamOpen ? <TeamPanel waiting={waiting} agents={[]} returnTo="Work" returnFocusTo={teamButton}
        onClose={() => { teamOpen = false; render(); }} onOpenActivity={agents.openActivity} /> : null}
      <ModalDialog id="fixture-models" title="Models" variant="sheet"
        open={state.modelsOpen} onClose={agents.closeModels}
        returnFocusTo={() => document.querySelector(
          '#highbay-agents[data-state="open"]:not([hidden], [inert]) [role="tab"][aria-selected="true"]',
        ) ?? document.getElementById("project-activity")}>
        <p>Model settings</p>
      </ModalDialog>
      <WorkspaceActivity key={activityViewKey} workspace={workspace} observed={activity} stageAgents={[]}
        address={{ kind: "project" }} displayedChangeID={null} working={new Set([role.handle])}
        changes={[]} serviceTitles={new Map()} agents={agents} canOfferActivity={false}
        disabled={disconnected} disconnected={disconnected} onNavigate={idle}
        terminals={state.terminal === null ? null :
          <section className="workspace-terminal">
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
        }
      />
    </>);
  }

  export { act };
  export function unmount() { root.unmount(); }
  export function hideModelsOpener() { activityViewKey++; render(); }
  export function collapseAgents() { agents.collapse(); }
  export function disconnect() { disconnected = true; render(); }
  export function deferVisiblePanel() {
    let visible;
    holdVisiblePanel = (tab) => { visible = tab; };
    return () => {
      holdVisiblePanel = undefined;
      if (visible !== undefined) focusVisiblePanel(visible);
    };
  }

`;

// Bundle once, then isolate state and focus for each interaction order.
async function testAgentsFocus(t) {
  const { outputFiles } = buildSync({
    stdin: { contents: view, loader: "tsx", resolveDir: path.join(__dirname, "..") },
    bundle: true, format: "iife", globalName: "focusView", write: false,
    define: { "process.env.NODE_ENV": '"development"' },
  });
  const agents = "#project-activity";
  const tab = '#highbay-agents [role="tab"][aria-selected="true"]';
  const terminal = ".activity-panel-details:not([hidden]) .activity-panel-actions button:not([data-activity-compose])";
  const roleOpener = ".activity-panel-details:not([hidden]) .activity-panel-role-title strong button";
  const models = ".ui-dock-extra button";
  const cases = [
    { name: "open Activity", action: agents, destination: tab },
    { name: "collapse Activity", setup: [agents], action: "#highbay-dock-close", destination: agents },
    { name: "return to all Activity", setup: [agents, roleOpener],
      action: "[data-activity-back]", destination: roleOpener },
    { name: "close Models", setup: [agents, models], action: "#fixture-models-close", destination: models },
    { name: "view an attached terminal", setup: [agents], action: terminal, destination: "#highbay-terminal-back" },
    { name: "return from a terminal", setup: [agents, terminal], action: "#highbay-terminal-back", destination: terminal },
  ];
  for (const scenario of cases) {
    await t.test(scenario.name + " yields to the newer Team interaction", () =>
      withView(outputFiles[0].text, async ({ win, fixture, find }) => {
        const runFocus = await interleaveAgentsAction(win, fixture, find, scenario);
        await fixture.act(async () => activate(find("#highbay-team-toggle")));
        const tray = find("#highbay-workspace-team-panel");
        const decision = find("#highbay-workspace-team-panel a[href*=decision]");
        assert.ok(win.document.activeElement === tray.querySelector("h2"), "Team should take focus");
        await fixture.act(runFocus);
        assert.ok(win.document.activeElement === tray.querySelector("h2"), "the older focus callback moved focus");
        assert.equal(decision.isConnected, true, "the question link disappeared");
        assert.equal(find("#highbay-team-toggle").getAttribute("aria-expanded"), "true");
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
  await t.test("switching terminals before focus arrives leaves the new terminal in control", () =>
    withView(outputFiles[0].text, async ({ win, fixture, find }) => {
      const deliverEarlierFocus = await interleaveAgentsAction(win, fixture, find, { setup: [agents], action: terminal });
      await fixture.act(async () => activate(find("#fixture-switch-terminal")));
      find('.workspace-terminal [data-role="skeptic"]');
      const switcher = find("#fixture-switch-terminal");
      switcher.focus();
      await fixture.act(deliverEarlierFocus);
      assert.ok(win.document.activeElement === switcher, "older focus callbacks should leave the new terminal alone");
      await fixture.act(await interleaveAgentsAction(win, fixture, find, { action: "#highbay-terminal-back" }));
      assert.ok(win.document.activeElement === find(terminal), "Back from the switched terminal returns to the original opener");
    }));
  await t.test("return from a terminal whose opener is disabled", () =>
    withView(outputFiles[0].text, async ({ win, fixture, find }) => {
      await fixture.act(async () => activate(find(agents)));
      const opener = find(terminal);
      await fixture.act(async () => activate(opener));
      await fixture.act(fixture.disconnect);
      assert.equal(opener.disabled, true);
      const focus = await interleaveAgentsAction(win, fixture, find, { action: "#highbay-terminal-back" });
      await fixture.act(focus);
      assert.ok(find(terminal) === opener, "the disabled opener stayed mounted");
      assert.ok(win.document.activeElement === find(tab), "the Activity tab takes focus when the opener is disabled");
    }));
  for (const [description, makeOpenerUnavailable, expected] of [
    ["its opener unmounts", "hideModelsOpener", tab],
    ["Agents collapses", "collapseAgents", agents],
  ]) {
    await t.test("close Models after " + description, () =>
      withView(outputFiles[0].text, async ({ win, fixture, find }) => {
        await fixture.act(async () => activate(find(agents)));
        await fixture.act(async () => activate(find(models)));
        await fixture.act(async () => fixture[makeOpenerUnavailable]());
        const runFocus = await interleaveAgentsAction(win, fixture, find, { action: "#fixture-models-close" });
        await fixture.act(runFocus);
        assert.ok(win.document.activeElement === find(expected), "Models should use its visible fallback");
      }));
  }
  for (const [description, redirect, expected] of [
    ["its mounted opener cannot receive focus", null, tab],
    ["the opener moves focus to a different control", "#highbay-team-toggle", "#highbay-team-toggle"],
  ]) {
    await t.test("close Models when " + description, () =>
      withView(outputFiles[0].text, async ({ win, fixture, find }) => {
        await fixture.act(async () => activate(find(agents)));
        const opener = find(models);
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
        find("#highbay-team-toggle").focus();
        find(models).click();
      });
      const runFocus = await interleaveAgentsAction(win, fixture, find, { action: "#fixture-models-close" });
      await fixture.act(runFocus);
      assert.ok(win.document.activeElement === find(models), "Models should return focus to its opener");
    }));
}

// Delay the dock's notification and any legacy close frame until the caller
// has had a chance to use another control.
async function interleaveAgentsAction(win, fixture, find, { setup = [], action }) {
  for (const selector of setup) await fixture.act(async () => activate(find(selector)));
  const deliverVisiblePanel = fixture.deferVisiblePanel();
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
  // jsdom does not blur a newly inert node as browsers do.
  if (control.closest("[inert]") !== null && control === win.document.activeElement) control.blur();
  return () => {
    deliverVisiblePanel();
    for (const callback of callbacks) callback(win.performance.now());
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
