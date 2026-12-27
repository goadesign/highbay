// The same form saves the first request and later changes.
import React, { useId, useRef, useState } from "react";
import { Button, FileInput, Icon, Textarea } from "../../ui";
import { attachmentError, formatBytes } from "../../domain/attachments";
import type { BriefDraft } from "./brief-model";

interface BriefComposerProps {
  draft: BriefDraft;
  files: File[];
  saving: boolean;
  disabled: boolean;
  message: string | null;
  architect: string | undefined;
  strategySelector?: React.ReactNode;
  serviceSelector?: React.ReactNode;
  savingForRepair?: boolean;
  existingRepository?: boolean;
  submitLabel: string;
  // submitVariant gives Save or Start less emphasis while the page offers
  // the step that unblocks the commit, such as a check's Restart.
  submitVariant: "primary" | "secondary";
  submittingLabel: string;
  startNotice?: React.ReactNode;
  startNoticeAction?: React.ReactNode;
  submitHint?: string;
  reviewActions?: (disabled: boolean) => React.ReactNode;
  launchOptions: React.ReactNode;
  onWords: (words: string) => void;
  onFiles: (files: File[], missingNames: string[]) => void;
  onSubmit: () => void;
}

// BriefComposer uses the same form for the first request and a later addition or change.
export function BriefComposer({
  draft, files, saving, disabled, message, architect, strategySelector, serviceSelector, reviewActions,
  savingForRepair = false, existingRepository = false, submitLabel, submitVariant, submittingLabel, startNotice, startNoticeAction, submitHint, launchOptions,
  onWords, onFiles, onSubmit,
}: BriefComposerProps) {
  const field = useId();
  const noticeID = startNotice === undefined ? undefined : field + "-start";
  const input = useRef<HTMLInputElement>(null);
  const [fileError, setFileError] = useState<string | null>(null);
  const pending = draft.attempted;
  const disallowEditing = saving || pending;
  const missingNames = namesNotAttached(draft.fileNames, files);
  const canSubmit = !disabled && !saving && (pending || draft.words.trim() !== "" && missingNames.length === 0);
  const canSubmitDirectly = canSubmit && reviewActions === undefined;

  function addFiles(picked: File[]) {
    if (disallowEditing) return;
    const error = attachmentError(files, picked);
    setFileError(error);
    if (error === null) onFiles([...files, ...picked], namesNotAttached(missingNames, picked));
  }

  return (
    <form data-brief-form="" onSubmit={(event) => {
      event.preventDefault();
      if (canSubmitDirectly) onSubmit();
    }}>
      {savingForRepair ? <h2><label htmlFor={field}>Your request</label></h2>
        : existingRepository ? <><h1 tabIndex={-1}>Request a change</h1><label htmlFor={field}>What should change?</label></>
        : <h1><label htmlFor={field}>What do you want to build?</label></h1>}
      <div className="brief-field" onDragOver={(event) => event.preventDefault()}
        onDrop={(event) => {
          event.preventDefault();
          addFiles(Array.from(event.dataTransfer.files));
        }}>
        <Textarea
          id={field}
          aria-describedby={noticeID}
          name="brief"
          value={draft.words}
          readOnly={disallowEditing}
          placeholder="Describe the goal and who it’s for"
          onChange={(event) => onWords(event.currentTarget.value)}
          onKeyDown={(event) => {
            if (event.nativeEvent.isComposing) return;
            if ((event.metaKey || event.ctrlKey) && event.key === "Enter") {
              event.preventDefault();
              if (canSubmitDirectly) onSubmit();
            }
          }}
        />
        {missingNames.length > 0 && !pending ? (
          <div className="brief-file-message">
            <p role="status">Attach these files again to include them: {missingNames.join(", ")}.</p>
            <Button type="button" variant="secondary" disabled={disallowEditing} onClick={() => onFiles(files, [])}>Remove missing files</Button>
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
      {strategySelector}
      {serviceSelector}
      {fileError !== null ? <p className="workspace-error" role="alert">{fileError}</p> : null}
      {message !== null ? <p className="workspace-error" role="alert">{message}</p> : null}
      {startNotice === undefined ? null : startNoticeAction === undefined
        ? <p className="brief-submit-note" id={noticeID}>{startNotice}</p>
        : <p className="brief-submit-note"><span id={noticeID}>{startNotice}</span>{" "}{startNoticeAction}</p>}
      <div className="brief-submit">
        <FileInput ref={input} hidden multiple onChange={(event) => {
          addFiles(Array.from(event.currentTarget.files ?? []));
          event.currentTarget.value = "";
        }} />
        <Button variant="secondary" type="button" disabled={disallowEditing} onClick={() => input.current?.click()}>
          <Icon name="paperclip" /> Attach files
        </Button>
        {reviewActions === undefined ? (
          <Button type="submit" variant={submitVariant} disabled={!canSubmit} aria-describedby={noticeID}>
            {saving ? submittingLabel : pending ? "Check saved request" : submitLabel}
          </Button>
        ) : null}
      </div>
      {reviewActions?.(!canSubmit)}
      {submitHint !== undefined || architect !== undefined ? (
        <p className="brief-submit-note">
          {[submitHint, architect].filter((part): part is string => part !== undefined).join(" · ")}
        </p>
      ) : null}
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
