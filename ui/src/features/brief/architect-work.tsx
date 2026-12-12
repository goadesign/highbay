// The request and design overviews show Architect work for their own change.
import React from "react";
import { agentReportStep } from "../../domain/activity";
import { agentActivityIsWorking } from "../../domain/roles";
import type { Transport } from "../../transport";
import type { CurrentAgentActivity } from "../../types";
import { Button, ProgressChecklist, RoleAvatar, TerminalOutputLine } from "../../ui";
import type { GuideStageWork } from "../../workspace-stage-activity";

// ArchitectWork shows a short status under the request. The Design overview
// can also show the checklist and terminal for the same assignment.
export function ArchitectWork({ work, changeID, details, onMessage, onTerminal }: {
  work: GuideStageWork;
  changeID: string;
  details?: Transport;
  onMessage?: { disabled: boolean; open: () => void };
  onTerminal?: { open: boolean; disabled: boolean; toggle: (trigger: HTMLButtonElement) => void };
}) {
  const report = work.state.value;
  const working = agentActivityIsWorking(work.state);
  return (
    <section className="architect-work" aria-label="Architect activity">
      <div className="architect-work-heading">
        <RoleAvatar role="guide" />
        <h2>Architect</h2>
        {onMessage === undefined ? null : (
          <Button variant="secondary" disabled={onMessage.disabled} onClick={onMessage.open}>Message</Button>
        )}
      </div>
      <p>{architectStep(report)}</p>
      {details === undefined ? null : <>
        <ProgressChecklist steps={report.steps} milestones={work.role.milestones} label="Architect checklist" animate={working} />
        {onTerminal === undefined ? null : (
          <div className="workspace-actions">
            <Button variant="secondary" disabled={onTerminal.disabled} onClick={event => onTerminal.toggle(event.currentTarget)}>
              {onTerminal.open ? "Close terminal" : "Open terminal"}
            </Button>
          </div>
        )}
        {working && work.role.has_terminal ? (
          <TerminalOutputLine call={details} request={{
            agent_handle: work.role.handle, assignment: { type: "architect", value: changeID },
          }} />
        ) : null}
      </>}
    </section>
  );
}

// ArchitectWorkSummary puts this request's current step beside Design's
// controls on a phone, where the detailed checklist follows the design.
export function ArchitectWorkSummary({ work }: { work: GuideStageWork }) {
  return <p className="architect-work-summary"><strong>Architect</strong><span>{architectStep(work.state.value)}</span></p>;
}

// architectStep says what the selected report is doing from its own steps.
function architectStep(report: CurrentAgentActivity): string {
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
