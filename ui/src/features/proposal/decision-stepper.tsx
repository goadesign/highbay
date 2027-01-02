// The current design question and a separate preview of each option’s effects.
import React, { useCallback, useContext, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { buildDecisionDiagramPreview, undrawnCallReason } from "../../domain/decision-deltas";
import { decisionRemovalLabel, exampleReviewLabel, preservedReviewLabel } from "../../review-labels";
import type { DesignPosition, WorkspaceAddress } from "../../domain/journey";
import { sentenceEnd } from "../../domain/roles";
import type {
  DecisionAnswerState, DecisionAssessment, DecisionRemoval, DecisionSubmission, ChangeCard, ProposedRevision, EarlierAnswerReview,
  EarlierExampleReview, EarlierPreservedReview, RecordedQuestionAnswer,
  StudioFlow, StudioSnapshot, RevisionDecision, RevisionOption,
} from "../../types";
import {
  Badge, Button, DesignDiagram, FlowTimeline, Icon, LinkButton, ModalDialog, QuestionCard, WorkspaceLink, WorkspaceReloadContext,
  type QuestionDraft,
} from "../../ui";

// nextUnansweredDecisionKey advances within the current proposal's unanswered questions.
export function nextUnansweredDecisionKey(
  unanswered: readonly { key: string }[], currentKey: string | undefined,
): string | undefined {
  const index = unanswered.findIndex((item) => item.key === currentKey);
  if (index < 0) return undefined;
  return (unanswered[index + 1] ?? unanswered.find((item) => item.key !== currentKey))?.key;
}

// focusQuestionAfterDiscard reveals the question again when a newer draft replaced the discarded one.
export function focusQuestionAfterDiscard(question: string, discardButton: Element | null) {
  const stage = discardButton?.closest<HTMLElement>('main[data-view="proposal"]');
  const readingKey = stage?.dataset.proposalReading;
  window.requestAnimationFrame(() => {
    if (document.activeElement !== document.body && document.activeElement !== discardButton) return;
    if (!stage?.isConnected || stage.dataset.proposalReading !== readingKey) return;
    questionControl(stage, question)?.focus({ preventScroll: true });
  });
}

// questionControl finds where the person answers a question, or reviews why it
// can't be answered now. The proposal's title stands in once the question left.
export function questionControl(stage: ParentNode, question: string): HTMLElement | null {
  const editor = [...stage.querySelectorAll<HTMLElement>("[data-activity-question]")]
    .find((item) => item.dataset.activityQuestion === question);
  return editor?.querySelector<HTMLElement>(
    ".ui-question-pick:not(:disabled), [data-answer-choice]:not(:disabled), textarea:not([readonly]), .answer-conflict button:not(:disabled)",
  ) ?? stage.querySelector<HTMLElement>(".design-studio-lead h1");
}

export interface ProposalQuestionItem {
  readonly key: string;
  readonly text: string;
  readonly fromFlow: boolean;
  readonly answer?: string;
  readonly answerStatus?: DecisionAnswerState["status"];
  readonly earlierAnswerReview?: EarlierAnswerReview;
  readonly agreedObligations?: {
    readonly examples: readonly EarlierExampleReview[];
    readonly preserved: readonly EarlierPreservedReview[];
  };
  readonly decision?: RevisionDecision;
  readonly removal?: DecisionRemoval;
  readonly earlier?: EarlierStanding;
  readonly ambiguity?: NonNullable<ChangeCard["ambiguities"]>[number];
}

type QuestionChoice = React.ComponentProps<typeof QuestionCard>["options"][number];

// proposalQuestions joins the saved Change Card questions and Story Decisions
// with their earlier choices and the answers already recorded on this proposal.
export function proposalQuestions(snapshot: StudioSnapshot, revision: ChangeCard | ProposedRevision): ProposalQuestionItem[] {
  const confirmedAnswers = "status" in revision ? revision.answers : undefined;
  const reviewByQuestion = new Map(revision.earlier_answer_reviews.map((review) => [review.previous.question_id, review]));
  return [
    ...snapshot.decisions.map((item) => {
      const earlier = earlierStanding(item.assessment);
      const answer = earlier === undefined
        ? snapshot.decision_answers.find((entry) => entry.decision_key === item.key) : undefined;
      return {
        key: item.key, text: item.prompt, fromFlow: true, decision: item,
        answer: answer?.answer, answerStatus: answer?.status, earlier,
      };
    }),
    ...snapshot.decision_removals.map((removal) => ({
      key: removal.decision_key, text: removal.prompt, fromFlow: true, removal,
      earlier: earlierStanding(removal.assessment),
    })),
    ...(revision.ambiguities ?? []).map((question) => ({
      key: question.id,
      text: question.question,
      fromFlow: false,
      answer: revision.pending_answers?.[question.id] ?? revision.draft_answers?.[question.id] ?? confirmedAnswers?.[question.id],
      ambiguity: question,
      earlierAnswerReview: reviewByQuestion.get(question.id),
    })),
    ...revision.earlier_answer_reviews.filter((review) => review.change === "removed").map((review) => ({
      key: review.previous.question_id, text: review.previous.question, fromFlow: false, earlierAnswerReview: review,
    })),
    ...agreedObligationsItem(revision),
  ];
}

// answerPostsToChannel reports whether answering question posts the answer
// to Project channel for the Architect (a Change Card question, sent with
// send_team_message) rather than saving it on the proposal with
// answer_decisions. The question card's audience line and the stage's
// routing both read it, so the line names the path the answer takes.
export function answerPostsToChannel(question: ProposalQuestionItem): boolean {
  return !question.fromFlow && question.earlierAnswerReview === undefined && question.agreedObligations === undefined;
}

// agreedObligationsItem is the one step for every acceptance example and
// preserved behavior this revision drops or edits, or no step when they all
// carry forward unchanged.
function agreedObligationsItem(revision: ChangeCard | ProposedRevision): ProposalQuestionItem[] {
  const examples = revision.earlier_example_reviews ?? [];
  const preserved = revision.earlier_preserved_reviews ?? [];
  const count = examples.length + preserved.length;
  if (count === 0) return [];
  return [{
    key: "earlier-agreements", fromFlow: false,
    text: `This revision changes ${count} ${count === 1 ? "thing" : "things"} you agreed to`,
    agreedObligations: { examples, preserved },
  }];
}

type EarlierStanding = Extract<DecisionAssessment["standing"], {
  kind: "settled_in_predecessor" | "decide_in_predecessor";
}>;

function earlierStanding({ standing }: DecisionAssessment): EarlierStanding | undefined {
  if (standing.kind === "settled_in_predecessor" || standing.kind === "decide_in_predecessor") return standing;
  return undefined;
}

// appliedFinalizedPromise returns the commitment the draft finalized for an
// exploratory answer, when an option with the answer's exact label is in
// draft with a concrete commitment.
export function appliedFinalizedPromise(item: ProposalQuestionItem): string | undefined {
  if (item.answer === undefined || item.decision === undefined) return undefined;
  return item.decision.options.find(
    (opt) => opt.label === item.answer && opt.in_draft && !opt.draft && opt.commitment,
  )?.commitment;
}

// EarlierDecision shows the recorded choice or opens the proposal that needs one.
export function EarlierDecision({ decisionKey, standing, implemented, onNavigate }: {
  decisionKey: string;
  standing: EarlierStanding;
  implemented?: RevisionOption;
  onNavigate: (address: WorkspaceAddress) => void;
}) {
  if (standing.kind === "settled_in_predecessor") return (
    <p className="ui-question-current">
      You chose <strong>{standing.option}</strong> in <RecordedChoiceLink choice={standing} onNavigate={onNavigate} />{sentenceEnd(standing.summary)}
      {implemented !== undefined && implemented.label !== standing.option
        ? <>{" "}This draft keeps it as <strong>{implemented.label}</strong>{sentenceEnd(implemented.label)}</> : null}
    </p>
  );
  return (
    <WorkspaceLink variant="accent" address={{
      kind: "change", id: standing.source.change_id,
      proposal: { revision: standing.source.request_revision, decision: decisionKey },
    }} onNavigate={onNavigate}><span>Decide in {standing.summary}</span><Icon name="arrow" /></WorkspaceLink>
  );
}

// RecordedChoiceLink opens the saved design that supplies the earlier agreement.
function RecordedChoiceLink({ choice, label = `“${choice.summary}”`, onNavigate }: {
  choice: Pick<RecordedQuestionAnswer, "source" | "summary">;
  label?: string;
  onNavigate: (address: WorkspaceAddress) => void;
}) {
  return <WorkspaceLink variant="accent" address={{
    kind: "change", id: choice.source.change_id,
    proposal: { revision: choice.source.request_revision, saved: true, design: { kind: "overview" } },
  }} onNavigate={onNavigate}>{label}</WorkspaceLink>;
}

// formatOptionDetail shows both the option summary and its concrete commitment
// when both exist and differ, so modeled behavior is visible before confirmation.
function formatOptionDetail(summary?: string, commitment?: string): string | undefined {
  const s = summary?.trim();
  const c = commitment?.trim();
  if (s && c && s !== c) return `${s}\n\n${c}`;
  return s || c || undefined;
}

interface DecisionStepperProps {
  snapshot: StudioSnapshot;
  questions: readonly ProposalQuestionItem[];
  questionIdentity: string;
  activeKey: string;
  draft: QuestionDraft;
  draftSaveNotice?: string;
  draftSource?: { changeId: string; revision: string };
  // answerField identifies the editor whose focus ProposalView preserves on resize.
  answerField: React.Ref<HTMLTextAreaElement>;
  edit?: React.ComponentProps<typeof QuestionCard>["edit"];
  submissionNotice?: React.ReactNode;
  obligationRecovery?: (key: string) => { notice: React.ReactNode; blocked: boolean };
  disabled: boolean;
  previewOption: RevisionOption | undefined;
  reviewLater?: React.ReactNode;
  onPreview: (option: RevisionOption, trigger: HTMLButtonElement) => void;
  onDraft: (draft: QuestionDraft) => void;
  onAnswer: (question: ProposalQuestionItem, answer: DecisionSubmission["answer"]) => void;
  onNavigate: (address: WorkspaceAddress, comparisonRevision?: string) => void;
  onSkip?: () => void;
  onBack?: () => void;
  onLeaveRemoval?: () => void;
}

// DecisionStepper sends one answer to the question the person is reading.
export function DecisionStepper({
  snapshot, questions, questionIdentity, activeKey, draft, draftSaveNotice, draftSource, answerField, edit, submissionNotice, disabled, previewOption, onPreview, reviewLater,
  obligationRecovery, onDraft, onAnswer, onNavigate, onSkip, onBack, onLeaveRemoval,
}: DecisionStepperProps) {
  const requiresReload = useContext(WorkspaceReloadContext) !== undefined;
  const cannotSend = disabled || (requiresReload && edit === undefined);
  const index = questions.findIndex((item) => item.key === activeKey);
  const active = questions[index];
  if (active === undefined) {
    return (
      <div className="decision-stepper">
        <p>This question is no longer in the proposal.</p>
        {edit?.actions ?? (onBack === undefined ? null : <Button variant="secondary" onClick={onBack}>Back to design</Button>)}
      </div>
    );
  }

  const decision = active.decision;
  const standing = decision?.assessment.standing;
  const earlierAnswer = active.earlierAnswerReview;
  if (active.earlier !== undefined) {
    const earlier = active.earlier;
    const implemented = earlier.kind === "settled_in_predecessor"
      ? decision?.options.find((option) => option.in_draft) : undefined;
    return (
      <section className="decision-stepper" aria-label="Design questions">
        <div className="ui-question-card">
          <h2 tabIndex={-1}>{active.text}</h2>
          <EarlierDecision decisionKey={active.key} standing={earlier} implemented={implemented} onNavigate={onNavigate} />
          {onBack === undefined ? null : <div className="ui-question-skip">
            <Button variant="ghost" onClick={onBack}>Back to design</Button>
          </div>}
        </div>
      </section>
    );
  }
  if (active.agreedObligations !== undefined) {
    const obligations = active.agreedObligations;
    // Every item in this step comes from the same agreed revision.
    const agreed = (obligations.examples[0] ?? obligations.preserved[0]).previous;
    // The server includes the same proposal-wide additions with each omission.
    const additions = obligations.preserved[0]?.current;
    return (
      <section className="decision-stepper" aria-label="Design questions" data-activity-question={questionIdentity}>
        <div className="ui-question-card">
          <h2 tabIndex={-1}>{active.text}</h2>
          <p className="ui-question-current" data-agreement-comparison>
            Keep an item to restore the agreed version in the next revision.{" "}
            <RecordedChoiceLink choice={agreed} label="Read agreed design"
              onNavigate={(address) => onNavigate(address, snapshot.request_revision)} />
          </p>
          {obligations.examples.map((review) => {
            const key = review.previous.example_id;
            const recovery = obligationRecovery?.(key);
            return <div className="ui-question-box" key={key} data-obligation-answer>
              <p className="ui-question-current">
                <strong>{review.previous.scenario}.</strong>{" "}
                You agreed: {review.previous.input_summary} → {review.previous.expected_outcome}.{" "}
                {review.change === "removed" ? "This proposal drops this example."
                  : <>This proposal changes it to: {review.current?.input_summary} → {review.current?.expected_outcome}.{
                    review.current?.verification_kind !== review.previous.verification_kind
                      ? " This proposal changes how it is checked." : ""}</>}
              </p>
              {recovery?.notice}
              <div className="workspace-actions">
                <Button variant="secondary" data-obligation-action disabled={cannotSend || recovery?.blocked}
                  onClick={() => onAnswer({ ...active, key },
                    { type: "resolve_example", value: { action: "keep" } })}>{exampleReviewLabel.keep}</Button>
                <Button variant="secondary" data-obligation-action disabled={cannotSend || recovery?.blocked}
                  onClick={() => onAnswer({ ...active, key },
                    { type: "resolve_example", value: { action: "accept" } })}>
                  {review.change === "removed" ? exampleReviewLabel.acceptRemoval : exampleReviewLabel.accept}
                </Button>
              </div>
            </div>;
          })}
          {additions === undefined || additions.length === 0 ? null : (
            <div className="ui-question-current ui-question-additions">
              <h3>Also in this proposal</h3>
              <ul>
                {additions.map((text, index) => <li key={`${index}:${text}`}>{text}</li>)}
              </ul>
            </div>
          )}
          {obligations.preserved.map((review) => {
            const key = review.previous.text;
            const recovery = obligationRecovery?.(key);
            return <div className="ui-question-box" key={key} data-obligation-answer>
              <p className="ui-question-current">
                <strong>This proposal drops:</strong>{" "}{review.previous.text}
              </p>
              {recovery?.notice}
              <div className="workspace-actions">
                <Button variant="secondary" data-obligation-action disabled={cannotSend || recovery?.blocked}
                  onClick={() => onAnswer({ ...active, key },
                    { type: "resolve_preserved", value: { action: "keep" } })}>{preservedReviewLabel.keep}</Button>
                <Button variant="secondary" data-obligation-action disabled={cannotSend || recovery?.blocked}
                  onClick={() => onAnswer({ ...active, key },
                    { type: "resolve_preserved", value: { action: "accept" } })}>{preservedReviewLabel.accept}</Button>
              </div>
            </div>;
          })}
          {onLeaveRemoval === undefined && reviewLater === undefined ? null : (
            <div className="ui-question-skip">
              {onLeaveRemoval === undefined ? reviewLater : <Button variant="ghost" onClick={onLeaveRemoval}>Not now</Button>}
            </div>
          )}
        </div>
      </section>
    );
  }
  const removed = active.removal?.previous ?? (earlierAnswer?.change === "removed" ? earlierAnswer.previous : undefined);
  if (removed !== undefined) {
    const responses: readonly Extract<DecisionSubmission["answer"], { type: "resolve_removal" }>[] = [
      { type: "resolve_removal", value: { action: "keep" } },
      { type: "resolve_removal", value: { action: "remove" } },
    ];
    return (
      <section className="decision-stepper" aria-label={edit === undefined ? "Design questions" : undefined}
        aria-labelledby={edit?.labelledBy} data-activity-question={questionIdentity}>
        <div className="ui-question-card">
          {edit === undefined ? <h2 tabIndex={-1}>{active.text}</h2> : null}
          {edit?.notice}
          {submissionNotice}
          <p className="ui-question-current">
            You chose <strong>{"commitment" in removed ? removed.option : removed.answer}</strong>
            {removed.source.change_id === snapshot.change_id ? "." : <> in{" "}
              <RecordedChoiceLink choice={removed} onNavigate={onNavigate} />{sentenceEnd(removed.summary)}</>}{" "}
            {"commitment" in removed ? <>This proposal drops the promise <q>{removed.commitment}</q>{sentenceEnd(removed.commitment)}</>
              : "This proposal drops this question."}
          </p>
          <div className="ui-question-box">
            <div className="workspace-actions">
              {responses.map((response) => <Button key={response.value.action}
                variant={edit === undefined && response.value.action === "keep" ? "primary" : "secondary"}
                aria-pressed={edit?.selected(response)} data-answer-choice disabled={cannotSend}
                onClick={() => onAnswer(active, response)}>{decisionRemovalLabel[response.value.action]}</Button>)}
            </div>
          </div>
          {edit?.actions}
          {draftSaveNotice === undefined ? null : <p className="workspace-error" role="alert">{draftSaveNotice}</p>}
          {edit !== undefined || onLeaveRemoval === undefined && reviewLater === undefined ? null : (
            <div className="ui-question-skip">
              {onLeaveRemoval === undefined ? reviewLater : <Button variant="ghost" onClick={onLeaveRemoval}>Not now</Button>}
            </div>
          )}
        </div>
      </section>
    );
  }
  const changedChoice = standing?.kind === "changed_commitment" || earlierAnswer !== undefined;
  const answerNotice = standing?.kind === "changed_commitment"
    ? <>You chose <strong>{standing.option}</strong> in <RecordedChoiceLink choice={standing} onNavigate={onNavigate} />{sentenceEnd(standing.summary)}{" "}
      This proposal changes the promise <q>{standing.commitment}</q></>
    : earlierAnswer !== undefined
    ? <>You chose <strong>{earlierAnswer.previous.answer}</strong> in “{earlierAnswer.previous.summary}”{sentenceEnd(earlierAnswer.previous.summary)}
      {earlierAnswer.change === "new_options" ? " This proposal offers new options." : " This proposal changes that choice."}</>
    : (active.answerStatus === "options_updated" || active.answerStatus === "superseded") && active.answer !== undefined
      ? <>Your earlier choice (<strong>{active.answer}</strong>) changed in this revision. Choose an option below to continue.</>
      : undefined;
  const localQuestions = questions.filter((item) => item.earlier === undefined);
  const options: QuestionChoice[] = decision?.options.map((option) => ({
    label: option.label,
    detail: formatOptionDetail(option.summary, option.commitment),
    inDraft: option.in_draft,
    answer: { type: "selected_option", value: option.label },
    preview: (option.deltas?.length ?? 0) === 0 ? undefined
      : (trigger: HTMLButtonElement) => onPreview(option, trigger),
    previewOpen: previewOption === option,
  })) ?? active.ambiguity?.options.map((label) => ({
    label, inDraft: active.ambiguity?.draft_option === label,
    answer: { type: "selected_option", value: label },
  })) ?? [];
  if (changedChoice) {
    options.unshift({
      label: decisionRemovalLabel.keep, inDraft: false,
      answer: { type: "resolve_removal", value: { action: "keep" } },
    });
  }
  return (
    <section className="decision-stepper" aria-label={edit === undefined ? "Design questions" : undefined}
      aria-labelledby={edit?.labelledBy} data-activity-question={questionIdentity}>
      <QuestionCard key={active.key} question={active.text} answerField={answerField} edit={edit}
        submissionNotice={submissionNotice}
        explanation={decision?.architect_view ?? active.ambiguity?.explanation}
        options={options}
        progress={localQuestions.length > 1 ? { position: localQuestions.indexOf(active) + 1, count: localQuestions.length } : undefined}
        headerAction={changedChoice ? undefined : reviewLater}
        channelNotify={edit === undefined && answerPostsToChannel(active) ? "the Architect" : undefined}
        answer={active.answer} answerNotice={draftSource === undefined ? answerNotice : (
          <WorkspaceLink variant="quiet" onNavigate={onNavigate}
            address={{ kind: "change", id: draftSource.changeId, proposal: { revision: draftSource.revision, saved: true } }}>
            Draft from an earlier proposal
          </WorkspaceLink>
        )} draft={draft} draftSaveNotice={draftSaveNotice} disabled={disabled}
        onDraft={onDraft} onAnswer={(answer) => onAnswer(active, answer)}
        onSkip={onSkip} onBack={onBack}
      />
    </section>
  );
}

// PreviewDrawing is what the person selected in one drawing of an option, and
// what the viewer drew there. Another option or revision has its own.
interface PreviewDrawing {
  drawing: string;
  selectedKey?: string;
  drawnItems: readonly { kind: string; key: string }[] | null;
}

// DecisionImpactRail displays either the active question's FlowTimeline or what
// the previewed option changes: always in words, and drawn when the design has
// a place for it. It opens in the desktop rail, or in a top-layer sheet where the
// rail lacks the space, so it is visible at once and returns focus to the option
// on close. onLeaveRail asks for the sheet.
export function DecisionImpactRail({
  snapshot, decision, option, questionFlow, inSheet, previewOpen, onClosePreview, onLeaveRail,
  designAddress, onNavigate, fallback,
}: {
  snapshot: StudioSnapshot;
  decision: RevisionDecision | undefined;
  option: RevisionOption | undefined;
  questionFlow: StudioFlow | undefined;
  inSheet: boolean;
  previewOpen: boolean;
  onClosePreview: () => void;
  onLeaveRail: () => void;
  designAddress: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  fallback: React.ReactNode;
}) {
  const preview = useMemo(
    () => decision === undefined ? undefined : buildDecisionDiagramPreview(snapshot, decision, option),
    [snapshot, decision, option],
  );
  // The person opens one option. A new revision can change what that option draws,
  // so its drawing also belongs to the revision.
  const opened = JSON.stringify([snapshot.change_id, decision?.key, option?.label]);
  const drawing = JSON.stringify([snapshot.request_revision, opened]);
  // A listed change and its box share one selection. The selection and the items
  // the diagram drew, null until it has finished, are true of that drawing only.
  const [drawingState, setDrawingState] = useState<PreviewDrawing>();
  const { selectedKey, drawnItems } = drawingState?.drawing === drawing ? drawingState : { selectedKey: undefined, drawnItems: null };
  const updateDrawing = useCallback((change: Partial<Omit<PreviewDrawing, "drawing">>) => {
    setDrawingState((current) => ({ ...(current?.drawing === drawing ? current : { drawing, drawnItems: null }), ...change }));
  }, [drawing]);
  const select = (key?: string) => updateDrawing({ selectedKey: key });
  const reportDrawnItems = useCallback((items: PreviewDrawing["drawnItems"]) => updateDrawing({ drawnItems: items }), [updateDrawing]);
  const closeRef = useRef<HTMLButtonElement | null>(null);
  const canShowPreview = previewOpen && preview !== undefined
    && (preview.viewKey !== undefined || preview.impactLines.length > 0);
  // A preview that opens again starts over, so it checks its room and shows every change.
  if (!previewOpen && drawingState !== undefined) setDrawingState(undefined);
  // On a phone a drawing needs the whole sheet. Words alone fit a small dialog,
  // which keeps its size while it closes.
  const wordsOnlyRef = useRef(false);
  if (canShowPreview) wordsOnlyRef.current = preview.viewKey === undefined;
  const wordsOnly = wordsOnlyRef.current;

  useEffect(() => {
    // The sheet moves focus to its own Close button.
    if (canShowPreview && !inSheet) {
      window.requestAnimationFrame(() => closeRef.current?.focus({ preventScroll: true }));
    }
  }, [canShowPreview, inSheet]);

  // A new drawing can remove the item the person focused in the preview. Focus then
  // goes to the list of changes, which every option has and every layout shows.
  // Focus the person moved elsewhere is left alone.
  const changesRef = useRef<HTMLUListElement | null>(null);
  const focusedRef = useRef<Element | null>(null);
  useLayoutEffect(() => {
    if (focusedRef.current === null || focusedRef.current.isConnected) return;
    focusedRef.current = null;
    if (document.activeElement === document.body) changesRef.current?.focus({ preventScroll: true });
  });

  // A preview opens in the sheet when the rail is below the question or too
  // small for the drawing's smallest readable size. A rail that shrinks later
  // moves only a person who is reading in it. Someone who opened Agents or is
  // writing an answer keeps that in view, and the rail scrolls. An open item
  // card is their own choice and can scroll, also while it closes. The drawing
  // grows once the card is gone.
  const railRef = useRef<HTMLDivElement | null>(null);
  const openedRef = useRef<string | undefined>(undefined);
  useLayoutEffect(() => {
    const rail = railRef.current;
    if (rail === null) {
      openedRef.current = undefined;
      return;
    }
    if (selectedKey !== undefined) return;
    const measure = (opening: boolean) => {
      if (rail.querySelector(".diagram-card") !== null) return;
      if (!opening && !rail.contains(document.activeElement)) return;
      const lead = rail.closest("main")?.querySelector(":scope > .stage-lead");
      const below = opening && lead instanceof HTMLElement && rail.getBoundingClientRect().left < lead.getBoundingClientRect().right;
      if (!below && rail.scrollHeight <= rail.clientHeight + 1 && rail.scrollWidth <= rail.clientWidth + 1) return;
      onLeaveRail();
    };
    measure(openedRef.current !== opened);
    openedRef.current = opened;
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(() => measure(false));
    observer.observe(rail);
    const stage = rail.querySelector(".ui-design-diagram-stage");
    if (stage !== null) observer.observe(stage);
    return () => observer.disconnect();
  }, [canShowPreview, inSheet, selectedKey, opened, drawing, onLeaveRail]);

  // Window runs after the page's own controls and the diagram's card and
  // maximized view, so Escape closes the preview only when nothing above it did.
  useEffect(() => {
    if (!canShowPreview || inSheet) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.defaultPrevented || event.key !== "Escape" ||
          document.querySelector("dialog[open], [role=menu][data-state=open]") !== null) return;
      event.preventDefault();
      onClosePreview();
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [canShowPreview, inSheet, onClosePreview]);

  const previewed = option === undefined ? null : (
    <p className="overview-status">
      Previewing: <strong>{option.label}</strong>
      {option.no_structural_change ? <> <Badge variant="accent">No structural change</Badge></> : null}
    </p>
  );
  // A listed call that the diagram leaves out says why. That is known once the
  // drawing is finished, or at once when the option has no diagram.
  const undrawnReason = (key: string | undefined): string | undefined => {
    const call = key === undefined ? undefined : preview?.proposedCalls.find((item) => item.key === key);
    if (call === undefined || preview?.viewKey !== undefined && drawnItems === null) return undefined;
    return undrawnCallReason(call, preview?.viewKey === undefined ? undefined : drawnItems ?? undefined);
  };
  const previewBody = canShowPreview && option !== undefined ? (
    <div
      className="decision-preview-body"
      data-pane={inSheet ? "sheet" : "rail"}
      onFocus={(event) => { focusedRef.current = event.target; }}
      onBlur={() => { focusedRef.current = null; }}
    >
      {inSheet ? previewed : null}
      {preview.impactLines.length === 0 ? null : (
        <ul ref={changesRef} className="decision-impact-list" tabIndex={-1} aria-label={`What changes with ${option.label}`}>{preview.impactLines.map(({ text, key }, index) => {
          const reason = undrawnReason(key);
          return (
            <li key={index}>
              {key === undefined || drawnItems?.some((item) => item.key === key) !== true ? text : (
                <LinkButton variant="text" aria-pressed={key === selectedKey}
                  title={key === selectedKey ? "Clear selection" : "Show in the diagram"}
                  onClick={() => select(key === selectedKey ? undefined : key)}>
                  {text}
                </LinkButton>
              )}
              {reason === undefined ? null : <p className="decision-impact-reason">{reason}</p>}
            </li>
          );
        })}</ul>
      )}
      {/* The viewer keeps boxes where a person drags them. Another option starts from a fresh layout. */}
      {preview.viewKey === undefined ? null : <DesignDiagram
        key={drawing}
        selection={{ key: selectedKey, onChange: select }}
        onDrawnItems={reportDrawnItems}
        embedded
        embeddedAction={preview.architectureViewKey === undefined ? undefined : (
          <WorkspaceLink
            variant="quiet"
            address={designAddress({ kind: "architecture", viewKey: preview.architectureViewKey })}
            onNavigate={(address) => {
              onClosePreview();
              onNavigate(address);
            }}
          >
            Open Architecture
          </WorkspaceLink>
        )}
        scope="Option impact preview"
        snapshot={snapshot}
        viewKey={preview.viewKey}
        address={designAddress}
        onNavigate={(address) => {
          onClosePreview();
          onNavigate(address);
        }}
        proposed={preview.proposed}
        diffMarks={preview.diffMarks}
        highlightedKeys={preview.highlightedKeys.size > 0 ? preview.highlightedKeys : undefined}
      />}
    </div>
  ) : null;

  if (canShowPreview && !inSheet) {
    return (
      <div
        ref={railRef}
        className="overview-pane"
        data-preview="decision"
        aria-label="Architecture impact preview"
      >
        <div className="decision-rail-head">
          <div>
            <h2>Architecture impact</h2>
            {previewed}
          </div>
          <Button ref={closeRef} variant="ghost" onClick={onClosePreview}>Back to flow</Button>
        </div>
        {previewBody}
      </div>
    );
  }

  return (
    <>
      {questionFlow === undefined ? fallback : <FlowTimeline flow={questionFlow} activeStepKey={decision?.step_key} />}
      <ModalDialog
        id="workspace-decision-preview"
        variant={wordsOnly ? "center" : "sheet"}
        open={canShowPreview && inSheet}
        title="Architecture impact"
        onClose={onClosePreview}
      >
        {previewBody}
      </ModalDialog>
    </>
  );
}
