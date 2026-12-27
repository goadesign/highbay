// Discover summary, readiness findings, baseline test controls, per-request
// service selector, and captured check-output pane for existing repositories.
import React, { useCallback, useId, useLayoutEffect, useRef, useState } from "react";
import { Badge, Button, DetailPane, LinkButton, PillSwitch, Select, WorkspaceLink, useFocusOnRemoval } from "../../ui";
import type { WorkspaceAddress } from "../../domain/journey";
import type {
  BaselineTestFailure, DependencyFloorBlock, RepositoryFindingFileSummary, RepositoryInspection, WorkspaceAdoption, WorkspaceChange,
} from "../../types";
import {
  baselineAwaitsCleanup, baselineRecovery, baselineSummary, baselineTestsPurpose, canRunFirstBaseline, dependencyCheckFailure, designStartNotice,
  failedBaselineCopy, findingBadge, hasServiceCheck, isGoRepositoryClass,
  heldDesign, repositoryBlockers, repositoryCheckWaitDetail, repositoryClassLabel, resolveServiceSelection, resolveStrategySelection, restartableCheck,
  retryableBaselineCleanup, runningCheckFor, setupHeadingNamesBaseline, shortCommit, stopHoldsDesign, stoppableCheck,
  type AdoptionService, type AdoptionStrategy, type BaselineEvidence, type BaselineFailureList, type BaselineOutputState,
  type BoundaryChoice, type BoundaryReview, type OpenBaselineTestFailure, type OpenCheckOutput, type OpenRequestCheck, type StartState,
} from "../../domain/adoption";
import { displayFilePath } from "../../domain/file-paths";
import { BaselineTestFailures, CodeIdentifier, FailedBaselinePreview, revealFailureRow } from "./baseline-test-failures";
import { BaselineTestSourceView, type BaselineSourcePosition } from "./baseline-test-source";
import { CheckOutputLog } from "./check-output-log";
import type { AffectedFilesSelection } from "./affected-files-pane";
import {
  DependencyCheckSection, RepositoryCheckButtons, type RepositoryCheckControls,
} from "./repository-check-actions";
import { RepositoryBlockers, type FindingFilesRenderer } from "./repository-blockers";
import { hasRepositoryLayoutReason, RepositoryLayoutReason } from "./repository-layout-reason";
import { RepositoryReadinessBadge, RunningCheckBadge, RunningCheckNotice, runningCheckStopDescription } from "./running-check-status";

export interface ServiceCheckActionState {
  brief?: Pick<WorkspaceChange, "change_id" | "summary" | "action">;
  start: StartState;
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
  discoverOpening?: boolean;
  composerReady?: boolean;
  migrationHeld?: boolean;
  planActionShown?: boolean;
  failedPreview?: BaselineFailureList;
  // importReviewEvidence replaces the separate baseline summary for the result the owner is reviewing.
  importReviewEvidence?: React.ReactNode;
  showBoundaryReviewBadge?: boolean;
  hideServiceNotice?: boolean;
  strategyChoiceShown?: boolean;
  requestSaved?: boolean;
  baselineRunNote?: string;
  hasUnsavedRequest?: boolean;
  serviceCheckAction?: ServiceCheckActionState;
  outputOpen?: boolean;
  placement?: "above" | "below";
  // inFeatureBrief places the panel under a saved request's own page heading; recoveryOnly
  // scopes it to post-merge migration checks (no first-use title, Ready badge, or Test repair).
  inFeatureBrief?: boolean; recoveryOnly?: boolean;
  // checkoutNamedByStage: the page heading names the checkout's stopped check or cleanup wait; omit its repeated badge.
  checkoutNamedByStage?: boolean;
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
  onEnsureFailedPreview?: (opID: string) => void;
  onRetryFailedPreview?: (opID: string) => void;
  onOpenFailedTest?: OpenBaselineTestFailure;
  // onRefresh reads the workspace again, which scans the repository again. It
  // resolves true once that read, or a later read of the same page that
  // replaced it, is shown.
  onRefresh: () => Promise<boolean>;
  renderFindingFiles: (
    files: RepositoryFindingFileSummary,
    title: string,
    fallbackFocus: React.RefObject<HTMLElement | null>,
  ) => React.ReactNode;
}

// DependencyUpdate shows the dependency versions that block design evaluation.
export function DependencyUpdate({
  block, disabled, starting, error, onPrepare, waitDetail, headingRef,
}: {
  block: DependencyFloorBlock; disabled: boolean; starting: boolean; error: string | null;
  onPrepare?: () => void; waitDetail?: string; headingRef?: React.Ref<HTMLHeadingElement>;
}) {
  return (
    <section className="adoption-card" aria-label="Dependency update">
      <h2 ref={headingRef} tabIndex={-1} data-check-destination="">The design needs newer dependencies</h2>
      <ul className="adoption-findings">
        {block.modules.map((module) => (
          <li key={module.module}>
            <code>{module.module}</code> uses {module.resolved_version}. Highbay prepares an update to {module.floor}.
          </li>
        ))}
      </ul>
      <p className="adoption-finding-detail">
        {waitDetail ?? "Highbay starts a separate agent with the Architect settings from Models when available. You can review the update before applying it."}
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
  discoverOpening = false,
  composerReady = false,
  migrationHeld = false,
  planActionShown = false,
  failedPreview,
  importReviewEvidence,
  showBoundaryReviewBadge = true,
  hideServiceNotice = false,
  strategyChoiceShown = false,
  requestSaved = false,
  baselineRunNote,
  hasUnsavedRequest = false,
  serviceCheckAction,
  outputOpen = false,
  placement = "above",
  inFeatureBrief = false, recoveryOnly = false, checkoutNamedByStage = false,
  openRequest,
  onRunBaseline,
  onRerunBaseline,
  onStartRepair,
  onOpenOutput,
  onOpenBaselineOutput,
  onEnsureFailedPreview,
  onRetryFailedPreview,
  onOpenFailedTest,
  onRefresh,
  renderFindingFiles,
}: AdoptionPanelProps) {
  const headingRef = useRef<HTMLElement>(null);
  const setHeading = useCallback((node: HTMLElement | null) => { headingRef.current = node; }, []);
  // Bind the card heading once so both normal findings and RepositoryBlockers
  // return keyboard focus here when an opener becomes unavailable or unmounts.
  const renderFiles: FindingFilesRenderer = (files, title) => renderFindingFiles(files, title, headingRef);
  const recoverFocus = useFocusOnRemoval(headingRef, "[data-check-destination]");
  const serviceNoticeID = useId();
  const baselineNoticeID = useId();
  const rerunNoticeID = useId();
  const baselineHeadingID = useId();
  const { repository, baseline, next_action: next } = adoption;
  if (repository.dependency_floor_block !== undefined) {
    const commit = repository.commit;
    const prepare = canStartRepair && commit !== undefined && onStartRepair !== undefined
      ? () => onStartRepair(commit) : undefined;
    return (
      <DependencyUpdate block={repository.dependency_floor_block} disabled={disabled}
        starting={startingRepair} error={repairError} onPrepare={prepare} headingRef={setHeading}
        waitDetail={adoption.repository_check_wait === undefined ? undefined : repositoryCheckWaitDetail(adoption.repository_check_wait)} />
    );
  }
  const blockers = repositoryBlockers(adoption);
  if (blockers.length > 0) {
    return (
      <RepositoryBlockers adoption={adoption} blockers={blockers} disabled={disabled}
        inFeatureBrief={inFeatureBrief} hasUnsavedRequest={hasUnsavedRequest} headingRef={setHeading}
        onRefresh={onRefresh} renderFindingFiles={renderFiles} />
    );
  }
  const currentCommit = repository.commit;
  const commitShort = shortCommit(currentCommit);
  const showBaseline = isGoRepositoryClass(repository.class) && currentCommit !== undefined;
  const committedGo = showBaseline && repository.source === "committed_tree";
  const failedCheck = next === "fix_tests";
  const cleanupHeld = baselineAwaitsCleanup(adoption);
  const servicePending = hasServiceCheck(adoption);
  const showReview = showBoundaryReviewBadge && next === "review_service_imports";
  const findings = repository.findings.filter(({ code }) =>
    code !== "missing_golden_path_assets" &&
    !(committedGo && code === "uncommitted_changes") &&
    !(hideServiceNotice && code === "no_serving_entrypoint") &&
    !(strategyChoiceShown && (code === "missing_goa_project_design" || code === "missing_goa_service_design")));
  const summary = showBaseline ? baselineSummary(adoption) : undefined;
  const checkDetails = baselineRecovery(baseline);
  const incompleteCheck = !cleanupHeld && next !== "wait_for_repository_check" && checkDetails !== undefined && !summary?.stale;
  const diagnosticExcerpt = incompleteCheck && checkDetails.summary.kind === "diagnostic"
    ? checkDetails.summary.text : undefined;
  const canRunBaseline = showBaseline && currentCommit !== undefined && next === "run_baseline";
  // Stop appears beside the check it stops, only while the server can stop it,
  // and Restart beside the check the owner stopped on this commit.
  const stoppable = checkControls?.onStop === undefined ? undefined : stoppableCheck(adoption);
  const restartable = checkControls?.onRestart === undefined ? undefined : restartableCheck(adoption);
  const stopBaseline = stoppable?.check === "baseline" ? stoppable : undefined;
  const restartBaseline = restartable?.check === "baseline" ? restartable : undefined;
  const checkOpID = (cleanupHeld ? baseline?.op_id : undefined) ?? (stopBaseline ?? restartBaseline)?.opID;
  const checkChange = checkOpID === undefined ? undefined : checkControls?.changeFor(checkOpID);
  const retryingCleanup = checkChange?.pending === "retry_cleanup";
  const baselineChangeError = startingBaseline || baselineError !== null ? null : checkChange?.error ?? null;
  const optionalOpeningTest = !recoveryOnly && discoverOpening && canRunFirstBaseline(adoption);
  const firstCommitTest = !recoveryOnly && !discoverOpening && canRunFirstBaseline(adoption) && !requestSaved && !primaryBaselineAction;
  // Tests stopping or stopped on this commit hold anything started there. Each
  // view of Discover's opening says so beside the step it offers.
  const baselineHeld = restartBaseline !== undefined || (!summary?.stale && baseline?.state === "stopping");
  // A running baseline's notice follows the page's contact with Highbay. On
  // its own commit the notice says what the check reported; a check another
  // step waits for, or one on an earlier commit, keeps the card's detail and
  // reports its progress beside the contact time.
  const runningCheck = summary === undefined ? undefined : runningCheckFor(adoption, baseline?.op_id);
  const currentRun = runningCheck !== undefined && adoption.repository_check_wait === undefined && !summary?.stale;
  const baselineDetail = firstCommitTest ? undefined : canRunBaseline
    ? [summary?.detail, baselineRunNote ?? (incompleteCheck ? undefined : "Runs your tests locally.")].filter(Boolean).join(" ")
    : baselineHeld ? discoverOpening ? undefined : heldDesign("baseline", openRequest)
    : stopBaseline === undefined ? summary?.detail : [summary?.detail, stopHoldsDesign("baseline")].filter(Boolean).join(" ");
  const baselineButtonLabel = startingBaseline
    ? "Starting check…"
    : incompleteCheck
      ? "Retry check"
      : summary?.stale
        ? `Check commit ${commitShort}`
        : optionalOpeningTest ? "Run tests now" : "Test this commit";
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
  const failedTests = baseline?.state === "tests_failed" || baseline?.verdict === "tests_failed";
  const openCheckOutput = failedTests || checkDetails !== undefined
    ? onOpenBaselineOutput : onOpenOutput;
  // Output is complete only once the check ends, and the owner's own stop
  // needs no explanation.
  const canViewOutput = baseline !== undefined && baseline.state !== "running" && baseline.state !== "stopping" &&
    baseline.failure_reason !== "stopped" && baseline.op_id !== "" && openCheckOutput !== undefined;
  const baselineOnlyOutput = servicePending && baseline?.state === "passed";
  const outputButtonLabel = failedTests
    ? "View test results"
    : baselineOnlyOutput
      ? "View baseline test output"
      : checkDetails !== undefined
        ? "View check details"
        : "View check output";
  const rerunnable = failedCheck || (cleanupHeld && next !== "wait_for_repository_check") ? baseline : undefined;
  const failedRerunCommit = failedCheck && rerunnable !== undefined ? shortCommit(rerunnable.commit) ?? rerunnable.commit : undefined;
  const retryCleanup = checkControls?.onRetryCleanup;
  const cleanupOpID = retryableBaselineCleanup(adoption);
  const recovery = failedCheck && !recoveryOnly && canStartRepair;
  const repairHelp = recovery && onStartRepair !== undefined
    ? "Prepare a fix starts a repair on a separate branch and runs the original tests. You review the changes before merging."
    : undefined;
  const compactRecovery = inFeatureBrief && failedCheck;
  const outputPaneTitle = failedTests ? "Baseline tests failed"
    : baselineOnlyOutput ? "Baseline test output" : checkDetails?.title ?? "Baseline check output";
  const quietNotes = placement === "below" && findings.every((finding) => finding.severity === "info");
  const retryDependencies = next === "retry_design_dependencies";
  const showHomeServiceFailure = serviceCheckAction !== undefined && (retryDependencies || next === "retry_service_imports");
  const checkFailure = dependencyCheckFailure(adoption) ?? adoption.import_check_failure?.message;
  const dependencyRestart = restartable?.check === "dependencies";
  const headingNamesBaseline = checkoutNamedByStage && setupHeadingNamesBaseline(adoption);
  const homeServiceNotice = showHomeServiceFailure ? designStartNotice(adoption) : undefined;
  const retryBrief = serviceCheckAction?.brief;
  const retryStart = serviceCheckAction?.start ?? "ready";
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
            {finding.files.type === "listed" ? renderFiles(finding.files.value, finding.title) : null}
          </li>
        );
      })}
    </ul>
  );
  const openOutput = canViewOutput ? (
    <Button
      ref={recoverFocus}
      variant={failedCheck && !composerReady ? "primary" : "secondary"}
      disabled={disabled}
      aria-pressed={outputOpen || undefined}
      onClick={(event) => openCheckOutput(baseline.op_id, outputPaneTitle, event.currentTarget, checkDetails, headingRef)}
    >
      {outputButtonLabel}
    </Button>
  ) : null;

  // An action can remove its own button. Keep focus near the check before the
  // refresh so a refusal, new action or new result reads from the same place.
  function focusBaselineNotice(event: React.MouseEvent<HTMLButtonElement>) {
    if (document.activeElement === event.currentTarget) document.getElementById(baselineNoticeID)?.focus();
  }

  return (
    <section className="adoption-card" data-placement={placement === "below" ? "below" : undefined}
      data-optional-tests={optionalOpeningTest || undefined}
      aria-label={recoveryOnly ? "Migration checks" : "Repository readiness"}>
      {compactRecovery || discoverOpening ? null : <header className="adoption-head">
        <div className="adoption-title">
          <h2 ref={setHeading} tabIndex={-1} data-check-destination="">{recoveryOnly ? "Migration checks" : repositoryClassLabel(repository.class)}</h2>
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
        {(showBaseline && !showReview && !servicePending && !dependencyRestart) || (checkoutNamedByStage && dependencyRestart) ||
          (inFeatureBrief && servicePending && openRequest !== "waits") ? null : (
            <RepositoryReadinessBadge adoption={adoption} requestSaved={requestSaved} showsDependencyCheck={checkControls?.onStop !== undefined} />
          )}
      </header>}
      {compactRecovery ? null : repositoryFindings}

      {showHomeServiceFailure ? (
        <div className="adoption-baseline" aria-label={retryDependencies ? "Design dependency check" : "Service boundary check"}>
          {checkFailure === undefined ? null : <p className="workspace-error" role="alert"
            tabIndex={discoverOpening ? -1 : undefined} data-check-destination={discoverOpening ? "" : undefined}>{checkFailure}</p>}
          {retryBrief === undefined ? null : <p className="adoption-baseline-copy">Saved request: <strong>{retryBrief.summary}</strong></p>}
          {homeServiceNotice !== undefined && (serviceCheckAction?.onRetry !== undefined || retryBrief !== undefined) ? (
            <p className="adoption-baseline-copy" id={serviceNoticeID} tabIndex={discoverOpening && checkFailure === undefined ? -1 : undefined}
              data-check-destination={discoverOpening && checkFailure === undefined ? "" : undefined}>{homeServiceNotice}</p>
          ) : null}
          {retryError !== null ? <p className="workspace-error" role="alert">{retryError}</p> : null}
          <div className="adoption-actions">
            {serviceCheckAction?.onRetry === undefined ? null : (
              <Button
                variant="primary"
                aria-describedby={homeServiceNotice === undefined ? undefined : serviceNoticeID}
                disabled={disabled || retryStart !== "ready"}
                onClick={serviceCheckAction.onRetry}
              >
                {retryStart === "starting" ? "Starting…" : retryDependencies ? "Retry dependency check" : "Retry boundary check"}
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
              <Button variant="ghost" disabled={disabled || retryStart === "starting"} onClick={onRefresh}>
                Refresh repository status
              </Button>
            )}
          </div>
        </div>
      ) : null}

      {checkControls === undefined ? null : (
        <DependencyCheckSection
          adoption={adoption} openRequest={openRequest} discoverOpening={discoverOpening} controls={checkControls}
          disabled={disabled} recoverFocus={discoverOpening ? undefined : recoverFocus}
        />
      )}

      {importReviewEvidence ?? (showBaseline && (!firstCommitTest || baselineError !== null) ? (
        <div className="adoption-baseline" data-recovery={compactRecovery || undefined}>
          {compactRecovery ? (
            <p ref={setHeading} id={baselineNoticeID} className="adoption-baseline-copy" tabIndex={-1}>
              {openRequest === "other_commit" && baseline !== undefined ? <>Checked commit <code>{shortCommit(baseline.commit)}</code>.{" "}</> : null}
              {failedBaselineCopy(adoption, { migrationHeld, otherCommit: openRequest === "other_commit", planActionShown })}
              {adoption.repository_check_wait === undefined ? null : ` ${repositoryCheckWaitDetail(adoption.repository_check_wait)}`}
            </p>
          ) : (
            <>
              {optionalOpeningTest ? <div className="adoption-baseline-head">
                {discoverOpening && !servicePending
                  ? <h2 ref={setHeading} tabIndex={-1} data-check-destination="">Existing tests</h2>
                  : <strong>Existing tests</strong>}
              </div> : summary === undefined ? null : (
                <div className="adoption-baseline-head">
                  {discoverOpening && !servicePending
                    ? <h2 ref={setHeading} id={baselineHeadingID} tabIndex={-1} data-check-destination="">{summary.heading}</h2>
                    : <strong>{summary.heading}</strong>}
                  {currentRun ? <RunningCheckBadge running={runningCheck} /> : headingNamesBaseline ? null : <Badge variant={summary.badgeVariant}>{summary.badgeLabel}</Badge>}
                </div>
              )}
              {runningCheck === undefined && baselineDetail === undefined ? null : (
                <RunningCheckNotice running={runningCheck} id={baselineNoticeID}
                  focusCheck="baseline" runningOpID={stopBaseline?.opID ?? runningCheck?.op_id}
                  takeRestartedNoticeFocus={checkControls?.takeRestartedNoticeFocus}
                  purpose={currentRun ? baselineTestsPurpose : undefined}
                  outdated={runningCheck === undefined ? (
                    <>
                      {failedCheck && requestSaved ? "Your request is saved. " : null}
                      {optionalOpeningTest ? "Run now to spot existing failures, or let Highbay check when you start." : diagnosticExcerpt === undefined ? baselineDetail : (
                        <>
                          <code className="check-diagnostic-excerpt">{diagnosticExcerpt}</code>
                          {canRunBaseline && baselineRunNote !== undefined ? ` ${baselineRunNote}` : null}
                        </>
                      )}
                    </>
                  ) : currentRun ? undefined : baselineDetail}
                  holds={currentRun && stopBaseline !== undefined ? stopHoldsDesign("baseline") : undefined} />
              )}
            </>
          )}
          {failedCheck && baseline !== undefined && baseline.op_id !== "" && onOpenFailedTest !== undefined ? (
            <FailedBaselinePreview
              opID={baseline.op_id}
              preview={failedPreview}
              modulePath={repository.module_path ?? baseline.module_path}
              disabled={disabled}
              onEnsure={onEnsureFailedPreview}
              onRetry={onRetryFailedPreview}
              onOpenTest={(failure, opener) => onOpenFailedTest(baseline.op_id, outputPaneTitle, failure, opener, headingRef)}
            />
          ) : null}
          {baselineError === null ? null : <p className="workspace-error" role="alert">{baselineError}</p>}
          {baselineChangeError === null ? null : (
            <p className="workspace-error" role="alert">{baselineChangeError}</p>
          )}
          {canStartRepair && repairError !== null ? <p className="workspace-error" role="alert">{repairError}</p> : null}
          {repairHelp === undefined ? null : <p className="adoption-baseline-copy">{repairHelp}</p>}
          {failedRerunCommit === undefined ? null : <p id={rerunNoticeID} className="adoption-baseline-copy">
            Runs tests locally on commit <code>{failedRerunCommit}</code>. Commit your fix to test it.
          </p>}
          <div className="adoption-actions">
            {recovery ? openOutput : null}
            {canStartRepair && currentCommit !== undefined && onStartRepair !== undefined ? (
              <Button
                variant={recovery && canViewOutput ? "secondary" : "primary"}
                disabled={disabled || startingRepair || startingBaseline}
                onClick={() => onStartRepair(currentCommit)}
              >
                {startingRepair ? "Starting repair…" : "Prepare a fix"}
              </Button>
            ) : null}
            {firstCommitTest ? null : baselineAction}
            {checkControls === undefined ? null : (
              <RepositoryCheckButtons
                stop={stopBaseline} restart={restartBaseline} controls={checkControls} disabled={disabled} recoverFocus={recoverFocus}
                describedBy={baselineDetail === undefined ? undefined : baselineNoticeID}
                // Discover's opening shows held tests without a notice: their
                // heading stays on the page as the tests restart.
                restartFocusTo={baselineDetail === undefined ? baselineHeadingID : baselineNoticeID}
                stopDescribedBy={baselineDetail === undefined ? undefined
                  : currentRun ? runningCheckStopDescription(baselineNoticeID) : baselineNoticeID}
              />
            )}
            {recovery || cleanupHeld ? null : openOutput}
            {retryCleanup === undefined || cleanupOpID === undefined ? null : (
              <Button variant="primary" disabled={disabled || startingBaseline || retryingCleanup}
                aria-describedby={baselineNoticeID} onClick={(event) => {
                  focusBaselineNotice(event);
                  retryCleanup(cleanupOpID);
                }}>
                {retryingCleanup ? "Retrying cleanup…" : "Retry cleanup"}
              </Button>
            )}
            {rerunnable === undefined ? null : (
              <Button variant={next === "rerun_baseline" ? "primary" : "secondary"}
                disabled={disabled || startingBaseline || startingRepair || retryingCleanup}
                aria-describedby={failedRerunCommit === undefined ? baselineNoticeID : rerunNoticeID}
                onClick={(event) => { if (cleanupHeld) focusBaselineNotice(event); onRerunBaseline(rerunnable.op_id); }}>
                {startingBaseline ? "Starting check…" : cleanupHeld ? "Run a fresh check" : "Rerun tests"}
              </Button>
            )}
            {cleanupHeld ? openOutput : null}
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
      ) : null)}
      {compactRecovery ? repositoryFindings : null}
    </section>
  );
}

// ServiceBoundaryReview shows the passing check and each choice with its effect
// before the check output and example paths. A delivered request keeps its scope
// when it confirms the exceptions. omitHeading leaves the name to the page.
export function ServiceBoundaryReview({
  review, continuingRequest, omitHeading = false, secondary = false, disabled, starting = false, outputOpen, onChoose, onOpenOutput,
  onOpenFiles,
}: {
  review: BoundaryReview;
  continuingRequest: boolean;
  omitHeading?: boolean;
  secondary?: boolean;
  disabled: boolean;
  // starting says the request's Start waits for its reply. The choice the
  // owner pressed stays focused as busy; the other choice waits.
  starting?: boolean;
  outputOpen: boolean;
  onChoose?: (choice: BoundaryChoice) => void;
  onOpenOutput: OpenCheckOutput;
  onOpenFiles: (selection: AffectedFilesSelection) => void;
}) {
  const { baseline, findings: { total, groups, migration } } = review;
  // A migration assigns each repair to the service that owns its file, so a
  // file no service owns leaves only Leave as is until that file moves.
  const unowned = migration.type === "unowned_files" ? migration.value : undefined;
  const exceptions = total === 1 ? "this exception" : "these exceptions";
  // pressed is the choice the owner pressed last. Only these choices start
  // this review's request, so while a Start waits it is the busy one.
  const [pressed, setPressed] = useState<BoundaryChoice | null>(null);
  const choice = (option: BoundaryChoice, busyLabel: string) => ({
    disabled: disabled || (starting && pressed !== option),
    busy: starting && pressed === option,
    busyLabel,
    onClick: () => {
      setPressed(option);
      onChoose?.(option);
    },
  });
  return (
    <section className="adoption-service adoption-boundary-review" data-embedded="true" aria-label="Service boundary exceptions">
      <div className="adoption-baseline-head">
        {omitHeading ? null : <strong>Service boundary exceptions</strong>}
        <Badge variant="warning">{total} {total === 1 ? "exception" : "exceptions"} in commit {shortCommit(baseline.commit)}</Badge>
      </div>
      <p className="adoption-baseline-copy">Tests passed.</p>
      <div className="adoption-actions">
        <Button variant="secondary"
          onClick={(event) => onOpenFiles({ kind: "imports", opID: baseline.op_id, commit: baseline.commit,
            opening: { kind: "list" }, opener: event.currentTarget })}>Review affected files</Button>
      </div>
      {onChoose === undefined ? null : <div className="adoption-boundary-outcomes">
        <div className="adoption-boundary-outcome">
          <Button variant={secondary ? "secondary" : "primary"} {...choice("leave_as_is", continuingRequest ? "Confirming exceptions…" : "Starting design…")}>
            {continuingRequest ? "Keep existing exceptions" : "Keep and start design"}
          </Button>
          <p>{continuingRequest ? `Design continues with only ${exceptions}.` : `Only ${exceptions} may stay.`}
            {" "}Highbay blocks new violations.</p>
        </div>
        {unowned === undefined && !continuingRequest ? (
          <div className="adoption-boundary-outcome">
            <Button variant="secondary" {...choice("migrate_first", "Starting migration…")}>
              Fix imports first
            </Button>
            <p>Review a separate migration first. Your request waits until it merges.</p>
          </div>
        ) : null}
      </div>}
      {unowned === undefined || continuingRequest || onChoose === undefined ? null : (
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
  requireSelection?: boolean;
  onChange: (next: AdoptionService) => void;
}

// ServiceChoiceSection lets the user choose between adopting a verified main
// package or adding a new Goa service when no serving entrypoint was detected.
// A pure library with zero main packages shows the direct new-service scope
// with no empty dropdown or dead second option.
export function ServiceChoiceSection({
  mainPackages, value, disabled, omitHeading = false, embedded = false, requireSelection = false, onChange,
}: ServiceChoiceSectionProps) {
  const pickerID = useId();
  if (mainPackages.length === 0) {
    return (
      <div className="adoption-service" data-embedded={embedded || undefined} role="region" aria-label="Service target">
        <div className="adoption-service-head">
          {omitHeading ? null : <strong>Add a new service around this module</strong>}
          <p>Highbay found no main package to use, so it will add a new Goa service.</p>
        </div>
      </div>
    );
  }
  const resolved = resolveServiceSelection(mainPackages, value);
  const currentMode = requireSelection ? undefined : resolved.type;
  const selectedDir = resolved.type === "existing" ? resolved.value.package_dir : mainPackages[0];
  const options = mainPackages.map((pkg) => ({
    value: pkg,
    label: pkg === "." ? ". (module root)" : pkg,
  }));

  return (
    <div className="adoption-service" data-embedded={embedded || undefined} role="region" aria-label="Service target">
      <div className="adoption-service-head">
        {omitHeading ? null : <strong>Choose what Highbay should design</strong>}
        <p>Which program should Highbay use?</p>
      </div>
      <PillSwitch
        label="Adoption target"
        options={[
          {
            key: "existing",
            label: "Use an existing main package",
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
  showRepositoryReason?: boolean;
  onChange: (next: AdoptionStrategy) => void;
}

// StrategyChoiceSection shows observed layout differences beside the choice
// to design the request now or review a separate migration first.
export function StrategyChoiceSection({
  repository, value, disabled, embedded = false, showRepositoryReason = true, onChange,
}: StrategyChoiceSectionProps) {
  const choiceID = useId();
  const selected = resolveStrategySelection(value);
  const plainGo = repository.class === "go";
  const hasReason = showRepositoryReason && hasRepositoryLayoutReason(repository);
  return (
    <div className="adoption-service" data-embedded={embedded || undefined} role="group" aria-labelledby={choiceID}
      aria-describedby={hasReason ? `${choiceID}-layout` : undefined}>
      <div className="adoption-service-head">
        <strong id={choiceID}>Where should Highbay start?</strong>
        {hasReason ? <p id={`${choiceID}-layout`}><RepositoryLayoutReason repository={repository} /></p> : null}
      </div>
      <div className="adoption-strategy-options">
        <Button variant="secondary" aria-pressed={selected === "adopt_with_request"} disabled={disabled}
          aria-labelledby={`${choiceID}-design`} aria-describedby={`${choiceID}-design-effect`}
          onClick={() => onChange("adopt_with_request")}>
          <strong id={`${choiceID}-design`}>{plainGo ? "Include a Goa design with this request" : "Design my change"}</strong>
          <span id={`${choiceID}-design-effect`}>{plainGo ? "Review the Goa design and your requested change together."
            : "Review your feature and any repository changes it needs together."}</span>
        </Button>
        <Button variant="secondary" aria-pressed={selected === "migrate_first"} disabled={disabled}
          aria-labelledby={`${choiceID}-migration`} aria-describedby={`${choiceID}-migration-effect`}
          onClick={() => onChange("migrate_first")}>
          <strong id={`${choiceID}-migration`}>{plainGo ? "Review a Goa design first" : "Plan a separate migration first"}</strong>
          <span id={`${choiceID}-migration-effect`}>{plainGo ? "Review the Goa design on its own. Your request waits for that work to merge."
            : "Review a migration that preserves existing behavior. Your request waits until it’s merged."}</span>
        </Button>
      </div>
    </div>
  );
}

interface BaselineOutputPaneProps {
  output: BaselineOutputState;
  opener: HTMLButtonElement;
  fallbackFocus?: React.RefObject<HTMLElement | null>;
  baselineEvidence?: BaselineEvidence;
  disabled: boolean;
  onClose: () => void;
  onLoadMore: () => void;
  onLoadFailures: () => void;
  onOpenFailure: (failure: BaselineTestFailure, readThrough?: string | null) => boolean;
  onReadFullOutput: () => boolean;
  onReturnToResults: () => void;
  onReadSource: () => void;
}

// EvidencePosition identifies the exact control and scroll position restored by Back.
interface EvidencePosition {
  scrollTop: number;
  opener: HTMLButtonElement;
}

// TestEvidencePosition keeps only the selected test's reading positions and
// the continuation to replay when returning from the full log.
interface TestEvidencePosition {
  failure: BaselineTestFailure;
  readThrough?: string | null;
  logScrollTop: number;
  sources: ReadonlyMap<string, BaselineSourcePosition>;
}

interface LogReturn {
  position: EvidencePosition;
  test?: TestEvidencePosition;
}

// BaselineOutputPane lets the owner read the saved test results, output and
// checked source beside Work. Expand opens the full-width sheet for longer
// evidence and Collapse returns the reader to the side.
export function BaselineOutputPane({
  output, opener, fallbackFocus, baselineEvidence, disabled, onClose, onLoadMore, onLoadFailures, onOpenFailure, onReadFullOutput,
  onReturnToResults, onReadSource,
}: BaselineOutputPaneProps) {
  const [expanded, setExpanded] = useState(false);
  const [returned, setReturned] = useState<BaselineTestFailure>();
  const [diagnosticOpen, setDiagnosticOpen] = useState(false);
  const diagnosticID = useId();
  const content = useRef<HTMLDivElement>(null);
  const body = useRef<HTMLDivElement>(null);
  const heading = useRef<HTMLHeadingElement>(null);
  const listPosition = useRef<EvidencePosition>(null);
  const logReturn = useRef<LogReturn>(null);
  const testReadingPosition = useRef<LogReturn>(null);
  const fullLogOpener = useRef<HTMLButtonElement>(null);
  const pendingFocus = useRef<EvidencePosition | "heading">(null);
  const selection = output.selection;
  const index = output.failures;
  const details = output.details;
  const logStatus = index?.page?.log_status;
  const canOpenSavedLog = index === undefined || logStatus === "available" ||
    (logStatus === undefined && index.error !== null);
  const showingDetails = details !== undefined && selection === undefined;
  const showingLog = selection?.kind === "full" || (index === undefined && details === undefined);
  const selectedTest = selection?.kind === "test" ? selection.failure : undefined;
  const checkedCommit = baselineEvidence === undefined ? undefined : (
    <>
      {baselineEvidence.earlier ? "Earlier check · commit" : "Checked commit"}{" "}
      <code title={baselineEvidence.commit}>{shortCommit(baselineEvidence.commit)}</code>
    </>
  );

  // Return the reader to the control and position from which they opened evidence.
  useLayoutEffect(() => {
    const viewport = body.current;
    if (viewport === null) return;
    const focus = pendingFocus.current;
    pendingFocus.current = null;
    if (focus === "heading") {
      viewport.scrollTop = 0;
      heading.current?.focus({ preventScroll: true });
    } else if (focus !== null) {
      viewport.scrollTop = focus.scrollTop;
      const target = focus.opener.isConnected ? focus.opener : fullLogOpener.current;
      target?.focus({ preventScroll: true });
      if (target !== null && viewport.contains(target)) revealFailureRow(viewport, target);
    }
  }, [selection]);

  // Reopening a test after the full log reads the saved evidence again.
  // Restore its scroll after those reads if the reader kept the opener focused.
  useLayoutEffect(() => {
    const restored = testReadingPosition.current;
    const viewport = body.current;
    if (restored?.test === undefined || viewport === null || selectedTest === undefined || output.loading ||
      output.source === undefined || output.source.state === "loading") return;
    testReadingPosition.current = null;
    const control = restored.position.opener.isConnected ? restored.position.opener : fullLogOpener.current;
    if (viewport.ownerDocument.activeElement !== control) return;
    const log = content.current?.querySelector<HTMLElement>(".check-output-text");
    if (log !== null && log !== undefined) log.scrollTop = restored.test.logScrollTop;
    viewport.scrollTop = restored.position.scrollTop;
  }, [selectedTest, output.loading, output.source]);

  const title = selectedTest?.test ?? (selection?.kind === "full" ? "Full check log" : output.title);
  const packageName = selectedTest?.package;
  const subtitle = packageName === undefined && checkedCommit === undefined ? undefined : (
    <>
      {packageName === undefined ? null : (
        <span className="check-output-package"><CodeIdentifier value={packageName} /></span>
      )}
      {checkedCommit}
    </>
  );

  function openFullLog(control: HTMLButtonElement) {
    const position = evidencePosition(control);
    const test = selectedTest === undefined ? undefined : {
      failure: selectedTest,
      readThrough: output.pages.length === 0 ? undefined : output.nextCursor ?? null,
      logScrollTop: content.current?.querySelector(".check-output-text")?.scrollTop ?? 0,
      sources: checkedSourcePositions(content.current),
    };
    if (!onReadFullOutput()) return false;
    testReadingPosition.current = null;
    logReturn.current = { position, test };
    pendingFocus.current = "heading";
    return true;
  }

  function navigateBack() {
    testReadingPosition.current = null;
    if (selection?.kind === "full") {
      const origin = logReturn.current;
      logReturn.current = null;
      if (origin?.test !== undefined) {
        testReadingPosition.current = origin;
        if (onOpenFailure(origin.test.failure, origin.test.readThrough)) {
          pendingFocus.current = origin.position;
          return;
        }
        testReadingPosition.current = null;
      }
      pendingFocus.current = origin?.test === undefined ? origin?.position ?? null : listPosition.current;
    } else {
      pendingFocus.current = listPosition.current;
    }
    listPosition.current = null;
    onReturnToResults();
  }

  function evidencePosition(control: HTMLButtonElement): EvidencePosition {
    return { scrollTop: body.current?.scrollTop ?? 0, opener: control };
  }

  return (
    <div data-baseline-output>
      <DetailPane
        place={expanded ? "sheet" : "side"}
        title={title}
        sub={subtitle}
        returnTo={logReturn.current?.test !== undefined ? "test evidence" : details === undefined ? "all failed tests" : "check details"}
        onExpand={expanded ? undefined : () => setExpanded(true)}
        onCollapse={expanded ? () => setExpanded(false) : undefined}
        onClose={onClose}
        returnFocusTo={opener}
        fallbackFocusTo={fallbackFocus}
        headingRef={heading}
        back={selection === undefined ? undefined : { onClick: navigateBack, ref: null,
          text: logReturn.current?.test !== undefined ? "Back to test" : details === undefined ? "All failed tests" : "Check details" }}
        bodyRef={body}
        readingHeader={{ action: index !== undefined && canOpenSavedLog && !showingDetails ? (
          <LinkButton hidden={showingLog} ref={fullLogOpener} variant="text" disabled={disabled}
            onClick={(event) => openFullLog(event.currentTarget)}>
            Full check log
          </LinkButton>
        ) : undefined }}
      >
        {showingDetails ? (
          <div className="check-output-diagnostic">
            <p>{details.summary.kind === "diagnostic"
              ? <code className="check-diagnostic-excerpt">{details.summary.text}</code>
              : details.summary.text}</p>
            {!canOpenSavedLog && !details.diagnostic ? null : <div className="adoption-actions">
              {canOpenSavedLog ? (
                <Button ref={fullLogOpener} variant="secondary" disabled={disabled}
                  onClick={(event) => openFullLog(event.currentTarget)}>View saved log</Button>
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
        {showingLog || selectedTest !== undefined ? (
          <div ref={content} role="region" aria-label={title}
            className="check-output-log" data-test-evidence={selectedTest !== undefined || undefined}>
            {selectedTest === undefined ? <CheckOutputLog output={output} disabled={disabled} onLoadMore={onLoadMore} /> : (
              <>
                <section className="check-output-log" aria-label="Saved check output">
                  <CheckOutputLog output={output} disabled={disabled} onLoadMore={onLoadMore} />
                </section>
                {output.source === undefined ? null : <BaselineTestSourceView source={output.source}
                  positions={testReadingPosition.current?.test?.sources} onRetry={onReadSource} />}
              </>
            )}
          </div>
        ) : null}
        {index === undefined || (details !== undefined && index.page?.capture === "unavailable") ? null : (
          <div hidden={selection !== undefined}>
            {logStatus === "unreadable" && !showingDetails ? <p role="alert">Highbay couldn’t read the saved check log.</p> : null}
            {logStatus === "absent" && !showingDetails ? <p>This check saved no output.</p> : null}
            <BaselineTestFailures
              evidence={index}
              modulePath={baselineEvidence?.modulePath}
              viewport={body}
              disabled={disabled}
              returned={returned}
              onLoad={onLoadFailures}
              onOpen={(failure, opener) => {
                const position = evidencePosition(opener);
                if (!onOpenFailure(failure)) return;
                setReturned(failure);
                listPosition.current = position;
                pendingFocus.current = "heading";
              }}
            />
          </div>
        )}
      </DetailPane>
    </div>
  );
}

// The checked files own their inner scrolling areas. Remember those offsets
// and which files were expanded while the reader visits the full log.
function checkedSourcePositions(content: HTMLElement | null): ReadonlyMap<string, BaselineSourcePosition> {
  const positions = new Map<string, BaselineSourcePosition>();
  for (const file of content?.querySelectorAll<HTMLElement>("[data-checked-source]") ?? []) {
    const path = file.dataset.checkedSource;
    const code = file.querySelector("pre");
    if (path === undefined || code === null) continue;
    positions.set(path, { full: file.hasAttribute("data-full-source"), scrollTop: code.scrollTop });
  }
  return positions;
}
