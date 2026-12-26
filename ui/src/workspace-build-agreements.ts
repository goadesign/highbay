// Workspace agreement rows bind the exact saved revision to its available actions.
import { changeRevisionKey, type WorkspaceAddress } from "./domain/journey";
import type { BuildAgreementRow, BuildWaitingAction } from "./features/build/build-view";
import type {
  SetAsideOutcome, SetAsidePlace, SetAsidePress, SetAsideSelection,
} from "./features/build/set-aside-dialog";
import { replyUnconfirmed, type Outcome } from "./transport";
import type { BuildAgreement, Operations, WorkspaceOverview } from "./types";
import type { BuildOperation } from "./workspace-route";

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
  const target = workspace.open_build?.target_progress;
  if (target === undefined) {
    return { start: () => update({ operation: "add_to_build", payload: { agreements, base: { kind: "no_open_build" } } }) };
  }
  if (missingAgreementTitle || target.phase === "verification_unreadable") return {};
  return {
    addWaiting: {
      count: agreements.length,
      key: JSON.stringify([target.target.id, ...agreements.map(changeRevisionKey)]),
      run: () => update({
        operation: "add_to_build", payload: { agreements, base: { kind: "current_target", target_id: target.target.id } },
      }),
    },
  };
}

// settleSetAside says what one sent Set aside did, from its reply and the
// workspace read after it; read is undefined when that read failed. A refused
// or lost reply counts as set aside only when the read lists the exact request
// revision as set aside, whether this request landed or someone else's did.
// Otherwise a lost reply stays unconfirmed: the request may still arrive after
// the read, so the old placement proves nothing.
export function settleSetAside(
  sent: Operations["set_aside_change"]["request"], reply: Outcome<WorkspaceOverview>, read: WorkspaceOverview | undefined,
): Exclude<SetAsideOutcome, { kind: "not_sent" }> {
  const key = changeRevisionKey(sent.agreement);
  if (reply.ok || read?.set_aside_agreements.some((agreement) => changeRevisionKey(agreement) === key)) {
    return { kind: "set_aside" };
  }
  if (replyUnconfirmed(reply)) return { kind: "unconfirmed" };
  return { kind: "refused", message: reply.message, reread: read !== undefined };
}

// setAsideOffers lists the Set aside actions each place offers on one read:
// request rows offer theirs only once every request title is read, a failed
// verdict offers the build's own for the request its run names, and a working
// copy review offers the one that ends the build it waits on. An open
// confirmation offers its action again only while its place still does.
export function setAsideOffers(
  lists: Pick<WorkspaceAgreementLists, "included" | "waitingAgreements" | "preparingAgreements" | "includedSetAside">,
  endOpenBuild: SetAsideSelection | undefined,
): Record<SetAsidePlace, readonly SetAsideSelection[]> {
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
  onSetAside: (payload: Operations["set_aside_change"]["request"], press: SetAsidePress) => Promise<SetAsideOutcome>,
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

  const waitingAgreements = workspace.waiting_agreements.map((agreement) => {
    const key = changeRevisionKey(agreement);
    if (key === blockerKey) return waitingRow(agreement, `This design doesn’t include ${earlierRequests}. ${orderNext}`);
    if (readyKeys.has(key)) return waitingRow(agreement, "Ready to add.");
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
