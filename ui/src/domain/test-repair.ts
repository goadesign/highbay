// Pure presentation helpers for isolated baseline test repairs in Discover.
import type {
  BaselineCheck, CheckedFileSource, GetTestRepairFileRequest, RepairCandidate, RepairCheck, RepairFileChange,
  RepairFileComparison, TestRepair, WorkspaceAdoption,
} from "../types";
import { checkoutSetupStep, shortCommit, type AdoptionBadgeVariant } from "./adoption";
import { runningCheckWaitLabel } from "./check-progress";
import { retryableRead, type Failure, type Outcome } from "../transport";

export interface RepairDiffState {
  open: boolean;
  kind: "repair" | "cleanup";
  subjectID: string | null;
  candidateCommit: string | null;
  checkOpID: string | null;
  opener?: HTMLElement;
  // moduleDirectory gives the checked module's folder once the first page arrives.
  moduleDirectory: string | null;
  // files are the candidate's saved files the owner can open from the patch.
  files: readonly ReviewedFile[];
  // source is the file open in place of the patch, read at the patch's commit.
  source: { file: ReviewedFile; read: CheckedFileSourceRead } | null;
  loading: boolean;
  text: string;
  nextCursor: string | undefined;
  error: ReviewReadFailure | null;
  staleCandidate: boolean;
}

// ReviewDiffProblem is the action available when the checked patch cannot be read.
export interface ReviewDiffProblem {
  message: string;
  action: "restore" | "restoring" | "read" | "refresh" | "files";
}

// ReviewReadFailure gives a reader the server's reason and whether it can
// repeat the same read without changing the review.
export interface ReviewReadFailure {
  message: string;
  retryable: boolean;
  details?: string;
}

// checkedSourceRead keeps a stale selection distinct from a Git read failure.
export function checkedSourceRead(result: Outcome<CheckedFileSource>): CheckedFileSourceRead {
  if (result.ok) return { status: "ready", file: result.result };
  if (result.status === 404 || result.status === 409) return { status: "stale" };
  return { status: "unavailable", ...reviewReadFailure(result) };
}

// reviewReadFailure preserves the reason and lets the owner repeat an I/O
// failure through the same read-only contract.
export function reviewReadFailure(result: Failure): ReviewReadFailure {
  const temporary = result.body !== undefined && "temporary" in result.body && result.body.temporary;
  return { message: result.message, retryable: retryableRead(result) || result.status === 500 || temporary };
}

// ReviewedFile is one file a checked candidate saved, by its module-relative
// path, and the commit its whole text is read from: the candidate's, or the
// starting commit for a deleted file, where it still exists.
export interface ReviewedFile {
  path: string;
  deleted: boolean;
  commit: string;
  change: RepairFileChange["change"];
}

// CheckedFileSourceRead stays attached to the selected file while its bytes load.
export type CheckedFileSourceRead =
  | { status: "loading" }
  | { status: "ready"; file: CheckedFileSource }
  | { status: "stale" }
  | ({ status: "unavailable" } & ReviewReadFailure);

// RepairFileState keeps each response attached to the exact file the owner selected.
export type RepairFileState = { selected: GetTestRepairFileRequest } & (
  | { status: "loading" | "stale" }
  | { status: "ready"; comparison: RepairFileComparison }
  | ({ status: "unavailable" } & ReviewReadFailure)
);

export interface RepairStatusSummary {
  badgeVariant: AdoptionBadgeVariant;
  badgeLabel: string;
  detail: string;
}

export interface RepairCheckSummary {
  badgeVariant: AdoptionBadgeVariant;
  badgeLabel: string;
  detail: string;
}

// RepairCheckKind identifies which test evidence the card presents.
export type RepairCheckKind = "candidate" | "original" | "shared";

export interface PartitionedRepairFiles {
  tests: RepairFileChange[];
  manifests: RepairFileChange[];
  production: RepairFileChange[];
}

// isActiveTestRepair reports whether a saved baseline repair is still active
// or waiting for owner review/recovery (excluding settled merged/discarded records).
export function isActiveTestRepair(repair: TestRepair | undefined): repair is TestRepair {
  return repair !== undefined && repair.state !== "merged" && repair.state !== "discarded";
}

// repairStartingBaseline returns the exact failed check the repair started from.
// A dependency update has no starting test output.
export function repairStartingBaseline(repair: TestRepair | undefined): BaselineCheck | undefined {
  return repair?.reason.type === "failed_baseline" ? repair.reason.value : undefined;
}

// earlierStartingBaselineForRequest identifies a retained starting check when
// the request is scoped to the repair's base or a fix that actually merged.
// The active repair panel and current baseline offer their own output.
export function earlierStartingBaselineForRequest(
  repair: TestRepair | undefined, savedCommit: string | undefined, current: BaselineCheck | undefined,
): BaselineCheck | undefined {
  if (repair?.state !== "merged" && repair?.state !== "discarded") return;
  if (savedCommit === undefined || current === undefined) return;
  const starting = repairStartingBaseline(repair);
  if (starting === undefined || starting.op_id === current.op_id) return;
  if (savedCommit === repair.base_commit || (repair.state === "merged" && savedCommit === repair.candidate?.commit)) {
    return starting;
  }
}

// discardedRepairNotice reports work the server had to leave behind after discard.
export function discardedRepairNotice(repair: TestRepair | undefined): string | undefined {
  return repair?.state === "discarded" ? repair.message : undefined;
}

// baselineRepairUnderway identifies the repair that is still fixing this checkout's failed tests.
export function baselineRepairUnderway(
  repair: TestRepair | undefined, adoption: WorkspaceAdoption | undefined,
): TestRepair | undefined {
  return repair?.reason.type === "failed_baseline" && adoption !== undefined && checkoutSetupStep(adoption) === "fix_tests" &&
    repair.base_commit === adoption.repository.commit &&
    repair.worker_action === "none" && repair.message === undefined &&
    (repair.state === "preparing" || repair.state === "working" || repair.state === "checking") ? repair : undefined;
}

// settledRepairForRequest matches the saved request's starting revision and the current checkout.
export function settledRepairForRequest(
  repair: TestRepair | undefined, currentCommit: string | undefined, savedCommit: string | undefined,
): TestRepair | undefined {
  if (repair === undefined || savedCommit !== repair.base_commit || currentCommit === undefined) return undefined;
  if (repair.state === "merged" && currentCommit === repair.candidate?.commit) return repair;
  if (repair.state === "discarded" && currentCommit === repair.base_commit) return repair;
  return undefined;
}

// canStartTestRepair reports whether Discover should offer starting a new
// baseline test repair against the current failed commit.
export function canStartTestRepair(
  adoption: WorkspaceAdoption | undefined,
  repair: TestRepair | undefined,
): boolean {
  if (adoption === undefined || adoption.repository.commit === undefined) return false;
  if (adoption.next_action !== "fix_tests" && adoption.next_action !== "prepare_dependency_update") return false;
  return !isActiveTestRepair(repair);
}

// canDiscardTestRepair reports whether the owner can discard the repair now.
export function canDiscardTestRepair(repair: TestRepair): boolean {
  return repair.state !== "merging" && repair.state !== "merged" &&
    repair.state !== "discarded" && (repair.state !== "discarding" || repair.message !== undefined);
}

// isRunningOriginalTestProof identifies a separate execution of the starting
// tests. A shared candidate verdict never starts a second count.
export function isRunningOriginalTestProof(repair: TestRepair | undefined): boolean {
  const operation = repair?.running_check?.op_id;
  return operation !== undefined && operation === repair?.candidate?.original_test_proof?.op_id;
}

// partitionRepairFiles groups changed candidate paths into tests/fixtures,
// dependency manifests, and production files without dropping any entry.
export function partitionRepairFiles(files: readonly RepairFileChange[]): PartitionedRepairFiles {
  const tests: RepairFileChange[] = [];
  const manifests: RepairFileChange[] = [];
  const production: RepairFileChange[] = [];
  for (const file of files) {
    if (file.category === "test") tests.push(file);
    else if (file.category === "manifest") manifests.push(file);
    else production.push(file);
  }
  return { tests, manifests, production };
}

// repairFileChangeLabel formats a file change kind for badges and lists.
export function repairFileChangeLabel(change: RepairFileChange["change"]): string {
  switch (change) {
    case "added":
      return "Added";
    case "modified":
      return "Modified";
    case "deleted":
      return "Deleted";
  }
}

// originalProofDiverged reports whether the starting commit's unmodified tests
// failed or failed to build against the candidate production code.
export function originalProofDiverged(proof: RepairCheck | undefined): boolean {
  return proof !== undefined && (proof.state === "failed" || proof.state === "build_failed");
}

// sharedOriginalTestProof identifies original coverage from the candidate's
// own execution. Historic and distinct runs have separate output IDs.
export function sharedOriginalTestProof(candidate: RepairCandidate | undefined): RepairCheck | undefined {
  const proof = candidate?.original_test_proof;
  return proof !== undefined && proof.op_id === candidate?.candidate_check.op_id ? proof : undefined;
}

// requiresDeliberateRepairConfirmation reports whether the owner must explicitly
// acknowledge changed tests/fixtures or diverging original tests before approving.
export function requiresDeliberateRepairConfirmation(candidate: RepairCandidate): boolean {
  const hasTestChanges = candidate.changed_files.some((file) => file.category === "test");
  return hasTestChanges || originalProofDiverged(candidate.original_test_proof);
}

// repairConfirmationKey binds the owner's deliberate acknowledgement checkbox
// to one exact check, so a recheck of the same commit resets it.
export function repairConfirmationKey(repair: TestRepair): string | null {
  if (repair.candidate === undefined) return null;
  return `${repair.repair_id}:${repair.candidate.commit}:${repair.candidate.candidate_check.op_id}`;
}

// repairConfirmationLabel explains exactly what the owner is confirming before
// approving a candidate that touched tests/fixtures or diverged from original tests.
export function repairConfirmationLabel(candidate: RepairCandidate): string {
  const hasTestChanges = candidate.changed_files.some((file) => file.category === "test");
  const diverged = originalProofDiverged(candidate.original_test_proof);
  if (hasTestChanges && diverged) {
    return "I reviewed the diff, the changed tests and fixtures, and why the original tests did not pass.";
  }
  if (hasTestChanges) {
    return "I reviewed the diff and the changed tests and fixtures.";
  }
  return "I reviewed the diff and why the original tests did not pass.";
}

// repairStatusSummary describes the repair and uses the review's current approval eligibility.
export function repairStatusSummary(repair: TestRepair, canApprove: boolean): RepairStatusSummary {
  const dependencyUpdate = repair.reason.type === "dependency_floor";
  const workName = dependencyUpdate ? "update" : "repair";
  const mergeName = dependencyUpdate ? "update" : "fix";
  const baseShort = shortCommit(repair.base_commit) ?? repair.base_commit;
  const candidateShort = shortCommit(repair.candidate?.commit);
  switch (repair.state) {
    case "preparing":
      return {
        badgeVariant: "accent",
        badgeLabel: "Preparing",
        detail: `Creating an isolated worktree and branch from commit ${baseShort} on ${repair.target_branch} without changing your working tree.`,
      };
    case "working":
      if (repair.worker_action !== "none") {
        return {
          badgeVariant: "warning",
          badgeLabel: "Worker stopped",
          detail: repair.message ??
            `The ${workName} worker stopped before finishing. Resume the ${workName} to continue from the isolated worktree, or discard it to keep its folder and branch in Discarded repairs.`,
        };
      }
      return {
        badgeVariant: "accent",
        badgeLabel: dependencyUpdate ? "Preparing update" : "Fixing tests",
        detail: repair.message ?? (dependencyUpdate
          ? "A separate agent is preparing the dependency update on an isolated branch."
          : `The repair worker is fixing the failing tests on an isolated branch from commit ${baseShort} on ${repair.target_branch}.`),
      };
    case "checking":
      return {
        badgeVariant: "accent",
        badgeLabel: dependencyUpdate ? "Checking update" : "Checking fix",
        detail: repair.candidate?.original_test_proof?.state === "running"
          ? `Tests in the ${mergeName} passed on commit ${candidateShort ?? "latest"}. Highbay is now running the original tests and fixtures against the ${mergeName}.`
          : dependencyUpdate
            ? `Highbay evaluates the committed design before running tests on commit ${candidateShort ?? "latest"}.`
            : `Running the tests in the fix on isolated commit ${candidateShort ?? "latest"} and saving the full diff.`,
      };
    case "ready_for_approval":
      if (canApprove) {
        return {
          badgeVariant: "success",
          badgeLabel: "Ready to review",
          detail: `Review the candidate diff and ${dependencyUpdate ? "design and test results" : "test results"} before merging commit ${candidateShort ?? ""} onto ${repair.target_branch}.`,
        };
      }
      return {
        badgeVariant: "warning",
        badgeLabel: "Cannot approve",
        detail: `Candidate commit ${candidateShort ?? ""} was checked, but it cannot be merged onto ${repair.target_branch} right now.`,
      };
    case "merging":
      return {
        badgeVariant: "accent",
        badgeLabel: `Merging ${mergeName}`,
        detail: `Fast-forwarding ${repair.target_branch} to commit ${candidateShort ?? ""} and recording its passing baseline.`,
      };
    case "discarding":
      return {
        badgeVariant: "outline",
        badgeLabel: "Discarding",
        detail: `Stopping the ${workName} worker and keeping its folder and branch in Discarded repairs.`,
      };
    case "interrupted":
      return {
        badgeVariant: "warning",
        badgeLabel: "Interrupted",
        detail: repair.message ?? `The server stopped while this ${workName} was running. Resume or discard the ${workName}.`,
      };
    case "setup_failed":
      return {
        badgeVariant: "warning",
        badgeLabel: "Setup failed",
        detail: repair.message ?? `Highbay could not prepare the ${workName} worker. Retry or discard this ${workName}.`,
      };
    case "merged":
      return {
        badgeVariant: "success",
        badgeLabel: "Merged",
        detail: `Merged commit ${candidateShort ?? ""} onto ${repair.target_branch}.`,
      };
    case "discarded":
      return {
        badgeVariant: "outline",
        badgeLabel: "Discarded",
        detail: `This ${workName} was discarded without modifying your branch.`,
      };
  }
}

// repairCheckSummary describes the evidence and any missing original coverage.
export function repairCheckSummary(
  check: RepairCheck,
  kind: RepairCheckKind,
  commit: string,
): RepairCheckSummary {
  const checked = shortCommit(commit);
  const subject = kind === "original"
    ? `The original tests from commit ${checked}`
    : `Tests on commit ${checked}`;
  switch (check.state) {
    case "running":
      return {
        badgeVariant: "accent",
        badgeLabel: "Running",
        detail: `${subject} are running.`,
      };
    case "passed":
      return {
        badgeVariant: "success",
        badgeLabel: "Passed",
        detail: kind === "shared" ? "One run passed using the original tests and fixtures."
          : kind === "original" ? `${subject} passed against the fix.` : `${subject} passed.`,
      };
    case "failed":
    case "build_failed":
      return {
        badgeVariant: kind === "original" ? "warning" : "destructive",
        badgeLabel: check.state === "failed" ? "Tests failed" : "Build failed",
        detail: kind === "original"
          ? `Used the original tests from commit ${checked}.`
          : `Tested commit ${checked}.`,
      };
    case "setup_failed":
      return {
        badgeVariant: "destructive",
        badgeLabel: kind === "candidate" ? "Check couldn’t finish" : "Incomplete proof",
        detail: kind === "shared"
          ? `The candidate tests passed. ${check.message ?? "Highbay could not verify coverage of the original test packages."}`
          : `${subject} did not produce a complete result.`,
      };
    case "interrupted":
      return {
        badgeVariant: "warning",
        badgeLabel: "Interrupted",
        detail: `${subject} stopped before a result was available.`,
      };
  }
}

// repairHeadingForBrief returns the Discover Saved Brief headline when an
// active repository repair owns the user's next step.
export function repairHeadingForBrief(repair: TestRepair): string {
  const update = repair.reason.type === "dependency_floor";
  switch (repair.state) {
    case "ready_for_approval":
      return update ? "Review the dependency update before starting" : "Review the baseline test fix before starting";
    case "merging":
      return update ? "Applying the dependency update" : "Applying the baseline test fix";
    case "discarding":
      return update ? "Discarding the dependency update" : "Discarding the baseline test repair";
    case "setup_failed":
    case "interrupted":
      return update ? "Dependency update needs attention" : "Baseline test repair needs attention";
    case "working":
      return repair.worker_action !== "none"
        ? update ? "Dependency update needs attention" : "Baseline test repair needs attention"
        : update ? "Preparing dependency update before starting" : "Fixing failing baseline tests before starting";
    case "checking":
      return runningCheckWaitLabel(update ? "dependency_update" : "repair", repair.running_check)
        ?? (update ? "Preparing dependency update before starting" : "Fixing failing baseline tests before starting");
    case "preparing":
    case "merged":
    case "discarded":
      return update ? "Preparing dependency update before starting" : "Fixing failing baseline tests before starting";
  }
}

// repairRowLabel returns the row status shown in Requests and designs for a queued saved brief
// while an isolated baseline repair is active.
export function repairRowLabel(repair: TestRepair | undefined): string | undefined {
  if (!isActiveTestRepair(repair)) return undefined;
  const update = repair.reason.type === "dependency_floor";
  switch (repair.state) {
    case "ready_for_approval":
      return repair.approval.type === "available"
        ? update ? "Review dependency update" : "Review test fix"
        : update ? "Dependency update blocked" : "Test fix blocked";
    case "setup_failed":
    case "interrupted":
      return update ? "Dependency update needs attention" : "Test fix needs attention";
    case "merging":
      return update ? "Merging dependency update" : "Merging test fix";
    case "discarding":
      return update ? "Discarding dependency update" : "Discarding test fix";
    case "working":
      if (repair.worker_action !== "none") return update ? "Dependency update needs attention" : "Test fix needs attention";
      return update ? "Preparing dependency update" : "Fixing baseline tests";
    case "checking":
      return runningCheckWaitLabel(update ? "dependency_update" : "repair", repair.running_check)
        ?? (update ? "Preparing dependency update" : "Fixing baseline tests");
    case "preparing":
      return update ? "Preparing dependency update" : "Fixing baseline tests";
  }
}
