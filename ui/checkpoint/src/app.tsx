// Package main implements the Highbay Studio browser workspace (/views) across
// three streamlined surfaces:
// 1. Studio Header & 5-Column Kanban Board (Planning, Up next, Building,
//    Ready to merge, Merged)
// 2. Continuous Change Workspace (Summary, Questions, Journeys, Examples, C4
//    Architecture, Agree, Build Progress, Verification Results, Approve & Merge)
// 3. Full-Height Architect Conversation Rail & Auto-Docked Live Agent Terminal.

// zod-jitless must remain the first import so Zod v4 runs under strict CSP.
import "./zod-jitless";
import React from "react";
import { flushSync } from "react-dom";
import { createRoot, Root } from "react-dom/client";
import {
  WorkerChoices,
  WorkerRole,
  choicesForRoles,
  proposeGuideChoice,
  proposeWorkerChoices,
  roleChoiceError,
} from "./agent-choices";
import {
  ComposerAttachment,
  ComposerContext,
  ComposerDraft,
  ComposerRecipient,
  ConversationRail,
  SentPromptEntry,
  guideRoleNeedsStart,
  isContextAllowedForRecipient,
  resolveValidComposerRecipient,
} from "./components/conversation";
import { DraftWorkspaceView } from "./components/draft-workspace";
import { KanbanBoard } from "./components/kanban-board";
import { PlanSections, computeOpenQuestionCount } from "./components/plan-sections";
import { ResultsMergeSection } from "./components/results-merge-section";
import {
  ROLE_ORDER,
  StudioRole,
  changeShortTitle,
  describeRoleChip,
  isStudioRoleRelevant,
  isUserVisibleTeamMessage,
} from "./components/role-labels";
import { SessionEndedNotice, SignedOutReason, SignedOutView } from "./components/session";
import { Alert, Button } from "./components/shadcn";
import {
  TerminalDrawer,
  TerminalDrawerSize,
  TerminalTicketOutcome,
} from "./components/terminal-drawer";
import { UpdateBanner, UpdateProgress } from "./components/update-banner";
import {
  ActiveStudioView,
  MobileSurface,
  WorkspaceHeader,
} from "./components/workspace-frame";
import {
  PreservedDraft,
  PreservedEditItem,
  answerNeedsProcessing,
  areExamplesModified,
  computeUnappliedCustomCount,
  confirmedAnswersForCard,
  hasUnresolvedQuestionChoice,
  isDraftDirty,
  normalizeCustomChoice,
  serverAnswersForCard,
  serverAnswersForProposal,
} from "./context/cp1-draft";
import {
  AmbiguityQuestion,
  ArchitecturePreviewResult,
  ChangeBuild,
  ChangeCardResult,
  ChangeList,
  ConfigureModelPayload,
  ExampleItem,
  InstalledAgentOption,
  LiveTargetStatus,
  ModelConnection,
  OperationName,
  Operations,
  ProposedRevisionItem,
  ROUTES,
  RoleAgentChoice,
  ServerFailure,
  StoryRefreshResult,
  TeamConversation,
  TeamSnapshot,
  TestFindings,
  TraceSpan,
  UpdateStatusResult,
  VerificationReviewResult,
  VerificationStatusResult,
  isPlainObject,
} from "./types";

const WAIT_RETRY_MS = 5000;
const WAIT_RETRY_MAX_MS = 30000;
const SESSION_STORAGE_KEY = "highbay.session";

interface Failure {
  kind: "session" | "server" | "network" | "aborted";
  status: number;
  message: string;
  body?: ServerFailure;
}

type Outcome<T> = { ok: true; result: T } | ({ ok: false } & Failure);

type SessionState = "starting" | "active" | "signed-out" | "ended";

interface ChangeEditorState {
  card: ChangeCardResult;
  priorCard: ChangeCardResult | null;
  draftAnswers: Record<string, string>;
  draftExamples: ExampleItem[];
  customAnswerInputs: Record<string, string>;
  proposalRevision: string | null;
  proposalAnswers: Record<string, string>;
  proposalExamples: ExampleItem[];
  proposalCustomAnswerInputs: Record<string, string>;
  viewingProposal: boolean;
  preservedDraft: PreservedDraft | null;
  confirmError: string | null;
}

interface HistoryStateShape {
  view: ActiveStudioView;
  changeId?: string;
  mobileSurface?: MobileSurface;
}

type PrimaryActionKey =
  | "welcome_submit"
  | "new_submit"
  | "board_card"
  | "agree"
  | "adopt_proposal"
  | "approve_and_merge"
  | "retry_merge"
  | "resume_builds"
  | "queue_build"
  | "ask_refresh_drop"
  | "rail_send"
  | null;

function readLinkFromFragment(hash: string): string | null {
  const params = new URLSearchParams(hash.startsWith("#") ? hash.slice(1) : hash);
  const link = params.get("link");
  return link !== null && link !== "" ? link : null;
}

function isHistoryStateShape(value: unknown): value is HistoryStateShape {
  if (!isPlainObject(value)) {
    return false;
  }
  if (value.view !== "board" && value.view !== "change" && value.view !== "new") {
    return false;
  }
  if (value.changeId !== undefined && typeof value.changeId !== "string") {
    return false;
  }
  if (
    value.mobileSurface !== undefined &&
    value.mobileSurface !== "workspace" &&
    value.mobileSurface !== "architect" &&
    value.mobileSurface !== "agents"
  ) {
    return false;
  }
  return true;
}

function isNarrowViewport(): boolean {
  return (
    typeof window !== "undefined" &&
    typeof window.matchMedia === "function" &&
    window.matchMedia("(max-width: 1079px)").matches
  );
}

function examplesEqual(a: ExampleItem, b: ExampleItem): boolean {
  return (
    a.scenario === b.scenario &&
    a.input_summary === b.input_summary &&
    a.expected_outcome === b.expected_outcome &&
    a.verification_kind === b.verification_kind
  );
}

function findMatchingQuestion(
  prevId: string,
  prevQuestionText: string | undefined,
  nextQuestions: readonly AmbiguityQuestion[],
): AmbiguityQuestion | undefined {
  const byId = nextQuestions.find((q) => q.id === prevId);
  if (byId !== undefined && (prevQuestionText === undefined || byId.question === prevQuestionText)) {
    return byId;
  }
  if (prevQuestionText !== undefined) {
    const byText = nextQuestions.filter((q) => q.question === prevQuestionText);
    if (byText.length === 1) {
      return byText[0];
    }
  }
  return undefined;
}

function reconcileRevisionAnswers(
  prevQuestions: readonly AmbiguityQuestion[] | undefined,
  prevServerAnswers: Readonly<Record<string, string>>,
  prevLocalAnswers: Readonly<Record<string, string>>,
  nextQuestions: readonly AmbiguityQuestion[] | undefined,
  nextServerAnswers: Readonly<Record<string, string>>,
  revTag: string,
  carriedCustomInputs?: Readonly<Record<string, string>>,
  offerQuestionChoiceOnSurviving = false,
): { answers: Record<string, string>; orphaned: PreservedEditItem[] } {
  const kept: Record<string, string> = { ...nextServerAnswers };
  const orphaned: PreservedEditItem[] = [];
  const prevById = new Map((prevQuestions ?? []).map((q) => [q.id, q]));
  const targetQuestions = nextQuestions ?? [];

  for (const [prevId, chosen] of Object.entries(prevLocalAnswers)) {
    if (chosen === "" || prevServerAnswers[prevId] === chosen) {
      continue;
    }
    const prevQ = prevById.get(prevId);
    const nextQ = findMatchingQuestion(prevId, prevQ?.question, targetQuestions);
    if (nextQ !== undefined) {
      if (nextServerAnswers[nextQ.id] === chosen) {
        continue;
      }
      if (
        nextQ.options.includes(chosen) &&
        !answerNeedsProcessing(nextQ, chosen) &&
        (!Object.prototype.hasOwnProperty.call(kept, nextQ.id) ||
          kept[nextQ.id] === prevServerAnswers[prevId])
      ) {
        kept[nextQ.id] = chosen;
        continue;
      }
      if (
        carriedCustomInputs !== undefined &&
        Object.prototype.hasOwnProperty.call(carriedCustomInputs, nextQ.id) &&
        normalizeCustomChoice(nextQ, carriedCustomInputs[nextQ.id]) === chosen
      ) {
        continue;
      }
      orphaned.push({
        key: `q:${prevId}:${revTag}`,
        label: nextQ.question,
        summary: chosen,
        ...(offerQuestionChoiceOnSurviving
          ? { questionChoice: { questionId: nextQ.id, answer: chosen } }
          : {}),
      });
      continue;
    }
    orphaned.push({
      key: `q:${prevId}:${revTag}`,
      label: prevQ?.question ?? prevId,
      summary: chosen,
    });
  }

  return { answers: kept, orphaned };
}

function areExamplesComplete(examples: readonly ExampleItem[]): boolean {
  return (
    examples.length > 0 &&
    examples.every(
      (ex) =>
        ex.scenario.trim() !== "" &&
        ex.input_summary.trim() !== "" &&
        ex.expected_outcome.trim() !== ""
    )
  );
}

function pruneSettledCustomInputs(
  questions: readonly AmbiguityQuestion[] | undefined,
  answers: Readonly<Record<string, string>>,
  inputs: Readonly<Record<string, string>>,
): Record<string, string> {
  const out: Record<string, string> = {};
  const qById = new Map((questions ?? []).map((q) => [q.id, q]));
  for (const [id, val] of Object.entries(inputs)) {
    const q = qById.get(id);
    const chosen = Object.prototype.hasOwnProperty.call(answers, id) ? answers[id] : "";
    if (val === "") {
      if (chosen !== "" && (q === undefined || !q.options.includes(chosen))) {
        out[id] = "";
      }
      continue;
    }
    if (q !== undefined && chosen !== "" && q.options.includes(chosen) && normalizeCustomChoice(q, val) === chosen) {
      continue;
    }
    out[id] = val;
  }
  return out;
}

function reconcileCustomAnswerInputs(
  prevQuestions: readonly AmbiguityQuestion[] | undefined,
  prevLocalAnswers: Readonly<Record<string, string>>,
  prevInputs: Readonly<Record<string, string>>,
  nextQuestions: readonly AmbiguityQuestion[] | undefined,
  nextAnswers: Readonly<Record<string, string>>,
  revTag: string,
): { inputs: Record<string, string>; orphaned: PreservedEditItem[] } {
  const inputs: Record<string, string> = {};
  const orphaned: PreservedEditItem[] = [];
  const prevById = new Map((prevQuestions ?? []).map((q) => [q.id, q]));
  const targets = nextQuestions ?? [];

  for (const [prevId, raw] of Object.entries(prevInputs)) {
    const trimmed = raw.trim();
    if (trimmed === "") {
      continue;
    }
    const prevQ = prevById.get(prevId);
    const prevChosen = Object.prototype.hasOwnProperty.call(prevLocalAnswers, prevId)
      ? prevLocalAnswers[prevId]
      : "";
    const resolvedPrev = prevQ !== undefined ? normalizeCustomChoice(prevQ, raw) : trimmed;
    const nextQ = findMatchingQuestion(prevId, prevQ?.question, targets);
    if (nextQ !== undefined) {
      const nextChosen = Object.prototype.hasOwnProperty.call(nextAnswers, nextQ.id)
        ? nextAnswers[nextQ.id]
        : "";
      if (
        nextChosen !== "" &&
        nextQ.options.includes(nextChosen) &&
        normalizeCustomChoice(nextQ, raw) === nextChosen
      ) {
        continue;
      }
      inputs[nextQ.id] = raw;
      continue;
    }
    if (resolvedPrev !== "" && resolvedPrev !== prevChosen) {
      orphaned.push({
        key: `custom:${prevId}:${revTag}`,
        label: prevQ?.question ?? prevId,
        summary: resolvedPrev,
      });
    }
  }
  return { inputs, orphaned };
}

function reconcileRevisionExamples(
  prevBaseExamples: readonly ExampleItem[],
  prevDraftExamples: readonly ExampleItem[],
  nextBaseExamples: readonly ExampleItem[],
  revTag: string,
  keepUserAdded = true,
): { examples: ExampleItem[]; orphaned: PreservedEditItem[] } {
  const nextExamples = nextBaseExamples.map((ex) => ({ ...ex }));
  const orphaned: PreservedEditItem[] = [];

  for (const draftEx of prevDraftExamples) {
    const prevBase = prevBaseExamples.find((s) => s.id === draftEx.id);
    if (prevBase !== undefined && examplesEqual(prevBase, draftEx)) {
      continue;
    }
    const nextIdx = nextExamples.findIndex((s) => s.id === draftEx.id);
    if (nextIdx >= 0) {
      if (examplesEqual(nextExamples[nextIdx], draftEx)) {
        continue;
      }
      if (prevBase !== undefined && examplesEqual(nextExamples[nextIdx], prevBase)) {
        nextExamples[nextIdx] = { ...draftEx };
        continue;
      }
    } else if (prevBase === undefined && keepUserAdded) {
      nextExamples.push({ ...draftEx });
      continue;
    }
    orphaned.push({
      key: `ex:${draftEx.id}:${revTag}`,
      label: draftEx.scenario || "Untitled example",
      summary: `${draftEx.input_summary} → ${draftEx.expected_outcome}`,
      examplePatch: { ...draftEx },
    });
  }

  return { examples: nextExamples, orphaned };
}

function createEditorState(
  card: ChangeCardResult,
  priorCard: ChangeCardResult | null = null,
  preservedDraft: PreservedDraft | null = null,
): ChangeEditorState {
  const proposal = card.proposed_revision;
  return {
    card,
    priorCard,
    draftAnswers: serverAnswersForCard(card),
    draftExamples: card.examples.map((ex) => ({ ...ex })),
    customAnswerInputs: {},
    proposalRevision: proposal?.request_revision ?? null,
    proposalAnswers: serverAnswersForProposal(proposal),
    proposalExamples: proposal !== undefined ? proposal.examples.map((ex) => ({ ...ex })) : [],
    proposalCustomAnswerInputs: {},
    viewingProposal: proposal !== undefined,
    preservedDraft,
    confirmError: null,
  };
}

function isProposalDraftDirty(ed: ChangeEditorState): boolean {
  const proposal = ed.card.proposed_revision;
  if (proposal === undefined) {
    return false;
  }
  if (
    computeUnappliedCustomCount(
      proposal.ambiguities,
      ed.proposalAnswers,
      ed.proposalCustomAnswerInputs
    ) > 0
  ) {
    return true;
  }
  const initialAnswers = serverAnswersForProposal(proposal);
  for (const q of proposal.ambiguities ?? []) {
    const cur = Object.prototype.hasOwnProperty.call(ed.proposalAnswers, q.id)
      ? ed.proposalAnswers[q.id]
      : "";
    const saved = Object.prototype.hasOwnProperty.call(initialAnswers, q.id)
      ? initialAnswers[q.id]
      : "";
    if (cur !== saved) {
      return true;
    }
  }
  return areExamplesModified(proposal.examples, ed.proposalExamples);
}

function collectProposalUnsavedItems(ed: ChangeEditorState): PreservedEditItem[] {
  const proposal = ed.card.proposed_revision;
  if (proposal === undefined) {
    return [];
  }
  const revTag = proposal.request_revision;
  const ansRec = reconcileRevisionAnswers(
    proposal.ambiguities,
    serverAnswersForProposal(proposal),
    ed.proposalAnswers,
    [],
    {},
    revTag
  );
  const customRec = reconcileCustomAnswerInputs(
    proposal.ambiguities,
    ed.proposalAnswers,
    ed.proposalCustomAnswerInputs,
    [],
    {},
    revTag
  );
  const exRec = reconcileRevisionExamples(
    proposal.examples,
    ed.proposalExamples,
    [],
    revTag,
    false
  );
  return [...ansRec.orphaned, ...customRec.orphaned, ...exRec.orphaned];
}

function collectUnsavedItems(ed: ChangeEditorState): PreservedEditItem[] {
  const revTag = ed.card.request_revision;
  const baseline =
    ed.card.status === "confirmed"
      ? confirmedAnswersForCard(ed.card)
      : serverAnswersForCard(ed.card);
  const ansRec = reconcileRevisionAnswers(
    ed.card.ambiguities,
    baseline,
    ed.draftAnswers,
    [],
    {},
    revTag
  );
  const customRec = reconcileCustomAnswerInputs(
    ed.card.ambiguities,
    ed.draftAnswers,
    ed.customAnswerInputs,
    [],
    {},
    revTag
  );
  const exRec = reconcileRevisionExamples(
    ed.card.examples,
    ed.draftExamples,
    [],
    revTag,
    false
  );
  return [...ansRec.orphaned, ...customRec.orphaned, ...exRec.orphaned, ...collectProposalUnsavedItems(ed)];
}

// bootstrapViewsPage mounts Highbay Studio into the static HTML regions.
export function bootstrapViewsPage() {
  const rawRootEl = document.getElementById("highbay-checkpoint-root");
  const rawSkipEl = document.getElementById("highbay-skip-link");
  const rawStatusEl = document.getElementById("highbay-checkpoint-status");
  const rawNavEl = document.getElementById("highbay-checkpoint-nav");
  const rawNoticesEl = document.getElementById("highbay-checkpoint-notices");
  const rawColumnsEl = document.getElementById("highbay-workspace-columns");
  const rawViewEl = document.getElementById("highbay-checkpoint-view");
  const rawTerminalEl = document.getElementById("highbay-terminal-region");
  const rawConversationEl = document.getElementById("highbay-conversation-rail");
  const rawTraceEl = document.getElementById("highbay-trace-region");

  if (
    !rawRootEl ||
    !rawStatusEl ||
    !rawNavEl ||
    !rawNoticesEl ||
    !rawColumnsEl ||
    !rawViewEl ||
    !rawTerminalEl ||
    !rawConversationEl ||
    !rawTraceEl
  ) {
    return;
  }

  const rootEl: HTMLElement = rawRootEl;
  const skipEl: HTMLAnchorElement | null = rawSkipEl instanceof HTMLAnchorElement ? rawSkipEl : null;
  const statusEl: HTMLElement = rawStatusEl;
  const navEl: HTMLElement = rawNavEl;
  const noticesEl: HTMLElement = rawNoticesEl;
  const columnsEl: HTMLElement = rawColumnsEl;
  const viewEl: HTMLElement = rawViewEl;
  const terminalRegionEl: HTMLElement = rawTerminalEl;
  const conversationRegionEl: HTMLElement = rawConversationEl;

  const navRoot: Root = createRoot(navEl);
  const noticeRoot: Root = createRoot(noticesEl);
  const viewRoot: Root = createRoot(viewEl);
  const terminalRoot: Root = createRoot(terminalRegionEl);
  const conversationRoot: Root = createRoot(conversationRegionEl);

  // Session & server identity
  let session: string | null = null;
  let sessionState: SessionState = "starting";
  let signedOutReason: SignedOutReason = "no-link";
  let signedOutMessage = "";
  let projectName = "";
  let serverVersion = "";
  let initialUiBuild: string | null = null;
  let uiBuildChanged = false;
  let updateStatus: UpdateStatusResult | null = null;
  let updateProgress: UpdateProgress | null = null;
  let pendingLinkFragment: string | null = null;

  // Navigation & surface state
  let activeView: ActiveStudioView = "board";
  let activeChangeId: string | null = null;
  let userChoseInitialView = false;
  let mobileSurface: MobileSurface = "workspace";
  let handlingPopState = false;

  // Domain state
  let changeList: ChangeList | null = null;
  let listSeq = 0;
  let listError: string | null = null;
  let waitOutage = false;
  let storyRefresh: StoryRefreshResult | null = null;
  const editorsByChangeId = new Map<string, ChangeEditorState>();
  const cardWriteSeqByChangeId = new Map<string, number>();
  const cardLoadErrors = new Map<string, string>();
  const buildsByChangeId = new Map<string, ChangeBuild>();
  const findingsByChangeId = new Map<string, TestFindings>();
  const architecturesByKey = new Map<string, ArchitecturePreviewResult>();
  const architectureErrorsByKey = new Map<string, string>();
  const verificationsByChangeId = new Map<string, VerificationStatusResult[]>();
  const selectedRunByChangeId = new Map<string, string>();
  const reviewsByRunId = new Map<string, VerificationReviewResult>();
  const reviewErrorsByRunId = new Map<string, string>();
  let reviewInvalidationGen = 0;
  const reviewObservedGenByRunId = new Map<string, number>();
  const reviewRequiredGenByRunId = new Map<string, number>();
  const pendingReviewRefreshRuns = new Set<string>();
  let liveTarget: LiveTargetStatus | null = null;
  let modelConnection: ModelConnection | null = null;

  // Team, conversation & terminal state
  let teamSnapshot: TeamSnapshot | null = null;
  let teamConversation: TeamConversation | null = null;
  let conversationError: string | null = null;
  let seenMessageCount = 0;
  let agentOptions: InstalledAgentOption[] | null = null;
  let agentOptionsAttempted = false;
  let agentOptionsError: string | null = null;
  let guideChoice: RoleAgentChoice | undefined = undefined;
  let guideChoiceEdited = false;
  let workerChoices: WorkerChoices = {};
  const editedWorkerRoles = new Set<WorkerRole>();

  // Drafts, composer & rail layout state
  let welcomePromptText = "";
  let welcomeSendError: string | null = null;
  let newChangePromptText = "";
  let newChangeSendError: string | null = null;
  let awaitingCreatedChangeFromNew = false;
  const composerDraftsByScope = new Map<string, ComposerDraft>();
  const composerSendErrorsByScope = new Map<string, string>();
  let railMaximized = false;
  let railCustomWidth: number | null = null;
  const sessionSentPrompts: SentPromptEntry[] = [];
  let awaitingSentMessageId: string | null = null;
  let awaitingSentRecipient: ComposerRecipient | null = null;
  let awaitingSawRoleWorking = false;
  const confirmedModeByChangeId = new Map<string, "building" | "plan">();
  let openArchitectureSeq = 0;

  // Terminal drawer state
  let terminalOpen = false;
  let terminalRole: StudioRole = "guide";
  let terminalAutoFocused = false;
  let terminalReturnFocusEl: HTMLElement | null = null;
  let terminalSize: TerminalDrawerSize = "default";
  let terminalCustomHeight: number | null = null;
  const terminalRestartSeq: Record<StudioRole, number> = {
    guide: 0,
    skeptic: 0,
    builder: 0,
    test_writer: 0,
  };
  let terminalActionError: string | null = null;
  let dismissedBurstSignature: string | null = null;
  let previouslyNeedsYouRoles = new Set<StudioRole>();

  // Modals & action errors
  let agentSettingsOpen = false;
  let teamActionError: string | null = null;
  let supportOpen = false;
  let traces: TraceSpan[] = [];
  let tracesError: string | null = null;
  let boardError: string | null = null;
  const buildReadErrorsByChangeId = new Map<string, string>();
  const buildActionErrorsByChangeId = new Map<string, string>();
  let mergeError: string | null = null;
  let liveTargetError: string | null = null;

  // In-flight flags & background question sync
  const QUESTION_DEBOUNCE_MS = 450;
  const inFlight = new Set<string>();
  const activeCardFetches = new Map<string, Promise<void>>();
  const pendingCardActivate = new Set<string>();
  const queuedQuestionChoices = new Map<string, Map<string, string>>();
  const inFlightQuestionsByScope = new Map<string, Map<string, string>>();
  const questionSyncTimers = new Map<string, number>();
  const questionSyncRunning = new Set<string>();
  const questionErrorsByScope = new Map<string, Map<string, string>>();
  let waitController: AbortController | null = null;
  let waitLoopRunning = false;
  let syncingRegions = false;
  let syncAgain = false;

  function isBusy(key: string): boolean {
    return inFlight.has(key);
  }

  function questionScopeKey(changeId: string, isProposal: boolean): string {
    return changeId + ":" + (isProposal ? "proposal" : "card");
  }

  function clearQuestionScope(scopeKey: string) {
    const timer = questionSyncTimers.get(scopeKey);
    if (timer !== undefined) {
      window.clearTimeout(timer);
      questionSyncTimers.delete(scopeKey);
    }
    queuedQuestionChoices.delete(scopeKey);
    questionErrorsByScope.delete(scopeKey);
  }

  function bumpCardWriteSeq(changeId: string) {
    cardWriteSeqByChangeId.set(
      changeId,
      (cardWriteSeqByChangeId.get(changeId) ?? 0) + 1
    );
  }

  function currentComposerScope(): string {
    return activeView === "change" && activeChangeId !== null
      ? "change:" + activeChangeId
      : "project";
  }

  function readComposerDraft(): ComposerDraft {
    const scope = currentComposerScope();
    return (
      composerDraftsByScope.get(scope) ?? {
        to: "guide",
        text: "",
        replyTo: null,
        context: null,
        attachments: [],
      }
    );
  }

  function updateComposerDraft(patch: Partial<ComposerDraft>) {
    const scope = currentComposerScope();
    const prev = readComposerDraft();
    const merged = { ...prev, ...patch };
    const nextTo = resolveValidComposerRecipient(
      merged.to,
      teamSnapshot,
      changeList?.open_build !== undefined
    );
    const nextCtx = isContextAllowedForRecipient(merged.context, nextTo)
      ? merged.context
      : null;
    composerDraftsByScope.set(scope, {
      ...merged,
      to: nextTo,
      context: nextCtx,
      ...(nextCtx === null && merged.context !== null ? { seededText: undefined } : {}),
    });
    composerSendErrorsByScope.delete(scope);
    syncAllRegions();
  }

  function resolveConfirmedMode(ed: ChangeEditorState): "building" | "plan" {
    const card = ed.card;
    if (card.status !== "confirmed") {
      return "plan";
    }
    const explicit = confirmedModeByChangeId.get(card.change_id);
    if (explicit !== undefined) {
      return explicit;
    }
    const cardErrors = questionErrorsByScope.get(questionScopeKey(card.change_id, false));
    const hasPlanActivity =
      card.proposed_revision !== undefined ||
      ed.preservedDraft !== null ||
      isDraftDirty(card, ed.draftAnswers, ed.draftExamples, ed.customAnswerInputs) ||
      computeUpdatingQuestionIds(card.change_id, false).size > 0 ||
      hasPendingQuestionSync(card.change_id, false) ||
      (cardErrors !== undefined && cardErrors.size > 0);
    return hasPlanActivity ? "plan" : "building";
  }

  function composerContextTarget(
    ctx: ComposerContext | null,
  ): { changeId: string; requestRevision: string } | null {
    if (ctx === null) {
      return null;
    }
    if (ctx.type === "refine_change") {
      return {
        changeId: ctx.value.change_id,
        requestRevision: ctx.value.request_revision,
      };
    }
    if (ctx.type === "revise_answers") {
      return {
        changeId: ctx.value.change_id,
        requestRevision: ctx.value.request_revision,
      };
    }
    return null;
  }

  function latestKnownCardRevision(changeId: string): string | null {
    const ed = editorsByChangeId.get(changeId);
    if (ed !== undefined) {
      return ed.card.proposed_revision?.request_revision ?? ed.card.request_revision;
    }
    const listed = changeList?.changes.find((c) => c.change_id === changeId);
    if (listed !== undefined) {
      return listed.proposed_revision ?? listed.request_revision;
    }
    return null;
  }

  function hasUnsavedPageInput(): boolean {
    if (welcomePromptText.trim() !== "" || newChangePromptText.trim() !== "") {
      return true;
    }
    for (const draft of composerDraftsByScope.values()) {
      const liveText =
        draft.historyBrowse !== undefined ? draft.historyBrowse.liveText : draft.text;
      if (liveText.trim() !== "" || draft.attachments.length > 0) {
        return true;
      }
    }
    for (const ed of editorsByChangeId.values()) {
      if (
        isDraftDirty(ed.card, ed.draftAnswers, ed.draftExamples, ed.customAnswerInputs) ||
        isProposalDraftDirty(ed) ||
        ed.preservedDraft !== null
      ) {
        return true;
      }
    }
    return false;
  }

  function discardAllUnsavedInput() {
    welcomePromptText = "";
    welcomeSendError = null;
    newChangePromptText = "";
    newChangeSendError = null;
    awaitingCreatedChangeFromNew = false;
    awaitingSentMessageId = null;
    awaitingSentRecipient = null;
    awaitingSawRoleWorking = false;
    composerDraftsByScope.clear();
    composerSendErrorsByScope.clear();
    for (const [id, ed] of editorsByChangeId.entries()) {
      clearQuestionScope(questionScopeKey(id, false));
      clearQuestionScope(questionScopeKey(id, true));
      editorsByChangeId.set(id, createEditorState(ed.card, ed.priorCard, null));
    }
    syncAllRegions();
  }

  function allUnsavedSummaryLines(): string[] {
    const out: string[] = [];
    if (welcomePromptText.trim() !== "") {
      out.push("Draft request: " + welcomePromptText.trim());
    }
    if (newChangePromptText.trim() !== "") {
      out.push("New change request: " + newChangePromptText.trim());
    }
    for (const draft of composerDraftsByScope.values()) {
      const liveText =
        draft.historyBrowse !== undefined ? draft.historyBrowse.liveText : draft.text;
      if (liveText.trim() !== "") {
        out.push("Unsent Architect message: " + liveText.trim());
      }
      if (draft.attachments.length > 0) {
        out.push(
          "Unsent attachments: " + draft.attachments.map((att) => att.name).join(", ")
        );
      }
    }
    for (const ed of editorsByChangeId.values()) {
      if (ed.preservedDraft !== null) {
        for (const item of ed.preservedDraft.items) {
          out.push(`${item.label}: ${item.summary}`);
        }
      }
      for (const item of collectUnsavedItems(ed)) {
        out.push(`${item.label}: ${item.summary}`);
      }
    }
    return out;
  }

  function saveStoredSession(token: string) {
    try {
      window.localStorage.setItem(SESSION_STORAGE_KEY, token);
    } catch {
      // In-memory session remains active.
    }
  }

  function readStoredSession(): string | null {
    try {
      const val = window.localStorage.getItem(SESSION_STORAGE_KEY);
      return val !== null && val !== "" ? val : null;
    } catch {
      return null;
    }
  }

  function clearStoredSession(rejectedToken: string | null) {
    if (rejectedToken === null) {
      return;
    }
    try {
      if (window.localStorage.getItem(SESSION_STORAGE_KEY) === rejectedToken) {
        window.localStorage.removeItem(SESSION_STORAGE_KEY);
      }
    } catch {
      // Ignore storage errors.
    }
  }

  async function send<K extends OperationName>(
    op: K,
    request: Operations[K]["request"],
    signal?: AbortSignal,
  ): Promise<Outcome<Operations[K]["result"]>> {
    const route = ROUTES[op];
    const encoded = route.encode(request);
    const headers: Record<string, string> = { Accept: "application/json" };
    if (encoded.body !== undefined) {
      headers["Content-Type"] = "application/json";
    }
    const sentSession = session;
    if (sentSession !== null) {
      headers.Authorization = "Bearer " + sentSession;
    }
    let status = 0;
    let text = "";
    try {
      const response = await fetch(encoded.path, {
        method: route.method,
        headers,
        body: encoded.body,
        signal,
        cache: "no-store",
        credentials: "omit",
        redirect: "error",
      });
      status = response.status;
      text = await response.text();
    } catch {
      if (signal?.aborted) {
        return { ok: false, kind: "aborted", status: 0, message: "The request was stopped." };
      }
      return {
        ok: false,
        kind: "network",
        status: 0,
        message: "The Highbay server did not answer. Check that highbay is still running.",
      };
    }
    let parsed: unknown = undefined;
    try {
      parsed = text === "" ? undefined : JSON.parse(text);
    } catch {
      parsed = undefined;
    }
    if (status === route.success) {
      if ((text === "" || parsed !== undefined) && route.decode(parsed)) {
        return { ok: true, result: parsed };
      }
      return {
        ok: false,
        kind: "server",
        status,
        message: `The server's answer to ${op} did not match its declared result.`,
      };
    }
    const body = route.decodeFailure(status, parsed) ? parsed : undefined;
    if (status === 401) {
      clearStoredSession(sentSession);
    }
    return {
      ok: false,
      kind: status === 401 ? "session" : "server",
      status,
      message: body !== undefined ? body.message : `Request refused (HTTP ${status}).`,
      body,
    };
  }

  async function runTracked<K extends OperationName>(
    busyKey: string,
    op: K,
    request: Operations[K]["request"],
  ): Promise<Outcome<Operations[K]["result"]>> {
    if (session === null) {
      endSession();
      return {
        ok: false,
        kind: "session",
        status: 401,
        message: "Session ended.",
      };
    }
    inFlight.add(busyKey);
    syncAllRegions();
    const outcome = await send(op, request);
    inFlight.delete(busyKey);
    if (!outcome.ok && outcome.kind === "session") {
      endSession();
    }
    syncAllRegions();
    return outcome;
  }

  function syncHistoryState(mode: "push" | "replace") {
    if (
      handlingPopState ||
      sessionState !== "active" ||
      readLinkFromFragment(window.location.hash) !== null
    ) {
      return;
    }
    const next: HistoryStateShape = {
      view: activeView,
      ...(activeView === "change" && activeChangeId !== null ? { changeId: activeChangeId } : {}),
      ...(mobileSurface !== "workspace" ? { mobileSurface } : {}),
    };
    const prev = window.history.state;
    if (isHistoryStateShape(prev) && JSON.stringify(prev) === JSON.stringify(next)) {
      return;
    }
    const url = window.location.pathname + window.location.search;
    if (mode === "push") {
      window.history.pushState(next, "", url);
    } else {
      window.history.replaceState(next, "", url);
    }
  }

  function signOut(reason: SignedOutReason, message: string) {
    session = null;
    sessionState = "signed-out";
    signedOutReason = reason;
    signedOutMessage = message;
    rootEl.dataset.session = "none";
    statusEl.textContent =
      reason === "link-used"
        ? "This link was already used. Run highbay in your project folder."
        : "Open Highbay from your project folder.";
    syncAllRegions();
  }

  function endSession() {
    if (sessionState !== "active") {
      return;
    }
    const expiredSession = session;
    session = null;
    clearStoredSession(expiredSession);
    sessionState = "ended";
    rootEl.dataset.session = "ended";
    for (const timer of questionSyncTimers.values()) {
      window.clearTimeout(timer);
    }
    questionSyncTimers.clear();
    queuedQuestionChoices.clear();
    if (waitController !== null) {
      waitController.abort();
    }
    if (pendingLinkFragment === null) {
      statusEl.textContent = "This page's Highbay session has ended.";
    }
    syncAllRegions();
  }

  // Data loaders
  async function loadAgentOptions(force = false) {
    if ((agentOptions !== null && !force) || isBusy("agent_options")) {
      return;
    }
    agentOptionsAttempted = true;
    const outcome = await runTracked("agent_options", "list_team_agent_options", {});
    if (!outcome.ok) {
      agentOptionsError = outcome.message;
      syncAllRegions();
      return;
    }
    agentOptionsError = null;
    agentOptions = outcome.result.agents;
    const saved = teamSnapshot?.saved_choices ?? {};
    if (!guideChoiceEdited) {
      guideChoice = proposeGuideChoice(agentOptions, saved);
    }
    const defaults = proposeWorkerChoices(["builder", "test_writer"], agentOptions, saved);
    for (const role of ["builder", "test_writer"] satisfies WorkerRole[]) {
      if (!editedWorkerRoles.has(role) && defaults[role] !== undefined) {
        workerChoices = { ...workerChoices, [role]: defaults[role] };
      }
    }
    syncAllRegions();
  }

  const handleLoadAgentOptions = () => {
    void loadAgentOptions(false);
  };

  const handleRefreshAgentOptions = () => {
    void loadAgentOptions(true);
  };

  async function loadTeam() {
    if (isBusy("get_team")) {
      return;
    }
    const outcome = await runTracked("get_team", "get_team", {});
    if (!outcome.ok) {
      return;
    }
    teamSnapshot = outcome.result;
    if (awaitingSentMessageId !== null) {
      const targetTo = awaitingSentRecipient ?? "guide";
      const targetRoles =
        targetTo === "team"
          ? teamSnapshot.roles
          : teamSnapshot.roles.filter((r) => r.role === targetTo);
      if (
        targetRoles.some(
          (r) =>
            r.state === "starting" ||
            r.state === "working" ||
            r.state === "needs_you"
        )
      ) {
        awaitingSawRoleWorking = true;
      } else if (
        awaitingSawRoleWorking &&
        targetRoles.length > 0 &&
        targetRoles.every((r) => r.state === "waiting")
      ) {
        awaitingSentMessageId = null;
        awaitingSentRecipient = null;
        awaitingSawRoleWorking = false;
      }
    }
    if (agentOptions !== null) {
      if (!guideChoiceEdited) {
        guideChoice = proposeGuideChoice(agentOptions, teamSnapshot.saved_choices);
      }
      const defaults = proposeWorkerChoices(
        ["builder", "test_writer"],
        agentOptions,
        teamSnapshot.saved_choices
      );
      for (const role of ["builder", "test_writer"] satisfies WorkerRole[]) {
        if (!editedWorkerRoles.has(role) && defaults[role] !== undefined) {
          workerChoices = { ...workerChoices, [role]: defaults[role] };
        }
      }
    }

    // Auto-open docked terminal when managed agents actively run or newly enter
    // needs_you, without stealing keyboard focus or overriding user dismissal.
    const activeTerminalRoles = teamSnapshot.roles.filter(
      (r) =>
        r.has_terminal &&
        r.terminal_managed &&
        (r.state === "needs_you" || r.state === "working" || r.state === "starting")
    );
    const signature = activeTerminalRoles
      .map((r) => `${r.role}:${r.state}:${r.attention}`)
      .join("|");
    const currentNeedsYou = new Set<StudioRole>(
      activeTerminalRoles.filter((r) => r.state === "needs_you").map((r) => r.role)
    );
    const newlyNeedsYou = activeTerminalRoles.find(
      (r) => r.state === "needs_you" && !previouslyNeedsYouRoles.has(r.role)
    );
    previouslyNeedsYouRoles = currentNeedsYou;

    if (newlyNeedsYou !== undefined) {
      terminalOpen = true;
      terminalRole = newlyNeedsYou.role;
      terminalAutoFocused = false;
    } else if (activeTerminalRoles.length > 0 && signature !== dismissedBurstSignature) {
      if (!terminalOpen) {
        const preferred =
          activeTerminalRoles.find((r) => r.role === "builder") ??
          activeTerminalRoles.find((r) => r.role === "test_writer") ??
          activeTerminalRoles[0];
        terminalOpen = true;
        terminalRole = preferred.role;
        terminalAutoFocused = false;
      }
    } else if (activeTerminalRoles.length === 0) {
      dismissedBurstSignature = null;
    }
    syncAllRegions();
  }

  async function loadConversation() {
    if (isBusy("get_team_conversation")) {
      return;
    }
    const outcome = await runTracked("get_team_conversation", "get_team_conversation", {});
    if (!outcome.ok) {
      conversationError = outcome.message;
      syncAllRegions();
      return;
    }
    conversationError = null;
    teamConversation = outcome.result;
    const visibleMessages = teamConversation.messages.filter(isUserVisibleTeamMessage);
    if (awaitingSentMessageId !== null) {
      const sentIdx = visibleMessages.findIndex((m) => m.id === awaitingSentMessageId);
      if (
        sentIdx >= 0 &&
        visibleMessages.slice(sentIdx + 1).some((m) => m.sender_role !== "you")
      ) {
        awaitingSentMessageId = null;
        awaitingSentRecipient = null;
        awaitingSawRoleWorking = false;
      }
    }
    if (!isNarrowViewport() || mobileSurface === "architect") {
      seenMessageCount = visibleMessages.length;
    }
    syncAllRegions();
  }

  async function loadStoryRefresh() {
    const outcome = await runTracked("story_refresh", "get_story_refresh", {});
    if (outcome.ok) {
      storyRefresh = outcome.result;
      syncAllRegions();
    }
  }

  async function loadLiveAndModel() {
    const [liveOut, modelOut] = await Promise.all([
      send("get_live_target", {}),
      send("get_model_connection", {}),
    ]);
    if (liveOut.ok) {
      liveTarget = liveOut.result;
    }
    if (modelOut.ok) {
      modelConnection = modelOut.result;
    }
    syncAllRegions();
  }

  async function loadArchitecture(changeId: string, requestRevision: string) {
    const key = changeId + ":" + requestRevision;
    if (isBusy("arch:" + key)) {
      return;
    }
    const outcome = await runTracked("arch:" + key, "preview_architecture", {
      change_id: changeId,
      request_revision: requestRevision,
    });
    if (outcome.ok) {
      architecturesByKey.set(key, outcome.result);
      architectureErrorsByKey.delete(key);
    } else {
      architectureErrorsByKey.set(key, outcome.message);
    }
    syncAllRegions();
  }

  function currentRequiredReviewGen(runId: string): number {
    return Math.max(reviewInvalidationGen, reviewRequiredGenByRunId.get(runId) ?? 0);
  }

  function isReviewStale(runId: string): boolean {
    if (pendingReviewRefreshRuns.has(runId)) {
      return true;
    }
    if (!reviewsByRunId.has(runId)) {
      return false;
    }
    return (reviewObservedGenByRunId.get(runId) ?? -1) < currentRequiredReviewGen(runId);
  }

  async function loadRunReview(runId: string) {
    if (!runId) {
      return;
    }
    if (isBusy("review:" + runId)) {
      reviewRequiredGenByRunId.set(runId, currentRequiredReviewGen(runId) + 1);
      pendingReviewRefreshRuns.add(runId);
      syncAllRegions();
      return;
    }
    pendingReviewRefreshRuns.delete(runId);
    const startedGen = currentRequiredReviewGen(runId);
    const revOut = await runTracked("review:" + runId, "review_verification", {
      run_id: runId,
    });
    const invalidatedWhileInFlight = startedGen < currentRequiredReviewGen(runId);
    if (revOut.ok) {
      reviewsByRunId.set(runId, revOut.result);
      reviewObservedGenByRunId.set(runId, startedGen);
      reviewErrorsByRunId.delete(runId);
    } else if (
      revOut.kind !== "session" &&
      revOut.kind !== "aborted" &&
      !invalidatedWhileInFlight &&
      !pendingReviewRefreshRuns.has(runId)
    ) {
      reviewErrorsByRunId.set(runId, revOut.message);
    }
    const needsFollowUp =
      (pendingReviewRefreshRuns.has(runId) || invalidatedWhileInFlight) &&
      !waitOutage &&
      listError === null &&
      sessionState === "active";
    if (needsFollowUp) {
      pendingReviewRefreshRuns.delete(runId);
      syncAllRegions();
      await loadRunReview(runId);
      return;
    }
    syncAllRegions();
  }

  async function loadBuildSummary(changeId: string) {
    const out = await send("get_build", { change_id: changeId });
    if (out.ok) {
      buildsByChangeId.set(changeId, out.result);
      syncAllRegions();
    }
  }

  function isApprovalObservationCurrent(changeId: string): boolean {
    return (
      !waitOutage &&
      listError === null &&
      !isBusy("list_changes") &&
      !cardLoadErrors.has(changeId) &&
      !isBusy("card:" + changeId) &&
      !buildReadErrorsByChangeId.has(changeId) &&
      !isBusy("build:" + changeId)
    );
  }

  async function loadBuildAndVerifications(changeId: string) {
    const busyKey = "build:" + changeId;
    const trackedHere = !inFlight.has(busyKey);
    if (trackedHere) {
      inFlight.add(busyKey);
      syncAllRegions();
    }
    try {
      const [buildOut, verOut] = await Promise.all([
        send("get_build", { change_id: changeId }),
        send("list_verifications", { change_id: changeId }),
      ]);
      let passedRunId: string | null = null;
      if (buildOut.ok) {
        buildReadErrorsByChangeId.delete(changeId);
        buildsByChangeId.set(changeId, buildOut.result);
        if (buildOut.result.build.state === "started") {
          if (buildOut.result.build.taking.state === "passed") {
            passedRunId = buildOut.result.build.taking.run_id;
          }
          if (buildOut.result.build.test_writer.tests.state === "needs_changes") {
            const findingsOut = await send("get_test_findings", { change_id: changeId });
            if (findingsOut.ok) {
              findingsByChangeId.set(changeId, findingsOut.result);
            }
          } else {
            findingsByChangeId.delete(changeId);
          }
        } else {
          findingsByChangeId.delete(changeId);
        }
      } else if (buildOut.kind !== "session" && buildOut.kind !== "aborted") {
        buildsByChangeId.delete(changeId);
        buildReadErrorsByChangeId.set(changeId, buildOut.message);
      }
      if (verOut.ok) {
        verificationsByChangeId.set(changeId, verOut.result.runs);
      }
      const runs = verOut.ok ? verOut.result.runs : verificationsByChangeId.get(changeId) ?? [];
      const chosenRunId = selectedRunByChangeId.get(changeId) ?? runs[0]?.run_id;
      const reviewIds = new Set<string>();
      if (chosenRunId !== undefined) {
        reviewIds.add(chosenRunId);
      }
      if (passedRunId !== null) {
        reviewIds.add(passedRunId);
      }
      if (reviewIds.size > 0) {
        await Promise.all(Array.from(reviewIds).map((id) => loadRunReview(id)));
      }
    } finally {
      if (trackedHere) {
        inFlight.delete(busyKey);
      }
      syncAllRegions();
    }
  }

  async function fetchChangeCard(changeId: string, activateOnLoad = false): Promise<void> {
    if (!changeId) {
      return;
    }
    if (activateOnLoad) {
      pendingCardActivate.add(changeId);
    }
    const running = activeCardFetches.get(changeId);
    if (running !== undefined) {
      await running;
      return;
    }
    const task = runFetchChangeCard(changeId);
    activeCardFetches.set(changeId, task);
    try {
      await task;
    } finally {
      activeCardFetches.delete(changeId);
    }
  }

  async function runFetchChangeCard(changeId: string): Promise<void> {
    let nextCard: ChangeCardResult | null = null;
    for (let reconcileDepth = 0; reconcileDepth < 3; reconcileDepth++) {
      const observedWriteSeq = cardWriteSeqByChangeId.get(changeId) ?? 0;
      const observedListSeq = listSeq;
      const outcome = await runTracked("card:" + changeId, "get_change", { change_id: changeId });
      if ((cardWriteSeqByChangeId.get(changeId) ?? 0) !== observedWriteSeq) {
        // A card mutation committed while this read was in flight; refetch inside
        // the same single-flight promise so callers await a post-write snapshot.
        continue;
      }
      if (!outcome.ok) {
        if (outcome.kind !== "session" && outcome.kind !== "aborted") {
          cardLoadErrors.set(changeId, outcome.message);
        }
        pendingCardActivate.delete(changeId);
        syncAllRegions();
        return;
      }
      const candidate = outcome.result;
      if (listSeq !== observedListSeq) {
        const listed = changeList?.changes.find((c) => c.change_id === changeId);
        const candPropRev = candidate.proposed_revision?.request_revision ?? "";
        if (
          listed !== undefined &&
          (listed.request_revision !== candidate.request_revision ||
            listed.status !== candidate.status ||
            (listed.proposed_revision ?? "") !== candPropRev)
        ) {
          // Another session updated changeList while this get_change was pending;
          // refetch so the stale pre-update card never overwrites newer state.
          continue;
        }
      }
      nextCard = candidate;
      break;
    }
    if (nextCard === null) {
      pendingCardActivate.delete(changeId);
      return;
    }
    cardLoadErrors.delete(changeId);

    function markSentAnswersOnSurvivingQuestions(
      target: Record<string, string>,
      sentMaps: ReadonlyArray<ReadonlyMap<string, string> | undefined>,
      prevQuestions: readonly AmbiguityQuestion[] | undefined,
      nextQuestions: readonly AmbiguityQuestion[] | undefined,
    ) {
      const prevById = new Map((prevQuestions ?? []).map((q) => [q.id, q]));
      const targets = nextQuestions ?? [];
      for (const sent of sentMaps) {
        if (sent === undefined) {
          continue;
        }
        for (const [oldId, val] of sent.entries()) {
          if (findMatchingQuestion(oldId, prevById.get(oldId)?.question, targets) !== undefined) {
            target[oldId] = val;
          }
        }
      }
    }

    const existing = editorsByChangeId.get(changeId);
    if (existing === undefined) {
      editorsByChangeId.set(changeId, createEditorState(nextCard));
    } else if (existing.card.request_revision === nextCard.request_revision) {
      const cardScope = questionScopeKey(changeId, false);
      const nextCardSrv = serverAnswersForCard(nextCard);
      const prevCardSrv = serverAnswersForCard(existing.card);
      const mergedCardAnswers: Record<string, string> = { ...nextCardSrv };
      for (const [k, v] of Object.entries(existing.draftAnswers)) {
        if (v !== "" && prevCardSrv[k] !== v && nextCardSrv[k] === prevCardSrv[k]) {
          mergedCardAnswers[k] = v;
        }
      }
      const inFlightCard = inFlightQuestionsByScope.get(cardScope);
      if (inFlightCard !== undefined) {
        for (const [k, v] of inFlightCard.entries()) {
          mergedCardAnswers[k] = v;
        }
      }
      const queuedCard = queuedQuestionChoices.get(cardScope);
      if (queuedCard !== undefined) {
        for (const [k, v] of queuedCard.entries()) {
          mergedCardAnswers[k] = v;
        }
      }
      const nextCustomCard = pruneSettledCustomInputs(
        nextCard.ambiguities,
        mergedCardAnswers,
        existing.customAnswerInputs
      );

      const nextPropRev = nextCard.proposed_revision?.request_revision ?? null;
      const propScope = questionScopeKey(changeId, true);
      if (existing.proposalRevision === nextPropRev) {
        const nextPropSrv = serverAnswersForProposal(nextCard.proposed_revision);
        const prevPropSrv = serverAnswersForProposal(existing.card.proposed_revision);
        const mergedPropAnswers: Record<string, string> = { ...nextPropSrv };
        for (const [k, v] of Object.entries(existing.proposalAnswers)) {
          if (v !== "" && prevPropSrv[k] !== v && nextPropSrv[k] === prevPropSrv[k]) {
            mergedPropAnswers[k] = v;
          }
        }
        const inFlightProp = inFlightQuestionsByScope.get(propScope);
        if (inFlightProp !== undefined) {
          for (const [k, v] of inFlightProp.entries()) {
            mergedPropAnswers[k] = v;
          }
        }
        const queuedProp = queuedQuestionChoices.get(propScope);
        if (queuedProp !== undefined) {
          for (const [k, v] of queuedProp.entries()) {
            mergedPropAnswers[k] = v;
          }
        }
        const nextCustomProp = pruneSettledCustomInputs(
          nextCard.proposed_revision?.ambiguities,
          mergedPropAnswers,
          existing.proposalCustomAnswerInputs
        );
        editorsByChangeId.set(changeId, {
          ...existing,
          card: nextCard,
          draftAnswers: mergedCardAnswers,
          customAnswerInputs: nextCustomCard,
          proposalAnswers: mergedPropAnswers,
          proposalCustomAnswerInputs: nextCustomProp,
        });
      } else {
        clearQuestionScope(propScope);
        const transitioningFromConfirmedCard =
          existing.card.status === "confirmed" &&
          existing.card.proposed_revision === undefined &&
          nextCard.proposed_revision !== undefined;
        if (transitioningFromConfirmedCard) {
          clearQuestionScope(cardScope);
        }
        const sourceQuestions = transitioningFromConfirmedCard
          ? existing.card.ambiguities
          : existing.card.proposed_revision?.ambiguities;
        const sourceLocalAnswers = transitioningFromConfirmedCard
          ? existing.draftAnswers
          : existing.proposalAnswers;
        const sourceCustomInputs = transitioningFromConfirmedCard
          ? existing.customAnswerInputs
          : existing.proposalCustomAnswerInputs;
        const sourceBaseExamples = transitioningFromConfirmedCard
          ? existing.card.examples
          : existing.card.proposed_revision?.examples;
        const sourceDraftExamples = transitioningFromConfirmedCard
          ? existing.draftExamples
          : existing.proposalExamples;
        const prevPropSrv = {
          ...(transitioningFromConfirmedCard
            ? serverAnswersForCard(existing.card)
            : serverAnswersForProposal(existing.card.proposed_revision)),
        };
        markSentAnswersOnSurvivingQuestions(
          prevPropSrv,
          [
            inFlightQuestionsByScope.get(
              transitioningFromConfirmedCard ? cardScope : propScope
            ),
          ],
          sourceQuestions,
          nextCard.proposed_revision?.ambiguities
        );
        const nextPropSrv = serverAnswersForProposal(nextCard.proposed_revision);
        const revTag = existing.proposalRevision ?? existing.card.request_revision;
        const customRec = reconcileCustomAnswerInputs(
          sourceQuestions,
          sourceLocalAnswers,
          sourceCustomInputs,
          nextCard.proposed_revision?.ambiguities,
          nextPropSrv,
          revTag
        );
        const ansRec = reconcileRevisionAnswers(
          sourceQuestions,
          prevPropSrv,
          sourceLocalAnswers,
          nextCard.proposed_revision?.ambiguities,
          nextPropSrv,
          revTag,
          customRec.inputs,
          true
        );
        const exRec =
          nextCard.proposed_revision !== undefined && sourceBaseExamples !== undefined
            ? reconcileRevisionExamples(
                sourceBaseExamples,
                sourceDraftExamples,
                nextCard.proposed_revision.examples,
                revTag
              )
            : {
                examples:
                  nextCard.proposed_revision !== undefined
                    ? nextCard.proposed_revision.examples.map((ex) => ({ ...ex }))
                    : [],
                orphaned:
                  sourceBaseExamples !== undefined
                    ? reconcileRevisionExamples(
                        sourceBaseExamples,
                        sourceDraftExamples,
                        [],
                        revTag,
                        false
                      ).orphaned
                    : [],
              };
        const proposalUnsaved = [...ansRec.orphaned, ...customRec.orphaned, ...exRec.orphaned];
        const preserved: PreservedDraft | null =
          proposalUnsaved.length > 0 || existing.preservedDraft !== null
            ? {
                fromRevision:
                  proposalUnsaved.length > 0
                    ? revTag
                    : existing.preservedDraft!.fromRevision,
                items: [...(existing.preservedDraft?.items ?? []), ...proposalUnsaved],
              }
            : null;
        editorsByChangeId.set(changeId, {
          ...existing,
          card: nextCard,
          draftAnswers: transitioningFromConfirmedCard
            ? confirmedAnswersForCard(nextCard)
            : mergedCardAnswers,
          draftExamples: transitioningFromConfirmedCard
            ? nextCard.examples.map((ex) => ({ ...ex }))
            : existing.draftExamples,
          customAnswerInputs: transitioningFromConfirmedCard ? {} : nextCustomCard,
          proposalRevision: nextPropRev,
          proposalAnswers: ansRec.answers,
          proposalCustomAnswerInputs: customRec.inputs,
          proposalExamples: exRec.examples,
          viewingProposal: nextCard.proposed_revision !== undefined,
          preservedDraft: preserved,
        });
        if (nextCard.proposed_revision !== undefined) {
          confirmedModeByChangeId.set(changeId, "plan");
          statusEl.textContent = "The Architect proposed an updated plan.";
          if (
            awaitingSentMessageId !== null &&
            (awaitingSentRecipient === "guide" ||
              awaitingSentRecipient === "team" ||
              awaitingSentRecipient === null)
          ) {
            awaitingSentMessageId = null;
            awaitingSentRecipient = null;
            awaitingSawRoleWorking = false;
          }
        }
      }
    } else {
      const cardScope = questionScopeKey(changeId, false);
      const propScope = questionScopeKey(changeId, true);
      clearQuestionScope(cardScope);
      clearQuestionScope(propScope);
      const prevCardSrv = { ...serverAnswersForCard(existing.card) };
      markSentAnswersOnSurvivingQuestions(
        prevCardSrv,
        [inFlightQuestionsByScope.get(cardScope)],
        existing.card.ambiguities,
        nextCard.ambiguities
      );
      const nextCardSrv = serverAnswersForCard(nextCard);
      const revTag = existing.card.request_revision;
      const customRec = reconcileCustomAnswerInputs(
        existing.card.ambiguities,
        existing.draftAnswers,
        existing.customAnswerInputs,
        nextCard.ambiguities,
        nextCardSrv,
        revTag
      );
      const ansRec = reconcileRevisionAnswers(
        existing.card.ambiguities,
        prevCardSrv,
        existing.draftAnswers,
        nextCard.ambiguities,
        nextCardSrv,
        revTag,
        customRec.inputs,
        true
      );
      const exRec = reconcileRevisionExamples(
        existing.card.examples,
        existing.draftExamples,
        nextCard.examples,
        revTag
      );
      const propOrphaned = collectProposalUnsavedItems(existing);
      const unsaved = [
        ...ansRec.orphaned,
        ...customRec.orphaned,
        ...exRec.orphaned,
        ...propOrphaned,
      ];
      const preserved: PreservedDraft | null =
        unsaved.length > 0 || existing.preservedDraft !== null
          ? {
              fromRevision:
                unsaved.length > 0 ? revTag : existing.preservedDraft!.fromRevision,
              items: [...(existing.preservedDraft?.items ?? []), ...unsaved],
            }
          : null;
      const baseState = createEditorState(nextCard, existing.card, preserved);
      editorsByChangeId.set(changeId, {
        ...baseState,
        draftAnswers: ansRec.answers,
        customAnswerInputs: customRec.inputs,
        draftExamples: exRec.examples,
      });
      statusEl.textContent = "The Architect saved a newer revision of this plan.";
      if (
        awaitingSentMessageId !== null &&
        (awaitingSentRecipient === "guide" ||
          awaitingSentRecipient === "team" ||
          awaitingSentRecipient === null)
      ) {
        awaitingSentMessageId = null;
        awaitingSentRecipient = null;
        awaitingSawRoleWorking = false;
      }
    }

    if (pendingCardActivate.delete(changeId)) {
      activeView = "change";
      activeChangeId = changeId;
      syncHistoryState("replace");
    }

    const updatedEd = editorsByChangeId.get(changeId);
    const activeRev =
      updatedEd !== undefined &&
      updatedEd.viewingProposal &&
      nextCard.proposed_revision !== undefined
        ? nextCard.proposed_revision.request_revision
        : nextCard.request_revision;
    const archDisclosure = document.getElementById("highbay-architecture-disclosure");
    if (archDisclosure instanceof HTMLDetailsElement && archDisclosure.open) {
      void loadArchitecture(changeId, activeRev);
    }
    if (nextCard.status === "confirmed") {
      void loadBuildAndVerifications(changeId);
      void loadLiveAndModel();
    }
    syncAllRegions();
  }

  async function loadChanges(): Promise<boolean> {
    const hadEmptyLoadedList = changeList !== null && changeList.changes.length === 0;
    const previousIds = new Set((changeList?.changes ?? []).map((c) => c.change_id));
    const previousOpenBuildId = changeList?.open_build?.change_id ?? null;
    const hadListError = listError !== null;
    const outcome = await runTracked("list_changes", "list_changes", {});
    if (!outcome.ok) {
      listError = outcome.message;
      reviewInvalidationGen += 1;
      if (outcome.kind !== "session") {
        statusEl.textContent = "Could not read this project's changes; trying again.";
      }
      syncAllRegions();
      return false;
    }
    listError = null;
    if (hadListError) {
      reviewInvalidationGen += 1;
      statusEl.textContent = "This page is up to date with the Highbay server again.";
    }
    changeList = outcome.result;
    listSeq += 1;

    // Only auto-open a newly created card when the user has no unsent request
    // text in the Welcome or "+ New" composer.
    const newlyCreated = changeList.changes.find((c) => !previousIds.has(c.change_id));
    if (
      newlyCreated !== undefined &&
      awaitingSentMessageId !== null &&
      (awaitingSentRecipient === "guide" ||
        awaitingSentRecipient === "team" ||
        awaitingSentRecipient === null)
    ) {
      awaitingSentMessageId = null;
      awaitingSentRecipient = null;
      awaitingSawRoleWorking = false;
    }
    if (
      newlyCreated !== undefined &&
      ((activeView === "new" &&
        awaitingCreatedChangeFromNew &&
        newChangePromptText.trim() === "") ||
        (!userChoseInitialView &&
          hadEmptyLoadedList &&
          welcomePromptText.trim() === ""))
    ) {
      userChoseInitialView = true;
      awaitingCreatedChangeFromNew = false;
      activeView = "change";
      activeChangeId = newlyCreated.change_id;
      void fetchChangeCard(newlyCreated.change_id, true);
    } else if (
      !userChoseInitialView &&
      changeList.changes.length > 0 &&
      welcomePromptText.trim() === ""
    ) {
      userChoseInitialView = true;
      if (changeList.changes.length === 1) {
        const single = changeList.changes[0];
        activeView = "change";
        activeChangeId = single.change_id;
        void fetchChangeCard(single.change_id, true);
      } else {
        activeView = "board";
      }
    }

    // Refresh open build progress, any just-completed open build, and build
    // taking states needed to place confirmed cards truthfully on the Board.
    if (changeList.open_build !== undefined) {
      void loadBuildAndVerifications(changeList.open_build.change_id);
    }
    if (
      previousOpenBuildId !== null &&
      changeList.open_build?.change_id !== previousOpenBuildId
    ) {
      void loadBuildSummary(previousOpenBuildId);
    }
    const queuedSet = new Set(changeList.build_queue.map((q) => q.change_id));
    for (const item of changeList.changes) {
      if (
        item.status === "confirmed" &&
        !queuedSet.has(item.change_id) &&
        changeList.open_build?.change_id !== item.change_id &&
        !buildsByChangeId.has(item.change_id)
      ) {
        void loadBuildSummary(item.change_id);
      }
    }
    if (activeChangeId !== null) {
      const listed = changeList.changes.find((c) => c.change_id === activeChangeId);
      if (listed !== undefined) {
        const existing = editorsByChangeId.get(activeChangeId);
        const cardChanged =
          existing === undefined ||
          cardLoadErrors.has(activeChangeId) ||
          existing.card.request_revision !== listed.request_revision ||
          existing.card.status !== listed.status ||
          (existing.card.proposed_revision?.request_revision ?? "") !==
            (listed.proposed_revision ?? "");
        if (cardChanged) {
          void fetchChangeCard(activeChangeId, false);
        } else if (
          existing.card.status === "confirmed" &&
          changeList.open_build?.change_id !== activeChangeId
        ) {
          void loadBuildAndVerifications(activeChangeId);
        }
      }
    }
    if (changeList.changes.length === 0) {
      void loadStoryRefresh();
    }

    startWaiting();
    syncAllRegions();
    return true;
  }

  async function probeSessionBuild() {
    if (session === null || sessionState !== "active") {
      return;
    }
    const out = await send("get_browser_session", {});
    if (!out.ok) {
      if (out.kind === "session") {
        endSession();
      }
      return;
    }
    let changed = false;
    if (initialUiBuild !== null && out.result.ui_build !== initialUiBuild && !uiBuildChanged) {
      uiBuildChanged = true;
      changed = true;
    }
    const norm = (v: string) => (v.startsWith("v") ? v : "v" + v);
    if (updateStatus !== null && norm(out.result.version) === norm(updateStatus.latest_version)) {
      updateStatus = null;
      changed = true;
    }
    serverVersion = out.result.version;
    if (changed) {
      syncAllRegions();
    }
  }

  function startWaiting() {
    if (waitLoopRunning || sessionState !== "active" || document.hidden || changeList === null) {
      return;
    }
    waitLoopRunning = true;
    void (async () => {
      let retryMs = WAIT_RETRY_MS;
      let observedSince = changeList.version;
      try {
        while (sessionState === "active" && !document.hidden && changeList !== null) {
          const since = observedSince;
          const controller = new AbortController();
          waitController = controller;
          const outcome = await send("wait_for_changes", { since }, controller.signal);
          waitController = null;
          if (!outcome.ok) {
            if (outcome.kind === "aborted") {
              break;
            }
            if (outcome.kind === "session") {
              endSession();
              break;
            }
            waitOutage = true;
            reviewInvalidationGen += 1;
            statusEl.dataset.connectionWarning = "true";
            statusEl.textContent = "Reconnecting to Highbay server…";
            syncAllRegions();
            await new Promise<void>((resolve) => window.setTimeout(resolve, retryMs));
            retryMs = Math.min(WAIT_RETRY_MAX_MS, retryMs * 2);
            continue;
          }
          const recoveringFromOutage = waitOutage;
          waitOutage = false;
          delete statusEl.dataset.connectionWarning;
          if (recoveringFromOutage) {
            reviewInvalidationGen += 1;
          }
          if (outcome.result.version !== since) {
            void probeSessionBuild();
            const [changesOk] = await Promise.all([
              loadChanges(),
              loadTeam(),
              loadConversation(),
            ]);
            if (!changesOk) {
              if (sessionState !== "active" || document.hidden) {
                break;
              }
              await new Promise<void>((resolve) => window.setTimeout(resolve, retryMs));
              retryMs = Math.min(WAIT_RETRY_MAX_MS, retryMs * 2);
              continue;
            }
            if (recoveringFromOutage) {
              statusEl.textContent = "This page is up to date with the Highbay server again.";
              syncAllRegions();
            }
            observedSince = changeList?.version ?? outcome.result.version;
          } else if (recoveringFromOutage) {
            statusEl.textContent = "This page is up to date with the Highbay server again.";
            const refreshRunIds = new Set<string>();
            for (const b of buildsByChangeId.values()) {
              if (b.build.state === "started" && b.build.taking.state === "passed") {
                refreshRunIds.add(b.build.taking.run_id);
              }
            }
            for (const id of reviewsByRunId.keys()) {
              refreshRunIds.add(id);
            }
            for (const key of inFlight) {
              if (key.startsWith("review:")) {
                refreshRunIds.add(key.slice("review:".length));
              }
            }
            if (refreshRunIds.size > 0) {
              await Promise.all(Array.from(refreshRunIds).map((id) => loadRunReview(id)));
            }
            syncAllRegions();
          }
          retryMs = WAIT_RETRY_MS;
        }
      } finally {
        waitLoopRunning = false;
      }
    })();
  }

  // Navigation actions
  function openBoard(mode: "push" | "replace" = "push") {
    userChoseInitialView = true;
    awaitingCreatedChangeFromNew = false;
    railMaximized = false;
    activeView = "board";
    mobileSurface = "workspace";
    boardError = null;
    syncHistoryState(mode);
    syncAllRegions();
  }

  function openChange(changeId: string, mode: "push" | "replace" = "push") {
    userChoseInitialView = true;
    awaitingCreatedChangeFromNew = false;
    railMaximized = false;
    activeView = "change";
    activeChangeId = changeId;
    mobileSurface = "workspace";
    mergeError = null;
    void fetchChangeCard(changeId, false);
    syncHistoryState(mode);
    syncAllRegions();
  }

  function openNewChange(mode: "push" | "replace" = "push") {
    userChoseInitialView = true;
    awaitingCreatedChangeFromNew = false;
    railMaximized = false;
    activeView = "new";
    mobileSurface = "workspace";
    newChangeSendError = null;
    syncHistoryState(mode);
    syncAllRegions();
  }

  function closeTerminalDrawer(restoreFocus = false) {
    const activeTerminalRoles = (teamSnapshot?.roles ?? []).filter(
      (r) =>
        r.has_terminal &&
        r.terminal_managed &&
        (r.state === "needs_you" || r.state === "working" || r.state === "starting")
    );
    dismissedBurstSignature = activeTerminalRoles
      .map((r) => `${r.role}:${r.state}:${r.attention}`)
      .join("|");
    terminalOpen = false;
    if (mobileSurface === "agents") {
      mobileSurface = "workspace";
    }
    const returnEl = terminalReturnFocusEl;
    terminalReturnFocusEl = null;
    syncAllRegions();
    if (restoreFocus && returnEl !== null && returnEl.isConnected) {
      returnEl.focus();
    }
  }

  function openRoleTerminal(role: StudioRole, invoker: HTMLElement | null = null) {
    if (invoker !== null) {
      terminalReturnFocusEl = invoker;
    }
    railMaximized = false;
    terminalOpen = true;
    terminalRole = role;
    terminalAutoFocused = true;
    terminalActionError = null;
    if (isNarrowViewport()) {
      mobileSurface = "agents";
      syncHistoryState("replace");
    }
    syncAllRegions();
  }

  function toggleRoleTerminal(role: StudioRole, invoker: HTMLElement | null = null) {
    if (!isNarrowViewport() && terminalOpen && terminalRole === role) {
      closeTerminalDrawer(false);
      return;
    }
    openRoleTerminal(role, invoker);
  }

  function focusComposerForRole(
    role: ComposerRecipient,
    text = "",
    context: ComposerContext | null = null,
  ) {
    const scope = currentComposerScope();
    const prev = composerDraftsByScope.get(scope) ?? {
      to: "guide",
      text: "",
      replyTo: null,
      context: null,
      attachments: [],
    };
    const prevLive =
      prev.historyBrowse !== undefined ? prev.historyBrowse.liveText : prev.text;
    const nextText = prevLive.trim() !== "" ? prevLive : text;
    const validRole = resolveValidComposerRecipient(
      role,
      teamSnapshot,
      changeList?.open_build !== undefined
    );
    const nextCtx =
      context !== null
        ? isContextAllowedForRecipient(context, validRole)
          ? context
          : null
        : isContextAllowedForRecipient(prev.context, validRole)
        ? prev.context
        : null;
    composerDraftsByScope.set(scope, {
      to: validRole,
      text: nextText,
      replyTo: null,
      context: nextCtx,
      attachments: prev.attachments,
      historyBrowse: undefined,
      ...(text !== "" ? { seededText: text } : {}),
    });
    if (isNarrowViewport()) {
      mobileSurface = "architect";
    }
    syncAllRegions();
    window.setTimeout(() => {
      const input = document.getElementById("highbay-composer-input");
      if (input instanceof HTMLTextAreaElement) {
        input.focus();
        input.setSelectionRange(input.value.length, input.value.length);
      }
    }, 0);
  }

  function quoteToArchitect(text: string, context: ComposerContext | null) {
    focusComposerForRole("guide", text, context);
  }

  // Server mutation handlers
  async function handleSendToArchitect(
    text: string,
    context: ComposerContext | null,
    source: "rail" | "welcome" | "new_change",
    replyTo: number | null = null,
    attachments: readonly ComposerAttachment[] = [],
    to: ComposerRecipient = "guide",
  ) {
    const trimmed = text.trim();
    if (trimmed === "" && attachments.length === 0) {
      return;
    }
    const sentScope = currentComposerScope();
    const sentText = text;
    const sentAttachmentIds = new Set(attachments.map((att) => att.id));
    const busyKey = source === "rail" ? "send:rail:" + sentScope : "send:" + source;
    const effectiveTo: ComposerRecipient =
      source === "rail"
        ? resolveValidComposerRecipient(
            to,
            teamSnapshot,
            changeList?.open_build !== undefined
          )
        : "guide";
    const effectiveContext = isContextAllowedForRecipient(context, effectiveTo)
      ? context
      : null;
    const needsStart =
      (effectiveTo === "guide" || effectiveTo === "team") &&
      guideRoleNeedsStart(teamSnapshot);
    const payload: Operations["send_team_message"]["request"] = {
      to: effectiveTo,
      text: trimmed,
      ...(replyTo !== null ? { reply_to: replyTo } : {}),
      ...(effectiveContext !== null ? { context: effectiveContext } : {}),
      ...(attachments.length > 0
        ? {
            attachments: attachments.map((att) => ({
              name: att.name,
              media_type: att.mediaType,
              data: att.data,
            })),
          }
        : {}),
      ...(needsStart && guideChoice !== undefined ? { guide_choice: guideChoice } : {}),
    };
    const outcome = await runTracked(busyKey, "send_team_message", payload);
    if (!outcome.ok) {
      if (source === "welcome") {
        welcomeSendError = outcome.message;
      } else if (source === "new_change") {
        newChangeSendError = outcome.message;
      } else {
        composerSendErrorsByScope.set(sentScope, outcome.message);
      }
      syncAllRegions();
      return;
    }
    if (
      trimmed !== "" &&
      !sessionSentPrompts.some((entry) => entry.id === outcome.result.id)
    ) {
      sessionSentPrompts.push({ id: outcome.result.id, text: trimmed });
    }
    awaitingSentMessageId = outcome.result.id;
    awaitingSentRecipient = effectiveTo;
    awaitingSawRoleWorking = false;
    if (source === "welcome") {
      if (welcomePromptText === sentText || welcomePromptText.trim() === trimmed) {
        welcomePromptText = "";
      }
      welcomeSendError = null;
    } else if (source === "new_change") {
      if (newChangePromptText === sentText || newChangePromptText.trim() === trimmed) {
        newChangePromptText = "";
        awaitingCreatedChangeFromNew = true;
      }
      newChangeSendError = null;
    } else {
      const currentInSentScope = composerDraftsByScope.get(sentScope);
      if (currentInSentScope !== undefined) {
        const remainingText =
          currentInSentScope.historyBrowse !== undefined
            ? currentInSentScope.historyBrowse.liveText
            : currentInSentScope.text === sentText || currentInSentScope.text.trim() === trimmed
            ? ""
            : currentInSentScope.text.startsWith(sentText)
            ? currentInSentScope.text.slice(sentText.length).trimStart()
            : currentInSentScope.text;
        const remainingAttachments = currentInSentScope.attachments.filter(
          (att) => !sentAttachmentIds.has(att.id)
        );
        const keptTo = resolveValidComposerRecipient(
          currentInSentScope.to,
          teamSnapshot,
          changeList?.open_build !== undefined
        );
        const keptContext =
          remainingText === "" && remainingAttachments.length === 0
            ? null
            : isContextAllowedForRecipient(currentInSentScope.context, keptTo)
            ? currentInSentScope.context
            : null;
        composerDraftsByScope.set(sentScope, {
          to: keptTo,
          text: remainingText,
          replyTo: null,
          context: keptContext,
          attachments: remainingAttachments,
          historyBrowse: undefined,
        });
      }
      composerSendErrorsByScope.delete(sentScope);
    }
    await Promise.all([loadConversation(), loadTeam(), loadChanges()]);
  }

  async function handleSetBuildQueue(changeIds: string[]) {
    boardError = null;
    if (activeChangeId !== null) {
      buildActionErrorsByChangeId.delete(activeChangeId);
    }
    const outcome = await runTracked("set_build_queue", "set_build_queue", {
      change_ids: changeIds,
    });
    if (!outcome.ok) {
      boardError = outcome.message;
      if (activeChangeId !== null) {
        buildActionErrorsByChangeId.set(activeChangeId, outcome.message);
      }
      syncAllRegions();
      return;
    }
    changeList = outcome.result;
    listSeq += 1;
    if (activeChangeId !== null) {
      void loadBuildAndVerifications(activeChangeId);
    }
    void loadTeam();
    syncAllRegions();
  }

  async function handleToggleBuildPaused() {
    if (changeList === null) {
      return;
    }
    boardError = null;
    if (activeChangeId !== null) {
      buildActionErrorsByChangeId.delete(activeChangeId);
    }
    const outcome = await runTracked("set_build_paused", "set_build_paused", {
      paused: !changeList.build_paused,
    });
    if (!outcome.ok) {
      boardError = outcome.message;
      if (activeChangeId !== null) {
        buildActionErrorsByChangeId.set(activeChangeId, outcome.message);
      }
      syncAllRegions();
      return;
    }
    changeList = outcome.result;
    listSeq += 1;
    syncAllRegions();
  }

  async function handleConfirmIntent(
    changeId: string,
    targetRevision: string,
    answers: Record<string, string>,
    examples: ExampleItem[],
  ) {
    const ed = editorsByChangeId.get(changeId);
    if (ed !== undefined) {
      editorsByChangeId.set(changeId, { ...ed, confirmError: null });
    }
    const outcome = await runTracked("confirm:" + changeId, "confirm_intent", {
      change_id: changeId,
      request_revision: targetRevision,
      answers,
      examples,
    });
    if (!outcome.ok) {
      const shownError =
        outcome.status === 409
          ? "This plan was updated before your agreement was saved. Review the latest plan above and agree again."
          : outcome.message;
      const latest = editorsByChangeId.get(changeId);
      if (latest !== undefined) {
        editorsByChangeId.set(changeId, { ...latest, confirmError: shownError });
      }
      syncAllRegions();
      if (outcome.kind === "server") {
        bumpCardWriteSeq(changeId);
        await Promise.all([fetchChangeCard(changeId, false), loadChanges()]);
        const afterReload = editorsByChangeId.get(changeId);
        if (afterReload !== undefined && afterReload.confirmError === null) {
          editorsByChangeId.set(changeId, { ...afterReload, confirmError: shownError });
          syncAllRegions();
        }
      }
      return;
    }
    bumpCardWriteSeq(changeId);
    clearQuestionScope(questionScopeKey(changeId, false));
    clearQuestionScope(questionScopeKey(changeId, true));
    const updated = outcome.result;
    const latest = editorsByChangeId.get(changeId);
    let remainingItems: PreservedEditItem[] = [];
    if (latest !== undefined) {
      const ansRec = reconcileRevisionAnswers(
        latest.card.ambiguities,
        serverAnswersForCard(latest.card),
        latest.draftAnswers,
        updated.ambiguities,
        serverAnswersForCard(updated),
        updated.request_revision
      );
      const exRec = reconcileRevisionExamples(
        latest.card.examples,
        latest.draftExamples,
        updated.examples,
        updated.request_revision
      );
      remainingItems = [...ansRec.orphaned, ...exRec.orphaned];
    }
    editorsByChangeId.set(
      changeId,
      createEditorState(
        updated,
        null,
        remainingItems.length > 0
          ? { fromRevision: updated.request_revision, items: remainingItems }
          : null
      )
    );
    confirmedModeByChangeId.set(changeId, remainingItems.length > 0 ? "plan" : "building");
    viewEl.scrollTop = 0;
    if (typeof document !== "undefined" && document.documentElement !== null) {
      document.documentElement.scrollTop = 0;
    }
    await Promise.all([
      loadChanges(),
      loadBuildAndVerifications(changeId),
      loadTeam(),
    ]);
  }

  async function handleDeclineProposal(changeId: string, proposalRevision: string) {
    const before = editorsByChangeId.get(changeId);
    const proposalItems = before !== undefined ? collectProposalUnsavedItems(before) : [];
    const outcome = await runTracked("decline:" + changeId, "decline_revision", {
      change_id: changeId,
      request_revision: proposalRevision,
    });
    if (!outcome.ok) {
      const latest = editorsByChangeId.get(changeId);
      if (latest !== undefined) {
        editorsByChangeId.set(changeId, { ...latest, confirmError: outcome.message });
      }
      syncAllRegions();
      return;
    }
    bumpCardWriteSeq(changeId);
    clearQuestionScope(questionScopeKey(changeId, true));
    const latest = editorsByChangeId.get(changeId);
    const preserved: PreservedDraft | null =
      proposalItems.length > 0 || (latest?.preservedDraft ?? null) !== null
        ? {
            fromRevision: proposalRevision,
            items: [...(latest?.preservedDraft?.items ?? []), ...proposalItems],
          }
        : null;
    if (latest !== undefined && latest.card.request_revision === outcome.result.request_revision) {
      editorsByChangeId.set(changeId, {
        ...latest,
        card: outcome.result,
        proposalRevision: null,
        proposalAnswers: {},
        proposalExamples: [],
        proposalCustomAnswerInputs: {},
        viewingProposal: false,
        preservedDraft: preserved,
        confirmError: null,
      });
    } else {
      editorsByChangeId.set(
        changeId,
        createEditorState(outcome.result, latest?.priorCard ?? null, preserved)
      );
    }
    confirmedModeByChangeId.set(changeId, preserved !== null ? "plan" : "building");
    await loadChanges();
  }

  function computeUpdatingQuestionIds(changeId: string, isProposal: boolean): Set<string> {
    const scopeKey = questionScopeKey(changeId, isProposal);
    const out = new Set<string>();
    const ed = editorsByChangeId.get(changeId);
    const questions = isProposal
      ? ed?.card.proposed_revision?.ambiguities ?? []
      : ed?.card.ambiguities ?? [];
    const pendingMap = isProposal
      ? ed?.card.proposed_revision?.pending_answers
      : ed?.card.pending_answers;
    const queued = queuedQuestionChoices.get(scopeKey);
    const inflight = inFlightQuestionsByScope.get(scopeKey);

    for (const q of questions) {
      const override = queued?.get(q.id) ?? inflight?.get(q.id);
      if (override !== undefined) {
        if (answerNeedsProcessing(q, override)) {
          out.add(q.id);
        }
      } else if (
        isPlainObject(pendingMap) &&
        Object.prototype.hasOwnProperty.call(pendingMap, q.id)
      ) {
        out.add(q.id);
      }
    }
    return out;
  }

  function hasPendingQuestionSync(changeId: string, isProposal: boolean): boolean {
    const scopeKey = questionScopeKey(changeId, isProposal);
    return (
      questionSyncTimers.has(scopeKey) ||
      (queuedQuestionChoices.get(scopeKey)?.size ?? 0) > 0 ||
      (inFlightQuestionsByScope.get(scopeKey)?.size ?? 0) > 0
    );
  }

  function updateCustomAnswerInput(
    changeId: string,
    isProposal: boolean,
    questionId: string,
    value: string | undefined,
  ) {
    const latest = editorsByChangeId.get(changeId);
    if (latest === undefined) {
      return;
    }
    const questions = isProposal
      ? latest.card.proposed_revision?.ambiguities ?? []
      : latest.card.ambiguities ?? [];
    const answers = isProposal ? latest.proposalAnswers : latest.draftAnswers;
    const amb = questions.find((q) => q.id === questionId);
    const selected = Object.prototype.hasOwnProperty.call(answers, questionId)
      ? answers[questionId]
      : "";
    const isCustomSelected =
      selected.trim() !== "" && !(amb?.options.includes(selected) ?? false);

    if (isProposal) {
      const next = { ...latest.proposalCustomAnswerInputs };
      if (value === undefined || (value === "" && !isCustomSelected)) {
        delete next[questionId];
      } else {
        next[questionId] = value;
      }
      editorsByChangeId.set(changeId, {
        ...latest,
        proposalCustomAnswerInputs: next,
        confirmError: null,
      });
    } else {
      const next = { ...latest.customAnswerInputs };
      if (value === undefined || (value === "" && !isCustomSelected)) {
        delete next[questionId];
      } else {
        next[questionId] = value;
      }
      editorsByChangeId.set(changeId, {
        ...latest,
        customAnswerInputs: next,
        confirmError: null,
      });
    }
    syncAllRegions();
  }

  function selectQuestionAnswer(
    changeId: string,
    isProposal: boolean,
    questionId: string,
    option: string,
    immediate = false,
  ) {
    const latest = editorsByChangeId.get(changeId);
    if (latest === undefined) {
      return;
    }
    const scopeKey = questionScopeKey(changeId, isProposal);
    const errMap = questionErrorsByScope.get(scopeKey);
    if (errMap !== undefined) {
      errMap.delete(questionId);
      if (errMap.size === 0) {
        questionErrorsByScope.delete(scopeKey);
      }
    }

    let nextPreserved = latest.preservedDraft;
    if (nextPreserved !== null) {
      const filtered = nextPreserved.items.filter(
        (entry) => entry.questionChoice?.questionId !== questionId
      );
      if (filtered.length !== nextPreserved.items.length) {
        nextPreserved =
          filtered.length > 0
            ? { fromRevision: nextPreserved.fromRevision, items: filtered }
            : null;
      }
    }

    if (isProposal) {
      editorsByChangeId.set(changeId, {
        ...latest,
        proposalAnswers: { ...latest.proposalAnswers, [questionId]: option },
        preservedDraft: nextPreserved,
        confirmError: null,
      });
    } else {
      editorsByChangeId.set(changeId, {
        ...latest,
        draftAnswers: { ...latest.draftAnswers, [questionId]: option },
        preservedDraft: nextPreserved,
        confirmError: null,
      });
    }

    const questions = isProposal
      ? latest.card.proposed_revision?.ambiguities ?? []
      : latest.card.ambiguities ?? [];
    const amb = questions.find((q) => q.id === questionId);
    const serverPendingMap = isProposal
      ? latest.card.proposed_revision?.pending_answers
      : latest.card.pending_answers;
    const serverPendingVal = isPlainObject(serverPendingMap)
      ? serverPendingMap[questionId]
      : undefined;
    const serverDraftMap = isProposal
      ? latest.card.proposed_revision?.draft_answers
      : latest.card.draft_answers;
    const serverDraftVal = isPlainObject(serverDraftMap)
      ? serverDraftMap[questionId]
      : undefined;
    const inFlightVal = inFlightQuestionsByScope.get(scopeKey)?.get(questionId);
    const needsServerSync =
      (amb !== undefined && answerNeedsProcessing(amb, option)) ||
      (serverPendingVal !== undefined && serverPendingVal !== option) ||
      (serverDraftVal !== undefined && serverDraftVal !== option) ||
      (inFlightVal !== undefined && inFlightVal !== option);

    if (!needsServerSync) {
      const queued = queuedQuestionChoices.get(scopeKey);
      if (queued !== undefined) {
        queued.delete(questionId);
        if (queued.size === 0) {
          queuedQuestionChoices.delete(scopeKey);
          const timer = questionSyncTimers.get(scopeKey);
          if (timer !== undefined) {
            window.clearTimeout(timer);
            questionSyncTimers.delete(scopeKey);
          }
        }
      }
      syncAllRegions();
      return;
    }

    let queued = queuedQuestionChoices.get(scopeKey);
    if (queued === undefined) {
      queued = new Map<string, string>();
      queuedQuestionChoices.set(scopeKey, queued);
    }
    queued.set(questionId, option);

    const existingTimer = questionSyncTimers.get(scopeKey);
    if (existingTimer !== undefined) {
      window.clearTimeout(existingTimer);
      questionSyncTimers.delete(scopeKey);
    }

    syncAllRegions();
    if (immediate) {
      void flushQuestionSync(changeId, isProposal);
    } else {
      const timerId = window.setTimeout(() => {
        questionSyncTimers.delete(scopeKey);
        void flushQuestionSync(changeId, isProposal);
      }, QUESTION_DEBOUNCE_MS);
      questionSyncTimers.set(scopeKey, timerId);
    }
  }

  function retryQuestionAnswer(changeId: string, isProposal: boolean, questionId: string) {
    const latest = editorsByChangeId.get(changeId);
    if (latest === undefined) {
      return;
    }
    const answers = isProposal ? latest.proposalAnswers : latest.draftAnswers;
    const val = Object.prototype.hasOwnProperty.call(answers, questionId)
      ? answers[questionId]
      : "";
    if (val.trim() === "") {
      return;
    }
    selectQuestionAnswer(changeId, isProposal, questionId, val, true);
  }

  function restorePreservedItem(changeId: string, itemKey: string) {
    const latest = editorsByChangeId.get(changeId);
    if (latest === undefined || latest.preservedDraft === null) {
      return;
    }
    const item = latest.preservedDraft.items.find((entry) => entry.key === itemKey);
    if (item === undefined) {
      return;
    }
    const remaining = latest.preservedDraft.items.filter((entry) => entry.key !== itemKey);
    const nextPreserved: PreservedDraft | null =
      remaining.length > 0
        ? { fromRevision: latest.preservedDraft.fromRevision, items: remaining }
        : null;
    const onProposal = latest.viewingProposal && latest.card.proposed_revision !== undefined;
    if (item.questionChoice !== undefined) {
      editorsByChangeId.set(changeId, {
        ...latest,
        preservedDraft: nextPreserved,
        confirmError: null,
      });
      selectQuestionAnswer(
        changeId,
        onProposal,
        item.questionChoice.questionId,
        item.questionChoice.answer,
        true
      );
      return;
    }
    if (item.examplePatch === undefined) {
      editorsByChangeId.set(changeId, { ...latest, preservedDraft: nextPreserved });
      syncAllRegions();
      return;
    }
    const patch = item.examplePatch;
    const baseList = onProposal ? latest.proposalExamples : latest.draftExamples;
    const idx = baseList.findIndex((ex) => ex.id === patch.id);
    const updatedExamples =
      idx >= 0
        ? baseList.map((ex, i) => (i === idx ? { ...patch } : ex))
        : [...baseList, { ...patch }];
    editorsByChangeId.set(changeId, {
      ...latest,
      ...(onProposal
        ? { proposalExamples: updatedExamples }
        : { draftExamples: updatedExamples }),
      preservedDraft: nextPreserved,
      confirmError: null,
    });
    syncAllRegions();
  }

  async function flushQuestionSync(changeId: string, isProposal: boolean) {
    const scopeKey = questionScopeKey(changeId, isProposal);
    const timer = questionSyncTimers.get(scopeKey);
    if (timer !== undefined) {
      window.clearTimeout(timer);
      questionSyncTimers.delete(scopeKey);
    }
    if (questionSyncRunning.has(scopeKey)) {
      return;
    }
    questionSyncRunning.add(scopeKey);
    try {
      while (true) {
        const queued = queuedQuestionChoices.get(scopeKey);
        if (queued === undefined || queued.size === 0) {
          break;
        }
        const ed = editorsByChangeId.get(changeId);
        if (ed === undefined) {
          queuedQuestionChoices.delete(scopeKey);
          break;
        }
        if (isProposal && ed.card.proposed_revision === undefined) {
          queuedQuestionChoices.delete(scopeKey);
          break;
        }
        const targetRevision = isProposal
          ? ed.card.proposed_revision!.request_revision
          : ed.card.request_revision;
        const questions = isProposal
          ? ed.card.proposed_revision!.ambiguities ?? []
          : ed.card.ambiguities ?? [];
        const currentAnswers = isProposal ? ed.proposalAnswers : ed.draftAnswers;
        const serverPendingMap = isProposal
          ? ed.card.proposed_revision!.pending_answers
          : ed.card.pending_answers;
        const serverDraftMap = isProposal
          ? ed.card.proposed_revision!.draft_answers
          : ed.card.draft_answers;
        const qById = new Map(questions.map((q) => [q.id, q]));

        const sentBatch = new Map<string, string>();
        for (const [qId, val] of Array.from(queued.entries())) {
          const amb = qById.get(qId);
          if (amb === undefined) {
            queued.delete(qId);
            continue;
          }
          const srvPending = isPlainObject(serverPendingMap) ? serverPendingMap[qId] : undefined;
          const srvDraft = isPlainObject(serverDraftMap) ? serverDraftMap[qId] : undefined;
          const stillNeeds =
            answerNeedsProcessing(amb, val) ||
            (srvPending !== undefined && srvPending !== val) ||
            (srvDraft !== undefined && srvDraft !== val);
          if (!stillNeeds || val.trim() === "") {
            queued.delete(qId);
            continue;
          }
          sentBatch.set(qId, val);
        }
        if (queued.size === 0) {
          queuedQuestionChoices.delete(scopeKey);
        }
        if (sentBatch.size === 0) {
          syncAllRegions();
          break;
        }

        const payloadAnswers: Record<string, string> = {};
        for (const q of questions) {
          const curVal = sentBatch.has(q.id)
            ? sentBatch.get(q.id)!
            : Object.prototype.hasOwnProperty.call(currentAnswers, q.id)
            ? currentAnswers[q.id]
            : "";
          if (curVal.trim() !== "") {
            payloadAnswers[q.id] = curVal;
          }
        }

        // Move sentBatch from queued to inFlight while keeping newer clicks in queued.
        const currentQueued = queuedQuestionChoices.get(scopeKey);
        if (currentQueued !== undefined) {
          for (const [qId, val] of sentBatch.entries()) {
            if (currentQueued.get(qId) === val) {
              currentQueued.delete(qId);
            }
          }
          if (currentQueued.size === 0) {
            queuedQuestionChoices.delete(scopeKey);
          }
        }
        inFlightQuestionsByScope.set(scopeKey, new Map(sentBatch));
        syncAllRegions();

        const pairs = Array.from(sentBatch.entries())
          .map(([k, v]) => `${qById.get(k)?.question ?? k}: ${v}`)
          .join("; ");
        const anyNeedsRevision = Array.from(sentBatch.entries()).some(([k, v]) => {
          const amb = qById.get(k);
          return amb !== undefined && answerNeedsProcessing(amb, v);
        });
        const messageLead = anyNeedsRevision
          ? `Update the plan for my selected ${sentBatch.size === 1 ? "answer" : "answers"}`
          : `Selected ${sentBatch.size === 1 ? "answer" : "answers"} matching the current plan`;
        const needsStart = guideRoleNeedsStart(teamSnapshot);
        const outcome = await runTracked("send:switch:" + scopeKey, "send_team_message", {
          to: "guide",
          text: `${messageLead}: ${pairs}`,
          context: {
            type: "revise_answers",
            value: {
              change_id: changeId,
              request_revision: targetRevision,
              answers: payloadAnswers,
            },
          },
          ...(needsStart && guideChoice !== undefined ? { guide_choice: guideChoice } : {}),
        });

        if (!outcome.ok) {
          inFlightQuestionsByScope.delete(scopeKey);
          if (outcome.kind === "session" || outcome.kind === "aborted") {
            queuedQuestionChoices.delete(scopeKey);
            syncAllRegions();
            break;
          }
          if (outcome.status === 409) {
            // Revision changed before or while sending: never auto-requeue or loop on 409.
            const prevEd = editorsByChangeId.get(changeId);
            const prevCardRev = prevEd?.card.request_revision ?? "";
            const prevPropRev = prevEd?.card.proposed_revision?.request_revision ?? "";
            clearQuestionScope(scopeKey);
            bumpCardWriteSeq(changeId);
            await Promise.all([
              fetchChangeCard(changeId, false),
              loadConversation(),
              loadTeam(),
              loadChanges(),
            ]);
            const afterEd = editorsByChangeId.get(changeId);
            const sameRevisions =
              afterEd !== undefined &&
              afterEd.card.request_revision === prevCardRev &&
              (afterEd.card.proposed_revision?.request_revision ?? "") === prevPropRev;
            if (sameRevisions) {
              let errMap = questionErrorsByScope.get(scopeKey);
              if (errMap === undefined) {
                errMap = new Map<string, string>();
                questionErrorsByScope.set(scopeKey, errMap);
              }
              for (const qId of sentBatch.keys()) {
                errMap.set(qId, outcome.message);
              }
            }
            syncAllRegions();
            break;
          }
          let errMap = questionErrorsByScope.get(scopeKey);
          if (errMap === undefined) {
            errMap = new Map<string, string>();
            questionErrorsByScope.set(scopeKey, errMap);
          }
          for (const qId of sentBatch.keys()) {
            errMap.set(qId, outcome.message);
          }
          syncAllRegions();
          break;
        }

        bumpCardWriteSeq(changeId);
        await Promise.all([
          fetchChangeCard(changeId, false),
          loadConversation(),
          loadTeam(),
          loadChanges(),
        ]);
        inFlightQuestionsByScope.delete(scopeKey);
        syncAllRegions();
      }
    } finally {
      inFlightQuestionsByScope.delete(scopeKey);
      questionSyncRunning.delete(scopeKey);
      syncAllRegions();
    }
  }

  async function handleDropBuild(changeId: string, startedAt: string) {
    boardError = null;
    buildActionErrorsByChangeId.delete(changeId);
    const outcome = await runTracked("drop_build", "drop_build", {
      change_id: changeId,
      started_at: startedAt,
    });
    if (!outcome.ok) {
      boardError = outcome.message;
      buildActionErrorsByChangeId.set(changeId, outcome.message);
      syncAllRegions();
      return;
    }
    buildsByChangeId.set(changeId, outcome.result);
    await Promise.all([loadChanges(), loadTeam()]);
  }

  async function handleApproveAndMerge(
    changeId: string,
    requestRevision: string,
    candidateCommit: string,
    reportDigest: string,
    targetBranch: string,
  ) {
    mergeError = null;
    const outcome = await runTracked("merge:" + changeId, "approve_and_merge", {
      change_id: changeId,
      request_revision: requestRevision,
      candidate_commit: candidateCommit,
      report_digest: reportDigest,
      target_branch: targetBranch,
    });
    if (!outcome.ok) {
      mergeError = outcome.message;
      bumpCardWriteSeq(changeId);
      // Reload card & build in case approval succeeded before Git merge was refused.
      await Promise.all([
        fetchChangeCard(changeId, false),
        loadBuildAndVerifications(changeId),
        loadChanges(),
      ]);
      return;
    }
    bumpCardWriteSeq(changeId);
    await Promise.all([
      fetchChangeCard(changeId, false),
      loadBuildAndVerifications(changeId),
      loadChanges(),
      loadTeam(),
    ]);
  }

  async function handleRetryMerge(
    changeId: string,
    requestRevision: string,
    candidateCommit: string,
    reportDigest: string,
    targetBranch: string,
  ) {
    mergeError = null;
    const outcome = await runTracked("merge:" + changeId, "merge_change", {
      change_id: changeId,
      request_revision: requestRevision,
      candidate_commit: candidateCommit,
      report_digest: reportDigest,
      target_branch: targetBranch,
    });
    if (!outcome.ok) {
      mergeError = outcome.message;
      bumpCardWriteSeq(changeId);
      await Promise.all([
        fetchChangeCard(changeId, false),
        loadBuildAndVerifications(changeId),
        loadChanges(),
      ]);
      return;
    }
    bumpCardWriteSeq(changeId);
    await Promise.all([
      fetchChangeCard(changeId, false),
      loadBuildAndVerifications(changeId),
      loadChanges(),
      loadTeam(),
    ]);
  }

  // Primary action arbitration: guarantees at most ONE variant="primary" button.
  function resolvePrimaryAction(): { key: PrimaryActionKey; boardChangeId: string | null } {
    if (sessionState !== "active") {
      return { key: null, boardChangeId: null };
    }
    const narrow = isNarrowViewport();
    if (!narrow && railMaximized) {
      return { key: "rail_send", boardChangeId: null };
    }
    if (narrow && mobileSurface === "architect") {
      return { key: "rail_send", boardChangeId: null };
    }
    if (narrow && mobileSurface === "agents") {
      return { key: null, boardChangeId: null };
    }

    if (activeView === "new") {
      return { key: "new_submit", boardChangeId: null };
    }
    if (activeView === "board") {
      if (changeList === null || changeList.changes.length === 0) {
        return { key: "welcome_submit", boardChangeId: null };
      }
      if (changeList.open_build !== undefined) {
        const openLoaded = buildsByChangeId.get(changeList.open_build.change_id);
        const openItem = changeList.changes.find(
          (c) => c.change_id === changeList!.open_build!.change_id
        );
        if (
          openLoaded !== undefined
            ? openLoaded.build.state === "started" &&
              openLoaded.build.taking.state === "passed"
            : openItem?.latest_verification?.state === "passed" &&
              openItem.latest_verification.inputs_current
        ) {
          return { key: "board_card", boardChangeId: changeList.open_build.change_id };
        }
      }
      const needsAgree = changeList.changes.find((c) => c.status === "needs_confirmation");
      if (needsAgree !== undefined) {
        return { key: "board_card", boardChangeId: needsAgree.change_id };
      }
      return { key: "board_card", boardChangeId: "__new__" };
    }

    // activeView === "change"
    const ed = activeChangeId !== null ? editorsByChangeId.get(activeChangeId) : undefined;
    if (ed === undefined) {
      return { key: null, boardChangeId: null };
    }
    const card = ed.card;
    if (card.proposed_revision !== undefined) {
      if (!ed.viewingProposal) {
        return { key: null, boardChangeId: null };
      }
      const propErrors = questionErrorsByScope.get(questionScopeKey(card.change_id, true));
      const propNeedsProcessing = (card.proposed_revision.ambiguities ?? []).some((q) => {
        const v = ed.proposalAnswers[q.id] ?? "";
        return v.trim() !== "" && answerNeedsProcessing(q, v);
      });
      if (
        computeUpdatingQuestionIds(card.change_id, true).size > 0 ||
        hasPendingQuestionSync(card.change_id, true) ||
        hasUnresolvedQuestionChoice(ed.preservedDraft) ||
        (propErrors !== undefined && propErrors.size > 0) ||
        propNeedsProcessing ||
        computeUnappliedCustomCount(
          card.proposed_revision.ambiguities,
          ed.proposalAnswers,
          ed.proposalCustomAnswerInputs
        ) > 0 ||
        computeOpenQuestionCount(card.proposed_revision.ambiguities, ed.proposalAnswers) > 0 ||
        !areExamplesComplete(ed.proposalExamples)
      ) {
        return { key: null, boardChangeId: null };
      }
      return { key: "adopt_proposal", boardChangeId: null };
    }
    const dirty = isDraftDirty(card, ed.draftAnswers, ed.draftExamples, ed.customAnswerInputs);
    if (card.status === "needs_confirmation" || dirty) {
      const cardErrors = questionErrorsByScope.get(questionScopeKey(card.change_id, false));
      const cardNeedsProcessing = (card.ambiguities ?? []).some((q) => {
        const v = ed.draftAnswers[q.id] ?? "";
        return v.trim() !== "" && answerNeedsProcessing(q, v);
      });
      if (
        computeUpdatingQuestionIds(card.change_id, false).size > 0 ||
        hasPendingQuestionSync(card.change_id, false) ||
        hasUnresolvedQuestionChoice(ed.preservedDraft) ||
        (cardErrors !== undefined && cardErrors.size > 0) ||
        cardNeedsProcessing ||
        computeUnappliedCustomCount(card.ambiguities, ed.draftAnswers, ed.customAnswerInputs) >
          0 ||
        computeOpenQuestionCount(card.ambiguities, ed.draftAnswers) > 0 ||
        !areExamplesComplete(ed.draftExamples)
      ) {
        return { key: null, boardChangeId: null };
      }
      return { key: "agree", boardChangeId: null };
    }

    if (resolveConfirmedMode(ed) === "building") {
      const changeBuild = buildsByChangeId.get(card.change_id) ?? null;
      const started = changeBuild?.build.state === "started" ? changeBuild.build : null;
      if (started?.taking.state === "passed") {
        const passedRunId = started.taking.run_id;
        if (
          !isApprovalObservationCurrent(card.change_id) ||
          isReviewStale(passedRunId) ||
          isBusy("review:" + passedRunId) ||
          reviewErrorsByRunId.has(passedRunId)
        ) {
          return { key: null, boardChangeId: null };
        }
        const eligibleRev = reviewsByRunId.get(passedRunId);
        const ownerState = eligibleRev?.review.approval.state;
        if (ownerState === "recorded") {
          return { key: "retry_merge", boardChangeId: null };
        }
        if (ownerState === "available") {
          return { key: "approve_and_merge", boardChangeId: null };
        }
        return { key: null, boardChangeId: null };
      }
      if (started === null || started.taking.state === "dropped") {
        if (changeBuild?.drafted_before_drop) {
          return { key: "ask_refresh_drop", boardChangeId: null };
        }
        const inQueue =
          changeList?.build_queue.some((q) => q.change_id === card.change_id) ?? false;
        if (inQueue && changeList?.build_paused) {
          return { key: "resume_builds", boardChangeId: null };
        }
        if (!inQueue) {
          return { key: "queue_build", boardChangeId: null };
        }
      }
    }
    const curDraft = readComposerDraft();
    if (curDraft.text.trim() !== "" || curDraft.attachments.length > 0) {
      return { key: "rail_send", boardChangeId: null };
    }
    return { key: null, boardChangeId: null };
  }

  // Render synchronization across the static HTML slots
  function syncAllRegions() {
    if (syncingRegions) {
      syncAgain = true;
      return;
    }
    syncingRegions = true;
    try {
      do {
        syncAgain = false;
        renderRegionsOnce();
      } while (syncAgain);
    } finally {
      syncingRegions = false;
    }
  }

  function renderRegionsOnce() {
    rootEl.dataset.mobileSurface = mobileSurface;
    const isActive = sessionState === "active" || sessionState === "ended";
    const sessionDisabled = sessionState !== "active";

    const narrow = isNarrowViewport();
    if (terminalRole !== "guide") {
      const currentRoleState = teamSnapshot?.roles.find((r) => r.role === terminalRole);
      const currentChip = describeRoleChip(
        currentRoleState,
        terminalRole,
        changeList?.changes ?? []
      );
      if (!isStudioRoleRelevant(currentChip, changeList?.open_build !== undefined)) {
        terminalRole = "guide";
      }
    }
    const showTerminal = isActive && (narrow ? mobileSurface === "agents" : terminalOpen);

    navEl.hidden = !isActive;
    columnsEl.dataset.rail = isActive
      ? !narrow && railMaximized
        ? "maximized"
        : "open"
      : "hidden";
    if (railCustomWidth !== null && !railMaximized && !narrow && isActive) {
      columnsEl.style.setProperty("--highbay-rail-user-w", `${railCustomWidth}px`);
    } else {
      columnsEl.style.removeProperty("--highbay-rail-user-w");
    }
    conversationRegionEl.hidden = !isActive;
    terminalRegionEl.hidden = !showTerminal;

    const { key: primaryKey, boardChangeId } = resolvePrimaryAction();

    const visibleMessages = (teamConversation?.messages ?? []).filter(isUserVisibleTeamMessage);
    const unreadCount =
      teamConversation !== null
        ? Math.max(0, visibleMessages.length - seenMessageCount)
        : 0;

    const openQuestionCounts: Record<string, number> = {};
    for (const [id, ed] of editorsByChangeId.entries()) {
      const useProp = ed.viewingProposal && ed.card.proposed_revision !== undefined;
      openQuestionCounts[id] = useProp
        ? computeOpenQuestionCount(ed.card.proposed_revision!.ambiguities, ed.proposalAnswers)
        : computeOpenQuestionCount(ed.card.ambiguities, ed.draftAnswers);
    }

    flushSync(() => {
      // 1. Header region
      if (isActive) {
        navRoot.render(
          <WorkspaceHeader
            projectName={projectName}
            serverVersion={serverVersion}
            activeView={activeView}
            activeChangeId={activeChangeId}
            mobileSurface={mobileSurface}
            unreadChatCount={unreadCount}
            changeList={changeList}
            buildsByChangeId={buildsByChangeId}
            teamSnapshot={teamSnapshot}
            openTerminalRole={terminalOpen ? terminalRole : null}
            terminalOpen={terminalOpen}
            pauseBusy={isBusy("set_build_paused")}
            disabled={sessionDisabled}
            agentSettingsOpen={agentSettingsOpen}
            agentOptions={agentOptions}
            agentOptionsLoading={isBusy("agent_options")}
            agentOptionsAttempted={agentOptionsAttempted}
            agentOptionsError={agentOptionsError}
            guideChoice={guideChoice}
            workerChoices={workerChoices}
            restartingRole={
              ROLE_ORDER.find((r) => isBusy("restart:" + r)) ?? null
            }
            startingWorkers={isBusy("start_workers")}
            dismissingNotice={isBusy("dismiss_notice")}
            teamActionError={teamActionError}
            supportOpen={supportOpen}
            traces={traces}
            tracesLoading={isBusy("traces")}
            tracesError={tracesError}
            onOpenBoard={() => openBoard("push")}
            onOpenChange={(id) => openChange(id, "push")}
            onOpenNewChange={() => openNewChange("push")}
            onSelectMobileSurface={(next) => {
              mobileSurface = next;
              if (next === "architect" && teamConversation !== null) {
                seenMessageCount = visibleMessages.length;
              }
              if (next === "agents") {
                terminalOpen = true;
              }
              syncHistoryState("replace");
              syncAllRegions();
            }}
            onToggleRoleTerminal={(role, invoker) => toggleRoleTerminal(role, invoker)}
            onToggleBuildPaused={() => void handleToggleBuildPaused()}
            onOpenAgentSettings={() => {
              agentSettingsOpen = true;
              teamActionError = null;
              syncAllRegions();
            }}
            onCloseAgentSettings={() => {
              agentSettingsOpen = false;
              syncAllRegions();
            }}
            onLoadAgentOptions={handleLoadAgentOptions}
            onRefreshAgentOptions={handleRefreshAgentOptions}
            onDismissSingleFamilyNotice={() => {
              void (async () => {
                teamActionError = null;
                const out = await runTracked("dismiss_notice", "dismiss_team_notice", {
                  notice: "single_agent_family",
                });
                if (!out.ok) {
                  teamActionError = out.message;
                  syncAllRegions();
                  return;
                }
                await loadTeam();
              })();
            }}
            onGuideChoiceChange={(choice) => {
              guideChoiceEdited = true;
              guideChoice = choice;
              syncAllRegions();
            }}
            onWorkerChoiceChange={(role, choice) => {
              editedWorkerRoles.add(role);
              workerChoices = { ...workerChoices, [role]: choice };
              syncAllRegions();
            }}
            onRestartRoleWithChoice={(role, choice) => {
              void (async () => {
                teamActionError = null;
                const outcome = await runTracked("restart:" + role, "restart_team_role", {
                  role,
                  ...(choice !== undefined ? { choice } : {}),
                });
                if (!outcome.ok) {
                  teamActionError = outcome.message;
                  syncAllRegions();
                  return;
                }
                terminalRestartSeq[role]++;
                await loadTeam();
              })();
            }}
            onStartConfiguredWorkers={() => {
              void (async () => {
                teamActionError = null;
                const choices = choicesForRoles(["builder", "test_writer"], workerChoices);
                const outcome = await runTracked("start_workers", "start_team_agents", {
                  choices,
                });
                if (!outcome.ok) {
                  teamActionError = outcome.message;
                  syncAllRegions();
                  return;
                }
                agentSettingsOpen = false;
                await loadTeam();
              })();
            }}
            onOpenSupportInfo={() => {
              supportOpen = true;
              tracesError = null;
              void (async () => {
                const out = await runTracked("traces", "list_traces", {
                  status: "all",
                  limit: 20,
                });
                if (out.ok) {
                  traces = out.result.spans;
                } else {
                  tracesError = out.message;
                }
                syncAllRegions();
              })();
              syncAllRegions();
            }}
            onCloseSupportInfo={() => {
              supportOpen = false;
              syncAllRegions();
            }}
            onRefreshTraces={() => {
              void (async () => {
                const out = await runTracked("traces", "list_traces", {
                  status: "all",
                  limit: 20,
                });
                if (out.ok) {
                  traces = out.result.spans;
                } else {
                  tracesError = out.message;
                }
                syncAllRegions();
              })();
            }}
          />
        );
      } else {
        navRoot.render(null);
      }

      // 2. Global notices region (UpdateBanner, SessionEndedNotice, Deferred Link)
      noticeRoot.render(
        <>
          {sessionState === "ended" ? (
            <SessionEndedNotice unsavedLines={allUnsavedSummaryLines()} />
          ) : null}
          {listError !== null && sessionState === "active" ? (
            <Alert id="highbay-change-list-error" variant="destructive" role="alert">
              <div className="highbay-banner-row">
                <span>{listError}</span>
                <Button variant="secondary" onClick={() => void loadChanges()}>
                  Retry
                </Button>
              </div>
            </Alert>
          ) : null}
          {pendingLinkFragment !== null ? (
            <Alert id="highbay-pending-link" variant="warning" role="status">
              <div className="highbay-banner-row">
                <span>
                  You opened a new Highbay link while unsaved edits are on this page (each link
                  expires two minutes after it was printed). Save or discard your edits first.
                </span>
                <div className="highbay-toolbar-actions">
                  {hasUnsavedPageInput() ? (
                    <Button
                      id="highbay-discard-draft"
                      variant="ghost"
                      onClick={discardAllUnsavedInput}
                    >
                      Discard edits
                    </Button>
                  ) : null}
                  <Button
                    id="highbay-open-pending-link"
                    variant="secondary"
                    disabled={hasUnsavedPageInput()}
                    onClick={() => {
                      if (pendingLinkFragment !== null) {
                        window.location.hash = pendingLinkFragment;
                        window.location.reload();
                      }
                    }}
                  >
                    Open link
                  </Button>
                </div>
              </div>
            </Alert>
          ) : null}
          <UpdateBanner
            available={updateStatus}
            progress={updateProgress}
            uiBuildChanged={uiBuildChanged}
            hasUnsavedInput={hasUnsavedPageInput()}
            disabled={sessionDisabled}
            onInstall={() => {
              if (updateStatus === null) {
                return;
              }
              const target = updateStatus.latest_version;
              updateProgress = { kind: "installing", targetVersion: target };
              syncAllRegions();
              void (async () => {
                const out = await send("apply_update", { version: target });
                if (!out.ok) {
                  updateProgress = {
                    kind: out.status === 409 ? "conflict" : "error",
                    targetVersion: target,
                    message: out.message,
                  };
                  syncAllRegions();
                  return;
                }
                await waitForUpdatedServer(out.result.version);
              })();
            }}
            onCheckRestart={(targetVersion) => {
              void waitForUpdatedServer(targetVersion);
            }}
            onReload={() => window.location.reload()}
          />
        </>
      );

      // 3. Main Workspace Stage (main#highbay-checkpoint-view)
      if (sessionState === "starting") {
        viewEl.dataset.stage = "starting";
        viewRoot.render(<p className="highbay-muted">Opening Highbay…</p>);
      } else if (sessionState === "signed-out") {
        viewEl.dataset.stage = "signed-out";
        viewRoot.render(<SignedOutView reason={signedOutReason} message={signedOutMessage} />);
      } else if (activeView === "new") {
        viewEl.dataset.stage = "new";
        viewRoot.render(
          <DraftWorkspaceView
            mode="new_change"
            projectName={projectName}
            changeList={changeList}
            storyRefresh={storyRefresh}
            teamSnapshot={teamSnapshot}
            promptText={newChangePromptText}
            sending={isBusy("send:new_change")}
            sendError={newChangeSendError}
            primarySubmit={primaryKey === "new_submit"}
            guideChoice={guideChoice}
            agentOptions={agentOptions}
            agentOptionsLoading={isBusy("agent_options")}
            agentOptionsAttempted={agentOptionsAttempted}
            agentOptionsError={agentOptionsError}
            disabled={sessionDisabled}
            onPromptChange={(val) => {
              newChangePromptText = val;
              newChangeSendError = null;
              awaitingCreatedChangeFromNew = false;
              syncAllRegions();
            }}
            onSubmitPrompt={() =>
              void handleSendToArchitect(
                newChangePromptText,
                { type: "new_change", value: { scope: "separate_card" } },
                "new_change"
              )
            }
            onCancelNewChange={
              changeList !== null && changeList.changes.length > 0
                ? () => openBoard("push")
                : undefined
            }
            onOpenAgentSettings={() => {
              agentSettingsOpen = true;
              syncAllRegions();
            }}
            onLoadAgentOptions={handleLoadAgentOptions}
            onRetryAgentOptions={handleRefreshAgentOptions}
          />
        );
      } else if (activeView === "board") {
        if (listError !== null && changeList === null) {
          viewEl.dataset.stage = "error";
          viewRoot.render(
            <Alert variant="destructive" role="alert">
              {listError}{" "}
              <Button variant="secondary" onClick={() => void loadChanges()}>
                Retry
              </Button>
            </Alert>
          );
        } else if (changeList === null) {
          viewEl.dataset.stage = "loading";
          viewRoot.render(<p className="highbay-muted">Loading project…</p>);
        } else if (changeList.changes.length === 0) {
          viewEl.dataset.stage = "welcome";
          viewRoot.render(
            <DraftWorkspaceView
              mode="welcome"
              projectName={projectName}
              changeList={changeList}
              storyRefresh={storyRefresh}
              teamSnapshot={teamSnapshot}
              promptText={welcomePromptText}
              sending={isBusy("send:welcome")}
              sendError={welcomeSendError}
              primarySubmit={primaryKey === "welcome_submit"}
              guideChoice={guideChoice}
              agentOptions={agentOptions}
              agentOptionsLoading={isBusy("agent_options")}
              agentOptionsAttempted={agentOptionsAttempted}
              agentOptionsError={agentOptionsError}
              disabled={sessionDisabled}
              onPromptChange={(val) => {
                welcomePromptText = val;
                welcomeSendError = null;
                syncAllRegions();
              }}
              onSubmitPrompt={() =>
                void handleSendToArchitect(welcomePromptText, null, "welcome")
              }
              onOpenAgentSettings={() => {
                agentSettingsOpen = true;
                syncAllRegions();
              }}
              onLoadAgentOptions={handleLoadAgentOptions}
              onRetryAgentOptions={handleRefreshAgentOptions}
            />
          );
        } else {
          viewEl.dataset.stage = "board";
          viewRoot.render(
            <KanbanBoard
              changeList={changeList}
              buildsByChangeId={buildsByChangeId}
              teamSnapshot={teamSnapshot}
              openQuestionCounts={openQuestionCounts}
              primaryChangeId={primaryKey === "board_card" ? boardChangeId : null}
              queueBusy={isBusy("set_build_queue")}
              pauseBusy={isBusy("set_build_paused")}
              dropBusy={isBusy("drop_build")}
              boardError={boardError}
              disabled={sessionDisabled}
              onOpenChange={(id) => openChange(id, "push")}
              onOpenNewChange={() => openNewChange("push")}
              onSetBuildQueue={(ids) => void handleSetBuildQueue(ids)}
              onToggleBuildPaused={() => void handleToggleBuildPaused()}
              onDropOpenBuild={(id, startedAt) => void handleDropBuild(id, startedAt)}
              onOpenRoleTerminal={(role, invoker) => openRoleTerminal(role, invoker)}
              onQuoteToArchitect={(text, ctx) => quoteToArchitect(text, ctx)}
            />
          );
        }
      } else {
        // Continuous Change Workspace (activeView === "change")
        viewEl.dataset.stage = "change";
        const ed = activeChangeId !== null ? editorsByChangeId.get(activeChangeId) : undefined;
        const loadErr = activeChangeId !== null ? cardLoadErrors.get(activeChangeId) : undefined;
        if (ed === undefined) {
          viewRoot.render(
            loadErr !== undefined ? (
              <Alert id="highbay-change-open-error" variant="destructive" role="alert">
                {loadErr}{" "}
                {activeChangeId !== null ? (
                  <Button
                    id="highbay-retry-card-read"
                    variant="secondary"
                    disabled={activeChangeId !== null && isBusy("card:" + activeChangeId)}
                    onClick={() => void fetchChangeCard(activeChangeId!, false)}
                  >
                    Retry
                  </Button>
                ) : null}
              </Alert>
            ) : (
              <p className="highbay-muted">Loading change…</p>
            )
          );
        } else {
          const card = ed.card;
          const activeRev =
            ed.viewingProposal && card.proposed_revision !== undefined
              ? card.proposed_revision.request_revision
              : card.request_revision;
          const archKey = card.change_id + ":" + activeRev;
          const arch = architecturesByKey.get(archKey) ?? null;
          const archErr = architectureErrorsByKey.get(archKey) ?? null;
          const agreedArch =
            architecturesByKey.get(card.change_id + ":" + card.request_revision) ?? null;
          const changeBuild = buildsByChangeId.get(card.change_id) ?? null;
          const startedBuild =
            changeBuild?.build.state === "started" ? changeBuild.build : null;
          const runs = verificationsByChangeId.get(card.change_id) ?? [];
          const chosenRunId =
            selectedRunByChangeId.get(card.change_id) ?? runs[0]?.run_id ?? null;
          const latestCompleted =
            runs[0]?.state.type === "completed" ? runs[0].state.value.report : null;
          const reviewLoadingRunIds = new Set<string>();
          const staleReviewRunIds = new Set<string>();
          for (const run of runs) {
            if (isBusy("review:" + run.run_id) || pendingReviewRefreshRuns.has(run.run_id)) {
              reviewLoadingRunIds.add(run.run_id);
            }
            if (isReviewStale(run.run_id)) {
              staleReviewRunIds.add(run.run_id);
            }
          }
          if (startedBuild?.taking.state === "passed") {
            const passedRunId = startedBuild.taking.run_id;
            if (isBusy("review:" + passedRunId) || pendingReviewRefreshRuns.has(passedRunId)) {
              reviewLoadingRunIds.add(passedRunId);
            }
            if (isReviewStale(passedRunId)) {
              staleReviewRunIds.add(passedRunId);
            }
          }

          const onProposalScope = ed.viewingProposal && card.proposed_revision !== undefined;
          const activeQuestionScope = questionScopeKey(card.change_id, onProposalScope);
          const updatingQuestionIds = computeUpdatingQuestionIds(card.change_id, onProposalScope);
          const questionErrorsById =
            questionErrorsByScope.get(activeQuestionScope) ?? new Map<string, string>();

          viewRoot.render(
            <div
              key={card.change_id}
              className="highbay-change-workspace"
              data-change-id={card.change_id}
            >
              {loadErr !== undefined ? (
                <Alert id="highbay-change-open-error" variant="destructive" role="alert">
                  <div className="highbay-banner-row">
                    <span>{loadErr}</span>
                    <Button
                      id="highbay-retry-card-read"
                      variant="secondary"
                      disabled={sessionDisabled || isBusy("card:" + card.change_id)}
                      onClick={() => void fetchChangeCard(card.change_id, false)}
                    >
                      Retry
                    </Button>
                  </div>
                </Alert>
              ) : null}
              <PlanSections
                card={card}
                priorCard={ed.priorCard}
                viewingProposal={ed.viewingProposal}
                draftAnswers={ed.draftAnswers}
                draftExamples={ed.draftExamples}
                customAnswerInputs={ed.customAnswerInputs}
                proposalAnswers={ed.proposalAnswers}
                proposalExamples={ed.proposalExamples}
                proposalCustomAnswerInputs={ed.proposalCustomAnswerInputs}
                updatingQuestionIds={updatingQuestionIds}
                questionSyncPending={hasPendingQuestionSync(card.change_id, onProposalScope)}
                questionErrorsById={questionErrorsById}
                proposalDirty={isProposalDraftDirty(ed)}
                preservedDraft={ed.preservedDraft}
                architecture={arch}
                architectureLoading={isBusy("arch:" + archKey)}
                architectureError={archErr}
                latestReport={latestCompleted}
                requiredTests={startedBuild?.required_tests ?? []}
                coverageStatements={startedBuild?.coverage_statements ?? []}
                changeList={changeList}
                buildsByChangeId={buildsByChangeId}
                primaryAction={
                  primaryKey === "agree" || primaryKey === "adopt_proposal" ? primaryKey : null
                }
                confirmBusy={isBusy("confirm:" + card.change_id)}
                declineBusy={isBusy("decline:" + card.change_id)}
                confirmError={ed.confirmError}
                disabled={sessionDisabled}
                onSetViewingProposal={(next) => {
                  const latest = editorsByChangeId.get(card.change_id);
                  if (latest !== undefined) {
                    editorsByChangeId.set(card.change_id, {
                      ...latest,
                      viewingProposal: next,
                    });
                    const nextRev =
                      next && latest.card.proposed_revision !== undefined
                        ? latest.card.proposed_revision.request_revision
                        : latest.card.request_revision;
                    const archDisclosure = document.getElementById(
                      "highbay-architecture-disclosure"
                    );
                    if (
                      archDisclosure instanceof HTMLDetailsElement &&
                      archDisclosure.open &&
                      !architecturesByKey.has(card.change_id + ":" + nextRev)
                    ) {
                      void loadArchitecture(card.change_id, nextRev);
                    }
                    syncAllRegions();
                  }
                }}
                onSelectAnswer={(qId, option, immediate) => {
                  selectQuestionAnswer(card.change_id, false, qId, option, immediate ?? false);
                }}
                onChangeCustomInput={(qId, value) => {
                  updateCustomAnswerInput(card.change_id, false, qId, value);
                }}
                onRetryQuestionAnswer={(qId) => {
                  retryQuestionAnswer(card.change_id, onProposalScope, qId);
                }}
                onChangeExamples={(nextExamples) => {
                  const latest = editorsByChangeId.get(card.change_id);
                  if (latest !== undefined) {
                    editorsByChangeId.set(card.change_id, {
                      ...latest,
                      draftExamples: nextExamples,
                      confirmError: null,
                    });
                    syncAllRegions();
                  }
                }}
                onSelectProposalAnswer={(qId, option, immediate) => {
                  selectQuestionAnswer(card.change_id, true, qId, option, immediate ?? false);
                }}
                onChangeProposalCustomInput={(qId, value) => {
                  updateCustomAnswerInput(card.change_id, true, qId, value);
                }}
                onChangeProposalExamples={(nextExamples) => {
                  const latest = editorsByChangeId.get(card.change_id);
                  if (latest !== undefined) {
                    editorsByChangeId.set(card.change_id, {
                      ...latest,
                      proposalExamples: nextExamples,
                      confirmError: null,
                    });
                    syncAllRegions();
                  }
                }}
                onRestorePreservedItem={(itemKey) => {
                  restorePreservedItem(card.change_id, itemKey);
                }}
                onResetDraft={() => {
                  clearQuestionScope(questionScopeKey(card.change_id, false));
                  const latest = editorsByChangeId.get(card.change_id);
                  if (latest !== undefined) {
                    const isConfirmed = latest.card.status === "confirmed";
                    const targetAnswers = isConfirmed
                      ? confirmedAnswersForCard(latest.card)
                      : serverAnswersForCard(latest.card);
                    editorsByChangeId.set(card.change_id, {
                      ...latest,
                      draftAnswers: targetAnswers,
                      draftExamples: latest.card.examples.map((ex) => ({ ...ex })),
                      customAnswerInputs: {},
                      confirmError: null,
                    });
                    if (isConfirmed) {
                      const srvNow = serverAnswersForCard(latest.card);
                      let needRevertSync = false;
                      for (const q of latest.card.ambiguities ?? []) {
                        const confVal = targetAnswers[q.id] ?? "";
                        const srvVal = srvNow[q.id] ?? "";
                        if (confVal !== "" && srvVal !== confVal) {
                          selectQuestionAnswer(card.change_id, false, q.id, confVal, false);
                          needRevertSync = true;
                        }
                      }
                      if (needRevertSync) {
                        void flushQuestionSync(card.change_id, false);
                        return;
                      }
                    }
                    syncAllRegions();
                  }
                }}
                onResetProposalDraft={() => {
                  clearQuestionScope(questionScopeKey(card.change_id, true));
                  const latest = editorsByChangeId.get(card.change_id);
                  if (latest !== undefined) {
                    editorsByChangeId.set(card.change_id, {
                      ...latest,
                      proposalAnswers: serverAnswersForProposal(latest.card.proposed_revision),
                      proposalExamples:
                        latest.card.proposed_revision !== undefined
                          ? latest.card.proposed_revision.examples.map((ex) => ({ ...ex }))
                          : [],
                      proposalCustomAnswerInputs: {},
                      confirmError: null,
                    });
                    syncAllRegions();
                  }
                }}
                onDismissPreservedDraft={() => {
                  const latest = editorsByChangeId.get(card.change_id);
                  if (latest !== undefined) {
                    editorsByChangeId.set(card.change_id, {
                      ...latest,
                      preservedDraft: null,
                    });
                    syncAllRegions();
                  }
                }}
                onDismissDiffHighlights={() => {
                  const latest = editorsByChangeId.get(card.change_id);
                  if (latest !== undefined) {
                    editorsByChangeId.set(card.change_id, {
                      ...latest,
                      priorCard: null,
                    });
                    syncAllRegions();
                  }
                }}
                onConfirmIntent={(targetRev, answers, examples) =>
                  void handleConfirmIntent(card.change_id, targetRev, answers, examples)
                }
                onDeclineProposal={(proposalRev) =>
                  void handleDeclineProposal(card.change_id, proposalRev)
                }
                onQuoteToArchitect={(text, ctx) => quoteToArchitect(text, ctx)}
                onLoadArchitecture={(rev) => void loadArchitecture(card.change_id, rev)}
                confirmedMode={resolveConfirmedMode(ed)}
                onSelectConfirmedMode={(mode) => {
                  confirmedModeByChangeId.set(card.change_id, mode);
                  syncAllRegions();
                }}
                openArchitectureSeq={openArchitectureSeq}
              >
                <ResultsMergeSection
                card={card}
                changeList={changeList}
                changeBuild={changeBuild}
                testFindings={findingsByChangeId.get(card.change_id) ?? null}
                findingsLoading={isBusy("findings:" + card.change_id)}
                verifications={runs}
                selectedRunId={chosenRunId}
                reviewsByRunId={reviewsByRunId}
                reviewLoadingRunIds={reviewLoadingRunIds}
                staleReviewRunIds={staleReviewRunIds}
                reviewErrorsByRunId={reviewErrorsByRunId}
                architecture={agreedArch ?? arch}
                liveTarget={liveTarget}
                modelConnection={modelConnection}
                teamSnapshot={teamSnapshot}
                teamConversation={teamConversation}
                primaryAction={
                  primaryKey === "approve_and_merge" ||
                  primaryKey === "retry_merge" ||
                  primaryKey === "queue_build" ||
                  primaryKey === "resume_builds" ||
                  primaryKey === "ask_refresh_drop"
                    ? primaryKey
                    : null
                }
                queueBusy={
                  isBusy("set_build_queue") ||
                  isBusy("start_build:" + card.change_id) ||
                  isBusy("start_workers")
                }
                pauseBusy={isBusy("set_build_paused")}
                dropBusy={isBusy("drop_build")}
                rebuildBusy={isBusy("rebuild:" + card.change_id)}
                mergeBusy={isBusy("merge:" + card.change_id)}
                liveTargetBusy={isBusy("stop_live")}
                modelBusy={isBusy("configure_model")}
                buildError={
                  buildActionErrorsByChangeId.get(card.change_id) ??
                  buildReadErrorsByChangeId.get(card.change_id) ??
                  null
                }
                mergeError={mergeError}
                liveTargetError={liveTargetError}
                approvalObservationCurrent={isApprovalObservationCurrent(card.change_id)}
                connectionOutage={waitOutage}
                pendingApprovalRead={
                  isBusy("list_changes") ||
                  isBusy("card:" + card.change_id) ||
                  isBusy("build:" + card.change_id)
                }
                disabled={sessionDisabled}
                onDismissBuildError={
                  buildActionErrorsByChangeId.has(card.change_id)
                    ? () => {
                        buildActionErrorsByChangeId.delete(card.change_id);
                        syncAllRegions();
                      }
                    : undefined
                }
                onSetBuildQueue={(ids) => void handleSetBuildQueue(ids)}
                onToggleBuildPaused={() => void handleToggleBuildPaused()}
                onStartBuildNow={() => {
                  void (async () => {
                    buildActionErrorsByChangeId.delete(card.change_id);
                    const choices = choicesForRoles(["builder", "test_writer"], workerChoices);
                    const out = await runTracked("start_build:" + card.change_id, "start_build", {
                      change_id: card.change_id,
                      request_revision: card.request_revision,
                      ...(Object.keys(choices).length > 0 ? { choices } : {}),
                    });
                    if (!out.ok) {
                      buildActionErrorsByChangeId.set(card.change_id, out.message);
                      syncAllRegions();
                      return;
                    }
                    await Promise.all([
                      loadChanges(),
                      loadBuildAndVerifications(card.change_id),
                      loadTeam(),
                    ]);
                  })();
                }}
                onRetryBuildSetup={(startedAt) => {
                  void (async () => {
                    buildActionErrorsByChangeId.delete(card.change_id);
                    const choices = choicesForRoles(["builder", "test_writer"], workerChoices);
                    const out = await runTracked("start_build:" + card.change_id, "start_build", {
                      change_id: card.change_id,
                      request_revision: card.request_revision,
                      replaces: { change_id: card.change_id, started_at: startedAt },
                      ...(Object.keys(choices).length > 0 ? { choices } : {}),
                    });
                    if (!out.ok) {
                      buildActionErrorsByChangeId.set(card.change_id, out.message);
                      syncAllRegions();
                      return;
                    }
                    await Promise.all([
                      loadChanges(),
                      loadBuildAndVerifications(card.change_id),
                      loadTeam(),
                    ]);
                  })();
                }}
                onRebuild={(startedAt) => {
                  void (async () => {
                    buildActionErrorsByChangeId.delete(card.change_id);
                    const choices = choicesForRoles(["builder", "test_writer"], workerChoices);
                    const out = await runTracked("rebuild:" + card.change_id, "start_build", {
                      change_id: card.change_id,
                      request_revision: card.request_revision,
                      replaces: { change_id: card.change_id, started_at: startedAt },
                      ...(Object.keys(choices).length > 0 ? { choices } : {}),
                    });
                    if (!out.ok) {
                      buildActionErrorsByChangeId.set(card.change_id, out.message);
                      syncAllRegions();
                      await Promise.all([
                        loadChanges(),
                        loadBuildAndVerifications(card.change_id),
                      ]);
                      return;
                    }
                    await Promise.all([
                      loadChanges(),
                      loadBuildAndVerifications(card.change_id),
                      loadTeam(),
                    ]);
                  })();
                }}
                onStartIdleWorkers={() => {
                  void (async () => {
                    buildActionErrorsByChangeId.delete(card.change_id);
                    if (agentOptions === null) {
                      await loadAgentOptions(false);
                    }
                    const choices = choicesForRoles(["builder", "test_writer"], workerChoices);
                    const out = await runTracked("start_workers", "start_team_agents", {
                      ...(Object.keys(choices).length > 0 ? { choices } : {}),
                    });
                    if (!out.ok) {
                      buildActionErrorsByChangeId.set(card.change_id, out.message);
                      syncAllRegions();
                      return;
                    }
                    await loadTeam();
                  })();
                }}
                onOpenAgentSettings={() => {
                  agentSettingsOpen = true;
                  teamActionError = null;
                  syncAllRegions();
                }}
                onRefreshBuild={() => void loadBuildAndVerifications(card.change_id)}
                onRefreshRunReview={(runId) => void loadRunReview(runId)}
                onDropBuild={(startedAt) => void handleDropBuild(card.change_id, startedAt)}
                onLoadTestFindings={() => {
                  void (async () => {
                    const out = await runTracked("findings:" + card.change_id, "get_test_findings", {
                      change_id: card.change_id,
                    });
                    if (out.ok) {
                      findingsByChangeId.set(card.change_id, out.result);
                      syncAllRegions();
                    }
                  })();
                }}
                onSelectRunId={(runId) => {
                  selectedRunByChangeId.set(card.change_id, runId);
                  void loadRunReview(runId);
                  syncAllRegions();
                }}
                onApproveAndMerge={(candidateCommit, reportDigest, targetBranch) =>
                  void handleApproveAndMerge(
                    card.change_id,
                    card.request_revision,
                    candidateCommit,
                    reportDigest,
                    targetBranch
                  )
                }
                onRetryMerge={(candidateCommit, reportDigest, targetBranch) =>
                  void handleRetryMerge(
                    card.change_id,
                    card.request_revision,
                    candidateCommit,
                    reportDigest,
                    targetBranch
                  )
                }
                onStopLiveTarget={() => {
                  void (async () => {
                    liveTargetError = null;
                    const out = await runTracked("stop_live", "stop_live_target", {});
                    if (!out.ok) {
                      liveTargetError = out.message;
                      syncAllRegions();
                      return;
                    }
                    await loadLiveAndModel();
                  })();
                }}
                onConfigureModel={(payload: ConfigureModelPayload) => {
                  void (async () => {
                    liveTargetError = null;
                    const out = await runTracked("configure_model", "configure_model", payload);
                    if (!out.ok) {
                      liveTargetError = out.message;
                      syncAllRegions();
                      return;
                    }
                    await loadLiveAndModel();
                  })();
                }}
                onOpenRoleTerminal={(role, invoker) => openRoleTerminal(role, invoker)}
                onMessageRole={(role) => focusComposerForRole(role)}
                onOpenPlanTab={(openArch) => {
                  confirmedModeByChangeId.set(card.change_id, "plan");
                  if (openArch) {
                    openArchitectureSeq += 1;
                  }
                  syncAllRegions();
                }}
                onQuoteToArchitect={(text, ctx) => quoteToArchitect(text, ctx)}
              />
              </PlanSections>
            </div>
          );
        }
      }

      // 4. Docked Agent Terminal (section#highbay-terminal-region)
      if (showTerminal) {
        terminalRoot.render(
          <TerminalDrawer
            open={true}
            activeRole={terminalRole}
            autoFocus={terminalAutoFocused}
            size={terminalSize}
            customHeight={terminalCustomHeight}
            hasOpenBuild={changeList?.open_build !== undefined}
            teamSnapshot={teamSnapshot}
            changes={changeList?.changes ?? []}
            disabled={sessionDisabled}
            restartingRole={ROLE_ORDER.find((r) => isBusy("restart:" + r)) ?? null}
            restartSeqByRole={terminalRestartSeq}
            actionError={terminalActionError}
            onSelectRole={(role) => {
              terminalRole = role;
              terminalAutoFocused = true;
              terminalActionError = null;
              syncAllRegions();
            }}
            onConsumeAutoFocus={() => {
              terminalAutoFocused = false;
            }}
            onCreateTicket={async (
              role: StudioRole,
              signal: AbortSignal,
            ): Promise<TerminalTicketOutcome> => {
              const out = await send("create_terminal_ticket", { role }, signal);
              if (!out.ok) {
                return { ok: false, message: out.message };
              }
              return { ok: true, ticket: out.result.ticket };
            }}
            onChangeSize={(next) => {
              terminalSize = next;
              syncAllRegions();
            }}
            onChangeCustomHeight={(next) => {
              terminalCustomHeight = next;
              syncAllRegions();
            }}
            onRestart={(role) => {
              void (async () => {
                terminalActionError = null;
                const choice = role === "guide" ? guideChoice : workerChoices[role];
                const out = await runTracked("restart:" + role, "restart_team_role", {
                  role,
                  ...(choice !== undefined ? { choice } : {}),
                });
                if (!out.ok) {
                  terminalActionError = out.message;
                  syncAllRegions();
                  return;
                }
                terminalRestartSeq[role]++;
                await loadTeam();
              })();
            }}
            onClose={() => {
              closeTerminalDrawer(true);
            }}
          />
        );
      } else {
        terminalRoot.render(null);
      }

      // 5. Full-Height Architect Conversation Rail (aside#highbay-conversation-rail)
      if (isActive) {
        const scope = currentComposerScope();
        const draft = readComposerDraft();
        const ctxTarget = composerContextTarget(draft.context);
        const latestRev =
          ctxTarget !== null ? latestKnownCardRevision(ctxTarget.changeId) : null;
        const staleHold =
          ctxTarget !== null &&
          latestRev !== null &&
          ctxTarget.requestRevision !== latestRev;
        const staleContextBanner =
          staleHold && latestRev !== null ? (
            <Alert id="highbay-composer-stale-context" variant="warning" role="status">
              <div className="highbay-banner-row">
                <span>The Architect updated this plan after you attached this context.</span>
                <div className="highbay-toolbar-actions">
                  <Button
                    id="highbay-composer-update-context"
                    variant="secondary"
                    disabled={sessionDisabled}
                    onClick={() => {
                      const cur = readComposerDraft().context;
                      if (cur?.type === "refine_change") {
                        updateComposerDraft({
                          context: {
                            type: "refine_change",
                            value: {
                              ...cur.value,
                              request_revision: latestRev,
                            },
                          },
                        });
                      } else if (cur?.type === "revise_answers") {
                        updateComposerDraft({
                          context: {
                            type: "revise_answers",
                            value: {
                              ...cur.value,
                              request_revision: latestRev,
                            },
                          },
                        });
                      }
                    }}
                  >
                    Use latest plan
                  </Button>
                  <Button
                    variant="ghost"
                    disabled={sessionDisabled}
                    onClick={() => updateComposerDraft({ context: null, seededText: undefined })}
                  >
                    Remove context
                  </Button>
                </div>
              </div>
            </Alert>
          ) : null;

        const guideState = teamSnapshot?.roles.find((r) => r.role === "guide");
        const architectWorking =
          guideState?.state === "starting" || guideState?.state === "working";
        const compactWelcomeIdle =
          !narrow &&
          activeView === "board" &&
          changeList !== null &&
          changeList.changes.length === 0 &&
          visibleMessages.length === 0 &&
          !architectWorking &&
          draft.text.trim() === "" &&
          draft.context === null &&
          draft.attachments.length === 0;

        const activeRailEditor =
          activeView === "change" && activeChangeId !== null
            ? editorsByChangeId.get(activeChangeId)
            : undefined;
        const activeRailCard = activeRailEditor?.card ?? null;
        const activeRailRev =
          activeRailEditor !== undefined
            ? activeRailEditor.viewingProposal &&
              activeRailEditor.card.proposed_revision !== undefined
              ? activeRailEditor.card.proposed_revision.request_revision
              : activeRailEditor.card.request_revision
            : null;
        const activeRailArch =
          activeRailCard !== null && activeRailRev !== null
            ? architecturesByKey.get(activeRailCard.change_id + ":" + activeRailRev) ?? null
            : null;

        conversationRoot.render(
          <ConversationRail
            visible={!narrow || mobileSurface === "architect"}
            compactWelcomeIdle={compactWelcomeIdle}
            maximized={!narrow && railMaximized}
            customWidth={railCustomWidth}
            primarySend={primaryKey === "rail_send"}
            staleHold={staleHold}
            staleContextBanner={staleContextBanner}
            conversation={teamConversation}
            snapshot={teamSnapshot}
            changeList={changeList}
            storyRefresh={storyRefresh}
            changes={changeList?.changes ?? []}
            activeCard={activeRailCard}
            activeArchitecture={activeRailArch}
            sessionSentPrompts={sessionSentPrompts}
            awaitingSentMessageId={awaitingSentMessageId}
            awaitingRecipient={awaitingSentRecipient}
            teamLoading={isBusy("get_team")}
            loading={isBusy("get_team_conversation")}
            sending={isBusy("send:rail:" + scope)}
            error={conversationError}
            sendError={composerSendErrorsByScope.get(scope) ?? null}
            disabled={sessionDisabled}
            draft={draft}
            guideChoice={guideChoice}
            agentOptions={agentOptions}
            agentOptionsLoading={isBusy("agent_options")}
            agentOptionsAttempted={agentOptionsAttempted}
            agentOptionsError={agentOptionsError}
            onRefresh={() => void loadConversation()}
            onDraftChange={(patch) => updateComposerDraft(patch)}
            onToggleMaximize={() => {
              railMaximized = !railMaximized;
              syncAllRegions();
            }}
            onCustomWidthChange={(width) => {
              railCustomWidth = width;
              syncAllRegions();
            }}
            onOpenRoleTerminal={(role, invoker) => openRoleTerminal(role, invoker)}
            onLoadAgentOptions={handleLoadAgentOptions}
            onRetryAgentOptions={handleRefreshAgentOptions}
            onOpenAgentSettings={() => {
              agentSettingsOpen = true;
              syncAllRegions();
            }}
            onSend={() =>
              void handleSendToArchitect(
                draft.text,
                draft.context,
                "rail",
                draft.replyTo,
                draft.attachments,
                draft.to
              )
            }
          />
        );
      } else {
        conversationRoot.render(null);
      }
    });
  }

  async function waitForUpdatedServer(targetVersion: string) {
    const normalizedTarget = targetVersion.startsWith("v") ? targetVersion : "v" + targetVersion;
    updateProgress = { kind: "restarting", targetVersion: normalizedTarget };
    syncAllRegions();
    const controller = new AbortController();
    const timer = window.setTimeout(() => controller.abort(), 30000);
    try {
      while (!controller.signal.aborted && session !== null) {
        const out = await send("get_browser_session", {}, controller.signal);
        if (out.ok) {
          const observed = out.result.version.startsWith("v")
            ? out.result.version
            : "v" + out.result.version;
          if (observed === normalizedTarget) {
            if (initialUiBuild !== null && out.result.ui_build !== initialUiBuild) {
              uiBuildChanged = true;
            }
            serverVersion = out.result.version;
            updateStatus = null;
            updateProgress = { kind: "ready", version: normalizedTarget };
            syncAllRegions();
            void loadChanges();
            return;
          }
        } else if (out.kind === "session") {
          endSession();
          return;
        }
        await new Promise<void>((resolve) => window.setTimeout(resolve, 300));
      }
      if (session !== null) {
        updateProgress = {
          kind: "restart_failed",
          targetVersion: normalizedTarget,
          message: `Highbay ${normalizedTarget} is still restarting. Check again in a moment.`,
        };
        syncAllRegions();
      }
    } finally {
      window.clearTimeout(timer);
    }
  }

  async function start() {
    const initialHistory = isHistoryStateShape(window.history.state)
      ? window.history.state
      : null;
    const link = readLinkFromFragment(window.location.hash);
    if (window.location.hash !== "") {
      window.history.replaceState(
        link !== null ? null : initialHistory,
        "",
        window.location.pathname + window.location.search
      );
    }

    if (link !== null) {
      statusEl.textContent = "Opening Highbay…";
      const out = await send("exchange_browser_link", { link });
      if (!out.ok) {
        signOut(out.status === 422 ? "link-used" : "link-failed", out.message);
        return;
      }
      session = out.result.session;
      projectName = out.result.project_name;
      serverVersion = out.result.version;
      initialUiBuild = out.result.ui_build;
      saveStoredSession(session);
    } else {
      const stored = readStoredSession();
      if (stored === null) {
        signOut("no-link", "");
        return;
      }
      session = stored;
      const out = await send("get_browser_session", {});
      if (!out.ok) {
        session = null;
        if (out.kind === "session") {
          clearStoredSession(stored);
          signOut("no-link", "");
        } else {
          signOut("link-failed", out.message);
        }
        return;
      }
      session = out.result.session;
      projectName = out.result.project_name;
      serverVersion = out.result.version;
      initialUiBuild = out.result.ui_build;
    }

    sessionState = "active";
    rootEl.dataset.session = "active";
    statusEl.textContent = "Highbay ready.";

    if (/^v?\d+\.\d+\.\d+$/.test(serverVersion)) {
      void send("get_update_status", {}).then((out) => {
        if (out.ok && out.result.update_available) {
          updateStatus = out.result;
          syncAllRegions();
        }
      });
    }

    if (initialHistory !== null) {
      userChoseInitialView = true;
      activeView = initialHistory.view;
      activeChangeId = initialHistory.changeId ?? null;
      mobileSurface = initialHistory.mobileSurface ?? "workspace";
    }

    await Promise.all([loadChanges(), loadTeam(), loadConversation()]);
    syncHistoryState("replace");
  }

  if (skipEl !== null) {
    skipEl.addEventListener("click", (event) => {
      event.preventDefault();
      if (
        (isNarrowViewport() && mobileSurface === "architect") ||
        (!isNarrowViewport() && railMaximized)
      ) {
        document.getElementById("highbay-conversation-title")?.focus();
        return;
      }
      if (isNarrowViewport() && mobileSurface === "agents") {
        document.getElementById("highbay-terminal-drawer")?.focus();
        return;
      }
      viewEl.focus();
    });
  }

  if (typeof window !== "undefined" && typeof window.matchMedia === "function") {
    const narrowMql = window.matchMedia("(max-width: 1079px)");
    narrowMql.addEventListener("change", () => {
      if (!narrowMql.matches) {
        mobileSurface = "workspace";
      }
      syncAllRegions();
    });
  }

  document.addEventListener("visibilitychange", () => {
    if (document.hidden) {
      if (waitController !== null) {
        waitController.abort();
      }
      return;
    }
    if (sessionState === "active") {
      void probeSessionBuild();
      startWaiting();
    }
  });

  window.addEventListener("beforeunload", (event) => {
    if (hasUnsavedPageInput()) {
      event.preventDefault();
      event.returnValue = "";
    }
  });

  window.addEventListener("popstate", (event) => {
    if (readLinkFromFragment(window.location.hash) !== null || sessionState !== "active") {
      return;
    }
    if (isHistoryStateShape(event.state)) {
      handlingPopState = true;
      try {
        activeView = event.state.view;
        activeChangeId = event.state.changeId ?? null;
        mobileSurface = event.state.mobileSurface ?? "workspace";
        if (activeView === "change" && activeChangeId !== null) {
          void fetchChangeCard(activeChangeId, false);
        }
        syncAllRegions();
      } finally {
        handlingPopState = false;
      }
    }
  });

  window.addEventListener("hashchange", () => {
    const fragment = window.location.hash;
    if (readLinkFromFragment(fragment) === null) {
      return;
    }
    if (!hasUnsavedPageInput()) {
      window.location.reload();
      return;
    }
    window.history.replaceState(
      { view: activeView, changeId: activeChangeId ?? undefined },
      "",
      window.location.pathname + window.location.search
    );
    pendingLinkFragment = fragment;
    statusEl.textContent =
      "You opened a new Highbay link. Save or discard your edits, then choose Open link.";
    syncAllRegions();
  });

  syncAllRegions();
  void start();
}

bootstrapViewsPage();
