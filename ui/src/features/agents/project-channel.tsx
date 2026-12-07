// The channel keeps the reader’s place and shows terminal access beside its agents.
import React, { useLayoutEffect, useRef, useState } from "react";
import { Button, FileInput, LinkButton, Textarea, renderMessageMarkdown } from "../../ui";
import { attachmentError } from "../../domain/attachments";
import { channelMessageContent } from "../../domain/conversation";
import { ROLE_TITLES, SENDER_TITLES } from "../../domain/roles";
import type { TeamConversation, TeamMessage, TeamRoleState, TeamSnapshot } from "../../types";

interface ProjectChannelProps {
  conversation: TeamConversation | null;
  team: TeamSnapshot | null;
  words: string;
  files: File[];
  recipient: "team" | "guide";
  busy: boolean;
  disabled: boolean;
  message: string | null;
  readError: string | null;
  replyTo: number | undefined;
  onReply: (seq: number | undefined) => void;
  onRefresh: () => void;
  onTerminal: (role: TeamRoleState) => void;
  onWords: (words: string) => void;
  onFiles: (files: File[]) => void;
  onSend: () => void;
}

// ProjectChannel keeps channel context attached to messages and exposes a terminal
// from the agent it belongs to.
export function ProjectChannel({
  conversation, team, words, files, recipient, busy, disabled, message, readError, replyTo, onReply,
  onRefresh, onTerminal, onWords, onFiles, onSend,
}: ProjectChannelProps) {
  const allMessages = conversation?.messages.filter((message) => message.sender_role !== "service") ?? [];
  const [firstVisibleID, setFirstVisibleID] = useState<string | null>(null);
  const [seenID, setSeenID] = useState<string | undefined>();
  const [fileError, setFileError] = useState<string | null>(null);
  const picker = useRef<HTMLInputElement>(null);
  const composer = useRef<HTMLTextAreaElement>(null);
  const scroller = useRef<HTMLDivElement>(null);
  const following = useRef(true);
  const earlierHeight = useRef<number | null>(null);
  const start = firstVisibleID === null ? Math.max(0, allMessages.length - 20) :
    Math.max(0, allMessages.findIndex((message) => message.id === firstVisibleID));
  const latest = allMessages.at(-1)?.id;
  const unseen = seenID === undefined ? 0 : allMessages.slice(allMessages.findIndex((message) => message.id === seenID) + 1).length;
  const reply = allMessages.find((item) => item.target === conversation?.channel && item.seq === replyTo);
  const messagesByID = new Map(allMessages.map((item) => [item.id, item]));
  const roleBySender = new Map(team?.roles.map((role) => [role.handle, role]));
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

  function showReplyTarget(target: TeamMessage) {
    const index = allMessages.findIndex((item) => item.id === target.id);
    following.current = false;
    if (index < start) setFirstVisibleID(target.id);
    window.requestAnimationFrame(() => {
      document.getElementById("channel-message-" + target.id)?.scrollIntoView({ block: "nearest" });
    });
  }

  return (
    <div className="workspace-channel">
      <div className="channel-intro">
        <p>Where your agents coordinate</p>
        {team === null || team.roles.every((role) => !role.has_terminal) ? null : (
          <ul className="workspace-channel-agents" aria-label="Agent terminals">
            {team.roles.filter((role) => role.has_terminal).map((role) => (
              <li key={role.handle}>
                <Button variant="ghost" onClick={() => onTerminal(role)}
                  title={`Open ${ROLE_TITLES[role.role]} terminal`}>
                  {ROLE_TITLES[role.role]}{role.service_key === undefined ? null : " · " + role.service_key}
                </Button>
              </li>
            ))}
          </ul>
        )}
      </div>
      {readError === null ? null : (
        <div className="channel-offline" role="status">
          {readError} <Button variant="ghost" onClick={onRefresh}>Retry</Button>
        </div>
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
          {allMessages.slice(start).map((message) => {
            const agent = roleBySender.get(message.sender);
            const sender = SENDER_TITLES[message.sender_role] +
              (agent?.service_key === undefined ? "" : " · " + agent.service_key);
            const parent = messagesByID.get(message.target + ":" + message.reply_to);
            const content = channelMessageContent(message.text);
            return (
              <li key={message.id} id={"channel-message-" + message.id}>
                <div className="channel-message-header">
                  {agent?.has_terminal ? <LinkButton variant="text" title={`Open ${sender} terminal`}
                    onClick={() => onTerminal(agent)}>{sender}</LinkButton> : <strong>{sender}</strong>}
                  {message.sent_at_ms > 0 ? <time dateTime={new Date(message.sent_at_ms).toISOString()}>
                    {new Date(message.sent_at_ms).toLocaleTimeString([], { hour: "numeric", minute: "2-digit" })}
                  </time> : null}
                  {message.target === conversation?.channel ? (
                    <Button variant="ghost" disabled={busy} onClick={() => {
                      onReply(message.seq);
                      composer.current?.focus();
                    }} aria-label={`Reply to ${sender}`}>Reply</Button>
                  ) : null}
                </div>
                {message.reply_to === undefined ? null : parent === undefined ? (
                  <p className="channel-quote">Reply to an earlier message</p>
                ) : (
                  <div className="channel-quote"><LinkButton variant="text" onClick={() => showReplyTarget(parent)}>
                    {SENDER_TITLES[parent.sender_role]} · {channelMessageContent(parent.text).prose || "Attachment"}
                  </LinkButton></div>
                )}
                {content.prose === "" ? null : renderMessageMarkdown(content.prose)}
                {content.files.length === 0 ? null : (
                  <ul className="channel-attachments" aria-label="Attached files">
                    {content.files.map((file, index) => (
                      <li key={index} title={file.mediaType}>{file.name} · {file.size}</li>
                    ))}
                  </ul>
                )}
              </li>
            );
          })}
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
        {replyTo === undefined ? null : (
          <div className="channel-quote">
            Replying to {reply === undefined ? "an earlier message" : SENDER_TITLES[reply.sender_role]}
            <Button variant="ghost" onClick={() => onReply(undefined)} disabled={busy}>Cancel reply</Button>
          </div>
        )}
        <Textarea ref={composer} value={words} onChange={(event) => onWords(event.currentTarget.value)}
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
    </div>
  );
}
