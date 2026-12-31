// Pure Model and StudioSnapshot lookup helpers plus 4-corner desktop collision
// avoidance for DiagramSelectionCard.
import type { ModelViewerProps } from "@goadesign/model-viewer";
import { isRecord, modelItems } from "../domain/model-items";
import { serviceContractForElement } from "../domain/service-contracts";
import type {
  StudioChange, StudioClientPackage, StudioFlow, StudioMethod, StudioPulsePayload, StudioPulsePool,
  StudioPulseStream, StudioServiceContract, StudioSnapshot,
} from "../types";
import { isNarrowViewport } from "./stage";

export type DiffMarkKind = "added" | "changed" | "removed";

export type DiagramSnapshot = Pick<
  StudioSnapshot,
  | "model_json" | "service_contracts" | "subject_kind" | "change_id" | "request_revision" | "head_commit"
  | "flows" | "pulse_streams" | "pulse_pools" | "design_docs" | "areas" | "changes" | "trace_ticks"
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
export function readRelationshipActions(item: Record<string, unknown>): RelationshipActions | undefined {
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

// diagramSelection finds the item with this key and the facts that belong to
// it. It returns undefined when neither the option nor the Model has the item,
// even if a Goa service, stream or pool has that key: Contracts shows those.
// An item the option adds comes first and carries only the option's facts.
export function diagramSelection(
  snapshot: DiagramSnapshot,
  key: string,
  proposed?: ModelViewerProps["proposed"],
): DiagramSelection | undefined {
  const proposedBox = proposed?.elements.find((item) => item.key === key);
  if (proposedBox !== undefined) {
    const { kind = "Proposed item", name, description, technology } = proposedBox;
    return { origin: "proposed", itemKey: key, record: { kind, name, description, technology } };
  }
  const all = modelItems(snapshot.model_json);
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
      itemKey: key,
      record: {
        kind: "Proposed relationship",
        description: proposedArrow.description,
        technology: proposedArrow.technology,
        fromKey: from.key,
        fromName: from.name,
        toKey: to.key,
        toName: to.name,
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
  all: ReturnType<typeof modelItems>,
  namesByID: ReadonlyMap<string, string>,
  keysByID: ReadonlyMap<string, string>,
  key: string,
): SelectionRecord | undefined {
  for (const { item, baseKind } of all) {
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
