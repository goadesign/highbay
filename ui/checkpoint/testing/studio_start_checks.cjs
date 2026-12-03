// studio_start_checks.cjs checks, in a real browser, how the Studio starts
// work: the first goal of a project on the welcome stage, a new change
// asked for in the Workstreams drawer, an agreed change queued from that
// drawer, and the open build once it passed. studio_frame_harness.cjs runs
// startChecks after the card checks; studio_frame_start_browser_test.go
// reads what it reports.
"use strict";

const { navigate, evaluate, setViewport } = require("./browser_harness.cjs");

// startChecks mounts the welcome fixture (1_empty_welcome), the building
// fixture (7_building_slices) and the verified one (8_verified_day2_diff)
// at a 1440x900 window, and reports:
//   - welcome: what the stage said while the first goal was sent (and
//     whether the goal could be edited meanwhile), why it
//     was refused and whether the goal was kept, whether the field was
//     cleared once the goal was taken, and what the page was handed; and,
//     with the first draft's check failed, the progress line and whether
//     the check's details are offered;
//   - new_change: whether the request being written survives closing the
//     drawer, what the form said while it was sent (also after closing and
//     opening the drawer, whether the request could be edited, and how many
//     were sent after a second press) and refused, whether the form closed
//     once it was taken, whether Cancel discards the request and its
//     refusal, whether a request taken after the drawer was closed and
//     opened again closes the form, and what the page was handed;
//   - queue: the drawer's Queue build on an agreed change, and what the
//     page was handed;
//   - passed: the drawer's groups once the open build passed;
//   - errors: what failed on the page meanwhile.
async function startChecks(tab, page, fixtureText) {
  const settle = () => evaluate(tab, "new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)))");
  const fresh = async (subject) => {
    await navigate(tab, page);
    await evaluate(tab, "window.studioProto.mount(" + JSON.stringify(JSON.stringify(subject)) + ")");
    await settle();
  };
  const click = async (selector) => {
    await evaluate(tab, "(document.querySelector(" + JSON.stringify(selector) + ") || { click() {} }).click()");
    await settle();
  };
  const text = (selector) =>
    evaluate(tab, "(document.querySelector(" + JSON.stringify(selector) + ") || { textContent: '' }).textContent.trim()");
  const value = (selector) =>
    evaluate(tab, "(document.querySelector(" + JSON.stringify(selector) + ") || { value: null }).value");
  const type = async (selector, words) => {
    await evaluate(
      tab,
      "(() => { const field = document.querySelector(" +
        JSON.stringify(selector) +
        "); Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value').set.call(field, " +
        JSON.stringify(words) +
        "); field.dispatchEvent(new Event('input', { bubbles: true })); })()"
    );
    await settle();
  };
  const submit = (selector) => click(selector);
  const handed = () => evaluate(tab, "window.studioProto.actions.slice()");
  const hold = () => evaluate(tab, "window.studioProto.hold = true");
  // reply answers the oldest request the page holds; with none held (the
  // page sent nothing), what the page was handed says so.
  const reply = async (refusal) => {
    await evaluate(
      tab,
      "(() => { try { window.studioProto.settle(" +
        (refusal === undefined ? "" : JSON.stringify(refusal)) +
        "); } catch { /* nothing was sent */ } })()"
    );
    await settle();
  };
  const escape = async (selector) => {
    await evaluate(
      tab,
      "document.querySelector(" + JSON.stringify(selector) + ").dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }))"
    );
    await settle();
  };
  const fixture = (name) => JSON.parse(fixtureText(name));
  const facts = { welcome: {}, new_change: {}, queue: {}, passed: {}, errors: [] };
  const collect = async () => facts.errors.push(...(await evaluate(tab, "window.studioProto.errors.slice()")));
  await setViewport(tab, 1440, 900, false);

  // The first goal: refused once, then taken.
  const goal = "Open an incident for each paging alert";
  await fresh(fixture("1_empty_welcome"));
  await hold();
  await type(".studio-welcome-goal", goal);
  await submit(".studio-welcome button[type=submit]");
  facts.welcome.while_sent = await text(".studio-welcome-sending");
  facts.welcome.readonly_while_sent = await evaluate(tab, "document.querySelector('.studio-welcome-goal').readOnly");
  await reply("the Architect is not running");
  facts.welcome.refused = await text(".studio-welcome [role=alert]");
  facts.welcome.kept = await value(".studio-welcome-goal");
  await submit(".studio-welcome button[type=submit]");
  await reply();
  facts.welcome.after_taken = await value(".studio-welcome-goal");
  facts.welcome.handed = await handed();
  facts.welcome.expected = ["start:" + goal, "start:" + goal];
  // The first draft's check failed.
  const failing = fixture("1_empty_welcome");
  failing.workspace = fixture("7_building_slices").workspace;
  failing.workspace.changes = { ...failing.workspace.changes, changes: [], build_queue: [], draft_state: "story_failed" };
  delete failing.workspace.changes.open_build;
  failing.workspace.openBuild = null;
  failing.workspace.storyRefresh = {
    state: "failed",
    message: "The flow alert_to_rollback names an unknown step.",
    diagnostic: "design/stories/incidents.go:12: unknown step rollback",
    draft_folder: ".highbay-draft",
    stories: [],
    diagnostics: [],
  };
  await fresh(failing);
  facts.welcome.progress = await text(".studio-welcome-progress p");
  facts.welcome.details_offered = await evaluate(tab, "document.querySelector('.studio-welcome-diagnostic') !== null");
  await collect();

  // A new change, written in the drawer.
  const request = "Page the secondary on-call when nobody acknowledges";
  await fresh(fixture("7_building_slices"));
  await click(".studio-workstreams");
  await click(".studio-new-change");
  await type(".studio-new-change-text", request);
  await escape(".studio-workstreams-drawer");
  await click(".studio-workstreams");
  facts.new_change.kept_across_close = await value(".studio-new-change-text");
  await hold();
  await submit(".studio-new-change-send");
  facts.new_change.while_sent = await text(".studio-new-change-sending");
  // Closing and opening the drawer while the request is sent keeps saying
  // so, keeps the request as it was sent, and sends it no second time.
  await escape(".studio-workstreams-drawer");
  await click(".studio-workstreams");
  facts.new_change.sending_after_reopen = await text(".studio-new-change-sending");
  facts.new_change.readonly_while_sent = await evaluate(tab, "document.querySelector('.studio-new-change-text').readOnly");
  await submit(".studio-new-change-send");
  facts.new_change.sent_while_sending = await evaluate(
    tab,
    "window.studioProto.actions.filter((action) => action.startsWith('new-change:')).length"
  );
  await reply("the Architect is busy");
  facts.new_change.refused = await text(".studio-new-change-form [role=alert]");
  facts.new_change.kept = await value(".studio-new-change-text");
  await submit(".studio-new-change-send");
  await reply();
  facts.new_change.form_after_taken = await evaluate(tab, "document.querySelector('.studio-new-change-form') !== null");
  facts.new_change.handed = await handed();
  facts.new_change.expected = ["new-change:" + request, "new-change:" + request];
  // Cancel discards the request, and the refusal said about it.
  await click(".studio-new-change");
  await type(".studio-new-change-text", "something else");
  await hold();
  await submit(".studio-new-change-send");
  await reply("the Architect is busy");
  await click(".studio-new-change-form .highbay-btn-ghost");
  await click(".studio-new-change");
  facts.new_change.after_cancel = await value(".studio-new-change-text");
  facts.new_change.refusal_after_cancel = await text(".studio-new-change-form [role=alert]");
  // A request taken after the drawer was closed and opened again closes
  // the form.
  await type(".studio-new-change-text", "Escalate after ten minutes");
  await submit(".studio-new-change-send");
  await escape(".studio-workstreams-drawer");
  await click(".studio-workstreams");
  await reply();
  facts.new_change.form_after_reopened_taken = await evaluate(tab, "document.querySelector('.studio-new-change-form') !== null");
  await collect();

  // An agreed change, queued from the drawer at the end of the queue.
  const building = fixture("7_building_slices");
  await fresh(building);
  await click(".studio-workstreams");
  facts.queue.agreed = await evaluate(
    tab,
    "[...document.querySelectorAll('.studio-queue-in')].map((button) => button.closest('.studio-change').dataset.changeId)"
  );
  await click(".studio-queue-in");
  facts.queue.handed = await handed();
  const queued = building.workspace.changes.build_queue.map((entry) => entry.change_id);
  facts.queue.expected = facts.queue.agreed.length === 0 ? [] : ["queue:" + [...queued, facts.queue.agreed[0]].join(",")];
  await collect();

  // The open build once it passed.
  await fresh(fixture("8_verified_day2_diff"));
  await click(".studio-workstreams");
  facts.passed.groups = await evaluate(
    tab,
    "[...document.querySelectorAll('.studio-change-group-title')].map((title) => title.textContent)"
  );
  await collect();
  return facts;
}

module.exports = { startChecks };
