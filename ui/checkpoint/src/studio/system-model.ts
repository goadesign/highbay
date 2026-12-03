// system-model.ts reads what the System (C4) view needs from the model the
// server generated: the views the design declares, so that the user can pick
// one, and the element or relationship a key names, so that the view can
// say what the user selected. The model is JSON text produced by
// goa.design/model; the diagram itself is drawn from that text by the model
// viewer. Nothing here draws.

import { type StudioClientPackageItem, isPlainObject } from "../types";

// ModelViewKind names the kind of a C4 view.
export type ModelViewKind = "landscape" | "context" | "containers" | "components" | "dynamic" | "deployment";

// ModelView is one view the design declares: its key, its title, and what
// kind of view it is.
export interface ModelView {
  readonly key: string;
  readonly title: string;
  readonly kind: ModelViewKind;
}

// VIEW_LISTS names, for each kind of view, the list that holds its views in
// the model and the word that names the kind.
const VIEW_LISTS: ReadonlyArray<readonly [string, ModelViewKind, string]> = [
  ["systemLandscapeViews", "landscape", "Landscape"],
  ["systemContextViews", "context", "Context"],
  ["containerViews", "containers", "Containers"],
  ["componentViews", "components", "Components"],
  ["dynamicViews", "dynamic", "Dynamic"],
  ["deploymentViews", "deployment", "Deployment"],
];

// modelViews returns the views the model declares, from the widest (the
// landscape) to the most detailed, in the order the design declares each
// kind. A view without a title is titled by its kind. Text that is not a
// model has no view.
export function modelViews(modelJson: string): ModelView[] {
  if (modelJson === "") {
    return [];
  }
  let model: unknown;
  try {
    model = JSON.parse(modelJson);
  } catch {
    return [];
  }
  if (!isPlainObject(model) || !isPlainObject(model.views)) {
    return [];
  }
  const views: ModelView[] = [];
  for (const [list, kind, word] of VIEW_LISTS) {
    const declared: unknown = model.views[list];
    if (!Array.isArray(declared)) {
      continue;
    }
    for (const view of declared) {
      if (isPlainObject(view) && typeof view.key === "string" && view.key !== "") {
        const title = typeof view.title === "string" && view.title !== "" ? view.title : word;
        views.push({ key: view.key, title, kind });
      }
    }
  }
  return views;
}

// viewsDrawing returns, in the order modelViews lists them, the keys of
// the views that draw the element or relationship key names: those whose
// elements or relationships list it. The system a container or component
// view is about is drawn as that view's boundary, not as an element, so
// those views do not draw it.
export function viewsDrawing(modelJson: string, key: string): string[] {
  let model: unknown;
  try {
    model = modelJson === "" ? undefined : JSON.parse(modelJson);
  } catch {
    model = undefined;
  }
  if (!isPlainObject(model) || !isPlainObject(model.views)) {
    return [];
  }
  const index = indexModel(modelJson);
  const drawn: string[] = [];
  for (const [list] of VIEW_LISTS) {
    const declared: unknown = model.views[list];
    if (!Array.isArray(declared)) {
      continue;
    }
    for (const view of declared) {
      if (!isPlainObject(view) || typeof view.key !== "string" || view.key === "") {
        continue;
      }
      // A container view is about a software system and a component view
      // about a container, drawn as the view's boundary. A system context
      // view draws the system it is about as its central element.
      const boundary =
        list === "containerViews" ? view.softwareSystemId : list === "componentViews" ? view.containerId : undefined;
      const ids = [...(Array.isArray(view.elements) ? view.elements : []), ...(Array.isArray(view.relationships) ? view.relationships : [])];
      const draws = (item: unknown) =>
        isPlainObject(item) && typeof item.id === "string" && item.id !== boundary && index.keyOf(item.id) === key;
      if (ids.some(draws)) {
        drawn.push(view.key);
      }
    }
  }
  return drawn;
}

// defaultView returns the key of the view to show first: the services of the
// system (the first container view) when the design has one, otherwise its
// first view.
export function defaultView(views: readonly ModelView[]): string | undefined {
  return (views.find((view) => view.kind === "containers") ?? views[0])?.key;
}

// ModelElement is what the model says of one element: a person, a software
// system, a container (a service or a store) or a component; or, in a
// deployment, a deployment node, an infrastructure node, or an instance of a
// container.
export interface ModelElement {
  readonly key: string;
  readonly name: string;
  readonly kind: "person" | "system" | "container" | "component" | "deployment" | "infrastructure" | "instance";
  readonly description?: string;
  readonly technology?: string;
  // parent is the key of the element that holds this one: the system of a
  // container, the container of a component, the deployment node of what is
  // deployed on it. People, systems and top deployment nodes have none.
  readonly parent?: string;
  // external is true for a software system outside the one being designed.
  readonly external: boolean;
  // instanceOf is the key of the container an instance runs.
  readonly instanceOf?: string;
}

// ModelRelationship is what the model says of one relationship: what it is
// for, how it is carried, and the two elements it joins. transport and
// calls are the protocol and operations of a call; streams and pools are the
// keys of the event streams and worker pools it publishes to, subscribes
// to, hands jobs to or runs jobs from. A relationship between two container
// instances is the model's copy of the relationship between their
// containers, which it names (linkedRelationshipId); it is carried the way
// that relationship is.
export interface ModelRelationship {
  readonly key: string;
  readonly description: string;
  readonly technology?: string;
  readonly source: ModelElement;
  readonly destination: ModelElement;
  readonly transport?: string;
  readonly calls: readonly string[];
  readonly streams: readonly string[];
  readonly pools: readonly string[];
}

// ModelIndex finds the elements and relationships of a model by the name
// the viewer uses for them: their key, or their ID when they have no key.
export interface ModelIndex {
  element(key: string): ModelElement | undefined;
  // keyOf returns the key of the element or relationship the model names
  // by id (views name what they draw by id).
  keyOf(id: string): string | undefined;
  relationship(key: string): ModelRelationship | undefined;
  // between lists the relationships from one element to another, by the
  // keys of both, in the order the model declares them.
  between(sourceKey: string, destinationKey: string): ModelRelationship[];
  // elements lists every element, in the order the model declares them.
  elements(): ModelElement[];
}

// Children names, for one kind of element, the fields that list the
// elements it holds and their kind.
type Children = ReadonlyArray<readonly [string, ModelElement["kind"]]>;

// CHILDREN gives the elements each kind holds.
const CHILDREN: Readonly<Record<ModelElement["kind"], Children>> = {
  person: [],
  system: [["containers", "container"]],
  container: [["components", "component"]],
  component: [],
  deployment: [
    ["children", "deployment"],
    ["infrastructureNodes", "infrastructure"],
    ["containerInstances", "instance"],
  ],
  infrastructure: [],
  instance: [],
};

// indexModel reads the elements and relationships of the model. Text that is
// not a model gives an index that finds nothing.
export function indexModel(modelJson: string): ModelIndex {
  const elements = new Map<string, ModelElement>();
  const byID = new Map<string, ModelElement>();
  // keys holds the key of each element and relationship by its id.
  const keys = new Map<string, string>();
  const pending: Array<{ raw: Record<string, unknown>; source: ModelElement }> = [];
  // add records one element with its relationships, then its children. An
  // instance takes the name of the container it runs, which is recorded
  // before any deployment.
  const add = (raw: unknown, kind: ModelElement["kind"], parent?: string) => {
    if (!isPlainObject(raw) || typeof raw.id !== "string") {
      return;
    }
    const container = kind === "instance" && typeof raw.containerId === "string" ? byID.get(raw.containerId) : undefined;
    const element: ModelElement = {
      key: text(raw.key) ?? raw.id,
      name: text(raw.name) ?? container?.name ?? raw.id,
      kind,
      description: text(raw.description) ?? container?.description,
      technology: text(raw.technology) ?? container?.technology,
      parent,
      external: kind === "system" && raw.location === "External",
      instanceOf: container?.key,
    };
    elements.set(element.key, element);
    byID.set(raw.id, element);
    keys.set(raw.id, element.key);
    for (const relationship of list(raw.relationships)) {
      if (isPlainObject(relationship)) {
        pending.push({ raw: relationship, source: element });
      }
    }
    for (const [field, childKind] of CHILDREN[kind]) {
      for (const child of list(raw[field])) {
        add(child, childKind, element.key);
      }
    }
  };
  let model: unknown;
  try {
    model = modelJson === "" ? undefined : JSON.parse(modelJson);
  } catch {
    model = undefined;
  }
  if (isPlainObject(model) && isPlainObject(model.model)) {
    for (const person of list(model.model.people)) {
      add(person, "person");
    }
    for (const system of list(model.model.softwareSystems)) {
      add(system, "system");
    }
    for (const node of list(model.model.deploymentNodes)) {
      add(node, "deployment");
    }
  }
  // The relationships by ID, for the copies that name the one they copy.
  const rawByID = new Map<string, Record<string, unknown>>();
  for (const { raw } of pending) {
    if (typeof raw.id === "string") {
      rawByID.set(raw.id, raw);
    }
  }
  const relationships = new Map<string, ModelRelationship>();
  for (const { raw, source } of pending) {
    const destination = typeof raw.destinationId === "string" ? byID.get(raw.destinationId) : undefined;
    const key = text(raw.key) ?? text(raw.id);
    const carried = (typeof raw.linkedRelationshipId === "string" ? rawByID.get(raw.linkedRelationshipId) : undefined) ?? raw;
    if (destination !== undefined && key !== undefined) {
      if (typeof raw.id === "string") {
        keys.set(raw.id, key);
      }
      relationships.set(key, {
        key,
        description: text(raw.description) ?? "",
        technology: text(raw.technology),
        source,
        destination,
        transport: text(carried.transport),
        calls: list(carried.calls).filter((call): call is string => typeof call === "string"),
        streams: resources(carried, ["publishes", "subscribes"], "stream"),
        pools: resources(carried, ["dispatches", "processes"], "pool"),
      });
    }
  }
  return {
    element: (key) => elements.get(key),
    keyOf: (id) => keys.get(id),
    relationship: (key) => relationships.get(key),
    between: (sourceKey, destinationKey) =>
      [...relationships.values()].filter(
        (relationship) => relationship.source.key === sourceKey && relationship.destination.key === destinationKey
      ),
    elements: () => [...elements.values()],
  };
}

// containerOf returns the key of the container an element stands for: the
// container an instance runs, or the element itself. Generated clients and
// service contracts name containers, never their instances.
export function containerOf(element: ModelElement): string {
  return element.instanceOf ?? element.key;
}

// carries reports whether a generated client is the one a relationship uses:
// a stream or pool client for an event stream or worker pool the
// relationship names; a call client of the relationship's protocol to its
// destination that wraps one of its operations; or the client of the
// outside system the relationship reaches.
export function carries(relationship: ModelRelationship, client: StudioClientPackageItem): boolean {
  switch (client.kind) {
    case "pulse_stream":
      return relationship.streams.includes(client.target_key);
    case "pulse_pool":
      return relationship.pools.includes(client.target_key);
    case "external":
      return relationship.destination.external && client.target_key === relationship.destination.key;
    case "grpc":
    case "http":
    case "mcp":
      return (
        client.kind === relationship.transport &&
        client.target_key === containerOf(relationship.destination) &&
        client.operations.some((operation) => relationship.calls.includes(operation))
      );
  }
}

// resources returns the keys a relationship names in the given fields, each
// a list of objects that name a resource in the field resource: the streams
// of "publishes" and "subscribes", the pools of "dispatches" and
// "processes".
function resources(raw: Record<string, unknown>, fields: readonly string[], resource: string): string[] {
  const keys: string[] = [];
  for (const field of fields) {
    for (const use of list(raw[field])) {
      const key = isPlainObject(use) ? text(use[resource]) : undefined;
      if (key !== undefined && !keys.includes(key)) {
        keys.push(key);
      }
    }
  }
  return keys;
}

// text returns value when it is a non-empty string.
function text(value: unknown): string | undefined {
  return typeof value === "string" && value !== "" ? value : undefined;
}

// list returns value when it is an array, and an empty one otherwise.
function list(value: unknown): readonly unknown[] {
  return Array.isArray(value) ? value : [];
}
