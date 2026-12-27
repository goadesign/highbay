// Saved-request missed-plan Retry recovery card and Start/Plan action block for BriefView.
import React, { useId } from "react";
import { Button, WorkspaceWriteButton } from "../../ui";
import type { SavedBriefProgress, StartState } from "../../domain/adoption";
import type { WorkspaceActionAvailability } from "../../workspace-route";

export interface MissedPlanRetryCardProps {
  importReview: boolean;
  importExceptionCount?: number;
  // startRunsChecks is true only when Start authorizes local checks that Retry
  // does not run.
  startRunsChecks: boolean;
  actionAvailability: WorkspaceActionAvailability;
  starting: boolean;
  sending: boolean;
  sendLabel: string;
  recoverFocus: (node: HTMLElement | null) => (() => void) | void;
  actionResult: React.ReactNode;
  onSend: () => void;
}

// MissedPlanRetryCard leads the saved request page when a planning-only
// notice was not confirmed, keeping the primary Retry action above the fold
// with copy focused strictly on what Retry does and leaves unchanged.
export function MissedPlanRetryCard({
  importReview,
  importExceptionCount,
  startRunsChecks,
  actionAvailability,
  starting,
  sending,
  sendLabel,
  recoverFocus,
  actionResult,
  onSend,
}: MissedPlanRetryCardProps) {
  const retryNoticeID = useId();
  const exceptions = importExceptionCount === 1 ? "this exception" : "these exceptions";
  const retryNote = importReview
    ? `Retrying sends your plan request without starting design or accepting ${exceptions}.`
    : startRunsChecks
      ? "Retrying sends your plan request without running checks or starting design."
      : "Retrying sends your plan request without starting design.";
  return (
    <div className="brief-delivery">
      <p id={retryNoticeID}>{retryNote}</p>
      <WorkspaceWriteButton key="retry" ref={recoverFocus} variant="primary" availability={actionAvailability}
        disabled={starting} busy={sending} busyLabel="Sending…"
        aria-describedby={retryNoticeID} onClick={onSend}>
        {sendLabel}
      </WorkspaceWriteButton>
      {actionResult}
    </div>
  );
}

export interface BriefStartActionsProps {
  // startButton is the pre-built Start button carrying BriefView's focus-recovery ref when leading.
  startButton: React.ReactNode;
  importReview?: React.ReactNode;
  importExceptionCount?: number;
  startWithPlan: boolean;
  // startRunsChecks is true only when Start authorizes local checks that Plan
  // does not start.
  startRunsChecks: boolean;
  showRefresh: boolean;
  actionAvailability: WorkspaceActionAvailability;
  disabled: boolean;
  start: StartState;
  startProgress?: SavedBriefProgress;
  startChoiceRequired: boolean;
  sending: boolean;
  // recoverFocus is BriefView's focus recovery: when an accepted plan or a
  // reread removes Plan change or Refresh while it holds focus, focus moves
  // to the page heading, unless the person has moved on.
  recoverFocus: (node: HTMLElement | null) => (() => void) | void;
  onPlanSaved?: () => void;
  onRefresh?: () => void;
}

// BriefStartActions renders the saved-request Start (or ServiceBoundaryReview)
// and optional secondary Plan change controls inside one decision card.
export function BriefStartActions({
  startButton,
  importReview,
  importExceptionCount,
  startWithPlan,
  startRunsChecks,
  showRefresh,
  actionAvailability,
  disabled,
  start,
  startProgress,
  startChoiceRequired,
  sending,
  recoverFocus,
  onPlanSaved,
  onRefresh,
}: BriefStartActionsProps) {
  const planNoticeID = useId();
  const starting = start === "starting";
  const startingPlan = starting && startProgress === "plan";
  const exceptions = importExceptionCount === 1 ? "this exception" : "these exceptions";
  const planButton = (
    <WorkspaceWriteButton key="plan" ref={recoverFocus} variant="secondary" availability={actionAvailability}
      disabled={start === "held" || startChoiceRequired || (starting && !startingPlan) || sending}
      busy={startingPlan} busyLabel="Planning…"
      aria-describedby={planNoticeID}
      onClick={onPlanSaved}
    >
      Plan change
    </WorkspaceWriteButton>
  );

  if (importReview !== undefined) {
    return (
      <>
        {importReview}
        {startWithPlan ? (
          <div className="brief-plan-under-review">
            <p className="brief-submit-note" id={planNoticeID}>Planning leaves {exceptions} undecided.</p>
            {planButton}
          </div>
        ) : null}
      </>
    );
  }

  return (
    <>
      {startWithPlan || showRefresh ? (
        <div className="workspace-actions">
          {startButton}
          {startWithPlan ? planButton : null}
          {showRefresh && onRefresh !== undefined ? (
            <Button ref={recoverFocus} variant="ghost" disabled={disabled || starting} onClick={onRefresh}>
              Refresh repository status
            </Button>
          ) : null}
        </div>
      ) : startButton}
      {startWithPlan ? (
        <p className="brief-submit-note" id={planNoticeID}>
          {startRunsChecks
            ? "Plan change lets the Architect outline the scope now without running checks or starting design."
            : "Plan change lets the Architect outline the scope first without starting design."}
        </p>
      ) : null}
    </>
  );
}
