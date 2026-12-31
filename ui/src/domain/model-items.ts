// Read the Model items behind Architecture and Contracts labels.

// Collection names identify the kind Model assigned to each item.
const MODEL_ITEM_KINDS = {
  people: "Person",
  softwareSystems: "System",
  containers: "Container",
  components: "Component",
  relationships: "Relationship",
};

// ModelItem is one item of the Model document. system is the software system it
// sits in: a system is its own, and a person has none.
export interface ModelItem {
  readonly item: Record<string, unknown>;
  readonly baseKind: string;
  readonly system?: Record<string, unknown>;
}

// modelItems walks the items in the same Model document the diagram viewer reads.
export function modelItems(json: string): ModelItem[] {
  let design: unknown;
  try {
    design = JSON.parse(json);
  } catch {
    return [];
  }
  if (!isRecord(design) || !isRecord(design.model)) return [];
  const pending: ModelItem[] = [{ item: design.model, baseKind: "Item" }];
  const all: ModelItem[] = [];
  while (pending.length > 0) {
    const entry = pending.pop();
    if (entry === undefined) break;
    const { item } = entry;
    all.push(entry);
    for (const [collection, kind] of Object.entries(MODEL_ITEM_KINDS)) {
      const records = item[collection];
      if (Array.isArray(records)) {
        for (const record of records) {
          if (isRecord(record)) {
            pending.push({ item: record, baseKind: kind, system: kind === "System" ? record : entry.system });
          }
        }
      }
    }
  }
  return all;
}

// modelItemLabels gives Contracts the authored element names and arrow descriptions.
export function modelItemLabels(json: string): Map<string, string> {
  const labels = new Map<string, string>();
  for (const { item, baseKind } of modelItems(json)) {
    const key = typeof item.key === "string" && item.key !== "" ? item.key : item.id;
    const label = baseKind === "Relationship" ? item.description : item.name;
    if (typeof key === "string" && typeof label === "string" && label !== "") labels.set(key, label);
  }
  return labels;
}

// isRecord narrows a decoded Model object before callers read its fields.
export function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}
