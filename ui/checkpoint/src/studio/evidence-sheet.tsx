// evidence-sheet.tsx renders the Verification Evidence sheet of the Studio:
// the verification runs of the change, how the run shown ended (the passed
// build's run unless the user chose another), each scenario with its
// checks, what the run verified before anyone approved it (the candidate,
// the tests and where they come from, the report digest, the binaries, the
// stories it was checked against), what the approval of the change records
// (the commits verified, the report digest, and the SHA-256 digest of each
// service binary) or an approval saved but not verified on this read, and
// the one request that lands the change: approve and merge, or merge an
// approval already recorded. It also offers to read the evidence again
// while that could change what it offers, and to ask the Architect to fix
// a run that failed. The sheet hands each request to the page; it changes
// nothing itself. For a run the user chooses, it reads that run's review,
// which records what the run's build was checked against.

import React, { useEffect, useId, useRef, useState } from "react";
import type {
  ApprovalItem,
  ApproveAndMergePayload,
  BuilderVerificationReport,
  MergeChangePayload,
  RefineChangeContext,
  VerificationReviewResult,
  VerificationScenario,
  VerificationStatusResult,
} from "../types";
import { Button } from "../components/shadcn";
import { architectRequest } from "./build-notices";
import {
  OUTCOME_WORDS,
  evidenceOf,
  fixRequest,
  mayChangeOnRead,
  runLabel,
  runsOf,
  verdictWords,
} from "./evidence-model";
import type { StudioSubject } from "./studio-model";
import { plural } from "./words";

// EvidenceSheetProps gives the sheet the subject and the page's handlers.
// A handler may return a promise: the sheet says the request is being sent
// until it settles, and says the reason when it is rejected. onRefresh reads
// the evidence again (the passed run's review and the list of runs);
// onAskArchitect sends the Architect a request about the change. While the
// page reads the subject again (checking), landing waits for the read: the
// approval it offers may no longer hold. onReadRun reads the review of a run
// the user chose, until signal stops it; it rejects with the reason it
// could not be read.
export interface EvidenceSheetProps {
  subject: StudioSubject;
  onClose: () => void;
  onApproveAndMerge?: (payload: ApproveAndMergePayload) => Promise<void> | void;
  onMerge?: (payload: MergeChangePayload) => Promise<void> | void;
  onRefresh?: () => Promise<void> | void;
  onAskArchitect?: (text: string, context: RefineChangeContext) => Promise<void> | void;
  checking?: boolean;
  onReadRun?: (runId: string, signal: AbortSignal) => Promise<VerificationReviewResult>;
}

// EvidenceSheet renders the sheet.
export function EvidenceSheet({
  subject,
  onClose,
  onApproveAndMerge,
  onMerge,
  onRefresh,
  onAskArchitect,
  checking = false,
  onReadRun,
}: EvidenceSheetProps) {
  const titleId = useId();
  const sheet = useRef<HTMLElement>(null);
  const [sending, setSending] = useState<string | undefined>(undefined);
  const [failure, setFailure] = useState<string | undefined>(undefined);
  // chosen is the run the user chose to look at, when not the passed one.
  const [chosen, setChosen] = useState<string | null>(null);
  useEffect(() => {
    sheet.current?.focus();
  }, []);
  const { run, report, approval, unverified, offer } = evidenceOf(subject);
  const handler = offer.kind === "approve_and_merge" ? onApproveAndMerge : offer.kind === "merge" ? onMerge : undefined;
  const runs = runsOf(subject);
  // shown is the run the sheet shows other than the passed build's, when
  // the user chose one or when no run passed.
  const other = runs.find((item) => item.run_id === (chosen ?? (run === null ? runs[0]?.run_id : undefined)));
  const shown = other !== undefined && other.run_id !== run?.run_id ? other : null;
  const shownReport = shown !== null && shown.state.type === "completed" ? shown.state.value.report : null;
  const shownId = shown?.run_id;
  // shownReview is the review of the run shown other than the passed one,
  // or why it could not be read, for the run it was read for.
  const [shownReview, setShownReview] = useState<{
    readonly runId: string;
    readonly review?: VerificationReviewResult;
    readonly failure?: string;
  } | null>(null);
  // readAgain counts the user's Retry of a review that could not be read.
  const [readAgain, setReadAgain] = useState(0);
  useEffect(() => {
    if (shownId === undefined || onReadRun === undefined) {
      return;
    }
    const reading = new AbortController();
    // A failure said earlier about this run gives way to the read under way.
    setShownReview((last) => (last !== null && last.runId === shownId && last.failure !== undefined ? null : last));
    onReadRun(shownId, reading.signal).then(
      (review) => !reading.signal.aborted && setShownReview({ runId: shownId, review }),
      (problem: unknown) =>
        !reading.signal.aborted &&
        setShownReview({ runId: shownId, failure: problem instanceof Error ? problem.message : String(problem) })
    );
    return () => reading.abort();
  }, [shownId, onReadRun, readAgain]);
  const shownRead = shownReview !== null && shownReview.runId === shownId ? shownReview : null;
  const fix = shown !== null ? fixRequest(shown) : run !== null ? fixRequest(run) : undefined;

  // send runs one request and records how it went.
  const send = async (name: string, request: () => Promise<void> | void) => {
    setSending(name);
    setFailure(undefined);
    try {
      await request();
    } catch (problem) {
      setFailure(problem instanceof Error ? problem.message : String(problem));
    } finally {
      setSending(undefined);
    }
  };
  // land sends the offered request.
  const land = () => {
    if (offer.kind !== "none" && handler !== undefined && !checking) {
      void send(offer.kind === "merge" ? "Merging" : "Approving and merging", () => handler(offer.request));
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
      {runs.length > 1 && (
        <div className="studio-evidence-runs" role="group" aria-label="Verification runs">
          {runs.map((item) => (
            <Button
              key={item.run_id}
              variant="pill"
              className="studio-evidence-run"
              data-run-id={item.run_id}
              aria-pressed={(shown?.run_id ?? run?.run_id) === item.run_id}
              onClick={() => setChosen(item.run_id)}
            >
              {runLabel(item) + (item.run_id === run?.run_id ? " · the passed build's run" : "")}
            </Button>
          ))}
        </div>
      )}
      {shown !== null ? (
        <>
          <p className="studio-evidence-verdict">{verdictWords(shown)}</p>
          {shownReport !== null && <Scenarios report={shownReport} />}
          <Verified run={shown} report={shownReport} context={shownRead?.review?.review.story_context} />
          {onReadRun !== undefined && shownRead === null && (
            <p className="studio-change-detail studio-evidence-reading" role="status">
              Reading what this run's build was checked against…
            </p>
          )}
          {shownRead?.failure !== undefined && (
            <div className="studio-change-error studio-evidence-read-failure" role="alert">
              <p>What this run's build was checked against could not be read: {shownRead.failure}</p>
              <Button
                variant="ghost"
                onClick={() => {
                  setShownReview(null);
                  setReadAgain((count) => count + 1);
                }}
              >
                Retry
              </Button>
            </div>
          )}
        </>
      ) : (
        <>
          {run !== null && <p className="studio-evidence-verdict">{verdictWords(run)}</p>}
          {report !== null && <Scenarios report={report} />}
          {run !== null && approval === null && <Verified run={run} report={report} context={run.review.story_context} />}
        </>
      )}
      {approval !== null && <Approval title="Approval on record" approval={approval} />}
      {unverified !== null && (
        <Approval title="Approval saved but not verified on this read" approval={unverified.approval} note={unverified.reason} />
      )}
      <div className="studio-evidence-action">
        {offer.kind === "none" ? (
          <p className="studio-change-detail">{offer.reason}</p>
        ) : (
          <>
            {shown !== null && handler !== undefined && (
              <p className="studio-change-detail studio-evidence-bound">
                {offer.kind === "merge" ? "Merging" : "Approving"} applies to the passed build's run, not to the run
                shown.
              </p>
            )}
            {handler !== undefined && (
              <Button className="studio-evidence-land" disabled={sending !== undefined || checking} onClick={land}>
                {(offer.kind === "merge" ? "Merge into " : "Approve and merge into ") + offer.request.target_branch}
              </Button>
            )}
            {handler !== undefined && checking && sending === undefined && (
              <p className="studio-change-detail studio-evidence-checking" role="status">
                Checking the approval again before landing…
              </p>
            )}
          </>
        )}
        {offer.kind === "none" && onRefresh !== undefined && mayChangeOnRead(subject) && (
          <Button
            className="studio-evidence-refresh"
            disabled={sending !== undefined || checking}
            onClick={() => void send("Checking again", onRefresh)}
          >
            Check again
          </Button>
        )}
        {fix !== undefined && onAskArchitect !== undefined && (
          <Button
            variant="ghost"
            className="studio-evidence-fix"
            disabled={sending !== undefined}
            onClick={() => {
              const request = architectRequest(subject, fix);
              if (request !== undefined) {
                void send("Sending to the Architect", () => onAskArchitect(request.text, request.context));
              }
            }}
          >
            Ask the Architect to fix it
          </Button>
        )}
        {sending !== undefined && (
          <p className="studio-change-detail" role="status">
            {sending}…
          </p>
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

// Scenarios lists the scenarios of a run's report.
function Scenarios({ report }: { report: BuilderVerificationReport }) {
  if (report.scenarios.length === 0) {
    return null;
  }
  return (
    <div className="studio-live-part">
      <h3 className="studio-change-group-title">Scenarios</h3>
      <ul className="studio-changes">
        {report.scenarios.map((scenario) => (
          <Scenario key={scenario.id} scenario={scenario} />
        ))}
      </ul>
    </div>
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
// report, where its binaries are, and, when the review of the run recorded
// them (context), the stories, required tests and coverage of the build it
// checked.
function Verified({
  run,
  report,
  context,
}: {
  run: VerificationStatusResult;
  report: BuilderVerificationReport | null;
  context?: VerificationReviewResult["review"]["story_context"];
}) {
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
        {context?.state === "recorded" && (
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
            {context.test_coverage.state === "recorded" && context.test_coverage.coverage_statements.length > 0 && (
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
