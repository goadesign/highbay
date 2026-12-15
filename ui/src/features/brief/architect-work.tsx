// The request and design overviews show Architect work for their own change.
import React from "react";
import { agentReportLine, agentReportStep } from "../../domain/activity";
import { agentActivityIsWorking } from "../../domain/roles";
import type { CurrentAgentActivity } from "../../types";
import { Button, ProgressChecklist, RoleAvatar } from "../../ui";
import type { GuideStageWork } from "../../workspace-stage-activity";

// ArchitectWork shows a short status under the request. The Design overview
// can also show the checklist and terminal for the same assignment.
export function ArchitectWork({ work, showChecklist = false, onMessage, onTerminal }: {
  work: GuideStageWork;
  showChecklist?: boolean;
  onMessage?: { disabled: boolean; open: () => void };
  onTerminal?: { open: boolean; disabled: boolean; toggle: (trigger: HTMLButtonElement) => void };
}) {
  const working = agentActivityIsWorking(work.state);
  const steps = work.state.type === "reported" ? work.state.value.last_report.steps : work.state.value.steps;
  return (
    <section className="architect-work" aria-label="Architect activity">
      <div className="architect-work-heading">
        <RoleAvatar role="guide" />
        <h2>Architect</h2>
        {onMessage === undefined ? null : (
          <Button variant="secondary" disabled={onMessage.disabled} onClick={onMessage.open}>Message</Button>
        )}
      </div>
      <p>{architectStep(work)}</p>
      {showChecklist ? (
        <ProgressChecklist steps={steps} milestones={work.role.milestones} label="Architect checklist" animate={working} />
      ) : null}
      {onTerminal === undefined ? null : (
        <div className="workspace-actions">
          <Button variant="secondary" disabled={onTerminal.disabled} onClick={event => onTerminal.toggle(event.currentTarget)}>
            {onTerminal.open ? "Close terminal" : "Open terminal"}
          </Button>
        </div>
      )}
    </section>
  );
}

// ArchitectWorkSummary puts this request's current step beside Design's
// controls on a phone, where the detailed checklist follows the design.
export function ArchitectWorkSummary({ work }: { work: GuideStageWork }) {
  return <p className="architect-work-summary"><strong>Architect</strong><span>{architectStep(work)}</span></p>;
}

// architectStep says what the Architect is doing from its own steps, or dates
// the last report it is known by, as Activity does.
function architectStep({ state, subject }: GuideStageWork): string {
  if (state.type === "reported") return agentReportLine(state.value.last_report, subject);
  return currentStep(state.value);
}

// currentStep says what the current report is doing from its own steps.
function currentStep(report: CurrentAgentActivity): string {
  const step = agentReportStep(report);
  if (step.count !== undefined && step.title !== undefined) return `${step.title} · ${step.count}`;
  switch (report.status) {
    case "starting": return "Starting";
    case "reading": return "Reading your request";
    case "waiting_to_open": return "Your request is waiting to be opened";
    case "between_steps": return "Between steps";
    default: return step.title ?? "Working";
  }
}
