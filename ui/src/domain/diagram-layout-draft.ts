// Unsaved arrangements of the repository's current design, bound to the commit
// and the diagram they were made on. diagram-layout-storage.ts keeps them.
import type { StoredValueRestore } from "../browser-storage";
import { isRecord } from "./model-items";

// ArrangedDiagram is one diagram of one commit.
export interface ArrangedDiagram {
  readonly commit: string;
  readonly viewKey: string;
}

// DiagramLayoutDraft is one unsaved arrangement. It never changes: a move
// makes a new one with its own id. baseDigest is the server's digest of the
// diagram's saved arrangement when the person started. changedAt is the time
// of the last move, in milliseconds.
export interface DiagramLayoutDraft extends ArrangedDiagram {
  readonly id: string;
  readonly baseDigest: string;
  readonly layout: string;
  readonly changedAt: number;
}

// DrawnArrangement is what a tab drew for a diagram: an unsaved arrangement,
// or the saved layout when draft is null. Every control hands back the one it
// was drawn with, so it acts on what the person saw. edit stays the same while
// the person keeps moving things and changes when the tab draws another one.
export interface DrawnArrangement {
  readonly diagram: ArrangedDiagram;
  readonly edit: number;
  readonly draft: DiagramLayoutDraft | null;
}

// DiagramArrangements is what the toolbar shows for one diagram. unsaved holds
// the unsaved arrangements, the newest first. listed says whether the person
// needs a list to choose between them and the saved layout.
export interface DiagramArrangements {
  readonly drawn: DrawnArrangement;
  readonly unsaved: readonly DiagramLayoutDraft[];
  readonly listed: boolean;
}

// DiagramLayoutDiscard retains the removed arrangement only after the browser
// confirms the discard. Its original base still decides whether Undo conflicts.
export type DiagramLayoutDiscard = "blocked" | "changed" | {
  readonly draft: DiagramLayoutDraft;
  readonly restore: () => StoredValueRestore;
};

// LayoutRefusal is the server's reason for not saving a diagram's arrangement.
export interface LayoutRefusal {
  readonly diagram: ArrangedDiagram;
  readonly message: string;
  // attempt numbers the refused saves, so the same reason counts as new again.
  readonly attempt: number;
  // earlier is true once a later save of the diagram was refused too.
  readonly earlier: boolean;
  // conflict is true when the commit or the layout file had changed. The
  // message can name another file that holds a version of the layout, so it
  // stays until a save succeeds, the person drops the last unsaved arrangement
  // of the diagram, or the project moves. Other reasons end with the next move.
  readonly conflict: boolean;
  readonly unconfirmed?: boolean;
}

// DiagramLayoutEditor binds InspectView's Current design diagram toolbar to
// the arrangements this tab keeps. One save runs at a time: saving returns its
// diagram, also while another one is open. onChoose draws another arrangement
// and returns its edit. onMatched drops one that is already the saved layout.
// refusals explain the saves that failed, the newest first. notice says where
// an unsaved arrangement is when the project has moved away from its commit.
export interface DiagramLayoutEditor {
  read: (diagram: ArrangedDiagram, savedLayoutJSON: string) => DiagramArrangements;
  tabOnly: (draft: DiagramLayoutDraft) => boolean;
  onChange: (drawn: DrawnArrangement, baseDigest: string, layout: string) => void;
  onChoose: (diagram: ArrangedDiagram, draft: DiagramLayoutDraft | null) => number;
  onSave: (drawn: DrawnArrangement, layoutDigest: string) => void;
  onDiscard: (drawn: DrawnArrangement) => DiagramLayoutDiscard;
  onMatched: (drawn: DrawnArrangement) => void;
  saving: () => ArrangedDiagram | null;
  refusals: (diagram: ArrangedDiagram) => readonly LayoutRefusal[];
  notice: (diagram: ArrangedDiagram) => string | null;
}

export function sameDiagram(left: ArrangedDiagram, right: ArrangedDiagram): boolean {
  return left.commit === right.commit && left.viewKey === right.viewKey;
}

// DiagramLayoutDraftState classifies a stored draft against the latest
// evaluated snapshot for the same commit and view.
export type DiagramLayoutDraftState =
  | { readonly kind: "none" }
  | { readonly kind: "matched" }
  | { readonly kind: "current"; readonly draft: DiagramLayoutDraft }
  | { readonly kind: "conflict"; readonly draft: DiagramLayoutDraft };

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

// isSavedLayout reports whether layout is the whole saved arrangement of the
// view. The viewer has no entry for a line it draws straight, so a saved bend
// that layout lacks is a difference the person can see.
export function isSavedLayout(savedLayoutJSON: string, viewKey: string, layout: string): boolean {
  return sameLayoutValue(savedViewLayout(savedLayoutJSON, viewKey), parseViewLayout(layout));
}

// removesSavedPositions reports whether saving layout removes the saved
// position of an item. The viewer gives every item it draws a position, so only
// an item that this diagram lacks can lose one, as after switching to a branch
// without it. A position is the only kind of entry that is an object.
export function removesSavedPositions(savedLayoutJSON: string, viewKey: string, layout: string): boolean {
  const kept = parseViewLayout(layout) ?? {};
  return Object.entries(savedViewLayout(savedLayoutJSON, viewKey))
    .some(([item, saved]) => isRecord(saved) && !(Object.prototype.hasOwnProperty.call(kept, item) && isRecord(kept[item])));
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
  if (isSavedLayout(savedLayoutJSON, viewKey, draft.layout)) {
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

// arrangementNames names unsaved arrangements by the time of their last move.
// It adds the date for an earlier day, and the seconds when two share a minute.
export function arrangementNames(drafts: readonly DiagramLayoutDraft[], now = Date.now()): string[] {
  const today = new Date(now).toDateString();
  const time = ({ changedAt }: DiagramLayoutDraft, timeStyle: "short" | "medium") => new Intl.DateTimeFormat(undefined, {
    dateStyle: new Date(changedAt).toDateString() === today ? undefined : "medium", timeStyle,
  }).format(changedAt);
  const minutes = drafts.map((draft) => time(draft, "short"));
  return drafts.map((draft, index) => {
    const shared = minutes.filter((minute) => minute === minutes[index]).length > 1;
    return `Unsaved, ${shared ? time(draft, "medium") : minutes[index]}`;
  });
}
