// The proposal shows the evaluated design and keeps each action tied to the revision the person reads.
import React, { useState } from "react";
import { Button, DesignDiagram, Ledger, LedgerRow, LinkButton, ModalDialog, QuestionCard, WorkspaceLink, type QuestionDraft } from "../../ui";
import { designChangePosition, designPath, diagramChanges, highlightedPath, startFlow } from "../../domain/design-path";
import type { DesignPosition, WalkPosition, WorkspaceAddress } from "../../domain/journey";
import type {
  AnswerDecisionPayload, ChangeCard, ProposedRevision, StudioFlow, StudioSnapshot,
} from "../../types";
import { ProposalAgreement, type ProposalAgreementProps } from "./proposal-agreement";

interface ProposalViewProps {
  revision: ChangeCard | ProposedRevision;
  snapshot: StudioSnapshot;
  decisionKey: string | undefined;
  questionsToAnswer: ReadonlySet<string>;
  original: React.ReactNode;
  updateNotice?: React.ReactNode;
  boundary?: React.ReactNode;
  privateSources?: React.ReactNode;
  disabled: boolean;
  error: string | null;
  draft: QuestionDraft;
  onDraft: (draft: QuestionDraft) => void;
  onOpenCurrent?: () => void;
  onOpenAgreed?: () => void;
  agreement: ProposalAgreementProps;
  walkFlows: StudioFlow[];
  onWalk: (position: WalkPosition) => void;
  designAddress: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  onDecision: (key: string | undefined) => void;
  onAnswer: (key: string, answer: AnswerDecisionPayload["answer"], fromFlow: boolean) => void;
  onDefer?: () => void;
  replacingBuild: boolean;
  onDecline?: () => void;
  onCorrect: (subject: string) => void;
}

// ProposalView presents the owner's evaluated facts and gate without recomputing readiness.
export function ProposalView({
  revision, snapshot, decisionKey, questionsToAnswer, original, updateNotice, boundary, privateSources, disabled, error, draft, onDraft, onOpenCurrent, onOpenAgreed,
  agreement, walkFlows, onWalk, designAddress, onNavigate,
  onDecision, onAnswer, onDefer, replacingBuild, onDecline, onCorrect,
}: ProposalViewProps) {
  const [declining, setDeclining] = useState(false);
  const [reviewOpen, setReviewOpen] = useState(false);
  const [checksOpen, setChecksOpen] = useState(false);
  const [answersOpen, setAnswersOpen] = useState(false);
  const [assumptionsOpen, setAssumptionsOpen] = useState(false);
  const [flowKey, setFlowKey] = useState<string>();
  const decision = snapshot.decisions.find((item) => item.key === decisionKey);
  const ambiguity = revision.ambiguities?.find((item) => item.id === decisionKey);
  const flow = snapshot.flows.find((item) => item.key === (decision?.flow_key ?? flowKey));
  const canAgree = snapshot.agreement?.state === "ready";
  const readyToWalk = walkFlows.length > 0 && (canAgree || snapshot.agreement?.state === "skeptic_running");
  const firstWalk = snapshot.compared_with === "none";
  const canDecline = onDecline !== undefined;
  const declineLabel = replacingBuild ? "Discard update" : "Decline proposal";
  const hasDesignDoc = snapshot.design_docs.files.length > 0;
  const changedDocs = replacingBuild && snapshot.compared_with === "confirmed_revision"
    ? snapshot.changes.filter((change) => change.kind === "doc") : [];
  const answers = snapshot.decision_answers;
  const findings = snapshot.skeptic_findings;
  const repairIDs = new Set(snapshot.agreement?.blockers
    .filter((item) => item.kind === "defect").map((item) => item.target_key));
  const repairs = findings.filter((item) => repairIDs.has(item.id));
  const fixes = findings.filter((item) => !repairIDs.has(item.id) && item.rechecks.at(-1)?.outcome === "passed").length;
  const confirmedAnswers = "status" in revision ? revision.answers : undefined;
  const questions = [
    ...snapshot.decisions.map((item) => ({
      key: item.key, text: item.prompt, answer: answers.find((answer) => answer.decision_key === item.key)?.answer,
    })),
    ...(revision.ambiguities ?? []).map((item) => ({
      key: item.id, text: item.question,
      answer: revision.pending_answers?.[item.id] ?? revision.draft_answers?.[item.id] ?? confirmedAnswers?.[item.id],
    })),
  ];
  const answered = questions.filter((item) => item.answer !== undefined);
  const unanswered = questions.filter((item) => questionsToAnswer.has(item.key));
  const questionIndex = unanswered.findIndex((item) => item.key === decisionKey);
  const currentAnswer = answered.find((item) => item.key === decisionKey)?.answer;
  const questionProgress = questionIndex >= 0 && unanswered.length > 1
    ? { position: questionIndex + 1, count: unanswered.length } : undefined;
  const skipQuestion = questionIndex < 0 ? undefined : () => onDecision(unanswered[questionIndex + 1]?.key);
  const assumptions = snapshot.flows.flatMap((flow) => flow.steps.flatMap((step) =>
    step.assumptions.map((text) => ({ text, flow: flow.title, step: step.summary, key: flow.key + "/" + step.key + "/" + text })),
  ));
  const designChecks = snapshot.agreement?.blockers.filter((item) =>
    item.kind === "evaluation_failed" || item.kind === "evaluation_not_run" || item.kind === "diagnostic" ||
    item.kind === "missing_specification" || item.kind === "missing_flow_or_example") ?? [];
  const architectPending = snapshot.agreement?.blockers.flatMap((item) => {
    if (item.kind === "decision" && (item.target_key === undefined || !questionsToAnswer.has(item.target_key))) {
      const match = snapshot.decisions.find((entry) => entry.key === item.target_key);
      return [{
        key: `${item.kind}-${item.target_key ?? "decision"}`,
        text: match !== undefined
          ? `The Architect is updating the proposal for: ${match.prompt}`
          : "The Architect is updating the proposal for your answer.",
      }];
    }
    if (item.kind === "review_note") {
      const match = findings.find((entry) => entry.id === item.target_key);
      return [{
        key: `${item.kind}-${item.target_key ?? "review"}`,
        text: match !== undefined
          ? `The Architect needs to add a question for: ${match.title}`
          : "The Architect needs to add a question from the design review.",
      }];
    }
    return [];
  }) ?? [];

  return (
    <main className="workspace-main" data-view="proposal" data-question={decisionKey !== undefined || undefined}
      data-ready-walk={readyToWalk && decisionKey === undefined}>
      <h1>{revision.summary}</h1>
      {updateNotice}
      {snapshot.stale ? <p>Showing the last evaluated design.</p> : null}
      {error === null ? null : <p className="workspace-error" role="alert">{error}</p>}
      {onOpenCurrent === undefined ? null : (
        <Button variant="secondary" onClick={onOpenCurrent}>Open current proposal</Button>
      )}
      {onOpenAgreed === undefined ? null : <LinkButton variant="text" onClick={onOpenAgreed}>Read agreed design</LinkButton>}
      {decisionKey === undefined ? (
        <>
          <ProposalAgreement {...agreement}
            walkAction={!readyToWalk ? undefined : (
              <Button variant={canAgree && !agreement.prominent ? "primary" : "secondary"} onClick={() => onWalk(startFlow(walkFlows[0]))}>
                {firstWalk ? "Walk the design" : "Walk what changed"} · {walkFlows.length} {walkFlows.length === 1 ? "flow" : "flows"}
              </Button>
            )}
            moreActions={onDefer === undefined && !canDecline && !hasDesignDoc ? undefined : <>
              {onDefer === undefined ? null : <Button variant="ghost" disabled={disabled} onClick={onDefer}>Not now</Button>}
              {canDecline ? <Button variant="ghost" disabled={disabled} onClick={() => setDeclining(true)}>{declineLabel}</Button> : null}
              {hasDesignDoc ? <LinkButton variant="text" onClick={() => onNavigate(designAddress({ kind: "document" }))}>Design doc</LinkButton> : null}
            </>} />
          {changedDocs.length === 0 ? null : <div className="workspace-actions">
            <span>Changed documents</span>
            {changedDocs.map((change) => <WorkspaceLink key={change.key}
              address={designAddress(designChangePosition(change))} onNavigate={onNavigate}>{change.title}</WorkspaceLink>)}
          </div>}
          {unanswered.length > 0 ? (
            <section className="proposal-section">
              <h2>Design questions</h2>
              <Ledger label="Design questions">
                {unanswered.map((item) => (
                  <LedgerRow key={item.key}>
                    <LinkButton variant="text" onClick={() => onDecision(item.key)}>{item.text}</LinkButton>
                  </LedgerRow>
                ))}
              </Ledger>
            </section>
          ) : null}
          {architectPending.length > 0 ? (
            <section className="proposal-section" role="status">
              <h2>Waiting on the Architect</h2>
              <Ledger label="Pending Architect updates">
                {architectPending.map((item) => (
                  <LedgerRow key={item.key}>
                    <p>{item.text}</p>
                  </LedgerRow>
                ))}
              </Ledger>
            </section>
          ) : null}
          {designChecks.length > 0 ? (
            <section className="proposal-section">
              <p>{snapshot.refresh_state === "failed" ? "The latest draft could not be evaluated."
                : snapshot.refresh_state === "running" ? "Evaluating the draft…"
                  : "Agreement opens after the design checks pass."}</p>
              <LinkButton variant="text" onClick={() => setChecksOpen(true)}>View design checks</LinkButton>
            </section>
          ) : null}
          {repairs.length > 0 ? (
            <section className="proposal-section">
              <h2>Issues from independent review</h2>
              <Ledger label="Open review issues">
                {repairs.map((item) => (
                  <LedgerRow key={item.id}>
                    <strong>{item.title}</strong>
                    <p>{item.skeptic_view}</p>
                    <p>{snapshot.defects_to_recheck.includes(item.id)
                      ? "Waiting for the Skeptic to recheck the repair."
                      : "The Architect needs to revise this part of the proposal."}</p>
                  </LedgerRow>
                ))}
              </Ledger>
            </section>
          ) : null}
          {answered.length > 0 || assumptions.length > 0 || findings.length > 0 ? (
            <div className="workspace-actions">
              {answered.length > 0 ? <LinkButton variant="text" onClick={() => setAnswersOpen(true)}>
                {answered.length === 1 ? "1 answer" : `${answered.length} answers`}
              </LinkButton> : null}
              {assumptions.length > 0 ? <LinkButton variant="text" onClick={() => setAssumptionsOpen(true)}>
                {assumptions.length === 1 ? "1 assumption" : `${assumptions.length} assumptions`}
              </LinkButton> : null}
              {findings.length > 0 ? <LinkButton variant="text" onClick={() => setReviewOpen(true)}>
                {fixes === 0 ? "Review record" : fixes === 1 ? "1 review fix" : `${fixes} review fixes`}
              </LinkButton> : null}
            </div>
          ) : null}
        </>
      ) : (
        <section className="proposal-section">
          <LinkButton variant="text" onClick={() => onDecision(undefined)}>Back to proposal</LinkButton>
          {decision !== undefined ? (
            <QuestionCard key={decision.key} question={decision.prompt} explanation={decision.architect_view}
              options={decision.options.map(({ label, summary, commitment, no_structural_change }) => ({
                label, detail: summary ?? commitment, inDraft: no_structural_change,
              }))}
              progress={questionProgress} answer={currentAnswer} draft={draft} onDraft={onDraft} disabled={disabled}
              onAnswer={(answer) => onAnswer(decision.key, answer, true)} onSkip={skipQuestion} />
          ) : ambiguity !== undefined ? (
            <QuestionCard key={ambiguity.id} question={ambiguity.question} explanation={ambiguity.explanation}
              options={ambiguity.options.map((label) => ({ label, inDraft: ambiguity.draft_option === label }))}
              progress={questionProgress} answer={currentAnswer} draft={draft} onDraft={onDraft} disabled={disabled}
              onAnswer={(answer) => onAnswer(ambiguity.id, answer, false)} onSkip={skipQuestion} />
          ) : <p>This question is no longer in the proposal.</p>}
        </section>
      )}
      {readyToWalk && decisionKey === undefined ? (
        <ProposalPreview snapshot={snapshot} flows={walkFlows} disabled={disabled} onWalk={onWalk}
          designAddress={designAddress} onNavigate={onNavigate} onCorrect={onCorrect} />
      ) : snapshot.flows.length > 0 ? (
        <section className="proposal-section">
          <h2>{flow?.title ?? "Flows"}</h2>
          {flow === undefined ? (
            <Ledger label="Flows">
              {snapshot.flows.map((item) => (
                <LedgerRow key={item.key}>
                  <LinkButton variant="text" onClick={() => setFlowKey(item.key)}>{item.title}</LinkButton>
                  {item.description === undefined ? null : <p>{item.description}</p>}
                </LedgerRow>
              ))}
            </Ledger>
          ) : (
            <>
              {decision === undefined ? <LinkButton variant="text" onClick={() => setFlowKey(undefined)}>All flows</LinkButton> : null}
              <ProposalFlow flow={flow} onCorrect={onCorrect} disabled={disabled} />
            </>
          )}
        </section>
      ) : null}
      {boundary === undefined ? privateSources : (
        <section className="proposal-section">
          <h2>System boundary</h2>
          {boundary}
          {privateSources}
        </section>
      )}
      {original}
      <ModalDialog id="workspace-decline-proposal" open={declining && canDecline}
        title={replacingBuild ? "Discard this update?" : "Decline this proposal?"}
        onClose={() => setDeclining(false)} footer={<Button variant="primary" disabled={disabled}
          onClick={() => { setDeclining(false); onDecline?.(); }}>{declineLabel}</Button>}>
        <p>Continue with the design you already agreed to.</p>
      </ModalDialog>
      <ModalDialog id="workspace-review-record" open={reviewOpen} title="Review record" onClose={() => setReviewOpen(false)}>
        {findings.length > 0 ? (
          <Ledger label="Review record">
            {findings.map((item) => (
              <LedgerRow key={item.id}>
                <strong>{item.title}</strong>
                <p>{item.skeptic_view}</p>
                {item.rechecks.map((check, index) => (
                  <p key={index}><strong>{check.outcome === "passed" ? "Now" : "Recheck failed"}</strong> · {check.observation}</p>
                ))}
                {item.kept_as_designed === undefined ? null : (
                  <p><strong>Kept as designed</strong> · {item.kept_as_designed.reason}</p>
                )}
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
      <ModalDialog id="workspace-proposal-answers" open={answersOpen} title="Answers" onClose={() => setAnswersOpen(false)}>
        <Ledger label="Recorded answers">
          {answered.map((item) => (
            <LedgerRow key={item.key} correction={{ label: "Edit answer: " + item.text, disabled, onClick: () => {
              setAnswersOpen(false);
              onDecision(item.key);
            } }}>
              <strong>{item.text}</strong>
              <p>{item.answer}</p>
            </LedgerRow>
          ))}
        </Ledger>
      </ModalDialog>
      <ModalDialog id="workspace-proposal-assumptions" open={assumptionsOpen} title="Assumptions" onClose={() => setAssumptionsOpen(false)}>
        <Ledger label="Design assumptions">
          {assumptions.map((item) => (
            <LedgerRow key={item.key} correction={{ label: "Correct " + item.text, disabled, onClick: () => {
              setAssumptionsOpen(false);
              onCorrect(item.flow + " · " + item.step + "\n" + item.text);
            } }}>
              <strong>{item.text}</strong>
              <p>{item.flow} · {item.step}</p>
            </LedgerRow>
          ))}
        </Ledger>
      </ModalDialog>
      <ModalDialog id="workspace-design-checks" open={checksOpen} title="Design checks" onClose={() => setChecksOpen(false)}>
        {designChecks.length === 0 ? <p>The design checks have passed.</p> : (
          <Ledger label="Checks that need work">
            {designChecks.map((item) => <LedgerRow key={item.kind + item.message}>{item.message}</LedgerRow>)}
          </Ledger>
        )}
      </ModalDialog>
    </main>
  );
}

// ProposalPreview gives cases and flow links the same path used by the walk.
function ProposalPreview({ snapshot, flows, disabled, onWalk, designAddress, onNavigate, onCorrect }: {
  snapshot: StudioSnapshot;
  flows: StudioFlow[];
  disabled: boolean;
  onWalk: (position: WalkPosition) => void;
  designAddress: (position: DesignPosition) => WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  onCorrect: (subject: string) => void;
}) {
  const [picked, setPicked] = useState<{ flowKey: string; exampleKey: string }>();
  const [showUnchanged, setShowUnchanged] = useState(false);
  const changed = new Set(flows.map(({ key }) => key));
  const unchanged = snapshot.flows.filter(({ key }) => !changed.has(key));
  const caseFlows = flows.filter((flow) => flow.examples.length > 0);
  const active = caseFlows.find((flow) => flow.key === picked?.flowKey) ?? caseFlows[0];
  const example = active?.examples.find((item) => item.key === picked?.exampleKey) ?? active?.examples[0];
  const path = active === undefined || example === undefined ? undefined :
    designPath(active, snapshot.trace_ticks, { kind: "example", key: example.key });
  return (
    <div className="proposal-preview">
      <div>
        {caseFlows.length === 0 ? null : <section className="proposal-section">
          <h2>Cases to check</h2>
          <Ledger label="Cases to check">
            {caseFlows.map((flow) => {
              const show = flow.key === active?.key ? example : flow.examples[0];
              if (show === undefined) return null;
              return <LedgerRow key={flow.key}>
                <strong>{flow.title}</strong>
                <div className="walk-paths" role="group" aria-label={flow.title}>
                  {flow.examples.map((entry) => (
                    <Button key={entry.key} variant="ghost" aria-pressed={entry.key === show.key}
                      onClick={() => setPicked({ flowKey: flow.key, exampleKey: entry.key })}>{entry.title}</Button>
                  ))}
                </div>
                <p>{show.input} → <strong>{show.expect}</strong></p>
                <div className="workspace-actions">
                  <LinkButton variant="text" disabled={disabled} onClick={() => onCorrect(`${flow.title} · ${show.title}`)}>
                    Change what happens
                  </LinkButton>
                  <LinkButton variant="text" onClick={() => onWalk({ kind: "flow", flowKey: flow.key, path: { kind: "example", key: show.key } })}>
                    Walk this flow →
                  </LinkButton>
                </div>
              </LedgerRow>;
            })}
          </Ledger>
        </section>}
        <section className="proposal-section">
          <h2>Flows</h2>
          <Ledger label="Flows">
            {flows.map((flow) => (
              <LedgerRow key={flow.key}>
                <LinkButton variant="text" onClick={() => onWalk(startFlow(flow))}>{flow.title}</LinkButton>
                {flow.description === undefined ? null : <p>{flow.description}</p>}
              </LedgerRow>
            ))}
          </Ledger>
          {unchanged.length === 0 ? null : <>
            <Button variant="ghost" aria-controls="proposal-unchanged-flows" aria-expanded={showUnchanged}
              onClick={() => setShowUnchanged(!showUnchanged)}>{showUnchanged ? "Hide unchanged" : "Show unchanged"}</Button>
            <div hidden={!showUnchanged} id="proposal-unchanged-flows">
              <Ledger label="Unchanged flows">
                {unchanged.map(({ key, title }) => <LedgerRow key={key}>
                  <WorkspaceLink address={designAddress({ kind: "overview", flowKey: key })}
                    onNavigate={onNavigate}>{title}</WorkspaceLink>
                </LedgerRow>)}
              </Ledger>
            </div>
          </>}
        </section>
      </div>
      {snapshot.proposal_view_key === undefined ? null : <section className="proposal-section">
        <div className="workspace-actions"><h2>Architecture</h2>
          <LinkButton variant="text" onClick={() => onNavigate(designAddress({ kind: "architecture" }))}>Open architecture →</LinkButton>
        </div>
        <DesignDiagram scope="Proposal scope" snapshot={snapshot} viewKey={snapshot.proposal_view_key}
          address={designAddress} onNavigate={onNavigate}
          diffMarks={diagramChanges(snapshot)} highlightedKeys={active === undefined || path === undefined ? undefined : highlightedPath(active, path.ticks)}
          dimUnhighlighted />
      </section>}
    </div>
  );
}

// ProposalFlow preserves the actual causal predecessors and authored branch labels.
function ProposalFlow({ flow, disabled, onCorrect }: {
  flow: StudioFlow;
  disabled: boolean;
  onCorrect: (subject: string) => void;
}) {
  const stepNames = new Map(flow.steps.map((step) => [step.key, step.summary]));
  return (
    <>
      <Ledger label={flow.title}>
        {flow.steps.map((step) => (
          <LedgerRow key={step.key}
            correction={{ label: "Correct " + step.summary, disabled, onClick: () => onCorrect(step.summary) }}>
            <strong>{step.summary}</strong>
            {step.branch_label === undefined ? null : <p>{step.branch_label}</p>}
            {step.after.length === 0 ? null : (
              <p>After {step.after.map((key) => stepNames.get(key) ?? key).join(" and ")}</p>
            )}
            {step.assumptions.length === 0 ? null : <ul>{step.assumptions.map((item) => (
              <li key={item}>{item}</li>
            ))}</ul>}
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
