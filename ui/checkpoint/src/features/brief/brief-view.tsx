// A saved brief stays readable while the Architect opens it and makes a proposal.
import React from "react";
import { Button, LinkButton } from "../../ui";
import { formatBytes } from "../../domain/attachments";
import { ROLE_TITLES } from "../../domain/roles";
import type { ChangeCardResult, SubmittedBrief, TeamSnapshot } from "../../types";

const designStages = ["Outcomes", "Flows", "Backward check", "System boundary", "Architecture"];

interface BriefViewProps {
  brief: SubmittedBrief;
  proposal?: ChangeCardResult;
  proposalReady: boolean;
  team: TeamSnapshot | null;
  disabled: boolean;
  sending: boolean;
  message: string | null;
  onSend: () => void;
  onOpenChannel: () => void;
}

// BriefView distinguishes durable acceptance from the Architect's first read.
export function BriefView({
  brief, proposal, proposalReady, team, disabled, sending, message, onSend, onOpenChannel,
}: BriefViewProps) {
  const read = brief.architect_read_at !== undefined;
  const architect = team?.roles.find((role) => role.role === "guide");
  const offline = team?.chorus_status === "unavailable";
  const notRunning = architect === undefined || architect.state === "not_started" ||
    architect.state === "ended" || architect.state === "error" || architect.state === "unknown";
  const canWait = team !== null && !offline && !notRunning;
  const activity = team?.roles.filter((role) => role.active_change_id === brief.change_id &&
    role.activity !== undefined).slice(0, 3) ?? [];
  return (
    <main className="workspace-main" data-view="brief">
      <div>
        <h1>{proposal !== undefined
          ? proposal.status === "confirmed" && proposal.proposed_revision === undefined
            ? "Design agreed." : proposalReady ? "Proposal ready." : "Proposal"
          : read ? "Reading your brief." : "Brief saved."}</h1>
        {proposal === undefined && read ? (
          <ol className="brief-stages" aria-label="Design stages">
            {designStages.map((stage, index) => (
              <li key={stage} aria-current={index === 0 ? "step" : undefined}>{stage}</li>
            ))}
          </ol>
        ) : null}
        {proposal !== undefined ? null : read ? (
          <div className="brief-activity">
            {activity.length === 0 ? (
              <span>{notRunning ? "The Architect opened the brief" : "Architect is reading the brief"}</span>
            ) : (
              <ul className="brief-live-steps" aria-label="Agent activity">
                {activity.map((role) => <li key={role.handle}>{ROLE_TITLES[role.role]} · {role.activity}</li>)}
              </ul>
            )}
          </div>
        ) : (
          <div className="brief-delivery">
            <p>{offline
              ? <>Project channel is offline. Run <code>highbay up</code> in your terminal, then send the brief to the Architect.</>
              : canWait ? "Waiting for the Architect to open your brief…" : "The Architect is not running."}</p>
            <Button variant={canWait ? "ghost" : "primary"}
              disabled={disabled || sending}
              onClick={onSend}>
              {sending ? "Sending…" : canWait ? "Send to Architect again" : "Send to Architect"}
            </Button>
            {message !== null ? <p className="workspace-error" role="alert">{message}</p> : null}
          </div>
        )}
      </div>
      <section className="brief-original" aria-label="Submitted brief">
        <p>{brief.brief}</p>
        {brief.attachments.length > 0 ? (
          <ul className="brief-files" aria-label="Submitted files">
            {brief.attachments.map((file, index) => (
              <li key={`${index}-${file.name}`}>
                <span>{file.name} <small>{formatBytes(file.size_bytes)}</small></span>
              </li>
            ))}
          </ul>
        ) : null}
      </section>
      {proposal === undefined && read ? (
        <p className="workspace-channel-note">
          Follow the design discussion in <LinkButton variant="text" onClick={onOpenChannel}>Project channel</LinkButton>.
        </p>
      ) : null}
    </main>
  );
}
