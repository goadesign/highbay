// Diagram viewport fitting, label measurement, and resize/zoom geometry.

export const SEQUENCE_FIXED_SCALE = 0.75;
export const C4_MIN_READABLE_SCALE = 0.62;
export const C4_MAX_SCALE = 0.78;

export interface DiagramBox {
  x: number;
  y: number;
  width: number;
  height: number;
}

export interface DiagramZoomAnchor {
  x: number;
  y: number;
  source: "wheel" | "reading";
}

export interface DiagramViewportLayout {
  scale: number;
  tx: number;
  ty: number;
  scrollX: boolean;
  scrollY: boolean;
  canvasWidth: number;
  canvasHeight: number;
  scrollLeft: number;
  scrollTop: number;
}

function clampScroll(value: number, max: number): number {
  if (max <= 0) return 0;
  return Math.min(max, Math.max(0, Math.round(value)));
}

// clampFittedOffset keeps the drawing inside the frame, as close to the
// requested position as its margins allow.
function clampFittedOffset(offset: number, minimum: number, maximum: number): number {
  return maximum < minimum ? (minimum + maximum) / 2 : Math.min(maximum, Math.max(minimum, offset));
}

// smallestDiagramLabel measures element names, relationship labels, and step
// text in screen pixels after the viewer lays out the SVG.
export function smallestDiagramLabel(stage: HTMLElement): number {
  const labels = stage.querySelectorAll<SVGTextElement>('text[data-field="name"], text[data-field="label"]');
  let smallest = Infinity;
  for (const label of Array.from(labels)) {
    if (!label.textContent?.trim()) continue;
    const glyph = label.querySelector("tspan") ?? label;
    const transform = glyph.getScreenCTM();
    if (transform === null) continue;
    const pixels = Number.parseFloat(getComputedStyle(glyph).fontSize) * Math.hypot(transform.c, transform.d);
    if (pixels > 0) smallest = Math.min(smallest, pixels);
  }
  return smallest;
}

// readingZoomAnchor keeps a visible selection in place. An untouched sequence
// starts at its topmost step so a narrow viewport does not hide the first call.
export function readingZoomAnchor(stage: HTMLElement, insetRight: number, startsSequence: boolean): DiagramZoomAnchor | undefined {
  const selection = stage.querySelector("g.node.selected, g.edge.mdl-selected, g.sequence-note.mdl-selected");
  const selectedLabel = selection?.querySelector('text[data-field="label"]') ?? selection;
  let target = selectedLabel?.getBoundingClientRect();
  if (target === undefined && startsSequence) {
    const steps = stage.querySelectorAll('g.edge text[data-field="label"], g.sequence-note text[data-field="label"]');
    for (const label of Array.from(steps)) {
      const box = label.getBoundingClientRect();
      if (box.height > 0 && (target === undefined || box.top < target.top)) target = box;
    }
  }
  if (target === undefined) return undefined;
  const frame = stage.getBoundingClientRect();
  const x = target.left + target.width / 2 - frame.left - stage.clientLeft;
  const y = target.top + target.height / 2 - frame.top - stage.clientTop;
  return x >= 0 && x <= stage.clientWidth - insetRight && y >= 0 && y <= stage.clientHeight
    ? { x, y, source: "reading" }
    : undefined;
}

// computeDiagramFit frames an opened diagram inside the visible stage.
// Inline previews keep readable typography and scroll within the frame when
// their content is larger than the available space.
export function computeDiagramFit(params: {
  box: DiagramBox;
  width: number;
  height: number;
  sequence: boolean;
  fitWhole?: boolean;
  insetRight?: number;
}): DiagramViewportLayout {
  const { box, width, height, sequence, fitWhole = false, insetRight = 0 } = params;
  const fitWidth = fitWhole && insetRight < width ? width - insetRight : width;
  const padding = Math.min(36, fitWidth / 4, height / 4);
  const widthScale = (fitWidth - 2 * padding) / box.width;
  const heightScale = (height - 2 * padding) / box.height;
  const wholeScale = Math.min(widthScale, heightScale);
  const scale = sequence
    ? (fitWhole ? Math.min(wholeScale, SEQUENCE_FIXED_SCALE) : SEQUENCE_FIXED_SCALE)
    : (fitWhole
      ? Math.min(wholeScale, C4_MAX_SCALE)
      : Math.min(Math.max(wholeScale, C4_MIN_READABLE_SCALE), C4_MAX_SCALE));
  const scaledWidth = box.width * scale;
  const scaledHeight = box.height * scale;
  const scrollX = scaledWidth > width - 2 * padding + 1;
  const scrollY = scaledHeight > height - 2 * padding + 1;
  const canvasWidth = scrollX ? Math.ceil(scaledWidth + 2 * padding) : width;
  const canvasHeight = scrollY ? Math.ceil(scaledHeight + 2 * padding) : height;
  const tx = scrollX ? padding - box.x * scale : (width - insetRight) / 2 - (box.x + box.width / 2) * scale;
  const ty = scrollY
    ? padding - box.y * scale
    : height / 2 - (box.y + box.height / 2) * scale;
  const scrollLeft = !scrollX || sequence || width < 640 ? 0 : clampScroll((canvasWidth - width) / 2 + insetRight / 2, canvasWidth - width);
  const scrollTop = 0;
  return { scale, tx, ty, scrollX, scrollY, canvasWidth, canvasHeight, scrollLeft, scrollTop };
}

// computeResizedDiagramState recalculates viewport fit after a container resize.
// When the person has not explicitly zoomed or panned, it re-fits cleanly for
// the new dimensions; when they chose a custom zoom level, it preserves that
// exact scale while keeping the drawing centered or reachable inside the frame.
export function computeResizedDiagramState(params: {
  box: DiagramBox;
  width: number;
  height: number;
  prevWidth: number;
  prevHeight: number;
  curScale: number;
  curTx: number;
  curTy: number;
  curScrollLeft: number;
  curScrollTop?: number;
  sequence: boolean;
  fitWhole?: boolean;
  userZoomed: boolean;
  hasPanned: boolean;
  insetRight?: number;
}): DiagramViewportLayout {
  const {
    box, width, height, prevWidth, prevHeight, curScale, curTx, curTy,
    curScrollLeft, curScrollTop = 0, sequence, fitWhole, userZoomed, hasPanned, insetRight = 0,
  } = params;
  if (!userZoomed && !hasPanned) {
    return computeDiagramFit({ box, width, height, sequence, fitWhole, insetRight });
  }
  const padding = Math.min(36, width / 4, height / 4);
  const scale = curScale;
  const scaledWidth = box.width * scale;
  const scaledHeight = box.height * scale;
  const scrollX = scaledWidth > width - 2 * padding + 1;
  const scrollY = scaledHeight > height - 2 * padding + 1;
  const canvasWidth = scrollX ? Math.ceil(scaledWidth + 2 * padding) : width;
  const canvasHeight = scrollY ? Math.ceil(scaledHeight + 2 * padding) : height;
  const visTx = curTx - curScrollLeft;
  const visTy = curTy - curScrollTop;
  const nextVisTx = width / 2 - (prevWidth / 2 - visTx);
  const nextVisTy = height / 2 - (prevHeight / 2 - visTy);
  const tx = scrollX ? padding - box.x * scale : width / 2 - (box.x + box.width / 2) * scale;
  const ty = scrollY ? padding - box.y * scale : height / 2 - (box.y + box.height / 2) * scale;
  const scrollLeft = scrollX ? clampScroll(tx - nextVisTx, canvasWidth - width) : 0;
  const scrollTop = scrollY ? clampScroll(ty - nextVisTy, canvasHeight - height) : 0;
  return { scale, tx, ty, scrollX, scrollY, canvasWidth, canvasHeight, scrollLeft, scrollTop };
}

// computeCenteredZoomLayout calculates the next zoomed layout in stage-viewport
// coordinates, keeping the diagram centered on button zoom, preserving the exact
// diagram point under a wheel cursor or scrolled/panned center on scrollable
// axes. Reading zoom also holds its anchor on a fitting axis when it can.
export function computeCenteredZoomLayout(params: {
  box: DiagramBox;
  width: number;
  height: number;
  curScale: number;
  curTx: number;
  curTy: number;
  curScrollLeft: number;
  curScrollTop: number;
  factor: number;
  hasPanned: boolean;
  sequence: boolean;
  anchor?: DiagramZoomAnchor;
  insetRight?: number;
}): DiagramViewportLayout | undefined {
  const {
    box, width, height, curScale, curTx, curTy, curScrollLeft, curScrollTop,
    factor, hasPanned, sequence, anchor, insetRight = 0,
  } = params;
  const padding = Math.min(36, width / 4, height / 4);
  const wholeScale = Math.min((width - 2 * padding) / box.width, (height - 2 * padding) / box.height);
  const minScale = Math.min(0.25, wholeScale * 0.5, curScale);
  const scale = Math.min(5, Math.max(minScale, curScale * factor));
  if (Math.abs(scale - curScale) < 1e-6) return undefined;
  const scaledWidth = box.width * scale;
  const scaledHeight = box.height * scale;
  const scrollX = scaledWidth > width - 2 * padding + 1;
  const scrollY = scaledHeight > height - 2 * padding + 1;
  const canvasWidth = scrollX ? Math.ceil(scaledWidth + 2 * padding) : width;
  const canvasHeight = scrollY ? Math.ceil(scaledHeight + 2 * padding) : height;
  const visTx = curTx - curScrollLeft;
  const visTy = curTy - curScrollTop;
  const centeredVisTx = (width - insetRight) / 2 - (box.x + box.width / 2) * scale;
  const centeredVisTy = height / 2 - (box.y + box.height / 2) * scale;
  const preserveView = hasPanned || anchor !== undefined || curScrollLeft > 0 || curScrollTop > 0;
  const pivotX = anchor?.x ?? (width - insetRight) / 2;
  const pivotY = anchor?.y ?? height / 2;
  const nextVisTx = preserveView ? pivotX - ((pivotX - visTx) / curScale) * scale : centeredVisTx;
  const nextVisTy = preserveView
    ? pivotY - ((pivotY - visTy) / curScale) * scale
    : (sequence ? padding - box.y * scale : centeredVisTy);
  const left = padding - box.x * scale;
  const top = padding - box.y * scale;
  const reading = anchor?.source === "reading";
  const tx = scrollX ? left : reading
    ? clampFittedOffset(nextVisTx, left, width - insetRight - padding - (box.x + box.width) * scale)
    : centeredVisTx;
  const ty = scrollY ? top : reading
    ? clampFittedOffset(nextVisTy, top, height - padding - (box.y + box.height) * scale)
    : centeredVisTy;
  const scrollLeft = scrollX ? clampScroll(tx - nextVisTx, canvasWidth - width) : 0;
  const scrollTop = scrollY ? clampScroll(ty - nextVisTy, canvasHeight - height) : 0;
  return { scale, tx, ty, scrollX, scrollY, canvasWidth, canvasHeight, scrollLeft, scrollTop };
}
