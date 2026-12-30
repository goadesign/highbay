// The current design question and a separate preview of each option’s effects.
import React, { useContext, useEffect, useMemo, useRef } from "react";
import { buildDecisionDiagramPreview } from "../../domain/decision-deltas";
import { decisionRemovalLabel, exampleReviewLabel, preservedReviewLabel } from "../../review-labels";
import type { DesignPosition, WorkspaceAddress } from "../../domain/journey";
import { sentenceEnd } from "../../domain/roles";
import type {
  DecisionAnswerState, DecisionAssessment, DecisionRemoval, DecisionSubmission, ChangeCard, ProposedRevision, EarlierAnswerReview,
  EarlierExampleReview, EarlierPreservedReview, RecordedQuestionAnswer,
  StudioFlow, StudioSnapshot, RevisionDecision, RevisionOption,
} from "../../types";
import {
  Badge, Button, DesignDiagram, FlowTimeline, Icon, ModalDialog, QuestionCard, WorkspaceLink, WorkspaceReloadContext,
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

// focusQuestionAfterDiscard reveals the first available answer control after a refusal closes.
export function focusQuestionAfterDiscard(question: string, discardButton: Element | null) {
  const stage = discardButton?.closest<HTMLElement>('main[data-view="proposal"]');
  const readingKey = stage?.dataset.proposalReading;
  window.requestAnimationFrame(() => {
    if (document.activeElement !== document.body && document.activeElement !== discardButton) return;
    if (!stage?.isConnected || stage.dataset.proposalReading !== readingKey) return;
    const editor = [...stage.querySelectorAll<HTMLElement>("[data-activity-question]")]
      .find((item) => item.dataset.activityQuestion === question);
    const target = editor?.querySelector<HTMLElement>(
      ".ui-question-pick:not(:disabled), [data-answer-choice]:not(:disabled), textarea:not([readonly])",
    ) ?? stage.querySelector<HTMLElement>(".design-studio-lead h1");
    target?.focus({ preventScroll: true });
  });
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
  onDraft, onAnswer, onNavigate, onSkip, onBack, onLeaveRemoval,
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
          {obligations.examples.map((review) => (
            <div className="ui-question-box" key={review.previous.example_id}>
              <p className="ui-question-current">
                <strong>{review.previous.scenario}.</strong>{" "}
                You agreed: {review.previous.input_summary} → {review.previous.expected_outcome}.{" "}
                {review.change === "removed" ? "This proposal drops this example."
                  : <>This proposal changes it to: {review.current?.input_summary} → {review.current?.expected_outcome}.{
                    review.current?.verification_kind !== review.previous.verification_kind
                      ? " This proposal changes how it is checked." : ""}</>}
              </p>
              <div className="workspace-actions">
                <Button variant="secondary" disabled={cannotSend}
                  onClick={() => onAnswer({ ...active, key: review.previous.example_id },
                    { type: "resolve_example", value: { action: "keep" } })}>{exampleReviewLabel.keep}</Button>
                <Button variant="secondary" disabled={cannotSend}
                  onClick={() => onAnswer({ ...active, key: review.previous.example_id },
                    { type: "resolve_example", value: { action: "accept" } })}>
                  {review.change === "removed" ? exampleReviewLabel.acceptRemoval : exampleReviewLabel.accept}
                </Button>
              </div>
            </div>
          ))}
          {additions === undefined || additions.length === 0 ? null : (
            <div className="ui-question-current ui-question-additions">
              <h3>Also in this proposal</h3>
              <ul>
                {additions.map((text, index) => <li key={`${index}:${text}`}>{text}</li>)}
              </ul>
            </div>
          )}
          {obligations.preserved.map((review) => (
            <div className="ui-question-box" key={review.previous.text}>
              <p className="ui-question-current">
                <strong>This proposal drops:</strong>{" "}{review.previous.text}
              </p>
              <div className="workspace-actions">
                <Button variant="secondary" disabled={cannotSend}
                  onClick={() => onAnswer({ ...active, key: review.previous.text },
                    { type: "resolve_preserved", value: { action: "keep" } })}>{preservedReviewLabel.keep}</Button>
                <Button variant="secondary" disabled={cannotSend}
                  onClick={() => onAnswer({ ...active, key: review.previous.text },
                    { type: "resolve_preserved", value: { action: "accept" } })}>{preservedReviewLabel.accept}</Button>
              </div>
            </div>
          ))}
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
  const impact = decision !== undefined && previewOption !== undefined
    ? buildDecisionDiagramPreview(snapshot, decision, previewOption)
    : undefined;
  const summary = impact !== undefined && impact.viewKey === undefined && impact.impactLines.length > 0 ? (
    <div className="decision-impact-card">
      <h3>What this choice changes</h3>
      <ul className="decision-impact-list">{impact.impactLines.map((line, index) => <li key={index}>{line}</li>)}</ul>
    </div>
  ) : null;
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
        impactSummary={summary} onDraft={onDraft} onAnswer={(answer) => onAnswer(active, answer)}
        onSkip={onSkip} onBack={onBack}
      />
    </section>
  );
}

// DecisionImpactRail displays either the active question's FlowTimeline or the
// live option-specific Architecture delta diagram (inline in the desktop rail
// and as a top-layer sheet on phone/narrow viewports so the preview is always
// immediately visible and restores focus to the triggering option on close).
export function DecisionImpactRail({
  snapshot, decision, option, questionFlow, narrow, previewOpen, onClosePreview,
  designAddress, onNavigate, fallback,
}: {
  snapshot: StudioSnapshot;
  decision: RevisionDecision | undefined;
  option: RevisionOption | undefined;
  questionFlow: StudioFlow | undefined;
  narrow: boolean;
  previewOpen: boolean;
  onClosePreview: () => void;
  designAddress: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  fallback: React.ReactNode;
}) {
  const preview = useMemo(
    () => decision === undefined ? undefined : buildDecisionDiagramPreview(snapshot, decision, option),
    [snapshot, decision, option],
  );
  const closeRef = useRef<HTMLButtonElement | null>(null);
  const canShowPreview = previewOpen && preview !== undefined && preview.viewKey !== undefined;

  useEffect(() => {
    if (canShowPreview) {
      window.requestAnimationFrame(() => closeRef.current?.focus({ preventScroll: true }));
    }
  }, [canShowPreview, narrow]);

  useEffect(() => {
    if (!canShowPreview || narrow) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.defaultPrevented || event.key !== "Escape") return;
      event.preventDefault();
      onClosePreview();
    };
    document.addEventListener("keydown", onKeyDown);
    return () => document.removeEventListener("keydown", onKeyDown);
  }, [canShowPreview, narrow, onClosePreview]);

  const previewBody = canShowPreview && preview.viewKey !== undefined ? (
    <div className="decision-preview-body">
      {option !== undefined ? (
        <p className="overview-status">
          Previewing: <strong>{option.label}</strong>
          {option.no_structural_change ? <> <Badge variant="accent">No structural change</Badge></> : null}
        </p>
      ) : null}
      {preview.impactLines.length === 0 ? null : (
        <ul className="decision-impact-list">{preview.impactLines.map((line, index) => <li key={index}>{line}</li>)}</ul>
      )}
      {/* The viewer keeps boxes where a person drags them. Another option starts from a fresh layout. */}
      <DesignDiagram
        key={JSON.stringify([decision?.key, option?.label])}
        embedded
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
      />
      {preview.architectureViewKey === undefined ? null : (
        <WorkspaceLink
          variant="quiet"
          address={designAddress({ kind: "architecture", viewKey: preview.architectureViewKey })}
          onNavigate={(address) => {
            onClosePreview();
            onNavigate(address);
          }}
        >
          Open full Architecture <Icon name="arrow" />
        </WorkspaceLink>
      )}
    </div>
  ) : null;

  if (canShowPreview && !narrow) {
    return (
      <div className="overview-pane" aria-label="Architecture impact preview">
        <div className="decision-rail-head">
          <h2>Architecture impact</h2>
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
        variant="sheet"
        open={canShowPreview && narrow}
        title="Architecture impact"
        onClose={onClosePreview}
        footer={<Button ref={closeRef} variant="secondary" onClick={onClosePreview}>Back to flow</Button>}
      >
        {previewBody}
      </ModalDialog>
    </>
  );
}
