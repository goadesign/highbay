// Source and findings from one committed file checked against service import rules.
import React from "react";
import { shortCommit } from "../domain/adoption";
import { displayFilePath } from "../domain/file-paths";
import type { ServiceImportFile } from "../types";
import { SourceCode } from "./source-code";

// ServiceImportSource marks refused import lines and lists every finding in
// the selected file, even when Highbay could not display its text. Shared by
// Discover's boundary review and Proposal's inherited import review.
export function ServiceImportSource({ file }: {
  file: Pick<ServiceImportFile, "commit" | "path" | "findings" | "content">;
}) {
  return (
    <div className="service-import-detail">
      <p className="adoption-baseline-copy">Checked commit {shortCommit(file.commit)}</p>
      <ul className="service-import-findings">
        {file.findings.map((finding, index) => (
          <li key={index}>
            <strong>{finding.policy}</strong>
            <p>{asSentence(finding.message)}</p>
          </li>
        ))}
      </ul>
      {file.content.type === "source" ? (
        <SourceCode label={displayFilePath(file.path)} lines={sourceLines(file.content.value.text, file.content.value.refused_lines)}
          finalNewline={file.content.value.text.endsWith("\n")} />
      ) : (
        <p className="adoption-baseline-copy">
          {file.content.value === "too_large"
            ? "This file is too large to show here. The findings above say what the check refused."
            : "This file isn't text, so it can't be shown here."}
        </p>
      )}
    </div>
  );
}

// asSentence starts a check's recorded explanation with a capital letter. The
// check writes it to follow a file name ("refunds.go: imports …"); beside a
// heading it reads as its own sentence.
function asSentence(text: string): string {
  return text.charAt(0).toUpperCase() + text.slice(1);
}

// sourceLines numbers each physical line and marks the refused ones. A final
// newline ends the last line rather than starting another.
function sourceLines(text: string, refused: readonly number[]): React.ComponentProps<typeof SourceCode>["lines"] {
  const marked = new Set(refused);
  const rows = text.split("\n");
  if (text.endsWith("\n")) rows.pop();
  return rows.map((row, index) => marked.has(index + 1)
    ? { text: row, number: index + 1, mark: "finding" }
    : { text: row, number: index + 1 });
}
