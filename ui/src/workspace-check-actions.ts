// The owner's actions on repository and Tester checks, and the server's
// answer that stays readable after the corresponding control leaves the page.
import { restartableCheck, retryableBaselineCleanup, stoppableCheck, type CheckAction, type RepositoryCheck, type RepositoryCheckChange } from "./domain/adoption";
import type { Failure, Outcome } from "./transport";
import type { TesterCheckRecovery, WorkspaceAdoption } from "./types";
import type { WorkspaceRequest } from "./workspace-route";

// CheckActionsHost is what the actions need from the page: its requests, the
// workspace refresh and render, whether the owner can act now, the status
// announcement, and the loaded workspace's repository setup.
export interface CheckActionsHost {
  request: WorkspaceRequest;
  refresh: () => Promise<boolean>;
  render: () => void;
  canAct: () => boolean;
  announceStatus: (text: string) => void;
  // getAdoption reads the loaded workspace's repository setup, if any.
  getAdoption: () => WorkspaceAdoption | undefined;
  // getTesterCheckRecovery reads the pending confirmation for the Tester copy.
  getTesterCheckRecovery: () => TesterCheckRecovery | undefined;
}

// TrackedCheckAction remembers the exact control after the request settles.
// Only an eligible server answer can follow that control off the page.
type TrackedCheckAction<Step> = CheckAction<Step> & {
  step: Step;
  answerSeq?: number;
};

// CheckSubject identifies where the owner can find a check after it changes.
export type CheckSubject = "repository" | "tester";

// testerConfirmedStatus announces the server-derived result of confirming a
// stopped Tester check or test preparation without promising a fresh report
// after a preparation or replaced-build release.
function testerConfirmedStatus(confirmation: TesterCheckRecovery["confirmation"] | undefined): string {
  switch (confirmation) {
    case "prepare_tests":
      return "Commands confirmed stopped. Highbay can prepare the required tests again.";
    case "release_copy":
      return "Commands confirmed stopped. Highbay released the Tester’s working copy.";
    case "fresh_report":
      return "Commands confirmed stopped. The Tester can submit a fresh report.";
    case "resume_first":
    case undefined:
      return "Commands confirmed stopped.";
  }
}

// changedCheckStatus points the owner to the surface that owns the check
// when the action shown by the page is no longer available.
export function changedCheckStatus(subject: CheckSubject): string {
  return subject === "tester"
    ? "This test check changed. Check Project or Build for the current state."
    : "This check changed. Discover shows its current state.";
}

// serverAnswerAfterChange reports whether a failed Confirm, Stop or Restart
// whose action the refreshed workspace no longer offers carries the server's
// own answer about this request. Only the declared conflict means another tab
// or the check itself changed it first. Any other answer, such as a save that
// took effect but could not be flushed, stays readable after the refresh.
function serverAnswerAfterChange<T>(result: Outcome<T>): result is { ok: false } & Failure {
  return !result.ok && result.kind === "server" && result.body?.name !== "conflict";
}

// inlineRefusal keeps the reply with the action still offered by the page.
function inlineRefusal<Step>(
  action: TrackedCheckAction<Step>, result: { ok: false } & Failure, seq: number,
): TrackedCheckAction<Step> {
  return {
    ...action,
    pending: null,
    error: result.message,
    answerSeq: serverAnswerAfterChange(result) ? seq : undefined,
  };
}

// offeredCheck identifies the operation that still offers this exact action.
function offeredCheck(step: RepositoryCheckChange, adoption: WorkspaceAdoption | undefined): string | undefined {
  switch (step) {
    case "stop": return stoppableCheck(adoption)?.opID;
    case "restart": return restartableCheck(adoption)?.opID;
    case "retry_cleanup": return retryableBaselineCleanup(adoption);
  }
}

// createCheckActions owns the actions for one page session. closeCheckGuide
// closes How to check for a check whose confirmation ends its subject.
export function createCheckActions(host: CheckActionsHost, closeCheckGuide: (opID: string) => void) {
  let confirmation: TrackedCheckAction<"confirm"> | undefined;
  // restartFocus names the check the owner stopped from this page, whose
  // Restart takes the focus once when it appears; see takeRestartFocus.
  let restartFocus: string | undefined;
  // restartedNoticeFocus names the check the owner restarted from this page,
  // whose running notice takes focus once if moving the card drops focus to
  // document.body; see takeRestartedNoticeFocus.
  let restartedNoticeFocus: { check: RepositoryCheck["check"]; stoppedOpID: string } | undefined;
  // checkChange is the owner's latest action, bound to its check;
  // see checkChangeFor.
  let checkChange: TrackedCheckAction<RepositoryCheckChange> | undefined;
  // actionSeq numbers the owner's repository check actions, so only the
  // latest one's reply can show its notice.
  let actionSeq = 0;
  // notice is the server's answer to the owner's latest Confirm, Stop or
  // Restart after that action left the page. It is not bound to a check, so
  // refreshes keep it until the next repository check action.
  let notice: string | null = null;
  // noticeFocus says the notice takes the focus once when it appears; see
  // takeCheckNoticeFocus.
  let noticeFocus = false;

  // beginAction hands the notice to the owner's new repository check action,
  // including a run of the baseline tests: the previous answer goes, and no
  // earlier reply can show its own.
  function beginAction(): number {
    actionSeq += 1;
    notice = null;
    noticeFocus = false;
    restartedNoticeFocus = undefined;
    return actionSeq;
  }

  // showNotice keeps the server's answer to the action numbered seq, unless
  // the owner has started another repository check action since.
  function showNotice(seq: number, message: string, focus = true) {
    if (seq !== actionSeq) return;
    notice = message;
    noticeFocus = focus;
  }

  // reset forgets every action of the previous session.
  function reset() {
    confirmation = undefined;
    checkChange = undefined;
    restartFocus = undefined;
    beginAction();
  }

  // moveInlineAnswer lets a later workspace read carry a withdrawn control's
  // server answer onto the page without moving the reader's focus.
  function moveInlineAnswer(action: TrackedCheckAction<unknown>) {
    if (action.answerSeq !== undefined && action.error !== null) {
      showNotice(action.answerSeq, action.error, false);
    }
  }

  // reconcile removes an inline reply when the check no longer offers the
  // exact action. An older or failed read can leave a completed action on
  // screen, so this is also where its server answer can become the notice.
  function reconcile(adoption: WorkspaceAdoption | undefined, pendingChecks: readonly (string | undefined)[]) {
    if (confirmation?.pending === null && !pendingChecks.includes(confirmation.opID)) {
      moveInlineAnswer(confirmation);
      confirmation = undefined;
    }
    if (checkChange?.pending === null &&
        checkChange.opID !== offeredCheck(checkChange.step, adoption)) {
      moveInlineAnswer(checkChange);
      checkChange = undefined;
    }
  }

  // confirmationFor gives the notice only the action for its own check.
  function confirmationFor(opID: string): CheckAction<"confirm"> | undefined {
    return confirmation?.opID === opID ? confirmation : undefined;
  }

  // confirmationSubject binds a reply to the check whose resources it releases.
  function confirmationSubject(opID: string): CheckSubject | undefined {
    if (host.getAdoption()?.unconfirmed_check?.op_id === opID) return "repository";
    if (host.getTesterCheckRecovery?.()?.op_id === opID) return "tester";
    return undefined;
  }

  // Confirm that the commands of the check Highbay lost track of ended. A
  // different check can be confirmed while this response is still on its way.
  // A refusal shows beside the check while the refreshed workspace still asks
  // to confirm it; once it does not, a declared conflict is announced as a
  // changed check, and any other server answer becomes the check notice.
  async function confirmCheckStopped(opID: string) {
    const subject = confirmationSubject(opID);
    if (!host.canAct() || subject === undefined ||
        confirmationFor(opID)?.pending === "confirm") return;
    const confirmedTester = subject === "tester" ? host.getTesterCheckRecovery?.() : undefined;
    // The guide's subject ends with this confirmation, so it closes first.
    closeCheckGuide(opID);
    const action: TrackedCheckAction<"confirm"> = { opID, step: "confirm", pending: "confirm", error: null };
    confirmation = action;
    const seq = beginAction();
    host.render();
    const result = await host.request("confirm_check_stopped", { op_id: opID });
    if (confirmation !== action) return;
    // The workspace follow may already have read the change. Otherwise read
    // the saved state before interpreting the reply, even after a refusal.
    if (confirmationSubject(opID) === subject) await host.refresh();
    if (confirmation !== action) return;
    const current = subject === "tester"
      ? host.getTesterCheckRecovery?.()?.op_id : host.getAdoption()?.unconfirmed_check?.op_id;
    confirmation = undefined;
    if (current === opID && !result.ok) confirmation = inlineRefusal(action, result, seq);
    else if (result.ok && (current === undefined || current === opID)) {
      host.announceStatus(subject === "tester"
        ? testerConfirmedStatus(confirmedTester?.confirmation)
        : "Highbay removed the check’s temporary files.");
    } else if (serverAnswerAfterChange(result)) showNotice(seq, result.message);
    else host.announceStatus(changedCheckStatus(subject));
    host.render();
  }

  // checkChangeFor gives a check only the action for its own
  // operation, so another check's request in flight or refusal never disables
  // or labels it.
  function checkChangeFor(opID: string): CheckAction<RepositoryCheckChange> | undefined {
    return checkChange?.opID === opID ? checkChange : undefined;
  }

  // Stop or restart a repository check, or retry cleanup of its saved result.
  // A refusal shows beside the check only while the refreshed workspace still
  // offers the same action on that check. Otherwise a declared conflict means
  // another tab, or the check itself, changed it first, and the page announces
  // that Discover shows its current state; any other server answer, such as a
  // stop saved but not flushed, becomes the check notice. A change to another
  // check while this one is on its way replaces it, and this reply then
  // changes nothing on the page.
  async function changeCheck(step: RepositoryCheckChange, check: RepositoryCheck, keepFocus: boolean) {
    if ((checkChangeFor(check.opID)?.pending ?? null) !== null || !host.canAct()) return;
    if (step === "retry_cleanup" && offeredCheck(step, host.getAdoption()) !== check.opID) return;
    const action: TrackedCheckAction<RepositoryCheckChange> = { opID: check.opID, step, pending: step, error: null };
    checkChange = action;
    const seq = beginAction();
    if (step === "stop") restartFocus = check.opID;
    if (step === "restart" && keepFocus) restartedNoticeFocus = { check: check.check, stoppedOpID: check.opID };
    host.render();
    const payload = { op_id: check.opID };
    const result = step === "retry_cleanup" ? await host.request("retry_check_cleanup", payload) : step === "stop"
      ? await host.request("stop_repository_check", payload)
      : await host.request("retry_repository_check", payload);
    if (checkChange !== action) return;
    await host.refresh();
    if (checkChange !== action) return;
    checkChange = undefined;
    const offered = offeredCheck(step, host.getAdoption());
    const subject = check.check === "dependencies" ? "dependency check" : "tests";
    if (step === "stop" && !result.ok && restartFocus === check.opID) restartFocus = undefined;
    if (step === "restart" && !result.ok && restartedNoticeFocus?.stoppedOpID === check.opID) {
      restartedNoticeFocus = undefined;
    }
    if (result.ok) {
      const message = step === "retry_cleanup"
        ? result.result?.state === "cleanup_unverified" ? "Highbay couldn’t verify cleanup. Run a fresh check."
          : "Highbay removed the temporary files and can now use the check result."
        : step === "stop" ? `Stopping the ${subject}.` : `Restarted the ${subject}.`;
      host.announceStatus(message);
    } else if (offered === check.opID) checkChange = inlineRefusal(action, result, seq);
    else if (serverAnswerAfterChange(result)) showNotice(seq, result.message);
    else host.announceStatus(changedCheckStatus("repository"));
    host.render();
  }

  // takeRestartFocus reports, once, whether the Restart of the check with
  // opID is the one this page's accepted Stop left without focus. Discover can
  // place the stopped check's panel elsewhere than the running one, so the
  // controller, not the panel, remembers the stop.
  function takeRestartFocus(opID: string): boolean {
    if (restartFocus !== opID) return false;
    restartFocus = undefined;
    return true;
  }

  // takeRestartedNoticeFocus reports, once, whether the running check with
  // runningOpID replaces the stopped check this page just restarted. Discover
  // can move the running check's panel to another slot (for example, below a
  // newly-offered Start card), unmounting the stopped notice that Restart
  // focused, so the controller hands focus to the new running notice.
  function takeRestartedNoticeFocus(check: RepositoryCheck["check"], runningOpID: string): boolean {
    if (restartedNoticeFocus === undefined || restartedNoticeFocus.check !== check ||
      restartedNoticeFocus.stoppedOpID === runningOpID) {
      return false;
    }
    restartedNoticeFocus = undefined;
    return true;
  }

  // takeCheckNoticeFocus reports, once, that the notice just appeared. The
  // action that produced it may have left the page with the focus, which the
  // notice then takes, so the next Tab reaches the step Discover shows.
  function takeCheckNoticeFocus(): boolean {
    const take = noticeFocus;
    noticeFocus = false;
    return take;
  }

  return {
    beginAction,
    reset,
    reconcile,
    confirmationFor,
    confirmationSubject,
    confirmCheckStopped,
    stopCheck: (check: RepositoryCheck) => changeCheck("stop", check, false),
    restartCheck: (check: RepositoryCheck, keepFocus: boolean) => changeCheck("restart", check, keepFocus),
    retryCleanup: (opID: string) => changeCheck("retry_cleanup", { opID, check: "baseline" }, false),
    takeRestartFocus,
    takeRestartedNoticeFocus,
    // checkNotice reads the server's answer the page shows, if any.
    checkNotice: () => notice,
    takeCheckNoticeFocus,
    checkChangeFor,
  };
}
