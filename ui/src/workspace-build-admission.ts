// Coordinates exact Design agreements and the Build target the workspace can show.
import { changeRevisionKey, type WorkspaceAddress } from "./domain/journey";
import type { BuildAgreement, BuildTarget, ChangeRevision, Operations, WorkspaceOverview } from "./types";
import { workspaceBuildAction } from "./workspace-build-agreements";
import { addressForBuildTarget, type AddAgreements, type WorkspaceRequest } from "./workspace-route";
import { replyUnconfirmed, type Failure } from "./transport";

// BuildErrorNotice retains a build refusal message and whether it comes from
// a typed tests_branch_in_use refusal whose Reference section helps resolve it.
export interface BuildErrorNotice {
  message: string;
  externalBranchRecovery?: boolean;
}

// buildErrorNotice maps a failed build action into a typed display notice.
export function buildErrorNotice(failure: Failure): BuildErrorNotice {
  return {
    message: failure.message,
    externalBranchRecovery: failure.body?.name === "tests_branch_in_use" ? true : undefined,
  };
}

// BuildAdmissionNotice retains the outcome and exact request for the saved agreements.
export interface BuildAdmissionNotice {
  request: AddAgreements;
  message: string;
  retry: boolean;
  externalBranchRecovery?: boolean;
  acceptedBuild?: WorkspaceAddress;
  // A failure received after navigation also appears on the visit that received it.
  receivedOnOtherVisit?: number;
}

// SavedEarlierAgreement identifies the reviewed proposal and the Agreement the
// server saved for it during the same user action.
export interface SavedEarlierAgreement extends ChangeRevision {
  proposal: ChangeRevision;
  title: string;
}

// ProposalActionNotice names the exact earlier proposal that stopped an
// Agreement spanning several requests, when there was one.
export interface ProposalActionNotice {
  message: string;
  earlier?: ChangeRevision & { title: string };
  savedEarlier?: readonly SavedEarlierAgreement[];
  conflict?: ChangeRevision;
  build?: "start" | "update";
}

// confirmBuildAgreements confirms earlier proposals in order and uses the exact saved revisions.
// A zero-save reload refusal returns { reload: true } so the workspace bar keeps
// the one Reload alert without a duplicate proposal error or redundant refresh;
// a reload refusal after earlier agreements saved returns the truthful partial-save note.
export async function confirmBuildAgreements(
  request: WorkspaceRequest, current: Operations["confirm_intent"]["request"],
  approved: readonly BuildAgreement[],
  pending: readonly { confirmation: Operations["confirm_intent"]["request"]; title: string }[],
  sessionIsActive: () => boolean,
): Promise<{ agreements: BuildAgreement[] } | ProposalActionNotice | { reload: true } | undefined> {
  const agreements = [...approved];
  const savedEarlier: SavedEarlierAgreement[] = [];
  for (const { confirmation, title } of [...pending, { confirmation: current, title: undefined }]) {
    if (!sessionIsActive()) return;
    const proposal = { change_id: confirmation.change_id, request_revision: confirmation.request_revision };
    const submitted = {
      ...confirmation,
      reviewed_predecessors: confirmedEarlierRevisions(confirmation.reviewed_predecessors, savedEarlier),
    };
    const saved = await request("confirm_intent", submitted);
    if (!saved.ok) {
      if (saved.kind === "reload") return savedEarlier.length === 0 ? { reload: true } : {
        message: "This tab could not agree to the remaining requests.", savedEarlier,
        ...(title === undefined ? {} : { earlier: { ...proposal, title } }),
      };
      const message = replyUnconfirmed(saved)
        ? "Highbay couldn’t confirm whether it saved this agreement. Check the latest design before continuing."
        : saved.message;
      return {
        message,
        ...(savedEarlier.length === 0 ? {} : { savedEarlier }),
        ...(title === undefined ? {} : { earlier: { ...proposal, title } }),
        ...(saved.body?.name === "conflict" ? { conflict: proposal } : {}),
      };
    }
    const agreement = { change_id: saved.result.change_id, request_revision: saved.result.request_revision };
    agreements.push(agreement);
    if (title !== undefined) savedEarlier.push({ ...agreement, proposal, title });
  }
  if (sessionIsActive()) return { agreements };
}

// confirmedEarlierRevisions replaces only the exact proposal confirmed by
// this action with the Agreement returned for it.
export function confirmedEarlierRevisions(
  reviewed: readonly ChangeRevision[], saved: readonly SavedEarlierAgreement[],
): ChangeRevision[] {
  return reviewed.map((item) => {
    const confirmed = saved.find((agreement) => changeRevisionKey(agreement.proposal) === changeRevisionKey(item));
    return confirmed === undefined ? item : {
      change_id: confirmed.change_id, request_revision: confirmed.request_revision,
    };
  });
}

// visibleAddition returns the exact target a Build route can show after an Add.
export function visibleAddition(
  add: AddAgreements, open: WorkspaceOverview["open_build"], accepted: BuildTarget | undefined,
): BuildTarget | undefined {
  const live = open?.target_progress?.target;
  if (live !== undefined && (accepted === undefined || live.id === accepted.id) &&
      add.agreements.every((item) => live.agreements.some((member) => changeRevisionKey(member) === changeRevisionKey(item)))) return live;
  // Before target progress is available, the single-change Build route can
  // already show preparation for the exact agreement returned by a successful Add.
  if (live === undefined && open !== undefined && accepted?.agreements.length === 1 &&
      add.agreements.length === 1 && changeRevisionKey(accepted.agreements[0]) === changeRevisionKey(open) &&
      changeRevisionKey(open) === changeRevisionKey(add.agreements[0])) return accepted;
}

// admissionNotice describes a refusal or a result the current workspace cannot yet show.
export function admissionNotice(
  request: AddAgreements, failure: Failure | undefined, accepted?: BuildTarget, receivedOnOtherVisit?: number,
): BuildAdmissionNotice {
  if (failure === undefined) return {
    request, message: "Highbay accepted the build update.", retry: false,
    acceptedBuild: accepted === undefined ? { kind: "build" } : addressForBuildTarget(accepted.agreements),
  };
  if (failure.kind === "reload") {
    return { request, message: "Highbay could not add it to the build from this tab.", retry: false, receivedOnOtherVisit };
  }
  if (failure.body === undefined || failure.body.name === "unavailable") {
    return { request, message: "Highbay couldn’t confirm whether the build accepted your agreement.", retry: true, receivedOnOtherVisit };
  }
  const retry = failure.body.name !== "target_changed" && failure.body.name !== "drafted_before_drop" &&
    failure.body.name !== "design_changed_outside" && failure.body.name !== "not_found";
  const externalBranchRecovery = failure.body.name === "tests_branch_in_use" ? true : undefined;
  return { request, message: failure.message, retry, externalBranchRecovery, receivedOnOtherVisit };
}

// designBuildRecovery binds a previous outcome or the saved ready list to the design being read.
export function designBuildRecovery(
  workspace: Pick<WorkspaceOverview, "ready_agreements" | "open_build" | "adoption" | "unreadable">,
  agreement: BuildAgreement,
  outcome: BuildAdmissionNotice | undefined,
  pending?: AddAgreements,
) {
  const key = changeRevisionKey(agreement);
  const last = outcome?.request.agreements.at(-1);
  const notice = last !== undefined && changeRevisionKey(last) === key ? outcome : undefined;
  const ready = workspace.ready_agreements;
  const open = workspace.open_build?.target_progress?.target;
  if (notice === undefined && !ready.some((item) => changeRevisionKey(item) === key)) return undefined;
  const retrying = notice !== undefined && notice.request === pending;
  if (notice !== undefined && !retrying && visibleAddition(notice.request, workspace.open_build, undefined) !== undefined) return undefined;
  const buildAction = workspaceBuildAction(workspace);
  const base = notice?.request.base;
  const matchesBase = base?.kind === "no_open_build" ? buildAction.kind === "start_new" :
    base?.kind === "current_target" && buildAction.kind === "update_current" && base.target_id === buildAction.targetID;
  // The save response can arrive before Work lists the agreement. Once Work
  // lists it, respect a changed ready prefix instead of offering a stale retry.
  const readyListsAgreement = ready.some((item) => changeRevisionKey(item) === key);
  const matchesReadyPrefix = notice?.request.agreements.every((item, index) =>
    ready[index] !== undefined && changeRevisionKey(item) === changeRevisionKey(ready[index]));
  // A damaged build history refuses every start until the project is reset.
  const needsReset = workspace.unreadable.some((state) => state.subject === "build_history" && state.recovery === "reset_project");
  const retry = notice?.retry === true && !needsReset && (retrying || matchesBase && (!readyListsAgreement || matchesReadyPrefix))
    ? notice.request : undefined;
  const build = notice?.acceptedBuild ?? (open === undefined ? undefined : addressForBuildTarget(open.agreements));
  const waitMessage = notice?.message !== undefined ? undefined
    : buildAction.kind === "wait_for_first_use" ? `Starting a build waits until ${buildAction.reason}.`
    : undefined;
  return { message: notice?.message, waitMessage, externalBranchRecovery: notice?.externalBranchRecovery,
    retry, retrying, link: build ?? { kind: "project" } satisfies WorkspaceAddress,
    label: build === undefined ? "Open Work" : "Open Build" };
}
