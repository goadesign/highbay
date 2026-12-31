// The room a diagram has on the page, and where it opens the details of a chosen
// item. One measurement decides that for the stylesheet and for the code that
// places details and scrolls to the item, so they always agree.
import { useEffect, useLayoutEffect, useState, type RefObject } from "react";
import { flushSync } from "react-dom";
import { C4_READING_SCALE } from "./diagram-layout";
import { useNarrowViewport } from "./stage";

// DetailsLayout is where details open. "over" floats them on the drawing. "below"
// and "beside" give them part of the drawing's room, once the person asks for
// them. "instead" gives them all of it until they close, where the drawing beside
// them would be too small for a box. "inline" puts them after a drawing that sits
// inside a page.
export type DetailsLayout = "over" | "below" | "beside" | "instead" | "inline";

// DIAGRAM_CARD_WIDTH is the width of floating details, set in diagram-card.css.
const DIAGRAM_CARD_WIDTH = 300;

// DIAGRAM_CARD_OFFSET is the space around floating details.
export const DIAGRAM_CARD_OFFSET = 12;

// CARD_COLUMN is the width of details beside the drawing, as a limit and a share
// of the diagram, and the gap before them. diagram.css sets the same column.
const CARD_COLUMN = { width: 320, share: 0.44, gap: 8 };

// SHORTEST_DIAGRAM_CARD is the least height details are useful at: their heading,
// Close and the first lines.
export const SHORTEST_DIAGRAM_CARD = 160;

// STANDARD_BOX is the size the viewer draws a box at when the design sets none,
// before scaling. It stands in until the drawing is there to measure.
const STANDARD_BOX = { width: 280, height: 180 };

// useClientLayoutEffect measures or moves focus before the next frame is painted.
export const useClientLayoutEffect = typeof window === "undefined" ? useEffect : useLayoutEffect;

// useDiagramRoom ends the diagram where a pane over the page starts. It then
// measures the diagram's own width, which that pane or the flow steps beside it
// can narrow, and the page's height above Agents, and returns where details open.
// The choice depends only on that room, the key and the largest box, so choosing
// another item, zooming and panning never change it. A diagram inside a page
// follows the window, like the page around it.
export function useDiagramRoom(stageRef: RefObject<HTMLElement | null>, { embedded, maximized, overlayOpen, ready }: {
  embedded: boolean;
  maximized: boolean;
  // True while the Independent review pane lies over the diagram's right edge.
  overlayOpen: boolean;
  ready: boolean;
}): DetailsLayout {
  const narrowWindow = useNarrowViewport();
  const [measured, setMeasured] = useState<DetailsLayout>();
  useClientLayoutEffect(() => {
    const area = stageRef.current?.parentElement;
    const figure = area?.parentElement;
    if (!area || !figure) return;
    const page = area.closest("main");
    const pane = overlayOpen ? area.ownerDocument.querySelector<HTMLElement>('.dp[data-place="overlay"]') : null;
    let room = Number.POSITIVE_INFINITY;
    const setRoom = (height: number) => {
      room = height;
      area.style.setProperty("--diagram-room", `${height}px`);
    };
    const measure = (show: (change: () => void) => void) => {
      if (area.clientWidth === 0) return;
      figure.style.setProperty("--diagram-pane-inset", `${coveredWidth(figure, pane)}px`);
      const { top, end } = pageRoom(page);
      // A maximized diagram fills the window below its toolbar, not the page.
      const height = maximized ? area.clientHeight : end - top;
      const layout = embedded ? undefined : detailsLayout(area, area.clientWidth, height);
      // Details that fill the room must not get the taller of the two rooms while
      // the layout changes: the browser would cut the reader's place short.
      setRoom(Math.min(room, height));
      show(() => setMeasured(layout));
      setRoom(height);
    };
    measure((change) => change());
    const resized = () => measure(flushSync);
    window.addEventListener("resize", resized);
    // Agents taking or returning its place resizes the page and hides or shows
    // the pane, without resizing the window.
    const observer = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(resized);
    for (const part of [area, page, pane]) if (part !== null) observer?.observe(part);
    return () => {
      window.removeEventListener("resize", resized);
      observer?.disconnect();
    };
  }, [stageRef, embedded, maximized, overlayOpen, ready]);
  return (embedded ? undefined : measured) ?? (narrowWindow ? "below" : embedded ? "inline" : "over");
}

// sharesRoom tells whether details take part of the drawing's room.
export function sharesRoom(layout: string | undefined): boolean {
  return layout === "below" || layout === "beside" || layout === "instead";
}

// shownDetailsLayout is the layout a diagram on the page has now.
export function shownDetailsLayout(stage: Element): string | undefined {
  return stage.closest<HTMLElement>("[data-details-layout]")?.dataset.detailsLayout;
}

// pageRoom is the part of the page a diagram can be seen in once it is scrolled
// there: below the top bar, or below the headings that stay in place while the
// page scrolls under them, and above the Agents box or panel.
export function pageRoom(page: Element | null): { top: number; end: number } {
  const topbar = document.querySelector(".workspace-top")?.getBoundingClientRect().bottom ?? 0;
  if (page === null) return { top: topbar, end: window.innerHeight };
  const frame = page.getBoundingClientRect();
  const scrolls = /auto|scroll/.test(window.getComputedStyle(page).overflowY);
  return { top: scrolls ? Math.max(topbar, frame.top) : topbar, end: screenEnd(frame) };
}

// screenEnd is where the visible part of the page ends: at the Agents box, or at
// the end of the page's scrolling area or window when that comes first.
export function screenEnd(page: DOMRect): number {
  const agents = document.querySelector(".workspace-activity-panel")?.getBoundingClientRect();
  return Math.min(
    window.innerHeight, page.bottom, agents === undefined || agents.width === 0 ? window.innerHeight : agents.top,
  );
}

// detailsLayout floats details only when they fit on either side of a box in the
// middle of the diagram. Otherwise they open below or beside the drawing, where
// the rest of the room still fits a box, with space around it if possible. When
// both do, the larger drawing wins: beside details in a short, wide room, above
// them in most others. When neither does, details open instead of the drawing.
function detailsLayout(area: Element, width: number, height: number): DetailsLayout {
  const box = largestBox(area);
  const margins = 2 * DIAGRAM_CARD_OFFSET;
  if ((width - box.width) / 2 >= DIAGRAM_CARD_WIDTH + margins) return "over";
  const room = height - (area.querySelector(".model-legend-space")?.getBoundingClientRect().height ?? 0);
  const aboveDetails = room - SHORTEST_DIAGRAM_CARD - margins;
  const besideDetails = width - Math.min(CARD_COLUMN.width, width * CARD_COLUMN.share) - CARD_COLUMN.gap;
  for (const around of [margins, 0]) {
    const fitsAbove = aboveDetails >= box.height + around;
    const fitsBeside = besideDetails >= box.width + around && room >= Math.max(box.height + around, SHORTEST_DIAGRAM_CARD);
    if (fitsAbove && fitsBeside) return width * aboveDetails >= besideDetails * room ? "below" : "beside";
    if (fitsAbove || fitsBeside) return fitsAbove ? "below" : "beside";
  }
  return "instead";
}

// largestBox is the width of the drawing's widest box and the height of its
// tallest one, at reading size.
function largestBox(area: Element): { width: number; height: number } {
  const drawn = [...area.querySelectorAll<SVGGraphicsElement>("g.nodes > g.node")].map((box) => box.getBBox());
  const boxes = drawn.length === 0 ? [STANDARD_BOX] : drawn;
  return {
    width: Math.max(...boxes.map((box) => box.width)) * C4_READING_SCALE,
    height: Math.max(...boxes.map((box) => box.height)) * C4_READING_SCALE,
  };
}

// coveredWidth is how much of the diagram's right side a pane covers once it has
// slid in: offsetLeft leaves out that slide. A hidden pane covers nothing. A
// full-width pane replaces the diagram until the person returns, so no part of
// the diagram is left to fit.
function coveredWidth(figure: Element, pane: HTMLElement | null): number {
  if (pane === null || pane.getClientRects().length === 0 || window.getComputedStyle(pane).visibility !== "visible") return 0;
  const frame = figure.getBoundingClientRect();
  const visible = pane.offsetLeft - frame.left;
  return visible > 0 && visible < frame.width ? frame.width - visible : 0;
}
