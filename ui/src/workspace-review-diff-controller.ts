// Read and restore the saved diff for the exact check that owns a repository review.
import {
  checkedSourceRead, reviewReadFailure, type RepairDiffState, type ReviewedFile, type ReviewDiffProblem,
} from "./domain/test-repair";
import type { Failure, Outcome } from "./transport";
import type { LegacyCleanup, Operations, TestRepair } from "./types";
import type { WorkspaceRequest } from "./workspace-route";

interface ReviewDiffHost {
  request: WorkspaceRequest;
  refresh: () => Promise<boolean>;
  render: () => void;
  canAct: () => boolean;
  canRestore: (kind: DiffKind) => boolean;
  acceptRestore: (kind: DiffKind) => void;
  announceStatus: (text: string) => void;
  getCheckedReviews: () => { repair: TestRepair | undefined; cleanup: LegacyCleanup | undefined };
}

function emptyDiff(): RepairDiffState {
  return {
    open: false,
    kind: "repair",
    subjectID: null,
    candidateCommit: null,
    checkOpID: null,
    moduleDirectory: null,
    files: [],
    source: null,
    loading: false,
    text: "",
    nextCursor: undefined,
    error: null,
    staleCandidate: false,
  };
}

// candidateDiffVersion identifies the checked patch and the files it can
// open. A missing artifact does not change the identity of the check.
function candidateDiffVersion(
  kind: RepairDiffState["kind"], subjectID: string,
  repair: TestRepair | undefined, cleanup: LegacyCleanup | undefined,
): { commit: string; baseCommit: string; checkOpID: string; available: boolean; settled: boolean; files: () => ReviewedFile[] } | undefined {
  if (kind === "repair" && repair?.repair_id === subjectID && repair.candidate !== undefined &&
      repair.state !== "discarding" && repair.state !== "discarded") {
    const { candidate, base_commit: baseCommit } = repair;
    return {
      commit: candidate.commit, baseCommit, checkOpID: candidate.candidate_check.op_id, available: repair.diff_available,
      settled: repair.state === "ready_for_approval" || repair.state === "merged",
      files: () => candidate.changed_files.map((file) => {
        const deleted = file.change === "deleted";
        return { path: file.path, deleted, commit: deleted ? baseCommit : candidate.commit, change: file.change };
      }),
    };
  }
  if (kind === "cleanup" && cleanup?.cleanup_id === subjectID && cleanup.candidate !== undefined &&
      cleanup.state !== "discarding" && cleanup.state !== "discarded") {
    const { candidate, base_commit: baseCommit } = cleanup;
    return {
      commit: candidate.commit, baseCommit, checkOpID: candidate.module_check.op_id, available: cleanup.diff_available,
      settled: cleanup.state === "ready_for_approval" || cleanup.state === "merged",
      files: () => candidate.retired_files.map((path) => ({ path, deleted: true, commit: baseCommit, change: "deleted" })),
    };
  }
  return undefined;
}

type DiffKind = RepairDiffState["kind"];
type RestoreDiffRequest = Operations["recover_repository_diff"]["request"];

// DiffRecovery keeps the exact check's last recovery outcome after the owner
// closes the diff or the workspace refreshes.
interface DiffRecovery {
  request: RestoreDiffRequest;
  message: string;
  state: "missing" | "restoring" | "restore_unconfirmed" | "read_confirmed" | "unprocessable";
}

function sameCheckedDiff(
  current: ReturnType<typeof candidateDiffVersion>, commit: string | null, checkOpID: string | null,
) {
  return current !== undefined && current.commit === commit && current.checkOpID === checkOpID;
}

function checkedDiffRequest(kind: DiffKind, subjectID: string, commit: string, checkOpID: string): RestoreDiffRequest {
  return { review: { type: kind, value: subjectID }, candidate_commit: commit, check_op_id: checkOpID };
}

function serverDeclaresUnavailable(result: Failure): boolean {
  return result.status === 503 && result.body !== undefined && "name" in result.body &&
    result.body.name === "unavailable";
}

export function createReviewDiffController(host: ReviewDiffHost) {
  let diffSeq = 0;
  const diffRecoveries: Partial<Record<DiffKind, DiffRecovery>> = {};
  const state = { diff: emptyDiff() };

  function resetSession() {
    clearRepairDiff();
    delete diffRecoveries.repair;
    delete diffRecoveries.cleanup;
  }

  function clearCandidateReview(kind: DiffKind, subjectID: string) {
    if (diffRecoveries[kind]?.request.review.value === subjectID) delete diffRecoveries[kind];
    if (state.diff.kind === kind && state.diff.subjectID === subjectID) clearRepairDiff();
  }

  function reconcileWorkspace(repair: TestRepair | undefined, cleanup: LegacyCleanup | undefined) {
    for (const kind of ["repair", "cleanup"] as const) {
      const refusal = diffRecoveries[kind];
      if (refusal === undefined) continue;
      const { review, candidate_commit, check_op_id } = refusal.request;
      const current = candidateDiffVersion(kind, review.value, repair, cleanup);
      if (!sameCheckedDiff(current, candidate_commit, check_op_id) ||
          (refusal.state === "read_confirmed" && current?.available)) {
        delete diffRecoveries[kind];
      }
    }
    const diff = state.diff;
    if (diff.subjectID !== null && !diff.staleCandidate) {
      const current = candidateDiffVersion(diff.kind, diff.subjectID, repair, cleanup);
      if (!sameCheckedDiff(current, diff.candidateCommit, diff.checkOpID)) clearStaleDiff();
    }
  }

  function closeRepairDiff() {
    clearRepairDiff();
    host.render();
  }

  function clearRepairDiff() {
    diffSeq += 1;
    state.diff = emptyDiff();
  }

  // clearStaleDiff removes every page and prevents an earlier read from
  // restoring it. Keep the dialog open so the owner has a way to recover.
  function clearStaleDiff() {
    diffSeq += 1;
    state.diff = {
      ...state.diff, loading: false, text: "", nextCursor: undefined, error: null, staleCandidate: true, source: null,
    };
  }

  function canOpenCandidateDiff(kind: RepairDiffState["kind"], subjectID: string, commit?: string) {
    const current = currentCandidateDiff(kind, subjectID);
    if (current === undefined || (commit !== undefined && current.commit !== commit)) return false;
    const recovery = matchingDiffRecovery(kind, subjectID, current);
    return recovery === undefined ? current.available : recovery.state === "read_confirmed";
  }

  function currentCandidateDiff(kind: DiffKind, subjectID: string) {
    const { repair, cleanup } = host.getCheckedReviews();
    return candidateDiffVersion(kind, subjectID, repair, cleanup);
  }

  function matchingDiffRecovery(kind: DiffKind, subjectID: string, current: ReturnType<typeof candidateDiffVersion>) {
    const recovery = diffRecoveries[kind];
    if (recovery?.request.review.value === subjectID &&
        sameCheckedDiff(current, recovery.request.candidate_commit, recovery.request.check_op_id)) return recovery;
    return undefined;
  }

  function candidateDiffProblem(kind: DiffKind, subjectID: string): ReviewDiffProblem | undefined {
    const current = currentCandidateDiff(kind, subjectID);
    if (current === undefined) return undefined;
    const refusal = matchingDiffRecovery(kind, subjectID, current);
    if (refusal !== undefined) {
      if (refusal.state === "read_confirmed") return undefined;
      return {
        message: refusal.message,
        action: refusal.state === "restoring" ? "restoring"
          : refusal.state === "restore_unconfirmed" ? "read"
          : refusal.state === "unprocessable" ? "files"
          : current.settled ? "restore" : "refresh",
      };
    }
    if (current.settled && !current.available) {
      return { message: "The saved diff is unavailable. Restore it from the checked commits without rerunning checks.", action: "restore" };
    }
    return undefined;
  }

  function showDiffProblem(diff: RepairDiffState) {
    diffSeq += 1;
    state.diff = {
      ...diff, loading: false, text: "", nextCursor: undefined, source: null, moduleDirectory: null, error: null,
    };
  }

  // A 503 from an approval can have several causes. Read the saved patch
  // through its own operation before offering to restore it.
  function readAfterUnavailableApproval(kind: DiffKind, subjectID: string, candidateCommit: string, checkOpID: string) {
    const seq = diffSeq;
    return async (result: Outcome<unknown> | undefined) => {
      if (result?.ok !== false || result.status !== 503 || seq !== diffSeq ||
          !sameCheckedDiff(currentCandidateDiff(kind, subjectID), candidateCommit, checkOpID)) return;
      await readCandidateDiffPage(kind, subjectID, undefined, false);
    };
  }

  // Restore exactly the check the owner saw, then read from page one. Neither
  // an older cursor nor a replacement check can receive this write's reply.
  async function restoreCandidateDiff(
    kind: DiffKind, subjectID: string, candidateCommit: string | null, checkOpID: string | null,
  ) {
    if (!host.canAct() || !host.canRestore(kind)) return;
    const current = currentCandidateDiff(kind, subjectID);
    const problem = candidateDiffProblem(kind, subjectID);
    if (!current?.settled || problem?.action !== "restore" || !sameCheckedDiff(current, candidateCommit, checkOpID)) return;
    const request = checkedDiffRequest(kind, subjectID, current.commit, current.checkOpID);
    const pending: DiffRecovery = { request, message: problem.message, state: "restoring" };
    diffRecoveries[kind] = pending;
    const seq = ++diffSeq;
    state.diff = {
      ...emptyDiff(), open: true, kind, subjectID, candidateCommit: current.commit,
      checkOpID: current.checkOpID, files: current.files(),
      opener: state.diff.kind === kind && state.diff.subjectID === subjectID ? state.diff.opener : undefined,
    };
    host.render();
    const result = await host.request("recover_repository_diff", request);
    if (diffRecoveries[kind] !== pending) return;
    await host.refresh();
    if (diffRecoveries[kind] !== pending) return;
    if (!sameCheckedDiff(currentCandidateDiff(kind, subjectID), current.commit, current.checkOpID)) {
      delete diffRecoveries[kind];
      if (seq === diffSeq) clearStaleDiff();
      host.render();
      return;
    }
    if (!result.ok) {
      const replyLost = result.kind === "network" || result.kind === "aborted" ||
        (result.status >= 500 && !serverDeclaresUnavailable(result));
      diffRecoveries[kind] = replyLost
        ? { request, state: "restore_unconfirmed", message: "Highbay couldn’t confirm whether the restore finished. Check whether the diff is ready." }
        : { request, state: result.status === 422 ? "unprocessable" : "missing", message: result.message };
      host.render();
      return;
    }
    delete diffRecoveries[kind];
    host.acceptRestore(kind);
    host.announceStatus("Saved diff restored.");
    if (seq === diffSeq) {
      if (host.canAct()) {
        await readCandidateDiffPage(kind, subjectID, undefined, false);
        return;
      }
      state.diff = { ...state.diff, error: { message: "Reconnect to read the restored diff.", retryable: true } };
    }
    host.render();
  }

  function refreshDiffReview() {
    void host.refresh();
  }

  // A lost reply cannot tell us whether the restore published. Read that same
  // check's first page before letting the owner attempt the write again.
  function readRestoredDiff(kind: DiffKind, subjectID: string, candidateCommit: string | null, checkOpID: string | null) {
    if (candidateDiffProblem(kind, subjectID)?.action !== "read" ||
        !sameCheckedDiff(currentCandidateDiff(kind, subjectID), candidateCommit, checkOpID)) return;
    void readCandidateDiffPage(kind, subjectID, undefined, false);
  }

  async function readCandidateDiffPage(
    kind: "repair" | "cleanup",
    subjectID: string,
    cursor: string | undefined,
    append: boolean,
  ) {
    if (!host.canAct()) return;
    const current = currentCandidateDiff(kind, subjectID);
    if (current === undefined || append && (current.commit !== state.diff.candidateCommit ||
        current.checkOpID !== state.diff.checkOpID)) return;
    const seq = ++diffSeq;
    state.diff = {
      ...state.diff,
      open: true,
      kind,
      subjectID,
      candidateCommit: current.commit,
      checkOpID: current.checkOpID,
      moduleDirectory: append ? state.diff.moduleDirectory : null,
      files: append ? state.diff.files : current.files(),
      source: null,
      loading: true,
      error: null,
      staleCandidate: false,
      text: append ? state.diff.text : "",
      nextCursor: append ? state.diff.nextCursor : undefined,
    };
    host.render();
    const result = kind === "cleanup"
      ? await host.request(
        "get_legacy_cleanup_diff",
        cursor === undefined ? { cleanup_id: subjectID } : { cleanup_id: subjectID, cursor },
      )
      : await host.request(
        "get_test_repair_diff",
        cursor === undefined ? { repair_id: subjectID } : { repair_id: subjectID, cursor },
      );
    if (seq !== diffSeq || state.diff.kind !== kind || state.diff.subjectID !== subjectID || !state.diff.open) return;
    if (!result.ok) {
      if (serverDeclaresUnavailable(result)) {
        diffRecoveries[kind] = {
          request: checkedDiffRequest(kind, subjectID, current.commit, current.checkOpID),
          message: `${result.message} Restore it from the checked commits without rerunning checks.`, state: "missing",
        };
        showDiffProblem(state.diff);
        void host.refresh();
      } else if (result.status === 404 || result.status === 409 || (append && result.status === 422)) {
        clearStaleDiff();
        void host.refresh();
      } else {
        const failure = reviewReadFailure(result);
        state.diff = {
          ...state.diff, loading: false,
          error: result.kind === "server" && result.body === undefined && result.status >= 500
            ? { ...failure, message: "Highbay couldn’t load the saved diff.", details: `HTTP ${result.status}` }
            : failure,
        };
      }
      host.render();
      return;
    }
    if (current.commit !== result.result.candidate_commit || current.checkOpID !== result.result.check_op_id) {
      clearStaleDiff();
      host.render();
      void host.refresh();
      return;
    }
    const previous = diffRecoveries[kind];
    if (previous?.state === "restore_unconfirmed") {
      // A verified read can arrive before the overview catches up. Keep the
      // confirmation until the overview also reports the file available.
      if (currentCandidateDiff(kind, subjectID)?.available === false) {
        diffRecoveries[kind] = { ...previous, state: "read_confirmed" };
        void host.refresh();
      } else {
        delete diffRecoveries[kind];
      }
      host.acceptRestore(kind);
      host.announceStatus("Saved diff is available.");
    } else if (previous?.state === "missing" || previous?.state === "unprocessable") {
      delete diffRecoveries[kind];
    }
    state.diff = {
      ...state.diff,
      moduleDirectory: result.result.module_directory,
      loading: false,
      text: append ? state.diff.text + result.result.text : result.result.text,
      nextCursor: result.result.next_cursor,
    };
    host.render();
  }

  // openDiffFile reads one of the patch's files at the patch's own commit and
  // shows it in place of the patch. The reply lands only while the sheet still
  // shows the read this call opened: Back, a newer selection, and a replacing
  // check, even of the same commit, each replace or clear the open file, so
  // their earlier reply is dropped. A refusal because the candidate moved
  // makes the whole sheet stale.
  async function openDiffFile(path: string) {
    const diff = state.diff;
    const file = diff.files.find((candidate) => candidate.path === path);
    const { kind, subjectID, candidateCommit } = diff;
    if (!host.canAct() || !diff.open || diff.staleCandidate || file === undefined ||
        subjectID === null || candidateCommit === null) return;
    const opened: NonNullable<RepairDiffState["source"]> = { file, read: { status: "loading" } };
    state.diff = { ...diff, source: opened };
    host.render();
    const result = kind === "cleanup"
      ? await host.request("get_legacy_cleanup_file_source",
        { cleanup_id: subjectID, candidate_commit: candidateCommit, path })
      : await host.request("get_test_repair_file_source",
        { repair_id: subjectID, candidate_commit: candidateCommit, path });
    if (state.diff.source !== opened) return;
    if (!result.ok && (result.status === 404 || result.status === 409)) {
      clearStaleDiff();
      host.render();
      void host.refresh();
      return;
    }
    state.diff = { ...state.diff, source: { file, read: checkedSourceRead(result) } };
    host.render();
  }

  // closeDiffFile returns the sheet to the patch; a read still in flight
  // finds no open file and is dropped.
  function closeDiffFile() {
    state.diff = { ...state.diff, source: null };
    host.render();
  }

  function openRepairDiff(repairID: string, opener?: HTMLElement) {
    openCandidateDiff("repair", repairID, opener);
  }

  function openCleanupDiff(cleanupID: string, opener?: HTMLElement) {
    openCandidateDiff("cleanup", cleanupID, opener);
  }

  function openCandidateDiff(kind: DiffKind, subjectID: string, opener?: HTMLElement) {
    if (!host.canAct()) return;
    const current = currentCandidateDiff(kind, subjectID);
    if (current === undefined) return;
    if (candidateDiffProblem(kind, subjectID) === undefined) {
      state.diff = { ...emptyDiff(), opener };
      void readCandidateDiffPage(kind, subjectID, undefined, false);
      return;
    }
    showDiffProblem({
      ...emptyDiff(), open: true, kind, subjectID, candidateCommit: current.commit,
      checkOpID: current.checkOpID, files: current.files(), opener,
    });
    host.render();
  }

  function loadMoreRepairDiff() {
    if (state.diff.loading || state.diff.subjectID === null || state.diff.nextCursor === undefined) return;
    void readCandidateDiffPage(state.diff.kind, state.diff.subjectID, state.diff.nextCursor, true);
  }

  function reloadRepairDiff() {
    if (state.diff.subjectID === null) return;
    openCandidateDiff(state.diff.kind, state.diff.subjectID, state.diff.opener);
  }

  // retryRepairDiff repeats the refused page with its original cursor.
  function retryRepairDiff() {
    const diff = state.diff;
    if (diff.loading || diff.error === null || diff.subjectID === null) return;
    if (!diff.error.retryable) return;
    const current = currentCandidateDiff(diff.kind, diff.subjectID);
    if (!sameCheckedDiff(current, diff.candidateCommit, diff.checkOpID)) {
      clearStaleDiff();
      host.render();
      return;
    }
    void readCandidateDiffPage(diff.kind, diff.subjectID, diff.nextCursor, diff.nextCursor !== undefined);
  }

  return {
    get diff() { return state.diff; },
    resetSession,
    clearRepairDiff,
    clearCandidateReview,
    reconcileWorkspace,
    readAfterUnavailableApproval,
    openRepairDiff,
    openDiffFile,
    closeDiffFile,
    openCleanupDiff,
    currentCandidateDiff,
    canOpenCandidateDiff,
    candidateDiffProblem,
    restoreCandidateDiff,
    readRestoredDiff,
    refreshDiffReview,
    loadMoreRepairDiff,
    reloadRepairDiff,
    retryRepairDiff,
    closeRepairDiff,
  };
}
