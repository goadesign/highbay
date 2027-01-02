// Agents and a reader share one visible place when they would overlap. On
// a phone every reader can cover Agents. On a wide window only readers at
// the stage's right edge overlap it. Both panes stay mounted, so returning
// restores their reading place, draft or terminal.
import { useSyncExternalStore, type RefObject } from "react";

// rightDockQuery is the window width at which the open Agents panel docks at
// the right edge. dock.css and activity-panel.css apply the same width, and
// build_test.mjs checks that they match.
const rightDockQuery = "(min-width: 1360px)";
const phoneDockQuery = "(max-width: 600px)";

// PaneSlotHolder names the visible pane when both are open.
type PaneSlotHolder = "agents" | "detail";

// PaneSlotDetail identifies an open reader and its existing focus targets.
interface PaneSlotDetail {
  id: number;
  title: string;
  besideAgents: boolean;
  opener: HTMLElement | null;
  heading: () => HTMLElement | null;
}

// SetAsideDetail is the detail pane waiting behind Agents, and the action
// that gives it the slot again.
export interface SetAsideDetail {
  title: string;
  restore: () => void;
}

// A reader in the stage does not take the slot from a wide Agents dock.
let phoneHolder: PaneSlotHolder = "agents";
let rightHolder: PaneSlotHolder = "agents";
// agentsDocked reports whether Agents is open in its ordinary dock.
let agentsDocked = false;
// The most recently opened reader that overlaps Agents takes its place.
let details: readonly PaneSlotDetail[] = [];
let nextDetailID = 1;
let foregroundDetail: number | undefined;
let dockWidths: { phone: MediaQueryList; right: MediaQueryList } | undefined;
// shown is the holder written on the document element, if any.
let shown: PaneSlotHolder | undefined;
// waitingDetail is the detail waiting behind Agents; setAside is what the
// Agents panel's way-back row renders for it.
let waitingDetail: PaneSlotDetail | undefined;
let setAside: SetAsideDetail | undefined;
let openerClicks = false;
const listeners = new Set<() => void>();

// claimAgentsSlot gives the slot to the Agents panel because the person
// asked to see it: opened it, chose a tab, or went to a message or terminal.
export function claimAgentsSlot() {
  phoneHolder = "agents";
  rightHolder = "agents";
  publish();
}

// reportAgentsDocked records whether Agents can share a pane slot. The
// expanded terminal covers the stage in its own layout.
export function reportAgentsDocked(docked: boolean) {
  agentsDocked = docked;
  publish();
}

// openDetailSlot registers a reader and gives it the places it can occupy.
export function openDetailSlot(
  title: string, besideAgents: boolean, opener: HTMLElement | null, heading: () => HTMLElement | null,
): number {
  const id = nextDetailID++;
  // Only a control can be pressed again; focus on the page or a container
  // when the pane opened names none.
  const control = opener?.matches("button, a[href], [role='button']") ? opener : null;
  details = [...details, { id, title, besideAgents, opener: control, heading }];
  claimDetailSlot(besideAgents);
  if (!openerClicks && typeof document !== "undefined") {
    openerClicks = true;
    document.addEventListener("click", restoreFromOpener, true);
  }
  publish();
  return id;
}

// updateDetailSlot follows the reader's own title and placement. An expanded
// reader moves to the right slot when the person collapses it back beside Agents.
export function updateDetailSlot(id: number, title: string, besideAgents: boolean) {
  const previous = details.find((detail) => detail.id === id);
  if (previous === undefined || (previous.title === title && previous.besideAgents === besideAgents)) return;
  details = details.map((detail) => detail.id === id ? { ...detail, title, besideAgents } : detail);
  if (besideAgents && !previous.besideAgents) rightHolder = "detail";
  publish();
}

// closeDetailSlot removes a pane. When another detail still holds the slot,
// the closing pane can use its heading if its own opener is unavailable.
export function closeDetailSlot(id: number): (() => HTMLElement | null) | undefined {
  const heldSlot = shown === "detail" && overlappingSlot()?.detail.id === id;
  details = details.filter((detail) => detail.id !== id);
  publish();
  if (!heldSlot || shown !== "detail") return undefined;
  const remaining = overlappingSlot()?.detail;
  if (remaining === undefined) return undefined;
  return () => shown === "detail" && overlappingSlot()?.detail.id === remaining.id ? remaining.heading() : null;
}

// agentsWaiting reports whether the open Agents panel waits hidden behind a
// detail pane, so its button brings it back instead of closing it.
export function agentsWaiting(): boolean {
  return shown === "detail";
}

// useAgentsWaiting renders agentsWaiting.
export function useAgentsWaiting(): boolean {
  return useSyncExternalStore(subscribe, agentsWaiting, () => false);
}

// useDetailOpen lets the workspace bar leave the request copy to the open reader.
export function useDetailOpen(): boolean {
  return useSyncExternalStore(subscribe, () => details.length > 0, () => false);
}

// useForegroundDetail says whether this reader is the newest one sharing
// the workspace. A covered transcript must not mark messages as read.
export function useForegroundDetail(id: RefObject<number | null>): boolean {
  return useSyncExternalStore(subscribe, () => id.current === null || details.at(-1)?.id === id.current, () => true);
}

// useSetAsideDetail returns the detail pane waiting behind the docked Agents
// panel, or undefined when none waits.
export function useSetAsideDetail(): SetAsideDetail | undefined {
  return useSyncExternalStore(subscribe, () => setAside, () => undefined);
}

// waitingDetailReturnFocus captures the exact reader behind Agents. A close
// can return focus to that reader once it is shown, while a newer detail or
// a reopened Agents panel keeps its own focus.
export function waitingDetailReturnFocus(): (() => boolean) | undefined {
  const waiting = waitingDetail;
  if (waiting === undefined) return undefined;
  return () => {
    if (shown === "agents" || overlappingSlot()?.detail.id !== waiting.id) return false;
    const heading = waiting.heading();
    if (heading === null) return false;
    heading.focus({ preventScroll: true });
    return heading.ownerDocument.activeElement === heading;
  };
}

// Taking a reader forward preserves the independent wide-dock owner when
// that reader belongs to the stage rather than its right edge.
function claimDetailSlot(besideAgents: boolean) {
  phoneHolder = "detail";
  if (besideAgents) rightHolder = "detail";
}

// restoreFromOpener brings a waiting detail back when the person presses the
// control that opened it, before that control's own handler can close it.
function restoreFromOpener(event: MouseEvent) {
  const opener = waitingDetail?.opener;
  if (setAside === undefined || opener === null || opener === undefined || !opener.isConnected) return;
  if (!(event.target instanceof Node) || !opener.contains(event.target)) return;
  event.preventDefault();
  event.stopPropagation();
  setAside.restore();
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

// publish resolves the slot, writes the attribute the stylesheets read, and
// tells subscribers when the shown pane or the waiting detail changed.
function publish() {
  if (typeof window === "undefined") return;
  const slot = agentsDocked && details.length > 0 ? overlappingSlot() : undefined;
  const next = slot?.holder;
  const waiting = slot?.holder === "agents" ? slot.detail : undefined;
  const sameAside = waiting?.id === waitingDetail?.id && waiting?.title === waitingDetail?.title;
  const foreground = details.at(-1)?.id;
  if (next === shown && sameAside && foreground === foregroundDetail) return;
  foregroundDetail = foreground;
  if (next !== shown) {
    shown = next;
    const root = document.documentElement;
    if (shown === undefined) delete root.dataset.paneSlot;
    else root.dataset.paneSlot = shown;
  }
  if (!sameAside) {
    waitingDetail = waiting;
    setAside = waiting === undefined ? undefined : {
      title: waiting.title,
      // The control that restores the pane hides with Agents, so focus
      // moves into the pane it brought back.
      restore: () => {
        claimDetailSlot(waiting.besideAgents);
        publish();
        waiting.heading()?.focus({ preventScroll: true });
      },
    };
  }
  for (const listener of listeners) listener();
}

// overlappingSlot finds the reader and visible pane where their places overlap.
function overlappingSlot(): { detail: PaneSlotDetail; holder: PaneSlotHolder } | undefined {
  if (typeof window === "undefined") return undefined;
  if (dockWidths === undefined) {
    dockWidths = { phone: window.matchMedia(phoneDockQuery), right: window.matchMedia(rightDockQuery) };
    dockWidths.phone.addEventListener("change", publish);
    dockWidths.right.addEventListener("change", publish);
  }
  if (dockWidths.phone.matches) {
    const detail = details.at(-1);
    return detail === undefined ? undefined : { detail, holder: phoneHolder };
  }
  if (dockWidths.right.matches) {
    for (let index = details.length - 1; index >= 0; index--) {
      const detail = details[index];
      if (detail.besideAgents) return { detail, holder: rightHolder };
    }
  }
  return undefined;
}
