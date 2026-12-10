// Shared flow timeline and pill switchers present causal flow steps and case
// toggles consistently across Proposal, Question, Walk, and Inspect views.
import React from "react";
import { formatBranchLabel } from "../domain/roles";
import type { StudioFlow } from "../types";
import { Badge } from "./primitives";

interface PillSwitchOption {
  key: string;
  label: string;
  selected: boolean;
  onSelect: () => void;
}

// PillSwitch renders an accessible group of pill toggles with a persistent ring indicator.
export function PillSwitch({ label, options }: {
  label: string;
  options: readonly PillSwitchOption[];
}) {
  if (options.length === 0) return null;
  return (
    <div className="ui-pill-switch" role="group" aria-label={label}>
      {options.map((option) => (
        <button key={option.key} type="button" className="ui-pill-option"
          aria-pressed={option.selected} onClick={option.onSelect}>
          {option.label}
        </button>
      ))}
    </div>
  );
}

interface FlowTimelineProps {
  flow: StudioFlow;
  activeStepKey?: string;
  activeBadge?: string;
}

// FlowTimeline renders a vertical causal timeline of a flow's steps, highlighting
// the step under discussion (for example "This question" in the Question rail).
export function FlowTimeline({ flow, activeStepKey, activeBadge = "This question" }: FlowTimelineProps) {
  return (
    <div className="ui-flow-timeline">
      <p className="ui-flow-timeline-title">{flow.title}</p>
      <ol className="ui-flow-steps">
        {flow.steps.map((step, index) => {
          const isStart = index === 0 || step.kind === "trigger";
          const isEnd = step.is_outcome || index === flow.steps.length - 1;
          const isActive = activeStepKey !== undefined && step.key === activeStepKey;
          const dimmed = activeStepKey !== undefined && !isActive;
          return (
            <li key={step.key} className="ui-flow-step"
              data-start={isStart || undefined}
              data-end={isEnd || undefined}
              data-active={isActive || undefined}
              data-dim={dimmed || undefined}>
              <span className="ui-flow-dot" aria-hidden="true" />
              <div className="ui-flow-body">
                <span className="ui-flow-summary">
                  {step.summary || step.key}
                  {isActive ? <> <Badge variant="accent">{activeBadge}</Badge></> : null}
                </span>
                {step.branch_label !== undefined && step.branch_label !== flow.steps[index - 1]?.branch_label ? (
                  <span className="ui-flow-note">{formatBranchLabel(step.branch_label)}</span>
                ) : null}
                {step.assumptions.map((item) => (
                  <span key={item} className="ui-flow-note">
                    {item} <Badge variant="outline">Assumed</Badge>
                  </span>
                ))}
              </div>
            </li>
          );
        })}
      </ol>
    </div>
  );
}
