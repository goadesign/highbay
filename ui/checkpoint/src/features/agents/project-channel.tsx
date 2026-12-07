// The channel keeps the reader’s place and shows terminal access beside its agents.
import React, { useId, useLayoutEffect, useRef, useState } from "react";
import { Button, FileInput, Textarea } from "../../ui";
import { attachmentError } from "../../domain/attachments";
import { ROLE_TITLES, SENDER_TITLES } from "../../domain/roles";
import type { TeamConversation, TeamRoleState, TeamSnapshot } from "../../types";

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
        <Textarea value={words} onChange={(event) => onWords(event.currentTarget.value)}
          aria-label={recipient === "guide" ? "Message the Architect" : "Message the agents"}
          placeholder={recipient === "guide" ? "Message the Architect…" : "Message the agents…"}
          maxLength={3500} rows={2} readOnly={busy} />
        <div className="workspace-channel-compose-actions">
          <FileInput ref={picker} hidden multiple onChange={(event) => {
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
