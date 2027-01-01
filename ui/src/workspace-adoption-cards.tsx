// Connects Discover repository readiness, baseline test repair, and migrate-first
// legacy cleanup cards to the adoption controller without coupling views to app state.
import React, { useLayoutEffect, useRef } from "react";
import { BriefView } from "./features/brief/brief-view";
import { AdoptionPanel, ServiceBoundaryReview, ServiceChoiceSection, StrategyChoiceSection } from "./features/project/adoption-panel";
import { ExistingRepositoryOpening, type RequestSendStatus, UnsentFeatureDraft } from "./features/project/discover-opening";
import { DiscardedRepairs } from "./features/project/discarded-repairs";
import { RepositoryFindingFiles } from "./features/project/repository-finding-files";
import { RepositoryMigrationPanel } from "./features/project/migration-panel";
import { UnconfirmedCheckNotice } from "./features/project/unconfirmed-check";
import { RepairCheckCard, TestRepairPanel, type RepairAttentionTerminal } from "./features/project/test-repair-panel";
import {
  adoptionLeadsProjectHome, adoptionReadinessBadge, canStartRepositoryBrief, checkoutSetupStep,
  currentServiceImports, dependencyCheckFailure, firstRequestStrategyRepository,
  hasMissedPlanNotice, hasServiceCheck,
  isUnblockedNewWorkspace, isUnsupportedRepository, includedStrategyEffect, needsAdoptionStrategy, needsServiceChoice, repositoryBlockers,
  requestWaitsOnCheck,
  resolveServiceSelection, resolveStrategySelection, serviceCheckStep, shortCommit, stoppableCheck,
  type AdoptionService, type AdoptionStrategy, type OpenRequestCheck, type SavedBriefProgress,
} from "./domain/adoption";
import { selectRunningCheckObservation } from "./domain/check-progress";
import { designStartNotice } from "./domain/start-notice";
import {
  checkRecoveryOffered, serviceCheckRequest, serviceCheckRetryable, type ServiceCheckRequest,
} from "./domain/checkout-recovery";
import type { PendingDesignNoteAttempt } from "./domain/design-note-storage";
import type { DiscoverIntent, WorkspaceAddress } from "./domain/journey";
import { migrationHoldsComposer, migrationOffersImportReview } from "./domain/migration";
import type { Transport } from "./transport";
import { LinkButton, WorkspaceLink } from "./ui";
import {
  describeRoleAttention, describeRoleError, roleAttentionKind, type RoleAttentionMap,
} from "./domain/roles";
import {
  baselineRepairUnderway, canStartTestRepair, discardedRepairNotice, isActiveTestRepair, originalProofDiverged,
  repairStartingBaseline,
} from "./domain/test-repair";
import type {
  BriefCorrection, RepositoryMigration, SubmittedBrief, TeamRoleState,
  TeamSnapshot, TestRepair, WorkspaceActivity, WorkspaceAdoption, WorkspaceOverview,
} from "./types";
import type { AdoptionController } from "./workspace-adoption-controller";
import { startError, startProgress, startState, type RequestActions } from "./workspace-brief-controller";
import type { DesignNoteDraft, WorkspaceActionAvailability } from "./workspace-route";
import type { GuideStageWork } from "./workspace-stage-activity";
import type { CorrectionRow, DiscoverCorrectionTarget } from "./domain/corrections";

export interface AdoptionCardsOptions {
  discoverOpening?: boolean;
  omitBaseline?: boolean;
  hideServiceNotice?: boolean;
  strategyChoiceShown?: boolean;
  requestSaved?: boolean;
  baselineRunNote?: string;
  hasUnsavedRequest?: boolean;
  composerReady?: boolean;
  migrationHeld?: boolean;
  planActionShown?: boolean;
  inFeatureBrief?: boolean;
  // checkoutNamedByStage: the saved request's page heading names the
  // checked-out commit's setup state, which the cards then don't repeat.
  checkoutNamedByStage?: boolean;
  // openRequest says how the checkout's check bears on the open saved request.
  openRequest?: OpenRequestCheck;
  migrationDetailsShown?: boolean;
  placement?: "above" | "below";
}

// WorkspaceDiscardedRepairs connects the Work list to the controller that
// reopens the retained attempt and returns focus to the restored card.
export function WorkspaceDiscardedRepairs({ workspace, adoption, disabled }: {
  workspace: WorkspaceOverview;
  adoption: AdoptionController;
  disabled: boolean;
}) {
  const removalNotice = adoption.discardRemovalNotice();
  if (workspace.discarded_repairs.length === 0 && adoption.state.discarded.error === null &&
    adoption.state.discarded.dialog === null && removalNotice === null) return null;
  return <DiscardedRepairs copies={workspace.discarded_repairs} disabled={disabled}
    pending={adoption.state.discarded.pending} error={adoption.state.discarded.error}
    dialog={adoption.state.discarded.dialog} removalNotice={removalNotice}
    onHeading={(node) => adoption.focusRepairTarget(node, "list")}
    onCheckAgain={(copy) => void adoption.checkReopenedRepair(copy)}
    onOpenRemoval={adoption.openDiscardRemoval} onCloseRemoval={adoption.closeDiscardRemoval}
    onConfirmRemoval={() => void adoption.confirmDiscardRemoval()} onCheckRemoval={() => void adoption.checkDiscardRemoval()}
    onReopen={(copy) => void adoption.reopenDiscardedRepair(copy)} />;
}

// projectDiscoverEntry chooses the opening for the current repository and
// places its check evidence. The composer retains its browser-owned draft.
export function projectDiscoverEntry({
  scope, projectName, workspace, activeRepair, controller, disabled, composer, hasUnsavedRequest, planningDraftReady,
  requestSend, discoverIntent, onClearDiscoverIntent, renderAdoptionPanel,
}: {
  scope: string;
  projectName: string;
  workspace: WorkspaceOverview;
  activeRepair: TestRepair | undefined;
  controller: AdoptionController;
  disabled: boolean;
  composer: (keepImportsAt?: string) => React.ReactNode;
  hasUnsavedRequest: boolean;
  planningDraftReady?: boolean;
  requestSend: RequestSendStatus;
  discoverIntent?: DiscoverIntent;
  onClearDiscoverIntent?: () => void;
  renderAdoptionPanel: (options: AdoptionCardsOptions) => React.ReactNode;
}): { entry: React.ReactNode; adoptionFirst: boolean; adoptionPanel: React.ReactNode } {
  const { adoption, migration } = workspace;
  const migrationHolds = migrationHoldsComposer(workspace);
  const canStart = canStartRepositoryBrief(adoption);
  const keepChecksFirst = adoptionLeadsProjectHome(adoption, workspace.test_repair, migrationHolds);
  const featureID = migration?.feature_change_id;
  const heldDelivery = featureID === undefined ? undefined : workspace.designing.find((item) => item.change_id === featureID)?.delivery;
  const heldService = heldDelivery?.service !== undefined &&
    (adoption?.repository.commit === undefined || heldDelivery.commit === adoption.repository.commit);
  const showComposer = !isUnsupportedRepository(adoption) && repositoryBlockers(adoption).length === 0 && !migrationHolds;
  const discoverOpening = showComposer && adoption !== undefined && activeRepair === undefined && canStart;
  const adoptionFirst = keepChecksFirst && !discoverOpening;
  const review = discoverOpening && adoption.next_action === "review_service_imports" ? currentServiceImports(adoption) : undefined;
  const options: AdoptionCardsOptions = {
    hideServiceNotice: discoverOpening || (!keepChecksFirst && canStart && needsServiceChoice(adoption)) || heldService,
    strategyChoiceShown: showComposer && firstRequestStrategyRepository(adoption) !== undefined,
    requestSaved: featureID !== undefined,
    discoverOpening,
    hasUnsavedRequest,
    composerReady: planningDraftReady,
    placement: adoptionFirst ? "above" : "below",
  };
  const entry = discoverOpening ? (
    <ExistingRepositoryOpening key={scope} scope={scope} projectName={projectName}
      adoption={adoption} controller={controller} disabled={disabled} review={review}
      discoverIntent={discoverIntent} onClearDiscoverIntent={onClearDiscoverIntent}
      renderComposer={composer} requestSend={requestSend}
      recoveryOffered={checkRecoveryOffered(workspace)}
      renderReadiness={review === undefined ? undefined : (omitBaseline) =>
        renderAdoptionPanel({ ...options, omitBaseline })} />
  ) : showComposer ? composer() : migration !== undefined && featureID === undefined && hasUnsavedRequest
    ? <UnsentFeatureDraft>{composer()}</UnsentFeatureDraft> : null;
  return { entry, adoptionFirst, adoptionPanel: review === undefined ? renderAdoptionPanel(options) : null };
}

export interface WorkspaceAdoptionCardsProps {
  workspaceAdoption: WorkspaceAdoption | undefined;
  activity?: readonly WorkspaceActivity[];
  testRepair: TestRepair | undefined;
  migration: RepositoryMigration | undefined;
  designing?: readonly ServiceCheckRequest[];
  roles: readonly TeamRoleState[];
  roleAttention: RoleAttentionMap;
  adoption: AdoptionController;
  request: Transport;
  // availability is the page's action availability. The cards disable their
  // controls unless it is available, except the failed baseline preview's,
  // which wait while Highbay reconnects.
  availability: WorkspaceActionAvailability;
  primaryBaselineAction: boolean;
  options?: AdoptionCardsOptions;
  requestActions: RequestActions;
  onStartSavedBrief?: (
    changeID: string,
    commit: string,
    service: AdoptionService | undefined,
    strategy: AdoptionStrategy | undefined,
    progress: SavedBriefProgress,
  ) => void;
  onOpenTerminal: (role: TeamRoleState) => void;
  onNavigate: (address: WorkspaceAddress) => void;
  onRefresh: () => Promise<boolean>;
}

// CheckNotice shows the server's answer to the owner's last Confirm, Stop or
// Restart of a check. Each page places it just before the step it
// offers next. Focus that fell to the page, or to the stage holding the
// notice, moves here once, so the next Tab reaches that step; the browser
// scrolls only to bring the notice into view.
export function CheckNotice({ message, adoption }: { message: string; adoption: AdoptionController }) {
  return (
    <p
      className="workspace-error"
      role="alert"
      tabIndex={-1}
      ref={(node) => {
        const active = document.activeElement;
        if (node !== null && adoption.takeCheckNoticeFocus() &&
            (active === document.body || (active instanceof HTMLElement && active.contains(node)))) {
          node.focus();
        }
      }}
    >
      {message}
    </p>
  );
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
      ? `The ${label} worker ${describeRoleError(role.availability).toLowerCase()}. Open its terminal to inspect.`
      : `${label} worker: ${describeRoleAttention(kind)}.`,
    onOpen: () => onOpenTerminal(role),
  };
}

// RepairDiscardFeedback survives the removal of the action's original card.
function RepairDiscardFeedback({ message, error, onOpenWork }: {
  message: string; error: boolean; onOpenWork: () => void;
}) {
  const notice = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => { notice.current?.focus(); }, [message, error]);
  return <div className="repair-copy repair-discard-notice" ref={notice} tabIndex={-1} role={error ? "alert" : "status"}>
    <p>{message}{error ? null : <> Kept in{" "}
      <WorkspaceLink variant="accent" address={{ kind: "project" }} onNavigate={onOpenWork}>Discarded repairs</WorkspaceLink>.</>}</p>
  </div>;
}

// ReopenedRepairFocus waits for the restored card to mount before focusing it.
function ReopenedRepairFocus({ adoption, repairID, cleanupID }: {
  adoption: AdoptionController; repairID?: string; cleanupID?: string;
}) {
  const focus = adoption.state.repairFocus;
  useLayoutEffect(() => {
    if (focus === undefined || focus.kind === "list") return;
    if ((focus.kind === "repair" ? repairID : cleanupID) !== focus.id) return;
    const card = document.querySelector<HTMLElement>(`[data-checked-review="${focus.kind}-${focus.id}"] h2`);
    adoption.focusRepairTarget(card, focus.kind, focus.id);
  }, [adoption, focus, repairID, cleanupID]);
  return null;
}

// WorkspaceAdoptionCards renders active baseline repair, migrate-first workflow
// and legacy cleanup, and repository readiness summaries whenever relevant.
export function WorkspaceAdoptionCards({
  workspaceAdoption,
  activity,
  testRepair,
  migration,
  designing,
  roles,
  roleAttention,
  adoption,
  request,
  availability,
  primaryBaselineAction,
  options,
  requestActions,
  onStartSavedBrief,
  onOpenTerminal,
  onNavigate,
  onRefresh,
}: WorkspaceAdoptionCardsProps): React.ReactElement | null {
  const disabled = availability !== "available";
  // After the first merge (workspaceAdoption absent), migration.recovery supplies
  // checks strictly for the held migration and never exposes first-use setup or
  // test repair to unrelated Work requests.
  const recoveryOnly = workspaceAdoption === undefined && migration?.recovery !== undefined;
  const established = workspaceAdoption === undefined;
  const checkAdoption = workspaceAdoption ?? migration?.recovery;
  const activeRepair = isActiveTestRepair(testRepair) ? testRepair : undefined;
  const startingCheck = repairStartingBaseline(activeRepair);
  const repairShowsCurrentOutput = startingCheck !== undefined &&
    startingCheck.op_id === checkAdoption?.baseline?.op_id;
  const previous = checkAdoption?.previous_baseline;
  const showEarlierOutput = !options?.inFeatureBrief && previous !== undefined &&
    previous.op_id !== startingCheck?.op_id;
  const discardedNotice = discardedRepairNotice(testRepair);
  const underway = baselineRepairUnderway(activeRepair, checkAdoption) !== undefined;
  const migrationCheckAction = migration === undefined ? undefined : serviceCheckStep(checkAdoption, migration);
  // A check Highbay lost track of is the one repository step on every commit,
  // so its notice takes the place of the readiness panel.
  const unconfirmedCheck = checkAdoption?.unconfirmed_check;
  const confirmation = unconfirmedCheck === undefined ? undefined : adoption.confirmationFor(unconfirmedCheck.op_id);
  const showAdoptionPanel = unconfirmedCheck === undefined && !underway && checkAdoption !== undefined &&
    migration?.state !== "module_changed" &&
    (!recoveryOnly || migration !== undefined) &&
    !isUnblockedNewWorkspace(checkAdoption) &&
    !(migration !== undefined && migrationCheckAction === undefined && hasServiceCheck(checkAdoption)) &&
    !(activeRepair !== undefined && activeRepair.reason.type !== "failed_baseline" &&
      checkoutSetupStep(checkAdoption) === "prepare_dependency_update");
  const migrationCheck = migrationCheckAction !== undefined ? checkAdoption : undefined;
  const showMigrationPanel = migration !== undefined &&
    !(options?.inFeatureBrief && (options.migrationDetailsShown || migration.state === "restart" || migrationCheck !== undefined ||
      migrationOffersImportReview(migration) || (migration.state === "ready" && migration.migration_commit === undefined)));
  // Highbay's inspection of the migration's starting commit, while the
  // checkout is there. The repository card shows that commit, and a
  // migration ready to plan states the inspection's layout reason.
  const repositoryAtStart = migration !== undefined && checkAdoption !== undefined &&
    checkAdoption.repository.commit === migration.starting_commit ? checkAdoption.repository : undefined;
  // The passing check's boundary review of that commit, whose affected files
  // a migration ready to plan opens.
  const boundaryAtStart = repositoryAtStart === undefined ? undefined : currentServiceImports(checkAdoption);
  // A passing restart exposes newly scanned service boundary exceptions and
  // their source links without offering a choice to accept them as kept.
  const standaloneImportReview = migration?.feature_change_id === undefined && migrationOffersImportReview(migration);
  const importReview = standaloneImportReview || migration?.state === "restart" ? currentServiceImports(checkAdoption) : undefined;
  const importReviewEvidence = importReview === undefined ? undefined : (
    <ServiceBoundaryReview review={importReview} continuingRequest={false}
      disabled={disabled} outputOpen={adoption.isOutputOpen(importReview.baseline.op_id)}
      onOpenFiles={adoption.openAffectedFiles} onOpenOutput={adoption.openOutput} />
  );
  // The server's answer to the owner's last Confirm, Stop or Restart stays
  // readable when no panel for that check remains. The saved request page
  // places it before its own next step instead.
  const checkNotice = options?.inFeatureBrief ? null : adoption.checkNotice();
  const repairFeedback = adoption.discardNotice("repair");
  const cleanupFeedback = adoption.discardNotice("cleanup");
  const repairAlert = repairFeedback?.error && repairFeedback.id === activeRepair?.repair_id ? repairFeedback : null;
  const cleanupAlert = cleanupFeedback?.error && showMigrationPanel &&
    cleanupFeedback.id === migration?.cleanup?.cleanup_id && migration?.cleanup?.state !== "discarded" ? cleanupFeedback : null;
  if (checkNotice === null && unconfirmedCheck === undefined && !showAdoptionPanel && activeRepair === undefined &&
      !showMigrationPanel && discardedNotice === undefined && !showEarlierOutput && repairFeedback === null && cleanupFeedback === null) return null;
  const repairAttention = workerAttentionTerminal(roles, roleAttention, "test_repair", "Test repair", onOpenTerminal);
  const evidence = adoption.state.evidence;
  const cleanupAttention = workerAttentionTerminal(roles, roleAttention, "legacy_cleanup", "Legacy cleanup", onOpenTerminal);
  const serviceCheckCommit = checkAdoption?.repository.commit;
  const serviceCheckBrief = serviceCheckRequest(checkAdoption, designing, migration);
  const onRetryServiceCheck = onStartSavedBrief !== undefined && serviceCheckCommit !== undefined &&
    serviceCheckRetryable(checkAdoption, designing, migration)
    ? () => {
      const id = serviceCheckBrief?.change_id ?? migration?.feature_change_id;
      if (id !== undefined) {
        onStartSavedBrief(
          id,
          serviceCheckCommit,
          serviceCheckBrief?.delivery?.service,
          migration !== undefined ? undefined : serviceCheckBrief?.delivery?.strategy,
          "start",
        );
      } else if (migration !== undefined) {
        void adoption.resumeMigration(migration.migration_change_id);
      }
    }
    : undefined;
  const checkedCommit = shortCommit(migrationCheck?.baseline?.commit);
  const diff = adoption.state.diff;
  // While a migration holds the request, its panel presents the running
  // dependency check in Discover, with its Stop.
  const migrationPresentsCheck = showMigrationPanel && migrationCheck !== undefined && !options?.inFeatureBrief;
  const migrationStop = migrationPresentsCheck ? stoppableCheck(migrationCheck) : undefined;
  const migrationStopChange = migrationStop === undefined ? undefined : adoption.checkChangeFor(migrationStop.opID);
  const homeServiceAction = !options?.inFeatureBrief && migration === undefined &&
    (checkAdoption?.next_action === "retry_service_imports" || checkAdoption?.next_action === "retry_design_dependencies")
    ? {
      brief: serviceCheckBrief,
      start: startState(requestActions, serviceCheckBrief?.change_id),
      error: startError(requestActions, serviceCheckBrief?.change_id),
      onRetry: onRetryServiceCheck,
      onNavigate,
    }
    : undefined;
  // On the saved request's page a migration waiting for its baseline offers
  // no control: its card hides while it presents a check of its own. The
  // repository's card holds the step that unblocks it, so that card comes
  // first. Discover keeps the migration first: there its card presents the
  // check in the neighbouring steps, and reordering at each check would move
  // the cards under the reader. Only the migration card changes places, so a
  // reread never remounts the repository's card or drops its focus.
  const migrationFollows = options?.inFeatureBrief === true && migration?.state === "waiting_for_baseline";
  const migrationCard = !showMigrationPanel ? null : (
    <RepositoryMigrationPanel
      migration={migration}
      disabled={disabled}
      pending={adoption.state.cleanup.pending}
      error={cleanupAlert?.message ?? adoption.state.cleanup.error}
      warning={adoption.state.cleanup.warning}
      confirmedKey={adoption.state.confirmedCleanupKey}
      diffProblem={migration.cleanup?.candidate === undefined ? undefined
        : adoption.candidateDiffProblem("cleanup", migration.cleanup.cleanup_id)}
      diffOpen={diff.open && diff.kind === "cleanup" && diff.subjectID === migration.cleanup?.cleanup_id}
      failedBaselineCommit={checkoutSetupStep(checkAdoption) === "fix_tests" ? checkAdoption?.baseline?.commit : undefined}
      serviceCheck={migrationCheck === undefined || migrationCheckAction === undefined
        ? undefined
        : {
          ...adoptionReadinessBadge(migrationCheck),
          action: migrationCheckAction,
          // The notice below says what the dependency or service boundary
          // check runs.
          summary: migrationCheckAction === "check_design_dependencies" || migrationCheckAction === "checking_design_dependencies" ||
            migrationCheckAction === "retry_design_dependencies"
            ? migration.feature_change_id === undefined ? undefined : "Your request stays saved."
            : migration.feature_change_id === undefined ? `Tests passed on commit ${checkedCommit}.`
              : `Tests passed on commit ${checkedCommit}. Your request stays saved.`,
          failure: dependencyCheckFailure(migrationCheck) ?? migrationCheck.import_check_failure?.message,
          notice: designStartNotice(migrationCheck, { migration: true }),
          running: migrationPresentsCheck
            ? selectRunningCheckObservation(migrationCheck.dependency_check?.op_id, activity, migrationCheck.running_check) : undefined,
          start: migration.feature_change_id !== undefined ? startState(requestActions, migration.feature_change_id)
            : adoption.state.migration.pending === "resume" ? "starting" : "ready",
          retryError: startError(requestActions, migration.feature_change_id),
          onRetry: onRetryServiceCheck,
          onStop: migrationStop === undefined ? undefined : () => void adoption.stopCheck(migrationStop),
          stopping: migrationStopChange?.pending === "stop",
          stopError: migrationStopChange?.error ?? null,
        }}
      repository={repositoryAtStart}
      startingCommitShown={showAdoptionPanel && repositoryAtStart !== undefined}
      boundaryReview={boundaryAtStart}
      inFeatureBrief={options?.inFeatureBrief}
      established={established}
      placement={options?.placement}
      attentionTerminal={cleanupAttention}
      migrationActionPending={adoption.state.migration.pending}
      migrationActionError={adoption.state.migration.error}
      onStopMigration={(changeID) => void adoption.stopMigration(changeID)}
      onOpenAffectedFiles={adoption.openAffectedFiles}
      onStartCleanup={(changeID) => void adoption.startLegacyCleanup(changeID)}
      onSkipCleanup={(changeID) => void adoption.skipLegacyCleanup(changeID)}
      onApproveCleanup={(cleanupID, candidateCommit, checkOpID) => void adoption.approveLegacyCleanup(cleanupID, candidateCommit, checkOpID)}
      onDiscardCleanup={(cleanupID) => void adoption.discardLegacyCleanup(cleanupID, migration.cleanup?.reopened_from)}
      onConfirmChange={adoption.setCleanupConfirmed}
      onReviewFiles={(id, opener) => adoption.openReviewFiles("cleanup", id, opener)}
      onRestoreCleanupDiff={(id, commit, check) => void adoption.restoreCandidateDiff("cleanup", id, commit, check)}
      onReadRestoredDiff={(id, commit, check) => adoption.readRestoredDiff("cleanup", id, commit, check)}
      onOpenOutput={adoption.openOutput}
      onOpenStoryReport={(runID) => void adoption.openCleanupStoryReport(runID)}
      onRetryArchitect={(changeID) => void adoption.resumeMigration(changeID)}
      onContinue={(changeID, commit) => void adoption.continueMigration(changeID, commit)}
      onNavigate={onNavigate}
      onRefresh={onRefresh}
    />
  );
  return (
    <>
      {activeRepair === undefined && !showMigrationPanel ? null :
        <ReopenedRepairFocus adoption={adoption} repairID={activeRepair?.repair_id}
          cleanupID={showMigrationPanel ? migration?.cleanup?.cleanup_id : undefined} />}
      {checkNotice === null ? null : <CheckNotice message={checkNotice} adoption={adoption} />}
      {repairFeedback !== null && repairAlert === null
        ? <RepairDiscardFeedback key={repairFeedback.id} message={repairFeedback.message} error={repairFeedback.error}
            onOpenWork={adoption.openDiscardedRepairs} />
        : discardedNotice === undefined ? null : <p className="repair-copy repair-discard-notice">{discardedNotice}</p>}
      {cleanupFeedback === null || cleanupAlert !== null ? null :
        <RepairDiscardFeedback key={cleanupFeedback.id} message={cleanupFeedback.message} error={cleanupFeedback.error}
          onOpenWork={adoption.openDiscardedRepairs} />}
      {activeRepair === undefined ? null : (
        <TestRepairPanel
          repair={activeRepair}
          underway={underway}
          disabled={disabled}
          pending={adoption.state.repair.pending}
          error={repairAlert?.message ?? adoption.state.repair.error}
          warning={adoption.state.repair.warning}
          confirmedKey={adoption.state.confirmedRepairKey}
          diffProblem={activeRepair.candidate === undefined ? undefined
            : adoption.candidateDiffProblem("repair", activeRepair.repair_id)}
          diffOpen={diff.open && diff.kind === "repair" && diff.subjectID === activeRepair.repair_id}
          placement={options?.placement}
          attentionTerminal={repairAttention}
          onResume={(baseCommit) => void adoption.startTestRepair(baseCommit)}
          onApprove={(repairID, candidateCommit, checkOpID) => void adoption.approveTestRepair(repairID, candidateCommit, checkOpID)}
          onDiscard={(repairID) => void adoption.discardTestRepair(repairID, activeRepair.reopened_from)}
          onConfirmChange={adoption.setRepairConfirmed}
          onReviewFiles={(id, opener) => adoption.openReviewFiles("repair", id, opener)}
          onRestoreDiff={(id, commit, check) => void adoption.restoreCandidateDiff("repair", id, commit, check)}
          onReadRestoredDiff={(id, commit, check) => adoption.readRestoredDiff("repair", id, commit, check)}
          onOpenOutput={adoption.openOutput}
          onOpenBaselineOutput={adoption.openBaselineOutput}
          onRefresh={onRefresh}
        />
      )}
      {migrationFollows ? null : migrationCard}
      {unconfirmedCheck === undefined ? null : (
        <UnconfirmedCheckNotice
          key={unconfirmedCheck.op_id}
          check={unconfirmedCheck}
          disabled={disabled}
          confirming={confirmation?.pending === "confirm"}
          error={confirmation?.error ?? null}
          placement={options?.placement}
          namedByStage={options?.inFeatureBrief}
          guideOpen={adoption.isCheckGuideOpen(unconfirmedCheck.op_id)}
          onOpenGuide={() => adoption.openCheckGuide(unconfirmedCheck.op_id)}
          onCloseGuide={adoption.closeEvidence}
          onConfirm={(opID) => void adoption.confirmCheckStopped(opID)}
        />
      )}
      {showAdoptionPanel ? (
        <AdoptionPanel
          adoption={checkAdoption}
          activity={activity}
          disabled={disabled}
          availability={availability}
          startingBaseline={adoption.state.baseline.pending === "start"}
          baselineError={adoption.state.baseline.error}
          baselineWarning={adoption.state.baseline.warning}
          checkControls={{
            changeFor: adoption.checkChangeFor,
            // While a migration holds the request, its panel presents the
            // running dependency check, its Stop and that Stop's refusal.
            onStop: migrationPresentsCheck ? undefined : (check) => void adoption.stopCheck(check),
            onRestart: (check, keepFocus) => void adoption.restartCheck(check, keepFocus),
            onRetryCleanup: (opID) => void adoption.retryBaselineCleanup(opID),
            takeRestartFocus: adoption.takeRestartFocus,
            takeRestartedNoticeFocus: adoption.takeRestartedNoticeFocus,
          }}
          canStartRepair={!recoveryOnly && canStartTestRepair(checkAdoption, testRepair)}
          startingRepair={adoption.state.repair.pending === "start"}
          repairError={adoption.state.repair.error}
          primaryBaselineAction={primaryBaselineAction}
          discoverOpening={!recoveryOnly && options?.discoverOpening}
          composerReady={!recoveryOnly && options?.composerReady}
          migrationHeld={options?.migrationHeld === true || migration !== undefined}
          planActionShown={options?.planActionShown}
          failedPreview={checkAdoption.baseline !== undefined &&
            adoption.state.baselinePreview?.opID === checkAdoption.baseline.op_id
            ? adoption.state.baselinePreview.list : undefined}
          importReviewEvidence={importReviewEvidence}
          omitBaseline={options?.omitBaseline}
          showBoundaryReviewBadge={migration === undefined}
          hideServiceNotice={recoveryOnly || options?.hideServiceNotice}
          strategyChoiceShown={!recoveryOnly && options?.strategyChoiceShown}
          requestSaved={recoveryOnly || options?.requestSaved}
          baselineRunNote={options?.baselineRunNote}
          hasUnsavedRequest={options?.hasUnsavedRequest}
          serviceCheckAction={homeServiceAction}
          outputOpen={checkAdoption.baseline !== undefined && adoption.isOutputOpen(checkAdoption.baseline.op_id)}
          placement={options?.placement}
          inFeatureBrief={options?.inFeatureBrief}
          recoveryOnly={recoveryOnly}
          checkoutNamedByStage={options?.checkoutNamedByStage}
          openRequest={options?.openRequest}
          onRunBaseline={(commit) => void adoption.runBaseline(commit)}
          onRerunBaseline={(opID) => void adoption.rerunBaseline(opID)}
          onStartRepair={recoveryOnly ? undefined : (commit) => void adoption.startTestRepair(commit)}
          onOpenOutput={adoption.openOutput}
          onOpenBaselineOutput={repairShowsCurrentOutput ? undefined : adoption.openBaselineOutput}
          onEnsureFailedPreview={repairShowsCurrentOutput ? undefined : adoption.ensureBaselinePreview}
          onRetryFailedPreview={repairShowsCurrentOutput ? undefined : adoption.retryBaselinePreview}
          onOpenFailedTest={repairShowsCurrentOutput ? undefined : adoption.openBaselineTestFailure}
          onRefresh={adoption.recheckRepositoryFindings}
          renderFindingFiles={(files, title, fallbackFocus) => (
            <RepositoryFindingFiles
              files={files}
              disabled={disabled}
              onOpen={(opening, opener) => adoption.openAffectedFiles({
                kind: "finding", selection: files.selection, title, opening, opener, fallbackFocus,
              })}
            />
          )}
        />
      ) : importReviewEvidence}
      {migrationFollows ? migrationCard : null}
      {showEarlierOutput ? (
        <LinkButton variant="text" disabled={disabled} aria-pressed={adoption.isOutputOpen(previous.op_id)}
          onClick={(event) => adoption.openBaselineOutput(previous.op_id, "Earlier baseline tests failed", event.currentTarget)}>
          View earlier test results
        </LinkButton>
      ) : null}
    </>
  );
}

export interface WorkspaceBriefStageProps {
  draftScope: string;
  brief: SubmittedBrief;
  guideWork?: GuideStageWork;
  designAddress?: WorkspaceAddress;
  workspaceAdoption: WorkspaceAdoption | undefined;
  activity?: readonly WorkspaceActivity[];
  testRepair: TestRepair | undefined;
  migration: RepositoryMigration | undefined;
  team: TeamSnapshot;
  roleAttention: RoleAttentionMap;
  adoption: AdoptionController;
  actionAvailability: WorkspaceActionAvailability;
  requestActions: RequestActions;
  savedServiceChoices: Readonly<Record<string, AdoptionService>>;
  savedStrategyChoices: Readonly<Record<string, AdoptionStrategy>>;
  activeNote: DesignNoteDraft | null;
  sendingNote: boolean;
  onChangeSavedService: (changeID: string, service: AdoptionService) => void;
  onChangeSavedStrategy: (changeID: string, strategy: AdoptionStrategy) => void;
  onStartSavedBrief: (
    changeID: string,
    commit: string,
    service: AdoptionService | undefined,
    strategy: AdoptionStrategy | undefined,
    progress: SavedBriefProgress,
    importCheckOpID?: string,
  ) => void;
  onSendBrief: (changeID: string) => void;
  onContinueDesign: (changeID: string, commit: string) => void;
  onCorrect: (row: CorrectionRow<DiscoverCorrectionTarget>, revision: number, replaces?: BriefCorrection) => boolean | void;
  onDraftNote: (words: string) => void;
  onCancelNote: (action?: "confirm" | "keep") => boolean | void;
  onSendNote: (options?: { attempt?: PendingDesignNoteAttempt; allowUnbacked?: boolean }) => Promise<string | undefined>;
  onDismissNoteAttempt?: (attempt: PendingDesignNoteAttempt) => void;
  onCancelUnbackedNote?: () => void;
  onOpenModels: (opener: HTMLButtonElement) => void;
  onOpenTerminal: (role: TeamRoleState) => void;
  onNavigate: (address: WorkspaceAddress) => void;
  onRefresh: () => Promise<boolean>;
  request: Transport;
}

// WorkspaceBriefStage renders a saved request with its repository readiness,
// baseline repair, migrate-first cleanup, and saved start-parameter controls.
export function WorkspaceBriefStage({
  brief: savedBrief, draftScope, guideWork, designAddress, workspaceAdoption: checkoutAdoption, activity, testRepair, migration, team, roleAttention, adoption,
  actionAvailability, requestActions,
  savedServiceChoices, savedStrategyChoices, activeNote, sendingNote,
  onChangeSavedService, onChangeSavedStrategy,
  onStartSavedBrief, onSendBrief, onContinueDesign,
  onCorrect, onDraftNote, onCancelNote,
  onSendNote, onDismissNoteAttempt, onCancelUnbackedNote, onOpenModels, onOpenTerminal, onNavigate, onRefresh, request,
}: WorkspaceBriefStageProps): React.ReactElement {
  // A request with a design is started again on the design's own page, which
  // shows the checkout's checks and what the new commit changes. This page then
  // keeps only the saved request and the link to that design.
  const startsOnDesign = savedBrief.state === "proposal" && designAddress !== undefined && savedBrief.actions.start;
  const brief = startsOnDesign ? { ...savedBrief, actions: { ...savedBrief.actions, start: false } } : savedBrief;
  const workspaceAdoption = startsOnDesign ? undefined : checkoutAdoption;
  const disabled = actionAvailability !== "available";
  const changeID = brief.change_id;
  const action = requestActions.get(changeID);
  const start = startState(requestActions, changeID);
  const pendingStartProgress = startProgress(requestActions, changeID);
  const migrationForBrief = migration?.feature_change_id === changeID ? migration : undefined;
  const checkAdoption = workspaceAdoption ?? migrationForBrief?.recovery;
  const scopeRecheck = brief.actions.start ? brief.scope_recheck : undefined;
  const postMigrationReady = migrationForBrief?.state === "ready" && migrationForBrief.feature_commit !== undefined;
  const migrationRestart = migrationForBrief?.state === "restart";
  const currentCommit = postMigrationReady ? migrationForBrief.feature_commit
    : scopeRecheck?.commit ?? checkAdoption?.repository.commit ??
      (migrationRestart ? migrationForBrief.checkout_commit : undefined);
  const serviceStep = serviceCheckStep(checkAdoption, migrationForBrief);
  const canStartSaved = brief.actions.start && currentCommit !== undefined;
  const canPlanSaved = brief.actions.plan && currentCommit !== undefined;
  // Continue names the saved commit whose checks passed. A feature behind its
  // migration continues from the migration's card instead.
  const continueCommit = brief.actions.notice !== "continue" ? undefined : brief.delivery?.commit;
  const offersImportReview = scopeRecheck !== undefined ? false : migrationForBrief === undefined
    ? checkAdoption?.next_action === "review_service_imports"
    : migrationOffersImportReview(migrationForBrief);
  const review = canStartSaved && offersImportReview ? currentServiceImports(checkAdoption) : undefined;
  // A rerun on the accepted commit keeps the saved service, including when the
  // owner retries a review decision after losing the response. A planning-only
  // notice has not started design yet, so it keeps both boundary choices.
  const sameCommitMigrationReview = migrationForBrief?.state === "review_service_imports" &&
    review !== undefined && brief.delivery?.commit === review.baseline.commit;
  const continuingReview = migrationForBrief === undefined && review !== undefined &&
    brief.delivery?.state === "sent" && !brief.delivery.planning && brief.delivery.commit === review.baseline.commit;
  const savedScope = continuingReview || sameCommitMigrationReview || (serviceStep !== undefined &&
    (brief.delivery?.commit === currentCommit || migrationForBrief !== undefined)) ? brief.delivery : undefined;
  const strategyRepository = scopeRecheck === undefined && savedScope === undefined && !postMigrationReady && !migrationRestart && canStartSaved &&
    needsAdoptionStrategy(checkAdoption) ? checkAdoption?.repository : undefined;
  // A request whose design was sent back can start here, but keeps no choice to migrate first.
  const chosenSavedStrategy = brief.state === "proposal" ? "adopt_with_request"
    : savedStrategyChoices[changeID] ?? brief.delivery?.strategy;
  const resolvedSavedStrategy = scopeRecheck !== undefined ? undefined
    : strategyRepository !== undefined ? resolveStrategySelection(chosenSavedStrategy)
    : migrationForBrief === undefined ? savedScope?.strategy : undefined;
  const startsSeparateMigration = resolvedSavedStrategy === "migrate_first";
  const plainGo = checkAdoption?.repository.class === "go";
  const recheckChoose = scopeRecheck?.service.type === "choose" ? scopeRecheck.service.value : undefined;
  const showSavedService = scopeRecheck !== undefined
    ? recheckChoose !== undefined
    : savedScope === undefined && !postMigrationReady && (canStartSaved || canPlanSaved) && checkAdoption !== undefined &&
      needsServiceChoice(checkAdoption);
  const servicePackages = recheckChoose !== undefined ? recheckChoose.main_packages : checkAdoption?.repository.main_packages ?? [];
  const chosenSavedService = recheckChoose !== undefined
    ? savedServiceChoices[changeID]
    : savedServiceChoices[changeID] ?? brief.delivery?.service;
  const serviceStillAvailable = chosenSavedService?.type === "new_service" ||
    chosenSavedService?.type === "existing" && servicePackages.includes(chosenSavedService.value.package_dir);
  const staleSavedBrief = scopeRecheck === undefined && !postMigrationReady && brief.delivery !== undefined && currentCommit !== undefined &&
    brief.delivery.commit !== currentCommit;
  const needNewService = recheckChoose !== undefined
    ? recheckChoose.main_packages.length > 0 && !serviceStillAvailable
    : staleSavedBrief && showSavedService && servicePackages.length > 0 && !serviceStillAvailable;
  const resolvedSavedService = scopeRecheck !== undefined
    ? scopeRecheck.service.type === "keep" ? brief.delivery?.service
      : scopeRecheck.service.type === "omit" ? undefined
      : recheckChoose !== undefined && recheckChoose.main_packages.length === 0
        ? { type: "new_service" as const, value: {} }
        : serviceStillAvailable ? chosenSavedService : undefined
    : showSavedService && checkAdoption !== undefined
      ? resolveServiceSelection(checkAdoption.repository.main_packages, chosenSavedService)
      : savedScope?.service;
  const canSummarizeOptions = scopeRecheck === undefined && staleSavedBrief && canStartSaved && (strategyRepository !== undefined || showSavedService);
  const serviceSummary = showSavedService && resolvedSavedService !== undefined
    ? resolvedSavedService.type === "new_service" ? "Add a new Goa service" : `Adopt ${resolvedSavedService.value.package_dir === "." ? "the module root" : resolvedSavedService.value.package_dir}`
    : undefined;
  const strategySummary = strategyRepository === undefined ? undefined : startsSeparateMigration
    ? plainGo ? "Review a Goa design first" : "Review migration first"
    : plainGo ? "Include a Goa design with this request" : "Include the layout move with this request";
  const originalProof = testRepair?.candidate?.original_test_proof;
  const activeRepair = isActiveTestRepair(testRepair) ? testRepair : undefined;
  // A request that waits only on a check of its own commit is simply saved:
  // the check's card owns the state, and the request names the commit.
  const waitsOnCheck = designAddress === undefined && migrationForBrief === undefined && activeRepair === undefined &&
    brief.delivery?.state !== "saved" &&
    requestWaitsOnCheck(checkAdoption, brief.delivery?.commit);
  // The server advances only the requests saved on the checked-out commit,
  // so a check of another commit leaves this request where it was saved.
  const openRequest: OpenRequestCheck | undefined = waitsOnCheck ? "waits" : staleSavedBrief ? "other_commit" : undefined;
  const delivery = brief.delivery;
  // A current-commit plan explains that testing alone doesn't start design even
  // when Start is also offered on the same screen; offering nothing gates
  // only the queued pass promise (where Start is absent because design is queued).
  const currentCommitDelivery = migrationForBrief === undefined && delivery !== undefined &&
    currentCommit !== undefined && delivery.commit === currentCommit ? delivery : undefined;
  const baselineRunNote = currentCommitDelivery === undefined ? undefined
    : currentCommitDelivery.planning === true && currentCommitDelivery.state !== "saved"
      ? canStartSaved
        ? "Runs your tests locally without starting design."
        : "Runs your tests locally. Once checks pass, you choose when to start design."
      : !brief.actions.start && !brief.actions.plan && brief.actions.notice === "none" &&
          currentCommitDelivery.state === "queued"
        ? "Runs your tests locally. If tests pass, Highbay runs any remaining repository checks before sending your saved request to the Architect."
        : undefined;
  const showAdoptionPanel = checkAdoption !== undefined && !isUnblockedNewWorkspace(checkAdoption);
  const checkNotice = adoption.checkNotice();
  const adoptionPanel = !showAdoptionPanel && activeRepair === undefined && migrationForBrief === undefined
    ? undefined
    : (checkoutNamedByStage: boolean) => (
      <WorkspaceAdoptionCards
        workspaceAdoption={workspaceAdoption}
        activity={activity}
        testRepair={testRepair}
        migration={migrationForBrief}
        roles={team.roles}
        roleAttention={roleAttention}
        adoption={adoption}
        request={request}
        availability={actionAvailability}
        primaryBaselineAction={!canStartSaved}
        requestActions={requestActions}
        options={{
          hideServiceNotice: showSavedService || (brief.delivery?.service !== undefined &&
            (checkAdoption?.repository.commit === undefined ||
              brief.delivery.commit === checkAdoption.repository.commit)),
          strategyChoiceShown: strategyRepository !== undefined && !canSummarizeOptions,
          requestSaved: true,
          baselineRunNote,
          migrationHeld: migrationForBrief !== undefined || (scopeRecheck === undefined && brief.delivery?.strategy === "migrate_first"),
          planActionShown: canPlanSaved,
          inFeatureBrief: true,
          checkoutNamedByStage,
          openRequest,
          migrationDetailsShown: canStartSaved && postMigrationReady && migrationForBrief.migration_commit !== undefined,
          placement: canStartSaved && !(migrationRestart && currentServiceImports(checkAdoption) !== undefined) ? "below" : "above",
        }}
        onOpenTerminal={onOpenTerminal}
        onNavigate={onNavigate}
        onRefresh={onRefresh}
      />
    );

  const missedPlanRetry = team.chorus_status !== "unavailable" && !staleSavedBrief &&
    checkoutSetupStep(checkAdoption) !== "fix_tests" &&
    ((canStartSaved && hasMissedPlanNotice(brief.delivery, brief.actions, currentCommit)) ||
      (brief.delivery?.planning === true && action?.step === "notify" && action.pending));

  return (
    <BriefView
      draftScope={draftScope}
      key={changeID}
      brief={brief}
      guideWork={guideWork}
      designAddress={designAddress}
      onNavigate={onNavigate}
      adoption={checkAdoption}
      scopeRecheck={scopeRecheck}
      testRepair={testRepair}
      migration={migrationForBrief}
      adoptionPanel={adoptionPanel}
      checkNotice={checkNotice === null ? undefined : <CheckNotice message={checkNotice} adoption={adoption} />}
      waitsOnCheck={waitsOnCheck}
      onOpenStartingOutput={adoption.openBaselineOutput}
      originalRepairEvidence={testRepair !== undefined && originalProof !== undefined && originalProofDiverged(originalProof) ? (
        <RepairCheckCard heading="Original tests against the fix" kind="original" check={originalProof} commit={testRepair.base_commit}
          outputButtonLabel="View original test output" outputTitle="Original test output"
          disabled={disabled} onOpenOutput={adoption.openOutput} />
      ) : undefined}
      importReview={review === undefined ? undefined : (
        <ServiceBoundaryReview review={review}
          disabled={disabled || start === "held" || needNewService || (start === "starting" && pendingStartProgress === "plan")}
          starting={start === "starting" && pendingStartProgress !== "plan"}
          continuingRequest={continuingReview} omitHeading leadInspect={!missedPlanRetry}
          outputOpen={adoption.isOutputOpen(review.baseline.op_id)} onOpenFiles={adoption.openAffectedFiles}
          onOpenOutput={adoption.openOutput}
          onChoose={(strategy) => onStartSavedBrief(
            changeID, review.baseline.commit, resolvedSavedService, strategy, "start", review.baseline.op_id,
          )} />
      )}
      importExceptionCount={review?.findings.total}
      startChoiceRequired={needNewService}
      savedStartSummary={canSummarizeOptions && !needNewService ? [strategySummary, serviceSummary].filter(Boolean).join(" · ") : undefined}
      savedStrategySelector={strategyRepository === undefined ? undefined : brief.state === "proposal" ? (
        <p>{includedStrategyEffect(strategyRepository.class)}</p>
      ) : (
        <StrategyChoiceSection
          repository={strategyRepository}
          value={chosenSavedStrategy}
          disabled={disabled || start === "starting"}
          showRepositoryReason={!canSummarizeOptions}
          embedded
          onChange={(strategy) => onChangeSavedStrategy(changeID, strategy)}
        />
      )}
      savedServiceSelector={showSavedService ? (
        <ServiceChoiceSection
          mainPackages={servicePackages}
          value={chosenSavedService}
          disabled={disabled || start === "starting"}
          omitHeading={!staleSavedBrief && recheckChoose === undefined}
          requireSelection={needNewService}
          embedded
          onChange={(service) => onChangeSavedService(changeID, service)}
        />
      ) : undefined}
      team={team}
      actionAvailability={actionAvailability}
      sending={action?.step === "notify" && action.pending}
      actionStep={action?.step}
      actionError={action?.error ?? null}
      start={start}
      startProgress={pendingStartProgress}
      startsSeparateMigration={startsSeparateMigration}
      startSavedLabel={!canStartSaved && canPlanSaved ? "Plan change"
        : scopeRecheck !== undefined ? "Start designing"
        : serviceStep === "retry_design_dependencies" ? "Retry dependency check"
        : savedScope !== undefined && serviceStep === "retry_service_imports"
        ? "Retry boundary check"
        : migrationForBrief !== undefined && serviceStep === "prepare_service_imports"
          ? "Check service boundaries"
          : migrationRestart
            ? "Restart migration"
            : (!postMigrationReady && migrationForBrief !== undefined) || startsSeparateMigration
              ? plainGo ? "Start Goa design" : "Start migration"
              : "Start designing"}
      activeNote={activeNote}
      sendingNote={sendingNote}
      onSend={continueCommit !== undefined
        ? () => onContinueDesign(changeID, continueCommit)
        : () => onSendBrief(changeID)}
      onStartSaved={currentCommit !== undefined && ((canStartSaved && !offersImportReview) || (!canStartSaved && canPlanSaved))
        ? () => {
          if (!needNewService) {
            const progress: SavedBriefProgress = canStartSaved ? "start" : "plan";
            const planStrategy = offersImportReview ? undefined
              : needsAdoptionStrategy(checkAdoption) ? "adopt_with_request" : undefined;
            onStartSavedBrief(
              changeID,
              currentCommit,
              resolvedSavedService,
              progress === "start" ? resolvedSavedStrategy : planStrategy,
              progress,
            );
          }
        }
        : undefined}
      onPlanSaved={canPlanSaved && !startsSeparateMigration && currentCommit !== undefined
        ? () => {
          if (!needNewService) {
            const planStrategy = offersImportReview ? undefined
              : needsAdoptionStrategy(checkAdoption) ? "adopt_with_request" : undefined;
            onStartSavedBrief(
              changeID,
              currentCommit,
              resolvedSavedService,
              planStrategy,
              "plan",
            );
          }
        }
        : undefined}
      onOpenModels={onOpenModels}
      onCorrect={onCorrect}
      onWithdrawCorrection={async (correctionID, revision) => {
        const result = await request("withdraw_brief_correction", {
          change_id: changeID, correction_id: correctionID, outcomes_revision: revision,
        });
        if (result.ok || result.status === 409) await onRefresh();
        return result.ok ? null : result.message;
      }}
      onDraftNote={onDraftNote}
      onCancelNote={onCancelNote}
      onSendNote={onSendNote}
      onDismissNoteAttempt={onDismissNoteAttempt}
      onCancelUnbackedNote={onCancelUnbackedNote}
      onRefresh={onRefresh}
    />
  );
}

export { WorkspaceProposalCommitStart, type WorkspaceProposalCommitStartProps } from "./workspace-proposal-commit-start";
