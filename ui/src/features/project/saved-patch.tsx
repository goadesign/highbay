// SavedPatch shows a saved unified diff, the full changes of a repair or a
// cleanup, in the shared code view: one section per file, whose path stays
// above its lines while they scroll, or Raw, the loaded pages as they arrived.
// Git names files from the repository root. When the server proves the
// diff's fixed format, each heading names its file from the checked module,
// as the review's lists do, and opens it when the candidate saved that exact
// path. A diff an earlier build saved keeps the line Git wrote as its heading.
// While more pages remain, a line cut by the page boundary waits for the next
// page, so a file never shows half a line and a hunk is never misread.
import React, { useId, useState } from "react";
import { displayFilePath, moduleFilePath } from "../../domain/file-paths";
import type { RepairDiffState } from "../../domain/test-repair";
import { LinkButton, PillSwitch, SourceCode, patchLines } from "../../ui";

// SavedPatchFile is one file of the patch: its "diff --git" line, the path
// it names in the fixed format, and the lines after it.
interface SavedPatchFile {
  header: string | undefined;
  path: string | undefined;
  lines: ReturnType<typeof patchLines>["lines"];
  finalNewline: boolean;
}

// fileHeader starts each file of a patch Git wrote. Only a line outside every
// hunk counts, so an added line with the same text never starts a file.
const fileHeader = "diff --git ";

// A heading keeps the exact Git tokens so only matching text markers can be omitted.
interface SavedPatchHeading {
  name: string;
  before: string;
  after: string;
}

// Ordinary index lines show blob hashes with at most the default regular mode.
const ordinaryIndexHeader = /^index [0-9a-f]{4,64}\.\.[0-9a-f]{4,64}(?: 100644)?$/;

interface SavedPatchProps {
  // title names the whole patch for assistive technology.
  title: string;
  text: string;
  // complete says no page remains.
  complete: boolean;
  // fileNames gives the checked module's folder, "." for the repository root,
  // and whether each "diff --git" line names its file exactly.
  fileNames: NonNullable<RepairDiffState["fileNames"]>;
  // files are the module-relative paths the candidate saved, which can open.
  files: ReadonlySet<string>;
  onOpenFile: (path: string) => void;
}

// SavedPatch renders the loaded pages of one saved patch.
export function SavedPatch({ title, text, complete, fileNames, files, onOpenFile }: SavedPatchProps) {
  const id = useId();
  const [view, setView] = useState<"files" | "raw">("files");
  const raw = view === "raw" ? patchLines(text) : undefined;
  const loaded = complete ? text : text.slice(0, text.lastIndexOf("\n") + 1);
  return (
    <div className="saved-patch">
      <PillSwitch label="Show the changes" options={[
        { key: "files", label: "Files", selected: view === "files", onSelect: () => setView("files") },
        { key: "raw", label: "Raw", selected: view === "raw", onSelect: () => setView("raw") },
      ]} />
      {raw !== undefined ? <SourceCode label={title} lines={raw.lines} finalNewline={raw.finalNewline} /> : (
        patchFiles(loaded, fileNames.headings === "exact").map((file, index) => {
          const modulePath = file.path === undefined ? undefined : moduleFilePath(file.path, fileNames.moduleDirectory);
          const openable = modulePath !== undefined && files.has(modulePath) ? modulePath : undefined;
          const name = file.path === undefined ? file.header : displayFilePath(modulePath ?? file.path);
          return (
            <section key={index} className="saved-patch-file" aria-labelledby={name === undefined ? undefined : `${id}-${index}`}>
              {name === undefined ? null : (
                <h3 id={`${id}-${index}`} className="saved-patch-path">
                  {openable === undefined ? <code>{name}</code> : (
                    <LinkButton variant="text" data-patch-file={openable} onClick={(event) => {
                      event.currentTarget.focus({ preventScroll: true });
                      onOpenFile(openable);
                    }}>
                      <code>{name}</code>
                    </LinkButton>
                  )}
                </h3>
              )}
              {file.lines.length === 0 ? null : (
                <SourceCode label={name ?? title} lines={file.lines} finalNewline={file.finalNewline} />
              )}
            </section>
          );
        })
      )}
    </div>
  );
}

// patchFiles splits complete patch lines into files at each "diff --git" line.
// Lines before the first one form a file with no header. Only exact headings
// name their files; otherwise every file keeps all of its lines.
function patchFiles(text: string, exact: boolean): SavedPatchFile[] {
  const { lines, finalNewline } = patchLines(text);
  const files: SavedPatchFile[] = [];
  let preamble: SavedPatchHeading | undefined;
  for (const line of lines) {
    if (line.kind === "header" && line.text.startsWith(fileHeader)) {
      preamble = exact ? patchFileHeading(line.text.slice(fileHeader.length)) : undefined;
      files.push({ header: line.text, path: preamble?.name, lines: [], finalNewline: true });
      continue;
    }
    if (line.kind !== "header" || line.text === "GIT binary patch") preamble = undefined;
    if (preamble !== undefined && redundantFileHeader(line.text, preamble)) continue;
    if (files.length === 0) files.push({ header: undefined, path: undefined, lines: [], finalNewline: true });
    files[files.length - 1].lines.push(line);
  }
  if (files.length > 0) files[files.length - 1].finalNewline = finalNewline;
  return files.filter((file) => file.header !== undefined || file.lines.length > 0);
}

// redundantFileHeader omits only ordinary hashes and the markers that
// repeat the path in a known heading. Git can add a separator tab to a marker.
function redundantFileHeader(text: string, heading: SavedPatchHeading): boolean {
  const marker = text.endsWith("\t") ? text.slice(0, -1) : text;
  return ordinaryIndexHeader.test(text) ||
    (heading.before !== "/dev/null" && marker === "--- " + heading.before) ||
    (heading.after !== "/dev/null" && marker === "+++ " + heading.after);
}

// patchFileHeading reads the path from a "diff --git" line in the fixed
// format: "a/<path> b/<path>", both sides quoted when the name has unusual
// bytes. Unquoted sides have the same length, so only the middle space splits them.
function patchFileHeading(sides: string): SavedPatchHeading | undefined {
  let left: string, right: string, before: string, after: string;
  if (sides.startsWith("\"")) {
    const quotedLeft = unquoteGitPath(sides);
    if (quotedLeft === undefined || sides[quotedLeft.end] !== " ") return undefined;
    before = sides.slice(0, quotedLeft.end);
    after = sides.slice(quotedLeft.end + 1);
    const quotedRight = after.startsWith("\"") ? unquoteGitPath(after) : undefined;
    if (quotedRight === undefined || quotedRight.end !== after.length) return undefined;
    left = quotedLeft.path;
    right = quotedRight.path;
  } else {
    const middle = (sides.length - 1) / 2;
    if (!Number.isInteger(middle) || sides[middle] !== " ") return undefined;
    left = before = sides.slice(0, middle);
    right = after = sides.slice(middle + 1);
  }
  const name = left.slice(2);
  return left.startsWith("a/") && right === "b/" + name && name !== "" ? { name, before, after } : undefined;
}

// unquoteGitPath reads one C-style quoted path at the start of text, as Git
// writes names with unusual bytes, and decodes its octal escapes as UTF-8.
function unquoteGitPath(text: string): { path: string; end: number } | undefined {
  const escapes: Record<string, number> = { a: 7, b: 8, t: 9, n: 10, v: 11, f: 12, r: 13, "\"": 34, "\\": 92 };
  const bytes: number[] = [];
  const encoder = new TextEncoder();
  for (let at = 1; at < text.length; at++) {
    const char = text[at];
    if (char === "\"") {
      try {
        const path = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(new Uint8Array(bytes));
        return { path, end: at + 1 };
      } catch {
        // Keep the original Git header when these bytes cannot name a Unicode path.
        return undefined;
      }
    }
    if (char !== "\\") {
      // Encode the whole literal run so a non-BMP character keeps both halves.
      let end = at + 1;
      while (end < text.length && text[end] !== "\"" && text[end] !== "\\") {
        end++;
      }
      bytes.push(...encoder.encode(text.slice(at, end)));
      at = end - 1;
      continue;
    }
    const next = text[at + 1] ?? "";
    const octal = /^[0-3][0-7]{2}/.exec(text.slice(at + 1, at + 4));
    if (octal !== null) {
      bytes.push(parseInt(octal[0], 8));
      at += 3;
    } else if (next in escapes) {
      bytes.push(escapes[next]);
      at += 1;
    } else {
      return undefined;
    }
  }
  return undefined;
}
