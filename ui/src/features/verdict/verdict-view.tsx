// The verdict shows what the selected result proved and the actions it can accept.
import React, { useState } from "react";
import type { VerdictAddress, WorkspaceAddress } from "../../domain/journey";
import type { AgreedChangeSummary, MergedBranch, VerificationReviewResult, WorkspaceVerdict } from "../../types";
import { Button, ModalDialog, WorkspaceLink } from "../../ui";
import { VerificationGroups } from "./verification-evidence";
import { agreementAddress, verificationHeading, verificationTime } from "./verification-model";

// PreviousVerifiedResult contains the exact agreements on the earlier mergeable result.
export interface PreviousVerifiedResult {
  agreements: readonly AgreedChangeSummary[];
  branch: string;
  merge: () => void;
}

interface VerdictViewProps {
  address: VerdictAddress;
  result: VerificationReviewResult;
  currentNotice?: WorkspaceVerdict;
  merged?: MergedBranch;
  branch?: string;
  branchCommit?: string;
  nextProposal?: WorkspaceAddress;
  buildAddress?: WorkspaceAddress;
  previous?: PreviousVerifiedResult;
  composer: React.ReactNode;
  onNavigate: (address: WorkspaceAddress) => void;
  onMerge?: () => void;
  onTry?: () => void;
  onSetAside?: (agreement: AgreedChangeSummary) => void;
  pending: boolean;
  error?: string;
}

// VerdictView renders outcomes and uses the owner's observed approval to label its commit action.
export function VerdictView({
  address, result, currentNotice, merged, branch, branchCommit, nextProposal, buildAddress, previous, composer,
  onNavigate, onMerge, onTry, onSetAside, pending, error,
}: VerdictViewProps) {
  const [startingChange, setStartingChange] = useState(false);
  const [confirmPrevious, setConfirmPrevious] = useState<PreviousVerifiedResult>();
  const { approval, story_context: story } = result.review;
  const passed = result.state.type === "completed" && result.state.value.report.passed;
  const approvalSaved = approval.state === "recorded" || approval.state === "unverified";
  const checksOnly = passed && story.state === "recorded" && story.checked_services.length > 0 && story.changed_flow_keys.length === 0;
  const heading = merged !== undefined ? `Merged into ${merged.branch}`
    : approvalSaved ? onMerge === undefined ? "Approval on record" : "Approved. Merge pending."
    : checksOnly ? "Existing checks and tests passed" : verificationHeading(result);
  const evidence: VerdictAddress = { ...address, evidence: { kind: "runs", runID: result.run_id } };
  const approvalRecord: VerdictAddress = { ...address, evidence: { kind: "approval" } };
  const lateReview = currentNotice?.early_agreement_review;
  const lateFindings = lateReview?.late_findings.filter((finding) => finding.kind !== "reviewed") ?? [];
  const blocking = currentNotice?.blocking_defect_proposal;
  const waiting = blocking ?? currentNotice?.waiting_enhancement;
  const update: WorkspaceAddress | undefined = waiting === undefined ? undefined : {
    kind: "change", id: waiting.change_id, proposal: { revision: waiting.request_revision },
  };
  const agreements = merged?.merged_agreements ?? result.agreements;
  const checksSummary = !checksOnly || story.state !== "recorded" ? null : <section className="verification-record">
    <h2>What ran and passed</h2>
    <ul>{story.checked_services.map((service) => <li key={service}>{service} checks and tests</li>)}</ul>
    <VerificationGroups result={result} onNavigate={onNavigate} preview />
  </section>;
  return <main className="workspace-main verification-page" data-view="verdict">
    <section className="verification-result">
      <h1>{heading}</h1>
      {error === undefined ? null : <p className="workspace-error" role="alert">{error}</p>}
      {merged !== undefined ? <>
        <p>Project commit <code>{merged.head_commit.slice(0, 8)}</code></p>
        <p>Your local branch includes this result. Deployment is separate.</p>
        {checksSummary ?? (result.state.type === "completed" ?
          <p>{verificationHeading(result)} · {result.state.value.environment}</p> : null)}
        <div className="workspace-actions">
          {nextProposal !== undefined ? <WorkspaceLink address={nextProposal} onNavigate={onNavigate}>Review the next proposal</WorkspaceLink>
            : startingChange ? null : <Button variant="primary" onClick={() => setStartingChange(true)}>Start another change</Button>}
          {merged.design_doc_path === undefined ? null : <WorkspaceLink
            address={{ kind: "project-design", design: { kind: "document", file: merged.design_doc_path, section: "review-and-verification" } }}
            onNavigate={onNavigate}>Read merged design doc</WorkspaceLink>}
        </div>
        {nextProposal === undefined && startingChange ? composer : null}
      </> : <>
        <p>Check accepted {verificationTime(result.accepted_at)}</p>
        {result.state.type === "completed" ? <p>Environment · {result.state.value.environment}</p> : null}
        {result.state.type === "not_completed" ? <p role="status">{result.state.value.summary}</p> : null}
        {approvalSaved ? <>
          {approval.state === "unverified" ? <p role="alert">{approval.reason}</p> : onMerge === undefined ? null : <p>Your approval is saved.</p>}
          <WorkspaceLink address={approvalRecord} onNavigate={onNavigate}>Verification and approval record</WorkspaceLink>
        </> : <>
          {checksSummary === null ? <VerificationGroups result={result} onNavigate={onNavigate} preview /> : <>
            <p>Highbay ran the existing checks agreed for this build.</p>
            {checksSummary}
            <section className="verification-record">
              <h2>What is still uncertain</h2>
              <p>The design records no changes to the flows. The passing results cover the cases these tests exercise.</p>
            </section>
          </>}
          <WorkspaceLink address={evidence} onNavigate={onNavigate}>See verification evidence</WorkspaceLink>
        </>}
        {lateReview === undefined ? null : <section className="verification-record" aria-labelledby="review-after-agreement-title">
          <h2 id="review-after-agreement-title">Review after agreement</h2>
          {!lateReview.reported ? <p>The independent review has yet to report on the design you agreed to.</p>
            : lateFindings.length === 0 ? <p>The independent review finished after you agreed and reported no issues.</p>
              : <ul aria-label="Issues reported after agreement">
                {lateFindings.map((finding) => <li key={finding.id}><strong>{finding.title}</strong><p>{finding.skeptic_view}</p></li>)}
              </ul>}
        </section>}
        {approval.state === "blocked" && passed && blocking === undefined ? <p role="status">{approval.reason}</p> : null}
        {update === undefined ? null : <section className="verification-update">
          <h2>{blocking === undefined ? "An update is waiting" : "A fix needs review"}</h2>
          {blocking !== undefined && approval.state === "blocked" ? <p role="status">{approval.reason}</p> :
            blocking === undefined && onMerge !== undefined ? <p>You can merge this result while the update waits for review.</p> : null}
          <WorkspaceLink address={update} onNavigate={onNavigate}>Read the update</WorkspaceLink>
        </section>}
        {onMerge === undefined && onTry === undefined && previous === undefined && buildAddress === undefined ? null :
          <div className="workspace-actions">
            {onMerge === undefined ? null : <>
              <Button variant="primary" disabled={pending} onClick={onMerge}>{approvalSaved ? "Merge" : "Approve and merge"}</Button>
              {branch === undefined ? null : <span className="verification-destination">
                Merge into local <code>{branch}</code>{!approvalSaved || branchCommit === undefined ? null : <> at <code>{branchCommit.slice(0, 8)}</code></>}
                <small>Deployment is separate.</small>
              </span>}
            </>}
            {previous === undefined ? null : <Button variant="secondary" disabled={pending} onClick={() => setConfirmPrevious(previous)}>
              Merge last verified result
            </Button>}
            {onTry === undefined ? null : <Button variant="secondary" onClick={onTry}>Try it first</Button>}
            {buildAddress === undefined || onMerge !== undefined ? null :
              <WorkspaceLink address={buildAddress} onNavigate={onNavigate}>Open current build</WorkspaceLink>}
          </div>}
      </>}
    </section>
    <aside className="verification-agreements">
      <h2>{agreements.length === 1 ? "What you agreed to" : "Included in this result"}</h2>
      <ul>{agreements.map((agreement) => <li key={JSON.stringify([agreement.change_id, agreement.request_revision])}>
        <WorkspaceLink address={agreementAddress(agreement)} onNavigate={onNavigate}>{agreement.summary}</WorkspaceLink>
        {onSetAside === undefined ? null : <Button variant="ghost" disabled={pending}
          aria-label={`Set aside ${agreement.summary}`} onClick={() => onSetAside(agreement)}>
          Set aside
        </Button>}
      </li>)}</ul>
    </aside>
    <ModalDialog id="verification-merge-earlier" open={confirmPrevious !== undefined} title="Merge the last verified result?"
      onClose={() => setConfirmPrevious(undefined)} footer={<>
        <Button variant="secondary" onClick={() => setConfirmPrevious(undefined)}>Cancel</Button>
        <Button variant="primary" disabled={pending} onClick={() => {
          const merge = confirmPrevious?.merge;
          setConfirmPrevious(undefined);
          merge?.();
        }}>Merge verified result</Button>
      </>}>
      {confirmPrevious === undefined ? null : <>
        <p>These changes will merge into <code>{confirmPrevious.branch}</code>. Later agreements stay available for the next build.</p>
        <ul>{confirmPrevious.agreements.map((agreement) => <li key={JSON.stringify([agreement.change_id, agreement.request_revision])}>
          {agreement.summary}
        </li>)}</ul>
      </>}
    </ModalDialog>
  </main>;
}
