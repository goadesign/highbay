// studio-model.ts decides what the Studio bar says about one subject: the
// design read from the repository, or one Change Card. It reads the Studio
// snapshot, the card, its build and the team as the server returned them and
// answers four questions: where the work stands, how the subject is labeled,
// what the status of the work is in one line, and which single button moves
// the work forward. Nothing here draws or fetches; the frame calls these
// functions on every snapshot.
//
// The server decides whether a change can be agreed to; these functions say
// the same thing ahead of the press so that the button is offered only when
// the press would be accepted.

import type {
  ApprovalItem,
  ChangeBuild,
  ChangeCardResult,
  ChangeList,
  LiveTargetStatus,
  ModelConnection,
  TestFindings,
  VerificationReviewResult,
  SkepticFindingItem,
  StudioDecisionItem,
  StudioSnapshotResult,
  TeamSnapshot,
} from "../types";
import { addresses, decisionSettled } from "./decisions";

// StartedBuild is a change's build once it has started.
export type StartedBuild = Extract<ChangeBuild["build"], { state: "started" }>;

// StudioSubject is everything the server returned about what the Studio
// shows. change and build are null when the Studio shows the repository
// without a Change Card open. workspace is null until the page has the
// project's list of changes.
export interface StudioSubject {
  readonly studio: StudioSnapshotResult;
  readonly change: ChangeCardResult | null;
  readonly build: ChangeBuild | null;
  readonly team: TeamSnapshot;
  readonly workspace: StudioWorkspace | null;
}

// StudioWorkspace is what the server returned about the project around the
// subject: every change with the build queue (list_changes), the live target
// the Builder started (get_live_target), the verification of the subject's
// build (review_verification), the Tester's latest findings
// (get_test_findings), and the model the live target uses
// (get_model_connection). A part the server has not returned is null.
export interface StudioWorkspace {
  readonly changes: ChangeList;
  readonly live: LiveTargetStatus | null;
  readonly verification: VerificationReviewResult | null;
  readonly findings: TestFindings | null;
  readonly model: ModelConnection | null;
}

// Lifecycle names where the work on the subject stands. The Studio shows a
// different surface for each:
//   welcome            nothing is designed yet and no change is open
//   first_frame        the flows of the change exist, its services do not yet
//   evaluation_failed  the latest draft does not evaluate; the last valid
//                      design stays on screen
//   open_decisions     the design evaluates and questions await the user
//   writing_specs      every question is answered; service specifications
//                      are still being written
//   updating           the draft is being evaluated, or the evaluation
//                      reported issues the Architect still has to resolve
//   ready              nothing is left before the user agrees
//   building           the user agreed; the build is queued, under way or
//                      was dropped
//   verified           the build passed its verification
export type Lifecycle =
  | "welcome"
  | "first_frame"
  | "evaluation_failed"
  | "open_decisions"
  | "writing_specs"
  | "updating"
  | "ready"
  | "building"
  | "verified";

// Status is the one line the bar says about the work. Before agreement it is
// the one thing still needed; after it, how far the build is and what became
// of its result. It is "none" when nothing is proposed and nothing is wrong.
export type Status =
  | { readonly kind: "none" }
  // The newest draft does not evaluate. architectWorking tells whether the
  // Architect is at work, which is who repairs it.
  | { readonly kind: "errors"; readonly errors: number; readonly architectWorking: boolean }
  | { readonly kind: "not_evaluated" }
  | { readonly kind: "updating" }
  | { readonly kind: "decisions"; readonly left: number }
  | { readonly kind: "drafting_services" }
  | { readonly kind: "writing_specs"; readonly done: number; readonly total: number }
  // The design evaluates with issues that keep it from being agreed to.
  | { readonly kind: "issues"; readonly count: number; readonly architectWorking: boolean }
  | { readonly kind: "skeptic_reviewing" }
  | { readonly kind: "ready" }
  | { readonly kind: "queued" }
  // progress is absent when the build is not divided by service.
  | { readonly kind: "building"; readonly progress?: BuildProgress }
  | { readonly kind: "dropped" }
  | { readonly kind: "verified" }
  // The approval is recorded and the merge is still to do.
  | { readonly kind: "approved" }
  | { readonly kind: "merged" };

// PrimaryAction is the single button of the bar. agree_without_review
// appears only when the Skeptic's review is the one thing still running:
// agreeing then waives that review and nothing else. merge appears when the
// approval is recorded and the merge did not go through with it.
export type PrimaryAction =
  | { readonly kind: "none" }
  | { readonly kind: "agree_and_build"; readonly enabled: boolean }
  | { readonly kind: "agree_without_review" }
  | { readonly kind: "approve_and_merge" }
  | { readonly kind: "merge" };

// SubjectBadge is the short label beside the system title that says what the
// user is looking at. detail spells the label out for a tooltip.
export interface SubjectBadge {
  readonly tone: "neutral" | "accent" | "success";
  readonly label: string;
  readonly detail: string;
}

// BuildProgress counts the services whose slice of the build passed its
// check among the services being built.
export interface BuildProgress {
  readonly checked: number;
  readonly total: number;
}

// lifecycle returns where the work on the subject stands. A draft that does
// not evaluate comes before everything else, because what is on screen is
// then the previous design and not the one being discussed.
export function lifecycle(subject: StudioSubject): Lifecycle {
  const { studio, change } = subject;
  if (change === null && studio.flows.length === 0 && studio.service_contracts.length === 0) {
    return "welcome";
  }
  if (studio.refresh_state === "failed") {
    return "evaluation_failed";
  }
  if (agreed(subject)) {
    return verifiedCommit(subject) === undefined && !merged(subject) ? "building" : "verified";
  }
  if (studio.service_contracts.length === 0) {
    return "first_frame";
  }
  if (decisionsLeft(studio) > 0) {
    return "open_decisions";
  }
  const specs = specProgress(studio);
  if (specs.done < specs.total) {
    return "writing_specs";
  }
  if (studio.refresh_state !== "succeeded" || studio.diagnostics.length > 0) {
    return "updating";
  }
  return "ready";
}

// openDecisions returns the decisions the user has not settled: those with no
// answer, and those whose answer is a draft, waits for the Architect, was
// overtaken by a change to the options, or was replaced without a later
// settled decision taking its place.
export function openDecisions(studio: StudioSnapshotResult): StudioDecisionItem[] {
  return studio.decisions.filter((decision) => !decisionSettled(studio, decision.key));
}

// unsettledReviewNotes returns the review notes that need a decision and
// have none: not dismissed with a reason, and not addressed by a decision of
// the design. A note addressed by a decision is settled with that decision.
export function unsettledReviewNotes(studio: StudioSnapshotResult): SkepticFindingItem[] {
  return studio.skeptic_findings.filter(
    (finding) =>
      finding.status === "needs_decision" &&
      finding.dismissed_reason === undefined &&
      !studio.decisions.some((decision) => addresses(decision, finding))
  );
}

// decisionsLeft counts what still awaits the user's decision: the open
// decisions of the design and the review notes that need a decision and
// have none. It is the only such count the Studio shows.
export function decisionsLeft(studio: StudioSnapshotResult): number {
  return openDecisions(studio).length + unsettledReviewNotes(studio).length;
}

// specProgress counts the services that have their written specification
// (docs/design/<service>.md) among the services of the design.
export function specProgress(studio: StudioSnapshotResult): { done: number; total: number } {
  const total = studio.service_contracts.length;
  const done = studio.service_contracts.filter((contract) => contract.doc_file !== undefined).length;
  return { done, total };
}

// buildProgress returns how far the build of the subject is, or undefined
// when no build is under way or it is not divided by service.
export function buildProgress(subject: StudioSubject): BuildProgress | undefined {
  const build = agreedBuild(subject);
  if (build === undefined || build.slices === undefined || build.slices.length === 0) {
    return undefined;
  }
  return {
    checked: build.slices.filter((slice) => slice.state === "checked").length,
    total: build.slices.length,
  };
}

// status returns the one line the bar says about the work.
//
// A draft that does not evaluate is said first, whatever is being looked at.
// Before agreement the line is what is still needed, the user's own part
// first: decisions; then what the team still owes: the first evaluation, an
// evaluation under way, services not drafted, specifications not written,
// issues the evaluation reported; then the review still running. Only when
// none of these remain is the design ready. After agreement the line follows
// the build: queued, under way, dropped, verified, approved, merged.
export function status(subject: StudioSubject): Status {
  const { studio, change } = subject;
  const state = lifecycle(subject);
  if (state === "welcome") {
    return { kind: "none" };
  }
  if (state === "evaluation_failed") {
    const errors = studio.diagnostics.filter((diagnostic) => diagnostic.code === "compile_error").length;
    return { kind: "errors", errors: Math.max(errors, 1), architectWorking: architectWorking(subject.team) };
  }
  if (change === null) {
    return { kind: "none" };
  }
  if (agreed(subject)) {
    return buildStatus(subject);
  }
  const left = decisionsLeft(studio);
  if (left > 0) {
    return { kind: "decisions", left };
  }
  if (studio.refresh_state === "none") {
    return { kind: "not_evaluated" };
  }
  if (studio.refresh_state === "running") {
    return { kind: "updating" };
  }
  if (state === "first_frame") {
    return { kind: "drafting_services" };
  }
  if (state === "writing_specs") {
    return { kind: "writing_specs", ...specProgress(studio) };
  }
  if (studio.diagnostics.length > 0) {
    return { kind: "issues", count: studio.diagnostics.length, architectWorking: architectWorking(subject.team) };
  }
  if (skepticAtWork(studio)) {
    return { kind: "skeptic_reviewing" };
  }
  return { kind: "ready" };
}

// primaryAction returns the single button of the bar. Before agreement it is
// "Agree & Build", enabled once nothing is needed; while only the Skeptic's
// review is still running it becomes "Agree without review". After a passed
// verification it is "Approve & Merge"; when the approval is recorded and
// the merge did not go through with it, "Merge".
export function primaryAction(subject: StudioSubject): PrimaryAction {
  // A revision proposed for an agreed change is adopted from its banner.
  if (proposedRevision(subject)) {
    return { kind: "none" };
  }
  const current = status(subject);
  switch (current.kind) {
    case "none":
    case "queued":
    case "building":
    case "dropped":
    case "merged":
      return { kind: "none" };
    case "verified":
      return { kind: "approve_and_merge" };
    case "approved":
      return { kind: "merge" };
    case "skeptic_reviewing":
      return { kind: "agree_without_review" };
    case "errors":
      // The repository's design has no change to agree to.
      return subject.change === null ? { kind: "none" } : { kind: "agree_and_build", enabled: false };
    default:
      return { kind: "agree_and_build", enabled: current.kind === "ready" };
  }
}

// subjectBadge labels what the user is looking at: a proposal, a build under
// way, a checked result with its commit (and the environment it was checked
// in once approved), or the repository's design, checked or not.
export function subjectBadge(subject: StudioSubject): SubjectBadge {
  const { studio, change } = subject;
  if (change === null) {
    return studio.head_verified
      ? checkedBadge(studio.head_commit)
      : {
          tone: "neutral",
          label: "Design read from repository · Not yet checked",
          detail: "This design is read from the repository. No verification has checked it yet.",
        };
  }
  if (proposedRevision(subject)) {
    return {
      tone: "accent",
      label: "Proposed revision",
      detail: "A revision the Architect proposed while the change is built. Nothing changes until you adopt it.",
    };
  }
  if (!agreed(subject)) {
    return { tone: "accent", label: "Proposal", detail: "A proposed change. Nothing is built until you agree." };
  }
  const approval = coveringApproval(subject);
  const commit = approval?.candidate_commit ?? verifiedCommit(subject);
  if (commit === undefined && !merged(subject)) {
    return { tone: "accent", label: "Building", detail: "You agreed to this change. The team is building it." };
  }
  return checkedBadge(commit, approval?.environment);
}

// agreed reports whether the Studio shows the agreed revision of a change:
// the server describes the snapshot as the confirmed revision. A revision
// proposed for an agreed change is not agreed until the user adopts it.
export function agreed(subject: StudioSubject): boolean {
  return subject.change !== null && subject.studio.subject_kind === "confirmed";
}

// proposedRevision reports whether the Studio shows a revision proposed for
// a change the user already agreed to, while its agreed revision is built.
export function proposedRevision(subject: StudioSubject): boolean {
  return subject.change?.status === "confirmed" && subject.studio.subject_kind === "proposal";
}

// agreedBuild returns the build of the agreed revision on screen: the
// started build of a confirmed subject, while it is in force. A build of an
// earlier agreed revision is not this revision's build.
export function agreedBuild(subject: StudioSubject): StartedBuild | undefined {
  const build = subject.build?.build;
  return agreed(subject) && build !== undefined && build.state === "started" && build.in_force ? build : undefined;
}

// coveringApproval returns the approval the Change Card records when it is
// the approval of the agreed build's result: the candidate that passed, or
// the result that was merged. An approval of an earlier candidate does not
// cover a newer one.
export function coveringApproval(subject: StudioSubject): ApprovalItem | undefined {
  const approval = subject.change?.approval;
  const build = agreedBuild(subject);
  if (approval === undefined || build === undefined) {
    return undefined;
  }
  switch (build.taking.state) {
    case "merged":
      return approval;
    case "passed":
      return build.taking.candidate_commit === approval.candidate_commit ? approval : undefined;
    default:
      return undefined;
  }
}

// teamSize returns how many agents are on the project's team.
export function teamSize(team: TeamSnapshot): number {
  return team.roles.length;
}

// buildStatus returns the status of a change the user agreed to, from the
// state of its build and what became of its result.
function buildStatus(subject: StudioSubject): Status {
  const build = agreedBuild(subject);
  if (build === undefined) {
    return { kind: "queued" };
  }
  switch (build.taking.state) {
    case "building": {
      const progress = buildProgress(subject);
      return progress === undefined ? { kind: "building" } : { kind: "building", progress };
    }
    case "dropped":
      return { kind: "dropped" };
    case "merged":
      return { kind: "merged" };
    case "passed":
      return coveringApproval(subject) === undefined ? { kind: "verified" } : { kind: "approved" };
  }
}

// architectWorking reports whether the Architect is at work.
function architectWorking(team: TeamSnapshot): boolean {
  return team.roles.some((role) => role.role === "guide" && (role.state === "working" || role.state === "starting"));
}

// skepticAtWork reports whether the Skeptic's review of this revision has
// not finished: it has not started or is running.
function skepticAtWork(studio: StudioSnapshotResult): boolean {
  return studio.skeptic_status === "pending" || studio.skeptic_status === "running";
}

// merged reports whether the result of the subject's build was merged.
function merged(subject: StudioSubject): boolean {
  return agreedBuild(subject)?.taking.state === "merged";
}

// verifiedCommit returns the commit a passed verification checked and that
// awaits its merge, when there is one.
function verifiedCommit(subject: StudioSubject): string | undefined {
  const taking = agreedBuild(subject)?.taking;
  return taking?.state === "passed" ? taking.candidate_commit : undefined;
}

// checkedBadge labels a verified result "Checked · <short commit>
// (<environment>)", leaving out what is not known.
function checkedBadge(commit: string | undefined, environment?: string): SubjectBadge {
  if (commit === undefined) {
    return { tone: "success", label: "Checked", detail: "Verification passed." };
  }
  const short = commit.slice(0, 7);
  return environment === undefined
    ? { tone: "success", label: "Checked · " + short, detail: "Verification passed at commit " + short + "." }
    : {
        tone: "success",
        label: "Checked · " + short + " (" + environment + ")",
        detail: "Verification passed at commit " + short + " in the " + environment + " environment.",
      };
}
