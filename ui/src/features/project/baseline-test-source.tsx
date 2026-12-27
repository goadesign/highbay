// Source from the starting commit, with the recorded failure and test declaration marked.
import React, { useId, useLayoutEffect, useRef, useState } from "react";
import { Button, Icon, LinkButton, SourceCode, preservePaneSource, type ActionAvailability } from "../../ui";
import type { BaselineSourceRead } from "../../domain/adoption";
import { displayFilePath } from "../../domain/file-paths";
import type { BaselineSourceLocation, BaselineTestSourceFile } from "../../types";

const locationNames: Record<BaselineSourceLocation["kind"], string> = {
  reported_failure: "Reported failure",
  test_declaration: "Test declaration",
  both: "Failure and test declaration",
};

// Keep the first view centered on the reported line with nearby context.
const contextLines = 6;

// BaselineSourcePosition preserves the file view and its own scroll position.
export interface BaselineSourcePosition {
  full: boolean;
  scrollTop: number;
}

// BaselineTestSourceView shows exactly the files the original check can
// identify.
export function BaselineTestSourceView({ source, positions, availability, disabled, onRetry }: {
  source: BaselineSourceRead;
  positions?: ReadonlyMap<string, BaselineSourcePosition>;
  availability?: ActionAvailability;
  disabled?: boolean;
  onRetry: () => void;
}) {
  return (
    <div className="baseline-source">
      <h3>Checked source</h3>
      {source.state === "loading" ? <p role="status">Loading source from the checked commit…</p> : null}
      {source.state === "unavailable" ? (
        <div>
          <p className="workspace-error" role="alert">{source.message}</p>
          <Button variant="secondary" availability={availability} disabled={disabled} onClick={onRetry}>Try again</Button>
        </div>
      ) : null}
      {source.state !== "ready" ? null : source.result.files.length === 0 ? (
        <p>Highbay could not identify the exact source location in the checked commit.</p>
      ) : source.result.files.map((file) => <BaselineSourceFile key={file.path} file={file} position={positions?.get(file.path)} />)}
    </div>
  );
}

// BaselineSourceFile scrolls its code block independently, leaving the file
// name and the links to its marked locations visible.
function BaselineSourceFile({ file, position }: { file: BaselineTestSourceFile; position?: BaselineSourcePosition }) {
  const [full, setFull] = useState(position?.full ?? false);
  const sourceID = useId();
  const content = useRef<HTMLElement>(null);
  const pendingLine = useRef<number>(undefined);
  const returnedPosition = useRef(position);
  const primary = file.locations.find(({ kind }) => kind !== "test_declaration") ?? file.locations[0];
  const marks = new Map(file.locations.map(({ line, kind }) => [line, kind]));
  const rows = file.text.split("\n");
  const finalNewline = file.text.endsWith("\n");
  if (finalNewline) rows.pop();
  const start = full ? 0 : Math.max(0, primary.line - 1 - contextLines);
  const end = full ? rows.length : Math.min(rows.length, primary.line + contextLines);
  const canShowExcerpt = primary.line > contextLines + 1 || primary.line + contextLines < rows.length;

  useLayoutEffect(() => {
    const code = content.current?.querySelector("pre");
    if (returnedPosition.current !== undefined) {
      if (code != null) code.scrollTop = returnedPosition.current.scrollTop;
      returnedPosition.current = undefined;
    } else {
      showSourceLine(content.current, pendingLine.current ?? primary.line);
      pendingLine.current = undefined;
    }
    if (code != null && typeof ResizeObserver !== "undefined") return preservePaneSource(code);
  }, [file, full, primary.line]);

  function showLocation(line: number) {
    if (line > start && line <= end) {
      showSourceLine(content.current, line);
      return;
    }
    pendingLine.current = line;
    setFull(true);
  }

  return (
    <section ref={content} className="baseline-source-file" data-checked-source={file.path} data-full-source={full || undefined}>
      <div className="baseline-source-file-head">
        <h4>{canShowExcerpt ? (
          <LinkButton variant="text" aria-expanded={full} aria-controls={sourceID}
            aria-label={`${full ? "Show reported lines in" : "Show full checked file"} ${displayFilePath(file.path)}`}
            onClick={() => setFull(!full)}>
            <code>{displayFilePath(file.path)}</code><Icon name="caret" />
          </LinkButton>
        ) : <code>{displayFilePath(file.path)}</code>}</h4>
        <div className="adoption-actions">
          {file.locations.map(({ line, kind }) => (
            <LinkButton key={line} variant="text" onClick={() => showLocation(line)}>
              {locationNames[kind]} · line {line}
            </LinkButton>
          ))}
        </div>
      </div>
      <div id={sourceID}>
        {start === 0 ? null : <p className="adoption-output-meta">{start} preceding {start === 1 ? "line" : "lines"} omitted</p>}
        <SourceCode label={displayFilePath(file.path)} finalNewline={finalNewline}
          excerpt={full || !canShowExcerpt ? undefined : { start, end }}
          lines={rows.map((text, index) => ({ text, number: index + 1, mark: marks.get(index + 1) }))} />
        {end === rows.length ? null : (
          <p className="adoption-output-meta">{rows.length - end} following {rows.length - end === 1 ? "line" : "lines"} omitted</p>
        )}
      </div>
    </section>
  );
}

// showSourceLine reveals the marked line by moving only the code block.
function showSourceLine(content: HTMLElement | null, line: number) {
  const code = content?.querySelector("pre");
  const row = code?.querySelector(`[data-line="${line}"]`);
  if (code === null || code === undefined || row === null || row === undefined) return;
  const bounds = row.getBoundingClientRect();
  code.scrollTop += bounds.top - code.getBoundingClientRect().top - (code.clientHeight - bounds.height) / 2;
}
