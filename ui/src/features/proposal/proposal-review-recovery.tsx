// The latest proposal offers one recovery action for the exact incomplete review.
import React, { useState } from "react";
import type { WorkspaceAddress } from "../../domain/journey";
import type { ReviewRecovery } from "../../types";
import type { WorkspaceActionAvailability, WorkspaceRequest } from "../../workspace-route";
import { Alert, Button, WorkspaceLink } from "../../ui";

export type ProposalReviewRecoveryProps = {
  action: ReviewRecovery["action"];
  changeID: string;
  revision: string;
  request: WorkspaceRequest;
  onRefresh: () => Promise<boolean>;
  availability: WorkspaceActionAvailability;
  secondary: boolean;
};

// The Work row and proposal must agree before showing a recovery action.
export function currentReviewRecovery(
  work: ReviewRecovery | undefined, proposal: ReviewRecovery | undefined,
): ReviewRecovery["action"] | undefined {
  const current = proposal?.action;
  const listed = work?.action;
  if (current === undefined || listed === undefined || current.kind !== listed.kind) return undefined;
  if (current.kind === "retry" && listed.kind === "retry" && current.review_id !== listed.review_id) return undefined;
  return current;
}

// Reading tabs return the owner to the exact proposal's recovery notice.
export function ProposalReviewRecoveryLink({ action, changeID, revision, onNavigate }: {
  action: ReviewRecovery["action"];
  changeID: string;
  revision: string;
  onNavigate: (address: WorkspaceAddress) => void;
}) {
  return <>The independent review is incomplete.{" "}<WorkspaceLink variant="accent"
    address={{ kind: "change", id: changeID, proposal: { revision, focus: "review-recovery" } }}
    onNavigate={onNavigate}>{action.kind === "retry" ? "Retry review in Overview" : "Check connection in Overview"}</WorkspaceLink></>;
}

// The latest proposal offers a retry for a confirmed stop or a way to check
// the existing session when Highbay cannot confirm its connection.
export function ProposalReviewRecovery({ action, changeID, revision, request, onRefresh, availability, secondary }: ProposalReviewRecoveryProps) {
  const [starting, setStarting] = useState(false);
  const [requested, setRequested] = useState(false);
  const [failure, setFailure] = useState<string>();

  async function retry(button: HTMLButtonElement, reviewID: string) {
    setStarting(true);
    setFailure(undefined);
    try {
      const result = await request("retry_design_review", { change_id: changeID, request_revision: revision, review_id: reviewID });
      if (result.ok || result.status === 409) {
        if (button === document.activeElement) {
          const main = button.closest("main");
          const heading = main?.querySelector<HTMLElement>("h1:not(.highbay-visually-hidden), .ui-question-card h2[tabindex='-1']");
          (heading ?? main?.closest<HTMLElement>("#highbay-workspace-view"))?.focus({ preventScroll: true });
        }
        if (result.ok) setRequested(true);
        await onRefresh();
      }
      if (!result.ok) setFailure(result.message);
    } finally {
      setStarting(false);
    }
  }

  if (action.kind === "reconnect") {
    return <Alert variant="warning" data-review-recovery="">
      <p role="status">Highbay cannot confirm that the Skeptic can receive this review.</p>
      <p>Open the Skeptic’s terminal from Agents, or check the current Skeptic session, and connect it to Project channel.</p>
    </Alert>;
  }
  if (requested) return <p className="overview-status" role="status">Review retry requested.</p>;
  return (
    <Alert variant="warning" data-review-recovery="">
      <p role="status">The independent review is incomplete.</p>
      {failure === undefined ? null : <p role="alert">{failure}</p>}
      <Button variant={secondary ? "secondary" : "primary"} availability={availability}
        busy={starting} busyLabel="Retrying review…" onClick={(event) => void retry(event.currentTarget, action.review_id)}>
        Retry review
      </Button>
    </Alert>
  );
}
