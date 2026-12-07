// The composer keeps a draft and an in-flight submission key across reloads.
// Files stay with the draft in this tab. After a lost reply, the server can
// reopen the saved brief using the key alone.
import React, { useId, useRef, useState } from "react";
import { Button } from "./components/shadcn";
import { bytesToBase64 } from "./components/terminal-drawer";
import { isPlainObject, type SubmitBriefRequestBody, type TeamMessageAttachment } from "./types";

const draftKey = "highbay.brief";
const maxFiles = 5;
const maxFileBytes = 5 * 1024 * 1024;

// BriefDraft keeps the exact words and uploaded file names for a pending save.
export interface BriefDraft {
  key: string;
  words: string;
  fileNames: string[];
  attempted: boolean;
}

// restoreBriefDraft reads the current draft kept by this browser for this project.
export function restoreBriefDraft(): BriefDraft {
  try {
    const value: unknown = JSON.parse(window.localStorage.getItem(draftKey) ?? "null");
    if (isPlainObject(value) &&
      typeof value.key === "string" &&
      typeof value.words === "string" &&
      Array.isArray(value.fileNames) &&
      value.fileNames.every((name): name is string => typeof name === "string") &&
      typeof value.attempted === "boolean") {
      return { key: value.key, words: value.words, fileNames: value.fileNames, attempted: value.attempted };
    }
  } catch {
    // The workspace still works when draft storage is unavailable.
  }
  return { key: crypto.randomUUID(), words: "", fileNames: [], attempted: false };
}

// storeBriefDraft saves the current draft without touching an accepted change.
export function storeBriefDraft(draft: BriefDraft): void {
  try {
    window.localStorage.setItem(draftKey, JSON.stringify(draft));
  } catch {
    // The in-memory draft can still be submitted.
  }
}

// clearBriefDraft removes the exact draft once this tab knows the brief was saved.
export function clearBriefDraft(draft: BriefDraft): void {
  try {
    if (restoreBriefDraft().key === draft.key) {
      window.localStorage.removeItem(draftKey);
    }
  } catch {
    // Finished submissions remain recoverable by their saved key.
  }
}

// briefSubmission builds the generated wire request from the selected files.
export async function briefSubmission(draft: BriefDraft, files: File[]): Promise<SubmitBriefRequestBody> {
  return {
    submission_key: draft.key,
    brief: draft.words,
    attachments: await encodeAttachments(files),
  };
}

// encodeAttachments gives both composers the file payload the generated routes accept.
export function encodeAttachments(files: File[]): Promise<TeamMessageAttachment[]> {
  return Promise.all(files.map(async (file) => ({
      name: file.name,
      media_type: file.type || "application/octet-stream",
      data: bytesToBase64(await readFileBytes(file)),
  })));
}

// attachmentError explains which file selection cannot be submitted.
export function attachmentError(current: File[], added: File[]): string | null {
  if (current.length + added.length > maxFiles) return "Attach up to five files.";
  const invalid = added.find((file) => file.size === 0 || file.size > maxFileBytes);
  if (invalid === undefined) return null;
  return invalid.size === 0 ? `${invalid.name} is empty.` : `${invalid.name} is larger than 5 MiB.`;
}

// readFileBytes reads the selection the browser grants to this upload.
function readFileBytes(file: File): Promise<Uint8Array> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => {
      if (reader.result instanceof ArrayBuffer) resolve(new Uint8Array(reader.result));
      else reject(new Error("The selected file did not return bytes."));
    };
    reader.onerror = () => reject(reader.error);
    reader.onabort = () => reject(new Error("Reading the selected file was interrupted."));
    reader.readAsArrayBuffer(file);
  });
}

interface BriefComposerProps {
  first: boolean;
  draft: BriefDraft;
  files: File[];
  saving: boolean;
  disabled: boolean;
  message: string | null;
  architect: string | undefined;
  onWords: (words: string) => void;
  onFiles: (files: File[]) => void;
  onSubmit: () => void;
}

// BriefComposer uses the same form for the first brief and a later request.
export function BriefComposer({
  first, draft, files, saving, disabled, message, architect, onWords, onFiles, onSubmit,
}: BriefComposerProps) {
  const field = useId();
  const input = useRef<HTMLInputElement>(null);
  const [fileError, setFileError] = useState<string | null>(null);
  const pending = draft.attempted;
  const disallowEditing = saving || pending;
  const filesNeedReattaching = files.length < draft.fileNames.length;

  function addFiles(picked: File[]) {
    if (disallowEditing) return;
    const error = attachmentError(files, picked);
    setFileError(error);
    if (error === null) onFiles([...files, ...picked]);
  }

  return (
    <form className="brief-form" onSubmit={(event) => {
      event.preventDefault();
      onSubmit();
    }}>
      {first
        ? <h1><label htmlFor={field}>What do you want to build?</label></h1>
        : <h2><label htmlFor={field}>What do you want to add or change?</label></h2>}
      <div className="brief-field" onDragOver={(event) => event.preventDefault()}
        onDrop={(event) => {
          event.preventDefault();
          addFiles(Array.from(event.dataTransfer.files));
        }}>
        <textarea
          id={field}
          name="brief"
          value={draft.words}
          readOnly={disallowEditing}
          placeholder={"Describe what it should do, who uses it, and the rules it follows. You can drop files here.\n\nFor example, email Finance a weekly list of invoices overdue by 30 days. Use the invoice rules in docs/billing.md."}
          onChange={(event) => onWords(event.currentTarget.value)}
        />
        {filesNeedReattaching && !pending ? (
          <div className="brief-file-message">
            <p role="status">Attach these files again to include them: {draft.fileNames.join(", ")}.</p>
            <Button type="button" variant="ghost" onClick={() => onFiles([])}>Remove missing files</Button>
          </div>
        ) : null}
        {files.length > 0 ? (
          <ul className="brief-files" aria-label="Attached files">
            {files.map((file, index) => (
              <li key={`${index}-${file.name}`}>
                <span>{file.name} <small>{formatBytes(file.size)}</small></span>
                <Button type="button" variant="ghost" disabled={disallowEditing}
                  aria-label={`Remove ${file.name}`}
                  onClick={() => onFiles(files.filter((_, current) => index !== current))}>
                  Remove
                </Button>
              </li>
            ))}
          </ul>
        ) : null}
        <div className="brief-field-actions">
          <input type="file" ref={input} hidden multiple onChange={(event) => {
            addFiles(Array.from(event.currentTarget.files ?? []));
            event.currentTarget.value = "";
          }} />
          <Button variant="ghost" type="button" disabled={disallowEditing} onClick={() => input.current?.click()}>
            Attach files
          </Button>
        </div>
      </div>
      {fileError !== null ? <p className="workspace-error" role="alert">{fileError}</p> : null}
      {message !== null ? <p className="workspace-error" role="alert">{message}</p> : null}
      <div className="brief-submit">
        {architect !== undefined ? <span>{architect}</span> : null}
        <Button type="submit" variant="primary"
          disabled={disabled || saving || (!pending && draft.words.trim() === "")}>
          {saving ? "Saving brief…" : pending ? "Check saved brief" : "Start designing"}
        </Button>
      </div>
    </form>
  );
}

// formatBytes shows the size next to a selected or saved file.
export function formatBytes(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(0)} KiB`;
  return `${(bytes / (1024 * 1024)).toFixed(1)} MiB`;
}
