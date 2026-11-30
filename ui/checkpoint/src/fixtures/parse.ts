// parse.ts checks one Studio lifecycle fixture against the server's contract.
// A fixture is what the server returns about one moment of a change: its
// Studio snapshot, its Change Card and build when there are any, the team,
// and the workspace around it (the list of changes, the live target, the
// verification, the Tester's findings and the model) when the page has
// it. The recorded part and the workspace are kept in separate files
// (<name>.json and <name>.workspace.json); whoever reads a fixture joins
// them under "workspace", null when the fixture has no workspace file. The
// fixture set (index.ts) and the Studio test page both read
// fixtures through here, so a fixture that drifts from the contract fails
// the same way everywhere.

import {
  type ChangeBuild,
  type ChangeCardResult,
  type StudioSnapshotResult,
  type TeamSnapshot,
  isChangeBuild,
  isChangeCardResult,
  isChangeList,
  isLiveTargetStatus,
  isModelConnection,
  isPlainObject,
  isStoryRefreshResult,
  isStudioSnapshotResult,
  isTeamSnapshot,
  isTestFindings,
  isVerificationListResult,
  isVerificationReviewResult,
} from "../types";
import type { StudioWorkspace } from "../studio/studio-model";

// StudioLifecycleFixture is one checked fixture.
export interface StudioLifecycleFixture {
  readonly name: string;
  readonly studio: StudioSnapshotResult;
  readonly change: ChangeCardResult | null;
  readonly build: ChangeBuild | null;
  readonly team: TeamSnapshot;
  readonly workspace: StudioWorkspace | null;
}

// parseStudioFixture returns raw as a fixture, or throws naming the part
// that does not match the contract.
export function parseStudioFixture(name: string, raw: unknown): StudioLifecycleFixture {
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
    workspace: raw.workspace === null ? null : parseWorkspace(name, raw.workspace),
  };
}

// WORKSPACE_PARTS are the parts of a fixture's workspace.
const WORKSPACE_PARTS: ReadonlySet<string> = new Set([
  "changes",
  "live",
  "verification",
  "findings",
  "model",
  "openBuild",
  "storyRefresh",
  "runs",
]);

// parseWorkspace returns raw as a workspace, or throws naming the part that
// does not match the contract or that the workspace does not have.
function parseWorkspace(name: string, raw: unknown): StudioWorkspace {
  if (!isPlainObject(raw)) {
    throw new Error(`Invalid Studio fixture ${name}: workspace must be an object or null`);
  }
  const unknown = Object.keys(raw).filter((key) => !WORKSPACE_PARTS.has(key));
  if (unknown.length > 0) {
    throw new Error(`Invalid Studio fixture ${name}: workspace has unknown parts ${unknown.join(", ")}`);
  }
  const { changes, live, verification, findings, model, openBuild, storyRefresh, runs } = raw;
  if (!isChangeList(changes)) {
    throw new Error(`Invalid Studio fixture ${name}: workspace.changes failed schema validation`);
  }
  if (live !== null && !isLiveTargetStatus(live)) {
    throw new Error(`Invalid Studio fixture ${name}: workspace.live failed schema validation`);
  }
  if (verification !== null && !isVerificationReviewResult(verification)) {
    throw new Error(`Invalid Studio fixture ${name}: workspace.verification failed schema validation`);
  }
  if (findings !== null && !isTestFindings(findings)) {
    throw new Error(`Invalid Studio fixture ${name}: workspace.findings failed schema validation`);
  }
  if (model !== null && !isModelConnection(model)) {
    throw new Error(`Invalid Studio fixture ${name}: workspace.model failed schema validation`);
  }
  if (openBuild !== null && !isChangeBuild(openBuild)) {
    throw new Error(`Invalid Studio fixture ${name}: workspace.openBuild failed schema validation`);
  }
  if (storyRefresh !== null && !isStoryRefreshResult(storyRefresh)) {
    throw new Error(`Invalid Studio fixture ${name}: workspace.storyRefresh failed schema validation`);
  }
  if (runs !== null && !isVerificationListResult(runs)) {
    throw new Error(`Invalid Studio fixture ${name}: workspace.runs failed schema validation`);
  }
  return { changes, live, verification, findings, model, openBuild, storyRefresh, runs };
}
