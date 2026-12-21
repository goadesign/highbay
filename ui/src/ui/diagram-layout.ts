// Diagram viewport fitting, label measurement, and resize/zoom geometry.
import type { ModelViewerHandle } from "@goadesign/model-viewer";

export const SEQUENCE_READING_SCALE = 0.75;
export const C4_MIN_READABLE_SCALE = 0.62;
export const C4_MAX_SCALE = 0.78;

export interface DiagramBox {
  x: number;
  y: number;
  width: number;
  height: number;
}

// SequenceStart pairs the first row's horizontal bounds with its participant
// names so a narrow reading viewport can prioritize the exchange.
interface SequenceStart extends Pick<DiagramBox, "x" | "width"> {
  participants?: Pick<DiagramBox, "x" | "width">;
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

// DiagramViewportPosition records which part of an SVG was under the old
// viewport before resizing can clamp its scroll offsets.
export interface DiagramViewportPosition {
  prevWidth: number;
  prevHeight: number;
  curScale: number;
  curTx: number;
  curTy: number;
  curScrollLeft: number;
  curScrollTop: number;
}

export function sameDiagramViewport(left: DiagramViewportPosition, right: DiagramViewportPosition): boolean {
  return left.prevWidth === right.prevWidth && left.prevHeight === right.prevHeight &&
    left.curScale === right.curScale && left.curTx === right.curTx && left.curTy === right.curTy &&
    left.curScrollLeft === right.curScrollLeft && left.curScrollTop === right.curScrollTop;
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

// sequenceStart frames the first exchange with its participant names when
// they fit at reading scale. The drawing's other columns stay scrollable.
function sequenceStart(drawing: SVGGraphicsElement): SequenceStart | undefined {
  const row = drawing.querySelector("g.edges > :is(g.edge, g.sequence-note)");
  if (!(row instanceof SVGGraphicsElement)) return undefined;
  const { x, width } = row.getBBox();
  const exchange = { x, width };
  const drawingToScreen = drawing.getScreenCTM();
  const prefix = row.id.match(/^g\d+-/)?.[0];
  if (prefix === undefined || drawingToScreen === null || drawingToScreen.a <= 0) return exchange;
  let left = x;
  let right = x + width;
  for (const key of [row.getAttribute("data-from"), row.getAttribute("data-to")]) {
    if (key === null) continue;
    const name = drawing.querySelector(`#${CSS.escape(prefix + key)} text[data-field="name"]`);
    if (name === null) continue;
    const bounds = name.getBoundingClientRect();
    left = Math.min(left, (bounds.left - drawingToScreen.e) / drawingToScreen.a);
    right = Math.max(right, (bounds.right - drawingToScreen.e) / drawingToScreen.a);
  }
  return { ...exchange, participants: { x: left, width: right - left } };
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
  sequenceStart?: SequenceStart;
}): DiagramViewportLayout {
  const { box, width, height, sequence, fitWhole = false, insetRight = 0, sequenceStart } = params;
  const fitWidth = fitWhole && insetRight < width ? width - insetRight : width;
  const padding = Math.min(36, fitWidth / 4, height / 4);
  const widthScale = (fitWidth - 2 * padding) / box.width;
  const heightScale = (height - 2 * padding) / box.height;
  const wholeScale = Math.min(widthScale, heightScale);
  const scale = sequence
    ? (fitWhole ? Math.min(wholeScale, SEQUENCE_READING_SCALE) : SEQUENCE_READING_SCALE)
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
  const participants = sequenceStart?.participants;
  const start = participants !== undefined && participants.width * scale + 8 <= fitWidth ? participants : sequenceStart;
  const startX = sequence
    ? (start === undefined ? 0 : tx + (start.x + start.width / 2) * scale - fitWidth / 2)
    : (width < 640 ? 0 : (canvasWidth - width) / 2 + insetRight / 2);
  const scrollLeft = scrollX ? clampScroll(startX, canvasWidth - width) : 0;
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
  sequenceStart?: SequenceStart;
}): DiagramViewportLayout {
  const {
    box, width, height, prevWidth, prevHeight, curScale, curTx, curTy,
    curScrollLeft, curScrollTop = 0, sequence, fitWhole, userZoomed, hasPanned, insetRight = 0, sequenceStart,
  } = params;
  if (!userZoomed && !hasPanned) {
    const original = sequence ? computeDiagramFit({
      box, width: prevWidth, height: prevHeight, sequence, fitWhole, insetRight, sequenceStart,
    }) : undefined;
    // Native scrollbars, touch and keyboard can move the view without a
    // drag on the drawing. Keep that position when the stage grows.
    if (original === undefined ||
      (Math.abs(curScrollLeft - original.scrollLeft) <= 1 && Math.abs(curScrollTop - original.scrollTop) <= 1)) {
      return computeDiagramFit({ box, width, height, sequence, fitWhole, insetRight, sequenceStart });
    }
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

// readDiagramCanvas returns the active SVG, g.zoom element, real content bounds,
// and visible stage viewport dimensions for centered fitting and zooming.
function readDiagramCanvas(stage: HTMLElement) {
  const svg = stage.querySelector("svg");
  const drawing = svg?.querySelector("g.zoom");
  if (!(svg instanceof SVGSVGElement) || !(drawing instanceof SVGGraphicsElement)) return undefined;
  let box: DOMRect;
  try {
    box = drawing.getBBox();
  } catch {
    return undefined;
  }
  const width = stage.clientWidth;
  const height = stage.clientHeight;
  if (box.width <= 0 || box.height <= 0 || width <= 0 || height <= 0) return undefined;
  return { svg, drawing, box, width, height };
}

function applyDiagramLayout(
  stage: HTMLElement,
  scroller: HTMLElement | null,
  svg: SVGSVGElement,
  drawing: SVGGraphicsElement,
  layout: DiagramViewportLayout,
) {
  drawing.setAttribute("transform", `translate(${layout.tx}, ${layout.ty}) scale(${layout.scale})`);
  svg.setAttribute("width", String(layout.canvasWidth));
  svg.setAttribute("height", String(layout.canvasHeight));
  if (layout.scrollX) {
    stage.dataset.scrollX = "true";
    stage.style.setProperty("--diagram-scroll-width", `${layout.canvasWidth}px`);
  } else {
    delete stage.dataset.scrollX;
    stage.style.removeProperty("--diagram-scroll-width");
  }
  if (layout.scrollY) {
    stage.dataset.scrollY = "true";
    stage.style.setProperty("--diagram-scroll-height", `${layout.canvasHeight}px`);
  } else {
    delete stage.dataset.scrollY;
    stage.style.removeProperty("--diagram-scroll-height");
  }
  if (scroller !== null) {
    // Model's keyboard selects diagram elements. The enclosing scroll area
    // gives keyboard users the same viewport movement as a touch swipe.
    if (stage.dataset.diagramPresentation === "sequence") {
      if (layout.scrollX || layout.scrollY) scroller.tabIndex = 0;
      else scroller.removeAttribute("tabindex");
    }
    scroller.scrollLeft = layout.scrollLeft;
    scroller.scrollTop = layout.scrollTop;
  }
}

function readCurrentTransform(drawing: SVGGraphicsElement) {
  const raw = drawing.getAttribute("transform") ?? "";
  const scaleMatch = raw.match(/scale\(([^)]+)\)/);
  const transMatch = raw.match(/translate\(([^,]+),\s*([^)]+)\)/);
  return {
    curScale: scaleMatch !== null ? Number.parseFloat(scaleMatch[1]) || 1 : 1,
    curTx: transMatch !== null ? Number.parseFloat(transMatch[1]) || 0 : 0,
    curTy: transMatch !== null ? Number.parseFloat(transMatch[2]) || 0 : 0,
  };
}

// readDiagramViewport reads the current view while its stage still has the
// old dimensions. Its scroll values can change once the figure is resized.
export function readDiagramViewport(stage: HTMLElement, scroller: HTMLElement | null): DiagramViewportPosition | undefined {
  const canvas = readDiagramCanvas(stage);
  if (canvas === undefined) return undefined;
  return {
    ...readCurrentTransform(canvas.drawing), prevWidth: canvas.width, prevHeight: canvas.height,
    curScrollLeft: scroller?.scrollLeft ?? 0, curScrollTop: scroller?.scrollTop ?? 0,
  };
}

// fitDiagramCentered frames the real SVG bounds in an opened view or keeps a
// scrollable, readable scale in an inline preview.
export function fitDiagramCentered(
  stage: HTMLElement,
  scroller: HTMLElement | null,
  diagram: ModelViewerHandle,
  options: { sequence: boolean; fitWhole: boolean; insetRight?: number },
) {
  const canvas = readDiagramCanvas(stage);
  if (canvas === undefined) {
    diagram.fit();
    return;
  }
  const layout = computeDiagramFit({
    box: canvas.box,
    width: canvas.width,
    height: canvas.height,
    sequence: options.sequence,
    fitWhole: options.fitWhole,
    insetRight: options.insetRight,
    sequenceStart: options.sequence && !options.fitWhole ? sequenceStart(canvas.drawing) : undefined,
  });
  applyDiagramLayout(stage, scroller, canvas.svg, canvas.drawing, layout);
}

export function refitDiagramOnResize(
  stage: HTMLElement,
  scroller: HTMLElement | null,
  options: {
    prevWidth: number;
    prevHeight: number;
    sequence: boolean;
    fitWhole: boolean;
    userZoomed: boolean;
    hasPanned: boolean;
    insetRight?: number;
    before?: DiagramViewportPosition;
  },
) {
  const canvas = readDiagramCanvas(stage);
  if (canvas === undefined) return;
  const before = options.before ?? {
    ...readCurrentTransform(canvas.drawing), prevWidth: options.prevWidth, prevHeight: options.prevHeight,
    curScrollLeft: scroller?.scrollLeft ?? 0, curScrollTop: scroller?.scrollTop ?? 0,
  };
  const layout = computeResizedDiagramState({
    ...before,
    box: canvas.box,
    width: canvas.width,
    height: canvas.height,
    sequence: options.sequence,
    fitWhole: options.fitWhole,
    userZoomed: options.userZoomed,
    hasPanned: options.hasPanned,
    insetRight: options.insetRight,
    sequenceStart: options.sequence && !options.fitWhole ? sequenceStart(canvas.drawing) : undefined,
  });
  applyDiagramLayout(stage, scroller, canvas.svg, canvas.drawing, layout);
}

// zoomDiagramCentered keeps the diagram's real bounding box centered in the
// viewport while zooming in or out, preserves the readable top edge of an
// oversized sequence before manual panning, and re-centers smoothly whenever
// zooming out fits the diagram back inside the viewport after manual panning.
export function zoomDiagramCentered(
  stage: HTMLElement,
  scroller: HTMLElement | null,
  factor: number,
  hasPanned: boolean,
  sequence: boolean,
  anchor?: DiagramZoomAnchor,
  insetRight = 0,
): boolean {
  const canvas = readDiagramCanvas(stage);
  if (canvas === undefined) return false;
  const { svg, drawing, box, width, height } = canvas;
  const { curScale, curTx, curTy } = readCurrentTransform(drawing);
  const layout = computeCenteredZoomLayout({
    box,
    width,
    height,
    curScale,
    curTx,
    curTy,
    curScrollLeft: scroller?.scrollLeft ?? 0,
    curScrollTop: scroller?.scrollTop ?? 0,
    factor,
    hasPanned,
    sequence,
    anchor,
    insetRight,
  });
  if (layout === undefined) return false;
  applyDiagramLayout(stage, scroller, svg, drawing, layout);
  return true;
}
