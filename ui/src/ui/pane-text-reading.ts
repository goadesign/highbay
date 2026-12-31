// Keep the text a person is reading in its pane when wrapped text reflows.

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

// firstWholeLine is the start of the first line that the top of the pane doesn't
// cut. Text that wraps again moves its words between lines, and this one stays.
function firstWholeLine(pane: HTMLElement, { left, top, bottom }: DOMRect): TextPlace | null {
  const x = left + Number.parseFloat(getComputedStyle(pane).paddingInlineStart) + 1;
  const place = textAtPoint(x, top + 5, top, bottom);
  if (place === null || place.inset > -2) return place;
  return textAtPoint(x, place.line.getBoundingClientRect().bottom + 5, top, bottom) ?? place;
}

// textAfterHeading is the first text after a heading that is still in view, even
// when that text is below the pane. Another layout can keep the heading above the
// text, so the heading itself holds no place.
function textAfterHeading(heading: Element | null, { top }: DOMRect): TextPlace | null {
  const next = heading?.nextElementSibling;
  if (heading === null || next == null || heading.getBoundingClientRect().bottom <= top) return null;
  const node = document.createTreeWalker(next, NodeFilter.SHOW_TEXT).nextNode();
  if (!(node instanceof Text) || node.length === 0) return null;
  const line = document.createRange();
  line.setStart(node, 0);
  line.setEnd(node, 1);
  return { line, inset: line.getBoundingClientRect().top - top };
}

// BlockPlace belongs to one block of text at the last measured pane size.
interface BlockPlace extends TextPlace {
  source: HTMLElement;
  width: number;
  height: number;
  scrollTop: number;
}

// preservePaneSource follows the selected source in a single-file pane. The
// source can stay mounted while Agents covers the pane and its layout is absent.
export function preservePaneSource(pane: HTMLElement): () => void {
  return preserveText(pane, (text) => text.closest("pre.source-code"), ({ left, top, bottom }) =>
    textAtPoint(left + pane.clientWidth / 2, top + 5, top, bottom));
}

// preservePaneProse does the same for the paragraphs and lists of a pane that
// scrolls its own text. heading selects a heading that scrolls with that text in
// some of the pane's layouts and stays above it in the others.
export function preservePaneProse(pane: HTMLElement, heading: string): () => void {
  return preserveText(pane, (text) => pane.contains(text) ? pane : null, (viewport) =>
    textAfterHeading(pane.querySelector(heading), viewport) ?? firstWholeLine(pane, viewport));
}

// preserveText holds the text that sample finds at the top of the pane while the
// pane changes its size and layout. When a larger pane can't scroll that far, the
// text returns to the top once the pane is smaller again. blockOf finds the block
// that an element's text belongs to.
function preserveText(
  pane: HTMLElement,
  blockOf: (text: Element) => Element | null,
  sample: (viewport: DOMRect) => TextPlace | null,
): () => void {
  let reading: BlockPlace | null = null;
  const sameSize = (place: BlockPlace) => place.width === place.source.clientWidth && place.height === pane.clientHeight;
  const sourceContains = (place: BlockPlace) => pane.contains(place.source) && place.source.clientWidth > 0 &&
    !place.line.collapsed && place.source.contains(place.line.commonAncestorContainer);
  const remember = () => {
    // An unmeasured pane has no visible character to sample.
    if (pane.clientWidth === 0 || pane.clientHeight === 0) return;
    // Keep the same character through layout and the scroll it causes.
    // After a real scroll, sample the newly visible text instead.
    if (reading !== null && sourceContains(reading) &&
        (!sameSize(reading) || pane.scrollTop === reading.scrollTop || getComputedStyle(pane).visibility !== "visible")) return;
    reading = null;
    if (pane.scrollTop <= 0) return;
    const place = sample(pane.getBoundingClientRect());
    if (place === null) return;
    const text = place.line.startContainer.parentElement;
    const source = text === null ? null : blockOf(text);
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
          (event.target instanceof Element && blockOf(event.target) !== null)))) return;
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
