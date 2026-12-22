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

// BriefCorrectionReceipt shows the person's words and the actual disposition of the saved correction.
export function BriefCorrectionReceipt({ correction, canEdit, onReplace, onWithdraw }: {
  correction: BriefCorrection;
  canEdit: boolean;
  onReplace: () => void;
  onWithdraw: () => void;
}) {
  const labelID = useId();
  const [reading, setReading] = useState(false);
  const disposition = correction.disposition;
  const open = disposition.type === "pending" || disposition.type === "clarification_requested";
  const subject = correction.subject.target;
  const title = subject.type === "scope" ? "System scope correction" : `Outcome ${subject.value.number} correction`;
  const original = { label: "Original wording", words: correction.original };
  const wording: { label: string; words: string; requested?: boolean }[] = [
    { label: "Requested correction", words: correction.text, requested: true },
    ...(disposition.type === "clarification_requested"
      ? [{ label: "What the Architect needs clarified", words: disposition.value.reason }] : []),
    ...(disposition.type === "already_covered"
      ? [{ label: "Explanation", words: disposition.value.reason }, { label: "Current wording", words: disposition.value.wording }] : []),
    ...(disposition.type === "reworded" ? [{ label: "Updated to", words: disposition.value.wording }] : []),
  ];
  const allWording = [original, ...wording];
  const long = allWording.reduce((length, field) => length + field.words.length, 0) > 240 ||
    allWording.some(({ words }) => words.split(/\r?\n/).length > 4);
  const clarification = long && disposition.type === "clarification_requested" &&
    disposition.value.reason.length <= 160 && !disposition.value.reason.includes("\n") ? disposition.value.reason : undefined;
  const showWording = (fields: typeof wording) => fields.map(({ label, words, requested }) => (
    <div className="brief-correction-words" key={label}>
      <strong>{label}</strong>
      <p data-brief-correction-words={requested}>{words}</p>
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
      <p id={labelID + "-status"}>{correctionStatus[disposition.type]}{clarification === undefined ? null : `. ${clarification}`}</p>
      {long ? null : showWording(disposition.type === "pending" ? wording : allWording)}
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
        {showWording(allWording)}
      </ModalDialog> : null}
    </div>
  );
}
