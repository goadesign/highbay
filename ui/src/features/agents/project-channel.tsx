// The channel keeps the reader’s place and shows terminal access beside its agents.
import React, { useLayoutEffect, useRef, useState } from "react";
import { Button, FileInput, LinkButton, RoleAvatar, Textarea, renderMessageMarkdown } from "../../ui";
import { attachmentError } from "../../domain/attachments";
import { channelMessageContent, rewriteTeamMentions } from "../../domain/conversation";
import { ROLE_TITLES, SENDER_TITLES, formatRelativeTime, formatSenderName } from "../../domain/roles";
import type { TeamConversation, TeamMessage, TeamRoleState, TeamSnapshot } from "../../types";

interface ProjectChannelProps {
  conversation: TeamConversation | null;
  team: TeamSnapshot | null;
  serviceTitles?: ReadonlyMap<string, string>;
  singleServiceKey?: string;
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
  conversation, team, serviceTitles, singleServiceKey, words, files, recipient, busy, disabled,
  message, readError, replyTo, onReply, onRefresh, onTerminal, onWords, onFiles, onSend,
}: ProjectChannelProps) {
  const roles = team?.roles ?? [];
  const allMessages = conversation?.messages.filter((item) => item.sender_role !== "service") ?? [];
  const [firstVisibleID, setFirstVisibleID] = useState<string | null>(null);
  const [seenID, setSeenID] = useState<string | undefined>();
  const [fileError, setFileError] = useState<string | null>(null);
  const picker = useRef<HTMLInputElement>(null);
  const composer = useRef<HTMLTextAreaElement>(null);
  const scroller = useRef<HTMLDivElement>(null);
  const following = useRef(true);
  const earlierHeight = useRef<number | null>(null);
  const start = firstVisibleID === null ? Math.max(0, allMessages.length - 20) :
    Math.max(0, allMessages.findIndex((item) => item.id === firstVisibleID));
  const latest = allMessages.at(-1)?.id;
  const unseen = seenID === undefined ? 0 : allMessages.slice(allMessages.findIndex((item) => item.id === seenID) + 1).length;
  const reply = allMessages.find((item) => item.target === conversation?.channel && item.seq === replyTo);
  const messagesByID = new Map(allMessages.map((item) => [item.id, item]));
  const roleBySender = new Map(roles.map((role) => [role.handle, role]));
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
        <p className="channel-subtitle">Where your agents coordinate</p>
        {team === null || roles.every((role) => !role.has_terminal) ? null : (
          <ul className="workspace-channel-agents" aria-label="Agent terminals">
            {roles.filter((role) => role.has_terminal).map((role) => {
              const title = formatSenderName(role.role, role.service_key, serviceTitles, singleServiceKey);
              return (
                <li key={role.handle}>
                  <Button variant="ghost" onClick={() => onTerminal(role)}
                    title={`Open ${ROLE_TITLES[role.role]} terminal`}>
                    <RoleAvatar role={role.role} />
                    {title}
                  </Button>
                </li>
              );
            })}
          </ul>
        )}
        {unseen > 0 ? (
          <div className="channel-jump">
            <Button variant="secondary" onClick={() => {
              const pane = scroller.current;
              if (pane !== null) pane.scrollTop = pane.scrollHeight;
              following.current = true;
              setSeenID(latest);
              setFirstVisibleID(null);
            }}>
              {unseen} new {unseen === 1 ? "message" : "messages"}
            </Button>
          </div>
        ) : null}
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
        {start > 0 ? <div className="channel-earlier"><Button variant="ghost" onClick={showEarlier}>Show earlier messages</Button></div> : null}
        <ol className="workspace-messages">
          {allMessages.slice(start).map((entry) => {
            const agent = roleBySender.get(entry.sender);
            const sender = formatSenderName(entry.sender_role, agent?.service_key, serviceTitles, singleServiceKey);
            const parent = messagesByID.get(entry.target + ":" + entry.reply_to);
            const content = channelMessageContent(entry.text);
            const prose = rewriteTeamMentions(content.prose, entry.mentions, serviceTitles, singleServiceKey);
            return (
              <li key={entry.id} id={"channel-message-" + entry.id} className="channel-line"
                data-you={entry.sender_role === "you" || undefined}>
                <RoleAvatar role={entry.sender_role} />
                <div className="channel-from">
                  {agent?.has_terminal ? <LinkButton variant="quiet" title={`Open ${sender} terminal`}
                    onClick={() => onTerminal(agent)}>{sender}</LinkButton> : <strong>{sender}</strong>}
                </div>
                <div className="channel-body">
                  {entry.reply_to === undefined ? null : parent === undefined ? (
                    <p className="channel-quote">Reply to an earlier message</p>
                  ) : (
                    <div className="channel-quote"><LinkButton variant="text" onClick={() => showReplyTarget(parent)}>
                      {SENDER_TITLES[parent.sender_role]} · {rewriteTeamMentions(channelMessageContent(parent.text).prose, parent.mentions, serviceTitles, singleServiceKey) || "Attachment"}
                    </LinkButton></div>
                  )}
                  {prose === "" ? null : renderMessageMarkdown(prose)}
                  {content.files.length === 0 ? null : (
                    <ul className="channel-attachments" aria-label="Attached files">
                      {content.files.map((file, index) => (
                        <li key={index} title={file.mediaType}>{file.name} · {file.size}</li>
                      ))}
                    </ul>
                  )}
                </div>
                <div className="channel-meta">
                  {entry.sent_at_ms > 0 ? <time dateTime={new Date(entry.sent_at_ms).toISOString()}>
                    {formatRelativeTime(entry.sent_at_ms)}
                  </time> : null}
                  {entry.target === conversation?.channel ? (
                    <span className="channel-reply-action">
                      <Button variant="ghost" disabled={busy} onClick={() => {
                        onReply(entry.seq);
                        composer.current?.focus();
                      }} aria-label={`Reply to ${sender}`}>Reply</Button>
                    </span>
                  ) : null}
                </div>
              </li>
            );
          })}
        </ol>
      </div>
      <form className="workspace-channel-compose" onSubmit={(event) => { event.preventDefault(); onSend(); }}>
        {replyTo === undefined ? null : (
          <div className="channel-reply-draft">
            <span>Replying to {reply === undefined ? "an earlier message" : SENDER_TITLES[reply.sender_role]}</span>
            <Button variant="ghost" onClick={() => onReply(undefined)} disabled={busy}>Cancel reply</Button>
          </div>
        )}
        <div className="channel-compose-bar">
          <span className="channel-recipient-pill">{recipient === "guide" ? "Architect" : "Project channel"}</span>
          <Textarea ref={composer} value={words} onChange={(event) => onWords(event.currentTarget.value)}
            aria-label={recipient === "guide" ? "Message the Architect" : "Message the agents"}
            placeholder={recipient === "guide" ? "Message the Architect…" : "Write to the project channel…"}
            maxLength={3500} rows={1} readOnly={busy} />
          <div className="workspace-channel-compose-actions">
            <FileInput ref={picker} hidden multiple onChange={(event) => {
              const added = Array.from(event.currentTarget.files ?? []);
              const problem = attachmentError(files, added);
              setFileError(problem);
              if (problem === null) onFiles([...files, ...added]);
              event.currentTarget.value = "";
            }} />
            <Button type="button" variant="ghost" disabled={busy} onClick={() => picker.current?.click()}>Attach files</Button>
            <Button type="submit" variant="primary" disabled={busy || disabled || (words.trim() === "" && files.length === 0)}>
              {busy ? "Sending…" : "Send"}
            </Button>
          </div>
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
