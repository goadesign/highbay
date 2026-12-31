// The selected case and branch identify the evaluated trace and diagram to show.
import type { DesignPosition, WalkPath, WalkPosition } from "./journey";
import { agreementBlockerPersonText } from "./roles";
import type { StudioAgreementBlocker, StudioChange, StudioDesignDiagnostic, StudioFlow, StudioSnapshot, TraceTick } from "../types";

// startFlow opens the flow and lets its evaluated paths determine the default.
export function startFlow(flow: StudioFlow): Extract<WalkPosition, { kind: "flow" }> {
  return { kind: "flow", flowKey: flow.key };
}

// proposalWalkFlows lists the changed flows, or all flows when the reader
// explicitly opened an unchanged flow from the proposal.
export function proposalWalkFlows(snapshot: StudioSnapshot, walk: WalkPosition): StudioFlow[] {
  const changed = new Set(snapshot.proposal_flow_keys);
  return walk.kind === "flow" && !changed.has(walk.flowKey)
    ? snapshot.flows : snapshot.flows.filter(flow => changed.has(flow.key));
}

// designPath reads a flow's main trace or an exact authored case or branch.
// A link without a path starts on the evaluated main path, then the first
// evaluated example or branch in authored order.
export function designPath(flow: StudioFlow, ticks: TraceTick[], selection?: WalkPath) {
  const flowTicks = ticks.filter((tick) => tick.flow_key === flow.key);
  const main = flowTicks.filter((tick) => tick.branch_label === undefined && tick.example_key === undefined);
  let path = selection;
  if (path === undefined && main.length === 0) {
    const example = flow.examples.find((item) => flowTicks.some((tick) =>
      tick.branch_label === item.branch_label && tick.example_key === item.key,
    ));
    if (example !== undefined) {
      path = { kind: "example", key: example.key };
    } else {
      const branch = flow.branches.find((item) => flowTicks.some((tick) =>
        tick.branch_label === item.label && tick.example_key === undefined,
      ));
      if (branch !== undefined) path = { kind: "branch", key: branch.label };
    }
  }
  const example = path?.kind === "example" ? flow.examples.find((item) => item.key === path.key) : undefined;
  const branch = path?.kind === "branch" ? flow.branches.find((item) => item.label === path.key) : undefined;
  if (path !== undefined && example === undefined && branch === undefined) return undefined;
  const selectedBranch = example?.branch_label ?? branch?.label;
  return {
    example,
    branch: selectedBranch,
    hasMainTrace: main.length > 0,
    viewKey: example !== undefined ? example.diagram_view_key : branch !== undefined ? branch.diagram_view_key : flow.diagram_view_key,
    ticks: path === undefined ? main : flowTicks.filter((tick) => tick.branch_label === selectedBranch && tick.example_key === example?.key),
  };
}

// designPathForStep keeps the selected path when it shows the step. An
// unqualified link opens the authored trunk or branch, or an evaluated case.
export function designPathForStep(flow: StudioFlow, ticks: TraceTick[], stepKey: string, selection?: WalkPath) {
  const step = flow.steps.find((item) => item.key === stepKey);
  if (step === undefined) return undefined;
  const branch = step.branch_label === undefined ? undefined : { kind: "branch" as const, key: step.branch_label };
  const hasStep = (tick: TraceTick) => tick.steps.some((item) => item.step_key === stepKey);
  if (selection !== undefined) {
    const selectedPath = designPath(flow, ticks, selection);
    const selectedTick = selectedPath?.ticks.find(hasStep);
    if (selectedTick !== undefined) return { step, path: selectedPath, tick: selectedTick };
  }
  const path = designPath(flow, ticks, branch);
  const tick = path?.ticks.find(hasStep);
  if (tick !== undefined) return { step, path, tick };
  const matches = ticks.filter((candidate) => candidate.flow_key === flow.key && hasStep(candidate));
  const example = flow.examples.find((item) => matches.some((candidate) => candidate.example_key === item.key));
  const alternate = flow.branches.find((item) => matches.some((candidate) =>
    candidate.example_key === undefined && candidate.branch_label === item.label));
  const alternatePath: WalkPath | undefined = example !== undefined ? { kind: "example", key: example.key }
    : alternate !== undefined ? { kind: "branch", key: alternate.label } : undefined;
  if (alternatePath === undefined) return { step, path, tick: undefined };
  const selectedPath = designPath(flow, ticks, alternatePath);
  return { step, path: selectedPath, tick: selectedPath?.ticks.find(hasStep) };
}

// highlightedPath reports Model's existing keys for the steps in view.
export function highlightedPath(flow: StudioFlow, ticks: TraceTick[]): ReadonlySet<string> {
  return new Set(ticks.flatMap((tick) => tick.steps.flatMap((cue) => {
    const node = cue.container_key ?? flow.steps.find((step) => step.key === cue.step_key)?.actor_key;
    return node === undefined ? cue.c4_edge_keys : [node, ...cue.c4_edge_keys];
  })));
}

// hasDesignComparison also opens the review of files added by a first design.
export function hasDesignComparison(snapshot: StudioSnapshot): boolean {
  return snapshot.compared_with !== "none" || snapshot.embedded_design_changes !== undefined;
}

// designChecked reports whether the shown design has been through a check:
// its latest refresh succeeded, or the page is showing the last checked
// design because the newest draft could not be evaluated (stale). Empty
// tabs claim absence only when this holds; a first check still running or
// failed has produced no evaluated design to be absent from.
export function designChecked(snapshot: StudioSnapshot): boolean {
  return snapshot.stale || snapshot.refresh_state === "succeeded" ||
    snapshot.refresh_state === "succeeded_with_diagnostics";
}

// uncheckedDesignText is what an empty Current design tab says while its
// design is unchecked. Before a project has its own design, Highbay runs
// the committed design only on a commit the person started a request or a
// migration on (awaiting_start). The tab names that step without naming a
// button, since someone with no saved request has none yet, and promises
// nothing the design may not contain. Otherwise it says what waits for the
// check.
export function uncheckedDesignText(snapshot: StudioSnapshot, waiting: string): string {
  return snapshot.refresh_state === "awaiting_start"
    ? "Highbay checks this design once you start a request or a migration on this commit."
    : waiting;
}

// serviceTitle names one service in a snapshot by its key, or undefined
// when the snapshot declares no such service.
function serviceTitle(snapshot: StudioSnapshot, key: string): string | undefined {
  return snapshot.service_contracts.find((service) => service.service_key === key)?.title;
}

// designCheckLeadLine says once, above the rows, who fixes the checks: at
// Agreement before the person agrees; on Current design in the next
// change, whose draft runs the same checks and blocks its Agreement. Row
// facts are the same in both places; only this line differs.
export function designCheckLeadLine(where: "current_design" | "agreement"): string {
  return where === "agreement" ? "The Architect fixes these before you can agree." :
    "The Architect fixes these in your next change.";
}

// unknownCheckSentence describes a check with no specific person line.
const unknownCheckSentence = "This design has a check that needs attention.";

// nameList joins display names the way a person reads them: "A", "A and B",
// "A, B and C".
function nameList(names: readonly string[]): string {
  if (names.length === 0) return "";
  if (names.length === 1) return names[0];
  return `${names.slice(0, -1).join(", ")} and ${names[names.length - 1]}`;
}

// designCheckPersonText writes the fact a person reads for one design
// check, built from the diagnostic's typed fields. Rows state only what
// is missing; who fixes it is said once by the surface's lead line
// (designCheckLeadLine). The diagnostic's own message is the Architect's
// text (model readers such as the Skeptic read the same snapshot), so no
// surface prints it.
export function designCheckPersonText(diagnostic: StudioDesignDiagnostic, snapshot: StudioSnapshot): string {
  const target = diagnostic.target_key;
  switch (diagnostic.code) {
    case "client_package_name": {
      const names = diagnostic.client_package?.system_names ?? [];
      if (names.length === 0) return "A client package isn't named yet.";
      return names.length === 1 ? `The client package for ${names[0]} isn't named yet.` :
        `The client packages for ${nameList(names)} aren't named yet.`;
    }
    case "service_location": {
      const name = target === undefined ? undefined : serviceTitle(snapshot, target);
      return `Where ${name ?? "this service"} runs isn't confirmed.`;
    }
    case "missing_program_entrypoint": {
      const directory = diagnostic.command_dir;
      const place = directory === "." ? " at the module root" : directory === undefined ? "" : ` in ${directory}`;
      return `The checked Go files${place} have no main function. Ask the Architect to use the program you chose. To repair that program, commit the restored main function and reopen this request in Discover.`;
    }
    case "missing_service_doc": {
      if (target === undefined || target === "index") return "The design overview document is missing.";
      const name = serviceTitle(snapshot, target);
      return name === undefined ? "A specification document is missing." :
        `The specification document for ${name} is missing.`;
    }
    case "missing_doc_anchor": {
      const anchor = target?.startsWith("@") === true ? target.slice(1) : undefined;
      const cut = anchor?.indexOf(":") ?? -1;
      const anchoredID = anchor !== undefined && cut > 0 && anchor.slice(0, cut) === "service" ?
        anchor.slice(cut + 1) : undefined;
      const name = anchoredID === undefined ? undefined : serviceTitle(snapshot, anchoredID);
      return name !== undefined ? `A design document links to a section of ${name} that doesn't exist yet.` :
        "A design document links to something that isn't in the design yet.";
    }
    case "compile_error":
      return "The design's Goa source doesn't compile.";
    case "refresh_error":
      return diagnostic.message;
    default:
      return unknownCheckSentence;
  }
}

// DesignCheckSource is where a design check found its problem: a design
// document and, when the check recorded one, the line in it.
export interface DesignCheckSource {
  file: string;
  line?: number;
}

// DesignCheckRow is one fact a design check states, with its location when
// the row describes a single diagnostic that recorded one.
export interface DesignCheckRow {
  fact: string;
  source: DesignCheckSource | null;
}

// diagnosticSource returns the diagnostic's file and line, or null when it
// carries no file.
function diagnosticSource(diagnostic: StudioDesignDiagnostic): DesignCheckSource | null {
  return diagnostic.file === undefined ? null : { file: diagnostic.file, line: diagnostic.line };
}

// groupedCheckKey returns the grouping key for a diagnostic whose rows
// group across services into one row (service locations, and missing
// specification documents other than the design overview index), or
// null when the diagnostic keeps its own row.
function groupedCheckKey(diagnostic: StudioDesignDiagnostic): string | null {
  if (diagnostic.code === "service_location") return diagnostic.code;
  if (diagnostic.code === "missing_service_doc" && diagnostic.target_key !== undefined &&
      diagnostic.target_key !== "index") return diagnostic.code;
  return null;
}

// groupedCheckSentence writes one row for a check that fires once per
// service: service locations and missing specification documents group
// their services into a single row.
function groupedCheckSentence(code: string, diagnostics: readonly StudioDesignDiagnostic[], snapshot: StudioSnapshot): string {
  const names = diagnostics.map((diagnostic) =>
    (diagnostic.target_key === undefined ? undefined : serviceTitle(snapshot, diagnostic.target_key)) ??
    diagnostic.target_key ?? "this service");
  if (code === "service_location") {
    return diagnostics.length === 1 ? `Where ${names[0]} runs isn't confirmed.` :
      `Where ${nameList(names)} run isn't confirmed.`;
  }
  return diagnostics.length === 1 ? `The specification document for ${names[0]} is missing.` :
    `The specification documents for ${nameList(names)} are missing.`;
}

// factRowsWithSpans groups one diagnostic list into person rows: grouped
// checks emit one row at their first member's place, every other
// diagnostic keeps its own row. Each row carries its source context for
// single-diagnostic rows (never for multi-service grouped rows) and the
// index of the diagnostic it starts at, so the pane can place rows among
// its non-diagnostic blockers.
function factRowsWithSpans(diagnostics: readonly StudioDesignDiagnostic[], snapshot: StudioSnapshot):
    (DesignCheckRow & { start: number })[] {
  const grouped = new Map<string, StudioDesignDiagnostic[]>();
  for (const diagnostic of diagnostics) {
    const key = groupedCheckKey(diagnostic);
    if (key === null) continue;
    const group = grouped.get(key) ?? [];
    group.push(diagnostic);
    grouped.set(key, group);
  }
  const emitted = new Set<string>();
  const rows: (DesignCheckRow & { start: number })[] = [];
  diagnostics.forEach((diagnostic, index) => {
    const key = groupedCheckKey(diagnostic);
    const group = key === null ? undefined : grouped.get(key);
    if (key !== null && group !== undefined) {
      if (!emitted.has(key)) {
        emitted.add(key);
        rows.push({ fact: groupedCheckSentence(key, group, snapshot),
          source: group.length === 1 ? diagnosticSource(group[0]) : null, start: index });
      }
      return;
    }
    rows.push({ fact: designCheckPersonText(diagnostic, snapshot), source: diagnosticSource(diagnostic), start: index });
  });
  return rows;
}

// designCheckFactRows writes the person rows for one diagnostic list. The
// Current design card renders these rows, each row's source as plain
// context; the Agreement checks pane renders the same rows for its
// matched diagnostics. Both screens therefore state the same facts, and
// only their lead lines differ.
export function designCheckFactRows(diagnostics: readonly StudioDesignDiagnostic[], snapshot: StudioSnapshot):
    DesignCheckRow[] {
  return factRowsWithSpans(diagnostics, snapshot).map((row) => ({ fact: row.fact, source: row.source }));
}

// evaluationFailureRow uses the failed action reported by the refresh.
// Compiler output stays with the Architect, and the row keeps the source
// location when the compiler reported one.
export function evaluationFailureRow(diagnostics: readonly StudioDesignDiagnostic[], snapshot: StudioSnapshot):
    DesignCheckRow | null {
  const diagnostic = diagnostics.find((item) => item.code === "compile_error" || item.code === "refresh_error");
  if (diagnostic === undefined) return null;
  return { fact: designCheckPersonText(diagnostic, snapshot), source: diagnosticSource(diagnostic) };
}

// designCheckLines writes the Agreement checks pane content: a lead line
// saying who fixes the checks, then one fact row per check. Diagnostic
// and missing-specification blockers render from the matching snapshot
// diagnostic, matched within their family by target in snapshot order
// (blockers carry no diagnostic code) and grouped through the same row
// builder the Current design card uses. An evaluation blocker stands
// alone, using the same failed-action row as the design or a status sentence
// when there is no diagnostic.
export function designCheckLines(blockers: readonly StudioAgreementBlocker[], snapshot: StudioSnapshot):
    { lead: string | null; lines: DesignCheckRow[] } {
  const evaluation = blockers.find((blocker) =>
    blocker.kind === "evaluation_failed" || blocker.kind === "evaluation_not_run" || blocker.kind === "evaluation_running");
  if (evaluation !== undefined) {
    const failure = evaluation.kind === "evaluation_failed" ? evaluationFailureRow(snapshot.diagnostics, snapshot) : null;
    return { lead: null, lines: [failure ?? { fact: agreementBlockerPersonText(evaluation), source: null }] };
  }
  const used = new Set<number>();
  const match = (blocker: StudioAgreementBlocker, inFamily: (diagnostic: StudioDesignDiagnostic) => boolean) => {
    const index = snapshot.diagnostics.findIndex((diagnostic, at) =>
      !used.has(at) && inFamily(diagnostic) && diagnostic.target_key === blocker.target_key);
    if (index < 0) return undefined;
    used.add(index);
    return snapshot.diagnostics[index];
  };
  const matched = blockers.map((blocker) => {
    if (blocker.kind === "missing_specification") return match(blocker, (item) => item.code === "missing_service_doc");
    if (blocker.kind === "diagnostic") {
      return match(blocker, (item) => item.code !== "missing_service_doc" && item.code !== "compile_error" &&
        item.code !== "refresh_error");
    }
    return undefined;
  });
  const matchedDiagnostics = matched.filter((diagnostic): diagnostic is StudioDesignDiagnostic => diagnostic !== undefined);
  const rowByStart = new Map(factRowsWithSpans(matchedDiagnostics, snapshot).map((row) => [row.start, row]));
  const lines: DesignCheckRow[] = [];
  let matchedIndex = -1;
  blockers.forEach((blocker, index) => {
    if (blocker.kind === "missing_flow_or_example") {
      lines.push({ fact: "No finished flow covers this change yet.", source: null });
      return;
    }
    if (blocker.kind === "diagnostic" || blocker.kind === "missing_specification") {
      if (matched[index] === undefined) {
        lines.push({ fact: unknownCheckSentence, source: null });
        return;
      }
      matchedIndex += 1;
      const row = rowByStart.get(matchedIndex);
      if (row !== undefined) lines.push({ fact: row.fact, source: row.source });
      return;
    }
    lines.push({ fact: agreementBlockerPersonText(blocker), source: null });
  });
  return { lead: lines.length === 0 ? null : designCheckLeadLine("agreement"), lines };
}

// tabHasContent reports whether one Current design tab has anything to show.
// InspectView uses it to choose the landing tab, and each tab's own empty
// state keys off the same answer, so the landing choice and the empty state
// can never disagree (for example, the landing must not open All flows
// while All flows had nothing to show). The architecture answer reads the
// same architectureViews list InspectArchitecture renders. The document answer also
// counts the generated flows document that DesignDocument synthesizes from
// evaluated flows when no authored flows document exists.
export function tabHasContent(snapshot: StudioSnapshot, kind: DesignPosition["kind"]): boolean {
  switch (kind) {
    case "overview":
      return snapshot.flows.length > 0;
    case "architecture":
      return architectureViews(snapshot).length > 0;
    case "contracts":
      return snapshot.service_contracts.length > 0 || snapshot.pulse_streams.length > 0 || snapshot.pulse_pools.length > 0;
    case "source":
      return Object.keys(snapshot.design_docs.source_files).some((path) => path.endsWith(".go"));
    case "document": {
      const docs = snapshot.design_docs;
      return docs.files.length > 0 || (snapshot.repository_documents?.paths.length ?? 0) > 0 ||
        (snapshot.flows.length > 0 && !Object.hasOwn(docs.markdown_files ?? {}, "docs/design/flows.md"));
    }
    case "changes":
      return snapshot.changes.length > 0;
  }
}

// architectureViews lists every diagram the Architecture tab can render
// for a snapshot in picker order: proposal, Services, System context,
// Landscape, and (unless embedded) flow diagrams. Documents use the same
// names for authored diagrams without an explicit image description.
// tabHasContent and InspectArchitecture both read this list, so the
// landing choice and the Architecture empty state cannot drift apart.
export function architectureViews(snapshot: StudioSnapshot, embedded = false) {
  const views = [
    ...(snapshot.proposal_view_key === undefined ? [] : [{ view_key: snapshot.proposal_view_key, title: "Design scope", scope: undefined, authored: false }]),
    ...snapshot.services_views.map((view, index) => ({
      ...view, title: view.title ?? "Services", scope: index === 0 ? "Whole system" : undefined, authored: true,
    })),
    ...snapshot.system_context_views.map((view) => ({
      ...view, title: view.title ?? "System context", scope: undefined, authored: true,
    })),
    ...snapshot.landscape_views.map((view) => ({
      ...view, title: view.title ?? "Landscape", scope: undefined, authored: true,
    })),
    ...snapshot.flows.flatMap((flow) => flow.diagram_view_key === undefined ? [] :
      [{ view_key: flow.diagram_view_key, title: flow.title, scope: undefined, authored: false }]),
  ];

  const counts = new Map<string, number>();
  for (const { title } of views) counts.set(title, (counts.get(title) ?? 0) + 1);
  const nextNumber = new Map<string, number>();
  return views.map((view) => {
    let title = view.title;
    if ((counts.get(title) ?? 0) > 1) {
      let number = nextNumber.get(title) ?? 1;
      // Keep sole authored titles such as "Landscape 1" available to their owner.
      while (counts.has(`${title} ${number}`)) number++;
      title = `${title} ${number}`;
      nextNumber.set(view.title, number + 1);
    }
    return { ...view, title, scope: view.scope ?? title };
  }).filter((view) => !embedded || view.authored || view.view_key === snapshot.proposal_view_key);
}

// firstContentDesignPosition chooses where the Current design landing opens:
// the first tab in tab order (All flows, Architecture, Contracts, Goa source,
// Design doc) that has content, or All flows when every tab is empty.
export function firstContentDesignPosition(snapshot: StudioSnapshot): DesignPosition {
  if (tabHasContent(snapshot, "overview")) return { kind: "overview" };
  if (tabHasContent(snapshot, "architecture")) return { kind: "architecture" };
  if (tabHasContent(snapshot, "contracts")) return { kind: "contracts" };
  if (tabHasContent(snapshot, "source")) return { kind: "source" };
  if (tabHasContent(snapshot, "document")) return { kind: "document" };
  return { kind: "overview" };
}

// diagramChanges uses Model keys for the design elements that changed.
export function diagramChanges(snapshot: StudioSnapshot): Record<string, StudioChange["change"]> {
  const marks: [string, StudioChange["change"]][] = [];
  for (const item of snapshot.changes) {
    switch (item.kind) {
      case "person": case "software_system": case "container": case "component": case "relationship":
        marks.push([item.key, item.change]);
        break;
      case "service": {
        const container = snapshot.service_contracts.find((service) => service.service_key === item.key)?.container_key;
        if (container !== undefined) marks.push([container, item.change]);
        break;
      }
    }
  }
  return Object.fromEntries(marks);
}

/** designChangePosition opens a changed record in its owning view on the result revision. */
export function designChangePosition(change: StudioChange): DesignPosition {
  if (change.change === "removed") return { kind: "changes" };
  switch (change.kind) {
    case "flow":
      return { kind: "overview", flowKey: change.key };
    case "step": case "branch": case "example": case "decision":
      return { kind: "overview", flowKey: change.parent_key };
    case "service":
      return { kind: "contracts", serviceKey: change.key };
    case "method": case "agent": case "tool": case "client":
      return { kind: "contracts", serviceKey: change.parent_key };
    case "stream": case "pool":
      return { kind: "contracts", serviceKey: `${change.kind}:${change.key}` };
    case "doc":
      return { kind: "document", file: change.key };
    default:
      return { kind: "changes" };
  }
}

// formatChangedDocTitle turns a design Markdown path into a readable link label.
export function formatChangedDocTitle(title: string): string {
  if (!title.startsWith("docs/design/") || !title.endsWith(".md")) return title;
  const relative = title.slice("docs/design/".length, -".md".length)
    .split("/")
    .filter((part) => part !== "" && part !== "index")
    .join(" ")
    .replace(/[-_]+/g, " ")
    .trim();
  if (relative === "") return "Design doc";
  return relative.charAt(0).toUpperCase() + relative.slice(1);
}
