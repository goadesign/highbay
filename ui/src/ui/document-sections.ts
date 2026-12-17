// Section ids of a design document. The document view and every link into a
// document name sections with these functions, so a link always lands on the
// heading the view renders.
import { documentLines, documentParts } from "../domain/document-text";
import { renderMessageMarkdown } from "./message-markdown";

// headingID follows Markdown's visible words when creating a section label.
export function headingID(heading: string): string {
  return heading.replace(/\[([^\]]+)\]\([^)]*\)/g, "$1").toLowerCase().trim()
    .replace(/[^\p{L}\p{N}\p{M}\s_-]/gu, "").replace(/\s+/g, "-");
}

// headingIDs returns the id maker for one pass over one document: given the
// document's headings in order, it adds a numeric suffix to a repeated id.
export function headingIDs(): (label: string) => string {
  const used = new Set<string>();
  return (label) => {
    const base = headingID(label);
    let id = base;
    for (let suffix = 1; used.has(id); suffix++) id = `${base}-${suffix}`;
    used.add(id);
    return id;
  };
}

// sectionAtLine names the section the document view shows around a 1-based
// line of a design document's Markdown: the last heading that starts at or
// before it, by the view's own heading pass. It names none for a line before
// the first heading, and none for a document with generated blocks, whose
// view may show evaluated text with other headings in their place.
export function sectionAtLine(markdown: string, line: number): string | undefined {
  if (documentParts(markdown).some((part) => part.kind === "generated")) return undefined;
  const lines = documentLines(markdown);
  const target = lines[line - 1]?.start;
  if (target === undefined) return undefined;
  const nextID = headingIDs();
  let section: string | undefined;
  renderMessageMarkdown(markdown, {
    softBreak: "space",
    stripHtmlComments: true,
    heading: (label, _level, _key, _content, headingLine) => {
      const id = nextID(label);
      if (lines[headingLine].start <= target) section = id;
      return null;
    },
  });
  return section;
}
