// Safe CommonMark / GFM Markdown renderer for channel messages and design documents.
// Renders strictly to React elements without injecting author-controlled HTML.
import React, { useEffect, useRef, useState } from "react";

export type MarkdownSymbolKind = "service" | "method" | "flow" | "event" | "client";

export interface MarkdownOptions {
  heading?: (text: string, level: number, key: string, content: React.ReactNode, line: number) => React.ReactNode;
  // Documents may resolve a standalone image from their evaluated model.
  // Messages and unrecognized sources keep the written alt text.
  image?: (alt: string, destination: string, key: string) => React.ReactNode;
  link?: (text: string, destination: string, key: string) => React.ReactNode;
  symbol?: (kind: MarkdownSymbolKind, target: string, key: string) => React.ReactNode;
  paragraph?: (firstLine: number, pastLastLine: number, key: string, content: React.ReactNode) => React.ReactNode;
  softBreak?: "space" | "br";
  stripHtmlComments?: boolean;
}

type TableAlignment = "left" | "center" | "right" | undefined;

interface ListItemNode {
  rawLines: string[];
  loose: boolean;
}

interface ListNode {
  ordered: boolean;
  start: number;
  loose: boolean;
  items: ListItemNode[];
}

interface InlineContext {
  image?: MarkdownOptions["image"];
  link?: MarkdownOptions["link"];
  symbol?: MarkdownOptions["symbol"];
  refs: ReadonlyMap<string, string>;
}

const FENCE_OPEN_RE = /^ {0,3}(`{3,}|~{3,})([^\n]*)$/;
const ATX_HEADING_RE = /^ {0,3}(#{1,6})\s+(\S.*?)(?:\s+#+)?\s*$/;
const HR_RE = /^ {0,3}(?:(?:\*\s*){3,}|(?:-\s*){3,}|(?:_\s*){3,})$/;
const LIST_ITEM_RE = /^([ \t]*)([-*+]|(\d{1,9})[.)])([ \t]+)(.*)$/;
const LINK_DEF_RE = /^ {0,3}\[([^\]]+)\]:\s*<?([^\s>]+)>?(?:\s+(?:"[^"]*"|'[^']*'|\([^)]*\)))?\s*$/;

function lineIndent(line: string): number {
  let indent = 0;
  for (let i = 0; i < line.length; i++) {
    if (line[i] === " ") indent += 1;
    else if (line[i] === "\t") indent += 4 - (indent % 4);
    else break;
  }
  return indent;
}

// stripIndentColumns removes up to maxCols leading columns (handling spaces and tabs).
function stripIndentColumns(line: string, maxCols: number): string {
  let col = 0;
  let i = 0;
  while (i < line.length && col < maxCols) {
    if (line[i] === " ") {
      col += 1;
      i++;
    } else if (line[i] === "\t") {
      const step = 4 - (col % 4);
      if (col + step > maxCols) {
        return " ".repeat(col + step - maxCols) + line.slice(i + 1);
      }
      col += step;
      i++;
    } else {
      break;
    }
  }
  return line.slice(i);
}

function splitGfmTableRow(line: string): string[] {
  let trimmed = line.trim();
  if (trimmed.startsWith("|")) trimmed = trimmed.slice(1);
  if (trimmed.endsWith("|") && !trimmed.endsWith("\\|")) trimmed = trimmed.slice(0, -1);
  const cells: string[] = [];
  let start = 0;
  let inCode = false;
  for (let i = 0; i < trimmed.length; i++) {
    const ch = trimmed[i];
    if (ch === "`" && trimmed[i - 1] !== "\\") {
      inCode = !inCode;
    } else if (ch === "|" && !inCode && trimmed[i - 1] !== "\\") {
      cells.push(trimmed.slice(start, i).replace(/\\\|/g, "|").trim());
      start = i + 1;
    }
  }
  cells.push(trimmed.slice(start).replace(/\\\|/g, "|").trim());
  return cells;
}

function parseTableAlignments(line: string): TableAlignment[] | null {
  const trimmed = line.trim();
  if (!trimmed.includes("|") && !trimmed.includes("-")) return null;
  const cells = splitGfmTableRow(trimmed);
  if (cells.length < 2) return null;
  const alignments: TableAlignment[] = [];
  for (const raw of cells) {
    const cell = raw.trim();
    if (!/^:?-{3,}:?$/.test(cell)) return null;
    if (cell.startsWith(":") && cell.endsWith(":")) alignments.push("center");
    else if (cell.endsWith(":")) alignments.push("right");
    else if (cell.startsWith(":")) alignments.push("left");
    else alignments.push(undefined);
  }
  return alignments;
}

function opensFence(line: string): { fence: string; lang: string } | null {
  const match = FENCE_OPEN_RE.exec(line);
  if (match === null) return null;
  const fence = match[1];
  const info = match[2];
  // Backtick info strings cannot contain backticks per CommonMark.
  if (fence[0] === "`" && info.includes("`")) return null;
  return { fence, lang: info.trim() };
}

function closesFence(line: string, fence: string): boolean {
  const trimmed = line.replace(/^ {0,3}/, "");
  if (!trimmed.startsWith(fence[0])) return false;
  let count = 0;
  while (count < trimmed.length && trimmed[count] === fence[0]) count++;
  return count >= fence.length && trimmed.slice(count).trim() === "";
}

function isSetextUnderline(line: string): 1 | 2 | null {
  const match = /^ {0,3}(=+|-+)\s*$/.exec(line);
  if (match === null) return null;
  return match[1][0] === "=" ? 1 : 2;
}

function isHtmlCommentStart(line: string): boolean {
  return /^[ \t]*<!--/.test(line);
}

function isMarkdownBlockStart(lines: readonly string[], index: number, stripComments: boolean): boolean {
  const line = lines[index];
  if (
    opensFence(line) !== null ||
    ATX_HEADING_RE.test(line) ||
    LIST_ITEM_RE.test(line) ||
    /^ {0,3}>\s?/.test(line) ||
    HR_RE.test(line) ||
    (stripComments && isHtmlCommentStart(line))
  ) {
    return true;
  }
  if (line.includes("|") && index + 1 < lines.length) {
    const alignments = parseTableAlignments(lines[index + 1]);
    if (alignments !== null && splitGfmTableRow(line).length === alignments.length) {
      return true;
    }
  }
  return false;
}

// MarkdownCodeBlock renders a fenced code block with language label and accessible Copy button.
function MarkdownCodeBlock({ language, code }: { language: string; code: string }) {
  const [copyStatus, setCopyStatus] = useState<"" | "copied" | "failed">("");
  const timerRef = useRef<number | null>(null);

  useEffect(() => {
    return () => {
      if (timerRef.current !== null) window.clearTimeout(timerRef.current);
    };
  }, []);

  const handleCopy = async () => {
    if (timerRef.current !== null) {
      window.clearTimeout(timerRef.current);
      timerRef.current = null;
    }
    let ok = false;
    try {
      if (navigator.clipboard && typeof navigator.clipboard.writeText === "function") {
        await navigator.clipboard.writeText(code);
        ok = true;
      }
    } catch {
      ok = false;
    }
    setCopyStatus(ok ? "copied" : "failed");
    timerRef.current = window.setTimeout(() => {
      setCopyStatus("");
      timerRef.current = null;
    }, 2000);
  };

  return (
    <div className="message-code">
      <div className="message-code-header">
        <span>{language || "code"}</span>
        <span>
          <button
            type="button"
            className="message-code-copy"
            data-copied={copyStatus === "copied" ? "" : undefined}
            data-failed={copyStatus === "failed" ? "" : undefined}
            aria-label={language ? `Copy ${language} code` : "Copy code"}
            onClick={() => void handleCopy()}
          >
            {copyStatus === "copied" ? "Copied" : copyStatus === "failed" ? "Failed" : "Copy"}
          </button>
          <span className="highbay-visually-hidden" role="status">
            {copyStatus === "copied" ? "Copied" : copyStatus === "failed" ? "Copy failed" : ""}
          </span>
        </span>
      </div>
      <pre tabIndex={0}>
        <code>{code}</code>
      </pre>
    </div>
  );
}

// collectLinkDefinitions extracts reference-style link targets outside code fences.
function collectLinkDefinitions(lines: readonly string[]): {
  refs: Map<string, string>;
  defLines: Set<number>;
} {
  const refs = new Map<string, string>();
  const defLines = new Set<number>();
  let openFence: string | null = null;
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    if (openFence !== null) {
      if (closesFence(line, openFence)) openFence = null;
      continue;
    }
    const opened = opensFence(line);
    if (opened !== null) {
      openFence = opened.fence;
      continue;
    }
    const match = LINK_DEF_RE.exec(line);
    if (match !== null) {
      const label = match[1].trim().toLowerCase().replace(/\s+/g, " ");
      if (!refs.has(label)) refs.set(label, match[2]);
      defLines.add(i);
    }
  }
  return { refs, defLines };
}

// parseList collects a CommonMark list (tight or loose) with multi-block list
// items (continuation paragraphs, nested lists, blockquotes, and fenced code
// blocks indented inside an item) while stripping each item's content indent.
function parseList(
  lines: readonly string[],
  startIndex: number,
  baseIndent: number,
  stripComments: boolean,
): { list: ListNode; nextIndex: number } {
  const firstMatch = LIST_ITEM_RE.exec(lines[startIndex]);
  const ordered = firstMatch?.[3] !== undefined;
  const start = ordered && firstMatch?.[3] !== undefined ? Number(firstMatch[3]) : 1;
  const items: ListItemNode[] = [];
  let listLoose = false;
  let index = startIndex;

  while (index < lines.length) {
    const line = lines[index];
    if (line.trim() === "") {
      let look = index + 1;
      while (look < lines.length && lines[look].trim() === "") look++;
      const nextItem = look < lines.length ? LIST_ITEM_RE.exec(lines[look]) : null;
      if (
        nextItem !== null &&
        lineIndent(nextItem[1]) === baseIndent &&
        (nextItem[3] !== undefined) === ordered
      ) {
        listLoose = true;
        index = look;
        continue;
      }
      break;
    }
    const match = LIST_ITEM_RE.exec(line);
    if (match === null) break;
    const indent = lineIndent(match[1]);
    const itemOrdered = match[3] !== undefined;
    if (indent !== baseIndent || itemOrdered !== ordered) break;

    const afterMarkerCols = lineIndent(match[4]);
    const contentIndent = indent + match[2].length + (afterMarkerCols >= 5 ? 1 : afterMarkerCols);
    const firstBody = afterMarkerCols >= 5 ? " ".repeat(afterMarkerCols - 1) + match[5] : match[5];
    const rawLines: string[] = [firstBody];
    let itemLoose = false;
    let openFence: string | null = opensFence(firstBody)?.fence ?? null;
    index++;

    while (index < lines.length) {
      const nextLine = lines[index];
      if (openFence !== null) {
        const stripped = stripIndentColumns(nextLine, contentIndent);
        rawLines.push(stripped);
        if (closesFence(stripped, openFence)) openFence = null;
        index++;
        continue;
      }
      if (nextLine.trim() === "") {
        let look = index + 1;
        while (look < lines.length && lines[look].trim() === "") look++;
        if (look < lines.length && lineIndent(lines[look]) >= contentIndent) {
          itemLoose = true;
          rawLines.push("");
          index = look;
          continue;
        }
        break;
      }
      const nextIndent = lineIndent(nextLine);
      if (nextIndent >= contentIndent) {
        const stripped = stripIndentColumns(nextLine, contentIndent);
        rawLines.push(stripped);
        const opened = opensFence(stripped);
        if (opened !== null) openFence = opened.fence;
        index++;
        continue;
      }
      const siblingOrNested = LIST_ITEM_RE.exec(nextLine);
      if (siblingOrNested !== null) {
        if (nextIndent > baseIndent) {
          rawLines.push(stripIndentColumns(nextLine, Math.min(nextIndent, contentIndent)));
          index++;
          continue;
        }
        break;
      }
      if (nextIndent <= baseIndent && isMarkdownBlockStart(lines, index, stripComments)) {
        break;
      }
      // Lazy continuation line inside an open tight paragraph.
      rawLines.push(nextLine.trimStart());
      index++;
    }

    if (itemLoose) listLoose = true;
    items.push({ rawLines, loose: itemLoose });
  }

  return { list: { ordered, start, loose: listLoose, items }, nextIndex: index };
}

function renderLinesContent(
  lines: readonly string[],
  softBreak: "space" | "br",
  ctx: InlineContext,
): React.ReactNode {
  if (softBreak === "space") {
    // Split only on explicit CommonMark hard breaks (two+ trailing spaces or trailing backslash),
    // joining soft-wrapped prose lines with a space before inline parsing so emphasis/links can span lines.
    const segments: string[] = [];
    let current = "";
    for (let i = 0; i < lines.length; i++) {
      const raw = lines[i];
      const hardSlash = raw.endsWith("\\") && !raw.endsWith("\\\\");
      const hardSpaces = / {2,}$/.test(raw);
      const cleaned = hardSlash ? raw.slice(0, -1) : hardSpaces ? raw.replace(/ +$/, "") : raw.trimEnd();
      current = current === "" ? cleaned.trimStart() : current + " " + cleaned.trimStart();
      if (hardSlash || hardSpaces) {
        segments.push(current);
        current = "";
      }
    }
    if (current !== "" || segments.length === 0) segments.push(current);
    return segments.map((segment, segIdx) => (
      <React.Fragment key={String(segIdx)}>
        {segIdx > 0 ? <br /> : null}
        {renderInline(segment, ctx)}
      </React.Fragment>
    ));
  }
  return lines.map((line, lineIdx) => (
    <React.Fragment key={String(lineIdx)}>
      {lineIdx > 0 ? <br /> : null}
      {renderInline(line.replace(/ {2,}$/, ""), ctx)}
    </React.Fragment>
  ));
}

function renderListNode(
  node: ListNode,
  key: string,
  softBreak: "space" | "br",
  stripComments: boolean,
  ctx: InlineContext,
): React.ReactNode {
  const children = node.items.map((item, idx) => {
    const firstIsPlain = item.rawLines.length > 0 && !isMarkdownBlockStart(item.rawLines, 0, stripComments);
    const hasNestedBlock = item.loose || item.rawLines.some((l, i) =>
      i > 0 && (l.trim() === "" || isMarkdownBlockStart(item.rawLines, i, stripComments)),
    );
    if (!node.loose && firstIsPlain && !hasNestedBlock) {
      return <li key={String(idx)}>{renderLinesContent(item.rawLines, softBreak, ctx)}</li>;
    }
    // Render multi-block items recursively without top-level paragraph editing hooks.
    const nested = renderBlocks(item.rawLines, new Set<number>(), {
      softBreak,
      stripComments,
      ctx,
      wrapLooseParagraphs: node.loose || item.loose,
    });
    return <li key={String(idx)}>{nested}</li>;
  });
  if (node.ordered) {
    return (
      <ol key={key} start={node.start !== 1 ? node.start : undefined}>
        {children}
      </ol>
    );
  }
  return <ul key={key}>{children}</ul>;
}

interface RenderBlocksConfig {
  softBreak: "space" | "br";
  stripComments: boolean;
  ctx: InlineContext;
  heading?: MarkdownOptions["heading"];
  paragraph?: MarkdownOptions["paragraph"];
  wrapLooseParagraphs: boolean;
}

// renderBlocks converts normalized Markdown lines into safe React block elements.
function renderBlocks(
  lines: readonly string[],
  defLines: ReadonlySet<number>,
  cfg: RenderBlocksConfig,
): React.ReactNode[] {
  const { softBreak, stripComments, ctx } = cfg;
  const blocks: React.ReactNode[] = [];
  let index = 0;

  while (index < lines.length) {
    const line = lines[index];
    if (line.trim() === "" || defLines.has(index)) {
      index++;
      continue;
    }

    if (stripComments && isHtmlCommentStart(line)) {
      while (index < lines.length && !lines[index].includes("-->")) {
        index++;
      }
      if (index < lines.length) index++;
      continue;
    }

    // 4-space indented code block at block start (CommonMark §4.4).
    if (lineIndent(line) >= 4) {
      const codeLines: string[] = [];
      while (index < lines.length) {
        if (lines[index].trim() === "") {
          let look = index + 1;
          while (look < lines.length && lines[look].trim() === "") look++;
          if (look < lines.length && lineIndent(lines[look]) >= 4) {
            for (let b = index; b < look; b++) codeLines.push("");
            index = look;
            continue;
          }
          break;
        }
        if (lineIndent(lines[index]) < 4) break;
        codeLines.push(stripIndentColumns(lines[index], 4));
        index++;
      }
      blocks.push(<MarkdownCodeBlock key={"ind-" + index} language="" code={codeLines.join("\n")} />);
      continue;
    }

    const fence = opensFence(line);
    if (fence !== null) {
      const fenceIndent = lineIndent(line);
      const codeLines: string[] = [];
      index++;
      while (index < lines.length && !closesFence(lines[index], fence.fence)) {
        codeLines.push(fenceIndent > 0 ? stripIndentColumns(lines[index], fenceIndent) : lines[index]);
        index++;
      }
      if (index < lines.length) index++;
      blocks.push(
        <MarkdownCodeBlock key={"code-" + index} language={fence.lang} code={codeLines.join("\n")} />,
      );
      continue;
    }

    if (HR_RE.test(line)) {
      blocks.push(<hr key={"hr-" + index} />);
      index++;
      continue;
    }

    const imageLine = line.trim();
    if (ctx.image !== undefined && imageLine.startsWith("![")) {
      const close = findClosingBracket(imageLine, 1);
      const target = close < 0 ? null : findLinkDestination(imageLine, close + 1);
      if (target?.endIndex === imageLine.length) {
        const picture = ctx.image(imageLine.slice(2, close), target.dest, "image-" + index);
        if (picture !== undefined && picture !== null) {
          blocks.push(picture);
          index++;
          continue;
        }
      }
    }

    const headingMatch = ATX_HEADING_RE.exec(line);
    if (headingMatch !== null) {
      const key = "h-" + index;
      const headingText = headingMatch[2];
      const content = renderInline(headingText, ctx);
      blocks.push(
        cfg.heading === undefined ? (
          <p key={key} className="message-heading">
            <strong>{content}</strong>
          </p>
        ) : (
          cfg.heading(headingText, headingMatch[1].length, key, content, index)
        ),
      );
      index++;
      continue;
    }

    if (line.includes("|") && index + 1 < lines.length) {
      const alignments = parseTableAlignments(lines[index + 1]);
      if (alignments !== null) {
        const headers = splitGfmTableRow(line);
        if (headers.length === alignments.length && headers.length >= 2) {
          index += 2;
          const rows: string[][] = [];
          while (
            index < lines.length &&
            lines[index].trim() !== "" &&
            lines[index].includes("|") &&
            !isMarkdownBlockStart(lines, index, stripComments)
          ) {
            const parsedRow = splitGfmTableRow(lines[index]);
            while (parsedRow.length < headers.length) parsedRow.push("");
            rows.push(parsedRow.slice(0, headers.length));
            index++;
          }
          blocks.push(
            <div
              key={"tbl-" + index}
              className="message-table"
              role="region"
              aria-label="Message table"
              tabIndex={0}
            >
              <table>
                <thead>
                  <tr>
                    {headers.map((hdr, hIdx) => (
                      <th key={String(hIdx)} scope="col" data-align={alignments[hIdx]}>
                        {renderInline(hdr, ctx)}
                      </th>
                    ))}
                  </tr>
                </thead>
                {rows.length > 0 ? (
                  <tbody>
                    {rows.map((row, rIdx) => (
                      <tr key={String(rIdx)}>
                        {row.map((cell, cIdx) => (
                          <td key={String(cIdx)} data-align={alignments[cIdx]}>
                            {renderInline(cell, ctx)}
                          </td>
                        ))}
                      </tr>
                    ))}
                  </tbody>
                ) : null}
              </table>
            </div>,
          );
          continue;
        }
      }
    }

    if (/^ {0,3}>\s?/.test(line)) {
      const quoteLines: string[] = [];
      while (index < lines.length && /^ {0,3}>\s?/.test(lines[index])) {
        quoteLines.push(lines[index].replace(/^ {0,3}>\s?/, ""));
        index++;
      }
      blocks.push(
        <blockquote key={"q-" + index} className="message-markdown-quote">
          {renderLinesContent(quoteLines, softBreak, ctx)}
        </blockquote>,
      );
      continue;
    }

    const listMatch = LIST_ITEM_RE.exec(line);
    if (listMatch !== null) {
      const parsed = parseList(lines, index, lineIndent(listMatch[1]), stripComments);
      blocks.push(renderListNode(parsed.list, "list-" + index, softBreak, stripComments, ctx));
      index = parsed.nextIndex;
      continue;
    }

    // Setext heading: single non-empty line followed by === or ---
    if (index + 1 < lines.length) {
      const setextLevel = isSetextUnderline(lines[index + 1]);
      if (setextLevel !== null && !defLines.has(index + 1)) {
        const key = "h-" + index;
        const headingText = line.trim();
        const content = renderInline(headingText, ctx);
        blocks.push(
          cfg.heading === undefined ? (
            <p key={key} className="message-heading">
              <strong>{content}</strong>
            </p>
          ) : (
            cfg.heading(headingText, setextLevel, key, content, index)
          ),
        );
        index += 2;
        continue;
      }
    }

    const firstLine = index;
    const paragraphLines: string[] = [lines[index++]];
    while (
      index < lines.length &&
      lines[index].trim() !== "" &&
      !defLines.has(index) &&
      !isMarkdownBlockStart(lines, index, stripComments)
    ) {
      paragraphLines.push(lines[index++]);
    }
    const key = "p-" + index;
    const content = renderLinesContent(paragraphLines, softBreak, ctx);
    blocks.push(
      cfg.paragraph !== undefined ? (
        cfg.paragraph(firstLine, index, key, content)
      ) : cfg.wrapLooseParagraphs ? (
        <p key={key}>{content}</p>
      ) : (
        <React.Fragment key={key}>{content}</React.Fragment>
      ),
    );
  }

  return blocks;
}

// renderMessageMarkdown renders safe React elements for CommonMark / GFM blocks
// without injecting raw HTML.
export function renderMessageMarkdown(text: string, options?: MarkdownOptions): React.ReactNode {
  const normalized = text.replace(/\r\n/g, "\n");
  const lines = normalized.split("\n");
  const softBreak = options?.softBreak ?? "br";
  const stripComments = options?.stripHtmlComments === true;
  const { refs, defLines } = collectLinkDefinitions(lines);
  const ctx: InlineContext = { image: options?.image, link: options?.link, symbol: options?.symbol, refs };
  const blocks = renderBlocks(lines, defLines, {
    softBreak,
    stripComments,
    ctx,
    heading: options?.heading,
    paragraph: options?.paragraph,
    wrapLooseParagraphs: true,
  });

  return blocks.length > 0 ? blocks : text.trim() === "" ? null : <p>{text}</p>;
}

// findClosingBracket locates the matching unescaped ']' supporting nested brackets.
function findClosingBracket(line: string, openIndex: number): number {
  let depth = 0;
  for (let i = openIndex; i < line.length; i++) {
    if (line[i] === "\\" && i + 1 < line.length) {
      i++;
      continue;
    }
    if (line[i] === "`") {
      const close = line.indexOf("`", i + 1);
      if (close !== -1) i = close;
      continue;
    }
    if (line[i] === "[") depth++;
    else if (line[i] === "]") {
      depth--;
      if (depth === 0) return i;
    }
  }
  return -1;
}

// findLinkDestination parses an inline '(dest)' with balanced parentheses and optional title.
function findLinkDestination(line: string, openParen: number): { dest: string; endIndex: number } | null {
  if (line[openParen] !== "(") return null;
  let i = openParen + 1;
  while (i < line.length && (line[i] === " " || line[i] === "\t")) i++;
  if (i >= line.length) return null;
  let dest = "";
  if (line[i] === "<") {
    const closeAngle = line.indexOf(">", i + 1);
    if (closeAngle === -1) return null;
    dest = line.slice(i + 1, closeAngle);
    i = closeAngle + 1;
  } else {
    let parenDepth = 0;
    const start = i;
    while (i < line.length) {
      const ch = line[i];
      if (ch === "\\" && i + 1 < line.length) {
        i += 2;
        continue;
      }
      if (ch === "(") parenDepth++;
      else if (ch === ")") {
        if (parenDepth === 0) break;
        parenDepth--;
      } else if (ch === " " || ch === "\t") {
        break;
      }
      i++;
    }
    dest = line.slice(start, i).replace(/\\([()])/g, "$1");
  }
  while (i < line.length && (line[i] === " " || line[i] === "\t")) i++;
  // Skip optional quoted title before closing ')'
  if (i < line.length && (line[i] === '"' || line[i] === "'")) {
    const quote = line[i++];
    while (i < line.length && line[i] !== quote) {
      if (line[i] === "\\") i++;
      i++;
    }
    if (i < line.length) i++;
    while (i < line.length && (line[i] === " " || line[i] === "\t")) i++;
  }
  if (i >= line.length || line[i] !== ")" || dest === "") return null;
  return { dest, endIndex: i + 1 };
}

function isEscapablePunctuation(ch: string): boolean {
  return /^[!-/:-@\[-`{-~]$/.test(ch);
}

// parseMarkdownSymbolKind narrows a regex capture into a typed design symbol kind.
function parseMarkdownSymbolKind(raw: string): MarkdownSymbolKind | undefined {
  switch (raw) {
    case "service":
    case "method":
    case "flow":
    case "event":
    case "client":
      return raw;
    default:
      return undefined;
  }
}

// renderInline parses inline Markdown spans safely without HTML injection.
function renderInline(line: string, ctx: InlineContext, depth = 0): React.ReactNode[] {
  if (depth > 8) return [line];
  const nodes: React.ReactNode[] = [];
  let plain = "";
  let i = 0;
  let keyCounter = 0;
  const nextKey = (prefix: string) => `${prefix}-${depth}-${keyCounter++}`;
  const flushPlain = () => {
    if (plain !== "") {
      nodes.push(plain);
      plain = "";
    }
  };

  while (i < line.length) {
    const ch = line[i];

    // Decode character references as text, after channel mentions have been resolved.
    if (ch === "&") {
      const entity = /^(?:&amp;|&#(9|32|64);)/.exec(line.slice(i, i + 5));
      if (entity !== null) {
        plain += entity[1] === undefined ? "&" : String.fromCharCode(Number(entity[1]));
        i += entity[0].length;
        continue;
      }
    }

    // Backslash escape
    if (ch === "\\" && i + 1 < line.length && isEscapablePunctuation(line[i + 1])) {
      plain += line[i + 1];
      i += 2;
      continue;
    }

    // Inline code span (supports multi-backtick spans)
    if (ch === "`") {
      let ticks = 0;
      while (i + ticks < line.length && line[i + ticks] === "`") ticks++;
      const delimiter = "`".repeat(ticks);
      const close = line.indexOf(delimiter, i + ticks);
      if (close !== -1) {
        let content = line.slice(i + ticks, close);
        if (content.length >= 2 && content.startsWith(" ") && content.endsWith(" ") && content.trim() !== "") {
          content = content.slice(1, -1);
        }
        flushPlain();
        nodes.push(<code key={nextKey("c")}>{content}</code>);
        i = close + ticks;
        continue;
      }
      plain += delimiter;
      i += ticks;
      continue;
    }

    // @service: / @method: / @flow: / @event: / @client: design symbols
    if (ch === "@" && ctx.symbol !== undefined && (i === 0 || !/[\w/`]/.test(line[i - 1]))) {
      const symMatch = /^@(service|method|flow|event|client):([A-Za-z0-9_.-]*[A-Za-z0-9_-])/.exec(line.slice(i));
      if (symMatch !== null) {
        const kind = parseMarkdownSymbolKind(symMatch[1]);
        if (kind !== undefined) {
          flushPlain();
          const target = symMatch[2];
          nodes.push(ctx.symbol(kind, target, nextKey("sym")));
          i += symMatch[0].length;
          continue;
        }
      }
    }

    // Autolinks <https://...> / <http://...>
    if (ch === "<") {
      const autoMatch = /^<(https?:\/\/[^\s<>]+)>/.exec(line.slice(i));
      if (autoMatch !== null) {
        const url = autoMatch[1];
        flushPlain();
        nodes.push(
          <a key={nextKey("a")} href={url} target="_blank" rel="noopener noreferrer">
            {url}
          </a>,
        );
        i += autoMatch[0].length;
        continue;
      }
    }

    // Images ![alt](src): render safely as alt text without injecting arbitrary <img> URLs
    if (ch === "!" && line[i + 1] === "[") {
      const closeBracket = findClosingBracket(line, i + 1);
      if (closeBracket !== -1) {
        const destInfo = findLinkDestination(line, closeBracket + 1);
        if (destInfo !== null) {
          const alt = line.slice(i + 2, closeBracket).trim();
          flushPlain();
          if (alt !== "") nodes.push(<em key={nextKey("img")}>{alt}</em>);
          i = destInfo.endIndex;
          continue;
        }
      }
    }

    // Inline or reference-style links [label](dest) / [label][ref]
    if (ch === "[") {
      const closeBracket = findClosingBracket(line, i);
      if (closeBracket !== -1) {
        const labelText = line.slice(i + 1, closeBracket);
        let destination: string | undefined;
        let endIndex = -1;
        if (line[closeBracket + 1] === "(") {
          const destInfo = findLinkDestination(line, closeBracket + 1);
          if (destInfo !== null) {
            destination = destInfo.dest;
            endIndex = destInfo.endIndex;
          }
        } else if (line[closeBracket + 1] === "[") {
          const closeRef = findClosingBracket(line, closeBracket + 1);
          if (closeRef !== -1) {
            const refKey = (line.slice(closeBracket + 2, closeRef) || labelText).trim().toLowerCase().replace(/\s+/g, " ");
            if (ctx.refs.has(refKey)) {
              destination = ctx.refs.get(refKey);
              endIndex = closeRef + 1;
            }
          }
        } else {
          const refKey = labelText.trim().toLowerCase().replace(/\s+/g, " ");
          if (ctx.refs.has(refKey)) {
            destination = ctx.refs.get(refKey);
            endIndex = closeBracket + 1;
          }
        }
        if (destination !== undefined && endIndex !== -1) {
          const key = nextKey("a");
          const rendered = ctx.link?.(labelText, destination, key);
          if (rendered !== undefined) {
            flushPlain();
            nodes.push(rendered);
            i = endIndex;
            continue;
          }
          if (/^https?:\/\//.test(destination)) {
            flushPlain();
            nodes.push(
              <a key={key} href={destination} target="_blank" rel="noopener noreferrer">
                {renderInline(labelText, ctx, depth + 1)}
              </a>,
            );
            i = endIndex;
            continue;
          }
        }
      }
    }

    // Triple emphasis ***...*** or ___...___
    if ((line.startsWith("***", i) || (line.startsWith("___", i) && (i === 0 || !/\w/.test(line[i - 1])))) &&
      i + 3 < line.length && line[i + 3] !== " ") {
      const marker = line.slice(i, i + 3);
      const close = findEmphasisClose(line, i + 3, marker);
      if (close !== -1) {
        flushPlain();
        nodes.push(
          <strong key={nextKey("bi")}>
            <em>{renderInline(line.slice(i + 3, close), ctx, depth + 1)}</em>
          </strong>,
        );
        i = close + 3;
        continue;
      }
    }

    // Bold **...** or __...__
    if ((line.startsWith("**", i) || (line.startsWith("__", i) && (i === 0 || !/\w/.test(line[i - 1])))) &&
      i + 2 < line.length && line[i + 2] !== " ") {
      const marker = line.slice(i, i + 2);
      const close = findEmphasisClose(line, i + 2, marker);
      if (close !== -1) {
        flushPlain();
        nodes.push(<strong key={nextKey("b")}>{renderInline(line.slice(i + 2, close), ctx, depth + 1)}</strong>);
        i = close + 2;
        continue;
      }
    }

    // Italic *...* or _..._ (word-boundary guarded for '_' so snake_case identifiers stay literal)
    if (
      (ch === "*" && line[i + 1] !== "*") ||
      (ch === "_" && line[i + 1] !== "_" && (i === 0 || !/\w/.test(line[i - 1])))
    ) {
      if (i + 1 < line.length && line[i + 1] !== " ") {
        const close = findEmphasisClose(line, i + 1, ch);
        if (close !== -1) {
          flushPlain();
          nodes.push(<em key={nextKey("em")}>{renderInline(line.slice(i + 1, close), ctx, depth + 1)}</em>);
          i = close + 1;
          continue;
        }
      }
    }

    plain += ch;
    i++;
  }

  flushPlain();
  return nodes;
}

function findEmphasisClose(line: string, startIndex: number, marker: string): number {
  for (let i = startIndex; i <= line.length - marker.length; i++) {
    if (line[i] === "\\" && i + 1 < line.length) {
      i++;
      continue;
    }
    if (line[i] === "`") {
      const close = line.indexOf("`", i + 1);
      if (close !== -1) i = close;
      continue;
    }
    if (line.startsWith(marker, i) && line[i - 1] !== " ") {
      if (marker[0] === "_" && i + marker.length < line.length && /\w/.test(line[i + marker.length])) {
        continue;
      }
      if (marker.length === 1 && line[i + 1] === marker) {
        // Skip '**' while looking for single '*'
        i++;
        continue;
      }
      return i;
    }
  }
  return -1;
}
