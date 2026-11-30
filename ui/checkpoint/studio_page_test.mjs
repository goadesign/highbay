// These tests check the requests the views page sends for what the user
// does in the Studio: each is the request the generated route expects,
// naming the revision on screen. They run the TypeScript modules of
// src/studio-page as the page bundles them.
import assert from "node:assert/strict";
import test from "node:test";
import { fixture, load } from "./testing/studio_modules.mjs";

const requests = load("src/studio-page/requests.ts");

// choice is an agent the user may choose for a role.
const choice = { client: "claude", program: "claude", yolo: false };

test("the snapshot is asked for the design in the repository, a change, or a proposal", () => {
  assert.deepEqual(requests.snapshotRequest({ changeId: null }), {});
  assert.deepEqual(requests.snapshotRequest({ changeId: "chg" }), { change_id: "chg" });
  assert.deepEqual(requests.snapshotRequest({ changeId: "chg", revision: "r".repeat(64) }), {
    change_id: "chg",
    request_revision: "r".repeat(64),
  });
});

test("agreeing confirms the card's revision and examples, and waives only an unfinished review", () => {
  const ready = fixture("6_ready_to_agree");
  const agreed = {
    change_id: ready.change.change_id,
    request_revision: ready.change.request_revision,
    answers: {},
    examples: ready.change.examples,
  };
  assert.deepEqual(requests.agreeRequest(ready, { kind: "agree_and_build", enabled: true }), agreed);
  assert.deepEqual(requests.agreeRequest(ready, { kind: "agree_without_review" }), { ...agreed, waive_skeptic: true });
  assert.equal(requests.agreeRequest(ready, { kind: "approve_and_merge" }), undefined);
  assert.equal(requests.agreeRequest(fixture("1_empty_welcome"), { kind: "agree_and_build", enabled: true }), undefined);
});

test("adopting confirms the proposal of that revision with its own examples", () => {
  const building = fixture("7_building_slices");
  const revision = "9".repeat(64);
  const examples = [{ id: "check_02", scenario: "Page the lead", input_summary: "an alert", expected_outcome: "the lead is paged", verification_kind: "deterministic" }];
  building.change.proposed_revision = {
    request_revision: revision,
    prompt: "Also page the lead",
    summary: "Page the lead",
    changed_design_files: [],
    examples,
    preserved_behaviors: [],
  };
  assert.deepEqual(requests.adoptRequest(building, revision), {
    change_id: building.change.change_id,
    request_revision: revision,
    answers: {},
    examples,
  });
  assert.equal(requests.adoptRequest(building, "8".repeat(64)), undefined, "another revision");
  assert.deepEqual(requests.declineRequest("chg", revision), { change_id: "chg", request_revision: revision });
});

test("answers and dismissals name the revision on screen", () => {
  const open = fixture("4_open_decisions_skeptic");
  const decision = open.studio.decisions[0];
  const { change_id, request_revision } = open.studio;
  assert.deepEqual(requests.answerRequest(open, decision, "Page the lead"), {
    change_id,
    request_revision,
    decision_key: decision.key,
    seen_revision: request_revision,
    answer: "Page the lead",
  });
  const finding = { id: "finding-1" };
  assert.deepEqual(requests.dismissRequest(open, finding, "Covered by the rollback gate"), {
    change_id,
    request_revision,
    finding_id: "finding-1",
    reason: "Covered by the rollback gate",
  });
  // The design in the repository has no revision to answer on.
  const head = fixture("1_empty_welcome");
  assert.equal(requests.answerRequest(head, decision, "Page the lead"), undefined);
  assert.equal(requests.dismissRequest(head, finding, "reason"), undefined);
});

test("a change asked on the design names its target and the revision on screen", () => {
  const ready = fixture("6_ready_to_agree");
  const gesture = { targetKind: "container", targetKey: "intake", gesture: "ask_architect", text: "About intake: why?" };
  assert.deepEqual(requests.gestureMessage(ready, gesture), {
    to: "guide",
    text: "About intake: why?",
    context: {
      type: "studio_key",
      value: {
        target_key: "intake",
        target_kind: "container",
        gesture: "ask_architect",
        change_id: ready.studio.change_id,
        request_revision: ready.studio.request_revision,
      },
    },
  });
  // On the design in the repository, no change is named.
  assert.deepEqual(requests.gestureMessage(fixture("1_empty_welcome"), gesture).context.value, {
    target_key: "intake",
    target_kind: "container",
    gesture: "ask_architect",
  });
});

test("messages reach the right agent with their context", () => {
  const context = { change_id: "chg", request_revision: "r".repeat(64) };
  assert.deepEqual(requests.architectMessage("Please refresh", context), {
    to: "guide",
    text: "Please refresh",
    context: { type: "refine_change", value: context },
  });
  assert.deepEqual(requests.startMessage("Open incidents"), { to: "guide", text: "Open incidents" });
  assert.deepEqual(requests.startMessage("Open incidents", choice), { to: "guide", text: "Open incidents", guide_choice: choice });
  assert.deepEqual(requests.newChangeMessage("Page the lead"), {
    to: "guide",
    text: "Page the lead",
    context: { type: "new_change", value: { scope: "separate_card" } },
  });
  assert.equal(requests.newChangeMessage("Page the lead", choice).guide_choice, choice);
  assert.deepEqual(requests.builderMessage("Start the live target"), { to: "builder", text: "Start the live target" });
  assert.deepEqual(requests.builderMessage("Draft a prompt", "commander"), {
    to: "builder",
    text: "Draft a prompt",
    service_key: "commander",
  });
});

test("builds, landing and layouts carry exactly what the route takes", () => {
  const build = { change_id: "chg", request_revision: "r".repeat(64), replaces: { change_id: "chg", started_at: "2026-11-29T22:00:00Z" } };
  assert.deepEqual(requests.startBuildRequest(build, {}), build, "no choices: the server's saved choices apply");
  assert.deepEqual(requests.startBuildRequest(build, { builder: choice }), { ...build, choices: { builder: choice } });
  const payload = { request_revision: "r".repeat(64), candidate_commit: "c".repeat(40), report_digest: "d".repeat(64), target_branch: "main" };
  assert.deepEqual(requests.approveRequest("chg", payload), { change_id: "chg", ...payload });
  assert.deepEqual(requests.mergeRequest("chg", payload), { change_id: "chg", ...payload });
  const ready = fixture("6_ready_to_agree");
  assert.deepEqual(requests.layoutRequest(ready, "containers", "{}"), {
    change_id: ready.studio.change_id,
    view_key: "containers",
    view_layout_json: "{}",
  });
  assert.deepEqual(requests.layoutRequest(fixture("1_empty_welcome"), "containers", "{}"), {
    view_key: "containers",
    view_layout_json: "{}",
  });
});
