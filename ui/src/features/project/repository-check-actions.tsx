// Stop and Restart for a first-use repository check, which Discover shows
// beside the check they affect: the design dependency check or the tests.
import React, { useId, useRef } from "react";
import { WorkspaceWriteButton, useFocusOnRemoval } from "../../ui";
import type { WorkspaceActivity, WorkspaceAdoption } from "../../types";
import { selectRunningCheckObservation } from "../../domain/check-progress";
import {
  dependencyCheckPurpose, heldDesign, restartableCheck, stopHoldsDesign, stoppableCheck,
  type CheckAction, type OpenRequestCheck, type RepositoryCheck, type RepositoryCheckChange,
} from "../../domain/adoption";
import { RunningCheckNotice, runningCheckStopDescription } from "./running-check-status";

// RepositoryCheckControls carry the owner's actions to the server.
// changeFor gives a check its own action still in flight, or its
// refusal, and nothing for another check. A handler is absent where another
// panel presents the check, as Discover's migration panel does for its
// dependency check.
// takeRestartFocus reports, once, that this page stopped the check with this
// operation ID, so its Restart takes the focus Stop dropped.
// takeRestartedNoticeFocus reports, once, that this page restarted this check
// kind and a new running operation replaced it, so the running notice takes
// focus if moving the card dropped it to document.body. Discover can place the
// stopped check's panel elsewhere than the running one, so the page, not the
// panel, remembers both transitions.
export interface RepositoryCheckControls {
  changeFor: (opID: string) => CheckAction<RepositoryCheckChange> | undefined;
  onStop?: (check: RepositoryCheck) => void;
  onRestart?: (check: RepositoryCheck, keepFocus: boolean) => void;
  onRetryCleanup?: (opID: string) => void;
  takeRestartFocus: (opID: string) => boolean;
  takeRestartedNoticeFocus?: (check: RepositoryCheck["check"], runningOpID: string) => boolean;
}

// checkActionLabels name the check each button affects.
const checkActionLabels = {
  dependencies: { stop: "Stop dependency check", restart: "Restart dependency check" },
  baseline: { stop: "Stop tests", restart: "Restart tests" },
} as const;

// RepositoryCheckButtons renders Stop for the running check and Restart for
// the stopped one, named for the check they affect. describedBy names what
// describes Restart, if anything does. stopDescribedBy lists what describes
// Stop: its notice, and what stopping holds where the notice shows it. The
// Restart of a check this page stopped takes the focus once it can be used,
// if Stop left the focus nowhere.
// Restart is replaced once the check runs again, and the server names no new
// check to hand the focus to, so the Restart the owner just pressed moves the
// focus to restartFocusTo, the check's notice or heading: it stays beside the
// check whatever the check does next, Tab reaches Stop from it, and a
// repeated Enter there does nothing.
export function RepositoryCheckButtons({
  stop, restart, controls, disabled, describedBy, stopDescribedBy, restartFocusTo, recoverFocus,
}: {
  stop?: RepositoryCheck;
  restart?: RepositoryCheck;
  controls: RepositoryCheckControls;
  disabled: boolean;
  describedBy?: string;
  stopDescribedBy?: string;
  restartFocusTo: string;
  recoverFocus?: React.RefCallback<HTMLElement>;
}) {
  const { changeFor, onStop, onRestart, takeRestartFocus } = controls;
  const stopping = stop === undefined ? undefined : changeFor(stop.opID)?.pending;
  const restarting = restart === undefined ? undefined : changeFor(restart.opID)?.pending;
  return (
    <>
      {stop === undefined || onStop === undefined ? null : (
        <WorkspaceWriteButton
          ref={recoverFocus}
          variant="secondary"
          disabled={disabled || (stopping ?? null) !== null}
          aria-describedby={stopDescribedBy}
          onClick={() => onStop(stop)}
        >
          {stopping === "stop" ? "Stopping…" : checkActionLabels[stop.check].stop}
        </WorkspaceWriteButton>
      )}
      {restart === undefined || onRestart === undefined ? null : (
        <WorkspaceWriteButton
          ref={(button) => {
            // A read can show the stopped check while its Stop is still in
            // flight: the focus waits until Restart can take it.
            if (button !== null && !button.disabled && takeRestartFocus(restart.opID) &&
              document.activeElement === document.body) {
              button.focus({ preventScroll: true });
            }
          }}
          variant="primary"
          disabled={disabled || (restarting ?? null) !== null}
          aria-describedby={describedBy}
          onClick={(event) => {
            const focused = document.activeElement === event.currentTarget;
            if (focused) {
              document.getElementById(restartFocusTo)?.focus({ preventScroll: true });
            }
            onRestart(restart, focused);
          }}
        >
          {restarting === "restart" ? "Restarting…" : checkActionLabels[restart.check].restart}
        </WorkspaceWriteButton>
      )}
    </>
  );
}

// DependencyCheckSection presents the design dependency check that saved
// requests on this commit wait for: its purpose and Stop while it runs, then
// what its stop holds, and Restart once stopped. It owns that state on the
// saved request's page as on Project Home. openRequest says how this check
// bears on the saved request open on the page, if any. On Discover's
// opening, which hides the repository heading and its badge, and where each
// view states what the stop holds beside the step it offers, a stopping or
// stopped check names its own state instead.
export function DependencyCheckSection({ adoption, activity, openRequest, discoverOpening, controls, disabled, recoverFocus }: {
  adoption: WorkspaceAdoption;
  activity?: readonly WorkspaceActivity[];
  openRequest: OpenRequestCheck | undefined;
  discoverOpening: boolean;
  controls: RepositoryCheckControls;
  disabled: boolean;
  recoverFocus?: React.RefCallback<HTMLElement>;
}) {
  const noticeID = useId();
  const noticeRef = useRef<HTMLParagraphElement>(null);
  const recoverNotice = useFocusOnRemoval(noticeRef, "[data-check-destination]");
  const stoppable = controls.onStop === undefined ? undefined : stoppableCheck(adoption);
  const restartable = controls.onRestart === undefined ? undefined : restartableCheck(adoption);
  const stop = stoppable?.check === "dependencies" ? stoppable : undefined;
  const restart = restartable?.check === "dependencies" ? restartable : undefined;
  // A passed check that keeps the slot for the next step has nothing running
  // to report or stop: the card's badge says it passed.
  const running = adoption.next_action === "checking_design_dependencies" &&
    adoption.dependency_check?.state !== "passed" && controls.onStop !== undefined;
  if (!running && restart === undefined) return null;
  const observation = selectRunningCheckObservation(adoption.dependency_check?.op_id, activity, adoption.running_check);
  const stopping = adoption.dependency_check?.state === "stopping";
  const held = restart !== undefined || stopping;
  const shown = stop ?? restart;
  const error = shown === undefined ? null : controls.changeFor(shown.opID)?.error ?? null;
  const notice = !held ? dependencyCheckPurpose
    : !discoverOpening ? heldDesign("dependencies", openRequest)
    : stopping ? "Stopping dependency check…" : "Dependency check stopped.";
  return (
    <div className="adoption-baseline" aria-label="Design dependency check">
      {/* A live step sentence says why the check runs; a check an earlier
          server started has none, so its card keeps the reason line. */}
      <RunningCheckNotice running={observation} id={noticeID} noticeRef={noticeRef} live={observation === undefined}
        focusCheck="dependencies" runningOpID={stop?.opID ?? observation?.op_id}
        takeRestartedNoticeFocus={controls.takeRestartedNoticeFocus}
        outdated={observation === undefined ? notice : undefined}
        purpose={observation?.progress.type === "unobserved" ? dependencyCheckPurpose : undefined}
        holds={stop === undefined ? undefined : stopHoldsDesign("dependencies")} />
      {error === null ? null : <p className="workspace-error" role="alert">{error}</p>}
      {stop === undefined && restart === undefined ? null : (
        <div className="adoption-actions">
          <RepositoryCheckButtons
            stop={stop} restart={restart} controls={controls} disabled={disabled} recoverFocus={recoverFocus ?? recoverNotice}
            describedBy={noticeID} stopDescribedBy={runningCheckStopDescription(noticeID)} restartFocusTo={noticeID}
          />
        </div>
      )}
    </div>
  );
}
