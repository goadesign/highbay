// The latest proposal offers one recovery action for the exact review whose start failed.
import React, { useState } from "react";
import type { WorkspaceActionAvailability, WorkspaceRequest } from "../../workspace-route";
import { Alert, Button } from "../../ui";

// ProposalReviewRetry retries the displayed review and refreshes the saved
// proposal after Highbay confirms a Skeptic is available or the review changed.
export function ProposalReviewRetry({ changeID, reviewID, request, onRefresh, availability, secondary }: {
  changeID: string;
  reviewID: string;
  request: WorkspaceRequest;
  onRefresh: () => Promise<boolean>;
  availability: WorkspaceActionAvailability;
  secondary: boolean;
}) {
  const [starting, setStarting] = useState(false);
  const [available, setAvailable] = useState(false);
  const [failure, setFailure] = useState<string>();

  async function retry(button: HTMLButtonElement) {
    setStarting(true);
    setFailure(undefined);
    try {
      const result = await request("retry_design_review", { change_id: changeID, review_id: reviewID });
      if (result.ok || result.status === 409) {
        if (button === document.activeElement) {
          const main = button.closest("main");
          const heading = main?.querySelector<HTMLElement>("h1:not(.highbay-visually-hidden), .ui-question-card h2[tabindex='-1']");
          (heading ?? main?.closest<HTMLElement>("#highbay-workspace-view"))?.focus({ preventScroll: true });
        }
        if (result.ok) setAvailable(true);
        await onRefresh();
      }
      if (!result.ok) setFailure(result.message);
    } finally {
      setStarting(false);
    }
  }

  if (available) return <p className="overview-status" role="status">Waiting for the Skeptic.</p>;
  return (
    <Alert variant="warning" data-review-retry="">
      <p role="status">The design review couldn’t start.</p>
      {failure === undefined ? null : <p role="alert">{failure}</p>}
      <Button variant={secondary ? "secondary" : "primary"} availability={availability}
        busy={starting} busyLabel="Retrying review…" onClick={(event) => void retry(event.currentTarget)}>
        Retry review
      </Button>
    </Alert>
  );
}
