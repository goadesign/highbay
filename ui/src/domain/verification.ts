// Verification decisions use the server's recorded suite and Story outcomes.
import type { VerificationReviewResult, VerificationRun } from "../types";

// verificationPassed combines the reported results and required Story tests.
export function verificationPassed(run: Pick<VerificationRun, "state">): boolean {
  return run.state.type === "completed" && run.state.value.report.passed &&
    run.state.value.missing_required_tests.length === 0;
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
