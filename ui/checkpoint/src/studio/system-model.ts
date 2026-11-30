// system-model.ts reads what the System (C4) view needs from the model the
// server generated: the views the design declares, so that the user can pick
// one. The model is JSON text produced by goa.design/model; the diagram
// itself is drawn from that text by the model viewer. Nothing here draws.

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
