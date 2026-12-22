// Earlier requests are the saved designs a proposal builds on, in the order
// Highbay recorded them with the proposal (StudioSnapshot.based_on). Agreeing
// to the proposal confirms each earlier request it still needs at that exact
// revision, so Agree waits until each one is a ready proposal at it. The
// server says what each earlier request's Change Card shows now; the
// workspace read supplies titles and which proposals are ready.
import type { ChangeRevision, EarlierRequest, WorkspaceOverview } from "../types";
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

// UnavailableEarlierRequests are earlier requests the person cannot open as
// designs: the workspace lists each one it could not read, and lists nothing
// for one that is gone or belongs to someone else.
export interface UnavailableEarlierRequests {
  // unreadable are saved requests Highbay could not read; each opens to show
  // why, and nothing says whether they changed.
  unreadable: EarlierRequestLink[];
  // missing are absent from every list in this workspace read. Highbay
  // deletes no saved request, so one was most likely removed outside
  // Highbay. Agree can never confirm them, so only an update to this design
  // can let the person agree.
  missing: MissingEarlierRequest[];
}

// EarlierRequestStates sorts the earlier requests the person has not agreed
// to by what each needs before Agree can confirm the proposal.
export interface EarlierRequestStates extends UnavailableEarlierRequests {
  // included are ready proposals at the recorded revision; Agree confirms them.
  included: EarlierRequestLink[];
  // notReady are still at the recorded revision but not ready to include;
  // each opens at that revision, where its own blockers show.
  notReady: EarlierRequestLink[];
  // agreeFirst are proposals recorded before an earlier request the person
  // already agreed to. Agree here includes an agreement only once every
  // request before it is agreed, so the person agrees to each of these on
  // its own first; each opens at the recorded revision, where its Agree is.
  agreeFirst: EarlierRequestLink[];
  // alreadyAgreed are agreements that keep what this design recorded, but
  // follow a request in agreeFirst. Each opens the saved overview of the exact
  // agreement the server named, even while a newer proposal waits beside it.
  alreadyAgreed: EarlierRequestLink[];
  // changed were revised or sent back for redesign after this design was
  // made. The recorded revision can never become ready again, so only an
  // update to this design can let the person agree.
  changed: EarlierRequestLink[];
}

// earlierRequestStates sorts pending, the earlier requests after those Agree
// already includes, keeping the design order Highbay recorded, so the panel
// reads the same each time the person returns to the proposal. A request
// without a state is treated as unavailable, never as agreed or ready.
export function earlierRequestStates(pending: readonly EarlierRequest[], workspace: WorkspaceOverview): EarlierRequestStates {
  const ready = new Set(workspace.ready_proposals.map(changeRevisionKey));
  const lastAgreed = pending.map((request) => request.state?.kind).lastIndexOf("agreed");
  const states: EarlierRequestStates = {
    included: [], notReady: [], agreeFirst: [], alreadyAgreed: [], changed: [], unreadable: [], missing: [],
  };
  pending.forEach((request, index) => {
    const id = changeRevisionKey(request);
    const changeID = request.change_id;
    const title = listedRequest(workspace, changeID)?.summary;
    const atRevision = { kind: "change", id: changeID, proposal: { revision: request.request_revision } } satisfies WorkspaceAddress;
    const state = request.state;
    switch (state?.kind) {
      case "agreed": {
        // Only that agreement's own saved title names it; another revision's
        // title could describe the newer proposal waiting beside it.
        const agreement = changeRevisionKey({ change_id: changeID, request_revision: state.agreed_revision });
        states.alreadyAgreed.push({
          id, changeID,
          title: workspace.agreement_summaries.find((item) => changeRevisionKey(item) === agreement)?.summary,
          address: {
            kind: "change", id: changeID,
            proposal: { revision: state.agreed_revision, saved: true, design: { kind: "overview" } },
          },
        });
        break;
      }
      case "proposal":
        if (index < lastAgreed) states.agreeFirst.push({ id, changeID, title, address: atRevision });
        else if (ready.has(id)) states.included.push({ id, changeID, title, address: atRevision });
        else states.notReady.push({ id, changeID, title, address: atRevision });
        break;
      case "revised":
        states.changed.push({ id, changeID, title, address: { kind: "change", id: changeID } });
        break;
      default:
        placeUnavailable(states, request, workspace);
    }
  });
  return states;
}

// unavailableEarlierRequests finds the requests in basedOn that this
// workspace read lists only as unreadable, or does not list at all. It is
// all a failed design read can say about what the design builds on.
export function unavailableEarlierRequests(
  basedOn: readonly ChangeRevision[], workspace: WorkspaceOverview,
): UnavailableEarlierRequests {
  const unavailable: UnavailableEarlierRequests = { unreadable: [], missing: [] };
  for (const request of basedOn) {
    if (listedRequest(workspace, request.change_id) === undefined) placeUnavailable(unavailable, request, workspace);
  }
  return unavailable;
}

// placeUnavailable adds request to the unreadable requests when the
// workspace could not read it, and to the missing ones otherwise.
function placeUnavailable(into: UnavailableEarlierRequests, request: ChangeRevision, workspace: WorkspaceOverview) {
  const id = changeRevisionKey(request);
  const changeID = request.change_id;
  const unreadable = workspace.unreadable.find((item) => item.change_id === changeID);
  if (unreadable === undefined) into.missing.push({ id, changeID });
  else into.unreadable.push({ id, changeID, title: unreadable.summary, address: { kind: "change", id: changeID } });
}

// listedRequest finds changeID in the workspace lists that name a change's
// current revision; a brief or a redesign in progress has no proposal yet.
function listedRequest(workspace: WorkspaceOverview, changeID: string) {
  return [...workspace.ready_proposals, ...workspace.designing, ...workspace.agreement_summaries, ...workspace.merged]
    .find((item) => item.change_id === changeID);
}

// earlierRequestUpdateWords drafts the person's change request for the update
// Agree needs: building on the current version of each revised request. It
// names each by title and exact change ID, the key the Architect reads in this
// proposal's based_on, so the Architect never matches titles. A request
// Highbay can't read or find is not an update the Architect can make, so the
// words leave it out. The person reads and edits the words before sending.
export function earlierRequestUpdateWords(changed: readonly EarlierRequestLink[]): string {
  return ["Update this design to use the current version of these earlier requests:",
    ...changed.map(({ changeID, title }) => title === undefined ? `- ${changeID}` : `- “${title}” (${changeID})`)].join("\n");
}
