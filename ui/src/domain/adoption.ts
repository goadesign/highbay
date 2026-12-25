// Pure presentation helpers for first-use existing-repository Discover state.
import type {
  BaselineCheck, BaselineTestFailure, BaselineTestFailurePage, BaselineTestSource, BriefDelivery, RepositoryFinding, RepositoryInspection, RepositoryMigration,
  RunningRepositoryCheck, ServiceImportReview, TestRepair, UnsavedRepositoryCheck, WorkspaceAdoption, WorkspaceChange,
} from "../types";
import { migrationRowLabel } from "./migration";
import type { CheckLogSection } from "./check-log";
import { isActiveTestRepair, repairRowLabel } from "./test-repair";

export type AdoptionBadgeVariant = "default" | "accent" | "success" | "warning" | "destructive" | "outline";

export type AdoptionService = NonNullable<BriefDelivery["service"]>;

export type AdoptionStrategy = NonNullable<BriefDelivery["strategy"]>;

export type BoundaryChoice = Extract<AdoptionStrategy, "leave_as_is" | "migrate_first">;

export interface BoundaryReview {
  baseline: BaselineCheck;
  findings: ServiceImportReview;
}

// A decision is valid only for the findings on the passing commit in view.
export function currentServiceImports(adoption: WorkspaceAdoption | undefined): BoundaryReview | undefined {
  if (adoption?.baseline?.state !== "passed" || adoption.baseline.commit !== adoption.repository.commit ||
    adoption.service_imports === undefined) return undefined;
  return { baseline: adoption.baseline, findings: adoption.service_imports };
}

export interface BaselineSummary {
  badgeVariant: AdoptionBadgeVariant;
  badgeLabel: string;
  heading: string;
  detail?: string;
  stale: boolean;
}

export interface BaselineOutputState {
  title: string;
  opID: string;
  loading: boolean;
  pages: readonly CheckLogSection[];
  nextCursor: string | undefined;
  selection: BaselineLogSelection | undefined;
  capturedBytes: number;
  droppedBytes: number;
  error: { status: number; message: string } | null;
  details?: CheckDetails;
  failures?: BaselineFailureList;
  source?: BaselineSourceRead;
}

// CheckDetails describes an incomplete check before the owner opens its log.
export interface CheckDetails {
  title: string;
  summary: { kind: "guidance" | "diagnostic"; text: string };
  diagnostic?: string;
}

// BaselineLogSelection opens the whole saved log or the evidence for a reported test.
export type BaselineLogSelection =
  | { kind: "full" }
  | { kind: "test"; failure: BaselineTestFailure };

// OpenCheckOutput names the check and the button that owns the return focus.
export type OpenCheckOutput = (opID: string, title: string, opener: HTMLButtonElement, details?: CheckDetails) => void;

// BaselineEvidence identifies the check that produced the open log or source.
export interface BaselineEvidence {
  commit: string;
  modulePath: string;
  earlier: boolean;
  state: BaselineCheck["state"];
}

// baselineEvidenceForOperation identifies a result still held by Discover or
// pinned to a saved repair. Moving the checkout or replacing the current check
// can make the open result earlier without changing its operation or commit.
export function baselineEvidenceForOperation(
  opID: string, adoption: WorkspaceAdoption | undefined, repair: TestRepair | undefined,
): BaselineEvidence | undefined {
  const current = adoption?.baseline;
  const previous = adoption?.previous_baseline;
  const baseline = current?.op_id === opID ? current : previous?.op_id === opID ? previous : undefined;
  if (baseline !== undefined) {
    return {
      commit: baseline.commit,
      modulePath: baseline.module_path,
      earlier: baseline === previous || baseline.commit !== adoption?.repository.commit ||
        (adoption?.repository.module_path !== undefined && baseline.module_path !== adoption.repository.module_path),
      state: baseline.state,
    };
  }
  const start = repair?.reason;
  if (start?.type === "failed_baseline" && start.value.op_id === opID) {
    return { commit: start.value.commit, modulePath: start.value.module_path, earlier: true, state: "tests_failed" };
  }
}

// BaselineSourceRead describes the source for the selected test in the checked commit.
export type BaselineSourceRead =
  | { state: "loading" }
  | { state: "ready"; result: BaselineTestSource }
  | { state: "unavailable"; message: string };

// BaselineFailureList holds pages opened for the currently visible check.
export interface BaselineFailureList {
  page: BaselineTestFailurePage | null;
  loading: boolean;
  error: string | null;
}

// isUnblockedNewWorkspace reports whether the workspace is an ordinary blank
// folder with no adoption findings, keeping the cold-start screen untouched.
export function isUnblockedNewWorkspace(adoption: WorkspaceAdoption | undefined): boolean {
  if (adoption === undefined) return true;
  return adoption.repository.class === "new" &&
    adoption.next_action === "write_request" &&
    adoption.repository.findings.length === 0;
}

// isUnsupportedRepository reports whether Highbay cannot adopt this workspace
// (non-Go folder or incomplete repository scan) and should notify and stop.
export function isUnsupportedRepository(adoption: WorkspaceAdoption | undefined): boolean {
  if (adoption === undefined) return false;
  return adoption.repository.class === "not_go" || adoption.repository.class === "scan_incomplete";
}

// repositoryBlockers returns the scan findings that stop Highbay from working in
// this repository until the person commits a change and checks again.
export function repositoryBlockers(adoption: WorkspaceAdoption | undefined): RepositoryFinding[] {
  return adoption?.repository.findings.filter((finding) => finding.severity === "blocker") ?? [];
}

// adoptionBlocksStart reports whether repository blockers prevent starting design.
// While another check holds up the baseline, the server says whether this
// checkout's setup accepts a new request to wait for it.
export function adoptionBlocksStart(adoption: WorkspaceAdoption | undefined): boolean {
  return adoption?.next_action === "resolve_findings" || adoption?.next_action === "prepare_dependency_update" ||
    (adoption?.next_action === "confirm_check_stopped" && adoption.unconfirmed_check?.accepts_requests !== true) ||
    (adoption?.next_action === "wait_for_repository_check" && adoption.repository_check_wait?.accepts_requests !== true);
}

// baselineAwaitsCleanup identifies a saved verdict that cannot advance this checkout.
export function baselineAwaitsCleanup(adoption: WorkspaceAdoption | undefined): boolean {
  const step = checkoutSetupStep(adoption);
  return step === "retry_check_cleanup" || step === "rerun_baseline";
}

// retryableBaselineCleanup identifies the held baseline whose files the owner
// can retry removing, including while a fresh check needs to wait.
export function retryableBaselineCleanup(adoption: WorkspaceAdoption | undefined): string | undefined {
  return baselineAwaitsCleanup(adoption) && adoption?.baseline?.state === "cleanup_pending"
    ? adoption.baseline.op_id : undefined;
}

// requestWaitsOnCheck reports whether a request saved on commit waits only on
// a repository check of that same commit: the tests or the dependency check,
// running, stopping, stopped or awaiting cleanup. The check's card owns that state, so the
// request's page says only that it is saved.
export function requestWaitsOnCheck(adoption: WorkspaceAdoption | undefined, commit: string | undefined): boolean {
  if (adoption === undefined || commit === undefined || adoption.repository.commit !== commit) return false;
  switch (checkoutSetupStep(adoption)) {
    case "wait_for_baseline":
    case "checking_design_dependencies":
    case "restart_check":
    case "retry_check_cleanup":
    case "rerun_baseline":
      return true;
  }
  return false;
}

// checkoutSetupStep preserves the selected checkout's stopped or failed
// outcome while Highbay prevents the operation that could advance it.
export function checkoutSetupStep(adoption: WorkspaceAdoption | undefined): WorkspaceAdoption["next_action"] | undefined {
  return adoption?.repository_check_wait?.blocked_step ?? adoption?.next_action;
}

// adoptionLeadsProjectHome puts repository blockers and active repair above the request form.
export function adoptionLeadsProjectHome(
  adoption: WorkspaceAdoption | undefined,
  repair: TestRepair | undefined,
  hasMigration: boolean,
): boolean {
  if (isActiveTestRepair(repair) || hasMigration) return true;
  return adoption !== undefined && (
    adoptionBlocksStart(adoption) ||
    baselineAwaitsCleanup(adoption) ||
    adoption.next_action === "confirm_check_stopped" ||
    adoption.next_action === "restart_check" ||
    adoption.next_action === "retry_design_dependencies" ||
    adoption.next_action === "retry_service_imports"
  );
}

// isGoRepositoryClass reports whether cls is one of the existing Go module classes.
export function isGoRepositoryClass(cls: RepositoryInspection["class"]): boolean {
  return cls === "go" || cls === "goa_off_path" || cls === "goa_golden_path";
}

// canRunFirstBaseline identifies a committed module that has yet to be tested.
export function canRunFirstBaseline(adoption: WorkspaceAdoption | undefined): boolean {
  return adoption !== undefined && adoption.next_action === "run_baseline" &&
    adoption.baseline === undefined && adoption.repository.commit !== undefined &&
    isGoRepositoryClass(adoption.repository.class);
}

// needsAdoptionStrategy reports whether the repository is an existing Go module
// outside the Golden Path where the owner chooses between adopting with their
// request or migrating existing behavior first.
export function needsAdoptionStrategy(adoption: WorkspaceAdoption | undefined): boolean {
  if (adoption === undefined || currentServiceImports(adoption) !== undefined) return false;
  return adoption.repository.class === "go" || adoption.repository.class === "goa_off_path";
}

// firstRequestStrategyRepository returns the inspected repository when the
// composer can offer its choice between joint and separate adoption.
export function firstRequestStrategyRepository(adoption: WorkspaceAdoption | undefined): RepositoryInspection | undefined {
  if (adoption === undefined || adoptionBlocksStart(adoption) ||
    !canStartRepositoryBrief(adoption) || !needsAdoptionStrategy(adoption)) return undefined;
  return adoption.repository;
}

// resolveStrategySelection returns the explicit strategy sent to the server,
// defaulting to adopt_with_request when no choice has been saved yet.
export function resolveStrategySelection(choice: AdoptionStrategy | undefined): AdoptionStrategy {
  return choice === "migrate_first" ? "migrate_first" : "adopt_with_request";
}

// needsServiceChoice reports whether the current repository inspection has no
// auto-detected serving entrypoint and therefore requires a per-request service choice.
export function needsServiceChoice(adoption: WorkspaceAdoption | undefined): boolean {
  if (adoption === undefined) return false;
  return adoption.repository.findings.some((finding) => finding.code === "no_serving_entrypoint");
}

// resolveServiceSelection maps the current repository's main packages and any
// remembered choice to the exact AdoptionService value rendered and submitted.
export function resolveServiceSelection(
  mainPackages: readonly string[],
  choice: AdoptionService | undefined,
): AdoptionService {
  if (mainPackages.length === 0) {
    return { type: "new_service", value: {} };
  }
  if (choice?.type === "new_service") {
    return { type: "new_service", value: {} };
  }
  if (choice?.type === "existing" && mainPackages.includes(choice.value.package_dir)) {
    return choice;
  }
  return { type: "existing", value: { package_dir: mainPackages[0] } };
}

// canStartRepositoryBrief reports whether Start designing should invoke
// start_repository_brief against the observed Go commit rather than submit_brief.
export function canStartRepositoryBrief(adoption: WorkspaceAdoption | undefined): boolean {
  if (adoption === undefined || adoption.repository.commit === undefined) return false;
  if (!isGoRepositoryClass(adoption.repository.class)) return false;
  // A request saved while an earlier check waits for the owner's
  // confirmation keeps this commit and waits, where the server accepts one.
  if (adoption.next_action === "confirm_check_stopped") return adoption.unconfirmed_check?.accepts_requests === true;
  if (adoption.next_action === "wait_for_repository_check") return adoption.repository_check_wait?.accepts_requests === true;
  return adoption.next_action === "run_baseline" ||
    adoption.next_action === "wait_for_baseline" ||
    adoption.next_action === "restart_check" ||
    adoption.next_action === "fix_tests" ||
    baselineAwaitsCleanup(adoption) ||
    hasServiceCheck(adoption) ||
    adoption.next_action === "review_service_imports" ||
    adoption.next_action === "send_request";
}

// A missing service inventory can need a separate check after tests pass.
export function hasServiceCheck(adoption: WorkspaceAdoption | undefined, migration?: RepositoryMigration): boolean {
  return serviceCheckStep(adoption, migration) !== undefined;
}

// serviceCheckStep reads the check state shared by the saved request and Discover.
export function serviceCheckStep(adoption: WorkspaceAdoption | undefined, migration?: RepositoryMigration) {
  if (migration !== undefined && migration.state !== "waiting_for_baseline") return undefined;
  const action = adoption?.next_action;
  if (action === "prepare_service_imports" || action === "checking_service_imports" || action === "retry_service_imports" ||
    action === "check_design_dependencies" || action === "checking_design_dependencies" || action === "retry_design_dependencies") {
    return action;
  }
  return undefined;
}

export interface DesignStartNoticeOptions {
  migration?: boolean;
  commit?: string;
}

// Start and retry actions name the check and why it runs before design.
export function designStartNotice(
  adoption: WorkspaceAdoption | undefined,
  options?: DesignStartNoticeOptions,
): string | undefined {
  const migration = options?.migration === true;
  const commit = options?.commit;
  switch (adoption?.next_action) {
    case "run_baseline":
      return "Highbay runs your tests locally to catch existing failures before design. If they fail, your request stays saved and design waits.";
    case "prepare_service_imports":
    case "retry_service_imports": {
      const design = commit === undefined ? "the committed Goa design" : `the Goa design on commit ${commit}`;
      return `Highbay runs ${design} locally to check service boundaries${migration ? " before migration" : ""}.`;
    }
    case "checking_service_imports":
      return "Highbay is comparing service imports with the committed Goa design.";
    case "check_design_dependencies":
    case "retry_design_dependencies":
      return "Highbay checks the committed Go dependencies. It runs any needed repository tests and Goa design checks locally.";
    case "checking_design_dependencies":
      switch (adoption.dependency_check?.state) {
        case "stopping":
          return heldDesign("dependencies");
        case "passed":
          // The badge says the check passed, once; nothing runs for it now.
          return undefined;
        default:
          return dependencyCheckPurpose;
      }
    case "restart_check":
      return heldDesign(restartableCheck(adoption)?.check === "dependencies" ? "dependencies" : "baseline");
  }
}

// RepositoryCheck names one first-use check the owner can stop and restart:
// the design dependency check or the baseline tests.
export interface RepositoryCheck {
  opID: string;
  check: "dependencies" | "baseline";
}

// RepositoryCheckChange names an action on a check already displayed in Discover.
export type RepositoryCheckChange = "stop" | "restart" | "retry_cleanup";

// CheckAction is the owner's action on the first-use check with opID, such as
// a Stop, a Restart or a confirmation that its commands ended: the request
// still in flight, or the refusal shown beside that check alone. Another
// check never shows it.
export interface CheckAction<Step> {
  opID: string;
  pending: Step | null;
  error: string | null;
}

// runningCheckFor attaches progress only to the check it describes.
export function runningCheckFor(adoption: WorkspaceAdoption | undefined, opID: string | undefined): RunningRepositoryCheck | undefined {
  const running = adoption?.running_check;
  return running?.op_id === opID ? running : undefined;
}

// unsavedCheckResult returns why Highbay couldn't save the result of the
// check the workspace waits for, while it retries the save. That check's
// helper returned, so no view says it still runs, and only its saved result
// says whether its Go commands ended.
function unsavedCheckResult(adoption: WorkspaceAdoption): UnsavedRepositoryCheck | undefined {
  const check = adoption.next_action === "wait_for_baseline" ? adoption.baseline
    : adoption.next_action === "checking_design_dependencies" ? adoption.dependency_check : undefined;
  const progress = runningCheckFor(adoption, check?.op_id)?.progress;
  return progress?.type === "unsaved" ? progress.value : undefined;
}

// stoppableCheck returns the check the owner can stop now, while Highbay
// still runs it. Every view that offers Stop asks this function, so the button
// appears only beside the running check and never outlives the server's stop
// window.
export function stoppableCheck(adoption: WorkspaceAdoption | undefined): RepositoryCheck | undefined {
  switch (adoption?.next_action) {
    case "checking_design_dependencies": {
      const check = adoption.dependency_check;
      const running = runningCheckFor(adoption, check?.op_id);
      return check?.state === "running" && running?.progress.type === "preparing"
        ? { opID: check.op_id, check: "dependencies" } : undefined;
    }
    case "wait_for_baseline": {
      // Highbay cannot stop a check that started before this server, nor
      // one whose result it is still saving.
      const progress = runningCheckFor(adoption, adoption.baseline?.op_id)?.progress.type;
      return adoption.baseline?.state === "running" && progress !== "unobserved" && progress !== "unsaved"
        ? { opID: adoption.baseline.op_id, check: "baseline" } : undefined;
    }
  }
}

// RunningCheckReport is what Highbay observed of a running check last, at two
// lengths from one observation: fact leads with what changes, for a one-line
// row, and sentence is the card's and the activity list's full sentence,
// which follows the check's name and never repeats it. fact is absent when
// this server observed nothing of the check, so a one-line row names the
// check instead.
export type RunningCheckReport = { fact?: string; sentence: string };

// runningCheckReport says what Highbay observed of a running check last: its
// step, the packages go test checked so far, that this server cannot follow
// or stop it and that the page updates by itself once it ends, or that
// Highbay keeps trying to save its result and, on a full disk, what frees the
// next try. A check this server cannot follow may already have ended, so its
// sentence claims neither that it runs nor a result; when its helper releases
// the check's folder, the server settles it (settleSavedDependencyCheck) and
// the workspace changes. go test reports no total, so the count never
// implies remaining work; the short count leads with failures, which a narrow
// row must not cut off. A step's sentence says why the step runs when no
// other line of its card does. A failed save says nothing about the check's
// commands, which only its saved result reports. lastHeard dates a step or
// count to the page's last answer from Highbay.
export function runningCheckReport({ progress }: RunningRepositoryCheck, lastHeard = false): RunningCheckReport {
  const heard = lastHeard ? " when last heard" : "";
  const observed = (fact: string) => lastHeard ? `Last heard: ${fact}` : fact;
  switch (progress.type) {
    case "preparing": {
      // The dependency check's card has no other line that says why it
      // runs, so its sentences give the reason; the fact stays short.
      const steps = {
        source: { fact: "Copying the committed module", sentence: "Copying the committed module" },
        modules: { fact: "Downloading Go modules", sentence: "Downloading Go modules" },
        dependency_source: {
          fact: "Preparing the repository",
          sentence: "Preparing the repository to read this commit’s Go module versions",
        },
        dependencies: {
          fact: "Comparing Go module versions",
          sentence: "Comparing this commit’s Go module versions with the versions Highbay needs to read its design",
        },
        repair_design: { fact: "Evaluating the committed design", sentence: "Evaluating the committed design" },
      } satisfies Record<typeof progress.value.step, { fact: string; sentence: string }>;
      const step = steps[progress.value.step];
      return { fact: observed(step.fact), sentence: lastHeard ? `Last heard: ${step.sentence}.` : `${step.sentence}.` };
    }
    case "testing": {
      const { finished, failed } = progress.value;
      if (finished === 0) {
        return {
          fact: observed("No package checked yet"),
          sentence: lastHeard ? "Running tests. No package had been checked when last heard." : "Running tests. No package checked yet.",
        };
      }
      const checked = `${finished} ${finished === 1 ? "package" : "packages"} checked`;
      // A narrow row cuts its end, so the short form leads with failures.
      return failed === 0
        ? { fact: observed(checked), sentence: `Running tests: ${checked}${heard}.` }
        : { fact: observed(`${failed} failed · ${checked}`), sentence: `Running tests: ${checked}, ${failed} failed${heard && `,${heard}`}.` };
    }
    case "unobserved":
      return {
        sentence: "After a restart, Highbay can’t track or stop this check. This page updates automatically when it ends.",
      };
    case "unsaved":
      return progress.value.reason === "no_space" ? {
        fact: "Disk full · result not saved",
        sentence: "The check result isn’t saved: the disk with Highbay’s state folder is full. Free some space so the next try can save it.",
      } : { fact: unsavedResultLabel, sentence: "The check result isn’t saved yet. Trying again." };
  }
}

// baselineTestsPurpose says what the baseline tests a running check runs
// are for, beside its progress, to someone who finds the check already
// running.
export const baselineTestsPurpose = "These tests show which failures were already present before your change.";

// dependencyCheckPurpose says why the design dependency check runs, where no
// step sentence of the running check already says it: before this server
// observes the check, and for a check an earlier server started.
export const dependencyCheckPurpose = "Highbay checks that this commit’s Go dependencies support its design.";

// unsavedResultLabel names a check whose result Highbay retries to save, on
// the setup badge and on the check's own badge alike.
export const unsavedResultLabel = "Result not saved";

// restartableCheck returns the check the owner stopped on the checked-out
// commit, which only its restart starts again.
export function restartableCheck(adoption: WorkspaceAdoption | undefined): RepositoryCheck | undefined {
  return adoption?.next_action === "restart_check" ? checkoutStoppedCheck(adoption) : undefined;
}

// checkoutStoppedCheck names the saved stop even while a restart cannot run.
export function checkoutStoppedCheck(adoption: WorkspaceAdoption | undefined): RepositoryCheck | undefined {
  if (adoption === undefined || checkoutSetupStep(adoption) !== "restart_check") return undefined;
  if (adoption.dependency_check?.state === "stopped") return { opID: adoption.dependency_check.op_id, check: "dependencies" };
  if (adoption.baseline?.failure_reason === "stopped") return { opID: adoption.baseline.op_id, check: "baseline" };
}

// checkSubject names a first-use check in the owner's copy.
export function checkSubject(check: RepositoryCheck["check"]): string {
  return check === "dependencies" ? "the dependency check" : "the tests";
}

// stopHoldsDesign tells the owner, before Stop, that design waits for the
// restart for every request saved on the commit, the open one included. Design
// is what a stop holds for each of them: a request started while the check ran
// may already have reached the Architect, and one saved earlier waits whole.
export function stopHoldsDesign(check: RepositoryCheck["check"]): string {
  return check === "dependencies"
    ? "If you stop the dependency check, design for every request saved on this commit waits until you restart it."
    : "If you stop the tests, design for every request saved on this commit waits until you restart them.";
}

// OpenRequestCheck says how the check on a card bears on the saved request
// open on the page: the request waits on that check of its own commit
// ("waits"), or it is saved on another commit, which the check cannot advance
// ("other_commit").
export type OpenRequestCheck = "waits" | "other_commit";

// heldDesign says what a stopping or stopped check holds. On a saved
// request's page it says what the check means for that request: design for
// it waits, or a restart of another commit's check leaves it where it was
// saved. Elsewhere design waits for every request saved on the commit the
// card names. The badge already names the check's state.
export function heldDesign(check: RepositoryCheck["check"], request?: OpenRequestCheck): string {
  const subject = checkSubject(check);
  switch (request) {
    case "waits":
      return `Design for your request waits until you restart ${subject}.`;
    case "other_commit":
      return `Restarting ${subject} won’t move your request to this commit.`;
    case undefined:
      return `Design for requests saved on this commit waits until you restart ${subject}.`;
  }
}

// dependencyCheckFailure is the alert for a dependency check that failed on
// this commit, which the owner retries.
export function dependencyCheckFailure(adoption: WorkspaceAdoption | undefined): string | undefined {
  const check = adoption?.dependency_check;
  return adoption?.next_action === "retry_design_dependencies" && check?.state === "failed" ? check.message : undefined;
}

// shortCommit formats a 40- or 64-character Git commit digest for display.
export function shortCommit(commit: string | undefined): string | undefined {
  return commit === undefined ? undefined : commit.slice(0, 7);
}

// checkStartedLabel says when Highbay started a check: the time alone on the
// day it started, otherwise the date first ("Dec 21, 14:02"), with the year
// when it is not the current one. startedAt is the server's RFC 3339 time.
export function checkStartedLabel(startedAt: string, now = new Date()): string {
  const started = new Date(startedAt);
  const time = started.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
  if (started.toDateString() === now.toDateString()) return time;
  const date = started.toLocaleDateString([], {
    month: "short", day: "numeric", year: started.getFullYear() === now.getFullYear() ? undefined : "numeric",
  });
  return `${date}, ${time}`;
}

// repositoryClassLabel turns the closed repository class enum into plain words.
export function repositoryClassLabel(cls: RepositoryInspection["class"]): string {
  switch (cls) {
    case "go":
      return "Existing Go repository";
    case "goa_off_path":
      return "Existing Goa repository (custom layout)";
    case "goa_golden_path":
      return "Existing Goa repository";
    case "new":
      return "Existing Git repository";
    case "not_go":
      return "Unsupported folder";
    case "scan_incomplete":
      return "Incomplete repository scan";
  }
}

// dependencyCheckLabel names what the design dependency check holding
// Highbay's check slot is doing, for Discover's badge and the project's
// Activity alike: stopping after the owner's Stop, passed while its saved
// result waits for the next step to take the slot, or checking. A passed
// check has no running progress and offers no Stop.
export function dependencyCheckLabel(check: WorkspaceAdoption["dependency_check"]): string {
  switch (check?.state) {
    case "stopping":
      return "Stopping dependency check";
    case "passed":
      return "Design dependencies passed";
    default:
      return "Checking design dependencies";
  }
}

// serviceBoundaryCheckLabel is what Discover's badge and the project's
// Activity say while the service boundary check runs.
export const serviceBoundaryCheckLabel = "Checking service boundaries";

// adoptionReadinessBadge summarizes the overall setup state for the card header.
export function adoptionReadinessBadge(adoption: WorkspaceAdoption): { variant: AdoptionBadgeVariant; label: string } {
  if (unsavedCheckResult(adoption) !== undefined) return { variant: "warning", label: unsavedResultLabel };
  switch (adoption.next_action) {
    case "resolve_findings":
      return { variant: "destructive", label: "Action needed" };
    case "prepare_dependency_update":
      return { variant: "warning", label: "Dependency update needed" };
    case "fix_tests":
      return { variant: "destructive", label: "Baseline failed" };
    case "retry_check_cleanup":
      return { variant: "warning", label: "Waiting for cleanup" };
    case "rerun_baseline":
      return { variant: "warning", label: "Needs fresh check" };
    case "wait_for_baseline":
      return adoption.baseline?.state === "stopping"
        ? { variant: "accent", label: "Stopping tests" }
        : { variant: "accent", label: "Checking baseline" };
    case "wait_for_repository_check":
      return { variant: "outline", label: "Waiting for a repository check" };
    case "restart_check":
      return restartableCheck(adoption)?.check === "dependencies"
        ? { variant: "warning", label: "Dependency check stopped" }
        : { variant: "warning", label: "Tests stopped" };
    case "run_baseline":
      return { variant: "warning", label: "Baseline needed" };
    case "check_design_dependencies":
      return { variant: "warning", label: "Check design dependencies" };
    case "checking_design_dependencies":
      return { variant: "accent", label: dependencyCheckLabel(adoption.dependency_check) };
    case "retry_design_dependencies":
      return { variant: "warning", label: "Dependency check failed" };
    case "confirm_check_stopped":
      return { variant: "warning", label: "Check paused" };
    case "prepare_service_imports":
      return { variant: "warning", label: "Check service boundaries" };
    case "checking_service_imports":
      return { variant: "accent", label: serviceBoundaryCheckLabel };
    case "retry_service_imports":
      return { variant: "warning", label: "Service boundary check failed" };
    case "review_service_imports":
      return { variant: "warning", label: "Review boundaries" };
    case "send_request":
    case "write_request":
      return { variant: "success", label: "Ready" };
  }
}

// baselineTestsLabel names the baseline tests holding the check slot, in the
// heading Work and Discover share and in the project's Activity.
export function baselineTestsLabel(adoption: WorkspaceAdoption): string {
  return unsavedCheckResult(adoption) !== undefined ? "Baseline test result not saved"
    : adoption.baseline?.state === "stopping" ? "Stopping baseline tests" : "Checking baseline tests";
}

// repositorySetupHeading names a repository setup step that can hold a saved
// request before its first proposal. Its wording is shared by Work and Discover.
export function repositorySetupHeading(adoption: WorkspaceAdoption | undefined): string | undefined {
  switch (adoption?.next_action) {
    case "confirm_check_stopped": return "Check whether the earlier commands stopped";
    case "fix_tests": return "Existing tests failed";
    case "retry_check_cleanup": return "Waiting for cleanup";
    case "rerun_baseline": return "Needs fresh check";
    case "wait_for_baseline":
      return baselineTestsLabel(adoption);
    case "wait_for_repository_check": return "Waiting for a repository check";
    case "restart_check":
      return restartableCheck(adoption)?.check === "dependencies" ? "Dependency check stopped" : "Baseline tests stopped";
    case "prepare_dependency_update": return "Update design dependencies";
    case "run_baseline": return currentBaselineRecovery(adoption)?.title ?? "Run baseline tests";
    case "resolve_findings": return "Resolve repository blockers";
  }
}

// currentBaselineRecovery applies a saved outcome only to the selected commit and module.
export function currentBaselineRecovery(adoption: WorkspaceAdoption | undefined): CheckDetails | undefined {
  if (adoption === undefined) return undefined;
  const { baseline, repository } = adoption;
  if (baseline === undefined || baseline.verdict !== undefined || baseline.commit !== repository.commit ||
      (repository.module_path !== undefined && baseline.module_path !== repository.module_path)) return undefined;
  return baselineRecovery(baseline);
}

// baselineRecovery explains only causes recorded by the operation owner, including
// a setup diagnostic retained with a verdict awaiting cleanup.
export function baselineRecovery(baseline: BaselineCheck | undefined): CheckDetails | undefined {
  if (baseline === undefined) return undefined;
  const diagnostic = baseline.message;
  if (baseline.state === "interrupted") {
    // The owner's own stop needs no saved explanation.
    if (baseline.failure_reason === "stopped") return {
      title: "Tests stopped",
      summary: { kind: "guidance", text: heldDesign("baseline") },
    };
    return baseline.failure_reason === "time_limit" ? {
      title: "Check timed out",
      summary: { kind: "guidance", text: "The check reached its time limit before the tests reported a verdict." },
      diagnostic,
    } : {
      title: "Check interrupted",
      summary: { kind: "guidance", text: "The check stopped before it could report a result." },
      diagnostic,
    };
  }
  if (baseline.state !== "setup_failed" && baseline.verdict !== "setup_failed") return undefined;
  switch (baseline.failure_reason) {
    case "dependency_preparation": return {
      title: "Couldn’t prepare dependencies",
      summary: { kind: "guidance", text: "Check that Go can download this commit’s dependencies, then retry the check." },
      diagnostic,
    };
    case "service_imports_unreadable": return {
      title: "Couldn’t check service imports",
      summary: { kind: "guidance", text: "The tests passed. Fix the file named in the original diagnostic, then commit your fix." },
      diagnostic,
    };
    default: {
      const excerpt = diagnosticExcerpt(diagnostic ?? "");
      return {
        title: "Check couldn’t finish",
        summary: excerpt === ""
          ? { kind: "guidance", text: "Run the check again." }
          : { kind: "diagnostic", text: excerpt },
        diagnostic: excerpt === diagnostic?.trim() ? undefined : diagnostic,
      };
    }
  }
}

// diagnosticExcerpt keeps the first diagnostic line readable and leaves the original
// intact for the detail view when more text was saved.
function diagnosticExcerpt(message: string): string {
  const text = message.trim();
  const newline = text.indexOf("\n");
  const line = (newline < 0 ? text : text.slice(0, newline)).trimEnd();
  const excerpt = Array.from(line).slice(0, 240).join("").trimEnd();
  return excerpt === line ? excerpt : `${excerpt}…`;
}

// findingBadge maps each finding severity to a closed Badge variant and label.
export function findingBadge(severity: RepositoryFinding["severity"]): { variant: AdoptionBadgeVariant; label: string } {
  switch (severity) {
    case "blocker":
      return { variant: "destructive", label: "Blocker" };
    case "warning":
      return { variant: "warning", label: "Notice" };
    case "info":
      return { variant: "outline", label: "Note" };
  }
}

// baselineNotReadyDetail names why the baseline cannot run yet, from the
// server-returned facts only: the next_action gate and the repository class.
// It never invites checking now, because the server refuses the check until
// next_action is run_baseline. A repository with blocker findings never
// reaches it: the adoption panel shows those blockers in place of the
// baseline card. A Go repository with no blocker finding never carries
// next_action resolve_findings today (a clean Go repository with a commit
// gets run_baseline); the closing sentence stays true for any such cause.
function baselineNotReadyDetail(adoption: WorkspaceAdoption): string {
  const { repository } = adoption;
  if (!isGoRepositoryClass(repository.class)) {
    return "There are no Go tests to check in this repository.";
  }
  return "Highbay checks the baseline tests once the repository is ready.";
}

// repositoryCheckWaitDetail names who can act next and what becomes available
// when Highbay settles the check holding up this checkout.
export function repositoryCheckWaitDetail(wait: NonNullable<WorkspaceAdoption["repository_check_wait"]>): string {
  const action = {
    run_baseline: "run baseline tests here",
    restart_check: "restart the stopped check",
    fix_tests: "rerun the tests here or start a repair",
    prepare_dependency_update: "prepare the dependency update",
    rerun_baseline: "run a fresh check",
  }[wait.blocked_step];
  if (wait.reason.type === "reading_saved_check") {
    return `Highbay is recovering its saved repository check before you can ${action}.`;
  }
  const { check, commit, module_path: modulePath } = wait.reason.value;
  const work = {
    dependencies: `the dependency check for ${modulePath}`,
    baseline: `checking ${modulePath}`,
    service_imports: `the service boundary check for ${modulePath}`,
  }[check];
  return `Highbay needs to finish ${work} at commit ${shortCommit(commit)} before you can ${action}.`;
}

// baselineSummary explains the latest baseline check, keeping earlier-commit
// evidence distinct from the current commit and setup failures distinct from test failures.
// An available check with no previous result needs only its action.
export function baselineSummary(adoption: WorkspaceAdoption): BaselineSummary | undefined {
  const { repository, baseline, repository_check_wait: wait } = adoption;
  const currentCommit = repository.commit;
  const currentShort = shortCommit(currentCommit);
  const differentModule = baseline !== undefined && repository.module_path !== undefined &&
    baseline.module_path !== repository.module_path;
  const stale = baseline !== undefined && currentCommit !== undefined && (baseline.commit !== currentCommit || differentModule);
  if (wait !== undefined && wait.blocked_step !== "rerun_baseline") {
    const detail = repositoryCheckWaitDetail(wait);
    if (wait.blocked_step === "fix_tests") {
      return { badgeVariant: "destructive", badgeLabel: "Tests failed", heading: "Baseline tests", detail, stale };
    }
    if (wait.blocked_step === "restart_check") {
      const dependencies = checkoutStoppedCheck(adoption)?.check === "dependencies";
      const heading = dependencies ? "Design dependency check" : "Baseline tests";
      return { badgeVariant: "warning", badgeLabel: "Stopped", heading, detail, stale };
    }
    return { badgeVariant: "outline", badgeLabel: "Waiting", heading: "Baseline tests", detail, stale };
  }
  if (baseline === undefined) {
    if (currentShort !== undefined && adoption.next_action === "run_baseline") return undefined;
    return {
      badgeVariant: "outline",
      badgeLabel: "Not checked",
      heading: "Baseline tests",
      detail: currentShort === undefined
        ? "Create an initial Git commit before running baseline tests."
        : baselineNotReadyDetail(adoption),
      stale: false,
    };
  }
  const checkedShort = shortCommit(baseline.commit) ?? baseline.commit;
  if (stale) {
    const subject = differentModule && baseline.commit === currentCommit
      ? `An earlier check of ${baseline.module_path}` : `The check on earlier commit ${checkedShort}`;
    const prior = baseline.verdict !== undefined
      ? `${subject} saved a result whose cleanup Highbay couldn’t verify.`
      : baseline.state === "passed"
      ? `${subject} passed.`
      : baseline.state === "tests_failed"
        ? `${subject} found failing tests.`
        : baseline.state === "running" || baseline.state === "stopping"
          ? `${subject} is still finishing.`
          : baseline.failure_reason === "stopped"
            ? `${subject} was stopped.`
            : `${subject} did not finish.`;
    return {
      badgeVariant: "warning",
      badgeLabel: "Outdated",
      heading: "Baseline tests",
      detail: currentShort === undefined
        ? prior
        : adoption.next_action === "run_baseline"
          ? `${prior} Baseline tests will run on commit ${currentShort} when you start designing, or you can check it now.`
          : `${prior} ${baselineNotReadyDetail(adoption)}`,
      stale: true,
    };
  }
  if (baseline.state === "cleanup_pending" || baseline.state === "cleanup_unverified") {
    const verdict = {
      passed: "Baseline tests passed",
      tests_failed: "Existing tests failed",
      setup_failed: "The check couldn’t finish",
    };
    const result = baseline.verdict === undefined ? undefined : verdict[baseline.verdict];
    const pending = baseline.state === "cleanup_pending";
    const blocked = pending
      ? "Highbay needs to verify that it removed this check’s temporary files before it can use the result."
      : "Highbay couldn’t confirm this check’s temporary files were removed, so it can’t use this result.";
    const detail = result === undefined ? blocked : `${result} on commit ${checkedShort}. ${blocked}`;
    return {
      badgeVariant: "warning",
      badgeLabel: pending ? "Waiting for cleanup" : "Needs fresh check",
      heading: "Baseline tests",
      detail: wait === undefined ? detail : `${detail} ${repositoryCheckWaitDetail(wait)}`,
      stale: false,
    };
  }
  const recovery = baselineRecovery(baseline);
  if (recovery !== undefined) {
    return {
      badgeVariant: "warning",
      badgeLabel: recovery.title,
      heading: "Baseline tests",
      detail: recovery.summary.text,
      stale: false,
    };
  }
  switch (baseline.state) {
    case "running":
      // Its running_check, which the server attaches to every running
      // baseline, supplies the card's words.
      return { badgeVariant: "accent", badgeLabel: "Running", heading: "Baseline tests", stale: false };
    case "stopping":
      return {
        badgeVariant: "accent",
        badgeLabel: "Stopping",
        heading: "Baseline tests",
        detail: heldDesign("baseline"),
        stale: false,
      };
    case "passed":
      return {
        badgeVariant: "success",
        badgeLabel: "Passed",
        heading: "Baseline tests",
        stale: false,
      };
    case "tests_failed":
      return {
        badgeVariant: "destructive",
        badgeLabel: "Tests failed",
        heading: "Baseline tests",
        detail: adoption.next_action === "fix_tests"
          ? `Checked commit ${checkedShort}. Rerun the tests locally. Commit your fix to test it here.`
          : `Checked commit ${checkedShort}.`,
        stale: false,
      };
  }
}

// deliveryRowLabel returns the Designing-band row label for a saved brief
// before it has a proposal, aligned with the server's projected action.
export function deliveryRowLabel(
  change: Pick<WorkspaceChange, "change_id" | "state" | "delivery" | "action">,
  adoption: WorkspaceAdoption | undefined,
  testRepair?: TestRepair,
  migration?: RepositoryMigration,
): string | undefined {
  if (change.state === "proposal") return undefined;
  if (baselineAwaitsCleanup(adoption) && change.delivery?.commit === adoption?.repository.commit) {
    return repositorySetupHeading(adoption);
  }
  // A check that waits for the owner's confirmation holds every request,
  // migrations included, until the owner confirms its commands ended.
  if (adoption?.next_action === "confirm_check_stopped") return repositorySetupHeading(adoption);
  const held = migration?.feature_change_id === change.change_id ? migration : undefined;
  if (adoption !== undefined && hasServiceCheck(adoption, held) &&
    (change.delivery?.commit === adoption.repository.commit || held !== undefined)) {
    return adoptionReadinessBadge(adoption).label;
  }
  if (held !== undefined) {
    const recovery = held.state === "waiting_for_baseline" ? currentBaselineRecovery(adoption) : undefined;
    if (recovery !== undefined && !isActiveTestRepair(testRepair)) return recovery.title;
    return migrationRowLabel(held, change.action, testRepair, checkoutSetupStep(adoption) === "fix_tests");
  }
  const currentCommit = adoption?.repository.commit;
  if (change.action === "start") {
    if (adoption?.next_action === "review_service_imports") return "Review existing service boundaries";
    if (change.delivery !== undefined && currentCommit !== undefined && change.delivery.commit !== currentCommit) {
      return "Commit changed";
    }
    if (needsServiceChoice(adoption)) return "Choose service";
    return "Ready to start";
  }
  const setupHeading = repositorySetupHeading(adoption);
  if (change.state === "reading" && setupHeading === undefined) return "Being drafted";
  if (change.delivery === undefined) return repairRowLabel(testRepair) ?? setupHeading ?? "Starting the Architect";
  if (change.action === "retry") return "Needs retry";
  if (setupHeading !== undefined || change.delivery.state === "queued") {
    return repairRowLabel(testRepair) ?? setupHeading ?? "Waiting for baseline";
  }
  switch (change.delivery.state) {
    case "sending":
      return "Sending to Architect";
    case "sent":
      return "Sent to Architect";
    case "retry":
      return "Needs retry";
  }
}
