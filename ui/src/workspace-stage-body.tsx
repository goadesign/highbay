// WorkspaceStageBody selects and renders the primary stage view for the current WorkspaceAddress.
import React from "react";
import { BriefSources, OriginalBrief } from "./features/brief/brief-view";
import { agreementKey, buildPreparationSteps, buildServices, buildWorkerName } from "./features/build/build-model";
import {
  AgreedBuildDesign, BuildChannelActivity, BuildStartRefused, BuildTestFindings, BuildView,
  ProjectBuildBand, ProjectSetAside, type BuildAgreementRow, type SetAsideSelection,
} from "./features/build/build-view";
import {
  WorkspaceAdoptionCards, WorkspaceBriefStage, type AdoptionCardsOptions,
} from "./workspace-adoption-cards";
import { NeedsYou, ProjectHome } from "./features/project/project-view";
import { VerdictView } from "./features/verdict/verdict-view";
import { VerificationEvidenceView } from "./features/verdict/verification-evidence";
import { ProposalReadFallback, ProposalVersionNotice, ProposalView } from "./features/proposal/proposal-view";
import { ProposalAgreement, type ProposalAgreementProps } from "./features/proposal/proposal-agreement";
import { SentWalkCorrection, WalkCorrection, WalkView } from "./features/walk/walk-view";
import { InspectView } from "./features/inspect/inspect-view";
import type { keepDocumentDrafts } from "./features/inspect/document-drafts";
import type { DocumentEditing } from "./features/inspect/design-document";
import {
  Button, DesignMarkdown, LaunchChoicesBox, WorkspaceLink, WorkspaceStage,
  stageWorkRoleHandles, type AgreedDiagramExport, type QuestionDraft,
} from "./ui";
import {
  canStartRepositoryBrief, isUnblockedNewWorkspace, isUnsupportedRepository,
  needsServiceChoice, type AdoptionService, type AdoptionStrategy,
} from "./domain/adoption";
import { isActiveTestRepair } from "./domain/test-repair";
import type { ConfigurableAgentRole } from "./domain/roles";
import { choicesForLaunch, installedClient, type AgentChoices } from "./domain/launch-choices";
import { type DesignPosition, type VerdictAddress, type WorkspaceAddress, workspaceURL } from "./domain/journey";
import { matchingGeneratedMarkers } from "./domain/document-text";
import { designChangePosition } from "./domain/design-path";
import type {
  BuildAgreement, ChangeBuild, ChangeRevision,
  Operations, RoleAgentChoice, StudioSnapshot, TestFindings, WorkspaceOverview,
} from "./types";
import type { Transport } from "./transport";
import type { AdoptionController } from "./workspace-adoption-controller";
import type { AgentsController } from "./workspace-agents-controller";
import type { CompanionController } from "./workspace-companion-controller";
import {
  confirmationFor, lastDocumentEdit, pendingDocumentEdit, reviseAnswersMessage, saveStoredValue,
  selectedDesignRevisionFor, stageKeyFor, storedValue,
  type AddAgreements, type BuildOperation, type BuildStartFailure,
  type SelectedChangeContent, type VerdictRead,
} from "./workspace-route";

export interface WorkspaceStageBodyProps {
  projectName: string;
  address: WorkspaceAddress;
  stage?: "Discover" | "Design" | "Build" | "Validate";
  workspace: WorkspaceOverview;
  bannerMessageID?: string;
  disconnected: boolean;
  disabled: boolean;
  buildBusy: boolean;
  showBuild: boolean;
  heading: string | undefined;
  buildTitle: string;
  buildAddress: WorkspaceAddress;
  buildVerdict: VerdictAddress | undefined;
  building: boolean;
  missingAgreementTitle: boolean;
  agreementRow: (agreement: BuildAgreement) => { id: string; title: string; address: WorkspaceAddress };
  included: readonly BuildAgreementRow[];
  waitingAgreements: readonly BuildAgreementRow[];
  preparingAgreements: readonly BuildAgreementRow[];
  setAsideAgreements: readonly BuildAgreementRow[];
  buildDetails: ChangeBuild["build"] | null;
  buildDesign: { targetID: string; snapshot: StudioSnapshot } | null;
  testFindings: TestFindings | null;
  testFindingsError: string | undefined;
  buildError: string | undefined;
  buildOutcome: string | undefined;
  refusedStart: BuildStartFailure | undefined;
  refusedAgreement: BuildAgreement | undefined;
  mergedDesign: StudioSnapshot | null;
  verdict: VerdictRead | null;
  verdictError: string | null;
  verdictActionError: string | undefined;
  verdictPending: boolean;
  onSelectVerdictSetAside: (selection: SetAsideSelection) => void;
  onMergeVerdict: (
    operation: "approve_and_merge" | "merge_change",
    payload: Operations["merge_change"]["request"],
    before: VerdictAddress,
  ) => void;
  onCheckTargetAgain: (targetID: string, build: WorkspaceAddress, before: VerdictAddress) => void;
  selected: SelectedChangeContent | null;
  subjectError: string | null;
  proposalError: string | null;
  proposalPending: boolean;
  currentChangeID: string | null;
  questionDraft: QuestionDraft;
  unsentAnswer: string;
  onDraftAnswer: (draft: QuestionDraft) => void;
  historyButton: React.ReactNode;
  exportAgreed: AgreedDiagramExport;
  request: Transport;
  documentDrafts: ReturnType<typeof keepDocumentDrafts>;
  buildLaunchDraft: { revision: string; choices: AgentChoices; skipPermissions: boolean } | null;
  onChangeBuildLaunchChoice: (
    draft: { revision: string; choices: AgentChoices; skipPermissions: boolean },
    role: ConfigurableAgentRole,
    choice: RoleAgentChoice,
  ) => void;
  onChangeBuildLaunchPermissions: (
    draft: { revision: string; choices: AgentChoices; skipPermissions: boolean },
    skipPermissions: boolean,
  ) => void;
  onAgreeProposal: (
    payload: Operations["confirm_intent"]["request"],
    addTo: AddAgreements["base"] | undefined,
    approved: readonly BuildAgreement[],
    pending: readonly ChangeRevision[],
  ) => void;
  onUpdateProposal: <K extends "answer_decisions" | "decline_revision" | "defer_proposal" | "send_team_message">(
    operation: K,
    payload: Operations[K]["request"],
    next: WorkspaceAddress,
  ) => void;
  waking: boolean;
  wakeMessage: string | null;
  startingSavedBrief: boolean;
  startSavedBriefMessage: string | null;
  savedServiceChoices: Readonly<Record<string, AdoptionService>>;
  savedStrategyChoices: Readonly<Record<string, AdoptionStrategy>>;
  onChangeSavedService: (changeID: string, service: AdoptionService) => void;
  onChangeSavedStrategy: (changeID: string, strategy: AdoptionStrategy) => void;
  onStartSavedBrief: (
    changeID: string,
    commit: string,
    service: AdoptionService | undefined,
    strategy: AdoptionStrategy | undefined,
  ) => void;
  onSendBrief: (changeID: string) => void;
  composer: React.ReactNode;
  adoption: AdoptionController;
  serviceTitles: ReadonlyMap<string, string>;
  singleServiceKey: string | undefined;
  agents: AgentsController;
  companion: CompanionController;
  onNavigate: (next: WorkspaceAddress, content?: SelectedChangeContent | null) => void;
  onRefresh: () => void;
  onRender: () => void;
  onUpdateBuild: (action: BuildOperation, before?: WorkspaceAddress) => void;
}

export function WorkspaceStageBody(props: WorkspaceStageBodyProps): React.ReactElement {
  const {
    projectName, address, stage, workspace, bannerMessageID, disconnected, disabled, buildBusy, showBuild,
    heading, buildTitle, buildAddress, buildVerdict, building, missingAgreementTitle, agreementRow,
    included, waitingAgreements, preparingAgreements, setAsideAgreements, buildDetails, buildDesign,
    testFindings, testFindingsError, buildError, buildOutcome, refusedStart, refusedAgreement,
    mergedDesign, verdict, verdictError, verdictActionError, verdictPending, onSelectVerdictSetAside,
    onMergeVerdict, onCheckTargetAgain, selected, subjectError, proposalError, proposalPending,
    currentChangeID, questionDraft, unsentAnswer, onDraftAnswer, historyButton, exportAgreed, request,
    documentDrafts, buildLaunchDraft, onChangeBuildLaunchChoice, onChangeBuildLaunchPermissions,
    onAgreeProposal, onUpdateProposal, waking, wakeMessage, startingSavedBrief,
    startSavedBriefMessage, savedServiceChoices, savedStrategyChoices,
    onChangeSavedService, onChangeSavedStrategy, onStartSavedBrief,
    onSendBrief, composer, adoption,
    serviceTitles, singleServiceKey, agents, companion, onNavigate, onRefresh, onRender, onUpdateBuild,
  } = props;

  const { team, waiting } = workspace;
  const workspaceAdoption = workspace.adoption;
  const workspaceMigration = workspace.migration;
  const activeRepair = isActiveTestRepair(workspace.test_repair) ? workspace.test_repair : undefined;
  const showAdoptionPanel = workspaceAdoption !== undefined && !isUnblockedNewWorkspace(workspaceAdoption);
  const adoptionLeadsHome = activeRepair !== undefined || workspaceMigration !== undefined ||
    (workspaceAdoption !== undefined &&
      (workspaceAdoption.next === "resolve_findings" || workspaceAdoption.next === "fix_tests"));
  const renderAdoptionPanel = (primaryBaselineAction: boolean, options?: AdoptionCardsOptions, showMigration = true) => {
    const migrationForCard = showMigration ? workspaceMigration : undefined;
    if (!showAdoptionPanel && activeRepair === undefined && migrationForCard === undefined) return undefined;
    return (
      <WorkspaceAdoptionCards
        workspaceAdoption={workspaceAdoption}
        testRepair={workspace.test_repair}
        migration={migrationForCard}
        roles={team.roles}
        adoption={adoption}
        disabled={disabled}
        primaryBaselineAction={primaryBaselineAction}
        options={options}
        onRetryArchitect={onSendBrief}
        onOpenTerminal={agents.openTerminal}
        onNavigate={onNavigate}
        onRefresh={onRefresh}
      />
    );
  };
  const agentsState = agents.state;
  const companionState = companion.state;
  const openBuild = workspace.open_build;
  const targetProgress = openBuild?.target_progress;
  const target = targetProgress?.target;
  const readyAgreements = workspace.ready_agreements;
  const latestRun = targetProgress?.latest_run;
  const assembledCommit = targetProgress?.assembled_commit;
  const agreementNames = new Intl.ListFormat("en");
  const agentsChannelOpen = agentsState.open && agentsState.tab === "channel";
  const activityMessages = team.recent_messages.filter((item) => item.id !== bannerMessageID);
  const answeringDecision = address.kind === "change" && address.proposal?.decision !== undefined;
  const shownWorkHandles = address.kind !== "project-design" && !answeringDecision
    ? stageWorkRoleHandles(stageKeyFor(stage), team.roles, currentChangeID ?? undefined)
    : undefined;
  const channelActivity = (
    <BuildChannelActivity
      messages={activityMessages}
      roles={team.roles}
      omitHeartbeatHandles={shownWorkHandles}
      serviceTitles={serviceTitles}
      singleServiceKey={singleServiceKey}
      agentsChannelOpen={agentsChannelOpen}
      onOpenChannel={agents.openChannel}
      onFocusAgent={(role, id) => agents.focusAgentInChannel(role, id, team.recent_messages)}
      visibleTerminalHandle={agentsState.visibleTerminalHandle}
      onToggleTerminal={agents.toggleTerminal}
      onReplyMessage={(message) => agents.replyToMessage(message, team.roles)}
    />
  );

  if (address.kind === "needs-you") {
    return (
      <NeedsYou
        workspace={workspace}
        activeBuild={heading === undefined ? undefined : { title: buildTitle, address: buildAddress, progress: heading }}
        disconnected={disconnected}
        onNavigate={onNavigate}
        onOpenAgent={agents.openTerminal}
        onOpenChannel={(id) => id === undefined ? agents.openChannel() : agents.focusChannelMessage(id)}
        onRetry={onRefresh}
      />
    );
  }

  if (address.kind === "project") {
    const hasBuild = heading !== undefined || waitingAgreements.length > 0 || preparingAgreements.length > 0 || missingAgreementTitle;
    const build = !hasBuild && buildError === undefined && buildOutcome === undefined ? null : (
      <>
        {buildError === undefined ? null : <p role="alert">{buildError}</p>}
        {buildOutcome === undefined ? null : <p role="status">{buildOutcome}</p>}
        {missingAgreementTitle ? (
          <Button variant="secondary" disabled={buildBusy} onClick={onRefresh}>Retry reading agreements</Button>
        ) : null}
        <ProjectBuildBand
          current={heading === undefined ? undefined : {
            address: buildAddress, verdict: buildVerdict, progress: heading, agreements: included,
          }}
          waiting={waitingAgreements}
          preparing={preparingAgreements}
          onNavigate={onNavigate}
          busy={buildBusy || missingAgreementTitle}
          onStart={target === undefined && readyAgreements.length > 0
            ? () => onUpdateBuild({ operation: "add_to_build", payload: { agreements: readyAgreements, base: { kind: "no_open_build" } } })
            : undefined}
        />
      </>
    );
    const setAside = setAsideAgreements.length === 0 ? null : (
      <ProjectSetAside agreements={setAsideAgreements} onNavigate={onNavigate} busy={buildBusy || missingAgreementTitle} />
    );
    const mergeChecks = workspace.checkable_merges.map((merge) => ({
      id: merge.id,
      title: agreementNames.format(merge.agreements.map((agreement) => agreementRow(agreement).title)),
      run: () => onUpdateBuild({ operation: "run_checks_again", payload: { target_id: merge.id } }),
      disabled: buildBusy || missingAgreementTitle,
    }));
    const homeShowsServiceChoice = !adoptionLeadsHome &&
      canStartRepositoryBrief(workspaceAdoption) && needsServiceChoice(workspaceAdoption);
    const heldFeatureBrief = workspaceMigration === undefined
      ? undefined
      : workspace.designing.find((item) => item.change_id === workspaceMigration.feature_change_id);
    const heldHasCurrentService = heldFeatureBrief?.delivery?.service !== undefined &&
      (workspaceAdoption?.repository.commit === undefined ||
        heldFeatureBrief.delivery.commit === workspaceAdoption.repository.commit);
    return (
      <ProjectHome
        projectName={projectName}
        workspace={workspace}
        adoptionFirst={adoptionLeadsHome}
        adoptionPanel={renderAdoptionPanel(false, {
          hideServiceNotice: homeShowsServiceChoice || heldHasCurrentService,
          requestSaved: workspaceMigration !== undefined,
          placement: adoptionLeadsHome ? "above" : "below",
        })}
        composer={isUnsupportedRepository(workspaceAdoption) || workspaceMigration !== undefined ? null : composer}
        onNavigate={onNavigate}
        build={build}
        setAside={setAside}
        mergeChecks={mergeChecks}
        onRetry={onRefresh}
      />
    );
  }

  if (refusedStart !== undefined && refusedAgreement !== undefined) {
    const agreedPosition = { kind: "change", id: refusedAgreement.change_id } satisfies WorkspaceAddress;
    const revision = refusedAgreement.request_revision;
    return (
      <BuildStartRefused
        reason={refusedStart.reason}
        busy={buildBusy}
        onRetry={() => onUpdateBuild({ operation: "add_to_build", payload: refusedStart.request })}
        onAskArchitect={() => agents.askArchitect()}
        agreedDesign={
          <AgreedBuildDesign
            flows={[]}
            onNavigate={onNavigate}
            walk={{ ...agreedPosition, proposal: { revision, saved: true, walk: { kind: "scope" } } }}
            document={{ ...agreedPosition, proposal: { revision, saved: true, design: { kind: "document" } } }}
          />
        }
      />
    );
  }

  if (showBuild) {
    if (targetProgress === undefined || openBuild === undefined || heading === undefined) {
      const pendingAgreements = openBuild === undefined ? [] : [openBuild];
      if (pendingAgreements.length > 0) {
        return (
          <BuildView
            heading="Preparing the build"
            services={[]}
            proposals={[]}
            included={pendingAgreements.map(agreementRow)}
            waiting={waitingAgreements}
            onNavigate={onNavigate}
            busy={buildBusy}
            notice={buildError ?? subjectError ?? undefined}
            activity={channelActivity}
          />
        );
      }
      return (
        <WorkspaceStage>
          <h1>The build is no longer open.</h1>
          <WorkspaceLink address={{ kind: "project" }} onNavigate={onNavigate}>Open project</WorkspaceLink>
        </WorkspaceStage>
      );
    }
    const { target: activeTarget, paused, setup, unavailable_workers } = targetProgress;
    const attachedWorkers = targetProgress.running_attached_workers.map(buildWorkerName);
    const unavailableWorkers = !paused && setup.progress.state === "ready" ? unavailable_workers.map(buildWorkerName) : [];
    const unavailableNames = new Intl.ListFormat("en").format(unavailableWorkers);
    const recovery = missingAgreementTitle ? {
      reason: "Highbay could not read all saved agreement titles.",
      action: "Retry reading agreements",
      recover: onRefresh,
    } : setup.progress.state === "stopped" ? {
      reason: setup.progress.reason,
      action: "Retry build setup",
      recover: () => onUpdateBuild({ operation: "finish_build_setup", payload: { target_id: activeTarget.id } }),
    } : unavailableWorkers.length > 0 ? {
      reason: `${unavailableNames} ${unavailableWorkers.length === 1 ? "is" : "are"} unavailable.`,
      action: "Start the agents",
      recover: () => onUpdateBuild({ operation: "start_build_workers", payload: { target_id: activeTarget.id } }),
    } : undefined;
    const currentDetails = buildDetails?.state === "started" && buildDetails.target_progress?.target.id === activeTarget.id
      ? buildDetails : null;
    const tester = team.roles.find((role) =>
      role.role === "test_writer" && role.has_terminal && role.active_change_id === openBuild.change_id);
    const evaluation = buildDesign?.targetID === activeTarget.id ? buildDesign.snapshot : undefined;
    const evaluatedServices = new Map(evaluation?.service_contracts.map((service) => [service.service_key, service]));
    const designAddress = (design: DesignPosition): WorkspaceAddress => ({
      kind: "change",
      id: openBuild.change_id,
      proposal: { revision: openBuild.request_revision, saved: true, design },
    });
    const services = buildServices(targetProgress, buildDetails).map((row) => {
      const service = evaluatedServices.get(row.id);
      const viewKey = evaluation?.services_views[0]?.view_key;
      return {
        ...row,
        title: service?.title ?? row.title,
        address: service?.container_key === undefined || viewKey === undefined
          ? undefined
          : designAddress({ kind: "architecture", viewKey, selection: service.container_key }),
      };
    });
    const agreedFlowKeys = new Set(evaluation?.proposal_flow_keys);
    const agreedFlows = evaluation?.flows.filter((flow) => agreedFlowKeys.has(flow.key)).map((flow) => ({
      id: flow.key,
      title: flow.title,
      address: {
        kind: "change",
        id: openBuild.change_id,
        proposal: { revision: openBuild.request_revision, saved: true, walk: { kind: "flow", flowKey: flow.key } },
      } satisfies WorkspaceAddress,
    })) ?? [];
    const proposals = workspace.ready_proposals.map((proposal) => ({
      id: agreementKey(proposal),
      title: proposal.summary,
      address: { kind: "change", id: proposal.change_id, proposal: { revision: proposal.request_revision } } satisfies WorkspaceAddress,
      replacement: activeTarget.agreements.some((item) => item.change_id === proposal.change_id),
    }));
    const usesTester = currentDetails !== null
      ? currentDetails.test_writer.tests.state !== "not_used"
      : team.roles.some((role) => role.role === "test_writer");
    return (
      <BuildView
        heading={heading}
        preparationSteps={buildPreparationSteps(targetProgress)}
        services={services}
        proposals={proposals}
        included={included}
        waiting={waitingAgreements}
        onNavigate={onNavigate}
        usesTester={usesTester}
        busy={buildBusy}
        verdict={buildVerdict}
        onTry={assembledCommit === undefined ? undefined : () => companion.openLiveTrial({
          candidate_commit: assembledCommit, target_id: activeTarget.id,
        }, true)}
        notice={buildError ?? subjectError ?? undefined}
        activity={channelActivity}
        agreedDesign={included.length === 1 ? (
          <AgreedBuildDesign
            flows={agreedFlows}
            onNavigate={onNavigate}
            walk={{ kind: "change", id: openBuild.change_id, proposal: { revision: openBuild.request_revision, saved: true, walk: { kind: "scope" } } }}
            document={designAddress({ kind: "document" })}
          />
        ) : undefined}
        testFeedback={currentDetails?.test_writer.tests.state === "needs_changes" ? (
          <BuildTestFindings
            findings={testFindings?.findings ?? []}
            error={testFindingsError}
            busy={buildBusy}
            onRetry={onRefresh}
            onOpenTester={tester === undefined ? undefined : () => agents.openTerminal(tester)}
          />
        ) : undefined}
        controls={{
          title: buildTitle,
          attachedWorkers,
          resume: paused && !missingAgreementTitle
            ? () => onUpdateBuild({ operation: "resume_build", payload: { target_id: activeTarget.id } })
            : undefined,
          rebuild: setup.progress.state !== "preparing" && !missingAgreementTitle ? {
            source: activeTarget.project_branch ?? activeTarget.project_commit,
            start: () => onUpdateBuild({ operation: "rebuild_from_scratch", payload: { target_id: activeTarget.id } }),
          } : undefined,
        }}
        recovery={recovery}
        onAddWaiting={readyAgreements.length === 0 || missingAgreementTitle ? undefined : () => onUpdateBuild({
          operation: "add_to_build",
          payload: { agreements: readyAgreements, base: { kind: "current_target", target_id: activeTarget.id } },
        })}
      />
    );
  }

  if (address.kind === "project-design") {
    return mergedDesign !== null && subjectError === null ? (
      <InspectView
        request={request} onRefresh={onRefresh}
        snapshot={mergedDesign}
        position={address.design}
        subject={undefined}
        onNavigate={onNavigate}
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
        {subjectError === null ? <p>Opening the merged design…</p> : (
          <>
            <h1>The merged design could not be read.</h1>
            <p role="alert">{subjectError}</p>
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
    const { result: run, history } = verdict;
    const branch = workspace.target_branch;
    const branchCommit = workspace.target_branch_commit;
    const notice = waiting.find(({ request }) => request.type === "verdict" && request.value.run_id === run.run_id)?.request;
    const earlier = history.mergeable_previous_target;
    const completed = run.state.type === "completed" && run.state.value.report.passed ? run.state.value : undefined;
    const markedMerged = history.merged_branch?.run_id === run.run_id ? history.merged_branch : undefined;
    const earlierRun = earlier === undefined ? undefined : history.runs.find(({ run_id }) => run_id === earlier.run_id);
    const approval = run.review.approval.state;
    const canRetry = approval === "recorded" && (
      (run.run_id === latestRun?.run_id && run.target_id === target?.id) || run.run_id === earlier?.run_id
    );
    const canMerge = branch !== undefined && branchCommit !== undefined && completed !== undefined &&
      markedMerged === undefined && (canRetry || approval === "available");
    const waitingProposal = workspace.ready_proposals[0];
    if (at.evidence !== undefined) {
      const checkableTarget = targetProgress !== undefined && targetProgress.target.id === history.current_target_id &&
        assembledCommit !== undefined && !targetProgress.paused && targetProgress.setup.progress.state === "ready" &&
        latestRun?.state !== "running" ? targetProgress.target.id : undefined;
      return (
        <VerificationEvidenceView
          address={at}
          result={run}
          history={history}
          currentResult={target?.id !== undefined && target.id === history.current_target_id ? buildVerdict : undefined}
          pending={verdictPending || disabled}
          error={verdictActionError}
          onNavigate={onNavigate}
          onCheckAgain={checkableTarget === undefined ? undefined : () => onCheckTargetAgain(checkableTarget, buildAddress, at)}
        />
      );
    }
    const repairingCurrentTarget = completed === undefined && markedMerged === undefined &&
      openBuild !== undefined && target?.id === run.target_id && building;
    return (
      <VerdictView
        address={at}
        result={run}
        currentNotice={notice?.type === "verdict" ? notice.value : undefined}
        branch={branch}
        branchCommit={branchCommit}
        merged={markedMerged}
        buildAddress={openBuild === undefined ? undefined : buildAddress}
        repairing={repairingCurrentTarget}
        activity={repairingCurrentTarget ? channelActivity : undefined}
        nextProposal={markedMerged === undefined || waitingProposal === undefined ? undefined : {
          kind: "change", id: waitingProposal.change_id, proposal: { revision: waitingProposal.request_revision },
        }}
        composer={composer}
        pending={verdictPending || buildBusy}
        error={verdictActionError ?? buildError}
        onNavigate={onNavigate}
        onSetAside={target?.id !== run.target_id || target.agreements.length < 2 ||
          run.state.type !== "completed" || run.state.value.report.passed ? undefined : (agreement) => {
          const index = target.agreements.findIndex((item) => agreementKey(item) === agreementKey(agreement));
          if (index < 0) return;
          onSelectVerdictSetAside({
            title: agreement.summary,
            endsBuild: index === 0,
            hasDependentChanges: index < target.agreements.length - 1,
            confirm: () => onUpdateBuild({
              operation: "set_aside_change",
              payload: {
                agreement: { change_id: agreement.change_id, request_revision: agreement.request_revision },
                from: { kind: "current_target", target_id: target.id },
              },
            }, at),
          });
        }}
        onTry={completed === undefined ? undefined : () => companion.openLiveTrial({
          candidate_commit: run.candidate_commit, target_id: run.target_id,
        }, false)}
        onMerge={!canMerge ? undefined : () => onMergeVerdict(
          approval === "recorded" ? "merge_change" : "approve_and_merge",
          {
            change_id: run.change_id,
            request_revision: run.request_revision,
            target_id: run.target_id,
            run_id: run.run_id,
            candidate_commit: run.candidate_commit,
            report_digest: completed.report.report_digest,
            target_branch: branch,
            expected_head_commit: branchCommit,
          },
          at,
        )}
        previous={completed !== undefined || earlierRun === undefined || earlier === undefined || branch === undefined ||
          branchCommit === undefined ? undefined : {
          agreements: earlierRun.agreements,
          branch,
          merge: () => onMergeVerdict(
            "approve_and_merge",
            {
              change_id: earlierRun.change_id,
              request_revision: earlierRun.request_revision,
              target_id: earlier.target.id,
              run_id: earlier.run_id,
              candidate_commit: earlier.candidate_commit,
              report_digest: earlier.report_digest,
              target_branch: branch,
              expected_head_commit: branchCommit,
            },
            at,
          ),
        }}
      />
    );
  }

  const card = selected?.card;
  const successor = card?.proposed_revision;
  const changeUpdates = card?.design_updates;
  const newerProposal = selected?.newerProposal;
  const revisionNotice = newerProposal === undefined || address.kind !== "change" ? undefined :
    <ProposalVersionNotice onReview={() => onNavigate({
      kind: "change", id: address.id, proposal: { revision: newerProposal },
    })} />;

  if (revisionNotice === undefined && address.kind === "change" &&
    address.proposal !== undefined && selected?.earlierDesign !== undefined) {
    const position = address.proposal.design ?? { kind: "overview" };
    if (address.proposal.walk !== undefined) {
      return <WalkView changeID={address.id} revision={address.proposal.revision} saved earlier
        position={address.proposal.walk} flows={selected.earlierDesign.flows} snapshot={selected.earlierDesign}
        agreement={() => null} disabled exportAgreed={exportAgreed} onNavigate={(next) => onNavigate(next, selected)} />;
    }
    const newerRevision = successor?.request_revision ?? card?.request_revision;
    return (
      <InspectView
        request={request} onRefresh={onRefresh}
        snapshot={selected.earlierDesign}
        position={position}
        historical
        exportAgreed={exportAgreed}
        subject={{ title: "Earlier design", changeID: address.id, revision: address.proposal.revision, latestRevision: newerRevision }}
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
    const next: WorkspaceAddress = { kind: "change", id: changeID, proposal: { revision: requestRevision } };
    const launchDraft = buildLaunchDraft?.revision === requestRevision
      ? buildLaunchDraft : { revision: requestRevision, choices: {}, skipPermissions: true };
    const buildRoles = agentsState.options?.build_roles ?? [];
    const availableAgents = agentsState.options?.agents ?? [];
    const buildChoices: AgentChoices = {};
    for (const role of buildRoles) {
      buildChoices[role] = launchDraft.choices[role] ?? team.saved_choices[role] ?? agentsState.options?.suggested_choices[role];
    }
    const launchUnavailable = agentsState.options === null || buildRoles.some((role) =>
      installedClient(availableAgents, buildChoices[role]) === undefined);
    const boundary = design.snapshot.design_docs.markdown_files["docs/design/boundary/report.md"];
    const questionsToAnswer = new Set(waiting.flatMap(({ request }) =>
      request.type === "question" && request.value.change_id === changeID &&
        request.value.request_revision === requestRevision ? [request.value.decision_key] : []));
    const walk = address.proposal?.walk;
    const walkLocation = walk?.kind !== "flow" ? undefined : workspaceURL({
      kind: "change",
      id: changeID,
      proposal: { revision: requestRevision, walk: { kind: "flow", flowKey: walk.flowKey, path: walk.path } },
    });
    const inlineNote = companionState.designNote?.context.kind === "walk" &&
      companionState.designNote.context.location === walkLocation ? companionState.designNote : null;
    const sentNote = walkLocation !== undefined && companionState.sentWalkNote?.location === walkLocation
      ? companionState.sentWalkNote : null;
    const walkFlowKeys = new Set(design.snapshot.proposal_flow_keys);
    const walkFlows = design.snapshot.flows.filter((flow) => walkFlowKeys.has(flow.key));
    const proposalDisabled = disabled || proposalPending || buildBusy || subjectError !== null ||
      selected.newerProposal !== undefined || address.proposal?.saved === true;
    const currentDesign = requestRevision === (savedCard?.proposed_revision?.request_revision ?? savedCard?.request_revision);
    const readyProposal = workspace.ready_proposals.some((proposal) =>
      proposal.change_id === changeID && proposal.request_revision === requestRevision);
    const replacingBuild = target?.agreements.some((member) => member.change_id === changeID) === true;
    const updateBlocker = design.snapshot.agreement?.blockers.find(({ kind }) => kind === "pending_design_updates");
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
        return (
          <Button variant="ghost" disabled={proposalDisabled || opening} onClick={() => void companion.copyEditablePath(changeID, requestRevision, file)}>
            {opening ? "Opening…" : "Copy path"}
          </Button>
        );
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
        agents={availableAgents}
        skipPermissions={launchDraft.skipPermissions}
        onChoice={(role, choice) => onChangeBuildLaunchChoice(launchDraft, role, choice)}
        onPermissions={(skipPermissions) => onChangeBuildLaunchPermissions(launchDraft, skipPermissions)}
        onRefresh={() => void agents.refreshOptions()}
        onModels={agents.openModels}
        refreshing={agentsState.refreshingOptions}
        refreshError={agentsState.optionsError}
      />
    ) : (
      <div className="model-install" role="status">
        <p>{agentsState.refreshingOptions || !agentsState.optionsChecked ? "Looking for installed coding agents…" : agentsState.optionsError ??
          "No supported coding agent was found on this computer. Install Claude Code, Codex, Antigravity, Cursor, or OpenCode, then click Refresh installed."}</p>
        {!agentsState.refreshingOptions && agentsState.optionsChecked ? (
          <Button variant="ghost" onClick={() => void agents.refreshOptions()}>Refresh installed</Button>
        ) : null}
      </div>
    );
    const confirmation = confirmationFor(changeID, design.revision);
    const pendingPredecessors = design.snapshot.based_on.slice(design.snapshot.agreed_predecessors.length);
    const readyKeys = new Set(readyAgreements.map(agreementKey));
    const readyPredecessors = design.snapshot.agreed_predecessors.filter((item) => readyKeys.has(agreementKey(item)));
    const proposalsByRevision = new Map(workspace.ready_proposals.map((item) => [agreementKey(item), item]));
    const includedProposals = pendingPredecessors.flatMap((ref) => {
      const proposal = proposalsByRevision.get(agreementKey(ref));
      return proposal === undefined ? [] : [{
        id: agreementKey(proposal),
        title: proposal.summary,
        address: { kind: "change", id: ref.change_id, proposal: { revision: ref.request_revision } } satisfies WorkspaceAddress,
      }];
    });
    const includes = [...readyPredecessors.map(agreementRow), ...includedProposals];
    const waitingForProposals = includedProposals.length !== pendingPredecessors.length;
    const addTo: AddAgreements["base"] = target === undefined
      ? { kind: "no_open_build", choices: choicesForLaunch(buildRoles, buildChoices, availableAgents, launchDraft.skipPermissions) }
      : { kind: "current_target", target_id: target.id };
    const agreement: ProposalAgreementProps = {
      state: currentDesign ? design.snapshot.agreement?.state : undefined,
      prominent: target !== undefined || walk?.kind === "scope" ||
        (walk === undefined && (walkFlows.length === 0 || design.snapshot.compared_with !== "none")),
      disabled: proposalDisabled || waitingForProposals,
      launchUnavailable: target === undefined && launchUnavailable,
      launchChoices: target === undefined ? launchChoices : undefined,
      updating: target !== undefined,
      includes,
      waitingForProposals,
      onNavigate,
      holdFirst: targetProgress?.latest_run?.state === "running",
      onAgree: (early) => onAgreeProposal({ ...confirmation, waive_skeptic: early }, addTo, readyPredecessors, pendingPredecessors),
      onHold: target === undefined ? undefined : () => onAgreeProposal(confirmation, undefined, readyPredecessors, pendingPredecessors),
    };
    if (address.proposal?.design !== undefined) {
      return (
        <InspectView
          request={request} onRefresh={onRefresh}
          snapshot={design.snapshot}
          position={address.proposal.design}
          onNavigate={(nextAddress) => onNavigate(nextAddress, selected)}
          documentEditing={documentEditing}
          documentHistory={historyButton}
          notice={revisionNotice}
          historical={address.proposal.saved === true && !currentDesign}
          exportAgreed={exportAgreed}
          onQuestion={(position, subject) => companion.openDesignNote(changeID, subject, {
            kind: "inspection",
            label: position.kind === "contracts" ? "Contract" : "Design document",
            location: workspaceURL({ kind: "change", id: changeID, proposal: {
              revision: requestRevision, saved: address.proposal?.saved, design: position,
            } }),
          })}
          subject={{
            title: design.revision.summary, changeID, revision: requestRevision, saved: address.proposal.saved,
            latestRevision: successor?.request_revision ?? card?.request_revision,
          }}
        />
      );
    }
    if (walk !== undefined) {
      return (
        <WalkView
          key={changeID}
          changeID={changeID}
          revision={requestRevision}
          saved={address.proposal?.saved}
          earlier={address.proposal?.saved === true && !currentDesign}
          position={walk}
          exportAgreed={exportAgreed}
          flows={walk.kind === "flow" && !walkFlowKeys.has(walk.flowKey) ? design.snapshot.flows : walkFlows}
          snapshot={design.snapshot}
          agreement={(closing) => <ProposalAgreement {...agreement} prominent={closing} />}
          disabled={proposalDisabled}
          note={inlineNote === null ? sentNote === null ? revisionNotice : (
            <SentWalkCorrection words={sentNote.words} onOpenChannel={agents.openChannel} />
          ) : (
            <>{revisionNotice}<WalkCorrection
              subject={inlineNote.subject}
              words={inlineNote.words}
              error={inlineNote.error}
              saving={companionState.sendingDesignNote}
              disabled={proposalDisabled}
              onWords={companion.draftDesignNote}
              onCancel={companion.closeDesignNote}
              onSend={() => void companion.sendDesignNote()}
            /></>
          )}
          onNavigate={(nextAddress) => onNavigate(nextAddress, selected)}
          onCorrect={address.proposal?.saved ? undefined : (subject) => companion.openDesignNote(
            changeID,
            subject,
            walkLocation === undefined || walk.kind !== "flow" ? undefined : { kind: "walk", location: walkLocation, flowKey: walk.flowKey },
          )}
        />
      );
    }
    return (
      <ProposalView
        key={changeID}
        changeID={changeID}
        revision={design.revision}
        snapshot={design.snapshot}
        updateNotice={revisionNotice ?? (updateBlocker === undefined ? undefined : (
          <div className="workspace-actions" role="status">
            <strong>{updateBlocker.message}</strong>
            {historyButton}
          </div>
        ))}
        decisionKey={address.proposal?.decision}
        questionsToAnswer={questionsToAnswer}
        original={<OriginalBrief brief={brief} />}
        activity={channelActivity}
        boundary={boundary === undefined ? undefined : (
          <DesignMarkdown
            markdown={boundary}
            file="docs/design/boundary/report.md"
            snapshot={design.snapshot}
            address={(designPos) => ({ kind: "change", id: changeID, proposal: { revision: requestRevision, design: designPos } })}
            flowAddress={(walkPos) => ({ kind: "change", id: changeID, proposal: { revision: requestRevision, walk: walkPos } })}
            onNavigate={(nextAddress) => onNavigate(nextAddress, selected)}
            baseHeadingLevel={3}
            surface="card"
          />
        )}
        privateSources={<BriefSources sources={brief.outcomes?.direction.source_reads} />}
        agreement={agreement}
        walkFlows={walkFlows}
        onWalk={(walkPos) => onNavigate({ kind: "change", id: changeID, proposal: { revision: requestRevision, walk: walkPos } }, selected)}
        designAddress={(designPos) => ({ kind: "change", id: changeID, proposal: { revision: requestRevision, design: designPos } })}
        onNavigate={(nextAddress) => onNavigate(nextAddress, selected)}
        disabled={proposalDisabled}
        error={subjectError ?? proposalError}
        draft={questionDraft}
        activeNote={companionState.designNote}
        sendingNote={companionState.sendingDesignNote}
        onDraft={onDraftAnswer}
        onOpenCurrent={revisionNotice === undefined && !disabled && (subjectError !== null || (savedCard?.proposed_revision !== undefined &&
          requestRevision !== savedCard.proposed_revision.request_revision)) ? () => onNavigate({ kind: "change", id: changeID }) : undefined}
        onOpenAgreed={savedCard?.status === "confirmed" && requestRevision !== savedCard.request_revision ? () => onNavigate({
          kind: "change", id: changeID, proposal: { revision: savedCard.request_revision, saved: true },
        }) : undefined}
        onDecision={(decision) => onNavigate({ kind: "change", id: changeID, proposal: { revision: requestRevision, decision } }, selected)}
        onAnswerBatch={(batch, nextDecision) => {
          const afterAnswer: WorkspaceAddress = nextDecision === undefined
            ? next : { kind: "change", id: changeID, proposal: { revision: requestRevision, decision: nextDecision } };
          if (batch.kind === "flow" && batch.submissions.length > 0) {
            onUpdateProposal("answer_decisions", { change_id: changeID, request_revision: requestRevision, answers: batch.submissions }, afterAnswer);
          } else if (batch.kind === "ambiguity" && Object.keys(batch.answers).length > 0) {
            onUpdateProposal("send_team_message", reviseAnswersMessage(changeID, requestRevision, batch.answers), afterAnswer);
          }
        }}
        replacingBuild={replacingBuild}
        onDefer={target === undefined || !readyProposal ? undefined : () => onUpdateProposal("defer_proposal", {
          change_id: changeID, request_revision: requestRevision,
        }, buildAddress)}
        onDecline={savedCard?.proposed_revision?.request_revision !== requestRevision ? undefined : () =>
          onUpdateProposal(
            "decline_revision",
            { change_id: changeID, request_revision: requestRevision },
            replacingBuild ? buildAddress : { kind: "change", id: changeID, proposal: { revision: savedCard.request_revision } },
          )}
        onCorrect={(subject) => companion.openDesignNote(changeID, subject)}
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
        designAddress={designRevision === undefined ? undefined : { kind: "change", id: changeID, proposal: { revision: designRevision } }}
        workspaceAdoption={workspaceAdoption}
        testRepair={workspace.test_repair}
        migration={workspaceMigration}
        team={team}
        messages={activityMessages}
        adoption={adoption}
        disabled={disabled || subjectError !== null}
        waking={waking}
        wakeMessage={wakeMessage}
        startingSavedBrief={startingSavedBrief}
        startSavedBriefMessage={startSavedBriefMessage}
        savedServiceChoices={savedServiceChoices}
        savedStrategyChoices={savedStrategyChoices}
        activeNote={companionState.designNote}
        sendingNote={companionState.sendingDesignNote}
        agentsChannelOpen={agentsChannelOpen}
        onChangeSavedService={onChangeSavedService}
        onChangeSavedStrategy={onChangeSavedStrategy}
        onStartSavedBrief={onStartSavedBrief}
        onSendBrief={onSendBrief}
        onCorrect={(subject) => companion.openDesignNote(changeID, subject)}
        onDraftNote={companion.draftDesignNote}
        onCancelNote={companion.closeDesignNote}
        onSendNote={() => void companion.sendDesignNote()}
        visibleTerminalHandle={agentsState.visibleTerminalHandle}
        onFocusAgent={(role, id) => agents.focusAgentInChannel(role, id, team.recent_messages)}
        onOpenTerminal={agents.openTerminal}
        onToggleChannel={agents.toggleChannel}
        onToggleTerminal={agents.toggleTerminal}
        onReplyMessage={(message) => agents.replyToMessage(message, team.roles)}
        onNavigate={onNavigate}
        onRefresh={onRefresh}
      />
    );
  }

  return (
    <ProposalReadFallback error={subjectError} answer={unsentAnswer} notice={revisionNotice}
      earlierDesign={selected?.earlierDesign} decisionKey={address.kind === "change" ? address.proposal?.decision : undefined}
      onRetry={subjectError === null || disabled ? undefined : onRefresh}
      onOpenCurrent={address.kind === "change" && address.proposal !== undefined ? () => onNavigate({ kind: "change", id: address.id }) : undefined}
      onAsk={subjectError === null ? undefined : () => agents.askArchitect({ changeID: currentChangeID, error: subjectError })} />
  );
}
