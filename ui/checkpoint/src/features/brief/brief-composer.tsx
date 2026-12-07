// The same form saves the first brief and later changes.
import React, { useId, useRef, useState } from "react";
import { Button, FileInput, Textarea } from "../../ui";
import { attachmentError, formatBytes } from "../../domain/attachments";
import type { BriefDraft } from "./brief-model";

interface BriefComposerProps {
  first: boolean;
  draft: BriefDraft;
  files: File[];
  saving: boolean;
  disabled: boolean;
  message: string | null;
  architect: string | undefined;
  launchOptions: React.ReactNode;
  onWords: (words: string) => void;
  onFiles: (files: File[]) => void;
  onSubmit: () => void;
}

// BriefComposer uses the same form for the first brief and a later request.
export function BriefComposer({
  first, draft, files, saving, disabled, message, architect, launchOptions, onWords, onFiles, onSubmit,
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
    <form data-brief-form="" onSubmit={(event) => {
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
        <Textarea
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
          <FileInput ref={input} hidden multiple onChange={(event) => {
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
      {pending ? null : launchOptions}
    </form>
  );
}
