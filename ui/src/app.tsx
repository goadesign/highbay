// The Highbay workspace opens its browser session, follows the saved project,
// and keeps local draft edits separate from accepted briefs.
import "./zod-jitless";
import React from "react";
import { createRoot } from "react-dom/client";
import { type BriefDraft, briefSubmission, clearBriefDraft, restoreBriefDraft, storeBriefDraft } from "./features/brief/brief-model";
import { BriefComposer } from "./features/brief/brief-composer";
import { BriefSources, BriefView, OriginalBrief } from "./features/brief/brief-view";
import { agreementKey, buildHeading, buildServices, buildWorkerName } from "./features/build/build-model";
import { AgreedBuildDesign, BuildChannelActivity, BuildStartRefused, BuildTestFindings, BuildView, PauseBuildDialog,
  ProjectBuildBand, ProjectSetAside, SetAsideDialog,
  type PausableBuild, type SetAsideSelection } from "./features/build/build-view";
import { NeedsYou, ProjectHome, WorkspaceReference } from "./features/project/project-view";
import { SessionEndedNotice, SignedOutView, type SignedOutReason } from "./features/project/session-view";
import { UpdateBanner, type UpdateProgress } from "./features/project/update-view";
import { SupportInfo } from "./features/project/support-info";
import { VerdictView } from "./features/verdict/verdict-view";
import { VerificationEvidenceView } from "./features/verdict/verification-evidence";
import { LiveTrialDialog } from "./features/verdict/live-trial-dialog";
import { ProjectChannel } from "./features/agents/project-channel";
import { ModelsView } from "./features/agents/models-view";
import { ProposalView } from "./features/proposal/proposal-view";
import { ProposalAgreement, type ProposalAgreementProps } from "./features/proposal/proposal-agreement";
import { SentWalkCorrection, WalkCorrection, WalkView } from "./features/walk/walk-view";
import { InspectView } from "./features/inspect/inspect-view";
import { DesignUpdates } from "./features/inspect/design-updates";
import { keepDocumentDrafts } from "./features/inspect/document-drafts";
import type { DocumentEditing } from "./features/inspect/design-document";
import {
  Button, Dock, Icon, LaunchChoicesBox, ModalDialog, TerminalPane, Textarea, TextInput, WorkspaceBar, WorkspaceLink,
  WorkspaceStage, renderMessageMarkdown, type AgreedDiagramExport, type QuestionDraft,
} from "./ui";
import { ROLE_TITLES, activeCrewFaces, formatSenderName, type AgentRole } from "./domain/roles";
import { agentIsRunning, choicesForLaunch, installedClient, type AgentChoices } from "./domain/launch-choices";
import { addressFromURL, type DesignPosition, type VerdictAddress, type WorkspaceAddress, workspaceURL } from "./domain/journey";
import { encodeAttachments } from "./domain/attachments";
import { matchingGeneratedMarkers } from "./domain/document-text";
import { designChangePosition } from "./domain/design-path";
import { send } from "./transport";
import type {
  BrowserSession, BuildAgreement, BuildVerificationList, ChangeBuild, ChangeCard, ChangeRevision, DesignUpdate, ListTeamAgentOptionsResponseBody,
  LiveTargetStatus, LiveTargetTrialRef, ModelConnection, OperationName, Operations, ProposedRevision, RoleAgentChoice, StudioSnapshot, SubmittedBrief, TeamConversation,
  TeamRoleState, TestFindings, TraceSpan, UpdateStatusResult, VerificationReviewResult, WorkspaceOverview,
} from "./types";
const sessionKey = "highbay.session";
const channelDraftKey = "highbay.channel-draft";
const channelReplyKey = "highbay.channel-reply";
const waitRetryMS = 4000;
const updateDeadlineMS = 30000;

type SessionStatus = "starting" | "active" | "ended" | "signed-out";
type AgentsTab = "channel" | "terminals" | "models";
type DesignNoteContext =
  | { kind: "correction" }
  | { kind: "walk"; location: string; flowKey: string }
  | { kind: "document"; location: string };
type BuildAction = "add_to_build" | "pause_build" | "resume_build" | "finish_build_setup" | "start_build_workers" |
  "set_aside_change" | "restore_set_aside_change" | "rebuild_from_scratch" | "run_checks_again";
type BuildOperation = { [K in BuildAction]: { operation: K; payload: Operations[K]["request"] } }[BuildAction];
type AddAgreements = Operations["add_to_build"]["request"];

// A refused start can be retried using the exact saved agreements and launch choices.
interface BuildStartFailure {
  request: AddAgreements;
  reason: string;
}

// VerdictRead holds the evidence for the addressed run and its own build history.
interface VerdictRead {
  address: string;
  result: VerificationReviewResult;
  history: BuildVerificationList;
}

function browserLink(): string | null {
  return new URLSearchParams(window.location.hash.slice(1)).get("link") || null;
}

function storedValue(key: string): string | null {
  try {
    return window.localStorage.getItem(key);
  } catch {
    return null;
  }
}

/** lastDocumentEdit finds the last accepted update for a file that matches the requested state. */
function lastDocumentEdit(items: readonly DesignUpdate[], file: string, match: (status: DesignUpdate["status"]) => boolean) {
  for (let index = items.length - 1; index >= 0; index--) {
    const item = items[index];
    if (item.input.kind === "document_edit" && item.input.path === file && match(item.status)) {
      return { update_id: item.update_id, source: item.source, input: item.input, status: item.status };
    }
  }
}

/** pendingDocumentEdit finds the accepted text still in progress for this file. */
function pendingDocumentEdit(items: readonly DesignUpdate[], file: string) {
  return lastDocumentEdit(items, file, ({ state }) => state === "pending" || state === "applying" || state === "needs_attention");
}

function saveStoredValue(key: string, value: string | null) {
  try {
    if (value === null) window.localStorage.removeItem(key);
    else window.localStorage.setItem(key, value);
  } catch {
    // A session remains usable in this tab when browser storage is unavailable.
  }
}

// proposalAnswerKey ties unfinished answers to the exact question the person saw.
function proposalAnswerKey(address: WorkspaceAddress): string | null {
  if (address.kind !== "change" || address.proposal?.decision === undefined) return null;
  return "highbay.proposal-answer:" + JSON.stringify([address.id, address.proposal.revision, address.proposal.decision]);
}

// confirmationFor sends the stored examples and answers of the proposal the owner selected.
function confirmationFor(changeID: string, revision: ChangeCard | ProposedRevision): Operations["confirm_intent"]["request"] {
  return { change_id: changeID, request_revision: revision.request_revision,
    answers: revision.draft_answers ?? {}, examples: revision.examples };
}

// readProposalAnswer validates the browser's saved draft before using it in the question.
function readProposalAnswer(key: string | null): QuestionDraft {
  const stored = key === null ? null : storedValue(key);
  if (stored !== null) {
    try {
      const draft: unknown = JSON.parse(stored);
      if (draft !== null && typeof draft === "object" && "choice" in draft && "words" in draft &&
        typeof draft.choice === "string" && typeof draft.words === "string") {
        return { choice: draft.choice, words: draft.words };
      }
    } catch {
      // An incomplete browser draft cannot supply an answer.
    }
  }
  return { choice: "", words: "" };
}

// verdictAt selects the exact waiting run and agreement without displacing a newer proposal.
function verdictAt(address: WorkspaceAddress, card: ChangeCard, waiting: WorkspaceOverview["waiting"]) {
  if (address.kind === "change" && (address.proposal !== undefined || card.proposed_revision !== undefined)) return undefined;
  if (address.kind !== "change" && address.kind !== "verdict") return undefined;
  const match = waiting.find(({ request }) => request.type === "verdict" &&
    request.value.change_id === address.id && request.value.request_revision === card.request_revision &&
    (address.kind !== "verdict" || request.value.run_id === address.runID));
  return match?.request.type === "verdict" ? match.request.value : undefined;
}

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
  let session: BrowserSession | null = null;
  let sessionStatus: SessionStatus = "starting";
  let signedOut: { reason: SignedOutReason; message: string } = { reason: "no-link", message: "" };
  let pendingLink: string | null = null;
  let linkRead = 0;
  let address = addressFromURL(window.location.search);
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
  let liveTrial: { subject: LiveTargetTrialRef; fromBuild: boolean } | undefined;
  let trialLive: LiveTargetStatus | undefined;
  let trialModel: ModelConnection | undefined;
  let trialError: string | undefined;
  let trialNotice: string | undefined;
  let trialPending = false;
  let mergedDesign: StudioSnapshot | null = null;
  let savingLayout = false;
  let layoutError: string | null = null;
  let conversation: TeamConversation | null = null;
  let readConversationVersion: string | undefined;
  let selected: {
    brief: SubmittedBrief;
    card?: ChangeCard;
    design?: { revision: ChangeCard | ProposedRevision; snapshot: StudioSnapshot };
    earlierDesign?: StudioSnapshot;
  } | null = null;
  let readError: string | null = null;
  let subjectError: string | null = null;
  let proposalError: string | null = null;
  let proposalPending = false;
  let agreeingChangeID: string | undefined;
  let answerDraft: { key: string; value: QuestionDraft } | null = null;
  let reconnecting = false;
  let refreshRequest: AbortController | null = null;
  let followRequest: AbortController | null = null;
  let draft = restoreBriefDraft();
  let files: File[] = [];
  let saving = false;
  let draftMessage: string | null = null;
  let waking = false;
  let wakeMessage: string | null = null;
  let agentsOpen = false;
  let agentsTab: AgentsTab = "channel";
  let agentsOpener: HTMLElement | null = null;
  let agentOptionsChecked = false;
  let agentOptions: ListTeamAgentOptionsResponseBody | null = null;
  let refreshingOptions = false;
  let optionsError: string | null = null;
  let modelDraft: AgentChoices = {};
  let buildLaunchDraft: { revision: string; choices: AgentChoices; skipPermissions: boolean } | null = null;
  let teamActionPending = false;
  let teamActionError: string | null = null;
  let channelWords = storedValue(channelDraftKey) ?? "";
  const restoredReply = Number(storedValue(channelReplyKey));
  let channelReply = Number.isSafeInteger(restoredReply) && restoredReply > 0 ? restoredReply : undefined;
  let channelFiles: File[] = [];
  let channelRecipient: "team" | "guide" = "team";
  let sendingMessage = false;
  let channelError: string | null = null;
  let channelReadError: string | null = null;
  let designNote: { key: string; changeID: string; subject: string; words: string; error: string | null;
    context: DesignNoteContext } | null = null;
  let sentWalkNote: { location: string; words: string } | null = null;
  let sendingDesignNote = false;
  let openDesignUpdates: string | null = null;
  let designUpdatePending = false;
  let designUpdateError: string | null = null;
  let editablePath: { changeID: string; file: string; path?: string; error?: string } | null = null;
  let terminal: TeamRoleState | null = null;
  let terminalAutoFocus = false;
  let restartRole = false;
  let terminalRevision = 0;
  let terminalError: string | null = null;
  let supportOpen = false;
  let supportRefreshing = false;
  let supportRefreshed = false;
  let referenceOpen = false;
  let supportError: string | null = null;
  let traces: TraceSpan[] = [];
  let updateStatus: UpdateStatusResult | null = null;
  let updateProgress: UpdateProgress | null = null;
  let buildChanged = false;
  let confirmedReload = false;
  const documentDrafts = keepDocumentDrafts({
    submit: (input) => request("submit_design_update", input),
    available: () => sessionStatus === "active" && !reconnecting && pendingLink === null,
    changed: render,
    refresh: () => { void refresh(); },
  });
  const exportAgreed: AgreedDiagramExport = (input) => request("export_agreed_design_view", input);

  function unsaved(): boolean {
    const key = proposalAnswerKey(address);
    const answer = answerDraft?.key === key ? answerDraft.value : readProposalAnswer(key);
    return draft.words.length > 0 || draft.fileNames.length > 0 ||
      channelWords.length > 0 || channelFiles.length > 0 || (designNote?.words.length ?? 0) > 0 ||
      answer.choice !== "" || answer.words !== "" || documentDrafts.unsent().length > 0;
  }

  function saveDraft(next: BriefDraft) {
    draft = next;
    storeBriefDraft(draft);
    render();
  }

  function acceptBrief(brief: SubmittedBrief) {
    clearBriefDraft(draft);
    draft = restoreBriefDraft();
    files = [];
    draftMessage = null;
    status.textContent = "Added to Designing.";
    navigate({ kind: "change", id: brief.change_id }, { brief });
  }

  async function request<K extends OperationName>(op: K, payload: Operations[K]["request"], signal?: AbortSignal) {
    const sentSession = session;
    const outcome = await send(sentSession?.session ?? null, op, payload, signal);
    if (!outcome.ok && outcome.kind === "session" && session === sentSession) {
      if (storedValue(sessionKey) === sentSession?.session) saveStoredValue(sessionKey, null);
      followRequest?.abort();
      sessionStatus = "ended";
      render();
    }
    return outcome;
  }

  function navigate(next: WorkspaceAddress, content: typeof selected = null) {
    const currentWalk = address.kind === "change" ? address.proposal?.walk : undefined;
    const nextWalk = next.kind === "change" ? next.proposal?.walk : undefined;
    const inspect = (address.kind === "change" && address.proposal?.design !== undefined) ||
      (next.kind === "change" && next.proposal?.design !== undefined);
    const sameDesignRead = (currentWalk !== undefined || nextWalk !== undefined || inspect) && next.kind === "change" &&
      content?.brief.change_id === next.id && next.proposal !== undefined &&
      (next.proposal.revision === content.design?.revision.request_revision ||
        next.proposal.design !== undefined && next.proposal.revision === content.earlierDesign?.request_revision);
    const sameMergedRead = address.kind === "project-design" && next.kind === "project-design" && mergedDesign !== null && subjectError === null;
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
    wakeMessage = null;
    render();
    if (!sameWalkFlow) view.focus();
    if (!sameDesignRead && !sameMergedRead) void refresh();
  }

  // readVerdict reads the bookmarked run even after it stops requiring attention.
  async function readVerdict(current: VerdictAddress, controller: AbortController): Promise<boolean> {
    const signal = controller.signal;
    const origin = await request("review_verification", { run_id: current.runID }, signal);
    if (signal.aborted || (!origin.ok && origin.kind === "session")) return false;
    if (!origin.ok) {
      verdictError = origin.message;
      return true;
    }
    const run = origin.result;
    if (run.run_id !== current.runID ||
      !run.agreements.some((agreement) => agreement.change_id === current.id)) {
      verdictError = "This result does not belong to the change in the link.";
      return true;
    }
    const history = await request("list_target_verifications", { target_id: run.target_id }, signal);
    if (signal.aborted || (!history.ok && history.kind === "session")) return false;
    if (!history.ok) {
      verdictError = history.message;
      return true;
    }
    let result = run;
    const selectedRun = current.evidence?.kind === "runs" ? current.evidence.runID : run.run_id;
    if (selectedRun !== run.run_id) {
      const member = history.result.runs.find((item) => item.run_id === selectedRun);
      if (member === undefined) {
        verdictError = "The selected check does not belong to this build.";
        return true;
      }
      const evidence = await request("review_verification", { run_id: selectedRun }, signal);
      if (signal.aborted || (!evidence.ok && evidence.kind === "session")) return false;
      if (!evidence.ok) {
        verdictError = evidence.message;
        return true;
      }
      if (evidence.result.run_id !== member.run_id || evidence.result.target_id !== member.target_id) {
        verdictError = "The selected check changed while it was opening.";
        return true;
      }
      result = evidence.result;
    }
    verdictRead = { address: workspaceURL(current), result, history: history.result };
    verdictError = null;
    return true;
  }

  async function refresh(): Promise<boolean> {
    if (sessionStatus !== "active") return false;
    refreshRequest?.abort();
    const controller = new AbortController();
    refreshRequest = controller;
    const current = address;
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
    const openTrial = liveTrial;
    if (openTrial !== undefined) {
      const [live, model] = await Promise.all([
        request("get_live_target", {}, controller.signal),
        request("get_model_connection", {}, controller.signal),
      ]);
      if (controller.signal.aborted || (!live.ok && live.kind === "session") || (!model.ok && model.kind === "session")) return false;
      if (liveTrial === openTrial) {
        trialLive = live.ok ? live.result : undefined;
        trialModel = model.ok ? model.result : undefined;
        if (!live.ok) trialError = live.message;
        else if (!model.ok) trialError = model.message;
      }
    }
    const observedConversationVersion = latest.team.conversation_version;
    if (agentsOpen && agentsTab === "channel" && (conversation?.team !== latest.team.team ||
      conversation.chorus_status !== latest.team.chorus_status || observedConversationVersion === undefined ||
      observedConversationVersion !== readConversationVersion)) {
      const chat = await request("get_team_conversation", {}, controller.signal);
      if (controller.signal.aborted || (!chat.ok && chat.kind === "session")) return false;
      if (chat.ok) {
        conversation = chat.result;
        // A later Chorus view can arrive between the workspace and conversation reads.
        // Retain the version observed before the read so the next refresh can catch it.
        readConversationVersion = observedConversationVersion;
        channelReadError = conversation.chorus_status === "unavailable" ? "Project channel is offline." : null;
      } else {
        channelReadError = chat.message;
      }
    }
    if (latestDesign?.ok) {
      mergedDesign = latestDesign.result;
      subjectError = null;
    } else if (latestDesign !== null) {
      if (latestDesign.kind === "session") return false;
      subjectError = latestDesign.message;
    }

    const openBuild = latest.open_build;
    const buildAgreement = openBuild?.target_progress?.target.agreements;
    const showsBuild = current.kind === "build" || (current.kind === "change" && current.proposal === undefined &&
      buildAgreement?.some((item) => item.change_id === current.id));
    if (showsBuild && openBuild?.target_progress !== undefined) {
      const targetID = openBuild.target_progress.target.id;
      const [read, design] = await Promise.all([
        request("get_build", { change_id: openBuild.change_id }, controller.signal),
        buildDesign?.targetID === targetID ? null : request("get_studio_snapshot", {
          change_id: openBuild.change_id, request_revision: openBuild.request_revision,
        }, controller.signal),
      ]);
      if (controller.signal.aborted || (!read.ok && read.kind === "session")) return false;
      if (design !== null) {
        if (!design.ok && design.kind === "session") return false;
        buildDesign = design.ok && design.result.subject_kind === "confirmed" &&
          design.result.change_id === openBuild.change_id && design.result.request_revision === openBuild.request_revision
          ? { targetID, snapshot: design.result } : null;
      }
      const saved = read.ok ? read.result.build : null;
      const testReport = saved?.state === "started" && saved.target_progress?.target.id === openBuild.target_progress.target.id &&
        saved.test_writer.tests.state === "needs_changes" ? saved : null;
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
      subjectError = read.ok ? null : read.message;
    } else if (current.kind === "verdict") {
      if (!await readVerdict(current, controller)) return false;
    } else if (current.kind === "change") {
      if (latest.unreadable.some((item) => item.change_id === current.id)) {
        subjectError = "Retry or ask the Architect to check the saved design.";
      } else {
        const hasProposal = (current.kind === "change" && current.proposal !== undefined) ||
          latest.designing.some((item) => item.change_id === current.id && item.state === "proposal") ||
          latest.merged.some((item) => item.change_id === current.id) ||
          latest.agreement_summaries.some((item) => item.change_id === current.id);
        const [brief, proposal] = await Promise.all([
          request("read_submitted_brief", { change_id: current.id }, controller.signal),
          hasProposal ? request("get_change", { change_id: current.id }, controller.signal) : null,
        ]);
        if (controller.signal.aborted) return false;
        const issue = !brief.ok ? brief : proposal !== null && !proposal.ok ? proposal : null;
        if (issue?.kind === "network") {
          reconnecting = true;
          readError = issue.message;
          render();
          return false;
        }
        if (issue?.kind === "session") return false;
        if (!brief.ok) {
          subjectError = brief.message;
        } else if (proposal !== null && !proposal.ok) {
          subjectError = proposal.message;
        } else if (proposal === null) {
          selected = { brief: brief.result };
          subjectError = null;
        } else {
          const card = proposal.result;
          documentDrafts.observe(card.change_id, card.design_updates?.items ?? []);
          const pendingVerdict = verdictAt(current, card, latest.waiting);
          if (pendingVerdict !== undefined) {
            workspace = latest;
            navigate({ kind: "verdict", id: pendingVerdict.change_id, runID: pendingVerdict.run_id });
            return false;
          } else {
            const revision = current.proposal === undefined
              ? card.proposed_revision ?? card
              : card.proposed_revision?.request_revision === current.proposal.revision ? card.proposed_revision : card;
            const earlier = current.proposal !== undefined && revision.request_revision !== current.proposal.revision;
            if (earlier && current.proposal?.design === undefined && agreeingChangeID !== current.id) {
              subjectError = "This proposal has changed.";
            } else {
              const requested = current.proposal?.revision ?? revision.request_revision;
              const snapshot = await request("get_studio_snapshot", {
                change_id: current.id, request_revision: requested,
              }, controller.signal);
              if (controller.signal.aborted) return false;
              if (snapshot.ok && snapshot.result.request_revision === requested) {
                selected = earlier ? { brief: brief.result, card, earlierDesign: snapshot.result } :
                  { brief: brief.result, card, design: { revision, snapshot: snapshot.result } };
                subjectError = null;
              } else if (!snapshot.ok && snapshot.kind === "session") return false;
              else {
                subjectError = !snapshot.ok ? snapshot.message : "The design changed while you were opening it.";
              }
            }
          }
        }
      }
    }
    workspace = latest;
    reconnecting = false;
    readError = null;
    documentDrafts.resume();
    render();
    const agreement = selected?.design?.snapshot.agreement?.state;
    if (!agentOptionsChecked && (current.kind === "project" || agreement === "ready" || agreement === "skeptic_running")) {
      void refreshAgentOptions();
    }
    return true;
  }

  // mergeVerdict sends the selected report and observed destination unchanged.
  async function mergeVerdict(
    operation: "approve_and_merge" | "merge_change",
    payload: Operations["merge_change"]["request"],
    before: VerdictAddress,
  ) {
    if (verdictPending || reconnecting || sessionStatus !== "active") return;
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

  // checkTargetAgain verifies the current assembled target and opens its active Build.
  async function checkTargetAgain(targetID: string, build: WorkspaceAddress, before: VerdictAddress) {
    if (verdictPending || reconnecting || sessionStatus !== "active") return;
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

  // openLiveTrial follows the workspace's live-target observations while the panel is open.
  function openLiveTrial(subject: LiveTargetTrialRef, fromBuild: boolean) {
    liveTrial = { subject, fromBuild };
    trialLive = undefined;
    trialModel = undefined;
    trialError = undefined;
    trialNotice = undefined;
    render();
    void refresh();
  }

  // updateLiveTrial refreshes the observed processes and model only after a saved action.
  async function updateLiveTrial<K extends "send_team_message" | "stop_live_target" | "configure_model">(
    operation: K, payload: Operations[K]["request"], notice?: string,
  ): Promise<boolean> {
    const trial = liveTrial;
    if (trial === undefined || trialPending || reconnecting || sessionStatus !== "active") return false;
    trialPending = true;
    trialError = undefined;
    trialNotice = undefined;
    render();
    const updated = await request(operation, payload);
    if (liveTrial === trial) {
      if (updated.ok || updated.status === 409) await refresh();
      if (liveTrial === trial) {
        if (updated.ok) trialNotice = notice;
        else if (updated.kind !== "session") trialError = updated.message;
      }
    }
    trialPending = false;
    render();
    return updated.ok;
  }

  // updateBuild sends the agreements and target the person saw, then reads the owner again.
  async function updateBuild(action: BuildOperation, before = address) {
    if (buildPending || reconnecting || sessionStatus !== "active") return;
    buildPending = true;
    buildError = undefined;
    buildOutcome = undefined;
    const owner = session;
    const { operation, payload } = action;
    const hadBuild = workspace?.open_build !== undefined;
    render();
    const updated = await request(operation, payload);
    const add = action.operation === "add_to_build" ? action.payload : undefined;
    const refreshed = updated.ok || updated.status === 409 || (add !== undefined && updated.kind !== "session")
      ? await refresh() : false;
    if (owner !== session) {
      buildPending = false;
      render();
      return;
    }
    const acceptedTarget = updated.ok && "target" in updated.result ? updated.result.target : undefined;
    const liveTarget = refreshed ? workspace?.open_build?.target_progress?.target : acceptedTarget;
    const additionAccepted = add !== undefined && liveTarget !== undefined &&
      add.agreements.every((agreement) => liveTarget.agreements.some((member) => agreementKey(member) === agreementKey(agreement)));
    // These declared refusals happen before admission, even if a simultaneous
    // workspace update supersedes this action's follow-up read.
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
      const next: WorkspaceAddress = liveTarget.agreements.length === 1
        ? { kind: "change", id: liveTarget.agreements[0].change_id } : { kind: "build" };
      if (workspaceURL(next) !== workspaceURL(address)) navigate(next);
    }
    if (!updated.ok && !additionAccepted && !startRefused) {
      buildError = updated.message;
    }
    buildPending = false;
    render();
  }

  // diagramLayoutKey ties an unfinished arrangement to the merged commit it was drawn against.
  function diagramLayoutKey(viewKey: string): string {
    return "highbay.diagram-layout:" + JSON.stringify([mergedDesign?.head_commit, viewKey]);
  }

  // diagramLayoutDraft reads the browser draft only when it holds a view object.
  function diagramLayoutDraft(viewKey: string): string | null {
    const stored = storedValue(diagramLayoutKey(viewKey));
    if (stored === null) return null;
    try {
      const layout: unknown = JSON.parse(stored);
      return layout !== null && typeof layout === "object" && !Array.isArray(layout) ? stored : null;
    } catch {
      return null;
    }
  }

  // saveLayout stages the view, then asks Highbay to write the shared arrangement.
  async function saveLayout(viewKey: string) {
    if (savingLayout || reconnecting || sessionStatus !== "active" || mergedDesign?.subject_kind !== "repository_head") return;
    const before = mergedDesign;
    const key = diagramLayoutKey(viewKey);
    const layout = diagramLayoutDraft(viewKey);
    savingLayout = true;
    layoutError = null;
    render();
    if (layout !== null) {
      const staged = await request("save_diagram_layout", { view_key: viewKey, view_layout_json: layout });
      if (!staged.ok) {
        layoutError = staged.message;
        savingLayout = false;
        render();
        return;
      }
      if (storedValue(key) === layout) saveStoredValue(key, null);
      if (mergedDesign === before) mergedDesign = {
        ...before, layout_json: staged.result.layout_json, baseline_layout_dirty: staged.result.baseline_layout_dirty,
      };
    }
    const written = await request("write_baseline_layout", {});
    savingLayout = false;
    if (written.ok) {
      status.textContent = "Saved " + written.result.path + ".";
      await refresh();
    } else {
      layoutError = written.message;
      render();
    }
  }

  async function refreshAgentOptions() {
    if (refreshingOptions || sessionStatus !== "active") return;
    agentOptionsChecked = true;
    refreshingOptions = true;
    optionsError = null;
    render();
    const result = await request("list_team_agent_options", {});
    refreshingOptions = false;
    if (result.ok) agentOptions = result.result;
    else optionsError = result.message;
    render();
  }

  function briefLaunch() {
    const team = workspace?.team;
    const guide = team?.roles.find((role) => role.role === "guide");
    const roles: AgentRole[] = agentIsRunning(guide) ? ["skeptic"] : ["guide", "skeptic"];
    const choices: AgentChoices = {
      guide: draft.architectChoice ?? agentOptions?.suggested_choices.guide,
      skeptic: draft.skepticChoice ?? agentOptions?.suggested_choices.skeptic,
    };
    const agents = agentOptions?.agents ?? [];
    return { roles, choices, agents };
  }

  async function recoverDraft(openAccepted: boolean): Promise<boolean> {
    if (!draft.attempted) return true;
    const result = await request("recover_brief_submission", { submission_key: draft.key });
    if (!result.ok) {
      draftMessage = result.message;
      return false;
    }
    if (result.result.submission.type === "saved") {
      if (openAccepted) acceptBrief(result.result.submission.value);
      return false;
    }
    saveDraft({ ...draft, attempted: false });
    draftMessage = null;
    return true;
  }

  async function submitDraft() {
    if (saving || reconnecting || sessionStatus !== "active") return;
    saving = true;
    draftMessage = null;
    render();
    try {
      if (draft.attempted) {
        await recoverDraft(true);
        return;
      }
      if (draft.words.trim() === "") return;
      if (files.length < draft.fileNames.length) {
        draftMessage = "Attach the selected files again or remove them before starting.";
        return;
      }
      const launch = briefLaunch();
      if (launch.roles.includes("guide") && installedClient(launch.agents, launch.choices.guide) === undefined) return;
      const choices = choicesForLaunch(launch.roles, launch.choices, launch.agents, draft.skipPermissions);
      const payload = {
        ...await briefSubmission(draft, files),
        architect_choice: choices.guide,
        skeptic_choice: choices.skeptic,
      };
      saveDraft({ ...draft, attempted: true });
      const result = await request("submit_brief", payload);
      if (result.ok) acceptBrief(result.result);
      else {
        draftMessage = result.message;
        if (result.status === 400 || result.status === 422) saveDraft({ ...draft, attempted: false });
      }
    } catch {
      draftMessage = "A selected file could not be read. Remove it and attach it again.";
    } finally {
      saving = false;
      render();
    }
  }

  async function sendBrief(changeID: string) {
    if (waking || reconnecting || sessionStatus !== "active") return;
    waking = true;
    wakeMessage = null;
    render();
    const result = await request("send_brief_to_architect", { change_id: changeID });
    waking = false;
    if (!result.ok) wakeMessage = result.message;
    else status.textContent = "The Architect was notified.";
    render();
    void refresh();
  }

  async function sendChannelMessage() {
    if (sendingMessage || reconnecting || sessionStatus !== "active" ||
      (channelWords.trim() === "" && channelFiles.length === 0)) return;
    sendingMessage = true;
    channelError = null;
    render();
    try {
      const attachments = await encodeAttachments(channelFiles);
      const result = await request("send_team_message", {
        to: channelRecipient, text: channelWords, attachments, reply_to: channelReply,
      });
      if (result.ok) {
        channelWords = "";
        channelFiles = [];
        channelRecipient = "team";
        channelReply = undefined;
        saveStoredValue(channelDraftKey, null);
        saveStoredValue(channelReplyKey, null);
        void refresh();
      } else channelError = result.message;
    } catch {
      channelError = "A selected file could not be read. Remove it and attach it again.";
    } finally {
      sendingMessage = false;
      render();
    }
  }

  function openAgents() {
    revealAgents("channel");
  }

  function revealAgents(tab: AgentsTab) {
    if (!agentsOpen) {
      agentsOpener = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    }
    agentsOpen = true;
    agentsTab = tab;
    render();
    void refresh();
  }

  function closeAgents() {
    agentsOpen = false;
    const opener = agentsOpener;
    agentsOpener = null;
    terminalAutoFocus = false;
    render();
    window.requestAnimationFrame(() => {
      if (opener?.isConnected) opener.focus();
      else document.getElementById("highbay-agents-toggle")?.focus();
    });
  }

  async function applyAgentChange<K extends "start_team_role" | "set_team_agent_choice" | "set_parallel_builder_limit">(
    operation: K, payload: Operations[K]["request"],
  ) {
    if (teamActionPending || reconnecting || sessionStatus !== "active") return false;
    teamActionPending = true;
    teamActionError = null;
    render();
    const result = await request(operation, payload);
    teamActionPending = false;
    if (result.ok) await refresh();
    else teamActionError = result.message;
    render();
    return result.ok;
  }

  function openDesignNote(changeID: string, subject: string, context: DesignNoteContext = { kind: "correction" }) {
    const key = "highbay.design-note:" + (context.kind === "walk" ? context.location :
      (context.kind === "document" ? context.location : changeID) + ":" + subject);
    designNote = { key, changeID, subject, words: storedValue(key) ?? "", error: null, context };
    render();
  }

  function draftDesignNote(words: string) {
    if (designNote === null) return;
    designNote.words = words;
    saveStoredValue(designNote.key, words === "" ? null : words);
    render();
  }

  // agreeProposal saves the exact selected proposals in order before adding their agreements to Build.
  async function agreeProposal(payload: Operations["confirm_intent"]["request"], addTo: AddAgreements["base"] | undefined,
    approved: readonly BuildAgreement[], pending: readonly ChangeRevision[]) {
    if (proposalPending || buildPending || reconnecting || sessionStatus !== "active") return;
    const before = address;
    const owner = session;
    proposalPending = true;
    agreeingChangeID = payload.change_id;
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
        if (session !== owner || sessionStatus !== "active") return;
        const agreed = await request("confirm_intent", confirmation);
        if (!agreed.ok) {
          if (address === before) proposalError = agreed.message;
          await refresh();
          return;
        }
        agreements.push({ change_id: agreed.result.change_id, request_revision: agreed.result.request_revision });
      }
      if (session !== owner || sessionStatus !== "active") return;
      const agreement = agreements[agreements.length - 1];
      if (addTo !== undefined) {
        await updateBuild({ operation: "add_to_build", payload: { agreements, base: addTo } }, before);
      }
      if (address === before) {
        const members = workspace?.open_build?.target_progress?.target.agreements;
        if (members !== undefined && (addTo === undefined || buildError === undefined)) {
          navigate(members.length === 1 ? { kind: "change", id: members[0].change_id } : { kind: "build" });
        } else {
          const startError = buildError;
          navigate({ kind: "change", id: agreement.change_id, proposal: { revision: agreement.request_revision } });
          buildError = startError;
        }
      }
    } finally {
      agreeingChangeID = undefined;
      proposalPending = false;
      render();
    }
  }

  async function updateProposal<K extends "answer_decision" | "decline_revision" | "defer_proposal" | "send_team_message">(
    operation: K, payload: Operations[K]["request"], next: WorkspaceAddress,
  ) {
    if (proposalPending || reconnecting || sessionStatus !== "active") return;
    const before = address;
    proposalPending = true;
    proposalError = null;
    render();
    const result = await request(operation, payload);
    proposalPending = false;
    const answer = proposalAnswerKey(before);
    if (result.ok && (operation === "answer_decision" || operation === "send_team_message") && answer !== null) {
      saveStoredValue(answer, null);
      if (answerDraft?.key === answer) answerDraft = null;
    }
    if (address !== before) {
      render();
      return;
    }
    if (result.ok) navigate(next);
    else {
      proposalError = result.message;
      render();
      if (result.status === 409) void refresh();
    }
  }

  async function sendDesignNote() {
    const note = designNote;
    if (note === null || note.words.trim() === "" || sendingDesignNote || reconnecting || sessionStatus !== "active") return;
    sendingDesignNote = true;
    note.error = null;
    render();
    const context = note.context;
    const quote = "> " + note.subject.replaceAll("\n", "\n> ");
    const text = context.kind === "walk" ? note.words + "\n\nDesign in view: " + context.location :
      context.kind === "document" ? note.words + "\n\n" + quote + "\n\nDesign document: " + context.location :
        "Correction for change " + note.changeID + "\n\n" + quote + "\n\n" + note.words;
    const result = await request("send_team_message", {
      to: "guide",
      text,
      context: context.kind !== "walk" ? undefined : { type: "story_flow", value: {
        change_id: note.changeID, flow_key: context.flowKey, story: note.subject,
      } },
      attachments: [],
    });
    sendingDesignNote = false;
    if (result.ok) {
      saveStoredValue(note.key, null);
      if (designNote === note) designNote = null;
      status.textContent = context.kind === "document" ? "Question sent to the Architect." : "Correction sent to the Architect.";
      if (context.kind === "walk") sentWalkNote = { location: context.location, words: note.words };
      else openAgents();
    } else note.error = result.message;
    render();
  }

  async function changeDesignUpdate<K extends "cancel_design_update" | "resolve_design_update" | "undo_design_update" | "restore_design_revision">(
    operation: K, payload: Operations[K]["request"], retryKey?: string,
  ) {
    if (designUpdatePending || sessionStatus !== "active" || reconnecting) return;
    designUpdatePending = true;
    designUpdateError = null;
    render();
    const outcome = await request(operation, payload);
    designUpdatePending = false;
    if (outcome.ok) {
      if (retryKey !== undefined) saveStoredValue(retryKey, null);
      await refresh();
    }
    else designUpdateError = outcome.message;
    render();
  }

  function requestDesignAction(changeID: string, revision: string, action: "undo" | "restore", target: string) {
    const retryKey = "highbay.design-action:" + JSON.stringify([changeID, revision, action, target]);
    const idempotencyKey = storedValue(retryKey) ?? crypto.randomUUID();
    saveStoredValue(retryKey, idempotencyKey);
    if (action === "undo") {
      void changeDesignUpdate("undo_design_update", { change_id: changeID, update_id: target, idempotency_key: idempotencyKey }, retryKey);
    } else {
      void changeDesignUpdate("restore_design_revision", {
        change_id: changeID, base_revision: revision, target_revision: target, idempotency_key: idempotencyKey,
      }, retryKey);
    }
  }

  async function copyEditablePath(changeID: string, revision: string, file: string) {
    const opening = { changeID, file };
    editablePath = opening;
    render();
    const outcome = await request("open_design_document", { change_id: changeID, request_revision: revision, path: file });
    if (editablePath !== opening) return;
    if (!outcome.ok) editablePath = { ...opening, error: outcome.message };
    else {
      const path = outcome.result.editable_path;
      try {
        await navigator.clipboard.writeText(path);
        status.textContent = "Editable path copied.";
        if (editablePath === opening) editablePath = null;
      } catch {
        if (editablePath === opening) editablePath = { ...opening, path };
      }
    }
    render();
  }

  async function follow() {
    if (followRequest !== null || sessionStatus !== "active" || document.hidden ||
      updateProgress?.kind === "restarting") return;
    const controller = new AbortController();
    followRequest = controller;
    try {
      while (!controller.signal.aborted && sessionStatus === "active" && !document.hidden) {
        if (workspace === null || reconnecting) {
          if (await refresh()) continue;
        } else {
          const version = workspace.version;
          const result = await request("wait_for_changes", { since: version }, controller.signal);
          if (result.ok) {
            if (result.result.version === version) continue;
            void probeSession();
            if (await refresh()) continue;
            await browserPause(waitRetryMS, controller.signal);
            continue;
          }
          if (result.kind === "aborted" || result.kind === "session") break;
          refreshRequest?.abort();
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

  async function probeSession() {
    if (session === null || sessionStatus !== "active") return;
    const observed = await request("get_browser_session", {});
    if (!observed.ok) return;
    buildChanged = observed.result.ui_build !== session.ui_build;
    if (observed.result.version.replace(/^v/, "") === updateStatus?.latest_version.replace(/^v/, "")) {
      updateStatus = null;
    }
    render();
  }

  async function signIn(link: string | null) {
    const read = ++linkRead;
    const stored = storedValue(sessionKey);
    if (link === null && stored === null) {
      sessionStatus = "signed-out";
      render();
      return;
    }
    const result = link === null
      ? await send(stored, "get_browser_session", {})
      : await send(null, "exchange_browser_link", { link });
    if (read !== linkRead) return;
    if (!result.ok) {
      if (result.kind === "session" && stored === storedValue(sessionKey)) saveStoredValue(sessionKey, null);
      sessionStatus = "signed-out";
      signedOut = {
        reason: result.kind === "session" ? "no-link" : result.status === 422 ? "link-used" : "link-failed",
        message: result.message,
      };
      render();
      return;
    }
    if (session?.session !== result.result.session) {
      buildStartFailure = undefined;
      verdictRead = null;
      liveTrial = undefined;
      conversation = null;
      readConversationVersion = undefined;
      channelReadError = null;
    }
    session = result.result;
    saveStoredValue(sessionKey, session.session);
    sessionStatus = "active";
    reconnecting = workspace !== null;
    if (/^v?\d+\.\d+\.\d+$/.test(session.version)) {
      void request("get_update_status", {}).then((out) => {
        if (out.ok && out.result.update_available) updateStatus = out.result;
        render();
      });
    }
    if (await refresh()) await recoverDraft(true);
    render();
    void follow();
  }

  async function checkUpdate(target: string) {
    updateProgress = { kind: "restarting", targetVersion: target };
    followRequest?.abort();
    render();
    const controller = new AbortController();
    const timer = window.setTimeout(() => controller.abort(), updateDeadlineMS);
    try {
      while (!controller.signal.aborted && sessionStatus === "active") {
        const result = await request("get_browser_session", {}, controller.signal);
        if (result.ok && result.result.version.replace(/^v/, "") === target.replace(/^v/, "")) {
          buildChanged = result.result.ui_build !== session?.ui_build;
          session = result.result;
          updateStatus = null;
          updateProgress = { kind: "ready", version: result.result.version };
          await refresh();
          break;
        }
        await browserPause(300, controller.signal);
      }
      if (controller.signal.aborted) {
        updateProgress = { kind: "restart_failed", targetVersion: target, message: "Highbay is still restarting. Check again in a moment." };
      }
    } finally {
      window.clearTimeout(timer);
      render();
      void follow();
    }
  }

  async function installUpdate() {
    if (updateStatus === null) return;
    const target = updateStatus.latest_version;
    updateProgress = { kind: "installing", targetVersion: target };
    render();
    const result = await request("apply_update", { version: target });
    if (result.ok) await checkUpdate(result.result.version);
    else {
      updateProgress = result.status === 409
        ? { kind: "conflict", message: result.message }
        : { kind: "error", targetVersion: target, message: result.message };
      render();
    }
  }

  function openTerminal(role: TeamRoleState) {
    terminalAutoFocus = role.has_terminal;
    terminalError = null;
    terminal = role;
    revealAgents("terminals");
  }

  function closeTerminal() {
    terminal = null;
    render();
    window.requestAnimationFrame(() => {
      document.querySelector<HTMLElement>('#highbay-agents [role="tab"][aria-selected="true"]')?.focus();
    });
  }

  async function restartTerminal(role: TeamRoleState, choice?: RoleAgentChoice) {
    restartRole = true;
    terminalError = null;
    render();
    const out = await request("restart_team_role", { role: role.role, service_key: role.service_key, choice });
    restartRole = false;
    if (out.ok) {
      terminalRevision++;
      if (modelDraft[role.role] === choice) delete modelDraft[role.role];
    } else if (agentsTab === "models") teamActionError = out.message;
    else terminalError = out.message;
    render();
    void refresh();
  }

  function openSupport() {
    supportOpen = true;
    void readSupport(false);
  }

  async function readSupport(refreshOperations: boolean) {
    if (supportRefreshing) return;
    supportRefreshing = true;
    supportRefreshed = false;
    supportError = null;
    render();
    const [recent, workspaceRefreshed] = await Promise.all([
      request("list_traces", { status: "all", limit: 20 }),
      refreshOperations ? refresh() : null,
    ]);
    if (recent.ok) traces = recent.result.spans;
    supportError = !recent.ok ? recent.message : workspaceRefreshed === false ? readError : null;
    supportRefreshed = recent.ok && workspaceRefreshed === true;
    supportRefreshing = false;
    render();
  }

  function render() {
    root.dataset.session = sessionStatus;
    const isUpdating = updateProgress?.kind === "installing" || updateProgress?.kind === "restarting";
    const disabled = sessionStatus !== "active" || reconnecting || isUpdating;
    const answerKey = proposalAnswerKey(address);
    const questionDraft = answerDraft?.key === answerKey ? answerDraft.value : readProposalAnswer(answerKey);
    const unsentAnswer = questionDraft.choice.startsWith("option:")
      ? questionDraft.choice.slice("option:".length) : questionDraft.words;
    notices.render(<>
      {sessionStatus === "ended" ? (
        <SessionEndedNotice unsavedLines={[draft.words, channelWords, designNote?.words ?? "", unsentAnswer, ...documentDrafts.unsent()].filter(Boolean)}
          fileNames={[...draft.fileNames, ...channelFiles.map((file) => file.name)]} />
      ) : null}
      {readError !== null && workspace !== null && sessionStatus === "active" ? (
        <div className="recovery-banner recovery-stack" role="status">
          <strong>Reconnecting to the Highbay server…</strong>
          <p>Actions are paused until the page catches up.</p>
        </div>
      ) : null}
      {pendingLink !== null ? (
        <section id="highbay-pending-link" className="recovery-notice recovery-stack">
          <p>You opened a new Highbay link while unsent text is on this page.</p>
          <div className="workspace-actions">
            <Button id="highbay-open-pending-link" variant="secondary" onClick={() => {
              const link = pendingLink;
              pendingLink = null;
              clearBriefDraft(draft);
              draft = restoreBriefDraft();
              files = [];
              channelWords = "";
              channelFiles = [];
              channelReply = undefined;
              saveStoredValue(channelDraftKey, null);
              saveStoredValue(channelReplyKey, null);
              if (designNote !== null) saveStoredValue(designNote.key, null);
              designNote = null;
              if (answerKey !== null) saveStoredValue(answerKey, null);
              answerDraft = null;
              documentDrafts.discard();
              void signIn(link);
            }}>Open link and discard unsent text</Button>
            <Button variant="ghost" onClick={() => {
              pendingLink = null;
              documentDrafts.resume();
              render();
            }}>Stay on this page</Button>
          </div>
        </section>
      ) : null}
      <UpdateBanner available={updateStatus} progress={updateProgress} uiBuildChanged={buildChanged}
        selectedFileNames={[...files, ...channelFiles].map(({ name }) => name)} disabled={disabled}
        onInstall={() => void installUpdate()} onCheckRestart={(target) => void checkUpdate(target)} onReload={() => {
          confirmedReload = true;
          window.location.reload();
        }} />
    </>);

    if (sessionStatus === "starting") {
      view.dataset.stage = "starting";
      viewRoot.render(<p className="workspace-status">Opening Highbay…</p>);
      return;
    }
    if (sessionStatus === "signed-out") {
      view.dataset.stage = "signed-out";
      viewRoot.render(<SignedOutView {...signedOut} />);
      return;
    }
    if (workspace === null || session === null) {
      view.dataset.stage = "loading";
      viewRoot.render(<p className="workspace-status">{readError ?? "Loading project…"}</p>);
      return;
    }

    view.dataset.stage = address.kind;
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
    const role = team.roles.find((item) => item.handle === terminal?.handle) ?? terminal;
    const terminals = team.roles.filter((item) => item.has_terminal || item.state === "ended" || item.state === "error");
    const guide = team.roles.find((item) => item.role === "guide");
    const architect = agentIsRunning(guide) && !guide?.terminal_managed
      ? "Architect is attached in your terminal"
      : undefined;
    const launch = briefLaunch();
    const missingArchitect = launch.roles.includes("guide") &&
      installedClient(launch.agents, launch.choices.guide) === undefined;
    const readyAgreements = workspace.ready_agreements;
    const singleBuildAgreement = target?.agreements.length === 1 ? target.agreements[0]
      : target === undefined && openBuild !== undefined ? openBuild : undefined;
    const current = address.kind === "change" || address.kind === "verdict" ? address.id
      : address.kind === "build" && singleBuildAgreement !== undefined ? singleBuildAgreement.change_id : null;
    const showBuild = address.kind === "build" || (address.kind === "change" && address.proposal === undefined &&
      target?.agreements.some((item) => item.change_id === current));
    const viewedRevision = address.kind === "change" ? address.proposal?.revision : undefined;
    const refusedAgreement = buildStartFailure?.request.agreements.at(-1);
    const refusedStart = openBuild === undefined && address.kind === "change" && address.proposal?.walk === undefined &&
      address.proposal?.design === undefined && address.proposal?.decision === undefined && refusedAgreement !== undefined &&
      refusedAgreement.change_id === current && refusedAgreement.request_revision === viewedRevision ? buildStartFailure : undefined;
    const subjectRevision = viewedRevision ??
      (showBuild ? singleBuildAgreement?.request_revision : undefined);
    const subject = (subjectRevision === undefined ? undefined : workspace.agreement_summaries.find((item) =>
      item.change_id === current && item.request_revision === subjectRevision)?.summary) ??
      changes.find((change) => change.change_id === current)?.summary ??
      unreadable.find((change) => change.change_id === current)?.summary;
    const card = selected?.card;
    const successor = card?.proposed_revision;
    const addressedDocument = address.kind === "change" && address.proposal?.design?.kind === "document" ? address.proposal : undefined;
    const selectedUpdate = addressedDocument?.design?.kind === "document" ? addressedDocument.design.update : undefined;
    const changeUpdates = card?.design_updates;
    const pendingUpdates = changeUpdates?.pending_count ?? 0;
    const historyButton = card === undefined || changeUpdates === undefined ? undefined : (
      <Button variant="ghost" onClick={() => { openDesignUpdates = card.change_id; designUpdateError = null; render(); }}>
        {pendingUpdates > 0 ? `Design updates · ${pendingUpdates} pending` : "Design updates"}
      </Button>
    );
    const verdict = address.kind === "verdict" && verdictRead?.address === workspaceURL(address) ? verdictRead : null;
    const composer = (
      <BriefComposer first={!projectHasChanges}
        draft={draft} files={files} saving={saving} disabled={disabled || !draft.attempted && missingArchitect}
        architect={architect}
        launchOptions={agentOptions !== null && launch.agents.length > 0 ? (
          <LaunchChoicesBox roles={launch.roles} choices={launch.choices} agents={launch.agents}
            skipPermissions={draft.skipPermissions}
            onChoice={(role, choice) => saveDraft(role === "guide"
              ? { ...draft, architectChoice: choice } : { ...draft, skepticChoice: choice })}
            onPermissions={(skipPermissions) => saveDraft({ ...draft, skipPermissions })}
            onRefresh={() => void refreshAgentOptions()} refreshing={refreshingOptions} refreshError={optionsError} />
        ) : missingArchitect ? (
          <div className="model-install" role="status">
            <p>{refreshingOptions || !agentOptionsChecked ? "Checking installed coding agents…" : optionsError ??
              "No supported coding agent was found. Install Claude Code, Codex, Antigravity, Cursor, or OpenCode."}</p>
            {!refreshingOptions && agentOptionsChecked ?
              <Button variant="ghost" onClick={() => void refreshAgentOptions()}>
                {optionsError === null ? "Refresh installed" : "Retry"}
              </Button> : null}
          </div>
        ) : null}
        message={draftMessage}
        onWords={(words) => saveDraft({ ...draft, words })}
        onFiles={(next) => { files = next; saveDraft({ ...draft, fileNames: next.map((file) => file.name) }); }}
        onSubmit={() => void submitDraft()} />
    );

    const missingAgreementTitle = [
      ...(target?.agreements ?? []), ...workspace.waiting_agreements, ...workspace.preparing_agreements,
      ...workspace.set_aside_agreements, ...readyAgreements, ...workspace.checkable_merges.flatMap((merge) => merge.agreements),
    ].some((agreement) => !agreementTitles.has(agreementKey(agreement)));
    function agreementRow(agreement: BuildAgreement) {
      const id = agreementKey(agreement);
      const address: WorkspaceAddress = { kind: "change", id: agreement.change_id,
        proposal: { revision: agreement.request_revision, design: { kind: "overview" } } };
      return { id, title: agreementTitles.get(id) ?? "Agreement title unavailable", address };
    }
    const included = target === undefined ? [] : target.agreements.map((agreement) => ({
      ...agreementRow(agreement),
      setAside: missingAgreementTitle ? undefined
        : () => void updateBuild({ operation: "set_aside_change",
          payload: { agreement, from: { kind: "current_target", target_id: target.id } } }),
    }));
    const waitingForBuild = workspace.waiting_agreements;
    const readyAgreementKeys = new Set(readyAgreements.map(agreementKey));
    const waitingAgreements = waitingForBuild.map((agreement) => ({
      ...agreementRow(agreement),
      detail: readyAgreements.length < waitingForBuild.length && readyAgreementKeys.has(agreementKey(agreement)) ? "Ready to add" : undefined,
    }));
    const preparingAgreements = workspace.preparing_agreements.map(agreementRow);
    const setAsideAgreements = workspace.set_aside_agreements.map((agreement) => ({
      ...agreementRow(agreement), restore: () => void updateBuild({ operation: "restore_set_aside_change", payload: agreement }),
    }));
    const buildBusy = disabled || buildPending || proposalPending;
    const buildAddress: WorkspaceAddress = target?.agreements.length === 1
      ? { kind: "change", id: target.agreements[0].change_id } : { kind: "build" };
    const latestRun = targetProgress?.latest_run;
    const assembledCommit = targetProgress?.assembled_commit;
    const openTrial = liveTrial;
    const buildVerdict: VerdictAddress | undefined =
      openBuild !== undefined && latestRun !== undefined && latestRun.state !== "running"
        ? { kind: "verdict", id: openBuild.change_id, runID: latestRun.run_id } : undefined;
    const heading = targetProgress === undefined || openBuild === undefined ? undefined
      : latestRun?.state === "passed" && latestRun.inputs_current ? "Verification passed" : buildHeading(openBuild, targetProgress);
    const agreementNames = new Intl.ListFormat("en");
    const buildTitle = agreementNames.format(included.map((item) => item.title));
    const attachedWorkers = targetProgress?.running_attached_workers.map(buildWorkerName) ?? [];
    const knownContracts = (buildDesign?.snapshot ?? selected?.design?.snapshot ?? mergedDesign)?.service_contracts ?? [];
    const serviceTitles = new Map(knownContracts.map((service) => [service.service_key, service.title]));
    const singleServiceKey = knownContracts.length === 1 ? knownContracts[0]?.service_key : undefined;
    let body: React.ReactNode;
    if (address.kind === "needs-you") {
      body = <NeedsYou workspace={workspace} activeBuild={heading === undefined ? undefined : {
        title: buildTitle, address: buildAddress, progress: heading,
      }} disconnected={sessionStatus === "ended" || reconnecting}
        onNavigate={navigate} onOpenAgent={openTerminal} onOpenChannel={openAgents}
        onRetry={() => void refresh()} />;
    } else if (address.kind === "project") {
      const hasBuild = heading !== undefined || waitingAgreements.length > 0 || preparingAgreements.length > 0 || missingAgreementTitle;
      const build = !hasBuild && buildError === undefined && buildOutcome === undefined ? null : <>
        {buildError === undefined ? null : <p role="alert">{buildError}</p>}
        {buildOutcome === undefined ? null : <p role="status">{buildOutcome}</p>}
        {missingAgreementTitle ? <Button variant="secondary" disabled={buildBusy} onClick={() => void refresh()}>
          Retry reading agreements
        </Button> : null}
        <ProjectBuildBand current={heading === undefined ? undefined
          : { address: buildAddress, verdict: buildVerdict, progress: heading, agreements: included }}
          waiting={waitingAgreements} preparing={preparingAgreements} onNavigate={navigate} busy={buildBusy || missingAgreementTitle}
          onStart={target === undefined && readyAgreements.length > 0
            ? () => void updateBuild({ operation: "add_to_build",
              payload: { agreements: readyAgreements, base: { kind: "no_open_build" } } }) : undefined} />
      </>;
      const setAside = setAsideAgreements.length === 0 ? null
        : <ProjectSetAside agreements={setAsideAgreements} onNavigate={navigate} busy={buildBusy || missingAgreementTitle} />;
      const mergeChecks = workspace.checkable_merges.map((merge) => ({
        id: merge.id, title: agreementNames.format(merge.agreements.map((agreement) => agreementRow(agreement).title)),
        run: () => void updateBuild({ operation: "run_checks_again", payload: { target_id: merge.id } }),
        disabled: buildBusy || missingAgreementTitle,
      }));
      body = <ProjectHome workspace={workspace} composer={composer} onNavigate={navigate}
        build={build} setAside={setAside} mergeChecks={mergeChecks} onRetry={() => void refresh()} />;
    } else if (refusedStart !== undefined && refusedAgreement !== undefined) {
      const agreedPosition = { kind: "change", id: refusedAgreement.change_id } satisfies WorkspaceAddress;
      const revision = refusedAgreement.request_revision;
      body = <BuildStartRefused reason={refusedStart.reason} busy={buildBusy}
        onRetry={() => void updateBuild({ operation: "add_to_build", payload: refusedStart.request })}
        onAskArchitect={() => { channelRecipient = "guide"; openAgents(); }} agreedDesign={<AgreedBuildDesign flows={[]} onNavigate={navigate}
          walk={{ ...agreedPosition, proposal: { revision, walk: { kind: "scope" } } }}
          document={{ ...agreedPosition, proposal: { revision, design: { kind: "document" } } }} />} />;
    } else if (showBuild) {
      if (targetProgress === undefined || openBuild === undefined || heading === undefined) {
        body = <WorkspaceStage><h1>The build is no longer open.</h1>
          <WorkspaceLink address={{ kind: "project" }} onNavigate={navigate}>Open project</WorkspaceLink>
        </WorkspaceStage>;
      } else {
        const { target, paused, setup, unavailable_workers } = targetProgress;
        const unavailableWorkers = !paused && setup.progress.state === "ready" ? unavailable_workers.map(buildWorkerName) : [];
        const unavailableNames = new Intl.ListFormat("en").format(unavailableWorkers);
        const recovery = missingAgreementTitle ? {
          reason: "Highbay could not read all saved agreement titles.", action: "Retry reading agreements", recover: () => void refresh(),
        } : setup.progress.state === "stopped" ? {
          reason: setup.progress.reason, action: "Retry build setup",
          recover: () => void updateBuild({ operation: "finish_build_setup", payload: { target_id: target.id } }),
        } : unavailableWorkers.length > 0 ? {
          reason: `${unavailableNames} ${unavailableWorkers.length === 1 ? "is" : "are"} unavailable.`, action: "Start the agents",
          recover: () => void updateBuild({ operation: "start_build_workers", payload: { target_id: target.id } }),
        } : undefined;
        const currentDetails = buildDetails?.state === "started" && buildDetails.target_progress?.target.id === target.id ? buildDetails : null;
        const tester = team.roles.find((role) => role.role === "test_writer" && role.has_terminal && role.active_change_id === openBuild?.change_id);
        const evaluation = buildDesign?.targetID === target.id ? buildDesign.snapshot : undefined;
        const evaluatedServices = new Map(evaluation?.service_contracts.map((service) => [service.service_key, service]));
        const designAddress = (design: DesignPosition): WorkspaceAddress => ({ kind: "change", id: openBuild.change_id,
          proposal: { revision: openBuild.request_revision, design } });
        const services = buildServices(targetProgress, buildDetails).map((row) => {
          const service = evaluatedServices.get(row.id);
          const viewKey = evaluation?.services_views[0]?.view_key;
          return { ...row, title: service?.title ?? row.title,
            address: service?.container_key === undefined || viewKey === undefined ? undefined :
              designAddress({ kind: "architecture", viewKey, selection: service.container_key }) };
        });
        const agreedFlowKeys = new Set(evaluation?.proposal_flow_keys);
        const agreedFlows = evaluation?.flows.filter((flow) => agreedFlowKeys.has(flow.key)).map((flow) => ({
          id: flow.key, title: flow.title, address: { kind: "change", id: openBuild.change_id,
            proposal: { revision: openBuild.request_revision, walk: { kind: "flow", flowKey: flow.key } } },
        } satisfies { id: string; title: string; address: WorkspaceAddress })) ?? [];
        const proposals = workspace.ready_proposals.map((proposal) => ({
          id: agreementKey(proposal), title: proposal.summary,
          address: { kind: "change", id: proposal.change_id, proposal: { revision: proposal.request_revision } } satisfies WorkspaceAddress,
          replacement: target.agreements.some((item) => item.change_id === proposal.change_id),
        }));
        body = <BuildView heading={heading} services={services} proposals={proposals}
          included={included} waiting={waitingAgreements} onNavigate={navigate} busy={buildBusy}
          verdict={buildVerdict}
          onTry={assembledCommit === undefined ? undefined : () => openLiveTrial({
            candidate_commit: assembledCommit, target_id: target.id,
          }, true)}
          notice={buildError ?? subjectError ?? undefined}
          activity={<BuildChannelActivity messages={team.recent_messages} roles={team.roles}
            serviceTitles={serviceTitles} singleServiceKey={singleServiceKey}
            onOpenChannel={openAgents} onOpenTerminal={openTerminal} />}
          agreedDesign={included.length === 1 ? <AgreedBuildDesign flows={agreedFlows} onNavigate={navigate}
            walk={{ kind: "change", id: openBuild.change_id, proposal: { revision: openBuild.request_revision, walk: { kind: "scope" } } }}
            document={designAddress({ kind: "document" })} /> : undefined}
          testFeedback={currentDetails?.test_writer.tests.state === "needs_changes" ?
            <BuildTestFindings findings={testFindings?.findings ?? []} error={testFindingsError} busy={buildBusy}
              onRetry={() => void refresh()} onOpenTester={tester === undefined ? undefined : () => openTerminal(tester)} /> : undefined}
          controls={{ title: buildTitle, attachedWorkers,
          resume: paused && !missingAgreementTitle
            ? () => void updateBuild({ operation: "resume_build", payload: { target_id: target.id } }) : undefined,
          rebuild: setup.progress.state !== "preparing" && !missingAgreementTitle ? {
            source: target.project_branch ?? target.project_commit,
            start: () => void updateBuild({ operation: "rebuild_from_scratch", payload: { target_id: target.id } }),
          } : undefined }}
          recovery={recovery}
          onAddWaiting={readyAgreements.length === 0 || missingAgreementTitle ? undefined : () => void updateBuild({
            operation: "add_to_build", payload: { agreements: readyAgreements, base: { kind: "current_target", target_id: target.id } },
          })} />;
      }
    } else if (address.kind === "project-design") {
      body = mergedDesign !== null && subjectError === null ? (
        <InspectView snapshot={mergedDesign} position={address.design} subject={undefined} onNavigate={navigate}
          layout={disabled || mergedDesign.stale ? undefined : {
            draft: diagramLayoutDraft,
            onChange: (viewKey, layout) => {
              saveStoredValue(diagramLayoutKey(viewKey), layout);
              layoutError = null;
              render();
            },
            onSave: (viewKey) => void saveLayout(viewKey), saving: savingLayout, error: layoutError,
          }} />
      ) : <WorkspaceStage>
        {subjectError === null ? <p>Opening the merged design…</p> : <>
          <h1>The merged design could not be read.</h1><p role="alert">{subjectError}</p>
          <Button variant="primary" onClick={() => void refresh()} disabled={disabled}>Retry</Button>
        </>}
      </WorkspaceStage>;
    } else if (address.kind === "verdict") {
      const at = address;
      if (verdictError !== null || verdict === null) {
        body = <WorkspaceStage>
          {verdictError === null ? <p role="status">Opening verification…</p> : <>
            <h1>The result could not be opened</h1><p role="alert">{verdictError}</p>
            <Button variant="secondary" onClick={() => void refresh()}>Retry</Button>
          </>}
        </WorkspaceStage>;
      } else {
        const { result: run, history } = verdict;
        const branch = workspace.target_branch;
        const branchCommit = workspace.target_branch_commit;
        const notice = waiting.find(({ request }) => request.type === "verdict" && request.value.run_id === run.run_id)?.request;
        const earlier = history.mergeable_previous_target;
        const completed = run.state.type === "completed" && run.state.value.report.passed ? run.state.value : undefined;
        const markedMerged = history.merged_branch?.run_id === run.run_id ? history.merged_branch : undefined;
        const earlierRun = earlier === undefined ? undefined : history.runs.find(({ run_id }) => run_id === earlier.run_id);
        const approval = run.review.approval.state;
        // A recorded approval can stay readable after its run stops being a merge choice.
        const canRetry = approval === "recorded" && (
          (run.run_id === latestRun?.run_id && run.target_id === target?.id) || run.run_id === earlier?.run_id
        );
        const canMerge = branch !== undefined && branchCommit !== undefined && completed !== undefined &&
          markedMerged === undefined && (canRetry || approval === "available");
        const waitingProposal = workspace.ready_proposals[0];
        if (at.evidence !== undefined) {
          body = <VerificationEvidenceView address={at} result={run} history={history}
            currentResult={target?.id !== undefined && target.id === history.current_target_id ? buildVerdict : undefined}
            pending={verdictPending || disabled} error={verdictActionError} onNavigate={navigate}
            onCheckAgain={targetProgress?.target.id === history.current_target_id && assembledCommit !== undefined &&
              targetProgress?.paused === false && targetProgress.setup.progress.state === "ready" &&
              latestRun?.state !== "running" ? () => void checkTargetAgain(targetProgress.target.id, buildAddress, at) : undefined} />;
        } else {
          body = <VerdictView address={at} result={run} currentNotice={notice?.type === "verdict" ? notice.value : undefined}
            branch={branch} branchCommit={branchCommit} merged={markedMerged} buildAddress={openBuild === undefined ? undefined : buildAddress}
            nextProposal={markedMerged === undefined || waitingProposal === undefined ? undefined : {
              kind: "change", id: waitingProposal.change_id, proposal: { revision: waitingProposal.request_revision },
            }} composer={composer} pending={verdictPending || buildBusy} error={verdictActionError ?? buildError} onNavigate={navigate}
            onSetAside={target?.id !== run.target_id || target.agreements.length < 2 ||
              run.state.type !== "completed" || run.state.value.report.passed ? undefined : (agreement) => {
              const index = target.agreements.findIndex((item) => agreementKey(item) === agreementKey(agreement));
              if (index < 0) return;
              verdictSetAside = {
                title: agreement.summary, endsBuild: index === 0, hasDependentChanges: index < target.agreements.length - 1,
                confirm: () => void updateBuild({ operation: "set_aside_change", payload: {
                  agreement: { change_id: agreement.change_id, request_revision: agreement.request_revision },
                  from: { kind: "current_target", target_id: target.id },
                } }, at),
              };
              render();
            }}
            onTry={completed === undefined ? undefined : () => openLiveTrial({
              candidate_commit: run.candidate_commit, target_id: run.target_id,
            }, false)}
            onMerge={!canMerge ? undefined : () => void mergeVerdict(approval === "recorded" ? "merge_change" : "approve_and_merge", {
              change_id: run.change_id, request_revision: run.request_revision, target_id: run.target_id, run_id: run.run_id,
              candidate_commit: run.candidate_commit, report_digest: completed.report.report_digest,
              target_branch: branch, expected_head_commit: branchCommit,
            }, at)}
            previous={completed !== undefined || earlierRun === undefined || earlier === undefined || branch === undefined ||
              branchCommit === undefined ? undefined : {
              agreements: earlierRun.agreements, branch,
              merge: () => void mergeVerdict("approve_and_merge", {
                change_id: earlierRun.change_id, request_revision: earlierRun.request_revision,
                target_id: earlier.target.id, run_id: earlier.run_id, candidate_commit: earlier.candidate_commit,
                report_digest: earlier.report_digest, target_branch: branch, expected_head_commit: branchCommit,
              }, at),
            }} />;
        }
      }
    } else if (address.kind === "change" && address.proposal?.design !== undefined && selected?.earlierDesign !== undefined) {
      const position = address.proposal.design;
      const newerRevision = successor?.request_revision ?? card?.request_revision;
      body = <InspectView snapshot={selected.earlierDesign} position={address.proposal.design} historical
        exportAgreed={exportAgreed}
        subject={{ title: "Earlier design", changeID: address.id, revision: address.proposal.revision }}
        onNavigate={(next) => navigate(next, selected)} documentHistory={<>
          {position.kind !== "document" || newerRevision === undefined ? null : (
            <WorkspaceLink address={{ kind: "change", id: address.id, proposal: { revision: newerRevision, design: position } }}
              onNavigate={(next) => navigate(next, selected)}>Open current design</WorkspaceLink>
          )}
          {historyButton}
        </>} />;
    } else if (address.kind === "change" && selected?.design !== undefined) {
      const { brief, design } = selected;
      const savedCard = selected.card;
      const changeID = brief.change_id;
      const requestRevision = design.revision.request_revision;
      const next: WorkspaceAddress = { kind: "change", id: changeID, proposal: { revision: requestRevision } };
      const launchDraft = buildLaunchDraft?.revision === requestRevision
        ? buildLaunchDraft : { revision: requestRevision, choices: {}, skipPermissions: true };
      const buildRoles = agentOptions?.build_roles ?? [];
      const agents = agentOptions?.agents ?? [];
      const buildChoices: AgentChoices = {};
      for (const role of buildRoles) {
        buildChoices[role] = launchDraft.choices[role] ?? team.saved_choices[role] ?? agentOptions?.suggested_choices[role];
      }
      const launchUnavailable = agentOptions === null || buildRoles.some((role) =>
        installedClient(agents, buildChoices[role]) === undefined);
      const boundary = design.snapshot.design_docs.markdown_files["docs/design/boundary/report.md"];
      const questionsToAnswer = new Set(waiting.flatMap(({ request }) =>
        request.type === "question" && request.value.change_id === changeID &&
          request.value.request_revision === requestRevision ? [request.value.decision_key] : [],
      ));
      const walk = address.proposal?.walk;
      const walkLocation = walk?.kind !== "flow" ? undefined : workspaceURL({ kind: "change", id: changeID,
        proposal: { revision: requestRevision, walk: { kind: "flow", flowKey: walk.flowKey, path: walk.path } } });
      const inlineNote = designNote?.context.kind === "walk" && designNote.context.location === walkLocation ? designNote : null;
      const sentNote = walkLocation !== undefined && sentWalkNote?.location === walkLocation ? sentWalkNote : null;
      const walkFlowKeys = new Set(design.snapshot.proposal_flow_keys);
      const walkFlows = design.snapshot.flows.filter((flow) => walkFlowKeys.has(flow.key));
      const proposalDisabled = disabled || proposalPending || buildPending || subjectError !== null;
      const currentDesign = requestRevision === (savedCard?.proposed_revision?.request_revision ?? savedCard?.request_revision);
      const readyProposal = workspace.ready_proposals.some((proposal) =>
        proposal.change_id === changeID && proposal.request_revision === requestRevision);
      const replacingBuild = target?.agreements.some((member) => member.change_id === changeID) === true;
      const updateBlocker = design.snapshot.agreement?.blockers.find(({ kind }) => kind === "pending_design_updates");
      const documentEditing: DocumentEditing | undefined = !currentDesign || changeUpdates === undefined ||
        workspace.merged.some((item) => item.change_id === changeID) ? undefined : {
        disabled: proposalDisabled,
        read: (file, evaluated) => {
          const update = pendingDocumentEdit(changeUpdates.items, file);
          if (update?.source === "outside_file" && !matchingGeneratedMarkers(evaluated, update.input.markdown)) return undefined;
          return update === undefined ? documentDrafts.read(changeID, file, { from: { kind: "revision", request_revision: requestRevision } }, evaluated) :
            documentDrafts.read(changeID, file, { from: { kind: "update", update_id: update.update_id } }, update.input.markdown);
        },
        actions: (file) => {
          const path = editablePath?.changeID === changeID && editablePath.file === file ? editablePath : undefined;
          const opening = path !== undefined && path.path === undefined && path.error === undefined;
          return <Button variant="ghost" disabled={proposalDisabled || opening} onClick={() => void copyEditablePath(changeID, requestRevision, file)}>
            {opening ? "Opening…" : "Copy path"}
          </Button>;
        },
        pending: (file) => documentDrafts.status(changeID, file).accepted || pendingDocumentEdit(changeUpdates.items, file) !== undefined,
        feedback: (file, jump) => {
          const path = editablePath?.changeID === changeID && editablePath.file === file ? editablePath : undefined;
          const draft = documentDrafts.status(changeID, file);
          const pending = pendingDocumentEdit(changeUpdates.items, file);
          const applied = lastDocumentEdit(changeUpdates.items, file, (status) =>
            status.state === "applied" && status.request_revision === requestRevision);
          const dismissKey = applied === undefined ? undefined : "highbay.design-result:" + JSON.stringify([changeID, applied.update_id]);
          return <div className="document-update-feedback">
            {path?.error === undefined ? null : <p role="alert">{path.error}</p>}
            {draft.error === null ? null : <div role="alert"><p>{draft.error}</p>
              <Button variant="ghost" disabled={proposalDisabled} onClick={draft.retry}>Retry save</Button>
            </div>}
            {pending?.source === "outside_file" ? <div className="workspace-actions">
              <p role="status">This file changed on disk.</p>
              {jump === undefined ? null : <Button variant="ghost" onClick={jump}>Jump to change</Button>}
            </div> :
              draft.sending ? <p role="status">Saving…</p> : null}
            {applied?.status.state !== "applied" || (applied.status.changes.length === 0 && !applied.status.reworded) ||
              (dismissKey !== undefined && storedValue(dismissKey) !== null) ? null : (
              <div className="workspace-actions">
                <strong>{applied.status.changes.length === 0 ? "Reworded by Architect" : "Updated design"}</strong>
                {applied.status.changes.map((change) => <WorkspaceLink key={JSON.stringify([change.kind, change.parent_key, change.key])}
                  address={{ kind: "change", id: changeID, proposal: { revision: requestRevision, design: designChangePosition(change) } }}
                  onNavigate={(next) => navigate(next, selected)}>{change.title}</WorkspaceLink>)}
                <Button variant="ghost" disabled={proposalDisabled || designUpdatePending}
                  onClick={() => requestDesignAction(changeID, requestRevision, "undo", applied.update_id)}>Undo</Button>
                {dismissKey === undefined ? null : <Button variant="ghost" onClick={() => { saveStoredValue(dismissKey, "true"); render(); }}>Dismiss</Button>}
              </div>
            )}
          </div>;
        },
      };
      const launchChoices = agents.length > 0 ? (
          <LaunchChoicesBox roles={buildRoles} choices={buildChoices} agents={agents}
            skipPermissions={launchDraft.skipPermissions}
            onChoice={(role, choice) => {
              buildLaunchDraft = { ...launchDraft, choices: { ...launchDraft.choices, [role]: choice } };
              render();
            }}
            onPermissions={(skipPermissions) => {
              buildLaunchDraft = { ...launchDraft, skipPermissions };
              render();
            }}
            onRefresh={() => void refreshAgentOptions()} refreshing={refreshingOptions} refreshError={optionsError} />
        ) : (
          <div className="model-install" role="status">
            <p>{refreshingOptions || !agentOptionsChecked ? "Checking installed coding agents…" : optionsError ??
              "Install a supported coding agent, then refresh."}</p>
            {!refreshingOptions && agentOptionsChecked ? <Button variant="ghost"
              onClick={() => void refreshAgentOptions()}>Refresh installed</Button> : null}
          </div>
        );
      const confirmation = confirmationFor(changeID, design.revision);
      const pendingPredecessors = design.snapshot.based_on.slice(design.snapshot.agreed_predecessors.length);
      const readyKeys = new Set(readyAgreements.map(agreementKey));
      const readyPredecessors = design.snapshot.agreed_predecessors.filter((item) => readyKeys.has(agreementKey(item)));
      const proposalsByRevision = new Map(workspace.ready_proposals.map((item) => [agreementKey(item), item]));
      const includedProposals = pendingPredecessors.flatMap((ref) => {
        const proposal = proposalsByRevision.get(agreementKey(ref));
        return proposal === undefined ? [] : [{ id: agreementKey(proposal), title: proposal.summary,
          address: { kind: "change", id: ref.change_id, proposal: { revision: ref.request_revision } } satisfies WorkspaceAddress }];
      });
      const includes = [...readyPredecessors.map(agreementRow), ...includedProposals];
      const waitingForProposals = includedProposals.length !== pendingPredecessors.length;
      const addTo: AddAgreements["base"] = target === undefined
        ? { kind: "no_open_build", choices: choicesForLaunch(buildRoles, buildChoices, agents, launchDraft.skipPermissions) }
        : { kind: "current_target", target_id: target.id };
      const agreement: ProposalAgreementProps = {
        state: currentDesign ? design.snapshot.agreement?.state : undefined,
        prominent: target !== undefined || walk?.kind === "scope" ||
          (walk === undefined && (walkFlows.length === 0 || design.snapshot.compared_with !== "none")),
        disabled: proposalDisabled || waitingForProposals,
        launchUnavailable: target === undefined && launchUnavailable,
        launchChoices: target === undefined ? launchChoices : undefined,
        updating: target !== undefined,
        includes,
        waitingForProposals,
        onNavigate: navigate,
        holdFirst: targetProgress?.latest_run?.state === "running",
        onAgree: (early) => void agreeProposal({ ...confirmation, waive_skeptic: early }, addTo, readyPredecessors, pendingPredecessors),
        onHold: target === undefined ? undefined : () => void agreeProposal(confirmation, undefined, readyPredecessors, pendingPredecessors),
      };
      body = address.proposal?.design !== undefined ? (
        <InspectView snapshot={design.snapshot} position={address.proposal.design} onNavigate={(next) => navigate(next, selected)}
          documentEditing={documentEditing} documentHistory={historyButton} exportAgreed={exportAgreed}
          onDocumentQuestion={(file, passage) => openDesignNote(changeID, passage, { kind: "document", location: workspaceURL({
            kind: "change", id: changeID, proposal: { revision: requestRevision, design: { kind: "document", file } },
          }) })}
          subject={{ title: design.revision.summary, changeID, revision: requestRevision }} />
      ) : walk !== undefined ? (
        <WalkView key={requestRevision} changeID={changeID} revision={requestRevision} position={walk}
          exportAgreed={exportAgreed}
          flows={walk.kind === "flow" && !walkFlowKeys.has(walk.flowKey) ? design.snapshot.flows : walkFlows}
          snapshot={design.snapshot} agreement={<ProposalAgreement {...agreement} />} disabled={proposalDisabled}
          note={inlineNote === null ? sentNote === null ? undefined : (
            <SentWalkCorrection words={sentNote.words} onOpenChannel={openAgents} />
          ) : <WalkCorrection subject={inlineNote.subject} words={inlineNote.words} error={inlineNote.error}
            saving={sendingDesignNote} disabled={proposalDisabled} onWords={draftDesignNote}
            onCancel={() => { designNote = null; render(); }} onSend={() => void sendDesignNote()} />}
          onNavigate={(next) => navigate(next, selected)} onCorrect={(subject) => openDesignNote(changeID, subject,
            walkLocation === undefined || walk.kind !== "flow" ? undefined : { kind: "walk", location: walkLocation, flowKey: walk.flowKey })} />
      ) : <ProposalView key={requestRevision} revision={design.revision} snapshot={design.snapshot}
        updateNotice={updateBlocker === undefined ? undefined :
          <div className="workspace-actions" role="status">
            <strong>{updateBlocker.message}</strong>
            {historyButton}
          </div>}
        decisionKey={address.proposal?.decision} questionsToAnswer={questionsToAnswer} original={<OriginalBrief brief={brief} />}
        boundary={boundary === undefined ? undefined : renderMessageMarkdown(boundary)}
        privateSources={<BriefSources sources={brief.outcomes?.direction.source_reads} />}
        agreement={agreement} walkFlows={walkFlows}
        onWalk={(walk) => navigate({ kind: "change", id: changeID, proposal: { revision: requestRevision, walk } }, selected)}
        designAddress={(design) => ({ kind: "change", id: changeID, proposal: { revision: requestRevision, design } })}
        onNavigate={(next) => navigate(next, selected)}
        disabled={proposalDisabled}
        error={subjectError ?? proposalError}
        draft={questionDraft} onDraft={(draft) => {
          if (answerKey === null) return;
          answerDraft = { key: answerKey, value: draft };
          saveStoredValue(answerKey, JSON.stringify(draft));
          render();
        }}
        onOpenCurrent={!disabled && (subjectError !== null || (savedCard?.proposed_revision !== undefined &&
          requestRevision !== savedCard.proposed_revision.request_revision)) ? () => navigate({ kind: "change", id: changeID }) : undefined}
        onOpenAgreed={savedCard?.status === "confirmed" && requestRevision !== savedCard.request_revision ? () => navigate({
          kind: "change", id: changeID, proposal: { revision: savedCard.request_revision },
        }) : undefined}
        onDecision={(decision) => navigate({ kind: "change", id: changeID, proposal: { revision: requestRevision, decision } }, selected)}
        onAnswer={(key, answer, fromFlow) => {
          if (fromFlow) void updateProposal("answer_decision", {
            change_id: changeID, request_revision: requestRevision, decision_key: key, answer,
          }, next);
          else void updateProposal("send_team_message", {
            to: "guide", text: answer.value, context: { type: "revise_answers", value: {
              change_id: changeID, request_revision: requestRevision, answers: { [key]: answer.value },
            } },
          }, next);
        }}
        replacingBuild={replacingBuild}
        onDefer={target === undefined || !readyProposal ? undefined : () => void updateProposal("defer_proposal", {
          change_id: changeID, request_revision: requestRevision,
        }, buildAddress)}
        onDecline={savedCard?.proposed_revision?.request_revision !== requestRevision ? undefined : () =>
          void updateProposal("decline_revision", { change_id: changeID, request_revision: requestRevision },
            replacingBuild ? buildAddress : { kind: "change", id: changeID, proposal: { revision: savedCard.request_revision } })}
        onCorrect={(subject) => openDesignNote(changeID, subject)} />;
    } else if (selected?.brief && (subjectError === null || reconnecting)) {
      const changeID = selected.brief.change_id;
      body = <BriefView key={changeID} brief={selected.brief}
        team={team} disabled={disabled || subjectError !== null} sending={waking} message={wakeMessage}
        onSend={() => void sendBrief(changeID)}
        onCorrect={(subject) => openDesignNote(changeID, subject)}
        onOpenChannel={openAgents}
        onOpenTerminal={openTerminal} />;
    } else {
      body = <WorkspaceStage>
        {subjectError === null ? <p>Opening change…</p> : (
          <>
            <h1>This change’s design could not be read.</h1>
            <p role="alert">{subjectError}</p>
            {unsentAnswer === "" ? null : (
              <label>Unsent answer<Textarea value={unsentAnswer} readOnly rows={3} /></label>
            )}
            <div className="workspace-actions">
              <Button variant="primary" onClick={() => void refresh()} disabled={disabled}>Retry</Button>
              {current !== null && address.kind === "change" && address.proposal !== undefined ? (
                <Button variant="secondary" onClick={() => navigate({ kind: "change", id: current })}>
                  Open current proposal
                </Button>
              ) : null}
              <Button variant="ghost" onClick={() => {
                if (channelWords.trim() === "") {
                  channelWords = "Please check why Highbay could not read change " + current + ". " + subjectError;
                  saveStoredValue(channelDraftKey, channelWords);
                }
                channelRecipient = "guide";
                openAgents();
              }}>Ask Architect to repair</Button>
            </div>
          </>
        )}
      </WorkspaceStage>;
    }

    const building = targetProgress !== undefined && !targetProgress.paused && targetProgress.setup.progress.state !== "stopped";
    const agreedSubject = showBuild || address.kind === "verdict" ||
      (address.kind === "change" && card?.status === "confirmed" &&
        (address.proposal === undefined || address.proposal.revision === card.request_revision) &&
        selected?.design !== undefined && selected.design.revision.request_revision === card.request_revision);
    const activeBuildLabel = openBuild?.checked_slices !== undefined && openBuild.total_slices !== undefined && openBuild.total_slices > 1
      ? `Building · ${openBuild.checked_slices} of ${openBuild.total_slices}` : "Building";
    viewRoot.render(<>
      <WorkspaceBar project={projectHasChanges || address.kind === "project-design" ? session.project_name : "Highbay"} subject={subject}
        agreed={agreedSubject} address={address}
        stage={showBuild || refusedStart !== undefined ? "Build" : address.kind === "verdict" ? "Verdict" : address.kind === "change"
          ? address.proposal !== undefined || selected?.design !== undefined ? "Proposal" : "Brief"
          : address.kind === "project" && !projectHasChanges ? "Brief" : undefined}
        showAgents={projectHasChanges || hasActiveAgent || agentsOpen}
        activeFaces={activeCrewFaces(team.roles)}
        inspectAddress={showBuild && openBuild !== undefined ? { kind: "change", id: openBuild.change_id,
          proposal: { revision: openBuild.request_revision, design: { kind: "overview" } } }
          : address.kind === "change" && selected?.design !== undefined ? { kind: "change", id: address.id,
          proposal: { revision: selected.design.revision.request_revision, design: { kind: "overview" } } }
          : address.kind === "verdict" && verdict !== null ? verdict.history.merged_branch?.run_id === verdict.result.run_id
            ? { kind: "project-design", design: { kind: "architecture" } }
            : { kind: "change", id: verdict.result.change_id, proposal: {
              revision: verdict.result.request_revision, design: { kind: "overview" },
            } }
          : address.kind === "project-design" || (address.kind === "project" && workspace.merged.length > 0)
            ? { kind: "project-design", design: { kind: "overview" } } : undefined}
        buildStatus={latestRun?.state === "running" ? "Verifying" :
          building && (latestRun?.state !== "passed" || !latestRun.inputs_current) ? activeBuildLabel : undefined}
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
        disconnected={sessionStatus === "ended" || reconnecting}
        reviewCount={waiting.length} agentsOpen={agentsOpen} onNavigate={navigate}
        onNewChange={() => {
          navigate({ kind: "project" });
          window.requestAnimationFrame(() => {
            const field = document.querySelector("textarea[name=brief]");
            if (field instanceof HTMLTextAreaElement) field.focus();
          });
        }}
        onSupport={openSupport}
        onReference={() => { referenceOpen = true; render(); }}
        onAgents={() => {
          if (agentsOpen) closeAgents();
          else openAgents();
        }} />
      {buildError === undefined || showBuild || address.kind === "project" ? null : (
        <p className="recovery-banner" role="alert">{buildError}</p>
      )}
      {proposalError === null || address.kind !== "change" || address.proposal?.walk === undefined ? null : (
        <p className="recovery-banner" role="alert">{proposalError}</p>
      )}
      {body}
      <PauseBuildDialog build={buildToPause} busy={buildBusy} onClose={() => {
        if (buildToPause === undefined) return;
        buildToPause = undefined;
        render();
      }} />
      {verdictSetAside === undefined ? null : <SetAsideDialog selection={verdictSetAside} busy={buildBusy}
        onClose={() => { verdictSetAside = undefined; render(); }} />}
      {openTrial === undefined ? null : <LiveTrialDialog key={openTrial.subject.candidate_commit}
        selection={openTrial.subject} fromBuild={openTrial.fromBuild}
        checking={openTrial.fromBuild && target?.id === openTrial.subject.target_id && latestRun?.state === "running"}
        live={trialLive} nextModel={trialModel} recentMessages={team.recent_messages}
        error={trialError} notice={trialNotice} pending={trialPending || disabled}
        onClose={() => { liveTrial = undefined; render(); }}
        onOpenChannel={() => { liveTrial = undefined; openAgents(); }}
        onAsk={(text, service) => updateLiveTrial("send_team_message", {
          to: "builder", text, context: { type: "live_target", value: { ...openTrial.subject, service_key: service } },
        }, "Request sent to the Builder.")}
        onStop={(candidate_commit) => void updateLiveTrial("stop_live_target", { candidate_commit })}
        onConfigure={(model) => void updateLiveTrial("configure_model", model, "Model saved for the next start.")} />}
      <ModalDialog id="highbay-workspace-editable-file" open={editablePath?.path !== undefined} title="Editable file"
        onClose={() => { editablePath = null; render(); }}>
        <TextInput aria-label="Editable file path" value={editablePath?.path ?? ""} readOnly
          onFocus={(event) => event.currentTarget.select()} />
      </ModalDialog>
      {card === undefined || changeUpdates === undefined ? null : (
        <DesignUpdates key={card.change_id} changeID={card.change_id} revision={successor?.request_revision ?? card.request_revision}
          updates={changeUpdates} open={openDesignUpdates === card.change_id || selectedUpdate !== undefined} selected={selectedUpdate}
          disabled={disabled || designUpdatePending} error={designUpdateError}
          onClose={() => {
            openDesignUpdates = null;
            if (addressedDocument?.design?.kind === "document" && selectedUpdate !== undefined) {
              navigate({ kind: "change", id: card.change_id, proposal: {
                revision: addressedDocument.revision, design: { ...addressedDocument.design, update: undefined },
              } }, selected);
            } else render();
          }}
          onNavigate={(next) => { openDesignUpdates = null; navigate(next, selected); }}
          onCancel={(updateID) => void changeDesignUpdate("cancel_design_update", { change_id: card.change_id, update_id: updateID })}
          onResolve={(updateID, resolution) => void changeDesignUpdate("resolve_design_update", { change_id: card.change_id, update_id: updateID, resolution })}
          onUndo={(id) => requestDesignAction(card.change_id, successor?.request_revision ?? card.request_revision, "undo", id)}
          onRestore={(revision) => requestDesignAction(card.change_id, successor?.request_revision ?? card.request_revision, "restore", revision)} />
      )}
      <ModalDialog id="workspace-design-note" open={designNote !== null && designNote.context.kind !== "walk"}
        title={designNote?.context.kind === "document" ? "Ask the Architect" : "Tell the Architect what should change"}
        dismissible={!sendingDesignNote} onClose={() => { designNote = null; render(); }}
        footer={<Button variant="primary" type="submit" form="workspace-design-note-form"
          disabled={disabled || sendingDesignNote || (designNote?.words.trim() ?? "") === ""}>
          {sendingDesignNote ? "Sending…" : designNote?.context.kind === "document" ? "Send question" : "Send correction"}
        </Button>}>
        {designNote === null ? null : (
          <>
            <blockquote>{designNote.subject}</blockquote>
            <form id="workspace-design-note-form" onSubmit={(event) => { event.preventDefault(); void sendDesignNote(); }}>
              <Textarea aria-label={designNote.context.kind === "document" ? "Question" : "Correction"} value={designNote.words}
                rows={4} maxLength={3000} readOnly={sendingDesignNote}
                onChange={(event) => draftDesignNote(event.currentTarget.value)} />
            </form>
            {designNote.error === null ? null : <p role="alert" className="workspace-error">{designNote.error}</p>}
          </>
        )}
      </ModalDialog>
      <ModalDialog id="workspace-reference" open={referenceOpen} title="How Highbay designs your system"
        onClose={() => { referenceOpen = false; render(); }}
        footer={<Button variant="ghost" onClick={() => {
          referenceOpen = false;
          openSupport();
        }}>Support info <Icon name="arrow" /></Button>}>
        <WorkspaceReference snapshot={address.kind === "project-design" ? mergedDesign ?? undefined :
          selected?.earlierDesign ?? selected?.design?.snapshot} />
      </ModalDialog>
      <SupportInfo open={supportOpen} session={session} workspace={workspace} changes={changes} buildStatus={heading} traces={traces}
        refreshing={supportRefreshing} refreshed={supportRefreshed} error={supportError} disabled={disabled}
        onClose={() => { supportOpen = false; render(); }} onRefresh={() => void readSupport(true)} />
      {agentsOpen ? <Dock<AgentsTab> label="Agents" value={agentsTab} onClose={closeAgents}
        onChange={(tab) => {
          agentsTab = tab;
          if (tab === "models" && !agentOptionsChecked) void refreshAgentOptions();
          if (tab === "channel") void refresh();
          render();
        }}
        tabs={[
          { id: "channel", label: "Project channel", content: <ProjectChannel
          conversation={conversation} team={team} serviceTitles={serviceTitles} singleServiceKey={singleServiceKey}
          onTerminal={openTerminal}
          words={channelWords} files={channelFiles} busy={sendingMessage}
          disabled={disabled || channelReadError !== null} message={channelError}
          readError={channelReadError} onRefresh={() => { readConversationVersion = undefined; void refresh(); }}
          replyTo={channelReply} onReply={(seq) => {
            channelReply = seq;
            saveStoredValue(channelReplyKey, seq === undefined ? null : String(seq));
            render();
          }}
          recipient={channelRecipient}
          onFiles={(files) => { channelFiles = files; render(); }}
          onWords={(words) => {
            channelWords = words;
            saveStoredValue(channelDraftKey, words === "" ? null : words);
            render();
          }}
          onSend={() => void sendChannelMessage()} /> },
          { id: "terminals", label: "Terminals", content: agentsTab !== "terminals" ? null : role === null ? (
            terminals.length === 0 ? <p>Start an agent in Models to open its terminal.</p> : (
              <ul className="terminal-roster">
                {terminals.map((item) => (
                  <li key={item.handle}><Button variant="ghost" onClick={() => openTerminal(item)}>
                    {formatSenderName(item.role, item.service_key, serviceTitles, singleServiceKey)}
                  </Button></li>
                ))}
              </ul>
            )
          ) : <section className="workspace-terminal" aria-label={ROLE_TITLES[role.role] + " terminal"}>
          <div className="workspace-terminal-actions">
            {terminalError === null ? null : <p role="alert">{terminalError}</p>}
            <Button id="highbay-terminal-close" variant="ghost" onClick={closeTerminal}>Close terminal</Button>
          </div>
          <TerminalPane key={role.handle} role={role.role} roleState={role} changes={changes}
            autoFocus={terminalAutoFocus} restartSeq={terminalRevision} disabled={disabled}
            restarting={restartRole} showPaneLabel labelledByTab={false}
            onConsumeAutoFocus={() => { terminalAutoFocus = false; }}
            onCreateTicket={async (_, signal) => {
              const out = await request("create_terminal_ticket", { role: role.role, service_key: role.service_key }, signal);
              return out.ok ? { ok: true, ticket: out.result.ticket } : { ok: false, message: out.message };
            }}
            onRestart={() => void restartTerminal(role)}
            onFocusEscape={() => document.getElementById("highbay-terminal-close")?.focus()} />
        </section> },
          { id: "models", label: "Models", content: <ModelsView team={team} options={agentOptions} draft={modelDraft}
            discoveryError={optionsError} actionError={teamActionError} refreshing={refreshingOptions}
            working={disabled || teamActionPending || restartRole}
            onRefresh={() => void refreshAgentOptions()}
            onChoice={(role, choice) => { modelDraft = { ...modelDraft, [role]: choice }; render(); }}
            onSave={async (role, choice) => {
              if (await applyAgentChange("set_team_agent_choice", { role, choice }) && modelDraft[role] === choice) {
                delete modelDraft[role];
                render();
              }
            }}
            onStart={async (role, service_key, choice) => {
              if (await applyAgentChange("start_team_role", { role, service_key, choice }) && modelDraft[role] === choice) {
                delete modelDraft[role];
                render();
              }
            }}
            onRestart={(role, choice) => void restartTerminal(role, choice)}
            onLimit={(limit) => void applyAgentChange("set_parallel_builder_limit", { limit })} /> },
        ]} /> : null}
    </>);
  }

  document.getElementById("highbay-skip-link")?.addEventListener("click", (event) => {
    event.preventDefault();
    view.focus();
  });
  document.addEventListener("visibilitychange", () => {
    if (document.hidden) followRequest?.abort();
    else {
      void probeSession();
      void follow();
    }
  });
  window.addEventListener("beforeunload", (event) => {
    if (!confirmedReload && unsaved()) event.preventDefault();
  });
  window.addEventListener("popstate", () => {
    address = addressFromURL(window.location.search);
    selected = null;
    subjectError = null;
    verdictError = null;
    verdictActionError = undefined;
    liveTrial = undefined;
    wakeMessage = null;
    render();
    void refresh();
  });
  window.addEventListener("hashchange", () => {
    const link = browserLink();
    if (link === null) return;
    window.history.replaceState(null, "", window.location.pathname + window.location.search);
    if (unsaved()) {
      pendingLink = link;
      render();
    } else void signIn(link);
  });

  const link = browserLink();
  if (window.location.hash !== "") window.history.replaceState(null, "", window.location.pathname + window.location.search);
  render();
  void signIn(link);
}

// browserPause lets a hidden tab or an ended session interrupt a wait.
function browserPause(ms: number, signal: AbortSignal): Promise<void> {
  if (signal.aborted) return Promise.resolve();
  return new Promise((resolve) => {
    function done() {
      window.clearTimeout(timer);
      signal.removeEventListener("abort", done);
      resolve();
    }
    const timer = window.setTimeout(done, ms);
    signal.addEventListener("abort", done);
  });
}

bootstrapViewsPage();
