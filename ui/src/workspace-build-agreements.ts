// Workspace agreement rows bind the exact saved revision to its available actions.
import { changeRevisionKey, type WorkspaceAddress } from "./domain/journey";
import type { BuildAgreementRow } from "./features/build/build-view";
import type { BuildAgreement, Operations, WorkspaceOverview } from "./types";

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

// buildWorkspaceAgreementLists derives the included, waiting, preparing, and
// set-aside build membership rows from the saved workspace overview.
export function buildWorkspaceAgreementLists(
  workspace: WorkspaceOverview,
  agreementTitles: ReadonlyMap<string, string>,
  missingAgreementTitle: boolean,
  onSetAside: (payload: Operations["set_aside_change"]["request"]) => void,
  onRestore: (agreement: BuildAgreement) => void,
) {
  const agreementRow = (agreement: BuildAgreement) => agreementRowFor(agreement, agreementTitles);
  const activeTarget = workspace.open_build?.target_progress?.target;
  const details = workspace.waiting_agreement_details;
  const blocker = details?.order_blocker;
  const blockerKey = blocker === undefined ? undefined : changeRevisionKey(blocker);
  const blockerTitle = blockerKey === undefined ? undefined : agreementTitles.get(blockerKey);
  const readyKeys = new Set(workspace.ready_agreements.map(changeRevisionKey));
  const approvalBlockers = new Set(details?.approval_blockers.map(changeRevisionKey));

  // An outside agreement is set aside by revision without replacing the current target.
  const waitingRow = (agreement: BuildAgreement, detail: string | undefined): BuildAgreementRow => {
    const row = agreementRow(agreement);
    return {
      ...row, detail,
      setAside: missingAgreementTitle || details === undefined ? undefined : {
        kind: "waiting", id: row.id, title: row.title, holdsApproval: approvalBlockers.has(row.id),
        confirm: () => onSetAside({ agreement, from: { kind: "waiting" } }),
      },
    };
  };

  const waitingAgreements = workspace.waiting_agreements.map((agreement) => {
    const key = changeRevisionKey(agreement);
    if (key === blockerKey) return waitingRow(agreement, "Agreed against a different set of earlier requests");
    if (readyKeys.has(key)) return waitingRow(agreement, blocker === undefined ? undefined : "Ready to add");
    return waitingRow(agreement, blockerTitle === undefined ? undefined : `Waiting behind “${blockerTitle}”`);
  });
  const preparingAgreements = workspace.preparing_agreements.map((agreement) => {
    const key = changeRevisionKey(agreement);
    return key === blockerKey || approvalBlockers.has(key)
      ? waitingRow(agreement, "Needs review with the earlier requests")
      : agreementRow(agreement);
  });
  const preparingBlocker = preparingAgreements.find((row) => row.id === blockerKey);
  const buildWaitingAgreements = [
    ...waitingAgreements.slice(0, readyKeys.size),
    ...(preparingBlocker === undefined ? [] : [preparingBlocker]),
    ...waitingAgreements.slice(readyKeys.size),
    ...preparingAgreements.filter((row) => row.id !== blockerKey && approvalBlockers.has(row.id)),
  ];

  return {
    agreementRow,
    included: activeTarget === undefined ? [] : activeTarget.agreements.map((agreement, index): BuildAgreementRow => {
      const row = agreementRow(agreement);
      return {
        ...row,
        setAside: missingAgreementTitle ? undefined : {
          kind: "included", title: row.title, endsBuild: index === 0,
          hasDependentChanges: index < activeTarget.agreements.length - 1,
          confirm: () => onSetAside({ agreement, from: { kind: "current_target", target_id: activeTarget.id } }),
        },
      };
    }),
    waitingAgreements, preparingAgreements, buildWaitingAgreements,
    setAsideAgreements: workspace.set_aside_agreements.map((agreement) => ({
      ...agreementRow(agreement),
      restore: () => onRestore(agreement),
    })),
  };
}
