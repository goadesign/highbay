// Isolated baseline test repair status, candidate review evidence, owner
// approval gate, and paged candidate diff sheet for Discover.
import React, { useId } from "react";
import { filePathGroups } from "../../domain/file-paths";
import { Alert, Badge, Button, Checkbox, LinkButton, ModalDialog } from "../../ui";
import type { GetTestRepairFileRequest, RepairCheck, RepairFileChange, TestRepair } from "../../types";
import { shortCommit, type AdoptionBadgeVariant } from "../../domain/adoption";
import { SavedPatch } from "./saved-patch";
import {
  canDiscardTestRepair, partitionRepairFiles,
  repairCheckSummary, repairConfirmationKey, repairConfirmationLabel,
  repairFileChangeLabel, repairStatusSummary, requiresDeliberateRepairConfirmation,
  type RepairDiffState,
} from "../../domain/test-repair";

export interface RepairAttentionTerminal {
  detail: string;
  onOpen: () => void;
}

export interface TestRepairPanelProps {
  repair: TestRepair;
  underway?: boolean;
  disabled: boolean;
  pending: "start" | "approve" | "discard" | null;
  error: string | null;
  confirmedKey: string | null;
  placement?: "above" | "below";
  attentionTerminal?: RepairAttentionTerminal;
  onResume: (baseCommit: string) => void;
  onApprove: (repairID: string, candidateCommit: string) => void;
  onDiscard: (repairID: string) => void;
  onConfirmChange: (key: string, checked: boolean) => void;
  onOpenDiff: (repairID: string) => void;
  onOpenFile: (selected: GetTestRepairFileRequest) => void;
  onOpenOutput: (opID: string, title: string) => void;
  onOpenBaselineOutput: (opID: string, title: string) => void;
  onRefresh: () => void;
}

function fileChangeBadgeVariant(change: RepairFileChange["change"]): AdoptionBadgeVariant {
  switch (change) {
    case "added":
      return "success";
    case "modified":
      return "warning";
    case "deleted":
      return "destructive";
  }
}

// RepairFileList shows a shared directory once while each button names its exact path.
function RepairFileList({ files, disabled, onOpen }: {
  files: readonly RepairFileChange[];
  disabled: boolean;
  onOpen: (path: string) => void;
}) {
  const byDirectory = filePathGroups(files, (file) => file.path);
  return (
    <ul className="repair-file-list">
      {Array.from(byDirectory).flatMap(([directory, siblings]) => {
        const grouped = directory !== "" && siblings.length > 1;
        return [
          grouped ? (
            <li key={`directory:${directory}`} className="repair-file-directory" aria-hidden="true">
              <code>{directory}</code>
            </li>
          ) : null,
          ...siblings.map((file) => (
            <li key={`file:${file.path}`} className="repair-file-row">
              <LinkButton variant="text" disabled={disabled} aria-label={`Open ${file.path}`} onClick={() => onOpen(file.path)}>
                <code>{grouped ? file.path.slice(directory.length) : file.path}</code>
              </LinkButton>
              <Badge variant={fileChangeBadgeVariant(file.change)}>{repairFileChangeLabel(file.change)}</Badge>
            </li>
          )),
        ];
      })}
    </ul>
  );
}

export function RepairCheckCard({
  heading,
  kind,
  check,
  commit,
  outputButtonLabel,
  outputTitle,
  disabled,
  onOpenOutput,
}: {
  heading: string;
  kind: "candidate" | "original";
  check: RepairCheck;
  commit: string;
  outputButtonLabel: string;
  outputTitle: string;
  disabled: boolean;
  onOpenOutput: (opID: string, title: string) => void;
}) {
  const summary = repairCheckSummary(check, kind, commit);
  const canViewOutput = check.state !== "running" && check.op_id !== "";
  return (
    <div className="repair-check" data-kind={kind} data-state={check.state}>
      <div className="repair-check-head">
        <h3>{heading}</h3>
        <Badge variant={summary.badgeVariant}>{summary.badgeLabel}</Badge>
      </div>
      <p className="repair-copy">{summary.detail}</p>
      {check.build_failed_packages.length > 0 ? (
        <>
          {check.state === "build_failed" ? null : <p className="repair-copy"><strong>Build failures</strong></p>}
          <ul className="repair-failure-list" aria-label="Packages that could not build">
            {check.build_failed_packages.map((pkg) => <li key={pkg}><code>{pkg}</code></li>)}
          </ul>
        </>
      ) : null}
      {check.failed_packages.length > 0 ? (
        <>
          {check.state === "failed" ? null : <p className="repair-copy"><strong>Test failures</strong></p>}
          <ul className="repair-failure-list" aria-label="Packages with failing tests">
            {check.failed_packages.map((entry) => (
              <li key={entry.package}>
                <code>{entry.package}</code>
                {entry.failed_tests.length > 0 ? `: ${entry.failed_tests.join(", ")}` : null}
              </li>
            ))}
          </ul>
        </>
      ) : null}
      {canViewOutput ? (
        <div className="repair-check-actions">
          <LinkButton
            variant="text"
            disabled={disabled}
            onClick={() => onOpenOutput(check.op_id, outputTitle)}
          >
            {outputButtonLabel}
          </LinkButton>
        </div>
      ) : null}
    </div>
  );
}

// TestRepairPanel displays the live progress, changed-file breakdown, dual test
// verdicts, and server-gated owner approval controls for one baseline repair.
export function TestRepairPanel({
  repair,
  underway = false,
  disabled,
  pending,
  error,
  confirmedKey,
  placement = "above",
  attentionTerminal,
  onResume,
  onApprove,
  onDiscard,
  onConfirmChange,
  onOpenDiff,
  onOpenFile,
  onOpenOutput,
  onOpenBaselineOutput,
  onRefresh,
}: TestRepairPanelProps) {
  const headingID = useId();
  const confirmID = useId();
  const status = repairStatusSummary(repair);
  const dependencyUpdate = repair.reason.type === "dependency_floor";
  const startingCheck = repair.reason.type === "failed_baseline" ? repair.reason.value : undefined;
  const underwayCheck = underway ? startingCheck : undefined;
  const baseShort = shortCommit(repair.base_commit);
  const candidate = repair.candidate;
  const candidateShort = shortCommit(candidate?.commit);
  const partitioned = candidate === undefined ? null : partitionRepairFiles(candidate.changed_files);
  const hasModifiedOrDeletedTests = partitioned !== null &&
    partitioned.tests.some((file) => file.change !== "added");
  const confirmKey = repairConfirmationKey(repair);
  const needsConfirmation = candidate !== undefined && requiresDeliberateRepairConfirmation(candidate);
  const confirmed = confirmKey !== null && confirmedKey === confirmKey;
  const canApproveNow = repair.state === "ready_for_approval" &&
    repair.approval.type === "available" &&
    candidate !== undefined;
  const showUnavailableReason = repair.state === "ready_for_approval" &&
    repair.approval.type === "unavailable";
  const showResume = repair.worker_action !== "none";
  const showDiscard = canDiscardTestRepair(repair);
  const busy = disabled || pending !== null;
  // A dependency update starts one check for design, generation, and tests.
  // The server publishes the design and test results together.
  const checkingCandidate = candidate?.candidate_check.state === "running";
  const canOpenDiff = candidate !== undefined && !checkingCandidate &&
    candidate.design_check?.state !== "failed";
  const showTopResume = !canApproveNow && showResume;
  const showTopDiscard = !canApproveNow && showDiscard;
  const showTopActions = startingCheck !== undefined || showTopResume || canOpenDiff || showTopDiscard;
  const totalChangedFiles = candidate?.changed_files.length ?? 0;
  const openFile = (path: string) => {
    if (candidate !== undefined) {
      onOpenFile({ repair_id: repair.repair_id, candidate_commit: candidate.commit, path });
    }
  };

  return (
    <section
      className="repair-card"
      data-placement={placement === "below" ? "below" : undefined}
      data-state={repair.state}
      aria-labelledby={headingID}
    >
      {underwayCheck === undefined ? (
        <header className="adoption-head">
          <div className="adoption-title">
            <h2 id={headingID}>{dependencyUpdate ? "Dependency update" : "Baseline test repair"}</h2>
            <div className="adoption-meta">
              <span>Branch <code>{repair.target_branch}</code></span>
              {baseShort === undefined ? null : <span>Base <code>{baseShort}</code></span>}
              {candidateShort === undefined ? null : <span>Candidate <code>{candidateShort}</code></span>}
              {totalChangedFiles > 0 ? (
                <span>{totalChangedFiles === 1 ? "1 changed file" : `${totalChangedFiles} changed files`}</span>
              ) : null}
            </div>
          </div>
          <Badge variant={status.badgeVariant}>{status.badgeLabel}</Badge>
        </header>
      ) : (
        <h2 id={headingID}>{underwayCheck.module_path === "." ? "Failing baseline tests"
          : <>Failing tests in <code>{underwayCheck.module_path}</code></>}</h2>
      )}

      {underwayCheck === undefined ? <p className="repair-copy">{status.detail}</p> : (
        <p className="repair-copy">Highbay works in a separate copy. Changes reach <code>{repair.target_branch}</code> only if you approve the fix.</p>
      )}

      {showUnavailableReason && repair.approval.type === "unavailable" ? (
        <Alert variant="warning">
          <div className="repair-alert-row">
            <span>{repair.approval.value.reason}</span>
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
              Open Test repair terminal
            </Button>
          </div>
        </Alert>
      )}

      {showTopActions ? (
        <div className="adoption-actions">
          {startingCheck === undefined ? null : (
            <Button variant="secondary" disabled={disabled}
              onClick={() => onOpenBaselineOutput(startingCheck.op_id, underway ? "Baseline test output" : "Starting test output")}>
              {underway ? "View test output" : "View starting test output"}
            </Button>
          )}
          {showTopResume ? (
            <Button
              variant="secondary"
              disabled={busy}
              onClick={() => onResume(repair.base_commit)}
            >
              {pending === "start"
                ? "Starting…"
                : repair.worker_action === "retry"
                  ? "Retry repair"
                  : "Resume repair"}
            </Button>
          ) : null}
          {canOpenDiff ? (
            <Button
              variant="secondary"
              disabled={disabled}
              onClick={() => onOpenDiff(repair.repair_id)}
            >
              View diff
            </Button>
          ) : null}
          {showTopDiscard ? (
            <Button
              variant="secondary"
              disabled={busy}
              onClick={() => onDiscard(repair.repair_id)}
            >
              {pending === "discard" ? "Discarding…" : "Discard repair"}
            </Button>
          ) : null}
        </div>
      ) : null}

      {!canApproveNow && error !== null ? (
        <p className="workspace-error" role="alert">{error}</p>
      ) : null}

      {candidate !== undefined ? (
        <div className="repair-evidence">
          {dependencyUpdate && checkingCandidate ? null : (
            <div className="repair-checks">
              {candidate.design_check === undefined ? null : (
                <section className="repair-check">
                  <h3>Design check</h3>
                  <p>{candidate.design_check.message}</p>
                  {candidate.design_check.example_locations.length === 0 ? null : (
                    <ul>
                      {candidate.design_check.example_locations.map((item) => (
                        <li key={JSON.stringify([item.file, item.line, item.declaration])}>
                          {item.error_count === 1 ? "1 example error" : `${item.error_count} example errors`} in {item.declaration}
                          {" "}<code>{item.file}:{item.line}</code>
                        </li>
                      ))}
                    </ul>
                  )}
                </section>
              )}
              {candidate.design_check?.state === "failed" ? null : <RepairCheckCard
                heading={dependencyUpdate ? "Tests in the update" : "Tests in the fix"}
                kind="candidate"
                check={candidate.candidate_check}
                commit={candidate.commit}
                outputButtonLabel={dependencyUpdate ? "View update test output" : "View fix test output"}
                outputTitle={dependencyUpdate ? "Test output for the update" : "Test output for the fix"}
                disabled={disabled}
                onOpenOutput={onOpenOutput}
              />}
              {candidate.original_test_proof === undefined ? null : (
                <RepairCheckCard
                  heading="Original tests against the fix"
                  kind="original"
                  check={candidate.original_test_proof}
                  commit={repair.base_commit}
                  outputButtonLabel="View original test output"
                  outputTitle="Original test output"
                  disabled={disabled}
                  onOpenOutput={onOpenOutput}
                />
              )}
            </div>
          )}

          {partitioned !== null && partitioned.tests.length > 0 ? (
            <div
              className="repair-file-group"
              data-tone={hasModifiedOrDeletedTests ? "warning" : "note"}
            >
              <h3>Changed tests and fixtures</h3>
              <p className="repair-copy">
                {hasModifiedOrDeletedTests
                  ? "This fix changed or removed existing tests or fixtures. Review the diff and original test results before approving."
                  : "This fix added new tests or fixtures without modifying existing ones."}
              </p>
              <RepairFileList files={partitioned.tests} disabled={busy} onOpen={openFile} />
            </div>
          ) : null}

          {partitioned !== null && partitioned.manifests.length > 0 ? (
            <div className="repair-file-group" data-tone="note">
              <h3>Module dependencies changed</h3>
              <p className="repair-copy">
                This fix also changed the project's dependency list. Look at the change to make sure the new dependencies are expected.
              </p>
              <RepairFileList files={partitioned.manifests} disabled={busy} onOpen={openFile} />
            </div>
          ) : null}

          {partitioned !== null && partitioned.production.length > 0 ? (
            <div className="repair-file-group">
              <h3>Changed production files</h3>
              <RepairFileList files={partitioned.production} disabled={busy} onOpen={openFile} />
            </div>
          ) : null}
        </div>
      ) : null}

      {canApproveNow && needsConfirmation && confirmKey !== null ? (
        <label className="repair-confirm" htmlFor={confirmID}>
          <Checkbox
            id={confirmID}
            checked={confirmed}
            disabled={busy}
            onChange={(event) => onConfirmChange(confirmKey, event.currentTarget.checked)}
          />
          <span>{repairConfirmationLabel(candidate)}</span>
        </label>
      ) : null}

      {canApproveNow && error !== null ? (
        <p className="workspace-error" role="alert">{error}</p>
      ) : null}

      {canApproveNow ? (
        <div className="adoption-actions">
          <Button
            variant="primary"
            disabled={busy || (needsConfirmation && !confirmed)}
            onClick={() => onApprove(repair.repair_id, candidate.commit)}
          >
            {pending === "approve" ? "Merging fix…" : "Approve and merge fix"}
          </Button>
          {showDiscard ? (
            <Button
              variant="secondary"
              disabled={busy}
              onClick={() => onDiscard(repair.repair_id)}
            >
              {pending === "discard" ? "Discarding…" : "Discard repair"}
            </Button>
          ) : null}
        </div>
      ) : null}
    </section>
  );
}

export interface RepairDiffDialogProps {
  diff: RepairDiffState;
  latestCandidateCommit: string | undefined;
  disabled: boolean;
  onClose: () => void;
  onLoadMore: () => void;
  onReload: () => void;
}

// RepairDiffDialog displays pages from one saved check and asks the owner to
// reload when that comparison becomes stale.
export function RepairDiffDialog({
  diff,
  latestCandidateCommit,
  disabled,
  onClose,
  onLoadMore,
  onReload,
}: RepairDiffDialogProps) {
  const commitShort = shortCommit(diff.candidateCommit ?? undefined);
  const candidateMoved = latestCandidateCommit !== undefined &&
    diff.candidateCommit !== null &&
    latestCandidateCommit !== diff.candidateCommit;
  const stale = diff.staleCandidate || candidateMoved;

  const title = diff.kind === "cleanup" ? "Changes in the cleanup" : "Changes in the fix";

  return (
    <ModalDialog
      id="workspace-repair-diff"
      open={diff.open}
      title={title}
      variant="sheet"
      onClose={onClose}
    >
      {stale || commitShort === undefined ? null : (
        <p className="adoption-output-meta">
          {diff.kind === "cleanup" ? "Cleanup commit" : "Checked repair"} <code title={diff.candidateCommit ?? undefined}>{commitShort}</code>
        </p>
      )}
      {stale ? (
        <Alert variant="warning">
          <div className="repair-alert-row">
            <span>This saved diff is out of date. Reload to review the current diff.</span>
            <Button variant="secondary" disabled={disabled || diff.loading} onClick={onReload}>
              Reload current diff
            </Button>
          </div>
        </Alert>
      ) : null}
      {diff.error !== null && !stale ? (
        <p className="workspace-error" role="alert">{diff.error}</p>
      ) : null}
      {stale ? null : diff.loading && diff.text === "" ? (
        <p role="status">Loading the changes…</p>
      ) : diff.text !== "" ? (
        <SavedPatch key={`${diff.kind}:${diff.subjectID}:${diff.candidateCommit}`} title={title}
          text={diff.text} complete={diff.nextCursor === undefined} />
      ) : diff.error === null ? (
        <p className="adoption-baseline-copy">This commit changes no files.</p>
      ) : null}
      {!stale && diff.nextCursor !== undefined ? (
        <div className="adoption-actions">
          <Button variant="secondary" disabled={disabled || diff.loading} onClick={onLoadMore}>
            {diff.loading ? "Loading…" : "Load more diff"}
          </Button>
        </div>
      ) : null}
    </ModalDialog>
  );
}
