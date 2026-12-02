// studio-model.ts decides what the Studio bar says about one subject: the
// design read from the repository, or one Change Card. It reads the Studio
// snapshot, the card, its build and the team as the server returned them and
// answers four questions: where the work stands, how the subject is labeled,
// what the status of the work is in one line, and which single button moves
// the work forward. Nothing here draws or fetches; the frame calls these
// functions on every snapshot.
//
// The server decides whether a proposal can be agreed to and reports its
// verdict on the snapshot (agreement: its state and what still blocks it).
// These functions read that verdict and never apply the agreement rules
// themselves, so the button is offered exactly when the press is accepted.

import type {
  AmbiguityQuestion,
  ApprovalItem,
  ChangeBuild,
  ChangeCardResult,
  ChangeList,
  ExampleItem,
  LiveTargetStatus,
  ModelConnection,
  TestFindings,
  VerificationListResult,
  VerificationReviewResult,
  SkepticFindingItem,
  StartBuildRequest,
  StoryRefreshResult,
  StudioAgreementBlockerItem,
  StudioDecisionItem,
  StudioSnapshotResult,
  TeamRoleState,
  TeamSnapshot,
} from "../types";
import { addresses } from "./decisions";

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
// (get_test_findings), the model the live target uses
// (get_model_connection), the build of the change the list names as the
// open build (get_build), the evaluation of the Architect's draft before it
// became a Change Card (get_story_refresh), and every verification run of
// the subject's change (list_verifications). A part the server has not
// returned is null.
export interface StudioWorkspace {
  readonly changes: ChangeList;
  readonly live: LiveTargetStatus | null;
  readonly verification: VerificationReviewResult | null;
  readonly findings: TestFindings | null;
  readonly model: ModelConnection | null;
  readonly openBuild: ChangeBuild | null;
  readonly storyRefresh: StoryRefreshResult | null;
  readonly runs: VerificationListResult | null;
}

// Lifecycle names where the work on the subject stands. The Studio shows a
// different surface for each:
//   welcome            nothing is designed yet, and the project has no
//                      change: the first goal is the one thing to ask
//   first_frame        the flows of the change exist, its services do not yet
//   evaluation_failed  the latest draft does not evaluate; the last valid
//                      design stays on screen
//   open_decisions     the design evaluates and questions await the user:
//                      decisions of the design, or questions of the
//                      earlier card format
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
  // What awaits the user's decision: left counts the open decisions and the
  // review notes no open decision settles, notes the review notes among them.
  | { readonly kind: "decisions"; readonly left: number; readonly notes: number }
  // The user asked the Architect to change steps (steps counts them) that
  // the design on screen does not show yet. status never returns it: the
  // frame, which keeps those requests, says it in place of a status that
  // would invite agreeing or landing.
  | { readonly kind: "asked"; readonly steps: number }
  // The revision on screen still carries questions of the earlier Change
  // Card format, which the Studio does not answer: the Architect turns them
  // into decisions of the design.
  | { readonly kind: "card_questions"; readonly count: number }
  | { readonly kind: "drafting_services" }
  | { readonly kind: "writing_specs"; readonly done: number; readonly total: number }
  // The design evaluates with issues that keep it from being agreed to.
  | { readonly kind: "issues"; readonly count: number; readonly architectWorking: boolean }
  | { readonly kind: "skeptic_reviewing" }
  | { readonly kind: "ready" }
  // The agreed change waits for its build. place says where it stands in the
  // build queue; it is absent while the page does not have the queue.
  | { readonly kind: "queued"; readonly place?: QueuePlace }
  // The agreed change is not in the build queue, so nothing builds it.
  | { readonly kind: "held"; readonly stopped: boolean }
  // An earlier build was stopped after this revision was drafted: the
  // Architect must refresh the plan before it can build.
  | { readonly kind: "refresh" }
  // progress is absent when the build is not divided by service.
  | { readonly kind: "building"; readonly progress?: BuildProgress }
  | { readonly kind: "dropped" }
  | { readonly kind: "verified" }
  // The approval is recorded and the merge is still to do.
  | { readonly kind: "approved" }
  | { readonly kind: "merged" };

// QueuePlace is where an agreed change stands in the build queue: its
// position, counted from 1, whether builds are paused, whether another
// change's build is open (the queue starts the next build once that one
// merges or stops), and why the queue could not start this change's build,
// when it tried and failed.
export interface QueuePlace {
  readonly position: number;
  readonly paused: boolean;
  readonly anotherOpen: boolean;
  readonly error?: string;
}

// PrimaryAction is the single button of the bar. agree_without_review
// appears only when the Skeptic's review is the one thing still running:
// agreeing then waives that review and nothing else. merge appears when the
// approval is recorded and the merge did not go through with it. After
// agreement, when nothing builds the change, the button is what gets the
// build going: queue_build puts a change that is not in the build queue at
// its end, resume_builds resumes the paused queue the change waits in, and
// ask_refresh asks the Architect to refresh a plan drafted before an earlier
// build was stopped.
export type PrimaryAction =
  | { readonly kind: "none" }
  | { readonly kind: "agree_and_build"; readonly enabled: boolean }
  | { readonly kind: "agree_without_review" }
  | { readonly kind: "approve_and_merge" }
  | { readonly kind: "merge" }
  | { readonly kind: "queue_build" }
  | { readonly kind: "resume_builds" }
  | { readonly kind: "ask_refresh" };

// BuildRequest asks the server to start the build of an agreed change
// (start_build) at the revision in force. replaces names the build the page
// showed when the user asked to build the change again; it is absent for a
// change with no open build. The page adds the agents it chooses.
export type BuildRequest = Readonly<Omit<StartBuildRequest, "choices">>;

// BuildSetup says why a build under way cannot go on by itself: the server
// saved it before its working copies were made or its agents registered
// (incomplete), or an agent it needs is not running (stopped).
export type BuildSetup = "incomplete" | "stopped";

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
  if (
    change === null &&
    studio.flows.length === 0 &&
    studio.service_contracts.length === 0 &&
    (subject.workspace?.changes.changes.length ?? 0) === 0
  ) {
    return "welcome";
  }
  if (studio.refresh_state === "failed") {
    return "evaluation_failed";
  }
  if (agreed(subject)) {
    return verifiedCommit(subject) === undefined && !merged(subject) ? "building" : "verified";
  }
  // A proposal without services is the first frame while the server still
  // blocks it; one the server would accept is not waiting for services.
  if (studio.service_contracts.length === 0 && studio.agreement?.state !== "ready" && studio.agreement?.state !== "skeptic_running") {
    return "first_frame";
  }
  // Questions of the earlier card format await the user too, though the
  // Architect answers them by turning them into decisions.
  if (decisionsLeft(studio) > 0 || (cardRevision(subject)?.ambiguities?.length ?? 0) > 0) {
    return "open_decisions";
  }
  if (blocked(studio, "missing_specification")) {
    return "writing_specs";
  }
  // A review still running leaves the design ready: agreeing may waive it.
  return studio.agreement === undefined || studio.agreement.state === "blocked" ? "updating" : "ready";
}

// openDecisions returns the decisions that keep the proposal on screen from
// being agreed to, in the server's order: the decision blockers of its
// agreement verdict. An agreed revision, which has no verdict, has none.
export function openDecisions(studio: StudioSnapshotResult): StudioDecisionItem[] {
  const keys = blockerTargets(studio, "decision");
  return studio.decisions.filter((decision) => keys.has(decision.key));
}

// unsettledReviewNotes returns the review notes that keep the proposal on
// screen from being agreed to by themselves: the review_note blockers of its
// agreement verdict, except a note an open decision addresses, which shows
// with that decision and is settled by answering it. A note the server no
// longer counts, such as one whose target changed since the review, is not
// among them.
export function unsettledReviewNotes(studio: StudioSnapshotResult): SkepticFindingItem[] {
  const ids = blockerTargets(studio, "review_note");
  const open = openDecisions(studio);
  return studio.skeptic_findings.filter(
    (finding) => ids.has(finding.id) && !open.some((decision) => addresses(decision, finding))
  );
}

// reviewNoteBlocks reports whether the server counts the review note with
// id among what keeps the proposal on screen from being agreed to, whether
// a decision of the design addresses it or not.
export function reviewNoteBlocks(studio: StudioSnapshotResult, id: string): boolean {
  return blockerTargets(studio, "review_note").has(id);
}

// decisionsLeft counts what still awaits the user's decision before
// agreement, as the server reports it: each open decision, and each review
// note that no open decision settles. It is the only such count the Studio
// shows, and it is above zero whenever the server reports a decision or
// review_note blocker.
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
// the build: waiting for a refreshed plan, queued, held out of the queue,
// under way, dropped, verified, approved, merged.
export function status(subject: StudioSubject): Status {
  const { studio, change } = subject;
  const state = lifecycle(subject);
  if (state === "welcome") {
    return { kind: "none" };
  }
  if (state === "evaluation_failed") {
    return { kind: "errors", errors: compileErrors(studio), architectWorking: architectWorking(subject.team) };
  }
  if (change === null) {
    return { kind: "none" };
  }
  if (agreed(subject)) {
    return buildStatus(subject);
  }
  const left = decisionsLeft(studio);
  if (left > 0) {
    return { kind: "decisions", left, notes: unsettledReviewNotes(studio).length };
  }
  const questions = cardRevision(subject)?.ambiguities?.length ?? 0;
  if (questions > 0) {
    return { kind: "card_questions", count: questions };
  }
  if (studio.agreement === undefined || blocked(studio, "evaluation_not_run")) {
    return studio.refresh_state === "running" ? { kind: "updating" } : { kind: "not_evaluated" };
  }
  if (blocked(studio, "evaluation_failed")) {
    return { kind: "errors", errors: compileErrors(studio), architectWorking: architectWorking(subject.team) };
  }
  if (state === "first_frame") {
    return { kind: "drafting_services" };
  }
  if (state === "writing_specs") {
    return { kind: "writing_specs", ...specProgress(studio) };
  }
  // What the team still owes: diagnostics the server counts, and a finished
  // flow or example that exercises every changed service.
  const issues = blockers(studio).filter((item) => item.kind === "diagnostic" || item.kind === "missing_flow_or_example").length;
  if (issues > 0) {
    return { kind: "issues", count: issues, architectWorking: architectWorking(subject.team) };
  }
  // A verdict that still blocks never reads as ready, even when a blocker
  // names nothing the page shows.
  if (studio.agreement.state === "blocked") {
    return { kind: "issues", count: Math.max(blockers(studio).length, 1), architectWorking: architectWorking(subject.team) };
  }
  if (studio.agreement.state === "skeptic_running") {
    return { kind: "skeptic_reviewing" };
  }
  return { kind: "ready" };
}

// primaryAction returns the single button of the bar. Before agreement it is
// "Agree & Build", enabled once nothing is needed; while only the Skeptic's
// review is still running it becomes "Agree without review". After agreement,
// while nothing builds the change, it is what gets the build going: queue it,
// resume the paused queue it waits in, or ask the Architect to refresh the
// plan. After a passed verification it is "Approve & Merge"; when the
// approval is recorded and the merge did not go through with it, "Merge".
export function primaryAction(subject: StudioSubject): PrimaryAction {
  // A revision proposed for an agreed change is adopted from its banner.
  if (proposedRevision(subject)) {
    return { kind: "none" };
  }
  const current = status(subject);
  switch (current.kind) {
    case "none":
    case "building":
    case "dropped":
    case "merged":
      return { kind: "none" };
    case "queued":
      // A queue that is not paused starts the build in turn. A change it
      // could not start is skipped until it is moved or agreed again; its
      // notice offers to retry now.
      return current.place?.paused === true ? { kind: "resume_builds" } : { kind: "none" };
    case "held":
      return { kind: "queue_build" };
    case "refresh":
      return { kind: "ask_refresh" };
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

// earlierBuild returns the open build of an earlier agreed revision of the
// change on screen: the user adopted a newer revision while it was building
// or after it passed. It holds the build queue, and the server no longer
// approves or merges it; building the adopted revision replaces it.
export function earlierBuild(subject: StudioSubject): StartedBuild | undefined {
  const build = subject.build?.build;
  if (!agreed(subject) || build === undefined || build.state !== "started" || build.in_force) {
    return undefined;
  }
  return build.taking.state === "building" || build.taking.state === "passed" ? build : undefined;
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

// CardRevision is what the Change Card says about the revision on screen:
// the request in the user's words, its summary, the Architect's note on the
// revision, what keeps working, the acceptance examples, and questions of
// the earlier card format.
export interface CardRevision {
  readonly prompt: string;
  readonly summary: string;
  readonly revisionNote?: string;
  readonly preservedBehaviors: readonly string[];
  readonly examples: readonly ExampleItem[];
  readonly ambiguities?: readonly AmbiguityQuestion[];
}

// cardRevision returns what the Change Card says about the revision on
// screen: the proposal waiting when the Studio shows it, otherwise the
// revision of the card itself. It is undefined when no change is open.
export function cardRevision(subject: StudioSubject): CardRevision | undefined {
  const change = subject.change;
  if (change === null) {
    return undefined;
  }
  const proposal = change.proposed_revision;
  const shown = proposal !== undefined && subject.studio.request_revision === proposal.request_revision ? proposal : change;
  return {
    prompt: shown.prompt,
    summary: shown.summary,
    ...(shown.revision_note === undefined ? {} : { revisionNote: shown.revision_note }),
    preservedBehaviors: shown.preserved_behaviors,
    examples: shown.examples,
    ...(shown.ambiguities === undefined ? {} : { ambiguities: shown.ambiguities }),
  };
}

// DraftProgress says, before the first change exists, how far the project's
// setup and the Architect's first draft are: a short label, a sentence, and
// whether the draft's check failed, with what the check reported.
export interface DraftProgress {
  readonly label: string;
  readonly detail: string;
  readonly failed: boolean;
  readonly diagnostic?: string;
}

// draftProgress returns how far the setup and the first draft are, from the
// list of changes (the setup's phase, the draft's state), the evaluation of
// the draft, and whether the Architect is at work; undefined when nothing
// is under way.
export function draftProgress(subject: StudioSubject): DraftProgress | undefined {
  const changes = subject.workspace?.changes;
  if (changes?.initializing_phase !== undefined) {
    return { label: "Setting up the project", detail: changes.initializing_phase, failed: false };
  }
  switch (changes?.draft_state) {
    case "initialized":
      return {
        label: "Project ready",
        detail: "The starter is set up. The Architect is drafting the first design.",
        failed: false,
      };
    case "editing":
      return {
        label: "Drafting the design",
        detail: "The Architect is designing the flows, the examples and the service contracts.",
        failed: false,
      };
    case "evaluating_story":
      return {
        label: "Checking the design",
        detail: "Highbay checks the flows and the service contracts before showing the design.",
        failed: false,
      };
    case "story_ready":
      return { label: "Finishing", detail: "The design check passed. The change is being saved.", failed: false };
    case "story_failed": {
      const refresh = subject.workspace?.storyRefresh;
      const progress = {
        label: "Adjusting the design",
        detail: refresh?.message ?? "The Architect is resolving what the design check found.",
        failed: true,
      };
      return refresh?.diagnostic === undefined ? progress : { ...progress, diagnostic: refresh.diagnostic };
    }
  }
  return architectWorking(subject.team)
    ? { label: "Architect working", detail: "The Architect is reading the project and preparing the first design.", failed: false }
    : undefined;
}

// queuePlace returns where the change on screen stands in the build queue,
// or undefined when it is not in the queue or the page does not have the
// queue.
export function queuePlace(subject: StudioSubject): QueuePlace | undefined {
  const changes = subject.workspace?.changes;
  const changeId = subject.change?.change_id;
  if (changes === undefined || changeId === undefined) {
    return undefined;
  }
  const index = changes.build_queue.findIndex((entry) => entry.change_id === changeId);
  if (index < 0) {
    return undefined;
  }
  const error = changes.build_queue[index].last_error;
  const place = { position: index + 1, paused: changes.build_paused, anotherOpen: changes.open_build !== undefined };
  return error === undefined ? place : { ...place, error };
}

// buildSetup returns why the agreed build under way cannot go on by itself,
// or undefined when nothing stops it. The build needs a Builder and, unless
// it uses no tests of the Tester's, a Tester: one that is missing from the
// team means its setup did not finish; one that is not running (never
// started, ended, or failed) must be started again, except a Tester whose
// tests were already accepted.
export function buildSetup(subject: StudioSubject): BuildSetup | undefined {
  const build = agreedBuild(subject);
  if (build === undefined || build.taking.state !== "building") {
    return undefined;
  }
  const roles = subject.team.roles;
  const builders = roles.filter((role) => role.role === "builder");
  const tester = roles.find((role) => role.role === "test_writer");
  const tests = build.test_writer.tests.state;
  if (builders.length === 0 || (tests !== "not_used" && tester === undefined)) {
    return "incomplete";
  }
  const idle = (role: TeamRoleState) => role.state === "not_started" || role.state === "ended" || role.state === "error";
  const testerIdle = tester !== undefined && tests !== "not_used" && tests !== "accepted" && idle(tester);
  return builders.some(idle) || testerIdle ? "stopped" : undefined;
}

// buildStatus returns the status of a change the user agreed to, from the
// state of its build and what became of its result.
function buildStatus(subject: StudioSubject): Status {
  const build = agreedBuild(subject);
  if (build === undefined) {
    return waitingStatus(subject, false);
  }
  switch (build.taking.state) {
    case "building": {
      const progress = buildProgress(subject);
      return progress === undefined ? { kind: "building" } : { kind: "building", progress };
    }
    case "dropped":
      return waitingStatus(subject, true);
    case "merged":
      return { kind: "merged" };
    case "passed":
      return coveringApproval(subject) === undefined ? { kind: "verified" } : { kind: "approved" };
  }
}

// waitingStatus returns the status of an agreed change that nothing builds:
// it has no build yet, or its build was stopped (stopped). A plan drafted
// before an earlier build was stopped must be refreshed first. Otherwise the
// change waits in the build queue or is held out of it. Without the queue,
// the page cannot tell, and says only that the change waits or was dropped.
function waitingStatus(subject: StudioSubject, stopped: boolean): Status {
  if (subject.build?.drafted_before_drop === true) {
    return { kind: "refresh" };
  }
  if (subject.workspace === null) {
    return stopped ? { kind: "dropped" } : { kind: "queued" };
  }
  const place = queuePlace(subject);
  return place === undefined ? { kind: "held", stopped } : { kind: "queued", place };
}

// architectWorking reports whether the Architect is at work.
function architectWorking(team: TeamSnapshot): boolean {
  return team.roles.some((role) => role.role === "guide" && (role.state === "working" || role.state === "starting"));
}

// blockers returns what the server reports still blocks agreement on the
// proposal on screen, in its priority order; an agreed revision or the
// repository's design has no agreement verdict and so no blockers.
function blockers(studio: StudioSnapshotResult): StudioAgreementBlockerItem[] {
  return studio.agreement?.blockers ?? [];
}

// blocked reports whether the server reports a blocker of kind.
function blocked(studio: StudioSnapshotResult, kind: StudioAgreementBlockerItem["kind"]): boolean {
  return blockers(studio).some((item) => item.kind === kind);
}

// blockerTargets returns the keys the server's blockers of kind name: the
// decision keys of decision blockers, the finding IDs of review_note
// blockers.
function blockerTargets(studio: StudioSnapshotResult, kind: StudioAgreementBlockerItem["kind"]): Set<string> {
  const keys = new Set<string>();
  for (const item of blockers(studio)) {
    if (item.kind === kind && item.target_key !== undefined) {
      keys.add(item.target_key);
    }
  }
  return keys;
}

// compileErrors counts the compile errors of a draft that does not evaluate,
// at least one: the evaluation failed even when it named none.
function compileErrors(studio: StudioSnapshotResult): number {
  return Math.max(studio.diagnostics.filter((diagnostic) => diagnostic.code === "compile_error").length, 1);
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

// checkedBadge labels a verified result "Checked · <short commit>". The
// environment the tests declared (such as sim) is a word of the tests, not
// of the user: the badge's detail and the verification evidence name it.
function checkedBadge(commit: string | undefined, environment?: string): SubjectBadge {
  if (commit === undefined) {
    return { tone: "success", label: "Checked", detail: "Verification passed." };
  }
  const short = commit.slice(0, 7);
  return {
    tone: "success",
    label: "Checked · " + short,
    detail:
      environment === undefined
        ? "Verification passed at commit " + short + "."
        : "Verification passed at commit " + short + ", with the tests' environment " + environment + ".",
  };
}
