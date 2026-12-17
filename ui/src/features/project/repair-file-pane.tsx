// RepairFilePane shows the saved change to one checked file beside the review.
import React from "react";
import type { RepairFileComparison } from "../../types";
import { shortCommit } from "../../domain/adoption";
import { repairFileChangeLabel, type RepairFileState } from "../../domain/test-repair";
import { Button, DetailPane, SourceCode } from "../../ui";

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
  non_text: "This change has no text that Highbay can show here.",
  too_large: "This file is too large to compare here.",
  timed_out: "The file comparison did not finish.",
};

interface RepairFilePaneProps {
  file: RepairFileState;
  disabled: boolean;
  onClose: () => void;
  onReopen: () => void;
  onOpenSavedDiff: () => void;
}

// RepairFilePane keeps the selected path visible while its comparison loads or needs a new review.
export function RepairFilePane({ file, disabled, onClose, onReopen, onOpenSavedDiff }: RepairFilePaneProps) {
  const comparison = file.status === "ready" ? file.comparison : undefined;
  return (
    <DetailPane place="side" title={file.selected.path} returnTo="repair review" onClose={onClose}>
      {file.status === "loading" ? <p role="status">Comparing this file…</p> : null}
      {file.status === "stale" ? (
        <>
          <p role="status">This file no longer belongs to the current repair review.</p>
          <Button variant="secondary" disabled={disabled} onClick={onReopen}>Reopen current review</Button>
        </>
      ) : null}
      {comparison !== undefined ? (
        <>
          <p className="adoption-output-meta">{repairFileChangeLabel(comparison.change)}</p>
          <p className="adoption-output-meta">
            Starting version <code title={comparison.base_commit}>{shortCommit(comparison.base_commit)}</code>
            {comparison.before_kind === "regular" ? null : ` · ${fileKindLabel[comparison.before_kind]}`}
          </p>
          <p className="adoption-output-meta">
            Checked repair <code title={comparison.candidate_commit}>{shortCommit(comparison.candidate_commit)}</code>
            {comparison.after_kind === "regular" ? null : ` · ${fileKindLabel[comparison.after_kind]}`}
          </p>
          {comparison.content.type === "patch" ? (
            <RepairPatch path={comparison.path} patch={comparison.content.value} />
          ) : <p>{omissionMessage[comparison.content.value]}</p>}
        </>
      ) : null}
      {file.status === "unavailable" ? <p role="status">{file.message}</p> : null}
      {file.status === "unavailable" || comparison?.content.type === "omitted" ? (
        <Button variant="secondary" disabled={disabled} onClick={onOpenSavedDiff}>Open saved diff</Button>
      ) : null}
    </DetailPane>
  );
}

// RepairPatch keeps the original diff signs, text and final newline available for copying.
function RepairPatch({ path, patch }: { path: string; patch: string }) {
  const finalNewline = patch.endsWith("\n");
  const lines = patch.split("\n");
  if (finalNewline) lines.pop();
  return <SourceCode label={`Diff for ${path}`} lines={lines.map(repairPatchLine)} finalNewline={finalNewline} />;
}

// repairPatchLine marks a unified hunk or changed line without changing its text.
function repairPatchLine(text: string): React.ComponentProps<typeof SourceCode>["lines"][number] {
  if (text.startsWith("+")) return { text, mark: "added" };
  if (text.startsWith("-")) return { text, mark: "removed" };
  if (text.startsWith("@@ ")) return { text, mark: "hunk" };
  return { text };
}
