// WorkspaceBuildStage binds the active build target, per-service Builder roles,
// Tester progress, server worker blockers, and persistent verification attempts
// into the List-Detail BuildView.
import React, { useEffect, useRef } from "react";
import { changeRevisionKey, type BuildAddress, type DesignPosition, type WorkspaceAddress } from "./domain/journey";
import { serviceBuilderTitle } from "./domain/roles";
import { startupActionForTarget } from "./domain/service-startup";
import type { BuildFlowLabel } from "./features/build/build-detail";
import {
  activeAutoVerifyFailure, buildPreparationSteps,
  buildWorkerName, isStartableBlocker, serviceFilesSource, type buildStageWork,
} from "./features/build/build-model";
import {
  AgreedBuildDesign, BuildTestFindings, BuildView, type BuildAgreementRow, type BuildWaitingAction,
} from "./features/build/build-view";
import type { SetAsideSelection } from "./features/build/set-aside-dialog";
import { ServiceFilesPane } from "./features/build/service-files";
import type {
  BuildAgreement, StudioSnapshot, TestFindings, WorkspaceOverview,
} from "./types";
import type { AgentsController } from "./workspace-agents-controller";
import { CheckNotice } from "./workspace-adoption-cards";
import type { AdoptionController } from "./workspace-adoption-controller";
import type {
  BuildOperation, BuildRunActionState, ProposalArrival, WorkspaceActionAvailability, WorkspaceRequest,
} from "./workspace-route";
import { ExternalBranchRecoveryLink, WorkspaceLink, WorkspaceStage } from "./ui";
import type { BuildErrorNotice } from "./workspace-build-admission";
import { pressNoticeText, type BuildPressNotice } from "./workspace-build-unconfirmed";
import { WorkspaceTesterCheck } from "./workspace-tester-check";
import { WorkspaceCopyUpdates, type OpenCopyUpdateReview } from "./workspace-copy-updates";

export interface WorkspaceBuildStageProps {
  workspace: WorkspaceOverview;
  draftScope: string;
  projectName?: string;
  buildFocus?: BuildAddress;
  addWaiting?: BuildWaitingAction;
  proposalArrival?: ProposalArrival;
  heading?: string;
  buildAddress: WorkspaceAddress;
  buildVerdict?: WorkspaceAddress;
  missingAgreementTitle: boolean;
  agreementRow: (agreement: BuildAgreement) => BuildAgreementRow;
  included: readonly BuildAgreementRow[];
  waitingAgreements: readonly BuildAgreementRow[];
  work: ReturnType<typeof buildStageWork>;
  buildDesign?: { targetID: string; snapshot: StudioSnapshot } | null;
  testFindings?: TestFindings | null;
  testFindingsError?: string;
  buildError?: BuildErrorNotice;
  // buildPress is the notice for the last press of Retry build setup or
  // Check again, shown beside the setup or the review it named.
  buildPress?: BuildPressNotice;
  // pendingBuild is the person's build press whose reply is outstanding: its
  // control stays focusable and reads as busy.
  pendingBuild?: BuildOperation;
  subjectError: string | null;
  // actionAvailability is the workspace's action availability, for actions
  // that are not Build operations, such as a working copy review.
  actionAvailability: WorkspaceActionAvailability;
  buildAvailability: WorkspaceActionAvailability;
  buildRunAction: BuildRunActionState;
  disconnected: boolean;
  agents: AgentsController;
  serviceTitles: ReadonlyMap<string, string>;
  singleServiceKey?: string;
  onPauseBuild?: () => void;
  // openCopyReview opens the page's working copy review, which stays open
  // when the build ends under it.
  openCopyReview: OpenCopyUpdateReview;
  onNavigate: (address: WorkspaceAddress) => void;
  onRefresh: () => void;
  adoption: AdoptionController;
  request: WorkspaceRequest;
  onUpdateBuild: (operation: BuildOperation) => void;
  // onSetAside opens the page's Set aside confirmation for a request's row.
  onSetAside: (selection: SetAsideSelection) => void;
}

// WorkspaceBuildStage shows the open build, the build being prepared, or
// that the build ended. Its copy update notices open the page's review.
export function WorkspaceBuildStage({
  workspace, draftScope, projectName, buildFocus, addWaiting, proposalArrival, heading, buildVerdict,
  missingAgreementTitle, agreementRow,
  included, waitingAgreements, work, buildDesign, testFindings, testFindingsError,
  buildError, buildPress, pendingBuild, subjectError, actionAvailability, buildAvailability, buildRunAction, disconnected, agents,
  serviceTitles, singleServiceKey, onPauseBuild, onNavigate, onRefresh, adoption, request, onUpdateBuild,
  openCopyReview, onSetAside,
}: WorkspaceBuildStageProps) {
  const team = workspace.team;
  const openBuild = workspace.open_build;
  // build is the open numbered Build's exact started_at text, which only a
  // new numbered Build changes (a successor target keeps it). BuildView is
  // keyed by it, so the row the person selected, the focus they left there
  // and the controls that opened a pane end with their Build.
  const build = openBuild?.started_at;
  // shownBuild is the last Build this stage showed. When a new numbered Build
  // replaces it, the new Build's heading takes the focus the earlier Build's
  // controls lost.
  const shownBuild = useRef(build);
  const replacedBuild = build !== undefined && shownBuild.current !== undefined && shownBuild.current !== build;
  useEffect(() => {
    if (build !== undefined) shownBuild.current = build;
  });
  const targetProgress = openBuild?.target_progress;
  const testerCheck = workspace.tester_check_recovery;
  const testerCopyUpdate = workspace.working_copy_updates.find((update) => update.role.kind === "test_writer");
  const testerCheckNotice = testerCheck === undefined ? undefined : (
    <WorkspaceTesterCheck check={testerCheck} adoption={adoption} disabled={disconnected} />
  );
  const checkAnswer = adoption.checkNotice();
  const checkNotice = checkAnswer === null ? undefined : <CheckNotice message={checkAnswer} adoption={adoption} />;
  const copyUpdates = (updates: WorkspaceOverview["working_copy_updates"], withinDetail = false) =>
    updates.length === 0 ? undefined : <WorkspaceCopyUpdates updates={updates}
      withinDetail={withinDetail} availability={actionAvailability} onOpenReview={openCopyReview} />;
  const combinedNotice = (updates: WorkspaceOverview["working_copy_updates"]) =>
    checkNotice === undefined ? copyUpdates(updates) : <>{copyUpdates(updates)}{checkNotice}</>;

  const buildNotice = buildError === undefined ? (subjectError ?? undefined) : (
    <>{buildError.message}{buildError.externalBranchRecovery ? <>{" "}<ExternalBranchRecoveryLink /></> : null}</>
  );

  if (targetProgress === undefined || openBuild === undefined || heading === undefined || work === undefined) {
    const pendingAgreements = openBuild === undefined ? [] : [openBuild];
    if (pendingAgreements.length > 0) {
      return (
        <BuildView
          key={build}
          replacedBuild={replacedBuild}
          targetID={openBuild?.change_id}
          heading="Preparing the build"
          phase="preparing"
          services={[]}
          proposals={[]}
          included={pendingAgreements.map(agreementRow)}
          waiting={waitingAgreements}
          buildFocus={buildFocus}
          onNavigate={onNavigate}
          availability={buildAvailability}
          actionAvailability={actionAvailability}
          offline={disconnected}
          checkNotice={combinedNotice(workspace.working_copy_updates)}
          testerRecovery={testerCheckNotice}
          notice={buildNotice}
          onSetAside={onSetAside}
        />
      );
    }
    return (
      <WorkspaceStage>
        <h1>The build is no longer open.</h1>
        {copyUpdates(workspace.working_copy_updates)}
        {checkNotice}
        {testerCheckNotice}
        <WorkspaceLink address={{ kind: "project" }} onNavigate={onNavigate}>Open project</WorkspaceLink>
      </WorkspaceStage>
    );
  }

  const { target: activeTarget, paused, phase, setup, worker_blockers, verification } = targetProgress;
  const startableBlockers = worker_blockers.filter(isStartableBlocker);
  const copyReviews = worker_blockers.flatMap(({ blocker, worker }) =>
    blocker.kind === "working_copy_review" ? [{
      review: blocker,
      worker,
      role: team.roles.find(({ handle }) => handle === worker.handle),
    }] : []);
  const unavailableNames = new Intl.ListFormat("en").format(
    startableBlockers.map(({ worker }) => buildWorkerName(worker, serviceTitles)),
  );
  const autoVerifyFailure = activeAutoVerifyFailure(targetProgress);
  const startWorkers = () => onUpdateBuild({ operation: "start_build_workers", payload: { target_id: activeTarget.id } });
  const verifyNow = () => onUpdateBuild({ operation: "verify_build_target", payload: { target_id: activeTarget.id } });
  const verificationUnreadable = phase === "verification_unreadable";
  const recovery = verificationUnreadable ? {
    reason: work.currentDetails?.approval === "evidence_unreadable"
      ? "Approved, but the verification run behind this approval can't be read. Verify again, then approve the new run."
      : "Highbay couldn’t read the latest verification result.",
    action: "Check again",
    recover: verifyNow,
  } : missingAgreementTitle ? {
    reason: "Highbay could not read all request titles.",
    action: "Retry reading request titles",
    recover: onRefresh,
  } : setup.progress.state === "stopped" ? {
    reason: setup.progress.reason,
    action: "Retry build setup",
    recover: () => onUpdateBuild({ operation: "finish_build_setup", payload: { target_id: activeTarget.id } }),
    busy: pendingBuild?.operation === "finish_build_setup" && pendingBuild.payload.target_id === activeTarget.id,
    unconfirmed: buildPress?.operation === "finish_build_setup" && buildPress.targetID === activeTarget.id
      ? pressNoticeText(buildPress, agreementRow) : undefined,
  } : startableBlockers.length > 0 && !paused ? {
    reason: `${unavailableNames} ${startableBlockers.length === 1 ? "is" : "are"} unavailable.`,
    action: "Start the agents",
    recover: startWorkers,
  } : autoVerifyFailure !== undefined ? {
    reason: `Automatic verification could not start: ${autoVerifyFailure.reason}`,
    action: "Run verification now",
    recover: verifyNow,
  } : undefined;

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
  const flowLabels = new Map<string, BuildFlowLabel>();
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
      flowLabels.set(flow.key, { title: flow.title, qualifier });
    } else {
      flowLabels.set(flow.key, { title: flow.title });
    }
  }
  const {
    currentDetails, testerStatus, testerRole, testerActivity, testerReport, testerBlocker, services: stageServices,
  } = work;
  const testerCopyHeld = testerCopyUpdate !== undefined && !testerCopyUpdate.busy;
  const testerRecovery = testerCopyUpdate === undefined ? testerCheckNotice : (
    <>{copyUpdates([testerCopyUpdate], testerStatus !== undefined)}{testerCheckNotice}</>
  );
  const shownTesterStatus = testerStatus === undefined || testerStatus.ready ? testerStatus
    : testerCopyHeld || testerCheck !== undefined ? {
      ...testerStatus, label: "Needs you", active: false, attention: true, detail: undefined, note: undefined,
    } : testerRecovery !== undefined ? {
      ...testerStatus, note: undefined,
    } : testerStatus;
  const prepareAgainNext = testerStatus?.preparation?.next.action === "prepare_again"
    ? testerStatus.preparation.next : undefined;
  const prepareTests = prepareAgainNext === undefined ? undefined : {
    busy: pendingBuild?.operation === "prepare_tests_again" &&
      pendingBuild.payload.target_id === prepareAgainNext.target_id &&
      pendingBuild.payload.attempt === prepareAgainNext.attempt,
    unconfirmed: buildPress?.operation === "prepare_tests_again" &&
      buildPress.targetID === prepareAgainNext.target_id &&
      buildPress.attempt === prepareAgainNext.attempt
      ? pressNoticeText(buildPress, agreementRow) : undefined,
    run: () => onUpdateBuild({
      operation: "prepare_tests_again",
      payload: { target_id: prepareAgainNext.target_id, attempt: prepareAgainNext.attempt },
    }),
  };
  // The files pane keeps what the person opened for the whole Build. A check
  // or a successor target of the same Build leaves it as earlier evidence,
  // and only the person opens the current source.
  const evidence = adoption.state.evidence;
  const filesEvidence = evidence?.kind === "service_files" ? evidence : undefined;
  const filesSelection = filesEvidence?.selection;
  const filesService = filesSelection === undefined ? undefined
    : stageServices.find(({ id }) => id === filesSelection.service_key);
  // Build lists services only once setup is ready and the change's details
  // are read for the current target; only then can a service be gone.
  const servicesKnown = setup.progress.state === "ready" && currentDetails !== null;
  const currentSource = filesService === undefined ? undefined : serviceFilesSource(filesService);
  const selectedSource = filesSelection?.source;
  const sourceAvailable = filesSelection?.target_id === activeTarget.id && (selectedSource?.type === "working_copy"
    ? currentSource?.type === "working_copy"
    : selectedSource?.type === "checked" && currentSource?.type === "checked" && currentSource.commit === selectedSource.commit);
  const files = filesSelection === undefined ? undefined : {
    serviceKey: filesSelection.service_key,
    pane: <ServiceFilesPane key={JSON.stringify(filesSelection)} selection={filesSelection} available={sourceAvailable}
        availability={actionAvailability}
        builder={serviceBuilderTitle(filesSelection.service_key, serviceTitles, singleServiceKey)}
        nextSource={sourceAvailable ? undefined : currentSource}
        serviceLeft={servicesKnown && filesService === undefined}
        returnFocusTo={filesEvidence?.opener}
        onOpenSource={(source) => adoption.openServiceFiles(
          { target_id: activeTarget.id, service_key: filesSelection.service_key, source }, openBuild.started_at,
          filesEvidence?.opener,
        )}
        request={request} onClose={adoption.closeEvidence} />,
  };
  const loadingSlices = setup.progress.state === "ready" &&
    currentDetails === null &&
    buildError === undefined &&
    subjectError === null &&
    (openBuild.total_slices ?? 0) > 0;
  const designAddress = (design: DesignPosition): WorkspaceAddress => ({
    kind: "change",
    id: openBuild.change_id,
    proposal: { revision: openBuild.request_revision, saved: true, design },
  });
  const services = stageServices.map((row) => {
    const service = evaluatedServices.get(row.id);
    const viewKey = evaluation?.services_views[0]?.view_key;
    const held = workspace.working_copy_updates.filter(
      (update) => update.role.kind === "builder" && update.role.service_key === row.id,
    );
    const needsOwner = !row.checked && held.some((update) => !update.busy);
    return {
      ...row,
      ...(needsOwner ? { attention: true, active: false, detail: "Needs you" } : {}),
      copyUpdate: copyUpdates(held, true),
      title: service?.title ?? row.title,
      address: service?.container_key === undefined || viewKey === undefined
        ? undefined
        : designAddress({ kind: "architecture", viewKey, selection: service.container_key }),
    };
  });
  const unmatchedUpdates = workspace.working_copy_updates.filter((update) => {
    if (update.role.kind !== "builder") return false;
    const { service_key: serviceKey } = update.role;
    return !services.some(({ id }) => id === serviceKey);
  });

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
  const readyProposals = new Set(workspace.ready_proposals.map(changeRevisionKey));
  const proposals = workspace.designing.flatMap((proposal) => {
    const revision = proposal.request_revision;
    if (revision === undefined) return [];
    const id = changeRevisionKey({ change_id: proposal.change_id, request_revision: revision });
    const deferred = proposal.deferral !== undefined;
    const replacement = activeTarget.agreements.some((item) => item.change_id === proposal.change_id);
    if (!readyProposals.has(id) && !(deferred && replacement)) return [];
    return [{
      id, title: proposal.summary, deferred, replacement,
      address: { kind: "change", id: proposal.change_id, proposal: { revision } } satisfies WorkspaceAddress,
    }];
  });
  const discarded = proposalArrival?.kind === "discarded" && proposalArrival.buildStartedAt === openBuild.started_at &&
    !workspace.designing.some((proposal) => proposal.change_id === proposalArrival.changeID) &&
    !workspace.waiting.some(({ request }) => request.type === "design_update" && request.value.change_id === proposalArrival.changeID) &&
    !workspace.activity.some(({ subject, work }) => subject.type === "change" &&
      subject.value === proposalArrival.changeID && work.some(({ actor }) => actor.type === "design_update"))
    ? { id: changeRevisionKey({ change_id: proposalArrival.changeID, request_revision: proposalArrival.revision }), title: proposalArrival.title }
    : undefined;

  return (
    <BuildView
      key={build}
      replacedBuild={replacedBuild}
      projectName={projectName}
      targetID={activeTarget.id}
      heading={heading}
      phase={phase}
      paused={paused}
      preparationSteps={buildPreparationSteps(targetProgress)}
      loadingSlices={loadingSlices}
      services={services}
      testerStatus={shownTesterStatus}
      prepareTests={prepareTests}
      checkNotice={combinedNotice(unmatchedUpdates)}
      testerRecovery={testerRecovery}
      testerRole={testerRole}
      testerActivity={testerActivity}
      testerReport={testerReport}
      testerBlocker={testerBlocker}
      verification={verification}
      verificationReplies={{
        draftScope,
        disabled: disconnected || team.chorus_status !== "connected",
        request,
        rememberPost: agents.rememberAcceptedMessage,
        viewChannel: (id, opener) => id !== undefined ? agents.focusChannelMessage(id, opener)
          : opener === undefined ? agents.openChannel() : agents.openChannelFrom(opener),
      }}
      serviceStartup={targetProgress.service_startup}
      startupAction={startupActionForTarget(workspace.waiting, activeTarget.id)}
      buildFocus={buildFocus}
      autoVerifyFailure={autoVerifyFailure}
      proposals={proposals}
      discarded={discarded}
      included={included}
      waiting={waitingAgreements}
      onSetAside={onSetAside}
      onNavigate={onNavigate}
      offline={disconnected}
      activityFocusHandle={agents.state.activityFocusHandle ?? undefined}
      onActivityFocused={agents.consumeActivityFocus}
      workerActions={{
        visibleTerminal: agents.state.visibleTerminalHandle,
        restarting: agents.state.restartRole,
        message: (role) => {
          if (role.role === "builder") agents.composeChannel({ to: "builder", serviceKey: role.service_key });
          if (role.role === "test_writer") agents.composeChannel({ to: "test_writer" });
        },
        terminal: agents.toggleTerminal,
        restart: (role) => void agents.restartTerminal(role),
        unconfirmedLaunch: agents.state.modelsOpen ? undefined : agents.unconfirmedLaunch,
      }}
      serviceTitles={serviceTitles}
      flowLabels={flowLabels}
      flowServices={flowServices}
      singleServiceKey={singleServiceKey}
      onFocusAgent={(role, opener) => agents.openAgentActivity({
        role, subject: { type: "build", value: activeTarget.id },
      }, opener)}
      onVerifyNow={verifyNow}
      onApproveStartup={(version) => onUpdateBuild({
        operation: "approve_service_startup", payload: { target_id: activeTarget.id, version },
      })}
      onMessageTester={() => agents.composeChannel({ to: "test_writer" })}
      files={files}
      onReviewFiles={(serviceKey, lastCheckPath, opener) => {
        const service = stageServices.find(({ id }) => id === serviceKey);
        const source = service === undefined ? undefined : serviceFilesSource(service);
        if (source === undefined || (lastCheckPath !== undefined && source.type !== "working_copy")) return;
        adoption.openServiceFiles({
          target_id: activeTarget.id, service_key: serviceKey,
          source: source.type === "working_copy" ? { ...source, lastCheckPath } : source,
        }, openBuild.started_at, opener);
      }}
      copyReviews={{
        targetID: activeTarget.id,
        request,
        requests: copyReviews,
        checking: pendingBuild?.operation === "check_build_working_copy" && pendingBuild.payload.target_id === activeTarget.id
          ? pendingBuild.payload.review_id : undefined,
        unconfirmed: buildPress?.operation === "check_build_working_copy" && buildPress.targetID === activeTarget.id
          ? { reviewID: buildPress.reviewID, message: pressNoticeText(buildPress, agreementRow) } : undefined,
        recheck: (reviewID) => onUpdateBuild({
          operation: "check_build_working_copy",
          payload: { target_id: activeTarget.id, review_id: reviewID },
        }),
      }}
      availability={buildAvailability}
      actionAvailability={actionAvailability}
      verdict={buildVerdict}
      notice={buildNotice}
      onRetryRead={buildError === undefined && subjectError !== null ? onRefresh : undefined}
      agreedDesign={included.length === 1 ? (
        <AgreedBuildDesign
          flows={agreedFlows}
          allFlows={designAddress({ kind: "overview" })}
          onNavigate={onNavigate}
          walk={agreedFlows[0]?.address}
          document={designAddress({ kind: "document" })}
        />
      ) : undefined}
      testFeedback={currentDetails?.test_writer.tests.state === "needs_changes" ? (
        <BuildTestFindings
          findings={testFindings?.findings ?? []}
          error={testFindingsError}
          availability={actionAvailability}
          onRetry={onRefresh}
          onMessageTester={() => {
            if (testerRole !== undefined) agents.focusAgentInChannel(testerRole, undefined, team.recent_messages);
            else agents.openChannel();
          }}
        />
      ) : undefined}
      controls={{
        pause: onPauseBuild !== undefined && !missingAgreementTitle && !verificationUnreadable ? onPauseBuild : undefined,
        resume: paused && !missingAgreementTitle && !verificationUnreadable
          ? () => onUpdateBuild({ operation: "resume_build", payload: { target_id: activeTarget.id } })
          : undefined,
        state: buildRunAction,
      }}
      recovery={recovery}
      addWaiting={addWaiting}
    />
  );
}
