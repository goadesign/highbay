// FlowStepLane renders DDD's horizontal event-storming flow lane (◇ trigger → steps → ● outcome)
// with owning service contract badges, assumption markers, open decision links, and optional inline correction.
import React from "react";
import { designPath } from "../domain/design-path";
import type { WorkspaceAddress } from "../domain/journey";
import { formatBranchLabel } from "../domain/roles";
import type { StudioFlow, StudioFlowStep, StudioSnapshot } from "../types";
import { Icon } from "./icon";
import { Button } from "./primitives";
import { WorkspaceLink } from "./workspace-bar";

export interface FlowStepLaneProps {
  flow: StudioFlow;
  snapshot: StudioSnapshot;
  heading: React.ReactNode;
  contractAddress: (serviceKey: string) => WorkspaceAddress;
  questionAddress?: (decisionKey: string) => WorkspaceAddress;
  correction?: { label: string; expanded?: boolean; disabled: boolean; onClick: () => void };
  request?: React.ReactNode;
  onNavigate: (address: WorkspaceAddress) => void;
}

// FlowStepLane shares one flow-card layout across Proposal preview and Inspect overview.
export function FlowStepLane({
  flow, snapshot, heading, contractAddress, questionAddress, correction, request, onNavigate,
}: FlowStepLaneProps) {
  const answered = new Set(
    snapshot.decision_answers
      .filter((answer) => answer.status === "confirmed" || answer.status === "draft")
      .map((answer) => answer.decision_key),
  );
  const questions = snapshot.decisions.filter(
    (decision) => decision.flow_key === flow.key && !answered.has(decision.key),
  );
  const stepsByKey = new Map(flow.steps.map((step) => [step.key, step]));
  const path = designPath(flow, snapshot.trace_ticks);
  const trace = path?.ticks ?? [];
  // Early drafts still show their authored main steps while evaluation is unavailable.
  const groups = trace.length === 0
    ? flow.steps.filter((step) => step.branch_label === undefined).map((step) => [step])
    : trace.map((tick) => tick.steps.flatMap((cue) => {
      const step = stepsByKey.get(cue.step_key);
      return step === undefined ? [] : [step];
    })).filter((steps) => steps.length > 0);

  // Use actual step links so declared dependencies survive joins and parallel work.
  function renderStep(step: StudioFlowStep, previousBranch: string | undefined) {
    const area = snapshot.areas.find((item) => item.key === step.area_key);
    const service = area?.container_key === undefined
      ? undefined
      : snapshot.service_contracts.find((item) => item.container_key === area.container_key);
    const stepQuestions = questions.filter((item) => item.step_key === step.key);
    const unique = snapshot.flows.filter((item) => item.steps.some((entry) => entry.key === step.key)).length === 1;
    const issues = snapshot.skeptic_findings.filter((item) =>
      item.kind === "defect" &&
      !item.stale_target &&
      item.rechecks.at(-1)?.outcome !== "passed" &&
      (item.target_key === `${flow.key}/${step.key}` ||
        item.target_key === `${flow.key}.${step.key}` ||
        (unique && item.target_key === step.key)),
    );
    const showStepBranch = step.branch_label !== undefined &&
      step.branch_label !== path?.branch &&
      step.branch_label !== previousBranch;
    return (
      <li key={step.key} className="overview-step"
        data-start={step.kind === "trigger" || undefined}
        data-end={step.is_outcome || undefined}
        data-assumed={step.assumptions.length > 0 || undefined}
        data-ask={stepQuestions.length > 0 || undefined}>
        <strong>{step.summary || step.key}</strong>
        <div className="overview-step-meta">
          {service === undefined ? null : (
            <span className="overview-tag">
              <WorkspaceLink address={contractAddress(service.service_key)} onNavigate={onNavigate}>
                {service.title}
              </WorkspaceLink>
            </span>
          )}
          {showStepBranch && step.branch_label !== undefined ? (
            <span className="overview-tag">{formatBranchLabel(step.branch_label)}</span>
          ) : null}
          {step.after.length < 2 ? null : (
            <span className="overview-issue">After {new Intl.ListFormat("en").format(
              step.after.map((key) => stepsByKey.get(key)?.summary || key),
            )}</span>
          )}
          {step.assumptions.length === 0 ? null : (
            <span className="overview-issue" title={step.assumptions.join(" · ")}>Assumed</span>
          )}
          {stepQuestions.map((question) =>
            questionAddress === undefined ? (
              <span key={question.key} className="overview-issue">{question.prompt}</span>
            ) : (
              <WorkspaceLink key={question.key} address={questionAddress(question.key)} onNavigate={onNavigate}>
                {question.prompt}
              </WorkspaceLink>
            ),
          )}
          {issues.map((issue) => <span key={issue.id} className="overview-issue">{issue.title}</span>)}
        </div>
      </li>
    );
  }

  return (
    <article className="overview-lane">
      <div className="overview-lane-head">
        <h3>{heading}</h3>
        {flow.branches.length === 0 ? null : (
          <small>{flow.branches.length} {flow.branches.length === 1 ? "branch" : "branches"}</small>
        )}
        {correction === undefined ? null : (
          <div className="overview-lane-edit">
            <Button
              variant="ghost"
              aria-label={correction.label}
              aria-expanded={correction.expanded}
              title={correction.label}
              disabled={correction.disabled}
              onClick={correction.onClick}
            >
              <Icon name="edit" />
            </Button>
          </div>
        )}
      </div>
      {flow.description === undefined ? null : <p className="overview-lane-desc">{flow.description}</p>}
      {trace.length === 0 ? null : path?.example !== undefined ? (
        <p className="flow-lane-case">{path.example.title}</p>
      ) : path?.branch !== undefined ? (
        <p className="flow-lane-case">{formatBranchLabel(path.branch)}</p>
      ) : null}
      <ol className="inspect-flow-steps">
        {groups.map((steps, index) => {
          const previous = groups[index - 1];
          const previousBranch = previous?.length === 1 ? previous[0].branch_label : undefined;
          const directlyAfter = previous?.length === 1 && steps.length === 1 &&
            steps[0].after.length === 1 && steps[0].after[0] === previous[0].key;
          return <li key={steps[0].key} className="flow-lane-tick">
            {directlyAfter ? <span className="overview-next" aria-hidden="true"><Icon name="chevron" /></span> : null}
            <div className="flow-lane-group">
              {steps.length > 1 ? <small>In parallel</small> : null}
              <ul className="inspect-flow-steps" aria-label={steps.length > 1 ? "Steps that run in parallel" : undefined}>
                {steps.map((step) => renderStep(step, previousBranch))}
              </ul>
            </div>
          </li>;
        })}
      </ol>
      {request === undefined ? null : <div className="row-request-slot">{request}</div>}
    </article>
  );
}
