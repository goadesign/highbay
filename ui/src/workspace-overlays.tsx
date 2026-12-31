// Global notices, modal dialogs, and the docked Agents room rendered across /views.
import React, { useContext, useEffect, useLayoutEffect, useRef } from "react";
import { PauseBuildDialog, type PausableBuild } from "./features/build/build-view";
import { SetAsideDialog, type SetAsideOutcome, type SetAsideSelection } from "./features/build/set-aside-dialog";
import { SetAsideNotices, type SetAsideNotice } from "./features/build/set-aside-notice";
import { BaselineOutputPane } from "./features/project/adoption-panel";
import { CleanupStoryReportDialog } from "./features/project/migration-panel";
import { RepairFilePane } from "./features/project/repair-file-pane";
import { ReviewFilesPane } from "./features/project/review-files-pane";
import { AffectedFilesPane, affectedFilesKey } from "./features/project/affected-files-pane";
import { RepairDiffDialog } from "./features/project/test-repair-panel";
import { CheckedFileSourceContent } from "./features/project/checked-file-source";
import { WorkspaceReference } from "./features/project/project-view";
import { SessionEndedNotice } from "./features/project/session-view";
import { SupportInfo } from "./features/project/support-info";
import { ReloadDraftDialog, UpdateBanner, type UpdateProgress } from "./features/project/update-view";
import { ProjectChannel } from "./features/agents/project-channel";
import { QuickMessagePopover, type DeliveryStartAction } from "./features/agents/quick-message";
import { ModelsView } from "./features/agents/models-view";
import { DesignUpdates } from "./features/inspect/design-updates";
import { ProposalVersionNotice } from "./features/proposal/proposal-read-fallback";
import {
  ArrivalToast, Button, CopyRecoveryDialog, DesignNoteCloseGuard, DetailPane, Icon, LinkButton, ModalDialog, NeedsYouTray, ProjectChannelAudience,
  Select, TerminalPane, Textarea, WorkspaceReloadContext, WorkspaceWriteButton, finishLiveLayout, useAgentsWaiting, useFocusOnRemoval,
} from "./ui";
import { activeRepositoryChecks, baselineEvidenceForOperation } from "./domain/adoption";
import { canSubmitDesignNote, designNoteDeciding, designNoteGuardWords } from "./domain/design-note";
import { designNoteSaveNotice } from "./domain/design-note-storage";
import { channelReplyParent, showsChannelMessage, teamMessageRefKey, teamMessageRefMatches } from "./domain/conversation";
import { displayFilePath } from "./domain/file-paths";
import { agentStartResolved, matchesStart } from "./domain/launch-choices";
import {
  canInspectTerminal, formatSenderName, isConfigurableAgentRole,
  serverRoleAttentionByHandle, type RoleAttentionMap,
} from "./domain/roles";
import { changeRevisionKey, workspaceURL, type VerdictAddress, type WorkspaceAddress } from "./domain/journey";
import type { BrowserSession, ChangeCard, StudioSnapshot, TeamRoleState, UpdateStatusResult, WorkspaceActivity as ObservedActivity, WorkspaceOverview } from "./types";
import type { AdoptionController } from "./workspace-adoption-controller";
import type { Transport } from "./transport";
import { phoneQuery, WorkspaceActivity, type AnswerHandoff } from "./workspace-activity";
import type { AgentsController } from "./workspace-agents-controller";
import type { CompanionController } from "./workspace-companion-controller";
import type { createWorkspaceDraftRecovery } from "./workspace-draft-recovery";
import type { WorkspaceNavigationOptions } from "./workspace-navigation";
import { PlacementNotices, type PlacementNotice } from "./workspace-placement-actions";
import {
  proposalReviewArrival, stageKeyFor,
  type ProposalArrival, type SelectedChangeContent, type SessionStatus, type WorkspaceActionAvailability,
} from "./workspace-route";

export interface WorkspaceNoticesProps {
  sessionStatus: SessionStatus;
  unsavedLines: string[];
  fileNames: string[];
  readError: { workspaceReplaced?: boolean } | null;
  placements: readonly PlacementNotice[];
  otherProject?: string;
  openFailed: boolean;
  replacementLinkRejected: boolean;
  onOpenOtherProject: () => void;
  onStayOnPage: () => void;
  updateStatus: UpdateStatusResult | null;
  updateProgress: UpdateProgress | null;
  uiBuildChanged: boolean;
  reloadInBar: boolean;
  disabled: boolean;
  onInstallUpdate: () => void;
  onCheckUpdateRestart: (targetVersion: string) => void;
  draftRecovery: Pick<ReturnType<typeof createWorkspaceDraftRecovery>, "state" | "offerReload" | "dismissReload" | "confirmReload">;
}

// WorkspaceNotices shows how to recover the workspace above the current view.
export function WorkspaceNotices({
  sessionStatus, unsavedLines, fileNames, readError, placements, otherProject, openFailed,
  replacementLinkRejected, onOpenOtherProject, onStayOnPage,
  updateStatus, updateProgress, uiBuildChanged, reloadInBar, disabled,
  onInstallUpdate, onCheckUpdateRestart, draftRecovery,
}: WorkspaceNoticesProps) {
  const copyUnsent = useRef<HTMLButtonElement>(null);
  const readBlocked = sessionStatus === "active" && readError !== null;
  useEffect(() => {
    const host = document.getElementById("highbay-workspace-notices");
    if (host === null) return;
    return keepFocusedNoticeVisible(host);
  }, []);
  return (
    <>
      {sessionStatus === "ended" ? (
        <SessionEndedNotice unsavedLines={unsavedLines} fileNames={fileNames} copyButtonRef={copyUnsent} />
      ) : null}
      {readBlocked && readError.workspaceReplaced ? (
        <div className="recovery-banner recovery-stack" role="status">
          <strong>The project folder changed</strong>
          <p className="workspace-reopen">Once work finishes, the project owner can reopen Highbay.
            In the project folder, run <code>highbay stop</code>, then <code>highbay</code>.
            Restore the original folder if prompted.</p>
        </div>
      ) : null}
      <PlacementNotices notices={placements} />
      {otherProject !== undefined ? (
        <section id="highbay-pending-link" className="recovery-notice recovery-stack" role="status">
          <p>This link opens a different project, <strong>{otherProject}</strong>. Your work stays in this tab.</p>
          {openFailed ? <p>Highbay couldn’t open a separate tab. Open a fresh link in a new tab to keep your work here.</p> : null}
          <div className="workspace-actions">
            <Button id="highbay-open-pending-link" variant="secondary" onClick={onOpenOtherProject}>
              Open in new tab
            </Button>
            <Button variant="ghost" onClick={() => {
              onStayOnPage();
              copyUnsent.current?.focus();
            }}>Stay on this page</Button>
          </div>
        </section>
      ) : null}
      {replacementLinkRejected ? (
        <div className="recovery-notice workspace-actions">
          <p role="status">The new link couldn’t open. Run <code>highbay</code> in the project folder for a fresh link.</p>
          <Button variant="ghost" onClick={onStayOnPage}>Dismiss</Button>
        </div>
      ) : null}
      {reloadInBar ? null : <UpdateBanner
        available={updateStatus}
        progress={updateProgress}
        uiBuildChanged={uiBuildChanged}
        readBlocked={readBlocked}
        disabled={disabled}
        onInstall={onInstallUpdate}
        onCheckRestart={onCheckUpdateRestart}
        onReload={draftRecovery.offerReload}
      />}
      {draftRecovery.state.dialog === null ? null : <ReloadDraftDialog draft={draftRecovery.state.dialog}
        onClose={draftRecovery.dismissReload} onReload={draftRecovery.confirmReload} />}
    </>
  );
}

export interface WorkspaceOverlaysProps {
  address: WorkspaceAddress;
  displayedChangeID: string | null;
  backgroundWork: readonly ObservedActivity[];
  stageAgents: readonly TeamRoleState[];
  // showAgents says whether the closed panel shows the Agents box.
  // agentsAttention says an agent waits on the person, and agentsWorking
  // that a Highbay-managed agent does live work; the box's dot shows them.
  showAgents: boolean;
  agentsAttention: boolean;
  agentsWorking: boolean;
  stage?: "Discover" | "Design" | "Build" | "Validate";
  disconnected?: boolean;
  answerHandoff?: AnswerHandoff;
  proposalArrival?: ProposalArrival;
  actionAvailability: WorkspaceActionAvailability;
  buildAvailability: WorkspaceActionAvailability;
  buildToPause: PausableBuild | undefined;
  onClosePauseBuild: () => void;
  setAside: SetAsideSelection | undefined;
  // setAsideOutcome is how the latest press of that confirmation stands.
  setAsideOutcome: SetAsideOutcome | undefined;
  // setAsideOffers lists the Set aside actions the place that opened setAside
  // offers on the latest read, so the confirmation can tell a changed request.
  setAsideOffers: readonly SetAsideSelection[];
  onCloseSetAside: () => void;
  // setAsideNotices report Set aside presses that settled outside their
  // confirmation, at most one per request, in the order they arrived; they
  // float in one card beside the arrival toast until dismissed.
  setAsideNotices: readonly SetAsideNotice[];
  onDismissSetAsideNotice: (id: string) => void;
  // home names Work as the page shows it: Work, or the project's name before
  // the project has a current design.
  home: string;
  card: ChangeCard | undefined;
  selected: SelectedChangeContent | null;
  mergedDesign: StudioSnapshot | null;
  session: BrowserSession;
  workspace: WorkspaceOverview;
  working: ReadonlySet<string>;
  changes: { change_id: string; summary: string }[];
  buildStatus: string | undefined;
  serviceTitles: ReadonlyMap<string, string>;
  singleServiceKey: string | undefined;
  settledWorkerHandles?: ReadonlySet<string>;
  adoption: AdoptionController;
  request: Transport;
  agents: AgentsController;
  companion: CompanionController;
  onNavigate: (next: WorkspaceAddress, content?: SelectedChangeContent | null,
    options?: import("./workspace-navigation").WorkspaceNavigationOptions) => void;
  onRender: () => void;
}

// ProposalArrivalFocus waits for a card or a comparison link to render and focuses it once.
function ProposalArrivalFocus({ proposalArrival, workspace, selected }: {
  proposalArrival: ProposalArrival;
  workspace: WorkspaceOverview;
  selected: SelectedChangeContent | null;
}) {
  const focusedArrival = useRef<ProposalArrival | undefined>(undefined);
  useLayoutEffect(() => {
    if (focusedArrival.current === proposalArrival) return;
    if (proposalArrival.kind === "build-admitted") {
      const heading = document.querySelector<HTMLElement>('main[data-view="build"] h1');
      if (heading === null) return;
      focusedArrival.current = proposalArrival;
      heading.focus({ preventScroll: true });
      return;
    }
    if (proposalArrival.kind === "agreement-comparison") {
      if (selected?.brief.change_id !== proposalArrival.changeID ||
          selected.design?.revision.request_revision !== proposalArrival.revision) return;
      const previous = workspaceURL({ kind: "change", id: proposalArrival.changeID,
        proposal: { revision: proposalArrival.agreedRevision, saved: true, design: { kind: "overview" } } });
      const link = document.querySelector<HTMLAnchorElement>("[data-agreement-comparison] a");
      if (link === null || link.getAttribute("href") !== previous) return;
      focusedArrival.current = proposalArrival;
      link.scrollIntoView?.({ block: "nearest" });
      link.focus({ preventScroll: true });
      return;
    }
    const revision = changeRevisionKey({ change_id: proposalArrival.changeID, request_revision: proposalArrival.revision });
    const target = Array.from(document.querySelectorAll<HTMLElement>("[data-proposal-arrival]"))
      .find((element) => element.dataset.proposalArrival === `${proposalArrival.kind}:${revision}`);
    if (target === undefined) return;
    focusedArrival.current = proposalArrival;
    const rail = target.closest<HTMLElement>(".build-sidebar");
    if (rail !== null) finishLiveLayout(rail);
    target.scrollIntoView?.({ block: "nearest" });
    target.focus({ preventScroll: true });
    const source = proposalArrival.from;
    if (source === undefined || typeof target.animate !== "function") return;
    const reduced = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
    const destination = target.getBoundingClientRect();
    if (reduced || destination.width === 0) {
      target.animate([{ opacity: 0.72 }, { opacity: 1 }], { duration: 100 });
    } else {
      const x = source.left - destination.left;
      const y = source.top - destination.top;
      const width = source.width / destination.width;
      const transform = `translate(${x}px, ${y}px) scaleX(${width})`;
      target.animate([{ transform, transformOrigin: "top left", opacity: 0.72 }, { transform: "none", opacity: 1 }], {
        duration: 240, easing: getComputedStyle(target).getPropertyValue("--ease-decel").trim(),
      });
    }
  }, [proposalArrival, workspace, selected]);
  return null;
}

// announceProposalUpdate tells the person about a publication that arrived while
// the same design stayed open. Opening or reloading a saved design is silent.
export function announceProposalUpdate(previous: SelectedChangeContent | null, next: SelectedChangeContent | undefined) {
  if (next?.newerProposal === undefined || previous?.design === undefined ||
    previous.design !== next.design || previous.newerProposal === next.newerProposal) return;
  const status = document.querySelector("#workspace-design-note[open] #proposal-update-dialog-status") ??
    document.getElementById("proposal-update-status");
  if (status !== null) status.textContent = "A new proposal is available. Use Review updated proposal to open it.";
}

// WorkspaceOverlays composes global dialogs and the docked Agents room below the stage.
export function WorkspaceOverlays({
  address, displayedChangeID, backgroundWork, stageAgents, showAgents, agentsAttention, agentsWorking, stage, disconnected = false, answerHandoff, proposalArrival,
  actionAvailability, buildAvailability, buildToPause,
  onClosePauseBuild, setAside, setAsideOutcome, setAsideOffers, onCloseSetAside, setAsideNotices, onDismissSetAsideNotice, home,
  card, selected, mergedDesign, session, workspace, working, changes, buildStatus,
  serviceTitles, singleServiceKey, settledWorkerHandles, adoption, request, agents, companion, onNavigate, onRender,
}: WorkspaceOverlaysProps) {
  const disabled = actionAvailability !== "available";
  const { team } = workspace;
  const diff = adoption.state.diff;
  const diffProblem = diff.subjectID === null ? undefined : adoption.candidateDiffProblem(diff.kind, diff.subjectID);
  // Return to the precise displayed Build line while it exists. Once a
  // repair replaces it, open the saved check in Evidence on that attempt.
  function openVerificationLine(destination: VerdictAddress) {
    const check = destination.checkLink;
    const visible = (element: HTMLElement) => element.isConnected &&
      element.closest("[hidden], [inert]") === null && element.getClientRects().length > 0;
    const line = check?.kind === "check" && check.project === team.team &&
      destination.id === workspace.open_build?.change_id
      ? Array.from(document.querySelectorAll<HTMLElement>("[data-verification-check]")).find((element) =>
        element.dataset.verificationRun === destination.runID &&
        element.dataset.verificationScenario === check.location.scenario_id &&
        element.dataset.verificationCheck === String(check.location.check_index) && visible(element))
      : undefined;
    const priorFocus = document.activeElement;
    if (agents.state.open && window.matchMedia(phoneQuery).matches) agents.collapse();
    if (line === undefined) {
      onNavigate(destination);
      return;
    }
    window.requestAnimationFrame(() => {
      if (document.activeElement !== priorFocus && document.activeElement !== document.body) return;
      if (!visible(line)) {
        onNavigate(destination);
        return;
      }
      line.scrollIntoView?.({ block: "nearest" });
      line.focus({ preventScroll: true });
    });
  }
  const roleAttention = serverRoleAttentionByHandle(workspace.waiting, settledWorkerHandles);
  const agentsState = agents.state;
  const companionState = companion.state;
  const designNote = companionState.designNote;
  const changeUpdates = card?.design_updates;
  const latestRevision = card?.proposed_revision?.request_revision ?? card?.request_revision;
  const shownReceipt = stage === "Design" && address.kind === "change" && selected?.design !== undefined &&
    selected.earlierDesign === undefined && address.proposal?.design === undefined && address.proposal?.walk === undefined
    ? address.proposal?.receipt : undefined;
  const addressedDocument = address.kind === "change" && address.proposal?.design?.kind === "document"
    ? address.proposal : undefined;
  const addressedUpdate = addressedDocument?.design?.kind === "document" ? addressedDocument.design.update : undefined;
  const openedUpdates = companionState.openDesignUpdates?.changeID === card?.change_id
    ? companionState.openDesignUpdates : null;
  const selectedUpdate = openedUpdates?.updateID ?? addressedUpdate;
  const deliveryTracker = agents.deliveryTracker(team, roleAttention);
  const quickStage = stageKeyFor(stage);
  const backgroundDelivery = !agentsState.open && !agentsState.quickMessageOpen ? deliveryTracker : undefined;
  const channelVisible = agents.channelVisible(useAgentsWaiting());
  const waitingMessageKeys = new Set(workspace.waiting.flatMap(({ request }) =>
    request.type === "person_question" && request.value.message !== undefined
      ? [teamMessageRefKey(request.value.message)]
      : []));
  const personQuestionByRefKey = new Map(workspace.waiting.flatMap(({ request }) =>
    request.type === "person_question" && request.value.message !== undefined
      ? [[teamMessageRefKey(request.value.message), {
          questionID: request.value.question_id,
          askerName: formatSenderName(request.value.role, request.value.service_key, serviceTitles, singleServiceKey),
        }] as const]
      : []));
  const quickReplyTo = agentsState.quickMessageOpen ? agentsState.channelDraft.replyTo : undefined;
  const quickParent = quickReplyTo === undefined || agentsState.conversation?.team !== team.team ? undefined
    : channelReplyParent(agentsState.conversation.messages, team.channel, quickReplyTo);
  const arrivalMatch = !channelVisible && !agentsState.needsYouOpen && agentsState.arrivalToastKey !== null
    ? workspace.waiting.find(({ request }) =>
        request.type === "person_question" &&
        request.value.message !== undefined && teamMessageRefKey(request.value.message) === agentsState.arrivalToastKey,
      )
    : undefined;
  const arrivalRequest = arrivalMatch?.request.type === "person_question" ? arrivalMatch.request.value : null;
  const arrivalMessage = arrivalRequest?.message === undefined
    ? undefined
    : agents.mergedMessages(team).find((item) => teamMessageRefMatches(item, arrivalRequest.message!));
  const arrivalExtraCount = Math.max(0, workspace.waiting.length - 1);
  const deliveryStart: DeliveryStartAction = {
    onStart: (role, messageKey) => {
      if (isConfigurableAgentRole(role.role)) {
        void agents.startModelRole(role.role, role.service_key, undefined, messageKey);
      }
    },
    pending: agentsState.pendingModelAction,
    failure: agentsState.modelActionFailure,
  };
  const referenceSnapshot = address.kind === "project-design"
    ? mergedDesign ?? undefined
    : selected?.earlierDesign ?? selected?.design?.snapshot;
  const newerProposal = selected?.newerProposal;
  // The key remounts the region empty when another proposal, change or project opens, so an
  // announcement of a newer proposal never outlives the proposal it was made on.
  const proposalStatusKey = address.kind === "change"
    ? JSON.stringify([session.draft_scope, address.id, address.proposal?.revision, address.proposal?.saved])
    : session.draft_scope;
  const inspectionDeciding = designNoteDeciding(designNote), sendingInspectionQuestion = companionState.sendingDesignNote;
  const unconfirmedNotes = designNote?.pendingAttempts?.filter((attempt) => !attempt.durable).length ?? 0;
  const inspectionSubmit = { words: designNote?.words ?? "", closingUnsaved: designNote?.closingUnsaved, unbackedConfirm: designNote?.unbackedConfirm, blockedReason: newerProposal !== undefined };
  const canSendInspectionLocally = canSubmitDesignNote({ ...inspectionSubmit, saving: false, available: true });
  const inspectionTextarea = useRef<HTMLTextAreaElement>(null);
  const inspectionSaveNotice = designNote?.context.kind === "inspection" ? designNoteSaveNotice(designNote) : undefined;
  const requiresReload = useContext(WorkspaceReloadContext) !== undefined;
  const canSubmitInspectionNow = canSubmitDesignNote({ ...inspectionSubmit, saving: sendingInspectionQuestion, available: actionAvailability === "available" && !requiresReload });
  const evidence = adoption.state.evidence;
  const finder = evidence !== null && "finder" in evidence ? evidence.finder : undefined;
  const reviewed = finder === undefined ? undefined : adoption.currentReviewFiles(finder);
  const backToFiles = finder === undefined ? undefined : () => adoption.backToReviewFiles(finder);
  const cleanupBack = useRef<HTMLButtonElement>(null);
  const cleanupHeading = useRef<HTMLHeadingElement>(null);
  const recoverCleanupFocus = useFocusOnRemoval(cleanupHeading);
  const openFullDiff = finder === undefined || reviewed === undefined ||
    !adoption.canOpenCandidateDiff(finder.kind, finder.id, finder.commit) ? undefined :
    (opener: HTMLElement) => {
      if (finder.kind === "repair") adoption.openRepairDiff(finder.id, opener);
      else adoption.openCleanupDiff(finder.id, opener);
    };
  const update = workspace.test_repair?.reason.type === "dependency_floor";
  let filePane: React.ReactNode;
  if (evidence?.kind === "repair_file") {
    filePane = <RepairFilePane
      key={JSON.stringify(evidence.file.selected)}
      file={evidence.file}
      source={evidence.source}
      dependencyUpdate={update}
      availability={actionAvailability}
      onClose={backToFiles ?? adoption.closeEvidence}
      onBackToFiles={backToFiles}
      onReopen={adoption.reopenCheckedReview}
      onRetry={adoption.retryCheckedFile}
      onOpenSource={() => void adoption.openRepairSource()}
      onBackToComparison={adoption.showRepairComparison}
      onOpenSavedDiff={adoption.canOpenCandidateDiff("repair", evidence.file.selected.repair_id, evidence.file.selected.candidate_commit)
        ? (opener) => adoption.openRepairDiff(evidence.file.selected.repair_id, opener)
        : undefined}
    />;
  } else if (evidence?.kind === "cleanup_source") {
    const fileKey = JSON.stringify(evidence.selected);
    filePane = <DetailPane key={fileKey} place="side" title={displayFilePath(evidence.selected.path)}
      returnTo={finder === undefined ? "cleanup review" : "files"} onClose={backToFiles ?? adoption.closeEvidence}
      headingRef={cleanupHeading} sourcePositionKey={fileKey}
      back={backToFiles === undefined ? undefined : { onClick: backToFiles, ref: cleanupBack }}>
      <CheckedFileSourceContent read={evidence.source} commit={evidence.baseCommit}
        versionLabel="Migration version before deletion" availability={actionAvailability} focusOnRemoval={recoverCleanupFocus}
        onReopen={adoption.reopenCheckedReview}
        onRetry={() => {
          (cleanupBack.current ?? cleanupHeading.current)?.focus({ preventScroll: true });
          adoption.retryCheckedFile();
        }}
        onOpenSavedDiff={adoption.canOpenCandidateDiff("cleanup", evidence.selected.cleanup_id, evidence.selected.candidate_commit)
          ? (opener) => adoption.openCleanupDiff(evidence.selected.cleanup_id, opener)
          : undefined} />
    </DetailPane>;
  }

  return (
    <>
      <span key={proposalStatusKey} id="proposal-update-status" className="highbay-visually-hidden" role="status" />
      {proposalArrival === undefined ? null : <ProposalArrivalFocus proposalArrival={proposalArrival}
        workspace={workspace} selected={selected} />}
      <PauseBuildDialog build={buildToPause} availability={buildAvailability} onClose={onClosePauseBuild} />
      {evidence?.kind === "output" ? (
        <BaselineOutputPane
          key={adoption.evidenceVersion}
          output={evidence.output}
          opener={evidence.opener}
          fallbackFocus={evidence.fallbackFocus}
          baselineEvidence={baselineEvidenceForOperation(evidence.output.opID, activeRepositoryChecks(workspace), workspace.test_repair)}
          availability={actionAvailability}
          onClose={adoption.closeEvidence}
          onLoadMore={adoption.loadMoreOutput}
          onLoadFailures={() => void adoption.loadBaselineFailures()}
          onOpenFailure={adoption.openBaselineFailure}
          onReadFullOutput={adoption.readFullOutput}
          onReturnToResults={adoption.returnToBaselineFailures}
          onReadSource={() => void adoption.readBaselineSource()}
        />
      ) : null}
      {finder === undefined ? filePane : (
        <ReviewFilesPane key={JSON.stringify([finder.kind, finder.id, finder.commit, finder.checkOpID])}
          title={finder.kind === "cleanup" ? "Files in the cleanup" : update ? "Files in the update" : "Files in the fix"}
          returnTo={finder.kind === "cleanup" ? "cleanup review" : update ? "update review" : "repair review"}
          files={reviewed?.files()} opener={finder.opener} availability={actionAvailability}
          filePane={reviewed === undefined ? undefined : filePane}
          onClose={adoption.closeEvidence} onReopen={adoption.reopenCheckedReview}
          onOpenFile={(path) => adoption.openFileFromReview(finder, path)} onOpenDiff={openFullDiff} />
      )}
      {evidence?.kind === "affected_files" ? (
        <AffectedFilesPane key={affectedFilesKey(evidence.selection)}
          selection={evidence.selection} request={request} actionAvailability={actionAvailability}
          onClose={adoption.closeEvidence} onRecheck={() => void adoption.recheckRepositoryFindings()} />
      ) : null}
      <RepairDiffDialog
        diff={diff}
        dependencyUpdate={update}
        diffProblem={diffProblem}
        canReload={diff.subjectID !== null &&
          (diffProblem !== undefined || adoption.canOpenCandidateDiff(diff.kind, diff.subjectID))}
        availability={actionAvailability}
        onClose={adoption.closeRepairDiff}
        onLoadMore={adoption.loadMoreRepairDiff}
        onReload={adoption.reloadRepairDiff}
        onRetry={adoption.retryRepairDiff}
        onRestore={() => {
          if (diff.subjectID !== null) void adoption.restoreCandidateDiff(diff.kind, diff.subjectID, diff.candidateCommit, diff.checkOpID);
        }}
        onRead={() => {
          if (diff.subjectID !== null) adoption.readRestoredDiff(diff.kind, diff.subjectID, diff.candidateCommit, diff.checkOpID);
        }}
        onRefresh={adoption.refreshDiffReview}
        onOpenFile={(path) => void adoption.openDiffFile(path)}
        onCloseFile={adoption.closeDiffFile}
      />
      <CleanupStoryReportDialog
        report={adoption.state.storyReport}
        availability={actionAvailability}
        onClose={adoption.closeCleanupStoryReport}
        onRetry={adoption.retryCleanupStoryReport}
      />
      <SetAsideDialog selection={setAside} outcome={setAsideOutcome} rows={setAsideOffers.map((offer) => ({ setAside: offer }))}
        availability={buildAvailability} home={home}
        onClose={onCloseSetAside} />
      <CopyRecoveryDialog
        id="highbay-workspace-editable-file"
        title="Copy file path"
        label="Editable file path"
        text={companionState.editablePath?.path}
        opener={companionState.editablePath?.opener}
        onClose={() => { companionState.editablePath = null; onRender(); }}
      />
      {card === undefined || changeUpdates === undefined || latestRevision === undefined ? null : (
        <DesignUpdates
          key={card.change_id}
          changeID={card.change_id}
          revision={latestRevision}
          updates={changeUpdates}
          decisions={selected?.design?.snapshot.request_revision === latestRevision ? selected.design.snapshot.decisions : undefined}
          shownReceipt={shownReceipt?.kind === "update" ? shownReceipt.updateID : undefined}
          open={openedUpdates !== null || addressedUpdate !== undefined}
          selected={selectedUpdate}
          availability={actionAvailability}
          pending={companionState.designUpdatePending}
          error={companionState.designUpdateError}
          onClose={() => {
            companionState.openDesignUpdates = null;
            if (addressedDocument?.design?.kind === "document" && addressedUpdate !== undefined) {
              onNavigate({
                kind: "change",
                id: card.change_id,
                proposal: {
                  revision: addressedDocument.revision, saved: addressedDocument.saved,
                  design: { ...addressedDocument.design, update: undefined },
                },
              }, selected);
            } else onRender();
          }}
          onNavigate={(next) => { companionState.openDesignUpdates = null; onNavigate(next, selected); }}
          onViewVersion={(next) => onNavigate(next, selected)}
          onOpenUpdateLink={(next, updateID) => {
            companionState.openDesignUpdates = null;
            onNavigate(next, selected, { designUpdateReturn: { changeID: card.change_id, updateID } });
          }}
          address={address}
          onForceClose={() => { companionState.openDesignUpdates = null; onRender(); }}
          onCancel={(updateID) => void companion.changeDesignUpdate("cancel_design_update", {
            change_id: card.change_id, update_id: updateID,
          })}
          onResolve={(updateID, resolution) => void companion.changeDesignUpdate("resolve_design_update", {
            change_id: card.change_id, update_id: updateID, resolution,
          })}
          onUndo={(id) => companion.requestDesignAction(card.change_id, latestRevision, "undo", id)}
          onRestore={(revision) => companion.requestDesignAction(card.change_id, latestRevision, "restore", revision)}
        />
      )}
      <ModalDialog
        id="workspace-design-note" open={designNote !== null && (designNote.context.kind === "inspection" || (designNote.closingUnsaved === true && designNote.pendingOpen?.context.kind === "inspection"))}
        title={designNote?.context.kind === "inspection" ? "Ask the Architect" : unconfirmedNotes === 0 ? "Unsaved draft" : designNote?.context.kind === "correction" ? (unconfirmedNotes > 1 ? "Unconfirmed corrections" : "Unconfirmed correction") : (unconfirmedNotes > 1 ? "Unconfirmed requests" : "Unconfirmed request")} availability={actionAvailability}
        dismissible={!sendingInspectionQuestion && !inspectionDeciding}
        onClose={companion.closeDesignNote}
        footer={inspectionDeciding ? undefined : (
          <WorkspaceWriteButton variant="primary" type="submit" form="workspace-design-note-form"
            availability={actionAvailability} busy={sendingInspectionQuestion} disabled={!canSendInspectionLocally}>
            {sendingInspectionQuestion ? "Sending…" : "Send to Architect"}
          </WorkspaceWriteButton>
        )}
      >
        {designNote === null || (designNote.context.kind !== "inspection" && !(designNote.closingUnsaved && designNote.pendingOpen?.context.kind === "inspection")) ? null : (
          <>
            {/* The quoted passage or contract is part of the message the person sends. */}
            <figure className="document-question-included">
              <figcaption id="workspace-design-note-included" className="overview-status">
                {designNote.context.kind !== "inspection" ? (unconfirmedNotes === 0 ? "Unsaved draft on another view" : designNote.context.kind === "correction" ? "Correction on another view" : "Request on another view")
                  : designNote.context.position.kind === "document" ? "Selected passage, included with your message" : "Selected contract, included with your message"}
              </figcaption>
              <blockquote className="document-question-quote message-markdown-quote" tabIndex={0}
                aria-labelledby="workspace-design-note-included">{designNote.subject}</blockquote>
            </figure>
            <span id="proposal-update-dialog-status" className="highbay-visually-hidden" role="status" />
            {newerProposal === undefined ? null : (
              <ProposalVersionNotice onReview={() => {
                if (companion.closeDesignNote()) onNavigate({ kind: "change", id: designNote.changeID, proposal: { revision: newerProposal } });
              }} />
            )}
            <form id="workspace-design-note-form" className="document-question-form" onSubmit={(event) => {
              event.preventDefault();
              if (canSubmitInspectionNow) void companion.sendDesignNote();
            }}>
              <Textarea ref={inspectionTextarea} aria-label={designNote.context.kind === "inspection" ? "Question" : unconfirmedNotes > 0 ? (designNote.context.kind === "correction" ? "Correction text" : "Request text") : "Unsaved draft"} placeholder={designNote.context.kind === "inspection" ? "Write your question" : undefined}
                aria-describedby={designNote.context.kind !== "inspection" ? "workspace-design-note-included" : !designNote.closingUnsaved && inspectionSaveNotice !== undefined
                  ? "workspace-design-note-audience workspace-design-note-included workspace-design-note-save-notice"
                  : "workspace-design-note-audience workspace-design-note-included"}
                value={designNote.words} rows={4} maxLength={3000} readOnly={sendingInspectionQuestion}
                onChange={(event) => companion.draftDesignNote(event.currentTarget.value)}
                onKeyDown={(event) => {
                  if (event.nativeEvent.isComposing) return;
                  if (event.key === "Escape" && !sendingInspectionQuestion) { event.preventDefault(); event.stopPropagation(); companion.closeDesignNote(); }
                  else if ((event.metaKey || event.ctrlKey) && event.key === "Enter") { event.preventDefault(); if (canSubmitInspectionNow) void companion.sendDesignNote(); }
                }} />
              {designNote.context.kind === "inspection" ? <ProjectChannelAudience id="workspace-design-note-audience" notify="Architect and anyone you @mention" /> : null}
              {designNote.error === null ? null : designNote.closingUnsaved
                ? <p className="row-request-help">{designNote.error}</p>
                : <p role="alert" className="workspace-error">{designNote.error}</p>}
              {designNote.closingUnsaved ? (
                <DesignNoteCloseGuard words={designNoteGuardWords(designNote.words, designNote.pendingAttempts)} switching={designNote.pendingOpen !== undefined}
                  unconfirmedCount={unconfirmedNotes} unsavedDraft={designNote.closingDraftUnsaved} isCorrection={designNote.context.kind === "correction"} focusKey={designNote.closePromptTick}
                  onKeep={() => {
                    companion.closeDesignNote("keep");
                    inspectionTextarea.current?.focus({ preventScroll: true });
                  }} onDiscardClose={() => companion.closeDesignNote("confirm")} />
              ) : inspectionSaveNotice === undefined ? null : (
                <p id="workspace-design-note-save-notice" role="status" className="row-request-help">{inspectionSaveNotice}</p>
              )}
            </form>
          </>
        )}
      </ModalDialog>
      {companionState.referenceOpen ? (
        <DetailPane
          place="side"
          title="How Highbay designs your system"
          returnTo="the page you were reading"
          onClose={() => { companionState.referenceOpen = false; onRender(); }}
        >
          <WorkspaceReference snapshot={referenceSnapshot} />
          <div className="workspace-actions">
            <Button variant="ghost" onClick={companion.openSupport}>
              Support info <Icon name="arrow" />
            </Button>
          </div>
        </DetailPane>
      ) : null}
      <SupportInfo
        open={companionState.supportOpen}
        session={session}
        workspace={workspace}
        changes={changes}
        buildStatus={buildStatus}
        traces={companionState.traces}
        refreshing={companionState.supportRefreshing}
        refreshed={companionState.supportRefreshed}
        error={companionState.supportError}
        availability={actionAvailability}
        onClose={() => { companionState.supportOpen = false; onRender(); }}
        onRefresh={() => void companion.readSupport(true)}
      />
      <ModalDialog
        id="highbay-agents-models"
        open={agentsState.modelsOpen}
        title="Models"
        variant="sheet"
        availability={actionAvailability}
        returnFocusTo={() => document.querySelector<HTMLElement>(
          '#highbay-agents[data-state="open"]:not([hidden], [inert]) [role="tab"][aria-selected="true"]',
        ) ?? document.getElementById("highbay-agents-toggle")}
        onClose={agents.closeModels}
      >
        <ModelsView
          team={team}
          roleAttention={roleAttention}
          options={agentsState.options}
          draft={agentsState.modelDraft}
          discoveryError={agentsState.optionsError}
          actionFailure={agentsState.modelActionFailure}
          pendingAction={agentsState.pendingModelAction}
          restartingHandle={agentsState.restartingHandle}
          restartFailure={agentsState.restartFailure?.source === "models" ? agentsState.restartFailure : null}
          refreshing={agentsState.refreshingOptions}
          working={agentsState.pendingModelAction !== null || agentsState.restartRole}
          availability={actionAvailability}
          serviceTitles={serviceTitles}
          singleServiceKey={singleServiceKey}
          onRefresh={agents.refreshPickerOptions}
          onChoice={agents.setModelDraftChoice}
          onSave={agents.saveModelChoice}
          onPermissions={agents.saveModelPermissions}
          onStart={agents.startModelRole}
          onRestart={(role, choice) => void agents.restartTerminal(role, choice)}
          onLimit={agents.setParallelBuilderLimit}
        />
      </ModalDialog>
      {/* The work area's floating notices stack in one column (attention.css). */}
      <div className="workspace-toasts">
        <SetAsideNotices notices={setAsideNotices} home={home} onHome={address.kind === "project"}
          onNavigate={onNavigate} onDismiss={onDismissSetAsideNotice} />
        {agentsState.needsYouOpen ? null : (
        <ArrivalToast
          request={arrivalRequest}
          message={arrivalMessage}
          extraCount={arrivalExtraCount}
          disabled={disabled || disconnected}
          dismissal={arrivalRequest === null ? undefined : agentsState.questionDismissals.get(arrivalRequest.question_id)}
          serviceTitles={serviceTitles}
          singleServiceKey={singleServiceKey}
          onReply={(req) => agents.replyToPersonQuestion(team, req)}
          onDismiss={(questionID) => void agents.dismissQuestion(questionID,
            arrivalRequest?.message === undefined ? undefined : teamMessageRefKey(arrivalRequest.message))}
          onHide={agents.hideArrivalToast}
          onOpenTray={() => agents.setNeedsYouOpen(true)}
        />
        )}
      </div>
      <QuickMessagePopover
        open={agentsState.quickMessageOpen}
        stage={quickStage}
        roles={team.roles}
        working={working}
        words={agentsState.channelDraft.words}
        recipient={agentsState.channelDraft.recipient}
        reply={quickReplyTo === undefined ? undefined : {
          message: quickParent !== undefined && showsChannelMessage(quickParent, agentsState.personQuestionMessageKeys)
            ? quickParent : undefined,
          onRead: (message) => agents.focusChannelMessage(message.id),
          cancel: agents.cancelChannelReply,
        }}
        busy={agentsState.sendingMessage}
        actionAvailability={actionAvailability}
        error={agentsState.channelError}
        tracker={deliveryTracker}
        offline={disconnected}
        serviceTitles={serviceTitles}
        singleServiceKey={singleServiceKey}
        onClose={agents.closeQuickMessage}
        onWords={agents.setChannelWords}
        onRecipient={agents.setChannelRecipient}
        onSend={() => void agents.sendChannelMessage()}
        onOpenChannel={agents.openChannel}
        startRole={deliveryStart}
      />
      <WorkspaceActivity
        address={address}
        stage={stage}
        displayedChangeID={displayedChangeID}
        observed={backgroundWork}
        stageAgents={stageAgents}
        showAgents={showAgents}
        agentsAttention={agentsAttention}
        agentsWorking={agentsWorking}
        working={working}
        answerHandoff={answerHandoff}
        workspace={workspace}
        delivery={backgroundDelivery}
        changes={changes}
        serviceTitles={serviceTitles}
        singleServiceKey={singleServiceKey}
        agents={agents}
        disabled={disabled || disconnected}
        disconnected={disconnected}
        onNavigate={onNavigate}
        channel={(
          <ProjectChannel
            conversation={agentsState.conversation}
            team={team}
            serviceTitles={serviceTitles}
            singleServiceKey={singleServiceKey}
            onTerminal={agents.openTerminal}
            startRole={deliveryStart}
            words={agentsState.channelDraft.words}
            files={agentsState.channelFiles}
            focusSeq={agentsState.focusComposerSeq}
            focusMessageID={agentsState.focusMessageID}
            focusMessageSeq={agentsState.focusMessageSeq}
            waitingMessageKeys={waitingMessageKeys}
            personQuestionMessageKeys={agentsState.personQuestionMessageKeys}
            personQuestionByRefKey={personQuestionByRefKey}
            questionDismissals={agentsState.questionDismissals}
            announceDismissalFailures={channelVisible && !agentsState.needsYouOpen}
            onDismissQuestion={(questionID) => void agents.dismissQuestion(questionID)}
            deliveryTracker={deliveryTracker}
            offline={disconnected}
            readingPosition={agentsState.channelReading}
            onRememberReading={agents.rememberChannelReading}
            unreadCount={agents.unreadIn(agentsState.conversation?.messages ?? [])}
            onRead={agents.markRead}
            busy={agentsState.sendingMessage}
            disabled={disabled || agentsState.channelReadError !== null}
            message={agentsState.channelError}
            readError={agentsState.channelReadError}
            onRefresh={agents.forceChannelRefresh}
            replyTo={agentsState.channelDraft.replyTo}
            draftNotice={agentsState.channelDraftNotice}
            replyChoice={agentsState.channelReplyChoice}
            onCancelReply={agents.cancelChannelReply}
            onReplyMessage={(entry, name) => agents.replyToMessage(entry, team.roles, name)}
            onConsumeMoveDraftFocus={agents.consumeMoveDraftFocus}
            onMoveDraft={agents.moveChannelDraftToReply}
            onDismissReplyChoice={agents.dismissChannelReplyChoice}
            onOpenVerificationLine={openVerificationLine}
            recipient={agentsState.channelDraft.recipient}
            onRecipient={agents.setChannelRecipient}
            onFiles={agents.setChannelFiles}
            onWords={agents.setChannelWords}
            onSend={() => void agents.sendChannelMessage()}
          />
        )}
        terminals={(
          <WorkspaceTerminals
            roles={team.roles}
            roleAttention={roleAttention}
            agents={agents}
            working={working}
            changes={changes}
            disabled={disabled}
            serviceTitles={serviceTitles}
            singleServiceKey={singleServiceKey}
          />
        )}
      />
    </>
  );
}

// WorkspaceTerminals shows one exact terminal and switches among the whole team.
function WorkspaceTerminals({
  roles, roleAttention, agents, working, changes, disabled, serviceTitles, singleServiceKey,
}: Pick<WorkspaceOverlaysProps, "agents" | "working" | "changes" | "serviceTitles" | "singleServiceKey"> & {
  roles: readonly TeamRoleState[];
  roleAttention: RoleAttentionMap;
  disabled: boolean;
}) {
  const switcher = React.useRef<HTMLButtonElement>(null);
  const agentsState = agents.state;
  const terminalRole = roles.find((item) => item.handle === agentsState.terminal?.handle);
  if (terminalRole === undefined) return null;
  const eligibleTerminals = roles.filter((item) => item.handle === terminalRole.handle || canInspectTerminal(item));
  if (!eligibleTerminals.some((item) => item.handle === terminalRole.handle)) eligibleTerminals.push(terminalRole);
  const name = formatSenderName(terminalRole.role, terminalRole.service_key, serviceTitles, singleServiceKey);
  const configurableRole = isConfigurableAgentRole(terminalRole.role) ? terminalRole.role : undefined;
  const startFailure = agentsState.modelActionFailure;
  const startError = !terminalRole.has_terminal && !agentStartResolved(terminalRole) && !agentsState.modelsOpen &&
    startFailure !== null && matchesStart(startFailure.target, terminalRole.role, terminalRole.service_key)
    ? `Couldn't start ${name}. ${startFailure.message}` : undefined;
  const restartError = agentsState.restartFailure?.source === "workspace" && agentsState.restartFailure.handle === terminalRole.handle
    ? agentsState.restartFailure.message : undefined;
  return (
    <section className="workspace-terminal" aria-label={name + " terminal"}>
      <TerminalPane
        key={terminalRole.handle}
        role={terminalRole.role}
        roleState={terminalRole}
        working={working.has(terminalRole.handle)}
        roleAttention={roleAttention}
        changes={changes}
        autoFocus={agentsState.focusTerminalHandle === terminalRole.handle}
        restartSeq={agentsState.terminalRevisions.get(terminalRole.handle) ?? 0}
        disabled={disabled}
        restarting={agentsState.restartingHandle === terminalRole.handle}
        starting={matchesStart(agentsState.pendingModelAction, terminalRole.role, terminalRole.service_key)}
        startPending={agentsState.pendingModelAction !== null}
        showPaneLabel
        labelledByTab={false}
        toolbarError={startError ?? restartError}
        showEscapeHint
        dockControls={{
          navigation: <>
            <LinkButton id="highbay-terminal-back" variant="text" onClick={agents.returnToAgents}>← All agents</LinkButton>
            {eligibleTerminals.length < 2 ? <strong title={name}>{name}</strong> : (
              <Select size="sm" aria-label="Switch terminal" triggerRef={switcher} value={terminalRole.handle}
                options={eligibleTerminals.map((item) => ({ value: item.handle,
                  label: formatSenderName(item.role, item.service_key, serviceTitles, singleServiceKey) }))}
                onValueChange={(handle) => {
                  const role = eligibleTerminals.find((item) => item.handle === handle);
                  if (role !== undefined) agents.openTerminal(role, switcher.current ?? undefined);
                }} />
            )}
          </>,
          resize: <Button variant="secondary" data-terminal-size="" aria-label={agentsState.terminalExpanded ? "Restore terminal" : "Expand terminal"}
            title={agentsState.terminalExpanded ? "Restore terminal" : "Expand terminal"}
            onClick={agents.toggleTerminalSize}>
            <Icon name={agentsState.terminalExpanded ? "restore" : "maximize"} />
            <span>{agentsState.terminalExpanded ? "Restore" : "Expand"}</span>
          </Button>,
        }}
        onConsumeAutoFocus={() => agents.consumeTerminalAutoFocus(terminalRole.handle)}
        onCreateTicket={(_, signal) => agents.createTerminalTicket(terminalRole, signal)}
        onStart={configurableRole === undefined ? undefined : () => void agents.startModelRole(configurableRole, terminalRole.service_key)}
        onRestart={configurableRole === undefined ? undefined : () => void agents.restartTerminal(terminalRole)}
        onFocusEscape={() => document.getElementById("highbay-terminal-back")?.focus()}
      />
    </section>
  );
}

export interface WorkspaceNeedsYouTrayProps {
  workspace: WorkspaceOverview;
  changes: readonly { change_id: string; summary: string }[];
  disconnected: boolean;
  disabled: boolean;
  showChannelLink: boolean;
  serviceTitles: ReadonlyMap<string, string>;
  singleServiceKey: string | undefined;
  agents: AgentsController;
  onNavigate: (next: WorkspaceAddress, content?: SelectedChangeContent | null, options?: WorkspaceNavigationOptions) => void;
  onRefresh: () => void;
}

// WorkspaceNeedsYouTray binds the top-bar Needs you popover tray to the saved
// workspace attention queue and AgentsController without duplicating wiring.
export function WorkspaceNeedsYouTray({
  workspace, changes, disconnected, disabled, showChannelLink, serviceTitles, singleServiceKey,
  agents, onNavigate, onRefresh,
}: WorkspaceNeedsYouTrayProps) {
  const { team, waiting, unreadable } = workspace;
  return (
    <NeedsYouTray
      open={agents.state.needsYouOpen}
      onOpenChange={agents.setNeedsYouOpen}
      waiting={waiting}
      changes={changes} designing={workspace.designing} activity={workspace.activity}
      build={workspace.open_build}
      unreadable={unreadable}
      roles={team.roles}
      messages={agents.mergedMessages(team)}
      statusUnknown={unreadable.length > 0}
      disconnected={disconnected}
      disabled={disabled}
      showChannelLink={showChannelLink}
      serviceTitles={serviceTitles}
      singleServiceKey={singleServiceKey}
      questionDismissals={agents.state.questionDismissals}
      onNavigate={(next, proposal) => onNavigate(next, null, { arrival: proposalReviewArrival(proposal) })}
      onOpenAgent={agents.openTerminal}
      onFocusAgent={(role, id) => agents.focusAgentInChannel(role, id, team.recent_messages)}
      onOpenRecovery={agents.focusActivityRole}
      onOpenWorkingCopyReview={agents.focusWorkingCopyReview}
      onOpenChannel={(id) => id === undefined ? agents.openChannel() : agents.focusChannelMessage(id)}
      onReplyPersonQuestion={(req) => agents.replyToPersonQuestion(team, req)}
      onDismissQuestion={(questionID) => void agents.dismissQuestion(questionID)}
      onRetry={onRefresh}
    />
  );
}

// keepFocusedNoticeVisible adjusts only #highbay-workspace-notices's local
// scroll offset when a viewport or dock resize clips a focused notice control
// that was already visible inside it, leaving page/stage scroll, tall focused
// blocks (such as the unsent-text <pre>), and manual scrolling untouched.
function keepFocusedNoticeVisible(host: HTMLElement): () => void {
  const focusMargin = 8;
  let focusedVisible: HTMLElement | null = null;
  let lastWidth = host.clientWidth;
  let lastHeight = host.clientHeight;

  const visibleInHost = (element: HTMLElement): boolean => {
    const hostRect = host.getBoundingClientRect();
    const rect = element.getBoundingClientRect();
    if (hostRect.height <= 0 || rect.height <= 0 || rect.height > hostRect.height) return false;
    return rect.top >= hostRect.top - 1 && rect.bottom <= hostRect.bottom + 1;
  };

  const syncFocusVisibility = () => {
    const active = document.activeElement;
    focusedVisible = active instanceof HTMLElement && host.contains(active) && visibleInHost(active)
      ? active
      : null;
  };

  const onFocusIn = () => {
    lastWidth = host.clientWidth;
    lastHeight = host.clientHeight;
    syncFocusVisibility();
  };

  const onFocusOut = () => {
    focusedVisible = null;
  };

  const onScroll = () => {
    // Ignore layout-clamped scroll events emitted while the notices box is
    // resizing; onResize decides whether the previously visible control stays
    // in view.
    if (host.clientWidth !== lastWidth || host.clientHeight !== lastHeight) return;
    syncFocusVisibility();
  };

  const onResize = () => {
    const width = host.clientWidth;
    const height = host.clientHeight;
    const resized = width !== lastWidth || height !== lastHeight;
    lastWidth = width;
    lastHeight = height;
    if (!resized) return;
    const target = focusedVisible;
    if (target === null || document.activeElement !== target || !host.contains(target)) {
      syncFocusVisibility();
      return;
    }
    if (host.scrollHeight > host.clientHeight && getComputedStyle(host).overflowY !== "visible") {
      const hostRect = host.getBoundingClientRect();
      const rect = target.getBoundingClientRect();
      if (rect.height > 0 && rect.height <= hostRect.height) {
        const inset = Math.min(focusMargin, Math.max(0, (hostRect.height - rect.height) / 2));
        const maxScroll = Math.max(0, host.scrollHeight - host.clientHeight);
        if (rect.bottom > hostRect.bottom) {
          host.scrollTop = Math.min(maxScroll, host.scrollTop + rect.bottom - (hostRect.bottom - inset));
        } else if (rect.top < hostRect.top) {
          host.scrollTop = Math.max(0, host.scrollTop - ((hostRect.top + inset) - rect.top));
        }
      }
    }
    syncFocusVisibility();
  };

  syncFocusVisibility();
  const observer = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(onResize);
  observer?.observe(host);
  host.addEventListener("focusin", onFocusIn);
  host.addEventListener("focusout", onFocusOut);
  host.addEventListener("scroll", onScroll, { passive: true });
  return () => {
    observer?.disconnect();
    host.removeEventListener("focusin", onFocusIn);
    host.removeEventListener("focusout", onFocusOut);
    host.removeEventListener("scroll", onScroll);
  };
}
