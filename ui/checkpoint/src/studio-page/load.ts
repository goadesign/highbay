// load.ts reads from the server everything the Studio shows for one
// selection: the Studio snapshot, and for a Change Card the card, its
// build, its verification runs, the review of its passed run, the Tester's
// findings, the live target and the model; for the design in the
// repository, the evaluation of the Architect's draft. The page reads the
// list of changes and the team itself and passes them in, so nothing is
// read twice.
//
// The snapshot, the card when a change is selected, the build of an agreed
// change and the review of its passed build's run are required: the Studio
// cannot show the selection without them, and their failure is the page's
// to show. A build the page could not read is never shown as none, which
// would offer to start one while it exists, and a review it could not read
// is never shown as not loaded yet, which would hide why the change cannot
// land. Every other part is optional: a refused or failed read leaves it
// null, which the Studio shows as not loaded.

import type { ChangeBuild, ChangeList, TeamSnapshot } from "../types";
import type { StudioSubject, StudioWorkspace } from "../studio/studio-model";
import { type StudioSelection, snapshotRequest } from "./requests";
import type { Failure, Outcome, Transport } from "./transport";

// Loaded is the subject the Studio shows, or why it could not be read.
export type Loaded = { readonly ok: true; readonly subject: StudioSubject } | ({ readonly ok: false } & Failure);

// loadSubject reads the selection's subject. changes and team are the
// page's own current reads; changes is null while the page does not have
// the list. signal stops every read when the page no longer needs them.
export async function loadSubject(
  send: Transport,
  selection: StudioSelection,
  changes: ChangeList | null,
  team: TeamSnapshot,
  signal?: AbortSignal
): Promise<Loaded> {
  const changeId = selection.changeId;
  const [snapshot, card] = await Promise.all([
    send("get_studio_snapshot", snapshotRequest(selection), signal),
    changeId === null ? Promise.resolve(null) : send("get_change", { change_id: changeId }, signal),
  ]);
  if (!snapshot.ok) {
    return snapshot;
  }
  if (card !== null && !card.ok) {
    return card;
  }
  const change = card === null ? null : card.result;
  const agreed = change !== null && change.status === "confirmed";
  let build: ChangeBuild | null = null;
  if (agreed && changeId !== null) {
    const read = await send("get_build", { change_id: changeId }, signal);
    if (!read.ok) {
      return read;
    }
    build = read.result;
  }
  const started = build?.build.state === "started" ? build.build : undefined;
  const passedRun = started?.taking.state === "passed" ? started.taking.run_id : undefined;
  const openBuild = changes?.open_build;
  const [runs, verification, findings, live, model, otherBuild, storyRefresh] = await Promise.all([
    agreed && changeId !== null ? send("list_verifications", { change_id: changeId }, signal) : null,
    passedRun === undefined ? null : send("review_verification", { run_id: passedRun }, signal),
    started?.test_writer.tests.state === "needs_changes" && changeId !== null
      ? send("get_test_findings", { change_id: changeId }, signal)
      : null,
    agreed ? send("get_live_target", {}, signal) : null,
    agreed ? send("get_model_connection", {}, signal) : null,
    openBuild === undefined || openBuild.change_id === changeId
      ? null
      : send("get_build", { change_id: openBuild.change_id }, signal),
    changeId === null ? send("get_story_refresh", {}, signal) : null,
  ]);
  if (verification !== null && !verification.ok) {
    return verification;
  }
  const workspace: StudioWorkspace | null =
    changes === null
      ? null
      : {
          changes,
          live: optional(live),
          verification: verification === null ? null : verification.result,
          findings: optional(findings),
          model: optional(model),
          openBuild: openBuildOf(openBuild?.change_id, changeId, build, optional(otherBuild)),
          storyRefresh: optional(storyRefresh),
          runs: optional(runs),
        };
  return {
    ok: true,
    subject: { studio: snapshot.result, change, build, team, workspace },
  };
}

// optional returns the result of an optional read, or null when it was not
// sent or did not succeed.
function optional<T>(outcome: Outcome<T> | null): T | null {
  return outcome !== null && outcome.ok ? outcome.result : null;
}

// openBuildOf returns the open build as the server returned it: the
// selected change's own build when the open build is that change's, the
// one read for it otherwise, or null when no build is open.
function openBuildOf(
  openChangeId: string | undefined,
  changeId: string | null,
  build: ChangeBuild | null,
  other: ChangeBuild | null
): ChangeBuild | null {
  if (openChangeId === undefined) {
    return null;
  }
  return openChangeId === changeId ? build : other;
}
