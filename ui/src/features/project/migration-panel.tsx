// Migrate-first workflow status, owner-approved isolated legacy cleanup review,
// and exact accepted-migration Story verification report sheet for Discover.
import React, { useId } from "react";
import { Alert, Badge, Button, Checkbox, LinkButton, ModalDialog, WorkspaceLink } from "../../ui";
import type { WorkspaceAddress } from "../../domain/journey";
import type { GetLegacyCleanupFileSourceRequest, RepositoryMigration } from "../../types";
import { shortCommit, type AdoptionBadgeVariant } from "../../domain/adoption";
import {
  canDiscardLegacyCleanup, cleanupConfirmationKey, cleanupConfirmationLabel,
  cleanupStatusSummary, cleanupStoryCheckSummary,
  isActiveLegacyCleanup, migrationStatusSummary, partitionRetiredFiles,
  requiresDeliberateCleanupConfirmation, type CleanupStoryReportState,
} from "../../domain/migration";
import {
  formatShortDateTime, formatVerificationEnvironment,
  verificationScenarioBadgeVariant, verificationScenarioOutcomeLabel,
} from "../../domain/roles";
import { RepairCheckCard, type RepairAttentionTerminal } from "./test-repair-panel";

export interface MigrationServiceCheckState {
  label: string;
  variant: AdoptionBadgeVariant;
  action: "prepare_service_imports" | "checking_service_imports" | "retry_service_imports";
  summary: string;
  failure?: string;
  notice?: string;
  starting?: boolean;
  retryError?: string | null;
  onRetry?: () => void;
}

export interface RepositoryMigrationPanelProps {
  migration: RepositoryMigration;
  disabled: boolean;
  pending: "start" | "skip" | "approve" | "discard" | null;
  error: string | null;
  confirmedKey: string | null;
  baselineFailed?: boolean;
  serviceCheck?: MigrationServiceCheckState;
  inFeatureBrief?: boolean;
  placement?: "above" | "below";
  attentionTerminal?: RepairAttentionTerminal;
  onStartCleanup: (featureChangeID: string) => void;
  onSkipCleanup: (featureChangeID: string) => void;
  onApproveCleanup: (cleanupID: string, candidateCommit: string) => void;
  onDiscardCleanup: (cleanupID: string) => void;
  onConfirmChange: (key: string, checked: boolean) => void;
  onOpenCleanupDiff: (cleanupID: string) => void;
  onOpenCleanupSource: (selected: GetLegacyCleanupFileSourceRequest, baseCommit: string) => void;
  onOpenOutput: (opID: string, title: string) => void;
  onOpenStoryReport: (runID: string) => void;
  onRetryArchitect?: (featureChangeID: string) => void;
  onNavigate: (address: WorkspaceAddress) => void;
  onRefresh: () => void;
}

// RepositoryMigrationPanel displays the migrate-first hold, link to the active
// migration change, legacy cleanup choice or candidate review evidence, and
// branch recovery guidance driven strictly by workspace.migration.
export function RepositoryMigrationPanel({
  migration,
  disabled,
  pending,
  error,
  confirmedKey,
  baselineFailed = false,
  serviceCheck,
  inFeatureBrief = false,
  placement = "above",
  attentionTerminal,
  onStartCleanup,
  onSkipCleanup,
  onApproveCleanup,
  onDiscardCleanup,
  onConfirmChange,
  onOpenCleanupDiff,
  onOpenCleanupSource,
  onOpenOutput,
  onOpenStoryReport,
  onRetryArchitect,
  onNavigate,
  onRefresh,
}: RepositoryMigrationPanelProps) {
  const headingID = useId();
  const confirmID = useId();
  const serviceNoticeID = useId();
  const cleanup = migration.cleanup;
  const activeCleanup = isActiveLegacyCleanup(cleanup) ? cleanup : undefined;
  const retainedCleanup = activeCleanup ??
    (migration.state === "checkout_changed" && cleanup?.candidate !== undefined ? cleanup : undefined);
  const status = activeCleanup !== undefined && migration.state === "cleanup"
    ? cleanupStatusSummary(activeCleanup, migration.target_branch)
    : migrationStatusSummary(migration, baselineFailed);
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
    candidate !== undefined;
  const showUnavailableApproval = activeCleanup !== undefined &&
    migration.state === "cleanup" &&
    activeCleanup.state === "ready_for_approval" &&
    activeCleanup.approval.type === "unavailable";
  const showCleanupResume = activeCleanup !== undefined &&
    migration.state === "cleanup" &&
    activeCleanup.worker_action !== "none";
  const showCleanupDiscard = activeCleanup !== undefined && canDiscardLegacyCleanup(activeCleanup);
  const canOpenCleanupDiff = retainedCleanup !== undefined &&
    candidate !== undefined &&
    candidate.module_check.state !== "running";
  const showCleanupChoice = migration.state === "cleanup" && activeCleanup === undefined;
  const showCheckoutMoved = migration.state === "checkout_changed";
  const retiredCount = candidate?.retired_files.length ?? 0;
  const partitionedRetired = candidate === undefined ? null : partitionRetiredFiles(candidate.retired_files);
  const openRetiredSource = (path: string) => {
    if (retainedCleanup === undefined || candidate === undefined) return;
    onOpenCleanupSource({ cleanup_id: retainedCleanup.cleanup_id, candidate_commit: candidate.commit, path },
      retainedCleanup.base_commit);
  };
  const confirmKey = activeCleanup === undefined ? null : cleanupConfirmationKey(activeCleanup);
  const needsConfirmation = candidate !== undefined && requiresDeliberateCleanupConfirmation(candidate);
  const confirmed = confirmKey !== null && confirmedKey === confirmKey;

  const showTopResume = !canApproveCleanup && showCleanupResume;
  const showTopDiscard = !canApproveCleanup && showCleanupDiscard;
  const showMigrationLink = migration.migration_change_id !== undefined &&
    (migration.state === "designing" || migration.state === "waiting_for_architect");
  const showFeatureLink = !inFeatureBrief && (migration.state === "ready" || migration.state === "restart" ||
    migration.state === "unowned_files" || serviceCheck !== undefined);
  const showServiceAction = !inFeatureBrief && serviceCheck?.onRetry !== undefined &&
    (serviceCheck.action === "retry_service_imports" || serviceCheck.action === "prepare_service_imports");
  const showRetryButton = !inFeatureBrief && migration.state === "retry_architect" && onRetryArchitect !== undefined;
  const showTopActions = showCleanupChoice || showTopResume || canOpenCleanupDiff ||
    showTopDiscard || showMigrationLink || showFeatureLink || showServiceAction || showRetryButton;

  const storySummary = candidate === undefined ? null : cleanupStoryCheckSummary(candidate);
  const storyRunID = candidate?.story_run_id;

  return (
    <section
      className="repair-card"
      data-placement={placement === "below" ? "below" : undefined}
      data-state={activeCleanup !== undefined && migration.state === "cleanup" ? activeCleanup.state : migration.state}
      aria-labelledby={headingID}
    >
      <header className="adoption-head">
        <div className="adoption-title">
          <h2 id={headingID}>
            {activeCleanup !== undefined && migration.state === "cleanup"
              ? "Legacy cleanup"
              : "Migrate to Golden Path first"}
          </h2>
          <div className="adoption-meta">
            <span>Branch <code>{migration.target_branch}</code></span>
            {startShort === undefined ? null : <span>Starting <code>{startShort}</code></span>}
            {migrationShort === undefined ? null : <span>Migration <code>{migrationShort}</code></span>}
            {featureShort === undefined ? null : <span>Ready at <code>{featureShort}</code></span>}
            {candidateShort === undefined ? null : <span>Cleanup commit <code>{candidateShort}</code></span>}
            {retiredCount > 0 ? (
              <span>{retiredCount === 1 ? "1 retired file" : `${retiredCount} retired files`}</span>
            ) : null}
          </div>
        </div>
        <Badge variant={serviceCheck?.variant ?? status.badgeVariant}>{serviceCheck?.label ?? status.badgeLabel}</Badge>
      </header>

      <p className="repair-copy">{serviceCheck?.summary ?? status.detail}</p>

      {serviceCheck?.failure === undefined ? null : (
        <p className="workspace-error" role="alert">{serviceCheck.failure}</p>
      )}

      {serviceCheck?.notice !== undefined && (showServiceAction || serviceCheck.action === "checking_service_imports") ? (
        <p className="repair-copy" id={serviceNoticeID}>{serviceCheck.notice}</p>
      ) : null}

      {serviceCheck?.retryError !== undefined && serviceCheck.retryError !== null ? (
        <p className="workspace-error" role="alert">{serviceCheck.retryError}</p>
      ) : null}

      {showCheckoutMoved ? (
        <Alert variant="warning">
          <div className="repair-alert-row">
            <span>
              Continue this migration on branch <code>{migration.target_branch}</code> at commit{" "}
              <code title={migration.checkout_commit}>{shortCommit(migration.checkout_commit)}</code>.
            </span>
            <Button variant="secondary" disabled={busy} onClick={onRefresh}>
              Check again
            </Button>
          </div>
        </Alert>
      ) : null}

      {showUnavailableApproval && activeCleanup.approval.type === "unavailable" ? (
        <Alert variant="warning">
          <div className="repair-alert-row">
            <span>{activeCleanup.approval.value.reason}</span>
            <Button variant="secondary" disabled={busy} onClick={onRefresh}>
              Check again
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

      {showTopActions ? (
        <div className="adoption-actions">
          {showMigrationLink && migration.migration_change_id !== undefined ? (
            <WorkspaceLink
              variant="accent"
              address={{ kind: "change", id: migration.migration_change_id }}
              onNavigate={onNavigate}
            >
              Open migration
            </WorkspaceLink>
          ) : null}
          {showServiceAction && serviceCheck?.onRetry !== undefined ? (
            <Button
              variant="primary"
              aria-describedby={serviceCheck.notice === undefined ? undefined : serviceNoticeID}
              disabled={busy || serviceCheck.starting === true}
              onClick={serviceCheck.onRetry}
            >
              {serviceCheck.starting === true
                ? "Starting…"
                : serviceCheck.action === "retry_service_imports"
                  ? "Retry boundary check"
                  : "Check service boundaries"}
            </Button>
          ) : null}
          {showFeatureLink ? (
            <WorkspaceLink
              variant={showServiceAction ? undefined : "accent"}
              address={{ kind: "change", id: migration.feature_change_id }}
              onNavigate={onNavigate}
            >
              {!showServiceAction && serviceCheck?.action === "retry_service_imports"
                ? "Open saved request to retry"
                : "Open saved request"}
            </WorkspaceLink>
          ) : null}
          {showRetryButton ? (
            <Button
              variant="primary"
              disabled={busy}
              onClick={() => onRetryArchitect(migration.feature_change_id)}
            >
              Send to Architect
            </Button>
          ) : null}
          {showCleanupChoice ? (
            <>
              <Button
                variant="primary"
                disabled={busy}
                onClick={() => onStartCleanup(migration.feature_change_id)}
              >
                {pending === "start" ? "Starting cleanup…" : "Clean up legacy code"}
              </Button>
              <Button
                variant="secondary"
                disabled={busy}
                onClick={() => onSkipCleanup(migration.feature_change_id)}
              >
                {pending === "skip" ? "Keeping legacy code…" : "Keep legacy code"}
              </Button>
            </>
          ) : null}
          {showTopResume && activeCleanup !== undefined ? (
            <Button
              variant="secondary"
              disabled={busy}
              onClick={() => onStartCleanup(migration.feature_change_id)}
            >
              {pending === "start"
                ? "Starting…"
                : activeCleanup.worker_action === "retry"
                  ? "Retry cleanup"
                  : "Resume cleanup"}
            </Button>
          ) : null}
          {canOpenCleanupDiff && retainedCleanup !== undefined ? (
            <Button
              variant="secondary"
              disabled={disabled}
              onClick={() => onOpenCleanupDiff(retainedCleanup.cleanup_id)}
            >
              View diff
            </Button>
          ) : null}
          {showTopDiscard && activeCleanup !== undefined ? (
            <Button
              variant="ghost"
              disabled={busy}
              onClick={() => onDiscardCleanup(activeCleanup.cleanup_id)}
            >
              {pending === "discard" ? "Discarding…" : "Discard cleanup"}
            </Button>
          ) : null}
        </div>
      ) : null}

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

          {partitionedRetired !== null && partitionedRetired.tests.length > 0 ? (
            <div className="repair-file-group" data-tone="warning">
              <h3>Retired tests and fixtures</h3>
              <p className="repair-copy">
                This cleanup removes pre-migration tests or fixtures. Review the diff and migration Story verification report before approving.
              </p>
              <RetiredFileList paths={partitionedRetired.tests} disabled={busy} onOpen={openRetiredSource} />
            </div>
          ) : null}

          {partitionedRetired !== null && partitionedRetired.repoFiles.length > 0 ? (
            <div className="repair-file-group" data-tone="warning">
              <h3>Retired workflows and docs</h3>
              <p className="repair-copy">
                This cleanup removes repository workflows or README files. Review the diff to confirm they only cover retired legacy code.
              </p>
              <RetiredFileList paths={partitionedRetired.repoFiles} disabled={busy} onOpen={openRetiredSource} />
            </div>
          ) : null}

          {partitionedRetired !== null && partitionedRetired.other.length > 0 ? (
            <div className="repair-file-group" data-tone="note">
              <h3>Retired legacy files</h3>
              <p className="repair-copy">
                Only pre-migration files outside protected Golden Path paths can be removed. Review the list and diff before approving.
              </p>
              <RetiredFileList paths={partitionedRetired.other} disabled={busy} onOpen={openRetiredSource} />
            </div>
          ) : null}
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

      {canApproveCleanup && error !== null ? (
        <p className="workspace-error" role="alert">{error}</p>
      ) : null}

      {canApproveCleanup && activeCleanup !== undefined ? (
        <div className="adoption-actions">
          <Button
            variant="primary"
            disabled={busy || (needsConfirmation && !confirmed)}
            onClick={() => onApproveCleanup(activeCleanup.cleanup_id, candidate.commit)}
          >
            {pending === "approve" ? "Applying cleanup…" : "Approve and apply cleanup"}
          </Button>
          {showCleanupDiscard ? (
            <Button
              variant="ghost"
              disabled={busy}
              onClick={() => onDiscardCleanup(activeCleanup.cleanup_id)}
            >
              {pending === "discard" ? "Discarding…" : "Discard cleanup"}
            </Button>
          ) : null}
        </div>
      ) : null}
    </section>
  );
}

// RetiredFileList lets the owner open each deleted path at its migration version.
function RetiredFileList({ paths, disabled, onOpen }: {
  paths: readonly string[];
  disabled: boolean;
  onOpen: (path: string) => void;
}) {
  return (
    <ul className="repair-file-list">
      {paths.map((path) => (
        <li key={path} className="repair-file-row">
          <LinkButton variant="text" aria-label={`Open ${path}`} disabled={disabled} onClick={() => onOpen(path)}>
            <code>{path}</code>
          </LinkButton>
          <Badge variant="destructive">Deleted</Badge>
        </li>
      ))}
    </ul>
  );
}

export interface CleanupStoryReportDialogProps {
  report: CleanupStoryReportState;
  onClose: () => void;
}

// CleanupStoryReportDialog displays the accepted migration Story verification
// run returned by get_verification for one legacy cleanup candidate.
export function CleanupStoryReportDialog({ report, onClose }: CleanupStoryReportDialogProps) {
  const run = report.run;
  const candidateShort = shortCommit(run?.candidate_commit);
  const suiteShort = shortCommit(run?.suite_commit);

  return (
    <ModalDialog
      id="workspace-cleanup-story-report"
      open={report.open}
      title="Migration Story verification"
      variant="sheet"
      onClose={onClose}
    >
      {report.loading ? (
        <p role="status">Loading verification report…</p>
      ) : report.error !== null ? (
        <p className="workspace-error" role="alert">{report.error}</p>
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
                  run.state.value.report.passed
                    ? "passed"
                    : run.state.value.report.counts.failed > 0
                      ? "failed"
                      : "incomplete"
                }
              >
                <div className="repair-check-head">
                  <h3>
                    {run.state.value.report.passed
                      ? "All Story scenarios passed"
                      : run.state.value.report.counts.failed > 0
                        ? "Story verification failed"
                        : "Story verification did not pass"}
                  </h3>
                  <Badge
                    variant={
                      run.state.value.report.passed
                        ? "success"
                        : run.state.value.report.counts.failed > 0
                          ? "destructive"
                          : "outline"
                    }
                  >
                    {run.state.value.report.passed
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
