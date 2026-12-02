// studio_evidence_checks.cjs checks, in a real browser, the runs of the
// Verification Evidence sheet: choosing another run, what approving stays
// bound to, asking the Architect to fix a failed run, reading the evidence
// again, and that the sheet of a subject no longer on screen stays closed.
// studio_frame_harness.cjs runs evidenceChecks after the start checks;
// studio_frame_evidence_browser_test.go reads what it reports.
"use strict";

const { navigate, evaluate, setViewport } = require("./browser_harness.cjs");

// evidenceChecks mounts variations of the verified fixture
// (8_verified_day2_diff) at a 1440x900 window and reports:
//   - runs: with a later failed run beside the passed one, whether the
//     build banner offers the evidence, how many runs the sheet lists, what
//     it says once the failed run is chosen, whether it says what approving
//     stays bound to and still offers to land the change, and what the page
//     was handed when the user asked the Architect to fix the failed run,
//     with the words the run calls for (expected);
//   - recheck: with no approval yet and the passed run's review not
//     loaded, whether the sheet offers to check again and what the page was
//     handed;
//   - closed: whether the sheet opens again once the subject it was opened
//     on comes back after another;
//   - errors: what failed on the page meanwhile.
async function evidenceChecks(tab, page, fixtureText) {
  const settle = () => evaluate(tab, "new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve)))");
  const mount = async (subject) => {
    await evaluate(tab, "window.studioProto.mount(" + JSON.stringify(JSON.stringify(subject)) + ")");
    await settle();
  };
  const fresh = async (subject) => {
    await navigate(tab, page);
    await mount(subject);
  };
  const click = async (selector) => {
    await evaluate(tab, "(document.querySelector(" + JSON.stringify(selector) + ") || { click() {} }).click()");
    await settle();
  };
  const text = (selector) =>
    evaluate(tab, "(document.querySelector(" + JSON.stringify(selector) + ") || { textContent: '' }).textContent.trim()");
  const present = (selector) => evaluate(tab, "document.querySelector(" + JSON.stringify(selector) + ") !== null");
  const fixture = (name) => JSON.parse(fixtureText(name));
  const facts = { runs: {}, recheck: {}, closed: {}, errors: [] };
  const collect = async () => facts.errors.push(...(await evaluate(tab, "window.studioProto.errors.slice()")));
  await setViewport(tab, 1440, 900, false);

  // A later run of the same change failed.
  const twoRuns = fixture("8_verified_day2_diff");
  const passed = twoRuns.workspace.runs.runs[0];
  const failed = structuredClone(passed);
  failed.run_id = passed.run_id + "-later";
  failed.accepted_at = "2026-11-29T23:30:00Z";
  const report = failed.state.value.report;
  report.passed = false;
  report.counts = { ...report.counts, required: 2, passed: 1, failed: 1 };
  twoRuns.workspace.runs.runs.push(failed);
  await fresh(twoRuns);
  facts.runs.offered = await present(".studio-show-evidence");
  await click(".studio-show-evidence");
  facts.runs.listed = await evaluate(tab, "document.querySelectorAll('.studio-evidence-run').length");
  await click(".studio-evidence-run[data-run-id=" + JSON.stringify(failed.run_id) + "]");
  facts.runs.verdict = await text(".studio-evidence-verdict");
  facts.runs.bound = await text(".studio-evidence-bound");
  // The line reads as the sheet's other notes: no rule beside it.
  facts.runs.bound_rule = await evaluate(tab, "getComputedStyle(document.querySelector('.studio-evidence-bound')).borderLeftStyle");
  facts.runs.land_offered = await present(".studio-evidence-land");
  await click(".studio-evidence-fix");
  facts.runs.handed = await evaluate(tab, "window.studioProto.actions.filter((action) => action.startsWith('architect:'))");
  facts.runs.expected = [
    "architect:" +
      JSON.stringify({ change_id: twoRuns.change.change_id, request_revision: twoRuns.change.request_revision }) +
      ":The verification run " +
      failed.run_id +
      " failed: 1 of 2 required scenarios did not pass. Please help fix the change.",
  ];
  await collect();

  // No approval yet, and the passed run's review is not loaded.
  const unread = fixture("8_verified_day2_diff");
  delete unread.change.approval;
  unread.workspace.verification = null;
  await fresh(unread);
  await click(".studio-primary");
  facts.recheck.offered = await present(".studio-evidence-refresh");
  await click(".studio-evidence-refresh");
  facts.recheck.handed = await evaluate(tab, "window.studioProto.actions.filter((action) => action === 'refresh-evidence')");
  await collect();

  // The sheet of a subject no longer on screen stays closed when it comes
  // back.
  const verified = fixture("8_verified_day2_diff");
  await fresh(verified);
  await click(".studio-primary");
  facts.closed.open_at_first = await present(".studio-evidence");
  await mount(fixture("7_building_slices"));
  await mount(verified);
  facts.closed.open_after_return = await present(".studio-evidence");
  await collect();
  return facts;
}

module.exports = { evidenceChecks };
