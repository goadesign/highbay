// Says what the page shows after a reply to Run checks again, Retry build
// setup, Check again of a working copy, or Prepare tests again that did not
// settle the press: a lost or unreadable reply, or a server failure that is
// not a declared refusal.
import { replyUnconfirmed, type Outcome } from "./transport";
import type { BuildAgreement, ChangeBuild, WorkspaceOverview } from "./types";
import { mergeTitle } from "./workspace-build-agreements";
import type { BuildOperation } from "./workspace-route";

// BuildPressNotice is what the page says about one such press. answer is the
// server's own answer when its reply decoded one, such as a fault saying what
// took effect and what a failed disk write leaves at risk. Without an answer
// the outcome is unknown. facts are the exact merged target, setup or review
// (shownFacts) as the person saw them when they pressed. An unknown outcome
// sits under the pressed control until a read shows those facts changed
// (keptPressNotice): the build then shows what happened, and the notice ends,
// even if a later read shows the same facts again. An answer sits under the
// control while the control is shown, and moves to Build's notice once it
// goes, so its warning stays readable. The page never says which actor
// changed the facts: the press, another tab, or Highbay's own recovery.
export type BuildPressNotice = PressedControl & { facts: string; answer?: string };

// PlacedPressNotice is where a press notice shows on the current read: under
// the pressed control (beside), or as Build's notice (build).
export interface PlacedPressNotice {
  beside?: BuildPressNotice;
  build?: BuildPressNotice;
}

// PressedControl is the control a press was for: Run checks again for a
// merge, with the exact agreements Merged showed for it; Retry build setup for
// a target; Check again for one review of a target; or Prepare tests again for
// one stopped preparation attempt on a target.
type PressedControl =
  | { operation: "run_checks_again"; targetID: string; agreements: readonly BuildAgreement[] }
  | { operation: "finish_build_setup"; targetID: string }
  | { operation: "check_build_working_copy"; targetID: string; reviewID: string }
  | { operation: "prepare_tests_again"; targetID: string; attempt: number };

// UnconfirmedOperation names the actions the page settles from a later read.
type UnconfirmedOperation = PressedControl["operation"];

// UnconfirmedPress is a press of one of those actions.
type UnconfirmedPress = Extract<BuildOperation, { operation: UnconfirmedOperation }>;

// unconfirmedResults name, in the person's words, the result a reply to each
// operation would have confirmed.
const unconfirmedResults: Record<UnconfirmedOperation, string> = {
  run_checks_again: "checks started again",
  finish_build_setup: "build setup started again",
  check_build_working_copy: "the working copy was checked again",
  prepare_tests_again: "test preparation started again",
};

// settlesFromRead reports whether a reply to action leaves its outcome to a
// read of the workspace: the reply was lost or unreadable, or was a server
// failure other than the declared unavailable (replyUnconfirmed). Any other
// failure is a declared refusal and keeps the server's message.
export function settlesFromRead(action: BuildOperation, reply: Outcome<unknown>): boolean {
  return !reply.ok && settlesByRead(action) && replyUnconfirmed(reply);
}

// pressNotice records the notice for a press of action whose reply
// settlesFromRead. pressedOn is the workspace shown when the person pressed,
// and shown the one read after the reply. The reply's body is the server's
// answer; a lost, unreadable or malformed reply has none, and its synthetic
// message is not kept. Without an answer, a read that shows the press's facts
// changed says what happened by itself, so there is nothing to record. A
// press of a merge pressedOn does not list has no notice: the page never
// offered it.
export function pressNotice(
  action: BuildOperation, pressedOn: WorkspaceOverview | null, shown: WorkspaceOverview | null, reply: Outcome<unknown>,
  pressedBuild: ChangeBuild["build"] | null = null, shownBuild: ChangeBuild["build"] | null = null,
): BuildPressNotice | undefined {
  if (!settlesByRead(action) || reply.ok || !replyUnconfirmed(reply)) return undefined;
  const pressed = pressedControl(action, pressedOn);
  if (pressed === undefined) return undefined;
  const facts = shownFacts(pressed, pressedOn, pressedBuild);
  if (reply.body !== undefined) return { ...pressed, facts, answer: reply.message };
  return facts === shownFacts(pressed, shown, shownBuild) ? { ...pressed, facts } : undefined;
}

// keptPressNotice is what remains of notice after read, a workspace the
// server returned. An unknown outcome ends once read shows the press's facts
// changed. The server's answer stays: it is a warning, not a guess.
export function keptPressNotice(
  notice: BuildPressNotice | undefined, read: WorkspaceOverview, build: ChangeBuild["build"] | null = null,
): BuildPressNotice | undefined {
  return notice === undefined || notice.answer !== undefined || shownFacts(notice, read, build) === notice.facts ? notice : undefined;
}

// placePressNotice places notice for shown, the workspace the page shows now,
// whose read kept it (keptPressNotice).
export function placePressNotice(
  notice: BuildPressNotice | undefined, shown: WorkspaceOverview | null, build: ChangeBuild["build"] | null = null,
): PlacedPressNotice {
  if (notice === undefined) return {};
  if (notice.answer !== undefined) return controlShown(notice, shown, build) ? { beside: notice } : { build: notice };
  return { beside: notice };
}

// pressNoticeText says notice in the person's words. A press of Run checks
// again names its merge by row's request titles wherever the notice shows,
// since Merged can list several merges and the notice can outlive the list.
export function pressNoticeText(notice: BuildPressNotice, row: (agreement: BuildAgreement) => { title: string }): string {
  const merge = notice.operation === "run_checks_again" ? mergeTitle(notice.agreements, row) : undefined;
  if (notice.answer !== undefined) return merge === undefined ? notice.answer : `Run checks again for ${merge}: ${notice.answer}`;
  return `Highbay couldn’t confirm whether ${unconfirmedResults[notice.operation]}${merge === undefined ? "" : ` for ${merge}`}.`;
}

// pressedControl names the control action pressed on pressedOn, with the
// agreements pressedOn listed for a merge.
function pressedControl(action: UnconfirmedPress, pressedOn: WorkspaceOverview | null): PressedControl | undefined {
  switch (action.operation) {
    case "run_checks_again": {
      const merge = pressedOn?.checkable_merges.find(({ id }) => id === action.payload.target_id);
      return merge === undefined ? undefined : { operation: action.operation, targetID: merge.id, agreements: merge.agreements };
    }
    case "finish_build_setup":
      return { operation: action.operation, targetID: action.payload.target_id };
    case "check_build_working_copy":
      return { operation: action.operation, targetID: action.payload.target_id, reviewID: action.payload.review_id };
    case "prepare_tests_again":
      return { operation: action.operation, targetID: action.payload.target_id, attempt: action.payload.attempt };
  }
}

// supersededPrepareConflict reports a 409 on prepare_tests_again after a
// refresh proved another tab, pause, or target move already replaced that attempt.
export function supersededPrepareConflict(
  action: BuildOperation, reply: Outcome<unknown>, refreshed: boolean, build: ChangeBuild["build"] | null,
): boolean {
  return action.operation === "prepare_tests_again" && !reply.ok && reply.status === 409 &&
    refreshed && !prepareAgainOffered(action.payload.target_id, action.payload.attempt, build);
}

// prepareAgainOffered reports whether GetBuild still offers Prepare tests again
// for the exact target and failed preparation attempt.
export function prepareAgainOffered(targetID: string, attempt: number, build: ChangeBuild["build"] | null): boolean {
  if (build?.state !== "started" || build.target_progress?.target.id !== targetID) return false;
  const tests = build.test_writer.tests;
  return tests.state === "could_not_run" &&
    tests.preparation?.next.action === "prepare_again" &&
    tests.preparation.next.target_id === targetID &&
    tests.preparation.next.attempt === attempt;
}

// shownFacts names what shown says about the exact thing pressed named, and
// what its action would change: whether the merged target is still offered
// for checks and which build is open; the open target and its setup; the open
// target and whether it still lists the review; or the open target and its
// saved test-writer preparation state.
function shownFacts(pressed: PressedControl, shown: WorkspaceOverview | null, build: ChangeBuild["build"] | null): string {
  const open = shown?.open_build;
  const progress = open?.target_progress;
  switch (pressed.operation) {
    case "run_checks_again":
      return JSON.stringify([
        shown?.checkable_merges.some(({ id }) => id === pressed.targetID) ?? null,
        open === undefined ? null : [open.change_id, open.started_at, progress?.target.id ?? null],
      ]);
    case "finish_build_setup":
      return JSON.stringify([progress?.target.id ?? null, progress?.target.id === pressed.targetID ? progress.setup.progress : null]);
    case "check_build_working_copy": {
      const review = progress?.target.id === pressed.targetID
        ? progress.worker_blockers.find(({ blocker }) => blocker.kind === "working_copy_review" && blocker.id === pressed.reviewID)
        : undefined;
      return JSON.stringify([
        progress?.target.id ?? null,
        review === undefined || review.blocker.kind !== "working_copy_review" ? null : review.blocker.observed_at,
      ]);
    }
    case "prepare_tests_again":
      return JSON.stringify([
        progress?.target.id ?? null,
        progress?.paused ?? null,
        build?.state === "started" && build.target_progress?.target.id === pressed.targetID ? build.test_writer.tests : null,
      ]);
  }
}

// controlShown reports whether shown still offers the control pressed named:
// Run checks again for its merge, Retry build setup for its stopped setup,
// Check again for its review, or Prepare tests again for its exact attempt.
function controlShown(pressed: PressedControl, shown: WorkspaceOverview | null, build: ChangeBuild["build"] | null): boolean {
  const progress = shown?.open_build?.target_progress;
  switch (pressed.operation) {
    case "run_checks_again":
      return shown?.checkable_merges.some(({ id }) => id === pressed.targetID) === true;
    case "finish_build_setup":
      return progress?.target.id === pressed.targetID && progress.setup.progress.state === "stopped";
    case "check_build_working_copy":
      return progress?.target.id === pressed.targetID &&
        progress.worker_blockers.some(({ blocker }) => blocker.kind === "working_copy_review" && blocker.id === pressed.reviewID);
    case "prepare_tests_again":
      return progress?.target.id === pressed.targetID && prepareAgainOffered(pressed.targetID, pressed.attempt, build);
  }
}

// settlesByRead narrows action to a press this module settles.
function settlesByRead(action: BuildOperation): action is UnconfirmedPress {
  return action.operation in unconfirmedResults;
}
