// These tests exercise the failure consumer from both the unmodified generated
// server contract and authored schemas for additional composition cases.
import assert from "node:assert/strict";
import { webcrypto } from "node:crypto";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import vm from "node:vm";
import { fileURLToPath } from "node:url";
import { createRequire } from "node:module";
import { buildSync } from "esbuild";
import { generateTypesModule } from "./build.mjs";
import { checkWorkspaceArchitecture } from "./arch_check.mjs";

const dirname = path.dirname(fileURLToPath(import.meta.url));
const openApiPath = path.resolve(dirname, "../gen/http/openapi3.json");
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
  const openEditor = () => module.exports.keepDocumentDrafts({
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
  current.write("Discard these unsent words.");
  reopened.discard();
  assert.equal(stored.size, 0);
  assert.equal(scheduled.size, 0);

  const fresh = reopened.read(change, file, { from: { kind: "revision", request_revision: "fresh" } }, "Read from the new link.");
  fresh.write("Save this from the new link.");
  tick();
  assert.equal(sent.at(-1).base.from.request_revision, "fresh");
  oldReply({ ok: true, result: { update_id: "accepted-before-discard" } });
  await settled();
  assert.equal(scheduled.size, 0, "the old reply must not reschedule a discarded draft");
  assert.equal(reopened.status(change, file).sending, true);
  answer({ ok: true, result: { update_id: "accepted-after-discard" } });
  await settled();
  reopened.observe(change, [{ update_id: "accepted-after-discard" }]);
  assert.equal(stored.size, 0);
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
    version: "version", designing: [], merged: [], waiting: [], unreadable: [], ready_proposals: [],
    ready_agreements: [], waiting_agreements: [], preparing_agreements: [], set_aside_agreements: [], agreement_summaries: [],
    checkable_merges: [],
  };
  const snapshot = { team: "team", channel: "#team", roles: [], recent_messages: [], saved_choices: {},
    max_parallel_builders: 4, chorus_status: "connected" };
  assert.equal(decode({ ...overview, team: { ...snapshot, dismissed_notices: [] } }), true);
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
  write("src/features/project/view.tsx", "export const Other = () => null;");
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
    ["src/ui/bad_textarea.tsx", "export const Bad = () => <textarea />;", /declare a static className/],
    [feature, 'const view = <Button className="panel" />;', /choose a typed variant/],
    [feature, 'const view = <div style={{ display: "grid" }} />;', /instead of inline styles/],
    [feature, 'import { Other } from "../project/view";', /compose features in app/],
    [feature, 'import { Button } from "../../ui/primitives";', /import shared controls through src\/ui/],
    [feature, 'import { ModelViewer } from "@goadesign/model-viewer";', /through src\/ui/],
    [feature, 'import { ModelViewer } from "../../model-viewer/model-viewer.js";', /through src\/ui/],
    [feature, 'const view = <div className="missing" />;', /No stylesheet declares \.missing/],
    ["src/styles/invalid.css", ".unused {}", /No workspace element uses \.unused/],
    [feature, 'document.getElementById("highbay-checkpoint-view");', /use a highbay-workspace- ID/],
    ["src/styles/invalid.css", "#highbay-checkpoint-view {}", /use a highbay-workspace- ID/],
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

  assert.equal(workspaceStageFor({ kind: "project" }, { showBuild: false, hasRefusedStart: false, hasSelectedDesign: false, projectHasChanges: false }), "Discover");
  assert.equal(workspaceStageFor({ kind: "change", id: "chg-1" }, { showBuild: false, hasRefusedStart: false, hasSelectedDesign: false, projectHasChanges: true }), "Discover");
  assert.equal(workspaceStageFor({ kind: "change", id: "chg-1", proposal: { revision: "r1" } }, { showBuild: false, hasRefusedStart: false, hasSelectedDesign: true, projectHasChanges: true }), "Design");
  assert.equal(workspaceStageFor({ kind: "build" }, { showBuild: true, hasRefusedStart: false, hasSelectedDesign: false, projectHasChanges: true }), "Build");
  assert.equal(workspaceStageFor({ kind: "verdict", id: "chg-1", runID: "run-1" }, { showBuild: false, hasRefusedStart: false, hasSelectedDesign: false, projectHasChanges: true }), "Validate");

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

test("unanswered @You detection surfaces agent questions and clears on user reply or dismissal", () => {
  const bundle = buildSync({
    entryPoints: [path.join(dirname, "src/domain/conversation.ts")],
    bundle: true,
    platform: "node",
    format: "cjs",
    write: false,
  });
  const module = { exports: {} };
  vm.runInNewContext(bundle.outputFiles[0].text, { module, exports: module.exports });
  const { latestUnansweredMessageForYou, messageAddressesYou } = module.exports;

  const msg = (id, seq, sender_role, text, mentions = [], target = "#proj") => ({
    id, seq, sender: `${sender_role}-1`, sender_role, target, text, mentions, sent_at_ms: seq * 1000,
  });
  const agentPeer = msg("m1", 1, "guide", "@skeptic-1 please review the flows", [{ handle: "skeptic-1", role: "skeptic" }]);
  const askYou = msg("m2", 2, "guide", "@You should canary rollback require approval?", []);
  const userReply = msg("m3", 3, "you", "@guide-1 Yes, always require responder approval.", [{ handle: "guide-1", role: "guide" }]);
  const secondAsk = msg("m4", 4, "skeptic", "Checking one edge case with you.", [{ handle: "you", role: "you" }]);

  assert.equal(messageAddressesYou(agentPeer), false);
  assert.equal(messageAddressesYou(askYou), true);
  assert.equal(messageAddressesYou(userReply), false);
  assert.equal(latestUnansweredMessageForYou([agentPeer], null), undefined);
  assert.equal(latestUnansweredMessageForYou([agentPeer, askYou], null)?.id, "m2");
  assert.equal(latestUnansweredMessageForYou([agentPeer, askYou], "m2"), undefined);
  assert.equal(latestUnansweredMessageForYou([agentPeer, askYou, userReply], null), undefined);
  assert.equal(latestUnansweredMessageForYou([agentPeer, askYou, userReply, secondAsk], "m2")?.id, "m4");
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
    next: "write_request",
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
      findings: [{ code: "missing_go_mod", severity: "blocker", title: "No Go module", detail: "Not a Go repo." }],
    },
    next: "resolve_findings",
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
      findings: [{ code: "no_serving_entrypoint", severity: "warning", title: "No server found", detail: "Choose a service." }],
    },
    next: "run_baseline",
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

  assert.equal(baselineSummary(ambiguousGo).badgeLabel, "Not checked");
  const staleBaseline = {
    ...ambiguousGo,
    repository: { ...ambiguousGo.repository, commit: commitB },
    baseline: { op_id: "op1", commit: commitA, module_path: "example.com/shop", state: "passed" },
  };
  const staleSummary = baselineSummary(staleBaseline);
  assert.equal(staleSummary.stale, true);
  assert.equal(staleSummary.badgeLabel, "Outdated");
  assert.ok(staleSummary.detail.includes("1111111") && staleSummary.detail.includes("2222222"));

  assert.equal(
    baselineSummary({
      ...ambiguousGo,
      next: "fix_tests",
      baseline: { op_id: "op2", commit: commitA, module_path: "example.com/shop", state: "tests_failed" },
    }).badgeLabel,
    "Tests failed",
  );
  assert.equal(
    baselineSummary({
      ...ambiguousGo,
      next: "run_baseline",
      baseline: { op_id: "op3", commit: commitA, module_path: "example.com/shop", state: "setup_failed" },
    }).badgeLabel,
    "Setup failed",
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
  assert.equal(
    deliveryRowLabel(
      { state: "brief_saved", action: "none", delivery: { commit: commitA, state: "queued" } },
      { ...ambiguousGo, next: "fix_tests" },
    ),
    "Fix baseline tests",
  );
  assert.equal(
    deliveryRowLabel(
      { state: "brief_saved", action: "none", delivery: { commit: commitA, state: "sent" } },
      { ...ambiguousGo, next: "send_request" },
    ),
    "Sent to Architect",
  );
  assert.equal(
    deliveryRowLabel(
      { state: "brief_saved", action: "retry", delivery: { commit: commitA, state: "retry" } },
      { ...ambiguousGo, next: "send_request" },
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
    next: "send_request",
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
    onCorrect: () => {},
    onDraftNote: () => {},
    onCancelNote: () => {},
    onSendNote: () => {},
    onOpenChannel: () => {},
  };

  // Sent-before-read with no running Architect: action is "none" -> zero manual Send/Start buttons.
  const sentHtml = renderToStaticMarkup(React.createElement(BriefView, {
    ...baseBriefProps,
    brief: {
      change_id: "chg-sent",
      brief: "Add refund webhooks.",
      attachments: [],
      submitted_at: "2026-12-08T12:00:00Z",
      action: "none",
      delivery: { commit: commitA, state: "sent", service: { type: "existing", value: { package_dir: "cmd/orders" } } },
    },
  }));
  assert.ok(sentHtml.includes("Request sent to the Architect"));
  assert.ok(sentHtml.includes("cmd/orders"), "right rail must show the bound service scope");
  assert.equal(sentHtml.includes("Send to Architect"), false, "durable sent state must never show manual Send");
  assert.equal(sentHtml.includes("Start designing"), false, "durable sent state must never show Start designing");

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

  // Explicit retry: action is "retry" -> shows Send to Architect.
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
  assert.ok(retryHtml.includes("Send to Architect"), "retry action must show Send to Architect");

  // Stale commit: action is "start" -> shows Start designing for the new commit even when previously read.
  const staleHtml = renderToStaticMarkup(React.createElement(BriefView, {
    ...baseBriefProps,
    adoption: { ...passingAdoption, repository: { ...passingAdoption.repository, commit: commitB }, next: "run_baseline" },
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
        findings: [{ code: "missing_go_mod", severity: "blocker", title: "No Go module", detail: "Highbay supports Go backends." }],
      },
      next: "resolve_findings",
    },
    disabled: false,
    startingBaseline: false,
    baselineError: null,
    onRunBaseline: () => {},
    onOpenOutput: () => {},
    onRefresh: () => {},
  }));
  assert.ok(nonGoHtml.includes("Unsupported folder"));
  assert.ok(nonGoHtml.includes("Check again"));
  assert.equal(nonGoHtml.includes("Check baseline tests"), false);

  // When an inline service picker is visible, AdoptionPanel omits the duplicate
  // no_serving_entrypoint finding and keeps a single baseline badge (no header double badge).
  const compactPanelHtml = renderToStaticMarkup(React.createElement(AdoptionPanel, {
    adoption: {
      repository: {
        class: "go",
        source: "committed_tree",
        commit: commitA,
        dirty: false,
        module_path: "example.com/orders",
        main_packages: ["cmd/orders"],
        findings: [{ code: "no_serving_entrypoint", severity: "warning", title: "No serving entry point found", detail: "Pick one." }],
      },
      next: "run_baseline",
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
  assert.ok(compactPanelHtml.includes("Not checked"));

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

  const runningSavedHtml = renderToStaticMarkup(React.createElement(AdoptionPanel, {
    adoption: {
      repository: {
        class: "go",
        source: "committed_tree",
        commit: commitA,
        dirty: false,
        module_path: "example.com/orders",
        main_packages: ["cmd/orders"],
        findings: [{ code: "no_serving_entrypoint", severity: "warning", title: "No serving entry point found", detail: "Pick one." }],
      },
      baseline: { op_id: "0123456789abcdef0123456789abcdef", commit: commitA, module_path: "example.com/orders", state: "running" },
      next: "wait_for_baseline",
    },
    disabled: false,
    startingBaseline: false,
    baselineError: null,
    hideServiceNotice: true,
    requestSaved: true,
    onRunBaseline: () => {},
    onOpenOutput: () => {},
    onRefresh: () => {},
  }));
  assert.equal(runningSavedHtml.includes("No serving entry point found"), false, "already-scoped saved request must omit service notice");
  assert.equal(runningSavedHtml.includes("You can write and save your request"), false, "saved request running card must not tell the user to save it again");
  assert.equal(runningSavedHtml.includes("notify the Architect"), false, "saved request running card must stay factual even for standalone checks");
  assert.ok(runningSavedHtml.includes("Running GOWORK=off go test ./... on commit aaaaaaa."));

  // WorkspaceStageBody itself decides whether to hide the no-serving-entrypoint
  // notice and set saved-request baseline copy when rendering a saved request.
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
      findings: [{ code: "no_serving_entrypoint", severity: "warning", title: "No serving entry point found", detail: "Pick a package or add a service." }],
    },
    baseline: { op_id: "0123456789abcdef0123456789abcdef", commit: commitA, module_path: "example.com/orders", state: "running" },
    next: "wait_for_baseline",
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
    refusedStart: undefined,
    refusedAgreement: undefined,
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
    currentChangeID: "chg-scoped",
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
    onChangeSavedService: noop,
    onStartSavedBrief: noop,
    onSendBrief: noop,
    composer: null,
    adoption: {
      state: {
        startingBaseline: false,
        baselineError: null,
        repairPending: null,
        repairError: null,
        confirmedRepairKey: null,
        output: { open: false, title: "Baseline check output", opID: null, loading: false, text: "", nextCursor: undefined, capturedBytes: 0, droppedBytes: 0, error: null },
        diff: { open: false, repairID: null, candidateCommit: null, loading: false, text: "", nextCursor: undefined, error: null, staleCandidate: false },
      },
      runBaseline: noop,
      openOutput: noop,
      closeOutput: noop,
      loadMoreOutput: noop,
      startTestRepair: noop,
      approveTestRepair: noop,
      discardTestRepair: noop,
      setRepairConfirmed: noop,
      openRepairDiff: noop,
      loadMoreRepairDiff: noop,
      reloadRepairDiff: noop,
      closeRepairDiff: noop,
      resetSession: noop,
    },
    serviceTitles: new Map(),
    singleServiceKey: undefined,
    agents: { state: { open: false, tab: "channel", options: null, optionsChecked: true, refreshingOptions: false, optionsError: null }, openChannel: noop, openTerminal: noop, replyToMessage: noop, askArchitect: noop, refreshOptions: noop },
    companion: { state: { designNote: null, sentWalkNote: null, sendingDesignNote: false, editablePath: undefined, designUpdatePending: false, savingLayout: false, layoutError: null }, openDesignNote: noop, draftDesignNote: noop, closeDesignNote: noop, sendDesignNote: noop, openLiveTrial: noop, copyEditablePath: noop, requestDesignAction: noop, diagramLayoutDraft: undefined, changeDiagramLayout: noop, saveDiagramLayout: noop },
    onNavigate: noop,
    onRefresh: noop,
    onRender: noop,
    onUpdateBuild: noop,
  };
  const scopedStageHtml = renderToStaticMarkup(React.createElement(WorkspaceStageBody, stageProps));
  assert.equal(scopedStageHtml.includes("No serving entry point found"), false,
    "WorkspaceStageBody must suppress the no-entrypoint notice when the open saved request already has a service");
  assert.equal(scopedStageHtml.includes("You can write and save your request"), false,
    "WorkspaceStageBody must pass saved-request running copy to AdoptionPanel");
  assert.ok(scopedStageHtml.includes("Running GOWORK=off go test ./... on commit aaaaaaa."));
  assert.ok(scopedStageHtml.includes("cmd/orders"));

  const unscopedBlockedHtml = renderToStaticMarkup(React.createElement(WorkspaceStageBody, {
    ...stageProps,
    workspace: { ...stageProps.workspace, adoption: { ...stageAdoption, next: "resolve_findings" } },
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
    canStartTestRepair, isActiveTestRepair, partitionRepairFiles,
    repairConfirmationKey, repairHeadingForBrief, repairRowLabel,
    requiresDeliberateRepairConfirmation,
  } = bundleModule("src/domain/test-repair.ts");
  const { deliveryRowLabel } = bundleModule("src/domain/adoption.ts");
  const { createAdoptionController } = bundleModule("src/workspace-adoption-controller.ts");
  const { AdoptionPanel } = bundleModule("src/features/project/adoption-panel.tsx");
  const { TestRepairPanel, RepairDiffDialog } = bundleModule("src/features/project/test-repair-panel.tsx");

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
    next: "fix_tests",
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
    approval: { type: "available", value: {} },
  };

  // Domain helper invariants.
  assert.equal(isActiveTestRepair(undefined), false);
  assert.equal(isActiveTestRepair({ ...readyRepair, state: "merged" }), false);
  assert.equal(isActiveTestRepair({ ...readyRepair, state: "discarded" }), false);
  assert.equal(isActiveTestRepair(readyRepair), true);
  assert.equal(canStartTestRepair(failedAdoption, undefined), true);
  assert.equal(canStartTestRepair(failedAdoption, readyRepair), false);
  assert.equal(canStartTestRepair(failedAdoption, { ...readyRepair, state: "discarded" }), true);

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

  // AdoptionPanel exposes Have Highbay fix tests first only when canStartRepair is true.
  const canStartHtml = renderToStaticMarkup(React.createElement(AdoptionPanel, {
    adoption: failedAdoption,
    disabled: false,
    startingBaseline: false,
    baselineError: null,
    canStartRepair: true,
    onRunBaseline: () => {},
    onStartRepair: () => {},
    onOpenOutput: () => {},
    onRefresh: () => {},
  }));
  assert.ok(canStartHtml.includes("Have Highbay fix tests first"));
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
  assert.equal(activeRepairAdoptionHtml.includes("Have Highbay fix tests first"), false);

  // TestRepairPanel keeps Original tests, Changed tests and fixtures, and
  // Module dependencies changed distinct, labels build failures clearly, and
  // gates Approve on explicit confirmation bound to the exact candidate commit.
  const unconfirmedHtml = renderToStaticMarkup(React.createElement(TestRepairPanel, {
    repair: readyRepair,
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
  assert.ok(unconfirmedHtml.includes("Candidate tests"));
  assert.ok(unconfirmedHtml.includes("Original tests"));
  assert.ok(unconfirmedHtml.includes("Changed tests and fixtures"));
  assert.ok(unconfirmedHtml.includes("Module dependencies changed"));
  assert.ok(unconfirmedHtml.includes("Changed production files"));
  assert.ok(unconfirmedHtml.includes("does not build against the fix"));
  assert.ok(unconfirmedHtml.includes("TestDiscount"));
  assert.ok(unconfirmedHtml.includes("View candidate test output"));
  assert.ok(unconfirmedHtml.includes("View original test output"));
  assert.ok(unconfirmedHtml.includes("View diff"));
  assert.ok(
    unconfirmedHtml.indexOf("View diff") < unconfirmedHtml.indexOf("Candidate tests"),
    "View diff must appear immediately after the review status, before the evidence blocks",
  );
  assert.ok(
    unconfirmedHtml.indexOf("Changed production files") < unconfirmedHtml.indexOf("Approve and merge fix"),
    "Approve and merge fix must stay below the reviewed evidence",
  );
  assert.match(unconfirmedHtml, /<button[^>]*disabled=""[^>]*>Approve and merge fix<\/button>/,
    "Approve must stay disabled until the owner checks deliberate confirmation");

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
  assert.ok(
    unavailableHtml.indexOf(unavailableReason) < unavailableHtml.indexOf("Candidate tests"),
    "the specific unavailable-approval reason must appear with the status before the evidence blocks",
  );
  assert.ok(
    unavailableHtml.indexOf("View diff") < unavailableHtml.indexOf("Candidate tests"),
    "View diff must appear before retained evidence when approval is unavailable",
  );
  assert.ok(
    unavailableHtml.indexOf("Discard repair") < unavailableHtml.indexOf("Candidate tests"),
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
  assert.ok(
    interruptedWithCandidateHtml.indexOf("Resume repair") < interruptedWithCandidateHtml.indexOf("Candidate tests"),
    "Resume repair must appear alongside the interrupted status before retained evidence",
  );
  assert.ok(
    interruptedWithCandidateHtml.indexOf("View diff") < interruptedWithCandidateHtml.indexOf("Candidate tests"),
    "View diff must appear alongside Resume repair before retained evidence",
  );
  assert.ok(
    interruptedWithCandidateHtml.indexOf("Discard repair") < interruptedWithCandidateHtml.indexOf("Candidate tests"),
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
  let responses = [
    { ok: true, result: { candidate_commit: candCommitA, text: "diff page 1\n", next_cursor: "cur-1" } },
    { ok: true, result: { candidate_commit: candCommitA, text: "diff page 2\n", next_cursor: "cur-2" } },
    { ok: false, status: 422, kind: "server", message: "open the current candidate's diff again" },
  ];
  const controller = createAdoptionController({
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

  controller.loadMoreRepairDiff();
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(controller.state.diff.text, "diff page 1\ndiff page 2\n", "422 stale cursor must never corrupt diff text");
  assert.equal(controller.state.diff.staleCandidate, true);
  assert.equal(controller.state.diff.nextCursor, undefined);
  assert.equal(refreshes, 1);

  // RepairDiffDialog hides Load more diff and offers Reload current diff when stale.
  const staleDiffHtml = renderToStaticMarkup(React.createElement(RepairDiffDialog, {
    diff: {
      open: true,
      repairID,
      candidateCommit: candCommitA,
      loading: false,
      text: "diff page 1\n",
      nextCursor: "cur-1",
      error: null,
      staleCandidate: false,
    },
    latestCandidateCommit: candCommitB,
    disabled: false,
    onClose: () => {},
    onLoadMore: () => {},
    onReload: () => {},
  }));
  assert.ok(staleDiffHtml.includes("Reload current diff"));
  assert.equal(staleDiffHtml.includes("Load more diff"), false);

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
      terminal_managed: true,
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
