// Global notices, modal dialogs, and the docked Agents room rendered across /views.
import React, { useRef } from "react";
import { PauseBuildDialog, SetAsideDialog, type PausableBuild, type SetAsideSelection } from "./features/build/build-view";
import { BaselineOutputDialog } from "./features/project/adoption-panel";
import { CleanupStoryReportDialog } from "./features/project/migration-panel";
import { RepairDiffDialog } from "./features/project/test-repair-panel";
import { WorkspaceReference } from "./features/project/project-view";
import { SessionEndedNotice } from "./features/project/session-view";
import { SupportInfo } from "./features/project/support-info";
import { UpdateBanner, type UpdateProgress } from "./features/project/update-view";
import { ProjectChannel } from "./features/agents/project-channel";
import { DeliveryStatusLine, QuickMessagePopover } from "./features/agents/quick-message";
import { ModelsView } from "./features/agents/models-view";
import { DesignUpdates } from "./features/inspect/design-updates";
import { ProposalVersionNotice } from "./features/proposal/proposal-view";
import { ArrivalToast, Button, Dock, Icon, ModalDialog, NeedsYouTray, RoleAvatar, StageLiveRegion, TerminalPane, Textarea, TextInput } from "./ui";
import { teamMessageRefKey, teamMessageRefMatches } from "./domain/conversation";
import {
  ROLE_TITLES, activeCrewFaces, formatSenderName, isConfigurableAgentRole,
  roleNeedsUserInput, serverRoleAttentionByHandle,
} from "./domain/roles";
import type { WorkspaceAddress } from "./domain/journey";
import type { BrowserSession, ChangeCard, StudioSnapshot, TeamSnapshot, UpdateStatusResult, WorkspaceOverview } from "./types";
import type { AdoptionController } from "./workspace-adoption-controller";
import type { AgentsController } from "./workspace-agents-controller";
import type { CompanionController } from "./workspace-companion-controller";
import {
  stageKeyFor, stageWorkCardMode,
  type AgentsTab, type SelectedChangeContent, type SessionStatus,
} from "./workspace-route";

export interface WorkspaceNoticesProps {
  sessionStatus: SessionStatus;
  unsavedLines: string[];
  fileNames: string[];
  showReconnecting: boolean;
  hasPendingLink: boolean;
  openingPendingLink: boolean;
  replacementLinkRejected: boolean;
  onOpenPendingLink: () => void;
  onStayOnPage: () => void;
  updateStatus: UpdateStatusResult | null;
  updateProgress: UpdateProgress | null;
  uiBuildChanged: boolean;
  selectedFileNames: string[];
  disabled: boolean;
  onInstallUpdate: () => void;
  onCheckUpdateRestart: (targetVersion: string) => void;
  onReloadPage: () => void;
}

// WorkspaceNotices renders session, reconnect, pending-link, and update banners above the view.
export function WorkspaceNotices({
  sessionStatus, unsavedLines, fileNames, showReconnecting, hasPendingLink, openingPendingLink,
  replacementLinkRejected, onOpenPendingLink, onStayOnPage,
  updateStatus, updateProgress, uiBuildChanged, selectedFileNames, disabled,
  onInstallUpdate, onCheckUpdateRestart, onReloadPage,
}: WorkspaceNoticesProps) {
  const copyUnsent = useRef<HTMLButtonElement>(null);
  const unsent = fileNames.length === 0 ? "Unsent text" : unsavedLines.length === 0 ? "Unsent files" : "Unsent text and files";
  return (
    <>
      {sessionStatus === "ended" ? (
        <SessionEndedNotice unsavedLines={unsavedLines} fileNames={fileNames} copyButtonRef={copyUnsent} />
      ) : null}
      {showReconnecting ? (
        <div className="recovery-banner recovery-stack" role="status">
          <strong>Reconnecting to the Highbay server…</strong>
          <p>Actions are paused until the page catches up.</p>
        </div>
      ) : null}
      {hasPendingLink ? (
        <section id="highbay-pending-link" className="recovery-notice recovery-stack">
          <p>{unsent} will be discarded once the new session opens.</p>
          <div className="workspace-actions">
            <Button id="highbay-open-pending-link" variant="secondary" onClick={onOpenPendingLink} disabled={openingPendingLink}>
              {openingPendingLink ? "Opening link…" : "Open link and discard draft"}
            </Button>
            <Button variant="ghost" onClick={() => {
              onStayOnPage();
              copyUnsent.current?.focus();
            }} disabled={openingPendingLink}>Stay on this page</Button>
          </div>
        </section>
      ) : null}
      {replacementLinkRejected ? (
        <div className="recovery-notice workspace-actions">
          <p role="status">The new link couldn’t open. Run <code>highbay</code> in the project folder for a fresh link.</p>
          <Button variant="ghost" onClick={onStayOnPage}>Dismiss</Button>
        </div>
      ) : null}
      <UpdateBanner
        available={updateStatus}
        progress={updateProgress}
        uiBuildChanged={uiBuildChanged}
        selectedFileNames={selectedFileNames}
        disabled={disabled}
        onInstall={onInstallUpdate}
        onCheckRestart={onCheckUpdateRestart}
        onReload={onReloadPage}
      />
    </>
  );
}

export interface WorkspaceOverlaysProps {
  address: WorkspaceAddress;
  stage?: "Discover" | "Design" | "Build" | "Validate";
  disconnected?: boolean;
  disabled: boolean;
  buildBusy: boolean;
  buildToPause: PausableBuild | undefined;
  onClosePauseBuild: () => void;
  verdictSetAside: SetAsideSelection | undefined;
  onCloseVerdictSetAside: () => void;
  card: ChangeCard | undefined;
  selected: SelectedChangeContent | null;
  mergedDesign: StudioSnapshot | null;
  session: BrowserSession;
  workspace: WorkspaceOverview;
  changes: { change_id: string; summary: string }[];
  buildStatus: string | undefined;
  serviceTitles: ReadonlyMap<string, string>;
  singleServiceKey: string | undefined;
  settledWorkerHandles?: ReadonlySet<string>;
  adoption: AdoptionController;
  agents: AgentsController;
  companion: CompanionController;
  onNavigate: (next: WorkspaceAddress, content?: SelectedChangeContent | null) => void;
  onRender: () => void;
}

// WorkspaceOverlays composes global dialogs and the docked Agents room below the stage.
export function WorkspaceOverlays({
  address, stage, disconnected = false, disabled, buildBusy, buildToPause, onClosePauseBuild, verdictSetAside, onCloseVerdictSetAside,
  card, selected, mergedDesign, session, workspace, changes, buildStatus,
  serviceTitles, singleServiceKey, settledWorkerHandles, adoption, agents, companion, onNavigate, onRender,
}: WorkspaceOverlaysProps) {
  const { team } = workspace;
  const roleAttention = serverRoleAttentionByHandle(workspace.waiting, settledWorkerHandles);
  const agentsState = agents.state;
  const companionState = companion.state;
  const designNote = companionState.designNote;
  const activeFaces = activeCrewFaces(team.roles, roleAttention);
  const changeUpdates = card?.design_updates;
  const latestRevision = card?.proposed_revision?.request_revision ?? card?.request_revision;
  const addressedDocument = address.kind === "change" && address.proposal?.design?.kind === "document"
    ? address.proposal : undefined;
  const selectedUpdate = addressedDocument?.design?.kind === "document" ? addressedDocument.design.update : undefined;
  const terminalRole = team.roles.find((item) => item.handle === agentsState.terminal?.handle) ?? agentsState.terminal;
  const terminals = team.roles.filter((item) =>
    item.has_terminal ||
    item.state === "ended" ||
    item.state === "error" ||
    (item.state === "not_started" &&
      (item.role === "guide" || item.assignment === "unread" || item.assignment === "nothing_owed")));
  const deliveryTracker = agents.deliveryTracker(team, roleAttention);
  const quickStage = stageKeyFor(stage);
  const showFloatingDelivery = !agentsState.open && !agentsState.quickMessageOpen &&
    deliveryTracker !== undefined && deliveryTracker.phase !== "read";
  const channelVisible = agentsState.open && agentsState.tab === "channel";
  const waitingMessageKeys = new Set(workspace.waiting.flatMap(({ request }) =>
    request.type === "agent" && request.value.kind === "message" && request.value.message !== undefined
      ? [teamMessageRefKey(request.value.message)]
      : []));
  const arrivalMatch = !channelVisible && !agentsState.needsYouOpen && agentsState.arrivalToastKey !== null
    ? workspace.waiting.find(({ request }) =>
        request.type === "agent" && request.value.kind === "message" &&
        request.value.message !== undefined && teamMessageRefKey(request.value.message) === agentsState.arrivalToastKey,
      )
    : undefined;
  const arrivalRequest = arrivalMatch?.request.type === "agent" ? arrivalMatch.request.value : null;
  const arrivalMessage = arrivalRequest?.message === undefined
    ? undefined
    : agents.mergedMessages(team).find((item) => teamMessageRefMatches(item, arrivalRequest.message!));
  const arrivalExtraCount = Math.max(0, workspace.waiting.length - 1);
  const startRoleFromTracker = (role: (typeof team.roles)[number]) => {
    if (isConfigurableAgentRole(role.role)) {
      void agents.startModelRole(role.role, role.service_key);
    }
  };
  const referenceSnapshot = address.kind === "project-design"
    ? mergedDesign ?? undefined
    : selected?.earlierDesign ?? selected?.design?.snapshot;
  const newerProposal = selected?.newerProposal;
  const canSendInspectionQuestion = !disabled && newerProposal === undefined &&
    !companionState.sendingDesignNote && (designNote?.words.trim() ?? "") !== "";

  return (
    <>
      <PauseBuildDialog build={buildToPause} busy={buildBusy} onClose={onClosePauseBuild} />
      <BaselineOutputDialog
        output={adoption.state.output}
        disabled={disabled}
        onClose={adoption.closeOutput}
        onLoadMore={adoption.loadMoreOutput}
      />
      <RepairDiffDialog
        diff={adoption.state.diff}
        latestCandidateCommit={
          adoption.state.diff.kind === "cleanup"
            ? workspace.migration?.cleanup?.cleanup_id === adoption.state.diff.subjectID
              ? workspace.migration?.cleanup?.candidate?.commit
              : undefined
            : workspace.test_repair?.repair_id === adoption.state.diff.subjectID
              ? workspace.test_repair?.candidate?.commit
              : undefined
        }
        disabled={disabled}
        onClose={adoption.closeRepairDiff}
        onLoadMore={adoption.loadMoreRepairDiff}
        onReload={adoption.reloadRepairDiff}
      />
      <CleanupStoryReportDialog
        report={adoption.state.storyReport}
        onClose={adoption.closeCleanupStoryReport}
      />
      <SetAsideDialog selection={verdictSetAside} busy={buildBusy} onClose={onCloseVerdictSetAside} />
      <ModalDialog
        id="highbay-workspace-editable-file"
        open={companionState.editablePath?.path !== undefined}
        title="Editable file"
        onClose={() => { companionState.editablePath = null; onRender(); }}
      >
        <TextInput
          aria-label="Editable file path"
          value={companionState.editablePath?.path ?? ""}
          readOnly
          onFocus={(event) => event.currentTarget.select()}
        />
      </ModalDialog>
      {card === undefined || changeUpdates === undefined || latestRevision === undefined ? null : (
        <DesignUpdates
          key={card.change_id}
          changeID={card.change_id}
          revision={latestRevision}
          updates={changeUpdates}
          open={companionState.openDesignUpdates === card.change_id || selectedUpdate !== undefined}
          selected={selectedUpdate}
          disabled={disabled || companionState.designUpdatePending}
          error={companionState.designUpdateError}
          onClose={() => {
            companionState.openDesignUpdates = null;
            if (addressedDocument?.design?.kind === "document" && selectedUpdate !== undefined) {
              onNavigate({
                kind: "change",
                id: card.change_id,
                proposal: {
                  revision: addressedDocument.revision, saved: addressedDocument.saved,
                  design: { ...addressedDocument.design, update: undefined },
                },
              }, selected);
            } else onRender();
          }}
          onNavigate={(next) => { companionState.openDesignUpdates = null; onNavigate(next, selected); }}
          onCancel={(updateID) => void companion.changeDesignUpdate("cancel_design_update", {
            change_id: card.change_id, update_id: updateID,
          })}
          onResolve={(updateID, resolution) => void companion.changeDesignUpdate("resolve_design_update", {
            change_id: card.change_id, update_id: updateID, resolution,
          })}
          onUndo={(id) => companion.requestDesignAction(card.change_id, latestRevision, "undo", id)}
          onRestore={(revision) => companion.requestDesignAction(card.change_id, latestRevision, "restore", revision)}
        />
      )}
      <ModalDialog
        id="workspace-design-note"
        open={designNote !== null && designNote.context.kind === "inspection"}
        title="Ask the Architect"
        dismissible={!companionState.sendingDesignNote}
        onClose={companion.closeDesignNote}
        footer={
          <Button
            variant="primary"
            type="submit"
            form="workspace-design-note-form"
            disabled={!canSendInspectionQuestion}
          >
            {companionState.sendingDesignNote ? "Sending…" : "Send to Architect"}
          </Button>
        }
      >
        {designNote === null ? null : (
          <>
            <blockquote>{designNote.subject}</blockquote>
            {newerProposal === undefined ? null : (
              <ProposalVersionNotice onReview={() => {
                companion.closeDesignNote();
                onNavigate({ kind: "change", id: designNote.changeID, proposal: { revision: newerProposal } });
              }} />
            )}
            <form
              id="workspace-design-note-form"
              onSubmit={(event) => {
                event.preventDefault();
                if (canSendInspectionQuestion) void companion.sendDesignNote();
              }}
            >
              <Textarea
                aria-label="Question"
                value={designNote.words}
                rows={4}
                maxLength={3000}
                readOnly={companionState.sendingDesignNote}
                onChange={(event) => companion.draftDesignNote(event.currentTarget.value)}
                onKeyDown={(event) => {
                  if (event.nativeEvent.isComposing) return;
                  if ((event.metaKey || event.ctrlKey) && event.key === "Enter" && canSendInspectionQuestion) {
                    event.preventDefault();
                    void companion.sendDesignNote();
                  }
                }}
              />
            </form>
            {designNote.error === null ? null : <p role="alert" className="workspace-error">{designNote.error}</p>}
          </>
        )}
      </ModalDialog>
      <ModalDialog
        id="workspace-reference"
        variant="sheet"
        open={companionState.referenceOpen}
        title="How Highbay designs your system"
        onClose={() => { companionState.referenceOpen = false; onRender(); }}
        footer={
          <Button variant="ghost" onClick={companion.openSupport}>
            Support info <Icon name="arrow" />
          </Button>
        }
      >
        <WorkspaceReference snapshot={referenceSnapshot} />
      </ModalDialog>
      <SupportInfo
        open={companionState.supportOpen}
        session={session}
        workspace={workspace}
        changes={changes}
        buildStatus={buildStatus}
        traces={companionState.traces}
        refreshing={companionState.supportRefreshing}
        refreshed={companionState.supportRefreshed}
        error={companionState.supportError}
        disabled={disabled}
        onClose={() => { companionState.supportOpen = false; onRender(); }}
        onRefresh={() => void companion.readSupport(true)}
      />
      {agentsState.open ? (
        <Dock<AgentsTab>
          label="Agents"
          value={agentsState.tab}
          headerExtra={activeFaces.length === 0 ? undefined : (
            <span className="workspace-crew-faces" aria-hidden="true">
              {activeFaces.map((face) => <RoleAvatar key={face.key} role={face.role} initial={face.initial} />)}
            </span>
          )}
          onClose={() => agents.close()}
          onChange={agents.selectTab}
          tabs={[
            {
              id: "channel",
              label: "Project channel",
              content: (
                <ProjectChannel
                  active={agentsState.tab === "channel"}
                  conversation={agentsState.conversation}
                  team={team}
                  serviceTitles={serviceTitles}
                  singleServiceKey={singleServiceKey}
                  onTerminal={agents.openTerminal}
                  onMentionRole={(role) => agents.mentionAgentInChannel(role, serviceTitles, singleServiceKey)}
                  onStartRole={startRoleFromTracker}
                  words={agentsState.channelDraft.words}
                  files={agentsState.channelFiles}
                  focusSeq={agentsState.focusComposerSeq}
                  focusMessageID={agentsState.focusMessageID}
                  focusMessageMode={agentsState.focusMessageMode}
                  focusMessageSeq={agentsState.focusMessageSeq}
                  waitingMessageKeys={waitingMessageKeys}
                  dismissingMessageKey={agentsState.dismissingMessageKey}
                  onDismissMessage={(ref) => void agents.dismissMessage(ref)}
                  deliveryTracker={deliveryTracker}
                  offline={disconnected}
                  readingPosition={agentsState.channelReading}
                  onRememberReading={agents.rememberChannelReading}
                  busy={agentsState.sendingMessage}
                  disabled={disabled || agentsState.channelReadError !== null}
                  message={agentsState.channelError ?? agentsState.dismissMessageError}
                  readError={agentsState.channelReadError}
                  onRefresh={agents.forceChannelRefresh}
                  replyTo={agentsState.channelDraft.replyTo}
                  onReply={agents.setChannelReply}
                  onReplyMessage={(entry) => agents.replyToMessage(entry, team.roles)}
                  recipient={agentsState.channelDraft.recipient}
                  onRecipient={agents.setChannelRecipient}
                  onFiles={agents.setChannelFiles}
                  onWords={agents.setChannelWords}
                  onSend={() => void agents.sendChannelMessage()}
                />
              ),
            },
            {
              id: "terminals",
              label: "Terminals",
              content:
                terminalRole === null ? (
                  terminals.length === 0 ? (
                    <p>Start an agent in Models to open its terminal.</p>
                  ) : (
                    <ul className="terminal-roster">
                      {terminals.map((item) => (
                        <li key={item.handle}>
                          <Button variant="ghost" onClick={() => agents.openTerminal(item)}>
                            <RoleAvatar role={item.role} />
                            {formatSenderName(item.role, item.service_key, serviceTitles, singleServiceKey)}
                          </Button>
                        </li>
                      ))}
                    </ul>
                  )
                ) : (
                  <section className="workspace-terminal" aria-label={ROLE_TITLES[terminalRole.role] + " terminal"}>
                    <TerminalPane
                      key={terminalRole.handle}
                      role={terminalRole.role}
                      roleState={terminalRole}
                      roleAttention={roleAttention}
                      changes={changes}
                      autoFocus={agentsState.terminalAutoFocus}
                      restartSeq={agentsState.terminalRevision}
                      disabled={disabled}
                      restarting={agentsState.restartRole}
                      showPaneLabel
                      labelledByTab={false}
                      toolbarLeading={terminals.length > 1 ? (
                        <ul className="terminal-switcher" aria-label="Switch terminal">
                          {terminals.map((item) => (
                            <li key={item.handle}>
                              <Button
                                variant="ghost"
                                aria-pressed={item.handle === terminalRole.handle}
                                onClick={() => agents.openTerminal(item)}
                              >
                                <RoleAvatar role={item.role} />
                                {formatSenderName(item.role, item.service_key, serviceTitles, singleServiceKey)}
                              </Button>
                            </li>
                          ))}
                        </ul>
                      ) : undefined}
                      toolbarError={agentsState.terminalError}
                      showEscapeHint
                      onConsumeAutoFocus={agents.consumeTerminalAutoFocus}
                      onCreateTicket={(_, signal) => agents.createTerminalTicket(terminalRole, signal)}
                      onRestart={isConfigurableAgentRole(terminalRole.role) ? () => void agents.restartTerminal(terminalRole) : undefined}
                      onFocusEscape={() => document.getElementById("highbay-dock-close")?.focus()}
                    />
                  </section>
                ),
            },
            {
              id: "models",
              label: "Models",
              content: (
                <ModelsView
                  team={team}
                  roleAttention={roleAttention}
                  options={agentsState.options}
                  draft={agentsState.modelDraft}
                  discoveryError={agentsState.optionsError}
                  actionError={agentsState.teamActionError}
                  refreshing={agentsState.refreshingOptions}
                  working={disabled || agentsState.teamActionPending || agentsState.restartRole}
                  serviceTitles={serviceTitles}
                  singleServiceKey={singleServiceKey}
                  onRefresh={() => void agents.refreshOptions()}
                  onChoice={agents.setModelDraftChoice}
                  onSave={agents.saveModelChoice}
                  onStart={agents.startModelRole}
                  onRestart={(role, choice) => void agents.restartTerminal(role, choice)}
                  onLimit={agents.setParallelBuilderLimit}
                />
              ),
            },
          ]}
        />
      ) : null}
      <ArrivalToast
        request={arrivalRequest}
        message={arrivalMessage}
        extraCount={arrivalExtraCount}
        disabled={disabled || disconnected}
        dismissing={arrivalRequest?.message !== undefined &&
          agentsState.dismissingMessageKey === teamMessageRefKey(arrivalRequest.message)}
        dismissError={agentsState.dismissMessageError}
        serviceTitles={serviceTitles}
        singleServiceKey={singleServiceKey}
        onReply={(req) => agents.replyToMessageRequest(req, team)}
        onDismiss={(ref) => void agents.dismissMessage(ref)}
        onHide={agents.hideArrivalToast}
        onOpenTray={() => agents.setNeedsYouOpen(true)}
      />
      <QuickMessagePopover
        open={agentsState.quickMessageOpen}
        stage={quickStage}
        roles={team.roles}
        words={agentsState.channelDraft.words}
        recipient={agentsState.channelDraft.recipient}
        busy={agentsState.sendingMessage}
        disabled={disabled}
        error={agentsState.channelError}
        tracker={deliveryTracker}
        offline={disconnected}
        serviceTitles={serviceTitles}
        singleServiceKey={singleServiceKey}
        onClose={agents.closeQuickMessage}
        onWords={agents.setChannelWords}
        onRecipient={agents.setChannelRecipient}
        onSend={() => void agents.sendChannelMessage()}
        onOpenChannel={agents.openChannel}
        onStartRole={startRoleFromTracker}
      />
      {showFloatingDelivery && deliveryTracker !== undefined ? (
        <div className="floating-delivery-dock">
          <DeliveryStatusLine
            tracker={deliveryTracker}
            offline={disconnected}
            serviceTitles={serviceTitles}
            singleServiceKey={singleServiceKey}
            onOpenChannel={agents.openChannel}
            onStartRole={startRoleFromTracker}
            compact
          />
        </div>
      ) : null}
    </>
  );
}

export interface WorkspaceNeedsYouTrayProps {
  workspace: WorkspaceOverview;
  disconnected: boolean;
  disabled: boolean;
  showChannelLink: boolean;
  serviceTitles: ReadonlyMap<string, string>;
  singleServiceKey: string | undefined;
  agents: AgentsController;
  onNavigate: (next: WorkspaceAddress) => void;
  onRefresh: () => void;
}

// WorkspaceNeedsYouTray binds the top-bar Needs you popover tray to the saved
// workspace attention queue and AgentsController without duplicating wiring.
export function WorkspaceNeedsYouTray({
  workspace, disconnected, disabled, showChannelLink, serviceTitles, singleServiceKey,
  agents, onNavigate, onRefresh,
}: WorkspaceNeedsYouTrayProps) {
  const { team, waiting, unreadable } = workspace;
  return (
    <NeedsYouTray
      open={agents.state.needsYouOpen}
      onOpenChange={agents.setNeedsYouOpen}
      waiting={waiting}
      unreadable={unreadable}
      roles={team.roles}
      messages={agents.mergedMessages(team)}
      channelHistoryIncomplete={workspace.channel_history_incomplete}
      statusUnknown={unreadable.length > 0}
      disconnected={disconnected}
      disabled={disabled}
      showChannelLink={showChannelLink}
      serviceTitles={serviceTitles}
      singleServiceKey={singleServiceKey}
      dismissingMessageKey={agents.state.dismissingMessageKey}
      dismissMessageError={agents.state.dismissMessageError}
      restartingHandle={agents.state.restartingHandle}
      restartErrorHandle={agents.state.restartErrorHandle}
      restartErrorMessage={agents.state.restartErrorMessage}
      onNavigate={onNavigate}
      onOpenAgent={agents.openTerminal}
      onFocusAgent={(role, id) => agents.focusAgentInChannel(role, id, team.recent_messages)}
      onRestartAgent={(role) => void agents.restartTerminal(role)}
      onOpenChannel={(id) => id === undefined ? agents.openChannel() : agents.focusChannelMessage(id)}
      onReplyMessageRequest={(req) => agents.replyToMessageRequest(req, team)}
      onDismissMessage={(ref) => void agents.dismissMessage(ref)}
      onRetry={onRefresh}
    />
  );
}

export interface WorkspaceStageBannerProps {
  address: WorkspaceAddress;
  stage?: "Discover" | "Design" | "Build" | "Validate";
  team: TeamSnapshot;
  waiting: WorkspaceOverview["waiting"];
  readyProposals?: WorkspaceOverview["ready_proposals"];
  changeID?: string;
  openBuild?: WorkspaceOverview["open_build"];
  showBuild?: boolean;
  settledWorkerHandles?: ReadonlySet<string>;
  disconnected: boolean;
  disabled?: boolean;
  agents: AgentsController;
  serviceTitles: ReadonlyMap<string, string>;
  singleServiceKey: string | undefined;
}

// WorkspaceStageBanner composes stage-scoped recovery banners and live
// Discover/Build-setup checklists without injecting banners above reading
// views (Work, Current design, Design, Validate).
export function WorkspaceStageBanner({
  address, stage, team, waiting, readyProposals, changeID, openBuild, showBuild = false, settledWorkerHandles,
  disconnected, disabled = false, agents, serviceTitles, singleServiceKey,
}: WorkspaceStageBannerProps) {
  if (address.kind === "project" || address.kind === "project-design") return null;
  const targetProgress = openBuild?.target_progress;
  const buildChangeIDs = showBuild && targetProgress !== undefined
    ? new Set(targetProgress.target.agreements.map((item) => item.change_id))
    : undefined;
  const workMode = stageWorkCardMode({
    address, stage, openBuild, showBuild, waiting, readyProposals, changeID,
  });
  const roleAttention = serverRoleAttentionByHandle(waiting, settledWorkerHandles);
  const handledByBuildDetail = showBuild && targetProgress !== undefined && !targetProgress.paused
    ? new Set([
        ...targetProgress.worker_blockers.map((item) => item.worker.handle),
        ...team.roles
          .filter((role) => (role.role === "builder" || role.role === "test_writer") && roleNeedsUserInput(role, roleAttention))
          .map((role) => role.handle),
      ])
    : undefined;
  return (
    <StageLiveRegion
      stage={stageKeyFor(stage)}
      roles={team.roles}
      roleAttention={roleAttention}
      suppressedBannerHandles={handledByBuildDetail}
      changeID={changeID}
      changeIDs={buildChangeIDs}
      offline={disconnected}
      disabled={disabled}
      showWorkCard={workMode !== "hidden"}
      compactWorkCard={workMode === "compact"}
      restartingHandle={agents.state.restartingHandle ?? null}
      restartErrorHandle={agents.state.restartErrorHandle ?? null}
      restartErrorMessage={agents.state.restartErrorMessage ?? null}
      serviceTitles={serviceTitles}
      singleServiceKey={singleServiceKey}
      onFocusAgent={(role, messageID) => agents.focusAgentInChannel(role, messageID, team.recent_messages)}
      onOpenTerminal={agents.openTerminal}
      onRestartRole={agents.restartTerminal === undefined ? undefined : (role) => void agents.restartTerminal(role)}
    />
  );
}
