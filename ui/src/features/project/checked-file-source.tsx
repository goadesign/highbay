// A checked repository review names the version before it shows file text.
import React from "react";
import { displayFilePath } from "../../domain/file-paths";
import { shortCommit } from "../../domain/adoption";
import { Button, SourceCode, type ActionAvailability } from "../../ui";
import type { CheckedFileSourceRead } from "../../domain/test-repair";

interface CheckedFileSourceContentProps {
  read: CheckedFileSourceRead;
  commit: string | undefined;
  versionLabel: string;
  disabled?: boolean;
  availability?: ActionAvailability;
  focusOnRemoval?: React.RefCallback<HTMLElement>;
  onReopen: () => void;
  onRetry: () => void;
  onOpenSavedDiff: ((opener: HTMLElement) => void) | undefined;
}

// CheckedFileSourceContent preserves exact text and identifies the version even
// when a file cannot be displayed. The parent pane owns Back and Escape.
export function CheckedFileSourceContent({ read, commit, versionLabel, disabled, availability, focusOnRemoval,
  onReopen, onRetry, onOpenSavedDiff }: CheckedFileSourceContentProps) {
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
      <div key={read.status} className="adoption-file-content" ref={focusOnRemoval}>
        {read.status === "loading" ? <p role="status">Reading the complete file…</p> : null}
        {read.status === "stale" ? (
          <>
            <p role="status">This file no longer belongs to the current review.</p>
            <Button variant="secondary" availability={availability} disabled={disabled} onClick={onReopen}>Reopen current review</Button>
          </>
        ) : null}
        {read.status === "ready" && lines !== undefined ? (
          <SourceCode label={displayFilePath(read.file.path)} finalNewline={finalNewline}
            lines={lines.map((line, index) => ({ text: line, number: index + 1 }))} />
        ) : null}
        {omission === undefined ? null : (
          <p>{omission === "too_large" ? "This version is too large to show here." : "Highbay can show regular text files here."}</p>
        )}
        {read.status === "unavailable" ? <p className="workspace-error" role="alert">{read.message}</p> : null}
        {read.status === "unavailable" && read.retryable ? (
          <Button variant="secondary" availability={availability} disabled={disabled} onClick={onRetry}>Try again</Button>
        ) : null}
        {unavailable && onOpenSavedDiff !== undefined ? (
          <Button ref={focusOnRemoval} variant="secondary" availability={availability} disabled={disabled}
            onClick={(event) => onOpenSavedDiff(event.currentTarget)}>Open saved diff</Button>
        ) : null}
      </div>
    </>
  );
}
