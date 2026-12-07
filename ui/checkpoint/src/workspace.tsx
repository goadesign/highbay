// The project workspace presents saved briefs and the statuses Highbay has observed.
import React, { useId, useLayoutEffect, useRef, useState } from "react";
import * as DropdownMenu from "@radix-ui/react-dropdown-menu";
import { attachmentError, formatBytes } from "./brief-composer";
import { Badge, Button } from "./components/shadcn";
import { Icon } from "./components/icon";
import { ROLE_TITLES, SENDER_TITLES } from "./components/role-labels";
import type {
  ChangeCardResult, SubmittedBrief, TeamConversation, TeamRoleState, TeamSnapshot,
  WorkspaceChange, WorkspaceOverview, WorkspaceWaitingItem,
} from "./types";

// WorkspaceAddress is what an ordinary link or a history entry opens.
export type WorkspaceAddress = { kind: "project" | "needs-you" } | { kind: "change"; id: string };

export interface WorkspaceBarProps {
  project: string;
  subject?: string;
  reviewCount: number;
  statusUnknown: boolean;
  disconnected: boolean;
  address: WorkspaceAddress;
  stage?: "Brief" | "Proposal" | "Build" | "Verdict";
  building: boolean;
  showAgents: boolean;
  agentsOpen: boolean;
  onAgents: () => void;
  onNavigate: (address: WorkspaceAddress) => void;
  onNewChange: () => void;
  onSupport: () => void;
  onReference: () => void;
}

const designStages = ["Outcomes", "Flows", "Backward check", "System boundary", "Architecture"];

// WorkspaceReference explains the design stages and when the team needs the user.
export function WorkspaceReference() {
  return (
    <div className="workspace-reference">
      <section>
        <h2>Mapping what happens (Event Storming)</h2>
        <p>You are the domain expert (SME). You set the goals and rules. The agents work through
          <strong> Outcomes</strong>, <strong>Flows</strong>, <strong>Backward check</strong>,
          <strong> System boundary</strong>, and <strong>Architecture</strong> before offering a proposal.</p>
        <dl>
          <div><dt>Outcome</dt><dd>A goal from your brief. Every complete path through a flow leads to one.</dd></div>
          <div><dt>Flow</dt><dd>Past-tense events from trigger to outcome, with named branches when conditions differ.</dd></div>
          <div><dt>Walk the design</dt><dd>Rehearse each flow and its cases beside the diagram before agreeing.</dd></div>
          <div><dt>Backward check</dt><dd>Trace each condition an outcome requires to the step that covers it.</dd></div>
          <div><dt>System boundary</dt><dd>Decide what this project handles and what other systems provide.</dd></div>
          <div><dt>Example</dt><dd>Concrete inputs and expected results that the Tester can use to check the build.</dd></div>
        </dl>
      </section>
      <section>
        <h2>Keeping boundaries clean (Domain-Driven Design)</h2>
        <p>Architecture uses C4 diagrams to show the project as one system and the services within it.</p>
        <dl>
          <div><dt>Data ownership</dt><dd>Each service owns its stored data. Other services use its API or event stream.</dd></div>
          <div><dt>Same words everywhere</dt><dd>Terms from the brief carry through to flows, APIs, code, and tests.</dd></div>
        </dl>
      </section>
      <section>
        <h2>When Highbay needs you</h2>
        <dl>
          <div><dt>Question</dt><dd>A choice about behavior, access, or cost. Agreement waits for your answer.</dd></div>
          <div><dt>Assumption</dt><dd>A reversible default that lets the design proceed. You can change it before agreeing.</dd></div>
          <div><dt>Issue</dt><dd>A bug or gap found in review or testing. Agents repair and recheck implementation issues. You decide changes to requirements.</dd></div>
        </dl>
      </section>
      <section>
        <h2>What each agent does</h2>
        <p>Open <strong>Agents</strong> to read Project channel, <code>@mention</code> an agent, or select an agent
          with a managed terminal to open it.</p>
        <dl>
          <div><dt>Architect</dt><dd>Drafts flows, architecture, and contracts from your brief.</dd></div>
          <div><dt>Skeptic</dt><dd>Reviews the proposal independently and reports findings to the Architect.</dd></div>
          <div><dt>Builders</dt><dd>Each implements one service using the agreed contracts.</dd></div>
          <div><dt>Tester</dt><dd>Writes tests independently of the Builders. Highbay runs verification.</dd></div>
        </dl>
      </section>
    </div>
  );
}

// workspaceURL builds a stable address for the subject shown in the browser.
export function workspaceURL(address: WorkspaceAddress): string {
  if (address.kind === "change") return "/views?" + new URLSearchParams({ change: address.id });
  return address.kind === "needs-you" ? "/views?view=needs-you" : "/views";
}

// addressFromURL selects the bookmarked view or the project landing page.
export function addressFromURL(search: string): WorkspaceAddress {
  const query = new URLSearchParams(search);
  const change = query.get("change");
  if (change !== null && change !== "") return { kind: "change", id: change };
  return { kind: query.get("view") === "needs-you" ? "needs-you" : "project" };
}

// WorkspaceBar keeps the project, current stage, review queue, and agent room reachable.
export function WorkspaceBar({
  project, subject, reviewCount, statusUnknown, disconnected, address, stage, building,
  showAgents, agentsOpen, onAgents, onNavigate, onNewChange, onSupport, onReference,
}: WorkspaceBarProps) {
  return (
    <header className="workspace-bar">
      <nav className="workspace-where" aria-label="Current location">
        <span className="workspace-mark" aria-hidden="true">H</span>
        <WorkspaceLink address={{ kind: "project" }} onNavigate={onNavigate}>{project}</WorkspaceLink>
        {address.kind === "needs-you" ? (
          <><span className="workspace-separator" aria-hidden="true">/</span><strong className="workspace-location">Needs you</strong></>
        ) : subject === undefined ? null : <span className="workspace-subject">{subject}</span>}
      </nav>
      {stage !== undefined ? (
        <ol className="workspace-journey" aria-label="Change stages">
          {["Brief", "Proposal", "Build", "Verdict"].map((step) => (
            <li key={step} aria-current={step === stage ? "step" : undefined}>{step}</li>
          ))}
        </ol>
      ) : null}
      <nav className="workspace-nav" aria-label="Workspace">
        {building ? <span className="workspace-run"><span />Building</span> : null}
        <WorkspaceLink address={{ kind: "needs-you" }} onNavigate={onNavigate}
          current={address.kind === "needs-you"}
          label={disconnected && reviewCount > 0 ? `Needs you, last known count ${reviewCount}`
            : statusUnknown ? "Needs you, count unavailable" : undefined}>
          Needs you
          {reviewCount > 0 || statusUnknown ? (
            <span className="workspace-count" data-dimmed={disconnected || statusUnknown}>
              {statusUnknown && (!disconnected || reviewCount === 0) ? "?" : reviewCount}
            </span>
          ) : null}
        </WorkspaceLink>
        {showAgents ? (
          <button className="workspace-link" type="button" aria-expanded={agentsOpen} onClick={onAgents}>
            Agents
          </button>
        ) : null}
        <button className="workspace-link workspace-help" type="button" aria-label="Reference"
          title="Reference" onClick={onReference}>?</button>
        <DropdownMenu.Root modal={false}>
          <DropdownMenu.Trigger asChild>
            <button className="workspace-link" type="button" aria-label="Project options">
              <Icon name="more" />
            </button>
          </DropdownMenu.Trigger>
          <DropdownMenu.Portal>
            <DropdownMenu.Content className="workspace-options-panel" sideOffset={5} align="end">
              <DropdownMenu.Item className="workspace-option" onSelect={onNewChange}>New change</DropdownMenu.Item>
              <DropdownMenu.Item className="workspace-option" onSelect={onSupport}>Support info</DropdownMenu.Item>
            </DropdownMenu.Content>
          </DropdownMenu.Portal>
        </DropdownMenu.Root>
      </nav>
    </header>
  );
}

interface ProjectHomeProps {
  workspace: WorkspaceOverview;
  composer: React.ReactNode;
  onNavigate: (address: WorkspaceAddress) => void;
  onRetry: () => void;
}

const changeStates: Record<WorkspaceChange["state"], string> = {
  brief_saved: "Brief saved · Waiting for the Architect",
  reading: "Being drafted",
  proposal: "Proposal ready",
  agreed: "Design agreed",
  queued: "Queued",
  building: "Building",
  verified: "Verification passed",
  merged: "Merged",
};

// ProjectHome shows bands only when they contain real work.
export function ProjectHome({ workspace, composer, onNavigate, onRetry }: ProjectHomeProps) {
  const bands = [
    { label: "Designing", rows: workspace.designing },
    { label: "In the build", rows: workspace.building },
    { label: "Merged", rows: workspace.merged },
  ].filter(({ rows }) => rows.length > 0);
  if (bands.length === 0 && workspace.unreadable.length === 0) {
    return <main className="workspace-main workspace-first">
      {workspace.initializing_phase === undefined ? null : <p role="status">{workspace.initializing_phase}</p>}
      {composer}
    </main>;
  }
  return (
    <main className="workspace-main workspace-project">
      <UnreadableChanges changes={workspace.unreadable} onNavigate={onNavigate} onRetry={onRetry} />
      {bands.map(({ label, rows }) => (
        <section key={label} aria-label={label}>
          <h2>{label}</h2>
          <ul className="workspace-rows">
            {rows.map((change) => (
              <ProjectChangeRow key={change.change_id} change={change} state={changeStates[change.state]}
                onNavigate={onNavigate} />
            ))}
          </ul>
        </section>
      ))}
      <section className="workspace-project-composer">{composer}</section>
    </main>
  );
}

function ProjectChangeRow({ change, state, onNavigate }: {
  change: Pick<WorkspaceChange, "change_id" | "summary">;
  state: string;
  onNavigate: (address: WorkspaceAddress) => void;
}) {
  return (
    <li>
      <WorkspaceLink address={{ kind: "change", id: change.change_id }} onNavigate={onNavigate}>
        <strong>{change.summary}</strong>
        <span>{state}</span>
      </WorkspaceLink>
    </li>
  );
}

interface BriefViewProps {
  brief: SubmittedBrief;
  proposal?: ChangeCardResult;
  team: TeamSnapshot | null;
  disabled: boolean;
  sending: boolean;
  message: string | null;
  onSend: () => void;
  onOpenTerminal: () => void;
  onOpenChannel: () => void;
}

// BriefView distinguishes durable acceptance from the Architect's first read.
export function BriefView({
  brief, proposal, team, disabled, sending, message, onSend, onOpenTerminal, onOpenChannel,
}: BriefViewProps) {
  const read = brief.architect_read_at !== undefined;
  const architect = team?.roles.find((role) => role.role === "guide");
  const offline = team?.chorus_status === "unavailable";
  const notRunning = architect === undefined || architect.state === "not_started" ||
    architect.state === "ended" || architect.state === "error" || architect.state === "unknown";
  const canWait = team !== null && !offline && !notRunning;
  const hasTerminal = architect?.has_terminal && architect.terminal_managed;
  return (
    <main className="workspace-main workspace-brief">
      <div className="workspace-intro">
        <h1>{proposal !== undefined
          ? proposal.status === "confirmed" && proposal.proposed_revision === undefined
            ? "Design agreed." : "Proposal ready."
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
            <span>Architect is reading the brief</span>
            {hasTerminal ? <Button variant="ghost" onClick={onOpenTerminal}>Open terminal</Button> : null}
          </div>
        ) : (
          <div className="brief-delivery">
            <p>{offline
              ? <>Project channel is offline. Run <code>highbay up</code> in your terminal, then send the brief to the Architect.</>
              : canWait ? "Waiting for the Architect to open your brief…" : "The Architect is not running."}</p>
            <Button variant={canWait ? "ghost" : "primary"} className={canWait ? undefined : "brief-wake"}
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
          Follow the design discussion in <button type="button" onClick={onOpenChannel}>Project channel</button>.
        </p>
      ) : null}
    </main>
  );
}

// NeedsYou renders the same saved requests the workspace bar counts.
export function NeedsYou({ workspace, disconnected, onNavigate, onOpenAgent, onOpenChannel, onRetry }: {
  workspace: WorkspaceOverview;
  disconnected: boolean;
  onNavigate: (address: WorkspaceAddress) => void;
  onOpenAgent: (role: TeamRoleState) => void;
  onOpenChannel: () => void;
  onRetry: () => void;
}) {
  const { waiting, unreadable, open_build: openBuild } = workspace;
  const count = waiting.length;
  const building = workspace.building.find((change) => change.change_id === openBuild?.change_id && change.state === "building");
  const reading = workspace.designing.filter((change) => change.state === "reading");
  const heading = count > 0
    ? count === 1 ? "One thing needs you." : `${smallCounts[count] ?? count} things need you.`
    : unreadable.length === 1 ? "One change could not be read."
      : unreadable.length > 1 ? `${unreadable.length} changes could not be read.`
        : disconnected ? "Last checked, nothing needed you." : "Nothing needs you.";
  return (
    <main className="workspace-main workspace-project">
      <h1>{heading}</h1>
      {count > 0 ? (
        <ul className="workspace-rows workspace-waiting">
          {waiting.map(({ request }) => request.type === "agent" ? (
            <li key={request.value.handle}>
              <button className="workspace-link" type="button" onClick={() => {
                const role = workspace.team.roles.find((item) => item.handle === request.value.handle);
                if (role === undefined) onOpenChannel();
                else onOpenAgent(role);
              }}>
                <Badge variant="warning">{request.value.kind === "auth" ? "Sign-in" :
                  request.value.kind === "permission" ? "Permission" : "Question"}</Badge>
                <strong>{ROLE_TITLES[request.value.role]}{request.value.service_key === undefined
                  ? null : " · " + request.value.service_key}</strong>
                <span className="workspace-request-detail">{request.value.summary}</span>
                <Icon name="chevron" />
              </button>
            </li>
          ) : (
            <li key={waitingKey(request)}>
              <WorkspaceLink address={{ kind: "change", id: request.value.change_id }} onNavigate={onNavigate}>
                <Badge variant={request.type === "question" ? "accent" : "success"}>
                  {request.type === "question" ? "Question" : request.type === "verdict" ? "Verdict" : "Proposal"}
                </Badge>
                <strong>{request.value.summary}</strong>
                <span className="workspace-request-detail">
                  {request.type === "question" ? request.value.prompt :
                    request.type === "verdict" ? "Verification passed" : "Awaiting review"}
                </span>
                <Icon name="chevron" />
              </WorkspaceLink>
            </li>
          ))}
        </ul>
      ) : null}
      <UnreadableChanges changes={unreadable} onNavigate={onNavigate} onRetry={onRetry} />
      {count === 0 && (building !== undefined || reading.length > 0) ? (
        <ul className="workspace-rows workspace-doing" aria-label="Work in progress">
          {building === undefined ? null : <ProjectChangeRow change={building}
            state={openBuild?.total_slices === undefined ? "Building" :
              `${openBuild.checked_slices} of ${openBuild.total_slices} services checked`}
            onNavigate={onNavigate} />}
          {reading.map((change) => (
            <ProjectChangeRow key={change.change_id} change={change} state="The Architect is drafting the proposal."
              onNavigate={onNavigate} />
          ))}
        </ul>
      ) : null}
    </main>
  );
}

const smallCounts = ["", "One", "Two", "Three", "Four", "Five", "Six", "Seven", "Eight", "Nine"];

// waitingKey distinguishes separate questions and results for the same change.
function waitingKey(request: Exclude<WorkspaceWaitingItem["request"], { type: "agent" }>) {
  return request.value.change_id + "/" + request.type +
    (request.type === "question" ? "/" + request.value.decision_key : "");
}

// UnreadableChanges keeps the affected changes accessible while the others stay usable.
function UnreadableChanges({ changes, onNavigate, onRetry }: {
  changes: WorkspaceOverview["unreadable"];
  onNavigate: (address: WorkspaceAddress) => void;
  onRetry: () => void;
}) {
  if (changes.length === 0) return null;
  return (
    <section aria-label="Unreadable changes">
      <ul className="workspace-rows">
        {changes.map((change, index) => change.change_id === undefined || change.summary === undefined
          ? <li className="workspace-unreadable" key={index}>An unreadable change may have requests for you.</li>
          : <ProjectChangeRow key={change.change_id}
              change={{ change_id: change.change_id, summary: change.summary }}
              state="Could not read this change" onNavigate={onNavigate} />)}
      </ul>
      <Button variant="ghost" onClick={onRetry}>Retry now</Button>
    </section>
  );
}

interface ProjectChannelProps {
  conversation: TeamConversation | null;
  team: TeamSnapshot | null;
  words: string;
  files: File[];
  recipient: "team" | "guide";
  busy: boolean;
  disabled: boolean;
  message: string | null;
  onTerminal: (role: TeamRoleState) => void;
  onWords: (words: string) => void;
  onFiles: (files: File[]) => void;
  onSend: () => void;
  onClose: () => void;
}

// ProjectChannel keeps channel context attached to messages and exposes a terminal
// from the agent it belongs to.
export function ProjectChannel({
  conversation, team, words, files, recipient, busy, disabled, message, onTerminal, onWords, onFiles, onSend, onClose,
}: ProjectChannelProps) {
  const allMessages = conversation?.messages.filter((message) => message.sender_role !== "service") ?? [];
  const [firstVisibleID, setFirstVisibleID] = useState<string | null>(null);
  const [seenID, setSeenID] = useState<string | undefined>();
  const [fileError, setFileError] = useState<string | null>(null);
  const picker = useRef<HTMLInputElement>(null);
  const scroller = useRef<HTMLDivElement>(null);
  const following = useRef(true);
  const earlierHeight = useRef<number | null>(null);
  const start = firstVisibleID === null ? Math.max(0, allMessages.length - 20) :
    Math.max(0, allMessages.findIndex((message) => message.id === firstVisibleID));
  const title = useId();
  const latest = allMessages.at(-1)?.id;
  const unseen = seenID === undefined ? 0 : allMessages.slice(allMessages.findIndex((message) => message.id === seenID) + 1).length;
  useLayoutEffect(() => {
    const pane = scroller.current;
    if (pane === null) return;
    if (earlierHeight.current !== null) {
      pane.scrollTop += pane.scrollHeight - earlierHeight.current;
      earlierHeight.current = null;
      return;
    }
    if (following.current) {
      pane.scrollTop = pane.scrollHeight;
      setSeenID(latest);
    }
  }, [latest, start]);

  function showEarlier() {
    following.current = false;
    earlierHeight.current = scroller.current?.scrollHeight ?? null;
    setFirstVisibleID(allMessages[Math.max(0, start - 20)].id);
  }

  return (
    <aside className="workspace-channel" aria-labelledby={title}>
      <header>
        <div>
          <h2 id={title}>Project channel</h2>
          <p>Where your agents coordinate</p>
        </div>
        <Button variant="ghost" onClick={onClose}>Close</Button>
      </header>
      {team === null || team.roles.every((role) => !role.has_terminal || !role.terminal_managed) ? null : (
        <ul className="workspace-channel-agents" aria-label="Agent terminals">
          {team.roles.filter((role) => role.has_terminal && role.terminal_managed).map((role) => (
            <li key={role.handle}>
              <Button variant="ghost" onClick={() => onTerminal(role)}
                title={`Open ${ROLE_TITLES[role.role]} terminal`}>
                {ROLE_TITLES[role.role]}{role.service_key === undefined ? null : " · " + role.service_key}
              </Button>
            </li>
          ))}
        </ul>
      )}
      <div className="workspace-transcript" ref={scroller} tabIndex={0} aria-label="Channel messages"
        onScroll={(event) => {
          const pane = event.currentTarget;
          following.current = pane.scrollHeight - pane.clientHeight - pane.scrollTop < 24;
          if (following.current) setSeenID(latest);
          else if (firstVisibleID === null) setFirstVisibleID(allMessages[start]?.id ?? null);
        }}>
        {start > 0 ? <Button variant="ghost" onClick={showEarlier}>Show earlier messages</Button> : null}
        <ol className="workspace-messages">
          {allMessages.slice(start).map((message) => (
            <li key={message.id}>
              <strong>{SENDER_TITLES[message.sender_role]}</strong>
              <p>{message.text}</p>
            </li>
          ))}
        </ol>
      </div>
      {unseen > 0 ? (
        <Button variant="secondary" onClick={() => {
          const pane = scroller.current;
          if (pane !== null) pane.scrollTop = pane.scrollHeight;
          following.current = true;
          setSeenID(latest);
          setFirstVisibleID(null);
        }}>
          {unseen} new {unseen === 1 ? "message" : "messages"}
        </Button>
      ) : null}
      <form className="workspace-channel-compose" onSubmit={(event) => { event.preventDefault(); onSend(); }}>
        <textarea value={words} onChange={(event) => onWords(event.currentTarget.value)}
          aria-label={recipient === "guide" ? "Message the Architect" : "Message the agents"}
          placeholder={recipient === "guide" ? "Message the Architect…" : "Message the agents…"}
          maxLength={3500} rows={2} readOnly={busy} />
        <div className="workspace-channel-compose-actions">
          <input type="file" ref={picker} hidden multiple onChange={(event) => {
            const added = Array.from(event.currentTarget.files ?? []);
            const problem = attachmentError(files, added);
            setFileError(problem);
            if (problem === null) onFiles([...files, ...added]);
            event.currentTarget.value = "";
          }} />
          <Button type="button" variant="ghost" disabled={busy} onClick={() => picker.current?.click()}>Attach files</Button>
          <Button type="submit" disabled={busy || disabled || (words.trim() === "" && files.length === 0)}>
            {busy ? "Sending…" : "Send"}
          </Button>
        </div>
        {files.length > 0 ? (
          <ul className="brief-files" aria-label="Attached files">
            {files.map((file, index) => (
              <li key={`${index}-${file.name}`}>
                <span>{file.name}</span>
                <Button type="button" variant="ghost" disabled={busy} aria-label={`Remove ${file.name}`}
                  onClick={() => onFiles(files.filter((_, current) => current !== index))}>Remove</Button>
              </li>
            ))}
          </ul>
        ) : null}
        {fileError !== null || message !== null ? <p role="alert" className="workspace-error">{fileError ?? message}</p> : null}
      </form>
    </aside>
  );
}

function WorkspaceLink({ address, current, label, children, onNavigate }: {
  address: WorkspaceAddress;
  current?: boolean;
  label?: string;
  children: React.ReactNode;
  onNavigate: (address: WorkspaceAddress) => void;
}) {
  return (
    <a className="workspace-link" href={workspaceURL(address)} aria-current={current ? "page" : undefined} aria-label={label}
      onClick={(event) => {
        if (event.button !== 0 || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
        event.preventDefault();
        onNavigate(address);
      }}>
      {children}
    </a>
  );
}
