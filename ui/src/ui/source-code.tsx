// SourceCode shows source read-only in the one code treatment that
// every file view shares: Go tokens in the theme's source colors, long lines
// that wrap at spaces and after the slashes of quoted paths, a hanging indent
// under each line's own indentation, and marked lines. Nothing scrolls
// sideways, so a refused import path is readable where the reader lands.
//
// Each displayed line keeps its exact text and its newline so copying the
// block yields the displayed file bytes. CSS draws the line numbers outside
// the copied text.

import React, { Fragment, useMemo } from "react";
import { tokenizeSource } from "./source-text";

// SourceLineMark distinguishes review findings, test locations, and diff lines.
export type SourceLineMark =
  | "finding" | "reported_failure" | "test_declaration" | "both"
  | "added" | "removed" | "hunk";

// SourceCodeLine is one physical line with its 1-based number when it has
// one, so a line that belongs to no single version can omit it.
export interface SourceCodeLine {
  text: string;
  number?: number;
  mark?: SourceLineMark;
}

// SourceCodeProps names the code block and supplies its lines in order without
// their newlines. An excerpt selects the displayed range by zero-based line
// offsets, from start inclusive to end exclusive. All lines inform highlighting.
export interface SourceCodeProps {
  label: string;
  lines: readonly SourceCodeLine[];
  finalNewline: boolean;
  excerpt?: { start: number; end: number };
}

// gutterWidth is the width of the drawn line number column, in ch.
const gutterWidth = 7;
// hangingIndent is how far a wrapped line continues past its own indentation, in ch.
const hangingIndent = 4;

export function SourceCode({ label, lines, finalNewline, excerpt }: SourceCodeProps) {
  const rows = useMemo(() => tokenizeSource(lines.map((line) => line.text).join("\n")), [lines]);
  const displayed = excerpt === undefined ? lines : lines.slice(excerpt.start, excerpt.end);
  return (
    <pre className="source-code" aria-label={label} tabIndex={0}>
      <code>
        {displayed.map((line, index) => {
          const fileIndex = (excerpt?.start ?? 0) + index;
          const start = (line.number === undefined ? 0 : gutterWidth) + indentWidth(line.text) + hangingIndent;
          const lineStyle: React.CSSProperties & { "--source-wrap-indent": string } = {
            "--source-wrap-indent": `${start}ch`,
          };
          return (
            <span key={fileIndex} className="source-code-line" data-line={line.number} data-mark={line.mark}
              style={lineStyle}>
              {(rows[fileIndex] ?? []).map((token) => (
                <span key={token.column} data-token={token.kind}>
                  {token.kind === "string" ? breakAfterSlashes(token.text) : token.text}
                </span>
              ))}
              {fileIndex < lines.length - 1 || finalNewline ? "\n" : null}
            </span>
          );
        })}
      </code>
    </pre>
  );
}

// indentWidth measures a line's leading whitespace in ch, with tabs at the
// block's tab size of 4.
function indentWidth(text: string): number {
  let width = 0;
  for (const character of text) {
    if (character === "\t") width += 4;
    else if (character === " ") width += 1;
    else break;
  }
  return width;
}

// breakAfterSlashes lets a quoted path wrap after each slash rather than
// inside a name. <wbr> adds no text, so copying is unchanged.
function breakAfterSlashes(text: string): React.ReactNode {
  const parts = text.split("/");
  return parts.map((part, index) => (
    <Fragment key={index}>{part}{index < parts.length - 1 ? <>/<wbr /></> : null}</Fragment>
  ));
}
