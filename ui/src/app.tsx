// The Highbay workspace opens its browser session and follows the saved project.
import "./zod-jitless";
import React from "react";
import { createRoot } from "react-dom/client";
import { buildBarStatus, buildHeading, buildStageStatus, settledBuildWorkerHandles } from "./features/build/build-model";
import type { PausableBuild } from "./features/build/build-view";
import type { SetAsideOutcome, SetAsideSelection } from "./features/build/set-aside-dialog";
import { SignedOutView } from "./features/project/session-view";
import { unsentProposalAnswers } from "./features/proposal/proposal-answer-drafts";
import { keepDocumentDrafts } from "./features/inspect/document-drafts";
import {
  Button, ChangeHeader, ExternalBranchRecoveryLink, WorkspaceBar, isReturningToDesignReading, resetWorkspaceScroll,
  type AgreedDiagramExport,
} from "./ui";
import { ProjectTabsHeader } from "./features/project/project-view";
import { hasAgentAttentionWaiting, hasLiveManagedWork } from "./domain/roles";
import { selectStageActivity } from "./workspace-stage-activity";
import { isUnblockedNewWorkspace } from "./domain/adoption";
import type { AgentModels } from "./domain/launch-choices";
import type { SubjectReadError } from "./domain/subject-read";
import {
  changeRevisionKey, workspaceURL,
  type AnswerReceiptAddress, type WorkspaceAddress,
} from "./domain/journey";
import type {
  BuildAgreement, ChangeBuild, ChangeRevision,
  Operations, StudioSnapshot, TestFindings, WorkspaceOverview,
} from "./types";
import { createAdoptionController, workspaceAfterDiscard } from "./workspace-adoption-controller";
import { createAgentsController } from "./workspace-agents-controller";
import { createBriefController } from "./workspace-brief-controller";
import { admissionNotice, buildErrorNotice, confirmBuildAgreements, designBuildRecovery, visibleAddition, type BuildAdmissionNotice, type BuildErrorNotice } from "./workspace-build-admission";
import { buildWorkspaceAgreementLists, hasMissingAgreementTitle, settleSetAside } from "./workspace-build-agreements";
import { createCompanionController } from "./workspace-companion-controller";
import { createCurrentDesignReader } from "./workspace-current-design";
import { announceProposalUpdate, WorkspaceNeedsYouTray, WorkspaceNotices, WorkspaceOverlays } from "./workspace-overlays";
import { createReviewOpenState } from "./workspace-review";
import { clearProposalAnswer, editProposalAnswer, hasUnsentProposalDraft, proposalAnswerEditTarget, readAddressedProposalAnswer,
  type StoredProposalAnswer, type SubmittedAnswerDraft } from "./domain/proposal-answer-storage";
import {
  addressForBuildTarget, browserLink, browserPause, buildRunActionState, buildVerdictAddress,
  completedProposalArrival, readBookmarkedVerdict, readOpenBuild, readSelectedChange,
  selectedDesignRevisionFor, sessionKey, showsOpenBuild, stageScrollKey,
  verdictAgreementFor, verdictRunKey,
  workspaceStageAddressesFor, workspaceStageFor,
  type AddAgreements, type BuildOperation,
  type ProposalArrival, type SelectedChangeContent, type VerdictRead,
} from "./workspace-route";
import { createSessionController, type SessionController, type SessionControllerHost } from "./workspace-session-controller";
import { addressFromReadingEntry, createWorkspaceNavigation, latestFromEarlierProposal, replaceFollowedProposalAddress } from "./workspace-navigation";
import { listenForPageEvents } from "./workspace-page-events";
import { WorkspaceStageBody } from "./workspace-stage-body";
import { CopyUpdateReviews, openBuildExit } from "./workspace-copy-updates";
import { createVerdictActions, type MergeNotice } from "./workspace-verdict-actions";
import { confirmServerContact, loseServerContact } from "./server-contact";
import type { AnswerHandoff } from "./workspace-activity";

const waitRetryMS = 4000;

// bootstrapViewsPage owns session, navigation, and the saved state behind /views.
export function bootstrapViewsPage() {
  const rootElement = document.getElementById("highbay-workspace-root");
  const viewElement = document.getElementById("highbay-workspace-view");
  const statusElement = document.getElementById("highbay-workspace-status");
  const noticesElement = document.getElementById("highbay-workspace-notices");
  if (rootElement === null || viewElement === null || statusElement === null || noticesElement === null) return;
  const root = rootElement;
  const view = viewElement;
  const status = statusElement;
  const viewRoot = createRoot(viewElement);
  const sessionCtrl: SessionController = createSessionController(
    () => {
      root.dataset.session = "signed-out";
      view.dataset.stage = "signed-out";
      viewRoot.render(<SignedOutView {...sessionCtrl.state.signedOut} />);
    },
    (draftScope) => openWorkspace(sessionCtrl, draftScope, root, view, status, viewRoot, createRoot(noticesElement)),
  );

  function readLink() {
    const link = browserLink();
    if (window.location.hash !== "") {
      window.history.replaceState(null, "", window.location.pathname + window.location.search);
    }
    return link;
  }
  window.addEventListener("storage", (event) => {
    if (event.key === sessionKey) void sessionCtrl.resumeFromStorage();
  });
  window.addEventListener("hashchange", () => {
    const link = readLink();
    if (link !== null) void sessionCtrl.signIn(link);
  });
  viewRoot.render(<p className="workspace-status">Opening Highbay…</p>);
  void sessionCtrl.signIn(readLink());
}

// openWorkspace keeps draft owners and editors across credentials for this project.
function openWorkspace(
  sessionCtrl: SessionController, draftScope: string, root: HTMLElement, view: HTMLElement,
  status: HTMLElement, viewRoot: ReturnType<typeof createRoot>, notices: ReturnType<typeof createRoot>,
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
  let buildAdmission: BuildAdmissionNotice | undefined;
  let buildOutcome: string | undefined;
  let buildToPause: PausableBuild | undefined;
  let verdictRead: VerdictRead | null = null;
  let verdictError: string | null = null;
  let setAside: SetAsideSelection | undefined;
  let mergeNotice: MergeNotice | undefined;
  let selected: SelectedChangeContent | null = null;
  let readError: { message: string; workspaceReplaced?: boolean } | null = null;
  let subjectError: SubjectReadError | null = null;
  let proposalError: string | null = null;
  let proposalPending = false;
  let agreementAction: { visit: number; phase: "saving" | "adding" } | undefined;
  let answerHandoff: AnswerHandoff | undefined;
  let proposalArrival: ProposalArrival | undefined;
  let answerDraft: { key: string; value: StoredProposalAnswer } | null = null;
  let reconnecting = false;
  let refreshRequest: { address: WorkspaceAddress; controller: AbortController; result: Promise<boolean | "outdated"> } | null = null;
  let followRequest: AbortController | null = null;
  let buildLaunchDraft: { revision: string; choices: AgentModels } | null = null;

  const request = sessionCtrl.request;
  const currentDesign = createCurrentDesignReader(request, () => render(true));
  // reconnect shows the page as reconnecting with error; the last contact time stays until a read succeeds.
  const reconnect = (error: typeof readError) => { reconnecting = true; readError = error; loseServerContact(); };
  const canAct = () => sessionCtrl.isActive() && !reconnecting;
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
    ...workspaceActions,
    acceptDiscard: (attempt) => { workspace = workspaceAfterDiscard(workspace, attempt); },
    closeReference: () => { companion.state.referenceOpen = false; },
    getCheckedReviews: () => ({ repair: workspace?.test_repair, cleanup: workspace?.migration?.cleanup }),
    getAdoption: () => workspace?.adoption,
    getTesterCheckRecovery: () => workspace?.tester_check_recovery,
  });
  const agents = createAgentsController({
    draftScope,
    request,
    refresh,
    render,
    canAct,
    isSessionActive: sessionCtrl.isActive,
  });
  const brief = createBriefController({
    ...workspaceActions,
    draftScope,
    onBriefAccepted: (accepted) => navigate({ kind: "change", id: accepted.change_id }, { brief: accepted }),
    onBriefUpdated: (updated) => {
      if (selected?.brief.change_id === updated.change_id) {
        selected = { ...selected, brief: updated };
        render();
      }
    },
    getTeam: () => workspace?.team,
    getAdoption: () => workspace?.adoption,
    adoption,
    agents,
  });
  const companion = createCompanionController({
    draftScope,
    request,
    refresh,
    render,
    canAct,
    readError: () => readError?.message ?? null,
    announceStatus: (text) => { status.textContent = text; },
    agents,
    getMergedDesign: () => currentDesign.state.snapshot,
    setMergedDesign: (next) => { currentDesign.state.snapshot = next; },
  });
  const documentDrafts = keepDocumentDrafts({
    draftScope,
    submit: (input) => request("submit_design_update", input),
    available: () => sessionCtrl.isActive() && !reconnecting,
    changed: render,
    refresh: () => { void refresh(); },
  });
  const exportAgreed: AgreedDiagramExport = (input) => request("export_agreed_design_view", input);

  function unsaved(): boolean {
    return brief.hasUnsavedDraft() || agents.hasUnsavedDraft() || (companion.state.designNote?.words.length ?? 0) > 0 ||
      hasUnsentProposalDraft(draftScope, address, answerDraft) || documentDrafts.unsent().length > 0;
  }

  const { navigate, replaceAddress, onPopState } = createWorkspaceNavigation({
    getAddress: () => address,
    setAddress: (next) => {
      visit++;
      setAside = undefined;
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
      verdictActions.state.error = undefined;
      subjectError = null;
      proposalError = null;
      buildError = undefined;
    },
    clearRequestErrors: () => brief.clearRequestErrors(),
    resetCompanionSession: (returnToUpdate) => companion.resetSession(returnToUpdate),
    focusStage: () => view.focus(),
    render: () => render(),
    refresh: () => { void refresh(); },
  });
  const verdictActions = createVerdictActions({
    request, refresh: () => refresh(), render, canAct, getAddress: () => address, navigate,
    showMerged: (notice) => { mergeNotice = notice; },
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
    return proposalPending || (selected?.brief.change_id === current.id && selected.newerProposal !== undefined) ||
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
    sessionCtrl.observeWorkspace(latest.version);
    if (current.kind === "project-design") {
      currentDesign.observe(latest.current_design_source);
      if (workspace === null) { workspace = latest; render(); }
    }
    const activity = latest.conversation_activity;
    if (!await agents.refreshConversationIfNeeded(latest.team, latest.waiting, controller.signal, activity, current)) return false;

    const openBuild = latest.open_build;
    const showsBuild = showsOpenBuild(current, openBuild);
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
      const trialCommit = current.tab === "try" && read.ok ? read.read.result.candidate_commit : undefined;
      if (!await companion.refreshLiveTrial(trialCommit, controller.signal)) return false;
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
        if (read.selected !== undefined) selected = read.selected;
        subjectError = read.subjectError;
        if (read.followAddress !== undefined) {
          address = read.followAddress;
          if (refreshRequest?.controller === controller) refreshRequest.address = address;
          replaceFollowedProposalAddress(address);
        }
      }
    }
    if (controller.signal.aborted) return false;
    workspace = latest;
    if (buildAdmission !== undefined && pendingBuild?.payload !== buildAdmission.request &&
        visibleAddition(buildAdmission.request, latest.open_build, undefined)) buildAdmission = undefined;
    adoption.reconcileWorkspace(latest.adoption, latest.test_repair, latest.migration?.cleanup, latest.tester_check_recovery);
    adoption.reconcileOpenBuild(latest.open_build);
    agents.reconcileRoles(latest.team.roles, latest.waiting);
    reconnecting = false;
    confirmServerContact(latest);
    readError = null;
    documentDrafts.resume();
    render(preserveStage || address !== current);
    const agreement = selected?.design?.snapshot.agreement?.state;
    if (agents.state.waitingForInstalledChoices &&
        (current.kind === "project" || agreement === "ready" || agreement === "skeptic_running")) {
      void agents.refreshInstalledChoices();
    }
    return true;
  }

  // updateBuild records the result and follows it only for the visit that submitted the action.
  async function updateBuild(action: BuildOperation, startedAt = visit) {
    if (pendingBuild !== undefined || !sessionCtrl.isActive() || (reconnecting && agreementAction === undefined)) return;
    pendingBuild = action;
    buildError = undefined;
    buildOutcome = undefined;
    const owner = sessionCtrl.state.session;
    const { operation, payload } = action;
    const add = action.operation === "add_to_build" ? action.payload : undefined;
    const fromAgreement = add !== undefined && (agreementAction?.visit === startedAt || buildAdmission?.request === add);
    render();
    const updated = await request(operation, payload);
    const refreshed = updated.ok || updated.status === 409 || (add !== undefined && updated.kind !== "session")
      ? await refresh(add !== undefined) : false;
    if (owner === sessionCtrl.state.session && sessionCtrl.isActive()) {
      const sameVisit = visit === startedAt;
      const open = workspace?.open_build;
      const accepted = updated.ok && "target" in updated.result ? updated.result.target : undefined;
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
      } else if (sameVisit && updated.ok && operation === "run_checks_again") {
        const target = refreshed ? open?.target_progress?.target : accepted;
        if (target !== undefined) {
          const next = addressForBuildTarget(target.agreements);
          if (workspaceURL(next) !== workspaceURL(address) || selected !== null) navigate(next);
        }
      } else if (!updated.ok) buildError = buildErrorNotice(updated);
    }
    pendingBuild = undefined;
    render(add !== undefined);
  }

  // selectSetAside opens the Set aside confirmation for one request.
  function selectSetAside(selection: SetAsideSelection) {
    setAside = selection;
    render();
  }

  // setAsideChange sends one confirmed Set aside and settles it (settleSetAside).
  // waiting reports whether the person still waits on the confirmation: only
  // then does a build it ended move the page to Work, and otherwise a problem
  // shows on the page. Both apply only to the visit and session that sent it.
  async function setAsideChange(
    payload: Operations["set_aside_change"]["request"], waiting: () => boolean,
  ): Promise<SetAsideOutcome> {
    if (pendingBuild !== undefined || !canAct()) return { kind: "not_sent" };
    pendingBuild = { operation: "set_aside_change", payload };
    buildError = undefined;
    buildOutcome = undefined;
    const startedAt = visit;
    const owner = sessionCtrl.state.session;
    const hadBuild = workspace?.open_build !== undefined;
    render();
    const reply = await request("set_aside_change", payload);
    const reread = (reply.ok || reply.kind !== "session") && await refresh();
    const current = owner === sessionCtrl.state.session && sessionCtrl.isActive();
    const outcome = settleSetAside(payload, reply, current && reread ? workspace ?? undefined : undefined);
    if (current && visit === startedAt) {
      if (outcome.kind === "set_aside" && hadBuild && reread && workspace?.open_build === undefined) {
        if (waiting()) navigate({ kind: "project" });
        buildOutcome = "The build ended.";
      } else if (outcome.kind !== "set_aside" && !waiting()) {
        buildError = { message: outcome.kind === "refused" ? outcome.message
          : "Highbay couldn’t confirm whether the request was set aside. Before trying again, open the project and check whether this request appears under ‘Set aside’." };
      }
    }
    pendingBuild = undefined;
    render();
    return current ? outcome : { kind: "unconfirmed" };
  }

  async function agreeProposal(
    payload: Operations["confirm_intent"]["request"],
    addTo: AddAgreements["base"] | undefined,
    approved: readonly BuildAgreement[],
    pending: readonly ChangeRevision[],
  ) {
    if (proposalPending || pendingBuild !== undefined || !canAct()) return;
    if (addTo !== undefined && address.kind === "change" && !address.discover && address.proposal === undefined) {
      // The bare change link can also open Build. Pin the proposal currently
      // on screen so a workspace refresh cannot reinterpret this visit.
      address = { ...address, proposal: { revision: payload.request_revision } };
      replaceFollowedProposalAddress(address);
    }
    const startedAt = visit;
    const owner = sessionCtrl.state.session;
    const source = addTo === undefined ? view.querySelector(".stage-lead")?.getBoundingClientRect() : undefined;
    proposalPending = true;
    agreementAction = { visit, phase: "saving" };
    proposalError = null;
    render(true);
    try {
      const active = () => sessionCtrl.state.session === owner && sessionCtrl.isActive();
      const saved = await confirmBuildAgreements(request, payload, approved, pending, active);
      if (saved === undefined || !active()) return;
      if ("message" in saved) {
        if (visit === startedAt) proposalError = saved.message;
        return;
      }
      const { agreements } = saved;
      if (addTo !== undefined) {
        agreementAction = { visit: startedAt, phase: "adding" };
        await updateBuild({ operation: "add_to_build", payload: { agreements, base: addTo } }, startedAt);
        return;
      }
      if (visit === startedAt && !showsOpenBuild(address, workspace?.open_build)) {
        const agreement = agreements[agreements.length - 1];
        const openBuild = workspace?.open_build;
        const members = openBuild?.target_progress?.target.agreements ?? (openBuild === undefined ? undefined : [openBuild]);
        if (members !== undefined) {
          navigate(addressForBuildTarget(members), null, { arrival: {
            kind: "agreed", changeID: agreement.change_id, revision: agreement.request_revision, from: source,
          } });
        } else {
          navigate({ kind: "change", id: agreement.change_id, proposal: { revision: agreement.request_revision } });
        }
      }
    } finally {
      proposalPending = false;
      agreementAction = undefined;
      if (visit === startedAt) await refresh(true);
      else render();
    }
  }

  async function updateProposal<K extends "answer_decisions" | "change_design_answer" | "decline_revision" | "defer_proposal" | "send_team_message">(
    operation: K, payload: Operations[K]["request"], next: WorkspaceAddress, submittedDraft?: SubmittedAnswerDraft,
  ) {
    if (proposalPending || !canAct()) return;
    const before = address;
    const previousWorkspace = workspace;
    const previousProposal = selected?.design;
    const source = operation === "defer_proposal" || operation === "decline_revision"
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
    if (result.ok && "receipts" in result.result && before.kind === "change" &&
        next.kind === "change" && next.proposal !== undefined) {
      const [accepted] = result.result.receipts;
      if (accepted !== undefined) {
        const previous = before.proposal?.receipt;
        const receipt: AnswerReceiptAddress = accepted.destination.kind === "queued"
          ? { kind: "update", updateID: accepted.destination.update_id }
          : previous?.kind === "update" ? previous : { kind: "recorded", decisionKey: accepted.decision_key };
        answerHandoff = {
          changeID: before.id,
          updateID: accepted.destination.kind === "queued" ? accepted.destination.update_id : undefined,
        };
        address = { kind: "change", id: before.id, proposal: {
          revision: next.proposal.revision,
          decision: before.proposal?.decision,
          receipt,
        } };
        window.history.replaceState(null, "", workspaceURL(address));
        await refresh(true);
        return result;
      }
    }
    if (operation === "change_design_answer" || operation === "answer_decisions" && !result.ok && result.body?.name === "answer_changed") {
      if (result.ok) await refresh();
      else render();
      return result;
    }
    if (result.ok) {
      if (operation === "defer_proposal" && workspace === previousWorkspace && "designing" in result.result) {
        workspace = result.result;
      }
      const arrival = completedProposalArrival(operation, before, next, previousProposal, workspace?.open_build, source);
      navigate(next, null, { arrival });
    } else {
      if (result.status === 409) await refresh();
      if (address === before && selected?.newerProposal === undefined) proposalError = result.message;
      render();
    }
    return result;
  }

  async function follow() {
    if (followRequest !== null || !sessionCtrl.isActive() || document.hidden || sessionCtrl.isRestarting()) return;
    const controller = new AbortController();
    followRequest = controller;
    try {
      while (!controller.signal.aborted && sessionCtrl.isActive() && !document.hidden) {
        if (workspace === null || reconnecting) {
          if (await refresh()) continue;
          // A read that keeps failing can come from a server updated past
          // this page, whose answers the page cannot accept: check the build.
          void sessionCtrl.probe();
        } else {
          const version = workspace.version;
          const result = await request("wait_for_changes", { since: version }, controller.signal);
          if (result.ok) {
            if (result.result.version === version) { if (!reconnecting) confirmServerContact(workspace, version); continue; }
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
    const disabled = actionAvailability !== "available";
    const { key: answerKey, value: questionDraft } = readAddressedProposalAnswer(draftScope, address, answerDraft);
    const unsentAnswers = unsentProposalAnswers(draftScope, address, answerDraft);
    const unsentAnswerText = unsentAnswers.map(({ words }) => words).join("\n");
    const channelFiles = agents.state.channelFiles;
    notices.render(
      <WorkspaceNotices
        sessionStatus={sessionStatus}
        unsavedLines={[briefState.draft.words, agents.state.channelDraft.words, ...agents.agentDraftWords(), companion.state.designNote?.words ?? "", unsentAnswerText, ...documentDrafts.unsent()].filter(Boolean)}
        fileNames={[...briefState.draft.fileNames, ...channelFiles.map((file) => file.name)]}
        readError={workspace === null && !readError?.workspaceReplaced ? null : readError}
        otherProject={sessionState.otherProject?.session.project_name}
        openFailed={sessionState.openFailed}
        replacementLinkRejected={sessionState.replacementLinkRejected}
        onOpenOtherProject={sessionCtrl.openOtherProject}
        onStayOnPage={sessionCtrl.dismissLink}
        updateStatus={sessionState.updateStatus}
        updateProgress={sessionState.updateProgress}
        uiBuildChanged={sessionState.buildChanged}
        selectedFileNames={[...briefState.files, ...channelFiles].map(({ name }) => name)}
        disabled={disabled}
        onInstallUpdate={() => void sessionCtrl.installUpdate()}
        onCheckUpdateRestart={(target) => void sessionCtrl.checkUpdate(target)}
        onReloadPage={sessionCtrl.reloadPage}
      />,
    );
    if (workspace === null || session === null) {
      view.dataset.stage = "loading";
      viewRoot.render(readError?.workspaceReplaced ? null : <p className="workspace-status">{readError?.message ?? "Loading project…"}</p>);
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
        onClick={() => companion.toggleDesignUpdates(card.change_id)}>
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
      setAsideChange,
      (agreement) => void updateBuild({ operation: "restore_set_aside_change", payload: agreement }),
    );
    const buildAvailability = pendingBuild !== undefined || proposalPending ? "unavailable" : actionAvailability;
    const buildRunAction = buildRunActionState(actionAvailability, target?.id, pendingBuild, missingAgreementTitle, proposalPending);
    const agreementPhase = agreementAction?.visit === visit ? agreementAction.phase : undefined;
    const buildRecovery = agreementPhase === undefined && !showBuild && address.kind === "change" && !address.discover &&
      address.proposal?.saved !== true && address.proposal?.design === undefined && selected?.brief.change_id === address.id &&
      selected.design !== undefined ? designBuildRecovery(workspace, {
        change_id: address.id, request_revision: selected.design.revision.request_revision,
      }, buildAdmission, pendingBuild?.operation === "add_to_build" ? pendingBuild.payload : undefined) : undefined;
    const buildErrorForView = buildError ?? (buildAdmission?.receivedOnOtherVisit === visit && buildRecovery?.message === undefined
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
    const { buildWork, guideWork, backgroundWork, stageAgents, working } = selectStageActivity(
      address, workspace, subjectError === null || selected?.design !== undefined ? selected : null,
      buildDetails, showBuild, disconnected, verdictError === null ? verdict : null);
    const barBuild = buildBarStatus(openBuild, targetProgress, buildDetails, team.roles, buildWork?.working ?? new Set());
    const settledWorkers = showBuild ? settledBuildWorkerHandles(targetProgress, buildDetails, team.roles) : undefined;
    const agentsAttention = !disconnected && hasAgentAttentionWaiting(waiting, settledWorkers);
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
      <>
        <WorkspaceBar
          project={projectHasChanges || hasCurrentDesign || address.kind === "project-design" || !isUnblockedNewWorkspace(workspace.adoption)
            ? session.project_name : "Highbay"}
          subject={subject} earlierProposalLatest={latestFromEarlierProposal(address, selected)}
          agreed={agreedSubject} merged={mergedSubject}
          address={address}
          needsYouTray={
            <WorkspaceNeedsYouTray
              workspace={workspace} changes={changes}
              disconnected={disconnected}
              disabled={disabled}
              showChannelLink={showAgents}
              serviceTitles={serviceTitles}
              singleServiceKey={singleServiceKey}
              agents={agents}
              onNavigate={navigate}
              onRefresh={() => refresh()}
            />
          }
          buildStatus={!showBuild ? barBuild?.label : undefined}
          buildStatusAttention={!showBuild ? barBuild?.attention : undefined}
          buildStatusPulse={!showBuild ? barBuild?.pulse : undefined}
          buildAddress={!showBuild ? buildAddress : undefined}
          pauseBuild={!showBuild && pauseBuildHandler !== undefined ? { state: buildRunAction, run: pauseBuildHandler } : undefined}
          pausedBuild={targetProgress?.paused && !showBuild ? buildAddress : undefined}
          disconnected={disconnected}
          onNavigate={navigate}
          onNewChange={() => {
            navigate({ kind: "project" });
            window.requestAnimationFrame(() => {
              const field = document.querySelector("textarea[name=brief]");
              if (field instanceof HTMLTextAreaElement) field.focus();
            });
          }}
          onSupport={companion.openSupport}
          onReference={() => { adoption.closeEvidence(); companion.state.referenceOpen = true; render(); }}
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
          <p className="recovery-banner" role="alert">{proposalError}</p>
        )}
        <CopyUpdateReviews workspace={workspace} scope={{ visit, session }} availability={actionAvailability}
          endOpenBuild={openBuildExit(workspace, included[0]?.setAside, buildAvailability, selectSetAside)}
          request={request} onRefresh={() => void refresh()}>
          {(openCopyReview) => <WorkspaceStageBody openCopyReview={openCopyReview}
            draftScope={draftScope}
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
          buildOutcome={buildOutcome}
          buildRecovery={buildRecovery}
          agreementPhase={agreementPhase}
          mergedDesign={mergedDesign}
          verdict={verdict}
          verdictError={verdictError}
          verdictActionError={verdictActions.state.error}
          verdictPending={verdictActions.state.pending}
          onSelectSetAside={selectSetAside}
          onMergeVerdict={verdictActions.merge}
          onCheckTargetAgain={(targetID, before) => void verdictActions.checkTargetAgain(targetID, before)}
          selected={selected} changeTitle={subject}
          subjectError={address.kind !== "project-design" ? subjectError : currentDesign.state.error === null ? null : { message: currentDesign.state.error }}
          proposalError={proposalError}
          proposalPending={proposalPending}
          questionDraft={questionDraft}
          unsentAnswers={unsentAnswers}
          onDraftAnswer={(nextDraft, question, source) => {
            if (answerKey === null) return;
            const value = editProposalAnswer(proposalAnswerEditTarget(answerKey, questionDraft), nextDraft, question, source);
            answerDraft = { key: answerKey, value };
            render();
            return value;
          }}
          historyButton={historyButton}
          exportAgreed={exportAgreed}
          request={request}
          documentDrafts={documentDrafts}
          buildLaunchDraft={buildLaunchDraft}
          onChangeBuildLaunchChoice={(currentDraft, role, choice) => {
            buildLaunchDraft = { ...currentDraft, choices: { ...currentDraft.choices, [role]: choice } };
            render();
          }}
          onAgreeProposal={(payload, addTo, approved, pending) => void agreeProposal(payload, addTo, approved, pending)}
          onUpdateProposal={updateProposal}
          requestActions={briefState.requestActions}
          savedServiceChoices={briefState.savedServiceChoices}
          savedStrategyChoices={briefState.savedStrategyChoices}
          onChangeSavedService={(changeID, service) => brief.setSavedServiceChoice(changeID, service)}
          onChangeSavedStrategy={(changeID, strategy) => brief.setSavedStrategyChoice(changeID, strategy)}
          onStartSavedBrief={brief.startSavedBrief}
          onSendBrief={(changeID) => void brief.sendBrief(changeID)}
          onContinueDesign={(changeID, commit) => void brief.continueDesign(changeID, commit)}
          composer={composer}
          hasUnsavedRequest={brief.hasUnsavedDraft()}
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
          setAside={setAside} includedSetAside={includedSetAside}
          onCloseSetAside={() => { setAside = undefined; render(); }}
          card={card} selected={selected} mergedDesign={mergedDesign} session={session} workspace={workspace} working={working} changes={changes}
          buildStatus={heading} serviceTitles={serviceTitles} singleServiceKey={singleServiceKey} settledWorkerHandles={settledWorkers}
          adoption={adoption} request={request} agents={agents} companion={companion} onNavigate={navigate} onRender={render}
        />
      </>,
    );
  }

  listenForPageEvents({
    view,
    toggleQuickMessage: agents.toggleQuickMessage,
    hidden: () => { followRequest?.abort(); },
    shown: () => {
      render();
      void sessionCtrl.probe();
      void follow();
    },
    asksBeforeLeaving: () => !sessionCtrl.state.confirmedReload && unsaved(),
    followHistory: onPopState,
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

bootstrapViewsPage();
