import React, { useContext, useEffect, useId, useRef, useState } from "react";
import { attachmentError } from "./domain/attachments";
import { teamMessageRefID } from "./domain/conversation";
import type { AgentMessageDraft } from "./features/agents/message-draft";
import { Button, FileInput, Icon, LinkButton, MessageReplyUnconfirmed, ProjectChannelAudience, Textarea, WorkspaceReloadContext } from "./ui";
import type { AgentsController } from "./workspace-agents-controller";

// ActivityMessageComposer keeps a reply connected to the message it opened on.
export function ActivityMessageComposer({ name, draftKey, agents, showParentLink, draft, disabled, maxLength, focusOnOpen = true, onReplySubmit, send, response = false }: {
  name: string;
  draftKey: string;
  agents: AgentsController;
  showParentLink?: boolean;
  draft: AgentMessageDraft;
  disabled: boolean;
  maxLength: number;
  focusOnOpen?: boolean;
  onReplySubmit?: (form: HTMLFormElement) => void;
  send: () => Promise<unknown>;
  response?: boolean;
}) {
  const audienceID = useId();
  const field = useRef<HTMLTextAreaElement>(null);
  const form = useRef<HTMLFormElement>(null);
  const picker = useRef<HTMLInputElement>(null);
  const [fileError, setFileError] = useState<string | null>(null);
  const files = draft.files ?? [];
  const shortcut = typeof navigator !== "undefined" && /Mac|iPhone|iPad/.test(navigator.platform) ? "⌘" : "Ctrl";
  // A page from an earlier build keeps the reply and sends nothing until Reload.
  const requiresReload = useContext(WorkspaceReloadContext) !== undefined;
  const canSend = !disabled && !requiresReload && !draft.sending && !draft.readingFiles && !draft.missingFiles && draft.words.trim() !== "";
  const parent = draft.parent;
  useEffect(() => { if (focusOnOpen) field.current?.focus(); }, [focusOnOpen]);

  function afterClose() {
    const scope = form.current?.closest(".activity-panel-question, [data-activity-role]");
    const selection = scope?.closest(".activity-panel-selected");
    return () => window.requestAnimationFrame(() => {
      const action = scope?.isConnected ? scope.querySelector<HTMLElement>("[data-activity-compose]")
        : selection?.querySelector<HTMLElement>("[data-activity-role]");
      if (document.activeElement === document.body && action?.isConnected && !action.closest("[hidden]")) {
        action.focus({ preventScroll: true });
      }
    });
  }

  async function submit() {
    if (!canSend) return;
    const restoreFocus = onReplySubmit === undefined && !response ? afterClose() : undefined;
    if (form.current !== null) onReplySubmit?.(form.current);
    await send();
    if (!agents.state.agentMessageDrafts.has(draftKey)) restoreFocus?.();
  }

  return (
    <form className="activity-panel-composer" ref={form} onSubmit={(event) => { event.preventDefault(); void submit(); }}>
      {response ? null : (
        <ProjectChannelAudience id={audienceID} notify={`${name} and anyone you @mention`} />
      )}
      {!showParentLink || parent === undefined ? null : (
        <LinkButton variant="text" onClick={() => agents.focusChannelMessage(teamMessageRefID(parent))}>
          Earlier message you’re replying to
        </LinkButton>
      )}
      <div className="activity-panel-reply-row">
        <Textarea ref={field} value={draft.words} aria-label={`${parent === undefined ? "Message" : "Reply to"} ${name}`}
          aria-describedby={audienceID}
          placeholder={response ? `Write your reply to ${name}…` : parent === undefined ? "Write a message" : "Write a reply"}
          rows={2} maxLength={maxLength}
          readOnly={draft.sending} onChange={(event) => agents.setAgentMessageWords(draftKey, event.currentTarget.value)}
          onKeyDown={(event) => {
            if (event.nativeEvent.isComposing || event.key !== "Enter" || !(event.metaKey || event.ctrlKey)) return;
            event.preventDefault();
            if (!draft.unconfirmed) void submit();
          }} />
        {response && files.length > 0 ? (
          <ul className="brief-files" aria-label="Attached files">
            {files.map((file, index) => <li key={`${index}-${file.name}`}>
              <span>{file.name}</span>
              <Button type="button" variant="ghost" aria-label={`Remove ${file.name}`} disabled={draft.sending}
                onClick={() => { setFileError(null); agents.setAgentMessageFiles(draftKey, files.filter((_, current) => current !== index)); }}>
                Remove
              </Button>
            </li>)}
          </ul>
        ) : null}
        {response ? <>
          <FileInput ref={picker} multiple hidden onChange={(event) => {
            const added = Array.from(event.currentTarget.files ?? []);
            const error = attachmentError(files, added);
            setFileError(error);
            if (error === null) agents.setAgentMessageFiles(draftKey, [...files, ...added]);
            event.currentTarget.value = "";
          }} />
          <Button type="button" variant="secondary" disabled={disabled || draft.sending || draft.readingFiles} onClick={() => picker.current?.click()}>
            <Icon name="paperclip" /> Attach
          </Button>
          <p id={audienceID} className="response-audience">Posts to Project channel</p>
        </> : (
          <Button variant="secondary" disabled={draft.sending} onClick={() => {
            const restoreFocus = afterClose();
            agents.closeAgentMessage();
            restoreFocus();
          }}>Cancel</Button>
        )}
        <Button type="submit" variant={draft.unconfirmed ? "secondary" : "primary"} disabled={!canSend}>
          {draft.sending ? "Sending…" : draft.unconfirmed ? "Send again" : "Send"}
          {response && !draft.sending && !draft.unconfirmed ? <span className="channel-send-hint" aria-hidden="true"><kbd>{shortcut}</kbd><kbd>↵</kbd></span> : null}
        </Button>
      </div>
      {draft.readingFiles ? <p role="status">Opening saved files…</p> : null}
      {draft.missingFiles ? <div className="workspace-error" role="alert">
        <p>The saved files couldn’t be opened. Attach them again or send the reply without them.</p>
        <Button type="button" variant="secondary" onClick={() => void agents.setAgentMessageFiles(draftKey, [])}>Remove saved files</Button>
      </div> : null}
      {fileError === null ? null : <p className="workspace-error" role="alert">{fileError}</p>}
      {draft.unconfirmed && !draft.sending ? <MessageReplyUnconfirmed action="open-channel" onAction={agents.openChannelFrom} /> : null}
      {draft.error === undefined ? null : <p className="workspace-error" role="alert">{draft.error}</p>}
    </form>
  );
}
