// These tests check what the Studio bar says for each of the eight lifecycle
// fixtures, and how the stage arranges its surfaces at each width threshold.
// They run the TypeScript modules of src/studio as the page bundles them.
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

const model = load("src/studio/studio-model.ts");
const layout = load("src/studio/stage-layout.ts");
const { STUDIO_FIXTURES } = load("src/fixtures/index.ts");

// fixture returns a copy of the named fixture that a test may change.
function fixture(name) {
  return structuredClone(STUDIO_FIXTURES[name]);
}

test("the bar says where each lifecycle fixture stands", () => {
  const cases = [
    {
      name: "1_empty_welcome",
      lifecycle: "welcome",
      readiness: { kind: "none" },
      primary: { kind: "none" },
      badge: { tone: "neutral", label: "Design read from repository · Not yet checked" },
    },
    {
      // The flows exist and a question is open; the services are not drafted.
      name: "2_first_frame_story",
      lifecycle: "first_frame",
      readiness: { kind: "decisions", left: 1 },
      primary: { kind: "agree_and_build", enabled: false },
      badge: { tone: "accent", label: "Proposal" },
    },
    {
      name: "3_eval_failed_stale",
      lifecycle: "evaluation_failed",
      readiness: { kind: "stale", errors: 1 },
      primary: { kind: "agree_and_build", enabled: false },
      badge: { tone: "accent", label: "Proposal" },
    },
    {
      name: "4_open_decisions_skeptic",
      lifecycle: "open_decisions",
      readiness: { kind: "decisions", left: 1 },
      primary: { kind: "agree_and_build", enabled: false },
      badge: { tone: "accent", label: "Proposal" },
    },
    {
      name: "5_writing_service_specs",
      lifecycle: "writing_specs",
      readiness: { kind: "writing_specs", done: 2, total: 3 },
      primary: { kind: "agree_and_build", enabled: false },
      badge: { tone: "accent", label: "Proposal" },
    },
    {
      name: "6_ready_to_agree",
      lifecycle: "ready",
      readiness: { kind: "ready" },
      primary: { kind: "agree_and_build", enabled: true },
      badge: { tone: "accent", label: "Proposal" },
    },
    {
      name: "7_building_slices",
      lifecycle: "building",
      readiness: { kind: "none" },
      primary: { kind: "none" },
      badge: { tone: "accent", label: "Building" },
    },
    {
      // Verified and already approved: nothing is left to press.
      name: "8_verified_day2_diff",
      lifecycle: "verified",
      readiness: { kind: "none" },
      primary: { kind: "none" },
      badge: { tone: "success", label: "Checked · bbbbbbb (sim)" },
    },
  ];
  for (const want of cases) {
    const subject = fixture(want.name);
    assert.equal(model.lifecycle(subject), want.lifecycle, want.name);
    assert.deepEqual(model.readiness(subject), want.readiness, want.name);
    assert.deepEqual(model.primaryAction(subject), want.primary, want.name);
    assert.deepEqual(model.subjectBadge(subject), want.badge, want.name);
  }
});

test("a review still running is the only thing agreeing may waive", () => {
  const subject = fixture("6_ready_to_agree");
  subject.studio.skeptic_status = "running";
  assert.deepEqual(model.readiness(subject), { kind: "skeptic_reviewing" });
  assert.deepEqual(model.primaryAction(subject), { kind: "agree_without_review" });

  // An open decision is not waived with it.
  const undecided = fixture("4_open_decisions_skeptic");
  undecided.studio.skeptic_status = "running";
  assert.deepEqual(model.primaryAction(undecided), { kind: "agree_and_build", enabled: false });
});

test("a decision counts as open until its answer is confirmed", () => {
  const subject = fixture("6_ready_to_agree");
  for (const status of ["draft", "pending_architect", "options_updated", "superseded"]) {
    subject.studio.decision_answers[0].status = status;
    assert.deepEqual(model.readiness(subject), { kind: "decisions", left: 1 }, status);
  }
  subject.studio.decision_answers = [];
  assert.equal(model.lifecycle(subject), "open_decisions");
});

test("an evaluation under way is said before what it may change", () => {
  const subject = fixture("6_ready_to_agree");
  subject.studio.refresh_state = "running";
  assert.deepEqual(model.readiness(subject), { kind: "updating" });
  assert.deepEqual(model.primaryAction(subject), { kind: "agree_and_build", enabled: false });
});

test("a passed verification asks for approval until it is recorded", () => {
  const subject = fixture("8_verified_day2_diff");
  delete subject.change.approval;
  assert.deepEqual(model.primaryAction(subject), { kind: "approve_and_merge" });
  assert.deepEqual(model.subjectBadge(subject), { tone: "success", label: "Checked · bbbbbbb" });
});

test("the repository's design is labeled by whether it was checked", () => {
  const subject = fixture("7_building_slices");
  subject.change = null;
  subject.build = null;
  subject.studio.subject_kind = "repository_head";
  assert.deepEqual(model.subjectBadge(subject), {
    tone: "neutral",
    label: "Design read from repository · Not yet checked",
  });
  subject.studio.head_verified = true;
  assert.deepEqual(model.subjectBadge(subject), { tone: "success", label: "Checked · aaaaaaa" });
  assert.deepEqual(model.readiness(subject), { kind: "none" });
  assert.deepEqual(model.primaryAction(subject), { kind: "none" });
});

test("a build says how many services passed their check", () => {
  assert.deepEqual(model.buildProgress(fixture("7_building_slices")), { checked: 1, total: 3 });
  assert.deepEqual(model.buildProgress(fixture("8_verified_day2_diff")), { checked: 1, total: 1 });
  assert.equal(model.buildProgress(fixture("6_ready_to_agree")), undefined);
});

test("the team pill counts every agent of the team", () => {
  assert.equal(model.teamSize(fixture("1_empty_welcome").team), 1);
  assert.equal(model.teamSize(fixture("2_first_frame_story").team), 2);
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
