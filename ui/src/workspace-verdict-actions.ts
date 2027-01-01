// The verdict's merge and Verify again actions: one runs at a time, and each
// follows or reports its answer only on the verdict page that sent it.
import type { VerdictAddress, WorkspaceAddress } from "./domain/journey";
import { replyUnconfirmed } from "./transport";
import type { MergedBranch, Operations, WorkspaceOverview } from "./types";
import type { VerdictRead, WorkspaceRequest } from "./workspace-route";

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
  getVerdict: () => VerdictRead | null;
  getWorkspace: () => WorkspaceOverview | null;
  navigate: (next: WorkspaceAddress) => void;
  // showMerged announces a completed merge on Work.
  showMerged: (notice: MergeNotice) => void;
}

// VerdictReply names the operation whose reply was lost and the saved facts
// that could settle it. The check only reads from Highbay.
type VerdictReply = { before: VerdictAddress; phase: "unconfirmed" | "unreadable" | "missing" } & (
  | { kind: "merge"; changeID: string; runID: string }
  | { kind: "verify"; targetID: string; knownRunIDs: ReadonlySet<string> }
);

export interface VerdictReplyRecovery {
  kind: VerdictReply["kind"];
  phase: VerdictReply["phase"];
  message: string;
  checking: boolean;
  check: () => void;
}

// createVerdictActions owns the verdict actions' shared pending state and the
// failure the page that sent one shows; navigation clears that failure.
export function createVerdictActions(host: VerdictActionsHost) {
  const { request, refresh, render, canAct, getAddress, navigate } = host;
  const state: { pending: boolean; error: string | undefined } = { pending: false, error: undefined };
  let recovery: VerdictReply | undefined;

  function openMerged(landing: MergedBranch) {
    const summary = new Intl.ListFormat("en").format(landing.merged_agreements.map((item) => item.summary));
    host.showMerged({ summary, branch: landing.branch, commit: landing.head_commit, designDocPath: landing.design_doc_path });
    navigate({ kind: "project" });
  }

  // readReply checks the exact merged run or finds a newer saved run for the
  // same target. Unrelated changes and earlier results stay on their own pages.
  async function readReply(attempt: VerdictReply) {
    if (!await refresh() || getAddress() !== attempt.before) return "unreadable";
    const verdict = host.getVerdict();
    if (attempt.kind === "merge") {
      const landing = verdict?.history.merged_branch;
      if (landing?.run_id === attempt.runID && landing.merged_agreements.some((agreement) => agreement.change_id === attempt.changeID)) {
        openMerged(landing);
        return "saved";
      }
      const workspace = host.getWorkspace();
      const merged = workspace?.merged.find((item) => item.change_id === attempt.changeID && item.run_id === attempt.runID);
      if (merged?.landing !== undefined) {
        host.showMerged({ summary: merged.summary, branch: merged.landing.branch, commit: merged.landing.head_commit });
        navigate({ kind: "project" });
        return "saved";
      }
      return verdict === null || merged !== undefined ? "unreadable" : "missing";
    }
    if (verdict === null) return "unreadable";
    const history = verdict.history;
    const runs = history.runs.filter((item) =>
      item.target_id === attempt.targetID && !attempt.knownRunIDs.has(item.run_id));
    if (runs.length === 1) {
      const [run] = runs;
      navigate({ kind: "verdict", id: run.change_id, runID: run.run_id });
      return "saved";
    }
    const hasUnreadableNewRun = history.unreadable_runs.some((item) => !attempt.knownRunIDs.has(item.run_id));
    return runs.length === 0 && !hasUnreadableNewRun ? "missing" : "unreadable";
  }

  async function checkReply() {
    if (state.pending || recovery === undefined || getAddress() !== recovery.before) return;
    state.pending = true;
    render();
    const attempt = recovery;
    try {
      const result = await readReply(attempt);
      if (result !== "saved" && recovery === attempt && getAddress() === attempt.before) attempt.phase = result;
    }
    finally { state.pending = false; render(); }
  }

  function recoveryNotice(): VerdictReplyRecovery | undefined {
    if (recovery === undefined || getAddress() !== recovery.before) return undefined;
    return {
      kind: recovery.kind,
      phase: recovery.phase,
      message: recovery.kind === "merge" ? mergeReplyMessage[recovery.phase] : verificationReplyMessage[recovery.phase],
      checking: state.pending,
      check: () => { void checkReply(); },
    };
  }

  async function merge(
    operation: "approve_and_merge" | "merge_change",
    payload: Operations["merge_change"]["request"],
    before: VerdictAddress,
  ): Promise<"stale" | "settled"> {
    if (state.pending || !canAct() || needsReplyCheck("merge", before)) return "settled";
    state.pending = true;
    state.error = undefined;
    recovery = undefined;
    render();
    const merged = await request(operation, payload);
    const stale = !merged.ok && merged.body?.name === "stale_merge_review";
    if (getAddress() === before && merged.ok) {
      openMerged(merged.result);
    } else if (getAddress() === before && !merged.ok && replyUnconfirmed(merged)) {
      recovery = { kind: "merge", changeID: payload.change_id, runID: payload.run_id, before, phase: "unconfirmed" };
      await readReply(recovery);
    } else if (getAddress() === before && !merged.ok && merged.kind !== "session") {
      await refresh();
      if (getAddress() === before && !stale) state.error = merged.message;
    }
    state.pending = false;
    render();
    return stale ? "stale" : "settled";
  }

  async function checkTargetAgain(targetID: string, before: VerdictAddress) {
    if (state.pending || !canAct() || needsReplyCheck("verify", before)) return;
    const history = host.getVerdict()?.history;
    const knownRunIDs = new Set(history === undefined ? []
      : [...history.runs, ...history.unreadable_runs].map((run) => run.run_id));
    state.pending = true;
    state.error = undefined;
    recovery = undefined;
    render();
    const accepted = await request("verify_build_target", { target_id: targetID });
    if (getAddress() === before && accepted.ok) {
      navigate({ kind: "verdict", id: accepted.result.change_id, runID: accepted.result.run_id });
    } else if (getAddress() === before && !accepted.ok && replyUnconfirmed(accepted)) {
      recovery = { kind: "verify", targetID, knownRunIDs, before, phase: "unconfirmed" };
      await readReply(recovery);
    } else if (getAddress() === before && !accepted.ok && accepted.kind !== "session") {
      state.error = accepted.message;
    }
    state.pending = false;
    render();
  }

  function needsReplyCheck(kind: VerdictReply["kind"], before: VerdictAddress) {
    return recovery?.kind === kind && recovery.before === before && recovery.phase !== "missing";
  }

  function clear() {
    state.error = undefined;
    recovery = undefined;
  }

  return { state, merge, checkTargetAgain, recoveryNotice, clear };
}

const mergeReplyMessage = {
  unconfirmed: "Highbay didn’t get a reply. Check whether this change already merged before trying again.",
  unreadable: "Still couldn’t check whether this change merged.",
  missing: "This change hasn’t merged yet.",
};

const verificationReplyMessage = {
  unconfirmed: "Highbay didn’t get a reply. Verification may already have started.",
  unreadable: "Still couldn’t check whether verification started.",
  missing: "No new verification run found.",
};
