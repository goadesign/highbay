// Earlier requests are the saved designs a proposal builds on, in the order
// Highbay recorded them with the proposal (StudioSnapshot.based_on). Agreeing
// to the proposal agrees to every earlier request it still needs, so Agree
// waits until each one is a ready proposal at the recorded revision.
import type { ChangeRevision, WorkspaceOverview } from "../types";
import { changeRevisionKey, type WorkspaceAddress } from "./journey";

// EarlierRequestLink opens one earlier request from the Agreement panel.
export interface EarlierRequestLink {
  id: string;
  title: string;
  address: WorkspaceAddress;
}

// WaitingEarlierRequest is an earlier request Agree waits for. A listed one
// opens the change as this workspace read shows it now; an unlisted one is
// missing from that read, so the person cannot open it.
export type WaitingEarlierRequest =
  | ({ kind: "listed" } & EarlierRequestLink)
  | { kind: "unlisted"; id: string };

// earlierRequestStates splits the earlier requests the person has not agreed
// to, in design order, into the ready proposals Agree includes and the
// requests Agree waits for. pending keeps the order Highbay recorded, so the
// result is the same each time the person returns to the proposal.
export function earlierRequestStates(pending: readonly ChangeRevision[], workspace: WorkspaceOverview): {
  included: EarlierRequestLink[];
  waitingFor: WaitingEarlierRequest[];
} {
  const proposals = new Map(workspace.ready_proposals.map((item) => [changeRevisionKey(item), item]));
  const listed = [...workspace.ready_proposals, ...workspace.designing, ...workspace.agreement_summaries, ...workspace.merged];
  const included: EarlierRequestLink[] = [];
  const waitingFor: WaitingEarlierRequest[] = [];
  for (const ref of pending) {
    const id = changeRevisionKey(ref);
    const proposal = proposals.get(id);
    if (proposal !== undefined) {
      included.push({
        id, title: proposal.summary, address: { kind: "change", id: ref.change_id, proposal: { revision: ref.request_revision } },
      });
      continue;
    }
    // A request revised, redesigned, or agreed since this proposal opens at
    // its current state, under the title that state shows. A saved request
    // Highbay could not read still opens, to show why.
    const unreadable = workspace.unreadable.find((item) => item.change_id === ref.change_id);
    const title = listed.find((item) => item.change_id === ref.change_id)?.summary
      ?? (unreadable === undefined ? undefined : unreadable.summary ?? "Request title unavailable");
    waitingFor.push(title === undefined
      ? { kind: "unlisted", id }
      : { kind: "listed", id, title, address: { kind: "change", id: ref.change_id } });
  }
  return { included, waitingFor };
}
