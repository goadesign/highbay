// SavedPatch shows a saved unified diff, the full changes of a repair or a
// cleanup, in the shared code view: one section per file, whose path stays
// above its lines while they scroll, or Raw, the loaded text exactly as saved.
// While more pages remain, a line cut by the page boundary waits for the next
// page, so a file never shows half a line and a hunk is never misread.
import React, { useId, useState } from "react";
import { PillSwitch, SourceCode, patchLines } from "../../ui";

// SavedPatchFile is one file of the patch: its "diff --git" line, the path
// read from it when the line names one file, and the lines after it.
interface SavedPatchFile {
  header: string | undefined;
  path: string | undefined;
  lines: ReturnType<typeof patchLines>["lines"];
  finalNewline: boolean;
}

// fileHeader starts each file of a patch Git wrote. Only a line outside every
// hunk counts, so an added line with the same text never starts a file.
const fileHeader = "diff --git ";

// SavedPatch renders the loaded pages of one saved patch. title names the
// whole patch for assistive technology; complete says no page remains.
export function SavedPatch({ title, text, complete }: { title: string; text: string; complete: boolean }) {
  const id = useId();
  const [view, setView] = useState<"files" | "raw">("files");
  const raw = view === "raw" ? patchLines(text) : undefined;
  return (
    <div className="saved-patch">
      <PillSwitch label="Show the changes" options={[
        { key: "files", label: "Files", selected: view === "files", onSelect: () => setView("files") },
        { key: "raw", label: "Raw", selected: view === "raw", onSelect: () => setView("raw") },
      ]} />
      {raw !== undefined ? <SourceCode label={title} lines={raw.lines} finalNewline={raw.finalNewline} /> : (
        patchFiles(complete ? text : text.slice(0, text.lastIndexOf("\n") + 1)).map((file, index) => {
          const name = file.path ?? file.header;
          return (
            <section key={index} className="saved-patch-file" aria-labelledby={name === undefined ? undefined : `${id}-${index}`}>
              {name === undefined ? null : <h3 id={`${id}-${index}`} className="saved-patch-path"><code>{name}</code></h3>}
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
// Lines before the first one form a file with no header.
function patchFiles(text: string): SavedPatchFile[] {
  const { lines, finalNewline } = patchLines(text);
  const files: SavedPatchFile[] = [];
  for (const line of lines) {
    if (line.kind === "header" && line.text.startsWith(fileHeader)) {
      files.push({ header: line.text, path: patchFilePath(line.text.slice(fileHeader.length)), lines: [], finalNewline: true });
      continue;
    }
    if (files.length === 0) files.push({ header: undefined, path: undefined, lines: [], finalNewline: true });
    files[files.length - 1].lines.push(line);
  }
  if (files.length > 0) files[files.length - 1].finalNewline = finalNewline;
  return files.filter((file) => file.header !== undefined || file.lines.length > 0);
}

// patchFilePath reads the path from the rest of a "diff --git" line. Highbay
// saves patches without rename detection, so both sides name the same file.
// Each side carries Git's one-letter prefix ("a/", "b/") unless the
// repository's settings drop it, and C-style quotes when the name needs them.
// It returns undefined when the line does not name one file twice, or names
// it ambiguously, and the section then shows the line itself.
function patchFilePath(sides: string): string | undefined {
  const pairs: [string, string][] = [];
  if (sides.startsWith("\"")) {
    const left = unquoteGitPath(sides);
    if (left === undefined || sides[left.end] !== " ") return undefined;
    const right = unquoteGitPath(sides.slice(left.end + 1));
    if (right === undefined || left.end + 1 + right.end !== sides.length) return undefined;
    pairs.push([left.path, right.path]);
  } else {
    for (let at = sides.indexOf(" "); at >= 0; at = sides.indexOf(" ", at + 1)) {
      pairs.push([sides.slice(0, at), sides.slice(at + 1)]);
    }
  }
  const prefixed = /^[a-z]\//;
  const found = new Set<string>();
  for (const [left, right] of pairs) {
    if (prefixed.test(left) && prefixed.test(right) && left.slice(2) === right.slice(2)) found.add(left.slice(2));
    if (left === right) found.add(left);
  }
  return found.size === 1 ? [...found][0] : undefined;
}

// unquoteGitPath reads one C-style quoted path at the start of text, as Git
// writes names with unusual bytes, and decodes its octal escapes as UTF-8.
function unquoteGitPath(text: string): { path: string; end: number } | undefined {
  const escapes: Record<string, number> = { a: 7, b: 8, t: 9, n: 10, v: 11, f: 12, r: 13, "\"": 34, "\\": 92 };
  const bytes: number[] = [];
  const encoder = new TextEncoder();
  for (let at = 1; at < text.length; at++) {
    const char = text[at];
    if (char === "\"") return { path: new TextDecoder().decode(new Uint8Array(bytes)), end: at + 1 };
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
    const octal = /^[0-7]{3}/.exec(text.slice(at + 1, at + 4));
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
