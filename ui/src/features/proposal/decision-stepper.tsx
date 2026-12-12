// The current design question and a separate preview of each option’s effects.
import React, { useEffect, useMemo, useRef } from "react";
import { buildDecisionDiagramPreview } from "../../domain/decision-deltas";
import { decisionRemovalLabel } from "../../workspace-route";
import type { DesignPosition, WorkspaceAddress } from "../../domain/journey";
import type {
  DecisionAnswerState, DecisionAssessment, DecisionRemoval, DecisionSubmission, ChangeCard, RecordedCommitment,
  StudioFlow, StudioSnapshot, RevisionDecision, RevisionOption,
} from "../../types";
import {
  Badge, Button, DesignDiagram, FlowTimeline, Icon, ModalDialog, QuestionCard, WorkspaceLink,
  useNarrowViewport, type QuestionDraft,
} from "../../ui";

export interface ProposalQuestionItem {
  readonly key: string;
  readonly text: string;
  readonly fromFlow: boolean;
  readonly answer?: string;
  readonly answerStatus?: DecisionAnswerState["status"];
  readonly decision?: RevisionDecision;
  readonly removal?: DecisionRemoval;
  readonly earlier?: EarlierStanding;
  readonly ambiguity?: NonNullable<ChangeCard["ambiguities"]>[number];
}

// proposalDecisionQuestions joins saved answers and missing Decisions to the
// evaluated questions without treating inherited choices as local answers.
export function proposalDecisionQuestions(snapshot: StudioSnapshot): ProposalQuestionItem[] {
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
  ];
}

type EarlierStanding = Extract<DecisionAssessment["standing"], {
  kind: "settled_in_predecessor" | "decide_in_predecessor";
}>;

function earlierStanding({ standing }: DecisionAssessment): EarlierStanding | undefined {
  if (standing.kind === "settled_in_predecessor" || standing.kind === "decide_in_predecessor") return standing;
  return undefined;
}

// EarlierDecision shows the recorded choice or opens the proposal that needs one.
export function EarlierDecision({ decisionKey, standing, implemented, onNavigate }: {
  decisionKey: string;
  standing: EarlierStanding;
  implemented?: RevisionOption;
  onNavigate: (address: WorkspaceAddress) => void;
}) {
  if (standing.kind === "settled_in_predecessor") return (
    <>
      <p className="ui-question-current">You chose <strong>{standing.option}</strong> in <RecordedChoiceLink choice={standing} onNavigate={onNavigate} /></p>
      {implemented === undefined ? null : (
        <div className="workspace-actions">
          {implemented.label === standing.option ? null : <strong>{implemented.label}</strong>}
          <Badge variant="accent">In this draft</Badge>
        </div>
      )}
    </>
  );
  return (
    <WorkspaceLink variant="accent" address={{
      kind: "change", id: standing.source.change_id,
      proposal: { revision: standing.source.request_revision, decision: decisionKey },
    }} onNavigate={onNavigate}><span>Decide in {standing.summary}</span><Icon name="arrow" /></WorkspaceLink>
  );
}

// RecordedChoiceLink opens the saved design that supplies the earlier answer.
function RecordedChoiceLink({ choice, onNavigate }: {
  choice: RecordedCommitment;
  onNavigate: (address: WorkspaceAddress) => void;
}) {
  return <WorkspaceLink variant="accent" address={{
    kind: "change", id: choice.source.change_id,
    proposal: { revision: choice.source.request_revision, saved: true, design: { kind: "overview" } },
  }} onNavigate={onNavigate}>“{choice.summary}”</WorkspaceLink>;
}

// confirmableDraftOption returns the finalized in-draft option matching a
// reopened prior answer (options_updated or superseded) so the owner can review
// its newly modeled commitment and confirm it in one click.
function confirmableDraftOption(
  item: ProposalQuestionItem | undefined,
): RevisionOption | undefined {
  if (item === undefined || item.decision === undefined || item.answer === undefined) return undefined;
  if (item.answerStatus !== "options_updated" && item.answerStatus !== "superseded") return undefined;
  return item.decision.options.find(
    (opt) => opt.label === item.answer && opt.in_draft && !opt.draft && opt.commitment !== undefined,
  );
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
  disabled: boolean;
  previewOption: RevisionOption | undefined;
  reviewLater?: React.ReactNode;
  onPreview: (option: RevisionOption, trigger: HTMLButtonElement) => void;
  onDraft: (draft: QuestionDraft) => void;
  onAnswer: (question: ProposalQuestionItem, answer: DecisionSubmission["answer"]) => void;
  onNavigate: (address: WorkspaceAddress) => void;
  onSkip?: () => void;
  onBack?: () => void;
}

// DecisionStepper sends one answer to the question the person is reading.
export function DecisionStepper({
  snapshot, questions, questionIdentity, activeKey, draft, disabled, previewOption, onPreview, reviewLater,
  onDraft, onAnswer, onNavigate, onSkip, onBack,
}: DecisionStepperProps) {
  const index = questions.findIndex((item) => item.key === activeKey);
  const active = questions[index];
  if (active === undefined) {
    return (
      <div className="decision-stepper">
        <p>This question is no longer in the proposal.</p>
        {onBack === undefined ? null : <Button variant="secondary" onClick={onBack}>Back to design</Button>}
      </div>
    );
  }

  const decision = active.decision;
  const standing = decision?.assessment.standing;
  if (active.earlier !== undefined) {
    const earlier = active.earlier;
    const implemented = earlier.kind === "settled_in_predecessor"
      ? decision?.options.find((option) => option.in_draft) : undefined;
    return (
      <section className="decision-stepper" aria-label="Design questions">
        <div className="ui-question-card">
          <h2 tabIndex={-1}>{active.text}</h2>
          <EarlierDecision decisionKey={active.key} standing={earlier} implemented={implemented} onNavigate={onNavigate} />
          {onBack === undefined ? null : <Button variant="ghost" onClick={onBack}>Back to design</Button>}
        </div>
      </section>
    );
  }
  if (active.removal !== undefined) {
    const previous = active.removal.previous;
    return (
      <section className="decision-stepper" aria-label="Design questions" data-activity-question={questionIdentity}>
        <div className="ui-question-card">
          <h2 tabIndex={-1}>Keep your earlier choice?</h2>
          <p>{active.text}</p>
          <p className="ui-question-current">
            This change no longer includes a choice you made in <RecordedChoiceLink choice={previous} onNavigate={onNavigate} />.
          </p>
          <p className="ui-question-current"><strong>{previous.option}</strong> · {previous.commitment}</p>
          <div className="workspace-actions">
            <Button variant="primary" disabled={disabled}
              onClick={() => onAnswer(active, { type: "resolve_removal", value: { action: "keep" } })}>{decisionRemovalLabel.keep}</Button>
            <Button variant="secondary" disabled={disabled}
              onClick={() => onAnswer(active, { type: "resolve_removal", value: { action: "remove" } })}>{decisionRemovalLabel.remove}</Button>
          </div>
          {onBack === undefined && onSkip === undefined && reviewLater === undefined ? null : (
            <div className="workspace-actions">
              {onBack === undefined ? null : <Button variant="ghost" onClick={onBack}>Back to design</Button>}
              {onSkip === undefined ? null : <Button variant="ghost" onClick={onSkip}>Skip for now</Button>}
              {reviewLater}
            </div>
          )}
        </div>
      </section>
    );
  }
  const recommended = confirmableDraftOption(active);
  const answerNotice = standing?.kind === "changed_commitment"
    ? <>You chose <strong>{standing.option}</strong> in <RecordedChoiceLink choice={standing} onNavigate={onNavigate} />.
      This proposal changes the promise <q>{standing.commitment}</q></>
    : recommended !== undefined && active.answer !== undefined
    ? <>Your earlier choice (<strong>{active.answer}</strong>) is now modeled in this draft. Choose it to confirm, or choose a different option.</>
    : (active.answerStatus === "options_updated" || active.answerStatus === "superseded") && active.answer !== undefined
      ? <>Your earlier choice (<strong>{active.answer}</strong>) changed in this revision. Choose an option below to continue.</>
      : undefined;
  const flow = snapshot.flows.find((item) => item.key === decision?.flow_key);
  const localQuestions = questions.filter((item) => item.earlier === undefined);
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
    <section className="decision-stepper" aria-label="Design questions" data-activity-question={questionIdentity}>
      <QuestionCard key={active.key} question={active.text}
        explanation={decision?.architect_view ?? active.ambiguity?.explanation}
        exampleCase={flow?.examples[0]?.input}
        options={decision?.options.map((option) => ({
          label: option.label, detail: formatOptionDetail(option.summary, option.commitment),
          inDraft: option.in_draft,
          preview: (option.deltas?.length ?? 0) === 0 ? undefined
            : (trigger: HTMLButtonElement) => onPreview(option, trigger),
          previewOpen: previewOption === option,
        })) ?? active.ambiguity?.options.map((label) => ({
          label, inDraft: active.ambiguity?.draft_option === label,
        })) ?? []}
        progress={localQuestions.length > 1 ? { position: localQuestions.indexOf(active) + 1, count: localQuestions.length } : undefined}
        headerAction={reviewLater}
        answer={active.answer} answerNotice={answerNotice} draft={draft} disabled={disabled}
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
  snapshot, decision, option, questionFlow, previewOpen, onClosePreview,
  designAddress, onNavigate, fallback,
}: {
  snapshot: StudioSnapshot;
  decision: RevisionDecision | undefined;
  option: RevisionOption | undefined;
  questionFlow: StudioFlow | undefined;
  previewOpen: boolean;
  onClosePreview: () => void;
  designAddress: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  fallback: React.ReactNode;
}) {
  const narrow = useNarrowViewport();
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
      <DesignDiagram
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
        dimUnhighlighted={preview.highlightedKeys.size > 0}
      />
      <WorkspaceLink
        variant="quiet"
        address={designAddress({ kind: "architecture", viewKey: preview.viewKey })}
        onNavigate={(address) => {
          onClosePreview();
          onNavigate(address);
        }}
      >
        Open full Architecture <Icon name="arrow" />
      </WorkspaceLink>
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
      {questionFlow !== undefined ? (
        <>
          <FlowTimeline flow={questionFlow} activeStepKey={decision?.step_key} />
          <WorkspaceLink variant="quiet" address={designAddress({ kind: "overview", flowKey: questionFlow.key })}
            onNavigate={onNavigate}>Read the whole flow <Icon name="arrow" /></WorkspaceLink>
        </>
      ) : fallback}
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
