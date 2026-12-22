// Isolated baseline test repair status, candidate review evidence, owner
// approval gate, and paged candidate diff sheet for Discover.
import React, { useId, useLayoutEffect, useMemo, useRef } from "react";
import { Alert, Badge, Button, Checkbox, LinkButton, ModalDialog } from "../../ui";
import type { GetTestRepairFileRequest, RepairCheck, TestRepair } from "../../types";
import { shortCommit, type CheckDetails, type OpenCheckOutput } from "../../domain/adoption";
import { ReviewFileGroup } from "./review-file-group";
import { SavedPatch } from "./saved-patch";
import { CheckedFileSourceContent } from "./checked-file-source";
import { displayFilePath } from "../../domain/file-paths";
import {
  canDiscardTestRepair, partitionRepairFiles,
  repairCheckSummary, repairConfirmationKey, repairConfirmationLabel, repairStartingBaseline,
  repairStatusSummary, requiresDeliberateRepairConfirmation, sharedOriginalTestProof,
  type RepairCheckKind, type RepairDiffState,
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
  const startingCheck = repairStartingBaseline(repair);
  const underwayCheck = underway ? startingCheck : undefined;
  const baseShort = shortCommit(repair.base_commit);
  const candidate = repair.candidate;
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
    candidate !== undefined;
  const showUnavailableReason = repair.state === "ready_for_approval" &&
    repair.approval.type === "unavailable";
  const showResume = repair.worker_action !== "none";
  const showDiscard = canDiscardTestRepair(repair);
  const busy = disabled || pending !== null;
  // A dependency update evaluates the design before running the tests.
  // The server publishes the design and test results together.
  const checkingCandidate = candidate?.candidate_check.state === "running";
  const canOpenDiff = repair.diff_available;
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
              onClick={(event) => onOpenBaselineOutput(startingCheck.op_id,
                underway ? "Baseline tests failed" : "Original baseline failed", event.currentTarget)}>
              {underway ? "View test results" : "View starting test results"}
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
                kind={sharedProof === undefined ? "candidate" : "shared"}
                check={sharedProof ?? candidate.candidate_check}
                commit={candidate.commit}
                outputButtonLabel={dependencyUpdate ? "View update test output" : "View fix test output"}
                outputTitle={dependencyUpdate ? "Test output for the update" : "Test output for the fix"}
                disabled={disabled}
                onOpenOutput={onOpenOutput}
              />}
              {candidate.original_test_proof === undefined || sharedProof !== undefined ? null : (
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

          {partitioned !== null ? (
            <React.Fragment key={`${repair.repair_id}:${candidate.commit}`}>
              {partitioned.tests.length === 0 ? null : (
                <ReviewFileGroup heading="Changed tests and fixtures" files={partitioned.tests}
                  tone={hasModifiedOrDeletedTests ? "warning" : "note"}
                  note={hasModifiedOrDeletedTests
                    ? "This fix changed or removed existing tests or fixtures. Review the diff and original test results before approving."
                    : "This fix added new tests or fixtures without modifying existing ones."}
                  disabled={busy} onOpen={openFile} />
              )}
              {partitioned.manifests.length === 0 ? null : (
                <ReviewFileGroup heading="Module dependencies changed" files={partitioned.manifests} tone="note"
                  note="This fix also changed the project's dependency list. Look at the change to make sure the new dependencies are expected."
                  disabled={busy} onOpen={openFile} />
              )}
              {partitioned.production.length === 0 ? null : (
                <ReviewFileGroup heading="Changed production files" files={partitioned.production}
                  disabled={busy} onOpen={openFile} />
              )}
            </React.Fragment>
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
  canReload: boolean;
  disabled: boolean;
  onClose: () => void;
  onLoadMore: () => void;
  onReload: () => void;
  onOpenFile: (path: string) => void;
  onCloseFile: () => void;
}

// RepairDiffDialog displays pages from one saved check and asks the owner to
// reload when that comparison becomes stale. A file opened from a heading
// replaces the patch in the same sheet; the patch stays loaded behind it, and
// Back to all changes returns to that file's heading. A diff an earlier build
// saved names no file in its headings, so the sheet lists the candidate's
// saved files above it to open the same way.
export function RepairDiffDialog({
  diff,
  canReload,
  disabled,
  onClose,
  onLoadMore,
  onReload,
  onOpenFile,
  onCloseFile,
}: RepairDiffDialogProps) {
  const commitShort = shortCommit(diff.candidateCommit ?? undefined);
  const stale = diff.staleCandidate;
  const files = useMemo(() => new Set(diff.files.map((file) => file.path)), [diff.files]);
  const bodyRef = useRef<HTMLDivElement>(null);
  const backRef = useRef<HTMLButtonElement>(null);
  const patchPlace = useRef<{ opener: Element | null; scrollTop: number } | undefined>(undefined);
  const openPath = diff.source?.file.path;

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
    if (place.opener instanceof HTMLElement) place.opener.focus({ preventScroll: true });
  }, [openPath]);

  const title = diff.kind === "cleanup" ? "Changes in the cleanup" : "Changes in the fix";

  return (
    <ModalDialog
      id="workspace-repair-diff"
      open={diff.open}
      title={title}
      variant="sheet"
      onClose={onClose}
      bodyRef={bodyRef}
    >
      {stale || commitShort === undefined || diff.source !== null ? null : (
        <p className="adoption-output-meta">
          {diff.kind === "cleanup" ? "Cleanup commit" : "Repair commit"} <code title={diff.candidateCommit ?? undefined}>{commitShort}</code>
        </p>
      )}
      {stale ? (
        <Alert variant="warning">
          <div className="repair-alert-row">
            <span>This saved diff is out of date.</span>
            {canReload ? (
              <Button variant="secondary" disabled={disabled || diff.loading} onClick={onReload}>
                Reload current diff
              </Button>
            ) : null}
          </div>
        </Alert>
      ) : null}
      {diff.error !== null && !stale ? (
        <p className="workspace-error" role="alert">{diff.error}</p>
      ) : null}
      {stale ? null : diff.loading && diff.text === "" ? (
        <p role="status">Loading the changes…</p>
      ) : diff.text !== "" && diff.fileNames !== null ? (
        <div className="saved-patch-view" hidden={diff.source !== null}>
          {diff.fileNames.headings === "exact" || diff.files.length === 0 ? null : (
            <ReviewFileGroup key={diff.checkOpID} heading={diff.kind === "cleanup" ? "Files to delete" : "Changed files"}
              files={diff.files.map((file) => file.path)} disabled={disabled} onOpen={openFile} />
          )}
          <SavedPatch key={diff.checkOpID} title={title} text={diff.text} complete={diff.nextCursor === undefined}
            fileNames={diff.fileNames} files={files} onOpenFile={openFile} />
        </div>
      ) : diff.error === null ? (
        <p className="adoption-baseline-copy">This commit changes no files.</p>
      ) : null}
      {stale || diff.source === null ? null : (
        <section className="saved-patch-source" aria-labelledby="workspace-repair-diff-file">
          <div className="adoption-actions">
            <Button ref={backRef} variant="secondary" onClick={onCloseFile}>Back to all changes</Button>
          </div>
          <h3 id="workspace-repair-diff-file" className="saved-patch-path">
            <code>{displayFilePath(diff.source.file.path)}</code>
          </h3>
          <CheckedFileSourceContent read={diff.source.read} disabled={disabled} onReopen={onReload}
            commit={diff.source.file.commit}
            versionLabel={diff.kind === "cleanup" ? "Migration version before deletion"
              : diff.source.file.deleted ? "Starting version before deletion" : "Checked repair"}
            onOpenSavedDiff={undefined} />
        </section>
      )}
      {!stale && diff.source === null && diff.nextCursor !== undefined ? (
        <div className="adoption-actions">
          <Button variant="secondary" disabled={disabled || diff.loading} onClick={onLoadMore}>
            {diff.loading ? "Loading…" : "Load more diff"}
          </Button>
        </div>
      ) : null}
    </ModalDialog>
  );
}
