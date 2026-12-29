// Workspace agreement rows bind the exact saved revision to its available actions.
import { firstUseBuildWaitReason } from "./domain/adoption";
import type { EarlierRequestStates } from "./domain/earlier-requests";
import { changeRevisionKey, type WorkspaceAddress } from "./domain/journey";
import { onlyReviewHolds } from "./domain/roles";
import type { BuildAgreementRow, BuildWaitingAction } from "./features/build/build-view";
import type { ProjectMergeCheck } from "./features/project/project-view";
import type { ProposalAgreementProps } from "./features/proposal/proposal-agreement";
import type {
  SetAsideOutcome, SetAsidePlace, SetAsidePress, SetAsideSelection,
} from "./features/build/set-aside-dialog";
import { replyUnconfirmed, type Outcome } from "./transport";
import type {
  BuildAgreement, BuildTarget, BuildTargetProgress, Operations, SetAsideChangeResult, StudioSnapshot, WorkspaceOverview,
} from "./types";
import type { BuildOperation, WorkspaceActionAvailability } from "./workspace-route";

// WorkspaceBuildAction is the single build-admission action derived from the
// workspace's open build and first-use adoption readiness (never
// migration.recovery). Proposal agreement, Work's waiting list, Build's add
// control, and build-admission retry all consume this union directly.
export type WorkspaceBuildAction =
  | { kind: "start_new" }
  | { kind: "update_current"; targetID: BuildTarget["id"]; phase: BuildTargetProgress["phase"] }
  | { kind: "wait_for_first_use"; reason: string };

// workspaceBuildAction derives the workspace's current build admission state
// from open_build.target_progress and first-use adoption. An open target
// updates that target (addToOpenBuild has no first-use gate); otherwise
// first-use checks gate starting a new build.
export function workspaceBuildAction(
  workspace: Pick<WorkspaceOverview, "open_build" | "adoption">,
): WorkspaceBuildAction {
  const progress = workspace.open_build?.target_progress;
  if (progress !== undefined) {
    return { kind: "update_current", targetID: progress.target.id, phase: progress.phase };
  }
  const reason = firstUseBuildWaitReason(workspace.adoption);
  if (reason !== undefined) return { kind: "wait_for_first_use", reason };
  return { kind: "start_new" };
}

// agreementRowFor formats a confirmed agreement into a row linked to its saved overview.
function agreementRowFor(agreement: BuildAgreement, titles: ReadonlyMap<string, string>) {
  const id = changeRevisionKey(agreement);
  const address: WorkspaceAddress = {
    kind: "change",
    id: agreement.change_id,
    proposal: { revision: agreement.request_revision, saved: true, design: { kind: "overview" } },
  };
  return { id, title: titles.get(id) ?? "Request title unavailable", address };
}

// existingProgramBlocker is the one reason Overview and Walk give while an
// existing program holds Agree, with the earlier request that chose it. It is
// absent while an answer, a repair or a design check comes first. Resume
// belongs only to the exact agreement the proposal builds on, so another
// agreement of the same request never offers it.
export function existingProgramBlocker(
  snapshot: Pick<StudioSnapshot, "agreement" | "based_on">,
  earlier: EarlierRequestStates,
  setAside: readonly BuildAgreementRow[],
  agreementRow: (agreement: BuildAgreement) => BuildAgreementRow,
  availability: WorkspaceActionAvailability,
): ProposalAgreementProps["blocker"] {
  const blockers = snapshot.agreement?.blockers ?? [];
  const blocker = blockers.find(({ kind }) => kind === "existing_program");
  if (blocker === undefined || !onlyReviewHolds(blockers) ||
    blockers.some(({ kind }) => kind === "dependencies_unavailable")) return undefined;
  const source = snapshot.based_on.find((item) => item.change_id === blocker.target_key);
  if (source?.state.kind === "agreed") {
    const { id, title, address } = agreementRow({ change_id: source.change_id, request_revision: source.state.agreed_revision });
    return { message: blocker.message, programRequest: {
      title, address, availability, resume: setAside.find((row) => row.id === id)?.restore,
    } };
  }
  const link = [...earlier.included, ...earlier.agreeFirst, ...earlier.notReady, ...earlier.changed]
    .find(({ changeID }) => changeID === blocker.target_key);
  return { message: blocker.message, programRequest: link === undefined ? undefined
    : { title: link.title ?? link.changeID, address: link.address, availability } };
}

// hasMissingAgreementTitle reports whether any active, queued, or mergeable
// agreement is missing its title in workspace.agreement_summaries.
export function hasMissingAgreementTitle(
  workspace: WorkspaceOverview,
  targetAgreements: readonly BuildAgreement[] | undefined,
  titles: ReadonlyMap<string, string>,
): boolean {
  return [
    ...(targetAgreements ?? []), ...workspace.waiting_agreements, ...workspace.preparing_agreements,
    ...workspace.set_aside_agreements, ...workspace.ready_agreements,
    ...workspace.checkable_merges.flatMap((merge) => merge.agreements),
  ].some((agreement) => !titles.has(changeRevisionKey(agreement)));
}

// waitingBuildActions binds the ready group to the existing start or add
// operation. Work and Build use the same availability for adding a group.
export function waitingBuildActions(
  workspace: WorkspaceOverview, missingAgreementTitle: boolean, update: (action: BuildOperation) => void,
): { start?: () => void; addWaiting?: BuildWaitingAction } {
  const agreements = workspace.ready_agreements;
  if (agreements.length === 0) return {};
  const action = workspaceBuildAction(workspace);
  switch (action.kind) {
    case "start_new":
      return { start: () => update({ operation: "add_to_build", payload: { agreements, base: { kind: "no_open_build" } } }) };
    case "update_current":
      if (missingAgreementTitle || action.phase === "verification_unreadable") return {};
      return {
        addWaiting: {
          count: agreements.length,
          key: JSON.stringify([action.targetID, ...agreements.map(changeRevisionKey)]),
          run: () => update({
            operation: "add_to_build", payload: { agreements, base: { kind: "current_target", target_id: action.targetID } },
          }),
        },
      };
    case "wait_for_first_use":
      return {};
  }
}

// mergeTitle names a merged group of requests by their titles, as Merged
// lists them, such as "Hold refunds for returns and Add instant refund caps".
export function mergeTitle(
  agreements: readonly BuildAgreement[], row: (agreement: BuildAgreement) => { title: string },
): string {
  return new Intl.ListFormat("en").format(agreements.map((agreement) => row(agreement).title));
}

// checksBuild is the target the page follows after a press of Run checks
// again for the merge pressedOn listed as targetID. read is the workspace
// read after the reply, or null when that read failed, and accepted the
// target a confirmed reply named. The build must carry the merge's exact
// agreements in order, as the checks build Highbay opens for it does, and
// after a confirmed press it must be the accepted target itself. A build that
// another tab opened for other changes, or a target replaced since the reply,
// is not the press's. Without a read, only a confirmed press is followed.
export function checksBuild(
  targetID: string, pressedOn: WorkspaceOverview | null, read: WorkspaceOverview | null, accepted: BuildTarget | undefined,
): BuildTarget | undefined {
  if (read === null) return accepted;
  const merge = pressedOn?.checkable_merges.find(({ id }) => id === targetID);
  const live = read.open_build?.target_progress?.target;
  if (merge === undefined || live === undefined || (accepted !== undefined && live.id !== accepted.id)) return undefined;
  return live.agreements.length === merge.agreements.length && merge.agreements.every((agreement, index) =>
    changeRevisionKey(agreement) === changeRevisionKey(live.agreements[index])) ? live : undefined;
}

// mergeCheckActions binds each merged group whose checks can run again to
// Run checks again for its merge. availability holds every press while the
// build is busy or reconnecting; the press of a merge whose reply is
// outstanding (pending) marks that control busy, so it keeps focus.
// missingTitle disables them all until every request title is read.
export function mergeCheckActions(
  workspace: WorkspaceOverview, row: (agreement: BuildAgreement) => { title: string },
  availability: WorkspaceActionAvailability, missingTitle: boolean, pending: BuildOperation | undefined,
  update: (action: BuildOperation) => void,
): ProjectMergeCheck[] {
  return workspace.checkable_merges.map((merge) => ({
    id: merge.id,
    title: mergeTitle(merge.agreements, row),
    run: () => update({ operation: "run_checks_again", payload: { target_id: merge.id } }),
    availability,
    busy: pending?.operation === "run_checks_again" && pending.payload.target_id === merge.id,
    disabled: missingTitle,
  }));
}

// settleSetAside says what one sent Set aside did, from its own reply.
// reread says whether the page read the workspace again after it. A reply
// with the server's result states what that save did to the build: ended it,
// kept it open, or changed none. The server decides every refusal before it
// saves and reads nothing after, so a refusal means nothing was set aside.
// A lost reply, or a server failure that is not a declared refusal, stays
// unconfirmed: the press may have landed, and only a read listing the exact
// request revision as set aside settles it (requestPlace).
export function settleSetAside(
  reply: Outcome<SetAsideChangeResult>, reread: boolean,
): Exclude<SetAsideOutcome, { kind: "pending" }> {
  if (reply.ok) return { kind: "set_aside", build: reply.result.build === "unchanged" ? undefined : reply.result.build };
  if (replyUnconfirmed(reply)) return { kind: "unconfirmed" };
  return { kind: "refused", message: reply.message, reread };
}

// RequestPlace is the list of Work in which one workspace read shows a
// request revision: Set aside, the open build, Waiting requests, or
// Preparing the next build.
export type RequestPlace = "set_aside" | "build" | "waiting" | "preparing";

// requestPlace says in which of Work's lists a workspace read shows the
// request revision id (changeRevisionKey), and is undefined when it shows it
// in none, as after it merged or a newer revision replaced it. A read listing
// it as set aside proves a press for it landed.
export function requestPlace(workspace: WorkspaceOverview, id: string): RequestPlace | undefined {
  const lists: readonly (readonly [RequestPlace, readonly BuildAgreement[]])[] = [
    ["set_aside", workspace.set_aside_agreements],
    ["build", workspace.open_build?.target_progress?.target.agreements ?? []],
    ["waiting", workspace.waiting_agreements],
    ["preparing", workspace.preparing_agreements],
  ];
  return lists.find(([, agreements]) => agreements.some((agreement) => changeRevisionKey(agreement) === id))?.[0];
}

// setAsideOffers lists the Set aside actions each kind of place offers on one
// read: request rows offer theirs only once every request title is read, a
// failed verdict offers the build's own for the request its run names, and a
// working copy review offers the one that ends the build it waits on while
// that review shows it. An open confirmation offers its action again only
// while its place still does.
export function setAsideOffers(
  lists: Pick<WorkspaceAgreementLists, "included" | "waitingAgreements" | "preparingAgreements" | "includedSetAside">,
  endOpenBuild: SetAsideSelection | undefined,
): Record<SetAsidePlace["kind"], readonly SetAsideSelection[]> {
  return {
    request_row: [...lists.included, ...lists.waitingAgreements, ...lists.preparingAgreements]
      .flatMap((row: BuildAgreementRow) => row.setAside === undefined ? [] : [row.setAside]),
    verdict: lists.includedSetAside,
    working_copy_review: endOpenBuild === undefined ? [] : [endOpenBuild],
  };
}

// WorkspaceAgreementLists is the build membership rows of one workspace read.
type WorkspaceAgreementLists = ReturnType<typeof buildWorkspaceAgreementLists>;

// buildWorkspaceAgreementLists derives the included, waiting, preparing, and
// set-aside build membership rows from the saved workspace overview.
export function buildWorkspaceAgreementLists(
  workspace: WorkspaceOverview,
  agreementTitles: ReadonlyMap<string, string>,
  missingAgreementTitle: boolean,
  onSetAside: (payload: Operations["set_aside_change"]["request"], press: SetAsidePress) => Promise<void>,
  onRestore: (agreement: BuildAgreement) => void,
) {
  const agreementRow = (agreement: BuildAgreement) => agreementRowFor(agreement, agreementTitles);
  const activeTarget = workspace.open_build?.target_progress?.target;
  const details = workspace.waiting_agreement_details;
  const blocker = details.order_blocker;
  const blockerKey = blocker === undefined ? undefined : changeRevisionKey(blocker);
  const blockerTitle = blockerKey === undefined ? undefined : agreementTitles.get(blockerKey);
  const readyKeys = new Set(workspace.ready_agreements.map(changeRevisionKey));
  const approvalBlockers = new Set(details.approval_blockers.map(changeRevisionKey));
  const earlierRequests = activeTarget !== undefined && readyKeys.size === 0 ? "the requests in this build" : "the earlier requests";
  const orderNext = "Set it aside to check which request can be added next.";

  // An outside agreement is set aside by revision without replacing the current target.
  const waitingRow = (agreement: BuildAgreement, detail: string | undefined): BuildAgreementRow => {
    const row = agreementRow(agreement);
    const holdsApproval = approvalBlockers.has(row.id);
    const approval = holdsApproval ? "Before approval, include this fix or set it aside." : undefined;
    return {
      ...row, detail: [detail, approval].filter(Boolean).join(" ") || undefined,
      setAside: missingAgreementTitle ? undefined : {
        kind: "waiting", id: row.id, title: row.title, holdsApproval, blocksOrder: row.id === blockerKey,
        confirm: (press) => onSetAside({ agreement, from: { kind: "waiting" } }, press),
      },
    };
  };

  const buildAction = workspaceBuildAction(workspace);
  const readyDetail = buildAction.kind === "wait_for_first_use"
    ? `Waiting until ${buildAction.reason}.`
    : "Ready to add.";

  const waitingAgreements = workspace.waiting_agreements.map((agreement) => {
    const key = changeRevisionKey(agreement);
    if (key === blockerKey) return waitingRow(agreement, `This design doesn’t include ${earlierRequests}. ${orderNext}`);
    if (readyKeys.has(key)) return waitingRow(agreement, readyDetail);
    return waitingRow(agreement, blockerTitle === undefined ? undefined : `Waiting behind “${blockerTitle}”.`);
  });
  const preparingAgreements = workspace.preparing_agreements.map((agreement) => {
    const key = changeRevisionKey(agreement);
    if (key === blockerKey) return waitingRow(agreement, `Review this design with the earlier changes. ${orderNext}`);
    if (approvalBlockers.has(key)) return waitingRow(agreement, "This design still needs review with the earlier changes.");
    return agreementRow(agreement);
  });
  const preparingBlocker = preparingAgreements.find((row) => row.id === blockerKey);
  const buildWaitingAgreements = [
    ...waitingAgreements.slice(0, readyKeys.size),
    ...(preparingBlocker === undefined ? [] : [preparingBlocker]),
    ...waitingAgreements.slice(readyKeys.size),
    ...preparingAgreements.filter((row) => row.id !== blockerKey && approvalBlockers.has(row.id)),
  ];
  // Each request in the active build has one Set aside, whether or not its
  // title was read. Build rows offer it only with every title; a verdict names
  // the request from its run, and the confirmation checks against this list.
  const includedSetAside = activeTarget === undefined ? [] : activeTarget.agreements.map(
    (agreement, index): SetAsideSelection => ({
      kind: "included", id: changeRevisionKey(agreement), title: agreementRow(agreement).title, targetID: activeTarget.id,
      endsBuild: index === 0, hasDependentChanges: index < activeTarget.agreements.length - 1,
      confirm: (press) => onSetAside({ agreement, from: { kind: "current_target", target_id: activeTarget.id } }, press),
    }),
  );

  return {
    agreementRow, includedSetAside,
    included: activeTarget === undefined ? [] : activeTarget.agreements.map((agreement, index): BuildAgreementRow => ({
      ...agreementRow(agreement), setAside: missingAgreementTitle ? undefined : includedSetAside[index],
    })),
    waitingAgreements, preparingAgreements, buildWaitingAgreements,
    setAsideAgreements: workspace.set_aside_agreements.map((agreement) => ({
      ...agreementRow(agreement),
      restore: () => onRestore(agreement),
    })),
  };
}
