// Baseline check execution, captured check-output reading, isolated baseline
// test repair, and migrate-first legacy cleanup orchestration for Discover.
import type { BaselineOutputState } from "./domain/adoption";
import type { CleanupStoryReportState } from "./domain/migration";
import type { RepairDiffState } from "./domain/test-repair";
import type { Outcome } from "./transport";
import type { WorkspaceRequest } from "./workspace-route";
import type { BaselineTestFailure } from "./types";

export interface AdoptionControllerHost {
  request: WorkspaceRequest;
  refresh: () => Promise<boolean>;
  render: () => void;
  canAct: () => boolean;
  announceStatus: (text: string) => void;
  // closeReference closes the Reference pane, which shares the side place
  // with check output and import files; only one of them is open at a time.
  closeReference: () => void;
}

const defaultOutputTitle = "Baseline check output";

type ActionState<Step> = { pending: Step | null; error: string | null };

function actionState<Step>(): ActionState<Step> {
  return { pending: null, error: null };
}

function emptyOutput(): BaselineOutputState {
  return {
    open: false,
    title: defaultOutputTitle,
    opID: null,
    loading: false,
    text: "",
    nextCursor: undefined,
    capturedBytes: 0,
    droppedBytes: 0,
    error: null,
    fromFailure: false,
  };
}

function emptyDiff(): RepairDiffState {
  return {
    open: false,
    kind: "repair",
    subjectID: null,
    candidateCommit: null,
    loading: false,
    text: "",
    nextCursor: undefined,
    error: null,
    staleCandidate: false,
  };
}

function emptyStoryReport(): CleanupStoryReportState {
  return {
    open: false,
    runID: null,
    loading: false,
    run: null,
    error: null,
  };
}

export function createAdoptionController(host: AdoptionControllerHost) {
  let diffSeq = 0;
  let outputSeq = 0;
  let reportSeq = 0;
  let sourceRead: AbortController | undefined;
  const state = {
    baseline: actionState<"start">(),
    repair: actionState<"start" | "approve" | "discard">(),
    confirmedRepairKey: null as string | null,
    cleanup: actionState<"start" | "skip" | "approve" | "discard">(),
    confirmedCleanupKey: null as string | null,
    output: emptyOutput(),
    // importFile is the service import file open beside the review. It and
    // output share the one evidence place: opening either closes the other.
    importFile: null as { opID: string; path: string } | null,
    diff: emptyDiff(),
    storyReport: emptyStoryReport(),
  };

  function resetSession() {
    diffSeq += 1;
    outputSeq += 1;
    reportSeq += 1;
    sourceRead?.abort();
    state.baseline = actionState();
    state.repair = actionState();
    state.confirmedRepairKey = null;
    state.cleanup = actionState();
    state.confirmedCleanupKey = null;
    state.output = emptyOutput();
    state.importFile = null;
    state.diff = emptyDiff();
    state.storyReport = emptyStoryReport();
  }

  function closeOutput() {
    outputSeq += 1;
    sourceRead?.abort();
    state.output = emptyOutput();
    host.render();
  }

  function closeRepairDiff() {
    diffSeq += 1;
    state.diff = emptyDiff();
    host.render();
  }

  function closeCleanupStoryReport() {
    reportSeq += 1;
    state.storyReport = emptyStoryReport();
    host.render();
  }

  // A write may have succeeded even when its reply was lost. Read the saved
  // workspace before allowing another action, without repeating the write.
  // Replacing action state on sign-in makes old requests stop at either await.
  async function runAction<Result, Group extends "baseline" | "repair" | "cleanup">(
    group: Group,
    step: NonNullable<(typeof state)[Group]["pending"]>,
    request: () => Promise<Outcome<Result>>,
    accept: (result: Result) => string,
  ) {
    const action: ActionState<typeof step> = state[group];
    if (action.pending !== null || !host.canAct()) return;
    action.pending = step;
    action.error = null;
    host.render();
    const result = await request();
    if (state[group] !== action) return;
    if (result.ok) host.announceStatus(accept(result.result));
    await host.refresh();
    if (state[group] !== action) return;
    action.pending = null;
    if (!result.ok) action.error = result.message;
    host.render();
  }

  function runBaseline(commit: string) {
    return runAction("baseline", "start", () => host.request("run_baseline_check", { commit }),
      () => "Baseline check started.");
  }

  async function readOutputPage(opID: string, title: string, cursor: string | undefined, append: boolean) {
    if (!host.canAct()) return;
    const seq = ++outputSeq;
    state.output = {
      ...state.output,
      open: true,
      title,
      opID,
      loading: true,
      error: null,
      text: append ? state.output.text : "",
      nextCursor: append ? state.output.nextCursor : undefined,
      capturedBytes: append ? state.output.capturedBytes : 0,
      droppedBytes: append ? state.output.droppedBytes : 0,
      fromFailure: append ? state.output.fromFailure : cursor !== undefined,
    };
    host.render();
    const result = await host.request("read_check_output", cursor === undefined ? { op_id: opID } : { cursor });
    if (seq !== outputSeq || state.output.opID !== opID || !state.output.open) return;
    if (!result.ok) {
      state.output = { ...state.output, loading: false, error: result.message };
      host.render();
      return;
    }
    state.output = {
      ...state.output,
      loading: false,
      text: append ? state.output.text + result.result.text : result.result.text,
      nextCursor: result.result.next_cursor,
      capturedBytes: result.result.captured_bytes,
      droppedBytes: result.result.dropped_bytes,
      error: null,
    };
    host.render();
  }

  function openOutput(opID: string, title = defaultOutputTitle) {
    if (!host.canAct()) return;
    closeEvidence();
    host.closeReference();
    void readOutputPage(opID, title, undefined, false);
  }

  async function loadBaselineFailures() {
    const { opID, failures } = state.output;
    if (!host.canAct() || opID === null || failures === undefined || failures.loading) return;
    const cursor = failures.page?.next_cursor;
    failures.loading = true;
    failures.error = null;
    host.render();
    const result = await host.request("get_baseline_test_failures", cursor === undefined
      ? { op_id: opID }
      : { op_id: opID, cursor });
    if (state.output.failures !== failures) return;
    failures.loading = false;
    if (result.ok) {
      failures.page = {
        ...result.result,
        failures: [...(failures.page?.failures ?? []), ...result.result.failures],
      };
    } else {
      failures.error = result.message;
    }
    host.render();
  }

  // Open the saved check and load its failure index independently of the log.
  function openBaselineOutput(opID: string, title: string) {
    if (!host.canAct()) return;
    closeEvidence();
    state.output.failures = { page: null, loading: false, error: null };
    host.closeReference();
    void readOutputPage(opID, title, undefined, false);
    void loadBaselineFailures();
  }

  function readOutputFromFailure(cursor: string) {
    const { opID, title } = state.output;
    if (opID !== null) void readOutputPage(opID, title, cursor, false);
  }

  function readFullOutput() {
    const { opID, title } = state.output;
    if (opID !== null) void readOutputPage(opID, title, undefined, false);
  }

  // openImportFile shows one file a check's service import findings name in
  // the evidence place, replacing any open check output.
  function openImportFile(opID: string, path: string) {
    closeEvidence();
    state.importFile = { opID, path };
    host.closeReference();
    host.render();
  }

  function closeImportFile() {
    state.importFile = null;
    host.render();
  }

  // followAddress closes an import file when the workspace moves to another
  // address: the file belongs to the review it was opened beside.
  function followAddress(from: string, to: string) {
    if (from !== to) state.importFile = null;
  }

  // closeEvidence empties the side place before another pane takes it.
  function closeEvidence() {
    outputSeq += 1;
    sourceRead?.abort();
    state.output = emptyOutput();
    state.importFile = null;
  }

  // Read source for a recorded test without moving the saved output cursor.
  async function viewBaselineSource(failure: Pick<BaselineTestFailure, "package" | "test">) {
    const opID = state.output.opID;
    if (!host.canAct() || opID === null) return;
    sourceRead?.abort();
    const controller = new AbortController();
    sourceRead = controller;
    const selected = { package: failure.package, test: failure.test };
    state.output.source = { ...selected, state: "loading" };
    host.render();
    const read = await host.request("get_baseline_test_source", { op_id: opID, ...selected }, controller.signal);
    if (controller.signal.aborted) return;
    sourceRead = undefined;
    state.output.source = read.ok
      ? { ...selected, state: "ready", result: read.result }
      : { ...selected, state: "unavailable", message: read.message };
    host.render();
  }

  function returnToBaselineOutput() {
    sourceRead?.abort();
    sourceRead = undefined;
    delete state.output.source;
    host.render();
  }

  function loadMoreOutput() {
    if (state.output.loading || state.output.opID === null || state.output.nextCursor === undefined) return;
    void readOutputPage(state.output.opID, state.output.title, state.output.nextCursor, true);
  }

  function startTestRepair(commit: string) {
    return runAction("repair", "start", () => host.request("start_test_repair", { commit }),
      (repair) => repair.reason.type === "failed_baseline" ? "Baseline test repair started." : "Preparing an update.");
  }

  function approveTestRepair(repairID: string, candidateCommit: string) {
    return runAction("repair", "approve", () => host.request("approve_test_repair", {
      repair_id: repairID, candidate_commit: candidateCommit,
    }), (repair) => {
      clearCandidateReview("repair", repairID);
      return repair.reason.type === "failed_baseline" ? "Baseline test repair merged." : "Update applied.";
    });
  }

  function discardTestRepair(repairID: string) {
    return runAction("repair", "discard", () => host.request("discard_test_repair", { repair_id: repairID }), (repair) => {
      clearCandidateReview("repair", repairID);
      return repair.reason.type === "failed_baseline" ? "Baseline test repair discarded." : "Update discarded.";
    });
  }

  function setRepairConfirmed(key: string, checked: boolean) {
    state.confirmedRepairKey = checked ? key : null;
    host.render();
  }

  function startLegacyCleanup(featureChangeID: string) {
    return runAction("cleanup", "start", () => host.request("start_legacy_cleanup", { feature_change_id: featureChangeID }),
      () => "Legacy cleanup started.");
  }

  function skipLegacyCleanup(featureChangeID: string) {
    return runAction("cleanup", "skip", () => host.request("skip_legacy_cleanup", { feature_change_id: featureChangeID }),
      () => "Kept legacy code. Your saved feature is ready to start.");
  }

  function approveLegacyCleanup(cleanupID: string, candidateCommit: string) {
    return runAction("cleanup", "approve", () => host.request("approve_legacy_cleanup", {
      cleanup_id: cleanupID, candidate_commit: candidateCommit,
    }), () => {
      clearCandidateReview("cleanup", cleanupID);
      return "Legacy cleanup applied.";
    });
  }

  function discardLegacyCleanup(cleanupID: string) {
    return runAction("cleanup", "discard", () => host.request("discard_legacy_cleanup", { cleanup_id: cleanupID }), () => {
      clearCandidateReview("cleanup", cleanupID);
      return "Legacy cleanup discarded.";
    });
  }

  function clearCandidateReview(kind: "repair" | "cleanup", subjectID: string) {
    if (kind === "repair") state.confirmedRepairKey = null;
    else state.confirmedCleanupKey = null;
    if (state.diff.kind === kind && state.diff.subjectID === subjectID) {
      diffSeq += 1;
      state.diff = emptyDiff();
    }
  }

  function setCleanupConfirmed(key: string, checked: boolean) {
    state.confirmedCleanupKey = checked ? key : null;
    host.render();
  }

  async function openCleanupStoryReport(runID: string) {
    if (!host.canAct()) return;
    const seq = ++reportSeq;
    state.storyReport = { open: true, runID, loading: true, run: null, error: null };
    host.render();
    const result = await host.request("get_verification", { run_id: runID });
    if (seq !== reportSeq || state.storyReport.runID !== runID || !state.storyReport.open) return;
    if (!result.ok) {
      state.storyReport = { open: true, runID, loading: false, run: null, error: result.message };
      host.render();
      return;
    }
    state.storyReport = { open: true, runID, loading: false, run: result.result, error: null };
    host.render();
  }

  async function readCandidateDiffPage(
    kind: "repair" | "cleanup",
    subjectID: string,
    cursor: string | undefined,
    append: boolean,
  ) {
    if (!host.canAct()) return;
    const seq = ++diffSeq;
    state.diff = {
      ...state.diff,
      open: true,
      kind,
      subjectID,
      candidateCommit: append ? state.diff.candidateCommit : null,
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
      const stale = append && result.status === 422;
      state.diff = {
        ...state.diff,
        loading: false,
        text: stale ? "" : state.diff.text,
        nextCursor: stale ? undefined : state.diff.nextCursor,
        staleCandidate: stale,
        error: result.message,
      };
      host.render();
      if (stale) void host.refresh();
      return;
    }
    state.diff = {
      open: true,
      kind,
      subjectID,
      candidateCommit: result.result.candidate_commit,
      loading: false,
      text: append ? state.diff.text + result.result.text : result.result.text,
      nextCursor: result.result.next_cursor,
      error: null,
      staleCandidate: false,
    };
    host.render();
  }

  function openRepairDiff(repairID: string) {
    void readCandidateDiffPage("repair", repairID, undefined, false);
  }

  function openCleanupDiff(cleanupID: string) {
    void readCandidateDiffPage("cleanup", cleanupID, undefined, false);
  }

  function loadMoreRepairDiff() {
    if (state.diff.loading || state.diff.subjectID === null || state.diff.nextCursor === undefined) return;
    void readCandidateDiffPage(state.diff.kind, state.diff.subjectID, state.diff.nextCursor, true);
  }

  function reloadRepairDiff() {
    if (state.diff.subjectID === null) return;
    void readCandidateDiffPage(state.diff.kind, state.diff.subjectID, undefined, false);
  }

  return {
    state,
    resetSession,
    closeOutput,
    openImportFile,
    closeImportFile,
    closeEvidence,
    followAddress,
    runBaseline,
    openOutput,
    openBaselineOutput,
    loadBaselineFailures,
    readOutputFromFailure,
    readFullOutput,
    viewBaselineSource,
    returnToBaselineOutput,
    loadMoreOutput,
    startTestRepair,
    approveTestRepair,
    discardTestRepair,
    setRepairConfirmed,
    startLegacyCleanup,
    skipLegacyCleanup,
    approveLegacyCleanup,
    discardLegacyCleanup,
    setCleanupConfirmed,
    openCleanupStoryReport,
    closeCleanupStoryReport,
    openRepairDiff,
    openCleanupDiff,
    loadMoreRepairDiff,
    reloadRepairDiff,
    closeRepairDiff,
  };
}

export type AdoptionController = ReturnType<typeof createAdoptionController>;
