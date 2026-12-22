// Saved feedback stays visible after its outcome changes or a proposal opens.
import React from "react";
import type { BriefCorrection } from "../../types";
import { LinkButton } from "../../ui";

// BriefCorrectionReceipt shows the person's words and the actual disposition of the saved correction.
export function BriefCorrectionReceipt({ correction, canEdit, onReplace, onWithdraw }: {
  correction: BriefCorrection;
  canEdit: boolean;
  onReplace: () => void;
  onWithdraw: () => void;
}) {
  const disposition = correction.disposition;
  const open = disposition.type === "pending" || disposition.type === "clarification_requested";
  return (
    <div className="brief-correction-receipt">
      {disposition.type === "pending" ? null : <div><strong>Original wording</strong><p>{correction.original}</p></div>}
      <div><strong>Requested correction</strong><p data-brief-correction-words>{correction.text}</p></div>
      {(() => {
        switch (disposition.type) {
          case "pending":
            return <p className="stage-subtitle">Waiting for the Architect</p>;
          case "clarification_requested":
            return <p><strong>Needs clarification.</strong> {disposition.value.reason}</p>;
          case "already_covered":
            return <><p><strong>Already covered.</strong> {disposition.value.reason}</p><p>{disposition.value.wording}</p></>;
          case "reworded":
            return <p><strong>Updated to</strong> {disposition.value.wording}</p>;
          case "outcome_removed":
            return <p className="stage-subtitle">Outcome removed</p>;
          case "withdrawn":
            return <p className="stage-subtitle">Withdrawn</p>;
          case "replaced":
            return <p className="stage-subtitle">Replaced by a later correction</p>;
        }
      })()}
      {open ? (
        <div className="workspace-actions">
          <LinkButton variant="text" disabled={!canEdit} onClick={onReplace}>Replace correction</LinkButton>
          <LinkButton variant="text" disabled={!canEdit} onClick={onWithdraw}>Withdraw correction</LinkButton>
        </div>
      ) : null}
    </div>
  );
}
