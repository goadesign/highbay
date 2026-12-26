// The same independent review record opens beside the proposal or its Architecture tab.
import React from "react";
import { LinkButton, renderMessageMarkdown } from "../../ui";
import type { StudioSnapshot } from "../../types";

// ReviewRecordContent lists the Skeptic's findings for one proposal snapshot:
// fixes already rechecked, findings still open, findings linked to questions,
// findings kept as designed, and findings being repaired. It renders in the
// proposal rail and over Architecture. onOpenLinkedQuestion closes the pane
// and opens the question associated with the finding.
export function ReviewRecordContent({ snapshot, onOpenLinkedQuestion }: {
  snapshot: StudioSnapshot;
  onOpenLinkedQuestion: (key: string | undefined) => void;
}) {
  const findings = snapshot.skeptic_findings;
  const repairIDs = new Set(snapshot.agreement?.blockers
    .filter((item) => item.kind === "defect").map((item) => item.target_key));
  const reviewObservations = findings.filter((item) => item.kind === "reviewed");
  const linkedFindings = findings.filter((item) => item.addressed_by_decision_key !== undefined);
  const fixFindings = findings.filter((item) => item.addressed_by_decision_key === undefined
    && !repairIDs.has(item.id) && item.rechecks.at(-1)?.outcome === "passed");
  const repairFindings = findings.filter((item) => repairIDs.has(item.id));
  const keptFindings = findings.filter((item) => item.addressed_by_decision_key === undefined
    && !repairIDs.has(item.id) && item.kept_as_designed !== undefined
    && item.rechecks.at(-1)?.outcome !== "passed");
  const openFindings = findings.filter((item) => item.kind !== "reviewed" && item.addressed_by_decision_key === undefined
    && !repairIDs.has(item.id) && item.kept_as_designed === undefined
    && item.rechecks.at(-1)?.outcome !== "passed");
  const reviewHead = (item: typeof findings[number]) => <>
    <h3>{item.title}</h3>
    {renderMessageMarkdown(item.skeptic_view, { softBreak: "space" })}
  </>;
  return (
    <>
      {findings.length > 0 ? null : (
        <p className="dp-lead">
          {snapshot.skeptic_status === "reviewed" || snapshot.skeptic_status === "same_model_family"
            ? "The Skeptic reviewed this proposal and found no issues."
            : "The Skeptic hasn’t reported on this proposal yet."}
        </p>
      )}
      {fixFindings.length === 0 ? null : <>
        <p className="dp-group">
          {fixFindings.length} review {fixFindings.length === 1 ? "fix" : "fixes"}
        </p>
        {fixFindings.map((item) => (
          <article className="dp-entry" key={item.id}>
            {reviewHead(item)}
            {item.rechecks.map((check, index) => (
              <p className="dp-now" key={index}>
                <b>{check.outcome === "passed" ? "Now" : "Recheck failed"}</b>
                {renderMessageMarkdown(check.observation, { softBreak: "space" })}
              </p>
            ))}
            {item.kept_as_designed === undefined ? null : (
              <p className="dp-note">{renderMessageMarkdown(item.kept_as_designed.reason, { softBreak: "space" })}</p>
            )}
          </article>
        ))}
      </>}
      {openFindings.length === 0 ? null : <>
        <p className="dp-group">Open findings</p>
        {openFindings.map((item) => (
          <article className="dp-entry" key={item.id}>{reviewHead(item)}</article>
        ))}
      </>}
      {reviewObservations.length === 0 ? null : <>
        <p className="dp-group">Review observations</p>
        {reviewObservations.map((item) => (
          <article className="dp-entry" key={item.id}>{reviewHead(item)}</article>
        ))}
      </>}
      {linkedFindings.length === 0 ? null : <>
        <p className="dp-group">Linked questions</p>
        {linkedFindings.map((item) => (
          <article className="dp-entry" key={item.id}>
            {reviewHead(item)}
            {item.kept_as_designed === undefined ? null : (
              <p className="dp-note">{renderMessageMarkdown(item.kept_as_designed.reason, { softBreak: "space" })}</p>
            )}
            <div className="dp-actions">
              <LinkButton variant="text" onClick={() => onOpenLinkedQuestion(item.addressed_by_decision_key)}>Open the linked question</LinkButton>
            </div>
          </article>
        ))}
      </>}
      {keptFindings.length === 0 ? null : <>
        <p className="dp-group">Kept as designed</p>
        {keptFindings.map((item) => (
          <article className="dp-entry" key={item.id}>
            {reviewHead(item)}
            <p className="dp-note">{renderMessageMarkdown(item.kept_as_designed?.reason ?? "", { softBreak: "space" })}</p>
          </article>
        ))}
      </>}
      {repairFindings.length === 0 ? null : <>
        <p className="dp-group">Being addressed</p>
        {repairFindings.map((item) => (
          <article className="dp-entry" key={item.id}>
            {reviewHead(item)}
            <p>
              {snapshot.defects_to_recheck.includes(item.id)
                ? "Waiting for the Skeptic to recheck the repair."
                : "The Architect is revising this part of the design."}
            </p>
          </article>
        ))}
      </>}
    </>
  );
}

// reviewRecordSubtitle identifies the earlier observations while a fresh review is owed.
export function reviewRecordSubtitle(snapshot: StudioSnapshot): string | undefined {
  if (snapshot.skeptic_findings.length === 0) return undefined;
  return snapshot.skeptic_status === "reviewed" || snapshot.skeptic_status === "same_model_family"
    ? "Reviewed by the Skeptic" : "Earlier review record";
}
