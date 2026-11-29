// plan-sections.tsx renders Surface 2's Change Workspace: before Agreement, one
// continuous planning document with Sticky Top Plan Bar (Scrollspy section
// navigation + integrated readiness & Agree cluster), Questions for you, How it
// will be built (C4 service diagram & guardrails), What it will do (Story
// journeys), 2-line Examples, and conditional Keeps working; once agreed, a
// dedicated Building | Agreed plan mode switcher that puts live build progress,
// remaining milestones, and worker steering immediately above the fold while
// keeping the full agreed plan and C4 diagram one click away.

import React, { useCallback, useEffect, useMemo, useRef, useState } from "react";
import {
  CP1DraftContext,
  PreservedDraft,
  answerNeedsProcessing,
  areExamplesModified,
  computeUnappliedCustomCount,
  hasUnresolvedQuestionChoice,
  isDraftDirty,
  normalizeCustomChoice,
} from "../context/cp1-draft";
import {
  Renderer,
  highbayDecisionLibrary,
  validateCompletedOpenUI,
} from "../openui/library";
import type {
  AmbiguityQuestion,
  ArchitecturePreviewResult,
  BuilderVerificationReport,
  ChangeBuild,
  ChangeCardResult,
  ChangeList,
  ExampleItem,
  ProposedRevisionItem,
  RequiredTest,
  SendTeamMessagePayload,
  StoryFlowItem,
  StorySummaryItem,
  TestCoverageStatement,
  VerificationScenario,
} from "../types";
import { C4GraphSVG } from "./c4-graph";
import {
  QuestionCustomAnswerRow,
  QuestionExplanation,
  QuestionMoreInfoButton,
  QuestionStatusIndicator,
} from "./question-controls";
import {
  KANBAN_COLUMN_TITLES,
  changeShortTitle,
  classifyKanbanColumn,
  summaryRemainder,
} from "./role-labels";
import { Alert, Badge, Button, ChoiceGroup } from "./shadcn";

type ComposerContext = NonNullable<SendTeamMessagePayload["context"]>;

// PlanSectionsProps supplies the active Change Card, draft state, question
// processing status, architecture preview, verification overlays, and actions.
export interface PlanSectionsProps {
  card: ChangeCardResult;
  priorCard: ChangeCardResult | null;
  viewingProposal: boolean;
  draftAnswers: Record<string, string>;
  draftExamples: ExampleItem[];
  customAnswerInputs: Readonly<Record<string, string>>;
  proposalAnswers: Record<string, string>;
  proposalExamples: ExampleItem[];
  proposalCustomAnswerInputs: Readonly<Record<string, string>>;
  updatingQuestionIds: ReadonlySet<string>;
  questionSyncPending: boolean;
  questionErrorsById: ReadonlyMap<string, string>;
  proposalDirty: boolean;
  preservedDraft: PreservedDraft | null;
  architecture: ArchitecturePreviewResult | null;
  architectureLoading: boolean;
  architectureError: string | null;
  latestReport: BuilderVerificationReport | null;
  requiredTests: readonly RequiredTest[];
  coverageStatements: readonly TestCoverageStatement[];
  changeList: ChangeList | null;
  buildsByChangeId: ReadonlyMap<string, ChangeBuild>;
  primaryAction: "agree" | "adopt_proposal" | null;
  confirmBusy: boolean;
  declineBusy: boolean;
  confirmError: string | null;
  disabled: boolean;
  onSetViewingProposal: (next: boolean) => void;
  onSelectAnswer: (questionId: string, option: string, immediate?: boolean) => void;
  onChangeCustomInput: (questionId: string, value: string | undefined) => void;
  onRetryQuestionAnswer: (questionId: string) => void;
  onChangeExamples: (next: ExampleItem[]) => void;
  onSelectProposalAnswer: (questionId: string, option: string, immediate?: boolean) => void;
  onChangeProposalCustomInput: (questionId: string, value: string | undefined) => void;
  onChangeProposalExamples: (next: ExampleItem[]) => void;
  onRestorePreservedItem: (itemKey: string) => void;
  onResetDraft: () => void;
  onResetProposalDraft: () => void;
  onDismissPreservedDraft: () => void;
  onDismissDiffHighlights: () => void;
  onConfirmIntent: (
    targetRevision: string,
    answers: Record<string, string>,
    examples: ExampleItem[],
  ) => void;
  onDeclineProposal: (proposalRevision: string) => void;
  onQuoteToArchitect: (text: string, context: ComposerContext | null) => void;
  onLoadArchitecture: (requestRevision: string) => void;
  confirmedMode?: "building" | "plan";
  onSelectConfirmedMode?: (mode: "building" | "plan") => void;
  openArchitectureSeq?: number;
  children?: React.ReactNode;
}

interface PlanSectionNavItem {
  id: string;
  headingId: string;
  label: string;
  badge: string | null;
  badgeTone: "accent" | "success" | "muted";
  updating?: boolean;
  isArchitecture?: boolean;
}

// resolveActiveScroller returns the element or Window that owns vertical
// scrolling for the Change Workspace at the current viewport width.
function resolveActiveScroller(): {
  stageEl: HTMLElement | null;
  stageIsScroller: boolean;
  scrollEventTarget: EventTarget | null;
  scrollRoot: HTMLElement | null;
} {
  const stageEl =
    typeof document !== "undefined" ? document.getElementById("highbay-checkpoint-view") : null;
  const stageIsScroller =
    stageEl !== null &&
    typeof window !== "undefined" &&
    typeof window.getComputedStyle === "function" &&
    window.getComputedStyle(stageEl).overflowY === "auto";
  return {
    stageEl,
    stageIsScroller,
    scrollEventTarget: stageIsScroller
      ? stageEl
      : typeof window !== "undefined"
      ? window
      : null,
    scrollRoot: stageIsScroller ? stageEl : null,
  };
}

// readScrollerMetrics reads scrollTop, clientHeight, scrollHeight, and top
// viewport coordinate for the currently active scroller.
function readScrollerMetrics(stageEl: HTMLElement | null, stageIsScroller: boolean): {
  scrollTop: number;
  clientHeight: number;
  scrollHeight: number;
  topEdge: number;
} {
  if (stageIsScroller && stageEl !== null) {
    return {
      scrollTop: stageEl.scrollTop,
      clientHeight: stageEl.clientHeight,
      scrollHeight: stageEl.scrollHeight,
      topEdge: stageEl.getBoundingClientRect().top,
    };
  }
  const docEl = typeof document !== "undefined" ? document.documentElement : null;
  return {
    scrollTop: typeof window !== "undefined" ? window.scrollY : 0,
    clientHeight:
      typeof window !== "undefined" ? window.innerHeight : docEl?.clientHeight ?? 0,
    scrollHeight: docEl?.scrollHeight ?? 0,
    topEdge: 0,
  };
}

// scrollElementIntoStage scrolls target into view inside the workspace stage,
// awaiting the browser's scroll-method Promise when supported or falling back
// to scrollend + idle timeout so post-scroll focus lands after motion settles.
function scrollElementIntoStage(
  target: HTMLElement | null,
  scroller: EventTarget | null,
): Promise<void> {
  if (target === null || typeof target.scrollIntoView !== "function") {
    return Promise.resolve();
  }
  const reduced =
    typeof window !== "undefined" &&
    typeof window.matchMedia === "function" &&
    window.matchMedia("(prefers-reduced-motion: reduce)").matches;
  const behavior: ScrollBehavior = reduced ? "auto" : "smooth";
  const result: unknown = target.scrollIntoView({ behavior, block: "start" });
  if (result instanceof Promise) {
    return result.then(() => undefined);
  }
  if (reduced || scroller === null || typeof window === "undefined") {
    return Promise.resolve();
  }
  return new Promise<void>((resolve) => {
    let timeoutId = 0;
    const finish = () => {
      window.clearTimeout(timeoutId);
      scroller.removeEventListener("scrollend", finish);
      scroller.removeEventListener("scroll", onScroll);
      resolve();
    };
    const onScroll = () => {
      window.clearTimeout(timeoutId);
      timeoutId = window.setTimeout(finish, 90);
    };
    scroller.addEventListener("scrollend", finish, { once: true });
    scroller.addEventListener("scroll", onScroll, { passive: true });
    timeoutId = window.setTimeout(finish, 90);
  });
}

interface FlattenedJourney {
  storyName: string;
  actorTitles: ReadonlyMap<string, string>;
  flow: StoryFlowItem;
}

// computeOpenQuestionCount counts questions on a Change Card that do not yet
// hold a confirmable answer matching the current draft revision.
export function computeOpenQuestionCount(
  questions: readonly AmbiguityQuestion[] | undefined,
  answers: Readonly<Record<string, string>>,
): number {
  if (!questions || questions.length === 0) {
    return 0;
  }
  let open = 0;
  for (const q of questions) {
    const chosen = Object.prototype.hasOwnProperty.call(answers, q.id) ? answers[q.id] : "";
    if (!q.options.includes(chosen) || answerNeedsProcessing(q, chosen)) {
      open++;
    }
  }
  return open;
}

// computeUnansweredCount counts questions where the user has not chosen or
// entered any answer yet.
function computeUnansweredCount(
  questions: readonly AmbiguityQuestion[],
  answers: Readonly<Record<string, string>>,
): number {
  let count = 0;
  for (const q of questions) {
    const chosen = Object.prototype.hasOwnProperty.call(answers, q.id) ? answers[q.id] : "";
    if (chosen.trim() === "") {
      count++;
    }
  }
  return count;
}

// buildProposalPreviewCard projects ProposedRevisionItem into a ChangeCardResult
// shape so OpenUI and diff helpers inspect the waiting proposal identically.
function buildProposalPreviewCard(
  base: ChangeCardResult,
  proposal: ProposedRevisionItem,
  proposalAnswers: Record<string, string>,
): ChangeCardResult {
  return {
    change_id: base.change_id,
    status: "needs_confirmation",
    request_revision: proposal.request_revision,
    prompt: proposal.prompt,
    summary: proposal.summary,
    revision_note: proposal.revision_note,
    ambiguities: proposal.ambiguities,
    answers: proposalAnswers,
    examples: proposal.examples,
    preserved_behaviors: proposal.preserved_behaviors,
    stories: proposal.stories,
    ui_composition: proposal.ui_composition,
  };
}

// flattenJourneys extracts ordered Story flows alongside their actor title lookup.
function flattenJourneys(stories: readonly StorySummaryItem[] | undefined): FlattenedJourney[] {
  if (!stories || stories.length === 0) {
    return [];
  }
  const out: FlattenedJourney[] = [];
  for (const story of stories) {
    const actorTitles = new Map<string, string>();
    for (const actor of story.actors) {
      actorTitles.set(actor.key, actor.title);
    }
    for (const flow of story.flows) {
      out.push({ storyName: story.name, actorTitles, flow });
    }
  }
  return out;
}

// summarizeJourneyHeader builds the 1-line "Starts when ... -> Ends with ..." preview.
function summarizeJourneyHeader(flow: StoryFlowItem): string {
  const startStep = flow.steps.find((s) => s.kind === "start") ?? flow.steps[0];
  const outcomeSteps = flow.steps.filter((s) => s.kind === "outcome");
  const endStep =
    outcomeSteps.length > 0
      ? outcomeSteps[outcomeSteps.length - 1]
      : flow.steps.length > 1
      ? flow.steps[flow.steps.length - 1]
      : undefined;
  if (startStep && endStep && startStep.key !== endStep.key) {
    return `Starts when ${startStep.summary} → Ends with ${endStep.summary}`;
  }
  if (startStep) {
    return startStep.summary;
  }
  return flow.description ?? "";
}

// summarizeArchitectureCounts turns containers and tools into a plain-English summary.
function summarizeArchitectureCounts(preview: ArchitecturePreviewResult | null): string {
  if (preview === null) {
    return "Preview service diagram & tools";
  }
  const services = preview.containers.filter(
    (c) => c.kind === "service" || c.kind === "container"
  ).length;
  const agents = preview.containers.filter((c) => c.kind === "agent").length;
  const parts: string[] = [];
  if (services > 0) {
    parts.push(`${services} ${services === 1 ? "service" : "services"}`);
  }
  if (agents > 0) {
    parts.push(`${agents} ${agents === 1 ? "agent" : "agents"}`);
  }
  if (parts.length === 0 && preview.containers.length > 0) {
    parts.push(
      `${preview.containers.length} ${
        preview.containers.length === 1 ? "component" : "components"
      }`
    );
  }
  if (preview.tools.length > 0) {
    parts.push(`${preview.tools.length} ${preview.tools.length === 1 ? "tool" : "tools"}`);
  }
  return parts.length > 0 ? parts.join(" · ") : preview.system_name;
}

// scenarioOutcomeBadge renders post-verification status on a Story journey.
function scenarioOutcomeBadge(scenario: VerificationScenario | undefined): React.ReactNode {
  if (scenario === undefined) {
    return null;
  }
  switch (scenario.outcome) {
    case "passed":
      return <Badge variant="success">✓ Passed</Badge>;
    case "failed":
      return <Badge variant="destructive">✕ Failed</Badge>;
    case "harness_error":
      return <Badge variant="warning">⊘ Couldn&apos;t run</Badge>;
    case "not_run":
      return <Badge variant="outline">– Not run</Badge>;
  }
}

// PlanSections renders the Change Card plan and agreement bar.
export function PlanSections(props: PlanSectionsProps) {
  const {
    card,
    priorCard,
    viewingProposal,
    draftAnswers,
    draftExamples,
    customAnswerInputs,
    proposalAnswers,
    proposalExamples,
    proposalCustomAnswerInputs,
    updatingQuestionIds,
    questionSyncPending,
    questionErrorsById,
    proposalDirty,
    preservedDraft,
    architecture,
    architectureLoading,
    architectureError,
    latestReport,
    requiredTests,
    coverageStatements,
    changeList,
    buildsByChangeId,
    primaryAction,
    confirmBusy,
    declineBusy,
    confirmError,
    disabled,
    onSetViewingProposal,
    onSelectAnswer,
    onChangeCustomInput,
    onRetryQuestionAnswer,
    onChangeExamples,
    onSelectProposalAnswer,
    onChangeProposalCustomInput,
    onChangeProposalExamples,
    onRestorePreservedItem,
    onResetDraft,
    onResetProposalDraft,
    onDismissPreservedDraft,
    onDismissDiffHighlights,
    onConfirmIntent,
    onDeclineProposal,
    onQuoteToArchitect,
    onLoadArchitecture,
    confirmedMode,
    onSelectConfirmedMode,
    openArchitectureSeq = 0,
    children,
  } = props;

  const proposal = card.proposed_revision;
  const [showDiffBadges, setShowDiffBadges] = useState(true);
  const [diffCursor, setDiffCursor] = useState(0);
  const [expandedQuestionIds, setExpandedQuestionIds] = useState<Record<string, boolean>>({});
  const [expandedInfoIds, setExpandedInfoIds] = useState<Record<string, boolean>>({});
  const [editingExampleIds, setEditingExampleIds] = useState<Record<string, boolean>>({});
  const [showOpenUI, setShowOpenUI] = useState(false);
  const [archOpen, setArchOpen] = useState(false);
  const [activeSectionId, setActiveSectionId] = useState<string>("");

  const rootRef = useRef<HTMLDivElement | null>(null);
  const stickyBarRef = useRef<HTMLDivElement | null>(null);
  const sectionNavRef = useRef<HTMLElement | null>(null);
  const archDetailsRef = useRef<HTMLDetailsElement | null>(null);
  const lastArchSeqRef = useRef(openArchitectureSeq);
  const scrollSeqRef = useRef(0);
  const programmaticScrollActiveRef = useRef(false);
  const pinnedSectionIdRef = useRef<string | null>(null);
  const pinnedAtScrollTopRef = useRef<number | null>(null);

  const activeProposal = proposal !== undefined && viewingProposal ? proposal : null;
  const agreedPlanLockedByProposal = proposal !== undefined && !viewingProposal;
  const activeAnswers = activeProposal !== null ? proposalAnswers : draftAnswers;
  const activeCustomInputs =
    activeProposal !== null ? proposalCustomAnswerInputs : customAnswerInputs;
  const activeExamples = activeProposal !== null ? proposalExamples : draftExamples;
  const activeQuestions =
    (activeProposal !== null ? activeProposal.ambiguities : card.ambiguities) ?? [];
  const activeStories = activeProposal !== null ? activeProposal.stories : card.stories;
  const activePreserved =
    activeProposal !== null ? activeProposal.preserved_behaviors : card.preserved_behaviors;
  const activeSummary = activeProposal !== null ? activeProposal.summary : card.summary;
  const activePrompt = activeProposal !== null ? activeProposal.prompt : card.prompt;
  const activeRevision =
    activeProposal !== null ? activeProposal.request_revision : card.request_revision;
  const activeRevisionNote =
    activeProposal !== null ? activeProposal.revision_note : card.revision_note;

  useEffect(() => {
    setShowDiffBadges(true);
    setDiffCursor(0);
  }, [
    card.change_id,
    proposal?.request_revision,
    priorCard?.request_revision,
    card.request_revision,
  ]);

  const setActiveAnswer = useCallback(
    (questionId: string, option: string, immediate = false) => {
      if (agreedPlanLockedByProposal) {
        return;
      }
      if (activeProposal !== null) {
        onSelectProposalAnswer(questionId, option, immediate);
      } else {
        onSelectAnswer(questionId, option, immediate);
      }
    },
    [agreedPlanLockedByProposal, activeProposal, onSelectProposalAnswer, onSelectAnswer]
  );

  const setActiveCustomInput = useCallback(
    (questionId: string, value: string | undefined) => {
      if (agreedPlanLockedByProposal) {
        return;
      }
      if (activeProposal !== null) {
        onChangeProposalCustomInput(questionId, value);
      } else {
        onChangeCustomInput(questionId, value);
      }
    },
    [
      agreedPlanLockedByProposal,
      activeProposal,
      onChangeProposalCustomInput,
      onChangeCustomInput,
    ]
  );

  const toggleQuestionInfo = useCallback((questionId: string, forceOpen?: boolean) => {
    setExpandedInfoIds((prev) => ({
      ...prev,
      [questionId]: forceOpen !== undefined ? forceOpen : !prev[questionId],
    }));
  }, []);

  const setActiveExamples = (next: ExampleItem[]) => {
    if (agreedPlanLockedByProposal) {
      return;
    }
    if (activeProposal !== null) {
      onChangeProposalExamples(next);
    } else {
      onChangeExamples(next);
    }
  };

  // Baseline card for diff badges: when viewing a waiting proposal, compare against
  // the agreed card; otherwise compare against priorCard when the Architect just revised.
  const diffBase: ChangeCardResult | null =
    activeProposal !== null
      ? card
      : priorCard !== null && priorCard.request_revision !== card.request_revision
      ? priorCard
      : null;

  const diffMaps = useMemo(() => {
    const questionStatus = new Map<string, "new" | "updated">();
    const flowStatus = new Map<string, "new" | "updated">();
    const exampleStatus = new Map<string, "new" | "updated">();
    if (diffBase === null || !showDiffBadges) {
      return {
        questionStatus,
        flowStatus,
        exampleStatus,
        removedCount: 0,
        removedSummary: "",
        total: 0,
      };
    }
    const baseQuestions = new Map((diffBase.ambiguities ?? []).map((q) => [q.id, q]));
    const activeQuestionIds = new Set(activeQuestions.map((q) => q.id));
    for (const q of activeQuestions) {
      const prev = baseQuestions.get(q.id);
      if (!prev) {
        questionStatus.set(q.id, "new");
      } else if (
        prev.question !== q.question ||
        prev.draft_option !== q.draft_option ||
        JSON.stringify(prev.options) !== JSON.stringify(q.options)
      ) {
        questionStatus.set(q.id, "updated");
      }
    }
    const removedQuestions = (diffBase.ambiguities ?? []).filter(
      (q) => !activeQuestionIds.has(q.id)
    ).length;

    const baseFlowsList = flattenJourneys(diffBase.stories);
    const baseFlows = new Map(
      baseFlowsList.map((j) => [j.storyName + "::" + j.flow.key, j.flow])
    );
    const activeFlowsList = flattenJourneys(activeStories);
    const activeFlowKeys = new Set(
      activeFlowsList.map((j) => j.storyName + "::" + j.flow.key)
    );
    for (const j of activeFlowsList) {
      const key = j.storyName + "::" + j.flow.key;
      const prev = baseFlows.get(key);
      if (!prev) {
        flowStatus.set(key, "new");
      } else if (JSON.stringify(prev) !== JSON.stringify(j.flow)) {
        flowStatus.set(key, "updated");
      }
    }
    const removedFlows = baseFlowsList.filter(
      (j) => !activeFlowKeys.has(j.storyName + "::" + j.flow.key)
    ).length;

    const baseExamples = new Map(diffBase.examples.map((ex) => [ex.id, ex]));
    const activeExampleIds = new Set(activeExamples.map((ex) => ex.id));
    for (const ex of activeExamples) {
      const prev = baseExamples.get(ex.id);
      if (!prev) {
        exampleStatus.set(ex.id, "new");
      } else if (
        prev.scenario !== ex.scenario ||
        prev.input_summary !== ex.input_summary ||
        prev.expected_outcome !== ex.expected_outcome ||
        prev.verification_kind !== ex.verification_kind
      ) {
        exampleStatus.set(ex.id, "updated");
      }
    }
    const removedExamples = diffBase.examples.filter(
      (ex) => !activeExampleIds.has(ex.id)
    ).length;

    const removedParts: string[] = [];
    if (removedQuestions > 0) {
      removedParts.push(
        `${removedQuestions} ${removedQuestions === 1 ? "question" : "questions"}`
      );
    }
    if (removedFlows > 0) {
      removedParts.push(`${removedFlows} ${removedFlows === 1 ? "journey" : "journeys"}`);
    }
    if (removedExamples > 0) {
      removedParts.push(
        `${removedExamples} ${removedExamples === 1 ? "example" : "examples"}`
      );
    }
    const removedCount = removedQuestions + removedFlows + removedExamples;

    return {
      questionStatus,
      flowStatus,
      exampleStatus,
      removedCount,
      removedSummary: removedParts.length > 0 ? "Removed " + removedParts.join(", ") + "." : "",
      total: questionStatus.size + flowStatus.size + exampleStatus.size,
    };
  }, [diffBase, showDiffBadges, activeQuestions, activeStories, activeExamples]);

  const effectiveCardForOpenUI = useMemo(
    () =>
      activeProposal !== null
        ? buildProposalPreviewCard(card, activeProposal, activeAnswers)
        : card,
    [card, activeProposal, activeAnswers]
  );

  const openUICheck = useMemo(() => {
    const comp = effectiveCardForOpenUI.ui_composition;
    if (comp === undefined) {
      return null;
    }
    return validateCompletedOpenUI(comp.program, effectiveCardForOpenUI);
  }, [effectiveCardForOpenUI]);

  const validOpenUI = openUICheck !== null && openUICheck.ok;

  const journeys = useMemo(() => flattenJourneys(activeStories), [activeStories]);

  const scenarioByFlowKey = useMemo(() => {
    const map = new Map<string, VerificationScenario>();
    if (latestReport === null) {
      return map;
    }
    const scenariosById = new Map(latestReport.scenarios.map((s) => [s.id, s]));
    for (const req of requiredTests) {
      const found = scenariosById.get(req.scenario);
      if (found !== undefined) {
        map.set(req.story + "::" + req.flow_key, found);
      }
    }
    return map;
  }, [latestReport, requiredTests]);

  const coverageByExampleId = useMemo(() => {
    const map = new Map<string, string[]>();
    for (const stmt of coverageStatements) {
      for (const exId of stmt.example_ids) {
        const list = map.get(exId) ?? [];
        list.push(stmt.scenario);
        map.set(exId, list);
      }
    }
    return map;
  }, [coverageStatements]);

  const unansweredCount = computeUnansweredCount(activeQuestions, activeAnswers);
  const unappliedCustomCount = computeUnappliedCustomCount(
    activeQuestions,
    activeAnswers,
    activeCustomInputs
  );
  const updatingCount = useMemo(() => {
    let count = 0;
    for (const q of activeQuestions) {
      const chosen = Object.prototype.hasOwnProperty.call(activeAnswers, q.id)
        ? activeAnswers[q.id]
        : "";
      const hasErr = questionErrorsById.has(q.id);
      if (!hasErr && (updatingQuestionIds.has(q.id) || answerNeedsProcessing(q, chosen))) {
        count++;
      }
    }
    return count;
  }, [activeQuestions, activeAnswers, updatingQuestionIds, questionErrorsById]);

  const questionErrorCount = useMemo(() => {
    let count = 0;
    for (const q of activeQuestions) {
      if (questionErrorsById.has(q.id)) {
        count++;
      }
    }
    return count;
  }, [activeQuestions, questionErrorsById]);

  const dirty =
    activeProposal === null &&
    !agreedPlanLockedByProposal &&
    isDraftDirty(card, draftAnswers, draftExamples, customAnswerInputs);
  const showAgreeBar =
    !agreedPlanLockedByProposal &&
    (activeProposal !== null || card.status === "needs_confirmation" || dirty);

  const validExamples =
    activeExamples.length > 0 &&
    activeExamples.every(
      (ex) =>
        ex.scenario.trim() !== "" &&
        ex.input_summary.trim() !== "" &&
        ex.expected_outcome.trim() !== ""
    );

  const unresolvedSavedQuestion = hasUnresolvedQuestionChoice(preservedDraft);
  const canConfirm =
    !disabled &&
    !confirmBusy &&
    !questionSyncPending &&
    !unresolvedSavedQuestion &&
    unansweredCount === 0 &&
    updatingCount === 0 &&
    questionErrorCount === 0 &&
    unappliedCustomCount === 0 &&
    validExamples;

  // Determine status pill for the Change Card header.
  const listItem = changeList?.changes.find((c) => c.change_id === card.change_id);
  const columnStatus =
    listItem !== undefined && changeList !== null
      ? classifyKanbanColumn(listItem, changeList, buildsByChangeId)
      : card.status === "confirmed"
      ? "up_next"
      : "planning";

  const jumpToNextDiff = () => {
    const root = rootRef.current;
    if (root === null) {
      return;
    }
    const targets = Array.from(root.querySelectorAll<HTMLElement>("[data-diff-item='true']"));
    if (targets.length === 0) {
      return;
    }
    const idx = diffCursor % targets.length;
    const el = targets[idx];
    const parentDetails = el.closest("details");
    if (parentDetails !== null && !parentDetails.open) {
      parentDetails.open = true;
    }
    el.scrollIntoView({ behavior: "smooth", block: "center" });
    setDiffCursor((idx + 1) % targets.length);
  };

  const applyCustomAnswer = (amb: AmbiguityQuestion) => {
    const currentSelected = Object.prototype.hasOwnProperty.call(activeAnswers, amb.id)
      ? activeAnswers[amb.id]
      : "";
    const raw = Object.prototype.hasOwnProperty.call(activeCustomInputs, amb.id)
      ? activeCustomInputs[amb.id]
      : !amb.options.includes(currentSelected)
      ? currentSelected
      : "";
    const resolved = normalizeCustomChoice(amb, raw);
    if (resolved === "") {
      return;
    }
    if (amb.options.includes(resolved)) {
      setActiveCustomInput(amb.id, undefined);
    } else {
      setActiveCustomInput(amb.id, resolved);
    }
    setActiveAnswer(amb.id, resolved, true);
    if (!answerNeedsProcessing(amb, resolved)) {
      setExpandedQuestionIds((prev) => ({ ...prev, [amb.id]: false }));
    }
  };

  // Compute plain-English queue placement for the Agree bar.
  let queueNote = "Builds immediately after you agree.";
  if (changeList !== null) {
    const open = changeList.open_build;
    const existingIdx = changeList.build_queue.findIndex((q) => q.change_id === card.change_id);
    const aheadCount = existingIdx >= 0 ? existingIdx : changeList.build_queue.length;
    if (changeList.build_paused) {
      queueNote = "Adds to Up next (builds are paused).";
    } else if (open !== undefined && open.change_id === card.change_id) {
      queueNote = "Queues in Up next after the active build of this change finishes.";
    } else if (open !== undefined) {
      const otherItem = changeList.changes.find((c) => c.change_id === open.change_id);
      const otherTitle =
        otherItem !== undefined
          ? changeShortTitle(otherItem.summary, otherItem.change_id, 34)
          : open.change_id;
      queueNote = `Queues in Up next behind “${otherTitle}”.`;
    } else if (aheadCount > 0) {
      queueNote = `Queues in Up next behind ${aheadCount} queued ${
        aheadCount === 1 ? "change" : "changes"
      }.`;
    }
  }

  const heroTitle = changeShortTitle(activeSummary, card.change_id, 96);
  const heroDetails = summaryRemainder(activeSummary, heroTitle, false);
  const hasQuestionsSection =
    activeQuestions.length > 0 || effectiveCardForOpenUI.ui_composition !== undefined;
  const activeArch =
    architecture !== null && architecture.request_revision === activeRevision ? architecture : null;

  const sectionItems = useMemo<PlanSectionNavItem[]>(() => {
    const items: PlanSectionNavItem[] = [];
    if (hasQuestionsSection) {
      let qBadge: string | null = null;
      let qTone: PlanSectionNavItem["badgeTone"] = "muted";
      if (questionErrorCount > 0) {
        qBadge = `! ${questionErrorCount}`;
        qTone = "accent";
      } else if (updatingCount > 0) {
        qBadge = String(updatingCount);
        qTone = "accent";
      } else if (unansweredCount > 0) {
        qBadge = String(unansweredCount);
        qTone = "accent";
      } else if (unappliedCustomCount > 0) {
        qBadge = String(unappliedCustomCount);
        qTone = "accent";
      } else if (activeQuestions.length > 0) {
        qBadge = `✓ ${activeQuestions.length}`;
        qTone = "success";
      }
      items.push({
        id: "highbay-questions-section",
        headingId: "highbay-questions-heading",
        label: "Questions",
        badge: qBadge,
        badgeTone: qTone,
        updating: updatingCount > 0,
      });
    }
    items.push({
      id: "highbay-architecture-section",
      headingId: "highbay-architecture-heading",
      label: "Architecture",
      badge: activeArch !== null ? String(activeArch.containers.length) : null,
      badgeTone: "muted",
      updating: architectureLoading,
      isArchitecture: true,
    });
    if (journeys.length > 0) {
      items.push({
        id: "highbay-journeys-section",
        headingId: "highbay-journeys-heading",
        label: "Journeys",
        badge: String(journeys.length),
        badgeTone: "muted",
      });
    }
    items.push({
      id: "highbay-examples-section",
      headingId: "highbay-examples-heading",
      label: "Examples",
      badge: String(activeExamples.length),
      badgeTone: "muted",
    });
    if (activePreserved.length > 0) {
      items.push({
        id: "highbay-preserved-section",
        headingId: "highbay-preserved-heading",
        label: "Keeps working",
        badge: String(activePreserved.length),
        badgeTone: "muted",
      });
    }
    return items;
  }, [
    hasQuestionsSection,
    questionErrorCount,
    updatingCount,
    unansweredCount,
    unappliedCustomCount,
    activeQuestions.length,
    activeArch,
    architectureLoading,
    journeys.length,
    activeExamples.length,
    activePreserved.length,
  ]);

  const isConfirmedCard = card.status === "confirmed";
  const defaultConfirmedMode: "building" | "plan" =
    proposal !== undefined ||
    preservedDraft !== null ||
    dirty ||
    updatingCount > 0 ||
    questionSyncPending ||
    questionErrorCount > 0
      ? "plan"
      : "building";
  const effectiveConfirmedMode = isConfirmedCard
    ? confirmedMode ?? defaultConfirmedMode
    : "plan";
  const isBuildingView = isConfirmedCard && effectiveConfirmedMode === "building";

  useEffect(() => {
    if (isBuildingView) {
      scrollSeqRef.current++;
      programmaticScrollActiveRef.current = false;
    }
  }, [isBuildingView]);

  useEffect(() => {
    if (openArchitectureSeq <= 0 || openArchitectureSeq === lastArchSeqRef.current) {
      return;
    }
    lastArchSeqRef.current = openArchitectureSeq;
    const seq = ++scrollSeqRef.current;
    setArchOpen(true);
    if (activeArch === null && !architectureLoading) {
      onLoadArchitecture(activeRevision);
    }
    if (typeof window !== "undefined" && typeof window.requestAnimationFrame === "function") {
      const activeAtStart = document.activeElement;
      const frameId = window.requestAnimationFrame(() => {
        if (seq !== scrollSeqRef.current) {
          return;
        }
        const { scrollEventTarget } = resolveActiveScroller();
        const target = document.getElementById("highbay-architecture-section");
        if (target === null || target.closest("[hidden]") !== null) {
          return;
        }
        void scrollElementIntoStage(target, scrollEventTarget).then(() => {
          if (
            seq !== scrollSeqRef.current ||
            target.closest("[hidden]") !== null ||
            (document.activeElement !== null &&
              document.activeElement !== document.body &&
              document.activeElement !== activeAtStart)
          ) {
            return;
          }
          const heading = document.getElementById("highbay-architecture-heading") ?? target;
          heading?.focus({ preventScroll: true });
        });
      });
      return () => window.cancelAnimationFrame(frameId);
    }
    return undefined;
  }, [openArchitectureSeq, activeArch, architectureLoading, activeRevision, onLoadArchitecture]);

  const resolvedActiveSectionId = sectionItems.some((s) => s.id === activeSectionId)
    ? activeSectionId
    : sectionItems[0]?.id ?? "highbay-architecture-section";
  const planIsSettled =
    !questionSyncPending &&
    !unresolvedSavedQuestion &&
    unansweredCount === 0 &&
    updatingCount === 0 &&
    questionErrorCount === 0 &&
    unappliedCustomCount === 0 &&
    validExamples;

  // Keep the active section pill horizontally visible inside #highbay-section-nav.
  useEffect(() => {
    const navEl = sectionNavRef.current;
    if (navEl === null || navEl.scrollWidth <= navEl.clientWidth) {
      return;
    }
    const activeLink = navEl.querySelector<HTMLElement>(
      `a[href="#${resolvedActiveSectionId}"]`
    );
    if (activeLink === null) {
      return;
    }
    const navRect = navEl.getBoundingClientRect();
    const linkRect = activeLink.getBoundingClientRect();
    if (linkRect.left < navRect.left) {
      navEl.scrollLeft -= navRect.left - linkRect.left + 8;
    } else if (linkRect.right > navRect.right) {
      navEl.scrollLeft += linkRect.right - navRect.right + 8;
    }
  }, [resolvedActiveSectionId]);

  // Measure sticky Plan Bar height via ResizeObserver so scroll-padding-block-start
  // always clears multi-row wraps and inline confirmation alerts (WCAG 2.4.11).
  useEffect(() => {
    const stickyEl = stickyBarRef.current;
    const stageEl =
      typeof document !== "undefined" ? document.getElementById("highbay-checkpoint-view") : null;
    const docEl = typeof document !== "undefined" ? document.documentElement : null;
    if (stickyEl === null) {
      return;
    }
    const applyOffset = () => {
      const height = stickyEl.getBoundingClientRect().height;
      if (height > 0) {
        const offsetPx = `${Math.ceil(height + 16)}px`;
        stageEl?.style.setProperty("--highbay-plan-bar-offset", offsetPx);
        docEl?.style.setProperty("--highbay-plan-bar-offset", offsetPx);
      }
    };
    applyOffset();
    if (typeof ResizeObserver !== "function") {
      return () => {
        stageEl?.style.removeProperty("--highbay-plan-bar-offset");
        docEl?.style.removeProperty("--highbay-plan-bar-offset");
      };
    }
    const ro = new ResizeObserver(applyOffset);
    ro.observe(stickyEl);
    return () => {
      ro.disconnect();
      stageEl?.style.removeProperty("--highbay-plan-bar-offset");
      docEl?.style.removeProperty("--highbay-plan-bar-offset");
    };
  }, []);

  // Synchronize unified section highlight + aria-current across scroll, initial
  // mount, and <1080px / >=1080px viewport transitions, plus sticky elevation
  // fallback for browsers without @container scroll-state(stuck: top).
  useEffect(() => {
    const stickyEl = stickyBarRef.current;
    let scrollerCleanups: Array<() => void> = [];

    const bindActiveScroller = () => {
      for (const fn of scrollerCleanups) {
        fn();
      }
      scrollerCleanups = [];

      const { stageEl, stageIsScroller, scrollEventTarget, scrollRoot } = resolveActiveScroller();
      if (scrollEventTarget === null) {
        return;
      }

      const computeActiveFromScroll = () => {
        if (isBuildingView || programmaticScrollActiveRef.current) {
          return;
        }
        const metrics = readScrollerMetrics(stageEl, stageIsScroller);
        if (pinnedSectionIdRef.current !== null) {
          if (
            pinnedAtScrollTopRef.current !== null &&
            Math.abs(metrics.scrollTop - pinnedAtScrollTopRef.current) > 2
          ) {
            pinnedSectionIdRef.current = null;
            pinnedAtScrollTopRef.current = null;
          } else if (sectionItems.some((s) => s.id === pinnedSectionIdRef.current)) {
            return;
          } else {
            pinnedSectionIdRef.current = null;
            pinnedAtScrollTopRef.current = null;
          }
        }
        if (sectionItems.length === 0) {
          return;
        }
        const stickyHeight = stickyEl !== null ? stickyEl.getBoundingClientRect().height : 48;
        const thresholdY = metrics.topEdge + stickyHeight + 24;
        let chosenId = sectionItems[0].id;
        for (const item of sectionItems) {
          const el = document.getElementById(item.id);
          if (el !== null && el.getBoundingClientRect().top <= thresholdY) {
            chosenId = item.id;
          }
        }
        const atBottom =
          metrics.scrollHeight > metrics.clientHeight + 2 &&
          metrics.scrollTop + metrics.clientHeight >= metrics.scrollHeight - 2;
        if (atBottom) {
          const lastItem = sectionItems[sectionItems.length - 1];
          const lastEl = document.getElementById(lastItem.id);
          if (lastEl !== null && lastEl.getBoundingClientRect().top < metrics.topEdge + metrics.clientHeight) {
            chosenId = lastItem.id;
          }
        }
        setActiveSectionId(chosenId);
      };

      let rafId = 0;
      const onScroll = () => {
        if (rafId === 0 && typeof window.requestAnimationFrame === "function") {
          rafId = window.requestAnimationFrame(() => {
            rafId = 0;
            computeActiveFromScroll();
          });
        } else if (typeof window.requestAnimationFrame !== "function") {
          computeActiveFromScroll();
        }
      };

      const clearPinnedOnManualInput = () => {
        if (!programmaticScrollActiveRef.current) {
          pinnedSectionIdRef.current = null;
          pinnedAtScrollTopRef.current = null;
        }
      };

      computeActiveFromScroll();
      scrollEventTarget.addEventListener("scroll", onScroll, { passive: true });
      scrollEventTarget.addEventListener("wheel", clearPinnedOnManualInput, { passive: true });
      scrollEventTarget.addEventListener("touchmove", clearPinnedOnManualInput, { passive: true });
      scrollerCleanups.push(() => {
        scrollEventTarget.removeEventListener("scroll", onScroll);
        scrollEventTarget.removeEventListener("wheel", clearPinnedOnManualInput);
        scrollEventTarget.removeEventListener("touchmove", clearPinnedOnManualInput);
        if (rafId !== 0 && typeof window.cancelAnimationFrame === "function") {
          window.cancelAnimationFrame(rafId);
        }
      });

      const supportsScrollState =
        typeof CSS !== "undefined" &&
        typeof CSS.supports === "function" &&
        CSS.supports("container-type: scroll-state");
      if (!supportsScrollState && typeof IntersectionObserver === "function" && stickyEl !== null) {
        const topOffset =
          typeof window.getComputedStyle === "function"
            ? Math.max(0, parseFloat(window.getComputedStyle(stickyEl).top) || 0)
            : 0;
        const stuckObserver = new IntersectionObserver(
          ([entry]) => {
            if (entry !== undefined) {
              stickyEl.classList.toggle("is-stuck", entry.intersectionRatio < 1);
            }
          },
          {
            root: scrollRoot,
            threshold: [1],
            rootMargin: `-${topOffset + 1}px 0px 0px 0px`,
          }
        );
        stuckObserver.observe(stickyEl);
        scrollerCleanups.push(() => stuckObserver.disconnect());
      }
    };

    bindActiveScroller();
    const mql =
      typeof window !== "undefined" && typeof window.matchMedia === "function"
        ? window.matchMedia("(max-width: 1079px)")
        : null;
    const onBreakpointChange = () => bindActiveScroller();
    mql?.addEventListener("change", onBreakpointChange);

    return () => {
      mql?.removeEventListener("change", onBreakpointChange);
      for (const fn of scrollerCleanups) {
        fn();
      }
    };
  }, [sectionItems, isBuildingView]);

  const handleSelectSection = (
    event: React.MouseEvent<HTMLAnchorElement>,
    item: PlanSectionNavItem,
  ) => {
    event.preventDefault();
    const seq = ++scrollSeqRef.current;
    pinnedSectionIdRef.current = item.id;
    pinnedAtScrollTopRef.current = null;
    programmaticScrollActiveRef.current = true;
    setActiveSectionId(item.id);
    if (item.isArchitecture) {
      setArchOpen(true);
      if (activeArch === null && !architectureLoading) {
        onLoadArchitecture(activeRevision);
      }
    }
    const { stageEl, stageIsScroller, scrollEventTarget } = resolveActiveScroller();
    const target = document.getElementById(item.id);
    const activeAtStart = document.activeElement;
    void scrollElementIntoStage(target, scrollEventTarget).then(() => {
      if (seq !== scrollSeqRef.current || target === null || target.closest("[hidden]") !== null) {
        return;
      }
      programmaticScrollActiveRef.current = false;
      pinnedAtScrollTopRef.current = readScrollerMetrics(stageEl, stageIsScroller).scrollTop;
      if (
        document.activeElement !== null &&
        document.activeElement !== document.body &&
        document.activeElement !== activeAtStart
      ) {
        return;
      }
      const heading = document.getElementById(item.headingId) ?? target;
      heading?.focus({ preventScroll: true });
    });
  };

  const jumpToBlockingControl = () => {
    const seq = ++scrollSeqRef.current;
    const { stageEl, stageIsScroller, scrollEventTarget } = resolveActiveScroller();

    const scrollAndFocus = (
      sectionId: string,
      scrollTarget: HTMLElement | null,
      resolveFocusTarget: () => HTMLElement | null,
    ) => {
      pinnedSectionIdRef.current = sectionId;
      pinnedAtScrollTopRef.current = null;
      programmaticScrollActiveRef.current = true;
      setActiveSectionId(sectionId);
      void scrollElementIntoStage(scrollTarget, scrollEventTarget).then(() => {
        if (seq !== scrollSeqRef.current) {
          return;
        }
        programmaticScrollActiveRef.current = false;
        pinnedAtScrollTopRef.current = readScrollerMetrics(stageEl, stageIsScroller).scrollTop;
        resolveFocusTarget()?.focus({ preventScroll: true });
      });
    };

    if (questionErrorCount > 0) {
      const erred = activeQuestions.find((q) => questionErrorsById.has(q.id));
      if (erred !== undefined) {
        setExpandedQuestionIds((prev) => ({ ...prev, [erred.id]: true }));
        const qEl =
          document.getElementById("highbay-question-" + erred.id) ??
          document.getElementById("highbay-questions-section");
        scrollAndFocus(
          "highbay-questions-section",
          qEl,
          () => document.getElementById("highbay-retry-question-" + erred.id) ?? qEl
        );
        return;
      }
    }
    if (unansweredCount > 0) {
      const unanswered = activeQuestions.find((q) => {
        const chosen = Object.prototype.hasOwnProperty.call(activeAnswers, q.id)
          ? activeAnswers[q.id]
          : "";
        return chosen.trim() === "";
      });
      if (unanswered !== undefined) {
        setExpandedQuestionIds((prev) => ({ ...prev, [unanswered.id]: true }));
        const qEl =
          document.getElementById("highbay-question-" + unanswered.id) ??
          document.getElementById("highbay-questions-section");
        scrollAndFocus("highbay-questions-section", qEl, () => {
          return (
            document.querySelector<HTMLElement>(`[data-ambiguity-id="${unanswered.id}"]`) ??
            document.getElementById("highbay-custom-answer-" + unanswered.id) ??
            document.getElementById("highbay-questions-heading")
          );
        });
        return;
      }
    }
    if (unappliedCustomCount > 0) {
      const pendingCustom = activeQuestions.find((q) => {
        const raw = Object.prototype.hasOwnProperty.call(activeCustomInputs, q.id)
          ? activeCustomInputs[q.id]
          : undefined;
        if (raw === undefined) {
          return false;
        }
        const trimmed = raw.trim();
        if (trimmed === "") {
          return false;
        }
        const chosen = Object.prototype.hasOwnProperty.call(activeAnswers, q.id)
          ? activeAnswers[q.id]
          : "";
        return normalizeCustomChoice(q, trimmed) !== chosen;
      });
      if (pendingCustom !== undefined) {
        setExpandedQuestionIds((prev) => ({ ...prev, [pendingCustom.id]: true }));
        const qEl =
          document.getElementById("highbay-question-" + pendingCustom.id) ??
          document.getElementById("highbay-questions-section");
        scrollAndFocus(
          "highbay-questions-section",
          qEl,
          () =>
            document.getElementById("highbay-apply-custom-" + pendingCustom.id) ??
            document.getElementById("highbay-custom-answer-" + pendingCustom.id) ??
            qEl
        );
        return;
      }
    }
    if (unresolvedSavedQuestion) {
      const savedEl = document.getElementById("highbay-preserved-draft");
      scrollAndFocus(
        resolvedActiveSectionId,
        savedEl,
        () => savedEl?.querySelector<HTMLElement>("button") ?? savedEl
      );
      return;
    }
    if (!validExamples) {
      const incomplete = activeExamples.find(
        (ex) =>
          ex.scenario.trim() === "" ||
          ex.input_summary.trim() === "" ||
          ex.expected_outcome.trim() === ""
      );
      if (incomplete !== undefined) {
        setEditingExampleIds((prev) => ({ ...prev, [incomplete.id]: true }));
        const exEl =
          document.getElementById("highbay-example-" + incomplete.id) ??
          document.getElementById("highbay-examples-section");
        scrollAndFocus("highbay-examples-section", exEl, () => {
          const inputs = Array.from(
            document.querySelectorAll<HTMLInputElement>(
              `input[data-example-id="${incomplete.id}"]`
            )
          );
          return (
            inputs.find((inp) => inp.value.trim() === "") ??
            inputs[0] ??
            document.getElementById("highbay-examples-heading")
          );
        });
      }
    }
  };

  const heroStatusBadge: React.ReactNode = !showAgreeBar || isBuildingView ? (
    <Badge
      id="highbay-plan-status-badge"
      variant={
        columnStatus === "merged" || columnStatus === "ready_to_merge"
          ? "success"
          : columnStatus === "building"
          ? "accent"
          : "outline"
      }
    >
      {KANBAN_COLUMN_TITLES[columnStatus]}
    </Badge>
  ) : null;

  const buildingTabBadge =
    columnStatus === "merged"
      ? "Merged"
      : columnStatus === "ready_to_merge"
      ? "Ready"
      : columnStatus === "building"
      ? "Active"
      : KANBAN_COLUMN_TITLES[columnStatus];

  const buildingTabTone: "accent" | "success" | "muted" =
    columnStatus === "merged" || columnStatus === "ready_to_merge"
      ? "success"
      : columnStatus === "building"
      ? "accent"
      : "muted";

  const planBodyContent = (
    <>
      {/* Inline Recovery Bar for Conflicted Draft Edits (replaces raw <pre> warning dump) */}
      {preservedDraft !== null && preservedDraft.items.length > 0 ? (
        <div id="highbay-preserved-draft" className="highbay-saved-edits-bar" role="status">
          <div className="highbay-banner-row">
            <div>
              <strong>Saved from your earlier draft</strong>{" "}
              <span className="highbay-muted">
                The plan updated while you were editing{" "}
                {preservedDraft.items.length === 1 ? "this item" : "these items"}.
              </span>
            </div>
            <Button variant="ghost" onClick={onDismissPreservedDraft}>
              Dismiss
            </Button>
          </div>
          <ul className="highbay-saved-edits-list" role="list">
            {preservedDraft.items.map((item) => (
              <li key={item.key} className="highbay-saved-edit-row">
                <span>
                  <strong>{item.label}:</strong> {item.summary}
                </span>
                {(item.examplePatch !== undefined || item.questionChoice !== undefined) &&
                !agreedPlanLockedByProposal ? (
                  <Button
                    variant="secondary"
                    aria-label={
                      (item.questionChoice !== undefined ? "Use my answer — " : "Use my edit — ") +
                      item.label
                    }
                    disabled={disabled || confirmBusy}
                    onClick={() => onRestorePreservedItem(item.key)}
                  >
                    {item.questionChoice !== undefined ? "Use my answer" : "Use my edit"}
                  </Button>
                ) : null}
              </li>
            ))}
          </ul>
        </div>
      ) : null}

      {/* Revision Diff / Waiting Proposal Banner */}
      {proposal !== undefined ? (
        <Alert id="highbay-revision-banner" variant="default" className="highbay-revision-banner">
          <div className="highbay-banner-row">
            <div>
              <Badge variant="accent">Updated plan ready</Badge>{" "}
              <strong>
                {proposal.revision_note ?? "The Architect proposed an update to your agreed plan."}
              </strong>
              {proposal.changed_design_files.length > 0 ? (
                <span className="highbay-muted">
                  {" "}
                  ({proposal.changed_design_files.length}{" "}
                  {proposal.changed_design_files.length === 1 ? "design file" : "design files"} updated)
                </span>
              ) : null}
              {viewingProposal && diffMaps.removedSummary !== "" ? (
                <span className="highbay-muted"> {diffMaps.removedSummary}</span>
              ) : null}
              {agreedPlanLockedByProposal ? (
                <span className="highbay-muted">
                  {" "}
                  Viewing your agreed plan (read-only until you use or decline the proposed update).
                </span>
              ) : null}
            </div>
            <div className="highbay-toolbar-actions">
              <Button variant="ghost" onClick={() => onSetViewingProposal(!viewingProposal)}>
                {viewingProposal ? "View agreed plan" : "View proposed plan"}
              </Button>
              {viewingProposal && diffMaps.total > 0 && showDiffBadges ? (
                <Button variant="ghost" onClick={jumpToNextDiff}>
                  Next change ({diffMaps.total})
                </Button>
              ) : null}
              {viewingProposal && (diffMaps.total > 0 || diffMaps.removedCount > 0) ? (
                <Button variant="ghost" onClick={() => setShowDiffBadges((prev) => !prev)}>
                  {showDiffBadges ? "Hide highlights" : "Show highlights"}
                </Button>
              ) : null}
              <Button
                id="highbay-decline-proposal"
                variant="ghost"
                disabled={disabled || declineBusy || confirmBusy}
                onClick={() => onDeclineProposal(proposal.request_revision)}
              >
                {declineBusy ? "Keeping…" : "Keep agreed plan"}
              </Button>
            </div>
          </div>
        </Alert>
      ) : diffBase !== null &&
        showDiffBadges &&
        (diffMaps.total > 0 || diffMaps.removedCount > 0 || activeRevisionNote !== undefined) ? (
        <Alert id="highbay-revision-banner" variant="default" className="highbay-revision-banner">
          <div className="highbay-banner-row">
            <div>
              <Badge variant="accent">Plan updated</Badge>{" "}
              <span>
                {activeRevisionNote ??
                  `Updated ${diffMaps.total} ${diffMaps.total === 1 ? "item" : "items"} in this plan.`}
                {diffMaps.removedSummary !== "" ? " " + diffMaps.removedSummary : ""}
              </span>
            </div>
            <div className="highbay-toolbar-actions">
              {diffMaps.total > 0 ? (
                <Button variant="ghost" onClick={jumpToNextDiff}>
                  Next change ({diffMaps.total})
                </Button>
              ) : null}
              <Button
                variant="ghost"
                onClick={() => {
                  setShowDiffBadges(false);
                  onDismissDiffHighlights();
                }}
              >
                Hide highlights
              </Button>
            </div>
          </div>
        </Alert>
      ) : null}

      {/* Section 1: Questions for you & Optional OpenUI Comparison */}
      {hasQuestionsSection ? (
        <section
          id="highbay-questions-section"
          className="highbay-plan-section"
          aria-labelledby="highbay-questions-heading"
        >
          <div className="highbay-section-header">
            <h3
              id="highbay-questions-heading"
              className="highbay-section-heading"
              tabIndex={-1}
            >
              {activeQuestions.length > 0 ? "Questions for you" : "Decision preview"}
            </h3>
            <div className="highbay-toolbar-actions">
              {activeQuestions.length > 0 &&
              updatingCount === 0 &&
              unappliedCustomCount === 0 &&
              unansweredCount === 0 &&
              questionErrorCount === 0 ? (
                <span className="highbay-ready-status">
                  ✓ All {activeQuestions.length} answered
                </span>
              ) : null}
              {validOpenUI ? (
                <Button
                  id="highbay-toggle-openui"
                  variant="ghost"
                  aria-pressed={showOpenUI}
                  onClick={() => setShowOpenUI((prev) => !prev)}
                >
                  {showOpenUI ? "Standard list" : "Compare in table"}
                </Button>
              ) : null}
            </div>
          </div>

          {openUICheck !== null && !openUICheck.ok ? (
            <Alert id="highbay-openui-error" variant="warning" role="status">
              Comparison table skipped; standard questions and examples remain active below.
              <details className="highbay-details">
                <summary>Details</summary>
                <p>{openUICheck.error}</p>
              </details>
            </Alert>
          ) : null}

          {(() => {
            const renderQuestionItem = (amb: AmbiguityQuestion) => {
              const selected = Object.prototype.hasOwnProperty.call(activeAnswers, amb.id)
                ? activeAnswers[amb.id]
                : "";
              const hasAnswer = selected.trim() !== "";
              const rowError = questionErrorsById.get(amb.id);
              const isUpdating =
                rowError === undefined &&
                (updatingQuestionIds.has(amb.id) ||
                  (hasAnswer && answerNeedsProcessing(amb, selected)));
              const isConfirmable =
                amb.options.includes(selected) && !answerNeedsProcessing(amb, selected);
              const isCustomSelected = hasAnswer && !amb.options.includes(selected);
              const diffTag = diffMaps.questionStatus.get(amb.id);
              const hasUnappliedCustom =
                Object.prototype.hasOwnProperty.call(activeCustomInputs, amb.id) &&
                normalizeCustomChoice(amb, activeCustomInputs[amb.id]) !== "" &&
                normalizeCustomChoice(amb, activeCustomInputs[amb.id]) !== selected;
              const isExpanded =
                !isConfirmable ||
                isUpdating ||
                rowError !== undefined ||
                hasUnappliedCustom ||
                Boolean(expandedQuestionIds[amb.id]);

              const explanation = amb.explanation?.trim() ?? "";
              const infoOpen = Boolean(expandedInfoIds[amb.id]);
              const customInputValue = Object.prototype.hasOwnProperty.call(
                activeCustomInputs,
                amb.id
              )
                ? activeCustomInputs[amb.id]
                : isCustomSelected
                ? selected
                : "";

              if (!isExpanded) {
                return (
                  <li
                    key={amb.id}
                    id={"highbay-question-" + amb.id}
                    className="highbay-question-folded"
                    data-diff-item={diffTag !== undefined ? "true" : undefined}
                  >
                    <span className="highbay-check-mark" aria-hidden="true">
                      ✓
                    </span>
                    <span className="highbay-question-folded-copy">
                      <span className="highbay-muted">{amb.question}</span>{" "}
                      <strong>{selected}</strong>
                      {diffTag !== undefined ? (
                        <>
                          {" "}
                          <Badge variant="accent">
                            {diffTag === "new" ? "New" : "Updated"}
                          </Badge>
                        </>
                      ) : null}
                      {explanation !== "" ? (
                        <QuestionExplanation
                          id={"highbay-question-info-" + amb.id}
                          text={explanation}
                          open={false}
                          onReveal={() => {
                            setExpandedQuestionIds((prev) => ({ ...prev, [amb.id]: true }));
                            setExpandedInfoIds((prev) => ({ ...prev, [amb.id]: true }));
                          }}
                        />
                      ) : null}
                    </span>
                    {!agreedPlanLockedByProposal ? (
                      <Button
                        variant="ghost"
                        aria-label={"Change — " + amb.question}
                        disabled={disabled || confirmBusy}
                        onClick={() =>
                          setExpandedQuestionIds((prev) => ({ ...prev, [amb.id]: true }))
                        }
                      >
                        Change
                      </Button>
                    ) : null}
                  </li>
                );
              }

              return (
                <li
                  key={amb.id}
                  id={"highbay-question-" + amb.id}
                  className="highbay-question-item"
                  data-updating={isUpdating ? "true" : undefined}
                  data-diff-item={diffTag !== undefined ? "true" : undefined}
                >
                  <div className="highbay-question-header">
                    <div className="highbay-question-prompt-wrap">
                      <p className="highbay-question-prompt">
                        <strong>{amb.question}</strong>
                        {diffTag !== undefined ? (
                          <>
                            {" "}
                            <Badge variant="accent">
                              {diffTag === "new" ? "New" : "Updated"}
                            </Badge>
                          </>
                        ) : null}
                        {explanation !== "" ? (
                          <QuestionMoreInfoButton
                            questionId={amb.id}
                            questionText={amb.question}
                            controlsId={"highbay-question-info-" + amb.id}
                            open={infoOpen}
                            onToggle={() => toggleQuestionInfo(amb.id)}
                          />
                        ) : null}
                      </p>
                      {explanation !== "" ? (
                        <QuestionExplanation
                          id={"highbay-question-info-" + amb.id}
                          text={explanation}
                          open={infoOpen}
                          onReveal={() => toggleQuestionInfo(amb.id, true)}
                        />
                      ) : null}
                    </div>

                    {rowError !== undefined || isUpdating ? (
                      <QuestionStatusIndicator
                        questionId={amb.id}
                        questionText={amb.question}
                        error={rowError}
                        isUpdating={isUpdating}
                        canResend={!questionSyncPending}
                        disabled={disabled || confirmBusy}
                        onRetry={() => onRetryQuestionAnswer(amb.id)}
                      />
                    ) : isConfirmable ? (
                      <Button
                        variant="ghost"
                        aria-label={"Done — " + amb.question}
                        onClick={() =>
                          setExpandedQuestionIds((prev) => ({ ...prev, [amb.id]: false }))
                        }
                      >
                        Done
                      </Button>
                    ) : null}
                  </div>

                  <ChoiceGroup
                    label={amb.question}
                    options={amb.options}
                    selected={amb.options.includes(selected) ? selected : ""}
                    disabled={disabled || confirmBusy || agreedPlanLockedByProposal}
                    onSelect={(option) => {
                      setActiveCustomInput(amb.id, undefined);
                      setActiveAnswer(amb.id, option, false);
                      if (!answerNeedsProcessing(amb, option)) {
                        setExpandedQuestionIds((prev) => ({ ...prev, [amb.id]: false }));
                      }
                    }}
                    optionAttributes={(option) => ({
                      "data-ambiguity-id": amb.id,
                      "data-option": option,
                    })}
                  />

                  {!agreedPlanLockedByProposal ? (
                    <QuestionCustomAnswerRow
                      question={amb}
                      selected={selected}
                      customInputValue={customInputValue}
                      isUpdating={isUpdating}
                      hasError={rowError !== undefined}
                      disabled={disabled || confirmBusy}
                      onInputChange={(val) => setActiveCustomInput(amb.id, val)}
                      onApply={() => applyCustomAnswer(amb)}
                    />
                  ) : null}
                </li>
              );
            };

            if (showOpenUI && openUICheck !== null && openUICheck.ok && effectiveCardForOpenUI.ui_composition !== undefined) {
              const uncoveredQuestions = activeQuestions.filter(
                (_, idx) => !openUICheck.questionIndices.has(idx + 1)
              );
              return (
                <>
                  <div
                    id="highbay-openui-workspace"
                    data-composed-for-revision={
                      effectiveCardForOpenUI.ui_composition.composed_for_revision
                    }
                  >
                    <CP1DraftContext.Provider
                      value={{
                        card: effectiveCardForOpenUI,
                        draftAnswers: activeAnswers,
                        draftExamples: activeExamples,
                        rpcInFlight: confirmBusy || disabled || agreedPlanLockedByProposal,
                        localExamplesEdited: areExamplesModified(
                          effectiveCardForOpenUI.examples,
                          activeExamples
                        ),
                        setAnswer: (id, opt) => setActiveAnswer(id, opt, false),
                        updatingQuestionIds,
                        questionSyncPending,
                        questionErrorsById,
                        customAnswerInputs: activeCustomInputs,
                        expandedInfoIds,
                        onToggleQuestionInfo: toggleQuestionInfo,
                        onCustomInputChange: setActiveCustomInput,
                        onApplyCustomAnswer: (id) => {
                          const found = activeQuestions.find((q) => q.id === id);
                          if (found !== undefined) {
                            applyCustomAnswer(found);
                          }
                        },
                        onRetryQuestionAnswer,
                      }}
                    >
                      <Renderer
                        library={highbayDecisionLibrary}
                        response={effectiveCardForOpenUI.ui_composition.program}
                        isStreaming={false}
                        publishObservability={false}
                      />
                    </CP1DraftContext.Provider>
                  </div>
                  {uncoveredQuestions.length > 0 ? (
                    <ol className="highbay-question-list" role="list">
                      {uncoveredQuestions.map(renderQuestionItem)}
                    </ol>
                  ) : null}
                </>
              );
            }

            return activeQuestions.length > 0 ? (
              <ol className="highbay-question-list" role="list">
                {activeQuestions.map(renderQuestionItem)}
              </ol>
            ) : null;
          })()}
        </section>
      ) : null}

      {/* Section 2: How it will be built (C4 Architecture before & after Agree) */}
      <section
        id="highbay-architecture-section"
        className="highbay-plan-section"
        aria-labelledby="highbay-architecture-heading"
      >
        <details
          ref={archDetailsRef}
          id="highbay-architecture-disclosure"
          className="highbay-disclosure highbay-arch-disclosure"
          open={archOpen}
          onToggle={(event) => {
            const isOpen = event.currentTarget.open;
            setArchOpen(isOpen);
            if (isOpen && activeArch === null && !architectureLoading && architectureError === null) {
              onLoadArchitecture(activeRevision);
            }
          }}
        >
          <summary className="highbay-arch-summary">
            <span className="highbay-arch-summary-title">
              <svg
                className="highbay-arch-summary-icon"
                viewBox="0 0 16 16"
                width="15"
                height="15"
                fill="none"
                stroke="currentColor"
                strokeWidth="1.6"
                strokeLinecap="round"
                strokeLinejoin="round"
                aria-hidden="true"
              >
                <rect x="1.5" y="2" width="4.5" height="4" rx="1" />
                <rect x="10" y="2" width="4.5" height="4" rx="1" />
                <rect x="5.75" y="10" width="4.5" height="4" rx="1" />
                <path d="M6 4h4M3.75 6v2.25c0 .5.4.9.9.9h1.1M12.25 6v2.25c0 .5-.4.9-.9.9h-1.1" />
              </svg>
              <span
                id="highbay-architecture-heading"
                className="highbay-section-heading"
                tabIndex={-1}
              >
                How it will be built
              </span>
            </span>
            <span className="highbay-arch-summary-meta">
              {activeArch !== null ? (
                <span className="highbay-muted">{summarizeArchitectureCounts(activeArch)}</span>
              ) : null}
              <span className="highbay-arch-summary-cta">
                {architectureLoading
                  ? "Loading…"
                  : archOpen
                  ? "Hide diagram"
                  : "Show diagram"}
              </span>
            </span>
          </summary>

          <div className="highbay-arch-body">
            {architectureError !== null ? (
              <Alert variant="destructive" role="alert">
                {architectureError}{" "}
                <Button
                  variant="ghost"
                  disabled={disabled || architectureLoading}
                  onClick={() => onLoadArchitecture(activeRevision)}
                >
                  Retry
                </Button>
              </Alert>
            ) : activeArch === null ? (
              <p className="highbay-muted">Loading architecture preview…</p>
            ) : (
              <>
                <p className="highbay-muted">
                  Click any component in the diagram to ask the Architect about it.
                </p>
                <C4GraphSVG
                  containers={activeArch.containers}
                  edges={activeArch.edges}
                  onSelectContainer={(elementId, elementName) =>
                    onQuoteToArchitect(`About component ${elementName}: `, {
                      type: "architecture_element",
                      value: {
                        change_id: card.change_id,
                        element_id: elementId,
                        element_name: elementName,
                      },
                    })
                  }
                />
                {activeArch.tools.length > 0 ? (
                  <div className="highbay-arch-tools">
                    <strong>Tools &amp; guardrails ({activeArch.tools.length})</strong>
                    <ul className="highbay-compact-list">
                      {activeArch.tools.map((tool) => (
                        <li key={tool.id}>
                          <strong>{tool.name}</strong>: {tool.description}{" "}
                          {tool.requires_confirmation ? (
                            <Badge variant="warning">Requires confirmation</Badge>
                          ) : null}
                          {tool.bounded_result ? (
                            <Badge variant="outline">Bounded result</Badge>
                          ) : null}
                        </li>
                      ))}
                    </ul>
                  </div>
                ) : null}
              </>
            )}
          </div>
        </details>
      </section>

      {/* Section 3: What it will do (Journeys) */}
      {journeys.length > 0 ? (
        <section
          id="highbay-journeys-section"
          className="highbay-plan-section"
          aria-labelledby="highbay-journeys-heading"
        >
          <div className="highbay-section-header">
            <h3
              id="highbay-journeys-heading"
              className="highbay-section-heading"
              tabIndex={-1}
            >
              What it will do
            </h3>
            <span className="highbay-muted">
              {journeys.length} {journeys.length === 1 ? "journey" : "journeys"}
            </span>
          </div>

          <div className="highbay-journey-list">
            {journeys.map(({ storyName, actorTitles, flow }, idx) => {
              const flowMapKey = storyName + "::" + flow.key;
              const diffTag = diffMaps.flowStatus.get(flowMapKey);
              const scenarioResult = scenarioByFlowKey.get(flowMapKey);
              return (
                <details
                  key={flowMapKey}
                  id={"highbay-journey-" + flow.key}
                  className="highbay-journey-card"
                  open={idx === 0}
                  data-diff-item={diffTag !== undefined ? "true" : undefined}
                >
                  <summary className="highbay-journey-summary">
                    <span className="highbay-journey-summary-main">
                      <strong className="highbay-journey-title">{flow.title}</strong>
                      <span className="highbay-journey-preview">
                        {summarizeJourneyHeader(flow)}
                      </span>
                    </span>
                    <span className="highbay-journey-badges">
                      {diffTag !== undefined ? (
                        <Badge variant="accent">
                          {diffTag === "new" ? "New" : "Updated"}
                        </Badge>
                      ) : null}
                      {!flow.complete ? (
                        <Badge variant="warning">Won&apos;t be tested</Badge>
                      ) : null}
                      {scenarioOutcomeBadge(scenarioResult)}
                    </span>
                  </summary>

                  <div className="highbay-journey-body">
                    {flow.description !== undefined && flow.description !== "" ? (
                      <p className="highbay-muted">{flow.description}</p>
                    ) : null}
                    {flow.questions.length > 0 ? (
                      <Alert variant="warning" className="highbay-inline-alert">
                        <strong>Open journey questions:</strong>
                        <ul className="highbay-compact-list">
                          {flow.questions.map((q) => (
                            <li key={q.key}>
                              <strong>{q.prompt}</strong>
                              {q.options.length > 0 ? " (" + q.options.join(" / ") + ")" : ""}
                            </li>
                          ))}
                        </ul>
                      </Alert>
                    ) : null}
                    <ol className="highbay-journey-steps" role="list">
                      {flow.steps.map((step) => {
                        const actorName = actorTitles.get(step.actor_key) ?? step.actor_key;
                        return (
                          <li key={step.key} className="highbay-journey-step">
                            <Badge variant={step.kind === "outcome" ? "success" : "outline"}>
                              {actorName}
                            </Badge>
                            <div className="highbay-journey-step-copy">
                              <span>{step.summary}</span>
                              {step.description !== undefined && step.description !== "" ? (
                                <span className="highbay-muted"> — {step.description}</span>
                              ) : null}
                              {step.questions.length > 0 ? (
                                <ul className="highbay-compact-list highbay-muted">
                                  {step.questions.map((q) => (
                                    <li key={q.key}>
                                      Open question: <strong>{q.prompt}</strong>
                                      {q.options.length > 0
                                        ? " (" + q.options.join(" / ") + ")"
                                        : ""}
                                    </li>
                                  ))}
                                </ul>
                              ) : null}
                            </div>
                          </li>
                        );
                      })}
                    </ol>
                    <div className="highbay-journey-actions">
                      <Button
                        variant="ghost"
                        disabled={disabled}
                        onClick={() =>
                          onQuoteToArchitect(`In journey “${flow.title}”: `, {
                            type: "story_flow",
                            value: {
                              change_id: card.change_id,
                              story: storyName,
                              flow_key: flow.key,
                            },
                          })
                        }
                      >
                        Change…
                      </Button>
                    </div>
                  </div>
                </details>
              );
            })}
          </div>
        </section>
      ) : null}

      {/* Section 4: Examples */}
      <section
        id="highbay-examples-section"
        className="highbay-plan-section"
        aria-labelledby="highbay-examples-heading"
      >
        <div className="highbay-section-header">
          <h3
            id="highbay-examples-heading"
            className="highbay-section-heading"
            tabIndex={-1}
          >
            Examples
          </h3>
          <div className="highbay-toolbar-actions">
            <span className="highbay-muted">
              {activeExamples.length} {activeExamples.length === 1 ? "example" : "examples"}
            </span>
            {showAgreeBar ? (
              <Button
                id="highbay-add-example"
                variant="ghost"
                disabled={disabled || confirmBusy}
                onClick={() => {
                  const nextNum = String(activeExamples.length + 1).padStart(2, "0");
                  const newId = "check_" + nextNum + "_" + String(Date.now()).slice(-4);
                  setActiveExamples([
                    ...activeExamples,
                    {
                      id: newId,
                      scenario: "",
                      input_summary: "",
                      expected_outcome: "",
                      verification_kind: "deterministic",
                    },
                  ]);
                  setEditingExampleIds((prev) => ({ ...prev, [newId]: true }));
                }}
              >
                + Add example
              </Button>
            ) : null}
          </div>
        </div>

        <ol className="highbay-example-list" role="list">
          {activeExamples.map((ex, idx) => {
            const diffTag = diffMaps.exampleStatus.get(ex.id);
            const isEditing = Boolean(editingExampleIds[ex.id]);
            const claimingTests = coverageByExampleId.get(ex.id);
            return (
              <li
                key={ex.id}
                id={"highbay-example-" + ex.id}
                className="highbay-example-row"
                data-diff-item={diffTag !== undefined ? "true" : undefined}
              >
                <div className="highbay-example-top">
                  <div className="highbay-example-title-group">
                    <strong className="highbay-example-scenario">
                      {ex.scenario.trim() !== "" ? ex.scenario : "Untitled example"}
                    </strong>
                    {diffTag !== undefined ? (
                      <Badge variant="accent">
                        {diffTag === "new" ? "New" : "Updated"}
                      </Badge>
                    ) : null}
                    {ex.verification_kind === "model_judged" ? (
                      <Badge variant="outline">Judged by AI</Badge>
                    ) : null}
                  </div>
                  <div className="highbay-example-actions">
                    {showAgreeBar ? (
                      <Button
                        id={"highbay-edit-example-" + ex.id}
                        variant="ghost"
                        disabled={confirmBusy}
                        onClick={() =>
                          setEditingExampleIds((prev) => ({ ...prev, [ex.id]: !prev[ex.id] }))
                        }
                      >
                        {isEditing ? "Done" : "Edit"}
                      </Button>
                    ) : null}
                    <Button
                      variant="ghost"
                      disabled={disabled}
                      onClick={() =>
                        onQuoteToArchitect(`For example “${ex.scenario}”: `, {
                          type: "refine_change",
                          value: {
                            change_id: card.change_id,
                            request_revision: activeRevision,
                          },
                        })
                      }
                    >
                      Change…
                    </Button>
                  </div>
                </div>

                {isEditing ? (
                  <div className="highbay-example-editor">
                    <label className="highbay-field-label">
                      Scenario
                      <input
                        type="text"
                        className="highbay-input"
                        data-example-id={ex.id}
                        data-field="scenario"
                        placeholder="e.g. Urgent item arrives during quiet hours"
                        value={ex.scenario}
                        disabled={confirmBusy}
                        onInput={(event) => {
                          const next = [...activeExamples];
                          next[idx] = { ...ex, scenario: event.currentTarget.value };
                          setActiveExamples(next);
                        }}
                        onChange={(event) => {
                          const next = [...activeExamples];
                          next[idx] = { ...ex, scenario: event.currentTarget.value };
                          setActiveExamples(next);
                        }}
                      />
                    </label>
                    <label className="highbay-field-label">
                      When (input)
                      <input
                        type="text"
                        className="highbay-input"
                        data-example-id={ex.id}
                        data-field="input_summary"
                        placeholder="e.g. Reminder arrives at 11:30 p.m. marked urgent"
                        value={ex.input_summary}
                        disabled={confirmBusy}
                        onInput={(event) => {
                          const next = [...activeExamples];
                          next[idx] = { ...ex, input_summary: event.currentTarget.value };
                          setActiveExamples(next);
                        }}
                        onChange={(event) => {
                          const next = [...activeExamples];
                          next[idx] = { ...ex, input_summary: event.currentTarget.value };
                          setActiveExamples(next);
                        }}
                      />
                    </label>
                    <label className="highbay-field-label">
                      Expected outcome
                      <input
                        type="text"
                        className="highbay-input"
                        data-example-id={ex.id}
                        data-field="expected_outcome"
                        placeholder="e.g. Held silently until the 7:00 a.m. morning summary"
                        value={ex.expected_outcome}
                        disabled={confirmBusy}
                        onInput={(event) => {
                          const next = [...activeExamples];
                          next[idx] = { ...ex, expected_outcome: event.currentTarget.value };
                          setActiveExamples(next);
                        }}
                        onChange={(event) => {
                          const next = [...activeExamples];
                          next[idx] = { ...ex, expected_outcome: event.currentTarget.value };
                          setActiveExamples(next);
                        }}
                      />
                    </label>
                    {activeExamples.length > 1 ? (
                      <div>
                        <Button
                          variant="ghost"
                          disabled={confirmBusy}
                          onClick={() =>
                            setActiveExamples(activeExamples.filter((_, i) => i !== idx))
                          }
                        >
                          Remove example
                        </Button>
                      </div>
                    ) : null}
                  </div>
                ) : (
                  <p className="highbay-example-io">
                    <span>{ex.input_summary}</span>
                    <span className="highbay-example-arrow" aria-hidden="true">
                      {" → "}
                    </span>
                    <strong>{ex.expected_outcome}</strong>
                  </p>
                )}

                {coverageStatements.length > 0 ? (
                  <p className="highbay-example-coverage highbay-muted">
                    {claimingTests !== undefined && claimingTests.length > 0
                      ? "Stated test coverage: " + claimingTests.join(", ")
                      : "No test claims this example"}
                  </p>
                ) : null}
              </li>
            );
          })}
        </ol>
      </section>

      {/* Section 5: Keeps working (hidden when empty) */}
      {activePreserved.length > 0 ? (
        <section
          id="highbay-preserved-section"
          className="highbay-plan-section"
          aria-labelledby="highbay-preserved-heading"
        >
          <h3
            id="highbay-preserved-heading"
            className="highbay-section-heading"
            tabIndex={-1}
          >
            Keeps working
          </h3>
          <ul className="highbay-preserved-list">
            {activePreserved.map((behavior, idx) => (
              <li key={String(idx)}>{behavior}</li>
            ))}
          </ul>
        </section>
      ) : null}
    </>
  );

  return (
    <div ref={rootRef} className="highbay-plan-document" id="highbay-plan-document">
      {/* Summary & Original Request */}
      <header className="highbay-change-hero">
        <div className="highbay-change-hero-top">
          <h2 id="highbay-change-title" className="highbay-change-title">
            {heroTitle}
          </h2>
          {heroStatusBadge}
        </div>
        {heroDetails !== "" ? (
          <p id="highbay-change-summary" className="highbay-change-summary">
            {heroDetails}
          </p>
        ) : null}
        {!isBuildingView ? (
          <details className="highbay-disclosure highbay-prompt-disclosure">
            <summary>What you asked for</summary>
            <p className="highbay-prompt-body">{activePrompt}</p>
          </details>
        ) : null}
      </header>

      {/* Sticky Top Plan Bar: Mode Tabs (when confirmed) + Section Nav + Decision Cluster */}
      <div ref={stickyBarRef} className="highbay-plan-bar-sticky">
        <div id="highbay-plan-bar" className="highbay-plan-bar">
          <div className="highbay-plan-bar-main">
            {isConfirmedCard ? (
              <div
                id="highbay-confirmed-mode-tabs"
                className="highbay-mode-tabs"
                role="tablist"
                aria-label="Change view"
                onKeyDown={(event) => {
                  if (
                    event.key !== "ArrowLeft" &&
                    event.key !== "ArrowRight" &&
                    event.key !== "Home" &&
                    event.key !== "End"
                  ) {
                    return;
                  }
                  event.preventDefault();
                  const nextMode: "building" | "plan" =
                    event.key === "Home"
                      ? "building"
                      : event.key === "End"
                      ? "plan"
                      : isBuildingView
                      ? "plan"
                      : "building";
                  onSelectConfirmedMode?.(nextMode);
                  const targetId =
                    nextMode === "building" ? "highbay-mode-building" : "highbay-mode-plan";
                  const tabEl = document.getElementById(targetId);
                  tabEl?.focus({ preventScroll: true });
                  if (typeof tabEl?.scrollIntoView === "function") {
                    tabEl.scrollIntoView({ block: "nearest", inline: "nearest" });
                  }
                }}
              >
                <button
                  type="button"
                  role="tab"
                  id="highbay-mode-building"
                  className="highbay-mode-tab"
                  aria-selected={isBuildingView}
                  tabIndex={isBuildingView ? 0 : -1}
                  onClick={(event) => {
                    onSelectConfirmedMode?.("building");
                    event.currentTarget.scrollIntoView({ block: "nearest", inline: "nearest" });
                  }}
                >
                  <span>Building</span>
                  <span
                    className="highbay-section-nav-badge"
                    data-tone={buildingTabTone}
                  >
                    {buildingTabBadge}
                  </span>
                </button>
                <button
                  type="button"
                  role="tab"
                  id="highbay-mode-plan"
                  className="highbay-mode-tab"
                  aria-selected={!isBuildingView}
                  tabIndex={!isBuildingView ? 0 : -1}
                  onClick={(event) => {
                    onSelectConfirmedMode?.("plan");
                    event.currentTarget.scrollIntoView({ block: "nearest", inline: "nearest" });
                  }}
                >
                  <span>{proposal !== undefined ? "Plan & update" : "Agreed plan"}</span>
                  {proposal !== undefined ? (
                    <span className="highbay-section-nav-badge" data-tone="accent">
                      Update
                    </span>
                  ) : dirty ? (
                    <span className="highbay-section-nav-badge" data-tone="accent">
                      Edited
                    </span>
                  ) : null}
                </button>
              </div>
            ) : null}

            {!isBuildingView ? (
              <nav
                ref={sectionNavRef}
                id="highbay-section-nav"
                className="highbay-section-nav"
                aria-label="Plan sections"
              >
                {sectionItems.map((item) => {
                  const isActive = resolvedActiveSectionId === item.id;
                  return (
                    <a
                      key={item.id}
                      href={"#" + item.id}
                      className="highbay-section-nav-link"
                      aria-current={isActive ? "true" : "false"}
                      onClick={(event) => handleSelectSection(event, item)}
                    >
                      {item.isArchitecture ? (
                        <svg
                          className="highbay-section-nav-icon"
                          viewBox="0 0 16 16"
                          width="13"
                          height="13"
                          fill="none"
                          stroke="currentColor"
                          strokeWidth="1.6"
                          strokeLinecap="round"
                          strokeLinejoin="round"
                          aria-hidden="true"
                        >
                          <rect x="1.5" y="2" width="4.5" height="4" rx="1" />
                          <rect x="10" y="2" width="4.5" height="4" rx="1" />
                          <rect x="5.75" y="10" width="4.5" height="4" rx="1" />
                          <path d="M6 4h4M3.75 6v2.25c0 .5.4.9.9.9h1.1M12.25 6v2.25c0 .5-.4.9-.9.9h-1.1" />
                        </svg>
                      ) : null}
                      <span>{item.label}</span>
                      {item.updating ? (
                        <span className="highbay-inline-spinner" aria-hidden="true" />
                      ) : item.badge !== null ? (
                        <span
                          className="highbay-section-nav-badge"
                          data-tone={item.badgeTone}
                        >
                          {item.badge}
                        </span>
                      ) : null}
                    </a>
                  );
                })}
              </nav>
            ) : proposal !== undefined ? (
              <div className="highbay-toolbar-actions">
                <Button
                  id="highbay-building-review-proposal"
                  variant="secondary"
                  disabled={disabled}
                  onClick={() => onSelectConfirmedMode?.("plan")}
                >
                  Review updated plan
                </Button>
              </div>
            ) : null}

            {!isBuildingView && showAgreeBar ? (
              <div id="highbay-agree-bar" className="highbay-plan-agree-cluster">
                <div className="highbay-plan-agree-status" role="status" aria-live="polite">
                  {updatingCount > 0 ? (
                    <span id="highbay-plan-status-badge" className="highbay-updating-status">
                      <span className="highbay-inline-spinner" aria-hidden="true" />
                      <strong>Updating plan…</strong>
                    </span>
                  ) : questionErrorCount > 0 ? (
                    <button
                      type="button"
                      id="highbay-plan-status-badge"
                      data-blocker-jump="true"
                      className="highbay-agree-blocker-btn"
                      data-tone="error"
                      onClick={jumpToBlockingControl}
                    >
                      <span>
                        Could not send{" "}
                        {questionErrorCount === 1 ? "1 answer" : `${questionErrorCount} answers`} —
                        Retry
                      </span>
                      <span aria-hidden="true">↓</span>
                    </button>
                  ) : unansweredCount > 0 ? (
                    <button
                      type="button"
                      id="highbay-plan-status-badge"
                      data-blocker-jump="true"
                      className="highbay-agree-blocker-btn"
                      onClick={jumpToBlockingControl}
                    >
                      <span>
                        {unansweredCount} {unansweredCount === 1 ? "question" : "questions"} left
                      </span>
                      <span aria-hidden="true">↓</span>
                    </button>
                  ) : unappliedCustomCount > 0 ? (
                    <button
                      type="button"
                      id="highbay-plan-status-badge"
                      data-blocker-jump="true"
                      className="highbay-agree-blocker-btn"
                      onClick={jumpToBlockingControl}
                    >
                      <span>Apply custom answer</span>
                      <span aria-hidden="true">↓</span>
                    </button>
                  ) : unresolvedSavedQuestion ? (
                    <button
                      type="button"
                      id="highbay-plan-status-badge"
                      data-blocker-jump="true"
                      className="highbay-agree-blocker-btn"
                      onClick={jumpToBlockingControl}
                    >
                      <span>Use or dismiss your saved answer</span>
                      <span aria-hidden="true">↓</span>
                    </button>
                  ) : !validExamples ? (
                    <button
                      type="button"
                      id="highbay-plan-status-badge"
                      data-blocker-jump="true"
                      className="highbay-agree-blocker-btn"
                      onClick={jumpToBlockingControl}
                    >
                      <span>Complete every example</span>
                      <span aria-hidden="true">↓</span>
                    </button>
                  ) : questionSyncPending ? (
                    <span id="highbay-plan-status-badge" className="highbay-muted">
                      Saving…
                    </span>
                  ) : (
                    <span id="highbay-plan-status-badge" className="highbay-ready-status">
                      ✓ Plan ready
                    </span>
                  )}
                </div>

                <div className="highbay-toolbar-actions">
                  {dirty || proposalDirty ? (
                    <Button
                      id="highbay-reset-draft"
                      variant="ghost"
                      disabled={disabled || confirmBusy || questionSyncPending}
                      onClick={activeProposal !== null ? onResetProposalDraft : onResetDraft}
                    >
                      Reset edits
                    </Button>
                  ) : null}

                  {activeProposal !== null ? (
                    <Button
                      id="highbay-adopt-proposal"
                      variant={primaryAction === "adopt_proposal" ? "primary" : "secondary"}
                      disabled={!canConfirm}
                      aria-describedby="highbay-agree-footnote"
                      onClick={() =>
                        onConfirmIntent(activeRevision, activeAnswers, activeExamples)
                      }
                    >
                      {confirmBusy
                        ? "Saving…"
                        : updatingCount > 0
                        ? "Updating plan…"
                        : "Use the new plan"}
                    </Button>
                  ) : (
                    <Button
                      id="highbay-confirm-intent"
                      variant={primaryAction === "agree" ? "primary" : "secondary"}
                      disabled={!canConfirm}
                      aria-describedby="highbay-agree-footnote"
                      onClick={() =>
                        onConfirmIntent(activeRevision, activeAnswers, activeExamples)
                      }
                    >
                      {confirmBusy
                        ? "Agreeing…"
                        : updatingCount > 0
                        ? "Updating plan…"
                        : dirty && card.status === "confirmed"
                        ? "Save agreement"
                        : "Agree"}
                    </Button>
                  )}
                </div>
              </div>
            ) : null}
          </div>

          {!isBuildingView && showAgreeBar ? (
            <p
              id="highbay-agree-footnote"
              className={
                planIsSettled ? "highbay-plan-bar-footnote" : "highbay-visually-hidden"
              }
            >
              {queueNote} Builder and Tester run code on this computer with your files and network.
            </p>
          ) : null}

          {!isBuildingView && showAgreeBar && confirmError !== null ? (
            <Alert
              id="highbay-confirm-error"
              variant="destructive"
              role="alert"
              className="highbay-plan-bar-error"
            >
              {confirmError}
            </Alert>
          ) : null}
        </div>
      </div>

      {isConfirmedCard ? (
        <>
          <div
            role="tabpanel"
            id="highbay-building-panel"
            aria-labelledby="highbay-mode-building"
            hidden={!isBuildingView}
          >
            {children}
          </div>
          <div
            role="tabpanel"
            id="highbay-plan-panel"
            aria-labelledby="highbay-mode-plan"
            hidden={isBuildingView}
          >
            {!isBuildingView ? planBodyContent : null}
          </div>
        </>
      ) : (
        planBodyContent
      )}
    </div>
  );
}
