// Verification evidence opens one saved check without changing the verdict it came from.
import React from "react";
import type { VerdictAddress, WorkspaceAddress } from "../../domain/journey";
import type { BuildVerificationList, VerificationReviewResult } from "../../types";
import { Button, Icon, Ledger, LedgerRow, Select, WorkspaceLink, WorkspaceStage } from "../../ui";
import { scenarioOutcome, verificationFlows, verificationHeading, verificationTime } from "./verification-model";

interface VerificationEvidenceProps {
  address: VerdictAddress;
  result: VerificationReviewResult;
  history: BuildVerificationList;
  currentResult?: VerdictAddress;
  onNavigate: (address: WorkspaceAddress) => void;
  onCheckAgain?: () => void;
  pending: boolean;
  error?: string;
}

// VerificationEvidenceView reads a selected report or its approval record.
export function VerificationEvidenceView({
  address, result, history, currentResult, onNavigate, onCheckAgain, pending, error,
}: VerificationEvidenceProps) {
  const verdict: VerdictAddress = { kind: "verdict", id: address.id, runID: address.runID };
  const approvalOnly = address.evidence?.kind === "approval";
  const observation = result.review.approval;
  const hasApproval = observation.state === "recorded" || observation.state === "unverified";
  return <WorkspaceStage layout="wide" view="verification-evidence">
    <div className="verification-evidence">
      <WorkspaceLink variant="quiet" address={verdict} onNavigate={onNavigate}>‹ Validate</WorkspaceLink>
      <header className="verification-heading">
        <h1>{approvalOnly ? "Verification and approval record" : "Verification evidence"}</h1>
        {approvalOnly || onCheckAgain === undefined ? null : <Button variant="secondary" disabled={pending} onClick={onCheckAgain}>
          Check again
        </Button>}
      </header>
      {error === undefined ? null : <p role="alert" className="workspace-error">{error}</p>}
      {approvalOnly ? <>
        <VerificationRecord result={result} />
        {result.state.type === "completed" && result.state.value.report.scenarios.length > 0 ?
          <section className="verification-record">
            <h2>Verification results</h2>
            <VerificationGroups result={result} onNavigate={onNavigate} />
          </section> : null}
        <WorkspaceLink variant="quiet" address={{ ...verdict, evidence: { kind: "runs", runID: address.runID } }} onNavigate={onNavigate}>
          See verification runs
        </WorkspaceLink>
      </> : <>
        {history.runs.length < 2 ? null : <label className="verification-run-picker">
          Verification run
          <Select
            aria-label="Verification run"
            value={result.run_id}
            options={history.runs.map((run) => ({
              value: run.run_id,
              label: `${verificationHeading(run)} · ${verificationTime(run.accepted_at)}${run.run_id === currentResult?.runID ? " · Current build" : ""}`,
            }))}
            onValueChange={(nextRunID) => onNavigate({
              ...verdict, evidence: { kind: "runs", runID: nextRunID },
            })}
          />
        </label>}
        {currentResult === undefined || currentResult.runID === result.run_id ? null : (() => {
          const currentRun = history.runs.find((run) => run.run_id === currentResult.runID);
          const sameCommit = currentRun?.candidate_commit === result.candidate_commit;
          return (
            <p className="verdict-current-banner">
              <span>
                {sameCommit
                  ? "Earlier verification run — Approve and merge on Validate uses the latest passed run."
                  : "Earlier run from an outdated commit — Approve and merge on Validate applies only to the current passed build."}
              </span>
              <WorkspaceLink variant="accent" address={currentResult} onNavigate={onNavigate}>
                Open current result <Icon name="arrow" />
              </WorkspaceLink>
            </p>
          );
        })()}
        <h2>{verificationHeading(result)}</h2>
        <p className="overview-status">Check started {verificationTime(result.accepted_at)}</p>
        {result.state.type === "not_completed" ? <p role="status">{result.state.value.summary}</p> : null}
        <VerificationGroups result={result} onNavigate={onNavigate} />
        <VerificationRecord result={result} />
        {hasApproval ? <WorkspaceLink variant="quiet" address={{ ...verdict, runID: result.run_id, evidence: { kind: "approval" } }} onNavigate={onNavigate}>
          Verification and approval record
        </WorkspaceLink> : null}
      </>}
    </div>
  </WorkspaceStage>;
}

// VerificationGroups shows reported scenarios under their recorded flows.
// In preview mode on a passing Verdict, it renders DDD's compact one-line-per-check
// checklist card so the primary decision stays visible above the fold.
export function VerificationGroups({ result, onNavigate, preview = false }: {
  result: VerificationReviewResult;
  onNavigate: (address: WorkspaceAddress) => void;
  preview?: boolean;
}) {
  let remaining = preview ? 6 : Infinity;
  const failure = result.state.type === "completed" && !result.state.value.report.passed;
  const groups = verificationFlows(result).flatMap((group) => {
    const selected = (preview ? group.scenarios.filter(({ scenario, explanation }) =>
      failure ? scenario.outcome !== "passed" : explanation !== undefined) : group.scenarios).slice(0, remaining);
    remaining -= selected.length;
    return selected.length === 0 ? [] : [{ ...group, scenarios: selected }];
  });
  if (groups.length === 0) return null;
  if (preview && !failure) {
    const previewChecks = groups.flatMap((group) => group.scenarios);
    return (
      <Ledger label="Passing verification checks">
        {previewChecks.map(({ scenario, explanation }) => (
          <LedgerRow key={scenario.id} icon="check" tone="ok">
            <span className="verdict-check-summary">{explanation ?? <code>{scenario.id}</code>}</span>
          </LedgerRow>
        ))}
      </Ledger>
    );
  }
  return <div className="verification-groups" data-preview={preview} data-passed={preview && !failure}>
    {groups.map((group) => <section key={group.key} className="verification-group">
      <h3>{group.address === undefined ? group.title : <WorkspaceLink address={group.address} onNavigate={onNavigate}>
        {group.title}
      </WorkspaceLink>}</h3>
      {result.agreements.length < 2 || group.changes.length === 0 ? null :
        <p>{group.changes.map((agreement) => agreement.summary).join(" · ")}</p>}
      <ul className="evidence-cases">
        {group.scenarios.map(({ scenario, explanation }) => {
          const problems = scenario.checks?.filter((check) => !check.passed).map((check) => check.diagnostic ?? check.name) ?? [];
          const reason = scenario.error ?? problems[0];
          const resultText = reason !== undefined ? reason : scenario.outcome === "passed" ? explanation
            : explanation === undefined ? undefined : `Test covers: ${explanation}`;
          return <li key={scenario.id} data-outcome={scenario.outcome}>
            <Icon name={scenario.outcome === "passed" ? "check" : scenario.outcome === "failed" ? "warn" : "info"} />
            <span className="highbay-visually-hidden">{scenarioOutcome(scenario)}</span>
            <div>
              <p>{resultText ?? <code>{scenario.id}</code>}</p>
              {preview || resultText === undefined ? null : <small>{scenario.id}</small>}
              {preview || reason === undefined || explanation === undefined ? null : <p>Test covers: {explanation}</p>}
              {preview ? null : problems.filter((problem) => problem !== reason).map((problem, index) =>
                <p key={index}>{problem}</p>)}
            </div>
          </li>;
        })}
      </ul>
    </section>)}
  </div>;
}

// VerificationRecord keeps the observed report's inputs separate from the
// optional saved approval and the receipt's staged release artifacts.
function VerificationRecord({ result }: { result: VerificationReviewResult }) {
  const { approval, binary_digests: digests } = result.review;
  const saved = approval.state === "recorded" ? approval : approval.state === "unverified" ? approval.approval : undefined;
  const completed = result.state.type === "completed" ? result.state.value : undefined;
  return <>
    {saved === undefined ? null : <section className="verification-record surface-card">
      <h2>Approval on record</h2>
      <p>Approved by {saved.approved_by}</p>
      {approval.state === "unverified" ? <p role="alert" className="workspace-error">{approval.reason}</p> : null}
    </section>}
    <section className="verification-record surface-card">
      <h2>What was verified</h2>
      <dl>
        <dt>Check</dt><dd><code>{result.run_id}</code></dd>
        <dt>Candidate commit</dt><dd><code>{result.candidate_commit}</code></dd>
        <dt>{result.test_source.source === "written_tests" ? "Tests commit" : "Evaluator commit"}</dt>
        <dd><code>{result.test_source.source === "written_tests" ? result.test_source.commit : result.suite_commit}</code></dd>
        {completed === undefined ? null : <>
          <dt>Environment</dt><dd>{completed.environment}</dd>
          <dt>Report digest</dt><dd><code>{completed.report.report_digest}</code></dd>
        </>}
      </dl>
    </section>
    {Object.keys(digests).length === 0 ? null : <section className="verification-record surface-card">
      <h2>Service binaries (SHA-256)</h2>
      <dl>{Object.entries(digests).map(([service, digest]) => <React.Fragment key={service}>
        <dt>{service}</dt><dd><code>{digest}</code></dd>
      </React.Fragment>)}</dl>
    </section>}
  </>;
}
