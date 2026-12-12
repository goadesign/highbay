// Pure presentation helpers for isolated baseline test repairs in Discover.
import type {
  RepairCandidate, RepairCheck, RepairFileChange, TestRepair, WorkspaceAdoption,
} from "../types";
import { shortCommit, type AdoptionBadgeVariant } from "./adoption";

export interface RepairDiffState {
  open: boolean;
  kind: "repair" | "cleanup";
  subjectID: string | null;
  candidateCommit: string | null;
  loading: boolean;
  text: string;
  nextCursor: string | undefined;
  error: string | null;
  staleCandidate: boolean;
}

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

// canStartTestRepair reports whether Discover should offer starting a new
// baseline test repair against the current failed commit.
export function canStartTestRepair(
  adoption: WorkspaceAdoption | undefined,
  repair: TestRepair | undefined,
): boolean {
  if (adoption === undefined || adoption.repository.commit === undefined) return false;
  if (adoption.next_action !== "fix_tests") return false;
  return !isActiveTestRepair(repair);
}

// canDiscardTestRepair reports whether the owner can discard the repair now.
export function canDiscardTestRepair(repair: TestRepair): boolean {
  return repair.state !== "merging" && repair.state !== "merged" &&
    repair.state !== "discarding" && repair.state !== "discarded";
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

// requiresDeliberateRepairConfirmation reports whether the owner must explicitly
// acknowledge changed tests/fixtures or diverging original tests before approving.
export function requiresDeliberateRepairConfirmation(candidate: RepairCandidate): boolean {
  const hasTestChanges = candidate.changed_files.some((file) => file.category === "test");
  return hasTestChanges || originalProofDiverged(candidate.original_test_proof);
}

// repairConfirmationKey binds the owner's deliberate acknowledgement checkbox
// to one exact repair attempt and candidate commit so a new candidate resets it.
export function repairConfirmationKey(repair: TestRepair): string | null {
  if (repair.candidate === undefined) return null;
  return `${repair.repair_id}:${repair.candidate.commit}`;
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

// repairStatusSummary describes the overall lifecycle state of a TestRepair.
export function repairStatusSummary(repair: TestRepair): RepairStatusSummary {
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
            "The repair worker stopped before finishing. Resume repair to continue from the isolated worktree, or discard it to clean up.",
        };
      }
      return {
        badgeVariant: "accent",
        badgeLabel: "Fixing tests",
        detail: repair.message ??
          `The repair worker is fixing the failing tests on an isolated branch from commit ${baseShort} on ${repair.target_branch}.`,
      };
    case "checking":
      return {
        badgeVariant: "accent",
        badgeLabel: "Checking fix",
        detail: repair.candidate?.original_test_proof?.state === "running"
          ? `Candidate tests passed on commit ${candidateShort ?? "latest"}. Now running the starting commit’s unmodified tests and fixtures against the fix.`
          : `Running candidate tests on isolated commit ${candidateShort ?? "latest"} and capturing the full diff.`,
      };
    case "ready_for_approval":
      if (repair.approval.type === "available") {
        return {
          badgeVariant: "success",
          badgeLabel: "Ready to review",
          detail: `Review the candidate diff and both test results before merging commit ${candidateShort ?? ""} onto ${repair.target_branch}.`,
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
        badgeLabel: "Merging fix",
        detail: `Fast-forwarding ${repair.target_branch} to commit ${candidateShort ?? ""} and recording its passing baseline.`,
      };
    case "discarding":
      return {
        badgeVariant: "outline",
        badgeLabel: "Discarding",
        detail: "Stopping the repair worker and removing its isolated branch and worktree.",
      };
    case "interrupted":
      return {
        badgeVariant: "warning",
        badgeLabel: "Interrupted",
        detail: repair.message ?? "The server stopped while this baseline repair was running. Resume or discard the repair.",
      };
    case "setup_failed":
      return {
        badgeVariant: "warning",
        badgeLabel: "Setup failed",
        detail: repair.message ?? "Highbay could not prepare the repair worker. Retry or discard this repair.",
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
        detail: "This repair was discarded without modifying your branch.",
      };
  }
}

// repairCheckSummary explains either the candidate's own test run or the
// starting commit's unmodified tests run against the candidate production code.
export function repairCheckSummary(
  check: RepairCheck,
  kind: "candidate" | "original",
  baseCommit?: string,
): RepairCheckSummary {
  const baseShort = shortCommit(baseCommit);
  const subject = kind === "candidate"
    ? "Candidate tests"
    : baseShort === undefined
      ? "Original tests and fixtures"
      : `Unmodified tests and fixtures from commit ${baseShort}`;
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
        detail: kind === "candidate"
          ? "All tests in the candidate commit passed."
          : `${subject} all passed unchanged against the candidate production code.`,
      };
    case "failed":
      return {
        badgeVariant: kind === "original" ? "warning" : "destructive",
        badgeLabel: "Tests failed",
        detail: check.message ?? (kind === "original"
          ? `${subject} failed against the candidate production code. Review why existing expectations changed.`
          : "Some tests in the candidate commit still failed."),
      };
    case "build_failed":
      return {
        badgeVariant: kind === "original" ? "warning" : "destructive",
        badgeLabel: "Does not build",
        detail: check.message ?? (kind === "original"
          ? `${subject} do not build against the candidate production code (for example, after an exported signature change).`
          : "Some packages in the candidate commit did not build."),
      };
    case "setup_failed":
      return {
        badgeVariant: "destructive",
        badgeLabel: kind === "original" ? "Incomplete proof" : "Setup failed",
        detail: check.message ?? (kind === "original"
          ? "Original tests could not complete their proof. This candidate cannot be approved until the proof finishes."
          : "Candidate tests could not run because the check environment failed."),
      };
    case "interrupted":
      return {
        badgeVariant: "warning",
        badgeLabel: "Interrupted",
        detail: check.message ?? `${subject} stopped before completing a verdict.`,
      };
  }
}

// repairHeadingForBrief returns the Discover Saved Brief headline when an
// active baseline repair owns the user's next step.
export function repairHeadingForBrief(repair: TestRepair): string {
  switch (repair.state) {
    case "ready_for_approval":
      return repair.approval.type === "available"
        ? "Review the baseline test fix before starting"
        : "Baseline test fix cannot be approved yet";
    case "merging":
      return "Applying the baseline test fix";
    case "discarding":
      return "Discarding the baseline test repair";
    case "setup_failed":
    case "interrupted":
      return "Baseline test repair needs attention";
    case "working":
      return repair.worker_action !== "none"
        ? "Baseline test repair needs attention"
        : "Fixing failing baseline tests before starting";
    case "preparing":
    case "checking":
    case "merged":
    case "discarded":
      return "Fixing failing baseline tests before starting";
  }
}

// repairRowLabel returns the Designing-band row status for a queued saved brief
// while an isolated baseline repair is active.
export function repairRowLabel(repair: TestRepair | undefined): string | undefined {
  if (!isActiveTestRepair(repair)) return undefined;
  switch (repair.state) {
    case "ready_for_approval":
      return repair.approval.type === "available" ? "Review test fix" : "Test fix blocked";
    case "setup_failed":
    case "interrupted":
      return "Test fix needs attention";
    case "merging":
      return "Merging test fix";
    case "discarding":
      return "Discarding test fix";
    case "working":
      return repair.worker_action !== "none" ? "Test fix needs attention" : "Fixing baseline tests";
    case "preparing":
    case "checking":
      return "Fixing baseline tests";
  }
}
