// Pure presentation helpers for first-use existing-repository Discover state.
import type {
  BaselineCheck, BaselineTestFailurePage, BaselineTestSource, BriefDelivery, RepositoryFinding, RepositoryInspection, RepositoryMigration, ServiceImportReview,
  TestRepair, WorkspaceAdoption, WorkspaceChange,
} from "../types";
import { migrationRowLabel } from "./migration";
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

// migrationRestartNeedsImportReview reports when a passing rerun found exceptions
// the owner must choose how to handle before the saved migration can restart.
export function migrationRestartNeedsImportReview(
  adoption: WorkspaceAdoption | undefined,
  migration: RepositoryMigration | undefined,
): boolean {
  return migration?.state === "restart" && adoption?.next_action === "review_service_imports";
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
  text: string;
  nextCursor: string | undefined;
  capturedBytes: number;
  droppedBytes: number;
  error: string | null;
  fromFailure: boolean;
  failures?: BaselineFailureList;
  source?: BaselineSourceRead;
}

// BaselineEvidence identifies the check that produced the open log or source.
export interface BaselineEvidence {
  commit: string;
  earlier: boolean;
}

// baselineEvidenceForOperation identifies a result still held by Discover or
// pinned to a saved repair. Moving the checkout or replacing the current check
// can make the open result earlier without changing its operation or commit.
export function baselineEvidenceForOperation(
  opID: string, adoption: WorkspaceAdoption | undefined, repair: TestRepair | undefined,
): BaselineEvidence | undefined {
  const current = adoption?.baseline;
  if (current?.op_id === opID) {
    return { commit: current.commit, earlier: current.commit !== adoption?.repository.commit };
  }
  const previous = adoption?.previous_baseline;
  if (previous?.op_id === opID) {
    return { commit: previous.commit, earlier: true };
  }
  const start = repair?.reason;
  if (start?.type === "failed_baseline" && start.value.op_id === opID) {
    return { commit: start.value.commit, earlier: true };
  }
}

// BaselineSourceRead opens one failed test from the log without losing its saved pages.
export type BaselineSourceRead = { package: string; test: string } & (
  | { state: "loading" }
  | { state: "ready"; result: BaselineTestSource }
  | { state: "unavailable"; message: string }
);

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
export function adoptionBlocksStart(adoption: WorkspaceAdoption | undefined): boolean {
  return adoption?.next_action === "resolve_findings" || adoption?.next_action === "prepare_dependency_update";
}

// adoptionLeadsProjectHome puts active repository setup above the request form.
export function adoptionLeadsProjectHome(
  adoption: WorkspaceAdoption | undefined,
  repair: TestRepair | undefined,
  hasMigration: boolean,
): boolean {
  if (isActiveTestRepair(repair) || hasMigration) return true;
  return adoption !== undefined && (
    adoptionBlocksStart(adoption) ||
    adoption.next_action === "fix_tests" ||
    adoption.next_action === "retry_design_dependencies" ||
    adoption.next_action === "retry_service_imports"
  );
}

// isGoRepositoryClass reports whether cls is one of the existing Go module classes.
export function isGoRepositoryClass(cls: RepositoryInspection["class"]): boolean {
  return cls === "go" || cls === "goa_off_path" || cls === "goa_golden_path";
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
  return adoption.next_action === "run_baseline" ||
    adoption.next_action === "wait_for_baseline" ||
    adoption.next_action === "fix_tests" ||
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

// Start and retry actions explain which repository code can run.
export function designStartNotice(
  adoption: WorkspaceAdoption | undefined,
  options?: DesignStartNoticeOptions,
): string | undefined {
  const migration = options?.migration === true;
  const commit = options?.commit;
  switch (adoption?.next_action) {
    case "run_baseline":
      return "Starting can run repository tests with your file and network access.";
    case "prepare_service_imports":
      if (commit !== undefined) {
        return migration
          ? `To check service boundaries on commit ${commit} before migrating, Highbay will run the committed design code on this computer with your file and network access.`
          : `To check service boundaries on commit ${commit}, Highbay will run the committed design code on this computer with your file and network access.`;
      }
      return migration
        ? "To check service boundaries before migrating, Highbay will run the committed design code on this computer with your file and network access."
        : "To check service boundaries, Highbay will run the committed design code on this computer with your file and network access.";
    case "retry_service_imports":
      return `To retry the service boundary check${commit === undefined ? "" : ` on commit ${commit}`}${migration ? " before migrating" : ""}, Highbay will run the committed design code on this computer with your file and network access.`;
    case "checking_service_imports":
      return "Highbay is running the committed design code on this computer with your file and network access.";
    case "check_design_dependencies":
    case "retry_design_dependencies":
      return "Highbay checks the committed Go dependencies before notifying the Architect. If needed, repository tests and committed Goa design code run with your file and network access.";
    case "checking_design_dependencies":
      return "Highbay is checking the dependencies of this commit before notifying the Architect.";
  }
}

// shortCommit formats a 40- or 64-character Git commit digest for display.
export function shortCommit(commit: string | undefined): string | undefined {
  return commit === undefined ? undefined : commit.slice(0, 7);
}

// repositoryClassLabel turns the closed repository class enum into plain words.
export function repositoryClassLabel(cls: RepositoryInspection["class"]): string {
  switch (cls) {
    case "go":
      return "Existing Go repository";
    case "goa_off_path":
      return "Existing Goa repository (custom layout)";
    case "goa_golden_path":
      return "Existing Goa repository (Golden Path)";
    case "new":
      return "Existing Git repository";
    case "not_go":
      return "Unsupported folder";
    case "scan_incomplete":
      return "Incomplete repository scan";
  }
}

// adoptionReadinessBadge summarizes the overall setup state for the card header.
export function adoptionReadinessBadge(adoption: WorkspaceAdoption): { variant: AdoptionBadgeVariant; label: string } {
  switch (adoption.next_action) {
    case "resolve_findings":
      return { variant: "destructive", label: "Action needed" };
    case "prepare_dependency_update":
      return { variant: "warning", label: "Dependency update needed" };
    case "fix_tests":
      return { variant: "destructive", label: "Baseline failed" };
    case "wait_for_baseline":
      return { variant: "accent", label: "Checking baseline" };
    case "run_baseline":
      return { variant: "warning", label: "Baseline needed" };
    case "check_design_dependencies":
      return { variant: "warning", label: "Check design dependencies" };
    case "checking_design_dependencies":
      return { variant: "accent", label: "Checking design dependencies" };
    case "retry_design_dependencies":
      return { variant: "warning", label: "Dependency check failed" };
    case "prepare_service_imports":
      return { variant: "warning", label: "Check service boundaries" };
    case "checking_service_imports":
      return { variant: "accent", label: "Checking service boundaries" };
    case "retry_service_imports":
      return { variant: "warning", label: "Service boundary check failed" };
    case "review_service_imports":
      return { variant: "warning", label: "Review boundaries" };
    case "send_request":
    case "write_request":
      return { variant: "success", label: "Ready" };
  }
}

// repositorySetupHeading names a repository setup step that can hold a saved
// request before its first proposal. Its wording is shared by Work and Discover.
export function repositorySetupHeading(action: WorkspaceAdoption["next_action"] | undefined): string | undefined {
  switch (action) {
    case "fix_tests": return "Existing tests failed";
    case "wait_for_baseline": return "Checking baseline tests before starting";
    case "prepare_dependency_update": return "Update design dependencies before starting";
    case "run_baseline": return "Run baseline tests before starting";
    case "resolve_findings": return "Resolve repository blockers before starting";
  }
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

// baselineSummary explains the latest baseline check, keeping earlier-commit
// evidence distinct from the current commit and setup failures distinct from test failures.
// An available check with no previous result needs only its action.
export function baselineSummary(adoption: WorkspaceAdoption): BaselineSummary | undefined {
  const { repository, baseline } = adoption;
  const currentCommit = repository.commit;
  const currentShort = shortCommit(currentCommit);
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
  const stale = currentCommit !== undefined && baseline.commit !== currentCommit;
  const checkedShort = shortCommit(baseline.commit) ?? baseline.commit;
  if (stale) {
    const prior = baseline.state === "passed"
      ? `Earlier commit ${checkedShort} passed.`
      : baseline.state === "tests_failed"
        ? `Earlier commit ${checkedShort} had failing tests.`
        : baseline.state === "running"
          ? `A check started on earlier commit ${checkedShort} is still finishing.`
          : `Earlier commit ${checkedShort} did not complete its check.`;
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
  switch (baseline.state) {
    case "running":
      return {
        badgeVariant: "accent",
        badgeLabel: "Running",
        heading: "Baseline tests",
        detail: "Checking for existing test failures so you can spot new ones after a change.",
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
        detail: baseline.message ??
          `Baseline tests failed on commit ${checkedShort}. Have Highbay fix them on an isolated branch for your review, or fix them yourself, commit, and check again.`,
        stale: false,
      };
    case "setup_failed":
      return {
        badgeVariant: "warning",
        badgeLabel: "Setup failed",
        heading: "Baseline tests",
        detail: baseline.message ??
          `Baseline tests could not run on commit ${checkedShort} because the check environment or dependency download failed. Fix the environment issue and try again.`,
        stale: false,
      };
    case "interrupted":
      return {
        badgeVariant: "warning",
        badgeLabel: "Interrupted",
        heading: "Baseline tests",
        detail: baseline.message ??
          `The server stopped while running baseline tests on commit ${checkedShort}. Run the baseline check again.`,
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
  const held = migration?.feature_change_id === change.change_id ? migration : undefined;
  if (adoption !== undefined && hasServiceCheck(adoption, held) &&
    (change.delivery?.commit === adoption.repository.commit || held !== undefined)) {
    return adoptionReadinessBadge(adoption).label;
  }
  if (held !== undefined) {
    if (migrationRestartNeedsImportReview(adoption, held)) return "Review existing service boundaries";
    return migrationRowLabel(held, change.action, testRepair, adoption?.next_action === "fix_tests");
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
  const setupHeading = change.delivery === undefined ? undefined : repositorySetupHeading(adoption?.next_action);
  if (change.state === "reading" && setupHeading === undefined) return "Being drafted";
  if (change.delivery === undefined) return "Starting the Architect";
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
