// server-contact.ts tracks whether the Highbay server answered recently about
// the workspace shown on the page. An answer proves contact with the server,
// not that a check the server runs made progress. Only components that render
// running checks subscribe, so recording contact never re-renders the page.
import { useSyncExternalStore } from "react";
import { activeRepositoryChecks } from "./domain/adoption";
import type { CheckContactState } from "./domain/check-progress";
import type { WorkspaceOverview } from "./types";

// ServerContact tracks the page's contact state for the running checks shown.
export interface ServerContact {
  // opIDs name the independent checks the confirmed workspace showed.
  opIDs: readonly (string | undefined)[];
  // state is "recent" until staleAfterMS passes without any answer from the
  // server ("stale"), and "reconnecting" from a failed read until a read
  // succeeds. Both later states end only when the page confirms what it shows.
  state: CheckContactState;
}

// staleAfterMS is how long a contact stays recent. The page asks again as
// soon as each answer arrives, and the server answers an unchanged wait
// within four seconds, so ten seconds without an answer means a request is
// late.
export const staleAfterMS = 10_000;

let contact: ServerContact | undefined;
let staleTimer: ReturnType<typeof setTimeout> | undefined;
const listeners = new Set<() => void>();

// confirmServerContact records an answer about answered, a workspace
// version, while the page shows shown: a read that returned shown itself, or
// a wait that found answered unchanged. An answer about any other version,
// such as a wait a newer read overtook, proves nothing about what the page
// shows and is ignored. The contact names the running checks it confirmed.
export function confirmServerContact(shown: WorkspaceOverview | null, answered = shown?.version) {
  if (shown === null || shown.version !== answered) return;
  clearTimeout(staleTimer);
  const nextOpIDs: readonly (string | undefined)[] = [
    activeRepositoryChecks(shown)?.running_check?.op_id,
    shown.test_repair?.running_check?.op_id,
  ];
  const unchanged = contact?.state === "recent" &&
    contact.opIDs.length === nextOpIDs.length &&
    contact.opIDs.every((id, index) => id === nextOpIDs[index]);
  staleTimer = setTimeout(markStale, staleAfterMS);
  if (unchanged) return;
  contact = { opIDs: nextOpIDs, state: "recent" };
  publish();
}

// noteServerAnswer records an answer the page has not shown yet: a wait that
// found a newer workspace version, or the workspace part of a read that is
// still loading the open page. It proves the server answers, not that the
// checks the page shows still run, so a recent contact only gets a new
// deadline and keeps the checks it confirmed. A late or lost contact stays as
// it is until the page shows the read that follows.
export function noteServerAnswer() {
  if (contact?.state !== "recent") return;
  clearTimeout(staleTimer);
  staleTimer = setTimeout(markStale, staleAfterMS);
}

// loseServerContact records that a read failed: the confirmed checks stay
// until a read succeeds.
export function loseServerContact() {
  clearTimeout(staleTimer);
  staleTimer = undefined;
  if (contact === undefined || contact.state === "reconnecting") return;
  contact = { ...contact, state: "reconnecting" };
  publish();
}

// useCheckContactState subscribes only to the contact state for one running
// check operation ID. Returning a primitive keeps callers from re-rendering
// when 4-second heartbeats refresh the deadline without changing state.
export function useCheckContactState(opID: string | undefined): CheckContactState | undefined {
  return useSyncExternalStore(
    subscribe,
    () => opID !== undefined && contact?.opIDs.includes(opID) ? contact.state : undefined,
    () => undefined,
  );
}

function markStale() {
  staleTimer = undefined;
  if (contact?.state !== "recent") return;
  contact = { ...contact, state: "stale" };
  publish();
}

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

function publish() {
  for (const listener of listeners) listener();
}
