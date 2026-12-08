// Baseline check execution, captured check-output reading, and isolated
// baseline test repair orchestration for Discover.
import type { BaselineOutputState } from "./domain/adoption";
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
    repairID: null,
    candidateCommit: null,
    loading: false,
    text: "",
    nextCursor: undefined,
    error: null,
    staleCandidate: false,
  };
}

export function createAdoptionController(host: AdoptionControllerHost) {
  let diffSeq = 0;
  let outputSeq = 0;
  const state = {
    startingBaseline: false,
    baselineError: null as string | null,
    repairPending: null as "start" | "approve" | "discard" | null,
    repairError: null as string | null,
    confirmedRepairKey: null as string | null,
    output: emptyOutput(),
    diff: emptyDiff(),
  };

  function resetSession() {
    diffSeq += 1;
    outputSeq += 1;
    state.startingBaseline = false;
    state.baselineError = null;
    state.repairPending = null;
    state.repairError = null;
    state.confirmedRepairKey = null;
    state.output = emptyOutput();
    state.diff = emptyDiff();
    host.render();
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

  async function runBaseline(commit: string) {
    if (state.startingBaseline || !host.canAct()) return;
    state.startingBaseline = true;
    state.baselineError = null;
    host.render();
    const result = await host.request("run_baseline_check", { commit });
    state.startingBaseline = false;
    if (result.ok) {
      host.announceStatus("Baseline test check started.");
      host.render();
      void host.refresh();
      return;
    }
    state.baselineError = result.message;
    host.render();
    if (result.status === 409) void host.refresh();
  }

  async function readOutputPage(
    opID: string,
    title: string,
    cursor: string | undefined,
    append: boolean,
  ) {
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
    const result = await host.request(
      "read_check_output",
      cursor === undefined ? { op_id: opID } : { op_id: opID, cursor },
    );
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
      host.announceStatus("Baseline test repair started.");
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
      if (state.diff.repairID === repairID) {
        diffSeq += 1;
        state.diff = emptyDiff();
      }
      host.announceStatus("Baseline test repair merged.");
      host.render();
      void host.refresh();
      return;
    }
    state.repairError = result.message;
    host.render();
    if (result.status === 409 || result.status === 422) void host.refresh();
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
      if (state.diff.repairID === repairID) {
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

  async function readRepairDiffPage(
    repairID: string,
    cursor: string | undefined,
    append: boolean,
  ) {
    if (!host.canAct()) return;
    const seq = ++diffSeq;
    state.diff = {
      ...state.diff,
      open: true,
      repairID,
      candidateCommit: append ? state.diff.candidateCommit : null,
      loading: true,
      error: null,
      staleCandidate: false,
      text: append ? state.diff.text : "",
      nextCursor: append ? state.diff.nextCursor : undefined,
    };
    host.render();
    const result = await host.request(
      "get_test_repair_diff",
      cursor === undefined ? { repair_id: repairID } : { repair_id: repairID, cursor },
    );
    if (seq !== diffSeq || state.diff.repairID !== repairID || !state.diff.open) return;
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
      repairID,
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
    void readRepairDiffPage(repairID, undefined, false);
  }

  function loadMoreRepairDiff() {
    if (state.diff.loading || state.diff.repairID === null || state.diff.nextCursor === undefined) return;
    void readRepairDiffPage(
      state.diff.repairID,
      state.diff.nextCursor,
      true,
    );
  }

  function reloadRepairDiff() {
    if (state.diff.repairID === null) return;
    void readRepairDiffPage(state.diff.repairID, undefined, false);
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
    openRepairDiff,
    loadMoreRepairDiff,
    reloadRepairDiff,
    closeRepairDiff,
  };
}

export type AdoptionController = ReturnType<typeof createAdoptionController>;
