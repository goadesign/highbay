// Connects Discover repository readiness, baseline test repair, and migrate-first
// legacy cleanup cards to the adoption controller without coupling views to app state.
import React from "react";
import { BriefView } from "./features/brief/brief-view";
import { AdoptionPanel, ServiceChoiceSection, StrategyChoiceSection } from "./features/project/adoption-panel";
import { RepositoryMigrationPanel } from "./features/project/migration-panel";
import { TestRepairPanel, type RepairAttentionTerminal } from "./features/project/test-repair-panel";
import {
  isUnblockedNewWorkspace, needsAdoptionStrategy, needsServiceChoice,
  resolveServiceSelection, resolveStrategySelection,
  type AdoptionService, type AdoptionStrategy,
} from "./domain/adoption";
import type { WorkspaceAddress } from "./domain/journey";
import {
  describeRoleAttention, roleAttentionKind, type RoleAttentionMap,
} from "./domain/roles";
import { canStartTestRepair, isActiveTestRepair } from "./domain/test-repair";
import type {
  RepositoryMigration, SubmittedBrief, TeamMessage, TeamRoleState,
  TeamSnapshot, TestRepair, WorkspaceAdoption,
} from "./types";
import type { AdoptionController } from "./workspace-adoption-controller";
import type { DesignNoteDraft } from "./workspace-route";

export interface AdoptionCardsOptions {
  hideServiceNotice?: boolean;
  requestSaved?: boolean;
  inFeatureBrief?: boolean;
  placement?: "above" | "below";
}

export interface WorkspaceAdoptionCardsProps {
  workspaceAdoption: WorkspaceAdoption | undefined;
  testRepair: TestRepair | undefined;
  migration: RepositoryMigration | undefined;
  roles: readonly TeamRoleState[];
  roleAttention: RoleAttentionMap;
  adoption: AdoptionController;
  disabled: boolean;
  primaryBaselineAction: boolean;
  options?: AdoptionCardsOptions;
  onRetryArchitect?: (featureChangeID: string) => void;
  onOpenTerminal: (role: TeamRoleState) => void;
  onNavigate: (address: WorkspaceAddress) => void;
  onRefresh: () => void;
}

function workerAttentionTerminal(
  roles: readonly TeamRoleState[],
  roleAttention: RoleAttentionMap,
  roleKind: "test_repair" | "legacy_cleanup",
  label: string,
  onOpenTerminal: (role: TeamRoleState) => void,
): RepairAttentionTerminal | undefined {
  const role = roles.find((item) => item.role === roleKind && item.has_terminal);
  if (role === undefined) return undefined;
  const kind = roleAttentionKind(role, roleAttention);
  if (kind === undefined) return undefined;
  return {
    detail: kind === "error"
      ? `The ${label} worker stopped with an error. Open its terminal to inspect.`
      : `${label} worker: ${describeRoleAttention(kind)}.`,
    onOpen: () => onOpenTerminal(role),
  };
}

// WorkspaceAdoptionCards renders active baseline repair, migrate-first workflow
// and legacy cleanup, and repository readiness summaries whenever relevant.
export function WorkspaceAdoptionCards({
  workspaceAdoption,
  testRepair,
  migration,
  roles,
  roleAttention,
  adoption,
  disabled,
  primaryBaselineAction,
  options,
  onRetryArchitect,
  onOpenTerminal,
  onNavigate,
  onRefresh,
}: WorkspaceAdoptionCardsProps): React.ReactElement | null {
  const activeRepair = isActiveTestRepair(testRepair) ? testRepair : undefined;
  const showAdoptionPanel = workspaceAdoption !== undefined && !isUnblockedNewWorkspace(workspaceAdoption);
  const showMigrationPanel = migration !== undefined &&
    !(options?.inFeatureBrief && migration.state === "restart");
  if (!showAdoptionPanel && activeRepair === undefined && !showMigrationPanel) return null;
  const repairAttention = workerAttentionTerminal(roles, roleAttention, "test_repair", "Test repair", onOpenTerminal);
  const cleanupAttention = workerAttentionTerminal(roles, roleAttention, "legacy_cleanup", "Legacy cleanup", onOpenTerminal);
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
          attentionTerminal={repairAttention}
          onResume={(baseCommit) => void adoption.startTestRepair(baseCommit)}
          onApprove={(repairID, candidateCommit) => void adoption.approveTestRepair(repairID, candidateCommit)}
          onDiscard={(repairID) => void adoption.discardTestRepair(repairID)}
          onConfirmChange={adoption.setRepairConfirmed}
          onOpenDiff={adoption.openRepairDiff}
          onOpenOutput={(opID, title) => adoption.openOutput(opID, title)}
          onRefresh={onRefresh}
        />
      )}
      {!showMigrationPanel ? null : (
        <RepositoryMigrationPanel
          migration={migration}
          disabled={disabled}
          pending={adoption.state.cleanupPending}
          error={adoption.state.cleanupError}
          confirmedKey={adoption.state.confirmedCleanupKey}
          baselineFailed={workspaceAdoption?.next === "fix_tests"}
          inFeatureBrief={options?.inFeatureBrief}
          placement={options?.placement}
          attentionTerminal={cleanupAttention}
          onStartCleanup={(featureChangeID) => void adoption.startLegacyCleanup(featureChangeID)}
          onSkipCleanup={(featureChangeID) => void adoption.skipLegacyCleanup(featureChangeID)}
          onApproveCleanup={(cleanupID, candidateCommit) => void adoption.approveLegacyCleanup(cleanupID, candidateCommit)}
          onDiscardCleanup={(cleanupID) => void adoption.discardLegacyCleanup(cleanupID)}
          onConfirmChange={adoption.setCleanupConfirmed}
          onOpenCleanupDiff={adoption.openCleanupDiff}
          onOpenOutput={(opID, title) => adoption.openOutput(opID, title)}
          onOpenStoryReport={(runID) => void adoption.openCleanupStoryReport(runID)}
          onRetryArchitect={onRetryArchitect}
          onNavigate={onNavigate}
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

export interface WorkspaceBriefStageProps {
  brief: SubmittedBrief;
  designAddress?: WorkspaceAddress;
  workspaceAdoption: WorkspaceAdoption | undefined;
  testRepair: TestRepair | undefined;
  migration: RepositoryMigration | undefined;
  team: TeamSnapshot;
  roleAttention: RoleAttentionMap;
  messages: readonly TeamMessage[];
  adoption: AdoptionController;
  disconnected?: boolean;
  disabled: boolean;
  waking: boolean;
  wakeMessage: string | null;
  startingSavedBrief: boolean;
  startSavedBriefMessage: string | null;
  savedServiceChoices: Readonly<Record<string, AdoptionService>>;
  savedStrategyChoices: Readonly<Record<string, AdoptionStrategy>>;
  activeNote: DesignNoteDraft | null;
  sendingNote: boolean;
  agentsChannelOpen: boolean;
  onChangeSavedService: (changeID: string, service: AdoptionService) => void;
  onChangeSavedStrategy: (changeID: string, strategy: AdoptionStrategy) => void;
  onStartSavedBrief: (
    changeID: string,
    commit: string,
    service: AdoptionService | undefined,
    strategy: AdoptionStrategy | undefined,
  ) => void;
  onSendBrief: (changeID: string) => void;
  onStartArchitect: () => void;
  startingArchitect: boolean;
  startArchitectError: string | null;
  onCorrect: (subject: string) => void;
  onDraftNote: (words: string) => void;
  onCancelNote: () => void;
  onSendNote: () => void;
  visibleTerminalHandle?: string;
  onFocusAgent?: (role: TeamRoleState, messageID?: string) => void;
  onOpenTerminal: (role: TeamRoleState) => void;
  onToggleChannel: (trigger: HTMLButtonElement) => void;
  onToggleTerminal: (role: TeamRoleState, trigger: HTMLButtonElement) => void;
  onReplyMessage: (message: TeamMessage) => void;
  onNavigate: (address: WorkspaceAddress) => void;
  onRefresh: () => void;
}

// WorkspaceBriefStage renders a saved request with its repository readiness,
// baseline repair, migrate-first cleanup, and saved start-parameter controls.
export function WorkspaceBriefStage({
  brief, designAddress, workspaceAdoption, testRepair, migration, team, roleAttention, messages, adoption,
  disconnected = false, disabled, waking, wakeMessage, startingSavedBrief, startSavedBriefMessage,
  savedServiceChoices, savedStrategyChoices, activeNote, sendingNote,
  agentsChannelOpen, onChangeSavedService, onChangeSavedStrategy,
  onStartSavedBrief, onSendBrief, onStartArchitect, startingArchitect, startArchitectError,
  onCorrect, onDraftNote, onCancelNote,
  onSendNote, visibleTerminalHandle, onFocusAgent, onOpenTerminal, onToggleChannel, onToggleTerminal, onReplyMessage, onNavigate, onRefresh,
}: WorkspaceBriefStageProps): React.ReactElement {
  const changeID = brief.change_id;
  const migrationForBrief = migration?.feature_change_id === changeID ? migration : undefined;
  const postMigrationReady = migrationForBrief?.state === "ready" && migrationForBrief.feature_commit !== undefined;
  const migrationRestart = migrationForBrief?.state === "restart";
  const currentCommit = postMigrationReady ? migrationForBrief.feature_commit : workspaceAdoption?.repository.commit;
  const showSavedStrategy = !postMigrationReady && !migrationRestart && brief.action === "start" &&
    needsAdoptionStrategy(workspaceAdoption);
  const chosenSavedStrategy = savedStrategyChoices[changeID] ?? brief.delivery?.strategy;
  const resolvedSavedStrategy = showSavedStrategy ? resolveStrategySelection(chosenSavedStrategy) : undefined;
  const showSavedService = !postMigrationReady && brief.action === "start" && workspaceAdoption !== undefined &&
    needsServiceChoice(workspaceAdoption);
  const chosenSavedService = savedServiceChoices[changeID] ?? brief.delivery?.service;
  const resolvedSavedService = showSavedService && workspaceAdoption !== undefined
    ? resolveServiceSelection(workspaceAdoption.repository.main_packages, chosenSavedService)
    : undefined;
  const canStartSaved = brief.action === "start" && currentCommit !== undefined;
  const staleSavedBrief = !postMigrationReady && brief.delivery !== undefined && currentCommit !== undefined &&
    brief.delivery.commit !== currentCommit;
  const activeRepair = isActiveTestRepair(testRepair) ? testRepair : undefined;
  const showAdoptionPanel = workspaceAdoption !== undefined && !isUnblockedNewWorkspace(workspaceAdoption);
  const adoptionPanel = !showAdoptionPanel && activeRepair === undefined && migrationForBrief === undefined
    ? undefined
    : (
      <WorkspaceAdoptionCards
        workspaceAdoption={workspaceAdoption}
        testRepair={testRepair}
        migration={migrationForBrief}
        roles={team.roles}
        roleAttention={roleAttention}
        adoption={adoption}
        disabled={disabled}
        primaryBaselineAction={!canStartSaved}
        options={{
          hideServiceNotice: showSavedService || (brief.delivery?.service !== undefined &&
            (workspaceAdoption?.repository.commit === undefined ||
              brief.delivery.commit === workspaceAdoption.repository.commit)),
          requestSaved: true,
          inFeatureBrief: true,
          placement: canStartSaved ? "below" : "above",
        }}
        onRetryArchitect={onSendBrief}
        onOpenTerminal={onOpenTerminal}
        onNavigate={onNavigate}
        onRefresh={onRefresh}
      />
    );

  return (
    <BriefView
      key={changeID}
      brief={brief}
      designAddress={designAddress}
      onNavigate={onNavigate}
      adoption={workspaceAdoption}
      testRepair={testRepair}
      migration={migrationForBrief}
      adoptionPanel={adoptionPanel}
      savedStrategySelector={showSavedStrategy ? (
        <StrategyChoiceSection
          value={chosenSavedStrategy}
          disabled={disabled || startingSavedBrief}
          embedded
          onChange={(strategy) => onChangeSavedStrategy(changeID, strategy)}
        />
      ) : undefined}
      savedServiceSelector={showSavedService && workspaceAdoption !== undefined ? (
        <ServiceChoiceSection
          mainPackages={workspaceAdoption.repository.main_packages}
          value={chosenSavedService}
          disabled={disabled || startingSavedBrief}
          omitHeading={!staleSavedBrief}
          embedded
          onChange={(service) => onChangeSavedService(changeID, service)}
        />
      ) : undefined}
      team={team}
      messages={messages}
      disconnected={disconnected}
      disabled={disabled}
      sending={waking}
      message={wakeMessage}
      startingSaved={startingSavedBrief}
      startSavedLabel={migrationRestart
        ? "Restart migration"
        : resolvedSavedStrategy === "migrate_first"
          ? "Start migration"
          : "Start designing"}
      startSavedMessage={startSavedBriefMessage}
      activeNote={activeNote}
      sendingNote={sendingNote}
      agentsChannelOpen={agentsChannelOpen}
      onSend={() => onSendBrief(changeID)}
      onStartArchitect={onStartArchitect}
      startingArchitect={startingArchitect}
      startArchitectError={startArchitectError}
      onStartSaved={canStartSaved
        ? () => onStartSavedBrief(changeID, currentCommit, resolvedSavedService, resolvedSavedStrategy)
        : undefined}
      onCorrect={onCorrect}
      onDraftNote={onDraftNote}
      onCancelNote={onCancelNote}
      onSendNote={onSendNote}
      visibleTerminalHandle={visibleTerminalHandle}
      onFocusAgent={onFocusAgent}
      onToggleChannel={onToggleChannel}
      onToggleTerminal={onToggleTerminal}
      onReplyMessage={onReplyMessage}
    />
  );
}
