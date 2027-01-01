// build.mjs derives ui/src/types.ts from the Goa-generated HTTP
// contract (gen/http/openapi3.json): the request types, route table and
// result types and validators for the operations available to the views page.
// It then compiles the views page (React, Radix and xterm) into
// internal/controlplane/views.html, which the Highbay server serves at
// /views. The server derives the page security policy's script digest
// from the embedded page itself (internal/controlplane/views.go), so the
// build keeps no second copy of it.

import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import * as esbuild from "esbuild";
import { checkWorkspaceArchitecture } from "./arch_check.mjs";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const repoRoot = path.resolve(__dirname, "..");
const checkOnly = process.argv.includes("--check");

const typesTsPath = path.join(__dirname, "src/types.ts");
const viewsHtmlPath = path.join(repoRoot, "internal/controlplane/views.html");
const openApiPath = path.join(repoRoot, "gen/http/openapi3.json");

// PAGE_OPERATIONS lists, by OpenAPI operationId (service#method), every HTTP
// operation the views page can send. Only these get a generated request type,
// route and result validator; the page cannot address anything else.
const PAGE_OPERATIONS = [
  "project#exchange_browser_link",
  "project#get_browser_session",
  "project#get_update_status",
  "project#apply_update",
  "highbay#get_workspace",
  "highbay#get_working_copy_update",
  "highbay#get_working_copy_update_file",
  "highbay#resolve_working_copy_update",
  "highbay#restore_missing_working_copy",
  "highbay#run_baseline_check",
  "highbay#rerun_baseline_check",
  "highbay#retry_check_cleanup",
  "highbay#confirm_check_stopped",
  "highbay#stop_repository_check",
  "highbay#retry_repository_check",
  "highbay#get_baseline_test_failures",
  "highbay#get_baseline_test_source",
  "highbay#list_repository_finding_files",
  "highbay#get_repository_finding_file",
  "highbay#list_service_import_files",
  "highbay#get_service_import_file",
  "highbay#start_repository_brief",
  "highbay#start_saved_repository_brief",
  "highbay#continue_repository_design",
  "highbay#start_repository_migration",
  "highbay#stop_repository_migration",
  "highbay#resume_repository_migration",
  "highbay#skip_legacy_cleanup",
  "highbay#start_legacy_cleanup",
  "highbay#approve_legacy_cleanup",
  "highbay#discard_legacy_cleanup",
  "highbay#get_legacy_cleanup_diff",
  "highbay#get_legacy_cleanup_file_source",
  "highbay#read_check_output",
  "highbay#start_test_repair",
  "highbay#approve_test_repair",
  "highbay#recover_repository_diff",
  "highbay#discard_test_repair",
  "highbay#reopen_discarded_repair",
  "highbay#preview_discarded_repair_deletion",
  "highbay#delete_discarded_repair",
  "highbay#get_test_repair_diff",
  "highbay#get_test_repair_file",
  "highbay#get_test_repair_file_source",
  "highbay#wait_for_changes",
  "highbay#submit_brief",
  "highbay#recover_brief_submission",
  "highbay#read_submitted_brief",
  "highbay#submit_brief_correction",
  "highbay#withdraw_brief_correction",
  "highbay#send_brief_to_architect",
  "highbay#confirm_intent",
  "highbay#get_change",
  "highbay#get_build",
  "highbay#get_test_findings",
  "highbay#add_to_build",
  "highbay#pause_build",
  "highbay#resume_build",
  "highbay#finish_build_setup",
  "highbay#start_build_workers",
  "highbay#check_build_working_copy",
  "highbay#list_build_ignored_collision_paths",
  "highbay#list_build_working_copy_files",
  "highbay#get_build_working_copy_file",
  "highbay#list_service_commit_files",
  "highbay#get_service_commit_file",
  "highbay#set_aside_change",
  "highbay#restore_set_aside_change",
  "highbay#run_checks_again",
  "highbay#prepare_tests_again",
  "highbay#verify_build_target",
  "highbay#approve_service_startup",
  "highbay#list_target_verifications",
  "highbay#get_verification",
  "highbay#review_verification",
  "highbay#prepare_merge_review",
  "highbay#list_merge_review_files",
  "highbay#get_merge_review_file",
  "highbay#approve_and_merge",
  "highbay#merge_change",
  "highbay#get_live_target",
  "highbay#start_result",
  "highbay#stop_result",
  "highbay#get_model_connection",
  "highbay#configure_model",
  "highbay#get_studio_snapshot",
  "highbay#retry_design_review",
  "highbay#get_studio_source_index",
  "highbay#get_repository_document",
  "highbay#get_revision_repository_document",
  "highbay#list_proposal_command_files",
  "highbay#get_proposal_command_file",
  "highbay#get_proposal_dependency_file",
  "highbay#start_architecture_repair",
  "highbay#abandon_architecture_repair",
  "highbay#continue_after_architecture_repair",
  "highbay#list_proposal_import_files",
  "highbay#get_proposal_import_file",
  "highbay#export_agreed_design_view",
  "highbay#save_diagram_layout",
  "highbay#save_current_design_layout",
  "highbay#submit_design_update",
  "highbay#submit_design_change_request",
  "highbay#request_proposal_refresh",
  "highbay#open_design_document",
  "highbay#cancel_design_update",
  "highbay#resolve_design_update",
  "highbay#get_design_update_conflict_file",
  "highbay#get_design_update_conflict_text",
  "highbay#undo_design_update",
  "highbay#restore_design_revision",
  "highbay#answer_decisions",
  "highbay#change_design_answer",
  "highbay#decline_revision",
  "highbay#defer_proposal",
  "highbay#get_team_conversation",
  "highbay#send_team_message",
  "highbay#dismiss_person_question",
  "highbay#restart_team_role",
  "highbay#start_team_role",
  "highbay#set_parallel_builder_limit",
  "highbay#set_team_agent_choice",
  "highbay#list_team_agent_options",
  "highbay#list_team_installed_agents",
  "highbay#create_terminal_ticket",
  "highbay#list_traces",
];

// WEBSOCKET_OPERATIONS lists every bidirectional WebSocket upgrade operation
// the views page opens, matched against responses["101"] and x-goa-streaming-payload.
const WEBSOCKET_OPERATIONS = [
  "highbay#attach_role_terminal",
];

// ERROR_SCHEMA is Goa's standard error body, also returned by transport
// validation and unexpected failures outside an operation's declared errors.
const ERROR_SCHEMA = "Error";

// TS_NAMES renames component schemas whose OpenAPI name would shadow a
// JavaScript global in the generated module.
const TS_NAMES = { Error: "ServerError" };

// VALIDATED_KEYS are the JSON Schema keywords retained for response validation.
const VALIDATED_KEYS = new Set([
  "type",
  "$ref",
  "enum",
  "required",
  "additionalProperties",
  "items",
  "properties",
  "anyOf",
  "format",
  "minimum",
  "maximum",
]);

// IGNORED_KEYS are annotations, plus value constraints (lengths,
// patterns) that the server enforces and that do not change a value's
// TypeScript shape. Any other keyword fails the build rather than being
// silently dropped.
const IGNORED_KEYS = new Set([
  "title",
  "description",
  "example",
  "examples",
  "default",
  "minLength",
  "maxLength",
  "minItems",
  "maxItems",
  "minProperties",
  "pattern",
]);

const SUPPORTED_TYPES = new Set(["string", "boolean", "integer", "number", "array", "object"]);

// tsName returns the generated TypeScript name of a component schema.
function tsName(component) {
  return TS_NAMES[component] || component;
}

// refName returns the component name an OpenAPI $ref points at.
function refName(ref, at) {
  const prefix = "#/components/schemas/";
  if (typeof ref !== "string" || !ref.startsWith(prefix)) {
    throw new Error(`Unsupported $ref ${JSON.stringify(ref)} at ${at}`);
  }
  return ref.slice(prefix.length);
}

// compactSchema keeps the shape and numeric bounds of one OpenAPI schema node,
// rewrites component references to the generated module's $defs, and fails
// on any keyword or type it cannot represent. Goa encodes exactly the
// declared attributes of a result, so an object with declared properties is
// closed: undeclared fields in a response fail its validator.
function compactSchema(node, at, refs) {
  if (!node || typeof node !== "object" || Array.isArray(node)) {
    throw new Error(`Invalid schema node at ${at}`);
  }
  for (const key of Object.keys(node)) {
    if (!VALIDATED_KEYS.has(key) && !IGNORED_KEYS.has(key)) {
      throw new Error(`Unsupported schema keyword ${JSON.stringify(key)} at ${at}`);
    }
  }
  const out = {};
  if (node.$ref !== undefined) {
    const name = refName(node.$ref, at);
    refs.add(name);
    out.$ref = `#/$defs/${tsName(name)}`;
  }
  if (node.type !== undefined) {
    if (!SUPPORTED_TYPES.has(node.type)) {
      throw new Error(`Unsupported schema type ${JSON.stringify(node.type)} at ${at}`);
    }
    out.type = node.type;
  }
  for (const bound of ["minimum", "maximum"]) {
    if (node[bound] === undefined) continue;
    if ((node.type !== "integer" && node.type !== "number") ||
        typeof node[bound] !== "number" || !Number.isFinite(node[bound])) {
      throw new Error(`Invalid numeric ${bound} at ${at}`);
    }
    out[bound] = node[bound];
  }
  if (node.format !== undefined) {
    if (node.type === "string" && (node.format === "date-time" || node.format === "uuid")) {
      out.format = node.format;
    } else if (node.type === "string" && node.format === "binary") {
      // Goa emits format: "binary" for dsl.Bytes, serialized as base64 strings in JSON frames.
    } else if (
      !(node.type === "integer" && (node.format === "int64" || node.format === "int32")) &&
      !(node.type === "number" && (node.format === "double" || node.format === "float"))
    ) {
      throw new Error(`Unsupported format ${JSON.stringify(node.format)} at ${at}`);
    }
  }
  if (node.enum !== undefined) {
    if (!Array.isArray(node.enum) || !node.enum.every((v) => typeof v === "string")) {
      throw new Error(`Unsupported non-string enum at ${at}`);
    }
    out.enum = node.enum;
  }
  if (node.anyOf !== undefined) {
    if (!Array.isArray(node.anyOf) || node.anyOf.length === 0) {
      throw new Error(`Invalid anyOf at ${at}`);
    }
    out.anyOf = node.anyOf.map((branch, i) => compactSchema(branch, `${at}.anyOf[${i}]`, refs));
  }
  if (node.required !== undefined) {
    out.required = node.required;
  }
  if (node.items !== undefined) {
    out.items = compactSchema(node.items, `${at}.items`, refs);
  }
  if (node.properties !== undefined) {
    out.properties = {};
    for (const [name, prop] of Object.entries(node.properties)) {
      out.properties[name] = compactSchema(prop, `${at}.properties.${name}`, refs);
    }
    out.additionalProperties = false;
  }
  if (node.additionalProperties !== undefined) {
    if (node.properties !== undefined) {
      throw new Error(`Object with both properties and additionalProperties at ${at}`);
    }
    out.additionalProperties =
      typeof node.additionalProperties === "boolean"
        ? node.additionalProperties
        : compactSchema(node.additionalProperties, `${at}.additionalProperties`, refs);
  } else if (out.type === "object" && out.anyOf === undefined) {
    // Goa leaves properties absent for an empty result variant.
    out.additionalProperties = false;
  }
  if (out.$ref === undefined && out.type === undefined && out.anyOf === undefined) {
    throw new Error(`Schema without type, $ref or anyOf at ${at}`);
  }
  return out;
}

// tsType renders the TypeScript type of a compact schema node.
function tsType(node) {
  if (node.anyOf) {
    return `(${node.anyOf.map(tsType).join(" | ")})`;
  }
  if (node.$ref) {
    return node.$ref.replace(/^#\/\$defs\//, "");
  }
  switch (node.type) {
    case "string":
      return node.enum ? node.enum.map((v) => JSON.stringify(v)).join(" | ") : "string";
    case "boolean":
      return "boolean";
    case "integer":
    case "number":
      return "number";
    case "array": {
      if (!node.items) return "unknown[]";
      const elementType = tsType(node.items);
      return node.items.enum?.length > 1 ? `(${elementType})[]` : `${elementType}[]`;
    }
    case "object":
      if (node.properties) {
        const required = new Set(node.required || []);
        const fields = Object.entries(node.properties).map(
          ([name, prop]) => `${JSON.stringify(name)}${required.has(name) ? "" : "?"}: ${tsType(prop)}`
        );
        return `{ ${fields.join("; ")} }`;
      }
      if (node.additionalProperties && typeof node.additionalProperties === "object") {
        return `Record<string, ${tsType(node.additionalProperties)}>`;
      }
      if (node.additionalProperties === false) return "Record<string, never>";
      return "Record<string, unknown>";
    default:
      throw new Error(`Cannot render schema ${JSON.stringify(node)}`);
  }
}

// emitDeclaration renders one component schema as an interface when it is an
// object with properties, or as a type alias otherwise.
function emitDeclaration(name, node) {
  if (node.type === "object" && node.properties && !node.anyOf) {
    const required = new Set(node.required || []);
    const lines = [`export interface ${name} {`];
    for (const [prop, schema] of Object.entries(node.properties)) {
      lines.push(`  ${prop}${required.has(prop) ? "" : "?"}: ${tsType(schema)};`);
    }
    lines.push("}");
    return lines.join("\n");
  }
  return `export type ${name} = ${tsType(node)};`;
}

// pascal turns a Goa method name such as get_change into GetChange.
function pascal(method) {
  return method
    .split("_")
    .map((part) => part.charAt(0).toUpperCase() + part.slice(1))
    .join("");
}

// findOperations locates each page operation in the OpenAPI document and
// reads its method, path, parameters, body, single success response and
// declared failure bodies, including alternatives sharing one HTTP status.
// A null result represents a declared 204 response without content; all
// body-bearing responses require a referenced JSON component schema.
function findOperations(openApi, refs) {
  const byId = new Map();
  for (const [route, methods] of Object.entries(openApi.paths)) {
    for (const [method, op] of Object.entries(methods)) {
      byId.set(op.operationId, { route, method: method.toUpperCase(), op });
    }
  }
  return PAGE_OPERATIONS.map((id) => {
    const found = byId.get(id);
    if (!found) {
      throw new Error(`The views page calls ${id}, which gen/http/openapi3.json does not declare`);
    }
    const { route, method, op } = found;
    const name = id.split("#")[1];
    const params = (op.parameters || []).map((p) => {
      if (p.in !== "path" && p.in !== "query") {
        throw new Error(`${id}: unsupported ${p.in} parameter ${p.name}`);
      }
      return {
        name: p.name,
        in: p.in,
        required: Boolean(p.required),
        schema: compactSchema(p.schema, `${id}.parameters.${p.name}`, refs),
      };
    });
    let body = null;
    if (op.requestBody) {
      const schema = op.requestBody.content?.["application/json"]?.schema;
      body = tsName(refName(schema?.$ref, `${id}.requestBody`));
      refs.add(refName(schema.$ref, `${id}.requestBody`));
    }
    const successes = Object.entries(op.responses).filter(([status]) => status.startsWith("2"));
    if (successes.length !== 1) {
      throw new Error(`${id} must declare exactly one success response`);
    }
    const [status, response] = successes[0];
    let result = null;
    if (status !== "204" || response.content !== undefined) {
      const resultSchema = response.content?.["application/json"]?.schema;
      const component = refName(resultSchema?.$ref, `${id}.responses.${status}`);
      result = tsName(component);
      refs.add(component);
    }
    // Older tabs validate a closed session body. The project identifier
    // travels in a response header so those tabs can still detect updates.
    const draftScope = response.headers?.["Highbay-Draft-Scope"]?.schema;
    if (result === "BrowserSession" && (draftScope?.type !== "string" || !draftScope.pattern)) {
      throw new Error(`${id} must return the draft scope header and its validation pattern`);
    }
    const failures = [];
    const failureRefs = new Set();
    for (const [code, failure] of Object.entries(op.responses)) {
      if (code.startsWith("2")) continue;
      if (!/^[345]\d\d$/.test(code)) {
        throw new Error(`${id}: unsupported failure status ${code}`);
      }
      for (const [mediaType, content] of Object.entries(failure.content || {})) {
        const schema = compactSchema(content.schema, `${id}.responses.${code}.${mediaType}`, failureRefs);
        // The standard body is already the transport fallback, independent
        // of status; only declared typed alternatives need a status check.
        if (schema.$ref !== `#/$defs/${tsName(ERROR_SCHEMA)}`) {
          failures.push({ status: Number(code), schema });
        }
      }
    }
    for (const component of failureRefs) refs.add(component);
    return { id, name, route, method, params, body, success: Number(status), result, draftScope, failures, failureRefs };
  });
}

// requestDeclaration renders the request type of one operation: its body
// payload and its path and query parameters as one flat object.
function requestDeclaration(op) {
  const typeName = `${pascal(op.name)}Request`;
  const fields = op.params.map(
    (p) => `${JSON.stringify(p.name)}${p.required ? "" : "?"}: ${tsType(p.schema)}`
  );
  if (op.body && fields.length > 0) {
    return `export type ${typeName} = ${op.body} & { ${fields.join("; ")} };`;
  }
  if (op.body) {
    return `export type ${typeName} = ${op.body};`;
  }
  if (fields.length > 0) {
    return `export interface ${typeName} {\n${fields.map((f) => `  ${f};`).join("\n")}\n}`;
  }
  return `export type ${typeName} = Record<string, never>;`;
}

// encoderSource renders the function that turns one operation's request into
// its address and JSON body.
function encoderSource(op) {
  const typeName = `${pascal(op.name)}Request`;
  const pathParams = op.params.filter((p) => p.in === "path");
  const queryParams = op.params.filter((p) => p.in === "query");
  const segments = op.route.split(/(\{[a-zA-Z0-9_]+\})/).filter((s) => s !== "");
  const pathExpr = segments
    .map((segment) => {
      const match = /^\{([a-zA-Z0-9_]+)\}$/.exec(segment);
      if (!match) {
        return JSON.stringify(segment);
      }
      if (!pathParams.some((p) => p.name === match[1])) {
        throw new Error(`${op.id}: path segment ${segment} has no path parameter`);
      }
      return `encodeURIComponent(String(request.${match[1]}))`;
    })
    .join(" + ");
  const lines = [`function encode${pascal(op.name)}(request: ${typeName}): EncodedRequest {`];
  let address = pathExpr;
  if (queryParams.length > 0) {
    lines.push("  const query = new URLSearchParams();");
    for (const p of queryParams) {
      const set = `query.set(${JSON.stringify(p.name)}, String(request.${p.name}));`;
      lines.push(p.required ? `  ${set}` : `  if (request.${p.name} !== undefined) {\n    ${set}\n  }`);
    }
    lines.push("  const search = query.toString();");
    address = `${pathExpr} + (search === "" ? "" : "?" + search)`;
  }
  let body = "undefined";
  if (op.body && pathParams.length + queryParams.length > 0) {
    const omitted = [...pathParams, ...queryParams].map((p) => `${p.name}: _${p.name}`).join(", ");
    lines.push(`  const { ${omitted}, ...payload } = request;`);
    body = "JSON.stringify(payload)";
  } else if (op.body) {
    body = "JSON.stringify(request)";
  } else if (op.params.length === 0) {
    lines[0] = `function encode${pascal(op.name)}(_request: ${typeName}): EncodedRequest {`;
  }
  lines.push(`  return { path: ${address}, body: ${body} };`);
  lines.push("}");
  return lines.join("\n");
}

// findWebSocketOperations locates each WebSocket upgrade operation declared by
// the views page and extracts its handshake parameters, x-goa-streaming-payload
// client frame schema, 101 Switching Protocols server frame schema, and failures.
function findWebSocketOperations(openApi, refs) {
  const byId = new Map();
  for (const [route, methods] of Object.entries(openApi.paths)) {
    for (const [method, op] of Object.entries(methods)) {
      byId.set(op.operationId, { route, method: method.toUpperCase(), op });
    }
  }
  return WEBSOCKET_OPERATIONS.map((id) => {
    const found = byId.get(id);
    if (!found) {
      throw new Error(`The views page opens WebSocket ${id}, which gen/http/openapi3.json does not declare`);
    }
    const { route, method, op } = found;
    if (method !== "GET") {
      throw new Error(`${id}: WebSocket upgrade must use GET, got ${method}`);
    }
    const name = id.split("#")[1];
    const params = (op.parameters || []).map((p) => {
      if (p.in !== "path" && p.in !== "query") {
        throw new Error(`${id}: unsupported ${p.in} parameter ${p.name}`);
      }
      return {
        name: p.name,
        in: p.in,
        required: Boolean(p.required),
        schema: compactSchema(p.schema, `${id}.parameters.${p.name}`, refs),
      };
    });
    const clientPayload = op["x-goa-streaming-payload"];
    const clientRef = refName(clientPayload?.$ref, `${id}.x-goa-streaming-payload`);
    refs.add(clientRef);
    const clientFrame = tsName(clientRef);

    const upgrade = op.responses?.["101"];
    if (!upgrade) {
      throw new Error(`${id} must declare a 101 Switching Protocols response`);
    }
    const serverSchema = upgrade.content?.["application/json"]?.schema;
    const serverRef = refName(serverSchema?.$ref, `${id}.responses.101`);
    refs.add(serverRef);
    const serverFrame = tsName(serverRef);

    const failures = [];
    const failureRefs = new Set();
    for (const [code, failure] of Object.entries(op.responses)) {
      if (code === "101") continue;
      if (!/^[345]\d\d$/.test(code)) {
        throw new Error(`${id}: unsupported failure status ${code}`);
      }
      for (const [mediaType, content] of Object.entries(failure.content || {})) {
        const schema = compactSchema(content.schema, `${id}.responses.${code}.${mediaType}`, failureRefs);
        if (schema.$ref !== `#/$defs/${tsName(ERROR_SCHEMA)}`) {
          failures.push({ status: Number(code), schema });
        }
      }
    }
    for (const component of failureRefs) refs.add(component);
    return { id, name, route, method, params, body: null, clientFrame, serverFrame, failures, failureRefs };
  });
}

// failureDecoderSource accepts the operation's declared bodies at their HTTP
// statuses, plus Goa's standard transport and unexpected-failure body.
function failureDecoderSource(op, mapName = "Operations") {
  const branches = op.failures.map(
    (failure) => `(status === ${failure.status} && matchesSchema(value, ${JSON.stringify(failure.schema)}))`
  );
  const statusParam = branches.length === 0 ? "_status" : "status";
  return `function decode${pascal(op.name)}Failure(${statusParam}: number, value: unknown): value is ${mapName}[${JSON.stringify(op.name)}]["failure"] {
  return is${tsName(ERROR_SCHEMA)}(value)${branches.map((branch) => ` ||\n    ${branch}`).join("")};
}`;
}

// generateTypesModule derives the page's typed routes and validators from
// the generated OpenAPI contract without writing an artifact.
export function generateTypesModule(openApi) {
  const components = openApi.components?.schemas || {};
  const refs = new Set([ERROR_SCHEMA]);
  const operations = findOperations(openApi, refs);
  const wsOperations = findWebSocketOperations(openApi, refs);

  // Compact every component reachable from the page's operations.
  const defs = {};
  const pending = [...refs];
  while (pending.length > 0) {
    const component = pending.shift();
    const name = tsName(component);
    if (defs[name]) {
      continue;
    }
    if (!components[component]) {
      throw new Error(`Missing component schema ${component}`);
    }
    const found = new Set();
    defs[name] = compactSchema(components[component], `components.schemas.${component}`, found);
    for (const next of found) {
      if (!defs[tsName(next)]) {
        pending.push(next);
      }
    }
  }
  // Both session operations return the same typed result to the workspace.
  const scopePatterns = new Set(operations.filter((op) => op.result === "BrowserSession").map((op) => op.draftScope.pattern));
  if (scopePatterns.size !== 1) throw new Error("Browser session operations disagree about the draft scope");
  const [scopePattern] = scopePatterns;
  defs.BrowserSession.properties.draft_scope = { type: "string" };
  defs.BrowserSession.required = [...defs.BrowserSession.required, "draft_scope"];
  const defNames = Object.keys(defs).sort();
  const results = [
    ...new Set([
      ...operations.map((op) => op.result).filter((result) => result !== null),
      ...wsOperations.map((op) => op.serverFrame),
      ...operations.flatMap((op) => [...op.failureRefs].map(tsName)),
      ...wsOperations.flatMap((op) => [...op.failureRefs].map(tsName)),
      tsName(ERROR_SCHEMA),
      // Browser drafts restore model choices, exact edit bases, and answers.
      "AcceptedDecisionAnswer",
      "DecisionSubmission",
      "RoleAgentModel",
      "DesignTextOrigin",
    ]),
  ].sort();

  return `// Code generated by ui/build.mjs from gen/http/openapi3.json; DO NOT EDIT.
//
// Package types declares the views page's view of the Highbay HTTP contract:
// the request and result types of each operation the page sends, the route
// table that addresses them, and validators for the JSON each one returns.

import { z } from "zod";

${defNames.map((name) => emitDeclaration(name, defs[name])).join("\n\n")}

${[...operations, ...wsOperations].map(requestDeclaration).join("\n\n")}

// Operations maps each operation the page sends to its request, result and
// validated failure bodies.
export interface Operations {
${operations
  .map((op) => {
    const failures = [...new Set([tsName(ERROR_SCHEMA), ...op.failures.map((failure) => tsType(failure.schema))])];
    return `  ${op.name}: { request: ${pascal(op.name)}Request; result: ${op.result ?? "undefined"}; failure: ${failures.join(" | ")} };`;
  })
  .join("\n")}
}

// OperationName names one operation the page sends.
export type OperationName = keyof Operations;

// WebSocketOperations maps each WebSocket upgrade operation to its handshake
// request, client-to-server frame, server-to-client frame, and failure bodies.
export interface WebSocketOperations {
${wsOperations
  .map((op) => {
    const failures = [...new Set([tsName(ERROR_SCHEMA), ...op.failures.map((failure) => tsType(failure.schema))])];
    return `  ${op.name}: { request: ${pascal(op.name)}Request; clientFrame: ${op.clientFrame}; serverFrame: ${op.serverFrame}; failure: ${failures.join(" | ")} };`;
  })
  .join("\n")}
}

// WebSocketOperationName names one WebSocket operation the page opens.
export type WebSocketOperationName = keyof WebSocketOperations;

// ServerFailure is a validated failure body returned to the page.
export type ServerFailure = Operations[OperationName]["failure"];

// EncodedRequest is a request's same-origin address and JSON body.
export interface EncodedRequest {
  // path is the address relative to the page's origin, including any query.
  path: string;
  // body is the JSON request body, or undefined when the operation has none.
  body: string | undefined;
}

// Route is how one operation is sent and its returned bodies are recognized.
export interface Route<K extends OperationName> {
  // method is the HTTP method.
  method: "GET" | "POST" | "PUT" | "PATCH" | "DELETE";
  // success is the HTTP status of a successful answer.
  success: number;
  // encode builds the operation's address and body from its request.
  encode: (request: Operations[K]["request"]) => EncodedRequest;
  // readHeaders joins declared response headers to the body before validation.
  readHeaders?: (headers: Headers, body: unknown) => unknown;
  // decode reports whether a parsed answer is the operation's result.
  decode: (value: unknown) => value is Operations[K]["result"];
  // decodeFailure validates a failure body against its declared HTTP status.
  decodeFailure: (status: number, value: unknown) => value is Operations[K]["failure"];
}

// WebSocketRoute encodes one WebSocket upgrade path and validates server frames.
export interface WebSocketRoute<K extends WebSocketOperationName> {
  // encode builds the WebSocket upgrade path and query string from its request.
  encode: (request: WebSocketOperations[K]["request"]) => EncodedRequest;
  // decodeFrame validates an incoming JSON frame from the server.
  decodeFrame: (value: unknown) => value is WebSocketOperations[K]["serverFrame"];
  // decodeFailure validates a handshake failure body against its HTTP status.
  decodeFailure: (status: number, value: unknown) => value is WebSocketOperations[K]["failure"];
}

${[...operations, ...wsOperations].map(encoderSource).join("\n\n")}

${operations.map((op) => failureDecoderSource(op, "Operations")).join("\n\n")}

${wsOperations.map((op) => failureDecoderSource(op, "WebSocketOperations")).join("\n\n")}

// readSessionHeaders accepts a draft scope only from the server's header.
function readSessionHeaders(headers: Headers, body: unknown): unknown {
  if (!isPlainObject(body) || "draft_scope" in body) return undefined;
  const scope = headers.get("Highbay-Draft-Scope");
  if (scope === null || !new RegExp(${JSON.stringify(scopePattern)}).test(scope)) return undefined;
  return { ...body, draft_scope: scope };
}

// ROUTES addresses every operation the page sends.
export const ROUTES: { [K in OperationName]: Route<K> } = {
${operations
  .map(
    (op) =>
      `  ${op.name}: { method: ${JSON.stringify(op.method)}, success: ${op.success}, encode: encode${pascal(op.name)}, ${op.result === "BrowserSession" ? "readHeaders: readSessionHeaders, " : ""}decode: ${op.result === null ? "isNoContent" : `is${op.result}`}, decodeFailure: decode${pascal(op.name)}Failure },`
  )
  .join("\n")}
};

// WEBSOCKET_ROUTES addresses every WebSocket stream the page opens.
export const WEBSOCKET_ROUTES: { [K in WebSocketOperationName]: WebSocketRoute<K> } = {
${wsOperations
  .map(
    (op) =>
      `  ${op.name}: { encode: encode${pascal(op.name)}, decodeFrame: is${op.serverFrame}, decodeFailure: decode${pascal(op.name)}Failure },`
  )
  .join("\n")}
};

interface JSONSchemaNode {
  type?: string;
  minimum?: number;
  maximum?: number;
  $ref?: string;
  enum?: string[];
  format?: "date-time" | "uuid";
  anyOf?: JSONSchemaNode[];
  required?: string[];
  additionalProperties?: boolean | JSONSchemaNode;
  items?: JSONSchemaNode;
  properties?: Record<string, JSONSchemaNode>;
}

const SCHEMA_DEFS: Record<string, JSONSchemaNode> = ${JSON.stringify(
    Object.fromEntries(defNames.map((name) => [name, defs[name]])),
    null,
    2
  )};

// dateTimeSchema checks the RFC3339 date/time values produced by Goa, including
// calendar dates and explicit seconds and timezone. Date.parse also checks
// numeric timezone offsets before the value is accepted.
const dateTimeSchema = z.string().datetime({ offset: true }).regex(
  /T\\d{2}:\\d{2}:\\d{2}(?:\\.\\d+)?(?:Z|[+-]\\d{2}:\\d{2})$/
);
const uuidSchema = z.uuid();

// isPlainObject reports whether v is a non-null, non-array JavaScript object.
export function isPlainObject(v: unknown): v is Record<string, unknown> {
  return Boolean(v) && typeof v === "object" && !Array.isArray(v);
}

// matchesSchema validates an unknown parsed value against a generated schema
// node, resolving references through SCHEMA_DEFS.
function matchesSchema(value: unknown, schema: JSONSchemaNode): boolean {
  if (schema.anyOf && !schema.anyOf.some((branch) => matchesSchema(value, branch))) {
    return false;
  }
  if (typeof schema.$ref === "string") {
    const target = SCHEMA_DEFS[schema.$ref.replace(/^#\\/\\$defs\\//, "")];
    return Boolean(target) && matchesSchema(value, target);
  }
  if (schema.type === "string") {
    if (typeof value !== "string") {
      return false;
    }
    if (
      schema.format === "date-time" &&
      (!dateTimeSchema.safeParse(value).success || !Number.isFinite(Date.parse(value)))
    ) {
      return false;
    }
    if (schema.format === "uuid" && !uuidSchema.safeParse(value).success) {
      return false;
    }
    return !Array.isArray(schema.enum) || schema.enum.includes(value);
  }
  if (schema.type === "boolean") {
    return typeof value === "boolean";
  }
  if (schema.type === "integer" || schema.type === "number") {
    return (
      typeof value === "number" &&
      Number.isFinite(value) &&
      (schema.type !== "integer" || Number.isInteger(value)) &&
      (schema.minimum === undefined || value >= schema.minimum) &&
      (schema.maximum === undefined || value <= schema.maximum)
    );
  }
  if (schema.type === "array") {
    return Array.isArray(value) && (!schema.items || value.every((item) => matchesSchema(item, schema.items!)));
  }
  if (schema.type === "object") {
    if (!isPlainObject(value)) {
      return false;
    }
    const props = schema.properties || {};
    for (const name of schema.required || []) {
      if (value[name] === undefined) {
        return false;
      }
    }
    for (const key of Object.keys(value)) {
      const propValue = value[key];
      if (Object.prototype.hasOwnProperty.call(props, key)) {
        if (!matchesSchema(propValue, props[key])) {
          return false;
        }
      } else if (schema.additionalProperties === false) {
        return false;
      } else if (isPlainObject(schema.additionalProperties)) {
        if (!matchesSchema(propValue, schema.additionalProperties)) {
          return false;
        }
      }
    }
    return true;
  }
  return Boolean(schema.anyOf);
}

${operations.some((op) => op.result === null)
    ? `// isNoContent validates the absence of a body declared by a 204 response.
export function isNoContent(value: unknown): value is undefined {
  return value === undefined;
}

`
    : ""}${results
  .map(
    (name) => `// is${name} validates a parsed answer against the generated ${name} schema.
export function is${name}(value: unknown): value is ${name} {
  return matchesSchema(value, { $ref: "#/$defs/${name}" });
}`
  )
  .join("\n\n")}
`;
}

const pageShell = `  <div id="highbay-workspace-root" data-session="starting">
    <a id="highbay-skip-link" class="highbay-skip-link" href="#highbay-workspace-view">Skip to the current stage</a>
    <p id="highbay-workspace-status" class="highbay-visually-hidden" role="status" aria-live="polite">Opening Highbay...</p>
    <div id="highbay-workspace-notices"></div>
    <div id="highbay-workspace-view" data-stage="starting" tabindex="-1"></div>
  </div>`;

// verifyVendoredModelViewer reads the Model viewer shipped with the browser. It
// refuses a version other than the Go module pin, and a viewer or font file
// that "mdl viewer-bundle" did not write.
export function verifyVendoredModelViewer(directory = path.join(__dirname, "src", "model-viewer")) {
  const manifest = JSON.parse(fs.readFileSync(path.join(directory, "manifest.json"), "utf8"));
  const goMod = fs.readFileSync(path.join(repoRoot, "go.mod"), "utf8");
  const version = goMod.match(/^\s*goa\.design\/model\s+(\S+)/m)?.[1];
  if (version === undefined || manifest.modelVersion !== version) {
    throw new Error(`ui/src/model-viewer targets ${manifest.modelVersion}; go.mod selects ${version ?? "no Model version"}.`);
  }
  for (const [name, digest] of [["model-viewer.js", manifest.sha256], ["model-viewer-font.js", manifest.fontSha256]]) {
    const module = fs.readFileSync(path.join(directory, name));
    if (crypto.createHash("sha256").update(module).digest("hex") !== digest) {
      throw new Error(`ui/src/model-viewer/${name} does not match its manifest checksum.`);
    }
  }
  const license = fs.readFileSync(path.join(directory, "LICENSE.elk.txt"), "utf8");
  if (!license.includes("Eclipse Public License - v 2.0") || license.includes("-->")) {
    throw new Error("ui/src/model-viewer/LICENSE.elk.txt must contain the Eclipse Public License 2.0 as embeddable text.");
  }
  return { version, digest: manifest.sha256, license };
}

// stripLineIndentation removes leading whitespace from every line. It is
// safe only while no string literal spans lines in the bundle text — the
// bundle build lowers template literals (the supported setting in
// buildArtifacts), so today leading whitespace is printer indentation
// only. indentationStripIsSafe proves that for each build instead of
// trusting the setting.
export function stripLineIndentation(js) {
  return js.split("\n").map((line) => line.replace(/^[ \t]+/, "")).join("\n");
}

// indentationStripIsSafe reports whether stripping line-leading
// indentation from rawJs preserves the bundle exactly: both forms are
// re-minified with identical esbuild settings and must come out
// byte-identical. The re-minification deliberately does not lower
// template literals, so a multi-line template string keeps its exact
// content and any indentation inside it shows up as a difference. It
// drops comments in both forms so the comparison judges code, not
// comment text (indentation inside a block comment is not semantics; the
// served bundle keeps its license comments via the bundle build's own
// setting). The build fails unless this holds, so dropping the lowering
// setting later cannot silently rewrite template strings.
export async function indentationStripIsSafe(rawJs) {
  const reminify = async (text) => (await esbuild.build({
    stdin: { contents: text, resolveDir: __dirname, loader: "js" },
    bundle: false,
    write: false,
    platform: "browser",
    format: "iife",
    target: ["es2020"],
    minifyIdentifiers: false,
    minifySyntax: true,
    minifyWhitespace: true,
    legalComments: "none",
    logLevel: "silent",
  })).outputFiles[0].text;
  const [stripped, unstripped] = await Promise.all([
    reminify(stripLineIndentation(rawJs)),
    reminify(rawJs),
  ]);
  return stripped === unstripped;
}

// inlineScriptText returns the exact text placed between the views page's
// <script> tags. It strips each line's leading indentation (about a fifth
// of the bundle's kept line breaks; buildArtifacts proves the strip
// semantics-preserving first, via indentationStripIsSafe). It escapes
// every "</script" sequence so the inline script is never prematurely
// closed by the HTML parser, and it refuses text holding a carriage
// return or NUL, which browser line-ending normalization would change
// before hashing. internal/controlplane relies on the escape: at init it
// extracts this text as everything between the first <script> tag and the
// page's only </script> and digests it for the Content-Security-Policy
// header, so an unescaped second closing tag would fail server startup.
// ui/build_test.mjs pins the escape and the trim.
export function inlineScriptText(rawJs) {
  const trimmedJs = stripLineIndentation(rawJs);
  const safeJs = trimmedJs.replace(/<\/script/gi, "<\\/script");
  const scriptText = `\n  ${safeJs}\n  `;
  if (/[\r\0]/.test(scriptText)) {
    throw new Error("the views page script contains a carriage return or NUL character");
  }
  return scriptText;
}

// stripModuleHeaders drops the per-module header comments esbuild stamps
// into unminified bundles (`// node_modules/react/index.js` in script,
// `/* src/styles/base.css */` in styles). Each header names the module's
// resolved path, which depends on where node_modules really lives: the
// same sources built through a symlinked node_modules produce headers
// like `// ../other-clone/ui/node_modules/react/index.js`, so views.html
// would differ by checkout and fail its freshness check there. A line is
// a header when its comment text is exactly a metafile input path or
// ends with "/" plus one (the resolved-relative form), so real comments
// are never removed by shape-guessing. The bundle then depends only on
// sources and the lockfile. The headers appear only while whitespace is
// kept (minifyWhitespace), which the mergeable bundle requires.
function stripModuleHeaders(text, metafile, prefix, suffix) {
  const keys = Object.keys(metafile.inputs);
  return text.split("\n").filter((line) => {
    const trimmed = line.trim();
    if (!trimmed.startsWith(prefix) || (suffix && !trimmed.endsWith(suffix))) return true;
    const named = trimmed.slice(prefix.length, suffix ? -suffix.length : undefined);
    return !keys.some((key) => named === key || named.endsWith(`/${key}`));
  }).join("\n");
}

// normalizeWrapperKeys rewrites the resolved-path keys esbuild stamps on
// CommonJS module wrappers (`"ui/node_modules/react/index.js"(exports,
// module) {`) to the path relative to this ui directory, for the same
// reason headers are dropped: through a symlinked node_modules the key
// becomes a checkout-specific relative path, so the bundle would differ
// by checkout. The metafile keys carry the same resolved form, so the
// canonical form is derived from the path itself: everything up to the
// ui directory's segment (`…/ui/node_modules/…`, `…/ui/src/…`, or a
// leading `ui/`) is discarded. Only a quoted path immediately called
// with wrapper parameters and naming a metafile input is rewritten.
function normalizeWrapperKeys(text, metafile) {
  const keys = Object.keys(metafile.inputs);
  const canonical = (named) => {
    for (const marker of ["/ui/node_modules/", "/ui/src/"]) {
      const at = named.lastIndexOf(marker);
      if (at >= 0) return named.slice(at + "/ui/".length);
    }
    if (named.startsWith("ui/node_modules/") || named.startsWith("ui/src/")) return named.slice("ui/".length);
    return named;
  };
  return text.replace(/"([^"\n]+)"(?=\((?:exports|module|__require))/g, (whole, named) => {
    const known = keys.some((candidate) => named === candidate || named.endsWith(`/${candidate}`) || candidate.endsWith(`/${canonical(named)}`));
    return known ? `"${canonical(named)}"` : whole;
  });
}

async function buildArtifacts() {
  checkWorkspaceArchitecture(__dirname, pageShell);
  const viewer = verifyVendoredModelViewer();
  const generatedTypesTs = generateTypesModule(JSON.parse(fs.readFileSync(openApiPath, "utf8")));
  if (!checkOnly) {
    fs.writeFileSync(typesTsPath, generatedTypesTs, "utf8");
  }

  // Bundle the workspace's ordered layers into the single embedded style element.
  const cssBundle = await esbuild.build({
    absWorkingDir: __dirname,
    entryPoints: ["src/styles/index.css"],
    bundle: true,
    write: false,
    metafile: true,
    // As with the script bundle below: keep syntax minification but keep
    // line breaks and leave identifiers alone, so unrelated stylesheet
    // changes touch different lines of views.html and merge without
    // conflict.
    minifyIdentifiers: false,
    minifySyntax: true,
    minifyWhitespace: false,
  });
  const stylesCss = stripModuleHeaders(cssBundle.outputFiles[0].text.trim(), cssBundle.metafile, "/* ", " */");
  // Browser chrome takes literal colors, so use the same canvas palette as the page.
  const canvasPalette = /--bg:\s*light-dark\(\s*(#[\da-f]{3,8}),\s*(#[\da-f]{3,8})\s*\)/i.exec(stylesCss);
  if (canvasPalette === null) throw new Error("tokens.css must define both canvas colors");
  const [, lightCanvas, darkCanvas] = canvasPalette;

  const appBundle = await esbuild.build({
    entryPoints: [path.join(__dirname, "src/app.tsx")],
    bundle: true,
    write: false,
    metafile: true,
    platform: "browser",
    format: "iife",
    target: ["es2020"],
    // Keep library style strings on one physical line in the embedded script.
    supported: { "template-literal": false },
    // Keep line breaks while minifying syntax, and do not minify
    // identifiers: the bundle then spans many lines, so unrelated UI
    // changes touch different lines of views.html and Git can merge them
    // instead of conflicting on one shared line. Identifier minification
    // renamed symbols across the whole bundle whenever one was added, so
    // any two UI changes conflicted on views.html despite spanning lines.
    // Scope-hoisted name collisions can still be renumbered (a second
    // module-level `state` becomes `state2`); ui/build_test.mjs measures
    // that residual cascade instead of assuming it away.
    minifyIdentifiers: false,
    minifySyntax: true,
    minifyWhitespace: false,
    legalComments: "inline",
    define: {
      "process.env.NODE_ENV": '"production"',
    },
  });

  const rawJs = normalizeWrapperKeys(stripModuleHeaders(appBundle.outputFiles[0].text.trim(), appBundle.metafile, "// ", ""), appBundle.metafile);
  if (!(await indentationStripIsSafe(rawJs))) {
    throw new Error("stripping bundle indentation would change the script text (a multi-line string literal spans lines); refusing to build");
  }
  const scriptText = inlineScriptText(rawJs);
  // The page is a fixed shell with no project data. Its security policy is
  // sent by the server as a response header (internal/controlplane/views.go).
  const html = `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1" />
  <meta name="color-scheme" content="light dark" />
  <meta name="theme-color" media="(prefers-color-scheme: light)" content="${lightCanvas}" />
  <meta name="theme-color" media="(prefers-color-scheme: dark)" content="${darkCanvas}" />
  <meta name="highbay-model-viewer" content="${viewer.version} ${viewer.digest}" />
  <!-- ELK license from the pinned Model viewer
${viewer.license}  -->
  <title>Highbay</title>
  <style>
${stylesCss}
  </style>
</head>
<body>
${pageShell}
  <script>${scriptText}</script>
</body>
</html>
`;

  if (checkOnly) {
    const existingTypes = fs.existsSync(typesTsPath)
      ? fs.readFileSync(typesTsPath, "utf8")
      : "";
    const existingHtml = fs.existsSync(viewsHtmlPath)
      ? fs.readFileSync(viewsHtmlPath, "utf8")
      : "";
    if (existingTypes !== generatedTypesTs) {
      console.error("ERROR: ui/src/types.ts is out of date with gen/http/openapi3.json.");
      process.exit(1);
    }
    if (existingHtml !== html) {
      console.error("ERROR: internal/controlplane/views.html is out of date with ui/src.");
      process.exit(1);
    }
    console.log("OK: types.ts and views.html are up to date.");
    return;
  }

  fs.mkdirSync(path.dirname(viewsHtmlPath), { recursive: true });
  fs.writeFileSync(viewsHtmlPath, html, "utf8");
  console.log(
    `Built types.ts (${Buffer.byteLength(generatedTypesTs)} bytes) and views.html (${Buffer.byteLength(html)} bytes).`
  );
}

// Node resolves module URLs through symlinks, while argv may retain an alias
// such as macOS /var instead of /private/var. Compare the same physical file.
if (process.argv[1] && fs.existsSync(process.argv[1]) &&
    fs.realpathSync(process.argv[1]) === fs.realpathSync(fileURLToPath(import.meta.url))) {
  buildArtifacts().catch((err) => {
    console.error(err);
    process.exit(1);
  });
}
