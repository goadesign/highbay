// The verdict reports the verified build and any review received after agreement.
import React from "react";
import type { WorkspaceAddress } from "../../domain/journey";
import type { WorkspaceVerdict } from "../../types";
import { Icon, WorkspaceLink } from "../../ui";

// VerdictView shows the saved review on the agreement this build verified.
export function VerdictView({ verdict, nextProposal, onNavigate }: {
  verdict: WorkspaceVerdict;
  nextProposal?: WorkspaceAddress;
  onNavigate: (address: WorkspaceAddress) => void;
}) {
  const review = verdict.early_agreement_review;
  const issues = review?.late_findings.filter((item) => item.kind === "defect" || item.kind === "needs_decision") ?? [];
  return (
    <main className="workspace-main workspace-project">
      <h1>Verification passed.</h1>
      {review === undefined ? null : (
        <section aria-labelledby="review-after-agreement-title">
          <h2 id="review-after-agreement-title">Review after agreement</h2>
          {!review.reported ? <p>The independent review has yet to report on the design you agreed to.</p> :
            issues.length === 0 ? <p>The independent review finished after you agreed and reported no issues.</p> : (
              <>
                <p>A review reported {issues.length} {issues.length === 1 ? "issue" : "issues"} after you agreed.</p>
                <ul aria-label="Issues reported after agreement">
                  {issues.map((issue) => (
                    <li key={issue.id}>
                      <strong>{issue.title}</strong>
                      <p>{issue.skeptic_view}</p>
                    </li>
                  ))}
                </ul>
              </>
            )}
        </section>
      )}
      {nextProposal === undefined ? null : (
        <WorkspaceLink address={nextProposal} onNavigate={onNavigate}>
          Read the new proposal <Icon name="arrow" />
        </WorkspaceLink>
      )}
      <WorkspaceLink address={{
        kind: "change", id: verdict.change_id, proposal: { revision: verdict.request_revision },
      }} onNavigate={onNavigate}>
        Read the original brief <Icon name="arrow" />
      </WorkspaceLink>
    </main>
  );
}
