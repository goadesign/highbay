// Earlier requests are the saved designs a proposal builds on, in the order
// Highbay recorded them with the proposal (StudioSnapshot.based_on). Agreeing
// to the proposal confirms each earlier request it still needs at that exact
// revision, so Agree waits until each one is a ready proposal at it.
import type { ChangeRevision, WorkspaceOverview } from "../types";
import { changeRevisionKey, type WorkspaceAddress } from "./journey";
import { humanizeSlug } from "./roles";

// EarlierRequestLink opens one earlier request from the Agreement panel.
export interface EarlierRequestLink {
  id: string;
  title: string;
  address: WorkspaceAddress;
}

// MissingEarlierRequest is an earlier request this workspace read does not
// list at all, so the person cannot open it.
export interface MissingEarlierRequest {
  id: string;
  title: string;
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
  // missing are absent from this workspace read. Agree can never confirm
  // them, so only an update to this design can let the person agree.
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
    const atRevision = { kind: "change", id: ref.change_id, proposal: { revision: ref.request_revision } } satisfies WorkspaceAddress;
    // Each list names the change's current revision, except a brief or a
    // redesign in progress, which has no proposal yet.
    const current = [
      ...workspace.ready_proposals, ...workspace.designing, ...workspace.agreement_summaries, ...workspace.merged,
    ].find((item) => item.change_id === ref.change_id);
    if (ready.has(id)) {
      states.included.push({ id, title: current?.summary ?? humanizeSlug(ref.change_id), address: atRevision });
    } else if (current !== undefined && current.request_revision === ref.request_revision) {
      states.notReady.push({ id, title: current.summary, address: atRevision });
    } else if (current !== undefined) {
      states.changed.push({ id, title: current.summary, address: { kind: "change", id: ref.change_id } });
    } else {
      const unreadable = workspace.unreadable.find((item) => item.change_id === ref.change_id);
      if (unreadable === undefined) states.missing.push({ id, title: humanizeSlug(ref.change_id) });
      else states.unreadable.push({ id, title: unreadable.summary ?? humanizeSlug(ref.change_id), address: { kind: "change", id: ref.change_id } });
    }
  }
  return states;
}

// earlierRequestUpdateWords drafts the person's change request for the update
// Agree needs: building on the current version of each changed request and no
// longer building on each missing one. The person reads and edits it before
// sending.
export function earlierRequestUpdateWords(
  { changed, missing }: Pick<EarlierRequestStates, "changed" | "missing">,
): string {
  const names = (requests: readonly { title: string }[]) =>
    new Intl.ListFormat("en").format(requests.map(({ title }) => `“${title}”`));
  const sentences: string[] = [];
  if (changed.length > 0) {
    sentences.push(`Update this design to build on the current ${changed.length === 1 ? "version" : "versions"} of ${names(changed)}.`);
  }
  if (missing.length > 0) {
    sentences.push(changed.length === 0
      ? `Update this design so it no longer builds on ${names(missing)}, which Highbay can’t find.`
      : `It should no longer build on ${names(missing)}, which Highbay can’t find.`);
  }
  return sentences.join(" ");
}
