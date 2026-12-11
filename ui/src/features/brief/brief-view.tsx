// A submitted request stays readable beside its interpreted outcomes and live
// Architect activity, using the saved delivery and the server’s role observation.
import React, { useState } from "react";
import {
  Button, Icon, Ledger, LedgerRow, LinkButton, LiveTeamCard, ModalDialog, RowRequest, Stage, StageLead, StageRail,
  WorkspaceLink, WorkspaceStage, stageWorkRoleHandles,
} from "../../ui";
import type { WorkspaceAddress } from "../../domain/journey";
import { formatBytes } from "../../domain/attachments";
import { isUnblockedNewWorkspace, needsServiceChoice, shortCommit } from "../../domain/adoption";
import { migrationHeadingForBrief } from "../../domain/migration";
import { isActiveTestRepair, repairHeadingForBrief } from "../../domain/test-repair";
import { agentIsRunning } from "../../domain/launch-choices";
import { ROLE_TITLES, formatShortDateTime, roleHasLiveWork } from "../../domain/roles";
import type {
  BriefSourceRead, RepositoryMigration, SubmittedBrief, TeamMessage,
  TeamRoleState, TeamSnapshot, TestRepair, WorkspaceAdoption,
} from "../../types";
import type { DesignNoteDraft } from "../../workspace-route";

interface BriefViewProps {
  brief: SubmittedBrief;
  designAddress?: WorkspaceAddress;
  onNavigate?: (address: WorkspaceAddress) => void;
  adoption?: WorkspaceAdoption;
  testRepair?: TestRepair;
  migration?: RepositoryMigration;
  adoptionPanel?: React.ReactNode;
  savedStrategySelector?: React.ReactNode;
  savedServiceSelector?: React.ReactNode;
  team: TeamSnapshot | null;
  messages: readonly TeamMessage[];
  disconnected?: boolean;
  disabled: boolean;
  sending: boolean;
  message: string | null;
  startingSaved: boolean;
  startSavedLabel?: string;
  startSavedMessage: string | null;
  activeNote: DesignNoteDraft | null;
  sendingNote: boolean;
  agentsChannelOpen?: boolean;
  onSend: () => void;
  onStartArchitect: () => void;
  startingArchitect?: boolean;
  startArchitectError?: string | null;
  onStartSaved?: () => void;
  onCorrect: (subject: string) => void;
  onDraftNote: (words: string) => void;
  onCancelNote: () => void;
  onSendNote: () => void;
  visibleTerminalHandle?: string;
  onFocusAgent?: (role: TeamRoleState, messageID?: string) => void;
  onToggleChannel: (trigger: HTMLButtonElement) => void;
  onToggleTerminal?: (role: TeamRoleState, trigger: HTMLButtonElement) => void;
  onReplyMessage?: (message: TeamMessage) => void;
}

// BriefView shows repository adoption/baseline state while first-use setup holds
// a saved request, and live Architect startup and design progress once the real wake occurs.
export function BriefView({
  brief,
  designAddress,
  onNavigate,
  adoption,
  testRepair,
  migration,
  adoptionPanel,
  savedStrategySelector,
  savedServiceSelector,
  team,
  messages,
  disconnected = false,
  disabled,
  sending,
  message,
  startingSaved,
  startSavedLabel = "Start designing",
  startSavedMessage,
  activeNote,
  sendingNote,
  agentsChannelOpen = false,
  onSend,
  onStartArchitect,
  startingArchitect = false,
  startArchitectError = null,
  onStartSaved,
  onCorrect,
  onDraftNote,
  onCancelNote,
  onSendNote,
  visibleTerminalHandle,
  onFocusAgent,
  onToggleChannel,
  onToggleTerminal,
  onReplyMessage,
}: BriefViewProps) {
  const direction = brief.outcomes?.direction;
  const read = brief.architect_read_at !== undefined || direction !== undefined;
  const delivery = brief.delivery;
  const heldByMigration = migration !== undefined && migration.feature_change_id === brief.change_id;
  const postMigrationReady = heldByMigration && migration.state === "ready" && migration.feature_commit !== undefined;
  const migrationRestart = heldByMigration && migration.state === "restart";
  const adoptionPending = (adoption !== undefined && !isUnblockedNewWorkspace(adoption)) || isActiveTestRepair(testRepair);
  const currentCommit = postMigrationReady ? migration.feature_commit : adoption?.repository.commit;
  const currentCommitShort = shortCommit(currentCommit);
  const staleDelivery = !postMigrationReady && delivery !== undefined && currentCommit !== undefined && delivery.commit !== currentCommit;
  const canStartSaved = brief.action === "start" && currentCommit !== undefined && onStartSaved !== undefined;
  const waitingOnAdoption = (adoptionPending || heldByMigration) && (
    canStartSaved ||
    heldByMigration ||
    (!read && (
      isActiveTestRepair(testRepair) ||
      delivery === undefined ||
      delivery.state === "queued" ||
      delivery.state === "retry" ||
      staleDelivery
    ))
  );
  const architect = team?.roles.find((role) => role.role === "guide");
  const offline = team?.chorus_status === "unavailable";
  const running = agentIsRunning(architect);
  const sent = delivery?.state === "sent" && !staleDelivery;
  const hasDesign = designAddress !== undefined;
  const architectStopped = !read && !hasDesign && !waitingOnAdoption && !staleDelivery &&
    architect?.availability === "stopped" &&
    (architect.state === "ended" || architect.state === "error" || sent);
  const showManualRetry = !architectStopped && brief.action === "retry" &&
    (waitingOnAdoption || !running);

  const activity = team?.roles.filter((role) =>
    (role.active_change_id === brief.change_id ||
      (role.role === "guide" && role.active_change_id === undefined)) &&
    role.activity !== undefined).slice(0, 3) ?? [];
  const designMessages = messages.filter((item) =>
    item.sender_role === "guide" || item.sender_role === "skeptic" || item.sender_role === "you");

  const architectShownInStage = architect !== undefined &&
    stageWorkRoleHandles("discover", team?.roles ?? [], brief.change_id).has(architect.handle);
  const architectNarrating = architectShownInStage && architect?.progress !== undefined;
  const readingBrief = !heldByMigration && !canStartSaved && direction === undefined && !architectNarrating && read;
  const startupStatus = read
    ? undefined
    : architectStopped
      ? "The Architect stopped before opening your request"
      : running
        ? architect?.state === "starting"
          ? "Starting the Architect…"
          : "Waiting for the Architect to open your request…"
        : undefined;
  const heading = heldByMigration && (!isActiveTestRepair(testRepair) || migration.state !== "waiting_for_baseline")
    ? migrationHeadingForBrief(migration, brief.action, adoption?.next === "fix_tests")
    : canStartSaved
      ? staleDelivery
        ? "Repository moved to a newer commit"
        : needsServiceChoice(adoption)
          ? "Choose what Highbay should design"
          : "Ready to start design"
      : hasDesign
        ? direction !== undefined ? "What the design covers" : "Your request"
        : direction !== undefined
          ? "What the proposal will cover"
          : architectNarrating
            ? "Designing your request"
            : readingBrief
              ? "Architect is reading your request"
              : !waitingOnAdoption && startupStatus !== undefined
                ? startupStatus
                : delivery?.state === "sending"
                  ? "Sending your request to the Architect…"
                  : delivery?.state === "retry" && !staleDelivery
                    ? "Could not confirm delivery to the Architect"
                    : waitingOnAdoption && isActiveTestRepair(testRepair)
                      ? repairHeadingForBrief(testRepair)
                      : waitingOnAdoption && adoption !== undefined
                        ? adoption.next === "wait_for_baseline"
                          ? "Checking baseline tests before starting"
                          : adoption.next === "fix_tests"
                            ? "Fix failing baseline tests before starting"
                            : adoption.next === "run_baseline"
                              ? "Run baseline tests before starting"
                              : adoption.next === "resolve_findings"
                                ? "Resolve repository blockers before starting"
                                : "Sending your request to the Architect…"
                        : sent
                          ? "Request sent to the Architect"
                          : offline
                            ? "Project channel is offline"
                            : "Waiting to start the Architect";

  const visibleActivity = readingBrief
    ? activity.filter((role) => !(role.role === "guide" && role.activity === "Reading the brief"))
    : activity;
  const statusText = visibleActivity.length > 0
    ? visibleActivity.map((role) => `${ROLE_TITLES[role.role]} · ${role.activity}`).join(" · ")
    : !read
      ? undefined
      : !running
        ? direction === undefined
          ? "Architect opened your request"
          : "Architect saved these outcomes"
        : direction === undefined
          ? undefined
          : "Architect is drafting the proposal";

  function rowNoteFor(subject: string): DesignNoteDraft | null {
    return activeNote !== null &&
      activeNote.context.kind === "correction" &&
      activeNote.changeID === brief.change_id &&
      activeNote.subject === subject
      ? activeNote
      : null;
  }

  function renderCorrectionBox(subject: string): React.ReactNode | undefined {
    const current = rowNoteFor(subject);
    if (current === null) return undefined;
    return (
      <RowRequest
        words={current.words}
        saving={sendingNote}
        disabled={disabled}
        error={current.error}
        onWords={onDraftNote}
        onCancel={onCancelNote}
        onSend={onSendNote}
      />
    );
  }

  return (
    <WorkspaceStage layout="split" view="brief">
      <StageLead>
        <h1>{heading}</h1>
        <span className="highbay-visually-hidden" role="status">
          {readingBrief ? "Reading the brief" : ""}
        </span>
        {staleDelivery && !migrationRestart && delivery !== undefined && currentCommitShort !== undefined ? (
          <p className="stage-subtitle">
            This request was started on commit <code>{shortCommit(delivery.commit)}</code>, and the repository is now at{" "}
            <code>{currentCommitShort}</code>. Your original words and files stay saved under Your request.
          </p>
        ) : null}
        {waitingOnAdoption && !canStartSaved ? adoptionPanel : null}
        {canStartSaved && currentCommitShort !== undefined ? (
          <div className="brief-delivery">
            {migrationRestart ? (
              <p>
                Baseline tests now pass on commit <code>{currentCommitShort}</code>. Your original words and files stay saved while Highbay migrates the existing behavior first.
              </p>
            ) : savedServiceSelector === undefined && savedStrategySelector === undefined ? (
              <p>
                {postMigrationReady
                  ? <>Migration and cleanup settled on commit <code>{currentCommitShort}</code>. Start designing your saved request now.</>
                  : staleDelivery
                    ? <>Start designing on commit <code>{currentCommitShort}</code> to check its baseline and notify the Architect.</>
                    : <>Start designing on commit <code>{currentCommitShort}</code> to run baseline checks and notify the Architect.</>}
              </p>
            ) : null}
            {savedStrategySelector}
            {savedServiceSelector}
            <Button
              variant="primary"
              disabled={disabled || startingSaved}
              onClick={onStartSaved}
            >
              {startingSaved ? (migrationRestart ? "Restarting…" : "Starting…") : startSavedLabel}
            </Button>
            {startSavedMessage !== null ? <p className="workspace-error" role="alert">{startSavedMessage}</p> : null}
          </div>
        ) : null}
        {waitingOnAdoption && canStartSaved ? adoptionPanel : null}
        {offline || waitingOnAdoption || hasDesign ? null : <Stage current={direction === undefined ? "Outcomes" : "Flows"} />}
        {hasDesign && onNavigate !== undefined ? (
          <div className="workspace-actions">
            <WorkspaceLink variant="accent" address={designAddress} onNavigate={onNavigate}>
              Open design <Icon name="arrow" />
            </WorkspaceLink>
          </div>
        ) : null}
        {direction !== undefined && !canStartSaved ? (
          <>
            <p className="stage-subtitle">
              Correct anything that misses what you meant.
            </p>
            <Ledger label="System scope and outcomes">
              <LedgerRow
                correction={{
                  label: "Correct system scope",
                  expanded: rowNoteFor(direction.system_scope) !== null,
                  disabled,
                  onClick: () => rowNoteFor(direction.system_scope) !== null ? onCancelNote() : onCorrect(direction.system_scope),
                }}
                request={renderCorrectionBox(direction.system_scope)}
              >
                <strong>{direction.system_scope}</strong>
              </LedgerRow>
              {direction.outcomes.map((outcome, index) => (
                <LedgerRow
                  key={index}
                  index={index + 1}
                  correction={{
                    label: "Correct " + outcome,
                    expanded: rowNoteFor(outcome) !== null,
                    disabled,
                    onClick: () => rowNoteFor(outcome) !== null ? onCancelNote() : onCorrect(outcome),
                  }}
                  request={renderCorrectionBox(outcome)}
                >
                  {outcome}
                </LedgerRow>
              ))}
            </Ledger>
          </>
        ) : null}
        {canStartSaved ? null : <BriefSources sources={direction?.source_reads} />}
        {offline || waitingOnAdoption ? null : (
          <div className="brief-activity" data-channel-open={agentsChannelOpen || undefined}>
            <LiveTeamCard
              label="Agent activity"
              messages={agentsChannelOpen ? [] : designMessages}
              roles={team?.roles ?? []}
              heartbeatActive={!architectShownInStage && statusText !== undefined && running}
              heartbeat={architectShownInStage || statusText === undefined ? undefined : <span>{statusText}</span>}
              heartbeatPulse={!disconnected && architect !== undefined && architect.availability === "running" && roleHasLiveWork(architect)}
              actionLabel="Project channel"
              channelOpen={agentsChannelOpen}
              visibleTerminalHandle={visibleTerminalHandle}
              onOpenChannel={(event) => onToggleChannel(event.currentTarget)}
              onFocusAgent={onFocusAgent}
              onToggleTerminal={onToggleTerminal}
              onReplyMessage={onReplyMessage}
            />
          </div>
        )}
        {architectStopped ? (
          <div className="brief-delivery">
            <Button
              variant="primary"
              disabled={disabled || startingArchitect}
              onClick={onStartArchitect}
            >
              {startingArchitect ? "Starting…" : "Start the Architect"}
            </Button>
            {startArchitectError ? <p className="workspace-error" role="alert">{startArchitectError}</p> : null}
          </div>
        ) : showManualRetry || (sending && !running) ? (
          <div className="brief-delivery">
            {offline ? (
              <p>Run <code>highbay up</code> in your terminal, then send your request to the Architect.</p>
            ) : heldByMigration && migration.state === "retry_architect" ? (
              <p>Highbay could not confirm that the Architect received the migration notice.</p>
            ) : null}
            <Button
              variant="primary"
              disabled={disabled || sending}
              onClick={onSend}
            >
              {sending ? "Starting Architect…" : "Send to Architect"}
            </Button>
            {message !== null ? <p className="workspace-error" role="alert">{message}</p> : null}
          </div>
        ) : null}
      </StageLead>
      <StageRail title="Your request" label="Submitted request">
        <OriginalBrief brief={brief} />
      </StageRail>
    </WorkspaceStage>
  );
}

// OriginalBrief keeps the submitted words and files available while the design changes around them.
export function OriginalBrief({ brief }: { brief: SubmittedBrief }) {
  const delivery = brief.delivery;
  return (
    <section className="brief-original" aria-label="Submitted request">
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
      {delivery !== undefined ? (
        <div className="brief-scope">
          <span>Commit <code>{shortCommit(delivery.commit)}</code></span>
          {delivery.strategy === "migrate_first" ? <span>Migrate first</span> : null}
          {delivery.service?.type === "existing" ? (
            <span>Adopting <code>{delivery.service.value.package_dir}</code></span>
          ) : delivery.service?.type === "new_service" ? (
            <span>Adding a new service</span>
          ) : null}
        </div>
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
              {source.read_at === undefined ? null : (
                <time dateTime={source.read_at}>{formatShortDateTime(source.read_at)}</time>
              )}
            </LedgerRow>
          ))}
        </Ledger>
      </ModalDialog>
    </>
  );
}
