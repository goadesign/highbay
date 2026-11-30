// system-model.ts reads what the System (C4) view needs from the model the
// server generated: the views the design declares, so that the user can pick
// one, and the element or relationship a key names, so that the view can
// say what the user selected. The model is JSON text produced by
// goa.design/model; the diagram itself is drawn from that text by the model
// viewer. Nothing here draws.

import { isPlainObject } from "../types";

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

// defaultView returns the key of the view to show first: the services of the
// system (the first container view) when the design has one, otherwise its
// first view.
export function defaultView(views: readonly ModelView[]): string | undefined {
  return (views.find((view) => view.kind === "containers") ?? views[0])?.key;
}

// ModelElement is what the model says of one element: a person, a software
// system, a container (a service or a store) or a component.
export interface ModelElement {
  readonly key: string;
  readonly name: string;
  readonly kind: "person" | "system" | "container" | "component";
  readonly description?: string;
  readonly technology?: string;
  // parent is the key of the element that holds this one: the system of a
  // container, the container of a component. People and systems have none.
  readonly parent?: string;
}

// ModelRelationship is what the model says of one relationship: what it is
// for, how it is carried, and the two elements it joins.
export interface ModelRelationship {
  readonly key: string;
  readonly description: string;
  readonly technology?: string;
  readonly source: ModelElement;
  readonly destination: ModelElement;
}

// ModelIndex finds the elements and relationships of a model by the name
// the viewer uses for them: their key, or their ID when they have no key.
export interface ModelIndex {
  element(key: string): ModelElement | undefined;
  relationship(key: string): ModelRelationship | undefined;
  // between lists the relationships from one element to another, by the
  // keys of both, in the order the model declares them.
  between(sourceKey: string, destinationKey: string): ModelRelationship[];
}

// indexModel reads the elements and relationships of the model. Text that is
// not a model gives an index that finds nothing.
export function indexModel(modelJson: string): ModelIndex {
  const elements = new Map<string, ModelElement>();
  const byID = new Map<string, ModelElement>();
  const pending: Array<{ raw: Record<string, unknown>; source: ModelElement }> = [];
  // add records one element with its relationships, then its children.
  const add = (
    raw: unknown,
    kind: ModelElement["kind"],
    children: ReadonlyArray<readonly [string, ModelElement["kind"]]>,
    parent?: string
  ) => {
    if (!isPlainObject(raw) || typeof raw.id !== "string") {
      return;
    }
    const element: ModelElement = {
      key: text(raw.key) ?? raw.id,
      name: text(raw.name) ?? raw.id,
      kind,
      description: text(raw.description),
      technology: text(raw.technology),
      parent,
    };
    elements.set(element.key, element);
    byID.set(raw.id, element);
    for (const relationship of list(raw.relationships)) {
      if (isPlainObject(relationship)) {
        pending.push({ raw: relationship, source: element });
      }
    }
    for (const [field, childKind] of children) {
      for (const child of list(raw[field])) {
        add(child, childKind, childKind === "container" ? [["components", "component"]] : [], element.key);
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
      add(person, "person", []);
    }
    for (const system of list(model.model.softwareSystems)) {
      add(system, "system", [["containers", "container"]]);
    }
  }
  const relationships = new Map<string, ModelRelationship>();
  for (const { raw, source } of pending) {
    const destination = typeof raw.destinationId === "string" ? byID.get(raw.destinationId) : undefined;
    const key = text(raw.key) ?? text(raw.id);
    if (destination !== undefined && key !== undefined) {
      relationships.set(key, {
        key,
        description: text(raw.description) ?? "",
        technology: text(raw.technology),
        source,
        destination,
      });
    }
  }
  return {
    element: (key) => elements.get(key),
    relationship: (key) => relationships.get(key),
    between: (sourceKey, destinationKey) =>
      [...relationships.values()].filter(
        (relationship) => relationship.source.key === sourceKey && relationship.destination.key === destinationKey
      ),
  };
}

// text returns value when it is a non-empty string.
function text(value: unknown): string | undefined {
  return typeof value === "string" && value !== "" ? value : undefined;
}

// list returns value when it is an array, and an empty one otherwise.
function list(value: unknown): readonly unknown[] {
  return Array.isArray(value) ? value : [];
}
