// RepairFilePane shows the saved change to one checked file beside the review.
import React, { useLayoutEffect, useRef } from "react";
import type { RepairFileComparison } from "../../types";
import { shortCommit } from "../../domain/adoption";
import { displayFilePath } from "../../domain/file-paths";
import { repairFileChangeLabel, type RepairFileState } from "../../domain/test-repair";
import { Button, DetailPane, SourceCode, patchLines, useFocusOnRemoval, type ActionAvailability } from "../../ui";
import type { CheckedFileSourceRead } from "../../domain/test-repair";
import { CheckedFileSourceContent } from "./checked-file-source";

// File kinds matter to the review when either version differs from a plain file.
const fileKindLabel: Record<Exclude<RepairFileComparison["before_kind"], "regular">, string> = {
  absent: "File absent",
  executable: "Executable file",
  symlink: "Symbolic link",
  submodule: "Git submodule",
};

// The checked-file read explains why its response has metadata without hunks.
const omissionMessage = {
  metadata_only: "The file has no text changes.",
  non_text: "Highbay couldn’t compare both versions as text.",
  too_large: "The diff is too large to show here.",
  timed_out: "The file comparison did not finish.",
};

interface RepairFilePaneProps {
  file: RepairFileState;
  source: CheckedFileSourceRead | undefined;
  dependencyUpdate?: boolean;
  availability: ActionAvailability;
  onClose: () => void;
  onBackToFiles?: () => void;
  onReopen: () => void;
  onRetry: () => void;
  onOpenSource: () => void;
  onBackToComparison: () => void;
  onOpenSavedDiff: ((opener: HTMLElement) => void) | undefined;
}

// RepairFilePane keeps the selected path visible while its comparison loads or needs a new review.
export function RepairFilePane({ file, source, dependencyUpdate = false, availability, onClose, onBackToFiles, onReopen, onRetry,
  onOpenSource, onBackToComparison, onOpenSavedDiff }: RepairFilePaneProps) {
  const comparison = file.status === "ready" ? file.comparison : undefined;
  const showingSource = source !== undefined;
  const deleted = comparison?.change === "deleted";
  const versionLabel = dependencyUpdate ? "Checked update" : "Checked repair";
  const body = useRef<HTMLDivElement | null>(null);
  const backButton = useRef<HTMLButtonElement | null>(null);
  const heading = useRef<HTMLHeadingElement | null>(null);
  const recoverFocus = useFocusOnRemoval(heading);
  const fullFileButton = useRef<HTMLButtonElement | null>(null);
  const comparisonScroll = useRef<number | undefined>(undefined);
  const selectedKind = deleted ? comparison?.before_kind : comparison?.after_kind;
  const omission = comparison?.content.type === "omitted" ? comparison.content.value : undefined;
  // A comparison reads both versions but complete source reads only one.
  // A one-sided non-text result identifies that selected version exactly.
  const selectedHasNoText = selectedKind === "symlink" || selectedKind === "submodule" ||
    (omission === "non_text" && comparison?.change !== "modified");
  const versionName = deleted ? "starting version" : dependencyUpdate ? "source in the update" : "source in the fix";
  const openSourceLabel = omission === undefined ? "Open complete file" : `Check ${versionName}`;
  const { repair_id, candidate_commit, path } = file.selected;
  const sourcePositionKey = JSON.stringify([repair_id, candidate_commit, path, showingSource]);

  useLayoutEffect(() => {
    if (showingSource) {
      backButton.current?.focus({ preventScroll: true });
      if (body.current !== null) body.current.scrollTop = 0;
    } else if (comparisonScroll.current !== undefined) {
      fullFileButton.current?.focus({ preventScroll: true });
      if (body.current !== null) body.current.scrollTop = comparisonScroll.current;
      comparisonScroll.current = undefined;
    }
  }, [showingSource]);

  function retryFile() {
    (backButton.current ?? heading.current)?.focus({ preventScroll: true });
    onRetry();
  }

  return (
    <DetailPane place="side" title={displayFilePath(path)}
      returnTo={showingSource ? "file changes" : onBackToFiles !== undefined ? "files" : dependencyUpdate ? "update review" : "repair review"}
      bodyRef={body} headingRef={heading} sourcePositionKey={sourcePositionKey}
      back={showingSource ? { onClick: onBackToComparison, ref: backButton } :
        onBackToFiles === undefined ? undefined : { onClick: onBackToFiles, ref: backButton }} onClose={onClose}>
      {source !== undefined ? (
        <CheckedFileSourceContent read={source} availability={availability} focusOnRemoval={recoverFocus} onReopen={onReopen} onRetry={retryFile}
          onOpenSavedDiff={onOpenSavedDiff}
          commit={deleted ? comparison?.base_commit : comparison?.candidate_commit}
          versionLabel={deleted ? "Starting version before deletion" : versionLabel} />
      ) : (
        <>
          {comparison !== undefined ? (
            <>
              <p className="adoption-output-meta">{repairFileChangeLabel(comparison.change)}</p>
              <p className="adoption-output-meta">
                Starting version <code title={comparison.base_commit}>{shortCommit(comparison.base_commit)}</code>
                {comparison.before_kind === "regular" ? null : ` · ${fileKindLabel[comparison.before_kind]}`}
              </p>
              <p className="adoption-output-meta">
                {versionLabel} <code title={comparison.candidate_commit}>{shortCommit(comparison.candidate_commit)}</code>
                {comparison.after_kind === "regular" ? null : ` · ${fileKindLabel[comparison.after_kind]}`}
              </p>
            </>
          ) : null}
          <div key={file.status} className="adoption-file-content" ref={recoverFocus}>
            {file.status === "loading" ? <p role="status">Comparing this file…</p> : null}
            {file.status === "stale" ? (
              <>
                <p role="status">This file no longer belongs to the current review.</p>
                <Button variant="secondary" availability={availability} onClick={onReopen}>Reopen current review</Button>
              </>
            ) : null}
            {comparison !== undefined ? (
              <>
                {selectedHasNoText ? null : (
                  <Button ref={fullFileButton} variant="secondary" availability={availability} onClick={() => {
                    comparisonScroll.current = body.current?.scrollTop ?? 0;
                    onOpenSource();
                  }}>{openSourceLabel}</Button>
                )}
                {comparison.content.type === "patch" ? (
                  <RepairPatch path={comparison.path} patch={comparison.content.value} />
                ) : <p>{selectedHasNoText ? "This version has no readable text." : omissionMessage[comparison.content.value]}</p>}
              </>
            ) : null}
            {file.status === "unavailable" ? <p className="workspace-error" role="alert">{file.message}</p> : null}
            {file.status === "unavailable" && file.retryable ? (
              <Button variant="secondary" availability={availability} onClick={retryFile}>Try again</Button>
            ) : null}
            {onOpenSavedDiff !== undefined && (file.status === "unavailable" || comparison?.content.type === "omitted") ? (
              <Button ref={recoverFocus} variant="secondary" availability={availability}
                onClick={(event) => onOpenSavedDiff(event.currentTarget)}>Open saved diff</Button>
            ) : null}
          </div>
        </>
      )}
    </DetailPane>
  );
}

// RepairPatch keeps the original diff signs, text and final newline available for copying.
function RepairPatch({ path, patch }: { path: string; patch: string }) {
  const { lines, finalNewline } = patchLines(patch);
  return <SourceCode label={`Diff for ${path}`} lines={lines} finalNewline={finalNewline} />;
}
