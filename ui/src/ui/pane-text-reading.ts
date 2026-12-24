// Keep the visible source fragment in the pane when wrapped text reflows.

// TextPlace remembers one laid-out fragment and its distance from the visible top.
export interface TextPlace {
  line: Range;
  inset: number;
}

// Scroll keys let the reader take over while the pane is resizing.
export const readingScrollKeys = new Set([" ", "ArrowUp", "ArrowDown", "PageUp", "PageDown", "Home", "End"]);
export const readingScrollInputs = ["wheel", "touchmove", "pointerdown", "keydown"];

// textAtPoint asks the browser for the nearest text without walking code lines.
export function textAtPoint(x: number, y: number, top: number, bottom: number): TextPlace | null {
  if (y >= bottom) return null;
  const caret = document.caretPositionFromPoint?.(x, y);
  const legacyCaret = document.caretPositionFromPoint === undefined ? document.caretRangeFromPoint?.(x, y) : null;
  const node = caret?.offsetNode ?? legacyCaret?.startContainer;
  const caretOffset = caret?.offset ?? legacyCaret?.startOffset;
  if (!(node instanceof Text) || caretOffset === undefined || node.length === 0) return null;
  const line = document.createRange();
  const offset = Math.min(caretOffset, node.length - 1);
  line.setStart(node, offset);
  line.setEnd(node, offset + 1);
  const text = line.getBoundingClientRect();
  return text.bottom <= top || text.top >= bottom ? null : { line, inset: text.top - top };
}

// restoreTextPlace adjusts only the pane scroll offset and lets the browser clamp it.
export function restoreTextPlace(place: TextPlace, pane: HTMLElement, top: number, bottom: number) {
  const line = place.line.getBoundingClientRect();
  const inset = Math.min(place.inset, bottom - top - line.height);
  pane.scrollTop += line.top - top - inset;
}

// SourcePlace belongs to one source block at the last measured pane size.
interface SourcePlace extends TextPlace {
  source: HTMLElement;
  width: number;
  height: number;
  scrollTop: number;
}

// preservePaneSource follows the selected source in a single-file pane. The
// source can stay mounted while Agents covers the pane and its layout is absent.
export function preservePaneSource(pane: HTMLElement): () => void {
  let reading: SourcePlace | null = null;
  const sameSize = (place: SourcePlace) => place.width === place.source.clientWidth && place.height === pane.clientHeight;
  const sourceContains = (place: SourcePlace) => pane.contains(place.source) && place.source.clientWidth > 0 &&
    !place.line.collapsed && place.source.contains(place.line.commonAncestorContainer);
  const remember = () => {
    // An unmeasured pane has no visible character to sample.
    if (pane.clientWidth === 0 || pane.clientHeight === 0) return;
    // Keep the same character through layout and the scroll it causes.
    // After a real scroll, sample the newly visible source instead.
    if (reading !== null && sourceContains(reading) &&
        (!sameSize(reading) || pane.scrollTop === reading.scrollTop || getComputedStyle(pane).visibility !== "visible")) return;
    reading = null;
    if (pane.scrollTop <= 0) return;
    const viewport = pane.getBoundingClientRect();
    const x = viewport.left + pane.clientWidth / 2;
    const place = textAtPoint(x, viewport.top + 5, viewport.top, viewport.bottom);
    if (place === null) return;
    const source = place.line.startContainer.parentElement?.closest("pre.source-code");
    if (!(source instanceof HTMLElement) || !pane.contains(source)) return;
    reading = { ...place, source, width: source.clientWidth, height: pane.clientHeight, scrollTop: pane.scrollTop };
  };
  const resized = () => {
    if (pane.clientWidth > 0 && pane.clientHeight > 0 &&
        reading !== null && sourceContains(reading) && !sameSize(reading)) {
      const { top, bottom } = pane.getBoundingClientRect();
      restoreTextPlace(reading, pane, top, bottom);
      reading.width = reading.source.clientWidth;
      reading.height = pane.clientHeight;
      reading.scrollTop = pane.scrollTop;
    }
    remember();
  };
  const userScroll = (event: Event) => {
    if (event instanceof KeyboardEvent &&
        (!readingScrollKeys.has(event.key) || !(event.target === pane ||
          (event.target instanceof Element && event.target.closest("pre.source-code") !== null)))) return;
    if (event instanceof PointerEvent && event.target !== pane) return;
    if (reading !== null && !sameSize(reading)) reading = null;
  };
  const observer = new ResizeObserver(resized);
  observer.observe(pane);
  pane.addEventListener("scroll", remember, { passive: true });
  for (const input of readingScrollInputs) pane.addEventListener(input, userScroll, { capture: true, passive: true });
  remember();
  return () => {
    observer.disconnect();
    pane.removeEventListener("scroll", remember);
    for (const input of readingScrollInputs) pane.removeEventListener(input, userScroll, true);
  };
}
