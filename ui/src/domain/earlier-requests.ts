// Earlier requests are the saved designs a proposal builds on, in the order
// Highbay recorded them with the proposal (StudioSnapshot.based_on). Agreeing
// to the proposal confirms each earlier request it still needs at that exact
// revision, so Agree waits until each one is a ready proposal at it.
import type { ChangeRevision, WorkspaceOverview } from "../types";
import { changeRevisionKey, type WorkspaceAddress } from "./journey";

// EarlierRequestLink opens one earlier request from the Agreement panel.
// changeID is the exact key the Architect reads in the proposal's based_on.
export interface EarlierRequestLink {
  id: string;
  changeID: string;
  // title is the request's summary; absent when Highbay has none to show,
  // and the panel then names the request by changeID.
  title?: string;
  address: WorkspaceAddress;
}

// MissingEarlierRequest is an earlier request this workspace read does not
// list at all. based_on records only a change ID and revision, so the exact
// change ID is the only name Highbay has for it.
export interface MissingEarlierRequest {
  id: string;
  changeID: string;
}

// EarlierRequestStates sorts the earlier requests the person has not agreed
// to by what each needs before Agree can confirm the proposal.
export interface EarlierRequestStates {
  // included are ready proposals at the recorded revision; Agree confirms them.
  included: EarlierRequestLink[];
  // notReady are still at the recorded revision but not ready to include;
  // each opens at that revision, where its own blockers show.
  notReady: EarlierRequestLink[];
  // changed were revised or sent back for redesign after this design was
  // made. The recorded revision can never become ready again, so only an
  // update to this design can let the person agree.
  changed: EarlierRequestLink[];
  // unreadable are saved requests Highbay could not read; each opens to show
  // why, and nothing says whether they changed.
  unreadable: EarlierRequestLink[];
  // missing are absent from every list in this workspace read. Highbay
  // deletes no saved request, so one was most likely removed outside
  // Highbay. Agree can never confirm them, so only an update to this design
  // can let the person agree.
  missing: MissingEarlierRequest[];
}

// earlierRequestStates sorts pending, the earlier requests not yet agreed,
// keeping the design order Highbay recorded, so the panel reads the same
// each time the person returns to the proposal.
export function earlierRequestStates(pending: readonly ChangeRevision[], workspace: WorkspaceOverview): EarlierRequestStates {
  const ready = new Set(workspace.ready_proposals.map(changeRevisionKey));
  const states: EarlierRequestStates = { included: [], notReady: [], changed: [], unreadable: [], missing: [] };
  for (const ref of pending) {
    const id = changeRevisionKey(ref);
    const changeID = ref.change_id;
    const atRevision = { kind: "change", id: ref.change_id, proposal: { revision: ref.request_revision } } satisfies WorkspaceAddress;
    // Each list names the change's current revision, except a brief or a
    // redesign in progress, which has no proposal yet.
    const current = [
      ...workspace.ready_proposals, ...workspace.designing, ...workspace.agreement_summaries, ...workspace.merged,
    ].find((item) => item.change_id === ref.change_id);
    if (current !== undefined && ready.has(id)) {
      states.included.push({ id, changeID, title: current.summary, address: atRevision });
    } else if (current !== undefined && current.request_revision === ref.request_revision) {
      states.notReady.push({ id, changeID, title: current.summary, address: atRevision });
    } else if (current !== undefined) {
      states.changed.push({ id, changeID, title: current.summary, address: { kind: "change", id: changeID } });
    } else {
      const unreadable = workspace.unreadable.find((item) => item.change_id === changeID);
      if (unreadable === undefined) states.missing.push({ id, changeID });
      else states.unreadable.push({ id, changeID, title: unreadable.summary, address: { kind: "change", id: changeID } });
    }
  }
  return states;
}

// earlierRequestUpdateWords drafts the person's change request for the update
// Agree needs. It names each request by its exact change ID, the key the
// Architect reads in this proposal's based_on, so the Architect never matches
// titles. A missing request is the person's decision, never a removal: the
// words ask the Architect to keep the behavior asked for and to ask when that
// needs a choice. The person reads and edits the words before sending.
export function earlierRequestUpdateWords(
  { changed, missing }: Pick<EarlierRequestStates, "changed" | "missing">,
): string {
  const lines: string[] = [];
  if (changed.length > 0) {
    lines.push("Update this design to use the current version of these earlier requests:",
      ...changed.map(({ changeID, title }) => title === undefined ? `- ${changeID}` : `- “${title}” (${changeID})`));
  }
  if (missing.length > 0) {
    lines.push("Highbay can’t find these earlier requests this design was made with:",
      ...missing.map(({ changeID }) => `- ${changeID}`),
      "Resolve this without dropping behavior I asked for, and ask me if it needs my decision.");
  }
  return lines.join("\n");
}
