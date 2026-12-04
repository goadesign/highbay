// These tests check what the Studio offers to move work forward once the
// design is in view: what gets an agreed change's build going and what
// stops a build under way, what keeps a change from being agreed, how far
// the first draft is before any change exists, the open build that waits to
// be merged, the verification runs of a change and what the Architect is
// told of a failed one, and the questions asked on the system's diagram.
// They run the TypeScript modules of src/studio as the page bundles them.
import assert from "node:assert/strict";
import test from "node:test";
import { STUDIO_FIXTURES, fixture, load, render, textOf } from "./testing/studio_modules.mjs";

const model = load("src/studio/studio-model.ts");
const changesModel = load("src/studio/changes-model.ts");
const evidence = load("src/studio/evidence-model.ts");

test("an agreed change that nothing builds says what gets its build going", () => {
  // waiting is fixture 7 before its build started: the change is agreed, and
  // another change's build is open.
  const waiting = () => {
    const subject = fixture("7_building_slices");
    subject.build.build = { state: "not_started" };
    return subject;
  };
  const queue = (subject) => subject.workspace.changes.build_queue;
  const entry = (subject) => ({ change_id: subject.change.change_id, request_revision: subject.change.request_revision });

  // Not in the queue: nothing builds it, so the button queues it.
  const held = waiting();
  assert.deepEqual(model.status(held), { kind: "held", stopped: false });
  assert.deepEqual(model.primaryAction(held), { kind: "queue_build" });
  assert.equal(model.queuePlace(held), undefined);

  // In the queue behind two changes, while another build is open: it starts
  // in turn, and nothing is left to press.
  const third = waiting();
  queue(third).push(entry(third));
  assert.deepEqual(model.status(third), { kind: "queued", place: { position: 3, paused: false, anotherOpen: true } });
  assert.deepEqual(model.primaryAction(third), { kind: "none" });

  // First in the queue with no build open: the queue is starting it.
  const first = waiting();
  queue(first).unshift(entry(first));
  delete first.workspace.changes.open_build;
  assert.deepEqual(model.status(first), { kind: "queued", place: { position: 1, paused: false, anotherOpen: false } });

  // Builds are paused: the button resumes them.
  const paused = waiting();
  queue(paused).unshift(entry(paused));
  paused.workspace.changes.build_paused = true;
  assert.deepEqual(model.status(paused).place, { position: 1, paused: true, anotherOpen: true });
  assert.deepEqual(model.primaryAction(paused), { kind: "resume_builds" });

  // The queue tried and failed to start it: the reason is kept, and the
  // queue skips it until it is moved or agreed again. The notice offers the
  // retry; the bar has nothing to do.
  const failed = waiting();
  queue(failed).unshift({ ...entry(failed), last_error: "the base branch moved" });
  assert.deepEqual(model.status(failed).place, {
    position: 1,
    paused: false,
    anotherOpen: true,
    error: "the base branch moved",
  });
  assert.deepEqual(model.primaryAction(failed), { kind: "none" });

  // A plan drafted before an earlier build was stopped is refreshed first,
  // whether or not the change is queued.
  const stale = waiting();
  stale.build.drafted_before_drop = true;
  queue(stale).unshift(entry(stale));
  assert.deepEqual(model.status(stale), { kind: "refresh" });
  assert.deepEqual(model.primaryAction(stale), { kind: "ask_refresh" });

  // A stopped build that is not queued again is held, and says it stopped.
  const stopped = fixture("8_verified_day2_diff");
  stopped.build.build.taking = { state: "dropped", kept_branches: [] };
  delete stopped.change.approval;
  assert.deepEqual(model.status(stopped), { kind: "held", stopped: true });
  assert.deepEqual(model.primaryAction(stopped), { kind: "queue_build" });

  // Looking at a revision proposed for the change, none of this applies.
  const proposal = waiting();
  proposal.studio.subject_kind = "proposal";
  assert.deepEqual(model.primaryAction(proposal), { kind: "none" });
});

test("the card's questions of the earlier format keep the change from being agreed", () => {
  const ready = fixture("6_ready_to_agree");
  const card = model.cardRevision(ready);
  assert.equal(card.prompt, ready.change.prompt);
  assert.equal(card.summary, ready.change.summary);
  assert.deepEqual(card.examples, ready.change.examples);
  assert.deepEqual(card.preservedBehaviors, ready.change.preserved_behaviors);

  // A question of the earlier card format: the Studio does not answer it,
  // so the design is not ready even when everything else is.
  const asked = fixture("6_ready_to_agree");
  asked.change.ambiguities = [{ id: "q1", question: "Page the on-call lead?", options: ["Yes", "No"] }];
  assert.deepEqual(model.status(asked), { kind: "card_questions", count: 1 });
  assert.equal(model.lifecycle(asked), "open_decisions", "not ready while card questions remain");
  assert.deepEqual(model.primaryAction(asked), { kind: "agree_and_build", enabled: false });
  // Decisions of the design are said first: they are answered here.
  const both = fixture("4_open_decisions_skeptic");
  both.change.ambiguities = asked.change.ambiguities;
  assert.equal(model.status(both).kind, "decisions");
  // Once agreed, the card's questions are history.
  const agreed = fixture("7_building_slices");
  agreed.change.ambiguities = asked.change.ambiguities;
  assert.equal(model.status(agreed).kind, "building");

  // Reviewing a revision proposed for an agreed change, the card shows the
  // proposal's request and questions, not the agreed ones.
  const reviewing = fixture("7_building_slices");
  reviewing.change.proposed_revision = {
    ...structuredClone(reviewing.change),
    request_revision: "9".repeat(64),
    prompt: "Also page the incident commander.",
    changed_design_files: ["design/commander.go"],
    ambiguities: asked.change.ambiguities,
  };
  delete reviewing.change.proposed_revision.change_id;
  delete reviewing.change.proposed_revision.status;
  assert.equal(model.cardRevision(reviewing).prompt, reviewing.change.prompt, "the agreed revision on screen");
  reviewing.studio.request_revision = "9".repeat(64);
  reviewing.studio.subject_kind = "proposal";
  assert.equal(model.cardRevision(reviewing).prompt, "Also page the incident commander.");
  assert.equal(model.status(reviewing).kind, "card_questions");

  // The design in the repository has no card.
  const head = fixture("1_empty_welcome");
  assert.equal(model.cardRevision(head), undefined);
});

test("questions of the earlier card format are said above the design, where they are handed to the Architect", () => {
  const questions = [
    { id: "q1", question: "Page the on-call lead?", options: ["Yes", "No"] },
    { id: "q2", question: "Keep approvals for ten minutes?", options: ["Yes", "No"] },
  ];
  // notices draws what the stage says above the views of a subject, with or
  // without a way to reach the Architect.
  const notices = (subject, onAskArchitect) =>
    render("src/studio/stage-notices.tsx", "StageNotices", {
      subject,
      current: model.status(subject),
      revision: {},
      build: { onAskArchitect },
    });
  const listed = (html) => [...html.matchAll(/<li>(.*?)<\/li>/g)].map((item) => textOf(item[1]));
  // A card with nothing in the way has nothing to say above the design.
  const ready = fixture("6_ready_to_agree");
  assert.equal(notices(ready, () => {}), "");
  // With questions and nothing else to say, the notice still shows: they
  // alone keep the change from being agreed.
  const asked = fixture("6_ready_to_agree");
  asked.change.ambiguities = questions;
  const html = notices(asked, () => {});
  assert.match(html, /class="shadcn-alert shadcn-alert-warning studio-notice studio-questions-notice"/);
  assert.match(textOf(html), /^2 questions to turn into decisions\. You answer decisions here; the Architect turns these questions into decisions\./);
  assert.match(html, /<button[^>]* class="[^"]*studio-questions-ask"[^>]*>Ask the Architect to turn them into decisions<\/button>/);
  assert.deepEqual(listed(html), ["Page the on-call lead?", "Keep approvals for ten minutes?"]);
  // One question is "it"; without a way to the Architect, nothing is offered.
  asked.change.ambiguities = questions.slice(0, 1);
  assert.match(notices(asked, () => {}), />Ask the Architect to turn it into decisions</);
  assert.doesNotMatch(notices(asked, undefined), /studio-questions-ask/);
  assert.match(notices(asked, undefined), /studio-questions-notice/);
  // An agreed card keeps its questions for the record: none is said.
  const agreed = fixture("7_building_slices");
  agreed.change.ambiguities = questions;
  assert.doesNotMatch(notices(agreed, () => {}), /studio-questions-notice/);

  // The bar's waiting button says where to ask.
  const reason = (count) =>
    /title="([^"]*)"/.exec(
      render("src/studio/studio-bar.tsx", "PrimaryButton", {
        action: { kind: "agree_and_build", enabled: false },
        current: { kind: "card_questions", count },
        describedBy: "status",
        busy: false,
        quiet: false,
        onPress: () => {},
      })
    )[1];
  assert.equal(
    reason(2),
    "The change still has 2 questions to turn into decisions. Ask the Architect, from the notice above the design or in" +
      " the conversation, to turn them into decisions you can answer here."
  );
  assert.equal(
    reason(1),
    "The change still has 1 question to turn into decisions. Ask the Architect, from the notice above the design or in" +
      " the conversation, to turn it into decisions you can answer here."
  );
});

test("a change's details call a first design the user's request and a later one this change", () => {
  const details = (subject) => render("src/studio/change-details.tsx", "ChangeDetails", { subject });
  const heading = (html) => textOf(/<h3[^>]*>(.*?)<\/h3>/.exec(html)[1]);
  const summary = (html) => textOf(/<p class="studio-details-summary">(.*?)<\/p>/.exec(html)[1]);
  // A first design has nothing before it to compare with.
  const first = fixture("6_ready_to_agree");
  assert.equal(first.studio.compared_with, "none");
  assert.equal(heading(details(first)), "Your request");
  assert.equal(summary(details(first)), first.change.summary);
  assert.doesNotMatch(details(first), /What it changes/);
  // A later change is compared with the commit it started from, or with the
  // revision agreed before it.
  const later = fixture("8_verified_day2_diff");
  assert.equal(later.studio.compared_with, "base_commit");
  assert.equal(heading(details(later)), "This change");
  assert.match(textOf(details(later)), /What it changesCompared with commit /);
  later.studio.compared_with = "confirmed_revision";
  assert.equal(heading(details(later)), "This change");
  // The request in the user's words is left out when it says no more than
  // the summary.
  assert.match(details(first), /<dt>What you asked for<\/dt>/);
  const same = fixture("6_ready_to_agree");
  same.change.prompt = "  " + same.change.summary + "\n";
  assert.doesNotMatch(details(same), /What you asked for/);
  // The design in the repository has no change to detail.
  assert.equal(details(fixture("1_empty_welcome")), "");
});

test("before the first change, the welcome says how far the setup and the draft are", () => {
  const welcome = () => {
    const subject = fixture("1_empty_welcome");
    subject.workspace = structuredClone(STUDIO_FIXTURES["7_building_slices"].workspace);
    subject.workspace.changes = { ...subject.workspace.changes, changes: [], build_queue: [] };
    delete subject.workspace.changes.open_build;
    subject.team.roles = [];
    return subject;
  };
  // Nothing under way.
  assert.equal(model.draftProgress(welcome()), undefined);
  // The setup's phase comes first.
  const setup = welcome();
  setup.workspace.changes.initializing_phase = "Installing the Go toolchain";
  setup.workspace.changes.draft_state = "editing";
  assert.deepEqual(model.draftProgress(setup), {
    label: "Setting up the project",
    detail: "Installing the Go toolchain",
    failed: false,
  });
  // Then the draft's state.
  const drafting = welcome();
  drafting.workspace.changes.draft_state = "evaluating_story";
  assert.equal(model.draftProgress(drafting).label, "Checking the design");
  // A failed check says what the evaluation reported, with its details.
  const failed = welcome();
  failed.workspace.changes.draft_state = "story_failed";
  failed.workspace.storyRefresh = {
    state: "failed",
    message: "The flow alert_to_rollback names an unknown step.",
    diagnostic: "design/stories/incidents.go:12: unknown step rollback",
    draft_folder: ".highbay-draft",
    stories: [],
    diagnostics: [],
  };
  assert.deepEqual(model.draftProgress(failed), {
    label: "Adjusting the design",
    detail: "The flow alert_to_rollback names an unknown step.",
    failed: true,
    diagnostic: "design/stories/incidents.go:12: unknown step rollback",
  });
  // Without the evaluation, a failed check still says who resolves it.
  failed.workspace.storyRefresh = null;
  assert.deepEqual(model.draftProgress(failed), {
    label: "Adjusting the design",
    detail: "The Architect is resolving what the design check found.",
    failed: true,
  });
  // With nothing else known, the Architect at work.
  const working = welcome();
  working.workspace = null;
  working.team.roles = [{ ...STUDIO_FIXTURES["7_building_slices"].team.roles[0], role: "guide", state: "working" }];
  assert.equal(model.draftProgress(working).label, "Architect working");
});

test("a question about the system's diagram names its target by key", () => {
  const gestures = load("src/studio/gestures.ts");
  assert.deepEqual(gestures.askAboutDiagram("container", "intake", "the service “Intake” (intake)", "Why two queues?"), {
    targetKind: "container",
    targetKey: "intake",
    gesture: "ask_architect",
    text: "About the service “Intake” (intake): Why two queues?",
  });
});

test("a build under way says when it cannot go on by itself", () => {
  // Fixture 7 builds three services; its Tester's tests were accepted.
  const building = () => fixture("7_building_slices");
  assert.equal(model.buildSetup(building()), undefined);

  // No Builder on the team: the setup did not finish.
  const noBuilder = building();
  noBuilder.team.roles = noBuilder.team.roles.filter((role) => role.role !== "builder");
  assert.equal(model.buildSetup(noBuilder), "incomplete");

  // No Tester on the team of a build that uses the Tester's tests: the setup
  // did not finish, even once the tests were accepted.
  const noTester = building();
  noTester.team.roles = noTester.team.roles.filter((role) => role.role !== "test_writer");
  assert.equal(model.buildSetup(noTester), "incomplete");
  noTester.build.build.test_writer.tests = { state: "assigned" };
  assert.equal(model.buildSetup(noTester), "incomplete");
  // A build that uses no tests of the Tester's needs none.
  noTester.build.build.test_writer.tests = { state: "not_used" };
  assert.equal(model.buildSetup(noTester), undefined);

  // One Builder ended: the agents must be started again.
  const ended = building();
  ended.team.roles.find((role) => role.role === "builder").state = "ended";
  assert.equal(model.buildSetup(ended), "stopped");
  for (const state of ["not_started", "error"]) {
    const idle = building();
    idle.team.roles.find((role) => role.role === "builder").state = state;
    assert.equal(model.buildSetup(idle), "stopped", state);
  }

  // A Tester that stopped matters only while it still owes tests.
  const testerEnded = building();
  testerEnded.team.roles.find((role) => role.role === "test_writer").state = "ended";
  assert.equal(model.buildSetup(testerEnded), undefined);
  testerEnded.build.build.test_writer.tests = { state: "reported" };
  assert.equal(model.buildSetup(testerEnded), "stopped");

  // Only a build under way can be stuck.
  const passed = fixture("8_verified_day2_diff");
  passed.team.roles = [];
  assert.equal(model.buildSetup(passed), undefined);
});

test("a passed build of a revision no longer in force is the earlier revision's, not ready to merge", () => {
  // The user adopted a newer revision while the build of the earlier one
  // was open: that build can no longer be approved or merged.
  const { workspace } = fixture("8_verified_day2_diff");
  const earlier = structuredClone(workspace.openBuild);
  earlier.build.in_force = false;
  const groups = changesModel.changeGroups(workspace.changes, earlier);
  assert.deepEqual([groups.building?.passed, groups.building?.earlier], [true, true]);
  assert.equal(changesModel.changeGroups(workspace.changes, workspace.openBuild).building?.earlier, false);

  // On the change, the open build of the earlier revision is the one that
  // holds the queue, while it builds or once it passed.
  const subject = fixture("8_verified_day2_diff");
  assert.equal(model.earlierBuild(subject), undefined);
  subject.build.build.in_force = false;
  assert.equal(model.earlierBuild(subject)?.started_at, subject.build.build.started_at);
  subject.build.build.taking = { state: "building" };
  assert.equal(model.earlierBuild(subject)?.started_at, subject.build.build.started_at);
  // A stopped or merged build of the earlier revision holds nothing.
  subject.build.build.taking = { state: "dropped", kept_branches: [] };
  assert.equal(model.earlierBuild(subject), undefined);
  subject.build.build.taking = { state: "merged" };
  assert.equal(model.earlierBuild(subject), undefined);
});

test("the open build waits to be merged once it passed, and only that build", () => {
  const { workspace } = fixture("8_verified_day2_diff");
  const passed = changesModel.changeGroups(workspace.changes, workspace.openBuild);
  assert.deepEqual([passed.building?.changeId, passed.building?.passed], ["chg-day2-span-filter", true]);
  // Without the open build's state, the page cannot say it passed.
  assert.equal(changesModel.changeGroups(workspace.changes, null).building?.passed, false);
  // A build of the same change started again is not the build that passed.
  const restarted = structuredClone(workspace.openBuild);
  restarted.build.started_at = "2026-11-30T01:00:00Z";
  assert.equal(changesModel.changeGroups(workspace.changes, restarted).building?.passed, false);
  // Nor is another change's build.
  const other = structuredClone(workspace.openBuild);
  other.change_id = "chg-status-page";
  assert.equal(changesModel.changeGroups(workspace.changes, other).building?.passed, false);
});

test("the evidence lists the change's runs and says when reading again may help", () => {
  const verified = fixture("8_verified_day2_diff");
  const runs = evidence.runsOf(verified);
  assert.deepEqual(runs.map((run) => run.run_id), [verified.workspace.verification.run_id]);
  // Another change's list is not this change's.
  const elsewhere = fixture("8_verified_day2_diff");
  elsewhere.workspace.runs.change_id = "chg-status-page";
  assert.deepEqual(evidence.runsOf(elsewhere), []);
  const missing = fixture("8_verified_day2_diff");
  missing.workspace.runs = null;
  assert.deepEqual(evidence.runsOf(missing), []);

  // A run in a few words.
  const run = structuredClone(runs[0]);
  assert.equal(evidence.runLabel(run), "Passed · " + run.accepted_at);
  run.inputs_current = false;
  assert.equal(evidence.runLabel(run), "Passed · " + run.accepted_at + " · outdated");
  run.state = { type: "not_completed", value: { kind: "interrupted", stage: "suite", summary: "stopped" } };
  assert.equal(evidence.runLabel(run), "Did not complete · " + run.accepted_at + " · outdated");

  // The approval on record needs no second read.
  assert.equal(evidence.mayChangeOnRead(verified), false);
  // Before approval: a review not loaded, or one whose approval is blocked,
  // may change on a second read; one ready to approve does not.
  const unapproved = () => {
    const subject = fixture("8_verified_day2_diff");
    delete subject.change.approval;
    return subject;
  };
  const notLoaded = unapproved();
  notLoaded.workspace.verification = null;
  assert.equal(evidence.mayChangeOnRead(notLoaded), true);
  const blocked = unapproved();
  blocked.workspace.verification.review.approval = { state: "blocked", reason: "the binaries changed" };
  assert.equal(evidence.mayChangeOnRead(blocked), true);
  const available = unapproved();
  available.workspace.verification.review.approval = { state: "available" };
  assert.equal(evidence.mayChangeOnRead(available), false);
  // A saved approval that could not be verified on this read offers Check again
  // even when subject.build has no passed open build (where available above was false).
  const unverifiedSaved = structuredClone(available);
  unverifiedSaved.build = { state: "none" };
  assert.equal(evidence.mayChangeOnRead(unverifiedSaved), false);
  unverifiedSaved.change.unverified_approval = {
    approval: structuredClone(verified.change.approval),
    reason: "Saved approval could not be verified.",
  };
  assert.equal(evidence.mayChangeOnRead(unverifiedSaved), true);
});

test("a failed run is handed to the Architect by its counts only", () => {
  const run = structuredClone(fixture("8_verified_day2_diff").workspace.runs.runs[0]);
  assert.equal(evidence.fixRequest(run), undefined, "a passed run needs no fix");
  const report = run.state.value.report;
  report.passed = false;
  report.counts = { ...report.counts, required: 4, passed: 1 };
  const words = evidence.fixRequest(run);
  assert.equal(
    words,
    "The verification run " + run.run_id + " failed: 3 of 4 required scenarios did not pass. Please help fix the change."
  );
  for (const scenario of report.scenarios) {
    assert.ok(!words.includes(scenario.id), "a holdout scenario reached the Architect: " + scenario.id);
  }
  report.suite_failed = true;
  assert.match(evidence.fixRequest(run), /the test suite itself failed/);
});
