// Commit- and view-bound diagram layout drafts for repository HEAD.
// Drafts use a dedicated storage prefix ("diagram-layout-v2:") so any draft
// saved by an earlier build under "diagram-layout:" is neither read nor
// overwritten, and store only the server's per-view base digest rather than
// a second copy of the saved arrangement.
import { draftKey } from "../browser-storage";

// DiagramLayoutDraft pairs one diagram's unsaved ViewLayout JSON with the
// server-supplied digest of that view's saved arrangement when editing started.
export interface DiagramLayoutDraft {
  readonly baseDigest: string;
  readonly layout: string;
}

// DiagramLayoutSave names the diagram whose arrangement is being saved.
export interface DiagramLayoutSave {
  readonly commit: string;
  readonly viewKey: string;
}

// DiagramLayoutEditor binds InspectView's Current design diagram toolbar to
// commit- and view-scoped draft persistence, saving, and conflict recovery.
// One save runs at a time: saving returns it, also while another diagram is
// open. error takes the digest of the layout file on screen, so that a refused
// save is explained only while the file differs from the one it was sent for.
// notice says where an unsaved arrangement of the diagram is when the project
// has moved away from its commit.
export interface DiagramLayoutEditor {
  draft: (commit: string, viewKey: string) => DiagramLayoutDraft | null;
  tabOnly: (commit: string, viewKey: string) => boolean;
  onChange: (commit: string, baseDigest: string, viewKey: string, value: string) => void;
  onSave: (commit: string, layoutDigest: string, viewKey: string) => void;
  onDiscard: (commit: string, viewKey: string, statusMessage?: string) => void;
  saving: () => DiagramLayoutSave | null;
  error: (commit: string, layoutDigest: string, viewKey: string, inConflict?: boolean) => string | null;
  notice: (commit: string, viewKey: string) => string | null;
}

// DiagramLayoutDraftState classifies a stored draft against the latest
// evaluated snapshot for the same commit and view.
export type DiagramLayoutDraftState =
  | { readonly kind: "none" }
  | { readonly kind: "matched" }
  | { readonly kind: "current"; readonly draft: DiagramLayoutDraft }
  | { readonly kind: "conflict"; readonly draft: DiagramLayoutDraft };

const DRAFT_STORAGE_NAME = "diagram-layout-v2:";

function isRecord(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

// diagramLayoutStoragePrefix returns the authenticated storage prefix for all
// versioned repository-HEAD diagram drafts in this project scope.
export function diagramLayoutStoragePrefix(scope: string): string {
  return draftKey(scope, DRAFT_STORAGE_NAME);
}

// diagramLayoutStorageKey scopes one diagram draft strictly to its displayed
// commit and view key under the versioned prefix.
export function diagramLayoutStorageKey(scope: string, commit: string, viewKey: string): string {
  return diagramLayoutStoragePrefix(scope) + JSON.stringify([commit, viewKey]);
}

// parseViewLayout decodes a single ViewLayout JSON object or returns null when
// the input is empty or not a JSON object.
export function parseViewLayout(raw: string): Record<string, unknown> | null {
  if (raw === "") return null;
  try {
    const parsed: unknown = JSON.parse(raw);
    return isRecord(parsed) ? parsed : null;
  } catch {
    return null;
  }
}

// savedViewLayout extracts one view's saved entry map from StudioSnapshot.layout_json.
export function savedViewLayout(layoutJSON: string, viewKey: string): Record<string, unknown> {
  const layouts = parseViewLayout(layoutJSON);
  if (layouts === null) return {};
  const view = layouts[viewKey];
  return isRecord(view) ? view : {};
}

// parseDiagramLayoutDraft narrows a stored draft entry, ignoring malformed
// strings and legacy plain-ViewLayout values that carry no baseDigest.
export function parseDiagramLayoutDraft(raw: string | null): DiagramLayoutDraft | null {
  if (raw === null || raw === "") return null;
  try {
    const parsed: unknown = JSON.parse(raw);
    if (!isRecord(parsed)) return null;
    if (typeof parsed.baseDigest !== "string" || typeof parsed.layout !== "string") return null;
    if (parseViewLayout(parsed.layout) === null) return null;
    return { baseDigest: parsed.baseDigest, layout: parsed.layout };
  } catch {
    return null;
  }
}

// serializeDiagramLayoutDraft encodes a versioned draft for browser storage.
export function serializeDiagramLayoutDraft(draft: DiagramLayoutDraft): string {
  return JSON.stringify({ baseDigest: draft.baseDigest, layout: draft.layout });
}

// sameLayoutValue compares two decoded ViewLayout entry values structurally,
// ignoring object property order and normalizing -0 to 0.
function sameLayoutValue(left: unknown, right: unknown): boolean {
  if (typeof left === "number" && typeof right === "number") {
    return left === right;
  }
  if (left === right) return true;
  if (Array.isArray(left) && Array.isArray(right)) {
    return left.length === right.length && left.every((item, index) => sameLayoutValue(item, right[index]));
  }
  if (isRecord(left) && isRecord(right)) {
    const leftKeys = Object.keys(left);
    const rightKeys = Object.keys(right);
    if (leftKeys.length !== rightKeys.length) return false;
    return leftKeys.every(
      (key) => Object.prototype.hasOwnProperty.call(right, key) && sameLayoutValue(left[key], right[key]),
    );
  }
  return false;
}

// savedViewContainsDraft reports whether the saved view already contains every
// entry in draftLayoutJSON with the same value, including the server's rule
// that setting "e-<key>-deleted": true clears an existing "e-<key>" route and
// setting an "e-<key>" route clears an existing "e-<key>-deleted" flag.
export function savedViewContainsDraft(
  savedLayoutJSON: string,
  viewKey: string,
  draftLayoutJSON: string,
): boolean {
  const draft = parseViewLayout(draftLayoutJSON);
  if (draft === null) return false;
  const saved = savedViewLayout(savedLayoutJSON, viewKey);
  for (const [key, value] of Object.entries(draft)) {
    if (!Object.prototype.hasOwnProperty.call(saved, key) || !sameLayoutValue(saved[key], value)) {
      return false;
    }
    if (key.startsWith("e-") && key.endsWith("-deleted") && value === true) {
      const edgeKey = key.slice(0, -"-deleted".length);
      if (!Object.prototype.hasOwnProperty.call(draft, edgeKey) && Array.isArray(saved[edgeKey])) {
        return false;
      }
    } else if (key.startsWith("e-") && !key.endsWith("-deleted") && Array.isArray(value)) {
      const deletedKey = `${key}-deleted`;
      if (!Object.prototype.hasOwnProperty.call(draft, deletedKey) && typeof saved[deletedKey] === "boolean") {
        return false;
      }
    }
  }
  return true;
}

// classifyDiagramLayoutDraft decides whether a local draft is already reflected
// on disk, still based on the current saved view, or in conflict with another
// change to the same diagram.
export function classifyDiagramLayoutDraft(params: {
  savedLayoutJSON: string;
  viewKey: string;
  savedViewDigest: string;
  draft: DiagramLayoutDraft | null;
}): DiagramLayoutDraftState {
  const { savedLayoutJSON, viewKey, savedViewDigest, draft } = params;
  if (draft === null) return { kind: "none" };
  if (savedViewContainsDraft(savedLayoutJSON, viewKey, draft.layout)) {
    return { kind: "matched" };
  }
  if (draft.baseDigest === savedViewDigest) {
    return { kind: "current", draft };
  }
  return { kind: "conflict", draft };
}

// overlayViewLayout replaces viewKey inside savedLayoutJSON with draftLayoutJSON
// while preserving every other view's saved arrangement.
export function overlayViewLayout(
  savedLayoutJSON: string,
  viewKey: string,
  draftLayoutJSON: string | null,
): string {
  if (draftLayoutJSON === null) return savedLayoutJSON === "" ? "{}" : savedLayoutJSON;
  const layouts = parseViewLayout(savedLayoutJSON) ?? {};
  const current = parseViewLayout(draftLayoutJSON);
  if (current === null) return savedLayoutJSON === "" ? "{}" : savedLayoutJSON;
  return JSON.stringify({ ...layouts, [viewKey]: current });
}
