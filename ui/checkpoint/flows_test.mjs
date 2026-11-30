// These tests check where the Flows canvas places the steps of a flow, and
// what editing a flow may and may not move. They run the TypeScript module
// of src/layout as the page bundles it.
import assert from "node:assert/strict";
import path from "node:path";
import test from "node:test";
import vm from "node:vm";
import { createRequire } from "node:module";
import { fileURLToPath } from "node:url";
import { buildSync } from "esbuild";

const dirname = path.dirname(fileURLToPath(import.meta.url));

// load bundles one TypeScript entry of the page with everything it imports
// and returns its exports.
function load(entry) {
  const bundle = buildSync({
    entryPoints: [path.join(dirname, entry)],
    bundle: true,
    write: false,
    platform: "node",
    format: "cjs",
    target: ["node20"],
  });
  const module = { exports: {} };
  const wrapper = vm.runInThisContext(
    "(function (exports, require, module) {" + bundle.outputFiles[0].text + "\n})",
    { filename: entry }
  );
  wrapper(module.exports, createRequire(import.meta.url), module);
  return module.exports;
}

const layout = load("src/layout/flows-layout.ts");
const walk = load("src/studio/step-through.ts");
const decisions = load("src/studio/decisions.ts");
const gestures = load("src/studio/gestures.ts");
const steps = load("src/studio/steps.ts");
const system = load("src/studio/system-model.ts");
const docs = load("src/studio/doc-refs.ts");
const previews = load("src/studio/option-preview.ts");
const { STUDIO_FIXTURES } = load("src/fixtures/index.ts");

// incident returns the steps, areas and services of the incident flow of the
// fixtures, as copies a test may change.
function incident() {
  const studio = structuredClone(STUDIO_FIXTURES["6_ready_to_agree"].studio);
  return {
    steps: studio.flows[0].steps,
    areas: studio.areas,
    containers: studio.service_contracts.map((contract) => contract.container_key ?? contract.service_key),
  };
}

// place lays the flow out and returns its cards by step key.
function place({ steps, areas, containers }) {
  const result = layout.layoutFlow(steps, areas, containers);
  return { result, cards: new Map(result.cards.map((card) => [card.key, card])) };
}

// inBand returns where the card sits from the top of its band.
function inBand(result, card) {
  return card.y - result.bands.find((band) => band.key === card.band).y;
}

test("a step sits one column after the last step it follows, in the lane of its area", () => {
  const { result, cards } = place(incident());
  const where = (key) => {
    const card = cards.get(key);
    return [card.column, card.band, card.lane, card.row];
  };
  assert.deepEqual(where("webhook_arrives"), [0, "intake", "alert_ingestion", 0]);
  assert.deepEqual(where("incident_opened"), [1, "intake", "alert_ingestion", 0]);
  assert.deepEqual(where("jobs_dispatched"), [2, "correlator", "signal_correlation", 0]);
  // Two workers follow the same step: one column, one above the other.
  assert.deepEqual(where("diff_deploy_worker"), [3, "correlator", "signal_correlation", 0]);
  assert.deepEqual(where("scan_traces_worker"), [3, "correlator", "signal_correlation", 1]);
  // The step that follows both waits for the later of the two.
  assert.deepEqual(where("bundle_published"), [4, "correlator", "signal_correlation", 0]);
  assert.deepEqual(where("agent_triages"), [5, "commander", "autonomous_mitigation", 0]);
  // The outcome and the branch that replaces it follow the same step.
  assert.deepEqual(where("execute_rollback"), [6, "commander", "autonomous_mitigation", 0]);
  assert.deepEqual(where("rollback_rejected"), [6, "commander", "autonomous_mitigation", 1]);

  // Bands from top to bottom: the services as listed. Every step has an
  // area, so there is no Unassigned band.
  assert.deepEqual(result.bands.map((band) => band.key), ["intake", "correlator", "commander"]);
  assert.deepEqual(result.lanes.map((lane) => [lane.band, lane.key]), [
    ["intake", "alert_ingestion"],
    ["correlator", "signal_correlation"],
    ["commander", "autonomous_mitigation"],
  ]);
  // A lane is as high as the most steps it holds in one column.
  const lane = (key) => result.lanes.find((item) => item.key === key).height;
  assert.equal(lane("alert_ingestion"), 2 * layout.LANE_PADDING + layout.CARD_HEIGHT);
  assert.equal(lane("signal_correlation"), 2 * layout.LANE_PADDING + 2 * layout.CARD_HEIGHT + layout.ROW_GAP);

  // Cards do not overlap and stay inside their lane and the canvas.
  for (const a of result.cards) {
    const own = result.lanes.find((item) => item.key === a.lane && item.band === a.band);
    assert.ok(a.y >= own.y && a.y + a.height <= own.y + own.height, a.key + " is outside its lane");
    assert.ok(a.x >= layout.GUTTER && a.x + a.width <= result.width, a.key + " is outside the canvas");
    for (const b of result.cards) {
      const apart = a.key === b.key || a.x + a.width <= b.x || b.x + b.width <= a.x || a.y + a.height <= b.y || b.y + b.height <= a.y;
      assert.ok(apart, a.key + " overlaps " + b.key);
    }
  }
  assert.equal(result.edges.length, 9, "one line per step followed");
  assert.deepEqual(result.edges.filter((edge) => edge.to === "bundle_published").map((edge) => edge.from), [
    "diff_deploy_worker",
    "scan_traces_worker",
  ]);
});

test("steps that belong to no area sit in the Unassigned band at the top", () => {
  const flow = incident();
  delete flow.steps[1].area_key;
  flow.steps[2].area_key = "an_area_the_design_does_not_have";
  const { result, cards } = place(flow);
  for (const key of ["incident_opened", "jobs_dispatched"]) {
    assert.deepEqual([cards.get(key).band, cards.get(key).lane], ["", ""], key);
  }
  assert.equal(result.bands[0].key, "");
  assert.deepEqual(result.lanes[0], { key: "", band: "", first: true, y: 0, height: 2 * layout.LANE_PADDING + layout.CARD_HEIGHT });
  assert.ok(cards.get("incident_opened").y < cards.get("webhook_arrives").y);
});

test("an area no service owns is a lane of the Unassigned band", () => {
  const flow = incident();
  flow.areas.push({ key: "billing", title: "Billing", owned_state: [] });
  flow.areas.push({ key: "audit", title: "Audit", owned_state: [], container_key: "ledger" });
  flow.containers.push("notifier");
  const { result } = place(flow);
  // The Unassigned band comes first; a service an area names without being
  // listed comes after the listed ones.
  assert.deepEqual(result.bands.map((band) => band.key), ["", "intake", "correlator", "commander", "notifier", "ledger"]);
  assert.deepEqual(result.lanes.map((lane) => [lane.band, lane.key, lane.first]), [
    // Every step has an area, so the band has no lane for steps without one.
    ["", "billing", true],
    ["intake", "alert_ingestion", true],
    ["correlator", "signal_correlation", true],
    ["commander", "autonomous_mitigation", true],
    // A service without an area has one lane, which holds no area.
    ["notifier", "", true],
    ["ledger", "audit", true],
  ]);

  // Before the design has services, every area waits in the Unassigned
  // band, in the order the design lists them, and its steps sit in its lane.
  const draft = STUDIO_FIXTURES["2_first_frame_story"].studio;
  const early = layout.layoutFlow(draft.flows[0].steps, draft.areas, []);
  assert.deepEqual(early.bands.map((band) => band.key), [""]);
  assert.deepEqual(early.lanes.map((lane) => [lane.band, lane.key, lane.first]), [
    ["", "alert_ingestion", true],
    ["", "signal_correlation", false],
    ["", "autonomous_mitigation", false],
  ]);
  for (const card of early.cards) {
    const step = draft.flows[0].steps.find((item) => item.key === card.key);
    assert.deepEqual([card.band, card.lane], ["", step.area_key], card.key);
  }
});

test("a reaction follows the step it answers even when it lists no step it comes after", () => {
  const { result, cards } = place({
    steps: [
      { key: "ordered", after: [] },
      { key: "charge", after: [], when: "ordered" },
      { key: "ship", after: ["charge"], when: "charge" },
    ],
    areas: [],
    containers: [],
  });
  assert.deepEqual([cards.get("ordered").column, cards.get("charge").column, cards.get("ship").column], [0, 1, 2]);
  // One line per step followed, whichever way the step names it.
  assert.deepEqual(result.edges, [
    { from: "ordered", to: "charge" },
    { from: "charge", to: "ship" },
  ]);
});

test("changing what a step follows moves no card in an earlier column", () => {
  const before = place(incident());
  const flow = incident();
  // The triage now also waits for the first worker directly: same column.
  // The bundle no longer waits for the trace scan: it moves one column...
  flow.steps.find((step) => step.key === "bundle_published").after = ["jobs_dispatched"];
  const after = place(flow);
  assert.equal(after.cards.get("bundle_published").column, 3);
  for (const [key, card] of before.cards) {
    if (card.column < 3) {
      assert.deepEqual(after.cards.get(key), card, key + " moved");
    }
  }
});

test("adding a step moves no card inside another band, and no band above its own", () => {
  const before = place(incident());
  const flow = incident();
  // A third worker in the correlator, beside the two others.
  flow.steps.push({ ...flow.steps.find((step) => step.key === "scan_traces_worker"), key: "scan_logs_worker" });
  const after = place(flow);
  assert.deepEqual([after.cards.get("scan_logs_worker").column, after.cards.get("scan_logs_worker").row], [3, 2]);
  const grown = layout.CARD_HEIGHT + layout.ROW_GAP;
  for (const [key, card] of before.cards) {
    const now = after.cards.get(key);
    assert.equal(now.x, card.x, key + " moved sideways");
    assert.equal(inBand(after.result, now), inBand(before.result, card), key + " moved inside its band");
    // The bands above keep their place; the band below moves down one row.
    assert.equal(now.y, card.band === "commander" ? card.y + grown : card.y, key);
  }
});

test("a flow that loops, or names a step it does not have, still places every step", () => {
  const { cards } = place({
    steps: [
      { key: "a", after: ["c", "missing"] },
      { key: "b", after: ["a"] },
      { key: "c", after: ["b"] },
    ],
    areas: [],
    containers: [],
  });
  assert.deepEqual([...cards.keys()], ["a", "b", "c"]);
  assert.deepEqual([cards.get("a").column, cards.get("b").column, cards.get("c").column], [0, 1, 2]);
});

test("a flow without steps has its bands and nothing else", () => {
  const flow = incident();
  const { result } = place({ ...flow, steps: [] });
  assert.equal(result.cards.length, 0);
  assert.equal(result.bands.length, 3);
  assert.ok(result.height > 0);
});

test("a walk of a flow is the ticks of one example on one branch, in order", () => {
  const studio = structuredClone(STUDIO_FIXTURES["6_ready_to_agree"].studio);
  // The server may send ticks in any order, and several walks at once.
  studio.trace_ticks.reverse();
  studio.trace_ticks.push(
    { flow_key: "auto_triage_and_rollback", example_key: "sev1_checkout_canary", branch_label: "responder_rejects_rollback", tick_index: 1, steps: [{ step_key: "rollback_rejected", c4_edge_keys: [], unbound: false }] },
    { flow_key: "auto_triage_and_rollback", example_key: "sev1_checkout_canary", branch_label: "responder_rejects_rollback", tick_index: 0, steps: [{ step_key: "webhook_arrives", c4_edge_keys: [], unbound: false }] },
    { flow_key: "another_flow", tick_index: 0, steps: [{ step_key: "elsewhere", c4_edge_keys: [], unbound: false }] }
  );
  const runs = walk.traceRuns(studio, "auto_triage_and_rollback");
  assert.deepEqual(
    runs.map((run) => [run.exampleKey, run.branchLabel, run.ticks.map((tick) => tick.tick_index)]),
    [
      ["sev1_checkout_canary", undefined, [0, 1, 2, 3, 4]],
      ["sev1_checkout_canary", "responder_rejects_rollback", [0, 1]],
    ]
  );
  assert.deepEqual(walk.traceRuns(studio, "a_flow_without_ticks"), []);
});

test("the walks of an example come first, and a walk without one has no example", () => {
  const studio = structuredClone(STUDIO_FIXTURES["6_ready_to_agree"].studio);
  // The server sends the walk without an example first, with an empty
  // example key and an empty branch label.
  const cue = (key) => ({ step_key: key, c4_edge_keys: [], unbound: false });
  studio.trace_ticks.unshift(
    { flow_key: "auto_triage_and_rollback", example_key: "", branch_label: "", tick_index: 0, steps: [cue("webhook_arrives")] },
    { flow_key: "auto_triage_and_rollback", example_key: "", branch_label: "", tick_index: 1, steps: [cue("incident_opened")] }
  );
  const runs = walk.traceRuns(studio, "auto_triage_and_rollback");
  assert.deepEqual(
    runs.map((run) => [run.exampleKey, run.branchLabel, run.ticks.length]),
    [
      ["sev1_checkout_canary", undefined, 5],
      [undefined, undefined, 2],
    ]
  );
  assert.equal(new Set(runs.map((run) => run.id)).size, 2, "each walk has its own id");
});

test("a walk under way survives a design that changed under it", () => {
  const studio = structuredClone(STUDIO_FIXTURES["6_ready_to_agree"].studio);
  const runs = walk.traceRuns(studio, "auto_triage_and_rollback");
  const [run] = runs;
  assert.equal(walk.walkAt(runs, null), undefined);
  assert.deepEqual(walk.walkAt(runs, { run: run.id, position: 3 }), { run, position: 3 });
  // The walk got shorter: a moment past its end becomes its last moment.
  studio.trace_ticks = studio.trace_ticks.filter((tick) => tick.tick_index < 2);
  const shorter = walk.traceRuns(studio, "auto_triage_and_rollback");
  assert.deepEqual(walk.walkAt(shorter, { run: run.id, position: 3 }), { run: shorter[0], position: 1 });
  // The walk is gone: the first walk takes over from its start.
  assert.deepEqual(walk.walkAt(shorter, { run: "an_example_that_was_removed\n", position: 3 }), { run: shorter[0], position: 0 });
  // No walk is left: the walk ends.
  assert.equal(walk.walkAt([], { run: run.id, position: 3 }), undefined);
});

test("stepping through a walk says what happened, what happens and what is to come", () => {
  const studio = STUDIO_FIXTURES["6_ready_to_agree"].studio;
  const [run] = walk.traceRuns(studio, "auto_triage_and_rollback");
  // At the third tick the two workers run together.
  assert.deepEqual(Object.fromEntries(walk.stepMoments(run, 2)), {
    webhook_arrives: "done",
    incident_opened: "done",
    diff_deploy_worker: "now",
    scan_traces_worker: "now",
    agent_triages: "later",
    execute_rollback: "later",
  });
  assert.deepEqual(walk.cuesAt(run, 2).map((cue) => cue.step_key), ["diff_deploy_worker", "scan_traces_worker"]);
  // The first tick shows what the example sends in.
  assert.match(walk.cuesAt(run, 0)[0].value_summary, /^POST \/webhooks\/alerts/);
  assert.deepEqual(walk.cuesAt(run, 99), []);
  // A step the walk never reaches has no moment.
  assert.equal(walk.stepMoments(run, 0).has("rollback_rejected"), false);
});

test("an option says in words what it changes in the system", () => {
  const cases = [
    [{ op: "adds_call", target: "commander", detail: "deploy_controller", transport: "http", operation: "auto_rollback_canary" },
      "Adds a call from commander to deploy_controller (http auto_rollback_canary)"],
    [{ op: "removes_call", target: "intake", detail: "correlator" }, "Removes the call from intake to correlator"],
    [{ op: "changes_call", target: "intake" }, "Changes the call from intake"],
    [{ op: "adds_container", target: "ledger", container_kind: "store" }, "Adds store ledger"],
    [{ op: "adds_container", target: "ledger" }, "Adds ledger"],
    [{ op: "changes_container", target: "intake" }, "Changes intake"],
    [{ op: "removes_container", target: "intake" }, "Removes intake"],
    [{ op: "adds_stream", target: "incident_events" }, "Adds the event stream incident_events"],
    [{ op: "adds_confirmation", target: "execute_rollback" }, "Adds a person's approval on execute_rollback"],
    [{ op: "moves_area", target: "signal_correlation", detail: "commander" }, "Moves the area signal_correlation to commander"],
    // The Architect's own words win.
    [{ op: "adds_call", target: "commander", summary: "Direct canary rollback call" }, "Direct canary rollback call"],
  ];
  for (const [delta, want] of cases) {
    assert.equal(decisions.deltaText(delta), want);
  }
});

test("the answer to a decision is what the server holds for it, whatever its status", () => {
  const studio = structuredClone(STUDIO_FIXTURES["6_ready_to_agree"].studio);
  assert.equal(decisions.answerState(studio, "rollback_gate").status, "confirmed");
  studio.decision_answers[0].status = "pending_architect";
  assert.equal(decisions.answerState(studio, "rollback_gate").status, "pending_architect");
  assert.equal(decisions.answerState(studio, "another_decision"), undefined);
});

test("a decision and the review note it settles are linked from either side", () => {
  const studio = structuredClone(STUDIO_FIXTURES["6_ready_to_agree"].studio);
  const [decision] = studio.decisions;
  const note = studio.skeptic_findings.find((finding) => finding.id === "finding_01");
  const other = studio.skeptic_findings.find((finding) => finding.id === "finding_02");
  assert.equal(decisions.addresses(decision, note), true);
  assert.equal(decisions.addresses(decision, other), false);
  // Either side alone is enough.
  assert.equal(decisions.addresses({ ...decision, addresses_finding_id: undefined }, note), true);
  assert.equal(decisions.addresses(decision, { ...note, addressed_by_decision_key: undefined }), true);
  assert.equal(decisions.addresses({ ...decision, addresses_finding_id: undefined }, { ...note, addressed_by_decision_key: undefined }), false);
});

test("the answer form starts from the answer the server holds", () => {
  const [decision] = STUDIO_FIXTURES["6_ready_to_agree"].studio.decisions;
  const label = decision.options[0].label;
  assert.deepEqual(decisions.pickedFrom(decision, undefined), { own: false, words: "" });
  assert.deepEqual(decisions.pickedFrom(decision, label), { choice: label, own: false, words: "" });
  // An answer that is not one of the options is the user's own words.
  assert.deepEqual(decisions.pickedFrom(decision, "Ask the release manager"), { own: true, words: "Ask the release manager" });
});

test("a decision is settled when confirmed, or replaced by a decision that is settled", () => {
  // The same rule the server applies when the user agrees to the design.
  const studio = structuredClone(STUDIO_FIXTURES["6_ready_to_agree"].studio);
  const [gate] = studio.decision_answers;
  const answers = (...states) => {
    studio.decision_answers = states;
    return decisions.decisionSettled(studio, "rollback_gate");
  };
  const later = (status, extra) => ({ ...gate, decision_key: "rollback_window", status, ...extra });
  assert.equal(answers(gate), true, "confirmed");
  assert.equal(answers(), false, "no answer");
  for (const status of ["draft", "pending_architect", "options_updated"]) {
    assert.equal(answers({ ...gate, status }), false, status);
  }
  const replaced = (by) => ({ ...gate, status: "superseded", superseded_by: by });
  // Replaced by a later decision: settled when that decision is.
  assert.equal(answers(replaced("rollback_window"), later("confirmed")), true);
  assert.equal(answers(replaced("rollback_window"), later("draft")), false);
  assert.equal(answers(replaced("rollback_window")), false, "the later decision has no answer");
  // Through several decisions, as far as a confirmed one.
  assert.equal(
    answers(replaced("rollback_window"), later("superseded", { superseded_by: "rollback_owner" }), { ...gate, decision_key: "rollback_owner" }),
    true
  );
  // Replaced by an edit to the design, or by nothing the server names: the
  // user has to answer again.
  assert.equal(answers(replaced("intervening_edit")), false);
  assert.equal(answers(replaced(undefined)), false);
  assert.equal(answers(replaced("")), false);
  // Decisions that replace each other in a circle are not settled.
  assert.equal(answers(replaced("rollback_window"), later("superseded", { superseded_by: "rollback_gate" })), false);
});

test("a replaced answer says what replaced it", () => {
  const studio = structuredClone(STUDIO_FIXTURES["6_ready_to_agree"].studio);
  const state = { ...studio.decision_answers[0], status: "superseded" };
  assert.equal(decisions.replacedBy(studio, state), undefined);
  // The server's word for an edit that no decision made is not shown as is.
  assert.equal(decisions.replacedBy(studio, { ...state, superseded_by: "intervening_edit" }), "a later edit to the design");
  // The server names a later decision by its key: the panel shows its question.
  studio.decisions.push({ ...studio.decisions[0], key: "rollback_window", prompt: "How old may a canary be to roll back by itself?" });
  assert.equal(decisions.replacedBy(studio, { ...state, superseded_by: "rollback_window" }), "How old may a canary be to roll back by itself?");
  // Or it describes the change that did it.
  assert.equal(decisions.replacedBy(studio, { ...state, superseded_by: "Moved the rollback to the deploy controller" }), "Moved the rollback to the deploy controller");
});

test("a step says who does it and what it does through the contracts", () => {
  const flow = STUDIO_FIXTURES["6_ready_to_agree"].studio.flows[0];
  const cues = (key) => steps.stepCues(flow.steps.find((item) => item.key === key));
  assert.deepEqual(cues("webhook_arrives"), ["Started by alert_webhook", "Calls intake.ingest_alert"]);
  assert.deepEqual(cues("jobs_dispatched"), ["Hands over diff_recent_deploy", "Hands over scan_trace_anomalies"]);
  assert.deepEqual(cues("diff_deploy_worker"), ["Runs diff_recent_deploy"]);
  assert.deepEqual(cues("execute_rollback"), [
    "Agent incident-commander",
    "Calls commander.confirm_mitigation",
    "Publishes mitigation.completed",
  ]);
  // A step goes by its sentence, or by its key while a draft has none.
  assert.equal(steps.stepName({ key: "charge_card", summary: "The card is charged" }), "The card is charged");
  assert.equal(steps.stepName({ key: "charge_card", summary: "" }), "charge_card");
});

test("a change asked on a step names the step and says what is asked", () => {
  const studio = STUDIO_FIXTURES["6_ready_to_agree"].studio;
  const flow = studio.flows[0];
  const step = flow.steps.find((item) => item.key === "incident_opened");
  const area = (key) => studio.areas.find((item) => item.key === key);
  // The key of a step is unique only inside its flow: the target names both.
  const target = { flowKey: flow.key, targetKind: "step", targetKey: "auto_triage_and_rollback/incident_opened" };

  assert.deepEqual(gestures.renameStep(flow.key, step, "Incident opened and paged"), {
    ...target,
    gesture: "rename",
    text: "Reword the step \u201cIncident record opened and broadcast to incident_events\u201d as: Incident opened and paged",
  });
  assert.deepEqual(gestures.addStepAfter(flow.key, step, "Notify the on-call channel"), {
    ...target,
    gesture: "add_step",
    text: "After the step \u201cIncident record opened and broadcast to incident_events\u201d, add a step: Notify the on-call channel",
  });
  assert.deepEqual(gestures.deleteStep(flow.key, step), {
    ...target,
    gesture: "delete",
    text: "Delete the step \u201cIncident record opened and broadcast to incident_events\u201d.",
  });
  assert.deepEqual(gestures.askAbout(flow.key, step, "Why is this broadcast and not a call?"), {
    ...target,
    gesture: "ask_architect",
    text: "Why is this broadcast and not a call?",
  });
  assert.deepEqual(gestures.splitArea(flow.key, area("signal_correlation")), {
    flowKey: flow.key,
    targetKind: "area",
    targetKey: "signal_correlation",
    gesture: "split_area_to_service",
    text: "Give the area \u201cSignal Correlation\u201d a service of its own.",
  });

  // A step that has no sentence yet is named by its key among all flows.
  assert.equal(
    gestures.deleteStep(flow.key, { ...step, summary: "" }).text,
    "Delete the step auto_triage_and_rollback/incident_opened."
  );
});

test("moving a step to an area of another service says which services it crosses", () => {
  const studio = structuredClone(STUDIO_FIXTURES["6_ready_to_agree"].studio);
  const flow = studio.flows[0];
  const step = flow.steps.find((item) => item.key === "incident_opened");
  const correlation = studio.areas.find((item) => item.key === "signal_correlation");
  assert.deepEqual(gestures.crossing(studio, step, "signal_correlation"), { from: "Incident Intake", to: "Signal Correlator" });
  const moved = gestures.moveStep(studio, flow.key, step, correlation);
  assert.equal(moved.gesture, "move_to_service");
  assert.match(
    moved.text,
    /to the area \u201cSignal Correlation\u201d \(signal_correlation\), which moves it from Incident Intake to Signal Correlator\.$/
  );

  // A second area of the same service: the step stays in its service.
  studio.areas.push({ key: "timeline", title: "Live Timeline", owned_state: [], container_key: "intake" });
  assert.equal(gestures.crossing(studio, step, "timeline"), undefined);
  const within = gestures.moveStep(studio, flow.key, step, studio.areas.at(-1));
  assert.equal(within.gesture, "move_to_area");
  assert.match(within.text, /to the area \u201cLive Timeline\u201d \(timeline\)\.$/);
});

test("the System view offers the views the model declares, the services first", () => {
  const studio = STUDIO_FIXTURES["6_ready_to_agree"].studio;
  const views = system.modelViews(studio.model_json);
  assert.deepEqual(views, [
    { key: "landscape", title: "System Context", kind: "landscape" },
    { key: "containers", title: "Containers", kind: "containers" },
  ]);
  assert.equal(system.defaultView(views), "containers");
  // A view without a title is titled by its kind; a design without a
  // container view opens on its first view.
  const model = JSON.parse(studio.model_json);
  model.views.containerViews = [];
  delete model.views.systemLandscapeViews[0].title;
  const only = system.modelViews(JSON.stringify(model));
  assert.deepEqual(only, [{ key: "landscape", title: "Landscape", kind: "landscape" }]);
  assert.equal(system.defaultView(only), "landscape");
  // No model, or text that is not one, has no view.
  for (const text of ["", "not json", "[]", "{}", '{"views": []}']) {
    assert.deepEqual(system.modelViews(text), [], text);
  }
  assert.equal(system.defaultView([]), undefined);
});

test("a key of the diagram names an element or a relationship of the model", () => {
  const studio = STUDIO_FIXTURES["6_ready_to_agree"].studio;
  const index = system.indexModel(studio.model_json);
  assert.deepEqual(index.element("intake"), {
    key: "intake",
    name: "Incident Intake",
    kind: "container",
    description: "HTTP/SSE webhook gateway and bounded telemetry MCP server.",
    technology: "Go and Goa v3",
    parent: "incident_platform",
  });
  // People and systems belong to no other element.
  assert.equal(index.element("oncall_engineer")?.kind, "person");
  assert.equal(index.element("oncall_engineer")?.parent, undefined);
  assert.equal(index.element("deploy_controller")?.kind, "system");
  assert.equal(index.element("deploy_controller")?.parent, undefined);
  // The relationships from one element to another, by their keys.
  assert.deepEqual(index.between("commander", "correlator").map((relationship) => relationship.key), ["read_correlation"]);
  assert.deepEqual(index.between("correlator", "commander"), []);
  // A relationship is found by its key and names both of its ends.
  const published = index.relationship("pub_incident_opened");
  assert.equal(published?.description, "Publishes incident.opened");
  assert.equal(published?.technology, "Pulse Stream");
  assert.equal(published?.source.key, "intake");
  assert.equal(published?.destination.key, "correlator");
  // The key of an element is not the key of a relationship, nor the reverse.
  assert.equal(index.relationship("intake"), undefined);
  assert.equal(index.element("pub_incident_opened"), undefined);
  // Without a key, an element or a relationship is named by its ID.
  const model = JSON.parse(studio.model_json);
  const intake = model.model.softwareSystems.flatMap((s) => s.containers ?? []).find((c) => c.key === "intake");
  delete intake.key;
  delete intake.relationships[0].key;
  const byID = system.indexModel(JSON.stringify(model));
  assert.equal(byID.element("intake"), undefined);
  assert.equal(byID.element(intake.id)?.name, "Incident Intake");
  assert.equal(byID.relationship(intake.relationships[0].id)?.source.key, intake.id);
  // Text that is not a model finds nothing.
  for (const text of ["", "not json", "[]", "{}"]) {
    assert.equal(system.indexModel(text).element("intake"), undefined, text);
    assert.equal(system.indexModel(text).relationship("pub_incident_opened"), undefined, text);
  }
});

test("the Design Doc view lists the documents of the design, then its source files", () => {
  const studio = structuredClone(STUDIO_FIXTURES["6_ready_to_agree"].studio);
  const entries = docs.docEntries(studio);
  assert.deepEqual(entries.map((entry) => [entry.group, entry.path, entry.title, entry.pending]), [
    ["overview", "docs/design/index.md", "System design", false],
    ["services", "docs/design/intake.md", "Incident Intake", false],
    ["services", "docs/design/correlator.md", "Signal Correlator", false],
    ["services", "docs/design/commander.md", "Incident Commander", false],
    ["decisions", "docs/design/decisions/rollback_gate.md", studio.decisions[0].prompt, false],
    ["source", "design/design.go", "design/design.go", false],
    ["source", "design/events.go", "design/events.go", false],
    ["source", "design/stories/incidents.go", "design/stories/incidents.go", false],
    ["source", "diagram/model/model.go", "diagram/model/model.go", false],
  ]);
  assert.equal(docs.defaultDoc(entries), "docs/design/index.md");

  // A service whose specification is not written is listed and cannot be
  // opened; without an index the first written document opens.
  const writing = STUDIO_FIXTURES["5_writing_service_specs"].studio;
  const pending = docs.docEntries(writing).filter((entry) => entry.pending);
  assert.ok(pending.length > 0, "the fixture has a specification still to write");
  assert.ok(pending.every((entry) => entry.group === "services"));
  studio.design_docs.files = studio.design_docs.files.filter((file) => file !== "docs/design/index.md");
  studio.design_docs.files = studio.design_docs.files.filter((file) => file !== "docs/design/intake.md");
  const without = docs.docEntries(studio);
  assert.deepEqual([without[0].path, without[0].pending], ["docs/design/intake.md", true]);
  assert.equal(docs.defaultDoc(without), "docs/design/correlator.md");
  // A document that is neither the index, a service's nor a decision's is
  // still listed.
  studio.design_docs.files.push("docs/design/glossary.md");
  assert.ok(docs.docEntries(studio).some((entry) => entry.group === "other" && entry.path === "docs/design/glossary.md"));
  // Nothing written and no source: nothing to open.
  assert.equal(docs.defaultDoc(docs.docEntries(STUDIO_FIXTURES["1_empty_welcome"].studio)), undefined);
});

test("a document's text is cut at the references the server found in it", () => {
  const ref = (kind, target) => ({ file: "docs/design/index.md", line: 1, kind, target });
  const refs = [ref("service", "intake"), ref("service", "intake_api"), ref("method", "intake.ingest_alert")];
  const parts = docs.docParts("Via @method:intake.ingest_alert, @service:intake_api and @service:intake. Not @service:intakes.", refs);
  assert.deepEqual(
    parts.map((part) => (typeof part === "string" ? part : docs.refToken(part))),
    ["Via ", "@method:intake.ingest_alert", ", ", "@service:intake_api", " and ", "@service:intake", ". Not @service:intakes."]
  );
  // What the server did not list stays text, whatever it looks like.
  assert.deepEqual(docs.docParts("See @flow:checkout and mail ops@example.com.", refs), ["See @flow:checkout and mail ops@example.com."]);
  assert.deepEqual(docs.docParts("", refs), []);
  assert.deepEqual(docs.docParts("@service:intake", refs).map((part) => typeof part), ["object"]);
});

test("a reference leads to what it names in the design", () => {
  const studio = STUDIO_FIXTURES["6_ready_to_agree"].studio;
  const resolve = (kind, target) => docs.resolveRef(studio, { kind, target });
  const onDiagram = (key) => ({ view: "system", selectedKey: key });
  assert.deepEqual(resolve("service", "intake"), { label: "Incident Intake", place: onDiagram("intake") });
  assert.deepEqual(resolve("method", "intake.ingest_alert"), { label: "intake.ingest_alert", place: onDiagram("intake") });
  assert.deepEqual(resolve("client", "commander.correlator"), { label: "commander.correlator", place: onDiagram("commander") });
  // An event leads to the service that publishes it.
  assert.deepEqual(resolve("event", "incident_events.incident.opened"), { label: "incident.opened", place: onDiagram("intake") });
  assert.deepEqual(resolve("flow", "auto_triage_and_rollback"), {
    label: studio.flows[0].title,
    place: { view: "flows", flowKey: "auto_triage_and_rollback" },
  });
  // What the design does not have keeps its name and leads nowhere.
  for (const [kind, target] of [
    ["service", "billing"],
    ["method", "intake.no_such_method"],
    ["method", "billing.charge"],
    ["client", "commander.billing"],
    ["event", "incident_events.no.such.topic"],
    ["flow", "checkout"],
  ]) {
    assert.equal(resolve(kind, target).place, undefined, kind + ":" + target);
  }
  // The document that mentions a symbol.
  assert.equal(docs.docOfSymbol(studio, "@method:intake.ingest_alert"), "docs/design/index.md");
  assert.equal(docs.docOfSymbol(studio, "@method:intake.no_such_method"), undefined);
});

test("an option's changes are drawn on the system's diagram as proposals and marks", () => {
  const studio = STUDIO_FIXTURES["6_ready_to_agree"].studio;
  const preview = (...deltas) => previews.optionPreview(studio, deltas);

  // The fixture's option adds a call from the commander to the deploy
  // controller: a proposed relationship between the two.
  const [, auto] = studio.decisions[0].options;
  assert.deepEqual(previews.optionPreview(studio, auto.deltas), {
    proposed: {
      elements: [],
      relationships: [
        {
          key: "proposed/commander/deploy_controller/auto_rollback_canary",
          sourceKey: "commander",
          destinationKey: "deploy_controller",
          description: "auto_rollback_canary",
          technology: "HTTP",
        },
      ],
    },
    diffMarks: {},
    unshown: [],
  });

  // A new service goes into the system of the design and can be called at
  // once; a new outside system stays outside.
  const ledger = preview(
    { op: "adds_container", target: "ledger", container_kind: "store", summary: "Keeps rollbacks" },
    { op: "adds_container", target: "pager", container_kind: "external" },
    { op: "adds_call", target: "commander", detail: "ledger", transport: "grpc" }
  );
  assert.deepEqual(ledger.proposed.elements, [
    { key: "ledger", name: "ledger", kind: "Store", description: "Keeps rollbacks", parentKey: "incident_platform" },
    { key: "pager", name: "pager", kind: "External system", description: undefined, parentKey: undefined },
  ]);
  assert.deepEqual(ledger.proposed.relationships.map((call) => [call.sourceKey, call.destinationKey, call.technology]), [
    ["commander", "ledger", "gRPC"],
  ]);

  // Changes and removals mark what is there; a moved area changes both
  // services.
  assert.deepEqual(
    preview(
      { op: "changes_container", target: "intake" },
      { op: "removes_call", target: "commander", detail: "correlator" },
      { op: "changes_call", target: "intake", detail: "correlator" },
      { op: "moves_area", target: "signal_correlation", detail: "commander" }
    ).diffMarks,
    { intake: "changed", read_correlation: "removed", pub_incident_opened: "changed", correlator: "changed", commander: "changed" }
  );
  assert.deepEqual(preview({ op: "removes_container", target: "correlator" }).diffMarks, { correlator: "removed" });

  // What the diagram has no place for is listed apart: a stream, an
  // approval on a step, and anything naming what the model does not have.
  const unshown = [
    { op: "adds_stream", target: "incident_events", detail: "incident.paged" },
    { op: "adds_confirmation", target: "execute_rollback" },
    { op: "changes_container", target: "billing" },
    { op: "adds_call", target: "commander", detail: "billing" },
    { op: "adds_call", target: "commander" },
    { op: "removes_call", target: "intake", detail: "commander" },
    { op: "adds_container", target: "intake" },
    { op: "moves_area", target: "no_such_area", detail: "no_such_service" },
  ];
  const nothing = preview(...unshown);
  assert.deepEqual(nothing.unshown, unshown);
  assert.deepEqual(nothing.proposed, { elements: [], relationships: [] });
  assert.deepEqual(nothing.diffMarks, {});
});
