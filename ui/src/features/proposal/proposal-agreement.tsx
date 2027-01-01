// Agreement always refers to the proposal the person is reading.
import React, { useId, useLayoutEffect, useRef, useState } from "react";
import {
  Alert, Button, DesignCheckLocation, DetailPane, ExternalBranchRecoveryLink, Ledger, LedgerRow, LinkButton, ModalDialog,
  WorkspaceLink, WorkspaceWriteButton, type DocumentEdits,
} from "../../ui";
import { architectureRepairTargetKey } from "../../domain/drawing-review";
import { designCheckLines } from "../../domain/design-path";
import { flowTitleQualifiers } from "../../domain/flow-titles";
import type { EarlierRequestLink, EarlierRequestStates } from "../../domain/earlier-requests";
import {
  EarlierRequestBlockers, earlierRequestConsequence, earlierRequestKinds, type EarlierRequestBlockerIDs,
} from "./earlier-request-blockers";
import type { DesignPosition, WalkPosition, WorkspaceAddress } from "../../domain/journey";
import type {
  ServicePlacement, StudioAgreementBlocker, StudioAgreementReadiness, StudioFlow, StudioSnapshot, TeamRoleState,
} from "../../types";
import type { WorkspaceActionAvailability, WorkspaceRequest } from "../../workspace-route";
import type { ProposalActionNotice } from "../../workspace-build-admission";
import { ProgramAdoptionReview } from "./program-adoption-review";
import {
  ProposalDependencyReview, ProposalRecoveryNotice,
  type ProposalDependencyChanges, type ProposalRecoveryActionProps,
} from "./proposal-dependency-review";
import {
  architectureNeedsReview, architectureOnlyAgreementBlocker,
  ProposalArchitectureReview, type AgreementArchitecture,
} from "./proposal-architecture";
import type { ReviewedProposal } from "../../workspace-agreement-review";
import {
  AgreementAttemptMessage, AgreementReviewValues, ProposalAgreementReview, type ProposalAgreementReviewProps,
} from "./proposal-agreement-review";

export type { AgreementArchitecture };

// ProposalActionMessage gives the person a direct route to the earlier
// proposal that stopped an Agreement, from either Proposal or Walk.
export function ProposalActionMessage({ notice, onNavigate }: {
  notice: ProposalActionNotice;
  onNavigate: (address: WorkspaceAddress) => void;
}) {
  return <AgreementAttemptMessage notice={notice} onNavigate={onNavigate} />;
}

// AgreementFilesPane names the single side file-review pane currently open
// beside Agreement so opening another review replaces it cleanly.
type AgreementFilesPane =
  | { kind: "program"; changeID: string; revision: string; serviceKey: string }
  | { kind: "dependencies"; changeID: string; revision: string };

// AgreementBuildEffect names what pressing Agree does beyond saving the
// agreement: start a new build, add to the open build, or save agreement alone.
export type AgreementBuildEffect = "start_build" | "update_build" | "agree_only";

// ProgramRequest is the earlier request that chose the existing program holding
// Agree, when this workspace lists it. resume is present only while the exact agreement this
// proposal builds on is set aside.
export interface ProgramRequest {
  title: string;
  address: WorkspaceAddress;
  availability: WorkspaceActionAvailability;
  resume?: () => void;
}

// ProposalAgreementProps ties both agreement choices to the proposal on screen.
export interface ProposalAgreementProps {
  agreementReview?: ProposalAgreementReviewProps;
  reviewed?: readonly ReviewedProposal[];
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
  blocker?: {
    message: string;
    hideUnavailableDependencies?: boolean;
    onOpenChecks?: React.MouseEventHandler<HTMLButtonElement>;
    onOpenHistory?: React.MouseEventHandler<HTMLButtonElement>;
    actionLabel?: string;
    programRequest?: ProgramRequest;
  };
  dependencyChanges?: ProposalDependencyChanges;
  proposalRecovery?: ProposalRecoveryActionProps;
  architecture?: AgreementArchitecture;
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
  // onRefreshProposal rereads the current proposal and its dependency comparison.
  onRefreshProposal?: () => void;
  holdFirst: boolean;
  onNavigate: (address: WorkspaceAddress) => void;
  onAgree: (waivedReviewID?: string, keepArchitecture?: boolean) => void;
  onHold?: (keepArchitecture?: boolean) => void;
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
    state, reviewID, reviewStatus, reviewDelivery, prominent, availability, pending, admission, blocker, dependencyChanges, proposalRecovery, architecture,
    launchUnavailable, launchChoices, buildEffect, includes, coverage, newServiceCode, waiting,
    holdFirst, onNavigate, onAgree, onHold, onRefreshProposal, walkAction, moreActions, reassurance, request, agreementReview, reviewed,
  } = props;
  const { flows, changeID, revision, saved, walk } = coverage;
  // Explicit architecture consent stays strictly in memory for the exact
  // proposal revision, commit, and separate drawing-review target on screen.
  const repairTargetKey = architectureRepairTargetKey(architecture?.evidence?.separate_repair);
  const archScope = JSON.stringify([changeID, revision, architecture?.expectedCommit ?? "", repairTargetKey]);
  const [archConsent, setArchConsent] = useState({ scope: archScope, keep: false });
  if (archConsent.scope !== archScope) setArchConsent({ scope: archScope, keep: false });
  const keepArchitecture = archConsent.scope === archScope && archConsent.keep;
  const showArchitecture = architecture !== undefined &&
    architectureNeedsReview(architecture.evidence, architecture.blockers);
  const onlyArchChoice = architecture === undefined ? undefined
    : architectureOnlyAgreementBlocker(architecture.blockers);
  const archRepairBlocker = architecture?.blockers.find(({ kind }) => kind === "architecture_repair");
  const dependencyUnavailable = state !== undefined && dependencyChanges?.kind === "unavailable"
    ? { message: dependencyChanges.reason } : undefined;
  const retryDependencies = dependencyChanges?.kind === "unavailable" && dependencyChanges.can_retry ? onRefreshProposal : undefined;
  const recoveryShownAbove = proposalRecovery !== undefined && blocker === undefined &&
    dependencyUnavailable !== undefined && retryDependencies === undefined;
  const earlierRecovery = !recoveryShownAbove && waiting.changed.length > 0 && proposalRecovery?.earlier !== undefined
    ? proposalRecovery : undefined;
  // Keep accessible aria-describedby guidance on disabled Agree while omitting
  // redundant visible copy only when Architecture review or ProposalRecoveryNotice
  // above already shows the sole remaining action and reason.
  const archBlockerShownAbove = recoveryShownAbove || (showArchitecture && blocker === undefined && dependencyUnavailable === undefined &&
    (archRepairBlocker !== undefined || (onlyArchChoice !== undefined && !keepArchitecture)));
  const effectiveBlocker: ProposalAgreementProps["blocker"] = blocker ?? dependencyUnavailable ?? (
    archRepairBlocker !== undefined ? { message: archRepairBlocker.message }
      : onlyArchChoice !== undefined && !keepArchitecture ? { message: onlyArchChoice.choiceBlocker.message }
        : undefined
  );
  const dependencyBlocksAgreement = dependencyUnavailable !== undefined &&
    effectiveBlocker?.message === dependencyUnavailable.message;
  const unlockedByArchConsent = onlyArchChoice !== undefined && keepArchitecture && effectiveBlocker === undefined;
  const effectiveState = unlockedByArchConsent
    ? onlyArchChoice.skepticRunning ? "skeptic_running" : "ready"
    : state;
  const ready = effectiveState === "ready" && effectiveBlocker === undefined;
  const reviewing = effectiveState === "skeptic_running" && effectiveBlocker === undefined;
  const submitKeepArchitecture = unlockedByArchConsent ? true : undefined;
  const reviewNote = reviewing ? pendingReviewText(reviewStatus, reviewDelivery)
    : ready && (reviewStatus === "reviewed" || reviewStatus === "same_model_family") ? "Review complete." : undefined;
  const choiceReview = agreementReview?.action;
  const needsChoiceReview = choiceReview !== undefined && choiceReview.phase !== "shown";
  const [controls, setControls] = useState<{
    revision: string;
    reviewID?: StudioAgreementReadiness["review_id"];
    reviewing: boolean;
    early: HTMLButtonElement | null;
    expanded: boolean;
  }>({ revision, reviewID, reviewing, early: null, expanded: false });
  // A replacement proposal can begin review before the page sees the earlier review end.
  if (controls.revision !== revision || controls.reviewID !== reviewID || controls.reviewing !== reviewing ||
    (needsChoiceReview && controls.early !== null)) {
    setControls({ revision, reviewID, reviewing, early: null, expanded: false });
  }
  const earlyOpen = !needsChoiceReview && reviewing && reviewID !== undefined && controls.reviewID === reviewID && controls.early !== null;
  // filesPane names the single open file-review side pane (adopted program or
  // changed dependency manifests) for the revision on screen, so opening
  // another review replaces it and Close never reveals an earlier pane.
  const [filesPane, setFilesPane] = useState<AgreementFilesPane>();
  const blockerID = useId();
  const coverageID = useId();
  const flowListID = useId();
  const earlierIDs: EarlierRequestBlockerIDs = {
    consequence: useId(), agreeFirst: useId(), alreadyAgreed: useId(), notReady: useId(), changed: useId(),
    unreadable: useId(), missing: useId(),
  };
  const feedback = useRef<HTMLDivElement>(null);
  const container = useRef<HTMLDivElement>(null);
  const agreeButton = useRef<HTMLButtonElement>(null);
  const message = admission?.message;
  useLayoutEffect(() => {
    if (message !== undefined && document.activeElement === document.body) feedback.current?.focus({ preventScroll: true });
  }, [message]);
  const coveredEarlierIDs = earlierRecovery?.earlier?.editor === undefined
    ? undefined : new Set(earlierRecovery.earlier.requests.map((item) => item.changeID));
  const displayedWaiting: Omit<EarlierRequestStates, "included"> = coveredEarlierIDs === undefined
    ? waiting : { ...waiting, changed: waiting.changed.filter((item) => !coveredEarlierIDs.has(item.changeID)) };
  const recoveryOwnsConsequence = coveredEarlierIDs !== undefined &&
    earlierRequestConsequence(displayedWaiting) === undefined;
  const earlier = <>
    {includes.length === 0 ? null : <div className="workspace-actions">
      <span>Includes</span>
      {includes.map(({ id, changeID, title, address }) => <WorkspaceLink key={id} address={address} onNavigate={onNavigate}>
        {title ?? <code>{changeID}</code>}
      </WorkspaceLink>)}
    </div>}
    <EarlierRequestBlockers waiting={displayedWaiting} ids={earlierIDs} onNavigate={onNavigate}
      hideConsequence={recoveryOwnsConsequence}
      recovery={earlierRecovery === undefined ? undefined : (
        <ProposalRecoveryNotice {...earlierRecovery} prominent={prominent}
          reasonID={recoveryOwnsConsequence ? earlierIDs.consequence : undefined} />
      )} />
  </>;
  const unfinishedFlows = agreementUnfinishedFlows({ ...props, state: effectiveState, blocker: effectiveBlocker });
  const qualifiers = flowTitleQualifiers(flows, (flow) => flow.key);
  const describesCoverage = unfinishedFlows.length > 0 ? coverageID : undefined;
  // A disabled Agree is described by what it waits for, the label of each
  // kind of earlier request shown, then any coverage note.
  const describesAgree = [
    earlierRequestConsequence(waiting) === undefined ? undefined : earlierIDs.consequence,
    ...earlierRequestKinds.filter((kind) => displayedWaiting[kind].length > 0).map((kind) => earlierIDs[kind]),
    describesCoverage,
  ].filter((id) => id !== undefined).join(" ") || undefined;
  const currentFlowKey = walk?.kind === "flow" ? walk.flowKey : undefined;
  const otherFlows = unfinishedFlows.filter((flow) => flow.key !== currentFlowKey);
  const currentUnfinished = otherFlows.length < unfinishedFlows.length;
  const closeEarlyAgreement = () => setControls({ ...controls, early: null, expanded: false });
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
  const agreeWithoutSkepticReview = "Agree without the Skeptic’s review";
  const earlyTitle = buildEffect === "update_build" ? "Update the build without the Skeptic’s review?"
    : buildEffect === "agree_only" ? `${agreeWithoutSkepticReview}?`
    : "Start the build without the Skeptic’s review?";
  const earlyConfirmLabel = buildEffect === "update_build" ? "Update build"
    : buildEffect === "agree_only" ? agreeWithoutSkepticReview
    : "Start build";
  const hold = needsChoiceReview || !ready || onHold === undefined ? null : <WorkspaceWriteButton variant={holdFirst ? prominent ? "primary" : "secondary" : "ghost"}
    availability={availability} aria-describedby={describesAgree} onClick={() => onHold(submitKeepArchitecture)}>
    Agree for after this build
  </WorkspaceWriteButton>;
  const preferHold = holdFirst && hold !== null;
  const agree = needsChoiceReview ? choiceReview.phase === "reading" ? null : (
    <Button key="review-earlier-choices" variant={prominent ? "primary" : "secondary"}
      disabled={choiceReview.disabled} onClick={choiceReview.act}>
      {choiceReview.phase === "retry" ? "Try again" : "Show updated choices"}
    </Button>
  ) : effectiveBlocker !== undefined ? (
    <Button variant={prominent ? "primary" : "secondary"} disabled aria-describedby={blockerID}>
      {agreeLabel}
    </Button>
  ) : ready ? <WorkspaceWriteButton ref={agreeButton} variant={preferHold && !prominent ? "ghost" : prominent && !preferHold ? "primary" : "secondary"}
    availability={availability} disabled={pending === undefined && launchUnavailable} busy={pending !== undefined}
    aria-describedby={describesAgree} onClick={() => onAgree(undefined, submitKeepArchitecture)}>
    {pending === "saving" ? "Saving agreement…" : pending === "adding" ? "Adding to build…" : agreeLabel}
  </WorkspaceWriteButton> : reviewing && reviewID !== undefined ? <WorkspaceWriteButton variant="secondary" availability={availability} aria-describedby={describesAgree}
    onClick={(event) => setControls({ ...controls, early: event.currentTarget, expanded: false })}>
    {agreeWithoutSkepticReview}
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
      {admission.onRetry === undefined ? <WorkspaceLink address={admission.link} onNavigate={onNavigate}
        variant={prominent && proposalRecovery === undefined ? "primary" : "accent"}>
        {admission.label}
      </WorkspaceLink> : <WorkspaceWriteButton variant="primary" availability={admission.availability}
        busy={admission.retrying} busyLabel="Adding to build…" onClick={admission.onRetry}>Retry build now</WorkspaceWriteButton>}
      {admission.onAskArchitect === undefined ? null : <Button variant="ghost" onClick={admission.onAskArchitect}>Ask Architect</Button>}
    </div>
    {proposalRecovery === undefined ? null : (
      <ProposalRecoveryNotice
        {...proposalRecovery}
        prominent={prominent && admission.onRetry === undefined}
        surface="notice"
      />
    )}
    {walkAction}
  </div>;
  const hasDependencyReview = state !== undefined && dependencyChanges !== undefined &&
    (dependencyChanges.kind === "unavailable" || dependencyChanges.files.length > 0);
  if (agree === null && agreementReview === undefined && walkAction === undefined && moreActions === undefined &&
    newServiceCode.length === 0 && !showArchitecture && !hasDependencyReview && proposalRecovery === undefined) return null;
  const newServices = newServiceCode.filter((placement) => placement.adopted_command_file_count === undefined);
  const recoveryReasonShownByBlocker = !recoveryShownAbove && proposalRecovery !== undefined && effectiveBlocker !== undefined &&
    !archBlockerShownAbove && effectiveBlocker.message === proposalRecovery.recovery.reason;
  const recoveryProminent = prominent && (state === undefined || recoveryShownAbove);

  return <div className="proposal-agreement" ref={container} tabIndex={-1}>
    {showArchitecture && architecture !== undefined ? (
      <ProposalArchitectureReview
        changeID={changeID}
        revision={revision}
        expectedCommit={architecture.expectedCommit}
        visit={architecture.visit}
        architecture={architecture.evidence}
        drawings={architecture.drawings}
        blockers={architecture.blockers}
        availability={availability}
        prominent={prominent}
        canAcceptArchitecture={onlyArchChoice !== undefined && blocker === undefined && dependencyUnavailable === undefined}
        keepArchitecture={keepArchitecture}
        onToggleKeepArchitecture={(keep) => setArchConsent({ scope: archScope, keep })}
        onRequestDesignChange={architecture.onRequestDesignChange}
        architectAction={architecture.architectAction}
        designAddress={architecture.designAddress}
        onNavigate={onNavigate}
        request={request}
        onRefresh={architecture.onRefresh}
      />
    ) : null}
    {earlyOpen ? null : coverageNote}
    {reviewNote === undefined ? null : <p className="proposal-agreement-note" role="status">{reviewNote}</p>}
    {pending === undefined || ready ? null : <p role="status">{pending === "saving" ? "Saving agreement…" : "Adding to build…"}</p>}
    {reassurance === undefined || (!ready && !reviewing) ? null : (
      <p className="proposal-agreement-note">{reassurance}</p>
    )}
    {ready || reviewing || earlierRecovery !== undefined ? earlier : null}
    {state === undefined ? null : newServiceCode.map((placement) => placement.adopted_command_file_count === undefined || placement.command_dir === undefined
      ? null : <ProgramAdoptionReview key={`${changeID}:${revision}:${placement.service_key}`}
        changeID={changeID} revision={revision} serviceKey={placement.service_key} serviceTitle={placement.title}
        command={placement.command_dir} implementation={placement.implementation_dir}
        fileCount={placement.adopted_command_file_count}
        active={filesPane?.kind === "program" && filesPane.changeID === changeID && filesPane.revision === revision && filesPane.serviceKey === placement.service_key}
        onOpen={() => setFilesPane({ kind: "program", changeID, revision, serviceKey: placement.service_key })}
        onClose={() => setFilesPane((current) => current?.kind === "program" && current.changeID === changeID && current.revision === revision &&
          current.serviceKey === placement.service_key ? undefined : current)} request={request} />)}
    {state === undefined ? null : (
      <ProposalDependencyReview
        key={`${changeID}:${revision}`}
        changeID={changeID}
        revision={revision}
        changes={dependencyChanges}
        active={filesPane?.kind === "dependencies" && filesPane.changeID === changeID && filesPane.revision === revision}
        hideUnavailableNote={dependencyBlocksAgreement || effectiveBlocker?.hideUnavailableDependencies === true ||
          effectiveBlocker?.onOpenChecks !== undefined}
        onOpen={() => setFilesPane({ kind: "dependencies", changeID, revision })}
        onClose={() => setFilesPane((current) => current?.kind === "dependencies" && current.changeID === changeID &&
          current.revision === revision ? undefined : current)}
        onRefreshProposal={onRefreshProposal}
        request={request}
      />
    )}
    {!recoveryShownAbove || proposalRecovery === undefined ? null : (
      <ProposalRecoveryNotice
        {...proposalRecovery}
        prominent={recoveryProminent}
        reasonID={blockerID}
        surface="notice"
      />
    )}
    {agreementReview === undefined ? null : <ProposalAgreementReview {...agreementReview} onNavigate={onNavigate} />}
    {needsChoiceReview || reviewed === undefined ? null : <AgreementReviewValues proposals={reviewed} />}
    {agreementAction === null && walkAction === undefined ? null : <div className="workspace-actions">
      {walkFirst ? walkAction : agreementAction}
      {walkFirst ? agreementAction : walkAction}
      {effectiveBlocker === undefined || recoveryShownAbove ? null : archBlockerShownAbove ? (
        <span id={blockerID} className="highbay-visually-hidden">{effectiveBlocker.message}</span>
      ) : (
        <div id={blockerID} className="proposal-agreement-note proposal-agreement-reason">
          <span>{effectiveBlocker.message}</span>
          {!dependencyBlocksAgreement || retryDependencies === undefined ? null : (
            <LinkButton variant="text" onClick={retryDependencies}>Try again</LinkButton>
          )}
          {effectiveBlocker.onOpenChecks === undefined ? null : (
            <LinkButton variant="text" aria-haspopup="dialog" onClick={effectiveBlocker.onOpenChecks}>View design checks</LinkButton>
          )}
          {effectiveBlocker.programRequest === undefined ? null : <div className="workspace-actions proposal-program-request">
            {effectiveBlocker.programRequest.resume === undefined ? null : (
              <WorkspaceWriteButton variant="secondary" availability={effectiveBlocker.programRequest.availability}
                onClick={effectiveBlocker.programRequest.resume}
                aria-label={`Resume ${effectiveBlocker.programRequest.title}`}>Resume</WorkspaceWriteButton>
            )}
            <WorkspaceLink variant="accent" address={effectiveBlocker.programRequest.address} onNavigate={onNavigate}>
              {effectiveBlocker.programRequest.title}
            </WorkspaceLink>
          </div>}
          {effectiveBlocker.onOpenHistory === undefined ? null : (
            <LinkButton variant="text" onClick={effectiveBlocker.onOpenHistory}>
              {effectiveBlocker.actionLabel ?? "View in History"}
            </LinkButton>
          )}
        </div>
      )}
    </div>}
    {recoveryShownAbove || earlierRecovery !== undefined || proposalRecovery === undefined ? null : (
      <ProposalRecoveryNotice
        {...proposalRecovery}
        prominent={recoveryProminent}
        hideReason={recoveryReasonShownByBlocker}
        surface={state === undefined ? "notice" : "inline"}
      />
    )}
    {alternateAgreement === null && moreActions === undefined ? null : <div className="workspace-actions">
      {alternateAgreement}
      {moreActions}
    </div>}
    {ready && !needsChoiceReview ? launchChoices : null}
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
      opener={earlyOpen ? controls.early ?? undefined : undefined}
      returnFocusTo={() => feedback.current ?? (agreeButton.current?.matches(":disabled") ? null : agreeButton.current) ?? container.current}
      onClose={closeEarlyAgreement} footer={<>
        <WorkspaceWriteButton variant="secondary" availability={availability} disabled={launchUnavailable} aria-describedby={describesCoverage}
          onClick={() => { if (earlyOpen) { closeEarlyAgreement(); onAgree(reviewID, submitKeepArchitecture); } }}>{earlyConfirmLabel}</WorkspaceWriteButton>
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
  blockers, snapshot, documentEdits, address, onNavigate, onRetryDependencies, returnTo, returnFocusTo, onClose,
}: {
  blockers: readonly StudioAgreementBlocker[];
  snapshot: StudioSnapshot;
  documentEdits?: DocumentEdits;
  address: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  onRetryDependencies?: () => void;
  returnTo: string;
  returnFocusTo?: HTMLElement;
  onClose: () => void;
}) {
  const dependency = blockers.find(({ kind }) => kind === "dependencies_unavailable");
  const checks = designCheckLines(blockers.filter(({ kind }) => kind !== "dependencies_unavailable"), snapshot);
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
          {dependency === undefined ? null : (
            <article className="dp-entry">
              <p>{dependency.message}</p>
              {onRetryDependencies === undefined ? null : (
                <LinkButton variant="text" onClick={onRetryDependencies}>Try again</LinkButton>
              )}
            </article>
          )}
        </>
      )}
    </DetailPane>
  );
}
