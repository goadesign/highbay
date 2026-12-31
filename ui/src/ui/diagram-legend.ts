// Diagram key entries for the items ModelViewer reports that it drew.
import type { DrawnItem } from "@goadesign/model-viewer";
import { DIFF_MARK_META, splitTags, type DiffMarkKind } from "./diagram-card";

export type RoleShape = "person" | "rounded" | "box" | "cylinder" | "pipe";

export interface LegendRoleSpec {
  readonly tag: string;
  readonly label: string;
  readonly shape: RoleShape;
  readonly bg: string;
  readonly stroke: string;
}

export interface LegendEdgeSpec {
  readonly tag: "Relationship" | "Async" | "Proposed";
  readonly label: string;
  readonly stroke: string;
  readonly dash?: string;
}

export interface LegendData {
  readonly roles: readonly LegendRoleSpec[];
  readonly edges: readonly LegendEdgeSpec[];
  readonly marks: readonly DiffMarkKind[];
  readonly proposedAddedMark: boolean;
}

// Legend role order and silhouettes mirror the DDD design-board palette.
export const LEGEND_ROLES: readonly LegendRoleSpec[] = [
  { tag: "Person", label: "Person", shape: "person", bg: "var(--diagram-person-bg)", stroke: "var(--diagram-person-stroke)" },
  { tag: "Software System", label: "This system", shape: "rounded", bg: "var(--diagram-system-bg)", stroke: "var(--diagram-system-stroke)" },
  { tag: "Container", label: "Container", shape: "rounded", bg: "var(--diagram-service-bg)", stroke: "var(--diagram-service-stroke)" },
  { tag: "State store", label: "State store", shape: "cylinder", bg: "var(--diagram-store-bg)", stroke: "var(--diagram-store-stroke)" },
  { tag: "Event stream", label: "Event stream", shape: "pipe", bg: "var(--diagram-stream-bg)", stroke: "var(--diagram-stream-stroke)" },
  { tag: "External", label: "Outside system", shape: "box", bg: "var(--diagram-external-bg)", stroke: "var(--diagram-external-stroke)" },
];

export const LEGEND_EDGES: readonly LegendEdgeSpec[] = [
  { tag: "Relationship", label: "Calls", stroke: "var(--diagram-rel-stroke)" },
  { tag: "Async", label: "Publishes or subscribes", stroke: "var(--diagram-async-stroke)", dash: "3 2" },
  { tag: "Proposed", label: "Proposed call", stroke: "var(--success)", dash: "4 2" },
];

export const ROLE_SILHOUETTES: Readonly<Record<RoleShape, string>> = {
  box: "M2 2H14V10H2Z",
  rounded: "M4 2H12Q14 2 14 4V8Q14 10 12 10H4Q2 10 2 8V4Q2 2 4 2Z",
  person: "M6 3A2 2 0 1 0 10 3A2 2 0 1 0 6 3M3 11Q3 7 8 7T13 11Z",
  cylinder: "M3 3Q8 0 13 3V9Q8 12 3 9Z M3 3Q8 6 13 3",
  pipe: "M3 2H12Q16 6 12 10H3Q0 6 3 2Z M12 2Q9 6 12 10",
};

// diagramLegendData lists only the element kinds, arrows and change marks in
// the drawing. A changed arrow is explained by its mark, so it adds no plain
// arrow entry. Boundaries are outlines and add no element kind.
export function diagramLegendData(items: readonly DrawnItem[]): LegendData {
  const roles = new Set<string>();
  const edges = new Set<LegendEdgeSpec["tag"]>();
  const marks = new Set<DiffMarkKind>();
  let proposedAddedMark = false;
  for (const item of items) {
    const tags = splitTags(item.tags);
    if (item.kind === "node") {
      // Model applies tag styles in order, so the last known tag sets the look.
      const role = tags.filter((tag) => LEGEND_ROLES.some((known) => known.tag === tag)).at(-1);
      if (role !== undefined) roles.add(role);
      proposedAddedMark ||= item.proposed && item.diffMark === "added";
    } else if (item.kind === "relationship") {
      if (item.proposed) edges.add("Proposed");
      else if (item.diffMark === undefined) edges.add(tags.includes("Async") ? "Async" : "Relationship");
    }
    if (item.diffMark !== undefined && !(item.kind === "relationship" && item.proposed)) marks.add(item.diffMark);
  }
  return {
    roles: LEGEND_ROLES.filter(({ tag }) => roles.has(tag)),
    edges: LEGEND_EDGES.filter(({ tag }) => edges.has(tag)),
    marks: DIFF_MARK_META.map(({ mark }) => mark).filter((mark) => marks.has(mark)),
    proposedAddedMark,
  };
}
