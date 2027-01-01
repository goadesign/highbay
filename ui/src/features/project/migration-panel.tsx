// Migrate-first workflow status, owner-approved isolated legacy cleanup review,
// and exact accepted-migration Story verification report sheet for Discover.
import React, { useId, useRef } from "react";
import {
  Alert, Badge, Button, Checkbox, LinkButton, ModalDialog, WorkspaceLink, WorkspaceWriteButton, useFocusOnRemoval, type ActionAvailability,
} from "../../ui";
import type { WorkspaceAddress } from "../../domain/journey";
import type { ReviewDiffProblem } from "../../domain/test-repair";
import type { RepositoryCheckObservation, RepositoryInspection, RepositoryMigration } from "../../types";
import { shortCommit, stopHoldsDesign, type AdoptionBadgeVariant, type BoundaryReview, type OpenCheckOutput, type serviceCheckStep, type StartState } from "../../domain/adoption";
import {
  canDiscardLegacyCleanup, cleanupConfirmationKey, cleanupConfirmationLabel,
  cleanupStatusSummary, cleanupStoryCheckSummary,
  isActiveLegacyCleanup, migrationOffersImportReview, migrationStatusSummary, partitionRetiredFiles,
  requiresDeliberateCleanupConfirmation, type CleanupStoryReportState,
} from "../../domain/migration";
import {
  formatShortDateTime, formatVerificationEnvironment,
  verificationScenarioBadgeVariant, verificationScenarioOutcomeLabel,
} from "../../domain/roles";
import { verificationPassed } from "../../domain/verification";
import type { AffectedFilesSelection } from "./affected-files-pane";
import { RepairCheckCard, ReviewDiffNotice, type RepairAttentionTerminal } from "./test-repair-panel";
import { RunningCheckBadge, RunningCheckNotice, runningCheckStopDescription } from "./running-check-status";
import { hasRepositoryLayoutReason, RepositoryLayoutReason } from "./repository-layout-reason";

export interface MigrationServiceCheckState {
  label: string;
  variant: AdoptionBadgeVariant;
  action: NonNullable<ReturnType<typeof serviceCheckStep>>;
  // summary says what the check means for the migration's saved work, or is
  // absent when its badge and notice say everything.
  summary?: string;
  failure?: string;
  notice?: string;
  running?: RepositoryCheckObservation;
  start: StartState;
  retryError?: string | null;
  onRetry?: () => void;
  // onStop stops the running dependency check, stopping reports that stop
  // still in flight, and stopError its refusal while the check still runs.
  onStop?: () => void;
  stopping?: boolean;
  stopError?: string | null;
}

export interface RepositoryMigrationPanelProps {
  migration: RepositoryMigration;
  disabled: boolean;
  pending: "start" | "skip" | "approve" | "discard" | null;
  error: string | null;
  warning?: string;
  confirmedKey: string | null;
  diffProblem?: ReviewDiffProblem;
  diffOpen?: boolean;
  failedBaselineCommit?: string;
  serviceCheck?: MigrationServiceCheckState;
  // repository is Highbay's inspection of the migration's starting commit,
  // when it holds one. A migration ready to plan states its layout reason.
  repository?: RepositoryInspection;
  // startingCommitShown reports that the repository card beside this one
  // names the starting commit, so a migration ready to plan leaves it out.
  startingCommitShown?: boolean;
  // boundaryReview is the passing check's service boundary review of the
  // starting commit, while the checkout is there. A migration ready to plan
  // opens its affected files; no other card on its page shows them then.
  boundaryReview?: BoundaryReview;
  inFeatureBrief?: boolean;
  // established is true once the project's first change has merged (no
  // first-use adoption remains), so standalone migration copy never suggests
  // starting a new migration on a moved checkout.
  established?: boolean;
  placement?: "above" | "below";
  attentionTerminal?: RepairAttentionTerminal;
  // migrationActionPending is the migration action waiting for its reply:
  // its button stays focused as busy, and the card's other actions wait.
  migrationActionPending?: "start" | "stop" | "resume" | "continue" | null;
  // migrationActionError is the error the card's last migration action left.
  // A Request migration plan refused because the page no longer matched
  // leaves none: the reread card shows the current step.
  migrationActionError?: string | null;
  onStopMigration: (changeID: string) => void;
  onOpenAffectedFiles: (selection: AffectedFilesSelection) => void;
  onStartCleanup: (changeID: string) => void;
  onSkipCleanup: (changeID: string) => void;
  onApproveCleanup: (cleanupID: string, candidateCommit: string, checkOpID: string) => void;
  onDiscardCleanup: (cleanupID: string) => void;
  onConfirmChange: (key: string, checked: boolean) => void;
  onReviewFiles: (cleanupID: string, opener: HTMLElement) => void;
  onRestoreCleanupDiff: (cleanupID: string, candidateCommit: string, checkOpID: string) => void;
  onReadRestoredDiff: (cleanupID: string, candidateCommit: string, checkOpID: string) => void;
  onOpenOutput: OpenCheckOutput;
  onOpenStoryReport: (runID: string) => void;
  onRetryArchitect: (changeID: string) => void;
  // onContinue asks the Architect to plan a migration whose checks passed,
  // naming the saved work (the feature, or the standalone migration) and the
  // commit this page showed.
  onContinue: (changeID: string, commit: string) => void;
  onNavigate: (address: WorkspaceAddress) => void;
  onRefresh: () => void;
}

// RepositoryMigrationPanel displays the migrate-first hold, link to the active
// migration change, legacy cleanup choice or candidate review evidence, and
// folder or branch recovery driven by workspace.migration.
export function RepositoryMigrationPanel({
  migration,
  disabled,
  pending,
  error,
  warning,
  confirmedKey,
  diffProblem,
  diffOpen = false,
  failedBaselineCommit,
  serviceCheck,
  repository,
  startingCommitShown = false,
  boundaryReview,
  inFeatureBrief = false,
  established = false,
  placement = "above",
  attentionTerminal,
  migrationActionPending,
  migrationActionError,
  onStopMigration,
  onOpenAffectedFiles,
  onStartCleanup,
  onSkipCleanup,
  onApproveCleanup,
  onDiscardCleanup,
  onConfirmChange,
  onReviewFiles,
  onRestoreCleanupDiff,
  onReadRestoredDiff,
  onOpenOutput,
  onOpenStoryReport,
  onRetryArchitect,
  onContinue,
  onNavigate,
  onRefresh,
}: RepositoryMigrationPanelProps) {
  const headingID = useId();
  const headingRef = useRef<HTMLHeadingElement>(null);
  const recoverFocus = useFocusOnRemoval(headingRef, "[data-check-destination]");
  const confirmID = useId();
  const serviceNoticeID = useId();
  const cleanup = migration.cleanup;
  const activeCleanup = isActiveLegacyCleanup(cleanup) ? cleanup : undefined;
  const restoreOriginalFolder = migration.state === "original_folder_required";
  const showCheckoutMoved = migration.state === "checkout_changed";
  const showModuleChanged = migration.state === "module_changed";
  const retainedCleanup = activeCleanup ??
    ((showCheckoutMoved || restoreOriginalFolder || showModuleChanged) && cleanup?.candidate !== undefined ? cleanup : undefined);
  const startShort = shortCommit(migration.starting_commit);
  const migrationShort = shortCommit(migration.migration_commit);
  const featureShort = shortCommit(migration.feature_commit);
  const candidate = retainedCleanup?.candidate;
  const candidateShort = shortCommit(candidate?.commit);
  const busy = disabled || pending !== null;

  const canApproveCleanup = activeCleanup !== undefined &&
    migration.state === "cleanup" &&
    activeCleanup.state === "ready_for_approval" &&
    activeCleanup.approval.type === "available" &&
    candidate !== undefined && diffProblem === undefined;
  const approvalError = error ?? (pending === null ? activeCleanup?.message : undefined);
  const status = activeCleanup !== undefined && migration.state === "cleanup"
    ? cleanupStatusSummary(activeCleanup, migration.target_branch, canApproveCleanup)
    : migrationStatusSummary(migration, failedBaselineCommit, established);
  const unframedQueuedFeature = migration.feature_change_id !== undefined && migration.migration_commit === undefined;
  const recordedCheckoutShort = migration.checkout_commit !== migration.starting_commit
    ? shortCommit(migration.checkout_commit) : undefined;
  const showUnavailableApproval = activeCleanup !== undefined &&
    migration.state === "cleanup" &&
    activeCleanup.state === "ready_for_approval" &&
    activeCleanup.approval.type === "unavailable";
  const approvalReasonVisible = migration.state === "cleanup" &&
    activeCleanup?.state === "ready_for_approval" && (diffProblem !== undefined || showUnavailableApproval);
  // statusCopy is the shown service check's own summary, else the migration's
  // status, which an approval reason replaces.
  const statusCopy = serviceCheck !== undefined ? serviceCheck.summary : approvalReasonVisible ? undefined : status.detail;
  const showCleanupResume = activeCleanup !== undefined &&
    migration.state === "cleanup" &&
    activeCleanup.worker_action !== "none";
  const showCleanupDiscard = activeCleanup !== undefined && canDiscardLegacyCleanup(activeCleanup);
  const showCleanupChoice = migration.state === "cleanup" && activeCleanup === undefined;
  const retiredCount = candidate?.retired_files.length ?? 0;
  const canReviewFiles = retainedCleanup !== undefined && retiredCount > 0 &&
    retainedCleanup.state !== "discarding" && retainedCleanup.state !== "discarded";
  const partitionedRetired = candidate === undefined ? null : partitionRetiredFiles(candidate.retired_files);
  const confirmKey = activeCleanup === undefined ? null : cleanupConfirmationKey(activeCleanup);
  const needsConfirmation = candidate !== undefined && requiresDeliberateCleanupConfirmation(candidate);
  const confirmed = confirmKey !== null && confirmedKey === confirmKey;

  const showTopResume = !canApproveCleanup && showCleanupResume;
  const showTopDiscard = !canApproveCleanup && showCleanupDiscard;
  const showMigrationLink = migration.state === "designing";
  const featureChangeID = migration.feature_change_id;
  const showFeatureLink = featureChangeID !== undefined && !inFeatureBrief &&
    (migration.state === "ready" || migration.state === "restart" ||
      migrationOffersImportReview(migration) || serviceCheck !== undefined);
  const checkingDesign = serviceCheck?.action === "checking_service_imports" ||
    serviceCheck?.action === "checking_design_dependencies";
  const showServiceAction = !inFeatureBrief && serviceCheck?.onRetry !== undefined && !checkingDesign;
  const showStop = !inFeatureBrief && checkingDesign && serviceCheck.onStop !== undefined;
  const showRetryButton = !inFeatureBrief && migration.state === "retry_architect";
  // A migration ready to plan offers its one action here on Discover and on
  // the held feature's page, whose heading already names the state.
  const readyToPlan = migration.state === "ready_to_plan";
  const showStatusBadge = !(approvalReasonVisible && serviceCheck === undefined) && !(readyToPlan && inFeatureBrief);
  const layoutReason = readyToPlan && repository !== undefined && hasRepositoryLayoutReason(repository) ? repository : undefined;
  const boundaryFiles = readyToPlan ? boundaryReview : undefined;
  const showTopActions = showCleanupChoice || showTopResume || canReviewFiles ||
    showTopDiscard || showMigrationLink || showFeatureLink || showServiceAction || showStop || showRetryButton || readyToPlan || migration.can_stop;

  const storySummary = candidate === undefined ? null : cleanupStoryCheckSummary(candidate);
  const storyRunID = candidate?.story_run_id;

  return (
    <section
      className="repair-card"
      data-placement={placement === "below" ? "below" : undefined}
      data-state={activeCleanup !== undefined && migration.state === "cleanup" ? activeCleanup.state : migration.state}
      data-checked-review={retainedCleanup === undefined ? undefined : "cleanup-" + retainedCleanup.cleanup_id}
      aria-labelledby={headingID}
    >
      <header className="adoption-head">
        <div className="adoption-title">
          <h2 id={headingID} ref={headingRef} tabIndex={-1}>
            {activeCleanup !== undefined && migration.state === "cleanup"
              ? "Legacy cleanup"
              : "Repository migration"}
          </h2>
          <div className="adoption-meta">
            <span>Branch <code>{migration.target_branch}</code></span>
            {startShort === undefined || (readyToPlan && startingCommitShown) ? null : <span>Starting <code>{startShort}</code></span>}
            {showCheckoutMoved && unframedQueuedFeature && recordedCheckoutShort !== undefined ? (
              <span>Last checked <code title={migration.checkout_commit}>{recordedCheckoutShort}</code></span>
            ) : null}
            {migrationShort === undefined ? null : <span>Migration <code>{migrationShort}</code></span>}
            {featureShort === undefined ? null : <span>Ready at <code>{featureShort}</code></span>}
            {candidateShort === undefined ? null : <span>Cleanup commit <code>{candidateShort}</code></span>}
            {retiredCount > 0 ? (
              <span>{retiredCount === 1 ? "1 retired file" : `${retiredCount} retired files`}</span>
            ) : null}
          </div>
        </div>
        {!showStatusBadge ? null : serviceCheck?.running === undefined ? (
          <Badge variant={serviceCheck?.variant ?? status.badgeVariant}>{serviceCheck?.label ?? status.badgeLabel}</Badge>
        ) : <RunningCheckBadge running={serviceCheck.running} label={serviceCheck.label} />}
      </header>

      {layoutReason === undefined ? null : <p className="repair-copy"><RepositoryLayoutReason repository={layoutReason} /></p>}
      {boundaryFiles === undefined ? null : (
        <p className="repair-copy">
          <LinkButton variant="text" onClick={(event) => onOpenAffectedFiles({
            kind: "imports", opID: boundaryFiles.baseline.op_id, commit: boundaryFiles.baseline.commit,
            opening: { kind: "list" }, opener: event.currentTarget, fallbackFocus: headingRef,
          })}>
            Review {boundaryFiles.findings.total} service boundary {boundaryFiles.findings.total === 1 ? "exception" : "exceptions"}
          </LinkButton>
        </p>
      )}
      {statusCopy === undefined ? null : <p className="repair-copy">{statusCopy}</p>}
      {cleanup?.state === "discarded" && cleanup.message !== undefined ? (
        <p className="repair-copy repair-discard-notice">{cleanup.message}</p>
      ) : null}

      {serviceCheck?.failure === undefined ? null : (
        <p className="workspace-error" role="alert">{serviceCheck.failure}</p>
      )}

      {serviceCheck?.running !== undefined ? (
        <RunningCheckNotice running={serviceCheck.running} id={serviceNoticeID}
          holds={showStop ? stopHoldsDesign("dependencies") : undefined} />
      ) : serviceCheck?.notice !== undefined && (showServiceAction || checkingDesign) ? (
        <p className="repair-copy" id={serviceNoticeID}>{serviceCheck.notice}</p>
      ) : null}

      {serviceCheck?.retryError !== undefined && serviceCheck.retryError !== null ? (
        <p className="workspace-error" role="alert">{serviceCheck.retryError}</p>
      ) : null}
      {showStop && serviceCheck.stopError !== undefined && serviceCheck.stopError !== null ? (
        <p className="workspace-error" role="alert">{serviceCheck.stopError}</p>
      ) : null}

      {showCheckoutMoved ? (
        <Alert variant="warning">
          <div className="repair-alert-row">
            {unframedQueuedFeature ? (
              <span>
                Continue this migration from the original Go module on branch <code>{migration.target_branch}</code>{" "}
                to run current checks.
              </span>
            ) : (
              <span>
                Continue this migration on branch <code>{migration.target_branch}</code> at commit{" "}
                <code title={migration.checkout_commit}>{shortCommit(migration.checkout_commit)}</code>.
              </span>
            )}
            <Button variant="secondary" disabled={busy} onClick={onRefresh}>
              Check again
            </Button>
          </div>
        </Alert>
      ) : null}
      {showModuleChanged ? (
        <Alert variant="warning">
          <div className="repair-alert-row">
            <span>
              This migration is for <code>{migration.module_path}</code>. Restore that module in the original repository on{" "}
              <code>{migration.target_branch}</code> to continue.
            </span>
            <Button variant="secondary" disabled={busy} onClick={onRefresh}>
              Check again
            </Button>
          </div>
        </Alert>
      ) : null}
      {restoreOriginalFolder ? (
        <Alert variant="warning">
          <p className="workspace-reopen">Once project work finishes, run <code>highbay stop</code> in the project folder.
            Move the replacement folder aside and put the original folder back at the project path.
            Run <code>highbay</code> in the restored folder and open your saved request.</p>
        </Alert>
      ) : null}

      {retainedCleanup !== undefined && diffProblem !== undefined && candidate !== undefined ? (
        <ReviewDiffNotice ref={recoverFocus} problem={diffProblem} availability={busy ? "unavailable" : "available"} hideBehindDiff={diffOpen} canReviewFiles={canReviewFiles}
          onRestore={() => onRestoreCleanupDiff(retainedCleanup.cleanup_id, candidate.commit, candidate.module_check.op_id)}
          onRead={() => onReadRestoredDiff(retainedCleanup.cleanup_id, candidate.commit, candidate.module_check.op_id)}
          onRefresh={() => {
            headingRef.current?.focus({ preventScroll: true });
            onRefresh();
          }} />
      ) : !diffOpen && showUnavailableApproval && activeCleanup.approval.type === "unavailable" ? (
        <Alert variant="warning">
          <div className="repair-alert-row">
            <span>{activeCleanup.approval.value.reason}</span>
            <Button variant="secondary" disabled={busy} onClick={onRefresh}>
              Refresh review
            </Button>
          </div>
        </Alert>
      ) : null}

      {attentionTerminal === undefined ? null : (
        <Alert variant="warning">
          <div className="repair-alert-row">
            <span>{attentionTerminal.detail}</span>
            <Button variant="secondary" disabled={disabled} onClick={attentionTerminal.onOpen}>
              Open Legacy cleanup terminal
            </Button>
          </div>
        </Alert>
      )}

      {migrationActionError == null ? null : <p className="workspace-error" role="alert">{migrationActionError}</p>}
      {showTopActions ? (
        <div className="adoption-actions">
          {showMigrationLink ? (
            <WorkspaceLink
              variant="accent"
              address={{ kind: "change", id: migration.migration_change_id }}
              onNavigate={onNavigate}
            >
              Open migration
            </WorkspaceLink>
          ) : null}
          {showServiceAction && serviceCheck?.onRetry !== undefined ? (
            <WorkspaceWriteButton
              variant="primary"
              aria-describedby={serviceCheck.notice === undefined ? undefined : serviceNoticeID}
              disabled={busy || serviceCheck.start !== "ready"}
              onClick={serviceCheck.onRetry}
            >
              {serviceCheck.start === "starting"
                ? "Starting…"
                : serviceCheck.action === "retry_design_dependencies" ? "Retry dependency check"
                  : serviceCheck.action === "check_design_dependencies" ? "Check design dependencies"
                    : serviceCheck.action === "retry_service_imports" ? "Retry boundary check" : "Check service boundaries"}
            </WorkspaceWriteButton>
          ) : null}
          {showStop && serviceCheck.onStop !== undefined ? (
            <WorkspaceWriteButton
              ref={recoverFocus}
              variant="secondary"
              aria-describedby={serviceCheck.running !== undefined ? runningCheckStopDescription(serviceNoticeID)
                : serviceCheck.notice === undefined ? undefined : serviceNoticeID}
              disabled={busy || serviceCheck.stopping === true}
              onClick={serviceCheck.onStop}
            >
              {serviceCheck.stopping === true ? "Stopping…" : "Stop dependency check"}
            </WorkspaceWriteButton>
          ) : null}
          {showFeatureLink ? (
            <WorkspaceLink
              variant={showServiceAction ? undefined : "accent"}
              address={{ kind: "change", id: featureChangeID }}
              onNavigate={onNavigate}
            >
              {!showServiceAction && (serviceCheck?.action === "retry_service_imports" || serviceCheck?.action === "retry_design_dependencies")
                ? "Open saved request to retry"
                : "Open saved request"}
            </WorkspaceLink>
          ) : null}
          {showRetryButton ? (
            <WorkspaceWriteButton
              ref={recoverFocus}
              variant="primary"
              disabled={busy || (migrationActionPending != null && migrationActionPending !== "resume")}
              busy={migrationActionPending === "resume"}
              busyLabel="Sending…"
              onClick={() => onRetryArchitect(migration.migration_change_id)}
            >
              Send to Architect
            </WorkspaceWriteButton>
          ) : null}
          {readyToPlan ? (
            <WorkspaceWriteButton
              ref={recoverFocus}
              variant="primary"
              disabled={busy || (migrationActionPending != null && migrationActionPending !== "continue")}
              busy={migrationActionPending === "continue"}
              busyLabel="Requesting a plan…"
              onClick={() => onContinue(migration.feature_change_id ?? migration.migration_change_id, migration.starting_commit)}
            >
              Request migration plan
            </WorkspaceWriteButton>
          ) : null}
          {migration.can_stop ? (
            <WorkspaceWriteButton ref={recoverFocus} variant="secondary" disabled={busy || (migrationActionPending != null && migrationActionPending !== "stop")}
              busy={migrationActionPending === "stop"} busyLabel="Stopping…"
              onClick={() => onStopMigration(migration.migration_change_id)}>Stop migration</WorkspaceWriteButton>
          ) : null}
          {showCleanupChoice ? (
            <>
              <WorkspaceWriteButton
                variant="primary"
                disabled={busy}
                onClick={() => onStartCleanup(migration.migration_change_id)}
              >
                {pending === "start" ? "Starting cleanup…" : "Clean up legacy code"}
              </WorkspaceWriteButton>
              <WorkspaceWriteButton
                variant="secondary"
                disabled={busy}
                onClick={() => onSkipCleanup(migration.migration_change_id)}
              >
                {pending === "skip" ? "Keeping legacy code…" : "Keep legacy code"}
              </WorkspaceWriteButton>
            </>
          ) : null}
          {showTopResume && activeCleanup !== undefined ? (
            <WorkspaceWriteButton
              variant="secondary"
              disabled={busy}
              onClick={() => onStartCleanup(migration.migration_change_id)}
            >
              {pending === "start"
                ? "Starting…"
                : activeCleanup.worker_action === "retry"
                  ? "Retry cleanup"
                  : "Resume cleanup"}
            </WorkspaceWriteButton>
          ) : null}
          {canReviewFiles && retainedCleanup !== undefined ? (
            <Button
              variant="secondary"
              disabled={disabled}
              data-checked-diff-action
              onClick={(event) => onReviewFiles(retainedCleanup.cleanup_id, event.currentTarget)}
            >
              Review files
            </Button>
          ) : null}
          {showTopDiscard && activeCleanup !== undefined ? (
            <WorkspaceWriteButton
              variant="ghost"
              disabled={busy}
              onClick={() => onDiscardCleanup(activeCleanup.cleanup_id)}
            >
              {pending === "discard" ? "Discarding…" : "Discard cleanup"}
            </WorkspaceWriteButton>
          ) : null}
        </div>
      ) : null}

      {warning === undefined ? null : <Alert variant="warning" role="status">{warning}</Alert>}
      {!canApproveCleanup && error !== null ? (
        <p className="workspace-error" role="alert">{error}</p>
      ) : null}

      {candidate !== undefined && retainedCleanup !== undefined && storySummary !== null ? (
        <div className="repair-evidence">
          <div className="repair-checks">
            <RepairCheckCard
              heading="Module tests"
              kind="candidate"
              check={candidate.module_check}
              commit={candidate.commit}
              outputButtonLabel="View module test output"
              outputTitle="Cleanup module test output"
              disabled={disabled}
              onOpenOutput={onOpenOutput}
            />
            <div className="repair-check" data-kind="story" data-state={candidate.story_state}>
              <div className="repair-check-head">
                <h3>Accepted migration Story</h3>
                <Badge variant={storySummary.badgeVariant}>{storySummary.badgeLabel}</Badge>
              </div>
              <p className="repair-copy">{storySummary.detail}</p>
              {storyRunID === undefined ? null : (
                <div className="repair-check-actions">
                  <LinkButton
                    variant="text"
                    disabled={disabled}
                    onClick={() => onOpenStoryReport(storyRunID)}
                  >
                    View Story verification report
                  </LinkButton>
                </div>
              )}
            </div>
          </div>

          {partitionedRetired === null ? null : (
            <>
              {partitionedRetired.tests.length === 0 ? null : (
                <section className="repair-file-group" data-tone="warning">
                  <h3>Tests and fixtures to delete ({partitionedRetired.tests.length})</h3>
                  <p className="repair-copy">The migration Story report records the checks that ran after removal.</p>
                </section>
              )}
              {partitionedRetired.repoFiles.length === 0 ? null : (
                <section className="repair-file-group" data-tone="warning">
                  <h3>Workflows and docs to delete ({partitionedRetired.repoFiles.length})</h3>
                  <p className="repair-copy">Check that these files cover only the retired legacy code.</p>
                </section>
              )}
              {partitionedRetired.other.length === 0 ? null : (
                <section className="repair-file-group" data-tone="note">
                  <h3>Legacy files to delete ({partitionedRetired.other.length})</h3>
                </section>
              )}
            </>
          )}
        </div>
      ) : null}

      {canApproveCleanup && needsConfirmation && confirmKey !== null ? (
        <label className="repair-confirm" htmlFor={confirmID}>
          <Checkbox
            id={confirmID}
            checked={confirmed}
            disabled={busy}
            onChange={(event) => onConfirmChange(confirmKey, event.currentTarget.checked)}
          />
          <span>{cleanupConfirmationLabel(candidate)}</span>
        </label>
      ) : null}

      {canApproveCleanup && approvalError !== undefined ? (
        <p className="workspace-error" role="alert">{approvalError}</p>
      ) : null}

      {canApproveCleanup && activeCleanup !== undefined ? (
        <div className="adoption-actions">
          <WorkspaceWriteButton
            variant="primary"
            disabled={busy || (needsConfirmation && !confirmed)}
            onClick={() => onApproveCleanup(activeCleanup.cleanup_id, candidate.commit, candidate.module_check.op_id)}
          >
            {pending === "approve" ? "Applying cleanup…" : "Approve and apply cleanup"}
          </WorkspaceWriteButton>
          {showCleanupDiscard ? (
            <WorkspaceWriteButton
              variant="ghost"
              disabled={busy}
              onClick={() => onDiscardCleanup(activeCleanup.cleanup_id)}
            >
              {pending === "discard" ? "Discarding…" : "Discard cleanup"}
            </WorkspaceWriteButton>
          ) : null}
        </div>
      ) : null}
    </section>
  );
}

export interface CleanupStoryReportDialogProps {
  report: CleanupStoryReportState;
  availability: ActionAvailability;
  onClose: () => void;
  onRetry: () => void;
}

// CleanupStoryReportDialog displays the accepted migration Story verification
// run returned by get_verification for one legacy cleanup candidate.
export function CleanupStoryReportDialog({ report, availability, onClose, onRetry }: CleanupStoryReportDialogProps) {
  const run = report.run;
  const candidateShort = shortCommit(run?.candidate_commit);
  const suiteShort = shortCommit(run?.suite_commit);
  const passed = run !== null && verificationPassed(run);
  const headingRef = useRef<HTMLHeadingElement>(null);
  const canRetry = !report.loading && report.error !== null && report.error.retryable;

  return (
    <ModalDialog
      id="workspace-cleanup-story-report"
      open={report.open}
      title="Migration Story verification"
      variant="sheet"
      availability={canRetry ? availability : undefined}
      onClose={onClose}
      headingRef={headingRef}
    >
      {report.loading ? (
        <p role="status">Loading verification report…</p>
      ) : report.error !== null ? (
        <>
          <p className="workspace-error" role="alert">{report.error.message}</p>
          {report.error.retryable ? (
            <div className="adoption-actions">
              <Button variant="secondary" availability={availability} onClick={() => {
                headingRef.current?.focus({ preventScroll: true });
                onRetry();
              }}>Try again</Button>
            </div>
          ) : null}
        </>
      ) : run === null ? (
        <p className="adoption-baseline-copy">No verification report was returned for this run.</p>
      ) : (
        <div className="repair-evidence">
          <div className="adoption-meta">
            {candidateShort === undefined ? null : <span>Cleanup commit <code>{candidateShort}</code></span>}
            {suiteShort === undefined ? null : <span>Suite <code>{suiteShort}</code></span>}
            <span>Run <code>{run.run_id.slice(0, 8)}</code></span>
          </div>

          {run.state.type === "running" ? (
            <div className="repair-check" data-state="running">
              <div className="repair-check-head">
                <h3>Verification running</h3>
                <Badge variant="accent">Running</Badge>
              </div>
              <p className="repair-copy">Started {formatShortDateTime(run.state.value.started_at)}.</p>
            </div>
          ) : run.state.type === "not_completed" ? (
            <div className="repair-check" data-state="setup_failed">
              <div className="repair-check-head">
                <h3>Verification stopped during {run.state.value.stage.replace(/_/g, " ")}</h3>
                <Badge variant="warning">
                  {run.state.value.kind === "interrupted" ? "Interrupted" : "Did not complete"}
                </Badge>
              </div>
              <p className="repair-copy">{run.state.value.summary}</p>
            </div>
          ) : (
            <>
              <div
                className="repair-check"
                data-state={
                  passed
                    ? "passed"
                    : run.state.value.report.counts.failed > 0
                      ? "failed"
                      : "incomplete"
                }
              >
                <div className="repair-check-head">
                  <h3>
                    {passed
                      ? "All Story scenarios passed"
                      : run.state.value.report.counts.failed > 0
                        ? "Story verification failed"
                        : "Story verification did not pass"}
                  </h3>
                  <Badge
                    variant={
                      passed
                        ? "success"
                        : run.state.value.report.counts.failed > 0
                          ? "destructive"
                          : "outline"
                    }
                  >
                    {passed
                      ? "Passed"
                      : run.state.value.report.counts.failed > 0
                        ? "Failed"
                        : "Did not pass"}
                  </Badge>
                </div>
                <p className="repair-copy">
                  {run.state.value.report.counts.passed} of {run.state.value.report.counts.required} required scenarios passed
                  {run.state.value.report.counts.failed > 0 ? ` · ${run.state.value.report.counts.failed} failed` : ""}
                  {run.state.value.report.counts.not_run > 0 ? ` · ${run.state.value.report.counts.not_run} did not run` : ""}
                  {run.state.value.report.counts.harness_error > 0 ? ` · ${run.state.value.report.counts.harness_error} could not run` : ""}
                  {" "}({formatVerificationEnvironment(run.state.value.environment)})
                </p>
              </div>

              {run.state.value.report.scenarios.length > 0 ? (
                <div className="repair-file-group">
                  <h3>Scenarios</h3>
                  <ul className="repair-file-list">
                    {run.state.value.report.scenarios.map((scenario) => (
                      <li key={scenario.id} className="repair-story-scenario">
                        <div className="repair-file-row">
                          <code>{scenario.id}</code>
                          <Badge variant={verificationScenarioBadgeVariant(scenario.outcome)}>
                            {verificationScenarioOutcomeLabel(scenario.outcome)}
                          </Badge>
                        </div>
                        {scenario.error === undefined || scenario.error === "" ? null : (
                          <p className="repair-copy">{scenario.error}</p>
                        )}
                        {scenario.checks === undefined || scenario.checks.length === 0 ? null : (
                          <ul className="repair-failure-list">
                            {scenario.checks.filter((check) => !check.passed).map((check) => (
                              <li key={check.name}>
                                <code>{check.name}</code>
                                {check.diagnostic !== undefined && check.diagnostic !== "" ? `: ${check.diagnostic}` : ""}
                              </li>
                            ))}
                          </ul>
                        )}
                      </li>
                    ))}
                  </ul>
                </div>
              ) : null}
            </>
          )}
        </div>
      )}
    </ModalDialog>
  );
}
