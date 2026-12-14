// DetailPane is the one reading surface that opens beside the work it
// explains instead of in a dialog that hides the screen: a person's saved
// answers, the independent review, what the Architect assumed, design
// checks, design history, and (for Build) check output and review notes.
// It is never modal: there is no backdrop, and the page behind it stays
// usable while it is open.
//
// The caller states where the pane sits (`place`) and what it returns to
// (`returnTo`, for example "your request" or "Search the catalog"). The
// place alone decides the close control on desktop: a rail or sheet pane
// replaces what the person was reading, so it closes with
// "← Back to {returnTo}"; a side or overlay pane is added beside or over
// the page, so it closes with × named "Close {title}". On a phone width
// every place becomes the full-screen sheet under the 56 px top bar, whose
// 48 px back-arrow button is named "Back to {returnTo}".
//
// Opening moves keyboard focus to the pane heading; Escape, Back or ×
// closes it and returns focus to the control that opened it. Entry motion
// is transform and opacity only, and reduced motion shows the pane at once.

import React, { useEffect, useLayoutEffect, useRef } from "react";
import { resolveDialogReturnFocus } from "./dialog";

// DetailPanePlace names where a detail pane sits: "rail" replaces a page's
// rail column from its left edge to the window's right edge, "side" docks a
// 480 px pane at the window's right edge with nothing under it, "overlay"
// lies over a canvas with a shadow, and "sheet" is the phone full-screen
// place under the top bar.
export type DetailPanePlace = "rail" | "side" | "overlay" | "sheet";

// DetailPaneProps configures a detail pane:
//   - place: where the pane sits (see DetailPanePlace).
//   - title: the heading, in the product's own name for the detail.
//   - returnTo: what sits behind the pane, required for every place
//     because the phone sheet's back button is named from it.
//   - sub: one muted line under the heading.
//   - onExpand: when present, an Expand control renders for long logs or
//     diffs; the host owns the expanded layout and omits the callback
//     while expanded so the control disappears until Collapse.
//   - onClose: closes the pane (Back, ×, or Escape).
export interface DetailPaneProps {
  place: DetailPanePlace;
  title: string;
  returnTo: string;
  sub?: string;
  onExpand?: () => void;
  onClose: () => void;
  children: React.ReactNode;
}

// DetailPane renders one reading detail beside the work. The host renders
// it inside the column it replaces (rail) or anywhere (side, overlay,
// sheet); a rail pane measures that host column's left edge so it runs
// from the rail's left edge to the window's right edge and bottom.
export function DetailPane({ place, title, returnTo, sub, onExpand, onClose, children }: DetailPaneProps) {
  const asideRef = useRef<HTMLElement | null>(null);
  const headingRef = useRef<HTMLHeadingElement | null>(null);
  const openerRef = useRef<HTMLElement | null>(null);
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;
  const headingID = "dp-h-" + React.useId().replace(/[^a-zA-Z0-9]/g, "");

  // Opening moves focus to the heading, and closing (by any control, or by
  // unmounting) returns focus to the control that opened the pane.
  useEffect(() => {
    const aside = asideRef.current;
    const active = typeof document === "undefined" ? null : document.activeElement;
    openerRef.current = active instanceof HTMLElement && aside !== null && !aside.contains(active)
      ? active : null;
    headingRef.current?.focus({ preventScroll: true });
    return () => {
      if (typeof document === "undefined") return;
      const target = resolveDialogReturnFocus({
        active: document.activeElement,
        body: document.body,
        documentElement: document.documentElement,
        dialog: null,
        opener: openerRef.current,
      });
      target?.focus();
    };
  }, []);

  // Escape closes the pane, the same as Back or ×.
  useEffect(() => {
    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape") onCloseRef.current();
    };
    document.addEventListener("keydown", handleKeyDown);
    return () => document.removeEventListener("keydown", handleKeyDown);
  }, []);

  // A rail pane runs from its host column's left edge to the window's right
  // edge. The host column is the pane's parent; when that parent already
  // spans the window (a pane hosted over the whole stage), the pane docks at
  // the right at history width instead.
  useLayoutEffect(() => {
    const aside = asideRef.current;
    if (aside === null || typeof window === "undefined") return;
    const placeRail = () => {
      const slot = aside.parentElement;
      if (slot === null) return;
      const rect = slot.getBoundingClientRect();
      if (rect.width <= 0) return;
      const viewportWidth = window.innerWidth;
      if (rect.width >= viewportWidth * 0.98) {
        delete aside.dataset.measured;
        aside.style.left = `${Math.max(0, viewportWidth - Math.min(520, viewportWidth))}px`;
      } else {
        aside.dataset.measured = "true";
        aside.style.left = `${rect.left}px`;
      }
    };
    placeRail();
    window.addEventListener("resize", placeRail);
    return () => window.removeEventListener("resize", placeRail);
  }, []);

  return (
    <aside ref={asideRef} className="dp" data-place={place} data-detail-pane=""
      aria-labelledby={headingID}>
      <header className="dp-head">
        <button type="button" className="dp-back" aria-label={"Back to " + returnTo}
          onClick={() => onClose()}>
          <svg className="dp-back-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor"
            strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
            <path d="M19 12H5m6-7-7 7 7 7" />
          </svg>
          <span aria-hidden="true">←</span>
          <span>Back to {returnTo}</span>
        </button>
        <div className="dp-titlerow">
          <h2 id={headingID} ref={headingRef} tabIndex={-1}>{title}</h2>
          {onExpand === undefined ? null : (
            <button type="button" className="dp-expand" onClick={() => onExpand()}>Expand</button>
          )}
          <button type="button" className="dp-close" aria-label={"Close " + title}
            onClick={() => onClose()}>
            <svg viewBox="0 0 20 20" fill="none" stroke="currentColor" strokeWidth="1.8"
              strokeLinecap="round" aria-hidden="true">
              <path d="m5 5 10 10M15 5 5 15" />
            </svg>
          </button>
        </div>
        {sub === undefined ? null : <p className="dp-sub">{sub}</p>}
      </header>
      <div className="dp-body">{children}</div>
    </aside>
  );
}
