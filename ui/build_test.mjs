// These tests exercise the failure consumer from both the unmodified generated
// server contract and authored schemas for additional composition cases.
import { execFileSync } from "node:child_process";
import assert from "node:assert/strict";
import { webcrypto } from "node:crypto";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import vm from "node:vm";
import { fileURLToPath } from "node:url";
import { createRequire } from "node:module";
import { setImmediate as nextTurn } from "node:timers/promises";
import { buildSync } from "esbuild";
import postcss from "postcss";
import { generateTypesModule, indentationStripIsSafe, inlineScriptText } from "./build.mjs";
import { checkWorkspaceArchitecture } from "./arch_check.mjs";
import buildHeadingCases from "./testing/build_heading_cases.cjs";
import testAgentsFocus from "./testing/agents_focus.cjs";
import testWaitingChannel from "./testing/waiting_channel.cjs";

const dirname = path.dirname(fileURLToPath(import.meta.url));
const openApiPath = path.resolve(dirname, "../gen/http/openapi3.json");
const openDecisionAssessment = { standing: { kind: "open" } };
const noFindingFiles = { type: "none", value: {} };
const refusal = {
  name: "replay_conflict",
  message: "The submission key already saved different input.",
  change_id: "refunds",
  brief: { submitted_at: "2026-11-14T08:00:00Z" },
};
const standardError = {
  name: "conflict", id: "test-conflict", message: "The request was refused.",
  fault: false, temporary: false, timeout: false,
};

// agentActivityFixture gives authored UI tests a workspace activity actor.
function agentActivityFixture(handle, status, steps = [], headline) {
  const state = status === "stopped" || status === "stopped_before_open"
    ? { type: "stopped", value: {
      reason: status === "stopped_before_open" ? "before_open" : "stopped", last_report: { type: "none", value: {} },
    } }
    : { type: "current", value: { status, steps, headline } };
  return { actor: { type: "agent", value: { handle, state } } };
}

// assertAppearsBefore verifies that both needles exist in haystack and that
// first precedes second so missing needles (-1) can never silently pass.
function assertAppearsBefore(haystack, first, second, message) {
  const firstAt = haystack.indexOf(first);
  const secondAt = haystack.indexOf(second);
  assert.ok(firstAt >= 0, `expected ${JSON.stringify(first)} to be present (${message})`);
  assert.ok(secondAt >= 0, `expected ${JSON.stringify(second)} to be present (${message})`);
  assert.ok(firstAt < secondAt, message);
}

// consumer builds the generated module from an authored failure composition.
// The real server contract is exercised separately without these substitutions.
function consumer(extraTyped = false) {
  const openApi = JSON.parse(fs.readFileSync(openApiPath, "utf8"));
  openApi.components.schemas.BriefRefusal = {
    type: "object",
    properties: {
      name: { type: "string" }, message: { type: "string" }, change_id: { type: "string" },
      brief: {
        type: "object", properties: { submitted_at: { type: "string", format: "date-time" } },
        required: ["submitted_at"],
      },
    },
    required: ["name", "message", "change_id", "brief"],
  };
  openApi.components.schemas.OtherRefusal = {
    type: "object",
    properties: {
      name: { type: "string" }, message: { type: "string" }, path: { type: "string" },
    },
    required: ["name", "message", "path"],
  };
  let submit;
  for (const methods of Object.values(openApi.paths)) {
    for (const operation of Object.values(methods)) {
      if (operation.operationId === "highbay#submit_brief") submit = operation;
    }
  }
  assert.ok(submit, "the brief operation must be declared");
  const typed = { $ref: "#/components/schemas/BriefRefusal" };
  submit.responses["409"] = {
    description: "Typed and standard failures share this status.",
    content: {
      "application/json": {
        schema: { anyOf: [typed, { $ref: `#/components/schemas/${extraTyped ? "OtherRefusal" : "Error"}` }] },
      },
    },
  };
  return generatedConsumer(openApi);
}

// generatedConsumer bundles the actual emitted validators and route table.
function generatedConsumer(openApi) {
  const generated = generateTypesModule(openApi);
  const bundle = buildSync({
    stdin: { contents: generated, sourcefile: "types.ts", loader: "ts", resolveDir: dirname },
    bundle: true, platform: "node", format: "cjs", write: false,
  });
  const module = { exports: {} };
  vm.runInNewContext(bundle.outputFiles[0].text, { module, exports: module.exports, URL, URLSearchParams, console });
  return module.exports;
}

test("inlineScriptText escapes every script closing tag in the bundle", () => {
  // The server extracts the served script as the text between the first
  // <script> tag and the page's only </script> and digests it at init, so
  // an unescaped closing tag in the bundle would give the page a second
  // closer and fail startup. The escape must cover any case.
  const rawJs = ['const marker = "</script>";', '    const other = "</SCRIPT >";'].join("\n");
  const text = inlineScriptText(rawJs);
  assert.equal(text.toLowerCase().includes("</script"), false,
    "an unescaped closing tag survives in the inline script text");
  assert.ok(text.includes("\nconst other"), "line-leading indentation must be stripped");
  assert.equal(text.includes("\n    const other"), false, "an indented line survives unstripped");
  assert.ok(text.includes("<\\/script>"), "the closing tag must be escaped");
  assert.ok(text.includes("const marker"), "the rest of the script must survive unchanged");
  assert.ok(text.startsWith("\n  ") && text.endsWith("\n  "),
    "the text keeps the exact padding the served page has always had");
});

test("indentation strip proof rejects a multi-line template literal", async () => {
  // The build strips line-leading indentation from the bundle, which is
  // safe only while no string literal spans lines (the bundle build lowers
  // template literals today). The proof re-minifies stripped and
  // unstripped text and demands byte-identical output, so this template
  // literal — whose second line's indentation is string content — must be
  // refused, while ordinary indented statements pass.
  const templated = "console.log(`first\n    second`);";
  assert.equal(await indentationStripIsSafe(templated), false,
    "stripping indentation inside a template literal changes the string, so the proof must refuse");
  const ordinary = "console.log(1);\n    console.log(2);";
  assert.equal(await indentationStripIsSafe(ordinary), true,
    "stripping indentation between statements changes nothing");
});

test("the Work brief shows saved Models choices and submits only draft overrides", async () => {
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const built = buildSync({
    entryPoints: [path.join(dirname, "src/workspace-brief-controller.tsx")],
    bundle: true, format: "cjs", platform: "node", write: false,
    external: ["react", "react-dom", "react/jsx-runtime", "radix-ui", "@xterm/*", "@goadesign/model-viewer"],
  });
  const module = { exports: {} };
  const stored = new Map();
  const window = { localStorage: {
    getItem: (key) => stored.get(key) ?? null,
    setItem: (key, value) => stored.set(key, value),
  } };
  vm.runInNewContext(built.outputFiles[0].text, {
    module, exports: module.exports, window, crypto: webcrypto,
    require: (name) => name.startsWith("@xterm/") || name.includes("model-viewer") ? {} : uiRequire(name),
  });
  const codex = { client: "codex", program: "/agents/codex", yolo: true };
  const cursor = { client: "cursor", program: "/agents/cursor", model: "default", yolo: false };
  const claude = { client: "claude", program: "/agents/claude", yolo: true };
  const installed = [codex, cursor, claude].map(({ client, program }) => ({
    client, program, yolo_supported: true, launch_options_status: client === "cursor" ? "unavailable" : "reported",
  }));
  const options = { agents: installed, suggested_choices: { guide: codex, skeptic: claude } };
  const team = { roles: [], saved_choices: {} };
  const calls = [];
  const host = {
    draftScope: "first",
    getTeam: () => team,
    getAdoption: () => undefined,
    adoption: { isOutputOpen: () => false, openImportPath: () => undefined },
    agents: { state: { installedChoices: options, options: null } },
    canAct: () => true,
    render() {},
    request: async (operation, payload) => {
      calls.push({ operation, payload });
      return { ok: false, kind: "server", status: 422, message: "Try the request again." };
    },
  };
  let controller = module.exports.createBriefController(host);
  const composer = () => controller.renderComposer(false).props;
  const picker = () => composer().launchOptions.props.children[1].props;
  const submit = async () => {
    composer().onSubmit();
    await new Promise(setImmediate);
  };

  composer().onWords("Let staff look up an order by its number.");
  const other = module.exports.createBriefController({ ...host, draftScope: "other" });
  assert.equal(other.state.draft.words, "");
  assert.equal(picker().choices.guide, codex);
  team.saved_choices = { guide: cursor, skeptic: codex };
  assert.deepEqual({ ...picker().choices.guide }, cursor, "saving Models changes the existing draft's Architect");
  assert.deepEqual({ ...picker().choices.skeptic }, codex, "the existing draft follows the saved Skeptic too");
  await submit();
  assert.equal(calls[0].operation, "submit_brief");
  assert.equal(calls[0].payload.architect_choice, undefined, "submitting words must leave the server's Architect preference alone");
  assert.equal(calls[0].payload.skeptic_choice, undefined, "submitting words must leave the server's Skeptic preference alone");

  const sibling = module.exports.createBriefController(host);
  picker().onChoice("guide", claude);
  picker().onChoice("skeptic", cursor);
  assert.notEqual(sibling.state.draft.key, controller.state.draft.key, "a choice edited in one tab needs its own submission");
  team.saved_choices = { ...team.saved_choices, guide: { ...claude, yolo: false } };
  controller = module.exports.createBriefController(host);
  assert.equal(picker().choices.guide.client, "claude", "reopening retains an explicit Architect");
  assert.equal(picker().choices.skeptic.client, "cursor", "reopening retains an explicit Skeptic");
  await submit();
  assert.deepEqual(JSON.parse(JSON.stringify(calls[1].payload.architect_choice)), { client: claude.client, program: claude.program },
    "submitting a draft model change cannot write permissions from a cached tab");
  assert.deepEqual(JSON.parse(JSON.stringify(calls[1].payload.skeptic_choice)),
    { client: cursor.client, program: cursor.program, model: cursor.model });

  assert.notEqual(calls[0].payload.submission_key, calls[1].payload.submission_key, "a changed agent choice starts a new submission");
  await submit();
  assert.equal(calls[2].payload.submission_key, calls[1].payload.submission_key, "an unchanged retry keeps its submission key");

  options.agents = installed.filter(({ client }) => client !== "cursor");
  assert.equal(picker().choices.skeptic.client, "cursor");
  assert.match(composer().submitHint, /Choose an installed client for the Skeptic/);
  assert.equal(composer().disabled, true);
  await submit();
  assert.equal(calls.length, 3, "a missing explicit choice cannot silently disappear from the request");
  stored.clear();
  team.saved_choices = { guide: cursor, skeptic: codex };
  controller = module.exports.createBriefController(host);
  assert.equal(picker().choices.guide, codex, "a missing inherited choice uses the server suggestion");

  // A checked commit needs its own decision. Neither a normal submit nor a
  // choice from a previously displayed commit can authorize a fresh review.
  const adoption = importReviewFixture("a".repeat(40));
  host.getAdoption = () => adoption;
  composer().onWords("Add an order search.");
  assert.equal(composer().strategySelector, undefined);
  const review = composer().reviewActions(false);
  await submit();
  assert.equal(calls.length, 3);
  review.props.onChoose("leave_as_is");
  await new Promise(setImmediate);
  assert.equal(calls[3].operation, "start_repository_brief");
  assert.equal(calls[3].payload.commit, adoption.repository.commit);
  assert.equal(calls[3].payload.strategy, "leave_as_is");
  assert.equal(calls[3].payload.import_check_op_id, adoption.baseline.op_id);
  host.getAdoption = () => importReviewFixture("b".repeat(40));
  review.props.onChoose("migrate_first");
  await new Promise(setImmediate);
  assert.equal(calls.length, 4);
  assert.equal(composer().draft.words, "Add an order search.");
  composer().reviewActions(false).props.onChoose("migrate_first");
  await new Promise(setImmediate);
  assert.equal(calls[4].payload.commit, "b".repeat(40));
  assert.equal(calls[4].payload.strategy, "migrate_first");

  host.getAdoption = () => ({ ...adoption, next_action: "send_request" });
  composer().onWords("Add a second report on the reviewed commit.");
  assert.equal(composer().strategySelector, undefined, "another tab already settled this commit");
  await submit();
  assert.equal(calls[5].payload.strategy, undefined);
  assert.equal(calls[5].payload.import_check_op_id, undefined);
  assert.equal(composer().startNotice, undefined);
  const earlierStart = composer().onSubmit;
  host.getAdoption = () => ({
    repository: { ...adoption.repository, class: "go", commit: "b".repeat(40) }, next_action: "run_baseline",
  });
  earlierStart();
  await new Promise(setImmediate);
  assert.equal(calls.length, 6, "a previous Start cannot authorize code from a newer commit");
  const baselinePurpose = "Highbay runs your tests locally to catch existing failures before design. If they fail, your request stays saved and design waits.";
  assert.equal(composer().startNotice, baselinePurpose, "plain Go explains why tests run before design");

  // Starting binds the request to the observed commit. Dedicated service
  // boundary checks explain when they run the committed design code.
  for (const next_action of [
    "run_baseline", "wait_for_baseline", "prepare_service_imports", "checking_service_imports",
    "retry_service_imports", "retry_design_dependencies",
  ]) {
    host.getAdoption = () => ({
      repository: adoption.repository, next_action,
      baseline: next_action === "run_baseline" ? undefined
        : next_action === "wait_for_baseline" ? { ...adoption.baseline, state: "running" } : adoption.baseline,
      import_check_failure: next_action === "retry_service_imports" ? { message: "Fix the design." } : undefined,
    });
    if (next_action === "run_baseline" || next_action === "wait_for_baseline") {
      assert.equal(composer().startNotice, next_action === "run_baseline" ? baselinePurpose : undefined);
      assert.equal(composer().submitHint, undefined);
    } else if (next_action === "retry_design_dependencies") {
      assert.match(composer().startNotice, /checks the committed Go dependencies\. It runs any needed repository tests and Goa design checks locally/);
    } else if (next_action === "checking_service_imports") {
      assert.match(composer().startNotice, /comparing service imports with the committed Goa design/);
    } else {
      assert.match(composer().startNotice, /runs the committed Goa design locally to check service boundaries/);
    }
    const count = calls.length;
    await submit();
    assert.equal(calls.length, count + 1);
    assert.equal(calls.at(-1).operation, "start_repository_brief");
    assert.equal(calls.at(-1).payload.commit, adoption.repository.commit);
  }
  // Selecting Migrate first on a custom-layout Goa repository matches Start migration without a duplicate submitHint.
  host.getAdoption = () => ({ repository: { ...adoption.repository, class: "goa_off_path" }, next_action: "run_baseline" });
  composer().strategySelector.props.onChange("migrate_first");
  assert.equal(composer().submitLabel, "Start migration");
  assert.equal(composer().startNotice, baselinePurpose);
  assert.equal(composer().submitHint, undefined);

  // Saving on a failed commit keeps the chosen strategy. The service check
  // notice belongs to starting on a later commit, where checks can run.
  host.getAdoption = () => ({
    ...adoption,
    next_action: "fix_tests",
    baseline: { ...adoption.baseline, state: "tests_failed" },
  });
  assert.equal(composer().submitLabel, "Save request");
  assert.match(composer().submitHint, /After you commit a fix/);
  assert.equal(composer().startNotice, undefined);
  const repairComposer = controller.renderComposer(false, true).props;
  assert.equal(repairComposer.submitLabel, "Save request");
  assert.equal(repairComposer.submittingLabel, "Saving…");
  assert.match(repairComposer.submitHint, /After you merge the fix/);
  await submit();
  assert.equal(calls.at(-1).operation, "start_repository_brief");
  assert.equal(calls.at(-1).payload.strategy, "migrate_first", "the saved request carries the choice the owner saw");

  const [draftKey] = stored.keys();
  stored.set(draftKey, JSON.stringify({ ...controller.state.draft, skipPermissions: false }));
  host.getAdoption = () => undefined;
  controller = module.exports.createBriefController(host);
  const count = calls.length;
  assert.equal(composer().disabled, true, "an older draft pauses for an explicit review of permissions");
  await submit();
  assert.equal(calls.length, count);
  const permissionReview = composer().launchOptions.props.children[0];
  assert.equal(permissionReview.props.children[1].props.children, "Open Models");
  permissionReview.props.children[2].props.onClick();
  await submit();
  assert.equal(calls.length, count + 1, "the owner can continue with current permissions after the review");
  assert.equal(calls.at(-1).payload.architect_choice?.yolo, undefined);
  assert.equal(calls.at(-1).payload.skeptic_choice?.yolo, undefined);

  // While a blocker takes the place of the request form, the words typed
  // before it survive a reload and fill the form that returns after the fix.
  composer().onWords("Add an order search before the fix.");
  const goRepository = { class: "go", source: "committed_tree", dirty: false, main_packages: ["cmd/orders"] };
  host.getAdoption = () => ({
    repository: { ...goRepository, commit: "c".repeat(40), findings: [{ code: "go_work_present", severity: "blocker", title: "t", detail: "d", files: noFindingFiles }] },
    next_action: "resolve_findings",
  });
  controller = module.exports.createBriefController(host);
  assert.equal(controller.state.draft.words, "Add an order search before the fix.", "a reload while blocked keeps the words");
  host.getAdoption = () => ({ repository: { ...goRepository, commit: "d".repeat(40), findings: [] }, next_action: "run_baseline" });
  assert.equal(composer().draft.words, "Add an order search before the fix.", "the returning form holds the same words");

  const { renderToStaticMarkup } = uiRequire("react-dom/server");
  const launchNotice = () => renderToStaticMarkup(composer().launchOptions);
  Object.assign(host.agents.state, { installedChoices: null, waitingForInstalledChoices: true, installedChoicesError: null });
  assert.match(launchNotice(), /class="model-discovery-progress" role="status">Looking for installed coding agents/);
  assert.doesNotMatch(launchNotice(), /model-install|role="alert"|Check installed agents/);
  Object.assign(host.agents.state, { waitingForInstalledChoices: false, installedChoicesError: "Could not check installed agents." });
  assert.match(launchNotice(), /role="alert">Could not check installed agents\.[\s\S]*Check installed agents/);
  Object.assign(host.agents.state, { installedChoices: { ...options, agents: [] }, installedChoicesError: null });
  assert.match(launchNotice(), /class="model-install"[\s\S]*Highbay found no supported coding agents\.[\s\S]*Check installed agents/);
});

// importReviewFixture describes a tested service with two uses of the same
// prohibited import. The first file represents the group on the review page.
function importReviewFixture(commit) {
  return {
    repository: { class: "goa_off_path", commit, findings: [], main_packages: [], source: "committed_tree", dirty: false },
    baseline: { commit, op_id: "a".repeat(32), state: "passed", module_path: "example.org/shop" },
    next_action: "review_service_imports",
    service_imports: { total: 2, groups: [{
      policy: "Service imports", count: 2, file: "services/orders/service.go",
      detail: "imports example.org/shop/services/billing from another service. Call it through services/orders/clients",
    }], migration: { type: "available", value: {} } },
  };
}

test("browser storage keeps the tab usable when storage is blocked", () => {
  const bundle = buildSync({
    entryPoints: [path.join(dirname, "src/browser-storage.ts")],
    bundle: true, platform: "node", format: "cjs", write: false,
  });
  const stored = new Map();
  const unavailable = () => { throw new Error("Browser storage is blocked"); };
  let localStorage = {
    getItem: (key) => stored.get(key) ?? null,
    setItem: (key, value) => { stored.set(key, value); },
    removeItem: (key) => { stored.delete(key); },
  };
  const window = {
    get localStorage() {
      if (localStorage === null) return unavailable();
      return localStorage;
    },
  };
  const module = { exports: {} };
  vm.runInNewContext(bundle.outputFiles[0].text, { module, exports: module.exports, window });
  const { storedValue, saveStoredValue } = module.exports;
  const key = "highbay.agents.dock-height";
  assert.equal(storedValue(key), null);
  saveStoredValue(key, "520");
  assert.equal(storedValue(key), "520");
  saveStoredValue(key, null);
  assert.equal(storedValue(key), null);

  for (const blocked of [null, { getItem: unavailable, setItem: unavailable, removeItem: unavailable }]) {
    localStorage = blocked;
    assert.equal(storedValue(key), null);
    assert.doesNotThrow(() => saveStoredValue(key, "520"));
    assert.doesNotThrow(() => saveStoredValue(key, null));
  }
});

test("only the latest valid link can change the active project session or open a separate tab", async () => {
  const bundle = buildSync({
    entryPoints: [path.join(dirname, "src/workspace-session-controller.ts")],
    bundle: true, platform: "node", format: "cjs", write: false,
  });
  const module = { exports: {} };
  const replies = [];
  let remembered = null;
  let blocked = false;
  const window = {
    localStorage: {
      getItem: () => remembered,
      setItem: (_, value) => {
        if (blocked) throw new Error("Storage is blocked");
        remembered = value;
      },
    },
    open: () => null,
  };
  vm.runInNewContext(bundle.outputFiles[0].text, {
    module, exports: module.exports, window, URL, URLSearchParams,
    fetch: () => new Promise((resolve) => replies.push(resolve)),
  });
  const reply = (index, session, scope, extra = {}) => replies[index]({
    status: 201,
    headers: new Headers(scope === null ? {} : { "Highbay-Draft-Scope": scope }),
    text: async () => JSON.stringify({ session, project_name: "orders", ui_build: "build", version: "(devel)", ...extra }),
  });
  const scopes = [];
  const controller = module.exports.createSessionController(() => {}, (scope) => {
    scopes.push(scope);
    return {
      render() {}, follow() {}, onSessionChanged() {}, pauseDocumentSaves() {},
      refresh: async () => true, onInitialRefreshSucceeded: async () => {},
    };
  });
  const original = "a".repeat(64);
  const different = "b".repeat(64);
  const slow = controller.signIn("older");
  const newest = controller.signIn("newer");
  reply(1, "current", original);
  await newest;
  reply(0, "stale", different);
  await slow;
  assert.equal(controller.state.otherProject, null);
  assert.equal(remembered, "current");
  for (const [scope, extra] of [[null, {}], ["invalid", {}], [original, { draft_scope: different }]]) {
    const invalid = controller.signIn("malformed");
    reply(replies.length - 1, "invalid", scope, extra);
    await invalid;
    assert.equal(controller.state.replacementLinkRejected, true);
    assert.equal(controller.state.session.session, "current");
    assert.equal(remembered, "current");
  }
  const pending = controller.signIn("another-project");
  reply(replies.length - 1, "other", different);
  await pending;
  controller.openOtherProject();
  assert.equal(controller.state.openFailed, true, "popup blocking must keep the current session");
  assert.equal(remembered, "current");
  let closed = 0;
  window.open = () => ({ close: () => closed++, location: { replace: () => { throw new Error("Navigation failed"); } } });
  blocked = true;
  controller.openOtherProject();
  blocked = false;
  controller.openOtherProject();
  assert.equal(closed, 2);
  assert.equal(remembered, "current");
  remembered = "sibling";
  controller.openOtherProject();
  assert.equal(remembered, "sibling");
  assert.equal(closed, 2);
  controller.dismissLink();
  const same = controller.signIn("same-project");
  remembered = "newer-sibling";
  reply(replies.length - 1, "rotated", original);
  await same;
  assert.equal(remembered, "newer-sibling");
  assert.deepEqual(scopes, [original]);
  assert.equal(controller.state.session.session, "rotated");
});

test("document autosaves retry the same input and chain later words to the saved edit", async () => {
  const bundle = buildSync({
    entryPoints: [path.join(dirname, "src/features/inspect/document-drafts.ts")],
    bundle: true, platform: "node", format: "cjs", write: false,
  });
  const module = { exports: {} };
  const scheduled = new Map();
  const stored = new Map();
  let timer = 0;
  const window = {
    setTimeout: (next) => { scheduled.set(++timer, next); return timer; },
    clearTimeout: (id) => scheduled.delete(id),
    sessionStorage: {
      getItem: (key) => stored.get(key) ?? null,
      setItem: (key, value) => stored.set(key, value),
      removeItem: (key) => stored.delete(key),
    },
  };
  vm.runInNewContext(bundle.outputFiles[0].text, { module, exports: module.exports, window, crypto: webcrypto, URLSearchParams });
  const sent = [];
  let answer;
  const openEditor = (draftScope = "original") => module.exports.keepDocumentDrafts({
    draftScope,
    submit: (input) => { sent.push(input); return new Promise((resolve) => { answer = resolve; }); },
    available: () => true, changed: () => {}, refresh: () => {},
  });
  const drafts = openEditor();
  function tick() {
    assert.equal(scheduled.size, 1);
    const [[id, callback]] = scheduled;
    scheduled.delete(id);
    callback();
  }
  const settled = () => new Promise(setImmediate);
  const change = "delivery";
  const file = "docs/design/index.md";
  const editor = drafts.read(change, file, { from: { kind: "revision", request_revision: "original" } }, "Notify after 5 minutes.");
  editor.write("Notify after 10 minutes.");
  tick();
  answer({ ok: false, kind: "network", status: 0, message: "Connection lost" });
  await settled();
  assert.equal(drafts.status(change, file).error, "Connection lost");
  drafts.status(change, file).retry();
  assert.equal(sent[1].idempotency_key, sent[0].idempotency_key);
  assert.equal(sent[1].markdown, sent[0].markdown);
  answer({ ok: true, result: { update_id: "first" } });
  await settled();
  drafts.observe(change, [{ update_id: "first" }]);
  editor.write("Notify after 15 minutes.");
  tick();
  assert.equal(sent[2].base.from.kind, "update");
  assert.equal(sent[2].base.from.update_id, "first");
  editor.write("Notify after 20 minutes.");
  answer({ ok: true, result: { update_id: "second" } });
  await settled();
  tick();
  assert.equal(sent[3].base.from.update_id, "second");
  assert.equal(sent[3].markdown, "Notify after 20 minutes.");
  answer({ ok: true, result: { update_id: "third" } });
  await settled();
  drafts.observe(change, [{ update_id: "third" }]);
  assert.equal(drafts.unsent().length, 0);
  assert.equal(stored.size, 0);

  editor.write("Notify after 25 minutes.");
  tick();
  answer({ ok: false, kind: "network", status: 0, message: "Connection lost" });
  await settled();
  const reopened = openEditor();
  const current = reopened.read(change, file, { from: { kind: "revision", request_revision: "newer" } }, "Newer proposal.");
  assert.equal(current.markdown, "Notify after 25 minutes.");
  reopened.resume();
  tick();
  assert.equal(sent[5].idempotency_key, sent[4].idempotency_key);
  assert.equal(sent[5].base.from.update_id, "third");
  assert.equal(sent[5].markdown, sent[4].markdown);
  answer({ ok: true, result: { update_id: "fourth" } });
  await settled();
  reopened.observe(change, [{ update_id: "fourth" }]);
  assert.equal(stored.size, 0);

  current.write("Send this update.");
  tick();
  const oldReply = answer;
  current.write("Keep these words in the original project.");
  reopened.pause();
  current.finish();
  reopened.resume();
  const other = openEditor("other");
  assert.equal(other.read(change, file, { from: { kind: "revision", request_revision: "fresh" } }, "Another project.").markdown, "Another project.");
  other.resume();
  oldReply({ ok: true, result: { update_id: "saved" } });
  await settled();
  const original = openEditor();
  original.resume();
  assert.equal(scheduled.size, 0, "neither a late result nor reopening may send the paused edit");
  assert.equal(original.status(change, file).paused, true);
  original.status(change, file).retry();
  assert.equal(sent.at(-1).base.from.update_id, "saved");
  assert.equal(sent.at(-1).markdown, "Keep these words in the original project.");
  answer({ ok: true, result: { update_id: "accepted" } });
  await settled();
  original.observe(change, [{ update_id: "accepted" }]);
  assert.equal(stored.size, 0);

  const active = original.read(change, file, { from: { kind: "update", update_id: "accepted" } }, "Saved.");
  const expired = { ok: false, kind: "session", status: 401, message: "Session ended" };
  active.write("Discard this refused edit.");
  tick();
  original.pause();
  answer(expired);
  await settled();
  original.resume();
  assert.equal(scheduled.size, 0);
  active.write("Save the replacement.");
  tick();
  assert.equal(sent.at(-1).markdown, "Save the replacement.", "a first-send refusal must not replay replaced words");
  assert.notEqual(sent.at(-1).idempotency_key, sent.at(-2).idempotency_key);
  const uncertain = sent.at(-1);
  answer({ ok: false, kind: "network", status: 0, message: "Connection lost" });
  await settled();
  original.status(change, file).retry();
  original.pause();
  answer(expired);
  await settled();
  active.write("Continue after recovery.");
  tick();
  assert.deepEqual(sent.at(-1), uncertain, "a refused retry leaves the first delivery unknown");
  answer({ ok: true, result: { update_id: "recovered" } });
  await settled();
  tick();
  assert.equal(sent.at(-1).markdown, "Continue after recovery.");
  assert.equal(sent.at(-1).base.from.update_id, "recovered");
});

test("declared typed failures preserve the change identity and submission time", () => {
  const generated = consumer();
  const body = structuredClone(refusal);
  const before = structuredClone(body);
  assert.equal(generated.ROUTES.submit_brief.decodeFailure(409, body), true);
  assert.equal(generated.isBriefRefusal(body), true);
  assert.deepEqual(body, before);
  assert.equal(generated.ROUTES.submit_brief.decodeFailure(422, refusal), false);
  assert.equal(generated.ROUTES.read_submitted_brief.decodeFailure(409, refusal), false);
});

test("malformed typed bodies never become usable brief refusals", () => {
  const generated = consumer();
  const malformed = [
    { ...refusal, brief: undefined },
    { ...refusal, brief: { submitted_at: "yesterday" } },
    { ...refusal, change_id: 5 },
    { ...refusal, extra: true },
  ];
  for (const body of malformed) {
    assert.equal(generated.ROUTES.submit_brief.decodeFailure(409, body), false);
  }
});

test("same-media anyOf retains distinct typed failure bodies", () => {
  const generated = consumer(true);
  const other = { name: "design_conflict", message: "Correct the file.", path: "design/types.go" };
  assert.equal(generated.ROUTES.submit_brief.decodeFailure(409, refusal), true);
  assert.equal(generated.ROUTES.submit_brief.decodeFailure(409, other), true);
  assert.equal(generated.ROUTES.submit_brief.decodeFailure(409, { ...other, path: undefined }), false);
});

test("standard faults and session errors retain their existing fallback", () => {
  const generated = consumer();
  for (const status of [409, 401, 500]) {
    assert.equal(generated.ROUTES.submit_brief.decodeFailure(status, standardError), true);
  }
  assert.equal(generated.ROUTES.submit_brief.decodeFailure(500, { message: "unvalidated" }), false);
});

test("dismissed notices are an array of enum values in types and results", () => {
  const openApi = JSON.parse(fs.readFileSync(openApiPath, "utf8"));
  const choices = openApi.components.schemas.TeamSnapshot.properties.dismissed_notices.items.enum;
  const union = choices.map((choice) => JSON.stringify(choice)).join(" | ");
  const expectedArrayType = choices.length > 1 ? `(${union})[]` : `${union}[]`;
  const source = generateTypesModule(openApi);
  assert.ok(source.includes(`dismissed_notices: ${expectedArrayType};`), "the array must contain the entire union");

  const { decode } = generatedConsumer(openApi).ROUTES.get_workspace;
  const overview = {
    version: "version", activity: [], designing: [], merged: [], has_current_design: false, waiting: [], unreadable: [], ready_proposals: [],
    ready_agreements: [], waiting_agreements: [], preparing_agreements: [], set_aside_agreements: [], agreement_summaries: [],
    checkable_merges: [],
  };
  const snapshot = { team: "team", channel: "#team", roles: [], recent_messages: [], saved_choices: {},
    max_parallel_builders: 4, chorus_status: "connected" };
  assert.equal(decode({ ...overview, team: { ...snapshot, dismissed_notices: [] } }), true);
  assert.equal(decode({ ...overview, has_current_design: undefined, team: { ...snapshot, dismissed_notices: [] } }), false);
  assert.equal(decode({ ...overview, team: { ...snapshot, dismissed_notices: choices } }), true);
  assert.equal(decode({ ...overview, team: { ...snapshot, dismissed_notices: choices[0] } }), false);
  assert.equal(decode({ ...overview, team: { ...snapshot, dismissed_notices: ["unknown_notice"] } }), false);
  assert.equal(decode({ ...overview, team: snapshot }), false);
});

test("websocket terminal route encodes upgrade parameters and validates server frames", () => {
  const openApi = JSON.parse(fs.readFileSync(openApiPath, "utf8"));
  const generated = generatedConsumer(openApi);
  const ws = generated.WEBSOCKET_ROUTES.attach_role_terminal;
  assert.ok(ws, "attach_role_terminal WebSocket route must be generated");

  const encoded = ws.encode({ role: "builder", ticket: "0123456789abcdef", cols: 120, rows: 36, observe: false });
  assert.equal(encoded.path, "/team/roles/builder/terminal?ticket=0123456789abcdef&cols=120&rows=36&observe=false");
  assert.equal(encoded.body, undefined);

  assert.equal(ws.decodeFrame({ server_frame: { kind: "output", data: "aGVsbG8=" } }), true);
  assert.equal(ws.decodeFrame({ server_frame: { kind: "resize", cols: 120, rows: 36 } }), true);
  assert.equal(ws.decodeFrame({ server_frame: { kind: "closed", reason: "exited", exit_code: 0 } }), true);
  assert.equal(ws.decodeFrame({ server_frame: { kind: "output", data: 123 } }), false);
  assert.equal(ws.decodeFrame({ server_frame: { kind: "resize", cols: 5, rows: 36 } }), false);
});

test("the recovery contract validates the saved brief or unsubmitted branch", () => {
  const generated = generatedConsumer(JSON.parse(fs.readFileSync(openApiPath, "utf8")));
  const { decode, encode } = generated.ROUTES.recover_brief_submission;
  const brief = {
    change_id: "change-1", brief: "Track parcels.", attachments: [],
    submitted_at: "2026-11-14T08:00:00Z", action: "none",
  };
  assert.equal(decode({ submission: { type: "unsubmitted", value: {} } }), true);
  assert.equal(decode({ submission: { type: "saved", value: brief } }), true);
  assert.equal(decode({ submission: { type: "saved", value: {} } }), false);
  assert.equal(decode({ submission: { type: "unsubmitted", value: brief } }), false);
  const key = "d48872dd-28fa-4ac1-bc20-c66786e16d3d";
  assert.equal(encode({ submission_key: key }).path, "/changes/brief-submissions/" + key);
});

test("the workspace architecture check rejects broken imports, controls, and styles", (t) => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "highbay-workspace-check-"));
  t.after(() => fs.rmSync(root, { recursive: true }));
  const write = (name, source) => {
    const target = path.join(root, name);
    fs.mkdirSync(path.dirname(target), { recursive: true });
    fs.writeFileSync(target, source, "utf8");
    return target;
  };
  write("AGENTS.md", "Use `Button` for native actions.");
  write("src/ui/index.ts", 'export { Button } from "./primitives";');
  write("src/styles/index.css", ".panel {}");
  write("src/features/brief/view.tsx", 'export const View = () => <section className="panel" />;');
  write("src/features/project/view.tsx", [
    'const payload = { "agreements": [] };',
    'const agreements = payload["agreements"];',
    'export const Other = () => <p data-field="agreements">Review after agreement</p>;',
  ].join("\n"));
  const check = () => checkWorkspaceArchitecture(root, "");
  assert.doesNotThrow(check);

  const feature = "src/features/brief/invalid.tsx";
  for (const [name, source, error] of [
    ["src/invalid.css", "", /put all CSS in src\/styles/],
    ["src/styles/invalid.css", ".panel { color: #fff; }", /use a color token/],
    ["src/styles/invalid.css", ".panel { color: var(--fg-default); }", /define --fg-default in styles\/tokens\.css/],
    ["src/styles/second.css", ".panel { margin: 0; }", /is already owned by styles\/index\.css/],
    ["src/styles/unlayered.css", "/* orphan sheet */", /import \.\/unlayered\.css with an explicit layer/],
    ["src/styles/bloated.css", "\n".repeat(760), /split stylesheets before 750 lines/],
    ["src/bloated.tsx", "\n".repeat(1005), /split TypeScript modules before 1000 lines/],
    [feature, "const view = <button />;", /render button through a shared control/],
    [feature, "const view = <main />;", /render main through a shared control/],
    ["src/ui/bad_select.tsx", "export const Bad = () => <select />;", /use Radix Select in src\/ui/],
    ["src/ui/bad_details.tsx", "export const Bad = () => <details><summary>More</summary></details>;", /link to its own view instead of <details>/],
    [feature, 'const pending = snapshot.decision_answers.filter((answer) => answer.status === "draft");', /read open questions from workspace\.waiting/],
    [feature, 'Number(style.getPropertyValue("--dur-short"));', /read CSS duration tokens in milliseconds with motionDuration/],
    [feature, 'const duration = style["getPropertyValue"](`--dur-short`); +duration;', /read CSS duration tokens in milliseconds with motionDuration/],
    ["src/ui/bad_textarea.tsx", "export const Bad = () => <textarea />;", /declare a static className/],
    [feature, 'const view = <Button className="panel" />;', /choose a typed variant/],
    [feature, 'const view = <div style={{ display: "grid" }} />;', /instead of inline styles/],
    [feature, 'import { Other } from "../project/view";', /compose features in app/],
    [feature, 'import { Button } from "../../ui/primitives";', /import shared controls through src\/ui/],
    [feature, 'import { ModelViewer } from "@goadesign/model-viewer";', /through src\/ui/],
    [feature, 'import { ModelViewer } from "../../model-viewer/model-viewer.js";', /through src\/ui/],
    [feature, 'const view = <div className="missing" />;', /No stylesheet declares \.missing/],
    [feature, 'const title = `All ${count} agreements →`;', /use "request" for the person's work/],
    [feature, 'const title = "Open build (7 agreements)";', /use "request" for the person's work/],
    [feature, 'const view = <ul aria-label="Waiting agreements" />;', /use "request" for the person's work/],
    [feature, 'const title = "Agreement title unavailable";', /use "request" for the person's work/],
    [feature, 'const view = <Button>New change</Button>;', /use "request" for the person's work/],
    ["src/styles/invalid.css", ".unused {}", /No workspace element uses \.unused/],
    [feature, 'document.getElementById("highbay-checkpoint-view");', /use a highbay-workspace- ID/],
    ["src/styles/invalid.css", "#highbay-checkpoint-view {}", /use a highbay-workspace- ID/],
    [feature, 'const doc = snapshot.design_docs.markdown_files["docs/design/index.md"]; renderMessageMarkdown(doc);', /use DesignMarkdown or createDesignMarkdownResolvers/],
  ]) {
    const target = write(name, source);
    assert.throws(check, error, name + " " + source);
    fs.unlinkSync(target);
  }
  assert.throws(() => checkWorkspaceArchitecture(root, '<main id="highbay-checkpoint-view"></main>'), /Page shell/);
  const nestedView = write("src/features/wrapper/panel/view.tsx", "export const View = () => null;");
  assert.throws(check, /remove the wrapper around panel/);
  fs.unlinkSync(nestedView);
  fs.rmdirSync(path.dirname(nestedView));
  fs.rmdirSync(path.dirname(path.dirname(nestedView)));
  write("src/ui/index.ts", 'export { Unknown } from "./primitives";');
  assert.throws(check, /document Unknown/);
  write("src/ui/index.ts", 'export * from "./primitives";');
  assert.throws(check, /name each exported control/);
});

test("workspace route rules keep single-agreement builds on ?change=<id> and reset scroll on stage transitions", () => {
  const bundle = buildSync({
    entryPoints: [path.join(dirname, "src/workspace-route.ts")],
    bundle: true, platform: "node", format: "cjs", write: false,
  });
  const module = { exports: {} };
  vm.runInNewContext(bundle.outputFiles[0].text, { module, exports: module.exports, URL, URLSearchParams });
  const { addressForBuildTarget, showsOpenBuild, stageScrollKey, workspaceStageFor } = module.exports;

  assert.deepEqual(structuredClone(addressForBuildTarget([{ change_id: "chg-1", request_revision: "r1" }])), { kind: "change", id: "chg-1" });
  assert.deepEqual(structuredClone(addressForBuildTarget([
    { change_id: "chg-1", request_revision: "r1" },
    { change_id: "chg-2", request_revision: "r2" },
  ])), { kind: "build" });

  assert.equal(workspaceStageFor({ kind: "project" }, { showBuild: false, hasSelectedDesign: false, projectHasChanges: false }), "Discover");
  assert.equal(workspaceStageFor({ kind: "change", id: "chg-1" }, { showBuild: false, hasSelectedDesign: false, projectHasChanges: true }), "Discover");
  assert.equal(workspaceStageFor({ kind: "change", id: "chg-1", proposal: { revision: "r1" } }, { showBuild: false, hasSelectedDesign: true, projectHasChanges: true }), "Design");
  assert.equal(workspaceStageFor({ kind: "build" }, { showBuild: true, hasSelectedDesign: false, projectHasChanges: true }), "Build");
  assert.equal(workspaceStageFor({ kind: "verdict", id: "chg-1", runID: "run-1" }, { showBuild: false, hasSelectedDesign: false, projectHasChanges: true }), "Validate");

  // When open_build is present before target_progress finishes preparing,
  // ?change=chg-1 already resolves as Build rather than falling back to Brief.
  assert.equal(showsOpenBuild({ kind: "change", id: "chg-1" }, { change_id: "chg-1", request_revision: "r1" }), true);
  assert.equal(showsOpenBuild({ kind: "change", id: "chg-1", proposal: { revision: "r1" } }, { change_id: "chg-1", request_revision: "r1" }), false);
  assert.equal(showsOpenBuild({ kind: "change", id: "chg-2" }, { change_id: "chg-1", request_revision: "r1" }), false);

  // Discover -> Design at the same ?change=chg-1 URL changes the scroll key, while ticks inside one flow walk do not.
  const discoverKey = stageScrollKey({ kind: "change", id: "chg-1" }, "Discover", false);
  const designKey = stageScrollKey({ kind: "change", id: "chg-1" }, "Design", false);
  const buildKey = stageScrollKey({ kind: "change", id: "chg-1" }, "Build", true);
  assert.notEqual(discoverKey, designKey);
  assert.notEqual(designKey, buildKey);
  const walkTick0 = stageScrollKey({ kind: "change", id: "chg-1", proposal: { revision: "r1", walk: { kind: "flow", flowKey: "f1", tick: 0 } } }, "Design", false);
  const walkTick2 = stageScrollKey({ kind: "change", id: "chg-1", proposal: { revision: "r1", walk: { kind: "flow", flowKey: "f1", tick: 2 } } }, "Design", false);
  const walkOther = stageScrollKey({ kind: "change", id: "chg-1", proposal: { revision: "r1", walk: { kind: "flow", flowKey: "f2", tick: 0 } } }, "Design", false);
  assert.equal(walkTick0, walkTick2);
  assert.notEqual(walkTick0, walkOther);
});

test("a build opens only when the workspace can show all exact agreements", () => {
  const bundle = buildSync({
    entryPoints: [path.join(dirname, "src/workspace-build-admission.ts")],
    bundle: true, platform: "node", format: "cjs", write: false,
  });
  const module = { exports: {} };
  vm.runInNewContext(bundle.outputFiles[0].text, { module, exports: module.exports, URL, URLSearchParams });
  const { admissionNotice, designBuildRecovery, visibleAddition } = module.exports;
  const earlier = { change_id: "earlier", request_revision: "earlier-saved" };
  const latest = { change_id: "latest", request_revision: "latest-saved" };
  const base = { change_id: "base", request_revision: "base-saved" };
  const add = { agreements: [earlier, latest] };
  const accepted = { id: "chosen", agreements: [base, earlier, latest] };
  const open = (target) => ({ ...latest, target_progress: { target } });
  assert.equal(visibleAddition(add, open(accepted), accepted), accepted);
  assert.equal(visibleAddition(add, open(accepted), undefined), accepted);
  assert.equal(visibleAddition(add, open({ ...accepted, id: "other" }), accepted), undefined);
  assert.equal(visibleAddition(add, open({ ...accepted, agreements: [latest] }), accepted), undefined);
  assert.equal(visibleAddition(add, open({ ...accepted, agreements: [{ ...earlier, request_revision: "old" }, latest] }), undefined), undefined);
  assert.equal(visibleAddition(add, latest, accepted), undefined);
  const first = { id: "first", agreements: [latest] };
  assert.equal(visibleAddition({ agreements: [latest] }, latest, first), first);

  const request = { agreements: [earlier, latest], base: { kind: "no_open_build" } };
  const refused = admissionNotice(request, { body: { name: "working_copy_busy" }, message: "Build is busy" });
  assert.equal(designBuildRecovery({ ready_agreements: [earlier, latest] }, latest, refused).retry, request);
  assert.equal(designBuildRecovery({ ready_agreements: [earlier, latest] }, earlier, refused).retry, undefined);
  assert.equal(designBuildRecovery({ ready_agreements: [base, earlier, latest] }, latest, refused).retry, undefined);
  assert.equal(designBuildRecovery({ ready_agreements: [], open_build: open(accepted) }, latest, refused), undefined);
  assert.equal(designBuildRecovery({ ready_agreements: [latest] }, latest).label, "Open Work");
});

test("Activity keeps the Tester's recovery after acceptance tests are submitted", () => {
  const bundle = buildSync({
    entryPoints: [path.join(dirname, "src/workspace-stage-activity.ts")],
    bundle: true, platform: "node", format: "cjs", write: false,
  });
  const module = { exports: {} };
  vm.runInNewContext(bundle.outputFiles[0].text, { module, exports: module.exports });
  const { selectStageActivity } = module.exports;
  const role = {
    role: "test_writer", handle: "tester", assignment: "active", active_change_id: "change",
    state: "needs_you", attention: "question", has_terminal: true, terminal_managed: true, availability: "running",
  };
  const target = {
    target: { id: "build", agreements: [{ change_id: "change" }] },
    setup: { progress: { state: "ready" } }, worker_blockers: [], running_attached_workers: [],
  };
  const work = [{
    ...agentActivityFixture(role.handle, "question"),
  }];
  const subject = { type: "build", value: target.target.id };
  const workspace = {
    open_build: { target_progress: target }, team: { roles: [role] },
    activity: [{ subject, work }],
  };
  for (const state of ["assigned", "reported", "accepted"]) {
    const details = { state: "started", target_progress: target, slices: [], test_writer: { tests: { state } } };
    const { buildWork, backgroundWork } = selectStageActivity(
      { kind: "build" }, workspace, null, details, true, false, null,
    );
    if (state === "assigned") {
      assert.equal(buildWork.testerActivity, work[0].actor.value);
      assert.equal(buildWork.testerReport, work[0].actor.value);
      assert.equal(backgroundWork.length, 0);
    } else {
      // A Tester that submitted still owes work until its tests are accepted:
      // Build keeps its actions, and its report stays in Activity.
      assert.equal(buildWork.testerActivity, state === "reported" ? work[0].actor.value : undefined, state);
      assert.equal(buildWork.testerReport, undefined, state);
      assert.equal(backgroundWork[0]?.work[0], work[0], state);
    }
  }
});

test("workspace reads explain known recovery failures and preserve other errors", async (t) => {
  const bundle = buildSync({
    entryPoints: [path.join(dirname, "src/workspace-route.ts")],
    bundle: true, platform: "node", format: "cjs", write: false,
  });
  const module = { exports: {} };
  vm.runInNewContext(bundle.outputFiles[0].text, { module, exports: module.exports, URL, URLSearchParams });
  const { readSelectedChange, readOpenBuild, readBookmarkedVerdict } = module.exports;
  const change = { kind: "change", id: "refunds", proposal: { revision: "current", saved: true } };
  const build = { change_id: change.id, request_revision: change.proposal.revision, target_progress: { target: { id: "target" } } };
  const verdict = { kind: "verdict", id: change.id, runID: "latest", tab: "evidence", evidenceRunID: "earlier" };
  const signal = new AbortController().signal;
  const diagnostics = "Server diagnostic.";
  const result = {
    read_submitted_brief: {},
    get_change: { change_id: change.id, request_revision: change.proposal.revision },
    get_build: {
      build: {
        state: "started", target_progress: build.target_progress,
        test_writer: { tests: { state: "needs_changes" } },
      },
    },
    review_verification: { run_id: verdict.runID, target_id: "target", agreements: [{ change_id: change.id }] },
    list_target_verifications: { runs: [{ run_id: verdict.evidenceRunID, target_id: "target" }] },
  };
  const read = {
    design: async (request) => (await readSelectedChange(
      change, { unreadable: [], designing: [] }, null, signal, request,
      { editingProposal: () => false, observeUpdates: () => {} },
    )).subjectError.message,
    build: async (request) => (await readOpenBuild(build, { targetID: "target" }, signal, request)).subjectError,
    findings: async (request) => (await readOpenBuild(build, { targetID: "target" }, signal, request)).testFindingsError,
    verification: async (request) => (await readBookmarkedVerdict(verdict, signal, request)).error,
  };
  for (const [view, operation, status, name, expected] of [
    ["design", "get_change", 404, "not_found", "Highbay could not find a saved design for this request."],
    ["design", "get_studio_snapshot", 404, "not_found", "Highbay could not find a saved design for this request."],
    ["build", "get_build", 404, "not_found", "Highbay could not find the request for this build."],
    ["findings", "get_test_findings", 404, "not_found", "These test findings are no longer available."],
    ["findings", "get_test_findings", 409, "conflict", "These test findings are no longer available."],
    ["verification", "list_target_verifications", 404, "not_found", "Highbay could not find the build for this verification result."],
    ["verification", "list_target_verifications", 503, "unavailable", "Highbay could not read this build's verification history."],
    ["verification", "review_verification", 404, "not_found", "Highbay could not find this verification result."],
    ["design", "get_studio_snapshot", 404, "unexpected", diagnostics],
    ["findings", "get_test_findings", 500, undefined, diagnostics],
  ]) {
    await t.test(view + " " + operation + " " + name, async () => {
      const request = async (op, payload) => op === operation &&
        (op !== "review_verification" || payload.run_id === verdict.evidenceRunID)
        ? { ok: false, kind: "server", status, message: diagnostics, body: name === undefined ? undefined : { name } }
        : { ok: true, result: result[op] };
      assert.equal(await read[view](request), expected);
    });
  }
  await t.test("design read failure keeps what the requested revision builds on", async () => {
    const basedOn = [{ change_id: "earlier", request_revision: "earlier-1" }];
    const card = { ...result.get_change, based_on: basedOn };
    // Goa encodes an error the service did not name as a fault (500).
    let body = { name: "fault", id: "a1", message: diagnostics, fault: true, temporary: false, timeout: false };
    const failing = async (op) => op === "get_studio_snapshot"
      ? { ok: false, kind: "server", status: body.fault ? 500 : 400, message: diagnostics, body }
      : { ok: true, result: op === "get_change" ? card : result[op] };
    const designRead = (address, latest) => readSelectedChange(address, latest, null, signal, failing,
      { editingProposal: () => false, observeUpdates: () => {} });
    const current = await designRead(change, { unreadable: [], designing: [] });
    assert.equal(current.subjectError.message, diagnostics);
    assert.equal(current.subjectError.failure.kind, "fault");
    assert.deepEqual(JSON.parse(JSON.stringify(current.subjectError.failure.basedOn)), basedOn,
      "the card names what this revision builds on");
    const older = await designRead({ ...change, proposal: { revision: "older", saved: true } }, { unreadable: [], designing: [] });
    assert.equal(older.subjectError.message, diagnostics);
    assert.equal(older.subjectError.failure.kind, "fault");
    assert.ok(older.subjectError.failure.basedOn === undefined, "the card's record is not an older revision's");
    body = { ...body, name: "invalid_request", fault: false };
    const refused = await designRead(change, { unreadable: [], designing: [] });
    assert.equal(refused.subjectError.message, diagnostics, "a named refusal keeps its words for the person");
    assert.equal(refused.subjectError.failure, undefined);
    for (const [row, words] of [
      [{ change_id: change.id, summary: "Cap refunds" }, "Highbay couldn’t read the saved request “Cap refunds”."],
      [{ change_id: change.id }, "Highbay couldn’t read the saved request refunds."],
    ]) {
      const unreadable = await designRead(change, { unreadable: [row], designing: [] });
      assert.equal(unreadable.subjectError.message, words, "an unreadable request is named on its own page");
      assert.equal(unreadable.subjectError.failure.kind, "unreadable");
    }
  });
});

test("terminal OSC 52 decoder accepts UTF-8 writes, rejects read queries, and requires terminal focus", () => {
  const source = fs.readFileSync(path.join(dirname, "src/ui/terminal.tsx"), "utf8");
  assert.equal(source.includes("execCommand"), false, "terminal clipboard must not bypass browser clipboard guards with execCommand");
  const bundle = buildSync({
    entryPoints: [path.join(dirname, "src/ui/terminal.tsx")],
    bundle: true,
    platform: "node",
    format: "cjs",
    write: false,
    external: ["react", "@xterm/xterm", "@xterm/addon-fit"],
  });
  const module = { exports: {} };
  vm.runInNewContext(bundle.outputFiles[0].text, {
    module,
    exports: module.exports,
    require: () => ({}),
    atob,
    TextDecoder,
  });
  const { decodeOsc52Text, canAcceptTerminalOsc52 } = module.exports;

  assert.equal(decodeOsc52Text("c;SGVsbG8g8J+agA=="), "Hello 🚀");
  assert.equal(decodeOsc52Text("p;U2VsZWN0ZWQ=\n"), "Selected");
  assert.equal(decodeOsc52Text("c;?"), null, "OSC 52 read query must be rejected");
  assert.equal(decodeOsc52Text("SGVsbG8="), null, "OSC 52 without selection parameter must be rejected");
  assert.equal(decodeOsc52Text("?"), null, "malformed OSC 52 query must be rejected");
  assert.equal(decodeOsc52Text("c;"), null);
  assert.equal(decodeOsc52Text("c;%%%not-base64%%%"), null);
  assert.equal(canAcceptTerminalOsc52(true, true), true);
  assert.equal(canAcceptTerminalOsc52(false, true), false, "unfocused document must ignore OSC 52");
  assert.equal(canAcceptTerminalOsc52(true, false), false, "unfocused terminal must ignore OSC 52");
});

test("TeamMessageRef helpers identify exact message refs", () => {
  const bundle = buildSync({
    entryPoints: [path.join(dirname, "src/domain/conversation.ts")],
    bundle: true,
    platform: "node",
    format: "cjs",
    write: false,
  });
  const module = { exports: {} };
  vm.runInNewContext(bundle.outputFiles[0].text, { module, exports: module.exports });
  const {
    teamMessageRefID, teamMessageRefKey, teamMessageRefMatches, teamMessageToRef,
  } = module.exports;

  const questionPost = {
    id: "#proj:2", seq: 2, target: "#proj", sender: "highbay", sender_role: "service",
    text: "Should canary rollback require approval?", mentions: [],
    sent_at_ms: 2000,
  };
  const ref = teamMessageToRef(questionPost);

  assert.deepEqual({ ...ref }, { channel: "#proj", seq: 2, sent_at_ms: 2000 });
  assert.equal(teamMessageRefID(ref), "#proj:2");
  assert.equal(teamMessageRefKey(ref), "#proj:2:2000");
  assert.equal(teamMessageRefMatches(questionPost, ref), true);
  assert.equal(teamMessageRefMatches({ ...questionPost, sent_at_ms: 9999 }, ref), false,
    "recreated channel message at same seq with different sent_at_ms must not match old ref");
});

test("markdown renderer supports CommonMark/GFM blocks, safe inline italics, symbol chips, and exact line ranges", () => {
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const React = uiRequire("react");
  const jsxRuntime = uiRequire("react/jsx-runtime");
  const { renderToStaticMarkup } = uiRequire("react-dom/server");
  const bundle = buildSync({
    entryPoints: [path.join(dirname, "src/ui/message-markdown.tsx")],
    bundle: true,
    platform: "node",
    format: "cjs",
    write: false,
    external: ["react", "react/jsx-runtime"],
  });
  const module = { exports: {} };
  vm.runInNewContext(bundle.outputFiles[0].text, {
    module,
    exports: module.exports,
    require: (id) => {
      if (id === "react") return React;
      if (id === "react/jsx-runtime") return jsxRuntime;
      throw new Error(`unexpected require(${id})`);
    },
  });
  const { renderMessageMarkdown } = module.exports;

  const symbols = [];
  const paragraphs = [];
  const sample = [
    "<!-- internal comment -->",
    "##### Deep heading",
    "",
    "Wrapped prose line",
    "continues with *italic*, ***bold italic***, and snake_case_name.",
    "",
    "See @service:intake., @method:intake.ingest_alert, and @event:events.incident.opened).",
    "",
    "3. Third item",
    "   - Nested bullet",
    "",
    "| Col A | Col B |",
    "| :--- | ---: |",
    "| left | right |",
    "## Heading | With Pipe",
  ].join("\n");

  const docHtml = renderToStaticMarkup(
    React.createElement("div", null, renderMessageMarkdown(sample, {
      softBreak: "space",
      stripHtmlComments: true,
      heading: (_text, level, key, content) => React.createElement(`h${level}`, { key }, content),
      symbol: (kind, target, key) => {
        symbols.push(`${kind}:${target}`);
        return React.createElement("span", { key, className: "doc-chip" }, target);
      },
      paragraph: (first, past, key, content) => {
        paragraphs.push([first, past]);
        return React.createElement("p", { key }, content);
      },
    })),
  );

  assert.equal(docHtml.includes("internal comment"), false, "HTML comments must be stripped in document mode");
  assert.ok(docHtml.includes("<h5>Deep heading</h5>"), "h5 heading must render");
  assert.equal(docHtml.includes("<br/>"), false, "softBreak: space must join wrapped lines without <br>");
  assert.ok(docHtml.includes("Wrapped prose line continues with <em>italic</em>"), "wrapped prose and *italic* must render cleanly");
  assert.ok(docHtml.includes("<strong><em>bold italic</em></strong>"), "***bold italic*** must render nested emphasis");
  assert.ok(docHtml.includes("snake_case_name"), "underscores inside identifiers must stay literal");
  assert.equal(docHtml.includes("<em>case</em>"), false, "snake_case must never italicize");
  assert.deepEqual(symbols, [
    "service:intake",
    "method:intake.ingest_alert",
    "event:events.incident.opened",
  ], "@symbol references must stop before trailing punctuation");
  assert.ok(docHtml.includes('<ol start="3">'), "ordered list start index must be preserved");
  assert.ok(docHtml.includes("<ul><li>Nested bullet</li></ul>"), "nested lists must render inside parent list item");
  assert.ok(docHtml.includes("<table>") && docHtml.includes("<h2>Heading | With Pipe</h2>"), "tables must terminate cleanly before headings containing |");
  assert.deepEqual(paragraphs, [[3, 5], [6, 7]], "paragraph line ranges must remain exact for inline editing");

  const chatHtml = renderToStaticMarkup(
    React.createElement("div", null, renderMessageMarkdown("Line one\nLine two", { softBreak: "br" })),
  );
  assert.ok(chatHtml.includes("Line one<br/>Line two"), "channel chat softBreak: br must keep line breaks");

  const quoted = renderToStaticMarkup(renderMessageMarkdown(
    "> Copy \\`&#64;all\\` &amp; &amp;#64;  \n> &#32;&#9;Path\\: send\\-note",
  ));
  assert.ok(quoted.includes("Copy `@all` &amp; &amp;#64;<br/> \tPath: send-note"));
  assert.equal(renderToStaticMarkup(renderMessageMarkdown("`&#64;`")), "<p><code>&amp;#64;</code></p>");

  // Multi-block list items (continuation paragraphs & indented code fences after blank lines),
  // 4-space indented code blocks, dedented fenced blocks, and <https://...> autolinks.
  const listParagraphs = [];
  const complexList = [
    "1. first",
    "",
    "   more about first",
    "2. second",
    "",
    "- step",
    "",
    "  ```sh",
    "  go test",
    "  ```",
    "- next",
    "",
    "Visit <https://goa.design/highbay/>.",
    "",
    "    indentedCode()",
    "",
    "  ```go",
    "  return nil",
    "  ```",
  ].join("\n");
  const complexHtml = renderToStaticMarkup(
    React.createElement("div", null, renderMessageMarkdown(complexList, {
      softBreak: "space",
      stripHtmlComments: true,
      paragraph: (first, past, key, content) => {
        listParagraphs.push([first, past]);
        return React.createElement("p", { key }, content);
      },
    })),
  );
  assert.equal((complexHtml.match(/<ol>/g) ?? []).length, 1, "loose numbered list with continuation paragraph must remain one <ol>");
  assert.ok(complexHtml.includes("<li><p>first</p><p>more about first</p></li><li><p>second</p></li>"),
    "continuation paragraph after blank line must stay inside first <li>: " + complexHtml);
  assert.equal((complexHtml.match(/<ul>/g) ?? []).length, 1, "bullet list with fenced code block must remain one <ul>");
  assert.ok(complexHtml.includes("<code>go test</code>"), "indented code fence inside list item must strip item indent: " + complexHtml);
  assert.ok(complexHtml.includes("<code>indentedCode()</code>"), "4-space indented code block must render as code: " + complexHtml);
  assert.ok(complexHtml.includes("<code>return nil</code>"), "top-level indented code fence must strip fence indent");
  assert.ok(complexHtml.includes('<a href="https://goa.design/highbay/"'), "<https://...> autolink must render as anchor");
  assert.deepEqual(listParagraphs, [[12, 13]], "only the top-level prose paragraph must be offered for editing");
});

test("existing-repository adoption helpers preserve cold start, resolve per-request service targets, and track baseline states", () => {
  const bundle = buildSync({
    entryPoints: [path.join(dirname, "src/domain/adoption.ts")],
    bundle: true,
    platform: "node",
    format: "cjs",
    write: false,
  });
  const module = { exports: {} };
  vm.runInNewContext(bundle.outputFiles[0].text, { module, exports: module.exports });
  const {
    adoptionBlocksStart,
    baselineSummary,
    canStartRepositoryBrief,
    deliveryRowLabel,
    isUnblockedNewWorkspace,
    isUnsupportedRepository,
    needsServiceChoice,
    resolveServiceSelection,
  } = module.exports;

  const commitA = "1111111111111111111111111111111111111111";
  const commitB = "2222222222222222222222222222222222222222";
  const blankNew = {
    repository: { class: "new", source: "working_tree", dirty: false, main_packages: [], findings: [] },
    next_action: "write_request",
  };
  assert.equal(isUnblockedNewWorkspace(undefined), true);
  assert.equal(isUnblockedNewWorkspace(blankNew), true);
  assert.equal(isUnsupportedRepository(blankNew), false);
  assert.equal(canStartRepositoryBrief(blankNew), false);

  const nonGo = {
    repository: {
      class: "not_go",
      source: "working_tree",
      dirty: false,
      main_packages: [],
      findings: [{ code: "missing_go_mod", severity: "blocker", title: "No Go module", detail: "Not a Go repo.", files: noFindingFiles }],
    },
    next_action: "resolve_findings",
  };
  assert.equal(isUnblockedNewWorkspace(nonGo), false);
  assert.equal(isUnsupportedRepository(nonGo), true);
  assert.equal(adoptionBlocksStart(nonGo), true);
  assert.equal(canStartRepositoryBrief(nonGo), false);

  const ambiguousGo = {
    repository: {
      class: "go",
      source: "committed_tree",
      commit: commitA,
      dirty: false,
      module_path: "example.com/shop",
      main_packages: ["cmd/api", "cmd/worker"],
      findings: [{ code: "no_serving_entrypoint", severity: "warning", title: "No server found", detail: "Choose a service.", files: noFindingFiles }],
    },
    next_action: "run_baseline",
  };
  assert.equal(needsServiceChoice(ambiguousGo), true);
  assert.equal(canStartRepositoryBrief(ambiguousGo), true);
  assert.deepEqual(structuredClone(resolveServiceSelection([], undefined)), { type: "new_service", value: {} });
  assert.deepEqual(
    structuredClone(resolveServiceSelection(["cmd/api", "cmd/worker"], undefined)),
    { type: "existing", value: { package_dir: "cmd/api" } },
  );
  assert.deepEqual(
    structuredClone(resolveServiceSelection(["cmd/api", "cmd/worker"], { type: "existing", value: { package_dir: "cmd/worker" } })),
    { type: "existing", value: { package_dir: "cmd/worker" } },
  );
  assert.deepEqual(
    structuredClone(resolveServiceSelection(["cmd/api", "cmd/worker"], { type: "existing", value: { package_dir: "cmd/gone" } })),
    { type: "existing", value: { package_dir: "cmd/api" } },
  );
  assert.deepEqual(
    structuredClone(resolveServiceSelection(["cmd/api"], { type: "new_service", value: {} })),
    { type: "new_service", value: {} },
  );

  const staleBaseline = {
    ...ambiguousGo,
    repository: { ...ambiguousGo.repository, commit: commitB },
    baseline: { op_id: "op1", commit: commitA, module_path: "example.com/shop", state: "passed" },
  };
  const staleSummary = baselineSummary(staleBaseline);
  assert.equal(staleSummary.stale, true);
  assert.equal(staleSummary.badgeLabel, "Outdated");
  assert.ok(staleSummary.detail.includes("1111111") && staleSummary.detail.includes("2222222"));

  const earlierFailure = {
    ...ambiguousGo,
    baseline: { op_id: "op2", commit: commitA, module_path: "example.com/shop", state: "tests_failed" },
  };
  assert.equal(baselineSummary(earlierFailure).detail, "Checked commit 1111111.");
  const retry = baselineSummary({ ...earlierFailure, next_action: "fix_tests" });
  assert.equal(retry.badgeLabel, "Tests failed");
  assert.equal(retry.detail, "Checked commit 1111111. Rerun the tests locally. Commit your fix to test it here.");
  assert.equal(
    baselineSummary({
      ...ambiguousGo,
      next_action: "run_baseline",
      baseline: { op_id: "op3", commit: commitA, module_path: "example.com/shop", state: "setup_failed" },
    }).badgeLabel,
    "Check couldn’t finish",
  );
  const timedOut = {
    ...ambiguousGo,
    baseline: {
      ...earlierFailure.baseline, state: "interrupted", failure_reason: "time_limit",
      message: "helper canceled; call read_check_output for details",
    },
  };
  assert.equal(baselineSummary(timedOut).badgeLabel, "Check timed out");
  assert.match(baselineSummary(timedOut).detail, /reached its time limit/);
  assert.doesNotMatch(baselineSummary(timedOut).detail, /read_check_output/);
  assert.equal(baselineSummary({ ...timedOut, repository: staleBaseline.repository }).badgeLabel, "Outdated");

  // The manual check button explains the idle baseline. Stale evidence and
  // blockers still need their own explanations.
  assert.equal(baselineSummary(ambiguousGo), undefined);
  assert.ok(staleSummary.detail.includes("check it now"));
  // The server does not return resolve_findings for a Go repository with no
  // blocker finding today; the closing sentence stays true for any cause.
  assert.equal(
    baselineSummary({
      ...ambiguousGo,
      next_action: "resolve_findings",
      repository: { ...ambiguousGo.repository, findings: [] },
    }).detail,
    "Highbay checks the baseline tests once the repository is ready.",
  );
  assert.equal(
    baselineSummary({
      ...ambiguousGo,
      next_action: "resolve_findings",
      repository: { ...ambiguousGo.repository, class: "not_go", findings: [] },
    }).detail,
    "There are no Go tests to check in this repository.",
  );

  // Designing-band labels follow the server-projected action before state.
  assert.equal(
    deliveryRowLabel(
      { state: "reading", action: "start", delivery: { commit: commitA, state: "sent" } },
      staleBaseline,
    ),
    "Commit changed",
  );
  assert.equal(
    deliveryRowLabel({ state: "brief_saved", action: "start" }, ambiguousGo),
    "Choose service",
  );
  const savedReader = { state: "reading", action: "none", delivery: { commit: commitA, state: "sent" } };
  const unreadRequest = { ...savedReader, state: "brief_saved" };
  const queuedRequest = { state: "brief_saved", action: "none", delivery: { commit: commitA, state: "queued" } };
  const failedCurrent = {
    ...staleBaseline,
    next_action: "fix_tests",
    baseline: { ...staleBaseline.baseline, commit: commitB, state: "tests_failed" },
  };
  const blockedSetup = [
    [failedCurrent, "Existing tests failed"],
    [{
      ...staleBaseline, next_action: "wait_for_baseline",
      baseline: { ...staleBaseline.baseline, commit: commitB, state: "running" },
    }, "Checking baseline tests before starting"],
    [staleBaseline, "Run baseline tests before starting"],
    [nonGo, "Resolve repository blockers before starting"],
    [{ ...staleBaseline, next_action: "prepare_dependency_update" }, "Update design dependencies before starting"],
  ];
  for (const [setup, heading] of blockedSetup) {
    assert.equal(deliveryRowLabel(savedReader, setup), heading, `a read request waits for ${setup.next_action}`);
    assert.equal(deliveryRowLabel(unreadRequest, setup), heading, `a sent, unread request waits for ${setup.next_action}`);
    assert.equal(deliveryRowLabel(queuedRequest, setup), heading, `a queued request waits for ${setup.next_action}`);
  }
  assert.equal(deliveryRowLabel({ state: "reading", action: "none" }, failedCurrent), "Being drafted");
  assert.equal(deliveryRowLabel({ ...savedReader, state: "proposal" }, failedCurrent), undefined);
  assert.equal(deliveryRowLabel(savedReader, { ...staleBaseline, next_action: "send_request" }), "Being drafted");
  const workingRepair = {
    state: "working",
    base_commit: commitB,
    reason: { type: "failed_baseline", value: failedCurrent.baseline },
    worker_action: "none",
  };
  assert.equal(deliveryRowLabel(savedReader, failedCurrent, workingRepair), "Fixing baseline tests");
  assert.equal(deliveryRowLabel(unreadRequest, failedCurrent, workingRepair), "Fixing baseline tests");
  assert.equal(deliveryRowLabel(queuedRequest, failedCurrent, workingRepair), "Fixing baseline tests");
  assert.equal(
    deliveryRowLabel(unreadRequest, { ...ambiguousGo, next_action: "send_request" }),
    "Sent to Architect",
  );
  assert.equal(
    deliveryRowLabel(
      { ...unreadRequest, delivery: { ...unreadRequest.delivery, state: "sending" } },
      { ...ambiguousGo, next_action: "send_request" },
    ),
    "Sending to Architect",
  );
  assert.equal(
    deliveryRowLabel(
      { state: "brief_saved", action: "retry", delivery: { commit: commitA, state: "retry" } },
      { ...ambiguousGo, next_action: "send_request" },
    ),
    "Needs retry",
  );
});

test("Discover views derive manual actions strictly from server brief.action and keep pure libraries dropdown-free", () => {
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const React = uiRequire("react");
  const jsxRuntime = uiRequire("react/jsx-runtime");
  const { renderToStaticMarkup } = uiRequire("react-dom/server");
  const bundleComponent = (entry) => {
    const bundle = buildSync({
      entryPoints: [path.join(dirname, entry)],
      bundle: true,
      platform: "node",
      format: "cjs",
      write: false,
      external: ["react", "react/jsx-runtime", "react-dom", "@radix-ui/*", "@xterm/*", "../model-viewer/model-viewer.js"],
    });
    const module = { exports: {} };
    vm.runInNewContext(bundle.outputFiles[0].text, {
      module,
      exports: module.exports,
      require: (id) => {
        if (id === "react") return React;
        if (id === "react/jsx-runtime") return jsxRuntime;
        if (id.startsWith("@xterm/") || id.includes("model-viewer")) return {};
        return uiRequire(id);
      },
    });
    return module.exports;
  };
  const { BriefView } = bundleComponent("src/features/brief/brief-view.tsx");
  const { AdoptionPanel, ServiceChoiceSection } = bundleComponent("src/features/project/adoption-panel.tsx");

  const commitA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";
  const commitB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb";
  const passingAdoption = {
    repository: {
      class: "go",
      source: "committed_tree",
      commit: commitA,
      dirty: false,
      module_path: "example.com/orders",
      main_packages: ["cmd/orders"],
      findings: [],
    },
    baseline: { op_id: "0123456789abcdef0123456789abcdef", commit: commitA, module_path: "example.com/orders", state: "passed" },
    next_action: "send_request",
  };
  const idleTeam = {
    team: "orders",
    channel: "#orders",
    roles: [],
    recent_messages: [],
    saved_choices: {},
    max_parallel_builders: 4,
    chorus_status: "connected",
    dismissed_notices: [],
  };
  const baseBriefProps = {
    adoption: passingAdoption,
    team: idleTeam,
    messages: [],
    disabled: false,
    sending: false,
    message: null,
    startingSaved: false,
    startSavedMessage: null,
    activeNote: null,
    sendingNote: false,
    onSend: () => {},
    onStartSaved: () => {},
    onOpenStartingOutput: () => {},
    onStartArchitect: () => {},
    onCorrect: () => {},
    onDraftNote: () => {},
    onCancelNote: () => {},
    onSendNote: () => {},
    onToggleChannel: () => {},
  };

  // Sent-before-read with no running Architect: action is "none" -> zero manual Send/Start buttons.
  const sentBrief = {
    change_id: "chg-sent",
    brief: "Add refund webhooks.",
    attachments: [],
    submitted_at: "2026-12-08T12:00:00Z",
    action: "none",
    delivery: { commit: commitA, state: "sent", service: { type: "existing", value: { package_dir: "cmd/orders" } } },
  };
  const sentHtml = renderToStaticMarkup(React.createElement(BriefView, {
    ...baseBriefProps,
    brief: sentBrief,
  }));
  assert.match(sentHtml, /<h1>Your request<\/h1>/);
  assert.match(sentHtml, /class="stage-subtitle brief-delivery-status">Sent to the Architect\. It hasn’t been opened yet\.<\/p><section class="brief-original"/);
  assert.ok(sentHtml.includes("cmd/orders"), "right rail must show the bound service scope");
  assert.equal(sentHtml.includes("Send to Architect"), false, "durable sent state must never show manual Send");
  assert.equal(sentHtml.includes("Start designing"), false, "durable sent state must never show Start designing");
  const newProjectHtml = renderToStaticMarkup(React.createElement(BriefView, {
    ...baseBriefProps,
    brief: { ...sentBrief, delivery: undefined },
    adoption: {
      repository: { ...passingAdoption.repository, class: "new", commit: undefined },
      next_action: "write_request",
    },
  }));
  assert.match(newProjectHtml, /Add refund webhooks/);
  assert.doesNotMatch(newProjectHtml, /adds the starter files/);
  const attachedHtml = renderToStaticMarkup(React.createElement(BriefView, {
    ...baseBriefProps,
    brief: { ...sentBrief, action: "start", delivery: undefined, architect_read_at: sentBrief.submitted_at },
    adoption: {
      ...passingAdoption,
      repository: { ...passingAdoption.repository, class: "goa_golden_path" },
      next_action: "prepare_service_imports",
    },
    guideWork: {
      role: { role: "guide", handle: "guide-1" },
      subject: { type: "change", value: sentBrief.change_id },
      state: agentActivityFixture("guide-1", "working", [], "Trace how reservations expire").actor.value.state,
    },
  }));
  assert.match(attachedHtml, /class="architect-work"[\s\S]+>Trace how reservations expire</);
  assert.match(attachedHtml, /runs the committed Goa design locally to check service boundaries[\s\S]*>Start designing</);
  const startingHtml = renderToStaticMarkup(React.createElement(BriefView, {
    ...baseBriefProps,
    brief: sentBrief,
    team: { ...idleTeam, roles: [{
      role: "guide", handle: "guide-1", state: "starting", availability: "running",
      attention: "none", assignment: "nothing_owed", has_terminal: true, terminal_managed: true,
    }] },
  }));
  assert.match(startingHtml, /<h1>Your request<\/h1>/);
  const stoppedHtml = renderToStaticMarkup(React.createElement(BriefView, {
    ...baseBriefProps,
    brief: sentBrief,
    team: { ...idleTeam, roles: [{
      role: "guide", handle: "guide-1", state: "ended", availability: "stopped",
      attention: "none", assignment: "nothing_owed", has_terminal: false, terminal_managed: true,
    }] },
  }));
  assert.match(stoppedHtml, /<h1>Your request<\/h1>/);
  assert.equal(stoppedHtml.includes("Start the Architect"), false, "recovery belongs to the activity panel");
  assert.equal(stoppedHtml.includes("Send to Architect"), false, "Start is the only recovery action");
  const waitingHtml = renderToStaticMarkup(React.createElement(BriefView, {
    ...baseBriefProps,
    adoption: undefined,
    brief: { ...sentBrief, action: "retry", delivery: undefined },
    team: { ...idleTeam, roles: [{
      role: "guide", handle: "guide-1", state: "waiting", availability: "running",
      attention: "none", assignment: "nothing_owed", has_terminal: true, terminal_managed: true,
    }] },
  }));
  assert.match(waitingHtml, /<h1>Your request<\/h1>/);
  assert.equal(waitingHtml.includes("Send to Architect"), false, "a reachable Architect already received the request");
  assert.equal(waitingHtml.includes("The Architect is idle"), false, "show one waiting cue");
  const unsentHtml = renderToStaticMarkup(React.createElement(BriefView, {
    ...baseBriefProps,
    adoption: undefined,
    brief: { ...sentBrief, action: "retry", delivery: undefined },
  }));
  assert.match(unsentHtml, />Send to Architect</);
  assert.doesNotMatch(unsentHtml, /Retry test result notice/);


  // Queued on current commit after baseline passed (before automatic claim): action is "none" -> zero manual Send button.
  const queuedHtml = renderToStaticMarkup(React.createElement(BriefView, {
    ...baseBriefProps,
    brief: {
      change_id: "chg-queued",
      brief: "Add refund webhooks.",
      attachments: [],
      submitted_at: "2026-12-08T12:00:00Z",
      action: "none",
      delivery: { commit: commitA, state: "queued" },
    },
  }));
  assert.equal(queuedHtml.includes("Send to Architect"), false, "queued state must never show manual Send");
  assert.equal(queuedHtml.includes("Start designing"), false);

  // An interrupted first delivery still has an explicit action for the saved request.
  const retryHtml = renderToStaticMarkup(React.createElement(BriefView, {
    ...baseBriefProps,
    brief: {
      change_id: "chg-retry",
      brief: "Add refund webhooks.",
      attachments: [],
      submitted_at: "2026-12-08T12:00:00Z",
      action: "retry",
      delivery: { commit: commitA, state: "retry" },
    },
  }));
  assert.match(retryHtml, /could not confirm that the Architect received your saved request\.[\s\S]*>Retry request delivery</);

  const earlyDirection = {
    revision: 1,
    direction: { system_scope: "Refunds publish status.", outcomes: ["See the refund status."] },
  };
  const directReportHtml = renderToStaticMarkup(React.createElement(BriefView, {
    ...baseBriefProps,
    adoption: undefined,
    brief: { ...sentBrief, delivery: undefined, outcomes: earlyDirection },
  }));
  assert.match(directReportHtml, /The Architect reported the scope and outcomes/);
  assert.doesNotMatch(directReportHtml, /The Architect read this request|Send to Architect|Retry request delivery/);

  const earlyRead = { ...sentBrief, architect_read_at: sentBrief.submitted_at, outcomes: earlyDirection };
  const runningArchitect = { ...idleTeam, roles: [{
    role: "guide", handle: "guide-1", state: "waiting", availability: "running",
    attention: "none", assignment: "nothing_owed", has_terminal: true, terminal_managed: true,
  }] };
  for (const architectReadAt of [earlyRead.architect_read_at, undefined]) {
    const resumeHtml = renderToStaticMarkup(React.createElement(BriefView, {
      ...baseBriefProps,
      team: runningArchitect,
      brief: { ...earlyRead, action: "retry", architect_read_at: architectReadAt },
    }));
    assert.match(resumeHtml, /could not confirm that the Architect was told your tests passed\.[\s\S]*>Retry test result notice</);
    assert.doesNotMatch(resumeHtml, /Retry request delivery|Send to Architect/);
    if (architectReadAt === undefined) assert.doesNotMatch(resumeHtml, /The Architect read this request/);
  }
  for (const acceptedProgress of [sentBrief, { ...sentBrief, outcomes: earlyDirection }]) {
    const firstRetryDuringChecks = renderToStaticMarkup(React.createElement(BriefView, {
      ...baseBriefProps,
      team: runningArchitect,
      adoption: { ...passingAdoption, next_action: "wait_for_baseline" },
      brief: { ...acceptedProgress, action: "retry", delivery: { ...sentBrief.delivery, state: "retry" } },
    }));
    assert.match(firstRetryDuringChecks, /Retry request delivery/);
    assert.doesNotMatch(firstRetryDuringChecks, /Retry test result notice/);
  }
  const runningChecksHtml = renderToStaticMarkup(React.createElement(BriefView, {
    ...baseBriefProps,
    team: runningArchitect,
    adoption: { ...passingAdoption, next_action: "wait_for_baseline" },
    brief: earlyRead,
  }));
  assert.match(runningChecksHtml, /The Architect waits for the project checks before drafting/);
  assert.doesNotMatch(runningChecksHtml, /Retry test result notice|Send to Architect/);

  // Stale commit: action is "start" -> shows Start designing for the new commit even when previously read.
  const staleHtml = renderToStaticMarkup(React.createElement(BriefView, {
    ...baseBriefProps,
    adoption: { ...passingAdoption, repository: { ...passingAdoption.repository, commit: commitB }, next_action: "run_baseline" },
    brief: {
      change_id: "chg-stale",
      brief: "Add refund webhooks.",
      attachments: [],
      submitted_at: "2026-12-08T12:00:00Z",
      architect_read_at: "2026-12-08T12:01:00Z",
      action: "start",
      delivery: { commit: commitA, state: "sent" },
    },
  }));
  assert.ok(staleHtml.includes("Repository moved to a newer commit"));
  assert.ok(staleHtml.includes("Start designing"), "start action on newer commit must show Start designing");
  assert.equal(staleHtml.includes("Send to Architect"), false);

  const failedCommit = {
    ...passingAdoption,
    repository: { ...passingAdoption.repository, commit: commitB },
    baseline: { ...passingAdoption.baseline, commit: commitB, state: "tests_failed" },
    next_action: "fix_tests",
  };
  const olderRequest = {
    ...baseBriefProps,
    adoption: failedCommit,
    brief: { ...sentBrief, architect_read_at: "2026-12-08T12:01:00Z" },
    adoptionPanel: React.createElement(AdoptionPanel, {
      adoption: failedCommit,
      inFeatureBrief: true,
      requestSaved: true,
      canStartRepair: true,
      onStartRepair() {},
      onOpenBaselineOutput() {},
    }),
  };
  for (const progress of [
    {},
    { architect_read_at: olderRequest.brief.architect_read_at },
    { architect_read_at: olderRequest.brief.architect_read_at, outcomes: earlyDirection },
  ]) {
    const failedHtml = renderToStaticMarkup(React.createElement(BriefView, {
      ...olderRequest,
      brief: { ...sentBrief, attachments: [{ name: "requirements.txt", size_bytes: 12 }], ...progress },
    }));
    assert.match(failedHtml, /<h1>Existing tests failed<\/h1>/);
    assert.match(failedHtml, /Checked commit <code>bbbbbbb<\/code>/);
    assert.match(failedHtml, /data-variant="primary"[^>]*>View test results<\/button>[\s\S]*Have Highbay fix tests/);
    assert.match(failedHtml, /Commit your fix to test it here\.[\s\S]*Add refund webhooks\.[\s\S]*requirements\.txt/);
    assert.doesNotMatch(failedHtml, /Check for repository changes/);
    assert.equal((failedHtml.match(/class="brief-original"/g) ?? []).length, 1);
    assert.match(failedHtml, /Your request is saved\./);
    assert.doesNotMatch(failedHtml, /The Architect read this request|Start designing|Send to Architect/);
    if (progress.outcomes !== undefined) {
      assert.match(failedHtml, /aria-label="Request a change to system scope"/);
      assert.match(failedHtml, /See the refund status/);
    }
  }
  // The request started on the repair's base, and its checked fix is the
  // current checkout. A new failure on that checkout must lead over its proof.
  const priorFailure = { ...failedCommit.baseline, op_id: "11111111111111111111111111111111", commit: commitA };
  const mergedRepair = {
    repair_id: "earlier-repair", base_commit: commitA, state: "merged", target_branch: "main",
    reason: { type: "failed_baseline", value: priorFailure },
    candidate: { commit: commitB },
  };
  const afterMergedRepair = renderToStaticMarkup(React.createElement(BriefView, {
    ...olderRequest,
    brief: { ...olderRequest.brief, outcomes: earlyDirection },
    activeNote: {
      key: "refund-correction", changeID: sentBrief.change_id, subject: earlyDirection.direction.system_scope,
      context: { kind: "correction", version: { kind: "discover", revision: earlyDirection.revision }, target: ["scope"] },
      words: "Show who requested it.", error: null,
    },
    testRepair: mergedRepair,
    originalRepairEvidence: React.createElement("p", null, "Original tests against the fix"),
  }));
  assert.match(afterMergedRepair, /View test results[\s\S]*aria-label="Earlier repair"[\s\S]*Fix merged on branch/);
  assert.equal((afterMergedRepair.match(/View starting test results/g) ?? []).length, 1);
  assert.match(afterMergedRepair, /aria-label="Earlier repair"[\s\S]*Original tests against the fix/);
  assert.match(afterMergedRepair, /The Architect addresses saved corrections before the first proposal\.[\s\S]*Show who requested it\.[\s\S]*Save correction/);
  assert.doesNotMatch(afterMergedRepair, /A revised proposal comes back for review/);

  const scope = { target: { type: "scope", value: {} } };
  const outcome = { target: { type: "outcome", value: { number: 1 } } };
  const savedFeedback = renderToStaticMarkup(React.createElement(BriefView, {
    ...olderRequest,
    brief: { ...earlyRead, outcomes: { ...earlyDirection, revision: 5 }, feedback: { corrections: [
      { correction_id: "waiting", subject: outcome, original: "See the refund status.",
        text: "Show who requested it.", outcomes_revision: 4, disposition: { type: "pending", value: { subject: outcome } } },
      { correction_id: "edited", subject: scope, original: "Check all payments.", text: "Limit it to refunds.",
        outcomes_revision: 3, disposition: { type: "reworded", value: { wording: earlyDirection.direction.system_scope } } },
      { correction_id: "question", subject: scope, original: "Check all payments.", text: "Refund card payments only.",
        outcomes_revision: 5, disposition: { type: "clarification_requested", value: { reason: "Should gift cards be included?" } } },
    ] } },
  }));
  assert.match(savedFeedback, /aria-label="Request a change to system scope"[^>]*><svg class="icon" data-icon="request"/);
  assert.equal((savedFeedback.match(/class="row-request-legend"/g) ?? []).length, 1,
    "one line names the request icon while a row offers it");
  // With a saved request on every row, no row offers the icon, so no line names it.
  const everyRowWaiting = renderToStaticMarkup(React.createElement(BriefView, {
    ...olderRequest,
    brief: { ...earlyRead, outcomes: { ...earlyDirection, revision: 5 }, feedback: { corrections: [
      { correction_id: "waiting", subject: outcome, original: "See the refund status.",
        text: "Show who requested it.", outcomes_revision: 4, disposition: { type: "pending", value: { subject: outcome } } },
      { correction_id: "waiting-scope", subject: scope, original: "Refunds publish status.",
        text: "Limit it to refunds.", outcomes_revision: 4, disposition: { type: "pending", value: { subject: scope } } },
    ] } },
  }));
  assert.doesNotMatch(everyRowWaiting, /data-icon="request"|row-request-legend/,
    "no line names an icon that no row offers");
  assert.doesNotMatch(savedFeedback, /aria-label="Request a change to outcome 1/);
  assert.match(savedFeedback, /<strong>Requested correction<\/strong><p data-brief-correction-words="true">Show who requested it\.<\/p>/);
  assert.match(savedFeedback, /See the refund status[\s\S]*Outcome 1 correction[\s\S]*Waiting for the Architect[\s\S]*Show who requested it\.[\s\S]*Withdraw correction/);
  assert.match(savedFeedback, /Check all payments\.[\s\S]*Limit it to refunds\.[\s\S]*Updated to/);
  assert.match(savedFeedback, /Needs clarification[\s\S]*Refund card payments only\.[\s\S]*Should gift cards be included\?/);
  assert.doesNotMatch(savedFeedback, /Read full wording/);

  const longCorrection = "Explain how to treat refunds initiated by a store.\n".repeat(30);
  const longOriginal = "Show each refund and the store that initiated it. ".repeat(8).trimEnd();
  const originalSubject = { target: { type: "outcome", value: { number: 2 } } };
  const renderLongFeedback = (disposition, currentWording = longOriginal) => renderToStaticMarkup(React.createElement(BriefView, {
    ...olderRequest,
    brief: {
      ...earlyRead,
      outcomes: { ...earlyDirection, direction: { ...earlyDirection.direction, outcomes: [currentWording] } },
      feedback: {
        corrections: [{ correction_id: "long", subject: originalSubject, original: longOriginal, text: longCorrection,
          outcomes_revision: 2, disposition }],
      },
    },
  }));
  const clarificationFeedback = renderLongFeedback({
    type: "clarification_requested", value: { reason: "Should gift cards be included?" },
  });
  assert.match(clarificationFeedback, /Outcome 2 correction[\s\S]*Needs clarification\. Should gift cards be included\?[\s\S]*Original wording[\s\S]*Requested correction[\s\S]*Replace correction[\s\S]*Withdraw correction[\s\S]*Read full wording/);
  const pending = { type: "pending", value: { subject: outcome } };
  const pendingFeedback = renderLongFeedback(pending);
  assert.equal((pendingFeedback.match(/Show each refund and the store that initiated it/g) ?? []).length, 1);
  assert.match(pendingFeedback, /Outcome 1 correction[\s\S]*Requested correction<\/strong><p data-brief-correction-preview="true">Explain how to treat refunds initiated by a store\. …<\/p>[\s\S]*Read full wording/);
  assert.ok(!pendingFeedback.includes(longOriginal) && !pendingFeedback.includes(longCorrection));
  const changedWording = "Show pending amounts until the card issuer confirms each refund. ".repeat(8).trimEnd();
  assert.ok(renderLongFeedback(pending, changedWording).includes(changedWording));

  const showEarlier = (requestCommit, baseline, testRepair = mergedRepair) =>
    renderToStaticMarkup(React.createElement(BriefView, {
      ...olderRequest,
      adoption: { ...failedCommit, baseline },
      brief: { ...olderRequest.brief, delivery: { ...olderRequest.brief.delivery, commit: requestCommit } },
      testRepair,
    }));
  assert.match(showEarlier(commitB, failedCommit.baseline), /View starting test results/);
  assert.doesNotMatch(showEarlier("c".repeat(40), failedCommit.baseline), /View starting test results/);
  const discardedRepair = { ...mergedRepair, state: "discarded", candidate: undefined };
  assert.doesNotMatch(showEarlier(commitA, priorFailure, discardedRepair), /View starting test results/);
  assert.match(
    showEarlier(commitA, { ...priorFailure, op_id: failedCommit.baseline.op_id }, discardedRepair),
    /View starting test results/,
  );
  const fixingCurrent = renderToStaticMarkup(React.createElement(BriefView, {
    ...olderRequest,
    testRepair: {
      repair_id: "current-repair", base_commit: commitB, state: "working", worker_action: "none",
      reason: { type: "failed_baseline", value: failedCommit.baseline },
    },
  }));
  assert.match(fixingCurrent, /Highbay is fixing the failing tests/);
  assert.match(fixingCurrent, /View test results[\s\S]*Add refund webhooks\./);

  // Pure library with zero main packages shows direct new-service copy and zero dropdown.
  const libHtml = renderToStaticMarkup(React.createElement(ServiceChoiceSection, {
    mainPackages: [],
    value: undefined,
    disabled: false,
    onChange: () => {},
  }));
  assert.ok(libHtml.includes("Add a new service around this module"));
  assert.equal(libHtml.includes("Adopt existing entrypoint"), false);
  assert.equal(libHtml.includes("<select"), false);

  // Non-Go folder notifies and stops without baseline controls.
  const nonGoHtml = renderToStaticMarkup(React.createElement(AdoptionPanel, {
    adoption: {
      repository: {
        class: "not_go",
        source: "working_tree",
        dirty: false,
        main_packages: [],
        findings: [{ code: "missing_go_mod", severity: "blocker", title: "No Go module", detail: "Highbay supports Go backends.", files: noFindingFiles }],
      },
      next_action: "resolve_findings",
    },
    disabled: false,
    startingBaseline: false,
    baselineError: null,
    onRunBaseline: () => {},
    onOpenOutput: () => {},
    onRefresh: () => {},
    renderFindingFiles: () => null,
  }));
  assert.match(nonGoHtml, /<h1[^>]*>No Go module<\/h1>/, "a blocker without a fixed next step keeps the scan's title");
  assert.ok(nonGoHtml.includes("Check again"));
  assert.doesNotMatch(nonGoHtml, /Test this commit/);

  // Blockers take the place of the repository card: what to change, the scan's
  // exact evidence, one Check again, and no baseline card pointing above it.
  const blockerPanel = (findings, extra = {}) => renderToStaticMarkup(React.createElement(AdoptionPanel, {
    adoption: {
      repository: {
        class: "go", source: "committed_tree", commit: "1".repeat(40), dirty: false,
        module_path: "example.com/orders", main_packages: [], findings,
      },
      next_action: "resolve_findings",
    },
    disabled: false, startingBaseline: false, baselineError: null,
    onRunBaseline: () => {}, onOpenOutput: () => {}, onRefresh: () => {}, renderFindingFiles: () => null, ...extra,
  }));
  const goWork = {
    code: "go_work_present", severity: "blocker", title: "Committed Go workspace file present",
    detail: "Highbay tests this module on its own. Stop tracking these files in Git, then commit. You can keep local copies.",
    files: { type: "listed", value: { selection: "go-work-selection", total: 1, preview: [{ path: "go.work", regular: true }] } },
  };
  const goWorkHtml = blockerPanel([goWork, { code: "legacy_goa", severity: "warning", title: "Legacy Goa", detail: "Upgrade later.", files: noFindingFiles }]);
  assert.match(goWorkHtml, /<h1[^>]*>Take Go workspace files out of the commit to continue<\/h1>/, goWorkHtml);
  assert.equal(goWorkHtml.split(goWork.detail).length, 2, "show the scanner's guidance once");
  assert.doesNotMatch(goWorkHtml, /Commit the fix, then check again/);
  assert.match(goWorkHtml, />Check again</);
  assert.doesNotMatch(goWorkHtml, /Your draft will be here/);
  assert.match(blockerPanel([goWork], { hasUnsavedRequest: true }), /Your draft will be here when you can continue/);
  assert.ok(goWorkHtml.includes("example.com/orders") && goWorkHtml.includes("1111111"));
  for (const gone of ["Baseline tests", "Not checked", "above", "Legacy Goa", "Existing Go repository", "Action needed"]) {
    assert.equal(goWorkHtml.includes(gone), false, `the blocker screen leaves out ${gone}`);
  }
  const replace = {
    code: "local_replace", severity: "blocker", title: "Local replacement cannot be read inside this module",
    detail: "These go.mod replacements need a clean relative directory with its own go.mod inside the selected module: example.com/shared.",
    files: noFindingFiles,
  };
  const twoHtml = blockerPanel([goWork, replace]);
  assert.match(twoHtml, /<h1[^>]*>Fix these to continue<\/h1>/, twoHtml);
  assert.match(twoHtml, /<h3>Take Go workspace files out of the commit<\/h3>/);
  assert.match(twoHtml, /<h3>Fix the local replacements in go\.mod<\/h3>/);
  assert.ok(twoHtml.includes(replace.detail), "the replacement instructions remain readable alongside the workspace issue");
  assert.doesNotMatch(twoHtml, /Commit the fixes, then check again/);
  const enclosingHtml = blockerPanel([{
    code: "missing_go_mod", severity: "blocker", title: "Folder is inside an enclosing Go module",
    detail: "Found Go source files here without a local go.mod; open Highbay from the enclosing Go module root at /work/shop.",
    files: noFindingFiles,
  }]);
  assert.match(enclosingHtml, /<h1[^>]*>Folder is inside an enclosing Go module<\/h1>/,
    "a fix that depends on the case keeps the scan's title");
  assert.equal(enclosingHtml.includes("Commit the fix"), false, "opening Highbay from another folder is not a commit");
  assert.match(blockerPanel([goWork], { inFeatureBrief: true }), /<h2[^>]*>Take Go workspace files out of the commit to continue<\/h2>/,
    "under a saved request's own heading the blocker is a section");
  // Before a first commit the scan reads the folder, so a go.work found there
  // has not been committed: the step is to leave it out of that commit.
  const firstCommitHtml = renderToStaticMarkup(React.createElement(AdoptionPanel, {
    adoption: {
      repository: {
        class: "go", source: "working_tree", dirty: true, module_path: "example.com/orders", main_packages: [],
        findings: [
          { code: "no_git_head", severity: "blocker", title: "No commit", detail: "This folder has no commit yet.", files: noFindingFiles },
          { ...goWork, detail: "Highbay tests this module on its own. Leave these paths out of the first commit. You can keep local copies." },
        ],
      },
      next_action: "resolve_findings",
    },
    disabled: false, startingBaseline: false, baselineError: null,
    onRunBaseline: () => {}, onOpenOutput: () => {}, onRefresh: () => Promise.resolve(true), renderFindingFiles: () => null,
  }));
  assert.match(firstCommitHtml, /<h3>Create a first commit<\/h3>/, firstCommitHtml);
  assert.match(firstCommitHtml, /<h3>Leave Go workspace files out of the first commit<\/h3>/);
  assert.match(firstCommitHtml, /Leave these paths out of the first commit\. You can keep local copies\./);
  assert.equal(firstCommitHtml.includes("out of the commit"), false, "nothing is committed yet");
  assert.equal(firstCommitHtml.includes("Commit the fix"), false, "the first commit is itself the step");

  // Optional project assets need no decision here. Findings and the primary
  // test action remain available when the test is the next step.
  const missingAssetsHtml = renderToStaticMarkup(React.createElement(AdoptionPanel, {
    adoption: {
      repository: {
        class: "goa_golden_path",
        source: "committed_tree",
        commit: commitA,
        dirty: false,
        main_packages: [],
        findings: [{
          code: "missing_golden_path_assets", severity: "info",
          title: "Missing Golden Path assets",
          detail: "Highbay can create or update diagram/design.json, eval/go.mod (or highbay verification set) as part of your request.",
          files: noFindingFiles,
        }, {
          code: "non_highbay_eval_dir", severity: "warning",
          title: "Existing eval directory needs review",
          detail: "Choose where to keep your existing evaluation files.",
          files: noFindingFiles,
        }],
      },
      next_action: "run_baseline",
    },
    disabled: false,
    startingBaseline: false,
    baselineError: null,
    primaryBaselineAction: true,
    onRunBaseline: () => {},
    onOpenOutput: () => {},
    onRefresh: () => {},
    renderFindingFiles: () => null,
  }));
  assert.doesNotMatch(missingAssetsHtml, /Missing starting files|Missing Golden Path assets|diagram\/design\.json|verification set/);
  assert.match(missingAssetsHtml, /Existing eval directory needs review/);
  assert.match(missingAssetsHtml, />Existing Goa repository<\/h2>/);
  assert.match(missingAssetsHtml, /class="adoption-baseline"[\s\S]*Runs your tests locally\.[\s\S]*>Test this commit<\/button>/);
  assert.doesNotMatch(missingAssetsHtml, /before submitting a request/);

  // When an inline service picker is visible, AdoptionPanel omits the duplicate
  // no_serving_entrypoint finding and keeps a single baseline badge (no header double badge).
  const compactPanelHtml = renderToStaticMarkup(React.createElement(AdoptionPanel, {
    adoption: {
      repository: {
        class: "go",
        source: "committed_tree",
        commit: commitA,
        dirty: true,
        module_path: "example.com/orders",
        main_packages: ["cmd/orders"],
        findings: [
          { code: "no_serving_entrypoint", severity: "warning", title: "No serving entry point found", detail: "Pick one.", files: noFindingFiles },
          { code: "repository_note", severity: "info", title: "Existing service", detail: "Highbay found a Go module.", files: noFindingFiles },
          { code: "uncommitted_changes", severity: "warning", title: "Uncommitted changes in working tree", detail: "Commit or stash before starting a Build.", files: noFindingFiles },
        ],
      },
      next_action: "run_baseline",
    },
    disabled: false,
    startingBaseline: false,
    baselineError: null,
    hideServiceNotice: true,
    placement: "below",
    onRunBaseline: () => {},
    onOpenOutput: () => {},
    onRefresh: () => {},
  }));
  assert.equal(compactPanelHtml.includes("No serving entry point found"), false, "inline picker must prevent duplicate service notice");
  assert.equal(compactPanelHtml.includes("Baseline needed"), false, "baseline row already shows the single status badge");
  assert.match(compactPanelHtml, /class="adoption-head"[\s\S]*Commit <code>aaaaaaa<\/code>[\s\S]*>Test this commit<\/button><\/div><\/header>/);
  assert.doesNotMatch(compactPanelHtml, />Baseline tests<|Not checked/);
  assert.doesNotMatch(compactPanelHtml, /catch existing failures|file and network access/);
  assert.match(compactPanelHtml, /aria-label="Repository notes" data-quiet="true"/);
  assert.match(compactPanelHtml, /Highbay found a Go module\./);
  assert.match(compactPanelHtml, /Uncommitted changes · Checks use committed files/);
  assert.equal(compactPanelHtml.match(/Uncommitted changes/g)?.length, 1);
  assert.doesNotMatch(compactPanelHtml, /before starting a Build/);
  assert.doesNotMatch(compactPanelHtml, /<details/);

  const embeddedPickerHtml = renderToStaticMarkup(React.createElement(ServiceChoiceSection, {
    mainPackages: ["cmd/orders"],
    value: undefined,
    disabled: false,
    omitHeading: true,
    embedded: true,
    onChange: () => {},
  }));
  assert.equal(embeddedPickerHtml.includes("Choose what Highbay should design"), false, "omitHeading must not repeat the page heading");
  assert.ok(embeddedPickerHtml.includes('data-embedded="true"'));

  const runningSavedProps = {
    adoption: {
      repository: {
        class: "go",
        source: "committed_tree",
        commit: commitA,
        dirty: false,
        module_path: "example.com/orders",
        main_packages: ["cmd/orders"],
        findings: [{ code: "no_serving_entrypoint", severity: "warning", title: "No serving entry point found", detail: "Pick one.", files: noFindingFiles }],
      },
      baseline: { op_id: "0123456789abcdef0123456789abcdef", commit: commitA, module_path: "example.com/orders", state: "running" },
      next_action: "wait_for_baseline",
    },
    disabled: false,
    startingBaseline: false,
    baselineError: null,
    hideServiceNotice: true,
    requestSaved: true,
    onRunBaseline: () => {},
    onOpenOutput: () => {},
    onRefresh: () => {},
  };
  const runningSavedHtml = renderToStaticMarkup(React.createElement(AdoptionPanel, runningSavedProps));
  assert.equal(runningSavedHtml.includes("No serving entry point found"), false, "already-scoped saved request must omit service notice");
  assert.equal(runningSavedHtml.includes("You can write and save your request"), false, "saved request running card must not tell the user to save it again");
  assert.equal(runningSavedHtml.includes("notify the Architect"), false, "saved request running card must stay factual even for standalone checks");
  assert.match(runningSavedHtml, /Checking for existing test failures so you can spot new ones after a change\./);
  assert.equal(runningSavedHtml.match(/\baaaaaaa\b/g)?.length, 1, "the repository heading already names the commit");
  assert.doesNotMatch(runningSavedHtml, /with your file and network access/);

  const passedBaselineHtml = renderToStaticMarkup(React.createElement(AdoptionPanel, {
    ...runningSavedProps,
    adoption: {
      ...runningSavedProps.adoption,
      baseline: {
        ...runningSavedProps.adoption.baseline,
        state: "passed",
        message: "The selected Go module passed go test ./... with GOWORK=off.",
      },
      next_action: "send_request",
    },
  }));
  assert.match(passedBaselineHtml, />Passed</);
  assert.match(passedBaselineHtml, />View check output</);
  assert.doesNotMatch(passedBaselineHtml, /adoption-baseline-copy/);
  assert.doesNotMatch(passedBaselineHtml, /with your file and network access/);

  // WorkspaceStageBody hides the no-serving-entrypoint notice when the saved
  // request has a service and shows why its baseline is running.
  const { WorkspaceStageBody } = bundleComponent("src/workspace-stage-body.tsx");
  const noop = () => {};
  const stageAdoption = {
    repository: {
      class: "go",
      source: "committed_tree",
      commit: commitA,
      dirty: false,
      module_path: "example.com/orders",
      main_packages: ["cmd/orders"],
      findings: [{ code: "no_serving_entrypoint", severity: "warning", title: "No serving entry point found", detail: "Pick a package or add a service.", files: noFindingFiles }],
    },
    baseline: { op_id: "0123456789abcdef0123456789abcdef", commit: commitA, module_path: "example.com/orders", state: "running" },
    next_action: "wait_for_baseline",
  };
  const stageProps = {
    projectName: "orders",
    address: { kind: "change", id: "chg-scoped" },
    workspace: {
      version: "v1",
      team: idleTeam,
      adoption: stageAdoption,
      designing: [],
      merged: [],
      waiting: [],
      unreadable: [],
      ready_proposals: [],
      ready_agreements: [],
      waiting_agreements: [],
      preparing_agreements: [],
      set_aside_agreements: [],
      agreement_summaries: [],
      checkable_merges: [],
    },
    disconnected: false,
    disabled: false,
    buildBusy: false,
    showBuild: false,
    heading: undefined,
    buildTitle: "",
    buildAddress: { kind: "build" },
    buildVerdict: undefined,
    building: false,
    missingAgreementTitle: false,
    agreementRow: () => ({ id: "", title: "", address: { kind: "project" } }),
    included: [],
    waitingAgreements: [],
    preparingAgreements: [],
    setAsideAgreements: [],
    buildDetails: null,
    buildDesign: null,
    testFindings: null,
    testFindingsError: undefined,
    buildError: undefined,
    buildOutcome: undefined,
    buildRecovery: undefined,
    agreementPhase: undefined,
    mergedDesign: null,
    verdict: null,
    verdictError: null,
    verdictActionError: undefined,
    verdictPending: false,
    onSelectVerdictSetAside: noop,
    onMergeVerdict: noop,
    onCheckTargetAgain: noop,
    selected: {
      brief: {
        change_id: "chg-scoped",
        brief: "Add refund alerts.",
        attachments: [],
        submitted_at: "2026-12-08T12:00:00Z",
        action: "none",
        delivery: { commit: commitA, state: "queued", service: { type: "existing", value: { package_dir: "cmd/orders" } } },
      },
    },
    subjectError: null,
    proposalError: null,
    proposalPending: false,
    questionDraft: { choice: "", words: "" },
    unsentAnswer: "",
    onDraftAnswer: noop,
    historyButton: null,
    exportAgreed: async () => ({ ok: false, kind: "network", status: 0, message: "" }),
    documentDrafts: { read: () => ({ markdown: "", write: noop }), status: () => ({ sending: false, accepted: false, error: null, retry: noop }), unsent: () => [], observe: noop, resume: noop, discard: noop },
    buildLaunchDraft: null,
    onChangeBuildLaunchChoice: noop,
    onChangeBuildLaunchPermissions: noop,
    onAgreeProposal: noop,
    onUpdateProposal: noop,
    waking: false,
    wakeMessage: null,
    startingSavedBrief: false,
    startSavedBriefMessage: null,
    savedServiceChoices: {},
    savedStrategyChoices: {},
    onChangeSavedService: noop,
    onChangeSavedStrategy: noop,
    onStartSavedBrief: noop,
    onSendBrief: noop,
    composer: null,
    adoption: {
      state: {
        baseline: { pending: null, error: null },
        repair: { pending: null, error: null },
        confirmedRepairKey: null,
        cleanup: { pending: null, error: null },
        confirmedCleanupKey: null,
        evidence: null,
        diff: { open: false, kind: "repair", subjectID: null, candidateCommit: null, checkOpID: null, fileNames: null, files: [], source: null, loading: false, text: "", nextCursor: undefined, error: null, staleCandidate: false },
        storyReport: { open: false, runID: null, loading: false, run: null, error: null },
      },
      runBaseline: noop,
      openOutput: noop,
      closeEvidence: noop,
      isOutputOpen: () => false,
      openImportFile: noop,
      openImportPath: () => undefined,
      loadMoreOutput: noop,
      startTestRepair: noop,
      approveTestRepair: noop,
      discardTestRepair: noop,
      setRepairConfirmed: noop,
      startLegacyCleanup: noop,
      skipLegacyCleanup: noop,
      approveLegacyCleanup: noop,
      discardLegacyCleanup: noop,
      setCleanupConfirmed: noop,
      openCleanupStoryReport: noop,
      closeCleanupStoryReport: noop,
      openRepairDiff: noop,
      openCleanupDiff: noop,
      openDiffFile: noop,
      closeDiffFile: noop,
      loadMoreRepairDiff: noop,
      reloadRepairDiff: noop,
      closeRepairDiff: noop,
      resetSession: noop,
    },
    serviceTitles: new Map(),
    singleServiceKey: undefined,
    agents: { state: { open: false, tab: "channel", options: null, optionsChecked: true, refreshingOptions: false, optionsError: null }, openChannel: noop, openTerminal: noop, toggleChannel: noop, toggleTerminal: noop, replyToMessage: noop, askArchitect: noop, refreshOptions: noop },
    companion: { state: { designNote: null, sentProposalRequest: null, sendingDesignNote: false, editablePath: undefined, designUpdatePending: false, savingLayout: false, layoutError: null }, openDesignNote: noop, draftDesignNote: noop, closeDesignNote: noop, sendDesignNote: noop, openLiveTrial: noop, copyEditablePath: noop, requestDesignAction: noop, diagramLayoutDraft: undefined, changeDiagramLayout: noop, saveDiagramLayout: noop },
    onNavigate: noop,
    onRefresh: noop,
    onRender: noop,
    onUpdateBuild: noop,
  };
  const scopedStageHtml = renderToStaticMarkup(React.createElement(WorkspaceStageBody, stageProps));
  assert.equal(scopedStageHtml.includes("No serving entry point found"), false,
    "WorkspaceStageBody must suppress the no-entrypoint notice when the open saved request already has a service");
  assert.equal(scopedStageHtml.includes("You can write and save your request"), false,
    "A running baseline should not tell the user to save the request again");
  assert.match(scopedStageHtml, /Checking for existing test failures so you can spot new ones after a change\./);
  assert.ok(scopedStageHtml.includes("cmd/orders"));

  const unscopedBlockedHtml = renderToStaticMarkup(React.createElement(WorkspaceStageBody, {
    ...stageProps,
    workspace: { ...stageProps.workspace, adoption: { ...stageAdoption, next_action: "resolve_findings" } },
    selected: {
      brief: {
        change_id: "chg-unscoped",
        brief: "Add refund alerts.",
        attachments: [],
        submitted_at: "2026-12-08T12:00:00Z",
        action: "none",
      },
    },
  }));
  assert.ok(unscopedBlockedHtml.includes("No serving entry point found"),
    "WorkspaceStageBody must keep the no-entrypoint notice visible when no service picker or saved service is present");
});

test("baseline test repair helpers, controller pagination, and review UI enforce exact-candidate approval and separate proof sections", async () => {
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const React = uiRequire("react");
  const jsxRuntime = uiRequire("react/jsx-runtime");
  const { renderToStaticMarkup } = uiRequire("react-dom/server");
  const bundleModule = (entry) => {
    const built = buildSync({
      entryPoints: [path.join(dirname, entry)],
      bundle: true,
      format: "cjs",
      platform: "node",
      write: false,
      external: ["react", "react/jsx-runtime", "react-dom", "@radix-ui/*", "@xterm/*", "../model-viewer/model-viewer.js"],
    });
    const module = { exports: {} };
    vm.runInNewContext(built.outputFiles[0].text, {
      module,
      exports: module.exports,
      URLSearchParams,
      TextEncoder,
      TextDecoder,
      document: { activeElement: null },
      HTMLElement: class {},
      require: (id) => {
        if (id === "react") return React;
        if (id === "react/jsx-runtime") return jsxRuntime;
        if (id.startsWith("@xterm/") || id.includes("model-viewer")) return {};
        return uiRequire(id);
      },
    });
    return module.exports;
  };
  const {
    baselineRepairUnderway, canStartTestRepair, isActiveTestRepair, partitionRepairFiles,
    repairConfirmationKey, repairHeadingForBrief, repairRowLabel,
    requiresDeliberateRepairConfirmation, settledRepairForRequest,
  } = bundleModule("src/domain/test-repair.ts");
  const { deliveryRowLabel } = bundleModule("src/domain/adoption.ts");
  const { createAdoptionController } = bundleModule("src/workspace-adoption-controller.ts");
  const { AdoptionPanel } = bundleModule("src/features/project/adoption-panel.tsx");
  const { TestRepairPanel, RepairCheckCard, RepairDiffDialog } = bundleModule("src/features/project/test-repair-panel.tsx");
  const { RepairFilePane } = bundleModule("src/features/project/repair-file-pane.tsx");
  const { JSDOM } = uiRequire("jsdom");

  const repairID = "11111111111111111111111111111111";
  const baseCommit = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";
  const candCommitA = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb";
  const candCommitB = "cccccccccccccccccccccccccccccccccccccccc";
  const candOp = "22222222222222222222222222222222";
  const origOp = "33333333333333333333333333333333";
  const failedAdoption = {
    repository: {
      class: "go",
      source: "committed_tree",
      commit: baseCommit,
      dirty: false,
      module_path: "example.com/orders",
      main_packages: ["cmd/orders"],
      findings: [],
    },
    baseline: { op_id: "0123456789abcdef0123456789abcdef", commit: baseCommit, module_path: "example.com/orders", state: "tests_failed" },
    next_action: "fix_tests",
  };
  const pureProdCandidate = {
    commit: candCommitA,
    changed_files: [{ path: "internal/orders/price.go", change: "modified", category: "production" }],
    candidate_check: { op_id: candOp, state: "passed", failed_packages: [], build_failed_packages: [] },
    original_test_proof: { op_id: origOp, state: "passed", failed_packages: [], build_failed_packages: [] },
  };
  const editedTestsCandidate = {
    commit: candCommitA,
    changed_files: [
      { path: "internal/orders/price.go", change: "modified", category: "production" },
      { path: "internal/orders/price_test.go", change: "modified", category: "test" },
      { path: "internal/orders/testdata/case.json", change: "deleted", category: "test" },
      { path: "go.mod", change: "modified", category: "manifest" },
    ],
    candidate_check: { op_id: candOp, state: "passed", failed_packages: [], build_failed_packages: [] },
    original_test_proof: {
      op_id: origOp,
      state: "build_failed",
      failed_packages: [{ package: "example.com/orders/internal/orders", failed_tests: ["TestDiscount"] }],
      build_failed_packages: ["example.com/orders/internal/billing"],
    },
  };
  const readyRepair = {
    repair_id: repairID,
    base_commit: baseCommit,
    target_branch: "main",
    state: "ready_for_approval",
    worker_action: "none",
    candidate: editedTestsCandidate,
    diff_available: true,
    approval: { type: "available", value: {} },
    reason: { type: "failed_baseline", value: failedAdoption.baseline },
  };

  // Domain helper invariants.
  assert.equal(isActiveTestRepair(undefined), false);
  assert.equal(isActiveTestRepair({ ...readyRepair, state: "merged" }), false);
  assert.equal(isActiveTestRepair({ ...readyRepair, state: "discarded" }), false);
  assert.equal(isActiveTestRepair(readyRepair), true);
  assert.equal(canStartTestRepair(failedAdoption, undefined), true);
  assert.equal(canStartTestRepair(failedAdoption, readyRepair), false);
  assert.equal(canStartTestRepair(failedAdoption, { ...readyRepair, state: "discarded" }), true);

  const workingRepair = { ...readyRepair, state: "working" };
  assert.equal(baselineRepairUnderway(workingRepair, failedAdoption), workingRepair);
  assert.equal(baselineRepairUnderway(readyRepair, failedAdoption), undefined, "review keeps its own actions");
  assert.equal(baselineRepairUnderway({ ...workingRepair, worker_action: "resume" }, failedAdoption), undefined);
  const mergedRepair = { ...readyRepair, state: "merged", candidate: pureProdCandidate };
  const discardedRepair = { ...readyRepair, state: "discarded" };
  assert.equal(settledRepairForRequest(mergedRepair, candCommitA, baseCommit), mergedRepair);
  assert.equal(settledRepairForRequest(mergedRepair, candCommitB, baseCommit), undefined, "a later checkout has its own result");
  assert.equal(settledRepairForRequest(mergedRepair, candCommitA, candCommitB), undefined, "another request keeps its own status");
  assert.equal(settledRepairForRequest(discardedRepair, baseCommit, baseCommit), discardedRepair);

  const grouped = partitionRepairFiles(editedTestsCandidate.changed_files);
  assert.equal(grouped.production.length, 1);
  assert.equal(grouped.tests.length, 2);
  assert.equal(grouped.manifests.length, 1);
  assert.equal(requiresDeliberateRepairConfirmation(pureProdCandidate), false);
  assert.equal(requiresDeliberateRepairConfirmation(editedTestsCandidate), true);
  assert.notEqual(
    repairConfirmationKey(readyRepair),
    repairConfirmationKey({ ...readyRepair, candidate: { ...editedTestsCandidate, commit: candCommitB } }),
  );
  assert.equal(
    deliveryRowLabel(
      { state: "brief_saved", action: "none", delivery: { commit: baseCommit, state: "queued" } },
      failedAdoption,
      readyRepair,
    ),
    "Review test fix",
  );

  // Work leads with test output and offers repair only when one can start.
  const canStartHtml = renderToStaticMarkup(React.createElement(AdoptionPanel, {
    adoption: failedAdoption,
    disabled: false,
    startingBaseline: false,
    baselineError: null,
    canStartRepair: true,
    onRunBaseline: () => {},
    onStartRepair: () => {},
    onOpenOutput: () => {},
    onOpenBaselineOutput: () => {},
    onRefresh: () => {},
  }));
  assert.match(canStartHtml, /data-variant="primary"[^>]*>View test results<\/button>[\s\S]*Have Highbay fix tests[\s\S]*Rerun tests/);
  assert.match(canStartHtml, /Commit your fix to test it here\./);
  assert.doesNotMatch(canStartHtml, /Check for repository changes/);
  const activeRepairAdoptionHtml = renderToStaticMarkup(React.createElement(AdoptionPanel, {
    adoption: failedAdoption,
    disabled: false,
    startingBaseline: false,
    baselineError: null,
    canStartRepair: false,
    onRunBaseline: () => {},
    onStartRepair: () => {},
    onOpenOutput: () => {},
    onRefresh: () => {},
  }));
  assert.doesNotMatch(activeRepairAdoptionHtml, /Have Highbay fix tests/);

  const renderRepair = (repair) => renderToStaticMarkup(React.createElement(TestRepairPanel, {
    repair,
    disabled: false,
    pending: null,
    error: null,
    confirmedKey: null,
    onResume: () => {},
    onApprove: () => {},
    onDiscard: () => {},
    onConfirmChange: () => {},
    onOpenDiff: () => {},
    onOpenFile: () => {},
    onOpenOutput: () => {},
    onRefresh: () => {},
  }));
  // An update can fail the design check before the candidate tests start.
  const checkingRepair = {
    ...readyRepair,
    state: "checking",
    approval: { type: "unavailable", value: { reason: "Checks in progress" } },
    candidate: {
      commit: candCommitA,
      changed_files: [{ path: "go.mod", change: "modified", category: "manifest" }],
      candidate_check: { ...pureProdCandidate.candidate_check, state: "running" },
    },
  };
  assert.match(renderRepair(checkingRepair), /Tests on commit \w+ are running/);
  const checkingUpdate = { ...checkingRepair, reason: { type: "dependency_floor", value: { modules: [] } } };
  const updateHtml = renderRepair(checkingUpdate);
  assert.match(updateHtml, /View diff/);
  assert.doesNotMatch(updateHtml, /Approve and merge fix/);
  assert.doesNotMatch(renderRepair({ ...checkingUpdate, diff_available: false }), /View diff/);
  assert.doesNotMatch(updateHtml, /Tests in the update|View update test output/);
  assert.match(updateHtml, /evaluates the committed design before running tests/);
  assert.match(updateHtml, /go\.mod/);

  // A published result can identify which tests are running and expose completed output.
  const proofHtml = renderRepair({
    ...checkingUpdate,
    candidate: {
      ...checkingUpdate.candidate,
      design_check: { state: "passed", message: "Design check passed.", example_locations: [] },
      candidate_check: pureProdCandidate.candidate_check,
      original_test_proof: { ...pureProdCandidate.original_test_proof, state: "running" },
    },
  });
  assert.match(proofHtml, /Design check passed/);
  assert.match(proofHtml, /Tests in the fix passed/);
  assert.match(proofHtml, /View update test output/);
  assert.match(proofHtml, /The original tests from commit \w+ are running/);

  // One execution has one output action, including when its original coverage is incomplete.
  const unchangedCandidate = {
    ...pureProdCandidate,
    original_test_proof: { ...pureProdCandidate.original_test_proof, op_id: candOp },
  };
  const sharedHtml = renderRepair({ ...readyRepair, candidate: unchangedCandidate });
  const sharedReview = JSDOM.fragment(sharedHtml);
  assert.equal(sharedReview.querySelectorAll(".repair-check").length, 1);
  assert.match(sharedHtml, /One run passed using the original tests and fixtures/);
  assert.equal(sharedReview.querySelector('[data-kind="shared"] button').textContent, "View fix test output");
  assert.doesNotMatch(sharedHtml, /View original test output/);
  const incompleteHtml = renderRepair({
    ...readyRepair,
    state: "working",
    approval: { type: "unavailable", value: { reason: "Original coverage is incomplete" } },
    candidate: {
      ...unchangedCandidate,
      original_test_proof: {
        ...unchangedCandidate.original_test_proof,
        state: "setup_failed",
        message: "The candidate no longer discovers an original test package.",
      },
    },
  });
  assert.match(incompleteHtml, /Incomplete proof/);
  assert.match(incompleteHtml, /The candidate tests passed\. The candidate no longer discovers an original test package\./);
  assert.doesNotMatch(incompleteHtml, /Approve and merge fix|View original test output/);

  // TestRepairPanel keeps Original tests, Changed tests and fixtures, and
  // Module dependencies changed distinct, labels build failures clearly, and
  // gates Approve on explicit confirmation bound to the exact candidate commit.
  const unconfirmedHtml = renderRepair(readyRepair);
  assert.ok(unconfirmedHtml.includes("Tests in the fix"));
  assert.ok(unconfirmedHtml.includes("Original tests against the fix"));
  assert.ok(unconfirmedHtml.includes("Changed tests and fixtures"));
  assert.ok(unconfirmedHtml.includes("Module dependencies changed"));
  assert.ok(unconfirmedHtml.includes("Changed production files"));
  const originalCheck = new JSDOM(unconfirmedHtml).window.document.querySelector('[data-kind="original"]');
  assert.equal(originalCheck.querySelector(".repair-copy").textContent, "Used the original tests from commit aaaaaaa.");
  assert.equal(originalCheck.querySelector('[aria-label="Packages that could not build"] li').textContent,
    "example.com/orders/internal/billing");
  assert.equal(originalCheck.querySelector('[aria-label="Packages with failing tests"] li').textContent,
    "example.com/orders/internal/orders: TestDiscount");
  const failedCheckHtml = renderToStaticMarkup(React.createElement(RepairCheckCard, {
    heading: "Tests in the fix", kind: "candidate", commit: candCommitA,
    check: { ...editedTestsCandidate.original_test_proof, state: "failed", build_failed_packages: [] },
    disabled: false, outputButtonLabel: "View fix test output", outputTitle: "Test output for the fix",
    onOpenOutput: () => {},
  }));
  assert.match(failedCheckHtml, /Tests failed<\/span>.*Tested commit bbbbbbb\./);
  assert.match(failedCheckHtml, /aria-label="Packages with failing tests".*TestDiscount/);
  assert.ok(unconfirmedHtml.includes("View fix test output"));
  assert.ok(unconfirmedHtml.includes("View original test output"));
  assert.ok(unconfirmedHtml.includes("View diff"));
  assertAppearsBefore(
    unconfirmedHtml,
    "View diff",
    "Tests in the fix",
    "View diff must appear immediately after the review status, before the evidence blocks",
  );
  assertAppearsBefore(
    unconfirmedHtml,
    "Changed production files",
    "Approve and merge fix",
    "Approve and merge fix must stay below the reviewed evidence",
  );
  assert.match(unconfirmedHtml, /<button[^>]*disabled=""[^>]*>Approve and merge fix<\/button>/,
    "Approve must stay disabled until the owner checks deliberate confirmation");

  const groupedReview = JSDOM.fragment(renderRepair({
    ...readyRepair,
    candidate: { ...editedTestsCandidate, changed_files: [
      ...editedTestsCandidate.changed_files,
      { path: "internal/orders/discount.go", change: "added", category: "production" },
    ] },
  }));
  assert.equal(groupedReview.querySelector(".repair-file-directory").textContent, "internal/orders/");
  assert.equal(groupedReview.querySelector('button[aria-label="Open internal/orders/price.go"]').textContent, "price.go");
  assert.equal(groupedReview.querySelector('button[aria-label="Open internal/orders/discount.go"]').textContent, "discount.go");
  assert.ok(groupedReview.querySelector('[aria-expanded="false"][aria-controls]') === null,
    "a short category keeps every file directly openable");

  const manyChangedTests = Array.from({ length: 2_000 }, (_, index) => ({
    path: `internal/example${index}/status_test.go`, change: "modified", category: "test",
  }));
  const largeRepair = JSDOM.fragment(renderRepair({
    ...readyRepair,
    candidate: { ...editedTestsCandidate, changed_files: manyChangedTests },
  }));
  const largeTestGroup = largeRepair.querySelector('.repair-file-group[data-tone="warning"]');
  assert.match(largeTestGroup.querySelector("h3").textContent, /Changed tests and fixtures.*2,?000/);
  assert.match(largeTestGroup.textContent, /changed or removed existing tests or fixtures/);
  assert.equal(largeTestGroup.querySelectorAll('.repair-file-row').length, 5);
  assert.equal(largeTestGroup.querySelector('.repair-file-row .ui-badge').textContent, "Modified");
  assert.equal(largeTestGroup.querySelector('button[aria-expanded="false"]').textContent, "Browse files");
  assert.match(largeRepair.textContent, /Approve and merge fix/);

  const confirmedHtml = renderToStaticMarkup(React.createElement(TestRepairPanel, {
    repair: readyRepair,
    disabled: false,
    pending: null,
    error: null,
    confirmedKey: repairConfirmationKey(readyRepair),
    onResume: () => {},
    onApprove: () => {},
    onDiscard: () => {},
    onConfirmChange: () => {},
    onOpenDiff: () => {},
    onOpenOutput: () => {},
    onRefresh: () => {},
  }));
  assert.match(confirmedHtml, /<button(?![^>]*disabled)[^>]*>Approve and merge fix<\/button>/,
    "Approve must enable once the exact candidate commit confirmation is checked");

  // Switching to a newer candidate commit invalidates the old confirmation key.
  const movedCandidateHtml = renderToStaticMarkup(React.createElement(TestRepairPanel, {
    repair: { ...readyRepair, candidate: { ...editedTestsCandidate, commit: candCommitB } },
    disabled: false,
    pending: null,
    error: null,
    confirmedKey: repairConfirmationKey(readyRepair),
    onResume: () => {},
    onApprove: () => {},
    onDiscard: () => {},
    onConfirmChange: () => {},
    onOpenDiff: () => {},
    onOpenOutput: () => {},
    onRefresh: () => {},
  }));
  assert.match(movedCandidateHtml, /<button[^>]*disabled=""[^>]*>Approve and merge fix<\/button>/,
    "a newer candidate commit must invalidate confirmation from an earlier commit");

  // Pure production fix with passing original tests needs no checkbox friction.
  const pureProdHtml = renderToStaticMarkup(React.createElement(TestRepairPanel, {
    repair: { ...readyRepair, candidate: pureProdCandidate },
    disabled: false,
    pending: null,
    error: null,
    confirmedKey: null,
    onResume: () => {},
    onApprove: () => {},
    onDiscard: () => {},
    onConfirmChange: () => {},
    onOpenDiff: () => {},
    onOpenOutput: () => {},
    onRefresh: () => {},
  }));
  assert.equal(pureProdHtml.includes("Changed tests and fixtures"), false);
  assert.equal(pureProdHtml.includes('type="checkbox"'), false);
  assert.match(pureProdHtml, /<button(?![^>]*disabled)[^>]*>Approve and merge fix<\/button>/);

  // Production-only edits whose original tests failed or failed to build still
  // require deliberate confirmation before Approve enables.
  const divergedProdOnlyCandidate = {
    ...pureProdCandidate,
    original_test_proof: {
      op_id: "0123456789abcdef0123456789abcde4",
      state: "failed",
      failed_packages: [{ package: "example.com/app/internal/pricing", failed_tests: ["TestDiscount"] }],
      build_failed_packages: [],
    },
  };
  const divergedProdOnlyRepair = { ...readyRepair, candidate: divergedProdOnlyCandidate };
  assert.equal(requiresDeliberateRepairConfirmation(divergedProdOnlyCandidate), true);
  assert.equal(
    requiresDeliberateRepairConfirmation({
      ...divergedProdOnlyCandidate,
      original_test_proof: {
        ...divergedProdOnlyCandidate.original_test_proof,
        state: "build_failed",
        failed_packages: [],
        build_failed_packages: ["example.com/app/internal/pricing"],
      },
    }),
    true,
  );
  const divergedProdOnlyUnconfirmedHtml = renderToStaticMarkup(React.createElement(TestRepairPanel, {
    repair: divergedProdOnlyRepair,
    disabled: false,
    pending: null,
    error: null,
    confirmedKey: null,
    onResume: () => {},
    onApprove: () => {},
    onDiscard: () => {},
    onConfirmChange: () => {},
    onOpenDiff: () => {},
    onOpenOutput: () => {},
    onRefresh: () => {},
  }));
  assert.equal(divergedProdOnlyUnconfirmedHtml.includes("Changed tests and fixtures"), false);
  assert.ok(divergedProdOnlyUnconfirmedHtml.includes('type="checkbox"'),
    "a diverged original proof with no test-file changes must still require deliberate confirmation");
  assert.ok(divergedProdOnlyUnconfirmedHtml.includes("I reviewed the diff and why the original tests did not pass."));
  assert.match(divergedProdOnlyUnconfirmedHtml, /<button[^>]*disabled=""[^>]*>Approve and merge fix<\/button>/,
    "Approve must stay disabled until the owner acknowledges why original tests did not pass");
  const divergedProdOnlyConfirmedHtml = renderToStaticMarkup(React.createElement(TestRepairPanel, {
    repair: divergedProdOnlyRepair,
    disabled: false,
    pending: null,
    error: null,
    confirmedKey: repairConfirmationKey(divergedProdOnlyRepair),
    onResume: () => {},
    onApprove: () => {},
    onDiscard: () => {},
    onConfirmChange: () => {},
    onOpenDiff: () => {},
    onOpenOutput: () => {},
    onRefresh: () => {},
  }));
  assert.match(divergedProdOnlyConfirmedHtml, /<button(?![^>]*disabled)[^>]*>Approve and merge fix<\/button>/);

  // Moved branch / unavailable approval omits Approve, shows the server's exact
  // reason, and keeps evidence + Discard available.
  const unavailableReason = "the project branch moved since this repair started; the checked repair is still available to inspect";
  const unavailableHtml = renderToStaticMarkup(React.createElement(TestRepairPanel, {
    repair: { ...readyRepair, approval: { type: "unavailable", value: { reason: unavailableReason } } },
    disabled: false,
    pending: null,
    error: null,
    confirmedKey: repairConfirmationKey(readyRepair),
    onResume: () => {},
    onApprove: () => {},
    onDiscard: () => {},
    onConfirmChange: () => {},
    onOpenDiff: () => {},
    onOpenOutput: () => {},
    onRefresh: () => {},
  }));
  assert.equal(unavailableHtml.includes("Approve and merge fix"), false,
    "unavailable approval must never render an Approve button");
  assert.ok(unavailableHtml.includes(unavailableReason));
  assertAppearsBefore(
    unavailableHtml,
    unavailableReason,
    "Tests in the fix",
    "the specific unavailable-approval reason must appear with the status before the evidence blocks",
  );
  assertAppearsBefore(
    unavailableHtml,
    "View diff",
    "Tests in the fix",
    "View diff must appear before retained evidence when approval is unavailable",
  );
  assertAppearsBefore(
    unavailableHtml,
    "Discard repair",
    "Tests in the fix",
    "Discard repair must appear alongside View diff before retained evidence when Approve is unavailable",
  );

  // Interrupted repair with retained candidate evidence puts Resume, View diff,
  // and Discard alongside the status before the retained evidence when the
  // server reports worker_action: "resume".
  const interruptedWithCandidateHtml = renderToStaticMarkup(React.createElement(TestRepairPanel, {
    repair: {
      ...readyRepair,
      state: "interrupted",
      worker_action: "resume",
      approval: { type: "unavailable", value: { reason: "repair interrupted" } },
    },
    disabled: false,
    pending: null,
    error: null,
    confirmedKey: null,
    onResume: () => {},
    onApprove: () => {},
    onDiscard: () => {},
    onConfirmChange: () => {},
    onOpenDiff: () => {},
    onOpenOutput: () => {},
    onRefresh: () => {},
  }));
  assertAppearsBefore(
    interruptedWithCandidateHtml,
    "Resume repair",
    "Tests in the fix",
    "Resume repair must appear alongside the interrupted status before retained evidence",
  );
  assertAppearsBefore(
    interruptedWithCandidateHtml,
    "View diff",
    "Tests in the fix",
    "View diff must appear alongside Resume repair before retained evidence",
  );
  assertAppearsBefore(
    interruptedWithCandidateHtml,
    "Discard repair",
    "Tests in the fix",
    "Discard repair must appear alongside Resume repair before retained evidence",
  );

  // Server-owned worker_action drives Resume/Retry directly, including an ended
  // worker while state is still "working", and hides Resume when worker_action is "none".
  const endedWorkingRepair = {
    ...readyRepair,
    state: "working",
    worker_action: "resume",
    candidate: undefined,
    approval: { type: "unavailable", value: { reason: "repair still in progress" } },
  };
  assert.equal(repairHeadingForBrief(endedWorkingRepair), "Baseline test repair needs attention");
  assert.equal(repairRowLabel(endedWorkingRepair), "Test fix needs attention");
  const endedWorkingHtml = renderToStaticMarkup(React.createElement(TestRepairPanel, {
    repair: endedWorkingRepair,
    disabled: false,
    pending: null,
    error: null,
    confirmedKey: null,
    onResume: () => {},
    onApprove: () => {},
    onDiscard: () => {},
    onConfirmChange: () => {},
    onOpenDiff: () => {},
    onOpenOutput: () => {},
    onRefresh: () => {},
  }));
  assert.ok(endedWorkingHtml.includes("Worker stopped"));
  assert.ok(endedWorkingHtml.includes("Resume repair"));
  assert.equal(endedWorkingHtml.includes("Fixing tests"), false);

  const runningWorkingRepair = { ...endedWorkingRepair, worker_action: "none" };
  assert.equal(repairHeadingForBrief(runningWorkingRepair), "Fixing failing baseline tests before starting");
  assert.equal(repairRowLabel(runningWorkingRepair), "Fixing baseline tests");
  const runningWorkingHtml = renderToStaticMarkup(React.createElement(TestRepairPanel, {
    repair: runningWorkingRepair,
    disabled: false,
    pending: null,
    error: null,
    confirmedKey: null,
    onResume: () => {},
    onApprove: () => {},
    onDiscard: () => {},
    onConfirmChange: () => {},
    onOpenDiff: () => {},
    onOpenOutput: () => {},
    onRefresh: () => {},
  }));
  assert.ok(runningWorkingHtml.includes("Fixing tests"));
  assert.equal(runningWorkingHtml.includes("Resume repair"), false);

  const setupFailedRetryHtml = renderToStaticMarkup(React.createElement(TestRepairPanel, {
    repair: { ...endedWorkingRepair, state: "setup_failed", worker_action: "retry" },
    disabled: false,
    pending: null,
    error: null,
    confirmedKey: null,
    onResume: () => {},
    onApprove: () => {},
    onDiscard: () => {},
    onConfirmChange: () => {},
    onOpenDiff: () => {},
    onOpenOutput: () => {},
    onRefresh: () => {},
  }));
  assert.ok(setupFailedRetryHtml.includes("Retry repair"));

  const blockedInterruptedHtml = renderToStaticMarkup(React.createElement(TestRepairPanel, {
    repair: { ...endedWorkingRepair, state: "interrupted", worker_action: "none" },
    disabled: false,
    pending: null,
    error: null,
    confirmedKey: null,
    onResume: () => {},
    onApprove: () => {},
    onDiscard: () => {},
    onConfirmChange: () => {},
    onOpenDiff: () => {},
    onOpenOutput: () => {},
    onRefresh: () => {},
  }));
  assert.equal(blockedInterruptedHtml.includes("Resume repair"), false);
  assert.equal(blockedInterruptedHtml.includes("Retry repair"), false);

  // Controller diff pagination appends same-candidate pages and refuses cross-candidate
  // cursors without concatenating diffs from two different candidates.
  const calls = [];
  let refreshes = 0;
  let currentRepair = checkingRepair;
  const replacementOp = "44444444444444444444444444444444";
  const responses = [
    { ok: true, result: { candidate_commit: candCommitA, check_op_id: candOp, text: "diff page 1\n", next_cursor: "cur-1" } },
    { ok: true, result: { candidate_commit: candCommitA, check_op_id: candOp, text: "diff page 2\n", next_cursor: "cur-2" } },
  ];
  const controller = createAdoptionController({
    closeReference: () => {},
    getCheckedReviews: () => ({ repair: currentRepair, cleanup: undefined }),
    request: async (op, payload) => {
      calls.push({ op, payload });
      return responses.shift();
    },
    refresh: async () => { refreshes += 1; return true; },
    render: () => {},
    canAct: () => true,
    announceStatus: () => {},
  });
  controller.openRepairDiff(repairID);
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(controller.state.diff.text, "diff page 1\n");
  assert.equal(controller.state.diff.candidateCommit, candCommitA);

  controller.loadMoreRepairDiff();
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(controller.state.diff.text, "diff page 1\ndiff page 2\n");
  assert.equal(controller.state.diff.staleCandidate, false);
  currentRepair = readyRepair;
  controller.reconcileWorkspace(failedAdoption, currentRepair, undefined);
  assert.equal(controller.state.diff.text, "diff page 1\ndiff page 2\n", "finishing the same check keeps the pages");

  let resolveOldPage;
  responses.push(new Promise((resolve) => { resolveOldPage = resolve; }));
  controller.loadMoreRepairDiff();
  currentRepair = {
    ...checkingRepair,
    candidate: { ...checkingRepair.candidate, candidate_check: { ...checkingRepair.candidate.candidate_check, op_id: replacementOp } },
  };
  controller.reconcileWorkspace(failedAdoption, currentRepair, undefined);
  assert.equal(controller.state.diff.text, "", "same-commit retry clears the earlier check before its next page arrives");
  resolveOldPage({ ok: true, result: { candidate_commit: candCommitA, check_op_id: candOp, text: "late old page\n" } });
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(controller.state.diff.text, "");
  assert.equal(controller.state.diff.staleCandidate, true);
  assert.equal(controller.state.diff.nextCursor, undefined);

  responses.push({ ok: true, result: { candidate_commit: candCommitA, check_op_id: replacementOp, text: "replacement page 1\n" } });
  controller.reloadRepairDiff();
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(calls.at(-1).payload.cursor, undefined);
  assert.equal(controller.state.diff.text, "replacement page 1\n");
  assert.equal(controller.state.diff.staleCandidate, false);

  // A single-page response can race even before the workspace learns of a new check.
  responses.push({ ok: true, result: { candidate_commit: candCommitA, check_op_id: candOp, text: "unrelated first page\n" } });
  controller.reloadRepairDiff();
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(controller.state.diff.text, "");
  assert.equal(controller.state.diff.staleCandidate, true);
  assert.equal(refreshes, 1);

  // RepairDiffDialog hides Load more diff and offers Reload current diff when stale.
  const staleDiffHtml = renderToStaticMarkup(React.createElement(RepairDiffDialog, {
    diff: {
      open: true,
      kind: "repair",
      subjectID: repairID,
      candidateCommit: candCommitA,
      checkOpID: candOp,
      fileNames: { moduleDirectory: ".", headings: "exact" },
      files: [],
      source: null,
      loading: false,
      text: "diff page 1\n",
      nextCursor: "cur-1",
      error: null,
      staleCandidate: true,
    },
    canReload: true,
    disabled: false,
    onClose: () => {},
    onLoadMore: () => {},
    onReload: () => {},
    onOpenFile: () => {},
    onCloseFile: () => {},
  }));
  assert.ok(staleDiffHtml.includes("Reload current diff"));
  assert.ok(staleDiffHtml.includes("This saved diff is out of date"));
  assert.equal(staleDiffHtml.includes("diff page 1"), false);
  assert.equal(staleDiffHtml.includes("Load more diff"), false);

  // The current diff reads as the fix's or the cleanup's changes, one file at
  // a time; a line the page boundary cut waits for the next page.
  const diffDialog = (kind, text, nextCursor) => renderToStaticMarkup(React.createElement(RepairDiffDialog, {
    diff: {
      open: true, kind, subjectID: repairID, candidateCommit: candCommitA, checkOpID: candOp,
      fileNames: { moduleDirectory: ".", headings: "exact" },
      files: [], source: null, loading: false, text, nextCursor, error: null, staleCandidate: false,
    },
    canReload: false, disabled: false, onClose: () => {}, onLoadMore: () => {}, onReload: () => {},
    onOpenFile: () => {}, onCloseFile: () => {},
  }));
  const firstPage = [
    "diff --git a/internal/orders/price.go b/internal/orders/price.go",
    "index 1111111..2222222 100644", "--- a/internal/orders/price.go", "+++ b/internal/orders/price.go",
    "@@ -1,3 +1,3 @@", "-\treturn old()", "--- a/kept-as-a-removed-line",
    "+++ b/kept-as-an-added-line", "+\treturn next()", " }",
    "diff --git \"a/internal/orders/caf\\303\\251.go\" \"b/internal/orders/caf\\303\\251.go\"",
    "@@ -1 +1 @@", "-old", "+new half",
  ].join("\n");
  const pageHtml = diffDialog("repair", firstPage, "cur-2");
  const page = JSDOM.fragment(pageHtml);
  assert.match(pageHtml, /Changes in the fix/);
  assert.match(pageHtml, /Repair commit <code[^>]*>/);
  assert.deepEqual(Array.from(page.querySelectorAll(".saved-patch-path"), (heading) => heading.textContent),
    ["internal/orders/price.go", "internal/orders/café.go"]);
  assert.deepEqual(Array.from(page.querySelectorAll(".saved-patch-file")[0].querySelectorAll("[data-mark]"),
    (line) => line.dataset.mark), ["hunk", "removed", "removed", "added", "added"],
    "hunk lines that read like headers keep their marks");
  const listedFileText = page.querySelector(".saved-patch-file pre code")?.textContent ?? "";
  assert.ok(listedFileText.includes("--- a/kept-as-a-removed-line") && listedFileText.includes("+++ b/kept-as-an-added-line"));
  assert.doesNotMatch(listedFileText, /index 1111111|--- a\/internal\/orders\/price\.go|\+\+\+ b\/internal\/orders\/price\.go/);
  assert.equal(pageHtml.includes("new half"), false, "the line the page cut waits for the next page");
  assert.ok(pageHtml.includes("Load more diff"));
  const lastPage = diffDialog("repair", firstPage + " done\n", undefined);
  assert.ok(JSDOM.fragment(lastPage).querySelectorAll(".saved-patch-file")[1].textContent.includes("+new half done"));
  const cleanupHtml = diffDialog("cleanup", firstPage + "\n", undefined);
  assert.match(cleanupHtml, /Changes in the cleanup/);
  assert.match(cleanupHtml, /Cleanup commit <code[^>]*>/);
  assert.equal(cleanupHtml.includes("Candidate"), false);
  const quotedEmoji = 'diff --git "a/total-😀\\t.go" "b/total-😀\\t.go"\n';
  const quotedPage = JSDOM.fragment(diffDialog("repair", quotedEmoji, undefined));
  assert.equal(quotedPage.querySelector(".saved-patch-path")?.textContent, String.raw`total-😀\t.go`);
  const metadataPatch = [
    "diff --git a/data.bin b/data.bin", "new file mode 100644", "index 0000000..2222222",
    "--- /dev/null", "+++ b/data.bin", "Binary files /dev/null and b/data.bin differ",
    "diff --git a/run b/run", "old mode 100644", "new mode 100755",
    "diff --git a/link b/link", "index 1111111..2222222 120000",
    "diff --git a/old.go b/new.go", "similarity index 100%", "rename from old.go", "rename to new.go",
    "--- a/old.go", "+++ b/new.go",
  ].join("\n") + "\n";
  const metadataPage = JSDOM.fragment(diffDialog("repair", metadataPatch, undefined));
  const [binary, mode, link, rename] = Array.from(metadataPage.querySelectorAll(".saved-patch-file pre code"),
    (code) => code.textContent);
  assert.match(binary, /new file mode 100644\n--- \/dev\/null\nBinary files \/dev\/null and b\/data\.bin differ/);
  assert.equal(mode, "old mode 100644\nnew mode 100755\n");
  assert.equal(link, "index 1111111..2222222 120000\n");
  assert.match(rename, /similarity index 100%\nrename from old\.go\nrename to new\.go\n--- a\/old\.go\n\+\+\+ b\/new\.go/);



  // A heading names its file from the checked module and opens it in the
  // sheet only when the candidate saved exactly that path. Git names files
  // from the repository root, so the module folder comes off once: in svc,
  // svc/svc/a.go is the module's svc/a.go, never a.go.
  const nestedRepair = {
    ...readyRepair,
    candidate: {
      ...editedTestsCandidate,
      changed_files: [
        { path: "a.go", change: "modified", category: "production" },
        { path: "svc/a.go", change: "modified", category: "production" },
        { path: "internal/café.go", change: "modified", category: "production" },
        { path: "old_test.go", change: "deleted", category: "test" },
      ],
    },
  };
  const nestedPatch = [
    "diff --git a/svc/svc/a.go b/svc/svc/a.go", "@@ -1 +1 @@", "-old", "+new",
    "diff --git a/svc/a.go b/svc/a.go", "@@ -1 +1 @@", "-old", "+new",
    "diff --git \"a/svc/internal/caf\\303\\251.go\" \"b/svc/internal/caf\\303\\251.go\"", "@@ -1 +1 @@", "-old", "+new",
    "diff --git a/svc/old_test.go b/svc/old_test.go", "deleted file mode 100644", "@@ -1 +0,0 @@", "-old",
    "diff --git a/svc/unlisted.go b/svc/unlisted.go", "@@ -1 +1 @@", "-old", "+new",
    "diff --git a/svcx/a.go b/svcx/a.go", "@@ -1 +1 @@", "-old", "+new",
  ].join("\n") + "\n";
  const sheetReads = [];
  let sheetRefreshes = 0;
  let sheetRepair = nestedRepair;
  const sheet = createAdoptionController({
    closeReference: () => {},
    getCheckedReviews: () => ({ repair: sheetRepair, cleanup: undefined }),
    request: (op, payload) => new Promise((resolve) => sheetReads.push({ op, payload, resolve })),
    refresh: async () => { sheetRefreshes += 1; return true; },
    render: () => {},
    canAct: () => true,
    announceStatus: () => {},
  });
  const sheetMarkup = () => renderToStaticMarkup(React.createElement(RepairDiffDialog, {
    diff: sheet.state.diff, canReload: true, disabled: false, onClose: () => {}, onLoadMore: () => {},
    onReload: () => {}, onOpenFile: () => {}, onCloseFile: () => {},
  }));
  const headings = (html) => Array.from(JSDOM.fragment(html).querySelectorAll(".saved-patch-file .saved-patch-path"),
    (heading) => [heading.textContent, heading.querySelector("button[data-patch-file]")?.dataset.patchFile ?? null]);
  const settle = () => new Promise((resolve) => setImmediate(resolve));
  sheet.openRepairDiff(repairID);
  sheetReads.shift().resolve({ ok: true, result: {
    candidate_commit: candCommitA, check_op_id: candOp, module_directory: "svc", file_headings: "exact", text: nestedPatch,
    next_cursor: "cur-2",
  } });
  await settle();
  assert.deepEqual(headings(sheetMarkup()), [
    ["svc/a.go", "svc/a.go"],
    ["a.go", "a.go"],
    ["internal/café.go", "internal/café.go"],
    ["old_test.go", "old_test.go"],
    ["unlisted.go", null],
    ["svcx/a.go", null],
  ], "only the module's folder comes off, once, and only saved files open");
  assert.equal(sheet.state.diff.text, nestedPatch, "the saved diff keeps Git's repository paths");
  assert.deepEqual(headings(renderToStaticMarkup(React.createElement(RepairDiffDialog, {
    diff: { ...sheet.state.diff, fileNames: { moduleDirectory: ".", headings: "exact" } }, canReload: true, disabled: false,
    onClose: () => {}, onLoadMore: () => {}, onReload: () => {}, onOpenFile: () => {}, onCloseFile: () => {},
  }))).slice(0, 2), [["svc/svc/a.go", null], ["svc/a.go", "svc/a.go"]], "a root module keeps the repository path");
  // A diff an earlier build saved proves no file names, so each file keeps
  // the line Git wrote as its heading, with all of its lines, and opens nothing.
  const earlierReads = [];
  const earlierSheet = createAdoptionController({
    closeReference: () => {},
    getCheckedReviews: () => ({ repair: nestedRepair, cleanup: undefined }),
    request: (op, payload) => new Promise((resolve) => earlierReads.push({ op, payload, resolve })),
    refresh: async () => true,
    render: () => {},
    canAct: () => true,
    announceStatus: () => {},
  });
  earlierSheet.openRepairDiff(repairID);
  earlierReads.shift().resolve({ ok: true, result: {
    candidate_commit: candCommitA, check_op_id: candOp, module_directory: "svc", file_headings: "unproven", text: nestedPatch,
  } });
  await settle();
  const earlierMarkup = renderToStaticMarkup(React.createElement(RepairDiffDialog, {
    diff: earlierSheet.state.diff, canReload: true, disabled: false, onClose: () => {}, onLoadMore: () => {},
    onReload: () => {}, onOpenFile: () => {}, onCloseFile: () => {},
  }));
  const gitHeadings = nestedPatch.split("\n").filter((line) => line.startsWith("diff --git "));
  assert.deepEqual(headings(earlierMarkup), gitHeadings.map((line) => [line, null]));
  assert.equal(JSDOM.fragment(earlierMarkup).querySelectorAll(".saved-patch-file pre code").length, gitHeadings.length);
  // Above that diff the sheet lists the candidate's saved files, taken from
  // the review rather than the headings; an exact diff lists none.
  const listedFiles = (html) => Array.from(JSDOM.fragment(html).querySelectorAll(".repair-file-group"), (group) => [
    group.querySelector("h3")?.textContent,
    Array.from(group.querySelectorAll(".repair-file-row button"), (button) => button.getAttribute("aria-label")).sort(),
  ]);
  assert.deepEqual(listedFiles(earlierMarkup), [["Changed files (4)",
    nestedRepair.candidate.changed_files.map((file) => `Open ${file.path}`).sort()]]);
  assert.deepEqual(listedFiles(sheetMarkup()), [], "an exact diff opens files from its headings only");

  // The file opens in the same sheet at the patch's commit, with Back in place
  // of the patch's own actions; the patch stays loaded behind it.
  const nestedOpen = sheet.openDiffFile("svc/a.go");
  assert.equal(sheetReads[0].op, "get_test_repair_file_source");
  assert.deepEqual({ ...sheetReads[0].payload }, { repair_id: repairID, candidate_commit: candCommitA, path: "svc/a.go" });
  sheetReads.shift().resolve({ ok: true, result: {
    commit: candCommitA, path: "svc/a.go", content: { type: "text", value: "package svc\n" },
  } });
  await nestedOpen;
  const openSheet = JSDOM.fragment(sheetMarkup());
  assert.equal(openSheet.querySelector(".saved-patch-source .saved-patch-path")?.textContent, "svc/a.go");
  assert.equal(openSheet.querySelector(".saved-patch-source pre code")?.textContent, "package svc\n");
  assert.match(openSheet.querySelector(".saved-patch-source")?.innerHTML ?? "", new RegExp(`Checked repair <code title="${candCommitA}">`));
  assert.ok(openSheet.querySelector(".saved-patch")?.closest("[hidden]"), "the patch stays mounted but hidden");
  assert.ok(sheetMarkup().includes("Back to all changes"));
  assert.equal(sheetMarkup().includes("Load more diff"), false);
  assert.equal(sheetMarkup().includes("Repair commit"), false, "the open file's version line names the commit once");
  sheet.closeDiffFile();
  assert.equal(sheet.state.diff.source, null);
  assert.ok(JSDOM.fragment(sheetMarkup()).querySelector(".saved-patch")?.closest("[hidden]") === null,
    "the saved patch is present and visible after closing its source");
  assert.ok(sheetMarkup().includes("Load more diff"));

  // A deleted file opens at the starting commit, the version Git removed.
  const deletedOpen = sheet.openDiffFile("old_test.go");
  assert.deepEqual({ ...sheetReads[0].payload }, { repair_id: repairID, candidate_commit: candCommitA, path: "old_test.go" });
  assert.match(sheetMarkup(), new RegExp(`Starting version before deletion <code title="${baseCommit}">`));
  sheetReads.shift().resolve({ ok: true, result: {
    commit: baseCommit, path: "old_test.go", content: { type: "text", value: "package svc_test\n" },
  } });
  await deletedOpen;
  assert.match(sheetMarkup(), new RegExp(`Starting version before deletion <code title="${baseCommit}">`));

  // A newer selection or Back drops a reply still in flight; a path the
  // candidate did not save is never requested.
  const firstPick = sheet.openDiffFile("a.go");
  const secondPick = sheet.openDiffFile("internal/café.go");
  sheetReads[0].resolve({ ok: true, result: { commit: candCommitA, path: "a.go", content: { type: "text", value: "first\n" } } });
  await firstPick;
  assert.equal(sheet.state.diff.source?.read.status, "loading");
  sheetReads[1].resolve({ ok: true, result: {
    commit: candCommitA, path: "internal/café.go", content: { type: "text", value: "second\n" },
  } });
  await secondPick;
  assert.equal(sheet.state.diff.source?.file.path, "internal/café.go");
  assert.equal(sheet.state.diff.source?.read.status, "ready");
  sheetReads.length = 0;
  const backedOut = sheet.openDiffFile("a.go");
  sheet.closeDiffFile();
  sheetReads.shift().resolve({ ok: true, result: { commit: candCommitA, path: "a.go", content: { type: "text", value: "late\n" } } });
  await backedOut;
  assert.equal(sheet.state.diff.source, null);
  void sheet.openDiffFile("unlisted.go");
  assert.equal(sheetReads.length, 0);

  // Two reads of one file can answer out of order; the earlier one is dropped.
  const earlierRead = sheet.openDiffFile("a.go");
  sheet.closeDiffFile();
  const laterRead = sheet.openDiffFile("a.go");
  sheetReads[1].resolve({ ok: true, result: { commit: candCommitA, path: "a.go", content: { type: "text", value: "a\n" } } });
  await laterRead;
  sheetReads[0].resolve({ ok: false, status: 503, message: "Highbay cannot read this repository right now." });
  await earlierRead;
  assert.equal(sheet.state.diff.source?.read.status, "ready");
  sheetReads.length = 0;
  sheet.closeDiffFile();

  // When Git cannot read the repository, the file says so and Back returns to
  // the saved patch, which still reads in full.
  const unreadable = sheet.openDiffFile("a.go");
  sheetReads.shift().resolve({ ok: false, status: 503, message: "Highbay cannot read this repository right now." });
  await unreadable;
  assert.match(sheetMarkup(), /Highbay cannot read this repository right now\./);
  sheet.closeDiffFile();
  assert.equal(sheet.state.diff.text, nestedPatch);
  assert.equal(sheet.state.diff.staleCandidate, false);

  // A same-commit retry replaces the check: the open file and its reply in
  // flight go with the patch, even though Git's bytes did not change.
  const retried = sheet.openDiffFile("a.go");
  sheetRepair = {
    ...nestedRepair,
    candidate: { ...nestedRepair.candidate, candidate_check: { ...nestedRepair.candidate.candidate_check, op_id: replacementOp } },
  };
  sheet.reconcileWorkspace(failedAdoption, sheetRepair, undefined);
  assert.equal(sheet.state.diff.staleCandidate, true);
  assert.equal(sheet.state.diff.source, null);
  sheetReads.shift().resolve({ ok: true, result: { commit: candCommitA, path: "a.go", content: { type: "text", value: "old check\n" } } });
  await retried;
  assert.equal(sheet.state.diff.source, null, "a reply for the replaced check is dropped");
  void sheet.openDiffFile("a.go");
  assert.equal(sheetReads.length, 0, "a stale sheet opens no file");

  // A read the server refuses because the candidate moved makes the sheet stale.
  sheet.reloadRepairDiff();
  sheetReads.shift().resolve({ ok: true, result: {
    candidate_commit: candCommitA, check_op_id: replacementOp, module_directory: "svc", file_headings: "exact", text: nestedPatch,
  } });
  await settle();
  assert.equal(sheet.state.diff.staleCandidate, false);
  const moved = sheet.openDiffFile("a.go");
  sheetReads.shift().resolve({ ok: false, status: 409, message: "Open the current checked candidate." });
  await moved;
  assert.equal(sheet.state.diff.staleCandidate, true);
  assert.equal(sheet.state.diff.source, null);
  assert.equal(sheetRefreshes, 1);
  assert.match(sheetMarkup(), /Reload current diff/);

  // The selected file opens against the checked commit. The latest review or
  // selection may invalidate an in-flight split-file read.
  const selectedFile = { repair_id: repairID, candidate_commit: candCommitA, path: "internal/orders/price.go" };
  const secondFile = { ...selectedFile, path: "internal/orders/price_test.go" };
  const repairFileReads = [];
  const files = createAdoptionController({
    closeReference: () => {},
    request: (op, payload) => new Promise((resolve) => repairFileReads.push({ op, payload, resolve })),
    refresh: async () => true,
    render: () => {},
    canAct: () => true,
    announceStatus: () => {},
  });
  const firstRead = files.openRepairFile(selectedFile);
  assert.equal(repairFileReads[0].op, "get_test_repair_file");
  assert.deepEqual(repairFileReads[0].payload, selectedFile);
  const secondRead = files.openRepairFile(secondFile);
  repairFileReads[1].resolve({ ok: false, status: 409, message: "Open the current checked candidate." });
  await secondRead;
  const patch = "@@ -1 +1 @@\n-\treturn old()\n+\treturn new()";
  const comparison = {
    ...selectedFile, base_commit: baseCommit, change: "modified", category: "production",
    before_kind: "regular", after_kind: "regular", content: { type: "patch", value: patch },
  };
  repairFileReads[0].resolve({ ok: true, result: comparison });
  await firstRead;
  assert.equal(files.state.evidence.file.selected, secondFile);
  assert.equal(files.state.evidence.file.status, "stale");

  const currentRead = files.openRepairFile(selectedFile);
  repairFileReads[2].resolve({ ok: true, result: comparison });
  await currentRead;
  const paneMarkup = (file, source) => renderToStaticMarkup(React.createElement(RepairFilePane, {
    file, source, disabled: false, onClose: () => {}, onReopen: () => {}, onOpenSavedDiff: () => {},
    onOpenSource: () => {}, onBackToComparison: () => {},
  }));
  const pane = JSDOM.fragment(paneMarkup(files.state.evidence.file));
  assert.equal(pane.querySelector("pre code").textContent, patch);
  assert.deepEqual(Array.from(pane.querySelectorAll("[data-mark]"), (line) => line.dataset.mark),
    ["hunk", "removed", "added"]);
  assert.match(paneMarkup({ selected: selectedFile, status: "ready", comparison: {
    ...comparison, content: { type: "omitted", value: "too_large" },
  } }), /This file is too large to compare here\..*Open saved diff/);

  assert.equal(repairFileReads.length, 3, "opening a diff does not fetch whole-file text");
  const entireFile = "package orders\n\n// many lines away from the change\n";
  const fullRead = files.openRepairSource();
  assert.equal(repairFileReads[3].op, "get_test_repair_file_source");
  assert.deepEqual(repairFileReads[3].payload, selectedFile);
  repairFileReads[3].resolve({ ok: true, result: {
    commit: candCommitA, path: selectedFile.path, content: { type: "text", value: entireFile },
  } });
  await fullRead;
  const fullPane = JSDOM.fragment(paneMarkup(files.state.evidence.file, files.state.evidence.source));
  assert.equal(fullPane.querySelector("pre code").textContent, entireFile);
  assert.ok(fullPane.querySelector('button[aria-label="Back to file changes"]'));
  files.showRepairComparison();
  assert.equal(files.state.evidence.source, undefined);
  assert.equal(JSDOM.fragment(paneMarkup(files.state.evidence.file)).querySelector("pre code").textContent, patch);

  const staleSource = files.openRepairSource();
  files.reconcileWorkspace(undefined, { ...readyRepair, candidate: { ...editedTestsCandidate, commit: candCommitB } }, undefined);
  repairFileReads[4].resolve({ ok: true, result: {
    commit: candCommitA, path: selectedFile.path, content: { type: "text", value: entireFile },
  } });
  await staleSource;
  const staleFileMarkup = paneMarkup(files.state.evidence.file, files.state.evidence.source);
  assert.match(staleFileMarkup, /Reopen current review/);
  assert.doesNotMatch(staleFileMarkup, /Open saved diff|return new|many lines away/);
  await files.reopenCheckedReview();
  assert.equal(files.state.evidence, null);

  // Discover links to the Test repair terminal only when the worker needs attention.
  assert.equal(unconfirmedHtml.includes("Open Test repair terminal"), false,
    "quiet running/review repair cards must not add an extra terminal button");
  const attentionHtml = renderToStaticMarkup(React.createElement(TestRepairPanel, {
    repair: { ...readyRepair, state: "working", worker_action: "none", candidate: undefined },
    disabled: false,
    pending: null,
    error: null,
    confirmedKey: null,
    attentionTerminal: { detail: "Test repair worker: Sign-in needed.", onOpen: () => {} },
    onResume: () => {},
    onApprove: () => {},
    onDiscard: () => {},
    onConfirmChange: () => {},
    onOpenDiff: () => {},
    onOpenOutput: () => {},
    onRefresh: () => {},
  }));
  assert.ok(attentionHtml.includes("Open Test repair terminal"));
  assert.ok(attentionHtml.includes("Sign-in needed"));

  // Browser terminal ticket mint always forwards exact agent_handle from TeamRoleState.
  const { createAgentsController } = bundleModule("src/workspace-agents-controller.ts");
  const ticketCalls = [];
  const agentsCtrl = createAgentsController({
    request: async (op, payload) => {
      ticketCalls.push({ op, payload });
      return { ok: true, result: { ticket: "ticket-1234567890abcdef", expires_at: "2026-12-08T23:00:00Z" } };
    },
    refresh: async () => true,
    render: () => {},
    canAct: () => true,
    isSessionActive: () => true,
  });
  const minted = await agentsCtrl.createTerminalTicket(
    {
      role: "test_repair",
      handle: "repair-111111111111111111111111",
      state: "working",
      attention: "none",
      assignment: "unread",
      has_terminal: true,
      terminal_managed: true, availability: "running",
    },
    new AbortController().signal,
  );
  assert.equal(minted.ok, true);
  assert.equal(ticketCalls.length, 1);
  assert.equal(ticketCalls[0].op, "create_terminal_ticket");
  assert.equal(ticketCalls[0].payload.role, "test_repair");
  assert.equal(ticketCalls[0].payload.agent_handle, "repair-111111111111111111111111");
  assert.equal(ticketCalls[0].payload.service_key, undefined);
});

test("migrate-first strategy picker, legacy cleanup review, Story verification report, and post-migration start obey server state", async () => {
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const { JSDOM } = uiRequire("jsdom");
  const React = uiRequire("react");
  const jsxRuntime = uiRequire("react/jsx-runtime");
  const { renderToStaticMarkup } = uiRequire("react-dom/server");
  const bundleModule = (entry) => {
    const built = buildSync({
      entryPoints: [path.join(dirname, entry)],
      bundle: true,
      format: "cjs",
      platform: "node",
      write: false,
      external: ["react", "react/jsx-runtime", "react-dom", "@radix-ui/*", "@xterm/*", "../model-viewer/model-viewer.js"],
    });
    const module = { exports: {} };
    vm.runInNewContext(built.outputFiles[0].text, {
      module,
      exports: module.exports,
      URLSearchParams,
      TextEncoder,
      TextDecoder,
      document: { activeElement: null },
      HTMLElement: class {},
      require: (id) => {
        if (id === "react") return React;
        if (id === "react/jsx-runtime") return jsxRuntime;
        if (id.startsWith("@xterm/") || id.includes("model-viewer")) return {};
        return uiRequire(id);
      },
    });
    return module.exports;
  };
  const { adoptionLeadsProjectHome, deliveryRowLabel, needsAdoptionStrategy } = bundleModule("src/domain/adoption.ts");
  const {
    cleanupConfirmationKey, partitionRetiredFiles, requiresDeliberateCleanupConfirmation,
  } = bundleModule("src/domain/migration.ts");
  const { createAdoptionController } = bundleModule("src/workspace-adoption-controller.ts");
  const { createAgentsController } = bundleModule("src/workspace-agents-controller.ts");
  const { BriefComposer } = bundleModule("src/features/brief/brief-composer.tsx");
  const { StrategyChoiceSection } = bundleModule("src/features/project/adoption-panel.tsx");
  const {
    RepositoryMigrationPanel, CleanupStoryReportDialog,
  } = bundleModule("src/features/project/migration-panel.tsx");
  const { WorkspaceAdoptionCards, WorkspaceBriefStage } = bundleModule("src/workspace-adoption-cards.tsx");
  const { WorkspaceStageBody } = bundleModule("src/workspace-stage-body.tsx");

  const startCommit = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";
  const migrationCommit = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb";
  const cleanupCommitA = "cccccccccccccccccccccccccccccccccccccccc";
  const cleanupCommitB = "dddddddddddddddddddddddddddddddddddddddd";
  const cleanupID = "44444444444444444444444444444444";
  const modOp = "55555555555555555555555555555555";
  const storyRunID = "66666666666666666666666666666666";

  // Strategy selector is shown only for existing Go repos outside Golden Path.
  assert.equal(needsAdoptionStrategy({ repository: { class: "go", source: "committed_tree", dirty: false, main_packages: [], findings: [] }, next_action: "run_baseline" }), true);
  assert.equal(needsAdoptionStrategy({ repository: { class: "goa_off_path", source: "committed_tree", dirty: false, main_packages: [], findings: [] }, next_action: "run_baseline" }), true);
  assert.equal(needsAdoptionStrategy({ repository: { class: "goa_golden_path", source: "committed_tree", dirty: false, main_packages: [], findings: [] }, next_action: "run_baseline" }), false);
  assert.equal(needsAdoptionStrategy({ repository: { class: "new", source: "working_tree", dirty: false, main_packages: [], findings: [] }, next_action: "write_request" }), false);

  const strategyProps = {
    value: "migrate_first",
    disabled: false,
    onChange: () => {},
  };
  const strategyRepository = { class: "goa_off_path", source: "committed_tree", dirty: false, main_packages: [], findings: [] };
  const strategyHtml = renderToStaticMarkup(React.createElement(StrategyChoiceSection, {
    ...strategyProps,
    repository: { ...strategyRepository, outside_service_design_packages: { count: 2, example_dir: "design" } },
  }));
  assert.ok(strategyHtml.includes("Design my change"));
  assert.ok(strategyHtml.includes("Plan a separate migration first"));
  assert.match(strategyHtml, /2 folders outside the service layout, including <code>design\/<\/code>/);
  assert.ok(strategyHtml.includes("Your request waits until it’s merged."));
  const plainStrategyHtml = renderToStaticMarkup(React.createElement(StrategyChoiceSection, {
    ...strategyProps,
    repository: { ...strategyRepository, class: "go" },
  }));
  assert.match(plainStrategyHtml, /no Goa v3 design\. Highbay needs a design to generate API code[\s\S]*Design my change[\s\S]*Plan a separate migration first/);

  const migrateComposerHtml = renderToStaticMarkup(React.createElement(BriefComposer, {
    draft: { key: "k", words: "Add refund alerts", fileNames: [], attempted: false, strategy: "migrate_first" },
    files: [],
    saving: false,
    disabled: false,
    message: null,
    architect: undefined,
    submitLabel: "Start migration",
    launchOptions: null,
    onWords: () => {},
    onFiles: () => {},
    onSubmit: () => {},
  }));
  assert.ok(migrateComposerHtml.includes(">Start migration<"));
  assert.equal(migrateComposerHtml.includes(">Start designing<"), false);

  // Retired file partitioning separates tests/fixtures, workflows/READMEs, and other legacy files.
  const sensitiveFiles = [
    "cmd/legacy/main.go",
    "internal/legacy/calc_test.go",
    "internal/legacy/testdata/gold.json",
    ".github/workflows/legacy.yml",
    "README.md",
  ];
  const grouped = partitionRetiredFiles(sensitiveFiles);
  assert.equal(grouped.tests.length, 2);
  assert.equal(grouped.tests[0], "internal/legacy/calc_test.go");
  assert.equal(grouped.tests[1], "internal/legacy/testdata/gold.json");
  assert.equal(grouped.repoFiles.length, 2);
  assert.equal(grouped.repoFiles[0], ".github/workflows/legacy.yml");
  assert.equal(grouped.repoFiles[1], "README.md");
  assert.equal(grouped.other.length, 1);
  assert.equal(grouped.other[0], "cmd/legacy/main.go");

  const sensitiveCandidate = {
    commit: cleanupCommitA,
    retired_files: sensitiveFiles,
    module_check: { op_id: modOp, state: "passed", failed_packages: [], build_failed_packages: [] },
    story_run_id: storyRunID,
    story_state: "passed",
  };
  const pureCodeCandidate = {
    ...sensitiveCandidate,
    retired_files: ["cmd/legacy/main.go"],
  };
  const testsOnlyCandidate = {
    ...sensitiveCandidate,
    retired_files: ["internal/legacy/testdata/gold.json"],
  };
  const readmeLegacyOnlyCandidate = {
    ...sensitiveCandidate,
    retired_files: ["README-legacy.md"],
  };
  assert.equal(requiresDeliberateCleanupConfirmation(sensitiveCandidate), true);
  assert.equal(requiresDeliberateCleanupConfirmation(testsOnlyCandidate), true,
    "Test/fixture-only cleanup must require deliberate confirmation");
  assert.equal(requiresDeliberateCleanupConfirmation(readmeLegacyOnlyCandidate), true,
    "README* prefix files such as README-legacy.md must require deliberate confirmation");
  assert.deepEqual(Array.from(partitionRetiredFiles(["README-legacy.md"]).repoFiles), ["README-legacy.md"]);
  assert.deepEqual(Array.from(partitionRetiredFiles(["README-legacy.md"]).other), []);
  assert.equal(requiresDeliberateCleanupConfirmation(pureCodeCandidate), false);

  const readyCleanup = {
    cleanup_id: cleanupID,
    state: "ready_for_approval",
    base_commit: migrationCommit,
    worker_action: "none",
    candidate: sensitiveCandidate,
    diff_available: true,
    approval: { type: "available", value: {} },
  };
  const cleanupMigration = {
    feature_change_id: "chg-feature",
    migration_change_id: "chg-migrate",
    starting_commit: startCommit,
    migration_commit: migrationCommit,
    target_branch: "main",
    checkout_commit: migrationCommit,
    state: "cleanup",
    cleanup: readyCleanup,
  };

  // Pre-start cleanup offers Clean up legacy code and Keep legacy code.
  const preCleanupHtml = renderToStaticMarkup(React.createElement(RepositoryMigrationPanel, {
    migration: { ...cleanupMigration, cleanup: undefined },
    disabled: false,
    pending: null,
    error: null,
    confirmedKey: null,
    onStartCleanup: () => {},
    onSkipCleanup: () => {},
    onApproveCleanup: () => {},
    onDiscardCleanup: () => {},
    onConfirmChange: () => {},
    onOpenCleanupDiff: () => {},
    onOpenOutput: () => {},
    onOpenStoryReport: () => {},
    onNavigate: () => {},
    onRefresh: () => {},
  }));
  assert.ok(preCleanupHtml.includes("Clean up legacy code"));
  assert.ok(preCleanupHtml.includes("Keep legacy code"));

  // Ready cleanup with retired tests and workflows puts View diff before evidence,
  // lists both sensitive groups, links to the Story report, and gates Approve on exact commit confirmation.
  const renderCleanupReview = (migration) => renderToStaticMarkup(React.createElement(RepositoryMigrationPanel, {
    migration,
    disabled: false,
    pending: null,
    error: null,
    confirmedKey: null,
    onStartCleanup: () => {},
    onSkipCleanup: () => {},
    onApproveCleanup: () => {},
    onDiscardCleanup: () => {},
    onConfirmChange: () => {},
    onOpenCleanupDiff: () => {},
    onOpenOutput: () => {},
    onOpenStoryReport: () => {},
    onNavigate: () => {},
    onRefresh: () => {},
  }));
  const unconfirmedCleanupHtml = renderCleanupReview(cleanupMigration);
  const runningCleanup = {
    ...readyCleanup, state: "checking", approval: { type: "unavailable", value: { reason: "Checks in progress" } },
    candidate: { ...sensitiveCandidate, module_check: { ...sensitiveCandidate.module_check, state: "running" } },
  };
  assert.match(renderCleanupReview({ ...cleanupMigration, cleanup: runningCleanup }), /View diff/);
  assert.doesNotMatch(renderCleanupReview({ ...cleanupMigration, cleanup: { ...runningCleanup, diff_available: false } }), /View diff/);
  assert.ok(unconfirmedCleanupHtml.includes("View diff"));
  assert.ok(unconfirmedCleanupHtml.includes("View module test output"));
  assert.ok(unconfirmedCleanupHtml.includes("View Story verification report"));
  assert.ok(unconfirmedCleanupHtml.includes("Tests and fixtures to delete"));
  assert.ok(unconfirmedCleanupHtml.includes("Workflows and docs to delete"));
  assert.ok(unconfirmedCleanupHtml.includes("Legacy files to delete"));
  assert.match(unconfirmedCleanupHtml, /Review the retired files and diff before applying the cleanup to main\./);
  assert.equal(Array.from(unconfirmedCleanupHtml.matchAll(/\bReview the (?:retired files|list|diff)\b/g)).length, 1);
  assert.doesNotMatch(unconfirmedCleanupHtml, /Both Go module tests and the accepted migration Story passed/);
  assert.match(unconfirmedCleanupHtml, /removes pre-migration tests or fixtures/);
  assert.match(unconfirmedCleanupHtml, /removed workflows and README files should cover only retired legacy code/);
  assert.match(unconfirmedCleanupHtml, /Only pre-migration files outside protected Golden Path paths can be removed/);
  for (const file of sensitiveFiles) {
    assert.ok(unconfirmedCleanupHtml.includes(`aria-label="Open ${file}"`), `the listed deletion ${file} can open its saved source`);
  }
  const manyRetiredWorkflows = Array.from({ length: 2_000 }, (_, index) => `.github/workflows/example${index}.yaml`);
  const largeCleanup = JSDOM.fragment(renderCleanupReview({
    ...cleanupMigration,
    cleanup: { ...readyCleanup, candidate: { ...sensitiveCandidate, retired_files: manyRetiredWorkflows } },
  }));
  const largeWorkflowGroup = largeCleanup.querySelector('.repair-file-group[data-tone="warning"]');
  assert.match(largeWorkflowGroup.querySelector("h3").textContent, /Workflows and docs to delete.*2,?000/);
  assert.match(largeWorkflowGroup.textContent, /should cover only retired legacy code/);
  assert.equal(largeWorkflowGroup.querySelectorAll('.repair-file-row').length, 5);
  assert.ok(largeWorkflowGroup.querySelector('.repair-file-row .ui-badge') === null,
    "the retired workflow rows have no modification badge");
  assert.equal(largeWorkflowGroup.querySelector('button[aria-expanded="false"]').textContent, "Browse files");
  assert.match(largeCleanup.textContent, /Approve and apply cleanup/);
  const significantNames = ["docs/notes one.md", "docs/notes\tone.md", String.raw`docs/notes\tone.md`];
  const pathLabels = JSDOM.fragment(renderCleanupReview({
    ...cleanupMigration,
    cleanup: { ...readyCleanup, candidate: { ...pureCodeCandidate, retired_files: significantNames } },
  }));
  assert.deepEqual(Array.from(pathLabels.querySelectorAll(".repair-file-row button"), (row) => row.getAttribute("aria-label")), [
    "Open docs/notes one.md", String.raw`Open docs/notes\tone.md`, String.raw`Open docs/notes\\tone.md`,
  ]);
  const retiredReads = [];
  const retired = createAdoptionController({
    closeReference: () => {},
    request: (op, payload) => new Promise((resolve) => retiredReads.push({ op, payload, resolve })),
    refresh: async () => true,
    render: () => {},
    canAct: () => true,
    announceStatus: () => {},
  });
  const deletion = { cleanup_id: cleanupID, candidate_commit: cleanupCommitA, path: "cmd/legacy/main.go" };
  const readingRetired = retired.openCleanupSource(deletion, migrationCommit);
  assert.equal(retiredReads[0].op, "get_legacy_cleanup_file_source");
  assert.deepEqual(retiredReads[0].payload, deletion);
  retired.reconcileWorkspace(undefined, undefined, {
    ...readyCleanup, candidate: { ...readyCleanup.candidate, commit: cleanupCommitB },
  });
  retiredReads[0].resolve({ ok: true, result: { commit: migrationCommit, path: deletion.path,
    content: { type: "text", value: "package main\n" } } });
  await readingRetired;
  assert.equal(retired.state.evidence.source.status, "stale", "late source from an earlier cleanup stays hidden");
  assertAppearsBefore(
    unconfirmedCleanupHtml,
    "View diff",
    "Module tests",
    "View diff must appear immediately below status, before evidence",
  );
  assertAppearsBefore(
    unconfirmedCleanupHtml,
    "Legacy files to delete",
    "Approve and apply cleanup",
    "Approve and apply cleanup must stay below the reviewed evidence",
  );
  assert.match(unconfirmedCleanupHtml, /<button[^>]*disabled=""[^>]*>Approve and apply cleanup<\/button>/);

  const confirmedCleanupHtml = renderToStaticMarkup(React.createElement(RepositoryMigrationPanel, {
    migration: cleanupMigration,
    disabled: false,
    pending: null,
    error: null,
    confirmedKey: cleanupConfirmationKey(readyCleanup),
    onStartCleanup: () => {},
    onSkipCleanup: () => {},
    onApproveCleanup: () => {},
    onDiscardCleanup: () => {},
    onConfirmChange: () => {},
    onOpenCleanupDiff: () => {},
    onOpenOutput: () => {},
    onOpenStoryReport: () => {},
    onNavigate: () => {},
    onRefresh: () => {},
  }));
  assert.match(confirmedCleanupHtml, /<button(?![^>]*disabled)[^>]*>Approve and apply cleanup<\/button>/);

  // Moving candidate commit resets confirmation; pure code deletions need no checkbox.
  const movedCleanupHtml = renderToStaticMarkup(React.createElement(RepositoryMigrationPanel, {
    migration: {
      ...cleanupMigration,
      cleanup: { ...readyCleanup, candidate: { ...sensitiveCandidate, commit: cleanupCommitB } },
    },
    disabled: false,
    pending: null,
    error: null,
    confirmedKey: cleanupConfirmationKey(readyCleanup),
    onStartCleanup: () => {},
    onSkipCleanup: () => {},
    onApproveCleanup: () => {},
    onDiscardCleanup: () => {},
    onConfirmChange: () => {},
    onOpenCleanupDiff: () => {},
    onOpenOutput: () => {},
    onOpenStoryReport: () => {},
    onNavigate: () => {},
    onRefresh: () => {},
  }));
  assert.match(movedCleanupHtml, /<button[^>]*disabled=""[^>]*>Approve and apply cleanup<\/button>/);

  const pureCleanupHtml = renderToStaticMarkup(React.createElement(RepositoryMigrationPanel, {
    migration: { ...cleanupMigration, cleanup: { ...readyCleanup, candidate: pureCodeCandidate } },
    disabled: false,
    pending: null,
    error: null,
    confirmedKey: null,
    onStartCleanup: () => {},
    onSkipCleanup: () => {},
    onApproveCleanup: () => {},
    onDiscardCleanup: () => {},
    onConfirmChange: () => {},
    onOpenCleanupDiff: () => {},
    onOpenOutput: () => {},
    onOpenStoryReport: () => {},
    onNavigate: () => {},
    onRefresh: () => {},
  }));
  assert.equal(pureCleanupHtml.includes('type="checkbox"'), false);
  assert.match(pureCleanupHtml, /<button(?![^>]*disabled)[^>]*>Approve and apply cleanup<\/button>/);

  // Tests-only cleanup and README*-only cleanup each independently require deliberate confirmation.
  const testsOnlyCleanupHtml = renderToStaticMarkup(React.createElement(RepositoryMigrationPanel, {
    migration: { ...cleanupMigration, cleanup: { ...readyCleanup, candidate: testsOnlyCandidate } },
    disabled: false,
    pending: null,
    error: null,
    confirmedKey: null,
    onStartCleanup: () => {},
    onSkipCleanup: () => {},
    onApproveCleanup: () => {},
    onDiscardCleanup: () => {},
    onConfirmChange: () => {},
    onOpenCleanupDiff: () => {},
    onOpenOutput: () => {},
    onOpenStoryReport: () => {},
    onNavigate: () => {},
    onRefresh: () => {},
  }));
  assert.ok(testsOnlyCleanupHtml.includes("Tests and fixtures to delete"));
  assert.ok(testsOnlyCleanupHtml.includes('type="checkbox"'));
  assert.match(testsOnlyCleanupHtml, /<button[^>]*disabled=""[^>]*>Approve and apply cleanup<\/button>/);

  const readmeOnlyCleanupHtml = renderToStaticMarkup(React.createElement(RepositoryMigrationPanel, {
    migration: { ...cleanupMigration, cleanup: { ...readyCleanup, candidate: readmeLegacyOnlyCandidate } },
    disabled: false,
    pending: null,
    error: null,
    confirmedKey: null,
    onStartCleanup: () => {},
    onSkipCleanup: () => {},
    onApproveCleanup: () => {},
    onDiscardCleanup: () => {},
    onConfirmChange: () => {},
    onOpenCleanupDiff: () => {},
    onOpenOutput: () => {},
    onOpenStoryReport: () => {},
    onNavigate: () => {},
    onRefresh: () => {},
  }));
  assert.ok(readmeOnlyCleanupHtml.includes("Workflows and docs to delete"));
  assert.ok(readmeOnlyCleanupHtml.includes("README-legacy.md"));
  assert.ok(readmeOnlyCleanupHtml.includes('type="checkbox"'));
  assert.match(readmeOnlyCleanupHtml, /<button[^>]*disabled=""[^>]*>Approve and apply cleanup<\/button>/);

  // Active working cleanup with worker_action "none" must not render Resume or Retry.
  const activeWorkingCleanupHtml = renderToStaticMarkup(React.createElement(RepositoryMigrationPanel, {
    migration: {
      ...cleanupMigration,
      cleanup: { ...readyCleanup, state: "working", worker_action: "none", approval: { type: "unavailable", value: { reason: "running" } } },
    },
    disabled: false,
    pending: null,
    error: null,
    confirmedKey: null,
    onStartCleanup: () => {},
    onSkipCleanup: () => {},
    onApproveCleanup: () => {},
    onDiscardCleanup: () => {},
    onConfirmChange: () => {},
    onOpenCleanupDiff: () => {},
    onOpenOutput: () => {},
    onOpenStoryReport: () => {},
    onNavigate: () => {},
    onRefresh: () => {},
  }));
  assert.equal(activeWorkingCleanupHtml.includes("Resume cleanup"), false);
  assert.equal(activeWorkingCleanupHtml.includes("Retry cleanup"), false);

  // Setup failure with worker_action "retry" renders Retry cleanup.
  const retryCleanupHtml = renderToStaticMarkup(React.createElement(RepositoryMigrationPanel, {
    migration: {
      ...cleanupMigration,
      cleanup: { ...readyCleanup, state: "setup_failed", worker_action: "retry", candidate: undefined, approval: { type: "unavailable", value: { reason: "setup failed" } } },
    },
    disabled: false,
    pending: null,
    error: null,
    confirmedKey: null,
    onStartCleanup: () => {},
    onSkipCleanup: () => {},
    onApproveCleanup: () => {},
    onDiscardCleanup: () => {},
    onConfirmChange: () => {},
    onOpenCleanupDiff: () => {},
    onOpenOutput: () => {},
    onOpenStoryReport: () => {},
    onNavigate: () => {},
    onRefresh: () => {},
  }));
  assert.ok(retryCleanupHtml.includes("Retry cleanup"));

  // Ended cleanup worker in working state surfaces Worker stopped + Resume cleanup above retained evidence.
  const endedCleanupHtml = renderToStaticMarkup(React.createElement(RepositoryMigrationPanel, {
    migration: {
      ...cleanupMigration,
      cleanup: { ...readyCleanup, state: "working", worker_action: "resume", approval: { type: "unavailable", value: { reason: "stopped" } } },
    },
    disabled: false,
    pending: null,
    error: null,
    confirmedKey: null,
    onStartCleanup: () => {},
    onSkipCleanup: () => {},
    onApproveCleanup: () => {},
    onDiscardCleanup: () => {},
    onConfirmChange: () => {},
    onOpenCleanupDiff: () => {},
    onOpenOutput: () => {},
    onOpenStoryReport: () => {},
    onNavigate: () => {},
    onRefresh: () => {},
  }));
  assert.ok(endedCleanupHtml.includes("Worker stopped"));
  assertAppearsBefore(
    endedCleanupHtml,
    "Resume cleanup",
    "Module tests",
    "Resume cleanup must appear alongside Worker stopped before retained evidence",
  );

  // checkout_changed prints the checkout instruction once (inside the warning alert alongside Check again)
  // and keeps retained cleanup diff inspectable without showing Approve.
  const checkoutPanel = {
    disabled: false,
    pending: null,
    error: null,
    confirmedKey: null,
    onStartCleanup: () => {},
    onSkipCleanup: () => {},
    onApproveCleanup: () => {},
    onDiscardCleanup: () => {},
    onConfirmChange: () => {},
    onOpenCleanupDiff: () => {},
    onOpenOutput: () => {},
    onOpenStoryReport: () => {},
    onNavigate: () => {},
    onRefresh: () => {},
  };
  const movedCheckoutHtml = renderToStaticMarkup(React.createElement(RepositoryMigrationPanel, {
    ...checkoutPanel,
    migration: { ...cleanupMigration, state: "checkout_changed" },
  }));
  assert.equal(movedCheckoutHtml.match(/Continue this migration on branch/g)?.length, 1,
    "checkout_changed must show the branch checkout instruction once alongside Check again");
  assert.ok(movedCheckoutHtml.includes(`<code title="${migrationCommit}">${migrationCommit.slice(0, 7)}</code>`));
  assert.ok(movedCheckoutHtml.includes("Check again"));
  assert.ok(movedCheckoutHtml.includes("View diff"));
  assert.equal(movedCheckoutHtml.includes("Approve and apply cleanup"), false);

  const restoredFolderMarkup = (cleanup) => renderToStaticMarkup(React.createElement(RepositoryMigrationPanel, {
    ...checkoutPanel,
    migration: { ...cleanupMigration, state: "original_folder_required", cleanup },
  }));
  const blockedApproval = restoredFolderMarkup(readyCleanup);
  assert.match(blockedApproval, /Original folder required[\s\S]*highbay stop[\s\S]*put the original folder back[\s\S]*<code>highbay<\/code>/);
  assert.doesNotMatch(blockedApproval, /Continue this migration on branch|Approve and apply cleanup|Keep legacy code/);
  assert.ok(blockedApproval.includes("View diff"));
  const blockedDecision = restoredFolderMarkup({ ...readyCleanup, state: "discarded", message: "Retained folder for recovery." });
  assert.ok(blockedDecision.includes("Retained folder for recovery."));
  assert.doesNotMatch(blockedDecision, /Continue this migration on branch|Clean up legacy code|Keep legacy code/);

  // Designing-band row label reflects migration state on the held feature.
  assert.equal(
    deliveryRowLabel(
      { change_id: "chg-feature", state: "brief_saved", action: "none", delivery: { commit: startCommit, state: "queued", strategy: "migrate_first" } },
      undefined,
      undefined,
      cleanupMigration,
    ),
    "Review legacy cleanup",
  );

  // Post-migration ready feature renders Start designing even when workspace.adoption is absent,
  // and passes strictly (changeID, featureCommit, undefined, undefined) with no stale service/strategy.
  const startedPayloads = [];
  const readyMigration = {
    ...cleanupMigration,
    state: "ready",
    feature_commit: cleanupCommitA,
    cleanup: { ...readyCleanup, state: "merged" },
  };
  const briefStageProps = {
    brief: {
      change_id: "chg-feature",
      brief: "Add refund alerts.",
      attachments: [],
      submitted_at: "2026-12-08T12:00:00Z",
      action: "start",
      delivery: {
        commit: startCommit,
        state: "queued",
        strategy: "migrate_first",
        service: { type: "existing", value: { package_dir: "cmd/legacy" } },
      },
    },
    workspaceAdoption: undefined,
    testRepair: undefined,
    migration: readyMigration,
    team: { team: "orders", channel: "#orders", roles: [], recent_messages: [], conversation_version: "1", saved_choices: {}, dismissed_notices: [], chorus_status: "connected", parallel_builder_limit: 1 },
    messages: [],
    adoption: createAdoptionController({
      closeReference: () => {},
      request: async () => ({ ok: true, result: {} }),
      refresh: async () => true,
      render: () => {},
      canAct: () => true,
      announceStatus: () => {},
    }),
    disabled: false,
    waking: false,
    wakeMessage: null,
    startingSavedBrief: false,
    startSavedBriefMessage: null,
    savedServiceChoices: { "chg-feature": { type: "existing", value: { package_dir: "cmd/legacy" } } },
    savedStrategyChoices: { "chg-feature": "migrate_first" },
    activeNote: null,
    sendingNote: false,
    agentsChannelOpen: false,
    onChangeSavedService: () => {},
    onChangeSavedStrategy: () => {},
    onStartSavedBrief: (...args) => startedPayloads.push(args),
    onSendBrief: () => {},
    onCorrect: () => {},
    onDraftNote: () => {},
    onCancelNote: () => {},
    onSendNote: () => {},
    onOpenTerminal: () => {},
    onToggleChannel: () => {},
    onToggleTerminal: () => {},
    onReplyMessage: () => {},
    onNavigate: () => {},
    onRefresh: () => {},
  };
  const readyBriefElement = WorkspaceBriefStage(briefStageProps);
  const reviewAdoption = importReviewFixture(migrationCommit);
  const pending = {
    ...briefStageProps, migration: undefined, workspaceAdoption: reviewAdoption,
    brief: { ...briefStageProps.brief, delivery: { commit: startCommit, state: "queued" } },
  };
  const queued = WorkspaceBriefStage(pending);
  const checkedCommit = {
    ...pending,
    brief: { ...pending.brief, attachments: [{ name: "refund.csv", size_bytes: 80 }],
      delivery: { commit: migrationCommit, strategy: "adopt_with_request", state: "queued" } },
    workspaceAdoption: { repository: reviewAdoption.repository, baseline: reviewAdoption.baseline, next_action: "prepare_service_imports" },
  };
  const prepare = renderToStaticMarkup(WorkspaceBriefStage(checkedCommit));
  assert.match(prepare, /locally to check service boundaries[\s\S]*>Start designing</);
  assert.doesNotMatch(prepare, /Design my change|send it to the Architect/);
  const checking = {
    ...checkedCommit, brief: { ...checkedCommit.brief, action: "none" },
    workspaceAdoption: { ...checkedCommit.workspaceAdoption, next_action: "checking_service_imports" },
  };
  const active = renderToStaticMarkup(WorkspaceBriefStage(checking));
  assert.match(active, /Checking service boundaries/);
  assert.match(active, /comparing service imports with the committed Goa design/);
  assert.doesNotMatch(active, /Start designing|Send to Architect|Checking baseline tests/);
  assert.equal(deliveryRowLabel({ ...checking.brief, state: "brief_saved" }, checking.workspaceAdoption), "Checking service boundaries");
  const serverDiagnostic = "Code generation failed while loading the design module dependencies.\n" +
    "In the folder that holds go.mod, run: go get goa.design/story@v1.2.3, then try again.\n" +
    "Commit any fixes, then retry.";
  const failed = {
    ...checkedCommit, workspaceAdoption: { ...checkedCommit.workspaceAdoption, next_action: "retry_service_imports",
      import_check_failure: { message: serverDiagnostic } },
  };
  const retry = WorkspaceBriefStage(failed);
  const retryMarkup = renderToStaticMarkup(retry);
  assert.ok(retryMarkup.includes(serverDiagnostic), "full multiline server phase and remedy must survive intact");
  assert.match(retryMarkup, /refund.csv/);
  assert.match(retryMarkup, /locally to check service boundaries[\s\S]*>Retry boundary check<[\s\S]*>Check again</);
  assert.match(retryMarkup, />View baseline test output</);
  assert.doesNotMatch(retryMarkup, />View check output<|Design my change|Send to Architect/);
  retry.props.onStartSaved();
  assert.deepEqual(startedPayloads.pop(), ["chg-feature", migrationCommit, undefined, "adopt_with_request"]);

  // ProjectHome leads with the failed service boundary check, preserves the saved feature, and wires explicit retry.
  assert.equal(adoptionLeadsProjectHome(failed.workspaceAdoption, undefined, false), true);
  assert.equal(adoptionLeadsProjectHome(undefined, { state: "discarded", message: "Files were kept." }, false), false);
  assert.equal(adoptionLeadsProjectHome(undefined, { state: "discarded" }, false), false);
  const homeRetryCards = renderToStaticMarkup(WorkspaceAdoptionCards({
    workspaceAdoption: failed.workspaceAdoption,
    testRepair: undefined,
    migration: undefined,
    designing: [{ ...failed.brief, state: "brief_saved", summary: "Add refund alerts" }],
    roles: [],
    roleAttention: {},
    adoption: briefStageProps.adoption,
    disabled: false,
    primaryBaselineAction: false,
    startingSavedBrief: false,
    startSavedBriefMessage: null,
    onStartSavedBrief: briefStageProps.onStartSavedBrief,
    onOpenTerminal: () => {},
    onNavigate: () => {},
    onRefresh: () => {},
  }));
  assert.ok(homeRetryCards.includes(serverDiagnostic));
  assert.match(homeRetryCards, /Service boundary check failed/);
  assert.match(homeRetryCards, /Saved request: <strong>Add refund alerts<\/strong>/);
  assert.match(homeRetryCards, /to check service boundaries[\s\S]*>Retry boundary check<[\s\S]*Open saved request[\s\S]*>Check again</);
  assert.match(homeRetryCards, />View baseline test output</);

  // An older held request offers the check on the newer passing commit.
  // Checking it does not offer to start the migration or send the request.
  const queuedMigration = {
    state: "waiting_for_baseline", feature_change_id: "chg-feature", starting_commit: startCommit, target_branch: "main",
    checkout_commit: startCommit,
  };
  const heldCheckBrief = { ...checkedCommit.brief, delivery: { ...briefStageProps.brief.delivery, commit: startCommit } };
  const homeHeldProps = {
    workspaceAdoption: failed.workspaceAdoption,
    testRepair: undefined,
    migration: queuedMigration,
    designing: [{ ...heldCheckBrief, state: "brief_saved", summary: "Add refund alerts" }],
    roles: [],
    roleAttention: {},
    adoption: briefStageProps.adoption,
    disabled: false,
    primaryBaselineAction: false,
    options: { requestSaved: true, placement: "above" },
    startingSavedBrief: false,
    startSavedBriefMessage: null,
    onStartSavedBrief: briefStageProps.onStartSavedBrief,
    onOpenTerminal: () => {},
    onNavigate: () => {},
    onRefresh: () => {},
  };
  const homeHeldRetry = renderToStaticMarkup(WorkspaceAdoptionCards(homeHeldProps));
  assert.ok(homeHeldRetry.includes(`Tests passed on commit ${migrationCommit.slice(0, 7)}. Your request stays saved`));
  assert.ok(homeHeldRetry.includes(serverDiagnostic));
  assert.match(homeHeldRetry, /to check service boundaries[\s\S]*>Retry boundary check<[\s\S]*Open saved request/);
  assert.doesNotMatch(homeHeldRetry, /Waiting for baseline|Start migration|>Check again</);
  const heldPrepare = WorkspaceBriefStage({
    ...checkedCommit,
    brief: heldCheckBrief,
    migration: queuedMigration,
  });
  const heldPrepareMarkup = renderToStaticMarkup(heldPrepare);
  assert.match(heldPrepareMarkup, /Your request is saved\.[\s\S]*to check service boundaries[\s\S]*>Check service boundaries</);
  assert.doesNotMatch(heldPrepareMarkup, /Checking baseline tests|Waiting for baseline|Start migration|Send to Architect/);
  heldPrepare.props.onStartSaved();
  assert.deepEqual(startedPayloads.pop(), ["chg-feature", migrationCommit, briefStageProps.brief.delivery.service, undefined]);
  assert.equal(
    deliveryRowLabel({ ...heldCheckBrief, state: "brief_saved" }, checkedCommit.workspaceAdoption, undefined, queuedMigration),
    "Check service boundaries",
  );

  const wrongBranch = { ...queuedMigration, state: "checkout_changed", checkout_commit: migrationCommit };
  const blockedBrief = { ...heldCheckBrief, action: "none" };
  const wrongBranchHome = renderToStaticMarkup(WorkspaceAdoptionCards({ ...homeHeldProps, migration: wrongBranch }));
  const wrongBranchBrief = renderToStaticMarkup(WorkspaceBriefStage({
    ...checkedCommit, brief: blockedBrief, migration: wrongBranch,
  }));
  for (const markup of [wrongBranchHome, wrongBranchBrief]) {
    assert.ok(markup.includes(`Continue this migration on branch <code>main</code> at commit <code title="${migrationCommit}">${migrationCommit.slice(0, 7)}</code>.`));
    assert.ok(markup.includes(`Starting <code>${startCommit.slice(0, 7)}</code>`));
    assert.match(markup, />Check again</);
    assert.doesNotMatch(markup, /Check service boundaries|Retry boundary check|your file and network access/);
  }
  assert.doesNotMatch(wrongBranchBrief, /This request was saved for commit/);
  assert.equal(deliveryRowLabel(
    { ...blockedBrief, state: "brief_saved" }, checkedCommit.workspaceAdoption, undefined, wrongBranch,
  ), "Branch moved");

  // Changed-commit recovery names the new commit and keeps the Start action.
  const staleGoaMarkup = renderToStaticMarkup(WorkspaceBriefStage({
    ...checkedCommit,
    workspaceAdoption: {
      repository: { ...reviewAdoption.repository, class: "goa_golden_path", commit: cleanupCommitA },
      baseline: undefined,
      next_action: "run_baseline",
    },
  }));
  assert.match(staleGoaMarkup, /This request was saved for commit/);
  assert.ok(staleGoaMarkup.includes(`the repository is now at <code>${cleanupCommitA.slice(0, 7)}</code>`));
  assert.match(staleGoaMarkup, />Start designing</);
  assert.match(staleGoaMarkup, /Runs your tests locally\.[\s\S]*>Test this commit</);
  assert.doesNotMatch(staleGoaMarkup, /before sending your saved request to the Architect/);
  assert.doesNotMatch(staleGoaMarkup, /Your request is saved\.|Saved\. Choose Start designing|run baseline checks and notify|Docker/);
  assert.match(staleGoaMarkup, /class="brief-submit-note"[^>]*>Highbay runs your tests locally to catch existing failures before design\. If they fail, your request stays saved and design waits\./);
  assert.equal(staleGoaMarkup.match(/catch existing failures/g)?.length, 1);

  const dependencyRetry = renderToStaticMarkup(WorkspaceBriefStage({
    ...checkedCommit,
    workspaceAdoption: {
      ...checkedCommit.workspaceAdoption,
      baseline: undefined,
      next_action: "retry_design_dependencies",
      dependency_check_failure: "Could not resolve the design dependencies.",
    },
  }));
  assert.match(dependencyRetry, /checks the committed Go dependencies\. It runs any needed repository tests and Goa design checks locally\.[\s\S]*>Retry dependency check</);
  assert.doesNotMatch(dependencyRetry, />Test this commit</);

  const projectDesignDetail = "Highbay did not find a project design in design/.";
  const serviceDesignDetail = "Highbay did not find a service design in services/<service>/design/.";
  const missingProjectDesign = {
    code: "missing_goa_project_design", severity: "info", title: "Missing Goa project design",
    detail: projectDesignDetail, files: noFindingFiles,
  };
  const missingServiceDesign = {
    code: "missing_goa_service_design", severity: "info", title: "Missing Goa service design",
    detail: serviceDesignDetail, files: noFindingFiles,
  };
  const layoutAdoption = {
    ...checkedCommit.workspaceAdoption,
    repository: {
      ...strategyRepository,
      commit: cleanupCommitA,
      findings: [missingProjectDesign, missingServiceDesign],
    },
    baseline: undefined,
    next_action: "run_baseline",
  };
  const reopenedWithLayoutFinding = renderToStaticMarkup(WorkspaceBriefStage({
    ...checkedCommit,
    workspaceAdoption: layoutAdoption,
  }));
  assert.ok(reopenedWithLayoutFinding.includes(
    "This module is missing a project design in <code>design/</code> and a service design in <code>services/&lt;service&gt;/design/</code>. Highbay uses Goa designs to generate API code.",
  ));
  assert.match(reopenedWithLayoutFinding, /generate API code[\s\S]*Design my change[\s\S]*Plan a separate migration first/);
  assert.ok(!reopenedWithLayoutFinding.includes(projectDesignDetail));
  assert.ok(!reopenedWithLayoutFinding.includes("Highbay did not find a service design"));
  const readinessOnly = renderToStaticMarkup(WorkspaceAdoptionCards({
    ...homeHeldProps,
    workspaceAdoption: layoutAdoption,
    migration: undefined,
  }));
  assert.ok(readinessOnly.includes(projectDesignDetail));
  assert.ok(readinessOnly.includes("Highbay did not find a service design in services/&lt;service&gt;/design/."));

  const heldRetry = WorkspaceBriefStage({
    ...failed, brief: heldCheckBrief,
    migration: queuedMigration,
  });
  assert.doesNotMatch(renderToStaticMarkup(heldRetry), /Waiting for baseline|Checking baseline tests|Start migration/);
  heldRetry.props.onStartSaved();
  assert.deepEqual(startedPayloads.pop(), ["chg-feature", migrationCommit, briefStageProps.brief.delivery.service, undefined]);
  const reviewHtml = renderToStaticMarkup(queued);
  assert.match(reviewHtml, /Review existing service boundaries/);
  assert.match(reviewHtml, /Add refund alerts/);
  assert.match(reviewHtml, /services\/orders\/service.go/);
  assert.match(reviewHtml, /View check output/);
  assert.match(reviewHtml, /Fix imports first/);
  assert.match(reviewHtml, /Keep and start design/);
  assert.doesNotMatch(reviewHtml, />Start designing<|>Start migration<|Design my change/);
  // A file no service owns leaves only Leave as is, names the file and says
  // what makes a migration possible.
  const unownedHtml = renderToStaticMarkup(WorkspaceBriefStage({
    ...pending, workspaceAdoption: { ...reviewAdoption, service_imports: {
      ...reviewAdoption.service_imports,
      migration: { type: "unowned_files", value: { count: 3, file: "services/stray/helper.go" } },
    } },
  }));
  assert.doesNotMatch(unownedHtml, /Fix imports first/);
  assert.match(unownedHtml, /Keep and start design/);
  assert.match(unownedHtml, /3 Go files are outside every service in your design, so a migration can&#x27;t fix them/);
  assert.match(unownedHtml, /Choose how to handle the existing service boundaries/);
  assert.match(unownedHtml, /move each one into a service or delete it, commit your changes,[\s\S]*Check commit/);
  assert.equal(deliveryRowLabel({ ...pending.brief, state: "brief_saved" }, reviewAdoption), "Review existing service boundaries");
  queued.props.importReview.props.onChoose("leave_as_is");
  assert.deepEqual(startedPayloads.pop(), ["chg-feature", migrationCommit, undefined, "leave_as_is", reviewAdoption.baseline.op_id]);
  const kept = {
    ...pending, brief: {
      ...pending.brief, action: "none",
      delivery: { commit: migrationCommit, strategy: "leave_as_is", state: "sent", kept_service_imports: 2 },
    },
    workspaceAdoption: { ...reviewAdoption, next_action: "send_request" },
  };
  assert.match(renderToStaticMarkup(WorkspaceBriefStage(kept)), /2 boundary exceptions kept/);
  const needsRenewedReview = WorkspaceBriefStage({
    ...kept,
    workspaceAdoption: reviewAdoption,
    brief: {
      ...kept.brief, action: "start", architect_read_at: "2026-01-01T00:00:00Z",
      delivery: { ...kept.brief.delivery, service: briefStageProps.brief.delivery.service, kept_service_imports: 1 },
    },
    team: { ...kept.team, roles: [{ role: "guide", availability: "stopped" }] },
  });
  const renewedReviewHtml = renderToStaticMarkup(needsRenewedReview);
  assert.match(renewedReviewHtml, />Keep existing exceptions</);
  assert.match(renewedReviewHtml, /Review the exceptions found this time before continuing the saved request\./);
  assert.doesNotMatch(renewedReviewHtml, /Keep and start design|Design your request now|Fix imports first|Open Models/);
  needsRenewedReview.props.importReview.props.onChoose("leave_as_is");
  assert.deepEqual(startedPayloads.pop(), [
    "chg-feature", migrationCommit, briefStageProps.brief.delivery.service, "leave_as_is", reviewAdoption.baseline.op_id,
  ]);
  const openModels = () => {};
  const reopenedStage = WorkspaceBriefStage({
    ...kept, brief: {
      ...kept.brief, architect_read_at: "2026-01-01T00:00:00Z",
      delivery: { ...needsRenewedReview.props.brief.delivery, kept_service_imports: reviewAdoption.service_imports.total },
    },
    team: needsRenewedReview.props.team,
    onOpenModels: openModels,
  });
  assert.equal(reopenedStage.props.onOpenModels, openModels);
  const renewedReopened = renderToStaticMarkup(reopenedStage);
  assert.match(renewedReopened, /Your request[\s\S]*The Architect read this request\. Open Models, then choose Start Architect\./);
  assert.match(renewedReopened, /2 boundary exceptions kept at last review/);
  assert.match(renewedReopened, />Open Models<\/button>/);
  assert.doesNotMatch(renewedReopened, /Keep existing exceptions/);
  // The first proposal replaces repository setup. The saved request still shows the original decision.
  const reopened = renderToStaticMarkup(WorkspaceBriefStage({
    ...kept, workspaceAdoption: undefined,
    designAddress: { kind: "change", id: kept.brief.change_id, proposal: { revision: 1 } },
  }));
  assert.match(reopened, /2 boundary exceptions kept at last review/);
  const held = renderToStaticMarkup(WorkspaceBriefStage({
    ...briefStageProps, workspaceAdoption: kept.workspaceAdoption,
    brief: { ...briefStageProps.brief, action: "none", delivery: { ...briefStageProps.brief.delivery, commit: migrationCommit } },
    migration: { state: "designing", feature_change_id: "chg-feature", migration_change_id: "chg-migration", starting_commit: migrationCommit },
  }));
  assert.match(held, /Open migration/);
  assert.doesNotMatch(held, /Waiting for the repository checks/);
  for (const delivery of [undefined, pending.brief.delivery]) {
    const another = renderToStaticMarkup(WorkspaceBriefStage({
      ...pending, workspaceAdoption: kept.workspaceAdoption, brief: { ...pending.brief, delivery },
    }));
    assert.match(another, /Start designing/);
    assert.doesNotMatch(another, /to run baseline checks|to check its baseline|Design my change/);
  }
  kept.workspaceAdoption.repository.commit = cleanupCommitA;
  assert.doesNotMatch(renderToStaticMarkup(WorkspaceBriefStage(kept)), /boundary exceptions kept/);
  assert.equal(readyBriefElement.props.startSavedLabel, "Start designing");
  assert.equal(readyBriefElement.props.savedServiceSelector, undefined);
  assert.equal(readyBriefElement.props.savedStrategySelector, undefined);
  readyBriefElement.props.onStartSaved();
  assert.equal(startedPayloads.length, 1);
  assert.equal(startedPayloads[0][0], "chg-feature");
  assert.equal(startedPayloads[0][1], cleanupCommitA);
  assert.equal(startedPayloads[0][2], undefined);
  assert.equal(startedPayloads[0][3], undefined);
  const readyBriefHtml = renderToStaticMarkup(readyBriefElement);
  assert.ok(readyBriefHtml.includes("Start designing"));
  assert.ok(readyBriefHtml.includes(cleanupCommitA.slice(0, 7)));

  // Even if stale first-use adoption metadata were present alongside a ready migration,
  // post-migration Start must omit strategy and service selectors and arguments.
  const staleAdoptionReadyElement = WorkspaceBriefStage({
    ...briefStageProps,
    workspaceAdoption: {
      repository: {
        class: "go",
        source: "committed_tree",
        commit: startCommit,
        dirty: false,
        module_path: "example.com/orders",
        main_packages: ["cmd/legacy"],
        findings: [{ code: "no_serving_entrypoint", severity: "warning", title: "No serving entry point", detail: "Pick one.", files: noFindingFiles }],
      },
      next_action: "send_request",
    },
  });
  assert.equal(staleAdoptionReadyElement.props.savedStrategySelector, undefined);
  assert.equal(staleAdoptionReadyElement.props.savedServiceSelector, undefined);
  staleAdoptionReadyElement.props.onStartSaved();
  assert.equal(startedPayloads.length, 2);
  assert.equal(startedPayloads[1][1], cleanupCommitA);
  assert.equal(startedPayloads[1][2], undefined);
  assert.equal(startedPayloads[1][3], undefined);

  // Post-repair migration restart keeps migrate_first authoritative on the server:
  // Discover links to the saved request, and WorkspaceBriefStage omits strategy while
  // forwarding the newly passing commit and any currently required service scope.
  const repairedCommit = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee";
  const restartMigration = {
    feature_change_id: "chg-feature",
    starting_commit: startCommit,
    checkout_commit: repairedCommit,
    target_branch: "main",
    state: "restart",
  };
  assert.equal(
    deliveryRowLabel(
      { change_id: "chg-feature", state: "brief", action: "start", delivery: { commit: startCommit, strategy: "migrate_first", state: "queued" } },
      undefined,
      undefined,
      restartMigration,
    ),
    "Restart migration",
  );
  const restartPanelHtml = renderToStaticMarkup(React.createElement(RepositoryMigrationPanel, {
    migration: restartMigration,
    disabled: false,
    pending: null,
    error: null,
    confirmedKey: null,
    onStartCleanup: () => {},
    onSkipCleanup: () => {},
    onApproveCleanup: () => {},
    onDiscardCleanup: () => {},
    onConfirmChange: () => {},
    onOpenCleanupDiff: () => {},
    onOpenOutput: () => {},
    onOpenStoryReport: () => {},
    onNavigate: () => {},
    onRefresh: () => {},
  }));
  assert.ok(restartPanelHtml.includes("Ready to restart"));
  assert.ok(restartPanelHtml.includes("Open saved request"));
  assert.ok(restartPanelHtml.includes(`Baseline tests passed on commit ${repairedCommit.slice(0, 7)}. Restart migration`));

  // Repository-wide findings on a different commit do not change the action
  // that is authorized for this saved migration.
  const ordinaryRestartAdoption = importReviewFixture(repairedCommit);
  const restartNoServiceElement = WorkspaceBriefStage({
    ...briefStageProps,
    migration: restartMigration,
    workspaceAdoption: {
      ...ordinaryRestartAdoption,
      repository: {
        ...ordinaryRestartAdoption.repository, class: "go", main_packages: ["cmd/orders"],
      },
    },
  });
  assert.equal(restartNoServiceElement.props.startSavedLabel, "Restart migration");
  assert.equal(restartNoServiceElement.props.savedStrategySelector, undefined,
    "Restart migration must hide the strategy picker because migrate_first stays authoritative on the server");
  assert.equal(restartNoServiceElement.props.savedServiceSelector, undefined);
  assert.equal(restartNoServiceElement.props.importReview, undefined,
    "Only the saved migration's action can offer service-boundary choices");
  restartNoServiceElement.props.onStartSaved();
  assert.equal(startedPayloads.length, 3);
  assert.equal(startedPayloads[2][0], "chg-feature");
  assert.equal(startedPayloads[2][1], repairedCommit);
  assert.equal(startedPayloads[2][2], undefined);
  assert.equal(startedPayloads[2][3], undefined,
    "Restart migration must omit strategy on the wire");
  assert.equal(startedPayloads[2][4], undefined,
    "Restart migration must omit the import check ID on the wire");
  const restartHtml = renderToStaticMarkup(restartNoServiceElement);
  assert.ok(restartHtml.includes("Restart migration on the passing commit"));
  assert.ok(restartHtml.includes(repairedCommit.slice(0, 7)));
  assert.ok(restartHtml.includes("Existing Go repository"));
  assert.equal(restartHtml.includes("Ready to restart"), false,
    "Saved Restart screen must not repeat the buttonless migration card below Restart migration");
  assert.doesNotMatch(restartHtml, /Keep and start design|Fix imports first/);
  assert.equal(deliveryRowLabel(briefStageProps.brief, ordinaryRestartAdoption, undefined, restartMigration),
    "Restart migration");
  const homeRestartHtml = renderToStaticMarkup(WorkspaceAdoptionCards({
    ...homeHeldProps, migration: restartMigration, workspaceAdoption: ordinaryRestartAdoption,
  }));
  assert.match(homeRestartHtml, /Ready to restart[\s\S]*Open saved request/);
  assert.doesNotMatch(homeRestartHtml, /Review boundaries/);

  // An explicit rerun of that newer commit can require a fresh review. The
  // owner picks a service and submits it with the passing operation they reviewed.
  const rerunReview = importReviewFixture(repairedCommit);
  const noServingEntrypoint = {
    code: "no_serving_entrypoint", severity: "warning", title: "No serving entry point", detail: "Pick one.", files: [],
  };
  rerunReview.repository.findings.push(noServingEntrypoint);
  rerunReview.repository.main_packages = ["cmd/orders", "cmd/worker"];
  rerunReview.previous_baseline = { ...rerunReview.baseline, op_id: "b".repeat(32), state: "tests_failed" };
  const migrationImportReview = { ...restartMigration, state: "review_service_imports" };
  const chosenService = { type: "existing", value: { package_dir: "cmd/worker" } };
  const restartReview = WorkspaceBriefStage({
    ...briefStageProps, migration: migrationImportReview, workspaceAdoption: rerunReview,
    savedServiceChoices: { "chg-feature": chosenService },
  });
  const restartReviewHtml = renderToStaticMarkup(restartReview);
  assert.match(restartReviewHtml, /Review existing service boundaries/);
  assert.match(restartReviewHtml, /Adoption target/);
  assert.match(restartReviewHtml, /Keep and start design/);
  assert.doesNotMatch(restartReviewHtml, /Restart migration on the passing commit|>Restart migration</);
  assert.equal(deliveryRowLabel(briefStageProps.brief, rerunReview, undefined, migrationImportReview),
    "Review existing service boundaries");
  const homeReviewHtml = renderToStaticMarkup(WorkspaceAdoptionCards({
    ...homeHeldProps, migration: migrationImportReview, workspaceAdoption: rerunReview,
  }));
  assert.match(homeReviewHtml, /Review boundaries[\s\S]*Open saved request/);
  assert.doesNotMatch(homeReviewHtml, /Ready to restart/);
  restartReview.props.importReview.props.onChoose("migrate_first");
  assert.deepEqual(startedPayloads.pop(), ["chg-feature", repairedCommit, chosenService, "migrate_first", rerunReview.baseline.op_id]);

  // A same-commit rerun shows the service already saved with the request and
  // sends that scope again so retrying a lost response matches the accepted request.
  const sameCommitReview = importReviewFixture(startCommit);
  sameCommitReview.repository.findings.push(noServingEntrypoint);
  sameCommitReview.repository.main_packages = ["cmd/legacy", "cmd/worker"];
  const reviewSavedScope = WorkspaceBriefStage({
    ...briefStageProps,
    migration: { ...migrationImportReview, checkout_commit: startCommit },
    workspaceAdoption: sameCommitReview,
    savedServiceChoices: { "chg-feature": chosenService },
  });
  const savedScopeHtml = renderToStaticMarkup(reviewSavedScope);
  assert.match(savedScopeHtml, /Adopting <code>cmd\/legacy<\/code>/);
  assert.doesNotMatch(savedScopeHtml, /Adoption target|Main package to adopt/,
    "Reviewing again on the same commit must not offer to change the saved service");
  reviewSavedScope.props.importReview.props.onChoose("leave_as_is");
  assert.deepEqual(startedPayloads.pop(), [
    "chg-feature", startCommit, briefStageProps.brief.delivery.service, "leave_as_is", sameCommitReview.baseline.op_id,
  ]);

  // A held migration that the current review blocks says why it waits, shows
  // that review with only Leave as is, and sends leave_as_is for the commit the
  // review checked. Discover links to the saved request.
  const heldMigration = { ...restartMigration, state: "unowned_files" };
  const heldReview = importReviewFixture(migrationCommit);
  const blockedAdoption = { ...heldReview, service_imports: {
    ...heldReview.service_imports,
    total: 3,
    groups: [...heldReview.service_imports.groups, {
      policy: "Go files outside a declared service", count: 1, file: "services/stray/helper.go",
      detail: "package belongs to a service absent from the system design",
    }],
    migration: { type: "unowned_files", value: { count: 1, file: "services/stray/helper.go" } },
  } };
  assert.equal(
    deliveryRowLabel(briefStageProps.brief, blockedAdoption, undefined, heldMigration),
    "Files need a service",
  );
  const heldElement = WorkspaceBriefStage({
    ...briefStageProps, migration: heldMigration, workspaceAdoption: blockedAdoption,
  });
  const heldHtml = renderToStaticMarkup(heldElement);
  assert.match(heldHtml, /Give every Go file a service before migrating/);
  assert.doesNotMatch(heldHtml, /Migrate to Golden Path first/);
  assert.match(heldHtml, /Your request is saved\.[\s\S]*Service boundary exceptions/);
  assert.doesNotMatch(heldHtml, /Fix imports first|Restart migration|Start migration/);
  assert.match(heldHtml, /Keep and start design/);
  assert.match(heldHtml, /One Go file is outside every service in your design, so a migration can&#x27;t fix it\. To migrate instead, move it into a service or delete it/);
  assert.match(heldHtml, /Go files outside a declared service[\s\S]*services\/stray\/helper\.go/);
  heldElement.props.importReview.props.onChoose("leave_as_is");
  assert.deepEqual(startedPayloads.pop(), ["chg-feature", migrationCommit, undefined, "leave_as_is", blockedAdoption.baseline.op_id]);
  const heldPanelHtml = renderToStaticMarkup(React.createElement(RepositoryMigrationPanel, {
    migration: heldMigration,
    disabled: false,
    pending: null,
    error: null,
    confirmedKey: null,
    onStartCleanup: () => {},
    onSkipCleanup: () => {},
    onApproveCleanup: () => {},
    onDiscardCleanup: () => {},
    onConfirmChange: () => {},
    onOpenCleanupDiff: () => {},
    onOpenOutput: () => {},
    onOpenStoryReport: () => {},
    onNavigate: () => {},
    onRefresh: () => {},
  }));
  assert.ok(heldPanelHtml.includes("Files need a service"));
  assert.ok(heldPanelHtml.includes("Open saved request"));

  // A clean Golden Path commit releases a held migration that never ran: the
  // saved request is ready without claiming a migration or cleanup happened.
  const releasedMigration = { ...restartMigration, state: "ready", feature_commit: repairedCommit };
  const releasedHtml = renderToStaticMarkup(WorkspaceBriefStage({
    ...briefStageProps, migration: releasedMigration, workspaceAdoption: undefined,
  }));
  assert.match(releasedHtml, /No migration needed — ready to start your request/);
  assert.match(releasedHtml, /with no service boundary exceptions left/);
  assert.doesNotMatch(releasedHtml, /Migration and cleanup settled|Migration and legacy cleanup settled|Migrate to Golden Path first/);
  assert.match(releasedHtml, />Start designing</);

  const completedMigration = {
    ...cleanupMigration, state: "ready", feature_commit: cleanupCommitB,
    cleanup: { ...readyCleanup, state: "merged" },
  };
  const completedBrief = {
    ...briefStageProps.brief,
    delivery: { ...briefStageProps.brief.delivery, commit: startCommit,
      service: { type: "existing", value: { package_dir: "." } } },
  };
  const completedHtml = renderToStaticMarkup(WorkspaceBriefStage({
    ...briefStageProps, brief: completedBrief, migration: completedMigration, workspaceAdoption: undefined,
  }));
  assert.match(completedHtml, /<h1>Migration complete<\/h1>/);
  assert.match(completedHtml, /Adopting .*the module root/);
  assert.equal(completedHtml.match(/>Start designing</g)?.length, 1);
  assert.match(completedHtml, /href="\/views\?change=chg-migrate"[^>]*>Open migration/);
  assert.match(completedHtml, /Branch <code>main<\/code>[\s\S]*Ready at <code>ddddddd<\/code>/);
  assert.match(completedHtml, /Commit <code>aaaaaaa<\/code>/);
  assert.doesNotMatch(completedHtml, /Your request is saved|Migrate to Golden Path first|Start designing your saved/);

  // Baseline-failed migration copy aligns across Designing row and migration card.
  const waitingMigration = {
    feature_change_id: "chg-feature",
    starting_commit: startCommit,
    checkout_commit: startCommit,
    target_branch: "main",
    state: "waiting_for_baseline",
  };
  const failedBaselineAdoption = {
    repository: {
      class: "go",
      source: "committed_tree",
      commit: repairedCommit,
      dirty: false,
      module_path: "example.com/orders",
      main_packages: ["cmd/orders"],
      findings: [],
    },
    baseline: { commit: repairedCommit, op_id: "c".repeat(32), state: "tests_failed", module_path: "example.com/orders" },
    next_action: "fix_tests",
  };
  assert.equal(
    deliveryRowLabel(
      { change_id: "chg-feature", state: "brief", action: "none", delivery: { commit: startCommit, strategy: "migrate_first", state: "queued" } },
      failedBaselineAdoption,
      undefined,
      waitingMigration,
    ),
    "Fix baseline tests",
  );
  const failedBaselinePanelHtml = renderToStaticMarkup(React.createElement(RepositoryMigrationPanel, {
    migration: waitingMigration,
    disabled: false,
    pending: null,
    error: null,
    confirmedKey: null,
    failedBaselineCommit: failedBaselineAdoption.baseline.commit,
    onStartCleanup: () => {},
    onSkipCleanup: () => {},
    onApproveCleanup: () => {},
    onDiscardCleanup: () => {},
    onConfirmChange: () => {},
    onOpenCleanupDiff: () => {},
    onOpenOutput: () => {},
    onOpenStoryReport: () => {},
    onNavigate: () => {},
    onRefresh: () => {},
  }));
  assert.ok(failedBaselinePanelHtml.includes("Tests failed"));
  assert.ok(failedBaselinePanelHtml.includes(`Baseline tests failed on commit ${repairedCommit.slice(0, 7)}`));
  assert.equal(failedBaselinePanelHtml.includes("Waiting for baseline"), false);

  const restartWithServiceElement = WorkspaceBriefStage({
    ...briefStageProps,
    migration: restartMigration,
    workspaceAdoption: {
      repository: {
        class: "go",
        source: "committed_tree",
        commit: repairedCommit,
        dirty: false,
        module_path: "example.com/orders",
        main_packages: ["cmd/legacy"],
        findings: [{ code: "no_serving_entrypoint", severity: "warning", title: "No serving entry point", detail: "Pick one.", files: noFindingFiles }],
      },
      next_action: "send_request",
    },
  });
  assert.equal(restartWithServiceElement.props.savedStrategySelector, undefined);
  assert.notEqual(restartWithServiceElement.props.savedServiceSelector, undefined);
  restartWithServiceElement.props.onStartSaved();
  assert.equal(startedPayloads.length, 4);
  assert.equal(startedPayloads[3][1], repairedCommit);
  assert.deepEqual(startedPayloads[3][2], { type: "existing", value: { package_dir: "cmd/legacy" } });
  assert.equal(startedPayloads[3][3], undefined);

  // ProjectHome hides the new-request composer while a repository migration is active
  // so Start designing never competes with migration or legacy cleanup actions.
  const projectMigrationProps = {
    projectName: "Orders",
    address: { kind: "project" },
    workspace: {
      version: "1",
      team: briefStageProps.team,
      designing: [],
      ready_proposals: [],
      ready_agreements: [],
      waiting_agreements: [],
      preparing_agreements: [],
      set_aside_agreements: [],
      checkable_merges: [],
      agreement_summaries: [],
      merged: [],
      waiting: [],
      unreadable: [],
      migration: cleanupMigration,
    },
    disconnected: false,
    disabled: false,
    buildBusy: false,
    showBuild: false,
    heading: undefined,
    buildTitle: "",
    buildAddress: { kind: "project" },
    buildVerdict: undefined,
    building: false,
    missingAgreementTitle: false,
    agreementRow: () => ({ id: "", title: "", address: { kind: "project" } }),
    included: [],
    waitingAgreements: [],
    preparingAgreements: [],
    setAsideAgreements: [],
    buildDetails: null,
    buildDesign: null,
    testFindings: null,
    testFindingsError: undefined,
    buildError: undefined,
    buildOutcome: undefined,
    buildRecovery: undefined,
    agreementPhase: undefined,
    mergedDesign: null,
    verdict: null,
    verdictError: null,
    verdictActionError: undefined,
    verdictPending: false,
    onSelectVerdictSetAside: () => {},
    onMergeVerdict: () => {},
    onCheckTargetAgain: () => {},
    selected: null,
    subjectError: null,
    proposalError: null,
    proposalPending: false,
    questionDraft: {},
    unsentAnswer: "",
    onDraftAnswer: () => {},
    historyButton: null,
    exportAgreed: () => Promise.resolve(),
    documentDrafts: { get: () => "", set: () => {}, clear: () => {}, hasDraft: () => false },
    buildLaunchDraft: null,
    onChangeBuildLaunchChoice: () => {},
    onChangeBuildLaunchPermissions: () => {},
    onAgreeProposal: () => {},
    onUpdateProposal: () => {},
    waking: false,
    wakeMessage: null,
    startingSavedBrief: false,
    startSavedBriefMessage: null,
    savedServiceChoices: {},
    savedStrategyChoices: {},
    onChangeSavedService: () => {},
    onChangeSavedStrategy: () => {},
    onStartSavedBrief: () => {},
    onSendBrief: () => {},
    composer: React.createElement("button", { type: "submit" }, "Start designing"),
    adoption: briefStageProps.adoption,
    serviceTitles: new Map(),
    singleServiceKey: undefined,
    agents: { state: { open: false, tab: "channel", options: null, optionsChecked: true, refreshingOptions: false, optionsError: null }, openChannel: () => {}, openTerminal: () => {}, toggleChannel: () => {}, toggleTerminal: () => {}, replyToMessage: () => {}, askArchitect: () => {}, refreshOptions: () => {} },
    companion: { state: { designNote: null, sentProposalRequest: null, sendingDesignNote: false, editablePath: undefined, designUpdatePending: false, savingLayout: false, layoutError: null }, openDesignNote: () => {}, draftDesignNote: () => {}, closeDesignNote: () => {}, sendDesignNote: () => {}, openLiveTrial: () => {}, copyEditablePath: () => {}, requestDesignAction: () => {}, diagramLayoutDraft: undefined, changeDiagramLayout: () => {}, saveDiagramLayout: () => {} },
    onNavigate: () => {},
    onRefresh: () => {},
    onRender: () => {},
    onUpdateBuild: () => {},
  };
  const projectMigrationHtml = renderToStaticMarkup(React.createElement(WorkspaceStageBody, projectMigrationProps));
  assert.equal(projectMigrationHtml.includes("Start designing"), false,
    "ProjectHome must hide the composer while a repository migration is active");
  assert.ok(projectMigrationHtml.includes("Approve and apply cleanup"));

  // A blocker takes the place of the request form, and the form returns once a
  // new check finds none. The controller keeps the words meanwhile.
  const blockedHomeAdoption = {
    repository: {
      class: "go", source: "committed_tree", commit: "c".repeat(40), dirty: false,
      module_path: "example.com/orders", main_packages: ["cmd/orders"],
      findings: [{
        code: "go_work_present", severity: "blocker", title: "Committed Go workspace file present",
        detail: "Highbay tests this module on its own.",
        files: { type: "listed", value: { selection: "selected-commit", preview: [{ path: "go.work", regular: true }], total: 1 } },
      }],
    },
    next_action: "resolve_findings",
  };
  const homeWith = (adoption, hasUnsavedRequest = false) => renderToStaticMarkup(React.createElement(WorkspaceStageBody, {
    ...projectMigrationProps, hasUnsavedRequest, workspace: { ...projectMigrationProps.workspace, migration: undefined, adoption },
  }));
  const blockedHome = homeWith(blockedHomeAdoption);
  assert.equal(blockedHome.includes("Start designing"), false, "a blocker takes the place of the request form");
  assert.match(blockedHome, /<h1[^>]*>Take Go workspace files out of the commit to continue<\/h1>/, blockedHome);
  assert.match(blockedHome, /<button[^>]*><code>go\.work<\/code><\/button>/);
  assert.doesNotMatch(blockedHome, /Your draft will be here/);
  assert.match(homeWith(blockedHomeAdoption, true), /Your draft will be here when you can continue/);
  assert.ok(homeWith({
    ...blockedHomeAdoption, repository: { ...blockedHomeAdoption.repository, findings: [] }, next_action: "run_baseline",
  }).includes("Start designing"), "the request form returns once no blocker remains");

  // ProjectHome suppresses the no_serving_entrypoint prompt once the held migration
  // request already pins a service selection for the current commit.
  const pinnedServiceHomeHtml = renderToStaticMarkup(React.createElement(WorkspaceStageBody, {
    projectName: "Orders",
    address: { kind: "project" },
    workspace: {
      version: "1",
      team: briefStageProps.team,
      designing: [{
        change_id: "chg-feature",
        state: "brief",
        summary: "Show pending orders",
        action: "retry",
        delivery: {
          commit: startCommit,
          strategy: "migrate_first",
          service: { type: "existing", value: { package_dir: "cmd/orders" } },
          state: "retry",
        },
      }],
      ready_proposals: [],
      ready_agreements: [],
      waiting_agreements: [],
      preparing_agreements: [],
      set_aside_agreements: [],
      checkable_merges: [],
      agreement_summaries: [],
      merged: [],
      waiting: [],
      unreadable: [],
      adoption: {
        repository: {
          class: "go",
          source: "committed_tree",
          commit: startCommit,
          dirty: false,
          module_path: "example.com/orders",
          main_packages: ["cmd/orders"],
          findings: [{ code: "no_serving_entrypoint", severity: "warning", title: "Choose existing process", detail: "Pick one.", files: noFindingFiles }],
        },
        next_action: "send_request",
      },
      migration: {
        feature_change_id: "chg-feature",
        starting_commit: startCommit,
        target_branch: "main",
        state: "retry_architect",
      },
    },
    disconnected: false,
    disabled: false,
    buildBusy: false,
    showBuild: false,
    heading: undefined,
    buildTitle: "",
    buildAddress: { kind: "project" },
    buildVerdict: undefined,
    building: false,
    missingAgreementTitle: false,
    agreementRow: () => ({ id: "", title: "", address: { kind: "project" } }),
    included: [],
    waitingAgreements: [],
    preparingAgreements: [],
    setAsideAgreements: [],
    buildDetails: null,
    buildDesign: null,
    testFindings: null,
    testFindingsError: undefined,
    buildError: undefined,
    buildOutcome: undefined,
    buildRecovery: undefined,
    agreementPhase: undefined,
    mergedDesign: null,
    verdict: null,
    verdictError: null,
    verdictActionError: undefined,
    verdictPending: false,
    onSelectVerdictSetAside: () => {},
    onMergeVerdict: () => {},
    onCheckTargetAgain: () => {},
    selected: null,
    subjectError: null,
    proposalError: null,
    proposalPending: false,
    questionDraft: {},
    unsentAnswer: "",
    onDraftAnswer: () => {},
    historyButton: null,
    exportAgreed: () => Promise.resolve(),
    documentDrafts: { get: () => "", set: () => {}, clear: () => {}, hasDraft: () => false },
    buildLaunchDraft: null,
    onChangeBuildLaunchChoice: () => {},
    onChangeBuildLaunchPermissions: () => {},
    onAgreeProposal: () => {},
    onUpdateProposal: () => {},
    waking: false,
    wakeMessage: null,
    startingSavedBrief: false,
    startSavedBriefMessage: null,
    savedServiceChoices: {},
    savedStrategyChoices: {},
    onChangeSavedService: () => {},
    onChangeSavedStrategy: () => {},
    onStartSavedBrief: () => {},
    onSendBrief: () => {},
    composer: null,
    adoption: briefStageProps.adoption,
    serviceTitles: new Map(),
    singleServiceKey: undefined,
    agents: { state: { open: false, tab: "channel", options: null, optionsChecked: true, refreshingOptions: false, optionsError: null }, openChannel: () => {}, openTerminal: () => {}, toggleChannel: () => {}, toggleTerminal: () => {}, replyToMessage: () => {}, askArchitect: () => {}, refreshOptions: () => {} },
    companion: { state: { designNote: null, sentProposalRequest: null, sendingDesignNote: false, editablePath: undefined, designUpdatePending: false, savingLayout: false, layoutError: null }, openDesignNote: () => {}, draftDesignNote: () => {}, closeDesignNote: () => {}, sendDesignNote: () => {}, openLiveTrial: () => {}, copyEditablePath: () => {}, requestDesignAction: () => {}, diagramLayoutDraft: undefined, changeDiagramLayout: () => {}, saveDiagramLayout: () => {} },
    onNavigate: () => {},
    onRefresh: () => {},
    onRender: () => {},
    onUpdateBuild: () => {},
  }));
  assert.equal(pinnedServiceHomeHtml.includes("Choose existing process"), false,
    "ProjectHome must suppress the no_serving_entrypoint notice when the held migration request already pins a service on the current commit");

  // Controller routes cleanup diff and Story verification report through the generated operations.
  const ctrlCalls = [];
  const ctrlResponses = [
    { ok: true, result: { candidate_commit: cleanupCommitA, check_op_id: modOp, text: "diff --git a/cmd/legacy/main.go b/cmd/legacy/main.go\n", next_cursor: "cur-1" } },
    { ok: false, status: 404, kind: "server", message: "this cleanup no longer exists" },
    {
      ok: true,
      result: {
        run_id: storyRunID,
        change_id: "chg-migrate",
        target_id: "77777777777777777777777777777777",
        agreements: [{ change_id: "chg-migrate", request_revision: "rev-1", summary: "Migrate existing orders" }],
        request_revision: "rev-1",
        candidate_commit: cleanupCommitA,
        suite_commit: migrationCommit,
        accepted_at: "2026-12-08T12:00:00Z",
        inputs_current: true,
        test_source: { type: "operator_evaluator", value: {} },
        state: {
          type: "completed",
          value: {
            suite_id: "orders-suite",
            environment: "sim",
            report: {
              report_digest: "e".repeat(64),
              counts: { required: 1, passed: 1, failed: 0, not_run: 0, harness_error: 0 },
              passed: true,
              suite_failed: false,
              scenarios: [{ id: "create-order", outcome: "passed", checks: [] }],
            },
          },
        },
      },
    },
  ];
  const ctrl = createAdoptionController({
    closeReference: () => {},
    getCheckedReviews: () => ({ repair: undefined, cleanup: runningCleanup }),
    request: async (op, payload) => {
      ctrlCalls.push({ op, payload });
      return ctrlResponses.shift();
    },
    refresh: async () => true,
    render: () => {},
    canAct: () => true,
    announceStatus: () => {},
  });
  ctrl.openCleanupDiff(cleanupID);
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(ctrlCalls[0].op, "get_legacy_cleanup_diff");
  assert.equal(ctrl.state.diff.kind, "cleanup");
  ctrl.loadMoreRepairDiff();
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(ctrl.state.diff.staleCandidate, true);
  assert.equal(ctrl.state.diff.text, "");
  assert.equal(ctrl.state.diff.nextCursor, undefined);

  // A cleanup's patch opens a retired file at the migration commit, the
  // version the cleanup deletes.
  const { RepairDiffDialog } = bundleModule("src/features/project/test-repair-panel.tsx");
  const cleanupReads = [];
  const cleanupSheet = createAdoptionController({
    closeReference: () => {},
    getCheckedReviews: () => ({ repair: undefined, cleanup: readyCleanup }),
    request: (op, payload) => new Promise((resolve) => cleanupReads.push({ op, payload, resolve })),
    refresh: async () => true,
    render: () => {},
    canAct: () => true,
    announceStatus: () => {},
  });
  cleanupSheet.openCleanupDiff(cleanupID);
  cleanupReads.shift().resolve({ ok: true, result: {
    candidate_commit: cleanupCommitA, check_op_id: modOp, module_directory: ".", file_headings: "exact",
    text: "diff --git a/cmd/legacy/main.go b/cmd/legacy/main.go\ndeleted file mode 100644\n@@ -1 +0,0 @@\n-package main\n",
  } });
  await new Promise((resolve) => setImmediate(resolve));
  const cleanupMarkup = () => renderToStaticMarkup(React.createElement(RepairDiffDialog, {
    diff: cleanupSheet.state.diff, canReload: true, disabled: false, onClose: () => {}, onLoadMore: () => {},
    onReload: () => {}, onOpenFile: () => {}, onCloseFile: () => {},
  }));
  assert.equal(JSDOM.fragment(cleanupMarkup()).querySelector("button[data-patch-file]")?.dataset.patchFile, "cmd/legacy/main.go");
  // A cleanup diff an earlier build saved lists the files to delete instead.
  const cleanupGroups = (html) => Array.from(JSDOM.fragment(html).querySelectorAll(".repair-file-group"), (group) => [
    group.querySelector("h3")?.textContent,
    Array.from(group.querySelectorAll(".repair-file-row button"), (button) => button.getAttribute("aria-label")),
    Array.from(group.querySelectorAll("button:not(.repair-file-row button)"), (button) => button.textContent),
  ]);
  assert.deepEqual(cleanupGroups(cleanupMarkup()), []);
  const earlierCleanup = renderToStaticMarkup(React.createElement(RepairDiffDialog, {
    diff: { ...cleanupSheet.state.diff, fileNames: { moduleDirectory: ".", headings: "unproven" } }, canReload: true,
    disabled: false, onClose: () => {}, onLoadMore: () => {}, onReload: () => {}, onOpenFile: () => {}, onCloseFile: () => {},
  }));
  const retiredFiles = readyCleanup.candidate.retired_files;
  assert.deepEqual(cleanupGroups(earlierCleanup), [[`Files to delete (${retiredFiles.length})`,
    retiredFiles.map((file) => `Open ${file}`), []]]);
  assert.ok(JSDOM.fragment(earlierCleanup).querySelector("button[data-patch-file]") === null,
    "the earlier cleanup uses the authoritative file list");
  const cleanupOpen = cleanupSheet.openDiffFile("cmd/legacy/main.go");
  assert.equal(cleanupReads[0].op, "get_legacy_cleanup_file_source");
  assert.deepEqual({ ...cleanupReads[0].payload },
    { cleanup_id: cleanupID, candidate_commit: cleanupCommitA, path: "cmd/legacy/main.go" });
  assert.match(cleanupMarkup(), new RegExp(`Migration version before deletion <code title="${migrationCommit}">`));
  cleanupReads.shift().resolve({ ok: true, result: {
    commit: migrationCommit, path: "cmd/legacy/main.go", content: { type: "text", value: "package main\n" },
  } });
  await cleanupOpen;
  assert.match(cleanupMarkup(), new RegExp(`Migration version before deletion <code title="${migrationCommit}">`));

  await ctrl.openCleanupStoryReport(storyRunID);
  assert.equal(ctrlCalls[2].op, "get_verification");
  assert.equal(ctrlCalls[2].payload.run_id, storyRunID);
  const reportHtml = renderToStaticMarkup(React.createElement(CleanupStoryReportDialog, {
    report: ctrl.state.storyReport,
    onClose: () => {},
  }));
  assert.ok(reportHtml.includes("All Story scenarios passed"));
  assert.ok(reportHtml.includes("create-order"));

  // CleanupStoryReportDialog aligns with Validate outcome semantics: only failed is destructive;
  // not_run ("Did not run") and harness_error ("Could not run") render neutral outline badges.
  const { JSDOM: CleanupJSDOM } = uiRequire("jsdom");
  const mixedCleanupReportHtml = renderToStaticMarkup(React.createElement(CleanupStoryReportDialog, {
    report: {
      open: true,
      loading: false,
      runID: "run-mixed-1234",
      error: null,
      run: {
        run_id: "run-mixed-1234",
        candidate_commit: "1234567890abcdef",
        suite_commit: "fedcba0987654321",
        state: {
          type: "completed",
          value: {
            environment: "service-test",
            report: {
              passed: false,
              report_digest: "sha256:mixed",
              counts: { required: 4, passed: 1, failed: 1, not_run: 1, harness_error: 1 },
              scenarios: [
                { id: "create-order", outcome: "passed" },
                { id: "cancel-order", outcome: "failed", error: "Expected 200" },
                { id: "refund-order", outcome: "not_run" },
                { id: "export-order", outcome: "harness_error", error: "Could not start service" },
              ],
            },
          },
        },
      },
    },
    onClose: () => {},
  }));
  assert.ok(mixedCleanupReportHtml.includes("1 did not run") && mixedCleanupReportHtml.includes("1 could not run"),
    "CleanupStoryReportDialog uses plain-English Validate summary counts");
  assert.equal(mixedCleanupReportHtml.includes("harness errors") || mixedCleanupReportHtml.includes("Harness error") || mixedCleanupReportHtml.includes(">Not run<"), false,
    "CleanupStoryReportDialog omits raw Harness error and Not run labels");
  const cleanupDoc = new CleanupJSDOM(mixedCleanupReportHtml).window.document;
  const cleanupRows = new Map(Array.from(cleanupDoc.querySelectorAll("li.repair-story-scenario")).map((row) => [
    row.querySelector("code")?.textContent?.trim(),
    {
      label: row.querySelector(".ui-badge")?.textContent?.trim(),
      variant: row.querySelector(".ui-badge")?.getAttribute("data-variant"),
    },
  ]));
  assert.deepEqual(cleanupRows.get("create-order"), { label: "Passed", variant: "success" });
  assert.deepEqual(cleanupRows.get("cancel-order"), { label: "Failed", variant: "destructive" });
  assert.deepEqual(cleanupRows.get("refund-order"), { label: "Did not run", variant: "outline" });
  assert.deepEqual(cleanupRows.get("export-order"), { label: "Could not run", variant: "outline" });

  const incompleteCleanupHtml = renderToStaticMarkup(React.createElement(CleanupStoryReportDialog, {
    report: {
      open: true,
      loading: false,
      runID: "run-incomplete-1234",
      error: null,
      run: {
        run_id: "run-incomplete-1234",
        candidate_commit: "1234567890abcdef",
        suite_commit: "fedcba0987654321",
        state: {
          type: "completed",
          value: {
            environment: "service-test",
            report: {
              passed: false,
              report_digest: "sha256:incomplete",
              counts: { required: 2, passed: 0, failed: 0, not_run: 1, harness_error: 1 },
              scenarios: [
                { id: "refund-order", outcome: "not_run" },
                { id: "export-order", outcome: "harness_error", error: "Could not start service" },
              ],
            },
          },
        },
      },
    },
    onClose: () => {},
  }));
  const incompleteDoc = new CleanupJSDOM(incompleteCleanupHtml).window.document;
  const incompleteCard = incompleteDoc.querySelector(".repair-check");
  assert.equal(incompleteCard?.getAttribute("data-state"), "incomplete",
    "non-passing report with zero failed scenarios uses incomplete state");
  assert.ok(incompleteCleanupHtml.includes("Story verification did not pass") && incompleteCleanupHtml.includes(">Did not pass<"),
    "incomplete report uses honest Did not pass summary rather than red Failed");

  // Terminal ticket mint forwards exact agent_handle for legacy_cleanup role.
  const cleanupTicketCalls = [];
  const agentsCtrl = createAgentsController({
    request: async (op, payload) => {
      cleanupTicketCalls.push({ op, payload });
      return { ok: true, result: { ticket: "ticket-abcdef0123456789", expires_at: "2026-12-08T23:00:00Z" } };
    },
    refresh: async () => true,
    render: () => {},
    canAct: () => true,
    isSessionActive: () => true,
  });
  const minted = await agentsCtrl.createTerminalTicket(
    {
      role: "legacy_cleanup",
      handle: "cleanup-111111111111111111111111",
      state: "working",
      attention: "none",
      assignment: "unread",
      has_terminal: true,
      terminal_managed: true, availability: "running",
    },
    new AbortController().signal,
  );
  assert.equal(minted.ok, true);
  assert.equal(cleanupTicketCalls[0].payload.role, "legacy_cleanup");
  assert.equal(cleanupTicketCalls[0].payload.agent_handle, "cleanup-111111111111111111111111");
  assert.equal(cleanupTicketCalls[0].payload.service_key, undefined);
});

function bundleChannelModule(entry, stored = new Map(), runtime = {}) {
  const window = { localStorage: {
    get length() { return stored.size; },
    key: (index) => [...stored.keys()][index] ?? null,
    getItem: (key) => stored.get(key) ?? null,
    setItem: (key, value) => stored.set(key, value),
    removeItem: (key) => stored.delete(key),
  } };
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const external = ["react", "react/jsx-runtime", "react-dom", "@xterm/*", "../model-viewer/model-viewer.js"];
  if (runtime.window === undefined) external.push("@radix-ui/*");
  const built = buildSync({
    entryPoints: [path.join(dirname, entry)],
    bundle: true,
    format: "cjs",
    platform: "node",
    write: false,
    external,
  });
  const module = { exports: {} };
  vm.runInNewContext(built.outputFiles[0].text, {
    module,
    exports: module.exports,
    URLSearchParams,
    window,
    document: { activeElement: null },
    HTMLElement: class {},
    setTimeout,
    clearTimeout,
    setInterval,
    clearInterval,
    ...runtime,
    require: (id) => {
      if (id.startsWith("@xterm/") || id.includes("model-viewer")) return {};
      return uiRequire(id);
    },
  });
  return module.exports;
}

test("silent dismissal calls dismiss_person_question without posting to Chorus and reloads missing request context", async () => {
  const { createAgentsController } = bundleChannelModule("src/workspace-agents-controller.ts");
  const target = "#team";
  const role = {
    role: "builder", handle: "builder-1", state: "waiting", attention: "none",
    assignment: "no_work", has_terminal: true, terminal_managed: true, availability: "running",
  };
  const first = {
    id: target + ":1", seq: 1, target, sender: "highbay-1", sender_role: "service",
    text: "Which amount is allowed?", mentions: [], sent_at_ms: 1000,
  };
  const second = { ...first, id: target + ":2", seq: 2, text: "May I reuse the endpoint?", sent_at_ms: 1500 };
  const update = {
    id: target + ":3", seq: 3, target, sender: "you", sender_role: "you", recipient: { type: "several", value: {} },
    text: "@all The demo moved.", mentions: [], sent_at_ms: 2000,
  };
  const team = { team: "team", channel: target, roles: [role], recent_messages: [first, second, update] };
  const waiting = [second, first].map((message) => ({
    request: {
      type: "person_question",
      value: {
        question_id: "q-" + message.seq,
        role: role.role,
        handle: role.handle,
        subject: { subject: { type: "project", value: {} } },
        question: message.text,
        asked_at: "2026-01-01T00:00:00Z",
        message: { channel: message.target, seq: message.seq, sent_at_ms: message.sent_at_ms },
      },
    },
  }));
  const called = [];
  let refreshed = 0;
  const agents = createAgentsController({
    request: async (method, payload) => {
      called.push({ method, payload });
      return { ok: true, result: undefined };
    },
    refresh: async () => { refreshed++; return true; },
    render: () => {},
    canAct: () => true,
    isSessionActive: () => true,
  });
  const ok = await agents.dismissQuestion("q-2");
  assert.equal(ok, true);
  assert.equal(called.length, 1);
  assert.equal(called[0].method, "dismiss_person_question", "Dismiss must call silent server dismiss_person_question");
  assert.deepEqual({ ...called[0].payload }, { question_id: "q-2" });
  assert.equal(called.some((c) => c.method === "send_team_message"), false,
    "Silent dismiss must NEVER post a synthetic reply to Chorus");
  assert.equal(refreshed, 1, "Dismiss triggers workspace refresh");

  const reloaded = createAgentsController({
    request: async (method) => {
      assert.equal(method, "get_team_conversation");
      return { ok: true, result: { team: team.team, channel: target, messages: [first, second, update] } };
    },
    refresh: async () => true,
    render: () => {},
    canAct: () => true,
    isSessionActive: () => true,
  });
  const afterReload = { ...team, conversation_version: "replayed", recent_messages: [update] };
  await reloaded.refreshConversationIfNeeded(afterReload, waiting.slice(1), new AbortController().signal);
  assert.ok(reloaded.mergedMessages(afterReload).some((item) => item.id === first.id),
    "a request missing from the short recent list loads its full transcript context after reloading");
});

test("server-attributed message senders avoid Teammate, preserve reassigned Builder history, and guard unreplyable inbox DMs", () => {
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const React = uiRequire("react");
  const { renderToStaticMarkup } = uiRequire("react-dom/server");
  const { formatMessageSender, messageSenderInitial, SENDER_TITLES } = bundleChannelModule("src/domain/roles.ts");
  const { replyRecipientForMessage } = bundleChannelModule("src/domain/conversation.ts");
  const { ProjectChannel } = bundleChannelModule("src/features/agents/project-channel.tsx");
  const { createAgentsController } = bundleChannelModule("src/workspace-agents-controller.ts");

  assert.equal("peer" in SENDER_TITLES, false, "SENDER_TITLES must not define a Teammate fallback for peer");
  assert.equal(formatMessageSender({ sender: "helper-ops", sender_role: "peer" }), "@helper-ops");
  assert.equal(messageSenderInitial({ sender: "helper-ops", sender_role: "peer" }), "H");
  assert.equal(formatMessageSender({ sender: "cleanup-1", sender_role: "legacy_cleanup" }), "Legacy cleanup");
  assert.equal(formatMessageSender({ sender: "repair-1", sender_role: "test_repair" }), "Test repair");

  // Reassigned Builder slot currently works on billing, while an older channel message came from orders.
  const activeRoles = [
    {
      role: "builder",
      handle: "builder-1-0123456789ab",
      service_key: "billing",
      state: "working",
      attention: "none",
      assignment: "read",
      has_terminal: true,
      terminal_managed: true, availability: "running",
    },
    {
      role: "guide",
      handle: "guide-0123456789ab",
      state: "waiting",
      attention: "none",
      assignment: "read",
      has_terminal: true,
      terminal_managed: true, availability: "running",
    },
  ];
  const serviceTitles = new Map([["orders", "Orders"], ["billing", "Billing"]]);
  const channelMessages = [
    {
      id: "#proj:1",
      target: "#proj",
      seq: 1,
      sender: "builder-1-0123456789ab",
      sender_role: "builder",
      text: "Finished the Orders endpoint tests.",
      mentions: [],
      sent_at_ms: 1700000001000,
    },
    {
      id: "#proj:2",
      target: "#proj",
      seq: 2,
      sender: "helper-ops",
      sender_role: "peer",
      text: "Checking the queue status.",
      mentions: [],
      reply_to: 1,
      sent_at_ms: 1700000002000,
    },
    {
      id: "#proj:3",
      target: "#proj",
      seq: 3,
      sender: "cleanup-retired",
      sender_role: "legacy_cleanup",
      text: "Removed legacy files after migration.",
      mentions: [],
      reply_to: 2,
      sent_at_ms: 1700000003000,
    },
  ];

  const channelHtml = renderToStaticMarkup(React.createElement(ProjectChannel, {
    replyChoice: null,
    conversation: { team: "proj", channel: "#proj", chorus_status: "connected", messages: channelMessages },
    team: {
      team: "proj",
      channel: "#proj",
      chorus_status: "connected",
      roles: activeRoles,
      recent_messages: channelMessages,
      saved_choices: {},
      dismissed_notices: [],
      max_parallel_builders: 2,
    },
    serviceTitles,
    words: "",
    files: [],
    recipient: { to: "team" },
    focusSeq: 0,
    readingPosition: { firstVisibleID: null, seenID: undefined, scrollTop: 0, following: true },
    onRememberReading: () => {},
    busy: false,
    disabled: false,
    message: null,
    readError: null,
    replyTo: 2,
    onCancelReply: () => {},
    onReplyMessage: () => {},
    onRecipient: () => {},
    onRefresh: () => {},
    onTerminal: () => {},
    onWords: () => {},
    onFiles: () => {},
    onSend: () => {},
  }));

  assert.equal(channelHtml.includes("Teammate"), false, "ProjectChannel must never render Teammate");
  assert.equal(channelHtml.includes('aria-label="Agent terminals"'), false,
    "Project channel keeps the terminal switcher in Activity");
  assert.ok(channelHtml.includes('aria-label="Builder actions"'), "Active Builder byline exposes the role-context actions menu");
  assert.equal(channelHtml.includes('aria-label="Reply to Builder · Billing"'), false,
    "Historical Builder message must not be relabeled with the slot's later Billing slice");
  assert.ok(channelHtml.includes('aria-label="Reply to Builder"'));
  assert.ok(channelHtml.includes('aria-label="Reply to @helper-ops"'));
  assert.ok(channelHtml.includes('data-initial="H"'));
  assert.ok(channelHtml.replace(/<[^>]+>/g, "").includes("@helper-ops · Checking the queue status."), "Reply quote shows @handle for peer");
  assert.match(channelHtml, /channel-reply-draft.*“Checking the queue status\.”/, "Reply context identifies the peer’s exact message");
  assert.ok(channelHtml.includes("Legacy cleanup"), "Retired legacy_cleanup worker keeps its server-attributed role");

  // Inbox DMs from peers or retired workers cannot be replied to directly and must never preselect Architect.
  const peerDM = {
    id: "@you-1:9",
    target: "@you-1",
    seq: 9,
    sender: "helper-ops",
    sender_role: "peer",
    text: "Can you check staging?",
    mentions: [],
    sent_at_ms: 1700000009000,
  };
  const cleanupDM = {
    id: "@you-1:10",
    target: "@you-1",
    seq: 10,
    sender: "cleanup-retired",
    sender_role: "legacy_cleanup",
    text: "Cleanup finished.",
    mentions: [],
    sent_at_ms: 1700000010000,
  };
  assert.deepEqual({ ...replyRecipientForMessage(channelMessages[1], activeRoles) }, { to: "team" });
  assert.equal(replyRecipientForMessage(peerDM, activeRoles), undefined);
  assert.equal(replyRecipientForMessage(cleanupDM, activeRoles), undefined);
  assert.equal(
    replyRecipientForMessage({ ...peerDM, sender: "builder-2-retired", sender_role: "builder" }, activeRoles),
    undefined,
    "Retired Builder DM must not route to a different single active Builder",
  );
  assert.deepEqual(
    { ...replyRecipientForMessage({ ...peerDM, sender: "builder-1-0123456789ab", sender_role: "builder" }, activeRoles) },
    { to: "builder", serviceKey: "billing" },
    "Active Builder DM whose exact handle is on the roster routes to that Builder",
  );
  assert.deepEqual(
    { ...replyRecipientForMessage({ ...peerDM, sender: "guide-0123456789ab", sender_role: "guide" }, activeRoles) },
    { to: "guide" },
  );

  // With two live Builders, a DM from an idle Builder slot (no service_key) cannot route
  // to an unscoped builder target (which would address whichever slot is current).
  const twoBuilders = [
    ...activeRoles,
    {
      role: "builder",
      handle: "builder-2-0123456789ab",
      state: "waiting",
      attention: "none",
      assignment: "read",
      has_terminal: true,
      terminal_managed: true, availability: "running",
    },
  ];
  const idleBuilderDM = {
    id: "@you-1:11",
    target: "@you-1",
    seq: 11,
    sender: "builder-2-0123456789ab",
    sender_role: "builder",
    text: "Waiting for the next slice.",
    mentions: [],
    sent_at_ms: 1700000011000,
  };
  assert.equal(
    replyRecipientForMessage(idleBuilderDM, twoBuilders),
    undefined,
    "Idle Builder DM with two live Builders must not route to an unscoped builder target",
  );

  const agentsCtrl = createAgentsController({
    request: async () => ({ ok: true, result: {} }),
    refresh: async () => true,
    render: () => {},
    canAct: () => true,
    isSessionActive: () => true,
  });
  agentsCtrl.replyToMessage(peerDM, activeRoles);
  assert.equal(agentsCtrl.state.channelDraft.recipient.to, "team",
    "Opening an unreplyable peer DM must not preselect Architect");
  assert.equal(agentsCtrl.state.channelDraft.replyTo, undefined);
});

test("repository writes stay pending until the workspace read settles", async () => {
  const built = buildSync({
    entryPoints: [path.join(dirname, "src/workspace-adoption-controller.ts")],
    bundle: true, format: "cjs", platform: "node", write: false,
  });
  const module = { exports: {} };
  vm.runInNewContext(built.outputFiles[0].text, { module, exports: module.exports });
  const { createAdoptionController, workspaceAfterDiscard } = module.exports;
  const accepted = { ok: true, result: { reason: { type: "dependency_floor" } } };
  const stale = { ok: false, kind: "server", status: 409, message: "The checked commit changed." };
  const lost = { ok: false, kind: "network", status: 0, message: "The server did not answer." };
  const actions = [
    ["runBaseline", "commit"],
    ["startTestRepair", "commit"],
    ["approveTestRepair", "repair", "candidate"],
    ["discardTestRepair", "repair"],
    ["startLegacyCleanup", "change"],
    ["skipLegacyCleanup", "change"],
    ["approveLegacyCleanup", "cleanup", "candidate"],
    ["discardLegacyCleanup", "cleanup"],
  ];
  for (const [action, ...args] of actions) {
    for (const result of [accepted, stale, lost]) {
      let writes = 0;
      const discards = [];
      const read = Promise.withResolvers();
      const reading = Promise.withResolvers();
      const controller = createAdoptionController({
        closeReference: () => {},
        request: async () => { writes++; return result; },
        refresh: () => { reading.resolve("reading"); return read.promise; },
        canAct: () => true,
        render() {},
        announceStatus() {},
        acceptDiscard: (attempt) => discards.push(attempt),
      });
      const done = controller[action](...args);
      const first = await Promise.race([reading.promise, done.then(() => "finished")]);
      assert.equal(first, "reading", `${action} must refresh after ${result.kind ?? "acceptance"}`);
      const acceptedDiscard = result.ok && (action === "discardTestRepair" || action === "discardLegacyCleanup");
      assert.deepEqual(discards, acceptedDiscard ? [result.result] : []);
      const duplicate = controller[action](...args);
      assert.equal(writes, 1, `${action} is still disabled while reading after ${result.kind ?? "acceptance"}`);
      read.resolve(result.ok);
      await Promise.all([done, duplicate]);
      await controller[action](...args);
      assert.equal(writes, 2, `${action} can recover once reading ends`);
    }
  }

  const repair = { repair_id: "repair", state: "setup_failed" };
  const cleanup = { cleanup_id: "cleanup", state: "setup_failed" };
  const workspace = { test_repair: repair, migration: { cleanup }, version: 1 };
  const discardedRepair = { ...repair, state: "discarded" };
  const discardedCleanup = { ...cleanup, state: "discarded" };
  assert.equal(workspaceAfterDiscard(workspace, discardedRepair).test_repair, discardedRepair);
  assert.equal(workspaceAfterDiscard(workspace, discardedCleanup).migration.cleanup, discardedCleanup);
  assert.equal(workspaceAfterDiscard(workspace, { ...discardedRepair, repair_id: "earlier" }), workspace);
  assert.equal(workspaceAfterDiscard(workspace, { ...discardedCleanup, cleanup_id: "earlier" }), workspace);

  // A late request and a late read each belong to the old browser session.
  for (const resetDuringRead of [false, true]) {
    const oldWrite = Promise.withResolvers();
    const oldRead = Promise.withResolvers();
    const reading = Promise.withResolvers();
    const newWrite = Promise.withResolvers();
    const outcomes = [oldWrite.promise, newWrite.promise];
    let reads = 0;
    const announcements = [];
    const controller = createAdoptionController({
      closeReference: () => {},
      request: () => { assert.ok(outcomes.length, "an old completion must not reenable the new action"); return outcomes.shift(); },
      refresh: () => { reads++; reading.resolve(); return oldRead.promise; },
      canAct: () => true,
      render() {},
      announceStatus: (message) => announcements.push(message),
    });
    const oldAction = controller.startTestRepair("old-commit");
    if (resetDuringRead) {
      oldWrite.resolve(accepted);
      await reading.promise;
    }
    controller.resetSession();
    const newAction = controller.startTestRepair("new-commit");
    oldWrite.resolve(accepted);
    oldRead.resolve(false);
    await oldAction;
    assert.equal(reads, Number(resetDuringRead), "an old result must not start a new session's read");
    assert.equal(announcements.length, Number(resetDuringRead), "an old result must not announce in the new session");
    await controller.startTestRepair("new-commit");
    newWrite.resolve({ ok: false, kind: "server", status: 422, message: "The commit is unavailable." });
    await newAction;
  }
});

test("full check output follows cursors and aborts when another check opens", async () => {
  const built = buildSync({
    entryPoints: [path.join(dirname, "src/workspace-adoption-controller.ts")],
    bundle: true,
    format: "cjs",
    platform: "node",
    write: false,
  });
  const module = { exports: {} };
  vm.runInNewContext(built.outputFiles[0].text, { module, exports: module.exports, AbortController });
  const { createAdoptionController } = module.exports;

  const opA = "a".repeat(32);
  const opB = "b".repeat(32);
  const calls = [];
  let resolveSlowContinuation;
  const responses = [
    () => Promise.resolve({
      ok: true,
      result: { text: "page-1\n", next_cursor: "cur-a-2", captured_bytes: 21, dropped_bytes: 0 },
    }),
    () => Promise.resolve({
      ok: true,
      result: { text: "page-2\n", next_cursor: "cur-a-3", captured_bytes: 21, dropped_bytes: 0 },
    }),
    () => new Promise((resolve) => {
      resolveSlowContinuation = resolve;
    }),
    () => Promise.resolve({
      ok: true,
      result: { text: "other-check\n", captured_bytes: 12, dropped_bytes: 0 },
    }),
  ];
  const ctrl = createAdoptionController({
    closeReference: () => {},
    request: (op, payload, signal) => {
      calls.push({ op, payload: { ...payload }, keys: Object.keys(payload).sort(), signal });
      return responses.shift()();
    },
    refresh: async () => true,
    render: () => {},
    canAct: () => true,
    announceStatus: () => {},
  });

  ctrl.openOutput(opA, "Baseline check output");
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(calls[0].op, "read_check_output");
  assert.deepEqual(calls[0].keys, ["op_id"]);
  assert.deepEqual(calls[0].payload, { op_id: opA });
  assert.equal(calls[1].op, "read_check_output");
  assert.deepEqual(calls[1].keys, ["cursor"], "Continuation must send only cursor without op_id");
  assert.deepEqual(calls[1].payload, { cursor: "cur-a-2" });
  assert.equal(ctrl.state.evidence.output.pages.map(({ text }) => text).join(""), "page-1\npage-2\n");
  assert.equal(ctrl.state.evidence.output.nextCursor, "cur-a-3");

  // Start a slow continuation for opA, then switch to opB before it resolves.
  assert.deepEqual(calls[2].keys, ["cursor"]);
  assert.deepEqual(calls[2].payload, { cursor: "cur-a-3" });

  ctrl.openOutput(opB, "Repair check output");
  assert.equal(calls[2].signal.aborted, true);
  await new Promise((resolve) => setImmediate(resolve));
  assert.deepEqual(calls[3].keys, ["op_id"]);
  assert.deepEqual(calls[3].payload, { op_id: opB });
  assert.equal(ctrl.state.evidence.output.opID, opB);
  assert.equal(ctrl.state.evidence.output.pages.map(({ text }) => text).join(""), "other-check\n");

  // Delayed continuation from opA must never overwrite opB.
  resolveSlowContinuation({
    ok: true,
    result: { text: "stale-page-3\n", captured_bytes: 21, dropped_bytes: 0 },
  });
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(ctrl.state.evidence.output.opID, opB);
  assert.equal(ctrl.state.evidence.output.pages.map(({ text }) => text).join(""), "other-check\n");
  assert.equal(ctrl.state.evidence.output.nextCursor, undefined);
});

test("check log sections preserve matches and copied text across boundaries", async () => {
  const built = buildSync({
    entryPoints: [path.join(dirname, "src/domain/check-log.ts")],
    bundle: true,
    format: "cjs",
    platform: "node",
    write: false,
  });
  const module = { exports: {} };
  vm.runInNewContext(built.outputFiles[0].text, { module, exports: module.exports, performance, setTimeout });
  const { appendCheckOutput, findCheckLogMatch } = module.exports;
  const first = "x".repeat(65530) + "broken ";
  const last = "across sections\n";
  const pages = appendCheckOutput(appendCheckOutput([], first), last);
  assert.equal(pages.length, 2);
  assert.equal(pages.map(({ text }) => text).join(""), first + last);
  const signal = new AbortController().signal;
  const match = await findCheckLogMatch(pages, "broken across", { page: 0, offset: 0 }, signal);
  assert.deepEqual({ ...match }, { page: 0, offset: 65530 });
  const wrapped = await findCheckLogMatch(pages, "broken across", { page: 1, offset: 10 }, signal);
  assert.deepEqual({ ...wrapped }, { page: 0, offset: 65530 });
});

test("starting test source cancels when the check is replaced, but a repair can keep its original evidence", async () => {
  const built = buildSync({
    entryPoints: [path.join(dirname, "src/workspace-adoption-controller.ts")],
    bundle: true,
    format: "cjs",
    platform: "node",
    write: false,
  });
  const module = { exports: {} };
  vm.runInNewContext(built.outputFiles[0].text, { module, exports: module.exports, AbortController });
  const { createAdoptionController } = module.exports;
  const oldCheck = "a".repeat(32);
  const newCheck = "b".repeat(32);
  const repairBase = { op_id: oldCheck, commit: "a".repeat(40), state: "tests_failed" };
  const current = { op_id: newCheck, commit: "b".repeat(40), state: "tests_failed" };
  const workspace = { baseline: current, repository: { commit: current.commit } };
  const failure = { package: "example.com/project", test: "TestBehavior" };
  let canAct = true;
  let sourceSignal;
  let resolveSource;
  let logSignal;
  let resolveLog;
  let holdLog = false;
  let logReads = 0;
  let failureCapture = "complete";
  const controller = createAdoptionController({
    request: (op, payload, signal) => {
      if (op === "get_baseline_test_source") {
        assert.deepEqual({ ...payload }, { op_id: oldCheck, ...failure });
        sourceSignal = signal;
        return new Promise((resolve) => { resolveSource = resolve; });
      }
      if (op === "read_check_output") {
        logReads += 1;
        if (holdLog) {
          logSignal = signal;
          return new Promise((resolve) => { resolveLog = resolve; });
        }
        return Promise.resolve({ ok: true, result: { text: "saved output", captured_bytes: 12, dropped_bytes: 0 } });
      }
      assert.equal(op, "get_baseline_test_failures");
      return Promise.resolve({ ok: true, result: { capture: failureCapture, failures: [failure] } });
    },
    refresh: async () => true,
    render() {},
    canAct: () => canAct,
    announceStatus() {},
    closeReference() {},
  });
  controller.openBaselineOutput(oldCheck, "Starting test output");
  const source = controller.viewBaselineSource(failure);
  const opened = controller.state.evidence.output;
  controller.reconcileWorkspace(workspace, {
    reason: { type: "failed_baseline", value: repairBase },
  }, undefined);
  assert.equal(sourceSignal.aborted, false);
  assert.equal(controller.state.evidence.output, opened);
  assert.equal(controller.state.evidence.output.source.state, "loading");

  controller.reconcileWorkspace(workspace, undefined, undefined);
  assert.equal(sourceSignal.aborted, true);
  resolveSource({ ok: true, result: { files: [] } });
  await source;
  assert.equal(controller.state.evidence, null);

  const opener = {};
  controller.openBaselineOutput(oldCheck, "Starting test output", opener);
  await new Promise((resolve) => setImmediate(resolve));
  const version = controller.evidenceVersion;
  assert.equal(controller.readOutputFromFailure(failure, "test-cursor"), true);
  await new Promise((resolve) => setImmediate(resolve));
  const namedLog = controller.state.evidence.output;
  assert.equal(namedLog.selection.kind, "test");
  assert.equal(namedLog.selection.test, failure.test);
  assert.equal(controller.evidenceVersion, version, "drilling into the same check keeps its opener");
  canAct = false;
  const readsBeforeReconnect = logReads;
  assert.equal(controller.readFullOutput(), false);
  assert.equal(logReads, readsBeforeReconnect);
  assert.equal(controller.state.evidence.output, namedLog, "a blocked read preserves the displayed scope and bytes");

  canAct = true;
  holdLog = true;
  assert.equal(controller.readFullOutput(), true);
  const pendingSource = controller.viewBaselineSource(failure);
  const otherOpener = {};
  controller.openBaselineOutput(oldCheck, "Starting test output", otherOpener);
  assert.equal(logSignal.aborted, true);
  assert.equal(sourceSignal.aborted, true);
  assert.notEqual(controller.evidenceVersion, version);
  assert.equal(controller.state.evidence.opener, otherOpener);
  resolveLog({ ok: true, result: { text: "late page", captured_bytes: 9, dropped_bytes: 0 } });
  resolveSource({ ok: true, result: { files: [] } });
  await pendingSource;
  assert.equal(controller.state.evidence.output.selection, undefined);
  assert.equal(controller.state.evidence.output.source, undefined);
  assert.equal(controller.state.evidence.output.pages.length, 0);
  assert.equal(controller.state.evidence.output.failures.page.failures[0].test, failure.test);

  failureCapture = "partial";
  const priorLogReads = logReads;
  const details = { title: "Check timed out", summary: { kind: "guidance", text: "Highbay stopped the check at its time limit." } };
  controller.openBaselineOutput(oldCheck, details.title, opener, details);
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(controller.state.evidence.output.details, details);
  assert.equal(controller.state.evidence.output.failures.page.capture, "partial");
  assert.equal(controller.state.evidence.output.failures.page.failures[0].test, failure.test);
  assert.equal(logReads, priorLogReads, "opening an incomplete check reads its failure index without fetching its log");
});

test("diagram legend, compact mode, terminal top bar, and clickable auto-advancing design answers", () => {
  const entry = `
    export { DesignDiagram } from "./src/ui/design-diagram.tsx";
    export { TerminalPane } from "./src/ui/terminal.tsx";
    export { ProposalView, nextUnansweredDecisionKey } from "./src/features/proposal/proposal-view.tsx";
    export { ContractsView } from "./src/features/inspect/contracts-view.tsx";
    export { agreementBlockerPersonText } from "./src/domain/roles.ts";
    export { AnswerReceipt } from "./src/features/proposal/answer-receipt.tsx";
    export { WorkspaceStageBody } from "./src/workspace-stage-body.tsx";
    export { WorkspaceDesignTab } from "./src/workspace-design-tab.tsx";
    export { workspaceURL } from "./src/domain/journey.ts";
    export { createAdoptionController } from "./src/workspace-adoption-controller.ts";
    export { createReviewOpenState } from "./src/workspace-review.ts";
    export { computeCenteredZoomLayout, computeDiagramFit } from "./src/ui/diagram-layout.ts";
    export { QuestionCard } from "./src/ui/design-review.tsx";
    export { default as React } from "react";
    export { renderToStaticMarkup } from "react-dom/server";
  `;
  const built = buildSync({
    stdin: { contents: entry, resolveDir: dirname, loader: "tsx", sourcefile: "diagram-terminal-proposal-test.tsx" },
    bundle: true,
    format: "cjs",
    platform: "node",
    write: false,
    external: ["react", "react/jsx-runtime", "react-dom", "react-dom/server", "@goadesign/model-viewer", "@xterm/xterm", "@xterm/addon-fit"],
  });
  const localRequire = createRequire(path.join(dirname, "package.json"));
  const ReactMod = localRequire("react");
  const jsxRuntimeMod = localRequire("react/jsx-runtime");
  const capturedQuestionCards = [];
  const wrapJsx = (fn) => (type, props, key) => {
    if (typeof type === "function" && type.name === "QuestionCard") {
      capturedQuestionCards.push(props);
    }
    return fn(type, props, key);
  };
  const testRequire = (id) => {
    if (id === "react/jsx-runtime") {
      return {
        ...jsxRuntimeMod,
        jsx: wrapJsx(jsxRuntimeMod.jsx),
        jsxs: wrapJsx(jsxRuntimeMod.jsxs),
      };
    }
    if (id === "@goadesign/model-viewer") {
      return {
        ModelViewer: ReactMod.forwardRef((props, _ref) =>
          ReactMod.createElement("div", {
            className: "mdl-viewer",
            "data-stub-name-only": String(Boolean(props.nameOnly)),
            "data-stub-view": props.viewKey,
          })
        ),
      };
    }
    if (id === "@xterm/xterm") return { Terminal: class {} };
    if (id === "@xterm/addon-fit") return { FitAddon: class {} };
    return localRequire(id);
  };
  const module = { exports: {} };
  vm.runInNewContext(built.outputFiles[0].text, {
    module,
    exports: module.exports,
    require: testRequire,
    console,
    URL,
    URLSearchParams,
    Intl,
  });
  const {
    DesignDiagram, TerminalPane, ProposalView, ContractsView, AnswerReceipt, nextUnansweredDecisionKey, agreementBlockerPersonText,
    WorkspaceStageBody, createAdoptionController, computeCenteredZoomLayout, computeDiagramFit, createReviewOpenState,
    React, renderToStaticMarkup,
  } = module.exports;

  // 1. Diagram legend shows only visible roles/edges/marks; embedded sets data-model-compact; sequence omits legend.
  const model = JSON.stringify({
    name: "Dispatch",
    model: {
      people: [{
        id: "p1", key: "operator", name: "Operator", tags: "Element,Person",
        relationships: [{ id: "r1", key: "call_api", sourceId: "p1", destinationId: "c1", tags: "Relationship" }],
      }],
      softwareSystems: [
        { id: "ext1", key: "billing", name: "Billing", tags: "Element,Software System,External" },
        {
          id: "sys1", key: "dispatch", name: "Dispatch", tags: "Element,Software System",
          containers: [
            {
              id: "c1", key: "api", name: "API", tags: "Element,Container",
              relationships: [
                { id: "r2", key: "pub_ev", sourceId: "c1", destinationId: "c3", tags: "Relationship,Async" },
              ],
            },
            { id: "c2", key: "db", name: "Jobs DB", tags: "Element,Container,State store" },
            { id: "c3", key: "events", name: "Job Events", tags: "Element,Container,Event stream" },
          ],
        },
      ],
    },
    views: {
      containerViews: [{
        key: "services",
        title: "Services",
        softwareSystemId: "sys1",
        elements: [{ id: "p1" }, { id: "c1" }, { id: "c2" }, { id: "c3" }, { id: "ext1" }],
        relationships: [{ id: "r1" }, { id: "r2" }],
      }],
    },
  });
  const snapshotBase = {
    model_json: model,
    service_contracts: [],
    new_service_code: [],
    subject_kind: "proposal",
    change_id: "chg-1",
    request_revision: "rev-1",
  };
  const addr = (design) => ({ kind: "project-design", design });
  const fullHtml = renderToStaticMarkup(React.createElement(DesignDiagram, {
    scope: "Whole system",
    viewKey: "services",
    snapshot: snapshotBase,
    diffMarks: { api: "added", db: "changed" },
    address: addr,
    onNavigate: () => {},
  }));
  assert.ok(fullHtml.includes('class="model-legend"'), "spatial diagram must render Diagram key legend");
  assert.ok(fullHtml.includes('data-diagram-full="true"'), "full Architecture diagram must set data-diagram-full");
  assert.ok(fullHtml.includes(">Person<"), "legend must include visible Person role");
  assert.ok(fullHtml.includes(">Service<"), "legend must include visible Service role");
  assert.ok(fullHtml.includes(">State store<"), "legend must include visible State store role");
  assert.ok(fullHtml.includes(">Event stream<"), "legend must include visible Event stream role");
  assert.ok(fullHtml.includes(">Outside system<"), "legend must include visible Outside system role");
  assert.equal(fullHtml.includes(">This system<"), false, "legend must omit Software System when not drawn in view");
  assert.ok(fullHtml.includes(">Calls<"), "legend must include sync Calls arrow");
  assert.ok(fullHtml.includes(">Publishes or subscribes<"), "legend must include async arrow");
  assert.ok(fullHtml.includes("+ Added"), "legend must include visible Added diff mark");
  assert.ok(fullHtml.includes("~ Changed"), "legend must include visible Changed diff mark");
  assert.equal(fullHtml.includes("Removed"), false, "legend must omit absent Removed diff mark");

  const embeddedHtml = renderToStaticMarkup(React.createElement(DesignDiagram, {
    scope: "Preview",
    viewKey: "services",
    embedded: true,
    snapshot: snapshotBase,
    diffMarks: { api: "added" },
    address: addr,
    onNavigate: () => {},
  }));
  assert.equal(embeddedHtml.includes('data-model-compact="true"'), false, "embedded spatial diagram starts with full details");
  assert.ok(embeddedHtml.includes('data-embedded="true"'), "embedded diagram must set data-embedded");
  assert.equal(embeddedHtml.includes("Calls"), true, "embedded preview legend includes Calls arrow when edges exist");

  const seqHtml = renderToStaticMarkup(React.createElement(DesignDiagram, {
    scope: "Sequence",
    viewKey: "services",
    presentation: "sequence",
    snapshot: snapshotBase,
    address: addr,
    onNavigate: () => {},
  }));
  assert.equal(seqHtml.includes('class="model-legend"'), false, "sequence diagram must omit spatial legend");

  // 2. TerminalPane renders escape hint inside its single top label bar with no duplicate Close button.
  const termHtml = renderToStaticMarkup(React.createElement(TerminalPane, {
    role: "guide",
    roleState: {
      role: "guide",
      handle: "guide-1",
      state: "working",
      attention: "none",
      assignment: "read",
      has_terminal: true,
      terminal_managed: true, availability: "running",
    },
    changes: [],
    autoFocus: false,
    restartSeq: 0,
    disabled: false,
    restarting: false,
    showPaneLabel: true,
    labelledByTab: false,
    showEscapeHint: true,
    onConsumeAutoFocus: () => {},
    onCreateTicket: async () => ({ ok: false, message: "unused" }),
    onFocusEscape: () => {},
  }));
  assert.match(termHtml, /class="highbay-terminal-pane-label\b/);
  assert.ok(termHtml.includes('class="terminal-escape-hint"'), "escape hint must live inside terminal pane label");
  assert.equal(termHtml.includes("Close terminal"), false, "terminal pane must not duplicate dock close button");

  // An ended role still has a readable terminal view.
  const emptyTermHtml = renderToStaticMarkup(React.createElement(TerminalPane, {
    role: "builder",
    roleState: {
      role: "builder",
      handle: "builder-1",
      state: "ended",
      attention: "none",
      assignment: "read",
      has_terminal: false,
      terminal_managed: true, availability: "running",
    },
    changes: [],
    autoFocus: false,
    restartSeq: 0,
    disabled: false,
    restarting: false,
    showPaneLabel: true,
    labelledByTab: false,
    showEscapeHint: true,
    onConsumeAutoFocus: () => {},
    onCreateTicket: async () => ({ ok: false, message: "unused" }),
    onFocusEscape: () => {},
  }));
  assert.ok(emptyTermHtml.includes('class="highbay-terminal-empty"'), "stopped role without terminal renders empty state");
  assert.equal(emptyTermHtml.includes('class="highbay-terminal-pane-label"'), false, "empty terminal sits on light/dark dock surface, not dark terminal label bar");

  // 3. ProposalView renders the active question and moves to the next unanswered question after its answer.
  assert.equal(nextUnansweredDecisionKey([{ key: "q1" }, { key: "q2" }], "q1"), "q2", "answering q1 advances to q2");
  assert.equal(nextUnansweredDecisionKey([{ key: "q1" }, { key: "q2" }], "q2"), "q1", "answering q2 out of order wraps to q1");
  assert.equal(nextUnansweredDecisionKey([{ key: "q2" }], "q2"), undefined, "answering the last remaining question returns to overview");
  assert.equal(nextUnansweredDecisionKey([{ key: "q2" }], "q1"), undefined, "editing an already-answered question returns to overview");

  const proposalSnapshot = {
    ...snapshotBase,
    compared_with: "none",
    stale: false,
    refresh_state: "succeeded",
    layout_json: "{}",
    baseline_layout_dirty: false,
    system_context_views: [],
    services_views: [],
    proposal_flow_keys: [],
    diagnostics: [],
    based_on: [],
    agreed_predecessors: [],
    defects_to_recheck: [],
    skeptic_status: "pending",
    skeptic_findings: [],
    agreement: { state: "blocked", blockers: [{ kind: "decision", target_key: "q1", message: "Answer q1" }] },
    areas: [],
    decisions: [
      { key: "q1", prompt: "First question?", assessment: openDecisionAssessment, architect_view: "Why 1", options: [{ label: "Yes", no_structural_change: true, in_draft: true }] },
      { key: "q2", prompt: "Second question?", assessment: openDecisionAssessment, architect_view: "Why 2", options: [{ label: "No", no_structural_change: true, in_draft: true }] },
    ],
    decision_removals: [],
    decision_answers: [],
    changes: [],
    flows: [],
    trace_ticks: [],
    design_docs: { files: [], markdown_files: {}, service_docs: {} },
    goa_sources: [],
    story_sources: [],
  };
  const proposalBaseProps = {
    draftScope: "orders",
    changeID: "chg-1",
    revision: { change_id: "chg-1", summary: "Proposal summary", status: "needs_confirmation", request_revision: "rev-1", earlier_answer_reviews: [], question_carries: [], ambiguities: [] },
    snapshot: proposalSnapshot,
    decisionKey: undefined,
    designUpdates: [],
    questionsToAnswer: new Set(["q1", "q2"]),
    original: React.createElement("p", null, "Request"),
    disabled: false,
    error: null,
    draft: { choice: "option:Yes", words: "" },
    activeNote: null,
    sendingNote: false,
    onDraft: () => {},
    agreement: {
      state: "blocked", prominent: false, disabled: true, launchUnavailable: false,
      updating: false, includes: [], newServiceCode: [], waiting: { notReady: [], changed: [], unreadable: [], missing: [] }, onNavigate: () => {}, onAgree: () => {},
      coverage: { flows: [], affectedFlowKeys: new Set(), changeID: "chg-1", revision: "rev-1" },
    },
    walkFlows: [],
    walkAddress: (walk) => ({ kind: "change", id: "chg-1", proposal: { revision: "rev-1", walk } }),
    designAddress: addr,
    overviewAddress: { kind: "change", id: "chg-1", proposal: { revision: "rev-1" } },
    onNavigate: () => {},
    onDecision: () => {},
    reviewOpen: false,
    onToggleReview: () => {},
    onAnswer: () => {},
    replacingBuild: false,
    onCorrect: () => {},
    onDraftNote: () => {},
    onCancelNote: () => {},
    onSendNote: () => {},
  };
  const proposalHtml = renderToStaticMarkup(React.createElement(ProposalView, proposalBaseProps));
  assert.ok(proposalHtml.includes('class="design-studio-head"'), "ProposalView renders unified DesignStudioHeader");
  assert.ok(proposalHtml.includes('class="decision-stepper"'), "ProposalView embeds inline DecisionStepper when questions are open");
  // A running design check is quiet progress: the person sees the progress
  // line, not a Design checks blocker item carrying the server's message.
  const runningHtml = renderToStaticMarkup(React.createElement(ProposalView, {
    ...proposalBaseProps,
    snapshot: {
      ...proposalSnapshot,
      refresh_state: "running",
      agreement: { state: "blocked", blockers: [{ kind: "evaluation_running", message: "system design evaluation is currently running; wait for it to finish before confirming Agreement" }] },
    },
    questionsToAnswer: new Set(),
  }));
  assert.ok(runningHtml.includes("Highbay is checking the design…"), runningHtml);
  assert.equal(runningHtml.includes("system design evaluation is currently running"), false);
  assert.equal(runningHtml.includes("View design checks"), false);
  // The failed arm is the same checked/unchecked split #528's designChecked
  // reads: the agreement line names the failed check and links to the
  // checks pane, never the server's message. The pane's own sentence is
  // pinned at its owner below (static rendering does not open the pane).
  const failedHtml = renderToStaticMarkup(React.createElement(ProposalView, {
    ...proposalBaseProps,
    snapshot: {
      ...proposalSnapshot,
      refresh_state: "failed",
      agreement: { state: "blocked", blockers: [{ kind: "evaluation_failed", message: "system design evaluation failed: compile error in design/refunds.go" }] },
    },
    questionsToAnswer: new Set(),
  }));
  assert.ok(failedHtml.includes("check the latest draft"), failedHtml);
  assert.ok(failedHtml.includes("View design checks"), failedHtml);
  assert.equal(failedHtml.includes("compile error in design/refunds.go"), false);
  // One table walks none → running → failed → succeeded and renders BOTH
  // readers of the same snapshot — the Agreement evaluation blocker and
  // the Contracts empty line — so the evaluation-kind split and #528's
  // designChecked cannot drift apart.
  const evaluationRows = [
    {
      refresh_state: "none",
      blocker: { kind: "evaluation_not_run", message: "system design has not been evaluated yet; run refresh_story before confirming Agreement" },
      person: "Agreement opens after the design checks pass.",
      contracts: "Contracts appear once Highbay has checked this design.",
    },
    {
      refresh_state: "running",
      blocker: { kind: "evaluation_running", message: "system design evaluation is currently running; wait for it to finish before confirming Agreement" },
      person: "Highbay is checking the design…",
      contracts: "Contracts appear once Highbay has checked this design.",
    },
    {
      refresh_state: "failed",
      blocker: { kind: "evaluation_failed", message: "system design evaluation failed: compile error in design/refunds.go" },
      person: "check the latest draft",
      contracts: "Contracts appear once Highbay has checked this design.",
    },
    {
      refresh_state: "succeeded",
      blocker: { kind: "decision", target_key: "q1", message: "Answer q1" },
      person: undefined,
      contracts: "This design has no service contracts.",
    },
  ];
  for (const row of evaluationRows) {
    const rowSnapshot = {
      ...proposalSnapshot,
      refresh_state: row.refresh_state, stale: false,
      service_contracts: [], pulse_streams: [], pulse_pools: [],
      design_docs: { files: [], source_files: {}, markdown_files: {}, service_docs: {} },
      agreement: { state: "blocked", blockers: [row.blocker] },
    };
    const rowProposalHtml = renderToStaticMarkup(React.createElement(ProposalView, {
      ...proposalBaseProps, snapshot: rowSnapshot, questionsToAnswer: new Set(),
    }));
    const rowContractsHtml = renderToStaticMarkup(React.createElement(ContractsView, {
      snapshot: rowSnapshot, position: { kind: "contracts" }, address: addr, onNavigate: () => {},
    }));
    assert.ok(rowContractsHtml.includes(row.contracts), row.refresh_state + " contracts shows: " + row.contracts);
    if (row.person === undefined) {
      assert.equal(rowProposalHtml.includes("checking the design"), false, row.refresh_state + ": no checking line");
      assert.equal(rowProposalHtml.includes("check the design. The Architect"), false, row.refresh_state + ": no failed-check line");
      assert.equal(rowProposalHtml.includes("checked the design yet"), false, row.refresh_state + ": no unchecked line");
    } else {
      assert.ok(rowProposalHtml.includes(row.person), row.refresh_state + " agreement shows: " + row.person);
      assert.equal(rowProposalHtml.includes(row.blocker.message), false, row.refresh_state + ": the server message never reaches the person");
    }
  }
  // The checks pane's sentences, pinned at their one owner: the pane is
  // closed in static rendering, and these are what it shows each kind as.
  assert.equal(agreementBlockerPersonText({ kind: "evaluation_failed", message: "server-only" }),
    "Highbay couldn't check the design. The Architect fixes the problem, then you can confirm it.");
  assert.equal(agreementBlockerPersonText({ kind: "evaluation_running", message: "server-only" }),
    "Highbay is checking the design…");
  assert.equal(agreementBlockerPersonText({ kind: "evaluation_not_run", message: "server-only" }),
    "Highbay hasn't checked the design yet.");
  const restingHtml = renderToStaticMarkup(React.createElement(ProposalView, {
    ...proposalBaseProps,
    questionsToAnswer: new Set(),
    snapshot: { ...proposalSnapshot, decisions: [] },
  }));
  assert.ok(restingHtml.includes('class="req-card"'), "overview rests the submitted request as a card in the rail column");
  assert.ok(restingHtml.includes("<h3>Your request</h3>"), "the resting card carries the request heading");
  assert.ok(!restingHtml.includes("Read your request"), "with the card resting, no link opens the request pane onto itself");
  // The lifted reviewOpen state renders the record in the rail pane (and,
  // at the stage body, the same record over Architecture).
  const reviewRailHtml = renderToStaticMarkup(React.createElement(ProposalView, {
    ...proposalBaseProps,
    reviewOpen: true,
    snapshot: {
      ...proposalSnapshot,
      skeptic_findings: [{
        id: "f-release", title: "Release the copy first",
        skeptic_view: "If sending the notice fails, the copy stays held.",
        rechecks: [{ outcome: "passed", observation: "loans releases the copy first." }],
      }],
    },
  }));
  assert.ok(reviewRailHtml.includes('data-place="rail"'), reviewRailHtml);
  assert.ok(reviewRailHtml.includes("Release the copy first"), reviewRailHtml);
  assert.ok(reviewRailHtml.includes("1 review fix"), reviewRailHtml);
  const mixedReview = {
    ...proposalSnapshot,
    skeptic_findings: [
      {
        id: "f-release", title: "Release the copy first",
        skeptic_view: "If sending the notice fails, the copy stays held.",
        rechecks: [{ outcome: "passed", observation: "Loans releases the copy first." }],
      },
      {
        id: "f-expiry", title: "Specify when the hold ends",
        skeptic_view: "The expiration time is unclear.", rechecks: [],
      },
    ],
  };
  for (const decisionKey of [undefined, "q1"]) {
    const reviewed = renderToStaticMarkup(React.createElement(ProposalView, {
      ...proposalBaseProps, decisionKey, reviewOpen: true, snapshot: mixedReview,
    }));
    assertAppearsBefore(reviewed, "2 review findings", "First question?",
      "Both proposal entry points offer the full review before the question");
    assert.equal([...reviewed.matchAll(/>2 review findings<\/button>/g)].length, 1);
    assert.match(reviewed, /1 review fix[\s\S]*Loans releases the copy first\./);
    assert.match(reviewed, /Open findings[\s\S]*Specify when the hold ends/);
  }
  assert.doesNotMatch(restingHtml, /\d+ review findings?/);
  const { WorkspaceDesignTab, workspaceURL } = module.exports;
  const reviewVisits = [];
  const savedReview = WorkspaceDesignTab({
    snapshot: mixedReview,
    position: { kind: "architecture" },
    subject: { title: "Saved reservation design", changeID: "chg-1", revision: "r1", saved: true },
    reviewOpen: true,
    onToggleReview: () => reviewVisits.push("closed"),
    onNavigate: (address) => reviewVisits.push(workspaceURL(address)),
  });
  const overlay = savedReview.props.children.find((child) => child.props.place === "overlay");
  overlay.props.children.props.onOpenLinkedQuestion("q1");
  assert.equal(reviewVisits[0], "closed");
  const linkedQuestion = new URL(reviewVisits[1], "https://example.test").searchParams;
  assert.equal(linkedQuestion.get("revision"), "r1");
  assert.equal(linkedQuestion.get("decision"), "q1");
  assert.equal(linkedQuestion.get("version"), "saved", "a saved finding links to the question on that saved version");
  // The record survives gaining a revision annotation (a deep link opened
  // without one, then an in-app navigation naming it) and closes on a
  // real revision or change switch.
  const reviewState = createReviewOpenState(() => {});
  const liveAddress = { kind: "change", id: "chg-1" };
  const firstDesign = { brief: { change_id: "chg-1" }, design: { snapshot: { request_revision: "r1" } } };
  const newDesign = { ...firstDesign, design: { snapshot: { request_revision: "r2" } } };
  const architecture = { ...liveAddress, proposal: { revision: "r1", design: { kind: "architecture" } } };
  reviewState.forSelection(liveAddress, firstDesign, false).onToggleReview();
  assert.equal(reviewState.forSelection(architecture, null, false).reviewOpen, true,
    "a revision annotation for the same design keeps its review open");
  assert.equal(reviewState.forSelection(liveAddress, newDesign, false).reviewOpen, false,
    "a refresh closes the record when a bare link loads a newer revision");
  assert.equal(reviewState.forSelection(architecture, firstDesign, false).reviewOpen, false,
    "returning to the original revision does not reopen its record");
  reviewState.forSelection(liveAddress, firstDesign, false).onToggleReview();
  const olderAgreement = { ...liveAddress, proposal: { revision: "r0", saved: true } };
  assert.equal(reviewState.forSelection(olderAgreement, null, false).reviewOpen, false,
    "opening an older agreement closes the proposal record");
  reviewState.forSelection(liveAddress, firstDesign, false).onToggleReview();
  assert.equal(reviewState.forSelection(liveAddress, firstDesign, true).reviewOpen, false,
    "leaving Design closes the review even when Build shows the same change");
  // A pane docked over the canvas insets the fit centre by half the pane
  // width without changing scale: the diagram pans left, never shrinks.
  // computeDiagramFit and computeCenteredZoomLayout come from the entry bundle above.
  const fitBox = { x: 0, y: 0, width: 400, height: 200 };
  const plainFit = computeDiagramFit({ box: fitBox, width: 1600, height: 800, sequence: false });
  const insetFit = computeDiagramFit({ box: fitBox, width: 1600, height: 800, sequence: false, insetRight: 432 });
  assert.equal(insetFit.scrollX, false);
  assert.equal(insetFit.scale, plainFit.scale);
  assert.equal(insetFit.tx, plainFit.tx - 216);
  const wideBox = { x: 0, y: 0, width: 2400, height: 400 };
  const fitBesideReview = computeDiagramFit({
    box: wideBox, width: 1600, height: 800, sequence: false, fitWhole: true, insetRight: 432,
  });
  assert.ok(fitBesideReview.tx > 0 && fitBesideReview.tx + wideBox.width * fitBesideReview.scale <= 1600 - 432,
    "the whole drawing fits in the space beside the review pane");
  const zoomParams = {
    box: fitBox, width: 1600, height: 800, curScale: 1, curTx: 600, curTy: 300,
    curScrollLeft: 0, curScrollTop: 0, factor: 1.5, hasPanned: false, sequence: false,
  };
  const zoomed = computeCenteredZoomLayout(zoomParams);
  const zoomedInset = computeCenteredZoomLayout({ ...zoomParams, insetRight: 432 });
  assert.equal(zoomedInset.tx, zoomed.tx - 216);
  const waitingProps = {
    ...proposalBaseProps,
    snapshot: {
      ...proposalSnapshot,
      agreement: { state: "blocked", blockers: [
        { kind: "decision", target_key: "q1", message: "First answer required" },
        { kind: "decision", target_key: "q2", message: "Second answer required" },
      ] },
    },
    questionsToAnswer: new Set(["q2"]),
  };
  const renderWaiting = (designUpdates, onOpenChannel) =>
    renderToStaticMarkup(React.createElement(ProposalView, { ...waitingProps, designUpdates, onOpenChannel }));
  const takenFirst = "First question? · The Architect has taken this answer";
  const pendingFirst = "First question? · Saved · waiting for the Architect to pick it up";
  assert.ok(!renderWaiting([]).includes(takenFirst), "missing attention is not evidence the answer was taken");
  const answer = { decision_key: "q1", answer: "Yes", seen_revision: "rev-1", selection: "selected_option" };
  const acceptedUpdate = {
    update_id: "accepted",
    status: { state: "applying" },
    input: { kind: "answer", choices: [answer] },
  };
  assert.ok(renderWaiting([acceptedUpdate]).includes(takenFirst), "a taken choice names its own question");
  const documentUpdate = {
    ...acceptedUpdate,
    input: { kind: "document_edit", path: "docs/design.md", markdown: "Updated design." },
  };
  assert.ok(!renderWaiting([documentUpdate]).includes(takenFirst), "a document update alone does not cover a question");
  const pendingReply = [{ ...documentUpdate, reply: answer, status: { state: "pending" } }];
  const withReply = renderWaiting(pendingReply);
  assert.ok(withReply.includes(pendingFirst), "a saved reply names its decision and is awaiting pickup");
  assert.ok(!withReply.includes("Ask in Project channel"), "an active Architect gets time to take the update");
  assert.ok(renderWaiting(pendingReply, () => {}).includes("Ask in Project channel"),
    "a waiting Architect can be asked through Project channel");
  assert.ok(!withReply.includes("Second question? · Saved"),
    "a saved answer does not cover any other open question");
  assert.ok(proposalHtml.includes("First question?") && !proposalHtml.includes("Second question?"),
    "The Design overview renders only the active question");
  assert.equal(proposalHtml.includes('class="proposal-question-row"'), false,
    "retired flat proposal-question-row table must not render");
  assert.equal(proposalHtml.includes('class="ui-badge">Answer<'), false,
    "Answer control must not be a static unclickable Badge");

  const failedReceipt = {
    changeID: "chg-1",
    update: {
      update_id: "update-1",
      accepted_at: "2026-01-01T00:00:00Z",
      status: { state: "needs_attention", attention: { kind: "cannot_apply", reason: "The selected contact is unavailable." } },
    },
    compact: false,
    disabled: false,
    onChange: () => {},
    onNavigate: () => {},
  };
  const failedChoices = [
    { key: "q1", question: "First question?", answer: "Yes", updateID: "update-1" },
    { key: "q2", question: "Second question?", answer: "No", updateID: "update-1" },
  ];
  const failedGroup = renderToStaticMarkup(React.createElement(AnswerReceipt, { ...failedReceipt, choices: failedChoices }));
  assert.ok(failedGroup.includes('aria-label="Change answer to First question?"') &&
    failedGroup.includes('aria-label="Change answer to Second question?"') && !failedGroup.includes("Choose again"),
  "a failed group offers the replacement for each addressed choice without another chooser");
  const failedSingle = renderToStaticMarkup(React.createElement(AnswerReceipt, { ...failedReceipt, choices: failedChoices.slice(0, 1) }));
  assert.ok(failedSingle.includes("Choose again") && !failedSingle.includes("Change answer to"),
    "one failed choice has a single recovery action");

  // 3b. A choice sends the active question and identifies the next unanswered one.
  const recordedAnswers = [];
  const draftAnswer = { choice: "custom", words: "Notify the requester." };
  const storedAnswer = JSON.stringify({ ...draftAnswer, question: "First question?" });
  capturedQuestionCards.length = 0;
  const q1Html = renderToStaticMarkup(React.createElement(ProposalView, {
    ...proposalBaseProps,
    draft: { ...draftAnswer, stored: storedAnswer },
    decisionKey: "q1",
    onAnswer: (...args) => recordedAnswers.push(args),
  }));
  assert.ok(q1Html.includes("First question?"), "question screen renders active decision prompt");
  assert.equal(capturedQuestionCards.length, 1, "expected one QuestionCard mounted for q1");
  capturedQuestionCards[0].onAnswer({ type: "selected_option", value: "Yes" });
  assert.deepEqual(JSON.parse(JSON.stringify(recordedAnswers[0].slice(1))), [
    { type: "selected_option", value: "Yes" }, "q2",
    { key: 'highbay.orders.proposal-answer:["chg-1","rev-1","q1"]', stored: storedAnswer },
  ]);
  assert.equal(recordedAnswers[0][0].key, "q1");

  capturedQuestionCards.length = 0;
  renderToStaticMarkup(React.createElement(ProposalView, {
    ...proposalBaseProps,
    decisionKey: "q2",
    questionsToAnswer: new Set(["q1", "q2"]),
    onAnswer: (...args) => recordedAnswers.push(args),
  }));
  capturedQuestionCards[0].onAnswer({ type: "selected_option", value: "No" });
  assert.deepEqual(JSON.parse(JSON.stringify(recordedAnswers[1].slice(1))), [
    { type: "selected_option", value: "No" }, "q1",
    { key: 'highbay.orders.proposal-answer:["chg-1","rev-1","q2"]' },
  ]);
  assert.equal(recordedAnswers[1][0].key, "q2");

  capturedQuestionCards.length = 0;
  renderToStaticMarkup(React.createElement(ProposalView, {
    ...proposalBaseProps,
    decisionKey: "q2",
    questionsToAnswer: new Set(["q2"]),
    onAnswer: (...args) => recordedAnswers.push(args),
  }));
  capturedQuestionCards[0].onAnswer({ type: "selected_option", value: "No" });
  assert.equal(recordedAnswers[2][0].key, "q2");
  assert.equal(recordedAnswers[2][2], undefined);

  capturedQuestionCards.length = 0;
  renderToStaticMarkup(React.createElement(ProposalView, {
    ...proposalBaseProps,
    revision: {
      ...proposalBaseProps.revision,
      ambiguities: [{ id: "amb-1", question: "Which region?", explanation: "Region choice", options: ["US", "EU"], draft_option: "US" }],
    },
    decisionKey: "amb-1",
    questionsToAnswer: new Set(["q1", "amb-1"]),
    onAnswer: (...args) => recordedAnswers.push(args),
  }));
  capturedQuestionCards[0].onAnswer({ type: "selected_option", value: "US" });
  assert.equal(recordedAnswers[3][0].key, "amb-1");
  assert.equal(recordedAnswers[3][0].fromFlow, false);
  assert.equal(recordedAnswers[3][1].value, "US");
  assert.equal(recordedAnswers[3][2], "q1");

  // 3c. WorkspaceStageBody routes afterAnswer to the next unanswered decision when present, and back to overview when undefined.
  const noop = () => {};
  const proposalUpdates = [];
  const stageRevision = {
    change_id: "chg-1",
    summary: "Proposal summary",
    status: "needs_confirmation",
    request_revision: "rev-1",
    earlier_answer_reviews: [], question_carries: [],
    ambiguities: [],
  };
  const stageTeam = {
    team: "dispatch", channel: "#dispatch", roles: [], recent_messages: [],
    conversation_version: "1", saved_choices: {}, dismissed_notices: [], chorus_status: "connected", parallel_builder_limit: 1,
  };
  const stageProps = {
    workspace: {
      project: "dispatch",
      changes: [],
      designing: [],
      ready_proposals: [],
      ready_agreements: [],
      agreement_summaries: [],
      merged: [],
      unreadable: [],
      waiting: [],
      team: stageTeam,
    },
    address: { kind: "change", id: "chg-1", proposal: { revision: "rev-1", decision: "q1" } },
    team: stageTeam,
    messages: [],
    waiting: [
      { id: "w1", kind: "question", request: { type: "question", value: { change_id: "chg-1", request_revision: "rev-1", decision_key: "q1" } } },
      { id: "w2", kind: "question", request: { type: "question", value: { change_id: "chg-1", request_revision: "rev-1", decision_key: "q2" } } },
    ],
    disconnected: false,
    disabled: false,
    buildBusy: false,
    showBuild: false,
    heading: undefined,
    buildTitle: "",
    buildAddress: { kind: "build" },
    buildVerdict: undefined,
    building: false,
    missingAgreementTitle: false,
    agreementRow: () => ({ id: "", title: "", address: { kind: "project" } }),
    included: [],
    waitingAgreements: [],
    preparingAgreements: [],
    setAsideAgreements: [],
    buildDetails: null,
    buildDesign: null,
    testFindings: null,
    testFindingsError: undefined,
    buildError: undefined,
    buildOutcome: undefined,
    buildRecovery: undefined,
    agreementPhase: undefined,
    mergedDesign: null,
    verdict: null,
    verdictError: null,
    verdictActionError: undefined,
    verdictPending: false,
    onSelectVerdictSetAside: noop,
    onMergeVerdict: noop,
    onCheckTargetAgain: noop,
    selected: {
      brief: {
        change_id: "chg-1",
        brief: "Add dispatch alerts.",
        attachments: [],
        submitted_at: "2026-12-08T12:00:00Z",
        action: "none",
      },
      design: {
        revision: stageRevision,
        snapshot: proposalSnapshot,
        questionsToAnswer: new Set(["q1", "q2"]),
        deferred: false,
      },
      card: {
        change_id: "chg-1",
        summary: "Proposal summary",
        status: "needs_confirmation",
        request_revision: "rev-1",
        proposed_revision: stageRevision,
      },
    },
    subjectError: null,
    proposalError: null,
    proposalPending: false,
    questionDraft: { choice: "option:Yes", words: "" },
    unsentAnswer: "",
    onDraftAnswer: noop,
    historyButton: null,
    exportAgreed: async () => ({ ok: false, kind: "network", status: 0, message: "" }),
    documentDrafts: { read: () => ({ markdown: "", write: noop }), status: () => ({ sending: false, accepted: false, error: null, retry: noop }), unsent: () => [], observe: noop, resume: noop, discard: noop },
    buildLaunchDraft: null,
    onChangeBuildLaunchChoice: noop,
    onChangeBuildLaunchPermissions: noop,
    onAgreeProposal: noop,
    onUpdateProposal: (op, body, afterAddress) => proposalUpdates.push({ op, body, afterAddress }),
    waking: false,
    wakeMessage: null,
    startingSavedBrief: false,
    startSavedBriefMessage: null,
    savedServiceChoices: {},
    savedStrategyChoices: {},
    onChangeSavedService: noop,
    onChangeSavedStrategy: noop,
    onStartSavedBrief: noop,
    onSendBrief: noop,
    composer: null,
    adoption: createAdoptionController({
      closeReference: () => {},
      request: async () => ({ ok: true, result: {} }),
      refresh: async () => true,
      render: noop,
      canAct: () => true,
      announceStatus: noop,
    }),
    serviceTitles: new Map(),
    singleServiceKey: undefined,
    agents: { state: { open: false, tab: "channel", options: null, optionsChecked: true, refreshingOptions: false, optionsError: null }, openChannel: noop, openTerminal: noop, replyToMessage: noop, askArchitect: noop, refreshOptions: noop },
    companion: { state: { designNote: null, sentProposalRequest: null, sendingDesignNote: false, editablePath: undefined, designUpdatePending: false, savingLayout: false, layoutError: null }, openDesignNote: noop, draftDesignNote: noop, closeDesignNote: noop, sendDesignNote: noop, openLiveTrial: noop, copyEditablePath: noop, requestDesignAction: noop, diagramLayoutDraft: undefined, changeDiagramLayout: noop, saveDiagramLayout: noop },
    onNavigate: noop,
    onRefresh: noop,
    onRender: noop,
    onUpdateBuild: noop,
  };
  const stageEl = WorkspaceStageBody(stageProps);
  assert.equal(typeof stageEl.props.agreement.onRequestUpdate, "function", "a current readable proposal can request an update");
  const refusedReread = WorkspaceStageBody({ ...stageProps, subjectError: { message: "Server diagnostic." } }).props;
  const afterFailedReread = refusedReread.agreement;
  assert.ok(afterFailedReread !== undefined && afterFailedReread.onRequestUpdate === undefined,
    "the design left on screen by a failed reread offers no update");
  assert.equal(refusedReread.error, "Server diagnostic.", "a refusal keeps its words on the design left on screen");
  assert.equal(refusedReread.errorDetails, undefined);
  const faultedReread = WorkspaceStageBody({ ...stageProps, subjectError: { message: "Server diagnostic.", failure: { kind: "fault" } } }).props;
  assert.equal(faultedReread.error, "Highbay couldn’t read the latest version of this design.");
  assert.equal(faultedReread.errorDetails, "Server diagnostic.", "a fault keeps its output for Technical details");
  const firstChoice = { decision_key: "q1", answer: { type: "selected_option", value: "Yes" } };
  const secondChoice = { decision_key: "q2", answer: { type: "selected_option", value: "No" } };
  stageEl.props.onAnswer({ key: "q1", fromFlow: true }, firstChoice.answer, "q2", recordedAnswers[0][3]);
  stageEl.props.onAnswer({ key: "q2", fromFlow: true }, secondChoice.answer, undefined, recordedAnswers[1][3]);
  assert.equal(proposalUpdates[0].op, "answer_decisions");
  assert.deepEqual(JSON.parse(JSON.stringify(proposalUpdates[0].body)), {
    change_id: "chg-1", request_revision: "rev-1", answers: [firstChoice],
  });
  assert.equal(proposalUpdates[1].op, "answer_decisions");
  assert.deepEqual(JSON.parse(JSON.stringify(proposalUpdates[0].afterAddress)), { kind: "change", id: "chg-1", proposal: { revision: "rev-1", decision: "q2" } });
  assert.deepEqual(JSON.parse(JSON.stringify(proposalUpdates[1].afterAddress)), { kind: "change", id: "chg-1", proposal: { revision: "rev-1" } });
});

test("build preparation steps stream live progress across initial and successor targets", () => {
  const entry = `
    export { buildPreparationSteps, buildHeading } from "./src/features/build/build-model.ts";
    export { BuildView } from "./src/features/build/build-view.tsx";
    export { default as React } from "react";
    export { renderToStaticMarkup } from "react-dom/server";
  `;
  const built = buildSync({
    stdin: { contents: entry, resolveDir: dirname, loader: "tsx", sourcefile: "build-prep-test.tsx" },
    bundle: true,
    format: "cjs",
    platform: "node",
    write: false,
    external: ["react", "react-dom", "react-dom/server", "@goadesign/model-viewer", "@xterm/xterm", "@xterm/addon-fit"],
  });
  const localRequire = createRequire(path.join(dirname, "package.json"));
  const testRequire = (id) => {
    if (id === "react-dom") return { ...localRequire("react-dom"), createPortal: (node) => node };
    if (id === "@goadesign/model-viewer") return { ModelViewer: () => null };
    if (id === "@xterm/xterm") return { Terminal: class {} };
    if (id === "@xterm/addon-fit") return { FitAddon: class {} };
    return localRequire(id);
  };
  const module = { exports: {} };
  vm.runInNewContext(built.outputFiles[0].text, {
    module,
    exports: module.exports,
    require: testRequire,
    console,
    document: { activeElement: null },
    URL,
    URLSearchParams,
    Intl,
  });
  const { buildPreparationSteps, buildHeading, BuildView, React, renderToStaticMarkup } = module.exports;

  const baseTarget = {
    target: { id: "t-1", agreements: [{ change_id: "chg-1", request_revision: "rev-1" }] },
    paused: false,
    setup: { progress: { state: "preparing", step: "prepare_workers" } },
    running_attached_workers: [],
    phase: "implementing", worker_blockers: [],
  };
  const initialSteps = buildPreparationSteps(baseTarget);
  assert.deepEqual(
    JSON.parse(JSON.stringify(initialSteps.map((row) => [row.key, row.status]))),
    [["prepare_base", "done"], ["prepare_workers", "active"], ["start_workers", "pending"]],
    "initial build omits carry_work and advances steps from server state",
  );
  assert.equal(buildHeading({ change_id: "chg-1" }, baseTarget), "Preparing working copies");

  const successorSteps = buildPreparationSteps({
    ...baseTarget,
    previous_target: { id: "t-0", agreements: [] },
    setup: { progress: { state: "preparing", step: "start_workers" } },
  });
  assert.deepEqual(
    JSON.parse(JSON.stringify(successorSteps.map((row) => [row.key, row.status]))),
    [["prepare_base", "done"], ["carry_work", "done"], ["prepare_workers", "done"], ["start_workers", "active"]],
    "successor build includes carry_work and marks prior phases done",
  );
  assert.equal(
    buildHeading({ change_id: "chg-1" }, { ...baseTarget, setup: { progress: { state: "preparing", step: "start_workers" } } }),
    "Starting build agents",
  );

  const html = renderToStaticMarkup(React.createElement(BuildView, {
    heading: "Generating service code",
    phase: "preparing",
    preparationSteps: buildPreparationSteps({ ...baseTarget, setup: { progress: { state: "preparing", step: "prepare_base" } } }),
    services: [],
    included: [],
    waiting: [],
    proposals: [],
    busy: false,
    onNavigate: () => {},
  }));
  assert.ok(html.includes('class="build-list"') && html.includes('class="build-detail"'),
    "preparing build renders List-Detail workspace with Prepare row and detail pane");
  assert.ok(html.includes('data-status="active" data-animated="true"'), "active setup phase mark is animated");
  assert.ok(html.includes("Generate service contracts and code"));
  assert.ok(html.includes("Highbay is preparing working copies and build agents automatically."));

  const pausedHtml = renderToStaticMarkup(React.createElement(BuildView, {
    heading: "Build paused",
    phase: "preparing",
    paused: true,
    preparationSteps: buildPreparationSteps({ ...baseTarget, paused: true, setup: { progress: { state: "preparing", step: "prepare_workers" } } }),
    services: [],
    included: [],
    waiting: [],
    proposals: [],
    controls: { title: "Build", resume: () => {} },
    busy: false,
    onNavigate: () => {},
  }));
  assert.ok(pausedHtml.includes("Build paused") && !pausedHtml.includes("preparing working copies and build agents automatically"),
    "paused preparing build shows the pause in the heading without auto-start wording");
  assert.equal(pausedHtml.includes('data-animated="true"'), false, "paused preparing build stays motionless");

  const stoppedHtml = renderToStaticMarkup(React.createElement(BuildView, {
    heading: "Build setup stopped",
    phase: "setup_blocked",
    paused: false,
    preparationSteps: buildPreparationSteps({ ...baseTarget, setup: { progress: { state: "stopped", reason: "git error" } } }),
    services: [],
    included: [],
    waiting: [],
    proposals: [],
    recovery: { reason: "git error", action: "Retry setup", recover: () => {} },
    busy: false,
    onNavigate: () => {},
  }));
  assert.ok(stoppedHtml.includes("Setup stopped") && stoppedHtml.includes("git error") && stoppedHtml.includes("Retry setup") &&
    !stoppedHtml.includes("preparing working copies and build agents automatically"),
    "stopped setup keeps its reason and retry without claiming preparation is ongoing");
  assert.equal(stoppedHtml.includes('data-animated="true"'), false, "stopped setup stays motionless");
});

test("live report_progress cards, needs_you banner, 4-stage Chorus delivery tracker, Cmd+J messaging, and B2/B4 fixes", async (t) => {
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const React = uiRequire("react");
  const jsxRuntime = uiRequire("react/jsx-runtime");
  const { renderToStaticMarkup } = uiRequire("react-dom/server");
  const bundleModule = (entry, globals = {}) => {
    const built = buildSync({
      entryPoints: [path.join(dirname, entry)],
      bundle: true,
      format: "cjs",
      platform: "node",
      write: false,
      external: ["react", "react/jsx-runtime", "react-dom", "react-dom/client", "@radix-ui/*", "@xterm/*", "../model-viewer/model-viewer.js"],
    });
    const module = { exports: {} };
    vm.runInNewContext(built.outputFiles[0].text, {
      module,
      exports: module.exports,
      URLSearchParams,
      Date,
      Intl,
      document: { activeElement: null },
      HTMLElement: class {},
      ...globals,
      require: (id) => {
        if (id === "react") return React;
        if (id === "react/jsx-runtime") return jsxRuntime;
        if (id.startsWith("@xterm/") || id.includes("model-viewer")) return {};
        return uiRequire(id);
      },
    });
    return module.exports;
  };
  const conv = bundleModule("src/domain/conversation.ts");
  const ui = bundleModule("src/ui/index.ts");
  const qm = bundleModule("src/features/agents/quick-message.tsx");
  const ov = bundleModule("src/workspace-overlays.tsx", { document: undefined });

  const baseRole = {
    role: "guide",
    handle: "guide-1",
    state: "working",
    attention: "none",
    assignment: "active",
    has_terminal: true,
    terminal_managed: true, availability: "running",
    channel_read_seq: 4,
    progress: {
      stage: "designing",
      headline: "Modeling refund approval flow",
      change_id: "chg-1",
      updated_at: new Date().toISOString(),
      next_step: "Publish proposal for review",
      steps: [
        { title: "Read request", status: "done" },
        { title: "Write service contracts", status: "in_progress", detail: "design/refunds.go" },
      ],
    },
  };
  const userMsg1 = {
    id: "#team:5", seq: 5, target: "#team", sender: "you", sender_role: "you", recipient: { type: "one", value: "guide-1" },
    text: "@guide-1 please also check partial refunds", sent_at_ms: Date.now() - 5000,
    mentions: [{ handle: "guide-1", role: "guide" }],
  };
  const userMsg2 = {
    id: "#team:6", seq: 6, target: "#team", sender: "you", sender_role: "you", recipient: { type: "one", value: "guide-1" },
    text: "@guide-1 and cap retries at 3", sent_at_ms: Date.now() - 2000,
    mentions: [{ handle: "guide-1", role: "guide" }],
  };

  // 1. Delivery tracker: a known read position below the message is unread,
  // with the consecutive count, whatever the agent seems to be doing.
  const unread = conv.messageDeliveryStatus([userMsg1, userMsg2], [baseRole], "#team");
  assert.equal(unread?.phase, "unread");
  assert.equal(unread?.queuedCount, 2);

  // 2. The read position confirms delivery. Live project work is a separate fact.
  const working = conv.messageDeliveryStatus([userMsg1, userMsg2], [{
    ...baseRole, channel_read_seq: 6, has_terminal: false, terminal_managed: false, availability: "connected",
  }], "#team");
  assert.equal(working?.phase, "working");
  assert.equal(working?.readByAgent, true);

  const readWhileTerminalRuns = {
    ...baseRole, channel_read_seq: 6, assignment: "no_work", progress: undefined, observed_activity: "Working",
  };
  const readWhileActive = conv.messageDeliveryStatus([userMsg2], [readWhileTerminalRuns], "#team");
  assert.equal(readWhileActive?.phase, "read");
  assert.equal(readWhileActive?.terminalActivity, "Terminal active");
  assert.equal(working?.terminalActivity, undefined, "the receipt shows one activity fact");

  // 3. Read watermark advances and role goes idle without replying -> calm "read" (no infinite spinner).
  const read = conv.messageDeliveryStatus([userMsg1, userMsg2], [{ ...baseRole, state: "waiting", channel_read_seq: 6, progress: undefined }], "#team");
  assert.equal(read?.phase, "read");

  // 4. A role with unavailable status can still receive and read a message.
  const guidePermissionAttention = new Map([[baseRole.handle, "permission"]]);
  assert.equal(conv.messageDeliveryStatus([userMsg1], [{ ...baseRole, state: "starting", channel_read_seq: 4 }], "#team")?.phase, "waking");
  assert.equal(conv.messageDeliveryStatus([userMsg1], [{
    ...baseRole, availability: "unknown", state: "starting", has_terminal: false, channel_read_seq: 4,
  }], "#team")?.phase, "waking", "a confirmed launch can precede the terminal observation");
  assert.equal(conv.messageDeliveryStatus([userMsg1], [{ ...baseRole, state: "waiting", channel_read_seq: 4 }], "#team")?.phase, "unread");
  assert.equal(conv.messageDeliveryStatus([userMsg1], [{ ...baseRole, state: "needs_you", attention: "permission", channel_read_seq: 4 }], "#team", guidePermissionAttention)?.phase, "blocked");
  assert.equal(conv.messageDeliveryStatus([userMsg1], [{ ...baseRole, state: "unknown", attention: "none", channel_read_seq: 4 }], "#team")?.phase, "unread");
  // Without a read position from Chorus, Highbay cannot say whether it was read.
  const readUnknown = conv.messageDeliveryStatus([userMsg1], [{ ...baseRole, channel_read_seq: undefined }], "#team");
  assert.equal(readUnknown?.phase, "read_unknown");
  assert.equal(conv.messageDeliveryStatus([userMsg1], [{ ...baseRole, state: "unknown", attention: "none", channel_read_seq: 5 }], "#team")?.phase, "read");
  assert.equal(conv.messageDeliveryStatus([userMsg1], [{ ...baseRole, state: "ended", availability: "stopped", channel_read_seq: 4 }], "#team")?.phase, "offline");

  // 5. Direct reply_to clears delivery tracking cleanly.
  const directReply = {
    id: "#team:7", seq: 7, target: "#team", sender: "guide-1", sender_role: "guide", reply_to: 6,
    text: "Added partial refund support and capped retries at 3.", sent_at_ms: Date.now(),
    mentions: [], dismissed: false,
  };
  assert.equal(conv.messageDeliveryStatus([userMsg1, userMsg2, directReply], [baseRole], "#team"), undefined);

  // 5a. A receipt belongs to the exact agent the message was for. A new
  // Architect neither reads nor answers its predecessor's message, and
  // another Architect's reply does not answer guide-1's.
  const replacement = { ...baseRole, handle: "guide-2", state: "waiting", channel_read_seq: 9, progress: undefined };
  assert.equal(conv.messageDeliveryStatus([userMsg1, userMsg2], [replacement], "#team"), undefined,
    "the replacement's read position says nothing about the retired Architect");
  const otherReply = { ...directReply, sender: "guide-0" };
  assert.equal(conv.messageDeliveryStatus([userMsg1, userMsg2, otherReply], [baseRole], "#team")?.phase, "unread",
    "another Architect's reply does not answer guide-1's message");
  // The server names the one participant Chorus addressed; the live role
  // with that handle, in any letter case, holds the receipt.
  const capitalized = { ...userMsg1, recipient: { type: "one", value: "Guide-1" } };
  assert.equal(conv.messageDeliveryStatus([capitalized], [replacement, baseRole], "#team")?.agent.handle, "guide-1");
  // A reply goes to the author of the message it answers, which the server
  // names even when that message is outside the loaded page.
  const builderRole = {
    role: "builder", handle: "builder-1", service_key: "orders", state: "working", assignment: "active",
    has_terminal: true, terminal_managed: true, availability: "running", attention: "none", channel_read_seq: 2,
  };
  const replyToBuilder = { ...userMsg1, text: "Thanks, go ahead.", mentions: [], reply_to: 3,
    recipient: { type: "one", value: "builder-1" } };
  const toBuilder = conv.messageDeliveryStatus([replyToBuilder], [baseRole, builderRole], "#team");
  assert.equal(toBuilder?.agent.handle, "builder-1");
  assert.equal(toBuilder?.phase, "unread");
  // A message to several agents, or to @all, has no single reader whose
  // position could answer it, whichever agents its text names; nor has one
  // that addresses nobody.
  const skepticRole = { ...builderRole, role: "skeptic", handle: "skeptic-1", service_key: undefined, channel_read_seq: 9 };
  const toAllAndSkeptic = { ...userMsg1, text: "@all please review this with @skeptic-1",
    mentions: [{ handle: "skeptic-1", role: "skeptic" }], recipient: { type: "several", value: {} } };
  assert.equal(conv.messageDeliveryStatus([toAllAndSkeptic], [baseRole, builderRole, skepticRole], "#team"), undefined,
    "a broadcast claims no mentioned agent's receipt");
  const toNobody = { ...userMsg1, text: "Notes for later", mentions: [], recipient: { type: "none", value: {} } };
  assert.equal(conv.messageDeliveryStatus([toNobody], [baseRole, builderRole], "#team"), undefined,
    "a post that addresses no one is not the Architect's");

  const blockedBuilder = {
    role: "builder", handle: "builder-2", service_key: "billing",
    state: "needs_you", attention: "permission", assignment: "active",
    has_terminal: true, terminal_managed: true, availability: "running", activity: "Waiting for tool approval",
  };
  const blockedBuilderAttention = new Map([[blockedBuilder.handle, "permission"]]);
  const { WorkspaceActivity } = bundleModule("src/workspace-activity.tsx");
  const idleActivity = { agentMessageDrafts: new Map(), modelsOpen: false, modelActionFailure: null };
  const stoppedArchitect = {
    ...baseRole, state: "ended", availability: "stopped", has_terminal: false,
    progress: { ...baseRole.progress, headline: "Applying your design update", change_id: "chg-updating" },
  };
  const stopped = renderToStaticMarkup(React.createElement(WorkspaceActivity, {
    stageAgents: [],
    working: new Set(),
    observed: [{
      subject: { type: "change", value: "chg-updating" },
      work: [agentActivityFixture(stoppedArchitect.handle, "stopped")],
    }],
    workspace: {
      designing: [], merged: [], waiting: [],
      team: { roles: [stoppedArchitect], recent_messages: [], channel: "#team" },
    },
    address: { kind: "change", id: "chg-updating" },
    changes: [{ change_id: "chg-updating", summary: "Update receipts" }],
    delivery: conv.messageDeliveryStatus([userMsg1], [stoppedArchitect], "#team"),
    serviceTitles: new Map(),
    agents: { state: idleActivity },
    disabled: false,
    disconnected: false,
  }));
  assert.match(stopped, /data-tone="stopped"/);
  assert.match(stopped, />Start</);
  assert.match(stopped, /class="activity-panel-line"><strong>Architect<\/strong> <span class="activity-panel-separator">·<\/span> Stopped/);
  assert.doesNotMatch(stopped, /Applying your design update|Agent not running/);

  const firstRequest = "chg-first";
  const followingRequest = "chg-next";
  const firstBuildWorkspace = {
    designing: [{ change_id: followingRequest, state: "brief_saved" }], merged: [], waiting: [],
    has_current_design: false,
    open_build: { change_id: firstRequest, target_progress: {
      target: { id: "first-build", agreements: [{ change_id: firstRequest }] }, phase: "implementing",
    } },
    team: { roles: [stoppedArchitect], recent_messages: [], channel: "#team" },
  };
  for (const address of [{ kind: "build" }, { kind: "change", id: followingRequest, discover: true }]) {
    const activity = renderToStaticMarkup(React.createElement(WorkspaceActivity, {
      stageAgents: [],
      working: new Set(),
      observed: [{
        subject: { type: "change", value: followingRequest },
        work: [agentActivityFixture(stoppedArchitect.handle, "stopped_before_open")],
      }],
      workspace: firstBuildWorkspace,
      address, changes: [{ change_id: followingRequest, summary: "Extend refund support" }],
      serviceTitles: new Map(), agents: { state: idleActivity }, disabled: false, disconnected: false,
    }));
    assert.match(activity, /aria-expanded="false"/, `Activity stays collapsed as the first build runs on ${address.kind}`);
  }

  const requestTitles = [
    { change_id: firstRequest, summary: "Add a pickup-window reminder" },
    { change_id: followingRequest, summary: "Add a pickup-window reminder" },
  ];
  for (const { change_id, summary } of requestTitles) {
    const activityProps = {
      stageAgents: [],
      working: new Set([baseRole.handle]),
      observed: [{
        subject: { type: "change", value: change_id },
        work: [agentActivityFixture(baseRole.handle, "working", [], "Checking the pickup workflow")],
      }],
      workspace: { ...firstBuildWorkspace, open_build: { change_id: firstRequest },
        team: { ...firstBuildWorkspace.team, roles: [baseRole] } },
      address: { kind: "build" }, displayedChangeID: firstRequest,
      changes: requestTitles, serviceTitles: new Map(), disabled: false, disconnected: false,
    };
    const activity = renderToStaticMarkup(React.createElement(WorkspaceActivity, {
      ...activityProps, agents: { state: idleActivity },
    }));
    const opened = renderToStaticMarkup(React.createElement(WorkspaceActivity, {
      ...activityProps, agents: { state: { ...idleActivity, open: true, tab: "activity", terminal: null } },
    }));
    const headline = activity.match(/<span class="activity-panel-line">(.+?)<\/button>/)?.[1];
    assert.ok(headline, "Activity renders a disclosure headline");
    assertAppearsBefore(headline, "<strong>Architect</strong>", "Checking the pickup workflow", "Actor and step lead");
    if (change_id === firstRequest) {
      assert.ok(!headline.includes(summary), "Activity leaves out the title of the request already on the page");
      assert.ok(!opened.includes(summary), "The open card also leaves out the title already on the page");
    } else {
      assertAppearsBefore(headline, "Checking the pickup workflow", summary, "Another request follows the step");
      assert.match(opened, /<a [^>]*href="[^"]*chg-next[^>]*>Add a pickup-window reminder<\/a>/,
        "The open card links to another request with the same title");
    }
  }

  const roster = [
    { ...blockedBuilder, handle: "builder-catalog", service_key: "catalog" },
    { ...blockedBuilder, handle: "builder-loans", service_key: "loans" },
    { ...baseRole, handle: "tester", role: "test_writer" },
  ];
  const { workingAgentHandles, hasLiveManagedWork } = bundleModule("src/domain/roles.ts");
  const renderProjectActivity = (work, roles = roster, open = false, delivery) => {
    const observed = [{ subject: { type: "project", value: {} }, work }];
    return renderToStaticMarkup(React.createElement(WorkspaceActivity, {
      stageAgents: [],
      observed, working: workingAgentHandles(observed),
      workspace: {
        designing: [], merged: [], waiting: [],
        team: { roles, recent_messages: [], channel: "#team" },
      },
      address: { kind: "project" }, delivery,
      changes: [], serviceTitles: new Map(),
      agents: { state: { ...idleActivity, open, tab: "activity", terminal: null } },
      disabled: false, disconnected: false,
    }));
  };
  const finishedSkeptic = {
    ...skepticRole, state: "waiting",
    milestones: [{ kind: "review_submitted", status: "done", title: "Review submitted" }],
  };
  const finishedReview = [{ actor: { type: "agent", value: {
    handle: finishedSkeptic.handle, state: { type: "idle", value: {} },
  } } }];
  const finished = renderProjectActivity(finishedReview, [finishedSkeptic], true);
  assert.match(finished, /data-milestone="review_submitted"[\s\S]*Review submitted/);
  assert.doesNotMatch(finished, /class="activity-panel-state"[^>]*>Finished/,
    "A saved review supplies the completed card's outcome without implying a channel post");
  assert.doesNotMatch(finished, /Terminal active/);

  // A follow-up can be read and answered in the same terminal turn as the
  // review submission. Compare the observed state without inferring a reply.
  const activeSkeptic = { ...finishedSkeptic, state: "working", assignment: "no_work" };
  const unassignedBuilder = { ...builderRole, assignment: "no_work", channel_read_seq: 9 };
  const terminalOnlyActivity = renderProjectActivity(finishedReview, [activeSkeptic, unassignedBuilder], true);
  assert.match(terminalOnlyActivity, /Review submitted[\s\S]*>Open terminal · Active</);
  assert.match(terminalOnlyActivity, />Open Builder · Orders terminal · Active</);
  assert.doesNotMatch(terminalOnlyActivity, /data-activity-working|1 working/);
  for (const [role, name] of [[activeSkeptic, "Skeptic"], [unassignedBuilder, "Builder · Orders"]]) {
    const question = { ...userMsg2, recipient: { type: "one", value: role.handle } };
    const receiptMarkup = (agent) => renderToStaticMarkup(React.createElement(qm.DeliveryStatusLine, {
      tracker: conv.messageDeliveryStatus([question], [agent], "#team"),
    }));
    const activeReceipt = receiptMarkup(role);
    assert.ok(activeReceipt.includes(`Read by ${name} · Terminal active`));
    assert.doesNotMatch(activeReceipt, /data-animated|Working|reply in progress/);
    const waitingReceipt = receiptMarkup({ ...role, state: "waiting" });
    assert.ok(waitingReceipt.includes(`Read by ${name}</strong>`));
    assert.doesNotMatch(waitingReceipt, /Terminal active/);
    assert.equal(conv.messageDeliveryStatus([question, { ...directReply, sender: role.handle }], [role], "#team"),
      undefined, "an exact reply ends the receipt even if the terminal remains active");
  }
  for (const { states, first, order } of [
    {
      states: ["working", "working", "working"],
      first: "Builder · Catalog",
      order: ["builder-catalog", "builder-loans", "tester"],
    },
    {
      states: ["working", "working", "permission"],
      first: "Tester",
      order: ["tester", "builder-catalog", "builder-loans"],
    },
    {
      states: ["between_steps", "working", "stopped"],
      first: "Builder · Loans",
      order: ["builder-loans", "builder-catalog", "tester"],
    },
  ]) {
    const work = roster.map((role, index) => agentActivityFixture(role.handle, states[index]));
    const activity = renderProjectActivity(work);
    assert.ok(activity.includes(`class="activity-panel-line"><strong>${first}</strong>`),
      "the headline names the first agent in the ordered activity");
    const opened = renderProjectActivity(work, roster, true);
    assert.deepEqual(Array.from(opened.matchAll(/data-activity-role="([^"]+)"/g), (match) => match[1]), order,
      "the headline and rows prioritize attention, then live work, while keeping team order within each group");
  }
  const mixedRoster = [
    { ...roster[2], availability: "connected", terminal_managed: false },
    { ...roster[0], state: "waiting" },
    { ...roster[1], state: "waiting" },
  ];
  const mixedWork = mixedRoster.map((role, index) => agentActivityFixture(
    role.handle, index === 0 ? "working" : "between_steps",
    [{ title: "Check the saved agreement", status: "in_progress" }],
  ));
  const mixedActivity = renderProjectActivity(mixedWork, mixedRoster, true);
  assert.equal((mixedActivity.match(/Between steps/g) ?? []).length, 2);
  assert.match(mixedActivity, /1 working/, "one active role is not multiplied by two retained checklists");
  const workingHandles = workingAgentHandles([{ subject: { type: "project", value: {} }, work: mixedWork }]);
  assert.deepEqual(Array.from(workingHandles), [mixedRoster[0].handle]);
  assert.equal(hasLiveManagedWork(mixedRoster, workingHandles), false, "the one active attached role does not pulse the managed Agents dot");

  // A running agent Highbay does not see working is shown by its last report:
  // its checklist under the report's date, claiming neither work nor a wait.
  const reportedRole = { ...roster[2], handle: "test-repair-1", role: "test_repair", state: "unknown", progress: undefined };
  const lastReport = {
    headline: "Updating the dependencies", reported_at: "2026-12-15T18:50:50Z", subject: { type: "project", value: {} },
    steps: [{ title: "Read the assignment", status: "done" }, { title: "Reproduce the failure", status: "in_progress" }],
  };
  const reportedFixture = (report) => [{ actor: { type: "agent", value: {
    handle: reportedRole.handle, state: { type: "reported", value: { last_report: report } },
  } } }];
  const reportedWork = reportedFixture(lastReport);
  const reportedActivity = renderProjectActivity(reportedWork, [reportedRole], true);
  assert.match(reportedActivity, /data-checklist-status="true">Last report [^<·]+</);
  assert.match(reportedActivity, /activity-panel-checklist[\s\S]*Reproduce the failure/);
  assert.match(reportedActivity, /Last report [^<·]+ · Reproduce the failure \(2 of 2\)/, "the shelf row dates the report and names its step");
  assert.equal((reportedActivity.match(/Last report/g) ?? []).length, 2, "the shelf row and the checklist each say it once");
  assert.doesNotMatch(reportedActivity, /Stopped|Between steps|Working|data-activity-working/);
  assert.deepEqual(Array.from(workingAgentHandles([{ subject: { type: "project", value: {} }, work: reportedWork }])), []);
  // A report without a checklist is one dated line in the open card.
  const headlineWork = reportedFixture({ ...lastReport, steps: [] });
  assert.match(renderProjectActivity(headlineWork, [reportedRole], true),
    /class="activity-panel-state"[^>]*>Last report [^<·]+ · Updating the dependencies</);

  // The collapsed row receives the real tracker. The open card shows the role's report.
  const sentToReported = { ...userMsg1, mentions: [{ handle: reportedRole.handle, role: "test_repair" }],
    recipient: { type: "one", value: reportedRole.handle } };
  for (const { role, work, phase, label } of [
    { role: reportedRole, work: reportedWork, phase: "unread", label: "Message unread" },
    { role: { ...reportedRole, state: "starting" }, work: [agentActivityFixture(reportedRole.handle, "starting")],
      phase: "waking", label: "Message sent" },
    { role: { ...reportedRole, channel_read_seq: undefined }, work: reportedWork,
      phase: "read_unknown", label: "No read receipt" },
    { role: { ...reportedRole, availability: "unknown" }, work: reportedWork,
      phase: "offline", label: "No read receipt" },
    { role: { ...reportedRole, state: "ended", availability: "stopped", has_terminal: false }, work: [],
      phase: "offline", label: "Agent not running" },
  ]) {
    const delivery = conv.messageDeliveryStatus([sentToReported], [role], "#team");
    assert.equal(delivery?.phase, phase);
    const summary = renderProjectActivity(work, [role], false, delivery);
    assert.match(summary, new RegExp('class="activity-panel-line"><strong>[^<]+</strong> <span class="activity-panel-separator">·</span> ' + label));
  }

  // The request overview dates the Architect's last report as Activity does,
  // on a laptop and in the phone summary.
  const { selectStageActivity } = bundleModule("src/workspace-stage-activity.ts");
  const { ArchitectWork, ArchitectWorkSummary } = bundleModule("src/features/brief/architect-work.tsx");
  const guideRole = {
    role: "guide", handle: "guide-1", state: "unknown", assignment: "no_work", attention: "none",
    has_terminal: true, terminal_managed: true, availability: "running",
  };
  const guideState = { type: "reported", value: { last_report: {
    headline: "Reviewing delivery options", reported_at: "2026-12-15T18:50:50Z", subject: { type: "request", value: "refunds" },
    steps: [{ title: "Read the request", status: "done" }, { title: "Draft the design", status: "in_progress" }],
  } } };
  const workspace = {
    team: { roles: [guideRole] },
    activity: [{ subject: { type: "change", value: "refunds" }, work: [{ actor: { type: "agent", value: { handle: guideRole.handle, state: guideState } } }] }],
  };
  const { guideWork, backgroundWork, stageAgents } = selectStageActivity(
    { kind: "change", id: "refunds" }, workspace, { brief: { change_id: "refunds" } }, null, false, false, null,
  );
  assert.equal(guideWork?.state, guideState);
  assert.deepEqual(stageAgents.map(({ handle }) => handle), [guideRole.handle], "the panel says the Architect's work is on the page");
  assert.equal(backgroundWork.length, 0);
  // Above its checklist the card dates the report once; the checklist shows the step.
  const card = renderToStaticMarkup(React.createElement(ArchitectWork, { work: guideWork, showChecklist: true }));
  assert.match(card, /<p>Last report [^<·]+<\/p>/);
  assert.equal(card.split("Draft the design").length, 2, "the current step appears once");
  assert.match(renderToStaticMarkup(React.createElement(ArchitectWork, { work: guideWork })),
    /<p>Last report [^<·]+ · Draft the design \(2 of 2\)<\/p>/, "without a checklist the line names the step");
  // The phone summary gives the date its own line, so the step keeps the full width.
  assert.match(renderToStaticMarkup(React.createElement(ArchitectWorkSummary, { work: guideWork })),
    /<strong>Architect<\/strong><span>Last report [^<·]+<\/span><span>Draft the design \(2 of 2\)<\/span>/);
  const headlineGuide = { ...guideWork, state: { type: "reported", value: { last_report: { ...guideState.value.last_report, steps: [] } } } };
  assert.match(renderToStaticMarkup(React.createElement(ArchitectWork, { work: headlineGuide, showChecklist: true })),
    /<p>Last report [^<·]+ · Reviewing delivery options<\/p>/, "a report without steps names its headline");
  assert.match(renderToStaticMarkup(React.createElement(ArchitectWorkSummary, { work: headlineGuide })),
    /<span>Last report [^<·]+<\/span><span>Reviewing delivery options<\/span>/);

  // 7. QuickMessagePopover uses plain labels (matching Project channel), truthful observed copy,
  // readOnly while busy so focus stays off BODY, and DeliveryStatusLine without duplicate terminal buttons.
  const quickMessage = {
    open: true, stage: "build", roles: [baseRole, blockedBuilder],
    working: new Set([baseRole.handle]),
    words: "", recipient: { to: "guide" }, busy: true, disabled: false, error: null,
    tracker: unread, onClose: () => {}, onWords: () => {}, onRecipient: () => {},
    onSend: () => {}, onOpenChannel: () => {},
  };
  const popHtml = renderToStaticMarkup(React.createElement(qm.QuickMessagePopover, quickMessage));
  assert.ok(popHtml.includes("Suggested prompts"));
  assert.ok(popHtml.includes("2 messages sent · Waiting to be read"));
  assert.ok(popHtml.includes("Busy right now · you can still leave a message"));
  assert.equal(popHtml.includes("your message is waiting"), false,
    "an agent that seems busy is no evidence that the message waits for its turn");
  assert.equal(popHtml.includes("will read next"), false, "Rule 5: must not promise unread processing order");
  assert.equal(popHtml.includes("@Architect"), false, "Rule 9/10: quick message must use plain role labels matching Project channel");
  assert.ok(popHtml.includes('readOnly=""') && !/<textarea[^>]*\bdisabled\b/.test(popHtml),
    "QuickMessagePopover textarea must use readOnly while sending so focus does not drop to BODY");
  const channelPopHtml = renderToStaticMarkup(React.createElement(qm.QuickMessagePopover, {
    ...quickMessage, words: "@Builder · catalog Please check this", recipient: { to: "team" }, busy: false, tracker: undefined,
  }));
  assert.match(channelPopHtml, /role="combobox"[^>]*>[^]*?<span[^>]*>Project channel<\/span>/,
    "the shared channel draft keeps the Project channel recipient in Quick message");
  assert.doesNotMatch(channelPopHtml, /data-role="guide"|quick-message-busy/,
    "the channel route does not show an individual recipient or that agent's availability");

  const workingReceipt = renderToStaticMarkup(React.createElement(qm.DeliveryStatusLine, { tracker: working }));
  assert.match(workingReceipt, /Read by Architect · Project work in progress/);
  assert.doesNotMatch(workingReceipt, /delivery-detail|Modeling refund approval flow/,
    "Reading a reply must not repeat the Architect's previous work in the delivery receipt");
  const architectTerminalReceipt = renderToStaticMarkup(React.createElement(qm.DeliveryStatusLine, { tracker: readWhileActive }));
  assert.match(architectTerminalReceipt, /Read by Architect · Terminal active/);
  assert.doesNotMatch(architectTerminalReceipt, /data-animated|Project work in progress/);
  const unreadReceipt = renderToStaticMarkup(React.createElement(qm.DeliveryStatusLine, { tracker: unread }));
  assert.match(unreadReceipt, /2 messages sent · Waiting to be read/);
  assert.doesNotMatch(unreadReceipt, /Busy|Delivering|Modeling refund approval flow/);
  const readUnknownReceipt = renderToStaticMarkup(React.createElement(qm.DeliveryStatusLine, { tracker: readUnknown }));
  assert.match(readUnknownReceipt, /Sent · Read status unavailable/);

  // A page that cannot read the workspace after the server's build changed
  // predates the server's data: it asks for a reload instead of promising to
  // catch up.
  const noticeProps = {
    sessionStatus: "active", unsavedLines: [], fileNames: [], readError: { workspaceReplaced: false },
    openFailed: false, replacementLinkRejected: false,
    onOpenPendingLink: () => {}, onStayOnPage: () => {}, updateStatus: null, updateProgress: null,
    selectedFileNames: [], disabled: false, onInstallUpdate: () => {}, onCheckUpdateRestart: () => {},
    onReloadPage: () => {},
  };
  const reconnecting = renderToStaticMarkup(React.createElement(ov.WorkspaceNotices, { ...noticeProps, uiBuildChanged: false }));
  assert.match(reconnecting, /Reconnecting to the Highbay server/);
  const outdatedPage = renderToStaticMarkup(React.createElement(ov.WorkspaceNotices, { ...noticeProps, uiBuildChanged: true }));
  assert.doesNotMatch(outdatedPage, /Reconnecting|catches up/);
  assert.match(outdatedPage, /Highbay was updated\. Reload this page to continue\./);

  // 7a. Blocked DeliveryStatusLine shows calm status text without duplicating StageAttentionBanner's Open terminal button.
  const blockedTracker = conv.messageDeliveryStatus(
    [{ id: "#team:40", seq: 40, target: "#team", sender: "you", sender_role: "you", recipient: { type: "one", value: "builder-2" }, text: "@builder-2 status?", mentions: [{ handle: "builder-2", role: "builder", service_key: "billing" }], sent_at_ms: Date.now() }],
    [blockedBuilder],
    "#team",
    blockedBuilderAttention,
  );
  assert.equal(blockedTracker?.phase, "blocked");
  const blockedReceiptHtml = renderToStaticMarkup(React.createElement(qm.DeliveryStatusLine, {
    tracker: blockedTracker,
    onOpenChannel: () => {},
    compact: true,
  }));
  assert.equal(blockedReceiptHtml.includes("Open terminal"), false,
    "DeliveryStatusLine must not duplicate StageAttentionBanner's Open terminal button");

  // 7aa. resolveAddressedRole never falls back to roles[0] when no Architect or addressed role exists.
  assert.equal(
    conv.messageDeliveryStatus(
      [{ id: "#team:41", seq: 41, target: "#team", sender: "you", sender_role: "you", recipient: { type: "none", value: {} }, text: "Hello?", mentions: [], sent_at_ms: Date.now() }],
      [blockedBuilder],
      "#team",
    ),
    undefined,
    "messageDeliveryStatus must return undefined rather than attributing an unmentioned message to roles[0]",
  );
  assert.equal(
    conv.messageDeliveryStatus(
      [{ id: "#team:42", seq: 42, target: "#team", sender: "you", sender_role: "you", recipient: { type: "one", value: "skeptic-1" }, text: "@skeptic check", mentions: [{ handle: "skeptic-1", role: "skeptic" }], sent_at_ms: Date.now() }],
      [baseRole],
      "#team",
    ),
    undefined,
    "messageDeliveryStatus must return undefined when an explicitly mentioned role is absent",
  );

  // 7ab. Rule 8: AgentMessageCallout and BuildChannelActivity are deleted; Discover retains LiveTeamCard.
  assert.equal("AgentMessageCallout" in ui, false, "AgentMessageCallout is deleted in favor of anchored NeedsYouTray + ArrivalToast");
  const buildViewMod = bundleModule("src/features/build/build-view.tsx");
  assert.equal("BuildChannelActivity" in buildViewMod, false, "BuildChannelActivity is deleted from reading stages");
  // 7b. Closed-channel bursts never drop pending receipts or reply-to-user parents when recent_messages scrolls past 5 items.
  const ctrlMod = bundleModule("src/workspace-agents-controller.ts");
  const freshCtrl = ctrlMod.createAgentsController({
    request: async () => ({ ok: true, result: {} }),
    refresh: async () => true,
    render: () => {},
    canAct: () => true,
    isSessionActive: () => true,
  });
  freshCtrl.state.conversation = {
    team: "orders", channel: "#team", chorus_status: "connected",
    messages: [userMsg1],
  };
  freshCtrl.state.readConversationVersion = "v26";
  const offlineBuilder = {
    role: "builder", handle: "builder-intake", service_key: "intake",
    state: "ended", attention: "none", assignment: "unread",
    has_terminal: false, terminal_managed: false, availability: "stopped", channel_read_seq: 5,
  };
  const newerBuilderMsg = {
    id: "#team:27", seq: 27, target: "#team", sender: "you", sender_role: "you", recipient: { type: "one", value: "builder-intake" },
    text: "@builder-intake check timeout", sent_at_ms: Date.now() - 10000,
    mentions: [{ handle: "builder-intake", role: "builder", service_key: "intake" }],
  };
  const updatedTeam = {
    team: "orders", channel: "#team", chorus_status: "connected",
    conversation_version: "v27", max_parallel_builders: 1,
    dismissed_notices: [], saved_choices: {},
    roles: [{ ...baseRole, state: "waiting", channel_read_seq: 5, progress: undefined }, offlineBuilder],
    recent_messages: [userMsg1, newerBuilderMsg],
  };
  const updatedTracker = freshCtrl.deliveryTracker(updatedTeam);
  assert.equal(updatedTracker?.sent.seq, 27, "deliveryTracker must prefer fresher recent_messages over stale closed-channel cache");
  assert.equal(updatedTracker?.agent.handle, "builder-intake");
  assert.equal(updatedTracker?.phase, "offline");
  assert.equal(updatedTracker?.queuedCount, 1, "delivery count must not include earlier user messages addressed to a different agent");
  // Now suppose #27 was cached in the closed channel (or accepted via send) and 5 unrelated Architect updates push #27 out of recent_messages.
  freshCtrl.state.conversation = {
    team: "orders", channel: "#team", chorus_status: "connected",
    messages: [userMsg1, newerBuilderMsg],
  };
  freshCtrl.state.readConversationVersion = "v27";
  const burstUpdates = [28, 29, 30, 31, 32].map((seq) => ({
    id: `#team:${seq}`, seq, target: "#team", sender: "guide-1", sender_role: "guide",
    text: `Architect status update ${seq}`, mentions: [], sent_at_ms: Date.now() - (35 - seq) * 1000,
  }));
  const burstTeam = {
    ...updatedTeam,
    conversation_version: "v32",
    recent_messages: burstUpdates,
  };
  const burstTracker = freshCtrl.deliveryTracker(burstTeam);
  assert.equal(burstTracker?.sent.seq, 27,
    "5 unrelated updates pushing #27 out of recent_messages must not erase its pending Builder receipt");
  assert.equal(burstTracker?.agent.handle, "builder-intake");
  // When Builder then posts a plain reply #33 (reply_to: 27, no @You mention), the reply clears pending delivery tracking
  // and mergedMessages retains both #27 and #33 even though #27 scrolled out of recent_messages.
  const plainReplyTeam = {
    ...updatedTeam,
    conversation_version: "v33",
    recent_messages: [
      ...burstUpdates.slice(1),
      {
        id: "#team:33", seq: 33, target: "#team", sender: "builder-intake", sender_role: "builder",
        service_key: "intake", reply_to: 27, text: "Checked timeout — fixed in handler.",
        mentions: [], sent_at_ms: Date.now(), dismissed: false,
      },
    ],
  };
  const mergedAfterBurst = freshCtrl.mergedMessages(plainReplyTeam);
  assert.ok(mergedAfterBurst.some((m) => m.seq === 27) && mergedAfterBurst.some((m) => m.seq === 33),
    "mergedMessages keeps both #27 and Builder reply #33 across a 5-message burst");
  assert.equal(freshCtrl.deliveryTracker(plainReplyTeam), undefined,
    "Builder reply #33 clears the pending receipt for #27");

  // Same burst protection holds even when Project channel was never opened (acceptedMessages remembers the send).
  const neverOpenedCtrl = ctrlMod.createAgentsController({
    request: async (op) => op === "send_team_message" ? { ok: true, result: newerBuilderMsg } : { ok: true, result: {} },
    refresh: async () => true,
    render: () => {},
    canAct: () => true,
    isSessionActive: () => true,
  });
  neverOpenedCtrl.setChannelWords("@builder-intake check timeout", { to: "builder", serviceKey: "intake" });
  await neverOpenedCtrl.sendChannelMessage();
  assert.equal(neverOpenedCtrl.deliveryTracker(burstTeam)?.sent.seq, 27,
    "accepted send stays tracked through a 5-message burst even if Channel was never opened");
  assert.equal(neverOpenedCtrl.deliveryTracker(plainReplyTeam), undefined,
    "Builder reply #33 clears accepted send even when Project channel was never opened");

  // 8. B4(3) regression: Terminals roster includes eligible not_started Builder
  // and Agents dock header carries active crew faces off the invariant top bar.
  const adoption = bundleModule("src/workspace-adoption-controller.ts").createAdoptionController({});
  const companion = bundleModule("src/workspace-companion-controller.ts").createCompanionController({});
  const agents = ctrlMod.createAgentsController({ draftScope: "terminal-switch", render: () => {} });
  const overlayProps = {
    address: { kind: "project" },
    backgroundWork: [],
    stageAgents: [],
    working: new Set(["builder-1"]),
    disabled: false,
    buildBusy: false,
    buildToPause: undefined,
    onClosePauseBuild: () => {},
    verdictSetAside: undefined,
    onCloseVerdictSetAside: () => {},
    card: undefined,
    selected: null,
    mergedDesign: null,
    session: { project_name: "Demo", authenticated: true, workspace_dir: "/tmp/demo" },
    workspace: {
      waiting: [],
      team: {
        team: "demo-team", channel: "#demo", chorus_status: "connected", max_parallel_builders: 2,
        saved_choices: {}, dismissed_notices: [], recent_messages: [],
        roles: [
          { role: "builder", handle: "builder-1", service_key: "alpha", state: "working", attention: "none", assignment: "active", has_terminal: true, terminal_managed: true, availability: "running" },
          { role: "builder", handle: "builder-2", service_key: "beta", state: "not_started", attention: "none", assignment: "unread", has_terminal: false, terminal_managed: true, availability: "stopped" },
        ],
      },
      designing: [], merged: [], waiting_agreements: [], preparing_agreements: [], set_aside_agreements: [],
    },
    changes: [],
    buildStatus: undefined,
    serviceTitles: new Map([["alpha", "Alpha"], ["beta", "Beta"]]),
    singleServiceKey: undefined,
    adoption, agents, companion,
    onNavigate: () => {},
    onRender: () => {},
  };
  agents.state.open = true;
  agents.state.terminal = overlayProps.workspace.team.roles[0];
  const agentsMarkup = renderToStaticMarkup(React.createElement(ov.WorkspaceOverlays, overlayProps));
  assert.ok(agentsMarkup.includes(">Models</button>"), "the shared Agents panel keeps the labeled Models action");
  assert.ok(agentsMarkup.includes('aria-label="Switch terminal"'), "the terminal body offers a switcher for eligible agents");

  // The reference opens as a side detail pane beside the work, never a modal:
  // nothing covers the stage, and the term list renders inside the pane.
  companion.state.referenceOpen = true;
  const referenceMarkup = renderToStaticMarkup(React.createElement(ov.WorkspaceOverlays, overlayProps));
  assert.ok(referenceMarkup.includes('data-place="side"'), "reference opens as a side detail pane");
  assert.ok(referenceMarkup.includes('aria-label="Back to the page you were reading"'), "the pane names its return destination");
  assert.ok(referenceMarkup.includes('aria-label="Close How Highbay designs your system"'), "the pane names its Close action");
  assert.ok(referenceMarkup.includes("Backward check"), "the side pane contains the reference");
  assert.equal(referenceMarkup.includes('role="dialog"'), false, "the reference opens without a modal dialog");

  // Baseline check output docks as a side detail pane beside the Work
  // column with an Expand action, never a modal dialog.
  const { BaselineOutputPane } = bundleModule("src/features/project/adoption-panel.tsx");
  const baselineHtml = renderToStaticMarkup(React.createElement(BaselineOutputPane, {
    output: {
      title: "Baseline check output", opID: "op-1", loading: false,
      pages: [{ text: "go test ok", lines: 1 }], capturedBytes: 10, droppedBytes: 0, error: null,
    },
    disabled: false, onClose: () => {}, onLoadMore: () => {},
  }));
  assert.ok(baselineHtml.includes('data-place="side"'), baselineHtml);
  assert.ok(baselineHtml.includes('aria-label="Expand"'), baselineHtml);
  assert.ok(baselineHtml.includes('class="dp-reading-footer"'), baselineHtml);
  assert.ok(baselineHtml.includes("go test ok"), baselineHtml);
  assert.equal(baselineHtml.includes('role="dialog"'), false);
  const timeoutOutput = {
    title: "Check timed out", opID: "op-timeout", loading: false,
    pages: [{ text: "saved test progress", lines: 1 }], capturedBytes: 19, droppedBytes: 0, error: null,
    details: {
      summary: { kind: "guidance", text: "Highbay stopped the check at its time limit." },
      diagnostic: "legacy diagnostic: read_check_output(op_id: ...)",
    },
    failures: {
      page: { capture: "partial", log_status: "available", failures: [
        { package: "example.com/shop", test: "TestShop/currency", output_cursor: "test-cursor" },
        { package: "example.com/shop", test: "TestShop/tax" },
      ] },
      loading: false,
      error: null,
    },
  };
  const timeoutHtml = renderToStaticMarkup(React.createElement(BaselineOutputPane, {
    output: timeoutOutput, disabled: false,
  }));
  assert.match(timeoutHtml, /stopped the check at its time limit[\s\S]*View saved log[\s\S]*Show original diagnostic/);
  assert.match(timeoutHtml, /failed-test list is incomplete/);
  assert.match(timeoutHtml, /Read output for TestShop\/currency/);
  assert.match(timeoutHtml, /View source for TestShop\/tax/);
  assert.doesNotMatch(timeoutHtml, /Full check log/);
  assert.doesNotMatch(timeoutHtml, /read_check_output|saved test progress/);
  const timeoutLog = renderToStaticMarkup(React.createElement(BaselineOutputPane, {
    output: { ...timeoutOutput, selection: { kind: "full" } }, disabled: false,
  }));
  assert.match(timeoutLog, /saved test progress/);
  const earlierBaseline = renderToStaticMarkup(React.createElement(BaselineOutputPane, {
    output: {
      title: "Existing tests", opID: "op-old", loading: false, pages: [{ text: "Earlier output", lines: 1 }],
      source: { package: "example.com/project", test: "TestBehavior", state: "loading" },
      capturedBytes: 0, droppedBytes: 0, error: null,
    },
    baselineEvidence: { commit: "a".repeat(40), earlier: true },
    disabled: false, onClose() {}, onReturnToOutput() {},
  }));
  assert.match(earlierBaseline, /Test source[\s\S]*Earlier check · commit <code title="a{40}">aaaaaaa<\/code>/);

  // The review record content is shared by the proposal rail and the
  // Architecture overlay: the same findings render in both places.
  const { ReviewRecordContent } = bundleModule("src/features/proposal/proposal-view.tsx");
  const reviewHtml = renderToStaticMarkup(React.createElement(ReviewRecordContent, {
    snapshot: {
      skeptic_status: "reviewed",
      skeptic_findings: [
        {
          id: "f-release", title: "Release the copy first",
          skeptic_view: "If sending the notice fails, the copy stays held.",
          rechecks: [{ outcome: "passed", observation: "loans releases the copy first." }],
        },
        {
          id: "f-card", title: "Check the card first",
          skeptic_view: "An expired card could hold a copy nobody collects.",
          rechecks: [], addressed_by_decision_key: "check-card",
        },
      ],
      agreement: { state: "blocked", blockers: [] },
      defects_to_recheck: [],
    },
    onOpenLinkedQuestion: () => {},
  }));
  assert.ok(reviewHtml.includes("1 review fix"), reviewHtml);
  assert.ok(reviewHtml.includes("Release the copy first"), reviewHtml);
  assert.ok(reviewHtml.includes("<b>Now</b>"), reviewHtml);
  assert.ok(reviewHtml.includes("Settled by your answer"), reviewHtml);
  assert.ok(reviewHtml.includes("Open the linked question"), reviewHtml);

  // B2 regression: inline Validate Try it live sends service_key ONLY inside live_target context.
  const stageMod = bundleModule("src/workspace-stage-body.tsx");
  const sentTrialCalls = [];
  const trialCommit = "a".repeat(40);
  const verdictEl = stageMod.WorkspaceStageBody({
    projectName: "Demo",
    address: { kind: "verdict", id: "chg-1", runID: "run-1", tab: "try" },
    stage: "Validate",
    workspace: {
      version: "1",
      team: {
        team: "demo-team", channel: "#demo", chorus_status: "connected", max_parallel_builders: 2,
        saved_choices: {}, dismissed_notices: [], recent_messages: [],
        roles: [
          { role: "builder", handle: "builder-1", service_key: "alpha", state: "waiting", attention: "none", assignment: "nothing_owed", has_terminal: true, terminal_managed: true, availability: "running" },
          { role: "builder", handle: "builder-2", service_key: "beta", state: "waiting", attention: "none", assignment: "nothing_owed", has_terminal: true, terminal_managed: true, availability: "running" },
        ],
      },
      designing: [], merged: [], unreadable: [], waiting: [], ready_proposals: [],
      ready_agreements: [], waiting_agreements: [], preparing_agreements: [], set_aside_agreements: [],
      agreement_summaries: [], checkable_merges: [],
    },
    disconnected: false,
    disabled: false,
    buildBusy: false,
    showBuild: false,
    heading: undefined,
    buildTitle: "",
    buildAddress: { kind: "build" },
    buildVerdict: undefined,
    building: false,
    missingAgreementTitle: false,
    agreementRow: () => ({ id: "1", title: "Demo", address: { kind: "project" } }),
    included: [],
    waitingAgreements: [],
    preparingAgreements: [],
    setAsideAgreements: [],
    buildDetails: null,
    buildDesign: null,
    testFindings: null,
    testFindingsError: undefined,
    buildError: undefined,
    buildOutcome: undefined,
    buildRecovery: undefined,
    agreementPhase: undefined,
    mergedDesign: null,
    verdict: {
      runKey: JSON.stringify(["chg-1", "run-1", "run-1"]),
      result: {
        run_id: "run-1",
        change_id: "chg-1",
        request_revision: "rev-1",
        target_id: "tgt-1",
        agreements: [{ change_id: "chg-1", request_revision: "rev-1", summary: "Add checkout" }],
        accepted_at: "2026-12-09T19:00:00Z",
        candidate_commit: trialCommit,
        suite_commit: "b".repeat(40),
        inputs_current: true,
        test_source: { source: "evaluator" },
        state: {
          type: "completed",
          value: {
            suite_id: "suite",
            environment: "sim",
            report: { report_digest: "c".repeat(64), passed: true, counts: { required: 1, passed: 1, failed: 0, not_run: 0, harness_error: 0 }, scenarios: [] },
          },
        },
        review: {
          approval: { state: "available" },
          binary_digests: {},
          story_context: { state: "not_recorded" },
        },
      },
      history: { unreadable_runs: [], unreadable_holds_approval: false, runs: [] },
    },
    verdictError: null,
    verdictActionError: undefined,
    verdictPending: false,
    onSelectVerdictSetAside: () => {},
    onMergeVerdict: () => {},
    onCheckTargetAgain: () => {},
    selected: null,
    subjectError: null,
    proposalError: null,
    proposalPending: false,
    questionDraft: { choice: "", words: "" },
    unsentAnswer: "",
    onDraftAnswer: () => {},
    historyButton: undefined,
    exportAgreed: async () => ({ ok: false, kind: "network", message: "" }),
    request: async () => ({ ok: false, kind: "network", message: "" }),
    documentDrafts: { read: () => "", status: () => ({ accepted: false, sending: false, error: null, retry: () => {} }) },
    buildLaunchDraft: null,
    onChangeBuildLaunchChoice: () => {},
    onChangeBuildLaunchPermissions: () => {},
    onAgreeProposal: () => {},
    onUpdateProposal: () => {},
    waking: false,
    wakeMessage: null,
    startingSavedBrief: false,
    startSavedBriefMessage: null,
    savedServiceChoices: {},
    savedStrategyChoices: {},
    onChangeSavedService: () => {},
    onChangeSavedStrategy: () => {},
    onStartSavedBrief: () => {},
    onSendBrief: () => {},
    composer: null,
    adoption: {},
    serviceTitles: new Map(),
    singleServiceKey: undefined,
    agents: { state: { open: false, tab: "channel" }, openChannel: () => {} },
    companion: {
      state: {
        trialCommit,
        trialLive: { live_target: { state: "running", candidate_commit: trialCommit, url: "http://127.0.0.1:8101", started_at: "2026-12-09T19:00:00Z", prompts: [], services: [] } },
        trialModel: undefined,
        trialReadError: undefined,
        trialActionError: undefined,
        trialNotice: undefined,
        trialPending: false,
        designNote: null,
        sentProposalRequest: null,
        sendingDesignNote: false,
        editablePath: null,
        designUpdatePending: false,
        savingLayout: false,
        layoutError: null,
      },
      trialDraftFor: () => ({ serviceKey: "", words: "", modelDraft: null }),
      setTrialDraft: () => {},
      updateLiveTrial: async (commit, op, payload) => { sentTrialCalls.push({ commit, op, payload }); return true; },
    },
    onNavigate: () => {},
    onRefresh: () => {},
    onRender: () => {},
    onUpdateBuild: () => {},
  });
  assert.ok(verdictEl.props.liveTrial && typeof verdictEl.props.liveTrial.onAsk === "function",
    "Validate Try it live passes inline liveTrial controller");
  await verdictEl.props.liveTrial.onAsk("Please inspect beta timeout", "beta");
  assert.equal(sentTrialCalls.length, 1);
  assert.equal(sentTrialCalls[0].commit, trialCommit);
  assert.equal(sentTrialCalls[0].op, "send_team_message");
  assert.equal("service_key" in sentTrialCalls[0].payload, false,
    "B2: inline LiveTrialPanel must not duplicate top-level service_key alongside live_target context");
  assert.equal(sentTrialCalls[0].payload.context.value.service_key, "beta",
    "B2: live_target context carries the selected second Builder service");

  await t.test("Activity reads the channel transcript and keeps the exact parent and words of an unsent reply", async () => {
    const storage = new Map();
    const { createAgentsController } = bundleChannelModule("src/workspace-agents-controller.ts", storage);
    const role = { role: "builder", handle: "builder-billing", service_key: "billing" };
    const channel = "#project";
    const post = (seq, sender = role.handle) => ({
      id: `${channel}:${seq}`, seq, target: channel, sender, text: `Message ${seq}`,
      sender_role: "builder", mentions: [], sent_at_ms: seq * 1000,
    });
    const parent = post(1);
    const latest = post(8);
    const recent = Array.from({ length: 5 }, (_, index) => post(index + 3, "builder-orders"));
    const team = { team: "project", channel, roles: [role], chorus_status: "connected",
      recent_messages: recent, conversation_version: "7" };
    const sends = [];
    let transcript = [parent, ...recent];
    let reads = 0;
    const controller = createAgentsController({
      draftScope: "original",
      request: async (op, payload) => {
        if (op === "get_team_conversation") {
          reads++;
          return { ok: true, result: { team: team.team, channel, chorus_status: "connected", messages: transcript } };
        }
        assert.equal(op, "send_team_message");
        sends.push(payload);
        return sends.length === 1 ? { ok: false, message: "Project channel disconnected" }
          : { ok: true, result: post(9, "you") };
      },
      refresh: async () => true,
      render: () => {},
      canAct: () => true,
      isSessionActive: () => true,
    });
    const signal = new AbortController().signal;
    controller.openActivity();
    await controller.refreshConversationIfNeeded(team, [], signal);
    assert.equal(reads, 1, "Activity loads the transcript even before the Project channel tab is opened");
    assert.equal(controller.mergedMessages(team).find(({ sender }) => sender === role.handle).id, parent.id);
    controller.setChannelWords("Unsent channel note");
    const earlierReply = "highbay.original.agent-message." + JSON.stringify([team.team, role.handle]);
    storage.set(earlierReply, JSON.stringify(["Does this apply to refunds?", parent.seq, parent.sent_at_ms]));
    controller.openAgentMessage(team, role);
    controller.resetSession();
    assert.equal(controller.state.agentMessageDrafts.get(role.handle).words, "Does this apply to refunds?");
    assert.equal(sends.length, 0);

    transcript = [...recent, latest];
    const updated = { ...team, recent_messages: [...recent.slice(1), latest], conversation_version: "8" };
    controller.selectTab("channel");
    await controller.refreshConversationIfNeeded(updated, [], signal);
    controller.selectTab("activity");
    assert.equal(controller.mergedMessages(updated).at(-1).id, latest.id);
    assert.ok(!controller.mergedMessages(updated).some(({ id }) => id === parent.id),
      "a busy channel can move the reply parent beyond the window Activity reads");
    assert.equal(controller.state.agentComposerKey, role.handle);
    assert.equal(controller.state.channelDraft.words, "Unsent channel note");

    await controller.sendAgentMessage(role);
    const failed = controller.state.agentMessageDrafts.get(role.handle);
    assert.equal(failed.error, "Project channel disconnected");
    assert.equal(failed.words, "Does this apply to refunds?");
    controller.openAgentMessage(updated, role);
    await controller.sendAgentMessage(role);
    assert.deepEqual(JSON.parse(JSON.stringify(sends)), Array.from({ length: 2 }, () => ({
      to: "builder", service_key: "billing", text: "Does this apply to refunds?", reply_to: parent.seq,
    })));
    assert.equal(controller.state.agentMessageDrafts.has(role.handle), false);
    assert.equal(controller.state.channelDraft.words, "Unsent channel note");
  });
});

test("Project channel shortcuts preserve the draft until the person chooses where it goes", async (t) => {
  const parent = {
    id: "#demo:1", target: "#demo", seq: 1, sender: "architect", sender_role: "guide",
    text: "What should change?", mentions: [], sent_at_ms: 1000,
  };
  const direct = {
    id: "@you:2", target: "@you", seq: 2, sender: "skeptic", sender_role: "skeptic",
    text: "Can you confirm the limit?", mentions: [], sent_at_ms: 2000,
  };
  const posted = { ...parent, id: "#demo:3", seq: 3, sender: "you", sender_role: "you", reply_to: 1 };
  function fixture(request = () => assert.fail("A composer shortcut must never send a message")) {
    const storage = new Map();
    const { createAgentsController } = bundleChannelModule("src/workspace-agents-controller.ts", storage);
    const host = {
      draftScope: "demo", request, refresh: async () => true, render: () => {},
      canAct: () => true, isSessionActive: () => true,
    };
    return { open: () => createAgentsController(host), storage };
  }

  await t.test("help prepares a fresh Architect draft and requests composer focus", () => {
    const { open } = fixture();
    const controller = open();
    const focusBefore = controller.state.focusComposerSeq;
    controller.askArchitect("Highbay couldn’t read this saved request. Can you check it?");
    assert.equal(controller.state.channelDraft.recipient.to, "guide");
    assert.equal(controller.state.channelDraft.words, "Highbay couldn’t read this saved request. Can you check it?");
    assert.equal(controller.state.focusComposerSeq, focusBefore + 1);
  });

  await t.test("help and quick message preserve the words, routing, and attachment", () => {
    const { open, storage } = fixture();
    const controller = open();
    controller.replyToMessage(parent, []);
    controller.setChannelWords("Keep this answer with its question.");
    const file = new File(["amount"], "limits.txt");
    controller.setChannelFiles([file]);
    const saved = [...storage];

    controller.askArchitect("Explain a different request.");
    assert.equal(controller.state.channelDraft.recipient.to, "team");
    assert.equal(controller.state.channelDraft.replyTo, 1);
    assert.equal(controller.state.channelDraft.words, "Keep this answer with its question.");
    controller.openQuickMessage({ to: "skeptic" });
    assert.equal(controller.state.channelDraft.recipient.to, "team");
    assert.equal(controller.state.channelFiles[0], file);
    assert.deepEqual([...storage], saved);
  });

  await t.test("a file-only quick message opens where the attachment is visible", () => {
    const { open } = fixture();
    const controller = open();
    controller.setChannelRecipient({ to: "guide" });
    controller.setChannelFiles([new File(["amount"], "limits.txt")]);
    controller.openQuickMessage({ to: "guide" });
    assert.equal(controller.state.quickMessageOpen, false);
    assert.equal(controller.state.open, true);
    assert.equal(controller.state.tab, "channel");
  });

  await t.test("a different reply only takes over the draft after confirmation", () => {
    const { open } = fixture();
    const controller = open();
    controller.replyToMessage(parent, []);
    controller.setChannelWords("Keep this answer.");
    const file = new File(["amount"], "limits.txt");
    controller.setChannelFiles([file]);

    controller.replyToMessage(direct, []);
    assert.equal(controller.state.channelDraft.replyTo, 1);
    assert.equal(controller.state.channelDraft.recipient.to, "team");
    controller.moveChannelDraftToReply();
    assert.equal(controller.state.channelDraft.words, "Keep this answer.");
    assert.equal(controller.state.channelDraft.replyTo, undefined);
    assert.equal(controller.state.channelDraft.recipient.to, "skeptic");
    assert.equal(controller.state.channelFiles[0], file);

    controller.replyToMessage(parent, []);
    assert.equal(controller.state.channelDraft.recipient.to, "skeptic");
    controller.dismissChannelReplyChoice();
    assert.equal(controller.state.channelReplyChoice, null);
    assert.equal(controller.state.channelDraft.recipient.to, "skeptic");
  });

  for (const accepted of [true, false]) {
    await t.test(accepted ? "a confirmed send opens the next reply empty" : "a failed send keeps the original reply", async () => {
      const response = Promise.withResolvers();
      const requestStarted = Promise.withResolvers();
      const sent = [];
      const { open, storage } = fixture((op, payload) => {
        assert.equal(op, "send_team_message");
        sent.push(payload);
        requestStarted.resolve();
        return response.promise;
      });
      const controller = open();
      controller.replyToMessage(parent, []);
      controller.setChannelWords("Keep this answer.");
      const sending = controller.sendChannelMessage();
      await requestStarted.promise;
      controller.replyToMessage(direct, []);
      const whileSending = controller.state.channelDraft;
      const sibling = open();
      sibling.setChannelWords("Keep the other tab's edit.");
      const saved = [...storage];
      response.resolve(accepted ? { ok: true, result: posted } : { ok: false, message: "Could not post the reply." });
      await sending;

      assert.equal(whileSending.replyTo, 1);
      assert.equal(whileSending.recipient.to, "team");
      assert.equal(sent.length, 1);
      assert.equal(sent[0].reply_to, 1);
      assert.equal(sent[0].to, "team");
      assert.equal(sent[0].text, "Keep this answer.");
      assert.equal(controller.state.channelDraft.words, accepted ? "" : "Keep this answer.");
      assert.equal(controller.state.channelDraft.replyTo, accepted ? undefined : 1);
      assert.equal(controller.state.channelDraft.recipient.to, accepted ? "skeptic" : "team");
      assert.equal(controller.state.channelError, accepted ? null : "Could not post the reply.");
      assert.deepEqual([...storage], saved, "send settlement preserves the other tab's saved draft");
    });
  }

  await t.test("a shortcut in one tab cannot write over another tab's saved draft", () => {
    const { open, storage } = fixture();
    const otherTab = open();
    const controller = open();
    otherTab.replyToMessage(parent, []);
    otherTab.setChannelWords("The other tab owns these words.");
    const saved = [...storage];
    controller.openQuickMessage({ to: "skeptic" });
    assert.deepEqual([...storage], saved);
    assert.equal(controller.state.channelDraft.words, "");
    assert.equal(open().state.channelDraft.replyTo, 1);
    assert.equal(open().state.channelDraft.words, "The other tab owns these words.");
  });
});

test("a posted person reply clears the send draft when saving the answer fails", async () => {
  const storage = new Map();
  const { createAgentsController } = bundleChannelModule("src/workspace-agents-controller.ts", storage);
  const role = { role: "builder", handle: "builder-1" };
  const channel = "#demo";
  const parent = {
    id: "#demo:1", target: channel, seq: 1, sender: "builder-1", sender_role: "builder",
    text: "Which amount is allowed?", mentions: [], sent_at_ms: 1000,
  };
  const posted = {
    id: "#demo:2", target: channel, seq: 2, sender: "you", sender_role: "you", recipient: { type: "one", value: "builder-1" },
    text: "Use $50 maximum.", reply_to: 1, mentions: [], sent_at_ms: 2000,
  };
  const team = { team: "demo", channel, roles: [role], recent_messages: [parent] };
  const body = {
    name: "answer_not_recorded",
    message: "Your message was posted to Project channel. Highbay could not save it as the answer.",
    posted_message: posted,
  };
  const generated = generatedConsumer(JSON.parse(fs.readFileSync(openApiPath, "utf8")));
  assert.equal(generated.ROUTES.send_team_message.decodeFailure(500, body), true);
  assert.equal(generated.ROUTES.send_team_message.decodeFailure(500, { ...body, posted_message: undefined }), false);

  const sends = [];
  const host = {
    draftScope: "original",
    request: async (op, payload) => {
      assert.equal(op, "send_team_message");
      sends.push(payload);
      return { ok: false, kind: "server", status: 500, body, message: body.message };
    },
    refresh: async () => true, render: () => {}, canAct: () => true, isSessionActive: () => true,
  };
  const controller = createAgentsController(host);
  controller.replyToMessage(parent, [role]);
  controller.setChannelWords(posted.text);
  await controller.sendChannelMessage();
  assert.equal(controller.state.channelDraft.words, "");
  assert.equal(controller.state.channelDraft.replyTo, undefined);
  assert.equal(controller.state.channelError, body.message);
  assert.equal(controller.mergedMessages(team).at(-1).id, posted.id);
  await controller.sendChannelMessage();
  assert.equal(sends.length, 1, "the channel composer has no draft to resend");

  controller.setChannelWords("My unsent channel note");
  const earlierReply = "highbay.original.agent-message." + JSON.stringify([team.team, role.handle]);
  storage.set(earlierReply, JSON.stringify([posted.text, parent.seq, parent.sent_at_ms]));
  controller.openAgentMessage(team, role);
  const pending = controller.sendAgentMessage(role);
  const sibling = createAgentsController(host);
  sibling.openAgentMessage(team, role);
  sibling.setAgentMessageWords(role.handle, "Keep this follow-up.");
  await pending;
  const reopened = createAgentsController(host);
  reopened.openAgentMessage(team, role);
  assert.equal(reopened.state.agentMessageDrafts.get(role.handle).words, "Keep this follow-up.");
  assert.equal(controller.state.agentMessageDrafts.has(role.handle), false);
  assert.equal(controller.state.channelDraft.words, "My unsent channel note");
  assert.equal(controller.state.channelError, body.message);
  assert.equal(controller.state.tab, "channel");
  assert.equal(controller.state.focusMessageID, posted.id);
  await controller.sendAgentMessage(role);
  assert.equal(sends.length, 2, "the Activity composer has no draft to resend");
});

test("Build Activity reads and replies to the exact Architect question across two requests", async () => {
  const require = createRequire(path.join(dirname, "package.json"));
  const React = require("react");
  const { renderToStaticMarkup } = require("react-dom/server");
  const storage = new Map();
  const { WorkspaceActivity } = bundleChannelModule("src/workspace-activity.tsx", storage);
  const { createAgentsController } = bundleChannelModule("src/workspace-agents-controller.ts", storage);
  const architect = { handle: "guide-1", role: "guide", has_terminal: true, availability: "running" };
  const builder = { handle: "builder-1", role: "builder", service_key: "billing", has_terminal: true };
  const team = { team: "demo", channel: "#demo", chorus_status: "connected", roles: [architect, builder], recent_messages: [] };
  const orders = { type: "change", value: "orders" };
  const returns = { type: "change", value: "returns" };
  const question = (forChange, id, seq, context) => ({
    question_id: id, handle: architect.handle, role: architect.role,
    subject: { subject: { type: "change_id", value: forChange.value } },
    question: "Which window should apply?", context,
    message: { channel: team.channel, seq, sent_at_ms: seq * 1000 },
    asked_at: "2026-12-21T00:00:00Z",
  });
  const ordersQuestion = question(orders, "q-orders", 1, "**Orders context.**\n\nA second paragraph.");
  const returnsQuestion = question(returns, "q-returns", 8, "Returns context.");
  const secondOrdersQuestion = question(orders, "q-orders-two", 9, "Second orders question background.");
  team.recent_messages = [ordersQuestion, returnsQuestion].map((item) => ({
    id: `#demo:${item.message.seq}`, target: team.channel, seq: item.message.seq, sent_at_ms: item.message.sent_at_ms,
    text: item.context, sender: architect.handle, sender_role: architect.role, mentions: [], recipient: { type: "none", value: {} },
  }));
  const observed = [
    { subject: orders, work: [agentActivityFixture(architect.handle, "working", [], "Checking order eligibility")] },
    { subject: { type: "project", value: {} }, work: [agentActivityFixture(builder.handle, "permission")] },
  ];
  const workspace = {
    activity: observed, team, waiting: [
      ...[ordersQuestion, returnsQuestion, secondOrdersQuestion].map((value) => ({ request: { type: "person_question", value } })),
      { request: { type: "agent", value: { role: "builder", handle: builder.handle, kind: "permission", summary: "Permission requested" } } },
    ],
    open_build: { change_id: "returns", target_progress: { target: { id: "build-1", agreements: [
      { change_id: "orders", request_revision: "orders-r1" }, { change_id: "returns", request_revision: "returns-r2" },
    ] } } },
  };
  const sent = [];
  const host = {
    draftScope: "combined-build", render: () => {}, refresh: async () => true, canAct: () => true, isSessionActive: () => true,
    request: async (op, payload) => {
      assert.equal(op, "send_team_message");
      sent.push(JSON.parse(JSON.stringify(payload)));
      return sent.length === 1 ? { ok: false, message: "Try again" } : { ok: true, result: {
        id: "#demo:10", seq: 10, sent_at_ms: 10000, target: team.channel, sender: "you", sender_role: "you", text: payload.text, reply_to: payload.reply_to,
      } };
    },
  };
  const render = (agents) => renderToStaticMarkup(React.createElement(WorkspaceActivity, {
    workspace, agents, observed, stageAgents: [builder], working: new Set(), address: { kind: "build" }, disabled: false, disconnected: false,
    changes: [{ change_id: "orders", summary: "Orders" }, { change_id: "returns", summary: "Returns" }],
    serviceTitles: new Map(),
  }));
  const agents = createAgentsController(host);
  agents.setChannelWords("Unsent team message");
  agents.openActivity();
  const all = render(agents);
  const orderCard = all.match(/<section[^>]*data-activity-subject="change:orders"[^>]*>[\s\S]*?<\/section>/)?.[0] ?? "";
  const returnCard = all.match(/<section[^>]*data-activity-subject="change:returns"[^>]*>[\s\S]*?<\/section>/)?.[0] ?? "";
  const terminalCard = all.match(/<section[^>]*data-activity-role="builder-1"[^>]*>[\s\S]*?<\/section>/)?.[0] ?? "";
  assert.match(orderCard, /Orders.*Open 2 questions/);
  assert.match(returnCard, /Returns.*Open question/);
  assert.match(orderCard, /data-variant="secondary"[^>]*>Open 2 questions<\/button>/);
  assert.match(returnCard, /data-variant="secondary"[^>]*>Open question<\/button>/);
  assert.equal([...all.matchAll(/data-primary-action="true"/g)].length, 1,
    "only the blocking terminal action is primary in All activity");
  assert.doesNotMatch(all, /Returns context\.|Orders context\./, "the role's latest channel text cannot appear against a request");
  assert.match(all.replace(/<\/?span[^>]*>/g, ""), /3 questions · 1 in terminal/,
    "Activity counts both kinds of request from Needs you");
  workspace.waiting.push({ request: { type: "agent", value: {
    role: architect.role, handle: architect.handle, kind: "first_turn_without_tools",
    summary: "Finished the first turn without using Highbay's tools",
  } } });
  const mixedAttention = render(agents).replace(/<\/?span[^>]*>/g, "");
  assert.match(mixedAttention, /1 agent blocked · 3 questions · 1 in terminal/,
    "the same Architect can be blocked and have multiple open questions without reclassifying terminal input");
  workspace.waiting.push({ request: { type: "agent", value: {
    role: builder.role, handle: builder.handle, kind: "error", summary: "The Builder stopped",
  } } });
  const twoBlocked = render(agents).match(/<p class="ui-dock-status"[^>]*>([\s\S]*?)<\/p>/)?.[1] ?? "";
  assert.match(twoBlocked.replace(/<\/?span[^>]*>/g, ""), /^2 agents blocked · 3 questions/,
    "screen readers hear which kind of member is blocked");
  assert.match(twoBlocked.replace(/<span class="highbay-visually-hidden">[^<]*<\/span>/g, "").replace(/<\/?span[^>]*>/g, ""),
    /^2 blocked · 3 questions/, "the status beside the tabs shows the short count");
  workspace.waiting.pop();
  workspace.waiting.pop();
  assert.match(orderCard, /data-variant="ghost"[^>]*>Open terminal<\/button>/);
  assert.match(terminalCard, /data-primary-action="true"[^>]*>Open terminal<\/button>/);
  agents.replyToPersonQuestion(team, ordersQuestion);
  const ordersView = render(agents);
  assert.match(ordersView, /activity-panel-selected/);
  assert.match(ordersView, /<strong>Orders context\.<\/strong>/);
  assert.match(ordersView, /A second paragraph\./);
  assertAppearsBefore(ordersView, "Which window should apply?", "Write a reply", "the exact prompt is beside its composer");
  assertAppearsBefore(ordersView, "Write a reply", "A second paragraph.", "reading long background is optional before writing");
  assert.match(ordersView, /Open in Project channel/, "the original post remains reachable while composing");
  assert.match(ordersView.match(/activity-panel-selected[\s\S]*/)?.[0] ?? "", /data-variant="ghost"[^>]*>Open terminal/);
  assert.match(ordersView, /Checking order eligibility/);
  assert.doesNotMatch(ordersView, /Returns context\./);
  agents.setAgentMessageWords(agents.state.agentComposerKey, "Use one day for orders.");
  await agents.sendPersonReply(ordersQuestion);
  assert.match(render(agents), /Try again/);

  const reopened = createAgentsController(host);
  reopened.replyToPersonQuestion(team, returnsQuestion);
  assert.match(render(reopened), /Returns context\./);
  assert.doesNotMatch(render(reopened), /Orders context\./);
  assert.equal(reopened.state.agentMessageDrafts.get(reopened.state.agentComposerKey).words, "");
  reopened.replyToPersonQuestion(team, ordersQuestion);
  assert.equal(reopened.state.agentMessageDrafts.get(reopened.state.agentComposerKey).words, "Use one day for orders.");
  await reopened.sendPersonReply(ordersQuestion);
  assert.deepEqual(sent, [1, 1].map((reply_to) => ({ to: "team", reply_to, text: "Use one day for orders." })));
  assert.match(render(reopened), /Reply sent.*View reply in Project channel/);
  assert.match(render(reopened), /Second orders question background/);
  assert.doesNotMatch(render(reopened), /A second paragraph\.|Returns context\./);
  assert.equal(reopened.state.channelDraft.words, "Unsent team message");

  const draft = "  Confirm packing before pickup.\n\nKeep both copies.  ";
  agents.replyToPersonQuestion(team, ordersQuestion);
  agents.setAgentMessageWords(agents.state.agentComposerKey, draft);
  assert.doesNotMatch(render(agents), /data-activity-unsent/, "an open question's draft stays with that question");
  workspace.waiting = [];
  assert.match(render(agents), /data-activity-unsent.*Unsent reply.*Open original in Project channel/s);
  const storageKey = "highbay.combined-build.agent-message." + JSON.stringify([team.team, agents.state.agentComposerKey]);

  agents.openAgentActivity({ role: architect, subject: returns });
  assert.doesNotMatch(render(agents), /data-activity-unsent/, "another request from the same agent does not get the closed reply");
  agents.openAgentActivity({ role: builder, subject: { type: "project", value: {} } });
  assert.doesNotMatch(render(agents), /data-activity-unsent/, "another agent's card does not get the closed reply");
  agents.openAgentMessage(team, builder);
  agents.setAgentMessageWords(builder.handle, "Unsent Builder message.");
  workspace.waiting = [{ request: { type: "person_question", value: returnsQuestion } }];
  agents.replyToPersonQuestion(team, returnsQuestion);
  assert.doesNotMatch(render(agents), /Unsent Builder message/);
  agents.setAgentMessageWords(agents.state.agentComposerKey, "Unsent returns reply.");
  agents.openAgentActivity({ role: architect, subject: orders });
  assert.doesNotMatch(render(agents), /Unsent returns reply|data-activity-unsent/);
  agents.openAgentActivity({ role: builder, subject: { type: "project", value: {} } });
  assert.doesNotMatch(render(agents), /Unsent returns reply|Unsent Builder message/);
  agents.openAgentMessage(team, builder);
  assert.equal(agents.state.agentMessageDrafts.get(builder.handle).words, "Unsent Builder message.");
  agents.replyToPersonQuestion(team, returnsQuestion);
  assert.equal(agents.state.agentMessageDrafts.get(agents.state.agentComposerKey).words, "Unsent returns reply.");
  agents.closeAgentMessage();
  workspace.waiting = [];

  storage.set(storageKey.replace("combined-build", "another-project"), storage.get(storageKey));
  storage.set(storageKey.replace('"demo"', '"another-team"'), storage.get(storageKey));
  team.roles = [];
  const reload = createAgentsController(host);
  reload.restorePersonReplies(team);
  assert.equal(reload.state.selectedAgentActivity, undefined);
  assert.ok(reload.hasUnsavedDraft());
  assert.deepEqual([...reload.agentDraftWords()], [draft], "only this workspace and team's legacy draft is restored");
  const collapsed = render(reload).match(/<section[^>]*data-tone="idle"[\s\S]*?<\/section>/)?.[0] ?? "";
  assert.match(collapsed, /id="highbay-activity-toggle"[^>]*>.*Unsent reply/s);
  assert.doesNotMatch(collapsed, /activity-panel-dot/, "an unsent reply alone does not signal agent work");
  reload.openActivity();
  assert.match(render(reload), /Confirm packing before pickup\.\n\nKeep both copies\./);
  assert.match(render(reload), /Copy draft.*Discard draft.*Orders context.*Open original in Project channel/s);
  team.recent_messages[0] = { ...team.recent_messages[0], sent_at_ms: ordersQuestion.message.sent_at_ms + 1 };
  assert.match(render(reload), /Original post is unavailable\./);
  assert.doesNotMatch(render(reload), /Open original in Project channel/, "reused channel sequence must not link to a different post");
  reload.discardAgentMessage("person-question:q-orders");
  assert.equal(storage.has(storageKey), false);
  assert.equal(reload.state.channelDraft.words, "Unsent team message");
  assert.doesNotMatch(render(reload), /data-activity-unsent/);
  assert.equal(sent.length, 2, "reopening or discarding an unsent reply never posts to Chorus");
});

test("Activity focuses a reply receipt when it renders without taking focus from other work", async (t) => {
  const require = createRequire(path.join(dirname, "package.json"));
  const React = require("react");
  const { createRoot } = require("react-dom/client");
  const { JSDOM } = require("jsdom");
  const dom = new JSDOM("<button>Other work</button><div id='root'></div>", { url: "http://localhost/" });
  const { window } = dom;
  const { document } = window;
  const frames = new Map();
  let nextFrame = 0;
  window.requestAnimationFrame = (callback) => { frames.set(++nextFrame, callback); return nextFrame; };
  window.cancelAnimationFrame = (id) => { frames.delete(id); };
  window.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  const runtime = {
    window, document, HTMLElement: window.HTMLElement, Element: window.Element, Node: window.Node,
    MutationObserver: window.MutationObserver, getComputedStyle: window.getComputedStyle,
    requestAnimationFrame: window.requestAnimationFrame, cancelAnimationFrame: window.cancelAnimationFrame,
    IS_REACT_ACT_ENVIRONMENT: true,
  };
  const previous = Object.fromEntries(Object.keys(runtime).map((key) => [key, globalThis[key]]));
  Object.assign(globalThis, runtime);
  try {
    const { WorkspaceActivity } = bundleChannelModule("src/workspace-activity.tsx", new Map(), runtime);
    const { createAgentsController } = bundleChannelModule("src/workspace-agents-controller.ts", new Map(), runtime);
    const architect = { handle: "guide-1", role: "guide", has_terminal: false, availability: "stopped" };
    const team = { team: "demo", channel: "#demo", chorus_status: "connected", roles: [architect], recent_messages: [] };
    const question = {
      question_id: "q-one", handle: architect.handle, role: architect.role,
      subject: { subject: { type: "project", value: {} } }, question: "Which window should apply?", context: "Review timing.",
      message: { channel: team.channel, seq: 1, sent_at_ms: 1000 }, asked_at: "2026-12-21T00:00:00Z",
    };
    const posted = { id: "#demo:2", target: team.channel, seq: 2, sent_at_ms: 2000,
      sender: "you", sender_role: "you", reply_to: 1, text: "Use one day." };
    const recordingError = "Your message was posted to Project channel. Highbay could not save it as the answer.";
    const container = document.getElementById("root");
    const other = document.querySelector("body > button");
    const cases = [
      { name: "response before the workspace refresh", focusReceipt: true },
      { name: "workspace refresh removes the question before the response", refreshed: true, focusReceipt: true },
      { name: "the person moves to another control", moveFocus: true },
      { name: "the other control loses focus before the response", moveFocus: true, blur: true },
      { name: "the person leaves and returns to Activity before the response", switchTab: true },
      { name: "the post succeeds but the answer is not recorded", recordError: true },
    ];
    for (const scenario of cases) await t.test(scenario.name, async () => {
      window.localStorage.clear();
      const root = createRoot(container);
      const sent = [];
      let finish;
      let waiting = [{ request: { type: "person_question", value: question } }];
      const agents = createAgentsController({
        draftScope: "activity-receipt", canAct: () => true, isSessionActive: () => true,
        // Explicit commits let the test expose a frame that runs before React inserts the receipt.
        render: () => {}, refresh: async () => true,
        request(op, payload) {
          assert.equal(op, "send_team_message");
          sent.push(JSON.parse(JSON.stringify(payload)));
          return new Promise((resolve) => { finish = resolve; });
        },
      });
      const commit = () => React.act(() => root.render(React.createElement(WorkspaceActivity, {
        address: { kind: "project" }, workspace: { activity: [], team, waiting }, observed: [], stageAgents: [],
        displayedChangeID: null, working: new Set(), changes: [], serviceTitles: new Map(),
        agents, disabled: false, disconnected: false, onNavigate: () => {},
        channel: React.createElement("p", null, agents.state.channelError),
      })));
      try {
        agents.replyToPersonQuestion(team, question);
        agents.setAgentMessageWords(agents.state.agentComposerKey, posted.text);
        await commit();
        const field = container.querySelector("[data-current-question] textarea");
        // React may load before jsdom, which selects its legacy focus-event polyfill.
        field.attachEvent = () => {};
        field.detachEvent = () => {};
        field.focus();
        assert.ok(document.activeElement === field, "the reply editor owns focus before submit");
        await React.act(() => field.dispatchEvent(new window.KeyboardEvent("keydown", {
          key: "Enter", ctrlKey: true, bubbles: true, cancelable: true,
        })));
        assert.deepEqual(sent, [{ to: "team", text: posted.text, reply_to: 1 }], "one action replies to the exact post");
        if (scenario.refreshed) {
          waiting = [];
          await commit();
          assert.ok(!field.isConnected, "the concurrent refresh removed the editor while send was pending");
        }
        if (scenario.moveFocus) other.focus();
        if (scenario.blur) other.blur();
        if (scenario.switchTab) {
          agents.selectTab("channel");
          await commit();
          field.blur();
          agents.selectTab("activity");
          await commit();
        }
        await React.act(async () => {
          finish(scenario.recordError ? { ok: false, body: { name: "answer_not_recorded", posted_message: posted }, message: recordingError }
            : { ok: true, result: posted });
        });
        assert.equal(agents.state.agentComposerKey, null, "the accepted reply clears its own composer");
        // The callback can run while the old DOM is still present, before the receipt is committed.
        await React.act(() => {
          for (const [id, frame] of [...frames]) {
            frames.delete(id);
            frame(0);
          }
        });
        await commit();
        const receipt = container.querySelector("[data-activity-reply-sent]");
        if (scenario.recordError) {
          assert.equal(agents.state.tab, "channel");
          assert.equal(agents.state.focusMessageID, posted.id);
          assert.ok(receipt === null, "an unrecorded answer does not show a success receipt");
          assert.ok(container.textContent.includes(recordingError), "the accepted post retains its answer-recording error");
        } else {
          assert.ok(receipt?.textContent.startsWith("Reply sent"), "the exact reply has a receipt");
          assert.ok(container.querySelector("[data-current-question] textarea") === null, "the accepted reply closes the editor");
          const expectedFocus = scenario.focusReceipt ? receipt : scenario.blur || scenario.switchTab ? document.body : other;
          assert.ok(document.activeElement === expectedFocus, scenario.focusReceipt
            ? "focus follows the reply to the committed receipt" : "the receipt does not take focus after leaving the editor");
        }
      } finally {
        await React.act(() => root.unmount());
        frames.clear();
      }
    });
  } finally {
    Object.assign(globalThis, previous);
    dom.window.close();
  }
});

test("inspection questions preserve existing drafts and send the selected source separately", async () => {
  const passage = "Budget `@all` requests & record the outcome.\n\n".repeat(14);
  const question = "How does this work after a retry?\n".repeat(100).slice(0, 3000);
  const file = "docs/design/refunds.md";
  const legacyKey = "highbay.original.design-note:/views?change=refunds&revision=design-1&view=document&file=docs%2Fdesign%2Frefunds.md:" + passage.trim();
  const storage = new Map([[legacyKey, question]]);
  const { createCompanionController } = bundleChannelModule("src/workspace-companion-controller.ts", storage);
  const sent = [];
  let refuse = true;
  const controller = createCompanionController({
    draftScope: "original", request: async (op, payload) => {
      assert.equal(op, "send_team_message");
      sent.push(payload);
      return refuse ? { ok: false, kind: "server", status: 422, message: "Your draft is still in the editor." } : { ok: true };
    }, canAct: () => true,
    render() {}, announceStatus() {}, agents: { openChannel() {} },
  });
  const inspection = { kind: "inspection", revision: "design-1", position: { kind: "document", file, section: "retry-window" } };
  controller.openDesignNote("refunds", passage, inspection);
  assert.equal(controller.state.designNote.words, question);
  assert.deepEqual(sent, [], "opening the question shares nothing");
  await controller.sendDesignNote();
  assert.equal(sent[0].to, "guide");
  assert.equal(sent[0].text, question);
  assert.equal(sent[0].context.type, "design_note");
  assert.equal(sent[0].context.value.quotation, passage);
  const documentURL = new URL(sent[0].context.value.reference.slice("Design document: ".length), "http://fixture");
  assert.deepEqual(Object.fromEntries(documentURL.searchParams), {
    change: "refunds", revision: "design-1", version: "saved", view: "document", file, section: "retry-window",
  });
  assert.equal(controller.state.designNote.error, "Your draft is still in the editor.");
  controller.closeDesignNote();
  controller.openDesignNote("refunds", passage, inspection);
  assert.equal(controller.state.designNote.words, question);
  refuse = false;
  await controller.sendDesignNote();
  assert.equal(storage.has(legacyKey), false);

  controller.openDesignNote("refunds", "Checkout · submit (HTTP)", {
    kind: "inspection", revision: "design-1", position: { kind: "contracts", serviceKey: "checkout", exposure: "submit-http", typeKey: "receipt.v2" },
  });
  controller.draftDesignNote("Which field identifies the receipt?");
  await controller.sendDesignNote();
  const sentContract = sent.at(-1);
  assert.equal(sentContract.text, "Which field identifies the receipt?");
  assert.equal(sentContract.context.value.quotation, "Checkout · submit (HTTP)");
  const contractURL = new URL(sentContract.context.value.reference.slice("Contract: ".length), "http://fixture");
  assert.deepEqual(Object.fromEntries(contractURL.searchParams), {
    change: "refunds", revision: "design-1", version: "saved", view: "contracts", service: "checkout", exposure: "submit-http", type: "receipt.v2",
  });
});

test("Discover resumes the same saved correction submission without posting a chat note", async () => {
  const storage = new Map();
  let sequence = 0;
  const { createCompanionController } = bundleChannelModule("src/workspace-companion-controller.ts", storage, {
    crypto: { randomUUID: () => "correction-" + ++sequence },
  });
  const sent = [];
  let reloads = 0;
  function controller() {
    return createCompanionController({
      draftScope: "original", canAct: () => true, render() {}, announceStatus() {},
      agents: { openChannel() { assert.fail("a saved correction stays in Discover"); } },
      async refresh() { reloads++; return true; },
      async request(op, payload) {
        assert.equal(op, "submit_brief_correction");
        sent.push(JSON.parse(JSON.stringify(payload)));
        return sent.length === 1 ? { ok: false, kind: "network", status: 0, message: "Response interrupted." }
          : { ok: true, result: { correction_id: "saved" } };
      },
    });
  }
  const context = { kind: "correction", version: { kind: "discover", revision: 2 }, target: ["outcome", 3], replaces: "earlier" };
  const first = controller();
  first.openDesignNote("orders", "Anyone can read the report.", context);
  first.draftDesignNote("Only its owner can read it.");
  await first.sendDesignNote();
  assert.equal(first.state.designNote.error, "Response interrupted.");
  const reopened = controller();
  reopened.openDesignNote("orders", "Anyone can read the report.", context);
  assert.equal(reopened.state.designNote.words, "Only its owner can read it.");
  await reopened.sendDesignNote();
  assert.deepEqual(sent, Array(2).fill({
    change_id: "orders", outcomes_revision: 2, subject: { target: { type: "outcome", value: { number: 3 } } },
    text: "Only its owner can read it.", idempotency_key: "correction-1", replaces: "earlier",
  }));
  assert.equal(reopened.state.designNote, null);
  assert.equal(storage.size, 0);
  assert.equal(reloads, 1);
});

test("proposal feedback keeps exact question threads and retries a change request with the same words and subject", async () => {
  const storage = new Map();
  const team = { team: "team-original", channel: "#design" };
  const legacy = "highbay.original.design-note:orders:Notify customers";
  storage.set(legacy, "Check the delivery address.");
  const { addressFromURL, workspaceURL } = bundleChannelModule("src/domain/journey.ts");
  const { proposalQuestionThreads } = bundleChannelModule("src/domain/proposal-feedback.ts", storage);
  const { earlierCorrectionFilter, earlierCorrectionKeys } = bundleChannelModule("src/domain/corrections.ts", storage);
  let nextID = 0;
  let failFirstRequest = true;
  const { createCompanionController } = bundleChannelModule("src/workspace-companion-controller.ts", storage, {
    crypto: { randomUUID: () => "request-" + ++nextID },
  });
  const sent = [];
  const accepted = [];
  function controller() {
    return createCompanionController({
      draftScope: "original",
      canAct: () => true, render() {}, announceStatus() {}, async refresh() { return true; },
      agents: {
        openChannel() { assert.fail("proposal feedback should stay on its subject"); },
        rememberAcceptedMessage(message) { accepted.push(message); },
      },
      request: async (op, payload) => {
        sent.push({ op, payload });
        if (op === "submit_design_change_request") {
          if (failFirstRequest) {
            failFirstRequest = false;
            return { ok: false, kind: "network", status: 0, message: "Response interrupted." };
          }
          return { ok: true, result: { update_id: "accepted-" + sent.length } };
        }
        assert.equal(op, "send_team_message");
        const seq = sent.length * 10;
        return { ok: true, result: {
          id: team.channel + ":" + seq, target: team.channel, seq, sender_role: "you",
          sender: "human", text: payload.text, sent_at_ms: 600 + seq,
        } };
      },
    });
  }
  const revision = "a".repeat(64);
  const target = ["flow", "notify-sender"];
  const context = { kind: "proposal_feedback", revision, target };
  const request = controller();
  request.openDesignNote("orders", "Notify customers", { ...context, mode: "request" });
  assert.equal(request.state.designNote.words, "", "the unaddressed legacy draft does not retarget itself");
  const words = "Notify by email.\n".repeat(190);
  request.draftDesignNote(words);
  await request.sendDesignNote();
  assert.equal(request.state.designNote.error, "Response interrupted.");
  const reopened = controller();
  reopened.openDesignNote("orders", "Notify customers", { ...context, mode: "request" });
  assert.equal(reopened.state.designNote.words, words);
  await reopened.sendDesignNote();
  assert.deepEqual(JSON.parse(JSON.stringify(sent[0])), JSON.parse(JSON.stringify(sent[1])));
  assert.deepEqual(JSON.parse(JSON.stringify(sent[1].payload.subject)), { target: { kind: "flow", flow_key: "notify-sender" } });
  assert.equal(sent[1].payload.request_revision, revision);
  assert.equal(sent[1].payload.text, words);
  assert.equal(reopened.state.designNote, null);
  assert.equal(reopened.state.sentProposalRequest.updateID, "accepted-2");
  const other = controller();
  other.openDesignNote("orders", "Notify customers", { ...context, target: ["step", "notify-recipient", "send-message"], mode: "request" });
  other.draftDesignNote(words);
  await other.sendDesignNote();
  assert.notEqual(sent[1].payload.idempotency_key, sent[2].payload.idempotency_key);
  assert.deepEqual(JSON.parse(JSON.stringify(sent[2].payload.subject)),
    { target: { kind: "step", flow_key: "notify-recipient", step_key: "send-message" } });

  function location(path) {
    return workspaceURL({ kind: "change", id: "orders", proposal: { revision, saved: true,
      walk: { kind: "flow", flowKey: "notify-sender", path },
    } });
  }
  const path = { kind: "branch", key: "Destinataire à l’extérieur @all" };
  const alternate = { kind: "branch", key: "Another address" };
  const ask = controller();
  ask.openDesignNote("orders", "Notify customers", { ...context, mode: "ask", location: location(path), team });
  ask.draftDesignNote("What happens after the address changes?");
  const newer = controller();
  newer.openDesignNote("orders", "Notify customers", { ...context, mode: "ask", location: location(alternate), team });
  assert.equal(newer.state.designNote.words, "", "another branch should not inherit the question draft");
  await ask.sendDesignNote();
  const last = sent.at(-1);
  assert.equal(last.op, "send_team_message");
  assert.equal(last.payload.text, "What happens after the address changes?");
  assert.equal(last.payload.context.type, "design_note");
  const reference = last.payload.context.value.reference.replace("Design in view: ", "");
  const saved = addressFromURL(new URL(reference, "http://fixture").search);
  assert.ok(saved.proposal.saved);
  assert.equal(saved.proposal.revision, revision);
  assert.equal(saved.proposal.walk.path.key, path.key);
  assert.ok(!reference.includes("@all"));
  const post = accepted[0];
  const answer = { ...post, id: "#design:41", seq: post.seq + 1, reply_to: post.seq,
    sender_role: "guide", sender: "architect", text: "We ask the customer to confirm the new address." };
  const unrelated = { ...answer, id: "#design:42", seq: answer.seq + 1, reply_to: undefined };
  const otherRole = { ...answer, id: "#design:43", seq: answer.seq + 2, sender_role: "skeptic" };
  const subject = { changeID: "orders", revision, target, location: location(path) };
  const threads = proposalQuestionThreads("original", team, subject, [post, answer, unrelated, otherRole]);
  assert.equal(threads.length, 1);
  assert.equal(threads[0].post.id, post.id);
  assert.equal(threads[0].replies.length, 1);
  assert.equal(threads[0].replies[0].id, answer.id);
  const moved = { ...post, sent_at_ms: post.sent_at_ms + 1 };
  const expired = proposalQuestionThreads("original", team, subject, [moved, answer]);
  assert.equal(expired[0].post, undefined);
  assert.equal(expired[0].replies.length, 0, "reusing a sequence cannot attach an unrelated answer");
  for (const [scope, teamIdentity, scopedSubject] of [
    ["another-owner", team, subject],
    ["original", { ...team, team: "reset-team" }, subject],
    ["original", team, { ...subject, revision: "new-revision" }],
    ["original", team, { ...subject, location: location(alternate) }],
  ]) assert.equal(proposalQuestionThreads(scope, teamIdentity, scopedSubject, [post, answer]).length, 0);

  storage.set("highbay.original.design-note:" + location(path), "Unsent Walk correction.");
  storage.set("highbay.other.design-note:" + location(path), "Another project's words.");
  const earlier = [...earlierCorrectionKeys(earlierCorrectionFilter("original", "orders", { kind: "proposal", revision }))]
    .map((key) => storage.get(key)).sort();
  assert.deepEqual(earlier, ["Check the delivery address.", "Unsent Walk correction."]);
});

test("earlier correction recovery reads drafts on demand and shows one at a time", async () => {
  const localRequire = createRequire(path.join(dirname, "package.json"));
  const { JSDOM } = localRequire("jsdom");
  const React = localRequire("react");
  const { createRoot } = localRequire("react-dom/client");
  const { window } = new JSDOM("<!doctype html><div id='root'></div>", { url: "http://localhost/", pretendToBeVisual: true });
  const { document, localStorage } = window;
  window.HTMLElement.prototype.scrollIntoView = () => {};
  class ResizeObserver { observe() {} unobserve() {} disconnect() {} }
  const runtime = { window, document, ResizeObserver, IS_REACT_ACT_ENVIRONMENT: true };
  for (const key of ["HTMLElement", "HTMLFormElement", "HTMLSelectElement", "Element", "Node", "DocumentFragment",
    "CustomEvent", "Event", "MutationObserver", "getComputedStyle", "requestAnimationFrame", "cancelAnimationFrame"]) {
    runtime[key] = window[key];
  }
  const previous = Object.fromEntries(Object.keys(runtime).map((key) => [key, globalThis[key]]));
  Object.assign(globalThis, runtime);
  const copied = [];
  let clipboard;
  const navigator = { clipboard: { writeText: (words) => {
    copied.push(words);
    return new Promise((resolve, reject) => { clipboard = { resolve, reject }; });
  } } };
  const { EarlierCorrectionDrafts } = bundleChannelModule("src/ui/design-review.tsx", new Map(), { ...runtime, navigator });
  const host = document.getElementById("root");
  const root = createRoot(host);
  const storagePrototype = Object.getPrototypeOf(localStorage);
  const readKey = storagePrototype.key;
  const readWords = storagePrototype.getItem;
  let listed = 0;
  let read = 0;
  storagePrototype.key = (index) => { listed++; return readKey.call(localStorage, index); };
  storagePrototype.getItem = (key) => { read++; return readWords.call(localStorage, key); };
  const render = (changeID) => React.act(() => root.render(React.createElement(EarlierCorrectionDrafts, {
    key: changeID, scope: "sample", changeID,
  })));
  try {
    const drafts = Array.from({ length: 15 }, (_, index) => `Draft ${index + 1}\n${"Keep these words. ".repeat(40)}`);
    drafts.forEach((words, index) => localStorage.setItem(`highbay.sample.design-note:orders:row ${index + 1}`, words));
    render("refunds");
    assert.ok(host.querySelector("button") === null, "an empty request has no recovery action");
    render("orders");
    assert.equal(read, 0, "showing the recovery action reads no draft words");
    const beforeRender = listed;
    render("orders");
    assert.equal(listed, beforeRender, "a rerender does not scan storage keys");

    React.act(() => host.querySelector("button").click());
    const dialog = host.querySelector("dialog[open]");
    assert.equal(dialog.querySelector("blockquote").textContent, drafts[0]);
    assert.equal(dialog.querySelectorAll("blockquote").length, 1);
    const copyButton = dialog.querySelector('button[aria-label="Copy draft"]');
    assert.ok(copyButton, "the selected draft has one visible copy action");
    const copy = () => React.act(() => copyButton.click());
    const copyStatus = () => dialog.querySelector('[role="status"]')?.textContent;
    copy();
    await React.act(() => clipboard.resolve());
    assert.deepEqual(copied, [drafts[0]], "clipboard receives the selected draft verbatim");
    assert.equal(copyStatus(), "Draft copied.");
    copy();

    const picker = dialog.querySelector('[role="combobox"]');
    picker.focus();
    React.act(() => picker.dispatchEvent(new window.KeyboardEvent("keydown", { key: "Enter", bubbles: true })));
    await React.act(() => nextTurn());
    const choices = [...document.querySelectorAll('[role="option"]')];
    assert.equal(choices.length, 15);
    React.act(() => {
      choices[14].focus();
      choices[14].dispatchEvent(new window.KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    });
    assert.equal(dialog.querySelector("blockquote").textContent, drafts[14]);
    assert.equal(dialog.querySelectorAll("blockquote").length, 1);
    assert.equal(copyStatus(), "", "choosing a different draft clears the earlier copy feedback");
    await React.act(() => clipboard.resolve());
    assert.equal(copyStatus(), "", "a late clipboard result cannot update the new selection");

    copy();
    await React.act(() => clipboard.reject(new Error("clipboard permission denied")));
    assert.deepEqual(copied, [drafts[0], drafts[0], drafts[14]]);
    assert.equal(copyStatus(), "Clipboard unavailable. Select and copy the draft text.");
    assert.equal(dialog.querySelector("blockquote").textContent, drafts[14], "the entire draft stays available after refusal");
    React.act(() => dialog.querySelector('button[aria-label="Close Earlier correction drafts"]').click());
    assert.ok(host.querySelector("dialog[open]") === null, "closing draft recovery dismisses its open dialog");
    assert.equal(localStorage.length, 15, "closing recovery keeps every saved draft");
  } finally {
    React.act(() => root.unmount());
    window.close();
    Object.assign(globalThis, previous);
  }
});

test("Wave 3B: option delta preview, cross-scope Find, inline batch DecisionStepper, DesignStudioHeader, and DDD diagram card", () => {
  const entry = `
    export { buildDecisionDiagramPreview, findContainingViewKey } from "./src/domain/decision-deltas.ts";
    export { DesignStudioHeader } from "./src/ui/design-studio-header.tsx";
    export { DesignDiagram } from "./src/ui/design-diagram.tsx";
    export { DecisionImpactRail, DecisionStepper } from "./src/features/proposal/decision-stepper.tsx";
    export { ProposalView } from "./src/features/proposal/proposal-view.tsx";
    export { proposalDecisionStorageKey } from "./src/workspace-route.ts";
    export { default as React } from "react";
    export { renderToStaticMarkup } from "react-dom/server";
  `;
  const built = buildSync({
    stdin: { contents: entry, resolveDir: dirname, loader: "tsx", sourcefile: "wave3b-studio-test.tsx" },
    bundle: true,
    format: "cjs",
    platform: "node",
    write: false,
    external: ["react", "react/jsx-runtime", "react-dom", "react-dom/server", "@goadesign/model-viewer", "@xterm/xterm", "@xterm/addon-fit"],
  });
  const localRequire = createRequire(path.join(dirname, "package.json"));
  const ReactMod = localRequire("react");
  const testRequire = (id) => {
    if (id === "@goadesign/model-viewer") {
      return {
        ModelViewer: ReactMod.forwardRef((props, _ref) =>
          ReactMod.createElement("div", { className: "mdl-viewer", "data-stub-view": props.viewKey })
        ),
      };
    }
    if (id === "@xterm/xterm") return { Terminal: class {} };
    if (id === "@xterm/addon-fit") return { FitAddon: class {} };
    return localRequire(id);
  };
  const store = new Map();
  const fakeStorage = {
    getItem: (k) => store.has(k) ? store.get(k) : null,
    setItem: (k, v) => store.set(k, String(v)),
    removeItem: (k) => store.delete(k),
  };
  let narrowViewport = false;
  const fakeMatchMedia = () => ({
    matches: narrowViewport,
    addEventListener: () => {},
    removeEventListener: () => {},
  });
  const module = { exports: {} };
  vm.runInNewContext(built.outputFiles[0].text, {
    module,
    exports: module.exports,
    require: testRequire,
    console,
    URL,
    URLSearchParams,
    Intl,
    window: { localStorage: fakeStorage, matchMedia: fakeMatchMedia },
    localStorage: fakeStorage,
  });
  const {
    buildDecisionDiagramPreview, findContainingViewKey, DesignStudioHeader, DesignDiagram,
    DecisionImpactRail, DecisionStepper, ProposalView, proposalDecisionStorageKey, React, renderToStaticMarkup,
  } = module.exports;
  const deltasMod = { buildDecisionDiagramPreview, findContainingViewKey };
  const uiMod = { DesignStudioHeader, DesignDiagram };
  const stepperMod = { DecisionImpactRail, DecisionStepper };
  const routeMod = { proposalDecisionStorageKey };
  const proposalMod = { ProposalView };

  const modelJSON = JSON.stringify({
    model: {
      softwareSystems: [{
        id: "sys-1",
        name: "Orders",
        containers: [
          { id: "svc-orders", name: "Orders API", description: "Creates orders" },
          { id: "svc-billing", name: "Billing", description: "Captures payment" },
        ],
        relationships: [
          { id: "rel-1", sourceId: "svc-orders", destinationId: "svc-billing", description: "Charge", technology: "gRPC" },
        ],
      }],
    },
    views: {
      containerViews: [
        { key: "view-core", softwareSystemId: "sys-1", elements: [{ id: "svc-orders" }] },
        { key: "view-billing", softwareSystemId: "sys-1", elements: [{ id: "svc-orders" }, { id: "svc-billing" }] },
      ],
    },
  });

  const decision = {
    key: "dec-queue",
    assessment: openDecisionAssessment,
    flow_key: "flow-checkout",
    step_key: "step-charge",
    prompt: "How should failed payments retry?",
    architect_view: "A dedicated worker isolates retry traffic from checkout.",
    options: [
      { label: "Inline retry", no_structural_change: true, in_draft: true, deltas: [] },
      {
        label: "Async retry worker",
        no_structural_change: false,
        in_draft: false,
        deltas: [
          { op: "adds_container", target: "svc-retry-worker", container_kind: "worker", summary: "Adds background retry worker" },
          { op: "adds_call", target: "svc-orders", detail: "svc-retry-worker", transport: "grpc", operation: "EnqueueRetry" },
          { op: "adds_stream", target: "stream-payment-failed", detail: "payments.failed" },
          { op: "adds_confirmation", target: "step-charge" },
          { op: "moves_area", target: "area-retry", detail: "svc-billing" },
        ],
      },
    ],
  };

  const snap = {
    subject_kind: "proposal",
    model_json: modelJSON,
    proposal_view_key: "view-core",
    services_views: [
      { view_key: "view-core", title: "Core", system_key: "sys-1" },
      { view_key: "view-billing", title: "Billing", system_key: "sys-1" },
    ],
    system_context_views: [],
    service_contracts: [
      {
        service_key: "orders", container_key: "svc-orders", title: "Orders API", description: "Creates orders",
        transports: ["http", "grpc"], area_keys: ["area-charge", "area-retry"], owned_state: [],
        methods: [], types: [], agents: [], agent_tools: [], publishes: [], subscribes: [], dispatches: [], processes: [], clients: [],
      },
      {
        service_key: "billing", container_key: "svc-billing", title: "Billing", description: "Captures payment",
        transports: ["grpc"], area_keys: [], owned_state: [],
        methods: [], types: [], agents: [], agent_tools: [], publishes: [], subscribes: [], dispatches: [], processes: [], clients: [],
      },
    ],
    areas: [
      { key: "area-charge", title: "Charging", story: "Order checkout", container_key: "svc-orders", summary: "" },
      { key: "area-retry", title: "Retries", story: "Order checkout", container_key: "svc-orders", summary: "" },
    ],
    flows: [{
      key: "flow-checkout",
      title: "Checkout",
      story: "Order checkout",
      summary: "Place an order",
      steps: [{
        key: "step-charge", summary: "Charge customer card", area_key: "area-charge",
        after: [], assumptions: [], calls: [], publishes: [], dispatches: [], processes: [],
      }],
      examples: [],
    }],
    compared_with: "confirmed_revision",
    skeptic_status: "reviewed",
    defects_to_recheck: [],
    skeptic_findings: [{
      id: "find-1",
      title: "Retry idempotency key missing",
      skeptic_view: "Retries could double-charge without a key.",
      rechecks: [],
    }],
    agreement: {
      state: "blocked",
      blockers: [
        { kind: "decision", target_key: "dec-queue", message: "Answer retry strategy" },
        { kind: "defect", target_key: "find-1", message: "Fix retry idempotency" },
      ],
    },
    decisions: [
      decision,
      {
        key: "dec-window",
        assessment: openDecisionAssessment,
        prompt: "How long should retries keep trying?",
        architect_view: "24 hours covers transient processor outages.",
        options: [{ label: "24 hours", no_structural_change: true, in_draft: true, deltas: [] }],
      },
    ],
    decision_removals: [],
    decision_answers: [],
    changes: [],
    trace_ticks: [],
    design_docs: { files: [], markdown_files: {}, service_docs: {} },
    goa_sources: [],
    story_sources: [],
  };

  // 1. buildDecisionDiagramPreview projects every structural delta onto proposed overlays, diffMarks, and impact lines.
  const noChangePreview = deltasMod.buildDecisionDiagramPreview(snap, decision, decision.options[0]);
  assert.equal(noChangePreview.hasStructuralImpact, false, "no_structural_change option has no structural delta overlay");
  assert.equal(noChangePreview.viewKey, "view-core");

  const deltaPreview = deltasMod.buildDecisionDiagramPreview(snap, decision, decision.options[1]);
  assert.equal(deltaPreview.hasStructuralImpact, true, "option with deltas reports structural impact");
  assert.ok(deltaPreview.proposed.elements.some((el) => el.key === "svc-retry-worker"), "adds_container creates proposed element");
  assert.ok(deltaPreview.proposed.elements.some((el) => el.key === "stream-payment-failed"), "adds_stream creates proposed stream element");
  assert.ok(deltaPreview.proposed.relationships.some((rel) => rel.sourceKey === "svc-orders" && rel.destinationKey === "svc-retry-worker"),
    "adds_call creates proposed relationship");
  assert.equal(deltaPreview.diffMarks["svc-retry-worker"], "added");
  assert.equal(deltaPreview.diffMarks["stream-payment-failed"], "added");
  assert.equal(deltaPreview.diffMarks["svc-orders"], "changed", "adds_confirmation marks owning container as changed");
  assert.ok(deltaPreview.impactLines.some((line) => line.includes("Adds background retry worker")));
  assert.ok(deltaPreview.impactLines.some((line) => line.includes("Charge customer card")));

  // 2. findContainingViewKey jumps across Architecture scopes when the element lives in another view.
  assert.equal(
    deltasMod.findContainingViewKey(modelJSON, "view-core", ["view-core", "view-billing"], "svc-orders"),
    "view-core",
    "stays on current view when element is already visible",
  );
  assert.equal(
    deltasMod.findContainingViewKey(modelJSON, "view-core", ["view-core", "view-billing"], "svc-billing"),
    "view-billing",
    "switches to the Architecture view containing the searched service",
  );
  assert.equal(
    deltasMod.findContainingViewKey(modelJSON, "view-core", ["view-core", "view-billing"], "svc-missing"),
    "view-core",
    "falls back to current view when element is absent from all views",
  );

  // 3. DesignStudioHeader renders unified non-morphing tabs and omits Before and after when there is no design comparison.
  const headerWithDiff = renderToStaticMarkup(React.createElement(uiMod.DesignStudioHeader, {
    title: "Add retry worker",
    activeTab: "architecture",
    showChanges: true,
    overviewAddress: { kind: "change", id: "chg-1", proposal: { revision: "rev-1" } },
    designAddress: (position) => ({ kind: "change", id: "chg-1", proposal: { revision: "rev-1", design: position } }),
    onNavigate: () => {},
  }));
  assert.ok(headerWithDiff.includes(">Overview<") && headerWithDiff.includes(">Architecture<") &&
    headerWithDiff.includes(">Contracts<") && headerWithDiff.includes(">Goa source<") &&
    headerWithDiff.includes("view=source") && !headerWithDiff.includes("format=go") &&
    headerWithDiff.includes(">Design doc<") && headerWithDiff.includes(">Before and after<"));
  const headerFirstProposal = renderToStaticMarkup(React.createElement(uiMod.DesignStudioHeader, {
    title: "Add retry worker",
    activeTab: "overview",
    showChanges: false,
    overviewAddress: { kind: "change", id: "chg-1", proposal: { revision: "rev-1" } },
    designAddress: (position) => ({ kind: "change", id: "chg-1", proposal: { revision: "rev-1", design: position } }),
    onNavigate: () => {},
  }));
  assert.equal(headerFirstProposal.includes("Before and after"), false,
    "first proposal with comparedWith=none omits Before and after tab");

  // The question offers one action per choice, an independent preview, and Send for custom words.
  const items = snap.decisions.map((item) => ({
    key: item.key, text: item.prompt, fromFlow: true, decision: item,
  }));
  const stepperHtml = renderToStaticMarkup(React.createElement(stepperMod.DecisionStepper, {
    snapshot: snap,
    questions: items,
    activeKey: "dec-queue",
    draft: { choice: "custom", words: "Route tasks to their owner." },
    disabled: false,
    onPreview: () => {},
    onDraft: () => {},
    onAnswer: () => {},
  }));
  assert.ok(stepperHtml.includes('class="ui-question-pick"') && !stepperHtml.includes('role="radio"'));
  assert.ok(stepperHtml.includes("See what changes") && stepperHtml.includes("Route tasks to their owner."));
  assert.ok(!stepperHtml.includes("Send answers") && stepperHtml.includes(">Send<"));
  const [firstQuestion] = items;
  const changedQuestion = {
    ...firstQuestion,
    decision: {
      ...firstQuestion.decision,
      assessment: { standing: {
        kind: "changed_commitment", option: "Keep ownership with intake",
        commitment: "Keep routing with the intake service.",
        source: { change_id: "chg-1", request_revision: "previous" }, summary: "Route pending work.",
      } },
    },
  };
  const changedHtml = renderToStaticMarkup(React.createElement(stepperMod.DecisionStepper, {
    snapshot: snap, questions: [changedQuestion], activeKey: changedQuestion.key,
    draft: { choice: "", words: "" }, disabled: false,
    onPreview: () => {}, onDraft: () => {}, onAnswer: () => {}, onNavigate: () => {},
  }));
  assert.ok(changedHtml.includes("Keep my choice") && changedHtml.includes("Keep routing with the intake service."),
    "a changed Story option shows the earlier promise and lets the person keep it");
  assert.ok(changedHtml.includes(".</a> This proposal") || changedHtml.includes(".”</a> This proposal"),
    "the next sentence starts after a space");
  assert.ok(!changedHtml.includes(".</a>.") && !changedHtml.includes(".”</a>."),
    "an earlier proposal title that ends in a period needs only one sentence ending");

  // 4b. On narrow viewports (<=900px), DecisionImpactRail renders the active preview in a native top-layer sheet.
  narrowViewport = true;
  const mobilePreviewHtml = renderToStaticMarkup(React.createElement(stepperMod.DecisionImpactRail, {
    snapshot: snap,
    decision: snap.decisions[0],
    option: snap.decisions[0].options[1],
    questionFlow: snap.flows[0],
    previewOpen: true,
    onClosePreview: () => {},
    designAddress: (position) => ({ kind: "change", id: "chg-1", proposal: { revision: "rev-1", design: position } }),
    onNavigate: () => {},
    fallback: null,
  }));
  assert.ok(
    mobilePreviewHtml.includes('id="workspace-decision-preview"') &&
    mobilePreviewHtml.includes('data-variant="sheet"') &&
    mobilePreviewHtml.includes("Back to flow"),
    "DecisionImpactRail opens Architecture impact in a top-layer sheet on phone viewports",
  );
  narrowViewport = false;

  // 5. ProposalView uses the shared overview frame with lifted DesignStudioHeader and calm Independent review modal action.
  const reviewProps = {
    changeID: "chg-1",
    revision: { change_id: "chg-1", summary: "Add retry worker", status: "needs_confirmation", request_revision: "rev-1", earlier_answer_reviews: [], question_carries: [], ambiguities: [] },
    snapshot: snap,
    decisionKey: undefined,
    designUpdates: [],
    questionsToAnswer: new Set(["dec-queue", "dec-window"]),
    original: React.createElement("p", null, "Add retry worker"),
    disabled: false,
    error: null,
    draft: { choice: "", words: "" },
    activeNote: null,
    sendingNote: false,
    onDraft: () => {},
    agreement: {
      state: "blocked", prominent: false, disabled: true, launchUnavailable: false,
      updating: false, includes: [], newServiceCode: [], waiting: { notReady: [], changed: [], unreadable: [], missing: [] }, onNavigate: () => {}, onAgree: () => {},
      coverage: { flows: [], affectedFlowKeys: new Set(), changeID: "chg-1", revision: "rev-1" },
    },
    walkFlows: [],
    walkAddress: (walk) => ({ kind: "change", id: "chg-1", proposal: { revision: "rev-1", walk } }),
    designAddress: (position) => ({ kind: "change", id: "chg-1", proposal: { revision: "rev-1", design: position } }),
    overviewAddress: { kind: "change", id: "chg-1", proposal: { revision: "rev-1" } },
    onNavigate: () => {},
    onDecision: () => {},
    onAnswer: () => {},
    replacingBuild: false,
    onCorrect: () => {},
    onDraftNote: () => {},
    onCancelNote: () => {},
    onSendNote: () => {},
  };
  const reviewHtml = renderToStaticMarkup(React.createElement(proposalMod.ProposalView, reviewProps));
  assert.ok(reviewHtml.includes('data-layout="overview"') && reviewHtml.includes('class="proposal-split-body"'),
    "ProposalView lifts DesignStudioHeader into the shared overview frame above the split columns");
  assert.ok(reviewHtml.includes('class="review-summary"') && reviewHtml.includes("1 item being addressed") &&
    reviewHtml.includes(">1 review finding<") && !reviewHtml.includes(">Show details<"),
    "The repair summary remains visible alongside the proposal's review finding action");

  const [linkedDecision] = snap.decisions;
  const questionFlows = [{ ...snap.flows[0], key: "unrelated", title: "Review refunds" }, ...snap.flows];
  const addedBehaviors = ["Store credit never expires.", "Refund notices include the order number."];
  const earlierAgreement = {
    previous: { source: { change_id: "chg-1", request_revision: "earlier" }, summary: "Keep catalog access", text: "Members can search the catalog." },
    current: addedBehaviors,
  };
  const earlierReviews = [earlierAgreement, {
    ...earlierAgreement,
    previous: { ...earlierAgreement.previous, text: "Cross-tenant order lookups return 404." },
  }];
  const questionRails = [false, true].map((focused) => {
    const html = renderToStaticMarkup(React.createElement(proposalMod.ProposalView, {
      ...reviewProps,
      revision: { ...reviewProps.revision, earlier_preserved_reviews: earlierReviews },
      snapshot: { ...snap, flows: questionFlows, decisions: [] },
      questionsToAnswer: new Set(["earlier-agreements"]),
      decisionKey: focused ? "earlier-agreements" : undefined,
      onOpenAgreed: () => {},
    }));
    assertAppearsBefore(html, "Also in this proposal", "Keep this behavior",
      "the user can see the new wording before choosing whether to retain an earlier rule");
    for (const text of addedBehaviors) {
      assert.equal(html.split(text).length - 1, 1, "new wording appears once across both old behaviors");
    }
    assert.doesNotMatch(html, /It adds instead/, "the proposal-wide additions are independent of each removal");
    assert.match(html, /This proposal drops:<\/strong> Cross-tenant order lookups return 404\./u);
    const agreedLink = html.match(/<p class="ui-question-current" data-agreement-comparison="true">[^<]*<a\b[^>]*href="([^"]+)"[^>]*>Read agreed design<\/a>/)?.[1];
    return {
      route: focused ? "focused" : "inline",
      request: html.includes('aria-label="Your request"'),
      flowLink: html.includes("Read the whole flow"),
      agreedLink: agreedLink?.replaceAll("&amp;", "&"),
      agreedLinkCount: [...html.matchAll(/>Read agreed design</g)].length,
      proposalDocument: /href="\/views\?change=chg-1&amp;revision=rev-1&amp;view=document"[^>]*>Design doc</.test(html),
    };
  });
  const savedAgreement = "/views?change=chg-1&revision=earlier&version=saved&view=overview";
  assert.deepEqual(questionRails, [
    { route: "inline", request: true, flowLink: false, agreedLink: savedAgreement, agreedLinkCount: 1, proposalDocument: true },
    { route: "focused", request: true, flowLink: false, agreedLink: savedAgreement, agreedLinkCount: 1, proposalDocument: false },
  ], "both routes link from the comparison to the exact agreement and keep the proposal document in the studio tabs");
  for (const focused of [false, true]) {
    const html = renderToStaticMarkup(React.createElement(proposalMod.ProposalView, {
      ...reviewProps,
      snapshot: { ...snap, flows: questionFlows, decisions: [linkedDecision] },
      questionsToAnswer: new Set([linkedDecision.key]),
      decisionKey: focused ? linkedDecision.key : undefined,
      onOpenAgreed: () => {},
    }));
    assert.match(html, />Read agreed design</, "other question states keep the existing agreed design action");
    const wholeFlow = html.match(/<a\b[^>]*>Read the whole flow /)?.[0];
    assert.ok(wholeFlow?.includes(`flow=${linkedDecision.flow_key}`), "a linked question opens its own flow on either route");
    if (!focused) {
      assert.ok(html.includes('class="ui-ledger" aria-label="Flows"') && !html.includes(">All flows<"),
        "the flow list opens only the flow the person picks, never repeating the question's flow");
    }
  }

  const existing = snap.flows[0];
  const duplicate = [existing, { ...existing, key: "flow-retry" },
    { ...existing, story: "Returns", key: "flow-returns" },
    { ...existing, title: "Review an order", key: "flow-review" }];
  const correctionsHtml = renderToStaticMarkup(React.createElement(proposalMod.ProposalView, {
    ...reviewProps,
    snapshot: { ...snap, flows: duplicate },
    questionsToAnswer: new Set(),
    activeNote: { key: "one-draft", changeID: "chg-1", subject: "Checkout · Order checkout · flow-retry",
      context: { kind: "proposal_feedback", mode: "request", revision: "rev-1", target: ["flow", "flow-retry"] },
      words: "Show who was charged.", error: null },
  }));
  assert.match(correctionsHtml, /aria-label="Checkout · Order checkout · flow-checkout"/);
  assert.match(correctionsHtml, /aria-label="Request a change to Checkout · Order checkout · flow-retry" aria-expanded="true"/);
  assert.match(correctionsHtml, /aria-label="Request a change to Checkout · Returns" aria-expanded="false"/);
  assert.match(correctionsHtml, /aria-label="Request a change to Review an order" aria-expanded="false"[^>]*><svg class="icon" data-icon="request"/);
  assert.equal((correctionsHtml.match(/class="row-request-legend"/g) ?? []).length, 1,
    "the flow list names the request icon once");
  assert.equal((correctionsHtml.match(/class="row-request"/g) ?? []).length, 1,
    "the identical title opens a composer only under the addressed flow");

  // 6. DesignDiagram exposes Reset layout while arranging and renders DDD .diagram-card on desktop + mobile shelf <900px.
  narrowViewport = false;
  const diagramHtml = renderToStaticMarkup(React.createElement(uiMod.DesignDiagram, {
    scope: "Core services",
    snapshot: snap,
    viewKey: "view-core",
    showSource: true,
    selection: { key: "svc-orders", onChange: () => {} },
    arrangement: { saved: "{}", editing: true, onChange: () => {} },
    address: (position) => ({ kind: "change", id: "chg-1", proposal: { revision: "rev-1", design: position } }),
    onNavigate: () => {},
  }));
  assert.ok(diagramHtml.includes(">Reset layout<"), "DesignDiagram renders Reset layout action in arrangement edit mode");
  assert.ok(diagramHtml.includes('class="diagram-card"') && diagramHtml.includes("Orders API") &&
    diagramHtml.includes(">Source<") && diagramHtml.includes("service=orders"),
    "DesignDiagram renders DDD floating .diagram-card with Source declaration link for the selected service on desktop");

  narrowViewport = true;
  const mobileDiagramHtml = renderToStaticMarkup(React.createElement(uiMod.DesignDiagram, {
    scope: "Core services",
    snapshot: snap,
    viewKey: "view-core",
    selection: { key: "svc-orders", onChange: () => {} },
    address: (position) => ({ kind: "change", id: "chg-1", proposal: { revision: "rev-1", design: position } }),
    onNavigate: () => {},
  }));
  assert.ok(mobileDiagramHtml.includes('class="diagram-card-shelf"') && mobileDiagramHtml.includes("Selected Orders API") &&
    mobileDiagramHtml.includes(">Show details<"),
    "DesignDiagram renders <900px mobile selection shelf for the selected service");
});

test("Wave 5C: truthful failed-current Build heading, Validate history banner, and non-repetitive Discover footer", () => {
  const entry = `
    export { buildHeading } from "./src/features/build/build-model.ts";
    export { earlierRunBannerText } from "./src/features/verdict/verification-model.ts";
    export { VerificationEvidencePanel } from "./src/features/verdict/verification-evidence.tsx";
    export { BriefView } from "./src/features/brief/brief-view.tsx";
    export { default as React } from "react";
    export { renderToStaticMarkup } from "react-dom/server";
  `;
  const built = buildSync({
    stdin: { contents: entry, resolveDir: dirname, loader: "tsx", sourcefile: "wave5c-test.tsx" },
    bundle: true,
    format: "cjs",
    platform: "node",
    write: false,
    external: ["react", "react/jsx-runtime", "react-dom", "react-dom/server", "@goadesign/model-viewer", "@xterm/xterm", "@xterm/addon-fit"],
  });
  const localRequire = createRequire(path.join(dirname, "package.json"));
  const testRequire = (id) => {
    if (id === "@goadesign/model-viewer") return { ModelViewer: () => null };
    if (id === "@xterm/xterm") return { Terminal: class {} };
    if (id === "@xterm/addon-fit") return { FitAddon: class {} };
    return localRequire(id);
  };
  const module = { exports: {} };
  vm.runInNewContext(built.outputFiles[0].text, {
    module,
    exports: module.exports,
    require: testRequire,
    console,
    URL,
    URLSearchParams,
    Intl,
  });
  const { buildHeading, earlierRunBannerText, VerificationEvidencePanel, BriefView, React, renderToStaticMarkup } = module.exports;
  const buildModel = { buildHeading };
  const verificationModel = { earlierRunBannerText };
  const evidenceMod = { VerificationEvidencePanel };
  const briefMod = { BriefView };

  const baseOpen = {
    change_id: "chg-1",
    request_revision: "a".repeat(64),
    started_at: "2026-12-09T18:00:00Z",
    checked_slices: 1,
    total_slices: 1,
  };
  const makeTarget = (latestRun, paused = false) => ({
    target: { id: "t".repeat(32), agreements: [{ change_id: "chg-1", request_revision: "a".repeat(64) }], project_commit: "1".repeat(40) },
    paused,
    setup: { progress: { state: "ready" } },
    running_attached_workers: [],
    phase: latestRun.state === "running" ? "verifying"
      : !latestRun.inputs_current ? "implementing"
        : latestRun.state === "passed" ? "review_ready" : "verification_failed",
    worker_blockers: [],
    verification: { latest_attempt: latestRun },
  });

  // 1. buildHeading owns current verification outcomes without contradicting Review result.
  assert.equal(
    buildModel.buildHeading(baseOpen, makeTarget({ run_id: "r1", state: "passed", inputs_current: true, accepted_at: "2026-12-09T18:05:00Z" })),
    "Verification passed",
  );
  assert.equal(
    buildModel.buildHeading(baseOpen, makeTarget({ run_id: "r2", state: "failed", inputs_current: true, accepted_at: "2026-12-09T18:06:00Z" })),
    "Verification failed",
  );
  assert.equal(
    buildModel.buildHeading(baseOpen, makeTarget({ run_id: "r3", state: "not_completed", inputs_current: true, accepted_at: "2026-12-09T18:07:00Z" })),
    "Verification did not finish",
  );
  assert.equal(
    buildModel.buildHeading(baseOpen, makeTarget({ run_id: "r4", state: "failed", inputs_current: false, accepted_at: "2026-12-09T18:07:00Z" })),
    "Service checked",
    "stale failed run falls back to service check progress",
  );
  assert.equal(
    buildModel.buildHeading(baseOpen, makeTarget({ run_id: "r5", state: "failed", inputs_current: true, accepted_at: "2026-12-09T18:07:00Z" }, true)),
    "Verification failed",
    "pausing after a failed verification keeps Verification failed primary while BuildView adds a Paused badge",
  );
  assert.equal(
    buildModel.buildHeading(baseOpen, makeTarget({ run_id: "r5b", state: "failed", inputs_current: false, accepted_at: "2026-12-09T18:07:00Z" }, true)),
    "Build paused",
    "pausing without a current failed verification shows Build paused",
  );
  assert.equal(
    buildModel.buildHeading(baseOpen, makeTarget({ run_id: "r6", state: "running", inputs_current: true, accepted_at: "2026-12-09T18:08:00Z" })),
    "Running tests against the assembled build",
  );
  for (const example of buildHeadingCases) {
    assert.equal(buildModel.buildHeading({
      total_slices: example.total, checked_slices: example.checked,
    }, {
      phase: example.phase, paused: example.paused ?? false,
      setup: { progress: example.setup ?? { state: "ready" } },
      verification: example.attempt === undefined ? undefined : { latest_attempt: { state: example.attempt } },
    }), example.title, `the real-browser fixture covers the ${example.phase} heading`);
  }

  // 2. earlierRunBannerText and VerificationEvidenceView never promise Approve and merge unless current run passed on current inputs.
  const makeRun = (runID, commit, inputsCurrent, state) => ({
    run_id: runID,
    change_id: "chg-1",
    request_revision: "a".repeat(64),
    target_id: "t".repeat(32),
    agreements: [{ change_id: "chg-1", request_revision: "a".repeat(64), summary: "Apply refund limit" }],
    accepted_at: "2026-12-09T18:00:00Z",
    candidate_commit: commit,
    suite_commit: "d".repeat(40),
    inputs_current: inputsCurrent,
    test_source: { source: "evaluator" },
    state,
  });
  const completedState = (passed) => ({
    type: "completed",
    value: {
      suite_id: "refund-tests",
      environment: "simulated devices",
      report: {
        report_digest: "e".repeat(64),
        passed,
        counts: { required: 1, passed: passed ? 1 : 0, failed: passed ? 0 : 1 },
        scenarios: [{ id: "refund_limit", outcome: passed ? "passed" : "failed" }],
      },
    },
  });
  const earlierPass = makeRun("passed-old", "c".repeat(40), false, completedState(true));
  const currentFailSameCommit = makeRun("failed-now", "c".repeat(40), true, completedState(false));
  const currentFailNewCommit = makeRun("failed-new", "9".repeat(40), true, completedState(false));
  const currentPassSameCommit = makeRun("passed-now", "c".repeat(40), true, completedState(true));
  const currentPassStale = makeRun("passed-stale", "c".repeat(40), false, completedState(true));
  const currentIncomplete = makeRun("incomplete-now", "c".repeat(40), true, {
    type: "not_completed", value: { summary: "Candidate failed to start." },
  });
  const currentRunning = makeRun("running-now", "c".repeat(40), true, {
    type: "running", value: { started_at: "2026-12-09T18:10:00Z" },
  });

  const failedSameMsg = verificationModel.earlierRunBannerText(earlierPass, currentFailSameCommit);
  assert.equal(failedSameMsg.includes("Approve and merge"), false, "failed current run must never promise Approve and merge");
  assert.ok(failedSameMsg.includes("did not pass"), "failed current run states that the current check did not pass");
  assert.ok(verificationModel.earlierRunBannerText(earlierPass, currentFailNewCommit).includes("outdated commit") &&
    verificationModel.earlierRunBannerText(earlierPass, currentFailNewCommit).includes("did not pass"));
  assert.ok(verificationModel.earlierRunBannerText(earlierPass, currentPassSameCommit).includes("Approve and merge"));
  assert.equal(verificationModel.earlierRunBannerText(earlierPass, currentPassStale).includes("Approve and merge"), false);
  assert.ok(verificationModel.earlierRunBannerText(earlierPass, currentIncomplete).includes("did not finish"));
  assert.ok(verificationModel.earlierRunBannerText(earlierPass, currentRunning).includes("newer check is running"));
  assert.ok(verificationModel.earlierRunBannerText(earlierPass, undefined).includes("latest build check"));

  const evidenceHtml = renderToStaticMarkup(React.createElement(evidenceMod.VerificationEvidencePanel, {
    address: { kind: "verdict", id: "chg-1", runID: "passed-old", tab: "evidence", evidenceRunID: "passed-old" },
    result: {
      ...earlierPass,
      review: {
        story_context: { state: "not_recorded" },
        test_coverage: { state: "not_recorded" },
        binary_digests: [],
        approval: { state: "blocked", reason: "Earlier run." },
      },
    },
    history: { unreadable_runs: [], unreadable_holds_approval: false, current_target_id: "t".repeat(32), runs: [currentFailSameCommit, earlierPass] },
    currentResult: { kind: "verdict", id: "chg-1", runID: "failed-now" },
    onNavigate: () => {},
    pending: false,
  }));
  assert.equal(evidenceHtml.includes("Approve and merge"), false,
    "VerificationEvidencePanel omits Approve and merge claim when current build run failed");
  assert.ok(evidenceHtml.includes("the current check on this build did not pass"),
    "VerificationEvidencePanel explains that the current build check did not pass");

  // 3. Discover brief view avoids repeating "Reading the brief" directly under "Architect is reading your request".
  const briefTeamReading = {
    team: "demo",
    channel: "#team",
    chorus_status: "connected",
    max_parallel_builders: 1,
    saved_choices: {},
    dismissed_notices: [],
    recent_messages: [],
    roles: [{
      role: "guide",
      handle: "guide-1",
      has_terminal: true,
      terminal_managed: true, availability: "running",
      state: "waiting",
      attention: "none",
      assignment: "no_work",
      active_change_id: "chg-1",
      activity: "Reading the brief",
    }],
  };
  const briefRecord = {
    change_id: "chg-1",
    brief: "Show warehouse parcels arriving today.",
    attachments: [],
    architect_read_at: "2026-12-09T18:00:00Z",
    action: "none",
    delivery: { state: "sent", commit: "a".repeat(40) },
  };
  const readingHtml = renderToStaticMarkup(React.createElement(briefMod.BriefView, {
    brief: briefRecord,
    team: briefTeamReading,
    messages: [],
    disabled: false,
    sending: false,
    message: null,
    startingSaved: false,
    startSavedMessage: null,
    activeNote: null,
    sendingNote: false,
    onSend: () => {},
    onCorrect: () => {},
    onDraftNote: () => {},
    onCancelNote: () => {},
    onSendNote: () => {},
    onToggleChannel: () => {},
  }));
  assert.match(readingHtml, /<h1>Your request<\/h1>/);
  assert.equal(readingHtml.includes("Reading the brief"), false, "the shell announces the first read");
  assert.equal(readingHtml.includes("Mapping outcomes…"), false);

  const definingHtml = renderToStaticMarkup(React.createElement(briefMod.BriefView, {
    brief: briefRecord,
    team: {
      ...briefTeamReading,
      roles: [{ ...briefTeamReading.roles[0], activity: "Defining outcomes" }],
    },
    messages: [],
    disabled: false,
    sending: false,
    message: null,
    startingSaved: false,
    startSavedMessage: null,
    activeNote: null,
    sendingNote: false,
    onSend: () => {},
    onCorrect: () => {},
    onDraftNote: () => {},
    onCancelNote: () => {},
    onSendNote: () => {},
    onToggleChannel: () => {},
  }));
  assert.equal(definingHtml.includes("Architect · Defining outcomes"), false,
    "the Discover artifact does not copy the activity panel's status");
});

test("Walk reading keeps Agreement on the last flow and opens only the available design documents", () => {
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const React = uiRequire("react");
  const jsxRuntime = uiRequire("react/jsx-runtime");
  const { renderToStaticMarkup } = uiRequire("react-dom/server");
  const bundleModule = (entry, globals = {}) => {
    const built = buildSync({
      entryPoints: [path.join(dirname, entry)],
      bundle: true,
      format: "cjs",
      platform: "node",
      write: false,
      external: ["react", "react/jsx-runtime", "react-dom", "@radix-ui/*", "@xterm/*", "@goadesign/model-viewer"],
    });
    const module = { exports: {} };
    vm.runInNewContext(built.outputFiles[0].text, {
      module,
      exports: module.exports,
      URL,
      URLSearchParams,
      Intl,
      ...globals,
      require(name) {
        if (name === "react") return React;
        if (name === "react/jsx-runtime") return jsxRuntime;
        if (name === "@goadesign/model-viewer") {
          return { ModelViewer: React.forwardRef(() => React.createElement("div", { className: "mdl-viewer" })) };
        }
        return uiRequire(name);
      },
    });
    return module.exports;
  };

  const { WalkView } = bundleModule("src/features/walk/walk-view.tsx");
  const { WorkspaceStageBody } = bundleModule("src/workspace-stage-body.tsx");
  const storage = new Map();
  const mockWindow = {
    localStorage: {
      getItem: (key) => storage.has(key) ? storage.get(key) : null,
      setItem: (key, value) => storage.set(key, String(value)),
    },
  };
  const { SplitPane } = bundleModule("src/ui/split-pane.tsx", { window: mockWindow });

  const snapshot = {
    subject_kind: "proposal",
    change_id: "chg-orders",
    request_revision: "rev-1",
    compared_with: "none",
    refresh_state: "succeeded",
    stale: false,
    baseline_layout_dirty: false,
    head_verified: false,
    model_json: "",
    layout_json: "",
    agreed_predecessors: [],
    based_on: [],
    proposal_flow_keys: ["place_order"],
    new_service_code: [],
    changes: [],
    diagnostics: [],
    decisions: [],
    decision_removals: [],
    decision_answers: [],
    defects_to_recheck: [],
    skeptic_findings: [],
    skeptic_status: "reviewed",
    system_context_views: [],
    services_views: [],
    trace_ticks: [],
    areas: [],
    flows: [{
      key: "place_order",
      title: "Place an order",
      story: "Order checkout",
      complete: true,
      decisions: [],
      branches: [],
      examples: [],
      steps: [],
    }],
    pulse_pools: [],
    pulse_streams: [{
      key: "order_events",
      max_len: 100,
      unbounded: false,
      types: [],
      topics: { created: { type_name: "OrderCreated" } },
    }],
    service_contracts: [{
      service_key: "orders",
      container_key: "orders",
      title: "Orders",
      transports: ["grpc"],
      area_keys: [],
      owned_state: [],
      agents: [],
      agent_tools: [],
      clients: [],
      publishes: [],
      subscribes: [],
      dispatches: [],
      processes: [],
      types: [],
      methods: [{
        name: "create",
        doc_symbol: "orders.create",
        exposure_key: "orders.create.grpc",
        kind: "grpc",
        access: [],
        callers: [],
        errors: [],
        wire: {},
      }],
    }],
    design_docs: {
      has_modular_index: true,
      files: ["docs/design/index.md", "docs/design/orders.md", "docs/design/boundary/report.md"],
      service_docs: { orders: "docs/design/orders.md" },
      decision_docs: {},
      source_files: { "design/orders.go": "package design\n" },
      markdown_files: {
        "docs/design/index.md": [
          "# Orders system",
          "",
          "See [Order intake](orders.md#rules), [System boundary](boundary/report.md), and [Goa source](../../design/orders.go).",
          "",
          "<!-- highbay:generated summary -->",
          "Service @service:orders runs @flow:place_order via @method:orders.create and emits @event:order_events.created.",
          "<!-- /highbay:generated -->",
        ].join("\n"),
        "docs/design/orders.md": "# Orders\n\n## Rules\n",
        "docs/design/boundary/report.md": [
          "# System boundary",
          "",
          "Read [System overview](../index.md) alongside @service:orders.",
          "",
          "| Area | Fact | Source |",
          "| --- | --- | --- |",
          "| Payments | External gateway | Confirmed |",
        ].join("\n"),
      },
    },
  };

  const noop = () => {};
  const overviewAddress = { kind: "change", id: "chg-orders", proposal: { revision: "rev-1" } };
  const scopeHtml = renderToStaticMarkup(React.createElement(WalkView, {
    changeID: "chg-orders",
    revision: "rev-1",
    overviewAddress,
    position: { kind: "scope" },
    flows: snapshot.flows,
    snapshot,
    agreement: () => null,
    disabled: false,
    exportAgreed: async () => ({ ok: false, kind: "network", status: 0, message: "" }),
    onNavigate: noop,
  }));

  assert.ok(scopeHtml.includes('class="doc-paper"'), "Walk Scope & doc wraps rendered docs in .doc-paper");
  assert.ok(scopeHtml.includes('class="doc-derived"'), "Walk Scope & doc renders generated blocks with provenance");
  assert.ok(scopeHtml.includes('class="doc-chip"'), "Walk Scope & doc renders @symbol tokens as .doc-chip");
  assert.ok(scopeHtml.includes("Place an order"), "Walk Scope & doc resolves @flow:place_order title");
  assert.ok(scopeHtml.includes("orders.create"), "Walk Scope & doc resolves @method:orders.create");
  assert.ok(scopeHtml.includes("order_events.created"), "Walk Scope & doc resolves @event:order_events.created");
  assert.ok(scopeHtml.includes("file=docs%2Fdesign%2Forders.md&amp;section=rules"), "Walk Scope & doc resolves relative .md section links");
  assert.ok(scopeHtml.includes("file=docs%2Fdesign%2Fboundary%2Freport.md"), "Walk Scope & doc resolves relative boundary links");
  assert.ok(scopeHtml.includes("view=source&amp;file=design%2Forders.go"), "Walk Scope & doc resolves relative Goa source links");
  assert.ok(scopeHtml.includes("file=docs%2Fdesign%2Findex.md"), "Walk Scope & doc resolves ../index.md inside boundary report");
  assert.ok(scopeHtml.includes('class="message-table"'), "Walk Scope & doc formats boundary GFM tables");
  assert.equal(scopeHtml.includes("@service:orders"), false, "no raw @service token in Walk Scope & doc");
  assert.equal(scopeHtml.includes("@flow:place_order"), false, "no raw @flow token in Walk Scope & doc");
  assert.equal(scopeHtml.includes("](orders.md"), false, "no raw relative markdown link in Walk Scope & doc");
  assert.equal(scopeHtml.includes("](boundary/report.md)"), false, "no raw relative boundary link in Walk Scope & doc");
  assert.equal(scopeHtml.includes("highbay:generated"), false, "no raw generated comment marker in Walk Scope & doc");
  assert.ok(scopeHtml.includes('role="separator"'), "Walk Scope & doc renders accessible resizable splitter");
  assert.ok(scopeHtml.includes('aria-orientation="vertical"'), "Walk splitter declares vertical orientation");
  assert.ok(scopeHtml.includes('aria-valuenow="44"'), "Walk splitter starts at default 44% ratio");

  const renderWalk = (markdownFiles, position, agreement) => renderToStaticMarkup(React.createElement(WalkView, {
    changeID: "chg-orders",
    revision: "rev-1",
    overviewAddress,
    position,
    flows: snapshot.flows,
    snapshot: {
      ...snapshot,
      design_docs: {
        ...snapshot.design_docs,
        markdown_files: markdownFiles,
      },
    },
    agreement,
    disabled: false,
    exportAgreed: async () => ({ ok: false, kind: "network", status: 0, message: "" }),
    onNavigate: noop,
  }));
  const boundaryFile = "docs/design/boundary/report.md";
  const indexFile = "docs/design/index.md";
  const scope = { kind: "scope" };
  const flow = { kind: "flow", flowKey: "place_order" };
  const readings = snapshot.design_docs.markdown_files;
  const boundaryOnlyHtml = renderWalk({ [boundaryFile]: readings[boundaryFile] }, scope);
  assert.equal(boundaryOnlyHtml.includes('role="separator"'), false, "a lone report must not render a splitter");
  assert.ok(boundaryOnlyHtml.includes('data-single="true"'));
  assert.match(boundaryOnlyHtml, /See which services own the work/);
  const indexOnlyHtml = renderWalk({ [indexFile]: readings[indexFile] }, scope);
  assert.match(indexOnlyHtml, /Orders system/);
  assert.doesNotMatch(indexOnlyHtml, /class="walk-story"|role="separator"/, "an index-only bookmark has no empty boundary pane");
  const noDocs = renderWalk({}, scope);
  assert.match(noDocs, /This revision has no System boundary or Design doc/);
  assert.doesNotMatch(noDocs, /role="separator"/);

  const decision = (prominent) => React.createElement("button", { "data-agreement-prominent": prominent }, "Agree and build");
  const last = renderWalk(readings, flow, decision);
  assert.match(last, /data-agreement-prominent="true"/, "the final proposal flow owns the decision");
  assert.equal([...last.matchAll(/data-proposal-link="true"/g)].length, 2,
    "the final flow offers one System boundary link and one Design doc link");
  assert.equal([...renderWalk(readings, scope, decision).matchAll(/data-agreement-prominent="true"/g)].length, 1,
    "the current Scope bookmark retains one Agreement action");
  assert.doesNotMatch(renderWalk(readings, scope), /data-agreement-prominent/,
    "a read-only Scope bookmark offers no Agreement action");
  assert.doesNotMatch(renderWalk(readings, flow), /data-agreement-prominent/,
    "a read-only walk does not offer the decision");
  const indexOnlyFlow = renderWalk({ [indexFile]: readings[indexFile] }, flow, decision);
  assert.equal([...indexOnlyFlow.matchAll(/data-proposal-link="true"/g)].length, 1,
    "an index alone links straight to Design doc");
  assert.doesNotMatch(indexOnlyFlow, /walk=scope/);
  assert.doesNotMatch(renderWalk({}, flow, decision), /data-proposal-link="true"/,
    "a design with no documents has no reading links");

  // Sibling Proposal Overview boundary card also resolves @service and relative links via DesignMarkdown.
  const proposalStageProps = {
    projectName: "orders",
    address: { kind: "change", id: "chg-orders", proposal: { revision: "rev-1" } },
    workspace: {
      version: "v1",
      team: { team: "t", channel: "#c", chorus_status: "connected", max_parallel_builders: 1, saved_choices: {}, dismissed_notices: [], recent_messages: [], roles: [] },
      designing: [],
      merged: [],
      waiting: [],
      unreadable: [],
      ready_proposals: [],
      ready_agreements: [],
      waiting_agreements: [],
      preparing_agreements: [],
      set_aside_agreements: [],
      agreement_summaries: [],
      checkable_merges: [],
    },
    disconnected: false,
    disabled: false,
    buildBusy: false,
    showBuild: false,
    heading: undefined,
    buildTitle: "",
    buildAddress: { kind: "build" },
    buildVerdict: undefined,
    building: false,
    missingAgreementTitle: false,
    agreementRow: () => ({ id: "", title: "", address: { kind: "project" } }),
    included: [],
    waitingAgreements: [],
    preparingAgreements: [],
    setAsideAgreements: [],
    buildDetails: null,
    buildDesign: null,
    testFindings: null,
    testFindingsError: undefined,
    buildError: undefined,
    buildOutcome: undefined,
    buildRecovery: undefined,
    agreementPhase: undefined,
    mergedDesign: null,
    verdict: null,
    verdictError: null,
    verdictActionError: undefined,
    verdictPending: false,
    onSelectVerdictSetAside: noop,
    onMergeVerdict: noop,
    onCheckTargetAgain: noop,
    selected: {
      brief: { change_id: "chg-orders", brief: "Add order intake.", attachments: [], submitted_at: "2026-12-09T12:00:00Z", action: "none" },
      design: {
        revision: { change_id: "chg-orders", request_revision: "rev-1", design_kind: "system", summary: "Add orders.", earlier_answer_reviews: [], question_carries: [] },
        snapshot,
      },
    },
    subjectError: null,
    proposalError: null,
    proposalPending: false,
    questionDraft: { choice: "", words: "" },
    unsentAnswer: "",
    onDraftAnswer: noop,
    historyButton: null,
    exportAgreed: async () => ({ ok: false, kind: "network", status: 0, message: "" }),
    documentDrafts: { read: () => ({ markdown: "", write: noop }), status: () => ({ sending: false, accepted: false, error: null, retry: noop }), unsent: () => [], observe: noop, resume: noop, discard: noop },
    buildLaunchDraft: null,
    onChangeBuildLaunchChoice: noop,
    onChangeBuildLaunchPermissions: noop,
    onAgreeProposal: noop,
    onUpdateProposal: noop,
    waking: false,
    wakeMessage: null,
    startingSavedBrief: false,
    startSavedBriefMessage: null,
    savedServiceChoices: {},
    savedStrategyChoices: {},
    onChangeSavedService: noop,
    onChangeSavedStrategy: noop,
    onStartSavedBrief: noop,
    onSendBrief: noop,
    composer: null,
    adoption: {
      state: {
        baseline: { pending: null, error: null }, repair: { pending: null, error: null }, confirmedRepairKey: null,
        cleanup: { pending: null, error: null }, confirmedCleanupKey: null,
        evidence: null,
        diff: { open: false, kind: "repair", subjectID: null, candidateCommit: null, checkOpID: null, fileNames: null, files: [], source: null, loading: false, text: "", nextCursor: undefined, error: null, staleCandidate: false },
        storyReport: { open: false, runID: null, loading: false, run: null, error: null },
      },
      runBaseline: noop, openOutput: noop, closeEvidence: noop, loadMoreOutput: noop,
      isOutputOpen: () => false, openImportFile: noop, openImportPath: () => undefined,
      startTestRepair: noop, approveTestRepair: noop, discardTestRepair: noop, setRepairConfirmed: noop,
      startLegacyCleanup: noop, skipLegacyCleanup: noop, approveLegacyCleanup: noop, discardLegacyCleanup: noop, setCleanupConfirmed: noop,
      openCleanupStoryReport: noop, closeCleanupStoryReport: noop, openRepairDiff: noop, openCleanupDiff: noop,
      openDiffFile: noop, closeDiffFile: noop,
      loadMoreRepairDiff: noop, reloadRepairDiff: noop, closeRepairDiff: noop, resetSession: noop,
    },
    serviceTitles: new Map(),
    singleServiceKey: undefined,
    agents: { state: { open: false, tab: "channel", options: null, optionsChecked: true, refreshingOptions: false, optionsError: null }, openChannel: noop, openTerminal: noop, toggleChannel: noop, toggleTerminal: noop, replyToMessage: noop, askArchitect: noop, refreshOptions: noop },
    companion: { state: { designNote: null, sentProposalRequest: null, sendingDesignNote: false, editablePath: undefined, designUpdatePending: false, savingLayout: false, layoutError: null }, openDesignNote: noop, draftDesignNote: noop, closeDesignNote: noop, sendDesignNote: noop, openLiveTrial: noop, copyEditablePath: noop, requestDesignAction: noop, diagramLayoutDraft: undefined, changeDiagramLayout: noop, saveDiagramLayout: noop },
    onNavigate: noop,
    onRefresh: noop,
    onRender: noop,
    onUpdateBuild: noop,
  };
  const stageHtml = renderToStaticMarkup(React.createElement(WorkspaceStageBody, proposalStageProps));
  assert.ok(stageHtml.includes('class="doc-chip"'), "Proposal Overview boundary resolves @service chip");
  assert.ok(stageHtml.includes("file=docs%2Fdesign%2Findex.md"), "Proposal Overview boundary resolves relative ../index.md link");
  assert.equal(stageHtml.includes("@service:orders"), false, "Proposal Overview boundary leaves no raw @service token");
  assert.equal(stageHtml.includes("](../index.md)"), false, "Proposal Overview boundary leaves no raw relative link");

  // Every link from a saved proposal opens the same saved revision. Without the
  // flag a link opens the live revision instead, which can show an unsent edit
  // or follow a newer proposal, so a check's section would no longer match.
  const changeLinks = (html) => [...html.matchAll(/href="(\/views\?change=chg-orders[^"]*)"/g)].map((match) => match[1]);
  const liveLinks = changeLinks(stageHtml);
  assert.ok(liveLinks.some((href) => href.includes("view=document&amp;file=")), "the boundary card links a document");
  assert.ok(liveLinks.some((href) => href.endsWith("view=architecture")), "the proposal links its design tabs");
  assert.deepEqual(liveLinks.filter((href) => href.includes("version=saved")), [], "the live proposal links the live revision");
  const savedLinks = changeLinks(renderToStaticMarkup(React.createElement(WorkspaceStageBody, {
    ...proposalStageProps, address: { kind: "change", id: "chg-orders", proposal: { revision: "rev-1", saved: true } },
  })));
  assert.deepEqual(savedLinks.filter((href) => !href.includes("&amp;version=saved")), [],
    "every link from a saved proposal keeps its saved revision");
  assert.ok(savedLinks.length >= liveLinks.length, savedLinks.join("\n"));

  const renderAgreementWalk = (agreement, saved, position = flow, affectedFlows = snapshot.proposal_flow_keys) => renderToStaticMarkup(React.createElement(WorkspaceStageBody, {
    ...proposalStageProps,
    address: { kind: "change", id: "chg-orders", proposal: { revision: "rev-1", saved, walk: position } },
    selected: {
      ...proposalStageProps.selected,
      card: { change_id: "chg-orders", request_revision: "rev-1", status: "needs_confirmation" },
      design: { ...proposalStageProps.selected.design, snapshot: { ...snapshot, agreement, proposal_flow_keys: affectedFlows } },
    },
  }));
  const eligible = renderAgreementWalk({ state: "ready", blockers: [] }, undefined);
  assert.match(eligible, /data-primary-action="true"[^>]*>Agree and build<\/button>/,
    "the existing Agreement action is primary on the current proposal's last flow");
  const pendingChange = renderAgreementWalk({ state: "blocked", blockers: [{ kind: "pending_design_updates" }] }, undefined);
  assert.match(pendingChange, /Available when the Architect finishes your design update\./);
  assert.match(pendingChange, /<button[^>]*disabled[^>]*>Agree and build<\/button>/,
    "the last flow preserves the existing pending-update decision");
  assert.doesNotMatch(renderAgreementWalk({ state: "ready", blockers: [] }, true), /Agree and build/,
    "bookmarking a revision keeps its Walk read-only");
  const scopeWithoutFlows = renderAgreementWalk({ state: "ready", blockers: [] }, undefined, scope, []);
  assert.equal([...scopeWithoutFlows.matchAll(/data-primary-action="true"[^>]*>Agree and build<\/button>/g)].length, 1,
    "a current Scope bookmark offers the Agreement once even when the proposal affects no flows");
  assert.doesNotMatch(renderAgreementWalk({ state: "ready", blockers: [] }, true, scope, []), /Agree and build/,
    "opening the same Scope as a saved revision is read-only");
  const scopeWithPendingEdit = renderAgreementWalk({ state: "blocked", blockers: [{ kind: "pending_design_updates" }] }, undefined, scope, []);
  assert.match(scopeWithPendingEdit, /<button[^>]*disabled[^>]*>Agree and build<\/button>/,
    "the Scope bookmark reports the same pending Design update as the final flow");

  // SplitPane restores and clamps persisted localStorage ratios cleanly.
  storage.set("highbay:test-split", "0.62");
  const savedSplitHtml = renderToStaticMarkup(React.createElement(SplitPane, {
    storageKey: "highbay:test-split",
    label: "Resize panes",
    primary: React.createElement("div", null, "Left"),
    secondary: React.createElement("div", null, "Right"),
  }));
  assert.ok(savedSplitHtml.includes('aria-valuenow="62"'));

  storage.set("highbay:test-split", "0.95");
  const clampedHighHtml = renderToStaticMarkup(React.createElement(SplitPane, {
    storageKey: "highbay:test-split",
    label: "Resize panes",
    primary: React.createElement("div", null, "Left"),
    secondary: React.createElement("div", null, "Right"),
  }));
  assert.ok(clampedHighHtml.includes('aria-valuenow="76"'));

  storage.set("highbay:test-split", "not-a-number");
  const fallbackSplitHtml = renderToStaticMarkup(React.createElement(SplitPane, {
    storageKey: "highbay:test-split",
    label: "Resize panes",
    primary: React.createElement("div", null, "Left"),
    secondary: React.createElement("div", null, "Right"),
  }));
  assert.ok(fallbackSplitHtml.includes('aria-valuenow="44"'));
});
test("DDD diagram cards show full service, relationship, stream, pool, outside, and person details plus maximize control", () => {
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const React = uiRequire("react");
  const jsxRuntime = uiRequire("react/jsx-runtime");
  const { renderToStaticMarkup } = uiRequire("react-dom/server");
  const built = buildSync({
    entryPoints: [path.join(dirname, "src/ui/design-diagram.tsx")],
    bundle: true,
    format: "cjs",
    platform: "node",
    write: false,
    external: ["react", "react/jsx-runtime", "react-dom", "@radix-ui/*", "@xterm/*", "@goadesign/model-viewer"],
  });
  const mod = { exports: {} };
  vm.runInNewContext(built.outputFiles[0].text, {
    module: mod,
    exports: mod.exports,
    URL,
    URLSearchParams,
    require(name) {
      if (name === "react") return React;
      if (name === "react/jsx-runtime") return jsxRuntime;
      if (name === "@goadesign/model-viewer") {
        return { ModelViewer: React.forwardRef(() => React.createElement("div", { className: "mdl-viewer" })) };
      }
      return uiRequire(name);
    },
  });
  const { DesignDiagram } = mod.exports;

  const modelJSON = JSON.stringify({
    model: {
      people: [{
        id: "p1", key: "shopper", name: "Shopper", description: "Places orders.", tags: "Element,Person",
        relationships: [{ id: "r-shopper", key: "shopper/orders", sourceId: "p1", destinationId: "c1", description: "Submits checkout requests", technology: "HTTPS", tags: "Relationship" }],
      }],
      softwareSystems: [
        {
          id: "s1", key: "commerce", name: "Commerce", tags: "Element,Software System",
          containers: [
            {
              id: "c1", key: "orders", name: "Orders", description: "Accepts customer orders.", technology: "Go, Goa v3", tags: "Element,Container",
              relationships: [
                { id: "r1", key: "orders/billing", sourceId: "c1", destinationId: "c2", description: "Authorizes payment", technology: "gRPC", tags: "Relationship" },
                { id: "r2", key: "orders/order_events", sourceId: "c1", destinationId: "c3", description: "Publishes order lifecycle events", technology: "Pulse", tags: "Relationship,Async" },
                { id: "r4", key: "orders/settlement_jobs", sourceId: "c1", destinationId: "c4", description: "Dispatches nightly settlement jobs", technology: "Pulse", tags: "Relationship,Async" },
              ],
            },
            {
              id: "c2", key: "billing", name: "Billing", description: "Captures card payments.", technology: "Go, Goa v3", tags: "Element,Container",
              relationships: [
                { id: "r3", key: "billing/payments", sourceId: "c2", destinationId: "ext1", description: "Charges customer cards", technology: "HTTPS", tags: "Relationship" },
              ],
            },
            { id: "c3", key: "order_events", name: "order_events", description: "Order lifecycle stream.", tags: "Element,Container,Event stream" },
            { id: "c4", key: "settlement_jobs", name: "settlement_jobs", description: "Nightly settlement jobs.", tags: "Element,Container,State store" },
          ],
        },
        { id: "ext1", key: "payments", name: "Payments", description: "External payment processor.", tags: "Element,Software System,External" },
      ],
    },
    views: {
      containerViews: [{
        key: "services",
        elements: [{ id: "p1" }, { id: "c1" }, { id: "c2" }, { id: "c3" }, { id: "c4" }, { id: "ext1" }],
        relationships: [{ id: "r-shopper" }, { id: "r1" }, { id: "r2" }, { id: "r3" }, { id: "r4" }],
      }],
    },
  });

  const extraMethods = Array.from({ length: 7 }, (_, i) => ({
    name: `op_${i + 1}`,
    doc_symbol: `orders.op_${i + 1}`,
    exposure_key: `orders.op_${i + 1}.grpc`,
    kind: i === 0 ? "http" : "grpc",
    description: `Handles step ${i + 1}.`,
    access: [],
    callers: i === 0 ? [{ caller_key: "shopper", relationship_key: "shopper/orders" }] : [],
    errors: [],
    wire: { request_fields: [], responses: [] },
  }));

  const snapshot = {
    subject_kind: "proposal",
    change_id: "chg-orders",
    request_revision: "rev-1",
    model_json: modelJSON,
    areas: [{ key: "area-orders", title: "Order intake", story: "Order checkout", container_key: "orders", owned_state: [] }],
    changes: [{
      kind: "service", key: "orders", change: "changed", title: "Orders",
      after: "Captures split shipments per warehouse.",
    }],
    flows: [{
      key: "place_order",
      title: "Place an order",
      story: "Order checkout",
      diagram_view_key: "seq-place-order",
      complete: true,
      decisions: [],
      branches: [],
      examples: [],
      steps: [
        { key: "s-start", kind: "trigger", summary: "Shopper submits checkout", actor_key: "shopper", area_key: "area-orders", after: [], assumptions: [], calls: [], publishes: [], dispatches: [], processes: [], is_outcome: false, requires_confirmation: false },
        { key: "s-auth", kind: "happens", summary: "Authorize payment", area_key: "area-orders", after: ["s-start"], assumptions: [], calls: [{ service_key: "billing", operation: "authorize" }], publishes: [{ stream_key: "order_events", topic: "order.created" }], dispatches: [], processes: [], is_outcome: false, requires_confirmation: false },
      ],
    }, {
      key: "resolve_short_payment",
      title: "Resolve short payment",
      story: "Order checkout",
      diagram_view_key: "seq-resolve-short",
      complete: true,
      decisions: [],
      branches: [],
      examples: [],
      steps: [
        { key: "r-start", kind: "trigger", summary: "Billing flags short payment", actor_key: "billing", after: [], assumptions: [], calls: [], publishes: [], dispatches: [], processes: [], is_outcome: false, requires_confirmation: false },
        { key: "r-confirm", kind: "happens", summary: "Shopper confirms replacement card", actor_key: "shopper", after: ["r-start"], assumptions: [], calls: [], publishes: [], dispatches: [], processes: [], is_outcome: true, requires_confirmation: false },
      ],
    }],
    trace_ticks: [{
      flow_key: "place_order",
      tick_index: 1,
      steps: [{ step_key: "s-auth", area_key: "area-orders", container_key: "orders", c4_edge_keys: ["orders/billing", "billing/payments"] }],
    }],
    pulse_streams: [{
      key: "order_events",
      description: "Announces order changes.",
      max_len: 1000,
      unbounded: false,
      types: [],
      topics: { "order.created": { type_name: "OrderCreated", description: "Emitted on accepted orders." } },
    }],
    pulse_pools: [{
      key: "settlement_jobs",
      description: "Settles captured charges.",
      max_queued_jobs: 500,
      types: [],
      jobs: { settle_batch: { type_name: "SettleBatch", description: "Settles one batch." } },
    }],
    design_docs: {
      has_modular_index: true,
      files: ["docs/design/orders.md"],
      service_docs: { orders: "docs/design/orders.md" },
      decision_docs: {},
      refs: [],
      markdown_files: { "docs/design/orders.md": "# Orders\n" },
      source_files: {},
    },
    service_contracts: [
      {
        service_key: "orders",
        container_key: "orders",
        title: "Orders",
        description: "Accepts customer orders.",
        transports: ["http", "grpc"],
        area_keys: ["area-orders"],
        owned_state: ["Customer orders", "Line items"],
        methods: extraMethods,
        types: [],
        agents: [{ agent_id: "order_advisor", max_tool_calls: 6, max_execution_seconds: 30, max_recovery_turns: 2 }],
        agent_tools: [{ id: "t1", name: "lookup_order", toolset: "orders", description: "Looks up an order.", args_schema: "{}", return_schema: "{}", requires_confirmation: false, bounded_result: true }],
        publishes: [{ stream_key: "order_events", topic: "order.created" }],
        subscribes: [],
        dispatches: [{ pool_key: "settlement_jobs", job_type: "settle_batch" }],
        processes: [],
        clients: [
          { caller_service: "orders", target_key: "billing", kind: "grpc", package_name: "billing", doc_symbol: "orders->billing", operations: ["authorize"] },
          { caller_service: "orders", target_key: "order_events", kind: "pulse_stream", package_name: "order_events", doc_symbol: "orders->order_events", operations: ["order.created"] },
          { caller_service: "orders", target_key: "settlement_jobs", kind: "pulse_pool", package_name: "settlement_jobs", doc_symbol: "orders->settlement_jobs", operations: ["settle_batch"] },
        ],
      },
      {
        service_key: "billing",
        container_key: "billing",
        title: "Billing",
        description: "Captures card payments.",
        transports: ["grpc"],
        area_keys: [],
        owned_state: ["Authorizations"],
        methods: [{
          name: "authorize",
          doc_symbol: "billing.authorize",
          exposure_key: "billing.authorize.grpc",
          kind: "grpc",
          description: "Reserves payment amount.",
          access: [],
          callers: [{ caller_key: "orders", service_key: "orders", relationship_key: "orders/billing" }],
          errors: [],
          wire: { request_fields: [], responses: [] },
        }],
        types: [],
        agents: [],
        agent_tools: [],
        publishes: [],
        subscribes: [{ stream_key: "order_events", topic: "order.created" }],
        dispatches: [],
        processes: [{ pool_key: "settlement_jobs", job_type: "settle_batch" }],
        clients: [
          { caller_service: "billing", target_key: "payments", kind: "external", package_name: "payments", doc_symbol: "billing->payments", operations: ["Authorize", "Capture"] },
        ],
      },
    ],
  };

  const renderFor = (selectedKey, extra = {}) => renderToStaticMarkup(React.createElement(DesignDiagram, {
    scope: "Architecture · Services",
    snapshot,
    viewKey: "services",
    showSource: true,
    selection: { key: selectedKey, onChange: () => {} },
    address: (position) => ({ kind: "change", id: "chg-orders", proposal: { revision: "rev-1", design: position } }),
    onNavigate: () => {},
    onAskSelection: () => {},
    ...extra,
  }));

  // 1. Service card: In this proposal, Owns, Methods (badges + descriptions + clickable all-N link), Called by, Calls, Events, Jobs, Agents, Flows + Maximize.
  const ordersHtml = renderFor("orders");
  assert.ok(ordersHtml.includes("aria-label=\"Maximize diagram\""), "Diagram header renders Maximize control");
  assert.ok(ordersHtml.includes("In this proposal") && ordersHtml.includes("Captures split shipments per warehouse."));
  assert.ok(ordersHtml.includes("<h4>Owns</h4>") && ordersHtml.includes("Customer orders, Line items"));
  assert.ok(ordersHtml.includes("<h4>Methods</h4>") && ordersHtml.includes("HTTP") && ordersHtml.includes("Handles step 1."));
  assert.ok(ordersHtml.includes("All 7 methods in Contracts"), "overflow methods link to Contracts");
  assert.ok(ordersHtml.includes("<h4>Called by</h4>") && ordersHtml.includes("Shopper"));
  assert.ok(ordersHtml.includes("<h4>Calls</h4>") && ordersHtml.includes("billing") && ordersHtml.includes("authorize"));
  assert.ok(ordersHtml.includes("<h4>Events</h4>") && ordersHtml.includes("order_events/order.created"));
  assert.ok(ordersHtml.includes("<h4>Jobs</h4>") && ordersHtml.includes("settlement_jobs/settle_batch"));
  assert.ok(ordersHtml.includes("<h4>Agents</h4>") && ordersHtml.includes("order_advisor") && ordersHtml.includes("1 tool"));
  assert.ok(ordersHtml.includes("<h4>Flows</h4>") && ordersHtml.includes("Place an order") && ordersHtml.includes(">Trace<"));

  // 2. Service-to-service relationship card: Calls (method + badge + desc), Flow steps that use it, Open in Contracts.
  const relHtml = renderFor("orders/billing");
  assert.ok(relHtml.includes("Orders → Billing"));
  assert.ok(relHtml.includes("<h4>Calls</h4>") && relHtml.includes("<code>authorize</code>") && relHtml.includes("Reserves payment amount."));
  assert.ok(relHtml.includes("<h4>Flow steps that use it</h4>") && relHtml.includes("Step 2. Authorize payment"));
  assert.ok(relHtml.includes("Open in Contracts"));

  // 3. External relationship card: client operations + flow steps.
  const extRelHtml = renderFor("billing/payments");
  assert.ok(extRelHtml.includes("<h4>Calls</h4>") && extRelHtml.includes("<code>Authorize</code>") && extRelHtml.includes("<code>Capture</code>"));
  assert.ok(extRelHtml.includes("<h4>Flow steps that use it</h4>"));

  // 4. Event stream card: Topics + Publisher and subscriber + Open in Contracts.
  const streamHtml = renderFor("order_events");
  assert.ok(streamHtml.includes("<h4>Topics</h4>") && streamHtml.includes("OrderCreated"));
  assert.ok(streamHtml.includes("Publisher and subscriber") && streamHtml.includes("orders") && streamHtml.includes("billing"));
  assert.ok(streamHtml.includes("service=stream%3Aorder_events"));

  // 5. Job pool card: Jobs + Dispatcher and worker + Open in Contracts.
  const poolHtml = renderFor("settlement_jobs");
  assert.ok(poolHtml.includes("<h4>Jobs</h4>") && poolHtml.includes("SettleBatch"));
  assert.ok(poolHtml.includes("Dispatcher and worker") && poolHtml.includes("orders") && poolHtml.includes("billing"));
  assert.ok(poolHtml.includes("service=pool%3Asettlement_jobs"));

  // 6. Outside system card: How flows use it.
  const outsideHtml = renderFor("payments");
  assert.ok(outsideHtml.includes("<h4>How flows use it</h4>") && outsideHtml.includes("billing") && outsideHtml.includes("Authorize"));

  // 7. Person card: Starts flows (only triggered/started flows) + Reaches + non-starting Flows.
  const personHtml = renderFor("shopper");
  const startsSection = personHtml.slice(personHtml.indexOf("<h4>Starts flows</h4>"), personHtml.indexOf("<h4>Reaches</h4>"));
  const laterFlowsSection = personHtml.slice(personHtml.indexOf("<h4>Flows</h4>"));
  assert.ok(startsSection.includes("Place an order"), "triggered flow appears under Starts flows");
  assert.equal(startsSection.includes("Resolve short payment"), false, "later-step flow must not appear under Starts flows");
  assert.ok(laterFlowsSection.includes("Resolve short payment"), "later-step participation appears under Flows");
  assert.ok(personHtml.includes("<h4>Reaches</h4>") && personHtml.includes("orders"));

  // 7b. Async relationship cards retain authored Events/Jobs & action even when
  // production-shaped pulse_stream/pulse_pool client packages are also present.
  const asyncRelHtml = renderFor("orders/order_events");
  assert.ok(asyncRelHtml.includes("Orders → order_events"), "async relationship card names endpoints");
  assert.ok(asyncRelHtml.includes("<h4>Events</h4>") && asyncRelHtml.includes("Publishes") && asyncRelHtml.includes("order_events/order.created"),
    "async stream relationship card retains Events and Publishes over flattened pulse_stream client");
  assert.equal(asyncRelHtml.includes("<h4>Calls</h4>"), false, "stream relationship card must not fall back to generic Calls");

  const poolRelHtml = renderFor("orders/settlement_jobs");
  assert.ok(poolRelHtml.includes("Orders → settlement_jobs"), "pool relationship card names endpoints");
  assert.ok(poolRelHtml.includes("<h4>Jobs</h4>") && poolRelHtml.includes("Dispatches") && poolRelHtml.includes("settlement_jobs/settle_batch"),
    "async pool relationship card retains Jobs and Dispatches over flattened pulse_pool client");
  assert.equal(poolRelHtml.includes("<h4>Calls</h4>"), false, "pool relationship card must not fall back to generic Calls");

  // 8. Embedded diagram also exposes Maximize button, and sequence presentation sets data attribute.
  const embeddedSeqHtml = renderFor("orders", { embedded: true, presentation: "sequence" });
  assert.ok(embeddedSeqHtml.includes('class="ui-diagram-expand"') && embeddedSeqHtml.includes('aria-label="Maximize diagram"'));
  assert.ok(embeddedSeqHtml.includes('data-diagram-presentation="sequence"'));

  // 9. computeCenteredZoomLayout pins oversized sequences to the top edge before manual pan while centering short sequences.
  const tallSeq = mod.exports.computeCenteredZoomLayout({
    box: { x: 20, y: 10, width: 700, height: 1800 },
    width: 1000,
    height: 600,
    curScale: 0.72,
    curTx: 136,
    curTy: 28.8,
    curScrollLeft: 0,
    curScrollTop: 0,
    factor: 1.25,
    hasPanned: false,
    sequence: true,
  });
  assert.ok(tallSeq !== undefined, "tall sequence zoom returns a layout");
  assert.equal(Math.round(tallSeq.scale * 100), 90);
  assert.equal(tallSeq.scrollY, true, "oversized sequence activates vertical scroll");
  assert.equal(tallSeq.scrollTop, 0, "oversized sequence starts pinned at top scroll position");
  const expectedTallTop = 36 - 10 * tallSeq.scale;
  assert.ok(Math.abs(tallSeq.ty - expectedTallTop) < 0.01,
    `oversized sequence must keep first row pinned at top padding (${expectedTallTop}), got ${tallSeq.ty}`);
  const expectedTallCenterX = 1000 / 2 - (20 + 700 / 2) * tallSeq.scale;
  assert.ok(Math.abs(tallSeq.tx - expectedTallCenterX) < 0.01, "oversized sequence remains horizontally centered");

  const shortSeq = mod.exports.computeCenteredZoomLayout({
    box: { x: 20, y: 10, width: 500, height: 240 },
    width: 1000,
    height: 600,
    curScale: 1,
    curTx: 230,
    curTy: 170,
    curScrollLeft: 0,
    curScrollTop: 0,
    factor: 1.25,
    hasPanned: false,
    sequence: true,
  });
  assert.ok(shortSeq !== undefined, "short sequence zoom returns a layout");
  assert.equal(shortSeq.scrollY, false, "short sequence stays within frame height");
  assert.equal(shortSeq.scrollTop, 0);
  const expectedShortCenterY = 600 / 2 - (10 + 240 / 2) * shortSeq.scale;
  assert.ok(Math.abs(shortSeq.ty - expectedShortCenterY) < 0.01,
    `short sequence must stay vertically centered (${expectedShortCenterY}), got ${shortSeq.ty}`);
});

test("Top-bar Discover/Design/Build/Validate links replace Inspect and Goa source scrolls matches into upper viewport", () => {
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const React = uiRequire("react");
  const jsxRuntime = uiRequire("react/jsx-runtime");
  const { renderToStaticMarkup } = uiRequire("react-dom/server");
  const bundleModule = (entry) => {
    const built = buildSync({
      entryPoints: [path.join(dirname, entry)],
      bundle: true,
      format: "cjs",
      platform: "node",
      write: false,
      external: ["react", "react/jsx-runtime", "react-dom", "@radix-ui/*", "@xterm/*", "@goadesign/model-viewer"],
    });
    const mod = { exports: {} };
    vm.runInNewContext(built.outputFiles[0].text, {
      module: mod,
      exports: mod.exports,
      URL,
      URLSearchParams,
      require(name) {
        if (name === "react") return React;
        if (name === "react/jsx-runtime") return jsxRuntime;
        if (name === "@goadesign/model-viewer") {
          return { ModelViewer: React.forwardRef(() => React.createElement("div", { className: "mdl-viewer" })) };
        }
        return uiRequire(name);
      },
    });
    return mod.exports;
  };

  // 1. ?change=<id>&stage=discover round-trips cleanly and overrides Build / Design stages.
  const plain = (value) => JSON.parse(JSON.stringify(value));
  const { addressFromURL, workspaceURL } = bundleModule("src/domain/journey.ts");
  const discoverAddr = { kind: "change", id: "chg-orders", discover: true };
  assert.equal(workspaceURL(discoverAddr), "/views?change=chg-orders&stage=discover");
  assert.deepEqual(plain(addressFromURL("?change=chg-orders&stage=discover")), discoverAddr);

  const { showsOpenBuild, stageScrollKey, workspaceStageAddressesFor, workspaceStageFor } = bundleModule("src/workspace-route.ts");
  const openBuild = {
    change_id: "chg-orders",
    request_revision: "rev-2",
    target_progress: {
      target: { id: "tgt-1", agreements: [{ change_id: "chg-orders", request_revision: "rev-2" }] },
      verification: { latest_attempt: { run_id: "run-9", state: "passed" } },
    },
  };
  assert.equal(showsOpenBuild(discoverAddr, openBuild), false, "revisiting Discover must not stay stuck on Build");
  assert.equal(workspaceStageFor(discoverAddr, {
    showBuild: false, hasSelectedDesign: true, projectHasChanges: true,
  }), "Discover");
  assert.equal(stageScrollKey(discoverAddr, "Discover", false), "discover:chg-orders");

  // 2. Stage links expose only reachable stages and jump directly between them.
  const buildLinks = workspaceStageAddressesFor({ kind: "change", id: "chg-orders" }, {
    showBuild: true,
    openBuild,
    waiting: [],
    selectedDesignRevision: "rev-2",
    verdict: null,
    buildAddress: { kind: "change", id: "chg-orders" },
    buildVerdict: { kind: "verdict", id: "chg-orders", runID: "run-9" },
  });
  assert.deepEqual(plain(buildLinks.Discover), { kind: "change", id: "chg-orders", discover: true });
  assert.deepEqual(plain(buildLinks.Design), {
    kind: "change", id: "chg-orders", proposal: { revision: "rev-2", saved: true, design: { kind: "overview" } },
  });
  assert.deepEqual(plain(buildLinks.Build), { kind: "change", id: "chg-orders" });
  assert.deepEqual(plain(buildLinks.Validate), { kind: "verdict", id: "chg-orders", runID: "run-9" });

  // Multi-agreement build entered via non-primary member keeps Discover & Design on that member while Build/Validate stay on the aggregate.
  const multiBuild = {
    change_id: "chg-receipts",
    request_revision: "rev-2",
    target_progress: {
      target: {
        id: "tgt-2",
        agreements: [
          { change_id: "chg-orders", request_revision: "rev-1" },
          { change_id: "chg-receipts", request_revision: "rev-2" },
        ],
      },
      verification: { latest_attempt: { run_id: "run-12", state: "passed" } },
    },
  };
  const multiMemberLinks = workspaceStageAddressesFor({ kind: "change", id: "chg-orders" }, {
    showBuild: true,
    openBuild: multiBuild,
    waiting: [],
    selectedDesignRevision: undefined,
    verdict: null,
    buildAddress: { kind: "build" },
    buildVerdict: { kind: "verdict", id: "chg-receipts", runID: "run-12" },
  });
  assert.deepEqual(plain(multiMemberLinks.Discover), { kind: "change", id: "chg-orders", discover: true });
  assert.deepEqual(plain(multiMemberLinks.Design), {
    kind: "change", id: "chg-orders", proposal: { revision: "rev-1", saved: true, design: { kind: "overview" } },
  }, "Design link in a multi-agreement build must follow the explicitly selected member rather than the latest agreement");
  assert.deepEqual(plain(multiMemberLinks.Build), { kind: "build" });
  assert.deepEqual(plain(multiMemberLinks.Validate), { kind: "verdict", id: "chg-receipts", runID: "run-12" });

  // Before a build or verdict exists, only Discover and Design are clickable.
  const designOnlyLinks = workspaceStageAddressesFor({ kind: "change", id: "chg-orders", proposal: { revision: "rev-1" } }, {
    showBuild: false,
    openBuild: undefined,
    waiting: [],
    selectedDesignRevision: "rev-1",
    verdict: null,
    buildAddress: { kind: "build" },
  });
  assert.deepEqual(plain(designOnlyLinks.Discover), { kind: "change", id: "chg-orders", discover: true });
  assert.deepEqual(plain(designOnlyLinks.Design), { kind: "change", id: "chg-orders", proposal: { revision: "rev-1" } });
  assert.equal(designOnlyLinks.Build, undefined);
  assert.equal(designOnlyLinks.Validate, undefined);

  // 3. WorkspaceBar stays invariant (no Inspect link, no stage stepper drift),
  //    and ChangeHeader renders clickable Discover/Design/Build/Validate links below it.
  const { ChangeHeader, WorkspaceBar } = bundleModule("src/ui/workspace-bar.tsx");
  const barHtml = renderToStaticMarkup(React.createElement(WorkspaceBar, {
    project: "Commerce",
    subject: "Add checkout",
    reviewCount: 0,
    statusUnknown: false,
    disconnected: false,
    address: { kind: "change", id: "chg-orders" },
    showAgents: false,
    agentsOpen: false,
    onAgents: () => {},
    onNavigate: () => {},
    onNewChange: () => {},
    onSupport: () => {},
    onReference: () => {},
  }));
  assert.ok(!barHtml.includes(">Inspect<"), "top bar no longer renders the separate Inspect link");
  assert.ok(!barHtml.includes('class="workspace-journey"'), "top bar moves the stage stepper into ChangeHeader");

  const headerHtml = renderToStaticMarkup(React.createElement(ChangeHeader, {
    stage: "Build",
    stageAddresses: buildLinks,
    onNavigate: () => {},
  }));
  assert.ok(headerHtml.includes('href="/views?change=chg-orders&amp;stage=discover"'), "Discover stage is clickable");
  assert.ok(headerHtml.includes('href="/views?change=chg-orders&amp;revision=rev-2&amp;version=saved&amp;view=overview"'), "Design stage is clickable");
  assert.ok(headerHtml.includes('href="/views?change=chg-orders"'), "Build stage is clickable");
  assert.ok(headerHtml.includes('href="/views?change=chg-orders&amp;verdict=run-9"'), "Validate stage is clickable");
  assert.ok(headerHtml.includes('data-current="true"') && headerHtml.includes('aria-current="step"'), "current stage keeps semantic current markers");

  const mergedHeaderHtml = renderToStaticMarkup(React.createElement(ChangeHeader, {
    stage: "Validate",
    stageAddresses: { Validate: { kind: "verdict", id: "chg-orders", runID: "run-9" } },
    merged: true,
    onNavigate: () => {},
  }));
  assert.ok(mergedHeaderHtml.includes('data-done="true"') && !mergedHeaderHtml.includes(">Merged<"),
    "merged ChangeHeader checks off Validate without duplicating the global bar Merged badge");

  // Unreachable stages render as inert text rather than links.
  const designHeaderHtml = renderToStaticMarkup(React.createElement(ChangeHeader, {
    stage: "Design",
    stageAddresses: designOnlyLinks,
    onNavigate: () => {},
  }));
  assert.ok(designHeaderHtml.includes("<li>Build</li>") && designHeaderHtml.includes("<li>Validate</li>"),
    "unreachable future stages stay non-clickable text");

  // 4. Goa source scroll places jumped lines near the upper quarter of the code pane, not the bottom edge.
  const { scrollSourceLineIntoUpperView } = bundleModule("src/features/inspect/source-view.tsx");
  const container = {
    scrollTop: 0,
    scrollLeft: 0,
    scrollHeight: 2400,
    clientHeight: 500,
    scrollWidth: 1400,
    clientWidth: 600,
    getBoundingClientRect: () => ({ top: 100, left: 40, right: 640, bottom: 600, width: 600, height: 500 }),
  };
  const line = {
    getBoundingClientRect: () => ({ top: 900, left: 40, right: 640, bottom: 922, width: 600, height: 22 }),
    scrollIntoView: () => { throw new Error("should scroll container directly rather than nearest"); },
  };
  const token = {
    getBoundingClientRect: () => ({ top: 900, left: 820, right: 900, bottom: 922, width: 80, height: 22 }),
  };
  scrollSourceLineIntoUpperView(container, line, token);
  // Line starts 800px below container top; upper-quarter inset (22% of 500 = 110px) scrolls to 690px.
  assert.equal(container.scrollTop, 690, "jumped source line should sit ~22% down from the top of the code pane");
  assert.ok(container.scrollLeft >= 600, "off-screen selected token should scroll horizontally into view");
});

test("live agent work follows single precedence and scopes observed and reported status to active changes", () => {
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const React = uiRequire("react");
  const jsxRuntime = uiRequire("react/jsx-runtime");
  const { renderToStaticMarkup } = uiRequire("react-dom/server");
  const bundleModule = (entry) => {
    const built = buildSync({
      entryPoints: [path.join(dirname, entry)],
      bundle: true,
      format: "cjs",
      platform: "node",
      write: false,
      external: ["react", "react/jsx-runtime", "react-dom", "@radix-ui/*", "@xterm/*", "@goadesign/model-viewer"],
    });
    const mod = { exports: {} };
    vm.runInNewContext(built.outputFiles[0].text, {
      module: mod,
      exports: mod.exports,
      URL,
      URLSearchParams,
      require(name) {
        if (name === "react") return React;
        if (name === "react/jsx-runtime") return jsxRuntime;
        if (name === "@goadesign/model-viewer") {
          return { ModelViewer: React.forwardRef(() => React.createElement("div", { className: "mdl-viewer" })) };
        }
        return uiRequire(name);
      },
    });
    return mod.exports;
  };

  const { formatRelativeTime, roleMatchesChangeScope } = bundleModule("src/domain/roles.ts");
  const baseMs = Date.parse("2026-12-09T12:00:00Z");
  assert.equal(formatRelativeTime(baseMs, baseMs + 14_000), "just now");
  assert.equal(formatRelativeTime(baseMs, baseMs + 124_000), "2 min ago");
  assert.equal(formatRelativeTime(baseMs, baseMs + 3_900_000), "1 hr ago");

  const baseRole = {
    role: "builder",
    service_key: "orders",
    handle: "builder-orders",
    has_terminal: true,
    terminal_managed: true, availability: "running",
    state: "working",
    state_since: "2026-12-09T12:00:00Z",
    attention: "none",
    assignment: "nothing_owed",
    active_change_id: "chg-orders",
    activity: "Implementing the change",
    activity_since: "2026-12-09T12:00:30Z",
    observed_activity: "Running go",
    launched: { client: "claude", model: "sonnet", skip_permissions: true },
    progress: {
      change_id: "chg-orders",
      stage: "building",
      headline: "Wiring warehouse stock checks",
      next_step: "Run check_project",
      updated_at: "2026-12-09T12:02:00Z",
      steps: [
        { title: "Read agreed flows", status: "done" },
        { title: "Implement reserve handler", status: "in_progress", detail: "services/orders/reserve.go" },
      ],
    },
  };
  // Progress without change_id stays excluded from scoped views.
  const unscopedProgressRole = {
    ...baseRole,
    active_change_id: "chg-orders",
    progress: { ...baseRole.progress, change_id: undefined },
  };
  const multiScope = new Set(["chg-orders", "chg-receipts"]);
  assert.equal(roleMatchesChangeScope(unscopedProgressRole, undefined, multiScope), false,
    "progress without change_id stays excluded from multi-agreement views");

  // Observed-only worker with no change ID counts only when the open build assigned it work.
  const unassignedObservedBuilder = {
    ...baseRole,
    active_change_id: undefined,
    progress: undefined,
    activity: undefined,
    observed_activity: "Running go",
    assignment: "no_work",
  };
  assert.equal(roleMatchesChangeScope(unassignedObservedBuilder, undefined, multiScope), false,
    "unassigned Builder with observed-only terminal activity stays out of scope for the open build");
  const assignedObservedBuilder = { ...unassignedObservedBuilder, assignment: "nothing_owed" };
  assert.equal(roleMatchesChangeScope(assignedObservedBuilder, undefined, multiScope), true,
    "assigned Builder with observed-only terminal activity stays in scope for the open build");
});

test("Build stage derives Tester visibility, inline worker cards, and channel-first actions from saved build state", () => {
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const React = uiRequire("react");
  const jsxRuntime = uiRequire("react/jsx-runtime");
  const { renderToStaticMarkup } = uiRequire("react-dom/server");
  const bundleModule = (entry) => {
    const built = buildSync({
      entryPoints: [path.join(dirname, entry)],
      bundle: true,
      format: "cjs",
      platform: "node",
      write: false,
      external: ["react", "react/jsx-runtime", "react-dom", "@radix-ui/*", "@xterm/*", "@goadesign/model-viewer"],
    });
    const mod = { exports: {} };
    vm.runInNewContext(built.outputFiles[0].text, {
      module: mod,
      exports: mod.exports,
      URL,
      URLSearchParams,
      require(name) {
        if (name === "react") return React;
        if (name === "react/jsx-runtime") return jsxRuntime;
        if (name === "@goadesign/model-viewer") {
          return { ModelViewer: React.forwardRef(() => React.createElement("div", { className: "mdl-viewer" })) };
        }
        return uiRequire(name);
      },
    });
    return mod.exports;
  };

  const {
    buildServices, buildStageWorkers, buildTesterStatus, buildVerifySummary,
    builderRoleForSlice, defaultSelectedBuildRow,
  } = bundleModule("src/features/build/build-model.ts");
  const { BuildView } = bundleModule("src/features/build/build-view.tsx");
  const baseRole = {
    role: "builder",
    service_key: "orders",
    handle: "builder-orders",
    has_terminal: true,
    terminal_managed: true, availability: "running",
    state: "working",
    state_since: "2026-12-09T12:00:00Z",
    attention: "none",
    assignment: "nothing_owed",
    active_change_id: "chg-orders",
    activity: "Implementing the change",
    observed_activity: "Running go",
    launched: { client: "claude", model: "sonnet", skip_permissions: true },
    progress: {
      change_id: "chg-orders",
      stage: "building",
      headline: "Wiring warehouse stock checks",
      next_step: "Run check_project",
      updated_at: "2026-12-09T12:02:00Z",
      steps: [{ title: "Implement reserve handler", status: "in_progress" }],
    },
  };
  const testerRole = {
    role: "test_writer",
    handle: "tester-1",
    has_terminal: true,
    terminal_managed: true, availability: "running",
    state: "working",
    state_since: "2026-12-09T12:01:00Z",
    attention: "none",
    assignment: "nothing_owed",
    active_change_id: "chg-orders",
    observed_activity: "Running go",
    launched: { client: "codex", skip_permissions: true },
  };
  const targetProgress = {
    target: { id: "tgt-1", project_commit: "a".repeat(40), agreements: [{ change_id: "chg-orders", request_revision: "rev-1" }] },
    paused: false,
    setup: { progress: { state: "ready" } },
    running_attached_workers: [],
    phase: "implementing", worker_blockers: [],
  };
  const savedBuild = {
    state: "started",
    in_force: true,
    request_revision: "rev-1",
    started_at: "2026-12-09T12:00:00Z",
    answers: [],
    examples: [],
    coverage_statements: [],
    required_test_count: 1,
    required_tests: [],
    builder: { read: true },
    taking: { state: "building" },
    target_progress: targetProgress,
    slices: [{ service_key: "orders", state: "checked", conflict_paths: [], worker_handle: "builder-orders" }],
    test_writer: { read: true, report: 0, tests: { state: "assigned" } },
  };
  const openBuild = {
    change_id: "chg-orders",
    request_revision: "rev-1",
    started_at: "2026-12-09T12:00:00Z",
    checked_slices: 1,
    total_slices: 1,
    target_progress: targetProgress,
  };

  // buildStageWorkers derives Tester visibility strictly from saved GetBuild state.
  const unreadWorkers = buildStageWorkers(targetProgress, null, [baseRole, testerRole]);
  assert.equal(unreadWorkers.usesTester, false, "unread GetBuild does not infer Tester usage from role registration");
  assert.equal(unreadWorkers.testerStatus, undefined);
  assert.equal(unreadWorkers.testerRole, undefined);

  const notUsedBuild = { ...savedBuild, test_writer: { read: false, report: 0, tests: { state: "not_used" } } };
  const notUsedWorkers = buildStageWorkers(targetProgress, notUsedBuild, [baseRole, testerRole]);
  assert.equal(notUsedWorkers.usesTester, false);
  assert.equal(notUsedWorkers.testerStatus, undefined);
  assert.equal(notUsedWorkers.testerRole, undefined);

  const assignedWorkers = buildStageWorkers(targetProgress, savedBuild, [baseRole, testerRole]);
  assert.equal(assignedWorkers.usesTester, true);
  assert.equal(assignedWorkers.testerStatus?.label, "Writing tests");
  assert.equal(assignedWorkers.testerRole?.handle, "tester-1");

  // Queued slices stay calm (active=false), while active unavailable slices flag attention=true.
  const mixedServices = buildServices(
    { ...targetProgress, worker_blockers: [{ worker: { role: "builder", service_key: "billing" }, blocker: { kind: "unavailable" } }] },
    {
      ...savedBuild,
      slices: [
        { service_key: "orders", state: "queued", conflict_paths: [] },
        { service_key: "billing", state: "active", conflict_paths: [] },
      ],
    },
  );
  assert.equal(mixedServices[0].active, false, "queued service slice is not marked active");
  assert.equal(mixedServices[0].attention, false);
  assert.equal(mixedServices[1].active, false, "unavailable active service slice is flagged attention, not active");
  assert.equal(mixedServices[1].attention, true);

  assert.equal(buildTesterStatus(null, true), undefined,
    "unresolved GetBuild never invents an assigned or active Tester phase");
  assert.deepEqual(
    JSON.parse(JSON.stringify(buildVerifySummary("implementing", undefined, undefined))),
    { status: "pending", summary: "Waiting", pulse: false, settled: false },
  );
  assert.equal(builderRoleForSlice([baseRole], { id: "orders", workerHandle: "builder-orders" }, 1)?.handle, "builder-orders");

  // Target-transition scope guard: out-of-target progress and unassigned observed-only work stay hidden.
  const twoAgreements = new Set(["chg-a", "chg-b"]);
  const staleBuilder = {
    ...baseRole,
    active_change_id: "chg-a",
    progress: { ...baseRole.progress, change_id: "chg-old", headline: "Stale previous target work" },
  };
  const unassignedObservedBuilder = {
    ...baseRole,
    active_change_id: undefined,
    progress: undefined,
    activity: undefined,
    observed_activity: "Running go",
    assignment: "no_work",
  };
  const validMemberBuilder = {
    ...baseRole,
    progress: { ...baseRole.progress, change_id: "chg-b", headline: "Valid second agreement work" },
  };
  const staleBuildHtml = renderToStaticMarkup(React.createElement(BuildView, {
    heading: "Building the service",
    phase: "implementing",
    services: [
      { id: "orders", title: "Orders", detail: "Building", checked: false, active: true, conflicts: [], builder: staleBuilder },
      { id: "billing", title: "Billing", detail: "Building", checked: false, active: true, conflicts: [], builder: unassignedObservedBuilder },
    ],
    workChangeIDs: twoAgreements,
    included: [
      { id: "a", title: "First agreement", address: { kind: "change", id: "chg-a" } },
      { id: "b", title: "Second agreement", address: { kind: "change", id: "chg-b" } },
    ],
    waiting: [],
    proposals: [],
    onNavigate: () => {},
    busy: false,
  }));
  assert.equal(staleBuildHtml.includes("Stale previous target work"), false,
    "Build detail pane suppresses progress scoped outside the active build target");
  assert.equal(staleBuildHtml.includes("Running go"), false,
    "Build detail pane suppresses observed-only terminal activity for an unassigned Builder");
  assert.equal(staleBuildHtml.includes('data-animated="true"'), false,
    "Build stage rows suppress pulsing indicators for out-of-scope or unassigned workers");

  const validMemberHtml = renderToStaticMarkup(React.createElement(BuildView, {
    heading: "Building the service",
    phase: "implementing",
    services: [{ id: "orders", title: "Orders", detail: "Building", checked: false, active: true, conflicts: [], builder: validMemberBuilder }],
    workChangeIDs: twoAgreements,
    included: [
      { id: "a", title: "First agreement", address: { kind: "change", id: "chg-a" } },
      { id: "b", title: "Second agreement", address: { kind: "change", id: "chg-b" } },
    ],
    waiting: [],
    proposals: [],
    onNavigate: () => {},
    busy: false,
  }));
  assert.equal(validMemberHtml.includes("Valid second agreement work"), false,
    "Build detail keeps live assignments in the activity panel");
  assert.equal(validMemberHtml.includes("Next: Run check_project"), false,
    "Build checklist omits redundant Next footer line");

  // List-Detail auto-follow selects the active Builder or Tester row, exposes channel-first
  // agent names, omits raw Terminal/Channel buttons, and pins Builder attribution to the slice.
  const activeServiceHtml = renderToStaticMarkup(React.createElement(BuildView, {
    heading: "Building the service",
    phase: "implementing",
    services: [{
      id: "catalog", title: "Catalog", detail: "Building", checked: false, active: true, conflicts: [],
      builder: { ...baseRole, service_key: "loans" },
    }],
    testerStatus: assignedWorkers.testerStatus,
    testerRole,
    serviceTitles: new Map([["catalog", "Catalog"], ["loans", "Loans"]]),
    included: [{ id: "k1", title: "Add checkout", address: { kind: "change", id: "chg-orders" } }],
    waiting: [],
    proposals: [],
    onNavigate: () => {},
    onFocusAgent: () => {},
    onOpenTerminal: () => {},
    busy: false,
  }));
  assert.ok(activeServiceHtml.includes('role="tablist"') && activeServiceHtml.includes('role="tabpanel"'),
    "BuildView renders accessible List-Detail tablist and tabpanel");
  assert.equal(activeServiceHtml.includes("Claude Code · sonnet"), false,
    "selected service shows no model badge at rest; the model stays behind Agents");
  assert.equal(activeServiceHtml.includes("Wiring warehouse stock checks"), false);
  assert.ok(activeServiceHtml.includes('class="ui-link-button"') && activeServiceHtml.includes(">Builder · Catalog</button>"),
    "Builder attribution stays pinned to its slice service key instead of drifting to Builder · Loans");
  assert.equal(activeServiceHtml.includes("Builder · Loans"), false,
    "shared Builder's other service_key never bleeds into the Catalog slice pane");
  assert.equal(activeServiceHtml.includes(">Terminal<"), false,
    "healthy Build detail omits raw Terminal buttons");
  assert.equal(activeServiceHtml.includes(">Channel<"), false,
    "healthy Build detail omits raw Channel buttons once agent name focuses channel");

  const waitingForTestsHtml = renderToStaticMarkup(React.createElement(BuildView, {
    heading: "Service checked",
    phase: "implementing",
    services: [{ id: "orders", title: "Orders", detail: "Checked", checked: true, conflicts: [], builder: baseRole }],
    testerStatus: assignedWorkers.testerStatus,
    testerRole,
    included: [{ id: "k1", title: "Add checkout", address: { kind: "change", id: "chg-orders" } }],
    waiting: [],
    proposals: [],
    onNavigate: () => {},
    onFocusAgent: () => {},
    busy: false,
  }));
  assert.ok(waitingForTestsHtml.includes('data-build-row="tests"') && waitingForTestsHtml.includes(">Tester</button>"),
    "auto-follow selects active Acceptance tests row once services are checked");

  // Build rows report the blocked slice. Activity and Needs you own terminal actions.
  const blockedBuilder = { ...baseRole, state: "needs_you", attention: "permission", progress: undefined };
  const permissionBlocker = {
    worker: { role: "builder", handle: "builder-orders", service_key: "orders" },
    blocker: { kind: "needs_attention", reason: "permission" },
  };
  const blockedHtml = renderToStaticMarkup(React.createElement(BuildView, {
    heading: "Building the service",
    phase: "implementing",
    services: [{
      id: "orders", title: "Orders", detail: "Needs permission", checked: false, attention: true,
      conflicts: [], builder: blockedBuilder, blocker: permissionBlocker,
    }],
    included: [{ id: "k1", title: "Add checkout", address: { kind: "change", id: "chg-orders" } }],
    waiting: [],
    proposals: [],
    onNavigate: () => {},
    onFocusAgent: () => {},
    busy: false,
  }));
  assert.ok(blockedHtml.includes("Needs permission"), "the stage reports the blocked slice");
  assert.equal(blockedHtml.includes("Open terminal"), false, "the stage leaves the terminal action with Activity and Needs you");
  const settledErrorBuilder = { ...baseRole, state: "error", attention: "none", progress: undefined };
  const settledHtml = renderToStaticMarkup(React.createElement(BuildView, {
    heading: "Service checked",
    phase: "implementing",
    services: [{ id: "orders", title: "Orders", detail: "Checked", checked: true, conflicts: [], builder: settledErrorBuilder }],
    included: [{ id: "k1", title: "Add checkout", address: { kind: "change", id: "chg-orders" } }],
    waiting: [],
    proposals: [],
    onNavigate: () => {},
    onFocusAgent: () => {},
    busy: false,
  }));
  assert.doesNotMatch(settledHtml, /Stopped with error|Reported an error|Agent error/,
    "checked service row suppresses stale worker error indicator");

  // Running verification auto-selects Verify and renders attempt number without a 1s stopwatch.
  const verifyingHtml = renderToStaticMarkup(React.createElement(BuildView, {
    heading: "Verifying the build",
    phase: "verifying",
    services: [{ id: "orders", title: "Orders", detail: "Checked", checked: true, conflicts: [] }],
    testerStatus: { state: "accepted", label: "Tests accepted", ready: true, active: false, attention: false },
    verification: {
      latest_attempt: {
        number: 2, run_id: "r2", target_id: "tgt-1", state: "running",
        inputs_current: true, accepted_at: "2026-12-09T12:03:00Z", failure_reasons: [],
      },
      repair_attempt: {
        number: 1, run_id: "r1", target_id: "tgt-1", state: "failed",
        inputs_current: false, accepted_at: "2026-12-09T12:00:00Z",
        failure_reasons: [{ reason: "Catalog stock check returned 500", service_key: "orders" }],
      },
    },
    included: [{ id: "k1", title: "Add checkout", address: { kind: "change", id: "chg-orders" } }],
    waiting: [],
    proposals: [],
    onNavigate: () => {},
    busy: false,
  }));
  assert.ok(verifyingHtml.includes('data-build-row="verify"') && verifyingHtml.includes("Running verification · Run #2"),
    "running verification auto-selects Verify and displays current attempt number");
  assert.ok(verifyingHtml.includes("Verifying fix for Run #1") && verifyingHtml.includes("Catalog stock check returned 500"),
    "running re-verification keeps the Run #1 failure reason visible until it passes");

  // Passing build renders its exact run with one primary Review result action
  // (trying services lives exclusively in Validate as the final step).
  const passedHtml = renderToStaticMarkup(React.createElement(BuildView, {
    heading: "Verification passed",
    phase: "review_ready",
    services: [{ id: "orders", title: "Orders", detail: "Checked", checked: true, conflicts: [] }],
    testerStatus: { state: "accepted", label: "Tests accepted", ready: true, active: false, attention: false },
    verification: {
      latest_attempt: {
        number: 2, run_id: "r2", target_id: "tgt-1", state: "passed",
        inputs_current: true, accepted_at: "2026-12-09T12:05:00Z", failure_reasons: [],
      },
    },
    verdict: { kind: "change", id: "chg-orders", verdict: "r2" },
    included: [{ id: "k1", title: "Add checkout", address: { kind: "change", id: "chg-orders" } }],
    waiting: [],
    proposals: [],
    onNavigate: () => {},
    busy: false,
  }));
  assert.ok(passedHtml.includes('class="build-hero"') && passedHtml.includes("Verification passed on Run #2") &&
    passedHtml.includes("Review result") && !passedHtml.includes("Try it live"),
    "the completed build names the exact run and offers Review result");

  // defaultSelectedBuildRow follows active phase and prioritizes blocked workers.
  assert.equal(defaultSelectedBuildRow([
    { key: "service:a", kind: "service", title: "A", summary: "Building", status: "active", pulse: true, settled: false },
    { key: "service:b", kind: "service", title: "B", summary: "Stopped", status: "attention", pulse: false, settled: false },
    { key: "verify", kind: "verify", title: "Verify", summary: "Waiting", status: "pending", pulse: false, settled: false },
  ], "implementing"), "service:b", "defaultSelectedBuildRow auto-selects blocked worker before active worker");

  const offlineHtml = renderToStaticMarkup(React.createElement(BuildView, {
    heading: "Service checked",
    phase: "implementing",
    services: [{ id: "orders", title: "Orders", detail: "Checked", checked: true, conflicts: [] }],
    included: [{ id: "k1", title: "Add checkout", address: { kind: "change", id: "chg-orders" } }],
    waiting: [],
    proposals: [],
    offline: true,
    onNavigate: () => {},
    busy: false,
  }));
  assert.equal(offlineHtml.includes('data-animated="true"'), false,
    "offline BuildView disables pulsing pipeline animation");
});

test("Verify and Needs you offer the same current service startup action", () => {
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const { createElement } = uiRequire("react");
  const { renderToStaticMarkup } = uiRequire("react-dom/server");
  const { buildVerifySummary } = bundleChannelModule("src/features/build/build-model.ts");
  const { BuildDetailPane } = bundleChannelModule("src/features/build/build-detail.tsx");
  const { NeedsYouTray } = bundleChannelModule("src/ui/attention.tsx");
  const { verificationChecklist } = bundleChannelModule("src/features/verdict/verification-model.ts");
  const { addressFromURL, workspaceURL } = bundleChannelModule("src/domain/journey.ts");
  const review = { setup: { services: {}, dependencies: {} } };
  const approvedAt = "2026-12-12T14:52:00Z";
  const approved = { state: "approved", review, approved_at: approvedAt };
  const failure = {
    state: "not_completed", inputs_current: true, number: 1, failure_reasons: [],
    startup_failure: { resource: "postgres", resource_kind: "dependency", cause: "container_engine_unavailable", scenario_total: 12 },
    accepted_at: approvedAt,
  };
  const cases = [
    ["implementing", { state: "first_review", proposal: review }, undefined, false, "Use this setup"],
    ["implementing", { state: "update_review", proposal: review }, undefined, false, "Use updated setup"],
    ["verification_blocked", approved, failure, false, "Retry startup"],
    ["verification_blocked", approved, failure, true, undefined],
    ["verification_blocked", approved, { ...failure, inputs_current: false }, false, undefined],
  ];
  for (const [phase, progress, latest, paused, action] of cases) {
    const serviceStartup = { progress };
    const verification = latest === undefined ? undefined : { latest_attempt: latest };
    const summary = buildVerifySummary(phase, verification, undefined, false, paused, serviceStartup);
    const tray = renderToStaticMarkup(createElement(NeedsYouTray, {
      open: false, waiting: [], unreadable: [], roles: [], messages: [],
      build: { target_progress: { phase, paused, service_startup: serviceStartup, verification } },
    }));
    const detail = renderToStaticMarkup(createElement(BuildDetailPane, {
      selectedRow: { kind: "verify", ...summary }, phase, paused, serviceStartup, verification, services: [],
      onApproveStartup() {}, onVerifyNow() {}, onMessageTester() {},
    }));
    assert.equal(tray.includes('id="highbay-needs-you-toggle"'), action !== undefined, progress.state);
    assert.equal(detail.includes(">Needs you</span>"), action !== undefined, progress.state);
    for (const candidate of ["Use this setup", "Use updated setup", "Retry startup"]) {
      assert.equal(detail.includes(">" + candidate + "</button>"), candidate === action, progress.state);
    }
    if (action === "Retry startup") {
      assert.match(detail, /Run 12 scenarios/);
      assert.match(detail, /Check what the scenarios prove/);
      assert.match(detail, new RegExp('dateTime="' + approvedAt + '"'));
      assert.match(detail, /Ask the Tester for changes/);
    }
  }
  const starting = { type: "running_scenarios", value: { stage: "startup", scenario_total: 3 } };
  assert.equal(buildVerifySummary("verifying", { latest_attempt: { state: "running", progress: starting } },
    undefined, false, false, { progress: approved }).summary, "Starting services");
  assert.equal(verificationChecklist(starting).currentLabel, "Start the services");
  const reviewAddress = { kind: "build", focus: "service-startup" };
  const url = new URL(workspaceURL(reviewAddress), "http://example.com");
  assert.deepEqual(structuredClone(addressFromURL(url.search)), reviewAddress);
});

test("the Build page dates a worker's last report and keeps its checklist", () => {
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const { createElement } = uiRequire("react");
  const { renderToStaticMarkup } = uiRequire("react-dom/server");
  const { BuildDetailPane } = bundleChannelModule("src/features/build/build-detail.tsx");
  const tester = {
    role: "test_writer", handle: "tester-1", state: "unknown", attention: "none", assignment: "active",
    has_terminal: true, terminal_managed: true, availability: "running",
  };
  const testerActivity = { handle: tester.handle, state: { type: "reported", value: { last_report: {
    headline: "Checking what library members see", reported_at: "2026-12-15T18:50:50Z",
    subject: { type: "build", value: { target_id: "target", assignment: "unknown" } },
    steps: [{ title: "Read the acceptance examples", status: "done" }, { title: "Prepare a library record", status: "in_progress" }],
  } } } };
  const html = renderToStaticMarkup(createElement(BuildDetailPane, {
    selectedRow: { kind: "tests", status: "active", pulse: false }, targetID: "target", phase: "implementing",
    testerStatus: { ready: false, label: "In progress" }, testerRole: tester, testerActivity, testerReport: testerActivity,
  }));
  assert.match(html, /class="build-detail-note">Last report [^<·]+</, "the checklist's line names only its time");
  assert.doesNotMatch(html, /earlier/, "an assignment Highbay has not read yet is still this build's");
  assert.equal(html.split("Prepare a library record").length, 2, "the current step appears once");
  assert.match(html, /Tester checklist[\s\S]*Read the acceptance examples[\s\S]*Prepare a library record/);
  testerActivity.state.value.last_report.steps = [];
  const headline = renderToStaticMarkup(createElement(BuildDetailPane, {
    selectedRow: { kind: "tests", status: "active", pulse: false }, targetID: "target", phase: "implementing",
    testerStatus: { ready: false, label: "In progress" }, testerRole: tester, testerActivity, testerReport: testerActivity,
  }));
  assert.match(headline, /class="build-detail-note">Last report [^<·]+ · Checking what library members see</,
    "a report without steps names its headline");
  testerActivity.state.value.last_report.subject.value.assignment = "earlier";
  const earlier = renderToStaticMarkup(createElement(BuildDetailPane, {
    selectedRow: { kind: "tests", status: "active", pulse: false }, targetID: "target", phase: "implementing",
    testerStatus: { ready: false, label: "In progress" }, testerRole: tester, testerActivity, testerReport: testerActivity,
  }));
  assert.match(earlier, /Last report [^<·]+ for an earlier build assignment · Checking/,
    "only an assignment Highbay has read as ended is earlier");
});

test("startup comparison lists new, changed, removed, and unchanged entries with their before and after values", () => {
  const { compareStartup } = bundleChannelModule("src/domain/service-startup.ts");
  const value = (kind, input) => [{ source: { kind, value: input } }];
  const service = (file) => ({
    env: {}, args: [], listeners: ["http"],
    readiness: { listener: "http", check: { kind: "http", value: "/healthz" } },
    sources: [{ file, section: "run" }],
  });
  const database = {
    image: "postgres:17", port: 5432, data_dir: "pg-data", args: [],
    env: { POSTGRES_DB: value("literal", "incidents") },
    sources: [{ file: "compose.yaml", section: "postgres" }],
  };
  const previous = {
    commands: { intake: "cmd/intake", archive: "cmd/archive", audit: "cmd/audit" },
    development_sources: {},
    source_revisions: { "Makefile": "a", "audit.yaml": "b", "compose.yaml": "c" },
    setup: {
      services: { intake: service("Makefile"), archive: service("Makefile"), audit: service("audit.yaml") },
      dependencies: { postgres: database },
    },
  };
  const next = structuredClone(previous);
  next.commands.notify = "cmd/notify";
  next.setup.services.notify = service("Makefile");
  delete next.setup.services.archive;
  next.source_revisions["audit.yaml"] = "d";
  next.setup.dependencies.postgres.env.POSTGRES_DB = value("literal", "incidents, notify");
  const result = structuredClone(compareStartup(next, previous));
  assert.deepEqual(result.changed.map(({ kind, resource }) => [kind, resource.key]), [
    ["changed", "audit"], ["added", "notify"], ["changed", "postgres"], ["removed", "archive"],
  ]);
  assert.deepEqual(result.changed[0].revisedFiles, ["audit.yaml"]);
  const db = result.changed[2].fields[0];
  assert.deepEqual([db.before.label, db.before.value, db.after.value], ["POSTGRES_DB", "incidents", "incidents, notify"]);
  assert.deepEqual(result.unchanged.map(({ key }) => key), ["intake"]);
});

test("deferred Agents focus yields to a newer interaction", testAgentsFocus);
test("a hidden Agents panel keeps its channel unread", testWaitingChannel);

test("workspace bar hides Needs you at zero, unifies project home link, and Needs you links back to project and build", () => {
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const React = uiRequire("react");
  const jsxRuntime = uiRequire("react/jsx-runtime");
  const { renderToStaticMarkup } = uiRequire("react-dom/server");
  const bundleModule = (entry) => {
    const built = buildSync({
      entryPoints: [path.join(dirname, entry)],
      bundle: true,
      format: "cjs",
      platform: "node",
      write: false,
      external: ["react", "react/jsx-runtime", "react-dom", "@radix-ui/*", "@xterm/*", "@goadesign/model-viewer"],
    });
    const mod = { exports: {} };
    vm.runInNewContext(built.outputFiles[0].text, {
      module: mod,
      exports: mod.exports,
      URL,
      URLSearchParams,
      require(name) {
        if (name === "react") return React;
        if (name === "react/jsx-runtime") return jsxRuntime;
        if (name === "@goadesign/model-viewer") {
          return { ModelViewer: React.forwardRef(() => React.createElement("div", { className: "mdl-viewer" })) };
        }
        return uiRequire(name);
      },
    });
    return mod.exports;
  };
  const { WorkspaceBar } = bundleModule("src/ui/workspace-bar.tsx");
  const { NeedsYouTray } = bundleModule("src/ui/attention.tsx");
  const trayBaseProps = {
    open: false,
    onOpenChange: () => {},
    waiting: [],
    unreadable: [],
    roles: [],
    messages: [],
    statusUnknown: false,
    disconnected: false,
    onNavigate: () => {},
    onOpenAgent: () => {},
    onFocusAgent: () => {},
    onOpenChannel: () => {},
    onReplyMessageRequest: () => {},
    onDismissMessage: () => {},
    onRetry: () => {},
  };
  const quietBarHtml = renderToStaticMarkup(React.createElement(WorkspaceBar, {
    project: "Commerce",
    subject: "Add checkout",
    needsYouTray: React.createElement(NeedsYouTray, trayBaseProps),
    disconnected: false,
    address: { kind: "change", id: "chg-orders" },
    showAgents: true,
    agentsOpen: false,
    onAgents: () => {},
    onNavigate: () => {},
    onNewChange: () => {},
    onSupport: () => {},
    onReference: () => {},
  }));
  assert.equal(quietBarHtml.includes("Needs you"), false, "Needs you trigger stays hidden at rest when waiting is empty");
  assert.ok(quietBarHtml.includes('<span class="workspace-mark" aria-hidden="true">H</span><span class="workspace-project-name">Commerce</span>'),
    "H mark and project name are unified in one home link");

  const activeBarHtml = renderToStaticMarkup(React.createElement(WorkspaceBar, {
    project: "Commerce",
    subject: "Add checkout",
    needsYouTray: React.createElement(NeedsYouTray, {
      ...trayBaseProps,
      waiting: [
        { request: { type: "proposal", value: { change_id: "chg-1", request_revision: "rev-1", summary: "Checkout" } } },
        { request: { type: "proposal", value: { change_id: "chg-2", request_revision: "rev-1", summary: "Shipping" } } },
      ],
    }),
    disconnected: false,
    address: { kind: "change", id: "chg-orders" },
    showAgents: true,
    agentsOpen: false,
    onAgents: () => {},
    onNavigate: () => {},
    onNewChange: () => {},
    onSupport: () => {},
    onReference: () => {},
  }));
  assert.ok(activeBarHtml.includes('id="highbay-needs-you-toggle"') && activeBarHtml.includes("Needs you") && activeBarHtml.includes('data-attention="true"'),
    "Needs you button trigger appears with attention styling when waiting > 0");
  assert.equal(activeBarHtml.includes("view=needs-you"), false,
    "Needs you trigger is an anchored popover button rather than a page-replacing link");
});

test("ModalDialog resolves focus restoration across staying, disconnected, and intentional focus moves and renders h2 headings", () => {
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const React = uiRequire("react");
  const jsxRuntime = uiRequire("react/jsx-runtime");
  const { renderToStaticMarkup } = uiRequire("react-dom/server");
  const built = buildSync({
    entryPoints: [path.join(dirname, "src/ui/dialog.tsx")],
    bundle: true,
    format: "cjs",
    platform: "node",
    write: false,
    external: ["react", "react/jsx-runtime", "react-dom", "@radix-ui/*"],
  });
  const mod = { exports: {} };
  vm.runInNewContext(built.outputFiles[0].text, {
    module: mod,
    exports: mod.exports,
    require(name) {
      if (name === "react") return React;
      if (name === "react/jsx-runtime") return jsxRuntime;
      return uiRequire(name);
    },
  });
  const { ModalDialog, resolveDialogReturnFocus } = mod.exports;

  const html = renderToStaticMarkup(React.createElement(ModalDialog, {
    id: "orders-dialog",
    open: true,
    title: "Support info",
    onClose: () => {},
  }, React.createElement("p", null, "Details")));
  assert.ok(html.includes('<h2 id="orders-dialog-title"'), "ModalDialog uses h2 so pages keep one primary h1");
  assert.equal(html.includes('<h1 id="orders-dialog-title"'), false, "ModalDialog must not emit a competing h1");

  const available = { isConnected: true, closest: () => null };
  const body = { ...available };
  const docEl = { ...available };
  const closeBtn = { ...available };
  const opener = { ...available };
  const fallback = { ...available };
  const externalInput = { ...available };
  const dialog = { contains: (node) => node === closeBtn };

  assert.equal(
    resolveDialogReturnFocus({ active: body, body, documentElement: docEl, dialog, opener, fallback: () => fallback }),
    opener,
    "returns connected opener when focus drops to body",
  );
  assert.equal(
    resolveDialogReturnFocus({ active: closeBtn, body, documentElement: docEl, dialog, opener, fallback: () => fallback }),
    opener,
    "returns connected opener when focus stayed inside the closing dialog",
  );
  assert.equal(
    resolveDialogReturnFocus({ active: body, body, documentElement: docEl, dialog: null, opener: { isConnected: false }, fallback: () => fallback }),
    fallback,
    "uses connected fallback when original opener unmounted before close",
  );
  assert.equal(
    resolveDialogReturnFocus({ active: { isConnected: false }, body, documentElement: docEl, dialog: null, opener, fallback: () => fallback }),
    opener,
    "restores opener when unmounted dialog leaves a disconnected activeElement",
  );
  assert.equal(
    resolveDialogReturnFocus({ active: externalInput, body, documentElement: docEl, dialog, opener, fallback: () => fallback }),
    null,
    "never steals focus when an action deliberately moved focus outside the dialog",
  );
  for (const attribute of ["[hidden]", "[inert]"]) {
    const unavailable = { ...available, closest: (selector) => selector.includes(attribute) ? {} : null };
    assert.equal(
      resolveDialogReturnFocus({ active: body, body, documentElement: docEl, dialog, opener: unavailable,
        fallback: () => fallback }),
      fallback,
      "uses a visible fallback when the connected opener became " + attribute,
    );
    assert.equal(
      resolveDialogReturnFocus({ active: body, body, documentElement: docEl, dialog, opener: null,
        fallback: () => unavailable }),
      null,
      "skips a fallback that became " + attribute,
    );
    assert.equal(
      resolveDialogReturnFocus({ active: unavailable, body, documentElement: docEl, dialog, opener }),
      opener,
      "can restore focus when the active element became " + attribute,
    );
  }

  // Mounted ModalDialog unmount-while-open restores focus to its opener (or fallback
  // when the opener was removed from the DOM before unmount).
  const { JSDOM } = uiRequire("jsdom");
  const ReactDOM = uiRequire("react-dom");
  const { createRoot } = uiRequire("react-dom/client");
  const dom = new JSDOM("<!doctype html><html><body><div id='root'></div></body></html>", { url: "http://localhost/" });
  const domDialogProto = dom.window.HTMLDialogElement?.prototype ?? dom.window.HTMLElement.prototype;
  if (typeof domDialogProto.showModal !== "function") {
    Object.defineProperty(domDialogProto, "open", {
      configurable: true,
      get() { return this.hasAttribute("open"); },
      set(val) { if (val) this.setAttribute("open", ""); else this.removeAttribute("open"); },
    });
    domDialogProto.showModal = function showModal() { this.setAttribute("open", ""); };
    domDialogProto.close = function close() { this.removeAttribute("open"); };
  }
  const prevGlobals = {
    window: globalThis.window,
    document: globalThis.document,
    HTMLElement: globalThis.HTMLElement,
    HTMLFormElement: globalThis.HTMLFormElement,
    SVGElement: globalThis.SVGElement,
    Element: globalThis.Element,
    Node: globalThis.Node,
  };
  Object.assign(globalThis, {
    window: dom.window,
    document: dom.window.document,
    HTMLElement: dom.window.HTMLElement,
    HTMLFormElement: dom.window.HTMLFormElement,
    SVGElement: dom.window.SVGElement,
    Element: dom.window.Element,
    Node: dom.window.Node,
  });
  try {
    const domMod = { exports: {} };
    vm.runInNewContext(built.outputFiles[0].text, {
      module: domMod,
      exports: domMod.exports,
      window: dom.window,
      document: dom.window.document,
      HTMLElement: dom.window.HTMLElement,
      Element: dom.window.Element,
      Node: dom.window.Node,
      require(name) {
        if (name === "react") return React;
        if (name === "react/jsx-runtime") return jsxRuntime;
        if (name === "@goadesign/model-viewer") {
          return { ModelViewer: React.forwardRef(() => React.createElement("div", { className: "mdl-viewer" })) };
        }
        return uiRequire(name);
      },
    });
    const DomModalDialog = domMod.exports.ModalDialog;
    const container = dom.window.document.getElementById("root");
    const openerBtn = dom.window.document.createElement("button");
    openerBtn.textContent = "Open dialog";
    const fallbackBtn = dom.window.document.createElement("button");
    fallbackBtn.textContent = "Fallback target";
    dom.window.document.body.append(openerBtn, fallbackBtn);

    const root = createRoot(container);
    // 1. Direct unmount while open restores focus to the connected opener.
    openerBtn.focus();
    assert.ok(dom.window.document.activeElement === openerBtn, "the connected opener receives focus");
    ReactDOM.flushSync(() => {
      root.render(React.createElement(DomModalDialog, {
        id: "unmount-opener-dialog",
        open: true,
        title: "Keep in build",
        onClose: () => {},
      }, React.createElement("button", { id: "inside-action" }, "Confirm")));
    });
    const insideAction = dom.window.document.getElementById("inside-action");
    assert.ok(insideAction !== null, "mounted ModalDialog renders its children");
    insideAction.focus();
    assert.ok(dom.window.document.activeElement === insideAction, "focus moves to the action in the open dialog");
    ReactDOM.flushSync(() => {
      root.render(null);
    });
    assert.ok(dom.window.document.activeElement === openerBtn,
      "unmounting an open ModalDialog returns focus to its opener");

    // 2. Direct unmount while open uses returnFocusTo fallback when opener was removed.
    openerBtn.focus();
    ReactDOM.flushSync(() => {
      root.render(React.createElement(DomModalDialog, {
        id: "unmount-fallback-dialog",
        open: true,
        title: "Keep in build",
        returnFocusTo: () => fallbackBtn,
        onClose: () => {},
      }, React.createElement("button", { id: "inside-action-2" }, "Confirm")));
    });
    dom.window.document.getElementById("inside-action-2").focus();
    openerBtn.remove();
    ReactDOM.flushSync(() => {
      root.render(null);
    });
    assert.ok(dom.window.document.activeElement === fallbackBtn,
      "unmounting an open ModalDialog restores returnFocusTo fallback when opener detached");

    root.unmount();
  } finally {
    for (const [k, v] of Object.entries(prevGlobals)) {
      if (v === undefined) delete globalThis[k];
      else globalThis[k] = v;
    }
    dom.window.close();
  }
});

test("unread delivery offers recovery on demand for the current idle recipient", async () => {
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const { JSDOM } = uiRequire("jsdom");
  const React = uiRequire("react");
  const { createRoot } = uiRequire("react-dom/client");
  const { window } = new JSDOM("<!doctype html><div id='root'></div><textarea></textarea>", { pretendToBeVisual: true });
  const { document } = window;
  const runtime = { window, document, IS_REACT_ACT_ENVIRONMENT: true };
  for (const key of ["HTMLElement", "HTMLInputElement", "Element", "Node", "NodeFilter", "CustomEvent", "Event",
    "MutationObserver", "getComputedStyle", "requestAnimationFrame", "cancelAnimationFrame"]) {
    runtime[key] = window[key];
  }
  const previous = Object.fromEntries(Object.keys(runtime).map((key) => [key, globalThis[key]]));
  Object.assign(globalThis, runtime);

  const { DeliveryStatusLine } = bundleChannelModule("src/features/agents/quick-message.tsx", new Map(), runtime);
  const host = document.getElementById("root");
  const root = createRoot(host);
  const composer = { current: document.querySelector("textarea") };
  const agent = {
    handle: "guide-1", role: "guide", availability: "running", state: "waiting", attention: "none",
    has_terminal: true, terminal_managed: true, channel_read_seq: 13,
  };
  const sent = { target: "#project", seq: 14, sent_at_ms: 11000 };
  const unread = { phase: "unread", agent, sent, queuedCount: 1, readByAgent: false };
  const opened = [];
  const recovery = { composer, openTerminal: (role) => opened.push(role.handle) };
  const render = (tracker, activeRecovery = true) => React.act(() => root.render(React.createElement(DeliveryStatusLine, {
    tracker, inChannel: true, recovery: activeRecovery ? recovery : undefined,
  })));
  const detail = () => document.querySelector('[role="dialog"]');
  const trigger = () => host.querySelector('button[aria-haspopup="dialog"]');
  const openHelp = () => {
    assert.ok(trigger(), "a known unread delivery to an idle agent offers help");
    trigger().focus();
    React.act(() => trigger().click());
    assert.ok(detail());
  };

  try {
    render(unread);
    assert.equal(trigger()?.getAttribute("aria-expanded"), "false");
    assert.match(host.textContent, /Sent · Waiting to be read/);
    assert.doesNotMatch(host.textContent, /stays idle|hasn't read/);
    assert.ok(detail() === null, "a normal handoff keeps recovery collapsed");

    openHelp();
    assert.match(detail().textContent, /If the Architect stays idle, ask it to read Project channel in its terminal/);
    React.act(() => detail().querySelector("button").click());
    assert.deepEqual(opened, ["guide-1"]);

    const skeptic = { ...agent, handle: "skeptic-1", role: "skeptic", terminal_managed: false };
    render({ ...unread, agent: skeptic, sent: { ...sent, seq: 15 } });
    assert.ok(detail() === null, "a later message to a different agent has its own closed help");
    openHelp();
    assert.match(detail().textContent, /ask it to read Project channel in the terminal where you started it/);
    assert.match(detail().textContent, /Skeptic/);
    assert.ok(detail().querySelector("button") === null,
      "an attached session offers guidance without a terminal action");

    const stillUnread = { ...unread, agent: { ...skeptic, state_since: "2026-12-20T09:00:00Z" } };
    render(stillUnread);
    assert.ok(detail() === null, "a new observed wait closes help for the previous session state");
    openHelp();
    render({ ...stillUnread, phase: "read", agent: { ...stillUnread.agent, channel_read_seq: 15 }, readByAgent: true });
    assert.ok(detail() === null, "the read receipt closes recovery help");
    assert.ok(trigger() === null, "the read receipt removes the recovery action");
    assert.match(host.textContent, /Read by Skeptic/);
    await React.act(() => new Promise((resolve) => setTimeout(resolve, 0)));
    assert.ok(document.activeElement === composer.current, "closing for a read returns focus to the channel composer");

    render({ ...unread, agent: { ...agent, state: "working" } });
    assert.ok(trigger() === null, "a working agent needs no recovery help");
    render({ ...unread, phase: "read_unknown" });
    assert.ok(trigger() === null, "an unknown read position cannot justify recovery help");
    render(unread, false);
    assert.ok(trigger() === null, "only the connected Project channel supplies recovery help");
  } finally {
    React.act(() => root.unmount());
    await React.act(() => new Promise((resolve) => setTimeout(resolve, 0)));
    window.close();
    for (const [key, value] of Object.entries(previous)) {
      if (value === undefined) delete globalThis[key];
      else globalThis[key] = value;
    }
  }
});

test("early agreement closes when the review finishes or the proposal changes", () => {
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const { JSDOM } = uiRequire("jsdom");
  const React = uiRequire("react");
  const { createRoot } = uiRequire("react-dom/client");
  const { window } = new JSDOM("<!doctype html><div id='root'></div>", { url: "http://localhost/" });
  const { document } = window;
  const runtime = { window, document, HTMLElement: window.HTMLElement, IS_REACT_ACT_ENVIRONMENT: true };
  const previous = Object.fromEntries(Object.keys(runtime).map((key) => [key, globalThis[key]]));
  Object.assign(globalThis, runtime);

  const { ProposalAgreement } = bundleChannelModule("src/features/proposal/proposal-agreement.tsx", new Map(), runtime);
  const host = document.getElementById("root");
  const root = createRoot(host);
  const flows = [
    { key: "notify", title: "Notify the responder", complete: false, examples: [] },
    { key: "escalate", title: "Escalate an alert", complete: false, examples: [] },
  ];
  const render = (state, revision) => React.act(() => root.render(React.createElement(ProposalAgreement, {
    state, prominent: true, disabled: false, launchUnavailable: false, updating: false,
    includes: [], newServiceCode: [], waiting: { notReady: [], changed: [], unreadable: [], missing: [] }, holdFirst: false,
    coverage: { flows, affectedFlowKeys: new Set(flows.map(({ key }) => key)), changeID: "alerts", revision },
    onNavigate: () => {}, onAgree: () => assert.fail("review transitions must never agree to a proposal"),
  })));
  const dialog = () => host.querySelector("dialog[open]");
  const openEarly = () => {
    const opener = [...host.querySelectorAll("button")].find((button) => button.textContent === "Agree before the review finishes");
    assert.ok(opener, "the active review offers early agreement");
    React.act(() => opener.click());
    assert.ok(dialog());
    React.act(() => dialog().querySelector("[aria-expanded]").click());
  };
  const assertClosed = () => {
    assert.ok(dialog() === null, "closing early agreement dismisses its dialog");
    const coverage = host.querySelectorAll(".proposal-agreement-coverage");
    assert.equal(coverage.length, 1, "a closed dialog leaves only the inline coverage note and its IDs");
    assert.equal(coverage[0].querySelector("[aria-expanded]").getAttribute("aria-expanded"), "false");
  };

  try {
    render("skeptic_running", "revision-one");
    openEarly();
    render("ready", "revision-one");
    assertClosed();

    render("skeptic_running", "revision-two");
    assertClosed();
    openEarly();
    render("skeptic_running", "revision-three");
    assertClosed();
  } finally {
    React.act(() => root.unmount());
    window.close();
    Object.assign(globalThis, previous);
  }
});

test("earlier requests say what Agree needs and what a failed design read builds on", () => {
  const { earlierRequestStates, earlierRequestUpdateWords } = bundleChannelModule("src/domain/earlier-requests.ts");
  const key = (change, revision) => JSON.stringify([change, revision]);
  // Saved change IDs are "change-" and 32 hex digits.
  const change = (seed) => "change-" + seed.repeat(32 / seed.length);
  const [lookup, holds, refunds, partial, notes, broken, untitled, gone] =
    ["0a1b", "1c2d", "2e3f", "3a4b", "4c5d", "5e6f", "6a7b", "7c8d"].map(change);
  const refundTitle = "Let a support agent refund a cancelled order that was paid with two cards and a gift balance";
  // Design order: a ready proposal, one blocked at the recorded revision, two
  // revised since with the same long title, one sent back for redesign, two
  // unreadable (one without a summary), and one Highbay no longer lists.
  const pending = [lookup, holds, refunds, partial, notes, broken, untitled, gone]
    .map((id) => ({ change_id: id, request_revision: id + "@1" }));
  const states = earlierRequestStates(pending, {
    ready_proposals: [
      { change_id: refunds, request_revision: refunds + "@2", summary: refundTitle },
      { change_id: lookup, request_revision: lookup + "@1", summary: "Look up an order" },
      { change_id: partial, request_revision: partial + "@2", summary: refundTitle },
    ],
    designing: [
      { change_id: notes, summary: "Add delivery notes", state: "reading" },
      { change_id: holds, summary: "Hold an order for review", state: "proposal", request_revision: holds + "@1" },
    ],
    agreement_summaries: [], merged: [],
    unreadable: [{ change_id: broken, summary: "Split an order" }, { change_id: untitled }],
  });
  const at = (id) => ({ kind: "change", id, proposal: { revision: id + "@1" } });
  assert.deepEqual(JSON.parse(JSON.stringify(states)), {
    included: [{ id: key(lookup, lookup + "@1"), changeID: lookup, title: "Look up an order", address: at(lookup) }],
    notReady: [{ id: key(holds, holds + "@1"), changeID: holds, title: "Hold an order for review", address: at(holds) }],
    changed: [
      { id: key(refunds, refunds + "@1"), changeID: refunds, title: refundTitle, address: { kind: "change", id: refunds } },
      { id: key(partial, partial + "@1"), changeID: partial, title: refundTitle, address: { kind: "change", id: partial } },
      { id: key(notes, notes + "@1"), changeID: notes, title: "Add delivery notes", address: { kind: "change", id: notes } },
    ],
    unreadable: [
      { id: key(broken, broken + "@1"), changeID: broken, title: "Split an order", address: { kind: "change", id: broken } },
      { id: key(untitled, untitled + "@1"), changeID: untitled, address: { kind: "change", id: untitled } },
    ],
    missing: [{ id: key(gone, gone + "@1"), changeID: gone }],
  }, "only a request still at the recorded revision can become ready; an unreadable one is not assumed changed");
  assert.equal(earlierRequestUpdateWords(states.changed), [
    "Update this design to use the current version of these earlier requests:",
    `- “${refundTitle}” (${refunds})`,
    `- “${refundTitle}” (${partial})`,
    `- “Add delivery notes” (${notes})`,
  ].join("\n"), "the Architect matches each revised request by its exact change ID");

  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const { JSDOM } = uiRequire("jsdom");
  const React = uiRequire("react");
  const { createRoot } = uiRequire("react-dom/client");
  const { window } = new JSDOM("<!doctype html><div id='root'></div>", { url: "http://localhost/" });
  const { document } = window;
  const runtime = { window, document, HTMLElement: window.HTMLElement, IS_REACT_ACT_ENVIRONMENT: true };
  const previous = Object.fromEntries(Object.keys(runtime).map((name) => [name, globalThis[name]]));
  Object.assign(globalThis, runtime);
  const { ProposalAgreement } = bundleChannelModule("src/features/proposal/proposal-agreement.tsx", new Map(), runtime);
  const host = document.getElementById("root");
  const root = createRoot(host);
  const opened = [];
  let requested = 0;
  const { included, ...blocked } = states;
  const none = { notReady: [], changed: [], unreadable: [], missing: [] };
  const render = (waiting, editable = true) => React.act(() => root.render(React.createElement(ProposalAgreement, {
    state: "ready", prominent: true, disabled: true, launchUnavailable: false, updating: false,
    includes: included, newServiceCode: [], waiting, holdFirst: false,
    coverage: { flows: [], affectedFlowKeys: new Set(), changeID: "returns", revision: "returns-1" },
    onNavigate: (address) => opened.push(address), onAgree: () => assert.fail("Agree waits for the earlier requests"),
    onRequestUpdate: editable ? () => { requested += 1; } : undefined,
  })));
  const consequence = () => host.querySelector(".proposal-agreement-earlier > .proposal-agreement-note");
  const groups = () => [...host.querySelectorAll(".proposal-agreement-earlier-group")];
  const label = (group) => group.querySelector(".proposal-agreement-earlier-label");
  const shown = (group) => [...group.querySelectorAll("li")].filter((item) => !item.hidden).map((item) => item.textContent);
  const button = (text) => [...host.querySelectorAll("button")].find((item) => item.textContent === text);
  const describedBy = () => button("Agree and build").getAttribute("aria-describedby");
  try {
    render(blocked);
    assert.equal(consequence().textContent, "The Architect needs to update this design before you can agree.",
      "the consequence shows once for every kind");
    assert.equal(host.querySelectorAll(".proposal-agreement-earlier .proposal-agreement-note").length, 1);
    assert.deepEqual(groups().map((group) => label(group).textContent),
      ["Not ready yet", "Revised since this design", "Can’t be read", "Not listed in this workspace"]);
    assert.deepEqual(groups().map(shown), [
      ["Hold an order for review"], [refundTitle + refunds, refundTitle + partial, "Add delivery notes"],
      ["Split an order", untitled], [gone],
    ], "a request without a title, or with a repeated one, shows its exact change ID");
    assert.equal(button("Agree and build").disabled, true);
    assert.equal(describedBy(), [consequence().id, ...groups().map((group) => label(group).id)].join(" "),
      "the disabled Agree is described by what it waits for and each kind shown");
    for (const link of host.querySelectorAll(".proposal-agreement-earlier a")) React.act(() => link.click());
    assert.deepEqual(JSON.parse(JSON.stringify(opened)), [
      at(holds), { kind: "change", id: refunds }, { kind: "change", id: partial }, { kind: "change", id: notes },
      { kind: "change", id: broken }, { kind: "change", id: untitled },
    ], "a request at the recorded revision opens there; a changed or unreadable one opens as it is now; a missing one has no link");
    React.act(() => button("Request this update").click());
    assert.equal(requested, 1);
    render(blocked, false);
    assert.ok(button("Request this update") === undefined, "a proposal that cannot change offers no request");

    const unavailable = "You can’t agree while Highbay can’t read or find an earlier request below.";
    for (const [waiting, line] of [
      [{ ...none, notReady: blocked.notReady }, "You can agree once each earlier request below is ready."],
      [{ ...none, unreadable: blocked.unreadable }, unavailable],
      [{ ...none, missing: blocked.missing }, unavailable],
      [{ ...none, notReady: blocked.notReady, unreadable: blocked.unreadable }, unavailable],
    ]) {
      render(waiting);
      assert.equal(consequence().textContent, line);
      assert.ok(button("Request this update") === undefined, "only a revised request is an update the Architect can make");
    }

    const changed = ["One", "Two", "Three", "Four"].map((title) => ({ id: title, changeID: change(title.length + "f"),
      title, address: { kind: "change", id: title } }));
    render({ ...none, changed: changed.slice(0, 3) });
    assert.deepEqual(shown(groups()[0]), ["One", "Two", "Three"], "one more than the short list shows whole");
    assert.ok(host.querySelector("[aria-expanded]") === null, "a short list has nothing to expand");
    render({ ...none, changed });
    assert.deepEqual(shown(groups()[0]), ["One", "Two"]);
    const more = button("Show 2 more");
    assert.equal(more.getAttribute("aria-expanded"), "false");
    assert.equal(more.getAttribute("aria-controls"), groups()[0].querySelector("ul").id);
    assert.ok(more.querySelector("svg") !== null, "the disclosure shows its chevron");
    React.act(() => more.click());
    assert.deepEqual(shown(groups()[0]), ["One", "Two", "Three", "Four"]);
    assert.equal(button("Show fewer").getAttribute("aria-expanded"), "true");

    render(none);
    assert.ok(host.querySelector(".proposal-agreement-earlier") === null, "no earlier request leaves nothing to explain");
    assert.equal(describedBy(), null);

    // A design read that failed in the server announces its heading, lists
    // only what this workspace read cannot open or list, and keeps the server's
    // own output behind Technical details until the person opens it.
    const { ProposalReadFallback } = bundleChannelModule("src/features/proposal/proposal-read-fallback.tsx", new Map(), runtime);
    let retried = 0;
    const readError = `decode change card "${broken}": unexpected EOF`;
    const fault = { kind: "fault" };
    const fallback = (earlierRequests, error, failure) => React.act(() =>
      root.render(React.createElement(ProposalReadFallback, {
        error: { message: error, failure }, answers: [], earlierRequests, onNavigate: (address) => opened.push(address),
        onRetry: () => { retried += 1; }, onAsk: () => {},
      })));
    const headings = () => [...host.querySelectorAll("h1")].map((item) => item.textContent);
    const details = () => host.querySelector(".technical-details pre");
    const announced = () => [...host.querySelectorAll("[role=alert]")].map((item) => item.textContent);
    fallback(states, readError, fault);
    assert.deepEqual(headings(), ["Could not read the design for this request."]);
    assert.deepEqual(announced(), ["Could not read the design for this request."],
      "a server fault announces the summary, not its output");
    assert.equal(host.querySelector("[role=alert] h1") !== null, true, "the announced summary stays the page heading");
    const alertNode = host.querySelector("[role=alert]");
    fallback(states, readError, { kind: "fault" });
    assert.equal(host.querySelector("[role=alert]") === alertNode, true, "the same failure read again is not announced again");
    assert.deepEqual([...host.querySelectorAll("button")].map((item) => item.textContent),
      ["Retry", "Ask the Architect", "Technical details"], "recovery comes before the server's output");
    assert.equal(Boolean(host.querySelector(".proposal-agreement-earlier")
      ?.compareDocumentPosition(button("Retry")) & 4), true, "the earlier requests come before the actions");
    assert.equal(button("Technical details")?.getAttribute("aria-expanded"), "false");
    assert.equal(details()?.hidden, true);
    React.act(() => button("Technical details").click());
    assert.equal(button("Technical details")?.getAttribute("aria-expanded"), "true");
    assert.equal(details()?.hidden, false);
    assert.equal(details()?.textContent, readError);
    assert.equal(button("Technical details")?.getAttribute("aria-controls"), details()?.id);
    assert.deepEqual(groups().map((group) => label(group).textContent), ["Can’t be read", "Not listed in this workspace"],
      "a ready, waiting or revised request is not listed on a failed read");
    assert.deepEqual(groups().map(shown), [["Split an order", untitled], [gone]]);
    opened.length = 0;
    for (const link of host.querySelectorAll(".proposal-agreement-earlier a")) React.act(() => link.click());
    assert.deepEqual(JSON.parse(JSON.stringify(opened)), [{ kind: "change", id: broken }, { kind: "change", id: untitled }],
      "an unreadable request opens its own page; an unlisted one has no link");
    React.act(() => button("Retry").click());
    assert.equal(retried, 1);
    assert.ok(button("Ask the Architect") !== undefined, "help is offered without promising a repair");
    fallback({ unreadable: [], missing: [] }, readError, fault);
    assert.ok(host.querySelector(".proposal-agreement-earlier") === null, "without a match the failed read lists nothing more");
    assert.ok(button("Retry") !== undefined);

    // A refusal written for the person stays in view as the alert.
    const refusal = "This link points to a design version that Highbay could not find.";
    fallback(undefined, refusal, undefined);
    assert.deepEqual(announced(), [refusal]);
    assert.equal(button("Technical details") === undefined, true);

    // A saved request Highbay cannot read is named once, by its announced heading.
    const unreadablePage = "Highbay couldn’t read the saved request “Split an order”.";
    fallback(undefined, unreadablePage, { kind: "unreadable" });
    assert.deepEqual(headings(), [unreadablePage]);
    assert.deepEqual(announced(), [unreadablePage]);
    assert.equal(host.querySelector(".stage-lead p, [role=alert] h1 ~ *") === null, true, "the heading is the whole failure message");
    assert.ok(button("Retry") !== undefined && button("Ask the Architect") !== undefined);
  } finally {
    React.act(() => root.unmount());
    window.close();
    Object.assign(globalThis, previous);
  }
});

test("LiveTrialPanel stays truthful about verification state and formats environments, providers, and pending actions", () => {
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const React = uiRequire("react");
  const jsxRuntime = uiRequire("react/jsx-runtime");
  const { renderToStaticMarkup } = uiRequire("react-dom/server");
  const built = buildSync({
    entryPoints: [path.join(dirname, "src/features/verdict/live-trial-panel.tsx")],
    bundle: true,
    format: "cjs",
    platform: "node",
    write: false,
    external: ["react", "react/jsx-runtime", "react-dom", "@radix-ui/*", "@xterm/*", "@goadesign/model-viewer"],
  });
  const mod = { exports: {} };
  vm.runInNewContext(built.outputFiles[0].text, {
    module: mod,
    exports: mod.exports,
    require(name) {
      if (name === "react") return React;
      if (name === "react/jsx-runtime") return jsxRuntime;
      if (name === "@goadesign/model-viewer") {
        return { ModelViewer: React.forwardRef(() => React.createElement("div", { className: "mdl-viewer" })) };
      }
      return uiRequire(name);
    },
  });
  const { LiveTrialPanel } = mod.exports;

  const baseLive = {
    live_target: {
      state: "running",
      candidate_commit: "abc1234",
      environment: "sim",
      url: "http://127.0.0.1:8088",
      services: [],
      prompts: [],
      active_model: { connection: { kind: "direct", provider: "anthropic", model_name: "claude-sonnet-4-5" } },
    },
  };
  const commonProps = {
    selection: { target_id: "tgt-1", candidate_commit: "abc1234" },
    live: baseLive,
    nextModel: { connection: { kind: "direct", provider: "openai", model_name: "gpt-5" } },
    checking: false,
    pending: false,
    draft: { serviceKey: "", words: "", modelDraft: null },
    onChangeDraft: () => {},
    onAsk: async () => true,
    onStop: () => {},
    onConfigure: () => {},
  };

  const unverifiedHtml = renderToStaticMarkup(React.createElement(LiveTrialPanel, { ...commonProps, verified: false }));
  assert.ok(unverifiedHtml.includes("The assembled build is running locally (simulated dependencies)."),
    "unverified trial never claims verified and translates sim environment");
  assert.equal(unverifiedHtml.includes("The verified result is running locally"), false,
    "unverified trial must not display verified wording");
  assert.ok(unverifiedHtml.includes("Anthropic · claude-sonnet-4-5") && unverifiedHtml.includes("OpenAI · gpt-5"),
    "provider names render with proper casing");

  const verifiedHtml = renderToStaticMarkup(React.createElement(LiveTrialPanel, { ...commonProps, verified: true }));
  assert.ok(verifiedHtml.includes("The verified result is running locally (simulated dependencies)."),
    "verified trial displays verified wording");

  const pendingHtml = renderToStaticMarkup(React.createElement(LiveTrialPanel, { ...commonProps, verified: false, pending: true }));
  assert.ok(pendingHtml.includes("Sending…") && pendingHtml.includes("Stopping…") && pendingHtml.includes("Saving…"),
    "pending state surfaces explicit busy copy on Ask, Stop, and Save buttons");
});

test("Whole-surface polish deduplicates branch labels and Pulse calls, hides empty Walk panes and silent banners, and keeps QuickMessage honest", () => {
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const React = uiRequire("react");
  const jsxRuntime = uiRequire("react/jsx-runtime");
  const { renderToStaticMarkup } = uiRequire("react-dom/server");
  const bundleModule = (entry) => {
    const built = buildSync({
      entryPoints: [path.join(dirname, entry)],
      bundle: true,
      format: "cjs",
      platform: "node",
      write: false,
      external: ["react", "react/jsx-runtime", "react-dom", "@radix-ui/*", "@xterm/*", "@goadesign/model-viewer"],
    });
    const mod = { exports: {} };
    vm.runInNewContext(built.outputFiles[0].text, {
      module: mod,
      exports: mod.exports,
      URL,
      URLSearchParams,
      require(name) {
        if (name === "react") return React;
        if (name === "react/jsx-runtime") return jsxRuntime;
        if (name === "@goadesign/model-viewer") {
          return { ModelViewer: React.forwardRef(() => React.createElement("div", { className: "mdl-viewer" })) };
        }
        return uiRequire(name);
      },
    });
    return mod.exports;
  };

  const rolesMod = bundleModule("src/domain/roles.ts");
  assert.equal(rolesMod.formatVerificationEnvironment("sim"), "simulated dependencies");
  assert.equal(rolesMod.formatVerificationEnvironment("scripted-model"), "simulated model responses");
  assert.equal(rolesMod.formatBranchLabel("payment_declined_retry"), "Payment declined retry");
  assert.equal(rolesMod.formatBranchLabel("Stock changed"), "Stock changed");

  // FlowStepLane: branch label shown once at lane level (not repeated per step) and humanized.
  const { FlowStepLane } = bundleModule("src/ui/flow-lane.tsx");
  const branchFlow = {
    key: "checkout",
    title: "Checkout order",
    story: "Order checkout",
    complete: true,
    decisions: [],
    steps: [
      { key: "s1", branch_label: "payment_declined", kind: "trigger", summary: "Retry payment", is_outcome: false, requires_confirmation: false, after: [], assumptions: [], calls: [], dispatches: [], processes: [], publishes: [] },
      { key: "s2", branch_label: "payment_declined", kind: "happens", summary: "Notify buyer", is_outcome: true, requires_confirmation: false, after: ["s1"], assumptions: [], calls: [], dispatches: [], processes: [], publishes: [] },
    ],
    branches: [{ label: "payment_declined", step_keys: ["s1", "s2"] }],
    examples: [{ key: "ex1", title: "Card fails once", input: "Declined card", expect: "Buyer notified", branch_label: "payment_declined", verification_kind: "deterministic", step_values: {} }],
  };
  const laneHtml = renderToStaticMarkup(React.createElement(FlowStepLane, {
    flow: branchFlow,
    snapshot: {
      areas: [],
      service_contracts: [],
      flows: [branchFlow],
      decisions: [],
      decision_removals: [],
      decision_answers: [],
      skeptic_findings: [],
      trace_ticks: [
        { flow_key: "checkout", branch_label: "payment_declined", example_key: "ex1", tick_index: 0, steps: [{ step_key: "s1", c4_edge_keys: [] }] },
        { flow_key: "checkout", branch_label: "payment_declined", example_key: "ex1", tick_index: 1, steps: [{ step_key: "s2", c4_edge_keys: [] }] },
      ],
    },
    heading: "Checkout order",
    contractAddress: (k) => ({ kind: "project-design", design: { kind: "contracts", serviceKey: k } }),
    onNavigate: () => {},
  }));
  assert.equal(laneHtml.includes("payment_declined"), false, "FlowStepLane never repeats raw snake_case branch_label across every step card");
  assert.ok(laneHtml.includes("Card fails once"), "FlowStepLane keeps the example title once above the lane");

  // DiagramCard: Pulse stream/pool clients already in Events/Jobs are not duplicated under Calls.
  const { DiagramSelectionCard } = bundleModule("src/ui/diagram-card.tsx");
  const ordersService = {
    service_key: "orders",
    container_key: "svc-orders",
    title: "Orders",
    transports: ["http"],
    owned_state: [],
    methods: [],
    types: [],
    agents: [],
    agent_tools: [],
    publishes: [{ stream_key: "order-events", topic: "order.placed" }],
    subscribes: [],
    dispatches: [],
    processes: [],
    clients: [
      { caller_service: "orders", target_key: "order-events", package_name: "order_events", kind: "pulse_stream", doc_symbol: "orders->order-events", operations: [] },
      { caller_service: "orders", target_key: "billing", package_name: "billing", kind: "http", doc_symbol: "orders->billing", operations: ["Charge"] },
    ],
  };
  const cardHtml = renderToStaticMarkup(React.createElement(DiagramSelectionCard, {
    floating: false,
    itemKey: "svc-orders",
    record: { kind: "Container", name: "Orders", incoming: [], outgoing: [] },
    service: ordersService,
    stream: undefined,
    pool: undefined,
    diffMark: undefined,
    stageRef: { current: null },
    snapshot: {
      subject_kind: "agreed",
      service_contracts: [ordersService],
      pulse_streams: [{ key: "order-events", title: "Order events", unbounded: true, max_len: 0, topics: ["order.placed"] }],
      pulse_pools: [],
      flows: [],
      areas: [],
      changes: [],
    },
    address: (position) => ({ kind: "project-design", design: position }),
    onNavigate: () => {},
    onClear: () => {},
  }));
  assert.ok(cardHtml.includes("billing") && cardHtml.includes("Charge"), "non-Pulse HTTP client remains in Calls");
  assert.ok(cardHtml.includes("order-events/order.placed"), "Pulse stream event appears in Events");
  assert.equal(cardHtml.includes("order_events"), false, "Pulse stream client is not duplicated under Calls");

  // WalkView: omits SplitPane when no diagram view exists.
  const { WalkView } = bundleModule("src/features/walk/walk-view.tsx");
  const simpleFlow = { ...branchFlow, branches: [], examples: [], steps: [{ ...branchFlow.steps[0], branch_label: undefined }] };
  const walkProps = {
    changeID: "chg-orders",
    revision: "rev-1",
    overviewAddress: { kind: "change", id: "chg-orders", proposal: { revision: "rev-1" } },
    position: { kind: "flow", flowKey: "checkout" },
    flows: [simpleFlow],
    snapshot: {
      flows: [simpleFlow],
      areas: [],
      services_views: [],
      system_context_views: [],
      trace_ticks: [],
      design_docs: { files: [], has_modular_index: false, markdown_files: {}, decision_docs: {}, service_docs: {}, source_files: {}, refs: [] },
      changes: [],
    },
    agreement: () => null,
    disabled: false,
    exportAgreed: { available: false, busy: false, onExport: () => {} },
    onNavigate: () => {},
  };
  const walkHtml = renderToStaticMarkup(React.createElement(WalkView, walkProps));
  assert.equal(walkHtml.includes("ui-split"), false, "WalkView does not mount an empty SplitPane when no diagram exists");
  const diagramFlow = { ...simpleFlow, diagram_view_key: "checkout-sequence" };
  const diagramSnapshot = {
    ...walkProps.snapshot, flows: [diagramFlow], model_json: "{}", layout_json: "{}",
    service_contracts: [], services_views: [{ view_key: "checkout-services" }],
  };
  const renderWalkDiagram = (position, flow = diagramFlow) => renderToStaticMarkup(React.createElement(WalkView, {
    ...walkProps, position, flows: [flow], snapshot: { ...diagramSnapshot, flows: [flow] },
  }));
  const defaultDiagram = renderWalkDiagram(walkProps.position);
  assert.ok(defaultDiagram.includes('data-diagram-presentation="sequence"'), "a fresh flow opens its evaluated sequence");
  const explicitSystem = { ...walkProps.position, diagram: "system" };
  assert.ok(renderWalkDiagram(explicitSystem).includes("Architecture · Services"), "the reader can choose the system diagram");
  const noSequence = renderWalkDiagram({ ...walkProps.position, diagram: "sequence" }, simpleFlow);
  assert.ok(noSequence.includes("Architecture · Services"));
  assert.equal(noSequence.includes('aria-label="Diagram presentation"'), false, "no switch offers an unavailable sequence");
  const { addressFromURL, workspaceURL } = bundleModule("src/domain/journey.ts");
  const walkAddress = { kind: "change", id: walkProps.changeID, proposal: { revision: "rev-1", walk: explicitSystem } };
  const systemURL = workspaceURL(walkAddress);
  assert.equal(addressFromURL(new URL(systemURL, "https://example.test").search).proposal.walk.diagram, "system");
  const sequenceURL = systemURL.replace("diagram=system", "diagram=sequence");
  assert.equal(addressFromURL(new URL(sequenceURL, "https://example.test").search).proposal.walk.diagram, "sequence");
  const { designPath, startFlow } = bundleModule("src/domain/design-path.ts");
  const mainTick = { flow_key: "checkout", tick_index: 0, steps: [] };
  const exampleTick = { ...mainTick, branch_label: "payment_declined", example_key: "ex1" };
  const branchTick = { ...mainTick, branch_label: "payment_declined" };
  assert.equal(startFlow(branchFlow).path, undefined, "a generic link lets the evaluated flow choose its path");
  assert.equal(designPath(branchFlow, [mainTick, exampleTick]).ticks[0], mainTick, "an evaluated main path opens before examples");
  assert.equal(designPath(branchFlow, [exampleTick]).ticks[0], exampleTick, "an evaluated example opens when main is absent");
  assert.equal(designPath({ ...branchFlow, examples: [] }, [branchTick]).ticks[0], branchTick,
    "a flow with only an evaluated branch opens that branch");
  assert.equal(designPath(branchFlow, [mainTick, exampleTick], { kind: "example", key: "ex1" }).ticks[0], exampleTick,
    "a direct case link still opens that case when main is available");
  assert.equal(designPath(branchFlow, [mainTick], { kind: "example", key: "missing" }), undefined,
    "a direct link to an unavailable case stays unavailable");
  const duplicateWalkFlows = [{ ...simpleFlow, title: "Checkout", story: "Orders" },
    { ...simpleFlow, key: "retry", title: "Checkout", story: "Orders" }];
  const duplicateWalk = renderToStaticMarkup(React.createElement(WalkView, {
    ...walkProps, flows: duplicateWalkFlows, snapshot: { ...walkProps.snapshot, flows: duplicateWalkFlows },
  }));
  assert.match(duplicateWalk, /<h1>Checkout · Orders · checkout<\/h1>/);
  assert.match(duplicateWalk, />Flows <svg/);
  assert.match(duplicateWalk, /aria-label="Flow 1 · Checkout · Orders · checkout"/);
  assert.match(duplicateWalk, /aria-label="Flow 2 · Checkout · Orders · retry"/);
  assert.match(duplicateWalk, /<small>Checkout · Orders · retry<\/small>/);
  const manyFlows = Array.from({ length: 16 }, (_, index) => ({
    ...simpleFlow, key: `flow-${index + 1}`, title: `Scenario ${index + 1}`,
  }));
  const manyWalk = renderToStaticMarkup(React.createElement(WalkView, {
    ...walkProps, position: { kind: "flow", flowKey: "flow-16" },
    flows: manyFlows, snapshot: { ...walkProps.snapshot, flows: manyFlows },
  }));
  assert.match(manyWalk, /aria-label="Flows"/);
  assert.match(manyWalk, /Flows · 16 of 16/);
  assert.doesNotMatch(manyWalk, /aria-label="Flow 16 · Scenario 16"/, "the named disclosure replaces the wide strip");
  const singleWalk = renderToStaticMarkup(React.createElement(WalkView, {
    ...walkProps, flows: duplicateWalkFlows.slice(0, 1), snapshot: { ...walkProps.snapshot, flows: duplicateWalkFlows },
  }));
  assert.match(singleWalk, /<h1>Checkout · Orders · checkout<\/h1>/,
    "Walk keeps the proposal's qualifier when the current walkthrough contains only the changed flow");

  // VerificationEvidencePanel: re-check button clearly says "Check current build" on older runs and "Check again" on current.
  const { VerificationEvidencePanel } = bundleModule("src/features/verdict/verification-evidence.tsx");
  const makeVerdictRun = (runID, passed, inputsCurrent) => ({
    run_id: runID,
    target_id: "tgt-1",
    agreements: [{ change_id: "chg-orders", request_revision: "rev-1", summary: "Checkout order" }],
    accepted_at: "2026-12-09T19:00:00Z",
    candidate_commit: "aaa1111",
    suite_commit: "bbb2222",
    inputs_current: inputsCurrent,
    test_source: { source: "evaluator" },
    state: {
      type: "completed",
      value: {
        suite_id: "orders-suite",
        environment: "sim",
        report: {
          report_digest: "e".repeat(64),
          passed,
          counts: { required: 1, passed: passed ? 1 : 0, failed: passed ? 0 : 1 },
          scenarios: [{ id: "checkout_flow", outcome: passed ? "passed" : "failed" }],
        },
      },
    },
    review: {
      story_context: { state: "not_recorded" },
      test_coverage: { state: "not_recorded" },
      binary_digests: [],
      approval: { state: "blocked", reason: "Earlier run." },
    },
  });
  const oldRun = makeVerdictRun("run-old", false, false);
  const newRun = makeVerdictRun("run-new", true, true);
  const olderEvidenceHtml = renderToStaticMarkup(React.createElement(VerificationEvidencePanel, {
    result: oldRun,
    history: { unreadable_runs: [], unreadable_holds_approval: false, current_target_id: "tgt-1", runs: [newRun, oldRun] },
    address: { kind: "verdict", id: "chg-orders", runID: "run-old", tab: "evidence", evidenceRunID: "run-old" },
    currentResult: { kind: "verdict", id: "chg-orders", runID: "run-new" },
    pending: false,
    onNavigate: () => {},
    onCheckAgain: () => {},
  }));
  assert.ok(olderEvidenceHtml.includes("Check current build"), "older run labels re-check action as Check current build");
  assert.ok(!olderEvidenceHtml.includes("simulated dependencies"), "environment rides in the page heading chip, not repeated in the panel");
  const currentEvidenceHtml = renderToStaticMarkup(React.createElement(VerificationEvidencePanel, {
    result: newRun,
    history: { unreadable_runs: [], unreadable_holds_approval: false, current_target_id: "tgt-1", runs: [newRun, oldRun] },
    address: { kind: "verdict", id: "chg-orders", runID: "run-new", tab: "evidence", evidenceRunID: "run-new" },
    currentResult: { kind: "verdict", id: "chg-orders", runID: "run-new" },
    pending: false,
    onNavigate: () => {},
    onCheckAgain: () => {},
  }));
  assert.ok(currentEvidenceHtml.includes("Check again") && !currentEvidenceHtml.includes("Check current build"),
    "current run keeps Check again label");

  // QuickMessagePopover: honest copy when no message has been sent yet.
  const { QuickMessagePopover } = bundleModule("src/features/agents/quick-message.tsx");
  const idlePopHtml = renderToStaticMarkup(React.createElement(QuickMessagePopover, {
    open: true,
    working: new Set(["guide-1"]),
    stage: "design",
    roles: [{ role: "guide", handle: "guide-1", state: "working", terminal_managed: true, availability: "running", has_terminal: true }],
    words: "",
    recipient: { to: "guide" },
    busy: false,
    disabled: false,
    error: null,
    tracker: undefined,
    onClose: () => {},
    onWords: () => {},
    onRecipient: () => {},
    onSend: () => {},
    onOpenChannel: () => {},
  }));
  assert.ok(idlePopHtml.includes("Busy right now · you can still leave a message"),
    "QuickMessagePopover avoids saying a message is waiting before any message is sent");
  assert.equal(idlePopHtml.includes("your message is waiting"), false);

  // WorkspaceAdoptionCards stays quiet when the worker's status is unavailable.
  const { WorkspaceAdoptionCards } = bundleModule("src/workspace-adoption-cards.tsx");
  const adoptionStub = {
    state: { repair: { pending: null, error: null } },
    runBaseline: async () => {},
    startTestRepair: async () => {},
    stopTestRepair: async () => {},
    approveTestRepair: async () => {},
    openRepairDiff: async () => {},
    openBaselineOutput: () => {},
    startLegacyCleanup: async () => {},
    openCleanupReport: () => {},
    setClassificationOverride: async () => {},
    clearClassificationOverride: async () => {},
  };
  const baseRepair = {
    repair_id: "rep-1",
    state: "working",
    base_commit: "abc1234",
    target_branch: "main",
    worker_action: "none",
    reason: {
      type: "failed_baseline",
      value: { op_id: "0123456789abcdef0123456789abcdef", state: "tests_failed", commit: "abc1234", module_path: "example.com/orders" },
    },
    started_at: "2026-12-09T20:00:00Z",
  };
  const unknownRepairHtml = renderToStaticMarkup(React.createElement(WorkspaceAdoptionCards, {
    testRepair: baseRepair,
    roles: [{ role: "test_repair", handle: "repair-1", state: "unknown", attention: "none", terminal_managed: true, availability: "running", has_terminal: true }],
    roleAttention: new Map(),
    adoption: adoptionStub,
    disabled: false,
    primaryBaselineAction: false,
    onRetryArchitect: () => {},
    onOpenTerminal: () => {},
    onNavigate: () => {},
    onRefresh: () => {},
  }));
  assert.equal(unknownRepairHtml.includes("Open Test repair terminal"), false,
    "unavailable test repair status must not show an Open Test repair terminal blocker");

  const startingCheck = { ...baseRepair.reason.value, commit: "a".repeat(40) };
  const reviewableRepair = {
    ...baseRepair,
    base_commit: startingCheck.commit,
    state: "ready_for_approval",
    diff_available: true,
    approval: { type: "available", value: {} },
    reason: { type: "failed_baseline", value: startingCheck },
    candidate: {
      commit: "b".repeat(40),
      candidate_check: { op_id: "c".repeat(32), state: "passed", build_failed_packages: [], failed_packages: [] },
      changed_files: [{ path: "orders.go", change: "modified", category: "production" }],
    },
  };
  const startingOutputButtons = (baseline) => {
    const html = renderToStaticMarkup(React.createElement(WorkspaceAdoptionCards, {
      workspaceAdoption: {
        repository: {
          class: "go", source: "committed_tree", commit: baseline.commit, module_path: baseline.module_path,
          dirty: false, findings: [], main_packages: [],
        },
        baseline,
        next_action: "fix_tests",
      },
      testRepair: reviewableRepair,
      roles: [], roleAttention: new Map(), disabled: false, primaryBaselineAction: false,
      adoption: {
        ...adoptionStub,
        state: { ...adoptionStub.state, baseline: { pending: null, error: null } },
        isOutputOpen: () => false,
      },
    }));
    return Array.from(html.matchAll(/>(View (?:starting )?test results)<\/button>/g), ([, label]) => label);
  };
  assert.deepEqual(startingOutputButtons(startingCheck), ["View starting test results"]);
  assert.deepEqual(startingOutputButtons({ ...startingCheck, op_id: "d".repeat(32) }),
    ["View starting test results", "View test results"]);

  const discardNotice = "Highbay left the private branch highbay/fix-kept in place.";
  const reopenedDiscard = (message) => renderToStaticMarkup(React.createElement(WorkspaceAdoptionCards, {
    testRepair: { ...baseRepair, state: "discarded", message },
    roles: [], roleAttention: new Map(), adoption: adoptionStub,
    disabled: false, primaryBaselineAction: false,
  }));
  assert.equal(reopenedDiscard(undefined), "", "a completed discard without a leftover stays quiet");
  assert.equal(reopenedDiscard(discardNotice).split(discardNotice).length - 1, 1,
    "a reopened discard reports the leftover once, even without a repository readiness card");
  for (const reason of [baseRepair.reason, { type: "dependency_floor", value: { modules: [] } }]) {
    const blockedRepairHtml = renderToStaticMarkup(React.createElement(WorkspaceAdoptionCards, {
      testRepair: { ...baseRepair, reason },
      roles: [{ role: "test_repair", handle: "repair-1", state: "needs_you", attention: "permission", terminal_managed: true, availability: "running", has_terminal: true }],
      roleAttention: new Map([["repair-1", "permission"]]),
      adoption: adoptionStub,
      disabled: false,
      primaryBaselineAction: false,
      onRetryArchitect: () => {},
      onOpenTerminal: () => {},
      onNavigate: () => {},
      onRefresh: () => {},
    }));
    assert.match(blockedRepairHtml, /Open Test repair terminal/, `the ${reason.type} card names the worker it opens`);
  }

  // team.css constrains .channel-body grid track so long quoted parents ellipsize instead of overflowing.
  const teamCss = fs.readFileSync(path.join(dirname, "src/styles/team.css"), "utf8");
  assert.ok(/\.channel-body\s*\{[^}]*grid-template-columns:\s*minmax\(0,\s*1fr\);/s.test(teamCss),
    ".channel-body must set grid-template-columns: minmax(0, 1fr) so nowrap quotes never widen prose");
  assert.ok(/\.channel-body\s*\{[^}]*overflow-wrap:\s*break-word;/s.test(teamCss),
    ".channel-body must wrap unbroken quote and list text without shrinking scrollable table cells");

  // ProposalView: review_note blocker alongside open user decisions uses accurate heading and copy.
  const { ProposalView } = bundleModule("src/features/proposal/proposal-view.tsx");
  const proposalHtml = renderToStaticMarkup(React.createElement(ProposalView, {
    changeID: "chg-orders",
    revision: {
      change_id: "chg-orders",
      request_revision: "rev-1",
      summary: "Checkout order",
      status: "proposed",
      earlier_answer_reviews: [], question_carries: [],
    },
    snapshot: {
      subject_kind: "proposal",
      compared_with: "none",
      stale: false,
      refresh_state: "ready",
      proposal_flow_keys: [],
      areas: [],
      flows: [],
      service_contracts: [],
      pulse_streams: [],
      pulse_pools: [],
      services_views: [],
      system_context_views: [],
      trace_ticks: [],
      changes: [],
      based_on: [],
      agreed_predecessors: [],
      defects_to_recheck: [],
      design_docs: { files: [], has_modular_index: false, markdown_files: {}, decision_docs: {}, service_docs: {}, source_files: {}, refs: [] },
      decisions: [{
        key: "decline-price",
        assessment: openDecisionAssessment,
        prompt: "What happens when a buyer declines a revised quote?",
        architect_view: "Cancel or hold the order.",
        options: [{ label: "Cancel order", summary: "Cancels immediately.", no_structural_change: false, in_draft: false }],
      }],
      decision_removals: [],
      decision_answers: [],
      skeptic_findings: [{
        id: "f-decline",
        kind: "decision",
        title: "Unclear buyer refusal path",
        skeptic_view: "Needs an explicit refusal outcome.",
        stale_target: false,
        rechecks: [],
      }],
      agreement: {
        state: "blocked",
        blockers: [{ kind: "review_note", target_key: "f-decline", message: "Needs linked decision" }],
      },
    },
    decisionKey: undefined,
    designUpdates: [],
    questionsToAnswer: new Set(["decline-price"]),
    original: React.createElement("p", null, "Original request"),
    disabled: false,
    error: null,
    draft: { choice: "", words: "" },
    activeNote: null,
    sendingNote: false,
    onDraft: () => {},
    agreement: {
      state: "blocked",
      prominent: false,
      disabled: true,
      pending: false,
      launchUnavailable: false,
      updating: false,
      includes: [],
      newServiceCode: [],
      waiting: { notReady: [], changed: [], unreadable: [], missing: [] },
      coverage: { flows: [], affectedFlowKeys: new Set(), changeID: "chg-orders", revision: "rev-1" },
      onNavigate: () => {},
      onAgree: () => {},
    },
    walkFlows: [],
    walkAddress: (walk) => ({ kind: "change", id: "chg-orders", proposal: { revision: "rev-1", walk } }),
    designAddress: (design) => ({ kind: "project-design", design }),
    overviewAddress: { kind: "change", id: "chg-orders", proposal: { revision: "rev-1" } },
    onNavigate: () => {},
    onDecision: () => {},
    reviewOpen: false,
    onToggleReview: () => {},
    onAnswer: () => {},
    replacingBuild: false,
    onCorrect: () => {},
    onDraftNote: () => {},
    onCancelNote: () => {},
    onSendNote: () => {},
  }));
  assert.ok(proposalHtml.includes("Also pending before agreement") && !proposalHtml.includes("Waiting on the Architect"),
    "ProposalView avoids contradictory Waiting on the Architect heading while user decisions are open");
  assert.ok(proposalHtml.includes("Design review item still needs to be linked to a decision: Unclear buyer refusal path"),
    "ProposalView describes review_note blocker accurately even when a decision is already visible");
  assert.equal(proposalHtml.includes("The Architect needs to add a question for:"), false);

  // DecisionStepper (#5011): reopened decision whose prior choice is now modeled
  // shows its commitment and can be confirmed by choosing the modeled option.
  const { DecisionStepper } = bundleModule("src/features/proposal/decision-stepper.tsx");
  const reopenedItem = {
    key: "decline-price",
    text: "What happens when a buyer declines a revised quote?",
    fromFlow: true,
    answer: "Cancel the order",
    answerStatus: "options_updated",
    decision: {
      key: "decline-price",
      assessment: { standing: { kind: "recorded_here" } },
      prompt: "What happens when a buyer declines a revised quote?",
      architect_view: "Choose how declined revisions conclude.",
      options: [
        {
          label: "Cancel the order",
          summary: "Ends the order immediately.",
          commitment: "Declining a revised quote marks the order canceled and releases reserved stock.",
          draft: false,
          no_structural_change: true,
          in_draft: true,
          deltas: [],
        },
        {
          label: "Hold for review",
          summary: "Keeps the order open.",
          commitment: "Declining a revised quote pauses fulfillment until support follows up.",
          draft: false,
          no_structural_change: true,
          in_draft: false,
          deltas: [],
        },
      ],
    },
  };
  const confirmHtml = renderToStaticMarkup(React.createElement(DecisionStepper, {
    changeID: "chg-orders",
    revision: { change_id: "chg-orders", request_revision: "rev-2", summary: "Checkout order", status: "proposed", earlier_answer_reviews: [], question_carries: [] },
    snapshot: {
      subject_kind: "proposal",
      compared_with: "none",
      stale: false,
      refresh_state: "ready",
      proposal_flow_keys: [],
      areas: [],
      flows: [],
      service_contracts: [],
      pulse_streams: [],
      pulse_pools: [],
      services_views: [],
      system_context_views: [],
      trace_ticks: [],
      changes: [],
      based_on: [],
      agreed_predecessors: [],
      defects_to_recheck: [],
      design_docs: { files: [], has_modular_index: false, markdown_files: {}, decision_docs: {}, service_docs: {}, source_files: {}, refs: [] },
      decisions: [reopenedItem.decision],
      decision_removals: [],
      decision_answers: [{ decision_key: "decline-price", answer: "Cancel the order", status: "options_updated" }],
      skeptic_findings: [],
    },
    questions: [reopenedItem],
    unanswered: [reopenedItem],
    focusedKey: undefined,
    activeKey: "decline-price",
    draft: { choice: "", words: "" },
    disabled: false,
    previewOpen: false,
    onSelectKey: () => {},
    onDraftForKey: () => {},
    onBatchAnswer: () => {},
    onTogglePreview: () => {},
    previewTriggerRef: { current: null },
  }));
  assert.ok(!confirmHtml.includes("is now modeled in this draft"),
    "a finalized option matching the prior choice no longer reopens it for confirmation");
  assert.ok(confirmHtml.includes("changed in this revision. Choose an option below to continue"),
    "a genuinely reopened choice explains that it changed in this revision");
  assert.ok(confirmHtml.includes("Declining a revised quote marks the order canceled and releases reserved stock."),
    "concrete commitment text is shown alongside summary before confirmation");
  assert.ok(confirmHtml.includes('class="ui-question-pick"'));
  assert.equal(confirmHtml.split("In this draft").length - 1, 1,
    "only the applied choice is in the draft when both options keep the same structure");
  assert.ok(!confirmHtml.includes('role="radio"') && !confirmHtml.includes("Confirm implementation"));

  const changedItem = {
    ...reopenedItem,
    answerStatus: "superseded",
    decision: {
      ...reopenedItem.decision,
      options: reopenedItem.decision.options.map((option) => ({ ...option, in_draft: false })),
    },
  };
  const changedHtml = renderToStaticMarkup(React.createElement(DecisionStepper, {
    changeID: "chg-orders",
    revision: { change_id: "chg-orders", request_revision: "rev-2", summary: "Checkout order", status: "proposed", earlier_answer_reviews: [], question_carries: [] },
    snapshot: {
      subject_kind: "proposal",
      compared_with: "none",
      stale: false,
      refresh_state: "ready",
      proposal_flow_keys: [],
      areas: [],
      flows: [],
      service_contracts: [],
      pulse_streams: [],
      pulse_pools: [],
      services_views: [],
      system_context_views: [],
      trace_ticks: [],
      changes: [],
      based_on: [],
      agreed_predecessors: [],
      defects_to_recheck: [],
      design_docs: { files: [], has_modular_index: false, markdown_files: {}, decision_docs: {}, service_docs: {}, source_files: {}, refs: [] },
      decisions: [changedItem.decision],
      decision_removals: [],
      decision_answers: [{ decision_key: "decline-price", answer: changedItem.answer, status: changedItem.answerStatus }],
      skeptic_findings: [],
    },
    questions: [changedItem],
    unanswered: [changedItem],
    focusedKey: undefined,
    activeKey: "decline-price",
    draft: { choice: "", words: "" },
    disabled: false,
    previewOpen: false,
    onSelectKey: () => {},
    onDraftForKey: () => {},
    onBatchAnswer: () => {},
    onTogglePreview: () => {},
    previewTriggerRef: { current: null },
  }));
  assert.ok(changedHtml.includes("changed in this revision"), "changed options prompt explains revision change");
  assert.equal(changedHtml.includes("In this draft"), false, "superseded choices have no draft badge");
  assert.equal(changedHtml.includes("Confirm implementation"), false, "changed options do not offer Confirm implementation");

  // buildServices + buildStageWorkers + buildBarStatus:
  // server-computed target.worker_blockers and phase govern top-bar pill, service rows, and Tester status.
  const { buildBarStatus, buildServices, buildStageWorkers, buildStageWork } = bundleModule("src/features/build/build-model.ts");
  const { WorkspaceBar } = bundleModule("src/ui/workspace-bar.tsx");
  const openBuildFixture = { change_id: "chg-orders", request_revision: "rev-1", total_slices: 1, checked_slices: 0 };
  const targetFixture = {
    target: { id: "tgt-1", agreements: [{ change_id: "chg-orders", request_revision: "rev-1" }] },
    paused: false,
    setup: { progress: { state: "ready" } },
    phase: "implementing",
    worker_blockers: [],
    running_attached_workers: [],
  };
  const blockedTargetFixture = {
    ...targetFixture,
    worker_blockers: [
      { worker: { role: "builder", handle: "builder-1", service_key: "orders" }, blocker: { kind: "needs_attention", reason: "error" } },
      { worker: { role: "test_writer", handle: "tester-1" }, blocker: { kind: "needs_attention", reason: "permission" } },
    ],
  };
  const savedBuildFixture = {
    state: "started",
    target_progress: { target: { id: "tgt-1", agreements: [{ change_id: "chg-orders", request_revision: "rev-1" }] } },
    slices: [{ id: "orders", service_key: "orders", state: "active", worker_handle: "builder-1", conflict_paths: [] }],
    test_writer: { tests: { state: "assigned" } },
  };
  const blockedBuilderRole = {
    role: "builder", handle: "builder-1", service_key: "orders", active_change_id: "chg-orders",
    state: "error", attention: "none", assignment: "unread", has_terminal: true, terminal_managed: true, availability: "running",
  };
  const blockedTesterRole = {
    role: "test_writer", handle: "tester-1", active_change_id: "chg-orders",
    state: "needs_you", attention: "permission", assignment: "nothing_owed", has_terminal: true, terminal_managed: true, availability: "running",
  };
  const unrelatedArchitect = {
    role: "guide", handle: "guide-1", active_change_id: "chg-other",
    state: "needs_you", attention: "permission", assignment: "unread", has_terminal: true, terminal_managed: true, availability: "running",
  };
  const unrelatedTester = {
    role: "test_writer", handle: "tester-old", active_change_id: "chg-other",
    state: "needs_you", attention: "permission", assignment: "unread", has_terminal: true, terminal_managed: true, availability: "running",
  };

  const blockedRows = buildServices(blockedTargetFixture, savedBuildFixture);
  assert.equal(blockedRows[0].attention, true, "server needs_attention error blocker marks service row as attention");
  assert.equal(blockedRows[0].detail, "Needs you");

  const blockedStageWorkers = buildStageWorkers(blockedTargetFixture, savedBuildFixture, [blockedBuilderRole, blockedTesterRole]);
  assert.equal(blockedStageWorkers.testerStatus?.label, "Needs you",
    "server needs_attention permission blocker updates Acceptance tests label from Writing tests");
  assert.equal(blockedStageWorkers.testerStatus?.attention, true);
  assert.equal(blockedStageWorkers.testerStatus?.active, false);

  const acceptedSaved = { ...savedBuildFixture, test_writer: { tests: { state: "accepted" } } };
  const acceptedWorkers = buildStageWorkers(blockedTargetFixture, acceptedSaved, [blockedTesterRole]);
  assert.equal(acceptedWorkers.testerStatus?.label, "Tests accepted",
    "accepted test result is never overwritten by worker blockers");
  assert.equal(acceptedWorkers.testerStatus?.ready, true);

  // Checked service rows stay settled even if worker_blockers still carries an older entry.
  const twoSliceSaved = {
    ...savedBuildFixture,
    slices: [
      { id: "shipments", service_key: "shipments", state: "checked", conflict_paths: [] },
      { id: "notifications", service_key: "notifications", state: "active", conflict_paths: [] },
    ],
  };
  const checkedRows = buildServices(
    {
      ...targetFixture,
      worker_blockers: [{ worker: { role: "builder", handle: "builder-shipments", service_key: "shipments" }, blocker: { kind: "ended_managed" } }],
    },
    twoSliceSaved,
  );
  assert.equal(checkedRows[0].checked, true);
  assert.equal(checkedRows[0].attention, false, "already-checked service row stays settled");
  assert.equal(checkedRows[1].active, true, "unchecked active sibling row stays active");

  // Top-bar pill: server worker_blockers raises amber attention; autonomous verification failure/repair stays calm.
  const plain = (value) => JSON.parse(JSON.stringify(value));
  assert.deepEqual(
    plain(buildBarStatus(openBuildFixture, blockedTargetFixture, savedBuildFixture, [blockedBuilderRole, blockedTesterRole], new Set())),
    { label: "Build needs attention", attention: true, pulse: false },
    "top-bar build pill reflects server worker_blockers instead of claiming green Building",
  );
  assert.deepEqual(
    plain(buildBarStatus(openBuildFixture, { ...blockedTargetFixture, phase: "verifying", verification: { latest_attempt: { number: 1, run_id: "r1", target_id: "tgt-1", state: "running", inputs_current: true, accepted_at: "2026-12-09T12:00:00Z", failure_reasons: [] } } }, savedBuildFixture, [blockedTesterRole], new Set())),
    { label: "Verifying", attention: false, pulse: true },
    "active verification takes precedence over worker blockers in top-bar pill",
  );
  assert.deepEqual(
    plain(buildBarStatus(openBuildFixture, { ...targetFixture, phase: "verification_failed" }, savedBuildFixture, [], new Set())),
    { label: "Repairing", attention: false, pulse: false },
    "autonomous verification failure stays calm in top-bar pill instead of raising amber attention",
  );
  assert.deepEqual(
    plain(buildBarStatus(openBuildFixture, { ...targetFixture, phase: "repairing" }, savedBuildFixture, [
      { ...blockedBuilderRole, state: "working", attention: "none" },
    ], new Set([blockedBuilderRole.handle]))),
    { label: "Repairing", attention: false, pulse: true },
    "autonomous repair stays calm and pulses while managed Builder is working",
  );
  assert.deepEqual(
    plain(buildBarStatus(openBuildFixture, targetFixture, savedBuildFixture, [unrelatedArchitect, unrelatedTester],
      new Set([unrelatedArchitect.handle, unrelatedTester.handle]))),
    { label: "Building", attention: false, pulse: false },
    "unrelated Architect or prior-change Tester never flips top-bar build pill or causes false pulse",
  );

  const attentionBarHtml = renderToStaticMarkup(React.createElement(WorkspaceBar, {
    project: "Commerce",
    subject: "Checkout order",
    reviewCount: 1,
    statusUnknown: false,
    disconnected: false,
    address: { kind: "project" },
    buildStatus: "Build needs attention",
    buildAddress: { kind: "change", id: "chg-orders" },
    buildStatusAttention: true,
    showAgents: true,
    agentsOpen: false,
    onAgents: () => {},
    onNavigate: () => {},
    onNewChange: () => {},
    onSupport: () => {},
    onReference: () => {},
  }));
  assert.ok(attentionBarHtml.includes('class="workspace-run" data-attention="true"') && attentionBarHtml.includes("Build needs attention"),
    "WorkspaceBar renders amber attention state on the top-bar build pill");

  // WorkspaceBuildStage renders blocked service and Tester detail cards with attention (not Being built / Writing tests).
  const { WorkspaceBuildStage } = bundleModule("src/workspace-build-stage.tsx");
  const blockedBuildHtml = renderToStaticMarkup(React.createElement(WorkspaceBuildStage, {
    adoption: { state: { evidence: null } },
    heading: "Building the service",
    buildTitle: "Checkout order",
    buildAddress: { kind: "change", id: "chg-orders" },
    buildVerdict: undefined,
    missingAgreementTitle: false,
    agreementRow: () => ({ id: "k1", title: "Checkout order", address: { kind: "change", id: "chg-orders" } }),
    included: [{ id: "k1", title: "Checkout order", address: { kind: "change", id: "chg-orders" } }],
    waitingAgreements: [],
    work: buildStageWork(blockedTargetFixture, savedBuildFixture, [blockedBuilderRole, blockedTesterRole], []),
    buildDesign: null,
    testFindings: null,
    testFindingsError: undefined,
    buildError: undefined,
    subjectError: null,
    buildBusy: false,
    disconnected: false,
    workspace: {
      version: "v1",
      open_build: { ...openBuildFixture, target_progress: blockedTargetFixture },
      team: { team: "commerce", channel: "#commerce", chorus_status: "connected", max_parallel_builders: 1, saved_choices: {}, dismissed_notices: [], recent_messages: [], roles: [blockedBuilderRole, blockedTesterRole] },
      designing: [], merged: [], waiting: [], unreadable: [], ready_proposals: [], ready_agreements: [],
      waiting_agreements: [], preparing_agreements: [], set_aside_agreements: [], agreement_summaries: [], checkable_merges: [],
    },
    serviceTitles: new Map(),
    singleServiceKey: "orders",
    agents: {
      state: { open: false, tab: "channel", visibleTerminalHandle: undefined },
      openChannel: () => {},
      focusAgentInChannel: () => {},
      toggleTerminal: () => {},
      openTerminal: () => {},
      replyToMessage: () => {},
    },
    onNavigate: () => {},
    onRefresh: () => {},
    onUpdateBuild: () => {},
  }));
  assert.ok(
    blockedBuildHtml.includes('data-status="attention"') &&
    blockedBuildHtml.includes("Agent error") &&
    (blockedBuildHtml.match(/Needs you/g) ?? []).length >= 2 &&
    !blockedBuildHtml.includes("Writing tests"),
    "blocked service and Tester rows replace active Building / Writing tests labels with attention status",
  );

  // verdictRunKey keeps tab switches on the same run flicker-free while separating earlier runs.
  const { verdictRunKey } = bundleModule("src/workspace-route.ts");
  assert.equal(
    verdictRunKey({ kind: "verdict", id: "chg-1", runID: "run-1" }),
    verdictRunKey({ kind: "verdict", id: "chg-1", runID: "run-1", tab: "try" }),
    "switching Overview -> Try it live keeps the same run key",
  );
  assert.equal(
    verdictRunKey({ kind: "verdict", id: "chg-1", runID: "run-1" }),
    verdictRunKey({ kind: "verdict", id: "chg-1", runID: "run-1", tab: "evidence" }),
    "switching Overview -> Evidence & runs on the current run keeps the same run key",
  );
  assert.notEqual(
    verdictRunKey({ kind: "verdict", id: "chg-1", runID: "run-1", tab: "evidence" }),
    verdictRunKey({ kind: "verdict", id: "chg-1", runID: "run-1", tab: "evidence", evidenceRunID: "run-0" }),
    "selecting an earlier run in Evidence & runs changes the run key",
  );
});

test("SplitPane resizes Contracts, Goa source, Design doc, and Overviews and dock publishes sticky metrics", async () => {
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const React = uiRequire("react");
  const jsxRuntime = uiRequire("react/jsx-runtime");
  const { renderToStaticMarkup } = uiRequire("react-dom/server");
  const bundleModule = (entry, globals = {}) => {
    const built = buildSync({
      entryPoints: [path.join(dirname, entry)],
      bundle: true,
      format: "cjs",
      platform: "node",
      write: false,
      external: ["react", "react/jsx-runtime", "react-dom", "radix-ui", "@radix-ui/*", "@xterm/*", "@goadesign/model-viewer"],
    });
    const mod = { exports: {} };
    vm.runInNewContext(built.outputFiles[0].text, {
      module: mod,
      exports: mod.exports,
      URL,
      URLSearchParams,
      Intl,
      TextEncoder,
      navigator: { platform: "MacIntel" },
      ...globals,
      require(name) {
        if (name === "react") return React;
        if (name === "react/jsx-runtime") return jsxRuntime;
        if (name === "@goadesign/model-viewer") {
          return { ModelViewer: React.forwardRef(() => React.createElement("div", { className: "mdl-viewer" })) };
        }
        return uiRequire(name);
      },
    });
    return mod.exports;
  };

  const baseSnapshot = {
    subject_kind: "proposal",
    compared_with: "none",
    stale: false,
    refresh_state: "ready",
    proposal_view_key: "services",
    proposal_flow_keys: ["checkout"],
    areas: [],
    flows: [{
      key: "checkout",
      title: "Checkout order",
      story: "Order checkout",
      description: "Processes a customer order.",
      steps: [{
        key: "step-1",
        summary: "Accept order",
        after: [],
        calls: [],
        assumptions: [],
        decisions: [],
      }],
      branches: [],
      examples: [{ key: "ex-1", title: "Valid order", input: "Customer submits order", expect: "Order is saved" }],
    }],
    service_contracts: [{
      service_key: "orders",
      title: "Orders",
      description: "Owns customer orders.",
      transports: ["http"],
      owned_state: ["orders"],
      area_keys: [],
      methods: [],
      clients: [],
      publishes: [],
      subscribes: [],
      dispatches: [],
      processes: [],
      types: [],
      agents: [],
      agent_tools: [],
    }],
    pulse_streams: [],
    pulse_pools: [],
    services_views: [{ view_key: "services", title: "Services", diagram: { nodes: [], edges: [], groups: [] } }],
    system_context_views: [],
    trace_ticks: [],
    changes: [],
    based_on: [],
    agreed_predecessors: [],
    defects_to_recheck: [],
    design_docs: {
      files: ["docs/design/index.md"],
      has_modular_index: true,
      markdown_files: { "docs/design/index.md": "# System\n\n## Overview\n\nOrders service.\n" },
      decision_docs: {},
      service_docs: {},
      source_files: { "design/orders.go": "package design\n\nvar _ = Service(\"orders\", func() {})\n" },
      refs: [],
    },
    decisions: [],
    decision_removals: [],
    decision_answers: [],
    skeptic_findings: [],
    diagnostics: [],
  };
  const addr = (position) => ({ kind: "change", id: "chg-orders", proposal: { revision: "rev-1", design: position } });
  const noop = () => {};

  const { ContractsView } = bundleModule("src/features/inspect/contracts-view.tsx");
  const contractsHtml = renderToStaticMarkup(React.createElement(ContractsView, {
    snapshot: baseSnapshot,
    position: { kind: "contracts", serviceKey: "orders" },
    address: addr,
    onNavigate: noop,
  }));
  assert.ok(contractsHtml.includes('class="ui-split-pane" data-layout="content"'),
    "ContractsView uses content SplitPane");
  assert.ok(contractsHtml.includes('aria-label="Resize contracts list and detail panes"'),
    "ContractsView renders accessible SplitPane separator");

  const { DesignDocument } = bundleModule("src/features/inspect/design-document.tsx");
  const docHtml = renderToStaticMarkup(React.createElement(DesignDocument, {
    snapshot: baseSnapshot,
    position: { kind: "document", file: "docs/design/index.md" },
    address: addr,
    onNavigate: noop,
  }));
  assert.ok(docHtml.includes('class="ui-split-pane" data-layout="content"'),
    "DesignDocument uses content SplitPane");
  assert.ok(docHtml.includes('aria-label="Resize design document navigation and reading panes"'),
    "DesignDocument renders accessible SplitPane separator");

  const { SourceView } = bundleModule("src/features/inspect/source-view.tsx");
  const sourceNoOutlineHtml = renderToStaticMarkup(React.createElement(SourceView, {
    snapshot: baseSnapshot,
    position: { kind: "source", file: "design/orders.go" },
    address: addr,
    onNavigate: noop,
    request: async () => ({ ok: false, status: 500 }),
    onRefresh: noop,
  }));
  assert.ok(sourceNoOutlineHtml.includes('class="ui-split-pane" data-layout="workbench"') &&
    !sourceNoOutlineHtml.includes('data-single="true"') &&
    sourceNoOutlineHtml.includes('class="goa-source-rail"'),
    "SourceView renders docked Files workbench SplitPane immediately before outline index loads");

  const { ProposalView } = bundleModule("src/features/proposal/proposal-view.tsx");
  const proposalHtml = renderToStaticMarkup(React.createElement(ProposalView, {
    changeID: "chg-orders",
    revision: { change_id: "chg-orders", request_revision: "rev-1", summary: "Checkout order", status: "proposed", earlier_answer_reviews: [], question_carries: [] },
    snapshot: {
      ...baseSnapshot,
      agreement: { state: "ready", blockers: [] },
    },
    decisionKey: undefined,
    designUpdates: [],
    questionsToAnswer: new Set(),
    original: null,
    draft: { choice: "", words: "" },
    disabled: false,
    error: null,
    activeNote: null,
    sendingNote: false,
    agreement: {
      state: "ready",
      prominent: true,
      disabled: false,
      pending: false,
      launchUnavailable: false,
      updating: false,
      includes: [],
      newServiceCode: [{
        service_key: "refunds",
        title: "Refunds",
        implementation_dir: "services/refudns-api",
        command_dir: "services/refudns-api/cmd/run",
        code: "new",
      }],
      waiting: { notReady: [], changed: [], unreadable: [], missing: [] },
      coverage: { flows: baseSnapshot.flows, affectedFlowKeys: new Set(baseSnapshot.flows.map((flow) => flow.key)), changeID: "chg-orders", revision: "rev-1" },
      onNavigate: noop,
      onAgree: noop,
    },
    walkFlows: baseSnapshot.flows,
    designAddress: addr,
    overviewAddress: { kind: "change", id: "chg-orders", proposal: { revision: "rev-1" } },
    onNavigate: noop,
    walkAddress: (walk) => ({ kind: "change", id: "chg-orders", proposal: { revision: "rev-1", walk } }),
    onDecision: noop,
    reviewOpen: false,
    onToggleReview: noop,
    onDraft: noop,
    onAnswer: noop,
    replacingBuild: false,
  }));
  assert.ok(proposalHtml.includes('aria-label="Resize design overview and architecture panes"'),
    "Design Overview renders resizable SplitPane between flows and architecture");
  assertAppearsBefore(proposalHtml, "Agree and build", "Refunds: new code in",
    "the primary action keeps its position when the reserved paths change");
  assert.match(proposalHtml, /Refunds: new code in <code[^>]*>services\/refudns-api<\/code>/);
  assert.match(proposalHtml, /Refunds: command in <code[^>]*>services\/refudns-api\/cmd\/run<\/code>/);

  const { InspectView } = bundleModule("src/features/inspect/inspect-view.tsx");
  const inspectHtml = renderToStaticMarkup(React.createElement(InspectView, {
    snapshot: baseSnapshot,
    request: async () => ({ ok: false, status: 500 }),
    onRefresh: noop,
    position: { kind: "overview" },
    subject: { title: "Checkout order", changeID: "chg-orders", revision: "rev-1" },
    onNavigate: noop,
  }));
  assert.ok(inspectHtml.includes('aria-label="Resize flows list and detail panes"'),
    "Inspect Overview renders resizable SplitPane between flows list and detail");

  // Mounted Dock + mounted SourceView JSDOM proofs (#5110 / #5112):
  // 1) Dock wires syncWorkspaceDockMetrics on mount, updates on ResizeObserver,
  //    preserves last measured height on a 0-height read, and cleans up on unmount.
  // 2) SourceView keeps the same <pre> DOM node and scrollTop when an async outline
  //    arrives (never remounting) and never steals deliberate focus outside .goa-source
  //    on either outline arrival or deferred declaration resolution.
  const { JSDOM } = uiRequire("jsdom");
  const ReactDOM = uiRequire("react-dom");
  const { createRoot } = uiRequire("react-dom/client");
  const dom = new JSDOM("<!doctype html><html><body><div id='highbay-workspace-view'></div></body></html>", { url: "http://localhost/" });
  let observerCallback = null;
  let disconnected = false;
  let dockHeight = 348;
  class MockResizeObserver {
    constructor(cb) { observerCallback = cb; }
    observe() {}
    disconnect() { disconnected = true; }
  }
  const origGetRect = dom.window.HTMLElement.prototype.getBoundingClientRect;
  const originalOffsetHeight = Object.getOwnPropertyDescriptor(dom.window.HTMLElement.prototype, "offsetHeight");
  Object.defineProperty(dom.window.HTMLElement.prototype, "offsetHeight", {
    configurable: true,
    get() {
      return this.id === "highbay-agents" ? dockHeight : originalOffsetHeight.get.call(this);
    },
  });
  dom.window.scrollBy = () => {};
  dom.window.HTMLElement.prototype.getBoundingClientRect = function mockRect() {
    if (this.classList?.contains("goa-source-code")) return { height: 300, width: 700, top: 100, left: 0, bottom: 400, right: 700 };
    const lineNum = Number(this.getAttribute?.("data-line"));
    if (Number.isFinite(lineNum) && lineNum > 0) {
      const top = 100 + (lineNum - 1) * 20;
      return { height: 20, width: 600, top, left: 0, bottom: top + 20, right: 600 };
    }
    return origGetRect.call(this);
  };
  const prevGlobals = {
    window: globalThis.window,
    document: globalThis.document,
    HTMLElement: globalThis.HTMLElement,
    HTMLFormElement: globalThis.HTMLFormElement,
    SVGElement: globalThis.SVGElement,
    Element: globalThis.Element,
    Node: globalThis.Node,
    ResizeObserver: globalThis.ResizeObserver,
    getComputedStyle: globalThis.getComputedStyle,
    requestAnimationFrame: globalThis.requestAnimationFrame,
    cancelAnimationFrame: globalThis.cancelAnimationFrame,
  };
  const rafQueue = [];
  const mockRAF = (cb) => { rafQueue.push(cb); return rafQueue.length; };
  const mockCancelRAF = () => {};
  const flushRAF = () => {
    while (rafQueue.length > 0) {
      const fn = rafQueue.shift();
      fn(0);
    }
  };
  Object.assign(globalThis, {
    window: dom.window,
    document: dom.window.document,
    HTMLElement: dom.window.HTMLElement,
    HTMLFormElement: dom.window.HTMLFormElement,
    SVGElement: dom.window.SVGElement,
    Element: dom.window.Element,
    Node: dom.window.Node,
    ResizeObserver: MockResizeObserver,
    getComputedStyle: dom.window.getComputedStyle,
    requestAnimationFrame: mockRAF,
    cancelAnimationFrame: mockCancelRAF,
  });
  let root = null;
  try {
    const domGlobals = {
      window: dom.window,
      document: dom.window.document,
      HTMLElement: dom.window.HTMLElement,
      Element: dom.window.Element,
      Node: dom.window.Node,
      AbortController,
      ResizeObserver: MockResizeObserver,
      getComputedStyle: dom.window.getComputedStyle,
      requestAnimationFrame: mockRAF,
      cancelAnimationFrame: mockCancelRAF,
    };
    const { Dock } = bundleModule("src/ui/dock.tsx", domGlobals);
    const { SourceView: DomSourceView } = bundleModule("src/features/inspect/source-view.tsx", domGlobals);
    const host = dom.window.document.getElementById("highbay-workspace-view");
    root = createRoot(host);

    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
    // 1. Even without an Activity card list, Dock publishes and updates its height.
    React.act(() => {
      root.render(React.createElement(Dock, {
        open: true,
        label: "Agents",
        value: "activity",
        tabs: [{ id: "activity", label: "Activity", content: React.createElement("p", null, "No active work") }],
        onChange: noop,
        onClose: noop,
      }));
    });
    assert.equal(host.style.getPropertyValue("--workspace-dock-h"), "348px",
      "mounted Dock publishes its measured height into --workspace-dock-h on the workspace host");
    dockHeight = 460;
    observerCallback();
    assert.equal(host.style.getPropertyValue("--workspace-dock-h"), "460px",
      "mounted Dock updates --workspace-dock-h when ResizeObserver fires");
    dockHeight = 0;
    observerCallback();
    assert.equal(host.style.getPropertyValue("--workspace-dock-h"), "460px",
      "zero-height measurement preserves the last measured --workspace-dock-h");
    React.act(() => { root.render(null); });
    assert.equal(disconnected, true, "unmounting Dock disconnects ResizeObserver");
    assert.equal(host.style.getPropertyValue("--workspace-dock-h"), "",
      "unmounting Dock removes --workspace-dock-h from the workspace host");

    // 2. Real mounted SourceView preserves <pre> scrollTop and external composer focus when outline loads.
    const longSource = Array.from({ length: 90 }, (_, idx) => `// line ${idx + 1}`).join("\n");
    const sourceSnapshot = {
      ...baseSnapshot,
      change_id: "chg-orders",
      request_revision: "rev-1",
      design_docs: {
        ...baseSnapshot.design_docs,
        source_files: { "design/orders.go": longSource },
      },
    };
    let resolveIndex;
    const deferredRequest = () => new Promise((resolve) => { resolveIndex = resolve; });
    const channelTextarea = dom.window.document.createElement("textarea");
    channelTextarea.id = "project-channel-draft";
    dom.window.document.body.append(channelTextarea);

    React.act(() => {
      root.render(React.createElement(DomSourceView, {
        snapshot: sourceSnapshot,
        position: { kind: "source", file: "design/orders.go", line: 74 },
        address: addr,
        onNavigate: noop,
        request: deferredRequest,
        onRefresh: noop,
      }));
    });
    const preBefore = host.querySelector("pre.goa-source-code");
    assert.ok(preBefore !== null, "mounted SourceView renders code pane before outline loads");
    Object.defineProperty(preBefore, "scrollHeight", { configurable: true, value: 1800 });
    Object.defineProperty(preBefore, "clientHeight", { configurable: true, value: 300 });
    Object.defineProperty(preBefore, "scrollWidth", { configurable: true, value: 600 });
    Object.defineProperty(preBefore, "clientWidth", { configurable: true, value: 700 });
    flushRAF();
    const initialScrollTop = preBefore.scrollTop;
    assert.ok(initialScrollTop > 1000, "initial line 74 jump scrolls code pane into upper view");

    // User clicks into Project channel textarea and types while outline index is still in flight.
    channelTextarea.focus();
    assert.ok(dom.window.document.activeElement === channelTextarea, "channel textarea holds initial focus");

    await React.act(async () => {
      resolveIndex({
        ok: true,
        result: {
          target: { type: "revision", value: { change_id: "chg-orders", request_revision: "rev-1" } },
          services: [{ name: "orders", definition: { file: "design/orders.go", line: 74, column: 1 }, methods: [] }],
          types: [],
          symbols: [],
          references: [],
        },
      });
    });
    flushRAF();

    assert.ok(host.querySelector(".goa-source-outline") !== null, "outline appears once source index resolves");
    assert.ok(host.querySelector('[role="separator"]') !== null, "SplitPane renders resize handle once outline loads");
    const preAfter = host.querySelector("pre.goa-source-code");
    assert.ok(preAfter === preBefore,
      "outline arrival keeps the exact <pre> DOM node mounted instead of remounting and resetting scroll");
    assert.equal(preAfter.scrollTop, initialScrollTop,
      "outline arrival preserves the exact scrollTop for line 74");
    assert.ok(dom.window.document.activeElement === channelTextarea,
      "outline arrival never steals focus from a live Project channel draft outside .goa-source");

    // 3. Deferred declaration jump also scrolls into upper view without stealing external textarea focus.
    let resolveDecl;
    React.act(() => {
      root.render(null);
    });
    channelTextarea.focus();
    React.act(() => {
      root.render(React.createElement(DomSourceView, {
        snapshot: sourceSnapshot,
        position: { kind: "source", declaration: { service: "orders" } },
        address: addr,
        onNavigate: noop,
        request: () => new Promise((resolve) => { resolveDecl = resolve; }),
        onRefresh: noop,
      }));
    });
    await React.act(async () => {
      resolveDecl({
        ok: true,
        result: {
          target: { type: "revision", value: { change_id: "chg-orders", request_revision: "rev-1" } },
          services: [{ name: "orders", definition: { file: "design/orders.go", line: 74, column: 1 }, methods: [] }],
          types: [],
          symbols: [],
          references: [],
        },
      });
    });
    const declPre = host.querySelector("pre.goa-source-code");
    Object.defineProperty(declPre, "scrollHeight", { configurable: true, value: 1800 });
    Object.defineProperty(declPre, "clientHeight", { configurable: true, value: 300 });
    Object.defineProperty(declPre, "scrollWidth", { configurable: true, value: 600 });
    Object.defineProperty(declPre, "clientWidth", { configurable: true, value: 700 });
    flushRAF();
    assert.ok(declPre.scrollTop > 1000, "deferred declaration resolution scrolls line 74 into upper view");
    assert.ok(dom.window.document.activeElement === channelTextarea,
      "deferred declaration jump never steals focus from an active textarea outside .goa-source");

    // 4. An explicit cross-file jump still focuses its target line even when an external navigation button was last focused.
    const navButton = dom.window.document.createElement("button");
    navButton.textContent = "Nav";
    dom.window.document.body.append(navButton);
    navButton.focus();
    React.act(() => {
      root.render(React.createElement(DomSourceView, {
        snapshot: sourceSnapshot,
        position: { kind: "source", file: "design/orders.go", line: 12 },
        address: addr,
        onNavigate: noop,
        request: async () => ({ ok: false, status: 500 }),
        onRefresh: noop,
      }));
    });
    flushRAF();
    assert.equal(dom.window.document.activeElement?.getAttribute("data-line"), "12",
      "cross-file source jump still focuses its exact target line when focus was on a navigation button");
  } finally {
    if (root !== null) {
      React.act(() => { root.unmount(); });
    }
    delete globalThis.IS_REACT_ACT_ENVIRONMENT;
    for (const [k, v] of Object.entries(prevGlobals)) {
      if (v === undefined) delete globalThis[k];
      else globalThis[k] = v;
    }
    dom.window.close();
  }

  // Verify sticky rail stylesheets consume --sticky-top and --stage-avail-h rather than hardcoded 100dvh.
  for (const sheet of ["contracts.css", "design-doc.css", "overview.css", "goa-source.css"]) {
    const css = fs.readFileSync(path.join(dirname, "src/styles", sheet), "utf8");
    assert.ok(css.includes("var(--stage-avail-h)"), `${sheet} bounds heights via --stage-avail-h`);
    assert.equal(css.includes("calc(100dvh - var(--topbar-h)"), false,
      `${sheet} must not hardcode viewport height ignoring open dock`);
  }
});

test("Build auto-verify retry, single stage recovery owner, inline role restart, NeedsYou recovery, and truthful delivery status", async () => {
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const React = uiRequire("react");
  const jsxRuntime = uiRequire("react/jsx-runtime");
  const { renderToStaticMarkup } = uiRequire("react-dom/server");
  const bundleModule = (entry) => {
    const built = buildSync({
      entryPoints: [path.join(dirname, entry)],
      bundle: true,
      format: "cjs",
      platform: "node",
      write: false,
      external: ["react", "react/jsx-runtime", "react-dom", "@radix-ui/*", "@xterm/*", "@goadesign/model-viewer"],
    });
    const mod = { exports: {} };
    vm.runInNewContext(built.outputFiles[0].text, {
      module: mod,
      exports: mod.exports,
      URL,
      URLSearchParams,
      Intl,
      Date,
      require(name) {
        if (name === "react") return React;
        if (name === "react/jsx-runtime") return jsxRuntime;
        if (name === "@goadesign/model-viewer") {
          return { ModelViewer: React.forwardRef(() => React.createElement("div", { className: "mdl-viewer" })) };
        }
        return uiRequire(name);
      },
    });
    return mod.exports;
  };

  const buildModel = bundleModule("src/features/build/build-model.ts");
  const buildView = bundleModule("src/features/build/build-view.tsx");
  const buildStage = bundleModule("src/workspace-build-stage.tsx");
  const teamActivity = bundleModule("src/ui/team-activity.tsx");
  const projectView = bundleModule("src/features/project/project-view.tsx");
  const quickMsg = bundleModule("src/features/agents/quick-message.tsx");
  const conv = bundleModule("src/domain/conversation.ts");
  const agentsCtrlMod = bundleModule("src/workspace-agents-controller.ts");

  // 1. Persisted auto_verify_failure aligns BuildBar, pipeline Verify step, heading, and recovery CTA.
  const openBuild = {
    change_id: "chg-orders",
    request_revision: "rev-1",
    total_slices: 1,
    checked_slices: 1,
  };
  const failedAutoVerifyTarget = {
    target: { id: "tgt-1", project_commit: "abc123", agreements: [{ change_id: "chg-orders", request_revision: "rev-1" }] },
    paused: false,
    setup: { progress: { state: "ready" } },
    phase: "verification_blocked", worker_blockers: [],
    running_attached_workers: [],
    assembled_commit: "def456",
    auto_verify_failure: {
      reason: "Docker daemon is not running",
      failed_at: "2026-12-10T00:00:00Z",
    },
  };
  assert.equal(buildModel.activeAutoVerifyFailure(failedAutoVerifyTarget)?.reason, "Docker daemon is not running");
  assert.equal(
    buildModel.activeAutoVerifyFailure({ ...failedAutoVerifyTarget, paused: true }),
    undefined,
    "paused build does not present active auto_verify_failure",
  );
  assert.equal(
    buildModel.activeAutoVerifyFailure({ ...failedAutoVerifyTarget, verification: { latest_attempt: { run_id: "run-1", state: "running", inputs_current: true } } }),
    undefined,
    "running verification clears auto_verify_failure presentation",
  );
  assert.equal(
    buildModel.activeAutoVerifyFailure({ ...failedAutoVerifyTarget, verification: { latest_attempt: { run_id: "run-2", state: "failed", inputs_current: true } } }),
    undefined,
    "current failed verification run supersedes stale auto_verify_failure",
  );
  assert.equal(
    buildModel.activeAutoVerifyFailure({ ...failedAutoVerifyTarget, verification: { latest_attempt: { run_id: "run-3", state: "not_completed", inputs_current: true } } }),
    undefined,
    "current not_completed verification run supersedes stale auto_verify_failure",
  );
  assert.equal(
    buildModel.activeAutoVerifyFailure({ ...failedAutoVerifyTarget, verification: { latest_attempt: { run_id: "run-0", state: "failed", inputs_current: false } } })?.reason,
    "Docker daemon is not running",
    "non-current earlier verification run still surfaces active auto_verify_failure",
  );
  assert.deepEqual(
    JSON.parse(JSON.stringify(buildModel.buildBarStatus(openBuild, failedAutoVerifyTarget, null, [], new Set()))),
    { label: "Build needs attention", attention: true, pulse: false },
    "top bar signals Build needs attention without pulsing when automatic verification could not start",
  );
  assert.deepEqual(
    JSON.parse(JSON.stringify(buildModel.buildVerifySummary(
      failedAutoVerifyTarget.phase,
      failedAutoVerifyTarget.verification,
      buildModel.activeAutoVerifyFailure(failedAutoVerifyTarget),
    ))),
    { status: "attention", summary: "Could not start", pulse: false, settled: false },
  );
  assert.equal(buildModel.buildHeading(openBuild, failedAutoVerifyTarget), "Verification could not start");

  // WorkspaceBuildStage wires "Run verification now" to verify_build_target and shows inline error notices.
  const sentBuildOps = [];
  const stageProps = {
    workspace: {
      version: "v1",
      team: {
        team: "shop", channel: "#shop", chorus_status: "connected", max_parallel_builders: 1,
        saved_choices: {}, dismissed_notices: [], recent_messages: [], roles: [],
      },
      open_build: { ...openBuild, target_progress: failedAutoVerifyTarget },
      designing: [], merged: [], waiting: [], unreadable: [], ready_proposals: [], ready_agreements: [],
      waiting_agreements: [], preparing_agreements: [], set_aside_agreements: [], agreement_summaries: [], checkable_merges: [],
    },
    heading: buildModel.buildHeading(openBuild, failedAutoVerifyTarget),
    adoption: { state: { evidence: null } },
    buildTitle: "Orders",
    buildAddress: { kind: "change", id: "chg-orders" },
    missingAgreementTitle: false,
    agreementRow: (a) => ({ id: a.change_id, title: "Orders", address: { kind: "change", id: a.change_id } }),
    included: [{ id: "chg-orders", title: "Orders", address: { kind: "change", id: "chg-orders" } }],
    waitingAgreements: [],
    work: buildModel.buildStageWork(failedAutoVerifyTarget, null, [], []),
    buildError: "Docker daemon is still starting",
    subjectError: null,
    buildBusy: false,
    disconnected: false,
    agents: {
      state: { open: false, tab: "channel", visibleTerminalHandle: undefined },
      openChannel: () => {},
      focusAgentInChannel: () => {},
      toggleTerminal: () => {},
      replyToMessage: () => {},
    },
    companion: { openLiveTrial: () => {} },
    serviceTitles: new Map([["orders", "Orders"]]),
    singleServiceKey: "orders",
    onNavigate: () => {},
    onRefresh: () => {},
    onUpdateBuild: (op) => sentBuildOps.push(op),
  };
  const stageEl = buildStage.WorkspaceBuildStage(stageProps);
  assert.equal(stageEl.props.recovery.action, "Run verification now");
  assert.ok(stageEl.props.recovery.reason.includes("Automatic verification could not start: Docker daemon is not running"));
  stageEl.props.recovery.recover();
  assert.deepEqual(
    JSON.parse(JSON.stringify(sentBuildOps)),
    [{ operation: "verify_build_target", payload: { target_id: "tgt-1" } }],
  );
  const stageHtml = renderToStaticMarkup(stageEl);
  assert.ok(stageHtml.includes("Run verification now") && stageHtml.includes("Docker daemon is still starting"),
    "Build stage renders both retry button and inline rejected-retry error");

  const unreadableTarget = {
    ...failedAutoVerifyTarget, phase: "verification_unreadable", auto_verify_failure: undefined,
  };
  const unreadableStage = buildStage.WorkspaceBuildStage({
    ...stageProps,
    workspace: { ...stageProps.workspace, open_build: { ...openBuild, target_progress: unreadableTarget } },
    heading: buildModel.buildHeading(openBuild, unreadableTarget),
    work: {
      ...buildModel.buildStageWork(unreadableTarget, null, [], []),
      currentDetails: { approval: "evidence_unreadable", test_writer: { tests: { state: "accepted" } } },
    },
    buildError: undefined,
  });
  const unreadableHTML = renderToStaticMarkup(unreadableStage);
  assert.match(unreadableHTML, /Verification result unavailable/);
  assert.match(unreadableHTML, />Check again<\/button>/);
  assert.match(unreadableHTML, /Verify again, then approve the new run/);
  assert.doesNotMatch(unreadableHTML, /Verification is starting automatically|The build is no longer open/);
  unreadableStage.props.recovery.recover();
  assert.deepEqual(JSON.parse(JSON.stringify(sentBuildOps.at(-1))),
    { operation: "verify_build_target", payload: { target_id: "tgt-1" } });

  // BuildTestFindings stays channel-first without duplicating raw terminal buttons.
  const findingsHtml = renderToStaticMarkup(React.createElement(buildView.BuildTestFindings, {
    findings: ["Missing negative price case"],
    busy: false,
    onRetry: () => {},
    onMessageTester: () => {},
  }));
  assert.ok(findingsHtml.includes("Message Tester"));
  assert.equal(findingsHtml.includes("Open terminal"), false,
    "BuildTestFindings must not render duplicate raw Open terminal buttons");

  // 2. StageAttentionBanner, StageLiveRegion, and Build copy across all 4 real server error shapes.
  // Real crashed managed agents report has_terminal=false, terminal_managed=false once their process exits.
  const crashedManagedBuilder = {
    role: "builder", handle: "builder-billing", service_key: "billing",
    state: "error", attention: "none", assignment: "unread",
    has_terminal: false, terminal_managed: false, availability: "stopped",
  };
  const liveOscErrorBuilder = {
    role: "builder", handle: "builder-orders", service_key: "orders",
    state: "error", attention: "none", assignment: "nothing_owed",
    has_terminal: true, terminal_managed: true, availability: "running",
  };
  const attachedErrorGuide = {
    role: "guide", handle: "guide-1",
    state: "error", attention: "none", assignment: "no_work",
    has_terminal: true, terminal_managed: false, availability: "connected",
  };
  const nonConfigurableRepair = {
    role: "test_repair", handle: "repair-1",
    state: "error", attention: "none", assignment: "no_work",
    has_terminal: false, terminal_managed: false, availability: "stopped",
  };
  const settledErrorBuilder = {
    role: "builder", handle: "builder-settled", service_key: "billing",
    state: "error", attention: "none", assignment: "no_work",
    has_terminal: false, terminal_managed: false, availability: "stopped",
  };
  const settledErrorTester = {
    role: "test_writer", handle: "tester-settled",
    state: "error", attention: "none", assignment: "no_work",
    has_terminal: false, terminal_managed: false, availability: "stopped",
  };
  const settledErrorSkeptic = {
    role: "skeptic", handle: "skeptic-settled",
    state: "error", attention: "none", assignment: "no_work",
    has_terminal: false, terminal_managed: false, availability: "stopped",
  };
  const terminalQuestionTester = {
    role: "test_writer", handle: "tester-1",
    state: "needs_you", attention: "question", assignment: "nothing_owed",
    has_terminal: true, terminal_managed: true, availability: "running",
  };
  const noTerminalQuestionTester = { ...terminalQuestionTester, handle: "tester-2", has_terminal: false };
  const serviceTitles = new Map([["billing", "Billing"], ["orders", "Orders"]]);

  const { canInspectTerminal, serverRoleAttentionByHandle } = bundleModule("src/domain/roles.ts");
  assert.equal(canInspectTerminal({ ...crashedManagedBuilder, state: "ended" }), false,
    "a finished Builder with no terminal offers Start in Activity instead of appearing in the switcher");
  assert.equal(canInspectTerminal({ ...crashedManagedBuilder, state: "not_started" }), true,
    "the switcher still offers the first launch for an assigned Builder");
  assert.equal(canInspectTerminal(crashedManagedBuilder), true, "the switcher still offers error recovery");
  const twoSliceTarget = {
    ...failedAutoVerifyTarget,
    auto_verify_failure: undefined,
    assembled_commit: undefined,
  };
  const checkedBillingSaved = {
    state: "started",
    target_progress: twoSliceTarget,
    slices: [
      { service_key: "billing", state: "checked", worker_handle: "builder-billing-unknown", conflict_paths: [] },
      { service_key: "orders", state: "active", worker_handle: "builder-orders-working", conflict_paths: [] },
    ],
    test_writer: { tests: { state: "accepted" } },
  };
  const transientSettledRoles = [
    {
      role: "builder", handle: "builder-billing-unknown", service_key: "billing", active_change_id: "chg-orders",
      state: "error", attention: "none", assignment: "unknown", has_terminal: false, terminal_managed: false, availability: "stopped",
    },
    {
      role: "builder", handle: "builder-orders-working", service_key: "orders", active_change_id: "chg-orders",
      state: "working", attention: "none", assignment: "nothing_owed", has_terminal: true, terminal_managed: true, availability: "running",
    },
    {
      role: "test_writer", handle: "tester-accepted-unknown", active_change_id: "chg-orders",
      state: "error", attention: "none", assignment: "unknown", has_terminal: false, terminal_managed: false, availability: "stopped",
    },
  ];
  const settledHandles = buildModel.settledBuildWorkerHandles(twoSliceTarget, checkedBillingSaved, transientSettledRoles);
  assert.ok(settledHandles.has("builder-billing-unknown") && settledHandles.has("tester-accepted-unknown"),
    "settledBuildWorkerHandles identifies checked Builder and accepted Tester");
  assert.equal(settledHandles.has("builder-orders-working"), false,
    "settledBuildWorkerHandles never marks an active unchecked Builder as settled");
  const transientErrorWaiting = [
    { request: { type: "agent", value: { role: "builder", handle: "builder-billing-unknown", service_key: "billing", kind: "error", summary: "Agent session failed" } } },
    { request: { type: "agent", value: { role: "test_writer", handle: "tester-accepted-unknown", kind: "error", summary: "Agent session failed" } } },
  ];
  // A Builder whose running session reported an error says so beside the
  // Open terminal action that leads to that session.
  const errorDetailHtml = renderToStaticMarkup(React.createElement(buildView.BuildView, {
    heading: "0 of 2 services checked",
    phase: "implementing",
    workerActions: { restarting: false, message: () => {}, terminal: () => {}, restart: () => {} },
    services: [
      {
        id: "orders", title: "Orders", detail: "Reported an error", checked: false, attention: true,
        conflicts: [],
        builder: { ...liveOscErrorBuilder, active_change_id: "chg-orders" },
        activity: agentActivityFixture("builder-orders", "error").actor.value,
        blocker: {
          worker: { role: "builder", handle: "builder-orders", service_key: "orders" },
          blocker: { kind: "needs_attention", reason: "error" },
        },
      },
      {
        id: "billing", title: "Billing", detail: "Building", checked: false, active: true,
        conflicts: [], builder: transientSettledRoles[1],
      },
    ],
    workChangeIDs: new Set(["chg-orders"]),
    included: [{ id: "chg-orders", title: "Orders", address: { kind: "change", id: "chg-orders" } }],
    waiting: [],
    proposals: [],
    serviceTitles,
    onNavigate: () => {},
    busy: false,
  }));
  const ordersTerminalRow = errorDetailHtml.split('<div class="workspace-actions">').slice(1)
    .map((row) => row.split("</div>")[0]).find((row) => row.includes(">Open terminal<"));
  assert.ok(ordersTerminalRow?.includes("Agent error."),
    "the reported error reason sits with the Builder's Open terminal action");

  // 3. AgentsController tracks per-role restarting state, preserves another role's error,
  // and clears restart errors on recovery or matching startModelRole.
  const restartRequests = [];
  let failRestart = true;
  let failStart = false;
  const ctrl = agentsCtrlMod.createAgentsController({
    request: async (op, payload) => {
      restartRequests.push({ op, payload });
      if (op === "restart_team_role" && failRestart) return { ok: false, kind: "server", message: "herdr-core refused restart" };
      if (op === "start_team_role" && failStart) return { ok: false, kind: "server", message: "Could not read launch options" };
      if (op === "list_team_agent_options" || op === "list_team_installed_agents") return {
        ok: true, result: { agents: [], build_roles: ["builder", "test_writer"], suggested_choices: {} },
      };
      return { ok: true, result: {} };
    },
    refresh: async () => true,
    render: () => {},
    canAct: () => true,
    isSessionActive: () => true,
  });
  await ctrl.restartTerminal(crashedManagedBuilder);
  assert.deepEqual(
    JSON.parse(JSON.stringify(restartRequests[0])),
    { op: "restart_team_role", payload: { role: "builder", service_key: "billing" } },
  );
  assert.equal(ctrl.state.restartingHandle, null);
  assert.equal(ctrl.state.restartFailure?.handle, "builder-billing");
  assert.equal(ctrl.state.restartFailure?.message, "herdr-core refused restart");
  failRestart = false;
  await ctrl.restartTerminal(liveOscErrorBuilder);
  assert.equal(ctrl.state.restartFailure?.handle, "builder-billing",
    "restarting another role must not clear Billing's visible restart error");
  assert.equal(ctrl.state.restartFailure?.message, "herdr-core refused restart");
  const crashedBillingWaiting = [
    { request: { type: "agent", value: { role: "builder", handle: "builder-billing", service_key: "billing", kind: "error", summary: "Agent session failed" } } },
  ];
  ctrl.reconcileRoles([crashedManagedBuilder], crashedBillingWaiting);
  assert.equal(ctrl.state.restartFailure?.handle, "builder-billing",
    "reconcileRoles preserves restart error while role still owes error recovery");
  ctrl.reconcileRoles([{ ...crashedManagedBuilder, state: "starting" }], []);
  assert.equal(ctrl.state.restartFailure, null,
    "reconcileRoles clears restart error once role leaves error state");
  failRestart = true;
  await ctrl.restartTerminal(crashedManagedBuilder);
  assert.equal(ctrl.state.restartFailure?.handle, "builder-billing");
  await ctrl.startModelRole("builder", "orders");
  assert.equal(ctrl.state.restartFailure?.handle, "builder-billing",
    "startModelRole for a different service preserves Billing's restart error");
  await ctrl.startModelRole("builder", "billing");
  assert.equal(ctrl.state.restartFailure, null,
    "startModelRole for the same role/service clears its restart error");

  // Refreshing installed options does not retry a refused start. The same
  // role and service clear their own feedback once Start succeeds.
  failStart = true;
  const refusedStart = ctrl.startModelRole("builder", "billing");
  const failedStartTarget = { kind: "start", role: "builder", serviceKey: "billing" };
  assert.deepEqual(JSON.parse(JSON.stringify(ctrl.state.pendingModelAction)), failedStartTarget);
  await refusedStart;
  assert.equal(ctrl.state.pendingModelAction, null);
  const failedStart = { target: failedStartTarget, message: "Could not read launch options" };
  assert.deepEqual(JSON.parse(JSON.stringify(ctrl.state.modelActionFailure)), failedStart);
  await ctrl.refreshPickerOptions();
  assert.deepEqual(JSON.parse(JSON.stringify(ctrl.state.modelActionFailure)), failedStart);
  failStart = false;
  await ctrl.startModelRole("builder", "billing");
  assert.equal(ctrl.state.modelActionFailure, null);

  const saving = ctrl.saveModelChoice("builder", { client: "codex", program: "/bin/codex", yolo: false });
  assert.deepEqual(JSON.parse(JSON.stringify(ctrl.state.pendingModelAction)), { kind: "model", role: "builder" });
  await saving;
  assert.equal(ctrl.state.pendingModelAction, null);

  // A healthy managed terminal can refuse a restart from Models while its
  // current process is still running or after it has already been removed.
  const models = bundleModule("src/features/agents/models-view.tsx");
  const preferredBuilder = { client: "codex", program: "/bin/codex", yolo: false };
  const healthyBuilder = {
    ...liveOscErrorBuilder, state: "working",
    launched: { ...preferredBuilder, skip_permissions: true },
  };
  const stoppedBuilder = {
    ...healthyBuilder, state: "idle", has_terminal: false,
    terminal_managed: false, availability: "stopped",
  };
  const renderModelSettings = (roles) => renderToStaticMarkup(React.createElement(models.ModelsView, {
    team: {
      roles, saved_choices: { builder: preferredBuilder },
      max_parallel_builders: 1,
    },
    options: {
      agents: [{ client: "codex", program: "/bin/codex", title: "Codex",
        models: [], launch_options_status: "reported", yolo_supported: false }],
      build_roles: ["builder", "test_writer"], suggested_choices: {},
    },
    draft: {}, roleAttention: new Map(), serviceTitles, discoveryError: null,
    actionFailure: ctrl.state.modelActionFailure, pendingAction: ctrl.state.pendingModelAction,
    restartFailure: ctrl.state.restartFailure, refreshing: false, working: false,
  }));
  const renderModels = (builder) => {
    const html = renderModelSettings([builder, crashedManagedBuilder]);
    // Associate each refusal with its visible retry row rather than matching
    // the order of strings anywhere in the dialog.
    return html.split('<div class="model-pending-line">').slice(1).map((line) => line.split("</div>")[0]);
  };
  const modelStatuses = (html) => Array.from(html.matchAll(/<span class="model-status">([^<]+)<\/span>/g), (match) => match[1]);
  const launchingGuide = {
    ...attachedErrorGuide, availability: "unknown", state: "starting", attention: "none", has_terminal: false,
  };
  const launchingBuilder = { ...stoppedBuilder, availability: "unknown", state: "starting" };
  const startingModels = renderModelSettings([launchingGuide, launchingBuilder]);
  assert.equal(modelStatuses(startingModels).filter((label) => label === "Starting…").length, 2,
    "Models shows both confirmed launches before their terminals appear");
  assert.doesNotMatch(startingModels, />Start(?: Architect| Builder)/,
    "an in-flight launch cannot be started again in Models");
  const erroredModels = renderModelSettings([attachedErrorGuide, liveOscErrorBuilder]);
  assert.ok(modelStatuses(erroredModels).includes("Reported an error · Your attached session"),
    "Models shows the observed error alongside the attached Architect's session identity");
  assert.ok(modelStatuses(erroredModels).includes("Reported an error"),
    "the only live Builder reports its error instead of a running count");
  assert.doesNotMatch(erroredModels, />Restart(?: Architect| Orders)<|>Start(?: Architect| Builder)/,
    "an error on a completed assignment offers no recovery action in Models");
  const anotherRunningBuilder = { ...healthyBuilder, handle: "builder-billing", service_key: "billing" };
  assert.ok(modelStatuses(renderModelSettings([launchingBuilder, anotherRunningBuilder]))
    .includes("1 running · 1 starting"), "a pending launch leaves the running count truthful");
  const mixedModels = renderModelSettings([liveOscErrorBuilder, anotherRunningBuilder]);
  assert.ok(modelStatuses(mixedModels).includes("1 running · 1 reported an error"),
    "the count lists the other running Builder separately from the one reporting an error");
  const attachedBuilder = {
    ...anotherRunningBuilder, availability: "connected", terminal_managed: false, launched: undefined, attached_client: "codex",
  };
  assert.ok(modelStatuses(renderModelSettings([liveOscErrorBuilder, attachedBuilder]))
    .includes("1 running · 1 reported an error · Includes your Codex session"),
    "a good attached session retains its identity without obscuring the other Builder's error");
  ctrl.openModels({ focus() {} });
  await ctrl.restartTerminal(healthyBuilder);
  ctrl.reconcileRoles([healthyBuilder], []);
  assert.equal(ctrl.state.restartFailure?.handle, healthyBuilder.handle);
  assert.equal(ctrl.state.restartFailure?.source, "models");
  const survivingRows = renderModels(healthyBuilder);
  assert.match(survivingRows.find((row) => row.includes("Restart Orders")), /herdr-core refused restart/);
  ctrl.reconcileRoles([stoppedBuilder, crashedManagedBuilder], []);
  const stoppedRows = renderModels(stoppedBuilder);
  assert.match(stoppedRows.find((row) => row.includes("Start Builder · Orders")), /herdr-core refused restart/);
  assert.doesNotMatch(stoppedRows.find((row) => row.includes("Start Builder · Billing")), /herdr-core refused restart/);
  assert.equal(stoppedRows.some((row) => row.includes("Restart Orders")), false);

  failStart = true;
  await ctrl.startModelRole("builder", "billing");
  assert.equal(ctrl.state.restartFailure?.handle, healthyBuilder.handle);
  await ctrl.startModelRole("builder", "orders");
  assert.equal(ctrl.state.restartFailure, null);
  assert.match(renderModels(stoppedBuilder).find((row) => row.includes("Start Builder · Orders")),
    /Couldn&#x27;t start Builder · Orders\. Could not read launch options/);
  failStart = false;
  await ctrl.startModelRole("builder", "orders");
  assert.equal(ctrl.state.modelActionFailure, null);
  await ctrl.restartTerminal(healthyBuilder);
  ctrl.reconcileRoles([{ ...healthyBuilder, handle: "replacement" }], []);
  assert.equal(ctrl.state.restartFailure, null);

  // 4. NeedsYouTray renders valid non-nested inline Restart for crashed managed errors and routes attached/helper errors to channel.
  const attentionMod = bundleModule("src/ui/attention.tsx");
  const needsYouWorkspace = {
    version: "v1",
    team: {
      team: "shop", channel: "#shop", chorus_status: "connected", max_parallel_builders: 1,
      saved_choices: {}, dismissed_notices: [], recent_messages: [],
      roles: [crashedManagedBuilder, attachedErrorGuide, nonConfigurableRepair, terminalQuestionTester],
    },
    designing: [], merged: [], unreadable: [], ready_proposals: [], ready_agreements: [],
    waiting_agreements: [], preparing_agreements: [], set_aside_agreements: [], agreement_summaries: [], checkable_merges: [],
    waiting: [
      { request: { type: "agent", value: { role: "builder", handle: "builder-billing", service_key: "billing", kind: "error", summary: "Agent session failed" } } },
      { request: { type: "agent", value: { role: "guide", handle: "guide-1", kind: "error", summary: "Agent session failed" } } },
      { request: { type: "agent", value: { role: "test_repair", handle: "repair-1", kind: "error", summary: "Agent session failed" } } },
      { request: { type: "agent", value: { role: "test_writer", handle: "tester-1", kind: "question", summary: "Question for you" } } },
      {
        request: {
          type: "person_question",
          value: {
            question_id: "q-guide-9", role: "guide", handle: "guide-1",
            subject: { subject: { type: "project", value: {} } },
            question: "Ready for review?", asked_at: "2026-01-01T00:00:00Z",
            message: { channel: "#shop", seq: 9, sent_at_ms: 1700000009000 },
          },
        },
      },
    ],
  };

  // 5. Truthful DeliveryStatusLine for crashed roles (before and after read) and terminal prompts.
  const msgToBuilder = {
    id: "#shop:10", seq: 10, target: "#shop", sender: "you", sender_role: "you", recipient: { type: "one", value: "builder-billing" },
    text: "@builder-billing status?", mentions: [{ handle: "builder-billing", role: "builder", service_key: "billing" }],
    sent_at_ms: Date.now(),
  };
  const crashedBillingAttention = new Map([["builder-billing", "error"]]);
  const unreadErrorTracker = conv.messageDeliveryStatus([msgToBuilder], [{ ...crashedManagedBuilder, channel_read_seq: 9 }], "#shop", crashedBillingAttention);
  assert.equal(unreadErrorTracker?.phase, "blocked");
  const unreadErrorHtml = renderToStaticMarkup(React.createElement(quickMsg.DeliveryStatusLine, {
    tracker: unreadErrorTracker, serviceTitles, startRole: { onStart: () => {}, pending: null, failure: null },
  }));
  assert.ok(unreadErrorHtml.includes("Builder · Billing stopped with error"));
  assert.equal(unreadErrorHtml.includes("Start Builder"), false,
    "crashed error role must not offer broken Start button in DeliveryStatusLine");
  const readErrorTracker = conv.messageDeliveryStatus([msgToBuilder], [{ ...crashedManagedBuilder, channel_read_seq: 10 }], "#shop", crashedBillingAttention);
  assert.equal(readErrorTracker?.phase, "blocked");
  const readErrorHtml = renderToStaticMarkup(React.createElement(quickMsg.DeliveryStatusLine, {
    tracker: readErrorTracker, serviceTitles,
  }));
  assert.ok(readErrorHtml.includes("Read by Builder · Billing · Stopped with error"));
  const readRunningErrorHtml = renderToStaticMarkup(React.createElement(quickMsg.DeliveryStatusLine, {
    tracker: { ...readErrorTracker, agent: { ...readErrorTracker.agent, availability: "running", has_terminal: true } },
    serviceTitles,
  }));
  assert.ok(readRunningErrorHtml.includes("Read by Builder · Billing · Reported an error"));
  const readQuestionHtml = renderToStaticMarkup(React.createElement(quickMsg.DeliveryStatusLine, {
    tracker: { phase: "blocked", sent: msgToBuilder, agent: terminalQuestionTester, queuedCount: 1, readByAgent: true, blockedReason: "question" },
  }));
  assert.ok(readQuestionHtml.includes("Read by Tester · Waiting for you in terminal"));
  const quietFallbackHtml = renderToStaticMarkup(React.createElement(quickMsg.DeliveryStatusLine, {
    tracker: { phase: "blocked", sent: msgToBuilder, agent: { ...terminalQuestionTester, attention: "unknown" }, queuedCount: 1, readByAgent: true },
  }));
  assert.ok(quietFallbackHtml.includes("Quiet — check Project channel"));

  // Both delivery surfaces render this row. Starting its addressed agent
  // never resends the message, and a later receipt cannot inherit a refusal.
  const offlineBilling = { ...crashedManagedBuilder, state: "idle" };
  const offlineTracker = conv.messageDeliveryStatus([msgToBuilder], [offlineBilling], "#shop");
  assert.equal(offlineTracker?.phase, "offline");
  const messageKey = conv.teamMessageRefKey(conv.teamMessageToRef(msgToBuilder));
  failStart = true;
  const beforeDeliveryStart = restartRequests.length;
  const deliveryStart = ctrl.startModelRole("builder", "billing", undefined, messageKey);
  const renderReceipt = (tracker) => renderToStaticMarkup(React.createElement(quickMsg.DeliveryStatusLine, {
    tracker, serviceTitles,
    startRole: {
      onStart: () => {}, pending: ctrl.state.pendingModelAction, failure: ctrl.state.modelActionFailure,
    },
  }));
  assert.match(renderReceipt(offlineTracker), /Starting Builder · Billing…/);
  const modelsBilling = () => renderModels(stoppedBuilder).find((row) => row.includes("Builder · Billing stopped"));
  assert.match(modelsBilling(), />Start Builder · Billing</, "a delivery start is pending only in its receipt");
  await deliveryStart;
  const failedReceipt = renderReceipt(offlineTracker);
  assert.match(failedReceipt, /Sent · Builder · Billing isn’t running/);
  assert.match(failedReceipt, />Start Builder · Billing</);
  assert.match(failedReceipt, /role="alert">Couldn&#x27;t start Builder · Billing\. Could not read launch options/);
  assert.doesNotMatch(modelsBilling(), /Could not read launch options/, "Models never repeats the receipt's refusal");
  assert.doesNotMatch(renderReceipt({
    ...offlineTracker, sent: { ...msgToBuilder, id: "#shop:11", seq: 11 },
  }), /Could not read launch options/);
  assert.doesNotMatch(renderReceipt({
    ...offlineTracker, sent: { ...msgToBuilder, sent_at_ms: msgToBuilder.sent_at_ms + 1 },
  }), /Could not read launch options/);
  assert.doesNotMatch(renderReceipt({ ...offlineTracker, agent: stoppedBuilder }), /Could not read launch options/);
  assert.deepEqual(JSON.parse(JSON.stringify(restartRequests.slice(beforeDeliveryStart))), [{
    op: "start_team_role", payload: { role: "builder", service_key: "billing" },
  }]);
  failStart = false;
  await ctrl.startModelRole("builder", "billing", undefined, messageKey);
  assert.doesNotMatch(renderReceipt(offlineTracker), /Could not read launch options/);

  // 6. Mounted JSDOM click proofs across StageAttentionBanner, NeedsYou, and WorkspaceBuildStage.
  const { JSDOM } = uiRequire("jsdom");
  const ReactDOM = uiRequire("react-dom");
  const { createRoot } = uiRequire("react-dom/client");
  const dom = new JSDOM("<!doctype html><html><body><div id='root'></div></body></html>", { url: "http://localhost/" });
  class MockPopperRO { observe() {} unobserve() {} disconnect() {} }
  class MockDOMRect {
    constructor(x = 0, y = 0, w = 0, h = 0) {
      this.x = x; this.y = y; this.width = w; this.height = h;
      this.top = y; this.left = x; this.right = x + w; this.bottom = y + h;
    }
    static fromRect(r = {}) { return new MockDOMRect(r.x, r.y, r.width, r.height); }
  }
  const prevGlobals = {
    window: globalThis.window,
    document: globalThis.document,
    HTMLElement: globalThis.HTMLElement,
    Element: globalThis.Element,
    Node: globalThis.Node,
    getComputedStyle: globalThis.getComputedStyle,
    ResizeObserver: globalThis.ResizeObserver,
    DOMRect: globalThis.DOMRect,
    requestAnimationFrame: globalThis.requestAnimationFrame,
    cancelAnimationFrame: globalThis.cancelAnimationFrame,
  };
  Object.assign(globalThis, {
    window: dom.window,
    document: dom.window.document,
    HTMLElement: dom.window.HTMLElement,
    Element: dom.window.Element,
    Node: dom.window.Node,
    getComputedStyle: dom.window.getComputedStyle,
    ResizeObserver: MockPopperRO,
    DOMRect: MockDOMRect,
    requestAnimationFrame: (cb) => { cb(0); return 1; },
    cancelAnimationFrame: () => {},
  });
  dom.window.ResizeObserver = MockPopperRO;
  dom.window.DOMRect = MockDOMRect;
  try {
    const container = dom.window.document.getElementById("root");
    const root = createRoot(container);
    const clicks = [];
    const findButton = (label) => Array.from(container.querySelectorAll("button"))
      .find((btn) => btn.textContent?.trim() === label);

    // 6b. Mounted NeedsYouTray routes inline Restart, attached/helper errors -> channel, terminal question -> terminal, and Reply/Dismiss on messages.
    clicks.length = 0;
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
    const domAttentionMod = (() => {
      const built = buildSync({
        entryPoints: [path.join(dirname, "src/ui/attention.tsx")],
        bundle: true,
        format: "cjs",
        platform: "node",
        write: false,
        external: ["react", "react/jsx-runtime", "react-dom"],
      });
      const mod = { exports: {} };
      const ctx = {
        module: mod,
        exports: mod.exports,
        URL,
        URLSearchParams,
        Date,
        setTimeout,
        clearTimeout,
        window: dom.window,
        document: dom.window.document,
        HTMLElement: dom.window.HTMLElement,
        Element: dom.window.Element,
        Node: dom.window.Node,
        ResizeObserver: MockPopperRO,
        DOMRect: MockDOMRect,
        Event: dom.window.Event,
        CustomEvent: dom.window.CustomEvent,
        NodeFilter: dom.window.NodeFilter,
        getComputedStyle: dom.window.getComputedStyle,
        requestAnimationFrame: (cb) => { cb(0); return 1; },
        cancelAnimationFrame: () => {},
        require(name) {
          if (name === "react") return React;
          if (name === "react/jsx-runtime") return jsxRuntime;
          return uiRequire(name);
        },
      };
      ctx.globalThis = ctx;
      vm.runInNewContext(built.outputFiles[0].text, ctx);
      return mod.exports;
    })();
    await React.act(async () => {
      root.render(React.createElement(domAttentionMod.NeedsYouTray, {
        open: true,
        onOpenChange: () => {},
        waiting: needsYouWorkspace.waiting,
        unreadable: [],
        roles: needsYouWorkspace.team.roles,
        messages: [],
        statusUnknown: false,
        disconnected: false,
        serviceTitles,
        onNavigate: () => {},
        onOpenAgent: (role) => clicks.push(`terminal:${role.handle}`),
        onFocusAgent: (role) => clicks.push(`channel:${role.handle}`),
        onOpenRecovery: (handle) => clicks.push(`activity:${handle}`),
        onOpenChannel: (id) => clicks.push(`open-channel:${id ?? ""}`),
        onReplyPersonQuestion: (req) => clicks.push(`reply:${req.message?.channel}:${req.message?.seq}`),
        onDismissQuestion: (questionID) => clicks.push(`dismiss:${questionID}`),
        onRetry: () => {},
      }));
    });
    const trayEl = dom.window.document.getElementById("highbay-needs-you-tray");
    assert.ok(trayEl !== null, "NeedsYouTray renders anchored popover content when open");
    assert.doesNotMatch(trayEl.innerHTML, /Restart (Builder|Architect|Test repair)/,
      "the tray sends recovery to the activity panel");
    assert.equal(/<button\b[^>]*>(?:(?!<\/button>).)*<button\b/s.test(trayEl.innerHTML), false,
      "NeedsYouTray must never nest interactive <button> elements inside <button>");
    const findTrayButton = (label) => Array.from(trayEl.querySelectorAll("button"))
      .find((btn) => btn.textContent?.trim() === label);
    const recoveryLinks = Array.from(trayEl.querySelectorAll('li[data-kind="error"] button'));
    assert.equal(recoveryLinks.length, 3, "each error item offers only one action");
    for (const link of recoveryLinks) {
      assert.equal(link.textContent.trim(), "Open activity");
      ReactDOM.flushSync(() => link.click());
    }
    const trayTerminalBtn = Array.from(trayEl.querySelectorAll(".needs-you-tray-row .ui-link-button"))[0];
    assert.ok(trayTerminalBtn !== undefined, "terminal question row renders clickable link button");
    ReactDOM.flushSync(() => trayTerminalBtn.click());
    ReactDOM.flushSync(() => findTrayButton("Reply")?.click());
    ReactDOM.flushSync(() => findTrayButton("Dismiss")?.click());
    assert.deepEqual(clicks, [
      "activity:builder-billing",
      "activity:guide-1",
      "activity:repair-1",
      "terminal:tester-1",
      "reply:#shop:9",
      "dismiss:q-guide-9",
    ]);

    // 6c. Mounted WorkspaceBuildStage invokes verify_build_target when clicking "Run verification now".
    const buildClicks = [];
    ReactDOM.flushSync(() => {
      root.render(React.createElement(buildStage.WorkspaceBuildStage, {
        workspace: {
          version: "v1",
          team: {
            team: "shop", channel: "#shop", chorus_status: "connected", max_parallel_builders: 1,
            saved_choices: {}, dismissed_notices: [], recent_messages: [], roles: [],
          },
          open_build: { ...openBuild, target_progress: failedAutoVerifyTarget },
          designing: [], merged: [], waiting: [], unreadable: [], ready_proposals: [], ready_agreements: [],
          waiting_agreements: [], preparing_agreements: [], set_aside_agreements: [], agreement_summaries: [], checkable_merges: [],
        },
        heading: buildModel.buildHeading(openBuild, failedAutoVerifyTarget),
        adoption: { state: { evidence: null } },
        buildTitle: "Orders",
        buildAddress: { kind: "change", id: "chg-orders" },
        missingAgreementTitle: false,
        agreementRow: (a) => ({ id: a.change_id, title: "Orders", address: { kind: "change", id: a.change_id } }),
        included: [{ id: "chg-orders", title: "Orders", address: { kind: "change", id: "chg-orders" } }],
        waitingAgreements: [],
        work: buildModel.buildStageWork(failedAutoVerifyTarget, null, [], []),
        buildError: "Docker daemon is still starting",
        subjectError: null,
        buildBusy: false,
        disconnected: false,
        agents: {
          state: { open: false, tab: "channel", visibleTerminalHandle: undefined },
          openChannel: () => {},
          focusAgentInChannel: () => {},
          toggleTerminal: () => {},
          replyToMessage: () => {},
        },
        companion: { openLiveTrial: () => {} },
        serviceTitles: new Map([["orders", "Orders"]]),
        singleServiceKey: "orders",
        onNavigate: () => {},
        onRefresh: () => {},
        onUpdateBuild: (op) => buildClicks.push(op),
      }));
    });
    const retryBtn = findButton("Run verification now");
    assert.ok(retryBtn !== undefined, "WorkspaceBuildStage must render clickable Run verification now button");
    ReactDOM.flushSync(() => retryBtn.click());
    assert.deepEqual(
      JSON.parse(JSON.stringify(buildClicks)),
      [{ operation: "verify_build_target", payload: { target_id: "tgt-1" } }],
    );

    ReactDOM.flushSync(() => root.unmount());
  } finally {
    Object.assign(globalThis, prevGlobals);
    dom.window.close();
  }
});

test("Pulsating background-activity beacons animate live managed work and stay quiet when settled, attached, offline, or attention-blocked", () => {
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const React = uiRequire("react");
  const jsxRuntime = uiRequire("react/jsx-runtime");
  const { renderToStaticMarkup } = uiRequire("react-dom/server");
  const bundleModule = (entry) => {
    const built = buildSync({
      entryPoints: [path.join(dirname, entry)],
      bundle: true,
      format: "cjs",
      platform: "node",
      write: false,
      external: ["react", "react/jsx-runtime", "react-dom", "@radix-ui/*", "@xterm/*", "@goadesign/model-viewer"],
    });
    const mod = { exports: {} };
    vm.runInNewContext(built.outputFiles[0].text, {
      module: mod,
      exports: mod.exports,
      URL,
      URLSearchParams,
      Intl,
      Date,
      require(name) {
        if (name === "react") return React;
        if (name === "react/jsx-runtime") return jsxRuntime;
        if (name === "@goadesign/model-viewer") {
          return { ModelViewer: React.forwardRef(() => React.createElement("div", { className: "mdl-viewer" })) };
        }
        return uiRequire(name);
      },
    });
    return mod.exports;
  };
  const rolesMod = bundleModule("src/domain/roles.ts");
  const barMod = bundleModule("src/ui/workspace-bar.tsx");
  const teamMod = bundleModule("src/ui/team-activity.tsx");
  const buildModelMod = bundleModule("src/features/build/build-model.ts");
  const buildViewMod = bundleModule("src/features/build/build-view.tsx");
  const terminalMod = bundleModule("src/ui/terminal.tsx");

  const baseRole = {
    role: "guide",
    handle: "guide-1",
    has_terminal: true,
    terminal_managed: true, availability: "running",
    state: "working",
    attention: "none",
    assignment: "no_work",
  };

  // 1. Live-work predicate: settled post-merge Architect (working + no_work + no work evidence)
  //    stays quiet across top-bar beacon, active crew faces, and channel heartbeat footer.
  const workFor = (...agents) => rolesMod.workingAgentHandles([{
    subject: { type: "project", value: {} },
    work: agents.map(([role, state]) => agentActivityFixture(role.handle, state, role.progress?.steps)),
  }]);
  const noWorking = workFor();
  assert.equal(rolesMod.hasLiveManagedWork([baseRole], noWorking), false,
    "a terminal working without selected workspace work must not pulse the Agents beacon");

  const startingRole = { ...baseRole, state: "starting" };
  const progressRole = {
    ...baseRole,
    progress: { stage: "designing", headline: "Drafting checkout flow", updated_at: "2026-12-09T18:00:00Z" },
  };
  const assignedBuilder = {
    ...baseRole,
    role: "builder",
    handle: "builder-1",
    assignment: "nothing_owed",
  };
  const attachedRole = { ...progressRole, terminal_managed: false, availability: "connected" };
  const observingAssignment = { ...assignedBuilder, assignment: "unknown" };
  const reading = workFor([progressRole, "reading"]);
  const attachedWork = workFor([attachedRole, "working"]);
  const assignedWork = workFor([assignedBuilder, "working"]);
  const waitingWork = workFor([progressRole, "waiting_to_open"], [assignedBuilder, "between_steps"]);
  const beforeReport = agentActivityFixture(assignedBuilder.handle, "working", [], "Running git");
  assert.equal(buildModelMod.buildWorkerStep(beforeReport.actor.value)?.title, "Working",
    "an observed terminal command never stands in for the Builder's report");

  assert.equal(rolesMod.hasLiveManagedWork([startingRole], workFor([startingRole, "starting"])), true,
    "selected managed startup pulses the Agents beacon");
  assert.equal(rolesMod.hasLiveManagedWork([progressRole], reading), true, "selected managed reading pulses the Agents beacon");
  assert.equal(rolesMod.hasLiveManagedWork([assignedBuilder], assignedWork), true, "managed assigned builder pulses the Agents beacon");
  assert.equal(rolesMod.hasLiveManagedWork([observingAssignment], workFor([observingAssignment, "working"])), true,
    "managed terminal activity can pulse the Agents beacon before the worker's build is known");
  assert.equal(rolesMod.hasLiveManagedWork([attachedRole], attachedWork), false, "attached session never pulses the managed Agents beacon");
  assert.equal(rolesMod.hasLiveManagedWork([progressRole, assignedBuilder], waitingWork), false, "queued or waiting work stays quiet");

  // 2. WorkspaceBar: constant-width Agents dot, cross-scope Build run pip, attention priority, and offline silence.
  const barProps = {
    project: "Shop",
    reviewCount: 0,
    statusUnknown: false,
    disconnected: false,
    address: { kind: "project" },
    showAgents: true,
    agentsAttention: false,
    agentsWorking: true,
    agentsOpen: false,
    onAgents: () => {},
    onNavigate: () => {},
    onNewChange: () => {},
    onSupport: () => {},
    onReference: () => {},
  };
  const liveBarHtml = renderToStaticMarkup(React.createElement(barMod.WorkspaceBar, barProps));
  assert.ok(liveBarHtml.includes('class="workspace-crew-dot" data-tone="working" data-pulse="true"'),
    "WorkspaceBar renders constant-width pulsing Agents beacon when managed work is active");
  assert.ok(liveBarHtml.includes('data-working="true"'),
    "WorkspaceBar marks Agents button data-working=true during live managed work");
  assert.ok(liveBarHtml.includes('aria-describedby="highbay-agents-status"') && liveBarHtml.includes("Agents are working"),
    "WorkspaceBar announces live managed background work on the Agents button for assistive tech");

  const attentionBarHtml = renderToStaticMarkup(React.createElement(barMod.WorkspaceBar, {
    ...barProps,
    agentsAttention: true,
    agentsWorking: true,
  }));
  assert.ok(attentionBarHtml.includes('class="workspace-crew-dot" data-tone="attention"'),
    "Attention indicator takes precedence on the constant-width Agents dot when an agent needs input");
  assert.ok(attentionBarHtml.includes('aria-describedby="highbay-agents-status"') && attentionBarHtml.includes("Needs attention"),
    "WorkspaceBar announces attention state on the Agents button");
  assert.equal(attentionBarHtml.includes('data-pulse="true"'), false,
    "Agents live pulse yields cleanly when attention indicator is shown");

  const offlineBarHtml = renderToStaticMarkup(React.createElement(barMod.WorkspaceBar, {
    ...barProps,
    disconnected: true,
    buildStatus: "Building",
    buildAddress: { kind: "build" },
    buildStatusAttention: false,
    buildStatusPulse: true,
  }));
  assert.equal(offlineBarHtml.includes('data-pulse="true"'), false,
    "Disconnected WorkspaceBar pauses both Agents and Build run pulses");
  assert.equal(offlineBarHtml.includes('aria-label="Agents, working"'), false,
    "Disconnected WorkspaceBar clears live working aria-label on Agents button");

  const idleBuildBarHtml = renderToStaticMarkup(React.createElement(barMod.WorkspaceBar, {
    ...barProps,
    agentsWorking: false,
    buildStatus: "Building",
    buildAddress: { kind: "build" },
    buildStatusAttention: false,
    buildStatusPulse: false,
  }));
  assert.ok(idleBuildBarHtml.includes('class="workspace-run-pip"'),
    "Idle Building header still shows its steady build indicator");
  assert.equal(idleBuildBarHtml.includes('class="workspace-run-pip" data-pulse="true"'), false,
    "Idle Building header stays motionless when no workers or server checks are active");

  const verifyBarHtml = renderToStaticMarkup(React.createElement(barMod.WorkspaceBar, {
    ...barProps,
    agentsWorking: false,
    buildStatus: "Verifying",
    buildAddress: { kind: "build" },
    buildStatusAttention: false,
    buildStatusPulse: true,
  }));
  assert.ok(verifyBarHtml.includes('class="workspace-run-pip" data-pulse="true"'),
    "Active verification pulses the top-bar Build run pip even with no active workers");
  assert.ok(verifyBarHtml.includes('class="workspace-crew-dot" data-tone="idle"'),
    "Agents pill stays quiet during verification when no workers are active");

  const buildAttentionBarHtml = renderToStaticMarkup(React.createElement(barMod.WorkspaceBar, {
    ...barProps,
    agentsWorking: false,
    buildStatus: "Build needs attention",
    buildAddress: { kind: "build" },
    buildStatusAttention: true,
    buildStatusPulse: true,
  }));
  assert.equal(buildAttentionBarHtml.includes('class="workspace-run-pip" data-pulse="true"'), false,
    "Attention Build run pip stays steady rather than pulsing green");

  // 2b. buildBarStatus pulses only for server preparation, submitted-test checks,
  //     running verification, or managed in-scope live workers (never idle or attached-only).
  const openBuild = { change_id: "chg-1", request_revision: "rev-1", total_slices: 1, checked_slices: 0 };
  const readyTarget = {
    target: { id: "tgt-1", agreements: [{ change_id: "chg-1", request_revision: "rev-1" }] },
    paused: false,
    setup: { progress: { state: "ready" } },
    phase: "implementing", worker_blockers: [],
    running_attached_workers: [],
  };
  const preparingTarget = { ...readyTarget, setup: { progress: { state: "preparing", step: "prepare_base" } } };
  const startedBuild = {
    state: "started",
    target_progress: { target: readyTarget.target },
    slices: [{ id: "orders", service_key: "orders", state: "active", conflict_paths: [] }],
    test_writer: { tests: { state: "assigned" } },
  };
  const attachedBuilder = { ...assignedBuilder, active_change_id: "chg-1", service_key: "orders", terminal_managed: false, availability: "connected" };
  const managedBuilder = { ...assignedBuilder, active_change_id: "chg-1", service_key: "orders", terminal_managed: true, availability: "running" };
  assert.equal(buildModelMod.buildBarStatus(openBuild, readyTarget, startedBuild, [], noWorking)?.pulse, false,
    "ready build with no active workers must not pulse top-bar pip");
  assert.equal(buildModelMod.buildBarStatus(openBuild, readyTarget, startedBuild, [attachedBuilder], assignedWork)?.pulse, false,
    "ready build with only an attached external builder must not pulse top-bar pip");
  assert.equal(buildModelMod.buildBarStatus(openBuild, readyTarget, startedBuild, [managedBuilder], assignedWork)?.pulse, true,
    "ready build with an active managed builder pulses top-bar pip");
  assert.equal(buildModelMod.buildBarStatus(openBuild, preparingTarget, null, [], noWorking)?.pulse, true,
    "server-owned build preparation pulses top-bar pip");
  assert.equal(
    buildModelMod.buildBarStatus(openBuild, readyTarget, { ...startedBuild, test_writer: { tests: { state: "reported" } } }, [], noWorking)?.pulse,
    true,
    "server-owned submitted-test check pulses top-bar pip",
  );

  // 4. TerminalPane working role dot gates pulse on !disabled && terminal_managed.
  const termBase = {
    role: "guide",
    changes: [],
    autoFocus: false,
    restartSeq: 0,
    disabled: false,
    restarting: false,
    showPaneLabel: true,
    labelledByTab: false,
    onConsumeAutoFocus: () => {},
    onCreateTicket: async () => ({ ok: false, message: "noop" }),
    onFocusEscape: () => {},
  };
  const managedTermHtml = renderToStaticMarkup(React.createElement(terminalMod.TerminalPane, {
    ...termBase,
    roleState: progressRole,
    working: reading.has(progressRole.handle),
  }));
  assert.ok(managedTermHtml.includes('class="highbay-role-dot" data-tone="working" data-pulse="true"'),
    "Managed working terminal header pulses role dot");
  const settledTermHtml = renderToStaticMarkup(React.createElement(terminalMod.TerminalPane, {
    ...termBase,
    roleState: baseRole,
    working: noWorking.has(baseRole.handle),
  }));
  assert.equal(settledTermHtml.includes('data-pulse="true"'), false,
    "Settled working terminal header without live work evidence stays motionless");
  const attachedTermHtml = renderToStaticMarkup(React.createElement(terminalMod.TerminalPane, {
    ...termBase,
    roleState: attachedRole,
    working: attachedWork.has(attachedRole.handle),
  }));
  assert.equal(attachedTermHtml.includes('data-pulse="true"'), false,
    "Attached unmanaged terminal header stays motionless");
  const disabledTermHtml = renderToStaticMarkup(React.createElement(terminalMod.TerminalPane, {
    ...termBase,
    disabled: true,
    roleState: progressRole,
    working: reading.has(progressRole.handle),
  }));
  assert.equal(disabledTermHtml.includes('data-pulse="true"'), false,
    "Disabled/offline terminal header pauses role dot pulse");

  // 5. BuildView List-Detail stage marks and checklists gate pulse on !offline, !paused, !settled,
  //    server-owned work (Prepare, submitted-test check, Verify), or managed live worker activity.
  const prepBase = {
    heading: "Generating service code",
    phase: "preparing",
    preparationSteps: [{ key: "prepare_base", label: "Generate service contracts and code", status: "active" }],
    services: [],
    included: [],
    waiting: [],
    proposals: [],
    onNavigate: () => {},
    busy: false,
  };
  assert.ok(
    renderToStaticMarkup(React.createElement(buildViewMod.BuildView, { ...prepBase, offline: false }))
      .includes('data-status="active" data-animated="true"'),
    "Online BuildView animates active preparation mark",
  );
  assert.equal(
    renderToStaticMarkup(React.createElement(buildViewMod.BuildView, { ...prepBase, offline: true }))
      .includes('data-animated="true"'),
    false,
    "Offline BuildView pauses preparation animation",
  );
  const settledWorkerHtml = renderToStaticMarkup(React.createElement(buildViewMod.BuildView, {
    ...prepBase,
    phase: "implementing",
    preparationSteps: [],
    workChangeIDs: new Set(["chg-1"]),
    services: [{
      id: "orders",
      title: "Orders",
      detail: "Checked",
      checked: true,
      conflicts: [],
      builder: managedBuilder,
    }],
    testerStatus: { state: "accepted", label: "Tests accepted", ready: true, active: false, attention: false },
    testerRole: { ...managedBuilder, role: "test_writer", handle: "tester-1", service_key: undefined },
    offline: false,
  }));
  assert.equal(settledWorkerHtml.includes('data-animated="true"'), false,
    "Checked service rows and accepted Tester rows never pulse");
  const activeWorkerHtml = renderToStaticMarkup(React.createElement(buildViewMod.BuildView, {
    ...prepBase,
    phase: "implementing",
    preparationSteps: [],
    workChangeIDs: new Set(["chg-1"]),
    services: [{
      id: "orders",
      title: "Orders",
      detail: "Building",
      checked: false,
      active: true,
      conflicts: [],
      builder: managedBuilder,
    }],
    offline: false,
  }));
  assert.match(activeWorkerHtml, /id="build-tab-service:orders"[^>]*><span class="build-status-mark" data-status="pending"/,
    "an assigned service has a waiting mark before Highbay observes current work");
  assert.equal(activeWorkerHtml.includes('data-animated="true"'), false,
    "the saved Build task stays neutral while the activity panel shows live work");

  const idleWaitingHtml = renderToStaticMarkup(React.createElement(buildViewMod.BuildView, {
    ...prepBase,
    phase: "implementing",
    preparationSteps: [],
    services: [{
      id: "orders", title: "Orders", detail: "Building", checked: false, active: true, conflicts: [],
      report: agentActivityFixture("builder-orders", "between_steps", [
        { title: "Read the build target", status: "done" }, { title: "Run the unit tests", status: "pending" },
      ]).actor.value,
    }],
    testerStatus: { state: "assigned", label: "Writing tests", ready: false, active: true, attention: false },
    offline: false,
  }));
  assert.equal(idleWaitingHtml.includes('data-animated="true"'), false,
    "BuildView stays motionless while waiting for workers");
  assert.ok(idleWaitingHtml.includes("Between steps"),
    "an observed turn pause is distinguishable from live work");

  const attachedWorkerHtml = renderToStaticMarkup(React.createElement(buildViewMod.BuildView, {
    ...prepBase,
    phase: "implementing",
    preparationSteps: [],
    workChangeIDs: new Set(["chg-1"]),
    services: [{ id: "orders", title: "Orders", detail: "Building", checked: false, active: true, conflicts: [], builder: attachedBuilder }],
    testerStatus: { state: "assigned", label: "Writing tests", ready: false, active: true, attention: false },
    testerRole: { ...attachedBuilder, role: "test_writer", handle: "tester-attached", service_key: undefined },
    offline: false,
  }));
  assert.equal(attachedWorkerHtml.includes('data-animated="true"'), false,
    "Attached external workers stay motionless on Build");

  const reportedTestsHtml = renderToStaticMarkup(React.createElement(buildViewMod.BuildView, {
    ...prepBase,
    phase: "implementing",
    preparationSteps: [],
    services: [{ id: "orders", title: "Orders", detail: "Checked", checked: true, conflicts: [] }],
    testerStatus: { state: "reported", label: "Checking submitted tests", ready: false, active: true, attention: false },
    offline: false,
  }));
  assert.ok(reportedTestsHtml.includes('data-status="active" data-animated="true"'),
    "Server-owned submitted-test checking pulses Acceptance tests mark");

  assert.equal(
    buildModelMod.buildVerifySummary(
      "verifying",
      { latest_attempt: { number: 1, run_id: "r1", target_id: "tgt-1", state: "running", inputs_current: true, accepted_at: "2026-12-09T12:00:00Z", failure_reasons: [] } },
      undefined,
    ).pulse,
    true,
    "Server-owned Verify phase pulses Verify mark",
  );

  // 6. Embedded views.html <style> uses strictly GPU-composited keyframes with zero
  //    layout-property animations and honors prefers-reduced-motion across all indicators.
  const html = fs.readFileSync(path.join(dirname, "..", "internal", "controlplane", "views.html"), "utf8");
  const styleMatch = html.match(/<style>([\s\S]*?)<\/style>/);
  assert.ok(styleMatch !== null, "views.html embeds a <style> stylesheet");
  const css = styleMatch[1];
  const expectedKeyframes = [
    "highbay-beacon-ring",
    "highbay-beacon-core",
    "highbay-step-ring",
    "highbay-spin",
    "highbay-menu-in",
    "highbay-focus-wash",
    "highbay-count-bump",
    "highbay-check-settle",
    "highbay-pane-in",
    // The rail pane's top travels on the window scroll timeline between
    // its measured resting position and the app bar (detail-pane.tsx
    // records the resting top; no scroll listener runs). top is the one
    // permitted layout property: the timeline runs on the compositor
    // clock and the pane is fixed, so no other element relayouts.
    "dp-rail-top",
  ];
  const composited = new Set(["opacity", "transform", "translate", "rotate", "scale"]);
  const embeddedKeyframes = [];
  postcss.parse(css).walkAtRules("keyframes", (keyframes) => {
    embeddedKeyframes.push(keyframes.params);
    keyframes.walkDecls(({ prop }) => {
      assert.ok(composited.has(prop) || (keyframes.params === "dp-rail-top" && prop === "top"),
        `${keyframes.params} animates ${prop}`);
    });
  });
  assert.deepEqual(embeddedKeyframes.sort(), expectedKeyframes.sort());
  const stylesDirectory = path.join(dirname, "src/styles");
  for (const sheet of fs.readdirSync(stylesDirectory).filter((name) => name.endsWith(".css"))) {
    const source = postcss.parse(fs.readFileSync(path.join(stylesDirectory, sheet), "utf8"));
    source.walkDecls(/^transition(?:-property|-duration)?$/, (declaration) => {
      const { prop, value, source: location } = declaration;
      const where = `${sheet}:${location.start.line}`;
      if (prop === "transition-duration") {
        assert.equal(value, "0ms", `${where} must name the transitioned property`);
        return;
      }
      for (const item of postcss.list.comma(value)) {
        const [property, ...timing] = postcss.list.space(item);
        const discreteExit = prop === "transition" && timing.includes("allow-discrete")
          && (property === "display" || property === "overlay");
        assert.ok(composited.has(property) || property === "none" || discreteExit,
          `${where} must name a composited property or discrete display/overlay transition: ${item}`);
      }
    });
  }
  assert.ok(/\.workspace-crew-dot\[data-pulse=(?:"true"|true)\]/.test(css),
    "embedded CSS styles top-bar Agents live pulse");
  assert.ok(/\.workspace-run-pip\[data-pulse=(?:"true"|true)\]/.test(css),
    "embedded CSS styles top-bar Build run pip pulse");
  assert.equal(html.includes("dismissedYouMessageKey") || html.includes("highbay.dismissed-you-message"), false,
    "embedded views.html must not contain legacy browser localStorage dismissal key");
  assert.equal(html.includes("System Studio"), false,
    "embedded views.html must not leak retired System Studio wording");
});

test("Project channel and live workspace rows preserve reading and focus", async (t) => {
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const React = uiRequire("react");
  const jsxRuntime = uiRequire("react/jsx-runtime");
  const { renderToStaticMarkup } = uiRequire("react-dom/server");
  const { createRoot } = uiRequire("react-dom/client");
  const { JSDOM } = uiRequire("jsdom");
  const bundleModule = (entry, globals = {}) => {
    const source = typeof entry === "string" ? { entryPoints: [path.join(dirname, entry)] }
      : { stdin: { contents: entry.contents, resolveDir: dirname } };
    const built = buildSync({
      ...source,
      bundle: true,
      format: "cjs",
      platform: "node",
      write: false,
      external: ["react", "react/jsx-runtime", "react-dom", "radix-ui", "@radix-ui/*", "@xterm/*", "@goadesign/model-viewer"],
    });
    const mod = { exports: {} };
    vm.runInNewContext(built.outputFiles[0].text, {
      module: mod,
      exports: mod.exports,
      URL,
      URLSearchParams,
      Intl,
      Date,
      navigator: { platform: "MacIntel" },
      ...globals,
      require(name) {
        if (name === "react") return React;
        if (name === "react/jsx-runtime") return jsxRuntime;
        if (name === "@goadesign/model-viewer") {
          return { ModelViewer: React.forwardRef(() => React.createElement("div", { className: "mdl-viewer" })) };
        }
        return uiRequire(name);
      },
    });
    return mod.exports;
  };
  const rolesMod = bundleModule("src/domain/roles.ts");
  const convMod = bundleModule("src/domain/conversation.ts");
  const teamMod = bundleModule("src/ui/team-activity.tsx");
  const buildViewMod = bundleModule("src/features/build/build-view.tsx");
  const barMod = bundleModule("src/ui/workspace-bar.tsx");

  // 1. formatRelativeTime never prints "0 min ago" between 45s and 59s.
  const now = 1_700_000_120_000;
  assert.equal(rolesMod.formatRelativeTime(now, now), "just now");
  assert.equal(rolesMod.formatRelativeTime(now - 44_000, now), "just now");
  assert.equal(rolesMod.formatRelativeTime(now - 45_000, now), "just now");
  assert.equal(rolesMod.formatRelativeTime(now - 59_000, now), "just now");
  assert.equal(rolesMod.formatRelativeTime(now - 60_000, now), "1 min ago");
  assert.equal(rolesMod.formatRelativeTime(now - 120_000, now), "2 min ago");

  // 3. Server-driven Agents attention dot never contradicts empty Waiting.
  assert.equal(rolesMod.hasAgentAttentionWaiting([]), false,
    "empty server waiting list keeps Agents attention dot off");
  assert.equal(
    rolesMod.hasAgentAttentionWaiting([
      { request: { type: "proposal", value: { change_id: "chg-1", request_revision: "r1", summary: "Review" } } },
    ]),
    false,
    "non-agent waiting requests do not light up the Agents attention dot",
  );
  const msgWaiting = [
    {
      request: {
        type: "person_question",
        value: {
          question_id: "q-1", role: "guide", handle: "guide-1",
          subject: { subject: { type: "project", value: {} } },
          question: "Question?", asked_at: "2026-01-01T00:00:00Z",
          message: { channel: "#proj", seq: 1, sent_at_ms: now },
        },
      },
    },
  ];
  assert.equal(rolesMod.hasAgentAttentionWaiting(msgWaiting), true,
    "an open person question lights up the Agents attention dot (answered questions leave Waiting server-side)");
  const errWaiting = [
    { request: { type: "agent", value: { kind: "error", role: "builder", handle: "builder-1", summary: "Failed" } } },
  ];
  assert.equal(rolesMod.hasAgentAttentionWaiting(errWaiting), true);
  assert.equal(rolesMod.hasAgentAttentionWaiting(errWaiting, new Set(["builder-1"])), false,
    "settled errored builder does not light up Agents attention dot");

  // 4. Desktop WorkspaceBar marks open dock with data-open="true" for caret rotation.
  const openBarHtml = renderToStaticMarkup(React.createElement(barMod.WorkspaceBar, {
    project: "Shop", disconnected: false,
    address: { kind: "project" }, showAgents: true, agentsOpen: true, agentsAttention: false,
    onAgents: () => {}, onNavigate: () => {}, onNewChange: () => {}, onSupport: () => {}, onReference: () => {},
  }));
  assert.ok(openBarHtml.includes('id="highbay-agents-toggle"') && openBarHtml.includes('data-open="true"'),
    "open Agents toggle exposes data-open=true so the caret rotates upward");

  // 5. ArrivalToast shows the server preview with Reply, Dismiss, and Hide actions.
  const guideRole = {
    role: "guide", handle: "guide-1", state: "waiting", attention: "none", assignment: "nothing_owed",
    has_terminal: true, terminal_managed: true, availability: "running",
  };
  const attentionMod = bundleModule("src/ui/attention.tsx");
  const toastHtml = renderToStaticMarkup(React.createElement(attentionMod.ArrivalToast, {
    request: {
      question_id: "q-1",
      role: "guide",
      handle: "guide-1",
      subject: { subject: { type: "project", value: {} } },
      question: "Should reservations expire at closing time or after 24 hours?",
      asked_at: "2026-01-01T00:00:00Z",
      message: { channel: "#proj", seq: 1, sent_at_ms: now },
    },
    extraCount: 2,
    onReply: () => {},
    onDismiss: () => {},
    onHide: () => {},
    onOpenTray: () => {},
  }));
  assert.ok(toastHtml.includes("Should reservations expire at closing time or after 24 hours?"));
  assert.ok(toastHtml.includes(">Reply<") && toastHtml.includes(">Dismiss<"),
    "ArrivalToast exposes explicit Reply and silent Dismiss actions");
  assert.equal(toastHtml.includes("Got it"), false,
    "ArrivalToast never uses ambiguous Got it wording");
  assert.ok(toastHtml.includes("+2 more in Needs you"),
    "ArrivalToast reports overflow count without stacking multiple toasts");

  // 7. "in your session" sits with role metadata before stage/dot/timestamp in all 3 surfaces.
  const externalRole = {
    role: "builder", handle: "builder-ext", service_key: "catalog",
    state: "working", attention: "none", assignment: "nothing_owed",
    has_terminal: true, terminal_managed: false, availability: "connected", attached_client: "codex",
    progress: { stage: "building", headline: "Writing service handler", updated_at: new Date(now).toISOString() },
  };
  const buildCardHtml = renderToStaticMarkup(React.createElement(buildViewMod.BuildView, {
    heading: "0 of 1 services checked",
    services: [{
      id: "catalog", title: "Catalog", detail: "Being built", checked: false,
      active: true, conflicts: [], builder: externalRole,
    }],
    included: [], waiting: [], proposals: [], onNavigate: () => {}, busy: false,
  }));
  assert.match(buildCardHtml, /class="build-detail-model">in your session</,
    "Build identifies a worker attached from the user's own session");

  // 6. Real mounted JSDOM ProjectChannel: explicit recipient, person-question quote,
  //    no bogus Jump to latest on short feed, floating Jump to latest when scrolled up,
  //    and re-anchoring auto-follow + scrolling new reply into view on send.
  const dom = new JSDOM("<!doctype html><html><body><div id='root'></div></body></html>", { url: "http://localhost/" });
  const prevGlobals = {
    window: globalThis.window,
    document: globalThis.document,
    CustomEvent: globalThis.CustomEvent,
    HTMLElement: globalThis.HTMLElement,
    HTMLFormElement: globalThis.HTMLFormElement,
    HTMLTextAreaElement: globalThis.HTMLTextAreaElement,
    SVGElement: globalThis.SVGElement,
    Element: globalThis.Element,
    Node: globalThis.Node,
    getComputedStyle: globalThis.getComputedStyle,
    requestAnimationFrame: globalThis.requestAnimationFrame,
    cancelAnimationFrame: globalThis.cancelAnimationFrame,
    ResizeObserver: globalThis.ResizeObserver,
  };
  const rafQueue = [];
  const mockRAF = (cb) => { rafQueue.push(cb); return rafQueue.length; };
  const flushRAF = () => { while (rafQueue.length > 0) rafQueue.shift()(0); };
  dom.window.requestAnimationFrame = mockRAF;
  dom.window.cancelAnimationFrame = () => {};
  class MockRO { observe() {} disconnect() {} }
  const domGlobals = {
    window: dom.window,
    document: dom.window.document,
    CustomEvent: dom.window.CustomEvent,
    HTMLElement: dom.window.HTMLElement,
    HTMLFormElement: dom.window.HTMLFormElement,
    HTMLTextAreaElement: dom.window.HTMLTextAreaElement,
    SVGElement: dom.window.SVGElement,
    Element: dom.window.Element,
    Node: dom.window.Node,
    getComputedStyle: dom.window.getComputedStyle,
    requestAnimationFrame: mockRAF,
    cancelAnimationFrame: () => {},
    ResizeObserver: MockRO,
  };
  Object.assign(globalThis, domGlobals);
  let root = null;
  try {
    const { ProjectChannel, DockTabActive } = bundleModule({ contents: `
      export { ProjectChannel } from "./src/features/agents/project-channel";
      export { DockTabActive } from "./src/ui/dock";
    ` }, domGlobals);
    const host = dom.window.document.getElementById("root");
    root = createRoot(host);
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
    const renderChannel = (props, visible = true) => root.render(
      React.createElement(DockTabActive.Provider, { value: visible }, React.createElement(ProjectChannel, props)),
    );

    // Reviewing a saved reply opens its exact receipt and clears the phone sheet.
    const { WorkspaceActivity } = bundleModule("src/workspace-activity.tsx", domGlobals);
    const openActivity = { open: true, tab: "activity", terminal: null, agentMessageDrafts: new Map(),
      modelsOpen: false, modelActionFailure: null };
    dom.window.matchMedia = () => ({ matches: true, addEventListener() {}, removeEventListener() {} });
    Object.defineProperty(dom.window.document, "scrollingElement", { value: dom.window.document.documentElement });
    let opened;
    let collapsed = false;
    React.act(() => root.render(React.createElement(WorkspaceActivity, {
      stageAgents: [],
      working: new Set(),
      observed: [{
        subject: { type: "change", value: "receipts" },
        work: [{ actor: { type: "design_update", value: {
          update_id: "saved-reply", request_revision: "current-revision",
          kind: "document_edit", phase: "applying", has_answers: true,
        } } }],
      }],
      workspace: {
        designing: [], merged: [], waiting: [],
        team: { roles: [], recent_messages: [], channel: "#proj" },
      },
      address: { kind: "change", id: "receipts" },
      changes: [{ change_id: "receipts", summary: "Update receipts" }],
      serviceTitles: new Map(), agents: {
        state: openActivity,
        collapse: () => { collapsed = true; },
      }, disabled: false, disconnected: false,
      onNavigate: (address) => { opened = address; },
    })));
    const activityPanel = host.querySelector("#highbay-agents[data-tab=activity]");
    assert.equal(activityPanel.dataset.state, "open");
    assert.match(activityPanel.querySelector(".activity-panel-role").textContent, /Document edit.*Applying/);
    React.act(() => activityPanel.querySelector(".activity-panel-actions button").click());
    assert.equal(JSON.stringify(opened), JSON.stringify({
      kind: "change", id: "receipts",
      proposal: { revision: "current-revision", receipt: { kind: "update", updateID: "saved-reply" } },
    }));
    assert.equal(collapsed, true);

    const roster = Array.from({ length: 16 }, (_, index) => ({
      role: "builder", handle: `builder-${index}`, service_key: `service-${index}`,
      has_terminal: true, terminal_managed: true, availability: "running",
    }));
    const renderRoster = (roles, needingInput) => root.render(React.createElement(WorkspaceActivity, {
      stageAgents: [],
      working: new Set(roles.filter(({ handle }) => handle !== needingInput).map(({ handle }) => handle)),
      observed: [{ subject: { type: "project", value: {} }, work: roles.map(({ handle }) =>
        agentActivityFixture(handle, handle === needingInput ? "permission" : "working")) }],
      workspace: { waiting: [], team: { channel: "#proj", roles, recent_messages: [] } },
      address: { kind: "project" }, changes: [], serviceTitles: new Map(),
      agents: { state: openActivity },
      disabled: false, disconnected: false,
    }));
    React.act(() => renderRoster(roster.slice(0, 15)));
    const message = host.querySelector('[data-activity-role="builder-12"] [data-activity-compose]');
    assert.ok(message);
    React.act(() => message.focus());
    React.act(() => renderRoster(roster, "builder-15"));
    assert.deepEqual(Array.from(host.querySelectorAll("[data-activity-role]"), (card) => card.dataset.activityRole),
      roster.map(({ handle }) => handle), "a warning from an arriving agent appends without moving the visible cards");
    assert.ok(dom.window.document.activeElement === message, "adding a card keeps the reader's focused action");
    assert.equal(host.querySelector('[data-activity-role="builder-15"] [data-activity-recovery]').textContent, "Open terminal");

    await t.test("a new phone question takes precedence over the saved open Activity panel", () => {
      const { createAgentsController } = bundleModule("src/workspace-agents-controller.ts", domGlobals);
      const preference = "highbay.activity-panel";
      dom.window.localStorage.setItem(preference, "open");
      let hasQuestion = false;
      let hasBackgroundWork = false;
      const team = { team: "proj", channel: "#proj", roles: [roster[0]], recent_messages: [] };
      const agents = createAgentsController({
        render: renderQuestionStage,
        refresh: async () => true,
      });
      function renderQuestionStage() {
        root.render(React.createElement(React.Fragment, null,
          React.createElement("main", null, hasQuestion ? React.createElement("section", {
            "data-activity-question": "expiry-on-saved-revision",
          }) : null),
          React.createElement(WorkspaceActivity, {
            key: "new-phone-question",
            stageAgents: [],
            working: new Set(hasBackgroundWork ? [roster[0].handle] : []),
            observed: hasBackgroundWork ? [{ subject: { type: "project", value: {} },
              work: [agentActivityFixture(roster[0].handle, "working")] }] : [],
            workspace: { team, waiting: [] }, address: { kind: "change", id: "request" }, changes: [], serviceTitles: new Map(),
            agents, disabled: false, disconnected: false,
          }),
        ));
      }
      React.act(renderQuestionStage);
      assert.equal(agents.state.open, false);
      assert.equal(dom.window.localStorage.getItem(preference), "open");
      hasQuestion = true;
      hasBackgroundWork = true;
      React.act(renderQuestionStage);
      assert.equal(agents.state.open, false, "the newly visible question wins over the saved disclosure");
      assert.equal(dom.window.localStorage.getItem(preference), "closed");

      React.act(() => agents.toggle());
      assert.equal(agents.state.open, true, "the person can reopen Activity on this question");
      hasQuestion = false;
      React.act(renderQuestionStage);
      hasQuestion = true;
      React.act(renderQuestionStage);
      assert.equal(agents.state.open, true, "refreshing the same question leaves the reopened Activity panel open");
      dom.window.localStorage.removeItem(preference);
    });

    await t.test("repair opens real Activity on desktop and keeps the person's collapse", () => {
      const { createAgentsController } = bundleModule("src/workspace-agents-controller.ts", domGlobals);
      const preference = "highbay.activity-panel";
      const worker = { role: "test_repair", handle: "repair-worker" };
      let repairState = "working";
      let roleVisible = false;
      let hasTerminal = true;
      let phone = false;
      let view = 0;
      let stage = "Discover";
      let agents = controller();
      dom.window.matchMedia = () => ({ matches: phone, addEventListener() {}, removeEventListener() {} });

      function controller() {
        return createAgentsController({ render, refresh: async () => true });
      }

      function render() {
        const state = hasTerminal ? "working" : "error";
        root.render(React.createElement(WorkspaceActivity, {
          key: `repair-${view}`,
          stage,
          address: { kind: "change", id: "saved-request", discover: stage === "Discover" },
          stageAgents: [],
          working: new Set(roleVisible && state === "working" ? [worker.handle] : []),
          observed: roleVisible ? [{ subject: { type: "project", value: {} },
            work: [agentActivityFixture(worker.handle, state)] }] : [],
          workspace: {
            waiting: [],
            test_repair: { repair_id: "active-repair", state: repairState },
            team: {
              channel: "#proj", recent_messages: [],
              roles: [{
                ...worker, state, has_terminal: hasTerminal, terminal_managed: hasTerminal,
                availability: hasTerminal ? "running" : "unknown",
              }],
            },
          },
          changes: [], serviceTitles: new Map(), agents, disabled: false, disconnected: false,
        }));
      }

      function reopen() {
        view++;
        agents = controller();
        render();
      }

      function roleAction(label) {
        return Array.from(host.querySelectorAll('[data-activity-role="repair-worker"] button'))
          .find((button) => button.textContent.trim() === label);
      }

      React.act(render);
      assert.equal(agents.state.open, false, "wait for observed repair activity");
      roleVisible = true;
      React.act(render);
      assert.equal(agents.state.open, true, "show the observed repair worker on desktop");
      assert.ok(host.querySelector('[data-activity-role="repair-worker"]'));
      assert.ok(roleAction("Open terminal"), "a managed repair with a terminal exposes it");
      assert.equal(dom.window.localStorage.getItem(preference), null, "automatic opening leaves the preference unset");

      hasTerminal = false;
      React.act(render);
      assert.ok(roleAction("Open terminal") === undefined, "losing the repair terminal removes its action");
      assert.ok(roleAction("Message"), "the repair card still offers a message");
      hasTerminal = true;
      React.act(render);
      assert.ok(roleAction("Open terminal"));
      React.act(() => agents.toggle());
      React.act(render);
      assert.equal(agents.state.open, false, "activity refresh respects manual collapse");
      React.act(reopen);
      assert.equal(agents.state.open, false, "reopening Discover respects saved collapse");
      React.act(() => agents.toggle());
      assert.ok(roleAction("Open terminal"), "the user can reopen the same worker's panel");

      dom.window.localStorage.removeItem(preference);
      React.act(reopen);
      assert.equal(agents.state.open, true);
      const setItem = dom.window.Storage.prototype.setItem;
      dom.window.Storage.prototype.setItem = () => { throw new Error("Storage is unavailable"); };
      try {
        React.act(() => agents.toggle());
        React.act(render);
        assert.equal(agents.state.open, false, "a blocked browser still respects collapse during this visit");
      } finally {
        dom.window.Storage.prototype.setItem = setItem;
      }

      dom.window.localStorage.removeItem(preference);
      phone = true;
      React.act(reopen);
      assert.equal(agents.state.open, false, "the phone starts with the compact entry");
      React.act(() => agents.toggle());
      assert.ok(roleAction("Open terminal"), "opening the phone entry exposes the terminal action");

      dom.window.localStorage.removeItem(preference);
      phone = false;
      stage = "Design";
      React.act(reopen);
      assert.equal(agents.state.open, false, "another stage keeps its normal dock behavior");
      stage = "Discover";
      repairState = "discarded";
      React.act(reopen);
      assert.equal(agents.state.open, false, "settled repair no longer opens the dock");
    });
    delete dom.window.matchMedia;

    const longMessages = Array.from({ length: 24 }, (_, i) => ({
      id: `#proj:${i + 1}`, seq: i + 1, target: "#proj",
      sender: i === 0 ? "guide-1" : "you",
      sender_role: i === 0 ? "guide" : "you",
      text: i === 0 ? "Should reservations expire at closing time?" : `Update ${i + 1}`,
      mentions: [],
      reply_to: i === 23 ? 1 : undefined,
      sent_at_ms: now + i * 1000,
    }));
    // Quote test message: message 24 replies to message 5, a person question's
    // service post (visible in the channel through its question key).
    longMessages[4] = {
      id: "#proj:5", seq: 5, target: "#proj", sender: "highbay-1", sender_role: "service",
      text: "Confirm the retention window?", mentions: [],
      sent_at_ms: now + 5000,
    };
    longMessages[23] = {
      ...longMessages[23], reply_to: 5,
    };

    let sends = 0;
    let currentMessages = longMessages.slice(0, 2);
    const makeProps = (overrides = {}) => ({
      replyChoice: null,
      conversation: { team: "proj", channel: "#proj", chorus_status: "connected", messages: currentMessages },
      team: {
        team: "proj", channel: "#proj", chorus_status: "connected",
        roles: [guideRole], recent_messages: currentMessages,
        saved_choices: {}, dismissed_notices: [], max_parallel_builders: 1,
      },
      words: "Expire after 24 hours.",
      files: [],
      recipient: { to: "team" },
      focusSeq: 0,
      readingPosition: { firstVisibleID: null, seenID: undefined, scrollTop: 0, following: true, hasOffscreenLatest: false },
      onRememberReading: () => {},
      busy: false,
      disabled: false,
      message: null,
      readError: null,
      replyTo: undefined,
      personQuestionMessageKeys: new Set([`#proj:5:${now + 5000}`]),
      onCancelReply: () => {},
      onReplyMessage: () => {},
      onRecipient: () => {},
      onRefresh: () => {},
      onTerminal: () => {},
      onWords: () => {},
      onFiles: () => {},
      onSend: () => { sends++; },
      ...overrides,
    });

    // Short feed (fits completely in 360px): focusing msg #1 does NOT show Jump to latest.
    React.act(() => renderChannel(makeProps()));
    const pane = host.querySelector(".workspace-transcript");
    let scrollHeightVal = 120;
    Object.defineProperty(pane, "scrollHeight", { configurable: true, get: () => scrollHeightVal });
    Object.defineProperty(pane, "clientHeight", { configurable: true, get: () => 360 });
    React.act(() => {
      renderChannel(makeProps({ focusMessageID: "#proj:1", focusMessageSeq: 1 }));
      flushRAF();
    });
    assert.equal(host.querySelector(".channel-jump") === null, true,
      "focusing a message when all messages fit on screen must not show Jump to latest");
    assert.equal(host.querySelector('button[aria-label="Agent terminals"]') === null, true,
      "ProjectChannel omits duplicate Agent terminals dropdown");
    assert.equal(host.querySelector('.channel-recipient-select [role="combobox"]')?.textContent, "To: Project channel",
      "the picker names the channel before the sender selects or mentions a recipient");

    // Long feed: scrolling up reveals Jump to latest; sending a reply re-anchors auto-follow & scrolls to bottom.
    currentMessages = longMessages;
    scrollHeightVal = 960;
    React.act(() => {
      renderChannel(makeProps());
    });
    // Quote of #proj:5 renders the person question's service post.
    const quoteText = host.querySelector(".channel-quote")?.textContent ?? "";
    assert.ok(quoteText.includes("Confirm the retention window?"),
      `quoted reply renders the question post: ${quoteText}`);
    assert.equal(quoteText.includes("@You"), false, "person question posts carry no @You addressing");

    React.act(() => {
      pane.scrollTop = 80;
      pane.dispatchEvent(new dom.window.Event("scroll"));
    });
    assert.ok(host.querySelector(".channel-jump button"),
      "scrolling up with offscreen messages shows floating Jump to latest pill");

    // Submitting reply re-anchors following=true, hides Jump to latest, and scrolls new message into view!
    const form = host.querySelector(".workspace-channel-compose");
    React.act(() => {
      form.dispatchEvent(new dom.window.Event("submit", { bubbles: true, cancelable: true }));
    });
    assert.equal(sends, 1, "submitting composer calls onSend");
    assert.ok(host.querySelector(".channel-jump[data-state='closing'][inert]"),
      "sending a reply immediately makes Jump to latest inert during its exit");

    currentMessages = [
      ...longMessages,
      {
        id: "#proj:25", seq: 25, target: "#proj", sender: "you", sender_role: "you", recipient: { type: "none", value: {} },
        text: "Expire after 24 hours.", mentions: [], sent_at_ms: now + 30_000,
      },
    ];
    scrollHeightVal = 1040;
    React.act(() => {
      renderChannel(makeProps({
        words: "",
        deliveryTracker: {
          phase: "delivering", sent: currentMessages.at(-1), agent: guideRole, queuedCount: 1, readByAgent: false,
        },
      }));
    });
    assert.equal(pane.scrollTop, 1040,
      "sending a reply scrolls the user's new message into view even after delivery status mounts");

    // Switching away while scrolled up keeps place, then an external quick-reply
    // (incrementing readingPosition.followSeq) re-anchors auto-follow before returning.
    React.act(() => {
      pane.scrollTop = 40;
      pane.dispatchEvent(new dom.window.Event("scroll"));
    });
    assert.ok(host.querySelector(".channel-jump button"), "scrolling up again shows Jump to latest");
    React.act(() => {
      renderChannel(makeProps(), false);
    });
    React.act(() => {
      renderChannel(makeProps({
        readingPosition: { firstVisibleID: null, seenID: "#proj:25", scrollTop: 40, following: true, hasOffscreenLatest: false, followSeq: 1 },
      }), false);
    });
    React.act(() => {
      renderChannel(makeProps({
        readingPosition: { firstVisibleID: null, seenID: "#proj:25", scrollTop: 40, following: true, hasOffscreenLatest: false, followSeq: 1 },
      }));
    });
    assert.ok(host.querySelector(".channel-jump:not([inert])") === null,
      "external send while ProjectChannel is hidden on another tab re-anchors auto-follow");
    assert.equal(pane.scrollTop, 1040,
      "returning to ProjectChannel after an external send scrolls to the latest message");

    await t.test("a live roster insertion preserves the highlighted mention and Tab recipient", () => {
      const builder = { ...guideRole, role: "builder", handle: "builder-catalog", service_key: "catalog" };
      const newBuilder = { ...builder, handle: "builder-accounts", service_key: "accounts" };
      let inserted;
      const renderMentions = (roles) => {
        const props = makeProps({ words: "@", onWords: (words, recipient) => { inserted = { words, recipient }; } });
        React.act(() => renderChannel({
          ...props, key: "mention-roster", team: { ...props.team, roles },
        }));
      };
      renderMentions([guideRole, builder]);
      const composer = host.querySelector('textarea[aria-label="Message the agents"]');
      // React loaded before JSDOM and uses its fallback input event setup.
      composer.attachEvent = () => {};
      composer.detachEvent = () => {};
      React.act(() => {
        composer.setSelectionRange(1, 1);
        composer.focus();
      });
      const highlighted = () => dom.window.document.getElementById(composer.getAttribute("aria-activedescendant"));
      const press = (key) => React.act(() => composer.dispatchEvent(
        new dom.window.KeyboardEvent("keydown", { key, bubbles: true, cancelable: true }),
      ));
      press("ArrowUp");
      assert.equal(highlighted()?.querySelector(".channel-mention-name")?.textContent, "@all",
        "ArrowUp highlights the last recipient in the initial roster");

      renderMentions([guideRole, newBuilder, builder]);
      assert.equal(highlighted()?.querySelector(".channel-mention-name")?.textContent, "@all",
        "a newly visible Builder must not take the highlighted recipient's place");
      press("Tab");
      assert.equal(inserted?.words, "@all ");
      assert.equal(inserted?.recipient?.to, "team");
      assert.equal(inserted?.recipient?.broadcast, true);
    });

    await t.test("a completed Design update keeps its saved text open and focused", () => {
      const { DesignUpdates } = bundleModule("src/features/inspect/design-updates.tsx", domGlobals);
      const update = {
        update_id: "edit-1",
        accepted_at: new Date(now).toISOString(),
        input: { kind: "document_edit", path: "docs/design.md", markdown: "The same saved text." },
        status: { state: "applying" },
      };
      const earlier = {
        ...update, update_id: "earlier-edit",
        status: { state: "applied", request_revision: "r1", changes: [] },
      };
      const renderUpdates = (item, key = "design-updates") => React.act(() => root.render(React.createElement(DesignUpdates, {
        key,
        changeID: "chg-1", revision: "r2", updates: { items: [earlier, item] },
        open: true, disabled: false, error: null,
        onClose: () => {}, onNavigate: () => {}, onCancel: () => {},
        onResolve: () => {}, onUndo: () => {}, onRestore: () => {},
      })));
      const currentRow = () => host.querySelector("#design-update-edit-1")?.closest(".he");
      renderUpdates(update);
      const before = currentRow();
      const read = [...before.querySelectorAll("button")].find((button) => button.textContent === "Read saved text");
      React.act(() => read.click());
      const reading = before.querySelector("pre");
      reading.focus();
      assert.ok(dom.window.document.activeElement === reading, "focus moves into the saved text");

      renderUpdates({ ...update, status: { state: "applied", request_revision: "r2", changes: [] } });
      assert.equal(currentRow()?.querySelector("pre")?.textContent, "The same saved text.",
        "the saved words must stay expanded when the update moves to Earlier");
      assert.ok(dom.window.document.activeElement === currentRow()?.querySelector("pre"),
        "keyboard focus must stay with the same saved text when its update completes");

      renderUpdates({ ...update, status: { state: "pending" } }, "cancel-update");
      const cancel = [...currentRow().querySelectorAll("button")].find((button) => button.textContent === "Cancel update");
      cancel.focus();
      assert.ok(dom.window.document.activeElement === cancel, "the Cancel update action receives focus");
      renderUpdates({ ...update, status: { state: "cancelled" } }, "cancel-update");
      assert.equal(cancel.isConnected, false);
      assert.ok(dom.window.document.activeElement === currentRow().querySelector(".he-top"),
        "when Cancel update disappears, focus stays in that update");
    });

    await t.test("a requested change keeps the owner's words and follows the outcome of withdrawal", () => {
      const { DesignUpdates } = bundleModule("src/features/inspect/design-updates.tsx", domGlobals);
      const request = {
        update_id: "request-1",
        source: "request",
        accepted_at: new Date(now).toISOString(),
        base: { from: { kind: "revision", request_revision: "r1" } },
        input: { kind: "change_request", subject: { target: { kind: "step", flow_key: "ship", step_key: "receive" } },
          subject_title: "Receive the order", flow_title: "Ship an order",
          text: "Explain what happens if the order arrives twice." },
        status: { state: "applying" },
      };
      const secondRequest = {
        ...request, update_id: "request-2", status: { state: "pending" },
        input: { ...request.input, subject: { target: { kind: "step", flow_key: "ship", step_key: "dispatch" } },
          subject_title: "Dispatch the order" },
      };
      let withdrawn;
      const render = (item) => React.act(() => root.render(React.createElement(DesignUpdates, {
        key: "request-withdrawal", changeID: "chg-1", revision: "r2", updates: { items: [item, secondRequest] },
        open: true, disabled: false, error: null, onClose() {}, onNavigate() {},
        onCancel(id) { withdrawn = id; }, onResolve() {}, onUndo() {}, onRestore() {},
      })));
      const row = () => host.querySelector("#design-update-request-1").closest("article");
      const original = () => row().querySelector(".he-top a");
      render(request);
      assert.equal(original().textContent, "Receive the order");
      assert.equal(original().getAttribute("aria-label"), "View original Receive the order in Ship an order");
      assert.equal(host.querySelector("#design-update-request-2 b").textContent, "Dispatch the order");
      assert.equal(new URL(host.querySelector("#design-update-request-2 a").href).searchParams.get("step"), "dispatch");
      assert.match(row().textContent, /Explain what happens if the order arrives twice\./);
      const withdraw = [...row().querySelectorAll("button")].find((button) => button.textContent.trim() === "Withdraw request");
      assert.ok(withdraw);
      withdraw.focus();
      React.act(() => withdraw.click());
      assert.equal(withdrawn, request.update_id);

      render({ ...request, status: { state: "applied", request_revision: "r2", changes: [] } });
      assert.equal(withdraw.isConnected, false);
      assert.ok(dom.window.document.activeElement === row().querySelector(".he-top"),
        "focus returns to the request heading when Withdraw disappears");
      const source = new URL(original().href);
      assert.equal(source.searchParams.get("revision"), "r1");
      assert.equal(source.searchParams.get("flow"), "ship");
      assert.equal(source.searchParams.get("step"), "receive");
      const version = [...row().querySelectorAll("a")].find((link) => link.textContent === "View resulting version");
      const destination = new URL(version.href);
      assert.equal(destination.searchParams.get("revision"), "r2");
      assert.equal(destination.searchParams.get("view"), "overview");
      assert.equal(destination.searchParams.has("step"), false);
      assert.match(row().textContent, /Explain what happens if the order arrives twice\./);

      render({ ...request, status: { state: "cancelled" } });
      assert.equal(row().querySelector(".st").textContent, "Withdrawn");
      assert.doesNotMatch(row().textContent, /Withdraw request/);
      assert.equal(new URL(original().href).href, source.href);
    });

    await t.test("DetailPane opens beside the work: heading focus, Escape closes, focus returns to the opener", () => {
      const { DetailPane } = bundleModule("src/ui/detail-pane.tsx", domGlobals);
      function Harness({ place }) {
        const [open, setOpen] = React.useState(false);
        return React.createElement("div", {
          ref: (slot) => {
            if (slot !== null) {
              slot.getBoundingClientRect = () => ({ left: 320, top: 120, width: 480 });
            }
          },
        },
          React.createElement("button", { id: "pane-opener", onClick: () => setOpen(true) }, "Open detail"),
          open ? React.createElement(DetailPane, {
            place, title: "Your answers", returnTo: "your request",
            onClose: () => setOpen(false),
          }, React.createElement("p", null, "Saved answers")) : null,
        );
      }
      for (const place of ["rail", "side"]) {
        React.act(() => root.render(React.createElement(Harness, { key: place, place })));
        const opener = host.querySelector("#pane-opener");
        React.act(() => opener.focus());
        React.act(() => opener.click());
        const pane = host.querySelector(".dp");
        assert.ok(pane !== null, `${place} pane renders beside the work`);
        assert.equal(pane.style.left, place === "rail" ? "320px" : "",
          "only the rail pane takes its horizontal position from the host column");
        assert.ok(host.querySelector("dialog") === null, `${place} pane is not a modal dialog`);
        const heading = pane.querySelector("h2");
        assert.ok(dom.window.document.activeElement === heading,
          `${place} pane opening moves focus to its heading`);
        assert.equal(pane.querySelector(".dp-back")?.getAttribute("aria-label"), "Back to your request",
          `${place} pane back button is named from returnTo, which the phone sheet uses`);
        assert.equal(pane.querySelector(".dp-close")?.getAttribute("aria-label"), "Close Your answers",
          `${place} pane close button is named Close + title`);
        assert.ok(pane.querySelector(".dp-expand") === null,
          `${place} pane shows no Expand control without onExpand`);
        const modal = dom.window.document.createElement("dialog");
        modal.setAttribute("open", "");
        host.appendChild(modal);
        React.act(() => {
          dom.window.document.dispatchEvent(new dom.window.KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
        });
        assert.ok(host.querySelector(".dp") !== null,
          `${place} pane stays open while a modal dialog above it owns Escape`);
        modal.remove();
        React.act(() => {
          dom.window.document.dispatchEvent(new dom.window.KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
        });
        assert.ok(host.querySelector(".dp") === null, `${place} pane Escape closes it`);
        assert.ok(dom.window.document.activeElement === opener,
          `${place} pane closing returns focus to the opener`);
      }
    });
  } finally {
    if (root !== null) React.act(() => { root.render(null); });
    Object.assign(globalThis, prevGlobals);
    dom.window.close();
  }

  // 9. Compiled views.html CSS enforces dock separation, desktop feed height, bottom-center Jump pill,
  //    unpinched callout accent bar, clean quote links, caret rotation, and accessible Send keycaps.
  const html = fs.readFileSync(path.join(dirname, "..", "internal", "controlplane", "views.html"), "utf8");
  // The bundle keeps whitespace (ui/build.mjs) so unrelated stylesheet
  // changes merge line by line; normalize it away here so the assertions
  // below judge the declarations, not the printing.
  const css = (html.match(/<style>([\s\S]*?)<\/style>/)?.[1] ?? "")
    .replace(/\s*([{}:;,>+~])\s*/g, "$1")
    .replace(/\s+/g, " ")
    .replace(/;}/g, "}");
  assert.ok(/\.ui-dock\{[^}]*border-block-start:1px solid var\(--border-strong\)/.test(css),
    "dock uses strong top border for clear dark-mode separation");
  assert.ok(/--dock-default-height:\s*min\(300px,\s*60dvh\)/.test(css) &&
    /\.ui-dock\{[^}]*block-size:var\(--dock-opening-height,\s*var\(--dock-preferred-height,\s*var\(--dock-default-height\)\)\)/.test(css),
    "the dock holds its opening height and uses the preferred or 300 px default height when it opens");
  assert.ok(/\.ui-dock\[data-tab=(?:"channel"|channel)\] \.ui-dock-content\{padding-block:var\(--s1\) var\(--s3\)\}/.test(css),
    "channel dock content overrides padding-block only so mobile <=520px keeps 12px inline padding");
  assert.ok(/\.workspace-channel-compose\{[^}]*grid-template-columns:minmax\(0,1fr\)/.test(css) &&
    /\.channel-compose-bar\{[^}]*grid-template-columns:minmax\(0,1fr\)/.test(css),
    "channel composer grids constrain tracks with minmax(0, 1fr)");
  assert.ok(/\.channel-jump\{[^}]*position:absolute[^}]*inset-block-end:[^}]*inset-inline-start:50%[^}]*transform:translateX?\(-50%\)/.test(css),
    "Jump to latest floats at bottom-center of the transcript");
  assert.equal(/\.agent-you-callout/.test(css), false,
    "deleted .agent-you-callout must not linger in compiled views.html CSS");
  assert.ok(/\.arrival-toast::?before\{[^}]*inline-size:3px[^}]*background:var\(--accent\)/.test(css),
    "ArrivalToast uses clipped ::before accent stripe instead of pinched inset shadow");
  assert.ok(/\.channel-quote \.ui-link-button\{[^}]*text-decoration:none/.test(css),
    "Quoted reply link removes broken underline clipping before ellipsis");
  assert.ok(/\.workspace-crew\[data-open=(?:"true"|true)\] \.icon\{transform:rotate\(180deg\)\}/.test(css),
    "Open Agents button flips its caret upward");
  assert.ok(/\.channel-send-hint kbd\{[^}]*currentColor/.test(css),
    "Send shortcut keycap derives contrast from currentColor for light/dark WCAG AA");
  assert.equal(/\.channel-send-hint\{[^}]*opacity:\s*0\.85/.test(css), false,
    "Send shortcut hint does not dim below WCAG AA contrast");
  assert.ok(/\.req-card\{[^}]*border-radius:var\(--r-lg\)/.test(css),
    "resting request card carries the board card shape");
  assert.ok(/\.dp,\.dp\[data-place=(?:"overlay"|overlay)\]\{[^}]*top:var\(--topbar-h\)\s*!important/.test(css),
    "phone sheet top overrides the rail pane's measured inline top");
  assert.ok(/@keyframes dp-rail-top/.test(css) && /animation-timeline:[^;]*--dp-scroll/.test(css),
    "rail pane top travels from its resting position to the app bar on the window scroll timeline");
  assert.ok(/--dp-overlay-width:\s*480px/.test(css),
    "overlay place width is the 480px token hosts inset their canvases by");
  assert.ok(/\.ui-button\[data-variant=(?:"ghost"|ghost)\]\[aria-pressed=(?:"true"|true)\]/.test(css),
    "pressed ghost buttons (History while its pane is open) carry the pressed style");
});

test("DetailPane places derive the desktop close control from the place and always carry returnTo", () => {
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const React = uiRequire("react");
  const { renderToStaticMarkup } = uiRequire("react-dom/server");
  const bundleModule = (entry) => {
    const built = buildSync({
      entryPoints: [path.join(dirname, entry)],
      bundle: true,
      format: "cjs",
      platform: "node",
      write: false,
      external: ["react", "react/jsx-runtime", "react-dom", "radix-ui", "@radix-ui/*", "@xterm/*", "@goadesign/model-viewer"],
    });
    const mod = { exports: {} };
    vm.runInNewContext(built.outputFiles[0].text, {
      module: mod,
      exports: mod.exports,
      URL,
      URLSearchParams,
      Intl,
      TextEncoder,
      navigator: { platform: "MacIntel" },
      require(name) {
        if (name === "react") return React;
        if (name === "react/jsx-runtime") return uiRequire("react/jsx-runtime");
        if (name === "@goadesign/model-viewer") {
          return { ModelViewer: React.forwardRef(() => React.createElement("div", { className: "mdl-viewer" })) };
        }
        return uiRequire(name);
      },
    });
    return mod.exports;
  };
  const { DetailPane } = bundleModule("src/ui/detail-pane.tsx");
  const render = (props) => renderToStaticMarkup(
    React.createElement(DetailPane, props, React.createElement("p", null, "Body")));

  // A root view derives its close control from its place. A view with a
  // parent in the same pane offers Back at desktop and phone widths.
  const rail = render({ place: "rail", title: "Your answers", returnTo: "Search the catalog", onClose: () => {} });
  assert.ok(rail.includes('data-place="rail"'), "rail pane declares its place");
  assert.ok(rail.includes("Back to Search the catalog"), "rail pane renders Back to {returnTo}");
  assert.ok(rail.includes('aria-label="Close Your answers"'), "close control stays in the DOM for the phone bar");
  assert.equal(rail.includes("<dialog"), false, "the pane is never a modal dialog");
  assert.equal(rail.includes(">Expand<"), false, "no Expand control without onExpand");

  const side = render({ place: "side", title: "Baseline check output", returnTo: "Build", onClose: () => {}, onExpand: () => {} });
  assert.ok(side.includes('aria-label="Close Baseline check output"'), "side pane close is named Close + title");
  assert.ok(side.includes('aria-label="Back to Build"'),
    "side pane still carries returnTo for its phone-width back button");
  assert.ok(side.includes(">Expand<"), "Expand renders when onExpand is present");

  const nested = render({
    place: "side", title: "Test source", returnTo: "output",
    onClose: () => {}, back: { onClick: () => {}, ref: React.createRef() },
  });
  assert.ok(nested.includes('aria-label="Back to output"'), "Back names the parent view");

  const sheet = render({ place: "sheet", title: "Your answers", returnTo: "Question 1 of 2", onClose: () => {} });
  assert.ok(sheet.includes('data-place="sheet"'), "sheet pane declares its place");
  assert.ok(sheet.includes('aria-label="Back to Question 1 of 2"'), "sheet back button is named from returnTo");

  const page = fs.readFileSync(path.join(dirname, "../internal/controlplane/views.html"), "utf8");
  const css = postcss.parse(page.match(/<style>([\s\S]*?)<\/style>/)[1]);
  const { JSDOM } = uiRequire("jsdom");
  const dom = new JSDOM(side + nested);
  const backButtons = Array.from(dom.window.document.querySelectorAll(".dp-back"));
  const hiddenBackAt = backButtons.map(() => []);
  css.walkRules((rule) => {
    if (!rule.nodes.some((node) => node.type === "decl" && node.prop === "display" && node.value === "none")) return;
    for (const [index, button] of backButtons.entries()) {
      if (rule.selectors.some((selector) => selector.endsWith(" .dp-back") && button.matches(selector))) {
        hiddenBackAt[index].push(rule.parent.type === "atrule" && rule.parent.name === "media"
          ? rule.parent.params.replaceAll(" ", "") : "all widths");
      }
    }
  });
  assert.deepEqual(hiddenBackAt, [["(width>600px)"], []],
    "the side pane always shows Back for a parent view and shows the root Back on a phone");
  dom.window.close();

  // A rail pane starts at the stage body's top edge, not the app bar: it
  // measures its host column's resting top, and a pane hosted over the
  // whole stage anchors to the first stage-body element below the design
  // studio header.
  const paneSource = fs.readFileSync(path.join(dirname, "src/ui/detail-pane.tsx"), "utf8");
  assert.ok(paneSource.includes("restTop"), "rail pane measures the resting top of its host column");
  assert.ok(paneSource.includes("new ResizeObserver"), "rail pane re-measures through a ResizeObserver on layout change");
  assert.equal(paneSource.includes('addEventListener("scroll"'), false, "rail pane does no JavaScript work per scroll");
  assert.ok(paneSource.includes('setProperty("--dp-rest-top"'), "rail pane records its resting top for the CSS scroll timeline");
  assert.ok(paneSource.includes('querySelector(".design-studio-head")'),
    "stage-hosted rail panes anchor below the design studio header");
});

test("Design reading scales diagrams into readable bounds, preserves zoom on resize, filters Flows, cleans Contracts, and docks Goa source", () => {
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const React = uiRequire("react");
  const jsxRuntime = uiRequire("react/jsx-runtime");
  const { renderToStaticMarkup } = uiRequire("react-dom/server");
  const { JSDOM } = uiRequire("jsdom");
  const { window } = new JSDOM(`<div id="stage"><div id="scroll"><svg><g class="zoom">
    <g class="edges">
      <g class="edge" id="g1-internal" data-from="catalog" data-to="loans" data-box="60 525 180 150">
        <text data-field="label" data-box="80 560 120 24">Reads loan status</text></g>
      <g class="edge" id="g1-entry" data-from="member" data-to="intake" data-box="30 65 180 165">
        <text data-field="label" data-box="70 145 120 24">Finds a book</text></g>
      <g class="edge" id="g1-pickup-call" data-from="pickup" data-to="desk" data-box="680 675 180 150">
        <text data-field="label" data-box="710 720 120 24">Confirms pickup</text></g>
    </g>
    <g class="nodes">
      <g class="node" id="g1-catalog" data-box="58 488 135 95"><text data-field="name" data-box="70 515 100 24">Catalog</text></g>
      <g class="node" id="g1-loans" data-box="58 625 135 96"><text data-field="name" data-box="70 655 100 24">Loans</text></g>
      <g class="node" id="g1-member" data-box="40 20 130 95"><text data-field="name" data-box="50 55 100 24">Member</text></g>
      <g class="node" id="g1-intake" data-box="37 180 132 100"><text data-field="name" data-box="50 210 100 24">Intake</text></g>
      <g class="node" id="g1-pickup" data-box="680 580 150 155"><text data-field="name" data-box="690 665 100 24">Pickup</text></g>
      <g class="node" id="g1-desk" data-box="676 776 142 81"><text data-field="name" data-box="690 805 100 24">Desk</text></g>
    </g><g class="mdl-overlays">
        <g class="mdl-diff-mark" id="g1-pickup-badge" data-node="pickup" data-box="685 554 105 30">
          <text>Changed</text></g>
      </g></g></svg></div></div>`);
  const bundleModule = (entry) => {
    const built = buildSync({
      entryPoints: [path.join(dirname, entry)],
      bundle: true,
      format: "cjs",
      platform: "node",
      write: false,
      external: ["react", "react/jsx-runtime", "react-dom", "radix-ui", "@radix-ui/*", "@xterm/*", "@goadesign/model-viewer"],
    });
    const mod = { exports: {} };
    vm.runInNewContext(built.outputFiles[0].text, {
      module: mod,
      exports: mod.exports,
      URL,
      URLSearchParams,
      Intl,
      TextEncoder,
      CSS: { escape: (key) => key },
      SVGSVGElement: window.SVGSVGElement,
      SVGGraphicsElement: window.SVGElement,
      navigator: { platform: "MacIntel" },
      require(name) {
        if (name === "react") return React;
        if (name === "react/jsx-runtime") return jsxRuntime;
        if (name === "@goadesign/model-viewer") {
          return { ModelViewer: React.forwardRef(() => React.createElement("div", { className: "mdl-viewer" })) };
        }
        return uiRequire(name);
      },
    });
    return mod.exports;
  };
  // 1. Diagram viewport math keeps fixed sequence scale, clamps C4 into readable bounds,
  //    enables horizontal scroll for wide phone diagrams, and preserves user zoom on resize.
  const layoutMod = bundleModule("src/ui/diagram-layout.ts");
  const stage = window.document.getElementById("stage");
  const scroller = window.document.getElementById("scroll");
  const drawing = stage.querySelector("g.zoom");
  Object.defineProperties(stage, { clientWidth: { value: 356 }, clientHeight: { value: 260 } });
  drawing.getBBox = () => ({ x: 0, y: 0, width: 1100, height: 950 });
  drawing.getScreenCTM = () => ({ a: 1, d: 1, e: 0, f: 0 });
  for (const item of stage.querySelectorAll("[data-box]")) {
    const [left, top, width, height] = item.getAttribute("data-box").split(" ").map(Number);
    item.getBoundingClientRect = () => ({ left, top, width, height, right: left + width, bottom: top + height });
  }
  const node = (key) => stage.querySelector(`#g1-${key}`);
  const expectOpening = (keys, reason, wholeNodes = []) => {
    layoutMod.fitDiagramCentered(stage, scroller, { fit: () => assert.fail("fixture must use the scrollable SVG") },
      { sequence: false, fitWhole: false });
    const [tx, ty, scale] = drawing.getAttribute("transform").match(/-?[\d.]+/g).map(Number);
    for (const key of keys) {
      const part = node(key);
      const useWholePart = part.classList.contains("mdl-diff-mark") || wholeNodes.includes(key);
      const b = (useWholePart ? part : part.querySelector("text")).getBoundingClientRect();
      assert.ok(tx + b.left * scale >= scroller.scrollLeft &&
        tx + b.right * scale <= scroller.scrollLeft + stage.clientWidth &&
        ty + b.top * scale >= scroller.scrollTop &&
        ty + b.bottom * scale <= scroller.scrollTop + stage.clientHeight, `${reason}: ${key}`);
    }
  };
  expectOpening(["member", "entry", "intake"], "an unmarked diagram starts at its entry, even when that edge is listed second");
  node("entry").setAttribute("data-to", "catalog");
  node("pickup-call").setAttribute("data-from", "loans");
  expectOpening(["member", "entry"], "an entry with one intact endpoint outranks a middle call with two", ["member"]);
  node("entry").setAttribute("data-to", "intake");
  node("pickup-call").setAttribute("data-from", "pickup");
  for (const [key, mark] of [["pickup", "mdl-diff-added"], ["pickup", "mdl-proposed"],
    ["pickup-call", "mdl-diff-changed"], ["pickup-call", "mdl-diff-removed"]]) {
    node(key).classList.add(mark);
    expectOpening(["pickup", "pickup-call", "desk", "pickup-badge"], `the ${mark} exchange and status badge stay together`, ["pickup"]);
    node(key).classList.remove(mark);
  }
  node("pickup").classList.add("mdl-diff-added");
  node("member").classList.add("mdl-highlighted");
  node("pickup-call").classList.add("mdl-highlighted", "mdl-diff-changed");
  expectOpening(["pickup", "pickup-call", "desk"], "a marked call takes precedence over a call to a marked node");
  node("pickup-call").classList.remove("mdl-highlighted", "mdl-diff-changed");
  node("member").classList.remove("mdl-highlighted");
  node("entry").classList.add("mdl-highlighted");
  expectOpening(["member", "entry", "intake"], "an explicitly traced path takes precedence over a diff");
  node("loans").classList.add("selected");
  expectOpening(["loans", "internal"], "an explicit selection takes precedence over the traced path");
  const selectedMarks = layoutMod.diagramInteractionMarks(stage);
  node("loans").classList.remove("selected");
  const tracedMarks = layoutMod.diagramInteractionMarks(stage);
  assert.equal(layoutMod.newDiagramInteractionMark(tracedMarks, selectedMarks), undefined,
    "closing a selection does not reopen an existing highlighted path");
  node("entry").classList.remove("mdl-highlighted");
  const diffOnly = layoutMod.diagramInteractionMarks(stage);
  assert.equal(layoutMod.newDiagramInteractionMark(diffOnly, tracedMarks), undefined,
    "clearing a path does not reopen a proposed change underneath it");
  node("pickup").classList.add("selected");
  assert.equal(layoutMod.newDiagramInteractionMark(layoutMod.diagramInteractionMarks(stage), diffOnly), node("pickup"),
    "selecting an already marked change still reveals that service");
  window.close();
  const firstSequenceExchange = {
    focus: { x: 310, y: 75, width: 230, height: 38 },
    context: { x: 270, y: 0, width: 300, height: 113 },
  };
  const narrowSeqDesktop = layoutMod.computeDiagramFit({
    box: { x: 0, y: 0, width: 420, height: 320 },
    width: 760,
    height: 460,
    sequence: true,
  });
  const wideSeqPhone = layoutMod.computeDiagramFit({
    box: { x: 0, y: 0, width: 920, height: 480 },
    width: 358,
    height: 360,
    sequence: true,
    readingStart: firstSequenceExchange,
  });
  assert.equal(narrowSeqDesktop.scale, 0.75, "short sequence keeps the shared reading scale");
  assert.equal(wideSeqPhone.scale, narrowSeqDesktop.scale, "wide phone sequence keeps the same label scale");
  assert.equal(wideSeqPhone.scrollX, true, "wide phone sequence scrolls horizontally inside its frame");
  assert.ok(wideSeqPhone.canvasWidth > 358, "wide phone sequence expands internal SVG canvas width");
  const firstExchangeLeft = wideSeqPhone.tx + 310 * wideSeqPhone.scale - wideSeqPhone.scrollLeft;
  assert.ok(firstExchangeLeft >= 0 && firstExchangeLeft + 230 * wideSeqPhone.scale <= 358, "the phone starts on the whole first exchange");
  const participantLeft = wideSeqPhone.tx + 270 * wideSeqPhone.scale - wideSeqPhone.scrollLeft;
  assert.ok(participantLeft >= 0 && participantLeft + 300 * wideSeqPhone.scale <= 358, "the first exchange shows its participant names when they fit");
  const expandedSeqPhone = layoutMod.computeResizedDiagramState({
    box: { x: 0, y: 0, width: 920, height: 480 }, width: 390, height: 780,
    prevWidth: 358, prevHeight: 360, curScale: wideSeqPhone.scale, curTx: wideSeqPhone.tx, curTy: wideSeqPhone.ty,
    curScrollLeft: wideSeqPhone.scrollLeft, userZoomed: false, hasPanned: false, sequence: true,
    readingStart: firstSequenceExchange,
  });
  assert.equal(expandedSeqPhone.scale, wideSeqPhone.scale, "a taller viewport keeps the reading scale");
  assert.ok(expandedSeqPhone.scrollX, "a larger frame does not silently switch to Fit");
  const scrolledSeqPhone = layoutMod.computeResizedDiagramState({
    box: { x: 0, y: 0, width: 920, height: 480 }, width: 390, height: 300,
    prevWidth: 358, prevHeight: 360, curScale: wideSeqPhone.scale, curTx: wideSeqPhone.tx, curTy: wideSeqPhone.ty,
    curScrollLeft: 250, curScrollTop: 40, userZoomed: false, hasPanned: false, sequence: true,
    readingStart: firstSequenceExchange,
  });
  assert.ok(Math.abs(scrolledSeqPhone.scrollLeft + 390 / 2 - (250 + 358 / 2)) <= 1,
    "the viewport stays with the exchange the reader scrolled to");
  assert.ok(scrolledSeqPhone.scrollTop > 0, "reading a later step does not scroll back to the start on resize");

  const c4Phone = layoutMod.computeDiagramFit({
    box: { x: 0, y: 0, width: 700, height: 520 },
    width: 358,
    height: 350,
    sequence: false,
  });
  assert.equal(c4Phone.scale, 0.78, "narrow C4 diagram keeps reading scale");
  assert.equal(c4Phone.scrollX, true, "wide phone C4 scrolls horizontally inside its frame");
  assert.equal(c4Phone.scrollY, true, "tall phone C4 scrolls vertically inside its frame instead of clipping bottom nodes");
  assert.equal(c4Phone.scrollLeft, 0, "wide phone C4 starts flush left so left actors are not sliced on initial load");
  const connectedScope = { x: 660, y: 400, width: 390, height: 200 };
  const c4Scope = layoutMod.computeDiagramFit({
    box: { x: 0, y: 0, width: 1200, height: 900 }, width: 390, height: 450, sequence: false,
    readingStart: { focus: { x: 790, y: 450, width: 100, height: 40 }, context: connectedScope },
  });
  const scopeLeft = c4Scope.tx + connectedScope.x * c4Scope.scale - c4Scope.scrollLeft;
  const scopeTop = c4Scope.ty + connectedScope.y * c4Scope.scale - c4Scope.scrollTop;
  assert.ok(scopeLeft >= 0 && scopeLeft + connectedScope.width * c4Scope.scale <= 390 &&
    scopeTop >= 0 && scopeTop + connectedScope.height * c4Scope.scale <= 450,
  "a cropped architecture opens on the connected scope when it fits");

  const resizedAuto = layoutMod.computeResizedDiagramState({
    box: { x: 0, y: 0, width: 700, height: 520 },
    width: 358,
    height: 350,
    prevWidth: 1360,
    prevHeight: 530,
    curScale: 0.85,
    curTx: 380,
    curTy: 40,
    curScrollLeft: 0,
    sequence: false,
    userZoomed: false,
    hasPanned: false,
  });
  assert.equal(resizedAuto.scale, 0.78, "unzoomed desktop->phone resize keeps reading scale");
  const resizedWhole = layoutMod.computeResizedDiagramState({
    box: { x: 0, y: 0, width: 700, height: 900 },
    width: 358, height: 350, prevWidth: 1360, prevHeight: 530,
    curScale: 0.5, curTx: 380, curTy: 40, curScrollLeft: 0,
    sequence: true, fitWhole: true, userZoomed: false, hasPanned: false,
  });
  assert.ok(resizedWhole.scale < 0.5);
  assert.equal(resizedWhole.scrollX, false, "an opened wide sequence stays fitted after a passive resize");
  assert.equal(resizedWhole.scrollY, false, "an opened tall sequence stays fitted after a passive resize");

  const resizedZoomedPhone = layoutMod.computeResizedDiagramState({
    box: { x: 0, y: 0, width: 700, height: 520 },
    width: 358,
    height: 350,
    prevWidth: 1360,
    prevHeight: 530,
    curScale: 1.25,
    curTx: 240,
    curTy: 20,
    curScrollLeft: 0,
    sequence: false,
    userZoomed: true,
    hasPanned: false,
  });
  assert.equal(resizedZoomedPhone.scale, 1.25, "user zoom scale is preserved on desktop->phone resize");
  assert.equal(resizedZoomedPhone.scrollX, true, "zoomed phone diagram stays reachable via horizontal scroll");

  const resizedZoomedBack = layoutMod.computeResizedDiagramState({
    box: { x: 0, y: 0, width: 700, height: 520 },
    width: 1360,
    height: 530,
    prevWidth: 358,
    prevHeight: 350,
    curScale: resizedZoomedPhone.scale,
    curTx: resizedZoomedPhone.tx,
    curTy: resizedZoomedPhone.ty,
    curScrollLeft: resizedZoomedPhone.scrollLeft,
    sequence: false,
    userZoomed: true,
    hasPanned: false,
  });
  assert.equal(resizedZoomedBack.scale, 1.25, "user zoom scale survives desktop->phone->desktop round trip");
  assert.equal(resizedZoomedBack.scrollX, false, "returning to wide desktop re-centers without excess horizontal scroll");

  // 1b. computeCenteredZoomLayout keeps multi-step button zoom centered with non-negative SVG bounds
  //     and preserves the exact diagram point under a wheel cursor.
  const zoomBox = { x: 100, y: 50, width: 700, height: 520 };
  let zoomState = layoutMod.computeDiagramFit({
    box: zoomBox, width: 1360, height: 530, sequence: false,
  });
  for (let i = 0; i < 6; i++) {
    const next = layoutMod.computeCenteredZoomLayout({
      box: zoomBox,
      width: 1360,
      height: 530,
      curScale: zoomState.scale,
      curTx: zoomState.tx,
      curTy: zoomState.ty,
      curScrollLeft: zoomState.scrollLeft,
      curScrollTop: zoomState.scrollTop,
      factor: 1.2,
      hasPanned: false,
      sequence: false,
    });
    assert.ok(next !== undefined, "zoom step advances scale");
    zoomState = next;
  }
  assert.equal(zoomState.scrollX, true, "6-step desktop zoom activates horizontal scroll");
  assert.equal(zoomState.scrollY, true, "6-step desktop zoom activates vertical scroll");
  assert.ok(zoomState.tx + zoomBox.x * zoomState.scale >= 0, "scrolled SVG x origin stays non-negative");
  assert.ok(zoomState.ty + zoomBox.y * zoomState.scale >= 0, "scrolled SVG y origin stays non-negative");
  const drawCenterScreenX = zoomState.tx + (zoomBox.x + zoomBox.width / 2) * zoomState.scale - zoomState.scrollLeft;
  assert.ok(Math.abs(drawCenterScreenX - 1360 / 2) <= 2, "6-step centered zoom stays centered without horizontal drift");

  const cursor = { x: 980, y: 180 };
  const worldBeforeX = (cursor.x - (zoomState.tx - zoomState.scrollLeft)) / zoomState.scale;
  const worldBeforeY = (cursor.y - (zoomState.ty - zoomState.scrollTop)) / zoomState.scale;
  const cursorZoomed = layoutMod.computeCenteredZoomLayout({
    box: zoomBox,
    width: 1360,
    height: 530,
    curScale: zoomState.scale,
    curTx: zoomState.tx,
    curTy: zoomState.ty,
    curScrollLeft: zoomState.scrollLeft,
    curScrollTop: zoomState.scrollTop,
    factor: 1.2,
    hasPanned: true,
    sequence: false,
    anchor: { ...cursor, source: "wheel" },
  });
  assert.ok(cursorZoomed !== undefined, "cursor zoom produces next layout");
  const worldAfterX = (cursor.x - (cursorZoomed.tx - cursorZoomed.scrollLeft)) / cursorZoomed.scale;
  const worldAfterY = (cursor.y - (cursorZoomed.ty - cursorZoomed.scrollTop)) / cursorZoomed.scale;
  assert.ok(Math.abs(worldAfterX - worldBeforeX) <= 1.5, "cursor zoom preserves diagram X under cursor");
  assert.ok(Math.abs(worldAfterY - worldBeforeY) <= 1.5, "cursor zoom preserves diagram Y under cursor");

  const readingBox = { x: 0, y: 0, width: 1000, height: 1070 };
  const readingFit = layoutMod.computeDiagramFit({
    box: readingBox, width: 1200, height: 500, sequence: false, fitWhole: true,
  });
  const selected = { x: 500, y: 250 };
  const reading = layoutMod.computeCenteredZoomLayout({
    box: readingBox, width: 1200, height: 500, curScale: readingFit.scale,
    curTx: readingFit.tx, curTy: readingFit.ty, curScrollLeft: 0, curScrollTop: 0,
    factor: 1.68, hasPanned: false, sequence: false, anchor: { ...selected, source: "reading" },
  });
  const selectedWorldX = (selected.x - readingFit.tx) / readingFit.scale;
  const selectedWorldY = (selected.y - readingFit.ty) / readingFit.scale;
  assert.equal(reading.scrollX, false, "the enlarged drawing still fits across the desktop");
  assert.equal(reading.scrollY, true, "the enlarged drawing can be scrolled vertically");
  assert.equal(reading.tx + selectedWorldX * reading.scale, selected.x,
    "reading zoom holds the selected screen point on a fitting axis");
  assert.ok(Math.abs(reading.ty + selectedWorldY * reading.scale - reading.scrollTop - selected.y) <= 1,
    "reading zoom holds the selected screen point on a scrolling axis");

  const narrowFit = layoutMod.computeDiagramFit({
    box: readingBox, width: 800, height: 500, sequence: false, fitWhole: true,
  });
  const edge = layoutMod.computeCenteredZoomLayout({
    box: readingBox, width: 800, height: 500, curScale: narrowFit.scale,
    curTx: narrowFit.tx, curTy: narrowFit.ty, curScrollLeft: 0, curScrollTop: 0,
    factor: 1.68, hasPanned: false, sequence: false,
    anchor: { x: narrowFit.tx + 900 * narrowFit.scale, y: 250, source: "reading" },
  });
  assert.equal(edge.scrollX, false);
  assert.equal(edge.tx, 36, "reading zoom stops at the frame edge when the selected point cannot stay in place");
  assert.ok(edge.tx + readingBox.width * edge.scale < 800, "the entire fitting axis remains visible");

  // 2. flowDocumentMarkdown omits single-service linear diagrams, retains multi-service diagrams,
  //    and humanizes snake_case branch headings.
  const docMod = bundleModule("src/features/inspect/design-document.tsx");
  const modelJson = JSON.stringify({
    model: {
      people: [
        { id: "p1", key: "library_member", name: "Library Member (VIP)" },
        { id: "p2", name: "Librarian" },
      ],
      softwareSystems: [{ id: "sys", containers: [{ id: "c1" }, { id: "c2" }] }],
    },
    views: {
      dynamicViews: [
        { key: "single-svc", elements: [{ id: "p1" }, { id: "c1" }] },
        { key: "single-note", elements: [{ id: "c1" }] },
        { key: "multi-svc", elements: [{ id: "p1" }, { id: "c1" }, { id: "c2" }] },
      ],
    },
  });
  const flowsFixture = [
    {
      key: "f1",
      title: "Search catalog",
      story: "Catalog discovery",
      description: "Find available books by title.",
      complete: true,
      diagram_view_key: "single-svc",
      steps: [
        { key: "s1", actor_key: "library_member", kind: "trigger", summary: "Search catalog", is_outcome: false, requires_confirmation: false, after: [], assumptions: [], calls: [], publishes: [], dispatches: [], processes: [] },
        { key: "s2", kind: "happens", summary: "See results", is_outcome: true, requires_confirmation: false, after: ["s1"], assumptions: [], calls: [], publishes: [], dispatches: [], processes: [] },
        { key: "b1", branch_label: "record_is_missing", kind: "happens", summary: "Show empty note", is_outcome: true, requires_confirmation: false, after: ["s1"], assumptions: [], calls: [], publishes: [], dispatches: [], processes: [] },
      ],
      branches: [{ label: "record_is_missing", diagram_view_key: "single-note", step_keys: ["b1"] }],
      examples: [{ key: "ex1", title: "Happy search", input: "Query", expect: "Results", verification_kind: "deterministic", step_values: {} }],
      decisions: [],
    },
    {
      key: "f2",
      title: "Confirm pickup",
      story: "Catalog discovery",
      complete: true,
      diagram_view_key: "multi-svc",
      steps: [
        { key: "m1", kind: "trigger", summary: "Ask status", is_outcome: false, requires_confirmation: false, after: [], assumptions: [], calls: [], publishes: [], dispatches: [], processes: [] },
        { key: "m2", kind: "happens", summary: "Confirm pickup", is_outcome: true, requires_confirmation: false, after: ["m1"], assumptions: [], calls: [], publishes: [], dispatches: [], processes: [] },
      ],
      branches: [],
      examples: [],
      decisions: [],
    },
  ];
  const md = docMod.flowDocumentMarkdown(flowsFixture, modelJson);
  assert.equal(md.includes("diagrams/single-svc.svg"), false, "single-service flow omits redundant sequence diagram");
  assert.equal(md.includes("diagrams/single-note.svg"), false, "single-node branch omits redundant sequence diagram");
  assert.ok(md.includes("diagrams/multi-svc.svg"), "multi-service flow retains sequence diagram");
  assert.equal(md.includes("record_is_missing"), false, "raw snake_case branch label is humanized in flows.md");
  assert.ok(md.includes("## Search catalog") && md.includes("### Record is missing"),
    "single-story flows.md keeps flat flow and humanized branch headings");

  // 3. DesignMarkdown omits redundant Open diagram links while preserving Walk this sequence on proposals.
  const mdViewMod = bundleModule("src/ui/design-markdown.tsx");
  const baseSnapshot = {
    subject_kind: "repository_head",
    compared_with: "none",
    stale: false,
    refresh_state: "succeeded",
    head_verified: true,
    baseline_layout_dirty: false,
    layout_json: "{}",
    model_json: modelJson,
    proposal_flow_keys: [],
    areas: [
      { key: "a1", title: "Catalog search", story: "Catalog discovery", container_key: "catalog", owned_state: [] },
      { key: "a2", title: "Copy availability", story: "Catalog discovery", container_key: "catalog", owned_state: [] },
    ],
    flows: flowsFixture,
    decisions: [
      { key: "d1", flow_key: "f2", prompt: "Should holds expire after 3 days?", assessment: openDecisionAssessment, options: [], impact: [] },
    ],
    decision_removals: [],
    decision_answers: [],
    skeptic_findings: [],
    skeptic_status: "reviewed",
    defects_to_recheck: [],
    diagnostics: [],
    changes: [],
    based_on: [],
    agreed_predecessors: [],
    trace_ticks: [
      {
        flow_key: "f1",
        tick: 1,
        steps: [{ step_key: "s1", container_key: "catalog", c4_edge_keys: [] }],
      },
      {
        flow_key: "f1",
        tick: 2,
        steps: [{ step_key: "s2", container_key: "catalog", c4_edge_keys: [] }],
      },
    ],
    services_views: [{ view_key: "services", title: "Services" }],
    system_context_views: [],
    pulse_streams: [],
    pulse_pools: [],
    service_contracts: [
      {
        service_key: "catalog",
        container_key: "catalog",
        title: "catalog",
        transports: ["http"],
        area_keys: ["a1", "a2"],
        owned_state: [],
        methods: [{ name: "status", exposure_key: "http/status", doc_symbol: "catalog.status", kind: "http", access: [], callers: [], errors: [], wire: { request_fields: [], responses: [] } }],
        types: [],
        agents: [],
        agent_tools: [],
        publishes: [],
        subscribes: [],
        dispatches: [],
        processes: [],
        clients: [
          { caller_service: "catalog", target_key: "loans", package_name: "loans", kind: "http", doc_symbol: "catalog.loans", operations: ["status"] },
          { caller_service: "catalog", target_key: "notices", package_name: "noticescli", kind: "grpc", doc_symbol: "catalog.notices", operations: ["notify"] },
        ],
      },
      {
        service_key: "loans",
        container_key: "loans",
        title: "loans",
        transports: ["http"],
        area_keys: [],
        owned_state: [],
        methods: [{ name: "status", exposure_key: "http/status", doc_symbol: "loans.status", kind: "http", access: [], callers: [], errors: [], wire: { request_fields: [], responses: [] } }],
        types: [],
        agents: [],
        agent_tools: [],
        publishes: [],
        subscribes: [],
        dispatches: [],
        processes: [],
        clients: [],
      },
      {
        service_key: "notices",
        container_key: "notices",
        title: "notices",
        transports: ["grpc"],
        area_keys: [],
        owned_state: [],
        methods: [{ name: "notify", exposure_key: "grpc/notify", doc_symbol: "notices.notify", kind: "grpc", access: [], callers: [], errors: [], wire: { request_fields: [], responses: [] } }],
        types: [],
        agents: [],
        agent_tools: [],
        publishes: [],
        subscribes: [],
        dispatches: [],
        processes: [],
        clients: [],
      },
    ],
    design_docs: {
      files: ["docs/design/index.md"],
      has_modular_index: true,
      markdown_files: { "docs/design/index.md": "# System\n" },
      decision_docs: {},
      service_docs: {},
      source_files: {
        "design/design.go": "// Service(\"fake\") in a comment\npackage design\n",
        "services/catalog/design/design.go": "package design\n",
      },
      refs: [],
    },
  };
  const addr = (design) => ({ kind: "project-design", design });
  const docNoWalkHtml = renderToStaticMarkup(React.createElement(mdViewMod.DesignMarkdown, {
    markdown: md,
    file: "docs/design/flows.md",
    snapshot: baseSnapshot,
    address: addr,
    onNavigate: () => {},
  }));
  assert.equal(docNoWalkHtml.includes("Open diagram"), false, "DesignMarkdown omits redundant Open diagram links");
  const docWithWalkHtml = renderToStaticMarkup(React.createElement(mdViewMod.DesignMarkdown, {
    markdown: md,
    file: "docs/design/flows.md",
    snapshot: baseSnapshot,
    address: addr,
    flowAddress: (walk) => ({ kind: "change", id: "chg-1", proposal: { revision: "rev-1", walk } }),
    onNavigate: () => {},
  }));
  assert.ok(docWithWalkHtml.includes("Walk this sequence"), "DesignMarkdown preserves Walk this sequence on proposals");

  // 4. FlowsView uses List-Detail layout, humanizes branches, and omits diagrams for single-service flows.
  const flowsMod = bundleModule("src/features/inspect/flows-view.tsx");
  const flowsSingleHtml = renderToStaticMarkup(React.createElement(flowsMod.FlowsView, {
    snapshot: baseSnapshot,
    selectedFlowKey: "f1",
    overviewViewKey: "services",
    address: addr,
    onNavigate: () => {},
  }));
  assert.ok(flowsSingleHtml.includes('class="fl-rail"') && flowsSingleHtml.includes('aria-label="Search flows"'),
    "FlowsView renders always-present searchable List-Detail rail");
  assert.ok(flowsSingleHtml.includes("Record is missing") && !flowsSingleHtml.includes("record_is_missing"),
    "FlowsView humanizes branch titles");
  assert.equal(flowsSingleHtml.includes('class="ui-design-diagram"'), false,
    "FlowsView omits diagram box on single-service linear flow");
  assert.equal(flowsSingleHtml.split("Find available books by title.").length - 1, 1,
    "FlowsView renders flow description once without duplicating it inside FlowStepLane");
  assert.ok(flowsSingleHtml.includes("Start · Library Member (VIP)") && flowsSingleHtml.includes("Outcome"),
    "FlowStepLane resolves person.key display name verbatim and surfaces plain Start/Outcome labels");
  assert.equal(flowsSingleHtml.includes('class="fl-group-head"'), false,
    "single-story FlowsView stays flat without Story headings");
  assert.equal(flowsSingleHtml.includes('class="fl-story"'), false,
    "single-story FlowsView omits Story eyebrow");
  assert.equal(flowsSingleHtml.includes("1 question"), false,
    "Current design (repository_head) never shows phantom open proposal question badges");
  const flowsProposalHtml = renderToStaticMarkup(React.createElement(flowsMod.FlowsView, {
    snapshot: { ...baseSnapshot, subject_kind: "proposal" },
    openDecisionKeys: new Set(["d1"]),
    selectedFlowKey: "f1",
    overviewViewKey: "services",
    address: addr,
    onNavigate: () => {},
  }));
  assert.ok(flowsProposalHtml.includes("1 question"),
    "FlowsView rail highlights flows with unanswered proposal questions");
  assert.ok(flowsSingleHtml.includes("view=architecture&amp;diagram=services&amp;flow=f1"),
    "Inspect in Architecture carries the active flow key to highlight its path");

  const flowsMultiHtml = renderToStaticMarkup(React.createElement(flowsMod.FlowsView, {
    snapshot: baseSnapshot,
    selectedFlowKey: "f2",
    overviewViewKey: "services",
    address: addr,
    onNavigate: () => {},
  }));
  assert.ok(flowsMultiHtml.includes('class="ui-design-diagram"'),
    "FlowsView renders sequence diagram on multi-service flow");

  const inspectMod = bundleModule("src/features/inspect/inspect-view.tsx");
  const archHighlightHtml = renderToStaticMarkup(React.createElement(inspectMod.InspectView, {
    snapshot: baseSnapshot,
    request: async () => ({ ok: false, status: 500 }),
    onRefresh: () => {},
    position: { kind: "architecture", viewKey: "services", flowKey: "f1" },
    onNavigate: () => {},
  }));
  assert.ok(archHighlightHtml.includes('class="arch-flow-banner"') && archHighlightHtml.includes("Search catalog"),
    "Architecture tab highlights a bound flow passed via URL and offers Back to flow / Clear highlight");
  const archUnboundHtml = renderToStaticMarkup(React.createElement(inspectMod.InspectView, {
    snapshot: baseSnapshot,
    request: async () => ({ ok: false, status: 500 }),
    onRefresh: () => {},
    position: { kind: "architecture", viewKey: "services", flowKey: "f2" },
    onNavigate: () => {},
  }));
  assert.equal(archUnboundHtml.includes('class="arch-flow-banner"'), false,
    "Architecture tab omits highlight banner when the requested flow has no bound trace elements");
  const proposalSnapshot = { ...baseSnapshot, subject_kind: "proposal", proposal_view_key: "proposal" };
  const proposalOverviewDefaultHtml = renderToStaticMarkup(React.createElement(inspectMod.InspectView, {
    snapshot: proposalSnapshot,
    subject: { title: "Check", changeID: "chg-1", revision: "rev-1" },
    request: async () => ({ ok: false, status: 500 }),
    onRefresh: () => {},
    position: { kind: "overview" },
    onNavigate: () => {},
  }));
  assert.ok(proposalOverviewDefaultHtml.includes("view=architecture&amp;diagram=services&amp;flow=f1"),
    "proposal Overview keeps flow 0 Architecture target consistent before clicking the rail");

  // 4b. Multi-Story designs group All flows and Design doc flows.md by Story and
  //     qualify duplicate Area titles across different Stories in Contracts.
  const multiStoryFlows = [
    flowsFixture[0],
    {
      ...flowsFixture[1],
      story: "Member loans",
      steps: [
        ...flowsFixture[1].steps,
        { key: "mb1", branch_label: "record_is_missing", kind: "happens", summary: "Show missing pickup note", is_outcome: true, requires_confirmation: false, after: ["m1"], assumptions: [], calls: [], publishes: [], dispatches: [], processes: [] },
      ],
      branches: [{ label: "record_is_missing", step_keys: ["mb1"] }],
    },
    {
      key: "f3",
      title: "Browse editions",
      story: "Catalog discovery",
      complete: true,
      steps: [
        { key: "e1", kind: "trigger", summary: "Open editions", is_outcome: false, requires_confirmation: false, after: [], assumptions: [], calls: [], publishes: [], dispatches: [], processes: [] },
        { key: "e2", kind: "happens", summary: "List editions", is_outcome: true, requires_confirmation: false, after: ["e1"], assumptions: [], calls: [], publishes: [], dispatches: [], processes: [] },
      ],
      branches: [],
      examples: [],
      decisions: [],
    },
  ];
  const multiStorySnapshot = {
    ...baseSnapshot,
    areas: [
      { key: "a1", title: "Catalog work", story: "Catalog discovery", container_key: "catalog", owned_state: [] },
      { key: "a2", title: "Catalog work", story: "Member loans", container_key: "catalog", owned_state: [] },
    ],
    flows: multiStoryFlows,
  };
  const multiStoryMd = docMod.flowDocumentMarkdown(multiStoryFlows, modelJson);
  assert.ok(multiStoryMd.includes("## Catalog discovery\n\n### Search catalog"),
    "multi-story flows.md nests flows under Story h2 headings");
  assert.ok(multiStoryMd.includes("#### Record is missing"),
    "multi-story flows.md nests branches under h4 subheadings");
  assert.ok(multiStoryMd.includes("## Member loans\n\n### Confirm pickup"),
    "multi-story flows.md emits each enclosing Story section");
  const multiDocHtml = renderToStaticMarkup(React.createElement(docMod.DesignDocument, {
    snapshot: multiStorySnapshot,
    position: { kind: "document", file: "docs/design/flows.md" },
    address: addr,
    onNavigate: () => {},
  }));
  assert.ok(multiDocHtml.includes('title="Search catalog · Record is missing"') &&
    multiDocHtml.includes('title="Confirm pickup · Record is missing"'),
    "duplicate h4 subheadings in DesignDocument outline carry their parent Flow context rather than Story title");
  assert.ok(
    multiDocHtml.includes('data-level="top"><a class="workspace-link" href="/views?view=document&amp;file=docs%2Fdesign%2Fflows.md&amp;section=catalog-discovery"') &&
    multiDocHtml.includes('data-level="sub"><a class="workspace-link" href="/views?view=document&amp;file=docs%2Fdesign%2Fflows.md&amp;section=search-catalog"') &&
    multiDocHtml.includes('data-level="detail"><a class="workspace-link" href="/views?view=document&amp;file=docs%2Fdesign%2Fflows.md&amp;section=record-is-missing"'),
    "DesignDocument outline differentiates Story (top), Flow (sub), and Branch/Example (detail) levels",
  );

  const multiStoryFlowsHtml = renderToStaticMarkup(React.createElement(flowsMod.FlowsView, {
    snapshot: multiStorySnapshot,
    selectedFlowKey: "f1",
    overviewViewKey: "services",
    address: addr,
    onNavigate: () => {},
  }));
  assert.ok(multiStoryFlowsHtml.includes('<h3 class="fl-group-head">Catalog discovery</h3>') &&
    multiStoryFlowsHtml.includes('<h3 class="fl-group-head">Member loans</h3>'),
    "multi-story FlowsView groups rail items under enclosing Story headings");
  assert.ok(multiStoryFlowsHtml.includes('<p class="fl-story">Catalog discovery</p>'),
    "multi-story FlowsView shows the enclosing Story eyebrow in the detail pane");
  const searchRailIdx = multiStoryFlowsHtml.indexOf("Search catalog");
  const browseRailIdx = multiStoryFlowsHtml.indexOf("Browse editions");
  const confirmRailIdx = multiStoryFlowsHtml.indexOf("Confirm pickup");
  assert.ok(searchRailIdx > 0 && browseRailIdx > searchRailIdx && confirmRailIdx > browseRailIdx,
    "interleaved Stories group together in desktop rail order");
  const pickerMarkup = multiStoryFlowsHtml.slice(multiStoryFlowsHtml.indexOf('class="fl-pick"'));
  assert.ok(pickerMarkup.includes("Catalog discovery · Search catalog"),
    "mobile picker prefixes Story names for multi-story designs");

  const savedDuplicate = renderToStaticMarkup(React.createElement(flowsMod.FlowsView, {
    snapshot: { ...baseSnapshot, flows: [flowsFixture[0], { ...flowsFixture[0], key: "f1-alternative" }] },
    saved: true,
    selectedFlowKey: "f1-alternative",
    address: (design) => ({ kind: "change", id: "chg-1", proposal: { revision: "rev-1", saved: true, design } }),
    onNavigate: () => {},
  }));
  assert.match(savedDuplicate, /class="fl-item-title">Search catalog · Catalog discovery · f1<\/span>/);
  assert.match(savedDuplicate, /class="fl-item-title">Search catalog · Catalog discovery · f1-alternative<\/span>/);
  assert.match(savedDuplicate, /aria-label="Flow"><span class="ui-select-value"><span[^>]*>Search catalog · Catalog discovery · f1-alternative<\/span>/,
    "the phone picker retains the qualifier of the saved flow it opened");
  assert.match(savedDuplicate, /<h2>Search catalog · Catalog discovery · f1-alternative<\/h2>/);

  // 5. ContractsView keeps distinct Areas intact, disambiguates same-title Areas across Stories,
  //    leaves same-Story duplicate Area titles unqualified, and eliminates 3x target repetition under Clients it uses.
  const contractsMod = bundleModule("src/features/inspect/contracts-view.tsx");
  assert.deepEqual(
    contractsMod.formatServiceAreas(["a1", "a2"], baseSnapshot.areas),
    ["Catalog search", "Copy availability"],
    "formatServiceAreas leaves unique Area titles unqualified",
  );
  assert.deepEqual(
    contractsMod.formatServiceAreas(["a1", "a2"], [
      { key: "a1", title: "Catalog work", story: "Catalog discovery", container_key: "catalog", owned_state: [] },
      { key: "a2", title: "Catalog work", story: "Catalog discovery", container_key: "catalog", owned_state: [] },
    ]),
    ["Catalog work", "Catalog work"],
    "formatServiceAreas does not redundantly qualify duplicate Area titles within the same Story",
  );
  assert.deepEqual(
    contractsMod.formatServiceAreas(["a1", "a2"], multiStorySnapshot.areas),
    ["Catalog work (Catalog discovery)", "Catalog work (Member loans)"],
    "formatServiceAreas qualifies duplicate Area titles with their enclosing Story name",
  );
  const contractsHtml = renderToStaticMarkup(React.createElement(contractsMod.ContractsView, {
    snapshot: baseSnapshot,
    position: { kind: "contracts", serviceKey: "catalog" },
    address: addr,
    onNavigate: () => {},
  }));
  assert.ok(contractsHtml.includes("Catalog search, Copy availability"), "ContractsView preserves distinct service Areas");
  const contractsMultiHtml = renderToStaticMarkup(React.createElement(contractsMod.ContractsView, {
    snapshot: multiStorySnapshot,
    position: { kind: "contracts", serviceKey: "catalog" },
    address: addr,
    onNavigate: () => {},
  }));
  assert.ok(contractsMultiHtml.includes("Catalog work (Catalog discovery), Catalog work (Member loans)"),
    "ContractsView disambiguates same-title Areas across different Stories");
  assert.equal(contractsHtml.includes("loans.status"), false, "Clients it uses omits repeated service prefix on operations");
  assert.equal(contractsHtml.includes("HTTP · <code>loans</code>"), false, "Clients it uses omits package name identical to target service");
  assert.ok(contractsHtml.includes("noticescli"), "Clients it uses keeps distinct package names");
  assert.ok(contractsHtml.includes(">status<"), "Clients it uses renders clean operation link");

  // 6. defaultSourceFile resolves from evaluated StudioSourceIndex rather than text search.
  const sourceMod = bundleModule("src/features/inspect/source-view.tsx");
  const fileNames = ["design/design.go", "services/catalog/design/design.go"];
  assert.equal(
    sourceMod.defaultSourceFile(
      { services: [{ name: "catalog", definition: { file: "services/catalog/design/design.go", line: 3, column: 1 }, methods: [] }], types: [], symbols: [], references: [] },
      fileNames,
    ),
    "services/catalog/design/design.go",
    "defaultSourceFile selects the first evaluated service file from the source index",
  );
  assert.equal(
    sourceMod.defaultSourceFile(undefined, fileNames),
    "design/design.go",
    "defaultSourceFile falls back to first sorted file when source index is absent",
  );
});

test("BuildView List-Detail supports sticky click selection, keyboard tablist navigation, target reset, and motionless needs_you checklists", async () => {
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const esbuild = uiRequire("esbuild");
  const React = uiRequire("react");
  const jsxRuntime = uiRequire("react/jsx-runtime");
  const { createRoot } = uiRequire("react-dom/client");
  const { JSDOM } = uiRequire("jsdom");
  const dom = new JSDOM("<!doctype html><html><body><div id=\"root\"></div></body></html>", {
    url: "http://localhost/views?change=chg-lib",
  });
  dom.window.matchMedia = () => ({ matches: false });
  const domGlobals = {
    window: dom.window,
    document: dom.window.document,
    HTMLElement: dom.window.HTMLElement,
    HTMLButtonElement: dom.window.HTMLButtonElement,
    Element: dom.window.Element,
    Node: dom.window.Node,
  };
  const bundleModule = (entry) => {
    const out = esbuild.buildSync({
      entryPoints: [path.join(dirname, entry)],
      bundle: true,
      format: "cjs",
      platform: "node",
      write: false,
      external: ["react", "react/jsx-runtime", "react-dom", "react-dom/client", "@goadesign/model-viewer", "@xterm/*"],
    });
    const mod = { exports: {} };
    vm.runInNewContext(out.outputFiles[0].text, {
      module: mod,
      exports: mod.exports,
      console,
      Date,
      Intl,
      URLSearchParams,
      queueMicrotask,
      setTimeout,
      clearTimeout,
      setInterval,
      clearInterval,
      ...domGlobals,
      require: (name) => {
        if (name === "react") return React;
        if (name === "react/jsx-runtime") return jsxRuntime;
        if (name === "react-dom") return uiRequire("react-dom");
        if (name === "@goadesign/model-viewer" || name.startsWith("@xterm/")) return {};
        return uiRequire(name);
      },
    });
    return mod.exports;
  };
  const prev = {
    window: globalThis.window,
    document: globalThis.document,
    HTMLElement: globalThis.HTMLElement,
    Element: globalThis.Element,
    Node: globalThis.Node,
    IS_REACT_ACT_ENVIRONMENT: globalThis.IS_REACT_ACT_ENVIRONMENT,
  };
  Object.assign(globalThis, domGlobals, { IS_REACT_ACT_ENVIRONMENT: true });
  let root = null;
  try {
    const { BuildView } = bundleModule("src/features/build/build-view.tsx");
    const host = dom.window.document.getElementById("root");
    root = createRoot(host);
    const catalogRole = {
      role: "builder", handle: "builder-catalog", service_key: "catalog",
      active_change_id: "chg-lib", state: "working", attention: "none", assignment: "nothing_owed",
      has_terminal: true, terminal_managed: true, availability: "running",
      progress: {
        change_id: "chg-lib", stage: "building", headline: "Catalog handler", updated_at: "2026-12-09T12:00:00Z",
        steps: [
          { title: "Define catalog handler", status: "done" },
          { title: "Run catalog tests", status: "in_progress" },
        ],
      },
    };
    const loansRole = {
      role: "builder", handle: "builder-loans", service_key: "loans",
      active_change_id: "chg-lib", state: "needs_you", attention: "permission", assignment: "nothing_owed",
      has_terminal: true, terminal_managed: true, availability: "running",
      progress: {
        change_id: "chg-lib", stage: "building", headline: "Loans handler", updated_at: "2026-12-09T12:01:00Z",
        steps: [{ title: "Add loan validation", status: "in_progress" }],
      },
    };
    const baseProps = {
      targetID: "tgt-1",
      heading: "0 of 2 services checked",
      phase: "implementing",
      workChangeIDs: new Set(["chg-lib"]),
      serviceTitles: new Map([["catalog", "Catalog"], ["loans", "Loans"]]),
      services: [
        { id: "catalog", title: "Catalog", detail: "Building", checked: false, active: true, conflicts: [], builder: catalogRole },
        {
          id: "loans", title: "Loans", detail: "Needs permission", checked: false, attention: true, conflicts: [],
          builder: loansRole,
          blocker: { worker: { role: "builder", handle: "builder-loans", service_key: "loans" }, blocker: { kind: "needs_attention", reason: "permission" } },
        },
      ],
      included: [{ id: "chg-lib", title: "Add holds", address: { kind: "change", id: "chg-lib" } }],
      waiting: [],
      proposals: [],
      onNavigate: () => {},
      busy: false,
    };

    // 1. Initial auto-follow picks blocked Loans row, retaining its checklist motionless.
    React.act(() => { root.render(React.createElement(BuildView, baseProps)); });
    const detail = () => host.querySelector("#build-stage-detail");
    assert.equal(detail().getAttribute("data-build-row"), "service:loans",
      "initial auto-follow selects blocked service row");
    assert.equal(detail().textContent.includes("Add loan validation"), false,
      "the activity panel owns the Builder's live checklist");
    assert.ok(detail().querySelector('[data-animated="true"]') === null,
      "needs_you Builder checklist stays motionless");

    // 2. Clicking Catalog switches detail pane and sticks even when phase changes to verifying on same targetID.
    const catalogTab = host.querySelector('[id="build-tab-service:catalog"]');
    React.act(() => { catalogTab.click(); });
    assert.equal(detail().getAttribute("data-build-row"), "service:catalog");
    assert.equal(catalogTab.getAttribute("aria-selected"), "true");
    assert.ok(detail().querySelector('[data-animated="true"]') === null,
      "the Build task list stays motionless");

    React.act(() => { root.render(React.createElement(BuildView, { ...baseProps, phase: "verifying" })); });
    assert.equal(detail().getAttribute("data-build-row"), "service:catalog",
      "manual selection stays sticky across polling updates for the same targetID");

    // 3. Keyboard ArrowDown / End / Home move selection and focus across the left tablist.
    catalogTab.focus();
    React.act(() => {
      catalogTab.dispatchEvent(new dom.window.KeyboardEvent("keydown", { key: "End", bubbles: true, cancelable: true }));
    });
    assert.equal(detail().getAttribute("data-build-row"), "verify", "End key selects Verify row");
    assert.equal(dom.window.document.activeElement?.id, "build-tab-verify", "End key moves focus to Verify tab");
    React.act(() => {
      dom.window.document.activeElement.dispatchEvent(
        new dom.window.KeyboardEvent("keydown", { key: "Home", bubbles: true, cancelable: true }),
      );
    });
    assert.equal(detail().getAttribute("data-build-row"), "service:catalog", "Home key returns to first row");

    // 4. Changing targetID resets manual selection back to auto-follow, and failure flow keys render human labels.
    React.act(() => {
      root.render(React.createElement(BuildView, {
        ...baseProps,
        targetID: "tgt-2",
        phase: "verification_failed",
        serviceTitles: new Map([["catalog", "Library"], ["loans", "Library"]]),
        flowLabels: new Map([
          ["catalog_flow_2", "Library · Check book availability"],
          ["loans_flow_1", "Library · Check book availability"],
        ]),
        verification: {
          latest_attempt: {
            number: 1,
            run_id: "run-1",
            state: "failed",
            accepted_at: "2026-12-09T12:05:00Z",
            inputs_current: true,
            failure_reasons: [
              { reason: "Expected Available.", service_key: "catalog", flow_key: "catalog_flow_2" },
              { reason: "Expected Available.", service_key: "loans", flow_key: "loans_flow_1" },
              { reason: "Timeout checking notices.", flow_key: "notices_flow_3" },
            ],
          },
        },
      }));
    });
    assert.equal(detail().getAttribute("data-build-row"), "verify",
      "new targetID resets sticky manual selection to defaultSelectedBuildRow");
    const failureRows = [...detail().querySelectorAll(".build-failure-list li")];
    assert.equal(failureRows.length, 2, "the same diagnostic is printed once for consecutive recorded targets");
    assert.deepEqual([...failureRows[0].querySelectorAll(".build-failure-meta .ui-badge")].map(item => item.textContent),
      ["Library (catalog) · Check book availability", "Library (loans) · Check book availability"],
      "each service keeps its matching flow even when both titles are the same");
    assert.ok(detail().textContent.includes("Notices flow 3"),
      "unmapped flow_key renders a humanized fallback rather than raw snake_case");
    assert.equal(/catalog_flow_2|notices_flow_3/.test(detail().textContent), false,
      "raw snake_case flow_key never leaks into Build verification attempts");
    React.act(() => {
      root.render(React.createElement(BuildView, {
        ...baseProps, targetID: "tgt-bounded-failures", phase: "verification_failed",
        verification: {
          latest_attempt: {
            number: 1, run_id: "run-bounded", state: "failed", accepted_at: "2026-12-09T12:05:00Z",
            inputs_current: true,
            failure_reasons: [
              { reason: "The diagnostic was shortened…", service_key: "catalog" },
              { reason: "The diagnostic was shortened…", service_key: "loans" },
              { reason: "A private acceptance test did not pass." },
            ],
          },
        },
      }));
    });
    const boundedReasons = [...detail().querySelectorAll(".build-failure-list li > span:first-child")];
    assert.deepEqual(boundedReasons.map(reason => reason.textContent),
      ["The diagnostic was shortened…", "The diagnostic was shortened…", "A private acceptance test did not pass."],
      "Verify preserves separate truncated summaries and the safe unattributed failure in order");
    React.act(() => {
      root.render(React.createElement(BuildView, {
        ...baseProps, targetID: "tgt-unattributed-failures", phase: "verification_failed",
        verification: {
          latest_attempt: {
            number: 1, run_id: "run-unattributed", state: "failed", accepted_at: "2026-12-09T12:05:00Z",
            inputs_current: true,
            failure_reasons: [
              { reason: "Expected Available.", service_key: "catalog" },
              { reason: "Expected Available." },
            ],
          },
        },
      }));
    });
    const unattributed = [...detail().querySelectorAll(".build-failure-list li")];
    assert.equal(unattributed.length, 2, "identical wording without a target does not borrow the other failure’s service");
    assert.ok(unattributed[1].querySelector(".build-failure-meta") === null,
      "the unattributed failure has no service label");

    // 5. ARIA tablist semantics: vertical orientation on ul and presentation on li items.
    const tablist = host.querySelector("ul.build-list");
    assert.equal(tablist?.getAttribute("aria-orientation"), "vertical", "vertical stage list declares aria-orientation=vertical");
    assert.ok(Array.from(tablist?.children ?? []).every((li) => li.getAttribute("role") === "presentation"),
      "ul[role=tablist] li children declare role=presentation");

    // 6. loadingSlices never hides Verify when workspace overview already carries a verification failure.
    React.act(() => {
      root.render(React.createElement(BuildView, {
        ...baseProps,
        targetID: "tgt-loading-fail",
        loadingSlices: true,
        services: [],
        phase: "verification_failed",
        verification: {
          latest_attempt: {
            number: 1, run_id: "run-f", state: "failed", accepted_at: "2026-12-09T12:05:00Z",
            inputs_current: true, failure_reasons: [{ reason: "Stock check failed.", service_key: "catalog" }],
          },
        },
      }));
    });
    assert.equal(detail().getAttribute("data-build-row"), "verify",
      "Verify renders immediately from workspace overview while service details are loading");
    assert.ok(detail().textContent.includes("Stock check failed.") &&
      detail().textContent.includes("Highbay sends these failures to the Builders for repair"),
      "unblocked verification_failed explains automatic repair handoff immediately");

    // 6b. A Builder whose terminal waits on the person holds the repair: the handoff note names it
    //     and opens its row, which says why, beside a stopped worker the recovery banner names.
    const waitingAttempt = {
      number: 1, run_id: "run-w", state: "failed", accepted_at: "2026-12-09T12:05:00Z",
      inputs_current: true, failure_reasons: [{ reason: "Loans returned 500.", service_key: "loans" }],
    };
    const waitingLoans = {
      id: "loans", title: "Loans", detail: "Needs you", checked: false, attention: true, conflicts: [], builder: loansRole,
      blocker: { worker: { role: "builder", handle: "builder-loans", service_key: "loans" }, blocker: { kind: "needs_attention", reason: "unknown" } },
    };
    React.act(() => {
      root.render(React.createElement(BuildView, {
        ...baseProps, targetID: "tgt-waiting", phase: "verification_failed",
        services: [baseProps.services[0], waitingLoans], verification: { latest_attempt: waitingAttempt },
      }));
    });
    assert.equal(detail().getAttribute("data-build-row"), "verify");
    assert.ok(detail().textContent.includes(
      "Highbay sends these failures to the Builders for repair. Builder · Loans is waiting for you."),
      "the repair handoff names the Builder that waits on the person");
    const openLoans = [...detail().querySelectorAll("button")].find((button) => button.textContent === "Open Loans");
    assert.ok(openLoans, "the note opens the waiting row");
    React.act(() => { openLoans.click(); });
    assert.equal(detail().getAttribute("data-build-row"), "service:loans");
    assert.ok(detail().textContent.includes("Waiting for your input in its terminal."),
      "a terminal that reports no reason still says it waits for input there");
    assert.ok(dom.window.document.activeElement === detail().querySelector("h2"), "focus moves to the opened row");

    const stoppedCatalog = {
      ...baseProps.services[0],
      blocker: { worker: { role: "builder", handle: "builder-catalog", service_key: "catalog" }, blocker: { kind: "ended_managed" } },
    };
    React.act(() => {
      root.render(React.createElement(BuildView, {
        ...baseProps, targetID: "tgt-waiting-repair", phase: "repairing",
        recovery: { reason: "Builder · Catalog stopped before finishing.", action: "Start the agents", recover: () => {} },
        services: [stoppedCatalog, waitingLoans],
        verification: { latest_attempt: waitingAttempt, repair_attempt: waitingAttempt },
      }));
    });
    React.act(() => { host.querySelector('[id="build-tab-verify"]').click(); });
    assert.ok(detail().textContent.includes(
      "Builder · Loans is waiting for you. Highbay will run verification again once the updated services are checked."),
      "repair copy never claims a Builder that waits on the person is repairing");
    assert.equal(detail().textContent.includes("Builders are repairing"), false);
    React.act(() => { host.querySelector('[id="build-tab-service:loans"]').click(); });
    assert.ok(detail().textContent.includes("Waiting for your input in its terminal."),
      "the recovery banner for a stopped worker leaves a waiting worker's reason in place");

    // 6c. A waiting Builder says why beside Open terminal, in the last row of
    //     its detail: the reason appearing adds nothing above that row, so the
    //     checklist does not move. A reported reason reads as reported, and
    //     without a terminal button the sentence names the terminal.
    const loansActivity = agentActivityFixture("builder-loans", "question",
      [{ title: "Add loan validation", status: "in_progress" }], "Loans handler").actor.value;
    const terminalActions = { restarting: false, message: () => {}, terminal: () => {}, restart: () => {} };
    const renderLoans = (blocker, builder = loansRole) => React.act(() => {
      root.render(React.createElement(BuildView, {
        ...baseProps, targetID: "tgt-waiting-terminal", phase: "implementing", workerActions: terminalActions,
        services: [baseProps.services[0], { ...waitingLoans, builder, activity: loansActivity, report: loansActivity, blocker }],
      }));
    });
    const terminalRow = () => [...detail().children].find((child) =>
      [...child.querySelectorAll("button")].some((button) => button.textContent === "Open terminal"));
    const aboveTerminal = () => {
      const children = [...detail().children];
      return children.slice(0, children.indexOf(terminalRow())).map((child) => child.outerHTML);
    };
    renderLoans(undefined);
    React.act(() => { host.querySelector('[id="build-tab-service:loans"]').click(); });
    assert.ok(detail().querySelector('[aria-label="Builder checklist"]'), "the Loans row shows its checklist");
    const settled = aboveTerminal();
    renderLoans(waitingLoans.blocker);
    assert.ok(terminalRow().textContent.includes("Waiting for your input."),
      "the reason sits beside Open terminal, which already says where to answer");
    assert.deepEqual(aboveTerminal(), settled, "the reason adds nothing above the terminal row");
    const permission = { ...waitingLoans.blocker, blocker: { kind: "needs_attention", reason: "permission" } };
    renderLoans(permission);
    assert.ok(terminalRow().textContent.includes("Needs permission."), "a reported reason reads as reported");
    assert.deepEqual(aboveTerminal(), settled, "a reported reason also stays in the terminal row");
    // A managed program that failed while its terminal stays open reports
    // the error from a stopped session, which offers no Open terminal: the
    // reason is still the last line of the detail.
    const stoppedActivity = agentActivityFixture("builder-loans", "stopped").actor.value;
    React.act(() => {
      root.render(React.createElement(BuildView, {
        ...baseProps, targetID: "tgt-waiting-terminal", phase: "implementing", workerActions: terminalActions,
        services: [baseProps.services[0], {
          ...waitingLoans, builder: { ...loansRole, state: "error", availability: "stopped" }, activity: stoppedActivity,
          blocker: { ...waitingLoans.blocker, blocker: { kind: "needs_attention", reason: "error" } },
        }],
      }));
    });
    assert.ok(terminalRow() === undefined, "a stopped Builder with an error has no Open terminal row");
    assert.equal(detail().lastElementChild.textContent, "Agent error.",
      "without a terminal action, the reason is the last line of the detail");

    // 7. Retrying verification has one action within the detail pane.
    React.act(() => {
      root.render(React.createElement(BuildView, {
        ...baseProps,
        targetID: "tgt-blockers",
        phase: "verification_blocked",
        recovery: { reason: "Automatic verification could not start: docker unreachable", action: "Run verification now", recover: () => {} },
        autoVerifyFailure: { reason: "docker unreachable", failed_at: "2026-12-09T12:06:00Z" },
        onVerifyNow: () => {},
      }));
    });
    assert.ok(host.querySelector(".build-alerts") === null,
      "recovery lives inside #build-stage-detail so .build-list never shifts");
    assert.equal((detail().textContent.match(/Run verification now/g) ?? []).length, 1,
      "Run verification now is rendered once, not duplicated");

    // 8. Service repair evidence follows the exact service or recorded flow.
    const buildModelMod = bundleModule("src/features/build/build-model.ts");
    const repairAttempt = {
      number: 1, run_id: "run-rep", state: "failed", accepted_at: "2026-12-09T12:05:00Z",
      inputs_current: false,
      failure_reasons: [
        { reason: "Orders timeout.", service_key: "orders", flow_key: "catalog-flow" },
        { reason: "Catalog mismatch.", flow_key: "catalog-flow" },
        { reason: "A private acceptance test did not pass." },
      ],
    };
    const repairBuild = {
      ...baseProps, targetID: "tgt-repair", phase: "repairing",
      verification: { latest_attempt: repairAttempt, repair_attempt: repairAttempt },
      flowServices: new Map([["catalog-flow", new Set(["catalog"])]]),
      verdict: { kind: "verdict", id: "chg-lib", runID: "another-run" },
      onFocusAgent: () => {},
    };
    React.act(() => { root.render(React.createElement(BuildView, {
      ...repairBuild, targetID: "tgt-repair-notices",
      services: [{ id: "notices", title: "Notices", detail: "Repairing", checked: false, active: true, conflicts: [] }],
    })); });
    assert.ok(detail().querySelector(".build-failure-list") === null,
      "a service without a matching target receives no borrowed failures");
    const fullRepairResult = detail().querySelector('a[href*="verdict=run-rep"]');
    assert.equal(fullRepairResult?.textContent, "Review result", "the full report opens the actual repair run");
    React.act(() => { root.render(React.createElement(BuildView, {
      ...repairBuild,
      services: [{ id: "catalog", title: "Catalog", detail: "Repairing", checked: false, active: true, conflicts: [], builder: catalogRole }],
    })); });
    assert.equal(detail().getAttribute("data-build-row"), "service:catalog");
    assert.ok(detail().textContent.includes("Catalog mismatch."),
      "a recorded flow identifies the service when an explicit service is absent");
    assert.equal(detail().textContent.includes("A private acceptance test did not pass."), false,
      "an unattributed failure stays with the full verification result");
    assert.equal(detail().textContent.includes("Orders timeout."), false,
      "service repair panel omits failures attributed exclusively to other services");

    // 9. Keyboard focus inside #build-stage-detail survives repairing -> checked -> review_ready,
    //    and clears cleanly back to auto-follow if the focused element is ever removed.
    const builderFocusBtn = detail().querySelector(".build-detail-worker button");
    assert.ok(builderFocusBtn !== null, "Builder focus button renders in detail pane");
    React.act(() => { builderFocusBtn.focus(); });
    assert.ok(dom.window.document.activeElement === builderFocusBtn,
      "focus starts on the Builder action in the detail pane");
    React.act(() => {
      root.render(React.createElement(BuildView, {
        ...baseProps,
        targetID: "tgt-repair",
        phase: "verifying",
        services: [
          { id: "catalog", title: "Catalog", detail: "Checked", checked: true, active: false, conflicts: [], builder: catalogRole },
        ],
        verification: {
          latest_attempt: {
            number: 2, run_id: "run-ver", state: "running", accepted_at: "2026-12-09T12:08:00Z",
            inputs_current: true, failure_reasons: [],
          },
          repair_attempt: repairAttempt,
        },
        onFocusAgent: () => {},
      }));
    });
    assert.equal(detail().getAttribute("data-build-row"), "service:catalog",
      "focus inside #build-stage-detail survives service transitioning to checked during verifying");
    assert.ok(dom.window.document.activeElement === builderFocusBtn,
      "Builder button stays mounted and focused when the service becomes checked");
    assert.ok(host.querySelector('[id="build-tab-service:catalog"] [data-check-settling]'),
      "the same service row settles its check when it becomes checked");
    React.act(() => {
      root.render(React.createElement(BuildView, {
        ...baseProps,
        targetID: "tgt-repair",
        phase: "review_ready",
        services: [
          { id: "catalog", title: "Catalog", detail: "Checked", checked: true, active: false, conflicts: [], builder: catalogRole },
        ],
        verdict: { kind: "verdict", id: "chg-lib", runID: "run-pass" },
        verification: {
          latest_attempt: {
            number: 2, run_id: "run-pass", state: "passed", accepted_at: "2026-12-09T12:09:00Z",
            inputs_current: true, failure_reasons: [],
          },
        },
        onFocusAgent: () => {},
      }));
    });
    assert.equal(detail().getAttribute("data-build-row"), "service:catalog",
      "focus inside #build-stage-detail prevents auto-switching away to Verify on review_ready");
    assert.ok(dom.window.document.activeElement === builderFocusBtn,
      "keyboard focus stays on the focused Builder button across checked -> review_ready");
    assert.ok(host.querySelector(".build-stage-actions")?.textContent?.includes("Review result"),
      "the header opens the verification result while the user remains in service detail");
    // If the focused control is ever unmounted (for example builder role disappears), focusPinned clears
    // instead of leaving the user stuck on the service panel.
    React.act(() => {
      root.render(React.createElement(BuildView, {
        ...baseProps,
        targetID: "tgt-repair",
        phase: "review_ready",
        services: [
          { id: "catalog", title: "Catalog", detail: "Checked", checked: true, active: false, conflicts: [], builder: undefined },
        ],
        verdict: { kind: "verdict", id: "chg-lib", runID: "run-pass" },
        verification: {
          latest_attempt: {
            number: 2, run_id: "run-pass", state: "passed", accepted_at: "2026-12-09T12:09:00Z",
            inputs_current: true, failure_reasons: [],
          },
        },
        onFocusAgent: () => {},
      }));
    });
    assert.equal(detail().getAttribute("data-build-row"), "verify",
      "unmounting the focused element clears focusPinned and reveals Verify instead of sticking");

    // 10. Paused during repair keeps failure headline + paused copy; all-ready pre-verify says Starting…
    assert.equal(
      buildModelMod.buildHeading(
        { change_id: "chg-lib", request_revision: "r1", started_at: "2026-12-09T12:00:00Z", total_slices: 1, checked_slices: 0 },
        {
          target: { id: "tgt-repair", agreements: [], project_commit: "a".repeat(40), started_at: "2026-12-09T12:00:00Z" },
          phase: "repairing",
          paused: true,
          setup: { progress: { state: "ready" } },
          running_attached_workers: [],
          worker_blockers: [],
          verification: { latest_attempt: repairAttempt, repair_attempt: repairAttempt },
        },
      ),
      "Verification failed",
      "pausing during repair preserves Verification failed headline alongside Paused badge",
    );
    assert.deepEqual(
      structuredClone(buildModelMod.buildVerifySummary("implementing", undefined, undefined, true, false)),
      { status: "active", summary: "Starting…", pulse: false, settled: false },
      "all services checked and tests accepted before first attempt shows Starting…",
    );
    React.act(() => {
      root.render(React.createElement(BuildView, {
        ...baseProps,
        targetID: "tgt-paused-repair",
        phase: "repairing",
        paused: true,
        services: [{ id: "catalog", title: "Catalog", detail: "Checked", checked: true, conflicts: [] }],
        verification: { latest_attempt: repairAttempt, repair_attempt: repairAttempt },
      }));
    });
    assert.ok(detail().textContent.includes("Run #1 failed") &&
      !detail().textContent.includes("paused") &&
      !detail().textContent.includes("repair in progress") &&
      !detail().textContent.includes("Builders are repairing"),
      "paused during repair never claims repair is in progress");

    // 6d. One Builder checked catalog and now repairs loans, while the Tester
    //     that already submitted its tests waits on a permission prompt. Both
    //     go from the server through buildStageWork: Verify names each worker
    //     once and opens its live row, each row's actions reach that row's
    //     agent, and the checked catalog row offers no action of its worker.
    const { WorkspaceBuildStage } = bundleModule("src/workspace-build-stage.tsx");
    const sharedAttempt = {
      number: 1, run_id: "run-shared", state: "failed", accepted_at: "2026-12-09T12:05:00Z",
      inputs_current: true, failure_reasons: [{ reason: "Loans returned 500.", service_key: "loans" }],
    };
    const sharedTarget = {
      target: { id: "tgt-shared", agreements: [{ change_id: "chg-lib", request_revision: "r1" }] },
      paused: false, setup: { progress: { state: "ready" } }, phase: "repairing", running_attached_workers: [],
      worker_blockers: [
        { worker: { role: "builder", handle: "builder-1", service_key: "loans" }, blocker: { kind: "needs_attention", reason: "unknown" } },
        { worker: { role: "test_writer", handle: "tester-1" }, blocker: { kind: "needs_attention", reason: "permission" } },
      ],
      verification: { latest_attempt: sharedAttempt, repair_attempt: sharedAttempt },
    };
    const sharedSaved = {
      state: "started", target_progress: sharedTarget,
      slices: [
        { id: "catalog", service_key: "catalog", state: "checked", worker_handle: "builder-1", conflict_paths: [] },
        { id: "loans", service_key: "loans", state: "needs_changes", worker_handle: "builder-1", conflict_paths: [] },
      ],
      test_writer: { tests: { state: "reported" } },
    };
    const sharedRoles = [
      {
        role: "builder", handle: "builder-1", service_key: "loans", active_change_id: "chg-lib", state: "needs_you",
        attention: "unknown", assignment: "unread", has_terminal: true, terminal_managed: true, availability: "running",
      },
      {
        role: "test_writer", handle: "tester-1", active_change_id: "chg-lib", state: "needs_you",
        attention: "permission", assignment: "nothing_owed", has_terminal: true, terminal_managed: true, availability: "running",
      },
    ];
    const sharedActivity = [{ subject: { type: "build", value: "tgt-shared" }, work: [
      agentActivityFixture("builder-1", "input", [{ title: "Fix loan totals", status: "in_progress" }]),
      agentActivityFixture("tester-1", "permission", [{ title: "Run the loan examples", status: "done" }]),
    ] }];
    const { buildStageWork } = bundleModule("src/features/build/build-model.ts");
    const actions = [];
    const sharedAgreement = { id: "chg-lib", title: "Library loans", address: { kind: "change", id: "chg-lib" } };
    // renderBuildStage renders the Build stage from server state the way the
    // workspace does: the work comes from buildStageWork.
    const renderBuildStage = (target, saved, roles, activity) => React.act(() => {
      root.render(React.createElement(WorkspaceBuildStage, {
        adoption: { state: { evidence: null } }, heading: "Repairing", buildTitle: "Library loans",
        buildAddress: { kind: "change", id: "chg-lib" }, missingAgreementTitle: false,
        agreementRow: () => sharedAgreement, included: [sharedAgreement], waitingAgreements: [],
        work: buildStageWork(target, saved, roles, activity),
        buildDesign: { targetID: target.target.id, snapshot: {
          service_contracts: [{ service_key: "catalog", title: "Catalog" }, { service_key: "loans", title: "Loans" }],
          flows: [], areas: [], services_views: [], proposal_flow_keys: [],
        } },
        testFindings: null, subjectError: null, buildBusy: false, disconnected: false,
        workspace: {
          version: "v1",
          open_build: { change_id: "chg-lib", request_revision: "r1", total_slices: 2, checked_slices: 1, target_progress: target },
          team: { team: "library", channel: "#library", chorus_status: "connected", max_parallel_builders: 1, saved_choices: {},
            dismissed_notices: [], recent_messages: [], roles },
          designing: [], merged: [], waiting: [], unreadable: [], ready_proposals: [], ready_agreements: [],
          waiting_agreements: [], preparing_agreements: [], set_aside_agreements: [], agreement_summaries: [], checkable_merges: [],
        },
        serviceTitles: new Map([["catalog", "Catalog"], ["loans", "Loans"]]),
        agents: {
          state: { open: false, tab: "channel", visibleTerminalHandle: undefined, restartRole: false },
          openChannel: () => {}, focusAgentInChannel: () => {}, openTerminal: () => {}, replyToMessage: () => {},
          consumeActivityFocus: () => {}, restartTerminal: () => {},
          toggleTerminal: (role) => actions.push(["terminal", role.handle]),
          openQuickMessage: (target) => actions.push(["message", target.to, target.serviceKey]),
        },
        onNavigate: () => {}, onRefresh: () => {}, onUpdateBuild: () => {},
      }));
    });
    renderBuildStage(sharedTarget, sharedSaved, sharedRoles, sharedActivity);
    const button = (label) => [...detail().querySelectorAll("button")].find((item) => item.textContent === label);
    assert.ok(host.querySelector('[id="build-tab-service:catalog"]').textContent.includes("Checked"),
      "a slice the shared Builder checked earlier stays checked");
    React.act(() => { host.querySelector('[id="build-tab-verify"]').click(); });
    assert.ok(detail().textContent.includes("Builder · Loans and Tester are waiting for you."),
      "Verify names each waiting worker once, by the service it works on now");
    assert.deepEqual([...detail().querySelectorAll("button")].map((item) => item.textContent).filter((label) => label.startsWith("Open ")),
      ["Open Loans", "Open Acceptance tests"], "one Open per waiting worker, to its live row");
    React.act(() => { button("Open Loans").click(); });
    assert.equal(detail().getAttribute("data-build-row"), "service:loans");
    assert.ok(terminalRow()?.textContent.includes("Waiting for your input."), "the loans row holds the Builder's terminal and reason");
    React.act(() => { button("Open terminal").click(); });
    React.act(() => { button("Message").click(); });
    React.act(() => { host.querySelector('[id="build-tab-service:catalog"]').click(); });
    assert.ok(detail().textContent.includes("Checked by Builder · Catalog."), "the checked row keeps who checked it");
    assert.deepEqual([...detail().querySelectorAll("button")].map((item) => item.textContent), ["Builder · Catalog"],
      "the checked row names who checked it and offers none of that worker's current actions");
    assert.equal(detail().textContent.includes("Waiting"), false, "and no wait that belongs to loans");
    React.act(() => { host.querySelector('[id="build-tab-verify"]').click(); });
    React.act(() => { button("Open Acceptance tests").click(); });
    assert.equal(detail().getAttribute("data-build-row"), "tests");
    assert.ok(detail().querySelector('[aria-label="Tester checklist"]') === null,
      "the submitted tests replace the Tester's checklist");
    assert.ok(terminalRow()?.textContent.includes("Needs permission."),
      "the Tester's terminal and reason stay in its row after it submits");
    React.act(() => { button("Open terminal").click(); });
    React.act(() => { button("Message").click(); });
    assert.deepEqual(actions, [
      ["terminal", "builder-1"], ["message", "builder", "loans"], ["terminal", "tester-1"], ["message", "test_writer", undefined],
    ], "each row's actions reach that row's agent");

    // 6e. Before a Builder or the Tester reads its assignment, Highbay files a
    //     waiting worker's live activity under Project, not under the Build,
    //     while the Build still reports that worker's blocker. Here every
    //     service is checked and the Builder owes the repair notice for loans,
    //     the last service it checked. Verify opens each worker's row, and
    //     that row's terminal and Message reach the blocked worker. Its
    //     activity stays in the Activity panel under Project.
    const unreadTarget = {
      ...sharedTarget,
      target: { ...sharedTarget.target, id: "tgt-unread" },
      worker_blockers: [
        { worker: { role: "builder", handle: "builder-1", service_key: "loans" }, blocker: { kind: "needs_attention", reason: "unknown" } },
        { worker: { role: "test_writer", handle: "tester-1" }, blocker: { kind: "needs_attention", reason: "permission" } },
      ],
    };
    const unreadSaved = {
      state: "started", target_progress: unreadTarget,
      slices: [
        { id: "catalog", service_key: "catalog", state: "checked", worker_handle: "builder-1", conflict_paths: [] },
        { id: "loans", service_key: "loans", state: "checked", worker_handle: "builder-1", conflict_paths: [] },
      ],
      test_writer: { tests: { state: "assigned" } },
    };
    const unreadActivity = [{ subject: { type: "project", value: {} }, work: [
      agentActivityFixture("builder-1", "input"),
      agentActivityFixture("tester-1", "permission"),
    ] }];
    const unreadWork = buildStageWork(unreadTarget, unreadSaved, sharedRoles, unreadActivity);
    assert.equal(unreadWork.displayed.size, 0, "the waiting workers' activity stays in the Activity panel");
    // A Builder that replaced the one that built loans acts from loans, not the earlier one.
    const replaced = buildStageWork(unreadTarget, {
      ...unreadSaved, slices: unreadSaved.slices.map((slice) => ({ ...slice, worker_handle: "builder-0" })),
    }, [{ ...sharedRoles[0], handle: "builder-0", service_key: undefined, has_terminal: false }, ...sharedRoles], unreadActivity);
    assert.equal(replaced.services.find(({ id }) => id === "loans")?.builder?.handle, "builder-1",
      "a waiting row acts through the worker its blocker names");
    actions.length = 0;
    renderBuildStage(unreadTarget, unreadSaved, sharedRoles, unreadActivity);
    React.act(() => { host.querySelector('[id="build-tab-verify"]').click(); });
    assert.ok(detail().textContent.includes("Builder · Loans and Tester are waiting for you."),
      "Verify names both workers that wait before reading their assignments");
    React.act(() => { button("Open Loans").click(); });
    assert.equal(detail().getAttribute("data-build-row"), "service:loans");
    assert.ok(terminalRow()?.textContent.includes("Waiting for your input."),
      "the Builder's terminal and reason are in its row before it reads the repair");
    assert.ok(detail().querySelector('[aria-label="Builder checklist"]') === null, "no checklist from outside the Build");
    React.act(() => { button("Open terminal").click(); });
    React.act(() => { button("Message").click(); });
    React.act(() => { host.querySelector('[id="build-tab-verify"]').click(); });
    React.act(() => { button("Open Acceptance tests").click(); });
    assert.ok(terminalRow()?.textContent.includes("Needs permission."),
      "the Tester's terminal and reason are in its row before it reads its assignment");
    React.act(() => { button("Open terminal").click(); });
    assert.deepEqual(actions, [["terminal", "builder-1"], ["message", "builder", "loans"], ["terminal", "tester-1"]],
      "each action reaches the worker the blocker names");
  } finally {
    if (root !== null) React.act(() => { root.unmount(); });
    dom.window.close();
    Object.assign(globalThis, prev);
  }
});

test("Wave 2 spatial continuity: ProjectTabsHeader, post-merge banner, and 3-tab Validate overview/try/evidence", async (t) => {
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const React = uiRequire("react");
  const jsxRuntime = uiRequire("react/jsx-runtime");
  const { renderToStaticMarkup } = uiRequire("react-dom/server");
  const bundleModule = (entry) => {
    const built = buildSync({
      entryPoints: [path.join(dirname, entry)],
      bundle: true,
      format: "cjs",
      platform: "node",
      write: false,
      external: ["react", "react/jsx-runtime", "react-dom", "@radix-ui/*", "@xterm/*", "@goadesign/model-viewer"],
    });
    const mod = { exports: {} };
    vm.runInNewContext(built.outputFiles[0].text, {
      module: mod,
      exports: mod.exports,
      URL,
      URLSearchParams,
      Intl,
      require(name) {
        if (name === "react") return React;
        if (name === "react/jsx-runtime") return jsxRuntime;
        if (name === "@goadesign/model-viewer") {
          return { ModelViewer: React.forwardRef(() => React.createElement("div", { className: "mdl-viewer" })) };
        }
        return uiRequire(name);
      },
    });
    return mod.exports;
  };

  // 1. Clean Validate URLs round-trip Overview, Try it live, and Evidence & runs (with optional earlier run).
  const { addressFromURL, workspaceURL } = bundleModule("src/domain/journey.ts");
  assert.equal(workspaceURL({ kind: "verdict", id: "chg-1", runID: "run-2" }), "/views?change=chg-1&verdict=run-2");
  assert.equal(workspaceURL({ kind: "verdict", id: "chg-1", runID: "run-2", tab: "try" }), "/views?change=chg-1&verdict=run-2&tab=try");
  assert.equal(
    workspaceURL({ kind: "verdict", id: "chg-1", runID: "run-2", tab: "evidence", evidenceRunID: "run-1" }),
    "/views?change=chg-1&verdict=run-2&tab=evidence&run=run-1",
  );
  assert.deepEqual(
    JSON.parse(JSON.stringify(addressFromURL("?change=chg-1&verdict=run-2&tab=try"))),
    { kind: "verdict", id: "chg-1", runID: "run-2", tab: "try" },
  );
  assert.deepEqual(
    JSON.parse(JSON.stringify(addressFromURL("?change=chg-1&verdict=run-2&tab=evidence&run=run-1"))),
    { kind: "verdict", id: "chg-1", runID: "run-2", tab: "evidence", evidenceRunID: "run-1" },
  );

  // 2. ProjectTabsHeader & post-merge confirmation banner on Project Home.
  const { ProjectHome, ProjectTabsHeader } = bundleModule("src/features/project/project-view.tsx");
  const tabsOffHtml = renderToStaticMarkup(React.createElement(ProjectTabsHeader, {
    projectName: "Shop",
    activeTab: "work",
    hasCurrentDesign: false,
    onNavigate: () => {},
  }));
  assert.equal(tabsOffHtml.includes("Current design"), false, "ProjectTabsHeader hides Current design tab before committed design exists");
  assert.match(tabsOffHtml, /<h1 class="highbay-visually-hidden">Shop<\/h1>/);
  const tabsOnHtml = renderToStaticMarkup(React.createElement(ProjectTabsHeader, {
    projectName: "Shop",
    activeTab: "design",
    hasCurrentDesign: true,
    onNavigate: () => {},
  }));
  assert.ok(tabsOnHtml.includes("project-header-band") && tabsOnHtml.includes("Work") &&
    tabsOnHtml.includes("Current design") && tabsOnHtml.includes('aria-current="page"'),
    "ProjectTabsHeader renders Work and Current design tabs inside a fixed header band with active aria-current");

  const projectHomeProps = {
    mergeNotice: {
      summary: "Add refund limit",
      branch: "main",
      commit: "abcdef1234567890",
      designDocPath: "docs/design/index.md",
      onDismiss: () => {},
    },
    workspace: {
      version: "1",
      designing: [],
      merged: [{ change_id: "chg-1", target_id: "tgt-1", run_id: "run-2", summary: "Add refund limit" }],
      unreadable: [],
      waiting: [],
      ready_proposals: [],
      ready_agreements: [],
      waiting_agreements: [],
      preparing_agreements: [],
      set_aside_agreements: [],
      agreement_summaries: [],
      checkable_merges: [],
      team: { team: "t", channel: "#t", chorus_status: "connected", max_parallel_builders: 1, saved_choices: {}, dismissed_notices: [], recent_messages: [], roles: [] },
    },
    composer: null,
    build: null,
    setAside: null,
    mergeChecks: [],
    onNavigate: () => {},
    onRetry: () => {},
  };
  const homeHtml = renderToStaticMarkup(React.createElement(ProjectHome, projectHomeProps));
  assert.ok(homeHtml.includes("Merged into main") && homeHtml.includes("Add refund limit") && homeHtml.includes("abcdef12"),
    "Project Home shows post-merge confirmation banner with branch, title, and short commit");
  assert.ok(homeHtml.includes("Read merged design doc") && homeHtml.includes("section=review-and-verification"),
    "Project Home merge banner links directly to the merged design doc verification section");

  await t.test("Discover keeps the focused composer before live Designing rows", () => {
    const { BriefComposer } = bundleModule("src/features/brief/brief-composer.tsx");
    const { createRoot } = uiRequire("react-dom/client");
    const { JSDOM } = uiRequire("jsdom");
    const dom = new JSDOM("<!doctype html><div id='root'></div>", { url: "http://localhost/views" });
    const host = dom.window.document.getElementById("root");
    const previous = {
      window: globalThis.window, document: globalThis.document,
      IS_REACT_ACT_ENVIRONMENT: globalThis.IS_REACT_ACT_ENVIRONMENT,
    };
    Object.assign(globalThis, { window: dom.window, document: dom.window.document, IS_REACT_ACT_ENVIRONMENT: true });
    const root = createRoot(host);
    try {
      const words = "Remind readers before a reserved title is released.";
      const renderHome = (designing) => React.act(() => root.render(React.createElement(ProjectHome, {
        ...projectHomeProps,
        mergeNotice: undefined,
        workspace: { ...projectHomeProps.workspace, designing, merged: [] },
        adoptionFirst: false,
        adoptionPanel: React.createElement("section", { "aria-label": "Repository readiness" }, "Ready"),
        composer: React.createElement(BriefComposer, {
          draft: { words, attempted: false, fileNames: [] },
          files: [], saving: false, disabled: false, message: null,
          submitLabel: "Start designing", submittingLabel: "Starting…",
          launchOptions: null, onWords: () => {}, onFiles: () => {}, onSubmit: () => {},
        }),
      })));
      const first = { change_id: "returns", summary: "Make weekend book returns easier.", state: "brief_saved" };
      const second = { change_id: "events", summary: "Reserve seats for library events", state: "proposal" };
      renderHome([]);
      const form = host.querySelector("form[data-brief-form]");
      const field = form.querySelector("textarea");
      const submit = form.querySelector('button[type="submit"]');
      const readiness = host.querySelector('section[aria-label="Repository readiness"]');
      // React loaded before JSDOM and uses its fallback input event setup.
      field.attachEvent = () => {};
      field.detachEvent = () => {};
      field.focus();
      field.setSelectionRange(12, 12);

      for (const designing of [[first], [second, first]]) {
        renderHome(designing);
        const band = host.querySelector('section[aria-label="Designing"]');
        assert.ok(host.querySelector("form[data-brief-form]") === form, "a new row must keep the same form");
        assert.ok(dom.window.document.activeElement === field, "a new row must leave focus in the draft");
        assert.equal(field.selectionStart, 12);
        assert.equal(field.selectionEnd, 12);
        assert.equal(field.value, words);
        assert.ok(form.querySelector('button[type="submit"]') === submit, "a new row must keep the same submit control");
        assert.equal(form.querySelector("label").textContent, "What do you want to build?");
        assert.equal(band.querySelectorAll("li").length, designing.length);
        assert.ok(form.compareDocumentPosition(readiness) & dom.window.Node.DOCUMENT_POSITION_FOLLOWING,
          "Repository readiness follows the composer");
        assert.ok(readiness.compareDocumentPosition(band) & dom.window.Node.DOCUMENT_POSITION_FOLLOWING,
          "Designing follows repository readiness as its rows arrive");
      }
    } finally {
      React.act(() => root.unmount());
      Object.assign(globalThis, previous);
      dom.window.close();
    }
  });

  // 3. Validate 3-tab Overview shows every agreed flow truthfully, keeps Approve and merge in the
  //    right decision rail above the fold even with 15 flows, anchors header/tabs to verdict=,
  //    and deduplicates merged headings/commits.
  const { VerdictView } = bundleModule("src/features/verdict/verdict-view.tsx");
  const { verificationAgreedFlows, verificationEarlierFailures } = bundleModule("src/features/verdict/verification-model.ts");
  const passedResult = {
    run_id: "run-2",
    change_id: "chg-1",
    request_revision: "rev-1",
    target_id: "tgt-1",
    agreements: [{ change_id: "chg-1", request_revision: "rev-1", summary: "Add refund limit" }],
    accepted_at: "2026-12-10T10:05:00Z",
    candidate_commit: "c".repeat(40),
    suite_commit: "d".repeat(40),
    inputs_current: true,
    test_source: { source: "evaluator" },
    state: {
      type: "completed",
      value: {
        suite_id: "suite",
        environment: "sim",
        report: {
          report_digest: "e".repeat(64),
          passed: true,
          counts: { required: 1, passed: 1, failed: 0, not_run: 0, harness_error: 0 },
          scenarios: [{ id: "refund_flow_ok", outcome: "passed" }],
        },
      },
    },
    review: {
      approval: { state: "available" },
      binary_digests: { refunds: "b".repeat(64) },
      story_context: {
        state: "recorded",
        build_number: 1,
        build_started_at: "2026-12-10T10:00:00Z",
        changed_flow_keys: ["approve_refund", "audit_export"],
        checked_services: ["refunds", "audit"],
        stories: [{
          name: "refunds",
          flows: [
            { key: "approve_refund", title: "Approve refund" },
            { key: "audit_export", title: "Export audit log" },
          ],
        }],
        mapping: {
          state: "mapped",
          required_tests: [{ story: "refunds", flow_key: "approve_refund", scenario: "refund_flow_ok", touching_agreements: [] }],
        },
        test_coverage: {
          state: "recorded",
          report: 1,
          answers: [],
          examples: [],
          coverage_statements: [{ scenario: "refund_flow_ok", explanation: "Enforces the $500 refund cap.", question_ids: [], example_ids: [] }],
        },
      },
    },
  };
  const earlierFailed = {
    ...passedResult,
    run_id: "run-1",
    accepted_at: "2026-12-10T10:01:00Z",
    inputs_current: false,
    state: {
      type: "completed",
      value: {
        suite_id: "suite",
        environment: "sim",
        report: {
          report_digest: "f".repeat(64),
          passed: false,
          counts: { required: 1, passed: 0, failed: 1, not_run: 0, harness_error: 0 },
          scenarios: [{ id: "refund_flow_ok", outcome: "failed", error: "Cap exceeded" }],
        },
      },
    },
  };
  const earlierStopped = {
    ...passedResult,
    run_id: "run-0",
    accepted_at: "2026-12-10T10:00:30Z",
    inputs_current: false,
    state: { type: "not_completed", value: { summary: "Cancelled before running." } },
  };
  const liveTrialStub = {
    live: { live_target: { state: "none" } },
    nextModel: undefined,
    builderServices: ["refunds"],
    checking: false,
    verified: true,
    pending: false,
    draft: { serviceKey: "", words: "", modelDraft: null },
    onChangeDraft: () => {},
    onOpenChannel: () => {},
    onAsk: async () => true,
    onStop: () => {},
    onConfigure: () => {},
  };
  // 3a. verificationAgreedFlows never makes false uncovered or waiting claims.
  assert.equal(verificationEarlierFailures(passedResult, { current_target_id: "tgt-1", runs: [passedResult, earlierFailed, earlierStopped] }).length, 1,
    "verificationEarlierFailures counts only completed failed attempts, not stopped runs");
  const evalSuiteResult = {
    ...passedResult,
    review: {
      ...passedResult.review,
      story_context: { ...passedResult.review.story_context, mapping: { state: "not_recorded_for_evaluator" } },
    },
  };
  const evalFlows = verificationAgreedFlows(evalSuiteResult);
  assert.ok(evalFlows.every((flow) => flow.status === "unmapped" && flow.summary === "Flow mapping not recorded" && !flow.summary.includes("Not covered")),
    "evaluator suite without flow mapping never claims Not covered by a scenario");
  const evalOverviewHtml = renderToStaticMarkup(React.createElement(VerdictView, {
    address: { kind: "verdict", id: "chg-1", runID: "run-2" },
    result: evalSuiteResult,
    history: { unreadable_runs: [], unreadable_holds_approval: false, current_target_id: "tgt-1", runs: [evalSuiteResult] },
    onNavigate: () => {},
    pending: false,
  }));
  assert.ok(evalOverviewHtml.includes("Enforces the $500 refund cap.") && !evalOverviewHtml.includes("Not covered by a scenario"),
    "evaluator suite overview keeps the test list visible alongside agreed flows");
  const stoppedFlows = verificationAgreedFlows(earlierStopped);
  assert.ok(stoppedFlows.every((flow) => flow.status === "not_completed" && flow.summary === "Did not finish"),
    "not_completed runs label flows Did not finish instead of Waiting for verification");
  const missingReportResult = {
    ...passedResult,
    state: {
      type: "completed",
      value: {
        ...passedResult.state.value,
        report: { ...passedResult.state.value.report, scenarios: [] },
      },
    },
  };
  const missingReportFlows = verificationAgreedFlows(missingReportResult);
  assert.equal(missingReportFlows[0].status, "not_reported");
  assert.equal(missingReportFlows[0].summary, "Not reported in this run");
  assert.equal(missingReportFlows[1].status, "uncovered");
  assert.equal(missingReportFlows[1].summary, "Not covered by a scenario");

  // 3b. Overview renders repaired attempt wording, covered/uncovered flows, and places Approve and merge
  //     inside StageRail with data-primary-decision="true" even with 15 agreed flows.
  const overviewHtml = renderToStaticMarkup(React.createElement(VerdictView, {
    address: { kind: "verdict", id: "chg-1", runID: "run-2" },
    result: passedResult,
    history: { unreadable_runs: [], unreadable_holds_approval: false, current_target_id: "tgt-1", runs: [passedResult, earlierFailed, earlierStopped] },
    currentResult: { kind: "verdict", id: "chg-1", runID: "run-2" },
    branch: "main",
    branchCommit: "1".repeat(40),
    liveTrial: liveTrialStub,
    onNavigate: () => {},
    onMerge: () => {},
    pending: false,
  }));
  assert.ok(overviewHtml.includes("Overview") && overviewHtml.includes("Try it live") && overviewHtml.includes("Evidence &amp; runs"),
    "Validate renders all three tabs on a passing verification");
  assert.ok(overviewHtml.includes("Approve refund") && overviewHtml.includes("1 scenario passed") && overviewHtml.includes("Enforces the $500 refund cap."),
    "Validate Overview renders covered agreed flow with its test count and explanation");
  assert.ok(overviewHtml.includes("Export audit log") && overviewHtml.includes("Not covered by a scenario"),
    "Validate Overview honestly labels an uncovered agreed flow as Not covered by a scenario");
  assert.ok(overviewHtml.includes("1 earlier failed attempt on this build was repaired.") && overviewHtml.includes("Inspect earlier run"),
    "Validate Overview counts only repaired failed attempts and uses attempt terminology");
  const renderScenarioPreview = (coverageStatements) => {
    const result = { ...passedResult, review: { ...passedResult.review, story_context: {
      ...passedResult.review.story_context, changed_flow_keys: [], checked_services: [],
      test_coverage: { ...passedResult.review.story_context.test_coverage, coverage_statements: coverageStatements },
    } } };
    return renderToStaticMarkup(React.createElement(VerdictView, {
      address: { kind: "verdict", id: "chg-1", runID: "run-2" }, result,
      history: { unreadable_runs: [], unreadable_holds_approval: false, current_target_id: "tgt-1", runs: [result] },
      onNavigate: () => {}, pending: false,
    }));
  };
  assert.doesNotMatch(renderScenarioPreview([]), />Scenarios<\/h2>/,
    "a passing run with no preview rows has no empty Scenarios heading");
  assert.match(renderScenarioPreview(passedResult.review.story_context.test_coverage.coverage_statements),
    />Scenarios<\/h2>[\s\S]*Enforces the \$500 refund cap\./,
    "the Scenarios heading remains alongside its passing preview row");
  const checksOnlyResult = {
    ...passedResult,
    state: {
      type: "completed",
      value: {
        ...passedResult.state.value,
        report: {
          ...passedResult.state.value.report,
          counts: { required: 2, passed: 2, failed: 0, not_run: 0, harness_error: 0 },
          scenarios: [...passedResult.state.value.report.scenarios, { id: "audit_export_ok", outcome: "passed" }],
        },
      },
    },
    review: {
      ...passedResult.review,
      story_context: { ...passedResult.review.story_context, changed_flow_keys: [] },
    },
  };
  const checksOnlyHtml = renderToStaticMarkup(React.createElement(VerdictView, {
    address: { kind: "verdict", id: "chg-1", runID: "run-2" },
    result: checksOnlyResult,
    history: { unreadable_runs: [], unreadable_holds_approval: false, current_target_id: "tgt-1", runs: [checksOnlyResult] },
    onNavigate: () => {},
    pending: false,
  }));
  assert.match(checksOnlyHtml, /<h1>Existing checks and tests passed<\/h1>/);
  assert.match(checksOnlyHtml, />2 scenarios passed<\/p>/, "the checks-only overview keeps its total outside the evidence link");

  const approvedResult = {
    ...passedResult,
    review: {
      ...passedResult.review,
      approval: {
        state: "recorded", approved_by: "owner", artifacts: {}, scenario_count: 1,
        agreements: passedResult.agreements, candidate_commit: passedResult.candidate_commit,
        suite_commit: passedResult.suite_commit, test_source: passedResult.test_source,
        run_id: passedResult.run_id, target_id: passedResult.target_id,
        suite_id: passedResult.state.value.suite_id, environment: passedResult.state.value.environment,
        report_digest: passedResult.state.value.report.report_digest,
      },
    },
  };
  const approvalOverview = {
    address: { kind: "verdict", id: "chg-1", runID: "run-2" },
    result: approvedResult,
    history: { unreadable_runs: [], unreadable_holds_approval: false, current_target_id: "tgt-1", runs: [approvedResult] },
    onNavigate: () => {},
    pending: false,
  };
  const approvalHtml = renderToStaticMarkup(React.createElement(VerdictView, approvalOverview));
  assert.equal(approvalHtml.match(/href="\/views\?change=chg-1&amp;verdict=run-2&amp;tab=evidence"/g)?.length, 1,
    "the saved approval has one route to the current evidence");
  const approvalEvidenceHtml = renderToStaticMarkup(React.createElement(VerdictView, {
    ...approvalOverview,
    address: { ...approvalOverview.address, tab: "evidence" },
  }));
  assert.match(approvalEvidenceHtml, /<h2>Approval on record<\/h2>/);

  const fifteenFlows = Array.from({ length: 15 }, (_, idx) => ({ key: `flow_${idx + 1}`, title: `Flow ${idx + 1}` }));
  const fifteenResult = {
    ...passedResult,
    review: {
      ...passedResult.review,
      story_context: {
        ...passedResult.review.story_context,
        changed_flow_keys: fifteenFlows.map((item) => item.key),
        stories: [{ name: "refunds", flows: fifteenFlows }],
        mapping: {
          state: "mapped",
          required_tests: fifteenFlows.map((item) => ({ story: "refunds", flow_key: item.key, scenario: "refund_flow_ok", touching_agreements: [] })),
        },
      },
    },
  };
  const fifteenHtml = renderToStaticMarkup(React.createElement(VerdictView, {
    address: { kind: "verdict", id: "chg-1", runID: "run-2" },
    result: fifteenResult,
    history: { unreadable_runs: [], unreadable_holds_approval: false, current_target_id: "tgt-1", runs: [fifteenResult] },
    branch: "main",
    branchCommit: "1".repeat(40),
    liveTrial: liveTrialStub,
    onNavigate: () => {},
    onMerge: () => {},
    pending: false,
  }));
  const railIdx = fifteenHtml.indexOf('class="stage-rail"');
  const decideIdx = fifteenHtml.indexOf('data-primary-decision="true"');
  const mergeIdx = fifteenHtml.indexOf("Approve and merge");
  const agreedIdx = fifteenHtml.indexOf("What you agreed to");
  assert.ok(railIdx > 0 && decideIdx > railIdx && mergeIdx > decideIdx && agreedIdx > mergeIdx,
    "With 15 flows, Approve and merge stays at the top of StageRail ahead of What you agreed to");

  // 3c. Inspecting an earlier failed run keeps Validate header and Try it live tab anchored to verdict=.
  const earlierEvidenceHtml = renderToStaticMarkup(React.createElement(VerdictView, {
    address: { kind: "verdict", id: "chg-1", runID: "run-2", tab: "evidence", evidenceRunID: "run-1" },
    result: passedResult,
    evidenceResult: earlierFailed,
    history: { unreadable_runs: [], unreadable_holds_approval: false, current_target_id: "tgt-1", runs: [passedResult, earlierFailed] },
    currentResult: { kind: "verdict", id: "chg-1", runID: "run-2" },
    liveTrial: liveTrialStub,
    onNavigate: () => {},
    pending: false,
  }));
  assert.ok(earlierEvidenceHtml.includes("<h1>1 scenario passed</h1>") && earlierEvidenceHtml.includes("Try it live") &&
    earlierEvidenceHtml.includes("<h2>1 scenario failed</h2>") && earlierEvidenceHtml.includes("Cap exceeded"),
    "Inspecting an earlier failed run changes only the Evidence panel while keeping the passing header and Try it live tab");
  const sameRunEvidenceHtml = renderToStaticMarkup(React.createElement(VerdictView, {
    address: { kind: "verdict", id: "chg-1", runID: "run-2", tab: "evidence" },
    result: passedResult,
    evidenceResult: passedResult,
    history: { unreadable_runs: [], unreadable_holds_approval: false, current_target_id: "tgt-1", runs: [passedResult, earlierFailed] },
    currentResult: { kind: "verdict", id: "chg-1", runID: "run-2" },
    liveTrial: liveTrialStub,
    onNavigate: () => {},
    pending: false,
  }));
  assert.equal(sameRunEvidenceHtml.includes("<h2>1 scenario passed</h2>"), false,
    "Evidence panel omits duplicate heading when showing the same run as the Validate page header");

  // 3d. Merged verdict avoids repeating Merged badge and duplicate short commit, and ChangeHeader omits extra Merged badge.
  const mergedHtml = renderToStaticMarkup(React.createElement(VerdictView, {
    address: { kind: "verdict", id: "chg-1", runID: "run-2" },
    result: passedResult,
    history: { unreadable_runs: [], unreadable_holds_approval: false, current_target_id: "tgt-1", runs: [passedResult] },
    merged: { branch: "main", head_commit: "abcdef1234567890", run_id: "run-2", merged_agreements: passedResult.agreements },
    onNavigate: () => {},
    pending: false,
  }));
  assert.equal((mergedHtml.match(/abcdef12/g) ?? []).length, 1, "Merged verdict displays the short commit hash only once");
  assert.equal(mergedHtml.includes("Merged · abcdef12"), false, "Merged verdict omits redundant Merged badge beside Merged heading");
  const { ChangeHeader } = bundleModule("src/ui/workspace-bar.tsx");
  const mergedHeaderHtml = renderToStaticMarkup(React.createElement(ChangeHeader, {
    stage: "Validate",
    merged: true,
    onNavigate: () => {},
  }));
  assert.equal(mergedHeaderHtml.includes("Merged"), false, "ChangeHeader omits duplicate Merged badge already shown in the global bar");

  // 3e. Try it live keeps user drafts across tab switches and preserves action errors across background refreshes.
  const tryTabHtml = renderToStaticMarkup(React.createElement(VerdictView, {
    address: { kind: "verdict", id: "chg-1", runID: "run-2", tab: "try" },
    result: passedResult,
    history: { unreadable_runs: [], unreadable_holds_approval: false, current_target_id: "tgt-1", runs: [passedResult, earlierFailed] },
    liveTrial: {
      ...liveTrialStub,
      nextModel: { connection: { kind: "none" } },
      draft: { serviceKey: "refunds", words: "Check refund cap", modelDraft: { kind: "direct", provider: "openai", model: "gpt-5" } },
    },
    onNavigate: () => {},
    pending: false,
  }));
  assert.ok(tryTabHtml.includes('id="live-trial-panel"') && tryTabHtml.includes("Ask a Builder to start it") && tryTabHtml.includes('value="gpt-5"'),
    "Validate Try it live tab renders LiveTrialPanel inline and restores preserved draft state");
  assert.match(tryTabHtml, /<h3 class="trial-model-heading">Model for agents in your app<\/h3>/);
  assert.doesNotMatch(tryTabHtml, /<details/);
  const { createCompanionController } = bundleModule("src/workspace-companion-controller.ts");
  let configureCalls = 0;
  const companion = createCompanionController({
    request: async (op) => {
      if (op === "configure_model") {
        configureCalls += 1;
        return { ok: false, kind: "error", status: 422, message: "The model could not be saved." };
      }
      if (op === "get_live_target") return { ok: true, result: { live_target: { state: "none" } } };
      if (op === "get_model_connection") return { ok: true, result: { connection: { kind: "none" } } };
      return { ok: true, result: {} };
    },
    refresh: async () => true,
    render: () => {},
    canAct: () => true,
    readError: () => null,
    announceStatus: () => {},
    openChannel: () => {},
    getMergedDesign: () => null,
    setMergedDesign: () => {},
  });
  companion.setTrialDraft("c".repeat(40), { words: "Try refund flow", modelDraft: { kind: "direct", provider: "anthropic", model: "claude-sonnet-4-5" } });
  const ac = new AbortController();
  const savedOk = await companion.updateLiveTrial("c".repeat(40), "configure_model", { provider: "anthropic", model_name: "claude-sonnet-4-5" });
  assert.equal(savedOk, false);
  assert.equal(configureCalls, 1);
  assert.equal(companion.state.trialActionError, "The model could not be saved.");
  await companion.refreshLiveTrial("c".repeat(40), ac.signal);
  assert.equal(companion.state.trialActionError, "The model could not be saved.",
    "refreshLiveTrial succeeding must not clear a prior action error");
  await companion.refreshLiveTrial(undefined, ac.signal);
  await companion.refreshLiveTrial("c".repeat(40), ac.signal);
  assert.equal(companion.state.trialActionError, "The model could not be saved.",
    "leaving and returning to Try it live on the same commit preserves action error");
  assert.equal(companion.trialDraftFor("c".repeat(40)).words, "Try refund flow",
    "leaving and returning to Try it live preserves Ask a Builder draft");
  assert.deepEqual(companion.trialDraftFor("c".repeat(40)).modelDraft, { kind: "direct", provider: "anthropic", model: "claude-sonnet-4-5" },
    "leaving and returning to Try it live preserves model draft");

  // 3f. Typing newer words or editing the model while a send/configure is in flight must not be erased on success.
  let resolveSend;
  let resolveConfig;
  const inflightCompanion = createCompanionController({
    request: (op) => new Promise((resolve) => {
      if (op === "send_team_message") resolveSend = () => resolve({ ok: true, result: {} });
      else if (op === "configure_model") resolveConfig = () => resolve({ ok: true, result: {} });
      else resolve({ ok: true, result: {} });
    }),
    refresh: async () => true,
    render: () => {},
    canAct: () => true,
    readError: () => null,
    announceStatus: () => {},
    openChannel: () => {},
    getMergedDesign: () => null,
    setMergedDesign: () => {},
  });
  const commit = "c".repeat(40);
  inflightCompanion.setTrialDraft(commit, {
    words: "Try ordering a book.",
    modelDraft: { kind: "direct", provider: "anthropic", model: "claude-sonnet-4-5" },
  });
  const sendPromise = inflightCompanion.updateLiveTrial(commit, "send_team_message", { to: "builder", text: "Try ordering a book." });
  // Edit draft while send is still in flight.
  inflightCompanion.setTrialDraft(commit, { words: "And then try returning it." });
  resolveSend();
  await sendPromise;
  assert.equal(inflightCompanion.trialDraftFor(commit).words, "And then try returning it.",
    "text typed while send_team_message is in flight is preserved on success");

  // Unedited draft clears cleanly on send success.
  const clearSendPromise = inflightCompanion.updateLiveTrial(commit, "send_team_message", { to: "builder", text: "And then try returning it." });
  resolveSend();
  await clearSendPromise;
  assert.equal(inflightCompanion.trialDraftFor(commit).words, "",
    "unedited Ask a Builder draft clears cleanly when send succeeds");

  const configPromise = inflightCompanion.updateLiveTrial(commit, "configure_model", { provider: "anthropic", model_name: "claude-sonnet-4-5" });
  inflightCompanion.setTrialDraft(commit, { modelDraft: { kind: "direct", provider: "openai", model: "gpt-5" } });
  resolveConfig();
  await configPromise;
  assert.deepEqual(inflightCompanion.trialDraftFor(commit).modelDraft, { kind: "direct", provider: "openai", model: "gpt-5" },
    "model edits made while configure_model is in flight are preserved on success");

  const clearConfigPromise = inflightCompanion.updateLiveTrial(commit, "configure_model", { provider: "openai", model_name: "gpt-5" });
  resolveConfig();
  await clearConfigPromise;
  assert.equal(inflightCompanion.trialDraftFor(commit).modelDraft, null,
    "unedited model draft clears cleanly when configure_model succeeds");

  // 4. ProjectChannel renders a person question's service post in place, with
  // no addressed-to-you cue: the post itself is the question thread.
  const { ProjectChannel } = bundleModule("src/features/agents/project-channel.tsx");
  const channelHtml = renderToStaticMarkup(React.createElement(ProjectChannel, {
    replyChoice: null,
    personQuestionMessageKeys: new Set(["#shop:1:1733800000000"]),
    conversation: {
      channel: "#shop",
      messages: [{
        id: "#shop:1",
        seq: 1,
        target: "#shop",
        sender: "highbay-1",
        sender_role: "service",
        text: "Should reservations expire at closing time?",
        mentions: [],
        sent_at_ms: 1733800000000,
      }],
    },
    team: { team: "t", channel: "#shop", chorus_status: "connected", max_parallel_builders: 1, saved_choices: {}, dismissed_notices: [], recent_messages: [], roles: [] },
    words: "",
    files: [],
    recipient: { to: "team" },
    focusSeq: 0,
    readingPosition: { firstVisibleID: null, seenID: null, scrollTop: 0, following: true, hasOffscreenLatest: false, followSeq: 0 },
    onRememberReading: () => {},
    busy: false,
    disabled: false,
    message: null,
    readError: null,
    replyTo: undefined,
    onCancelReply: () => {},
    onReplyMessage: () => {},
    onRecipient: () => {},
    onRefresh: () => {},
    onTerminal: () => {},
    onWords: () => {},
    onFiles: () => {},
    onSend: () => {},
  }));
  assert.ok(channelHtml.includes("Should reservations expire at closing time?") &&
    !channelHtml.includes("channel-addressed-you") && !channelHtml.includes("@You"),
    "ProjectChannel shows the person question post itself with no addressed-to-you cue");

});

test("Pre-v0.4.0 whole-surface hardening: open-question owner, Build/Validate truth, Story grouping, and arch guardrails", () => {
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const React = uiRequire("react");
  const jsxRuntime = uiRequire("react/jsx-runtime");
  const { renderToStaticMarkup } = uiRequire("react-dom/server");
  const bundleModule = (entry) => {
    const built = buildSync({
      entryPoints: [path.join(dirname, entry)],
      bundle: true,
      format: "cjs",
      platform: "node",
      write: false,
      external: ["react", "react/jsx-runtime", "react-dom", "@radix-ui/*", "@xterm/*", "@goadesign/model-viewer"],
    });
    const mod = { exports: {} };
    vm.runInNewContext(built.outputFiles[0].text, {
      module: mod,
      exports: mod.exports,
      URL,
      URLSearchParams,
      Intl,
      require(name) {
        if (name === "react") return React;
        if (name === "react/jsx-runtime") return jsxRuntime;
        if (name === "@goadesign/model-viewer") {
          return { ModelViewer: React.forwardRef(() => React.createElement("div", { className: "mdl-viewer" })) };
        }
        return uiRequire(name);
      },
    });
    return mod.exports;
  };

  // 1. The shared flow card shows only questions requested in workspace.waiting.
  const { FlowStepLane } = bundleModule("src/ui/flow-lane.tsx");
  const flow = { key: "f_done", branches: [], examples: [], steps: [
    { key: "s1", summary: "Inspect the catalog", after: [], assumptions: [] },
  ] };
  const decisionSnap = {
    flows: [flow],
    trace_ticks: [],
    model_json: "{}",
    areas: [],
    service_contracts: [],
    skeptic_findings: [],
    decisions: [
      { key: "d_open", flow_key: "f_done", step_key: "s1", prompt: "Still open?", assessment: openDecisionAssessment },
      { key: "d_draft_ans", flow_key: "f_done", step_key: "s1", prompt: "Draft answer?", assessment: { standing: { kind: "recorded_here" } } },
    ],
    decision_removals: [],
    decision_answers: [
      { decision_key: "d_draft_ans", status: "draft" },
    ],
  };
  const renderFlowQuestions = (openDecisionKeys) => renderToStaticMarkup(React.createElement(FlowStepLane, {
    flow, snapshot: decisionSnap, heading: "Catalog", openDecisionKeys,
    contractAddress: () => ({ kind: "project" }), onNavigate: () => {},
  }));
  const questionHtml = renderFlowQuestions(new Set(["d_open"]));
  assert.match(questionHtml, /Still open\?/);
  assert.doesNotMatch(questionHtml, /Draft answer\?/);
  assert.doesNotMatch(renderFlowQuestions(undefined), /Still open\?|Draft answer\?/,
    "historical and committed flow cards receive no open question requests");

  // 2. ChangeHeader reflects only blockers for its own open build.
  const { ChangeHeader } = bundleModule("src/ui/workspace-bar.tsx");
  const { buildStageStatus, buildBarStatus, buildServices, buildStageWork } = bundleModule("src/features/build/build-model.ts");
  const progress = {
    target: { id: "tgt-1", agreements: [{ change_id: "chg-1" }, { change_id: "chg-2" }] },
    paused: false, setup: { progress: { state: "ready" } }, worker_blockers: [],
  };
  const stepper = (stage, changeID, phase, patch) => renderToStaticMarkup(React.createElement(ChangeHeader, {
    stage, build: buildStageStatus({ change_id: "chg-1", target_progress: { ...progress, phase, ...patch } }, changeID),
    onNavigate: () => {},
  }));
  assert.match(stepper("Validate", "chg-2", "verification_blocked"), /<li data-attention="true">.*?Build<\/li>/);
  assert.doesNotMatch(stepper("Design", "other", "verification_blocked"), /data-attention="true"/);
  assert.match(stepper("Validate", "chg-1", "verification_failed"), /<li>Build<\/li>/,
    "a run being repaired receives neither a warning nor a completion check");
  assert.match(stepper("Validate", "chg-1", "review_ready"), /<li data-done="true">(?:(?!<\/li>).)*Build<\/li>/);
  const auto_verify_failure = { message: "Could not start verification" };
  assert.match(stepper("Validate", "chg-1", "waiting", { auto_verify_failure }), /data-attention="true"/);
  assert.doesNotMatch(stepper("Validate", "chg-1", "waiting", { auto_verify_failure, paused: true }), /data-attention="true"/);

  // 3. AgreedBuildDesign groups a short preview by Story and links to the full saved design.
  const { AgreedBuildDesign } = bundleModule("src/features/build/build-view.tsx");
  const multiStoryFlows = [
    { id: "f1", story: "Catalog discovery", title: "See whether a book is available to reserve", address: { kind: "project" } },
    { id: "f2", story: "Member loans", title: "See whether a book is available to reserve", address: { kind: "project" } },
    { id: "f3", story: "Member notices", title: "See whether a book is available to reserve", address: { kind: "project" } },
    { id: "f4", story: "Member notices", title: "Send hold notice", address: { kind: "project" } },
    { id: "f5", story: "Member notices", title: "Send overdue reminder", address: { kind: "project" } },
    { id: "f6", story: "Member notices", title: "Expire hold", address: { kind: "project" } },
  ];
  const agreedHtml = renderToStaticMarkup(React.createElement(AgreedBuildDesign, {
    flows: multiStoryFlows,
    allFlows: { kind: "change", id: "chg-1", proposal: { revision: "rev-1", saved: true, design: { kind: "overview" } } },
    walk: { kind: "project" },
    document: { kind: "project" },
    onNavigate: () => {},
  }));
  assert.ok(agreedHtml.includes("Catalog discovery") && agreedHtml.includes("Member loans") && agreedHtml.includes("Member notices"),
    "AgreedBuildDesign groups multi-Story flows under their enclosing Story names");
  assert.match(agreedHtml, /href="\/views\?change=chg-1&amp;revision=rev-1&amp;version=saved&amp;view=overview"[^>]*>All 6 flows/);
  assert.doesNotMatch(agreedHtml, /Expire hold|Show all/);

  // 4. Validate pins links to the saved revision and preserves each report outcome.
  const { verificationFlows } = bundleModule("src/features/verdict/verification-model.ts");
  const { VerdictView } = bundleModule("src/features/verdict/verdict-view.tsx");
  const sampleRun = {
    run_id: "run-9",
    target_id: "tgt-9",
    change_id: "chg-9",
    request_revision: "rev-2",
    candidate_commit: "1234567890abcdef",
    suite_commit: "fedcba0987654321",
    accepted_at: "2026-12-10T10:00:00Z",
    inputs_current: true,
    test_source: { source: "written_tests", commit: "fedcba0987654321" },
    agreements: [{ change_id: "chg-9", request_revision: "rev-2", summary: "Show reservation availability." }],
    state: {
      type: "completed",
      value: {
        environment: "service-test",
        report: {
          passed: false,
          report_digest: "sha256:abc",
          counts: { required: 7, passed: 1, failed: 1, not_run: 2, harness_error: 3 },
          scenarios: [
            { id: "catalog_flow_1", outcome: "not_run" },
            { id: "catalog_flow_1_retry", outcome: "harness_error" },
            { id: "catalog_flow_2", outcome: "not_run" },
            { id: "loans_flow_2", outcome: "harness_error", error: "Could not start the service" },
            { id: "notices_flow_2", outcome: "failed", error: "Expected Available" },
            { id: "extra_check", outcome: "passed" },
            { id: "private_check", outcome: "harness_error" },
          ],
        },
      },
    },
    review: {
      approval: { state: "none" },
      binary_digests: {},
      story_context: {
        state: "recorded",
        checked_services: ["catalog", "loans", "notices"],
        changed_flow_keys: ["avail_catalog", "avail_loans", "avail_notices"],
        stories: [
          { name: "Catalog discovery", flows: [{ key: "search", title: "Search the catalog" }, { key: "avail_catalog", title: "See whether a book is available to reserve" }] },
          { name: "Member loans", flows: [{ key: "avail_loans", title: "See whether a book is available to reserve" }] },
          { name: "Member notices", flows: [{ key: "avail_notices", title: "See whether a book is available to reserve" }] },
        ],
        mapping: {
          state: "mapped",
          required_tests: [
            { scenario: "catalog_flow_1", story: "Catalog discovery", flow_key: "search", touching_agreements: [] },
            { scenario: "catalog_flow_1_retry", story: "Catalog discovery", flow_key: "search", touching_agreements: [] },
            { scenario: "catalog_flow_2", story: "Catalog discovery", flow_key: "avail_catalog", touching_agreements: [] },
            { scenario: "loans_flow_2", story: "Member loans", flow_key: "avail_loans", touching_agreements: [] },
            { scenario: "notices_flow_2", story: "Member notices", flow_key: "avail_notices", touching_agreements: [] },
          ],
        },
        test_coverage: { state: "recorded", coverage_statements: [] },
      },
    },
  };
  const flows = verificationFlows(sampleRun);
  assert.ok(flows.filter((g) => g.flowKey !== undefined).every((g) => g.address?.proposal?.saved === true),
    "verificationFlows pins verified flow links with saved: true");

  const failedOverviewHtml = renderToStaticMarkup(React.createElement(VerdictView, {
    address: { kind: "verdict", id: "chg-9", runID: "run-9" },
    result: sampleRun,
    history: { unreadable_runs: [], unreadable_holds_approval: false, current_target_id: "tgt-9", runs: [sampleRun] },
    buildAddress: { kind: "build" },
    repairing: true,
    onNavigate: () => {},
    pending: false,
  }));
  assert.equal(failedOverviewHtml.includes('data-primary-decision="true"'), false,
    "failed VerdictView keeps failing Agreed flows ahead of passive rail boilerplate on narrow screens");
  assert.match(failedOverviewHtml, /<h1>1 scenario failed<\/h1>/);
  assert.match(failedOverviewHtml, /Catalog discovery(?:(?!<\/li>).)*>1 scenario did not run<\/span>/);
  assert.match(failedOverviewHtml, /Member loans(?:(?!<\/li>).)*>1 scenario could not run<\/span>/);
  assert.match(failedOverviewHtml, /Member notices(?:(?!<\/li>).)*>1 scenario failed<\/span>/);
  assert.match(failedOverviewHtml, /Search the catalog.*?Unchanged.*?1 scenario did not run · 1 scenario could not run/);
  assert.match(failedOverviewHtml, /Other scenarios.*?1 scenario passed · 1 scenario could not run/);
  assert.doesNotMatch(failedOverviewHtml, /private_check/, "other scenarios go into the summary without exposing raw IDs here");
  assert.ok(failedOverviewHtml.includes('data-tone="danger"'),
    "failed flows use red danger icons rather than amber human-attention warning icons");

  const evidenceHtml = renderToStaticMarkup(React.createElement(VerdictView, {
    address: { kind: "verdict", id: "chg-9", runID: "run-9", tab: "evidence" },
    result: sampleRun,
    history: { unreadable_runs: [], unreadable_holds_approval: false, current_target_id: "tgt-9", runs: [sampleRun] },
    onNavigate: () => {},
    pending: false,
  }));
  assert.ok(evidenceHtml.includes("Catalog discovery") && evidenceHtml.includes("Member loans"),
    "Evidence & runs renders Story names and structured outcome badges");
  assert.equal(evidenceHtml.includes("Scenario passed"), false,
    "Evidence & runs omits redundant Scenario passed boilerplate");
  assert.match(evidenceHtml, />Did not run<\/span>/,
    "Evidence & runs shows the structured outcome badge");
  assert.doesNotMatch(evidenceHtml, /catalog_flow_1/, "Evidence & runs shows scenarios by title, never raw IDs");
  assert.doesNotMatch(evidenceHtml, /evidence-case-id/, "Evidence & runs renders no technical ID chips");
  assert.ok(evidenceHtml.includes("Copy technical details"), "commit and digest values are copied, never shown at rest");
  assert.doesNotMatch(evidenceHtml, /fedcba0987654321|sha256:abc/, "no commit or digest values are visible at rest");

  // 5. buildServices surfaces active needs_attention on checked slices, buildBarStatus handles setup_blocked,
  //    and workspaceStageAddressesFor keeps Validate clickable on merged changes.
  const { workspaceStageAddressesFor } = bundleModule("src/workspace-route.ts");
  const blockedSliceRows = buildServices(
    {
      target: { id: "tgt-1", agreements: [{ change_id: "chg-1", request_revision: "rev-1" }] },
      paused: false,
      phase: "verification_failed",
      setup: { progress: { state: "ready" } },
      running_attached_workers: [],
      worker_blockers: [{ worker: { role: "builder", handle: "builder-loans", service_key: "loans" }, blocker: { kind: "needs_attention", reason: "unknown" } }],
    },
    {
      state: "started",
      target_progress: { target: { id: "tgt-1", agreements: [] } },
      slices: [{ id: "loans", service_key: "loans", state: "checked", conflict_paths: [] }],
      test_writer: { tests: { state: "accepted" } },
    },
  );
  assert.equal(blockedSliceRows[0].checked, false, "live terminal needs_attention blocker overrides prior checked state");
  assert.equal(blockedSliceRows[0].attention, true, "live terminal needs_attention blocker marks service row as attention");
  assert.deepEqual(
    JSON.parse(JSON.stringify(buildBarStatus(
      { change_id: "chg-1", request_revision: "rev-1" },
      { target: { id: "tgt-1", agreements: [] }, paused: false, phase: "setup_blocked", setup: { progress: { state: "stopped", reason: "git error" } }, running_attached_workers: [], worker_blockers: [] },
      null,
      [],
      new Set(),
    ))),
    { label: "Build needs attention", attention: true, pulse: false },
    "setup_blocked surfaces Build needs attention in the global bar",
  );
  const mergedLinks = workspaceStageAddressesFor(
    { kind: "change", id: "chg-m", discover: true },
    {
      showBuild: false,
      openBuild: undefined,
      waiting: [],
      merged: [{ change_id: "chg-m", summary: "Merged", target_id: "tgt-m", run_id: "run-m" }],
      verdict: null,
      buildAddress: { kind: "build" },
    },
  );
  assert.deepEqual(JSON.parse(JSON.stringify(mergedLinks.Validate)), { kind: "verdict", id: "chg-m", runID: "run-m" },
    "workspaceStageAddressesFor keeps Validate clickable for merged changes");

  // 6. Replacement proposal in ProjectHome Designing opens its exact request_revision (never looping back to BuildView),
  //    while a non-building Designing change keeps the canonical ?change=<id> URL.
  const { ProjectHome } = bundleModule("src/features/project/project-view.tsx");
  const replacementHomeHtml = renderToStaticMarkup(React.createElement(ProjectHome, {
    workspace: {
      target_branch: "main",
      has_current_design: false,
      designing: [
        { change_id: "chg-open-build", summary: "Revised checkout rules", state: "proposal", request_revision: "rev-2" },
        { change_id: "chg-fresh", summary: "New catalog filter", state: "proposal", request_revision: "rev-1" },
      ],
      merged: [],
      unreadable: [],
      waiting: [],
      open_build: {
        change_id: "chg-open-build",
        request_revision: "rev-1",
        summary: "Initial checkout rules",
      },
      ready_proposals: [{ change_id: "chg-open-build", request_revision: "rev-2", summary: "Revised checkout rules" }],
      ready_agreements: [],
      waiting_agreements: [],
      preparing_agreements: [],
      set_aside_agreements: [],
      agreement_summaries: [],
      team: { channel: "#team", roles: [], recent_messages: [] },
    },
    composer: null,
    build: null,
    setAside: null,
    mergeChecks: [],
    onNavigate: () => {},
    onRetry: () => {},
  }));
  assert.ok(replacementHomeHtml.includes("?change=chg-open-build&amp;revision=rev-2"),
    "ProjectChangeRow opens open-build replacement proposals at ?change=<id>&revision=<rev> instead of looping to BuildView");
  assert.ok(replacementHomeHtml.includes('href="/views?change=chg-fresh"'),
    "ProjectChangeRow keeps canonical ?change=<id> for Designing changes not in open_build");

  // 7. Finished workers' terminal requests remain with Activity and Needs you.
  const { WorkspaceBuildStage } = bundleModule("src/workspace-build-stage.tsx");
  const finishedCatalogBuilder = {
    role: "builder", handle: "builder-catalog", service_key: "catalog",
    state: "needs_you", attention: "permission", assignment: "no_work",
    has_terminal: true, terminal_managed: true, availability: "running",
  };
  const liveTrialPermissionWaiting = [
    { request: { type: "agent", value: { role: "builder", handle: "builder-catalog", service_key: "catalog", kind: "permission", summary: "Permission requested" } } },
  ];
  const openBuildReady = {
    change_id: "chg-1",
    request_revision: 1,
    summary: "Catalog availability",
    total_slices: 1,
    checked_slices: 1,
    target_progress: {
      target: { id: "tgt-1", agreements: [{ change_id: "chg-1", request_revision: 1 }] },
      paused: false,
      phase: "review_ready",
      setup: { progress: { state: "ready" } },
      running_attached_workers: [],
      worker_blockers: [],
      verification: {
        latest_attempt: { number: 1, state: "passed", accepted_at: "2026-12-10T05:00:00Z", failure_reasons: [] },
      },
    },
  };
  const buildStageProps = {
    workspace: {
      target_branch: "main",
      has_current_design: true,
      designing: [],
      merged: [],
      unreadable: [],
      waiting: liveTrialPermissionWaiting,
      ready_proposals: [],
      ready_agreements: [],
      waiting_agreements: [],
      preparing_agreements: [],
      set_aside_agreements: [],
      agreement_summaries: [],
      open_build: openBuildReady,
      team: { channel: "#team", roles: [finishedCatalogBuilder], recent_messages: [] },
    },
    heading: "Verification passed",
    buildTitle: "Catalog availability",
    buildAddress: { kind: "change", id: "chg-1" },
    missingAgreementTitle: false,
    agreementRow: (a) => ({ id: a.change_id, title: a.summary ?? a.change_id, address: { kind: "change", id: a.change_id } }),
    included: [{ id: "chg-1", title: "Catalog availability", address: { kind: "change", id: "chg-1" } }],
    waitingAgreements: [],
    buildDetails: {
      state: "started",
      target_progress: openBuildReady.target_progress,
      slices: [{ service_key: "catalog", state: "checked", worker_handle: "builder-catalog", conflict_paths: [] }],
      test_writer: { tests: { state: "accepted" } },
    },
    subjectError: null,
    buildBusy: false,
    disconnected: false,
    agents: { state: { open: false, tab: "channel" }, openTerminal: () => {}, focusAgentInChannel: () => {} },
    serviceTitles: new Map([["catalog", "Catalog"]]),
    singleServiceKey: undefined,
    onNavigate: () => {},
    onRefresh: () => {},
    onUpdateBuild: () => {},
  };
  const renderBuildStage = ({ buildDetails, workspace, ...props }) =>
    renderToStaticMarkup(React.createElement(WorkspaceBuildStage, {
      ...props,
      adoption: { state: { evidence: null } },
      workspace,
      work: buildStageWork(workspace.open_build?.target_progress, buildDetails, workspace.team.roles, workspace.activity ?? []),
    }));
  const buildStagePermissionHtml = renderBuildStage(buildStageProps);
  assert.equal(buildStagePermissionHtml.includes("Open terminal"), false,
    "WorkspaceBuildStage leaves a finished worker's terminal request with Activity and Needs you");

  // A details read can run after the next target was accepted, while the
  // workspace overview still identifies the previous target.
  const earlierProgress = {
    ...openBuildReady.target_progress,
    phase: "implementing",
    verification: undefined,
  };
  const earlierWorkspace = {
    ...buildStageProps.workspace,
    open_build: { ...openBuildReady, target_progress: earlierProgress, checked_slices: 0 },
  };
  const laterDetails = {
    ...buildStageProps.buildDetails,
    target_progress: { ...earlierProgress, target: { ...earlierProgress.target, id: "tgt-2" } },
  };
  const waitingForTargetHtml = renderBuildStage({
    ...buildStageProps,
    workspace: earlierWorkspace,
    heading: "Build in progress",
    buildDetails: laterDetails,
  });
  assert.match(waitingForTargetHtml, /Loading build progress…/,
    "a newer GetBuild response cannot make the earlier workspace appear loaded");
  assert.doesNotMatch(waitingForTargetHtml, /data-build-stage="service"/,
    "service rows wait for a matching target");
  const matchingTargetHtml = renderBuildStage({
    ...buildStageProps,
    workspace: earlierWorkspace,
    heading: "Build in progress",
    buildDetails: { ...laterDetails, target_progress: earlierProgress },
  });
  assert.match(matchingTargetHtml, /data-build-stage="service"/,
    "matching details show the displayed target's service rows");
  assert.doesNotMatch(matchingTargetHtml, /Loading build progress…/);

  const stoppedWorkerBuild = {
    ...openBuildReady,
    target_progress: {
      ...openBuildReady.target_progress,
      phase: "verification_failed",
      worker_blockers: [{
        worker: { role: "builder", handle: "builder-catalog", service_key: "catalog" },
        blocker: { kind: "ended_managed" },
      }],
      verification: {
        latest_attempt: {
          ...openBuildReady.target_progress.verification.latest_attempt,
          state: "failed",
          failure_reasons: [{ reason: "The catalog check failed." }],
        },
      },
    },
  };
  const stoppedWorkerHtml = renderBuildStage({
    ...buildStageProps,
    workspace: {
      ...buildStageProps.workspace,
      open_build: stoppedWorkerBuild,
      waiting: [],
      team: {
        ...buildStageProps.workspace.team,
        roles: [{ ...finishedCatalogBuilder, state: "ended", attention: "none", assignment: "nothing_owed",
          has_terminal: false, availability: "stopped" }],
      },
    },
    heading: "Verification failed",
  });
  assert.match(stoppedWorkerHtml, /The catalog check failed\.[\s\S]*Start the agents/,
    "a stopped Builder exposes target-wide recovery below the failed attempt");

  // 8. arch_check.mjs rejects hiding global .workspace-run in @media and rejects raw .state === "needs_you", raw role.attention, and runtime `as` casts.
  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), "highbay-arch-guard-"));
  try {
    fs.writeFileSync(path.join(tmpDir, "AGENTS.md"), "");
    fs.mkdirSync(path.join(tmpDir, "src", "styles"), { recursive: true });
    fs.writeFileSync(path.join(tmpDir, "src", "styles", "tokens.css"), ":root { --bg: #fff; }\n");
    fs.writeFileSync(path.join(tmpDir, "src", "styles", "index.css"), '@layer tokens, frame;\n@import "./tokens.css" layer(tokens);\n@import "./frame.css" layer(frame);\n');
    fs.writeFileSync(path.join(tmpDir, "src", "styles", "frame.css"), ".workspace-run { display: flex; }\n@media (max-width: 480px) { .workspace-run { display: none; } }\n");
    fs.writeFileSync(path.join(tmpDir, "src", "bad.tsx"), 'export const x = (v: unknown, role: { state: string; attention: string }) => role.state === "needs_you" || role.attention === "permission" ? (v as string) : <div className="workspace-run" />;\n');
    assert.throws(
      () => checkWorkspaceArchitecture(tmpDir, ""),
      (err) => err instanceof Error &&
        err.message.includes("never hide global status/recovery bar controls") &&
        err.message.includes("serverRoleAttentionByHandle") &&
        err.message.includes("raw role.attention") &&
        err.message.includes("`as` type assertion"),
      "arch_check.mjs enforces narrow-viewport global bar visibility, single serverRoleAttentionByHandle owner, and zero runtime `as` assertions",
    );
  } finally {
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }
});

test("Slice 1A: Option 1 NeedsYouTray, 7 s ArrivalToast pause/tuck, silent Dismiss, Reply reply_to, Cmd+J channel close, and InspectView failed-eval", async () => {
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const React = uiRequire("react");
  const jsxRuntime = uiRequire("react/jsx-runtime");
  const ReactDOM = uiRequire("react-dom");
  const { createRoot } = uiRequire("react-dom/client");
  const { renderToStaticMarkup } = uiRequire("react-dom/server");
  const { JSDOM } = uiRequire("jsdom");

  const dom = new JSDOM("<!doctype html><html><body><div id='root'></div></body></html>", { url: "http://localhost/" });
  const rafQueue = [];
  const mockRAF = (cb) => { rafQueue.push(cb); return rafQueue.length; };
  const flushRAF = () => {
    let guard = 0;
    while (rafQueue.length > 0 && guard++ < 20) {
      const next = rafQueue.shift();
      next(0);
    }
  };
  dom.window.requestAnimationFrame = mockRAF;
  dom.window.cancelAnimationFrame = () => {};
  dom.window.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  class MockRO { observe() {} unobserve() {} disconnect() {} }
  class MockDOMRect {
    constructor(x = 0, y = 0, w = 0, h = 0) {
      this.x = x; this.y = y; this.width = w; this.height = h;
      this.top = y; this.left = x; this.right = x + w; this.bottom = y + h;
    }
    static fromRect(r = {}) { return new MockDOMRect(r.x, r.y, r.width, r.height); }
  }
  dom.window.ResizeObserver = MockRO;
  dom.window.DOMRect = MockDOMRect;

  const prevGlobals = {
    window: globalThis.window,
    document: globalThis.document,
    HTMLElement: globalThis.HTMLElement,
    HTMLFormElement: globalThis.HTMLFormElement,
    HTMLTextAreaElement: globalThis.HTMLTextAreaElement,
    SVGElement: globalThis.SVGElement,
    Element: globalThis.Element,
    Node: globalThis.Node,
    getComputedStyle: globalThis.getComputedStyle,
    requestAnimationFrame: globalThis.requestAnimationFrame,
    cancelAnimationFrame: globalThis.cancelAnimationFrame,
    ResizeObserver: globalThis.ResizeObserver,
    DOMRect: globalThis.DOMRect,
  };
  const domGlobals = {
    window: dom.window,
    document: dom.window.document,
    HTMLElement: dom.window.HTMLElement,
    HTMLFormElement: dom.window.HTMLFormElement,
    HTMLTextAreaElement: dom.window.HTMLTextAreaElement,
    SVGElement: dom.window.SVGElement,
    Element: dom.window.Element,
    Node: dom.window.Node,
    getComputedStyle: dom.window.getComputedStyle,
    requestAnimationFrame: mockRAF,
    cancelAnimationFrame: () => {},
    ResizeObserver: MockRO,
    DOMRect: MockDOMRect,
    Event: dom.window.Event,
    CustomEvent: dom.window.CustomEvent,
    NodeFilter: dom.window.NodeFilter,
    DocumentFragment: dom.window.DocumentFragment,
  };
  Object.assign(globalThis, domGlobals);

  const bundleInDom = (entry) => {
    const built = buildSync({
      entryPoints: [path.join(dirname, entry)],
      bundle: true,
      format: "cjs",
      platform: "node",
      write: false,
      external: ["react", "react/jsx-runtime", "react-dom", "@xterm/*", "@goadesign/model-viewer"],
    });
    const mod = { exports: {} };
    const ctx = {
      module: mod,
      exports: mod.exports,
      URL,
      URLSearchParams,
      Intl,
      Date,
      TextEncoder,
      TextDecoder,
      setTimeout,
      clearTimeout,
      navigator: { platform: "MacIntel" },
      ...domGlobals,
      require(name) {
        if (name === "react") return React;
        if (name === "react/jsx-runtime") return jsxRuntime;
        if (name.startsWith("@xterm/") || name.includes("model-viewer")) return {};
        return uiRequire(name);
      },
    };
    ctx.globalThis = ctx;
    vm.runInNewContext(built.outputFiles[0].text, ctx);
    return mod.exports;
  };

  let root = null;
  try {
    const journeyMod = bundleInDom("src/domain/journey.ts");
    const ctrlMod = bundleInDom("src/workspace-agents-controller.ts");
    const attentionMod = bundleInDom("src/ui/attention.tsx");
    const channelMod = bundleInDom("src/features/agents/project-channel.tsx");
    const overlaysMod = bundleInDom("src/workspace-overlays.tsx");
    const inspectMod = bundleInDom("src/features/inspect/inspect-view.tsx");

    // 1. Unknown ?view=needs-you falls back to Project Home with no legacy redirect helper.
    assert.deepEqual({ ...journeyMod.addressFromURL("?view=needs-you") }, { kind: "project" });
    assert.equal("urlRequestsNeedsYou" in journeyMod, false);

    // 2. Controller arrival toast lifecycle, silent Dismiss (including 409 refresh & concurrent Set tracking),
    //    latest message from a batch in channel order, older rolled-out departed Builder Reply/refresh, and Cmd+J opener restore.
    const calls = [];
    let refreshCount = 0;
    let dismissStatus = 204;
    const pendingDismissResolvers = [];
    let holdDismiss = false;
    const ctrl = ctrlMod.createAgentsController({
      request: async (op, payload) => {
        calls.push({ op, payload });
        if (op === "dismiss_person_question") {
          if (holdDismiss) {
            await new Promise((resolve) => pendingDismissResolvers.push(resolve));
          }
          return dismissStatus === 204
            ? { ok: true, result: undefined }
            : { ok: false, status: dismissStatus, kind: "api", message: "Message state changed" };
        }
        if (op === "get_team_conversation") {
          return {
            ok: true,
            result: {
              team: "shop",
              channel: "#shop",
              chorus_status: "connected",
              messages: [
                {
                  id: "#shop:1", seq: 1, target: "#shop", sender: "highbay-1", sender_role: "service",
                  text: "Older builder question?", mentions: [],
                  sent_at_ms: 1700000001000,
                },
                {
                  id: "#shop:7", seq: 7, target: "#shop", sender: "highbay-1", sender_role: "service",
                  text: "Newest question?", mentions: [],
                  sent_at_ms: 1700000007000,
                },
              ],
            },
          };
        }
        return { ok: true, result: {} };
      },
      refresh: async () => { refreshCount++; return true; },
      render: () => {},
      canAct: () => true,
      isSessionActive: () => true,
    });
    const guideRole = {
      role: "guide", handle: "guide-1", state: "waiting", attention: "none",
      assignment: "nothing_owed", has_terminal: true, terminal_managed: true, availability: "running",
    };
    const msg1Ref = { channel: "#shop", seq: 1, sent_at_ms: 1700000001000 };
    const msg2Ref = { channel: "#shop", seq: 2, sent_at_ms: 1700000002000 };
    const msg3Ref = { channel: "#shop", seq: 3, sent_at_ms: 1700000003000 };
    const personQuestion = (questionID, question, message, extra = {}) => ({
      request: {
        type: "person_question",
        value: {
          question_id: questionID, role: "guide", handle: "guide-1", ...extra,
          subject: { subject: { type: "project", value: {} } },
          question, asked_at: "2026-01-01T00:00:00Z", message,
        },
      },
    });
    const w1 = personQuestion("q-1", "First question?", msg1Ref);
    const w2 = personQuestion("q-2", "Second question?", msg2Ref);
    const w3 = personQuestion("q-3", "Third newest question?", msg3Ref);

    const sameTimeAsThird = { request: { ...w2.request, value: {
      ...w2.request.value, message: { ...msg2Ref, sent_at_ms: msg3Ref.sent_at_ms },
    } } };
    for (const waiting of [[w1, w2, w3], [w1, w3, w2], [w1, w3, sameTimeAsThird]]) {
      // Seed existing messages silently, then read two unseen messages together.
      ctrl.resetSession();
      ctrl.reconcileRoles([guideRole], [w1]);
      assert.equal(ctrl.state.arrivalToastKey, null, "initial page load must not show a notice for pre-existing messages");
      ctrl.reconcileRoles([guideRole], waiting);
      assert.equal(ctrl.state.arrivalToastKey, "#shop:3:1700000003000", "batched arrivals pick the latest send time and break ties by key");
    }

    // Opening Tray immediately hides ArrivalToast and triggers a refresh.
    const refreshesBeforeOpen = refreshCount;
    ctrl.setNeedsYouOpen(true);
    assert.equal(ctrl.state.arrivalToastKey, null, "opening NeedsYouTray hides active arrival toast");
    assert.equal(refreshCount, refreshesBeforeOpen + 1, "opening NeedsYouTray refreshes unloaded conversation/state");
    ctrl.setNeedsYouOpen(false);

    // Older rolled-out channel message from a departed Builder:
    // 1) refreshConversationIfNeeded fetches full transcript even when the newer waiting message IS in recent_messages.
    // 2) Reply selects { to: "team" } + reply_to: 1 (never { to: "builder" } which triggers 422 on departed workers).
    const departedBuilderRef = { channel: "#shop", seq: 1, sent_at_ms: 1700000001000 };
    const recentGuideRef = { channel: "#shop", seq: 7, sent_at_ms: 1700000007000 };
    const departedBuilderReq = personQuestion("q-old", "Older builder question?", departedBuilderRef, {
      role: "builder", handle: "builder-old", service_key: "billing",
    });
    const recentGuideReq = personQuestion("q-7", "Newest question?", recentGuideRef);
    const recentGuideMsg = {
      id: "#shop:7", seq: 7, target: "#shop", sender: "highbay-1", sender_role: "service",
      text: "Newest question?", mentions: [],
      sent_at_ms: 1700000007000,
    };
    const teamWithRolledOutBuilder = {
      team: "shop", channel: "#shop", chorus_status: "connected", max_parallel_builders: 1,
      conversation_version: "v-rolled",
      saved_choices: {}, dismissed_notices: [], roles: [guideRole], recent_messages: [recentGuideMsg],
    };
    // A question remains answerable from Activity after its asking Builder and
    // its post have left the current roster and channel window.
    ctrl.setChannelWords("Keep this channel draft.");
    ctrl.replyToPersonQuestion(teamWithRolledOutBuilder, departedBuilderReq.request.value);
    assert.equal(ctrl.state.tab, "activity");
    assert.equal(ctrl.state.selectedAgentActivity.role.handle, "builder-old");
    assert.equal(ctrl.state.agentMessageDrafts.get(ctrl.state.agentComposerKey).parent.seq, 1);
    ctrl.setAgentMessageWords(ctrl.state.agentComposerKey, "Answer for the departed Builder.");
    assert.equal(ctrl.state.channelDraft.words, "Keep this channel draft.");
    assert.equal(ctrl.state.channelDraft.replyTo, undefined);
    ctrl.close();
    flushRAF();
    const convBefore = calls.filter((c) => c.op === "get_team_conversation").length;
    await ctrl.refreshConversationIfNeeded(
      teamWithRolledOutBuilder,
      [recentGuideReq, departedBuilderReq],
      new AbortController().signal,
    );
    assert.equal(
      calls.filter((c) => c.op === "get_team_conversation").length,
      convBefore + 1,
      "refreshConversationIfNeeded fetches full conversation when ANY waiting message rolled out of recent_messages",
    );

    // Opening another question uses a separate draft and keeps the exact earlier post.
    const team = {
      team: "shop", channel: "#shop", chorus_status: "connected", max_parallel_builders: 1,
      saved_choices: {}, dismissed_notices: [], roles: [guideRole], recent_messages: [],
    };
    ctrl.replyToPersonQuestion(team, w2.request.value);
    assert.equal(ctrl.state.open, true);
    assert.equal(ctrl.state.tab, "activity");
    assert.equal(ctrl.state.selectedAgentActivity.role.handle, "guide-1");
    assert.equal(ctrl.state.agentMessageDrafts.get(ctrl.state.agentComposerKey).parent.seq, 2);
    assert.equal(ctrl.state.agentMessageDrafts.get(ctrl.state.agentComposerKey).words, "");
    ctrl.replyToPersonQuestion(team, departedBuilderReq.request.value);
    assert.equal(ctrl.state.agentMessageDrafts.get(ctrl.state.agentComposerKey).words, "Answer for the departed Builder.");
    assert.equal(ctrl.state.channelDraft.words, "Keep this channel draft.");

    // Concurrent dismissQuestion tracks all in-flight question IDs simultaneously in dismissingQuestionIDs.
    holdDismiss = true;
    dismissStatus = 204;
    const pA = ctrl.dismissQuestion("q-1");
    const pB = ctrl.dismissQuestion("q-2");
    assert.equal(ctrl.state.dismissingQuestionIDs.has("q-1"), true);
    assert.equal(ctrl.state.dismissingQuestionIDs.has("q-2"), true);
    pendingDismissResolvers.shift()?.();
    await pA;
    assert.equal(ctrl.state.dismissingQuestionIDs.has("q-1"), false);
    assert.equal(ctrl.state.dismissingQuestionIDs.has("q-2"), true,
      "resolving first dismiss keeps second concurrent dismiss tracked until it finishes");
    pendingDismissResolvers.shift()?.();
    await pB;
    assert.equal(ctrl.state.dismissingQuestionIDs.size, 0);
    holdDismiss = false;

    // Silent 409 conflict on dismiss refreshes cleanly without posting to Chorus.
    dismissStatus = 409;
    const ok409 = await ctrl.dismissQuestion("q-2");
    assert.equal(ok409, true);
    assert.equal(calls.some((c) => c.op === "send_team_message"), false);
    assert.ok(refreshCount >= 1);

    // Reduced-motion CSS invariants: reset.css collapses all animation/transition durations to 0ms,
    // and attention.css uses var(--dur-medium) (no hardcoded ms) on the count-bump animation.
    const resetCss = fs.readFileSync(path.join(dirname, "src/styles/reset.css"), "utf8");
    const attentionCss = fs.readFileSync(path.join(dirname, "src/styles/attention.css"), "utf8");
    assert.match(resetCss, /prefers-reduced-motion:\s*reduce[\s\S]*animation-duration:\s*0ms\s*!important/,
      "reset.css collapses animation-duration to 0ms under prefers-reduced-motion");
    assert.match(resetCss, /prefers-reduced-motion:\s*reduce[\s\S]*transition-duration:\s*0ms\s*!important/,
      "reset.css collapses transition-duration to 0ms under prefers-reduced-motion");
    assert.equal(/highbay-count-bump\s+\d+ms/.test(attentionCss), false,
      "attention.css must use var(--dur-medium) rather than a hardcoded ms duration on highbay-count-bump");

    // Cmd+J opener capture/restore and selectTab("channel") closing QuickMessagePopover without stealing focus.
    const openerBtn = dom.window.document.createElement("button");
    openerBtn.textContent = "Stage action";
    dom.window.document.body.appendChild(openerBtn);
    openerBtn.focus();
    ctrl.close();
    flushRAF();
    openerBtn.focus();
    ctrl.openQuickMessage();
    assert.equal(ctrl.state.quickMessageOpen, true);
    ctrl.closeQuickMessage();
    assert.equal(ctrl.state.quickMessageOpen, false);
    dom.window.document.body.focus();
    flushRAF();
    assert.ok(dom.window.document.activeElement === openerBtn, "closing Cmd+J restores focus to opener");

    // Switching dock tab to "channel" closes QuickMessagePopover and cancels opener restore.
    const otherBtn = dom.window.document.createElement("button");
    otherBtn.textContent = "Other control";
    dom.window.document.body.appendChild(otherBtn);
    ctrl.openTerminal(guideRole);
    assert.equal(ctrl.state.visibleTerminalHandle, guideRole.handle, "Activity exposes the open terminal");
    openerBtn.focus();
    ctrl.openQuickMessage();
    assert.equal(ctrl.state.quickMessageOpen, true);
    otherBtn.focus();
    ctrl.selectTab("channel");
    assert.equal(ctrl.state.quickMessageOpen, false, "selectTab('channel') closes QuickMessagePopover");
    assert.equal(ctrl.state.visibleTerminalHandle, undefined, "Project channel hides the terminal");
    flushRAF();
    assert.ok(dom.window.document.activeElement === otherBtn,
      "switching to Project channel must not restore focus back to Cmd+J opener");

    // 3. Mounted ArrivalToast: 7s auto-tuck timer pauses on pointerenter / focus and resumes on leave / blur.
    const host = dom.window.document.getElementById("root");
    root = createRoot(host);
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
    let hiddenCount = 0;
    const longBody = [
      "First paragraph explains the **checkout hold window** across regional warehouses so inventory stays accurate during peak flash sales and concurrent cart checkouts.",
      "Second paragraph compares keeping reservations for fifteen minutes versus thirty minutes and asks which timeout matches your warehouse SLA and support escalation workflow.",
      "Third paragraph notes that either choice is cleanly reversible before the build starts and asks whether expired holds should notify the shopper by email or stay silent in the order history.",
    ].join("\n\n");
    assert.ok(longBody.length > 450);
    const longReq = {
      question_id: "q-1",
      role: "guide",
      handle: "guide-1",
      subject: { subject: { type: "project", value: {} } },
      question: longBody,
      asked_at: "2026-01-01T00:00:00Z",
      message: msg1Ref,
    };
    const renderToast = (overrides = {}) => {
      ReactDOM.flushSync(() => {
        root.render(React.createElement(attentionMod.ArrivalToast, {
          request: longReq,
          extraCount: 1,
          autoHideMs: 45,
          onReply: () => {},
          onDismiss: () => {},
          onHide: () => { hiddenCount++; },
          onOpenTray: () => {},
          ...overrides,
        }));
      });
    };
    renderToast();
    const toastEl = dom.window.document.getElementById("highbay-arrival-toast");
    assert.ok(toastEl !== null, "ArrivalToast mounts");
    assert.equal(toastEl.querySelector(".arrival-toast-body strong")?.textContent, "checkout hold window",
      "ArrivalToast formats inline Markdown bold without raw asterisks");
    assert.equal(toastEl.textContent.includes("**"), false, "ArrivalToast never leaks raw Markdown asterisks");
    // Hover pauses timer beyond autoHideMs, and a new requestKey arriving while hovered keeps it paused.
    ReactDOM.flushSync(() => {
      toastEl.dispatchEvent(new dom.window.Event("pointerover", { bubbles: true }));
    });
    renderToast({ request: { ...longReq, message: msg2Ref } });
    await new Promise((r) => setTimeout(r, 80));
    assert.equal(hiddenCount, 0, "ArrivalToast stays paused across requestKey swap while pointer remains hovered");

    // Keyboard focus stays paused even if the pointer moves off the toast.
    const replyBtnInToast = toastEl.querySelector("button[data-variant='primary']");
    assert.ok(replyBtnInToast !== null);
    ReactDOM.flushSync(() => {
      replyBtnInToast.dispatchEvent(new dom.window.Event("focusin", { bubbles: true }));
      toastEl.dispatchEvent(new dom.window.Event("pointerout", { bubbles: true }));
    });
    await new Promise((r) => setTimeout(r, 80));
    assert.equal(hiddenCount, 0, "pointer leave must not cancel keyboard-focus pause on ArrivalToast");

    // In-flight dismissing or dismissError pauses the 7 s timer even after focus leaves.
    renderToast({ request: { ...longReq, message: msg2Ref }, dismissing: true });
    ReactDOM.flushSync(() => {
      replyBtnInToast.dispatchEvent(new dom.window.Event("focusout", { bubbles: true }));
    });
    await new Promise((r) => setTimeout(r, 80));
    assert.equal(hiddenCount, 0, "in-flight dismissing pauses ArrivalToast auto-tuck");
    renderToast({ request: { ...longReq, message: msg2Ref }, dismissing: false, dismissError: "Team unavailable" });
    await new Promise((r) => setTimeout(r, 80));
    assert.equal(hiddenCount, 0, "dismissError keeps ArrivalToast visible until user reacts");

    // Clearing dismissError resumes timer and fires onHide cleanly.
    renderToast({ request: { ...longReq, message: msg2Ref }, dismissing: false, dismissError: null });
    await new Promise((r) => setTimeout(r, 90));
    assert.equal(hiddenCount, 1, "ArrivalToast auto-tucks cleanly once hover, focus, dismissing, and errors clear");

    // 3b. Narrow-viewport (<= 680px) editable-focus suppression:
    //     a) Focusing a textarea outside ArrivalToast on phone hides an open toast immediately.
    //     b) reconcileRoles suppresses new arrivalToastKey while a phone textarea has focus.
    const prevMatchMedia = dom.window.matchMedia;
    dom.window.matchMedia = (q) => ({
      matches: q.includes("680px"),
      media: q,
      addEventListener() {},
      removeEventListener() {},
    });
    const phoneDraft = dom.window.document.createElement("textarea");
    dom.window.document.body.appendChild(phoneDraft);
    renderToast({ request: { ...longReq, message: msg3Ref }, autoHideMs: 7000 });
    const hiddenBeforeFocus = hiddenCount;
    ReactDOM.flushSync(() => {
      phoneDraft.focus();
    });
    assert.equal(hiddenCount, hiddenBeforeFocus + 1,
      "focusing an editable input outside ArrivalToast on phone (<= 680px) hides the open toast immediately");

    const msg4Ref = { channel: "#shop", seq: 4, sent_at_ms: 1700000004000 };
    const w4 = personQuestion("q-4", "Holiday notice?", msg4Ref);
    ctrl.close();
    flushRAF();
    phoneDraft.focus();
    ctrl.reconcileRoles([guideRole], [w1, w2, w3, w4]);
    assert.equal(ctrl.state.arrivalToastKey, null,
      "reconcileRoles suppresses ArrivalToast while a phone editable field has focus");
    dom.window.matchMedia = prevMatchMedia;
    phoneDraft.remove();

    // 4. Mounted NeedsYouTray: offers labeled "Read message" (never "Show full message") opening Project channel,
    //    and shows calm "All caught up" alone when connected (or reconnect copy when disconnected).
    const openedChannelIDs = [];
    const trayOpenChanges = [];
    await React.act(async () => {
      root.render(React.createElement(attentionMod.NeedsYouTray, {
        open: true,
        onOpenChange: (next) => trayOpenChanges.push(next),
        waiting: [
          { request: { type: "person_question", value: { ...longReq,
            subject: { subject: { type: "change_id", value: "orders" } },
          } } },
          { request: { ...w2.request, value: { ...w2.request.value, question: longReq.question,
            subject: { subject: { type: "change_id", value: "returns" } },
          } } },
        ],
        changes: [{ change_id: "orders", summary: "Orders" }, { change_id: "returns", summary: "Returns" }],
        unreadable: [],
        roles: [guideRole],
        messages: [],
        statusUnknown: false,
        disconnected: false,
        onNavigate: () => {},
        onOpenAgent: () => {},
        onFocusAgent: () => {},
        onOpenChannel: (id) => openedChannelIDs.push(id),
        onReplyPersonQuestion: () => {},
        onDismissQuestion: () => {},
        onRetry: () => {},
      }));
    });
    const trayEl = dom.window.document.getElementById("highbay-needs-you-tray");
    assert.ok(trayEl !== null);
    assert.equal(trayEl.querySelector(".needs-you-tray-summary strong")?.textContent, "checkout hold window",
      "NeedsYouTray formats inline Markdown bold without raw asterisks");
    assert.equal(trayEl.textContent.includes("**"), false, "NeedsYouTray never leaks raw Markdown asterisks");
    assert.equal(trayEl.textContent.includes("Show full message"), false,
      "NeedsYouTray must not hide long prose behind an inline Show full message toggle");
    assert.ok(trayEl.querySelector('.needs-you-tray-item[data-kind="person_question"] .ui-badge') === null,
      "NeedsYouTray question rows omit redundant badges");
    assert.deepEqual(Array.from(trayEl.querySelectorAll('[data-kind="person_question"]'), row =>
      row.querySelector(".needs-you-tray-meta")?.textContent?.match(/Orders|Returns/)?.[0]), ["Orders", "Returns"],
      "the subject distinguishes identical prompts from one Architect");
    const trayReplyBtn = trayEl.querySelector('.needs-you-tray-item[data-kind="person_question"] button[data-variant="secondary"]');
    assert.equal(trayReplyBtn?.textContent?.trim(), "Reply",
      "NeedsYouTray per-row Reply button uses calm secondary emphasis rather than stacked primary buttons");
    const readMsgBtn = Array.from(trayEl.querySelectorAll("button")).find((b) => b.textContent?.trim() === "Read message");
    assert.ok(readMsgBtn !== undefined, "long 3-paragraph message in NeedsYouTray offers labeled Read message control");
    await React.act(async () => readMsgBtn.click());
    assert.deepEqual(openedChannelIDs, ["#shop:1"], "clicking Read message opens Project channel focused on that message");
    assert.equal(trayOpenChanges.at(-1), false, "clicking Read message closes NeedsYouTray");

    await React.act(async () => {
      root.render(React.createElement(attentionMod.NeedsYouTray, {
        open: true,
        onOpenChange: () => {},
        waiting: [],
        unreadable: [],
        roles: [guideRole],
        messages: [],
        statusUnknown: false,
        disconnected: false,
        onNavigate: () => {},
        onOpenAgent: () => {},
        onFocusAgent: () => {},
        onOpenChannel: () => {},
        onReplyPersonQuestion: () => {},
        onDismissQuestion: () => {},
        onRetry: () => {},
      }));
    });
    const emptyTrayText = dom.window.document.getElementById("highbay-needs-you-tray")?.textContent ?? "";
    assert.ok(emptyTrayText.includes("All caught up"),
      "open NeedsYouTray stays open showing calm All caught up when last item is dismissed");
    assert.equal(emptyTrayText.includes("Everything that needed you is handled."), false,
      "connected empty NeedsYouTray omits redundant subtitle under All caught up");

    await React.act(async () => {
      root.render(React.createElement(attentionMod.NeedsYouTray, {
        open: true,
        onOpenChange: () => {},
        waiting: [],
        unreadable: [],
        roles: [guideRole],
        messages: [],
        statusUnknown: false,
        disconnected: true,
        onNavigate: () => {},
        onOpenAgent: () => {},
        onFocusAgent: () => {},
        onOpenChannel: () => {},
        onReplyPersonQuestion: () => {},
        onDismissQuestion: () => {},
        onRetry: () => {},
      }));
    });
    assert.ok(dom.window.document.getElementById("highbay-needs-you-tray")?.textContent.includes("Reconnect to check for new requests."),
      "disconnected empty NeedsYouTray keeps actionable reconnect guidance");

    // 5. Reading the original focuses its post. Its own Reply focuses the composer.
    const dismissedIDs = [];
    const replyParents = [];
    const chanMsg = {
      id: "#shop:1", seq: 1, target: "#shop", sender: "highbay-1", sender_role: "service",
      text: "Confirm checkout hold window?", mentions: [],
      sent_at_ms: 1700000001000,
    };
    await React.act(async () => {
      root.render(React.createElement(channelMod.ProjectChannel, {
        replyChoice: null,
        personQuestionMessageKeys: new Set(["#shop:1:1700000001000"]),
        personQuestionByRefKey: new Map([["#shop:1:1700000001000", { questionID: "q-1", askerName: "Architect" }]]),
        conversation: {
          team: "shop", channel: "#shop", chorus_status: "connected",
          messages: [
            chanMsg,
            {
              id: "#shop:2", seq: 2, target: "#shop", sender: "you", sender_role: "you", recipient: { type: "none", value: {} },
              text: "Confirmed — the window stays.", mentions: [], reply_to: 1,
              sent_at_ms: 1700000002000,
            },
          ],
        },
        team: { ...team, recent_messages: [chanMsg] },
        words: "",
        files: [],
        recipient: { to: "guide" },
        focusMessageID: "#shop:1",
        focusMessageSeq: 1,
        waitingMessageKeys: new Set(["#shop:1:1700000001000"]),
        onDismissQuestion: (questionID) => dismissedIDs.push(questionID),
        readingPosition: { firstVisibleID: null, seenID: undefined, scrollTop: 0, following: true },
        onRememberReading: () => {},
        busy: false,
        disabled: false,
        message: null,
        readError: null,
        replyTo: undefined,
        onCancelReply: () => {},
        onReplyMessage: (entry) => replyParents.push(entry.seq),
        onRecipient: () => {},
        onRefresh: () => {},
        onTerminal: () => {},
        onWords: () => {},
        onFiles: () => {},
        onSend: () => {},
      }));
    });
    await React.act(async () => { flushRAF(); });
    const composerEl = host.querySelector('textarea[aria-label="Message the agents"]');
    assert.ok(composerEl !== null, "ProjectChannel composer rendered");
    const originalQuestion = dom.window.document.getElementById("channel-message-#shop:1");
    assert.ok(dom.window.document.activeElement === originalQuestion,
      "opening the exact original focuses its channel row");
    assert.deepEqual(replyParents, [], "opening a post does not start a reply");
    await React.act(async () => originalQuestion.querySelector("button[aria-label^='Reply to']").click());
    assert.deepEqual(replyParents, [1]);
    assert.equal(host.querySelectorAll(".channel-addressed-you").length, 0,
      "Project channel shows no addressed-to-you cue on a person question post");
    const inlineDismiss = host.querySelector('button[aria-label="Dismiss from Needs you"]');
    assert.ok(inlineDismiss !== null, "ProjectChannel renders quiet inline Dismiss on an open person question post");
    await React.act(async () => inlineDismiss.click());
    assert.deepEqual(dismissedIDs, ["q-1"]);

    // 7. InspectView failed evaluation suppresses FLOWS 0 / filter chrome across All flows, Architecture, and Contracts
    //    while keeping Goa source and Design doc readable.
    const failedSnapshot = {
      subject_kind: "repository_head",
      refresh_state: "failed",
      stale: false,
      compared_with: "none",
      baseline_layout_dirty: false,
      diagnostics: [{ code: "compile_error", file: "design/orders.go", line: 12, message: "design/orders.go:12: unknown identifier OrderState" }],
      areas: [],
      stories: [],
      flows: [],
      decisions: [],
      decision_removals: [],
      decision_answers: [],
      skeptic_findings: [],
      defects_to_recheck: [],
      service_contracts: [],
      services_views: [],
      system_context_views: [],
      proposal_flow_keys: [],
      based_on: [],
      agreed_predecessors: [],
      changes: [],
      trace_ticks: {},
      model_json: "{}",
      layout_json: "{}",
      design_docs: {
        files: ["docs/design/overview.md"],
        markdown_files: { "docs/design/overview.md": "# System overview\n\nReadable even when eval fails." },
        source_files: { "design/orders.go": "package design\n// broken source still browsable\n" },
        decision_docs: {},
        has_modular_index: false,
      },
    };
    for (const tab of [{ kind: "overview" }, { kind: "architecture" }, { kind: "contracts" }]) {
      const tabHtml = renderToStaticMarkup(React.createElement(inspectMod.InspectView, {
        snapshot: failedSnapshot,
        request: async () => ({ ok: false, kind: "api", message: "unused" }),
        onRefresh: () => {},
        position: tab,
        subject: undefined,
        onNavigate: () => {},
      }));
      assert.ok(tabHtml.includes("Design checks") && tabHtml.includes("This design could not be evaluated."),
        `InspectView failed-eval renders Design checks consistently on ${tab.kind}`);
      const tabPlain = tabHtml.replaceAll("&#x27;", "'");
      assert.ok(tabPlain.includes("The design's Goa source doesn't compile.") && tabPlain.includes("(design/orders.go, line 12)"),
        `InspectView failed-eval shows one compile fact row with its source on ${tab.kind}`);
      assert.equal(tabPlain.includes("The Architect fixes these in your next change."), false,
        `InspectView failed-eval stands alone with no lead line on ${tab.kind}`);
      assert.equal(tabPlain.includes("This design has a check that needs attention."), false,
        `InspectView failed-eval shows no generic per-diagnostic rows on ${tab.kind}`);
      assert.equal(tabHtml.includes("unknown identifier OrderState"), false,
        `InspectView failed-eval never prints the diagnostic's raw message on ${tab.kind}`);
      assert.ok(tabHtml.includes("Browse Goa source") && tabHtml.includes("Read Design doc"),
        `InspectView failed-eval offers Goa source and Design doc links on ${tab.kind}`);
      assert.equal(tabHtml.includes("Filter flows") || tabHtml.includes("The evaluation contains no flows"), false,
        `InspectView failed-eval suppresses dead FlowsView chrome on ${tab.kind}`);
      assert.equal(tabHtml.includes("Architecture is available after"), false,
        `InspectView failed-eval suppresses empty Architecture placeholder on ${tab.kind}`);
    }
    const sourceHtml = renderToStaticMarkup(React.createElement(inspectMod.InspectView, {
      snapshot: failedSnapshot,
      request: async () => ({ ok: false, kind: "api", message: "unused" }),
      onRefresh: () => {},
      position: { kind: "source" },
      subject: undefined,
      onNavigate: () => {},
    }));
    assert.ok(sourceHtml.includes("design/orders.go"), "Goa source remains readable when evaluation fails");
    const docHtml = renderToStaticMarkup(React.createElement(inspectMod.InspectView, {
      snapshot: failedSnapshot,
      request: async () => ({ ok: false, kind: "api", message: "unused" }),
      onRefresh: () => {},
      position: { kind: "document", file: "docs/design/overview.md" },
      subject: undefined,
      onNavigate: () => {},
    }));
    assert.ok(docHtml.includes("Readable even when eval fails."), "Design doc remains readable when evaluation fails");

    ReactDOM.flushSync(() => root.unmount());
  } finally {
    Object.assign(globalThis, prevGlobals);
    dom.window.close();
  }
});

test("agreement blocker person text names evaluation states plainly", () => {
  const loadDomain = (entry) => {
    const bundle = buildSync({
      entryPoints: [path.join(dirname, entry)],
      bundle: true,
      platform: "node",
      format: "cjs",
      write: false,
    });
    const module = { exports: {} };
    vm.runInNewContext(bundle.outputFiles[0].text, { module, exports: module.exports });
    return module.exports;
  };
  const { agreementBlockerPersonText } = loadDomain("src/domain/roles.ts");
  assert.equal(
    agreementBlockerPersonText({ kind: "evaluation_failed", message: "system design evaluation failed: compile output" }),
    "Highbay couldn't check the design. The Architect fixes the problem, then you can confirm it.",
  );
  assert.equal(
    agreementBlockerPersonText({ kind: "evaluation_not_run", message: "system design has not been evaluated yet; run refresh_story before confirming Agreement" }),
    "Highbay hasn't checked the design yet.",
  );
  assert.equal(
    agreementBlockerPersonText({ kind: "evaluation_running", message: "system design evaluation is currently running; wait for it to finish before confirming Agreement" }),
    "Highbay is checking the design…",
  );
  assert.equal(
    agreementBlockerPersonText({ kind: "decision", message: "choose an option before confirming Agreement" }),
    "choose an option before confirming Agreement",
    "other kinds keep the server's message",
  );
  const proposalView = fs.readFileSync(path.join(dirname, "src/features/proposal/proposal-view.tsx"), "utf8");
  assert.ok(proposalView.includes("designCheckLines(designChecks, snapshot)"), "the Design checks pane renders through agreementCheckLines");
});

test("person-facing copy removes internal plumbing words", () => {
  const loadDomain = (entry) => {
    const bundle = buildSync({
      entryPoints: [path.join(dirname, entry)],
      bundle: true,
      platform: "node",
      format: "cjs",
      write: false,
    });
    const module = { exports: {} };
    vm.runInNewContext(bundle.outputFiles[0].text, { module, exports: module.exports });
    return module.exports;
  };

  const { buildPreparationSteps } = loadDomain("src/features/build/build-model.ts");
  const steps = buildPreparationSteps({
    setup: { progress: { state: "preparing", step: "carry_work" } },
    previous_target: {},
  });
  assert.equal(
    steps.find((step) => step.key === "carry_work")?.label,
    "Keep the services already checked",
  );

  const { contextualQuickPrompts } = loadDomain("src/domain/conversation.ts");
  const prompts = contextualQuickPrompts("build", false);
  assert.equal(
    prompts.find((prompt) => prompt.label === "Implementation note")?.text,
    "Quick note: ",
  );

  const { cleanupStatusSummary, cleanupStoryCheckSummary } = loadDomain("src/domain/migration.ts");
  const verifying = cleanupStatusSummary({
    state: "verifying_story",
    base_commit: "1111111111111111111111111111111111111111",
    candidate: { commit: "2222222222222222222222222222222222222222" },
  }, "main");
  assert.ok(!verifying.detail.includes("evaluation suite"), verifying.detail);
  assert.ok(verifying.detail.includes("test suite"), verifying.detail);
  const passed = cleanupStoryCheckSummary({ story_state: "passed" });
  assert.ok(!passed.detail.includes("evaluation suite"), passed.detail);
  assert.ok(passed.detail.includes("test suite passed"), passed.detail);

  const readSource = (relative) => fs.readFileSync(path.join(dirname, relative), "utf8");
  const repairPanel = readSource("src/features/project/test-repair-panel.tsx");
  assert.ok(repairPanel.includes("This fix also changed the project's dependency list."));
  assert.ok(!repairPanel.includes("Module manifest files changed"));
  const buildDetail = readSource("src/features/build/build-detail.tsx");
  assert.ok(buildDetail.includes("once the updated services are checked."));
  assert.ok(!buildDetail.includes("updated slices are checked"));

  const evidence = readSource("src/features/verdict/verification-evidence.tsx");
  assert.ok(evidence.includes("Copy technical details"), "digests ride behind one copy action, never at rest");
  assert.ok(!evidence.includes("Show technical details"), "no in-place expander for technical details");
  assert.ok(!evidence.includes("Service binaries (SHA-256)"));
  assert.ok(!evidence.includes('className="evidence-case-id"'), "scenario IDs are not person-facing copy");

  // Rendered fold: silent scenarios in one flow group collapse into count
  // lines instead of anonymous identical rows, and no scenario ID appears.
  const componentRequire = createRequire(path.join(dirname, "package.json"));
  const React = componentRequire("react");
  const jsxRuntime = componentRequire("react/jsx-runtime");
  const { renderToStaticMarkup } = componentRequire("react-dom/server");
  const built = buildSync({
    entryPoints: [path.join(dirname, "src/features/verdict/verification-evidence.tsx")],
    bundle: true,
    format: "cjs",
    platform: "node",
    write: false,
    external: ["react", "react/jsx-runtime", "react-dom", "@radix-ui/*", "@xterm/*", "../model-viewer/model-viewer.js"],
  });
  const componentModule = { exports: {} };
  vm.runInNewContext(built.outputFiles[0].text, {
    module: componentModule,
    exports: componentModule.exports,
    URLSearchParams,
    document: { activeElement: null },
    HTMLElement: class {},
    require: (id) => {
      if (id === "react") return React;
      if (id === "react/jsx-runtime") return jsxRuntime;
      if (id.startsWith("@xterm/") || id.includes("model-viewer")) return {};
      return componentRequire(id);
    },
  });
  const silentScenario = (id, outcome) => ({ id, outcome });
  const foldedResult = {
    story_id: "story-1",
    change_id: "change-1",
    request_revision: 1,
    run_id: "run-1",
    candidate_commit: "candidate-commit",
    suite_commit: "suite-commit",
    test_source: { source: "written_tests", commit: "tests-commit" },
    agreements: [],
    state: {
      type: "completed",
      value: {
        environment: { kind: "isolated_service_tests" },
        report: {
          passed: true,
          report_digest: "report-digest",
          scenarios: [
            silentScenario("scenario-alpha", "passed"),
            silentScenario("scenario-beta", "passed"),
            silentScenario("scenario-gamma", "not_run"),
          ],
        },
      },
    },
    review: {
      approval: { state: "not_recorded" },
      binary_digests: {},
      story_context: {
        state: "recorded",
        changed_flow_keys: [],
        stories: [{ name: "StoryOne", flows: [{ key: "flow-1", title: "Checkout flow" }] }],
        mapping: {
          state: "mapped",
          required_tests: [
            { scenario: "scenario-alpha", story: "StoryOne", flow_key: "flow-1", touching_agreements: [] },
            { scenario: "scenario-beta", story: "StoryOne", flow_key: "flow-1", touching_agreements: [] },
            { scenario: "scenario-gamma", story: "StoryOne", flow_key: "flow-1", touching_agreements: [] },
          ],
        },
        test_coverage: { state: "recorded", coverage_statements: [] },
      },
    },
  };
  const { VerificationGroups } = componentModule.exports;
  const foldedHtml = renderToStaticMarkup(
    React.createElement(VerificationGroups, { result: foldedResult, onNavigate: () => {} }),
  );
  assert.ok(foldedHtml.includes("2 checks passed"), foldedHtml);
  assert.ok(foldedHtml.includes("1 check did not run"), foldedHtml);
  assert.ok(!foldedHtml.includes("more checks passed"), "an all-silent group has nothing above its counts");
  assert.ok(!foldedHtml.includes("scenario-alpha"), "scenario IDs never render");
  assert.ok(!foldedHtml.includes(">Passed<"), "silent rows do not render as anonymous Passed rows");

  const repeatedResult = structuredClone(foldedResult);
  repeatedResult.review.story_context.stories[0].flows.push({ key: "flow-2", title: "Checkout flow" });
  repeatedResult.review.story_context.mapping.required_tests[2].flow_key = "flow-2";
  const repeatedHtml = renderToStaticMarkup(
    React.createElement(VerificationGroups, { result: repeatedResult, onNavigate: () => {} }),
  );
  assert.match(repeatedHtml, /flow=flow-1[^>]+aria-label="Checkout flow · StoryOne · flow-1"/,
    "a group with multiple checks keeps the first flow's exact name and destination");
  assert.match(repeatedHtml, /flow=flow-2[^>]+aria-label="Checkout flow · StoryOne · flow-2"/,
    "a group with one check keeps the second flow's exact name and destination");

  // Mixed group: one row carries a reason, so the silent counts say "more".
  const mixedResult = structuredClone(foldedResult);
  mixedResult.state.value.report.scenarios[0] = { id: "scenario-alpha", outcome: "failed", error: "Alpha reason" };
  mixedResult.state.value.report.scenarios[2].outcome = "passed";
  const mixedHtml = renderToStaticMarkup(
    React.createElement(VerificationGroups, { result: mixedResult, onNavigate: () => {} }),
  );
  assert.ok(mixedHtml.includes("Alpha reason"), mixedHtml);
  assert.ok(mixedHtml.includes("2 more checks passed"), mixedHtml);
});

// B93: the Current design landing carries no tab, resolves to the first tab
// with content, and empty tabs show no dead search chrome.

function bundleForTest(entry, globals = {}) {
  const bundle = buildSync({
    entryPoints: [path.join(dirname, entry)],
    bundle: true, platform: "node", format: "cjs", write: false,
    external: ["react", "react/jsx-runtime"],
  });
  const module = { exports: {} };
  const uiRequireLocal = createRequire(path.join(dirname, "package.json"));
  vm.runInNewContext(bundle.outputFiles[0].text, {
    module, exports: module.exports, require: (name) => uiRequireLocal(name),
    AbortController, URL, URLSearchParams, console, ...globals,
  });
  return module.exports;
}

test("a saved patch's Raw view shows the loaded text exactly, and Files keeps each path above its lines and opens only exactly named files", () => {
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const React = uiRequire("react");
  const ReactDOM = uiRequire("react-dom");
  const { createRoot } = uiRequire("react-dom/client");
  const { JSDOM } = uiRequire("jsdom");
  const dom = new JSDOM("<!doctype html><html><body><div id='root'></div></body></html>", { url: "http://localhost/" });
  const built = buildSync({
    entryPoints: [path.join(dirname, "src/features/project/saved-patch.tsx")],
    bundle: true, format: "cjs", platform: "node", write: false,
    external: ["react", "react/jsx-runtime", "react-dom", "radix-ui", "@radix-ui/*", "@xterm/*"],
  });
  const patchModule = { exports: {} };
  vm.runInNewContext(built.outputFiles[0].text, {
    module: patchModule, exports: patchModule.exports, URL, URLSearchParams, Intl, TextEncoder, TextDecoder,
    navigator: { platform: "MacIntel" }, window: dom.window, document: dom.window.document,
    require: (name) => uiRequire(name),
  });
  const globals = ["window", "document", "HTMLElement", "Element", "Node"];
  const previous = Object.fromEntries(globals.map((name) => [name, globalThis[name]]));
  Object.assign(globalThis, Object.fromEntries(globals.map((name) => [name, name === "window" ? dom.window : dom.window[name]])));
  try {
    const root = createRoot(dom.window.document.getElementById("root"));
    // A page that ends inside a line: Files waits for the rest, Raw shows it.
    const text = "diff --git a/go.mod b/go.mod\nindex 1111111..2222222 100644\n--- a/go.mod\n+++ b/go.mod\n@@ -1 +1 @@\n-go 1.24\n+go 1.2";
    const allExact = { moduleDirectory: ".", headings: "exact" };
    ReactDOM.flushSync(() => root.render(React.createElement(patchModule.exports.SavedPatch, {
      title: "Changes in the fix", text, complete: false, fileNames: allExact, files: new Set(), onOpenFile: () => {},
    })));
    const document = dom.window.document;
    const section = document.querySelector(".saved-patch-file");
    assert.equal(document.getElementById(section.getAttribute("aria-labelledby"))?.textContent, "go.mod");
    assert.equal(section.querySelector("pre code").textContent, "@@ -1 +1 @@\n-go 1.24\n");
    const raw = Array.from(document.querySelectorAll("button")).find((button) => button.textContent === "Raw");
    ReactDOM.flushSync(() => raw.click());
    assert.equal(raw.getAttribute("aria-pressed"), "true");
    assert.equal(document.querySelectorAll(".saved-patch-file").length, 0);
    assert.equal(document.querySelector("pre code").textContent, text, "Raw is the loaded text, byte for byte");

    const invalidHeader = String.raw`diff --git "a/docs/bad \377.md" "b/docs/bad \377.md"`;
    const spacedInvalidHeader = String.raw`diff --git "a/docs/bad  \377.md" "b/docs/bad  \377.md"`;
    const distinctPaths = [
      "diff --git a/docs/notes one.md b/docs/notes one.md",
      String.raw`diff --git "a/docs/notes\tone.md" "b/docs/notes\tone.md"`,
      String.raw`diff --git "a/docs/notes\\tone.md" "b/docs/notes\\tone.md"`,
      "diff --git a/docs/notes  one.md b/docs/notes  one.md",
      'diff --git "a/ leading.md " "b/ leading.md "',
      "diff --git c/x.go w/x.go",
      invalidHeader,
      String.raw`--- "a/docs/bad \377.md"`,
      String.raw`+++ "b/docs/bad \377.md"`,
      spacedInvalidHeader,
      "",
    ].join("\n");
    ReactDOM.flushSync(() => root.render(React.createElement(patchModule.exports.SavedPatch, {
      key: "distinct-paths", title: "Changes in the fix", text: distinctPaths, complete: true,
      fileNames: allExact, files: new Set(), onOpenFile: () => {},
    })));
    const headings = Array.from(document.querySelectorAll(".saved-patch-path"), (heading) => heading.textContent);
    assert.deepEqual(headings, [
      "docs/notes one.md", String.raw`docs/notes\tone.md`, String.raw`docs/notes\\tone.md`,
      String.raw`docs/notes\x20\x20one.md`, String.raw`\x20leading.md\x20`, "diff --git c/x.go w/x.go",
      invalidHeader, spacedInvalidHeader,
    ], "a line outside the a/ b/ format names no file");
    const undecodable = document.querySelector(".saved-patch-file:nth-last-child(2) pre code");
    assert.ok(undecodable.textContent.includes(String.raw`--- "a/docs/bad \377.md"`));
    ReactDOM.flushSync(() => Array.from(document.querySelectorAll("button")).find((button) => button.textContent === "Raw").click());
    assert.equal(document.querySelector("pre code").textContent, distinctPaths);

    // Every heading Git writes in the fixed format, as the capture test saves
    // it, opens exactly its own file: foo.go and x/foo.go stay apart.
    const { cases } = JSON.parse(fs.readFileSync(path.join(dirname, "testing/saved_patch_headings.json"), "utf8"));
    const fixed = cases.map(({ heading }) => `${heading}\n@@ -1 +1 @@\n-before\n+after\n`).join("");
    const opened = [];
    const showFixed = (key, fileNames, files) => ReactDOM.flushSync(() => root.render(React.createElement(
      patchModule.exports.SavedPatch, {
        key, title: "Changes in the fix", text: fixed, complete: true, fileNames, files: new Set(files),
        onOpenFile: (file) => opened.push(file),
      })));
    const links = () => Array.from(document.querySelectorAll(".saved-patch-file"),
      (section) => section.querySelector("button[data-patch-file]")?.dataset.patchFile ?? null);
    const savedPaths = cases.map(({ path: file }) => file);
    showFixed("fixed", allExact, savedPaths);
    assert.deepEqual(links(), savedPaths);
    showFixed("module", { moduleDirectory: String.raw`svc\v2`, headings: "exact" }, ["foo.go"]);
    assert.deepEqual(links(), savedPaths.map((file) => file === String.raw`svc\v2/foo.go` ? "foo.go" : null),
      "a module folder with a backslash comes off its own files only");
    ReactDOM.flushSync(() => document.querySelector("button[data-patch-file]").click());
    assert.deepEqual(opened, ["foo.go"]);
    // The same bytes from an earlier build prove nothing: with configured
    // prefixes a/x/ and b/x/, "a/x/foo.go b/x/foo.go" named foo.go.
    showFixed("earlier", { moduleDirectory: ".", headings: "unproven" }, savedPaths);
    assert.deepEqual(links(), savedPaths.map(() => null));
    assert.deepEqual(Array.from(document.querySelectorAll(".saved-patch-path"), (heading) => heading.textContent),
      cases.map(({ heading }) => heading), "each file keeps the line Git wrote");
    assert.equal(document.querySelectorAll(".saved-patch-file pre code").length, cases.length);
    ReactDOM.flushSync(() => root.unmount());
  } finally {
    Object.assign(globalThis, previous);
  }
});

test("patch lines are read by their hunk's counts, so hunk text never becomes a file header", () => {
  const { patchLines } = bundleForTest("src/ui/patch-lines.ts");
  const read = (text) => JSON.parse(JSON.stringify(patchLines(text)));
  // A whole patch: the removed and added lines inside the first hunk read
  // like file headers, and the second file starts after the hunk ends.
  const whole = [
    "diff --git a/x.go b/x.go", "index 1111111..2222222 100644", "--- a/x.go", "+++ b/x.go",
    "@@ -1,3 +1,3 @@ func x()", " keep", "--- a/x.go", "+++ b/x.go", " keep",
    "\\ No newline at end of file",
    "diff --git a/y.go b/y.go", "--- a/y.go", "+++ b/y.go", "@@ -1 +1 @@", "-old", "+new", "",
  ].join("\n");
  const patch = read(whole);
  assert.deepEqual(patch.lines.map(({ kind }) => kind), [
    "header", "header", "header", "header",
    "hunk", "context", "removed", "added", "context",
    "note",
    "header", "header", "header", "hunk", "removed", "added",
  ]);
  assert.deepEqual(patch.lines.map(({ mark }) => mark ?? null), [
    null, null, null, null, "hunk", null, "removed", "added", null, null, null, null, null, "hunk", "removed", "added",
  ]);
  assert.equal(patch.finalNewline, true);
  assert.equal(patch.lines.map(({ text }) => text).join("\n") + "\n", whole, "every byte comes back");
  // One file's hunks alone, as Build and the repair file pane receive them.
  const hunks = read("@@ -2,2 +2,2 @@\n-a\n+++b\n c");
  assert.deepEqual(hunks.lines.map(({ kind }) => kind), ["hunk", "removed", "added", "context"]);
  assert.equal(hunks.finalNewline, false);
});

test("Current design keeps one read through workspace updates and retries failures explicitly", async () => {
  const { createCurrentDesignReader } = bundleForTest("src/workspace-current-design.ts");
  const calls = [];
  const paint = [];
  const reader = createCurrentDesignReader((operation, _, signal) => new Promise((resolve) => {
    assert.equal(operation, "get_studio_snapshot");
    calls.push({ resolve, signal });
  }), () => paint.push(reader.state.snapshot?.head_commit ?? reader.state.error));
  const source = { commit: "first", layout_version: "", verified: false };
  reader.observe(source);
  reader.observe({ ...source, verified: true });
  assert.equal(calls.length, 1);
  assert.equal(reader.state.snapshot, null);
  calls[0].resolve({ ok: true, result: { head_commit: "first", head_verified: false } });
  await nextTurn();
  assert.equal(reader.state.snapshot?.head_verified, true);
  assert.deepEqual(paint, ["first"]);

  const changed = { ...source, commit: "second" };
  reader.observe({ ...source, layout_version: "new-layout" });
  reader.observe(changed);
  assert.equal(calls[1].signal.aborted, true);
  calls[1].resolve({ ok: true, result: { head_commit: "first" } });
  calls[2].resolve({ ok: false, kind: "server", message: "The evaluation timed out." });
  await nextTurn();
  assert.deepEqual(paint, ["first", "The evaluation timed out."]);
  reader.observe(changed);
  assert.equal(calls.length, 3);

  reader.retry();
  reader.observe(changed);
  calls[3].resolve({ ok: true, result: { head_commit: "second" } });
  await nextTurn();
  assert.equal(reader.state.error, null);
  assert.equal(reader.state.snapshot?.head_commit, "second");
  reader.selectionChanged(true, false);
  assert.equal(reader.state.snapshot?.head_commit, "second");
  reader.selectionChanged(false, true);
  assert.equal(reader.state.snapshot, null);
});

test("current design landing carries no tab and round-trips through the URL", () => {
  const { workspaceURL, addressFromURL } = bundleForTest("src/domain/journey.ts");
  // The bundle runs in a vm realm, so normalize through JSON before comparing.
  const roundTrip = (search) => JSON.parse(JSON.stringify(addressFromURL(search)));
  assert.equal(workspaceURL({ kind: "project-design" }), "/views?view=current");
  assert.deepEqual(roundTrip("?view=current"), { kind: "project-design" });
  const explicit = workspaceURL({ kind: "project-design", design: { kind: "overview" } });
  assert.deepEqual(roundTrip(explicit.slice("/views".length)), { kind: "project-design", design: { kind: "overview" } });
  const flows = workspaceURL({ kind: "project-design", design: { kind: "overview", flowKey: "f1" } });
  assert.deepEqual(roundTrip(flows.slice("/views".length)), { kind: "project-design", design: { kind: "overview", flowKey: "f1" } });
});

test("first content tab follows tab order", () => {
  const { firstContentDesignPosition, tabHasContent } = bundleForTest("src/domain/design-path.ts");
  assert.equal(typeof firstContentDesignPosition, "function", "design-path exports the landing resolver");
  assert.equal(typeof tabHasContent, "function", "design-path exports the shared per-tab content predicate");
  const snap = (over = {}) => ({
    flows: [], services_views: [], system_context_views: [], proposal_view_key: undefined,
    service_contracts: [], pulse_streams: [], pulse_pools: [],
    design_docs: { files: [], source_files: {}, markdown_files: {} }, repository_documents: undefined, ...over,
  });
  assert.equal(firstContentDesignPosition(snap()).kind, "overview");
  assert.equal(firstContentDesignPosition(snap({ flows: [{}] })).kind, "overview");
  assert.equal(firstContentDesignPosition(snap({ services_views: [{}] })).kind, "architecture");
  assert.equal(firstContentDesignPosition(snap({ proposal_view_key: "v" })).kind, "architecture");
  assert.equal(firstContentDesignPosition(snap({ flows: [{ diagram_view_key: "d" }] })).kind, "overview");
  assert.equal(firstContentDesignPosition(snap({ service_contracts: [{}] })).kind, "contracts");
  assert.equal(firstContentDesignPosition(snap({ pulse_pools: [{}] })).kind, "contracts");
  assert.equal(firstContentDesignPosition(snap({ design_docs: { files: [], source_files: { "a.go": "" } } })).kind, "source");
  assert.equal(firstContentDesignPosition(snap({ design_docs: { files: ["docs/design/index.md"], source_files: {} } })).kind, "document");
  assert.equal(firstContentDesignPosition(snap({ repository_documents: { paths: ["README.md"] } })).kind, "document");
  // The same predicate drives each tab's empty state, so it must answer
  // false for every tab of an empty snapshot and true for populated ones.
  for (const kind of ["overview", "architecture", "contracts", "source", "document"]) {
    assert.equal(tabHasContent(snap(), kind), false, kind + " is empty");
  }
  assert.equal(tabHasContent(snap({ flows: [{}] }), "overview"), true);
  assert.equal(tabHasContent(snap({ flows: [{ diagram_view_key: "d" }] }), "architecture"), true);
  assert.equal(tabHasContent(snap({ services_views: [{ view_key: "v" }] }), "architecture"), true);
  assert.equal(tabHasContent(snap({ system_context_views: [{ view_key: "s" }] }), "architecture"), true);
  assert.equal(tabHasContent(snap({ pulse_streams: [{}] }), "contracts"), true);
  assert.equal(tabHasContent(snap({ design_docs: { files: [], source_files: { "b.go": "" }, markdown_files: {} } }), "source"), true);
  assert.equal(tabHasContent(snap({ design_docs: { files: [], source_files: { "notes.md": "" }, markdown_files: {} } }), "source"), false);
});

// renderInspectComponent mounts one inspect component in jsdom and returns
// its text and root element; callers unmount through the returned cleanup.
async function renderInspectComponent(entry, exportName, props) {
  const uiRequireLocal = createRequire(path.join(dirname, "package.json"));
  const React = uiRequireLocal("react");
  const { createRoot } = uiRequireLocal("react-dom/client");
  const { JSDOM } = uiRequireLocal("jsdom");
  const dom = new JSDOM("<div id='root'></div>", { pretendToBeVisual: true, url: "http://localhost/" });
  const bundle = buildSync({
    entryPoints: [path.join(dirname, entry)],
    bundle: true, platform: "node", format: "cjs", write: false,
    external: ["react", "react/jsx-runtime", "@goadesign/model-viewer"],
  });
  const module = { exports: {} };
  vm.runInNewContext(bundle.outputFiles[0].text, {
    module, exports: module.exports,
    require(name) {
      if (name === "@goadesign/model-viewer") {
        return { ModelViewer: React.forwardRef(() => React.createElement("div", { className: "mdl-viewer" })) };
      }
      return uiRequireLocal(name);
    },
    AbortController, document: dom.window.document, URL, URLSearchParams, console, process,
    queueMicrotask, setTimeout, clearTimeout, setInterval, clearInterval,
    navigator: dom.window.navigator, HTMLElement: dom.window.HTMLElement,
    HTMLFormElement: dom.window.HTMLFormElement, SVGElement: dom.window.SVGElement,
    DocumentFragment: dom.window.DocumentFragment, MutationObserver: dom.window.MutationObserver,
    Event: dom.window.Event, CustomEvent: dom.window.CustomEvent,
    KeyboardEvent: dom.window.KeyboardEvent, MouseEvent: dom.window.MouseEvent,
    HTMLInputElement: dom.window.HTMLInputElement, HTMLButtonElement: dom.window.HTMLButtonElement,
    HTMLSelectElement: dom.window.HTMLSelectElement, HTMLTextAreaElement: dom.window.HTMLTextAreaElement,
    getComputedStyle: dom.window.getComputedStyle?.bind(dom.window),
    Element: dom.window.Element, Node: dom.window.Node,
    requestAnimationFrame: (fn) => setTimeout(fn, 0), cancelAnimationFrame: (id) => clearTimeout(id),
    localStorage: dom.window.localStorage,
    matchMedia: dom.window.matchMedia?.bind(dom.window),
    ResizeObserver: class { observe() {} unobserve() {} disconnect() {} },
    window: dom.window,
  });
  const component = module.exports[exportName];
  assert.equal(typeof component, "function", entry + " exports " + exportName);
  const oldWindow = globalThis.window;
  const oldAct = globalThis.IS_REACT_ACT_ENVIRONMENT;
  const domGlobals = ["HTMLElement", "HTMLFormElement", "SVGElement", "Element", "Node", "DocumentFragment", "MutationObserver"];
  const prevDomGlobals = Object.fromEntries(domGlobals.map((name) => [name, globalThis[name]]));
  globalThis.window = dom.window;
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  for (const name of domGlobals) globalThis[name] = dom.window[name];
  const rootElement = dom.window.document.getElementById("root");
  const root = createRoot(rootElement);
  const cleanup = async () => {
    await React.act(async () => root.unmount());
    globalThis.window = oldWindow;
    globalThis.IS_REACT_ACT_ENVIRONMENT = oldAct;
    for (const name of domGlobals) globalThis[name] = prevDomGlobals[name];
    dom.window.close();
  };
  try {
    await React.act(async () => root.render(React.createElement(component, props)));
  } catch (error) {
    await cleanup();
    throw error;
  }
  const rerender = async (nextProps) => {
    await React.act(async () => root.render(React.createElement(component, nextProps)));
  };
  return { text: rootElement.textContent, rootElement, cleanup, rerender };
}

const inspectAddress = (design) => ({ kind: "project-design", design });
const noopNavigate = () => {};

test("empty flows tab shows one explanation and no search chrome", async () => {
  const snapshot = {
    flows: [], areas: [], service_contracts: [], decisions: [], model_json: undefined, trace_ticks: [],
    refresh_state: "succeeded",
  };
  const { text, rootElement, cleanup, rerender } = await renderInspectComponent(
    "src/features/inspect/flows-view.tsx", "FlowsView",
    { snapshot, address: inspectAddress, onNavigate: noopNavigate },
  );
  try {
    assert.match(text, /Flows describe how a request moves through your services\. The Architect adds them when a change needs one\./);
    assert.ok(rootElement.querySelector('input[type="search"]') === null, "no filter box over zero flows");
    assert.ok(rootElement.querySelector(".fl-rail-count") === null, "no count over zero flows");
    assert.doesNotMatch(text, /The evaluation contains no flows/);
    // A design nobody has checked yet must not claim flows are absent.
    await rerender({ snapshot: { ...snapshot, refresh_state: "none" }, address: inspectAddress, onNavigate: noopNavigate });
    assert.match(rootElement.textContent, /Flows appear once Highbay has checked this design\./);
    assert.doesNotMatch(rootElement.textContent, /Architect adds them/);
    await rerender({ snapshot: { ...snapshot, refresh_state: "running" }, address: inspectAddress, onNavigate: noopNavigate });
    assert.match(rootElement.textContent, /Flows appear once Highbay has checked this design\./);
  } finally { await cleanup(); }
});

test("populated flows tab keeps its filter", async () => {
  const snapshot = {
    areas: [], service_contracts: [], decisions: [], model_json: undefined, trace_ticks: [],
    flows: [{ key: "f1", story: "Ordering", title: "Place order", steps: [], branches: [], examples: [] }],
  };
  const { text, rootElement, cleanup } = await renderInspectComponent(
    "src/features/inspect/flows-view.tsx", "FlowsView",
    { snapshot, address: inspectAddress, onNavigate: noopNavigate },
  );
  try {
    assert.match(text, /Place order/);
    assert.ok(rootElement.querySelector('input[type="search"]') !== null, "filter stays when flows exist; html: " + rootElement.innerHTML.slice(0, 900));
  } finally { await cleanup(); }
});

test("empty contracts tab shows one line and no search chrome", async () => {
  const snapshot = {
    service_contracts: [], pulse_streams: [], pulse_pools: [], refresh_state: "succeeded",
    changes: [], compared_with: "none", design_docs: { files: [], source_files: {}, markdown_files: {} },
  };
  const { text, rootElement, cleanup } = await renderInspectComponent(
    "src/features/inspect/contracts-view.tsx", "ContractsView",
    { snapshot, position: { kind: "contracts" }, address: inspectAddress, onNavigate: noopNavigate },
  );
  try {
    assert.match(text, /This design has no service contracts\./);
    assert.ok(rootElement.querySelector('input[type="search"]') === null, "no filter box over zero contracts");
  } finally { await cleanup(); }
});

test("current design landing resolves once on arrival and does not follow later snapshots", async () => {
  const resolveCalls = [];
  const onResolveLanding = (next) => resolveCalls.push(next);
  const snapshotWithContracts = {
    flows: [], services_views: [], system_context_views: [], proposal_view_key: undefined,
    service_contracts: [{
      service_key: "orders", title: "Orders", container_key: "orders-container",
      publishes: [], subscribes: [], dispatches: [], processes: [], clients: [], agents: [], agent_tools: [],
      types: [], transports: [], owned_state: [], area_keys: [],
      methods: [{ name: "authorize", exposure_key: "authorize-http", kind: "http", description: "Authorize an order" }],
    }],
    pulse_streams: [], pulse_pools: [], changes: [], compared_with: "none",
    design_docs: { files: [], source_files: {}, markdown_files: {} },
    repository_documents: undefined, diagnostics: [], refresh_state: "idle", stale: false,
    embedded_design_changes: undefined,
  };
  const props = (snapshot, position) => ({
    snapshot, request: {}, onRefresh: () => {}, position, subject: undefined,
    onNavigate: () => {}, onResolveLanding,
  });
  const { rootElement, cleanup, rerender } = await renderInspectComponent(
    "src/features/inspect/inspect-view.tsx", "InspectView", props(snapshotWithContracts, undefined),
  );
  try {
    assert.equal(resolveCalls.length, 1, "landing resolves exactly once on arrival");
    assert.deepEqual(JSON.parse(JSON.stringify(resolveCalls[0])),
      { kind: "project-design", design: { kind: "contracts" } });
    // The host applies the replaced address. A later snapshot that adds a
    // flow must not move the reader from Contracts to All flows, and the
    // landing must not resolve again.
    await rerender(props({
      ...snapshotWithContracts,
      flows: [{ key: "f1", story: "Ordering", title: "Place order", steps: [], branches: [], examples: [] }],
    }, { kind: "contracts" }));
    assert.equal(resolveCalls.length, 1, "no re-resolve after arrival");
    assert.equal(rootElement.querySelector('.overview-tabs a[aria-current="page"]')?.textContent.trim(), "Contracts");
  } finally { await cleanup(); }
});

test("current design landing resolves again when it arrives on a mounted view", async () => {
  const resolveCalls = [];
  const snapshotWithContracts = {
    flows: [], services_views: [], system_context_views: [], proposal_view_key: undefined,
    service_contracts: [{
      service_key: "orders", title: "Orders", container_key: "orders-container",
      publishes: [], subscribes: [], dispatches: [], processes: [], clients: [], agents: [], agent_tools: [],
      types: [], transports: [], owned_state: [], area_keys: [],
      methods: [{ name: "authorize", exposure_key: "authorize-http", kind: "http", description: "Authorize an order" }],
    }],
    pulse_streams: [], pulse_pools: [], changes: [], compared_with: "none",
    design_docs: { files: [], source_files: {}, markdown_files: {} },
    repository_documents: undefined, diagnostics: [], refresh_state: "idle", stale: false,
    embedded_design_changes: undefined,
  };
  const props = (snapshot, position) => ({
    snapshot, request: {}, onRefresh: () => {}, position, subject: undefined,
    onNavigate: () => {}, onResolveLanding: (next) => resolveCalls.push(next),
  });
  const { rootElement, cleanup, rerender } = await renderInspectComponent(
    "src/features/inspect/inspect-view.tsx", "InspectView", props(snapshotWithContracts, { kind: "contracts" }),
  );
  try {
    assert.equal(resolveCalls.length, 0, "an explicit tab does not resolve");
    // The Current design header link clicked while this view is already
    // mounted sends the landing address to the same instance.
    await rerender(props(snapshotWithContracts, undefined));
    assert.equal(resolveCalls.length, 1, "landing arrival on a mounted view resolves");
    assert.deepEqual(JSON.parse(JSON.stringify(resolveCalls[0])),
      { kind: "project-design", design: { kind: "contracts" } });
    await rerender(props({
      ...snapshotWithContracts,
      flows: [{ key: "f1", story: "Ordering", title: "Place order", steps: [], branches: [], examples: [] }],
    }, { kind: "contracts" }));
    assert.equal(resolveCalls.length, 1, "no re-resolve after arrival");
    assert.equal(rootElement.querySelector('.overview-tabs a[aria-current="page"]')?.textContent.trim(), "Contracts");
  } finally { await cleanup(); }
});

test("empty architecture tab shows one line and the services list", async () => {
  const snapshot = {
    flows: [], services_views: [], system_context_views: [], proposal_view_key: undefined,
    service_contracts: [{ service_key: "orders", title: "Orders" }],
    pulse_streams: [], pulse_pools: [], changes: [], compared_with: "none",
    design_docs: { files: [], source_files: {}, markdown_files: {} },
    repository_documents: undefined, diagnostics: [], refresh_state: "succeeded", stale: false,
    embedded_design_changes: undefined, subject_kind: "repository_head", trace_ticks: [],
  };
  const { text, rootElement, cleanup, rerender } = await renderInspectComponent(
    "src/features/inspect/inspect-view.tsx", "InspectView",
    {
      snapshot, request: {}, onRefresh: () => {}, position: { kind: "architecture" },
      subject: undefined, onNavigate: () => {},
      onResolveLanding: () => { throw new Error("explicit tab must not resolve"); },
    },
  );
  try {
    assert.match(text, /The architecture diagram appears once the Architect adds the system's services to the design\./);
    assert.doesNotMatch(text, /evaluated diagram/);
    assert.match(text, /Orders/);
    assert.equal(rootElement.querySelector('.overview-tabs a[aria-current="page"]')?.textContent.trim(), "Architecture");
    // A design nobody has checked yet must not claim the diagram is absent.
    await rerender({
      snapshot: { ...snapshot, refresh_state: "none" }, request: {}, onRefresh: () => {},
      position: { kind: "architecture" }, subject: undefined, onNavigate: () => {},
    });
    assert.match(rootElement.textContent, /The architecture diagram appears once Highbay has checked this design\./);
    assert.doesNotMatch(rootElement.textContent, /Architect adds the system's services/);
    await rerender({
      snapshot: { ...snapshot, refresh_state: "running" }, request: {}, onRefresh: () => {},
      position: { kind: "architecture" }, subject: undefined, onNavigate: () => {},
    });
    assert.match(rootElement.textContent, /The architecture diagram appears once Highbay has checked this design\./);
  } finally { await cleanup(); }
});

test("contracts empty line follows whether the design was checked", async () => {
  const base = {
    service_contracts: [], pulse_streams: [], pulse_pools: [],
    changes: [], compared_with: "none",
    design_docs: { files: [], source_files: {}, markdown_files: {} },
  };
  // Absence is only claimed for a checked design: a succeeded refresh, or
  // a stale page still showing the last checked design after a failed one.
  const cases = [
    [{ refresh_state: "none" }, "Contracts appear once Highbay has checked this design."],
    [{ refresh_state: "running" }, "Contracts appear once Highbay has checked this design."],
    [{ refresh_state: "failed" }, "Contracts appear once Highbay has checked this design."],
    [{ refresh_state: "failed", stale: true }, "This design has no service contracts."],
    [{ refresh_state: "succeeded_with_diagnostics" }, "This design has no service contracts."],
  ];
  for (const [over, line] of cases) {
    const { text, rootElement, cleanup } = await renderInspectComponent(
      "src/features/inspect/contracts-view.tsx", "ContractsView",
      { snapshot: { ...base, ...over }, position: { kind: "contracts" }, address: inspectAddress, onNavigate: noopNavigate },
    );
    try {
      assert.ok(text.includes(line), JSON.stringify(over) + " shows: " + line);
      assert.ok(rootElement.querySelector('input[placeholder="Filter contracts…"]') === null, "no filter box"); // eslint-disable-line
    } finally { await cleanup(); }
  }
});

// The generated views.html must stay mergeable: two branches that change
// disjoint parts of ui/src have to merge their bundles without conflicts.
// Line breaks alone were not enough while esbuild minified identifiers:
// adding one early symbol renumbered later symbols across the bundle
// (measured: 2,498 changed views.html lines for a two-line addition), so
// any two UI changes conflicted on views.html. Production builds keep
// identifiers unminified; each case below builds the real bundle from a
// temp copy of the workspace, merges two single-edit variants against the
// base views.html with git merge-file, and bounds how many views.html
// lines the edit churns. The bounds are the standing proof: flipping
// minifyIdentifiers back on breaks them (a mid-bundle new function alone
// churns 138 lines). Case 3 measures the residual scope-hoist cascade: a
// colliding top-level name early in the bundle still renumbers the later
// definitions of that name (54 lines), bounded here rather than zero.
// Case 4 is the failure the setting exists for: two branches each add a
// new top-level function, one early (roles.ts) and one late
// (walk-view.tsx). With identifier minification on, the early addition
// renames everything after it, so both sides rewrite the same later
// lines and git merge-file reports conflicts; with it off the merge is
// clean. The test also asserts the temp workspace build (whose
// node_modules is a symlink into this checkout) is byte-identical to the
// committed views.html: esbuild's per-module path headers named resolved
// paths, so builds through a symlinked node_modules used to differ by
// checkout; build.mjs now drops those headers.
test("views.html merges disjoint UI edits without conflicts or identifier cascades", (t) => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "views-merge-test-"));
  try {
    const uiDir = path.join(tmp, "ui");
    fs.mkdirSync(path.join(tmp, "internal", "controlplane"), { recursive: true });
    fs.mkdirSync(path.join(tmp, "gen", "http"), { recursive: true });
    fs.cpSync(dirname, uiDir, {
      recursive: true,
      filter: (src) => !src.includes(`${path.sep}node_modules${path.sep}`) && path.basename(src) !== "node_modules",
    });
    fs.symlinkSync(path.join(dirname, "node_modules"), path.join(uiDir, "node_modules"), "dir");
    fs.symlinkSync(openApiPath, path.join(tmp, "gen", "http", "openapi3.json"));
    fs.symlinkSync(path.join(dirname, "..", "go.mod"), path.join(tmp, "go.mod"));
    const viewsPath = path.join(tmp, "internal", "controlplane", "views.html");
    const briefPath = path.join(uiDir, "src/features/brief/brief-view.tsx");
    const walkPath = path.join(uiDir, "src/features/walk/walk-view.tsx");
    const rolesPath = path.join(uiDir, "src/domain/roles.ts");
    const pristine = new Map([
      [briefPath, fs.readFileSync(briefPath, "utf8")],
      [walkPath, fs.readFileSync(walkPath, "utf8")],
      [rolesPath, fs.readFileSync(rolesPath, "utf8")],
    ]);
    const restore = () => {
      for (const [file, text] of pristine) fs.writeFileSync(file, text);
    };
    const build = () => {
      try {
        execFileSync("node", [path.join(uiDir, "build.mjs")], { cwd: uiDir, stdio: "pipe" });
      } catch (e) {
        assert.fail(`bundle build failed:\n${e.stderr?.toString() ?? e.message}`);
      }
      return fs.readFileSync(viewsPath, "utf8");
    };
    const replaceOnce = (text, from, to) => {
      const i = text.indexOf(from);
      assert.ok(i >= 0 && text.indexOf(from, i + 1) < 0, `edit anchor must occur exactly once: ${from}`);
      return text.slice(0, i) + to + text.slice(i + from.length);
    };
    const changedLines = (files) => {
      const [a, b] = files;
      try {
        execFileSync("git", ["diff", "--no-index", "--numstat", a, b], { encoding: "utf8" });
        return 0;
      } catch (e) {
        const fields = (e.stdout?.toString() ?? "").trim().split("\t");
        return fields.length >= 2 ? Number(fields[0]) + Number(fields[1]) : -1;
      }
    };
    const merge = (base, a, b, label, maxChurnA, maxChurnB) => {
      const dir = fs.mkdtempSync(path.join(os.tmpdir(), "views-merge-"));
      try {
        const [fa, fb, fc] = ["a.html", "base.html", "b.html"].map((n) => path.join(dir, n));
        fs.writeFileSync(fa, a);
        fs.writeFileSync(fb, base);
        fs.writeFileSync(fc, b);
        const churnA = changedLines([fb, fa]);
        const churnB = changedLines([fb, fc]);
        try {
          execFileSync("git", ["merge-file", fa, fb, fc], { encoding: "utf8" });
        } catch {
          // merge-file writes conflict markers into fa and exits nonzero.
        }
        const conflicts = (fs.readFileSync(fa, "utf8").match(/^<<<<<<< /gm) ?? []).length;
        t.diagnostic(`${label}: conflicts=${conflicts} churnA=${churnA} churnB=${churnB}`);
        assert.equal(conflicts, 0, `${label}: disjoint edits must merge without conflicts`);
        assert.ok(churnA <= maxChurnA, `${label}: edit A churned ${churnA} views.html lines (bound ${maxChurnA})`);
        assert.ok(churnB <= maxChurnB, `${label}: edit B churned ${churnB} views.html lines (bound ${maxChurnB})`);
      } finally {
        fs.rmSync(dir, { recursive: true, force: true });
      }
    };
    const briefTextEdit = (text) => replaceOnce(text, "hasn’t been opened yet", "hasn’t been read yet");
    const walkTextEdit = (text) => replaceOnce(text, 'aria-label="Walk the design"', 'aria-label="Walk through the design"');
    const appended = (name) => (text) =>
      `${text}\nfunction ${name}() { return 1; }\nglobalThis.__viewsMerge${name} = ${name};\n`;
    const variant = (edits) => {
      restore();
      for (const [file, edit] of edits) fs.writeFileSync(file, edit(pristine.get(file)));
      return build();
    };

    const base = build();
    const committed = fs.readFileSync(path.join(dirname, "..", "internal", "controlplane", "views.html"), "utf8");
    assert.equal(base, committed,
      "bundle built through a symlinked node_modules must equal the committed views.html (no resolved-path headers)");
    const walkVariant = variant([[walkPath, walkTextEdit]]);
    merge(base, variant([[briefPath, briefTextEdit]]), walkVariant,
      "case1 disjoint text edits", 20, 20);
    merge(base, variant([[briefPath, appended("mergeProofAddedFunction")]]), walkVariant,
      "case2 new top-level function vs text edit", 20, 20);
    merge(base, variant([[rolesPath, appended("isRecord")]]), walkVariant,
      "case3 colliding early isRecord vs text edit", 120, 20);
    merge(base, variant([[rolesPath, appended("mergeProofRolesFunction")]]),
      variant([[walkPath, appended("mergeProofWalkFunction")]]),
      "case4 early and late new top-level functions", 20, 20);
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});

test("card and pane build the same fact rows from one diagnostic list", () => {
  const { designCheckFactRows, designCheckLines } = bundleForTest("src/domain/design-path.ts");
  assert.equal(typeof designCheckFactRows, "function", "design-path exports the shared row builder");
  const snapshot = {
    service_contracts: [
      { service_key: "orders", title: "Orders" },
      { service_key: "refunds", title: "Refunds" },
      { service_key: "settlements", title: "Settlements" },
    ],
    diagnostics: [
      { code: "service_location", target_key: "orders", message: "RAW 1" },
      { code: "missing_doc_anchor", target_key: "@service:payments", file: "docs/design/index.md", line: 3, message: "RAW 2" },
      { code: "service_location", target_key: "refunds", message: "RAW 3" },
      { code: "missing_service_doc", target_key: "orders", message: "RAW 4" },
      { code: "service_location", target_key: "settlements", message: "RAW 5" },
      { code: "missing_service_doc", target_key: "refunds", message: "RAW 6" },
    ],
  };
  const rows = designCheckFactRows(snapshot.diagnostics, snapshot);
  assert.deepEqual([...rows.map((row) => row.fact)], [
    "Where Orders, Refunds and Settlements run isn't confirmed.",
    "A design document links to something that isn't in the design yet.",
    "The specification documents for Orders and Refunds are missing.",
  ]);
  assert.equal(rows[0].source, null, "a grouped row carries no single source");
  assert.deepEqual({ ...rows[1].source }, { file: "docs/design/index.md", line: 3 }, "a single-diagnostic row keeps its location");
  assert.equal(rows[2].source, null, "a grouped row carries no single source");
  const blockers = snapshot.diagnostics.map((diagnostic) => ({
    kind: diagnostic.code === "missing_service_doc" ? "missing_specification" : "diagnostic",
    target_key: diagnostic.target_key, message: diagnostic.message,
  }));
  const plain = (row) => ({ fact: row.fact, source: row.source === null ? null : { ...row.source } });
  assert.deepEqual([...designCheckLines(blockers, snapshot).lines.map(plain)], [...rows.map(plain)],
    "the pane shows the same rows, with the same locations, as the card for the same diagnostics");
});

test("design checks card shows above every tab, not only All flows", async () => {
  const snapshot = {
    flows: [], services_views: [], system_context_views: [], proposal_view_key: undefined,
    service_contracts: [{
      service_key: "orders", title: "Orders", container_key: "orders-container",
      publishes: [], subscribes: [], dispatches: [], processes: [], clients: [], agents: [], agent_tools: [],
      types: [], transports: [], owned_state: [], area_keys: [],
      methods: [{ name: "authorize", exposure_key: "authorize-http", kind: "http", description: "Authorize an order" }],
    }],
    pulse_streams: [], pulse_pools: [], changes: [], compared_with: "none",
    areas: [], decisions: [], model_json: "{}",
    design_docs: { files: [], source_files: {}, markdown_files: {} },
    repository_documents: undefined,
    diagnostics: [{ code: "missing_service_doc", target_key: "orders", file: "docs/design/orders.md", message: "service orders has no specification file at docs/design/orders.md" }],
    refresh_state: "succeeded", stale: false, embedded_design_changes: undefined,
  };
  const props = (position) => ({
    snapshot, request: {}, onRefresh: () => {}, position, subject: undefined, onNavigate: () => {},
  });
  const { rootElement, cleanup, rerender } = await renderInspectComponent(
    "src/features/inspect/inspect-view.tsx", "InspectView", props({ kind: "contracts" }),
  );
  try {
    assert.match(rootElement.textContent, /Design checks/);
    assert.match(rootElement.textContent, /specification document for Orders is missing/);
    assert.match(rootElement.textContent, /The Architect fixes these in your next change\./);
    assert.match(rootElement.textContent, /docs\/design\/orders\.md/);
    assert.doesNotMatch(rootElement.textContent, /has no specification file/,
      "the diagnostic's own message is the Architect's text and never prints");
    await rerender(props({ kind: "source" }));
    assert.match(rootElement.textContent, /Design checks/);
    await rerender(props({ kind: "overview" }));
    assert.match(rootElement.textContent, /Design checks/);
  } finally { await cleanup(); }
});

test("the dependency notice names the update target", async () => {
  const block = { modules: [{ module: "goa.design/goa/v3", resolved_version: "v3.30.0", floor: "v3.37.1" }] };
  const { rootElement, cleanup } = await renderInspectComponent(
    "src/features/project/adoption-panel.tsx", "DependencyUpdate",
    { block, disabled: false, starting: false, error: null, onPrepare: () => {} },
  );
  try {
    assert.match(rootElement.textContent, /goa\.design\/goa\/v3 uses v3\.30\.0\. Highbay prepares an update to v3\.37\.1\./);
    assert.match(rootElement.textContent, /separate agent with the Architect settings from Models/);
    assert.match(rootElement.textContent, /Prepare dependency update/);
  } finally { await cleanup(); }
});

test("the typed dependency notice explains a failed check on source and contracts", async () => {
  const snapshot = {
    flows: [], services_views: [], system_context_views: [], proposal_view_key: undefined,
    service_contracts: [{
      service_key: "orders", title: "Orders", container_key: "orders-container",
      publishes: [], subscribes: [], dispatches: [], processes: [], clients: [], agents: [], agent_tools: [],
      types: [], transports: [], owned_state: [], area_keys: [],
      methods: [{ name: "authorize", exposure_key: "authorize-http", kind: "http", description: "Authorize an order" }],
    }],
    pulse_streams: [], pulse_pools: [], changes: [], compared_with: "none",
    design_docs: { files: [], source_files: {}, markdown_files: {} },
    repository_documents: undefined, diagnostics: [],
    refresh_state: "failed", stale: false, embedded_design_changes: undefined,
  };
  const dependencyBlock = { modules: [{ module: "goa.design/goa/v3", resolved_version: "v3.35.2", floor: "v3.37.1" }] };
  const props = (position, block) => ({
    snapshot: { ...snapshot, dependency_floor_block: block },
    request: {}, onRefresh: () => {}, position, subject: undefined, onNavigate: () => {},
    designNotices: block === undefined ? undefined : "Update design dependencies",
  });
  const { rootElement, cleanup, rerender } = await renderInspectComponent(
    "src/features/inspect/inspect-view.tsx", "InspectView", props({ kind: "source" }),
  );
  try {
    assert.match(rootElement.textContent, /This design could not be evaluated\./);
    for (const kind of ["source", "contracts"]) {
      await rerender(props({ kind }, dependencyBlock));
      assert.match(rootElement.textContent, /Update design dependencies/);
      assert.doesNotMatch(rootElement.textContent, /This design could not be evaluated\./);
    }
  } finally { await cleanup(); }
});

test("authored design links focus and highlight compatible headings", async () => {
  const file = "docs/design/pickup.md";
  const snapshot = {
    change_id: "library", request_revision: "1".repeat(64), subject_kind: "proposal",
    flows: [], service_contracts: [], system_context_views: [],
    design_docs: { files: [file], source_files: {}, decision_docs: {}, service_docs: {},
      markdown_files: { [file]: "# Pickup\n\n## Retries / recovery\n\nFirst procedure.\n\n## Retries / recovery\n\nSecond procedure." } },
  };
  const props = (section) => ({
    snapshot, position: { kind: "document", file, section }, address: inspectAddress,
    request: {}, onNavigate: noopNavigate, onRefresh: () => {},
  });
  const { rootElement, cleanup, rerender } = await renderInspectComponent(
    "src/features/inspect/design-document.tsx", "DesignDocument", props(),
  );
  try {
    const doc = rootElement.ownerDocument;
    doc.defaultView.HTMLElement.prototype.scrollIntoView = () => {};
    for (const [fragment, resolved] of [
      ["retries--recovery", "retries-recovery"], ["retries--recovery-1", "retries-recovery-1"],
    ]) {
      await rerender(props(fragment));
      const id = `design-section-${resolved}`;
      assert.equal(doc.activeElement.id, id, doc.activeElement.textContent);
      assert.deepEqual([...rootElement.querySelectorAll("[data-jump-highlight]")].map((element) => element.id), [id]);
      assert.doesNotMatch(rootElement.textContent, /linked section is missing/);
    }
    await rerender(props("old-retries"));
    assert.match(doc.activeElement.textContent, /linked section is missing/);
    assert.ok(rootElement.querySelector("[data-jump-highlight]") === null, "a missing section leaves no previous jump highlight");
  } finally { await cleanup(); }
});

test("Back restores a repository link when its proposal becomes an earlier version", () => {
  const { JSDOM } = createRequire(import.meta.url)("jsdom");
  const { window } = new JSDOM(`<main data-document-reading-file="docs/design/pickup.md" style="overflow-y:auto">
    <a data-document-link href="/views?change=library&revision=one&view=document&file=README.md&repository-document=first">Pickup</a>
  </main>`, { url: "http://localhost/views?change=library&revision=one&view=document" });
  try {
    const { document } = window;
    Object.defineProperty(document, "scrollingElement", { value: document.documentElement });
    const { documentReadingPlace, restoreDocumentReadingPlace, setDocumentReadingReturn } = bundleForTest(
      "src/ui/document-reading-place.ts",
      { window, document, HTMLAnchorElement: window.HTMLAnchorElement, getComputedStyle: window.getComputedStyle },
    );
    const region = document.querySelector("main");
    const link = region.querySelector("a");
    link.focus();
    region.scrollTop = 140;
    const state = { documentReadingPlace: documentReadingPlace(link.href) };
    link.blur();
    region.scrollTop = 0;
    link.href = "/views?change=library&revision=one&version=saved&view=document&file=README.md&repository-document=first";
    setDocumentReadingReturn(state);
    assert.equal(restoreDocumentReadingPlace(region), true);
    assert.ok(document.activeElement === link, "Back restores focus to the repository link");
    assert.equal(region.scrollTop, 140);
  } finally { window.close(); }
});

test("an open repository reference requires a deliberate reopen when its saved baseline changes", async () => {
  const first = "1".repeat(40);
  const second = "2".repeat(40);
  const revision = "3".repeat(64);
  const change = "change-queue";
  const doc = "docs/queue.md";
  const other = "docs/other.md";
  let late;
  let lateSignal;
  let opened;
  const reads = [];
  const request = (_name, input, signal) => {
    reads.push(input);
    if (input.path === other) {
      lateSignal = signal;
      return new Promise((resolve) => { late = resolve; });
    }
    const markdown = input.expected_commit === first ? "# Earlier queue instructions" : "# Updated queue instructions";
    return Promise.resolve({ ok: true, result: { markdown } });
  };
  const props = (baseline, shown, file = doc) => ({
    snapshot: {
      change_id: change, request_revision: revision, subject_kind: "proposal", repository_document_commit: baseline,
      flows: [], service_contracts: [], system_context_views: [],
      design_docs: { files: [], markdown_files: {}, source_files: {}, decision_docs: {}, service_docs: {} },
    },
    position: { kind: "document", file, repositoryCommit: shown },
    address: (design) => ({ kind: "change", id: change, proposal: { revision, saved: true, design } }),
    request, onNavigate: (address) => { opened = address; }, onRefresh: () => {},
  });
  const { rootElement, cleanup, rerender } = await renderInspectComponent(
    "src/features/inspect/design-document.tsx", "DesignDocument", props(first, first),
  );
  try {
    assert.match(rootElement.textContent, /Earlier queue instructions/);
    await rerender(props(second, first));
    assert.doesNotMatch(rootElement.textContent, /Earlier queue instructions/);
    assert.equal(reads.length, 1, "a new baseline cannot replace the opened document automatically");
    assert.match(rootElement.querySelector(".doc-paper [role=status]")?.textContent ?? "", /different version of the repository/);
    const recovery = rootElement.querySelector(".doc-paper [role=status] a");
    assert.equal(recovery?.textContent, "Reopen document");
    recovery.click();
    assert.equal(opened.proposal.revision, revision);
    assert.equal(opened.proposal.design.repositoryCommit, second);
    await rerender(props(second, second));
    assert.match(rootElement.textContent, /Updated queue instructions/);

    await rerender(props(second, second, other));
    assert.equal(lateSignal.aborted, false);
    await rerender(props(first, second, other));
    assert.equal(lateSignal.aborted, true);
    late({ ok: true, result: { markdown: "# Arrived too late" } });
    await rerender(props(first, second, other));
    assert.doesNotMatch(rootElement.textContent, /Arrived too late/);
  } finally { await cleanup(); }
});

test("design check person text states the missing fact for every code", () => {
  const { designCheckLeadLine, designCheckPersonText } = bundleForTest("src/domain/design-path.ts");
  assert.equal(typeof designCheckPersonText, "function", "design-path exports the person-text writer");
  assert.equal(designCheckLeadLine("current_design"), "The Architect fixes these in your next change.");
  assert.equal(designCheckLeadLine("agreement"), "The Architect fixes these before you can agree.");
  const snapshot = {
    service_contracts: [{ service_key: "orders", title: "Orders" }],
    diagnostics: [],
  };
  const text = (diagnostic) => designCheckPersonText(diagnostic, snapshot);
  assert.equal(text({ code: "client_package_name", client_package: { system_names: ["Payments Gateway"], calling_services: [] }, message: "raw" }),
    "The client package for Payments Gateway isn't named yet.");
  assert.equal(text({ code: "client_package_name", client_package: { system_names: ["A", "B"], calling_services: [] }, message: "raw" }),
    "The client packages for A and B aren't named yet.");
  assert.equal(text({ code: "client_package_name", client_package: { system_names: ["A", "B", "C"], calling_services: [] }, message: "raw" }),
    "The client packages for A, B and C aren't named yet.");
  assert.equal(text({ code: "client_package_name", message: "raw" }),
    "A client package isn't named yet.");
  assert.equal(text({ code: "service_location", target_key: "orders", message: "raw" }),
    "Where Orders runs isn't confirmed.");
  assert.equal(text({ code: "service_location", target_key: "gone", message: "raw" }),
    "Where this service runs isn't confirmed.");
  assert.equal(text({ code: "missing_service_doc", target_key: "index", message: "raw" }),
    "The design overview document is missing.");
  assert.equal(text({ code: "missing_service_doc", target_key: "orders", message: "raw" }),
    "The specification document for Orders is missing.");
  assert.equal(text({ code: "missing_service_doc", target_key: "gone", message: "raw" }),
    "A specification document is missing.");
  assert.equal(text({ code: "missing_doc_anchor", target_key: "@service:orders", message: "raw" }),
    "A design document links to a section of Orders that doesn't exist yet.");
  assert.equal(text({ code: "missing_doc_anchor", target_key: "@service:payments", message: "raw" }),
    "A design document links to something that isn't in the design yet.");
  assert.equal(text({ code: "missing_doc_anchor", target_key: "@method:orders.authorize", message: "raw" }),
    "A design document links to something that isn't in the design yet.");
  assert.equal(text({ code: "some_future_code", message: "raw" }),
    "This design has a check that needs attention.");
  assert.equal(text({ code: "compile_error", message: "raw" }),
    "The design's Goa source doesn't compile.");
  for (const line of [
    text({ code: "missing_doc_anchor", target_key: "@service:payments", message: "x references @service:payments, not declared in the evaluated design" }),
    text({ code: "some_future_code", message: "raw evaluated text" }),
  ]) {
    assert.doesNotMatch(line, /@|evaluated/, "person text carries no anchor syntax or evaluator wording");
  }
});

test("checks pane lines group by check, lead once, evaluation state alone", () => {
  const { designCheckLines, evaluationFailureRow } = bundleForTest("src/domain/design-path.ts");
  assert.equal(typeof designCheckLines, "function", "design-path exports the pane lines writer");
  const snapshot = {
    service_contracts: [
      { service_key: "orders", title: "Orders" },
      { service_key: "refunds", title: "Refunds" },
      { service_key: "settlements", title: "Settlements" },
    ],
    diagnostics: [
      { code: "client_package_name", target_key: "orders", client_package: { system_names: ["Payments"], calling_services: [] }, message: "RAW NAMING" },
      { code: "missing_service_doc", target_key: "orders", message: "RAW DOC" },
      { code: "missing_doc_anchor", target_key: "@service:orders", message: "RAW ANCHOR" },
      { code: "service_location", target_key: "orders", message: "RAW LOCATION" },
      { code: "missing_service_doc", target_key: "refunds", message: "RAW DOC 2" },
      { code: "service_location", target_key: "refunds", message: "RAW LOCATION 2" },
      { code: "service_location", target_key: "settlements", message: "RAW LOCATION 3" },
    ],
  };
  const blockers = [
    { kind: "diagnostic", target_key: "orders", message: "RAW NAMING" },
    { kind: "missing_specification", target_key: "orders", message: "RAW DOC" },
    { kind: "diagnostic", target_key: "@service:orders", message: "RAW ANCHOR" },
    { kind: "diagnostic", target_key: "orders", message: "RAW LOCATION" },
    { kind: "missing_specification", target_key: "refunds", message: "RAW DOC 2" },
    { kind: "diagnostic", target_key: "refunds", message: "RAW LOCATION 2" },
    { kind: "diagnostic", target_key: "settlements", message: "RAW LOCATION 3" },
    { kind: "missing_flow_or_example", message: "system design modifies no finished Flow relative to the base design; add or update a Studio Flow" },
    { kind: "defect", target_key: "rev-1", message: "The Architect must repair it." },
    { kind: "diagnostic", target_key: "orphan", message: "RAW ORPHAN" },
  ];
  const checks = designCheckLines(blockers, snapshot);
  assert.equal(checks.lead, "The Architect fixes these before you can agree.");
  assert.deepEqual([...checks.lines.map((row) => row.fact)], [
    "The client package for Payments isn't named yet.",
    "The specification documents for Orders and Refunds are missing.",
    "A design document links to a section of Orders that doesn't exist yet.",
    "Where Orders, Refunds and Settlements run isn't confirmed.",
    "No finished flow covers this change yet.",
    "The Architect must repair it.",
    "This design has a check that needs attention.",
  ]);
  for (const { fact: line } of checks.lines) {
    assert.doesNotMatch(line, /RAW|system design|Studio Flow|base design|@|evaluated|is fixing|fixes it in your next change/,
      "no pane line carries server text or an actor claim");
  }
  const failed = designCheckLines([{ kind: "evaluation_failed", message: "system design evaluation failed: compile output" }], snapshot);
  assert.equal(failed.lead, null);
  assert.deepEqual([...failed.lines.map((row) => row.fact)], ["Highbay couldn't check the design. The Architect fixes the problem, then you can confirm it."]);
  const failedRefresh = {
    ...snapshot,
    diagnostics: [{
      code: "refresh_error",
      message: "The committed gen/highbay_imports.json is invalid. Restore the generated inventory and check the design again.",
    }, ...snapshot.diagnostics],
  };
  const refreshRow = evaluationFailureRow(failedRefresh.diagnostics, failedRefresh);
  assert.equal(refreshRow.fact, failedRefresh.diagnostics[0].message);
  const blocked = designCheckLines([{ kind: "evaluation_failed", message: "private tool output" }], failedRefresh);
  assert.equal(blocked.lead, null);
  assert.deepEqual(blocked.lines[0], refreshRow);
  const notRun = designCheckLines([{ kind: "evaluation_not_run", message: "system design has not been evaluated yet; run refresh_story before confirming Agreement" }], snapshot);
  assert.equal(notRun.lead, null);
  assert.deepEqual([...notRun.lines.map((row) => row.fact)], ["Highbay hasn't checked the design yet."]);
  const running = designCheckLines([{ kind: "evaluation_running", message: "system design evaluation is currently running" }], snapshot);
  assert.equal(running.lead, null);
  assert.deepEqual([...running.lines.map((row) => row.fact)], ["Highbay is checking the design…"]);
});

test("a design check location opens its document at the section the view shows for that line", () => {
  const { sectionAtLine } = bundleForTest("src/ui/document-sections.ts");
  const markdown = "Intro line\n\n# Orders\n\nText\n\n## Refunds\n\nMore\n\n## Refunds\n\nAgain\n";
  assert.equal(sectionAtLine(markdown, 1), undefined, "a line before the first heading opens the document itself");
  assert.equal(sectionAtLine(markdown, 5), "orders");
  assert.equal(sectionAtLine(markdown, 9), "refunds");
  assert.equal(sectionAtLine(markdown, 13), "refunds-1", "a repeated heading takes the view's numeric suffix");
  assert.equal(sectionAtLine(markdown, 99), undefined, "a line past the end names no section");
  const generated = "# Orders\n\n<!-- highbay:generated -->\n## Flows\n<!-- /highbay:generated -->\n\nText\n";
  assert.equal(sectionAtLine(generated, 7), undefined, "generated blocks can render other headings, so no section is named");

  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const React = uiRequire("react");
  const { renderToStaticMarkup } = uiRequire("react-dom/server");
  const { DesignCheckLocation } = bundleForTest("src/ui/design-check-location.tsx");
  const snapshot = { design_docs: { markdown_files: { "docs/design/orders.md": markdown } } };
  const address = (position) => ({ kind: "change", id: "c1", proposal: { revision: "r1", design: position } });
  const render = (file, line) => renderToStaticMarkup(React.createElement(DesignCheckLocation,
    { file, line, snapshot, address, onNavigate: () => {} }));
  const linked = render("docs/design/orders.md", 13);
  assert.match(linked, /<a [^>]*>docs\/design\/orders\.md<\/a>, line 13\)/, linked);
  assert.match(linked, /section=refunds-1/, "the link lands on the section that holds the line, in the same revision");
  assert.equal(render("docs/design/missing.md", 3), " (docs/design/missing.md, line 3)",
    "a file this design does not hold stays plain text");

  // The document view shows the person's unsent or sent edit in place of the
  // checked text. An added heading renumbers the repeated sections, so the
  // link then opens the document at its top instead of another section.
  const file = "docs/design/orders.md";
  const edited = "## Refunds\n\nNew first\n\n" + markdown;
  const showing = (shown) => ({
    read: (_file, checked) => ({ markdown: shown ?? checked, write: () => {}, finish: () => {} }),
    actions: () => null, feedback: () => null, pending: () => false, disabled: false,
  });
  const renderShowing = (edits) => renderToStaticMarkup(React.createElement(DesignCheckLocation,
    { file, line: 13, snapshot, edits, address, onNavigate: () => {} }));
  assert.match(renderShowing(showing(undefined)), /section=refunds-1/, "a shown text equal to the checked text keeps the section");
  const movedLink = renderShowing(showing(edited));
  assert.match(movedLink, /<a [^>]*>docs\/design\/orders\.md<\/a>, line 13\)/, movedLink);
  assert.doesNotMatch(movedLink, /section=/, "an edit shown in place of the checked text opens the document at its top");

  // The destination itself: the document view puts the linked id on the
  // heading whose section holds line 13 of the checked text, and the same id
  // names another section once the edit is shown.
  const documentBuild = buildSync({
    entryPoints: [path.join(dirname, "src/features/inspect/design-document.tsx")],
    bundle: true, format: "cjs", platform: "node", write: false,
    external: ["react", "react/jsx-runtime", "react-dom", "radix-ui", "@radix-ui/*", "@xterm/*", "@goadesign/model-viewer"],
  });
  const documentModule = { exports: {} };
  vm.runInNewContext(documentBuild.outputFiles[0].text, {
    module: documentModule, exports: documentModule.exports, URL, URLSearchParams, Intl, TextEncoder,
    navigator: { platform: "MacIntel" },
    require: (name) => name === "@goadesign/model-viewer" ? { ModelViewer: () => null } : uiRequire(name),
  });
  const { DesignDocument } = documentModule.exports;
  const documentSnapshot = {
    subject_kind: "proposal", flows: [], system_context_views: [], diagnostics: [],
    service_contracts: [], pulse_streams: [], pulse_pools: [],
    design_docs: {
      files: [file], has_modular_index: false, markdown_files: { [file]: markdown },
      decision_docs: {}, service_docs: {}, source_files: {}, refs: [],
    },
  };
  const sectionShown = (editing, section) => {
    const html = renderToStaticMarkup(React.createElement(DesignDocument, {
      snapshot: documentSnapshot, position: { kind: "document", file, section }, address, onNavigate: () => {},
      editing, request: async () => ({ ok: false, status: 500, message: "" }), onRefresh: () => {},
    }));
    const start = html.indexOf(`id="design-section-${section}"`);
    assert.notEqual(start, -1, html);
    const next = html.indexOf('id="design-section-', start + 1);
    return html.slice(start, next === -1 ? undefined : next);
  };
  assert.match(sectionShown(undefined, "refunds-1"), /Again/, "the linked section holds the checked line");
  assert.doesNotMatch(sectionShown(showing(edited), "refunds-1"), /Again/,
    "in the edited text the same id names another section, which is why the link drops it");
});

test("repository Markdown fragments open the exact rendered heading or a unique compatible anchor", () => {
  const { headingIDs, resolveDocumentSection } = bundleForTest("src/ui/document-sections.ts");
  const nextID = headingIDs();
  const headings = ["Publish & verify", "Retries / recovery", "Publish & verify", "HTTP 202", "Publish---verify"]
    .map((label) => ({ id: nextID(label), label }));
  assert.deepEqual(headings.map(({ id }) => id), [
    "publish-verify", "retries-recovery", "publish-verify-1", "http-202", "publish---verify",
  ]);

  for (const [fragment, expected] of [
    ["publish-verify", "publish-verify"],
    ["retries--recovery", "retries-recovery"],
    ["publish--verify", "publish-verify"],
    ["publish--verify-1", "publish-verify-1"],
    ["publish---verify", "publish---verify"],
    ["http-202", "http-202"],
    ["http", undefined],
    ["http-2", undefined],
    ["publish--verify-2", undefined],
    ["retries-recover", undefined],
  ]) {
    assert.equal(resolveDocumentSection(headings, fragment), expected, fragment);
  }

  const collisionID = headingIDs();
  const collision = ["Publish & verify", "Publish--verify", "Publish & verify"]
    .map((label) => ({ id: collisionID(label), label }));
  assert.equal(resolveDocumentSection(collision, "publish--verify"), "publish--verify",
    "an exact rendered ID wins when it also names a compatible anchor on another heading");
  assert.equal(resolveDocumentSection(collision, "publish--verify-1"), "publish--verify",
    "a compatible suffix follows the document order of headings that produce the same anchor");
  assert.equal(resolveDocumentSection(collision, "publish--verify-2"), "publish-verify-1");
});

test("Check again on a blocked commit says so once its own read still finds the blocker", async () => {
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const React = uiRequire("react");
  const ReactDOM = uiRequire("react-dom");
  const { createRoot } = uiRequire("react-dom/client");
  const { JSDOM } = uiRequire("jsdom");
  const dom = new JSDOM("<!doctype html><html><body><div id='root'></div></body></html>", { url: "http://localhost/" });
  const built = buildSync({
    entryPoints: [path.join(dirname, "src/features/project/adoption-panel.tsx")],
    bundle: true, format: "cjs", platform: "node", write: false,
    external: ["react", "react/jsx-runtime", "react-dom", "radix-ui", "@radix-ui/*", "@xterm/*"],
  });
  const panelModule = { exports: {} };
  vm.runInNewContext(built.outputFiles[0].text, {
    module: panelModule, exports: panelModule.exports, URL, URLSearchParams, Intl, TextEncoder,
    navigator: { platform: "MacIntel" }, window: dom.window, document: dom.window.document,
    require: (name) => uiRequire(name),
  });
  const globals = ["window", "document", "HTMLElement", "Element", "Node"];
  const previous = Object.fromEntries(globals.map((name) => [name, globalThis[name]]));
  Object.assign(globalThis, Object.fromEntries(globals.map((name) => [name, name === "window" ? dom.window : dom.window[name]])));
  try {
    const root = createRoot(dom.window.document.getElementById("root"));
    // Each Check again read stays open until the test settles it.
    const reads = [];
    // Each workspace read returns a new adoption object, as a refresh does.
    const read = (commit = "1".repeat(40)) => ({
      repository: {
        class: "go", source: "committed_tree", commit, dirty: false, module_path: "example.com/orders",
        main_packages: [],
        findings: [{ code: "go_work_present", severity: "blocker", title: "Committed Go workspace file present", detail: "Found go.work.", files: noFindingFiles }],
      },
      next_action: "resolve_findings",
    });
    const show = (adoption) => ReactDOM.flushSync(() => root.render(React.createElement(panelModule.exports.AdoptionPanel, {
      adoption, disabled: false, startingBaseline: false, baselineError: null,
      onRunBaseline: () => {}, onOpenOutput: () => {}, onOpenBaselineOutput: () => {}, onStartRepair: () => {},
      renderFindingFiles: () => null,
      onRefresh: () => new Promise((resolve) => { reads.push(resolve); }),
    })));
    // settle answers one read and waits for React to apply the panel's update.
    const settle = async (index, shown) => {
      reads[index](shown);
      for (let tries = 0; tries < 50 && button().textContent === "Checking…"; tries++) {
        await new Promise((resolve) => setTimeout(resolve, 10));
      }
    };
    const button = () => Array.from(dom.window.document.querySelectorAll("button"))
      .find((item) => ["Check again", "Checking…"].includes(item.textContent));
    const status = () => dom.window.document.querySelector('[role="status"]')?.textContent;
    const shown = read();
    show(shown);
    assert.equal(status(), "", "the status region is in place and silent before any check");
    ReactDOM.flushSync(() => button().click());
    assert.equal(reads.length, 1, "Check again reads the repository again");
    assert.equal(button().textContent, "Checking…");
    assert.equal(button().disabled, true, "one check at a time");
    show(read());
    assert.equal(status(), "", "a refresh that lands while the check runs does not answer it");
    await settle(0, true);
    assert.equal(button().textContent, "Check again");
    assert.equal(status(), "Commit 1111111 still has this problem.");
    show(read());
    assert.equal(status(), "Commit 1111111 still has this problem.", "a later scan of the same blocked commit keeps the answer");
    show(read("2".repeat(40)));
    assert.equal(status(), "", "the answer was about commit 1111111, not a newer commit a later scan found");
    show(read());

    // A read that was replaced or failed answers nothing.
    ReactDOM.flushSync(() => button().click());
    await settle(1, false);
    show(read());
    assert.equal(button().textContent, "Check again");
    assert.equal(status(), "", "a check whose read was not shown says nothing");

    ReactDOM.flushSync(() => root.unmount());
  } finally {
    Object.assign(globalThis, previous);
  }
});

test("repository finding paths page from the selected finding and offer a recheck when it changes", async () => {
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const React = uiRequire("react");
  const { createRoot } = uiRequire("react-dom/client");
  const { JSDOM } = uiRequire("jsdom");
  const dom = new JSDOM("<!doctype html><html><body><div id='root'></div></body></html>");
  const built = buildSync({
    entryPoints: [path.join(dirname, "src/features/project/repository-finding-files.tsx")],
    bundle: true, format: "cjs", platform: "node", write: false,
    external: ["react", "react/jsx-runtime", "react-dom", "radix-ui", "@radix-ui/*", "@xterm/*"],
  });
  const view = { exports: {} };
  vm.runInNewContext(built.outputFiles[0].text, {
    module: view, exports: view.exports, AbortController, URL, URLSearchParams, Intl, TextEncoder,
    window: dom.window, document: dom.window.document, require: uiRequire,
  });
  const globals = { window: dom.window, document: dom.window.document, IS_REACT_ACT_ENVIRONMENT: true };
  const previous = Object.fromEntries(Object.keys(globals).map((name) => [name, globalThis[name]]));
  Object.assign(globalThis, globals);
  const root = createRoot(dom.window.document.getElementById("root"));
  try {
    const paths = Array.from({ length: 82 }, (_, index) => `gen/orders/hand-${String(index).padStart(2, "0")}.go`);
    const entries = paths.map((path) => ({ path, regular: true }));
    const requests = [];
    const opened = [];
    let rechecked = false;
    const props = {
      files: { selection: "warn-gen", preview: entries.slice(0, 5), total: paths.length },
      selected: paths[0],
      disabled: false,
      request: async (operation, payload) => {
        requests.push({ operation, ...payload });
        if (payload.cursor === undefined) {
          return { ok: true, result: { files: entries.slice(0, 40), total: paths.length, next_cursor: "page-two" } };
        }
        if (payload.cursor === "page-two") {
          return { ok: true, result: { files: entries.slice(40, 80), total: paths.length, next_cursor: "page-three" } };
        }
        return { ok: false, status: 409, message: "stale selection" };
      },
      onOpen: (selection) => opened.push(selection),
      onRecheck: () => { rechecked = true; },
    };
    await React.act(async () => root.render(React.createElement(view.exports.RepositoryFindingFiles, props)));
    const fileRows = () => Array.from(dom.window.document.querySelectorAll(".adoption-file-list button"));
    const more = () => dom.window.document.querySelector(".adoption-actions button");
    const first = fileRows()[0];
    assert.deepEqual(fileRows().map((row) => row.textContent), paths.slice(0, 5));
    assert.equal(requests.length, 0, "Discover only loads the file preview until the owner asks for more");
    first.click();
    assert.deepEqual(opened.map(({ selection, path }) => ({ selection, path })), [{ selection: "warn-gen", path: paths[0] }]);
    await React.act(async () => more().click());
    assert.deepEqual(fileRows().map((row) => row.textContent), paths.slice(0, 40));
    assert.equal(fileRows()[0], first, "the same file row survives when the first page replaces the preview");
    await React.act(async () => more().click());
    assert.deepEqual(fileRows().map((row) => row.textContent), paths.slice(0, 80));
    await React.act(async () => more().click());
    assert.deepEqual(requests, [
      { operation: "list_repository_finding_files", selection: "warn-gen", cursor: undefined },
      { operation: "list_repository_finding_files", selection: "warn-gen", cursor: "page-two" },
      { operation: "list_repository_finding_files", selection: "warn-gen", cursor: "page-three" },
    ]);
    assert.match(dom.window.document.querySelector('[role="alert"]').textContent, /The repository changed/);
    assert.ok(fileRows().every((row) => row.disabled));
    assert.equal(more().textContent, "Check again");
    more().click();
    assert.equal(rechecked, true);
  } finally {
    await React.act(async () => root.unmount());
    Object.assign(globalThis, previous);
    dom.window.close();
  }
});

test("file path labels keep look-alike names apart in every Build and Discover list", async () => {
  const entry = `
    export { displayFilePath } from "./src/domain/file-paths.ts";
    export { RepositoryFindingFiles, RepositoryFindingFilePane } from "./src/features/project/repository-finding-files.tsx";
    export { ServiceImportFiles } from "./src/features/project/service-import-files.tsx";
    export { BaselineTestSourceView } from "./src/features/project/baseline-test-source.tsx";
    export { BuildView } from "./src/features/build/build-view.tsx";
    export { BuildDetailPane } from "./src/features/build/build-detail.tsx";
    export { ServiceStartupReviewCard } from "./src/features/build/service-startup-review.tsx";
    export { WorkingCopyFilesPane } from "./src/features/build/working-copy-files.tsx";
  `;
  const built = buildSync({
    stdin: { contents: entry, resolveDir: dirname, loader: "tsx", sourcefile: "file-path-labels-test.tsx" },
    bundle: true, format: "cjs", platform: "node", write: false,
    external: ["react", "react/jsx-runtime", "react-dom", "radix-ui", "@radix-ui/*", "@xterm/*", "@goadesign/model-viewer"],
  });
  const uiRequire = createRequire(path.join(dirname, "package.json"));
  const React = uiRequire("react");
  const { createRoot } = uiRequire("react-dom/client");
  const { renderToStaticMarkup } = uiRequire("react-dom/server");
  const { JSDOM } = uiRequire("jsdom");
  const dom = new JSDOM("<!doctype html><html><body><div id='root'></div></body></html>");
  // The server renderer cannot place portals; Build's overlays render in place here.
  const testRequire = (id) => {
    if (id === "react-dom") return { ...uiRequire("react-dom"), createPortal: (node) => node };
    if (id === "@goadesign/model-viewer") return { ModelViewer: () => null };
    if (id === "@xterm/xterm") return { Terminal: class {} };
    if (id === "@xterm/addon-fit") return { FitAddon: class {} };
    return uiRequire(id);
  };
  const view = { exports: {} };
  vm.runInNewContext(built.outputFiles[0].text, {
    module: view, exports: view.exports, require: testRequire, console, AbortController, URL, URLSearchParams, Intl,
    TextEncoder, window: dom.window, document: dom.window.document,
    HTMLElement: dom.window.HTMLElement, Element: dom.window.Element, Node: dom.window.Node,
  });
  const labels = view.exports;

  // The server's working-copy labels read the same cases (builder_copy_files_test.go).
  const { cases } = JSON.parse(fs.readFileSync(path.join(dirname, "testing/file_path_labels.json"), "utf8"));
  for (const { path: name, label } of cases) {
    assert.equal(labels.displayFilePath(name), label, JSON.stringify(name));
    assert.deepEqual(label.split("/"), name.split("/").map(labels.displayFilePath), `${JSON.stringify(name)} splits like its label`);
  }
  const labelOf = Object.fromEntries(cases.map((item) => [item.path, item.label]));
  const [plain, trailing, edge] = ["internal/a.go", "internal/a.go ", "internal /a.go"];
  const [plainLabel, trailingLabel] = [labelOf[plain], labelOf[trailing]];
  const texts = (root, selector) => Array.from(root.querySelectorAll(selector), (node) => node.textContent);

  // Build: the last check's files, a service's conflicts, and startup sources.
  const buildHtml = renderToStaticMarkup(React.createElement(labels.BuildView, {
    heading: "Building", phase: "implementing", preparationSteps: [], services: [], included: [], waiting: [],
    proposals: [], busy: false, onNavigate: () => {},
    copyReviews: {
      requests: [{ review: { id: "review-1", path_count: 2, paths: [plain, trailing] }, title: "Check the copy", handle: "builder" }],
      filePane: null, openFiles: () => {}, recheck: () => {},
    },
  }));
  const build = JSDOM.fragment(buildHtml);
  assert.deepEqual(texts(build, '[aria-label="Files from the last check"] button'), [plainLabel, trailingLabel]);
  const conflicts = JSDOM.fragment(renderToStaticMarkup(React.createElement(labels.BuildDetailPane, {
    selectedRow: { kind: "service", key: "service:orders", status: "active", pulse: false }, phase: "implementing",
    services: [{ id: "orders", title: "Orders", detail: "Building", checked: false, active: true, conflicts: [plain, trailing] }],
  })));
  assert.deepEqual(texts(conflicts, '[aria-label="Conflicting files"] code'), [plainLabel, trailingLabel]);

  const launch = (file) => ({
    env: { ORDERS_TOKEN: [{ source: { kind: "development_env", value: "ORDERS_TOKEN" } }] }, args: [], listeners: ["http"],
    readiness: { listener: "http", check: { kind: "http", value: "/healthz" } },
    sources: [{ file, section: "run" }, { file: edge, section: "env" }],
  });
  const proposal = (file) => ({
    version: "v-" + file.length, target_id: "target", source_commit: "a".repeat(40),
    commands: { orders: "cmd/orders" }, development_sources: { [edge]: ["ORDERS_TOKEN"] },
    source_revisions: { [edge]: "r1", [file]: "r2" },
    setup: { services: { orders: launch(file) }, dependencies: {} },
  });
  const globals = { window: dom.window, document: dom.window.document, IS_REACT_ACT_ENVIRONMENT: true };
  const previous = Object.fromEntries(Object.keys(globals).map((name) => [name, globalThis[name]]));
  Object.assign(globalThis, globals);
  const root = createRoot(dom.window.document.getElementById("root"));
  const document = dom.window.document;
  try {
    await React.act(async () => root.render(React.createElement(labels.ServiceStartupReviewCard, {
      review: { state: "first_review", proposal: proposal(trailing) }, busy: false,
    })));
    assert.equal(document.querySelector(".startup-resource-source").textContent,
      `From ${trailingLabel} and ${labelOf[edge]}`);
    await React.act(async () => document.querySelector("[data-startup-resource]").click());
    assert.deepEqual(texts(document, ".startup-field-source code"), [labelOf[edge]], "the file naming the variable");
    assert.deepEqual(texts(document, ".startup-resource-details > dd:last-of-type code"), [trailingLabel], "Sources");

    // Build's working copy: rows show the server's label once, and a last-check
    // path, which is the exact printable path, is escaped in the browser.
    const [tab, slash] = ["internal/a\tb.go", String.raw`internal/a\tb.go`];
    const copyRequest = async (operation, payload) => operation === "list_build_working_copy_files"
      ? { ok: true, result: { revision: "e".repeat(64), total: 2, last_check_matches: [{ name: trailing, key: "trailing" }],
        files: [tab, slash].map((name) => ({ key: name, name: labelOf[name], index_status: "?", worktree_status: "?" })) } }
      : { ok: true, result: { head: "f".repeat(40), current: { type: "text", value: "package a\n" },
        file: { key: payload.file, name: labelOf[trailing], index_status: "?", worktree_status: "?" },
        staged: { content: { type: "unchanged", value: {} } }, unstaged: { content: { type: "unchanged", value: {} } } } };
    await React.act(async () => root.render(React.createElement(labels.WorkingCopyFilesPane, {
      review: { target_id: "target", review_id: "review", lastCheckPath: trailing }, request: copyRequest, onClose: () => {},
    })));
    assert.equal(document.querySelector(".build-copy-file-detail h3").textContent, trailingLabel);
    assert.deepEqual(texts(document, ".build-copy-directory code"), ["internal/"]);
    assert.deepEqual(texts(document, ".build-copy-file-row code"), [tab, slash].map((name) => labelOf[name].slice("internal/".length)));
    assert.deepEqual(Array.from(document.querySelectorAll(".build-copy-file-row button"), (row) => row.getAttribute("aria-label")),
      [tab, slash].map((name) => "Open " + labelOf[name]));
    await React.act(async () => root.render(React.createElement(labels.WorkingCopyFilesPane, {
      review: { target_id: "target", review_id: "review", lastCheckPath: edge }, request: copyRequest, onClose: () => {},
    })));
    assert.equal(document.querySelector(".build-copy-missing-match code").textContent, labelOf[edge]);

    // Discover: a finding's files, the refused imports, and the starting test source.
    await React.act(async () => root.render(React.createElement(React.Fragment, null,
      React.createElement(labels.RepositoryFindingFiles, {
        files: { selection: "warn-gen", preview: [{ path: trailing, regular: true }, { path: edge, regular: false }], total: 2 },
        selected: undefined, disabled: false, request: async () => ({ ok: false, status: 503, message: "unused" }),
        onOpen: () => {}, onRecheck: () => {},
      }),
      React.createElement(labels.RepositoryFindingFilePane, {
        read: { selected: { selection: "warn-gen", path: trailing }, status: "ready",
          file: { path: trailing, version: { type: "committed", value: "b".repeat(40) }, content: { type: "text", value: "package a\n" } } },
        disabled: false, onClose: () => {}, onRetry: () => {}, onRecheck: () => {},
      }),
    )));
    assert.deepEqual(texts(document, ".adoption-file-list code"), [trailingLabel, labelOf[edge]]);
    assert.equal(document.querySelector(".dp-head h2")?.textContent, trailingLabel);
    assert.equal(document.querySelector(".source-code").getAttribute("aria-label"), trailingLabel);

    await React.act(async () => root.render(React.createElement(labels.ServiceImportFiles, {
      opID: "op-1", commit: "c".repeat(40), selected: trailing, disabled: false,
      summary: [{ policy: "Services import only their own packages", file: plain, count: 1, detail: "" },
        { policy: "Generated code stays generated", file: trailing, count: 1, detail: "" }],
      request: async (operation) => operation === "get_service_import_file"
        ? { ok: true, result: { op_id: "op-1", commit: "c".repeat(40), path: trailing, findings: [],
          content: { type: "source", value: { text: "package a\n", refused_lines: [] } } } }
        : { ok: true, result: { groups: [] } },
      onOpen: () => {}, onClose: () => {},
    })));
    assert.deepEqual(texts(document, ".adoption-file-list code"), [plainLabel, trailingLabel]);
    assert.equal(document.querySelector(".dp-head h2")?.textContent, trailingLabel);
    assert.equal(document.querySelector(".source-code").getAttribute("aria-label"), trailingLabel);

    await React.act(async () => root.render(React.createElement(labels.BaselineTestSourceView, {
      source: { package: "./internal", test: "TestA", state: "ready",
        result: { commit: "d".repeat(40), files: [{ path: trailing, text: "package a\n", locations: [] }] } },
      onRetry: () => {},
    })));
    assert.equal(document.querySelector(".baseline-source-file h4").textContent, trailingLabel);
    assert.equal(document.querySelector(".source-code").getAttribute("aria-label"), trailingLabel);
  } finally {
    await React.act(async () => root.unmount());
    Object.assign(globalThis, previous);
    dom.window.close();
  }
});

test("the Agents panel docks at the right at one window width", () => {
  // right-slot.ts decides which pane holds the right side from rightDockQuery,
  // and the panel's stylesheets place the panel there. If the widths drifted,
  // a window between them would hide both panes or show both overlapping.
  const slot = fs.readFileSync(path.join(dirname, "src/ui/right-slot.ts"), "utf8");
  const width = Number(slot.match(/rightDockQuery = "\(min-width: (\d+)px\)"/)?.[1]);
  assert.ok(width > 0, "right-slot.ts names the width at which the panel docks at the right");
  for (const sheet of ["dock.css", "activity-panel.css"]) {
    const source = postcss.parse(fs.readFileSync(path.join(dirname, "src/styles", sheet), "utf8"));
    const widths = [];
    source.walkAtRules("media", (rule) => {
      for (const [, value] of rule.params.matchAll(/(\d+)px/g)) {
        if (Number(value) >= 1000) widths.push(Number(value));
      }
    });
    assert.ok(widths.length > 0 && widths.every((value) => value === width),
      `${sheet} places the panel at ${widths.join(", ")} px; right-slot.ts at ${width} px`);
  }
});
