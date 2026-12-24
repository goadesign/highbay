// Discover summary, readiness findings, baseline test controls, per-request
// service selector, and captured check-output pane for existing repositories.
import React, { useId, useLayoutEffect, useRef, useState } from "react";
import { Badge, Button, DetailPane, LinkButton, PillSwitch, Select, WorkspaceLink } from "../../ui";
import type { WorkspaceAddress } from "../../domain/journey";
import type {
  BaselineTestFailure, DependencyFloorBlock, RepositoryFinding,
  RepositoryFindingFileSummary, RepositoryInspection, WorkspaceAdoption, WorkspaceChange,
} from "../../types";
import {
  adoptionReadinessBadge, baselineRecovery, baselineSummary, canRunFirstBaseline, dependencyCheckFailure, designStartNotice,
  findingBadge, hasServiceCheck, isGoRepositoryClass,
  heldDesign, repositoryBlockers, repositoryClassLabel, resolveServiceSelection, resolveStrategySelection, restartableCheck,
  shortCommit, stopHoldsDesign, stoppableCheck,
  type AdoptionService, type AdoptionStrategy, type BaselineEvidence, type BaselineOutputState,
  type BoundaryChoice, type BoundaryReview, type OpenCheckOutput, type OpenRequestCheck,
} from "../../domain/adoption";
import { displayFilePath } from "../../domain/file-paths";
import { BaselineTestFailures, CodeIdentifier } from "./baseline-test-failures";
import { BaselineTestSourceView } from "./baseline-test-source";
import { CheckOutputLog } from "./check-output-log";
import type { AffectedFilesSelection } from "./affected-files-pane";
import {
  DependencyCheckSection, RepositoryCheckButtons, type RepositoryCheckControls,
} from "./repository-check-actions";

// FindingFilesRenderer receives the bounded list of files the scan can supply.
type FindingFilesRenderer = (files: RepositoryFindingFileSummary, title: string) => React.ReactNode;

export interface ServiceCheckActionState {
  brief?: Pick<WorkspaceChange, "change_id" | "summary" | "action">;
  starting?: boolean;
  error?: string | null;
  onRetry?: () => void;
  onNavigate?: (address: WorkspaceAddress) => void;
}

interface AdoptionPanelProps {
  adoption: WorkspaceAdoption;
  disabled: boolean;
  startingBaseline: boolean;
  baselineError: string | null;
  // checkControls stop the running dependency check or tests and restart the
  // one the owner stopped. Absent, the panel shows neither Stop nor Restart.
  checkControls?: RepositoryCheckControls;
  canStartRepair?: boolean;
  startingRepair?: boolean;
  repairError?: string | null;
  primaryBaselineAction?: boolean;
  showBoundaryReviewBadge?: boolean;
  hideServiceNotice?: boolean;
  strategyChoiceShown?: boolean;
  requestSaved?: boolean;
  baselineContinuesRequest?: boolean;
  hasUnsavedRequest?: boolean;
  serviceCheckAction?: ServiceCheckActionState;
  outputOpen?: boolean;
  placement?: "above" | "below";
  // inFeatureBrief places the panel under a saved request's own page heading. Unless the request
  // only waits, that heading names a service-side check holding it, so the panel omits its badge.
  inFeatureBrief?: boolean;
  // openRequest says how the checkout's check bears on the saved request open
  // on the page. When the request waits on it, the request names the same
  // commit, so the panel leaves it out. Otherwise the panel names its commit,
  // and a stopped check says a restart leaves the request where it was saved.
  openRequest?: OpenRequestCheck;
  onRunBaseline: (commit: string) => void;
  onRerunBaseline: (opID: string) => void;
  onStartRepair?: (commit: string) => void;
  onOpenOutput: OpenCheckOutput;
  onOpenBaselineOutput?: OpenCheckOutput;
  // onRefresh reads the workspace again, which scans the repository again. It
  // resolves true once that read, or a later read of the same page that
  // replaced it, is shown.
  onRefresh: () => Promise<boolean>;
  renderFindingFiles: FindingFilesRenderer;
}

// DependencyUpdate shows the dependency versions that block design evaluation.
export function DependencyUpdate({
  block, disabled, starting, error, onPrepare,
}: {
  block: DependencyFloorBlock;
  disabled: boolean;
  starting: boolean;
  error: string | null;
  onPrepare?: () => void;
}) {
  return (
    <section className="adoption-card" aria-label="Dependency update">
      <h2>The design needs newer dependencies</h2>
      <ul className="adoption-findings">
        {block.modules.map((module) => (
          <li key={module.module}>
            <code>{module.module}</code> uses {module.resolved_version}. Highbay prepares an update to {module.floor}.
          </li>
        ))}
      </ul>
      <p className="adoption-finding-detail">
        Highbay starts a separate agent with the Architect settings from Models when available.
        You can review the update before applying it.
      </p>
      {error === null ? null : <p role="alert" className="workspace-error">{error}</p>}
      {onPrepare === undefined ? null : (
        <div className="adoption-actions">
          <Button variant="primary" disabled={disabled || starting} onClick={onPrepare}>
            {starting ? "Preparing update…" : "Prepare dependency update"}
          </Button>
        </div>
      )}
    </section>
  );
}

// AdoptionPanel presents observed repository facts, readiness findings, and the
// baseline check state driven strictly by the server's WorkspaceAdoption state.
export function AdoptionPanel({
  adoption,
  disabled,
  startingBaseline,
  baselineError,
  checkControls,
  canStartRepair = false,
  startingRepair = false,
  repairError = null,
  primaryBaselineAction = false,
  showBoundaryReviewBadge = true,
  hideServiceNotice = false,
  strategyChoiceShown = false,
  requestSaved = false,
  baselineContinuesRequest = false,
  hasUnsavedRequest = false,
  serviceCheckAction,
  outputOpen = false,
  placement = "above",
  inFeatureBrief = false,
  openRequest,
  onRunBaseline,
  onRerunBaseline,
  onStartRepair,
  onOpenOutput,
  onOpenBaselineOutput,
  onRefresh,
  renderFindingFiles,
}: AdoptionPanelProps) {
  const serviceNoticeID = useId();
  const baselineNoticeID = useId();
  const { repository, baseline, next_action: next } = adoption;
  if (repository.dependency_floor_block !== undefined) {
    const commit = repository.commit;
    const prepare = canStartRepair && commit !== undefined && onStartRepair !== undefined
      ? () => onStartRepair(commit) : undefined;
    return (
      <DependencyUpdate block={repository.dependency_floor_block} disabled={disabled}
        starting={startingRepair} error={repairError} onPrepare={prepare} />
    );
  }
  const blockers = repositoryBlockers(adoption);
  if (blockers.length > 0) {
    return (
      <RepositoryBlockers adoption={adoption} blockers={blockers} disabled={disabled}
        inFeatureBrief={inFeatureBrief} hasUnsavedRequest={hasUnsavedRequest} onRefresh={onRefresh}
        renderFindingFiles={renderFindingFiles} />
    );
  }
  const headBadge = adoptionReadinessBadge(adoption);
  const currentCommit = repository.commit;
  const commitShort = shortCommit(currentCommit);
  const showBaseline = isGoRepositoryClass(repository.class) && currentCommit !== undefined;
  const committedGo = showBaseline && repository.source === "committed_tree";
  const failedCheck = next === "fix_tests";
  const servicePending = hasServiceCheck(adoption);
  const showReview = showBoundaryReviewBadge && next === "review_service_imports";
  const findings = repository.findings.filter(({ code }) =>
    code !== "missing_golden_path_assets" &&
    !(committedGo && code === "uncommitted_changes") &&
    !(hideServiceNotice && code === "no_serving_entrypoint") &&
    !(strategyChoiceShown && (code === "missing_goa_project_design" || code === "missing_goa_service_design")));
  const summary = showBaseline ? baselineSummary(adoption) : undefined;
  const checkDetails = baselineRecovery(baseline);
  const incompleteCheck = checkDetails !== undefined && !summary?.stale;
  const diagnosticExcerpt = incompleteCheck && checkDetails.summary.kind === "diagnostic"
    ? checkDetails.summary.text : undefined;
  const canRunBaseline = showBaseline && currentCommit !== undefined && next === "run_baseline";
  // Stop appears beside the check it stops, only while the server can stop it,
  // and Restart beside the check the owner stopped on this commit.
  const stoppable = checkControls?.onStop === undefined ? undefined : stoppableCheck(adoption);
  const restartable = checkControls?.onRestart === undefined ? undefined : restartableCheck(adoption);
  const stopBaseline = stoppable?.check === "baseline" ? stoppable : undefined;
  const restartBaseline = restartable?.check === "baseline" ? restartable : undefined;
  const shownBaseline = stopBaseline ?? restartBaseline;
  const baselineChangeError = shownBaseline === undefined ? null : checkControls?.changeFor(shownBaseline.opID)?.error ?? null;
  const firstCommitTest = canRunFirstBaseline(adoption) && !requestSaved && !primaryBaselineAction;
  const continuesRequest = baselineContinuesRequest
    ? "If tests pass, Highbay runs any remaining repository checks before sending your saved request to the Architect."
    : undefined;
  // Tests that are stopping or stopped on this commit hold its requests.
  const baselineHeld = restartBaseline !== undefined || (!summary?.stale && baseline?.state === "stopping");
  const baselineDetail = firstCommitTest ? undefined : canRunBaseline
    ? [summary?.detail, incompleteCheck ? undefined : "Runs your tests locally.", continuesRequest].filter(Boolean).join(" ")
    : baselineHeld ? heldDesign("baseline", openRequest)
    : stopBaseline === undefined ? summary?.detail : [summary?.detail, stopHoldsDesign("baseline")].filter(Boolean).join(" ");
  const baselineButtonLabel = startingBaseline
    ? "Starting check…"
    : incompleteCheck
      ? "Retry check"
      : summary?.stale
        ? `Check commit ${commitShort}`
        : "Test this commit";
  const baselineAction = canRunBaseline ? (
    <Button
      variant={primaryBaselineAction ? "primary" : "secondary"}
      disabled={disabled || startingBaseline}
      aria-describedby={baselineNoticeID}
      onClick={() => onRunBaseline(currentCommit)}
    >
      {baselineButtonLabel}
    </Button>
  ) : null;
  const openCheckOutput = baseline?.state === "tests_failed" || checkDetails !== undefined
    ? onOpenBaselineOutput : onOpenOutput;
  // Output is complete only once the check ends, and the owner's own stop
  // needs no explanation.
  const canViewOutput = baseline !== undefined && baseline.state !== "running" && baseline.state !== "stopping" &&
    baseline.failure_reason !== "stopped" && baseline.op_id !== "" && openCheckOutput !== undefined;
  const baselineOnlyOutput = servicePending && baseline?.state === "passed";
  const outputButtonLabel = baseline?.state === "tests_failed"
    ? "View test results"
    : baselineOnlyOutput
      ? "View baseline test output"
      : checkDetails !== undefined
        ? "View check details"
        : "View check output";
  const rerunnable = failedCheck ? baseline : undefined;
  const recovery = failedCheck && canStartRepair;
  const compactRecovery = inFeatureBrief && recovery;
  const outputPaneTitle = baseline?.state === "tests_failed" ? "Baseline tests failed"
    : baselineOnlyOutput ? "Baseline test output" : checkDetails?.title ?? "Baseline check output";
  const quietNotes = placement === "below" && findings.every((finding) => finding.severity === "info");
  const retryDependencies = next === "retry_design_dependencies";
  const showHomeServiceFailure = serviceCheckAction !== undefined && (retryDependencies || next === "retry_service_imports");
  const checkFailure = dependencyCheckFailure(adoption) ?? adoption.import_check_failure?.message;
  const dependencyRestart = restartable?.check === "dependencies";
  const homeServiceNotice = showHomeServiceFailure ? designStartNotice(adoption) : undefined;
  const retryBrief = serviceCheckAction?.brief;
  const retryStarting = serviceCheckAction?.starting === true;
  const retryError = serviceCheckAction?.error ?? null;
  const repositoryFindings = findings.length === 0 ? null : (
    <ul className="adoption-findings" aria-label={quietNotes ? "Repository notes" : "Repository findings"}
      data-quiet={quietNotes || undefined}>
      {findings.map((finding) => {
        const badge = findingBadge(finding.severity);
        return (
          <li key={finding.code} className="adoption-finding" data-severity={finding.severity}>
            <div className="adoption-finding-head">
              {quietNotes ? null : <Badge variant={badge.variant}>{badge.label}</Badge>}
              <strong>{finding.title}</strong>
            </div>
            <p className="adoption-finding-detail">{finding.detail}</p>
            {finding.files.type === "listed" ? renderFindingFiles(finding.files.value, finding.title) : null}
          </li>
        );
      })}
    </ul>
  );
  const openOutput = canViewOutput ? (
    <Button
      variant={recovery ? "primary" : next === "fix_tests" ? "secondary" : "ghost"}
      disabled={disabled}
      aria-pressed={outputOpen || undefined}
      onClick={(event) => openCheckOutput(baseline.op_id, outputPaneTitle, event.currentTarget, checkDetails)}
    >
      {outputButtonLabel}
    </Button>
  ) : null;

  return (
    <section
      className="adoption-card"
      data-placement={placement === "below" ? "below" : undefined}
      aria-label="Repository readiness"
    >
      {compactRecovery ? null : <header className="adoption-head">
        <div className="adoption-title">
          <h2>{repositoryClassLabel(repository.class)}</h2>
          <div className="adoption-meta">
            {repository.module_path === undefined ? null : <code>{repository.module_path}</code>}
            {commitShort === undefined || openRequest === "waits" ? null : (
              <span id={firstCommitTest ? baselineNoticeID : undefined}>Commit <code>{commitShort}</code></span>
            )}
            {repository.dirty && !(committedGo && failedCheck) ? (
              <span>{committedGo ? "Uncommitted changes · Checks use committed files" : "Uncommitted changes"}</span>
            ) : null}
          </div>
        </div>
        {firstCommitTest ? <div className="adoption-actions">{baselineAction}</div> : null}
        {(showBaseline && !showReview && !servicePending && !dependencyRestart) ||
          (requestSaved && headBadge.label === "Ready") || (inFeatureBrief && servicePending && openRequest !== "waits")
          ? null : <Badge variant={headBadge.variant}>{headBadge.label}</Badge>}
      </header>}
      {compactRecovery ? null : repositoryFindings}

      {showHomeServiceFailure ? (
        <div className="adoption-baseline" aria-label={retryDependencies ? "Design dependency check" : "Service boundary check"}>
          {checkFailure === undefined ? null : (
            <p className="workspace-error" role="alert">{checkFailure}</p>
          )}
          {retryBrief === undefined ? null : (
            <p className="adoption-baseline-copy">
              Saved request: <strong>{retryBrief.summary}</strong>.
            </p>
          )}
          {homeServiceNotice !== undefined && (serviceCheckAction?.onRetry !== undefined || retryBrief !== undefined) ? (
            <p className="adoption-baseline-copy" id={serviceNoticeID}>{homeServiceNotice}</p>
          ) : null}
          {retryError !== null ? <p className="workspace-error" role="alert">{retryError}</p> : null}
          <div className="adoption-actions">
            {serviceCheckAction?.onRetry === undefined ? null : (
              <Button
                variant="primary"
                aria-describedby={homeServiceNotice === undefined ? undefined : serviceNoticeID}
                disabled={disabled || retryStarting}
                onClick={serviceCheckAction.onRetry}
              >
                {retryStarting ? "Starting…" : retryDependencies ? "Retry dependency check" : "Retry boundary check"}
              </Button>
            )}
            {retryBrief !== undefined && serviceCheckAction?.onNavigate !== undefined ? (
              <WorkspaceLink
                variant={serviceCheckAction.onRetry === undefined ? "accent" : undefined}
                address={{ kind: "change", id: retryBrief.change_id }}
                onNavigate={serviceCheckAction.onNavigate}
              >
                {serviceCheckAction.onRetry === undefined ? "Open saved request to retry" : "Open saved request"}
              </WorkspaceLink>
            ) : null}
            {retryDependencies ? null : (
              <Button variant="ghost" disabled={disabled || retryStarting} onClick={onRefresh}>
                Check again
              </Button>
            )}
          </div>
        </div>
      ) : null}

      {checkControls === undefined ? null : (
        <DependencyCheckSection
          adoption={adoption} openRequest={openRequest} controls={checkControls} disabled={disabled}
        />
      )}

      {showBaseline && (!firstCommitTest || baselineError !== null) ? (
        <div className="adoption-baseline" data-recovery={compactRecovery || undefined}>
          {compactRecovery ? (
            <p id={baselineNoticeID} className="adoption-baseline-copy" tabIndex={-1}>
              {baseline === undefined ? null : <>Checked commit <code>{shortCommit(baseline.commit)}</code>.{" "}</>}
              {requestSaved ? "Your request is saved. " : null}
              Rerun the tests locally. Commit your fix to test it here. {continuesRequest ?? "Tests must pass before design can continue."}
              {canStartRepair && onStartRepair !== undefined
                ? " Highbay can prepare a fix on a separate branch for your review."
                : null}
            </p>
          ) : (
            <>
              {summary === undefined ? null : (
                <div className="adoption-baseline-head">
                  <strong>{summary.heading}</strong>
                  <Badge variant={summary.badgeVariant}>{summary.badgeLabel}</Badge>
                </div>
              )}
              {baselineDetail === undefined ? null : (
                <p id={baselineNoticeID} className="adoption-baseline-copy" tabIndex={-1}>
                  {failedCheck && requestSaved ? "Your request is saved. " : null}
                  {diagnosticExcerpt === undefined ? baselineDetail : (
                    <>
                      <code className="check-diagnostic-excerpt">{diagnosticExcerpt}</code>
                      {canRunBaseline && continuesRequest !== undefined ? ` ${continuesRequest}` : null}
                    </>
                  )}
                </p>
              )}
            </>
          )}
          {baselineError === null ? null : <p className="workspace-error" role="alert">{baselineError}</p>}
          {baselineChangeError === null ? null : (
            <p className="workspace-error" role="alert">{baselineChangeError}</p>
          )}
          {canStartRepair && repairError !== null ? <p className="workspace-error" role="alert">{repairError}</p> : null}
          <div className="adoption-actions">
            {recovery ? openOutput : null}
            {canStartRepair && currentCommit !== undefined && onStartRepair !== undefined ? (
              <Button
                variant={recovery && canViewOutput ? "secondary" : "primary"}
                disabled={disabled || startingRepair || startingBaseline}
                onClick={() => onStartRepair(currentCommit)}
              >
                {startingRepair ? "Starting repair…" : "Have Highbay fix tests"}
              </Button>
            ) : null}
            {firstCommitTest ? null : baselineAction}
            {checkControls === undefined ? null : (
              <RepositoryCheckButtons
                stop={stopBaseline} restart={restartBaseline} controls={checkControls} disabled={disabled}
                describedBy={baselineDetail === undefined ? undefined : baselineNoticeID}
              />
            )}
            {recovery ? null : openOutput}
            {rerunnable === undefined ? null : (
              <Button
                variant="secondary"
                disabled={disabled || startingBaseline || startingRepair}
                aria-describedby={baselineNoticeID}
                onClick={() => onRerunBaseline(rerunnable.op_id)}
              >
                {startingBaseline ? "Starting check…" : "Rerun tests"}
              </Button>
            )}
            {next === "resolve_findings" ? (
              <Button variant="secondary" disabled={disabled} onClick={onRefresh}>
                Check again
              </Button>
            ) : null}
          </div>
        </div>
      ) : next === "resolve_findings" ? (
        <div className="adoption-actions">
          <Button variant="secondary" disabled={disabled} onClick={onRefresh}>
            Check again
          </Button>
        </div>
      ) : null}
      {compactRecovery ? repositoryFindings : null}
    </section>
  );
}

// useRepositoryRecheck records which visible state an explicit scan checked.
// Only a successful read can answer it, and a newer click owns the feedback.
function useRepositoryRecheck(onRefresh: () => Promise<boolean>) {
  const [check, setCheck] = useState<{ from: WorkspaceAdoption; read: boolean }>();
  function recheck(from: WorkspaceAdoption) {
    const pending = { from, read: false };
    setCheck(pending);
    void onRefresh().then((shown) => setCheck((current) =>
      current !== pending ? current : shown ? { from, read: true } : undefined));
  }
  return { check, recheck };
}

// BlockerFix names the next step and whether its guidance needs a commit reminder.
interface BlockerFix {
  action: string;
  needsCommitReminder: boolean;
}

// blockerFix names the next step for a blocker. source is where the scan read
// the files: the committed tree, or the folder before its first commit. A code
// whose fix depends on the case, such as where the enclosing module is, has
// none and keeps the scan's title.
function blockerFix(code: RepositoryFinding["code"], source: WorkspaceAdoption["repository"]["source"]): BlockerFix | undefined {
  switch (code) {
    case "go_work_present":
      return source === "committed_tree"
        ? { action: "Take Go workspace files out of the commit", needsCommitReminder: false }
        : { action: "Leave Go workspace files out of the first commit", needsCommitReminder: false };
    case "local_replace": return { action: "Fix the local replacements in go.mod", needsCommitReminder: true };
    case "custom_protoc_cmd": return { action: "Remove the custom protoc command", needsCommitReminder: true };
    case "unreadable_go_mod": return { action: "Fix go.mod so Go can read it", needsCommitReminder: true };
    case "unreadable_go_file": return { action: "Fix the Go files Highbay could not read", needsCommitReminder: false };
    case "no_git_head": return { action: "Create a first commit", needsCommitReminder: false };
    default: return undefined;
  }
}

// RepositoryBlockers takes the place of the request form while the scan finds
// blockers. It leads with what to change, keeps the scan's exact evidence (such
// as the path of an enclosing go.work) under each item, and confirms when a
// new check of the commit still finds them.
function RepositoryBlockers({ adoption, blockers, disabled, inFeatureBrief, hasUnsavedRequest, onRefresh, renderFindingFiles }: {
  adoption: WorkspaceAdoption;
  blockers: RepositoryFinding[];
  disabled: boolean;
  inFeatureBrief: boolean;
  hasUnsavedRequest: boolean;
  onRefresh: () => Promise<boolean>;
  renderFindingFiles: FindingFilesRenderer;
}) {
  const headingID = useId();
  // check follows one Check again: the state it was selected on, and whether
  // the read it started has been shown. Only a state shown after that read
  // answers it, so a refresh that lands while it runs says nothing. A read
  // that replaced the clicked one started later and scanned again, so its
  // result answers the check too. The answer covers only the checked commit:
  // a later scan of another commit is not what the person asked about.
  const { check, recheck } = useRepositoryRecheck(onRefresh);
  const { repository } = adoption;
  const commitShort = shortCommit(repository.commit);
  const fixes = blockers.map((finding) => blockerFix(finding.code, repository.source));
  const single = blockers.length === 1;
  const singleFix = fixes[0];
  const heading = !single ? "Fix these to continue"
    : singleFix === undefined ? blockers[0].title : `${singleFix.action} to continue`;
  const Heading = inFeatureBrief ? "h2" : "h1";
  const needsCommitReminder = fixes.every((fix) => fix?.needsCommitReminder === true);
  const relatedFindings = repository.findings.filter(({ severity, files }) => severity === "warning" && files.type === "listed");
  const checking = check?.read === false;
  const stillBlocked = check?.read === true && check.from !== adoption &&
    check.from.repository.commit === repository.commit;
  return (
    <section className="adoption-blockers" aria-labelledby={headingID}>
      {repository.module_path === undefined && commitShort === undefined ? null : (
        <div className="adoption-meta">
          {repository.module_path === undefined ? null : <code>{repository.module_path}</code>}
          {commitShort === undefined ? null : <span>Commit <code>{commitShort}</code></span>}
        </div>
      )}
      <Heading id={headingID}>{heading}</Heading>
      {single ? (
        <BlockerEvidence finding={blockers[0]} renderFindingFiles={renderFindingFiles} />
      ) : (
        <ul className="adoption-blocker-list">
          {blockers.map((finding, index) => (
            <li key={finding.code}>
              <h3>{fixes[index]?.action ?? finding.title}</h3>
              <BlockerEvidence finding={finding} renderFindingFiles={renderFindingFiles} />
            </li>
          ))}
        </ul>
      )}
      {needsCommitReminder ? <p>{single ? "Commit the fix, then check again." : "Commit the fixes, then check again."}</p> : null}
      {hasUnsavedRequest ? <p>Your draft will be here when you can continue.</p> : null}
      <div className="adoption-actions">
        <Button variant="primary" disabled={disabled || checking} onClick={() => recheck(adoption)}>
          {checking ? "Checking…" : "Check again"}
        </Button>
        <p className="adoption-blocker-status" role="status">
          {!stillBlocked ? null : commitShort === undefined ? "The repository still has no commit."
            : `Commit ${commitShort} still has ${single ? "this problem" : "these problems"}.`}
        </p>
      </div>
      {relatedFindings.length === 0 ? null : (
        <ul className="adoption-findings" aria-label="Other repository findings">
          {relatedFindings.map((finding) => (
            <li className="adoption-finding" data-severity="warning" key={finding.code}>
              <strong>{finding.title}</strong>
              <p className="adoption-finding-detail">{finding.detail}</p>
              {finding.files.type === "listed" ? renderFindingFiles(finding.files.value, finding.title) : null}
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

// BlockerEvidence shows the scanner's guidance and the paths it names.
function BlockerEvidence({ finding, renderFindingFiles }: {
  finding: RepositoryFinding;
  renderFindingFiles: FindingFilesRenderer;
}) {
  return (
    <>
      <p className="adoption-blocker-evidence">{finding.detail}</p>
      {finding.files.type === "listed" ? renderFindingFiles(finding.files.value, finding.title) : null}
    </>
  );
}

// ServiceBoundaryReview shows the passing check and each choice with its effect
// before the check output and example paths. A delivered request keeps its scope
// when it confirms the exceptions. omitHeading leaves the name to the page.
export function ServiceBoundaryReview({
  review, continuingRequest, omitHeading = false, disabled, outputOpen, onChoose, onOpenOutput, onOpenFiles,
}: {
  review: BoundaryReview;
  continuingRequest: boolean;
  omitHeading?: boolean;
  disabled: boolean;
  outputOpen: boolean;
  onChoose: (choice: BoundaryChoice) => void;
  onOpenOutput: OpenCheckOutput;
  onOpenFiles: (selection: AffectedFilesSelection) => void;
}) {
  const { baseline, findings: { total, groups, migration } } = review;
  // A migration assigns each repair to the service that owns its file, so a
  // file no service owns leaves only Leave as is until that file moves.
  const unowned = migration.type === "unowned_files" ? migration.value : undefined;
  const exceptions = total === 1 ? "this exception" : "these exceptions";
  return (
    <section className="adoption-service adoption-boundary-review" data-embedded="true" aria-label="Service boundary exceptions">
      <div className="adoption-baseline-head">
        {omitHeading ? null : <strong>Service boundary exceptions</strong>}
        <Badge variant="warning">{total} {total === 1 ? "finding" : "findings"} in commit {shortCommit(baseline.commit)}</Badge>
      </div>
      <p className="adoption-baseline-copy">Tests passed.</p>
      <div className="adoption-actions">
        <Button variant="secondary"
          onClick={(event) => onOpenFiles({ kind: "imports", opID: baseline.op_id, commit: baseline.commit,
            opening: { kind: "list" }, opener: event.currentTarget })}>Review affected files</Button>
      </div>
      <div className="adoption-boundary-outcomes">
        <div className="adoption-boundary-outcome">
          <Button variant="primary" disabled={disabled} onClick={() => onChoose("leave_as_is")}>
            {continuingRequest ? "Keep existing exceptions" : "Keep and start design"}
          </Button>
          <p>{continuingRequest ? `Design continues with only ${exceptions}.` : `Only ${exceptions} may stay.`}
            {" "}Highbay blocks new violations.</p>
        </div>
        {unowned === undefined && !continuingRequest ? (
          <div className="adoption-boundary-outcome">
            <Button variant="secondary" disabled={disabled} onClick={() => onChoose("migrate_first")}>
              Fix imports first
            </Button>
            <p>Highbay opens a separate migration change for your review. Your request waits until it merges.</p>
          </div>
        ) : null}
      </div>
      {unowned === undefined || continuingRequest ? null : (
        <p className="adoption-baseline-copy">
          {unowned.count === 1 ? "One Go file is" : `${unowned.count} Go files are`} outside every service in your
          design, so a migration can&apos;t fix {unowned.count === 1 ? "it" : "them"}. To migrate instead,
          {unowned.count === 1 ? " move it" : " move each one"} into a service or delete it, commit your changes,
          and choose <strong>Check commit</strong> in Discover.
        </p>
      )}
      <div className="adoption-actions">
        <Button variant="secondary" aria-pressed={outputOpen || undefined}
          onClick={(event) => onOpenOutput(baseline.op_id, "Service boundary exceptions and test output", event.currentTarget)}>
          View check output
        </Button>
        <a className="adoption-policies" href="https://github.com/goadesign/highbay/blob/main/docs/POLICIES.md#service-imports-and-clients"
          target="_blank" rel="noopener noreferrer">See which policies Highbay enforces</a>
      </div>
      <strong>Examples by policy</strong>
      <ul className="adoption-findings" aria-label="Policy examples">
        {groups.map(({ policy, file }) => <li key={policy}>
          <div className="adoption-finding-head"><strong>{policy}</strong></div>
          <LinkButton variant="text"
            onClick={(event) => onOpenFiles({ kind: "imports", opID: baseline.op_id, commit: baseline.commit,
              opening: { kind: "file", path: file }, opener: event.currentTarget })}>
            <code>{displayFilePath(file)}</code>
          </LinkButton>
        </li>)}
      </ul>
    </section>
  );
}

interface ServiceChoiceSectionProps {
  mainPackages: readonly string[];
  value: AdoptionService | undefined;
  disabled: boolean;
  omitHeading?: boolean;
  embedded?: boolean;
  onChange: (next: AdoptionService) => void;
}

// ServiceChoiceSection lets the user choose between adopting a verified main
// package or adding a new Goa service when no serving entrypoint was detected.
// A pure library with zero main packages shows the direct new-service scope
// with no empty dropdown or dead second option.
export function ServiceChoiceSection({
  mainPackages, value, disabled, omitHeading = false, embedded = false, onChange,
}: ServiceChoiceSectionProps) {
  const pickerID = useId();
  if (mainPackages.length === 0) {
    return (
      <div className="adoption-service" data-embedded={embedded || undefined} role="region" aria-label="Service target">
        <div className="adoption-service-head">
          {omitHeading ? null : <strong>Add a new service around this module</strong>}
          <p>No existing server or worker entrypoint was detected in this Go module. Highbay will add a new Goa service for your request.</p>
        </div>
      </div>
    );
  }
  const resolved = resolveServiceSelection(mainPackages, value);
  const currentMode = resolved.type;
  const selectedDir = resolved.type === "existing" ? resolved.value.package_dir : mainPackages[0];
  const options = mainPackages.map((pkg) => ({
    value: pkg,
    label: pkg === "." ? ". (module root)" : pkg,
  }));

  return (
    <div className="adoption-service" data-embedded={embedded || undefined} role="region" aria-label="Service target">
      <div className="adoption-service-head">
        {omitHeading ? null : <strong>Choose what Highbay should design</strong>}
        <p>No server or worker entrypoint was detected automatically. Pick an existing main package to adopt, or add a new Goa service.</p>
      </div>
      <PillSwitch
        label="Adoption target"
        options={[
          {
            key: "existing",
            label: "Adopt existing entrypoint",
            selected: currentMode === "existing",
            onSelect: () => {
              if (!disabled) onChange({ type: "existing", value: { package_dir: selectedDir } });
            },
          },
          {
            key: "new_service",
            label: "Add a new service",
            selected: currentMode === "new_service",
            onSelect: () => {
              if (!disabled) onChange({ type: "new_service", value: {} });
            },
          },
        ]}
      />
      {currentMode === "existing" ? (
        <div className="adoption-service-picker">
          <label htmlFor={pickerID}>Main package</label>
          <Select
            id={pickerID}
            value={selectedDir}
            options={options}
            disabled={disabled}
            aria-label="Main package to adopt"
            onValueChange={(packageDir) => onChange({ type: "existing", value: { package_dir: packageDir } })}
          />
        </div>
      ) : null}
    </div>
  );
}

interface StrategyChoiceSectionProps {
  repository: RepositoryInspection;
  value: AdoptionStrategy | undefined;
  disabled: boolean;
  embedded?: boolean;
  onChange: (next: AdoptionStrategy) => void;
}

// StrategyChoiceSection shows observed layout differences beside the choice
// to design the request now or review a separate migration first.
export function StrategyChoiceSection({
  repository, value, disabled, embedded = false, onChange,
}: StrategyChoiceSectionProps) {
  const choiceID = useId();
  const selected = resolveStrategySelection(value);
  const outsideServiceDesignPackages = repository.outside_service_design_packages;
  const missingProjectDesign = repository.findings.some(({ code }) => code === "missing_goa_project_design");
  const missingServiceDesign = repository.findings.some(({ code }) => code === "missing_goa_service_design");
  const hasReason = outsideServiceDesignPackages !== undefined || repository.class === "go" ||
    missingProjectDesign || missingServiceDesign;
  return (
    <div className="adoption-service" data-embedded={embedded || undefined} role="group" aria-labelledby={choiceID}
      aria-describedby={hasReason ? `${choiceID}-layout` : undefined}>
      <div className="adoption-service-head">
        <strong id={choiceID}>Where should Highbay start?</strong>
        {outsideServiceDesignPackages !== undefined ? (
          <p id={`${choiceID}-layout`}>
            {outsideServiceDesignPackages.count === 1
              ? "Your Goa service design is in "
              : `Highbay found Goa service designs in ${outsideServiceDesignPackages.count} folders outside the service layout, including `}
            {outsideServiceDesignPackages.example_dir === "."
              ? "the module root"
              : <code>{outsideServiceDesignPackages.example_dir}/</code>}.
            {" "}Highbay looks for each service design in <code>services/&lt;service&gt;/design/</code>.
          </p>
        ) : repository.class === "go" ? (
          <p id={`${choiceID}-layout`}>
            This module has no Goa v3 design. Highbay needs a design to generate API code.
          </p>
        ) : hasReason ? (
          <p id={`${choiceID}-layout`}>
            This module is missing {missingProjectDesign ? <>a project design in <code>design/</code></> : null}
            {missingProjectDesign && missingServiceDesign ? " and " : null}
            {missingServiceDesign ? <>a service design in <code>services/&lt;service&gt;/design/</code></> : null}.
            {" "}Highbay uses Goa designs to generate API code.
          </p>
        ) : null}
      </div>
      <div className="adoption-strategy-options">
        <Button variant="secondary" aria-pressed={selected === "adopt_with_request"} disabled={disabled}
          aria-labelledby={`${choiceID}-design`} aria-describedby={`${choiceID}-design-effect`}
          onClick={() => onChange("adopt_with_request")}>
          <strong id={`${choiceID}-design`}>Design my change</strong>
          <span id={`${choiceID}-design-effect`}>Review your feature and any repository changes it needs together.</span>
        </Button>
        <Button variant="secondary" aria-pressed={selected === "migrate_first"} disabled={disabled}
          aria-labelledby={`${choiceID}-migration`} aria-describedby={`${choiceID}-migration-effect`}
          onClick={() => onChange("migrate_first")}>
          <strong id={`${choiceID}-migration`}>Plan a separate migration first</strong>
          <span id={`${choiceID}-migration-effect`}>Review a migration that preserves existing behavior. Your request waits until it’s merged.</span>
        </Button>
      </div>
    </div>
  );
}

interface BaselineOutputPaneProps {
  output: BaselineOutputState;
  opener: HTMLButtonElement;
  baselineEvidence?: BaselineEvidence;
  disabled: boolean;
  onClose: () => void;
  onLoadMore: () => void;
  onLoadFailures: () => void;
  onReadFailure: (failure: BaselineTestFailure, cursor: string) => boolean;
  onReadFullOutput: () => boolean;
  onReturnToResults: () => void;
  onViewSource: (failure: Pick<BaselineTestFailure, "package" | "test">) => void;
  onReturnToOutput: () => void;
}

// EvidencePosition identifies the exact control and scroll position restored by Back.
interface EvidencePosition {
  scrollTop: number;
  opener: HTMLButtonElement;
}

// BaselineOutputPane displays bounded pages of captured baseline check
// output in a detail pane docked beside the Work column (which slides by
// transform, never resized; see detail-pane.css). Expand widens the pane to
// the full sheet place for long logs; Collapse returns it to the side.
export function BaselineOutputPane({
  output, opener, baselineEvidence, disabled, onClose, onLoadMore, onLoadFailures, onReadFailure, onReadFullOutput,
  onReturnToResults, onViewSource, onReturnToOutput,
}: BaselineOutputPaneProps) {
  const [expanded, setExpanded] = useState(false);
  const [returned, setReturned] = useState<BaselineTestFailure>();
  const [diagnosticOpen, setDiagnosticOpen] = useState(false);
  const diagnosticID = useId();
  const log = useRef<HTMLDivElement>(null);
  const body = useRef<HTMLDivElement>(null);
  const back = useRef<HTMLButtonElement>(null);
  const listPosition = useRef<EvidencePosition>(null);
  const sourcePosition = useRef<EvidencePosition>(null);
  const fullLogOpener = useRef<HTMLButtonElement>(null);
  const pendingFocus = useRef<EvidencePosition | "log">(null);
  const showingSource = output.source !== undefined;
  const selection = output.selection;
  const index = output.failures;
  const hasList = index !== undefined &&
    (index.page === null || index.page.failures.length > 0 || index.error !== null);
  const details = output.details;
  const logStatus = index?.page?.log_status;
  const canOpenSavedLog = index === undefined || logStatus === "available";
  const showingDetails = details !== undefined && selection === undefined && !showingSource;
  const showingLog = (!hasList && details === undefined) || selection !== undefined;
  const selectedTest = selection?.kind === "test" ? selection : undefined;
  const checkedCommit = baselineEvidence === undefined ? undefined : (
    <>
      {baselineEvidence.earlier ? "Earlier check · commit" : "Checked commit"}{" "}
      <code title={baselineEvidence.commit}>{shortCommit(baselineEvidence.commit)}</code>
    </>
  );

  // Each nested view preserves the opener behind it until navigation returns.
  useLayoutEffect(() => {
    const viewport = body.current;
    if (viewport === null) return;
    if (showingSource) {
      viewport.scrollTop = 0;
      back.current?.focus({ preventScroll: true });
      return;
    }
    const focus = sourcePosition.current ?? pendingFocus.current;
    sourcePosition.current = null;
    pendingFocus.current = null;
    if (focus === "log") {
      viewport.scrollTop = 0;
      log.current?.focus({ preventScroll: true });
    } else if (focus !== null) {
      viewport.scrollTop = focus.scrollTop;
      const target = focus.opener.isConnected ? focus.opener : fullLogOpener.current;
      target?.focus({ preventScroll: true });
      // A shorter pane or a reflowed list can clip the same row. Footer
      // controls sit outside the reading area and need no scroll adjustment.
      if (target !== null && viewport.contains(target)) {
        const bounds = target.getBoundingClientRect();
        const visible = viewport.getBoundingClientRect();
        if (bounds.top < visible.top) viewport.scrollTop -= visible.top - bounds.top;
        else if (bounds.bottom > visible.bottom) viewport.scrollTop += bounds.bottom - visible.bottom;
      }
    }
  }, [showingSource, showingLog, selection]);

  const navigateBack = showingSource ? onReturnToOutput : selection === undefined ? undefined : () => {
    pendingFocus.current = listPosition.current;
    listPosition.current = null;
    onReturnToResults();
  };
  const title = showingSource ? "Test source"
    : selectedTest?.test ?? (selection?.kind === "full" ? "Full check log" : output.title);
  const packageName = showingSource ? output.source?.package : selectedTest?.package;
  const subtitle = packageName === undefined && checkedCommit === undefined ? undefined : (
    <>
      {packageName === undefined ? null : (
        <span className="check-output-package"><CodeIdentifier value={packageName} /></span>
      )}
      {checkedCommit}
    </>
  );

  function openFullLog() {
    if (!onReadFullOutput()) return false;
    pendingFocus.current = "log";
    return true;
  }

  function evidencePosition(control: HTMLButtonElement): EvidencePosition {
    return { scrollTop: body.current?.scrollTop ?? 0, opener: control };
  }

  function openSource(failure: Pick<BaselineTestFailure, "package" | "test">, opener: HTMLButtonElement) {
    sourcePosition.current = evidencePosition(opener);
    onViewSource(failure);
  }

  return (
    <div data-baseline-output>
      <DetailPane
        place={expanded ? "sheet" : "side"}
        title={title}
        sub={subtitle}
        returnTo={showingSource && showingLog ? "test log" : details === undefined ? "results" : "check details"}
        onExpand={expanded ? undefined : () => setExpanded(true)}
        onCollapse={expanded ? () => setExpanded(false) : undefined}
        onClose={onClose}
        returnFocusTo={opener}
        back={navigateBack === undefined ? undefined : { onClick: navigateBack, ref: back }}
        bodyRef={body}
        readingFooter={{ leading: hasList && details === undefined ? (
          <LinkButton hidden={showingLog || showingSource} ref={fullLogOpener} variant="text" disabled={disabled}
            onClick={(event) => {
              if (openFullLog()) listPosition.current = evidencePosition(event.currentTarget);
            }}>
            Full check log
          </LinkButton>
        ) : undefined }}
      >
        {output.source === undefined ? null : (
          <BaselineTestSourceView source={output.source}
            onRetry={() => { if (output.source !== undefined) onViewSource(output.source); }} />
        )}
        {showingDetails ? (
          <div className="check-output-diagnostic">
            <p>{details.summary.kind === "diagnostic"
              ? <code className="check-diagnostic-excerpt">{details.summary.text}</code>
              : details.summary.text}</p>
            {!canOpenSavedLog && !details.diagnostic ? null : <div className="adoption-actions">
              {canOpenSavedLog ? (
                <Button variant="secondary" disabled={disabled} onClick={(event) => {
                  const position = evidencePosition(event.currentTarget);
                  if (openFullLog()) listPosition.current = position;
                }}>View saved log</Button>
              ) : null}
              {details.diagnostic ? (
                <LinkButton variant="text" aria-expanded={diagnosticOpen} aria-controls={diagnosticID}
                  onClick={() => setDiagnosticOpen(!diagnosticOpen)}>
                  {diagnosticOpen ? "Hide original diagnostic" : "Show original diagnostic"}
                </LinkButton>
              ) : null}
            </div>}
            {logStatus === "unreadable" ? <p role="alert">Highbay couldn’t read the saved check log.</p> : null}
            {details.diagnostic ? (
              <pre id={diagnosticID} className="adoption-output-pre" tabIndex={0} hidden={!diagnosticOpen}>
                {diagnosticOpen ? details.diagnostic : null}
              </pre>
            ) : null}
          </div>
        ) : null}
        <div ref={log} className="check-output-log" role="region" aria-label={title} tabIndex={-1}
          hidden={!showingLog || showingSource}>
          {showingLog ? (
            <CheckOutputLog output={output} disabled={disabled}
              onLoadMore={onLoadMore} onReadFullOutput={openFullLog}
              viewSource={selectedTest === undefined ? undefined : (opener) => openSource(selectedTest, opener)} />
          ) : null}
        </div>
        {index === undefined || (details !== undefined && index.page?.capture === "unavailable") ? null : (
          <div hidden={showingLog || showingSource}>
            <BaselineTestFailures
              evidence={index}
              viewport={body}
              disabled={disabled}
              returned={returned}
              onLoad={onLoadFailures}
              onRead={(failure, cursor, opener) => {
                if (!onReadFailure(failure, cursor)) return;
                setReturned(failure);
                listPosition.current = evidencePosition(opener);
                pendingFocus.current = "log";
              }}
              onSource={(failure, opener) => {
                setReturned(failure);
                openSource(failure, opener);
              }}
            />
          </div>
        )}
      </DetailPane>
    </div>
  );
}
