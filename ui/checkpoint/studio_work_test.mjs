// These tests check what the Studio offers to move work forward once the
// design is in view: what gets an agreed change's build going and what
// stops a build under way, what keeps a change from being agreed, what the
// panel under the flow lists of what awaits the user and what the Team rail
// says of the Skeptic's review, how far the first draft is before any change
// exists, the open build that waits to be merged, the verification runs of a
// change and what the Architect is told of a failed one, and the questions
// asked on the system's diagram.
// They run the TypeScript modules of src/studio as the page bundles them.
import assert from "node:assert/strict";
import test from "node:test";
import { STUDIO_FIXTURES, fixture, load, render, textOf } from "./testing/studio_modules.mjs";

const model = load("src/studio/studio-model.ts");
const changesModel = load("src/studio/changes-model.ts");
const evidence = load("src/studio/evidence-model.ts");
const needs = load("src/studio/needs-you-model.ts");

// twoFlows returns the open-decisions fixture with a second flow that holds
// a decision of its own, open as the first one is, and the server's verdict
// on both.
function twoFlows() {
  const subject = fixture("4_open_decisions_skeptic");
  const second = structuredClone(subject.studio.flows[0]);
  second.key = "second_flow";
  second.title = "Second flow";
  second.decisions = [{ ...structuredClone(second.decisions[0]), key: "second_gate", flow_key: "second_flow", prompt: "Who pages the lead?" }];
  delete second.decisions[0].addresses_finding_id;
  subject.studio.flows.push(second);
  subject.studio.decisions.push(structuredClone(second.decisions[0]));
  subject.studio.agreement.blockers.push({ kind: "decision", target_key: "second_gate", message: "Answer second_gate" });
  return subject;
}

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

test("a change's details call a first design the user's request and a later one this change, and count its changes", () => {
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
  // The row of what it changes says how many, as the bar's change switcher
  // counts them, and against what; with nothing changed, it says so.
  const counted = (subject) => [...details(subject).matchAll(/<p class="studio-overview-note">(.*?)<\/p>/g)].map((note) => textOf(note[1]));
  const commit = later.studio.base_commit.slice(0, 7);
  assert.deepEqual(counted(later), ["7 changes, compared with commit " + commit + "."]);
  const one = fixture("8_verified_day2_diff");
  one.studio.changes = one.studio.changes.filter((item) => item.kind === "relationship");
  assert.deepEqual(counted(one), ["1 change, compared with commit " + commit + "."]);
  const nothing = fixture("8_verified_day2_diff");
  nothing.studio.changes = [];
  assert.deepEqual(counted(nothing), ["Compared with commit " + commit + ".", "Nothing in the system changes."]);
  later.studio.compared_with = "confirmed_revision";
  assert.equal(heading(details(later)), "This change");
  assert.deepEqual(counted(later), ["7 changes, compared with the revision agreed before it."]);
  // The request in the user's words is left out when it says no more than
  // the summary.
  assert.match(details(first), /<dt>What you asked for<\/dt>/);
  const same = fixture("6_ready_to_agree");
  same.change.prompt = "  " + same.change.summary + "\n";
  assert.doesNotMatch(details(same), /What you asked for/);
  // The design in the repository has no change to detail.
  assert.equal(details(fixture("1_empty_welcome")), "");
});

test("a later change says how many changes it makes, in the bar and on Flows when it leaves the flows alone", () => {
  const marks = load("src/studio/change-marks.ts");
  const details = load("src/studio/change-details.tsx");
  // A first design is compared with nothing: the switcher counts nothing.
  const first = fixture("6_ready_to_agree");
  assert.equal(marks.changeCount(first.studio), 0);
  assert.deepEqual(details.switcherWords(first), {
    label: "Correlate alert webhooks with parallel…",
    count: undefined,
    name: "Changes. Your request: " + first.change.summary,
    title: first.change.summary,
  });
  // A later change is counted as its details list it: a service and the
  // container it runs, changed alike, once.
  const later = fixture("8_verified_day2_diff");
  assert.equal(later.studio.changes.length, 9);
  assert.equal(marks.changeCount(later.studio), 7);
  assert.equal(marks.changeCount(later.studio), marks.changeLines(later.studio).length);
  assert.deepEqual(details.switcherWords(later), {
    label: "Filter bounded error spans by suspect release…",
    count: "7 changes",
    name: "Changes. This change: " + later.change.summary + " (7 changes to the design)",
    title: later.change.summary + " (7 changes to the design)",
  });
  // The design in the repository has no change to name.
  assert.deepEqual(details.switcherWords(fixture("1_empty_welcome")), {
    label: "Changes",
    count: undefined,
    name: "Changes",
    title: undefined,
  });

  // Flows, on a change that leaves the flows alone, says how many changes
  // it makes and leads to them, and to the diagram.
  const flows = (subject) =>
    render("src/studio/flows-view.tsx", "FlowsView", {
      studio: subject.studio,
      flowKey: undefined,
      onChooseFlow: () => {},
      walk: null,
      onWalk: () => {},
      marks: new Map(),
      asked: new Map(),
      onAsked: () => {},
      decisionsRequest: { nonce: 0 },
      onGo: () => {},
      onShowChange: () => {},
    });
  const said = (subject) => {
    const line = /<p class="studio-flows-untouched" role="note">(.*?)<\/p>/.exec(flows(subject));
    return line === null ? undefined : [textOf(line[1].replace(/<button.*$/, "")), [...line[1].matchAll(/<button[^>]*>(.*?)<\/button>/g)].map((button) => textOf(button[1]))];
  };
  assert.deepEqual(said(later), [
    "This change does not alter the flows. It makes 7 changes to the design.",
    ["See the 7 changes", "Show them on the diagram"],
  ]);
  // One change, which the diagram draws.
  const one = fixture("8_verified_day2_diff");
  one.studio.changes = one.studio.changes.filter((item) => item.kind === "relationship");
  assert.equal(marks.changeCount(one.studio), 1);
  assert.deepEqual(details.switcherWords(one).count, "1 change");
  assert.deepEqual(said(one), [
    "This change does not alter the flows. It makes 1 change to the design.",
    ["See the change", "Show it on the diagram"],
  ]);
  // A first design has no such line.
  assert.equal(said(first), undefined);

  // Where the stage scrolls as one, the line that leads to the panel names
  // the next thing to do, without the count the bar shows.
  const jump = (subject) => textOf(/<button type="button" class="studio-queue-jump">(.*?)<\/button>/.exec(flows(subject))?.[1] ?? "");
  assert.equal(jump(fixture("4_open_decisions_skeptic")), "Answer the next decision ↓");
  const notes = fixture("4_open_decisions_skeptic");
  notes.studio.agreement.blockers = notes.studio.agreement.blockers.filter((blocker) => blocker.kind !== "decision");
  assert.equal(model.decisionsLeft(notes.studio), 1);
  assert.equal(jump(notes), "Decide the next review note ↓");
  assert.equal(jump(fixture("6_ready_to_agree")), "");
});

test("the panel under the flow lists every decision by flow and every review note once, and counts what the bar counts", () => {
  // Whatever the fixture, the open items are what the bar counts.
  for (const [name, subject] of Object.entries(STUDIO_FIXTURES)) {
    assert.equal(needs.needsYou(subject.studio).open, model.decisionsLeft(subject.studio), name);
  }

  // Fixture 4: one open decision, which addresses the review note that
  // blocks agreement. The note shows inside the decision and nowhere else;
  // the note the Skeptic only recorded is listed for the record.
  const open = fixture("4_open_decisions_skeptic");
  const queue = needs.needsYou(open.studio);
  assert.deepEqual(
    queue.groups.map((group) => [group.flow.key, group.items.map((item) => [item.id, item.open])]),
    [["auto_triage_and_rollback", [["decision:auto_triage_and_rollback/rollback_gate", true]]]]
  );
  assert.deepEqual(queue.notes, []);
  assert.deepEqual(
    queue.others.map((other) => [other.note.id, other.state, other.awaiting]),
    [["finding_02", "Noted by the Skeptic", false]]
  );
  assert.equal(queue.open, 1);

  // Decisions follow the design's order, flow by flow, and the review notes
  // that await the user by themselves come after them, in the server's
  // order. The bar leads to the first open decision of the first flow; once
  // it is answered, the panel moves on to the next open item, from the start
  // again once past the end.
  const both = twoFlows();
  const alone = both.studio.skeptic_findings.find((finding) => finding.id === "finding_02");
  alone.status = "needs_decision";
  both.studio.agreement.blockers.push({ kind: "review_note", target_key: "finding_02", message: "Resolve finding_02" });
  const listed = needs.needsYou(both.studio);
  const ids = needs.queueItems(listed).map((item) => item.id);
  assert.deepEqual(ids, [
    "decision:auto_triage_and_rollback/rollback_gate",
    "decision:second_flow/second_gate",
    "note:finding_02",
  ]);
  assert.equal(listed.open, 3);
  assert.equal(listed.open, model.decisionsLeft(both.studio));
  assert.equal(needs.firstOpen(listed).id, ids[0]);
  assert.equal(needs.nextOpen(listed, ids[0]).id, ids[1]);
  assert.equal(needs.nextOpen(listed, ids[2]).id, ids[0], "from the start again");
  // With no decision open, a note the server still counts awaits the user
  // by itself, and the bar leads to the first review note.
  both.studio.agreement.blockers = both.studio.agreement.blockers.filter((blocker) => blocker.kind !== "decision");
  const notesOnly = needs.needsYou(both.studio);
  assert.deepEqual(notesOnly.notes.map((item) => item.id), ["note:finding_01", "note:finding_02"]);
  // A note whose target is a step names that step, in its flow.
  assert.deepEqual(notesOnly.notes[0].step, { flowKey: "auto_triage_and_rollback", stepKey: "execute_rollback" });
  assert.equal(needs.firstOpen(notesOnly).id, "note:finding_01");
  assert.equal(notesOnly.open, model.decisionsLeft(both.studio));
  // With nothing else open, answering the last item leads back to the list.
  both.studio.agreement.blockers = both.studio.agreement.blockers.filter((blocker) => blocker.target_key !== "finding_02");
  assert.equal(needs.nextOpen(needs.needsYou(both.studio), "note:finding_01"), undefined);
});

test("a review note the panel lists for the record says where it stands", () => {
  const states = (subject) =>
    Object.fromEntries(needs.needsYou(subject.studio).others.map((other) => [other.note.id, [other.state, other.awaiting]]));
  // Ready: the decision that addressed the note is answered.
  const ready = fixture("6_ready_to_agree");
  const prompt = ready.studio.decisions[0].prompt;
  assert.deepEqual(states(ready).finding_01, ["Settled by the decision: " + prompt, false]);
  // Agreed with the decision unanswered: the note waits, though the agreed
  // change has no verdict that counts it, for the next proposed revision,
  // where the decision can be answered.
  const agreed = fixture("7_building_slices");
  agreed.studio.decision_answers = [];
  assert.deepEqual(states(agreed).finding_01, ["Waits for the next proposed revision", true]);
  // On a proposal, a note whose decision is not settled and not open (the
  // Architect is updating the design for its answer) waits for it.
  const updating = fixture("6_ready_to_agree");
  updating.studio.decision_answers[0].status = "pending_architect";
  assert.deepEqual(states(updating).finding_01, ["Awaiting the decision: " + prompt, false]);
  // No decision addresses it: on an agreed change it waits for the next
  // proposed revision too; on a proposal whose verdict does not count it, it
  // is not needed for agreement; dismissed, it says why; a note whose target
  // changed since the review says so.
  const unlinked = (subject) => {
    for (const decision of subject.studio.decisions) {
      delete decision.addresses_finding_id;
    }
    for (const flow of subject.studio.flows) {
      for (const decision of flow.decisions) {
        delete decision.addresses_finding_id;
      }
    }
    delete subject.studio.skeptic_findings[0].addressed_by_decision_key;
    return subject;
  };
  assert.deepEqual(states(unlinked(fixture("7_building_slices"))).finding_01, ["Waits for the next proposed revision", true]);
  const proposal = unlinked(fixture("6_ready_to_agree"));
  assert.deepEqual(states(proposal).finding_01, ["Not needed for agreement", false]);
  proposal.studio.skeptic_findings[0].stale_target = true;
  assert.deepEqual(states(proposal).finding_01, ["Not needed for agreement · the design changed since the review", false]);
  proposal.studio.skeptic_findings[0].dismissed_reason = "The deploy controller has its own gate";
  assert.equal(states(proposal).finding_01[0], "Dismissed: The deploy controller has its own gate · the design changed since the review");
});

test("the Team rail says where the Skeptic's review stands and opens what its words name", () => {
  const line = (subject, status) => {
    subject.studio.skeptic_status = status;
    return needs.reviewLine(subject.studio);
  };
  for (const status of ["pending", "running"]) {
    assert.deepEqual(line(fixture("2_first_frame_story"), status), { words: "Review in progress", target: undefined }, status);
  }
  // Finished, with a note that blocks agreement only through the open
  // decision that addresses it: the line says the note is on that decision,
  // which the panel lists, and opens it.
  for (const status of ["reviewed", "same_model_family"]) {
    assert.deepEqual(
      line(fixture("4_open_decisions_skeptic"), status),
      {
        words: "Review finished · 1 review note is on an open decision",
        target: { kind: "decision", id: "decision:auto_triage_and_rollback/rollback_gate" },
      },
      status
    );
  }
  // Two notes, each on the open decision of its flow: the first of them.
  const inside = twoFlows();
  const onSecond = inside.studio.skeptic_findings.find((finding) => finding.id === "finding_02");
  onSecond.status = "needs_decision";
  onSecond.addressed_by_decision_key = "second_gate";
  inside.studio.agreement.blockers.push({ kind: "review_note", target_key: "finding_02", message: "Resolve finding_02" });
  assert.deepEqual(line(inside, "reviewed"), {
    words: "Review finished · 2 review notes are on open decisions",
    target: { kind: "decision", id: "decision:auto_triage_and_rollback/rollback_gate" },
  });
  // The decision that carries the note, not the first open one.
  const later = twoFlows();
  for (const decision of [...later.studio.decisions, ...later.studio.flows.flatMap((flow) => flow.decisions)]) {
    decision.addresses_finding_id = decision.key === "second_gate" ? "finding_01" : undefined;
  }
  later.studio.skeptic_findings[0].addressed_by_decision_key = "second_gate";
  assert.deepEqual(line(later, "reviewed"), {
    words: "Review finished · 1 review note is on an open decision",
    target: { kind: "decision", id: "decision:second_flow/second_gate" },
  });
  // A note no open decision addresses is a row of its own, which the bar
  // counts: the line counts those first, as many as the panel lists, and
  // opens the first, also beside a decision that carries a note.
  const alone = twoFlows();
  alone.studio.skeptic_findings.find((finding) => finding.id === "finding_02").status = "needs_decision";
  alone.studio.agreement.blockers.push({ kind: "review_note", target_key: "finding_02", message: "Resolve finding_02" });
  assert.equal(model.unsettledReviewNotes(alone.studio).length, 1);
  assert.deepEqual(line(alone, "reviewed"), {
    words: "Review finished · 1 review note needs your decision",
    target: { kind: "note", id: "note:finding_02" },
  });
  alone.studio.agreement.blockers = alone.studio.agreement.blockers.filter((blocker) => blocker.kind !== "decision");
  assert.equal(model.unsettledReviewNotes(alone.studio).length, 2);
  assert.deepEqual(line(alone, "reviewed"), {
    words: "Review finished · 2 review notes need your decision",
    target: { kind: "note", id: "note:finding_01" },
  });
  // Finished with nothing left on a proposal: the notes are counted, and
  // lead nowhere.
  assert.deepEqual(line(fixture("6_ready_to_agree"), "reviewed"), {
    words: "Review finished · nothing needs your decision · 2 notes",
    target: undefined,
  });
  const none = fixture("6_ready_to_agree");
  none.studio.skeptic_findings = [];
  assert.equal(line(none, "reviewed").words, "Review finished · nothing needs your decision");
  // On an agreed change, being built or merged, a finished review with
  // nothing left has no line; a note that landed after agreement and that
  // nothing settled waits for the next proposed revision, among the notes
  // the panel lists for the record, which the line opens.
  assert.equal(line(fixture("7_building_slices"), "reviewed"), undefined);
  assert.equal(line(fixture("8_verified_day2_diff"), "same_model_family"), undefined);
  const agreed = fixture("7_building_slices");
  agreed.studio.decision_answers = [];
  assert.deepEqual(line(agreed, "reviewed"), {
    words: "Review finished · 1 review note waits for the next proposed revision",
    target: { kind: "others" },
  });
  const unlinked = agreed.studio.skeptic_findings.find((finding) => finding.id === "finding_02");
  unlinked.status = "needs_decision";
  assert.deepEqual(line(agreed, "reviewed"), {
    words: "Review finished · 2 review notes wait for the next proposed revision",
    target: { kind: "others" },
  });
  assert.deepEqual(line(fixture("7_building_slices"), "waived_while_running"), {
    words: "Review skipped: you agreed without it",
    target: undefined,
  });
  assert.deepEqual(line(fixture("8_verified_day2_diff"), "did_not_run"), {
    words: "No review ran for this revision",
    target: undefined,
  });

  // The rail draws the line under the team, as a button only when it leads,
  // and only for a change, while it matters.
  const panel = (subject, onShowReview) =>
    render("src/studio/studio-team.tsx", "TeamPanel", { subject, terminalsOnly: false, onShowReview });
  const leading = panel(fixture("4_open_decisions_skeptic"), () => {});
  assert.match(leading, /<p class="studio-review-line" data-review="reviewed"><button type="button" class="studio-review-link">/);
  assert.match(textOf(leading), /Review finished · 1 review note is on an open decision →$/);
  assert.doesNotMatch(panel(fixture("6_ready_to_agree"), () => {}), /studio-review-link/);
  assert.doesNotMatch(panel(fixture("1_empty_welcome"), () => {}), /studio-review-line/);
  assert.doesNotMatch(panel(fixture("8_verified_day2_diff"), () => {}), /studio-review-line/);
  assert.doesNotMatch(leading, /Checks/);
});

test("the panel's Previous and Next step through the open items, counted as the bar counts them", () => {
  // Two flows with an open decision each, a review note no decision
  // addresses, and a decision of the first flow already decided.
  const subject = twoFlows();
  const alone = subject.studio.skeptic_findings.find((finding) => finding.id === "finding_02");
  alone.status = "needs_decision";
  subject.studio.agreement.blockers.push({ kind: "review_note", target_key: "finding_02", message: "Resolve finding_02" });
  const decided = {
    ...structuredClone(subject.studio.flows[0].decisions[0]),
    key: "rollback_window",
    prompt: "How old may a canary be to roll back by itself?",
  };
  delete decided.addresses_finding_id;
  subject.studio.flows[0].decisions.push(decided);
  subject.studio.decisions.push(structuredClone(decided));
  subject.studio.decision_answers.push({
    decision_key: "rollback_window",
    answer: decided.options[0].label,
    seen_revision: "2".repeat(64),
    status: "confirmed",
  });
  const queue = needs.needsYou(subject.studio);
  const items = Object.fromEntries(needs.queueItems(queue).map((item) => [item.id, item]));
  const shown = (id) => {
    const paged = needs.pager(queue, items[id]);
    return [paged.place === undefined ? "" : paged.place.at + " of " + paged.place.of, paged.previous?.id, paged.next?.id];
  };
  const first = "decision:auto_triage_and_rollback/rollback_gate";
  const window = "decision:auto_triage_and_rollback/rollback_window";
  const second = "decision:second_flow/second_gate";
  const note = "note:finding_02";
  assert.deepEqual(Object.keys(items), [first, window, second, note]);
  assert.equal(model.decisionsLeft(subject.studio), 3);
  // An open item stands among the open items only, as many as the bar
  // counts, and steps past the decided one; at either end there is nothing.
  assert.deepEqual(shown(first), ["1 of 3", undefined, second]);
  assert.deepEqual(shown(second), ["2 of 3", first, note]);
  assert.deepEqual(shown(note), ["3 of 3", second, undefined]);
  // The decided decision has no place, and steps through every item.
  assert.deepEqual(shown(window), ["", first, second]);
  // Each item names the step it is about, which the canvas shows while it
  // is open: a decision's own step; none for a note about a service.
  assert.deepEqual(items[first].step, { flowKey: "auto_triage_and_rollback", stepKey: "execute_rollback" });
  assert.equal(alone.target_key, "intake");
  assert.equal(items[note].step, undefined);
});

test("a decision shows where the review note it addresses stands, and offers to dismiss it while it blocks a proposal", () => {
  const note = (subject) => subject.studio.skeptic_findings.find((finding) => finding.id === "finding_01");
  // Fixture 4: on a proposal, the server counts the note the open decision
  // addresses among what keeps the change from being agreed to.
  const blocking = fixture("4_open_decisions_skeptic");
  assert.equal(needs.linkedNoteDismissable(blocking.studio, note(blocking)), true);
  // An agreed change takes no dismissal.
  const agreed = fixture("4_open_decisions_skeptic");
  agreed.studio.subject_kind = "confirmed";
  delete agreed.studio.agreement;
  assert.equal(needs.linkedNoteDismissable(agreed.studio, note(agreed)), false);
  // A note the server no longer counts, dismissed or with its target changed
  // since the review, takes none either.
  const counted = (subject) => {
    subject.studio.agreement.blockers = subject.studio.agreement.blockers.filter((blocker) => blocker.kind !== "review_note");
    return subject;
  };
  const dismissed = counted(fixture("4_open_decisions_skeptic"));
  note(dismissed).dismissed_reason = "Already handled by the responder procedure.";
  assert.equal(needs.linkedNoteDismissable(dismissed.studio, note(dismissed)), false);
  const stale = counted(fixture("4_open_decisions_skeptic"));
  note(stale).stale_target = true;
  assert.equal(needs.linkedNoteDismissable(stale.studio, note(stale)), false);

  // Where the note stands, in the words the notes listed for the record use:
  // dismissed with its reason, changed since the review, both, or nothing
  // while it stands as the Skeptic wrote it.
  assert.equal(needs.linkedNoteState(note(dismissed)), "Dismissed: Already handled by the responder procedure.");
  assert.equal(needs.linkedNoteState(note(stale)), "the design changed since the review");
  note(stale).dismissed_reason = "Already handled by the responder procedure.";
  assert.equal(
    needs.linkedNoteState(note(stale)),
    "Dismissed: Already handled by the responder procedure. · the design changed since the review"
  );
  assert.equal(needs.linkedNoteState(note(blocking)), "");

  // The decision draws them under what the Skeptic found: the dismissal
  // while the note blocks, given a way to dismiss; the words once it is
  // dismissed.
  const decision = (subject, onDismissFinding) =>
    render("src/studio/decision-panel.tsx", "DecisionPanel", {
      decision: subject.studio.flows[0].decisions[0],
      studio: subject.studio,
      onAnswer: () => {},
      onDismissFinding,
    });
  const offered = decision(blocking, () => {});
  assert.match(offered, /<strong>Skeptic:<\/strong>[^<]*<\/p><div class="studio-decision-note-dismiss"><button[^>]*class="[^"]*studio-note-dismiss"[^>]*>Dismiss with reason<\/button>/);
  assert.doesNotMatch(offered, /studio-decision-note-state/);
  assert.doesNotMatch(decision(blocking, undefined), /studio-note-dismiss/);
  assert.doesNotMatch(decision(agreed, () => {}), /studio-note-dismiss/);
  const said = decision(dismissed, () => {});
  assert.match(said, /<p class="studio-decision-note-state">Dismissed: Already handled by the responder procedure\.<\/p>/);
  assert.doesNotMatch(said, /studio-note-dismiss/);
});

test("an answer or a dismissal moves the panel on only while it still shows the item it was given on", () => {
  // Two flows with an open decision each, and a review note no decision
  // addresses.
  const subject = twoFlows();
  subject.studio.skeptic_findings.find((finding) => finding.id === "finding_02").status = "needs_decision";
  subject.studio.agreement.blockers.push({ kind: "review_note", target_key: "finding_02", message: "Resolve finding_02" });
  const queue = needs.needsYou(subject.studio);
  const first = "decision:auto_triage_and_rollback/rollback_gate";
  const second = "decision:second_flow/second_gate";
  const note = "note:finding_02";
  const after = (askedOn, now) => {
    const decided = needs.afterReply(askedOn, now, queue);
    return decided.kind === "item" ? decided.item.id : decided.kind;
  };
  // Still on the item answered: the next open item.
  assert.equal(after(first, { expanded: true, id: first }), second);
  assert.equal(after(note, { expanded: true, id: note }), first, "from the start again");
  // Moved to another item, back to the list, or the panel closed while the
  // reply was pending: the panel stays where the user is.
  assert.equal(after(first, { expanded: true, id: note }), "stay");
  assert.equal(after(first, { expanded: true, id: undefined }), "stay");
  assert.equal(after(first, { expanded: false, id: first }), "stay");
  // A note the reply took off the list, the user still on it: the first
  // open item.
  subject.studio.agreement.blockers = subject.studio.agreement.blockers.filter((blocker) => blocker.target_key !== "finding_02");
  const without = needs.needsYou(subject.studio);
  assert.equal(needs.afterReply(note, { expanded: true, id: note }, without).item.id, first);
  // Nothing else open: the list.
  const last = fixture("4_open_decisions_skeptic");
  assert.equal(needs.afterReply(first, { expanded: true, id: first }, needs.needsYou(last.studio)).kind, "list");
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
