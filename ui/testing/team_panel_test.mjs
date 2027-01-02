// Exercise Team’s selection, page actions, and focus with saved workspace rows.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import test from "node:test";
import { fileURLToPath } from "node:url";
import vm from "node:vm";

import { buildSync } from "esbuild";
import { JSDOM } from "jsdom";
import React, { act, createElement, useRef, useState } from "react";

const source = buildSync({
  stdin: {
    contents: `
      export { WorkspaceTeam } from "./src/workspace-team";
      export { TeamBar, TeamPanel } from "./src/features/agents/team-panel";
      export { orderTeamRequests, selectTeamAgents } from "./src/features/agents/team-selection";
      export { Button } from "./src/ui/primitives";
      export { DetailPane } from "./src/ui/detail-pane";
    `,
    resolveDir: fileURLToPath(new URL("../", import.meta.url)),
  },
  bundle: true,
  external: ["@goadesign/model-viewer"],
  format: "cjs",
  packages: "external",
  platform: "node",
  write: false,
}).outputFiles[0].text;
const requireUI = createRequire(import.meta.url);
const teamModule = { exports: {} };
vm.runInThisContext(`(function (module, exports, require) { ${source}\n})`)(
  teamModule, teamModule.exports, (id) => id === "@goadesign/model-viewer" ? {} : requireUI(id),
);
const { Button, DetailPane, TeamBar, TeamPanel, WorkspaceTeam, orderTeamRequests, selectTeamAgents } = teamModule.exports;

const tester = {
  key: "tester-prompt",
  title: "Tester · Acceptance tests",
  detail: "Run a shell command",
  waitingSince: "2:14 PM",
  status: { text: "Needs permission", variant: "warning" },
  action: (variant) => createElement(Button, { variant }, "Respond"),
};
const billing = {
  key: "billing-question",
  title: "Builder · Billing",
  detail: "Where should the remaining credit go?",
  action: (variant) => createElement(Button, { variant }, "Respond"),
};
const design = {
  key: "refund-design",
  title: "Design · Question",
  detail: "Should gift card refunds expire?",
  shownOn: "design_question",
  action: (variant) => createElement(Button, { variant }, "Answer"),
};
const checkout = {
  key: "checkout",
  title: "Builder · Checkout",
  agentState: "status_unavailable",
  detail: "Writing refund handler · 2 min ago",
  menu: createElement(Button, { "aria-label": "More actions for Builder · Checkout" }, "···"),
};

test("requests elsewhere come first, with server order within each group", () => {
  const current = { key: "working-copy", shownOn: "current_page" };
  const waiting = Object.freeze([design, billing, current, tester]);
  assert.deepEqual(orderTeamRequests(waiting).map(({ key }) => key), [
    billing.key, tester.key, design.key, current.key,
  ]);
  assert.deepEqual(waiting.map(({ key }) => key), [design.key, billing.key, current.key, tester.key]);
});

test("only starting and working agents count, with last reports available at rest", () => {
  const paused = { key: "paused", agentState: "paused" };
  const queued = { key: "queued", agentState: "queued" };
  const starting = { key: "starting", agentState: "starting" };
  const working = { key: "working", agentState: "working" };
  const idle = { key: "idle", agentState: "idle" };
  const pending = { key: "prompt", agentState: "needs_terminal_input" };
  const recovery = { key: "recovery", agentState: "recovery" };
  const selected = selectTeamAgents([paused, working, starting, idle, checkout, pending, queued, recovery]);
  assert.deepEqual(selected.active, [paused, working, starting, checkout, queued]);
  assert.equal(selected.workingCount, 2);
  assert.equal(selected.resting, starting);
  assert.deepEqual(selectTeamAgents([queued, checkout, paused, idle]), {
    active: [queued, checkout, paused], workingCount: 0, resting: checkout,
  });
  assert.equal(selectTeamAgents([working, checkout]).resting, undefined);
  assert.equal(selectTeamAgents([paused, queued]).resting, paused);
  assert.deepEqual(selectTeamAgents([idle]), { active: [], workingCount: 0, resting: undefined });
});

test("the bar keeps the selected request through a reorder and a reload", (t) => {
  const workspace = mountWorkspace(t);
  const waiting = [design, tester, billing];
  workspace.render({ waiting, stageHasPrimaryAction: true });
  assert.match(workspace.bar.textContent, /1 of 3.*Tester · Acceptance tests/);
  assert.equal(workspace.button("Respond").dataset.variant, "secondary");

  workspace.press("Next request");
  assert.match(workspace.bar.textContent, /2 of 3.*Builder · Billing/);
  workspace.render({ waiting: [billing, tester, design], stageHasPrimaryAction: true });
  assert.match(workspace.bar.textContent, /1 of 3.*Builder · Billing/);

  workspace.remount({ waiting });
  assert.match(workspace.bar.textContent, /2 of 3.*Builder · Billing/);
  assert.equal(workspace.button("Respond").dataset.variant, "primary");
  workspace.render({ waiting, draftScope: "other-project" });
  assert.match(workspace.bar.textContent, /1 of 3.*Tester · Acceptance tests/);
});

test("the bar preserves the count for visible Design questions and shows the last report when quiet", (t) => {
  const workspace = mountWorkspace(t);
  workspace.render({ waiting: [design] });
  assert.match(workspace.bar.textContent, /No agent is waiting.*1 Design question on this page.*Needs you 1/);
  assert.equal(workspace.bar.querySelectorAll("button").length, 1);
  Object.defineProperty(workspace.bar, "offsetHeight", { value: 141 });
  workspace.render({ agents: [checkout] });
  assert.match(workspace.bar.textContent, /Builder · Checkout.*Writing refund handler · 2 min ago/);
  assert.equal(workspace.document.body.style.getPropertyValue("--workspace-team-clearance"), "141px");
  assert.equal(workspace.button("Team").getAttribute("aria-expanded"), "false");
  workspace.render({});
  assert.equal(workspace.bar, null);
  assert.equal(workspace.document.body.style.getPropertyValue("--workspace-team-clearance"), "");
  let opened = 0;
  workspace.render({ newMessages: true, onOpenMessages: () => { opened++; } });
  assert.ok(workspace.button("New messages").querySelector('[data-unread][aria-hidden="true"]'));
  workspace.press("New messages");
  assert.equal(opened, 1);
});

test("Team keeps rows and focus during a refresh and returns to the opener from All activity", (t) => {
  const workspace = mountWorkspace(t);
  const architect = { key: "architect", title: "Architect", agentState: "working" };
  const fulfillment = { key: "fulfillment", title: "Builder · Fulfillment", agentState: "starting" };
  workspace.render({ waiting: [design, tester, billing], agents: [architect, checkout] });
  workspace.press("Needs you 3 · 1 working");
  assert.equal(workspace.document.activeElement.textContent, "Team");
  const waitingRows = () => workspace.document.querySelectorAll('[data-tone="waiting"] li');
  const activeRows = () => workspace.document.querySelectorAll('[data-tone="active"] li');
  assert.match(waitingRows()[0].textContent, /Tester.*waiting since 2:14 PM/);
  assert.match(waitingRows()[2].textContent, /Shown on Design/);
  assert.equal(waitingRows()[2].querySelector("button"), null);
  const billingAction = waitingRows()[1].querySelector("button");
  billingAction.focus();

  const work = { key: "startup", title: "Build · Service startup", action: (variant) => createElement(Button, { variant }, "Review") };
  workspace.render({ waiting: [work, billing, design, tester], agents: [fulfillment, checkout, architect] });
  assert.deepEqual([...waitingRows()].map(rowTitle), [tester.title, billing.title, design.title, work.title]);
  assert.deepEqual([...activeRows()].map(rowTitle), [architect.title, checkout.title, fulfillment.title]);
  assert.equal(workspace.document.activeElement, billingAction);
  assert.equal(waitingRows()[0].querySelector("button").dataset.variant, "primary");
  assert.equal(activeRows()[0].querySelector("button"), null);
  assert.equal(workspace.button("More actions for Builder · Checkout").parentElement.closest("li"), activeRows()[1]);

  workspace.press("All activity");
  assert.equal(workspace.document.querySelector("#highbay-workspace-team-panel"), null);
  assert.equal(workspace.document.activeElement.textContent, "Activity");
  workspace.press("Close Activity");
  assert.equal(workspace.document.activeElement, workspace.button("Needs you 4 · 2 working"));
});

test("closing Team returns to the stage when the last request took the bar away", (t) => {
  const workspace = mountWorkspace(t);
  workspace.render({ waiting: [tester] });
  workspace.press("Needs you 1");
  workspace.render({});
  assert.equal(workspace.button("Team").getAttribute("aria-expanded"), "true");
  workspace.press("Close Team");
  assert.equal(workspace.bar, null);
  assert.equal(workspace.document.activeElement.textContent, "Design");
});

test("Team uses the server’s startup entry once and opens it in Build Verify", (t) => {
  const { document, render } = mountWorkspace(t, WorkspaceTeam);
  const opened = [];
  const target = {
    target_progress: {
      target: { id: "build-1", agreements: [] },
      phase: "verification_blocked", paused: false,
    },
  };
  const setup = {
    address: { kind: "project" }, serviceTitles: new Map(), changes: [], draftScope: "orders",
    returnTo: "Work", onNavigate: (address) => opened.push(address),
    surfaces: { teamOpen: () => false, closeTeam() {}, agents: { state: { open: false } }, response: { current() {} } },
  };
  const workspace = {
    team: { roles: [] }, activity: [], unreadable: [], open_build: target,
    waiting: [{ request: { type: "service_startup", value: { target_id: "build-1", action: "retry" } } }],
  };
  render({ ...setup, workspace });
  assert.equal(document.querySelector("#highbay-team-toggle").textContent.trim(), "Needs you 1");
  const retry = document.querySelector('footer a');
  assert.equal(retry.getAttribute("href"), "/views?view=build&focus=service-startup");
  assert.equal(retry.textContent.trim(), "Retry");
  act(() => retry.click());
  assert.deepEqual(opened, [{ kind: "build", focus: "service-startup" }]);
  // Build still has the same failure after pause, but the server withdraws the action.
  render({ ...setup, workspace: { ...workspace, waiting: [], open_build: {
    target_progress: { ...target.target_progress, paused: true },
  } } });
  assert.equal(document.querySelector('footer'), null);
});

test("Team’s stopped-agent action follows the server’s launch permission", (t) => {
  const { document, render, press } = mountWorkspace(t, WorkspaceTeam);
  const handled = [];
  const role = {
    handle: "builder-loans", role: "builder", service_key: "loans", availability: "stopped",
    agent_state: { type: "recovery", value: { reason: "stopped_while_owed" } },
  };
  const workspace = {
    activity: [], unreadable: [],
    waiting: [{
      request: { type: "agent", value: {
        handle: role.handle, role: role.role, service_key: role.service_key,
        kind: "error", summary: "The agent stopped before reporting its checks.",
      } },
    }],
  };
  const setup = {
    address: { kind: "project" }, changes: [], serviceTitles: new Map([["loans", "Loans"]]),
    draftScope: "orders", returnTo: "Work", onNavigate() {},
    surfaces: {
      teamOpen: () => false, response: { current() {} },
      agents: {
        state: { open: false, pendingModelAction: null }, unconfirmedLaunch() {},
        startModelRole: (role, service) => handled.push(["start", role, service]),
        restartTerminal: (agent) => handled.push(["restart", agent.handle]),
      },
    },
  };
  const renderLaunch = (launch_action) => render({
    ...setup, workspace: { ...workspace, team: { roles: [{ ...role, launch_action }] } },
  });
  renderLaunch({ type: "blocked", value: { reason: "attached_session" } });
  assert.match(document.querySelector("footer").textContent, /Builder · Loans.*Stopped before finishing.*Restart it in your own terminal/);
  assert.equal(document.querySelector(".workspace-team-bar-message button"), null);
  renderLaunch({ type: "start", value: {} });
  press("Start Builder");
  renderLaunch({ type: "restart", value: {} });
  press("Restart Builder");
  assert.deepEqual(handled, [["start", "builder", "loans"], ["restart", "builder-loans"]]);
});

test("an open Build reader leaves the Team count visible and quiet", (t) => {
  const { document, render } = mountWorkspace(t, ({ reader }) => createElement(React.Fragment, null,
    createElement(WorkspaceTeam, {
      workspace: {
        team: { roles: [] }, activity: [], unreadable: [],
        waiting: [{ request: { type: "service_startup", value: { target_id: "build-1", action: "review" } } }],
      },
      address: { kind: "build", focus: "service-startup" },
      changes: [], serviceTitles: new Map(), draftScope: "orders", returnTo: "Build",
      surfaces: { teamOpen: () => false, agents: { state: { open: false } }, response: { current() {} } },
    }),
    reader && createElement(DetailPane, { title: "Service startup details", place: "rail", returnTo: "Verify", onClose() {} }),
  ));
  render({ reader: false });
  assert.match(document.querySelector(".workspace-team-bar-notice").textContent, /Review service startup/);
  render({ reader: true });
  assert.equal(document.querySelector(".workspace-team-bar-notice").textContent, "");
  assert.equal(document.querySelector("#highbay-team-toggle").textContent.trim(), "Needs you 1");
  render({ reader: false });
  assert.match(document.querySelector(".workspace-team-bar-notice").textContent, /Review service startup/);
});

test("Team dates the current step and shows Working before the first report", (t) => {
  const { document, render } = mountWorkspace(t, WorkspaceTeam);
  const today = new Date();
  today.setHours(14, 14, 0, 0);
  const yesterday = new Date(today);
  yesterday.setDate(yesterday.getDate() - 1);
  const hour = new Intl.DateTimeFormat(undefined, { timeStyle: "short" }).format(today);
  const earlier = new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "short" }).format(yesterday);
  const worker = {
    role: "builder", availability: "running", agent_state: { type: "working", value: {} },
    activity: "Implementing the change", state_since: yesterday.toISOString(),
  };
  const step = "Checking how the catalog displays whether a book can be reserved";
  const roles = [
    { ...worker, handle: "catalog", service_key: "catalog", progress: {
      headline: "Working on the catalog", updated_at: today.toISOString(),
      steps: [{ title: step, status: "in_progress" }],
    } },
    { ...worker, handle: "notices", service_key: "notices" },
    { ...worker, handle: "loans", service_key: "loans", agent_state: {
      type: "needs_terminal_input", value: { reason: "unspecified", since: yesterday.toISOString(), terminal: "managed" },
    } },
  ];
  render({
    workspace: {
      team: { roles }, activity: [], unreadable: [],
      waiting: [{ request: { type: "agent", value: {
        handle: "loans", role: "builder", service_key: "loans", kind: "input", summary: "Needs your input",
      } } }],
    },
    address: { kind: "project" }, changes: [], serviceTitles: new Map(),
    draftScope: "test", returnTo: "Build",
    surfaces: { teamOpen: () => true, response: { current() {} }, agents: { state: { open: false } } },
  });
  const details = (section) => [...document.querySelectorAll(`[data-tone="${section}"] .workspace-team-entry-detail`)]
    .map((detail) => detail.textContent);
  assert.deepEqual(details("active"), [`${step} · reported ${hour}`, "Working"]);
  assert.deepEqual([...document.querySelectorAll('[data-tone="active"] li')].map(rowTitle), ["Builder · Catalog", "Builder · Notices"]);
  assert.deepEqual(details("waiting"), [`Waiting since ${earlier}`]);
  assert.equal(document.querySelector('[data-tone="waiting"]').textContent.match(/Needs your input/g).length, 1);
});

function rowTitle(row) {
  return row.querySelector(".workspace-team-entry-title").textContent;
}

// Workspace mounts the real pieces without the app controller or a server.
function Workspace({ waiting = [], agents = [], draftScope = "refunds", newMessages = false,
  stageHasPrimaryAction = false, onOpenMessages = () => {} }) {
  const [teamOpen, setTeamOpen] = useState(false);
  const [activityOpen, setActivityOpen] = useState(false);
  const opener = useRef(null);
  const stage = useRef(null);
  return createElement("div", { id: "highbay-workspace-view" },
    createElement("main", null, createElement("h1", { ref: stage, tabIndex: -1 }, "Design")),
    teamOpen && createElement(TeamPanel, {
      waiting, agents, returnTo: "Design", returnFocusTo: opener, fallbackFocusTo: stage,
      onClose: () => setTeamOpen(false),
      onOpenActivity: () => { setTeamOpen(false); setActivityOpen(true); },
    }),
    activityOpen && createElement(DetailPane, {
      title: "Activity", place: "side", returnTo: "Design", returnFocusTo: opener,
      onClose: () => setActivityOpen(false),
    }),
    createElement(TeamBar, {
      waiting, agents, draftScope, newMessages, stageHasPrimaryAction, teamOpen,
      paneOpen: teamOpen || activityOpen, teamButton: opener, onOpenMessages,
      onToggleTeam: () => setTeamOpen((open) => !open),
    }),
  );
}

function mountWorkspace(t, Component = Workspace) {
  const page = new JSDOM("<!doctype html><div id='root'></div>", {
    url: "https://highbay.example.test", pretendToBeVisual: true,
  });
  const { document, HTMLElement } = page.window;
  const globals = { window: page.window, document, HTMLElement, IS_REACT_ACT_ENVIRONMENT: true };
  const previous = Object.keys(globals).map((name) => [name, Object.getOwnPropertyDescriptor(globalThis, name)]);
  Object.assign(globalThis, globals);
  const { createRoot } = requireUI("react-dom/client");
  const container = document.getElementById("root");
  let root = createRoot(container);
  t.after(() => {
    act(() => root.unmount());
    page.window.close();
    for (const [name, descriptor] of previous) {
      if (descriptor === undefined) delete globalThis[name];
      else Object.defineProperty(globalThis, name, descriptor);
    }
  });
  const render = (props) => act(() => root.render(createElement(Component, props)));
  const button = (label) => {
    const found = [...container.querySelectorAll("button")].find((item) =>
      (item.getAttribute("aria-label") ?? item.textContent.trim()) === label);
    assert.ok(found, `Expected button "${label}"`);
    return found;
  };
  return {
    document, render, button,
    get bar() { return container.querySelector("footer"); },
    press(label) {
      const control = button(label);
      control.focus();
      act(() => control.click());
    },
    remount(props) {
      act(() => root.unmount());
      root = createRoot(container);
      render(props);
    },
  };
}
