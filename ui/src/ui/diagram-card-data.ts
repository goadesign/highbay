// Pure Model and StudioSnapshot lookup helpers plus 4-corner desktop collision
// avoidance for DiagramSelectionCard.
import type { ModelViewerProps } from "@goadesign/model-viewer";
import type {
  StudioChange, StudioFlow, StudioPulsePool, StudioPulseStream, StudioServiceContract, StudioSnapshot,
} from "../types";
import { isNarrowViewport } from "./stage";

export type DiffMarkKind = "added" | "changed" | "removed";

export type DiagramSnapshot = Pick<
  StudioSnapshot,
  "model_json" | "service_contracts" | "subject_kind" | "change_id" | "request_revision"
> & Partial<Pick<
  StudioSnapshot,
  "head_commit" | "flows" | "pulse_streams" | "pulse_pools" | "design_docs" | "areas" | "changes" | "trace_ticks"
>>;

export interface SelectionRelation {
  readonly key: string;
  readonly peerKey: string;
  readonly peerName: string;
  readonly description?: string;
  readonly technology?: string;
}

export interface SelectionRecord {
  // origin says whether the design already holds this item or only the option
  // in the preview adds it. Saved services, calls and flows never describe a
  // proposed item, even one that shares their key.
  readonly origin: "saved" | "proposed";
  readonly kind: string;
  readonly name?: string;
  readonly description?: string;
  readonly technology?: string;
  // On a proposed arrow, fromKey and toKey are set only for boxes in the Model.
  readonly fromKey?: string;
  readonly fromName?: string;
  readonly toKey?: string;
  readonly toName?: string;
  readonly outgoing?: readonly SelectionRelation[];
  readonly incoming?: readonly SelectionRelation[];
}

export const DIFF_MARK_META: readonly {
  readonly mark: DiffMarkKind;
  readonly label: string;
  readonly symbol: string;
  readonly variant: "success" | "warning" | "destructive";
}[] = [
  { mark: "added", label: "Added", symbol: "+", variant: "success" },
  { mark: "changed", label: "Changed", symbol: "~", variant: "warning" },
  { mark: "removed", label: "Removed", symbol: "−", variant: "destructive" },
];

// placeDiagramCard implements DDD's 4-corner collision-avoiding placement:
// picks the first corner ([right, left] x [top, bottom]) at a 12px margin that
// avoids the selected diagram item, zoom buttons, and the shell activity panel.
export function placeDiagramCard(slot: HTMLDivElement, host: HTMLDivElement, insetRight = 0) {
  if (typeof window === "undefined" || isNarrowViewport()) {
    delete slot.dataset.placement;
    return;
  }
  const panel = slot.querySelector<HTMLElement>(".diagram-card-panel");
  const selected = host.querySelector<Element>("g.node.selected, g.edge.mdl-selected");
  if (panel === null || selected === null) return;
  const frame = host.getBoundingClientRect();
  const item = selected.getBoundingClientRect();
  const zoom = host.querySelector<Element>(".mdl-zoom")?.getBoundingClientRect();
  const activity = host.closest("#highbay-workspace-view")
    ?.querySelector(".workspace-activity-panel")?.getBoundingClientRect();
  const pane = host.closest("#highbay-workspace-view")
    ?.querySelector('.dp[data-place="overlay"]')?.getBoundingClientRect();
  const { width, height } = panel.getBoundingClientRect();
  if (frame.width === 0 || width === 0 || height === 0) return;
  const offset = 12;
  const xs = [frame.right - insetRight - width - offset, frame.left + offset];
  const ys = [frame.top + offset, frame.bottom - height - offset];
  const clearOf = (rect: DOMRect, x: number, y: number) =>
    rect.right < x || rect.left > x + width || rect.bottom < y || rect.top > y + height;
  const stackedY = activity === undefined ? undefined : activity.top - height - offset;
  if (stackedY !== undefined && stackedY >= frame.top + offset && stackedY <= frame.bottom - height - offset) {
    ys.push(stackedY);
  }
  const candidates = ys.flatMap((y) => xs.map((x) => ({ x, y })))
    .filter(({ x, y }) => (activity === undefined || activity.width === 0 || clearOf(activity, x, y))
      && (pane === undefined || pane.width === 0 || clearOf(pane, x, y)));
  const spot = candidates.find(({ x, y }) => clearOf(item, x, y) && (zoom === undefined || clearOf(zoom, x, y)))
    ?? candidates.find(({ x, y }) => clearOf(item, x, y));
  slot.dataset.placement = spot !== undefined ? "over" : "below";
  if (spot === undefined) return;
  const parent = slot.offsetParent instanceof HTMLElement ? slot.offsetParent.getBoundingClientRect() : frame;
  slot.style.setProperty("--diagram-card-x", `${spot.x - parent.left}px`);
  slot.style.setProperty("--diagram-card-y", `${spot.y - parent.top}px`);
}

// selectionRecord reads the named element or relationship (plus its incident
// relationships) in the same Model document the viewer drew.
export function selectionRecord(
  json: string,
  key: string,
  proposed?: ModelViewerProps["proposed"],
): SelectionRecord | undefined {
  const proposedBox = proposed?.elements.find((item) => item.key === key);
  if (proposedBox !== undefined) {
    return {
      origin: "proposed",
      kind: proposedBox.kind ?? "Proposed service",
      name: proposedBox.name,
      description: proposedBox.description,
      technology: proposedBox.technology,
    };
  }
  let design: unknown;
  try {
    design = JSON.parse(json);
  } catch {
    return undefined;
  }
  if (!isRecord(design) || !isRecord(design.model)) return undefined;
  const namesByID = new Map<string, string>();
  const keysByID = new Map<string, string>();
  const pending: { item: Record<string, unknown>; isRelationship: boolean }[] = [{ item: design.model, isRelationship: false }];
  const all: { item: Record<string, unknown>; isRelationship: boolean }[] = [];
  while (pending.length > 0) {
    const entry = pending.pop();
    if (entry === undefined) break;
    const { item } = entry;
    all.push(entry);
    if (!entry.isRelationship && typeof item.id === "string") {
      if (typeof item.name === "string") namesByID.set(item.id, item.name);
      keysByID.set(item.id, typeof item.key === "string" && item.key !== "" ? item.key : item.id);
    }
    for (const kind of ["people", "softwareSystems", "containers", "components", "relationships"]) {
      const records = item[kind];
      if (Array.isArray(records)) {
        for (const record of records) {
          if (isRecord(record)) pending.push({ item: record, isRelationship: kind === "relationships" });
        }
      }
    }
  }
  const proposedArrow = proposed?.relationships.find((item) => item.key === key);
  if (proposedArrow !== undefined) {
    const end = (endKey: string): { key?: string; name: string } => {
      const added = proposed?.elements.find((item) => item.key === endKey);
      if (added !== undefined) return { name: added.name };
      const id = [...keysByID].find(([, itemKey]) => itemKey === endKey)?.[0];
      return id === undefined ? { name: endKey } : { key: endKey, name: namesByID.get(id) ?? endKey };
    };
    const from = end(proposedArrow.sourceKey);
    const to = end(proposedArrow.destinationKey);
    return {
      origin: "proposed",
      kind: "Proposed relationship",
      description: proposedArrow.description,
      technology: proposedArrow.technology,
      fromKey: from.key,
      fromName: from.name,
      toKey: to.key,
      toName: to.name,
    };
  }
  for (const { item, isRelationship } of all) {
    if ((item.key ?? item.id) !== key) continue;
    if (isRelationship) {
      const fromID = typeof item.sourceId === "string" ? item.sourceId : undefined;
      const toID = typeof item.destinationId === "string" ? item.destinationId : undefined;
      return {
        origin: "saved",
        kind: "Relationship",
        description: typeof item.description === "string" ? item.description : undefined,
        technology: typeof item.technology === "string" ? item.technology : undefined,
        fromKey: fromID === undefined ? undefined : keysByID.get(fromID) ?? fromID,
        fromName: fromID === undefined ? undefined : namesByID.get(fromID) ?? fromID,
        toKey: toID === undefined ? undefined : keysByID.get(toID) ?? toID,
        toName: toID === undefined ? undefined : namesByID.get(toID) ?? toID,
      };
    }
    const elementID = typeof item.id === "string" ? item.id : undefined;
    const outgoing: SelectionRelation[] = [];
    const incoming: SelectionRelation[] = [];
    if (elementID !== undefined) {
      for (const rel of all) {
        if (!rel.isRelationship) continue;
        const relKey = typeof rel.item.key === "string" && rel.item.key !== "" ? rel.item.key
          : typeof rel.item.id === "string" ? rel.item.id : "";
        const sourceID = typeof rel.item.sourceId === "string" ? rel.item.sourceId : undefined;
        const destID = typeof rel.item.destinationId === "string" ? rel.item.destinationId : undefined;
        const relDesc = typeof rel.item.description === "string" && rel.item.description !== "" ? rel.item.description : undefined;
        const relTech = typeof rel.item.technology === "string" && rel.item.technology !== "" ? rel.item.technology : undefined;
        if (sourceID === elementID && destID !== undefined) {
          outgoing.push({
            key: relKey,
            peerKey: keysByID.get(destID) ?? destID,
            peerName: namesByID.get(destID) ?? destID,
            description: relDesc,
            technology: relTech,
          });
        }
        if (destID === elementID && sourceID !== undefined) {
          incoming.push({
            key: relKey,
            peerKey: keysByID.get(sourceID) ?? sourceID,
            peerName: namesByID.get(sourceID) ?? sourceID,
            description: relDesc,
            technology: relTech,
          });
        }
      }
    }
    const tags = splitTags(item.tags);
    const kind = tags.includes("Person") ? "Person"
      : tags.includes("External") ? "Outside system"
        : tags.includes("Event stream") ? "Event stream"
          : tags.includes("State store") ? "Data store"
            : tags.includes("Software System") ? "System"
              : "Service";
    return {
      origin: "saved",
      kind,
      name: typeof item.name === "string" ? item.name : undefined,
      description: typeof item.description === "string" ? item.description : undefined,
      technology: typeof item.technology === "string" ? item.technology : undefined,
      outgoing,
      incoming,
    };
  }
  return undefined;
}

export function summarizeProposalChanges(
  changes: readonly StudioChange[],
  itemKey: string,
  service: StudioServiceContract | undefined,
): string[] {
  const matched = changes.filter((change) =>
    change.key === itemKey ||
    (service !== undefined && (
      change.key === service.service_key ||
      (change.parent_key === service.service_key && ["method", "agent", "tool", "client"].includes(change.kind))
    )),
  );
  const lines: string[] = [];
  for (const change of matched.slice(0, 3)) {
    const line = change.after?.trim() || `${capitalize(change.change)} ${change.title}`;
    if (!lines.includes(line)) lines.push(line);
  }
  return lines;
}

export function collectServiceCallers(
  service: StudioServiceContract,
  incoming: readonly SelectionRelation[],
  contracts: readonly StudioServiceContract[],
): { key: string; label: string; service?: StudioServiceContract; detail?: string }[] {
  const byKey = new Map<string, { label: string; service?: StudioServiceContract; methods: string[]; desc?: string }>();
  for (const method of service.methods) {
    for (const caller of method.callers) {
      const callerKey = caller.service_key ?? caller.caller_key;
      const callerService = contracts.find((item) => item.service_key === callerKey || item.container_key === callerKey);
      const rel = incoming.find((item) => item.key === caller.relationship_key || item.peerKey === callerKey);
      const existing = byKey.get(callerKey) ?? {
        label: callerService?.service_key ?? rel?.peerName ?? callerKey,
        service: callerService,
        methods: [],
        desc: rel?.description,
      };
      if (!existing.methods.includes(method.name)) existing.methods.push(method.name);
      byKey.set(callerKey, existing);
    }
  }
  for (const rel of incoming) {
    const callerService = contracts.find((item) => item.container_key === rel.peerKey || item.service_key === rel.peerKey);
    const key = callerService?.service_key ?? rel.peerKey;
    if (byKey.has(key)) continue;
    byKey.set(key, {
      label: callerService?.service_key ?? rel.peerName,
      service: callerService,
      methods: [],
      desc: rel.description,
    });
  }
  return Array.from(byKey.entries()).map(([key, item]) => ({
    key,
    label: item.label,
    service: item.service,
    detail: item.desc ?? (item.methods.length > 0 ? `calls ${item.methods.slice(0, 4).join(", ")}` : undefined),
  }));
}

export function collectRelationshipFlowSteps(
  snapshot: DiagramSnapshot,
  relationshipKey: string,
  sourceKey: string | undefined,
  sourceService: StudioServiceContract | undefined,
  targetService: StudioServiceContract | undefined,
  targetStream: StudioPulseStream | undefined,
  targetPool: StudioPulsePool | undefined,
): { flow: StudioFlow; stepKey?: string; stepNumber?: number; stepSummary?: string }[] {
  const flows = snapshot.flows ?? [];
  const ticks = snapshot.trace_ticks ?? [];
  const results: { flow: StudioFlow; stepKey?: string; stepNumber?: number; stepSummary?: string }[] = [];
  const seen = new Set<string>();
  for (const tick of ticks) {
    for (const cue of tick.steps) {
      if (!cue.c4_edge_keys.includes(relationshipKey)) continue;
      const flow = flows.find((item) => item.key === tick.flow_key);
      if (flow === undefined) continue;
      const dedupeKey = `${flow.key}/${cue.step_key}`;
      if (seen.has(dedupeKey)) continue;
      seen.add(dedupeKey);
      const step = flow.steps.find((item) => item.key === cue.step_key);
      results.push({
        flow,
        stepKey: cue.step_key,
        stepNumber: tick.tick_index + 1,
        stepSummary: step?.summary,
      });
    }
  }
  if (results.length > 0) return results.slice(0, 6);
  const sourceAreas = sourceService === undefined
    ? undefined
    : new Set((snapshot.areas ?? [])
      .filter((area) => area.container_key === sourceKey || area.container_key === sourceService.container_key || sourceService.area_keys.includes(area.key))
      .map((area) => area.key));
  for (const flow of flows) {
    const matchingStep = flow.steps.find((step) => {
      const matchesSource = sourceKey === undefined
        ? true
        : step.actor_key === sourceKey ||
          (sourceAreas !== undefined && step.area_key !== undefined && sourceAreas.has(step.area_key));
      if (!matchesSource) return false;
      return (targetService !== undefined && step.calls.some((call) => call.service_key === targetService.service_key)) ||
        (targetStream !== undefined && step.publishes.some((event) => event.stream_key === targetStream.key)) ||
        (targetPool !== undefined && (
          step.dispatches.some((job) => job.pool_key === targetPool.key) ||
          step.processes.some((job) => job.pool_key === targetPool.key)
        ));
    });
    if (matchingStep !== undefined) {
      results.push({ flow, stepKey: matchingStep.key, stepSummary: matchingStep.summary });
    }
  }
  return results.slice(0, 6);
}

export function collectPersonStartedFlows(snapshot: DiagramSnapshot, actorKey: string): StudioFlow[] {
  return (snapshot.flows ?? []).filter((flow) =>
    flow.steps.some((step) => step.actor_key === actorKey && step.kind === "trigger"),
  );
}

export function collectElementFlows(
  snapshot: DiagramSnapshot,
  itemKey: string,
  service: StudioServiceContract | undefined,
  stream: StudioPulseStream | undefined,
  pool: StudioPulsePool | undefined,
  isPerson: boolean,
): StudioFlow[] {
  const flows = snapshot.flows ?? [];
  if (service !== undefined) {
    const serviceAreas = new Set((snapshot.areas ?? [])
      .filter((area) => area.container_key === itemKey || service.area_keys.includes(area.key))
      .map((area) => area.key));
    return flows.filter((flow) =>
      flow.steps.some((step) =>
        step.actor_key === itemKey ||
        (step.area_key !== undefined && serviceAreas.has(step.area_key)) ||
        step.calls.some((call) => call.service_key === service.service_key),
      ),
    );
  }
  if (stream !== undefined) {
    return flows.filter((flow) => flow.steps.some((step) => step.publishes.some((event) => event.stream_key === stream.key)));
  }
  if (pool !== undefined) {
    return flows.filter((flow) => flow.steps.some((step) =>
      step.dispatches.some((job) => job.pool_key === pool.key) ||
      step.processes.some((job) => job.pool_key === pool.key),
    ));
  }
  if (isPerson) {
    const started = new Set(collectPersonStartedFlows(snapshot, itemKey).map((flow) => flow.key));
    return flows.filter((flow) => !started.has(flow.key) && flow.steps.some((step) => step.actor_key === itemKey));
  }
  const tickedFlows = new Set(
    (snapshot.trace_ticks ?? [])
      .filter((tick) => tick.steps.some((cue) => cue.container_key === itemKey))
      .map((tick) => tick.flow_key),
  );
  return flows.filter((flow) => tickedFlows.has(flow.key) || flow.steps.some((step) => step.actor_key === itemKey));
}

export function keepSelectionVisibleAboveSheet(stage: HTMLDivElement | null, panel: HTMLElement | null) {
  if (stage === null || panel === null) return;
  const selected = stage.querySelector<Element>("g.node.selected, g.edge.mdl-selected") ?? stage;
  const sheetRect = panel.getBoundingClientRect();
  const selectedRect = selected.getBoundingClientRect();
  if (sheetRect.height === 0 || selectedRect.height === 0) return;
  const topbar = document.querySelector<HTMLElement>(".workspace-top");
  const visibleTop = (topbar?.getBoundingClientRect().bottom ?? 0) + 12;
  // Reserve the sheet's settled space while its visual entrance is in progress.
  const visibleBottom = window.innerHeight - sheetRect.height - 16;
  if (visibleBottom <= visibleTop) return;
  let delta = 0;
  if (selectedRect.bottom > visibleBottom) {
    delta = selectedRect.bottom - visibleBottom;
    const stageRect = stage.getBoundingClientRect();
    const extraForStageBottom = stageRect.bottom - visibleBottom;
    if (extraForStageBottom > delta) {
      const maxShiftKeepingTop = Math.max(0, selectedRect.top - visibleTop);
      delta = Math.min(extraForStageBottom, maxShiftKeepingTop);
    }
  } else if (selectedRect.top < visibleTop) {
    delta = selectedRect.top - visibleTop;
  }
  if (Math.abs(delta) < 1) return;
  const main = stage.closest<HTMLElement>("main");
  if (main !== null) {
    const overflowY = window.getComputedStyle(main).overflowY;
    if ((overflowY === "auto" || overflowY === "scroll") && main.scrollHeight > main.clientHeight) {
      main.scrollTop += delta;
      return;
    }
  }
  window.scrollTo(window.scrollX, window.scrollY + delta);
}

export function splitTags(value: unknown): string[] {
  if (typeof value !== "string" || value.trim() === "") return [];
  return value.split(",").map((part) => part.trim()).filter((part) => part !== "");
}

export function isRecord(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function capitalize(value: string): string {
  return value === "" ? value : value.charAt(0).toUpperCase() + value.slice(1);
}
