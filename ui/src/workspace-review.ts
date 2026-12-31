// This module keeps an open Independent review with the proposal it describes.
import type { WorkspaceAddress } from "./domain/journey";
import type { ChangeRevision } from "./types";
import type { SelectedChangeContent } from "./workspace-route";

// createReviewOpenState remembers a change and revision only while its review
// is open. The same proposal keeps its pane across Design tabs. A new loaded
// revision or navigation away closes it, so returning cannot reopen it.
export function createReviewOpenState(onChange: () => void) {
  let opened: ChangeRevision | undefined;
  // onCloseReview closes only the named change and revision idempotently so
  // a stale render can neither reopen a closed pane nor close a newer revision.
  const onCloseReview = (changeID: string, targetRevision: string) => {
    if (opened === undefined || opened.change_id !== changeID || opened.request_revision !== targetRevision) return;
    opened = undefined;
    onChange();
  };
  return {
    forSelection(address: WorkspaceAddress, selected: SelectedChangeContent | null, showBuild: boolean) {
      const change = !showBuild && address.kind === "change" && !address.discover ? address : undefined;
      const loaded = change !== undefined && selected?.brief.change_id === change.id
        ? selected.design?.snapshot.request_revision ?? selected.earlierDesign?.request_revision : undefined;
      // A named revision can establish a departure while its snapshot is loading.
      const revision = loaded ?? change?.proposal?.revision;
      if (opened !== undefined && (change?.id !== opened.change_id ||
          (revision !== undefined && revision !== opened.request_revision))) {
        opened = undefined;
      }
      return {
        reviewOpen: opened !== undefined,
        onToggleReview: () => {
          if (change === undefined || loaded === undefined) return;
          opened = opened === undefined ? { change_id: change.id, request_revision: loaded } : undefined;
          onChange();
        },
        onCloseReview,
      };
    },
  };
}
