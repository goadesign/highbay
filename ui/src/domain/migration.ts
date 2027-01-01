// Pure presentation helpers for migrate-first repository adoption and
// owner-approved isolated legacy cleanup on Discover.
import type {
  LegacyCleanup, LegacyCleanupCandidate, RepositoryMigration, TestRepair,
  VerificationRun, WorkspaceChange, WorkspaceOverview,
} from "../types";
import { shortCommit, type AdoptionBadgeVariant } from "./adoption";
import { repairRowLabel, type ReviewReadFailure } from "./test-repair";

export interface MigrationStatusSummary {
  badgeVariant: AdoptionBadgeVariant;
  badgeLabel: string;
  detail: string;
}

export interface CleanupStoryCheckSummary {
  badgeVariant: AdoptionBadgeVariant;
  badgeLabel: string;
  detail: string;
}

export interface CleanupStoryReportState {
  open: boolean;
  runID: string | null;
  loading: boolean;
  run: VerificationRun | null;
  error: ReviewReadFailure | null;
}

export interface PartitionedRetiredFiles {
  tests: string[];
  repoFiles: string[];
  other: string[];
}

// isRetiredTestOrFixturePath reports whether a module-relative path is a Go
// test file or sits inside a testdata fixture directory.
function isRetiredTestOrFixturePath(filePath: string): boolean {
  if (filePath.endsWith("_test.go")) return true;
  return filePath === "testdata" || filePath.startsWith("testdata/") || filePath.includes("/testdata/");
}

// isRetiredWorkflowOrDocPath reports whether a module-relative path is a CI
// workflow (.github/) or README documentation file that needs deliberate review.
function isRetiredWorkflowOrDocPath(filePath: string): boolean {
  if (filePath === ".github" || filePath.startsWith(".github/")) return true;
  const slash = filePath.lastIndexOf("/");
  const base = (slash === -1 ? filePath : filePath.slice(slash + 1)).toLowerCase();
  return base.startsWith("readme");
}

// partitionRetiredFiles separates deleted legacy tests/fixtures and CI/README
// files from other retired paths so the owner explicitly reviews sensitive removals.
export function partitionRetiredFiles(paths: readonly string[]): PartitionedRetiredFiles {
  const tests: string[] = [];
  const repoFiles: string[] = [];
  const other: string[] = [];
  for (const file of paths) {
    if (isRetiredTestOrFixturePath(file)) tests.push(file);
    else if (isRetiredWorkflowOrDocPath(file)) repoFiles.push(file);
    else other.push(file);
  }
  return { tests, repoFiles, other };
}

// requiresDeliberateCleanupConfirmation reports whether the owner must confirm
// retired legacy tests, fixtures, workflows, or READMEs before applying cleanup.
export function requiresDeliberateCleanupConfirmation(candidate: LegacyCleanupCandidate): boolean {
  const grouped = partitionRetiredFiles(candidate.retired_files);
  return grouped.tests.length > 0 || grouped.repoFiles.length > 0;
}

// cleanupConfirmationLabel explains exactly which sensitive retired paths the
// owner is confirming before approving a legacy cleanup candidate.
export function cleanupConfirmationLabel(candidate: LegacyCleanupCandidate): string {
  const grouped = partitionRetiredFiles(candidate.retired_files);
  if (grouped.tests.length > 0 && grouped.repoFiles.length > 0) {
    return "I reviewed the diff, the retired tests and fixtures, and the retired workflows or README files.";
  }
  if (grouped.tests.length > 0) {
    return "I reviewed the diff and the retired tests and fixtures.";
  }
  return "I reviewed the diff and the retired workflows or README files.";
}

// cleanupConfirmationKey binds the owner's deliberate confirmation to one exact
// cleanup check, so a recheck of the same commit resets it.
export function cleanupConfirmationKey(cleanup: LegacyCleanup): string | null {
  if (cleanup.candidate === undefined) return null;
  return `${cleanup.cleanup_id}:${cleanup.candidate.commit}:${cleanup.candidate.module_check.op_id}`;
}

// isActiveLegacyCleanup reports whether a saved legacy cleanup attempt is still
// in progress or waiting for owner review/recovery (excluding settled records).
export function isActiveLegacyCleanup(cleanup: LegacyCleanup | undefined): cleanup is LegacyCleanup {
  return cleanup !== undefined && cleanup.state !== "merged" && cleanup.state !== "discarded";
}

// canDiscardLegacyCleanup reports whether the owner can discard the cleanup now.
export function canDiscardLegacyCleanup(cleanup: LegacyCleanup): boolean {
  return cleanup.state !== "merging" && cleanup.state !== "merged" &&
    cleanup.state !== "discarded" && (cleanup.state !== "discarding" || cleanup.message !== undefined);
}

// migrationHoldsComposer reports whether an active migration holds the Work
// new-request composer: during first use (adoption present), while a migration
// is actively designing, or after a migration has landed for legacy cleanup.
// After another change merges (adoption absent) and an unframed migration sits
// pending, Work keeps the normal established composer for unrelated requests.
export function migrationHoldsComposer(
  workspace: Pick<WorkspaceOverview, "adoption" | "migration">,
): boolean {
  const migration = workspace.migration;
  if (migration === undefined) return false;
  return workspace.adoption !== undefined ||
    migration.migration_commit !== undefined ||
    migration.state === "cleanup" ||
    migration.state === "designing";
}

// migrationOffersImportReview reports whether the server offers choices for this saved migration.
export function migrationOffersImportReview(migration: RepositoryMigration | undefined): boolean {
  return migration?.state === "review_service_imports" || migration?.state === "unowned_files";
}

// migrationStatusSummary pairs each migration action with its evidence. The
// current failed check can be newer than the checkout expected by the migration.
// established is true once the project's first change has merged (no first-use
// adoption remains), so standalone migration copy never suggests starting a new
// migration on the moved checkout.
export function migrationStatusSummary(
  migration: RepositoryMigration,
  failedBaselineCommit?: string,
  established = false,
): MigrationStatusSummary {
  const startShort = shortCommit(migration.starting_commit) ?? migration.starting_commit;
  const checkedShort = shortCommit(failedBaselineCommit ?? migration.checkout_commit);
  const migrationShort = shortCommit(migration.migration_commit);
  const featureShort = shortCommit(migration.feature_commit);
  const standalone = migration.feature_change_id === undefined;
  switch (migration.state) {
    case "waiting_for_baseline":
      if (failedBaselineCommit !== undefined) {
        return {
          badgeVariant: "warning",
          badgeLabel: "Tests failed",
          detail: `Baseline tests failed on commit ${checkedShort}. Fix the failing tests to continue.`,
        };
      }
      // The repository card beside this one names the check that holds
      // the migration, so this card names none.
      return {
        badgeVariant: "accent",
        badgeLabel: "Waiting for checks",
        detail: `${standalone ? "" : "Your request is saved. "}Highbay can plan the migration after the repository checks pass.`,
      };
    case "waiting_for_architect":
      return {
        badgeVariant: "accent",
        badgeLabel: "Starting migration",
        detail: `Baseline tests passed on commit ${startShort}. Next, the Architect opens a migration to preserve existing behavior.${standalone ? "" : " Your feature stays queued."}`,
      };
    case "ready_to_plan":
      // The detail sits beside Request migration plan, and beside Stop
      // migration while the owner may still withdraw the migration.
      return {
        badgeVariant: "accent",
        badgeLabel: "Ready to plan",
        detail: "The Architect drafts a plan for your review before any code changes." +
          (standalone ? "" : " Your feature stays queued.") +
          (migration.can_stop ? (established ? " Stopping withdraws this migration and keeps the check results." : " Stopping returns to the opening choices and keeps the check results.") : ""),
      };
    case "retry_architect":
      return {
        badgeVariant: "warning",
        badgeLabel: "Needs retry",
        detail: `Highbay could not confirm that the Architect received the migration notice for commit ${startShort}. Retry notifying the Architect to continue.`,
      };
    case "unowned_files":
      return {
        badgeVariant: "warning",
        badgeLabel: "Files need a service",
        detail: standalone
          ? established
            ? "Some Go files are outside every service in your design. Give each file a service or remove it, or stop this migration."
            : "Some Go files are outside every service in your design. Give each file a service or remove it, then commit. Stop this migration to start on the new commit."
          : "Tests passed, but some Go files are outside every service in your design, so the migration can't start. Your request stays saved. Give each file a service or delete it, then commit, or leave the existing exceptions as is.",
      };
    case "review_service_imports":
      return {
        badgeVariant: "warning",
        badgeLabel: "Review boundaries",
        detail: `Baseline tests passed on commit ${checkedShort}. ${standalone
          ? established ? "Stop this migration if you no longer want to continue it." : "Stop this migration and review the current imports before starting again."
          : "Review the existing imports to continue."}`,
      };
    case "restart":
      return {
        badgeVariant: "accent",
        badgeLabel: "Ready to restart",
        detail: `Baseline tests passed on commit ${checkedShort}. Restart migration on this commit.`,
      };
    case "designing":
      return {
        badgeVariant: "accent",
        badgeLabel: standalone ? "Planning migration" : "Migrating first",
        detail: standalone ? "Open the migration to see the design for preserving existing behavior."
          : "Highbay is moving existing behavior onto the Golden Path. Your feature request stays queued until the migration lands and cleanup settles.",
      };
    case "cleanup":
      return {
        badgeVariant: "warning",
        badgeLabel: "Legacy cleanup",
        detail: `The Golden Path migration landed${migrationShort === undefined ? "" : ` at commit ${migrationShort}`} on ${migration.target_branch}. Review legacy files for cleanup, or keep them${standalone ? "" : " and start your queued feature"}.`,
      };
    case "checkout_changed": {
      const unframedQueuedFeature = !standalone && migration.migration_commit === undefined;
      return {
        badgeVariant: "warning",
        badgeLabel: unframedQueuedFeature ? "Checkout changed" : "Branch moved",
        detail: migration.cleanup?.candidate !== undefined
          ? "Your repository checkout moved away from the commit recorded for this migration. Any checked cleanup evidence remains available to inspect below."
          : migration.migration_commit === undefined
            ? standalone
              ? established
                ? "Switch back to the checked branch and commit, or stop this migration."
                : "Switch to the checked branch and commit, or stop this migration and start on the current checkout."
              : "Your request stays saved until this checkout matches the migration’s original Go module and branch."
            : "Your repository checkout moved away from the commit recorded for this migration.",
      };
    }
    case "original_folder_required":
      return {
        badgeVariant: "warning",
        badgeLabel: "Original folder required",
        detail: standalone ? "Restore the project folder to continue this migration." : "Your request and cleanup results are saved.",
      };
    case "module_changed":
      return {
        badgeVariant: "warning",
        badgeLabel: "Module changed",
        detail: migration.cleanup?.candidate !== undefined
          ? standalone
            ? "Any checked cleanup evidence remains available to inspect below."
            : "Your request and checked cleanup evidence stay saved."
          : standalone
            ? migration.can_stop
              ? "Stop this migration if you no longer want to continue it."
              : "This migration stays saved until the original module is restored."
            : "Your request stays saved.",
      };
    case "ready":
      if (standalone) return { badgeVariant: "success", badgeLabel: "Complete", detail: "Migration and legacy cleanup are complete." };
      if (migration.migration_commit === undefined) {
        return {
          badgeVariant: "success",
          badgeLabel: "Ready for feature",
          detail: `Tests passed on commit ${featureShort ?? migration.target_branch} with no service boundary exceptions left, so no migration is needed. Start designing your saved feature request now.`,
        };
      }
      return {
        badgeVariant: "success",
        badgeLabel: "Ready for feature",
        detail: featureShort !== undefined
          ? `Migration and legacy cleanup settled on commit ${featureShort} (${migration.target_branch}). Start designing your saved feature request now.`
          : `Migration and legacy cleanup settled on ${migration.target_branch}. Start designing your saved feature request now.`,
      };
    case "stopped":
      return { badgeVariant: "default", badgeLabel: "Stopped", detail: "The migration stopped before framing." };
  }
}

// cleanupStatusSummary describes one legacy cleanup and its current approval eligibility.
export function cleanupStatusSummary(
  cleanup: LegacyCleanup,
  targetBranch: string,
  canApprove: boolean,
): MigrationStatusSummary {
  const baseShort = shortCommit(cleanup.base_commit) ?? cleanup.base_commit;
  const candidateShort = shortCommit(cleanup.candidate?.commit);
  switch (cleanup.state) {
    case "preparing":
      return {
        badgeVariant: "accent",
        badgeLabel: "Preparing",
        detail: `Creating an isolated worktree and branch from migration commit ${baseShort} on ${targetBranch} without modifying your working tree.`,
      };
    case "working":
      if (cleanup.worker_action !== "none") {
        return {
          badgeVariant: "warning",
          badgeLabel: "Worker stopped",
          detail: cleanup.message ??
            "The legacy cleanup worker stopped before finishing. Resume cleanup to continue from the isolated worktree, or discard it to keep your migration intact.",
        };
      }
      return {
        badgeVariant: "accent",
        badgeLabel: "Cleaning up legacy code",
        detail: cleanup.message ??
          `The cleanup worker is retiring superseded pre-migration files on an isolated branch from commit ${baseShort}.`,
      };
    case "checking":
      return {
        badgeVariant: "accent",
        badgeLabel: "Checking module tests",
        detail: `Running Go module tests on isolated cleanup commit ${candidateShort ?? "latest"} and verifying only pre-migration files outside protected Golden Path paths were removed.`,
      };
    case "verifying_story":
      return {
        badgeVariant: "accent",
        badgeLabel: "Verifying migration Story",
        detail: "Replaying the accepted migration Story and test suite against the updated project.",
      };
    case "ready_for_approval":
      if (canApprove) {
        return {
          badgeVariant: "success",
          badgeLabel: "Ready to review",
          detail: `Review the retired files and diff before applying the cleanup to ${targetBranch}.`,
        };
      }
      return {
        badgeVariant: "warning",
        badgeLabel: "Cannot approve",
        detail: `Cleanup commit ${candidateShort ?? ""} was checked, but it cannot be applied onto ${targetBranch} right now.`,
      };
    case "merging":
      return {
        badgeVariant: "accent",
        badgeLabel: "Applying cleanup",
        detail: `Fast-forwarding ${targetBranch} to commit ${candidateShort ?? ""} and unblocking your saved feature request.`,
      };
    case "discarding":
      return {
        badgeVariant: "outline",
        badgeLabel: "Discarding",
        detail: "Stopping the legacy cleanup worker and keeping its folder and branch in Discarded repairs without modifying your landed migration.",
      };
    case "interrupted":
      return {
        badgeVariant: "warning",
        badgeLabel: "Interrupted",
        detail: cleanup.message ?? "The server stopped while legacy cleanup was running. Resume or discard the cleanup.",
      };
    case "setup_failed":
      return {
        badgeVariant: "warning",
        badgeLabel: "Setup failed",
        detail: cleanup.message ?? "Highbay could not prepare the legacy cleanup worker. Retry or discard this cleanup.",
      };
    case "merged":
      return {
        badgeVariant: "success",
        badgeLabel: "Applied",
        detail: `Applied cleanup commit ${candidateShort ?? ""} onto ${targetBranch}.`,
      };
    case "discarded":
      return {
        badgeVariant: "outline",
        badgeLabel: "Discarded",
        detail: "This cleanup was discarded without modifying your landed migration.",
      };
  }
}

// cleanupStoryCheckSummary explains the accepted migration Story replay verdict.
export function cleanupStoryCheckSummary(candidate: LegacyCleanupCandidate): CleanupStoryCheckSummary {
  switch (candidate.story_state) {
    case "not_started":
      return {
        badgeVariant: "outline",
        badgeLabel: "Waiting",
        detail: "Accepted migration Story verification starts after Go module tests pass.",
      };
    case "running":
      return {
        badgeVariant: "accent",
        badgeLabel: "Running",
        detail: "Replaying the accepted migration Story and test suite against the cleaned-up commit.",
      };
    case "passed":
      return {
        badgeVariant: "success",
        badgeLabel: "Passed",
        detail: "The accepted migration Story and test suite passed unchanged after the old files were retired.",
      };
    case "failed":
      return {
        badgeVariant: "destructive",
        badgeLabel: "Failed",
        detail: "The accepted migration Story failed on this cleanup commit. Inspect the verification report before continuing.",
      };
    case "interrupted":
      return {
        badgeVariant: "warning",
        badgeLabel: "Interrupted",
        detail: "The accepted migration Story verification stopped before completing a verdict.",
      };
  }
}

// migrationHeadingForBrief returns the Discover Saved Brief headline when a
// migrate-first workflow owns the queued feature's next step.
export function migrationHeadingForBrief(
  migration: RepositoryMigration,
  actions: WorkspaceChange["actions"],
  baselineFailed = false,
): string {
  if (actions.start && migration.state === "ready") {
    return migration.migration_commit === undefined
      ? "No migration needed — ready to start your request"
      : "Migration complete";
  }
  if (actions.start && migration.state === "restart") {
    return "Restart migration on the passing commit";
  }
  switch (migration.state) {
    case "waiting_for_baseline":
      return baselineFailed
        ? "Fix failing baseline tests before migrating"
        : "Checking baseline tests before migrating";
    case "waiting_for_architect":
      return "Starting Golden Path migration first";
    case "ready_to_plan":
      return "Ready to plan the Golden Path migration";
    case "retry_architect":
      return "Could not confirm migration delivery to the Architect";
    case "restart":
      return "Restart migration on the passing commit";
    case "review_service_imports":
      return "Review existing service boundaries";
    case "unowned_files":
      return "Give every Go file a service before migrating";
    case "designing":
      return "Migrating existing system to Golden Path first";
    case "checkout_changed":
      return migration.migration_commit === undefined
        ? "Return to the migration checkout to continue"
        : "Switch back to the migration branch to continue";
    case "original_folder_required":
      return "Restore the original project folder to continue";
    case "module_changed":
      return "Restore the original Go module to continue";
    case "cleanup": {
      const cleanup = migration.cleanup;
      if (isActiveLegacyCleanup(cleanup)) {
        if (cleanup.state === "ready_for_approval") {
          return cleanup.approval.type === "available"
            ? "Review legacy cleanup before starting your request"
            : "Legacy cleanup cannot be applied yet";
        }
        if (cleanup.state === "setup_failed" || cleanup.state === "interrupted" ||
          (cleanup.state === "working" && cleanup.worker_action !== "none")) {
          return "Legacy cleanup needs attention";
        }
        return "Cleaning up legacy code before starting your request";
      }
      return "Migration landed — review legacy cleanup before starting";
    }
    case "ready":
      return migration.migration_commit === undefined
        ? "No migration needed — ready to start your request"
        : "Migration finished — ready to start your request";
    case "stopped":
      return "Migration stopped";
  }
}

// migrationRowLabel returns the row label shown in Requests and designs for a feature held by
// a migrate-first repository migration.
export function migrationRowLabel(
  migration: RepositoryMigration,
  actions: WorkspaceChange["actions"],
  testRepair?: TestRepair,
  baselineFailed = false,
): string {
  if (actions.start && migration.state === "ready") return "Ready to start";
  if (actions.start && migration.state === "restart") return "Restart migration";
  if (actions.notice === "retry" || migration.state === "retry_architect") return "Needs retry";
  switch (migration.state) {
    case "waiting_for_baseline":
      return repairRowLabel(testRepair) ?? (baselineFailed ? "Fix baseline tests" : "Waiting for baseline");
    case "waiting_for_architect":
      return "Starting migration";
    case "ready_to_plan":
      return "Ready to plan";
    case "restart":
      return "Restart migration";
    case "review_service_imports":
      return "Review existing service boundaries";
    case "unowned_files":
      return "Files need a service";
    case "designing":
      return "Migrating first";
    case "checkout_changed":
      return migration.migration_commit === undefined ? "Checkout changed" : "Branch moved";
    case "original_folder_required":
      return "Original folder required";
    case "module_changed":
      return "Module changed";
    case "stopped":
      return "Migration stopped";
    case "cleanup": {
      const cleanup = migration.cleanup;
      if (isActiveLegacyCleanup(cleanup)) {
        if (cleanup.state === "ready_for_approval") {
          return cleanup.approval.type === "available" ? "Review legacy cleanup" : "Cleanup blocked";
        }
        if (cleanup.state === "setup_failed" || cleanup.state === "interrupted" ||
          (cleanup.state === "working" && cleanup.worker_action !== "none")) {
          return "Cleanup needs attention";
        }
        if (cleanup.state === "merging") return "Applying cleanup";
        if (cleanup.state === "discarding") return "Discarding cleanup";
        return "Cleaning up legacy code";
      }
      return "Legacy cleanup";
    }
    case "ready":
      return "Ready to start";
  }
}
