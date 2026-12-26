// The step the owner takes on the checked-out commit's checks before work
// saved there continues: which check holds that work, the control that
// takes the step, and whether the check's card offers it, so that the card
// leads the page while it does.
import type { RepositoryMigration, WorkspaceAdoption, WorkspaceChange, WorkspaceOverview } from "../types";
import {
  baselineAwaitsCleanup, checkoutSetupStep, checkoutStoppedCheck, checkSubject, hasServiceCheck, restartableCheck,
  retryableBaselineCleanup,
} from "./adoption";

// stoppedCheckName names the check the owner stopped on the checked-out
// commit, from the moment the stop is accepted: nothing starts there until
// the owner restarts it, so a request or migration started there waits for
// that restart. The request form and Discover's opening state this beside
// the step each offers.
export function stoppedCheckName(adoption: WorkspaceAdoption | undefined): string | undefined {
  switch (checkoutSetupStep(adoption)) {
    case "checking_design_dependencies":
      return adoption?.dependency_check?.state === "stopping" ? checkSubject("dependencies") : undefined;
    case "wait_for_baseline":
      return adoption?.baseline?.state === "stopping" ? checkSubject("baseline") : undefined;
  }
  const check = checkoutStoppedCheck(adoption)?.check;
  return check === undefined ? undefined : checkSubject(check);
}

// failedCheckName names the failed check whose Retry work saved on the
// checked-out commit waits for. Saving a request or a migration runs
// nothing: only Retry, which names the same check, runs it again.
function failedCheckName(adoption: WorkspaceAdoption | undefined): string | undefined {
  switch (adoption?.next_action) {
    case "retry_design_dependencies":
      return "the dependency check";
    case "retry_service_imports":
      return "the boundary check";
  }
}

// checkoutOwnerStep names the step the owner takes before Highbay continues
// work saved on the checked-out commit, in the words of the card that offers
// it, for the hint beside the request form's Save and Discover's migration
// preview: confirming that an earlier check's commands stopped, restarting a
// stopped check, retrying a failed one, or retrying a cleanup or running a
// fresh check. Highbay takes none of these steps on its own. The step names
// no commit: an earlier check can have run on another commit, and its card
// names the one it ran on. It returns undefined while Highbay continues by
// itself.
export function checkoutOwnerStep(adoption: WorkspaceAdoption): string | undefined {
  if (adoption.next_action === "confirm_check_stopped") return "confirm the earlier commands stopped";
  const stopped = stoppedCheckName(adoption);
  if (stopped !== undefined) return `restart ${stopped}`;
  const failed = failedCheckName(adoption);
  if (failed !== undefined) return `retry ${failed}`;
  if (retryableBaselineCleanup(adoption) !== undefined) return "retry cleanup";
  return baselineAwaitsCleanup(adoption) ? "run a fresh check" : undefined;
}

// ServiceCheckRequest is the part of a saved request a dependency or
// boundary check's card reads: which request it is, its next step and the
// commit it was saved on.
export type ServiceCheckRequest = Pick<WorkspaceChange, "change_id" | "summary" | "state" | "action" | "delivery">;

// serviceCheckRequest finds the saved request that a dependency or boundary
// check of the checked-out commit holds: the request saved on that commit,
// or, while a migration holds the check, that migration's feature request.
// designing is absent where the page lists no saved requests.
export function serviceCheckRequest<T extends ServiceCheckRequest>(
  adoption: WorkspaceAdoption | undefined, designing: readonly T[] | undefined, migration: RepositoryMigration | undefined,
): T | undefined {
  const commit = adoption?.repository.commit;
  if (adoption === undefined || commit === undefined || !hasServiceCheck(adoption)) return undefined;
  return designing?.find((item) => item.state !== "proposal" && item.delivery?.commit === commit &&
    (migration === undefined || item.change_id === migration.feature_change_id));
}

// serviceCheckRetryable reports whether the dependency or boundary check of
// the checked-out commit can run again from its card: by starting the saved
// request it holds once more, or, with no such request, through the
// migration that holds it.
export function serviceCheckRetryable(
  adoption: WorkspaceAdoption | undefined, designing: readonly ServiceCheckRequest[] | undefined,
  migration: RepositoryMigration | undefined,
): boolean {
  if (adoption?.repository.commit === undefined) return false;
  const request = serviceCheckRequest(adoption, designing, migration);
  return request !== undefined ? request.action === "start" : migration !== undefined;
}

// checkRecoveryOffered reports whether a check card offers the step that
// unblocks work on the checked-out commit: the confirmation that an earlier
// check's commands stopped, on whichever commit it ran, Restart for a
// stopped check, Retry cleanup for a baseline cleanup Highbay could not
// finish, Run a fresh check once Highbay could not verify that cleanup, or
// Retry for a failed dependency or boundary check. That card then leads the
// page, so the request form and Discover's migration preview beside it give
// their own step less emphasis. The confirmation card keeps its Confirm
// button secondary on purpose, so the person checks first. A check that is
// still stopping offers no step yet, and the form keeps its main action.
export function checkRecoveryOffered(workspace: Pick<WorkspaceOverview, "adoption" | "designing" | "migration">): boolean {
  const { adoption, designing, migration } = workspace;
  if (adoption?.unconfirmed_check !== undefined) return true;
  if (checkoutSetupStep(adoption) === "fix_tests") return true;
  if (restartableCheck(adoption) !== undefined || retryableBaselineCleanup(adoption) !== undefined) return true;
  if (adoption?.next_action === "rerun_baseline" && adoption.baseline !== undefined) return true;
  const failed = adoption?.next_action === "retry_design_dependencies" || adoption?.next_action === "retry_service_imports";
  return failed && migration === undefined && serviceCheckRetryable(adoption, designing, undefined);
}
