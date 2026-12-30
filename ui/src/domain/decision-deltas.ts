// Diagram preview derived from a Studio option's structural deltas
// onto ModelViewer proposed elements, relationships, diff marks, and plain-English
// architecture impact lines so users preview what each choice changes before sending.
import type { StudioProposedDelta, StudioSnapshot, RevisionDecision, RevisionOption } from "../types";

export interface DecisionDiagramPreview {
  readonly viewKey: string | undefined;
  readonly architectureViewKey: string | undefined;
  readonly proposed: {
    elements: {
      key: string;
      name: string;
      kind?: string;
      tags?: readonly string[];
      description?: string;
      parentKey?: string;
    }[];
    relationships: {
      key: string;
      sourceKey: string;
      destinationKey: string;
      description?: string;
      technology?: string;
    }[];
  };
  readonly diffMarks: Record<string, "added" | "changed" | "removed">;
  readonly highlightedKeys: ReadonlySet<string>;
  readonly impactLines: readonly string[];
  readonly hasStructuralImpact: boolean;
}

// OptionStream is one event stream an option adds topics to.
interface OptionStream {
  readonly topics: string[];
  // declared is true when the evaluated design already has the stream.
  readonly declared: boolean;
  // first is the change whose line describes every topic.
  readonly first: StudioProposedDelta;
}

// ModelArrow is one relationship the evaluated design already draws.
interface ModelArrow {
  readonly key: string;
  readonly sourceKey: string;
  readonly destinationKey: string;
  // transport is how the source makes every call on this arrow, when declared.
  readonly transport?: string;
  readonly calls: readonly string[];
  // carriesPulse is true when the arrow also stands for events or jobs.
  readonly carriesPulse: boolean;
}

const TRANSPORT_NAMES: Readonly<Record<string, string>> = { grpc: "gRPC", http: "HTTP", mcp: "MCP" };

interface ParsedModelTopology {
  // systemKeyByView names the system each Services view describes. The server
  // leaves it out of the proposal view when no single system owns the services.
  readonly systemKeyByView: ReadonlyMap<string, string>;
  readonly elementNameByKey: ReadonlyMap<string, string>;
  readonly existingKeys: ReadonlySet<string>;
  readonly keyByID: ReadonlyMap<string, string>;
  readonly relationships: readonly ModelArrow[];
  readonly viewElementKeys: ReadonlyMap<string, ReadonlySet<string>>;
}

// buildDecisionDiagramPreview translates one decision option's declared deltas
// into ModelViewer overlays and plain-English impact summaries anchored to the
// same evaluated snapshot.
export function buildDecisionDiagramPreview(
  snapshot: Pick<StudioSnapshot, "model_json" | "proposal_view_key" | "services_views" | "system_context_views" | "landscape_views" | "flows" | "areas" | "pulse_streams">,
  decision: RevisionDecision,
  option: RevisionOption | undefined,
): DecisionDiagramPreview {
  const topology = parseModelTopology(snapshot.model_json);
  const elements: DecisionDiagramPreview["proposed"]["elements"] = [];
  const relationships: DecisionDiagramPreview["proposed"]["relationships"] = [];
  const diffMarks: Record<string, "added" | "changed" | "removed"> = {};
  // referenced holds what the option touches. highlighted is what the drawing
  // colors blue, and a blue arrow would hide the color of its own change.
  const referenced = new Set<string>();
  const highlighted = new Set<string>();
  const impactLines: string[] = [];
  const addedElements = new Set<string>();
  // Names of the added boxes that belong inside one of the design's systems.
  const needsOwner: string[] = [];
  const viewKey = option?.diagram_view_key;
  const ownerKey = viewKey === undefined ? undefined : topology.systemKeyByView.get(viewKey);

  // Container and call changes refer to boxes by Model key. A Goa service or an
  // area can use the same key for something else, so only the Model names a box.
  const boxName = (key: string): string => topology.elementNameByKey.get(key) ?? humanizeIdentifier(key);

  const decisionFlow = (snapshot.flows ?? []).find((item) => item.key === decision.flow_key);
  // One entry per stream the option names, however many topics it adds.
  const streams = new Map<string, OptionStream>();
  for (const delta of option?.deltas ?? []) {
    if (delta.op !== "adds_stream" || delta.detail === undefined) continue;
    const stream = streams.get(delta.target) ?? {
      topics: [], first: delta,
      declared: (snapshot.pulse_streams ?? []).some((item) => item.key === delta.target),
    };
    stream.topics.push(delta.detail);
    streams.set(delta.target, stream);
  }

  // freeKey returns base, or base with a number, so that a box or call this
  // preview adds never shares a key with the Model or another part of the option.
  const targets = new Set((option?.deltas ?? []).flatMap((delta) =>
    delta.op === "adds_stream" ? [] : [delta.target, delta.detail]));
  const freeKey = (base: string): string => {
    let key = base;
    for (let copy = 2; topology.existingKeys.has(key) || topology.keyByID.has(key)
      || targets.has(key) || Object.hasOwn(diffMarks, key); copy++) key = `${base} (${copy})`;
    return key;
  };

  if (option !== undefined) {
    (option.deltas ?? []).forEach((delta, index) => {
      applyDelta(delta, index, {
        topology,
        ownerKey,
        decisionFlow,
        snapshot,
        streams,
        inDraft: option.in_draft,
        deltas: option.deltas,
        boxName,
        freeKey,
        elements,
        relationships,
        diffMarks,
        referenced,
        impactLines,
        addedElements,
        needsOwner,
      });
    });
  }

  // Nothing ties a stream's key to a Model box. Draw a new stream as its own box
  // under a key that no box, call or mark uses. A declared stream stays text.
  for (const [streamKey, stream] of streams) {
    if (stream.declared) continue;
    const key = freeKey(streamKey);
    const name = humanizeIdentifier(streamKey);
    needsOwner.push(name);
    elements.push({
      key, name, kind: "Event stream", tags: ["Event stream"],
      description: `${stream.topics.length === 1 ? "Topic" : "Topics"} ${stream.topics.join(", ")}`, parentKey: ownerKey,
    });
    diffMarks[key] = "added";
    referenced.add(key);
  }

  // Without a change in the drawing, highlight what the option touches, or else
  // the service whose step the question is about.
  if (elements.length === 0 && relationships.length === 0 && Object.keys(diffMarks).length === 0) {
    if (referenced.size === 0) {
      const flow = (snapshot.flows ?? []).find((item) => item.key === decision.flow_key);
      const step = decision.step_key === undefined ? undefined : flow?.steps.find((item) => item.key === decision.step_key);
      const area = step?.area_key === undefined ? undefined : (snapshot.areas ?? []).find((item) => item.key === step.area_key);
      if (area?.container_key !== undefined) referenced.add(area.container_key);
    }
    for (const key of referenced) highlighted.add(key);
  }

  // Keep Open Architecture anchored to a real Architecture view (never a
  // preview-only option view key) when Architecture has a view to show.
  const architectureCandidates = [
    snapshot.proposal_view_key,
    ...snapshot.services_views.map((view) => view.view_key),
    ...snapshot.system_context_views.map((view) => view.view_key),
    ...snapshot.landscape_views.map((view) => view.view_key),
  ].filter((key): key is string => key !== undefined && key !== "");
  const referencedExisting = Array.from(referenced).filter((key) => topology.existingKeys.has(key));
  const ownerArchitectureView = ownerKey === undefined
    ? undefined
    : architectureCandidates.find((candidate) => topology.systemKeyByView.get(candidate) === ownerKey);
  const architectureViewKey = architectureCandidates.length === 0
    ? undefined
    : referencedExisting.length === 0
      ? ownerArchitectureView ?? architectureCandidates[0]
      : architectureCandidates.find((candidate) => {
          const keys = topology.viewElementKeys.get(candidate);
          return keys !== undefined && referencedExisting.every((item) => keys.has(item));
        }) ?? architectureCandidates.find((candidate) => {
          const keys = topology.viewElementKeys.get(candidate);
          return keys !== undefined && referencedExisting.some((item) => keys.has(item));
        }) ?? ownerArchitectureView ?? architectureCandidates[0];

  if (ownerKey === undefined && needsOwner.length > 0) {
    const names = new Intl.ListFormat("en").format(needsOwner);
    impactLines.push(`This preview can’t show which system ${names} ${needsOwner.length === 1 ? "belongs" : "belong"} to.`);
  }

  // Never omit a proposed call silently when an endpoint is missing from both
  // the preview view and this option's proposed elements.
  const drawnKeys = viewKey === undefined ? undefined : topology.viewElementKeys.get(viewKey);
  const endpointAvailable = (key: string) =>
    addedElements.has(key) || (drawnKeys !== undefined ? drawnKeys.has(key) : topology.existingKeys.has(key));
  for (const rel of relationships) {
    const missingKeys = [rel.sourceKey, rel.destinationKey]
      .filter((key, index, list) => !endpointAvailable(key) && list.indexOf(key) === index);
    if (missingKeys.length === 0) continue;
    const missing = missingKeys.map(boxName);
    const missingText = new Intl.ListFormat("en").format(missing);
    const verb = missing.length === 1 ? "isn’t" : "aren’t";
    const missingInModel = missingKeys.some((key) => !topology.existingKeys.has(key));
    const where = missingInModel ? "in the model yet" : "in this preview";
    impactLines.push(
      `This preview can’t draw the call from ${boxName(rel.sourceKey)} to ${boxName(rel.destinationKey)} because ${missingText} ${verb} ${where}.`,
    );
  }

  const hasStructuralImpact = elements.length > 0 || relationships.length > 0 || Object.keys(diffMarks).length > 0 || impactLines.length > 0;
  return {
    viewKey,
    architectureViewKey,
    proposed: { elements, relationships },
    diffMarks,
    highlightedKeys: highlighted,
    impactLines,
    hasStructuralImpact,
  };
}

// findContainingViewKey returns the first Architecture view containing elementKey,
// keeping currentViewKey when the element is already visible there.
export function findContainingViewKey(
  modelJSON: string,
  currentViewKey: string,
  candidateViewKeys: readonly string[],
  elementKey: string,
): string {
  const topology = parseModelTopology(modelJSON);
  if (topology.viewElementKeys.get(currentViewKey)?.has(elementKey)) {
    return currentViewKey;
  }
  for (const key of candidateViewKeys) {
    if (topology.viewElementKeys.get(key)?.has(elementKey)) {
      return key;
    }
  }
  return currentViewKey;
}

// callArrows returns the arrows that make the call a change names. The evaluator
// checks the same caller, target and operation when the option is applied.
function callArrows(topology: ParsedModelTopology, delta: StudioProposedDelta): readonly ModelArrow[] {
  return topology.relationships.filter((arrow) => arrow.sourceKey === delta.target &&
    arrow.destinationKey === delta.detail && delta.operation !== undefined && arrow.calls.includes(delta.operation));
}

// wholeArrowMark marks an arrow added or removed when the option adds or removes
// everything it stands for. An arrow that keeps another call, event or job only changes.
function wholeArrowMark(
  arrow: ModelArrow, op: "adds_call" | "removes_call", deltas: readonly StudioProposedDelta[],
): "added" | "changed" | "removed" {
  const whole = !arrow.carriesPulse && arrow.calls.every((call) => deltas.some((delta) =>
    delta.op === op && delta.target === arrow.sourceKey && delta.detail === arrow.destinationKey &&
    delta.operation === call && (op === "removes_call" || delta.transport === arrow.transport)));
  if (!whole) return "changed";
  return op === "adds_call" ? "added" : "removed";
}

function applyDelta(
  delta: StudioProposedDelta,
  index: number,
  ctx: {
    topology: ParsedModelTopology;
    ownerKey: string | undefined;
    decisionFlow: StudioSnapshot["flows"][number] | undefined;
    snapshot: Pick<StudioSnapshot, "flows" | "areas">;
    streams: ReadonlyMap<string, OptionStream>;
    inDraft: boolean;
    deltas: readonly StudioProposedDelta[];
    boxName: (key: string) => string;
    freeKey: (base: string) => string;
    elements: DecisionDiagramPreview["proposed"]["elements"];
    relationships: DecisionDiagramPreview["proposed"]["relationships"];
    diffMarks: Record<string, "added" | "changed" | "removed">;
    referenced: Set<string>;
    impactLines: string[];
    addedElements: Set<string>;
    needsOwner: string[];
  },
) {
  const {
    topology, ownerKey, decisionFlow, snapshot, streams, inDraft, deltas, boxName, freeKey, elements, relationships, diffMarks, referenced, impactLines, addedElements, needsOwner,
  } = ctx;
  switch (delta.op) {
    case "adds_container": {
      const name = boxName(delta.target);
      if (!topology.existingKeys.has(delta.target) && !addedElements.has(delta.target)) {
        const internal = delta.container_kind !== "external";
        addedElements.add(delta.target);
        if (internal) needsOwner.push(name);
        elements.push({
          key: delta.target,
          name,
          kind: containerKindLabel(delta.container_kind),
          tags: containerKindTags(delta.container_kind),
          description: delta.summary,
          parentKey: internal ? ownerKey : undefined,
        });
      }
      diffMarks[delta.target] = "added";
      referenced.add(delta.target);
      impactLines.push(delta.summary ?? `Adds ${containerKindNoun(delta.container_kind)} ${name}`);
      break;
    }
    case "changes_container": {
      diffMarks[delta.target] = "changed";
      referenced.add(delta.target);
      impactLines.push(delta.summary ?? `Changes ${boxName(delta.target)}`);
      break;
    }
    case "removes_container": {
      diffMarks[delta.target] = "removed";
      referenced.add(delta.target);
      impactLines.push(delta.summary ?? `Removes ${boxName(delta.target)}`);
      break;
    }
    case "adds_call": {
      const dest = delta.detail ?? "";
      // A draft that already holds this option has the arrow. Mark it, not a copy.
      const existing = callArrows(topology, delta).filter((arrow) => arrow.transport === delta.transport);
      if (existing.length > 0) {
        for (const arrow of existing) {
          diffMarks[arrow.key] = wholeArrowMark(arrow, delta.op, deltas);
          referenced.add(arrow.key);
        }
        referenced.add(delta.target);
        referenced.add(dest);
      } else if (dest !== "") {
        const relKey = freeKey(`proposed-call-${index}-${delta.target}-${dest}`);
        relationships.push({
          key: relKey,
          sourceKey: delta.target,
          destinationKey: dest,
          description: delta.summary ?? delta.operation ?? "Calls",
          technology: delta.transport === undefined ? undefined : TRANSPORT_NAMES[delta.transport],
        });
        diffMarks[relKey] = "added";
        referenced.add(relKey);
        referenced.add(delta.target);
        referenced.add(dest);
      } else {
        referenced.add(delta.target);
      }
      const opLabel = delta.operation === undefined ? "" : ` (${delta.operation})`;
      const destLabel = dest === "" ? "" : ` → ${boxName(dest)}`;
      impactLines.push(delta.summary ?? `Adds call ${boxName(delta.target)}${destLabel}${opLabel}`);
      break;
    }
    case "changes_call": {
      const dest = delta.detail ?? "";
      const arrows = callArrows(topology, delta);
      const named = arrows.filter((arrow) => arrow.transport === delta.transport);
      const transports = [...new Set(arrows.map((arrow) => arrow.transport))];
      // The named transport is the one the call has afterwards. When the design
      // makes the call in several other ways, nothing says which of them changes.
      const changed = named.length > 0 ? named : transports.length === 1 ? arrows : [];
      referenced.add(delta.target);
      referenced.add(dest);
      for (const arrow of changed) {
        diffMarks[arrow.key] = "changed";
        referenced.add(arrow.key);
      }
      const today = transports.map((item) => item === undefined ? "a transport it doesn’t name" : TRANSPORT_NAMES[item] ?? item);
      const call = [delta.operation, delta.transport === undefined ? undefined : TRANSPORT_NAMES[delta.transport]]
        .filter((part) => part !== undefined).join(", ");
      const note = arrows.length === 0 ? ". The design doesn’t list this call."
        : changed.length === 0 ? `. Today the design makes this call over ${new Intl.ListFormat("en").format(today)}.` : "";
      impactLines.push(delta.summary ?? `Changes call ${boxName(delta.target)} → ${boxName(dest)} (${call})${note}`);
      break;
    }
    case "removes_call": {
      const dest = delta.detail ?? "";
      const arrows = callArrows(topology, delta);
      referenced.add(delta.target);
      referenced.add(dest);
      for (const arrow of arrows) {
        diffMarks[arrow.key] = wholeArrowMark(arrow, delta.op, deltas);
        referenced.add(arrow.key);
      }
      const note = arrows.length === 0 ? ". The design doesn’t list this call." : "";
      impactLines.push(delta.summary ?? `Removes call ${boxName(delta.target)} → ${boxName(dest)} (${delta.operation})${note}`);
      break;
    }
    case "adds_stream": {
      const added = streams.get(delta.target);
      if (added?.first !== delta) break;
      const topics = `${added.topics.length === 1 ? "topic" : "topics"} ${new Intl.ListFormat("en").format(added.topics)}`;
      const name = humanizeIdentifier(delta.target);
      impactLines.push(!added.declared ? `Adds event stream ${name} with ${topics}`
        // The draft already holds this option, so it can't tell which came first.
        : inDraft ? `Includes ${topics} on event stream ${name}`
        : `Adds ${topics} to event stream ${name}`);
      break;
    }
    case "adds_confirmation": {
      // Step keys are unique only within a flow; resolve strictly against the
      // decision's owning flow (matching designeval's ConfirmationSnapKey scope).
      const step = decisionFlow?.steps.find((item) => item.key === delta.target);
      if (step !== undefined) {
        const area = step.area_key === undefined ? undefined : snapshot.areas.find((item) => item.key === step.area_key);
        if (area?.container_key !== undefined) {
          diffMarks[area.container_key] = diffMarks[area.container_key] ?? "changed";
          referenced.add(area.container_key);
        }
        impactLines.push(delta.summary ?? `Asks for confirmation before “${step.summary}”`);
        return;
      }
      // An option can confirm a step that it adds, which this flow doesn't hold yet.
      impactLines.push(delta.summary ?? `Asks for confirmation before a new step, “${humanizeIdentifier(delta.target)}”`);
      break;
    }
    case "moves_area": {
      const dest = delta.detail;
      const areaTitle = (snapshot.areas ?? []).find((item) => item.key === delta.target)?.title ?? humanizeIdentifier(delta.target);
      if (dest !== undefined && dest !== "") {
        diffMarks[dest] = diffMarks[dest] ?? "changed";
        referenced.add(dest);
      }
      impactLines.push(delta.summary ?? `Moves ${areaTitle} to ${dest === undefined ? "another service" : boxName(dest)}`);
      break;
    }
  }
}

function parseModelTopology(json: string): ParsedModelTopology {
  const existingKeys = new Set<string>();
  const keyByID = new Map<string, string>();
  const elementNameByKey = new Map<string, string>();
  const relationships: ModelArrow[] = [];
  const viewElementKeys = new Map<string, Set<string>>();
  const systemKeyByView = new Map<string, string>();

  let design: unknown;
  try {
    design = JSON.parse(json);
  } catch {
    return { systemKeyByView, elementNameByKey, existingKeys, keyByID, relationships, viewElementKeys };
  }
  if (!isRecord(design) || !isRecord(design.model)) {
    return { systemKeyByView, elementNameByKey, existingKeys, keyByID, relationships, viewElementKeys };
  }

  const rawRels: (Omit<ModelArrow, "sourceKey" | "destinationKey"> & { sourceId: string; destId: string })[] = [];
  const collect = (item: Record<string, unknown>) => {
    const id = typeof item.id === "string" ? item.id : undefined;
    const key = typeof item.key === "string" && item.key !== "" ? item.key : id;
    const name = typeof item.name === "string" && item.name.trim() !== "" ? item.name.trim() : undefined;
    if (key !== undefined) existingKeys.add(key);
    if (key !== undefined && name !== undefined) elementNameByKey.set(key, name);
    if (id !== undefined && key !== undefined) keyByID.set(id, key);
    if (Array.isArray(item.relationships)) {
      for (const edge of item.relationships) {
        if (!isRecord(edge)) continue;
        const edgeID = typeof edge.id === "string" ? edge.id : undefined;
        const edgeKey = typeof edge.key === "string" && edge.key !== "" ? edge.key : edgeID;
        const sourceId = typeof edge.sourceId === "string" ? edge.sourceId : id;
        const destId = typeof edge.destinationId === "string" ? edge.destinationId : undefined;
        if (edgeKey !== undefined) existingKeys.add(edgeKey);
        if (edgeID !== undefined && edgeKey !== undefined) keyByID.set(edgeID, edgeKey);
        if (edgeKey !== undefined && sourceId !== undefined && destId !== undefined) {
          rawRels.push({
            key: edgeKey,
            sourceId,
            destId,
            transport: typeof edge.transport === "string" && edge.transport !== "" ? edge.transport : undefined,
            calls: Array.isArray(edge.calls) ? edge.calls.filter((call) => typeof call === "string") : [],
            carriesPulse: [edge.publishes, edge.subscribes, edge.dispatches, edge.processes]
              .some((uses) => Array.isArray(uses) && uses.length > 0),
          });
        }
      }
    }
  };

  if (Array.isArray(design.model.people)) {
    for (const person of design.model.people) if (isRecord(person)) collect(person);
  }
  if (Array.isArray(design.model.softwareSystems)) {
    for (const system of design.model.softwareSystems) {
      if (!isRecord(system)) continue;
      collect(system);
      if (Array.isArray(system.containers)) {
        for (const container of system.containers) {
          if (!isRecord(container)) continue;
          collect(container);
          if (Array.isArray(container.components)) {
            for (const component of container.components) if (isRecord(component)) collect(component);
          }
        }
      }
    }
  }

  for (const { sourceId, destId, ...rel } of rawRels) {
    relationships.push({
      ...rel,
      sourceKey: keyByID.get(sourceId) ?? sourceId,
      destinationKey: keyByID.get(destId) ?? destId,
    });
  }

  if (isRecord(design.views)) {
    for (const list of Object.values(design.views)) {
      if (!Array.isArray(list)) continue;
      for (const view of list) {
        if (!isRecord(view) || typeof view.key !== "string") continue;
        const keys = new Set<string>();
        if (Array.isArray(view.elements)) {
          for (const ref of view.elements) {
            if (isRecord(ref) && typeof ref.id === "string") {
              keys.add(keyByID.get(ref.id) ?? ref.id);
            }
          }
        }
        viewElementKeys.set(view.key, keys);
        if (typeof view.softwareSystemId === "string" && view.softwareSystemId !== "") {
          systemKeyByView.set(view.key, keyByID.get(view.softwareSystemId) ?? view.softwareSystemId);
        }
      }
    }
  }

  return { systemKeyByView, elementNameByKey, existingKeys, keyByID, relationships, viewElementKeys };
}

function containerKindLabel(kind: StudioProposedDelta["container_kind"]): string {
  switch (kind) {
    case "store": return "State store";
    case "external": return "Outside system";
    case "agent": return "Agent";
    case "mcp": return "MCP server";
    default: return "Container";
  }
}

function containerKindTags(kind: StudioProposedDelta["container_kind"]): readonly string[] {
  switch (kind) {
    case "store": return ["State store"];
    case "external": return ["External"];
    default: return ["Container"];
  }
}

function containerKindNoun(kind: StudioProposedDelta["container_kind"]): string {
  switch (kind) {
    case "store": return "state store";
    case "external": return "external system";
    case "agent": return "agent";
    case "mcp": return "MCP server";
    default: return "service";
  }
}

function humanizeIdentifier(key: string): string {
  const trimmed = key.replace(/^(?:svc|service|stream|store|ext|pool|agent)[-_]+/i, "");
  return (trimmed !== "" ? trimmed : key)
    .replace(/[-_]+/g, " ")
    .replace(/\b\w/g, (ch) => ch.toUpperCase());
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}
