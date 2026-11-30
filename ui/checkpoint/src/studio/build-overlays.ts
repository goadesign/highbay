// build-overlays.ts says, while a change is being built, where each service's
// slice of the build stands and how the Tester's tests stand, so that the
// Studio can mark each service on the system's diagram and on the Flows
// canvas. A slice is one service's share of the build, given to that
// service's Builder; the Tester writes the tests the build must pass. It
// reads the build as the server returned it and invents no state. Nothing
// here draws.

import type { BuilderSliceProgressItem, TeamRoleState, TestWriterProgress } from "../types";
import type { Badge } from "../vendor/model-viewer/model-viewer.js";
import { type StudioSubject, agreedBuild } from "./studio-model";

// SliceState names where a service's slice stands: waiting for its Builder
// (queued), being built (building), built and checked (checked), or
// returned with findings to fix (needs_changes).
export type SliceState = "queued" | "building" | "checked" | "needs_changes";

// ServiceBuild is where one service's slice stands.
export interface ServiceBuild {
  readonly serviceKey: string;
  readonly state: SliceState;
  // findings counts the findings open on the slice.
  readonly findings: number;
  // builder is the state of the Builder working on the slice, when the team
  // has one for this service.
  readonly builder?: TeamRoleState["state"];
}

// SLICE_STATES maps the server's slice states onto the Studio's words.
const SLICE_STATES: Readonly<Record<BuilderSliceProgressItem["state"], SliceState>> = {
  queued: "queued",
  active: "building",
  checked: "checked",
  needs_changes: "needs_changes",
};

// serviceBuilds returns where each service's slice stands, in the order of
// the build, while the agreed revision's build, divided by service, is under
// way or has passed. It is empty otherwise, and once the build is merged or
// dropped.
export function serviceBuilds(subject: StudioSubject): ServiceBuild[] {
  const build = agreedBuild(subject);
  if (build === undefined || build.slices === undefined || (build.taking.state !== "building" && build.taking.state !== "passed")) {
    return [];
  }
  const builders = subject.team.roles.filter((role) => role.role === "builder");
  return build.slices.map((slice) => ({
    serviceKey: slice.service_key,
    state: SLICE_STATES[slice.state],
    findings: slice.finding_count,
    // The Builder working on the slice: the worker the server names, which
    // may build more than one service, else the Builder of the service.
    builder: (
      builders.find((role) => slice.worker_handle !== undefined && role.handle === slice.worker_handle) ??
      builders.find((role) => role.service_key === slice.service_key)
    )?.state,
  }));
}

// buildMarks returns the badge of each service's slice under the key that
// names the service on the system's diagram and on the Flows canvas: its
// container's key, or its service key when the design binds no container.
export function buildMarks(subject: StudioSubject): ReadonlyMap<string, Badge> {
  const marks = new Map<string, Badge>();
  for (const slice of serviceBuilds(subject)) {
    const contract = subject.studio.service_contracts.find((item) => item.service_key === slice.serviceKey);
    marks.set(contract?.container_key ?? slice.serviceKey, sliceBadge(slice));
  }
  return marks;
}

// sliceBadge words one service's slice as a badge on its element: what it
// says, how much it weighs, and what pointing at it adds.
export function sliceBadge(slice: ServiceBuild): Badge {
  const detail = slice.builder === undefined ? undefined : "Builder: " + builderWords(slice.builder);
  switch (slice.state) {
    case "queued":
      return { label: "Queued", tone: "neutral", detail };
    case "building":
      return slice.builder === "needs_you"
        ? { label: "Builder needs you", tone: "warning", detail }
        : { label: "Building", tone: "accent", detail };
    case "checked":
      return { label: "Checked", tone: "success", detail };
    case "needs_changes":
      return {
        label: slice.findings === 1 ? "1 finding" : slice.findings + " findings",
        tone: "danger",
        detail: detail === undefined ? "Returned to its Builder to fix" : detail + " · returned to fix",
      };
  }
}

// testerWords says where the Tester's tests stand, or undefined when the
// build uses no Tester.
export function testerWords(tests: TestWriterProgress["tests"]): string | undefined {
  switch (tests.state) {
    case "not_used":
      return undefined;
    case "assigned":
      return "The Tester is writing the tests";
    case "reported":
      return "The Tester's tests are being checked";
    case "needs_changes":
      return tests.finding_count === 1 ? "The Tester's tests have 1 finding" : "The Tester's tests have " + tests.finding_count + " findings";
    case "accepted":
      return "The Tester's tests are accepted";
    case "could_not_run":
      return "The Tester's tests could not be checked: " + tests.reason;
  }
}

// testerFindings returns what the check of the Tester's tests found to fix,
// when the findings the page holds are those of the started build's latest
// check: the same change, revision and build start, the same Tester report,
// the same check time and as many findings. Otherwise, and while the tests
// need no changes, it returns none.
export function testerFindings(subject: StudioSubject): readonly string[] {
  const build = agreedBuild(subject);
  const findings = subject.workspace?.findings ?? null;
  if (build === undefined || findings === null) {
    return [];
  }
  const { request_revision, started_at, test_writer } = build;
  const tests = test_writer.tests;
  if (tests.state !== "needs_changes") {
    return [];
  }
  const current =
    findings.change_id === subject.build?.change_id &&
    findings.request_revision === request_revision &&
    findings.started_at === started_at &&
    findings.report === test_writer.report &&
    findings.checked_at === tests.checked_at &&
    findings.findings.length === tests.finding_count;
  return current ? findings.findings : [];
}

// builderWords says what a Builder is doing.
function builderWords(state: TeamRoleState["state"]): string {
  switch (state) {
    case "working":
    case "starting":
      return "working";
    case "waiting":
      return "waiting";
    case "needs_you":
      return "needs you";
    case "error":
      return "stopped on an error";
    case "not_started":
    case "ended":
      return "not running";
    case "unknown":
      return "unknown";
  }
}
