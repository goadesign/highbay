// Diagram viewport fitting, label measurement, and resize/zoom geometry.
import type { ModelViewerHandle } from "@goadesign/model-viewer";

export const SEQUENCE_READING_SCALE = 0.75;
export const C4_READING_SCALE = 0.78;
const READABLE_LABEL_SIZE = 12;

const EMBEDDED_PADDING = 6;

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
  // scale overrides C4_READING_SCALE only when an embedded proposal preview
  // steps down within the measured readable label range to fit change + owner.
  scale?: number;
}

// SpatialConnection ranks a call by the intact endpoints and names it can show.
interface SpatialConnection {
  area: DiagramReadingArea;
  wholeEntry: boolean;
  wholeEndpoints: number;
  endpoints: number;
}

// DiagramInteractionMarks separates explicit navigation from diagram diffs.
interface DiagramInteractionMarks {
  selected: Element[];
  highlighted: Element[];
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

// readingZoomFactor returns how much larger the drawing must be for a person to
// read all its text, or undefined when names, types, descriptions, calls and
// system titles are already readable. A small "Added" mark alone is no reason to
// zoom, because the key and the list of changes say the same. A zoom makes it
// readable too.
export function readingZoomFactor(stage: HTMLElement): number | undefined {
  const text = smallestTextSize(stage, 'g.node text, text[data-field="label"], g.group > text');
  if (text >= READABLE_LABEL_SIZE) return undefined;
  const marks = smallestTextSize(stage, "g:is(.mdl-badge, .mdl-diff-mark) text");
  // A tenth of a pixel leaves room for rounding in the browser's SVG scale.
  return (READABLE_LABEL_SIZE + 0.1) / Math.min(text, marks);
}

// smallestTextSize measures the matching text in screen pixels after the viewer
// lays out the SVG. Nothing to measure is never too small.
function smallestTextSize(stage: HTMLElement, selector: string): number {
  let smallest = Infinity;
  for (const label of Array.from(stage.querySelectorAll<SVGTextElement>(selector))) {
    if (!label.textContent?.trim()) continue;
    const glyph = label.querySelector("tspan") ?? label;
    const transform = glyph.getScreenCTM();
    if (transform === null) continue;
    const pixels = Number.parseFloat(getComputedStyle(glyph).fontSize) * Math.hypot(transform.c, transform.d);
    if (pixels > 0) smallest = Math.min(smallest, pixels);
  }
  return smallest;
}

// minimumReadableScale derives the lowest SVG scale that keeps every rendered
// name, edge label, and boundary title at or above READABLE_LABEL_SIZE px.
function minimumReadableScale(stage: HTMLElement, drawing: SVGGraphicsElement): number {
  const world = drawing.getScreenCTM();
  const worldScale = world === null ? 0 : Math.hypot(world.c, world.d);
  if (worldScale <= 0) return C4_READING_SCALE;
  const labels = stage.querySelectorAll<SVGTextElement>('text[data-field="name"], text[data-field="label"], g.group > text');
  let smallestWorld = Infinity;
  for (const label of Array.from(labels)) {
    if (!label.textContent?.trim()) continue;
    const glyph = label.querySelector("tspan") ?? label;
    const transform = glyph.getScreenCTM();
    if (transform === null) continue;
    const localScale = Math.hypot(transform.c, transform.d) / worldScale;
    const worldPixels = Number.parseFloat(getComputedStyle(glyph).fontSize) * localScale;
    if (worldPixels > 0) smallestWorld = Math.min(smallestWorld, worldPixels);
  }
  if (!Number.isFinite(smallestWorld) || smallestWorld <= 0) return C4_READING_SCALE;
  return Math.min(C4_READING_SCALE, (READABLE_LABEL_SIZE + 0.1) / smallestWorld);
}

// spatialDiagramMarks reads the most specific marks Model has rendered.
export function spatialDiagramMarks(root: Element): Element[] {
  const { selected, highlighted } = diagramInteractionMarks(root);
  if (selected.length > 0) return selected;
  if (highlighted.length > 0) return highlighted;
  return [...root.querySelectorAll(
    ":is(g.node, g.edge):is(.mdl-diff-added, .mdl-diff-changed, .mdl-diff-removed, .mdl-proposed)",
  )];
}

// diagramInteractionMarks observes both classes even when a selection is
// temporarily more important than an existing highlighted path.
export function diagramInteractionMarks(root: Element): DiagramInteractionMarks {
  return {
    selected: [...root.querySelectorAll("g.node.selected, g.edge.mdl-selected")],
    highlighted: [...root.querySelectorAll(":is(g.node, g.edge).mdl-highlighted")],
  };
}

// newDiagramInteractionMark moves the view only for a new selection or path.
// Clearing a selection cannot make the path it covered count as new.
export function newDiagramInteractionMark(current: DiagramInteractionMarks, prior: DiagramInteractionMarks) {
  if (current.selected.length > 0) {
    return current.selected.find(part => !prior.selected.includes(part));
  }
  return current.highlighted.find(part => !prior.highlighted.includes(part));
}

// readingArea starts on the selected service, affected path, or a complete
// connection at reading scale. An embedded preview without a selection or path
// starts on its changes. An option's preview does so too, and keeps doing so
// when the person selects a part of the change. Large layouts remain scrollable around it.
function readingArea(
  drawing: SVGGraphicsElement, sequence: boolean, width: number, height: number,
  embedded?: { minScale: number; drawingBox: DiagramBox },
): DiagramReadingArea | undefined {
  const world = drawing.getScreenCTM();
  if (world === null || world.a <= 0 || world.d <= 0) return undefined;
  if (sequence) {
    const first = drawing.querySelector("g.edges > :is(g.edge, g.sequence-note)");
    if (first === null) return undefined;
    const endpoints = ["data-from", "data-to"].flatMap(attribute => {
      const name = diagramParticipant(drawing, first, attribute)?.querySelector('text[data-field="name"]');
      return name == null ? [] : [name];
    });
    return { focus: diagramBounds(world, [first]), context: diagramBounds(world, [first, ...endpoints]) };
  }
  const { selected, highlighted } = diagramInteractionMarks(drawing);
  if (embedded !== undefined && (inOptionPreview(drawing) || selected.length + highlighted.length === 0)) {
    const area = changedReadingArea(drawing, world, { width, height }, embedded.minScale, embedded.drawingBox);
    if (area !== undefined) return area;
  }
  const marks = new Set(spatialDiagramMarks(drawing));
  const connections = [...drawing.querySelectorAll("g.edges > g.edge")].map(edge => ({
    edge, from: diagramParticipant(drawing, edge, "data-from"), to: diagramParticipant(drawing, edge, "data-to"),
  }));
  const destinations = new Set(connections.map(connection => connection.to));
  // A marked call explains the scope more precisely than an unmarked call
  // that happens to touch one of its marked endpoints.
  const markedCalls = connections.filter(({ edge }) => marks.has(edge));
  const frame = { width, height };
  let best: SpatialConnection | undefined;
  for (const { edge, from, to } of markedCalls.length > 0 ? markedCalls : connections) {
    const mark = [edge, from, to].find(part => part !== null && marks.has(part));
    if (mark == null && marks.size > 0) continue;
    const endpoints = [from, to].filter(node => node !== null);
    const entry = marks.size === 0 && from !== null && !destinations.has(from) ? from : null;
    const candidate = spatialConnectionArea(drawing, world, frame, edge, mark ?? edge, endpoints, entry);
    const context = candidate.area.context;
    const advantage = best === undefined ? 1 : Number(candidate.wholeEntry) - Number(best.wholeEntry) ||
      candidate.wholeEndpoints - best.wholeEndpoints || candidate.endpoints - best.endpoints ||
      best.area.context.y - context.y || best.area.context.x - context.x;
    if (advantage > 0) best = candidate;
  }
  if (best !== undefined) return best.area;
  // A marked service can be isolated. Fit its shape and badge if possible.
  const elements = marks.size > 0 ? [...marks] : [...drawing.querySelectorAll("g.nodes > g.node")];
  const first = elements.map(part => {
    const badges = diagramBadges(drawing, part);
    const whole = diagramBounds(world, [part, ...badges]);
    return fitsC4ReadingArea(whole, frame) ? whole : diagramBounds(world, [diagramLabel(part), ...badges]);
  }).sort((left, right) => left.y - right.y || left.x - right.x)[0];
  return first === undefined ? undefined : { focus: first, context: first };
}

// spatialConnectionArea keeps a call with intact endpoint shapes and badges
// first. When only one shape fits, keep the other endpoint's name if possible.
function spatialConnectionArea(
  drawing: SVGGraphicsElement, world: DOMMatrix, frame: { width: number; height: number },
  edge: Element, focus: Element, endpoints: Element[], entry: Element | null,
): SpatialConnection {
  const call = diagramLabel(edge);
  const members = endpoints.map(node => {
    const badges = diagramBadges(drawing, node);
    return { node, whole: [node, ...badges], labels: [...diagramWords(node), ...badges] };
  });
  const selected = members.find(member => member.node === focus);
  const focusLabels = selected?.labels ?? [diagramLabel(focus)];
  const focusWhole = selected?.whole ?? focusLabels;
  const fullFocus = diagramBounds(world, focusWhole);
  const focusBounds = fitsC4ReadingArea(fullFocus, frame) ? fullFocus : diagramBounds(world, focusLabels);
  const bothShapes = [call, ...members.flatMap(member => member.whole)];
  const bothLabels = [call, ...members.flatMap(member => member.labels)];
  const frames = [
    { parts: [edge, ...bothShapes], wholeEndpoints: members.length, endpoints: members.length },
    { parts: bothShapes, wholeEndpoints: members.length, endpoints: members.length },
    ...members.flatMap((member, index) => {
      const other = members[1 - index];
      return other === undefined ? [] : [{
        parts: [call, ...member.whole, ...other.labels], wholeEndpoints: 1, endpoints: 2,
      }];
    }),
    ...members.map(member => ({ parts: [call, ...member.whole], wholeEndpoints: 1, endpoints: 1 })),
    { parts: bothLabels, wholeEndpoints: 0, endpoints: members.length },
    ...members.map(member => ({ parts: [call, ...member.labels], wholeEndpoints: 0, endpoints: 1 })),
  ];
  // Keep the whole source of an entry in view even when a different framing
  // could show both names at the expense of that first shape.
  if (entry !== null) {
    frames.sort((left, right) => Number(right.parts.includes(entry)) - Number(left.parts.includes(entry)));
  }
  for (const { parts, wholeEndpoints, endpoints } of frames) {
    const subject = wholeEndpoints > 0 ? focusWhole : focusLabels;
    const context = diagramBounds(world, [...parts, ...subject]);
    if (fitsC4ReadingArea(context, frame)) {
      return { area: { focus: focusBounds, context }, wholeEntry: entry !== null && parts.includes(entry), wholeEndpoints, endpoints };
    }
  }
  return { area: { focus: focusBounds, context: focusBounds }, wholeEntry: false, wholeEndpoints: 0, endpoints: 0 };
}

// changedReadingArea frames an embedded preview's change at the largest scale
// that keeps its text readable. It tries the whole drawing, then every change,
// then the selected or first change. Each change keeps both ends of its calls
// and the title of the boundary drawn around each end. When that doesn't fit,
// titles that tell the ends apart matter more than whole shapes, and the title
// of one boundary around both ends matters less. When the shapes don't fit
// either, it keeps their names and types, then leaves out the arrow, and in the
// smallest frames the types too. An option can name a call without marking it
// as changed, and that highlighted call then counts as the change here. Without
// either it tries only the whole drawing. It returns undefined when none of
// these fit.
function changedReadingArea(
  drawing: SVGGraphicsElement, world: DOMMatrix, frame: { width: number; height: number },
  minScale: number, drawingBox: DiagramBox,
): DiagramReadingArea | undefined {
  for (const context of changeContexts(drawing, world, drawingBox)) {
    const scale = Math.min(C4_READING_SCALE,
      (frame.width - 2 * EMBEDDED_PADDING) / context.width, (frame.height - 2 * EMBEDDED_PADDING) / context.height);
    if (scale >= minScale) return { focus: context, context, scale };
  }
  return undefined;
}

// changeReadingHeight is the least canvas height, in pixels, that shows the
// first change readably: a call's text, and the name and type of both its ends.
// It is undefined when the drawing marks no change.
export function changeReadingHeight(stage: HTMLElement, drawing: SVGGraphicsElement, drawingBox: DiagramBox): number | undefined {
  const world = drawing.getScreenCTM();
  if (world === null || world.a <= 0 || world.d <= 0) return undefined;
  const contexts = changeContexts(drawing, world, drawingBox);
  // The last context leaves out the types, for frames that can't grow.
  const words = contexts.at(-2);
  return words === undefined ? undefined
    : Math.ceil(words.height * minimumReadableScale(stage, drawing)) + 2 * EMBEDDED_PADDING;
}

// changeContexts lists what changedReadingArea tries to show, from the whole
// drawing to the names and call text of the selected change, or of the first
// one. It lists nothing when the selection is not part of the change.
function changeContexts(drawing: SVGGraphicsElement, world: DOMMatrix, drawingBox: DiagramBox): DiagramBox[] {
  const marked = drawing.querySelectorAll(
    ":is(g.node, g.edge):is(.mdl-proposed, .mdl-diff-added, .mdl-diff-changed, .mdl-diff-removed)",
  );
  const changed = new Set(marked.length === 0 && inOptionPreview(drawing) ? diagramInteractionMarks(drawing).highlighted : marked);
  const calls = [...drawing.querySelectorAll("g.edges > g.edge")].map(edge => ({
    edge, ends: ["data-from", "data-to"].flatMap(attribute => diagramParticipant(drawing, edge, attribute) ?? []),
  })).filter(({ edge, ends }) => changed.has(edge) || ends.some(end => changed.has(end)));
  const loose = [...changed].filter(part => part.matches("g.node") && !calls.some(({ ends }) => ends.includes(part)));
  const frameParts = (framed: typeof calls, others: Element[]) => {
    const edges = framed.map(({ edge }) => edge);
    const nodes = [...framed.flatMap(({ ends }) => ends), ...others];
    const titles = nodes.flatMap(node => boundaryTitle(drawing, node) ?? []);
    // Titles tell the ends of a call apart unless one boundary holds both.
    const crossesBoundary = framed.some(({ ends }) => new Set(ends.map(end => boundaryTitle(drawing, end))).size > 1);
    const badges = nodes.flatMap(node => diagramBadges(drawing, node));
    return [
      [...edges, ...nodes, ...badges, ...titles],
      ...(crossesBoundary ? [[...edges, ...nodes.flatMap(diagramWords), ...badges, ...titles]] : []),
      [...edges, ...nodes, ...badges],
      [...edges, ...nodes.flatMap(diagramWords), ...badges],
      [...edges.map(diagramLabel), ...nodes.flatMap(diagramWords)],
      [...edges.map(diagramLabel), ...nodes.map(diagramLabel)],
    ];
  };
  const { selected } = diagramInteractionMarks(drawing);
  const selectedCall = calls.find(({ edge }) => selected.includes(edge)) ??
    calls.find(({ ends }) => ends.some(end => selected.includes(end)));
  const selectedNode = loose.find(node => selected.includes(node));
  if (selected.length > 0 && selectedCall === undefined && selectedNode === undefined) return [];
  const first = selectedNode !== undefined ? undefined
    : selectedCall ?? calls.find(({ edge }) => changed.has(edge)) ?? calls[0];
  return changed.size === 0 ? [drawingBox] : [
    drawingBox,
    ...[
      ...frameParts(calls, loose),
      ...(first === undefined ? frameParts([], selectedNode === undefined ? loose.slice(0, 1) : [selectedNode]) : frameParts([first], [])),
    ].map(parts => diagramBounds(world, parts)),
  ];
}

// inOptionPreview reports whether drawing previews one option of a question,
// where a highlight is what the option touches and not a path the person picked.
function inOptionPreview(drawing: Element): boolean {
  return drawing.closest('[data-option-preview="true"]') !== null;
}

// boundaryTitle returns the title of the innermost boundary drawn around node.
function boundaryTitle(drawing: SVGGraphicsElement, node: Element): Element | undefined {
  const box = node.getBoundingClientRect();
  const x = box.left + box.width / 2;
  const y = box.top + box.height / 2;
  return [...drawing.querySelectorAll("g.groups > g.group")].flatMap(group => {
    const title = group.querySelector(":scope > text");
    const bounds = group.querySelector(":scope > rect")?.getBoundingClientRect();
    return title === null || bounds === undefined || x < bounds.left || x > bounds.right || y < bounds.top || y > bounds.bottom
      ? [] : [{ title, area: bounds.width * bounds.height }];
  }).sort((left, right) => left.area - right.area)[0]?.title;
}

// fitsC4ReadingArea allows one pixel on each side for scroll rounding.
function fitsC4ReadingArea(box: DiagramBox, frame: { width: number; height: number }): boolean {
  return box.width * C4_READING_SCALE + 2 <= frame.width && box.height * C4_READING_SCALE + 2 <= frame.height;
}

// Model draws change and status badges in a separate layer keyed by node ID.
function diagramBadges(drawing: SVGGraphicsElement, part: Element): Element[] {
  const nodeID = part.id.replace(/^g\d+-/, "");
  return [...drawing.querySelectorAll(`g:is(.mdl-badge, .mdl-diff-mark)[data-node="${CSS.escape(nodeID)}"]`)];
}

// diagramLabel supplies the text to keep visible when a shape is too large.
function diagramLabel(part: Element): Element {
  return part.querySelector('text[data-field="name"], text[data-field="label"]') ?? part;
}

// diagramWords returns the name of a shape and the type drawn below it.
function diagramWords(node: Element): Element[] {
  const name = diagramLabel(node);
  const type = name.nextElementSibling;
  return type?.matches("text:not([data-field])") ? [name, type] : [name];
}

// callEndNames returns the names of the two boxes a call runs between.
export function callEndNames(call: Element): Element[] {
  const drawing = call.closest<SVGGraphicsElement>("svg");
  return drawing === null ? [] : ["data-from", "data-to"].flatMap(attribute => {
    const end = diagramParticipant(drawing, call, attribute);
    return end === null ? [] : [diagramLabel(end)];
  });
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
export function readingZoomAnchor(stage: HTMLElement, startsSequence: boolean): DiagramZoomAnchor | undefined {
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
  const scrollEl = stage.querySelector<HTMLElement>(".ui-diagram-scroll");
  const viewport = scrollEl !== null && scrollEl.clientWidth > 0 && scrollEl.clientHeight > 0 ? scrollEl : stage;
  const frame = viewport.getBoundingClientRect();
  const x = target.left + target.width / 2 - frame.left - viewport.clientLeft;
  const y = target.top + target.height / 2 - frame.top - viewport.clientTop;
  return x >= 0 && x <= viewport.clientWidth && y >= 0 && y <= viewport.clientHeight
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
  embedded?: boolean;
  readingStart?: DiagramReadingArea;
}): DiagramViewportLayout {
  const { box, width, height, sequence, fitWhole = false, embedded = false, readingStart } = params;
  const padding = embedded && !sequence
    ? Math.min(EMBEDDED_PADDING, width / 8, height / 8)
    : Math.min(36, width / 4, height / 4);
  const widthScale = (width - 2 * padding) / box.width;
  const heightScale = (height - 2 * padding) / box.height;
  const wholeScale = Math.min(widthScale, heightScale);
  const readingScale = sequence ? SEQUENCE_READING_SCALE : (readingStart?.scale ?? C4_READING_SCALE);
  const scale = fitWhole ? Math.min(wholeScale, readingScale) : readingScale;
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
  const context = readingStart?.context;
  const textInset = sequence ? 8 : 2;
  const start = context !== undefined && context.width * scale + textInset <= width &&
    (sequence || context.height * scale + textInset <= height)
    ? context : readingStart?.focus;
  const startMargin = start === undefined ? 0 : Math.max(0, (width - start.width * scale) / 2);
  const startX = start === undefined ? 0 : tx + start.x * scale -
    (sequence || readingStart?.scale !== undefined ? startMargin : Math.min(24, startMargin));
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
  embedded?: boolean;
  userZoomed: boolean;
  hasPanned: boolean;
  readingStart?: DiagramReadingArea;
  previousReadingStart?: DiagramReadingArea;
}): DiagramViewportLayout {
  const {
    box, width, height, prevWidth, prevHeight, curScale, curTx, curTy,
    curScrollLeft, curScrollTop = 0, sequence, fitWhole, embedded = false, userZoomed, hasPanned, readingStart,
    previousReadingStart = readingStart,
  } = params;
  if (!userZoomed && !hasPanned) {
    const original = computeDiagramFit({
      box, width: prevWidth, height: prevHeight, sequence, fitWhole, embedded, readingStart: previousReadingStart,
    });
    // Native scrollbars, touch and keyboard can move the view without a
    // drag on the drawing. Keep that position. A selection changes what the
    // first view would show, so its scale has to match too.
    if (Math.abs(curScale - original.scale) < 0.001 &&
      Math.abs(curScrollLeft - original.scrollLeft) <= 1 && Math.abs(curScrollTop - original.scrollTop) <= 1) {
      return computeDiagramFit({ box, width, height, sequence, fitWhole, embedded, readingStart });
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
}): DiagramViewportLayout | undefined {
  const {
    box, width, height, curScale, curTx, curTy, curScrollLeft, curScrollTop,
    factor, hasPanned, sequence, anchor,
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
  const preserveView = hasPanned || anchor !== undefined || curScrollLeft > 0 || curScrollTop > 0;
  const pivotX = anchor?.x ?? width / 2;
  const pivotY = anchor?.y ?? height / 2;
  const nextVisTx = preserveView ? pivotX - ((pivotX - visTx) / curScale) * scale : centeredVisTx;
  const nextVisTy = preserveView
    ? pivotY - ((pivotY - visTy) / curScale) * scale
    : (sequence ? padding - box.y * scale : centeredVisTy);
  const left = padding - box.x * scale;
  const top = padding - box.y * scale;
  const reading = anchor?.source === "reading";
  const tx = scrollX ? left : reading
    ? clampFittedOffset(nextVisTx, left, width - padding - (box.x + box.width) * scale)
    : centeredVisTx;
  const ty = scrollY ? top : reading
    ? clampFittedOffset(nextVisTy, top, height - padding - (box.y + box.height) * scale)
    : centeredVisTy;
  const scrollLeft = scrollX ? clampScroll(tx - nextVisTx, canvasWidth - width) : 0;
  const scrollTop = scrollY ? clampScroll(ty - nextVisTy, canvasHeight - height) : 0;
  return { scale, tx, ty, scrollX, scrollY, canvasWidth, canvasHeight, scrollLeft, scrollTop };
}

// diagramFrameSize returns the space the drawing is fitted to: the scroll area
// without its borders or any reserved control bar, or the stage before the
// scroll area has a size. It includes the scrollbars, which can take up space
// only while the drawing overflows, so a fit from a zoomed view matches a fit
// without scrollbars.
function diagramFrameSize(stage: HTMLElement, scroller: HTMLElement | null) {
  if (scroller === null || scroller.offsetWidth <= 0 || scroller.offsetHeight <= 0) {
    return { width: stage.clientWidth, height: stage.clientHeight };
  }
  const style = getComputedStyle(scroller);
  const border = (side: string) => Number.parseFloat(style.getPropertyValue(`border-${side}-width`)) || 0;
  return {
    width: scroller.offsetWidth - border("left") - border("right"),
    height: scroller.offsetHeight - border("top") - border("bottom"),
  };
}

// fittedDiagramView returns the drawing's frame and how far it is scrolled.
export function fittedDiagramView(stage: HTMLElement, scroller: HTMLElement | null) {
  return { ...diagramFrameSize(stage, scroller), left: scroller?.scrollLeft ?? 0, top: scroller?.scrollTop ?? 0 };
}

// readDiagramCanvas returns the active SVG, g.zoom element, real content bounds,
// and frame dimensions for centered fitting and zooming.
function readDiagramCanvas(stage: HTMLElement, scroller: HTMLElement | null) {
  const svg = stage.querySelector("svg");
  const drawing = svg?.querySelector("g.zoom");
  if (!(svg instanceof SVGSVGElement) || !(drawing instanceof SVGGraphicsElement)) return undefined;
  let box: DOMRect;
  try {
    box = drawing.getBBox();
  } catch {
    return undefined;
  }
  const { width, height } = diagramFrameSize(stage, scroller);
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
  const canvas = readDiagramCanvas(stage, scroller);
  if (canvas === undefined) return undefined;
  return {
    ...readCurrentTransform(canvas.drawing), prevWidth: canvas.width, prevHeight: canvas.height,
    curScrollLeft: scroller?.scrollLeft ?? 0, curScrollTop: scroller?.scrollTop ?? 0,
  };
}

// viewBeforeResize is the view the person had at the diagram's last size. The
// browser can move the scroll in a resized frame before the resize is reported,
// so the place comes from the last view and not from the current scroll.
export function viewBeforeResize(
  stage: HTMLElement, scroller: HTMLElement | null, last: { width: number; height: number; left: number; top: number },
): DiagramViewportPosition | undefined {
  const now = readDiagramViewport(stage, scroller);
  if (now === undefined) return undefined;
  return { ...now, prevWidth: last.width, prevHeight: last.height, curScrollLeft: last.left, curScrollTop: last.top };
}

// revealDiagramMark brings an offscreen step of a flow or affected relationship
// into the viewport at the reader's current scale.
export function revealDiagramMark(stage: HTMLElement, scroller: HTMLElement | null, mark: Element) {
  if (scroller === null) return;
  const label = diagramLabel(mark);
  const viewport = scroller.clientWidth > 0 && scroller.clientHeight > 0 ? scroller : stage;
  const view = viewport.getBoundingClientRect();
  const bounds = label.getBoundingClientRect();
  const right = view.left + viewport.clientWidth;
  const bottom = view.top + viewport.clientHeight;
  if (bounds.left < view.left || bounds.right > right) {
    scroller.scrollLeft += (bounds.left + bounds.right - view.left - right) / 2;
  }
  if (bounds.top < view.top || bounds.bottom > bottom) {
    scroller.scrollTop += (bounds.top + bounds.bottom - view.top - bottom) / 2;
  }
}

// embeddedFrame supplies the readable limit and whole drawing for an inline
// architecture preview.
function embeddedFrame(
  stage: HTMLElement, canvas: { drawing: SVGGraphicsElement; box: DiagramBox },
  options: { embedded?: boolean; sequence: boolean },
) {
  return options.embedded && !options.sequence
    ? { minScale: minimumReadableScale(stage, canvas.drawing), drawingBox: canvas.box } : undefined;
}

// fitDiagramCentered frames the real SVG bounds in an opened view or keeps a
// scrollable, readable scale in an inline preview.
export function fitDiagramCentered(
  stage: HTMLElement,
  scroller: HTMLElement | null,
  diagram: ModelViewerHandle,
  options: {
    sequence: boolean;
    fitWhole: boolean;
    embedded?: boolean;
  },
) {
  const canvas = readDiagramCanvas(stage, scroller);
  if (canvas === undefined) {
    diagram.fit();
    return;
  }
  const embedded = embeddedFrame(stage, canvas, options);
  const layout = computeDiagramFit({
    box: canvas.box,
    width: canvas.width,
    height: canvas.height,
    sequence: options.sequence,
    fitWhole: options.fitWhole,
    embedded: options.embedded,
    readingStart: options.fitWhole ? undefined : readingArea(
      canvas.drawing, options.sequence, canvas.width, canvas.height, embedded,
    ),
  });
  applyDiagramLayout(stage, scroller, canvas.svg, canvas.drawing, layout);
}

// refitDiagramOnResize lays the drawing out again for its new frame. The scroll
// is where the view stood in the previous frame: once the frame changes, the
// browser can move the view, even through sizes that last only one layout.
export function refitDiagramOnResize(
  stage: HTMLElement,
  scroller: HTMLElement | null,
  before: DiagramViewportPosition,
  options: {
    sequence: boolean;
    fitWhole: boolean;
    userZoomed: boolean;
    hasPanned: boolean;
    embedded?: boolean;
  },
) {
  const canvas = readDiagramCanvas(stage, scroller);
  if (canvas === undefined) return;
  const embedded = embeddedFrame(stage, canvas, options);
  const layout = computeResizedDiagramState({
    ...before,
    box: canvas.box,
    width: canvas.width,
    height: canvas.height,
    sequence: options.sequence,
    fitWhole: options.fitWhole,
    embedded: options.embedded,
    userZoomed: options.userZoomed,
    hasPanned: options.hasPanned,
    readingStart: options.fitWhole ? undefined : readingArea(
      canvas.drawing, options.sequence, canvas.width, canvas.height, embedded,
    ),
    previousReadingStart: options.fitWhole || options.sequence || options.userZoomed || options.hasPanned ? undefined
      : readingArea(canvas.drawing, false, before.prevWidth, before.prevHeight, embedded),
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
): boolean {
  const canvas = readDiagramCanvas(stage, scroller);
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
  });
  if (layout === undefined) return false;
  applyDiagramLayout(stage, scroller, svg, drawing, layout);
  return true;
}
