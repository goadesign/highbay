// Pure viewport fitting, readable typography scaling, horizontal scroll sizing,
// and resize/zoom geometry helpers shared by DesignDiagram and unit tests.

export const SEQUENCE_FIXED_SCALE = 0.75;
export const C4_MIN_READABLE_SCALE = 0.62;
export const C4_MAX_SCALE = 0.78;

export interface DiagramBox {
  x: number;
  y: number;
  width: number;
  height: number;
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

// computeDiagramFit computes readable initial or whole-diagram layout bounds.
// Sequence diagrams hold a fixed readable typography scale (~12-16.5px text)
// regardless of step count, C4 diagrams clamp into a readable band on narrow
// and wide screens alike, and wide drawings scroll sideways inside their frame
// instead of shrinking below readable text size.
export function computeDiagramFit(params: {
  box: DiagramBox;
  width: number;
  height: number;
  sequence: boolean;
  readable: boolean;
  fitWhole?: boolean;
}): DiagramViewportLayout {
  const { box, width, height, sequence, readable, fitWhole = false } = params;
  const padding = Math.min(36, width / 4, height / 4);
  const widthScale = (width - 2 * padding) / box.width;
  const heightScale = (height - 2 * padding) / box.height;
  const wholeScale = Math.min(widthScale, heightScale);
  const scale = sequence
    ? (fitWhole ? Math.min(wholeScale, SEQUENCE_FIXED_SCALE) : SEQUENCE_FIXED_SCALE)
    : (fitWhole
      ? Math.min(wholeScale, C4_MAX_SCALE)
      : Math.min(Math.max(wholeScale, readable ? 0.6 : C4_MIN_READABLE_SCALE), C4_MAX_SCALE));
  const scaledWidth = box.width * scale;
  const scaledHeight = box.height * scale;
  const scrollX = scaledWidth > width - 2 * padding + 1;
  const scrollY = scaledHeight > height - 2 * padding + 1;
  const canvasWidth = scrollX ? Math.ceil(scaledWidth + 2 * padding) : width;
  const canvasHeight = scrollY ? Math.ceil(scaledHeight + 2 * padding) : height;
  const tx = scrollX ? padding - box.x * scale : width / 2 - (box.x + box.width / 2) * scale;
  const ty = scrollY
    ? padding - box.y * scale
    : height / 2 - (box.y + box.height / 2) * scale;
  const scrollLeft = !scrollX || sequence ? 0 : clampScroll((canvasWidth - width) / 2, canvasWidth - width);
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
  readable: boolean;
  userZoomed: boolean;
  hasPanned: boolean;
}): DiagramViewportLayout {
  const {
    box, width, height, prevWidth, prevHeight, curScale, curTx, curTy,
    curScrollLeft, curScrollTop = 0, sequence, readable, userZoomed, hasPanned,
  } = params;
  if (!userZoomed && !hasPanned) {
    return computeDiagramFit({ box, width, height, sequence, readable });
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
// diagram point under a wheel cursor or scrolled/panned center, and placing all
// scrolled SVG content at non-negative coordinates reachable via scrollLeft/scrollTop.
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
  cursor?: { x: number; y: number };
}): DiagramViewportLayout | undefined {
  const {
    box, width, height, curScale, curTx, curTy, curScrollLeft, curScrollTop,
    factor, hasPanned, sequence, cursor,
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
  const centeredVisTx = width / 2 - (box.x + box.width / 2) * scale;
  const centeredVisTy = height / 2 - (box.y + box.height / 2) * scale;
  const preserveView = hasPanned || cursor !== undefined || curScrollLeft > 0 || curScrollTop > 0;
  const pivotX = cursor?.x ?? width / 2;
  const pivotY = cursor?.y ?? height / 2;
  const nextVisTx = !scrollX || !preserveView
    ? centeredVisTx
    : pivotX - ((pivotX - visTx) / curScale) * scale;
  const nextVisTy = !scrollY
    ? centeredVisTy
    : !preserveView
      ? (sequence ? padding - box.y * scale : centeredVisTy)
      : pivotY - ((pivotY - visTy) / curScale) * scale;
  const tx = scrollX ? padding - box.x * scale : nextVisTx;
  const ty = scrollY ? padding - box.y * scale : nextVisTy;
  const scrollLeft = scrollX ? clampScroll(tx - nextVisTx, canvasWidth - width) : 0;
  const scrollTop = scrollY ? clampScroll(ty - nextVisTy, canvasHeight - height) : 0;
  return { scale, tx, ty, scrollX, scrollY, canvasWidth, canvasHeight, scrollLeft, scrollTop };
}

// computeCenteredZoom calculates the next diagram scale and translation for a
// zoom step: centered by default, pinned to the top padding for oversized
// sequence diagrams before manual panning, and re-centered once zooming out
// fits back inside the viewport.
export function computeCenteredZoom(params: {
  box: DiagramBox;
  width: number;
  height: number;
  curScale: number;
  curTx: number;
  curTy: number;
  factor: number;
  hasPanned: boolean;
  sequence: boolean;
  cursor?: { x: number; y: number };
}): { scale: number; tx: number; ty: number } | undefined {
  const { box, width, height, curScale, curTx, curTy, factor, hasPanned, sequence, cursor } = params;
  const padding = Math.min(36, width / 4, height / 4);
  const wholeScale = Math.min((width - 2 * padding) / box.width, (height - 2 * padding) / box.height);
  const minScale = Math.min(0.25, wholeScale * 0.5, curScale);
  const nextScale = Math.min(5, Math.max(minScale, curScale * factor));
  if (Math.abs(nextScale - curScale) < 1e-6) return undefined;
  const centeredTx = width / 2 - (box.x + box.width / 2) * nextScale;
  const centeredTy = height / 2 - (box.y + box.height / 2) * nextScale;
  const fitsX = box.width * nextScale <= width - 24;
  const fitsY = box.height * nextScale <= height - 2 * padding;
  const pivotX = cursor?.x ?? width / 2;
  const pivotY = cursor?.y ?? height / 2;
  const tx = !hasPanned || fitsX ? centeredTx : pivotX - ((pivotX - curTx) / curScale) * nextScale;
  const ty = !hasPanned
    ? (sequence && !fitsY ? padding - box.y * nextScale : centeredTy)
    : (fitsY ? centeredTy : pivotY - ((pivotY - curTy) / curScale) * nextScale);
  return { scale: nextScale, tx, ty };
}
