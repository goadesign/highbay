// Design update History and overlap-review action orchestration shared by the
// workspace companion controller: tracks pane open target, focus return after
// committed card refreshes, and read-only Refresh History protection across
// failed refreshes and unconfirmed replies.
import { saveStoredValue } from "./browser-storage";
import {
  canCancelDesignUpdate,
  designUpdateConflictAttention,
  type DesignUpdateConflictAttention,
  type DesignUpdateFocusTarget,
  type SettledDesignConflict,
} from "./domain/design-note";
import { replyUnconfirmed } from "./transport";
import type { DesignUpdate, Operations } from "./types";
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
  designUpdateNeedsRefresh: boolean;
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

interface PendingDesignRefresh {
  readonly mutation: symbol;
  readonly operation: DesignUpdateMutation;
  readonly changeID: string;
  readonly updateID?: string;
  readonly conflictRevision?: string;
  readonly conflictKind?: DesignUpdateConflictAttention["kind"];
  readonly outcome: SettledDesignConflict["outcome"];
  readonly serverMessage?: string;
  readonly startedInPane: boolean;
}

// unrefreshedActionMessage builds the concise History status shown when a
// non-conflict History action's follow-up refresh did not commit yet.
function unrefreshedActionMessage(pending: PendingDesignRefresh): string {
  switch (pending.outcome) {
    case "saved":
      return "Your choice was saved, but Highbay couldn’t refresh History yet.";
    case "stale":
      return `${pending.serverMessage} Highbay couldn’t refresh History yet.`;
    case "unconfirmed": {
      const detail = pending.operation === "cancel_design_update"
        ? "We couldn’t confirm that cancellation. Refresh History to see what happened."
        : "We couldn’t confirm that request. Refresh History to see what happened.";
      return pending.serverMessage === undefined ? detail : `${pending.serverMessage} ${detail}`;
    }
  }
}

// createDesignUpdatesActions creates the History open/toggle, mutation, and
// safe read-only refresh handlers backed by the shared companion state object.
export function createDesignUpdatesActions(state: DesignUpdatesControllerState, host: DesignUpdatesHost) {
  let focusSeq = 0;
  let activeMutation: symbol | null = null;
  let pendingRefresh: PendingDesignRefresh | null = null;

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

  // clearErrorIfSettled clears transient errors on pane navigation while keeping
  // an active unrefreshed-action notice readable across close and reopen.
  function clearErrorIfSettled(changeID: string) {
    if (state.designUpdateNeedsRefresh && pendingRefresh?.changeID === changeID) return;
    if (state.settledDesignConflict?.changeID === changeID) {
      state.designUpdateError = state.settledDesignConflict.serverMessage ?? null;
      return;
    }
    state.designUpdateError = null;
  }

  // resetDesignUpdates clears transient settlement and focus state on session reset.
  function resetDesignUpdates() {
    pendingRefresh = null;
    state.designUpdateNeedsRefresh = false;
    state.settledDesignConflict = null;
    state.designUpdateFocus = null;
  }

  // reconcileDesignUpdates settles an unrefreshed update decision once the page
  // commits a fresh Change Card with its DesignUpdates list for the same change.
  function reconcileDesignUpdates(changeID: string, updates: readonly DesignUpdate[]) {
    const pending = pendingRefresh;
    if (pending === null || pending.changeID !== changeID) return;
    pendingRefresh = null;
    if (activeMutation === pending.mutation) {
      activeMutation = null;
      state.designUpdatePending = false;
    }
    state.designUpdateNeedsRefresh = false;
    state.settledDesignConflict = null;

    const paneOpen = state.openDesignUpdates?.changeID === changeID;
    const focusOwned = paneOpen && (
      activeFocusInPane() ||
      (pending.startedInPane && typeof document !== "undefined" && document.activeElement === document.body)
    );
    const focusRow = () => {
      if (focusOwned && pending.updateID !== undefined) {
        state.designUpdateFocus = { changeID, updateID: pending.updateID, seq: ++focusSeq };
      }
    };

    if (pending.outcome !== "unconfirmed") {
      clearConflictView(changeID);
      state.designUpdateError = pending.outcome === "stale" ? (pending.serverMessage ?? null) : null;
      focusRow();
      return;
    }

    if (pending.operation === "resolve_design_update" &&
        pending.conflictRevision !== undefined && pending.updateID !== undefined) {
      const item = updates.find((entry) => entry.update_id === pending.updateID);
      const attention = designUpdateConflictAttention(item);
      const sameOpenChoice = attention !== undefined &&
        attention.request_revision === pending.conflictRevision &&
        attention.kind === (pending.conflictKind ?? "conflict");
      if (sameOpenChoice) {
        // Only the exact same card, update, revision, and conflict kind reopens the choice.
        state.designUpdateError = pending.serverMessage ??
          "We couldn’t confirm your choice. Review the changes and choose again.";
        if (state.openDesignUpdates?.conflict === undefined) focusRow();
        return;
      }
      clearConflictView(changeID);
      state.designUpdateError = pending.serverMessage ?? null;
      focusRow();
      return;
    }

    if (pending.operation === "cancel_design_update" && pending.updateID !== undefined) {
      const item = updates.find((entry) => entry.update_id === pending.updateID);
      state.designUpdateError = canCancelDesignUpdate(item)
        ? (pending.serverMessage ?? "We couldn’t confirm that cancellation. This update is still active in History.")
        : (pending.serverMessage ?? null);
      focusRow();
      return;
    }

    // Undo and restore carry no server correlation back to this tab's retry key:
    // keep the retry key and show current History so the person decides.
    state.designUpdateError = pending.serverMessage ??
      "We couldn’t confirm that request. Check History before trying again.";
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
    clearErrorIfSettled(changeID);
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
    clearErrorIfSettled(changeID);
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
    clearErrorIfSettled(changeID);
    host.render();
  }

  // refreshDesignUpdates triggers a read-only workspace refresh; settlement
  // runs only when reconcileDesignUpdates receives a committed Change Card.
  async function refreshDesignUpdates(): Promise<boolean> {
    if (state.designUpdateRefreshing) return false;
    state.designUpdateRefreshing = true;
    host.render();
    const refreshed = await host.refresh();
    state.designUpdateRefreshing = false;
    host.render();
    return refreshed;
  }

  async function changeDesignUpdate<K extends DesignUpdateMutation>(
    operation: K,
    payload: Operations[K]["request"],
    retryKey?: string,
    conflictKind?: DesignUpdateConflictAttention["kind"],
  ) {
    if (state.designUpdatePending || !host.canAct()) return;
    const mutation = Symbol(operation);
    const updateID = "update_id" in payload ? payload.update_id : undefined;
    const conflictRevision = operation === "resolve_design_update" && "request_revision" in payload
      ? payload.request_revision
      : undefined;
    const startedInPane = activeFocusInPane();
    activeMutation = mutation;
    state.designUpdatePending = true;
    state.designUpdateError = null;
    host.render();
    const outcome = await host.request(operation, payload);
    const isServerConflict = !outcome.ok && outcome.kind === "server" && outcome.status === 409 &&
      (operation === "cancel_design_update" || operation === "resolve_design_update");
    const isUnconfirmed = !outcome.ok && replyUnconfirmed(outcome);
    if (outcome.ok || isServerConflict || isUnconfirmed) {
      if (outcome.ok && retryKey !== undefined) saveStoredValue(retryKey, null);
      const pending: PendingDesignRefresh = {
        mutation,
        operation,
        changeID: payload.change_id,
        updateID,
        conflictRevision,
        conflictKind,
        outcome: outcome.ok ? "saved" : isServerConflict ? "stale" : "unconfirmed",
        serverMessage: outcome.ok ? undefined
          : isServerConflict ? outcome.message
          : outcome.body === undefined ? undefined : outcome.message,
        startedInPane,
      };
      pendingRefresh = pending;
      await host.refresh();
      if (activeMutation === mutation) {
        activeMutation = null;
        state.designUpdatePending = false;
      }
      if (pendingRefresh === pending) {
        if (conflictRevision !== undefined && updateID !== undefined) {
          state.settledDesignConflict = {
            changeID: payload.change_id,
            updateID,
            revision: conflictRevision,
            outcome: pending.outcome,
            ...(pending.serverMessage === undefined ? {} : { serverMessage: pending.serverMessage }),
          };
          state.designUpdateNeedsRefresh = false;
          state.designUpdateError = pending.serverMessage ?? null;
        } else {
          state.designUpdateNeedsRefresh = true;
          state.designUpdateError = unrefreshedActionMessage(pending);
        }
      }
    } else {
      if (activeMutation === mutation) {
        activeMutation = null;
        state.designUpdatePending = false;
      }
      state.designUpdateError = outcome.message;
    }
    host.render();
  }

  return {
    showDesignUpdates, toggleDesignUpdates, openDesignConflict, exitDesignConflict,
    changeDesignUpdate, refreshDesignUpdates, reconcileDesignUpdates, resetDesignUpdates,
  };
}
