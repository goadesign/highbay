// The right slot: on a window wide enough for the Agents panel to dock at
// the right edge, that panel and a side or overlay detail pane share one
// place beside the stage. Whichever the person opened last holds it; the
// other stays mounted but hidden, keeping its tab, draft, reading place and
// terminal, and comes back when the holder closes. Pressing the control that
// opened a waiting detail (a stage toggle such as a resource name or "3 review
// findings") brings that detail back instead of closing it: one capture-phase
// click listener here owns that, so no opener needs its own check. A pane per
// subject (keyed by its subject where it mounts) claims the slot when the
// person opens another subject.
//
// The slot is resolved here and written as one attribute,
// data-right-slot="agents" | "detail", on the document element. The
// dock uses agentsWaiting for visibility, and detail-pane.css hides the
// waiting detail from that attribute. The attribute exists only while the
// Agents panel is docked at the right and a detail pane is open: below
// rightDockQuery both panes keep their own places, so nothing waits.
import { useSyncExternalStore } from "react";

// rightDockQuery is the window width at which the open Agents panel docks at
// the right edge. dock.css and activity-panel.css apply the same width, and
// build_test.mjs checks that they match.
export const rightDockQuery = "(min-width: 1360px)";

// RightSlotHolder names the pane shown when both want the slot.
type RightSlotHolder = "agents" | "detail";

// RightSlotDetail is one open side or overlay detail pane, the control that
// opened it, and its heading for focus when the pane returns.
interface RightSlotDetail {
  id: number;
  title: string;
  opener: HTMLElement | null;
  heading: () => HTMLElement | null;
}

// SetAsideDetail is the detail pane waiting behind Agents, and the action
// that gives it the slot again.
export interface SetAsideDetail {
  title: string;
  restore: () => void;
}

// holder is the pane the person opened last.
let holder: RightSlotHolder = "agents";
// agentsDocked reports whether Agents is open in its ordinary dock.
let agentsDocked = false;
// details lists the open detail panes in opening order; the last one shows.
let details: readonly RightSlotDetail[] = [];
let nextDetailID = 1;
let rightDock: MediaQueryList | undefined;
// shown is the holder written on the document element, if any.
let shown: RightSlotHolder | undefined;
// waitingDetail is the detail waiting behind Agents; setAside is what the
// Agents panel's way-back row renders for it.
let waitingDetail: RightSlotDetail | undefined;
let setAside: SetAsideDetail | undefined;
let openerClicks = false;
const listeners = new Set<() => void>();

// claimAgentsSlot gives the slot to the Agents panel because the person
// asked to see it: opened it, chose a tab, or went to a message or terminal.
export function claimAgentsSlot() {
  holder = "agents";
  publish();
}

// reportAgentsDocked records whether Agents can share the side slot. The
// expanded terminal covers the stage in its own layout.
export function reportAgentsDocked(docked: boolean) {
  agentsDocked = docked;
  publish();
}

// openDetailSlot registers a side or overlay detail pane, opened by opener,
// and gives it the slot. It returns the pane's handle for retitling and
// closing.
export function openDetailSlot(title: string, opener: HTMLElement | null, heading: () => HTMLElement | null): number {
  const id = nextDetailID++;
  // Only a control can be pressed again; focus on the page or a container
  // when the pane opened names none.
  const control = opener?.matches("button, a[href], [role='button']") ? opener : null;
  details = [...details, { id, title, opener: control, heading }];
  holder = "detail";
  if (!openerClicks && typeof document !== "undefined") {
    openerClicks = true;
    document.addEventListener("click", restoreFromOpener, true);
  }
  publish();
  return id;
}

// retitleDetailSlot records a pane's new title without moving the slot.
export function retitleDetailSlot(id: number, title: string) {
  if (!details.some((detail) => detail.id === id && detail.title !== title)) return;
  details = details.map((detail) => detail.id === id ? { ...detail, title } : detail);
  publish();
}

// closeDetailSlot removes a pane. When another detail still holds the slot,
// the closing pane can use its heading if its own opener is unavailable.
export function closeDetailSlot(id: number): (() => HTMLElement | null) | undefined {
  const heldSlot = shown === "detail" && details.at(-1)?.id === id;
  details = details.filter((detail) => detail.id !== id);
  publish();
  const remaining = details.at(-1);
  if (!heldSlot || shown !== "detail" || remaining === undefined) return undefined;
  return () => shown === "detail" && details.at(-1)?.id === remaining.id ? remaining.heading() : null;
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
    if (shown === "agents" || details.at(-1)?.id !== waiting.id) return false;
    const heading = waiting.heading();
    if (heading === null) return false;
    heading.focus({ preventScroll: true });
    return heading.ownerDocument.activeElement === heading;
  };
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
  const latest = details.at(-1);
  const next = agentsDocked && latest !== undefined && dockedAtRight() ? holder : undefined;
  const waiting = next === "agents" ? latest : undefined;
  const sameAside = waiting?.id === waitingDetail?.id && waiting?.title === waitingDetail?.title;
  if (next === shown && sameAside) return;
  if (next !== shown) {
    shown = next;
    const root = document.documentElement;
    if (shown === undefined) delete root.dataset.rightSlot;
    else root.dataset.rightSlot = shown;
  }
  if (!sameAside) {
    waitingDetail = waiting;
    setAside = waiting === undefined ? undefined : {
      title: waiting.title,
      // The control that restores the pane hides with Agents, so focus
      // moves into the pane it brought back.
      restore: () => {
        holder = "detail";
        publish();
        waiting.heading()?.focus({ preventScroll: true });
      },
    };
  }
  for (const listener of listeners) listener();
}

// dockedAtRight reports whether the window is wide enough for the panel to
// dock at the right, and republishes when that changes. It is read only
// while both panes are open, the one moment their places can collide.
function dockedAtRight(): boolean {
  if (rightDock === undefined) {
    rightDock = window.matchMedia(rightDockQuery);
    rightDock.addEventListener("change", publish);
  }
  return rightDock.matches;
}
