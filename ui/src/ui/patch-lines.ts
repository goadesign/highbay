// Patch lines: one reading of unified diff text for every view that shows a
// patch, whether a whole patch with file headers or one file's hunks. A hunk
// header such as "@@ -12,3 +12,4 @@" says how many old and new lines follow,
// and the lines inside a hunk are read by that count, never by their text:
// an added line that reads "+++ b/x" or a removed one that reads "--- a/x"
// keeps its change mark, and no line inside a hunk is taken for a file
// header. Each line keeps its exact text, so SourceCode copies the patch back.

import type { SourceCodeLine, SourceLineMark } from "./source-code";

// PatchLineKind is the role of one line of unified diff text:
//   - header: a line outside every hunk, such as "diff --git", "index",
//     "--- a/x" or "+++ b/x";
//   - hunk: a hunk header;
//   - added, removed, context: a line its hunk counts;
//   - note: "\ No newline at end of file", which a hunk does not count.
export type PatchLineKind = "header" | "hunk" | "added" | "removed" | "context" | "note";

// PatchLine is one line of a patch, ready for SourceCode, with its role.
export interface PatchLine extends SourceCodeLine {
  kind: PatchLineKind;
}

// PatchText is a patch split into lines without their newlines, and whether
// its last line ends with one.
export interface PatchText {
  lines: PatchLine[];
  finalNewline: boolean;
}

// hunkHeader reads a hunk header's old and new line counts; an omitted count is 1.
const hunkHeader = /^@@ -\d+(?:,(\d+))? \+\d+(?:,(\d+))? @@/;

// patchMarks is the SourceCode mark each role shows.
const patchMarks: Partial<Record<PatchLineKind, SourceLineMark>> = { hunk: "hunk", added: "added", removed: "removed" };

// patchLines reads unified diff text into SourceCode lines with their roles.
export function patchLines(text: string): PatchText {
  const finalNewline = text.endsWith("\n");
  const texts = text.split("\n");
  if (finalNewline) texts.pop();
  // oldLeft and newLeft count the lines the current hunk still holds.
  let oldLeft = 0;
  let newLeft = 0;
  const lines = texts.map((line): PatchLine => {
    let kind: PatchLineKind;
    if (oldLeft > 0 || newLeft > 0) {
      if (line.startsWith("\\")) {
        kind = "note";
      } else if (line.startsWith("+")) {
        kind = "added";
        newLeft = Math.max(0, newLeft - 1);
      } else if (line.startsWith("-")) {
        kind = "removed";
        oldLeft = Math.max(0, oldLeft - 1);
      } else {
        kind = "context";
        oldLeft = Math.max(0, oldLeft - 1);
        newLeft = Math.max(0, newLeft - 1);
      }
    } else {
      const counts = hunkHeader.exec(line);
      if (counts !== null) {
        kind = "hunk";
        oldLeft = Number(counts[1] ?? "1");
        newLeft = Number(counts[2] ?? "1");
      } else {
        kind = line.startsWith("\\") ? "note" : "header";
      }
    }
    const mark = patchMarks[kind];
    return mark === undefined ? { text: line, kind } : { text: line, kind, mark };
  });
  return { lines, finalNewline };
}
