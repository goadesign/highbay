// The Highbay workspace opens its browser session, follows the saved project,
// and keeps local draft edits separate from accepted briefs.
import "./zod-jitless";
import React from "react";
import { createRoot } from "react-dom/client";
import { agreementKey, buildBarStatus, buildHeading, settledBuildWorkerHandles } from "./features/build/build-model";
import type { PausableBuild, SetAsideSelection } from "./features/build/build-view";
import { SignedOutView } from "./features/project/session-view";
import { keepDocumentDrafts } from "./features/inspect/document-drafts";
import { Button, StageBannerProvider, WorkspaceBar, type AgreedDiagramExport, type QuestionDraft } from "./ui";
import { activeCrewFaces, hasLiveManagedWork, roleNeedsRecovery } from "./domain/roles";
import { isUnblockedNewWorkspace } from "./domain/adoption";
import type { AgentChoices } from "./domain/launch-choices";
import { addressFromURL, type VerdictAddress, type WorkspaceAddress, workspaceURL } from "./domain/journey";
import type {
  BuildAgreement, ChangeBuild, ChangeRevision,
  Operations, StudioSnapshot, TestFindings, WorkspaceOverview,
} from "./types";
import { createAdoptionController } from "./workspace-adoption-controller";
import { createAgentsController } from "./workspace-agents-controller";
import { createBriefController } from "./workspace-brief-controller";
import { createCompanionController } from "./workspace-companion-controller";
import { WorkspaceNotices, WorkspaceOverlays, WorkspaceStageBanner } from "./workspace-overlays";
import {
  addressForBuildTarget, agreementRowFor, browserLink, browserPause, clearProposalRevisionDrafts,
  confirmationFor, followProposal, hasMissingAgreementTitle, hasUnsentProposalDraft, isTrialVerified,
  proposalAnswerKey, readBookmarkedVerdict, readProposalAnswer,
  resetWorkspaceScroll, saveStoredValue, selectedDesignRevisionFor, shouldShowStageYouCallout,
  showsOpenBuild, stageScrollKey, stageWorkCardMode,
  submittedBatchDecisionKeys, unsentProposalDraftText, verdictAt,
  workspaceStageAddressesFor, workspaceStageFor,
  type AddAgreements, type BuildOperation, type BuildStartFailure,
  type SelectedChangeContent, type VerdictRead,
} from "./workspace-route";
import { createSessionController } from "./workspace-session-controller";
import { WorkspaceStageBody } from "./workspace-stage-body";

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
  const notices = createRoot(noticesElement);
  let address = addressFromURL(window.location.search);
  let lastScrollKey: string | null = null;
  let workspace: WorkspaceOverview | null = null;
  let buildDetails: ChangeBuild["build"] | null = null;
  let buildDesign: { targetID: string; snapshot: StudioSnapshot } | null = null;
  let testFindings: TestFindings | null = null;
  let testFindingsError: string | undefined;
  let buildPending = false;
  let buildError: string | undefined;
  let buildStartFailure: BuildStartFailure | undefined;
  let buildOutcome: string | undefined;
  let buildToPause: PausableBuild | undefined;
  let verdictRead: VerdictRead | null = null;
  let verdictError: string | null = null;
  let verdictActionError: string | undefined;
  let verdictPending = false;
  let verdictSetAside: SetAsideSelection | undefined;
  let mergedDesign: StudioSnapshot | null = null;
  let selected: SelectedChangeContent | null = null;
  let readError: string | null = null;
  let subjectError: string | null = null;
  let proposalError: string | null = null;
  let proposalPending = false;
  let answerDraft: { key: string; value: QuestionDraft } | null = null;
  let reconnecting = false;
  // Keep the active read and its cancellation together so callers can wait
  // for a newer read of the same page when their own read is interrupted.
  let refreshRequest: { address: WorkspaceAddress; controller: AbortController; result: Promise<boolean> } | null = null;
  let followRequest: AbortController | null = null;
  let buildLaunchDraft: { revision: string; choices: AgentChoices; skipPermissions: boolean } | null = null;

  const sessionCtrl = createSessionController({
    render,
    refresh,
    follow: () => { void follow(); },
    abortFollow: () => { followRequest?.abort(); },
    hasExistingWorkspace: () => workspace !== null,
    setReconnecting: (value) => { reconnecting = value; },
    onSessionChanged: () => {
      refreshRequest?.controller.abort();
      refreshRequest = null;
      buildStartFailure = undefined;
      verdictRead = null;
      adoption.resetSession();
      companion.resetSession();
      agents.resetSession();
    },
    onInitialRefreshSucceeded: async () => { await brief.recoverDraft(true); },
  });
  const request = sessionCtrl.request;
  const canAct = () => sessionCtrl.isActive() && !reconnecting;
  const adoption = createAdoptionController({
    request,
    refresh,
    render,
    canAct,
    announceStatus: (text) => { status.textContent = text; },
  });
  const agents = createAgentsController({
    request,
    refresh,
    render,
    canAct,
    isSessionActive: sessionCtrl.isActive,
  });
  const brief = createBriefController({
    request,
    refresh,
    render,
    canAct,
    announceStatus: (text) => { status.textContent = text; },
    onBriefAccepted: (accepted) => navigate({ kind: "change", id: accepted.change_id }, { brief: accepted }),
    onBriefUpdated: (updated) => {
      if (selected?.brief.change_id === updated.change_id) {
        selected = { ...selected, brief: updated };
        render();
      }
    },
    getTeam: () => workspace?.team,
    getAdoption: () => workspace?.adoption,
    agents,
  });
  const companion = createCompanionController({
    request,
    refresh,
    render,
    canAct,
    readError: () => readError,
    announceStatus: (text) => { status.textContent = text; },
    openChannel: () => agents.openChannel(),
    getMergedDesign: () => mergedDesign,
    setMergedDesign: (next) => { mergedDesign = next; },
  });
  const documentDrafts = keepDocumentDrafts({
    submit: (input) => request("submit_design_update", input),
    available: () => sessionCtrl.isActive() && !reconnecting && sessionCtrl.state.pendingLink === null,
    changed: render,
    refresh: () => { void refresh(); },
  });
  const exportAgreed: AgreedDiagramExport = (input) => request("export_agreed_design_view", input);

  function unsaved(): boolean {
    return brief.hasUnsavedDraft() || agents.hasUnsavedDraft() || (companion.state.designNote?.words.length ?? 0) > 0 ||
      hasUnsentProposalDraft(address, answerDraft) || documentDrafts.unsent().length > 0;
  }

  function navigate(next: WorkspaceAddress, content: SelectedChangeContent | null = null, skipRefresh = false) {
    const currentWalk = address.kind === "change" ? address.proposal?.walk : undefined;
    const nextWalk = next.kind === "change" ? next.proposal?.walk : undefined;
    const inspect = (address.kind === "change" && address.proposal?.design !== undefined) ||
      (next.kind === "change" && next.proposal?.design !== undefined);
    const sameDesignRead = (currentWalk !== undefined || nextWalk !== undefined || inspect) && next.kind === "change" &&
      content?.brief.change_id === next.id && next.proposal !== undefined &&
      (next.proposal.revision === content.design?.revision.request_revision ||
        (next.proposal.design !== undefined && next.proposal.revision === content.earlierDesign?.request_revision));
    const sameMergedRead = address.kind === "project-design" && next.kind === "project-design" &&
      mergedDesign !== null && subjectError === null;
    const sameWalkFlow = sameDesignRead && currentWalk?.kind === "flow" && nextWalk?.kind === "flow" &&
      currentWalk.flowKey === nextWalk.flowKey;
    if (workspaceURL(next) !== workspaceURL(address)) {
      window.history.pushState(null, "", workspaceURL(next));
    }
    address = next;
    selected = content;
    verdictError = null;
    verdictActionError = undefined;
    subjectError = null;
    proposalError = null;
    buildError = undefined;
    brief.clearWakeMessage();
    render();
    if (!sameWalkFlow) view.focus();
    if (!skipRefresh && !sameDesignRead && !sameMergedRead) void refresh();
  }

  async function refresh(): Promise<boolean> {
    if (!sessionCtrl.isActive()) return false;
    const session = sessionCtrl.state.session;
    const current = address;
    refreshRequest?.controller.abort();
    const controller = new AbortController();
    let read = { address: current, controller, result: refreshOnce(current, controller) };
    refreshRequest = read;
    let updated = await read.result;
    while (!updated && read.controller.signal.aborted && sessionCtrl.state.session === session &&
      sessionCtrl.isActive() && address === current && refreshRequest?.address === current && refreshRequest !== read) {
      read = refreshRequest;
      updated = await read.result;
    }
    return updated && sessionCtrl.state.session === session && sessionCtrl.isActive() && address === read.address;
  }

  function editingProposal(current: WorkspaceAddress): boolean {
    if (current.kind !== "change" || current.proposal === undefined) return false;
    return proposalPending || (selected?.brief.change_id === current.id && selected.newerProposal !== undefined) ||
      hasUnsentProposalDraft(current, answerDraft) ||
      (companion.state.designNote?.changeID === current.id) ||
      Boolean(document.activeElement?.closest(".ui-question-card")) ||
      (current.proposal.design?.kind === "document" &&
        (document.activeElement?.matches("textarea[data-document-offset]") ||
          documentDrafts.hasUnsent(current.id, current.proposal.design.file)));
  }

  // Refresh one address from the workspace and the reads its view requires.
  async function refreshOnce(current: WorkspaceAddress, controller: AbortController): Promise<boolean> {
    const repository = current.kind === "project-design" ? request("get_studio_snapshot", {}, controller.signal) : null;
    const [overview, latestDesign] = await Promise.all([request("get_workspace", {}, controller.signal), repository]);
    if (controller.signal.aborted) return false;
    if (!overview.ok) {
      if (overview.kind !== "session") {
        reconnecting = true;
        readError = overview.message;
      }
      render();
      return false;
    }
    const latest = overview.result;
    if (!await companion.refreshLiveTrialIfOpen(controller.signal)) return false;
    if (!await agents.refreshConversationIfNeeded(latest.team, latest.waiting, controller.signal)) return false;
    if (latestDesign?.ok) {
      mergedDesign = latestDesign.result;
      subjectError = null;
    } else if (latestDesign !== null) {
      if (latestDesign.kind === "session") return false;
      subjectError = latestDesign.message;
    }

    const openBuild = latest.open_build;
    const showsBuild = showsOpenBuild(current, openBuild);
    if (showsBuild && openBuild !== undefined) {
      const targetID = openBuild.target_progress?.target.id;
      const [read, design] = await Promise.all([
        openBuild.target_progress === undefined ? null : request("get_build", { change_id: openBuild.change_id }, controller.signal),
        targetID === undefined || buildDesign?.targetID === targetID ? null : request("get_studio_snapshot", {
          change_id: openBuild.change_id, request_revision: openBuild.request_revision,
        }, controller.signal),
      ]);
      if (controller.signal.aborted || (read !== null && !read.ok && read.kind === "session")) return false;
      if (design !== null && targetID !== undefined) {
        if (!design.ok && design.kind === "session") return false;
        buildDesign = design.ok && design.result.subject_kind === "confirmed" &&
          design.result.change_id === openBuild.change_id && design.result.request_revision === openBuild.request_revision
          ? { targetID, snapshot: design.result } : null;
      }
      const saved = read?.ok ? read.result.build : null;
      const testReport = saved?.state === "started" && targetID !== undefined &&
        saved.target_progress?.target.id === targetID && saved.test_writer.tests.state === "needs_changes" ? saved : null;
      const found = testReport === null ? null : await request("get_test_findings", { change_id: openBuild.change_id }, controller.signal);
      if (controller.signal.aborted || (found !== null && !found.ok && found.kind === "session")) return false;
      buildDetails = saved;
      testFindings = null;
      testFindingsError = undefined;
      if (testReport !== null && found !== null) {
        const check = testReport.test_writer.tests;
        if (found.ok && found.result.change_id === openBuild.change_id && found.result.request_revision === testReport.request_revision &&
          found.result.started_at === testReport.started_at && found.result.report === testReport.test_writer.report &&
          check.state === "needs_changes" && found.result.checked_at === check.checked_at) {
          testFindings = found.result;
        } else {
          testFindingsError = found.ok ? "The test report changed while opening its findings." : found.message;
        }
      }
      subjectError = read === null || read.ok ? null : read.message;
    } else if (current.kind === "verdict") {
      const read = await readBookmarkedVerdict(current, controller.signal, request);
      if (!read.ok) {
        if (read.aborted) return false;
        verdictError = read.error ?? null;
      } else {
        verdictRead = read.read;
        verdictError = null;
      }
    } else if (current.kind === "change" && !showsBuild) {
      if (latest.unreadable.some((item) => item.change_id === current.id)) {
        subjectError = "Retry or ask the Architect to check the saved design.";
      } else {
        const hasProposal = current.proposal !== undefined ||
          latest.designing.some((item) => item.change_id === current.id && item.state === "proposal") ||
          latest.merged.some((item) => item.change_id === current.id) ||
          latest.agreement_summaries.some((item) => item.change_id === current.id);
        const [briefRead, proposal] = await Promise.all([
          request("read_submitted_brief", { change_id: current.id }, controller.signal),
          hasProposal ? request("get_change", { change_id: current.id }, controller.signal) : null,
        ]);
        if (controller.signal.aborted) return false;
        const issue = !briefRead.ok ? briefRead : proposal !== null && !proposal.ok ? proposal : null;
        if (issue?.kind === "network") {
          reconnecting = true;
          readError = issue.message;
          render();
          return false;
        }
        if (issue?.kind === "session") return false;
        if (!briefRead.ok) {
          subjectError = briefRead.message;
        } else if (proposal !== null && !proposal.ok) {
          subjectError = proposal.message;
        } else if (proposal === null) {
          selected = { brief: briefRead.result };
          subjectError = null;
        } else if (current.discover === true) {
          const card = proposal.result;
          documentDrafts.observe(card.change_id, card.design_updates?.items ?? []);
          selected = { brief: briefRead.result, card };
          subjectError = null;
        } else {
          const card = proposal.result;
          documentDrafts.observe(card.change_id, card.design_updates?.items ?? []);
          const pendingVerdict = verdictAt(current, card, latest.waiting);
          if (pendingVerdict !== undefined) {
            workspace = latest;
            navigate({ kind: "verdict", id: pendingVerdict.change_id, runID: pendingVerdict.run_id });
            return false;
          }
          const published = card.proposed_revision ?? card;
          const opened = current.proposal;
          const changed = opened !== undefined && opened.revision !== published.request_revision;
          const keepDraft = () => changed && !opened.saved && editingProposal(current);
          const retain = selected?.brief.change_id === current.id &&
            selected.design?.revision.request_revision === opened?.revision ? selected : null;
          if (keepDraft() && retain !== null) {
            selected = { ...retain, newerProposal: published.request_revision };
            subjectError = null;
          } else {
            const requested = changed && (opened.saved || keepDraft()) ? opened.revision : published.request_revision;
            const snapshot = await request("get_studio_snapshot", {
              change_id: current.id, request_revision: requested,
            }, controller.signal);
            if (controller.signal.aborted) return false;
            if (!snapshot.ok && snapshot.kind === "session") return false;
            const resolved = snapshot.ok && snapshot.result.request_revision === requested ? snapshot.result : undefined;
            if (keepDraft()) {
              const earlierDesign = requested === opened?.revision ? resolved : undefined;
              selected = { ...(retain ?? { brief: briefRead.result, card, earlierDesign }), newerProposal: published.request_revision };
              subjectError = null;
            } else if (resolved !== undefined) {
              const revision = requested === published.request_revision ? published :
                requested === card.request_revision ? card : undefined;
              selected = revision === undefined ? { brief: briefRead.result, card, earlierDesign: resolved } :
                { brief: briefRead.result, card, design: { revision, snapshot: resolved } };
              subjectError = null;
              if (changed && !opened.saved) {
                address = followProposal(current, published, resolved);
                if (refreshRequest?.controller === controller) refreshRequest.address = address;
                window.history.replaceState(null, "", workspaceURL(address));
              }
            } else {
              subjectError = !snapshot.ok ? snapshot.message : "The design changed while you were opening it.";
            }
          }
        }
      }
    }
    if (controller.signal.aborted) return false;
    workspace = latest;
    agents.reconcileRoles(latest.team.roles);
    reconnecting = false;
    readError = null;
    documentDrafts.resume();
    render(address !== current);
    const agreement = selected?.design?.snapshot.agreement?.state;
    if (!agents.state.optionsChecked && (current.kind === "project" || agreement === "ready" || agreement === "skeptic_running")) {
      void agents.refreshOptions();
    }
    return true;
  }

  async function mergeVerdict(
    operation: "approve_and_merge" | "merge_change",
    payload: Operations["merge_change"]["request"],
    before: VerdictAddress,
  ) {
    if (verdictPending || !canAct()) return;
    verdictPending = true;
    verdictActionError = undefined;
    render();
    const merged = await request(operation, payload);
    if (address === before && merged.ok) {
      navigate({ kind: "verdict", id: payload.change_id, runID: merged.result.run_id });
    } else if (address === before && !merged.ok && merged.kind !== "session") {
      await refresh();
      if (address === before) verdictActionError = merged.message;
    }
    verdictPending = false;
    render();
  }

  async function checkTargetAgain(targetID: string, build: WorkspaceAddress, before: VerdictAddress) {
    if (verdictPending || !canAct()) return;
    verdictPending = true;
    verdictActionError = undefined;
    render();
    const accepted = await request("verify_build_target", { target_id: targetID });
    if (address === before && accepted.ok) navigate(build);
    else if (address === before && !accepted.ok && accepted.kind !== "session") {
      verdictActionError = accepted.message;
    }
    verdictPending = false;
    render();
  }

  // updateBuild refreshes workspace state before navigating to the active build target.
  async function updateBuild(action: BuildOperation, before = address) {
    if (buildPending || !canAct()) return;
    buildPending = true;
    buildError = undefined;
    buildOutcome = undefined;
    const owner = sessionCtrl.state.session;
    const { operation, payload } = action;
    const hadBuild = workspace?.open_build !== undefined;
    render();
    const updated = await request(operation, payload);
    const add = action.operation === "add_to_build" ? action.payload : undefined;
    const acceptedTarget = updated.ok && "target" in updated.result ? updated.result.target : undefined;
    if (owner === sessionCtrl.state.session && acceptedTarget !== undefined) {
      buildStartFailure = undefined;
    }
    const refreshed = updated.ok || updated.status === 409 || (add !== undefined && updated.kind !== "session")
      ? await refresh() : false;
    if (owner !== sessionCtrl.state.session || !sessionCtrl.isActive()) {
      buildPending = false;
      render();
      return;
    }
    const liveTarget = refreshed ? workspace?.open_build?.target_progress?.target : acceptedTarget;
    const additionAccepted = add !== undefined && liveTarget !== undefined &&
      add.agreements.every((agreement) => liveTarget.agreements.some((member) => agreementKey(member) === agreementKey(agreement)));
    const rejectedBeforeAdmission = !updated.ok &&
      (updated.body?.name === "not_found" || updated.body?.name === "conflict" || updated.body?.name === "unprocessable");
    const startRefused = add?.base.kind === "no_open_build" && (refreshed || rejectedBeforeAdmission) &&
      workspace?.open_build === undefined && !updated.ok && updated.body !== undefined;
    if (startRefused) {
      buildStartFailure = { request: add, reason: updated.message };
      const saved = add.agreements[add.agreements.length - 1];
      if (address === before) navigate({ kind: "change", id: saved.change_id, proposal: { revision: saved.request_revision } });
    } else if (add !== undefined && (updated.ok || liveTarget !== undefined)) {
      buildStartFailure = undefined;
    }
    if (refreshed && updated.ok && operation === "set_aside_change" && hadBuild && workspace?.open_build === undefined) {
      buildOutcome = "The build ended.";
      if (address === before) navigate({ kind: "project" });
    } else if (liveTarget !== undefined && address === before &&
      (additionAccepted || (updated.ok && operation === "run_checks_again"))) {
      const next = addressForBuildTarget(liveTarget.agreements);
      if (workspaceURL(next) !== workspaceURL(address) || selected !== null) navigate(next);
    }
    if (!updated.ok && !additionAccepted && !startRefused) {
      buildError = updated.message;
    }
    buildPending = false;
    render();
  }

  async function agreeProposal(
    payload: Operations["confirm_intent"]["request"],
    addTo: AddAgreements["base"] | undefined,
    approved: readonly BuildAgreement[],
    pending: readonly ChangeRevision[],
  ) {
    if (proposalPending || buildPending || !canAct()) return;
    const before = address;
    const owner = sessionCtrl.state.session;
    proposalPending = true;
    proposalError = null;
    render();
    try {
      const cards = await Promise.all(pending.map((ref) => request("get_change", { change_id: ref.change_id })));
      const confirmations = [];
      for (const [index, card] of cards.entries()) {
        const expected = pending[index];
        if (!card.ok) {
          if (address === before) proposalError = card.message;
          return;
        }
        const proposed = card.result.proposed_revision ?? (card.result.status === "needs_confirmation" ? card.result : undefined);
        if (card.result.change_id !== expected.change_id || proposed?.request_revision !== expected.request_revision) {
          if (address === before) proposalError = "An earlier proposal changed. Review the current proposals before agreeing.";
          await refresh();
          return;
        }
        confirmations.push(confirmationFor(expected.change_id, proposed));
      }
      const agreements = [...approved];
      for (const confirmation of [...confirmations, payload]) {
        if (sessionCtrl.state.session !== owner || !sessionCtrl.isActive()) return;
        const agreed = await request("confirm_intent", confirmation);
        if (!agreed.ok) {
          if (address === before) proposalError = agreed.message;
          await refresh();
          return;
        }
        agreements.push({ change_id: agreed.result.change_id, request_revision: agreed.result.request_revision });
      }
      if (sessionCtrl.state.session !== owner || !sessionCtrl.isActive()) return;
      const agreement = agreements[agreements.length - 1];
      if (addTo !== undefined) {
        await updateBuild({ operation: "add_to_build", payload: { agreements, base: addTo } }, before);
        if (sessionCtrl.state.session !== owner || !sessionCtrl.isActive()) return;
      }
      if (address === before && !showsOpenBuild(address, workspace?.open_build)) {
        const openBuild = workspace?.open_build;
        const members = openBuild?.target_progress?.target.agreements ??
          (openBuild === undefined ? undefined : [openBuild]);
        if (members !== undefined && (addTo === undefined || buildError === undefined)) {
          navigate(addressForBuildTarget(members));
        } else {
          const startError = buildError;
          navigate({ kind: "change", id: agreement.change_id, proposal: { revision: agreement.request_revision } });
          buildError = startError;
        }
      }
    } finally {
      proposalPending = false;
      render();
    }
  }

  async function updateProposal<K extends "answer_decisions" | "decline_revision" | "defer_proposal" | "send_team_message">(
    operation: K, payload: Operations[K]["request"], next: WorkspaceAddress,
  ) {
    if (proposalPending || !canAct()) return;
    const before = address;
    proposalPending = true;
    proposalError = null;
    render();
    const result = await request(operation, payload);
    proposalPending = false;
    const answer = proposalAnswerKey(before);
    if (result.ok && operation === "send_team_message" && answer !== null) {
      saveStoredValue(answer, null);
      if (answerDraft?.key === answer) answerDraft = null;
    }
    if (result.ok && operation === "answer_decisions") {
      for (const key of submittedBatchDecisionKeys(payload)) {
        saveStoredValue(key, null);
        if (answerDraft?.key === key) answerDraft = null;
      }
    }
    if (address !== before) {
      render();
      return;
    }
    if (result.ok) navigate(next);
    else {
      if (result.status === 409) await refresh();
      if (address === before && selected?.newerProposal === undefined) proposalError = result.message;
      render();
    }
  }

  async function follow() {
    if (followRequest !== null || !sessionCtrl.isActive() || document.hidden || sessionCtrl.isRestarting()) return;
    const controller = new AbortController();
    followRequest = controller;
    try {
      while (!controller.signal.aborted && sessionCtrl.isActive() && !document.hidden) {
        if (workspace === null || reconnecting) {
          if (await refresh()) continue;
        } else {
          const version = workspace.version;
          const result = await request("wait_for_changes", { since: version }, controller.signal);
          if (result.ok) {
            if (result.result.version === version) continue;
            void sessionCtrl.probe();
            if (await refresh()) continue;
            await browserPause(waitRetryMS, controller.signal);
            continue;
          }
          if (result.kind === "aborted" || result.kind === "session") break;
          refreshRequest?.controller.abort();
          reconnecting = true;
          readError = result.message;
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
    const sessionState = sessionCtrl.state;
    const sessionStatus = sessionState.status;
    const session = sessionState.session;
    const briefState = brief.state;
    root.dataset.session = sessionStatus;
    const disabled = sessionStatus !== "active" || reconnecting || sessionCtrl.isUpdating();
    const answerKey = proposalAnswerKey(address);
    const questionDraft = answerDraft?.key === answerKey ? answerDraft.value : readProposalAnswer(answerKey);
    const unsentAnswer = unsentProposalDraftText(address, answerDraft);
    const channelFiles = agents.state.channelFiles;
    notices.render(
      <WorkspaceNotices
        sessionStatus={sessionStatus}
        unsavedLines={[briefState.draft.words, agents.state.channelDraft.words, companion.state.designNote?.words ?? "", unsentAnswer, ...documentDrafts.unsent()].filter(Boolean)}
        fileNames={[...briefState.draft.fileNames, ...channelFiles.map((file) => file.name)]}
        showReconnecting={readError !== null && workspace !== null && sessionStatus === "active"}
        hasPendingLink={sessionState.pendingLink !== null}
        openingPendingLink={sessionState.openingPendingLink}
        replacementLinkRejected={sessionState.replacementLinkRejected}
        onOpenPendingLink={() => {
          const link = sessionState.pendingLink;
          if (link === null) return;
          void sessionCtrl.signIn(link, () => {
            brief.discardDraft();
            agents.discardDrafts();
            companion.discardDesignNote();
            if (answerKey !== null) saveStoredValue(answerKey, null);
            if (address.kind === "change" && address.proposal !== undefined) clearProposalRevisionDrafts(address.id, address.proposal.revision);
            answerDraft = null;
            documentDrafts.discard();
          }).then(() => documentDrafts.resume());
        }}
        onStayOnPage={() => {
          sessionState.pendingLink = null;
          sessionState.replacementLinkRejected = false;
          documentDrafts.resume();
          render();
        }}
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

    if (sessionStatus === "starting") {
      view.dataset.stage = "starting";
      viewRoot.render(<p className="workspace-status">Opening Highbay…</p>);
      return;
    }
    if (sessionStatus === "signed-out") {
      view.dataset.stage = "signed-out";
      viewRoot.render(<SignedOutView {...sessionState.signedOut} />);
      return;
    }
    if (workspace === null || session === null) {
      view.dataset.stage = "loading";
      viewRoot.render(<p className="workspace-status">{readError ?? "Loading project…"}</p>);
      return;
    }

    const { team, waiting, unreadable } = workspace;
    const openBuild = workspace.open_build;
    const targetProgress = openBuild?.target_progress;
    const target = targetProgress?.target;
    const agreementTitles = new Map(workspace.agreement_summaries.map((item) => [agreementKey(item), item.summary]));
    const activeTitles = (target?.agreements ?? []).flatMap((item) => {
      const summary = agreementTitles.get(agreementKey(item));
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
    const refusedAgreement = buildStartFailure?.request.agreements.at(-1);
    const refusedStart = openBuild === undefined &&
      address.kind === "change" && address.proposal?.walk === undefined &&
      address.proposal?.design === undefined && address.proposal?.decision === undefined &&
      refusedAgreement !== undefined && refusedAgreement.change_id === current &&
      refusedAgreement.request_revision === viewedRevision ? buildStartFailure : undefined;
    const stage = workspaceStageFor(address, {
      showBuild,
      hasRefusedStart: refusedStart !== undefined,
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
    const subject = (subjectRevision === undefined ? undefined : workspace.agreement_summaries.find((item) =>
      item.change_id === current && item.request_revision === subjectRevision)?.summary) ??
      changes.find((change) => change.change_id === current)?.summary ??
      unreadable.find((change) => change.change_id === current)?.summary ??
      (current === null ? undefined : selected?.design?.revision.summary ?? card?.summary);
    const changeUpdates = card?.design_updates;
    const pendingUpdates = changeUpdates?.pending_count ?? 0;
    const historyButton = card === undefined || changeUpdates === undefined ? undefined : (
      <Button variant="ghost" onClick={() => companion.showDesignUpdates(card.change_id)}>
        {pendingUpdates > 0 ? `Design updates · ${pendingUpdates} pending` : "Design updates"}
      </Button>
    );
    const verdict = address.kind === "verdict" && verdictRead?.address === workspaceURL(address) ? verdictRead : null;
    const composer = brief.renderComposer(!projectHasChanges, disabled);

    const missingAgreementTitle = hasMissingAgreementTitle(workspace, target?.agreements, agreementTitles);
    const agreementRow = (agreement: BuildAgreement) => agreementRowFor(agreement, agreementTitles);
    const activeServerTarget = targetProgress?.target;
    const included = activeServerTarget === undefined ? [] : activeServerTarget.agreements.map((agreement) => ({
      ...agreementRow(agreement),
      setAside: missingAgreementTitle ? undefined
        : () => void updateBuild({
          operation: "set_aside_change",
          payload: { agreement, from: { kind: "current_target", target_id: activeServerTarget.id } },
        }),
    }));
    const waitingForBuild = workspace.waiting_agreements;
    const readyAgreementKeys = new Set(readyAgreements.map(agreementKey));
    const waitingAgreements = waitingForBuild.map((agreement) => ({
      ...agreementRow(agreement),
      detail: readyAgreements.length < waitingForBuild.length && readyAgreementKeys.has(agreementKey(agreement)) ? "Ready to add" : undefined,
    }));
    const preparingAgreements = workspace.preparing_agreements.map(agreementRow);
    const setAsideAgreements = workspace.set_aside_agreements.map((agreement) => ({
      ...agreementRow(agreement),
      restore: () => void updateBuild({ operation: "restore_set_aside_change", payload: agreement }),
    }));
    const buildBusy = disabled || buildPending || proposalPending;
    const buildAddress = target === undefined ? { kind: "build" } as const : addressForBuildTarget(target.agreements);
    const latestRun = targetProgress?.verification?.latest_attempt;
    const waitingResult = waiting.find(({ request }) => request.type === "verdict" && request.value.target_id === target?.id)?.request;
    const resultRunID = waitingResult?.type === "verdict"
      ? waitingResult.value.run_id
      : latestRun?.state !== "running" ? latestRun?.run_id : undefined;
    const openTrial = companion.state.liveTrial;
    const buildVerdict: VerdictAddress | undefined =
      openBuild !== undefined && resultRunID !== undefined
        ? { kind: "verdict", id: openBuild.change_id, runID: resultRunID } : undefined;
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
    const barBuild = buildBarStatus(openBuild, targetProgress, buildDetails, team.roles);
    const disconnected = sessionStatus === "ended" || reconnecting;
    const unansweredYouMatch = agents.unansweredForYouWithContext(team, waiting);
    const unansweredYouMessage = unansweredYouMatch?.message;
    const settledWorkers = showBuild ? settledBuildWorkerHandles(targetProgress, buildDetails, team.roles) : undefined;
    const hasBlockedRole = !disconnected && team.roles.some((role) =>
      !(role.state === "error" && settledWorkers?.has(role.handle)) && roleNeedsRecovery(role));
    const workMode = stageWorkCardMode({
      address, stage, openBuild, showBuild, waiting, readyProposals: workspace.ready_proposals, changeID: current ?? openBuild?.change_id,
    });
    const showYouCallout = shouldShowStageYouCallout({
      address, workMode, channelOpen: agents.state.open && agents.state.tab === "channel", match: unansweredYouMatch,
    });
    const baseTitle = subject !== undefined ? `${subject} · ${session.project_name} · Highbay` : `${session.project_name} · Highbay`;
    document.title = document.hidden && (unansweredYouMessage !== undefined || hasBlockedRole)
      ? `(1) ${baseTitle}`
      : baseTitle;

    viewRoot.render(
      <>
        <WorkspaceBar
          project={projectHasChanges || address.kind === "project-design" || !isUnblockedNewWorkspace(workspace.adoption)
            ? session.project_name : "Highbay"}
          subject={subject}
          agreed={agreedSubject}
          address={address}
          stage={stage}
          stageAddresses={workspaceStageAddressesFor(address, {
            showBuild, openBuild, waiting: workspace.waiting, verdict, buildAddress, buildVerdict,
            selectedDesignRevision: selectedDesignRevisionFor(selected, workspace.ready_proposals, current),
          })}
          showAgents={projectHasChanges || hasActiveAgent || agents.state.open || unansweredYouMessage !== undefined || hasBlockedRole}
          agentsAttention={unansweredYouMessage !== undefined || hasBlockedRole}
          agentsWorking={!disconnected && hasLiveManagedWork(team.roles)}
          activeFaces={activeCrewFaces(team.roles)}
          buildStatus={barBuild?.label}
          buildStatusAttention={barBuild?.attention}
          buildStatusPulse={barBuild?.pulse}
          statusUnknown={unreadable.length > 0}
          onPauseBuild={targetProgress?.paused === false && targetProgress.setup.progress.state !== "stopped" ? () => {
            buildToPause = {
              title: buildTitle,
              pause: () => void updateBuild({ operation: "pause_build", payload: { target_id: targetProgress.target.id } }),
            };
            render();
          } : undefined}
          pauseBuildDisabled={buildBusy || missingAgreementTitle}
          pausedBuild={targetProgress?.paused && !showBuild ? buildAddress : undefined}
          disconnected={disconnected}
          reviewCount={waiting.length}
          agentsOpen={agents.state.open}
          onNavigate={navigate}
          onNewChange={() => {
            navigate({ kind: "project" });
            window.requestAnimationFrame(() => {
              const field = document.querySelector("textarea[name=brief]");
              if (field instanceof HTMLTextAreaElement) field.focus();
            });
          }}
          onSupport={companion.openSupport}
          onReference={() => { companion.state.referenceOpen = true; render(); }}
          onAgents={agents.toggle}
        />
        {buildError === undefined || showBuild || address.kind === "project" ? null : (
          <p className="recovery-banner" role="alert">{buildError}</p>
        )}
        {proposalError === null || address.kind !== "change" || address.proposal?.walk === undefined ? null : (
          <p className="recovery-banner" role="alert">{proposalError}</p>
        )}
        <StageBannerProvider value={
          <WorkspaceStageBanner
            address={address} stage={stage} team={team} waiting={waiting}
            readyProposals={workspace.ready_proposals} changeID={current ?? openBuild?.change_id}
            openBuild={openBuild} showBuild={showBuild} settledWorkerHandles={settledWorkers}
            disconnected={disconnected} disabled={disabled}
            agents={agents} serviceTitles={serviceTitles} singleServiceKey={singleServiceKey}
          />
        }>
          <WorkspaceStageBody
          projectName={session.project_name}
          address={address}
          stage={stage}
          workspace={workspace}
          bannerMessageID={showYouCallout ? unansweredYouMessage?.id : undefined}
          disconnected={disconnected}
          disabled={disabled}
          buildBusy={buildBusy}
          showBuild={showBuild}
          heading={heading}
          buildTitle={buildTitle}
          buildAddress={buildAddress}
          buildVerdict={buildVerdict}
          building={building}
          missingAgreementTitle={missingAgreementTitle}
          agreementRow={agreementRow}
          included={included}
          waitingAgreements={waitingAgreements}
          preparingAgreements={preparingAgreements}
          setAsideAgreements={setAsideAgreements}
          buildDetails={buildDetails}
          buildDesign={buildDesign}
          testFindings={testFindings}
          testFindingsError={testFindingsError}
          buildError={buildError}
          buildOutcome={buildOutcome}
          refusedStart={refusedStart}
          refusedAgreement={refusedAgreement}
          mergedDesign={mergedDesign}
          verdict={verdict}
          verdictError={verdictError}
          verdictActionError={verdictActionError}
          verdictPending={verdictPending}
          onSelectVerdictSetAside={(selection) => { verdictSetAside = selection; render(); }}
          onMergeVerdict={(op, payload, before) => void mergeVerdict(op, payload, before)}
          onCheckTargetAgain={(targetID, build, before) => void checkTargetAgain(targetID, build, before)}
          selected={selected}
          subjectError={subjectError}
          proposalError={proposalError}
          proposalPending={proposalPending}
          currentChangeID={current}
          questionDraft={questionDraft}
          unsentAnswer={unsentAnswer}
          onDraftAnswer={(nextDraft) => {
            if (answerKey === null) return;
            answerDraft = { key: answerKey, value: nextDraft };
            saveStoredValue(answerKey, JSON.stringify(nextDraft));
            render();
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
          onChangeBuildLaunchPermissions={(currentDraft, skipPermissions) => {
            buildLaunchDraft = { ...currentDraft, skipPermissions };
            render();
          }}
          onAgreeProposal={(payload, addTo, approved, pending) => void agreeProposal(payload, addTo, approved, pending)}
          onUpdateProposal={(op, payload, next) => void updateProposal(op, payload, next)}
          waking={briefState.waking}
          wakeMessage={briefState.wakeMessage}
          startingSavedBrief={briefState.startingSaved}
          startSavedBriefMessage={briefState.startSavedMessage}
          savedServiceChoices={briefState.savedServiceChoices}
          savedStrategyChoices={briefState.savedStrategyChoices}
          onChangeSavedService={(changeID, service) => brief.setSavedServiceChoice(changeID, service)}
          onChangeSavedStrategy={(changeID, strategy) => brief.setSavedStrategyChoice(changeID, strategy)}
          onStartSavedBrief={(changeID, commit, service, strategy) => void brief.startSavedBrief(changeID, commit, service, strategy)}
          onSendBrief={(changeID) => void brief.sendBrief(changeID)}
          composer={composer}
          adoption={adoption}
          serviceTitles={serviceTitles}
          singleServiceKey={singleServiceKey}
          agents={agents}
          companion={companion}
          onNavigate={navigate}
          onRefresh={() => void refresh()}
          onRender={render}
          onUpdateBuild={(action, before) => void updateBuild(action, before)}
        />
        </StageBannerProvider>
        <WorkspaceOverlays
          address={address}
          stage={stage}
          disconnected={disconnected}
          disabled={disabled}
          buildBusy={buildBusy}
          buildToPause={buildToPause}
          onClosePauseBuild={() => {
            if (buildToPause === undefined) return;
            buildToPause = undefined;
            render();
          }}
          verdictSetAside={verdictSetAside}
          onCloseVerdictSetAside={() => { verdictSetAside = undefined; render(); }}
          trialChecking={Boolean(openTrial?.fromBuild && activeServerTarget?.id === openTrial.subject.target_id && targetProgress?.assembled_commit === openTrial.subject.candidate_commit && latestRun?.state === "running")}
          trialVerified={isTrialVerified({ openTrial, activeServerTargetID: activeServerTarget?.id, activeAssembledCommit: targetProgress?.assembled_commit, latestRun, verdict })}
          card={card} selected={selected} mergedDesign={mergedDesign} session={session} workspace={workspace} changes={changes}
          buildStatus={heading} serviceTitles={serviceTitles} singleServiceKey={singleServiceKey}
          adoption={adoption} agents={agents} companion={companion} onNavigate={navigate} onRender={render}
        />
      </>,
    );
  }

  document.getElementById("highbay-skip-link")?.addEventListener("click", (event) => {
    event.preventDefault();
    view.focus();
  });
  document.addEventListener("keydown", (event) => {
    if (event.defaultPrevented || !(event.metaKey || event.ctrlKey) || event.altKey || event.shiftKey) return;
    if (event.key.toLowerCase() !== "j") return;
    const target = event.target;
    if (target instanceof HTMLElement && target.closest(".xterm") !== null) return;
    event.preventDefault();
    agents.toggleQuickMessage();
  });
  document.addEventListener("visibilitychange", () => {
    if (document.hidden) followRequest?.abort();
    else {
      render();
      void sessionCtrl.probe();
      void follow();
    }
  });
  window.addEventListener("beforeunload", (event) => {
    if (!sessionCtrl.state.confirmedReload && unsaved()) event.preventDefault();
  });
  window.addEventListener("popstate", () => {
    address = addressFromURL(window.location.search);
    selected = null;
    subjectError = null;
    verdictError = null;
    verdictActionError = undefined;
    companion.resetSession();
    brief.clearWakeMessage();
    render();
    void refresh();
  });
  window.addEventListener("hashchange", () => {
    const link = browserLink();
    if (link === null) return;
    window.history.replaceState(null, "", window.location.pathname + window.location.search);
    if (unsaved()) {
      sessionCtrl.state.pendingLink = link;
      sessionCtrl.state.replacementLinkRejected = false;
      render();
    } else void sessionCtrl.signIn(link);
  });

  const link = browserLink();
  if (window.location.hash !== "") window.history.replaceState(null, "", window.location.pathname + window.location.search);
  render();
  void sessionCtrl.signIn(link);
}

bootstrapViewsPage();
