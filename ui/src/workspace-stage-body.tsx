// WorkspaceStageBody selects and renders the primary stage view for the current WorkspaceAddress.
import React from "react";
import { saveStoredValue, storedValue } from "./browser-storage";
import { BriefSources, OriginalBrief } from "./features/brief/brief-view";
import { ArchitectWork, ArchitectWorkSummary } from "./features/brief/architect-work";
import {
  BuildRequestsView,
  ProjectBuildBand, ProjectSetAside, type BuildAgreementRow, type SetAsideSelection,
} from "./features/build/build-view";
import { WorkspaceBuildStage } from "./workspace-build-stage";
import { WorkspaceCopyUpdates } from "./workspace-copy-updates";
import { WorkspaceTesterCheck } from "./workspace-tester-check";
import { waitingBuildActions } from "./workspace-build-agreements";
import { WorkspaceDesignTab } from "./workspace-design-tab";
import type { buildStageWork } from "./features/build/build-model";
import type { GuideStageWork } from "./workspace-stage-activity";
import { projectDiscoverEntry, WorkspaceAdoptionCards, WorkspaceBriefStage, WorkspaceProposalCommitStart, type AdoptionCardsOptions, type WorkspaceBriefStageProps } from "./workspace-adoption-cards";
import { ProjectHome, type ProjectMergeNotice } from "./features/project/project-view";
import { DependencyUpdate } from "./features/project/adoption-panel";
import { VerdictView, type VerdictLiveTrial } from "./features/verdict/verdict-view";
import { unsentAnswerMessage, type UnsentProposalAnswer } from "./features/proposal/proposal-answer-drafts";
import { answerPostsToChannel } from "./features/proposal/decision-stepper";
import { ProposalReadFallback, ProposalVersionNotice } from "./features/proposal/proposal-read-fallback";
import { ProposalView } from "./features/proposal/proposal-view";
import { ProposalReviewRecoveryLink, currentReviewRecovery, reviewRecoveryTerminal } from "./features/proposal/proposal-review-recovery";
import { SavedProposalOverview } from "./features/proposal/proposal-preview";
import { agreementUnfinishedFlows, pendingReviewText, ProposalAgreement, type ProposalAgreementProps } from "./features/proposal/proposal-agreement";
import { AnswerReceipt, savedReceiptChoices, type ReceiptDraftActions } from "./features/proposal/answer-receipt";
import { WalkView } from "./features/walk/walk-view";
import type { CorrectionRow } from "./domain/corrections";
import { WorkspaceProposalFeedback } from "./workspace-proposal-feedback";
import { InspectView } from "./features/inspect/inspect-view";
import type { keepDocumentDrafts } from "./features/inspect/document-drafts";
import type { DocumentEditing } from "./features/inspect/design-document";
import {
  AgentDiscoveryNotice, Button, DesignMarkdown, ExternalBranchRecoveryLink, LaunchChoicesBox, WorkspaceLink, WorkspaceStage,
  type AgreedDiagramExport, type QuestionDraft,
} from "./ui";
import type { AdoptionService, AdoptionStrategy } from "./domain/adoption";
import { isActiveTestRepair } from "./domain/test-repair";
import { roleNeedsUserInput, serverRoleAttentionByHandle, type ConfigurableAgentRole } from "./domain/roles";
import { installedClient, shownAgentModel, type AgentModels } from "./domain/launch-choices";
import { changeRevisionKey, isProposalOverview, type DesignPosition, type VerdictAddress, type WalkPosition, type WorkspaceAddress, workspaceURL } from "./domain/journey";
import { matchingGeneratedMarkers } from "./domain/document-text";
import { designChangePosition, proposalWalkFlows } from "./domain/design-path";
import { earlierRequestStates, earlierRequestUpdateWords, unavailableEarlierRequests } from "./domain/earlier-requests";
import type { StoredProposalAnswer, SubmittedAnswerDraft } from "./domain/proposal-answer-storage";
import { subjectReadNotice, type SubjectReadError } from "./domain/subject-read";
import type { BuildAgreement, ChangeRevision, Operations, RoleAgentModel, StudioSnapshot, TestFindings, WorkspaceOverview } from "./types";
import type { Outcome, Transport } from "./transport";
import type { AdoptionController } from "./workspace-adoption-controller";
import type { AgentsController } from "./workspace-agents-controller";
import type { BuildErrorNotice, designBuildRecovery } from "./workspace-build-admission";
import type { CompanionController } from "./workspace-companion-controller";
import { latestFromEarlierProposal, type WorkspaceNavigationOptions } from "./workspace-navigation";
import {
  confirmationFor, lastDocumentEdit, pendingDocumentEdit, proposalReviewArrival, reviseAnswersMessage, selectedDesignRevisionFor,
  type AddAgreements, type BuildOperation, type BuildRunActionState,
  type ProposalArrival, type SelectedChangeContent, type VerdictRead, type WorkspaceActionAvailability,
} from "./workspace-route";

export interface WorkspaceStageBodyProps {
  draftScope: string;
  projectName: string;
  reviewOpen: boolean;
  onToggleReview: () => void;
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
  buildOutcome: string | undefined;
  buildRecovery: ReturnType<typeof designBuildRecovery>;
  agreementPhase: "saving" | "adding" | undefined;
  mergedDesign: StudioSnapshot | null;
  verdict: VerdictRead | null;
  verdictError: string | null;
  verdictActionError: string | undefined;
  verdictPending: boolean;
  onSelectSetAside: (selection: SetAsideSelection) => void;
  onMergeVerdict: (
    operation: "approve_and_merge" | "merge_change",
    payload: Operations["merge_change"]["request"],
    before: VerdictAddress,
  ) => Promise<"stale" | "settled">;
  onCheckTargetAgain: (targetID: string, before: VerdictAddress) => void;
  selected: SelectedChangeContent | null;
  changeTitle?: string;
  subjectError: SubjectReadError | null;
  proposalError: string | null;
  proposalPending: boolean;
  questionDraft: StoredProposalAnswer;
  unsentAnswers: readonly UnsentProposalAnswer[];
  onDraftAnswer: (draft: QuestionDraft, question: string, source?: SubmittedAnswerDraft) => StoredProposalAnswer | undefined;
  historyButton: React.ReactNode;
  exportAgreed: AgreedDiagramExport;
  request: Transport;
  documentDrafts: ReturnType<typeof keepDocumentDrafts>;
  buildLaunchDraft: { revision: string; choices: AgentModels } | null;
  onChangeBuildLaunchChoice: (
    draft: { revision: string; choices: AgentModels },
    role: ConfigurableAgentRole,
    choice: RoleAgentModel,
  ) => void;
  onAgreeProposal: (
    payload: Operations["confirm_intent"]["request"],
    addTo: AddAgreements["base"] | undefined,
    approved: readonly BuildAgreement[],
    pending: readonly ChangeRevision[],
  ) => void;
  onUpdateProposal: <K extends "answer_decisions" | "change_design_answer" | "decline_revision" | "defer_proposal" | "send_team_message">(
    operation: K,
    payload: Operations[K]["request"],
    next: WorkspaceAddress, submittedDraft?: SubmittedAnswerDraft,
  ) => Promise<Outcome<Operations[K]["result"]> | undefined>;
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
}

export function WorkspaceStageBody(props: WorkspaceStageBodyProps): React.ReactElement {
  const {
    mergeNotice, proposalArrival, address, workspace, disconnected, actionAvailability, buildAvailability, buildRunAction, showBuild, onPauseBuild,
    heading, buildAddress, buildVerdict, building, missingAgreementTitle, agreementRow, includedSetAside,
    included, waitingAgreements, preparingAgreements, buildWaitingAgreements, setAsideAgreements, buildWork, guideWork, buildDesign,
    testFindings, testFindingsError, buildError, buildOutcome, buildRecovery, agreementPhase,
    mergedDesign, verdict, verdictError, verdictActionError, verdictPending, onSelectSetAside,
    onMergeVerdict, onCheckTargetAgain, selected, changeTitle, subjectError, proposalError, proposalPending,
    questionDraft, unsentAnswers, onDraftAnswer, historyButton, exportAgreed, request,
    draftScope, projectName, documentDrafts, buildLaunchDraft, onChangeBuildLaunchChoice,
    onAgreeProposal, onUpdateProposal, requestActions, savedServiceChoices, savedStrategyChoices,
    onChangeSavedService, onChangeSavedStrategy, onStartSavedBrief,
    onSendBrief, onContinueDesign, composer, hasUnsavedRequest, planningDraftReady, adoption,
    reviewOpen, onToggleReview,
    serviceTitles, singleServiceKey, agents, companion, onNavigate, onReplaceNavigate, onRefresh, onRender, onUpdateBuild,
  } = props;
  const disabled = actionAvailability !== "available";
  const buildBusy = buildAvailability !== "available";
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
      testRepair={activeRepair}
      migration={showMigration ? workspaceMigration : undefined}
      designing={workspace.designing}
      roles={team.roles}
      roleAttention={roleAttention}
      adoption={adoption} request={request}
      disabled={disabled}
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
  const agreementNames = new Intl.ListFormat("en");
  const agentsChannelOpen = agentsState.open && agentsState.tab === "channel";

  const agreementAvailability = missingAgreementTitle ? "unavailable" : buildAvailability;
  if (address.kind === "build-requests") {
    return <BuildRequestsView build={openBuild === undefined ? undefined : buildAddress}
      included={included} setAside={setAsideAgreements} availability={agreementAvailability}
      onNavigate={onNavigate} />;
  }

  const firstSetAside = included[0]?.setAside;
  const endOpenBuild = targetProgress?.phase === "verification_unreadable" || firstSetAside?.kind !== "included"
    ? undefined : {
    title: firstSetAside.title,
    hasDependentChanges: firstSetAside.hasDependentChanges,
    availability: agreementAvailability,
    open: () => onSelectSetAside(firstSetAside),
  };

  if (address.kind === "project") {
    const hasBuild = heading !== undefined || waitingAgreements.length > 0 || preparingAgreements.length > 0 || missingAgreementTitle;
    const build = !hasBuild && buildError === undefined && buildOutcome === undefined ? null : (
      <>
        {buildError === undefined ? null : <p role="alert">{buildError.message}{buildError.externalBranchRecovery ? <>{" "}<ExternalBranchRecoveryLink /></> : null}</p>}
        {buildOutcome === undefined ? null : <p role="status">{buildOutcome}</p>}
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
        />
      </>
    );
    const setAside = setAsideAgreements.length === 0 ? null : (
      <ProjectSetAside agreements={setAsideAgreements} onNavigate={onNavigate} availability={agreementAvailability} />
    );
    const mergeChecks = workspace.checkable_merges.map((merge) => ({
      id: merge.id,
      title: agreementNames.format(merge.agreements.map((agreement) => agreementRow(agreement).title)),
      run: () => onUpdateBuild({ operation: "run_checks_again", payload: { target_id: merge.id } }),
      disabled: buildBusy || missingAgreementTitle,
    }));
    const discover = projectDiscoverEntry({
      scope: draftScope, projectName, workspace, activeRepair, controller: adoption, disabled, composer, hasUnsavedRequest, planningDraftReady,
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
          <WorkspaceCopyUpdates workspace={workspace} availability={actionAvailability}
            endOpenBuild={endOpenBuild} request={request} onRefresh={onRefresh} />
          {workspace.tester_check_recovery === undefined || heading !== undefined ? null :
            <WorkspaceTesterCheck check={workspace.tester_check_recovery} adoption={adoption} disabled={disabled} />}
          {build}
        </>}
        setAside={setAside}
        mergeChecks={mergeChecks}
        onRetry={onRefresh}
      />
    );
  }

  if (showBuild) {
    return (
      <WorkspaceBuildStage
        workspace={workspace} draftScope={draftScope}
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
        subjectError={subjectError?.message ?? null}
        actionAvailability={actionAvailability}
        buildAvailability={buildAvailability}
        buildRunAction={buildRunAction}
        disconnected={disconnected}
        agents={agents}
        serviceTitles={serviceTitles}
        singleServiceKey={singleServiceKey}
        onPauseBuild={onPauseBuild}
        endOpenBuild={endOpenBuild}
        onNavigate={onNavigate}
        onRefresh={onRefresh}
        adoption={adoption} request={request}
        onUpdateBuild={onUpdateBuild}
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
        layout={disabled || mergedDesign.stale ? undefined : {
          draft: companion.diagramLayoutDraft,
          onChange: companion.changeDiagramLayout,
          onSave: (viewKey) => void companion.saveDiagramLayout(viewKey),
          saving: companionState.savingLayout,
          error: companionState.layoutError,
        }}
      />
    ) : (
      <WorkspaceStage>
        {subjectError === null ? <p role="status">Opening Current design…</p> : (
          <>
            <h1>Current design could not be opened</h1>
            <p role="alert">{subjectError.message}</p>
            <Button variant="primary" onClick={onRefresh} disabled={disabled}>Retry</Button>
          </>
        )}
      </WorkspaceStage>
    );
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
    const completed = run.state.type === "completed" && run.state.value.report.passed ? run.state.value : undefined;
    const markedMerged = history.merged_branch?.run_id === run.run_id ? history.merged_branch : undefined;
    const earlierRun = earlier === undefined ? undefined : history.runs.find(({ run_id }) => run_id === earlier.run_id);
    const approval = run.review.approval.state;
    const canRetry = approval === "recorded" && (
      ((run.run_id === latestRun?.run_id || notice !== undefined) && run.target_id === target?.id) || run.run_id === earlier?.run_id
    );
    const canMerge = branch !== undefined && branchCommit !== undefined && completed !== undefined &&
      markedMerged === undefined && (canRetry || approval === "available");
    const deferredProposals = new Set(workspace.designing.flatMap(({ change_id, request_revision, deferral }) =>
      deferral !== undefined && request_revision !== undefined ? [changeRevisionKey({ change_id, request_revision })] : []));
    const waitingProposal = workspace.ready_proposals.find((proposal) => !deferredProposals.has(changeRevisionKey(proposal)));
    const checkableTarget = targetProgress !== undefined && targetProgress.target.id === history.current_target_id &&
      assembledCommit !== undefined && !targetProgress.paused && targetProgress.setup.progress.state === "ready" &&
      latestRun?.state !== "running" ? targetProgress.target.id : undefined;
    const currentResult = target?.id !== undefined && target.id === history.current_target_id ? buildVerdict : undefined;
    const repairingCurrentTarget = completed === undefined && markedMerged === undefined &&
      openBuild !== undefined && target?.id === run.target_id && building;
    const builderServices = team.roles.flatMap((item) =>
      item.role === "builder" && item.service_key !== undefined && item.service_key !== "" ? [item.service_key] : []);
    const trialMatchesRun = companionState.trialCommit === run.candidate_commit;
    const trialChecking = target?.id === run.target_id &&
      assembledCommit === run.candidate_commit &&
      latestRun?.state === "running";
    const liveTrial: VerdictLiveTrial | undefined = completed === undefined || markedMerged !== undefined ? undefined : {
      live: trialMatchesRun ? companionState.trialLive : undefined,
      nextModel: trialMatchesRun ? companionState.trialModel : undefined,
      builderServices,
      checking: trialChecking,
      verified: true,
      pending: companionState.trialPending || disabled,
      error: trialMatchesRun ? (companionState.trialActionError ?? companionState.trialReadError) : undefined,
      notice: trialMatchesRun ? companionState.trialNotice : undefined,
      draft: companion.trialDraftFor(run.candidate_commit),
      onChangeDraft: (patch) => companion.setTrialDraft(run.candidate_commit, patch),
      onOpenChannel: () => agents.openChannel(),
      onAsk: (text, service) => {
        if (builderServices.length > 1 && (service === undefined || !builderServices.includes(service))) {
          return Promise.resolve(false);
        }
        return companion.updateLiveTrial(
          run.candidate_commit,
          "send_team_message",
          {
            to: "builder",
            text,
            context: {
              type: "live_target",
              value: { candidate_commit: run.candidate_commit, target_id: run.target_id, service_key: service },
            },
          },
          "Request sent to the Builder.",
        );
      },
      onStop: (candidate_commit) => void companion.updateLiveTrial(run.candidate_commit, "stop_live_target", { candidate_commit }),
      onConfigure: (model) => void companion.updateLiveTrial(run.candidate_commit, "configure_model", model, "Model saved for the next start."),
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
        onNavigate={onNavigate}
        onCheckAgain={checkableTarget === undefined ? undefined : () => onCheckTargetAgain(checkableTarget, at)}
        // The run's summary names that exact revision, so a title the workspace
        // couldn't read keeps this choice; the build still owns the selection.
        onSetAside={target?.id !== run.target_id || target.agreements.length < 2 ||
          run.state.type !== "completed" || run.state.value.report.passed ? undefined : (agreement) => {
          const selection = includedSetAside.find((item) => item.id === changeRevisionKey(agreement));
          if (selection !== undefined) onSelectSetAside({ ...selection, title: agreement.summary });
        }}
        onMerge={!canMerge ? undefined : (review) => onMergeVerdict(
          approval === "recorded" ? "merge_change" : "approve_and_merge",
          { change_id: run.change_id, run_id: run.run_id, review_id: review.id },
          at,
        )}
        previous={completed !== undefined || earlierRun === undefined || earlier === undefined || branch === undefined ||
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
  const receiptUpdate = receipt?.kind === "update"
    ? changeUpdates?.items.find((item) => item.update_id === receipt.updateID)
    : undefined;
  const receiptDrafts: ReceiptDraftActions | undefined = card === undefined || disabled
    ? undefined : {
      readCurrent: () => request("get_studio_snapshot", {
        change_id: card.change_id, request_revision: (successor ?? card).request_revision,
      }),
      send: (revision, answer, storage) => onUpdateProposal("answer_decisions", {
        change_id: card.change_id, request_revision: revision, answers: [answer],
      }, { kind: "change", id: card.change_id, proposal: { revision } }, storage),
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
        disabled exportAgreed={exportAgreed} onNavigate={(next) => onNavigate(next, selected)}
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
        exportAgreed={exportAgreed}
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
    const blockingRequest = blockingUpdate?.input.kind === "change_request" ? blockingUpdate : undefined;
    const documentEditing: DocumentEditing | undefined = !currentDesign || address.proposal?.saved || changeUpdates === undefined ||
      workspace.merged.some((item) => item.change_id === changeID) ? undefined : {
      disabled: proposalDisabled,
      read: (file, evaluated) => {
        const update = pendingDocumentEdit(changeUpdates.items, file);
        if (update?.source === "outside_file" && !matchingGeneratedMarkers(evaluated, update.input.markdown)) return undefined;
        return update === undefined
          ? documentDrafts.read(changeID, file, { from: { kind: "revision", request_revision: requestRevision } }, evaluated)
          : documentDrafts.read(changeID, file, { from: { kind: "update", update_id: update.update_id } }, update.input.markdown);
      },
      actions: (file) => {
        const path = companionState.editablePath?.changeID === changeID && companionState.editablePath.file === file
          ? companionState.editablePath : undefined;
        const opening = path !== undefined && path.path === undefined && path.error === undefined;
        return <Button variant="ghost" disabled={proposalDisabled || opening}
          onClick={(event) => void companion.copyEditablePath(changeID, requestRevision, file, event.currentTarget)}>
          {opening ? "Opening…" : "Copy path"}
        </Button>;
      },
      pending: (file) => documentDrafts.status(changeID, file).accepted || pendingDocumentEdit(changeUpdates.items, file) !== undefined,
      feedback: (file, jump) => {
        const path = companionState.editablePath?.changeID === changeID && companionState.editablePath.file === file
          ? companionState.editablePath : undefined;
        const draft = documentDrafts.status(changeID, file);
        const pending = pendingDocumentEdit(changeUpdates.items, file);
        const applied = lastDocumentEdit(changeUpdates.items, file, (status) =>
          status.state === "applied" && status.request_revision === requestRevision);
        const dismissKey = applied === undefined ? undefined : "highbay.design-result:" + JSON.stringify([changeID, applied.update_id]);
        return (
          <div className="document-update-feedback">
            {path?.error === undefined ? null : <p role="alert">{path.error}</p>}
            {draft.paused && draft.error === null ? (
              <div className="workspace-actions document-save-prompt">
                <p role="status">Autosave paused. Keep editing to resume it.</p>
                <Button variant="secondary" disabled={proposalDisabled} onClick={draft.retry}>Save edits</Button>
              </div>
            ) : null}
            {draft.error === null ? null : (
              <div role="alert">
                <p>{draft.error}</p>
                <Button variant="ghost" disabled={proposalDisabled} onClick={draft.retry}>Retry save</Button>
              </div>
            )}
            {pending?.source === "outside_file" ? (
              <div className="workspace-actions">
                <p role="status">{file.slice(file.lastIndexOf("/") + 1)} changed on disk.</p>
                {jump === undefined ? null : <Button variant="ghost" onClick={jump}>Jump to change</Button>}
              </div>
            ) : draft.sending ? <p role="status">Saving…</p> : null}
            {applied?.status.state !== "applied" || (applied.status.changes.length === 0 && !applied.status.reworded) ||
              (dismissKey !== undefined && storedValue(dismissKey) !== null) ? null : (
              <div className="workspace-actions">
                <strong>{applied.status.changes.length === 0 ? "Reworded by Architect" : "Updated design"}</strong>
                {applied.status.changes.map((change) => (
                  <WorkspaceLink
                    key={JSON.stringify([change.kind, change.parent_key, change.key])}
                    address={{ kind: "change", id: changeID, proposal: { revision: requestRevision, design: designChangePosition(change) } }}
                    onNavigate={(nextAddress) => onNavigate(nextAddress, selected)}
                  >
                    {change.title}
                  </WorkspaceLink>
                ))}
                <Button
                  variant="ghost"
                  disabled={proposalDisabled || companionState.designUpdatePending}
                  onClick={() => companion.requestDesignAction(changeID, requestRevision, "undo", applied.update_id)}
                >
                  Undo
                </Button>
                {dismissKey === undefined ? null : (
                  <Button variant="ghost" onClick={() => { saveStoredValue(dismissKey, "true"); onRender(); }}>
                    Dismiss
                  </Button>
                )}
              </div>
            )}
          </div>
        );
      },
    };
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
    const confirmation = confirmationFor(changeID, design.revision);
    const pendingPredecessors = design.snapshot.based_on.slice(design.snapshot.agreed_predecessors.length);
    const readyKeys = new Set(readyAgreements.map(changeRevisionKey));
    const readyPredecessors = design.snapshot.agreed_predecessors.filter((item) => readyKeys.has(changeRevisionKey(item)));
    const { included, ...waiting } = earlierRequestStates(pendingPredecessors, workspace);
    const includes = [...readyPredecessors.map((agreement) => ({ ...agreementRow(agreement), changeID: agreement.change_id })), ...included];
    const addTo: AddAgreements["base"] = target === undefined
      ? { kind: "no_open_build", choices: buildOverrides }
      : { kind: "current_target", target_id: target.id };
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
    const agreement: ProposalAgreementProps = {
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
        onAskArchitect: buildRecovery.message === undefined ? undefined : () => agents.askArchitect(),
      },
      blocker: currentDesign && updateBlocker !== undefined
        ? { message: blockingRequest !== undefined
          ? "The Architect needs to update the design before you can agree. You can also withdraw this request in History."
          : "Available when the Architect finishes your design update." } : undefined,
      launchUnavailable: target === undefined && launchUnavailable,
      launchChoices: target === undefined ? launchChoices : undefined,
      updating: target !== undefined,
      includes,
      coverage: { flows: design.snapshot.flows, affectedFlowKeys: walkFlowKeys, changeID, ...shownVersion, walk },
      waiting,
      // Never from a design a failed reread left on screen. The change request lives on the proposal overview, so a walk or design tab moves there.
      onRequestUpdate: !editableFeedback || subjectError !== null ? undefined : () => {
        companion.openDesignNote(changeID, design.revision.summary,
          { kind: "proposal_feedback", mode: "request", revision: requestRevision, target: ["scope"] }, earlierRequestUpdateWords(waiting.changed));
        if (address.proposal?.walk !== undefined || address.proposal?.design !== undefined) onNavigate({ kind: "change", id: changeID, proposal: { revision: requestRevision } });
      },
      request, onNavigate,
      holdFirst: targetProgress?.verification?.latest_attempt?.state === "running",
      onAgree: (waivedReviewID) => onAgreeProposal(waivedReviewID === undefined ? confirmation
        : { ...confirmation, waive_skeptic: true, waive_review_id: waivedReviewID }, addTo, readyPredecessors, pendingPredecessors),
      onHold: target === undefined ? undefined : () => onAgreeProposal(confirmation, undefined, readyPredecessors, pendingPredecessors),
    };
    if (address.proposal?.design !== undefined) {
      return (
        <WorkspaceDesignTab
          request={request} onRefresh={onRefresh}
          snapshot={design.snapshot}
          position={address.proposal.design}
          openDecisionKeys={address.proposal.saved ? undefined : questionsToAnswer}
          onNavigate={navigateWithinProposal}
          reviewOpen={reviewOpen}
          onToggleReview={onToggleReview}
          documentEditing={documentEditing}
          documentHistory={historyButton}
          notice={revisionNotice} reviewRecovery={reviewRecovery}
          historical={address.proposal.saved === true && !currentDesign}
          exportAgreed={exportAgreed}
          onQuestion={(position, subject) => companion.openDesignNote(changeID, subject, {
            kind: "inspection",
            revision: requestRevision,
            saved: address.proposal?.saved,
            position,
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
          exportAgreed={exportAgreed}
          flows={proposalWalkFlows(design.snapshot, walk)}
          snapshot={design.snapshot}
          agreement={!currentDesign || shownVersion.saved ? undefined :
            (closing) => <ProposalAgreement {...agreement} prominent={closing} />}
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
        commitStart={currentDesign && !shownVersion.saved && selected.newerProposal === undefined && workspaceAdoption !== undefined && brief.action === "start"
          ? <WorkspaceProposalCommitStart brief={brief} workspaceAdoption={workspaceAdoption} adoption={adoption} actionAvailability={actionAvailability} requestActions={requestActions} savedServiceChoices={savedServiceChoices} onChangeSavedService={onChangeSavedService} onStartSavedBrief={onStartSavedBrief} />
          : undefined}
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
        error={subjectNotice?.message ?? proposalError} errorDetails={subjectNotice?.details}
        draft={questionDraft}
        activeNote={companionState.designNote}
        sendingNote={companionState.sendingDesignNote}
        onDraft={onDraftAnswer}
        onSendUnsentAnswer={async (draft) => {
          const posted = await request("send_team_message", unsentAnswerMessage(changeID, draft));
          if (!posted.ok) {
            return posted.body?.name === "delivery_unknown"
              ? { kind: "delivery_unknown", message: posted.message }
              : { kind: "failed" };
          }
          agents.rememberAcceptedMessage(posted.result);
          agents.focusChannelMessage(posted.result.id);
          return { kind: "sent" };
        }}
        openCurrent={revisionNotice === undefined && (subjectError !== null || (successor !== undefined &&
          requestRevision !== successor.request_revision)) ? currentDesignAction : undefined}
        onOpenAgreed={savedCard?.status === "confirmed" && requestRevision !== savedCard.request_revision ? () => onNavigate({
          kind: "change", id: changeID, proposal: { revision: savedCard.request_revision, saved: true },
        }) : undefined}
        onDecision={(decision) => onNavigate({ kind: "change", id: changeID, proposal: { ...shownVersion, decision } }, selected)}
        reviewOpen={reviewOpen}
        onToggleReview={onToggleReview}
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
        onChangeAnswer={(updateID, previous, answer, submittedDraft) => onUpdateProposal("change_design_answer", {
          change_id: changeID, update_id: updateID, request_revision: requestRevision, previous_answer: previous, answer,
        }, address, submittedDraft)}
        replacingBuild={replacingBuild}
        onDefer={!currentDesign || design.deferred || (!readyProposal && !leavesNeedsYou) ? undefined : {
          leavesNeedsYou, run: () => onUpdateProposal("defer_proposal", { change_id: changeID, request_revision: requestRevision },
            replacingBuild ? buildAddress : { kind: "project" }),
        }}
        onDecline={savedCard?.proposed_revision?.request_revision !== requestRevision ? undefined : () =>
          onUpdateProposal(
            "decline_revision",
            { change_id: changeID, request_revision: requestRevision },
            replacingBuild ? buildAddress : { kind: "change", id: changeID, proposal: { revision: savedCard.request_revision } },
          )}
        feedback={renderProposalFeedback(changeID, requestRevision, { subject: design.revision.summary, target: ["scope"] },
          editableFeedback, proposalAvailability)}
        onCorrect={({ subject, target }) => companion.openDesignNote(changeID, subject, {
          kind: "proposal_feedback", mode: "request", revision: requestRevision, target,
        })}
        onDraftNote={companion.draftDesignNote}
        onCancelNote={companion.closeDesignNote}
        onSendNote={() => void companion.sendDesignNote()}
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
        onOpenModels={agents.openModels}
        onOpenTerminal={agents.openTerminal}
        onNavigate={onNavigate}
        onRefresh={onRefresh}
      />
    );
  }

  return (
    <ProposalReadFallback error={subjectError} answers={receiptUpdate === undefined ? unsentAnswers : []} notice={revisionNotice}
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
