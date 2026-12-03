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
import { generateTypesModule, verifyVendoredModelViewer } from "./build.mjs";

const dirname = path.dirname(fileURLToPath(import.meta.url));
const openApiPath = path.resolve(dirname, "../../gen/http/openapi3.json");
const refusal = {
  name: "previous_change_open",
  message: "Merge or drop the open build before building another change.",
  change_id: "refunds",
  build: { started_at: "2026-11-14T08:00:00Z" },
};
const standardError = {
  name: "conflict", id: "test-conflict", message: "The request was refused.",
  fault: false, temporary: false, timeout: false,
};

// consumer builds the generated module from an authored failure composition.
// The real server contract is exercised separately without these substitutions.
function consumer(extraTyped = false) {
  const openApi = JSON.parse(fs.readFileSync(openApiPath, "utf8"));
  openApi.components.schemas.OpenBuildRefusal = {
    type: "object",
    properties: {
      name: { type: "string" }, message: { type: "string" }, change_id: { type: "string" },
      build: {
        type: "object", properties: { started_at: { type: "string", format: "date-time" } },
        required: ["started_at"],
      },
    },
    required: ["name", "message", "change_id", "build"],
  };
  openApi.components.schemas.OtherRefusal = {
    type: "object",
    properties: {
      name: { type: "string" }, message: { type: "string" }, path: { type: "string" },
    },
    required: ["name", "message", "path"],
  };
  let start;
  let build;
  for (const methods of Object.values(openApi.paths)) {
    for (const operation of Object.values(methods)) {
      if (operation.operationId === "highbay#start_build") start = operation;
      if (operation.operationId === "highbay#get_build") build = operation;
    }
  }
  assert.ok(start && build, "the page's build operations must be declared");
  const typed = { $ref: "#/components/schemas/OpenBuildRefusal" };
  start.responses["409"] = {
    description: "Typed and standard failures share this status.",
    content: {
      "application/json": {
        schema: { anyOf: [typed, { $ref: `#/components/schemas/${extraTyped ? "OtherRefusal" : "Error"}` }] },
      },
    },
  };
  // C1 introduces drop_build. Keep this generator unit fixture usable before
  // and after its real Goa contract is generated.
  openApi.paths["/changes/{change_id}/build/drop"] = {
    post: { ...build, operationId: "highbay#drop_build" },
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

test("declared typed failures preserve the exact build identity", () => {
  const generated = consumer();
  const body = structuredClone(refusal);
  const before = structuredClone(body);
  assert.equal(generated.ROUTES.start_build.decodeFailure(409, body), true);
  assert.equal(generated.isOpenBuildRefusal(body), true);
  assert.deepEqual(body, before);
  assert.equal(generated.ROUTES.start_build.decodeFailure(422, refusal), false);
  assert.equal(generated.ROUTES.get_build.decodeFailure(409, refusal), false);
});

test("malformed typed bodies never become usable build refusals", () => {
  const generated = consumer();
  const malformed = [
    { ...refusal, build: undefined },
    { ...refusal, build: { started_at: "yesterday" } },
    { ...refusal, change_id: 5 },
    { ...refusal, extra: true },
  ];
  for (const body of malformed) {
    assert.equal(generated.ROUTES.start_build.decodeFailure(409, body), false);
  }
});

test("same-media anyOf retains distinct typed failure bodies", () => {
  const generated = consumer(true);
  const other = { name: "design_conflict", message: "Correct the file.", path: "design/types.go" };
  assert.equal(generated.ROUTES.start_build.decodeFailure(409, refusal), true);
  assert.equal(generated.ROUTES.start_build.decodeFailure(409, other), true);
  assert.equal(generated.ROUTES.start_build.decodeFailure(409, { ...other, path: undefined }), false);
});

test("standard faults and session errors retain their existing fallback", () => {
  const generated = consumer();
  for (const status of [409, 401, 500]) {
    assert.equal(generated.ROUTES.start_build.decodeFailure(status, standardError), true);
  }
  assert.equal(generated.ROUTES.start_build.decodeFailure(500, { message: "unvalidated" }), false);
});

test("dismissed notices are an array of enum values in types and results", () => {
  const openApi = JSON.parse(fs.readFileSync(openApiPath, "utf8"));
  const choices = openApi.components.schemas.TeamSnapshot.properties.dismissed_notices.items.enum;
  const union = choices.map((choice) => JSON.stringify(choice)).join(" | ");
  const expectedArrayType = choices.length > 1 ? `(${union})[]` : `${union}[]`;
  const source = generateTypesModule(openApi);
  assert.ok(source.includes(`dismissed_notices: ${expectedArrayType};`), "the array must contain the entire union");

  const { decode } = generatedConsumer(openApi).ROUTES.get_team;
  const snapshot = { team: "team", channel: "#team", roles: [], saved_choices: {}, chorus_status: "connected" };
  assert.equal(decode({ ...snapshot, dismissed_notices: [] }), true);
  assert.equal(decode({ ...snapshot, dismissed_notices: choices }), true);
  assert.equal(decode({ ...snapshot, dismissed_notices: choices[0] }), false);
  assert.equal(decode({ ...snapshot, dismissed_notices: ["unknown_notice"] }), false);
  assert.equal(decode(snapshot), false);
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

for (const [operation, name] of [["start_build", "previous_change_open"], ["drop_build", "build_changed"]]) {
  test(`the unmodified server contract retains ${operation}'s typed build refusal`, () => {
    const generated = generatedConsumer(JSON.parse(fs.readFileSync(openApiPath, "utf8")));
    const body = {
      name,
      message: "The request names another build; use this build's exact identity.",
      change_id: "refunds",
      build: {
        request_revision: "agreed-revision",
        started_at: "2026-11-14T08:00:00Z",
        in_force: true,
        builder: { read: false },
        test_writer: { tests: { state: "assigned" }, read: false, report: 0 },
        required_test_count: 1,
        answers: [], examples: [], coverage_statements: [],
        required_tests: [
          { story: "Refunds", flow_key: "refund_accepted", scenario: "refund_accepted", hook: "RefundAccepted" },
        ],
        taking: { state: "building" },
      },
    };
    const before = structuredClone(body);
    assert.equal(generated.ROUTES[operation].decodeFailure(409, body), true);
    assert.equal(generated.isOpenBuildRefusal(body), true);
    assert.deepEqual(body, before);
    assert.equal(generated.ROUTES[operation].decodeFailure(422, body), false);
    assert.equal(generated.ROUTES.get_build.decodeFailure(409, body), false);
    const malformed = structuredClone(body);
    delete malformed.build.request_revision;
    assert.equal(generated.ROUTES[operation].decodeFailure(409, malformed), false);
    const missingTaking = structuredClone(body);
    delete missingTaking.build.taking;
    assert.equal(generated.ROUTES[operation].decodeFailure(409, missingTaking), false);
    const missingRequiredTests = structuredClone(body);
    delete missingRequiredTests.build.required_tests;
    assert.equal(generated.ROUTES[operation].decodeFailure(409, missingRequiredTests), false);
    assert.equal(generated.ROUTES[operation].decodeFailure(409, { ...body, build: undefined }), false);
  });
}

test("the vendored model viewer is checked against its manifest and go.mod", () => {
  const vendored = path.join(dirname, "src/vendor/model-viewer");
  const directory = fs.mkdtempSync(path.join(os.tmpdir(), "model-viewer-"));
  try {
    for (const file of ["model-viewer.js", "LICENSE.elk.txt", "manifest.json"]) {
      fs.copyFileSync(path.join(vendored, file), path.join(directory, file));
    }
    const goMod = path.resolve(dirname, "../../go.mod");
    // The copy as vendored passes.
    verifyVendoredModelViewer(directory, goMod);

    // A manifest for another model version does not.
    const manifestPath = path.join(directory, "manifest.json");
    const manifest = JSON.parse(fs.readFileSync(manifestPath, "utf8"));
    fs.writeFileSync(manifestPath, JSON.stringify({ ...manifest, modelVersion: "v0.0.0" }));
    assert.throws(() => verifyVendoredModelViewer(directory, goMod), /does not match go\.mod/);

    // Without a manifest nothing ties the copy to a version: that fails too.
    fs.rmSync(manifestPath);
    assert.throws(() => verifyVendoredModelViewer(directory, goMod), /missing .*manifest\.json/);
  } finally {
    fs.rmSync(directory, { recursive: true, force: true });
  }
});
