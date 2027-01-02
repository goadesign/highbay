// A stage shows the steps last reported for the work the person opened.
import React from "react";
import type { ProgressMilestone, ProgressStep } from "../types";
import { Icon } from "./icon";

// ProgressChecklist marks the current step without a timer or live announcement.
// Milestones are Highbay's recorded rows from saved state, shown after the role's
// own steps; a role with no report still shows its milestones.
export function ProgressChecklist({ steps, milestones, currentMark, label }: {
  steps: readonly ProgressStep[];
  milestones?: readonly ProgressMilestone[];
  currentMark: "working" | "waiting" | "neutral" | "held";
  label?: string;
}) {
  if (steps.length === 0 && (milestones === undefined || milestones.length === 0)) return null;
  return (
    <ol className="progress-checklist" aria-label={label}>
      {steps.map((step, index) => (
        <li key={`${index}-${step.title}`} data-work-step="" data-status={step.status}
          data-current-mark={step.status === "in_progress" ? currentMark : undefined}
          aria-current={step.status === "in_progress" ? "step" : undefined}>
          <span className="progress-step-mark" aria-hidden="true">
            <StepIcon status={step.status} />
          </span>
          <span className="progress-step-copy">
            <span>{step.title}</span>
            {step.detail === undefined ? null : <span className="progress-step-detail">{step.detail}</span>}
          </span>
        </li>
      ))}
      {(milestones ?? []).map((milestone, index) => (
        <li key={`milestone-${index}-${milestone.title}`} data-work-step="" data-milestone={milestone.kind} data-status={milestone.status}
          data-current-mark={milestone.status === "in_progress" ? currentMark : undefined}
          aria-current={milestone.status === "in_progress" ? "step" : undefined}>
          <span className="progress-step-mark" aria-hidden="true">
            <StepIcon status={milestone.status} />
          </span>
          <span className="progress-step-copy">
            <span>{milestone.title}</span>
            {milestone.detail === undefined ? null : <span className="progress-step-detail">{milestone.detail}</span>}
          </span>
        </li>
      ))}
    </ol>
  );
}

// StepIcon marks completed or failed steps with a check or cross.
function StepIcon({ status }: { status: ProgressStep["status"] | ProgressMilestone["status"] }) {
  if (status === "done") return <Icon name="check" />;
  if (status === "failed") return <Icon name="close" />;
  return null;
}
