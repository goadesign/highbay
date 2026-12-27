// Saved-request Start, Plan change, and Retry delivery action block for BriefView.
import React, { useId } from "react";
import { Button } from "../../ui";
import type { SavedBriefProgress, StartState } from "../../domain/adoption";
import type { WorkspaceActionAvailability } from "../../workspace-route";

export interface BriefStartActionsProps {
  // startButton is the pre-built primary Start button carrying BriefView's focus-recovery ref.
  startButton: React.ReactNode;
  importReview?: React.ReactNode;
  startWithPlan: boolean;
  startWithRetry: boolean;
  planningDelivery: boolean;
  hasStartNotice: boolean;
  showRefresh: boolean;
  actionAvailability: WorkspaceActionAvailability;
  disabled: boolean;
  start: StartState;
  startProgress?: SavedBriefProgress;
  startChoiceRequired: boolean;
  sending: boolean;
  sendLabel: string;
  onPlanSaved?: () => void;
  onSend: () => void;
  onRefresh?: () => void;
}

// BriefStartActions renders one cohesive decision block for saved requests,
// pairing primary Start (or ServiceBoundaryReview) with secondary Plan change
// or Retry request delivery without duplicating primary buttons across cards.
export function BriefStartActions({
  startButton,
  importReview,
  startWithPlan,
  startWithRetry,
  planningDelivery,
  hasStartNotice,
  showRefresh,
  actionAvailability,
  disabled,
  start,
  startProgress,
  startChoiceRequired,
  sending,
  sendLabel,
  onPlanSaved,
  onSend,
  onRefresh,
}: BriefStartActionsProps) {
  const planNoticeID = useId();
  const retryNoticeID = useId();
  const starting = start === "starting";
  const startingPlan = starting && startProgress === "plan";
  const planButton = (
    <Button key="plan" variant="secondary" availability={actionAvailability}
      disabled={start === "held" || startChoiceRequired || (starting && !startingPlan) || sending}
      busy={startingPlan} busyLabel="Planning…"
      aria-describedby={planNoticeID}
      onClick={onPlanSaved}
    >
      Plan change
    </Button>
  );
  const retryButton = (
    <Button key="retry" variant="secondary" availability={actionAvailability}
      disabled={starting} busy={sending} busyLabel="Sending…"
      aria-describedby={retryNoticeID} onClick={onSend}>
      {sendLabel}
    </Button>
  );

  if (importReview !== undefined) {
    return (
      <>
        {importReview}
        {startWithPlan ? (
          <div className="brief-plan-under-review">
            <p className="brief-submit-note" id={planNoticeID}>Planning leaves these exceptions undecided.</p>
            {planButton}
          </div>
        ) : null}
        {startWithRetry ? (
          <div className="brief-plan-under-review">
            <p className="brief-submit-note" id={retryNoticeID}>
              {planningDelivery
                ? "Highbay could not confirm that the Architect received your planning request. Retry request delivery resends it without starting design."
                : "Highbay could not confirm that the Architect received your saved request. Retry request delivery resends it without starting design."}
            </p>
            {retryButton}
          </div>
        ) : null}
      </>
    );
  }

  return (
    <>
      {startWithRetry ? (
        <p>
          {planningDelivery
            ? "Highbay could not confirm that the Architect received your planning request."
            : "Highbay could not confirm that the Architect received your saved request."}
        </p>
      ) : null}
      {startWithPlan || startWithRetry || showRefresh ? (
        <div className="workspace-actions">
          {startButton}
          {startWithPlan ? planButton : null}
          {startWithRetry ? retryButton : null}
          {showRefresh && onRefresh !== undefined ? (
            <Button variant="ghost" disabled={disabled || starting} onClick={onRefresh}>
              Refresh repository status
            </Button>
          ) : null}
        </div>
      ) : startButton}
      {startWithPlan ? (
        <p className="brief-submit-note" id={planNoticeID}>
          {hasStartNotice
            ? "Plan change lets the Architect outline the scope now without running checks or starting design."
            : "Plan change lets the Architect outline the scope first without starting design."}
        </p>
      ) : null}
      {startWithRetry ? (
        <p className="brief-submit-note" id={retryNoticeID}>
          {planningDelivery
            ? "Retry request delivery resends your planning request without starting design."
            : "Retry request delivery resends the notice without starting design."}
        </p>
      ) : null}
    </>
  );
}
