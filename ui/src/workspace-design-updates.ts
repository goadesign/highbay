// Design update History and overlap-review action orchestration shared by the
// workspace companion controller: tracks pane open target, focus return after
// successful refresh, and settled conflict choices when a refresh fails.
import { saveStoredValue } from "./browser-storage";
import type { DesignUpdateFocusTarget, SettledDesignConflict } from "./domain/design-note";
import type { Operations } from "./types";
import type { WorkspaceRequest } from "./workspace-route";

// DesignConflictView names the overlapping update open in the side pane and
// whether the person entered it from History or directly from the stage.
export interface DesignConflictView {
  readonly updateID: string;
  readonly fromHistory: boolean;
}

// OpenDesignUpdates identifies the open History or direct conflict-review pane.
export interface OpenDesignUpdates {
  readonly changeID: string;
  readonly updateID?: string;
  readonly conflict?: DesignConflictView;
  readonly returnTo?: string;
  readonly opener?: HTMLElement;
}

// DesignUpdatesControllerState holds the mutable History and overlap-review fields on companion.state.
export interface DesignUpdatesControllerState {
  openDesignUpdates: OpenDesignUpdates | null;
  designUpdatePending: boolean;
  designUpdateRefreshing: boolean;
  designUpdateError: string | null;
  designUpdateFocus: DesignUpdateFocusTarget | null;
  settledDesignConflict: SettledDesignConflict | null;
}

// DesignUpdatesHost provides the transport, refresh, and render callbacks from the workspace shell.
export interface DesignUpdatesHost {
  request: WorkspaceRequest;
  refresh: () => Promise<boolean>;
  render: () => void;
  canAct: () => boolean;
}

type DesignUpdateMutation =
  | "cancel_design_update"
  | "resolve_design_update"
  | "undo_design_update"
  | "restore_design_revision";

// createDesignUpdatesActions creates the History open/toggle, mutation, and
// safe read-only refresh handlers backed by the shared companion state object.
export function createDesignUpdatesActions(state: DesignUpdatesControllerState, host: DesignUpdatesHost) {
  let focusSeq = 0;

  function activeFocusInPane(): boolean {
    if (typeof document === "undefined") return false;
    const pane = document.querySelector<HTMLElement>("[data-detail-pane]");
    const active = document.activeElement;
    return pane !== null && active !== null && pane.contains(active);
  }

  function clearConflictView(changeID: string): boolean {
    if (state.openDesignUpdates?.changeID !== changeID || state.openDesignUpdates.conflict === undefined) {
      return false;
    }
    state.openDesignUpdates = { ...state.openDesignUpdates, conflict: undefined };
    return true;
  }

  function showDesignUpdates(
    changeID: string,
    updateID?: string,
    options?: { returnTo?: string; opener?: HTMLElement; reviewConflict?: boolean },
  ) {
    state.openDesignUpdates = {
      changeID,
      updateID,
      conflict: options?.reviewConflict && updateID !== undefined
        ? { updateID, fromHistory: false }
        : undefined,
      returnTo: options?.returnTo,
      opener: options?.opener,
    };
    state.designUpdateError = null;
    host.render();
  }

  // openDesignConflict opens the side overlap review from a History row while
  // preserving the History pane's existing selection, return label, and opener.
  function openDesignConflict(changeID: string, updateID: string) {
    const current = state.openDesignUpdates?.changeID === changeID ? state.openDesignUpdates : null;
    state.openDesignUpdates = {
      changeID,
      updateID: current?.updateID,
      conflict: { updateID, fromHistory: true },
      returnTo: current?.returnTo,
      opener: current?.opener,
    };
    state.designUpdateError = null;
    host.render();
  }

  // exitDesignConflict leaves the side overlap review for the History timeline
  // on the same request without discarding the selected update or page opener.
  function exitDesignConflict(changeID: string) {
    if (clearConflictView(changeID)) host.render();
  }

  // toggleDesignUpdates opens the history pane, or closes it when the same
  // change's pane is already open from the History button.
  function toggleDesignUpdates(changeID: string, opener?: HTMLElement) {
    state.openDesignUpdates = state.openDesignUpdates?.changeID === changeID
      ? null
      : { changeID, opener };
    state.designUpdateError = null;
    host.render();
  }

  // refreshDesignUpdates performs a read-only workspace refresh after a saved
  // or stale conflict action whose initial refresh failed.
  async function refreshDesignUpdates(): Promise<boolean> {
    if (state.designUpdateRefreshing) return false;
    const startedInPane = activeFocusInPane();
    const settled = state.settledDesignConflict;
    state.designUpdateRefreshing = true;
    host.render();
    const refreshed = await host.refresh();
    state.designUpdateRefreshing = false;
    if (refreshed) {
      state.settledDesignConflict = null;
      if (settled !== null) {
        clearConflictView(settled.changeID);
        state.designUpdateError = settled.outcome === "stale" ? (settled.serverMessage ?? null) : null;
        if (startedInPane) {
          state.designUpdateFocus = { changeID: settled.changeID, updateID: settled.updateID, seq: ++focusSeq };
        }
      }
    }
    host.render();
    return refreshed;
  }

  async function changeDesignUpdate<K extends DesignUpdateMutation>(
    operation: K,
    payload: Operations[K]["request"],
    retryKey?: string,
  ) {
    if (state.designUpdatePending || !host.canAct()) return;
    const updateID = "update_id" in payload ? payload.update_id : undefined;
    const conflictRevision = operation === "resolve_design_update" && "request_revision" in payload
      ? payload.request_revision
      : undefined;
    const startedInPane = activeFocusInPane();
    state.designUpdatePending = true;
    state.designUpdateError = null;
    host.render();
    const outcome = await host.request(operation, payload);
    state.designUpdatePending = false;
    if (outcome.ok) {
      if (retryKey !== undefined) saveStoredValue(retryKey, null);
      const refreshed = await host.refresh();
      if (refreshed) {
        state.settledDesignConflict = null;
        clearConflictView(payload.change_id);
        if (startedInPane && updateID !== undefined) {
          state.designUpdateFocus = { changeID: payload.change_id, updateID, seq: ++focusSeq };
        }
      } else if (conflictRevision !== undefined && updateID !== undefined) {
        state.settledDesignConflict = {
          changeID: payload.change_id,
          updateID,
          revision: conflictRevision,
          outcome: "saved",
        };
        state.designUpdateError = null;
      } else {
        state.designUpdateError =
          "Your choice was saved, but Highbay couldn’t refresh History. Refresh to see the updated status.";
      }
    } else if ((operation === "cancel_design_update" || operation === "resolve_design_update") && outcome.status === 409) {
      const refreshed = await host.refresh();
      if (refreshed) {
        state.settledDesignConflict = null;
        clearConflictView(payload.change_id);
        state.designUpdateError = outcome.message;
        if (startedInPane && updateID !== undefined) {
          state.designUpdateFocus = { changeID: payload.change_id, updateID, seq: ++focusSeq };
        }
      } else if (conflictRevision !== undefined && updateID !== undefined) {
        state.settledDesignConflict = {
          changeID: payload.change_id,
          updateID,
          revision: conflictRevision,
          outcome: "stale",
          serverMessage: outcome.message,
        };
        state.designUpdateError = outcome.message;
      } else {
        state.designUpdateError = `${outcome.message} Highbay couldn’t refresh History yet.`;
      }
    } else {
      state.designUpdateError = outcome.message;
    }
    host.render();
  }

  return {
    showDesignUpdates, toggleDesignUpdates, openDesignConflict, exitDesignConflict,
    changeDesignUpdate, refreshDesignUpdates,
  };
}
