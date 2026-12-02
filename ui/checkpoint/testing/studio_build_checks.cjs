// studio_build_checks.cjs checks, in a real browser, what the Studio offers
// for an agreed change that nothing builds or whose build cannot go on by
// itself: the bar's single button and the notice above the views, and the
// request each hands the page. studio_frame_harness.cjs runs buildChecks
// after the stage checks; studio_frame_build_browser_test.go reads what it
// reports.
"use strict";

const { navigate, evaluate, setViewport } = require("./browser_harness.cjs");

// buildChecks mounts variations of the building fixture (7_building_slices)
// and of the verified one (8_verified_day2_diff) at a 1440x900 window and
// reports, for each, what the bar and the notice said and what the page was
// handed when the user pressed their buttons, with the requests the
// fixture's change calls for (expected):
//   - held: the change agreed and not in the build queue while another
//     change's build is open (no Build now), then with no build open;
//   - paused: first in a paused queue;
//   - failed: first in the queue, which could not start it (whether it
//     offers to retry while another build is open, and with none open);
//   - refresh: a plan drafted before an earlier build was stopped;
//   - incomplete and stopped: a build under way whose setup did not finish,
//     and whose Builder ended (whether it offered to start the agents);
//   - restart: restarting a build under way, whether the confirmation
//     closes once another build is open, and what a merged change offers,
//     with and without services;
//   - earlier: an open build of an earlier revision of the change, which
//     holds the queue: what the notice says, and building the adopted
//     revision in its place after confirming;
//   - verdict: the first line of the build card once the build passed,
//     approved and not merged (the fixture as it is), and not approved yet,
//     and while the build is under way;
//   - refused: what the bar says when the page refuses its request;
//   - scoped: that a change's notice request, restart question, bar request
//     and refusal stay with that change when another is shown, also while
//     both changes' bar requests are under way;
//   - errors: what failed on the page meanwhile.
async function buildChecks(tab, page, fixtureText) {
  const settle = () => evaluate(tab, "new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)))");
  const mount = async (subject) => {
    await evaluate(tab, "window.studioProto.mount(" + JSON.stringify(JSON.stringify(subject)) + ")");
    await settle();
  };
  const fresh = async (subject) => {
    await navigate(tab, page);
    await mount(subject);
  };
  // click presses the element if the page shows it; a missing one is
  // reported by what the page was handed, not by a failed script.
  const click = async (selector) => {
    await evaluate(tab, "(document.querySelector(" + JSON.stringify(selector) + ") || { click() {} }).click()");
    await settle();
  };
  const text = (selector) =>
    evaluate(tab, "(document.querySelector(" + JSON.stringify(selector) + ") || { textContent: '' }).textContent.trim()");
  const present = (selector) => evaluate(tab, "document.querySelector(" + JSON.stringify(selector) + ") !== null");
  const handed = () => evaluate(tab, "window.studioProto.actions.slice()");
  const fixture = (name) => JSON.parse(fixtureText(name));
  const facts = {
    held: {},
    paused: {},
    failed: {},
    refresh: {},
    incomplete: {},
    stopped: {},
    restart: {},
    earlier: {},
    verdict: {},
    refused: {},
    scoped: {},
    errors: [],
  };
  const collect = async () => facts.errors.push(...(await evaluate(tab, "window.studioProto.errors.slice()")));
  // bar reads the bar's status line and button.
  const bar = async () => ({ status: await text(".studio-status"), button: await text(".studio-primary") });
  await setViewport(tab, 1440, 900, false);

  // waiting is the building fixture before its build started: the change is
  // agreed and another change's build is open.
  const waiting = () => {
    const subject = fixture("7_building_slices");
    subject.build.build = { state: "not_started" };
    return subject;
  };
  const sample = waiting();
  const change = sample.change;
  const queueIds = sample.workspace.changes.build_queue.map((entry) => entry.change_id);
  const entry = { change_id: change.change_id, request_revision: change.request_revision };
  const start = { change_id: change.change_id, request_revision: change.request_revision };
  const context = { change_id: change.change_id, request_revision: change.request_revision };

  // Held out of the queue while another build is open: the bar queues it,
  // and nothing offers to build it now.
  await fresh(waiting());
  facts.held.bar = await bar();
  facts.held.notice = await text(".studio-build-start");
  facts.held.build_now_while_open = await present(".studio-build-now");
  await click(".studio-primary");
  facts.held.handed = await handed();
  facts.held.expected = ["queue:" + [...queueIds, change.change_id].join(",")];
  const idle = waiting();
  delete idle.workspace.changes.open_build;
  await fresh(idle);
  facts.held.build_now = await present(".studio-build-now");
  if (facts.held.build_now) {
    await click(".studio-build-now");
  }
  facts.held.build_now_handed = await handed();
  facts.held.build_now_expected = ["start-build:" + JSON.stringify(start)];
  await collect();

  // First in a paused queue: the bar resumes the queue.
  const paused = waiting();
  paused.workspace.changes.build_queue.unshift(entry);
  paused.workspace.changes.build_paused = true;
  await fresh(paused);
  facts.paused.bar = await bar();
  facts.paused.notice = await text(".studio-build-start");
  await click(".studio-primary");
  facts.paused.handed = await handed();
  facts.paused.expected = ["paused:false"];
  await collect();

  // First in a queue that could not start it: the notice says why and
  // offers to retry now or to ask the Architect.
  const error = "the base branch moved";
  const failedWhileOpen = waiting();
  failedWhileOpen.workspace.changes.build_queue.unshift({ ...entry, last_error: error });
  await fresh(failedWhileOpen);
  facts.failed.retry_while_open = await present(".studio-build-retry");
  const failed = structuredClone(failedWhileOpen);
  delete failed.workspace.changes.open_build;
  await fresh(failed);
  facts.failed.bar = await bar();
  facts.failed.notice = await text(".studio-build-start");
  await click(".studio-build-retry");
  await click(".studio-build-ask");
  facts.failed.handed = await handed();
  facts.failed.expected_start = "start-build:" + JSON.stringify(start);
  // The request to the Architect names the change by its short title.
  facts.failed.expected_ask_prefix = "architect:" + JSON.stringify(context) + ":The build could not start for “";
  facts.failed.expected_ask_suffix = "”: " + error + ". Please help resolve this.";
  await collect();

  // A plan drafted before an earlier build was stopped: the bar asks the
  // Architect to refresh it.
  const refresh = waiting();
  refresh.build.drafted_before_drop = true;
  await fresh(refresh);
  facts.refresh.bar = await bar();
  facts.refresh.notice = await text(".studio-build-start");
  await click(".studio-primary");
  facts.refresh.handed = await handed();
  facts.refresh.expected = [
    "architect:" +
      JSON.stringify(context) +
      ":Please refresh the design and revise this change so it can build after the stopped build.",
  ];
  await collect();

  // A build under way whose setup did not finish: retry it, replacing the
  // build on screen.
  const building = fixture("7_building_slices");
  const replaces = { change_id: change.change_id, started_at: building.build.build.started_at };
  const restartRequest = "start-build:" + JSON.stringify({ ...start, replaces });
  const incomplete = fixture("7_building_slices");
  incomplete.team.roles = incomplete.team.roles.filter((role) => role.role !== "builder");
  await fresh(incomplete);
  facts.incomplete.notice = await text(".studio-build-setup");
  facts.incomplete.start_workers = await present(".studio-start-workers");
  await click(".studio-retry-setup");
  facts.incomplete.handed = await handed();
  facts.incomplete.expected = [restartRequest];
  await collect();

  // A build under way whose Builder ended: start the agents again.
  const stopped = fixture("7_building_slices");
  stopped.team.roles.find((role) => role.role === "builder").state = "ended";
  await fresh(stopped);
  facts.stopped.notice = await text(".studio-build-setup");
  facts.stopped.offered = await present(".studio-start-workers");
  await click(".studio-start-workers");
  facts.stopped.handed = await handed();
  facts.stopped.expected = ["start-workers"];
  await collect();

  // Restarting a build under way asks first; the question belongs to that
  // build and closes once another build is the open one.
  await fresh(building);
  facts.restart.offered = await text(".studio-restart-ask");
  await click(".studio-restart-ask");
  facts.restart.asked = await present(".studio-restart-send");
  const rebuilt = fixture("7_building_slices");
  rebuilt.build.build.started_at = "2026-11-29T23:00:00Z";
  await mount(rebuilt);
  facts.restart.asked_after_another_build = await present(".studio-restart-send");
  // The question asked on the first build does not come back with it.
  await mount(building);
  facts.restart.asked_after_build_returned = await present(".studio-restart-send");
  await fresh(building);
  await click(".studio-restart-ask");
  await click(".studio-restart-send");
  facts.restart.handed = await handed();
  facts.restart.expected = [restartRequest];
  const merged = fixture("8_verified_day2_diff");
  merged.build.build.taking = { state: "merged" };
  await fresh(merged);
  facts.restart.merged_offered = await text(".studio-restart-ask");
  merged.studio.service_contracts = [];
  await fresh(merged);
  facts.restart.merged_offered_without_services = await text(".studio-restart-ask");
  await collect();

  // The user adopted a newer revision while the build of the earlier one
  // was open: the notice says that build holds the queue and can no longer
  // be merged, and builds the adopted revision in its place once confirmed.
  const earlier = fixture("8_verified_day2_diff");
  earlier.build.build.in_force = false;
  await fresh(earlier);
  facts.earlier.notice = await text('.studio-build-start[data-start="earlier"] .studio-build-summary');
  facts.earlier.offered = await text(".studio-build-adopted");
  await click(".studio-build-adopted");
  facts.earlier.asked = await present(".studio-build-adopted-send");
  await click(".studio-build-adopted-send");
  facts.earlier.handed = await handed();
  facts.earlier.expected = [
    "start-build:" +
      JSON.stringify({
        change_id: earlier.change.change_id,
        request_revision: earlier.change.request_revision,
        replaces: { change_id: earlier.change.change_id, started_at: earlier.build.build.started_at },
      }),
  ];
  await collect();

  // Once the build passed, the build card says what verifying it showed
  // and what is left to do; while it is under way, it says nothing of it.
  const approved = fixture("8_verified_day2_diff");
  await fresh(approved);
  facts.verdict.approved = await text(".studio-build-summary");
  facts.verdict.approved_by = approved.change.approval.approved_by;
  facts.verdict.into = approved.workspace.changes.target_branch;
  const unapproved = fixture("8_verified_day2_diff");
  delete unapproved.change.approval;
  await fresh(unapproved);
  facts.verdict.verified = await text(".studio-build-summary");
  // Checked with the project's stored verification tests, and with one
  // service.
  const evaluator = structuredClone(unapproved);
  evaluator.build.build.taking.tests = { source: "evaluator" };
  await fresh(evaluator);
  facts.verdict.evaluator = await text(".studio-build-summary");
  const single = structuredClone(unapproved);
  single.studio.service_contracts = single.studio.service_contracts.slice(0, 1);
  await fresh(single);
  facts.verdict.single = await text(".studio-build-summary");
  await fresh(fixture("7_building_slices"));
  facts.verdict.building = await text(".studio-build-summary");
  await collect();

  // The page refuses the bar's request: the bar says why and takes presses
  // again.
  await fresh(waiting());
  await evaluate(tab, "window.studioProto.hold = true");
  await click(".studio-primary");
  facts.refused.busy_while_sent = await evaluate(tab, "document.querySelector('.studio-primary').getAttribute('aria-busy')");
  await evaluate(tab, "window.studioProto.settle('the build queue is locked')");
  await settle();
  facts.refused.said = await text(".studio-bar-refused");
  facts.refused.busy_after = await evaluate(tab, "document.querySelector('.studio-primary').getAttribute('aria-busy')");
  await collect();

  // What one change's bar and notices are doing stays with that change.
  // other is the same moment of another change, as the page mounts it when
  // the user opens that change.
  const other = (subject) => {
    const copy = structuredClone(subject);
    copy.change.change_id = "chg-other";
    copy.studio.change_id = "chg-other";
    if (copy.build !== null) {
      copy.build.change_id = "chg-other";
    }
    return copy;
  };
  const settleHeld = () =>
    evaluate(tab, "(() => { try { window.studioProto.settle(); } catch { /* nothing held */ } })()");
  // A notice's request under way on one change does not hold the other's.
  await fresh(incomplete);
  await evaluate(tab, "window.studioProto.hold = true");
  await click(".studio-retry-setup");
  await mount(other(incomplete));
  facts.scoped.notice_held_on_other = await evaluate(
    tab,
    "(document.querySelector('.studio-retry-setup') || { disabled: true }).disabled"
  );
  await settleHeld();
  // A restart asked on one change is not asked again after a visit to
  // another.
  await fresh(building);
  await click(".studio-restart-ask");
  await mount(other(building));
  await mount(building);
  facts.scoped.restart_asked_after_return = await present(".studio-restart-send");
  // The bar's request under way on one change does not hold the other's
  // button, and its refusal is gone once another change was shown.
  const held = waiting();
  await fresh(held);
  await evaluate(tab, "window.studioProto.hold = true");
  await click(".studio-primary");
  await mount(other(held));
  facts.scoped.bar_busy_on_other = await evaluate(tab, "document.querySelector('.studio-primary').getAttribute('aria-busy')");
  await mount(held);
  await evaluate(tab, "window.studioProto.settle('the build queue is locked')");
  await settle();
  facts.scoped.refused_shown = await present(".studio-bar-refused");
  await mount(other(held));
  await mount(held);
  facts.scoped.refused_after_return = await present(".studio-bar-refused");
  // With both changes' requests under way, each change's bar stays busy
  // with its own, and a refusal arriving for the change not shown does not
  // replace the refusal said on the one shown.
  await fresh(other(held));
  await evaluate(tab, "window.studioProto.hold = true");
  await click(".studio-primary");
  await mount(held);
  await click(".studio-primary");
  await mount(other(held));
  facts.scoped.bar_busy_on_return = await evaluate(tab, "document.querySelector('.studio-primary').getAttribute('aria-busy')");
  await evaluate(tab, "window.studioProto.settle('the build queue is locked')");
  await settle();
  await evaluate(tab, "window.studioProto.settle('the other change moved on')");
  await settle();
  facts.scoped.refusal_kept = await text(".studio-bar-refused");
  await collect();
  return facts;
}

module.exports = { buildChecks };
