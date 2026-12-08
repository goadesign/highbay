// A saved brief stays readable beside its interpreted outcomes and live Architect activity.
import React, { useEffect, useState } from "react";
import {
  Button, Ledger, LedgerRow, LinkButton, LiveTeamCard, ModalDialog, Stage, StageLead, StageRail, WorkspaceStage,
} from "../../ui";
import { formatBytes } from "../../domain/attachments";
import { ROLE_TITLES } from "../../domain/roles";
import type { BriefSourceRead, SubmittedBrief, TeamRoleState, TeamSnapshot } from "../../types";

// BRIEF_RESEND_GRACE_MS holds manual resend back during healthy Architect startup.
const BRIEF_RESEND_GRACE_MS = 30_000;

interface BriefViewProps {
  brief: SubmittedBrief;
  team: TeamSnapshot | null;
  disabled: boolean;
  sending: boolean;
  message: string | null;
  onSend: () => void;
  onCorrect: (subject: string) => void;
  onOpenChannel: () => void;
  onOpenTerminal?: (role: TeamRoleState) => void;
}

// BriefView distinguishes durable acceptance from the Architect's first read.
export function BriefView({
  brief, team, disabled, sending, message, onSend, onCorrect, onOpenChannel, onOpenTerminal,
}: BriefViewProps) {
  const direction = brief.outcomes?.direction;
  const read = brief.architect_read_at !== undefined || direction !== undefined;
  const architect = team?.roles.find((role) => role.role === "guide");
  const offline = team?.chorus_status === "unavailable";
  const notRunning = architect === undefined || architect.state === "not_started" ||
    architect.state === "ended" || architect.state === "error" || architect.state === "unknown";
  const canWait = team !== null && !offline && !notRunning;
  const [resendReady, setResendReady] = useState(() => {
    const submittedAt = Date.parse(brief.submitted_at);
    return !Number.isFinite(submittedAt) || Date.now() - submittedAt >= BRIEF_RESEND_GRACE_MS;
  });
  useEffect(() => {
    if (read || !canWait || message !== null) return;
    const submittedAt = Date.parse(brief.submitted_at);
    const remaining = Number.isFinite(submittedAt) ? BRIEF_RESEND_GRACE_MS - (Date.now() - submittedAt) : 0;
    if (remaining <= 0) {
      setResendReady(true);
      return;
    }
    setResendReady(false);
    const timer = window.setTimeout(() => setResendReady(true), remaining);
    return () => window.clearTimeout(timer);
  }, [brief.submitted_at, canWait, message, read]);
  const showResend = !canWait || message !== null || sending || resendReady;
  const activity = team?.roles.filter((role) => (role.active_change_id === brief.change_id ||
    (read && role.role === "guide" && role.active_change_id === undefined)) &&
    role.activity !== undefined).slice(0, 3) ?? [];
  const designMessages = team?.recent_messages.filter((item) =>
    item.sender_role === "guide" || item.sender_role === "skeptic" || item.sender_role === "you") ?? [];
  const statusText = activity.length > 0
    ? activity.map((role) => {
        const currentActivity = direction !== undefined && role.role === "guide" &&
          (role.activity === "Defining outcomes" || role.activity === "Reading brief")
          ? "Drafting the proposal"
          : role.activity;
        return `${ROLE_TITLES[role.role]} · ${currentActivity}`;
      }).join(" · ")
    : notRunning
      ? direction === undefined ? "The Architect opened the brief" : "The Architect saved these outcomes"
      : direction === undefined ? "Architect is reading the brief" : "Architect is drafting the proposal";

  return (
    <WorkspaceStage layout="split" view="brief">
      <StageLead>
        <h1>{direction !== undefined ? "What the design should deliver" : read ? "Reading your brief." : "Brief saved."}</h1>
        {read ? <Stage current={direction === undefined ? "Outcomes" : "Flows"} /> : null}
        {direction !== undefined ? (
          <>
            <p className="stage-subtitle">
              The Architect is turning these outcomes into flows and a proposal. Edit any line that misses what you meant.
            </p>
            <Ledger label="System scope and outcomes">
              <LedgerRow correction={{ label: "Correct system scope", disabled, onClick: () => onCorrect(direction.system_scope) }}>
                <strong>{direction.system_scope}</strong>
              </LedgerRow>
              {direction.outcomes.map((outcome, index) => (
                <LedgerRow key={index} index={index + 1}
                  correction={{ label: "Correct " + outcome, disabled, onClick: () => onCorrect(outcome) }}>
                  {outcome}
                </LedgerRow>
              ))}
            </Ledger>
          </>
        ) : null}
        <BriefSources sources={direction?.source_reads} />
        {read ? (
          <div className="brief-activity">
            <LiveTeamCard
              label="Agent activity"
              messages={designMessages}
              roles={team?.roles ?? []}
              heartbeatActive={!notRunning}
              heartbeat={<span>{statusText}</span>}
              actionLabel="Project channel"
              onOpenChannel={onOpenChannel}
              onOpenTerminal={onOpenTerminal}
            />
          </div>
        ) : (
          <div className="brief-delivery">
            <p>{offline
              ? <>Project channel is offline. Run <code>highbay up</code> in your terminal, then send the brief to the Architect.</>
              : canWait ? "Waiting for the Architect to open your brief…" : "The Architect is not running."}</p>
            {showResend ? (
              <Button variant={canWait ? "secondary" : "primary"}
                disabled={disabled || sending}
                onClick={onSend}>
                {sending ? "Sending…" : canWait ? "Send to Architect again" : "Send to Architect"}
              </Button>
            ) : null}
            {message !== null ? <p className="workspace-error" role="alert">{message}</p> : null}
          </div>
        )}
      </StageLead>
      <StageRail label="Submitted brief">
        <OriginalBrief brief={brief} />
      </StageRail>
    </WorkspaceStage>
  );
}

// OriginalBrief keeps the submitted words and files available while the design changes around them.
export function OriginalBrief({ brief }: { brief: SubmittedBrief }) {
  return (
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
  );
}

// BriefSources shows the owner which private sources the Architect read for this change.
export function BriefSources({ sources }: { sources: readonly BriefSourceRead[] | undefined }) {
  const [open, setOpen] = useState(false);
  if (sources === undefined || sources.length === 0) return null;
  return (
    <>
      <LinkButton variant="text" onClick={() => setOpen(true)}>Where the Architect looked</LinkButton>
      <ModalDialog id="workspace-private-source-reads" open={open} title="Sources the Architect read"
        onClose={() => setOpen(false)}>
        <Ledger label="Sources read for this change">
          {sources.map((source, index) => (
            <LedgerRow key={index}>
              <strong>{source.label}</strong>
              <p>{source.observed}</p>
              <p><code>{source.locator}</code></p>
              {source.read_at === undefined ? null : <time dateTime={source.read_at}>{source.read_at}</time>}
            </LedgerRow>
          ))}
        </Ledger>
      </ModalDialog>
    </>
  );
}
