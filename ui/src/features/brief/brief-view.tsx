// A submitted request stays readable alongside the outcomes ready for its owner to review.
import React, { useEffect, useId, useLayoutEffect, useRef, useState } from "react";
import {
  Badge, Button, EarlierCorrectionDrafts, Icon, Ledger, LedgerRow, LinkButton, ModalDialog, RowRequest, RowRequestLegend,
  StageLead, StageRail, WorkspaceLink, WorkspaceStage, WorkspaceWriteButton, useFocusOnRemoval,
} from "../../ui";
import type { WorkspaceAddress } from "../../domain/journey";
import { formatBytes } from "../../domain/attachments";
import {
  adoptionReadinessBadge, checkoutSetupStep, currentBaselineRecovery, currentServiceImports, dependencyCheckFailure, hasMissedPlanNotice, hasServiceCheck, isUnblockedNewWorkspace,
  migrationBaselineHold, needsServiceChoice, repositorySetupHeading, runningCheckFor, shortCommit,
  type OpenCheckOutput, type SavedBriefProgress, type StartState,
} from "../../domain/adoption";
import { designStartNotice } from "../../domain/start-notice";
import { runningCheckWaitLabel } from "../../domain/check-progress";
import { migrationHeadingForBrief } from "../../domain/migration";
import {
  baselineRepairUnderway, earlierStartingBaselineForRequest, isActiveTestRepair, repairHeadingForBrief, repairStartingBaseline,
  settledRepairForRequest,
} from "../../domain/test-repair";
import { agentIsRunning } from "../../domain/launch-choices";
import { canStartRoleSession, formatShortDateTime } from "../../domain/roles";
import type {
  BriefCorrection, BriefSourceRead, RepositoryMigration, SavedScopeRecheck, SubmittedBrief, TeamSnapshot, TestRepair, WorkspaceAdoption,
} from "../../types";
import type { DesignNoteDraft, WorkspaceActionAvailability } from "../../workspace-route";
import type { GuideStageWork } from "../../workspace-stage-activity";
import { rowCorrection, type CorrectionRow, type CorrectionVersion, type DiscoverCorrectionTarget } from "../../domain/corrections";
import { designNoteSaveNotice, type DiscardPendingDesignNoteAttempt, type PendingDesignNoteAttempt } from "../../domain/design-note-storage";
import { ArchitectWork } from "./architect-work";
import { BriefCorrectionReceipt, briefCorrectionReceiptID, briefWordingExcerpt, isLongBriefWording, useBriefSwitchSlot } from "./brief-feedback";
import { BriefStartActions, MissedPlanRetryCard } from "./brief-start-actions";

const scrollKeys = new Set(["ArrowDown", "ArrowUp", "PageDown", "PageUp", "Home", "End", " "]);

// StageHeading is the request page's heading. namesRequest says it names the
// saved request itself, so the request's own section leaves out that name.
interface StageHeading {
  text: string | undefined;
  namesRequest: boolean;
}

interface BriefViewProps {
  brief: SubmittedBrief;
  draftScope: string;
  guideWork?: GuideStageWork;
  designAddress?: WorkspaceAddress;
  onNavigate?: (address: WorkspaceAddress) => void;
  adoption?: WorkspaceAdoption;
  // scopeRecheck is present when a request saved or planned before the first
  // merge is opened after that merge and can start directly on the established
  // checkout without repository setup checks or a migration strategy.
  scopeRecheck?: SavedScopeRecheck;
  testRepair?: TestRepair;
  migration?: RepositoryMigration;
  // adoptionPanel renders the repository's cards for this request: its
  // checks, repair and migration. checkoutNamed says the page heading names
  // the checked-out commit's setup state, so the cards needn't repeat it.
  adoptionPanel?: (checkoutNamed: boolean) => React.ReactNode;
  // checkNotice is the server's answer to the owner's last Confirm, Stop or
  // Restart of a repository check, if any. It comes before the first control
  // of the step the page offers next: first in the saved request's start,
  // after the request's status, or else before the check's panel.
  checkNotice?: React.ReactNode;
  // waitsOnCheck: the request waits only on a repository check of its own
  // commit, whose card in adoptionPanel owns that state. The page then says
  // only that the request is saved.
  waitsOnCheck: boolean;
  onOpenStartingOutput: OpenCheckOutput;
  originalRepairEvidence?: React.ReactNode;
  importReview?: React.ReactNode;
  importExceptionCount?: number;
  savedStrategySelector?: React.ReactNode;
  savedServiceSelector?: React.ReactNode;
  savedStartSummary?: string;
  startChoiceRequired?: boolean;
  team: TeamSnapshot | null;
  actionAvailability: WorkspaceActionAvailability;
  sending: boolean;
  actionStep?: "start" | "notify";
  // actionError is the error the owner's last Start or Architect notice for
  // this request left. The page shows it once, whatever the reread page still
  // offers. A Continue refused because the page no longer matched leaves
  // none: the reread page shows the current step.
  actionError: string | null;
  start: StartState;
  startProgress?: SavedBriefProgress;
  startSavedLabel?: string;
  startsSeparateMigration?: boolean;
  activeNote: DesignNoteDraft | null;
  sendingNote: boolean;
  onSend: () => void;
  onStartSaved?: () => void;
  onPlanSaved?: () => void;
  onOpenModels: (opener: HTMLButtonElement) => void;
  onCorrect: (row: CorrectionRow<DiscoverCorrectionTarget>, revision: number, replaces?: BriefCorrection) => boolean | void;
  onWithdrawCorrection: (correctionID: string, revision: number) => Promise<string | null>;
  onDraftNote: (words: string) => void;
  onCancelNote: (action?: "confirm" | "keep") => boolean | void;
  onSendNote: (options?: { attempt?: PendingDesignNoteAttempt; allowUnbacked?: boolean }) => Promise<string | undefined>;
  onDismissNoteAttempt?: DiscardPendingDesignNoteAttempt;
  onCancelUnbackedNote?: () => void;
  onRefresh?: () => void;
}

// BriefView shows repository adoption/baseline state while first-use setup holds
// a saved request, and live Architect startup and design progress once the real wake occurs.
export function BriefView({
  brief,
  draftScope,
  guideWork,
  designAddress,
  onNavigate,
  adoption,
  scopeRecheck,
  testRepair,
  migration,
  adoptionPanel,
  checkNotice,
  waitsOnCheck,
  onOpenStartingOutput,
  originalRepairEvidence,
  importReview,
  importExceptionCount,
  savedStrategySelector,
  savedServiceSelector,
  savedStartSummary,
  startChoiceRequired = false,
  team,
  actionAvailability,
  sending,
  actionStep,
  actionError,
  start,
  startProgress,
  startSavedLabel = "Start designing",
  startsSeparateMigration = false,
  activeNote,
  sendingNote,
  onSend,
  onStartSaved,
  onPlanSaved,
  onOpenModels,
  onCorrect,
  onWithdrawCorrection,
  onDraftNote,
  onCancelNote,
  onSendNote,
  onDismissNoteAttempt,
  onCancelUnbackedNote,
  onRefresh,
}: BriefViewProps) {
  const disabled = actionAvailability !== "available";
  const direction = brief.outcomes?.direction;
  const revision = brief.outcomes?.revision;
  const version: CorrectionVersion | undefined = revision === undefined ? undefined : { kind: "discover", revision };
  const hasArchitectProgress = brief.architect_read_at !== undefined || direction !== undefined;
  const hasDesign = designAddress !== undefined;
  const recheckPlan = !hasDesign && brief.state === "recheck";
  const [replacing, setReplacing] = useState<BriefCorrection>();
  // replaceOpener is the Replace correction button that started the choice in
  // replacing, so Cancel replacement can return focus to it.
  const replaceOpener = useRef<HTMLButtonElement | null>(null);
  const [withdrawing, setWithdrawing] = useState(false);
  const [withdrawalError, setWithdrawalError] = useState<string | null>(null);
  const correctionFocus = useRef<AbortController | null>(null);
  const [savedCorrectionFocus, setSavedCorrectionFocus] = useState<{ id: string; intent: AbortController }>();

  useLayoutEffect(() => () => correctionFocus.current?.abort(), []);
  useLayoutEffect(() => {
    if (savedCorrectionFocus === undefined || savedCorrectionFocus.intent.signal.aborted) return;
    const receipt = document.getElementById(briefCorrectionReceiptID(savedCorrectionFocus.id));
    if (receipt === null) return;
    savedCorrectionFocus.intent.abort();
    setSavedCorrectionFocus(undefined);
    receipt.focus({ preventScroll: true });
    receipt.scrollIntoView({ block: "center", inline: "nearest" });
  }, [brief.feedback, savedCorrectionFocus]);

  const canCorrect = !hasDesign && !disabled && !sendingNote && !withdrawing;
  const pendingByRow = new Map<number, BriefCorrection[]>();
  const earlierFeedback: BriefCorrection[] = [];
  for (const correction of brief.feedback?.corrections ?? []) {
    const disposition = correction.disposition;
    if (disposition.type === "pending" && direction !== undefined) {
      const target = disposition.value.subject.target;
      const row = target.type === "scope" ? 0 : target.value.number;
      if (row <= direction.outcomes.length) {
        const receipts = pendingByRow.get(row);
        if (receipts === undefined) pendingByRow.set(row, [correction]);
        else receipts.push(correction);
        continue;
      }
    }
    earlierFeedback.push(correction);
  }
  // offersRequest owns when a scope (row 0) or outcome row shows the request
  // icon: before a design exists, while no saved request is being moved, and
  // only where the row's own saved request is not already shown.
  const offersRequest = (row: number) => !hasDesign && replacing === undefined && !pendingByRow.has(row);
  const requestLeads = direction === undefined && !hasDesign;
  const checkoutStep = checkoutSetupStep(adoption);
  const blockedByTests = !hasDesign && checkoutStep === "fix_tests";
  const repositoryHeading = hasDesign ? undefined : repositorySetupHeading(adoption);
  const incompleteCheck = !hasDesign && adoption?.next_action === "run_baseline" ? currentBaselineRecovery(adoption) : undefined;
  const activeRepair = !hasDesign && isActiveTestRepair(testRepair) ? testRepair : undefined;
  const delivery = brief.delivery;
  const heldByMigration = migration !== undefined && migration.feature_change_id === brief.change_id;
  const postMigrationReady = heldByMigration && migration.state === "ready" && migration.feature_commit !== undefined;
  const landedMigrationReady = postMigrationReady && migration.migration_commit !== undefined;
  const migrationRestart = heldByMigration && migration.state === "restart";
  const restartImports = migrationRestart ? currentServiceImports(adoption) : undefined;
  const findingsBeforeRestart = migrationRestart && restartImports !== undefined;
  const migrationCheckoutChanged = heldByMigration &&
    (migration.state === "checkout_changed" || migration.state === "original_folder_required" || migration.state === "module_changed");
  const heldImportReview = heldByMigration && importReview !== undefined;
  const adoptionPending = (adoption !== undefined && !isUnblockedNewWorkspace(adoption)) || isActiveTestRepair(testRepair);
  const currentCommit = postMigrationReady ? migration.feature_commit
    : scopeRecheck?.commit ?? adoption?.repository.commit ??
      (migrationRestart ? migration.checkout_commit : undefined);
  const [editingStartCommit, setEditingStartCommit] = useState<string>();
  const startOptions = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    if (editingStartCommit !== undefined && editingStartCommit === currentCommit) startOptions.current?.focus();
  }, [editingStartCommit, currentCommit]);
  const currentCommitShort = shortCommit(currentCommit);
  const staleDelivery = scopeRecheck === undefined && !postMigrationReady && delivery !== undefined && currentCommit !== undefined && delivery.commit !== currentCommit;
  const canStartSaved = brief.actions.start && currentCommit !== undefined &&
    (onStartSaved !== undefined || importReview !== undefined);
  const planHandler = onPlanSaved ?? (brief.actions.start ? undefined : onStartSaved);
  const canPlanSaved = brief.actions.plan && currentCommit !== undefined && planHandler !== undefined;
  const moveRequestAfterStart = staleDelivery && canStartSaved && (savedStartSummary !== undefined || startChoiceRequired);
  const check = hasServiceCheck(adoption, heldByMigration ? migration : undefined) ? adoption : undefined;
  const dependencyFailure = dependencyCheckFailure(check);
  const noticeID = useId();
  // When a reread removes the Start, Plan change, Refresh or Send button that
  // held focus, focus moves to the page heading without scrolling, so keyboard
  // users keep their place on the page.
  const headingRef = useRef<HTMLHeadingElement>(null);
  const recoverFocus = useFocusOnRemoval(headingRef);
  const migrationIntent = check === undefined && scopeRecheck === undefined &&
    ((!postMigrationReady && heldByMigration) || startsSeparateMigration);
  // The owner's stop holds the request until its restart, which the check's
  // panel names once, with its commit. The request says only that it is saved
  // and leaves out the start notice, which would repeat the panel.
  const stopHeld = !hasDesign && (checkoutStep === "restart_check" || adoption?.baseline?.state === "stopping" ||
    adoption?.dependency_check?.state === "stopping");
  const notice = postMigrationReady || scopeRecheck !== undefined || stopHeld
    ? undefined
    : designStartNotice(adoption, {
      migration: migrationIntent,
      commit: staleDelivery ? currentCommitShort : undefined,
    });
  // adoptionLeads reports that the repository's adoption work leads this
  // request's page: a check, a repair, a migration or a repository step holds
  // the request, or the request has not reached the Architect in this
  // repository, including a first notice that waits for Retry. The
  // repository card then shows beside the request, the Architect's stopped
  // and Start states wait, and Retry stays offered while the Architect runs.
  // It does not say the checks are still running: the status line claims
  // that only where no Continue or Retry block states the next step.
  const adoptionLeads = (adoptionPending || heldByMigration) && (
    check !== undefined ||
    canStartSaved ||
    canPlanSaved ||
    heldByMigration ||
    repositoryHeading !== undefined ||
    activeRepair !== undefined ||
    (!hasArchitectProgress && (
      delivery === undefined ||
      delivery.state === "saved" ||
      delivery.state === "queued" ||
      delivery.state === "retry" ||
      staleDelivery
    ))
  );
  const architect = team?.roles.find((role) => role.role === "guide");
  const offline = team?.chorus_status === "unavailable";
  const running = agentIsRunning(architect);
  const sent = delivery?.state === "sent" && !staleDelivery;
  const retryMigrationNotice = brief.actions.notice === "retry" && delivery?.strategy === "migrate_first";
  // The saved delivery distinguishes an interrupted first notice from the tests-passed notice.
  const retryingDelivery = delivery?.state === "retry";
  const retryCheckNotice = brief.actions.notice === "retry" && delivery !== undefined && !retryMigrationNotice && !retryingDelivery;
  const checkingRequest = !heldByMigration && adoption !== undefined && delivery !== undefined && delivery.commit === adoption.repository.commit &&
    (adoption.next_action === "wait_for_baseline" || adoption.next_action === "checking_design_dependencies" ||
      adoption.next_action === "checking_service_imports");
  const architectStopped = !hasArchitectProgress && !hasDesign && !adoptionLeads && !staleDelivery &&
    architect?.availability === "stopped" &&
    (architect.agent_state.type === "recovery" || architect.agent_state.type === "idle" && architect.agent_state.value.session === "stopped" || sent);
  const architectNeedsStart = !retryCheckNotice && (brief.architect_read_at !== undefined || recheckPlan) && !hasDesign && !adoptionLeads && sent &&
    architect !== undefined && canStartRoleSession(architect);
  const showManualRetry = brief.actions.notice === "retry" &&
    (retryMigrationNotice || retryCheckNotice || retryingDelivery || (!architectStopped && (adoptionLeads || !running)));
  // Continue sends the notice the request's checks left due while the
  // checkout was on another commit; the server sends nothing else. A feature
  // behind its migration continues from the migration's card, which owns
  // that action on every page.
  const continueNotice = brief.actions.notice === "continue" && !heldByMigration;
  const showSend = showManualRetry || continueNotice || (sending && !running && !architectStopped);
  // The request's one action result shows in the block that offers its
  // action, or in the stage on its own once the reread page offers neither.
  const startBlock = canStartSaved && currentCommitShort !== undefined;
  const planBlock = canPlanSaved && !canStartSaved && currentCommitShort !== undefined;
  const startWithPlan = startBlock && canPlanSaved && !startsSeparateMigration;
  const missedPlanRetry = !offline && !staleDelivery && !blockedByTests &&
    ((startBlock && hasMissedPlanNotice(delivery, brief.actions, currentCommit)) ||
      (delivery?.planning === true && sending));
  const standaloneSend = showSend && !missedPlanRetry;
  const startRunsChecks = notice !== undefined &&
    !(adoption?.next_action === "wait_for_baseline" && adoption.repository.class === "go");
  const starting = start === "starting";
  const startingStart = starting && startProgress !== "plan";
  const startButton = (
    <WorkspaceWriteButton key="start" ref={missedPlanRetry ? undefined : recoverFocus}
      variant={missedPlanRetry ? "secondary" : "primary"} availability={actionAvailability}
      disabled={start === "held" || startChoiceRequired || (starting && !startingStart) || sending}
      busy={startingStart} busyLabel={migrationRestart ? "Restarting…" : "Starting…"}
      onClick={onStartSaved} aria-describedby={notice === undefined ? undefined : noticeID}
    >
      {startSavedLabel}
    </WorkspaceWriteButton>
  );
  const actionResult = actionError === null ? null : <p className="workspace-error" role="alert">{actionError}</p>;
  const sendLabel = continueNotice ? "Ask for a design"
    : retryMigrationNotice ? "Retry migration notice"
    : retryCheckNotice ? "Retry test result notice" : retryingDelivery ? "Retry request delivery" : "Send to Architect";
  const underway = !hasDesign && adoptionLeads
    ? baselineRepairUnderway(testRepair, adoption) : undefined;
  const settledRepair = !hasDesign && adoptionLeads
    ? settledRepairForRequest(testRepair, currentCommit, delivery?.commit) : undefined;
  const mergedRepairReady = settledRepair?.state === "merged" && staleDelivery && canStartSaved && !postMigrationReady &&
    !migrationRestart && !heldByMigration && importReview === undefined &&
    (check === undefined || check.next_action === "prepare_service_imports" || check.next_action === "check_design_dependencies");
  // The current setup owns the heading while it holds this request. A finished
  // repair remains historical evidence even when a new check fails. A check
  // that waits for the owner's confirmation holds every request, migrations
  // included, so its step names the request first.
  const confirmHeld = !hasDesign && adoption?.next_action === "confirm_check_stopped";
  const migrationBaselineHeading = heldByMigration && migration.state === "waiting_for_baseline"
    ? migrationBaselineHold(adoption) : undefined;
  const setupStage: StageHeading | undefined = confirmHeld
    ? repositoryHeading === undefined ? undefined : { text: repositoryHeading, namesRequest: false }
    : waitsOnCheck ? { text: "Your request is saved", namesRequest: true }
    : underway !== undefined
      ? { text: runningCheckWaitLabel("repair", underway.running_check) ?? "Highbay is fixing the failing tests", namesRequest: false }
    : check !== undefined && !mergedRepairReady
      ? { text: runningCheckWaitLabel("dependencies", runningCheckFor(check, check.dependency_check?.op_id)) ?? adoptionReadinessBadge(check).label, namesRequest: false }
    : heldByMigration && (activeRepair === undefined || migration.state !== "waiting_for_baseline")
      ? migrationBaselineHeading !== undefined
        ? { text: migrationBaselineHeading, namesRequest: false }
        : { text: migrationHeadingForBrief(migration, brief.actions, blockedByTests), namesRequest: false }
      : activeRepair !== undefined ? { text: repairHeadingForBrief(activeRepair), namesRequest: false }
        : canStartSaved || repositoryHeading === undefined ? undefined : { text: repositoryHeading, namesRequest: false };
  const setupHeading = setupStage?.text;
  const headingNamesCheckout = setupHeading !== undefined && setupHeading === repositoryHeading;
  const repairResult = settledRepair?.state === "merged" ? settledRepair.reason.type === "dependency_floor"
    ? "Dependency update merged" : "Fix merged"
    : settledRepair?.state === "discarded" ? settledRepair.reason.type === "dependency_floor"
      ? "Dependency update discarded" : "Test repair discarded"
      : undefined;
  const repairLeads = setupHeading === undefined && requestLeads && !hasArchitectProgress &&
    repairResult !== undefined && !(settledRepair?.state === "merged" && canStartSaved);
  // A saved request whose start asks the owner to choose (the boundary
  // review, the strategy or the service) moves to the side, below the choice
  // on narrow screens, so the choice leads at every width. Repair views keep
  // their order.
  const savedDecision = canStartSaved && !blockedByTests && underway === undefined && !repairLeads &&
    (importReview !== undefined || savedStrategySelector !== undefined || savedServiceSelector !== undefined);
  const requestInLead = (requestLeads || (hasDesign && direction === undefined && setupHeading === undefined && !adoptionLeads)) && !savedDecision;
  const earlierStartingCheck = hasDesign ? undefined
    : earlierStartingBaselineForRequest(testRepair, delivery?.commit, adoption?.baseline);
  const previousBaseline = hasDesign ? undefined : adoption?.previous_baseline;
  const showEarlierBaseline = previousBaseline !== undefined &&
    previousBaseline.op_id !== earlierStartingCheck?.op_id &&
    previousBaseline.op_id !== repairStartingBaseline(activeRepair)?.op_id;
  const showRepairHistory = !repairLeads && settledRepair !== undefined;
  const showEarlierRepair = (showRepairHistory && !mergedRepairReady) || earlierStartingCheck !== undefined ||
    (!repairLeads && settledRepair?.state === "merged" && originalRepairEvidence !== undefined);
  const repairView = underway !== undefined || repairLeads;
  // The boundary review names the commit it checked, so the request names its
  // commit only when that differs.
  const reviewNamesCommit = importReview !== undefined && delivery?.commit === adoption?.repository.commit;
  // The start action always sends the checked-out commit, so the notice names
  // that action when it is shown. A boundary review's choices use the commit
  // the review checked, and a held request offers no action: both keep the
  // neutral wording.
  const startShown = canStartSaved && importReview === undefined;
  // A stopping dependency check still reads as a running service check, but
  // it holds the commit as a stopped one does, so a request saved on another
  // commit names both commits in either state.
  const commitMoveNotice = staleDelivery && (!blockedByTests || underway !== undefined) && settledRepair === undefined &&
    (check === undefined || stopHeld) && !migrationRestart && !migrationCheckoutChanged && !heldImportReview &&
    delivery !== undefined && currentCommitShort !== undefined ? (
    <p className="stage-subtitle">
      {startShown ? (
        <>
          This request was saved on <code>{shortCommit(delivery.commit)}</code>. {startSavedLabel} uses the current
          commit, <code>{currentCommitShort}</code>.
        </>
      ) : (
        <>
          This request was saved for commit <code>{shortCommit(delivery.commit)}</code>, and the repository is now at{" "}
          <code>{currentCommitShort}</code>.
        </>
      )}
    </p>
  ) : null;
  const startingBaseline = adoption?.next_action === "run_baseline" || adoption?.next_action === "wait_for_baseline";
  // An import review decides its own status: heldImportReview above.
  const showSavedStatus = check !== undefined || heldImportReview || confirmHeld || stopHeld ||
    (canStartSaved && (startingBaseline || (notice !== undefined && importReview === undefined)));
  // A heading that names the repository check wait already says why the
  // request waits, and the commit notice says it was saved.
  const waitHeadingLeads = headingNamesCheckout && adoption?.next_action === "wait_for_repository_check";
  const commitMoveAcknowledgesSave = commitMoveNotice !== null && importReview === undefined &&
    (showSavedStatus || (canStartSaved && !hasArchitectProgress) || waitHeadingLeads);
  const showDeliveryStatus = requestLeads && setupHeading === undefined && !adoptionLeads &&
    !staleDelivery && !canStartSaved && !architectNeedsStart && !showSend;
  // The request already explains why it waits. Keep any progress the
  // Architect reported for this request, which Agents leaves to this page.
  const guideState = guideWork?.state;
  const waitingWithoutProgress = guideState?.type === "current" && guideState.value.status === "waiting_to_open" &&
    guideState.value.headline === undefined && guideState.value.steps.length === 0;
  const architectReport = guideWork === undefined ||
    (waitingWithoutProgress && (showDeliveryStatus || staleDelivery || adoptionLeads)) ? undefined
    : <ArchitectWork work={guideWork} />;
  // A request that waits on its commit's check says only how far it reached
  // the Architect, since the check's card says what waits. A start while the
  // check runs can deliver the request early. A request whose first notice
  // waits for Continue, or for Retry after Highbay could not confirm it, says
  // nothing more, even while a check runs: the Send block says what is next.
  const reachedArchitect = sent || brief.architect_read_at !== undefined || direction !== undefined;
  // A current-commit plan reports its known Architect delivery state rather
  // than "Your request is saved." beside Start. A report outranks a read.
  const planDelivery = delivery?.planning === true && !staleDelivery && delivery.state !== "saved" ? delivery : undefined;
  const firstTurnRecovery = architect?.agent_state.type === "recovery" &&
    architect.agent_state.value.reason === "first_turn_without_tools";
  const deliveryStatus = planDelivery !== undefined
    ? direction !== undefined ? "The Architect reported the scope and outcomes."
      : brief.architect_read_at !== undefined ? "The Architect read this request."
        : planDelivery.state === "sent" ? "Sent to the Architect for planning."
          : planDelivery.state === "sending" ? "Sending to the Architect for planning."
            : "Saved. Highbay couldn’t confirm that the Architect received this request for planning."
    : (showSavedStatus && !waitsOnCheck) || (incompleteCheck !== undefined && !staleDelivery && !canStartSaved) ||
      delivery?.state === "saved"
      ? "Your request is saved."
      : direction !== undefined ? "The Architect reported the scope and outcomes."
        : brief.architect_read_at !== undefined ? "The Architect read this request."
        : sent ? hasDesign ? null : "Sent to the Architect. It hasn’t been opened yet."
          : importReview !== undefined ? "Your request is saved."
          : canStartSaved ? `Saved. Choose ${startSavedLabel} to continue.`
            : adoptionLeads ? "Saved. Waiting for the repository checks."
              : architectStopped || showManualRetry || firstTurnRecovery
                ? "Saved. The Architect hasn’t opened this request."
                : "Saved. Waiting to reach the Architect.";
  // A migration waiting for its checks shows its card on this page, and the
  // card says the request is saved. A check of the migration's own replaces
  // that card, so the request's status says it then.
  const migrationCardSaysSaved = heldByMigration && migration.state === "waiting_for_baseline" && check === undefined;
  const planningOnFailed = blockedByTests && !staleDelivery && !heldByMigration && delivery?.state !== "saved" && !canPlanSaved;
  // requestStatus follows the submitted request: a block such as the Architect's
  // report, nothing (null), or the delivery sentence as a string, placed below.
  const requestStatus = blockedByTests && !planningOnFailed ? null
    : planningOnFailed && direction !== undefined ? (architectReport ?? null)
    : architectNeedsStart ? (
    <>
      <p className="stage-subtitle">
        {brief.architect_read_at !== undefined
          ? "The Architect read this request. Open Models, then choose Start Architect."
          : "Open Models, then choose Start Architect."}
      </p>
      <div className="workspace-actions">
        <Button variant="primary" disabled={disabled} onClick={(event) => onOpenModels(event.currentTarget)}>
          Open Models
        </Button>
      </div>
    </>
  ) : settledRepair !== undefined ? null
    : recheckPlan ? (architectReport ?? null)
    : architectReport ?? (showDeliveryStatus || commitMoveAcknowledgesSave || (waitsOnCheck && !reachedArchitect) ||
      ((continueNotice || (showManualRetry && retryingDelivery)) && !reachedArchitect) ||
      (landedMigrationReady && canStartSaved) ||
      (heldByMigration && (!showSavedStatus || migrationCardSaysSaved)) ||
      (planningOnFailed && !reachedArchitect) ? null : deliveryStatus);
  // Put Plan above changing repair evidence, with requestStatus owning confirmation.
  const repairPlanLeads = blockedByTests && activeRepair !== undefined;
  const planStatusLeads = planDelivery !== undefined && (startBlock || planningOnFailed) &&
    typeof requestStatus === "string";
  const statusBesideRequest = typeof requestStatus !== "string" ? requestStatus
    : planStatusLeads ? null : <p className="stage-subtitle">{requestStatus}</p>;

  const stage: StageHeading = missedPlanRetry
    ? { text: "The Architect may not have received your request", namesRequest: false }
    : setupStage ?? (repairLeads ? { text: repairResult, namesRequest: false }
    : canStartSaved
      ? scopeRecheck !== undefined
        ? scopeRecheck.service.type === "choose" && scopeRecheck.service.value.main_packages.length > 0
          ? { text: "Choose what Highbay should design", namesRequest: false }
          : { text: "Ready to start design", namesRequest: false }
        : importReview !== undefined ? { text: "Review existing service boundaries", namesRequest: false }
        : hasArchitectProgress && !staleDelivery && delivery?.planning !== true ? { text: "Your request", namesRequest: true }
        : mergedRepairReady ? { text: "Ready to start design", namesRequest: false }
        : staleDelivery
        ? { text: "Repository is at a different commit", namesRequest: false }
        : needsServiceChoice(adoption)
          ? { text: "Choose what Highbay should design", namesRequest: false }
          : { text: "Ready to start design", namesRequest: false }
      : hasDesign
        ? direction !== undefined ? { text: "What the design covers", namesRequest: false } : { text: "Your request", namesRequest: true }
        : direction !== undefined ? { text: "What the proposal will cover", namesRequest: false } : { text: "Your request", namesRequest: true });
  // The rail's title names the request beside a design or proposal, except
  // where the request's own section carries its heading as a jump target.
  const railTitle = blockedByTests || underway !== undefined || savedDecision ? undefined : "Your request";
  // The request's section names itself unless the page heading (in the lead)
  // or the rail's title (beside it) already names it.
  const original = <OriginalBrief brief={brief} stale={staleDelivery} repairView={repairView}
    showCommit={!repairView && !reviewNamesCommit}
    showHeading={requestInLead ? !stage.namesRequest : railTitle === undefined} />;

  function rowNoteFor(target: DiscoverCorrectionTarget): DesignNoteDraft | null {
    return version === undefined ? null : rowCorrection(activeNote, brief.change_id, version, target);
  }

  // Only the focused editor from this view can hand focus to the saved correction.
  async function saveCorrection(options?: { attempt?: PendingDesignNoteAttempt; allowUnbacked?: boolean }) {
    const editor = document.activeElement?.closest("form.row-request") ?? null;
    if (editor === null) {
      await onSendNote(options);
      return;
    }
    correctionFocus.current?.abort();
    const intent = new AbortController();
    correctionFocus.current = intent;
    const cancelOutside = (event: Event) => {
      if (event.target instanceof Node && !editor.contains(event.target)) intent.abort();
    };
    const listener = { capture: true, signal: intent.signal };
    document.addEventListener("focusin", cancelOutside, listener);
    document.addEventListener("pointerdown", cancelOutside, listener);
    // A wheel or scroll key signals a new reading position even when the
    // Save button keeps focus. A layout change after saving doesn't cancel it.
    document.addEventListener("wheel", () => intent.abort(), { ...listener, passive: true });
    document.addEventListener("keydown", (event) => {
      if (scrollKeys.has(event.key)) intent.abort();
    }, listener);
    let savedID: string | undefined;
    try {
      savedID = await onSendNote(options);
    } finally {
      if (savedID === undefined) intent.abort();
    }
    if (savedID !== undefined && !intent.signal.aborted) setSavedCorrectionFocus({ id: savedID, intent });
  }

  const switchSlotFor = useBriefSwitchSlot(brief, hasDesign);
  function renderCorrectionBox(target: DiscoverCorrectionTarget): React.ReactNode | undefined {
    const current = rowNoteFor(target);
    if (current === null) return switchSlotFor(target);
    const replacingSaved = current.context.kind === "correction" && current.context.replaces !== undefined;
    return <RowRequest key={current.key} editorKey={current.key} words={current.words} intent={replacingSaved ? "replacement" : "correction"}
      help={replacingSaved ? "Saving these words replaces your earlier correction."
        : "The Architect addresses saved corrections before the first proposal."}
      saving={sendingNote} availability={hasDesign ? "unavailable" : actionAvailability}
      error={current.error} errorHint={current.errorHint} saveNotice={designNoteSaveNotice(current)}
      closeGuard={current.closeGuard} closePromptTick={current.closePromptTick}
      pendingAttempts={current.pendingAttempts} unbackedConfirm={current.unbackedConfirm}
      onWords={onDraftNote} onCancel={onCancelNote} onSend={() => void saveCorrection()}
      onRetryAttempt={(attempt) => void saveCorrection({ attempt })} onDismissAttempt={onDismissNoteAttempt}
      onSendUnbacked={() => void saveCorrection({ allowUnbacked: true })} onCancelUnbacked={onCancelUnbackedNote} />;
  }

  function openCorrection(row: CorrectionRow<DiscoverCorrectionTarget>, replace?: BriefCorrection) {
    if (revision === undefined) return;
    const changed = replace === undefined && rowNoteFor(row.target) !== null ? onCancelNote() : onCorrect(row, revision, replace);
    if (changed !== false) setReplacing(undefined);
  }

  // cancelReplacement ends the choice that Replace correction in Corrections
  // started and returns focus to that Replace correction, or to its receipt
  // when the button is gone or no longer available.
  function cancelReplacement() {
    const correctionID = replacing?.correction_id;
    const opener = replaceOpener.current;
    replaceOpener.current = null;
    setReplacing(undefined);
    if (correctionID === undefined) return;
    window.requestAnimationFrame(() => {
      const target = opener?.isConnected === true && !opener.disabled
        ? opener : document.getElementById(briefCorrectionReceiptID(correctionID));
      target?.scrollIntoView({ block: "center", inline: "nearest" });
      target?.focus({ preventScroll: true });
    });
  }

  function renderCorrection(correction: BriefCorrection, row?: CorrectionRow<DiscoverCorrectionTarget>) {
    const originalSubject = correction.subject.target;
    const currentWording = row?.subject ?? (originalSubject.type === "scope"
      ? direction?.system_scope : direction?.outcomes[originalSubject.value.number - 1]);
    return <BriefCorrectionReceipt key={correction.correction_id} correction={correction}
      currentWording={currentWording}
      canEdit={canCorrect && replacing === undefined}
      onReplace={(opener) => {
        if (row !== undefined) openCorrection(row, correction);
        else if (onCancelNote() !== false) { replaceOpener.current = opener; setReplacing(correction); }
      }} onWithdraw={() => void withdraw(correction.correction_id)} />;
  }

  function renderDirectionRow(row: CorrectionRow<DiscoverCorrectionTarget>, index?: number) {
    const pending = pendingByRow.get(index ?? 0);
    const label = index === undefined ? "system scope" : `outcome ${index}: ${row.subject}`;
    const choosingReplacement = !hasDesign && replacing !== undefined;
    const text = index === undefined ? "Use scope" : "Use outcome";
    const replacementSubject = index === undefined ? text : `${text} ${index}: ${row.subject}`;
    const correction = !offersRequest(index ?? 0) && !choosingReplacement ? undefined : {
      label: choosingReplacement ? `${replacementSubject} for the replacement correction` : `Request a change to ${label}`,
      text: choosingReplacement ? text : undefined,
      expanded: rowNoteFor(row.target) !== null,
      disabled: !canCorrect,
      onClick: () => openCorrection(row, replacing),
    };
    const long = isLongBriefWording(row.subject);
    // Only abbreviate wording the receipt can also show exactly in its dialog.
    const excerpt = long && pending?.some((saved) => saved.original === row.subject) ? briefWordingExcerpt(row.subject) : undefined;
    const shown = excerpt ?? row.subject;
    const wording = index === undefined ? <strong>{shown}</strong> : shown;
    const receipts = pending?.map((saved) => renderCorrection(saved, row));
    const receiptLeads = pending !== undefined && long && excerpt === undefined;
    return (
      <LedgerRow key={index ?? "scope"} index={index} correction={correction} request={renderCorrectionBox(row.target)}>
        {receiptLeads ? <>{receipts}{wording}</> : <>{wording}{receipts}</>}
      </LedgerRow>
    );
  }

  async function withdraw(correctionID: string) {
    if (!canCorrect || revision === undefined) return;
    setWithdrawing(true);
    setWithdrawalError(null);
    try {
      const error = await onWithdrawCorrection(correctionID, revision);
      setWithdrawalError(error);
      if (error === null) setReplacing((current) => current?.correction_id === correctionID ? undefined : current);
    } finally {
      setWithdrawing(false);
    }
  }

  const adoptionDetails = adoptionLeads ? adoptionPanel?.(headingNamesCheckout) : null;
  const adoptionBeforeStart = !canStartSaved || findingsBeforeRestart ? adoptionDetails : null;

  return (
    <WorkspaceStage layout={requestInLead ? "solo" : "split"} view="brief">
      <StageLead>
        <h1 ref={headingRef} tabIndex={-1} data-check-destination="">{stage.text}</h1>
        {showDeliveryStatus || planStatusLeads ? <p className="stage-subtitle brief-delivery-status">{deliveryStatus}</p> : null}
        {repairLeads && settledRepair?.state === "merged" ? (
          <p className="stage-subtitle">On branch <code>{settledRepair.target_branch}</code>.</p>
        ) : null}
        {missedPlanRetry ? (
          <MissedPlanRetryCard importReview={importReview !== undefined} importExceptionCount={importExceptionCount}
            startRunsChecks={startRunsChecks} actionAvailability={actionAvailability} starting={starting}
            sending={sending} sendLabel={sendLabel} recoverFocus={recoverFocus}
            actionResult={actionStep === "start" ? null : actionResult} onSend={onSend} />
        ) : null}
        {requestInLead && setupHeading === undefined ? <>{original}{statusBesideRequest}</> : null}
        {commitMoveNotice}
        {check?.import_check_failure === undefined ? null : <p role="alert" className="workspace-error">{check.import_check_failure.message}</p>}
        {dependencyFailure === undefined ? null : <p role="alert" className="workspace-error">{dependencyFailure}</p>}
        {check !== undefined && !canStartSaved && !waitsOnCheck && notice !== undefined
          ? <p className="stage-subtitle" role="status">{notice}</p> : null}
        {canStartSaved ? null : checkNotice}
        {repairPlanLeads ? null : adoptionBeforeStart}
        {planBlock ? (
          <div className="brief-delivery">
            <p>
              {staleDelivery && delivery !== undefined ? (
                <>
                  {commitMoveNotice === null ? <>This request was saved on <code>{shortCommit(delivery.commit)}</code>.{" "}</> : null}
                  The Architect can outline the scope for commit <code>{currentCommitShort}</code> now. Once tests pass
                  here, start design on this commit.
                </>
              ) : delivery?.state === "saved"
                ? "The Architect can outline the scope now. Design waits for you to start it."
                : "The Architect can outline the scope now."}
            </p>
            {savedServiceSelector}
            <WorkspaceWriteButton key="plan" ref={recoverFocus} variant="secondary" availability={actionAvailability}
              disabled={start === "held" || startChoiceRequired}
              busy={starting} busyLabel="Planning…"
              onClick={planHandler}
            >
              {startSavedLabel}
            </WorkspaceWriteButton>
            {actionResult}
          </div>
        ) : null}
        {repairPlanLeads ? adoptionBeforeStart : null}
        {requestInLead && setupHeading !== undefined && !moveRequestAfterStart ? <>{original}{statusBesideRequest}</> : null}
        {(blockedByTests && direction !== undefined) || savedDecision ? (
          <div className="brief-request-jump">
            <LinkButton variant="text" onClick={() => document.getElementById("highbay-saved-request")?.focus()}>
              Read your submitted request
            </LinkButton>
          </div>
        ) : null}
        {startBlock ? (
          <div className="brief-delivery">
            {importReview === undefined ? null : (
              <p>Design is waiting because this commit breaks Highbay’s service boundary rules.</p>
            )}
            {checkNotice}
            {mergedRepairReady ? (
              <>
                <Badge variant="success">{repairResult}</Badge>
                <p>
                  {adoption?.repository.branch === undefined ? "Tests pass. "
                    : <>Tests pass on <code>{adoption.repository.branch}</code>. </>}
                  {direction !== undefined
                    ? "The code changed, so the Architect will check your plan again before design starts."
                    : "Your request is ready to start design."}
                </p>
              </>
            ) : null}
            {scopeRecheck !== undefined ? (
              <>
                <p>
                  {delivery !== undefined && delivery.commit !== scopeRecheck.commit ? (
                    <>This request was saved on commit <code>{shortCommit(delivery.commit)}</code> before the project’s first change merged. </>
                  ) : "This request was saved before the project’s first change merged. "}
                  {startSavedLabel} sends your request to the Architect on commit <code>{currentCommitShort}</code> without running repository setup checks.
                </p>
                {delivery?.strategy === "migrate_first" ? (
                  <p>Its earlier separate-migration preference no longer applies, and no migration ran.</p>
                ) : null}
                {scopeRecheck.service.type === "omit" && delivery?.service !== undefined ? (
                  <p>This commit now has a serving entry point, so the earlier service choice no longer applies.</p>
                ) : scopeRecheck.service.type === "keep" && delivery?.service !== undefined ? (
                  <p>
                    Your earlier service choice (
                    {delivery.service.type === "new_service"
                      ? "add a new service"
                      : delivery.service.value.package_dir === "." ? "the module root" : <code>{delivery.service.value.package_dir}</code>}
                    ) still applies on this commit.
                  </p>
                ) : scopeRecheck.service.type === "choose" && delivery?.service?.type === "existing" ? (
                  <p>
                    The earlier package <code>{delivery.service.value.package_dir}</code> is not in commit <code>{currentCommitShort}</code>.
                  </p>
                ) : null}
              </>
            ) : migrationRestart ? (
              <p>
                {restartImports !== undefined ? (
                  <>
                    Baseline tests passed on commit <code>{currentCommitShort}</code> with {restartImports.findings.total}{" "}
                    service boundary {restartImports.findings.total === 1 ? "exception" : "exceptions"}.
                    Restarting starts a separate migration to cover these findings on this commit without accepting any exceptions before your request begins.
                    Your original words and files stay saved.
                  </>
                ) : (
                  <>
                    Baseline tests passed on commit <code>{currentCommitShort}</code>.
                    Restarting starts a separate migration on this commit to move existing behavior onto the Golden Path before your request begins.
                    Your original words and files stay saved.
                  </>
                )}
              </p>
            ) : landedMigrationReady ? (
              <p>
                Branch <code>{migration.target_branch}</code>
                {currentCommit === delivery?.commit ? null : <> · Ready at <code>{currentCommitShort}</code></>}
              </p>
            ) : postMigrationReady ? (
              <p>Tests passed on commit <code>{currentCommitShort}</code> with no service boundary exceptions left. Start designing your saved request now.</p>
            ) : null}
            {savedStartSummary !== undefined && editingStartCommit !== currentCommit ? (
              <p className="discover-saved-options">{savedStartSummary}{" "}<LinkButton variant="text"
                onClick={() => setEditingStartCommit(currentCommit)}>Edit options</LinkButton></p>
            ) : savedStartSummary === undefined ? <>{savedStrategySelector}{savedServiceSelector}</>
              : <div ref={startOptions} role="group" aria-label="Start options" tabIndex={-1}>{savedStrategySelector}{savedServiceSelector}</div>}
            {notice === undefined ? null : <p className="brief-submit-note" id={noticeID}>{notice}</p>}
            <BriefStartActions startButton={startButton} importReview={importReview}
              importExceptionCount={importExceptionCount} startWithPlan={startWithPlan}
              startRunsChecks={startRunsChecks} actionAvailability={actionAvailability}
              showRefresh={check?.next_action === "retry_service_imports" && !heldByMigration && onRefresh !== undefined}
              disabled={disabled} start={start} startProgress={startProgress}
              startChoiceRequired={startChoiceRequired} sending={sending} recoverFocus={recoverFocus}
              onPlanSaved={planHandler} onRefresh={onRefresh} />
            {landedMigrationReady && onNavigate !== undefined ? (
              <WorkspaceLink variant="quiet" address={{ kind: "change", id: migration.migration_change_id }} onNavigate={onNavigate}>
                Open migration
              </WorkspaceLink>
            ) : null}
            {missedPlanRetry && actionStep !== "start" ? null : actionResult}
          </div>
        ) : null}
        {requestInLead && setupHeading !== undefined && moveRequestAfterStart ? <>{original}{statusBesideRequest}</> : null}
        {canStartSaved && !findingsBeforeRestart ? adoptionDetails : null}
        {showEarlierBaseline ? (
          <LinkButton variant="text" disabled={disabled}
            onClick={(event) => onOpenStartingOutput(previousBaseline.op_id, "Earlier baseline tests failed", event.currentTarget)}>
            View earlier test results
          </LinkButton>
        ) : null}
        {hasDesign && onNavigate !== undefined ? (
          <div className="workspace-actions">
            <WorkspaceLink variant="accent" address={designAddress} onNavigate={onNavigate}>
              Open design <Icon name="arrow" />
            </WorkspaceLink>
          </div>
        ) : null}
        <EarlierCorrectionDrafts key={brief.change_id} scope={draftScope} changeID={brief.change_id} current={hasDesign ? undefined : version}
          retiredReplaces={(brief.feedback?.corrections ?? []).filter((c) => c.disposition.type !== "pending").map((c) => c.correction_id)} />
        {activeNote?.context.kind === "correction" && activeNote.changeID === brief.change_id &&
          activeNote.context.version.revision !== revision && activeNote.error !== null ? (
            <p className="workspace-error" role="alert">{activeNote.error}</p>
          ) : null}
        {direction !== undefined ? (
          <>
            {setupHeading === undefined && !canStartSaved ? null : <h2>What the proposal will cover</h2>}
            {recheckPlan && !mergedRepairReady && !blockedByTests && !heldByMigration ? (
              <p className="stage-subtitle" role="status">
                The code changed. The Architect needs to check your plan again before design starts.
              </p>
            ) : !hasDesign && checkingRequest ? (
              <p className="stage-subtitle">The Architect waits for the project checks before drafting.</p>
            ) : null}
            {[direction.system_scope, ...direction.outcomes].some((_, row) => offersRequest(row)) ? <RowRequestLegend /> : null}
            {replacing === undefined || hasDesign ? null : <ReplacementPrompt onCancel={cancelReplacement} />}
            {withdrawalError === null ? null : <p className="workspace-error" role="alert">{withdrawalError}</p>}
            <Ledger label="System scope and outcomes">
              {renderDirectionRow({ target: ["scope"], subject: direction.system_scope })}
              {direction.outcomes.map((outcome, index) => renderDirectionRow({ target: ["outcome", index + 1], subject: outcome }, index + 1))}
            </Ledger>
          </>
        ) : null}
        {earlierFeedback.length === 0 ? null : (
          <section aria-label="Corrections to this request">
            <h2>Corrections</h2>
            <Ledger label="Saved corrections">
              {earlierFeedback.map((correction) => <LedgerRow key={correction.correction_id}>{renderCorrection(correction)}</LedgerRow>)}
            </Ledger>
          </section>
        )}
        <BriefSources sources={direction?.source_reads} />
        {!showEarlierRepair && repairLeads && settledRepair?.state === "merged" ? originalRepairEvidence : null}
        {showEarlierRepair ? (
          <section aria-label="Earlier repair">
            <h2>Earlier repair</h2>
            {showRepairHistory && !mergedRepairReady ? (
              <p className="stage-subtitle">
                {repairResult}{settledRepair.state === "merged" ? <> on branch <code>{settledRepair.target_branch}</code></> : null}.
              </p>
            ) : null}
            {earlierStartingCheck === undefined ? null : (
              <LinkButton variant="text" disabled={disabled}
                onClick={(event) => onOpenStartingOutput(earlierStartingCheck.op_id, "Original baseline failed", event.currentTarget)}>
                View starting test results
              </LinkButton>
            )}
            {settledRepair?.state === "merged" ? originalRepairEvidence : null}
          </section>
        ) : null}
        {standaloneSend ? (
          <div className="brief-delivery">
            {offline ? (
              <p>Run <code>highbay up</code> in your terminal to reconnect the Architect.</p>
            ) : retryMigrationNotice ? (
              <p>Highbay could not confirm that the Architect received the migration notice.</p>
            ) : retryCheckNotice ? (
              <p>Highbay could not confirm that the Architect was told your tests passed.</p>
            ) : retryingDelivery ? (
              <p>Highbay could not confirm that the Architect received your saved request.</p>
            ) : continueNotice ? (
              <p>Checks passed. The Architect can now draft a design for your review.</p>
            ) : null}
            <WorkspaceWriteButton
              ref={recoverFocus}
              variant={blockedByTests ? "secondary" : "primary"}
              availability={actionAvailability}
              busy={sending}
              busyLabel="Sending…"
              onClick={onSend}
            >
              {sendLabel}
            </WorkspaceWriteButton>
            {startBlock ? null : actionResult}
          </div>
        ) : null}
        {startBlock || planBlock || standaloneSend || missedPlanRetry ? null : actionResult}
      </StageLead>
      {requestInLead ? null : (
        <StageRail title={railTitle} label="Submitted request">
          {original}
          {statusBesideRequest}
        </StageRail>
      )}
    </WorkspaceStage>
  );
}

// OriginalBrief keeps the submitted words and files available while the design changes around them.
export function OriginalBrief({ brief, stale, repairView = false, showHeading = repairView, showCommit = !repairView }: {
  brief: SubmittedBrief;
  stale?: boolean;
  repairView?: boolean;
  showHeading?: boolean;
  showCommit?: boolean;
}) {
  const delivery = brief.delivery;
  const recheck = brief.scope_recheck;
  const kept = stale || recheck !== undefined ? undefined : delivery?.kept_service_imports;
  return (
    <section className="brief-original" aria-label="Submitted request">
      {showHeading ? (
        <h2 id="highbay-saved-request" data-change-id={brief.change_id} tabIndex={-1}>Your request</h2>
      ) : null}
      <p>{brief.brief}</p>
      {brief.attachments.length > 0 ? (
        <ul className="brief-files" aria-label="Submitted files">
          {brief.attachments.map((file, index) => (
            <li key={`${index}-${file.name}`}>
              <span>{file.name} <small>{formatBytes(file.size_bytes)}</small></span>
            </li>
          ))}
        </ul>
      ) : null}
      {delivery !== undefined && (showCommit || delivery.strategy === "migrate_first" || kept !== undefined ||
        delivery.service !== undefined) ? (
        <div className="brief-scope">
          {showCommit ? <span>Commit <code>{shortCommit(delivery.commit)}</code></span> : null}
          {delivery.strategy === "migrate_first" ? (
            <span>{recheck !== undefined ? "Saved preference: separate migration first (no longer applies)" : "Separate migration first"}</span>
          ) : null}
          {kept === undefined ? null : <span>{kept} boundary {kept === 1 ? "exception" : "exceptions"} kept at last review</span>}
          {delivery.service?.type === "existing" ? (
            <span>
              Selected service:{" "}
              {delivery.service.value.package_dir === "." ? "the module root" : <code>{delivery.service.value.package_dir}</code>}
              {recheck?.service.type === "omit" ? " (no longer applies)" : ""}
            </span>
          ) : delivery.service?.type === "new_service" ? (
            <span>{`Selected service: new service${recheck?.service.type === "omit" ? " (no longer applies)" : ""}`}</span>
          ) : null}
        </div>
      ) : null}
    </section>
  );
}

// BriefSources shows the owner which private sources the Architect read for this change.
export function BriefSources({ sources }: { sources: readonly BriefSourceRead[] | undefined }) {
  const [open, setOpen] = useState(false);
  if (sources === undefined || sources.length === 0) return null;
  return (
    <>
      <LinkButton variant="text" onClick={() => setOpen(true)}>Where the Architect looked</LinkButton>
      <ModalDialog id="workspace-private-source-reads" open={open} title="Sources the Architect read"
        onClose={() => setOpen(false)}>
        <Ledger label="Sources read for this request">
          {sources.map((source, index) => (
            <LedgerRow key={index}>
              <strong>{source.label}</strong>
              <p>{source.observed}</p>
              <p><code>{source.locator}</code></p>
              {source.read_at === undefined ? null : (
                <time dateTime={source.read_at}>{formatShortDateTime(source.read_at)}</time>
              )}
            </LedgerRow>
          ))}
        </Ledger>
      </ModalDialog>
    </>
  );
}

// ReplacementPrompt asks which row a replacement correction belongs to, the
// choice that Replace correction in Corrections starts. Only that press mounts
// it, so its question takes focus and comes into view once, above the scope
// and outcomes it asks about; later updates never move the page.
function ReplacementPrompt({ onCancel }: { onCancel: () => void }) {
  const question = useRef<HTMLParagraphElement>(null);

  useEffect(() => {
    question.current?.scrollIntoView({ block: "start", inline: "nearest" });
    question.current?.focus({ preventScroll: true });
  }, []);

  return (
    <div className="workspace-actions brief-replacement-prompt">
      <p ref={question} tabIndex={-1}>Which part should change?</p>
      <LinkButton variant="text" onClick={onCancel}>Cancel replacement</LinkButton>
    </div>
  );
}
