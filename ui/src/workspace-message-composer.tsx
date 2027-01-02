import React, { useContext, useEffect, useId, useRef, useState } from "react";
import { attachmentError } from "./domain/attachments";
import { teamMessageRefID, teamMessageRefKey } from "./domain/conversation";
import type { AgentMessageDraft } from "./features/agents/message-draft";
import {
  Button, DiscardButton, DiscardedNotice, FileInput, Icon, LinkButton, MessageReplyUnconfirmed, ProjectChannelAudience,
  Textarea, useDiscardUndo, WorkspaceReloadContext,
} from "./ui";
import type { AgentsController } from "./workspace-agents-controller";

// ActivityMessageComposer keeps a reply connected to the message it opened on.
export function ActivityMessageComposer({ name, draftKey, agents, showParentLink, draft, disabled, maxLength,
  focusOnOpen = true, readOnly = false, onReplySubmit, send, response = false }: {
  name: string;
  draftKey: string;
  agents: AgentsController;
  showParentLink?: boolean;
  draft: AgentMessageDraft;
  disabled: boolean;
  maxLength: number;
  focusOnOpen?: boolean;
  readOnly?: boolean;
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
  const fieldReadOnly = readOnly || draft.sending;
  const canSend = !disabled && !fieldReadOnly && !requiresReload && draft.words.trim() !== "";
  const parent = draft.parent;
  const undo = useDiscardUndo(JSON.stringify([draft.storageKey, parent && teamMessageRefKey(parent)]));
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
          placeholder={fieldReadOnly ? undefined : response ? `Write your reply to ${name}…`
            : parent === undefined ? "Write a message" : "Write a reply"}
          rows={2} maxLength={maxLength}
          readOnly={fieldReadOnly} onChange={(event) => {
            if (undo.slot !== undefined) undo.withdraw();
            agents.setAgentMessageWords(draftKey, event.currentTarget.value);
          }}
          onKeyDown={(event) => {
            if (event.nativeEvent.isComposing || event.key !== "Enter" || !(event.metaKey || event.ctrlKey)) return;
            event.preventDefault();
            if (event.repeat || event.shiftKey || event.altKey || event.metaKey && event.ctrlKey) return;
            if (!draft.unconfirmed) void submit();
          }} />
        {response && files.length > 0 ? (
          <ul className="brief-files" aria-label="Attached files">
            {files.map((file, index) => <li key={`${index}-${file.name}`}>
              <span>{file.name}</span>
              <Button type="button" variant="ghost" aria-label={`Remove ${file.name}`} disabled={fieldReadOnly}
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
          <Button type="button" variant="secondary" disabled={disabled || fieldReadOnly} onClick={() => picker.current?.click()}>
            <Icon name="paperclip" /> Attach
          </Button>
          <p id={audienceID} className="response-audience">Posts to Project channel</p>
        </> : <>
          {draft.words === "" ? null : <DiscardButton undo={undo} disabled={fieldReadOnly} discard={() => {
            const restore = agents.discardAgentMessage(draftKey);
            if (restore !== undefined) return {
              slot: draftKey, name: "Draft", words: draft.words, files: draft.files, restore, control: () => field.current,
            };
          }} />}
          <Button variant="secondary" disabled={draft.sending} onClick={() => {
            const restoreFocus = afterClose();
            agents.closeAgentMessage();
            restoreFocus();
          }}>Close</Button>
        </>}
        <Button type="submit" variant={draft.unconfirmed ? "secondary" : "primary"} disabled={!canSend}>
          {draft.sending ? "Sending…" : draft.unconfirmed ? "Send again" : "Send"}
          {response && !draft.sending && !draft.unconfirmed ? <span className="channel-send-hint" aria-hidden="true"><kbd>{shortcut}</kbd><kbd>↵</kbd></span> : null}
        </Button>
      </div>
      {response ? null : <DiscardedNotice undo={undo} />}
      {fileError === null ? null : <p className="workspace-error" role="alert">{fileError}</p>}
      {draft.unconfirmed && !draft.sending ? <MessageReplyUnconfirmed action="open-channel" onAction={agents.openChannelFrom} /> : null}
      {draft.error === undefined ? null : <p className="workspace-error" role="alert">{draft.error}</p>}
      {draft.storageError === undefined ? null : <p className="workspace-error" role="alert">{draft.storageError}</p>}
    </form>
  );
}
