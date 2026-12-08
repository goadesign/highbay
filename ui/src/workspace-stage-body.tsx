// WorkspaceStageBody selects and renders the primary stage view for the current WorkspaceAddress.
import React from "react";
import { BriefSources, BriefView, OriginalBrief } from "./features/brief/brief-view";
import { agreementKey, buildServices, buildWorkerName } from "./features/build/build-model";
import {
  AgreedBuildDesign, BuildChannelActivity, BuildStartRefused, BuildTestFindings, BuildView,
  ProjectBuildBand, ProjectSetAside, type SetAsideSelection,
} from "./features/build/build-view";
import { ServiceChoiceSection } from "./features/project/adoption-panel";
import { WorkspaceAdoptionCards, type AdoptionCardsOptions } from "./workspace-adoption-cards";
import { NeedsYou, ProjectHome } from "./features/project/project-view";
import { VerdictView } from "./features/verdict/verdict-view";
import { VerificationEvidenceView } from "./features/verdict/verification-evidence";
import { ProposalView } from "./features/proposal/proposal-view";
import { ProposalAgreement, type ProposalAgreementProps } from "./features/proposal/proposal-agreement";
import { SentWalkCorrection, WalkCorrection, WalkView } from "./features/walk/walk-view";
import { InspectView } from "./features/inspect/inspect-view";
import type { keepDocumentDrafts } from "./features/inspect/document-drafts";
import type { DocumentEditing } from "./features/inspect/design-document";
import {
  Button, LaunchChoicesBox, Textarea, WorkspaceLink, WorkspaceStage,
  renderMessageMarkdown, type AgreedDiagramExport, type QuestionDraft,
} from "./ui";
import {
  canStartRepositoryBrief, isUnblockedNewWorkspace, isUnsupportedRepository,
  needsServiceChoice, resolveServiceSelection, type AdoptionService,
} from "./domain/adoption";
import { isActiveTestRepair } from "./domain/test-repair";
import { describeRoleAttention, type ConfigurableAgentRole } from "./domain/roles";
import { choicesForLaunch, installedClient, type AgentChoices } from "./domain/launch-choices";
import { type DesignPosition, type VerdictAddress, type WorkspaceAddress, workspaceURL } from "./domain/journey";
import { matchingGeneratedMarkers } from "./domain/document-text";
import { designChangePosition } from "./domain/design-path";
import type {
  BuildAgreement, ChangeBuild, ChangeRevision,
  Operations, RoleAgentChoice, StudioSnapshot, TestFindings, WorkspaceOverview,
} from "./types";
import type { AdoptionController } from "./workspace-adoption-controller";
import type { AgentsController } from "./workspace-agents-controller";
import type { CompanionController } from "./workspace-companion-controller";
import {
  confirmationFor, lastDocumentEdit, pendingDocumentEdit, saveStoredValue, storedValue,
  type AddAgreements, type BuildOperation, type BuildStartFailure,
  type SelectedChangeContent, type VerdictRead,
} from "./workspace-route";

export interface WorkspaceAgreementItem {
  id: string;
  title: string;
  address: WorkspaceAddress;
  detail?: string;
  setAside?: () => void;
  restore?: () => void;
}

export interface WorkspaceStageBodyProps {
  projectName: string;
  address: WorkspaceAddress;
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
  included: readonly WorkspaceAgreementItem[];
  waitingAgreements: readonly WorkspaceAgreementItem[];
  preparingAgreements: readonly WorkspaceAgreementItem[];
  setAsideAgreements: readonly WorkspaceAgreementItem[];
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
  onUpdateProposal: <K extends "answer_decision" | "decline_revision" | "defer_proposal" | "send_team_message">(
    operation: K,
    payload: Operations[K]["request"],
    next: WorkspaceAddress,
  ) => void;
  waking: boolean;
  wakeMessage: string | null;
  startingSavedBrief: boolean;
  startSavedBriefMessage: string | null;
  savedServiceChoices: Readonly<Record<string, AdoptionService>>;
  onChangeSavedService: (changeID: string, service: AdoptionService) => void;
  onStartSavedBrief: (changeID: string, commit: string, service: AdoptionService | undefined) => void;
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
    projectName, address, workspace, bannerMessageID, disconnected, disabled, buildBusy, showBuild,
    heading, buildTitle, buildAddress, buildVerdict, building, missingAgreementTitle, agreementRow,
    included, waitingAgreements, preparingAgreements, setAsideAgreements, buildDetails, buildDesign,
    testFindings, testFindingsError, buildError, buildOutcome, refusedStart, refusedAgreement,
    mergedDesign, verdict, verdictError, verdictActionError, verdictPending, onSelectVerdictSetAside,
    onMergeVerdict, onCheckTargetAgain, selected, subjectError, proposalError, proposalPending,
    currentChangeID, questionDraft, unsentAnswer, onDraftAnswer, historyButton, exportAgreed,
    documentDrafts, buildLaunchDraft, onChangeBuildLaunchChoice, onChangeBuildLaunchPermissions,
    onAgreeProposal, onUpdateProposal, waking, wakeMessage, startingSavedBrief,
    startSavedBriefMessage, savedServiceChoices, onChangeSavedService, onStartSavedBrief,
    onSendBrief, composer, adoption,
    serviceTitles, singleServiceKey, agents, companion, onNavigate, onRefresh, onRender, onUpdateBuild,
  } = props;

  const { team, waiting } = workspace;
  const workspaceAdoption = workspace.adoption;
  const activeRepair = isActiveTestRepair(workspace.test_repair) ? workspace.test_repair : undefined;
  const repairRole = team.roles.find((role) => role.role === "test_repair" && role.has_terminal);
  const repairAttentionTerminal = repairRole !== undefined &&
    (repairRole.state === "needs_you" || repairRole.state === "error" ||
      (repairRole.attention !== "none" && repairRole.attention !== "unknown"))
    ? {
        detail: repairRole.state === "error"
          ? "The Test repair worker stopped with an error. Open its terminal to inspect."
          : `Test repair worker: ${describeRoleAttention(repairRole.attention)}.`,
        onOpen: () => agents.openTerminal(repairRole),
      }
    : undefined;
  const showAdoptionPanel = workspaceAdoption !== undefined && !isUnblockedNewWorkspace(workspaceAdoption);
  const adoptionLeadsHome = activeRepair !== undefined || (workspaceAdoption !== undefined &&
    (workspaceAdoption.next === "resolve_findings" || workspaceAdoption.next === "fix_tests"));
  const renderAdoptionPanel = (primaryBaselineAction: boolean, options?: AdoptionCardsOptions) =>
    !showAdoptionPanel && activeRepair === undefined ? undefined : (
      <WorkspaceAdoptionCards
        workspaceAdoption={workspaceAdoption}
        testRepair={workspace.test_repair}
        adoption={adoption}
        disabled={disabled}
        primaryBaselineAction={primaryBaselineAction}
        options={options}
        attentionTerminal={repairAttentionTerminal}
        onRefresh={onRefresh}
      />
    );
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
  const channelActivity = (
    <BuildChannelActivity
      messages={activityMessages}
      roles={team.roles}
      serviceTitles={serviceTitles}
      singleServiceKey={singleServiceKey}
      agentsChannelOpen={agentsChannelOpen}
      onOpenChannel={agents.openChannel}
      onOpenTerminal={agents.openTerminal}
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
        onOpenChannel={agents.openChannel}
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
    return (
      <ProjectHome
        projectName={projectName}
        workspace={workspace}
        adoptionFirst={adoptionLeadsHome}
        adoptionPanel={renderAdoptionPanel(false, {
          hideServiceNotice: homeShowsServiceChoice,
          placement: adoptionLeadsHome ? "above" : "below",
        })}
        composer={isUnsupportedRepository(workspaceAdoption) ? null : composer}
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
            walk={{ ...agreedPosition, proposal: { revision, walk: { kind: "scope" } } }}
            document={{ ...agreedPosition, proposal: { revision, design: { kind: "document" } } }}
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
      proposal: { revision: openBuild.request_revision, design },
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
        proposal: { revision: openBuild.request_revision, walk: { kind: "flow", flowKey: flow.key } },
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
            walk={{ kind: "change", id: openBuild.change_id, proposal: { revision: openBuild.request_revision, walk: { kind: "scope" } } }}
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

  if (address.kind === "change" && address.proposal?.design !== undefined && selected?.earlierDesign !== undefined) {
    const position = address.proposal.design;
    const newerRevision = successor?.request_revision ?? card?.request_revision;
    return (
      <InspectView
        snapshot={selected.earlierDesign}
        position={position}
        historical
        exportAgreed={exportAgreed}
        subject={{ title: "Earlier design", changeID: address.id, revision: address.proposal.revision }}
        onNavigate={(next) => onNavigate(next, selected)}
        documentHistory={
          <>
            {position.kind !== "document" || newerRevision === undefined ? null : (
              <WorkspaceLink
                address={{ kind: "change", id: address.id, proposal: { revision: newerRevision, design: position } }}
                onNavigate={(next) => onNavigate(next, selected)}
              >
                Open current design
              </WorkspaceLink>
            )}
            {historyButton}
          </>
        }
      />
    );
  }

  if (address.kind === "change" && selected?.design !== undefined) {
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
    const proposalDisabled = disabled || proposalPending || buildBusy || subjectError !== null;
    const currentDesign = requestRevision === (savedCard?.proposed_revision?.request_revision ?? savedCard?.request_revision);
    const readyProposal = workspace.ready_proposals.some((proposal) =>
      proposal.change_id === changeID && proposal.request_revision === requestRevision);
    const replacingBuild = target?.agreements.some((member) => member.change_id === changeID) === true;
    const updateBlocker = design.snapshot.agreement?.blockers.find(({ kind }) => kind === "pending_design_updates");
    const documentEditing: DocumentEditing | undefined = !currentDesign || changeUpdates === undefined ||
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
          snapshot={design.snapshot}
          position={address.proposal.design}
          onNavigate={(nextAddress) => onNavigate(nextAddress, selected)}
          documentEditing={documentEditing}
          documentHistory={historyButton}
          exportAgreed={exportAgreed}
          onDocumentQuestion={(file, passage) => companion.openDesignNote(changeID, passage, {
            kind: "document",
            location: workspaceURL({ kind: "change", id: changeID, proposal: { revision: requestRevision, design: { kind: "document", file } } }),
          })}
          subject={{ title: design.revision.summary, changeID, revision: requestRevision }}
        />
      );
    }
    if (walk !== undefined) {
      return (
        <WalkView
          key={requestRevision}
          changeID={changeID}
          revision={requestRevision}
          position={walk}
          exportAgreed={exportAgreed}
          flows={walk.kind === "flow" && !walkFlowKeys.has(walk.flowKey) ? design.snapshot.flows : walkFlows}
          snapshot={design.snapshot}
          agreement={(closing) => <ProposalAgreement {...agreement} prominent={closing} />}
          disabled={proposalDisabled}
          note={inlineNote === null ? sentNote === null ? undefined : (
            <SentWalkCorrection words={sentNote.words} onOpenChannel={agents.openChannel} />
          ) : (
            <WalkCorrection
              subject={inlineNote.subject}
              words={inlineNote.words}
              error={inlineNote.error}
              saving={companionState.sendingDesignNote}
              disabled={proposalDisabled}
              onWords={companion.draftDesignNote}
              onCancel={companion.closeDesignNote}
              onSend={() => void companion.sendDesignNote()}
            />
          )}
          onNavigate={(nextAddress) => onNavigate(nextAddress, selected)}
          onCorrect={(subject) => companion.openDesignNote(
            changeID,
            subject,
            walkLocation === undefined || walk.kind !== "flow" ? undefined : { kind: "walk", location: walkLocation, flowKey: walk.flowKey },
          )}
        />
      );
    }
    return (
      <ProposalView
        key={requestRevision}
        changeID={changeID}
        revision={design.revision}
        snapshot={design.snapshot}
        updateNotice={updateBlocker === undefined ? undefined : (
          <div className="workspace-actions" role="status">
            <strong>{updateBlocker.message}</strong>
            {historyButton}
          </div>
        )}
        decisionKey={address.proposal?.decision}
        questionsToAnswer={questionsToAnswer}
        original={<OriginalBrief brief={brief} />}
        activity={channelActivity}
        boundary={boundary === undefined ? undefined : renderMessageMarkdown(boundary)}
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
        onOpenCurrent={!disabled && (subjectError !== null || (savedCard?.proposed_revision !== undefined &&
          requestRevision !== savedCard.proposed_revision.request_revision)) ? () => onNavigate({ kind: "change", id: changeID }) : undefined}
        onOpenAgreed={savedCard?.status === "confirmed" && requestRevision !== savedCard.request_revision ? () => onNavigate({
          kind: "change", id: changeID, proposal: { revision: savedCard.request_revision },
        }) : undefined}
        onDecision={(decision) => onNavigate({ kind: "change", id: changeID, proposal: { revision: requestRevision, decision } }, selected)}
        onAnswer={(key, answer, fromFlow) => {
          if (fromFlow) {
            onUpdateProposal("answer_decision", {
              change_id: changeID, request_revision: requestRevision, decision_key: key, answer,
            }, next);
          } else {
            onUpdateProposal("send_team_message", {
              to: "guide",
              text: answer.value,
              context: {
                type: "revise_answers",
                value: { change_id: changeID, request_revision: requestRevision, answers: { [key]: answer.value } },
              },
            }, next);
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

  if (selected?.brief && (subjectError === null || disconnected)) {
    const briefRecord = selected.brief;
    const changeID = briefRecord.change_id;
    const currentCommit = workspaceAdoption?.repository.commit;
    const showSavedService = briefRecord.action === "start" && workspaceAdoption !== undefined && needsServiceChoice(workspaceAdoption);
    const chosenSavedService = savedServiceChoices[changeID] ?? briefRecord.delivery?.service;
    const resolvedSavedService = showSavedService && workspaceAdoption !== undefined
      ? resolveServiceSelection(workspaceAdoption.repository.main_packages, chosenSavedService)
      : undefined;
    const canStartSaved = briefRecord.action === "start" && currentCommit !== undefined;
    const staleSavedBrief = briefRecord.delivery !== undefined && currentCommit !== undefined &&
      briefRecord.delivery.commit !== currentCommit;
    return (
      <BriefView
        key={changeID}
        brief={briefRecord}
        adoption={workspaceAdoption}
        testRepair={workspace.test_repair}
        adoptionPanel={renderAdoptionPanel(!canStartSaved, {
          hideServiceNotice: showSavedService || briefRecord.delivery?.service !== undefined,
          requestSaved: true,
          placement: canStartSaved ? "below" : "above",
        })}
        savedServiceSelector={showSavedService && workspaceAdoption !== undefined ? (
          <ServiceChoiceSection
            mainPackages={workspaceAdoption.repository.main_packages}
            value={chosenSavedService}
            disabled={disabled || subjectError !== null || startingSavedBrief}
            omitHeading={!staleSavedBrief}
            embedded
            onChange={(service) => onChangeSavedService(changeID, service)}
          />
        ) : undefined}
        team={team}
        messages={activityMessages}
        disabled={disabled || subjectError !== null}
        sending={waking}
        message={wakeMessage}
        startingSaved={startingSavedBrief}
        startSavedMessage={startSavedBriefMessage}
        activeNote={companionState.designNote}
        sendingNote={companionState.sendingDesignNote}
        agentsChannelOpen={agentsChannelOpen}
        onSend={() => onSendBrief(changeID)}
        onStartSaved={canStartSaved ? () => onStartSavedBrief(changeID, currentCommit, resolvedSavedService) : undefined}
        onCorrect={(subject) => companion.openDesignNote(changeID, subject)}
        onDraftNote={companion.draftDesignNote}
        onCancelNote={companion.closeDesignNote}
        onSendNote={() => void companion.sendDesignNote()}
        onOpenChannel={agents.openChannel}
        onOpenTerminal={agents.openTerminal}
        onReplyMessage={(message) => agents.replyToMessage(message, team.roles)}
      />
    );
  }

  return (
    <WorkspaceStage>
      {subjectError === null ? <p>Opening change…</p> : (
        <>
          <h1>This change’s design could not be read.</h1>
          <p role="alert">{subjectError}</p>
          {unsentAnswer === "" ? null : (
            <label>Unsent answer<Textarea value={unsentAnswer} readOnly rows={3} /></label>
          )}
          <div className="workspace-actions">
            <Button variant="primary" onClick={onRefresh} disabled={disabled}>Retry</Button>
            {currentChangeID !== null && address.kind === "change" && address.proposal !== undefined ? (
              <Button variant="secondary" onClick={() => onNavigate({ kind: "change", id: currentChangeID })}>
                Open current proposal
              </Button>
            ) : null}
            <Button variant="ghost" onClick={() => agents.askArchitect({ changeID: currentChangeID, error: subjectError })}>
              Ask Architect to repair
            </Button>
          </div>
        </>
      )}
    </WorkspaceStage>
  );
}
