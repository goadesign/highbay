// Build presentation reads one accepted target and the checks recorded for it.
import { ROLE_TITLES } from "../../domain/roles";
import type { BuildAgreement, BuilderSliceProgress, BuildTargetProgress, BuildWorker, ChangeBuild, WorkspaceOpenBuild } from "../../types";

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
    return { id: slice.service_key, title: slice.service_key, detail, conflicts: slice.conflict_paths,
      checked: slice.state === "checked" && update === undefined && slice.conflict_paths.length === 0 };
  });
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
