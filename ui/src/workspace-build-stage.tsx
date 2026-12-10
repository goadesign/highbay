// WorkspaceBuildStage binds the active build target, per-service Builder roles,
// Tester progress, server worker blockers, and persistent verification attempts
// into the List-Detail BuildView.
import React from "react";
import type { DesignPosition, WorkspaceAddress } from "./domain/journey";
import {
  formatSenderName, roleAttentionKind, serverRoleAttentionByHandle,
} from "./domain/roles";
import {
  activeAutoVerifyFailure, agreementKey, buildPreparationSteps, buildServices,
  buildStageWorkers, buildWorkerName, builderRoleForSlice, describeWorkerBlocker,
  workerBlockerForService, workerBlockerForTester,
} from "./features/build/build-model";
import {
  AgreedBuildDesign, BuildTestFindings, BuildView, type BuildAgreementRow, type WorkerAttentionPrompt,
} from "./features/build/build-view";
import type {
  BuildAgreement, ChangeBuild, StudioSnapshot, TestFindings, WorkspaceOverview,
} from "./types";
import type { AgentsController } from "./workspace-agents-controller";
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
  agents: AgentsController;
  serviceTitles: ReadonlyMap<string, string>;
  singleServiceKey?: string;
  onPauseBuild?: () => void;
  onNavigate: (address: WorkspaceAddress) => void;
  onRefresh: () => void;
  onUpdateBuild: (operation: BuildOperation) => void;
}

export function WorkspaceBuildStage({
  workspace, heading, buildTitle, buildVerdict, missingAgreementTitle, agreementRow,
  included, waitingAgreements, buildDetails, buildDesign, testFindings, testFindingsError,
  buildError, subjectError, buildBusy, disconnected, agents,
  serviceTitles, singleServiceKey, onPauseBuild, onNavigate, onRefresh, onUpdateBuild,
}: WorkspaceBuildStageProps) {
  const team = workspace.team;
  const openBuild = workspace.open_build;
  const targetProgress = openBuild?.target_progress;
  const readyAgreements = workspace.ready_agreements;

  if (targetProgress === undefined || openBuild === undefined || heading === undefined) {
    const pendingAgreements = openBuild === undefined ? [] : [openBuild];
    if (pendingAgreements.length > 0) {
      return (
        <BuildView
          heading="Preparing the build"
          phase="preparing"
          services={[]}
          proposals={[]}
          included={pendingAgreements.map(agreementRow)}
          waiting={waitingAgreements}
          onNavigate={onNavigate}
          busy={buildBusy}
          offline={disconnected}
          notice={buildError ?? subjectError ?? undefined}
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

  const { target: activeTarget, paused, phase, setup, worker_blockers, verification } = targetProgress;
  const buildChangeIDs = new Set(activeTarget.agreements.map((item) => item.change_id));
  const attachedWorkers = targetProgress.running_attached_workers.map((worker) => buildWorkerName(worker, serviceTitles));
  const startableBlockers = worker_blockers.filter(({ blocker }) => blocker.kind !== "needs_attention");
  const unavailableNames = new Intl.ListFormat("en").format(
    startableBlockers.map(({ worker }) => buildWorkerName(worker, serviceTitles)),
  );
  const autoVerifyFailure = activeAutoVerifyFailure(targetProgress);
  const startWorkers = () => onUpdateBuild({ operation: "start_build_workers", payload: { target_id: activeTarget.id } });
  const verifyNow = () => onUpdateBuild({ operation: "verify_build_target", payload: { target_id: activeTarget.id } });
  const recovery = missingAgreementTitle ? {
    reason: "Highbay could not read all saved agreement titles.",
    action: "Retry reading agreements",
    recover: onRefresh,
  } : setup.progress.state === "stopped" ? {
    reason: setup.progress.reason,
    action: "Retry build setup",
    recover: () => onUpdateBuild({ operation: "finish_build_setup", payload: { target_id: activeTarget.id } }),
  } : startableBlockers.length > 0 && !paused ? {
    reason: `${unavailableNames} ${startableBlockers.length === 1 ? "is" : "are"} unavailable.`,
    action: "Start the agents",
    recover: startWorkers,
  } : autoVerifyFailure !== undefined ? {
    reason: `Automatic verification could not start: ${autoVerifyFailure.reason}`,
    action: "Run verification now",
    recover: verifyNow,
  } : undefined;

  // Surface every managed or attached worker waiting on human input with its
  // own Open terminal action inside BuildDetailBlockers (both active build
  // blockers and finished workers asking for permission, e.g. Try it live) so
  // BuildView stays vertically stable with zero top-banner jumps.
  const roleAttention = serverRoleAttentionByHandle(workspace.waiting);
  const blockerPrompts: WorkerAttentionPrompt[] = paused
    ? []
    : worker_blockers
        .filter(({ blocker }) => blocker.kind === "needs_attention")
        .map((item) => {
          const role = team.roles.find((candidate) => candidate.handle === item.worker.handle);
          return {
            key: `${item.worker.role}:${item.worker.service_key ?? ""}:${item.worker.handle}`,
            message: describeWorkerBlocker(item, serviceTitles),
            role,
          };
        });
  const coveredHandles = new Set(worker_blockers.map((item) => item.worker.handle));
  const extraPrompts: WorkerAttentionPrompt[] = paused
    ? []
    : team.roles.flatMap((role) => {
        if ((role.role !== "builder" && role.role !== "test_writer") || coveredHandles.has(role.handle)) {
          return [];
        }
        const kind = roleAttentionKind(role, roleAttention);
        if (kind === undefined || kind === "error") return [];
        const name = formatSenderName(role.role, role.service_key, serviceTitles, singleServiceKey);
        const detail = kind === "permission"
          ? `${name} is waiting for permission in its terminal.`
          : kind === "auth"
            ? `${name} is waiting for sign-in in its terminal.`
            : kind === "question"
              ? `${name} is waiting for your answer in its terminal.`
              : kind === "silent"
                ? `${name} is not responding in its terminal.`
                : `${name} needs your input in its terminal.`;
        return [{
          key: `${role.role}:${role.service_key ?? ""}:${role.handle}`,
          message: detail,
          role,
        }];
      });
  const attentionPrompts: WorkerAttentionPrompt[] = [...blockerPrompts, ...extraPrompts];

  const evaluation = buildDesign?.targetID === activeTarget.id ? buildDesign.snapshot : undefined;
  const evaluatedServices = new Map(evaluation?.service_contracts.map((service) => [service.service_key, service]));
  const flowTitleCounts = new Map<string, number>();
  for (const flow of evaluation?.flows ?? []) {
    flowTitleCounts.set(flow.title, (flowTitleCounts.get(flow.title) ?? 0) + 1);
  }
  const areaTitles = new Map(evaluation?.areas.map((area) => [area.key, area.title]));
  const serviceByContainer = new Map<string, string>();
  for (const contract of evaluation?.service_contracts ?? []) {
    if (contract.container_key !== undefined) {
      serviceByContainer.set(contract.container_key, contract.service_key);
    }
  }
  const areaServices = new Map<string, string>();
  for (const area of evaluation?.areas ?? []) {
    const svc = area.container_key === undefined ? undefined : serviceByContainer.get(area.container_key);
    if (svc !== undefined) areaServices.set(area.key, svc);
  }
  const flowLabels = new Map<string, string>();
  const flowServices = new Map<string, ReadonlySet<string>>();
  for (const flow of evaluation?.flows ?? []) {
    const touched = new Set<string>();
    for (const step of flow.steps) {
      for (const call of step.calls) {
        if (call.service_key !== "") touched.add(call.service_key);
      }
      if (step.area_key !== undefined) {
        const svc = areaServices.get(step.area_key);
        if (svc !== undefined) touched.add(svc);
      }
    }
    if (touched.size > 0) flowServices.set(flow.key, touched);
    const firstSvc = touched.values().next().value;
    const areaKey = flow.steps.find((step) => step.area_key !== undefined)?.area_key;
    const qualifier = firstSvc !== undefined
      ? (serviceTitles.get(firstSvc) ?? firstSvc)
      : (areaKey !== undefined ? areaTitles.get(areaKey) : undefined);
    if ((flowTitleCounts.get(flow.title) ?? 0) > 1 && qualifier !== undefined && qualifier !== "") {
      flowLabels.set(flow.key, `${qualifier} · ${flow.title}`);
    } else {
      flowLabels.set(flow.key, flow.title);
    }
  }
  const loadingSlices = setup.progress.state === "ready" &&
    buildDetails === null &&
    buildError === undefined &&
    subjectError === null &&
    (openBuild.total_slices ?? 0) > 0;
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
    const rawBlocker = paused ? undefined : workerBlockerForService(worker_blockers, row.id, row.workerHandle);
    const blocker = rawBlocker !== undefined && (rawBlocker.blocker.kind === "needs_attention" || !row.checked)
      ? rawBlocker : undefined;
    return {
      ...row,
      title: service?.title ?? row.title,
      address: service?.container_key === undefined || viewKey === undefined
        ? undefined
        : designAddress({ kind: "architecture", viewKey, selection: service.container_key }),
      builder,
      blocker,
    };
  });
  const {
    currentDetails, testerStatus, testerRole,
  } = buildStageWorkers(targetProgress, buildDetails, team.roles);
  const testerBlocker = testerStatus?.ready ? undefined : workerBlockerForTester(worker_blockers);

  const agreedFlowKeys = new Set(evaluation?.proposal_flow_keys);
  const agreedFlows = evaluation?.flows.filter((flow) => agreedFlowKeys.has(flow.key)).map((flow) => ({
    id: flow.key,
    story: flow.story,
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

  return (
    <BuildView
      targetID={activeTarget.id}
      heading={heading}
      phase={phase}
      paused={paused}
      preparationSteps={buildPreparationSteps(targetProgress)}
      loadingSlices={loadingSlices}
      services={services}
      testerStatus={testerStatus}
      testerRole={testerRole}
      testerBlocker={testerBlocker}
      verification={verification}
      autoVerifyFailure={autoVerifyFailure}
      attentionPrompts={attentionPrompts}
      workChangeIDs={buildChangeIDs}
      proposals={proposals}
      included={included}
      waiting={waitingAgreements}
      onNavigate={onNavigate}
      offline={disconnected}
      serviceTitles={serviceTitles}
      flowLabels={flowLabels}
      flowServices={flowServices}
      singleServiceKey={singleServiceKey}
      onFocusAgent={(role) => agents.focusAgentInChannel(role, undefined, team.recent_messages)}
      onOpenTerminal={(role) => agents.openTerminal(role)}
      onVerifyNow={verifyNow}
      busy={buildBusy}
      verdict={buildVerdict}
      notice={buildError ?? subjectError ?? undefined}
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
        pause: onPauseBuild !== undefined && !missingAgreementTitle ? onPauseBuild : undefined,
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
