// The same form saves the first request and later changes.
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
  strategySelector?: React.ReactNode;
  serviceSelector?: React.ReactNode;
  submitLabel?: string;
  submitHint?: string;
  launchOptions: React.ReactNode;
  onWords: (words: string) => void;
  onFiles: (files: File[], missingNames: string[]) => void;
  onSubmit: () => void;
}

// BriefComposer uses the same form for the first request and a later addition or change.
export function BriefComposer({
  first, draft, files, saving, disabled, message, architect, strategySelector, serviceSelector, submitLabel = "Start designing", submitHint, launchOptions, onWords, onFiles, onSubmit,
}: BriefComposerProps) {
  const field = useId();
  const input = useRef<HTMLInputElement>(null);
  const [fileError, setFileError] = useState<string | null>(null);
  const pending = draft.attempted;
  const disallowEditing = saving || pending;
  const missingNames = namesNotAttached(draft.fileNames, files);
  const canSubmit = !disabled && !saving && (pending || draft.words.trim() !== "" && missingNames.length === 0);

  function addFiles(picked: File[]) {
    if (disallowEditing) return;
    const error = attachmentError(files, picked);
    setFileError(error);
    if (error === null) onFiles([...files, ...picked], namesNotAttached(missingNames, picked));
  }

  return (
    <form data-brief-form="" onSubmit={(event) => {
      event.preventDefault();
      if (canSubmit) onSubmit();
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
          placeholder={first
            ? "Describe what it should do, who uses it, and the rules it must follow. For existing systems, point the Architect to folders, docs, diagrams, or a command to run. You can drop files here.\n\nFor example, an overdue-invoice digest for our finance team. Every Monday, email unpaid invoices over 30 days past due. Never email customers directly. Invoice records live in ~/src/billing."
            : "Describe the addition or change, and any rules it must follow. You can drop files here."}
          onChange={(event) => onWords(event.currentTarget.value)}
          onKeyDown={(event) => {
            if (event.nativeEvent.isComposing) return;
            if ((event.metaKey || event.ctrlKey) && event.key === "Enter") {
              event.preventDefault();
              if (canSubmit) onSubmit();
            }
          }}
        />
        {missingNames.length > 0 && !pending ? (
          <div className="brief-file-message">
            <p role="status">Attach these files again to include them: {missingNames.join(", ")}.</p>
            <Button type="button" variant="ghost" disabled={disallowEditing} onClick={() => onFiles(files, [])}>Remove missing files</Button>
          </div>
        ) : null}
        {files.length > 0 ? (
          <ul className="brief-files" aria-label="Attached files">
            {files.map((file, index) => (
              <li key={`${index}-${file.name}`}>
                <span>{file.name} <small>{formatBytes(file.size)}</small></span>
                <Button type="button" variant="ghost" disabled={disallowEditing}
                  aria-label={`Remove ${file.name}`}
                  onClick={() => onFiles(files.filter((_, current) => index !== current), missingNames)}>
                  Remove
                </Button>
              </li>
            ))}
          </ul>
        ) : null}
      </div>
      <div className="brief-field-actions">
        <FileInput ref={input} hidden multiple onChange={(event) => {
          addFiles(Array.from(event.currentTarget.files ?? []));
          event.currentTarget.value = "";
        }} />
        <Button variant="ghost" type="button" disabled={disallowEditing} onClick={() => input.current?.click()}>
          Attach files
        </Button>
      </div>
      {strategySelector}
      {serviceSelector}
      {fileError !== null ? <p className="workspace-error" role="alert">{fileError}</p> : null}
      {message !== null ? <p className="workspace-error" role="alert">{message}</p> : null}
      <div className="brief-submit">
        {submitHint !== undefined || architect !== undefined ? (
          <span>{[submitHint, architect].filter((part): part is string => part !== undefined).join(" · ")}</span>
        ) : null}
        <Button type="submit" variant="primary" disabled={!canSubmit}>
          {saving ? "Starting…" : pending ? "Check saved request" : submitLabel}
        </Button>
      </div>
      {pending ? null : launchOptions}
    </form>
  );
}

// namesNotAttached counts each recovered file against one saved name.
function namesNotAttached(names: readonly string[], files: readonly File[]): string[] {
  const missing = [...names];
  for (const file of files) {
    const index = missing.indexOf(file.name);
    if (index !== -1) missing.splice(index, 1);
  }
  return missing;
}
