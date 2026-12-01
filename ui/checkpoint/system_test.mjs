// These tests check what the System (C4) and Design Doc views read from a
// Studio snapshot: the views and elements of the model, which generated
// client a relationship uses, the documents and the references in them,
// where a reference leads, how an option of a decision is drawn on the
// diagram, and what a walk highlights. They run the TypeScript modules of
// src/studio as the page bundles them.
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

const system = load("src/studio/system-model.ts");
const docs = load("src/studio/doc-refs.ts");
const previews = load("src/studio/option-preview.ts");
const walk = load("src/studio/step-through.ts");
const { STUDIO_FIXTURES } = load("src/fixtures/index.ts");

test("the System view offers the views the model declares, the services first", () => {
  const studio = STUDIO_FIXTURES["6_ready_to_agree"].studio;
  const views = system.modelViews(studio.model_json);
  // The fixture's views have no title: each is titled by its kind.
  assert.deepEqual(views, [
    { key: "landscape", title: "Landscape", kind: "landscape" },
    { key: "containers", title: "Containers", kind: "containers" },
  ]);
  assert.equal(system.defaultView(views), "containers");
  // A view keeps a title of its own; a design without a container view
  // opens on its first view.
  const model = JSON.parse(studio.model_json);
  model.views.containerViews = [];
  model.views.systemLandscapeViews[0].title = "The incident platform and its neighbors";
  const only = system.modelViews(JSON.stringify(model));
  assert.deepEqual(only, [{ key: "landscape", title: "The incident platform and its neighbors", kind: "landscape" }]);
  assert.equal(system.defaultView(only), "landscape");
  // No model, or text that is not one, has no view.
  for (const text of ["", "not json", "[]", "{}", '{"views": []}']) {
    assert.deepEqual(system.modelViews(text), [], text);
  }
  assert.equal(system.defaultView([]), undefined);
});

test("a view draws the elements and relationships it lists, not the system it is about", () => {
  const studio = STUDIO_FIXTURES["8_verified_day2_diff"].studio;
  assert.deepEqual(system.viewsDrawing(studio.model_json, "intake"), ["containers"]);
  assert.deepEqual(system.viewsDrawing(studio.model_json, "read_spans_mcp"), ["containers"]);
  // The container view draws the system it is about as its boundary.
  assert.deepEqual(system.viewsDrawing(studio.model_json, "incident_platform"), ["landscape"]);
  assert.deepEqual(system.viewsDrawing(studio.model_json, "oncall_engineer"), ["landscape", "containers"]);
  assert.deepEqual(system.viewsDrawing(studio.model_json, "no_such_key"), []);
  // Also when the container view lists its system among its elements.
  const listed = JSON.parse(studio.model_json);
  const containers = listed.views.containerViews[0];
  containers.elements.push({ id: containers.softwareSystemId });
  assert.deepEqual(system.viewsDrawing(JSON.stringify(listed), "incident_platform"), ["landscape"]);
  // A context view draws the system it is about as its central element.
  listed.views.systemContextViews = [
    { key: "context", softwareSystemId: containers.softwareSystemId, elements: [{ id: containers.softwareSystemId }] },
  ];
  assert.deepEqual(system.viewsDrawing(JSON.stringify(listed), "incident_platform"), ["landscape", "context"]);
  assert.deepEqual(system.viewsDrawing("", "intake"), []);
});

test("a key of the diagram names an element or a relationship of the model", () => {
  const studio = STUDIO_FIXTURES["6_ready_to_agree"].studio;
  const index = system.indexModel(studio.model_json);
  assert.deepEqual(index.element("intake"), {
    key: "intake",
    name: "Incident Intake",
    kind: "container",
    description: "Receives alert webhooks, streams live SSE incident timelines, and serves bounded error-span MCP tools.",
    technology: "Go and Goa v3",
    parent: "incident_platform",
    external: false,
    instanceOf: undefined,
  });
  // People and systems belong to no other element; a system is outside or
  // not.
  assert.equal(index.element("oncall_engineer")?.kind, "person");
  assert.equal(index.element("oncall_engineer")?.parent, undefined);
  assert.equal(index.element("deploy_controller")?.kind, "system");
  assert.equal(index.element("deploy_controller")?.parent, undefined);
  assert.equal(index.element("deploy_controller")?.external, true);
  assert.equal(index.element("incident_platform")?.external, false);
  // The relationships from one element to another, by their keys.
  assert.deepEqual(index.between("commander", "correlator").map((relationship) => relationship.key), ["read_correlation"]);
  assert.deepEqual(index.between("intake", "commander"), []);
  // A relationship is found by its key and names both of its ends.
  const published = index.relationship("pub_incident_opened");
  assert.equal(published?.description, "Publishes incident.opened events");
  assert.equal(published?.technology, "Pulse Stream");
  assert.equal(published?.source.key, "intake");
  assert.equal(published?.destination.key, "correlator");
  // What a relationship carries: the protocol and operations of a call, or
  // the streams and pools it uses.
  assert.deepEqual(published?.streams, ["incident_events"]);
  assert.deepEqual(published?.pools, []);
  assert.deepEqual(published?.calls, []);
  const read = index.relationship("read_correlation");
  assert.deepEqual([read?.transport, read?.calls, read?.streams], ["grpc", ["get_correlation"], []]);
  const correlated = index.relationship("pub_incident_correlated");
  assert.deepEqual([correlated?.streams, correlated?.pools], [["incident_events"], ["diagnostic_jobs"]]);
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

test("a document's text is cut at the references the server found in it, read as the server reads them", () => {
  const ref = (kind, target) => ({ file: "docs/design/index.md", line: 1, kind, target });
  const listed = [
    ref("service", "intake"),
    ref("service", "intake_api"),
    ref("method", "intake.ingest_alert"),
    ref("event", "incident_events.incident.opened"),
    ref("flow", "triage_"),
  ];
  const cut = (text, inCode = false) =>
    docs.docParts(text, listed, inCode).map((part) => (typeof part === "string" ? part : docs.refToken(part)));
  // A reference ends where its target does; a trailing ".", "-" or "/" is
  // punctuation.
  assert.deepEqual(cut("Via @method:intake.ingest_alert, @service:intake_api and @service:intake."), [
    "Via ",
    "@method:intake.ingest_alert",
    ", ",
    "@service:intake_api",
    " and ",
    "@service:intake",
    ".",
  ]);
  assert.deepEqual(cut("(@service:intake/) and @event:incident_events.incident.opened-"), [
    "(",
    "@service:intake",
    "/) and ",
    "@event:incident_events.incident.opened",
    "-",
  ]);
  // Underscores that close emphasis end the target; a name the server
  // listed with a trailing underscore keeps it.
  assert.deepEqual(cut("_@service:intake_ and _see @service:intake_api_"), [
    "_",
    "@service:intake",
    "_ and _see ",
    "@service:intake_api",
    "_",
  ]);
  assert.deepEqual(cut("Run @flow:triage_."), ["Run ", "@flow:triage_", "."]);
  // Code has no emphasis: what the server did not list as written stays
  // text there.
  assert.deepEqual(cut("@service:intake_", true), ["@service:intake_"]);
  // A longer name is another target, not this one cut short.
  assert.deepEqual(cut("See @service:intake-worker and @service:intakes."), ["See @service:intake-worker and @service:intakes."]);
  // An escaped "@", an e-mail address or a path, and a web address are text.
  for (const text of [
    "\\@service:intake",
    "ops@service:intake",
    "a/@service:intake",
    "https://example.com/?x=@service:intake",
    "www.example.com/@service:intake",
  ]) {
    assert.deepEqual(cut(text), [text], text);
  }
  // In code a backslash escapes nothing; two backslashes escape nothing.
  assert.deepEqual(cut("\\@service:intake", true), ["\\", "@service:intake"]);
  assert.deepEqual(cut("\\\\@service:intake"), ["\\\\", "@service:intake"]);
  // What the server did not list stays text, whatever it looks like.
  assert.deepEqual(cut("See @flow:checkout."), ["See @flow:checkout."]);
  assert.deepEqual(cut(""), []);
});

test("a reference leads to what it names in the design", () => {
  const studio = structuredClone(STUDIO_FIXTURES["6_ready_to_agree"].studio);
  const resolve = (kind, target) => docs.resolveRef(studio, { kind, target });
  const onDiagram = (key) => ({ view: "system", selectedKey: key });
  assert.deepEqual(resolve("service", "intake"), { label: "Incident Intake", known: true, place: onDiagram("intake") });
  assert.deepEqual(resolve("method", "intake.ingest_alert"), { label: "intake.ingest_alert", known: true, place: onDiagram("intake") });
  const [commanderClient] = studio.service_contracts.find((contract) => contract.service_key === "commander").clients;
  assert.deepEqual(resolve("client", "commander." + commanderClient.package_name), {
    label: "commander." + commanderClient.package_name,
    known: true,
    place: onDiagram("commander"),
  });
  assert.deepEqual(resolve("flow", "auto_triage_and_rollback"), {
    label: studio.flows[0].title,
    known: true,
    place: { view: "flows", flowKey: "auto_triage_and_rollback" },
  });
  // An event is a topic of a stream or a job of a pool. It leads to the
  // first service that publishes or subscribes to the topic, or hands over
  // or runs the job.
  assert.deepEqual(resolve("event", "incident_events.incident.opened"), {
    label: "incident.opened",
    known: true,
    place: onDiagram("intake"),
  });
  assert.deepEqual(resolve("event", "diagnostic_jobs.diff_recent_deploy"), {
    label: "diff_recent_deploy",
    known: true,
    place: onDiagram("correlator"),
  });
  // A topic only subscribed to leads to its subscriber.
  for (const contract of studio.service_contracts) {
    contract.publishes = contract.publishes.filter((use) => use.topic !== "incident.opened");
  }
  assert.deepEqual(resolve("event", "incident_events.incident.opened").place, onDiagram("correlator"));
  // A topic no service uses is known and leads nowhere.
  for (const contract of studio.service_contracts) {
    contract.subscribes = contract.subscribes.filter((use) => use.topic !== "incident.opened");
  }
  assert.deepEqual(resolve("event", "incident_events.incident.opened"), { label: "incident.opened", known: true, place: undefined });
  // What the design does not have keeps its name and is unknown.
  for (const [kind, target] of [
    ["service", "billing"],
    ["method", "intake.no_such_method"],
    ["method", "billing.charge"],
    ["client", "commander.billing"],
    ["event", "incident_events.no.such.topic"],
    ["event", "no_such_stream.incident.opened"],
    ["flow", "checkout"],
  ]) {
    assert.deepEqual(resolve(kind, target), { label: target, known: false }, kind + ":" + target);
  }
});

test("the document of a symbol is its service's specification first", () => {
  const studio = structuredClone(STUDIO_FIXTURES["6_ready_to_agree"].studio);
  const symbol = "@method:intake.ingest_alert";
  const mention = (file) => ({ file, line: 1, kind: "method", target: "intake.ingest_alert" });
  studio.design_docs.refs = [mention("docs/design/index.md")];
  assert.equal(docs.docOfSymbol(studio, symbol), "docs/design/index.md");
  studio.design_docs.refs.push(mention(studio.design_docs.service_docs.intake));
  assert.equal(docs.docOfSymbol(studio, symbol), studio.design_docs.service_docs.intake);
  assert.equal(docs.docOfSymbol(studio, "@method:intake.no_such_method"), undefined);
});

test("a relationship uses the generated clients that carry what it carries", () => {
  const studio = STUDIO_FIXTURES["6_ready_to_agree"].studio;
  const index = system.indexModel(studio.model_json);
  const clients = (key) => {
    const relationship = index.relationship(key);
    const caller = studio.service_contracts.find((contract) => contract.service_key === relationship.source.key);
    return caller.clients.filter((client) => system.carries(relationship, client)).map((client) => client.package_name);
  };
  const client = (service, target) =>
    studio.service_contracts.find((contract) => contract.service_key === service).clients.find((item) => item.target_key === target)
      .package_name;
  // A call uses the client of its protocol that wraps one of its operations.
  assert.deepEqual(clients("read_correlation"), [client("commander", "correlator")]);
  assert.deepEqual(clients("read_spans_mcp"), [client("commander", "intake")]);
  // An event stream uses the stream's client, not a call client to the
  // same service.
  assert.deepEqual(clients("pub_incident_opened"), [client("intake", "incident_events")]);
  assert.deepEqual(clients("pub_mitigation_completed"), []);
  // A relationship to an outside system uses that system's client.
  assert.deepEqual(clients("exec_rollback"), [client("commander", "deploy_controller")]);

  // Each kind of client against a relationship that does not carry it.
  const destination = { key: "correlator", external: false };
  const relationship = (extra) => ({ destination, transport: undefined, calls: [], streams: [], pools: [], ...extra });
  const of = (kind, target_key, operations = []) => ({ kind, target_key, operations, package_name: "p", caller_service: "c", doc_symbol: "" });
  const pairs = [
    [relationship({ pools: ["diagnostic_jobs"] }), of("pulse_stream", "incident_events")],
    [relationship({ streams: ["incident_events"] }), of("pulse_pool", "diagnostic_jobs")],
    [relationship({ transport: "http", calls: ["get_correlation"] }), of("grpc", "correlator", ["get_correlation"])],
    [relationship({ transport: "grpc", calls: ["get_correlation"] }), of("grpc", "correlator", ["list_correlations"])],
    [relationship({ transport: "grpc", calls: ["get_correlation"] }), of("grpc", "intake", ["get_correlation"])],
    [relationship({}), of("external", "correlator")],
  ];
  for (const [relationship, client] of pairs) {
    assert.equal(system.carries(relationship, client), false, client.kind + " " + JSON.stringify(relationship));
  }
});

test("a deployment's nodes and container instances are elements of the model", () => {
  const studio = STUDIO_FIXTURES["6_ready_to_agree"].studio;
  const model = JSON.parse(studio.model_json);
  const intake = model.model.softwareSystems.flatMap((item) => item.containers ?? []).find((item) => item.key === "intake");
  model.model.deploymentNodes = [
    {
      id: "dn1",
      key: "production",
      name: "Production",
      environment: "Production",
      children: [
        {
          id: "dn2",
          name: "Cluster",
          technology: "Kubernetes",
          environment: "Production",
          infrastructureNodes: [{ id: "in1", key: "gateway", name: "Gateway", environment: "Production" }],
          containerInstances: [{ id: "ci1", containerId: intake.id, instanceId: 1, environment: "Production" }],
        },
      ],
    },
  ];
  const index = system.indexModel(JSON.stringify(model));
  assert.deepEqual(
    ["production", "dn2", "gateway", "ci1"].map((key) => [index.element(key)?.kind, index.element(key)?.parent]),
    [
      ["deployment", undefined],
      ["deployment", "production"],
      ["infrastructure", "dn2"],
      ["instance", "dn2"],
    ]
  );
  // An instance is named after the container it runs and points to it.
  assert.equal(index.element("ci1")?.name, "Incident Intake");
  assert.equal(index.element("ci1")?.instanceOf, "intake");
});

test("a relationship between container instances uses the clients of the relationship it copies", () => {
  const studio = STUDIO_FIXTURES["6_ready_to_agree"].studio;
  const model = JSON.parse(studio.model_json);
  const containers = model.model.softwareSystems.flatMap((item) => item.containers ?? []);
  const commander = containers.find((item) => item.key === "commander");
  const correlator = containers.find((item) => item.key === "correlator");
  const linked = commander.relationships.find((item) => item.key === "read_correlation");
  // The model copies the relationship onto the instances with its
  // description and technology, and names the one it copies.
  const copy = { id: "rci", destinationId: "ci-correlator", description: linked.description, technology: linked.technology, linkedRelationshipId: linked.id };
  model.model.deploymentNodes = [
    {
      id: "dn1",
      key: "production",
      name: "Production",
      environment: "Production",
      containerInstances: [
        { id: "ci-commander", containerId: commander.id, instanceId: 1, environment: "Production", relationships: [copy] },
        { id: "ci-correlator", containerId: correlator.id, instanceId: 1, environment: "Production" },
      ],
    },
  ];
  const index = system.indexModel(JSON.stringify(model));
  const original = index.relationship("read_correlation");
  const instances = index.relationship("rci");
  assert.equal(instances.transport, original.transport);
  assert.deepEqual(instances.calls, original.calls);
  assert.equal(system.containerOf(instances.source), "commander");
  assert.equal(system.containerOf(instances.destination), "correlator");
  assert.equal(system.containerOf(original.source), "commander");
  const caller = studio.service_contracts.find((contract) => contract.service_key === "commander");
  const used = (relationship) => caller.clients.filter((client) => system.carries(relationship, client)).map((client) => client.package_name);
  assert.deepEqual(used(instances), used(original));
  assert.equal(used(instances).length, 1);
});

test("a walk highlights the services and relationships of the steps happening", () => {
  const studio = STUDIO_FIXTURES["6_ready_to_agree"].studio;
  const flowKey = studio.flows[0].key;
  const [run] = walk.traceRuns(studio, flowKey);
  const expected = (position) =>
    new Set(
      run.ticks[position].steps.flatMap((cue) => [...(cue.container_key ? [cue.container_key] : []), ...cue.c4_edge_keys])
    );
  for (const position of [0, 1, run.ticks.length - 1]) {
    assert.deepEqual(walk.walkHighlights(studio, { flowKey, place: { run: run.id, position } }), expected(position), String(position));
  }
  assert.ok(expected(1).size > 0, "the fixture's walk names something to highlight");
  // No walk, or a walk of a flow that has none, highlights nothing.
  assert.equal(walk.walkHighlights(studio, null).size, 0);
  assert.equal(walk.walkHighlights(studio, { flowKey: "no_such_flow", place: { run: run.id, position: 0 } }).size, 0);
});

test("an option proposes only the calls the model does not have, and marks only the calls it names", () => {
  const studio = STUDIO_FIXTURES["6_ready_to_agree"].studio;
  const preview = (...deltas) => previews.optionPreview(studio, deltas);
  // The commander already reads correlation bundles over gRPC: nothing to
  // propose, and nothing left unshown.
  assert.deepEqual(preview({ op: "adds_call", target: "commander", detail: "correlator", transport: "grpc", operation: "get_correlation" }), {
    proposed: { elements: [], relationships: [] },
    diffMarks: {},
    unshown: [],
  });
  // Another operation between the same two services is a new call.
  assert.equal(
    preview({ op: "adds_call", target: "commander", detail: "correlator", operation: "list_correlations" }).proposed.relationships.length,
    1
  );
  // The commander reaches the intake twice: over MCP, and by publishing to
  // the incident stream. A change naming the MCP operation or protocol marks
  // only the MCP call.
  assert.deepEqual(preview({ op: "changes_call", target: "commander", detail: "intake", operation: "read_error_spans" }).diffMarks, {
    read_spans_mcp: "changed",
  });
  assert.deepEqual(preview({ op: "removes_call", target: "commander", detail: "intake", transport: "mcp" }).diffMarks, {
    read_spans_mcp: "removed",
  });
  assert.deepEqual(Object.keys(preview({ op: "changes_call", target: "commander", detail: "intake" }).diffMarks).sort(), [
    "pub_mitigation_completed",
    "read_spans_mcp",
  ]);
  // Without a service in the snapshot, a new service goes into the first
  // system of the model that is not outside.
  const bare = { ...studio, service_contracts: [] };
  assert.equal(previews.optionPreview(bare, [{ op: "adds_container", target: "ledger" }]).proposed.elements[0].parentKey, "incident_platform");
});
