// A stage shows the steps last reported for the work the person opened.
import React from "react";
import type { ProgressStep } from "../types";
import { Icon } from "./icon";

// ProgressChecklist marks the current step without a timer or live announcement.
export function ProgressChecklist({ steps, animate, label }: {
  steps: readonly ProgressStep[];
  animate: boolean;
  label?: string;
}) {
  if (steps.length === 0) return null;
  return (
    <ol className="progress-checklist" aria-label={label}>
      {steps.map((step, index) => (
        <li key={`${index}-${step.title}`} data-work-step="" data-status={step.status}
          data-animated={step.status === "in_progress" && animate || undefined}
          aria-current={step.status === "in_progress" ? "step" : undefined}>
          <span className="progress-step-mark" aria-hidden="true">
            {step.status === "done" ? <Icon name="check" /> : null}
          </span>
          <span className="progress-step-copy">
            <span>{step.title}</span>
            {step.detail === undefined ? null : <span className="progress-step-detail">{step.detail}</span>}
          </span>
        </li>
      ))}
    </ol>
  );
}
