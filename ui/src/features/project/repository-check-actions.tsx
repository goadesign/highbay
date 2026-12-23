// Stop and Restart for a first-use repository check, which Discover shows
// beside the check they affect: the design dependency check or the tests.
import React, { useId } from "react";
import { Button } from "../../ui";
import type { WorkspaceAdoption } from "../../types";
import {
  designStartNotice, restartableCheck, stopHoldsRequests, stoppableCheck, type RepositoryCheck,
} from "../../domain/adoption";

// RepositoryCheckControls carry the owner's stop or restart to the server.
// pending is the request still in flight and error its refusal for a check the
// page still shows. A handler is absent where another panel presents the
// check, as Discover's migration panel does for its dependency check.
// takeRestartFocus reports, once, that this page stopped the check with this
// operation ID, so its Restart takes the focus Stop dropped. Discover can
// place the stopped check's panel elsewhere than the running one, so the page,
// not the panel, remembers the stop.
export interface RepositoryCheckControls {
  pending: "stop" | "restart" | null;
  error: string | null;
  onStop?: (check: RepositoryCheck) => void;
  onRestart?: (check: RepositoryCheck) => void;
  takeRestartFocus: (opID: string) => boolean;
}

// checkActionLabels name the check each button affects.
const checkActionLabels = {
  dependencies: { stop: "Stop dependency check", restart: "Restart dependency check" },
  baseline: { stop: "Stop tests", restart: "Restart tests" },
} as const;

// RepositoryCheckButtons renders Stop for the running check and Restart for
// the stopped one, named for the check they affect. The Restart of a check
// this page stopped takes the focus once, if Stop left the focus nowhere.
export function RepositoryCheckButtons({ stop, restart, controls, disabled, describedBy }: {
  stop?: RepositoryCheck;
  restart?: RepositoryCheck;
  controls: RepositoryCheckControls;
  disabled: boolean;
  describedBy?: string;
}) {
  const { pending, onStop, onRestart, takeRestartFocus } = controls;
  return (
    <>
      {stop === undefined || onStop === undefined ? null : (
        <Button
          variant="secondary"
          disabled={disabled || pending !== null}
          aria-describedby={describedBy}
          onClick={() => onStop(stop)}
        >
          {pending === "stop" ? "Stopping…" : checkActionLabels[stop.check].stop}
        </Button>
      )}
      {restart === undefined || onRestart === undefined ? null : (
        <Button
          ref={(button) => {
            if (button !== null && takeRestartFocus(restart.opID) && document.activeElement === document.body) {
              button.focus({ preventScroll: true });
            }
          }}
          variant="primary"
          disabled={disabled || pending !== null}
          aria-describedby={describedBy}
          onClick={() => onRestart(restart)}
        >
          {pending === "restart" ? "Restarting…" : checkActionLabels[restart.check].restart}
        </Button>
      )}
    </>
  );
}

// DependencyCheckSection presents the design dependency check that saved
// requests on this commit wait for: Stop while it runs, its stopping state,
// and Restart once stopped. A saved request shows the running check's notice
// above the panel, so the section leaves it out there.
export function DependencyCheckSection({ adoption, inFeatureBrief, controls, disabled }: {
  adoption: WorkspaceAdoption;
  inFeatureBrief: boolean;
  controls: RepositoryCheckControls;
  disabled: boolean;
}) {
  const noticeID = useId();
  const stoppable = controls.onStop === undefined ? undefined : stoppableCheck(adoption);
  const restartable = controls.onRestart === undefined ? undefined : restartableCheck(adoption);
  const stop = stoppable?.check === "dependencies" ? stoppable : undefined;
  const restart = restartable?.check === "dependencies" ? restartable : undefined;
  const running = adoption.next_action === "checking_design_dependencies" && controls.onStop !== undefined;
  if (!running && restart === undefined) return null;
  const notice = inFeatureBrief && restart === undefined
    ? undefined
    : [designStartNotice(adoption), stop === undefined ? undefined : stopHoldsRequests].filter(Boolean).join(" ");
  return (
    <div className="adoption-baseline" aria-label="Design dependency check">
      {notice === undefined ? null : <p className="adoption-baseline-copy" id={noticeID} role="status">{notice}</p>}
      {controls.error === null ? null : <p className="workspace-error" role="alert">{controls.error}</p>}
      {stop === undefined && restart === undefined ? null : (
        <div className="adoption-actions">
          <RepositoryCheckButtons
            stop={stop} restart={restart} controls={controls} disabled={disabled}
            describedBy={notice === undefined ? undefined : noticeID}
          />
        </div>
      )}
    </div>
  );
}
