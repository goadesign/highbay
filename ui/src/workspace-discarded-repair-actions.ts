// Owns the visible result and destination of Discard and Reopen.
import type { WorkspaceAddress } from "./domain/journey";
import { replyUnconfirmed, type Outcome } from "./transport";
import type { DiscardedRepair, LegacyCleanup, TestRepair, WorkspaceOverview } from "./types";
import type { CheckActionsHost } from "./workspace-check-actions";

type RepairKind = "repair" | "cleanup";
type DiscardFeedback = { id: string; visit: number; message: string; error: boolean };
type ReopenError = { retentionID: string; message: string; unconfirmed: boolean };
type RepairFocus = { kind: "list" } | { kind: RepairKind; id: string };

interface DiscardedRepairActionsHost {
  request: CheckActionsHost["request"];
  canAct: () => boolean;
  render: () => void;
  visit: () => number;
  rereadAfterAction: () => Promise<boolean | "outdated">;
  acceptDiscard: (attempt: TestRepair | LegacyCleanup) => void;
  workspace: () => WorkspaceOverview | null;
  navigate: (address: WorkspaceAddress) => void;
  clearCandidateReview: (kind: RepairKind, id: string) => void;
  getCheckedReviews: () => { repair: TestRepair | undefined };
  action: (kind: RepairKind) => { pending: string | null; error: string | null };
}

export function createDiscardedRepairActions(host: DiscardedRepairActionsHost) {
  const state = {
    discarded: { pending: null as string | null, error: null as ReopenError | null },
    discardFeedback: { repair: null, cleanup: null } as Record<RepairKind, DiscardFeedback | null>,
    repairFocus: undefined as RepairFocus | undefined,
  };

  function reset() {
    state.discarded = { pending: null, error: null };
    state.discardFeedback = { repair: null, cleanup: null };
    state.repairFocus = undefined;
  }

  function discardTestRepair(repairID: string, reopenedFrom?: string) {
    return discardRepositoryWork("repair", repairID, reopenedFrom,
      () => host.request("discard_test_repair", { repair_id: repairID, reopened_from: reopenedFrom }));
  }

  function discardLegacyCleanup(cleanupID: string, reopenedFrom?: string) {
    return discardRepositoryWork("cleanup", cleanupID, reopenedFrom,
      () => host.request("discard_legacy_cleanup", { cleanup_id: cleanupID, reopened_from: reopenedFrom }));
  }

  // Discard's notice stays on the submitting page when the repair card closes.
  function discardRepositoryWork(
    kind: RepairKind, id: string, reopenedFrom: string | undefined,
    request: () => Promise<Outcome<TestRepair | LegacyCleanup>>,
  ) {
    if (host.action(kind).pending !== null || !host.canAct()) return;
    const visit = host.visit();
    const { repair } = host.getCheckedReviews();
    const name = kind === "cleanup" ? "Legacy cleanup" : repair?.reason.type === "dependency_floor" ? "Dependency update" : "Test repair";
    state.discardFeedback[kind] = null;
    const complete = (notice?: string) => {
      host.clearCandidateReview(kind, id);
      if (host.visit() !== visit) return;
      state.discardFeedback[kind] = {
        id, visit, error: false, message: [`${name} discarded.`, notice].filter(Boolean).join(" "),
      };
    };
    const action = host.action(kind);
    action.pending = "discard";
    action.error = null;
    host.render();
    return request().then(async (result) => {
      if (host.action(kind) !== action) return;
      if (result.ok) {
        host.acceptDiscard(result.result);
        complete(result.result.message);
        host.render();
      }
      const read = await host.rereadAfterAction();
      if (host.action(kind) !== action) return;
      action.pending = null;
      if (result.ok || host.visit() !== visit) { host.render(); return; }
      const unconfirmed = replyUnconfirmed(result);
      if (unconfirmed && read === true && host.workspace()?.discarded_repairs.some((copy) =>
        copy.id === id && copy.retention_id !== reopenedFrom &&
        copy.kind === (kind === "repair" ? "test_repair" : "legacy_cleanup"))) {
        complete();
      } else {
        state.discardFeedback[kind] = { id, visit, error: true,
          message: unconfirmed ? `Highbay couldn’t confirm whether the ${name.toLowerCase()} was discarded. Check its status before trying again.` : result.message,
        };
      }
      host.render();
    });
  }

  function discardNotice(kind: RepairKind) {
    const notice = state.discardFeedback[kind];
    return notice !== null && notice.visit === host.visit() ? notice : null;
  }

  function openDiscardedRepairs() {
    state.repairFocus = { kind: "list" };
    host.navigate({ kind: "project" });
  }

  // Reopen follows the exact repair only after the request or a fresh read
  // confirms it. The refusal belongs to the row that sent the request.
  async function reopenDiscardedRepair(copy: DiscardedRepair) {
    const action = state.discarded;
    if (action.pending !== null || !host.canAct()) return;
    const visit = host.visit();
    action.pending = copy.retention_id;
    action.error = null;
    host.render();
    const result = await host.request("reopen_discarded_repair", { id: copy.id, retention_id: copy.retention_id });
    if (state.discarded !== action) return;
    const reread = await host.rereadAfterAction();
    if (state.discarded !== action) return;
    action.pending = null;
    if (host.visit() === visit) {
      const unconfirmed = !result.ok && replyUnconfirmed(result);
      if (result.ok || (unconfirmed && reread === true && showsReopenedRepair(copy))) {
        landReopenedRepair(copy);
      } else {
        action.error = { retentionID: copy.retention_id, unconfirmed,
          message: unconfirmed ? "Highbay couldn’t confirm whether this copy reopened. Check again before trying again." : result.message,
        };
      }
    }
    host.render();
  }

  async function checkReopenedRepair(copy: DiscardedRepair) {
    const action = state.discarded;
    if (action.pending !== null || !host.canAct()) return;
    const visit = host.visit();
    action.pending = copy.retention_id;
    host.render();
    const reread = await host.rereadAfterAction();
    if (state.discarded !== action) return;
    action.pending = null;
    if (host.visit() === visit) {
      if (reread === true) {
        if (showsReopenedRepair(copy)) landReopenedRepair(copy);
        action.error = null;
      } else {
        action.error = { retentionID: copy.retention_id, unconfirmed: true,
          message: "Highbay couldn’t check whether this copy reopened. Try Check again." };
      }
    }
    host.render();
  }

  function showsReopenedRepair(copy: DiscardedRepair) {
    const workspace = host.workspace();
    if (workspace === null || workspace.discarded_repairs.some((row) => row.retention_id === copy.retention_id)) return false;
    if (copy.kind === "test_repair") {
      return workspace.test_repair?.repair_id === copy.id && workspace.test_repair.reopened_from === copy.retention_id;
    }
    return workspace.migration?.cleanup?.cleanup_id === copy.id && workspace.migration.cleanup.reopened_from === copy.retention_id;
  }

  function landReopenedRepair(copy: DiscardedRepair) {
    state.repairFocus = { kind: copy.kind === "test_repair" ? "repair" : "cleanup", id: copy.id };
    const migration = host.workspace()?.migration;
    const feature = copy.kind === "legacy_cleanup" && migration?.cleanup?.cleanup_id === copy.id
      ? migration.feature_change_id : undefined;
    host.navigate(feature === undefined ? { kind: "project" } : { kind: "change", id: feature, discover: true });
  }

  // Focus follows the new owner of an action after React mounts it.
  function focusRepairTarget(node: HTMLElement | null, kind: RepairFocus["kind"], id?: string) {
    const focus = state.repairFocus;
    if (node === null || focus?.kind !== kind || (focus.kind !== "list" && focus.id !== id)) return;
    state.repairFocus = undefined;
    node.focus();
  }


  return { state, reset, discardTestRepair, discardLegacyCleanup, reopenDiscardedRepair,
    checkReopenedRepair, discardNotice, openDiscardedRepairs, focusRepairTarget };
}
