// Named 8-fixture Studio lifecycle set derived from the 3-service Incident
// Platform showcase (intake HTTP/SSE/MCP, correlator gRPC + Pulse Stream/Pool,
// commander Goa-AI Agent + Confirmation, and external deploy_controller).

import { type StudioLifecycleFixture, parseStudioFixture } from "./parse";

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

export type { StudioLifecycleFixture } from "./parse";

export const STUDIO_FIXTURES: Readonly<Record<StudioFixtureName, StudioLifecycleFixture>> = {
  "1_empty_welcome": parseStudioFixture("1_empty_welcome", emptyWelcome),
  "2_first_frame_story": parseStudioFixture("2_first_frame_story", firstFrameStory),
  "3_eval_failed_stale": parseStudioFixture("3_eval_failed_stale", evalFailedStale),
  "4_open_decisions_skeptic": parseStudioFixture("4_open_decisions_skeptic", openDecisionsSkeptic),
  "5_writing_service_specs": parseStudioFixture("5_writing_service_specs", writingServiceSpecs),
  "6_ready_to_agree": parseStudioFixture("6_ready_to_agree", readyToAgree),
  "7_building_slices": parseStudioFixture("7_building_slices", buildingSlices),
  "8_verified_day2_diff": parseStudioFixture("8_verified_day2_diff", verifiedDay2Diff),
};
