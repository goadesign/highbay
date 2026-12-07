// Channel Markdown renders text without injecting author-controlled HTML.
import React, { useEffect, useRef, useState } from "react";

interface MarkdownOptions {
  heading?: (text: string, level: number, key: string, content: React.ReactNode) => React.ReactNode;
  link?: (text: string, destination: string, key: string) => React.ReactNode;
  paragraph?: (firstLine: number, pastLastLine: number, key: string, content: React.ReactNode) => React.ReactNode;
}

function isGfmTableDelimiter(line: string): boolean {
  const trimmed = line.trim();
  if (!trimmed.includes("|") && !trimmed.includes("-")) {
    return false;
  }
  const cells = splitGfmTableRow(trimmed);
  return cells.length >= 2 && cells.every((cell) => /^:?-{3,}:?$/.test(cell.trim()));
}

function splitGfmTableRow(line: string): string[] {
  let trimmed = line.trim();
  if (trimmed.startsWith("|")) {
    trimmed = trimmed.slice(1);
  }
  if (trimmed.endsWith("|") && !trimmed.endsWith("\\|")) {
    trimmed = trimmed.slice(0, -1);
  }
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

function isMarkdownBlockStart(lines: readonly string[], index: number): boolean {
  const line = lines[index];
  if (
    /^(`{3,}|~{3,})/.test(line) ||
    /^(#{1,4})\s+\S/.test(line) ||
    /^[-*]\s+/.test(line) ||
    /^\d+\.\s+/.test(line) ||
    /^>\s?/.test(line) ||
    /^(?:---+|\*\*\*+)\s*$/.test(line.trim())
  ) {
    return true;
  }
  return (
    line.includes("|") &&
    index + 1 < lines.length &&
    isGfmTableDelimiter(lines[index + 1]) &&
    splitGfmTableRow(line).length === splitGfmTableRow(lines[index + 1]).length
  );
}

// MarkdownCodeBlock renders a fenced code block with language label and accessible Copy button.
function MarkdownCodeBlock({ language, code }: { language: string; code: string }) {
  const [copyStatus, setCopyStatus] = useState<"" | "copied" | "failed">("");
  const timerRef = useRef<number | null>(null);

  useEffect(() => {
    return () => {
      if (timerRef.current !== null) {
        window.clearTimeout(timerRef.current);
      }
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
      <pre  tabIndex={0}>
        <code>{code}</code>
      </pre>
    </div>
  );
}

// renderMessageMarkdown renders safe React elements for CommonMark / GFM blocks
// (headings, lists, blockquotes, tables, horizontal rules, and fenced code blocks)
// without injecting raw HTML.
export function renderMessageMarkdown(text: string, options?: MarkdownOptions): React.ReactNode {
  const normalized = text.replace(/\r\n/g, "\n");
  const blocks: React.ReactNode[] = [];
  const lines = normalized.split("\n");
  const inline = (line: string) => renderInline(line, options?.link);
  let index = 0;

  while (index < lines.length) {
    const line = lines[index];
    if (line.trim() === "") {
      index++;
      continue;
    }

    const fenceMatch = /^(`{3,}|~{3,})([^\n`]*)$/.exec(line);
    if (fenceMatch !== null) {
      const fence = fenceMatch[1];
      const lang = fenceMatch[2].trim();
      const codeLines: string[] = [];
      index++;
      while (
        index < lines.length &&
        !closesFence(lines[index], fence)
      ) {
        codeLines.push(lines[index]);
        index++;
      }
      if (index < lines.length) {
        index++;
      }
      blocks.push(
        <MarkdownCodeBlock
          key={"code-" + index}
          language={lang}
          code={codeLines.join("\n")}
        />
      );
      continue;
    }

    if (/^(?:---+|\*\*\*+)\s*$/.test(line.trim())) {
      blocks.push(<hr key={"hr-" + index}  />);
      index++;
      continue;
    }

    const headingMatch = /^(#{1,4})\s+(\S.*)$/.exec(line);
    if (headingMatch !== null) {
      const key = "h-" + index;
      const content = inline(headingMatch[2]);
      blocks.push(options?.heading === undefined ? <p key={key} className="message-heading">
        <strong>{content}</strong>
      </p> : options.heading(headingMatch[2], headingMatch[1].length, key, content));
      index++;
      continue;
    }

    if (
      line.includes("|") &&
      index + 1 < lines.length &&
      isGfmTableDelimiter(lines[index + 1])
    ) {
      const headers = splitGfmTableRow(line);
      const delimCells = splitGfmTableRow(lines[index + 1]);
      if (headers.length === delimCells.length && headers.length >= 2) {
        index += 2;
        const rows: string[][] = [];
        while (
          index < lines.length &&
          lines[index].trim() !== "" &&
          lines[index].includes("|") &&
          !/^(`{3,}|~{3,})/.test(lines[index])
        ) {
          const parsedRow = splitGfmTableRow(lines[index]);
          while (parsedRow.length < headers.length) {
            parsedRow.push("");
          }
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
                    <th key={String(hIdx)} scope="col">
                      {inline(hdr)}
                    </th>
                  ))}
                </tr>
              </thead>
              {rows.length > 0 ? (
                <tbody>
                  {rows.map((row, rIdx) => (
                    <tr key={String(rIdx)}>
                      {row.map((cell, cIdx) => (
                        <td key={String(cIdx)}>{inline(cell)}</td>
                      ))}
                    </tr>
                  ))}
                </tbody>
              ) : null}
            </table>
          </div>
        );
        continue;
      }
    }

    if (/^>\s?/.test(line)) {
      const quoteLines: string[] = [];
      while (index < lines.length && /^>\s?/.test(lines[index])) {
        quoteLines.push(lines[index].replace(/^>\s?/, ""));
        index++;
      }
      blocks.push(
        <blockquote key={"q-" + index} className="message-markdown-quote">
          {quoteLines.map((qLine, qIdx) => (
            <React.Fragment key={String(qIdx)}>
              {qIdx > 0 ? <br /> : null}
              {inline(qLine)}
            </React.Fragment>
          ))}
        </blockquote>
      );
      continue;
    }

    if (/^[-*]\s+/.test(line)) {
      const items: string[] = [];
      while (index < lines.length && /^[-*]\s+/.test(lines[index])) {
        items.push(lines[index].replace(/^[-*]\s+/, ""));
        index++;
      }
      blocks.push(
        <ul key={"ul-" + index} >
          {items.map((item, itemIdx) => (
            <li key={String(itemIdx)}>{inline(item)}</li>
          ))}
        </ul>
      );
      continue;
    }

    if (/^\d+\.\s+/.test(line)) {
      const items: string[] = [];
      while (index < lines.length && /^\d+\.\s+/.test(lines[index])) {
        items.push(lines[index].replace(/^\d+\.\s+/, ""));
        index++;
      }
      blocks.push(
        <ol key={"ol-" + index} >
          {items.map((item, itemIdx) => (
            <li key={String(itemIdx)}>{inline(item)}</li>
          ))}
        </ol>
      );
      continue;
    }

    const firstLine = index;
    const paragraphLines: string[] = [lines[index++]];
    while (
      index < lines.length &&
      lines[index].trim() !== "" &&
      !isMarkdownBlockStart(lines, index)
    ) {
      paragraphLines.push(lines[index++]);
    }
    const key = "p-" + index;
    const content = paragraphLines.map((pLine, pIdx) => (
      <React.Fragment key={String(pIdx)}>
        {pIdx > 0 ? <br /> : null}
        {inline(pLine)}
      </React.Fragment>
    ));
    blocks.push(options?.paragraph === undefined ? <p key={key}>{content}</p> : options.paragraph(firstLine, index, key, content));
  }

  return blocks.length > 0 ? blocks : <p>{text}</p>;
}

// renderInline keeps literal text as React text and links only to HTTP(S).
function renderInline(line: string, link: MarkdownOptions["link"]): React.ReactNode[] {
  const nodes: React.ReactNode[] = [];
  const tokenPattern = link === undefined ? /(`[^`]+`|\*\*[^*]+\*\*|\[([^\]]+)\]\((https?:\/\/[^\s)]+)\))/g :
    /(`[^`]+`|\*\*[^*]+\*\*|\[([^\]]+)\]\(([^\s)]+)\))/g;
  let lastIndex = 0;
  let match: RegExpExecArray | null;

  while ((match = tokenPattern.exec(line)) !== null) {
    if (match.index > lastIndex) {
      nodes.push(line.slice(lastIndex, match.index));
    }
    const token = match[0];
    if (token.startsWith("`") && token.endsWith("`")) {
      nodes.push(
        <code key={"c-" + match.index} >
          {token.slice(1, -1)}
        </code>
      );
    } else if (token.startsWith("**") && token.endsWith("**")) {
      nodes.push(<strong key={"b-" + match.index}>{token.slice(2, -2)}</strong>);
    } else if (match[2] !== undefined && match[3] !== undefined) {
      const key = "a-" + match.index;
      nodes.push(link?.(match[2], match[3], key) ?? (/^https?:\/\//.test(match[3]) ? (
        <a
          key={key}
          href={match[3]}
          target="_blank"
          rel="noopener noreferrer"

        >
          {match[2]}
        </a>
      ) : token));
    } else {
      nodes.push(token);
    }
    lastIndex = match.index + token.length;
  }
  if (lastIndex < line.length) {
    nodes.push(line.slice(lastIndex));
  }
  return nodes;
}

// closesFence matches only a closing run of the opening fence's character.
function closesFence(line: string, fence: string): boolean {
  const value = line.trimEnd();
  return value.length >= fence.length && Array.from(value).every((character) => character === fence[0]);
}
