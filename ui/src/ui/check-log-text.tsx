// Render one continuous log while skipping the layout of offscreen sections.
import React, { useLayoutEffect, useRef, useState } from "react";
import type { CheckLogMatch, CheckLogSection } from "../domain/check-log";

// Reserve half of Chromium's measured 33.55M CSS-pixel range for visible
// wrapped text, the pane around it, and scroll anchoring adjustments.
const scrollHeightBudget = 16_000_000;

// These inputs let the reader take over while the viewport is reflowing.
const scrollKeys = new Set([" ", "ArrowUp", "ArrowDown", "PageUp", "PageDown", "Home", "End"]);
const scrollInputs = ["wheel", "touchmove", "pointerdown", "keydown"];

// LogPlace holds one still-laid-out section and a single text fragment in it.
type LogPlace = {
  section: HTMLElement;
  line: Range;
  inset: number;
} | {
  section: HTMLElement;
  end: true;
};

// CheckLogText keeps every section in the same native reading region so
// scrolling, keyboard navigation, text selection, and search share it.
export function CheckLogText({ pages, match, matchLength, matchRequest, outputRef, searchBar, readingFullLog }: {
  pages: readonly CheckLogSection[];
  match: CheckLogMatch | null | undefined;
  matchLength: number;
  matchRequest: CheckLogMatch | undefined;
  outputRef: React.RefObject<HTMLDivElement | null>;
  searchBar: React.RefObject<HTMLDivElement | null>;
  readingFullLog: boolean;
}) {
  const [size, setSize] = useState({ width: 0, height: 0 });
  const columns = size.width === 0 ? 24 : Math.max(1, Math.floor((size.width - 24) / 32));
  const highlight = useRef<HTMLElement>(null);
  const revealed = useRef<CheckLogMatch>(undefined);
  const reading = useRef<{ size: typeof size; place: LogPlace | null }>(undefined);
  const rememberAfterLayout = useRef<() => void>(undefined);
  const endRequested = useRef(false);

  useLayoutEffect(() => {
    const log = outputRef.current;
    const pane = log?.closest(".dp-body");
    if (log === null || pane == null) return;
    const measure = () => {
      const { clientWidth: width } = log;
      const { clientHeight: height } = pane;
      if (width > 0 && height > 0) {
        setSize(previous => previous.width === width && previous.height === height ? previous : { width, height });
        // A newly visible section can finish laying out after the scroll
        // event. The log's size changes even when the viewport stays put.
        rememberAfterLayout.current?.();
      }
    };
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(log);
    observer.observe(pane);
    return () => observer.disconnect();
  }, [outputRef]);

  // End during a whole-log read addresses its last line, including a page
  // still in flight. Arriving text alone never brings the reader to the end.
  useLayoutEffect(() => {
    const log = outputRef.current;
    const pane = log?.closest(".dp-body");
    if (!endRequested.current || log === null || !(pane instanceof HTMLElement)) return;
    reading.current?.place?.section.removeAttribute("data-log-reading");
    reading.current = undefined;
    scrollLogBoundary(log, pane, true);
  }, [pages, outputRef]);

  // An explicit Find request can move the reader. A reflow returns to the
  // text they were reading, even when the Find field still has focus.
  useLayoutEffect(() => {
    if (!readingFullLog) endRequested.current = false;
    const log = outputRef.current;
    const pane = log?.closest(".dp-body");
    if (log === null || !(pane instanceof HTMLElement) || size.width === 0) return;
    const marker = highlight.current;
    if (matchRequest !== undefined && matchRequest !== revealed.current && marker !== null) {
      endRequested.current = false;
      revealed.current = matchRequest;
      marker.scrollIntoView({ block: "center", inline: "nearest" });
    } else {
      const previous = reading.current;
      if (previous?.place != null && previous.size !== size) {
        restoreLogPlace(previous.place, pane, searchBar.current);
      }
    }
    const sameSize = () => log.clientWidth === size.width && pane.clientHeight === size.height;
    const remember = () => {
      // The new estimates and reading place are applied together next render.
      if (!sameSize()) return;
      const place = readLogPlace(log, pane, searchBar.current, highlight.current);
      if (reading.current?.place?.section !== place?.section) {
        reading.current?.place?.section.removeAttribute("data-log-reading");
        place?.section.setAttribute("data-log-reading", "");
      }
      reading.current = { size, place };
    };
    const userScroll = (event: Event) => {
      if (event instanceof KeyboardEvent &&
          ((event.target !== log && event.target !== pane) || !scrollKeys.has(event.key))) return;
      if (event instanceof PointerEvent && event.target !== pane) return;
      endRequested.current = false;
      if (sameSize()) return;
      reading.current?.place?.section.removeAttribute("data-log-reading");
      reading.current = undefined;
    };
    const sectionShown = (event: Event) => {
      // Skipped text can become available without changing the log's height.
      if ("skipped" in event && event.skipped === false) remember();
    };
    remember();
    rememberAfterLayout.current = remember;
    pane.addEventListener("scroll", remember, { passive: true });
    log.addEventListener("contentvisibilityautostatechange", sectionShown, true);
    for (const input of scrollInputs) pane.addEventListener(input, userScroll, { capture: true, passive: true });
    return () => {
      rememberAfterLayout.current = undefined;
      pane.removeEventListener("scroll", remember);
      log.removeEventListener("contentvisibilityautostatechange", sectionShown, true);
      for (const input of scrollInputs) pane.removeEventListener(input, userScroll, true);
    };
  }, [size, pages, match, matchRequest, outputRef, searchBar, readingFullLog]);

  // A 19px line and a 32px column conservatively account for wrapping
  // 12.5px monospace text, including double-width glyphs and four-space tabs.
  const estimates = pages.map(({ text, lines }) => (lines + Math.ceil(text.length / columns)) * 19);
  const windowed = estimates.reduce((sum, size) => sum + size, 0) > scrollHeightBudget;
  const heightBudgetPerSection = Math.floor(scrollHeightBudget / pages.length);
  useLayoutEffect(() => {
    const log = outputRef.current;
    const root = log?.closest(".dp-body");
    if (!windowed || log == null || root == null) return;
    // For extreme logs, release measured heights after sections leave the
    // viewport. Native auto layout can keep enough measured sections to
    // exhaust the browser's scroll range.
    const sections = Array.from(log.children);
    const observer = new IntersectionObserver((entries) => {
      for (const entry of entries) entry.target.toggleAttribute("data-log-near", entry.isIntersecting);
    }, { root, rootMargin: "750px 0px" });
    sections.forEach((section) => observer.observe(section));
    return () => {
      observer.disconnect();
      sections.forEach((section) => section.removeAttribute("data-log-near"));
    };
  }, [outputRef, pages.length, windowed]);

  function readBoundary(event: React.KeyboardEvent<HTMLDivElement>) {
    if (event.shiftKey || event.target !== event.currentTarget) return;
    if (event.key !== "Home" && event.key !== "End") return;
    const pane = event.currentTarget.closest(".dp-body");
    if (!(pane instanceof HTMLElement)) return;
    event.preventDefault();
    const atEnd = event.key === "End";
    endRequested.current = atEnd && readingFullLog;
    scrollLogBoundary(event.currentTarget, pane, atEnd);
  }

  let highlightRemaining = 0;
  return (
    <div className="check-output-text" aria-label="Saved check output" role="region" tabIndex={0} ref={outputRef}
      data-check-log-windowed={windowed || undefined} onKeyDown={readBoundary}
      onBlur={() => { endRequested.current = false; }} onPointerDown={() => { endRequested.current = false; }}>
      {pages.map(({ text }, index) => {
        const startsMatch = match?.page === index;
        const start = startsMatch ? match.offset : 0;
        const length = startsMatch ? matchLength : highlightRemaining;
        const end = Math.min(text.length, start + length);
        highlightRemaining = Math.max(0, start + length - text.length);
        const estimate = windowed ? Math.min(heightBudgetPerSection, estimates[index]) : estimates[index];
        return (
          <pre className="check-output-section" key={index}
            data-log-match={startsMatch || undefined} style={{ containIntrinsicBlockSize: `${estimate}px` }}>
            {length === 0 ? text : <>
              {text.slice(0, start)}
              <mark ref={startsMatch ? highlight : undefined}>{text.slice(start, end)}</mark>
              {text.slice(end)}
            </>}
            {index === pages.length - 1 ? <span data-check-log-end="" aria-hidden="true" /> : null}
          </pre>
        );
      })}
    </div>
  );
}

// readLogPlace samples one rendered text fragment. The search bar can cover
// the top of the log, and a visible Find match provides its own reading place.
function readLogPlace(
  log: HTMLDivElement, pane: HTMLElement, search: HTMLDivElement | null, match: HTMLElement | null,
): LogPlace | null {
  if (pane.scrollTop <= 0) return null;
  const viewport = pane.getBoundingClientRect();
  const top = logVisibleTop(viewport, search);
  if (match !== null) {
    const section = match.closest("pre");
    const sectionBounds = section?.getBoundingClientRect();
    if (section !== null && sectionBounds !== undefined && sectionBounds.top < viewport.bottom && sectionBounds.bottom > top) {
      const bounds = match.getBoundingClientRect();
      if (bounds.top >= top && bounds.bottom <= viewport.bottom) {
        const line = document.createRange();
        line.selectNodeContents(match);
        return { section, line, inset: bounds.top - top };
      }
    }
  }
  if (pane.scrollHeight - pane.clientHeight - pane.scrollTop <= 1 && log.lastElementChild instanceof HTMLElement) {
    return { section: log.lastElementChild, end: true };
  }

  const bounds = log.getBoundingClientRect();
  const x = bounds.left + parseFloat(getComputedStyle(log).paddingLeft) + 1;
  const y = Math.max(bounds.top, top) + 5;
  if (y >= viewport.bottom) return null;
  const caret = document.caretPositionFromPoint?.(x, y);
  const legacyCaret = document.caretPositionFromPoint === undefined ? document.caretRangeFromPoint?.(x, y) : null;
  const node = caret?.offsetNode ?? legacyCaret?.startContainer;
  const caretOffset = caret?.offset ?? legacyCaret?.startOffset;
  if (!(node instanceof Text) || caretOffset === undefined || node.length === 0) return null;
  const section = node.parentElement?.closest("pre");
  if (section == null || !log.contains(section)) return null;
  const line = document.createRange();
  const offset = Math.min(caretOffset, node.length - 1);
  line.setStart(node, offset);
  line.setEnd(node, offset + 1);
  const text = line.getBoundingClientRect();
  if (text.bottom <= top || text.top >= viewport.bottom) return null;
  return { section, line, inset: text.top - top };
}

// restoreLogPlace shifts only the reading region, using the single section
// that was already visible before the resize.
function restoreLogPlace(place: LogPlace, pane: HTMLElement, search: HTMLDivElement | null) {
  if (!place.section.isConnected) return;
  if ("end" in place) {
    pane.scrollTop = pane.scrollHeight;
    return;
  }
  if (place.line.collapsed || !place.section.contains(place.line.commonAncestorContainer)) return;
  const viewport = pane.getBoundingClientRect();
  const top = logVisibleTop(viewport, search);
  const line = place.line.getBoundingClientRect();
  const inset = Math.min(place.inset, viewport.bottom - top - line.height);
  pane.scrollTop += line.top - top - inset;
}

// logVisibleTop excludes the sticky Find bar from the log's reading area.
function logVisibleTop(viewport: DOMRect, search: HTMLDivElement | null) {
  return Math.max(viewport.top, search?.getBoundingClientRect().bottom ?? viewport.top);
}

// scrollLogBoundary targets the real last or first text section even when its
// intrinsic estimate had a different height from the laid out lines.
function scrollLogBoundary(log: HTMLDivElement, pane: HTMLElement, atEnd: boolean) {
  const boundary = atEnd ? log.querySelector("[data-check-log-end]") : log.firstElementChild;
  const section = boundary?.closest(".check-output-section");
  if (log.hasAttribute("data-check-log-windowed")) {
    section?.setAttribute("data-log-near", "");
  }
  section?.setAttribute("data-log-target", "");
  pane.scrollTop = atEnd ? pane.scrollHeight : 0;
  section?.removeAttribute("data-log-target");
}
