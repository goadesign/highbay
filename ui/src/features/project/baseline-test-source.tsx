// Source from the starting commit, with the recorded failure and test declaration marked.
import React, { useLayoutEffect, useRef } from "react";
import { Button, LinkButton, SourceCode } from "../../ui";
import { shortCommit, type BaselineSourceRead } from "../../domain/adoption";
import { displayFilePath } from "../../domain/file-paths";
import type { BaselineSourceLocation, BaselineTestSourceFile } from "../../types";

const locationNames: Record<BaselineSourceLocation["kind"], string> = {
  reported_failure: "Reported failure",
  test_declaration: "Test declaration",
  both: "Failure and test declaration",
};

// BaselineTestSourceView shows exactly the files the original check can
// identify.
export function BaselineTestSourceView({ source, onRetry }: {
  source: BaselineSourceRead;
  onRetry: () => void;
}) {
  return (
    <div className="baseline-source">
      <h3><code>{source.test}</code></h3>
      {source.state === "ready" ? (
        <p className="adoption-output-meta">
          Checked commit <code title={source.result.commit}>{shortCommit(source.result.commit)}</code>
        </p>
      ) : null}
      {source.state === "loading" ? <p role="status">Loading source from the starting commit…</p> : null}
      {source.state === "unavailable" ? (
        <div>
          <p className="workspace-error" role="alert">{source.message}</p>
          <Button variant="secondary" onClick={onRetry}>Try again</Button>
        </div>
      ) : null}
      {source.state !== "ready" ? null : source.result.files.length === 0 ? (
        <p>Highbay couldn’t locate committed source for this test. Its saved output is still available.</p>
      ) : source.result.files.map((file) => <BaselineSourceFile key={file.path} file={file} />)}
    </div>
  );
}

// BaselineSourceFile scrolls its code block independently, leaving the file
// name and the links to its marked locations visible.
function BaselineSourceFile({ file }: { file: BaselineTestSourceFile }) {
  const content = useRef<HTMLElement>(null);
  const marks = new Map(file.locations.map(({ line, kind }) => [line, kind]));
  const rows = file.text.split("\n");
  const finalNewline = file.text.endsWith("\n");
  if (finalNewline) rows.pop();

  useLayoutEffect(() => {
    const first = file.locations[0];
    if (first !== undefined) showSourceLine(content.current, first.line);
  }, [file]);

  return (
    <section ref={content} className="baseline-source-file">
      <h4><code>{displayFilePath(file.path)}</code></h4>
      <div className="adoption-actions">
        {file.locations.map(({ line, kind }) => (
          <LinkButton key={line} variant="text" onClick={() => showSourceLine(content.current, line)}>
            {locationNames[kind]} · line {line}
          </LinkButton>
        ))}
      </div>
      <SourceCode label={displayFilePath(file.path)} finalNewline={finalNewline} lines={rows.map((text, index) => ({
        text, number: index + 1, mark: marks.get(index + 1),
      }))} />
    </section>
  );
}

// showSourceLine reveals the marked line by moving only the code block.
function showSourceLine(content: HTMLElement | null, line: number) {
  const code = content?.querySelector("pre");
  const row = code?.querySelector(`[data-line="${line}"]`);
  if (code === null || code === undefined || row === null || row === undefined) return;
  code.scrollTop += row.getBoundingClientRect().top - code.getBoundingClientRect().top - 12;
}
