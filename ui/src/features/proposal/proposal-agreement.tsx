// Agreement always refers to the proposal the person is reading.
import React, { useId, useLayoutEffect, useRef, useState } from "react";
import {
  Alert, Button, DesignCheckLocation, DetailPane, ExternalBranchRecoveryLink, Ledger, LedgerRow, LinkButton, ModalDialog,
  WorkspaceLink, WorkspaceWriteButton, type DocumentEdits,
} from "../../ui";
import { designCheckLines } from "../../domain/design-path";
import { flowTitleQualifiers } from "../../domain/flow-titles";
import type { EarlierRequestLink, EarlierRequestStates } from "../../domain/earlier-requests";
import {
  EarlierRequestBlockers, earlierRequestConsequence, earlierRequestKinds, type EarlierRequestBlockerIDs,
} from "./earlier-request-blockers";
import type { DesignPosition, WalkPosition, WorkspaceAddress } from "../../domain/journey";
import type { ServicePlacement, StudioAgreementBlocker, StudioAgreementReadiness, StudioFlow, StudioSnapshot, TeamRoleState } from "../../types";
import type { WorkspaceActionAvailability, WorkspaceRequest } from "../../workspace-route";
import { ProgramAdoptionReview } from "./program-adoption-review";

// AgreementBuildEffect names what pressing Agree does beyond saving the
// agreement: start a new build, add to the open build, or save agreement alone.
export type AgreementBuildEffect = "start_build" | "update_build" | "agree_only";

// ProposalAgreementProps ties both agreement choices to the proposal on screen.
export interface ProposalAgreementProps {
  reviewID?: StudioAgreementReadiness["review_id"];
  reviewStatus?: StudioSnapshot["skeptic_status"];
  reviewDelivery?: TeamRoleState["review_delivery"];
  state: StudioAgreementReadiness["state"] | undefined;
  // availability says whether agreement actions can run now; a lasting reason,
  // such as an earlier request Agree waits for, makes them unavailable.
  availability: WorkspaceActionAvailability;
  // pending is the person's own agreement request while its reply is outstanding.
  pending?: "saving" | "adding";
  admission?: {
    message?: string;
    waitMessage?: string;
    externalBranchRecovery?: boolean;
    availability: WorkspaceActionAvailability;
    retrying?: boolean;
    link: WorkspaceAddress;
    label: string;
    onRetry?: () => void;
    onAskArchitect?: () => void;
  };
  blocker?: { message: string; onOpenChecks?: React.MouseEventHandler<HTMLButtonElement> };
  launchUnavailable: boolean;
  launchChoices: React.ReactNode;
  buildEffect: AgreementBuildEffect;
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
  request: WorkspaceRequest;
  // waiting holds, in design order, the earlier requests Agree waits for.
  waiting: Omit<EarlierRequestStates, "included">;
  // onRequestUpdate drafts the change request this design needs for Agree.
  onRequestUpdate?: () => void;
  holdFirst: boolean;
  onNavigate: (address: WorkspaceAddress) => void;
  onAgree: (waivedReviewID?: string) => void;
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

// pendingReviewText distinguishes a terminal still joining Project channel,
// an unavailable status check, and a reviewer the proposal can wait on.
export function pendingReviewText(
  status: StudioSnapshot["skeptic_status"] | undefined,
  delivery?: TeamRoleState["review_delivery"],
) {
  if (status === "did_not_run" && delivery === "unknown") {
    return "Highbay cannot check the Skeptic’s status right now.";
  }
  if (status !== "running" && status !== "pending") return undefined;
  if (delivery === "joining") return "Waiting for the Skeptic to join Project channel.";
  if (delivery === "unknown") return "Highbay cannot check the Skeptic’s status right now.";
  return "Waiting for the Skeptic.";
}

// ProposalAgreement keeps related choices together in both the proposal and the walk.
export function ProposalAgreement(props: ProposalAgreementProps & { prominent: boolean }) {
  const {
    state, reviewID, reviewStatus, reviewDelivery, prominent, availability, pending, admission, blocker, launchUnavailable, launchChoices, buildEffect, includes, coverage, newServiceCode, waiting,
    holdFirst, onNavigate, onAgree, onHold, onRequestUpdate, walkAction, moreActions, reassurance, request,
  } = props;
  const { flows, changeID, revision, saved, walk } = coverage;
  const ready = state === "ready" && blocker === undefined;
  const reviewing = state === "skeptic_running" && blocker === undefined;
  const reviewNote = reviewing ? pendingReviewText(reviewStatus, reviewDelivery)
    : ready && (reviewStatus === "reviewed" || reviewStatus === "same_model_family") ? "Review complete." : undefined;
  const [controls, setControls] = useState({ revision, reviewID, reviewing, early: false, expanded: false });
  // A replacement proposal can begin review before the page sees the earlier review end.
  if (controls.revision !== revision || controls.reviewID !== reviewID || controls.reviewing !== reviewing) {
    setControls({ revision, reviewID, reviewing, early: false, expanded: false });
  }
  const earlyOpen = reviewing && reviewID !== undefined && controls.reviewID === reviewID && controls.early;
  // filesPane names the one adopted program whose files pane is open, for
  // the revision on screen: opening another program's files replaces it,
  // so Close never reveals an earlier program's pane.
  const [filesPane, setFilesPane] = useState<{ changeID: string; revision: string; serviceKey: string }>();
  const blockerID = useId();
  const coverageID = useId();
  const flowListID = useId();
  const earlierIDs: EarlierRequestBlockerIDs = {
    consequence: useId(), agreeFirst: useId(), alreadyAgreed: useId(), notReady: useId(), changed: useId(),
    unreadable: useId(), missing: useId(),
  };
  const feedback = useRef<HTMLDivElement>(null);
  const message = admission?.message;
  useLayoutEffect(() => {
    if (message !== undefined && document.activeElement === document.body) feedback.current?.focus({ preventScroll: true });
  }, [message]);
  const earlier = <>
    {includes.length === 0 ? null : <div className="workspace-actions">
      <span>Includes</span>
      {includes.map(({ id, changeID, title, address }) => <WorkspaceLink key={id} address={address} onNavigate={onNavigate}>
        {title ?? <code>{changeID}</code>}
      </WorkspaceLink>)}
    </div>}
    <EarlierRequestBlockers waiting={waiting} ids={earlierIDs} onNavigate={onNavigate} onRequestUpdate={onRequestUpdate} />
  </>;
  const unfinishedFlows = agreementUnfinishedFlows(props);
  const qualifiers = flowTitleQualifiers(flows, (flow) => flow.key);
  const describesCoverage = unfinishedFlows.length > 0 ? coverageID : undefined;
  // A disabled Agree is described by what it waits for, the label of each
  // kind of earlier request shown, then any coverage note.
  const describesAgree = [
    earlierRequestConsequence(waiting) === undefined ? undefined : earlierIDs.consequence,
    ...earlierRequestKinds.filter((kind) => waiting[kind].length > 0).map((kind) => earlierIDs[kind]),
    describesCoverage,
  ].filter((id) => id !== undefined).join(" ") || undefined;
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
  const agreeLabel = buildEffect === "update_build" ? "Agree and update build"
    : buildEffect === "agree_only" ? "Agree to design"
    : "Agree and build";
  const earlyTitle = buildEffect === "update_build" ? "Update the build without a completed review?"
    : buildEffect === "agree_only" ? "Agree without a completed review?"
    : "Start the build without a completed review?";
  const earlyConfirmLabel = buildEffect === "update_build" ? "Update build"
    : buildEffect === "agree_only" ? "Agree without review"
    : "Start build";
  const hold = !ready || onHold === undefined ? null : <WorkspaceWriteButton variant={holdFirst ? prominent ? "primary" : "secondary" : "ghost"}
    availability={availability} aria-describedby={describesAgree} onClick={onHold}>
    Agree for after this build
  </WorkspaceWriteButton>;
  const preferHold = holdFirst && hold !== null;
  const agree = blocker !== undefined ? (
    <Button variant={prominent ? "primary" : "secondary"} disabled aria-describedby={blockerID}>
      {agreeLabel}
    </Button>
  ) : ready ? <WorkspaceWriteButton variant={preferHold && !prominent ? "ghost" : prominent && !preferHold ? "primary" : "secondary"}
    availability={availability} disabled={pending === undefined && launchUnavailable} busy={pending !== undefined}
    aria-describedby={describesAgree} onClick={() => onAgree()}>
    {pending === "saving" ? "Saving agreement…" : pending === "adding" ? "Adding to build…" : agreeLabel}
  </WorkspaceWriteButton> : reviewing && reviewID !== undefined ? <WorkspaceWriteButton variant="secondary" availability={availability} aria-describedby={describesAgree}
    onClick={() => setControls({ ...controls, early: true, expanded: false })}>
    Agree without review
  </WorkspaceWriteButton> : null;
  const agreementAction = preferHold ? hold : agree;
  const alternateAgreement = preferHold ? agree : hold;
  const walkFirst = !prominent && !preferHold;
  if (admission !== undefined) return <div className="proposal-agreement" ref={feedback} tabIndex={-1}>
    <Alert role="status">
      <p>Your agreement is saved.</p>
      {admission.message === undefined ? (admission.waitMessage === undefined ? null : <p>{admission.waitMessage}</p>)
        : <p>{admission.message}</p>}
      {admission.externalBranchRecovery ? <p><ExternalBranchRecoveryLink /></p> : null}
    </Alert>
    <div className="workspace-actions">
      {admission.onRetry === undefined ? <WorkspaceLink address={admission.link} onNavigate={onNavigate} variant={prominent ? "primary" : "accent"}>
        {admission.label}
      </WorkspaceLink> : <WorkspaceWriteButton variant="primary" availability={admission.availability}
        busy={admission.retrying} busyLabel="Adding to build…" onClick={admission.onRetry}>Retry build now</WorkspaceWriteButton>}
      {admission.onAskArchitect === undefined ? null : <Button variant="ghost" onClick={admission.onAskArchitect}>Ask Architect</Button>}
    </div>
    {walkAction}
  </div>;
  if (agree === null && walkAction === undefined && moreActions === undefined && newServiceCode.length === 0) return null;
  const newServices = newServiceCode.filter((placement) => placement.adopted_command_file_count === undefined);

  return <div className="proposal-agreement">
    {earlyOpen ? null : coverageNote}
    {reviewNote === undefined ? null : <p className="proposal-agreement-note" role="status">{reviewNote}</p>}
    {pending === undefined || ready ? null : <p role="status">{pending === "saving" ? "Saving agreement…" : "Adding to build…"}</p>}
    {reassurance === undefined || (!ready && !reviewing) ? null : (
      <p className="proposal-agreement-note">{reassurance}</p>
    )}
    {ready || reviewing ? earlier : null}
    {state === undefined ? null : newServiceCode.map((placement) => placement.adopted_command_file_count === undefined || placement.command_dir === undefined
      ? null : <ProgramAdoptionReview key={`${changeID}:${revision}:${placement.service_key}`}
        changeID={changeID} revision={revision} serviceKey={placement.service_key} serviceTitle={placement.title}
        command={placement.command_dir} implementation={placement.implementation_dir}
        fileCount={placement.adopted_command_file_count}
        active={filesPane?.changeID === changeID && filesPane.revision === revision && filesPane.serviceKey === placement.service_key}
        onOpen={() => setFilesPane({ changeID, revision, serviceKey: placement.service_key })}
        onClose={() => setFilesPane((current) => current?.changeID === changeID && current.revision === revision &&
          current.serviceKey === placement.service_key ? undefined : current)} request={request} />)}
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
    {newServices.length === 0 ? null : (
      <Ledger label="New service code">
        {newServices.map((placement) => (
          <LedgerRow key={placement.service_key}>
            <p>{placement.title}: new code in <code className="change-file-text">{placement.implementation_dir}</code></p>
            {placement.command_dir === undefined ? null : (
              <p>{placement.title}: command in <code className="change-file-text">{placement.command_dir}</code></p>
            )}
          </LedgerRow>
        ))}
      </Ledger>
    )}
    <ModalDialog id="workspace-agree-early" open={earlyOpen}
      title={earlyTitle}
      availability={availability}
      onClose={closeEarlyAgreement} footer={<>
        <WorkspaceWriteButton variant="secondary" availability={availability} disabled={launchUnavailable} aria-describedby={describesCoverage}
          onClick={() => { if (earlyOpen) { closeEarlyAgreement(); onAgree(reviewID); } }}>{earlyConfirmLabel}</WorkspaceWriteButton>
        <Button variant="primary" onClick={closeEarlyAgreement}>Back to proposal</Button>
      </>}>
      <p>This accepts the proposal now. If the Skeptic reports findings later, you can read them in Validate.</p>
      {earlyOpen ? coverageNote : null}
      {launchChoices}
    </ModalDialog>
  </div>;
}

// ProposalDesignChecks shows the checks behind Agreement and returns focus to the opening control.
export function ProposalDesignChecks({
  blockers, snapshot, documentEdits, address, onNavigate, returnTo, returnFocusTo, onClose,
}: {
  blockers: readonly StudioAgreementBlocker[];
  snapshot: StudioSnapshot;
  documentEdits?: DocumentEdits;
  address: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  returnTo: string;
  returnFocusTo?: HTMLElement;
  onClose: () => void;
}) {
  const checks = designCheckLines(blockers, snapshot);
  return (
    <DetailPane place="rail" title="Design checks" returnTo={returnTo} returnFocusTo={returnFocusTo} onClose={onClose}>
      {blockers.length === 0 ? <p className="dp-lead">The design checks have passed.</p> : (
        <>
          {checks.lead === null ? null : <p className="dp-lead">{checks.lead}</p>}
          {checks.lines.map((row, index) => (
            <article className="dp-entry" key={`${index}-${row.fact}`}>
              <p>{row.fact}{row.source === null ? null : (
                <DesignCheckLocation file={row.source.file} line={row.source.line} snapshot={snapshot}
                  edits={documentEdits} address={address} onNavigate={onNavigate} />
              )}</p>
            </article>
          ))}
        </>
      )}
    </DetailPane>
  );
}
