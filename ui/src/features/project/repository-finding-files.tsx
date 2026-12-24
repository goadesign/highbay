// Discover shows a concrete example before the owner opens the full finding.
import React from "react";
import { Button, LinkButton, SourceCode } from "../../ui";
import { shortCommit } from "../../domain/adoption";
import { displayFilePath } from "../../domain/file-paths";
import type { RepositoryFindingFile, RepositoryFindingFileSummary } from "../../types";
import type { AffectedFileOpening } from "./affected-files-pane";

// unavailableFindingSource explains why a path reported without regular file contents cannot open.
export const unavailableFindingSource = "Highbay can show text from regular files only.";

// RepositoryFindingFiles retains the first path the finding names, opening a
// regular example directly or the whole finding when it names several paths.
export function RepositoryFindingFiles({ files, disabled, onOpen }: {
  files: RepositoryFindingFileSummary;
  disabled: boolean;
  onOpen: (opening: AffectedFileOpening, opener: HTMLButtonElement) => void;
}) {
  const { path, regular } = files.preview[0];
  return <div className="adoption-file-group">
    {regular ? (
      <LinkButton variant="text" disabled={disabled}
        onClick={(event) => onOpen({ kind: "file", path }, event.currentTarget)}>
        <code>{displayFilePath(path)}</code>
      </LinkButton>
    ) : (
      <div className="adoption-path-only">
        <code>{displayFilePath(path)}</code>
        <span className="adoption-baseline-copy">Unavailable</span>
      </div>
    )}
    {!regular && files.total === 1 ? <p className="adoption-baseline-copy">{unavailableFindingSource}</p> : null}
    {files.total > 1 ? <div className="adoption-actions">
      <Button variant="secondary" disabled={disabled}
        onClick={(event) => onOpen({ kind: "list" }, event.currentTarget)}>Review affected paths</Button>
    </div> : null}
  </div>;
}

// RepositoryFindingSource labels the actual version Highbay read and explains
// why it may have returned no inline text.
export function RepositoryFindingSource({ file }: { file: RepositoryFindingFile }) {
  const version = file.version.type === "committed" ? "Commit " + shortCommit(file.version.value) : "Current local file";
  const text = file.content.type === "text" ? file.content.value : undefined;
  const lines = text === undefined ? [] : text.split("\n");
  const finalNewline = text?.endsWith("\n") === true;
  if (finalNewline) lines.pop();
  return <>
    <p className="adoption-baseline-copy">{version}</p>
    {file.content.type === "omitted" ? (
      <p>{file.content.value === "too_large" ? "This file is too large to show here." : "This file isn’t text."}</p>
    ) : text === "" ? <p>This file is empty.</p> : (
      <SourceCode label={displayFilePath(file.path)} lines={lines.map((text, index) => ({ text, number: index + 1 }))}
        finalNewline={finalNewline} />
    )}
  </>;
}
