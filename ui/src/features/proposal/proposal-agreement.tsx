// Agreement always refers to the proposal the person is reading.
import React, { useId, useLayoutEffect, useRef, useState } from "react";
import { Alert, Button, Ledger, LedgerRow, LinkButton, ModalDialog, WorkspaceLink } from "../../ui";
import { flowTitleQualifiers } from "../../domain/flow-titles";
import type { EarlierRequestLink, WaitingEarlierRequest } from "../../domain/earlier-requests";
import type { WalkPosition, WorkspaceAddress } from "../../domain/journey";
import type { ServicePlacement, StudioAgreementReadiness, StudioFlow } from "../../types";

// ProposalAgreementProps ties both agreement choices to the proposal on screen.
export interface ProposalAgreementProps {
  state: StudioAgreementReadiness["state"] | undefined;
  disabled: boolean;
  pending?: "saving" | "adding";
  admission?: {
    message?: string;
    busy: boolean;
    retrying?: boolean;
    link: WorkspaceAddress;
    label: string;
    onRetry?: () => void;
    onAskArchitect?: () => void;
  };
  blocker?: { message: string; onOpenChecks?: () => void };
  launchUnavailable: boolean;
  launchChoices: React.ReactNode;
  updating: boolean;
  includes: readonly EarlierRequestLink[];
  coverage: {
    flows: readonly StudioFlow[];
    affectedFlowKeys: ReadonlySet<string>;
    changeID: string;
    revision: string;
    saved?: true;
    walk?: WalkPosition;
  };
  newServiceCode: readonly (ServicePlacement & { title: string })[];
  // waitingFor lists, in design order, the earlier requests Agree waits for.
  waitingFor: readonly WaitingEarlierRequest[];
  holdFirst: boolean;
  onNavigate: (address: WorkspaceAddress) => void;
  onAgree: (early: boolean) => void;
  onHold?: () => void;
  walkAction?: React.ReactNode;
  moreActions?: React.ReactNode;
  reassurance?: string;
}

// agreementUnfinishedFlows lists affected flows when the person has an agreement choice.
export function agreementUnfinishedFlows({ state, blocker, coverage }: ProposalAgreementProps): StudioFlow[] {
  return blocker === undefined && (state === "ready" || state === "skeptic_running")
    ? coverage.flows.filter((flow) => coverage.affectedFlowKeys.has(flow.key) && !flow.complete) : [];
}

// ProposalAgreement keeps related choices together in both the proposal and the walk.
export function ProposalAgreement(props: ProposalAgreementProps & { prominent: boolean }) {
  const {
    state, prominent, disabled, pending, admission, blocker, launchUnavailable, launchChoices, updating, includes, coverage, newServiceCode, waitingFor,
    holdFirst, onNavigate, onAgree, onHold, walkAction, moreActions, reassurance,
  } = props;
  const { flows, changeID, revision, saved, walk } = coverage;
  const ready = state === "ready" && blocker === undefined;
  const reviewing = state === "skeptic_running" && blocker === undefined;
  const [controls, setControls] = useState({ revision, reviewing, early: false, expanded: false });
  // A replacement proposal can begin review before the page sees the earlier review end.
  if (controls.revision !== revision || controls.reviewing !== reviewing) {
    setControls({ revision, reviewing, early: false, expanded: false });
  }
  const earlyOpen = reviewing && controls.early;
  const blockerID = useId();
  const coverageID = useId();
  const flowListID = useId();
  const waitingID = useId();
  const feedback = useRef<HTMLDivElement>(null);
  const message = admission?.message;
  useLayoutEffect(() => {
    if (message !== undefined && document.activeElement === document.body) feedback.current?.focus({ preventScroll: true });
  }, [message]);
  // The note names the first earlier request the person can open, in design
  // order, and counts the rest, so the panel stays short however many there are.
  const named = waitingFor.find((item) => item.kind === "listed");
  const others = waitingFor.length - (named === undefined ? 0 : 1);
  const waitingNote = waitingFor.length === 0 ? null : (
    <p id={waitingID} className="proposal-agreement-note">
      {named === undefined
        ? `You can agree after the earlier ${waitingFor.length === 1 ? "request this design builds on is" : "requests this design builds on are"} ready. This project no longer lists ${waitingFor.length === 1 ? "it" : "them"}.`
        : <>
          You can agree after <WorkspaceLink address={named.address} onNavigate={onNavigate}>{named.title}</WorkspaceLink>
          {others === 0 ? " is ready." : ` and ${others} more earlier ${others === 1 ? "request" : "requests"} are ready.`}
        </>}
    </p>
  );
  const earlier = <>
    {includes.length === 0 ? null : <div className="workspace-actions">
      <span>Includes</span>
      {includes.map(({ id, title, address }) => <WorkspaceLink key={id} address={address} onNavigate={onNavigate}>{title}</WorkspaceLink>)}
    </div>}
    {waitingNote}
  </>;
  const unfinishedFlows = agreementUnfinishedFlows(props);
  const qualifiers = flowTitleQualifiers(flows, (flow) => flow.key);
  const describesCoverage = unfinishedFlows.length > 0 ? coverageID : undefined;
  // A disabled Agree names what it waits for before any coverage note.
  const describesAgree = [waitingNote === null ? undefined : waitingID, describesCoverage]
    .filter((id) => id !== undefined).join(" ") || undefined;
  const currentFlowKey = walk?.kind === "flow" ? walk.flowKey : undefined;
  const otherFlows = unfinishedFlows.filter((flow) => flow.key !== currentFlowKey);
  const currentUnfinished = otherFlows.length < unfinishedFlows.length;
  const closeEarlyAgreement = () => setControls({ ...controls, early: false, expanded: false });
  const openUnfinishedFlow = (address: WorkspaceAddress) => {
    closeEarlyAgreement();
    onNavigate(address);
  };
  const flowLink = (flow: StudioFlow) => {
    const qualifier = qualifiers.get(flow);
    const title = qualifier === undefined ? flow.title : `${flow.title} · ${qualifier}`;
    const example = flow.examples[0];
    return <WorkspaceLink address={{ kind: "change", id: changeID, proposal: { revision, saved, walk: {
      kind: "flow", flowKey: flow.key, path: example === undefined ? undefined : { kind: "example", key: example.key },
    } } }}
      onNavigate={openUnfinishedFlow}>{title}</WorkspaceLink>;
  };
  const firstUnfinished = unfinishedFlows[0];
  const listLabel = currentUnfinished
    ? `${otherFlows.length} other ${otherFlows.length === 1 ? "flow" : "flows"}`
    : `${otherFlows.length} unfinished flows`;
  const coverageNote = describesCoverage === undefined || firstUnfinished === undefined ? null : (
    <div className="proposal-agreement-coverage">
      <p id={coverageID}>
        {unfinishedFlows.length === 1 ? currentUnfinished
          ? "Highbay won’t generate a test for this unfinished flow."
          : <>Highbay won’t generate a test for {flowLink(firstUnfinished)}.</> : <>
          Highbay won’t generate tests for {currentUnfinished ? "this unfinished flow or " : ""}
          <LinkButton variant="text" aria-controls={flowListID} aria-expanded={controls.expanded}
            onClick={() => setControls({ ...controls, expanded: !controls.expanded })}>{listLabel}</LinkButton>.
        </>}
      </p>
      {unfinishedFlows.length < 2 ? null : (
        <div id={flowListID} className="proposal-agreement-flow-list" hidden={!controls.expanded}>
          <Ledger label="Unfinished flows">
            {otherFlows.map((flow) => <LedgerRow key={flow.key}>{flowLink(flow)}</LedgerRow>)}
          </Ledger>
        </div>
      )}
    </div>
  );
  const hold = !ready || onHold === undefined ? null : <Button variant={holdFirst ? prominent ? "primary" : "secondary" : "ghost"}
    disabled={disabled} aria-describedby={describesAgree} onClick={onHold}>
    Agree for after this build
  </Button>;
  const preferHold = holdFirst && hold !== null;
  const agree = blocker !== undefined ? (
    <Button variant={prominent ? "primary" : "secondary"} disabled aria-describedby={blockerID}>
      {updating ? "Agree and update build" : "Agree and build"}
    </Button>
  ) : ready ? <Button variant={preferHold && !prominent ? "ghost" : prominent && !preferHold ? "primary" : "secondary"}
    disabled={pending === undefined && (disabled || launchUnavailable)} aria-disabled={pending !== undefined || undefined}
    aria-describedby={describesAgree} onClick={() => { if (pending === undefined) onAgree(false); }}>
    {pending === "saving" ? "Saving agreement…" : pending === "adding" ? "Adding to build…"
      : updating ? "Agree and update build" : "Agree and build"}
  </Button> : reviewing ? <Button variant="secondary" disabled={disabled} aria-describedby={describesAgree}
    onClick={() => setControls({ ...controls, early: true, expanded: false })}>
    Agree before the review finishes
  </Button> : null;
  const agreementAction = preferHold ? hold : agree;
  const alternateAgreement = preferHold ? agree : hold;
  const walkFirst = !prominent && !preferHold;
  if (admission !== undefined) return <div className="proposal-agreement" ref={feedback} tabIndex={-1}>
    <Alert role="status"><p>Your agreement is saved.</p>{admission.message === undefined ? null : <p>{admission.message}</p>}</Alert>
    <div className="workspace-actions">
      {admission.onRetry === undefined ? <WorkspaceLink address={admission.link} onNavigate={onNavigate} variant="primary">
        {admission.label}
      </WorkspaceLink> : <Button variant="primary" aria-disabled={admission.busy}
        onClick={() => { if (!admission.busy) admission.onRetry?.(); }}>{admission.retrying ? "Adding to build…" : "Retry build now"}</Button>}
      {admission.onAskArchitect === undefined ? null : <Button variant="ghost" onClick={admission.onAskArchitect}>Ask Architect</Button>}
    </div>
    {walkAction}
  </div>;
  if (agree === null && walkAction === undefined && moreActions === undefined && newServiceCode.length === 0) return null;

  return <div className="proposal-agreement">
    {earlyOpen ? null : coverageNote}
    {pending === undefined || ready ? null : <p role="status">{pending === "saving" ? "Saving agreement…" : "Adding to build…"}</p>}
    {reassurance === undefined || (!ready && !reviewing) ? null : (
      <p className="proposal-agreement-note">{reassurance}</p>
    )}
    {ready || reviewing ? earlier : null}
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
    {alternateAgreement === null && moreActions === undefined ? null : <div className="workspace-actions">
      {alternateAgreement}
      {moreActions}
    </div>}
    {ready ? launchChoices : null}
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
    <ModalDialog id="workspace-agree-early" open={earlyOpen} title="Agree before the review finishes?"
      onClose={closeEarlyAgreement} footer={<>
        <Button variant="secondary" disabled={disabled || launchUnavailable} aria-describedby={describesCoverage}
          onClick={() => { closeEarlyAgreement(); onAgree(true); }}>Agree now</Button>
        <Button variant="primary" onClick={closeEarlyAgreement}>Wait for the review</Button>
      </>}>
      <p>{updating ? "The build will use this update without waiting for the review." : "The build will start without waiting for the review."}</p>
      <p>Findings appear in Validate before you approve. You can pause the build at any time.</p>
      {earlyOpen ? coverageNote : null}
      {launchChoices}
    </ModalDialog>
  </div>;
}
