// The Design studio keeps every proposal tab, inline decision stepper, live
// option-impact preview, flow lane, and agreement action on one non-morphing surface.
import React, { useRef, useState } from "react";
import {
  Badge, Button, DesignDiagram, DesignStudioHeader, FlowStepLane, FlowTimeline, Icon, Ledger, LedgerRow, LinkButton, ModalDialog,
  PillSwitch, RowRequest, SplitPane, StageLead, StageRail, Textarea, WorkspaceLink, WorkspaceStage, renderMessageMarkdown, type QuestionDraft,
} from "../../ui";
import { saveStoredValue } from "../../browser-storage";
import { designChangePosition, designPath, diagramChanges, formatChangedDocTitle, hasDesignComparison, highlightedPath, startFlow } from "../../domain/design-path";
import type { AnswerReceiptAddress, DesignPosition, WalkPosition, WorkspaceAddress } from "../../domain/journey";
import { agreementBlockerPersonText, formatBranchLabel } from "../../domain/roles";
import type {
  ChangeCard, DecisionSubmission, DesignUpdate, ProposedRevision, StudioFlow, StudioSnapshot, RevisionOption,
} from "../../types";
import type { Outcome } from "../../transport";
import {
  proposalDecisionStorageKey, readProposalAnswer, readProposalRevisionDrafts, savedUpdateAnswers,
  type DesignNoteDraft,
} from "../../workspace-route";
import {
  DecisionImpactRail, DecisionStepper, EarlierDecision, appliedFinalizedPromise, proposalQuestions, type ProposalQuestionItem,
} from "./decision-stepper";
import { ProposalAgreement, type ProposalAgreementProps } from "./proposal-agreement";
import { ProposalCarriedAnswers } from "./proposal-carried-answers";
import { AnswerReceipt, savedReceiptChoices, type ReceiptDraftActions } from "./answer-receipt";
import { UnsentAnswer } from "./unsent-answer";

// OpenDesignAction pairs a design version's visible name with its navigation.
interface OpenDesignAction {
  label: string;
  open: () => void;
}

interface ProposalViewProps {
  changeID: string;
  revision: ChangeCard | ProposedRevision;
  snapshot: StudioSnapshot;
  decisionKey: string | undefined;
  receipt: AnswerReceiptAddress | undefined;
  receiptUpdate: DesignUpdate | undefined;
  designUpdates: readonly DesignUpdate[];
  questionsToAnswer: ReadonlySet<string>;
  deferred: boolean;
  original: React.ReactNode;
  architectWork?: React.ReactNode;
  architectSummary?: React.ReactNode;
  updateNotice?: React.ReactNode;
  receiptDrafts?: ReceiptDraftActions;
  designUpdatesAction?: React.ReactNode;
  boundary?: React.ReactNode;
  privateSources?: React.ReactNode;
  disabled: boolean;
  error: string | null;
  draft: QuestionDraft;
  activeNote: DesignNoteDraft | null;
  sendingNote: boolean;
  onDraft: (draft: QuestionDraft, question: string) => void;
  onSendUnsentAnswer: (question: string | undefined, words: string) => Promise<boolean>;
  openCurrent?: OpenDesignAction;
  onOpenAgreed?: () => void;
  agreement: ProposalAgreementProps;
  walkFlows: StudioFlow[];
  onWalk: (position: WalkPosition) => void;
  designAddress: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  onOpenChannel?: () => void;
  onOpenUpdate: (id: string) => void;
  onDecision: (key: string | undefined) => void;
  onAnswer: (question: ProposalQuestionItem, answer: DecisionSubmission["answer"], nextDecision?: string, draftUpdateID?: string) =>
    Promise<{ ok: boolean } | undefined>;
  onChangeAnswer: (updateID: string, answer: DecisionSubmission) => Promise<Outcome<DesignUpdate> | undefined>;
  onDefer?: () => void;
  replacingBuild: boolean;
  onDecline?: () => void;
  onCorrect: (subject: string) => void;
  onDraftNote: (words: string) => void;
  onCancelNote: () => void;
  onSendNote: () => void;
}

// ProposalView presents the owner's evaluated facts and gate on one unified
// tabbed Design studio without morphing between separate page layouts.
export function ProposalView({
  changeID, revision, snapshot, decisionKey, receipt, receiptUpdate, designUpdates, questionsToAnswer, deferred, original,
  updateNotice, receiptDrafts, designUpdatesAction, boundary, privateSources, architectWork, architectSummary,
  disabled, error, draft, activeNote, sendingNote, onDraft, onSendUnsentAnswer, openCurrent, onOpenAgreed,
  agreement, walkFlows, onWalk, designAddress, onNavigate, onOpenChannel, onOpenUpdate,
  onDecision, onAnswer, onChangeAnswer, onDefer, replacingBuild, onDecline,
  onCorrect, onDraftNote, onCancelNote, onSendNote,
}: ProposalViewProps) {
  const [declining, setDeclining] = useState(false);
  const [reviewOpen, setReviewOpen] = useState(false);
  const [checksOpen, setChecksOpen] = useState(false);
  const [answersOpen, setAnswersOpen] = useState(false);
  const [assumptionsOpen, setAssumptionsOpen] = useState(false);
  const [flowKey, setFlowKey] = useState<string>();
  const [requestOpen, setRequestOpen] = useState(false);
  const [inlineDrafts, setInlineDrafts] = useState<Record<string, QuestionDraft>>({});
  const [answerEdit, setAnswerEdit] = useState<{
    scope: string; key: string; later?: DecisionSubmission; error?: string;
  }>();
  const [preview, setPreview] = useState<{ decision: string; option: string }>();
  const previewTriggerRef = useRef<HTMLButtonElement | null>(null);

  const submittedRequest = (
    <LinkButton variant="text" aria-haspopup="dialog" onClick={() => setRequestOpen(true)}>
      Read your request
    </LinkButton>
  );
  const overviewAddress: WorkspaceAddress = { kind: "change", id: changeID, proposal: { revision: revision.request_revision } };
  const canAgree = snapshot.agreement?.state === "ready";
  const firstWalk = snapshot.compared_with === "none";
  const canDecline = onDecline !== undefined;
  const declineLabel = replacingBuild ? "Discard update" : "Decline proposal";
  const changedDocs = replacingBuild && snapshot.compared_with === "confirmed_revision"
    ? snapshot.changes.filter((change) => change.kind === "doc") : [];
  const findings = snapshot.skeptic_findings;
  const repairIDs = new Set(snapshot.agreement?.blockers
    .filter((item) => item.kind === "defect").map((item) => item.target_key));
  const repairs = findings.filter((item) => repairIDs.has(item.id));
  const fixes = findings.filter((item) => !repairIDs.has(item.id) && item.rechecks.at(-1)?.outcome === "passed").length;
  const editScope = JSON.stringify([revision.request_revision, receipt]);
  const openEdit = answerEdit?.scope === editScope ? answerEdit : undefined;
  const editingAnswer = openEdit?.key;
  const laterAnswer = openEdit?.later;

  const questions = proposalQuestions(snapshot, revision);
  const answered = questions.filter((item) => item.answer !== undefined);
  const earlier = questions.filter((item) => item.earlier !== undefined);
  const unanswered = questions.filter((item) => questionsToAnswer.has(item.key));
  const receiptChoices = savedReceiptChoices(receipt, receiptUpdate, snapshot);
  const removedAnswers = readProposalRevisionDrafts(changeID, revision.request_revision)
    .filter((draft) => !questions.some((item) => item.key === draft.decisionKey));
  const stagedQuestion = questions.find((item) => {
    const key = proposalDecisionStorageKey(changeID, revision.request_revision, item.key);
    const saved = inlineDrafts[key] ?? readProposalAnswer(key);
    return saved.choice !== "" || saved.words !== "";
  });

  const nextQuestion = unanswered.find((item) => !receiptChoices.has(item.key));
  const activeQuestionKey = editingAnswer ?? (receiptChoices.size > 0 ? nextQuestion?.key
    : decisionKey ?? stagedQuestion?.key ?? nextQuestion?.key);
  const showInlineStepper = activeQuestionKey !== undefined && laterAnswer === undefined;
  const activeQuestion = questions.find((item) => item.key === activeQuestionKey);
  const removingQuestion = activeQuestion?.removal !== undefined || activeQuestion?.earlierAnswerReview?.change === "removed";
  const readAgreed = decisionKey === undefined || !removingQuestion ? onOpenAgreed : undefined;
  const previewOption = preview?.decision === activeQuestionKey
    ? activeQuestion?.decision?.options.find((option) => option.label === preview?.option)
    : undefined;
  const previewOpen = previewOption !== undefined;
  const flow = snapshot.flows.find((item) => item.key === (activeQuestion?.decision?.flow_key ?? flowKey));
  const questionIndex = unanswered.findIndex((item) => item.key === activeQuestionKey);
  const followingQuestion = questionIndex < 0 ? undefined : unanswered[questionIndex + 1];
  const skipQuestion = followingQuestion === undefined ? undefined : () => onDecision(followingQuestion.key);

  const assumptions = snapshot.flows.flatMap((entry) => entry.steps.flatMap((step) =>
    step.assumptions.map((text) => ({ text, flow: entry.title, step: step.summary, key: entry.key + "/" + step.key + "/" + text })),
  ));
  const blockers = snapshot.agreement?.blockers ?? [];
  const designChecks = blockers.filter((item) => item.kind === "evaluation_failed" || item.kind === "evaluation_not_run" ||
    item.kind === "diagnostic" || item.kind === "missing_specification" || item.kind === "missing_flow_or_example");
  const onlyEvaluation = blockers.length > 0 &&
    blockers.every(({ kind }) => kind === "evaluation_not_run" || kind === "evaluation_running" || kind === "evaluation_failed");
  const readyToWalk = walkFlows.length > 0 && (canAgree || snapshot.agreement?.state === "skeptic_running" || onlyEvaluation);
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

  function rowNoteFor(subject: string): DesignNoteDraft | null {
    return activeNote !== null &&
      activeNote.context.kind === "correction" &&
      activeNote.changeID === changeID &&
      activeNote.subject === subject
      ? activeNote
      : null;
  }

  function toggleCorrection(subject: string) {
    if (rowNoteFor(subject) !== null) onCancelNote();
    else onCorrect(subject);
  }

  function renderCorrectionBox(subject: string): React.ReactNode | undefined {
    const current = rowNoteFor(subject);
    if (current === null) return undefined;
    return (
      <RowRequest
        words={current.words}
        saving={sendingNote}
        disabled={disabled}
        error={current.error}
        onWords={onDraftNote}
        onCancel={onCancelNote}
        onSend={onSendNote}
      />
    );
  }

  const closePreview = () => {
    setPreview(undefined);
    window.requestAnimationFrame(() => {
      previewTriggerRef.current?.focus({ preventScroll: true });
      previewTriggerRef.current?.scrollIntoView({ block: "nearest" });
    });
  };
  function openPreview(option: RevisionOption, trigger: HTMLButtonElement) {
    if (activeQuestionKey === undefined) return;
    if (previewOption === option) closePreview();
    else {
      previewTriggerRef.current = trigger;
      setPreview({ decision: activeQuestionKey, option: option.label });
    }
  }
  function finishEdit() {
    setAnswerEdit((current) => current?.scope === editScope ? undefined : current);
  }
  function draftChoice(key: string, nextDraft: QuestionDraft, updateID?: string) {
    const storage = proposalDecisionStorageKey(changeID, revision.request_revision, key, updateID);
    const question = questions.find((item) => item.key === key)?.text;
    saveStoredValue(storage, nextDraft.words === "" ? null : JSON.stringify({ ...nextDraft, question }));
    setInlineDrafts((previous) => ({ ...previous, [storage]: nextDraft }));
  }
  async function sendAnswer(question: ProposalQuestionItem, answer: DecisionSubmission["answer"]) {
    const updateID = receiptChoices.get(question.key)?.updateID;
    if (editingAnswer === question.key && updateID !== undefined) {
      const submission = { decision_key: question.key, answer };
      setAnswerEdit({ scope: editScope, key: question.key });
      const result = await onChangeAnswer(updateID, submission);
      if (result?.ok) {
        draftChoice(question.key, { choice: "", words: "" }, updateID);
        finishEdit();
      } else if (result !== undefined) {
        setAnswerEdit((current) => current?.scope !== editScope || current.key !== question.key ? current
          : result.body?.name === "answer_update_started" ? { ...current, later: submission }
            : { ...current, error: result.message });
      }
      return;
    }
    finishEdit();
    onAnswer(question, answer, nextUnansweredDecisionKey(unanswered, question.key));
  }
  const savedReceipt = receiptChoices.size === 0 ? null : (
    <>
      <AnswerReceipt key={receiptUpdate?.update_id} changeID={changeID} update={receiptUpdate} choices={[...receiptChoices.values()]}
        compact={nextQuestion !== undefined} disabled={disabled} editing={editingAnswer}
        draftActions={receiptDrafts}
        onChange={(key) => {
          if (key === editingAnswer) finishEdit();
          else setAnswerEdit({ scope: editScope, key });
        }} onOpenChannel={onOpenChannel} onOpenUpdate={onOpenUpdate} onNavigate={onNavigate} />
      {openEdit?.error === undefined ? null : <p className="workspace-error" role="alert">{openEdit.error}</p>}
      {laterAnswer === undefined ? null : (
        <div className="answer-receipt-confirm">
          <p>The Architect has started on these answers. A change will apply after it finishes.</p>
          <div className="workspace-actions">
            <Button variant="primary" disabled={disabled} onClick={async () => {
              const question = questions.find((item) => item.key === laterAnswer.decision_key);
              if (question !== undefined && (await onAnswer(
                question, laterAnswer.answer, undefined, receiptChoices.get(question.key)?.updateID,
              ))?.ok) {
                draftChoice(question.key, { choice: "", words: "" }, receiptChoices.get(question.key)?.updateID);
                finishEdit();
              }
            }}>Send it</Button>
            <Button variant="ghost" disabled={disabled} onClick={finishEdit}>Keep my answer</Button>
          </div>
        </div>
      )}
    </>
  );
  const savedChoice = editingAnswer === undefined ? undefined : receiptChoices.get(editingAnswer);
  const editingUpdate = savedChoice?.updateID;
  const editorQuestions = savedChoice === undefined ? questions : questions.map((question) => question.key === savedChoice.key
    ? { ...question, answer: savedChoice.answer, answerStatus: undefined } : question);
  const activeDraftKey = activeQuestionKey === undefined || (decisionKey === activeQuestionKey && editingAnswer === undefined)
    ? undefined : proposalDecisionStorageKey(changeID, revision.request_revision, activeQuestionKey, editingUpdate);
  const activeDraft = activeDraftKey === undefined ? draft : inlineDrafts[activeDraftKey] ?? readProposalAnswer(activeDraftKey);
  const reviewLater = deferred ? <span className="proposal-deferred">Kept for later</span>
    : onDefer === undefined ? undefined : <Button variant="ghost" disabled={disabled} onClick={onDefer}>Not now</Button>;
  const questionCard = showInlineStepper && activeQuestionKey !== undefined ? (
    <DecisionStepper
      questionIdentity={JSON.stringify([changeID, revision.request_revision, activeQuestionKey])}
      snapshot={snapshot} questions={editorQuestions} activeKey={activeQuestionKey} draft={activeDraft}
      disabled={disabled} previewOption={previewOption} onPreview={openPreview}
      reviewLater={reviewLater}
      onDraft={(nextDraft) => {
        if (decisionKey === activeQuestionKey && editingAnswer === undefined && activeQuestion !== undefined) {
          onDraft(nextDraft, activeQuestion.text);
        } else {
          draftChoice(activeQuestionKey, nextDraft, editingUpdate);
        }
      }} onAnswer={(question, answer) => void sendAnswer(question, answer)} onNavigate={onNavigate}
      onSkip={decisionKey === undefined || editingAnswer !== undefined ? undefined : skipQuestion}
      onBack={editingAnswer !== undefined ? finishEdit
        : decisionKey !== undefined && skipQuestion === undefined ? () => onDecision(undefined) : undefined}
      onLeaveRemoval={decisionKey === undefined ? undefined : () => onNavigate(designAddress({ kind: "overview" }))}
    />
  ) : null;
  const receiptNotice = savedReceipt === null ? undefined : updateNotice;

  const metadataItems: React.ReactNode[] = [];
  const wholeFlowLink = (flowKey: string) => (
    <WorkspaceLink variant="accent" address={designAddress({ kind: "overview", flowKey })} onNavigate={onNavigate}>
      Read the whole flow <Icon name="arrow" />
    </WorkspaceLink>
  );
  if (earlier.length > 0 || answered.some((item) => !receiptChoices.has(item.key))) {
    metadataItems.push(
      <LinkButton key="answers" variant="text" onClick={() => setAnswersOpen(true)}>
        {earlier.length > 0 ? "Design decisions" : answered.length === 1 ? "1 answer" : `${answered.length} answers`}
      </LinkButton>,
    );
  }
  if (assumptions.length > 0) {
    metadataItems.push(
      <LinkButton key="assumptions" variant="text" onClick={() => setAssumptionsOpen(true)}>
        {assumptions.length === 1 ? "1 assumption" : `${assumptions.length} assumptions`}
      </LinkButton>,
    );
  }
  if (findings.length > 0) {
    metadataItems.push(
      <LinkButton key="review" variant="text" onClick={() => setReviewOpen(true)}>
        {fixes === 0 ? "Review record" : fixes === 1 ? "1 review fix" : `${fixes} review fixes`}
      </LinkButton>,
    );
  }
  if (privateSources !== undefined && privateSources !== null) {
    metadataItems.push(<React.Fragment key="sources">{privateSources}</React.Fragment>);
  }

  const modals = <>
    <ModalDialog id="workspace-submitted-request" variant="sheet" open={requestOpen}
      title="Your request" onClose={() => setRequestOpen(false)}>
      {original}
    </ModalDialog>
    <ModalDialog id="workspace-decline-proposal" open={declining && canDecline}
      title={replacingBuild ? "Discard this update?" : "Decline this proposal?"}
      onClose={() => setDeclining(false)} footer={<Button variant="primary" disabled={disabled}
        onClick={() => { setDeclining(false); onDecline?.(); }}>{declineLabel}</Button>}>
      <p>Continue with the design you already agreed to.</p>
    </ModalDialog>
    <ModalDialog id="workspace-review-record" open={reviewOpen} title="Independent review" onClose={() => setReviewOpen(false)}>
      {findings.length > 0 ? (
        <Ledger label="Review record">
          {findings.map((item) => (
            <LedgerRow key={item.id}>
              <strong>{item.title}</strong>
              {renderMessageMarkdown(item.skeptic_view, { softBreak: "space" })}
              {item.rechecks.map((check, index) => (
                <div key={index}><strong>{check.outcome === "passed" ? "Now" : "Recheck failed"}</strong>{renderMessageMarkdown(check.observation, { softBreak: "space" })}</div>
              ))}
              {item.kept_as_designed === undefined ? null : (
                <div><strong>Kept as designed</strong>{renderMessageMarkdown(item.kept_as_designed.reason, { softBreak: "space" })}</div>
              )}
              {repairIDs.has(item.id) ? (
                <p className="overview-status">
                  {snapshot.defects_to_recheck.includes(item.id)
                    ? "Waiting for the Skeptic to recheck the repair."
                    : "The Architect is revising this part of the design."}
                </p>
              ) : null}
              {item.addressed_by_decision_key === undefined ? null : (
                <LinkButton variant="text" onClick={() => {
                  setReviewOpen(false);
                  onDecision(item.addressed_by_decision_key);
                }}>Open the linked question</LinkButton>
              )}
            </LedgerRow>
          ))}
        </Ledger>
      ) : snapshot.skeptic_status === "reviewed" ? <p>The Skeptic reviewed this proposal and found no issues.</p>
        : <p>The independent review has yet to report on this proposal.</p>}
    </ModalDialog>
    <ModalDialog id="workspace-proposal-answers" open={answersOpen} title={earlier.length > 0 ? "Design decisions" : "Your answers"} onClose={() => setAnswersOpen(false)}>
      {answered.length === 0 ? null : <p className="overview-status">Changing an answer updates the proposal.</p>}
      <Ledger label="Recorded answers">
        {answered.map((item) => {
          const promise = appliedFinalizedPromise(item);
          return (
          <LedgerRow key={item.key} correction={{ label: "Edit answer: " + item.text, disabled, onClick: () => {
            setAnswersOpen(false);
            onDecision(item.key);
          } }}>
            <strong>{item.text}</strong>
            {item.answer === undefined ? null : renderMessageMarkdown(item.answer, { softBreak: "space" })}
            {promise === undefined ? null : <span> This draft promises: {promise}</span>}
          </LedgerRow>
          );
        })}
        {earlier.map((item) => item.earlier === undefined ? null : <LedgerRow key={item.key}>
          <strong>{item.text}</strong>
          <EarlierDecision decisionKey={item.key} standing={item.earlier} implemented={item.decision?.options.find((option) => option.in_draft)} onNavigate={(target) => {
            setAnswersOpen(false);
            onNavigate(target);
          }} />
        </LedgerRow>)}
      </Ledger>
    </ModalDialog>
    <ModalDialog id="workspace-proposal-assumptions" open={assumptionsOpen} title="What the Architect assumed" onClose={() => setAssumptionsOpen(false)}>
      <p className="overview-status">
        {assumptions.length === 1 ? "One detail" : `${assumptions.length} details`} your request leaves to common sense. Each is written as what will happen. Change any of them by saying what should happen instead.
      </p>
      <Ledger label="Design assumptions">
        {assumptions.map((item) => {
          const subject = `${item.flow} · ${item.step}\n${item.text}`;
          return (
            <LedgerRow
              key={item.key}
              correction={{
                label: "Correct " + item.text,
                expanded: rowNoteFor(subject) !== null,
                disabled,
                onClick: () => toggleCorrection(subject),
              }}
              request={renderCorrectionBox(subject)}
            >
              <strong>{item.text}</strong>
              <p>{item.flow} · {item.step}</p>
            </LedgerRow>
          );
        })}
      </Ledger>
    </ModalDialog>
    <ModalDialog id="workspace-design-checks" open={checksOpen} title="Design checks" onClose={() => setChecksOpen(false)}>
      {designChecks.length === 0 ? <p>The design checks have passed.</p> : (
        <Ledger label="Checks that need work">
          {designChecks.map((item) => <LedgerRow key={item.kind + item.message}>{agreementBlockerPersonText(item)}</LedgerRow>)}
        </Ledger>
      )}
    </ModalDialog>
  </>;

  const statusNotices = <>
    {savedReceipt === null ? updateNotice : undefined}
    {snapshot.stale ? <p className="overview-status">Showing the last evaluated design.</p> : null}
    {error === null ? null : <p className="workspace-error" role="alert">{error}</p>}
    {removedAnswers.map((draft) => <UnsentAnswer key={draft.key} draft={draft} disabled={disabled} onSend={onSendUnsentAnswer} />)}
    {openCurrent === undefined && readAgreed === undefined ? null : (
      <div className="workspace-actions">
        {openCurrent === undefined ? null : <Button variant="secondary" onClick={openCurrent.open}>{openCurrent.label}</Button>}
        {readAgreed === undefined ? null : <LinkButton variant="text" onClick={readAgreed}>Read agreed design</LinkButton>}
      </div>
    )}
    {changedDocs.length === 0 ? null : <div className="workspace-actions">
      <span>Changed documents</span>
      {changedDocs.map((change) => <WorkspaceLink key={change.key}
        address={designAddress(designChangePosition(change))} onNavigate={onNavigate}>{formatChangedDocTitle(change.title)}</WorkspaceLink>)}
    </div>}
  </>;

  // Focused question view (opened from Needs you, a review finding, or editing a recorded answer).
  if (decisionKey !== undefined) {
    const questionFlow = removingQuestion ? undefined
      : activeQuestion?.decision?.flow_key !== undefined
      ? snapshot.flows.find((item) => item.key === activeQuestion.decision?.flow_key)
      : snapshot.flows[0];
    return (
      <WorkspaceStage layout="split" view="proposal" question>
        <StageLead>
          <h1 className="highbay-visually-hidden">{revision.summary}</h1>
          {statusNotices}
          {savedReceipt}
          {questionCard}
          {receiptNotice}
        </StageLead>
        {removingQuestion ? null : (
          <StageRail
            title={previewOpen ? undefined : questionFlow !== undefined ? "This is about" : "Submitted request"}
            label={previewOpen ? "Architecture impact" : questionFlow !== undefined ? "This is about" : "Submitted request"}
            action={previewOpen ? undefined : questionFlow === undefined ? submittedRequest : wholeFlowLink(questionFlow.key)}
          >
            <DecisionImpactRail
              snapshot={snapshot}
              decision={activeQuestion?.decision}
              option={previewOption}
              questionFlow={questionFlow}
              previewOpen={previewOpen}
              onClosePreview={closePreview}
              designAddress={designAddress}
              onNavigate={onNavigate}
              fallback={null}
            />
          </StageRail>
        )}
        {modals}
      </WorkspaceStage>
    );
  }

  const walkLeads = canAgree && readyToWalk && !agreement.prominent;
  const agreementReassurance = !canAgree
    ? undefined
    : replacingBuild
      ? "Keeps your working copies and commits. Highbay carries forward what still applies and checks the updated build again."
      : walkFlows.length === 0
        ? "Agrees to this proposal and its design doc. You can pause the build at any time. Building deploys nothing."
        : "Agreeing starts the build from this proposal and its design doc (deploys nothing).";
  const agreementBlock = <ProposalCarriedAnswers carries={revision.question_carries} decisions={snapshot.decisions}>
    {(missingCarry) => <ProposalAgreement {...agreement}
      blocker={missingCarry ? { message: "Reopen the proposal to review the earlier choices before Agreement." }
        : designChecks.length === 0 ? (evaluationRunning ? { message: checksLabel } : agreement.blocker)
        : { message: checksLabel, onOpenChecks: () => setChecksOpen(true) }}
      reassurance={agreementReassurance}
      walkAction={!readyToWalk ? undefined : (
        <Button variant={walkLeads ? "primary" : "secondary"} onClick={() => onWalk(startFlow(walkFlows[0]))}>
          {firstWalk ? "Walk the design" : "Walk what changed"} · {walkFlows.length} {walkFlows.length === 1 ? "flow" : "flows"}
        </Button>
      )}
      moreActions={(reviewLater === undefined || questionCard !== null) && !canDecline ? undefined : <>
        {questionCard === null ? reviewLater : null}
        {canDecline ? <Button variant="ghost" disabled={disabled} onClick={() => setDeclining(true)}>{declineLabel}</Button> : null}
      </>} />}
  </ProposalCarriedAnswers>;

  // Unified Design Studio header shared across walk-ready and in-progress states.
  const studioHeader = (
    <DesignStudioHeader
      title={revision.summary}
      activeTab="overview"
      showChanges={hasDesignComparison(snapshot)}
      overviewAddress={overviewAddress}
      designAddress={designAddress}
      onNavigate={onNavigate}
      notices={statusNotices}
      titleAction={submittedRequest}
      actions={architectSummary === undefined && designUpdatesAction === undefined ? undefined : (
        <div className="proposal-header-tools">{architectSummary}{designUpdatesAction}</div>
      )}
    />
  );

  if (readyToWalk && savedReceipt === null && stagedQuestion === undefined) {
    return (
      <WorkspaceStage layout="overview" view="proposal" readyWalk>
        {studioHeader}
        <ProposalPreview
          snapshot={snapshot}
          flows={walkFlows}
          questionsToAnswer={questionsToAnswer}
          disabled={disabled}
          onWalk={onWalk}
          designAddress={designAddress}
          onNavigate={onNavigate}
          isSubjectOpen={(subject) => rowNoteFor(subject) !== null}
          onToggleCorrection={toggleCorrection}
          renderCorrectionBox={renderCorrectionBox}
          metadata={metadataItems}
          boundary={boundary}
          actions={agreementBlock}
          architectWork={architectWork}
        />
        {modals}
      </WorkspaceStage>
    );
  }

  const questionFlow = activeQuestion === undefined ? undefined : activeQuestion.decision?.flow_key !== undefined
    ? snapshot.flows.find((item) => item.key === activeQuestion.decision?.flow_key) : snapshot.flows[0];
  const questionRail = showInlineStepper || savedReceipt !== null;
  return (
    <WorkspaceStage layout="overview" view="proposal" readyWalk={false}>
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
              <div className="review-summary-head">
                <div className="review-summary-title">
                  <h2>Independent review</h2>
                  <Badge variant="warning">
                    {repairs.length === 1 ? "1 item being addressed" : `${repairs.length} items being addressed`}
                  </Badge>
                </div>
                <Button variant="ghost" aria-haspopup="dialog" onClick={() => setReviewOpen(true)}>
                  Open review record
                </Button>
              </div>
              <p className="overview-status">
                The independent reviewer noted {repairs.length === 1 ? "one area" : `${repairs.length} areas`} the Architect is refining before agreement opens.
              </p>
            </section>
          ) : null}
          {metadataItems.length > 0 ? (
            <nav className="walk-foot" aria-label="Design details">{metadataItems}</nav>
          ) : null}
          {snapshot.flows.length > 0 ? (
            <section className="proposal-section">
              <div className="section-heading">
                <h2>{flow?.title ?? "Flows"}</h2>
                {flow === undefined ? null : (
                  <LinkButton variant="text" onClick={() => setFlowKey(undefined)}>All flows</LinkButton>
                )}
              </div>
              {flow === undefined ? (
                <Ledger label="Flows">
                  {snapshot.flows.map((item) => (
                    <LedgerRow
                      key={item.key}
                      correction={{
                        label: "Correct " + item.title,
                        expanded: rowNoteFor(item.title) !== null,
                        disabled,
                        onClick: () => toggleCorrection(item.title),
                      }}
                      request={renderCorrectionBox(item.title)}
                    >
                      <LinkButton variant="text" onClick={() => setFlowKey(item.key)}>{item.title}</LinkButton>
                      {item.description === undefined ? null : <p>{item.description}</p>}
                    </LedgerRow>
                  ))}
                </Ledger>
              ) : (
                <ProposalFlow
                  flow={flow}
                  disabled={disabled}
                  isSubjectOpen={(subject) => rowNoteFor(subject) !== null}
                  onToggleCorrection={toggleCorrection}
                  renderCorrectionBox={renderCorrectionBox}
                />
              )}
            </section>
          ) : null}
          {boundary === undefined ? null : (
            <section className="proposal-section">
              <h2>System boundary</h2>
              <div className="surface-card">{boundary}</div>
            </section>
          )}
          {receiptNotice === undefined ? agreementBlock : questionCard === null ? receiptNotice : null}
          {questionRail ? null : architectWork}
        </StageLead>
        {questionRail ? (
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
              previewOpen={previewOpen}
              onClosePreview={closePreview}
              designAddress={designAddress}
              onNavigate={onNavigate}
              fallback={original}
            />
            {architectWork}
          </StageRail>
        ) : null}
      </div>
      {modals}
    </WorkspaceStage>
  );
}

// ProposalVersionNotice gives a person editing an older proposal a way to open the new one.
export function ProposalVersionNotice({ onReview }: { onReview: () => void }) {
  return (
    <div className="workspace-actions proposal-version-notice">
      <Button variant="primary" onClick={onReview}>Review updated proposal</Button>
      <p className="proposal-agreement-note" role="status">New proposal available</p>
    </div>
  );
}

// ProposalReadFallback keeps a saved answer accessible when its original form is unavailable.
export function ProposalReadFallback({
  error, answer, notice, receipt, earlierDesign, decisionKey, onRetry, openCurrent, onAsk,
}: {
  error: string | null;
  answer: string;
  notice?: React.ReactNode;
  receipt?: React.ReactNode;
  earlierDesign?: StudioSnapshot;
  decisionKey?: string;
  onRetry?: () => void;
  openCurrent?: OpenDesignAction;
  onAsk?: () => void;
}) {
  const question = earlierDesign?.decisions.find((item) => item.key === decisionKey);
  const flow = question === undefined ? undefined : earlierDesign?.flows.find((item) => item.key === question.flow_key);
  return (
    <WorkspaceStage layout={flow === undefined ? "solo" : "split"}>
      <StageLead>
        {notice !== undefined ? (
          <h1>{question?.prompt ?? (answer === "" ? "Review the new proposal" : "Your unsent answer")}</h1>
        ) : error === null ? <p>Opening request…</p> : (
          <>
            <h1>Could not read the design for this request.</h1>
            <p role="alert">{error}</p>
          </>
        )}
        {receipt}
        {answer === "" ? null : <Textarea aria-label="Unsent answer" value={answer} readOnly rows={3} />}
        {notice}
        {onRetry === undefined ? null : (
          <div className="workspace-actions">
            <Button variant="primary" onClick={onRetry}>Retry</Button>
            {openCurrent === undefined ? null : <Button variant="secondary" onClick={openCurrent.open}>{openCurrent.label}</Button>}
            {onAsk === undefined ? null : <Button variant="ghost" onClick={onAsk}>Ask Architect to repair</Button>}
          </div>
        )}
      </StageLead>
      {flow === undefined ? null : (
        <StageRail title="This is about">
          <FlowTimeline flow={flow} activeStepKey={question?.step_key} />
        </StageRail>
      )}
    </WorkspaceStage>
  );
}

// ProposalPreview renders DDD's walk-ready split: cases to check and flow rows beside sticky C4 architecture.
function ProposalPreview({
  snapshot, flows, questionsToAnswer, disabled, onWalk, designAddress, onNavigate,
  isSubjectOpen, onToggleCorrection, renderCorrectionBox,
  metadata, boundary, actions, architectWork,
}: {
  snapshot: StudioSnapshot;
  flows: StudioFlow[];
  questionsToAnswer: ReadonlySet<string>;
  disabled: boolean;
  onWalk: (position: WalkPosition) => void;
  designAddress: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  isSubjectOpen: (subject: string) => boolean;
  onToggleCorrection: (subject: string) => void;
  renderCorrectionBox: (subject: string) => React.ReactNode | undefined;
  metadata: readonly React.ReactNode[];
  boundary?: React.ReactNode;
  actions: React.ReactNode;
  architectWork?: React.ReactNode;
}) {
  const [picked, setPicked] = useState<{ flowKey: string; exampleKey?: string }>();
  const [showUnchanged, setShowUnchanged] = useState(false);
  const changed = new Set(flows.map(({ key }) => key));
  const unchanged = snapshot.flows.filter(({ key }) => !changed.has(key));
  const caseFlows = flows.filter((item) => item.examples.length > 0);
  const activeFlow = snapshot.flows.find((item) => item.key === picked?.flowKey) ?? caseFlows[0] ?? flows[0];
  const activeExample = activeFlow?.examples.find((item) => item.key === picked?.exampleKey) ?? activeFlow?.examples[0];
  const path = activeFlow === undefined ? undefined :
    designPath(activeFlow, snapshot.trace_ticks, activeExample === undefined ? undefined : { kind: "example", key: activeExample.key });
  const previewViewKey = snapshot.proposal_view_key ?? snapshot.services_views[0]?.view_key ?? snapshot.system_context_views[0]?.view_key;
  return (
    <div className="proposal-preview">
      <SplitPane
        storageKey="highbay:design-overview-split"
        layout="content"
        defaultRatio={0.56}
        minRatio={0.34}
        maxRatio={0.72}
        label="Resize design overview and architecture panes"
        primary={
          <div className="walk-ready-main">
        {caseFlows.length === 0 ? null : (
          <section className="proposal-section" aria-label="Cases to check">
            <div className="walk-section-head">
              <h2>Cases to check</h2>
              <p>The Architect chose examples from the proposal where a branch or an assumption changes what happens.</p>
            </div>
            <div className="walk-cases-list">
              {caseFlows.map((item) => {
                const show = item.key === activeFlow?.key && activeExample !== undefined ? activeExample : item.examples[0];
                if (show === undefined) return null;
                const flowAssumptions = item.steps.flatMap((step) => step.assumptions);
                const caseSubject = `${item.title} · ${show.title}`;
                const caseBox = renderCorrectionBox(caseSubject);
                return (
                  <article key={item.key} className="walk-case-card" data-lit={item.key === activeFlow?.key || undefined}>
                    <div className="walk-case-head">
                      <h3>{item.title}</h3>
                      {item.examples.length > 1 ? (
                        <PillSwitch label={item.title} options={item.examples.map((entry) => ({
                          key: entry.key,
                          label: entry.title,
                          selected: entry.key === show.key,
                          onSelect: () => setPicked({ flowKey: item.key, exampleKey: entry.key }),
                        }))} />
                      ) : null}
                    </div>
                    <p className="walk-outcome">
                      {show.input} <span className="walk-result"><span className="walk-then" aria-hidden="true">→</span> <strong>{show.expect}</strong></span>
                    </p>
                    {flowAssumptions.length === 0 ? null : (
                      <p className="walk-assumed"><strong>Assumed:</strong> {flowAssumptions[0]}</p>
                    )}
                    <div className="walk-card-actions">
                      <LinkButton
                        variant="text"
                        aria-expanded={isSubjectOpen(caseSubject)}
                        disabled={disabled}
                        onClick={() => onToggleCorrection(caseSubject)}
                      >
                        Change what happens
                      </LinkButton>
                      <LinkButton variant="text" onClick={() => onWalk({ kind: "flow", flowKey: item.key, path: { kind: "example", key: show.key } })}>
                        Walk this flow <Icon name="arrow" />
                      </LinkButton>
                    </div>
                    {caseBox === undefined ? null : <div className="row-request-slot">{caseBox}</div>}
                  </article>
                );
              })}
            </div>
          </section>
        )}
        <section className="proposal-section" aria-label="Flows">
          <div className="walk-section-head">
            <h2>{snapshot.compared_with === "none" ? "Flows" : "Changed flows"} <small>{flows.length}</small></h2>
          </div>
          <div className="overview-lanes" aria-label="Flows">
            {flows.map((item) => (
              <FlowStepLane
                key={item.key}
                flow={item}
                snapshot={snapshot}
                openDecisionKeys={questionsToAnswer}
                heading={<LinkButton variant="text" onClick={() => onWalk(startFlow(item))}>{item.title}</LinkButton>}
                contractAddress={(serviceKey) => designAddress({ kind: "contracts", serviceKey })}
                correction={{
                  label: "Correct " + item.title,
                  expanded: isSubjectOpen(item.title),
                  disabled,
                  onClick: () => onToggleCorrection(item.title),
                }}
                request={renderCorrectionBox(item.title)}
                onNavigate={onNavigate}
              />
            ))}
          </div>
          {unchanged.length === 0 ? null : <div className="walk-unchanged">
            <Button variant="ghost" aria-controls="proposal-unchanged-flows" aria-expanded={showUnchanged}
              onClick={() => setShowUnchanged(!showUnchanged)}>
              {showUnchanged
                ? "Hide unchanged"
                : `${unchanged.length} unchanged ${unchanged.length === 1 ? "flow" : "flows"} · Show unchanged`}
            </Button>
            <div hidden={!showUnchanged} id="proposal-unchanged-flows">
              <Ledger label="Unchanged flows">
                {unchanged.map(({ key, title }) => <LedgerRow key={key}>
                  <WorkspaceLink address={designAddress({ kind: "overview", flowKey: key })}
                    onNavigate={onNavigate}>{title}</WorkspaceLink>
                </LedgerRow>)}
              </Ledger>
            </div>
          </div>}
        </section>
        {metadata.length === 0 ? null : (
          <nav className="walk-foot" aria-label="Design details">{metadata}</nav>
        )}
        {boundary === undefined ? null : (
          <section className="proposal-section">
            <h2>System boundary</h2>
            <div className="surface-card">{boundary}</div>
          </section>
        )}
        {actions}
          </div>
        }
        secondary={
          previewViewKey === undefined && architectWork === undefined ? undefined : (
            <>
              {previewViewKey === undefined ? null : <aside className="overview-pane" aria-label="Architecture">
                <div className="overview-pane-head">
                  <h2>Architecture</h2>
                  <LinkButton variant="text" onClick={() => onNavigate(designAddress({ kind: "architecture" }))}>Open architecture <Icon name="arrow" /></LinkButton>
                </div>
                <DesignDiagram embedded scope={snapshot.proposal_view_key !== undefined ? "Design scope" : "Whole system"} snapshot={snapshot} viewKey={previewViewKey}
                  address={designAddress} onNavigate={onNavigate}
                  diffMarks={diagramChanges(snapshot)} highlightedKeys={activeFlow === undefined || path === undefined ? undefined : highlightedPath(activeFlow, path.ticks)}
                  dimUnhighlighted />
              </aside>}
              {architectWork}
            </>
          )
        }
      />
    </div>
  );
}

// ProposalFlow preserves the actual causal predecessors and authored branch labels.
function ProposalFlow({ flow, disabled, isSubjectOpen, onToggleCorrection, renderCorrectionBox }: {
  flow: StudioFlow;
  disabled: boolean;
  isSubjectOpen: (subject: string) => boolean;
  onToggleCorrection: (subject: string) => void;
  renderCorrectionBox: (subject: string) => React.ReactNode | undefined;
}) {
  const stepNames = new Map(flow.steps.map((step) => [step.key, step.summary]));
  return (
    <>
      <Ledger label={flow.title}>
        {flow.steps.map((step, index) => (
          <LedgerRow
            key={step.key}
            index={index + 1}
            correction={{
              label: "Correct " + step.summary,
              expanded: isSubjectOpen(step.summary),
              disabled,
              onClick: () => onToggleCorrection(step.summary),
            }}
            request={renderCorrectionBox(step.summary)}
          >
            <strong>{step.summary}</strong>
            {step.branch_label !== undefined && step.branch_label !== flow.steps[index - 1]?.branch_label ? (
              <p>{formatBranchLabel(step.branch_label)}</p>
            ) : null}
            {step.after.length === 0 ? null : (
              <p>After {step.after.map((key) => stepNames.get(key) ?? key).join(" and ")}</p>
            )}
            {step.assumptions.length === 0 ? null : <p>{step.assumptions.map((item) => `Assumed · ${item}`).join(" · ")}</p>}
          </LedgerRow>
        ))}
      </Ledger>
      {flow.examples.length === 0 ? null : <div className="proposal-section">
        <h3>Examples</h3>
        <Ledger label="Examples">
          {flow.examples.map((example) => (
            <LedgerRow key={example.key}><strong>{example.title}</strong><p>{example.input}</p><p>{example.expect}</p></LedgerRow>
          ))}
        </Ledger>
      </div>}
    </>
  );
}

// nextUnansweredDecisionKey selects the next unanswered question to open after
// answering currentKey, wrapping to an earlier unanswered question when the
// user answered out of order and returning undefined once no others remain or
// when editing an already-answered question.
export function nextUnansweredDecisionKey(
  unanswered: readonly { key: string }[],
  currentKey: string | undefined,
): string | undefined {
  const index = unanswered.findIndex((item) => item.key === currentKey);
  if (index < 0) return undefined;
  return (unanswered[index + 1] ?? unanswered.find((item) => item.key !== currentKey))?.key;
}
