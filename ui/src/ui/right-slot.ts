// The right slot: on a window wide enough for the Agents panel to dock at
// the right edge, that panel and a side or overlay detail pane share one
// place beside the stage. Whichever the person opened last holds it; the
// other stays mounted but hidden, keeping its tab, draft, reading place and
// terminal, and comes back when the holder closes.
//
// The slot is resolved here and written as one attribute,
// data-right-slot="agents" | "detail", on the document element. The
// stylesheets hide the waiting pane from that attribute (dock.css,
// detail-pane.css). The attribute exists only while the Agents panel is
// docked at the right and a detail pane is open: below rightDockQuery both
// panes keep their own places, so nothing waits.
import { useSyncExternalStore } from "react";

// rightDockQuery is the window width at which the open Agents panel docks at
// the right edge. dock.css applies the same width; keep the two equal.
export const rightDockQuery = "(min-width: 1360px)";

// RightSlotHolder names the pane shown when both want the slot.
type RightSlotHolder = "agents" | "detail";

// RightSlotDetail is one open side or overlay detail pane, with the action
// that moves focus into it when it comes back.
interface RightSlotDetail {
  id: number;
  title: string;
  focus: () => void;
}

// SetAsideDetail is the detail pane waiting behind Agents, and the action
// that gives it the slot again.
export interface SetAsideDetail {
  title: string;
  restore: () => void;
}

// holder is the pane the person opened last.
let holder: RightSlotHolder = "agents";
// agentsOpen reports whether the Agents panel is open, docked or not.
let agentsOpen = false;
// details lists the open detail panes in opening order; the last one shows.
let details: readonly RightSlotDetail[] = [];
let nextDetailID = 1;
let rightDock: MediaQueryList | undefined;
// shown is the holder written on the document element, if any.
let shown: RightSlotHolder | undefined;
let setAside: SetAsideDetail | undefined;
const listeners = new Set<() => void>();

// claimAgentsSlot gives the slot to the Agents panel because the person
// asked to see it: opened it, chose a tab, or went to a message or terminal.
export function claimAgentsSlot() {
  holder = "agents";
  publish();
}

// reportAgentsOpen records whether the Agents panel is open. Opening alone
// does not take the slot from a detail the person opened later.
export function reportAgentsOpen(open: boolean) {
  agentsOpen = open;
  publish();
}

// openDetailSlot registers a side or overlay detail pane and gives it the
// slot. It returns the pane's handle for retitling and closing.
export function openDetailSlot(title: string, focus: () => void): number {
  const id = nextDetailID++;
  details = [...details, { id, title, focus }];
  holder = "detail";
  publish();
  return id;
}

// retitleDetailSlot records a pane's new title without moving the slot.
export function retitleDetailSlot(id: number, title: string) {
  if (!details.some((detail) => detail.id === id && detail.title !== title)) return;
  details = details.map((detail) => detail.id === id ? { ...detail, title } : detail);
  publish();
}

// closeDetailSlot removes a pane. When it held the slot, Agents shows again
// before the pane returns focus to its opener, which may be inside Agents.
export function closeDetailSlot(id: number) {
  details = details.filter((detail) => detail.id !== id);
  publish();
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

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

// publish resolves the slot, writes the attribute the stylesheets read, and
// tells subscribers when the shown pane or the waiting detail changed.
function publish() {
  if (typeof window === "undefined") return;
  const latest = details.at(-1);
  const next = agentsOpen && latest !== undefined && dockedAtRight() ? holder : undefined;
  const waiting = next === "agents" ? latest : undefined;
  const sameAside = waiting?.title === setAside?.title && (waiting === undefined) === (setAside === undefined);
  if (next === shown && sameAside) return;
  if (next !== shown) {
    shown = next;
    const root = document.documentElement;
    if (shown === undefined) delete root.dataset.rightSlot;
    else root.dataset.rightSlot = shown;
  }
  if (!sameAside) {
    setAside = waiting === undefined ? undefined : {
      title: waiting.title,
      // The control that restores the pane hides with Agents, so focus
      // moves into the pane it brought back.
      restore: () => {
        holder = "detail";
        publish();
        waiting.focus();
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
