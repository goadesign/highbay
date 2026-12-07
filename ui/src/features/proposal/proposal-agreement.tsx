// Agreement always refers to the proposal the person is reading.
import React, { useState } from "react";
import { Button, ModalDialog } from "../../ui";
import type { StudioAgreementReadiness } from "../../types";

// ProposalAgreement keeps the same agreement and launch choices within reach in the walk.
export function ProposalAgreement({ state, prominent, disabled, launchUnavailable, launchChoices, onAgree }: {
  state: StudioAgreementReadiness["state"] | undefined;
  prominent: boolean;
  disabled: boolean;
  launchUnavailable: boolean;
  launchChoices: React.ReactNode;
  onAgree: (early: boolean) => void;
}) {
  const [earlyAgreement, setEarlyAgreement] = useState(false);
  if (state === "ready") return (
    <div className="proposal-agreement">
      <Button variant={prominent ? "primary" : "secondary"} disabled={disabled || launchUnavailable}
        onClick={() => onAgree(false)}>Agree and build</Button>
      {launchChoices}
    </div>
  );
  if (state !== "skeptic_running") return null;
  return <>
    <Button variant="secondary" disabled={disabled} onClick={() => setEarlyAgreement(true)}>
      Agree before review finishes
    </Button>
    <ModalDialog id="workspace-agree-early" open={earlyAgreement} title="Agree before the review finishes?"
      onClose={() => setEarlyAgreement(false)} footer={<>
        <Button variant="secondary" disabled={disabled || launchUnavailable}
          onClick={() => { setEarlyAgreement(false); onAgree(true); }}>Agree now</Button>
        <Button variant="primary" onClick={() => setEarlyAgreement(false)}>Wait for the review</Button>
      </>}>
      <p>The independent review continues while the build starts.</p>
      <p>If the review finds an issue, the build keeps going and you see the issue at the verdict before you approve.</p>
      {launchChoices}
    </ModalDialog>
  </>;
}
