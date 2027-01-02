// The Highbay workspace opens its browser session and follows the saved project.
import "./zod-jitless";
import React from "react";
import { createPortal } from "react-dom";
import { buildBarStatus, buildHeading, buildStageStatus } from "./features/build/build-model";
import type { PausableBuild } from "./features/build/build-view";
import { workspaceReload } from "./features/project/update-view";
import { unsentProposalAnswers } from "./features/proposal/proposal-answer-drafts";
import { canOfferAgreementAction } from "./features/proposal/proposal-architecture";
import { ProposalActionMessage } from "./features/proposal/proposal-agreement";
import { keepDocumentDrafts } from "./features/inspect/document-drafts";
import {
  AgreedDiagramExportContext, Button, ChangeHeader, DesignNoteEditorScope, ExternalBranchRecoveryLink, WorkspaceBar, WorkspaceReloadContext,
  isReturningToDesignReading, resetWorkspaceScroll, workspaceWriteAvailability,
} from "./ui";
import { ProjectTabsHeader } from "./features/project/project-view";
import { personReplyKey } from "./features/agents/message-draft";
import { RespondPane } from "./features/respond/respond-pane";
import { hasAgentAttentionWaiting, hasLiveManagedWork } from "./domain/roles";
import { selectStageActivity } from "./workspace-stage-activity";
import { activeRepositoryChecks, isUnblockedNewWorkspace } from "./domain/adoption";
import type { AgentModels } from "./domain/launch-choices";
import { designReloadNotice, type SubjectReadError } from "./domain/subject-read";
import {
  changeRevisionKey, workspaceURL,
  type AnswerReceiptAddress, type WorkspaceAddress,
} from "./domain/journey";
import type { ChangeBuild, Operations, StudioSnapshot, TestFindings, WorkspaceOverview } from "./types";
import { replyUnconfirmed } from "./transport";
import { createAdoptionController, workspaceAfterDiscard } from "./workspace-adoption-controller";
import { createAgentSurfaces } from "./workspace-agent-surfaces";
import { createSetAsideController } from "./workspace-set-aside-controller";
import { createBriefController } from "./workspace-brief-controller";
import { createProposalAgreement } from "./workspace-agreement-review";
import { createProposalReplyChecks } from "./workspace-proposal-replies";
import { admissionNotice, buildErrorNotice, designBuildRecovery, visibleAddition, type BuildAdmissionNotice, type BuildErrorNotice, type ProposalActionNotice } from "./workspace-build-admission";
import { keptPressNotice, placePressNotice, pressNotice, pressNoticeText, settlesFromRead, supersededPrepareConflict, type BuildPressNotice } from "./workspace-build-unconfirmed";
import { buildWorkspaceAgreementLists, checksBuild, hasMissingAgreementTitle, setAsideOffers } from "./workspace-build-agreements";
import { createCompanionController } from "./workspace-companion-controller";
import { createCurrentDesignReader } from "./workspace-current-design";
import { createWorkspaceDraftRecovery } from "./workspace-draft-recovery";
import { announceProposalUpdate, WorkspaceNeedsYouTray, WorkspaceNotices, WorkspaceOverlays } from "./workspace-overlays";
import { createReviewOpenState } from "./workspace-review";
import { clearProposalAnswer, editProposalAnswer, hasUnsentProposalDraft, proposalAnswerEditTarget, readAddressedProposalAnswer,
  type StoredProposalAnswer, type SubmittedAnswerDraft } from "./domain/proposal-answer-storage";
import {
  addressForBuildTarget, browserPause, buildRunActionState, buildVerdictAddress,
  completedProposalArrival, readBookmarkedVerdict, readOpenBuild, readSelectedChange,
  selectedDesignRevisionFor, showsOpenBuild, stageScrollKey,
  verdictAgreementFor, verdictRunKey,
  workspaceStageAddressesFor, workspaceStageFor,
  type BuildOperation,
  type ProposalArrival, type SelectedChangeContent, type VerdictRead,
} from "./workspace-route";
import { bootstrapViewsPage, type WorkspacePageElements } from "./workspace-bootstrap";
import type { SessionController, SessionControllerHost } from "./workspace-session-controller";
import { addressFromReadingEntry, createWorkspaceNavigation, latestFromEarlierProposal, replaceFollowedProposalAddress } from "./workspace-navigation";
import { listenForPageEvents } from "./workspace-page-events";
import { WorkspaceStageBody } from "./workspace-stage-body";
import { CopyUpdateReviews, openBuildExit } from "./workspace-copy-updates";
import { createVerdictActions, type MergeNotice } from "./workspace-verdict-actions";
import { createPlacementActions } from "./workspace-placement-actions";
import { confirmServerContact, loseServerContact, noteServerAnswer } from "./server-contact";
import type { AnswerHandoff } from "./workspace-activity";

const waitRetryMS = 4000;

// openWorkspace keeps draft owners and editors across credentials for this project.
function openWorkspace(
  sessionCtrl: SessionController, draftScope: string,
  { root, view, status, notices, viewRoot }: WorkspacePageElements,
): SessionControllerHost {
  let address = addressFromReadingEntry();
  let visit = 0;
  const review = createReviewOpenState(render);
  let lastScrollKey: string | null = null;
  let workspace: WorkspaceOverview | null = null;
  let buildDetails: ChangeBuild["build"] | null = null;
  let buildDesign: { targetID: string; snapshot: StudioSnapshot } | null = null;
  let testFindings: TestFindings | null = null;
  let testFindingsError: string | undefined;
  let pendingBuild: BuildOperation | undefined;
  let buildError: BuildErrorNotice | undefined;
  let buildPress: BuildPressNotice | undefined;
  let buildAdmission: BuildAdmissionNotice | undefined;
  let buildToPause: PausableBuild | undefined;
  let verdictRead: VerdictRead | null = null;
  let verdictError: string | null = null;
  let mergeNotice: MergeNotice | undefined;
  let selected: SelectedChangeContent | null = null;
  let readError: { message: string; workspaceReplaced?: boolean } | null = null;
  let subjectError: SubjectReadError | null = null;
  let proposalError: ProposalActionNotice | null = null;
  let proposalPending = false;
  let agreementAction: { visit: number; phase: "saving" | "adding" } | undefined;
  let answerHandoff: AnswerHandoff | undefined;
  let proposalArrival: ProposalArrival | undefined;
  let answerDraft: { key: string; value: StoredProposalAnswer } | null = null;
  let reconnecting = false;
  let refreshRequest: { address: WorkspaceAddress; controller: AbortController; result: Promise<boolean | "outdated"> } | null = null;
  let followRequest: AbortController | null = null;
  // readOnReturn makes follow read the page before its next wait once the tab is shown again.
  let readOnReturn = false;
  let buildLaunchDraft: { revision: string; choices: AgentModels } | null = null;

  const request = sessionCtrl.request;
  const currentDesign = createCurrentDesignReader(request, () => render(true));
  // reconnect keeps the last confirmed check report visible until a fresh read succeeds.
  const reconnect = (error: typeof readError) => { reconnecting = true; readError = error; loseServerContact(); };
  const canAct = () => sessionCtrl.isActive() && !reconnecting;
  const canSendChanges = () => canAct() && !sessionCtrl.state.buildChanged;
  // workspaceActions is what repository actions and a request's Start or notice share.
  const workspaceActions = {
    request,
    refresh: () => refresh(false, "workspace"),
    rereadAfterAction: () => readPage(false, "workspace"),
    render,
    canAct,
    visit: () => visit,
    announceStatus: (text: string) => { status.textContent = text; },
  };
  const adoption = createAdoptionController({
    ...workspaceActions, repositoryWork: { workspace: () => workspace, navigate: (target) => navigate(target) },
    acceptDiscard: (attempt) => { workspace = workspaceAfterDiscard(workspace, attempt); },
    acceptDiscardRemoval: (retentionID) => {
      if (workspace !== null) workspace = { ...workspace,
        discarded_repairs: workspace.discarded_repairs.filter((copy) => copy.retention_id !== retentionID),
      };
    },
    closeReference: () => { companion.state.referenceOpen = false; },
    getCheckedReviews: () => ({ repair: workspace?.test_repair, cleanup: workspace?.migration?.cleanup }),
    getAdoption: () => activeRepositoryChecks(workspace),
    getTesterCheckRecovery: () => workspace?.tester_check_recovery,
  });
  const { agents, response } = createAgentSurfaces({ draftScope, request, refresh, render,
    canAct: canSendChanges, isSessionActive: sessionCtrl.isActive }, view, () => workspace);
  const brief = createBriefController({
    ...workspaceActions,
    draftScope,
    needsReload: () => sessionCtrl.state.buildChanged,
    onBriefAccepted: (accepted) => navigate({ kind: "change", id: accepted.change_id }, { brief: accepted }),
    onBriefUpdated: (updated) => {
      if (selected?.brief.change_id === updated.change_id) {
        selected = { ...selected, brief: updated };
        render();
      }
    },
    getTeam: () => workspace?.team,
    getAdoption: () => workspace?.adoption,
    getMigrationRecovery: () => workspace?.migration?.recovery,
    adoption,
    agents,
  });
  const companion = createCompanionController({
    draftScope, request, refresh,
    refreshDesign: async () => {
      const updated = await refresh();
      await currentDesign.settled();
      return updated ? currentDesign.state.snapshot : null;
    },
    render, canAct: canSendChanges, readError: () => readError?.message ?? null,
    announceStatus: (text) => { status.textContent = text; },
    address: () => address,
    navigateDesignNote: (next) => navigate(next, selected?.brief.change_id === (next.kind === "change" ? next.id : undefined) ? selected : null),
    agents,
  });
  const documentDrafts = keepDocumentDrafts({
    draftScope,
    submit: (input) => request("submit_design_update", input),
    available: canSendChanges,
    changed: render,
    refresh: () => { void refresh(); },
  });
  const placement = createPlacementActions({ ...workspaceActions, session: () => sessionCtrl.isActive() ? sessionCtrl.state.session : null,
    address: () => address, followDeferred: (next, arrival) => navigate(next, null, { arrival }) });
  const proposalActionPending = () => proposalPending || placement.deferring();
  const setAsides = createSetAsideController({
    request, refresh: () => refresh(), render, navigate: (next) => navigate(next),
    session: () => sessionCtrl.state.session, isSessionActive: sessionCtrl.isActive, workspace: () => workspace,
    claimBuildOperation: (action) => {
      if (pendingBuild !== undefined || !canSendChanges()) return false;
      pendingBuild = action;
      buildError = undefined;
      buildPress = undefined;
      return true;
    },
    releaseBuildOperation: () => { pendingBuild = undefined; },
  });

  const drafts = createWorkspaceDraftRecovery({
    draftScope, brief, agents, companion, documents: documentDrafts,
    proposal: () => ({ address, revision: selected?.design?.revision.request_revision, focused: answerDraft }),
    reload: sessionCtrl.reloadPage, render,
  });

  const { navigate, replaceAddress, onPopState } = createWorkspaceNavigation({
    getAddress: () => address,
    setAddress: (next) => {
      visit++;
      proposalAgreement.move(next);
      setAsides.state.opening = undefined;
      if (answerDraft?.value.saveProblem === "clear_changed") answerDraft = null;
      currentDesign.selectionChanged(address.kind === "project-design", next.kind === "project-design");
      adoption.followAddress(workspaceURL(address), workspaceURL(next), showsOpenBuild(next, workspace?.open_build));
      address = next;
    },
    setSelected: (content) => { selected = content; },
    getMergedDesign: () => currentDesign.state.snapshot,
    clearAnswerHandoff: () => { answerHandoff = undefined; },
    setProposalArrival: (arrival) => { proposalArrival = arrival; },
    clearMergeNotice: () => { mergeNotice = undefined; },
    clearNavigationErrors: () => {
      verdictError = null;
      verdictActions.clear();
      subjectError = null;
      proposalError = null;
      buildError = undefined;
      buildPress = undefined;
    },
    clearRequestErrors: () => brief.clearRequestErrors(),
    resetCompanionSession: (returnToUpdate) => companion.resetSession(returnToUpdate),
    focusStage: () => view.focus(),
    render: () => render(),
    refresh: () => { void refresh(); },
  });
  const verdictActions = createVerdictActions({
    request, refresh: () => refresh(), render, canAct: canSendChanges, getAddress: () => address, navigate,
    getVerdict: () => verdictError === null ? verdictRead : null,
    getWorkspace: () => workspace,
    showMerged: (notice) => { mergeNotice = notice; },
  });
  const proposalAgreement = createProposalAgreement({
    request, refresh: () => refresh(true), render: () => render(true),
    current: () => ({ visit, address, selected, openBuild: workspace?.open_build, readFailed: subjectError !== null || reconnecting }),
    canStart: () => !proposalActionPending() && pendingBuild === undefined && canSendChanges(),
    start: (payload, addTo) => {
      if (addTo !== undefined && address.kind === "change" && !address.discover && address.proposal === undefined) {
        // Pin an open proposal so the same bare link cannot turn into Build.
        address = { ...address, proposal: { revision: payload.request_revision } };
        replaceFollowedProposalAddress(address);
      }
      const owner = sessionCtrl.state.session;
      proposalPending = true;
      agreementAction = { visit, phase: "saving" };
      return {
        active: () => sessionCtrl.state.session === owner && sessionCtrl.isActive(),
        from: addTo === undefined ? view.querySelector(".stage-lead")?.getBoundingClientRect() : undefined,
      };
    },
    adding: (at) => { agreementAction = { visit: at, phase: "adding" }; },
    finish: () => { proposalPending = false; agreementAction = undefined; },
    add: (payload, at) => updateBuild({ operation: "add_to_build", payload }, at),
    navigate: (next, arrival) => navigate(next, null, { arrival }),
    showError: (notice) => { proposalError = notice; },
  });
  const proposalReplies = createProposalReplyChecks({
    request, current: () => ({ address, selected, openBuild: workspace?.open_build }), refresh: () => refresh(true),
    stagePosition: () => view.querySelector(".stage-lead")?.getBoundingClientRect(),
    navigate: (next, arrival) => navigate(next, null, { arrival }),
    acceptAnswer: async (changeID, revision, receipt, draft) => {
      const cleared = clearProposalAnswer(draft);
      if (answerDraft?.key === draft.key && (cleared === "cleared" || answerDraft.value.stored === draft.stored)) answerDraft = null;
      await openAnswerReceipt(changeID, revision, receipt, undefined, receipt.kind === "update" ? receipt.updateID : undefined);
    },
  });
  // refresh answers whether the page now shows a new read (readPage).
  async function refresh(preserveStage = false, scope: "address" | "workspace" = "address"): Promise<boolean> {
    return await readPage(preserveStage, scope) === true;
  }

  // readPage reads the workspace and the open page again. It answers true when the page shows
  // that read, "outdated" when the server's parts changed between them (follow reads them
  // anew), and false when the read failed, was stopped, or the session ended.
  async function readPage(preserveStage: boolean, scope: "address" | "workspace"): Promise<boolean | "outdated"> {
    if (!sessionCtrl.isActive()) return false;
    const session = sessionCtrl.state.session;
    const current = address;
    refreshRequest?.controller.abort();
    const controller = new AbortController();
    let read = { address: current, controller, result: refreshOnce(current, controller, preserveStage) };
    refreshRequest = read;
    let updated = await read.result;
    // Repository actions affect every address: their read follows a newer read on this page or the one just opened.
    // refreshOnce answers "outdated" when the server changed between its parts: no lost contact, follow reads it anew.
    while (updated !== true && sessionCtrl.state.session === session && sessionCtrl.isActive() &&
      refreshRequest !== null && refreshRequest !== read &&
      (scope === "workspace" || (read.controller.signal.aborted && address === current && refreshRequest.address === current))) {
      read = refreshRequest;
      updated = await read.result;
    }
    const sameSession = sessionCtrl.state.session === session && sessionCtrl.isActive();
    if (updated === false && scope === "workspace" && sameSession) reconnect(readError);
    if (!sameSession) return false;
    if (updated === "outdated") return "outdated";
    return updated === true && (scope === "workspace" || address === read.address);
  }

  function editingProposal(current: WorkspaceAddress): boolean {
    if (current.kind !== "change" || current.proposal === undefined) return false;
    return proposalActionPending() || (selected?.brief.change_id === current.id && selected.newerProposal !== undefined) ||
      hasUnsentProposalDraft(draftScope, current, answerDraft) ||
      (companion.state.designNote?.changeID === current.id) ||
      Boolean(document.activeElement?.closest(".ui-question-card")) ||
      (current.proposal.design?.kind === "document" &&
        (document.activeElement?.matches("textarea[data-document-offset]") ||
          documentDrafts.hasUnsent(current.id, current.proposal.design.file)));
  }

  async function refreshOnce(current: WorkspaceAddress, controller: AbortController, preserveStage: boolean): Promise<boolean | "outdated"> {
    const overview = await request("get_workspace", {}, controller.signal);
    if (controller.signal.aborted) return false;
    if (!overview.ok) {
      if (overview.kind !== "session") reconnect({ message: overview.message, workspaceReplaced: overview.body?.name === "workspace_replaced" });
      render();
      return false;
    }
    const latest = overview.result;
    // The workspace answered: the server is there while the open page loads.
    noteServerAnswer();
    sessionCtrl.observeWorkspace(latest.version);
    // Every read can confirm a Set aside whose reply was lost.
    setAsides.observe(latest);
    if (current.kind === "project-design") {
      companion.followCommit(latest.current_design_source?.commit);
      currentDesign.observe(latest.current_design_source);
      if (workspace === null) { workspace = latest; render(); }
    }
    const activity = latest.conversation_activity;
    if (!await agents.refreshConversationIfNeeded(latest.team, latest.waiting, controller.signal, activity, current)) return false;

    const openBuild = latest.open_build;
    const showsBuild = showsOpenBuild(current, openBuild);
    let refreshedCard = false;
    if (showsBuild && openBuild !== undefined) {
      const loaded = await readOpenBuild(openBuild, buildDesign, controller.signal, request);
      if (loaded.aborted) return false;
      buildDetails = loaded.buildDetails;
      buildDesign = loaded.buildDesign;
      testFindings = loaded.testFindings;
      testFindingsError = loaded.testFindingsError;
      subjectError = loaded.subjectError === null ? null : { message: loaded.subjectError };
    } else if (current.kind === "verdict") {
      const read = await readBookmarkedVerdict(current, controller.signal, request, latest);
      if (!read.ok) {
        if (read.aborted) return false;
        verdictError = read.error ?? null;
      } else {
        verdictRead = read.read;
        verdictError = null;
      }
      const trialResult = current.tab === "try" && read.ok ? read.read.result : undefined;
      if (!await companion.refreshLiveTrial(trialResult, controller.signal)) return false;
    } else {
      if (!await companion.refreshLiveTrial(undefined, controller.signal)) return false;
      if (current.kind === "change" && !showsBuild && agreementAction?.visit !== visit) {
        const read = await readSelectedChange(current, latest, selected, controller.signal, request, {
          editingProposal,
          returningToDesignReading: isReturningToDesignReading,
          observeUpdates: (changeID, items) => documentDrafts.observe(changeID, items),
        });
        if (read.kind === "aborted") return false;
        if (read.kind === "outdated") { if (read.selected !== undefined) { selected = read.selected; render(); } return "outdated"; }
        if (read.kind === "retry") {
          // Keep the last workspace version so follow retries the card and design together.
          reconnect({ message: read.message });
          render();
          return false;
        }
        if (read.kind === "verdict") {
          workspace = latest;
          navigate({ kind: "verdict", id: read.changeID, runID: read.runID });
          return false;
        }
        announceProposalUpdate(selected, read.selected);
        if (read.selected !== undefined) { selected = read.selected; refreshedCard = read.selected.card !== undefined; }
        subjectError = read.subjectError;
        if (read.followAddress !== undefined) {
          address = read.followAddress;
          if (refreshRequest?.controller === controller) refreshRequest.address = address;
          replaceFollowedProposalAddress(address);
        }
        if (read.subjectError === null && read.selected !== undefined) proposalAgreement.observe(read.selected, address);
      }
    }
    if (controller.signal.aborted) return false;
    workspace = latest;
    placement.observe(latest);
    buildPress = keptPressNotice(buildPress, latest, buildDetails); // An unknown press outcome ends at the read that settles it.
    if (buildAdmission !== undefined && pendingBuild?.payload !== buildAdmission.request &&
        visibleAddition(buildAdmission.request, latest.open_build, undefined)) buildAdmission = undefined;
    adoption.reconcileWorkspace(activeRepositoryChecks(latest), latest.test_repair, latest.migration?.cleanup, latest.tester_check_recovery);
    adoption.reconcileOpenBuild(latest.open_build);
    agents.reconcileRoles(latest.team.roles, latest.waiting);
    if (refreshedCard && selected?.card?.design_updates !== undefined) companion.reconcileDesignUpdates(selected.card.change_id, selected.card.design_updates.items);
    reconnecting = false;
    response.sync(latest);
    confirmServerContact(latest);
    readError = null;
    documentDrafts.resume();
    render(preserveStage || address !== current);
    if (agents.state.waitingForInstalledChoices &&
        (current.kind === "project" || canOfferAgreementAction(selected?.design?.snapshot.agreement))) {
      void agents.refreshInstalledChoices();
    }
    return true;
  }

  // updateBuild records the result and follows it only for the visit that submitted the action.
  async function updateBuild(action: BuildOperation, startedAt = visit) {
    if (pendingBuild !== undefined || !sessionCtrl.isActive() || sessionCtrl.state.buildChanged ||
        (reconnecting && agreementAction === undefined)) return;
    pendingBuild = action;
    buildError = undefined;
    buildPress = undefined;
    if (action.operation === "restore_set_aside_change") {
      try {
        await placement.restore(action.payload);
      } finally {
        if (pendingBuild === action) { pendingBuild = undefined; render(); }
      }
      return;
    }
    const pressedOn = workspace, pressedBuild = buildDetails;
    const owner = sessionCtrl.state.session;
    const { operation, payload } = action;
    const add = action.operation === "add_to_build" ? action.payload : undefined;
    const fromAgreement = add !== undefined && (agreementAction?.visit === startedAt || buildAdmission?.request === add);
    render();
    const updated = await request(operation, payload);
    const unconfirmed = settlesFromRead(action, updated);
    const refreshed = updated.ok || updated.status === 409 || unconfirmed || (add !== undefined && updated.kind !== "session")
      ? await refresh(add !== undefined) : false;
    if (owner === sessionCtrl.state.session && sessionCtrl.isActive()) {
      const sameVisit = visit === startedAt;
      const open = workspace?.open_build;
      const accepted = updated.ok && updated.result !== undefined && "target" in updated.result ? updated.result.target : undefined;
      if (add !== undefined) {
        const live = refreshed && (updated.ok || updated.body === undefined)
          ? visibleAddition(add, open, accepted) : undefined;
        if (live !== undefined) {
          if (fromAgreement) buildAdmission = undefined;
          const next = addressForBuildTarget(live.agreements);
          if (sameVisit && workspaceURL(next) !== workspaceURL(address)) {
            const last = add.agreements[add.agreements.length - 1];
            navigate(next, null, { arrival: { kind: "build-admitted", changeID: last.change_id, revision: last.request_revision } });
          }
        } else if (fromAgreement && (updated.ok || updated.kind !== "session")) {
          buildAdmission = admissionNotice(add, updated.ok ? undefined : updated, accepted, sameVisit ? undefined : visit);
          const saved = add.agreements[add.agreements.length - 1];
          if (sameVisit && address.kind === "change" && address.id === saved.change_id && address.proposal !== undefined) {
            address = { ...address, proposal: { ...address.proposal, revision: saved.request_revision } };
            replaceFollowedProposalAddress(address);
          }
        } else if (!updated.ok) buildError = buildErrorNotice(updated);
      } else if (sameVisit && (updated.ok ? operation === "run_checks_again" : unconfirmed)) {
        // The page that sent the press keeps the server's answer, or says the
        // outcome is unknown, and never resends it. Whatever the reply, it
        // follows Run checks again into the build the press opened (checksBuild).
        const notice = updated.ok ? undefined : pressNotice(action, pressedOn, workspace, updated, pressedBuild, buildDetails);
        const target = action.operation !== "run_checks_again" ? undefined
          : checksBuild(action.payload.target_id, pressedOn, refreshed ? workspace : null, accepted);
        if (target !== undefined) {
          const next = addressForBuildTarget(target.agreements);
          if (workspaceURL(next) !== workspaceURL(address) || selected !== null) navigate(next);
        }
        buildPress = notice;
        // Another view keeps only the server's answer, as Build's notice.
      } else if (supersededPrepareConflict(action, updated, refreshed, buildDetails)) workspaceActions.announceStatus("Test preparation changed. Build shows the current step.");
      else if (!updated.ok && (!unconfirmed || updated.body !== undefined)) buildError = buildErrorNotice(updated);
    }
    pendingBuild = undefined;
    render(add !== undefined);
  }

  async function updateProposal<K extends "answer_decisions" | "change_design_answer" | "decline_revision" | "send_team_message">(
    operation: K, payload: Operations[K]["request"], next: WorkspaceAddress, submittedDraft?: SubmittedAnswerDraft,
  ) {
    if (proposalActionPending() || !canSendChanges()) return;
    const before = address;
    const previousProposal = selected?.design;
    const source = operation === "decline_revision"
      ? view.querySelector(".stage-lead")?.getBoundingClientRect() : undefined;
    const submittedAnswer = answerDraft;
    proposalPending = true;
    proposalError = null;
    render();
    const result = await request(operation, payload);
    proposalPending = false;
    if (result.ok && submittedDraft !== undefined) {
      clearProposalAnswer(submittedDraft);
      if (answerDraft === submittedAnswer && (answerDraft?.key === submittedDraft.key ||
        answerDraft?.value.earlier?.key === submittedDraft.key)) answerDraft = null;
    }
    if (address !== before) {
      render();
      return result;
    }
    if (!result.ok && replyUnconfirmed(result)) {
      render();
      return result;
    }
    if (result.ok && "receipts" in result.result && before.kind === "change" &&
        next.kind === "change" && next.proposal !== undefined) {
      const [accepted] = result.result.receipts;
      if (accepted !== undefined) {
        const previous = before.proposal?.receipt;
        const receipt: AnswerReceiptAddress = accepted.destination.kind === "queued"
          ? { kind: "update", updateID: accepted.destination.update_id }
          : previous?.kind === "update" ? previous : { kind: "recorded", decisionKey: accepted.decision_key };
        await openAnswerReceipt(before.id, next.proposal.revision, receipt, before.proposal?.decision,
          accepted.destination.kind === "queued" ? accepted.destination.update_id : undefined);
        return result;
      }
    }
    if (operation === "change_design_answer" || operation === "answer_decisions" && !result.ok && result.body?.name === "answer_changed") {
      if (result.ok) await refresh();
      else render();
      return result;
    }
    if (result.ok) {
      const arrival = completedProposalArrival(operation, before, next, previousProposal, workspace?.open_build, source);
      navigate(next, null, { arrival });
    } else {
      if (result.status === 409) await refresh();
      if (address === before && selected?.newerProposal === undefined) proposalError = { message: result.message };
      render();
    }
    return result;
  }

  async function openAnswerReceipt(changeID: string, revision: string, receipt: AnswerReceiptAddress, decision?: string, updateID?: string) {
    answerHandoff = { changeID, updateID };
    address = { kind: "change", id: changeID, proposal: { revision, decision, receipt } };
    window.history.replaceState(null, "", workspaceURL(address));
    await refresh(true);
  }

  async function follow() {
    if (followRequest !== null || !sessionCtrl.isActive() || document.hidden || sessionCtrl.isRestarting()) return;
    const controller = new AbortController();
    followRequest = controller;
    try {
      while (!controller.signal.aborted && sessionCtrl.isActive() && !document.hidden) {
        if (workspace === null || reconnecting || readOnReturn) {
          // A tab shown again reads what it shows at once instead of waiting
          // up to four seconds for an unchanged answer.
          readOnReturn = false;
          if (await refresh()) continue;
          // A read that keeps failing can come from a server updated past
          // this page, whose answers the page cannot accept: check the build.
          void sessionCtrl.probe();
        } else {
          const version = workspace.version;
          const result = await request("wait_for_changes", { since: version }, controller.signal);
          if (result.ok) {
            if (result.result.version === version) { if (!reconnecting) confirmServerContact(workspace, version); continue; }
            // The server answered with a newer version: its read may take a while.
            noteServerAnswer();
            if (await refresh()) continue;
            await browserPause(waitRetryMS, controller.signal);
            continue;
          }
          if (result.kind === "aborted" || result.kind === "session") break;
          refreshRequest?.controller.abort();
          reconnect({ message: result.message });
          render();
        }
        await browserPause(waitRetryMS, controller.signal);
      }
    } finally {
      followRequest = null;
      if (controller.signal.aborted && !document.hidden) void follow();
    }
  }

  function render(preserveScroll = false) {
    const mergedDesign = currentDesign.state.snapshot;
    const sessionState = sessionCtrl.state;
    const { status: sessionStatus, session } = sessionState;
    const briefState = brief.state;
    root.dataset.session = sessionStatus;
    const actionAvailability = sessionCtrl.actionAvailability(reconnecting, readError?.workspaceReplaced === true);
    const writeAvailability = workspaceWriteAvailability(actionAvailability, sessionState.buildChanged);
    const disabled = actionAvailability !== "available";
    const { key: answerKey, value: questionDraft } = readAddressedProposalAnswer(draftScope, address, answerDraft);
    const unsentAnswers = unsentProposalAnswers(draftScope, address, answerDraft);
    const channelFiles = agents.state.channelFiles;
    const reloadInBar = sessionStatus === "active" && sessionState.buildChanged && workspace !== null && session !== null;
    const shownSubjectError = address.kind === "project-design" ? currentDesign.state.error : subjectError;
    const designReload = designReloadNotice(shownSubjectError, reloadInBar);
    // Render notices with the workspace so a single pass updates Reload,
    // the replacement banner and the reconnect strip.
    const noticesPortal = createPortal(<WorkspaceNotices
      sessionStatus={sessionStatus}
      unsavedLines={sessionStatus !== "ended" ? [] : [briefState.draft.words, agents.state.channelDraft.words, ...agents.agentDraftWords(),
        companion.state.designNote?.words ?? "", drafts.proposalCopyText(unsentAnswers), ...documentDrafts.unsent()].filter(Boolean)}
      fileNames={[...briefState.draft.fileNames, ...channelFiles.map((file) => file.name)]}
      readError={workspace === null && !readError?.workspaceReplaced ? null : readError}
      placements={placement.notices()}
      otherProject={sessionState.otherProject?.session.project_name}
      openFailed={sessionState.openFailed}
      replacementLinkRejected={sessionState.replacementLinkRejected}
      onOpenOtherProject={sessionCtrl.openOtherProject}
      onStayOnPage={sessionCtrl.dismissLink}
      updateStatus={sessionState.updateStatus}
      updateProgress={sessionState.updateProgress}
      uiBuildChanged={sessionState.buildChanged}
      reloadInBar={reloadInBar}
      disabled={disabled}
      onInstallUpdate={() => void sessionCtrl.installUpdate()}
      onCheckUpdateRestart={(target) => void sessionCtrl.checkUpdate(target)}
      draftRecovery={drafts}
    />, notices);
    if (workspace === null || session === null) {
      view.dataset.stage = "loading";
      viewRoot.render(
        <>
          {noticesPortal}
          {readError?.workspaceReplaced ? null : <p className="workspace-status">{readError?.message ?? "Loading project…"}</p>}
        </>,
      );
      return;
    }

    const { team, waiting, unreadable } = workspace;
    const openBuild = workspace.open_build;
    const targetProgress = openBuild?.target_progress;
    const target = targetProgress?.target;
    const agreementTitles = new Map(workspace.agreement_summaries.map((item) => [changeRevisionKey(item), item.summary]));
    const activeTitles = (target?.agreements ?? []).flatMap((item) => {
      const summary = agreementTitles.get(changeRevisionKey(item));
      return summary === undefined ? [] : [{ change_id: item.change_id, summary }];
    });
    const changes = [...workspace.designing, ...activeTitles, ...workspace.merged, ...workspace.agreement_summaries];
    const projectHasChanges = changes.length > 0 || unreadable.length > 0;
    const hasActiveAgent = team.roles.some((role) => role.has_terminal || role.active_change_id !== undefined);
    const readyAgreements = workspace.ready_agreements;
    const singleBuildAgreement = target?.agreements.length === 1 ? target.agreements[0]
      : target === undefined && openBuild !== undefined ? openBuild : undefined;
    const current = address.kind === "change" || address.kind === "verdict" ? address.id
      : address.kind === "build" && singleBuildAgreement !== undefined ? singleBuildAgreement.change_id : null;
    const showBuild = showsOpenBuild(address, openBuild);
    const viewedRevision = address.kind === "change" ? address.proposal?.revision : undefined;
    const stage = workspaceStageFor(address, {
      showBuild,
      hasSelectedDesign: selected?.design !== undefined,
      projectHasChanges,
    });
    view.dataset.stage = showBuild ? "build" : address.kind;
    const nextScrollKey = stageScrollKey(address, stage, showBuild);
    if (!preserveScroll && lastScrollKey !== null && lastScrollKey !== nextScrollKey) {
      resetWorkspaceScroll(view);
    }
    lastScrollKey = nextScrollKey;

    const card = selected?.card;
    const subjectRevision = viewedRevision ?? (showBuild ? singleBuildAgreement?.request_revision : undefined);
    const subject = address.kind === "verdict" ? verdictAgreementFor(address, verdictRead)?.summary :
      (subjectRevision === undefined ? undefined : workspace.agreement_summaries.find((item) =>
      item.change_id === current && item.request_revision === subjectRevision)?.summary) ??
      changes.find((change) => change.change_id === current)?.summary ??
      unreadable.find((change) => change.change_id === current)?.summary ??
      (current === null ? undefined : selected?.design?.revision.summary ?? card?.summary);
    const changeUpdates = card?.design_updates;
    const pendingUpdates = changeUpdates?.pending_count ?? 0;
    const readingReceipt = address.kind === "change" && address.proposal?.receipt !== undefined;
    const historyButton = card === undefined || changeUpdates === undefined ? undefined : (
      <Button variant="ghost" aria-pressed={companion.state.openDesignUpdates?.changeID === card.change_id}
        onClick={(event) => companion.toggleDesignUpdates(card.change_id, event.currentTarget)}>
        {pendingUpdates > 0 && !readingReceipt ? `History · ${pendingUpdates} pending` : "History"}
      </Button>
    );
    const verdict = address.kind === "verdict" && verdictRead?.runKey === verdictRunKey(address) ? verdictRead : null;
    const hasCurrentDesign = workspace.has_current_design;
    const shown = workspace;
    const composer = (keepImportsAt?: string) => brief.renderComposer(shown, disabled, keepImportsAt);
    const missingAgreementTitle = hasMissingAgreementTitle(workspace, target?.agreements, agreementTitles);
    const {
      agreementRow, included, includedSetAside, waitingAgreements, preparingAgreements, buildWaitingAgreements, setAsideAgreements,
    } = buildWorkspaceAgreementLists(
      workspace,
      agreementTitles,
      missingAgreementTitle,
      setAsides.send,
      (agreement) => void updateBuild({ operation: "restore_set_aside_change", payload: agreement }),
    );
    const buildAvailability = pendingBuild !== undefined || proposalActionPending() ? "unavailable" : actionAvailability;
    const endOpenBuild = openBuildExit(workspace, included[0]?.setAside, buildAvailability,
      (selection, update) => setAsides.open(selection, { kind: "working_copy_review", update }), setAsides.withdraw);
    const setAsideOpening = setAsides.state.opening;
    const offers = setAsideOffers({ included, waitingAgreements, preparingAgreements, includedSetAside },
      endOpenBuild?.setAside);
    const buildRunAction = buildRunActionState(writeAvailability, target?.id, pendingBuild, missingAgreementTitle, proposalActionPending());
    const agreementPhase = agreementAction?.visit === visit ? agreementAction.phase : undefined;
    const buildRecovery = agreementPhase === undefined && !showBuild && address.kind === "change" && !address.discover &&
      address.proposal?.saved !== true && address.proposal?.design === undefined && selected?.brief.change_id === address.id &&
      selected.design !== undefined ? designBuildRecovery(workspace, {
        change_id: address.id, request_revision: selected.design.revision.request_revision,
      }, buildAdmission, pendingBuild?.operation === "add_to_build" ? pendingBuild.payload : undefined) : undefined;
    const placedPress = placePressNotice(buildPress, shown, buildDetails);
    const buildErrorForView = buildError ?? (placedPress.build !== undefined ? { message: pressNoticeText(placedPress.build, agreementRow) }
      : buildAdmission?.receivedOnOtherVisit === visit && buildRecovery?.message === undefined
        ? { message: buildAdmission.message, externalBranchRecovery: buildAdmission.externalBranchRecovery } : undefined);
    const buildAddress = target === undefined ? { kind: "build" } as const : addressForBuildTarget(target.agreements);
    const buildVerdict = buildVerdictAddress(openBuild, waiting);
    const heading = targetProgress === undefined || openBuild === undefined
      ? undefined : buildHeading(openBuild, targetProgress);
    const buildTitle = new Intl.ListFormat("en").format(included.map((item) => item.title));
    const knownContracts = (buildDesign?.snapshot ?? selected?.design?.snapshot ?? mergedDesign)?.service_contracts ?? [];
    const serviceTitles = new Map(knownContracts.map((service) => [service.service_key, service.title]));
    const singleServiceKey = knownContracts.length === 1 ? knownContracts[0]?.service_key : undefined;
    const building = targetProgress !== undefined && !targetProgress.paused && targetProgress.setup.progress.state !== "stopped";
    const agreedSubject = showBuild || address.kind === "verdict" ||
      (address.kind === "change" && card?.status === "confirmed" &&
        (address.proposal === undefined || address.proposal.revision === card.request_revision) &&
        selected?.design !== undefined && selected.design.revision.request_revision === card.request_revision);
    const disconnected = sessionStatus === "ended" || reconnecting;
    const showReconnectBanner = sessionStatus === "active" && readError !== null &&
      !readError.workspaceReplaced;
    const { buildWork, guideWork, backgroundWork, stageAgents, working } = selectStageActivity(
      address, workspace, subjectError === null || selected?.design !== undefined ? selected : null,
      buildDetails, showBuild, disconnected, verdictError === null ? verdict : null);
    const barBuild = buildBarStatus(openBuild, targetProgress, buildDetails, team.roles, buildWork?.working ?? new Set());
    const agentsAttention = !disconnected && hasAgentAttentionWaiting(waiting);
    const mergedVerdict = verdict !== null && verdict.history.merged_branch?.run_id === verdict.result.run_id;
    const baseTitle = subject !== undefined ? `${subject} · ${session.project_name} · Highbay` : `${session.project_name} · Highbay`;
    document.title = document.hidden && agentsAttention
      ? `(1) ${baseTitle}`
      : baseTitle;
    const mergedSubject = mergedVerdict || (!showBuild && address.kind === "change" && workspace.merged.some((item) =>
      item.change_id === current && item.request_revision === (subjectRevision ?? selected?.design?.revision.request_revision ?? card?.request_revision)));
    const showChangeHeader = stage !== undefined &&
      address.kind !== "project" && address.kind !== "project-design";
    const showProjectHeader = address.kind === "project-design" ||
      (address.kind === "project" && (projectHasChanges || hasCurrentDesign || mergeNotice !== undefined));
    const showAgents = projectHasChanges || hasCurrentDesign || address.kind === "project-design" ||
      hasActiveAgent || team.recent_messages.length > 0 || agents.state.open || agentsAttention;
    const pauseBuildHandler = targetProgress?.paused === false &&
      targetProgress.setup.progress.state !== "stopped" &&
      targetProgress.phase !== "review_ready" ? () => {
      buildToPause = {
        title: buildTitle,
        pause: () => void updateBuild({ operation: "pause_build", payload: { target_id: targetProgress.target.id } }),
      };
      render();
    } : undefined;
    const buildStep = buildStageStatus(openBuild, current);
    const stageAddresses = workspaceStageAddressesFor(address, {
      showBuild, openBuild, waiting: workspace.waiting, merged: workspace.merged, verdict, buildAddress, buildVerdict,
      selectedDesignRevision: selectedDesignRevisionFor(selected, workspace.ready_proposals, current),
    });

    viewRoot.render(
      <AgreedDiagramExportContext.Provider value={(input) => request("export_agreed_design_view", input)}>
      <WorkspaceReloadContext.Provider value={reloadInBar ? workspaceReload(
        sessionState.updateProgress, showReconnectBanner, designReload && address.kind, drafts.offerReload,
      ) : undefined}>
        {noticesPortal}
        <WorkspaceBar
          project={projectHasChanges || hasCurrentDesign || address.kind === "project-design" || !isUnblockedNewWorkspace(workspace.adoption)
            ? session.project_name : "Highbay"}
          subject={subject} earlierProposalLatest={latestFromEarlierProposal(address, selected)}
          agreed={agreedSubject} merged={mergedSubject} address={address}
          disconnected={disconnected} reconnecting={showReconnectBanner}
          needsYouTray={
            <WorkspaceNeedsYouTray workspace={workspace} changes={changes} disconnected={disconnected} disabled={disabled}
              showChannelLink={showAgents} serviceTitles={serviceTitles} singleServiceKey={singleServiceKey}
              agents={agents} onNavigate={navigate} onRefresh={() => refresh()} />
          }
          buildStatus={!showBuild ? barBuild?.label : undefined}
          buildStatusTone={!showBuild ? barBuild?.tone : undefined}
          buildStatusPulse={!showBuild ? barBuild?.pulse : undefined}
          buildAddress={!showBuild ? buildAddress : undefined}
          pauseBuild={!showBuild && pauseBuildHandler !== undefined ? { state: buildRunAction, run: pauseBuildHandler } : undefined}
          pausedBuild={targetProgress?.paused && !showBuild ? buildAddress : undefined}
          onNavigate={navigate} onSupport={companion.openSupport}
          onReference={() => { adoption.closeEvidence(); companion.state.referenceOpen = true; render(); }}
          onNewChange={() => {
            navigate({ kind: "project" });
            window.requestAnimationFrame(() => {
              const field = document.querySelector("textarea[name=brief]");
              if (field instanceof HTMLTextAreaElement) field.focus();
            });
          }}
        />
        {!showChangeHeader || stage === undefined ? null : (
          <ChangeHeader
            stage={stage}
            stageAddresses={stageAddresses}
            build={buildStep}
            merged={mergedSubject}
            onNavigate={navigate}
          />
        )}
        {!showProjectHeader ? null : (
          <ProjectTabsHeader
            projectName={session.project_name}
            activeTab={address.kind === "project-design" ? "design" : "work"}
            hasCurrentDesign={hasCurrentDesign || address.kind === "project-design"}
            onNavigate={navigate}
          />
        )}
        {buildErrorForView === undefined || showBuild || address.kind === "project" ? null : (
          <p className="recovery-banner" role="alert">{buildErrorForView.message}{buildErrorForView.externalBranchRecovery ? <>{" "}<ExternalBranchRecoveryLink /></> : null}</p>
        )}
        {proposalError === null || address.kind !== "change" || address.proposal?.walk === undefined ? null : (
          <p className="recovery-banner" role="alert"><ProposalActionMessage notice={proposalError} onNavigate={navigate} /></p>
        )}
        <DesignNoteEditorScope address={address}>
        <CopyUpdateReviews workspace={workspace} scope={{ visit, session }} availability={actionAvailability}
          endOpenBuild={endOpenBuild}
          request={request} onRefresh={() => void refresh()}>
          {(openCopyReview) => <WorkspaceStageBody openCopyReview={openCopyReview}
            draftScope={draftScope}
            visit={visit}
            projectName={session.project_name}
          {...review.forSelection(address, selected, showBuild)} proposalArrival={proposalArrival}
          mergeNotice={mergeNotice === undefined ? undefined : {
            ...mergeNotice,
            onDismiss: () => { mergeNotice = undefined; render(); },
          }}
          address={address}
          onReplaceNavigate={replaceAddress}
          workspace={shown}
          disconnected={disconnected}
          actionAvailability={actionAvailability}
          buildAvailability={buildAvailability}
          buildRunAction={buildRunAction}
          showBuild={showBuild}
          onPauseBuild={pauseBuildHandler}
          heading={heading}
          buildAddress={buildAddress}
          buildVerdict={buildVerdict}
          building={building}
          missingAgreementTitle={missingAgreementTitle}
          agreementRow={agreementRow}
          included={included} includedSetAside={includedSetAside}
          waitingAgreements={waitingAgreements}
          preparingAgreements={preparingAgreements}
          buildWaitingAgreements={buildWaitingAgreements}
          setAsideAgreements={setAsideAgreements}
          buildWork={buildWork} guideWork={guideWork}
          buildDesign={buildDesign}
          testFindings={testFindings}
          testFindingsError={testFindingsError}
          buildError={buildErrorForView}
          buildPress={placedPress.beside} pendingBuild={pendingBuild}
          buildRecovery={buildRecovery}
          agreementPhase={agreementPhase}
          mergedDesign={mergedDesign}
          verdict={verdict}
          verdictError={verdictError}
          verdictActionError={verdictActions.state.error}
          verdictReplyRecovery={verdictActions.recoveryNotice()}
          verdictPending={verdictActions.state.pending}
          onSelectSetAside={setAsides.open}
          onMergeVerdict={verdictActions.merge}
          onCheckTargetAgain={(targetID, before) => void verdictActions.checkTargetAgain(targetID, before)}
          selected={selected} changeTitle={subject}
          subjectError={shownSubjectError}
          designReload={designReload}
          proposalError={proposalError}
          agreementReview={proposalAgreement.action()}
          proposalPending={proposalActionPending()}
          questionDraft={questionDraft}
          observeInlineDrafts={drafts.observeInlineDrafts}
          unsentAnswers={unsentAnswers}
          onDraftAnswer={(nextDraft, question, source) => {
            if (answerKey === null) return;
            const value = editProposalAnswer(proposalAnswerEditTarget(answerKey, questionDraft), nextDraft, question, source);
            answerDraft = { key: answerKey, value };
            render();
            return value;
          }}
          onReadDraftAnswer={() => { answerDraft = null; render(); }}
          historyButton={historyButton}
          request={request}
          documentDrafts={documentDrafts}
          buildLaunchDraft={buildLaunchDraft}
          onChangeBuildLaunchChoice={(currentDraft, role, choice) => {
            buildLaunchDraft = { ...currentDraft, choices: { ...currentDraft.choices, [role]: choice } };
            render();
          }}
          onAgreeProposal={(options, addTo, approved, subject) => void proposalAgreement.agree(options, addTo, approved, subject)}
          onUpdateProposal={updateProposal}
          proposalReplies={proposalReplies}
          onDeferProposal={(revision, next) => {
            if (proposalActionPending() || !canSendChanges()) return;
            proposalError = null;
            void placement.defer(revision, next, view.querySelector(".stage-lead")?.getBoundingClientRect());
          }}
          requestActions={briefState.requestActions}
          savedServiceChoices={briefState.savedServiceChoices}
          savedStrategyChoices={briefState.savedStrategyChoices}
          onChangeSavedService={(changeID, service) => brief.setSavedServiceChoice(changeID, service)}
          onChangeSavedStrategy={(changeID, strategy) => brief.setSavedStrategyChoice(changeID, strategy)}
          onStartSavedBrief={brief.startSavedBrief}
          onSendBrief={(changeID) => void brief.sendBrief(changeID)}
          onContinueDesign={(changeID, commit) => void brief.continueDesign(changeID, commit)}
          composer={composer}
          hasUnsavedRequest={brief.hasUnsavedDraft()} planningDraftReady={brief.planningDraftReady(shown)} requestSend={brief.requestSendStatus()}
          adoption={adoption}
          serviceTitles={serviceTitles}
          singleServiceKey={singleServiceKey}
          agents={agents}
          companion={companion}
          onNavigate={navigate}
          onRefresh={() => {
            if (address.kind === "project-design") currentDesign.retry();
            return refresh();
          }}
          onRender={render}
          onUpdateBuild={(action) => void updateBuild(action)}
        />}
        </CopyUpdateReviews>
        <WorkspaceOverlays
          address={address}
          displayedChangeID={subject === undefined ? null : current}
          backgroundWork={backgroundWork}
          stageAgents={stageAgents}
          showAgents={showAgents} agentsAttention={agentsAttention}
          agentsWorking={hasLiveManagedWork(team.roles, working)}
          proposalArrival={proposalArrival}
          answerHandoff={answerHandoff?.changeID === current ? answerHandoff : undefined}
          stage={stage}
          disconnected={disconnected}
          actionAvailability={actionAvailability}
          buildAvailability={buildAvailability}
          buildToPause={buildToPause}
          onClosePauseBuild={() => {
            if (buildToPause === undefined) return;
            buildToPause = undefined;
            render();
          }}
          setAside={setAsideOpening?.selection} setAsideOutcome={setAsides.outcome()}
          setAsideOffers={setAsideOpening === undefined || setAsideOpening.withdrawn ? [] : offers[setAsideOpening.place.kind]}
          onCloseSetAside={setAsides.close} setAsideNotices={setAsides.shownNotices()}
          onDismissSetAsideNotice={setAsides.dismissNotice}
          home={hasCurrentDesign || address.kind === "project-design" ? "Work" : session.project_name}
          card={card} selected={selected} subjectLoadFailed={shownSubjectError !== null} mergedDesign={mergedDesign} session={session} workspace={workspace} working={working} changes={changes}
          buildStatus={heading} serviceTitles={serviceTitles} singleServiceKey={singleServiceKey}
          adoption={adoption} request={request} agents={agents} companion={companion} onNavigate={navigate} onRender={render}
        />
        <RespondPane controller={response} agents={agents} refresh={refresh} workspace={workspace} changes={changes}
          serviceTitles={serviceTitles} singleServiceKey={singleServiceKey} disabled={disabled} draftKey={personReplyKey} />
        </DesignNoteEditorScope>
      </WorkspaceReloadContext.Provider>
      </AgreedDiagramExportContext.Provider>,
    );
  }

  listenForPageEvents({
    view,
    toggleQuickMessage: agents.toggleQuickMessage,
    hidden: () => { followRequest?.abort(); },
    shown: () => {
      render();
      void sessionCtrl.probe();
      readOnReturn = true;
      void follow();
    },
    asksBeforeLeaving: () => !sessionCtrl.state.confirmedReload && drafts.unsaved(),
    followHistory: onPopState,
    storageChanged: (key) => { companion.diagramLayoutStorageChanged(key); companion.designNoteStorageChanged(key); },
  });

  return {
    render,
    refresh,
    follow: () => { void follow(); },
    abortFollow: () => { followRequest?.abort(); },
    pauseDocumentSaves: documentDrafts.pause,
    onSessionChanged: () => {
      if (workspace !== null) reconnect(readError);
      else reconnecting = false;
      if (readError?.workspaceReplaced) readError = null;
      followRequest?.abort();
      refreshRequest?.controller.abort();
      refreshRequest = null;
      currentDesign.reset();
      companion.clearLayoutSession();
      placement.resetSession();
      proposalAgreement.reset();
      buildAdmission = undefined;
      agreementAction = undefined;
      verdictRead = null;
      mergeNotice = undefined;
      proposalArrival = undefined;
      adoption.resetSession();
      agents.resetSession();
      render();
    },
    onInitialRefreshSucceeded: brief.recoverDraft,
  };
}

bootstrapViewsPage(openWorkspace);
