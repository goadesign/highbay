// The selected case and branch identify the evaluated trace and diagram to show.
import type { DesignPosition, WalkPath, WalkPosition } from "./journey";
import type { StudioChangeItem, StudioFlowItem, StudioSnapshotResult, TraceTickItem } from "../types";

// startFlow opens a flow at its first authored case, or at its main path.
export function startFlow(flow: StudioFlowItem): WalkPosition {
  const example = flow.examples[0];
  return { kind: "flow", flowKey: flow.key, path: example === undefined ? undefined : { kind: "example", key: example.key } };
}

// designPath reads a flow's main path or an exact authored case or branch.
export function designPath(flow: StudioFlowItem, ticks: TraceTickItem[], selection?: WalkPath) {
  const example = selection?.kind === "example" ? flow.examples.find((item) => item.key === selection.key) : undefined;
  const branch = selection?.kind === "branch" ? flow.branches.find((item) => item.label === selection.key) : undefined;
  if (selection !== undefined && example === undefined && branch === undefined) return undefined;
  const selectedBranch = example?.branch_label ?? branch?.label;
  return {
    example,
    branch: selectedBranch,
    viewKey: example !== undefined ? example.diagram_view_key : branch !== undefined ? branch.diagram_view_key : flow.diagram_view_key,
    ticks: ticks.filter((tick) => tick.flow_key === flow.key && tick.branch_label === selectedBranch && tick.example_key === example?.key),
  };
}

// highlightedPath reports Model's existing keys for the steps in view.
export function highlightedPath(flow: StudioFlowItem, ticks: TraceTickItem[]): ReadonlySet<string> {
  return new Set(ticks.flatMap((tick) => tick.steps.flatMap((cue) => {
    const node = cue.container_key ?? flow.steps.find((step) => step.key === cue.step_key)?.actor_key;
    return node === undefined ? cue.c4_edge_keys : [node, ...cue.c4_edge_keys];
  })));
}

// diagramChanges uses Model keys for the design elements that changed.
export function diagramChanges(snapshot: StudioSnapshotResult): Record<string, StudioChangeItem["change"]> {
  const marks: [string, StudioChangeItem["change"]][] = [];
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
export function designChangePosition(change: StudioChangeItem): DesignPosition {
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
