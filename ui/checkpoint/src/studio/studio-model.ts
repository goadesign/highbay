// studio-model.ts decides what the Studio bar says about one subject: the
// design read from the repository, or one Change Card. It reads the Studio
// snapshot, the card, its build and the team as the server returned them and
// answers four questions: where the work stands, how the subject is labeled,
// what is still needed before the user can agree, and which single button
// moves the work forward. Nothing here draws or fetches; the frame calls
// these functions on every snapshot.

import type {
  ChangeBuild,
  ChangeCardResult,
  StudioDecisionItem,
  StudioSnapshotResult,
  TeamSnapshot,
} from "../types";

// StudioSubject is everything the server returned about what the Studio
// shows. change and build are null when the Studio shows the repository
// without a Change Card open.
export interface StudioSubject {
  readonly studio: StudioSnapshotResult;
  readonly change: ChangeCardResult | null;
  readonly build: ChangeBuild | null;
  readonly team: TeamSnapshot;
}

// Lifecycle names where the work on the subject stands. The Studio shows a
// different surface for each:
//   welcome            nothing is designed yet and no change is open
//   first_frame        the flows of the change exist, its services do not yet
//   evaluation_failed  the latest draft does not evaluate; the last valid
//                      design stays on screen, marked stale
//   open_decisions     the design evaluates and questions await the user
//   writing_specs      every question is answered; service specifications
//                      are still being written
//   ready              nothing is left before the user agrees
//   building           the user agreed; builders are at work
//   verified           the build passed its verification
export type Lifecycle =
  | "welcome"
  | "first_frame"
  | "evaluation_failed"
  | "open_decisions"
  | "writing_specs"
  | "ready"
  | "building"
  | "verified";

// Readiness is the one thing the bar says is still needed before agreement.
// It is "none" once the user has agreed and while nothing is proposed.
export type Readiness =
  | { readonly kind: "none" }
  | { readonly kind: "stale"; readonly errors: number }
  | { readonly kind: "updating" }
  | { readonly kind: "decisions"; readonly left: number }
  | { readonly kind: "drafting_services" }
  | { readonly kind: "skeptic_reviewing" }
  | { readonly kind: "writing_specs"; readonly done: number; readonly total: number }
  | { readonly kind: "ready" };

// PrimaryAction is the single button of the bar. agree_without_review
// appears only when the Skeptic's review is the one thing still running:
// agreeing then waives that review and nothing else.
export type PrimaryAction =
  | { readonly kind: "none" }
  | { readonly kind: "agree_and_build"; readonly enabled: boolean }
  | { readonly kind: "agree_without_review" }
  | { readonly kind: "approve_and_merge" };

// SubjectBadge is the short label beside the system title that says what the
// user is looking at.
export interface SubjectBadge {
  readonly tone: "neutral" | "accent" | "success";
  readonly label: string;
}

// lifecycle returns where the work on the subject stands. A draft that does
// not evaluate comes before everything else about a proposal, because what is
// on screen is then the previous design and not the one being discussed.
export function lifecycle(subject: StudioSubject): Lifecycle {
  const { studio, change } = subject;
  if (change === null && studio.flows.length === 0 && studio.service_contracts.length === 0) {
    return "welcome";
  }
  if (studio.refresh_state === "failed") {
    return "evaluation_failed";
  }
  if (change?.status === "confirmed") {
    return verificationPassed(subject) ? "verified" : "building";
  }
  if (studio.service_contracts.length === 0) {
    return "first_frame";
  }
  if (openDecisions(studio).length > 0) {
    return "open_decisions";
  }
  const specs = specProgress(studio);
  if (specs.done < specs.total) {
    return "writing_specs";
  }
  return "ready";
}

// openDecisions returns the decisions the user has not settled: those with no
// answer, and those whose answer is a draft, waits for the Architect, or was
// overtaken by a change to the options.
export function openDecisions(studio: StudioSnapshotResult): StudioDecisionItem[] {
  const confirmed = new Set(
    studio.decision_answers.filter((answer) => answer.status === "confirmed").map((answer) => answer.decision_key)
  );
  return studio.decisions.filter((decision) => !confirmed.has(decision.key));
}

// specProgress counts the services that have their written specification
// (docs/design/<service>.md) among the services of the design.
export function specProgress(studio: StudioSnapshotResult): { done: number; total: number } {
  const total = studio.service_contracts.length;
  const done = studio.service_contracts.filter((contract) => contract.doc_file !== undefined).length;
  return { done, total };
}

// readiness returns the one thing still needed before the user can agree,
// most pressing first: a draft that does not evaluate, an evaluation under
// way, open decisions, services not drafted yet, a review still running, and
// specifications still being written.
export function readiness(subject: StudioSubject): Readiness {
  const { studio, change } = subject;
  const state = lifecycle(subject);
  if (state === "welcome" || state === "building" || state === "verified" || change === null) {
    return { kind: "none" };
  }
  if (state === "evaluation_failed") {
    const errors = studio.diagnostics.filter((diagnostic) => diagnostic.code === "compile_error").length;
    return { kind: "stale", errors: Math.max(errors, 1) };
  }
  if (studio.refresh_state === "running") {
    return { kind: "updating" };
  }
  const left = openDecisions(studio).length;
  if (left > 0) {
    return { kind: "decisions", left };
  }
  if (state === "first_frame") {
    return { kind: "drafting_services" };
  }
  if (skepticAtWork(studio)) {
    return { kind: "skeptic_reviewing" };
  }
  if (state === "writing_specs") {
    return { kind: "writing_specs", ...specProgress(studio) };
  }
  return { kind: "ready" };
}

// primaryAction returns the single button of the bar. Before agreement it is
// "Agree & Build", enabled once nothing is needed; while only the Skeptic's
// review is still running it becomes "Agree without review". After a passed
// verification it is "Approve & Merge", until the approval is recorded.
export function primaryAction(subject: StudioSubject): PrimaryAction {
  const { change } = subject;
  const state = lifecycle(subject);
  if (change === null || state === "welcome" || state === "building") {
    return { kind: "none" };
  }
  if (state === "verified") {
    return change.approval === undefined ? { kind: "approve_and_merge" } : { kind: "none" };
  }
  const needed = readiness(subject);
  if (needed.kind === "skeptic_reviewing") {
    return { kind: "agree_without_review" };
  }
  return { kind: "agree_and_build", enabled: needed.kind === "ready" };
}

// subjectBadge labels what the user is looking at: a proposal, a build under
// way, a checked result with its commit (and the environment it was checked
// in once approved), or the repository's design, checked or not.
export function subjectBadge(subject: StudioSubject): SubjectBadge {
  const { studio, change } = subject;
  if (change === null) {
    return studio.head_verified
      ? { tone: "success", label: checkedLabel(studio.head_commit) }
      : { tone: "neutral", label: "Design read from repository · Not yet checked" };
  }
  if (change.status !== "confirmed") {
    return { tone: "accent", label: "Proposal" };
  }
  if (!verificationPassed(subject)) {
    return { tone: "accent", label: "Building" };
  }
  const commit = change.approval?.candidate_commit ?? candidateCommit(subject);
  return { tone: "success", label: checkedLabel(commit, change.approval?.environment) };
}

// BuildProgress counts the services whose slice of the build passed its
// check among the services being built.
export interface BuildProgress {
  readonly checked: number;
  readonly total: number;
}

// buildProgress returns how far the build of the subject is, or undefined
// when no build is under way or it is not divided by service.
export function buildProgress(subject: StudioSubject): BuildProgress | undefined {
  const build = subject.build?.build;
  if (build === undefined || build.state !== "started" || build.slices === undefined || build.slices.length === 0) {
    return undefined;
  }
  return {
    checked: build.slices.filter((slice) => slice.state === "checked").length,
    total: build.slices.length,
  };
}

// teamSize returns how many agents are on the project's team.
export function teamSize(team: TeamSnapshot): number {
  return team.roles.length;
}

// skepticAtWork reports whether the Skeptic's review of this revision has
// not finished: it has not started or is running.
function skepticAtWork(studio: StudioSnapshotResult): boolean {
  return studio.skeptic_status === "pending" || studio.skeptic_status === "running";
}

// verificationPassed reports whether the build of the subject passed its
// verification.
function verificationPassed(subject: StudioSubject): boolean {
  return candidateCommit(subject) !== undefined;
}

// candidateCommit returns the commit the passed verification checked, when
// there is one.
function candidateCommit(subject: StudioSubject): string | undefined {
  const build = subject.build?.build;
  if (build === undefined || build.state !== "started" || build.taking.state !== "passed") {
    return undefined;
  }
  return build.taking.candidate_commit;
}

// checkedLabel formats "Checked · <short commit> (<environment>)", leaving
// out what is not known.
function checkedLabel(commit: string | undefined, environment?: string): string {
  const parts = ["Checked"];
  if (commit !== undefined) {
    parts.push(commit.slice(0, 7) + (environment === undefined ? "" : " (" + environment + ")"));
  }
  return parts.join(" · ");
}
