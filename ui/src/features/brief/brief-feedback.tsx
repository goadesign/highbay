// Saved feedback stays visible after its outcome changes or a proposal opens.
import React, { useId, useState } from "react";
import type { BriefCorrection } from "../../types";
import { LinkButton, ModalDialog } from "../../ui";

const correctionStatus: Record<BriefCorrection["disposition"]["type"], string> = {
  pending: "Waiting for the Architect",
  clarification_requested: "Needs clarification",
  already_covered: "Already covered",
  reworded: "Wording updated",
  outcome_removed: "Outcome removed",
  withdrawn: "Withdrawn",
  replaced: "Replaced by a later correction",
};

// briefCorrectionReceiptID identifies the receipt for a confirmed save.
export function briefCorrectionReceiptID(correctionID: string): string {
  return "highbay-brief-correction-" + correctionID;
}

// isLongBriefWording keeps the correction's status easy to find around long prose.
export function isLongBriefWording(...texts: string[]): boolean {
  return texts.reduce((length, words) => length + words.length, 0) > 240 ||
    texts.some((words) => words.split(/\r?\n/).length > 4);
}

// BriefCorrectionReceipt shows the person's words and the actual disposition of the saved correction.
export function BriefCorrectionReceipt({ correction, originalBesideReceipt, canEdit, onReplace, onWithdraw }: {
  correction: BriefCorrection;
  originalBesideReceipt: boolean;
  canEdit: boolean;
  onReplace: () => void;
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
  const originalText = correction.original.trim();
  const firstLine = originalText.split(/\r?\n/, 1)[0];
  const excerpt = !originalBesideReceipt && (long || disposition.type === "pending")
    ? firstLine?.match(/^.{1,80}(?=\s|$)/u)?.[0] : undefined;
  const clarification = long && disposition.type === "clarification_requested" &&
    disposition.value.reason.length <= 160 && !disposition.value.reason.includes("\n") ? disposition.value.reason : undefined;
  const showWording = (fields: typeof resolution) => fields.map(({ label, words, requested: isRequested }) => (
    <div className="brief-correction-words" key={label}>
      <strong>{label}</strong>
      <p data-brief-correction-words={isRequested}>{words}</p>
    </div>
  ));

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
      {excerpt === undefined ? null : <p>{excerpt}{excerpt === originalText ? null : "…"}</p>}
      <p id={labelID + "-status"}>{correctionStatus[disposition.type]}{clarification === undefined ? null : `. ${clarification}`}</p>
      {long ? null : showWording(disposition.type === "pending" ? [requested] : [original, requested, ...resolution])}
      {open || long ? (
        <div className="workspace-actions">
          {open ? <>
            <LinkButton variant="text" disabled={!canEdit} onClick={onReplace}>Replace correction</LinkButton>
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
