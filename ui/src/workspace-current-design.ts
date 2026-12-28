// Current design follows the checked-out commit and saved diagram layout.
// Workspace and agent activity can refresh independently of its evaluation.
import { designReadFailure, type SubjectReadError } from "./domain/subject-read";
import type { Transport } from "./transport";
import type { CurrentDesignSource, StudioSnapshot } from "./types";

// createCurrentDesignReader owns the visible snapshot and one request for the
// selected source. A failed read waits for Retry or a new source.
export function createCurrentDesignReader(request: Transport, render: () => void) {
  const state: { snapshot: StudioSnapshot | null; error: SubjectReadError | null } = { snapshot: null, error: null };
  let read: AbortController | null = null;
  let source: CurrentDesignSource | undefined;

  function stopRead() {
    read?.abort();
    read = null;
  }

  function reset() {
    stopRead();
    source = undefined;
    state.snapshot = null;
    state.error = null;
  }

  function selectionChanged(wasSelected: boolean, isSelected: boolean) {
    if (wasSelected === isSelected) return;
    if (isSelected) reset();
    else stopRead();
  }

  function retry() {
    if (state.snapshot === null && state.error === null) return;
    reset();
    render();
  }

  function observe(next: CurrentDesignSource | undefined) {
    if (read !== null && source?.commit === next?.commit && source?.layout_version === next?.layout_version) {
      source = next;
      if (state.snapshot !== null && next !== undefined && state.snapshot.head_verified !== next.verified) {
        state.snapshot = { ...state.snapshot, head_verified: next.verified };
      }
      return;
    }
    reset();
    source = next;
    const controller = new AbortController();
    read = controller;
    void load(controller);
  }

  async function load(controller: AbortController) {
    const result = await request("get_studio_snapshot", {}, controller.signal);
    if (controller.signal.aborted) return;
    if (!result.ok) {
      state.error = designReadFailure(result);
    } else if (source !== undefined && result.result.head_commit !== source.commit) {
      state.error = { message: "The checked-out commit changed while the design was opening." };
    } else {
      state.snapshot = source === undefined ? result.result : { ...result.result, head_verified: source.verified };
    }
    render();
  }

  return { state, observe, reset, retry, selectionChanged };
}
