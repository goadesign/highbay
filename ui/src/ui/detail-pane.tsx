// DetailPane is the one reading surface that opens beside the work it
// explains instead of in a dialog that hides the screen: a person's saved
// answers, the independent review, what the Architect assumed, design
// checks, design history, and (for Build) check output and review notes.
// It is never modal: there is no backdrop and no focus trap. Beside the
// work, the page stays usable; when it covers the stage as the sheet, only
// what it covers leaves the Tab order and the accessibility tree, and the
// top bar stays usable (detail-pane.css).
//
// The caller states where the pane sits (`place`) and what it returns to
// (`returnTo`, for example "your request" or "Search the catalog"). The
// place decides the close control on desktop: a rail or sheet pane
// replaces what the person was reading, so it closes with
// "← Back to {returnTo}"; a side or overlay pane is added beside or over
// the page, so it closes with × named "Close {title}". A side pane that
// would leave the stage narrower than a phone column covers it as the
// sheet instead, and on a phone width every place becomes the full-screen
// sheet under the 56 px top bar, whose 48 px back-arrow button is named
// "Back to {returnTo}".
// A parent view inside the pane uses that back action at every width.
// Panes with a reading footer keep Back and Close beside the log at every
// scroll position. The header still holds the heading and width control.
//
// Opening moves keyboard focus to the pane heading; Escape, Back or ×
// closes it and returns focus to the control that opened it. Entry motion
// is transform and opacity only, and reduced motion shows the pane at once.

import React, { useEffect, useLayoutEffect, useRef, useSyncExternalStore } from "react";
import { restoreDialogReturnFocus } from "./dialog";
import { Icon } from "./icon";
import { preservePaneSource } from "./pane-text-reading";
import { Button } from "./primitives";
import { closeDetailSlot, openDetailSlot, retitleDetailSlot } from "./right-slot";

// DetailPanePlace names where a detail pane sits: "rail" replaces a page's
// rail column from its left edge to the window's right edge, "side" docks a
// 480 px pane at the window's right edge with nothing under it while the
// stage keeps at least a phone column beside it (and is the sheet below
// that), "overlay" lies over a canvas with a shadow, and "sheet" covers the
// stage under the top bar. Side and overlay share their top and bottom
// edges in detail-pane.css: the top bar's bottom at top, and the docks'
// published heights at bottom, so neither pane covers the app bar or a dock.
// Where the Agents panel docks at the right, side and overlay take its place
// while open (right-slot.ts) instead of stacking beside it.
export type DetailPanePlace = "rail" | "side" | "overlay" | "sheet";

// narrowestStage is the narrowest stage every screen supports and is
// tested at: a 320 px phone column.
const narrowestStage = 320;

// DetailPaneProps configures a detail pane:
//   - place: where the pane sits (see DetailPanePlace).
//   - title: the heading, in the product's own name for the detail.
//   - returnTo: what sits behind the pane, required for every place
//     because the phone sheet's back button is named from it.
//   - sub: one muted line under the heading.
//   - onExpand: when present, an Expand control renders for long logs or
//     diffs at desktop widths; the host owns the expanded layout and omits the callback
//     while expanded so the control disappears until Collapse.
//   - onCollapse: restores the docked width from the reading layout.
//   - onClose: closes the pane (Back, ×, or Escape).
//   - returnFocusTo: the button that opened the pane, when the browser may
//     have left keyboard focus on a different control.
//   - back: returns to a parent view inside the pane. Back uses this action
//     while × and Escape still close the pane.
//   - headingRef: lets a host return focus to the heading after an internal
//     navigation removes the control that previously held focus.
//   - bodyRef: lets a host preserve the pane body's reading position when
//     it swaps between related views inside the same pane.
//   - sourcePositionKey: keeps the reading position through a resize while
//     this source or comparison is open. Changing it starts a new reading place.
//   - readingFooter: gives long evidence a persistent navigation bar. On
//     the root view, leading holds the route to related evidence, if any.
//     A nested view uses Back in that position instead.
export interface DetailPaneProps {
  place: DetailPanePlace;
  title: string;
  returnTo: string;
  sub?: React.ReactNode;
  onExpand?: () => void;
  onCollapse?: () => void;
  onClose: () => void;
  returnFocusTo?: HTMLElement;
  back?: { onClick: () => void; ref: React.Ref<HTMLButtonElement> };
  headingRef?: React.RefObject<HTMLHeadingElement | null>;
  bodyRef?: React.Ref<HTMLDivElement>;
  sourcePositionKey?: string;
  readingFooter?: { leading?: React.ReactNode };
  children: React.ReactNode;
}

// DetailPane renders one reading detail beside the work. The host renders
// it inside the column it replaces (rail) or anywhere (side, overlay,
// sheet); a rail pane measures that host column's left edge so it runs
// from the rail's left edge to the window's right edge and bottom.
export function DetailPane({
  place, title, returnTo, sub, onExpand, onCollapse, onClose, returnFocusTo, back,
  headingRef: hostHeading, bodyRef, sourcePositionKey, readingFooter, children,
}: DetailPaneProps) {
  const asideRef = useRef<HTMLElement | null>(null);
  const ownHeading = useRef<HTMLHeadingElement | null>(null);
  const headingRef = hostHeading ?? ownHeading;
  const openerRef = useRef<HTMLElement | null>(null);
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;
  const slotRef = useRef<number | null>(null);
  const remainingHeading = useRef<(() => HTMLElement | null) | undefined>(undefined);
  const headingID = "dp-h-" + React.useId().replace(/[^a-zA-Z0-9]/g, "");
  const sharesRightSlot = place === "side" || place === "overlay";
  // A side pane that would leave the stage under a phone column covers it
  // as the sheet; the width controls then have nothing left to change.
  const sideFits = useSyncExternalStore(subscribeToUsableWidth, sideFitsBesideStage, () => true);
  const shown: DetailPanePlace = place === "side" && !sideFits ? "sheet" : place;
  const coversStage = shown !== place;
  // Hide an unavailable width control in place so the browser reports
  // focus leaving it just as it does for the other header controls.
  const expand = coversStage ? undefined : onExpand;
  const collapse = place === "sheet" && !sideFits ? undefined : onCollapse;

  useLayoutEffect(() => {
    if (sourcePositionKey === undefined || typeof ResizeObserver === "undefined") return;
    const body = asideRef.current?.querySelector<HTMLElement>(":scope > .dp-body");
    if (body != null) return preservePaneSource(body);
  }, [sourcePositionKey]);

  // Record the opener before a side or overlay pane takes the right slot,
  // which can hide the Agents panel the opener sits in. Closing gives the
  // slot back before the effect below returns focus there.
  useLayoutEffect(() => {
    const aside = asideRef.current;
    const active = document.activeElement;
    openerRef.current = returnFocusTo ?? (active instanceof HTMLElement && aside !== null && !aside.contains(active)
      ? active : null);
  }, []);
  useLayoutEffect(() => {
    remainingHeading.current = undefined;
    if (!sharesRightSlot) return;
    const id = openDetailSlot(title, openerRef.current, () => headingRef.current);
    slotRef.current = id;
    return () => {
      slotRef.current = null;
      remainingHeading.current = closeDetailSlot(id);
    };
    // A new title is recorded below without taking the slot again.
  }, [sharesRightSlot]);
  useLayoutEffect(() => {
    if (slotRef.current !== null) retitleDetailSlot(slotRef.current, title);
  }, [title]);

  // When a pane covers the focused control or replaces it with another
  // header action, the browser blurs the hidden control. Move focus to
  // the pane's heading only if the browser left it on the page body.
  useEffect(() => {
    const pane = asideRef.current;
    const workspace = document.getElementById("highbay-workspace-view");
    if (workspace === null) return;
    const returnToReading = (event: FocusEvent) => {
      const previous = event.target;
      if (event.relatedTarget !== null || document.activeElement !== document.body ||
          !(previous instanceof HTMLElement) || previous.checkVisibility({ visibilityProperty: true })) return;
      const previousPane = previous.closest("[data-detail-pane]");
      if (previousPane !== null && previousPane !== pane) return;
      const heading = headingRef.current;
      if (heading?.checkVisibility({ visibilityProperty: true })) heading.focus({ preventScroll: true });
    };
    workspace.addEventListener("focusout", returnToReading);
    return () => workspace.removeEventListener("focusout", returnToReading);
  }, []);

  // Opening moves focus to the heading, and closing (by any control, or by
  // unmounting) returns focus to the control that opened the pane.
  useEffect(() => {
    headingRef.current?.focus({ preventScroll: true });
    return () => {
      if (typeof document === "undefined") return;
      const opener = openerRef.current;
      const fallback = remainingHeading.current;
      const restore = () => restoreDialogReturnFocus(document, null, opener, fallback);
      // Closing Details releases the slot before React reveals Agents.
      // Restore only after the opener is visible and focus still belongs
      // to the close action.
      if (fallback === undefined && opener?.closest("#highbay-agents[hidden]") != null) {
        const previousFocus = document.activeElement;
        window.requestAnimationFrame(() => {
          if (document.activeElement === previousFocus) restore();
        });
      } else {
        restore();
      }
    };
  }, []);

  // Escape closes the pane, the same as ×, unless a modal dialog
  // is open above it: Escape belongs to the top layer (the dialog's native
  // cancel closes it and returns focus into this pane).
  useEffect(() => {
    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || event.defaultPrevented ||
          document.querySelector("dialog[open], [role=menu][data-state=open]") !== null) return;
      onCloseRef.current();
    };
    document.addEventListener("keydown", handleKeyDown);
    return () => document.removeEventListener("keydown", handleKeyDown);
  }, []);

  // A rail pane runs from its host column's left edge to the stage's right
  // edge (the window's, or the left edge of the Agents panel docked at the
  // right, --workspace-dock-w), and from the stage body's top edge down: it
  // replaces the rail column inside the stage, below the change head, step
  // bar and tabs, so those stay visible while the pane is open. The host
  // column is the pane's parent. The pane records the column's resting top
  // (its current top plus every scroll amount above it) in --dp-rest-top; CSS moves
  // the fixed pane's top from that resting position up to the app bar as
  // the window scrolls and the header stack scrolls away (a
  // scroll-timeline animation in detail-pane.css, so JavaScript does no
  // work per scroll). A ResizeObserver on the host column, the stage
  // body, and the design studio header re-records the resting top only
  // when layout moves it: window resized, header grew, dock toggled.
  // When the parent already spans the stage (a pane hosted over the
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
      const stageEnd = window.innerWidth -
        Number.parseFloat(getComputedStyle(aside).getPropertyValue("--workspace-dock-w"));
      const studioHead = document.querySelector(".design-studio-head");
      watch(slot);
      watch(studioHead);
      watch(studioHead?.nextElementSibling);
      if (rect.width >= stageEnd * 0.98) {
        const anchor = studioHead?.nextElementSibling ?? slot;
        const railRect = anchor.querySelector(".stage-rail")?.getBoundingClientRect();
        if (railRect !== undefined && railRect.width > 0 && railRect.width < stageEnd * 0.98) {
          aside.dataset.measured = "true";
          aside.style.left = `${railRect.left}px`;
        } else {
          delete aside.dataset.measured;
          aside.style.left = `${Math.max(0, stageEnd - Math.min(520, stageEnd))}px`;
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

  return (
    <aside ref={asideRef} className="dp" data-place={shown} data-detail-pane=""
      data-reading-footer={readingFooter === undefined ? undefined : true}
      data-has-parent={back === undefined ? undefined : true} aria-labelledby={headingID}>
      <header className="dp-head">
        {readingFooter === undefined ? <button type="button" className="dp-back" aria-label={"Back to " + returnTo}
          ref={back?.ref} onClick={() => (back?.onClick ?? onClose)()}>
          <svg className="dp-back-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor"
            strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
            <path d="M19 12H5m6-7-7 7 7 7" />
          </svg>
          <span aria-hidden="true">←</span>
          <span>Back to {returnTo}</span>
        </button> : null}
        <div className="dp-titlerow">
          <h2 id={headingID} ref={headingRef} tabIndex={-1}>{title}</h2>
          {readingFooter === undefined ? onExpand === undefined ? null : (
            <button type="button" className="dp-expand" hidden={expand === undefined} onClick={expand}>Expand</button>
          ) : (onExpand ?? onCollapse) === undefined ? null : (
            <span className="dp-reading-width" hidden={(expand ?? collapse) === undefined}>
              <Button variant="ghost" aria-label={collapse === undefined ? "Expand" : "Collapse"}
                title={collapse === undefined ? "Expand" : "Collapse"}
                onClick={collapse ?? expand}>
                <Icon name={collapse === undefined ? "maximize" : "restore"} />
              </Button>
            </span>
          )}
          {readingFooter === undefined ? <button type="button" className="dp-close" aria-label={"Close " + title}
            onClick={() => onClose()}>
            <svg viewBox="0 0 20 20" fill="none" stroke="currentColor" strokeWidth="1.8"
              strokeLinecap="round" aria-hidden="true">
              <path d="m5 5 10 10M15 5 5 15" />
            </svg>
          </button> : null}
        </div>
        {sub === undefined ? null : <p className="dp-sub">{sub}</p>}
      </header>
      <div className="dp-body" ref={bodyRef}>{children}</div>
      {readingFooter === undefined ? null : (
        <footer className="dp-reading-footer">
          {back === undefined ? readingFooter.leading : (
            <Button ref={back.ref} variant="ghost" aria-label={"Back to " + returnTo}
              title={"Back to " + returnTo} onClick={back.onClick}>
              <Icon name="back" />
            </Button>
          )}
          <span className="dp-reading-close">
            <Button variant="ghost" aria-label={"Close " + title} title="Close" onClick={onClose}>
              <Icon name="close" />
            </Button>
          </span>
        </footer>
      )}
    </aside>
  );
}

// subscribeToUsableWidth calls back whenever the document's usable width
// changes: a window resize, or a classic scrollbar appearing or going,
// which resizes the root element without a resize event. Without a layout
// engine there is nothing to observe.
function subscribeToUsableWidth(onChange: () => void): () => void {
  if (typeof ResizeObserver === "undefined") return () => {};
  const observer = new ResizeObserver(onChange);
  observer.observe(document.documentElement);
  return () => observer.disconnect();
}

// sideFitsBesideStage reports whether the document's usable width (the
// window without a classic scrollbar) holds a side pane, its gutter and the
// narrowest stage. The pane width and gutter are the stylesheet's tokens,
// so the two cannot drift apart. A document that is not laid out reports
// no width: nothing is measured then, and a side pane docks.
function sideFitsBesideStage(): boolean {
  const root = document.documentElement;
  if (root.clientWidth === 0) return true;
  const tokens = window.getComputedStyle(root);
  const needed = Number.parseFloat(tokens.getPropertyValue("--dp-side-width")) +
    Number.parseFloat(tokens.getPropertyValue("--dp-side-gutter")) + narrowestStage;
  return root.clientWidth >= needed;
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
