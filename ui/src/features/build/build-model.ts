// Build presentation reads one accepted target and the checks recorded for it.
import { ROLE_TITLES } from "../../domain/roles";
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
  const unavailable = new Set(target.unavailable_workers.map((worker) => worker.service_key));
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
  const testerStatus = target.setup.progress.state === "ready"
    ? buildTesterStatus(currentDetails, usesTester)
    : undefined;
  const testerRole = testerStatus !== undefined
    ? roles.find((role) =>
        role.role === "test_writer" && (
          (role.progress?.change_id !== undefined && buildChangeIDs.has(role.progress.change_id)) ||
          (role.active_change_id !== undefined && buildChangeIDs.has(role.active_change_id))
        )) ?? roles.find((role) => role.role === "test_writer" && role.assignment !== "no_work")
        ?? roles.find((role) => role.role === "test_writer")
    : undefined;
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
// optional Tests, Verify) directly from saved target and build state.
export function buildPipelineSteps(
  open: WorkspaceOpenBuild,
  target: BuildTargetProgress,
  saved: ChangeBuild["build"] | null,
  usesTester: boolean,
): readonly BuildPipelineStep[] {
  const setup = target.setup.progress;
  const setupDone = setup.state === "ready";
  const prepareStep: BuildPipelineStep = {
    key: "prepare",
    label: "Prepare",
    detail: setup.state === "ready" ? "Ready" : setup.state === "stopped" ? "Stopped" : preparingHeadings[setup.step],
    status: setup.state === "ready" ? "done" : setup.state === "stopped" ? "attention" : "active",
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
  const servicesStep: BuildPipelineStep = {
    key: "services",
    label: totalSlices === 1 ? "Service" : "Services",
    detail: !setupDone
      ? "Waiting"
      : allServicesChecked
        ? totalSlices === 1 ? "Checked" : `${checkedSlices} of ${totalSlices} checked`
        : hasServiceAttention
          ? "Changes needed"
          : totalSlices !== undefined && checkedSlices !== undefined
            ? `${checkedSlices} of ${totalSlices} checked`
            : "Building",
    status: !setupDone
      ? "pending"
      : allServicesChecked
        ? "done"
        : hasServiceAttention
          ? "attention"
          : target.paused ? "pending" : "active",
  };

  const steps: BuildPipelineStep[] = [prepareStep, servicesStep];
  if (usesTester) {
    const tester = buildTesterStatus(saved, true);
    if (!setupDone) {
      steps.push({ key: "tests", label: "Tests", detail: "Waiting", status: "pending" });
    } else if (tester !== undefined) {
      steps.push({
        key: "tests",
        label: "Tests",
        detail: tester.label,
        status: tester.ready ? "done" : tester.attention ? "attention" : target.paused ? "pending" : "active",
      });
    }
  }

  const latestRun = target.latest_run;
  const verifyPassed = latestRun?.inputs_current === true && latestRun.state === "passed";
  const verifyRunning = latestRun?.state === "running";
  const verifyAttention = latestRun?.inputs_current === true &&
    (latestRun.state === "failed" || latestRun.state === "not_completed");
  steps.push({
    key: "verify",
    label: "Verify",
    detail: verifyPassed
      ? "Passed"
      : verifyRunning
        ? "Running"
        : verifyAttention
          ? latestRun?.state === "failed" ? "Failed" : "Did not finish"
          : "Waiting",
    status: verifyPassed
      ? "done"
      : verifyRunning
        ? "active"
        : verifyAttention
          ? "attention"
          : "pending",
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
  const latestRun = target.latest_run;
  if (latestRun?.inputs_current && latestRun.state === "passed") return "Verification passed";
  if (target.paused) return "Build paused";
  if (target.setup.progress.state === "preparing") {
    return preparingHeadings[target.setup.progress.step];
  }
  if (target.setup.progress.state === "stopped") return "Build setup stopped";
  if (latestRun?.state === "running") return "Running tests against the assembled build";
  if (latestRun?.inputs_current) {
    if (latestRun.state === "failed") return "Verification failed";
    if (latestRun.state === "not_completed") return "Verification did not finish";
  }
  if (open.total_slices === undefined || open.checked_slices === undefined) return "Build in progress";
  if (open.total_slices === 1) return open.checked_slices === 1 ? "Service checked" : "Building the service";
  return `${open.checked_slices} of ${open.total_slices} services checked`;
}
