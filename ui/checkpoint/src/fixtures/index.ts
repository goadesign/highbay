// Named 8-fixture Studio lifecycle set derived from the 3-service Incident
// Platform showcase (intake HTTP/SSE/MCP, correlator gRPC + Pulse Stream/Pool,
// commander Goa-AI Agent + Confirmation, and external deploy_controller).

import {
  type ChangeBuild,
  type ChangeCardResult,
  type StudioSnapshotResult,
  type TeamSnapshot,
  isChangeBuild,
  isChangeCardResult,
  isPlainObject,
  isStudioSnapshotResult,
  isTeamSnapshot,
} from "../types";

import emptyWelcome from "./1_empty_welcome.json";
import firstFrameStory from "./2_first_frame_story.json";
import evalFailedStale from "./3_eval_failed_stale.json";
import openDecisionsSkeptic from "./4_open_decisions_skeptic.json";
import writingServiceSpecs from "./5_writing_service_specs.json";
import readyToAgree from "./6_ready_to_agree.json";
import buildingSlices from "./7_building_slices.json";
import verifiedDay2Diff from "./8_verified_day2_diff.json";

export type StudioFixtureName =
  | "1_empty_welcome"
  | "2_first_frame_story"
  | "3_eval_failed_stale"
  | "4_open_decisions_skeptic"
  | "5_writing_service_specs"
  | "6_ready_to_agree"
  | "7_building_slices"
  | "8_verified_day2_diff";

export interface StudioLifecycleFixture {
  readonly name: StudioFixtureName;
  readonly studio: StudioSnapshotResult;
  readonly change: ChangeCardResult | null;
  readonly build: ChangeBuild | null;
  readonly team: TeamSnapshot;
}

function parseFixture(name: StudioFixtureName, raw: unknown): StudioLifecycleFixture {
  if (!isPlainObject(raw)) {
    throw new Error(`Invalid Studio fixture ${name}: expected object`);
  }
  if (!isStudioSnapshotResult(raw.studio)) {
    throw new Error(`Invalid Studio fixture ${name}: studio failed schema validation`);
  }
  if (raw.change !== null && !isChangeCardResult(raw.change)) {
    throw new Error(`Invalid Studio fixture ${name}: change failed schema validation`);
  }
  if (raw.build !== null && !isChangeBuild(raw.build)) {
    throw new Error(`Invalid Studio fixture ${name}: build failed schema validation`);
  }
  if (!isTeamSnapshot(raw.team)) {
    throw new Error(`Invalid Studio fixture ${name}: team failed schema validation`);
  }
  return {
    name,
    studio: raw.studio,
    change: raw.change,
    build: raw.build,
    team: raw.team,
  };
}

export const STUDIO_FIXTURES: Readonly<Record<StudioFixtureName, StudioLifecycleFixture>> = {
  "1_empty_welcome": parseFixture("1_empty_welcome", emptyWelcome),
  "2_first_frame_story": parseFixture("2_first_frame_story", firstFrameStory),
  "3_eval_failed_stale": parseFixture("3_eval_failed_stale", evalFailedStale),
  "4_open_decisions_skeptic": parseFixture("4_open_decisions_skeptic", openDecisionsSkeptic),
  "5_writing_service_specs": parseFixture("5_writing_service_specs", writingServiceSpecs),
  "6_ready_to_agree": parseFixture("6_ready_to_agree", readyToAgree),
  "7_building_slices": parseFixture("7_building_slices", buildingSlices),
  "8_verified_day2_diff": parseFixture("8_verified_day2_diff", verifiedDay2Diff),
};
