// The log keeps every received character and renders one reading section at
// a time. Search positions address the complete log, including other sections.

// This bounds one browser text layout, even when the capture consists of
// millions of short lines. It does not bound the retained or searchable text.
const sectionCharacters = 64 * 1024;

// CheckLogSection preserves the output and counts natural line breaks for
// estimating the space an offscreen section will occupy.
export interface CheckLogSection {
  text: string;
  lines: number;
}

// CheckLogMatch locates an exact match by its first character in the log.
export interface CheckLogMatch {
  page: number;
  offset: number;
}

// appendCheckOutput joins adjacent network pages at their original offsets
// and prefers a newline at a reading boundary. Appending never loses text.
export function appendCheckOutput(pages: readonly CheckLogSection[], text: string): readonly CheckLogSection[] {
  if (text === "") return pages;
  const next = pages.slice(0, -1);
  const tail = (pages.at(-1)?.text ?? "") + text;
  let start = 0;
  while (tail.length - start > sectionCharacters) {
    const limit = start + sectionCharacters;
    const newline = tail.lastIndexOf("\n", limit - 1);
    const boundary = tail.charCodeAt(limit - 1);
    const end = newline >= start ? newline + 1
      : boundary >= 0xd800 && boundary <= 0xdbff ? limit - 1 : limit;
    next.push(section(tail.slice(start, end)));
    start = end;
  }
  next.push(section(tail.slice(start)));
  return next;
}

// findCheckLogMatch scans the retained sections without joining them into a
// second copy of the log. It yields between groups when a large read would
// otherwise block interaction and wraps to the first match when needed.
export async function findCheckLogMatch(
  pages: readonly CheckLogSection[], query: string, start: CheckLogMatch, signal: AbortSignal,
): Promise<CheckLogMatch | null> {
  if (query === "" || signal.aborted) return null;
  let sliceStarted = performance.now();
  let first: CheckLogMatch | null = null;
  for (const page of pages.keys()) {
    const index = findInSection(pages, page, query, 0);
    if (index !== -1) {
      first ??= { page, offset: index };
      if (page > start.page) return { page, offset: index };
      if (page === start.page) {
        const after = index >= start.offset ? index : findInSection(pages, page, query, start.offset);
        if (after !== -1) return { page, offset: after };
      }
    }
    if (performance.now() - sliceStarted > 8) {
      await new Promise<void>((resolve) => setTimeout(resolve, 0));
      if (signal.aborted) return null;
      sliceStarted = performance.now();
    }
  }
  return first;
}

// section counts only line breaks. Its caller derives visual wrapping from
// the pane width without changing the retained text.
function section(text: string): CheckLogSection {
  let lines = 1;
  for (let start = text.indexOf("\n"); start !== -1; start = text.indexOf("\n", start + 1)) lines += 1;
  return { text, lines };
}

// findInSection checks the section and its join to following sections.
// A boundary match is owned by the section containing its first character.
function findInSection(pages: readonly CheckLogSection[], page: number, query: string, from: number): number {
  const { text } = pages[page];
  const direct = text.indexOf(query, from);
  if (direct !== -1 || query.length === 1 || page === pages.length - 1 || from >= text.length) return direct;
  const start = Math.max(from, text.length - query.length + 1);
  let joined = text.slice(start);
  const prefixLength = joined.length;
  for (let next = page + 1; next < pages.length && joined.length < prefixLength + query.length - 1; next += 1) {
    joined += pages[next].text.slice(0, prefixLength + query.length - 1 - joined.length);
  }
  const across = joined.indexOf(query);
  return across !== -1 && across < prefixLength ? start + across : -1;
}
