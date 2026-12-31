// Read the Model items behind Architecture and Contracts labels.

// Collection names identify the kind Model assigned to each item.
const MODEL_ITEM_KINDS = {
  people: "Person",
  softwareSystems: "System",
  containers: "Container",
  components: "Component",
  relationships: "Relationship",
};

// modelItems walks the items in the same Model document the diagram viewer reads.
export function modelItems(json: string): { item: Record<string, unknown>; baseKind: string }[] {
  let design: unknown;
  try {
    design = JSON.parse(json);
  } catch {
    return [];
  }
  if (!isRecord(design) || !isRecord(design.model)) return [];
  const pending: { item: Record<string, unknown>; baseKind: string }[] = [{ item: design.model, baseKind: "Item" }];
  const all: typeof pending = [];
  while (pending.length > 0) {
    const entry = pending.pop();
    if (entry === undefined) break;
    const { item, baseKind } = entry;
    all.push(entry);
    for (const [collection, kind] of Object.entries(MODEL_ITEM_KINDS)) {
      const records = item[collection];
      if (Array.isArray(records)) {
        for (const record of records) {
          if (isRecord(record)) pending.push({ item: record, baseKind: kind });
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
