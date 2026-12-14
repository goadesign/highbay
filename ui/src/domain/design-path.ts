// The selected case and branch identify the evaluated trace and diagram to show.
import type { DesignPosition, WalkPath, WalkPosition } from "./journey";
import type { StudioChange, StudioFlow, StudioSnapshot, TraceTick } from "../types";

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
