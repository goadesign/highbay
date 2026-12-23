// The owner's actions on repository and Tester checks, and the server's
// answer that stays readable after the corresponding control leaves the page.
import { restartableCheck, stoppableCheck, type CheckAction, type RepositoryCheck } from "./domain/adoption";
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

// CheckConfirmation belongs to the operation the owner saw when confirming.
type CheckConfirmation = CheckAction<"confirm">;

// CheckChange is the owner's Stop or Restart, bound to the check it acts on.
type CheckChange = CheckAction<"stop" | "restart">;

// changedCheckStatus announces that the check the page showed was confirmed,
// stopped, restarted or replaced elsewhere first, or ended on its own, so
// Discover now shows another step.
export const changedCheckStatus = "This check changed. Discover shows its current state.";

// serverAnswerAfterChange reports whether a failed Confirm, Stop or Restart
// whose action the refreshed workspace no longer offers carries the server's
// own answer about this request. Only the declared conflict means another tab
// or the check itself changed it first. Any other answer, such as a save that
// took effect but could not be flushed, stays readable after the refresh.
function serverAnswerAfterChange<T>(result: Outcome<T>): result is { ok: false } & Failure {
  return !result.ok && result.kind === "server" && result.body?.name !== "conflict";
}

// createCheckActions owns the actions for one page session. closeCheckGuide
// closes How to check for a check whose confirmation ends its subject.
export function createCheckActions(host: CheckActionsHost, closeCheckGuide: (opID: string) => void) {
  let confirmation: CheckConfirmation | undefined;
  // restartFocus names the check the owner stopped from this page, whose
  // Restart takes the focus once when it appears; see takeRestartFocus.
  let restartFocus: string | undefined;
  // checkChange is the owner's latest Stop or Restart, bound to its check;
  // see checkChangeFor.
  let checkChange: CheckChange | undefined;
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
    return actionSeq;
  }

  // showNotice keeps the server's answer to the action numbered seq, unless
  // the owner has started another repository check action since.
  function showNotice(seq: number, message: string) {
    if (seq !== actionSeq) return;
    notice = message;
    noticeFocus = true;
  }

  // reset forgets every action of the previous session.
  function reset() {
    confirmation = undefined;
    checkChange = undefined;
    restartFocus = undefined;
    beginAction();
  }

  // reconcile drops a refusal once the latest workspace no longer offers its
  // action on its check.
  function reconcile(adoption: WorkspaceAdoption | undefined, pendingChecks: readonly (string | undefined)[]) {
    if (confirmation?.pending === null && !pendingChecks.includes(confirmation.opID)) confirmation = undefined;
    // A refusal belongs to its check while the workspace offers that check
    // the same Stop or Restart; a later offer is a new chance.
    if (checkChange?.pending === null &&
      ![stoppableCheck(adoption)?.opID, restartableCheck(adoption)?.opID].includes(checkChange.opID)) checkChange = undefined;
  }

  // confirmationFor gives the notice only the action for its own check.
  function confirmationFor(opID: string): CheckConfirmation | undefined {
    return confirmation?.opID === opID ? confirmation : undefined;
  }

  // confirmationSubject binds a reply to the check whose resources it releases.
  function confirmationSubject(opID: string): "repository" | "tester" | undefined {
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
    // The guide's subject ends with this confirmation, so it closes first.
    closeCheckGuide(opID);
    const action: CheckConfirmation = { opID, pending: "confirm", error: null };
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
    if (current === opID && !result.ok) confirmation = { opID, pending: null, error: result.message };
    else if (result.ok && (current === undefined || current === opID)) {
      host.announceStatus(subject === "tester"
        ? "Commands confirmed stopped. The Tester can submit a fresh report."
        : "Highbay removed the check’s temporary files.");
    } else if (serverAnswerAfterChange(result)) showNotice(seq, result.message);
    else host.announceStatus(changedCheckStatus);
    host.render();
  }

  // checkChangeFor gives a check only the Stop or Restart of its own
  // operation, so another check's request in flight or refusal never disables
  // or labels it.
  function checkChangeFor(opID: string): CheckChange | undefined {
    return checkChange?.opID === opID ? checkChange : undefined;
  }

  // Stop the running check, or restart the stopped one, that the owner sees.
  // A refusal shows beside the check only while the refreshed workspace still
  // offers the same action on that check. Otherwise a declared conflict means
  // another tab, or the check itself, changed it first, and the page announces
  // that Discover shows its current state; any other server answer, such as a
  // stop saved but not flushed, becomes the check notice. A change to another
  // check while this one is on its way replaces it, and this reply then
  // changes nothing on the page.
  async function changeCheck(step: "stop" | "restart", check: RepositoryCheck) {
    if ((checkChangeFor(check.opID)?.pending ?? null) !== null || !host.canAct()) return;
    const action: CheckChange = { opID: check.opID, pending: step, error: null };
    checkChange = action;
    const seq = beginAction();
    if (step === "stop") restartFocus = check.opID;
    host.render();
    const payload = { op_id: check.opID };
    const result = step === "stop"
      ? await host.request("stop_repository_check", payload)
      : await host.request("retry_repository_check", payload);
    if (checkChange !== action) return;
    await host.refresh();
    if (checkChange !== action) return;
    checkChange = undefined;
    const adoption = host.getAdoption();
    const offered = step === "stop" ? stoppableCheck(adoption) : restartableCheck(adoption);
    const subject = check.check === "dependencies" ? "dependency check" : "tests";
    if (step === "stop" && !result.ok && restartFocus === check.opID) restartFocus = undefined;
    if (result.ok) host.announceStatus(step === "stop" ? `Stopping the ${subject}.` : `Restarted the ${subject}.`);
    else if (offered?.opID === check.opID) checkChange = { ...action, pending: null, error: result.message };
    else if (serverAnswerAfterChange(result)) showNotice(seq, result.message);
    else host.announceStatus(changedCheckStatus);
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
    confirmCheckStopped,
    stopCheck: (check: RepositoryCheck) => changeCheck("stop", check),
    restartCheck: (check: RepositoryCheck) => changeCheck("restart", check),
    takeRestartFocus,
    // checkNotice reads the server's answer the page shows, if any.
    checkNotice: () => notice,
    takeCheckNoticeFocus,
    checkChangeFor,
  };
}
