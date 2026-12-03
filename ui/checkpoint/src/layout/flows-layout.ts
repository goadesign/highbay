// flows-layout.ts places the steps of one flow on the Flows canvas. A flow
// reads left to right: a step sits one column after the last step it
// follows, so steps that follow the same step share a column. It reads top
// to bottom by who does the work: one band per service, and inside a band
// one lane per area of that service.
//
// What no service owns yet sits in an "Unassigned" band at the top: one lane
// per area the design has not given to a service, and above them a lane for
// the steps that belong to no area, which is there only while such a step
// exists. The band is there only while it has a lane.
//
// Every card has the same size, and every service and area of the design
// has its band and lane, with or without steps. The place of a card
// therefore depends on little:
//   - its column depends only on the steps it follows;
//   - its place inside its lane depends only on the steps of that lane in
//     the same column that were declared before it;
//   - its band moves down only when a band above it gains a row, or when a
//     step reaches another service before the flow reaches its own: the
//     services' bands come in the order the flow first reaches them.
// Editing what a step says moves nothing. Changing what a step follows moves
// no card in an earlier column. Adding or moving a step never moves a card
// inside another band. The one exception is the first step without an area:
// it brings its lane at the top of the Unassigned band, which pushes
// everything else down.
//
// Nothing here draws: the Flows view turns these boxes into the canvas.

// FlowStep is what the layout reads of a step: its key, the keys of the
// steps it follows (after, and when for the step a reaction answers), and
// the area it happens in, if any.
export interface FlowStep {
  readonly key: string;
  readonly after: readonly string[];
  readonly when?: string;
  readonly area_key?: string;
}

// FlowArea is what the layout reads of an area: its key and the service
// (container) it belongs to, if any.
export interface FlowArea {
  readonly key: string;
  readonly container_key?: string;
}

// CardBox is the place of one step.
export interface CardBox {
  readonly key: string;
  // column counts from 0: the number of steps on the longest chain of
  // "follows" that leads to this step.
  readonly column: number;
  // band is the key of the service the step sits in, "" for the Unassigned
  // band. lane is the key of its area, "" for the lane of the steps that
  // belong to no area.
  readonly band: string;
  readonly lane: string;
  // row counts from 0 among the steps of the same lane and column.
  readonly row: number;
  readonly x: number;
  readonly y: number;
  readonly width: number;
  readonly height: number;
}

// BandBox is the horizontal band of one service, or of what no service owns
// yet (key "").
export interface BandBox {
  readonly key: string;
  readonly y: number;
  readonly height: number;
}

// LaneBox is one lane of a band. Its key is the key of the area it holds.
// The key is "" for a lane that holds no area: the lane of the steps without
// an area in the Unassigned band, and the single lane of a service that has
// no area yet. first is true for the top lane of its band.
export interface LaneBox {
  readonly key: string;
  readonly band: string;
  readonly first: boolean;
  readonly y: number;
  readonly height: number;
}

// FlowEdge joins a step to one that follows it.
export interface FlowEdge {
  readonly from: string;
  readonly to: string;
}

// FlowLayout is where everything of one flow goes on the canvas, in pixels
// from its top left corner.
export interface FlowLayout {
  readonly width: number;
  readonly height: number;
  readonly bands: readonly BandBox[];
  readonly lanes: readonly LaneBox[];
  readonly cards: readonly CardBox[];
  readonly edges: readonly FlowEdge[];
}

// The sizes of the canvas, in pixels. A card holds its kind, three lines
// of what happens, three lines of who does it and what it does through the
// contracts, and a row of marks; the gaps around it leave room for the pins that hang on its top
// and bottom edges. GUTTER is the strip at the left that names bands and
// lanes.
export const CARD_WIDTH = 232;
export const CARD_HEIGHT = 158;
export const COLUMN_GAP = 48;
export const ROW_GAP = 24;
export const LANE_PADDING = 14;
export const BAND_GAP = 12;
export const GUTTER = 176;

// layoutFlow places the steps of one flow. containers lists the services of
// the design; areas lists its areas in the order their lanes are shown. A
// step that names an area the design does not have, or no area, goes to the
// lane without an area of the Unassigned band. An area that names no service
// is a lane of the Unassigned band; an area whose service is not listed
// brings that service's band after the listed ones. Below the Unassigned
// band, the services' bands come in the order the flow first reaches them,
// so that it reads from the top whatever order the design lists its
// services in; a band the flow never reaches keeps its place after them.
export function layoutFlow(
  steps: readonly FlowStep[],
  areas: readonly FlowArea[],
  containers: readonly string[]
): FlowLayout {
  const columns = stepColumns(steps);
  const areaBand = new Map(areas.map((area) => [area.key, area.container_key ?? ""]));

  // Bands: Unassigned while a step or an area needs it, then the listed
  // services and those areas bring, by the first column the flow reaches
  // each in (a stable sort keeps the listed order between equals).
  const loose = steps.some((step) => step.area_key === undefined || !areaBand.has(step.area_key));
  const services: string[] = [];
  for (const key of [...containers, ...areaBand.values()]) {
    if (key !== "" && !services.includes(key)) {
      services.push(key);
    }
  }
  const reached = new Map<string, number>();
  for (const step of steps) {
    const band = step.area_key === undefined ? "" : areaBand.get(step.area_key) ?? "";
    reached.set(band, Math.min(reached.get(band) ?? Number.MAX_SAFE_INTEGER, columns.get(step.key) ?? 0));
  }
  const firstReached = (band: string) => reached.get(band) ?? Number.MAX_SAFE_INTEGER;
  services.sort((a, b) => firstReached(a) - firstReached(b));
  const bandKeys = [...(loose || areas.some((area) => area.container_key === undefined) ? [""] : []), ...services];
  // Lanes: in the Unassigned band, the lane of the steps without an area
  // while there is one, then its areas; in a service's band, its areas, or a
  // single lane without an area when it has none.
  const laneKeys = new Map<string, string[]>(bandKeys.map((band) => [band, band === "" && loose ? [""] : []]));
  for (const area of areas) {
    laneKeys.get(areaBand.get(area.key) ?? "")?.push(area.key);
  }
  for (const lanes of laneKeys.values()) {
    if (lanes.length === 0) {
      lanes.push("");
    }
  }

  // Where each step goes, and how many rows each lane needs.
  const placed = steps.map((step) => {
    const known = step.area_key !== undefined && areaBand.has(step.area_key);
    return {
      key: step.key,
      column: columns.get(step.key) ?? 0,
      band: known ? areaBand.get(step.area_key ?? "") ?? "" : "",
      lane: known ? step.area_key ?? "" : "",
      row: 0,
    };
  });
  const stacked = new Map<string, number>();
  const laneRows = new Map<string, number>();
  for (const step of placed) {
    const cell = step.band + "\n" + step.lane + "\n" + step.column;
    step.row = stacked.get(cell) ?? 0;
    stacked.set(cell, step.row + 1);
    const lane = step.band + "\n" + step.lane;
    laneRows.set(lane, Math.max(laneRows.get(lane) ?? 1, step.row + 1));
  }

  // Bands and lanes from top to bottom.
  const bands: BandBox[] = [];
  const lanes: LaneBox[] = [];
  const laneTop = new Map<string, number>();
  let y = 0;
  for (const band of bandKeys) {
    const top = y;
    for (const lane of laneKeys.get(band) ?? []) {
      const rows = laneRows.get(band + "\n" + lane) ?? 1;
      const height = 2 * LANE_PADDING + rows * CARD_HEIGHT + (rows - 1) * ROW_GAP;
      lanes.push({ key: lane, band, first: y === top, y, height });
      laneTop.set(band + "\n" + lane, y);
      y += height;
    }
    bands.push({ key: band, y: top, height: y - top });
    y += BAND_GAP;
  }

  const cards: CardBox[] = placed.map((step) => ({
    ...step,
    x: GUTTER + step.column * (CARD_WIDTH + COLUMN_GAP),
    y: (laneTop.get(step.band + "\n" + step.lane) ?? 0) + LANE_PADDING + step.row * (CARD_HEIGHT + ROW_GAP),
    width: CARD_WIDTH,
    height: CARD_HEIGHT,
  }));
  const keys = new Set(steps.map((step) => step.key));
  const edges: FlowEdge[] = steps.flatMap((step) =>
    followed(step)
      .filter((from) => keys.has(from) && from !== step.key)
      .map((from) => ({ from, to: step.key }))
  );
  const lastColumn = Math.max(0, ...placed.map((step) => step.column));
  return {
    width: GUTTER + (lastColumn + 1) * CARD_WIDTH + lastColumn * COLUMN_GAP + COLUMN_GAP,
    height: Math.max(0, y - BAND_GAP),
    bands,
    lanes,
    cards,
    edges,
  };
}

// edgePath returns the SVG path of the line that joins a step to one that
// follows it: from the middle of the right side of the first card to the
// middle of the left side of the second, leaving and arriving level.
export function edgePath(from: CardBox, to: CardBox): string {
  const x1 = from.x + from.width;
  const y1 = from.y + from.height / 2;
  const x2 = to.x;
  const y2 = to.y + to.height / 2;
  const bend = Math.max(COLUMN_GAP / 2, (x2 - x1) / 2);
  return "M " + x1 + " " + y1 + " C " + (x1 + bend) + " " + y1 + ", " + (x2 - bend) + " " + y2 + ", " + x2 + " " + y2;
}

// followed returns the keys of the steps a step follows: those it names in
// after, and the step a reaction answers (when) if after does not name it.
function followed(step: FlowStep): readonly string[] {
  return step.when === undefined || step.after.includes(step.when) ? step.after : [...step.after, step.when];
}

// stepColumns returns the column of every step: 0 for a step that follows
// nothing, otherwise one more than the last column among the steps it
// follows. A key that names no step is ignored. So is a "follows" that
// closes a loop: when a step follows one declared after it that itself
// follows it, the flow reads in the order it was declared, and every step
// still gets a place.
function stepColumns(steps: readonly FlowStep[]): Map<string, number> {
  const order = new Map(steps.map((step, index) => [step.key, index]));
  // followers lists, for each step, the steps that follow it directly.
  const followers = new Map<string, string[]>(steps.map((step) => [step.key, []]));
  for (const step of steps) {
    for (const before of followed(step)) {
      followers.get(before)?.push(step.key);
    }
  }
  // follows reports whether later follows earlier, directly or through
  // other steps.
  const follows = (later: string, earlier: string): boolean => {
    const seen = new Set<string>();
    const queue = [earlier];
    for (let key = queue.pop(); key !== undefined; key = queue.pop()) {
      for (const next of followers.get(key) ?? []) {
        if (next === later) {
          return true;
        }
        if (!seen.has(next)) {
          seen.add(next);
          queue.push(next);
        }
      }
    }
    return false;
  };
  const columns = new Map<string, number>();
  const column = (step: FlowStep): number => {
    const known = columns.get(step.key);
    if (known !== undefined) {
      return known;
    }
    let result = 0;
    for (const key of followed(step)) {
      const before = order.get(key);
      const closesLoop = before !== undefined && before >= (order.get(step.key) ?? 0) && follows(key, step.key);
      if (before !== undefined && key !== step.key && !closesLoop) {
        result = Math.max(result, column(steps[before]) + 1);
      }
    }
    columns.set(step.key, result);
    return result;
  };
  for (const step of steps) {
    column(step);
  }
  return columns;
}
