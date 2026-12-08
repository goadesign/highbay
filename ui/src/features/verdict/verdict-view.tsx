// The verdict shows what the selected result proved and the actions it can accept.
import React, { useState } from "react";
import type { VerdictAddress, WorkspaceAddress } from "../../domain/journey";
import type { AgreedChangeSummary, MergedBranch, VerificationReviewResult, WorkspaceVerdict } from "../../types";
import { Button, Icon, Ledger, LedgerRow, ModalDialog, StageLead, StageRail, WorkspaceLink, WorkspaceStage } from "../../ui";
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
  repairing?: boolean;
  activity?: React.ReactNode;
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
  address, result, currentNotice, merged, branch, branchCommit, nextProposal, buildAddress, repairing = false,
  activity, previous, composer, onNavigate, onMerge, onTry, onSetAside, pending, error,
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
    <h2 className="stage-eyebrow">What ran and passed</h2>
    <Ledger label="Checked services">
      {story.checked_services.map((service) => <LedgerRow key={service} icon="check" tone="ok">{service} checks and tests</LedgerRow>)}
    </Ledger>
    <VerificationGroups result={result} onNavigate={onNavigate} preview />
  </section>;
  return <WorkspaceStage layout="split" view="verdict">
    <StageLead>
      <h1>{heading}</h1>
      {error === undefined ? null : <p className="workspace-error" role="alert">{error}</p>}
      {merged !== undefined ? <>
        <div className="surface-card">
          <p>Merged into <code>{merged.branch}</code> · commit <code>{merged.head_commit.slice(0, 8)}</code>. Merging deploys nothing.</p>
          {checksSummary ?? (result.state.type === "completed" ?
            <p className="overview-status">{verificationHeading(result)} · {result.state.value.environment}</p> : null)}
        </div>
        <div className="workspace-actions">
          {nextProposal !== undefined ? <WorkspaceLink variant="primary" address={nextProposal} onNavigate={onNavigate}>Review the next proposal</WorkspaceLink>
            : startingChange ? null : <Button variant="primary" onClick={() => setStartingChange(true)}>Start another change</Button>}
          {merged.design_doc_path === undefined ? null : <WorkspaceLink variant="quiet"
            address={{ kind: "project-design", design: { kind: "document", file: merged.design_doc_path, section: "review-and-verification" } }}
            onNavigate={onNavigate}>Read merged design doc <Icon name="arrow" /></WorkspaceLink>}
        </div>
        {nextProposal === undefined && startingChange ? composer : null}
      </> : <>
        {result.state.type === "not_completed" ? <p role="status">{result.state.value.summary}</p> : null}
        {approvalSaved ? <>
          {approval.state === "unverified" ? <p role="alert" className="workspace-error">{approval.reason}</p> : onMerge === undefined ? null : <p>Your approval is saved.</p>}
          <WorkspaceLink variant="quiet" address={approvalRecord} onNavigate={onNavigate}>Verification and approval record</WorkspaceLink>
        </> : <>
          <div className="verdict-results-card">
            {checksSummary === null ? <VerificationGroups result={result} onNavigate={onNavigate} preview /> : <>
              <p className="stage-subtitle">Highbay ran the existing package and scenario suites on this build. No new test cases were added.</p>
              {checksSummary}
            </>}
            <div className="verdict-evidence-foot">
              <WorkspaceLink variant="accent" address={evidence} onNavigate={onNavigate}>
                See verification evidence <Icon name="chevron" />
              </WorkspaceLink>
            </div>
          </div>
          {activity}
          {result.state.type === "completed" || checksOnly ? (
            <section className="verification-record">
              <h2 className="stage-eyebrow">What is still uncertain</h2>
              <Ledger label="What is still uncertain">
                {result.state.type === "completed" ? (
                  <LedgerRow icon="info">
                    <strong>{formatVerificationEnvironment(result.state.value.environment)}</strong>
                  </LedgerRow>
                ) : null}
                {checksOnly ? (
                  <LedgerRow icon="info">
                    <p>“No change to what users see” is the Architect’s assessment. The passing results apply only to the cases the existing tests cover.</p>
                  </LedgerRow>
                ) : null}
              </Ledger>
            </section>
          ) : null}
        </>}
        {lateReview === undefined ? null : <section className="verification-record" aria-labelledby="review-after-agreement-title">
          <h2 id="review-after-agreement-title" className="stage-eyebrow">Review after agreement</h2>
          {!lateReview.reported ? (
            <Ledger label="Review after agreement"><LedgerRow icon="info"><p>The independent review has yet to report on the design you agreed to.</p></LedgerRow></Ledger>
          ) : lateFindings.length === 0 ? (
            <Ledger label="Review after agreement"><LedgerRow icon="check" tone="ok"><p>The independent review finished after you agreed and reported no issues.</p></LedgerRow></Ledger>
          ) : (
            <Ledger label="Issues reported after agreement">
              {lateFindings.map((finding) => (
                <LedgerRow key={finding.id} icon="warn" tone="warn">
                  <strong>{finding.title}</strong>
                  <p>{finding.skeptic_view}</p>
                </LedgerRow>
              ))}
            </Ledger>
          )}
        </section>}
        {approval.state === "blocked" && passed && blocking === undefined ? <p role="status">{approval.reason}</p> : null}
        {update === undefined ? null : <section className="verification-update">
          <h2>{blocking === undefined ? "An update is waiting" : "A fix needs review"}</h2>
          {blocking !== undefined && approval.state === "blocked" ? <p role="status">{approval.reason}</p> :
            blocking === undefined && onMerge !== undefined ? <p>You can merge this result while the update waits for review.</p> : null}
          <WorkspaceLink variant="accent" address={update} onNavigate={onNavigate}>Read the update</WorkspaceLink>
        </section>}
        {onMerge === undefined && onTry === undefined && previous === undefined && buildAddress === undefined ? null :
          <div className="verdict-decide">
            <div className="workspace-actions">
              {onMerge === undefined ? null : <>
                <Button variant="primary" disabled={pending} onClick={onMerge}>{approvalSaved ? "Merge" : "Approve and merge"}</Button>
                {branch === undefined ? null : <span className="verification-destination">
                  Merges this result into the checked-out branch (<code>{branch}</code>){!approvalSaved || branchCommit === undefined ? null : <> at <code>{branchCommit.slice(0, 8)}</code></>}.
                  <small>Merging deploys nothing.</small>
                </span>}
              </>}
              {previous === undefined ? null : <Button variant="secondary" disabled={pending} onClick={() => setConfirmPrevious(previous)}>
                Merge last verified result
              </Button>}
              {onTry === undefined ? null : <Button variant="secondary" onClick={onTry}>Try it first</Button>}
              {buildAddress === undefined || onMerge !== undefined ? null :
                <WorkspaceLink variant="accent" address={buildAddress} onNavigate={onNavigate}>
                  Open current build <Icon name="arrow" />
                </WorkspaceLink>}
            </div>
            {onMerge !== undefined && !approvalSaved ? (
              <p className="verdict-reassurance">Not ready to approve? The result stays here. Nothing happens until you do.</p>
            ) : null}
          </div>}
      </>}
    </StageLead>
    <StageRail title={repairing ? "What happens next" : agreements.length === 1 ? "What you agreed to" : "Included in this result"}>
      {repairing ? (
        <ul className="verdict-next-steps" aria-label="What happens next">
          <li>Builders repair the failing services.</li>
          <li>{result.state.type === "completed" && result.state.value.report.counts.required > 1
            ? `Highbay re-runs all ${result.state.value.report.counts.required} tests.`
            : "Highbay re-runs all tests."}</li>
          <li>This failed result stays on record for comparison.</li>
        </ul>
      ) : null}
      <div className="verification-agreements" data-separated={repairing || undefined}>
        <ul>{agreements.map((agreement) => <li key={JSON.stringify([agreement.change_id, agreement.request_revision])}>
          <WorkspaceLink address={agreementAddress(agreement)} onNavigate={onNavigate}>{agreement.summary}</WorkspaceLink>
          {onSetAside === undefined ? null : <Button variant="ghost" disabled={pending}
            aria-label={`Set aside ${agreement.summary}`} onClick={() => onSetAside(agreement)}>
            Set aside
          </Button>}
        </li>)}</ul>
        <p className="verdict-stamp">Check started {verificationTime(result.accepted_at)}</p>
      </div>
    </StageRail>
    <ModalDialog id="verification-merge-earlier" open={confirmPrevious !== undefined}
      title={confirmPrevious === undefined
        ? "Merge the last verified result?"
        : `Merge the verified result for ${new Intl.ListFormat("en").format(confirmPrevious.agreements.map((item) => `“${item.summary}”`))}?`}
      onClose={() => setConfirmPrevious(undefined)} footer={<>
        <Button variant="secondary" onClick={() => setConfirmPrevious(undefined)}>Cancel</Button>
        <Button variant="primary" disabled={pending} onClick={() => {
          const merge = confirmPrevious?.merge;
          setConfirmPrevious(undefined);
          merge?.();
        }}>Merge verified result</Button>
      </>}>
      {confirmPrevious === undefined ? null : <>
        <p>Merges the verified result into the checked-out branch (<code>{confirmPrevious.branch}</code>). Newer changes are refreshed against the merged project before building.</p>
        <ul>{confirmPrevious.agreements.map((agreement) => <li key={JSON.stringify([agreement.change_id, agreement.request_revision])}>
          {agreement.summary}
        </li>)}</ul>
      </>}
    </ModalDialog>
  </WorkspaceStage>;
}

// formatVerificationEnvironment translates internal suite tokens into plain user-facing descriptions.
function formatVerificationEnvironment(environment: string): string {
  const trimmed = environment.trim();
  switch (trimmed) {
    case "sim":
    case "simulation":
    case "test":
      return "Environment: simulated dependencies";
    case "scripted-model":
      return "Environment: simulated model responses";
    default:
      return `Environment: ${trimmed}`;
  }
}
