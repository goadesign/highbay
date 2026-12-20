// The browser history entry for a document link holds the reader's place.
interface DocumentReadingPlace {
  file: string;
  href: string;
  occurrence: number;
  scroll: number[];
  pageTop: number;
}

let returning: DocumentReadingPlace | undefined;

// documentReadingPlace records the activated link and its visible reading position.
export function documentReadingPlace(destination: string): DocumentReadingPlace | undefined {
  const link = document.activeElement;
  if (!(link instanceof HTMLAnchorElement) || !link.hasAttribute("data-document-link")) return undefined;
  if (link.href !== new URL(destination, window.location.href).href) return undefined;
  const region = link.closest<HTMLElement>("[data-document-reading-file]");
  const file = region?.dataset.documentReadingFile;
  if (region === null || file === undefined) return undefined;
  const href = readingDestination(link.href);
  const links = linksTo(region, href);
  return {
    file, href, occurrence: links.indexOf(link),
    scroll: scrollingParents(link).map((element) => element.scrollTop),
    pageTop: document.scrollingElement?.scrollTop ?? 0,
  };
}

// setDocumentReadingReturn selects the place to restore once Back or Forward mounts the document.
export function setDocumentReadingReturn(state?: unknown) {
  returning = undefined;
  if (typeof state !== "object" || state === null || !("documentReadingPlace" in state)) return;
  const place = state.documentReadingPlace;
  if (typeof place !== "object" || place === null ||
    !("file" in place) || typeof place.file !== "string" ||
    !("href" in place) || typeof place.href !== "string" ||
    !("occurrence" in place) || typeof place.occurrence !== "number" ||
    !("pageTop" in place) || typeof place.pageTop !== "number" ||
    !("scroll" in place) || !Array.isArray(place.scroll)) return;
  const scroll: unknown[] = place.scroll;
  if (!scroll.every((value): value is number => typeof value === "number")) return;
  returning = { file: place.file, href: place.href, occurrence: place.occurrence, pageTop: place.pageTop, scroll };
}

// isReturningToDocument reports whether Back or Forward has a place to reopen.
export function isReturningToDocument(): boolean {
  return returning !== undefined;
}

// restoreDocumentReadingPlace returns focus and scroll to the link that opened
// the reference. Keep the place pending while its saved document is still loading.
export function restoreDocumentReadingPlace(region: HTMLElement | null): boolean {
  const place = returning;
  if (place === undefined || region === null || region.dataset.documentReadingFile !== place.file) return false;
  const link = linksTo(region, place.href)[place.occurrence];
  if (link === undefined) return false;
  returning = undefined;
  link.focus({ preventScroll: true });
  const parents = scrollingParents(link);
  if (parents.length === place.scroll.length) {
    parents.forEach((element, index) => { element.scrollTop = place.scroll[index]; });
    if (document.scrollingElement !== null) document.scrollingElement.scrollTop = place.pageTop;
  } else {
    link.scrollIntoView({ block: "nearest" });
  }
  return true;
}

// linksTo finds occurrences of one resolved destination inside the same document.
function linksTo(region: HTMLElement, href: string): HTMLAnchorElement[] {
  return Array.from(region.querySelectorAll<HTMLAnchorElement>("a[data-document-link]"))
    .filter((anchor) => readingDestination(anchor.href) === href);
}

// readingDestination identifies the same link when the proposal becomes an
// earlier version or its repository baseline advances. The revision and
// destination stay exact. Navigation still uses the full address.
function readingDestination(href: string): string {
  const url = new URL(href);
  url.searchParams.delete("version");
  url.searchParams.delete("repository-document");
  return url.href;
}

// scrollingParents walks the active reading surface from the link outwards.
function scrollingParents(link: HTMLElement): HTMLElement[] {
  const parents: HTMLElement[] = [];
  for (let parent = link.parentElement; parent !== null && parent !== document.scrollingElement; parent = parent.parentElement) {
    if (/^(auto|scroll)$/.test(getComputedStyle(parent).overflowY)) parents.push(parent);
  }
  return parents;
}
