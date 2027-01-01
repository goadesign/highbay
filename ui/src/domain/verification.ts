// Verification decisions use the server's recorded suite and Story outcomes.
import type { LiveTargetTrialRef, VerificationAttempt, VerificationReviewResult, VerificationRun } from "../types";

// verificationPassed combines the reported results and required Story tests.
export function verificationPassed(run: Pick<VerificationRun, "state">): boolean {
  return run.state.type === "completed" && run.state.value.report.passed &&
    run.state.value.missing_required_tests.length === 0;
}

// resultKey identifies what a check or a running app ran: a commit with the
// tests of one build target. Two results can share a commit, so a commit alone
// never tells them apart. An app without a target matches no result.
export function resultKey({ candidate_commit, target_id }: Pick<LiveTargetTrialRef, "candidate_commit" | "target_id">): string {
  return `${target_id ?? "none"} ${candidate_commit}`;
}

// attemptMissingTestsOnly reports a Build attempt whose declared checks all
// passed while the suite left out required tests. No Builder has work:
// the server lists reported failures in failure_reasons and counts omitted
// tests separately, and every failed report has at least one reason. Such an
// attempt always carries its count.
export function attemptMissingTestsOnly<
  T extends Pick<VerificationAttempt, "state" | "failure_reasons" | "missing_required_test_count">,
>(attempt: T): attempt is T & { missing_required_test_count: number } {
  return attempt.state === "failed" && attempt.missing_required_test_count !== undefined &&
    attempt.failure_reasons.length === 0;
}

// requiredTestsMissingLabel counts the required tests a run left out, as
// Validate's heading, the top bar and the Build stage label it.
export function requiredTestsMissingLabel(count: number): string {
  return count === 1 ? "1 required test missing" : `${count} required tests missing`;
}

// missingTestsNoun names the tests a run left out inside a sentence, after
// "the": "the missing test" or "the 3 missing tests", on Build and Validate.
export function missingTestsNoun(count: number): string {
  return count === 1 ? "missing test" : `${count} missing tests`;
}

// verificationCanMerge accepts the server's approval observation. A recorded
// approval can be retried only for the current result or eligible earlier run.
export function verificationCanMerge(
  run: VerificationReviewResult, recordedForCurrent: boolean, earlierRunID: string | undefined,
): boolean {
  if (run.state.type !== "completed") return false;
  const approval = run.review.approval.state;
  return approval === "available" ||
    (approval === "recorded" && (recordedForCurrent || run.run_id === earlierRunID));
}
