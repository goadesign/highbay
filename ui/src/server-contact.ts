// server-contact.ts records when the page last heard from the Highbay server
// about the workspace it shows. An answer proves contact with the server, not
// that a check the server runs made progress. Only components that show the
// contact subscribe, so recording it never renders the whole page.
import { useSyncExternalStore } from "react";
import { activeRepositoryChecks } from "./domain/adoption";
import type { CheckContactState } from "./domain/check-progress";
import type { WorkspaceOverview } from "./types";

// ServerContact is the page's last confirmed contact with the server.
export interface ServerContact {
  // opIDs name the independent checks the confirmed workspace showed.
  opIDs: readonly (string | undefined)[];
  // at is when the answer arrived, in milliseconds since the epoch.
  at: number;
  // state is "recent" until staleAfterMS passes without a newer answer
  // ("stale"), and "reconnecting" from a failed read until a read succeeds.
  // Both later states keep at, the last contact.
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
export function confirmServerContact(shown: WorkspaceOverview | null, answered = shown?.version, now = Date.now()) {
  if (shown === null || shown.version !== answered) return;
  clearTimeout(staleTimer);
  contact = {
    opIDs: [activeRepositoryChecks(shown)?.running_check?.op_id, shown.test_repair?.running_check?.op_id],
    at: now,
    state: "recent",
  };
  staleTimer = setTimeout(markStale, staleAfterMS);
  publish();
}

// loseServerContact records that a read failed: the last contact stays as it
// was until a read succeeds.
export function loseServerContact() {
  clearTimeout(staleTimer);
  staleTimer = undefined;
  if (contact === undefined || contact.state === "reconnecting") return;
  contact = { ...contact, state: "reconnecting" };
  publish();
}

// useServerContact renders the last contact, or undefined before any.
export function useServerContact(): ServerContact | undefined {
  return useSyncExternalStore(subscribe, () => contact, () => undefined);
}

// useCheckContactState subscribes only to the contact state for one running
// check operation ID. Returning a primitive keeps callers from re-rendering
// when 4-second heartbeats refresh contact.at without changing contact.state.
export function useCheckContactState(opID: string | undefined): CheckContactState | undefined {
  return useSyncExternalStore(
    subscribe,
    () => opID !== undefined && contact?.opIDs.includes(opID) ? contact.state : undefined,
    () => undefined,
  );
}

// contactTime formats a contact time to the second.
export function contactTime(at: number): string {
  return new Date(at).toLocaleTimeString([], { hour: "numeric", minute: "2-digit", second: "2-digit" });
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
