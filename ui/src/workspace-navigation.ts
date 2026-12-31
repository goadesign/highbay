// WorkspaceNavigation owns address changes and browser history writes for
// the views page: ordinary push navigation with its handoff resets, the
// Current design landing's history replace, and Back/Forward handling.
// The app shell owns the mutable page state; the host callbacks below are
// the bridge to it, so this module holds no page state of its own.
import { addressFromURL, isProposalOverview, workspaceURL, type WorkspaceAddress } from "./domain/journey";
import type { StudioSnapshot } from "./types";
import type { ProposalArrival, SelectedChangeContent } from "./workspace-route";
import { documentReadingPlace, returningOverviewRevision, setDocumentReadingReturn } from "./ui";

// WorkspaceNavigationHost bridges navigation to the app shell state:
// the current address and selected change content, the loaded merged
// design, error and handoff resets, and render/refresh/focus actions.
export interface WorkspaceNavigationHost {
  getAddress(): WorkspaceAddress;
  setAddress(next: WorkspaceAddress): void;
  setSelected(content: SelectedChangeContent | null): void;
  getMergedDesign(): StudioSnapshot | null;
  clearAnswerHandoff(): void;
  setProposalArrival(arrival: ProposalArrival | undefined): void;
  clearMergeNotice(): void;
  clearNavigationErrors(): void;
  clearRequestErrors(): void;
  resetCompanionSession(returnToUpdate?: DesignUpdateReadingReturn): void;
  focusStage(): void;
  render(): void;
  refresh(): void;
}

// WorkspaceNavigationOptions describes focus on arrival or on return to an
// agreement comparison. A return names the proposal the reader actually saw.
export interface DesignUpdateReadingReturn {
  changeID: string;
  updateID: string;
}

export interface WorkspaceNavigationOptions {
  arrival?: ProposalArrival;
  comparisonRevision?: string;
  designUpdateReturn?: DesignUpdateReadingReturn;
}

// replaceFollowedProposalAddress keeps a Back or Forward return in the same
// history entry when its source is pinned to an earlier version.
export function replaceFollowedProposalAddress(address: WorkspaceAddress) {
  const saved = address.kind === "change" && address.proposal?.saved === true;
  window.history.replaceState(saved ? window.history.state : null, "", workspaceURL(address));
}

// addressFromReadingEntry restores an Overview on startup. A directly opened
// document instead focuses the section in its URL.
export function addressFromReadingEntry(): WorkspaceAddress {
  const address = addressFromURL(window.location.search);
  const overview = address.kind === "change" && !address.discover &&
    (address.proposal === undefined || isProposalOverview(address.proposal));
  setDocumentReadingReturn(overview ? window.history.state : undefined);
  return readingOverviewAddress(address);
}

// readingOverviewAddress recovers the revision behind a bare Overview entry
// before the workspace can select a later Build or Verdict for that change.
function readingOverviewAddress(address: WorkspaceAddress): WorkspaceAddress {
  if (address.kind !== "change" || address.discover || address.proposal !== undefined) return address;
  const revision = returningOverviewRevision(address.id);
  return revision === undefined ? address : { ...address, proposal: { revision } };
}

// latestFromEarlierProposal opens the latest version from a saved proposal.
// A design tab opens at its default position on the new version.
export function latestFromEarlierProposal(
  address: WorkspaceAddress, selected: SelectedChangeContent | null,
): WorkspaceAddress | undefined {
  if (address.kind !== "change" || address.proposal?.saved !== true ||
      selected?.brief.change_id !== address.id || selected.newerProposal !== undefined ||
      selected.earlierDesign?.request_revision !== address.proposal.revision ||
      selected.earlierDesign.subject_kind !== "proposal") return undefined;
  const latest: WorkspaceAddress = { kind: "change", id: address.id };
  const design = address.proposal.design;
  const revision = selected.card?.proposed_revision?.request_revision ?? selected.card?.request_revision;
  if (design === undefined || isProposalOverview(address.proposal) || revision === undefined) return latest;
  return { ...latest, proposal: { revision, design: { kind: design.kind } } };
}

// choosesDiagramItem reports whether the person chose or cleared an item in the
// diagram they are reading. The first choice also adds the diagram's name to an
// address that opened the default diagram.
function choosesDiagramItem(from: WorkspaceAddress, to: WorkspaceAddress): boolean {
  const [before, after] = [from, to].map((address) => {
    if (address.kind === "project-design") return { subject: "", design: address.design };
    return address.kind === "change" && address.proposal !== undefined
      ? { subject: `${address.id}:${address.proposal.revision}`, design: address.proposal.design } : undefined;
  });
  return before?.design?.kind === "architecture" && after?.design?.kind === "architecture" &&
    before.subject === after.subject && (before.design.selection ?? after.design.selection) !== undefined &&
    (before.design.viewKey === undefined || before.design.viewKey === after.design.viewKey);
}

// createWorkspaceNavigation builds the address-change functions for one
// views page instance from its host bridge.
export function createWorkspaceNavigation(host: WorkspaceNavigationHost) {
  // navigate moves to a new address with a history push entry. It clears
  // the answer handoff and read errors, swaps the selected change content,
  // focuses the stage unless the person is still on the same flow or diagram,
  // and refreshes server state unless the move stays within the already-loaded
  // design or proposal read.
  function navigate(
    next: WorkspaceAddress, content: SelectedChangeContent | null = null,
    { arrival, comparisonRevision, designUpdateReturn }: WorkspaceNavigationOptions = {},
  ) {
    host.clearAnswerHandoff();
    host.setProposalArrival(arrival);
    const address = host.getAddress();
    const currentWalk = address.kind === "change" ? address.proposal?.walk : undefined;
    const nextWalk = next.kind === "change" ? next.proposal?.walk : undefined;
    const inspect = (address.kind === "change" && address.proposal?.design !== undefined) ||
      (next.kind === "change" && next.proposal?.design !== undefined);
    const sameRevision = next.kind === "change" && content?.brief.change_id === next.id && next.proposal !== undefined &&
      (next.proposal.revision === content.design?.revision.request_revision ||
        (next.proposal.design !== undefined && next.proposal.revision === content.earlierDesign?.request_revision));
    const sameDesignRead = (currentWalk !== undefined || nextWalk !== undefined || inspect) && sameRevision;
    const sameMergedRead = address.kind === "project-design" && next.kind === "project-design" && host.getMergedDesign() !== null;
    const sameWalkFlow = sameDesignRead && currentWalk?.kind === "flow" && nextWalk?.kind === "flow" &&
      currentWalk.flowKey === nextWalk.flowKey;
    if (workspaceURL(next) !== workspaceURL(address) || designUpdateReturn !== undefined) {
      const place = documentReadingPlace(workspaceURL(next));
      if (comparisonRevision !== undefined || place !== undefined || designUpdateReturn !== undefined || window.history.state !== null) {
        window.history.replaceState(comparisonRevision === undefined && place === undefined && designUpdateReturn === undefined
          ? null : { comparisonRevision, documentReadingPlace: place, designUpdateReturn }, "");
      }
      window.history.pushState(null, "", workspaceURL(next));
      setDocumentReadingReturn();
    }
    host.setAddress(next);
    if (next.kind !== "project") host.clearMergeNotice();
    // A saved-version link must wait for its own snapshot before displaying a design.
    host.setSelected(next.kind === "change" && next.proposal?.saved === true && !sameRevision ? null : content);
    host.clearNavigationErrors();
    host.clearRequestErrors();
    host.render();
    if (!sameWalkFlow && !choosesDiagramItem(address, next)) host.focusStage();
    if (!sameDesignRead && !sameMergedRead) host.refresh();
  }

  // replaceAddress rewrites the current history entry instead of pushing a
  // new one. Only the Current design landing uses it, when the landing
  // resolves to its first tab with content on arrival. It deliberately
  // carries none of navigate's handoff resets: the landing fires only with
  // a loaded design and no subject error already in place, the merged
  // design views read none of the handoff state, and the next ordinary
  // navigation resets that state as usual. The snapshot is already loaded,
  // so no refresh is needed either.
  function replaceAddress(next: WorkspaceAddress) {
    if (workspaceURL(next) !== workspaceURL(host.getAddress())) {
      window.history.replaceState(null, "", workspaceURL(next));
    }
    host.setAddress(next);
    host.render();
  }

  // onPopState reopens the address the reader went Back or Forward to,
  // clearing the selected content and read errors before refreshing.
  function onPopState() {
    const previous = host.getAddress();
    const state: unknown = window.history.state;
    setDocumentReadingReturn(state);
    const next = readingOverviewAddress(addressFromURL(window.location.search));
    const revision = typeof state === "object" && state !== null && "comparisonRevision" in state
      ? state.comparisonRevision : undefined;
    host.setAddress(next);
    host.setProposalArrival(typeof revision === "string" && previous.kind === "change" &&
      previous.proposal?.saved === true && previous.proposal.design?.kind === "overview" &&
      next.kind === "change" && next.id === previous.id
      ? { kind: "agreement-comparison", changeID: next.id, revision,
        agreedRevision: previous.proposal.revision }
      : undefined);
    host.setSelected(null);
    host.clearNavigationErrors();
    const update = typeof state === "object" && state !== null && "designUpdateReturn" in state
      ? state.designUpdateReturn : undefined;
    const returnToUpdate = next.kind === "change" && typeof update === "object" && update !== null &&
      "changeID" in update && update.changeID === next.id && "updateID" in update && typeof update.updateID === "string"
      ? { changeID: next.id, updateID: update.updateID } : undefined;
    host.resetCompanionSession(returnToUpdate);
    host.clearRequestErrors();
    host.render();
    host.refresh();
  }

  return { navigate, replaceAddress, onPopState };
}
