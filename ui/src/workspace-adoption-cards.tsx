// Connects Discover repository readiness and baseline test repair cards to
// the workspace adoption controller without coupling feature views to app state.
import React from "react";
import { AdoptionPanel } from "./features/project/adoption-panel";
import { TestRepairPanel, type RepairAttentionTerminal } from "./features/project/test-repair-panel";
import { isUnblockedNewWorkspace } from "./domain/adoption";
import { canStartTestRepair, isActiveTestRepair } from "./domain/test-repair";
import type { TestRepair, WorkspaceAdoption } from "./types";
import type { AdoptionController } from "./workspace-adoption-controller";

export interface AdoptionCardsOptions {
  hideServiceNotice?: boolean;
  requestSaved?: boolean;
  placement?: "above" | "below";
}

export interface WorkspaceAdoptionCardsProps {
  workspaceAdoption: WorkspaceAdoption | undefined;
  testRepair: TestRepair | undefined;
  adoption: AdoptionController;
  disabled: boolean;
  primaryBaselineAction: boolean;
  options?: AdoptionCardsOptions;
  attentionTerminal?: RepairAttentionTerminal;
  onRefresh: () => void;
}

// WorkspaceAdoptionCards renders the active baseline repair card ahead of the
// repository readiness summary whenever either is relevant on Discover.
export function WorkspaceAdoptionCards({
  workspaceAdoption,
  testRepair,
  adoption,
  disabled,
  primaryBaselineAction,
  options,
  attentionTerminal,
  onRefresh,
}: WorkspaceAdoptionCardsProps): React.ReactElement | null {
  const activeRepair = isActiveTestRepair(testRepair) ? testRepair : undefined;
  const showAdoptionPanel = workspaceAdoption !== undefined && !isUnblockedNewWorkspace(workspaceAdoption);
  if (!showAdoptionPanel && activeRepair === undefined) return null;
  return (
    <>
      {activeRepair === undefined ? null : (
        <TestRepairPanel
          repair={activeRepair}
          disabled={disabled}
          pending={adoption.state.repairPending}
          error={adoption.state.repairError}
          confirmedKey={adoption.state.confirmedRepairKey}
          placement={options?.placement}
          attentionTerminal={attentionTerminal}
          onResume={(baseCommit) => void adoption.startTestRepair(baseCommit)}
          onApprove={(repairID, candidateCommit) => void adoption.approveTestRepair(repairID, candidateCommit)}
          onDiscard={(repairID) => void adoption.discardTestRepair(repairID)}
          onConfirmChange={adoption.setRepairConfirmed}
          onOpenDiff={adoption.openRepairDiff}
          onOpenOutput={(opID, title) => adoption.openOutput(opID, title)}
          onRefresh={onRefresh}
        />
      )}
      {showAdoptionPanel ? (
        <AdoptionPanel
          adoption={workspaceAdoption}
          disabled={disabled}
          startingBaseline={adoption.state.startingBaseline}
          baselineError={adoption.state.baselineError}
          canStartRepair={canStartTestRepair(workspaceAdoption, testRepair)}
          startingRepair={adoption.state.repairPending === "start"}
          repairError={adoption.state.repairError}
          primaryBaselineAction={primaryBaselineAction}
          hideServiceNotice={options?.hideServiceNotice}
          requestSaved={options?.requestSaved}
          placement={options?.placement}
          onRunBaseline={(commit) => void adoption.runBaseline(commit)}
          onStartRepair={(commit) => void adoption.startTestRepair(commit)}
          onOpenOutput={(opID, title) => adoption.openOutput(opID, title)}
          onRefresh={onRefresh}
        />
      ) : null}
    </>
  );
}
