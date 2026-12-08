// Baseline check execution and captured check-output reading for Discover.
import type { BaselineOutputState } from "./domain/adoption";
import type { WorkspaceRequest } from "./workspace-route";

export interface AdoptionControllerHost {
  request: WorkspaceRequest;
  refresh: () => Promise<boolean>;
  render: () => void;
  canAct: () => boolean;
  announceStatus: (text: string) => void;
}

export function createAdoptionController(host: AdoptionControllerHost) {
  const state = {
    startingBaseline: false,
    baselineError: null as string | null,
    output: {
      open: false,
      opID: null,
      loading: false,
      text: "",
      nextCursor: undefined,
      capturedBytes: 0,
      droppedBytes: 0,
      error: null,
    } as BaselineOutputState,
  };

  function resetSession() {
    state.startingBaseline = false;
    state.baselineError = null;
    closeOutput();
  }

  function closeOutput() {
    state.output = {
      open: false,
      opID: null,
      loading: false,
      text: "",
      nextCursor: undefined,
      capturedBytes: 0,
      droppedBytes: 0,
      error: null,
    };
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

  async function readOutputPage(opID: string, cursor: string | undefined, append: boolean) {
    if (!host.canAct()) return;
    state.output = {
      ...state.output,
      open: true,
      opID,
      loading: true,
      error: null,
      text: append ? state.output.text : "",
      nextCursor: append ? state.output.nextCursor : undefined,
    };
    host.render();
    const result = await host.request("read_check_output", cursor === undefined ? { op_id: opID } : { op_id: opID, cursor });
    if (state.output.opID !== opID || !state.output.open) return;
    if (!result.ok) {
      state.output = { ...state.output, loading: false, error: result.message };
      host.render();
      return;
    }
    state.output = {
      open: true,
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

  function openOutput(opID: string) {
    void readOutputPage(opID, undefined, false);
  }

  function loadMoreOutput() {
    if (state.output.loading || state.output.opID === null || state.output.nextCursor === undefined) return;
    void readOutputPage(state.output.opID, state.output.nextCursor, true);
  }

  return {
    state,
    resetSession,
    closeOutput,
    runBaseline,
    openOutput,
    loadMoreOutput,
  };
}

export type AdoptionController = ReturnType<typeof createAdoptionController>;
