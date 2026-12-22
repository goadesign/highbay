// Agreement rows are the confirmed agreements the workspace lists in Build:
// the build's own, those waiting or preparing, and those set aside. Each row
// links to the agreement's saved overview and carries its saved title.
import type { BuildAgreement, WorkspaceOverview } from "../types";
import { changeRevisionKey, type WorkspaceAddress } from "./journey";

// agreementRowFor formats a confirmed agreement into a row linked to its saved overview.
export function agreementRowFor(agreement: BuildAgreement, titles: ReadonlyMap<string, string>) {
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
  onSetAside: (targetID: string, agreement: BuildAgreement) => void,
  onRestore: (agreement: BuildAgreement) => void,
) {
  const agreementRow = (agreement: BuildAgreement) => agreementRowFor(agreement, agreementTitles);
  const activeTarget = workspace.open_build?.target_progress?.target;
  const readyKeys = new Set(workspace.ready_agreements.map(changeRevisionKey));
  return {
    agreementRow,
    included: activeTarget === undefined ? [] : activeTarget.agreements.map((agreement) => ({
      ...agreementRow(agreement),
      setAside: missingAgreementTitle ? undefined : () => onSetAside(activeTarget.id, agreement),
    })),
    waitingAgreements: workspace.waiting_agreements.map((agreement) => ({
      ...agreementRow(agreement),
      detail: workspace.ready_agreements.length < workspace.waiting_agreements.length && readyKeys.has(changeRevisionKey(agreement))
        ? "Ready to add" : undefined,
    })),
    preparingAgreements: workspace.preparing_agreements.map(agreementRow),
    setAsideAgreements: workspace.set_aside_agreements.map((agreement) => ({
      ...agreementRow(agreement),
      restore: () => onRestore(agreement),
    })),
  };
}
