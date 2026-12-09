// Inline multi-decision stepper with local staging, atomic batch submission,
// keyboard shortcuts, and live option-specific Architecture impact preview.
import React, { useEffect, useMemo, useRef, useState } from "react";
import { buildDecisionDiagramPreview } from "../../domain/decision-deltas";
import type { DesignPosition, WorkspaceAddress } from "../../domain/journey";
import type {
  DecisionAnswerState, DecisionSubmission, ProposedRevision, ChangeCard,
  StudioDecision, StudioDecisionOption, StudioFlow, StudioSnapshot,
} from "../../types";
import {
  Badge, Button, DesignDiagram, FlowTimeline, Icon, LinkButton, ModalDialog, QuestionCard, WorkspaceLink,
  useNarrowViewport, type QuestionDraft,
} from "../../ui";
import { proposalDecisionStorageKey, readProposalAnswer, saveStoredValue } from "../../workspace-route";

export interface ProposalQuestionItem {
  readonly key: string;
  readonly text: string;
  readonly fromFlow: boolean;
  readonly answer?: string;
  readonly answerStatus?: DecisionAnswerState["status"];
  readonly decision?: StudioDecision;
  readonly ambiguity?: NonNullable<ChangeCard["ambiguities"]>[number];
}

// confirmableDraftOption returns the finalized in-draft option matching a
// reopened prior answer (options_updated or superseded) so the owner can review
// its newly modeled commitment and confirm it in one click.
export function confirmableDraftOption(
  item: ProposalQuestionItem | undefined,
): StudioDecisionOption | undefined {
  if (item === undefined || item.decision === undefined || item.answer === undefined) return undefined;
  if (item.answerStatus !== "options_updated" && item.answerStatus !== "superseded") return undefined;
  return item.decision.options.find(
    (opt) => opt.label === item.answer && opt.no_structural_change && !opt.draft && opt.commitment !== undefined,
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

export type StagedDecisionBatch =
  | { readonly kind: "flow"; readonly submissions: DecisionSubmission[] }
  | { readonly kind: "ambiguity"; readonly answers: Record<string, string> };

// resolvedAnswer turns a saved QuestionDraft into a valid typed answer when chosen.
export function resolveQuestionDraft(
  item: ProposalQuestionItem,
  draft: QuestionDraft,
): DecisionSubmission["answer"] | undefined {
  if (draft.choice === "custom") {
    const trimmed = draft.words.trim();
    return trimmed === "" ? undefined : { type: "custom_answer", value: trimmed };
  }
  const labels = item.decision !== undefined
    ? item.decision.options.map((opt) => opt.label)
    : item.ambiguity?.options ?? [];
  const picked = labels.find((label) => "option:" + label === draft.choice);
  return picked === undefined ? undefined : { type: "selected_option", value: picked };
}

// selectedOptionForDraft returns the matching StudioDecisionOption when an
// option radio is highlighted or selected so the rail can preview its deltas.
export function selectedOptionForDraft(
  decision: StudioDecision | undefined,
  draft: QuestionDraft,
): StudioDecisionOption | undefined {
  if (decision === undefined) return undefined;
  return decision.options.find((opt) => "option:" + opt.label === draft.choice);
}

interface DecisionStepperProps {
  changeID: string;
  revision: ChangeCard | ProposedRevision;
  snapshot: StudioSnapshot;
  questions: readonly ProposalQuestionItem[];
  unanswered: readonly ProposalQuestionItem[];
  focusedKey: string | undefined;
  activeKey: string;
  draft: QuestionDraft;
  disabled: boolean;
  previewOpen: boolean;
  onSelectKey: (key: string, focusURL?: boolean) => void;
  onDraftForKey: (key: string, draft: QuestionDraft) => void;
  onBatchAnswer: (batch: StagedDecisionBatch, nextKey?: string) => void;
  onSkip?: () => void;
  onBack?: () => void;
  onTogglePreview: () => void;
  previewTriggerRef: React.RefObject<HTMLButtonElement | null>;
}

// DecisionStepper keeps every open proposal decision reachable in one place:
// clicking step pills steps without page reloads, staged choices persist across
// reloads, and a single "Send answers" commits all staged flow decisions at once.
export function DecisionStepper({
  changeID, revision, snapshot, questions, unanswered, focusedKey, activeKey,
  draft, disabled, previewOpen, onSelectKey, onDraftForKey,
  onBatchAnswer, onSkip, onBack, onTogglePreview, previewTriggerRef,
}: DecisionStepperProps) {
  const [stagedByKey, setStagedByKey] = useState<Record<string, QuestionDraft>>(() => {
    const initial: Record<string, QuestionDraft> = {};
    for (const item of questions) {
      const saved = readProposalAnswer(proposalDecisionStorageKey(changeID, revision.request_revision, item.key));
      if (saved.choice !== "" || saved.words !== "") {
        initial[item.key] = saved;
      }
    }
    return initial;
  });

  // Keep the focused URL question's external draft prop synced with local staged map.
  const activeDraft = focusedKey === activeKey ? draft : (stagedByKey[activeKey] ?? { choice: "", words: "" });
  const activeItem = questions.find((item) => item.key === activeKey);
  const sameKindUnanswered = useMemo(
    () => activeItem === undefined ? [] : unanswered.filter((item) => item.fromFlow === activeItem.fromFlow),
    [unanswered, activeItem],
  );
  const batchMode = focusedKey === undefined && sameKindUnanswered.length > 1;
  const totalIndex = questions.findIndex((item) => item.key === activeKey);
  const progress = totalIndex >= 0 && questions.length > 1
    ? { position: totalIndex + 1, count: questions.length }
    : undefined;

  const updateDraft = (key: string, nextDraft: QuestionDraft) => {
    setStagedByKey((prev) => ({ ...prev, [key]: nextDraft }));
    saveStoredValue(
      proposalDecisionStorageKey(changeID, revision.request_revision, key),
      nextDraft.choice === "" && nextDraft.words === "" ? null : JSON.stringify(nextDraft),
    );
    onDraftForKey(key, nextDraft);
  };

  // Compute all valid staged answers for the active submission kind only so one
  // atomic batch CTA never counts answers from a different backend endpoint.
  const stagedBatch = useMemo<StagedDecisionBatch>(() => {
    if (activeItem?.fromFlow) {
      const submissions: DecisionSubmission[] = [];
      for (const item of sameKindUnanswered) {
        const itemDraft = focusedKey === item.key ? draft : (stagedByKey[item.key] ?? { choice: "", words: "" });
        const resolved = resolveQuestionDraft(item, itemDraft);
        if (resolved !== undefined) {
          submissions.push({ decision_key: item.key, answer: resolved });
        }
      }
      return { kind: "flow", submissions };
    }
    const answers: Record<string, string> = {};
    for (const item of sameKindUnanswered) {
      const itemDraft = focusedKey === item.key ? draft : (stagedByKey[item.key] ?? { choice: "", words: "" });
      const resolved = resolveQuestionDraft(item, itemDraft);
      if (resolved !== undefined) {
        answers[item.key] = resolved.value;
      }
    }
    return { kind: "ambiguity", answers };
  }, [activeItem, sameKindUnanswered, focusedKey, draft, stagedByKey]);

  const stagedKeys = useMemo(() => {
    const set = new Set<string>();
    for (const item of unanswered) {
      const itemDraft = focusedKey === item.key ? draft : (stagedByKey[item.key] ?? { choice: "", words: "" });
      if (resolveQuestionDraft(item, itemDraft) !== undefined) {
        set.add(item.key);
      }
    }
    return set;
  }, [unanswered, focusedKey, draft, stagedByKey]);

  const batchStagedCount = stagedBatch.kind === "flow"
    ? stagedBatch.submissions.length
    : Object.keys(stagedBatch.answers).length;
  const confirmable = confirmableDraftOption(activeItem);
  const reopenedChanged = activeItem !== undefined &&
    (activeItem.answerStatus === "options_updated" || activeItem.answerStatus === "superseded") &&
    confirmable === undefined;
  const displayDraft = activeDraft.choice === "" && activeDraft.words === "" && confirmable !== undefined
    ? { choice: "option:" + confirmable.label, words: "" }
    : activeDraft;
  const confirmingPrior = confirmable !== undefined && displayDraft.choice === "option:" + confirmable.label;
  const activeResolved = activeItem === undefined ? undefined : resolveQuestionDraft(activeItem, displayDraft);
  const nextUnstaged = sameKindUnanswered.find((item) => item.key !== activeKey && !stagedKeys.has(item.key));
  const nextUnansweredAfter = unanswered[unanswered.findIndex((item) => item.key === activeKey) + 1]
    ?? unanswered.find((item) => item.key !== activeKey);

  // Selected option impact preview for the active StudioDecision.
  const selectedOption = selectedOptionForDraft(activeItem?.decision, displayDraft);
  const preview = useMemo(
    () => activeItem?.decision === undefined
      ? undefined
      : buildDecisionDiagramPreview(snapshot, activeItem.decision, selectedOption),
    [snapshot, activeItem, selectedOption],
  );

  // Scope Left/Right arrow navigation strictly to events inside the stepper
  // while no modal/sheet dialog, text input, radio group, or dock/terminal owns focus.
  const handleStepperKeyDown = (event: React.KeyboardEvent<HTMLElement>) => {
    if (disabled || unanswered.length < 2 || event.defaultPrevented || event.metaKey || event.ctrlKey || event.altKey) {
      return;
    }
    if (event.key !== "ArrowLeft" && event.key !== "ArrowRight") return;
    if (typeof document !== "undefined" && document.querySelector("dialog[open]") !== null) return;
    const target = event.target;
    if (target instanceof HTMLElement &&
      (target.tagName === "TEXTAREA" || target.tagName === "INPUT" || target.getAttribute("role") === "radio" ||
        target.isContentEditable ||
        target.closest("dialog, .ui-dock, .xterm, .quick-message-popover, [role='dialog'], [role='listbox'], [role='menu'], [role='combobox']") !== null)) {
      return;
    }
    const idx = unanswered.findIndex((item) => item.key === activeKey);
    if (idx < 0) return;
    if (event.key === "ArrowRight" && idx + 1 < unanswered.length) {
      event.preventDefault();
      onSelectKey(unanswered[idx + 1].key, focusedKey !== undefined);
    } else if (event.key === "ArrowLeft" && idx > 0) {
      event.preventDefault();
      onSelectKey(unanswered[idx - 1].key, focusedKey !== undefined);
    }
  };

  if (activeItem === undefined) {
    return (
      <div className="decision-stepper">
        <p>This question is no longer in the proposal.</p>
        {onBack === undefined ? null : <Button variant="secondary" onClick={onBack}>Back to design</Button>}
      </div>
    );
  }

  const questionFlow = activeItem.decision?.flow_key !== undefined
    ? snapshot.flows.find((item) => item.key === activeItem.decision?.flow_key)
    : snapshot.flows[0];
  const hasMultipleToSubmit = batchMode && nextUnstaged !== undefined;
  const submitLabel = batchMode
    ? (hasMultipleToSubmit
      ? (confirmingPrior ? "Confirm and next" : "Next question")
      : batchStagedCount > 1 ? `Send ${batchStagedCount} answers` : confirmingPrior ? "Confirm and send" : "Send answers")
    : confirmingPrior
      ? "Confirm implementation"
      : reopenedChanged
        ? "Answer"
        : undefined;
  const sendNowLabel = batchStagedCount === 1 ? "Send 1 answer now" : `Send ${batchStagedCount} answers now`;
  const answerNotice = confirmable !== undefined && activeItem.answer !== undefined
    ? <>Your earlier choice (<strong>{activeItem.answer}</strong>) is now modeled in this draft. Review the behavior below and confirm it, or choose a different option.</>
    : reopenedChanged && activeItem.answer !== undefined
      ? <>Your earlier choice (<strong>{activeItem.answer}</strong>) changed in this revision. Choose an option below to continue.</>
      : undefined;

  const submitAnswer = (answer: DecisionSubmission["answer"]) => {
    if (batchMode && nextUnstaged !== undefined) {
      if (activeDraft.choice === "" && activeDraft.words === "" && confirmable !== undefined) {
        updateDraft(activeItem.key, { choice: "option:" + confirmable.label, words: "" });
      }
      onSelectKey(nextUnstaged.key, false);
      return;
    }
    if (batchMode) {
      if (stagedBatch.kind === "flow") {
        const hasActive = stagedBatch.submissions.some((item) => item.decision_key === activeItem.key);
        const submissions = hasActive
          ? stagedBatch.submissions
          : [...stagedBatch.submissions, { decision_key: activeItem.key, answer }];
        if (submissions.length > 0) {
          onBatchAnswer({ kind: "flow", submissions });
          return;
        }
      } else if (batchStagedCount > 0) {
        onBatchAnswer(stagedBatch);
        return;
      }
    }
    const batch: StagedDecisionBatch = activeItem.fromFlow
      ? { kind: "flow", submissions: [{ decision_key: activeItem.key, answer }] }
      : { kind: "ambiguity", answers: { [activeItem.key]: answer.value } };
    onBatchAnswer(batch, nextUnansweredAfter?.key);
  };

  const impactSummary = preview !== undefined && preview.hasStructuralImpact ? (
    <div className="decision-impact-card" role="status">
      <div className="decision-impact-head">
        <h3>What this choice changes</h3>
        {preview.viewKey === undefined ? null : (
          <Button
            ref={previewTriggerRef}
            variant="ghost"
            aria-expanded={previewOpen}
            onClick={onTogglePreview}
          >
            {previewOpen ? "Hide architecture preview" : "Preview on architecture"}
          </Button>
        )}
      </div>
      {preview.impactLines.length === 0 ? null : (
        <ul className="decision-impact-list">
          {preview.impactLines.map((line, idx) => <li key={idx}>{line}</li>)}
        </ul>
      )}
    </div>
  ) : preview !== undefined && preview.viewKey !== undefined && activeItem.decision !== undefined &&
    activeItem.decision.options.some((opt) => (opt.deltas?.length ?? 0) > 0) ? (
    <div className="decision-impact-card">
      <div className="decision-impact-head">
        <h3>Architecture impact</h3>
        <Button
          ref={previewTriggerRef}
          variant="ghost"
          aria-expanded={previewOpen}
          onClick={onTogglePreview}
        >
          {previewOpen ? "Hide architecture preview" : "Preview on architecture"}
        </Button>
      </div>
      <p className="overview-status">
        {selectedOption?.no_structural_change
          ? "Keeps the current services and connections as drafted."
          : "Select an option to preview how it changes the architecture."}
      </p>
    </div>
  ) : null;

  const pillList = unanswered.length > 0 ? unanswered : questions;
  const showStepperBar = focusedKey === undefined && pillList.length > 1;
  const cardProgress = showStepperBar ? undefined : progress;

  return (
    <section className="decision-stepper" aria-label="Design questions" onKeyDown={handleStepperKeyDown}>
      {showStepperBar ? (
        <div className="decision-stepper-bar" role="group" aria-label="Questions">
          {pillList.map((item, idx) => {
            const isCurrent = item.key === activeKey;
            const isStaged = stagedKeys.has(item.key) || item.answer !== undefined;
            const stepLabel = `Question ${idx + 1}`;
            return (
              <div
                key={item.key}
                className="decision-step-pill"
                data-current={isCurrent || undefined}
                data-staged={isStaged || undefined}
              >
                <span className="decision-step-dot" aria-hidden="true">
                  {isStaged ? <Icon name="check" /> : null}
                </span>
                <LinkButton
                  variant="quiet"
                  aria-current={isCurrent ? "step" : undefined}
                  aria-label={`${stepLabel}: ${item.text}`}
                  title={item.text}
                  onClick={() => onSelectKey(item.key, focusedKey !== undefined)}
                >
                  {stepLabel}
                </LinkButton>
              </div>
            );
          })}
          {batchMode ? (
            <span className="decision-stepper-status" role="status">
              <strong>{batchStagedCount} of {sameKindUnanswered.length}</strong> selected
            </span>
          ) : null}
        </div>
      ) : null}

      {activeItem.decision !== undefined ? (
        <QuestionCard
          key={activeItem.decision.key}
          question={activeItem.decision.prompt}
          explanation={activeItem.decision.architect_view}
          exampleCase={questionFlow?.examples[0]?.input}
          options={activeItem.decision.options.map(({ label, summary, commitment, no_structural_change }) => ({
            label, detail: formatOptionDetail(summary, commitment), inDraft: no_structural_change,
          }))}
          progress={cardProgress}
          answer={activeItem.answer}
          answerNotice={answerNotice}
          draft={displayDraft}
          disabled={disabled}
          submitLabel={submitLabel}
          submitEnabled={batchMode ? (hasMultipleToSubmit ? activeResolved !== undefined : batchStagedCount > 0 || activeResolved !== undefined) : undefined}
          extraActions={batchMode && hasMultipleToSubmit && batchStagedCount > 0 ? (
            <Button variant="secondary" disabled={disabled} onClick={() => onBatchAnswer(stagedBatch)}>
              {sendNowLabel}
            </Button>
          ) : undefined}
          impactSummary={impactSummary}
          onDraft={(nextDraft) => updateDraft(activeItem.key, nextDraft)}
          onAnswer={submitAnswer}
          onSkip={onSkip}
          onBack={onBack}
        />
      ) : activeItem.ambiguity !== undefined ? (
        <QuestionCard
          key={activeItem.ambiguity.id}
          question={activeItem.ambiguity.question}
          explanation={activeItem.ambiguity.explanation}
          options={activeItem.ambiguity.options.map((label) => ({
            label, inDraft: activeItem.ambiguity?.draft_option === label,
          }))}
          progress={cardProgress}
          answer={activeItem.answer}
          draft={activeDraft}
          disabled={disabled}
          submitLabel={submitLabel}
          submitEnabled={batchMode ? (hasMultipleToSubmit ? activeResolved !== undefined : batchStagedCount > 0) : undefined}
          extraActions={batchMode && hasMultipleToSubmit && batchStagedCount > 0 ? (
            <Button variant="secondary" disabled={disabled} onClick={() => onBatchAnswer(stagedBatch)}>
              {sendNowLabel}
            </Button>
          ) : undefined}
          onDraft={(nextDraft) => updateDraft(activeItem.key, nextDraft)}
          onAnswer={submitAnswer}
          onSkip={onSkip}
          onBack={onBack}
        />
      ) : null}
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
  decision: StudioDecision | undefined;
  option: StudioDecisionOption | undefined;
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
