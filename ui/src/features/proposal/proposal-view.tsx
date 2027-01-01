// The Design studio keeps every proposal tab, inline decision stepper, live
// option-impact preview, flow lane, and agreement action on one non-morphing surface.
import React, { useCallback, useContext, useId, useLayoutEffect, useReducer, useRef, useState } from "react";
import {
  Button, DesignDiagram, DesignNoteSwitchSlot, DesignStudioHeader, DetailPane, EarlierCorrectionDrafts, FlowStepLane, Icon, isReturningToDesignReading, Ledger, LedgerRow, LinkButton,
  PillSwitch, RowRequest, SplitPane, StageLead, StageRail, TechnicalDetails, WorkspaceLink, WorkspaceReloadContext, WorkspaceStage,
  useNarrowViewport, workspaceWriteAvailability,
  type QuestionDraft,
  type DocumentEdits,
} from "../../ui";
import { matchesCorrectionRow, proposalRefreshDraftKey, rowCorrection, type CorrectionRow, type CorrectionTarget, type CorrectionVersion } from "../../domain/corrections";
import { isCurrentUpdate } from "../../domain/design-note";
import { designNoteSaveNotice, type PendingDesignNoteAttempt } from "../../domain/design-note-storage";
import { flowTitleQualifiers } from "../../domain/flow-titles";
import { designChangePosition, designPath, diagramChanges, formatChangedDocTitle, hasDesignComparison, highlightedPath } from "../../domain/design-path";
import { changeRevisionKey, type AnswerReceiptAddress, type DesignPosition, type WalkPosition, type WorkspaceAddress } from "../../domain/journey";
import {
  carryProposalAnswer, discardProposalAnswer, editProposalAnswer, hasProposalAnswerDraft, proposalAnswerEditTarget, proposalAnswerSource,
  proposalAnswerDiscardChanged, proposalAnswerSaveNotice, proposalDecisionStorageKey, readProposalAnswer, saveProposalAnswerOutcome,
  type ProposalAnswerDraft, type ProposalAnswerEdit, type StoredProposalAnswer, type SubmittedAnswerDraft,
} from "../../domain/proposal-answer-storage";
import { agreementBlockerPersonText, formatBranchLabel, onlyReviewHolds } from "../../domain/roles";
import { isAnswerChangeConflict } from "../../types";
import type {
  AcceptedDecisionAnswer, AnswerChangeConflict, ChangeCard, DecisionSubmission, DesignUpdate, ProposedRevision, StudioFlow, StudioSnapshot, RevisionOption,
} from "../../types";
import { replyUnconfirmed, type Outcome } from "../../transport";
import { savedUpdateAnswers, type DesignNoteDraft, type WorkspaceActionAvailability } from "../../workspace-route";
import {
  DecisionImpactRail, DecisionStepper, answerPostsToChannel, focusQuestionAfterDiscard, nextUnansweredDecisionKey,
  proposalQuestions, type ProposalQuestionItem,
} from "./decision-stepper";
import { ProposalAgreement, ProposalDesignChecks, type ProposalAgreementProps } from "./proposal-agreement";
import { architectureOnlyAgreementBlocker } from "./proposal-architecture";
import { ProposalCarriedAnswers } from "./proposal-carried-answers";
import {
  ActiveOverviewRequest, hasProposalAssumption, ProposalFlows, ProposalPreview, ProposalWalkLink,
  useProposalOverviewReveal,
} from "./proposal-preview";
import { ProposalReviewRecovery, type ProposalReviewRecoveryProps } from "./proposal-review-recovery";
import { ReviewRecordContent, reviewRecordSubtitle } from "./review-record";
import { finishInlineAnswer, proposalAnswerDrafts, type ReadInlineAnswerDrafts } from "./proposal-answer-drafts";
import { AnswerReceipt, ReceiptEditorActions, ReceiptEditorNotice, proposalAnswerReview, receiptChoiceSelected,
  reviewSavedAnswerNotice, savedReceiptChoices, useAnswerEditorFocus, type ReceiptDraftActions } from "./answer-receipt";
import type { SavedAnswerReply } from "./saved-answer-reply";
import { UnsentAnswer } from "./unsent-answer";
import { useDeclineProposal, type DeclineProposal } from "./proposal-decline";
import { AnswerRecoveryNotice, useAnswerRecovery } from "./proposal-answer-recovery";
import { ProposalAnswersDetail, ProposalAssumptionsDetail } from "./proposal-reading-details";

// OpenDesignAction pairs a design version's visible name with its navigation.
interface OpenDesignAction {
  label: string;
  open: () => void;
}

interface AnswerEdit {
  scope: string;
  // Without a key the person closed the editor for this receipt.
  key?: string;
  previous?: AcceptedDecisionAnswer;
  later?: DecisionSubmission;
  error?: string;
  keptNewerDraft?: boolean;
}

interface ProposalViewProps {
  draftScope: string;
  showEarlierDrafts: boolean;
  changeID: string;
  revision: ChangeCard | ProposedRevision;
  snapshot: StudioSnapshot;
  // documentEdits reads the edits the design document view shows in place of
  // this snapshot's text, so a check location never names a moved section.
  documentEdits: DocumentEdits | undefined;
  decisionKey: string | undefined;
  receipt: AnswerReceiptAddress | undefined;
  receiptUpdate: DesignUpdate | undefined;
  designUpdates: readonly DesignUpdate[];
  questionsToAnswer: ReadonlySet<string>;
  deferred: boolean;
  original: React.ReactNode;
  feedback?: React.ReactNode;
  editableFeedback?: boolean;
  architectWork?: React.ReactNode;
  architectSummary?: React.ReactNode; updateNotice?: React.ReactNode; commitStart?: React.ReactNode;
  receiptDrafts?: ReceiptDraftActions;
  designUpdatesAction?: React.ReactNode;
  boundary?: React.ReactNode;
  privateSources?: React.ReactNode;
  availability: WorkspaceActionAvailability;
  error: React.ReactNode;
  // errorDetails is a server's own output for error, behind Technical details.
  errorDetails?: string;
  draft: StoredProposalAnswer;
  observeInlineDrafts?: (read: ReadInlineAnswerDrafts) => () => void;
  activeNote: DesignNoteDraft | null;
  sendingNote: boolean;
  onDraft: (draft: QuestionDraft, question: string, source?: SubmittedAnswerDraft) => StoredProposalAnswer | undefined;
  onSendUnsentAnswer: React.ComponentProps<typeof UnsentAnswer>["onSend"];
  onRecoverMessage: (opener: HTMLButtonElement) => void;
  openCurrent?: OpenDesignAction;
  onOpenAgreed?: () => void;
  agreement: ProposalAgreementProps;
  prominentAgreement?: boolean;
  reviewRecovery?: Omit<ProposalReviewRecoveryProps, "changeID" | "revision" | "secondary">;
  walkFlows: StudioFlow[];
  walkAddress: (position: WalkPosition) => WorkspaceAddress;
  designAddress: (position: DesignPosition) => WorkspaceAddress;
  // overviewAddress opens this proposal itself, on the version the view shows.
  overviewAddress: WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress, comparisonRevision?: string) => void;
  onOpenChannel?: () => void;
  onDecision: (key: string | undefined) => void;
  reviewOpen: boolean;
  onToggleReview: () => void;
  onCloseReview: (changeID: string, revision: string) => void;
  onAnswer: (question: ProposalQuestionItem, answer: DecisionSubmission["answer"], nextDecision: string | undefined, draft: SubmittedAnswerDraft) =>
    Promise<Outcome<unknown> | undefined>;
  onChangeAnswer: (updateID: string, previous: AcceptedDecisionAnswer, answer: DecisionSubmission, draft: SubmittedAnswerDraft) =>
    Promise<Outcome<DesignUpdate> | undefined>;
  onCheckSavedAnswer: (answer: DecisionSubmission, draft: SubmittedAnswerDraft, updateID?: string, previous?: AcceptedDecisionAnswer) =>
    Promise<SavedAnswerReply>;
  onDefer?: { run: () => void; leavesNeedsYou: boolean };
  replacingBuild: boolean;
  decline?: DeclineProposal;
  onCorrect: (row: CorrectionRow) => void;
  onDraftNote: (words: string) => void;
  onCancelNote: (action?: "confirm" | "keep") => boolean | void;
  onSendNote: (options?: { attempt?: PendingDesignNoteAttempt; allowUnbacked?: boolean }) => void;
  onDismissNoteAttempt?: (attempt: PendingDesignNoteAttempt) => void;
  onCancelUnbackedNote?: () => void;
  onOpenHistory?: (returnTo?: string, opener?: HTMLElement) => void;
}

// ProposalView presents the owner's evaluated facts and gate on one unified
// tabbed Design studio without morphing between separate page layouts.
export function ProposalView({
  draftScope, showEarlierDrafts, changeID, revision, snapshot, documentEdits, decisionKey, receipt, receiptUpdate, designUpdates,
  questionsToAnswer, deferred, original, feedback, editableFeedback = true,
  updateNotice, commitStart, receiptDrafts, designUpdatesAction, boundary, privateSources, architectWork, architectSummary,
  availability, error, errorDetails, draft, observeInlineDrafts, activeNote, sendingNote, onDraft, onSendUnsentAnswer, onRecoverMessage, openCurrent, onOpenAgreed,
  agreement, prominentAgreement = true, reviewRecovery, walkFlows, walkAddress, designAddress, overviewAddress, onNavigate, onOpenChannel,
  onDecision, reviewOpen, onToggleReview, onCloseReview, onAnswer, onChangeAnswer, onCheckSavedAnswer, onDefer, replacingBuild, decline,
  onCorrect, onDraftNote, onCancelNote, onSendNote, onDismissNoteAttempt, onCancelUnbackedNote, onOpenHistory,
}: ProposalViewProps) {
  const disabled = availability !== "available";
  const requiresReload = useContext(WorkspaceReloadContext) !== undefined;
  const writes = workspaceWriteAvailability(availability, requiresReload);
  // The one reading detail open beside the work, if any. Each detail link
  // toggles its kind; the rail pane replaces the rail's own content. The
  // review record is not local state: reviewOpen is lifted to the stage body
  // so the same record stays open over Architecture after a tab switch.
  const readingKey = changeRevisionKey({ change_id: changeID, request_revision: revision.request_revision });
  const { action: declineAction, dialog: declineDialog, notice: declineNotice } = useDeclineProposal(
    decline, readingKey, replacingBuild ?? false, designUpdates.some(isCurrentUpdate), availability, writes,
  );
  const activeProposalTarget = activeNote !== null && activeNote.changeID === changeID &&
    activeNote.context.kind === "proposal_feedback" && activeNote.context.revision === revision.request_revision
    ? activeNote.context.target : undefined;
  const [openDetail, setDetail] = useState<{
    kind: "request" | "answers" | "assumptions" | "checks";
    opener?: HTMLButtonElement;
  } | undefined>(() => (!reviewOpen && hasProposalAssumption(snapshot, activeProposalTarget) && !isReturningToDesignReading(readingKey)
    ? { kind: "assumptions" } : undefined));
  const detail = openDetail?.kind;
  const reviewOpener = useRef<HTMLButtonElement>(null);
  const showDetail = (kind: NonNullable<typeof detail>, opener: HTMLButtonElement) => {
    onCloseReview(changeID, revision.request_revision);
    setDetail({ kind, opener });
  };
  const toggleDetail = (kind: NonNullable<typeof detail>, opener: HTMLButtonElement) => {
    if (detail === kind) setDetail(undefined);
    else showDetail(kind, opener);
  };
  // Opening the review record clears the local detail, so closing the
  // review returns to the rail instead of resurrecting the detail that
  // was open under it. Closing the review leaves detail alone.
  const toggleReview = (event: React.MouseEvent<HTMLButtonElement>) => {
    if (!reviewOpen) {
      reviewOpener.current = event.currentTarget;
      setDetail(undefined);
    }
    onToggleReview();
  };
  const [inlineDrafts, setInlineDrafts] = useState<Record<string, StoredProposalAnswer>>({});
  const [answerEdit, setAnswerEdit] = useState<AnswerEdit>();
  const { feedback: answerFeedback, setFeedback: setAnswerFeedback, check: readAnswer } = useAnswerRecovery();
  const [preview, setPreview] = useState<{ decision: string; option: string; outgrewRail?: boolean }>();
  const previewTriggerRef = useRef<HTMLButtonElement | null>(null);
  const answerField = useRef<HTMLTextAreaElement>(null);
  // Keep the desktop preview beside the answer. At the layout change, stop
  // previewing if the person has returned to the answer field so the narrow
  // view never opens a modal over their editor.
  const keepEditingOnNarrow = useCallback((narrow: boolean) => {
    const editor = answerField.current;
    if (narrow && editor !== null && editor.ownerDocument.activeElement === editor) {
      setPreview(undefined);
    }
    // A wider window may have room for the preview in the rail again.
    if (!narrow) setPreview((current) => current && { ...current, outgrewRail: false });
  }, []);
  const narrow = useNarrowViewport(keepEditingOnNarrow);
  // The rail can lack the space the preview needs, for example while Agents is open.
  const leaveRail = useCallback(() => {
    setPreview((current) => current && { ...current, outgrewRail: true });
  }, []);

  const submittedRequest = (
    <LinkButton variant="text" aria-pressed={detail === "request"}
      onClick={(event) => toggleDetail("request", event.currentTarget)}>
      Read your request
    </LinkButton>
  );
  const canAgree = snapshot.agreement?.state === "ready";
  const changedDocs = replacingBuild && snapshot.compared_with === "confirmed_revision"
    ? snapshot.changes.filter((change) => change.kind === "doc") : [];
  const findings = snapshot.skeptic_findings;
  const repairIDs = new Set(snapshot.agreement?.blockers
    .filter((item) => item.kind === "defect").map((item) => item.target_key));
  const repairs = findings.filter((item) => repairIDs.has(item.id));
  const reviewAction = findings.length === 0 ? undefined : (
    <LinkButton key={revision.request_revision} variant="text" aria-pressed={reviewOpen} onClick={toggleReview}>
      {findings.length} review {findings.length === 1 ? "finding" : "findings"}
    </LinkButton>
  );
  const focusedReview = decisionKey === undefined ? undefined : reviewAction;
  const editScope = JSON.stringify([revision.request_revision, receipt]);
  const questions = proposalQuestions(snapshot, revision);
  const answered = questions.filter((item) => item.answer !== undefined);
  const earlier = questions.filter((item) => item.earlier !== undefined);
  const unanswered = questions.filter((item) => questionsToAnswer.has(item.key));
  const receiptChoices = savedReceiptChoices(receipt, receiptUpdate, snapshot);
  const answerStorage = (key: string, updateID?: string) =>
    proposalDecisionStorageKey(draftScope, changeID, revision.request_revision, key, updateID);
  useLayoutEffect(() => observeInlineDrafts?.((activeChange, activeRevision) => {
    if (activeChange !== changeID || activeRevision !== revision.request_revision) return [];
    const keys = new Set(questions.flatMap(({ key }) => {
      const updateID = receiptChoices.get(key)?.updateID;
      return updateID === undefined ? [answerStorage(key)] : [answerStorage(key), answerStorage(key, updateID)];
    }));
    return Object.entries(inlineDrafts).flatMap(([key, value]) => keys.has(key) ? [{ key, value }] : []);
  }), [observeInlineDrafts, changeID, revision.request_revision, questions, receiptChoices, inlineDrafts, draftScope]);
  const loadDraft = (key: string) => inlineDrafts[key] ?? readProposalAnswer(key);
  const conflictedReceipts = [...receiptChoices.values()].filter(({ key, updateID }) => {
    if (updateID === undefined) return false;
    const saved = loadDraft(answerStorage(key, updateID));
    return saved.conflict?.decision_key === key || saved.unconfirmed === "answer";
  });
  const reopened = conflictedReceipts.length === 1 ? conflictedReceipts[0] : undefined;
  const openEdit: AnswerEdit | undefined = answerEdit?.scope === editScope ? answerEdit
    : reopened === undefined ? undefined : {
      scope: editScope, key: reopened.key, previous: loadDraft(answerStorage(reopened.key, reopened.updateID)).previous,
    };
  const { key: editingAnswer, later: laterAnswer, previous } = openEdit ?? {};
  const queueAnswerFocus = useAnswerEditorFocus(editingAnswer, receiptUpdate?.update_id);
  // The browser holds the drafts, so a card that settles one asks for a new read.
  const [, rereadDrafts] = useReducer((reads: number) => reads + 1, 0);
  const { carried, unplaced } = proposalAnswerDrafts(draftScope, changeID, revision.request_revision, showEarlierDrafts, questions);
  const stagedQuestion = questions.find((item) => {
    const key = answerStorage(item.key);
    const shown = inlineDrafts[key] ?? carried.get(item.key) ?? readProposalAnswer(key);
    return shown.saveProblem === "clear_storage" || hasProposalAnswerDraft(shown);
  });

  const nextQuestion = unanswered.find((item) => !receiptChoices.has(item.key));
  const activeQuestionKey = editingAnswer ?? (receiptChoices.size > 0
    ? questions.find(({ key }) => {
      const shown = loadDraft(answerStorage(key));
      return shown.conflict?.decision_key === key || shown.saveProblem === "clear_storage";
    })?.key ?? nextQuestion?.key
    : decisionKey ?? stagedQuestion?.key ?? nextQuestion?.key);
  const showInlineStepper = activeQuestionKey !== undefined;
  const activeQuestion = questions.find((item) => item.key === activeQuestionKey);
  const questionIdentity = JSON.stringify([changeID, revision.request_revision, activeQuestionKey]);
  const removingQuestion = activeQuestion?.removal !== undefined || activeQuestion?.earlierAnswerReview?.change === "removed";
  const comparingAgreement = showInlineStepper && activeQuestion?.agreedObligations !== undefined;
  const readAgreed = !comparingAgreement && (decisionKey === undefined || !removingQuestion) ? onOpenAgreed : undefined;
  const previewOption = preview?.decision === activeQuestionKey
    ? activeQuestion?.decision?.options.find((option) => option.label === preview?.option && (option.deltas?.length ?? 0) > 0)
    : undefined;
  const previewOpen = previewOption !== undefined;
  // The preview follows the scroll in its column. Nothing else may sit there for it to cover.
  const previewInSheet = narrow || preview?.outgrewRail === true;
  const previewBeside = previewOpen && !previewInSheet;
  const questionFlowKey = activeQuestion?.decision?.flow_key;
  const questionFlow = questionFlowKey === undefined ? undefined
    : snapshot.flows.find((item) => item.key === questionFlowKey);
  const questionIndex = unanswered.findIndex((item) => item.key === activeQuestionKey);
  const followingQuestion = questionIndex < 0 ? undefined : unanswered[questionIndex + 1];
  const skipQuestion = followingQuestion === undefined ? undefined : () => onDecision(followingQuestion.key);

  const version: CorrectionVersion = { kind: "proposal", revision: revision.request_revision };
  const qualifiers = flowTitleQualifiers(snapshot.flows, (item) => item.key);
  const flowName = (item: StudioFlow) => [item.title, qualifiers.get(item)].filter(Boolean).join(" · ");
  const assumptions = snapshot.flows.flatMap((entry) => entry.steps.flatMap((step, index) =>
    step.assumptions.map((text) => ({ text, flow: entry, step, index })),
  ));
  const blockers = snapshot.agreement?.blockers ?? [];
  const designChecks = blockers.filter((item) => item.kind === "evaluation_failed" || item.kind === "evaluation_not_run" ||
    item.kind === "architecture_evidence" ||
    item.kind === "diagnostic" || item.kind === "missing_specification" || item.kind === "missing_flow_or_example");
  const designCheckBlockers = designChecks.length === 0 ? [] : [
    ...designChecks,
    ...blockers.filter((item) => item.kind === "dependencies_unavailable"),
  ];
  const onlyEvaluation = blockers.length > 0 &&
    blockers.every(({ kind }) => kind === "evaluation_not_run" || kind === "evaluation_running" || kind === "evaluation_failed");
  // A queued edit holds Agreement and can coexist with other holds while the owner reads the proposal.
  const reviewBlockers = blockers.filter(({ kind }) => kind !== "pending_design_updates");
  const onlyReviewOrEditHolds = blockers.length > 0 &&
    (reviewBlockers.length === 0 || onlyReviewHolds(reviewBlockers));
  const readyToWalk = walkFlows.length > 0 && (canAgree || snapshot.agreement?.state === "skeptic_running" ||
    onlyEvaluation || onlyReviewOrEditHolds || agreement.admission?.message !== undefined);
  const showPreview = readyToWalk && receiptChoices.size === 0 && stagedQuestion === undefined;
  const openAssumptionsForNote = useCallback(() => {
    onCloseReview(changeID, revision.request_revision);
    setPreview(undefined);
    setDetail((current) => current?.kind === "assumptions" ? current : { kind: "assumptions" });
  }, [changeID, revision.request_revision, onCloseReview]);
  const { switchTarget, activeOffPresentationTarget } = useProposalOverviewReveal({
    changeID, revision: revision.request_revision, activeNote, snapshot, walkFlows, showPreview, decisionKey,
    hasReceipt: receipt !== undefined, hasFeedback: editableFeedback && feedback !== undefined,
    editable: editableFeedback, walkAddress, overviewAddress, onOpenAssumptions: openAssumptionsForNote, onNavigate,
  });
  // A running check is quiet progress, not a blocker item: it never joins the
  // Design checks list above.
  const runningBlocker = blockers.find(({ kind }) => kind === "evaluation_running");
  const evaluationRunning = runningBlocker !== undefined;
  const checksLabel = runningBlocker !== undefined ? agreementBlockerPersonText(runningBlocker)
    : snapshot.refresh_state === "failed" ? "Highbay couldn't check the latest draft."
    : "Agreement opens after the design checks pass.";
  const savedAnswers = new Map<string, "pending" | "applying">();
  for (const update of designUpdates) {
    if (update.status.state !== "pending" && update.status.state !== "applying") continue;
    for (const answer of savedUpdateAnswers(update)) savedAnswers.set(answer.decision_key, update.status.state);
    if (update.input.kind === "resolve_removal") savedAnswers.set(update.input.decision_key, update.status.state);
    if (update.input.kind === "resolve_question_answer") savedAnswers.set(update.input.previous.question_id, update.status.state);
    if (update.input.kind === "resolve_example_review") savedAnswers.set(update.input.previous.example_id, update.status.state);
    if (update.input.kind === "resolve_preserved_review") savedAnswers.set(update.input.previous.text, update.status.state);
  }
  const architectPending = snapshot.agreement?.blockers.flatMap((item) => {
    const state = item.target_key === undefined ? undefined : savedAnswers.get(item.target_key);
    if (item.kind === "decision" && item.target_key !== undefined && state !== undefined && !receiptChoices.has(item.target_key)) {
      const match = snapshot.decisions.find((entry) => entry.key === item.target_key);
      const status = state === "pending" ? "Saved · waiting for the Architect to pick it up" : "The Architect has taken this answer";
      return [{
        key: `${item.kind}-${item.target_key}`,
        text: match === undefined ? status : `${match.prompt} · ${status}`,
        waiting: state === "pending",
      }];
    }
    if (item.kind === "review_note") {
      const match = findings.find((entry) => entry.id === item.target_key);
      return [{
        key: `${item.kind}-${item.target_key ?? "review"}`,
        text: match !== undefined
          ? `Design review item still needs to be linked to a decision: ${match.title}`
          : "A design review item still needs to be linked to a decision.",
        waiting: false,
      }];
    }
    return [];
  }) ?? [];

  function toggleCorrection(row: CorrectionRow) {
    if (rowCorrection(activeNote, changeID, version, row.target) !== null) onCancelNote();
    else onCorrect(row);
  }

  function renderCorrectionBox(target: CorrectionTarget): React.ReactNode | undefined {
    const current = rowCorrection(activeNote, changeID, version, target);
    if (current === null) {
      return switchTarget !== null && editableFeedback && matchesCorrectionRow(switchTarget, changeID, version, target)
        ? <DesignNoteSwitchSlot targetKey={switchTarget.key} /> : undefined;
    }
    return (
      <RowRequest
        key={current.key}
        editorKey={current.key}
        intent="request"
        words={current.words}
        saving={sendingNote} availability={editableFeedback ? availability : "unavailable"}
        error={current.error} errorHint={current.errorHint} saveNotice={designNoteSaveNotice(current)}
        closeGuard={current.closeGuard} closePromptTick={current.closePromptTick}
        pendingAttempts={current.pendingAttempts} unbackedConfirm={current.unbackedConfirm}
        onWords={onDraftNote}
        onCancel={onCancelNote}
        onSend={() => onSendNote()}
        onRetryAttempt={(attempt) => onSendNote({ attempt })}
        onDismissAttempt={onDismissNoteAttempt}
        onSendUnbacked={() => onSendNote({ allowUnbacked: true })}
        onCancelUnbacked={onCancelUnbackedNote}
        onOpenHistory={onOpenHistory === undefined ? undefined : (opener) => onOpenHistory("your draft", opener)}
      />
    );
  }

  const closePreview = () => {
    setPreview(undefined);
    const restoreTriggerFocus = () => {
      const trigger = previewTriggerRef.current;
      if (trigger === null || !trigger.isConnected) return;
      trigger.focus({ preventScroll: true });
      trigger.scrollIntoView({ block: "nearest" });
    };
    // Focus immediately on desktop so closing the inline rail never drops focus
    // to body for a frame, and re-apply on the next frame after a mobile modal
    // sheet closes its top-layer <dialog>.
    if (document.querySelector("dialog[open]") === null) restoreTriggerFocus();
    window.requestAnimationFrame(restoreTriggerFocus);
  };
  function openPreview(option: RevisionOption, trigger: HTMLButtonElement) {
    if (activeQuestionKey === undefined) return;
    if (previewOption === option) closePreview();
    else {
      previewTriggerRef.current = trigger;
      setPreview({ decision: activeQuestionKey, option: option.label });
    }
  }
  function finishEdit(submittedFrom: Element | null = null, keptNewerDraft = false) {
    queueAnswerFocus("row", submittedFrom);
    setAnswerEdit((current) => keptNewerDraft || current === undefined || current.scope === editScope && current.key === editingAnswer
      ? { scope: editScope, keptNewerDraft } : current);
    setPreview(undefined);
  }
  function draftChoice(
    key: string, shown: StoredProposalAnswer, nextDraft: ProposalAnswerEdit, updateID?: string, earlier?: SubmittedAnswerDraft,
  ): StoredProposalAnswer {
    const storage = answerStorage(key, updateID);
    const question = questions.find((item) => item.key === key)?.text ?? shown.question;
    const saved = editProposalAnswer(proposalAnswerEditTarget(storage, shown), nextDraft, question, earlier);
    setInlineDrafts((previous) => ({ ...previous, [storage]: saved }));
    return saved;
  }
  function recordAnswerRefusal(key: string, saved: StoredProposalAnswer, conflict: AnswerChangeConflict) {
    const next = saveProposalAnswerOutcome(key, saved, { conflict });
    showSettledDraft(key, saved, next);
  }
  function showSettledDraft(key: string, shown: StoredProposalAnswer, next: StoredProposalAnswer) {
    setInlineDrafts((current) => current[key] === undefined && shown.unconfirmed !== undefined
      ? { ...current, [key]: next } : finishInlineAnswer(current, key, shown, next));
  }
  function forgetDraft(key: string, actedOn: StoredProposalAnswer) {
    setInlineDrafts((current) => finishInlineAnswer(current, key, actedOn));
  }
  function settleDraftReply(key: string, saved: StoredProposalAnswer, result: Outcome<unknown> | undefined) {
    if (result?.ok) forgetDraft(key, saved);
    else if (result !== undefined && isAnswerChangeConflict(result.body)) recordAnswerRefusal(key, saved, result.body);
    else if (result === undefined || !replyUnconfirmed(result)) {
      const next = saveProposalAnswerOutcome(key, saved, {});
      setInlineDrafts((current) => finishInlineAnswer(current, key, saved, next));
    } else if (result.body?.name === "answer_not_recorded" && "posted_message" in result.body) {
      const next = saveProposalAnswerOutcome(key, saved, { unconfirmed: "answer" });
      setInlineDrafts((current) => finishInlineAnswer(current, key, saved, next));
      setAnswerFeedback({ key, message: "Your message was posted to Project channel. Highbay couldn’t save it as the answer." });
    }
  }
  async function sendAnswer(question: ProposalQuestionItem, answer: DecisionSubmission["answer"]) {
    const attempt = { decision_key: question.key, answer };
    if (editingAnswer === question.key) {
      draftChoice(question.key, exactDraft, { ...activeDraft, attempt, previous: openEdit?.previous }, editingUpdate);
      return;
    }
    if (requiresReload) return;
    const key = answerStorage(question.key);
    const unconfirmed = answerPostsToChannel(question) && (answer.type === "custom_answer" || answer.type === "selected_option")
      ? "message" : "answer";
    setAnswerFeedback(undefined);
    const shown = question.key === activeQuestionKey ? exactDraft : loadDraft(key);
    const carriedSource = question.key === activeQuestionKey ? carriedDraft : undefined;
    const saved = draftChoice(question.key, shown, { ...(carriedSource ?? shown), attempt, unconfirmed }, undefined, carriedSource ?? shown.earlier);
    const result = await onAnswer(question, answer, nextUnansweredDecisionKey(unanswered, question.key),
      proposalAnswerSource(key, saved));
    settleDraftReply(key, saved, result);
  }
  const savedChoice = editingAnswer === undefined ? undefined : receiptChoices.get(editingAnswer);
  const editingUpdate = savedChoice?.updateID;
  const editorQuestions = savedChoice === undefined ? questions : questions.map((question) => question.key === savedChoice.key
    ? { ...question, answer: savedChoice.answer, answerStatus: undefined } : question);
  const activeDraftKey = activeQuestionKey === undefined || (decisionKey === activeQuestionKey && editingAnswer === undefined)
    ? undefined : answerStorage(activeQuestionKey, editingUpdate);
  const exactDraft = activeQuestionKey === undefined ? draft
    : activeDraftKey === undefined ? inlineDrafts[answerStorage(activeQuestionKey)] ?? draft : loadDraft(activeDraftKey);
  const carriedDraft = activeQuestionKey === undefined || editingAnswer !== undefined ||
    hasProposalAnswerDraft(exactDraft) || (activeDraftKey !== undefined && activeDraftKey in inlineDrafts)
    ? undefined : carried.get(activeQuestionKey);
  const activeDraft = carriedDraft ?? exactDraft;
  const { attempted, draftConflict, pendingAnswerConflict, changedWhileEditing, currentAnswer } =
    proposalAnswerReview(activeDraft, activeQuestionKey, editingUpdate, previous, savedChoice?.accepted);

  function keepSavedAnswer() {
    if (activeQuestionKey !== undefined && draftConflict !== undefined) {
      const key = answerStorage(activeQuestionKey, editingUpdate);
      const next = saveProposalAnswerOutcome(key, activeDraft, {});
      setInlineDrafts((current) => ({ ...current, [key]: next }));
    }
    finishEdit();
  }
  function discardDraft(key: string) {
    const source = proposalAnswerSource(carriedDraft?.key ?? key, activeDraft);
    const opener = document.activeElement;
    const focusedQuestion = editingAnswer === undefined && decisionKey === activeQuestionKey ? activeQuestion : undefined;
    const discarded = focusedQuestion === undefined ? undefined : onDraft({ choice: "", words: "" }, focusedQuestion.text, source);
    const saveProblem = focusedQuestion === undefined ? discardProposalAnswer(source)
      : discarded === undefined ? "clear_storage" : discarded.saveProblem;
    if (saveProblem !== undefined && saveProblem !== "clear_changed") {
      setInlineDrafts((current) => ({ ...current, [key]: { ...activeDraft,
        earlier: carriedDraft === undefined ? activeDraft.earlier : source, carryFailure: undefined, saveProblem } }));
      return;
    }
    forgetDraft(key, activeDraft);
    finishEdit(opener, saveProblem === "clear_changed");
    if (editingAnswer === undefined) focusQuestionAfterDiscard(questionIdentity, opener);
  }

  async function saveEditedAnswer(against: AcceptedDecisionAnswer | undefined, retryMessage = false) {
    if (disabled || requiresReload || attempted === undefined || activeQuestion === undefined || editingAnswer === undefined) return;
    if (editingUpdate !== undefined && against === undefined) return;
    if (replyNotice.recorded !== undefined ||
        activeDraft.unconfirmed !== (retryMessage ? "message" : undefined)) return;
    const submittedFrom = document.activeElement?.closest(".answer-receipt-editor") != null ? document.activeElement : null;
    if (openEdit !== undefined) setAnswerEdit(openEdit);
    const key = answerStorage(editingAnswer, editingUpdate);
    setAnswerFeedback(undefined);
    const sendsAnswer = editingUpdate === undefined || laterAnswer !== undefined;
    const unconfirmed = sendsAnswer && answerPostsToChannel(activeQuestion) &&
      (attempted.answer.type === "custom_answer" || attempted.answer.type === "selected_option") ? "message" : "answer";
    const saved = draftChoice(editingAnswer, exactDraft, { ...activeDraft, attempt: attempted, previous: against, unconfirmed }, editingUpdate);
    const submitted = proposalAnswerSource(key, saved);
    const result = sendsAnswer
      ? await onAnswer(activeQuestion, attempted.answer, undefined, submitted)
      : against === undefined ? undefined : await onChangeAnswer(editingUpdate, against, attempted, submitted);
    settleDraftReply(key, saved, result);
    if (result?.ok) {
      finishEdit(submittedFrom);
    } else if (result !== undefined && !result.ok) {
      if (isAnswerChangeConflict(result.body)) {
        queueAnswerFocus("comparison", submittedFrom);
        setAnswerEdit((current) => current?.scope !== editScope || current.key !== editingAnswer ? current
          : { ...current, error: undefined, later: undefined });
      } else if (!replyUnconfirmed(result)) {
        setAnswerEdit((current) => current?.scope !== editScope || current.key !== editingAnswer ? current
          : result.body?.name === "answer_update_started" ? { ...current, later: attempted, error: undefined }
            : { ...current, error: result.message });
      }
    }
  }

  function checkAnswer(opener: HTMLButtonElement, attempt: DecisionSubmission, shown: StoredProposalAnswer, updateID?: string) {
    if (disabled) return;
    const key = answerStorage(attempt.decision_key, updateID);
    void readAnswer(key, opener, () => onCheckSavedAnswer(attempt, proposalAnswerSource(key, shown), updateID, shown.previous), (result) => {
      if (result.kind === "saved") forgetDraft(key, shown);
      else if (result.kind === "changed") {
        queueAnswerFocus("comparison", opener);
        recordAnswerRefusal(key, shown, result.conflict);
      } else if (result.kind !== "unreadable") showSettledDraft(key, shown, saveProposalAnswerOutcome(key, shown, {}));
    });
  }

  function reviewSavedAnswer(conflict: AnswerChangeConflict) {
    const { decision_key: key, update_id: updateID } = conflict;
    const nextReceipt: AnswerReceiptAddress = { kind: "update", updateID };
    const editorKey = answerStorage(key, editingUpdate);
    const source = proposalAnswerSource(carriedDraft?.key ?? editorKey, activeDraft);
    const draft = { ...activeDraft, earlier: carriedDraft === undefined ? activeDraft.earlier : source };
    const destination = answerStorage(key, updateID);
    const next = carryProposalAnswer(draft, source, destination, conflict, activeQuestion?.text);
    if (!next.carried) { setInlineDrafts((current) => ({ ...current, [editorKey]: next.draft })); return; }
    forgetDraft(editorKey, activeDraft);
    setInlineDrafts((drafts) => ({ ...drafts, [destination]: next.draft }));
    setAnswerEdit({ scope: JSON.stringify([revision.request_revision, nextReceipt]), key, previous: conflict.current_answer });
    onNavigate({ kind: "change", id: changeID, proposal: { revision: revision.request_revision, receipt: nextReceipt } });
  }
  const deferNoteID = useId();
  const reviewLater = deferred ? <span className="proposal-deferred">Kept for later</span>
    : onDefer === undefined ? undefined : (
      <div className="proposal-defer">
        <Button variant="ghost" availability={writes} aria-describedby={deferNoteID} onClick={onDefer.run}>Not now</Button>
        <p id={deferNoteID} className="proposal-agreement-note">
          {replacingBuild ? "This update stays in Build" : "This proposal stays in Work"}{onDefer.leavesNeedsYou ? " and leaves Needs you." : "."}
        </p>
      </div>
    );
  const draftSaveNotice = proposalAnswerSaveNotice(activeDraft, "page", !removingQuestion && activeDraft.words.trim() !== "");
  const pendingNotice = pendingAnswerConflict === undefined ? undefined : reviewSavedAnswerNotice({
    conflict: pendingAnswerConflict, attempt: attempted, disabled, onReview: () => reviewSavedAnswer(pendingAnswerConflict),
    draftNotice: draftSaveNotice,
    onDiscard: editingAnswer === undefined ? () => discardDraft(answerStorage(pendingAnswerConflict.decision_key)) : undefined,
  });
  function replyNoticeFor(key: string | undefined, shown: StoredProposalAnswer, attempt?: DecisionSubmission, updateID?: string, onSendAgain?: () => void) {
    const feedback = key === undefined || answerFeedback?.key !== answerStorage(key, updateID) ? undefined : answerFeedback;
    return { blocked: shown.unconfirmed !== undefined || feedback?.recorded !== undefined, recorded: feedback?.recorded,
      notice: <AnswerRecoveryNotice unconfirmed={shown.unconfirmed} feedback={feedback} attempt={attempt} disabled={disabled}
        onCheck={(opener) => { if (attempt !== undefined) checkAnswer(opener, attempt, shown, updateID); }}
        onOpenChannel={onRecoverMessage} onSendAgain={onSendAgain}
        onReview={(receipt) => onNavigate({ kind: "change", id: changeID, proposal: { revision: revision.request_revision, receipt } })} /> };
  }
  const replyNotice = replyNoticeFor(activeQuestionKey, activeDraft, attempted, editingUpdate,
    activeQuestion === undefined || attempted === undefined ? undefined : () => void (editingAnswer === undefined
      ? sendAnswer(activeQuestion, attempted.answer) : saveEditedAnswer(currentAnswer ?? previous, true)));
  const renderQuestion = (edit?: React.ComponentProps<typeof DecisionStepper>["edit"]) => showInlineStepper && activeQuestionKey !== undefined ? (
    <DecisionStepper
      questionIdentity={questionIdentity}
      snapshot={snapshot} questions={editorQuestions} activeKey={activeQuestionKey} draft={activeDraft}
      draftSaveNotice={pendingNotice === undefined ? draftSaveNotice : undefined}
      draftSource={carriedDraft === undefined ? undefined : { changeId: changeID, revision: carriedDraft.revision }}
      disabled={disabled || pendingAnswerConflict !== undefined || laterAnswer !== undefined || replyNotice.blocked}
      previewOption={previewOption} onPreview={openPreview}
      answerField={answerField} reviewLater={edit === undefined ? reviewLater : undefined}
      edit={edit} submissionNotice={pendingNotice ?? replyNotice.notice} obligationRecovery={(key) => {
        const shown = loadDraft(answerStorage(key));
        return replyNoticeFor(key, shown, shown.attempt);
      }}
      onDraft={(nextDraft) => {
        const earlier = carriedDraft ?? exactDraft.earlier;
        if (editingAnswer !== undefined) {
          draftChoice(activeQuestionKey, exactDraft, { ...activeDraft, ...nextDraft, attempt: undefined, previous }, editingUpdate, earlier);
        } else if (decisionKey === activeQuestionKey && activeQuestion !== undefined) {
          forgetDraft(answerStorage(activeQuestionKey), activeDraft);
          onDraft(nextDraft, activeQuestion.text, earlier);
        } else {
          draftChoice(activeQuestionKey, exactDraft, nextDraft, editingUpdate, earlier);
        }
      }} onAnswer={(question, answer) => void sendAnswer(question, answer)} onNavigate={onNavigate}
      onSkip={decisionKey === undefined || editingAnswer !== undefined ? undefined : skipQuestion}
      onBack={editingAnswer === undefined && decisionKey !== undefined && skipQuestion === undefined ? () => onDecision(undefined) : undefined}
      onLeaveRemoval={decisionKey === undefined ? undefined : () => onNavigate(designAddress({ kind: "overview" }))}
    />
  ) : null;
  const questionCard = editingAnswer === undefined ? renderQuestion() : null;
  const savedReceipt = receiptChoices.size === 0 ? null : (
    <AnswerReceipt draftScope={draftScope} draftRevision={revision.request_revision} key={receiptUpdate?.update_id}
      changeID={changeID} update={receiptUpdate} choices={[...receiptChoices.values()]} decisions={snapshot.decisions}
      compact={nextQuestion !== undefined} disabled={disabled} draftActions={receiptDrafts}
      editor={editingAnswer === undefined ? undefined : { key: editingAnswer, comparison: currentAnswer !== undefined,
        render: (labelledBy) => renderQuestion({
        labelledBy,
        selected: (answer) => receiptChoiceSelected(answer, attempted, currentAnswer ?? savedChoice?.accepted),
        submit: () => { if (pendingAnswerConflict === undefined) void saveEditedAnswer(currentAnswer ?? previous); },
        notice: <ReceiptEditorNotice current={currentAnswer} attempt={attempted} error={openEdit?.error}
          changed={draftConflict !== undefined || changedWhileEditing} taken={laterAnswer !== undefined} />,
        actions: <ReceiptEditorActions save={() => void saveEditedAnswer(currentAnswer ?? previous)} cancel={keepSavedAnswer}
          discard={activeDraftKey !== undefined && (hasProposalAnswerDraft(activeDraft) || activeDraft.saveProblem === "clear_storage")
            ? () => discardDraft(activeDraftKey) : undefined}
          saveDisabled={disabled || requiresReload || attempted === undefined || activeDraft.unconfirmed !== undefined ||
            replyNotice.recorded !== undefined} taken={laterAnswer !== undefined}
          replacing={currentAnswer !== undefined} pending={pendingAnswerConflict !== undefined || activeQuestion === undefined} />,
      }) }}
      onChange={(key) => {
        const choice = receiptChoices.get(key);
        const unsent = loadDraft(answerStorage(key, choice?.updateID));
        setAnswerEdit({ scope: editScope, key, previous: unsent.previous ?? (hasProposalAnswerDraft(unsent) ? undefined : choice?.accepted) });
      }} onOpenChannel={onOpenChannel} onNavigate={onNavigate} />
  );
  const receiptNotice = savedReceipt === null ? undefined : updateNotice;

  const metadataItems: React.ReactNode[] = [];
  const wholeFlowLink = (flowKey: string) => (
    <WorkspaceLink variant="accent" address={designAddress({ kind: "overview", flowKey })} onNavigate={onNavigate}>
      Read the whole flow <Icon name="arrow" />
    </WorkspaceLink>
  );
  if (earlier.length > 0 || answered.some((item) => !receiptChoices.has(item.key))) {
    metadataItems.push(
      <LinkButton key="answers" variant="text" aria-pressed={detail === "answers"}
        onClick={(event) => toggleDetail("answers", event.currentTarget)}>
        {earlier.length > 0 ? "Design decisions" : answered.length === 1 ? "1 answer" : `${answered.length} answers`}
      </LinkButton>,
    );
  }
  if (assumptions.length > 0) {
    metadataItems.push(
      <LinkButton key="assumptions" variant="text" aria-pressed={detail === "assumptions"}
        onClick={(event) => toggleDetail("assumptions", event.currentTarget)}>
        {assumptions.length === 1 ? "1 assumption" : `${assumptions.length} assumptions`}
      </LinkButton>,
    );
  }
  if (privateSources !== undefined && privateSources !== null) {
    metadataItems.push(<React.Fragment key="sources">{privateSources}</React.Fragment>);
  }

  // detailPane renders the one open reading detail in the rail place.
  // returnTo names what the rail shows behind the pane: the flow title on
  // a focused question, "your request" on the overview. Each kind has its
  // own heading focus and returns to the button that opened it.
  const detailPane = (returnTo: string): React.ReactNode => {
    const closeDetail = () => setDetail(undefined);
    if (reviewOpen) {
      return (
        <DetailPane key="review" place="rail" title="Independent review" returnTo={returnTo}
          returnFocusTo={reviewOpener.current ?? undefined}
          sub={reviewRecordSubtitle(snapshot)} onClose={() => onCloseReview(changeID, revision.request_revision)}>
          <ReviewRecordContent snapshot={snapshot} onOpenLinkedQuestion={(key) => { onCloseReview(changeID, revision.request_revision); onDecision(key); }} />
        </DetailPane>
      );
    }
    if (openDetail === undefined) return null;
    const { kind, opener } = openDetail;
    if (kind === "request") {
      return <DetailPane key={kind} place="rail" title="Your request" returnTo={returnTo}
        returnFocusTo={opener} onClose={closeDetail}>{original}</DetailPane>;
    }
    if (kind === "answers") {
      return <ProposalAnswersDetail key={kind} returnTo={returnTo} opener={opener} disabled={disabled} onClose={closeDetail}
        answered={answered} earlier={earlier} activeKey={activeQuestionKey} words={draft.words} onDecision={onDecision} onNavigate={onNavigate} />;
    }
    if (kind === "assumptions") {
      return <ProposalAssumptionsDetail key={kind} returnTo={returnTo} opener={opener} disabled={disabled} onClose={closeDetail}
        rows={assumptions.map((item) => {
          const location = `${flowName(item.flow)} · Step ${item.index + 1}: ${item.step.summary}`;
          return { text: item.text, location, row: {
            target: ["assumption", item.flow.key, item.step.key, item.text], subject: `${location}\n${item.text}`,
          } };
        })} open={(target) => rowCorrection(activeNote, changeID, version, target) !== null}
        onToggle={toggleCorrection} renderCorrection={renderCorrectionBox} />;
    }
    if (kind === "checks") {
      const changes = snapshot.dependency_changes;
      return <ProposalDesignChecks key={kind} blockers={designCheckBlockers} snapshot={snapshot} documentEdits={documentEdits}
        address={designAddress} onNavigate={onNavigate}
        onRetryDependencies={changes?.kind === "unavailable" && changes.can_retry ? agreement.onRefreshProposal : undefined}
        returnTo={returnTo} returnFocusTo={opener} onClose={closeDetail} />;
    }
    return null;
  };

  const currentRefresh = agreement?.proposalRecovery?.recovery;
  const currentRefreshDraft = currentRefresh?.kind === "request_updated_proposal"
    ? proposalRefreshDraftKey(draftScope, changeID, version.revision, currentRefresh.source) : undefined;
  const statusNotices = <>
    {commitStart}
    {declineNotice}
    {reviewRecovery === undefined ? null : (
      <ProposalReviewRecovery key={reviewRecovery.action.kind === "retry" ? reviewRecovery.action.review_id : revision.request_revision}
        changeID={changeID} revision={revision.request_revision} {...reviewRecovery}
        secondary={questionCard !== null || editingAnswer !== undefined} />
    )}
    {savedReceipt === null ? updateNotice : undefined}
    {openEdit?.keptNewerDraft ? <p className="overview-status" role="status">{proposalAnswerDiscardChanged}</p> : null}
    {snapshot.stale ? <p className="overview-status">Showing the last evaluated design.</p> : null}
    {error === null ? null : <p className="workspace-error" role="alert">{error}</p>}
    <EarlierCorrectionDrafts key={changeID} scope={draftScope} changeID={changeID} current={version} refreshDraft={currentRefreshDraft}
      onOpenHistory={onOpenHistory === undefined ? undefined : (opener) => onOpenHistory(undefined, opener)} />
    {unplaced.map(({ draft, removed }) => <UnsentAnswer key={draft.key} draft={draft}
      removed={removed} currentRevision={revision.request_revision} changeID={changeID}
      disabled={disabled} onNavigate={onNavigate} onOpenChannel={onRecoverMessage} onSend={onSendUnsentAnswer} onSettled={rereadDrafts} />)}
    {openCurrent === undefined && readAgreed === undefined && focusedReview === undefined ? null : (
      <div className="workspace-actions">
        {openCurrent === undefined ? null : <Button variant="secondary" onClick={openCurrent.open}>{openCurrent.label}</Button>}
        {readAgreed === undefined ? null : <LinkButton variant="text" onClick={readAgreed}>Read agreed design</LinkButton>}
        {focusedReview}
      </div>
    )}
    {errorDetails === undefined ? null : <TechnicalDetails output={errorDetails} />}
    {changedDocs.length === 0 ? null : <div className="workspace-actions">
      <span>Changed documents</span>
      {changedDocs.map((change) => <WorkspaceLink key={change.key}
        address={designAddress(designChangePosition(change))} onNavigate={onNavigate}>{formatChangedDocTitle(change.title)}</WorkspaceLink>)}
    </div>}
  </>;

  // Focused question view (opened from Needs you, a review finding, or editing a recorded answer).
  if (decisionKey !== undefined) {
    const focusedFlow = removingQuestion ? undefined : questionFlow;
    return (
      <WorkspaceStage layout="split" view="proposal" question>
        <StageLead>
          <h1 className="highbay-visually-hidden" tabIndex={-1}>{revision.summary}</h1>
          {statusNotices}
          {savedReceipt}
          {questionCard}
          {receiptNotice}
        </StageLead>
        {detail !== undefined || reviewOpen ? (
          <div className="dp-slot">{detailPane(previewOpen ? "the architecture impact" : focusedFlow?.title ?? "your request")}</div>
        ) : removingQuestion ? null : previewOpen || focusedFlow !== undefined ? (
          <StageRail
            title={previewOpen ? undefined : "This is about"}
            label={previewOpen ? "Architecture impact" : "This is about"}
            action={previewOpen || focusedFlow === undefined ? undefined : wholeFlowLink(focusedFlow.key)}
          >
            <DecisionImpactRail
              snapshot={snapshot}
              decision={activeQuestion?.decision}
              option={previewOption}
              questionFlow={focusedFlow}
              inSheet={previewInSheet} previewOpen={previewOpen} onLeaveRail={leaveRail}
              onClosePreview={closePreview}
              designAddress={designAddress}
              onNavigate={onNavigate}
              fallback={null}
            />
          </StageRail>
        ) : (
          <StageRail label="Your request">
            <div className="req-card">
              <h3>Your request</h3>
              {original}
            </div>
          </StageRail>
        )}
        {declineDialog}
      </WorkspaceStage>
    );
  }

  const onlyArchChoice = architectureOnlyAgreementBlocker(blockers);
  const canAgreeAfterConsent = canAgree || (onlyArchChoice !== undefined && !onlyArchChoice.skepticRunning);
  const agreementReassurance = agreement.reassurance ?? (!canAgreeAfterConsent
    ? undefined
    : replacingBuild
      ? "Keeps your working copies and commits. Highbay carries forward what still applies and checks the updated build again."
      : "The build uses this proposal and its design doc. Nothing is deployed.");
  const proposalAgreementProps: ProposalAgreementProps = agreement.architecture === undefined || feedback === undefined
    ? agreement
    : { ...agreement, architecture: { ...agreement.architecture, onRequestDesignChange: undefined } };
  const agreementBlock = <ProposalCarriedAnswers carries={revision.question_carries} decisions={snapshot.decisions}>
    {(missingCarry) => <ProposalAgreement {...proposalAgreementProps} prominent={prominentAgreement}
      blocker={missingCarry ? { message: "Reopen the proposal to review the earlier choices before Agreement." }
        : designChecks.length === 0 ? (evaluationRunning ? { message: checksLabel } : agreement.blocker)
        : { message: checksLabel, onOpenChecks: (event) => showDetail("checks", event.currentTarget) }}
      reassurance={agreementReassurance}
      walkAction={!readyToWalk ? undefined : (
        <ProposalWalkLink flows={walkFlows} comparison={snapshot.compared_with}
          walkAddress={walkAddress} onNavigate={onNavigate} />
      )}
      moreActions={(reviewLater === undefined || questionCard !== null) && declineAction === undefined ? undefined : <>
        {questionCard === null ? reviewLater : null}
        {declineAction}
      </>} />}
  </ProposalCarriedAnswers>;
  const decision = <>
    {revision.revision_note === undefined ? null : <p className="proposal-revision-note">{revision.revision_note}</p>}
    {agreementBlock}
    {feedback}
  </>;

  // Unified Design Studio header shared across walk-ready and in-progress states.
  // Show the submitted request among the reading tools when the diagram
  // occupies the other pane. In-progress views already show it in the rail.
  const studioHeader = (
    <DesignStudioHeader
      title={revision.summary}
      proposalArrival={`review:${readingKey}`}
      activeTab="overview"
      showChanges={hasDesignComparison(snapshot)}
      overviewAddress={overviewAddress}
      designAddress={designAddress}
      onNavigate={onNavigate}
      notices={statusNotices}
      actions={!showPreview && architectSummary === undefined && designUpdatesAction === undefined && reviewAction === undefined ? undefined : (
        <div className="proposal-header-tools">
          {architectSummary}
          {!showPreview && reviewAction === undefined && designUpdatesAction === undefined ? null : (
            <div className="workspace-actions">{showPreview ? submittedRequest : null}{reviewAction}{designUpdatesAction}</div>
          )}
        </div>
      )}
    />
  );

  const offPresentationRequest = activeNote !== null && activeOffPresentationTarget !== undefined
    ? <ActiveOverviewRequest subject={activeNote.subject} request={renderCorrectionBox(activeOffPresentationTarget)} /> : undefined;
  if (showPreview) {
    return (
      <WorkspaceStage layout="overview" view="proposal" readyWalk proposalReadingKey={readingKey}>
        {studioHeader}
        <ProposalPreview
          decision={decision}
          activeRequest={offPresentationRequest}
          snapshot={snapshot}
          flows={walkFlows}
          questionsToAnswer={questionsToAnswer}
          walkAddress={walkAddress}
          readingKey={readingKey}
          designAddress={designAddress}
          onNavigate={onNavigate}
          qualifiers={qualifiers}
          correction={{
            disabled,
            isOpen: (target) => rowCorrection(activeNote, changeID, version, target) !== null,
            onToggle: toggleCorrection,
            render: renderCorrectionBox,
          }}
          metadata={metadataItems}
          boundary={boundary}
          architectWork={architectWork}
          detailPane={detail === undefined && !reviewOpen ? undefined : detailPane("the diagram")}
        />
        {declineDialog}
      </WorkspaceStage>
    );
  }

  const questionRail = showInlineStepper || savedReceipt !== null;
  // A question or a submitted answer keeps its details in place as the Architect works.
  const agreementLeads = !questionRail && stagedQuestion === undefined;
  return (
    <WorkspaceStage layout="overview" view="proposal" readyWalk={false} proposalReadingKey={readingKey}>
      {studioHeader}
      <div className="proposal-split-body">
        <StageLead>
          {savedReceipt}
          {questionCard}
          {questionCard === null ? undefined : receiptNotice}
          {architectPending.length > 0 ? (
            <section className="proposal-section" role="status">
              <h2>{unanswered.length > 0 ? "Also pending before agreement" : "Pending before agreement"}</h2>
              <Ledger label="Pending Architect updates">
                {architectPending.map((item) => (
                  <LedgerRow key={item.key}>
                    <p>{item.text}</p>
                  </LedgerRow>
                ))}
              </Ledger>
              {onOpenChannel !== undefined && (receiptUpdate?.status.state !== "pending" || nextQuestion !== undefined) &&
                architectPending.some((item) => item.waiting) ? (
                <Button variant="ghost" onClick={onOpenChannel}>Ask in Project channel</Button>
              ) : null}
            </section>
          ) : null}
          {repairs.length > 0 ? (
            <section className="review-summary" aria-label="Independent review">
              <h2>Independent review</h2>
              <p className="overview-status" role="status">
                {snapshot.defects_to_recheck.length === 0
                  ? "The Architect needs to address these findings before the Skeptic can recheck them."
                  : `${agreement?.reviewStatus === "pending" || agreement?.reviewStatus === "running"
                    ? "Waiting for the Skeptic to recheck" : "The Skeptic needs to recheck"} ${snapshot.defects_to_recheck.length === 1
                    ? "one repair" : `${snapshot.defects_to_recheck.length} repairs`} before you can agree.`}
              </p>
            </section>
          ) : null}
          {agreementLeads ? decision : null}
          {metadataItems.length > 0 ? (
            <nav className="walk-foot" aria-label="Design details">{metadataItems}</nav>
          ) : null}
          {agreementLeads || receipt !== undefined ? null : feedback}
          {offPresentationRequest}
          {snapshot.flows.length > 0 ? (
            <ProposalFlows
              flows={snapshot.flows}
              qualifiers={qualifiers}
              disabled={disabled}
              isCorrectionOpen={(target) => rowCorrection(activeNote, changeID, version, target) !== null}
              onToggleCorrection={toggleCorrection}
              renderCorrectionBox={renderCorrectionBox}
            />
          ) : null}
          {boundary === undefined ? null : (
            <section className="proposal-section">
              <h2>System boundary</h2>
              <div className="surface-card">{boundary}</div>
            </section>
          )}
          {receiptNotice === undefined ? agreementLeads ? null : agreementBlock : questionCard === null ? receiptNotice : null}
          {questionRail && !previewBeside ? null : architectWork}
        </StageLead>
        {detail !== undefined || reviewOpen ? (
          <div className="dp-slot">{detailPane(previewOpen ? "the architecture impact" : questionRail && questionFlow !== undefined ? questionFlow.title : "your request")}</div>
        ) : questionRail ? (
          <StageRail
            title={previewOpen ? undefined : questionFlow === undefined ? "Your request" : "This is about"}
            label={previewOpen ? "Architecture impact" : questionFlow === undefined ? "Your request" : "This is about"}
            action={previewOpen || questionFlow === undefined ? undefined : wholeFlowLink(questionFlow.key)}
          >
            <DecisionImpactRail
              snapshot={snapshot}
              decision={activeQuestion?.decision}
              option={previewOption}
              questionFlow={questionFlow}
              inSheet={previewInSheet} previewOpen={previewOpen} onLeaveRail={leaveRail}
              onClosePreview={closePreview}
              designAddress={designAddress}
              onNavigate={onNavigate}
              fallback={original}
            />
            {previewBeside ? null : architectWork}
          </StageRail>
        ) : (
          <StageRail label="Your request">
            <div className="req-card">
              <h3>Your request</h3>
              {original}
            </div>
          </StageRail>
        )}
      </div>
      {declineDialog}
    </WorkspaceStage>
  );
}
