// evidence-sheet.tsx renders the Verification Evidence sheet of the Studio:
// how the verification of the passed build ended, each scenario with its
// checks, what the run verified before anyone approved it (the candidate,
// the tests and where they come from, the report digest, the binaries, the
// stories it was checked against), what the approval of the change records
// (the commits verified, the report digest, and the SHA-256 digest of each
// service binary) or an approval saved but not verified on this read, and
// the one request that lands the change: approve and merge, or merge an
// approval already recorded. The sheet hands that request to the page; it
// changes nothing itself.

import React, { useEffect, useId, useRef, useState } from "react";
import type {
  ApprovalItem,
  ApproveAndMergePayload,
  BuilderVerificationReport,
  MergeChangePayload,
  VerificationReviewResult,
  VerificationScenario,
} from "../types";
import { Button } from "../components/shadcn";
import { OUTCOME_WORDS, evidenceOf, verdictWords } from "./evidence-model";
import type { StudioSubject } from "./studio-model";
import { plural } from "./words";

// EvidenceSheetProps gives the sheet the subject and the page's handlers.
// A handler may return a promise: the sheet says the request is being sent
// until it settles, and says the reason when it is rejected.
export interface EvidenceSheetProps {
  subject: StudioSubject;
  onClose: () => void;
  onApproveAndMerge?: (payload: ApproveAndMergePayload) => Promise<void> | void;
  onMerge?: (payload: MergeChangePayload) => Promise<void> | void;
}

// EvidenceSheet renders the sheet.
export function EvidenceSheet({ subject, onClose, onApproveAndMerge, onMerge }: EvidenceSheetProps) {
  const titleId = useId();
  const sheet = useRef<HTMLElement>(null);
  const [sending, setSending] = useState(false);
  const [failure, setFailure] = useState<string | undefined>(undefined);
  useEffect(() => {
    sheet.current?.focus();
  }, []);
  const { run, report, approval, unverified, offer } = evidenceOf(subject);
  const handler = offer.kind === "approve_and_merge" ? onApproveAndMerge : offer.kind === "merge" ? onMerge : undefined;

  // land sends the offered request and records how it went.
  const land = async () => {
    if (offer.kind === "none" || handler === undefined) {
      return;
    }
    setSending(true);
    setFailure(undefined);
    try {
      await handler(offer.request);
    } catch (problem) {
      setFailure(problem instanceof Error ? problem.message : String(problem));
    } finally {
      setSending(false);
    }
  };

  return (
    <section
      className="studio-drawer studio-evidence"
      aria-labelledby={titleId}
      ref={sheet}
      tabIndex={-1}
      onKeyDown={(event) => {
        if (event.key === "Escape") {
          event.stopPropagation();
          onClose();
        }
      }}
    >
      <div className="studio-drawer-head">
        <h2 id={titleId} className="studio-drawer-title">
          Verification evidence
        </h2>
        <Button variant="ghost" className="studio-drawer-close" onClick={onClose}>
          Close
        </Button>
      </div>
      {run !== null && <p className="studio-evidence-verdict">{verdictWords(run)}</p>}
      {report !== null && report.scenarios.length > 0 && (
        <div className="studio-live-part">
          <h3 className="studio-change-group-title">Scenarios</h3>
          <ul className="studio-changes">
            {report.scenarios.map((scenario) => (
              <Scenario key={scenario.id} scenario={scenario} />
            ))}
          </ul>
        </div>
      )}
      {run !== null && approval === null && <Verified run={run} report={report} />}
      {approval !== null && <Approval title="Approval on record" approval={approval} />}
      {unverified !== null && (
        <Approval title="Approval saved but not verified on this read" approval={unverified.approval} note={unverified.reason} />
      )}
      <div className="studio-evidence-action">
        {offer.kind === "none" ? (
          <p className="studio-change-detail">{offer.reason}</p>
        ) : (
          handler !== undefined && (
            <Button className="studio-evidence-land" disabled={sending} onClick={() => void land()}>
              {sending
                ? offer.kind === "merge"
                  ? "Merging…"
                  : "Approving and merging…"
                : (offer.kind === "merge" ? "Merge into " : "Approve and merge into ") + offer.request.target_branch}
            </Button>
          )
        )}
        {failure !== undefined && (
          <p className="studio-drawer-failure" role="alert">
            That did not go through: {failure}
          </p>
        )}
      </div>
    </section>
  );
}

// Scenario shows one scenario of the run: how it ended, why it could not
// run, and each of its checks with what a failed check reported.
function Scenario({ scenario }: { scenario: VerificationScenario }) {
  const checks = scenario.checks ?? [];
  return (
    <li className="studio-change" data-outcome={scenario.outcome}>
      <span>
        <strong>{scenario.id}</strong> · {OUTCOME_WORDS[scenario.outcome]}
      </span>
      {scenario.error !== undefined && <span className="studio-change-error">{scenario.error}</span>}
      {checks.length > 0 && (
        <ul className="studio-evidence-checks">
          {checks.map((check, index) => (
            <li key={check.name + ":" + index} data-passed={check.passed ? "true" : "false"}>
              {(check.passed ? "Passed: " : "Failed: ") + check.name}
              {check.diagnostic !== undefined && <span className="studio-change-detail"> — {check.diagnostic}</span>}
            </li>
          ))}
        </ul>
      )}
    </li>
  );
}

// Verified shows what a run verified before anyone approved it: the
// candidate commit, the tests and where they come from, the digest of its
// report, where its binaries are, and, when the server recorded them, the
// stories, required tests and coverage of the build it checked.
function Verified({ run, report }: { run: VerificationReviewResult; report: BuilderVerificationReport | null }) {
  const context = run.review.story_context;
  return (
    <div className="studio-live-part">
      <h3 className="studio-change-group-title">What was verified</h3>
      <dl className="studio-evidence-facts">
        <dt>Candidate commit</dt>
        <dd className="studio-evidence-digest">{run.candidate_commit}</dd>
        <dt>Tests</dt>
        <dd>
          {run.test_source.source === "evaluator"
            ? "The evaluator suite at " + run.suite_commit
            : "The written tests at " + run.test_source.commit}
          {run.test_source.source === "written_tests" && (
            <span className="studio-change-detail studio-evidence-notice"> · {run.test_source.notice}</span>
          )}
        </dd>
        {report !== null && (
          <>
            <dt>Report digest</dt>
            <dd className="studio-evidence-digest">{report.report_digest}</dd>
          </>
        )}
        {run.candidate_binaries_dir !== undefined && (
          <>
            <dt>Binaries</dt>
            <dd className="studio-evidence-digest">{run.candidate_binaries_dir}</dd>
          </>
        )}
        {context.state === "recorded" && (
          <>
            <dt>Build</dt>
            <dd>
              Build {context.build_number}, started {context.build_started_at}
            </dd>
            <dt>Stories</dt>
            <dd>{context.stories.length === 0 ? "None" : context.stories.map((story) => story.name).join(", ")}</dd>
            <dt>Required tests</dt>
            <dd>
              {context.mapping.state === "mapped"
                ? plural(context.mapping.required_tests.length, "required test", "required tests") + " mapped to the stories"
                : "The evaluator's tests are not mapped to stories"}
            </dd>
            {context.test_coverage.state === "recorded" && (
              <>
                <dt>Coverage</dt>
                <dd>
                  <ul className="studio-evidence-checks">
                    {context.test_coverage.coverage_statements.map((statement, index) => (
                      <li key={statement.scenario + ":" + index}>
                        {statement.scenario}: {statement.explanation}
                      </li>
                    ))}
                  </ul>
                </dd>
              </>
            )}
          </>
        )}
      </dl>
    </div>
  );
}

// Approval shows what an approval of the change records: who approved it
// and where it ran, the candidate and test commits, the digest of the
// report approved, and the SHA-256 digest of each service binary built.
// note says why an approval saved on the Change Card is not verified.
function Approval({ title, approval, note }: { title: string; approval: ApprovalItem; note?: string }) {
  const binaries = Object.entries(approval.artifacts).sort(([a], [b]) => a.localeCompare(b));
  const tests =
    approval.test_source.source === "evaluator"
      ? "the evaluator suite " + approval.suite_id + " at " + approval.suite_commit
      : "the written tests at " + approval.test_source.commit;
  return (
    <div className="studio-live-part">
      <h3 className="studio-change-group-title">{title}</h3>
      {note !== undefined && <p className="studio-change-error">{note}</p>}
      <dl className="studio-evidence-facts">
        <dt>Approved by</dt>
        <dd>{approval.approved_by}</dd>
        <dt>Environment</dt>
        <dd>{approval.environment}</dd>
        <dt>Candidate commit</dt>
        <dd className="studio-evidence-digest">{approval.candidate_commit}</dd>
        <dt>Tests</dt>
        <dd>
          {plural(approval.scenario_count, "scenario", "scenarios")} from {tests}
          {approval.test_source.source === "written_tests" && <span className="studio-change-detail"> · {approval.test_source.notice}</span>}
        </dd>
        <dt>Report digest</dt>
        <dd className="studio-evidence-digest">{approval.report_digest}</dd>
      </dl>
      {binaries.length > 0 && (
        <>
          <h3 className="studio-change-group-title">Service binaries (SHA-256)</h3>
          <dl className="studio-evidence-facts studio-evidence-binaries">
            {binaries.map(([service, digest]) => (
              <React.Fragment key={service}>
                <dt>{service}</dt>
                <dd className="studio-evidence-digest">{digest}</dd>
              </React.Fragment>
            ))}
          </dl>
        </>
      )}
    </div>
  );
}
