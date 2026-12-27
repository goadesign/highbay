// Row labels for Requests and designs during first-use repository adoption.
import type { RepositoryMigration, TestRepair, WorkspaceAdoption, WorkspaceChange } from "../types";
import {
  adoptionReadinessBadge, baselineAwaitsCleanup, checkoutSetupStep, hasMissedPlanNotice, hasServiceCheck, migrationBaselineHold,
  needsServiceChoice, repositorySetupHeading, runningCheckFor,
} from "./adoption";
import { runningCheckWaitLabel } from "./check-progress";
import { migrationRowLabel } from "./migration";
import { isActiveTestRepair, repairRowLabel } from "./test-repair";

// deliveryRowLabel returns the row label shown in Requests and designs for a
// saved brief, or for a first-use proposal whose checkout commit moved or
// requires a check or import review, aligned with the server's projected action.
export function deliveryRowLabel(
  change: Pick<WorkspaceChange, "change_id" | "state" | "delivery" | "actions">,
  adoption: WorkspaceAdoption | undefined,
  testRepair?: TestRepair,
  migration?: RepositoryMigration,
): string | undefined {
  if (change.state === "proposal") {
    if (!change.actions.start) return undefined;
    switch (adoption?.next_action) {
      case "review_service_imports":
        return "Review service boundaries";
      case "retry_design_dependencies":
        return "Retry dependency check";
      case "retry_service_imports":
        return "Retry boundary check";
      case "check_design_dependencies":
      case "prepare_service_imports":
        if (change.delivery !== undefined && adoption.repository.commit !== undefined &&
            change.delivery.commit === adoption.repository.commit) {
          return "Check current commit";
        }
        return "Commit changed";
      default:
        return "Commit changed";
    }
  }
  const held = migration?.feature_change_id === change.change_id ? migration : undefined;
  const checkAdoption = adoption ?? held?.recovery;
  if (baselineAwaitsCleanup(checkAdoption) && change.delivery?.commit === checkAdoption?.repository.commit) {
    return repositorySetupHeading(checkAdoption);
  }
  // A check that waits for the owner's confirmation holds every request,
  // migrations included, until the owner confirms its commands ended.
  if (checkAdoption?.next_action === "confirm_check_stopped") return repositorySetupHeading(checkAdoption);
  const currentCommit = adoption?.repository.commit;
  if (held === undefined && hasMissedPlanNotice(change.delivery, change.actions, currentCommit)) return "Needs retry";
  if (checkAdoption !== undefined && hasServiceCheck(checkAdoption, held) &&
    (change.delivery?.commit === checkAdoption.repository.commit || held !== undefined)) {
    return runningCheckWaitLabel("dependencies", runningCheckFor(checkAdoption, checkAdoption.dependency_check?.op_id))
      ?? adoptionReadinessBadge(checkAdoption).label;
  }
  if (held !== undefined) {
    if (held.state === "waiting_for_baseline" && !isActiveTestRepair(testRepair)) {
      const hold = migrationBaselineHold(checkAdoption);
      if (hold !== undefined) return hold;
    }
    return migrationRowLabel(held, change.actions, testRepair, checkoutSetupStep(checkAdoption) === "fix_tests");
  }
  if (change.actions.start) {
    if (adoption?.next_action === "review_service_imports") return "Review existing service boundaries";
    if (change.delivery !== undefined && currentCommit !== undefined && change.delivery.commit !== currentCommit) {
      return "Commit changed";
    }
    if (needsServiceChoice(adoption)) return "Choose service";
    return "Ready to start";
  }
  // The Architect may already be reading; only the owner's Continue moves it on.
  if (change.actions.notice === "continue") return "Ready to continue";
  const setupHeading = repositorySetupHeading(adoption);
  if (change.state === "recheck" && setupHeading === undefined) {
    return change.actions.notice === "retry" ? "Needs retry" : "Recheck plan";
  }
  if (change.state === "reading" && setupHeading === undefined) return "Being drafted";
  if (change.delivery === undefined) return repairRowLabel(testRepair) ?? setupHeading ?? "Starting the Architect";
  if (change.actions.notice === "retry") return "Needs retry";
  if (setupHeading !== undefined || change.delivery.state === "queued") {
    return repairRowLabel(testRepair) ?? setupHeading ?? "Waiting for baseline";
  }
  switch (change.delivery.state) {
    case "saved":
      return "Saved";
    case "sending":
      return "Sending to Architect";
    case "sent":
      return "Sent to Architect";
    case "retry":
      return "Needs retry";
  }
}
