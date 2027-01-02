// The browser history entry for a reading link holds the reader's place.
import { addressFromURL, changeRevisionKey } from "../domain/journey";

type ReadingPlace = (
  { file: string; proposal?: never; waiting?: never; flow?: never } |
  { file?: never; proposal: string; waiting?: never; flow?: never } |
  { file?: never; proposal?: never; waiting: true; flow?: never } |
  { file?: never; proposal?: never; waiting?: never; flow: string }
) & {
  href: string;
  occurrence: number;
  scroll: number[];
  pageTop: number;
  linkTop?: number;
};

let returning: ReadingPlace | undefined;

// documentReadingPlace records the activated link and its visible reading position.
export function documentReadingPlace(destination: string): ReadingPlace | undefined {
  const link = document.activeElement;
  if (!(link instanceof HTMLAnchorElement)) return undefined;
  const proposalLink = link.hasAttribute("data-proposal-link");
  const waitingLink = link.hasAttribute("data-waiting-build-link");
  const flowLink = link.hasAttribute("data-flow-link");
  if (!proposalLink && !waitingLink && !flowLink && !link.hasAttribute("data-document-link")) return undefined;
  if (link.href !== new URL(destination, window.location.href).href) return undefined;
  const region = link.closest<HTMLElement>(proposalLink ? "[data-proposal-reading]" :
    waitingLink ? "[data-waiting-reading]" : flowLink ? "[data-flow-reading]" : "[data-document-reading-file]");
  if (region === null) return undefined;
  const key = proposalLink ? region.dataset.proposalReading : region.dataset.documentReadingFile;
  const href = readingDestination(link.href);
  const position = {
    href,
    occurrence: linksTo(region, href, proposalLink ? "data-proposal-link" :
      waitingLink ? "data-waiting-build-link" : flowLink ? "data-flow-link" : "data-document-link").indexOf(link),
    scroll: scrollingParents(link).map((element) => element.scrollTop),
    pageTop: (document.scrollingElement ?? document.documentElement).scrollTop,
  };
  if (waitingLink) return { ...position, waiting: true, linkTop: link.getBoundingClientRect().top };
  const flow = region.dataset.flowReading;
  if (flowLink && flow !== undefined) return { ...position, flow, linkTop: link.getBoundingClientRect().top };
  if (key === undefined) return undefined;
  return proposalLink ? { ...position, proposal: key, linkTop: link.getBoundingClientRect().top } : { ...position, file: key };
}

// setDocumentReadingReturn selects the place to restore on Back or Forward.
export function setDocumentReadingReturn(state?: unknown) {
  returning = undefined;
  if (typeof state !== "object" || state === null || !("documentReadingPlace" in state)) return;
  const place = state.documentReadingPlace;
  if (typeof place !== "object" || place === null ||
    !("href" in place) || typeof place.href !== "string" ||
    !("occurrence" in place) || typeof place.occurrence !== "number" ||
    !("pageTop" in place) || typeof place.pageTop !== "number" ||
    !("scroll" in place) || !Array.isArray(place.scroll)) return;
  const scroll: unknown[] = place.scroll;
  if (!scroll.every((value): value is number => typeof value === "number")) return;
  const linkTop = "linkTop" in place && typeof place.linkTop === "number" ? place.linkTop : undefined;
  const position = { href: place.href, occurrence: place.occurrence, pageTop: place.pageTop, scroll };
  if ("file" in place && typeof place.file === "string") returning = { ...position, file: place.file };
  else if ("proposal" in place && typeof place.proposal === "string") returning = { ...position, proposal: place.proposal, linkTop };
  else if ("waiting" in place && place.waiting === true) returning = { ...position, waiting: true, linkTop };
  else if ("flow" in place && typeof place.flow === "string") returning = { ...position, flow: place.flow, linkTop };
}

// returningFlowLink locates the action to reveal before history restores focus.
export function returningFlowLink(flow: string): boolean {
  return returning?.flow === flow;
}

// isReturningToDesignReading identifies an open document or the matching
// proposal reading place before the workspace chooses a revision to load.
export function isReturningToDesignReading(readingKey?: string): boolean {
  return returning?.file !== undefined || (readingKey !== undefined && returning?.proposal === readingKey);
}

// returningOverviewRevision finds the source of a reading link left from a
// bare change address. Links to a different saved revision, such as an
// agreement comparison, do not identify the Overview that held them.
export function returningOverviewRevision(changeID: string): string | undefined {
  if (returning?.proposal === undefined) return undefined;
  const url = new URL(returning.href);
  if (url.origin !== window.location.origin || url.pathname !== "/views") return undefined;
  const destination = addressFromURL(url.search);
  if (destination.kind !== "change" || destination.id !== changeID || destination.proposal === undefined) return undefined;
  const revision = destination.proposal.revision;
  return returning.proposal === changeRevisionKey({ change_id: changeID, request_revision: revision })
    ? revision : undefined;
}

// returningProposalLink lets the overview reveal the exact case link before restoring focus.
export function returningProposalLink(proposal: string): string | undefined {
  return returning?.proposal === proposal ? returning.href : undefined;
}

// restoreWorkReadingPlace returns to the exact proposal link or waiting group
// on Work. A removed row leaves no link to restore.
export function restoreWorkReadingPlace() {
  if (returning?.proposal !== undefined) {
    const proposal = returning.proposal;
    const row = Array.from(document.querySelectorAll<HTMLElement>("main[data-view=project] [data-proposal-reading]"))
      .find((element) => element.dataset.proposalReading === proposal) ?? null;
    if (!restoreDocumentReadingPlace(row)) returning = undefined;
    return;
  }
  if (returning?.waiting !== true) return;
  const waiting = document.querySelector<HTMLElement>("main[data-view=project] [data-waiting-reading]");
  if (!restoreDocumentReadingPlace(waiting)) returning = undefined;
}

// restoreDocumentReadingPlace returns focus and scroll to the link that opened
// the reference. Keep the place pending while its saved document is still loading.
export function restoreDocumentReadingPlace(region: HTMLElement | null): boolean {
  const place = returning;
  if (place === undefined || region === null ||
    region.dataset.documentReadingFile !== place.file || region.dataset.proposalReading !== place.proposal ||
    region.dataset.flowReading !== place.flow ||
    region.hasAttribute("data-waiting-reading") !== (place.waiting === true)) return false;
  const link = linksTo(region, place.href, place.proposal !== undefined ? "data-proposal-link" :
    place.waiting ? "data-waiting-build-link" : place.flow !== undefined ? "data-flow-link" : "data-document-link")[place.occurrence];
  const destination = link ?? (place.waiting ? region.querySelector<HTMLElement>("h2") : null);
  if (destination === null) return false;
  returning = undefined;
  destination.focus({ preventScroll: true });
  const parents = scrollingParents(destination);
  if (parents.length === place.scroll.length) {
    parents.forEach((element, index) => { element.scrollTop = place.scroll[index]; });
    const page = document.scrollingElement ?? document.documentElement;
    page.scrollTop = place.pageTop;
    // Keep the focused link where the reader saw it even when the content
    // above it changes.
    if (link !== undefined && place.linkTop !== undefined) {
      const scroller = parents[0] ?? page;
      scroller.scrollTop += link.getBoundingClientRect().top - place.linkTop;
    }
  } else {
    destination.scrollIntoView?.({ block: "nearest" });
  }
  return true;
}

// linksTo finds occurrences of one resolved destination inside the same document.
function linksTo(region: HTMLElement, href: string, marker: string): HTMLAnchorElement[] {
  return Array.from(region.querySelectorAll<HTMLAnchorElement>(`a[${marker}]`))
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
  const page = document.scrollingElement ?? document.documentElement;
  for (let parent = link.parentElement; parent !== null && parent !== page; parent = parent.parentElement) {
    if (/^(auto|scroll)$/.test(getComputedStyle(parent).overflowY)) parents.push(parent);
  }
  return parents;
}
