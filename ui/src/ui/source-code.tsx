// SourceCode shows source read-only in the one code treatment that
// every file view shares: Go tokens in the theme's source colors, long lines
// that wrap at spaces and after the slashes of quoted paths, a hanging indent
// under each line's own indentation, and marked lines. Nothing scrolls
// sideways, so a refused import path is readable where the reader lands.
//
// Each line keeps its exact text and its newline, and the last line ends in
// one only when the file's does, so selecting and copying the block yields
// the file's bytes. Line numbers are drawn by CSS
// and are never part of the copied text.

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

// SourceCodeProps names the block for assistive technology (usually the file
// path), supplies its lines in order without their newlines, and says
// whether the last line ends with one, so the block's text is the file's.
export interface SourceCodeProps {
  label: string;
  lines: readonly SourceCodeLine[];
  finalNewline: boolean;
}

// gutterWidth is the width of the drawn line number column, in ch.
const gutterWidth = 7;
// hangingIndent is how far a wrapped line continues past its own indentation, in ch.
const hangingIndent = 4;

export function SourceCode({ label, lines, finalNewline }: SourceCodeProps) {
  const rows = useMemo(() => tokenizeSource(lines.map((line) => line.text).join("\n")), [lines]);
  return (
    <pre className="source-code" aria-label={label} tabIndex={0}>
      <code>
        {lines.map((line, index) => {
          const start = (line.number === undefined ? 0 : gutterWidth) + indentWidth(line.text) + hangingIndent;
          const lineStyle: React.CSSProperties & { "--source-wrap-indent": string } = {
            "--source-wrap-indent": `${start}ch`,
          };
          return (
            <span key={index} className="source-code-line" data-line={line.number} data-mark={line.mark}
              style={lineStyle}>
              {(rows[index] ?? []).map((token) => (
                <span key={token.column} data-token={token.kind}>
                  {token.kind === "string" ? breakAfterSlashes(token.text) : token.text}
                </span>
              ))}
              {index < lines.length - 1 || finalNewline ? "\n" : null}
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
