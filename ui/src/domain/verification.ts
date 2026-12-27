// Verification decisions use the server's recorded suite and Story outcomes.
import type { VerificationAttempt, VerificationReviewResult, VerificationRun } from "../types";

// verificationPassed combines the reported results and required Story tests.
export function verificationPassed(run: Pick<VerificationRun, "state">): boolean {
  return run.state.type === "completed" && run.state.value.report.passed &&
    run.state.value.missing_required_tests.length === 0;
}

// attemptMissingTestsOnly reports a Build attempt whose declared checks all
// passed while the suite left out required tests. Only the Tester has work:
// the server lists reported failures in failure_reasons and counts omitted
// tests separately, and every failed report has at least one reason.
export function attemptMissingTestsOnly(
  attempt: Pick<VerificationAttempt, "state" | "failure_reasons" | "missing_required_test_count">,
): boolean {
  return attempt.state === "failed" && attempt.missing_required_test_count !== undefined &&
    attempt.failure_reasons.length === 0;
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
