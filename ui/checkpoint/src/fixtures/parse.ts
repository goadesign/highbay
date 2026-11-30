// parse.ts checks one Studio lifecycle fixture against the server's contract.
// A fixture is what the server returns about one moment of a change: its
// Studio snapshot, its Change Card and build when there are any, and the
// team. The fixture set (index.ts) and the Studio test page both read
// fixtures through here, so a fixture that drifts from the contract fails
// the same way everywhere.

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

// StudioLifecycleFixture is one checked fixture.
export interface StudioLifecycleFixture {
  readonly name: string;
  readonly studio: StudioSnapshotResult;
  readonly change: ChangeCardResult | null;
  readonly build: ChangeBuild | null;
  readonly team: TeamSnapshot;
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
  };
}
