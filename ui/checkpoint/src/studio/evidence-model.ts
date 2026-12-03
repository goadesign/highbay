// evidence-model.ts decides what the Verification Evidence sheet shows for
// the change on the stage (the verification run of the agreed build that
// passed its checks, the approval of its candidate the Change Card records,
// or the approval it saved but could not verify) and the request the sheet
// sends to land the change. Which request follows the bar's
// status: a verified build is approved and merged, an approved one merged.
// The sheet supplies the fields of that request, or says why it cannot be
// sent yet; the server checks every field again.

import type {
  ApprovalItem,
  ApproveAndMergePayload,
  BuilderVerificationReport,
  UnverifiedApprovalItem,
  VerificationReviewResult,
  VerificationScenario,
  VerificationStatusResult,
} from "../types";
import { type StudioSubject, agreedBuild, coveringApproval, status } from "./studio-model";
import { plural } from "./words";

// Evidence is what the sheet shows: the run of the passed build when it is
// loaded, its report when the run completed, the approval of the passed
// candidate the Change Card records, the approval it saved but could not
// verify on this read, and the request offered to land the change.
export interface Evidence {
  readonly run: VerificationReviewResult | null;
  readonly report: BuilderVerificationReport | null;
  readonly approval: ApprovalItem | null;
  readonly unverified: UnverifiedApprovalItem | null;
  readonly offer: MergeOffer;
}

// MergeOffer is the request the sheet offers to land the change, with the
// fields it sends, or why it offers none. approve_and_merge records the
// user's approval of the report and merges; merge retries the merge of the
// approval on record.
export type MergeOffer =
  | { readonly kind: "approve_and_merge"; readonly request: MergeRequest }
  | { readonly kind: "merge"; readonly request: MergeRequest }
  | { readonly kind: "none"; readonly reason: string };

// MergeRequest holds the fields approve_and_merge and merge_change share:
// the revision agreed, the candidate commit that passed, the digest of the
// report approved, and the branch the change merges into.
export type MergeRequest = Readonly<ApproveAndMergePayload>;

// evidenceOf gathers the evidence of the subject's change. The run counts
// only when it verified the build that passed.
export function evidenceOf(subject: StudioSubject): Evidence {
  const { change } = subject;
  const taking = agreedBuild(subject)?.taking;
  const passed = taking?.state === "passed" ? taking : null;
  const review = subject.workspace?.verification ?? null;
  const run = passed !== null && review !== null && review.run_id === passed.run_id ? review : null;
  const report = run !== null && run.state.type === "completed" ? run.state.value.report : null;
  const approval = coveringApproval(subject) ?? null;
  const unverified = change?.unverified_approval ?? null;
  const shown = { run, report, approval, unverified };
  const none = (reason: string): Evidence => ({ ...shown, offer: { kind: "none", reason } });

  const current = status(subject);
  if (current.kind === "merged") {
    return none("The change is merged.");
  }
  if (change === null || passed === null || (current.kind !== "verified" && current.kind !== "approved")) {
    return none("The build has not passed its checks yet.");
  }
  const target = subject.workspace?.changes.target_branch;
  if (target === undefined) {
    return none("No branch is checked out in the project folder to merge into.");
  }
  const request = (digest: string): MergeRequest => ({
    request_revision: change.request_revision,
    candidate_commit: passed.candidate_commit,
    report_digest: digest,
    target_branch: target,
  });
  // Approved: the merge of the approval of this candidate is still to do.
  if (approval !== null) {
    return { ...shown, offer: { kind: "merge", request: request(approval.report_digest) } };
  }
  // Verified: the user approves the report of this build's run.
  if (run === null) {
    return none("The verification of this build is not loaded yet.");
  }
  if (!run.inputs_current) {
    return none("The agreed change or its tests changed since this run: verify the build again.");
  }
  const owner = run.review.approval;
  if (owner.state === "blocked" || owner.state === "unverified") {
    return none(owner.reason);
  }
  if (owner.state === "recorded") {
    return none("An approval of this build was just recorded: the page is catching up.");
  }
  if (subject.workspace?.changes.approval_available !== true) {
    return none("This server does not record approvals.");
  }
  if (report === null) {
    return none("The verification has not completed.");
  }
  return { ...shown, offer: { kind: "approve_and_merge", request: request(report.report_digest) } };
}

// runsOf returns the verification runs of the change on screen as the
// server listed them, or none while the page does not have them.
export function runsOf(subject: StudioSubject): readonly VerificationStatusResult[] {
  const runs = subject.workspace?.runs ?? null;
  const change = subject.change;
  return runs !== null && change !== null && runs.change_id === change.change_id ? runs.runs : [];
}

// mayChangeOnRead reports whether reading the evidence again may change what
// the sheet offers for a change not yet covered by a verified approval: a saved
// approval could not be verified on this read, or a passed build's review is
// not loaded, blocked, unverified, or just recorded. The page reads the subject
// again; the sheet cannot.
export function mayChangeOnRead(subject: StudioSubject): boolean {
  if (coveringApproval(subject) !== undefined) {
    return false;
  }
  if (subject.change?.unverified_approval != null) {
    return true;
  }
  const taking = agreedBuild(subject)?.taking;
  if (taking?.state !== "passed") {
    return false;
  }
  const review = subject.workspace?.verification ?? null;
  if (review === null || review.run_id !== taking.run_id) {
    return true;
  }
  const state = review.review.approval.state;
  return state === "blocked" || state === "unverified" || state === "recorded";
}

// runLabel names a run in the list of runs, in a few words: how it ended or
// stands, when it was accepted, and whether its inputs changed since.
export function runLabel(run: VerificationStatusResult): string {
  let words: string;
  switch (run.state.type) {
    case "running":
      words = "Being verified";
      break;
    case "not_completed":
      words = "Did not complete";
      break;
    case "completed":
      words = run.state.value.report.suite_failed ? "Suite failed" : run.state.value.report.passed ? "Passed" : "Failed";
      break;
  }
  return words + " · " + run.accepted_at + (run.inputs_current ? "" : " · outdated");
}

// fixRequest words, for the Architect, what a failed run found, by counts
// only: the names and checks of the scenarios are the Tester's holdout and
// never reach a coding agent. It is undefined for a run that did not fail.
export function fixRequest(run: VerificationStatusResult): string | undefined {
  if (run.state.type !== "completed" || run.state.value.report.passed) {
    return undefined;
  }
  const { counts, suite_failed } = run.state.value.report;
  return suite_failed
    ? "The verification run " + run.run_id + " failed: the test suite itself failed. Please help fix the change."
    : "The verification run " +
        run.run_id +
        " failed: " +
        (counts.required - counts.passed) +
        " of " +
        plural(counts.required, "required scenario", "required scenarios") +
        " did not pass. Please help fix the change.";
}

// OUTCOME_WORDS names how each scenario of a run ended.
export const OUTCOME_WORDS: Readonly<Record<VerificationScenario["outcome"], string>> = {
  passed: "Passed",
  failed: "Failed",
  not_run: "Not run",
  harness_error: "The test harness failed",
};

// verdictWords says where a verification run stands and, once it
// completed, how many of the required scenarios passed and where. A run on
// inputs that changed since says it is outdated.
export function verdictWords(run: VerificationStatusResult): string {
  const outdated = run.inputs_current ? "" : " (outdated)";
  switch (run.state.type) {
    case "running":
      return "Being verified since " + run.state.value.started_at + outdated + ".";
    case "not_completed":
      return "The verification did not complete at its " + run.state.value.stage + " step" + outdated + ": " + run.state.value.summary;
    case "completed": {
      const { report, environment } = run.state.value;
      if (report.suite_failed) {
        return "The test suite itself failed in " + environment + outdated + ".";
      }
      const counts = report.counts;
      return (
        (report.passed ? "Verified" : "Verification failed") +
        ": " +
        counts.passed +
        " of " +
        plural(counts.required, "required scenario", "required scenarios") +
        " passed in " +
        environment +
        outdated +
        "."
      );
    }
  }
}
