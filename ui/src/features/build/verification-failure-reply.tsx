// A reply stays attached to the failed check and the Builder the person saw.
import React, { useCallback, useContext, useEffect, useRef, useState } from "react";
import { attachmentError, encodeAttachments } from "../../domain/attachments";
import type { TeamMessage, VerificationCheckLocation, VerificationRepairBuilder } from "../../types";
import { replyUnconfirmed } from "../../transport";
import {
  Button, DiscardedNotice, FileInput, Icon, LinkButton, MessageReplyUnconfirmed, SavedVerificationReply, Textarea,
  useDiscardUndo, WorkspaceReloadContext,
} from "../../ui";
import type { WorkspaceRequest } from "../../workspace-route";
import {
  discardVerificationReplyDraft, hasVerificationReplyContent, readVerificationReplyDraft, verificationReplyDraftKey,
  writeVerificationReplyDraft, type VerificationReplyContent, type VerificationReplyDraft,
} from "../../domain/verification-reply-drafts";

// VerificationReplyActions uses the current workspace connection for replies
// and opens an accepted post in the same Project channel the person uses.
export interface VerificationReplyActions {
  draftScope: string;
  disabled: boolean;
  request: WorkspaceRequest;
  rememberPost: (post: TeamMessage) => void;
  viewChannel: (messageID?: string, opener?: HTMLButtonElement) => void;
}

// VerificationFailureReply gives one failed check an in-place composer. The
// saved draft belongs to that check even when the visible repair assignment changes.
export function VerificationFailureReply({ actions, runID, check, checkLabel, checkLine, builder, nameBuilder, open, onOpen, onClose }: {
  actions: VerificationReplyActions;
  runID: string;
  check: VerificationCheckLocation;
  checkLabel: string;
  checkLine: () => HTMLLIElement | null;
  builder?: VerificationRepairBuilder;
  nameBuilder: (builder: VerificationRepairBuilder) => string;
  open: boolean;
  onOpen: () => void;
  onClose: () => void;
}) {
  const key = verificationReplyDraftKey(actions.draftScope, runID, check);
  const undo = useDiscardUndo(key);
  const [loaded, setLoaded] = useState(false);
  const [draft, setDraft] = useState<VerificationReplyContent>();
  const [error, setError] = useState<string>();
  const [sending, setSending] = useState(false);
  const [discarding, setDiscarding] = useState(false);
  const [posted, setPosted] = useState<{ message: TeamMessage; recipientLabel: string }>();
  const saved = useRef<VerificationReplyDraft | undefined>(undefined);
  const nextEdit = useRef<VerificationReplyContent | undefined>(undefined);
  const saving = useRef<Promise<boolean> | undefined>(undefined);
  const sendingNow = useRef(false);
  const field = useRef<HTMLTextAreaElement>(null);
  const picker = useRef<HTMLInputElement>(null);
  const replyTrigger = useRef<HTMLButtonElement>(null);
  const restoreControl = useCallback(() => replyTrigger.current, []);
  const focusRecoveryOnOpen = useRef(false);
  const receipt = useRef<HTMLDivElement>(null);
  const focusAfterSend = useRef(false);

  // React calls this cleanup while the form still owns its descendants. The
  // replacement reader can restore focus without taking it from other work.
  const trackComposerFocus = useCallback((form: HTMLFormElement | null) => {
    if (form === null) return;
    return () => { focusRecoveryOnOpen.current = form.contains(document.activeElement); };
  }, []);

  useEffect(() => {
    let current = true;
    void readVerificationReplyDraft(key).then((restored) => {
      if (!current) return;
      saved.current = restored;
      setDraft(restored);
      setLoaded(true);
    }, () => {
      if (!current) return;
      setError("This browser couldn’t read the saved reply.");
      setLoaded(true);
    });
    return () => { current = false; };
  }, [key]);

  useEffect(() => {
    if (open) field.current?.focus({ preventScroll: true });
  }, [open]);

  useEffect(() => {
    if (posted !== undefined && focusAfterSend.current && document.activeElement === document.body) {
      receipt.current?.focus({ preventScroll: true });
    }
  }, [posted]);

  // Coalesce edits while the browser saves. Each write compares the exact
  // saved revision so another tab's text or File selection stays intact.
  function save(content: VerificationReplyContent) {
    nextEdit.current = content;
    if (saving.current !== undefined) return saving.current;
    saving.current = (async () => {
      try {
        while (nextEdit.current !== undefined) {
          const next = nextEdit.current;
          nextEdit.current = undefined;
          const result = await writeVerificationReplyDraft(key, saved.current?.revision, next);
          if (!result.written) {
            setError("Another tab changed this draft. Your edits are still here.");
            return false;
          }
          saved.current = result.current;
        }
        return true;
      } catch {
        setError("This browser couldn’t save the reply. Your edits are still here.");
        return false;
      } finally {
        saving.current = undefined;
      }
    })();
    return saving.current;
  }

  function edit(content: VerificationReplyContent) {
    undo.withdraw();
    setDraft(hasVerificationReplyContent(content) ? content : undefined);
    setError(undefined);
    void save(content);
  }

  function closeReply(returnFocus: boolean) {
    focusRecoveryOnOpen.current = false;
    const line = checkLine();
    onClose();
    if (returnFocus) window.requestAnimationFrame(() => (replyTrigger.current ?? line)?.focus({ preventScroll: true }));
  }

  // Check the saved revision after any in-flight local write. Never delete
  // another tab's reply or clear this tab's words on a refusal.
  async function discardDraft() {
    await saving.current;
    return await discardVerificationReplyDraft(key, saved.current?.revision);
  }

  // An empty composer follows the current Builder. The first edit carrying
  // content binds that reply to the displayed assignment.
  const reply: VerificationReplyContent | undefined = draft ?? (builder === undefined ? undefined : {
    builder, recipientLabel: nameBuilder(builder), words: "", files: [], delivery: "draft",
  });
  const assigned = builder !== undefined && reply !== undefined && reply.builder.handle === builder.handle &&
    reply.builder.service_key === builder.service_key && reply.builder.generation === builder.generation;
  const recover = draft !== undefined && !sending && (!assigned || discarding);
  // A page from an earlier build keeps the reply and sends nothing until Reload.
  const requiresReload = useContext(WorkspaceReloadContext) !== undefined;
  const canSend = !actions.disabled && !requiresReload && !sending && assigned &&
    draft !== undefined && (draft.words.trim() !== "" || draft.files.length > 0);

  // There is no composer without content or a current Builder. Close the empty
  // editor and keep the person at its check if the editor had focus.
  useEffect(() => {
    if (!loaded || !open || reply !== undefined) return;
    const focusCheck = focusRecoveryOnOpen.current;
    focusRecoveryOnOpen.current = false;
    if (focusCheck && document.activeElement === document.body) checkLine()?.focus({ preventScroll: true });
    onClose();
  }, [loaded, open, reply, checkLine, onClose]);

  // Persist the possibly delivered state before dispatch. An uncertain
  // response leaves the text and files available without retrying the post.
  async function send() {
    if (!canSend || sendingNow.current || draft === undefined) return;
    const form = field.current?.form;
    const focusedWhenSending = form?.contains(document.activeElement) === true;
    sendingNow.current = true;
    setSending(true);
    setError(undefined);
    try {
      const attachments = await encodeAttachments([...draft.files]);
      const pending: VerificationReplyContent = { ...draft, delivery: "unknown" };
      if (!await save(pending)) return;
      setDraft(pending);
      const result = await actions.request("send_team_message", {
        to: "builder",
        text: draft.words,
        attachments,
        context: { type: "verification_failure", value: { run_id: runID, check, builder: draft.builder } },
      });
      if (result.ok) {
        focusAfterSend.current = form?.contains(document.activeElement) === true ||
          (focusedWhenSending && document.activeElement === document.body);
        actions.rememberPost(result.result);
        setPosted({ message: result.result, recipientLabel: draft.recipientLabel });
        setDraft(undefined);
        onClose();
        const cleared = await writeVerificationReplyDraft(key, saved.current?.revision, undefined).catch(() => undefined);
        if (cleared?.written) saved.current = undefined;
        else if (cleared === undefined) setError("This browser couldn’t clear the saved draft after posting.");
        else setError("A newer draft for this check is still saved.");
      } else if (!replyUnconfirmed(result)) {
        const refused: VerificationReplyContent = { ...draft, delivery: "draft" };
        setDraft(refused);
        if (await save(refused)) setError(result.message);
      }
    } catch {
      setError("Highbay couldn’t read the selected files or send this reply.");
    } finally {
      sendingNow.current = false;
      setSending(false);
    }
  }

  if (!loaded) return null;
  if (reply === undefined && posted === undefined) return <DiscardedNotice undo={undo} />;
  if (posted !== undefined) return (
    <div className="verification-reply" ref={receipt} tabIndex={-1}>
      <p role="status">Sent to {posted.recipientLabel}.</p>
      <LinkButton variant="text" onClick={(event) => actions.viewChannel(posted.message.id, event.currentTarget)}>
        View in Project channel
      </LinkButton>
      {error === undefined ? null : <p role="alert" className="workspace-error">{error}</p>}
    </div>
  );
  if (!open || undo.restoring || reply === undefined) {
    const label = recover ? "Open saved reply" : draft === undefined ? "Reply" : "Open reply draft";
    return (
      <>
        <Button ref={replyTrigger} type="button" variant="ghost" busy={discarding || undo.restoring} aria-expanded={false}
          onClick={() => {
            undo.withdraw();
            focusRecoveryOnOpen.current = recover;
            onOpen();
          }} aria-label={`${label} about ${checkLabel}`}>
          {label}
        </Button>
        <DiscardedNotice undo={undo} />
      </>
    );
  }
  if (recover) {
    return <SavedVerificationReply draft={draft} assignmentUnavailable={!assigned} focusOnOpen={focusRecoveryOnOpen}
      storageKey={key} undo={undo} restoreControl={restoreControl}
      discarding={discarding} onDiscardingChange={setDiscarding}
      saveError={error} onClose={() => closeReply(true)} onDiscard={discardDraft}
      onDiscarded={() => {
        saved.current = undefined;
        nextEdit.current = undefined;
        setDraft(undefined);
        setError(undefined);
        closeReply(false);
      }}
      onStored={(restored) => { saved.current = restored; setDraft(restored); }}
      onOpenProjectChannel={(opener) => actions.viewChannel(undefined, opener)} />;
  }
  const replyLabel = `Reply to ${reply.recipientLabel} in Project channel`;
  return (
    <form className="verification-reply" ref={trackComposerFocus} onSubmit={(event) => { event.preventDefault(); void send(); }}>
      <p>{replyLabel}</p>
      {reply.delivery === "unknown" && !sending ? (
        <MessageReplyUnconfirmed action="open-channel" onAction={(opener) => actions.viewChannel(undefined, opener)} />
      ) : null}
      <Textarea ref={field} aria-label={replyLabel} value={reply.words} rows={3} maxLength={3500}
        readOnly={sending}
        onChange={(event) => edit({ ...reply, words: event.currentTarget.value })}
        onKeyDown={(event) => {
          if (event.nativeEvent.isComposing || event.key !== "Enter" || !(event.metaKey || event.ctrlKey)) return;
          event.preventDefault();
          if (reply.delivery !== "unknown") void send();
        }} />
      {reply.files.length === 0 ? null : (
        <ul className="brief-files" aria-label="Attached files">
          {reply.files.map((file, index) => (
            <li key={`${index}:${file.name}`}>
              <span>{file.name}</span>
              <Button type="button" variant="ghost" disabled={sending} aria-label={`Remove ${file.name}`}
                onClick={() => edit({ ...reply, files: reply.files.filter((_, i) => i !== index) })}>Remove</Button>
            </li>
          ))}
        </ul>
      )}
      <div className="workspace-actions">
        <FileInput ref={picker} hidden multiple onChange={(event) => {
          const files = Array.from(event.currentTarget.files ?? []);
          const problem = attachmentError([...reply.files], files);
          if (problem === null) edit({ ...reply, files: [...reply.files, ...files] });
          else setError(problem);
          event.currentTarget.value = "";
        }} />
        <Button type="button" variant="secondary" disabled={sending} onClick={() => picker.current?.click()}>
          <Icon name="paperclip" /> Attach files
        </Button>
        <Button type="button" variant="ghost" disabled={sending} onClick={() => closeReply(true)}>Close</Button>
        <Button type="submit" variant={reply.delivery === "unknown" ? "secondary" : "primary"} disabled={!canSend}>
          {sending ? "Sending…" : reply.delivery === "unknown" ? "Send again" : "Send"}
        </Button>
      </div>
      {error === undefined ? null : <p role="alert" className="workspace-error">{error}</p>}
    </form>
  );
}
