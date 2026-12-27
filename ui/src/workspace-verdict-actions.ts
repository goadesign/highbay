// The verdict's merge and Verify again actions: one runs at a time, and each
// follows or reports its answer only on the verdict page that sent it.
import type { VerdictAddress, WorkspaceAddress } from "./domain/journey";
import type { Operations } from "./types";
import type { WorkspaceRequest } from "./workspace-route";

// MergeNotice is what Work shows after a merge: the merged requests, and the
// branch, commit and design document the merge wrote.
export type MergeNotice = { summary: string; branch: string; commit: string; designDocPath?: string };

// VerdictActionsHost is what the actions need from the page: its requests,
// refresh and render, whether the owner can act now, the address shown, the
// navigation, and where a completed merge is announced.
export interface VerdictActionsHost {
  request: WorkspaceRequest;
  refresh: () => Promise<boolean>;
  render: () => void;
  canAct: () => boolean;
  getAddress: () => WorkspaceAddress;
  navigate: (next: WorkspaceAddress) => void;
  // showMerged announces a completed merge on Work.
  showMerged: (notice: MergeNotice) => void;
}

// createVerdictActions owns the verdict actions' shared pending state and the
// failure the page that sent one shows; navigation clears that failure.
export function createVerdictActions(host: VerdictActionsHost) {
  const { request, refresh, render, canAct, getAddress, navigate } = host;
  const state: { pending: boolean; error: string | undefined } = { pending: false, error: undefined };

  async function merge(
    operation: "approve_and_merge" | "merge_change",
    payload: Operations["merge_change"]["request"],
    before: VerdictAddress,
  ): Promise<"stale" | "settled"> {
    if (state.pending || !canAct()) return "settled";
    state.pending = true;
    state.error = undefined;
    render();
    const merged = await request(operation, payload);
    const stale = !merged.ok && merged.body?.name === "stale_merge_review";
    if (getAddress() === before && merged.ok) {
      const agreements = merged.result.merged_agreements;
      const summary = new Intl.ListFormat("en").format(agreements.map((item) => item.summary));
      host.showMerged({
        summary,
        branch: merged.result.branch,
        commit: merged.result.head_commit,
        designDocPath: merged.result.design_doc_path,
      });
      navigate({ kind: "project" });
    } else if (getAddress() === before && !merged.ok && merged.kind !== "session") {
      await refresh();
      if (getAddress() === before && !stale) state.error = merged.message;
    }
    state.pending = false;
    render();
    return stale ? "stale" : "settled";
  }

  async function checkTargetAgain(targetID: string, before: VerdictAddress) {
    if (state.pending || !canAct()) return;
    state.pending = true;
    state.error = undefined;
    render();
    const accepted = await request("verify_build_target", { target_id: targetID });
    if (getAddress() === before && accepted.ok) {
      navigate({ kind: "verdict", id: accepted.result.change_id, runID: accepted.result.run_id });
    } else if (getAddress() === before && !accepted.ok && accepted.kind !== "session") {
      state.error = accepted.message;
    }
    state.pending = false;
    render();
  }

  return { state, merge, checkTargetAgain };
}
