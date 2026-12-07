// These tests exercise the failure consumer from both the unmodified generated
// server contract and authored schemas for additional composition cases.
import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import vm from "node:vm";
import { fileURLToPath } from "node:url";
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
  const overview = { version: "version", designing: [], building: [], merged: [], waiting: [], unreadable: [], build_paused: false };
  const snapshot = { team: "team", channel: "#team", roles: [], saved_choices: {}, max_parallel_builders: 4, chorus_status: "connected" };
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
    submitted_at: "2026-11-14T08:00:00Z",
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
    [feature, "const view = <button />;", /render button through a shared control/],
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
