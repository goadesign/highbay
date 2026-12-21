// Diagram viewport fitting, label measurement, and resize/zoom geometry.
import type { ModelViewerHandle } from "@goadesign/model-viewer";

export const SEQUENCE_READING_SCALE = 0.75;
export const C4_READING_SCALE = 0.78;

export interface DiagramBox {
  x: number;
  y: number;
  width: number;
  height: number;
}

// DiagramReadingArea frames an exchange or a selected service with its
// surrounding names and connections when they fit at reading scale.
interface DiagramReadingArea {
  focus: DiagramBox;
  context: DiagramBox;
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

// readingArea starts on the selected service, affected path, or a complete
// connection at reading scale. Large layouts remain scrollable around it.
function readingArea(
  drawing: SVGGraphicsElement, sequence: boolean, width: number, height: number,
): DiagramReadingArea | undefined {
  const world = drawing.getScreenCTM();
  if (world === null || world.a <= 0 || world.d <= 0) return undefined;
  if (sequence) {
    const first = drawing.querySelector("g.edges > :is(g.edge, g.sequence-note)");
    return first === null ? undefined : connectionArea(drawing, world, first, first.matches("g.edge") ? first : undefined);
  }
  const edges = [...drawing.querySelectorAll("g.edges > g.edge")];
  const selected = drawing.querySelector("g.node.selected, g.edge.mdl-selected");
  const affectedEdges = edges.filter(edge => edge.classList.contains("mdl-highlighted"));
  const service = selected ?? (affectedEdges.length === 0 ? drawing.querySelector("g.node.mdl-highlighted") : null);
  const focus = service?.querySelector('text[data-field="name"], text[data-field="label"]') ?? service;
  const connections = service === null ? (affectedEdges.length > 0 ? affectedEdges : edges)
    : service.matches("g.edge") ? [service] : edges.filter(edge =>
      ["data-from", "data-to"].some(attribute => service === diagramParticipant(drawing, edge, attribute)));
  let closest: DiagramReadingArea | undefined;
  let leastOverflow = Infinity;
  const frame = { width, height };
  for (const edge of connections) {
    const label = edge.querySelector('text[data-field="label"]') ?? edge;
    const area = connectionArea(drawing, world, focus ?? label, edge, frame);
    const overflow = c4ReadingOverflow(area.context, frame);
    if (overflow <= 1) return area;
    if (overflow < leastOverflow) {
      closest = area;
      leastOverflow = overflow;
    }
  }
  if (closest !== undefined) return closest;
  const first = focus ?? drawing.querySelector("g.nodes > g.node");
  return first === null ? undefined : connectionArea(drawing, world, first);
}

// connectionArea keeps the call and both endpoints together. A C4 frame can
// include descriptions or just service types when space is tighter.
function connectionArea(
  drawing: SVGGraphicsElement, world: DOMMatrix, focus: Element, edge?: Element,
  frame?: { width: number; height: number },
): DiagramReadingArea {
  const members = edge === undefined ? [] : ["data-from", "data-to"].flatMap(attribute => {
    const name = diagramParticipant(drawing, edge, attribute)?.querySelector('text[data-field="name"]');
    return name == null ? [] : [name];
  });
  const primary = edge === undefined ? [focus] : [focus, edge, ...members];
  const focusBounds = diagramBounds(world, [focus]);
  const context = diagramBounds(world, primary);
  if (frame !== undefined && c4ReadingOverflow(context, frame) <= 1) {
    // Model draws the optional type immediately after the name, in the
    // same text group as the optional description.
    const types = members.flatMap(name => {
      const type = name.nextElementSibling;
      return type?.matches('text:not([data-field])') ? [type] : [];
    });
    const descriptions = members.flatMap(name => {
      const description = name.parentElement?.querySelector('text[data-field="description"]');
      return description == null ? [] : [description];
    });
    for (const labels of [[...types, ...descriptions], types]) {
      if (labels.length === 0) continue;
      const bounds = diagramBounds(world, [...primary, ...labels]);
      if (c4ReadingOverflow(bounds, frame) <= 1) {
        return { focus: focusBounds, context: bounds };
      }
    }
  }
  return { focus: focusBounds, context };
}

// c4ReadingOverflow ranks connections by how much space they need at the
// opening scale. A ratio of one fits with room for scroll rounding.
function c4ReadingOverflow(box: DiagramBox, frame: { width: number; height: number }): number {
  return Math.max(
    (box.width * C4_READING_SCALE + 2) / frame.width,
    (box.height * C4_READING_SCALE + 2) / frame.height,
  );
}

// diagramParticipant resolves Model's endpoints within the owning SVG.
function diagramParticipant(drawing: SVGGraphicsElement, edge: Element, attribute: string): Element | null {
  const prefix = edge.id.match(/^g\d+-/)?.[0];
  const key = edge.getAttribute(attribute);
  return prefix === undefined || key === null ? null : drawing.querySelector(`#${CSS.escape(prefix + key)}`);
}

// diagramBounds maps rendered labels back to coordinates inside the drawing.
function diagramBounds(world: DOMMatrix, elements: readonly Element[]): DiagramBox {
  const bounds = elements.map(element => element.getBoundingClientRect());
  const left = Math.min(...bounds.map(box => box.left));
  const top = Math.min(...bounds.map(box => box.top));
  const right = Math.max(...bounds.map(box => box.right));
  const bottom = Math.max(...bounds.map(box => box.bottom));
  return { x: (left - world.e) / world.a, y: (top - world.f) / world.d,
    width: (right - left) / world.a, height: (bottom - top) / world.d };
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
  readingStart?: DiagramReadingArea;
}): DiagramViewportLayout {
  const { box, width, height, sequence, fitWhole = false, insetRight = 0, readingStart } = params;
  const fitWidth = insetRight < width ? width - insetRight : width;
  const padding = Math.min(36, fitWidth / 4, height / 4);
  const widthScale = (fitWidth - 2 * padding) / box.width;
  const heightScale = (height - 2 * padding) / box.height;
  const wholeScale = Math.min(widthScale, heightScale);
  const readingScale = sequence ? SEQUENCE_READING_SCALE : C4_READING_SCALE;
  const scale = fitWhole ? Math.min(wholeScale, readingScale) : readingScale;
  const scaledWidth = box.width * scale;
  const scaledHeight = box.height * scale;
  const scrollX = scaledWidth > fitWidth - 2 * padding + 1;
  const scrollY = scaledHeight > height - 2 * padding + 1;
  const canvasWidth = scrollX ? Math.ceil(scaledWidth + 2 * padding + insetRight) : width;
  const canvasHeight = scrollY ? Math.ceil(scaledHeight + 2 * padding) : height;
  const tx = scrollX ? padding - box.x * scale : (width - insetRight) / 2 - (box.x + box.width / 2) * scale;
  const ty = scrollY
    ? padding - box.y * scale
    : height / 2 - (box.y + box.height / 2) * scale;
  const context = readingStart?.context;
  const textInset = sequence ? 8 : 2;
  const start = context !== undefined && context.width * scale + textInset <= fitWidth &&
    (sequence || context.height * scale + textInset <= height)
    ? context : readingStart?.focus;
  const startMargin = start === undefined ? 0 : Math.max(0, (fitWidth - start.width * scale) / 2);
  const startX = start === undefined ? 0 : tx + start.x * scale -
    (sequence ? startMargin : Math.min(24, startMargin));
  const startY = sequence || start === undefined ? 0 : ty + (start.y + start.height / 2) * scale - height / 2;
  const scrollLeft = scrollX ? clampScroll(startX, canvasWidth - width) : 0;
  const scrollTop = scrollY ? clampScroll(startY, canvasHeight - height) : 0;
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
  readingStart?: DiagramReadingArea;
  previousReadingStart?: DiagramReadingArea;
}): DiagramViewportLayout {
  const {
    box, width, height, prevWidth, prevHeight, curScale, curTx, curTy,
    curScrollLeft, curScrollTop = 0, sequence, fitWhole, userZoomed, hasPanned, insetRight = 0, readingStart,
    previousReadingStart = readingStart,
  } = params;
  if (!userZoomed && !hasPanned) {
    const original = computeDiagramFit({
      box, width: prevWidth, height: prevHeight, sequence, fitWhole, insetRight, readingStart: previousReadingStart,
    });
    // Native scrollbars, touch and keyboard can move the view without a
    // drag on the drawing. Keep that position when the stage grows.
    const clampedLeft = clampScroll(original.scrollLeft, original.canvasWidth - width);
    const clampedTop = clampScroll(original.scrollTop, original.canvasHeight - height);
    if ((Math.abs(curScrollLeft - original.scrollLeft) <= 1 || Math.abs(curScrollLeft - clampedLeft) <= 1) &&
      (Math.abs(curScrollTop - original.scrollTop) <= 1 || Math.abs(curScrollTop - clampedTop) <= 1)) {
      return computeDiagramFit({ box, width, height, sequence, fitWhole, insetRight, readingStart });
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
    if (layout.scrollX || layout.scrollY) scroller.tabIndex = 0;
    else scroller.removeAttribute("tabindex");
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

// revealDiagramMark brings an offscreen selection or affected relationship
// into the viewport at the reader's current scale.
export function revealDiagramMark(stage: HTMLElement, scroller: HTMLElement | null, mark: Element, insetRight: number) {
  if (scroller === null) return;
  const label = mark.querySelector('text[data-field="name"], text[data-field="label"]') ?? mark;
  const view = stage.getBoundingClientRect();
  const bounds = label.getBoundingClientRect();
  const right = view.left + stage.clientWidth - insetRight;
  const bottom = view.top + stage.clientHeight;
  if (bounds.left < view.left || bounds.right > right) {
    scroller.scrollLeft += (bounds.left + bounds.right - view.left - right) / 2;
  }
  if (bounds.top < view.top || bounds.bottom > bottom) {
    scroller.scrollTop += (bounds.top + bounds.bottom - view.top - bottom) / 2;
  }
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
    readingStart: options.fitWhole ? undefined : readingArea(
      canvas.drawing, options.sequence, canvas.width - (options.insetRight ?? 0), canvas.height,
    ),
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
    readingStart: options.fitWhole ? undefined : readingArea(
      canvas.drawing, options.sequence, canvas.width - (options.insetRight ?? 0), canvas.height,
    ),
    previousReadingStart: options.fitWhole || options.sequence || options.userZoomed || options.hasPanned ? undefined
      : readingArea(canvas.drawing, false, before.prevWidth - (options.insetRight ?? 0), before.prevHeight),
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
