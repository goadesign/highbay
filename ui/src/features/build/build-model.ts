// Build presentation reads one accepted target and the checks recorded for it.
import {
  ROLE_TITLES, describeRoleAttention, roleHasLiveWork, roleMatchesChangeScope, roleNeedsUserInput, roleOwesErrorRecovery,
} from "../../domain/roles";
import type {
  BuildAgreement, BuilderSliceProgress, BuildTargetProgress, BuildWorker, ChangeBuild, TeamRoleState,
  WorkspaceOpenBuild,
} from "../../types";

const sliceStatus: Record<BuilderSliceProgress["state"], string> = {
  queued: "Next",
  active: "Being built",
  checked: "Checked",
  needs_changes: "Changes needed after check",
};

const updateStatus: Record<NonNullable<BuilderSliceProgress["update_state"]>, string> = {
  updating: "Updating",
  rechecking: "Rechecking",
  waiting: "Waiting to pick up update",
  notified: "Messaged · waiting to pick up update",
};

// BuildTesterStatus summarizes the build's acceptance-test writer progress.
export interface BuildTesterStatus {
  state: "assigned" | "reported" | "accepted" | "needs_changes" | "could_not_run";
  label: string;
  detail?: string;
  ready: boolean;
  active: boolean;
  attention: boolean;
}

// BuildPipelineStep describes one phase in the live Build overview bar.
export interface BuildPipelineStep {
  key: "prepare" | "services" | "tests" | "verify";
  label: string;
  detail: string;
  status: "done" | "active" | "pending" | "attention";
  pulse: boolean;
}

// agreementKey keeps a saved agreement distinct from every other revision of its change.
export function agreementKey(agreement: BuildAgreement): string {
  return JSON.stringify([agreement.change_id, agreement.request_revision]);
}

// buildWorkerName shows the role and, for a Builder, its assigned service.
export function buildWorkerName({ role, service_key }: BuildWorker): string {
  return service_key === undefined ? ROLE_TITLES[role] : `${ROLE_TITLES[role]} · ${service_key}`;
}

// buildServices shows checks only when they were observed for the displayed target.
export function buildServices(target: BuildTargetProgress, saved: ChangeBuild["build"] | null) {
  if (target.setup.progress.state !== "ready" || saved?.state !== "started" ||
    saved.target_progress?.target.id !== target.target.id) return [];
  const attached = new Set(target.running_attached_workers.map((worker) => worker.service_key));
  const unavailable = new Set(target.worker_blockers
    .filter(({ blocker }) => blocker.kind !== "needs_attention")
    .map(({ worker }) => worker.service_key));
  return (saved.slices ?? []).map((slice) => {
    const onPreviousTarget = slice.adopted_target_id !== undefined && slice.adopted_target_id !== target.target.id;
    const update = slice.update_state ?? (onPreviousTarget ? "waiting" : undefined);
    let detail = sliceStatus[slice.state];
    if (slice.conflict_paths.length > 0) {
      detail = "The Builder needs to resolve conflicts";
    } else if (update !== undefined) {
      detail = updateStatus[update];
    } else if (slice.state === "active" || slice.state === "needs_changes") {
      if (target.paused) {
        detail = attached.has(slice.service_key) ? "Terminal still open" : slice.state === "active" ? "Paused" : "Needs repair";
      } else if (unavailable.has(slice.service_key)) {
        detail = slice.state === "active" ? "Builder unavailable" : "Needs repair";
      }
    }
    const checked = slice.state === "checked" && update === undefined && slice.conflict_paths.length === 0;
    const attention = slice.conflict_paths.length > 0 || slice.state === "needs_changes" ||
      (!target.paused && unavailable.has(slice.service_key) && slice.state === "active");
    const active = !checked && !attention && !target.paused &&
      (slice.state === "active" || update === "updating" || update === "rechecking");
    return {
      id: slice.service_key,
      title: slice.service_key,
      detail,
      state: slice.state,
      workerHandle: slice.worker_handle,
      conflicts: slice.conflict_paths,
      checked,
      active,
      attention,
    };
  });
}

// builderRoleForSlice resolves the live TeamRoleState assigned to one service slice.
export function builderRoleForSlice(
  roles: readonly TeamRoleState[],
  slice: { id: string; workerHandle?: string },
  sliceCount: number,
): TeamRoleState | undefined {
  const builders = roles.filter((role) => role.role === "builder");
  if (slice.workerHandle !== undefined && slice.workerHandle !== "") {
    const byHandle = builders.find((role) => role.handle === slice.workerHandle);
    if (byHandle !== undefined) return byHandle;
  }
  const byService = builders.find((role) => role.service_key === slice.id);
  if (byService !== undefined) return byService;
  return sliceCount === 1 && builders.length === 1 ? builders[0] : undefined;
}

// buildTesterStatus projects the build's acceptance-test state strictly from
// saved GetBuild evidence without inventing an assigned or active test phase
// while GetBuild is unresolved or when tests are not used.
export function buildTesterStatus(
  saved: ChangeBuild["build"] | null,
  usesTester: boolean,
): BuildTesterStatus | undefined {
  if (!usesTester || saved?.state !== "started") return undefined;
  const tests = saved.test_writer.tests;
  if (tests.state === "not_used") return undefined;
  switch (tests.state) {
    case "accepted":
      return { state: "accepted", label: "Tests accepted", ready: true, active: false, attention: false };
    case "reported":
      return { state: "reported", label: "Checking submitted tests", ready: false, active: true, attention: false };
    case "needs_changes":
      return {
        state: "needs_changes",
        label: tests.finding_count === 1 ? "1 finding to fix" : `${tests.finding_count} findings to fix`,
        ready: false,
        active: false,
        attention: true,
      };
    case "could_not_run":
      return {
        state: "could_not_run",
        label: "Test check could not run",
        detail: tests.reason,
        ready: false,
        active: false,
        attention: true,
      };
    case "assigned":
      return { state: "assigned", label: "Writing tests", ready: false, active: true, attention: false };
  }
}

// BuildStageWorkers captures the resolved saved build details, Tester card
// eligibility, and the exact set of worker handles rendered inline on Build so
// the channel heartbeat footer never drops a worker that has no inline card.
export interface BuildStageWorkers {
  currentDetails: Extract<ChangeBuild["build"], { state: "started" }> | null;
  usesTester: boolean;
  testerStatus?: BuildTesterStatus;
  testerRole?: TeamRoleState;
  inlineWorkerHandles: ReadonlySet<string>;
}

// WorkspaceBuildBarStatus describes the top-bar build pill's text, tone, and
// whether active server-owned or managed background work is running.
export interface WorkspaceBuildBarStatus {
  label: string;
  attention: boolean;
  pulse: boolean;
}

// scopedBlockedRoleDetail is the single predicate shared across the top-bar
// build pill, 4-phase pipeline, service rows, and acceptance-test card: it
// returns a plain-English attention label only when role belongs to the active
// build's agreements and either errored or needs verified user input.
export function scopedBlockedRoleDetail(
  role: TeamRoleState | undefined,
  buildChangeIDs: ReadonlySet<string>,
): string | undefined {
  if (role === undefined || !roleMatchesChangeScope(role, undefined, buildChangeIDs)) return undefined;
  if (roleOwesErrorRecovery(role)) return "Stopped with error";
  if (roleNeedsUserInput(role)) return describeRoleAttention(role.attention);
  return undefined;
}

// settledBuildWorkerHandles returns Builder or Tester handles whose work on the
// active build is already settled (every slice for that Builder is checked with
// no conflicts/updates and no unassigned slices remain, or acceptance tests are
// accepted/not_used). Keeps StageAttentionBanner and top-bar attention aligned
// with BuildView even before an assignment refresh transitions to "no_work".
export function settledBuildWorkerHandles(
  target: BuildTargetProgress | undefined,
  saved: ChangeBuild["build"] | null,
  roles: readonly TeamRoleState[],
): ReadonlySet<string> {
  const settled = new Set<string>();
  if (target === undefined || saved?.state !== "started" || saved.target_progress?.target.id !== target.target.id) {
    return settled;
  }
  const slices = saved.slices ?? [];
  const unresolvedHandles = new Set<string>();
  const checkedHandles = new Set<string>();
  let hasUnassignedUnchecked = false;
  for (const slice of slices) {
    const isChecked = slice.state === "checked" && slice.conflict_paths.length === 0 && slice.update_state === undefined;
    const builder = builderRoleForSlice(roles, { id: slice.service_key, workerHandle: slice.worker_handle }, slices.length);
    if (isChecked) {
      if (builder !== undefined) checkedHandles.add(builder.handle);
    } else if (builder !== undefined) {
      unresolvedHandles.add(builder.handle);
    } else {
      hasUnassignedUnchecked = true;
    }
  }
  if (!hasUnassignedUnchecked) {
    for (const handle of checkedHandles) {
      if (!unresolvedHandles.has(handle)) settled.add(handle);
    }
  }
  if (saved.test_writer.tests.state === "accepted" || saved.test_writer.tests.state === "not_used") {
    const buildChangeIDs = new Set(target.target.agreements.map((item) => item.change_id));
    for (const role of roles) {
      if (role.role === "test_writer" && roleMatchesChangeScope(role, undefined, buildChangeIDs)) {
        settled.add(role.handle);
      }
    }
  }
  return settled;
}

// activeAutoVerifyFailure returns the persisted auto-verification start error
// when the target is ready, unpaused, and has no running or current verification.
export function activeAutoVerifyFailure(target: BuildTargetProgress | undefined) {
  if (target === undefined || target.paused || target.setup.progress.state !== "ready") return undefined;
  const latestRun = target.verification?.latest_attempt;
  if (latestRun?.state === "running" || latestRun?.inputs_current === true) {
    return undefined;
  }
  return target.auto_verify_failure;
}

// buildBarStatus computes the top-bar build pill label, tone, and live-pulse
// eligibility from the same scoped worker rule as the Build screen. Active
// verification always takes precedence; unrelated roles or already-accepted
// workers never trigger attention, a blocked worker only flips the pill when
// no other required build worker is actively progressing, and the pip pulses
// only while server preparation, submitted-test checking, verification, or a
// managed in-scope build worker is actively running.
export function buildBarStatus(
  openBuild: WorkspaceOpenBuild | undefined,
  targetProgress: BuildTargetProgress | undefined,
  saved: ChangeBuild["build"] | null,
  roles: readonly TeamRoleState[],
): WorkspaceBuildBarStatus | undefined {
  if (openBuild === undefined || targetProgress === undefined) return undefined;
  const { phase } = targetProgress;
  if (phase === "verifying") {
    return { label: "Verifying", attention: false, pulse: true };
  }
  if (targetProgress.paused || phase === "setup_blocked" || phase === "review_ready") {
    return undefined;
  }
  if (phase === "verification_failed") {
    return { label: "Verification failed", attention: true, pulse: false };
  }
  if (activeAutoVerifyFailure(targetProgress) !== undefined) {
    return { label: "Build needs attention", attention: true, pulse: false };
  }
  const buildChangeIDs = new Set(targetProgress.target.agreements.map((item) => item.change_id));
  const currentDetails = saved?.state === "started" && saved.target_progress?.target.id === targetProgress.target.id
    ? saved : null;
  const slices = currentDetails?.slices ?? [];
  const unresolvedBuilderKeys = new Set(
    slices.filter((slice) => slice.state !== "checked" || slice.conflict_paths.length > 0 || slice.update_state !== undefined)
      .map((slice) => slice.service_key),
  );
  const testerUnresolved = currentDetails === null
    ? true
    : currentDetails.test_writer.tests.state !== "not_used" && currentDetails.test_writer.tests.state !== "accepted";
  const allSlicesCheckedSummary = openBuild.total_slices !== undefined && openBuild.total_slices > 0 &&
    openBuild.checked_slices === openBuild.total_slices;
  const relevantWorkers = roles.filter((role) => {
    if (role.role !== "builder" && role.role !== "test_writer") return false;
    if (!roleMatchesChangeScope(role, undefined, buildChangeIDs)) return false;
    if (role.role === "test_writer") return testerUnresolved;
    if (slices.length === 0) return !allSlicesCheckedSummary;
    return role.service_key === undefined || unresolvedBuilderKeys.has(role.service_key);
  });
  const hasBlockedWorker = relevantWorkers.some((role) => scopedBlockedRoleDetail(role, buildChangeIDs) !== undefined);
  const hasProgressingWorker = relevantWorkers.some((role) => role.state === "working" || role.state === "starting");
  if (targetProgress.setup.progress.state === "ready" && hasBlockedWorker && !hasProgressingWorker) {
    return { label: "Build needs attention", attention: true, pulse: false };
  }
  const hasLiveManagedWorker = relevantWorkers.some((role) => role.terminal_managed && roleHasLiveWork(role));
  const checkingSubmittedTests = currentDetails?.test_writer.tests.state === "reported";
  const pulse = targetProgress.setup.progress.state === "preparing" || checkingSubmittedTests || hasLiveManagedWorker;
  if (phase === "repairing") return { label: "Repairing", attention: false, pulse };
  const label = openBuild.checked_slices !== undefined && openBuild.total_slices !== undefined && openBuild.total_slices > 1
    ? `Building · ${openBuild.checked_slices} of ${openBuild.total_slices}`
    : "Building";
  return { label, attention: false, pulse };
}

// buildStageWorkers derives Tester visibility, role matching, and inline worker
// handles from one authoritative pass over the active target and GetBuild state.
export function buildStageWorkers(
  target: BuildTargetProgress,
  saved: ChangeBuild["build"] | null,
  roles: readonly TeamRoleState[],
  services: readonly { builder?: TeamRoleState }[],
): BuildStageWorkers {
  const buildChangeIDs = new Set(target.target.agreements.map((item) => item.change_id));
  const currentDetails = saved?.state === "started" && saved.target_progress?.target.id === target.target.id
    ? saved : null;
  const usesTester = currentDetails !== null && currentDetails.test_writer.tests.state !== "not_used";
  const baseTesterStatus = target.setup.progress.state === "ready"
    ? buildTesterStatus(currentDetails, usesTester)
    : undefined;
  const testerRole = baseTesterStatus !== undefined
    ? roles.find((role) =>
        role.role === "test_writer" && (
          (role.progress?.change_id !== undefined && buildChangeIDs.has(role.progress.change_id)) ||
          (role.active_change_id !== undefined && buildChangeIDs.has(role.active_change_id))
        )) ?? roles.find((role) => role.role === "test_writer" && role.assignment !== "no_work")
        ?? roles.find((role) => role.role === "test_writer")
    : undefined;
  const blockedTester = baseTesterStatus !== undefined && !baseTesterStatus.ready && !baseTesterStatus.attention && !target.paused
    ? scopedBlockedRoleDetail(testerRole, buildChangeIDs)
    : undefined;
  const testerStatus = blockedTester === undefined || baseTesterStatus === undefined
    ? baseTesterStatus
    : { ...baseTesterStatus, label: blockedTester, active: false, attention: true };
  const inlineWorkerHandles = new Set<string>();
  for (const row of services) {
    if (row.builder !== undefined) inlineWorkerHandles.add(row.builder.handle);
  }
  if (testerStatus !== undefined && testerRole !== undefined) {
    inlineWorkerHandles.add(testerRole.handle);
  }
  return { currentDetails, usesTester, testerStatus, testerRole, inlineWorkerHandles };
}

// buildPipelineSteps projects the live 4-phase build overview (Prepare, Services,
// optional Tests, Verify) directly from saved target, build, and worker attention state.
export function buildPipelineSteps(
  open: WorkspaceOpenBuild,
  target: BuildTargetProgress,
  saved: ChangeBuild["build"] | null,
  usesTester: boolean,
  workers?: {
    services?: readonly { checked: boolean; builder?: TeamRoleState }[];
    testerRole?: TeamRoleState;
    roles?: readonly TeamRoleState[];
  },
): readonly BuildPipelineStep[] {
  const buildChangeIDs = new Set(target.target.agreements.map((item) => item.change_id));
  const setup = target.setup.progress;
  const setupDone = setup.state === "ready";
  const prepareStep: BuildPipelineStep = {
    key: "prepare",
    label: "Prepare",
    detail: setup.state === "ready" ? "Ready" : setup.state === "stopped" ? "Stopped" : preparingHeadings[setup.step],
    status: setup.state === "ready" ? "done" : setup.state === "stopped" ? "attention" : "active",
    pulse: setup.state === "preparing",
  };

  const slices = setupDone && saved?.state === "started" && saved.target_progress?.target.id === target.target.id
    ? (saved.slices ?? [])
    : [];
  const totalSlices = slices.length > 0 ? slices.length : open.total_slices;
  const checkedSlices = slices.length > 0
    ? slices.filter((slice) => slice.state === "checked" && slice.conflict_paths.length === 0 && slice.update_state === undefined).length
    : open.checked_slices;
  const hasServiceAttention = slices.some((slice) => slice.state === "needs_changes" || slice.conflict_paths.length > 0);
  const allServicesChecked = totalSlices !== undefined && totalSlices > 0 && checkedSlices === totalSlices && !hasServiceAttention;
  const uncheckedRows = workers?.services?.filter((row) => !row.checked) ?? [];
  const blockedBuilders = !allServicesChecked && !target.paused
    ? uncheckedRows
        .map((row) => scopedBlockedRoleDetail(row.builder, buildChangeIDs))
        .filter((item): item is string => item !== undefined)
    : [];
  const blockedBuilderDetail = blockedBuilders.length === 0
    ? undefined
    : blockedBuilders.length < uncheckedRows.length
      ? (blockedBuilders.length === 1 ? "1 needs help" : `${blockedBuilders.length} need help`)
      : blockedBuilders[0];
  const servicesStatus: BuildPipelineStep["status"] = !setupDone
    ? "pending"
    : allServicesChecked
      ? "done"
      : blockedBuilderDetail !== undefined || hasServiceAttention
        ? "attention"
        : target.paused ? "pending" : "active";
  const hasActiveManagedBuilder = uncheckedRows.length > 0
    ? uncheckedRows.some((row) =>
        row.builder !== undefined && row.builder.terminal_managed &&
        roleMatchesChangeScope(row.builder, undefined, buildChangeIDs) && roleHasLiveWork(row.builder))
    : (workers?.roles ?? []).some((role) =>
        role.role === "builder" && role.terminal_managed &&
        roleMatchesChangeScope(role, undefined, buildChangeIDs) && roleHasLiveWork(role));
  const servicesStep: BuildPipelineStep = {
    key: "services",
    label: totalSlices === 1 ? "Service" : "Services",
    detail: !setupDone
      ? "Waiting"
      : allServicesChecked
        ? totalSlices === 1 ? "Checked" : `${checkedSlices} of ${totalSlices} checked`
        : blockedBuilderDetail !== undefined
          ? blockedBuilderDetail
          : hasServiceAttention
            ? "Changes needed"
            : totalSlices !== undefined && checkedSlices !== undefined
              ? `${checkedSlices} of ${totalSlices} checked`
              : "Building",
    status: servicesStatus,
    pulse: servicesStatus === "active" && hasActiveManagedBuilder,
  };

  const steps: BuildPipelineStep[] = [prepareStep, servicesStep];
  if (usesTester) {
    const tester = buildTesterStatus(saved, true);
    if (!setupDone) {
      steps.push({ key: "tests", label: "Tests", detail: "Waiting", status: "pending", pulse: false });
    } else if (tester !== undefined) {
      const blockedTesterDetail = !tester.ready && !target.paused
        ? scopedBlockedRoleDetail(workers?.testerRole, buildChangeIDs)
        : undefined;
      const testsStatus: BuildPipelineStep["status"] = tester.ready
        ? "done"
        : blockedTesterDetail !== undefined || tester.attention
          ? "attention"
          : target.paused ? "pending" : "active";
      const hasActiveManagedTester = workers?.testerRole !== undefined &&
        workers.testerRole.terminal_managed &&
        roleMatchesChangeScope(workers.testerRole, undefined, buildChangeIDs) &&
        roleHasLiveWork(workers.testerRole);
      steps.push({
        key: "tests",
        label: "Tests",
        detail: blockedTesterDetail ?? tester.label,
        status: testsStatus,
        pulse: testsStatus === "active" && (tester.state === "reported" || hasActiveManagedTester),
      });
    }
  }

  const latestRun = target.verification?.latest_attempt;
  const verifyPassed = latestRun?.inputs_current === true && latestRun.state === "passed";
  const verifyRunning = latestRun?.state === "running";
  const verifyRunAttention = latestRun?.inputs_current === true &&
    (latestRun.state === "failed" || latestRun.state === "not_completed");
  const autoVerifyFailed = activeAutoVerifyFailure(target) !== undefined;
  const verifyAttention = verifyRunAttention || autoVerifyFailed;
  steps.push({
    key: "verify",
    label: "Verify",
    detail: verifyPassed
      ? "Passed"
      : verifyRunning
        ? "Running"
        : verifyRunAttention
          ? latestRun?.state === "failed" ? "Failed" : "Did not finish"
          : autoVerifyFailed
            ? "Could not start"
            : "Waiting",
    status: verifyPassed
      ? "done"
      : verifyRunning
        ? "active"
        : verifyAttention
          ? "attention"
          : "pending",
    pulse: verifyRunning,
  });
  return steps;
}

// BuildSetupStepRow describes one ordered server-owned preparation phase.
export interface BuildSetupStepRow {
  key: "prepare_base" | "carry_work" | "prepare_workers" | "start_workers";
  label: string;
  status: "done" | "active" | "pending";
}

const preparingHeadings: Record<BuildSetupStepRow["key"], string> = {
  prepare_base: "Generating service contracts and code",
  carry_work: "Carrying checked services forward",
  prepare_workers: "Preparing working copies",
  start_workers: "Starting build agents",
};

// buildPreparationSteps projects the server's active BuildSetupPreparing step
// into an ordered checklist so the Build screen streams live progress from
// the first millisecond after Agree and build.
export function buildPreparationSteps(target: BuildTargetProgress): readonly BuildSetupStepRow[] {
  if (target.setup.progress.state !== "preparing") return [];
  const steps: { key: BuildSetupStepRow["key"]; label: string }[] = [
    { key: "prepare_base", label: "Generate service contracts and code" },
  ];
  if (target.previous_target !== undefined) {
    steps.push({ key: "carry_work", label: "Carry checked service slices forward" });
  }
  steps.push(
    { key: "prepare_workers", label: "Create isolated working copies" },
    { key: "start_workers", label: "Start build agents" },
  );
  const current = target.setup.progress.step;
  const activeIndex = steps.findIndex((item) => item.key === current);
  return steps.map((item, index) => ({
    ...item,
    status: index < activeIndex ? "done" : index === activeIndex ? "active" : "pending",
  }));
}

// buildHeading describes saved preparation, pause, and current verification results
// before reporting checked services so Build, Project, and Needs you share one headline.
export function buildHeading(open: WorkspaceOpenBuild, target: BuildTargetProgress): string {
  if (target.phase === "review_ready") return "Verification passed";
  if (target.paused) return "Build paused";
  if (target.setup.progress.state === "preparing") {
    return preparingHeadings[target.setup.progress.step];
  }
  if (target.setup.progress.state === "stopped") return "Build setup stopped";
  if (target.phase === "verifying") return "Running tests against the assembled build";
  if (target.phase === "verification_failed") {
    return target.verification?.latest_attempt.state === "not_completed" ? "Verification did not finish" : "Verification failed";
  }
  if (target.phase === "verification_blocked") return "Verification could not start";
  if (target.phase === "repairing") return "Repairing after verification";
  if (open.total_slices === undefined || open.checked_slices === undefined) return "Build in progress";
  if (open.total_slices === 1) return open.checked_slices === 1 ? "Service checked" : "Building the service";
  return `${open.checked_slices} of ${open.total_slices} services checked`;
}
