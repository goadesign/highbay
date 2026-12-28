// Build presentation reads one accepted target and the checks recorded for it.
import { agentReportStep } from "../../domain/activity";
import { agentIsRunning } from "../../domain/launch-choices";
import { startupAttention } from "../../domain/service-startup";
import { attemptMissingTestsOnly, requiredTestsMissingLabel } from "../../domain/verification";
import type { BuildStatusTone } from "../../ui";
import {
  ROLE_TITLES, agentActivityIsWorking, canStartRoleSession, describeRoleAttention, firstTurnWithoutTools, hasLiveManagedWork,
  needsYouLabel,
  roleMatchesChangeScope, workingAgentHandles,
} from "../../domain/roles";
import type {
  AutoVerifyFailure, BuilderSliceProgress, BuildTargetProgress, BuildVerificationProgress,
  BuildWorker, BuildWorkerBlocker, ChangeBuild, TeamRoleState, TestPreparationRecovery, WorkspaceActivity, WorkspaceActivityWork,
  WorkspaceAgentActivity, WorkspaceOpenBuild,
} from "../../types";

// WorkerWait is the server-reported blocker of a worker waiting for the person.
export type WorkerWait = {
  worker: BuildWorker;
  blocker: Extract<BuildWorkerBlocker["blocker"], { kind: "needs_attention" }>;
};

const sliceStatus: Record<BuilderSliceProgress["state"], string> = {
  queued: "Waiting",
  active: "Building",
  checked: "Checked",
  needs_changes: "Repairing",
};

const updateStatus: Record<NonNullable<BuilderSliceProgress["update_state"]>, string> = {
  updating: "Updating",
  rechecking: "Rechecking",
  waiting: "Waiting to update",
  notified: "Notified · waiting",
};

// BuildRowStatus is the unified visual state shared across left-rail list items and detail headers.
export type BuildRowStatus = "done" | "active" | "failed" | "attention" | "pending";

// BuildTesterStatus summarizes the build's acceptance-test writer progress.
export interface BuildTesterStatus {
  state: "assigned" | "reported" | "accepted" | "needs_changes" | "could_not_run";
  // report is saved.test_writer.report from GetBuild: 0 before the Tester's
  // first report (test preparation), >= 1 after a submitted report.
  report: number;
  label: string;
  detail?: string;
  // step names who acts next on a stopped check, as GetBuild derives it.
  step?: string;
  // note is the plain-English detail line for an assigned build when no
  // blocker, notice, or rendered worker report provides more specific evidence.
  note?: string;
  // preparation carries the server's available recovery contract on a tracked
  // pre-report failure; absent when no recovery is offered (for example, a
  // failure saved before v0.5.0).
  preparation?: TestPreparationRecovery;
  ready: boolean;
  active: boolean;
  attention: boolean;
  // owesWork says the Tester has work to do on this build: writing tests,
  // fixing findings, or a new report after Highbay gave its assignment again.
  owesWork: boolean;
  // asksForReport says the person's step follows Highbay's check of a report
  // the Tester made: once the person acts, the Tester reports again. GetBuild
  // counts at least one report then. A preparation that stopped before any
  // report is built again instead. The Tester owes no work until asked.
  asksForReport: boolean;
}

// BuildStageWorkers captures the resolved saved build details and Tester
// progress resolved from one pass over the active target and GetBuild state.
export interface BuildStageWorkers {
  currentDetails: Extract<ChangeBuild["build"], { state: "started" }> | null;
  usesTester: boolean;
  testerStatus?: BuildTesterStatus;
  // testerRole is the Tester a blocker names, else the build's Tester.
  testerRole?: TeamRoleState;
  // testerBlocker is the server-reported Tester blocker while tests are not ready.
  testerBlocker?: BuildWorkerBlocker;
}

// WorkspaceBuildBarStatus describes the top-bar build pill's text, tone, and
// whether active server-owned or managed background work is running.
export interface WorkspaceBuildBarStatus {
  label: string;
  tone: BuildStatusTone;
  // pulse is true only for progress while server work or a managed worker runs.
  pulse: boolean;
}

// BuildSetupStepRow describes one ordered server-owned preparation phase.
export interface BuildSetupStepRow {
  key: "prepare_base" | "carry_work" | "prepare_workers" | "start_workers";
  label: string;
  status: "done" | "active" | "pending";
}

// BuildServiceSummary describes one service slice row resolved against the current target.
export interface BuildServiceSummary {
  id: string;
  title: string;
  detail: string;
  state: BuilderSliceProgress["state"];
  // The checked commit is present only while this service has a checked slice.
  sliceCommit?: string;
  workerHandle?: string;
  conflicts: readonly string[];
  checked: boolean;
  active: boolean;
  rechecking: boolean;
  attention: boolean;
  // blocker is the worker blocker that applies to this slice (sliceBlocker).
  blocker?: BuildWorkerBlocker;
}

// BuildStageListItem identifies one fixed-height row in the List-Detail Build navigation rail.
export interface BuildStageListItem {
  key: string;
  kind: "prepare" | "service" | "tests" | "verify";
  title: string;
  summary: string;
  currentStep?: { title: string; count?: string };
  status: BuildRowStatus;
  pulse: boolean;
  settled: boolean;
}

// buildWorkerStep describes the saved current step of working agents.
export function buildWorkerStep(activity: WorkspaceAgentActivity | undefined): BuildStageListItem["currentStep"] {
  const state = activity?.state;
  if (state?.type !== "current" || !agentActivityIsWorking(state)) return undefined;
  const step = agentReportStep({ steps: state.value.steps });
  return step.title === undefined ? { title: "Working" } : { title: step.title, count: step.count };
}

// buildWorkerSummary names an observed pause while the stage heading carries the build phase.
export function buildWorkerSummary(phase: string, activity: WorkspaceAgentActivity | undefined): string {
  const state = activity?.state;
  return state?.type === "current" && state.value.status === "between_steps" ? "Between steps" : phase;
}

const preparingHeadings: Record<BuildSetupStepRow["key"], string> = {
  prepare_base: "Generating service contracts and code",
  carry_work: "Carrying checked services forward",
  prepare_workers: "Preparing working copies",
  start_workers: "Starting build agents",
};

// buildWorkerName shows the role and, for a Builder, its assigned service.
export function buildWorkerName(
  { role, service_key }: BuildWorker,
  serviceTitles?: ReadonlyMap<string, string>,
): string {
  if (service_key === undefined) return ROLE_TITLES[role];
  const serviceName = serviceTitles?.get(service_key) ?? service_key;
  return `${ROLE_TITLES[role]} · ${serviceName}`;
}

// workerBlockerSummary returns a short row-level status label for one server-reported blocker.
export function workerBlockerSummary(blocker: BuildWorkerBlocker["blocker"]): string {
  switch (blocker.kind) {
    case "needs_attention":
    case "working_copy_review":
      return needsYouLabel;
    case "ended_managed":
      return "Stopped";
    case "unavailable":
      return "Unavailable";
  }
}

// describeWorkerBlocker explains why a worker is stopped or unavailable. A
// worker waiting for the person says why with describeWorkerWait instead.
export function describeWorkerBlocker(item: BuildWorkerBlocker, serviceTitles?: ReadonlyMap<string, string>): string | undefined {
  switch (item.blocker.kind) {
    case "ended_managed":
      return `${buildWorkerName(item.worker, serviceTitles)} stopped before finishing.`;
    case "unavailable":
      return `${buildWorkerName(item.worker, serviceTitles)} is unavailable.`;
    case "needs_attention":
    case "working_copy_review":
      return undefined;
  }
}

// workerWait returns the blocker of a worker that waits for the person.
export function workerWait(item: BuildWorkerBlocker | undefined): WorkerWait | undefined {
  return item?.blocker.kind === "needs_attention" ? { worker: item.worker, blocker: item.blocker } : undefined;
}

// describeWorkerWait explains why a worker waits for the person. A reported
// reason reads as reported. Without one, the worker waits for input in its
// terminal: beside its Open terminal action no more needs saying, and
// elsewhere the sentence names the terminal, for example for a Tester whose
// submitted tests the detail shows in place of its checklist.
export function describeWorkerWait(
  { worker, blocker }: WorkerWait,
  besideTerminal: boolean,
  serviceTitles?: ReadonlyMap<string, string>,
): string {
  if (blocker.reason === "first_turn_without_tools") return firstTurnWithoutTools(buildWorkerName(worker, serviceTitles));
  if (blocker.reason === "unknown") return besideTerminal ? "Waiting for your input." : "Waiting for your input in its terminal.";
  return describeRoleAttention(blocker.reason) + ".";
}

// isStartableBlocker reports a stopped or unavailable worker, which the Build
// recovery banner names with its Start the agents action.
export function isStartableBlocker({ blocker }: BuildWorkerBlocker): boolean {
  return blocker.kind === "ended_managed" || blocker.kind === "unavailable";
}

// describeWorkersWaiting names the workers whose terminal or session holds
// their part of the build on the person. It says nothing about the others.
export function describeWorkersWaiting(
  workers: readonly BuildWorker[],
  serviceTitles?: ReadonlyMap<string, string>,
): string | undefined {
  if (workers.length === 0) return undefined;
  const names = new Intl.ListFormat("en").format(workers.map((worker) => buildWorkerName(worker, serviceTitles)));
  return `${names} ${workers.length === 1 ? "is" : "are"} waiting for you.`;
}

// workerBlockerForTester returns the server-reported blocker for the acceptance test writer, if any.
export function workerBlockerForTester(blockers: readonly BuildWorkerBlocker[]): BuildWorkerBlocker | undefined {
  return blockers.find(({ worker }) => worker.role === "test_writer");
}

// buildServices shows checks only when they were observed for the displayed target.
export function buildServices(target: BuildTargetProgress, saved: ChangeBuild["build"] | null): BuildServiceSummary[] {
  const current = buildDetailsForTarget(target.target.id, saved);
  if (target.setup.progress.state !== "ready" || current === null) return [];
  const attached = new Set(target.running_attached_workers.map((worker) => worker.service_key));
  return (current.slices ?? []).map((slice) => {
    const onPreviousTarget = slice.adopted_target_id !== undefined && slice.adopted_target_id !== target.target.id;
    const update = slice.update_state ?? (onPreviousTarget ? "waiting" : undefined);
    const blocker = sliceBlocker(target, slice);
    let detail = sliceStatus[slice.state];
    if (slice.conflict_paths.length > 0) {
      detail = "Resolve conflicts";
    } else if (blocker !== undefined) {
      detail = workerBlockerSummary(blocker.blocker);
    } else if (update !== undefined) {
      detail = updateStatus[update];
    } else if (sliceIsWorking(slice.state)) {
      if (target.paused) {
        detail = attached.has(slice.service_key) ? "Terminal open" : "Paused";
      } else if (target.phase === "repairing") {
        detail = "Repairing";
      }
    }
    const checked = slice.state === "checked" && update === undefined && slice.conflict_paths.length === 0 &&
      blocker === undefined;
    const attention = !checked && (
      slice.conflict_paths.length > 0 ||
      blocker !== undefined ||
      (slice.state === "needs_changes" && target.paused)
    );
    const active = !checked && !attention && !target.paused &&
      (sliceIsWorking(slice.state) || update === "updating" || update === "rechecking");
    return {
      id: slice.service_key,
      title: slice.service_key,
      detail,
      state: slice.state,
      sliceCommit: slice.state === "checked" ? slice.slice_commit : undefined,
      workerHandle: slice.worker_handle,
      conflicts: slice.conflict_paths,
      checked,
      active,
      rechecking: update === "rechecking",
      attention,
      blocker,
    };
  });
}

// sliceIsWorking says a Builder is working on the slice in its copy, the
// states in which Highbay reads that copy's files for the owner.
export function sliceIsWorking(state: BuilderSliceProgress["state"]): boolean {
  return state === "active" || state === "needs_changes";
}

// ServiceFilesSource pins the kind of evidence selected in Build.
export type ServiceFilesSource =
  | { type: "working_copy"; lastCheckPath?: string }
  | { type: "checked"; commit: string };

// serviceFilesSource identifies the evidence available from this service row.
export function serviceFilesSource(
  service: Pick<BuildServiceSummary, "state" | "sliceCommit">,
): ServiceFilesSource | undefined {
  if (sliceIsWorking(service.state)) return { type: "working_copy" };
  if (service.state === "checked" && service.sliceCommit !== undefined) {
    return { type: "checked", commit: service.sliceCommit };
  }
  return undefined;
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
  const report = saved.test_writer.report;
  switch (tests.state) {
    case "accepted":
      return {
        state: "accepted", report, label: "Tests accepted", ready: true, active: false, attention: false,
        owesWork: false, asksForReport: false,
      };
    case "reported":
      return {
        state: "reported", report, label: "Checking submitted tests", ready: false, active: true, attention: false,
        owesWork: false, asksForReport: false,
      };
    case "needs_changes":
      return {
        state: "needs_changes",
        report,
        label: tests.finding_count === 1 ? "1 finding to fix" : `${tests.finding_count} findings to fix`,
        ready: false,
        active: false,
        attention: true,
        owesWork: true,
        asksForReport: false,
      };
    case "could_not_run": {
      // The label says who acts next; the detail keeps why preparation or the check stopped.
      const actor = tests.next_actor;
      switch (actor) {
        case "user":
          return {
            state: "could_not_run", report, label: "Needs you", detail: tests.reason, step: tests.step,
            preparation: tests.preparation,
            ready: false, active: false, attention: true, owesWork: false,
            asksForReport: report > 0,
          };
        case "highbay":
          return {
            state: "could_not_run",
            report,
            label: report === 0 ? "Preparing tests" : "Finishing the last check",
            detail: tests.reason, step: tests.step, preparation: tests.preparation,
            ready: false, active: true, attention: false, owesWork: false, asksForReport: false,
          };
        case "test_writer":
          return {
            state: "could_not_run", report, label: "Waiting for the Tester", detail: tests.reason,
            step: tests.step, preparation: tests.preparation,
            ready: false, active: false, attention: false, owesWork: true, asksForReport: false,
          };
        default: {
          const exhaustive: never = actor;
          return exhaustive;
        }
      }
    }
    case "assigned":
      return saved.test_writer.read
        ? {
            state: "assigned",
            report,
            label: "Waiting for the test report",
            note: "The Tester received the assignment. Highbay will check the tests when they’re submitted.",
            ready: false, active: false, attention: false, owesWork: true, asksForReport: false,
          }
        : {
            state: "assigned",
            report,
            label: "Waiting for the Tester",
            note: "The Tester will prepare the tests when it picks up this assignment.",
            ready: false, active: false, attention: false, owesWork: true, asksForReport: false,
          };
  }
}

// testerTakesMessage reports whether the Build tests row and Verify's request
// for missing tests offer Message: a live session reads it now, and a stopped
// Tester can be started from the message's receipt when it owes work on this
// build, or when the person's step asks it for a new report and no notice
// holds the check (checkHeld: a confirmation or a working copy update). A
// paused build's route is Resume.
export function testerTakesMessage(
  role: TeamRoleState | undefined, status: BuildTesterStatus | undefined, paused: boolean, checkHeld: boolean,
): role is TeamRoleState {
  return role !== undefined && !paused && (agentIsRunning(role) ||
    ((status?.owesWork === true || (status?.asksForReport === true && !checkHeld)) && canStartRoleSession(role)));
}

// settledBuildWorkerHandles returns Builder or Tester handles whose work on the
// active build is already settled. Keeps activity and top-bar attention
// aligned with BuildView even before an assignment refresh transitions to "no_work".
export function settledBuildWorkerHandles(
  target: BuildTargetProgress | undefined,
  saved: ChangeBuild["build"] | null,
  roles: readonly TeamRoleState[],
): ReadonlySet<string> {
  const settled = new Set<string>();
  if (target === undefined) return settled;
  const current = buildDetailsForTarget(target.target.id, saved);
  if (current === null) return settled;
  const slices = current.slices ?? [];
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
  if (current.test_writer.tests.state === "accepted" || current.test_writer.tests.state === "not_used") {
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
export function activeAutoVerifyFailure(target: BuildTargetProgress | undefined): AutoVerifyFailure | undefined {
  if (target === undefined || target.paused || target.setup.progress.state !== "ready") return undefined;
  const latestRun = target.verification?.latest_attempt;
  if (latestRun?.state === "running" || latestRun?.inputs_current === true) {
    return undefined;
  }
  return target.auto_verify_failure;
}

// buildHasStageAttention reports whether a person must act on the active build.
export function buildHasStageAttention(targetProgress: BuildTargetProgress | undefined): boolean {
  if (targetProgress === undefined || targetProgress.paused) return false;
  return startupAttention(targetProgress.phase, targetProgress.paused, targetProgress.service_startup,
    targetProgress.verification?.latest_attempt)?.kind === "review" ||
    targetProgress.phase === "verification_blocked" || targetProgress.phase === "verification_unreadable" ||
    targetProgress.phase === "setup_blocked" ||
    targetProgress.worker_blockers.length > 0 || activeAutoVerifyFailure(targetProgress) !== undefined;
}


// openBuildIncludesChange checks the accepted build target, including secondary changes.
export function openBuildIncludesChange(openBuild: WorkspaceOpenBuild | undefined, changeID: string | null): boolean {
  const agreements = openBuild?.target_progress?.target.agreements;
  return agreements === undefined ? openBuild?.change_id === changeID :
    agreements.some((item) => item.change_id === changeID);
}

// buildStageStatus describes the Build step for a change in the open build.
export function buildStageStatus(openBuild: WorkspaceOpenBuild | undefined, changeID: string | null) {
  if (!openBuildIncludesChange(openBuild, changeID)) return undefined;
  const progress = openBuild?.target_progress;
  return { complete: progress?.phase === "review_ready", attention: buildHasStageAttention(progress) };
}

// buildBarStatus computes the top-bar build pill label, tone, and live-pulse
// eligibility from the server-computed target phase and blockers. Amber marks
// a step the person can address or a gap in required verification evidence.
export function buildBarStatus(
  openBuild: WorkspaceOpenBuild | undefined,
  targetProgress: BuildTargetProgress | undefined,
  saved: ChangeBuild["build"] | null,
  roles: readonly TeamRoleState[],
  working: ReadonlySet<string>,
): WorkspaceBuildBarStatus | undefined {
  if (openBuild === undefined || targetProgress === undefined) return undefined;
  const { phase } = targetProgress;
  if (phase === "verifying") {
    return { label: "Verifying", tone: "progress", pulse: true };
  }
  if (targetProgress.paused || phase === "review_ready") {
    return undefined;
  }
  if (buildHasStageAttention(targetProgress)) {
    return { label: "Build needs attention", tone: "attention", pulse: false };
  }
  const latestAttempt = targetProgress.verification?.latest_attempt;
  if (phase === "verification_failed" && latestAttempt !== undefined && attemptMissingTestsOnly(latestAttempt)) {
    return { label: requiredTestsMissingLabel(latestAttempt.missing_required_test_count), tone: "attention", pulse: false };
  }
  const buildChangeIDs = new Set(targetProgress.target.agreements.map((item) => item.change_id));
  const currentDetails = buildDetailsForTarget(targetProgress.target.id, saved);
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
  const hasLiveManagedWorker = hasLiveManagedWork(relevantWorkers, working);
  const checkingSubmittedTests = currentDetails?.test_writer.tests.state === "reported";
  const pulse = targetProgress.setup.progress.state === "preparing" || checkingSubmittedTests || hasLiveManagedWorker;
  if (phase === "repairing") {
    return { label: "Repairing", tone: "progress", pulse };
  }
  // A failed run is repairing only once a Builder has taken the repair, so
  // until then the pill shows the failure and nothing running.
  if (phase === "verification_failed") {
    return { label: "Verification failed", tone: "failed", pulse: false };
  }
  const label = openBuild.checked_slices !== undefined && openBuild.total_slices !== undefined && openBuild.total_slices > 1
    ? `Building · ${openBuild.checked_slices} of ${openBuild.total_slices}`
    : "Building";
  return { label, tone: "progress", pulse };
}

// buildStageWorkers derives Tester visibility and role matching from one
// authoritative pass over the active target and GetBuild state.
export function buildStageWorkers(
  target: BuildTargetProgress,
  saved: ChangeBuild["build"] | null,
  roles: readonly TeamRoleState[],
): BuildStageWorkers {
  const buildChangeIDs = new Set(target.target.agreements.map((item) => item.change_id));
  const currentDetails = buildDetailsForTarget(target.target.id, saved);
  const usesTester = currentDetails !== null && currentDetails.test_writer.tests.state !== "not_used";
  const baseTesterStatus = target.setup.progress.state === "ready"
    ? buildTesterStatus(currentDetails, usesTester)
    : undefined;
  const serverTesterBlocker = workerBlockerForTester(target.worker_blockers);
  const testerBlocker = baseTesterStatus?.ready === true ? undefined : serverTesterBlocker;
  const testerRole = baseTesterStatus !== undefined
    ? roles.find((role) => role.role === "test_writer" && role.handle === testerBlocker?.worker.handle)
        ?? roles.find((role) =>
        role.role === "test_writer" && (
          (role.progress?.change_id !== undefined && buildChangeIDs.has(role.progress.change_id)) ||
          (role.active_change_id !== undefined && buildChangeIDs.has(role.active_change_id))
        )) ?? roles.find((role) => role.role === "test_writer" && role.assignment !== "no_work")
        ?? roles.find((role) => role.role === "test_writer")
    : undefined;
  const blockedTester = baseTesterStatus !== undefined && !baseTesterStatus.ready && !baseTesterStatus.attention &&
    serverTesterBlocker !== undefined && (!target.paused || serverTesterBlocker.blocker.kind === "working_copy_review")
    ? workerBlockerSummary(serverTesterBlocker.blocker)
    : undefined;
  const pausedTester = blockedTester === undefined && baseTesterStatus?.state === "assigned" && target.paused
    ? target.running_attached_workers.some((worker) => worker.role === "test_writer")
      ? "Terminal open"
      : "Paused"
    : undefined;
  const testerStatus = baseTesterStatus === undefined
    ? undefined
    : blockedTester !== undefined
      ? { ...baseTesterStatus, label: blockedTester, note: undefined, active: false, attention: true }
      : pausedTester !== undefined
        ? {
            ...baseTesterStatus,
            label: pausedTester,
            note: "Build paused. Resume the build to continue acceptance tests.",
            active: false,
          }
        : baseTesterStatus;
  return { currentDetails, usesTester, testerStatus, testerRole, testerBlocker };
}

// buildStageWork attaches each reported checklist to its exact current build
// and service or acceptance-tests row.
export function buildStageWork(
  target: BuildTargetProgress | undefined,
  saved: ChangeBuild["build"] | null,
  roles: readonly TeamRoleState[],
  activity: readonly WorkspaceActivity[],
) {
  if (target === undefined) return undefined;
  const workers = buildStageWorkers(target, saved, roles);
  const subject = activity.find(({ subject }) => subject.type === "build" && subject.value === target.target.id);
  // Highbay files each agent's live activity under one subject. Before a
  // worker reads its assignment that subject is Project, not this build, so a
  // worker the build reports waiting takes its actions from wherever its
  // activity is. Only a report on this build is shown in Build.
  const live = new Map(activity.flatMap(({ work }) => work.flatMap(({ actor }) =>
    actor.type === "agent" ? [[actor.value.handle, actor.value] as const] : [])));
  const reports = new Map<string, Extract<WorkspaceActivityWork["actor"], { type: "agent" }>>();
  const displayed = new Set<WorkspaceActivityWork["actor"]>();
  for (const { actor } of subject?.work ?? []) {
    if (actor.type === "agent") reports.set(actor.value.handle, actor);
    else if (actor.type === "highbay" && actor.value === "build_setup" && target.setup.progress.state === "preparing") {
      displayed.add(actor);
    }
  }
  // A Tester that still owes work keeps its actions in Build. Once it
  // submits, the saved test status describes Highbay's check, so its report
  // stays in the Activity panel instead.
  const { testerRole, testerBlocker } = workers;
  const tester = workers.testerStatus?.ready === true || testerRole === undefined
    ? undefined : reports.get(testerRole.handle);
  const testerReport = workers.testerStatus?.state === "reported" ? undefined : tester;
  if (testerReport !== undefined) displayed.add(testerReport);
  const testerActivity = tester?.value ??
    (testerRole !== undefined && testerBlocker?.worker.handle === testerRole.handle ? live.get(testerRole.handle) : undefined);
  const rows = buildServices(target, saved);
  const services = rows.map((row) => {
    // The Builder a blocker names is the one working on this service now.
    const blocked = row.blocker === undefined ? undefined
      : roles.find(({ handle }) => handle === row.blocker?.worker.handle);
    const builder = blocked ?? builderRoleForSlice(roles, row, rows.length);
    const assigned = blocked !== undefined || (builder !== undefined && (builder.service_key === undefined
      ? builder.handle === row.workerHandle || rows.length === 1
      : builder.service_key === row.id));
    const report = assigned && builder !== undefined && !row.checked ? reports.get(builder.handle) : undefined;
    if (report !== undefined) displayed.add(report);
    const activity = report?.value ?? (blocked === undefined ? undefined : live.get(blocked.handle));
    return { ...row, builder, activity, report: report?.value };
  });
  return {
    ...workers,
    testerActivity,
    testerReport: testerReport?.value,
    services,
    displayed,
    working: workingAgentHandles(subject === undefined ? [] : [subject]),
  };
}

// buildVerifySummary computes the Verify row status, label, and pulse directly from
// server phase, verification attempts, and auto-verify failures.
export function buildVerifySummary(
  phase: BuildTargetProgress["phase"],
  verification: BuildVerificationProgress | undefined,
  autoVerifyFailure: AutoVerifyFailure | undefined,
  allReady = false,
  paused = false,
  startup?: BuildTargetProgress["service_startup"],
  startupChangeCount?: number,
): { status: BuildRowStatus; summary: string; pulse: boolean; settled: boolean } {
  const latest = verification?.latest_attempt;
  const repair = verification?.repair_attempt;
  if (phase === "review_ready") {
    const label = latest !== undefined && latest.number > 1 ? `Passed · Run #${latest.number}` : "Passed";
    return { status: "done", summary: label, pulse: false, settled: true };
  }
  if (phase === "verifying" || latest?.state === "running") {
    if (latest?.progress?.value.stage === "startup") {
      return { status: "active", summary: "Starting services", pulse: true, settled: false };
    }
    const label = latest !== undefined ? `Running · Run #${latest.number}` : "Running";
    return { status: "active", summary: label, pulse: true, settled: false };
  }
  const attention = startupAttention(phase, paused, startup, latest);
  if (attention?.kind === "review") {
    const summary = startupChangeCount === undefined || startupChangeCount === 0 ? "Review service startup"
      : "Review service startup · " + startupChangeCount + (startupChangeCount === 1 ? " change" : " changes");
    return { status: "attention", summary, pulse: false, settled: false };
  }
  if (attention?.kind === "blocked") {
    return { status: attention.canRetry ? "attention" : "failed", summary: "Service startup stopped", pulse: false, settled: false };
  }
  if (!paused && startup?.progress.state === "preparing") {
    return { status: "active", summary: "Preparing service startup", pulse: false, settled: false };
  }
  if (phase === "verification_unreadable") {
    return { status: "attention", summary: "Result unavailable", pulse: false, settled: false };
  }
  if (phase === "verification_blocked" || autoVerifyFailure !== undefined) {
    return { status: "attention", summary: "Could not start", pulse: false, settled: false };
  }
  if (phase === "verification_failed") {
    const label = latest !== undefined && attemptMissingTestsOnly(latest)
      ? requiredTestsMissingLabel(latest.missing_required_test_count) : latest?.state === "not_completed"
      ? `Did not finish · #${latest.number}`
      : latest !== undefined ? `Failed · Run #${latest.number}` : "Failed";
    return { status: "failed", summary: label, pulse: false, settled: false };
  }
  if (phase === "repairing" && (repair !== undefined || latest?.state === "failed" || latest?.state === "not_completed")) {
    const cause = repair ?? latest;
    if (cause !== undefined) {
      return { status: "failed", summary: `Run #${cause.number} failed`, pulse: false, settled: false };
    }
  }
  if (allReady && !paused) {
    return { status: "active", summary: "Starting…", pulse: false, settled: false };
  }
  return { status: "pending", summary: "Waiting", pulse: false, settled: false };
}

// defaultSelectedBuildRow chooses the highest-signal stage row to auto-follow
// in the List-Detail Build view until the user manually clicks another row.
// A paused build has no running worker to follow, so it opens on the first
// unfinished worker, where the work resumes, and on Verify once every worker
// is done. On a running build, when all services are done (including
// zero-service builds) and Acceptance tests are pending, it selects
// Acceptance tests so the person sees what holds up verification and can
// message the Tester.
export function defaultSelectedBuildRow(
  rows: readonly BuildStageListItem[],
  phase: BuildTargetProgress["phase"],
  paused: boolean,
): string | undefined {
  if (rows.length === 0) return undefined;
  const findKind = (kind: BuildStageListItem["kind"]) => rows.find((row) => row.kind === kind)?.key;
  if (phase === "preparing" || phase === "setup_blocked") {
    return findKind("prepare") ?? rows[0].key;
  }
  if (phase === "verifying" || phase === "verification_failed" || phase === "verification_blocked" ||
      phase === "verification_unreadable" || phase === "review_ready") {
    return findKind("verify") ?? rows[0].key;
  }
  if (rows.some((row) => row.kind === "verify" && row.status === "attention")) return findKind("verify");
  const blockedWorker = rows.find((row) => (row.kind === "service" || row.kind === "tests") && (row.status === "attention" || row.status === "failed"));
  if (blockedWorker !== undefined) return blockedWorker.key;
  const activeWorker = rows.find((row) => (row.kind === "service" || row.kind === "tests") && row.status === "active");
  if (activeWorker !== undefined) return activeWorker.key;
  const unfinishedWorker = paused
    ? rows.find((row) => (row.kind === "service" || row.kind === "tests") && row.status !== "done") : undefined;
  if (unfinishedWorker !== undefined) return unfinishedWorker.key;
  const pendingTests = !paused && rows.every((row) => row.kind !== "service" || row.status === "done")
    ? rows.find((row) => row.kind === "tests" && row.status === "pending") : undefined;
  if (pendingTests !== undefined) return pendingTests.key;
  return findKind("verify") ?? rows[0].key;
}

// buildPreparationSteps projects the server's active BuildSetupPreparing step
// into an ordered checklist so the Build screen streams live progress from
// the first millisecond after Agree and build.
export function buildPreparationSteps(target: BuildTargetProgress): readonly BuildSetupStepRow[] {
  if (target.setup.progress.state !== "preparing") return [];
  const steps: { key: BuildSetupStepRow["key"]; label: string }[] = [
    { key: "prepare_base", label: "Generate service contracts and code" },
  ];
  if (target.previous_target !== undefined) {
    steps.push({ key: "carry_work", label: "Keep the services already checked" });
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

// buildHeading describes saved verification outcomes before pause and preparation
// so pausing after a failure or during repair keeps the failure visible alongside a Paused marker.
export function buildHeading(open: WorkspaceOpenBuild, target: BuildTargetProgress): string {
  if (target.phase === "review_ready") return "Verification passed";
  if (target.setup.progress.state === "stopped") return "Build setup stopped";
  if (target.phase === "verification_failed" || (target.phase === "repairing" && target.paused)) {
    const cause = target.verification?.repair_attempt ?? target.verification?.latest_attempt;
    return cause?.state === "not_completed" ? "Verification did not finish" : "Verification failed";
  }
  if (target.phase === "verification_blocked") return "Verification could not start";
  if (target.phase === "verification_unreadable") return "Verification result unavailable";
  if (target.paused) return "Build paused";
  if (target.setup.progress.state === "preparing") {
    return preparingHeadings[target.setup.progress.step];
  }
  if (target.phase === "verifying") return "Running tests against the assembled build";
  if (target.phase === "repairing") return "Repairing";
  if (open.total_slices === undefined || open.checked_slices === undefined) return "Build in progress";
  if (open.total_slices === 1) return open.checked_slices === 1 ? "Service checked" : "Building the service";
  return `${open.checked_slices} of ${open.total_slices} services checked`;
}

// buildDetailsForTarget admits saved details only for the target the workspace
// is displaying. A target can change between the workspace and details reads.
function buildDetailsForTarget(targetID: string, details: ChangeBuild["build"] | null) {
  return details?.state === "started" && details.target_progress?.target.id === targetID ? details : null;
}

// sliceBlocker returns the server-reported worker blocker that applies to one
// service slice. Every Builder blocker names the service its Builder works on
// now, a working-copy review included, so a slice that Builder checked earlier
// keeps its saved history and never takes the blocker or its action. A worker
// waiting for the person applies even to a checked slice, because between
// slices the server names the last one that Builder checked; any other blocker
// applies only to a slice not yet checked.
function sliceBlocker(target: BuildTargetProgress, slice: BuilderSliceProgress): BuildWorkerBlocker | undefined {
  if (target.paused) return undefined;
  const found = target.worker_blockers.find(({ worker }) =>
    worker.role === "builder" && worker.service_key === slice.service_key);
  return found !== undefined && (found.blocker.kind === "needs_attention" || slice.state !== "checked") ? found : undefined;
}
