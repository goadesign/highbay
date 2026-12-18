// A checked repository review names the version before it shows file text.
import React from "react";
import { displayFilePath } from "../../domain/file-paths";
import { shortCommit } from "../../domain/adoption";
import { Button, SourceCode } from "../../ui";
import type { CheckedFileSourceRead } from "../../workspace-adoption-controller";

interface CheckedFileSourceContentProps {
  read: CheckedFileSourceRead;
  commit: string | undefined;
  versionLabel: string;
  disabled: boolean;
  onReopen: () => void;
  onOpenSavedDiff: (() => void) | undefined;
}

// CheckedFileSourceContent preserves exact text and identifies the version even
// when a file cannot be displayed. The parent pane owns Back and Escape.
export function CheckedFileSourceContent({ read, commit, versionLabel, disabled,
  onReopen, onOpenSavedDiff }: CheckedFileSourceContentProps) {
  const version = read.status === "ready" ? read.file.commit : commit;
  const text = read.status === "ready" && read.file.content.type === "text" ? read.file.content.value : undefined;
  const omission = read.status === "ready" && read.file.content.type === "omitted" ? read.file.content.value : undefined;
  const unavailable = omission !== undefined || read.status === "unavailable";
  const finalNewline = text?.endsWith("\n") === true;
  const lines = text?.split("\n");
  if (finalNewline) lines?.pop();
  return (
    <>
      {version === undefined || read.status === "stale" ? null : (
        <p className="adoption-output-meta">
          {versionLabel} <code title={version}>{unavailable ? version : shortCommit(version)}</code>
        </p>
      )}
      <div className="adoption-file-content">
        {read.status === "loading" ? <p role="status">Reading the complete file…</p> : null}
        {read.status === "stale" ? (
          <>
            <p role="status">This file no longer belongs to the current review.</p>
            <Button variant="secondary" disabled={disabled} onClick={onReopen}>Reopen current review</Button>
          </>
        ) : null}
        {read.status === "ready" && lines !== undefined ? (
          <SourceCode label={displayFilePath(read.file.path)} finalNewline={finalNewline}
            lines={lines.map((line, index) => ({ text: line, number: index + 1 }))} />
        ) : null}
        {omission === undefined ? null : (
          <p>{omission === "too_large" ? "This version is too large to show here." : "Highbay can show regular text files here."}</p>
        )}
        {read.status === "unavailable" ? <p role="status">{read.message}</p> : null}
        {unavailable && onOpenSavedDiff !== undefined ? (
          <Button variant="secondary" disabled={disabled} onClick={onOpenSavedDiff}>Open saved diff</Button>
        ) : null}
      </div>
    </>
  );
}
