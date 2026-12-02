// change-marks.ts reads what the subject on screen changes in the system: the
// items the server reports added, changed or removed against the subject's
// baseline (changes), and what that baseline is (compared_with). The server
// compares; nothing here decides what changed. The views ask it for the mark
// of a flow, a step, an element of the diagram or an item of a service's
// contract, and the overview for the whole list. Nothing here draws.

import type { StudioChangeItem, StudioSnapshotResult } from "../types";
import type { DiffMark } from "../vendor/model-viewer/model-viewer.js";
import { defaultView, indexModel, modelViews, viewsDrawing } from "./system-model";

// ChangeKind is the kind of an item the server reports.
export type ChangeKind = StudioChangeItem["kind"];

// ChangeCounts counts the changes of the subject by what happened to each.
export interface ChangeCounts {
  readonly added: number;
  readonly changed: number;
  readonly removed: number;
}

// ChangeLine is one change as the overview lists it: what happened, the kind
// of item in plain words, its title, the flow or service it belongs to when
// it has one, and what the item said before and says after the change when
// the server says it (a changed document gives the lines it took out and
// put in).
export interface ChangeLine {
  readonly change: StudioChangeItem["change"];
  readonly kind: string;
  readonly title: string;
  readonly within?: string;
  readonly before?: string;
  readonly after?: string;
}

// KIND_WORDS names each kind of item in plain words.
export const KIND_WORDS: Readonly<Record<ChangeKind, string>> = {
  person: "Person",
  software_system: "System",
  container: "Container",
  component: "Component",
  relationship: "Relationship",
  area: "Area",
  flow: "Flow",
  step: "Step",
  branch: "Branch",
  example: "Example",
  decision: "Decision",
  service: "Service",
  method: "Method",
  agent: "Agent",
  tool: "Agent tool",
  client: "Client",
  stream: "Event stream",
  pool: "Job pool",
  doc: "Document",
};

// DIAGRAM_KINDS are the kinds drawn on the system's diagram, whose keys are
// the keys of its elements and relationships.
const DIAGRAM_KINDS: ReadonlySet<ChangeKind> = new Set(["person", "software_system", "container", "component", "relationship"]);

// compared reports whether the subject is compared with a baseline at all:
// the design in the repository, and a first change with no design before it,
// are not.
export function compared(studio: StudioSnapshotResult): boolean {
  return studio.compared_with !== "none";
}

// comparedWithWords says what the subject is compared with: a commit, by its
// short SHA, or the revision agreed before it.
export function comparedWithWords(studio: StudioSnapshotResult): string | undefined {
  switch (studio.compared_with) {
    case "none":
      return undefined;
    case "base_commit":
      return studio.base_commit === undefined ? "the commit it started from" : "commit " + studio.base_commit.slice(0, 7);
    case "confirmed_revision":
      return "the revision agreed before it";
  }
}

// changeCounts counts the subject's changes, or returns undefined when the
// subject is not compared with anything.
export function changeCounts(studio: StudioSnapshotResult): ChangeCounts | undefined {
  if (!compared(studio)) {
    return undefined;
  }
  const listed = listedChanges(studio);
  const count = (change: StudioChangeItem["change"]) => listed.filter((item) => item.change === change).length;
  return { added: count("added"), changed: count("changed"), removed: count("removed") };
}

// changeCountWords says the counts in a few words ("1 changed, 1 added"), or
// "nothing changed"; the order is changed, added, removed.
export function changeCountWords(counts: ChangeCounts): string {
  const parts: string[] = [];
  if (counts.changed > 0) {
    parts.push(counts.changed + " changed");
  }
  if (counts.added > 0) {
    parts.push(counts.added + " added");
  }
  if (counts.removed > 0) {
    parts.push(counts.removed + " removed");
  }
  return parts.length === 0 ? "nothing changed" : parts.join(", ");
}

// changeLines lists the subject's changes for the overview, in the order the
// server reports them, each naming the flow or service it belongs to by its
// title when the design on screen has it.
export function changeLines(studio: StudioSnapshotResult): ChangeLine[] {
  return listedChanges(studio).map((item) => {
    const within = item.parent_key === undefined ? undefined : parentTitle(studio, item.kind, item.parent_key);
    return {
      change: item.change,
      kind: KIND_WORDS[item.kind],
      title: item.title,
      ...(within === undefined ? {} : { within }),
      ...(item.before === undefined ? {} : { before: item.before }),
      ...(item.after === undefined ? {} : { after: item.after }),
    };
  });
}

// listedChanges returns the changes the overview lists and counts: the
// server reports a service and the container it runs as two items, and
// when both change the same way they are one part of the design, listed
// once, as the service, unless the container's line says something the
// service's does not (the container's own description changed, say). The
// views still mark each where it is drawn.
function listedChanges(studio: StudioSnapshotResult): StudioChangeItem[] {
  const containerOf = new Map(
    studio.service_contracts.map((contract) => [contract.service_key, contract.container_key ?? contract.service_key])
  );
  const services = new Map(
    studio.changes
      .filter((item) => item.kind === "service")
      .map((item) => [item.change + "/" + (containerOf.get(item.key) ?? item.key), item])
  );
  return studio.changes.filter((item) => {
    const service = item.kind === "container" ? services.get(item.change + "/" + item.key) : undefined;
    if (service === undefined) {
      return true;
    }
    const says = item.before !== undefined || item.after !== undefined;
    return says && (item.before !== service.before || item.after !== service.after);
  });
}

// markOf returns what happened to one item of the design, named by its kind,
// key and, for an item inside a flow or a service, that flow's or service's
// key; undefined when the server reports no change to it.
export function markOf(
  studio: StudioSnapshotResult,
  kind: ChangeKind,
  key: string,
  parentKey?: string
): StudioChangeItem["change"] | undefined {
  return studio.changes.find((item) => item.kind === kind && item.key === key && item.parent_key === parentKey)?.change;
}

// diagramMarks returns the marks of the elements and relationships of the
// system's diagram, by key, as the model viewer takes them. A removed item
// is not drawn, so it has no mark; leaving it out also keeps its key from
// marking a drawn item of the same key.
export function diagramMarks(studio: StudioSnapshotResult): Record<string, DiffMark> {
  return Object.fromEntries(
    studio.changes.filter((item) => DIAGRAM_KINDS.has(item.kind) && item.change !== "removed").map((item) => [item.key, item.change])
  );
}

// diagramMarkOf returns what the subject does to an element or relationship
// of the diagram still drawn, by its key, if anything.
export function diagramMarkOf(studio: StudioSnapshotResult, key: string): StudioChangeItem["change"] | undefined {
  return studio.changes.find((item) => DIAGRAM_KINDS.has(item.kind) && item.key === key && item.change !== "removed")?.change;
}

// removedItems returns what the subject removes of the given kinds: those
// inside the flow or service parentKey names, or, without parentKey, those
// that belong to none. A removed item is not in the design on screen, so a
// view lists it rather than marking it.
export function removedItems(studio: StudioSnapshotResult, kinds: readonly ChangeKind[], parentKey?: string): StudioChangeItem[] {
  return studio.changes.filter((item) => item.change === "removed" && kinds.includes(item.kind) && item.parent_key === parentKey);
}

// FLOW_KINDS are the kinds the Flows view draws: a change to one of them
// shows on the flows.
const FLOW_KINDS: ReadonlySet<ChangeKind> = new Set(["area", "flow", "step", "branch", "decision"]);

// flowsUntouched reports whether the subject changes items of the system
// but none the Flows view shows, so that the flows look as they were. A
// removed example is shown, on the line of what the flow lost.
export function flowsUntouched(studio: StudioSnapshotResult): boolean {
  return (
    compared(studio) &&
    studio.changes.length > 0 &&
    !studio.changes.some((item) => FLOW_KINDS.has(item.kind) || (item.kind === "example" && item.change === "removed"))
  );
}

// firstDiagramChange returns the key of the first element or relationship
// the subject adds or changes that a view of the diagram draws: preferably
// one the view shown first draws, so that showing it needs no other view.
// It is undefined when no view draws one.
export function firstDiagramChange(studio: StudioSnapshotResult): string | undefined {
  const first = defaultView(modelViews(studio.model_json));
  let elsewhere: string | undefined;
  for (const item of studio.changes) {
    if (!DIAGRAM_KINDS.has(item.kind) || item.change === "removed") {
      continue;
    }
    const views = viewsDrawing(studio.model_json, item.key);
    if (first !== undefined && views.includes(first)) {
      return item.key;
    }
    if (elsewhere === undefined && views.length > 0) {
      elsewhere = item.key;
    }
  }
  return elsewhere;
}

// removedFromSystem returns what the subject removes from the system as a
// whole, which no single service's sheet holds: services, people, software
// systems, containers (a container a removed service of the same key stood
// for is named once, as the service), relationships, event streams, job
// pools, and components whose container is not a service of the design.
export function removedFromSystem(studio: StudioSnapshotResult): StudioChangeItem[] {
  const removed = studio.changes.filter((item) => item.change === "removed");
  const services = new Set(removed.filter((item) => item.kind === "service").map((item) => item.key));
  const containers = new Set(studio.service_contracts.map((contract) => contract.container_key ?? contract.service_key));
  return removed.filter((item) => {
    switch (item.kind) {
      case "service":
      case "person":
      case "software_system":
      case "relationship":
      case "stream":
      case "pool":
        return true;
      case "container":
        return !services.has(item.key);
      case "component":
        return item.parent_key === undefined || !containers.has(item.parent_key);
      default:
        return false;
    }
  });
}

// MARK_WORDS names a change on a badge.
export const MARK_WORDS: Readonly<Record<StudioChangeItem["change"], string>> = {
  added: "Added",
  changed: "Changed",
  removed: "Removed",
};

// MARK_TONES gives the badge of a change its tone: green for what is
// added, amber for what changed, red for what is removed.
export const MARK_TONES: Readonly<Record<StudioChangeItem["change"], "success" | "warning" | "destructive">> = {
  added: "success",
  changed: "warning",
  removed: "destructive",
};

// parentTitle returns the title of the flow, service or container an item
// belongs to: from the design on screen, or, when the change removed that
// parent too, from the change that removed it. It is undefined when neither
// names it.
function parentTitle(studio: StudioSnapshotResult, kind: ChangeKind, parentKey: string): string | undefined {
  const removed = (parentKind: ChangeKind) =>
    studio.changes.find((item) => item.kind === parentKind && item.key === parentKey && item.change === "removed")?.title;
  switch (kind) {
    case "step":
    case "branch":
    case "example":
    case "decision":
      return studio.flows.find((flow) => flow.key === parentKey)?.title ?? removed("flow");
    case "method":
    case "agent":
    case "tool":
    case "client":
      return studio.service_contracts.find((contract) => contract.service_key === parentKey)?.title ?? removed("service");
    case "component":
      return (
        studio.service_contracts.find((contract) => (contract.container_key ?? contract.service_key) === parentKey)?.title ??
        indexModel(studio.model_json).element(parentKey)?.name ??
        removed("container")
      );
    default:
      return undefined;
  }
}
