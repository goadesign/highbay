// Saved feedback stays visible after its outcome changes or a proposal opens.
import React, { useEffect, useId, useState } from "react";
import { discoverSwitchSlotKey, isDiscoverCorrectionAvailable, type DiscoverCorrectionTarget } from "../../domain/corrections";
import type { BriefCorrection, SubmittedBrief } from "../../types";
import { DesignNoteSwitchSlot, LinkButton, ModalDialog, useDesignNoteReveal } from "../../ui";

const correctionStatus: Record<BriefCorrection["disposition"]["type"], string> = {
  pending: "Waiting for the Architect",
  clarification_requested: "Needs clarification",
  already_covered: "Already covered",
  reworded: "Wording updated",
  outcome_removed: "Outcome removed",
  withdrawn: "Withdrawn",
  replaced: "Replaced by a later correction",
};

// useBriefSwitchSlot reports Discover correction unavailability and renders the
// committed switch-slot marker on the matching editable row during a switch.
export function useBriefSwitchSlot(
  brief: Pick<SubmittedBrief, "change_id" | "outcomes" | "feedback">,
  hasDesign: boolean,
): (target: DiscoverCorrectionTarget) => React.ReactNode | undefined {
  const { resolvingTarget, switchTarget, reportRevealUnavailable } = useDesignNoteReveal();
  useEffect(() => {
    if (resolvingTarget?.changeID === brief.change_id && resolvingTarget.context.kind === "correction" &&
      !isDiscoverCorrectionAvailable(resolvingTarget.context, brief, hasDesign)) {
      reportRevealUnavailable(resolvingTarget.key, "That item is no longer editable on this revision.");
    }
  }, [resolvingTarget, brief, hasDesign, reportRevealUnavailable]);
  return (target) => {
    const slotKey = discoverSwitchSlotKey(switchTarget, brief, hasDesign, target);
    return slotKey === undefined ? undefined : <DesignNoteSwitchSlot targetKey={slotKey} />;
  };
}

// briefCorrectionReceiptID identifies the receipt for a confirmed save.
export function briefCorrectionReceiptID(correctionID: string): string {
  return "highbay-brief-correction-" + correctionID;
}

// isLongBriefWording keeps the correction's status easy to find around long prose.
export function isLongBriefWording(...texts: string[]): boolean {
  return texts.reduce((length, words) => length + words.length, 0) > 240 ||
    texts.some((words) => words.split(/\r?\n/).length > 4);
}

// briefWordingExcerpt keeps whole words and leaves full wording to the reading dialog.
export function briefWordingExcerpt(words: string): string | undefined {
  const text = words.trim();
  const firstLine = text.split(/\r?\n/, 1)[0];
  const excerpt = firstLine?.match(/^.{1,80}(?=\s|$)/u)?.[0]?.trimEnd();
  if (excerpt === undefined || excerpt === text) return excerpt;
  return excerpt + (/[.!?…]$/u.test(excerpt) ? " …" : "…");
}

// BriefCorrectionReceipt shows the person's words and the actual disposition of the saved correction.
export function BriefCorrectionReceipt({ correction, currentWording, canEdit, onReplace, onWithdraw }: {
  correction: BriefCorrection;
  currentWording?: string;
  canEdit: boolean;
  onReplace: (opener: HTMLButtonElement) => void;
  onWithdraw: () => void;
}) {
  const labelID = useId();
  const [reading, setReading] = useState(false);
  const disposition = correction.disposition;
  const open = disposition.type === "pending" || disposition.type === "clarification_requested";
  const subject = (disposition.type === "pending" ? disposition.value.subject : correction.subject).target;
  const title = subject.type === "scope" ? "System scope correction" : `Outcome ${subject.value.number} correction`;
  const original = { label: "Original wording", words: correction.original };
  const requested = { label: "Requested correction", words: correction.text, requested: true };
  const resolution: { label: string; words: string; requested?: boolean }[] = [
    ...(disposition.type === "clarification_requested"
      ? [{ label: "What the Architect needs clarified", words: disposition.value.reason }] : []),
    ...(disposition.type === "already_covered"
      ? [{ label: "Explanation", words: disposition.value.reason }, { label: "Current wording", words: disposition.value.wording }] : []),
    ...(disposition.type === "reworded" ? [{ label: "Updated to", words: disposition.value.wording }] : []),
  ];
  const allWording = [requested, original, ...resolution];
  const long = isLongBriefWording(...allWording.map(({ words }) => words));
  const clarification = long && disposition.type === "clarification_requested" &&
    disposition.value.reason.length <= 160 && !disposition.value.reason.includes("\n") ? disposition.value.reason : undefined;
  const showWording = (fields: typeof resolution, preview = false) => fields.map(({ label, words, requested: isRequested }) => {
    const shown = preview && isLongBriefWording(words) ? briefWordingExcerpt(words) : words;
    return shown === undefined ? null : (
      <div className="brief-correction-words" key={label}>
        <strong>{label}</strong>
        <p data-brief-correction-words={isRequested && !preview || undefined}
          data-brief-correction-preview={isRequested && preview || undefined}>{shown}</p>
      </div>
    );
  });
  const inlineWording = long
    ? showWording(currentWording === undefined ? [original, requested] : [requested], true)
    : showWording(currentWording === correction.original ? [requested, ...resolution] : [original, requested, ...resolution]);

  return (
    <div
      className="brief-correction-receipt"
      id={briefCorrectionReceiptID(correction.correction_id)}
      role="group"
      tabIndex={-1}
      aria-labelledby={labelID}
      aria-describedby={labelID + "-status"}
    >
      <strong id={labelID}>{title}</strong>
      <p id={labelID + "-status"}>{correctionStatus[disposition.type]}{clarification === undefined ? null : `. ${clarification}`}</p>
      {inlineWording}
      {open || long ? (
        <div className="workspace-actions">
          {open ? <>
            <LinkButton variant="text" disabled={!canEdit} onClick={(event) => onReplace(event.currentTarget)}>
              Replace correction
            </LinkButton>
            <LinkButton variant="text" disabled={!canEdit} onClick={onWithdraw}>Withdraw correction</LinkButton>
          </> : null}
          {long ? <LinkButton variant="text" aria-haspopup="dialog" onClick={() => setReading(true)}>Read full wording</LinkButton> : null}
        </div>
      ) : null}
      {reading ? <ModalDialog id={labelID + "-wording"} open title={title} onClose={() => setReading(false)}>
        <div className="brief-correction-details">{showWording(allWording)}</div>
      </ModalDialog> : null}
    </div>
  );
}
