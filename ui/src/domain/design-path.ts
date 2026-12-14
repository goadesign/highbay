// The selected case and branch identify the evaluated trace and diagram to show.
import type { DesignPosition, WalkPath, WalkPosition } from "./journey";
import { agreementBlockerPersonText } from "./roles";
import type { StudioAgreementBlocker, StudioChange, StudioDesignDiagnostic, StudioFlow, StudioSnapshot, TraceTick } from "../types";

// startFlow opens a flow at its first authored case, or at its main path.
export function startFlow(flow: StudioFlow): Extract<WalkPosition, { kind: "flow" }> {
  const example = flow.examples[0];
  return { kind: "flow", flowKey: flow.key, path: example === undefined ? undefined : { kind: "example", key: example.key } };
}

// designPath reads a flow's main trace or an exact authored case or branch.
// A link without a path uses the first authored case when the main trace is absent.
export function designPath(flow: StudioFlow, ticks: TraceTick[], selection?: WalkPath) {
  const flowTicks = ticks.filter((tick) => tick.flow_key === flow.key);
  const main = flowTicks.filter((tick) => tick.branch_label === undefined && tick.example_key === undefined);
  const path = selection ?? (main.length === 0 ? startFlow(flow).path : undefined);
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

// dependencyUpdateNeeded reports whether the snapshot carries B88's typed
// dependency-update block: the design could not be evaluated because a
// dependency floor needs updating, and a typed card already explains that
// cause. The workspace stage reads it to render the card, and InspectView
// reads it to suppress its generic could-not-be-evaluated texts, so the
// two can never disagree. B88 fills this in when its snapshot field lands;
// until then no snapshot carries the block.
export function dependencyUpdateNeeded(snapshot: StudioSnapshot): boolean {
  void snapshot;
  return false;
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
// surface prints it. Callers keep file and line visible as plain context
// beside the sentence. The where argument is kept for callers: row facts
// are the same in both places.
export function designCheckPersonText(diagnostic: StudioDesignDiagnostic, where: "current_design" | "agreement",
    snapshot: StudioSnapshot): string {
  void where;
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
    default:
      return unknownCheckSentence;
  }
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

// designCheckLines writes the Agreement checks pane content: a lead line
// saying who fixes the checks, then one fact row per check. Diagnostic
// and missing-specification blockers render from the matching snapshot
// diagnostic, matched within their family by target in snapshot order
// (blockers carry no diagnostic code); service_location and
// missing_service_doc rows group across services into one row at their
// first blocker's place. An evaluation blocker stands alone: its
// agreementBlockerPersonText sentence, no lead line and no list. Every
// other kind goes through agreementBlockerPersonText, so no pane line is
// a blocker's raw message.
export function designCheckLines(blockers: readonly StudioAgreementBlocker[], snapshot: StudioSnapshot):
    { lead: string | null; lines: string[] } {
  const evaluation = blockers.find((blocker) =>
    blocker.kind === "evaluation_failed" || blocker.kind === "evaluation_not_run" || blocker.kind === "evaluation_running");
  if (evaluation !== undefined) return { lead: null, lines: [agreementBlockerPersonText(evaluation)] };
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
      return match(blocker, (item) => item.code !== "missing_service_doc" && item.code !== "compile_error");
    }
    return undefined;
  });
  const grouped = new Map<string, StudioDesignDiagnostic[]>();
  for (const diagnostic of matched) {
    if (diagnostic !== undefined && (diagnostic.code === "service_location" ||
        (diagnostic.code === "missing_service_doc" && diagnostic.target_key !== undefined && diagnostic.target_key !== "index"))) {
      const group = grouped.get(diagnostic.code) ?? [];
      group.push(diagnostic);
      grouped.set(diagnostic.code, group);
    }
  }
  const emitted = new Set<string>();
  const lines: string[] = [];
  blockers.forEach((blocker, index) => {
    const diagnostic = matched[index];
    const group = diagnostic === undefined ? undefined : grouped.get(diagnostic.code);
    if (diagnostic !== undefined && group !== undefined) {
      if (!emitted.has(diagnostic.code)) {
        emitted.add(diagnostic.code);
        lines.push(groupedCheckSentence(diagnostic.code, group, snapshot));
      }
      return;
    }
    if (blocker.kind === "missing_flow_or_example") {
      lines.push("No finished flow covers this change yet.");
      return;
    }
    if (blocker.kind === "diagnostic" || blocker.kind === "missing_specification") {
      lines.push(diagnostic === undefined ? unknownCheckSentence :
        designCheckPersonText(diagnostic, "agreement", snapshot));
      return;
    }
    lines.push(agreementBlockerPersonText(blocker));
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
// for a snapshot, in picker order: the proposal diagram, service views,
// system context views, and (unless embedded) flow diagrams.
// tabHasContent and InspectArchitecture both read this list, so the
// landing choice and the Architecture empty state cannot drift apart.
export function architectureViews(snapshot: StudioSnapshot, embedded = false) {
  return [
    ...(snapshot.proposal_view_key === undefined ? [] : [{ view_key: snapshot.proposal_view_key, title: "Design scope", scope: "Design scope" }]),
    ...snapshot.services_views.map((view, index) => ({
      ...view, title: view.title ?? "Services", scope: index === 0 ? "Whole system" : view.title ?? view.view_key,
    })),
    ...snapshot.system_context_views.map((view) => ({ ...view, title: view.title ?? "System context", scope: "System context" })),
    ...(embedded ? [] : snapshot.flows.flatMap((flow) => flow.diagram_view_key === undefined ? [] :
      [{ view_key: flow.diagram_view_key, title: flow.title, scope: flow.title }])),
  ];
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
      case "person": case "software_system": case "container": case "component": case "relationship": case "stream": case "pool":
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
