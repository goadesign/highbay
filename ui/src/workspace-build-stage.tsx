// WorkspaceBuildStage binds the active build target, per-service Builder roles,
// Tester progress, and verification status into BuildView without duplicating
// worker rows across the stage banner or channel heartbeat footer.
import React from "react";
import type { DesignPosition, WorkspaceAddress } from "./domain/journey";
import {
  activeAutoVerifyFailure, agreementKey, buildPipelineSteps, buildPreparationSteps, buildServices,
  buildStageWorkers, buildWorkerName, builderRoleForSlice, scopedBlockedRoleDetail,
} from "./features/build/build-model";
import {
  AgreedBuildDesign, BuildChannelActivity, BuildTestFindings, BuildView, type BuildAgreementRow,
} from "./features/build/build-view";
import type {
  BuildAgreement, ChangeBuild, StudioSnapshot, TestFindings, WorkspaceOverview,
} from "./types";
import type { AgentsController } from "./workspace-agents-controller";
import type { CompanionController } from "./workspace-companion-controller";
import type { BuildOperation } from "./workspace-route";
import { WorkspaceLink, WorkspaceStage } from "./ui";

export interface WorkspaceBuildStageProps {
  workspace: WorkspaceOverview;
  heading?: string;
  buildTitle: string;
  buildAddress: WorkspaceAddress;
  buildVerdict?: WorkspaceAddress;
  missingAgreementTitle: boolean;
  agreementRow: (agreement: BuildAgreement) => BuildAgreementRow;
  included: readonly BuildAgreementRow[];
  waitingAgreements: readonly BuildAgreementRow[];
  buildDetails: ChangeBuild["build"] | null;
  buildDesign?: { targetID: string; snapshot: StudioSnapshot } | null;
  testFindings?: TestFindings | null;
  testFindingsError?: string;
  buildError?: string;
  subjectError: string | null;
  buildBusy: boolean;
  disconnected: boolean;
  bannerMessageID?: string;
  agents: AgentsController;
  companion: CompanionController;
  serviceTitles: ReadonlyMap<string, string>;
  singleServiceKey?: string;
  onNavigate: (address: WorkspaceAddress) => void;
  onRefresh: () => void;
  onUpdateBuild: (operation: BuildOperation) => void;
}

export function WorkspaceBuildStage({
  workspace, heading, buildTitle, buildVerdict, missingAgreementTitle, agreementRow,
  included, waitingAgreements, buildDetails, buildDesign, testFindings, testFindingsError,
  buildError, subjectError, buildBusy, disconnected, bannerMessageID, agents, companion,
  serviceTitles, singleServiceKey, onNavigate, onRefresh, onUpdateBuild,
}: WorkspaceBuildStageProps) {
  const team = workspace.team;
  const agentsState = agents.state;
  const openBuild = workspace.open_build;
  const targetProgress = openBuild?.target_progress;
  const assembledCommit = targetProgress?.assembled_commit;
  const readyAgreements = workspace.ready_agreements;
  const agentsChannelOpen = agentsState.open && agentsState.tab === "channel";
  const activityMessages = team.recent_messages.filter((item) => item.id !== bannerMessageID);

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
          offline={disconnected}
          notice={buildError ?? subjectError ?? undefined}
          activity={
            <BuildChannelActivity
              messages={activityMessages}
              roles={team.roles}
              offline={disconnected}
              serviceTitles={serviceTitles}
              singleServiceKey={singleServiceKey}
              agentsChannelOpen={agentsChannelOpen}
              onOpenChannel={agents.openChannel}
              onFocusAgent={(role, id) => agents.focusAgentInChannel(role, id, team.recent_messages)}
              visibleTerminalHandle={agentsState.visibleTerminalHandle}
              onToggleTerminal={agents.toggleTerminal}
              onReplyMessage={(message) => agents.replyToMessage(message, team.roles)}
            />
          }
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

  const { target: activeTarget, paused, setup, worker_blockers, verification } = targetProgress;
  const buildChangeIDs = new Set(activeTarget.agreements.map((item) => item.change_id));
  const attachedWorkers = targetProgress.running_attached_workers.map(buildWorkerName);
  const unavailableWorkers = worker_blockers
    .filter(({ blocker }) => blocker.kind !== "attached_attention")
    .map(({ worker }) => buildWorkerName(worker));
  const unavailableNames = new Intl.ListFormat("en").format(unavailableWorkers);
  const autoVerifyFailure = activeAutoVerifyFailure(targetProgress);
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
  } : autoVerifyFailure !== undefined ? {
    reason: `Automatic verification could not start: ${autoVerifyFailure.reason}`,
    action: "Run verification now",
    recover: () => onUpdateBuild({ operation: "verify_build_target", payload: { target_id: activeTarget.id } }),
  } : undefined;

  const evaluation = buildDesign?.targetID === activeTarget.id ? buildDesign.snapshot : undefined;
  const evaluatedServices = new Map(evaluation?.service_contracts.map((service) => [service.service_key, service]));
  const designAddress = (design: DesignPosition): WorkspaceAddress => ({
    kind: "change",
    id: openBuild.change_id,
    proposal: { revision: openBuild.request_revision, saved: true, design },
  });
  const rawServices = buildServices(targetProgress, buildDetails);
  const services = rawServices.map((row) => {
    const service = evaluatedServices.get(row.id);
    const viewKey = evaluation?.services_views[0]?.view_key;
    const builder = builderRoleForSlice(team.roles, row, rawServices.length);
    const blocked = !row.checked && !row.attention && !paused
      ? scopedBlockedRoleDetail(builder, buildChangeIDs)
      : undefined;
    return {
      ...row,
      detail: blocked ?? row.detail,
      active: blocked === undefined ? row.active : false,
      attention: blocked !== undefined || row.attention,
      title: service?.title ?? row.title,
      address: service?.container_key === undefined || viewKey === undefined
        ? undefined
        : designAddress({ kind: "architecture", viewKey, selection: service.container_key }),
      builder,
    };
  });
  const {
    currentDetails, usesTester, testerStatus, testerRole, inlineWorkerHandles,
  } = buildStageWorkers(targetProgress, buildDetails, team.roles, services);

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
  const verificationRunning = verification?.latest_attempt.state === "running";

  return (
    <BuildView
      heading={heading}
      pipelineSteps={buildPipelineSteps(openBuild, targetProgress, currentDetails, usesTester, {
        services,
        testerRole,
        roles: team.roles,
      })}
      preparationSteps={buildPreparationSteps(targetProgress)}
      services={services}
      testerStatus={testerStatus}
      testerRole={testerRole}
      workChangeIDs={buildChangeIDs}
      verificationRunning={verificationRunning}
      verificationStartedAt={verificationRunning ? verification?.latest_attempt.accepted_at : undefined}
      proposals={proposals}
      included={included}
      waiting={waitingAgreements}
      onNavigate={onNavigate}
      offline={disconnected}
      serviceTitles={serviceTitles}
      singleServiceKey={singleServiceKey}
      onFocusAgent={(role) => agents.focusAgentInChannel(role, undefined, team.recent_messages)}
      busy={buildBusy}
      verdict={buildVerdict}
      onTry={assembledCommit === undefined ? undefined : () => companion.openLiveTrial({
        candidate_commit: assembledCommit, target_id: activeTarget.id,
      }, true)}
      notice={buildError ?? subjectError ?? undefined}
      activity={
        <BuildChannelActivity
          messages={activityMessages}
          roles={team.roles}
          omitHeartbeatHandles={inlineWorkerHandles}
          offline={disconnected}
          serviceTitles={serviceTitles}
          singleServiceKey={singleServiceKey}
          agentsChannelOpen={agentsChannelOpen}
          onOpenChannel={agents.openChannel}
          onFocusAgent={(role, id) => agents.focusAgentInChannel(role, id, team.recent_messages)}
          visibleTerminalHandle={agentsState.visibleTerminalHandle}
          onToggleTerminal={agents.toggleTerminal}
          onReplyMessage={(message) => agents.replyToMessage(message, team.roles)}
        />
      }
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
          onMessageTester={() => {
            if (testerRole !== undefined) agents.focusAgentInChannel(testerRole, undefined, team.recent_messages);
            else agents.openChannel();
          }}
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
