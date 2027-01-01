// WorkspaceStageBody selects and renders the primary stage view for the current WorkspaceAddress.
import React from "react";
import { BriefSources, OriginalBrief } from "./features/brief/brief-view";
import { ArchitectWork, ArchitectWorkSummary } from "./features/brief/architect-work";
import {
  BuildRequestsView,
  ProjectBuildBand, ProjectSetAside, type BuildAgreementRow,
} from "./features/build/build-view";
import type { SetAsidePlace, SetAsideSelection } from "./features/build/set-aside-dialog";
import { WorkspaceBuildStage } from "./workspace-build-stage";
import { WorkspaceCopyUpdates, type OpenCopyUpdateReview } from "./workspace-copy-updates";
import { WorkspaceTesterCheck } from "./workspace-tester-check";
import { existingProgramBlocker, mergeCheckActions, waitingBuildActions, workspaceBuildAction } from "./workspace-build-agreements";
import { CurrentDesignReadState, WorkspaceDesignTab } from "./workspace-design-tab";
import { proposalDocumentEditing } from "./workspace-document-editing";
import type { buildStageWork } from "./features/build/build-model";
import type { GuideStageWork } from "./workspace-stage-activity";
import { projectDiscoverEntry, WorkspaceAdoptionCards, WorkspaceBriefStage, WorkspaceProposalCommitStart, type AdoptionCardsOptions, type WorkspaceBriefStageProps } from "./workspace-adoption-cards";
import { ProjectHome, type ProjectMergeNotice } from "./features/project/project-view";
import { DependencyUpdate } from "./features/project/adoption-panel";
import type { RequestSendStatus } from "./features/project/discover-opening";
import { VerdictView, type VerdictLiveTrial } from "./features/verdict/verdict-view";
import { attemptMissingTestsOnly, verificationCanMerge, verificationPassed } from "./domain/verification";
import { sendUnsentAnswer, type ReadInlineAnswerDrafts, type UnsentProposalAnswer } from "./features/proposal/proposal-answer-drafts";
import { answerPostsToChannel } from "./features/proposal/decision-stepper";
import { ProposalReadFallback, ProposalVersionNotice } from "./features/proposal/proposal-read-fallback";
import { ProposalView } from "./features/proposal/proposal-view";
import { ProposalReviewRecoveryLink, currentReviewRecovery, reviewRecoveryTerminal } from "./features/proposal/proposal-review-recovery";
import { SavedProposalOverview } from "./features/proposal/proposal-preview";
import { agreementUnfinishedFlows, pendingReviewText, ProposalActionMessage, ProposalAgreement, type ProposalAgreementProps } from "./features/proposal/proposal-agreement";
import { hasAgreementReviewValues } from "./features/proposal/proposal-agreement-review";
import { pendingDesignUpdateBlocker } from "./features/proposal/proposal-dependency-review";
import { AnswerReceipt, savedReceiptChoices, type ReceiptDraftActions } from "./features/proposal/answer-receipt";
import { WalkView } from "./features/walk/walk-view";
import type { CorrectionRow } from "./domain/corrections";
import { WorkspaceProposalFeedback, workspaceProposalRecovery } from "./workspace-proposal-feedback";
import { InspectView } from "./features/inspect/inspect-view";
import type { keepDocumentDrafts } from "./features/inspect/document-drafts";
import type { DocumentEditing } from "./features/inspect/design-document";
import {
  AgentDiscoveryNotice, Button, DesignMarkdown, ExternalBranchRecoveryLink, LaunchChoicesBox, WorkspaceLink, WorkspaceStage,
  type QuestionDraft,
} from "./ui";
import type { AdoptionService, AdoptionStrategy } from "./domain/adoption";
import { designUpdateConflictAttention } from "./domain/design-note";
import { isActiveTestRepair } from "./domain/test-repair";
import { architectRefreshRecovery } from "./domain/drawing-review";
import { roleNeedsUserInput, serverRoleAttentionByHandle, type ConfigurableAgentRole } from "./domain/roles";
import {
  agreementArchitectureForProposal, canOfferAgreementAction, type ArchitectRefreshAction,
} from "./features/proposal/proposal-architecture";
import { installedClient, shownAgentModel, type AgentModels } from "./domain/launch-choices";
import { changeRevisionKey, isProposalOverview, type DesignPosition, type VerdictAddress, type WalkPosition, type WorkspaceAddress, workspaceURL } from "./domain/journey";
import { proposalWalkFlows } from "./domain/design-path";
import { earlierRequestStates, unavailableEarlierRequests } from "./domain/earlier-requests";
import type { StoredProposalAnswer, SubmittedAnswerDraft } from "./domain/proposal-answer-storage";
import { subjectReadNotice, type designReloadNotice, type SubjectReadError } from "./domain/subject-read";
import type { BuildAgreement, ChangeRevision, Operations, RoleAgentModel, StudioSnapshot, TestFindings, WorkspaceOverview } from "./types";
import type { Outcome, Transport } from "./transport";
import type { VerdictReplyRecovery } from "./workspace-verdict-actions";
import type { ProposalReplyChecks } from "./workspace-proposal-replies";
import type { AdoptionController } from "./workspace-adoption-controller";
import type { AgentsController } from "./workspace-agents-controller";
import { reviewedProposals, type AgreementOptions, type AgreementReviewAction } from "./workspace-agreement-review";
import type { BuildErrorNotice, designBuildRecovery, ProposalActionNotice } from "./workspace-build-admission";
import { pressNoticeText, type BuildPressNotice } from "./workspace-build-unconfirmed";
import type { CompanionController } from "./workspace-companion-controller";
import { cannotStartResult, trialRequest } from "./workspace-live-trial";
import { latestFromEarlierProposal, type WorkspaceNavigationOptions } from "./workspace-navigation";
import {
  proposalReviewArrival, reviseAnswersMessage, selectedDesignRevisionFor,
  type AddAgreements, type BuildOperation, type BuildRunActionState,
  type ProposalArrival, type SelectedChangeContent, type VerdictRead, type WorkspaceActionAvailability,
} from "./workspace-route";
export interface WorkspaceStageBodyProps {
  draftScope: string;
  visit?: number;
  projectName: string;
  reviewOpen: boolean;
  onToggleReview: () => void;
  onCloseReview: (changeID: string, revision: string) => void;
  mergeNotice?: ProjectMergeNotice;
  proposalArrival?: ProposalArrival;
  address: WorkspaceAddress;
  workspace: WorkspaceOverview;
  disconnected: boolean;
  actionAvailability: WorkspaceActionAvailability;
  buildAvailability: WorkspaceActionAvailability;
  buildRunAction: BuildRunActionState;
  showBuild: boolean;
  onPauseBuild?: () => void;
  heading: string | undefined;
  buildAddress: WorkspaceAddress;
  buildVerdict: VerdictAddress | undefined;
  building: boolean;
  missingAgreementTitle: boolean;
  agreementRow: (agreement: BuildAgreement) => { id: string; title: string; address: WorkspaceAddress };
  included: readonly BuildAgreementRow[];
  includedSetAside: readonly SetAsideSelection[];
  waitingAgreements: readonly BuildAgreementRow[];
  preparingAgreements: readonly BuildAgreementRow[];
  buildWaitingAgreements: readonly BuildAgreementRow[];
  setAsideAgreements: readonly BuildAgreementRow[];
  buildWork: ReturnType<typeof buildStageWork>;
  guideWork?: GuideStageWork;
  buildDesign: { targetID: string; snapshot: StudioSnapshot } | null;
  testFindings: TestFindings | null;
  testFindingsError: string | undefined;
  buildError: BuildErrorNotice | undefined;
  // buildPress is the notice for the last press of Run checks again, Retry
  // build setup or Check again, while its control is shown.
  buildPress: BuildPressNotice | undefined;
  // pendingBuild is the person's build press whose reply is outstanding.
  pendingBuild: BuildOperation | undefined;
  buildRecovery: ReturnType<typeof designBuildRecovery>;
  agreementPhase: "saving" | "adding" | undefined;
  mergedDesign: StudioSnapshot | null;
  verdict: VerdictRead | null;
  verdictError: string | null;
  verdictActionError: string | undefined;
  verdictReplyRecovery?: VerdictReplyRecovery;
  verdictPending: boolean;
  // onSelectSetAside opens the page's one Set aside confirmation, from the
  // place that offered the action.
  onSelectSetAside: (selection: SetAsideSelection, place: SetAsidePlace) => void;
  onMergeVerdict: (
    operation: "approve_and_merge" | "merge_change",
    payload: Operations["merge_change"]["request"],
    before: VerdictAddress,
  ) => Promise<"stale" | "settled">;
  onCheckTargetAgain: (targetID: string, before: VerdictAddress) => void;
  selected: SelectedChangeContent | null;
  changeTitle?: string;
  subjectError: SubjectReadError | null;
  designReload?: ReturnType<typeof designReloadNotice>;
  proposalError: ProposalActionNotice | null;
  agreementReview?: AgreementReviewAction;
  proposalPending: boolean;
  questionDraft: StoredProposalAnswer;
  observeInlineDrafts: (read: ReadInlineAnswerDrafts) => () => void;
  unsentAnswers: readonly UnsentProposalAnswer[];
  onDraftAnswer: (draft: QuestionDraft, question: string, source?: SubmittedAnswerDraft) => StoredProposalAnswer | undefined;
  historyButton: React.ReactNode;
  request: Transport;
  documentDrafts: ReturnType<typeof keepDocumentDrafts>;
  buildLaunchDraft: { revision: string; choices: AgentModels } | null;
  onChangeBuildLaunchChoice: (
    draft: { revision: string; choices: AgentModels },
    role: ConfigurableAgentRole,
    choice: RoleAgentModel,
  ) => void;
  onAgreeProposal: (
    options: AgreementOptions,
    addTo: AddAgreements["base"] | undefined,
    approved: readonly BuildAgreement[],
    subject: ChangeRevision,
  ) => void;
  onDeferProposal: (revision: ChangeRevision, next: WorkspaceAddress) => void;
  onUpdateProposal: <K extends "answer_decisions" | "change_design_answer" | "decline_revision" | "send_team_message">(
    operation: K,
    payload: Operations[K]["request"],
    next: WorkspaceAddress, submittedDraft?: SubmittedAnswerDraft,
  ) => Promise<Outcome<Operations[K]["result"]> | undefined>;
  proposalReplies: ProposalReplyChecks;
  requestActions: WorkspaceBriefStageProps["requestActions"];
  savedServiceChoices: Readonly<Record<string, AdoptionService>>;
  savedStrategyChoices: Readonly<Record<string, AdoptionStrategy>>;
  onChangeSavedService: (changeID: string, service: AdoptionService) => void;
  onChangeSavedStrategy: (changeID: string, strategy: AdoptionStrategy) => void;
  onStartSavedBrief: WorkspaceBriefStageProps["onStartSavedBrief"];
  onSendBrief: (changeID: string) => void;
  onContinueDesign: WorkspaceBriefStageProps["onContinueDesign"];
  composer: (keepImportsAt?: string) => React.ReactNode;
  hasUnsavedRequest: boolean; planningDraftReady?: boolean;
  // requestSend says whether the request form's request is unsettled and
  // carries the form's message.
  requestSend: RequestSendStatus;
  adoption: AdoptionController;
  serviceTitles: ReadonlyMap<string, string>;
  singleServiceKey: string | undefined;
  agents: AgentsController;
  companion: CompanionController;
  onNavigate: (next: WorkspaceAddress, content?: SelectedChangeContent | null, options?: WorkspaceNavigationOptions) => void;
  onReplaceNavigate?: (next: WorkspaceAddress) => void;
  onRefresh: () => Promise<boolean>;
  onRender: () => void;
  onUpdateBuild: (action: BuildOperation) => void;
  // openCopyReview opens the page's working copy review, which stays open
  // while the stage this body selects changes behind it.
  openCopyReview: OpenCopyUpdateReview;
}

export function WorkspaceStageBody(props: WorkspaceStageBodyProps): React.ReactElement {
  const {
    mergeNotice, proposalArrival, address, workspace, disconnected, actionAvailability, buildAvailability, buildRunAction, showBuild, onPauseBuild,
    heading, buildAddress, buildVerdict, building, missingAgreementTitle, agreementRow, includedSetAside,
    included, waitingAgreements, preparingAgreements, buildWaitingAgreements, setAsideAgreements, buildWork, guideWork, buildDesign,
    testFindings, testFindingsError, buildError, buildPress, pendingBuild, buildRecovery, agreementPhase,
    mergedDesign, verdict, verdictError, verdictActionError, verdictReplyRecovery, verdictPending, onSelectSetAside,
    onMergeVerdict, onCheckTargetAgain, selected, changeTitle, subjectError, designReload, proposalError, proposalPending, agreementReview,
    questionDraft, observeInlineDrafts, unsentAnswers, onDraftAnswer, historyButton, request,
    draftScope, visit, projectName, documentDrafts, buildLaunchDraft, onChangeBuildLaunchChoice,
    onAgreeProposal, onDeferProposal, onUpdateProposal, proposalReplies, requestActions, savedServiceChoices, savedStrategyChoices,
    onChangeSavedService, onChangeSavedStrategy, onStartSavedBrief,
    onSendBrief, onContinueDesign, composer, hasUnsavedRequest, planningDraftReady, requestSend, adoption,
    reviewOpen, onToggleReview, onCloseReview,
    serviceTitles, singleServiceKey, agents, companion, onNavigate, onReplaceNavigate, onRefresh, onRender, onUpdateBuild,
    openCopyReview,
  } = props;
  const disabled = actionAvailability !== "available";
  const subjectNotice = subjectError === null ? null : subjectReadNotice(subjectError);

  const { team, waiting } = workspace;
  const askAboutPendingAnswer = team.roles.some((role) => role.role === "guide" && role.state === "waiting")
    ? agents.openChannel : undefined;
  const roleAttention = serverRoleAttentionByHandle(waiting);
  const workspaceAdoption = workspace.adoption;
  const workspaceMigration = workspace.migration;
  const activeRepair = isActiveTestRepair(workspace.test_repair) ? workspace.test_repair : undefined;
  const renderAdoptionPanel = (options?: AdoptionCardsOptions, showMigration = true) => (
    <WorkspaceAdoptionCards
      workspaceAdoption={workspaceAdoption}
      activity={workspace.activity}
      testRepair={activeRepair}
      migration={showMigration ? workspaceMigration : undefined}
      designing={workspace.designing}
      roles={team.roles}
      roleAttention={roleAttention}
      adoption={adoption} request={request}
      availability={actionAvailability}
      primaryBaselineAction={false}
      options={options}
      requestActions={requestActions}
      onStartSavedBrief={onStartSavedBrief}
      onOpenTerminal={agents.openTerminal}
      onNavigate={onNavigate}
      onRefresh={onRefresh}
    />
  );
  const agentsState = agents.state;
  const companionState = companion.state;
  function renderProposalFeedback(changeID: string, revision: string, row: CorrectionRow,
    editable: boolean, availability: WorkspaceActionAvailability, position?: WalkPosition, branch?: string): React.ReactNode {
    return <WorkspaceProposalFeedback changeID={changeID} revision={revision} row={row} editable={editable}
      availability={availability} position={position} branch={branch} draftScope={draftScope} team={team}
      agents={agents} companion={companion} />;
  }
  const openBuild = workspace.open_build;
  const targetProgress = openBuild?.target_progress;
  const target = targetProgress?.target;
  const readyAgreements = workspace.ready_agreements;
  const { start, addWaiting } = waitingBuildActions(workspace, missingAgreementTitle, onUpdateBuild);
  const latestRun = targetProgress?.verification?.latest_attempt;
  const assembledCommit = targetProgress?.assembled_commit;
  const agentsChannelOpen = agentsState.open && agentsState.tab === "channel";

  const agreementAvailability = missingAgreementTitle ? "unavailable" : buildAvailability;
  const selectRowSetAside = (selection: SetAsideSelection) => onSelectSetAside(selection, { kind: "request_row" });
  if (address.kind === "build-requests") {
    return <BuildRequestsView build={openBuild === undefined ? undefined : buildAddress}
      included={included} setAside={setAsideAgreements} availability={agreementAvailability}
      onNavigate={onNavigate} onSetAside={selectRowSetAside} />;
  }

  if (address.kind === "project") {
    const hasBuild = heading !== undefined || waitingAgreements.length > 0 || preparingAgreements.length > 0 || missingAgreementTitle;
    const build = !hasBuild && buildError === undefined ? null : (
      <>
        {buildError === undefined ? null : <p role="alert">{buildError.message}{buildError.externalBranchRecovery ? <>{" "}<ExternalBranchRecoveryLink /></> : null}</p>}
        {missingAgreementTitle ? (
          <Button variant="secondary" availability={buildAvailability} onClick={onRefresh}>Retry reading request titles</Button>
        ) : null}
        <ProjectBuildBand
          current={heading === undefined ? undefined : {
            address: buildAddress, verdict: buildVerdict, progress: heading, agreements: included,
            testerCheckWaiting: workspace.tester_check_recovery !== undefined,
          }}
          waiting={waitingAgreements}
          preparing={preparingAgreements}
          readyToAdd={addWaiting}
          onNavigate={onNavigate}
          availability={agreementAvailability}
          onStart={start}
          onSetAside={selectRowSetAside}
        />
      </>
    );
    const setAside = setAsideAgreements.length === 0 ? null : (
      <ProjectSetAside agreements={setAsideAgreements} onNavigate={onNavigate} availability={agreementAvailability} />
    );
    const mergeChecks = mergeCheckActions(workspace, agreementRow, buildAvailability, missingAgreementTitle, pendingBuild, onUpdateBuild);
    const discover = projectDiscoverEntry({
      scope: draftScope, projectName, workspace, activeRepair, controller: adoption, disabled, composer, hasUnsavedRequest, planningDraftReady,
      requestSend,
      discoverIntent: address.discover,
      onClearDiscoverIntent: address.discover === undefined ? undefined : () => onNavigate({ kind: "project" }),
      renderAdoptionPanel,
    });
    return (
      <ProjectHome
        mergeNotice={mergeNotice}
        workspace={workspace}
        adoptionFirst={discover.adoptionFirst}
        adoptionPanel={discover.adoptionPanel}
        composer={discover.entry}
        onNavigate={(next, review) => onNavigate(next, null, { arrival: proposalReviewArrival(review) })}
        build={<>
          <WorkspaceCopyUpdates updates={workspace.working_copy_updates}
            availability={actionAvailability} onOpenReview={openCopyReview} />
          {workspace.tester_check_recovery === undefined || heading !== undefined ? null :
            <WorkspaceTesterCheck check={workspace.tester_check_recovery} adoption={adoption} disabled={disabled} />}
          {build}
        </>}
        setAside={setAside}
        mergeChecks={mergeChecks}
        mergeCheckNotice={buildPress?.operation === "run_checks_again" ? pressNoticeText(buildPress, agreementRow) : undefined}
        onRetry={onRefresh}
      />
    );
  }

  if (showBuild) {
    return (
      <WorkspaceBuildStage
        workspace={workspace} draftScope={draftScope} projectName={projectName}
        buildFocus={address.kind === "build" ? address : undefined} addWaiting={addWaiting}
        proposalArrival={proposalArrival}
        heading={heading}
        buildAddress={buildAddress}
        buildVerdict={buildVerdict}
        missingAgreementTitle={missingAgreementTitle}
        agreementRow={agreementRow}
        included={included}
        waitingAgreements={buildWaitingAgreements}
        work={buildWork}
        buildDesign={buildDesign}
        testFindings={testFindings}
        testFindingsError={testFindingsError}
        buildError={buildError}
        buildPress={buildPress}
        pendingBuild={pendingBuild}
        subjectError={subjectError?.message ?? null}
        actionAvailability={actionAvailability}
        buildAvailability={buildAvailability}
        buildRunAction={buildRunAction}
        disconnected={disconnected}
        agents={agents}
        serviceTitles={serviceTitles}
        singleServiceKey={singleServiceKey}
        onPauseBuild={onPauseBuild}
        openCopyReview={openCopyReview}
        onNavigate={onNavigate}
        onRefresh={onRefresh}
        adoption={adoption} request={request}
        onUpdateBuild={onUpdateBuild}
        onSetAside={selectRowSetAside}
      />
    );
  }

  if (address.kind === "project-design") {
    const head = mergedDesign?.head_commit;
    const designNotice = activeRepair !== undefined && activeRepair.reason.type !== "failed_baseline" &&
        (head === activeRepair.base_commit || head === activeRepair.candidate?.commit)
      ? renderAdoptionPanel(undefined, false)
      : mergedDesign?.dependency_floor_block === undefined
      ? undefined
      : <DependencyUpdate block={mergedDesign.dependency_floor_block} disabled={disabled || mergedDesign.stale}
          starting={adoption.state.repair.pending === "start"} error={adoption.state.repair.error}
          onPrepare={head === undefined || activeRepair !== undefined
            ? undefined : () => void adoption.startTestRepair(head)} />;
    return mergedDesign !== null && subjectError === null ? (
      <InspectView
        request={request} onRefresh={onRefresh}
        snapshot={mergedDesign}
        position={address.design}
        subject={undefined}
        onNavigate={onNavigate}
        designNotices={designNotice}
        onResolveLanding={onReplaceNavigate}
        layout={disabled || mergedDesign.stale ? undefined : companion.diagramLayoutEditor}
      />
    ) : <CurrentDesignReadState error={subjectError} reload={designReload} disabled={disabled} onRefresh={onRefresh} />;
  }

  if (address.kind === "verdict") {
    const at = address;
    if (verdictError !== null || verdict === null) {
      return (
        <WorkspaceStage>
          {verdictError === null ? <p role="status">Opening verification…</p> : (
            <>
              <h1>The result could not be opened</h1>
              <p role="alert">{verdictError}</p>
              <Button variant="secondary" onClick={onRefresh}>Retry</Button>
            </>
          )}
        </WorkspaceStage>
      );
    }
    const { result: run, evidenceResult, history } = verdict;
    const branch = workspace.target_branch;
    const branchCommit = workspace.target_branch_commit;
    const notice = waiting.find(({ request }) => request.type === "verdict" && request.value.run_id === run.run_id)?.request;
    const earlier = history.mergeable_previous_target;
    const completed = run.state.type === "completed" ? run.state.value : undefined;
    const passed = verificationPassed(run);
    const markedMerged = history.merged_branch?.run_id === run.run_id ? history.merged_branch : undefined;
    const earlierRun = earlier === undefined ? undefined : history.runs.find(({ run_id }) => run_id === earlier.run_id);
    const recordedForCurrent = run.target_id === target?.id && (run.run_id === latestRun?.run_id || notice !== undefined);
    const canMerge = branch !== undefined && branchCommit !== undefined && markedMerged === undefined &&
      verificationCanMerge(run, recordedForCurrent, earlier?.run_id);
    const deferredProposals = new Set(workspace.designing.flatMap(({ change_id, request_revision, deferral }) =>
      deferral !== undefined && request_revision !== undefined ? [changeRevisionKey({ change_id, request_revision })] : []));
    const waitingProposal = workspace.ready_proposals.find((proposal) => !deferredProposals.has(changeRevisionKey(proposal)));
    const checkableTarget = targetProgress !== undefined && targetProgress.target.id === history.current_target_id &&
      assembledCommit !== undefined && !targetProgress.paused && targetProgress.setup.progress.state === "ready" &&
      latestRun?.state !== "running" && (latestRun === undefined || !attemptMissingTestsOnly(latestRun))
      ? targetProgress.target.id : undefined;
    const currentResult = target?.id !== undefined && target.id === history.current_target_id ? buildVerdict : undefined;
    // What happens next describes only the current target's latest attempt.
    const repairingCurrentTarget = !passed && markedMerged === undefined &&
      openBuild !== undefined && target?.id === run.target_id && latestRun?.run_id === run.run_id && building;
    const builderServices = team.roles.flatMap((item) =>
      item.role === "builder" && item.service_key !== undefined && item.service_key !== "" ? [item.service_key] : []);
    const trialMatchesRun = companionState.trialCommit === run.candidate_commit;
    const trialChecking = target?.id === run.target_id &&
      assembledCommit === run.candidate_commit &&
      latestRun?.state === "running";
    // A start names the open build's request and runs the commit it assembled
    // last, so an earlier result, or one of an ended build, has nothing to start.
    const startChange = run.candidate_commit === assembledCommit ? openBuild?.change_id : undefined;
    const trialQuestion = companionState.trialQuestion?.commit === run.candidate_commit ? companionState.trialQuestion : undefined;
    const liveTrial: VerdictLiveTrial | undefined = !completed?.report.passed || markedMerged !== undefined ? undefined : {
      live: trialMatchesRun ? companionState.trialLive : undefined,
      nextModel: trialMatchesRun ? companionState.trialModel : undefined,
      start: companionState.trialStart?.commit === run.candidate_commit ? companionState.trialStart : undefined,
      question: trialQuestion,
      wordingUnread: companionState.trialWordingUnread === run.candidate_commit,
      cannotStart: startChange !== undefined ? undefined
        : cannotStartResult(run.run_id, openBuild !== undefined && history.current_target_id !== undefined, currentResult),
      builderServices,
      checking: trialChecking,
      verified: passed,
      pending: companionState.trialPending !== undefined || disabled,
      operation: companionState.trialPending,
      error: trialMatchesRun ? (companionState.trialActionError ?? companionState.trialReadError) : undefined,
      notice: trialMatchesRun ? companionState.trialNotice : undefined,
      messageUnconfirmed: companionState.trialMessageUnconfirmed === run.candidate_commit,
      draft: companion.trialDraftFor(run.candidate_commit),
      onChangeDraft: (patch) => companion.setTrialDraft(run.candidate_commit, patch),
      onOpenChannel: () => agents.openChannel(),
      onRecoverMessage: agents.openChannelFrom,
      onAsk: (text, service) => {
        const message = trialRequest(run, builderServices, text, service);
        return message === undefined ? Promise.resolve(false)
          : companion.updateLiveTrial(run.candidate_commit, "send_team_message", message, "Request sent to the Builder.");
      },
      onStart: () => { if (startChange !== undefined) void companion.startLiveTrial(run.candidate_commit, startChange); },
      onCheckAgain: () => void companion.checkLiveTrial(),
      onStop: () => void companion.stopLiveTrial(run.candidate_commit),
      onAnswer: () => { if (trialQuestion !== undefined) void companion.answerTrialQuestion(trialQuestion); },
      onCloseQuestion: () => { if (trialQuestion !== undefined) companion.closeTrialQuestion(trialQuestion); },
      onConfigure: (model) => companion.updateLiveTrial(run.candidate_commit, "configure_model", model, "Model saved for the next start."),
    };
    return (
      <VerdictView
        address={at}
        request={request}
        result={run}
        evidenceResult={evidenceResult}
        history={history}
        currentResult={currentResult}
        currentNotice={notice?.type === "verdict" ? notice.value : undefined}
        deferredProposals={deferredProposals}
        branch={branch}
        branchCommit={branchCommit}
        merged={markedMerged}
        buildAddress={openBuild === undefined ? undefined : buildAddress}
        repairing={repairingCurrentTarget}
        nextProposal={markedMerged === undefined || waitingProposal === undefined ? undefined : {
          kind: "change", id: waitingProposal.change_id, proposal: { revision: waitingProposal.request_revision },
        }}
        liveTrial={liveTrial}
        replyDraftScope={draftScope}
        offline={disconnected}
        availability={buildAvailability}
        pending={verdictPending}
        error={verdictActionError ?? buildError?.message}
        replyRecovery={verdictReplyRecovery}
        onNavigate={onNavigate}
        onCheckAgain={checkableTarget === undefined ? undefined : () => onCheckTargetAgain(checkableTarget, at)}
        // The run's summary names that exact revision, so a title the workspace
        // couldn't read keeps this choice; the build still owns the selection.
        onSetAside={target?.id !== run.target_id || target.agreements.length < 2 ||
          run.state.type !== "completed" || run.state.value.report.passed ? undefined : (agreement) => {
          const selection = includedSetAside.find((item) => item.id === changeRevisionKey(agreement));
          if (selection !== undefined) onSelectSetAside({ ...selection, title: agreement.summary }, { kind: "verdict" });
        }}
        onMerge={!canMerge ? undefined : (review) => onMergeVerdict(
          run.review.approval.state === "recorded" ? "merge_change" : "approve_and_merge",
          { change_id: run.change_id, run_id: run.run_id, review_id: review.id },
          at,
        )}
        previous={passed || earlierRun === undefined || earlier === undefined || branch === undefined ||
          branchCommit === undefined ? undefined : {
          agreements: earlierRun.agreements,
          runID: earlier.run_id,
          merge: (review) => onMergeVerdict(
            "approve_and_merge",
            { change_id: earlierRun.change_id, run_id: earlier.run_id, review_id: review.id },
            at,
          ),
        }}
      />
    );
  }

  const card = selected?.card;
  const successor = card?.proposed_revision;
  const currentDesignAction = card === undefined || disabled ? undefined : {
    label: successor !== undefined || card.status === "needs_confirmation" ? "Open the proposal" : "Open the agreed design",
    open: () => onNavigate({
      kind: "change", id: card.change_id, proposal: { revision: (successor ?? card).request_revision },
    }),
  };
  const changeUpdates = card?.design_updates;
  const receipt = address.kind === "change" ? address.proposal?.receipt : undefined;
  const receiptUpdate = receipt?.kind !== "update" ? undefined :
    changeUpdates?.items.find((item) => item.update_id === receipt.updateID);
  const receiptDrafts: ReceiptDraftActions | undefined = card === undefined
    ? undefined : {
      availability: actionAvailability,
      readCurrent: () => request("get_studio_snapshot", {
        change_id: card.change_id, request_revision: (successor ?? card).request_revision,
      }),
      send: (revision, answer, storage) => onUpdateProposal("answer_decisions", {
        change_id: card.change_id, request_revision: revision, answers: [answer],
      }, { kind: "change", id: card.change_id, proposal: { revision } }, storage),
      checkSaved: (...args) => proposalReplies.checkAnswer(...args),
    };
  const newerProposal = selected?.newerProposal;
  const revisionNotice = newerProposal === undefined || address.kind !== "change" ? undefined :
    <ProposalVersionNotice onReview={() => onNavigate({
      kind: "change", id: address.id, proposal: { revision: newerProposal, receipt },
    })} />;

  if (revisionNotice === undefined && address.kind === "change" &&
    address.proposal !== undefined && selected?.earlierDesign !== undefined) {
    const position = address.proposal.design ?? { kind: "overview" };
    const earlierProposal = latestFromEarlierProposal(address, selected) !== undefined;
    const title = (earlierProposal ? changeTitle : undefined) ?? "Earlier design";
    const walk = address.proposal.walk;
    if (walk !== undefined) {
      const earlierDesign = selected.earlierDesign;
      const revision = address.proposal.revision;
      return <WalkView changeID={address.id} revision={revision} saved earlier={!earlierProposal}
        overviewAddress={{ kind: "change", id: address.id, proposal: earlierProposal ? { revision, saved: true } : undefined }}
        position={walk} flows={earlierProposal ? proposalWalkFlows(earlierDesign, walk) : earlierDesign.flows} snapshot={earlierDesign}
        disabled onNavigate={(next) => onNavigate(next, selected)}
        feedback={(row, position, branch) => renderProposalFeedback(address.id, revision, row, false, "unavailable", position, branch)} />;
    }
    const newerRevision = successor?.request_revision ?? card?.request_revision;
    if (earlierProposal && isProposalOverview(address.proposal)) {
      return (
        <SavedProposalOverview changeID={address.id} revision={address.proposal.revision} title={title}
          snapshot={selected.earlierDesign} historyAction={historyButton}
          onNavigate={(next) => onNavigate(next, selected)} />
      );
    }
    return (
      <InspectView
        request={request} onRefresh={onRefresh}
        snapshot={selected.earlierDesign}
        position={position}
        historical={!earlierProposal}
        subject={{ title, changeID: address.id, revision: address.proposal.revision, saved: true, latestRevision: newerRevision }}
        onNavigate={(next) => onNavigate(next, selected)}
        documentHistory={historyButton}
      />
    );
  }

  if (address.kind === "change" && !address.discover && selected?.design !== undefined) {
    const { brief, design } = selected;
    const savedCard = selected.card;
    const changeID = brief.change_id;
    const requestRevision = design.revision.request_revision;
    // Links from this proposal stay on the version it shows, so a saved view's links open the saved revision.
    const shownVersion = { revision: requestRevision, saved: address.proposal?.saved };
    const next: WorkspaceAddress = { kind: "change", id: changeID, proposal: shownVersion };
    const launchDraft = buildLaunchDraft?.revision === requestRevision
      ? buildLaunchDraft : { revision: requestRevision, choices: {} };
    const installedChoices = agentsState.installedChoices;
    const buildRoles = installedChoices?.build_roles ?? [];
    const availableAgents = installedChoices?.agents ?? [];
    const buildChoices: AgentModels = {};
    const buildOverrides: AgentModels = {};
    for (const role of buildRoles) {
      const saved = team.saved_choices[role];
      const installedSaved = installedClient(availableAgents, saved) === undefined ? undefined : saved;
      const override = launchDraft.choices[role];
      if (override !== undefined) buildOverrides[role] = override;
      buildChoices[role] = override ?? shownAgentModel(installedSaved, installedChoices?.suggested_choices[role]);
    }
    const launchUnavailable = installedChoices === null || buildRoles.some((role) =>
      installedClient(availableAgents, buildChoices[role]) === undefined);
    const boundary = design.snapshot.design_docs.markdown_files["docs/design/boundary/report.md"];
    const { questionsToAnswer } = design;
    const walk = address.proposal?.walk;
    const walkFlowKeys = new Set(design.snapshot.proposal_flow_keys);
    const walkFlows = design.snapshot.flows.filter((flow) => walkFlowKeys.has(flow.key));
    // Saved designs, superseded proposals and designs that failed to reload cannot be changed.
    const proposalAvailability = subjectError !== null || selected.newerProposal !== undefined ||
      address.proposal?.saved === true ? "unavailable" : buildAvailability;
    const proposalDisabled = proposalAvailability !== "available";
    const currentDesign = requestRevision === (savedCard?.proposed_revision?.request_revision ?? savedCard?.request_revision);
    const editableFeedback = currentDesign && !shownVersion.saved && design.snapshot.subject_kind === "proposal";
    const readyProposal = workspace.ready_proposals.some((proposal) =>
      proposal.change_id === changeID && proposal.request_revision === requestRevision);
    const replacingBuild = target?.agreements.some((member) => member.change_id === changeID) === true;
    const updateBlocker = design.snapshot.agreement?.blockers.find(({ kind }) => kind === "pending_design_updates");
    const blockingUpdate = changeUpdates?.items.find(({ update_id }) => update_id === updateBlocker?.target_key);
    const documentEditing: DocumentEditing | undefined = !currentDesign || address.proposal?.saved || changeUpdates === undefined ||
      workspace.merged.some((item) => item.change_id === changeID) ? undefined : proposalDocumentEditing({
      changeID, requestRevision, disabled: proposalDisabled, updates: changeUpdates.items,
      documentDrafts, companion, onNavigate: (nextAddress) => onNavigate(nextAddress, selected), onRender,
    });
    const launchChoices = availableAgents.length > 0 ? (
      <LaunchChoicesBox
        roles={buildRoles}
        choices={buildChoices}
        agents={agentsState.options?.agents ?? null}
        onChoice={(role, choice) => onChangeBuildLaunchChoice(launchDraft, role, choice)}
        onOpen={agents.loadPickerOptions}
        onRefresh={agents.refreshPickerOptions}
        onModels={agents.openModels}
        refreshing={agentsState.refreshingOptions}
        refreshError={agentsState.optionsError}
      />
    ) : (
      <AgentDiscoveryNotice
        checking={agentsState.waitingForInstalledChoices}
        error={agentsState.installedChoicesError}
        onRefresh={() => void agents.refreshInstalledChoices()}
      />
    );
    const confirmationSubject = { change_id: changeID, request_revision: design.revision.request_revision };
    const pendingPredecessors = design.snapshot.based_on.slice(design.snapshot.agreed_predecessors.length);
    const readyKeys = new Set(readyAgreements.map(changeRevisionKey));
    const readyPredecessors = design.snapshot.agreed_predecessors.filter((item) => readyKeys.has(changeRevisionKey(item)));
    const earlierStates = earlierRequestStates(pendingPredecessors, workspace);
    const { included, ...waiting } = earlierStates;
    const includes = [...readyPredecessors.map((agreement) => ({ ...agreementRow(agreement), changeID: agreement.change_id })), ...included];
    const buildAction = workspaceBuildAction(workspace);
    const canStartBuild = buildAction.kind === "start_new" && design.snapshot.proposal_recovery === undefined;
    const addTo: AddAgreements["base"] | undefined = canStartBuild
      ? { kind: "no_open_build", choices: buildOverrides }
      : buildAction.kind === "update_current" ? { kind: "current_target", target_id: buildAction.targetID } : undefined;
    const buildEffect = buildAction.kind === "update_current" ? "update_build"
      : canStartBuild ? "start_build" : "agree_only";
    const agreeWaitReassurance = buildAction.kind === "wait_for_first_use"
      ? `Saves your agreement. Starting a build waits until ${buildAction.reason}.`
      : undefined;
    const retry = buildRecovery?.retry;
    const readiness = design.snapshot.agreement;
    const workProposal = workspace.designing.find((row) => row.change_id === changeID && row.request_revision === requestRevision);
    const recovery = editableFeedback ? currentReviewRecovery(workProposal?.review_recovery, design.snapshot.review_recovery) : undefined;
    const reviewStatus = design.snapshot.review_recovery === undefined ? design.snapshot.skeptic_status : undefined;
    const reviewDelivery = workspace.team.roles.find((role) => role.role === "skeptic" && !(role.review_delivery === "joining" && roleNeedsUserInput(role, roleAttention)))?.review_delivery;
    const navigateWithinProposal = (destination: WorkspaceAddress) => onNavigate(destination, selected);
    const reviewRecovery = recovery === undefined
      ? editableFeedback ? pendingReviewText(reviewStatus, reviewDelivery) : undefined
      : <ProposalReviewRecoveryLink action={recovery} changeID={changeID} revision={requestRevision} onNavigate={navigateWithinProposal} />;
    const leavesNeedsYou = workspace.waiting.some(({ request }) => (request.type === "review_recovery" || request.type === "question" ||
      request.type === "proposal") && request.value.change_id === changeID && request.value.request_revision === requestRevision);
    const isConfirmed = design.snapshot.subject_kind === "confirmed";
    const proposalRecoveryAction = workspaceProposalRecovery(draftScope, changeID, requestRevision,
      currentDesign && selected.newerProposal === undefined && (isConfirmed || !shownVersion.saved) ? design.snapshot.proposal_recovery : undefined,
      subjectError !== null || selected.newerProposal !== undefined ? "unavailable" : buildAvailability,
      companion, design.snapshot.based_on, workspace, navigateWithinProposal);
    const agreement: ProposalAgreementProps = {
      reviewed: currentDesign && !shownVersion.saved
        ? reviewedProposals(design.snapshot, confirmationSubject, design.revision.summary) : undefined,
      agreementReview: currentDesign && !shownVersion.saved && agreementReview !== undefined &&
        changeRevisionKey(agreementReview.subject) === changeRevisionKey(confirmationSubject)
        ? { action: agreementReview, workspace } : undefined,
      newServiceCode: design.snapshot.new_service_code.map((placement) => ({
        ...placement,
        title: design.snapshot.service_contracts.find((service) => service.service_key === placement.service_key)?.title
          ?? placement.service_key,
      })),
      state: currentDesign ? readiness?.state : undefined,
      reviewID: currentDesign ? readiness?.review_id : undefined,
      reviewStatus: currentDesign ? reviewStatus : undefined,
      reviewDelivery,
      availability: Object.values(waiting).some((requests) => requests.length > 0) ? "unavailable" : proposalAvailability,
      pending: agreementPhase,
      admission: buildRecovery === undefined ? undefined : {
        ...buildRecovery,
        onRetry: retry === undefined ? undefined : () => onUpdateBuild({ operation: "add_to_build", payload: retry }),
        availability: buildAvailability,
        onAskArchitect: buildRecovery.message === undefined || proposalRecoveryAction !== undefined
          ? undefined : () => agents.askArchitect(),
      },
      blocker: currentDesign && updateBlocker !== undefined
        ? pendingDesignUpdateBlocker(blockingUpdate, (event) => companion.showDesignUpdates(changeID, updateBlocker.target_key, {
            opener: event.currentTarget,
            reviewConflict: designUpdateConflictAttention(blockingUpdate) !== undefined,
          }))
        : currentDesign && proposalRecoveryAction?.earlier === undefined
          ? existingProgramBlocker(design.snapshot, earlierStates, setAsideAgreements, agreementRow, agreementAvailability)
          : undefined,
      dependencyChanges: currentDesign ? design.snapshot.dependency_changes : undefined,
      proposalRecovery: proposalRecoveryAction,
      architecture: agreementArchitectureForProposal({
        currentDesign, saved: shownVersion.saved, snapshot: design.snapshot, visit,
        designAddress: (position) => ({ kind: "change", id: changeID, proposal: { ...shownVersion, design: position } }),
        onRequestDesignChange: !editableFeedback || subjectError !== null ? undefined : () => {
          const overviewDestination = address.proposal?.walk !== undefined || address.proposal?.design !== undefined
            ? { kind: "change" as const, id: changeID, proposal: { revision: requestRevision } } : undefined;
          companion.openDesignNote(changeID, design.revision.summary,
            { kind: "proposal_feedback", mode: "request", revision: requestRevision, target: ["scope"] }, "", overviewDestination);
        },
        architectAction: ((): ArchitectRefreshAction | undefined => {
          const recovery = architectRefreshRecovery(workspace.team.roles, workspace.activity);
          if (recovery === undefined) return undefined;
          return recovery.kind === "restart"
            ? { kind: "restart", restartLabel: recovery.label, onOpen: () => agents.focusActivityRole(recovery.handle) }
            : { kind: "start", onOpen: agents.openModels };
        })(),
        onRefresh,
      }),
      launchUnavailable: canStartBuild && launchUnavailable,
      launchChoices: canStartBuild ? launchChoices : undefined,
      buildEffect,
      reassurance: agreeWaitReassurance,
      includes,
      coverage: { flows: design.snapshot.flows, affectedFlowKeys: walkFlowKeys, changeID, ...shownVersion, walk },
      waiting,
      request, onNavigate, onRefreshProposal: () => void onRefresh(),
      holdFirst: targetProgress?.verification?.latest_attempt?.state === "running",
      onAgree: (waivedReviewID, keepArchitecture) => onAgreeProposal({
        ...(keepArchitecture ? { keep_architecture: {} } : {}),
        ...(waivedReviewID === undefined ? {} : { waive_skeptic: true, waive_review_id: waivedReviewID }),
      }, addTo, readyPredecessors, confirmationSubject),
      onHold: buildAction.kind === "update_current"
        ? (keepArchitecture) => onAgreeProposal(
          keepArchitecture ? { keep_architecture: {} } : {}, undefined, readyPredecessors, confirmationSubject,
        )
        : undefined,
    };
    const showsCommitStart = currentDesign && selected.newerProposal === undefined && workspaceAdoption !== undefined &&
      !workspace.merged.some((item) => item.change_id === changeID) &&
      (isConfirmed || (!shownVersion.saved && design.snapshot.subject_kind === "proposal"));
    const firstUseLeads = showsCommitStart && buildAction.kind === "wait_for_first_use" &&
      workspaceAdoption.repository.commit !== undefined;
    const hasProposalAction = showsCommitStart && (isConfirmed
      ? !firstUseLeads && readyKeys.has(changeRevisionKey({ change_id: changeID, request_revision: requestRevision })) && buildRecovery === undefined
      : recovery !== undefined || questionsToAnswer.size > 0 ||
        (!firstUseLeads && canOfferAgreementAction(readiness)));
    const prominentAgreement = !firstUseLeads;
    const commitStart = showsCommitStart
      ? <WorkspaceProposalCommitStart
          brief={brief} snapshot={design.snapshot} leadAction={!hasProposalAction} workspaceAdoption={workspaceAdoption}
          adoption={adoption} actionAvailability={actionAvailability} requestActions={requestActions}
          savedServiceChoices={savedServiceChoices} onChangeSavedService={onChangeSavedService}
          onStartSavedBrief={onStartSavedBrief} onNavigate={(destination) => onNavigate(destination, selected)}
        />
      : undefined;
    if (address.proposal?.design !== undefined) {
      return (
        <WorkspaceDesignTab
          draftScope={draftScope} request={request} onRefresh={onRefresh} snapshot={design.snapshot}
          position={address.proposal.design} openDecisionKeys={address.proposal.saved ? undefined : questionsToAnswer}
          onNavigate={navigateWithinProposal} reviewOpen={reviewOpen} onToggleReview={onToggleReview}
          documentEditing={documentEditing} documentHistory={historyButton}
          notice={revisionNotice} reviewRecovery={reviewRecovery} commitStart={commitStart}
          proposalUpdates={{
            items: changeUpdates?.items ?? [],
            open: (updateID, opener, reviewConflict) => companion.showDesignUpdates(changeID, updateID, { opener, reviewConflict }),
          }}
          proposalRecovery={proposalRecoveryAction && { ...proposalRecoveryAction, prominent: isConfirmed && !firstUseLeads }}
          historical={address.proposal.saved === true && !currentDesign}
          onQuestion={(position, subject) => companion.openDesignNote(changeID, subject, {
            kind: "inspection", revision: requestRevision, saved: address.proposal?.saved, position,
          })}
          subject={{
            title: design.revision.summary, changeID, revision: requestRevision, saved: address.proposal.saved,
            latestRevision: successor?.request_revision ?? card?.request_revision,
          }}
        />
      );
    }
    if (walk !== undefined) {
      const earlier = shownVersion.saved === true && !currentDesign;
      const overviewAddress: WorkspaceAddress = earlier ? { kind: "change", id: changeID }
        : shownVersion.saved ? { ...next, proposal: { ...shownVersion, design: { kind: "overview" } } } : next;
      return (
        <WalkView
          key={changeID}
          changeID={changeID}
          revision={requestRevision}
          saved={address.proposal?.saved}
          earlier={earlier}
          overviewAddress={overviewAddress}
          position={walk}
          flows={proposalWalkFlows(design.snapshot, walk)}
          snapshot={design.snapshot}
          agreement={!currentDesign || shownVersion.saved ? undefined :
            (closing) => <ProposalAgreement {...agreement} reviewed={closing ? agreement.reviewed : undefined} prominent={closing && prominentAgreement} />}
          agreementHasChoices={agreement.reviewed !== undefined && hasAgreementReviewValues(agreement.reviewed)}
          agreementReview={agreement.agreementReview === undefined ? undefined : <ProposalAgreement {...agreement} prominent={prominentAgreement} />}
          agreementDescribesFlow={walk.kind === "flow" && agreementUnfinishedFlows(agreement).some((flow) => flow.key === walk.flowKey)}
          reviewRecovery={reviewRecovery}
          disabled={proposalDisabled}
          note={revisionNotice}
          onNavigate={navigateWithinProposal}
          feedback={(row, position, branch) => renderProposalFeedback(changeID, requestRevision, row, editableFeedback, proposalAvailability, position, branch)}
        />
      );
    }
    return (
      <ProposalView
        draftScope={draftScope}
        showEarlierDrafts={currentDesign && !shownVersion.saved && selected.newerProposal === undefined}
        key={changeID}
        changeID={changeID}
        revision={design.revision}
        snapshot={design.snapshot}
        documentEdits={documentEditing}
        architectSummary={guideWork === undefined ? undefined : <ArchitectWorkSummary work={guideWork} />}
        architectWork={guideWork === undefined ? undefined : (
          <ArchitectWork work={guideWork} showChecklist
            onMessage={{ disabled: proposalDisabled, open: () => agents.openQuickMessage({ to: "guide" }) }}
            onTerminal={guideWork.role.has_terminal ? {
              open: agentsState.visibleTerminalHandle === guideWork.role.handle,
              disabled: proposalDisabled,
              toggle: (trigger) => agents.toggleTerminal(guideWork.role, trigger),
            } : undefined} />
        )}
        updateNotice={revisionNotice}
        commitStart={commitStart}
        receiptDrafts={receiptDrafts}
        designUpdatesAction={historyButton}
        decisionKey={address.proposal?.decision}
        receipt={receipt}
        receiptUpdate={receiptUpdate}
        designUpdates={changeUpdates?.items ?? []}
        questionsToAnswer={questionsToAnswer}
        deferred={design.deferred && selected.newerProposal === undefined}
        original={<OriginalBrief brief={brief} />}
        boundary={boundary === undefined ? undefined : (
          <DesignMarkdown
            markdown={boundary}
            file="docs/design/boundary/report.md"
            snapshot={design.snapshot}
            address={(designPos) => ({ kind: "change", id: changeID, proposal: { ...shownVersion, design: designPos } })}
            flowAddress={(walkPos) => ({ kind: "change", id: changeID, proposal: { ...shownVersion, walk: walkPos } })}
            onNavigate={navigateWithinProposal}
            baseHeadingLevel={3}
            surface="card"
          />
        )}
        privateSources={<BriefSources sources={brief.outcomes?.direction.source_reads} />}
        agreement={agreement}
        prominentAgreement={prominentAgreement}
        reviewRecovery={recovery === undefined ? undefined : {
          action: recovery, request, onRefresh, terminal: reviewRecoveryTerminal(workspace.team.roles, agents.openTerminal),
          availability: subjectError !== null || selected.newerProposal !== undefined ? "unavailable" : actionAvailability,
        }}
        walkFlows={walkFlows}
        walkAddress={(walkPos) => ({ kind: "change", id: changeID, proposal: { ...shownVersion, walk: walkPos } })}
        designAddress={(designPos) => ({ kind: "change", id: changeID, proposal: { ...shownVersion, design: designPos } })}
        overviewAddress={next}
        onNavigate={(nextAddress, comparisonRevision) => onNavigate(nextAddress, selected, { comparisonRevision })}
        onOpenChannel={askAboutPendingAnswer}
        availability={proposalAvailability}
        error={designReload?.message ?? subjectNotice?.message ?? (proposalError === null ? null : (
          <ProposalActionMessage notice={proposalError} onNavigate={onNavigate} />
        ))}
        errorDetails={designReload?.details ?? subjectNotice?.details}
        draft={questionDraft} observeInlineDrafts={observeInlineDrafts}
        activeNote={companionState.designNote}
        sendingNote={companionState.sendingDesignNote}
        onDraft={onDraftAnswer}
        onRecoverMessage={agents.openChannelFrom}
        onSendUnsentAnswer={(draft) => sendUnsentAnswer(request, agents, changeID, draft)}
        openCurrent={revisionNotice === undefined && (subjectError !== null || (successor !== undefined &&
          requestRevision !== successor.request_revision)) ? currentDesignAction : undefined}
        onOpenAgreed={savedCard?.status === "confirmed" && requestRevision !== savedCard.request_revision ? () => onNavigate({
          kind: "change", id: changeID, proposal: { revision: savedCard.request_revision, saved: true },
        }) : undefined}
        onDecision={(decision) => onNavigate({ kind: "change", id: changeID, proposal: { ...shownVersion, decision } }, selected)}
        reviewOpen={reviewOpen} onToggleReview={onToggleReview} onCloseReview={onCloseReview}
        onAnswer={async (question, answer, nextDecision, submittedDraft) => {
          const afterAnswer: WorkspaceAddress = nextDecision === undefined
            ? next : { kind: "change", id: changeID, proposal: { revision: requestRevision, decision: nextDecision } };
          if (answerPostsToChannel(question) && (answer.type === "selected_option" || answer.type === "custom_answer")) {
            return onUpdateProposal("send_team_message",
              reviseAnswersMessage(changeID, requestRevision, question.key, answer), afterAnswer, submittedDraft);
          }
          return onUpdateProposal("answer_decisions", {
            change_id: changeID, request_revision: requestRevision, answers: [{ decision_key: question.key, answer }],
          }, afterAnswer, submittedDraft);
        }}
        onCheckSavedAnswer={(...args) => proposalReplies.checkAnswer(requestRevision, ...args)}
        onChangeAnswer={(updateID, previous, answer, submittedDraft) => onUpdateProposal("change_design_answer", {
          change_id: changeID, update_id: updateID, request_revision: requestRevision, previous_answer: previous, answer,
        }, address, submittedDraft)}
        replacingBuild={replacingBuild}
        onDefer={!currentDesign || design.deferred || (!readyProposal && !leavesNeedsYou) ? undefined : {
          leavesNeedsYou, run: () => onDeferProposal({ change_id: changeID, request_revision: requestRevision },
            replacingBuild ? buildAddress : { kind: "project" }),
        }}
        decline={savedCard?.proposed_revision?.request_revision !== requestRevision ? undefined : {
          run: (next) => onUpdateProposal("decline_revision", { change_id: changeID, request_revision: requestRevision }, next),
          check: (next) => proposalReplies.checkDecline(changeID, requestRevision, savedCard.request_revision, next),
          next: replacingBuild ? buildAddress : { kind: "change", id: changeID, proposal: { revision: savedCard.request_revision } },
        }}
        feedback={renderProposalFeedback(changeID, requestRevision, { subject: design.revision.summary, target: ["scope"] },
          editableFeedback, proposalAvailability)}
        editableFeedback={editableFeedback && selected.newerProposal === undefined}
        onCorrect={({ subject, target }) => companion.openDesignNote(changeID, subject, {
          kind: "proposal_feedback", mode: "request", revision: requestRevision, target,
        })}
        onDraftNote={companion.draftDesignNote}
        onCancelNote={companion.closeDesignNote}
        onSendNote={(options) => void companion.sendDesignNote(options)}
        onDismissNoteAttempt={companion.dismissPendingDesignNoteAttempt}
        onCancelUnbackedNote={companion.cancelUnbackedSend}
        onOpenHistory={(returnTo, opener) => companion.showDesignUpdates(changeID, undefined, { returnTo, opener })}
      />
    );
  }

  if (selected?.brief && revisionNotice === undefined && (subjectError === null || disconnected)) {
    const changeID = selected.brief.change_id;
    const designRevision = selectedDesignRevisionFor(selected, workspace.ready_proposals, changeID);
    return (
      <WorkspaceBriefStage
        brief={selected.brief}
        draftScope={draftScope}
        request={request}
        guideWork={guideWork}
        designAddress={designRevision === undefined ? undefined : { kind: "change", id: changeID, proposal: { revision: designRevision } }}
        workspaceAdoption={workspaceAdoption}
        activity={workspace.activity}
        testRepair={workspace.test_repair}
        migration={workspaceMigration}
        team={team}
        roleAttention={roleAttention}
        adoption={adoption}
        actionAvailability={subjectError === null ? actionAvailability : "unavailable"}
        requestActions={requestActions}
        savedServiceChoices={savedServiceChoices}
        savedStrategyChoices={savedStrategyChoices}
        activeNote={companionState.designNote}
        sendingNote={companionState.sendingDesignNote}
        onChangeSavedService={onChangeSavedService}
        onChangeSavedStrategy={onChangeSavedStrategy}
        onStartSavedBrief={onStartSavedBrief}
        onSendBrief={onSendBrief}
        onContinueDesign={onContinueDesign}
        onCorrect={({ subject, target }, revision, replaces) => companion.openDesignNote(changeID, subject, {
          kind: "correction", version: { kind: "discover", revision }, target, replaces: replaces?.correction_id,
        }, replaces?.text)}
        onDraftNote={companion.draftDesignNote}
        onCancelNote={companion.closeDesignNote}
        onSendNote={companion.sendDesignNote}
        onDismissNoteAttempt={companion.dismissPendingDesignNoteAttempt}
        onCancelUnbackedNote={companion.cancelUnbackedSend}
        onOpenModels={agents.openModels}
        onOpenTerminal={agents.openTerminal}
        onNavigate={onNavigate}
        onRefresh={onRefresh}
      />
    );
  }

  return (
    <ProposalReadFallback error={subjectError} designReload={designReload}
      answers={receiptUpdate === undefined ? unsentAnswers : []} notice={revisionNotice}
      receipt={address.kind !== "change" || receiptUpdate === undefined ? undefined : (
        <AnswerReceipt changeID={address.id} update={receiptUpdate} key={receiptUpdate.update_id} draftScope={draftScope}
          choices={[...savedReceiptChoices(receipt, receiptUpdate, selected?.earlierDesign).values()]}
          compact={false} disabled onChange={() => {}} onOpenChannel={askAboutPendingAnswer} draftActions={receiptDrafts}
          onNavigate={onNavigate} />
      )}
      earlierDesign={selected?.earlierDesign} decisionKey={address.kind === "change" ? address.proposal?.decision : undefined}
      earlierRequests={subjectError?.failure?.kind === "fault" && subjectError.failure.basedOn
        ? unavailableEarlierRequests(subjectError.failure.basedOn, workspace) : undefined}
      onNavigate={onNavigate} onRetry={subjectError === null || disabled ? undefined : onRefresh}
      openCurrent={address.kind === "change" && address.proposal !== undefined ? currentDesignAction : undefined}
      onAsk={subjectNotice === null ? undefined : () => agents.askArchitect(subjectNotice.architectRequest)} />
  );
}
