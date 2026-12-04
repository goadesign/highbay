// These tests check what the Studio bar says for each of the eight lifecycle
// fixtures, and how the stage arranges its surfaces at each width threshold.
// They run the TypeScript modules of src/studio as the page bundles them.
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";
import { fixture, load, render, textOf } from "./testing/studio_modules.mjs";

const dirname = path.dirname(fileURLToPath(import.meta.url));

const model = load("src/studio/studio-model.ts");
const layout = load("src/studio/stage-layout.ts");
const builds = load("src/studio/build-overlays.ts");
const changesModel = load("src/studio/changes-model.ts");
const liveModel = load("src/studio/live-model.ts");
const evidence = load("src/studio/evidence-model.ts");
const { parseStudioFixture } = load("src/fixtures/parse.ts");

test("the bar says where each lifecycle fixture stands", () => {
  const cases = [
    {
      name: "1_empty_welcome",
      lifecycle: "welcome",
      status: { kind: "none" },
      primary: { kind: "none" },
      badge: "Design read from repository · Not yet checked",
    },
    {
      // The flows exist and a question is open; the services are not drafted.
      name: "2_first_frame_story",
      lifecycle: "first_frame",
      status: { kind: "decisions", left: 1, notes: 0 },
      primary: { kind: "agree_and_build", enabled: false },
      badge: "Proposal",
    },
    {
      // The Architect is at work on the draft that does not evaluate.
      name: "3_eval_failed_stale",
      lifecycle: "evaluation_failed",
      status: { kind: "errors", errors: 1, architectWorking: true },
      primary: { kind: "agree_and_build", enabled: false },
      badge: "Proposal",
    },
    {
      // One decision, which also settles the review note that asked for it.
      name: "4_open_decisions_skeptic",
      lifecycle: "open_decisions",
      status: { kind: "decisions", left: 1, notes: 0 },
      primary: { kind: "agree_and_build", enabled: false },
      badge: "Proposal",
    },
    {
      name: "5_writing_service_specs",
      lifecycle: "writing_specs",
      status: { kind: "writing_specs", done: 2, total: 3 },
      primary: { kind: "agree_and_build", enabled: false },
      badge: "Proposal",
    },
    {
      name: "6_ready_to_agree",
      lifecycle: "ready",
      status: { kind: "ready" },
      primary: { kind: "agree_and_build", enabled: true },
      badge: "Proposal",
    },
    {
      name: "7_building_slices",
      lifecycle: "building",
      status: { kind: "building", progress: { checked: 1, total: 3 } },
      primary: { kind: "none" },
      badge: "Building",
    },
    {
      // Verified and approved; the merge did not go through with the
      // approval and is still to do.
      name: "8_verified_day2_diff",
      lifecycle: "verified",
      status: { kind: "approved" },
      primary: { kind: "merge" },
      badge: "Checked · bbbbbbb",
    },
  ];
  for (const want of cases) {
    const subject = fixture(want.name);
    assert.equal(model.lifecycle(subject), want.lifecycle, want.name);
    assert.deepEqual(model.status(subject), want.status, want.name);
    assert.deepEqual(model.primaryAction(subject), want.primary, want.name);
    assert.equal(model.subjectBadge(subject).label, want.badge, want.name);
  }
});

test("a project with changes but nothing designed in the repository is past its welcome", () => {
  // The Studio then shows the repository's empty design with Workstreams,
  // where the user opens the changes.
  const subject = fixture("1_empty_welcome");
  subject.workspace = fixture("7_building_slices").workspace;
  assert.equal(model.lifecycle(subject), "first_frame");
  assert.deepEqual(model.status(subject), { kind: "none" });
  subject.workspace = { ...subject.workspace, changes: { ...subject.workspace.changes, changes: [] } };
  assert.equal(model.lifecycle(subject), "welcome");
});

// verdict sets the server's agreement verdict on a proposal subject: its
// state and blockers, each named by kind and, where it has one, the key it
// is about.
function verdict(subject, state, ...items) {
  subject.studio.agreement = {
    state,
    blockers: items.map(([kind, target_key]) =>
      target_key === undefined ? { kind, message: "Blocked by " + kind } : { kind, target_key, message: "Blocked by " + kind }
    ),
  };
  return subject;
}

test("a review still running is the only thing agreeing may waive", () => {
  const subject = verdict(fixture("6_ready_to_agree"), "skeptic_running", ["skeptic_running"]);
  assert.deepEqual(model.status(subject), { kind: "skeptic_reviewing" });
  assert.deepEqual(model.primaryAction(subject), { kind: "agree_without_review" });

  // An open decision is not waived with it.
  const undecided = verdict(fixture("4_open_decisions_skeptic"), "blocked", ["decision", "rollback_gate"]);
  undecided.studio.skeptic_status = "running";
  assert.deepEqual(model.primaryAction(undecided), { kind: "agree_and_build", enabled: false });
});

test("the bar counts the decisions the server says await the user, not the answers it reads", () => {
  // The server reports the decision open: it is counted whatever the answer
  // on screen says.
  const subject = verdict(fixture("6_ready_to_agree"), "blocked", ["decision", "rollback_gate"]);
  assert.deepEqual(model.openDecisions(subject.studio).map((decision) => decision.key), ["rollback_gate"]);
  assert.deepEqual(model.status(subject), { kind: "decisions", left: 1, notes: 0 });
  assert.equal(model.lifecycle(subject), "open_decisions");
  assert.deepEqual(model.primaryAction(subject), { kind: "agree_and_build", enabled: false });

  // The server reports nothing left: an answer the page would read as open
  // does not hold the proposal.
  const ready = fixture("6_ready_to_agree");
  ready.studio.decision_answers[0].status = "draft";
  assert.deepEqual(model.openDecisions(ready.studio), []);
  assert.deepEqual(model.status(ready), { kind: "ready" });
  assert.deepEqual(model.primaryAction(ready), { kind: "agree_and_build", enabled: true });
});

test("the bar's link to what awaits the user's decision counts it in lower case", () => {
  // label draws the bar's status for a count of decisions and review notes
  // left, and returns its words; it is the link to the first of them.
  const label = (left, notes) => {
    const html = render("src/studio/studio-bar.tsx", "StatusText", {
      id: "status",
      current: { kind: "decisions", left, notes },
      onShowDecisions: () => {},
    });
    assert.match(html, /^<button type="button" id="status" class="studio-status studio-status-link" data-status="decisions">/);
    return textOf(html);
  };
  // Decisions alone, review notes alone, and both.
  assert.equal(label(12, 0), "12 decisions left →");
  assert.equal(label(1, 0), "1 decision left →");
  assert.equal(label(8, 8), "8 review notes to decide →");
  assert.equal(label(1, 1), "1 review note to decide →");
  assert.equal(label(20, 8), "20 left to decide →");
});

test("a review note the server counts awaits the user once, with the decision that settles it", () => {
  // Fixture 4: the server reports the decision and the note it settles; the
  // note shows with its decision and is counted once.
  const linked = fixture("4_open_decisions_skeptic");
  assert.deepEqual(model.unsettledReviewNotes(linked.studio), []);
  assert.deepEqual(model.status(linked), { kind: "decisions", left: 1, notes: 0 });

  // A note no open decision settles awaits the user by itself.
  const alone = fixture("6_ready_to_agree");
  const note = alone.studio.skeptic_findings.find((finding) => finding.status === "needs_decision");
  verdict(alone, "blocked", ["review_note", note.id]);
  assert.deepEqual(model.unsettledReviewNotes(alone.studio).map((finding) => finding.id), [note.id]);
  assert.deepEqual(model.status(alone), { kind: "decisions", left: 1, notes: 1 });
  assert.deepEqual(model.primaryAction(alone), { kind: "agree_and_build", enabled: false });
});

test("a review note whose target changed no longer holds the proposal", () => {
  // The server leaves out a note whose target changed since the review; the
  // page does not count it either, though nothing settled it.
  const subject = fixture("6_ready_to_agree");
  const note = subject.studio.skeptic_findings.find((finding) => finding.status === "needs_decision");
  delete note.addressed_by_decision_key;
  for (const decision of subject.studio.decisions) {
    delete decision.addresses_finding_id;
  }
  note.stale_target = true;
  assert.deepEqual(model.unsettledReviewNotes(subject.studio), []);
  assert.deepEqual(model.status(subject), { kind: "ready" });
  assert.deepEqual(model.primaryAction(subject), { kind: "agree_and_build", enabled: true });
});

test("a finding the server exempts on an unfinished flow does not hold the proposal", () => {
  const subject = fixture("6_ready_to_agree");
  subject.studio.refresh_state = "succeeded_with_diagnostics";
  subject.studio.diagnostics = [
    { code: "missing_c4_edge", flow_key: "a_flow_not_finished_yet", message: "A step calls intake.ingest_alert but no relationship carries it." },
  ];
  assert.equal(model.lifecycle(subject), "ready");
  assert.deepEqual(model.status(subject), { kind: "ready" });
  assert.deepEqual(model.primaryAction(subject), { kind: "agree_and_build", enabled: true });
});

test("a blocker only the server can see keeps the proposal from being agreed to", () => {
  // No finished flow exercises a changed service: nothing on the page says
  // so, but the server does.
  const subject = verdict(fixture("6_ready_to_agree"), "blocked", ["missing_flow_or_example"]);
  assert.equal(model.lifecycle(subject), "updating");
  assert.deepEqual(model.status(subject), { kind: "issues", count: 1, architectWorking: false });
  assert.deepEqual(model.primaryAction(subject), { kind: "agree_and_build", enabled: false });
});

test("a draft that does not evaluate says whether the Architect is at work on it", () => {
  const subject = fixture("3_eval_failed_stale");
  for (const role of subject.team.roles) {
    role.state = "waiting";
  }
  assert.deepEqual(model.status(subject), { kind: "errors", errors: 1, architectWorking: false });
});

test("a review still running does not waive specifications that are not written", () => {
  const subject = fixture("5_writing_service_specs");
  subject.studio.skeptic_status = "running";
  assert.deepEqual(model.status(subject), { kind: "writing_specs", done: 2, total: 3 });
  assert.deepEqual(model.primaryAction(subject), { kind: "agree_and_build", enabled: false });
});

test("a proposal without services that the server would accept is not waiting for services", () => {
  const subject = fixture("6_ready_to_agree");
  subject.studio.service_contracts = [];
  assert.notEqual(model.lifecycle(subject), "first_frame");
  assert.deepEqual(model.status(subject), { kind: "ready" });
  assert.deepEqual(model.primaryAction(subject), { kind: "agree_and_build", enabled: true });
  verdict(subject, "skeptic_running", ["skeptic_running"]);
  assert.deepEqual(model.primaryAction(subject), { kind: "agree_without_review" });
  // While the server still blocks it, it is the first frame.
  verdict(subject, "blocked", ["missing_flow_or_example"]);
  assert.equal(model.lifecycle(subject), "first_frame");
  assert.deepEqual(model.status(subject), { kind: "drafting_services" });
});

test("a verdict that blocks never reads as ready, even when its blocker names nothing on screen", () => {
  const unnamed = verdict(fixture("6_ready_to_agree"), "blocked", ["decision"]);
  assert.deepEqual(model.status(unnamed), { kind: "issues", count: 1, architectWorking: false });
  assert.deepEqual(model.primaryAction(unnamed), { kind: "agree_and_build", enabled: false });
  const unknown = verdict(fixture("6_ready_to_agree"), "blocked", ["review_note", "a_note_the_page_does_not_have"]);
  assert.notDeepEqual(model.status(unknown), { kind: "ready" });
  assert.deepEqual(model.primaryAction(unknown), { kind: "agree_and_build", enabled: false });
});

test("each blocker the server reports says what the team still owes", () => {
  // Diagnostics the server counts.
  const withIssues = verdict(fixture("6_ready_to_agree"), "blocked", ["diagnostic", "intake"], ["diagnostic", "commander"]);
  assert.equal(model.lifecycle(withIssues), "updating");
  assert.deepEqual(model.status(withIssues), { kind: "issues", count: 2, architectWorking: false });
  assert.deepEqual(model.primaryAction(withIssues), { kind: "agree_and_build", enabled: false });

  // No evaluation ran yet.
  const notEvaluated = verdict(fixture("6_ready_to_agree"), "blocked", ["evaluation_not_run"]);
  notEvaluated.studio.refresh_state = "none";
  assert.deepEqual(model.status(notEvaluated), { kind: "not_evaluated" });
  assert.deepEqual(model.primaryAction(notEvaluated), { kind: "agree_and_build", enabled: false });

  // The evaluation failed although the page still shows a design.
  const failed = verdict(fixture("6_ready_to_agree"), "blocked", ["evaluation_failed"]);
  assert.deepEqual(model.status(failed), { kind: "errors", errors: 1, architectWorking: false });

  // A proposal the server gave no verdict for is not agreed to.
  const unknown = fixture("6_ready_to_agree");
  delete unknown.studio.agreement;
  assert.deepEqual(model.status(unknown), { kind: "not_evaluated" });
  assert.deepEqual(model.primaryAction(unknown), { kind: "agree_and_build", enabled: false });
});

test("the repository's design says when it does not evaluate", () => {
  const subject = fixture("3_eval_failed_stale");
  subject.change = null;
  subject.build = null;
  subject.studio.subject_kind = "repository_head";
  assert.equal(model.lifecycle(subject), "evaluation_failed");
  assert.deepEqual(model.status(subject), { kind: "errors", errors: 1, architectWorking: true });
  assert.deepEqual(model.primaryAction(subject), { kind: "none" });
});

test("the status follows a build to its end", () => {
  const taking = (state) => {
    const subject = fixture("8_verified_day2_diff");
    const passed = subject.build.build.taking;
    subject.build.build.taking =
      state === "passed" ? passed : state === "dropped" ? { state, kept_branches: [] } : { state };
    return subject;
  };
  // Queued: the user agreed and no build has started. Without the build
  // queue the page cannot say more.
  const queued = fixture("7_building_slices");
  queued.build.build = { state: "not_started" };
  queued.workspace = null;
  assert.equal(model.lifecycle(queued), "building");
  assert.deepEqual(model.status(queued), { kind: "queued" });
  assert.deepEqual(model.primaryAction(queued), { kind: "none" });
  assert.equal(model.subjectBadge(queued).label, "Building");

  // Passed, before the approval: the user approves and merges.
  const passed = taking("passed");
  delete passed.change.approval;
  assert.deepEqual(model.status(passed), { kind: "verified" });
  assert.deepEqual(model.primaryAction(passed), { kind: "approve_and_merge" });

  // Passed, approval recorded, merge refused: the merge is still to do.
  const approved = taking("passed");
  assert.deepEqual(model.status(approved), { kind: "approved" });
  assert.deepEqual(model.primaryAction(approved), { kind: "merge" });

  // Merged: it stays verified, and nothing is left to press.
  const merged = taking("merged");
  assert.equal(model.lifecycle(merged), "verified");
  assert.deepEqual(model.status(merged), { kind: "merged" });
  assert.deepEqual(model.primaryAction(merged), { kind: "none" });
  assert.equal(model.subjectBadge(merged).label, "Checked · bbbbbbb");
  assert.equal(model.subjectBadge(merged).detail, "Verification passed at commit bbbbbbb, with the tests' environment sim.");
  // Even when the approval can no longer be shown with the card.
  delete merged.change.approval;
  assert.equal(model.lifecycle(merged), "verified");
  assert.equal(model.subjectBadge(merged).label, "Checked");

  // Dropped, without the build queue.
  const dropped = taking("dropped");
  delete dropped.change.approval;
  dropped.workspace = null;
  assert.equal(model.lifecycle(dropped), "building");
  assert.deepEqual(model.status(dropped), { kind: "dropped" });
  assert.deepEqual(model.primaryAction(dropped), { kind: "none" });
});

test("an evaluation under way is said before what it may change", () => {
  const subject = verdict(fixture("6_ready_to_agree"), "blocked", ["evaluation_not_run"]);
  subject.studio.refresh_state = "running";
  assert.deepEqual(model.status(subject), { kind: "updating" });
  assert.deepEqual(model.primaryAction(subject), { kind: "agree_and_build", enabled: false });
});

test("a passed verification asks for approval until it is recorded", () => {
  const subject = fixture("8_verified_day2_diff");
  delete subject.change.approval;
  assert.deepEqual(model.status(subject), { kind: "verified" });
  assert.deepEqual(model.primaryAction(subject), { kind: "approve_and_merge" });
  assert.equal(model.subjectBadge(subject).label, "Checked · bbbbbbb");
});

test("the repository's design is labeled by whether it was checked", () => {
  const subject = fixture("7_building_slices");
  subject.change = null;
  subject.build = null;
  subject.studio.subject_kind = "repository_head";
  assert.deepEqual(
    { tone: model.subjectBadge(subject).tone, label: model.subjectBadge(subject).label },
    { tone: "neutral", label: "Design read from repository · Not yet checked" }
  );
  subject.studio.head_verified = true;
  assert.deepEqual(
    { tone: model.subjectBadge(subject).tone, label: model.subjectBadge(subject).label },
    { tone: "success", label: "Checked · aaaaaaa" }
  );
  assert.deepEqual(model.status(subject), { kind: "none" });
  assert.deepEqual(model.primaryAction(subject), { kind: "none" });
});

test("a build says how many services passed their check", () => {
  assert.deepEqual(model.buildProgress(fixture("7_building_slices")), { checked: 1, total: 3 });
  assert.deepEqual(model.buildProgress(fixture("8_verified_day2_diff")), { checked: 3, total: 3 });
  assert.equal(model.buildProgress(fixture("6_ready_to_agree")), undefined);
});

test("the team pill counts every agent of the team", () => {
  assert.equal(model.teamSize(fixture("1_empty_welcome").team), 1);
  assert.equal(model.teamSize(fixture("2_first_frame_story").team), 2);
});

test("Split collapses the rail when that is what fits two views side by side", () => {
  const cases = [
    // viewport, stage with the rail open, want
    [1279, 883, false], // even collapsed, the stage would be 1199px
    [1280, 883, true],
    [1440, 994, true],
    [1720, 1200, false], // already wide enough with the rail open
    [1079, 1079, false], // one surface at a time: no Split
  ];
  for (const [viewport, stage, want] of cases) {
    assert.equal(layout.splitCollapsesRail(viewport, stage), want, `${viewport}/${stage}`);
  }
});

test("the stage shows one surface below 1080px and splits by its own width", () => {
  const cases = [
    // viewport, stage, split requested, want
    [1079, 1079, true, { surfaces: "single", split: "off" }],
    [375, 375, true, { surfaces: "single", split: "off" }],
    [1080, 720, true, { surfaces: "all", split: "stacked" }],
    [1080, 720, false, { surfaces: "all", split: "off" }],
    // Rail at its widest (520px): side by side from a 1720px viewport.
    [1719, 1199, true, { surfaces: "all", split: "stacked" }],
    [1720, 1200, true, { surfaces: "all", split: "side" }],
    // Rail collapsed (80px): side by side from a 1280px viewport.
    [1279, 1199, true, { surfaces: "all", split: "stacked" }],
    [1280, 1200, true, { surfaces: "all", split: "side" }],
    [1440, 1360, false, { surfaces: "all", split: "off" }],
  ];
  for (const [viewport, stage, split, want] of cases) {
    assert.deepEqual(layout.stageLayout(viewport, stage, split), want, `${viewport}/${stage}/${split}`);
  }
});

test("the Studio sources use the generated types as they are", () => {
  // The page's rule: no cast, no `any`, and no declaration that widens a
  // type from outside its module. Comments are not code and are skipped.
  const forbidden = [
    [/\bdeclare\s+(global|module)\b/, "declare global or declare module"],
    [/:\s*any\b|<any>|\bas\s+any\b/, "any"],
    [/\)\s+as\s+|\bas\s+(const|unknown|never)\b|\bas\s+[A-Z][A-Za-z]*[<\[;,)]/, "a cast"],
  ];
  for (const directory of ["src/studio", "src/studio-page", "src/fixtures", "src/layout"]) {
    for (const file of fs.readdirSync(path.join(dirname, directory))) {
      if (!/\.tsx?$/.test(file)) {
        continue;
      }
      const code = fs
        .readFileSync(path.join(dirname, directory, file), "utf8")
        .replace(/\/\*[\s\S]*?\*\//g, "")
        .replace(/^\s*\/\/.*$/gm, "")
        .replace(/\s\/\/ .*$/gm, "");
      for (const [pattern, what] of forbidden) {
        assert.ok(!pattern.test(code), `${directory}/${file} uses ${what}`);
      }
    }
  }
});

test("while a change is built, each service carries where its slice stands", () => {
  const subject = fixture("7_building_slices");
  assert.deepEqual(builds.serviceBuilds(subject), [
    { serviceKey: "intake", state: "checked", findings: 0, builder: "waiting" },
    { serviceKey: "correlator", state: "building", findings: 0, builder: "working" },
    { serviceKey: "commander", state: "building", findings: 0, builder: "working" },
  ]);
  // The marks are keyed by the name of each service on the diagram.
  assert.deepEqual(
    [...builds.buildMarks(subject)].map(([key, mark]) => [key, mark.label, mark.tone]),
    [
      ["intake", "Checked", "success"],
      ["correlator", "Building", "accent"],
      ["commander", "Building", "accent"],
    ]
  );
  // A slice returned with findings, and a Builder that needs the user.
  const slices = subject.build.build.slices;
  slices[1].state = "needs_changes";
  slices[1].finding_count = 2;
  subject.team.roles.find((role) => role.service_key === "commander").state = "needs_you";
  assert.deepEqual(
    [...builds.buildMarks(subject).values()].map((mark) => [mark.label, mark.tone]),
    [
      ["Checked", "success"],
      ["2 findings", "danger"],
      ["Builder needs you", "warning"],
    ]
  );
  slices[0].state = "queued";
  assert.deepEqual(builds.sliceBadge(builds.serviceBuilds(subject)[0]), { label: "Queued", tone: "neutral", detail: "Builder: waiting" });
  // A slice whose service has no Builder in the team says nothing of one.
  subject.team.roles = subject.team.roles.filter((role) => role.service_key !== "intake");
  assert.equal(builds.sliceBadge(builds.serviceBuilds(subject)[0]).detail, undefined);
  // No build under way, or one not divided by service: nothing to mark.
  for (const name of ["6_ready_to_agree", "1_empty_welcome"]) {
    assert.deepEqual(builds.serviceBuilds(fixture(name)), [], name);
    assert.equal(builds.buildMarks(fixture(name)).size, 0, name);
  }
});

test("the Tester's tests are said in plain words, and not at all when the build uses none", () => {
  const words = (tests) => builds.testerWords(tests);
  assert.equal(words({ state: "not_used" }), undefined);
  assert.equal(words({ state: "assigned" }), "The Tester is writing the tests");
  assert.equal(words({ state: "reported" }), "The Tester's tests are being checked");
  assert.equal(words({ state: "needs_changes", checked_at: "", finding_count: 1 }), "The Tester's tests have 1 finding");
  assert.equal(words({ state: "needs_changes", checked_at: "", finding_count: 3 }), "The Tester's tests have 3 findings");
  assert.equal(words({ state: "accepted", checked_at: "", commit: "", not_judged: "" }), "The Tester's tests are accepted");
  assert.equal(
    words({ state: "could_not_run", checked_at: "", reason: "the module does not build", step: "build" }),
    "The Tester's tests could not be checked: the module does not build"
  );
});

test("the Workstreams drawer groups the changes: built, queued in order, waiting, agreed", () => {
  const { workspace } = fixture("7_building_slices");
  const groups = changesModel.changeGroups(workspace.changes, workspace.openBuild);
  assert.deepEqual(
    [groups.building?.changeId, groups.building?.startedAt, groups.building?.passed],
    ["chg-incidents", "2026-11-29T22:00:00Z", false]
  );
  assert.deepEqual(groups.queued.map((row) => [row.changeId, row.error !== undefined]), [
    ["chg-runbook-links", false],
    ["chg-pager-escalation", true],
  ]);
  assert.deepEqual(groups.waiting.map((row) => row.changeId), ["chg-status-page"]);
  assert.deepEqual(groups.agreed.map((row) => [row.changeId, row.verification]), [["chg-slo-burn", "Verified"]]);
  // The change being built, queued again, is in the queue at its place, so
  // the queue shows what the server builds next; a change the queue names
  // twice appears once; an outdated verification says so.
  const list = structuredClone(workspace.changes);
  list.build_queue.unshift({ change_id: "chg-incidents", request_revision: "3".repeat(64) });
  list.build_queue.push({ change_id: "chg-runbook-links", request_revision: "5".repeat(64) });
  list.changes.find((change) => change.change_id === "chg-slo-burn").latest_verification.inputs_current = false;
  const again = changesModel.changeGroups(list, null);
  assert.equal(again.building?.changeId, "chg-incidents");
  assert.deepEqual(again.queued.map((row) => row.changeId), ["chg-incidents", "chg-runbook-links", "chg-pager-escalation"]);
  assert.equal(again.agreed[0].verification, "Verified (outdated)");
  // No open build, and a queue naming a change the list lacks.
  delete list.open_build;
  list.build_queue = [{ change_id: "chg-gone", request_revision: "9".repeat(64) }];
  const bare = changesModel.changeGroups(list, null);
  assert.equal(bare.building, undefined);
  assert.deepEqual(bare.queued.map((row) => [row.changeId, row.summary]), [["chg-gone", "chg-gone"]]);
});

test("a queued change moves one place at a time and not past the ends", () => {
  const queue = ["a", "b", "c"];
  assert.deepEqual(changesModel.moved(queue, 1, -1), ["b", "a", "c"]);
  assert.deepEqual(changesModel.moved(queue, 1, 1), ["a", "c", "b"]);
  assert.equal(changesModel.moved(queue, 0, -1), undefined);
  assert.equal(changesModel.moved(queue, 2, 1), undefined);
  assert.equal(changesModel.moved(queue, -1, 1), undefined);
  assert.deepEqual(queue, ["a", "b", "c"], "the queue given is left as it is");
});

test("a fixture's workspace is checked against the contract", () => {
  assert.equal(fixture("6_ready_to_agree").workspace, null);
  assert.ok(fixture("7_building_slices").workspace.changes.build_queue.length > 0);
  // A workspace with a part it does not have is refused.
  const extra = fixture("7_building_slices");
  extra.workspace.traces = null;
  assert.throws(() => parseStudioFixture("extra", extra), /workspace has unknown parts traces/);
  assert.doesNotThrow(() => parseStudioFixture("seven", fixture("7_building_slices")));
  // The open build and the draft's evaluation are checked like every part.
  const build = fixture("7_building_slices");
  build.workspace.openBuild = { change_id: "chg-incidents" };
  assert.throws(() => parseStudioFixture("build", build), /workspace.openBuild failed schema validation/);
  const refresh = fixture("7_building_slices");
  refresh.workspace.storyRefresh = { state: "drafting" };
  assert.throws(() => parseStudioFixture("refresh", refresh), /workspace.storyRefresh failed schema validation/);
  const drafted = fixture("7_building_slices");
  drafted.workspace.storyRefresh = {
    state: "running",
    message: "Evaluating the draft.",
    draft_folder: ".highbay-draft",
    stories: [],
    diagnostics: [],
  };
  assert.doesNotThrow(() => parseStudioFixture("drafted", drafted));
});

test("a revision proposed for an agreed change is reviewed, not built", () => {
  const subject = fixture("7_building_slices");
  subject.studio.subject_kind = "proposal";
  assert.equal(model.proposedRevision(subject), true);
  assert.equal(model.agreed(subject), false);
  // The bar says where the proposal stands and leaves adopting it to its
  // banner; the build of the agreed revision is not drawn on it.
  assert.deepEqual(model.primaryAction(subject), { kind: "none" });
  assert.equal(model.subjectBadge(subject).label, "Proposed revision");
  assert.notEqual(model.lifecycle(subject), "building");
  assert.ok(!["queued", "building", "verified", "approved", "merged", "dropped"].includes(model.status(subject).kind));
  assert.deepEqual(builds.serviceBuilds(subject), []);
  assert.equal(builds.buildMarks(subject).size, 0);
  // The agreed revision of the same change is built.
  const agreedRevision = fixture("7_building_slices");
  assert.equal(model.proposedRevision(agreedRevision), false);
  assert.equal(model.status(agreedRevision).kind, "building");
});

test("slices are drawn while the agreed build is under way or passed, each with its worker", () => {
  for (const taking of [{ state: "dropped", kept_branches: [] }, { state: "merged" }]) {
    const subject = fixture("7_building_slices");
    subject.build.build.taking = taking;
    assert.deepEqual(builds.serviceBuilds(subject), [], taking.state);
  }
  // One Builder building two services is found by the worker the server
  // names, not by a service key it does not carry.
  const shared = fixture("7_building_slices");
  const [intake, correlator] = shared.build.build.slices;
  intake.worker_handle = "builder-shared";
  correlator.worker_handle = "builder-shared";
  const template = shared.team.roles.find((role) => role.role === "builder");
  shared.team.roles = [
    ...shared.team.roles.filter((role) => role.service_key !== "intake" && role.service_key !== "correlator"),
    { ...template, handle: "builder-shared", service_key: undefined, state: "needs_you" },
  ];
  const states = builds.serviceBuilds(shared).map((slice) => [slice.serviceKey, slice.builder]);
  assert.deepEqual(states.slice(0, 2), [
    ["intake", "needs_you"],
    ["correlator", "needs_you"],
  ]);
});

test("the Tester's findings are shown only for the started build's latest check", () => {
  const withFindings = () => {
    const subject = fixture("7_building_slices");
    const build = subject.build.build;
    build.test_writer.tests = { state: "needs_changes", checked_at: "2026-11-29T22:05:00Z", finding_count: 2 };
    subject.workspace.findings = {
      change_id: subject.build.change_id,
      request_revision: build.request_revision,
      started_at: build.started_at,
      report: build.test_writer.report,
      checked_at: "2026-11-29T22:05:00Z",
      findings: ["rollback_confirmed asserts nothing", "page_secondary is not declared"],
    };
    return subject;
  };
  assert.deepEqual(builds.testerFindings(withFindings()), ["rollback_confirmed asserts nothing", "page_secondary is not declared"]);
  // Findings of another change, revision, build, report or check, or not
  // all of them, are not this check's.
  const stale = [
    (subject) => (subject.workspace.findings.change_id = "chg-other"),
    (subject) => (subject.workspace.findings.request_revision = "9".repeat(64)),
    (subject) => (subject.workspace.findings.started_at = "2026-11-29T21:00:00Z"),
    (subject) => (subject.workspace.findings.report = 7),
    (subject) => (subject.workspace.findings.checked_at = "2026-11-29T22:04:00Z"),
    (subject) => subject.workspace.findings.findings.pop(),
    (subject) => (subject.build.build.test_writer.tests = { state: "reported" }),
  ];
  for (const [index, change] of stale.entries()) {
    const subject = withFindings();
    change(subject);
    assert.deepEqual(builds.testerFindings(subject), [], String(index));
  }
  assert.deepEqual(builds.testerFindings(fixture("7_building_slices")), []);
});

test("the live target and the model are said in plain words", () => {
  const commit = "b".repeat(40);
  const live = (target) => liveModel.liveWords({ live_target: target });
  assert.equal(live({ state: "none" }), "No live target is running.");
  assert.equal(live({ state: "starting", candidate_commit: commit, since: "" }), "The Builder is starting the live target for commit bbbbbbb.");
  assert.equal(
    live({ state: "running", candidate_commit: commit, started_at: "", url: "http://127.0.0.1:18080", prompts: [] }),
    "The live target for commit bbbbbbb is running at http://127.0.0.1:18080."
  );
  assert.equal(live({ state: "not_confirmed_stopped", candidate_commit: commit, message: "no answer" }), "The live target may still be running: no answer");
  assert.equal(live({ state: "ended", candidate_commit: commit, started_at: "", ended_at: "", message: "stopped" }), "The live target ended: stopped");
  const model = (connection) => liveModel.modelWords({ connection });
  assert.equal(liveModel.modelWords(null), "The model is not known yet.");
  assert.equal(model({ kind: "none" }), "No model is set: the agents of the live target cannot answer.");
  assert.equal(model({ kind: "direct", provider: "anthropic", model_name: "claude-sonnet-5-5" }), "Anthropic · claude-sonnet-5-5");
  assert.equal(model({ kind: "direct", provider: "openai", model_name: "gpt-x" }), "OpenAI · gpt-x");
  assert.equal(model({ kind: "gateway", gateway_addr: "localhost:8090" }), "Model gateway at localhost:8090");
});

// verifiedRun returns a completed verification run of fixture 8's passed
// build whose two scenarios passed, as review_verification returns it.
function verifiedRun() {
  return {
    run_id: "run-incidents-002",
    change_id: "chg-day2-span-filter",
    request_revision: "4".repeat(64),
    candidate_commit: "b".repeat(40),
    suite_commit: "c".repeat(40),
    accepted_at: "2026-11-29T22:20:00Z",
    inputs_current: true,
    test_source: { source: "evaluator" },
    review: { approval: { state: "available" }, story_context: { state: "not_recorded" } },
    state: {
      type: "completed",
      value: {
        environment: "sim",
        suite_id: "incidents",
        report: {
          passed: true,
          suite_failed: false,
          report_digest: "e".repeat(64),
          counts: { passed: 2, failed: 0, not_run: 0, harness_error: 0, required: 2 },
          scenarios: [
            { id: "filters_spans", outcome: "passed", checks: [{ name: "only error spans", passed: true }] },
            { id: "keeps_order", outcome: "passed" },
          ],
        },
      },
    },
  };
}

test("the evidence sheet offers the request the bar's status calls for", () => {
  const merge = (digest) => ({
    kind: "merge",
    request: { request_revision: "4".repeat(64), candidate_commit: "b".repeat(40), report_digest: digest, target_branch: "main" },
  });
  const reason = (subject) => {
    const { offer } = evidence.evidenceOf(subject);
    assert.equal(offer.kind, "none");
    return offer.reason;
  };

  // Approved: the approval on record is merged, without the run loaded.
  const approved = fixture("8_verified_day2_diff");
  assert.deepEqual(evidence.evidenceOf(approved).offer, merge("d".repeat(64)));
  assert.equal(evidence.evidenceOf(approved).approval.approved_by, "responder@example.com");
  // An approval of an earlier candidate does not cover the one that passed:
  // the newer candidate is approved and merged, and the old approval is
  // not shown as its evidence.
  const elsewhere = fixture("8_verified_day2_diff");
  elsewhere.change.approval.candidate_commit = "a".repeat(40);
  elsewhere.workspace.verification.review.approval = { state: "available" };
  assert.equal(model.status(elsewhere).kind, "verified");
  assert.deepEqual(evidence.evidenceOf(elsewhere).offer, { kind: "approve_and_merge", request: merge("d".repeat(64)).request });
  assert.equal(evidence.evidenceOf(elsewhere).approval, null);
  // A build of an earlier agreed revision is not this revision's build.
  const earlier = fixture("8_verified_day2_diff");
  earlier.build.build.in_force = false;
  assert.equal(model.status(earlier).kind, "held");
  assert.match(reason(earlier), /not passed/);

  // Verified: the user approves the report of the passed build's run.
  const verified = () => {
    const subject = fixture("8_verified_day2_diff");
    delete subject.change.approval;
    subject.workspace.verification = verifiedRun();
    return subject;
  };
  const ready = verified();
  const shown = evidence.evidenceOf(ready);
  assert.deepEqual(shown.offer, { kind: "approve_and_merge", request: { ...merge("e".repeat(64)).request } });
  assert.equal(shown.report.scenarios.length, 2);
  assert.equal(shown.approval, null);

  // Each reason the approval waits.
  const unloaded = verified();
  unloaded.workspace.verification = null;
  assert.match(reason(unloaded), /not loaded/);
  const otherRun = verified();
  otherRun.workspace.verification.run_id = "run-incidents-001";
  assert.match(reason(otherRun), /not loaded/);
  assert.equal(evidence.evidenceOf(otherRun).run, null);
  const outdated = verified();
  outdated.workspace.verification.inputs_current = false;
  assert.match(reason(outdated), /verify the build again/);
  const blocked = verified();
  blocked.workspace.verification.review.approval = { state: "blocked", reason: "Only the project owner approves." };
  assert.equal(reason(blocked), "Only the project owner approves.");
  const unavailable = verified();
  unavailable.workspace.changes.approval_available = false;
  assert.match(reason(unavailable), /does not record approvals/);
  const running = verified();
  running.workspace.verification.state = { type: "running", value: { started_at: "2026-11-29T22:20:00Z" } };
  assert.match(reason(running), /not completed/);
  const noBranch = verified();
  delete noBranch.workspace.changes.target_branch;
  assert.match(reason(noBranch), /No branch/);

  // Before the build passes, and once it is merged.
  const building = verified();
  building.build.build.taking = { state: "building" };
  assert.match(reason(building), /not passed/);
  const merged = fixture("8_verified_day2_diff");
  merged.build.build.taking = { state: "merged" };
  assert.equal(reason(merged), "The change is merged.");
});

test("the verdict of a run is said in plain words", () => {
  const run = verifiedRun();
  assert.equal(evidence.verdictWords(run), "Verified: 2 of 2 required scenarios passed in sim.");
  run.inputs_current = false;
  run.state.value.report.passed = false;
  run.state.value.report.counts.passed = 1;
  assert.equal(evidence.verdictWords(run), "Verification failed: 1 of 2 required scenarios passed in sim (outdated).");
  run.inputs_current = true;
  run.state.value.report.suite_failed = true;
  assert.equal(evidence.verdictWords(run), "The test suite itself failed in sim.");
  run.state = { type: "not_completed", value: { kind: "execution_failed", stage: "build", summary: "go build failed" } };
  assert.equal(evidence.verdictWords(run), "The verification did not complete at its build step: go build failed");
  run.state = { type: "running", value: { started_at: "2026-11-29T22:20:00Z" } };
  assert.equal(evidence.verdictWords(run), "Being verified since 2026-11-29T22:20:00Z.");
});

test("an idle agent is called Idle wherever the page names it", () => {
  // The conversation header and terminal drawer use the shared role labels;
  // the Studio's Team rail calls a waiting agent Idle and keeps "Ready" for
  // the design, so the labels say Idle too.
  const { describeRoleChip } = load("src/components/role-labels.ts");
  const waiting = {
    role: "guide",
    handle: "guide",
    state: "waiting",
    assignment: "nothing_owed",
    attention: "none",
    has_terminal: true,
    terminal_managed: true,
  };
  assert.equal(describeRoleChip(waiting, "guide", []).statusLabel, "Idle");
});

test("a review note says what it is about in any form of key the server accepts", () => {
  const { noteTarget } = load("src/studio/note-target.ts");
  const { studio } = fixture("4_open_decisions_skeptic");
  const flow = studio.flows[0];
  const step = flow.steps[0];
  const words = (key) => noteTarget(studio, key)?.words;
  const onStep = { words: "the step “" + step.summary + "”", step: { flowKey: flow.key, key: step.key } };
  // A step, bare or named within its flow.
  assert.deepEqual(noteTarget(studio, step.key), onStep);
  assert.deepEqual(noteTarget(studio, flow.key + "/" + step.key), onStep);
  assert.deepEqual(noteTarget(studio, flow.key + "." + step.key), onStep);
  // A Decision, bare or within its flow.
  const decision = studio.decisions[0];
  assert.equal(words(decision.key), "the Decision “" + decision.prompt + "”");
  assert.equal(words(decision.flow_key + "/" + decision.key), "the Decision “" + decision.prompt + "”");
  // An item led by its kind.
  assert.equal(words("flow:" + flow.key), "the flow “" + flow.title + "”");
  assert.equal(words("area:" + studio.areas[0].key), "the area “" + studio.areas[0].title + "”");
  assert.equal(words("service:intake"), "the service “Incident Intake”");
  assert.equal(words("container:intake"), "“Incident Intake” on the diagram");
  assert.equal(words("stream:incident_events"), "the event stream “incident_events”");
  assert.equal(words("pool:diagnostic_jobs"), "the job pool “diagnostic_jobs”");
  assert.equal(words("edge:read_correlation"), "“Incident Commander” to “Signal Correlator” on the diagram");
  assert.equal(words("relationship:read_correlation"), "“Incident Commander” to “Signal Correlator” on the diagram");
  assert.equal(words("person:oncall_engineer"), "“On-Call Engineer” on the diagram");
  assert.equal(words("component:no_such_component"), undefined);
  // Bare, the same items.
  assert.equal(words("incident_events"), "the event stream “incident_events”");
  assert.equal(words("read_correlation"), "“Incident Commander” to “Signal Correlator” on the diagram");
  // A relationship by the ID the model gives it.
  assert.equal(words("1h2i0n7"), "“Incident Commander” to “Signal Correlator” on the diagram");
  // Only a step carries where it is.
  assert.equal(noteTarget(studio, "service:intake").step, undefined);
  // Nothing of that key, or a kind the server does not take.
  assert.equal(noteTarget(studio, "no_such_key"), undefined);
  assert.equal(noteTarget(studio, "service:no_such_key"), undefined);
  assert.equal(noteTarget(studio, flow.key + "/no_such_step"), undefined);
});

test("the words that differ between before and after are marked", () => {
  const { wordDiff } = load("src/studio/text-diff.ts");
  const runs = (parts) => parts.map((part) => (part.differs ? "[" + part.text + "]" : part.text)).join("");
  // An input put in is marked on the after side alone, its comma with it.
  const added = wordDiff("mcp_tool (responder_id, cursor) -> spans", "mcp_tool (responder_id, cursor, release_tag) -> spans");
  assert.equal(runs(added.before), "mcp_tool (responder_id, cursor) -> spans");
  assert.equal(runs(added.after), "mcp_tool (responder_id, cursor[, release_tag]) -> spans");
  // A word replaced is marked on both sides; the words around it are not.
  const replaced = wordDiff("paginates spans with BoundedResult", "filters and paginates windows with BoundedResult");
  assert.equal(runs(replaced.before), "paginates [spans] with BoundedResult");
  assert.equal(runs(replaced.after), "[filters and ]paginates [windows] with BoundedResult");
  // Each side reads as its whole line, in any script.
  const accents = wordDiff("Résumé de l’incident", "Résumé détaillé de l’incident");
  assert.equal(accents.before.map((part) => part.text).join(""), "Résumé de l’incident");
  assert.equal(runs(accents.after), "Résumé [détaillé ]de l’incident");
  // A word is marked whole, not the letters it gained.
  assert.equal(runs(wordDiff("one café", "one cafés").after), "one [cafés]");
  // Lines with nothing in common are marked whole.
  assert.deepEqual(wordDiff("a", "b"), { before: [{ text: "a", differs: true }], after: [{ text: "b", differs: true }] });
});

test("what a change does to the system is read as the server reports it", () => {
  const marks = load("src/studio/change-marks.ts");
  // A first change, or the design in the repository, compares with nothing.
  const first = fixture("6_ready_to_agree");
  assert.equal(marks.compared(first.studio), false);
  assert.equal(marks.comparedWithWords(first.studio), undefined);
  // A day-2 change compares with the commit it started from; its changes,
  // here a known list, are read as given.
  const day2 = fixture("8_verified_day2_diff");
  const flow = day2.studio.flows[0];
  const service = day2.studio.service_contracts[0];
  day2.studio.changes = [
    { kind: "flow", key: flow.key, change: "changed", title: flow.title },
    { kind: "example", key: "paginate", parent_key: flow.key, change: "added", title: "Paginate spans" },
    { kind: "decision", key: "gate", parent_key: flow.key, change: "removed", title: "Gate rollbacks?" },
    { kind: "container", key: "intake", parent_key: "incident_platform", change: "changed", title: "Incident Intake" },
    { kind: "relationship", key: "commander_reads_spans", change: "added", title: "Reads error spans" },
    { kind: "method", key: "read_error_spans", parent_key: service.service_key, change: "changed", title: "read_error_spans" },
    { kind: "container", key: "pager", parent_key: "incident_platform", change: "removed", title: "Pager" },
    { kind: "service", key: "pager", change: "removed", title: "Pager Service" },
    { kind: "method", key: "page", parent_key: "pager", change: "removed", title: "page" },
  ];
  assert.equal(marks.comparedWithWords(day2.studio), "commit " + day2.studio.base_commit.slice(0, 7));
  assert.equal(marks.markOf(day2.studio, "flow", flow.key), "changed");
  assert.equal(marks.markOf(day2.studio, "example", "paginate", flow.key), "added");
  assert.equal(marks.markOf(day2.studio, "example", "paginate"), undefined, "an example is named within its flow");
  assert.equal(marks.markOf(day2.studio, "decision", "gate", flow.key), "removed");
  assert.equal(marks.markOf(day2.studio, "method", "read_error_spans", service.service_key), "changed");
  // A removed service and the container it ran are one part of the
  // design, listed once, as the service.
  const lines = marks.changeLines(day2.studio);
  assert.equal(lines.length, 8);
  assert.deepEqual(lines[6], { change: "removed", kind: "Service", title: "Pager Service" });
  // A removed item of a removed service names the service from its removal.
  assert.deepEqual(lines[7], { change: "removed", kind: "Method", title: "page", within: "Pager Service" });
  assert.deepEqual(lines[1], { change: "added", kind: "Example", title: "Paginate spans", within: flow.title });
  assert.deepEqual(lines[2], { change: "removed", kind: "Decision", title: "Gate rollbacks?", within: flow.title });
  assert.deepEqual(lines[5], { change: "changed", kind: "Method", title: "read_error_spans", within: service.title });
  // A container whose service does not change the same way stays listed.
  assert.deepEqual(lines[3], { change: "changed", kind: "Container", title: "Incident Intake" });
  // A container whose service changes the same way is listed as the
  // service, unless it says something the service's line does not.
  const folded = fixture("8_verified_day2_diff");
  const contract = folded.studio.service_contracts[0];
  const container = contract.container_key ?? contract.service_key;
  const listedKinds = (containerSays) => {
    folded.studio.changes = [
      { kind: "service", key: contract.service_key, change: "changed", title: contract.title },
      { kind: "container", key: container, change: "changed", title: contract.title, ...containerSays },
    ];
    return marks.changeLines(folded.studio).map((line) => line.kind);
  };
  assert.deepEqual(listedKinds({}), ["Service"]);
  assert.deepEqual(listedKinds({ before: "Go service", after: "Go service, gRPC" }), ["Service", "Container"]);
  folded.studio.changes = [
    { kind: "service", key: contract.service_key, change: "changed", title: contract.title, before: "a", after: "b" },
    { kind: "container", key: container, change: "changed", title: contract.title, before: "a", after: "b" },
  ];
  assert.deepEqual(marks.changeLines(folded.studio).map((line) => line.kind), ["Service"], "a container that says what its service says");
  // What an item said before and says after the change is carried as the
  // server gives it, and only then.
  day2.studio.changes[5] = { ...day2.studio.changes[5], before: "query (cursor)", after: "query (cursor, tag)" };
  day2.studio.changes[1] = { ...day2.studio.changes[1], after: "alert -> two pages" };
  assert.deepEqual(marks.changeLines(day2.studio)[5], {
    change: "changed",
    kind: "Method",
    title: "read_error_spans",
    within: service.title,
    before: "query (cursor)",
    after: "query (cursor, tag)",
  });
  assert.deepEqual(marks.changeLines(day2.studio)[1], {
    change: "added",
    kind: "Example",
    title: "Paginate spans",
    within: flow.title,
    after: "alert -> two pages",
  });
  // The diagram's marks are its drawn elements' and relationships' only, by
  // key: a removed container is not drawn and has none.
  assert.deepEqual(marks.diagramMarks(day2.studio), { intake: "changed", commander_reads_spans: "added" });
  assert.equal(marks.diagramMarkOf(day2.studio, "intake"), "changed");
  assert.equal(marks.diagramMarkOf(day2.studio, "pager"), undefined);
  // Views list what was removed from their part of the design.
  assert.deepEqual(marks.removedItems(day2.studio, ["decision"], flow.key).map((item) => item.key), ["gate"]);
  assert.deepEqual(marks.removedItems(day2.studio, ["method"], "pager").map((item) => item.key), ["page"]);
  // What the change removed from the system as a whole is named once: the
  // container a removed service stood for is the service.
  assert.deepEqual(
    marks.removedFromSystem(day2.studio).map((item) => item.kind + ":" + item.key),
    ["service:pager"]
  );
  const wider = structuredClone(day2);
  wider.studio.changes.push(
    { kind: "container", key: "events_db", parent_key: "incident_platform", change: "removed", title: "Events Store" },
    { kind: "relationship", key: "old_call", change: "removed", title: "Calls the pager" },
    { kind: "stream", key: "old_events", change: "removed", title: "old_events" },
    { kind: "pool", key: "old_jobs", change: "removed", title: "old_jobs" },
    { kind: "component", key: "writer", parent_key: "events_db", change: "removed", title: "Writer" },
    { kind: "component", key: "parser", parent_key: "intake", change: "removed", title: "Parser" },
    { kind: "person", key: "manager", change: "removed", title: "Manager" }
  );
  assert.deepEqual(
    marks.removedFromSystem(wider.studio).map((item) => item.key),
    ["pager", "events_db", "old_call", "old_events", "old_jobs", "writer", "manager"],
    "a component of a service's container is listed on its sheet instead"
  );
  // A component names the container it is in, a container of the model
  // that is not a service too.
  const stored = structuredClone(day2);
  const model = JSON.parse(stored.studio.model_json);
  model.model.softwareSystems.find((system) => system.key === "incident_platform").containers.push({ id: "store1", key: "events_db", name: "Events Store" });
  stored.studio.model_json = JSON.stringify(model);
  stored.studio.changes = [{ kind: "component", key: "writer", parent_key: "events_db", change: "changed", title: "Writer" }];
  assert.deepEqual(marks.changeLines(stored.studio)[0], { change: "changed", kind: "Component", title: "Writer", within: "Events Store" });
  // Flows says a change leaves the flows as they were only when it shows
  // nothing of it: a removed example is listed there.
  const services = structuredClone(day2);
  services.studio.changes = [{ kind: "container", key: "intake", parent_key: "incident_platform", change: "changed", title: "Incident Intake" }];
  assert.equal(marks.flowsUntouched(services.studio), true);
  services.studio.changes.push({ kind: "example", key: "old", parent_key: flow.key, change: "removed", title: "Old example" });
  assert.equal(marks.flowsUntouched(services.studio), false);
  // Show what changed on the diagram picks what the view shown first draws:
  // the services, not the system they are drawn within.
  const both = structuredClone(day2);
  both.studio.changes = [
    { kind: "software_system", key: "incident_platform", change: "changed", title: "Incident Platform" },
    { kind: "container", key: "intake", parent_key: "incident_platform", change: "changed", title: "Incident Intake" },
  ];
  assert.equal(marks.firstDiagramChange(both.studio), "intake");
  // Drawn only by another view, it is still shown; drawn by none, not.
  both.studio.changes = [both.studio.changes[0]];
  assert.equal(marks.firstDiagramChange(both.studio), "incident_platform");
  both.studio.changes = [{ kind: "component", key: "parser", parent_key: "intake", change: "added", title: "Parser" }];
  assert.equal(marks.firstDiagramChange(both.studio), undefined);
  // A revision proposed while its change is built compares with the agreed one.
  const proposed = structuredClone(day2);
  proposed.studio.compared_with = "confirmed_revision";
  delete proposed.studio.base_commit;
  assert.equal(marks.comparedWithWords(proposed.studio), "the revision agreed before it");
});

test("a request to the Architect names the newest revision and fits what the Architect is handed", () => {
  const { architectRequest } = load("src/studio/build-notices.tsx");
  const subject = fixture("6_ready_to_agree");
  assert.deepEqual(architectRequest(subject, "Settle the note"), {
    text: "Settle the note",
    context: { change_id: subject.change.change_id, request_revision: subject.change.request_revision },
  });
  // A proposal waiting is the revision the Architect would revise.
  const proposed = structuredClone(subject);
  proposed.change.proposed_revision = { ...structuredClone(subject.change), request_revision: "9".repeat(64) };
  assert.equal(architectRequest(proposed, "Settle the note").context.request_revision, "9".repeat(64));
  // send_team_message takes 3500 characters at most: longer words are cut.
  assert.equal(architectRequest(subject, "y".repeat(3500)).text, "y".repeat(3500));
  const cut = architectRequest(subject, "x".repeat(4000)).text;
  assert.equal(cut.length, 3500);
  assert.ok(cut.endsWith("…"), cut.slice(-3));
  // Characters are counted as the server counts them, and none is split.
  const wide = "🚨".repeat(3500);
  assert.equal(architectRequest(subject, wide).text, wide);
  const cutWide = Array.from(architectRequest(subject, "🚨".repeat(3600)).text);
  assert.equal(cutWide.length, 3500);
  assert.deepEqual(cutWide.slice(-2), ["🚨", "…"]);
  // With no change on screen there is no one to ask.
  assert.equal(architectRequest({ ...subject, change: null }, "Settle the note"), undefined);
});
