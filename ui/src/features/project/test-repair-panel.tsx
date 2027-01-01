// Isolated baseline test repair status, candidate review evidence, owner
// approval gate, and paged candidate diff sheet for Discover.
import React, { useId, useLayoutEffect, useMemo, useRef } from "react";
import {
  Alert, Badge, Button, Checkbox, LinkButton, ModalDialog, TechnicalDetails, WorkspaceWriteButton, useFocusOnRemoval, type ActionAvailability,
} from "../../ui";
import type { RepairCheck, TestRepair } from "../../types";
import { shortCommit, type CheckDetails, type OpenCheckOutput } from "../../domain/adoption";
import { SavedPatch } from "./saved-patch";
import { CheckedFileSourceContent } from "./checked-file-source";
import { RunningCheckBadge, RunningCheckLastFinished, RunningCheckNotice } from "./running-check-status";
import { displayFilePath } from "../../domain/file-paths";
import {
  canDiscardTestRepair, isRunningOriginalTestProof, partitionRepairFiles,
  repairCheckSummary, repairConfirmationKey, repairConfirmationLabel, repairStartingBaseline,
  repairStatusSummary, requiresDeliberateRepairConfirmation, sharedOriginalTestProof,
  type RepairCheckKind, type RepairDiffState, type ReviewDiffProblem,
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
  warning?: string;
  confirmedKey: string | null;
  diffProblem?: ReviewDiffProblem;
  diffOpen?: boolean;
  placement?: "above" | "below";
  attentionTerminal?: RepairAttentionTerminal;
  onResume: (baseCommit: string) => void;
  onApprove: (repairID: string, candidateCommit: string, checkOpID: string) => void;
  onDiscard: (repairID: string) => void;
  onConfirmChange: (key: string, checked: boolean) => void;
  onReviewFiles: (repairID: string, opener: HTMLElement) => void;
  onRestoreDiff: (repairID: string, candidateCommit: string, checkOpID: string) => void;
  onReadRestoredDiff: (repairID: string, candidateCommit: string, checkOpID: string) => void;
  onOpenOutput: OpenCheckOutput;
  onOpenBaselineOutput: OpenCheckOutput;
  onRefresh: () => void;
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
  kind: RepairCheckKind;
  check: RepairCheck;
  commit: string;
  outputButtonLabel: string;
  outputTitle: string;
  disabled: boolean;
  onOpenOutput: OpenCheckOutput;
}) {
  const summary = repairCheckSummary(check, kind, commit);
  const canViewOutput = check.state !== "running" && check.op_id !== "";
  const details: CheckDetails | undefined = kind !== "shared" && (check.state === "setup_failed" || check.state === "interrupted")
    ? { title: summary.badgeLabel, summary: { kind: "guidance", text: summary.detail }, diagnostic: check.message }
    : undefined;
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
            onClick={(event) => onOpenOutput(check.op_id, outputTitle, event.currentTarget, details)}
          >
            {details === undefined ? outputButtonLabel : "View check details"}
          </LinkButton>
        </div>
      ) : null}
    </div>
  );
}

// TestRepairPanel displays the live progress, changed files, test evidence,
// and server-gated owner approval controls for one baseline repair.
export function TestRepairPanel({
  repair,
  underway = false,
  disabled,
  pending,
  error,
  warning,
  confirmedKey,
  diffProblem,
  diffOpen = false,
  placement = "above",
  attentionTerminal,
  onResume,
  onApprove,
  onDiscard,
  onConfirmChange,
  onReviewFiles,
  onRestoreDiff,
  onReadRestoredDiff,
  onOpenOutput,
  onOpenBaselineOutput,
  onRefresh,
}: TestRepairPanelProps) {
  const headingID = useId();
  const checkNoticeID = useId();
  const headingRef = useRef<HTMLHeadingElement>(null);
  const recoverFocus = useFocusOnRemoval(headingRef);
  const confirmID = useId();
  const dependencyUpdate = repair.reason.type === "dependency_floor";
  const workName = dependencyUpdate ? "update" : "repair";
  const mergeName = dependencyUpdate ? "update" : "fix";
  const startingCheck = repairStartingBaseline(repair);
  const underwayCheck = underway ? startingCheck : undefined;
  const baseShort = shortCommit(repair.base_commit);
  const candidate = repair.candidate;
  const running = repair.running_check;
  const checkingOriginal = isRunningOriginalTestProof(repair);
  const sharedProof = sharedOriginalTestProof(candidate);
  const candidateShort = shortCommit(candidate?.commit);
  const partitioned = candidate === undefined ? null : partitionRepairFiles(candidate.changed_files);
  const hasModifiedOrDeletedTests = partitioned !== null &&
    partitioned.tests.some((file) => file.change !== "added");
  const confirmKey = repairConfirmationKey(repair);
  const needsConfirmation = candidate !== undefined && requiresDeliberateRepairConfirmation(candidate);
  const confirmed = confirmKey !== null && confirmedKey === confirmKey;
  const canApproveNow = repair.state === "ready_for_approval" &&
    repair.approval.type === "available" &&
    candidate !== undefined && diffProblem === undefined;
  const approvalError = error ?? (pending === null ? repair.message : undefined);
  const status = repairStatusSummary(repair, canApproveNow);
  const showUnavailableReason = repair.state === "ready_for_approval" &&
    repair.approval.type === "unavailable";
  const approvalReasonVisible = repair.state === "ready_for_approval" &&
    (diffProblem !== undefined || showUnavailableReason);
  const showResume = repair.worker_action !== "none";
  const showDiscard = canDiscardTestRepair(repair);
  const busy = disabled || pending !== null;
  // A dependency update evaluates the design before running the tests.
  // The server publishes the design and test results together.
  const checkingCandidate = candidate?.candidate_check.state === "running";
  const showTopResume = !canApproveNow && showResume;
  const showTopDiscard = !canApproveNow && showDiscard;
  const totalChangedFiles = candidate?.changed_files.length ?? 0;
  const canReviewFiles = totalChangedFiles > 0 && repair.state !== "discarding" && repair.state !== "discarded";
  const showTopActions = startingCheck !== undefined || showTopResume || canReviewFiles || showTopDiscard;

  return (
    <section
      className="repair-card"
      data-placement={placement === "below" ? "below" : undefined}
      data-state={repair.state}
      data-checked-review={"repair-" + repair.repair_id}
      aria-labelledby={headingID}
    >
      {underwayCheck === undefined ? (
        <header className="adoption-head">
          <div className="adoption-title">
            <h2 id={headingID} ref={headingRef} tabIndex={-1}>{dependencyUpdate ? "Dependency update" : "Baseline test repair"}</h2>
            <div className="adoption-meta">
              <span>Branch <code>{repair.target_branch}</code></span>
              {baseShort === undefined ? null : <span>Base <code>{baseShort}</code></span>}
              {candidateShort === undefined ? null : (
                <span>{dependencyUpdate ? "Update commit" : "Repair commit"} <code>{candidateShort}</code></span>
              )}
              {totalChangedFiles > 0 ? (
                <span>{totalChangedFiles === 1 ? "1 changed file" : `${totalChangedFiles} changed files`}</span>
              ) : null}
            </div>
          </div>
          {approvalReasonVisible ? null : running === undefined
            ? <Badge variant={status.badgeVariant}>{status.badgeLabel}</Badge>
            : <RunningCheckBadge running={running} />}
        </header>
      ) : (
        <h2 id={headingID} ref={headingRef} tabIndex={-1}>{underwayCheck.module_path === "." ? "Failing baseline tests"
          : <>Failing tests in <code>{underwayCheck.module_path}</code></>}</h2>
      )}

      {underwayCheck === undefined ? approvalReasonVisible || running !== undefined ? null : <p className="repair-copy">{status.detail}</p> : (
        <p className="repair-copy">Highbay works in a separate copy. Changes reach <code>{repair.target_branch}</code> only if you approve the fix.</p>
      )}
      {running === undefined ? null : <RunningCheckNotice running={running} id={checkNoticeID}
        label={checkingOriginal ? `Original tests against the ${mergeName}.` : undefined} />}

      {diffProblem !== undefined && candidate !== undefined ? (
        <ReviewDiffNotice ref={recoverFocus} problem={diffProblem} availability={busy ? "unavailable" : "available"} hideBehindDiff={diffOpen} canReviewFiles={canReviewFiles}
          onRestore={() => onRestoreDiff(repair.repair_id, candidate.commit, candidate.candidate_check.op_id)}
          onRead={() => onReadRestoredDiff(repair.repair_id, candidate.commit, candidate.candidate_check.op_id)}
          onRefresh={() => {
            headingRef.current?.focus({ preventScroll: true });
            onRefresh();
          }} />
      ) : !diffOpen && showUnavailableReason && repair.approval.type === "unavailable" ? (
        <Alert variant="warning">
          <div className="repair-alert-row">
            <span>{repair.approval.value.reason}</span>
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
              {dependencyUpdate ? "Open dependency update terminal" : "Open Test repair terminal"}
            </Button>
          </div>
        </Alert>
      )}

      {showTopActions ? (
        <div className="adoption-actions">
          {startingCheck === undefined ? null : (
            <Button variant="secondary" disabled={disabled}
              onClick={(event) => onOpenBaselineOutput(startingCheck.op_id,
                underway ? "Baseline tests failed" : "Original baseline failed", event.currentTarget)}>
              {underway ? "View test results" : "View starting test results"}
            </Button>
          )}
          {showTopResume ? (
            <WorkspaceWriteButton
              variant="secondary"
              disabled={busy}
              onClick={() => onResume(repair.base_commit)}
            >
              {pending === "start"
                ? "Starting…"
                : repair.worker_action === "retry"
                  ? `Retry ${workName}`
                  : `Resume ${workName}`}
            </WorkspaceWriteButton>
          ) : null}
          {canReviewFiles ? (
            <Button
              variant="secondary"
              disabled={disabled}
              data-checked-diff-action
              onClick={(event) => onReviewFiles(repair.repair_id, event.currentTarget)}
            >
              Review files
            </Button>
          ) : null}
          {showTopDiscard ? (
            <WorkspaceWriteButton
              variant="secondary"
              disabled={busy}
              onClick={() => onDiscard(repair.repair_id)}
            >
              {pending === "discard" ? "Discarding…" : `Discard ${workName}`}
            </WorkspaceWriteButton>
          ) : null}
        </div>
      ) : null}

      {warning === undefined ? null : <Alert variant="warning" role="status">{warning}</Alert>}
      {!canApproveNow && error !== null ? (
        <p className="workspace-error" role="alert">{error}</p>
      ) : null}

      {candidate !== undefined ? (
        <div className="repair-evidence">
          {checkingCandidate && (dependencyUpdate || running !== undefined) ? null : (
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
                kind={sharedProof === undefined ? "candidate" : "shared"}
                check={sharedProof ?? candidate.candidate_check}
                commit={candidate.commit}
                outputButtonLabel={dependencyUpdate ? "View update test output" : "View fix test output"}
                outputTitle={dependencyUpdate ? "Test output for the update" : "Test output for the fix"}
                disabled={disabled}
                onOpenOutput={onOpenOutput}
              />}
              {candidate.original_test_proof === undefined || sharedProof !== undefined || checkingOriginal ? null : (
                <RepairCheckCard
                  heading={`Original tests against the ${mergeName}`}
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

          {partitioned !== null ? (
            <>
              {partitioned.tests.length === 0 ? null : (
                <section className="repair-file-group" data-tone={hasModifiedOrDeletedTests ? "warning" : "note"}>
                  <h3>Changed tests and fixtures ({partitioned.tests.length})</h3>
                  <p className="repair-copy">{hasModifiedOrDeletedTests
                    ? "Review the changes and original test results before approving."
                    : "The original tests and fixtures are unchanged."}</p>
                </section>
              )}
              {partitioned.manifests.length === 0 ? null : (
                <section className="repair-file-group" data-tone="note">
                  <h3>Module dependencies changed ({partitioned.manifests.length})</h3>
                  <p className="repair-copy">Check that the changed dependencies are expected.</p>
                </section>
              )}
              {partitioned.production.length === 0 ? null : (
                <section className="repair-file-group">
                  <h3>Changed production files ({partitioned.production.length})</h3>
                </section>
              )}
            </>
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

      {canApproveNow && approvalError !== undefined ? (
        <p className="workspace-error" role="alert">{approvalError}</p>
      ) : null}

      {canApproveNow ? (
        <div className="adoption-actions">
          <WorkspaceWriteButton
            variant="primary"
            disabled={busy || (needsConfirmation && !confirmed)}
            onClick={() => onApprove(repair.repair_id, candidate.commit, candidate.candidate_check.op_id)}
          >
            {pending === "approve" ? `Merging ${mergeName}…` : `Approve and merge ${mergeName}`}
          </WorkspaceWriteButton>
          <span className="repair-merge-destination">
            into <code>{repair.target_branch}</code> · {candidate.changed_files.length} changed{" "}
            {candidate.changed_files.length === 1 ? "file" : "files"}
          </span>
          {showDiscard ? (
            <WorkspaceWriteButton
              variant="secondary"
              disabled={busy}
              onClick={() => onDiscard(repair.repair_id)}
            >
              {pending === "discard" ? "Discarding…" : `Discard ${workName}`}
            </WorkspaceWriteButton>
          ) : null}
        </div>
      ) : null}
      <RunningCheckLastFinished running={running} label={checkingOriginal ? "Last finished in original tests:" : undefined} />
    </section>
  );
}

export interface RepairDiffDialogProps {
  diff: RepairDiffState;
  dependencyUpdate?: boolean;
  diffProblem?: ReviewDiffProblem;
  canReload: boolean;
  availability: ActionAvailability;
  onClose: () => void;
  onLoadMore: () => void;
  onReload: () => void;
  onRetry: () => void;
  onRestore: () => void;
  onRead: () => void;
  onRefresh: () => void;
  onOpenFile: (path: string) => void;
  onCloseFile: () => void;
}

// ReviewDiffNotice gives the exact checked review one applicable recovery action.
export function ReviewDiffNotice({ ref, problem, availability, hideBehindDiff, canReviewFiles, onRestore, onRead, onRefresh }: {
  ref: React.RefCallback<HTMLElement>;
  problem: ReviewDiffProblem;
  availability: ActionAvailability;
  // Keep the card action available as an opener until the native dialog opens.
  hideBehindDiff?: boolean;
  canReviewFiles?: boolean;
  onRestore: () => void;
  onRead: () => void;
  onRefresh: () => void;
}) {
  const { action, message } = problem;
  const restoring = action === "restoring";
  return (
    <Alert variant="warning" data-hide-behind-diff={hideBehindDiff || undefined}>
      <div className="repair-alert-row" ref={ref}>
        <span>{message}{action === "restore" && canReviewFiles ? " You can still review individual files." : null}</span>
        {action === "restore" || restoring ? (
          <WorkspaceWriteButton variant="secondary" availability={availability} busy={restoring} busyLabel="Restoring diff…"
            data-checked-diff-action onClick={onRestore}>
            Restore diff
          </WorkspaceWriteButton>
        ) : action === "read" ? (
          <Button variant="secondary" availability={availability} data-checked-diff-action onClick={onRead}>
            Check restored diff
          </Button>
        ) : action === "refresh" ? (
          <Button variant="secondary" availability={availability} onClick={onRefresh}>Refresh review</Button>
        ) : null}
      </div>
    </Alert>
  );
}

// RepairDiffDialog displays pages from one saved check and asks the owner to
// reload when that comparison becomes stale. A file opened from a heading
// replaces the patch in the same sheet; the patch stays loaded behind it, and
// Back to all changes returns to that file's heading.
export function RepairDiffDialog({
  diff,
  dependencyUpdate = false,
  diffProblem,
  canReload,
  availability,
  onClose,
  onLoadMore,
  onReload,
  onRetry,
  onRestore,
  onRead,
  onRefresh,
  onOpenFile,
  onCloseFile,
}: RepairDiffDialogProps) {
  const commitLabel = diff.kind === "cleanup" ? "Cleanup commit" : dependencyUpdate ? "Update commit" : "Repair commit";
  const commitShort = shortCommit(diff.candidateCommit ?? undefined);
  const stale = diff.staleCandidate;
  const error = diff.error;
  const source = diff.source;
  const problem = !stale && !diff.loading && error === null && diff.text === "" ? diffProblem : undefined;
  const canRetry = error?.retryable === true;
  const errorMessage = error === null ? null : <p className="workspace-error" role="alert">{error.message}</p>;
  const errorDetails = error?.details === undefined ? null : <TechnicalDetails output={error.details} />;
  const continuationFailed = !stale && source === null && error !== null && diff.nextCursor !== undefined;
  const files = useMemo(() => new Set(diff.files.map((file) => file.path)), [diff.files]);
  const bodyRef = useRef<HTMLDivElement>(null);
  const headingRef = useRef<HTMLHeadingElement>(null);
  const recoverFocus = useFocusOnRemoval(headingRef);
  const backRef = useRef<HTMLButtonElement>(null);
  const patchPlace = useRef<{ opener: Element | null; scrollTop: number } | undefined>(undefined);
  const returnReview = useRef<string | null>(null);
  const openPath = diff.source?.file.path;

  // A successful restore can replace the button that opened the sheet.
  // Remember the review across close and look up the action it now offers.
  useLayoutEffect(() => {
    if (diff.open && diff.subjectID !== null) {
      returnReview.current = diff.kind + "-" + diff.subjectID;
    }
  }, [diff.open, diff.kind, diff.subjectID]);

  function reviewReturnFocus(): HTMLElement | null {
    const review = returnReview.current;
    if (review === null) return null;
    const card = document.querySelector<HTMLElement>(`[data-checked-review="${CSS.escape(review)}"]`);
    return card?.querySelector<HTMLButtonElement>("[data-checked-diff-action]:not(:disabled)") ??
      card?.querySelector<HTMLElement>("h2") ?? null;
  }

  // The heading or listed file that opens a file has focus; the sheet records
  // it with the reader's place before the file replaces the patch, which is
  // still showing at that moment.
  const openFile = (path: string) => {
    patchPlace.current = { opener: document.activeElement, scrollTop: bodyRef.current?.scrollTop ?? 0 };
    onOpenFile(path);
  };

  // An opened file starts at its top with focus on Back; returning puts the
  // patch back at the recorded place, with focus on what opened the file. The
  // patch stays mounted behind the file, so that control and the list's
  // filter and page are unchanged.
  useLayoutEffect(() => {
    const body = bodyRef.current;
    if (openPath !== undefined) {
      if (body !== null) body.scrollTop = 0;
      backRef.current?.focus();
      return;
    }
    const place = patchPlace.current;
    patchPlace.current = undefined;
    if (place === undefined) return;
    if (body !== null) body.scrollTop = place.scrollTop;
    if (place.opener instanceof HTMLElement && place.opener.isConnected) place.opener.focus({ preventScroll: true });
  }, [openPath]);

  const title = diff.kind === "cleanup" ? "Changes in the cleanup" : dependencyUpdate ? "Changes in the update" : "Changes in the fix";
  const initialError = error !== null && !stale && source === null && diff.nextCursor === undefined;
  const canLoadMore = !stale && source === null && diff.nextCursor !== undefined && error === null;

  function focusHeadingBefore(action: () => void) {
    return () => {
      headingRef.current?.focus({ preventScroll: true });
      action();
    };
  }

  // Construct each server-backed control once so ModalDialog's reconnect strip
  // derives directly from whether any server action is actually rendered.
  const continuationRetryButton = continuationFailed && canRetry ? (
    <Button variant="secondary" availability={availability} onClick={focusHeadingBefore(onRetry)}>Try again</Button>
  ) : null;
  const staleReloadButton = stale && canReload ? (
    <Button ref={recoverFocus} variant="secondary" availability={availability} busy={diff.loading}
      onClick={focusHeadingBefore(onReload)}>
      Reload current diff
    </Button>
  ) : null;
  const initialRetryButton = initialError && canRetry ? (
    <div className="adoption-actions" ref={recoverFocus}>
      <Button variant="secondary" availability={availability} busy={diff.loading}
        onClick={focusHeadingBefore(onRetry)}>Try again</Button>
    </div>
  ) : null;
  const loadMoreButton = canLoadMore ? (
    <div className="adoption-actions" ref={recoverFocus}>
      <Button variant="secondary" availability={availability} busy={diff.loading} busyLabel="Loading…"
        onClick={focusHeadingBefore(onLoadMore)}>
        Load more diff
      </Button>
    </div>
  ) : null;
  const sourceHasServerAction = !stale && source !== null &&
    (source.read.status === "stale" || (source.read.status === "unavailable" && source.read.retryable));
  const hasServerAction = continuationRetryButton !== null || staleReloadButton !== null ||
    initialRetryButton !== null || loadMoreButton !== null ||
    (problem !== undefined && problem.action !== "files") || sourceHasServerAction;

  return (
    <ModalDialog
      id="workspace-repair-diff"
      open={diff.open}
      title={title}
      variant="sheet"
      availability={hasServerAction ? availability : undefined}
      onClose={onClose}
      opener={diff.opener}
      returnFocusTo={reviewReturnFocus}
      bodyRef={bodyRef}
      headingRef={headingRef}
      footer={continuationFailed ? (
        <div className="adoption-actions" ref={recoverFocus}>
          {errorMessage}
          {continuationRetryButton}
          {errorDetails}
        </div>
      ) : undefined}
    >
      {stale || commitShort === undefined || diff.source !== null ? null : (
        <p className="adoption-output-meta">
          {commitLabel} <code title={diff.candidateCommit ?? undefined}>{commitShort}</code>
        </p>
      )}
      {stale ? (
        <Alert variant="warning">
          <div className="repair-alert-row" ref={recoverFocus}>
            <span>This saved diff is out of date.</span>
            {staleReloadButton}
          </div>
        </Alert>
      ) : null}
      {initialError ? (
        <>
          {errorMessage}
          {initialRetryButton}
          {errorDetails}
        </>
      ) : null}
      {problem === undefined ? null : (
        <>
          <ReviewDiffNotice ref={recoverFocus} problem={problem} availability={availability} onRestore={focusHeadingBefore(onRestore)}
            onRead={focusHeadingBefore(onRead)} onRefresh={focusHeadingBefore(onRefresh)} />
          {problem.action === "files" ? <p className="adoption-baseline-copy">Return to the review to inspect individual files.</p> : null}
        </>
      )}
      {stale || problem !== undefined ? null : diff.loading && diff.text === "" ? (
        <p role="status">Loading the changes…</p>
      ) : diff.text !== "" && diff.moduleDirectory !== null ? (
        <div className="saved-patch-view" ref={recoverFocus} hidden={diff.source !== null}>
          <SavedPatch key={diff.checkOpID} title={title} text={diff.text} complete={diff.nextCursor === undefined}
            moduleDirectory={diff.moduleDirectory} files={files} onOpenFile={openFile} />
        </div>
      ) : diff.error === null ? (
        <p className="adoption-baseline-copy">This commit changes no files.</p>
      ) : null}
      {stale || source === null ? null : (
        <section className="saved-patch-source" ref={recoverFocus} aria-labelledby="workspace-repair-diff-file">
          <div className="adoption-actions">
            <Button ref={backRef} variant="secondary" onClick={onCloseFile}>Back to all changes</Button>
          </div>
          <h3 id="workspace-repair-diff-file" className="saved-patch-path">
            <code>{displayFilePath(source.file.path)}</code>
          </h3>
          <CheckedFileSourceContent read={source.read} availability={availability} onReopen={focusHeadingBefore(onReload)}
            onRetry={() => {
              backRef.current?.focus({ preventScroll: true });
              onOpenFile(source.file.path);
            }}
            commit={source.file.commit}
            versionLabel={diff.kind === "cleanup" ? "Migration version before deletion"
              : source.file.deleted ? "Starting version before deletion" : dependencyUpdate ? "Checked update" : "Checked repair"}
            onOpenSavedDiff={undefined} />
        </section>
      )}
      {loadMoreButton}
    </ModalDialog>
  );
}
