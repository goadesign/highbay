// Agreement always refers to the proposal the person is reading.
import React, { useState } from "react";
import { Button, ModalDialog, WorkspaceLink } from "../../ui";
import type { WorkspaceAddress } from "../../domain/journey";
import type { StudioAgreementReadiness } from "../../types";

// ProposalAgreement keeps the same agreement and launch choices within reach in the walk.
export function ProposalAgreement({
  state, prominent, disabled, launchUnavailable, launchChoices, updating, includes, waitingForProposals, holdFirst, onNavigate, onAgree, onHold,
}: {
  state: StudioAgreementReadiness["state"] | undefined;
  prominent: boolean;
  disabled: boolean;
  launchUnavailable: boolean;
  launchChoices: React.ReactNode;
  updating: boolean;
  includes: readonly { id: string; title: string; address: WorkspaceAddress }[];
  waitingForProposals: boolean;
  holdFirst: boolean;
  onNavigate: (address: WorkspaceAddress) => void;
  onAgree: (early: boolean) => void;
  onHold?: () => void;
}) {
  const [earlyAgreement, setEarlyAgreement] = useState(false);
  const earlier = <>
    {includes.length === 0 ? null : <div className="workspace-actions">
      <span>Includes</span>
      {includes.map(({ id, title, address }) => <WorkspaceLink key={id} address={address} onNavigate={onNavigate}>{title}</WorkspaceLink>)}
    </div>}
    {waitingForProposals ? <p>Agreement opens when the earlier changes are ready.</p> : null}
  </>;
  const hold = onHold === undefined ? null : <Button variant={holdFirst ? "primary" : "ghost"} disabled={disabled} onClick={onHold}>
    Agree for after this build
  </Button>;
  if (state === "ready") return (
    <div className="proposal-agreement">
      {holdFirst ? hold : null}
      <Button variant={prominent && !holdFirst ? "primary" : "secondary"} disabled={disabled || launchUnavailable}
        onClick={() => onAgree(false)}>{updating ? "Agree and update build" : "Agree and build"}</Button>
      {holdFirst ? null : hold}
      {launchChoices}
      {earlier}
    </div>
  );
  if (state !== "skeptic_running") return null;
  return <>
    <Button variant="secondary" disabled={disabled} onClick={() => setEarlyAgreement(true)}>
      Agree before review finishes
    </Button>
    {earlier}
    <ModalDialog id="workspace-agree-early" open={earlyAgreement} title="Agree before the review finishes?"
      onClose={() => setEarlyAgreement(false)} footer={<>
        <Button variant="secondary" disabled={disabled || launchUnavailable}
          onClick={() => { setEarlyAgreement(false); onAgree(true); }}>Agree now</Button>
        <Button variant="primary" onClick={() => setEarlyAgreement(false)}>Wait for the review</Button>
      </>}>
      <p>The independent review continues while {updating ? "the build takes the update" : "the build starts"}.</p>
      <p>If the review finds an issue, the build keeps going and you see the issue at the verdict before you approve.</p>
      {launchChoices}
    </ModalDialog>
  </>;
}
