// The Respond pane lets the project owner act on one observed request at a time.
import React, { useLayoutEffect, useRef, useState } from "react";
import { saveStoredValue, storedValue } from "../../browser-storage";
import { channelMessageContent, teamMessageRefID, teamMessageRefMatches } from "../../domain/conversation";
import { CLIENT_NAMES } from "../../domain/launch-choices";
import { describeRoleChip, formatSenderName, formatShortDateTime, type ChangeTitle } from "../../domain/roles";
import type { PersonQuestionRequest, TeamRoleState, WorkspaceOverview } from "../../types";
import { Badge, Button, DetailPane, DropdownItem, DropdownMenu, Icon, isVisibleTarget,
  LinkButton, renderMessageMarkdown, TerminalPane } from "../../ui";
import type { AgentsController } from "../../workspace-agents-controller";
import { ActivityMessageComposer } from "../../workspace-message-composer";
import type { ResponseController, ResponseItem } from "./response";

const widthPreference = "highbay.respond.width";
const minimumWidth = 440;
const defaultWidth = 560;
const widenedWidth = 680;
const maximumWidth = 760;

interface RespondPaneProps {
  controller: ResponseController;
  agents: AgentsController;
  refresh: () => Promise<boolean>;
  workspace: WorkspaceOverview;
  changes: readonly ChangeTitle[];
  serviceTitles: ReadonlyMap<string, string>;
  singleServiceKey?: string;
  disabled: boolean;
  draftKey: (question: PersonQuestionRequest) => string;
}

export function RespondPane(props: RespondPaneProps) {
  const { controller, agents, refresh, workspace, changes, serviceTitles, singleServiceKey, disabled, draftKey } = props;
  const surface = useRef<HTMLDivElement>(null);
  const confirmationPanel = useRef<HTMLDivElement>(null);
  const pendingTerminal = useRef<TeamRoleState | undefined>(undefined);
  const fullTerminal = useRef<string | undefined>(undefined);
  const [width, setWidth] = useState(() => boundWidth(Number(storedValue(widthPreference)) || defaultWidth));
  const widthRef = useRef(width);
  const resize = useRef<{ pointer: number; right: number } | undefined>(undefined);
  const [canResize, setCanResize] = useState(false);
  const active = controller.current();

  useLayoutEffect(() => {
    const wideScreen = window.matchMedia("(min-width: 1200px)");
    const update = () => {
      if (!wideScreen.matches) resize.current = undefined;
      setCanResize(wideScreen.matches);
    };
    update();
    wideScreen.addEventListener("change", update);
    return () => wideScreen.removeEventListener("change", update);
  }, []);

  useLayoutEffect(() => {
    const workspace = surface.current?.closest<HTMLElement>("#highbay-workspace-view");
    if (workspace === null || workspace === undefined) return;
    workspace.style.setProperty("--response-pane-width", width + "px");
    return () => {
      workspace.style.removeProperty("--response-pane-width");
    };
  }, [width, active !== undefined]);

  useLayoutEffect(() => {
    const pane = surface.current;
    const detail = pane?.closest<HTMLElement>("[data-detail-pane]");
    if (detail === null || detail === undefined) return;
    const viewport = window.visualViewport;
    const phone = window.matchMedia("(max-width: 640px)");
    const resize = () => {
      detail.style.bottom = viewport != null && phone.matches
        ? `${Math.max(0, window.innerHeight - viewport.height - viewport.offsetTop)}px` : "";
    };
    resize();
    viewport?.addEventListener("resize", resize);
    viewport?.addEventListener("scroll", resize);
    phone.addEventListener("change", resize);
    return () => {
      viewport?.removeEventListener("resize", resize);
      viewport?.removeEventListener("scroll", resize);
      phone.removeEventListener("change", resize);
    };
  }, [active !== undefined]);

  useLayoutEffect(() => {
    if (active === undefined) resize.current = undefined;
  }, [active !== undefined]);

  useLayoutEffect(() => {
    if (active?.resolution?.kind === "answered" && document.activeElement === document.body) {
      confirmationPanel.current?.focus({ preventScroll: true });
    }
  }, [active?.resolution?.kind]);

  useLayoutEffect(() => {
    function handleShortcut(event: KeyboardEvent) {
      if (event.defaultPrevented || !event.ctrlKey || !event.shiftKey || event.altKey || event.metaKey || event.repeat) return;
      const target = event.target instanceof window.Element ? event.target : null;
      if (target?.closest(".xterm") != null) return;
      if (event.code === "Period") {
        const selected = controller.current();
        if (selected?.available && selected.item.kind === "terminal" && selected.item.role.terminal_managed) {
          event.preventDefault();
          openFullTerminal(selected.item.role);
        } else if (fullTerminal.current !== undefined && agents.state.visibleTerminalHandle === fullTerminal.current) {
          event.preventDefault();
          agents.close();
        }
        return;
      }
      if (event.key !== "Enter" || controller.size() === 0 || target?.closest("input, textarea, select, [contenteditable='true']") != null) return;
      event.preventDefault();
      if (controller.current() === undefined) controller.openFirst();
      else controller.move(1);
    }
    document.addEventListener("keydown", handleShortcut);
    return () => document.removeEventListener("keydown", handleShortcut);
  }, [controller, agents]);

  function openFullTerminal(role: TeamRoleState) {
    // Opening the terminal closes Respond through the shared pane handoff.
    agents.openTerminal(role);
    if (role.terminal_managed) {
      fullTerminal.current = role.handle;
      if (!agents.state.terminalExpanded) agents.toggleTerminalSize();
    }
  }

  function focusPaneClose() {
    const pane = surface.current?.closest("[data-detail-pane]");
    const controls = pane?.querySelectorAll<HTMLButtonElement>(".dp-back, .dp-close");
    Array.from(controls ?? []).find(isVisibleTarget)?.focus({ preventScroll: true });
  }

  function resizeTo(pixels: number, persist: boolean) {
    const next = boundWidth(pixels);
    widthRef.current = next;
    setWidth(next);
    if (persist) saveStoredValue(widthPreference, String(next));
  }

  function finishResize(event: React.PointerEvent) {
    if (resize.current?.pointer !== event.pointerId) return;
    resize.current = undefined;
    saveStoredValue(widthPreference, String(widthRef.current));
  }

  if (active === undefined) return null;
  const { item, turn, advancing, resolution, available } = active;
  const terminal = item.kind === "terminal" ? item : undefined;
  const question = item.kind === "question" ? item.question : undefined;
  const currentRole = resolution !== undefined && "role" in resolution ? resolution.role : terminal?.role;
  const name = nameFor(item);
  const following = controller.nextItem();
  const armed = controller.armed(turn);
  const menu = terminal === undefined && !canResize ? null : (
    <DropdownMenu label="Respond options" trigger={<Icon name="more" />} onClosed={() => {
      const role = pendingTerminal.current;
      pendingTerminal.current = undefined;
      if (role !== undefined) openFullTerminal(role);
    }}>
      {!canResize ? null : <DropdownItem onSelect={() => resizeTo(width >= widenedWidth ? defaultWidth : widenedWidth, true)}>
        {width >= widenedWidth ? "Narrow pane" : "Widen pane"}
      </DropdownItem>}
      {terminal === undefined ? null : <DropdownItem disabled={!available} onSelect={() => { pendingTerminal.current = terminal.role; }}>
        {terminal.prompt.terminal === "attached" ? "View terminal" : "Open full terminal"}
      </DropdownItem>}
    </DropdownMenu>
  );
  const count = controller.size();
  const header = <div className="response-header-actions">
    {!canResize ? null : <div className="response-resize" role="separator" tabIndex={0}
      aria-label="Resize Respond pane" aria-orientation="vertical"
      aria-valuemin={minimumWidth} aria-valuemax={maximumWidth} aria-valuenow={width}
      title="Drag or use the arrow keys to resize. Press Enter to reset."
      onPointerDown={(event) => {
        if (event.button !== 0 || resize.current !== undefined) return;
        const bounds = surface.current?.closest("[data-detail-pane]")?.getBoundingClientRect();
        if (bounds === undefined) return;
        event.preventDefault();
        event.currentTarget.focus({ preventScroll: true });
        resize.current = { pointer: event.pointerId, right: bounds.right };
        event.currentTarget.setPointerCapture(event.pointerId);
      }}
      onPointerMove={(event) => {
        if (resize.current?.pointer === event.pointerId) resizeTo(resize.current.right - event.clientX, false);
      }}
      onPointerUp={finishResize} onPointerCancel={finishResize} onLostPointerCapture={finishResize}
      onDoubleClick={() => resizeTo(defaultWidth, true)}
      onKeyDown={(event) => {
        switch (event.key) {
          case "ArrowLeft": resizeTo(width + 24, true); break;
          case "ArrowRight": resizeTo(width - 24, true); break;
          case "Home": resizeTo(minimumWidth, true); break;
          case "End": resizeTo(maximumWidth, true); break;
          case "Enter": resizeTo(defaultWidth, true); break;
          default: return;
        }
        event.preventDefault();
      }} />}
    {count < 2 ? null : <div className="response-pager" role="group" aria-label="Respond to another agent">
      <span>Agent {Math.min(active.position + 1, count)} of {count}</span>
      <Button variant="ghost" aria-label="Previous agent" title="Previous agent" onClick={() => controller.move(-1)}>
        <Icon name="back" />
      </Button>
      <Button variant="ghost" aria-label="Next agent" title="Next agent" onClick={() => controller.move(1)}>
        <Icon name="arrow" />
      </Button>
    </div>}
    {menu}
  </div>;
  const prompt = terminal?.prompt;
  const resolved = resolution?.kind;
  const positive = resolved === "working" || resolved === "answered";
  const chip = currentRole === undefined ? undefined : describeRoleChip(currentRole, currentRole.role, changes);
  const label = resolved === "working" ? "Working" : resolved === "answered" ? "Answered"
    : resolved === "question_closed" ? "Closed" : resolved === "terminal_changed" ? "Terminal unavailable"
    : chip?.statusLabel ?? "Needs your answer";
  const pendingPrompt = resolved === undefined ? prompt : undefined;
  const when = pendingPrompt?.since ?? question?.asked_at;
  const clientName = currentRole?.launched?.client ?? currentRole?.attached_client;
  const client = clientName === undefined ? undefined : CLIENT_NAMES[clientName];
  const resolutionTitle = resolved === undefined ? undefined : {
    working: `${name} is working again`,
    answered: `Sent to ${name}`,
    question_closed: "This question is no longer open",
    terminal_changed: "This terminal prompt is no longer available",
    terminal_quiet: `${name} no longer needs input`,
    terminal_ended: `${name} · ${label}`,
  }[resolved];

  function nameFor(candidate: ResponseItem): string {
    const who = candidate.kind === "terminal" ? candidate.role : candidate.question;
    return formatSenderName(who.role, who.service_key, serviceTitles, singleServiceKey);
  }

  function openPostInChannel(messageID: string) {
    controller.close("channel");
    agents.focusChannelMessage(messageID);
  }

  async function responseTicket(item: Extract<ResponseItem, { kind: "terminal" }>, signal: AbortSignal) {
    const ticket = await agents.createTerminalTicket(item.role, signal);
    if (!ticket.ok || item.prompt.terminal === "attached") return ticket;
    const addresses = item.role.managed_terminal_ids;
    if (addresses.length === 1 && addresses[0] === ticket.terminalID) return ticket;
    if (!signal.aborted) void refresh();
    return { ok: false, message: "The terminal changed while Respond was opening." } as const;
  }

  const metadata = <>
    <div className="response-prompt-line">
      <Badge variant={positive ? "success" : resolved === undefined ? "warning" :
        chip?.tone === "error" ? "destructive" : "default"}>{label}</Badge>
      {pendingPrompt?.title === undefined ? null : <strong>{pendingPrompt.title}</strong>}
      {client === undefined && when === undefined ? null : <span className="response-prompt-meta">
        {client}
        {client !== undefined && when !== undefined ? <span aria-hidden="true"> · </span> : null}
        {when === undefined ? null : <time dateTime={when}>
          {terminal === undefined ? "" : "Waiting since "}{formatShortDateTime(when)}
        </time>}
      </span>}
    </div>
    {pendingPrompt?.message === undefined ? null : <p className="response-prompt-text">{pendingPrompt.message}</p>}
  </>;

  return <DetailPane title={name} returnTo="your page" place="side" focusHeadingOnOpen={false}
    headerActions={header} headerMeta={metadata}
    onClose={() => controller.close()} onRestoreFocus={controller.restoreFocus}>
    <div className="response-pane" ref={surface} data-response-pane="" data-response-kind={item.kind}>
      {resolutionTitle === undefined ? null : <div className="response-confirmation"
        data-response-confirmed={positive || undefined} data-response-advancing={advancing || undefined}
        ref={confirmationPanel} tabIndex={-1}>
        <p role="status">
          <strong>{resolutionTitle}</strong>
          <span>{following === undefined ? advancing ? "No agent is waiting. Returning to your page…" : "No agent is waiting"
            : advancing ? `Moving to ${nameFor(following)} next…` : `${nameFor(following)} is waiting`}</span>
        </p>
        <div className="response-confirmation-actions">
          {resolution?.kind === "answered" ? <LinkButton variant="text" onFocus={controller.stay}
            onClick={() => openPostInChannel(resolution.messageID)}>View reply in Project channel</LinkButton> : null}
          {advancing ? <Button variant="secondary" onClick={controller.stay}>Stay</Button> : null}
          <Button variant="secondary" onClick={() => following === undefined ? controller.close() : controller.move(1)}>
            {following === undefined ? "Done" : `Next: ${nameFor(following)}`}
          </Button>
        </div>
      </div>}
      {terminal === undefined || !available ? null : <>
        <TerminalPane key={turn} role={terminal.role.role} roleState={currentRole} working={resolved === "working"}
          changes={changes} autoFocus restartSeq={0} disabled={disabled} restarting={false} showPaneLabel={false} labelledByTab={false}
          responseInput={{
            armed, readOnly: resolved === "terminal_ended",
            onKeyDown: () => { if (controller.current()?.turn === turn) controller.stay(); },
            allow: () => controller.allowInput(turn),
          }}
          onConsumeAutoFocus={() => {}}
          onCreateTicket={(_, signal) => responseTicket(terminal, signal)}
          onFocusEscape={focusPaneClose} />
        {armed || prompt?.terminal === "attached" ? null : <p className="response-ready" role="status">Ready in a moment…</p>}
        {prompt?.terminal === "attached" ? null : <span className="terminal-escape-hint" aria-hidden="true">
          <kbd>Ctrl</kbd><kbd>Shift</kbd><kbd>Esc</kbd> leaves the terminal
        </span>}
      </>}
      {question === undefined ? null : <QuestionResponse key={turn} question={question} name={name} available={available && resolved === undefined}
        answered={resolved === "answered"} workspace={workspace} agents={agents} disabled={disabled} draftKey={draftKey(question)}
        onRead={() => openPostInChannel(teamMessageRefID(question.message))}
        onConfirmed={(messageID) => controller.answerConfirmed(turn, question.question_id, messageID)}
        onDismissed={() => { if (controller.current()?.turn === turn) controller.close(); }} />}
    </div>
  </DetailPane>;
}

function boundWidth(pixels: number): number {
  return Math.round(Math.max(minimumWidth, Math.min(maximumWidth, pixels)));
}

function QuestionResponse({ question, name, available, answered, workspace, agents, disabled, draftKey, onRead, onConfirmed, onDismissed }: {
  question: PersonQuestionRequest;
  name: string;
  available: boolean;
  answered: boolean;
  workspace: WorkspaceOverview;
  agents: AgentsController;
  disabled: boolean;
  draftKey: string;
  onRead: () => void;
  onConfirmed: (messageID: string) => void;
  onDismissed: () => void;
}) {
  const draft = agents.state.agentMessageDrafts.get(draftKey);
  const dismissal = agents.state.questionDismissals.get(question.question_id);
  const posted = agents.mergedMessages(workspace.team).find((message) => teamMessageRefMatches(message, question.message));
  const files = posted === undefined ? [] : channelMessageContent(posted.text).files;
  return <div className="response-question">
    <div className="response-question-reading">
      {answered ? null : <div className="response-question-actions">
        <LinkButton variant="text" onClick={onRead}>Project channel <Icon name="arrow" /></LinkButton>
        {available ? <Button variant="ghost" disabled={disabled || draft?.sending} busy={dismissal?.state === "pending"}
          busyLabel="Dismissing…" onClick={async () => { if (await agents.dismissQuestion(question.question_id)) onDismissed(); }}>
          Dismiss
        </Button> : null}
      </div>}
      {dismissal?.state === "failed" ? <p className="workspace-error" role="alert">{dismissal.message}</p> : null}
      <div className="response-question-context">
        <div className="channel-body">{renderMessageMarkdown(question.question)}</div>
        {question.context === "" ? null : <div className="channel-body">{renderMessageMarkdown(question.context)}</div>}
        {files.length === 0 ? null : <ul className="channel-attachments" aria-label="Attached files">
          {files.map((file, index) => <li key={index}><LinkButton variant="text" onClick={onRead}>{file.name} · {file.size}</LinkButton></li>)}
        </ul>}
      </div>
    </div>
    {draft === undefined || answered ? null : <ActivityMessageComposer name={name} agents={agents} draftKey={draftKey}
      draft={draft} readOnly={!available}
      disabled={disabled || dismissal?.state === "pending" || workspace.team.chorus_status === "unavailable"}
      maxLength={3500} response send={async () => {
        const messageID = await agents.sendPersonReply(question);
        if (messageID !== undefined) onConfirmed(messageID);
      }} />}
  </div>;
}
