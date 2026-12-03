// stage-layout.ts decides how the Studio arranges its surfaces for the room
// it has. The stage is the area that shows Flows, System (C4) and Design Doc;
// the rail beside it holds the conversation with the team. The widths come
// from the page; nothing here measures or draws.

// SINGLE_SURFACE_BELOW is the viewport width under which the stage and the
// rail no longer fit side by side. The Studio then shows one surface at a
// time: Design, Team or Terminals.
export const SINGLE_SURFACE_BELOW = 1080;

// SPLIT_SIDE_BY_SIDE_FROM is the stage width from which Split shows two views
// side by side: each then gets at least 600px. With the rail at its widest
// (520px) that is a 1720px viewport; with the rail collapsed (80px), 1280px.
export const SPLIT_SIDE_BY_SIDE_FROM = 1200;

// COLLAPSED_RAIL_WIDTH is what the rail keeps once collapsed: a strip with
// one dot per agent.
export const COLLAPSED_RAIL_WIDTH = 80;

// StageLayout says which surfaces the Studio shows and how Split divides the
// stage.
export interface StageLayout {
  // surfaces is "all" when the stage and the rail are both visible, and
  // "single" when the user switches between Design, Team and Terminals.
  readonly surfaces: "all" | "single";
  // split is "off" when the stage shows one view, "side" when it shows two
  // views side by side, and "stacked" when it shows them one above the other.
  readonly split: "off" | "side" | "stacked";
}

// stageLayout returns the arrangement for a viewport and a stage of the given
// widths, in CSS pixels. splitRequested is the state of the user's Split
// toggle. Split is honored only where both surfaces are visible: side by side
// when the stage is wide enough for two 600px views, stacked otherwise.
export function stageLayout(viewportWidth: number, stageWidth: number, splitRequested: boolean): StageLayout {
  if (viewportWidth < SINGLE_SURFACE_BELOW) {
    return { surfaces: "single", split: "off" };
  }
  if (!splitRequested) {
    return { surfaces: "all", split: "off" };
  }
  return { surfaces: "all", split: stageWidth >= SPLIT_SIDE_BY_SIDE_FROM ? "side" : "stacked" };
}

// splitCollapsesRail reports whether turning Split on should collapse the
// rail: the stage is too narrow for two views side by side, and would be
// wide enough with the rail collapsed. Two views side by side are worth more
// than the rail; the user reopens the rail with one press, and the views
// then stack.
export function splitCollapsesRail(viewportWidth: number, stageWidth: number): boolean {
  return (
    viewportWidth >= SINGLE_SURFACE_BELOW &&
    stageWidth < SPLIT_SIDE_BY_SIDE_FROM &&
    viewportWidth - COLLAPSED_RAIL_WIDTH >= SPLIT_SIDE_BY_SIDE_FROM
  );
}
