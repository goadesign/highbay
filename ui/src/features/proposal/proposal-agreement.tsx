// Agreement always refers to the proposal the person is reading.
import React, { useId, useState } from "react";
import { Button, Ledger, LedgerRow, LinkButton, ModalDialog, WorkspaceLink } from "../../ui";
import type { WorkspaceAddress } from "../../domain/journey";
import type { ServicePlacement, StudioAgreementReadiness } from "../../types";

// ProposalAgreementProps ties both agreement choices to the proposal on screen.
export interface ProposalAgreementProps {
  state: StudioAgreementReadiness["state"] | undefined;
  prominent: boolean;
  disabled: boolean;
  pending?: boolean;
  blocker?: { message: string; onOpenChecks?: () => void };
  launchUnavailable: boolean;
  launchChoices: React.ReactNode;
  updating: boolean;
  includes: readonly { id: string; title: string; address: WorkspaceAddress }[];
  newServiceCode: readonly (ServicePlacement & { title: string })[];
  waitingForProposals: boolean;
  holdFirst: boolean;
  onNavigate: (address: WorkspaceAddress) => void;
  onAgree: (early: boolean) => void;
  onHold?: () => void;
  walkAction?: React.ReactNode;
  moreActions?: React.ReactNode;
  reassurance?: string;
}

// ProposalAgreement keeps related choices together in both the proposal and the walk.
export function ProposalAgreement({
  state, prominent, disabled, pending = false, blocker, launchUnavailable, launchChoices, updating, includes, newServiceCode, waitingForProposals,
  holdFirst, onNavigate, onAgree, onHold, walkAction, moreActions, reassurance,
}: ProposalAgreementProps) {
  const [earlyAgreement, setEarlyAgreement] = useState(false);
  const blockerID = useId();
  const earlier = <>
    {includes.length === 0 ? null : <div className="workspace-actions">
      <span>Includes</span>
      {includes.map(({ id, title, address }) => <WorkspaceLink key={id} address={address} onNavigate={onNavigate}>{title}</WorkspaceLink>)}
    </div>}
    {waitingForProposals ? <p className="proposal-agreement-note">You can agree after the earlier requests are ready.</p> : null}
  </>;
  const ready = state === "ready" && blocker === undefined;
  const reviewing = state === "skeptic_running" && blocker === undefined;
  const hold = !ready || onHold === undefined ? null : <Button variant={holdFirst ? prominent ? "primary" : "secondary" : "ghost"}
    disabled={disabled} onClick={onHold}>
    Agree for after this build
  </Button>;
  const preferHold = holdFirst && hold !== null;
  const agree = blocker !== undefined ? (
    <Button variant={prominent ? "primary" : "secondary"} disabled aria-describedby={blockerID}>
      {updating ? "Agree and update build" : "Agree and build"}
    </Button>
  ) : ready ? <Button variant={preferHold && !prominent ? "ghost" : prominent && !preferHold ? "primary" : "secondary"}
    disabled={disabled || launchUnavailable} onClick={() => onAgree(false)}>
    {pending ? (updating ? "Updating build…" : "Starting build…") : (updating ? "Agree and update build" : "Agree and build")}
  </Button> : reviewing ? <Button variant="secondary" disabled={disabled} onClick={() => setEarlyAgreement(true)}>
    Agree before the review finishes
  </Button> : null;
  const agreementAction = preferHold ? hold : agree;
  const alternateAgreement = preferHold ? agree : hold;
  const walkFirst = !prominent && !preferHold;
  if (agree === null && walkAction === undefined && moreActions === undefined && newServiceCode.length === 0) return null;

  return <div className="proposal-agreement">
    {newServiceCode.length === 0 ? null : (
      <Ledger label="New service code">
        {newServiceCode.map((placement) => (
          <LedgerRow key={placement.service_key}>
            <p>{placement.title}: new code in <code className="change-file-text">{placement.implementation_dir}</code></p>
            {placement.command_dir === undefined ? null : (
              <p>{placement.title}: command in <code className="change-file-text">{placement.command_dir}</code></p>
            )}
          </LedgerRow>
        ))}
      </Ledger>
    )}
    {agreementAction === null && walkAction === undefined ? null : <div className="workspace-actions">
      {walkFirst ? walkAction : agreementAction}
      {walkFirst ? agreementAction : walkAction}
      {blocker !== undefined ? (
        <div id={blockerID} className="proposal-agreement-note proposal-agreement-reason">
          <span>{blocker.message}</span>
          {blocker.onOpenChecks === undefined ? null : (
            <LinkButton variant="text" aria-haspopup="dialog" onClick={blocker.onOpenChecks}>View design checks</LinkButton>
          )}
        </div>
      ) : null}
    </div>}
    {reassurance === undefined || (!ready && !reviewing) ? null : (
      <p className="proposal-agreement-note">{reassurance}</p>
    )}
    {ready ? launchChoices : null}
    {ready || reviewing ? earlier : null}
    {alternateAgreement === null && moreActions === undefined ? null : <div className="workspace-actions">
      {alternateAgreement}
      {moreActions}
    </div>}
    <ModalDialog id="workspace-agree-early" open={reviewing && earlyAgreement} title="Agree before the review finishes?"
      onClose={() => setEarlyAgreement(false)} footer={<>
        <Button variant="secondary" disabled={disabled || launchUnavailable}
          onClick={() => { setEarlyAgreement(false); onAgree(true); }}>Agree now</Button>
        <Button variant="primary" onClick={() => setEarlyAgreement(false)}>Wait for the review</Button>
      </>}>
      <p>The independent review continues while {updating ? "the build takes the update" : "the build starts"}.</p>
      <p>If the review finds an issue afterwards, the build keeps going and you see the issue in Validate, before you approve.</p>
      <p>You can pause the build at any time.</p>
      {launchChoices}
    </ModalDialog>
  </div>;
}
