/** A document part identifies the exact range displayed in the selected file. */
export type DocumentPart =
  | { kind: "authored"; start: number; end: number }
  | { kind: "generated"; start: number; end: number; contentStart: number; contentEnd: number };

type GeneratedPart = Extract<DocumentPart, { kind: "generated" }>;

/**
 * documentParts separates read-only generated blocks from authored Markdown.
 * Ranges refer to the original string so editing an authored part leaves
 * the generator's markers, text, and line endings intact.
 */
export function documentParts(markdown: string): DocumentPart[] {
  const parts: DocumentPart[] = [];
  let authoredStart = 0;
  let generated: { start: number; contentStart: number } | undefined;
  let fence: string | undefined;
  for (const { start, end, next } of documentLines(markdown)) {
    const text = markdown.slice(start, end);
    const delimiter = /^ {0,3}(\x60{3,}|~{3,})(.*)$/.exec(text);
    if (fence !== undefined) {
      if (delimiter?.[1][0] === fence[0] && delimiter[1].length >= fence.length && delimiter[2].trim() === "") {
        fence = undefined;
      }
      continue;
    }
    if (delimiter !== null) {
      fence = delimiter[1];
      continue;
    }
    if (generated === undefined && /^[ \t]*<!--[ \t]*highbay:generated(?:[ \t]+.*?)?-->[ \t]*$/.test(text)) {
      if (start > authoredStart) parts.push({ kind: "authored", start: authoredStart, end: start });
      generated = { start, contentStart: next };
    } else if (generated !== undefined && /^[ \t]*<!--[ \t]*\/highbay:generated[ \t]*-->[ \t]*$/.test(text)) {
      parts.push({ kind: "generated", ...generated, end: next, contentEnd: start });
      generated = undefined;
      authoredStart = next;
    }
  }
  if (generated !== undefined) {
    parts.push({ kind: "generated", ...generated, end: markdown.length, contentEnd: markdown.length });
  } else if (authoredStart < markdown.length || parts.length === 0) {
    parts.push({ kind: "authored", start: authoredStart, end: markdown.length });
  }
  return parts;
}

/** documentLines locates each physical line before and after its line ending. */
export function documentLines(text: string) {
  return Array.from(text.matchAll(/[^\n]*\n|[^\n]+$/g), (line) => ({
    start: line.index,
    end: line.index + line[0].replace(/\r?\n$/, "").length,
    next: line.index + line[0].length,
  }));
}

/** generatedParts returns generated blocks in the order rendered in the file. */
export function generatedParts(markdown: string): GeneratedPart[] {
  return documentParts(markdown).filter((part) => part.kind === "generated");
}

/** matchingGeneratedMarkers checks whether two versions give each generated block the same place. */
export function matchingGeneratedMarkers(evaluated: string, edited: string): boolean {
  const original = generatedParts(evaluated);
  const current = generatedParts(edited);
  return original.length === current.length && original.every((part, index) => {
    const revision = current[index];
    return evaluated.slice(part.start, part.contentStart).trim() === edited.slice(revision.start, revision.contentStart).trim() &&
      evaluated.slice(part.contentEnd, part.end).trim() === edited.slice(revision.contentEnd, revision.end).trim();
  });
}

/** firstChangedCharacter finds where an accepted document starts to differ from the evaluated text. */
export function firstChangedCharacter(before: string, after: string): number {
  const last = Math.min(before.length, after.length);
  let offset = 0;
  while (offset < last && before[offset] === after[offset]) offset++;
  return offset;
}

/** relativeDocumentPath produces the same repository link the Markdown reader follows. */
export function relativeDocumentPath(from: string, to: string): string {
  const directory = from.split("/").slice(0, -1);
  const target = to.split("/");
  let common = 0;
  while (common < directory.length && directory[common] === target[common]) common++;
  return "../".repeat(directory.length - common) + target.slice(common)
    .map((segment) => encodeURIComponent(segment).replaceAll("(", "%28").replaceAll(")", "%29")).join("/");
}
