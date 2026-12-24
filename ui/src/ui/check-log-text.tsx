// Render one continuous log while skipping the layout of offscreen sections.
import React, { useLayoutEffect, useRef, useState } from "react";
import type { CheckLogMatch, CheckLogSection } from "../domain/check-log";

// Reserve half of Chromium's measured 33.55M CSS-pixel range for visible
// wrapped text, the pane around it, and scroll anchoring adjustments.
const scrollHeightBudget = 16_000_000;

// CheckLogText keeps every section in the same native reading region so
// scrolling, keyboard navigation, text selection, and search share it.
export function CheckLogText({ pages, match, matchLength, outputRef, scrollWithinLog = false }: {
  pages: readonly CheckLogSection[];
  match: CheckLogMatch | null | undefined;
  matchLength: number;
  outputRef: React.RefObject<HTMLDivElement | null>;
  scrollWithinLog?: boolean;
}) {
  const [columns, setColumns] = useState(24);
  const highlight = useRef<HTMLElement>(null);
  useLayoutEffect(() => {
    const log = outputRef.current;
    if (log === null) return;
    const measure = () => {
      if (log.clientWidth > 0) setColumns(Math.max(1, Math.floor((log.clientWidth - 24) / 32)));
    };
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(log);
    return () => observer.disconnect();
  }, [outputRef]);

  // Center the match after wrapping changes. Observing the reading frame
  // also catches height-only changes without chasing normal log scrolling.
  useLayoutEffect(() => {
    const marker = highlight.current;
    const log = outputRef.current;
    const pane = log === null ? null : logScrollport(log, scrollWithinLog);
    if (marker === null || pane == null) return;
    const reveal = () => marker.scrollIntoView({ block: "center", inline: "nearest" });
    reveal();
    let frame = 0;
    const observer = new ResizeObserver(() => {
      if (!document.activeElement?.closest(".check-output-search")) return;
      cancelAnimationFrame(frame);
      frame = requestAnimationFrame(reveal);
    });
    observer.observe(pane);
    return () => {
      observer.disconnect();
      cancelAnimationFrame(frame);
    };
  }, [columns, match, outputRef, scrollWithinLog]);

  // A 19px line and a 32px column conservatively account for wrapping
  // 12.5px monospace text, including double-width glyphs and four-space tabs.
  const estimates = pages.map(({ text, lines }) => (lines + Math.ceil(text.length / columns)) * 19);
  const windowed = estimates.reduce((sum, size) => sum + size, 0) > scrollHeightBudget;
  const heightBudgetPerSection = Math.floor(scrollHeightBudget / pages.length);
  useLayoutEffect(() => {
    const log = outputRef.current;
    const root = log === null ? null : logScrollport(log, scrollWithinLog);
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
  }, [outputRef, pages.length, scrollWithinLog, windowed]);

  let highlightRemaining = 0;
  return (
    <div className="check-output-text" aria-label="Saved check output" role="region" tabIndex={0} ref={outputRef}
      data-check-log-windowed={windowed || undefined} data-scroll-within-log={scrollWithinLog || undefined}
      onKeyDown={(event) => readBoundary(event, scrollWithinLog)}>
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

// The whole log uses the pane's scroll. A test log shares the pane with source.
function logScrollport(log: HTMLDivElement, scrollWithinLog: boolean) {
  return scrollWithinLog ? log : log.closest(".dp-body");
}

// readBoundary targets the real last or first text section even when its
// intrinsic estimate had a different height from the laid out lines.
function readBoundary(event: React.KeyboardEvent<HTMLDivElement>, scrollWithinLog: boolean) {
  if (event.shiftKey || event.target !== event.currentTarget) return;
  if (event.key !== "Home" && event.key !== "End") return;
  const pane = logScrollport(event.currentTarget, scrollWithinLog);
  if (pane === null) return;
  event.preventDefault();
  const atEnd = event.key === "End";
  const boundary = atEnd ? event.currentTarget.querySelector("[data-check-log-end]")
    : event.currentTarget.firstElementChild;
  const section = boundary?.closest(".check-output-section");
  if (event.currentTarget.hasAttribute("data-check-log-windowed")) {
    section?.setAttribute("data-log-near", "");
  }
  section?.setAttribute("data-log-target", "");
  pane.scrollTop = atEnd ? pane.scrollHeight : 0;
  section?.removeAttribute("data-log-target");
}
