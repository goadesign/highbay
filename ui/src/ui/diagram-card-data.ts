// Pure Model and StudioSnapshot lookup helpers plus 4-corner desktop collision
// avoidance for DiagramSelectionCard.
import type { ModelViewerProps } from "@goadesign/model-viewer";
import { isRecord, modelItems, type ModelItem } from "../domain/model-items";
import { serviceContractForElement } from "../domain/service-contracts";
import type {
  StudioChange, StudioClientPackage, StudioFlow, StudioMethod, StudioPulsePayload, StudioPulsePool,
  StudioPulseStream, StudioServiceContract, StudioSnapshot,
} from "../types";
import { callEndNames, type DiagramViewportPosition } from "./diagram-layout";
import {
  DIAGRAM_CARD_OFFSET, pageRoom, screenEnd, sharesRoom, SHORTEST_DIAGRAM_CARD, shownDetailsLayout,
} from "./diagram-room";

export type DiffMarkKind = "added" | "changed" | "removed";

export type DiagramSnapshot = Pick<
  StudioSnapshot,
  | "model_json" | "service_contracts" | "subject_kind" | "change_id" | "request_revision" | "head_commit"
  | "layout_json" | "flows" | "pulse_streams" | "pulse_pools" | "design_docs" | "areas" | "changes" | "trace_ticks"
>;

export interface SelectionRelation {
  readonly key: string;
  readonly peerKey: string;
  readonly peerName: string;
  readonly description?: string;
  readonly technology?: string;
  readonly actions?: RelationshipActions;
}

// ElementSelectionRecord holds Model facts for a selected diagram box or person.
export interface ElementSelectionRecord {
  readonly kind: string;
  readonly name?: string;
  readonly description?: string;
  readonly technology?: string;
  // system names the software system the item sits in, when the Model says.
  readonly system?: string;
  readonly outgoing?: readonly SelectionRelation[];
  readonly incoming?: readonly SelectionRelation[];
}

// RelationshipStreamAction lists topics a relationship publishes or subscribes on one Pulse stream.
// An empty topics list follows Model's rule that every topic on the stream is included.
export interface RelationshipStreamAction {
  readonly stream: string;
  readonly topics: readonly string[];
}

// RelationshipPoolAction lists jobs a relationship dispatches or processes on one Pulse worker pool.
// An empty jobs list follows Model's rule that every job on the pool is included.
export interface RelationshipPoolAction {
  readonly pool: string;
  readonly jobs: readonly string[];
}

// RelationshipActions holds the exact calls, stream events, and pool jobs declared on one Model arrow.
export interface RelationshipActions {
  readonly transport?: string;
  readonly calls: readonly string[];
  readonly publishes: readonly RelationshipStreamAction[];
  readonly subscribes: readonly RelationshipStreamAction[];
  readonly dispatches: readonly RelationshipPoolAction[];
  readonly processes: readonly RelationshipPoolAction[];
}

// PulseActionLink is one deduplicated Pulse stream topic or worker-pool job
// shown inside a PulseActionGroup on a diagram card.
export interface PulseActionLink {
  readonly resourceKey: string;
  readonly itemKey?: string;
  readonly linkable: boolean;
}

// PulseActionGroup groups Pulse topics or jobs that share one actor and action
// role so each destination appears at most once per section.
export interface PulseActionGroup {
  readonly label: string;
  readonly items: readonly PulseActionLink[];
}

// RelationshipSelectionRecord holds Model facts for a selected saved or proposed arrow.
export interface RelationshipSelectionRecord {
  readonly kind: "Relationship" | "Proposed relationship";
  readonly description?: string;
  readonly technology?: string;
  readonly fromKey?: string;
  readonly fromName?: string;
  readonly toKey?: string;
  readonly toName?: string;
  // systems names the caller's software system and then the destination's, or the
  // one both sit in. It is missing unless the Model says for both ends.
  readonly systems?: readonly string[];
  readonly actions?: RelationshipActions;
}

export type SelectionRecord = ElementSelectionRecord | RelationshipSelectionRecord;

// ProposedSelection is an item that only the option in the preview adds. It has
// no saved service, stream or pool, even when one of them shares its key.
export interface ProposedSelection {
  readonly origin: "proposed";
  readonly itemKey: string;
  readonly record: SelectionRecord;
}

// SavedSelection is an item in the saved Model, with the service contract bound
// to it. A stream or job pool is never the item, even when it has the same key:
// it belongs to the arrows that use it.
export interface SavedSelection {
  readonly origin: "saved";
  readonly itemKey: string;
  readonly record: SelectionRecord;
  readonly service: StudioServiceContract | undefined;
}

// DiagramSelection is everything the details card shows about the selected item.
export type DiagramSelection = ProposedSelection | SavedSelection;

// isRelationshipRecord narrows a diagram selection to a saved or proposed arrow.
export function isRelationshipRecord(
  record: SelectionRecord | undefined,
): record is RelationshipSelectionRecord {
  return record !== undefined && (record.kind === "Relationship" || record.kind === "Proposed relationship");
}

// readRelationshipActions extracts the exact transport, calls, Pulse stream
// actions, and Pulse worker-pool actions from one raw Model relationship item.
// Returns undefined when the relationship declares none (for example visual-only
// arrows or implied system-context copies from AddImpliedRelationships).
function readRelationshipActions(item: Record<string, unknown>): RelationshipActions | undefined {
  const transport = typeof item.transport === "string" && item.transport !== "" ? item.transport : undefined;
  const calls = readUniqueStrings(item.calls);
  const publishes = readStreamActions(item.publishes);
  const subscribes = readStreamActions(item.subscribes);
  const dispatches = readPoolActions(item.dispatches);
  const processes = readPoolActions(item.processes);
  if (calls.length === 0 && publishes.length === 0 && subscribes.length === 0 &&
    dispatches.length === 0 && processes.length === 0) {
    return undefined;
  }
  return { transport, calls, publishes, subscribes, dispatches, processes };
}

// EXPOSURE_LABELS maps Goa method exposure kinds to compact badge labels.
export const EXPOSURE_LABELS: Record<StudioMethod["kind"], string> = {
  http: "HTTP",
  http_sse: "HTTP SSE",
  http_websocket: "WebSocket",
  grpc: "gRPC",
  grpc_stream: "gRPC stream",
  mcp_tool: "MCP tool",
  mcp_resource: "MCP resource",
};

// CLIENT_KIND_LABELS maps generated client package kinds to compact badge labels.
export const CLIENT_KIND_LABELS: Record<StudioClientPackage["kind"], string> = {
  grpc: "gRPC",
  http: "HTTP",
  mcp: "MCP",
  pulse_stream: "Event stream",
  pulse_pool: "Job pool",
  external: "External",
};

// SELECTION_CLEARANCE is the space around a chosen item for its outline.
const SELECTION_CLEARANCE = 8;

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

// placeDiagramCard opens the details in the part of the diagram that is on
// screen, 12px from its edges, so choosing an item always shows them. It tries
// the corners ([right, left] x [top, bottom]), then the place left of the zoom
// buttons for details too tall for a free corner. It never covers the zoom
// buttons, and takes the first place that covers the least of the selected item.
// Details taller than that part of the diagram continue below it while the page
// has room, then scroll inside.
export function placeDiagramCard(slot: HTMLDivElement, host: HTMLDivElement) {
  if (shownDetailsLayout(host) !== "over") return;
  const panel = slot.querySelector<HTMLElement>(".diagram-card-panel");
  const selected = host.querySelector<Element>("g.node.selected, g.edge.mdl-selected");
  if (panel === null || selected === null) return;
  const frame = host.getBoundingClientRect();
  const item = selected.getBoundingClientRect();
  const offset = DIAGRAM_CARD_OFFSET;
  const { top, bottom, end } = visibleDiagram(host, frame, SHORTEST_DIAGRAM_CARD + 2 * offset);
  slot.style.setProperty("--diagram-card-room", `${end - top - 2 * offset}px`);
  // Details grow to this size as they open.
  const { offsetWidth: width, offsetHeight: height } = panel;
  if (frame.width === 0 || width === 0 || height === 0) return;
  // covered measures how much of a rectangle details at this place would cover.
  // A straight arrow has no height or width of its own, so each side adds 1.
  const covered = (rect: DOMRect | undefined, x: number, y: number) => {
    if (rect === undefined || rect.width === 0 && rect.height === 0) return 0;
    const across = Math.min(rect.right, x + width) - Math.max(rect.left, x);
    const down = Math.min(rect.bottom, y + height) - Math.max(rect.top, y);
    return across < 0 || down < 0 ? 0 : (across + 1) * (down + 1);
  };
  const zoom = host.querySelector<Element>(".mdl-zoom")?.getBoundingClientRect();
  const left = frame.left + offset;
  const besideZoom = Math.max(left, (zoom?.left ?? frame.right) - width - offset);
  const ys = [top + offset, Math.max(top + offset, bottom - height - offset)];
  const places = [[frame.right - width - offset, left], [besideZoom]]
    .flatMap((xs) => ys.flatMap((y) => xs.map((x) => ({ x, y }))))
    .filter(({ x, y }) => covered(zoom, x, y) === 0);
  const spot = places.reduce(
    (best, place) => covered(item, place.x, place.y) < covered(item, best.x, best.y) ? place : best,
    places[0] ?? { x: left, y: top + offset },
  );
  const parent = slot.offsetParent instanceof HTMLElement ? slot.offsetParent.getBoundingClientRect() : frame;
  slot.style.setProperty("--diagram-card-x", `${spot.x - parent.left}px`);
  slot.style.setProperty("--diagram-card-y", `${spot.y - parent.top}px`);
}

// visibleDiagram finds the part of the diagram that is on screen: inside the
// page's main area, below the header and above the closed Agents panel. The main
// area scrolls and ends at the Agents panel while that is open. end is how far
// down details can continue. When less than shortest lies above it, top moves up
// over what precedes the diagram. A maximized diagram is above the header and
// Agents, and details of a diagram that is off screen stay with it.
function visibleDiagram(
  host: HTMLDivElement, frame: DOMRect, shortest: number,
): { top: number; bottom: number; end: number } {
  const page = host.closest("main")?.getBoundingClientRect() ?? frame;
  const header = document.querySelector(".workspace-top")?.getBoundingClientRect().bottom ?? 0;
  const screenTop = Math.max(header, page.top);
  const end = screenEnd(page);
  const maximized = host.closest('[data-maximized="true"]') !== null;
  if (maximized || frame.bottom <= screenTop || frame.top >= end) {
    return { top: frame.top, bottom: frame.bottom, end: frame.bottom };
  }
  return { top: Math.max(screenTop, Math.min(frame.top, end - shortest)), bottom: Math.min(frame.bottom, end), end };
}

// diagramSelection finds the item with this key and the facts that belong to
// it. It returns undefined when neither the option nor the Model has the item,
// even if a Goa service, stream or pool has that key: Contracts shows those.
// An item the option adds comes first and carries only the option's facts.
export function diagramSelection(
  snapshot: DiagramSnapshot,
  key: string,
  proposed?: ModelViewerProps["proposed"],
): DiagramSelection | undefined {
  const all = modelItems(snapshot.model_json);
  const proposedBox = proposed?.elements.find((item) => item.key === key);
  if (proposedBox !== undefined) {
    const { kind = "Proposed item", name, description, technology } = proposedBox;
    const place = proposedPlace(all, proposedBox);
    const system = place?.inside ? systemName(place.system) : undefined;
    return { origin: "proposed", itemKey: key, record: { kind, name, description, technology, system } };
  }
  const namesByID = new Map<string, string>();
  const keysByID = new Map<string, string>();
  for (const { item, baseKind } of all) {
    if (baseKind !== "Relationship" && typeof item.id === "string") {
      if (typeof item.name === "string") namesByID.set(item.id, item.name);
      keysByID.set(item.id, typeof item.key === "string" && item.key !== "" ? item.key : item.id);
    }
  }
  const proposedArrow = proposed?.relationships.find((item) => item.key === key);
  if (proposedArrow !== undefined) {
    const end = (endKey: string): { key?: string; name: string; place?: SystemPlace } => {
      const added = proposed?.elements.find((item) => item.key === endKey);
      if (added !== undefined) return { name: added.name, place: proposedPlace(all, added) };
      const id = [...keysByID].find(([, itemKey]) => itemKey === endKey)?.[0];
      return id === undefined ? { name: endKey } : { key: endKey, name: namesByID.get(id) ?? endKey, place: savedPlace(all, id) };
    };
    const from = end(proposedArrow.sourceKey);
    const to = end(proposedArrow.destinationKey);
    return {
      origin: "proposed",
      itemKey: key,
      record: {
        kind: "Proposed relationship",
        description: proposedArrow.description,
        technology: proposedArrow.technology,
        fromKey: from.key,
        fromName: from.name,
        toKey: to.key,
        toName: to.name,
        systems: callSystems(from.place, to.place),
      },
    };
  }
  const record = savedRecord(all, namesByID, keysByID, key);
  if (record === undefined) return undefined;
  return {
    origin: "saved",
    itemKey: key,
    record,
    service: serviceContractForElement(snapshot.service_contracts, key),
  };
}

// SystemPlace is where one end of a call sits: inside a software system, or as a
// system itself.
interface SystemPlace {
  readonly system: Record<string, unknown>;
  readonly inside: boolean;
}

// savedPlace finds where the Model puts the box with this ID. A person has none.
function savedPlace(all: readonly ModelItem[], id: string | undefined): SystemPlace | undefined {
  const box = id === undefined ? undefined : all.find((entry) => entry.baseKind !== "Relationship" && entry.item.id === id);
  return box?.system === undefined ? undefined : { system: box.system, inside: box.system !== box.item };
}

// proposedPlace finds where an option puts a box it adds. An outside system is
// its own. Any other box without a parent has no known system.
function proposedPlace(
  all: readonly ModelItem[],
  box: NonNullable<ModelViewerProps["proposed"]>["elements"][number],
): SystemPlace | undefined {
  if (box.tags?.includes("External")) return { system: { name: box.name }, inside: false };
  const { parentKey } = box;
  const system = parentKey === undefined ? undefined : all.find((entry) =>
    entry.baseKind === "System" && (entry.item.key === parentKey || entry.item.id === parentKey))?.item;
  return system === undefined ? undefined : { system, inside: true };
}

// callSystems names the systems a call runs between, or the one it stays in. A
// call between two systems already names both in its title.
function callSystems(from: SystemPlace | undefined, to: SystemPlace | undefined): readonly string[] | undefined {
  if (from === undefined || to === undefined || (!from.inside && !to.inside)) return undefined;
  const caller = systemName(from.system);
  const destination = systemName(to.system);
  if (caller === undefined || destination === undefined) return undefined;
  return from.system === to.system ? [caller] : [caller, destination];
}

// systemName reads the authored name of a software system.
function systemName(system: Record<string, unknown> | undefined): string | undefined {
  return typeof system?.name === "string" && system.name !== "" ? system.name : undefined;
}

// boxContract finds the contract of the Goa service bound to a Model box, with
// the box's name as the diagram draws it. It returns undefined when no service
// is bound to the box, even if a service, stream or pool shares its key.
export function boxContract(
  snapshot: DiagramSnapshot,
  key: string | undefined,
  name: string | undefined,
): { readonly serviceKey: string; readonly name: string } | undefined {
  const service = serviceContractForElement(snapshot.service_contracts, key);
  return service === undefined ? undefined : { serviceKey: service.service_key, name: name ?? service.service_key };
}

// savedRecord describes the Model box or arrow with this key. A box also lists
// the arrows that start or end at it.
function savedRecord(
  all: readonly ModelItem[],
  namesByID: ReadonlyMap<string, string>,
  keysByID: ReadonlyMap<string, string>,
  key: string,
): SelectionRecord | undefined {
  for (const { item, baseKind, system } of all) {
    if ((item.key ?? item.id) !== key) continue;
    if (baseKind === "Relationship") {
      const fromID = typeof item.sourceId === "string" ? item.sourceId : undefined;
      const toID = typeof item.destinationId === "string" ? item.destinationId : undefined;
      return {
        kind: "Relationship",
        description: typeof item.description === "string" ? item.description : undefined,
        technology: typeof item.technology === "string" ? item.technology : undefined,
        fromKey: fromID === undefined ? undefined : keysByID.get(fromID) ?? fromID,
        fromName: fromID === undefined ? undefined : namesByID.get(fromID) ?? fromID,
        toKey: toID === undefined ? undefined : keysByID.get(toID) ?? toID,
        toName: toID === undefined ? undefined : namesByID.get(toID) ?? toID,
        systems: callSystems(savedPlace(all, fromID), savedPlace(all, toID)),
        actions: readRelationshipActions(item),
      };
    }
    const elementID = typeof item.id === "string" ? item.id : undefined;
    const outgoing: SelectionRelation[] = [];
    const incoming: SelectionRelation[] = [];
    if (elementID !== undefined) {
      for (const rel of all) {
        if (rel.baseKind !== "Relationship") continue;
        const relKey = typeof rel.item.key === "string" && rel.item.key !== "" ? rel.item.key
          : typeof rel.item.id === "string" ? rel.item.id : "";
        const sourceID = typeof rel.item.sourceId === "string" ? rel.item.sourceId : undefined;
        const destID = typeof rel.item.destinationId === "string" ? rel.item.destinationId : undefined;
        const relDesc = typeof rel.item.description === "string" && rel.item.description !== "" ? rel.item.description : undefined;
        const relTech = typeof rel.item.technology === "string" && rel.item.technology !== "" ? rel.item.technology : undefined;
        const actions = readRelationshipActions(rel.item);
        if (sourceID === elementID && destID !== undefined) {
          outgoing.push({
            key: relKey,
            peerKey: keysByID.get(destID) ?? destID,
            peerName: namesByID.get(destID) ?? destID,
            description: relDesc,
            technology: relTech,
            actions,
          });
        }
        if (destID === elementID && sourceID !== undefined) {
          incoming.push({
            key: relKey,
            peerKey: keysByID.get(sourceID) ?? sourceID,
            peerName: namesByID.get(sourceID) ?? sourceID,
            description: relDesc,
            technology: relTech,
            actions,
          });
        }
      }
    }
    const tags = splitTags(item.tags);
    const kind = baseKind === "Person" ? baseKind
      : tags.includes("External") ? "Outside system"
        : tags.includes("Event stream") ? "Event stream"
          : tags.includes("State store") ? "Data store"
            : baseKind;
    return {
      kind,
      name: typeof item.name === "string" ? item.name : undefined,
      description: typeof item.description === "string" ? item.description : undefined,
      technology: typeof item.technology === "string" ? item.technology : undefined,
      system: system === item ? undefined : systemName(system),
      outgoing,
      incoming,
    };
  }
  return undefined;
}

// PulseResource is a stream or job pool that an arrow at the selected box uses,
// with what Contracts holds about it. The arrow links the two. Their keys don't.
export interface PulseResource {
  readonly kindLabel: "Event stream" | "Job pool";
  readonly key: string;
  // contractKey opens the whole resource in Contracts.
  readonly contractKey: string;
  readonly limit: string;
  readonly description: string | undefined;
  readonly itemsLabel: "Topics" | "Jobs";
  readonly items: Readonly<Record<string, StudioPulsePayload>>;
  readonly users: readonly { readonly label: string; readonly services: readonly StudioServiceContract[] }[];
  // change is what the proposal does to the resource itself.
  readonly change: StudioChange | undefined;
}

// usedPulseResources lists once each declared stream and job pool that these
// arrows use. It leaves out a resource that the draft hasn't declared yet,
// because nothing is known about it. The arrow's own details still name it.
export function usedPulseResources(snapshot: DiagramSnapshot, arrows: readonly SelectionRelation[]): PulseResource[] {
  const actions = arrows.flatMap((arrow) => arrow.actions ?? []);
  const streams = new Set(actions.flatMap((item) => [...item.publishes, ...item.subscribes]).map((use) => use.stream));
  const pools = new Set(actions.flatMap((item) => [...item.dispatches, ...item.processes]).map((use) => use.pool));
  const services = snapshot.service_contracts;
  const changeOf = (kind: StudioChange["kind"], key: string) => snapshot.subject_kind !== "proposal" ? undefined :
    snapshot.changes.find((change) => change.kind === kind && change.key === key);
  return [
    ...snapshot.pulse_streams.filter((stream) => streams.has(stream.key)).map((stream): PulseResource => ({
      kindLabel: "Event stream", key: stream.key, contractKey: `stream:${stream.key}`,
      limit: stream.unbounded ? "Unbounded stream" : `Max ${stream.max_len.toLocaleString()} events`,
      description: stream.description, itemsLabel: "Topics", items: stream.topics,
      users: [
        { label: "Published by", services: services.filter((item) => item.publishes.some((event) => event.stream_key === stream.key)) },
        { label: "Subscribed by", services: services.filter((item) => item.subscribes.some((event) => event.stream_key === stream.key)) },
      ],
      change: changeOf("stream", stream.key),
    })),
    ...snapshot.pulse_pools.filter((pool) => pools.has(pool.key)).map((pool): PulseResource => ({
      kindLabel: "Job pool", key: pool.key, contractKey: `pool:${pool.key}`,
      limit: `Max ${pool.max_queued_jobs.toLocaleString()} queued jobs`,
      description: pool.description, itemsLabel: "Jobs", items: pool.jobs,
      users: [
        { label: "Dispatched by", services: services.filter((item) => item.dispatches.some((job) => job.pool_key === pool.key)) },
        { label: "Processed by", services: services.filter((item) => item.processes.some((job) => job.pool_key === pool.key)) },
      ],
      change: changeOf("pool", pool.key),
    })),
  ];
}

// summarizeProposalChanges lists what the proposal changes about the selected
// item and its bound service. A change's key is unique only within its kind: a
// box and another box's Goa service can both be "web-client". A changed stream
// or pool shows in its own entry.
export function summarizeProposalChanges(
  changes: readonly StudioChange[],
  { itemKey, service }: SavedSelection,
): string[] {
  const matched = changes.filter((change) => {
    switch (change.kind) {
      case "person": case "software_system": case "container": case "component": case "relationship":
        return change.key === itemKey;
      case "service":
        return change.key === service?.service_key;
      case "method": case "agent": case "tool": case "client":
        return service !== undefined && change.parent_key === service.service_key;
      default:
        return false;
    }
  });
  const lines: string[] = [];
  for (const change of matched.slice(0, 3)) {
    const line = change.after?.trim() || `${capitalize(change.change)} ${change.title}`;
    if (!lines.includes(line)) lines.push(line);
  }
  return lines;
}

// collectServiceCallers groups declared calls and incoming arrows by the caller's Model key.
export function collectServiceCallers(
  service: StudioServiceContract,
  incoming: readonly SelectionRelation[],
  contracts: readonly StudioServiceContract[],
): { key: string; label: string; service?: StudioServiceContract; detail?: string }[] {
  const byKey = new Map<string, { label: string; service?: StudioServiceContract; methods: string[]; desc?: string }>();
  for (const method of service.methods) {
    for (const caller of method.callers) {
      const callerKey = caller.caller_key;
      const callerService = caller.service_key === undefined ? undefined :
        contracts.find((item) => item.service_key === caller.service_key);
      const rel = incoming.find((item) => item.key === caller.relationship_key);
      const existing = byKey.get(callerKey) ?? {
        label: callerService?.title ?? rel?.peerName ?? callerKey,
        service: callerService,
        methods: [],
        desc: rel?.description,
      };
      if (!existing.methods.includes(method.name)) existing.methods.push(method.name);
      byKey.set(callerKey, existing);
    }
  }
  for (const rel of incoming) {
    if (byKey.has(rel.peerKey)) continue;
    const callerService = serviceContractForElement(contracts, rel.peerKey);
    byKey.set(rel.peerKey, {
      label: callerService?.title ?? rel.peerName,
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

// collectRelationshipFlowSteps returns flow steps whose compiled trace_ticks
// record relationshipKey in c4_edge_keys.
export function collectRelationshipFlowSteps(
  snapshot: DiagramSnapshot,
  relationshipKey: string,
): { flow: StudioFlow; stepKey?: string; stepNumber?: number; stepSummary?: string }[] {
  const results: { flow: StudioFlow; stepKey?: string; stepNumber?: number; stepSummary?: string }[] = [];
  const seen = new Set<string>();
  for (const tick of snapshot.trace_ticks) {
    for (const cue of tick.steps) {
      if (!cue.c4_edge_keys.includes(relationshipKey)) continue;
      const flow = snapshot.flows.find((item) => item.key === tick.flow_key);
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
  return results.slice(0, 6);
}

// expandStreamTopics resolves a Pulse stream declaration's topic list,
// expanding an empty list to every topic declared on the evaluated stream.
export function expandStreamTopics(
  action: RelationshipStreamAction,
  streams: readonly StudioPulseStream[],
): readonly string[] {
  if (action.topics.length > 0) return action.topics;
  const evaluated = streams.find((item) => item.key === action.stream);
  return evaluated === undefined ? [] : Object.keys(evaluated.topics).sort();
}

// expandPoolJobs resolves a Pulse worker-pool declaration's job list,
// expanding an empty list to every job declared on the evaluated pool.
export function expandPoolJobs(
  action: RelationshipPoolAction,
  pools: readonly StudioPulsePool[],
): readonly string[] {
  if (action.jobs.length > 0) return action.jobs;
  const evaluated = pools.find((item) => item.key === action.pool);
  return evaluated === undefined ? [] : Object.keys(evaluated.jobs).sort();
}

// pulseActionLabels returns the three mutually exclusive role labels for Pulse
// stream events or worker-pool jobs, naming actorName explicitly on arrow cards
// and using bare capitalized verbs on service cards where the title names the actor.
export function pulseActionLabels(
  kind: "events" | "jobs",
  actorName?: string,
): { readonly both: string; readonly primary: string; readonly secondary: string } {
  const actor = actorName?.trim() ?? "";
  if (kind === "events") {
    return actor !== ""
      ? {
        both: `${actor} publishes and subscribes to`,
        primary: `${actor} publishes`,
        secondary: `${actor} subscribes to`,
      }
      : {
        both: "Publishes and subscribes to",
        primary: "Publishes",
        secondary: "Subscribes to",
      };
  }
  return actor !== ""
    ? {
      both: `${actor} dispatches and processes`,
      primary: `${actor} dispatches`,
      secondary: `${actor} processes`,
    }
    : {
      both: "Dispatches and processes",
      primary: "Dispatches",
      secondary: "Processes",
    };
}

// groupPulseActions merges two Pulse verb lists (publishes/subscribes or
// dispatches/processes) so each unique (resourceKey, itemKey) link appears once,
// grouped into both roles, primary-only, and secondary-only in first-seen order.
export function groupPulseActions(
  primary: readonly PulseActionLink[],
  secondary: readonly PulseActionLink[],
  labels: { readonly both: string; readonly primary: string; readonly secondary: string },
): PulseActionGroup[] {
  const byKey = new Map<string, { item: PulseActionLink; primary: boolean; secondary: boolean }>();
  const add = (entries: readonly PulseActionLink[], role: "primary" | "secondary") => {
    for (const item of entries) {
      const key = `${item.resourceKey}\0${item.itemKey ?? ""}`;
      const existing = byKey.get(key);
      if (existing === undefined) {
        byKey.set(key, { item, primary: role === "primary", secondary: role === "secondary" });
      } else {
        existing[role] = true;
      }
    }
  };
  add(primary, "primary");
  add(secondary, "secondary");

  const both: PulseActionLink[] = [];
  const primaryOnly: PulseActionLink[] = [];
  const secondaryOnly: PulseActionLink[] = [];
  for (const entry of byKey.values()) {
    if (entry.primary && entry.secondary) both.push(entry.item);
    else if (entry.primary) primaryOnly.push(entry.item);
    else secondaryOnly.push(entry.item);
  }
  const groups: PulseActionGroup[] = [];
  if (both.length > 0) groups.push({ label: labels.both, items: both });
  if (primaryOnly.length > 0) groups.push({ label: labels.primary, items: primaryOnly });
  if (secondaryOnly.length > 0) groups.push({ label: labels.secondary, items: secondaryOnly });
  return groups;
}

export function collectPersonStartedFlows(snapshot: DiagramSnapshot, actorKey: string): StudioFlow[] {
  return snapshot.flows.filter((flow) =>
    flow.steps.some((step) => step.actor_key === actorKey && step.kind === "trigger"),
  );
}

// collectElementFlows lists the flows that use the selected box: its service,
// the person, or the streams and job pools that its arrows use.
export function collectElementFlows(
  snapshot: DiagramSnapshot,
  itemKey: string,
  service: StudioServiceContract | undefined,
  resources: readonly PulseResource[],
  isPerson: boolean,
): StudioFlow[] {
  const flows = snapshot.flows;
  if (service !== undefined) {
    const serviceAreas = new Set(snapshot.areas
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
  if (isPerson) {
    const started = new Set(collectPersonStartedFlows(snapshot, itemKey).map((flow) => flow.key));
    return flows.filter((flow) => !started.has(flow.key) && flow.steps.some((step) => step.actor_key === itemKey));
  }
  const tickedFlows = new Set(
    snapshot.trace_ticks
      .filter((tick) => tick.steps.some((cue) => cue.container_key === itemKey))
      .map((tick) => tick.flow_key),
  );
  const used = new Set(resources.map((resource) => resource.contractKey));
  return flows.filter((flow) => tickedFlows.has(flow.key) || flow.steps.some((step) =>
    step.actor_key === itemKey ||
    step.publishes.some((event) => used.has(`stream:${event.stream_key}`)) ||
    [...step.dispatches, ...step.processes].some((job) => used.has(`pool:${job.pool_key}`)),
  ));
}

// keepSelectionInView scrolls only when the selected item isn't fully on screen,
// clear of the top bar, the zoom buttons and the Agents box. The diagram moves
// first, then the page around it, and neither changes the scale. For a call, the
// diagram also shows the names at both ends when they fit. Details below or
// beside the diagram take room from it, so the page brings the whole diagram, and
// its key when that fits too. Details open instead of the diagram come into view
// themselves, and the diagram behind them keeps its place.
export function keepSelectionInView(stage: HTMLElement | null, card: HTMLElement | null) {
  const item = selectedPart(stage);
  if (!stage || !item) return;
  const layout = shownDetailsLayout(stage);
  const shares = sharesRoom(layout);
  if (shares && !card) return;
  const instead = layout === "instead" && card?.querySelector('.diagram-card-panel[data-state="open"]') != null;
  // A dialog or a maximized diagram covers the page, which stays where it is.
  const cover = stage.closest('dialog, [data-maximized="true"]');
  const topbar = cover === null ? document.querySelector(".workspace-top")?.getBoundingClientRect().bottom ?? 0 : 0;
  const page = stage.closest("main");
  const call = item.closest("g.edge");
  const withEnds = call === null ? [item] : [item, ...callEndNames(call)];
  for (let around = item.parentElement; around !== null; around = around === cover ? null : around.parentElement) {
    if (!/auto|scroll/.test(window.getComputedStyle(around).overflow)) continue;
    const frame = around.getBoundingClientRect();
    if (stage.contains(around)) {
      if (instead) continue;
      // Part of a diagram with floating details can be behind the top bar or Agents.
      const seen = shares || cover !== null || page === null ? frame
        : { top: Math.max(frame.top, topbar, page.getBoundingClientRect().top), bottom: Math.min(frame.bottom, screenEnd(page.getBoundingClientRect())) };
      const { top, bottom } = seen.top < seen.bottom ? seen : frame;
      const rows = shownExtent(withEnds, "top", "bottom", bottom - top);
      around.scrollTop += scrollIntoRoom(item, rows.first, rows.last, top, bottom);
      const box = item.getBoundingClientRect();
      const zoom = stage.querySelector(".mdl-zoom")?.getBoundingClientRect();
      const besideZoom = zoom !== undefined && zoom.top < box.bottom && zoom.bottom > box.top;
      const right = besideZoom ? Math.min(frame.right, zoom.left) : frame.right;
      // The name is in the middle of a box, so a box wider than the room shows that.
      const columns = shownExtent(withEnds, "left", "right", right - frame.left);
      around.scrollLeft += columns.last - columns.first > right - frame.left
        ? (columns.first + columns.last - frame.left - right) / 2
        : scrollIntoRoom(item, columns.first, columns.last, frame.left, right);
      continue;
    }
    const roomTop = Math.max(frame.top, topbar);
    const pageEnd = cover === null ? screenEnd(frame) : Math.min(window.innerHeight, frame.bottom);
    if (!shares || card === null) {
      const { top, bottom } = item.getBoundingClientRect();
      around.scrollTop += scrollIntoRoom(item, top, bottom, roomTop, pageEnd);
      continue;
    }
    const cardBox = card.getBoundingClientRect();
    if (instead) {
      around.scrollTop += scrollIntoRoom(card, cardBox.top, cardBox.bottom, roomTop, pageEnd);
      continue;
    }
    const drawing = stage.getBoundingClientRect();
    const key = stage.parentElement?.querySelector(":scope > .model-legend-space")?.getBoundingClientRect();
    if (key !== undefined && key.bottom - drawing.top <= pageEnd - roomTop) {
      around.scrollTop += scrollIntoRoom(stage, drawing.top, key.bottom, roomTop, pageEnd);
      continue;
    }
    // Beside the diagram, the card leaves it the full height. A card pushed
    // below the frame sticks to its end once the diagram is back.
    const roomBottom = cardBox.left >= drawing.right
      ? roomTop + drawing.height
      : Math.min(cardBox.top, frame.bottom - cardBox.height);
    const target = drawing.height > roomBottom - roomTop ? item : stage;
    const { top, bottom } = target.getBoundingClientRect();
    around.scrollTop += scrollIntoRoom(target, top, bottom, roomTop, roomBottom);
  }
}

// reserveSelectionRoom tells the stylesheet how much height the drawing keeps
// beside open details: enough for the selected item or the zoom buttons,
// whichever is taller. An item zoomed past half of the page's room claims only
// that half, so its details stay usable. A key inside the drawing, beside the
// zoom buttons, adds its own height. The height of a key below the drawing keeps
// a very short window from squeezing both.
export function reserveSelectionRoom(stage: HTMLElement | null) {
  const area = stage?.parentElement;
  const page = stage?.closest("main");
  const item = selectedPart(stage);
  if (!stage || !area || !page || !item) return;
  const { top, end } = pageRoom(page);
  const half = (end - top) / 2;
  const height = (part: Element | null) => part?.getBoundingClientRect().height ?? 0;
  const needed = Math.max(
    height(stage.querySelector(".mdl-zoom")), Math.min(height(item), half) + height(stage.querySelector(".model-legend-space")),
  );
  area.style.setProperty("--diagram-item-room", `${Math.ceil(needed) + 2 * SELECTION_CLEARANCE}px`);
  area.style.setProperty("--diagram-key-room", `${Math.ceil(height(area.querySelector(":scope > .model-legend-space")))}px`);
}

// watchCardRoom calls onLost when a card the person could see may have lost its
// place: the diagram became wider or narrower, as when Reference opens beside
// it, or the page around it shrank so far, as when the Agents panel opens, that
// the card no longer fits below the top of the element that holds it, where the
// diagram starts. A card they scrolled away from stays there as the page shrinks.
export function watchCardRoom(card: HTMLElement | null, onLost: () => void) {
  const holder = card?.parentElement;
  const page = card?.closest("main");
  if (!card || !holder || !page || typeof ResizeObserver === "undefined") return;
  const visibleBottom = () => Math.min(page.getBoundingClientRect().bottom, window.innerHeight);
  let lastBottom = visibleBottom();
  let lastWidth = holder.clientWidth;
  let lastHeight = holder.clientHeight;
  const observer = new ResizeObserver(() => {
    const bottom = visibleBottom();
    const needed = holder.getBoundingClientRect().top + card.offsetHeight;
    // Details open instead of the diagram are as tall as their holder.
    const refilled = shownDetailsLayout(card) === "instead" && holder.clientHeight !== lastHeight;
    if (refilled || holder.clientWidth !== lastWidth || needed <= lastBottom && needed > bottom) onLost();
    lastBottom = bottom;
    lastWidth = holder.clientWidth;
    lastHeight = holder.clientHeight;
  });
  observer.observe(page);
  observer.observe(holder);
  return () => observer.disconnect();
}

export function splitTags(value: unknown): string[] {
  if (typeof value !== "string" || value.trim() === "") return [];
  return value.split(",").map((part) => part.trim()).filter((part) => part !== "");
}

// selectedPart is what has to be seen of the selected item: a box, or the label
// of a call.
function selectedPart(stage: HTMLElement | null | undefined): Element | null {
  const selected = stage?.querySelector("g.node.selected") ?? stage?.querySelector("g.edge.mdl-selected") ?? null;
  return selected?.matches(".edge") ? selected.querySelector('text[data-field="label"]') ?? selected : selected;
}

// shownExtent spans all the parts along one axis when they fit the room together,
// and only the first part otherwise.
function shownExtent(
  parts: readonly Element[], start: "top" | "left", end: "bottom" | "right", room: number,
): { first: number; last: number } {
  const boxes = parts.map((part) => part.getBoundingClientRect());
  const first = Math.min(...boxes.map((box) => box[start]));
  const last = Math.max(...boxes.map((box) => box[end]));
  return last - first <= room ? { first, last } : { first: boxes[0][start], last: boxes[0][end] };
}

// selectionShows tells whether the person could see any of the selected item in
// the view they had before the diagram was resized.
export function selectionShows(stage: HTMLElement, scroller: HTMLElement | null, before: DiagramViewportPosition): boolean {
  const item = selectedPart(stage)?.getBoundingClientRect();
  if (item === undefined) return false;
  const frame = stage.getBoundingClientRect();
  const { top, end } = pageRoom(stage.closest("main"));
  const across = (scroller?.scrollLeft ?? 0) - before.curScrollLeft;
  const down = (scroller?.scrollTop ?? 0) - before.curScrollTop;
  return item.right + across > frame.left && item.left + across < frame.left + before.prevWidth &&
    item.bottom + down > Math.max(frame.top, top) && item.top + down < Math.min(frame.top + before.prevHeight, end);
}

// scrollIntoRoom is the least scrolling that shows an item between start and
// end. An item that is not on screen at all comes to the middle, so the person
// sees what is around it. One that is cut off stops short of the edge, where its
// outline shows. A box larger than the room shows its name first, and a call
// without a label shows its middle.
function scrollIntoRoom(item: Element, first: number, last: number, start: number, end: number): number {
  const fits = last - first <= end - start;
  if (fits && (last <= start || first >= end) || !fits && item.matches(".edge")) return (first + last - start - end) / 2;
  if (first >= start && last <= end) return 0;
  const clearance = Math.max(0, Math.min(SELECTION_CLEARANCE, (end - start - last + first) / 2));
  return Math.min(first - start - clearance, Math.max(0, last - end + clearance));
}

function capitalize(value: string): string {
  return value === "" ? value : value.charAt(0).toUpperCase() + value.slice(1);
}

// readUniqueStrings extracts non-empty strings from an unknown JSON array, preserving order.
function readUniqueStrings(value: unknown): string[] {
  if (!Array.isArray(value)) return [];
  const out: string[] = [];
  for (const entry of value) {
    if (typeof entry === "string" && entry !== "" && !out.includes(entry)) out.push(entry);
  }
  return out;
}

// readStreamActions decodes Model relationship publishes/subscribes arrays.
function readStreamActions(value: unknown): RelationshipStreamAction[] {
  if (!Array.isArray(value)) return [];
  const out: RelationshipStreamAction[] = [];
  for (const entry of value) {
    if (!isRecord(entry) || typeof entry.stream !== "string" || entry.stream === "") continue;
    out.push({ stream: entry.stream, topics: readUniqueStrings(entry.topics) });
  }
  return out;
}

// readPoolActions decodes Model relationship dispatches/processes arrays.
function readPoolActions(value: unknown): RelationshipPoolAction[] {
  if (!Array.isArray(value)) return [];
  const out: RelationshipPoolAction[] = [];
  for (const entry of value) {
    if (!isRecord(entry) || typeof entry.pool !== "string" || entry.pool === "") continue;
    out.push({ pool: entry.pool, jobs: readUniqueStrings(entry.jobs) });
  }
  return out;
}
