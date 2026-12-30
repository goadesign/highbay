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

interface ParsedModelTopology {
  // systemKeyByView names the system each Services view describes. The server
  // leaves it out of the proposal view when no single system owns the services.
  readonly systemKeyByView: ReadonlyMap<string, string>;
  readonly elementNameByKey: ReadonlyMap<string, string>;
  readonly existingKeys: ReadonlySet<string>;
  readonly relationships: readonly {
    key: string;
    sourceKey: string;
    destinationKey: string;
    description?: string;
  }[];
  readonly viewElementKeys: ReadonlyMap<string, ReadonlySet<string>>;
}

// buildDecisionDiagramPreview translates one decision option's declared deltas
// into ModelViewer overlays and plain-English impact summaries anchored to the
// same evaluated snapshot.
export function buildDecisionDiagramPreview(
  snapshot: Pick<StudioSnapshot, "model_json" | "proposal_view_key" | "services_views" | "system_context_views" | "landscape_views" | "flows" | "areas" | "service_contracts">,
  decision: RevisionDecision,
  option: RevisionOption | undefined,
): DecisionDiagramPreview {
  const topology = parseModelTopology(snapshot.model_json);
  const elements: DecisionDiagramPreview["proposed"]["elements"] = [];
  const relationships: DecisionDiagramPreview["proposed"]["relationships"] = [];
  const diffMarks: Record<string, "added" | "changed" | "removed"> = {};
  const highlighted = new Set<string>();
  const impactLines: string[] = [];
  const addedElements = new Set<string>();
  // Names of the added boxes that belong inside one of the design's systems.
  const needsOwner: string[] = [];
  const viewKey = option?.diagram_view_key;
  const ownerKey = viewKey === undefined ? undefined : topology.systemKeyByView.get(viewKey);

  const titleFor = (key: string): string => {
    const contract = (snapshot.service_contracts ?? []).find((item) => item.container_key === key || item.service_key === key);
    if (contract !== undefined) return contract.title;
    const modelName = topology.elementNameByKey.get(key);
    if (modelName !== undefined) return modelName;
    const area = (snapshot.areas ?? []).find((item) => item.key === key);
    if (area !== undefined) return area.title;
    return humanizeIdentifier(key);
  };

  const decisionFlow = (snapshot.flows ?? []).find((item) => item.key === decision.flow_key);

  if (option !== undefined) {
    (option.deltas ?? []).forEach((delta, index) => {
      applyDelta(delta, index, {
        topology,
        ownerKey,
        decisionFlow,
        snapshot,
        titleFor,
        elements,
        relationships,
        diffMarks,
        highlighted,
        impactLines,
        addedElements,
        needsOwner,
      });
    });
  }

  // Anchor highlight to the decision's owning flow/step when no structural delta targets a specific element.
  if (highlighted.size === 0) {
    const flow = (snapshot.flows ?? []).find((item) => item.key === decision.flow_key);
    const step = decision.step_key === undefined ? undefined : flow?.steps.find((item) => item.key === decision.step_key);
    const area = step?.area_key === undefined ? undefined : (snapshot.areas ?? []).find((item) => item.key === step.area_key);
    if (area?.container_key !== undefined) highlighted.add(area.container_key);
  }

  // Keep Open full Architecture anchored to a real Architecture view (never a
  // preview-only option view key) when Architecture has a view to show.
  const architectureCandidates = [
    snapshot.proposal_view_key,
    ...snapshot.services_views.map((view) => view.view_key),
    ...snapshot.system_context_views.map((view) => view.view_key),
    ...snapshot.landscape_views.map((view) => view.view_key),
  ].filter((key): key is string => key !== undefined && key !== "");
  const referencedExisting = Array.from(highlighted).filter((key) => topology.existingKeys.has(key));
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
    const missing = missingKeys.map(titleFor);
    const missingText = new Intl.ListFormat("en").format(missing);
    const verb = missing.length === 1 ? "isn’t" : "aren’t";
    const missingInModel = missingKeys.some((key) => !topology.existingKeys.has(key));
    const where = missingInModel ? "in the model yet" : "in this preview";
    impactLines.push(
      `This preview can’t draw the call from ${titleFor(rel.sourceKey)} to ${titleFor(rel.destinationKey)} because ${missingText} ${verb} ${where}.`,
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

function applyDelta(
  delta: StudioProposedDelta,
  index: number,
  ctx: {
    topology: ParsedModelTopology;
    ownerKey: string | undefined;
    decisionFlow: StudioSnapshot["flows"][number] | undefined;
    snapshot: Pick<StudioSnapshot, "flows" | "areas" | "service_contracts">;
    titleFor: (key: string) => string;
    elements: DecisionDiagramPreview["proposed"]["elements"];
    relationships: DecisionDiagramPreview["proposed"]["relationships"];
    diffMarks: Record<string, "added" | "changed" | "removed">;
    highlighted: Set<string>;
    impactLines: string[];
    addedElements: Set<string>;
    needsOwner: string[];
  },
) {
  const {
    topology, ownerKey, decisionFlow, snapshot, titleFor, elements, relationships, diffMarks, highlighted, impactLines, addedElements, needsOwner,
  } = ctx;
  switch (delta.op) {
    case "adds_container": {
      const name = titleFor(delta.target);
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
      highlighted.add(delta.target);
      impactLines.push(delta.summary ?? `Adds ${containerKindNoun(delta.container_kind)} ${name}`);
      break;
    }
    case "changes_container": {
      diffMarks[delta.target] = "changed";
      highlighted.add(delta.target);
      impactLines.push(delta.summary ?? `Changes ${titleFor(delta.target)}`);
      break;
    }
    case "removes_container": {
      diffMarks[delta.target] = "removed";
      highlighted.add(delta.target);
      impactLines.push(delta.summary ?? `Removes ${titleFor(delta.target)}`);
      break;
    }
    case "adds_call": {
      const dest = delta.detail ?? "";
      if (dest !== "") {
        const relKey = `proposed-call-${index}-${delta.target}-${dest}`;
        relationships.push({
          key: relKey,
          sourceKey: delta.target,
          destinationKey: dest,
          description: delta.summary ?? delta.operation ?? "Calls",
          technology: delta.transport?.toUpperCase(),
        });
        diffMarks[relKey] = "added";
        highlighted.add(relKey);
        highlighted.add(delta.target);
        highlighted.add(dest);
      } else {
        highlighted.add(delta.target);
      }
      const opLabel = delta.operation === undefined ? "" : ` (${delta.operation})`;
      const destLabel = dest === "" ? "" : ` → ${titleFor(dest)}`;
      impactLines.push(delta.summary ?? `Adds call ${titleFor(delta.target)}${destLabel}${opLabel}`);
      break;
    }
    case "changes_call":
    case "removes_call": {
      const mark = delta.op === "removes_call" ? "removed" : "changed";
      const dest = delta.detail ?? "";
      highlighted.add(delta.target);
      if (dest !== "") highlighted.add(dest);
      for (const rel of topology.relationships) {
        if (rel.sourceKey === delta.target && (dest === "" || rel.destinationKey === dest)) {
          diffMarks[rel.key] = mark;
          highlighted.add(rel.key);
        }
      }
      const verb = mark === "removed" ? "Removes call" : "Changes call";
      const destLabel = dest === "" ? "" : ` → ${titleFor(dest)}`;
      impactLines.push(delta.summary ?? `${verb} ${titleFor(delta.target)}${destLabel}`);
      break;
    }
    case "adds_stream": {
      const name = titleFor(delta.target);
      if (!topology.existingKeys.has(delta.target) && !addedElements.has(delta.target)) {
        addedElements.add(delta.target);
        needsOwner.push(name);
        elements.push({
          key: delta.target,
          name,
          kind: "Event stream",
          tags: ["Event stream"],
          description: delta.summary ?? (delta.detail === undefined ? undefined : `Topic ${delta.detail}`),
          parentKey: ownerKey,
        });
      }
      diffMarks[delta.target] = "added";
      highlighted.add(delta.target);
      const topic = delta.detail === undefined ? "" : ` (${delta.detail})`;
      impactLines.push(delta.summary ?? `Adds event stream ${name}${topic}`);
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
          highlighted.add(area.container_key);
        }
        impactLines.push(delta.summary ?? `Adds explicit confirmation before “${step.summary}”`);
        return;
      }
      impactLines.push(delta.summary ?? `Adds explicit confirmation gate on ${humanizeIdentifier(delta.target)}`);
      break;
    }
    case "moves_area": {
      const dest = delta.detail;
      if (dest !== undefined && dest !== "") {
        diffMarks[dest] = diffMarks[dest] ?? "changed";
        highlighted.add(dest);
      }
      impactLines.push(delta.summary ?? `Moves ${titleFor(delta.target)} to ${dest === undefined ? "another service" : titleFor(dest)}`);
      break;
    }
  }
}

function parseModelTopology(json: string): ParsedModelTopology {
  const existingKeys = new Set<string>();
  const idToKey = new Map<string, string>();
  const elementNameByKey = new Map<string, string>();
  const relationships: { key: string; sourceKey: string; destinationKey: string; description?: string }[] = [];
  const viewElementKeys = new Map<string, Set<string>>();
  const systemKeyByView = new Map<string, string>();

  let design: unknown;
  try {
    design = JSON.parse(json);
  } catch {
    return { systemKeyByView, elementNameByKey, existingKeys, relationships, viewElementKeys };
  }
  if (!isRecord(design) || !isRecord(design.model)) {
    return { systemKeyByView, elementNameByKey, existingKeys, relationships, viewElementKeys };
  }

  const rawRels: { key: string; sourceId: string; destId: string; description?: string }[] = [];
  const collect = (item: Record<string, unknown>) => {
    const id = typeof item.id === "string" ? item.id : undefined;
    const key = typeof item.key === "string" && item.key !== "" ? item.key : id;
    const name = typeof item.name === "string" && item.name.trim() !== "" ? item.name.trim() : undefined;
    if (key !== undefined) existingKeys.add(key);
    if (key !== undefined && name !== undefined) elementNameByKey.set(key, name);
    if (id !== undefined && key !== undefined) idToKey.set(id, key);
    if (Array.isArray(item.relationships)) {
      for (const edge of item.relationships) {
        if (!isRecord(edge)) continue;
        const edgeID = typeof edge.id === "string" ? edge.id : undefined;
        const edgeKey = typeof edge.key === "string" && edge.key !== "" ? edge.key : edgeID;
        const sourceId = typeof edge.sourceId === "string" ? edge.sourceId : id;
        const destId = typeof edge.destinationId === "string" ? edge.destinationId : undefined;
        if (edgeKey !== undefined) existingKeys.add(edgeKey);
        if (edgeID !== undefined && edgeKey !== undefined) idToKey.set(edgeID, edgeKey);
        if (edgeKey !== undefined && sourceId !== undefined && destId !== undefined) {
          rawRels.push({
            key: edgeKey,
            sourceId,
            destId,
            description: typeof edge.description === "string" ? edge.description : undefined,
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

  for (const rel of rawRels) {
    relationships.push({
      key: rel.key,
      sourceKey: idToKey.get(rel.sourceId) ?? rel.sourceId,
      destinationKey: idToKey.get(rel.destId) ?? rel.destId,
      description: rel.description,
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
              keys.add(idToKey.get(ref.id) ?? ref.id);
            }
          }
        }
        viewElementKeys.set(view.key, keys);
        if (typeof view.softwareSystemId === "string" && view.softwareSystemId !== "") {
          systemKeyByView.set(view.key, idToKey.get(view.softwareSystemId) ?? view.softwareSystemId);
        }
      }
    }
  }

  return { systemKeyByView, elementNameByKey, existingKeys, relationships, viewElementKeys };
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
