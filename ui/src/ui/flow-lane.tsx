// FlowStepLane renders DDD's horizontal event-storming flow lane (◇ trigger → steps → ● outcome)
// with owning service contract badges, assumption markers, open decision links, and optional inline correction.
import React from "react";
import type { WorkspaceAddress } from "../domain/journey";
import type { StudioFlow, StudioSnapshot } from "../types";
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
      <ol className="inspect-flow-steps">
        {flow.steps.map((step, index) => {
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
          const isStart = index === 0 || step.kind === "trigger";
          const isEnd = step.is_outcome || index === flow.steps.length - 1;
          return (
            <li key={step.key} className="overview-step-item">
              <div
                className="overview-step"
                data-start={isStart || undefined}
                data-end={isEnd || undefined}
                data-assumed={step.assumptions.length > 0 || undefined}
                data-ask={stepQuestions.length > 0 || undefined}
              >
                <strong>{step.summary || step.key}</strong>
                <div className="overview-step-meta">
                  {service === undefined ? null : (
                    <span className="overview-tag">
                      <WorkspaceLink address={contractAddress(service.service_key)} onNavigate={onNavigate}>
                        {service.title}
                      </WorkspaceLink>
                    </span>
                  )}
                  {step.branch_label === undefined ? null : <span className="overview-issue">{step.branch_label}</span>}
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
              </div>
            </li>
          );
        })}
      </ol>
      {request === undefined ? null : <div className="row-request-slot">{request}</div>}
    </article>
  );
}
