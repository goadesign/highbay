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
// lies over a canvas with a shadow from under the stage header to above
// the dock, and "sheet" is the phone full-screen place under the top bar.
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

  // Escape closes the pane, the same as Back or × — unless a modal dialog
  // is open above it: Escape belongs to the top layer (the dialog's native
  // cancel closes it and returns focus into this pane).
  useEffect(() => {
    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || document.querySelector("dialog[open]") !== null) return;
      onCloseRef.current();
    };
    document.addEventListener("keydown", handleKeyDown);
    return () => document.removeEventListener("keydown", handleKeyDown);
  }, []);

  // A rail pane runs from its host column's left edge to the window's right
  // edge, and from the stage body's top edge down: it replaces the rail
  // column inside the stage, below the change head, step bar and tabs, so
  // those stay visible while the pane is open. The host column is the
  // pane's parent. The pane records the column's resting top (its current
  // top plus every scroll amount above it) in --dp-rest-top; CSS moves
  // the fixed pane's top from that resting position up to the app bar as
  // the window scrolls and the header stack scrolls away (a
  // scroll-timeline animation in detail-pane.css, so JavaScript does no
  // work per scroll). A ResizeObserver on the host column, the stage
  // body, and the design studio header re-records the resting top only
  // when layout moves it: window resized, header grew, dock toggled.
  // When the parent already spans the window (a pane hosted over the
  // whole stage, such as History), the pane takes both edges from the
  // stage body below the design studio header: its top from that body's
  // top edge and its left edge from the rail column resting there,
  // docking at history width only when the stage shows no rail column.
  useLayoutEffect(() => {
    if (place !== "rail") return;
    const aside = asideRef.current;
    if (aside === null || typeof window === "undefined") return;
    const topbarH = Number.parseFloat(getComputedStyle(document.documentElement).getPropertyValue("--topbar-h")) || 0;
    const restTop = (el: Element) => restingTop(el, topbarH);
    const observer = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(() => placeRail());
    const observed = new Set<Element>();
    const watch = (el: Element | null | undefined) => {
      if (el === null || el === undefined || observer === null || observed.has(el)) return;
      observed.add(el);
      observer.observe(el);
    };
    const placeRail = () => {
      const slot = aside.parentElement;
      if (slot === null) return;
      const rect = slot.getBoundingClientRect();
      if (rect.width <= 0) return;
      const viewportWidth = window.innerWidth;
      const studioHead = document.querySelector(".design-studio-head");
      watch(slot);
      watch(studioHead);
      watch(studioHead?.nextElementSibling);
      if (rect.width >= viewportWidth * 0.98) {
        const anchor = studioHead?.nextElementSibling ?? slot;
        const railRect = anchor.querySelector(".stage-rail")?.getBoundingClientRect();
        if (railRect !== undefined && railRect.width > 0 && railRect.width < viewportWidth * 0.98) {
          aside.dataset.measured = "true";
          aside.style.left = `${railRect.left}px`;
        } else {
          delete aside.dataset.measured;
          aside.style.left = `${Math.max(0, viewportWidth - Math.min(520, viewportWidth))}px`;
        }
        aside.style.setProperty("--dp-rest-top", `${restTop(anchor)}px`);
      } else {
        aside.dataset.measured = "true";
        aside.style.left = `${rect.left}px`;
        aside.style.setProperty("--dp-rest-top", `${restTop(slot)}px`);
      }
    };
    placeRail();
    return () => {
      observer?.disconnect();
      aside.style.removeProperty("left");
      aside.style.removeProperty("--dp-rest-top");
      delete aside.dataset.measured;
    };
  }, [place]);

  // An overlay pane lies over its canvas (the independent review over the
  // architecture diagram) from under the design studio header to above
  // the dock at the window's bottom. It is fixed like a rail pane and
  // measures the same way: its top rests at the stage body's top edge
  // below the header, so the app bar, the change title and the Design
  // tabs stay visible and clickable while it is open; its bottom ends
  // above whichever dock is present (the floating activity panel or the
  // open Agents dock), so nothing readable sits half under the pane. A
  // ResizeObserver on the header, the stage body and both docks
  // re-records the edges only when layout moves them. On a phone width
  // the stylesheet's sheet rule replaces both edges.
  useLayoutEffect(() => {
    if (place !== "overlay") return;
    const aside = asideRef.current;
    if (aside === null || typeof window === "undefined") return;
    const observer = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(() => placeOverlay());
    const observed = new Set<Element>();
    const watch = (el: Element | null | undefined) => {
      if (el === null || el === undefined || observer === null || observed.has(el)) return;
      observed.add(el);
      observer.observe(el);
    };
    const placeOverlay = () => {
      const topbarH = Number.parseFloat(getComputedStyle(document.documentElement).getPropertyValue("--topbar-h")) || 0;
      const studioHead = document.querySelector(".design-studio-head");
      const anchor = studioHead?.nextElementSibling ?? aside.parentElement;
      if (anchor !== null && anchor !== undefined) {
        watch(anchor);
        watch(studioHead);
        aside.style.top = `${restingTop(anchor, topbarH)}px`;
      }
      const viewportH = window.innerHeight;
      let bottom = 0;
      for (const selector of [".workspace-activity-panel", ".ui-dock:not([hidden])"]) {
        const dock = document.querySelector<HTMLElement>(selector);
        if (dock === null) continue;
        watch(dock);
        const rect = dock.getBoundingClientRect();
        if (rect.width > 0 && rect.height > 0 && rect.top < viewportH) {
          bottom = Math.max(bottom, viewportH - rect.top + 8);
        }
      }
      aside.style.bottom = `${bottom}px`;
    };
    placeOverlay();
    window.addEventListener("resize", placeOverlay);
    return () => {
      observer?.disconnect();
      window.removeEventListener("resize", placeOverlay);
      aside.style.removeProperty("top");
      aside.style.removeProperty("bottom");
    };
  }, [place]);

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

// restingTop is an element's top edge in document coordinates: its current
// top plus every scroll amount above it, never above the app bar. A fixed
// pane records it as its resting top so the pane starts where the element
// sits when the page is unscrolled, below the header stack.
function restingTop(el: Element, topbarH: number): number {
  let top = el.getBoundingClientRect().top;
  for (let p = el.parentElement; p !== null && p !== document.documentElement; p = p.parentElement) {
    top += p.scrollTop;
  }
  return Math.max(topbarH, top + (document.scrollingElement?.scrollTop ?? 0));
}
