// The same form saves the first request and later changes.
import React, { useId, useRef, useState } from "react";
import { Button, FileInput, Icon, Textarea } from "../../ui";
import { attachmentError, formatBytes } from "../../domain/attachments";
import type { BriefProgress } from "../../domain/adoption";
import type { BriefDraft } from "./brief-model";

// SecondaryPlanAction describes an explicit Plan change button shown beside
// Start designing or below ServiceBoundaryReview without running checks.
export interface SecondaryPlanAction {
  label: string;
  submittingLabel: string;
  note?: string;
  onSubmit: () => void;
}

interface BriefComposerProps {
  draft: BriefDraft;
  files: File[];
  saving: boolean;
  // submittingProgress names which action is currently submitting so only the
  // clicked button switches to its busyLabel while sibling actions wait.
  submittingProgress?: BriefProgress | "check" | null;
  disabled: boolean;
  message: string | null;
  architect: string | undefined;
  strategySelector?: React.ReactNode;
  serviceSelector?: React.ReactNode;
  savingForRepair?: boolean;
  existingRepository?: boolean;
  // primaryActionKey keys the primary button by its semantic action ("start",
  // "plan", or "save") so React never reuses a focused Plan change DOM node
  // when Start designing mounts beside it on a live transition.
  primaryActionKey?: BriefProgress;
  submitLabel: string;
  // submitVariant gives Save or Start less emphasis while the page offers
  // the step that unblocks the commit, such as a check's Restart.
  submitVariant: "primary" | "secondary";
  submittingLabel: string;
  secondaryPlan?: SecondaryPlanAction;
  startNotice?: React.ReactNode;
  startNoticeAction?: React.ReactNode;
  submitHint?: string;
  // reviewChoiceLabels names the visible choice buttons inside reviewActions
  // so Cmd/Ctrl+Enter names the exact visible controls when guiding the owner.
  reviewChoiceLabels?: readonly string[];
  reviewActions?: (disabled: boolean) => React.ReactNode;
  launchOptions: React.ReactNode;
  onWords: (words: string) => void;
  onFiles: (files: File[], missingNames: string[]) => void;
  onSubmit: () => void;
}

const disjunctionList = new Intl.ListFormat("en", { style: "long", type: "disjunction" });

// BriefComposer uses the same form for the first request and a later addition or change.
export function BriefComposer({
  draft, files, saving, submittingProgress = null, disabled, message, architect, strategySelector, serviceSelector,
  reviewChoiceLabels, reviewActions, savingForRepair = false, existingRepository = false, primaryActionKey = "start",
  submitLabel, submitVariant, submittingLabel, secondaryPlan, startNotice, startNoticeAction, submitHint, launchOptions,
  onWords, onFiles, onSubmit,
}: BriefComposerProps) {
  const field = useId();
  const noticeID = startNotice === undefined ? undefined : field + "-start";
  const planNoteID = secondaryPlan?.note === undefined ? undefined : field + "-plan-note";
  const cueID = field + "-shortcut-cue";
  const input = useRef<HTMLInputElement>(null);
  const [fileError, setFileError] = useState<string | null>(null);
  const [shortcutCue, setShortcutCue] = useState<{ scope: string; words: string } | null>(null);
  const pending = draft.attempted;
  const disallowEditing = saving || pending;
  const missingNames = namesNotAttached(draft.fileNames, files);
  const canInteract = !disabled && (pending || (draft.words.trim() !== "" && missingNames.length === 0));
  const canSubmit = canInteract && !saving;
  const hasSecondary = !pending && secondaryPlan !== undefined;
  const visibleChoices: readonly string[] = pending ? []
    : reviewActions !== undefined
      ? [...(reviewChoiceLabels ?? []), ...(secondaryPlan !== undefined ? [secondaryPlan.label] : [])]
      : secondaryPlan !== undefined
        ? [submitLabel, secondaryPlan.label]
        : [];
  const hasMultipleChoices = visibleChoices.length > 1;
  const canSubmitDirectly = canSubmit && reviewActions === undefined && !hasMultipleChoices;
  const choiceScope = visibleChoices.join("\n");
  const activeCue = !saving && canSubmit && hasMultipleChoices &&
    shortcutCue !== null && shortcutCue.scope === choiceScope && shortcutCue.words === draft.words
    ? `Choose ${disjunctionList.format(visibleChoices)}.`
    : null;
  const primaryBusy = saving && (pending ? submittingProgress === "check" || submittingProgress === null : submittingProgress !== "plan");
  const planBusy = saving && submittingProgress === "plan";

  function addFiles(picked: File[]) {
    if (disallowEditing) return;
    const error = attachmentError(files, picked);
    setFileError(error);
    if (error === null) {
      setShortcutCue(null);
      onFiles([...files, ...picked], namesNotAttached(missingNames, picked));
    }
  }

  return (
    <form data-brief-form="" onSubmit={(event) => {
      event.preventDefault();
      if (canSubmitDirectly) {
        setShortcutCue(null);
        onSubmit();
      }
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
          aria-describedby={[noticeID, activeCue !== null ? cueID : undefined].filter(Boolean).join(" ") || undefined}
          name="brief"
          value={draft.words}
          readOnly={disallowEditing}
          placeholder="Describe the goal and who it’s for"
          onChange={(event) => {
            setShortcutCue(null);
            onWords(event.currentTarget.value);
          }}
          onKeyDown={(event) => {
            if (event.nativeEvent.isComposing) return;
            if ((event.metaKey || event.ctrlKey) && event.key === "Enter") {
              event.preventDefault();
              if (!canSubmit) return;
              if (hasMultipleChoices) {
                setShortcutCue({ scope: choiceScope, words: draft.words });
              } else if (canSubmitDirectly) {
                setShortcutCue(null);
                onSubmit();
              }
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
      <div className="brief-submit">
        <FileInput ref={input} hidden multiple onChange={(event) => {
          addFiles(Array.from(event.currentTarget.files ?? []));
          event.currentTarget.value = "";
        }} />
        <Button variant="secondary" type="button" disabled={disallowEditing} onClick={() => input.current?.click()}>
          <Icon name="paperclip" /> Attach files
        </Button>
        {reviewActions === undefined ? (
          <div className="brief-submit-actions">
            {pending ? (
              <Button key="check" type="submit" variant={submitVariant}
                disabled={!canInteract || (saving && !primaryBusy)} busy={primaryBusy} busyLabel={submittingLabel}
                aria-describedby={noticeID}>
                Check saved request
              </Button>
            ) : hasSecondary ? (
              <>
                <Button key={primaryActionKey} type="button" variant={submitVariant}
                  disabled={!canInteract || (saving && !primaryBusy)} busy={primaryBusy} busyLabel={submittingLabel}
                  aria-describedby={noticeID}
                  onClick={() => { setShortcutCue(null); onSubmit(); }}>
                  {submitLabel}
                </Button>
                <Button key="plan" type="button" variant="secondary"
                  disabled={!canInteract || (saving && !planBusy)} busy={planBusy} busyLabel={secondaryPlan.submittingLabel}
                  aria-describedby={planNoteID}
                  onClick={() => { setShortcutCue(null); secondaryPlan.onSubmit(); }}>
                  {secondaryPlan.label}
                </Button>
              </>
            ) : (
              <Button key={primaryActionKey} type="submit" variant={submitVariant}
                disabled={!canInteract || (saving && !primaryBusy)} busy={primaryBusy} busyLabel={submittingLabel}
                aria-describedby={noticeID}>
                {submitLabel}
              </Button>
            )}
          </div>
        ) : null}
      </div>
      {activeCue === null ? null : (
        <p id={cueID} className="brief-submit-note brief-shortcut-cue" role="status">{activeCue}</p>
      )}
      {reviewActions?.(!canSubmit)}
      {reviewActions !== undefined && hasSecondary ? (
        <div className="brief-plan-under-review">
          {secondaryPlan.note === undefined ? null : (
            <p className="brief-submit-note" id={planNoteID}>{secondaryPlan.note}</p>
          )}
          <Button key="plan" type="button" variant="secondary"
            disabled={!canInteract || (saving && !planBusy)} busy={planBusy} busyLabel={secondaryPlan.submittingLabel}
            aria-describedby={planNoteID}
            onClick={() => { setShortcutCue(null); secondaryPlan.onSubmit(); }}>
            {secondaryPlan.label}
          </Button>
        </div>
      ) : null}
      {startNotice === undefined ? null : startNoticeAction === undefined
        ? <p className="brief-submit-note" id={noticeID}>{startNotice}</p>
        : <p className="brief-submit-note"><span id={noticeID}>{startNotice}</span>{" "}{startNoticeAction}</p>}
      {reviewActions === undefined && hasSecondary && secondaryPlan.note !== undefined ? (
        <p className="brief-submit-note" id={planNoteID}>{secondaryPlan.note}</p>
      ) : null}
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
