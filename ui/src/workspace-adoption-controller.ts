// Baseline check execution, captured check-output reading, isolated baseline
// test repair, and migrate-first legacy cleanup orchestration for Discover.
import type { BaselineOutputState } from "./domain/adoption";
import type { CleanupStoryReportState } from "./domain/migration";
import type { RepairDiffState } from "./domain/test-repair";
import type { WorkspaceRequest } from "./workspace-route";

export interface AdoptionControllerHost {
  request: WorkspaceRequest;
  refresh: () => Promise<boolean>;
  render: () => void;
  canAct: () => boolean;
  announceStatus: (text: string) => void;
}

const defaultOutputTitle = "Baseline check output";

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
  const state = {
    startingBaseline: false,
    baselineError: null as string | null,
    repairPending: null as "start" | "approve" | "discard" | null,
    repairError: null as string | null,
    confirmedRepairKey: null as string | null,
    cleanupPending: null as "start" | "skip" | "approve" | "discard" | null,
    cleanupError: null as string | null,
    confirmedCleanupKey: null as string | null,
    output: emptyOutput(),
    diff: emptyDiff(),
    storyReport: emptyStoryReport(),
  };

  function resetSession() {
    diffSeq += 1;
    outputSeq += 1;
    reportSeq += 1;
    state.startingBaseline = false;
    state.baselineError = null;
    state.repairPending = null;
    state.repairError = null;
    state.confirmedRepairKey = null;
    state.cleanupPending = null;
    state.cleanupError = null;
    state.confirmedCleanupKey = null;
    state.output = emptyOutput();
    state.diff = emptyDiff();
    state.storyReport = emptyStoryReport();
  }

  function closeOutput() {
    outputSeq += 1;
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

  async function runBaseline(commit: string) {
    if (state.startingBaseline || !host.canAct()) return;
    state.startingBaseline = true;
    state.baselineError = null;
    host.render();
    const result = await host.request("run_baseline_check", { commit });
    state.startingBaseline = false;
    if (result.ok) {
      host.announceStatus("Baseline check started.");
      host.render();
      void host.refresh();
      return;
    }
    state.baselineError = result.message;
    host.render();
    if (result.status === 409) void host.refresh();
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
      open: true,
      title,
      opID,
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
    void readOutputPage(opID, title, undefined, false);
  }

  function loadMoreOutput() {
    if (state.output.loading || state.output.opID === null || state.output.nextCursor === undefined) return;
    void readOutputPage(state.output.opID, state.output.title, state.output.nextCursor, true);
  }

  async function startTestRepair(commit: string) {
    if (state.repairPending !== null || !host.canAct()) return;
    state.repairPending = "start";
    state.repairError = null;
    host.render();
    const result = await host.request("start_test_repair", { commit });
    state.repairPending = null;
    if (result.ok) {
      host.announceStatus(result.result.reason.type === "failed_baseline"
        ? "Baseline test repair started." : "Preparing an update.");
      host.render();
      void host.refresh();
      return;
    }
    state.repairError = result.message;
    host.render();
    if (result.status === 409) void host.refresh();
  }

  async function approveTestRepair(repairID: string, candidateCommit: string) {
    if (state.repairPending !== null || !host.canAct()) return;
    state.repairPending = "approve";
    state.repairError = null;
    host.render();
    const result = await host.request("approve_test_repair", {
      repair_id: repairID,
      candidate_commit: candidateCommit,
    });
    state.repairPending = null;
    if (result.ok) {
      state.confirmedRepairKey = null;
      if (state.diff.kind === "repair" && state.diff.subjectID === repairID) {
        diffSeq += 1;
        state.diff = emptyDiff();
      }
      host.announceStatus(result.result.reason.type === "failed_baseline"
        ? "Baseline test repair merged." : "Update applied.");
      host.render();
      void host.refresh();
      return;
    }
    state.repairError = result.message;
    host.render();
    if (result.status === 409 || result.status === 422 || result.status === 503) void host.refresh();
  }

  async function discardTestRepair(repairID: string) {
    if (state.repairPending !== null || !host.canAct()) return;
    state.repairPending = "discard";
    state.repairError = null;
    host.render();
    const result = await host.request("discard_test_repair", { repair_id: repairID });
    state.repairPending = null;
    if (result.ok) {
      state.confirmedRepairKey = null;
      if (state.diff.kind === "repair" && state.diff.subjectID === repairID) {
        diffSeq += 1;
        state.diff = emptyDiff();
      }
      host.announceStatus("Baseline test repair discarded.");
      host.render();
      void host.refresh();
      return;
    }
    state.repairError = result.message;
    host.render();
    if (result.status === 409) void host.refresh();
  }

  function setRepairConfirmed(key: string, checked: boolean) {
    state.confirmedRepairKey = checked ? key : null;
    host.render();
  }

  async function startLegacyCleanup(featureChangeID: string) {
    if (state.cleanupPending !== null || !host.canAct()) return;
    state.cleanupPending = "start";
    state.cleanupError = null;
    host.render();
    const result = await host.request("start_legacy_cleanup", { feature_change_id: featureChangeID });
    state.cleanupPending = null;
    if (result.ok) {
      host.announceStatus("Legacy cleanup started.");
      host.render();
      void host.refresh();
      return;
    }
    state.cleanupError = result.message;
    host.render();
    if (result.status === 409) void host.refresh();
  }

  async function skipLegacyCleanup(featureChangeID: string) {
    if (state.cleanupPending !== null || !host.canAct()) return;
    state.cleanupPending = "skip";
    state.cleanupError = null;
    host.render();
    const result = await host.request("skip_legacy_cleanup", { feature_change_id: featureChangeID });
    state.cleanupPending = null;
    if (result.ok) {
      host.announceStatus("Kept legacy code — your saved feature is ready to start.");
      host.render();
      void host.refresh();
      return;
    }
    state.cleanupError = result.message;
    host.render();
    if (result.status === 409) void host.refresh();
  }

  async function approveLegacyCleanup(cleanupID: string, candidateCommit: string) {
    if (state.cleanupPending !== null || !host.canAct()) return;
    state.cleanupPending = "approve";
    state.cleanupError = null;
    host.render();
    const result = await host.request("approve_legacy_cleanup", {
      cleanup_id: cleanupID,
      candidate_commit: candidateCommit,
    });
    state.cleanupPending = null;
    if (result.ok) {
      state.confirmedCleanupKey = null;
      if (state.diff.kind === "cleanup" && state.diff.subjectID === cleanupID) {
        diffSeq += 1;
        state.diff = emptyDiff();
      }
      host.announceStatus("Legacy cleanup applied.");
      host.render();
      void host.refresh();
      return;
    }
    state.cleanupError = result.message;
    host.render();
    if (result.status === 409 || result.status === 422) void host.refresh();
  }

  async function discardLegacyCleanup(cleanupID: string) {
    if (state.cleanupPending !== null || !host.canAct()) return;
    state.cleanupPending = "discard";
    state.cleanupError = null;
    host.render();
    const result = await host.request("discard_legacy_cleanup", { cleanup_id: cleanupID });
    state.cleanupPending = null;
    if (result.ok) {
      state.confirmedCleanupKey = null;
      if (state.diff.kind === "cleanup" && state.diff.subjectID === cleanupID) {
        diffSeq += 1;
        state.diff = emptyDiff();
      }
      host.announceStatus("Legacy cleanup discarded.");
      host.render();
      void host.refresh();
      return;
    }
    state.cleanupError = result.message;
    host.render();
    if (result.status === 409) void host.refresh();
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
    runBaseline,
    openOutput,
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
