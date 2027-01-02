// Verification evidence renders inside the Validate "Evidence & runs" tab
// without leaving the originating verdict context.
import React, { useEffect, useRef, useState } from "react";
import { flowTitleQualifiers } from "../../domain/flow-titles";
import type { VerdictAddress, WorkspaceAddress } from "../../domain/journey";
import { verificationScenarioBadgeVariant } from "../../domain/roles";
import { readVerificationReplyDraftKeys, verificationReplyDraftKey } from "../../domain/verification-reply-drafts";
import type { BuildVerificationList, VerificationCheckLocation, VerificationReviewResult, VerificationScenario } from "../../types";
import {
  Badge, CopyRecoveryDialog, Icon, Ledger, LedgerRow, LinkButton,
  Select, WorkspaceLink, WorkspaceWriteButton, canFocusCopyRecovery, writeClipboardText,
} from "../../ui";
import type { WorkspaceActionAvailability } from "../../workspace-route";
import { EvidenceReply } from "./evidence-reply";
import {
  earlierRunBannerText, formatVerificationEnvironment, scenarioOutcome,
  verificationAgreedFlows, verificationFlows, verificationHeading, verificationTime,
} from "./verification-model";

import type { VerdictReplyRecovery } from "../../workspace-verdict-actions";

export interface VerificationEvidencePanelProps {
  address: VerdictAddress;
  result: VerificationReviewResult;
  originRunID?: string;
  history: BuildVerificationList;
  currentResult?: VerdictAddress;
  replyDraftScope?: string;
  onNavigate: (address: WorkspaceAddress) => void;
  onCheckAgain?: () => void;
  availability: WorkspaceActionAvailability;
  pending: boolean;
  replyPhase?: VerdictReplyRecovery["phase"];
  error?: string;
}

// CheckAgainButton starts verification again for the current build through
// the caller's handler. Evidence & runs and the unreadable-history notice
// on the Overview share this one control — its label and pending state are
// not copied — so the action the notice promises is the button itself.
export function CheckAgainButton({ onCheckAgain, availability, pending, currentRunID, resultRunID, replyPhase }: {
  onCheckAgain: () => void;
  // availability is the workspace's action availability; pending is the
  // person's own outstanding check or merge request. A reconnect or that
  // request keeps focus here and runs nothing.
  availability: WorkspaceActionAvailability;
  pending: boolean;
  currentRunID?: string;
  resultRunID?: string;
  replyPhase?: VerificationEvidencePanelProps["replyPhase"];
}) {
  return (
    <WorkspaceWriteButton variant={replyPhase === "missing" ? "primary" : "secondary"} data-verdict-reply-trigger="verify"
      aria-disabled={replyPhase !== undefined && replyPhase !== "missing" || undefined}
      availability={availability} busy={pending} onClick={onCheckAgain}>
      {pending ? "Starting check…" : currentRunID !== undefined && resultRunID !== undefined && currentRunID !== resultRunID ? "Check current build" : "Check again"}
    </WorkspaceWriteButton>
  );
}

// VerificationEvidencePanel reads the selected verification run, run history
// picker, binary digests, and any saved approval record inside Validate.
export function VerificationEvidencePanel({
  address, result, originRunID, history, currentResult, replyDraftScope: scope, onNavigate, onCheckAgain, availability, pending, replyPhase, error,
}: VerificationEvidencePanelProps) {
  const verdictBase: VerdictAddress = { kind: "verdict", id: address.id, runID: address.runID };
  const matchesPageHeader = originRunID !== undefined && originRunID === result.run_id;
  const [replyLookup, setReplyLookup] = useState<{
    scope: string;
    keysByRun: ReadonlyMap<string, ReadonlySet<string>>;
    error?: string;
  }>();
  useEffect(() => {
    if (scope === undefined) return;
    let active = true;
    const runs = new Set([result.run_id, ...history.runs.map((run) => run.run_id)]);
    void readVerificationReplyDraftKeys(scope, runs).then((keysByRun) => {
      if (active) setReplyLookup({ scope, keysByRun });
    }, () => {
      if (active) setReplyLookup({ scope, keysByRun: new Map(), error: "This browser couldn’t look for saved replies." });
    });
    return () => { active = false; };
  }, [scope, result.run_id, history.runs]);
  const recovery = replyLookup?.scope === scope ? replyLookup : undefined;
  const replyKeys = recovery?.keysByRun.get(result.run_id);
  const missing = result.state.type === "completed" ? result.state.value.missing_required_tests : [];
  const flows = missing.length > 0 ? verificationAgreedFlows(result) : [];
  // A failed report lists its failed cases first: Builders repair them before
  // the missing tests can pass.
  const reportFailed = result.state.type === "completed" && !result.state.value.report.passed;
  const missingTests = missing.length === 0 ? null : (
    <div className="verification-groups" aria-label="Missing required tests">
      {missing.map((test) => {
        const flow = flows.find((item) => item.story === test.story && item.flowKey === test.flow_key);
        return (
          <section key={JSON.stringify([test.story, test.flow_key])} className="verification-group">
            <div className="evidence-case-row">
              <span className="evidence-case-icon" data-outcome="failed" aria-hidden="true"><Icon name="close" /></span>
              <div className="evidence-case-line">
                <div className="evidence-group-head">
                  <h3>{flow === undefined ? test.flow_key : (
                    <WorkspaceLink address={flow.address} onNavigate={onNavigate}>{flow.title}</WorkspaceLink>
                  )}</h3>
                  <span className="evidence-group-story">{test.story}</span>
                </div>
                <span className="evidence-case-meta"><Badge variant="destructive">No test ran</Badge></span>
              </div>
            </div>
          </section>
        );
      })}
    </div>
  );

  function changeReplyAvailability(key: string, available: boolean) {
    setReplyLookup((current) => {
      if (current === undefined || current.scope !== scope) return current;
      const keysByRun = new Map(current.keysByRun);
      const keys = new Set(keysByRun.get(result.run_id));
      if (available) keys.add(key);
      else keys.delete(key);
      if (keys.size === 0) keysByRun.delete(result.run_id);
      else keysByRun.set(result.run_id, keys);
      return { ...current, keysByRun };
    });
  }

  return (
    <div className="verification-evidence">
      <div className="verification-evidence-toolbar">
        {history.runs.length < 2 ? null : (
          <label className="verification-run-picker">
            Verification run
            <Select
              aria-label="Verification run"
              value={result.run_id}
              options={history.runs.map((run) => ({
                value: run.run_id,
                label: `${verificationHeading(run)} · ${verificationTime(run.accepted_at)}${run.run_id === currentResult?.runID ? " · Current build" : ""}` +
                  (recovery?.keysByRun.has(run.run_id) ? " · Saved reply" : ""),
              }))}
              onValueChange={(nextRunID) => onNavigate({
                ...verdictBase,
                tab: "evidence",
                evidenceRunID: nextRunID === address.runID ? undefined : nextRunID,
              })}
            />
          </label>
        )}
        {onCheckAgain === undefined ? null : (
          <CheckAgainButton onCheckAgain={onCheckAgain} availability={availability} pending={pending}
            currentRunID={currentResult?.runID} resultRunID={result.run_id} replyPhase={replyPhase} />
        )}
        <CopyTechnicalDetails key={result.run_id} result={result} />
      </div>
      {error === undefined ? null : <p role="alert" className="workspace-error">{error}</p>}
      {recovery?.error === undefined ? null : <p role="status">{recovery.error}</p>}
      {currentResult === undefined || currentResult.runID === result.run_id ? null : (() => {
        const currentRun = history.runs.find((run) => run.run_id === currentResult.runID);
        return (
          <p className="verdict-current-banner">
            <span>{earlierRunBannerText(result, currentRun)}</span>
            <WorkspaceLink variant="accent" address={currentResult} onNavigate={onNavigate}>
              Open current result <Icon name="arrow" />
            </WorkspaceLink>
          </p>
        );
      })()}
      {!matchesPageHeader || history.runs.length < 2 ? (
        <div className="verification-evidence-summary">
          {matchesPageHeader ? null : <h2>{verificationHeading(result)}</h2>}
          {history.runs.length < 2 ? <p className="overview-status">Check started {verificationTime(result.accepted_at)}</p> : null}
        </div>
      ) : null}
      {history.unreadable_runs.length === 0 ? null : (
        <Ledger label="Saved runs of this build that couldn't be read">
          {history.unreadable_runs.map((run) => (
            <LedgerRow key={run.run_id} icon="info">
              <span>
                This run couldn't be read
                {run.accepted_at === undefined ? "" : ` · ${verificationTime(run.accepted_at)}`}
              </span>
            </LedgerRow>
          ))}
        </Ledger>
      )}
      {result.state.type === "not_completed" ? <p role="status">{result.state.value.summary}</p> : null}
      {reportFailed ? null : missingTests}
      <VerificationGroups result={result} onNavigate={onNavigate}
        selectedCheck={address.checkLink?.kind === "check" ? address.checkLink.location : undefined}
        savedReplies={scope === undefined || recovery === undefined ? undefined : {
          scope, keys: replyKeys, onAvailabilityChange: changeReplyAvailability,
        }} />
      {reportFailed ? missingTests : null}
      <VerificationRecord result={result} />
    </div>
  );
}

// VerificationGroups shows reported scenarios under their recorded flows.
// In preview mode on a passing Verdict, it renders DDD's compact one-line-per-check
// checklist card so the primary decision stays visible above the fold.
export function VerificationGroups({ result, onNavigate, preview: layout, selectedCheck, savedReplies }: {
  result: VerificationReviewResult;
  onNavigate: (address: WorkspaceAddress) => void;
  preview?: { kind: "inline" } | { kind: "section"; heading?: React.ReactNode };
  selectedCheck?: VerificationCheckLocation;
  savedReplies?: { scope: string; keys?: ReadonlySet<string>; onAvailabilityChange: (key: string, available: boolean) => void };
}) {
  const selectedLine = useRef<HTMLParagraphElement | null>(null);
  useEffect(() => {
    const line = selectedLine.current;
    line?.focus({ preventScroll: true });
    line?.scrollIntoView({ block: "center", behavior: "instant" });
  }, [result.run_id, selectedCheck?.scenario_id, selectedCheck?.check_index]);
  const preview = layout !== undefined;
  let remaining = preview ? 6 : Infinity;
  const failure = result.state.type === "completed" && !result.state.value.report.passed;
  const missingRequiredTests = result.state.type === "completed" &&
    result.state.value.missing_required_tests.length > 0;
  const recorded = verificationFlows(result);
  const flows = recorded.filter((group): group is typeof group & { flowKey: string; story: string } =>
    group.flowKey !== undefined && group.story !== undefined);
  const qualifiers: ReadonlyMap<(typeof recorded)[number], string> = flowTitleQualifiers(flows, (flow) => flow.flowKey);
  const groups = recorded.flatMap((group) => {
    const selected = (preview ? group.scenarios.filter(({ scenario, explanation }) =>
      failure ? scenario.outcome !== "passed" : missingRequiredTests || explanation !== undefined) : group.scenarios).slice(0, remaining);
    remaining -= selected.length;
    return selected.length === 0 ? [] : [{ group, scenarios: selected }];
  });
  if (groups.length === 0) return null;
  const renderPreviewSection = (content: React.ReactNode) => layout?.kind === "section" ? (
    <section className="verification-record">
      {layout.heading}
      {content}
    </section>
  ) : content;
  if (preview && !failure) {
    const previewChecks = groups.flatMap((group) => group.scenarios);
    return renderPreviewSection(
      <Ledger label="Passing verification checks">
        {previewChecks.map(({ scenario, explanation }) => (
          <LedgerRow key={scenario.id} icon="check" tone="ok">
            <span className="verdict-check-summary">{explanation ?? scenarioOutcome(scenario)}</span>
          </LedgerRow>
        ))}
      </Ledger>
    );
  }
  const distinctStories = new Set(groups.map(({ group }) => group.story).filter((story): story is string => story !== undefined && story !== ""));
  const showStoryOnGroup = distinctStories.size > 1;
  function renderCheck(scenario: VerificationScenario, check: { index: number; text: string }, detail: boolean) {
    const selected = !preview && selectedCheck?.scenario_id === scenario.id && selectedCheck.check_index === check.index;
    const key = preview || savedReplies === undefined ? undefined
      : verificationReplyDraftKey(savedReplies.scope, result.run_id, { scenario_id: scenario.id, check_index: check.index });
    const hasDraft = key !== undefined && savedReplies?.keys?.has(key) === true;
    let diagnostic: HTMLParagraphElement | null = null;
    return (
      <React.Fragment key={check.index}>
        <p className="evidence-check" data-detail={detail || undefined} data-selected-check={selected || undefined}
          ref={(line) => {
            diagnostic = line;
            if (selected) selectedLine.current = line;
          }} tabIndex={selected || hasDraft ? -1 : undefined}>
          {check.text}
        </p>
        {key !== undefined && savedReplies !== undefined ? (
          <EvidenceReply key={key} storageKey={key} available={hasDraft}
            onAvailabilityChange={(available) => savedReplies.onAvailabilityChange(key, available)} checkLine={() => diagnostic} />
        ) : null}
      </React.Fragment>
    );
  }
  return renderPreviewSection(<div className="verification-groups" data-preview={preview} data-passed={preview && !failure}>
    {groups.map(({ group, scenarios }) => {
      const rows = scenarios.map(({ scenario, explanation }) => {
        // Keep positions in the original saved array, including passed checks.
        // Two checks may print the same text and still be different places.
        const problems = scenario.checks?.flatMap((check, index) =>
          check.passed ? [] : [{ index, text: check.diagnostic?.trim() ? check.diagnostic : check.name }]) ?? [];
        const scenarioError = scenario.error?.trim() ? scenario.error : undefined;
        const first = scenarioError === undefined ? problems[0] : undefined;
        const reason = scenarioError ?? first?.text;
        return { scenario, explanation, problems, first, reason, detail: reason ?? explanation };
      });
      const single = rows.length === 1 ? rows[0] : undefined;
      const context = qualifiers.get(group) ?? (showStoryOnGroup ? group.story : undefined);
      const heading = <div className="evidence-group-head">
        <h3>{group.address === undefined ? group.title : <WorkspaceLink address={group.address} onNavigate={onNavigate}
          label={context ? `${group.title} · ${context}` : undefined}>{group.title}</WorkspaceLink>}</h3>
        {context ? <span className="evidence-group-story">{context}</span> : null}
      </div>;
      if (single !== undefined) {
        const { scenario, explanation, problems, first, reason, detail } = single;
        return <section key={group.key} className="verification-group" data-outcome={scenario.outcome}>
          <div className="evidence-case-row">
            <span className="evidence-case-icon" data-outcome={scenario.outcome} aria-hidden="true">
              <Icon name={scenario.outcome === "passed" ? "check" : scenario.outcome === "failed" ? "close" : "info"} />
            </span>
            <div className="evidence-case-copy">
              <div className="evidence-case-line">
                {heading}
                {preview ? null : (
                  <span className="evidence-case-meta">
                    <Badge variant={verificationScenarioBadgeVariant(scenario.outcome)}>
                      {scenarioOutcome(scenario)}
                    </Badge>
                  </span>
                )}
              </div>
              {result.agreements.length < 2 || group.changes.length === 0 ? null :
                <p className="evidence-case-detail">{group.changes.map((agreement) => agreement.summary).join(" · ")}</p>}
              {first !== undefined ? renderCheck(scenario, first, true)
                : detail === undefined ? null : <p className="evidence-case-detail">{detail}</p>}
              {preview || reason === undefined || explanation === undefined ? null :
                <p className="evidence-case-detail">Test covers: {explanation}</p>}
              {preview ? null : problems.filter((problem) => problem !== first).map((problem) => renderCheck(scenario, problem, true))}
            </div>
          </div>
        </section>;
      }
      // Scenarios with nothing to say fold into one count line per outcome, so a
      // group never shows anonymous identical rows a person cannot tell apart.
      const silentCounts = new Map<string, number>();
      for (const row of rows) {
        if (row.detail === undefined) {
          silentCounts.set(row.scenario.outcome, (silentCounts.get(row.scenario.outcome) ?? 0) + 1);
        }
      }
      const outcomePhrases: Record<string, string> = {
        passed: "passed", failed: "failed", not_run: "did not run", harness_error: "could not run",
      };
      const foldedLines = ["passed", "failed", "not_run", "harness_error"]
        .filter((outcome) => silentCounts.has(outcome))
        .map((outcome) => {
          const count = silentCounts.get(outcome) ?? 0;
          // "More" only when the group lists a row above; an all-silent group
          // names its checks plainly instead of implying unseen ones.
          const more = rows.some((row) => row.detail !== undefined) ? "more " : "";
          return `${count} ${more}${count === 1 ? "check" : "checks"} ${outcomePhrases[outcome]}`;
        });
      const narrated = rows.filter((row) => row.detail !== undefined);
      return <section key={group.key} className="verification-group">
        {heading}
        {result.agreements.length < 2 || group.changes.length === 0 ? null :
          <p>{group.changes.map((agreement) => agreement.summary).join(" · ")}</p>}
        {narrated.length === 0 ? null : <ul className="evidence-cases">
          {narrated.map(({ scenario, explanation, problems, first, reason, detail }) => {
            return <li key={scenario.id} data-outcome={scenario.outcome}>
              <Icon name={scenario.outcome === "passed" ? "check" : scenario.outcome === "failed" ? "close" : "info"} />
              <span className="highbay-visually-hidden">{scenarioOutcome(scenario)}</span>
              <div className="evidence-case-copy">
                <div className="evidence-case-line">
                  {first !== undefined ? renderCheck(scenario, first, false) : <p>{detail}</p>}
                  {preview ? null : (
                    <span className="evidence-case-meta">
                      <Badge variant={verificationScenarioBadgeVariant(scenario.outcome)}>
                        {scenarioOutcome(scenario)}
                      </Badge>
                    </span>
                  )}
                </div>
                {preview || reason === undefined || explanation === undefined ? null : <p className="evidence-case-detail">Test covers: {explanation}</p>}
                {preview ? null : problems.filter((problem) => problem !== first).map((problem) => renderCheck(scenario, problem, true))}
              </div>
            </li>;
          })}
        </ul>}
        {foldedLines.map((line) => <p key={line} className="evidence-case-detail">{line}</p>)}
      </section>;
    })}
  </div>);
}

// CopyTechnicalDetails copies the selected run's identifiers and digests.
// A failed write offers manual copy when focus is still at the action and
// gives inline feedback when the reader has moved.
function CopyTechnicalDetails({ result }: { result: VerificationReviewResult }) {
  const { binary_digests: digests } = result.review;
  const completed = result.state.type === "completed" ? result.state.value : undefined;
  const [copyState, setCopyState] = useState<
    { kind: "copied" } | { kind: "failed" } | { kind: "manual"; text: string; opener: HTMLButtonElement }
  >();
  const latestCopy = useRef(0);
  useEffect(() => {
    if (copyState?.kind !== "copied") return;
    const timer = setTimeout(() => setCopyState(undefined), 2000);
    return () => clearTimeout(timer);
  }, [copyState]);
  const copyTechnicalDetails = async (opener: HTMLButtonElement) => {
    const attempt = ++latestCopy.current;
    const source = window.location.href;
    const previousFocus = document.activeElement;
    setCopyState(undefined);
    const lines = [
      `Check: ${result.run_id}`,
      `Build commit: ${result.candidate_commit}`,
      `${result.test_source.source === "written_tests" ? "Tests commit" : "Evaluator commit"}: ${result.test_source.source === "written_tests" ? result.test_source.commit : result.suite_commit}`,
    ];
    if (completed !== undefined) {
      lines.push(`Environment: ${formatVerificationEnvironment(completed.environment)}`);
      lines.push(`Report digest: ${completed.report.report_digest}`);
    }
    if (Object.keys(digests).length > 0) {
      lines.push("Service binaries:");
      for (const [service, digest] of Object.entries(digests)) {
        lines.push(`  ${service}: ${digest}`);
      }
    }
    const text = lines.join("\n");
    const copied = await writeClipboardText(text);
    if (latestCopy.current !== attempt || !opener.isConnected || window.location.href !== source) return;
    if (copied) setCopyState({ kind: "copied" });
    else if (canFocusCopyRecovery(opener, previousFocus)) setCopyState({ kind: "manual", text, opener });
    else setCopyState({ kind: "failed" });
  };
  const recovery = copyState?.kind === "manual" ? copyState : undefined;
  return <>
    <LinkButton variant="text" onClick={(event) => void copyTechnicalDetails(event.currentTarget)}>
      {copyState?.kind === "copied" ? "Copied technical details" : "Copy technical details"}
    </LinkButton>
    {copyState?.kind === "failed" ? (
      <span role="status">Couldn't copy technical details. Choose Copy technical details to try again.</span>
    ) : null}
    <CopyRecoveryDialog id="highbay-verification-copy-recovery" title="Copy technical details"
      label="Verification technical details" text={recovery?.text} opener={recovery?.opener}
      onClose={() => setCopyState(undefined)} />
  </>;
}

// VerificationRecord shows the saved approval when the run has one. The
// run's inputs are not repeated here: the environment rides beside the
// scenario counts, and the fingerprints ride behind CopyTechnicalDetails.
function VerificationRecord({ result }: { result: VerificationReviewResult }) {
  const { approval } = result.review;
  const saved = approval.state === "recorded" ? approval : approval.state === "unverified" ? approval.approval : undefined;
  if (saved === undefined) return null;
  return <section className="verification-record surface-card">
    <h2>Approval on record</h2>
    {approval.state === "unverified" ? <p role="alert" className="workspace-error">{approval.reason}</p> : null}
  </section>;
}
