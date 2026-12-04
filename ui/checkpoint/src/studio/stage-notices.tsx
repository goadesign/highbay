// stage-notices.tsx shows, above the views of the stage, what the user must
// know before reading them: a revision the Architect proposed while the
// change is built, questions of the earlier card format that keep the change
// from being agreed, what stands between an agreed change and its build, how
// far the build of the change is, that the newest draft does not evaluate
// and the views show the previous design, and what the evaluation reported.

import React, { useEffect, useId, useRef, useState } from "react";
import type { AmbiguityQuestion, StudioDesignDiagnosticItem } from "../types";
import { Alert, Button } from "../components/shadcn";
import { type BuildHandlers, BuildSetupNotice, BuildStartNotice, RestartBuild, architectRequest } from "./build-notices";
import { type ServiceBuild, serviceBuilds, sliceBadge, testerFindings, testerWords } from "./build-overlays";
import { runsOf } from "./evidence-model";
import { PendingConfirm, pendingWords } from "./pending-confirm";
import { type Status, type StudioSubject, agreed, agreedBuild, cardRevision, coveringApproval } from "./studio-model";
import { plural } from "./words";

// StageNotices shows, above the views, what the user must know before
// reading them. When the newest draft does not evaluate it says that the
// design on screen is the previous one and who repairs the draft, with the
// errors one click away. Otherwise it offers the issues the last evaluation
// reported, if any, as one quiet line. Questions of the earlier card format
// on a revision not agreed yet are said either way, since they alone can
// keep the change from being agreed.
export function StageNotices({
  subject,
  current,
  onTryLive,
  onShowEvidence,
  pending = [],
  revision,
  build,
}: {
  subject: StudioSubject;
  current: Status;
  // onTryLive opens the Try Live drawer from the button the user pressed;
  // without it the banner offers no way to it. onShowEvidence opens the
  // Verification Evidence sheet the same way.
  onTryLive?: (button: HTMLElement) => void;
  onShowEvidence?: (button: HTMLElement) => void;
  // pending names the steps the user asked the Architect to change whose
  // change the design on screen does not show yet: adopting the revision on
  // screen first asks the user to confirm.
  pending?: readonly string[];
  // revision holds the handlers of the Proposed Revision banner.
  revision: RevisionHandlers;
  // build holds the handlers of the build notices.
  build: BuildHandlers;
}) {
  const diagnostics = subject.studio.diagnostics;
  // The card keeps the questions of an agreed revision for the record; only
  // a revision not agreed yet still has them to settle.
  const questions = agreed(subject) ? [] : (cardRevision(subject)?.ambiguities ?? []);
  // Keyed by the revision on screen, so that a question handed to the
  // Architect about one revision is not said to be sent for the next.
  const questionsNotice = questions.length > 0 && (
    <CardQuestions
      key={subject.studio.request_revision ?? ""}
      subject={subject}
      questions={questions}
      onAskArchitect={build.onAskArchitect}
    />
  );
  if (current.kind === "errors") {
    // The revision banner stays: from a proposed revision whose draft does
    // not evaluate, the user can still go back to the build or decline it.
    return (
      <div className="studio-notices">
        <RevisionBanner subject={subject} handlers={revision} pending={pending} />
        {questionsNotice}
        <Alert variant="destructive" className="studio-notice" role="alert">
          <p className="studio-notice-text">
            <strong>You are looking at the previous design.</strong> The newest draft has{" "}
            {plural(current.errors, "error", "errors")}
            {current.architectWorking ? "; the Architect is fixing it." : ". Ask the Architect to fix it."}
          </p>
          <DiagnosticList diagnostics={diagnostics} singular="error" pluralNoun="errors" />
        </Alert>
      </div>
    );
  }
  const waiting = current.kind === "queued" || current.kind === "held" || current.kind === "refresh";
  const merged = current.kind === "merged" && build.onStartBuild !== undefined;
  // pendingNotice says what a step change asked and not yet in the design
  // means for what the user can do now. On an agreed change it comes back
  // as a revision: until the user adopts it, the build and its checks are
  // of the agreed revision (once the revision is proposed, its banner says
  // so). On a change not agreed yet, agreeing now leaves it out.
  const pendingNotice =
    pending.length === 0 || subject.change === null
      ? undefined
      : agreed(subject)
        ? subject.change.proposed_revision === undefined
          ? " The Architect proposes it as a revision of this change, which a notice here then offers you to review and adopt." +
            " Until you adopt it, the build and its checks stay those of the agreed revision, and merging leaves your change out."
          : undefined
        : subject.change.status !== "confirmed"
          ? " Agreeing now agrees to the design as it is, without your change."
          : undefined;
  if (
    pendingNotice === undefined &&
    questions.length === 0 &&
    diagnostics.length === 0 &&
    !building(subject) &&
    !waiting &&
    !merged &&
    subject.change?.proposed_revision === undefined
  ) {
    return null;
  }
  return (
    <div className="studio-notices">
      <RevisionBanner subject={subject} handlers={revision} pending={pending} />
      {questionsNotice}
      <BuildStartNotice subject={subject} current={current} handlers={build} />
      <BuildBanner subject={subject} onTryLive={onTryLive} onShowEvidence={onShowEvidence} handlers={build} />
      {merged && (
        <div className="studio-build-banner" role="status">
          <p className="studio-build-summary">This change is merged.</p>
          <RestartBuild subject={subject} onStartBuild={build.onStartBuild} />
        </div>
      )}
      {pendingNotice !== undefined && (
        <Alert className="studio-notice studio-pending-notice" role="status">
          <p className="studio-notice-text">
            {pendingWords(pending)}
            {pendingNotice}
          </p>
        </Alert>
      )}
      <DiagnosticList
        diagnostics={diagnostics}
        singular="issue the Architect must fix before you can agree"
        pluralNoun="issues the Architect must fix before you can agree"
      />
    </div>
  );
}

// RevisionHandlers are the page's handlers of the Proposed Revision banner,
// each with the request_revision it is about. onReview shows that revision
// of the change; onAdopt makes the proposal the revision in force
// (confirm_intent on it, with the answers and examples the Change Card's
// proposed_revision holds); onDecline drops it (decline_revision). onAdopt
// and onDecline may return a promise; a rejection's message is shown to the
// user.
export interface RevisionHandlers {
  readonly onReview?: (revision: string) => void;
  readonly onAdopt?: (revision: string) => Promise<void> | void;
  readonly onDecline?: (revision: string) => Promise<void> | void;
}

// RevisionBanner says that the Architect proposed a revision of the change
// while the revision in force is built, with the Architect's note and the
// design files it changes. Looking at the revision in force, it offers to
// review the proposal or decline it; looking at the proposal, to adopt it
// once the bar says it can be agreed, to decline it, or to go back to the
// build. It shows nothing when nothing is proposed.
function RevisionBanner({
  subject,
  handlers,
  pending,
}: {
  subject: StudioSubject;
  handlers: RevisionHandlers;
  pending: readonly string[];
}) {
  const [sending, setSending] = useState<string | undefined>(undefined);
  // confirming is true while the user is asked to confirm adopting the
  // revision before the Architect made the changes asked for on its steps.
  const [confirming, setConfirming] = useState(false);
  const adoptButton = useRef<HTMLButtonElement>(null);
  const [failure, setFailure] = useState<string | undefined>(undefined);
  const waitId = useId();
  const change = subject.change;
  const proposal = change?.proposed_revision;
  const reviewing = proposal !== undefined && subject.studio.request_revision === proposal.request_revision;
  // Questions of the earlier card format are not answered in the Studio, so
  // a proposal that has them cannot be adopted here.
  const questions = proposal?.ambiguities?.length ?? 0;
  const agreeable = subject.studio.agreement?.state === "ready" && questions === 0;
  // confirmShown is true while the confirmation still asks the right thing:
  // the proposal on screen can be adopted, nothing is being sent, a change
  // is still pending, and the page still offers to adopt. Otherwise it is
  // dropped, and the keyboard it held goes back to Adopt it.
  const confirmShown =
    confirming && reviewing && agreeable && sending === undefined && pending.length > 0 && handlers.onAdopt !== undefined;
  useEffect(() => {
    if (confirming && !confirmShown) {
      setConfirming(false);
      if (document.activeElement === null || document.activeElement === document.body) {
        adoptButton.current?.focus();
      }
    }
  }, [confirming, confirmShown]);
  if (change === null || proposal === undefined) {
    return null;
  }
  // Why the proposal cannot be adopted yet: its questions of the earlier
  // card format, or the first thing the server says stands in the way.
  const waitingFor =
    questions > 0
      ? "the Architect must turn its " +
        plural(questions, "question", "questions") +
        " into decisions you can answer here."
      : (subject.studio.agreement?.blockers[0]?.message ?? "The proposal cannot be agreed yet.");
  // send runs one request and records how it went.
  const send = async (name: string, request: (revision: string) => Promise<void> | void) => {
    setSending(name);
    setFailure(undefined);
    try {
      await request(proposal.request_revision);
    } catch (problem) {
      setFailure(problem instanceof Error ? problem.message : String(problem));
    } finally {
      setSending(undefined);
    }
  };
  const files = proposal.changed_design_files.length;
  return (
    <div className="studio-revision-banner" role="status" data-reviewing={reviewing ? "true" : "false"}>
      <p className="studio-build-summary">
        {reviewing
          ? "You are looking at the revision the Architect proposed while the change is built."
          : "The Architect proposed a revision of this change while it is built."}
      </p>
      {proposal.revision_note !== undefined && <p className="studio-revision-note">{proposal.revision_note}</p>}
      {files > 0 && (
        <p className="studio-change-detail">It changes {plural(files, "design file", "design files")}.</p>
      )}
      {reviewing && handlers.onAdopt !== undefined && !agreeable && (
        <p id={waitId} className="studio-change-detail studio-revision-wait">
          Before adopting it: {waitingFor}
        </p>
      )}
      {confirmShown && (
        <PendingConfirm
          pending={pending}
          consequence="Adopting now agrees to the revision as it is; the change comes in a later revision."
          goAhead="Adopt as it is"
          onGoAhead={() => {
            setConfirming(false);
            const adopt = handlers.onAdopt;
            if (adopt !== undefined) {
              void send("Adopting the revision", adopt);
            }
          }}
          onWait={() => {
            setConfirming(false);
            adoptButton.current?.focus();
          }}
        />
      )}
      {sending !== undefined && <p className="studio-change-detail">{sending}…</p>}
      {failure !== undefined && (
        <p className="studio-change-error" role="alert">
          That did not go through: {failure}
        </p>
      )}
      <div className="studio-change-actions">
        {!reviewing && handlers.onReview !== undefined && (
          <Button className="studio-revision-review" onClick={() => handlers.onReview?.(proposal.request_revision)}>
            Review the revision
          </Button>
        )}
        {reviewing && handlers.onAdopt !== undefined && (
          <Button
            ref={adoptButton}
            className="studio-revision-adopt"
            aria-disabled={!agreeable || sending !== undefined}
            aria-describedby={agreeable ? undefined : waitId}
            onClick={() => {
              const adopt = handlers.onAdopt;
              if (agreeable && sending === undefined && adopt !== undefined) {
                if (pending.length > 0) {
                  setConfirming(true);
                } else {
                  void send("Adopting the revision", adopt);
                }
              }
            }}
          >
            Adopt it
          </Button>
        )}
        {handlers.onDecline !== undefined && (
          <Button
            variant="ghost"
            className="studio-revision-decline"
            disabled={sending !== undefined}
            onClick={() => {
              const decline = handlers.onDecline;
              if (decline !== undefined) {
                void send("Declining the revision", decline);
              }
            }}
          >
            Decline it
          </Button>
        )}
        {reviewing && handlers.onReview !== undefined && (
          <Button variant="ghost" className="studio-revision-back" onClick={() => handlers.onReview?.(change.request_revision)}>
            Back to the build
          </Button>
        )}
      </div>
    </div>
  );
}

// CardQuestions says that the revision on screen has questions of the
// earlier card format, which the Studio does not answer: the Architect turns
// them into decisions the user answers here, and until then the change
// cannot be agreed. It offers to hand them to the Architect in one press,
// says once they were sent or why they were not, and lists them. Without
// onAskArchitect it does not offer to ask.
function CardQuestions({
  subject,
  questions,
  onAskArchitect,
}: {
  subject: StudioSubject;
  questions: readonly AmbiguityQuestion[];
  onAskArchitect: BuildHandlers["onAskArchitect"];
}) {
  // asked is where handing the questions to the Architect stands.
  const [asked, setAsked] = useState<{ state: "sending" | "sent" } | { state: "failed"; why: string } | undefined>(undefined);
  const one = questions.length === 1;
  // ask hands every question to the Architect, once: a press while the
  // request is sent, or after it was, hands nothing more.
  const ask = () => {
    const request = architectRequest(
      subject,
      "Please turn the questions of this change into Decisions of the design: " +
        questions.map((question) => question.question).join(" ")
    );
    if (onAskArchitect === undefined || request === undefined || asked?.state === "sending" || asked?.state === "sent") {
      return;
    }
    setAsked({ state: "sending" });
    void (async () => {
      try {
        await onAskArchitect(request.text, request.context);
        setAsked({ state: "sent" });
      } catch (problem) {
        setAsked({ state: "failed", why: problem instanceof Error ? problem.message : String(problem) });
      }
    })();
  };
  return (
    <Alert variant="warning" className="studio-notice studio-questions-notice">
      <p className="studio-notice-text">
        <strong>{plural(questions.length, "question", "questions")} to turn into decisions.</strong> You answer decisions
        here; the Architect turns {one ? "this question" : "these questions"} into decisions. The change cannot be agreed
        until then.
      </p>
      {onAskArchitect !== undefined && (
        <Button
          className="studio-questions-ask"
          aria-disabled={asked?.state === "sending" || asked?.state === "sent"}
          onClick={ask}
        >
          {asked?.state === "sent"
            ? "Sent to the Architect"
            : "Ask the Architect to turn " + (one ? "it" : "them") + " into decisions"}
        </Button>
      )}
      <span className="highbay-visually-hidden" role="status">
        {asked?.state === "sent" ? "Sent to the Architect." : ""}
      </span>
      {asked?.state === "failed" && (
        <p className="studio-change-error" role="alert">
          That did not go through: {asked.why}
        </p>
      )}
      <ul className="studio-questions-list">
        {questions.map((question) => (
          <li key={question.id}>{question.question}</li>
        ))}
      </ul>
    </Alert>
  );
}

// building reports whether the agreed revision on screen has a build that
// is under way or has passed and is not merged or dropped.
function building(subject: StudioSubject): boolean {
  const taking = agreedBuild(subject)?.taking;
  return taking?.state === "building" || taking?.state === "passed";
}

// BuildBanner says, while a change is built or once its build passed, how
// far the build is: how many services are built and checked when the build
// is divided by service, whether it passed otherwise, where the Tester's
// tests stand, and which services need attention (a slice returned with
// findings, or a Builder that needs the user). Once the build passed, its
// first line is what verifying it showed instead (verdictWords). It offers to try the build
// live, to see the evidence of its verification runs once there is any, to
// start again a build that cannot go on by itself, and to restart the
// build. It shows nothing when no build is under way or passed.
function BuildBanner({
  subject,
  onTryLive,
  onShowEvidence,
  handlers,
}: {
  subject: StudioSubject;
  onTryLive?: (button: HTMLElement) => void;
  onShowEvidence?: (button: HTMLElement) => void;
  handlers: BuildHandlers;
}) {
  const slices = serviceBuilds(subject);
  const build = subject.build?.build;
  if (build === undefined || build.state !== "started" || !building(subject)) {
    return null;
  }
  const checked = slices.filter((slice) => slice.state === "checked").length;
  const tester = testerWords(build.test_writer.tests);
  const summary =
    verdictWords(subject) ??
    (slices.length > 0
      ? checked + " of " + plural(slices.length, "service", "services") + " built and checked"
      : "The Builder is building the change") + (tester === undefined ? "" : " · " + tester);
  const findings = testerFindings(subject);
  const attention = slices.filter((slice) => slice.state === "needs_changes" || slice.builder === "needs_you");
  const title = (slice: ServiceBuild) =>
    subject.studio.service_contracts.find((contract) => contract.service_key === slice.serviceKey)?.title ?? slice.serviceKey;
  return (
    <div className="studio-build-banner" role="status">
      <div className="studio-build-head">
        <p className="studio-build-summary">{summary}</p>
        <span className="studio-change-actions">
          {onShowEvidence !== undefined && runsOf(subject).length > 0 && (
            <Button className="studio-show-evidence" onClick={(event) => onShowEvidence(event.currentTarget)}>
              Verification evidence
            </Button>
          )}
          {onTryLive !== undefined && (
            <Button className="studio-try-live" onClick={(event) => onTryLive(event.currentTarget)}>
              Try it live
            </Button>
          )}
        </span>
      </div>
      {build.test_writer.tests.state === "accepted" && (
        // Acceptance proves less than it may sound: the server says what it
        // did not judge, one click away so that the stage keeps its room.
        <details className="studio-notice-details studio-tester-not-judged">
          <summary>What accepting the tests checked</summary>
          <p>{build.test_writer.tests.not_judged}</p>
        </details>
      )}
      {findings.length > 0 && (
        <details className="studio-notice-details studio-tester-findings">
          <summary>What the check of the Tester's tests found</summary>
          <ul>
            {findings.map((finding, index) => (
              <li key={index}>{finding}</li>
            ))}
          </ul>
        </details>
      )}
      {attention.length > 0 && (
        <ul className="studio-build-attention">
          {attention.map((slice) => {
            const mark = sliceBadge(slice);
            return (
              <li key={slice.serviceKey} data-service-key={slice.serviceKey}>
                <strong>{title(slice)}:</strong> {mark.label}
                {mark.detail === undefined ? "" : " (" + mark.detail + ")"}
              </li>
            );
          })}
        </ul>
      )}
      <BuildSetupNotice subject={subject} handlers={handlers} />
      <RestartBuild subject={subject} onStartBuild={handlers.onStartBuild} />
    </div>
  );
}

// verdictWords says, once the agreed build passed, what verifying it
// showed: that the design's services passed the tests the run used (the
// project's stored verification tests, or the tests Highbay accepted for
// the build), run together when there are several, and, once someone
// approved the result (from the Studio, when a local Git check then refused
// the merge, or with an approval recorded without merging, such as
// approve_merge's), who, and that it is not merged yet. The bar's button
// does what is left. It is undefined before the build passed.
function verdictWords(subject: StudioSubject): string | undefined {
  const taking = agreedBuild(subject)?.taking;
  if (taking?.state !== "passed") {
    return undefined;
  }
  const approval = coveringApproval(subject);
  if (approval === undefined) {
    const tests = taking.tests.source === "evaluator" ? "the project's stored verification tests" : "the accepted tests";
    const services = subject.studio.service_contracts.length;
    return services > 1
      ? "Verified: the services passed " + tests + ", run together"
      : services === 1
        ? "Verified: the service passed " + tests
        : "Verified: " + tests + " passed";
  }
  const into = subject.workspace?.changes.target_branch ?? "your branch";
  return "Verified and approved by " + approval.approved_by + " · not merged into " + into + " yet";
}

// DiagnosticList lists what an evaluation reported behind a one-line summary.
function DiagnosticList({
  diagnostics,
  singular,
  pluralNoun,
}: {
  diagnostics: readonly StudioDesignDiagnosticItem[];
  singular: string;
  pluralNoun: string;
}) {
  if (diagnostics.length === 0) {
    return null;
  }
  return (
    <details className="studio-notice-details">
      <summary>{plural(diagnostics.length, singular, pluralNoun)}</summary>
      <ul>
        {diagnostics.map((diagnostic, index) => (
          <li key={index}>{diagnosticText(diagnostic)}</li>
        ))}
      </ul>
    </details>
  );
}

// diagnosticText words one evaluation diagnostic with the place it points to.
function diagnosticText(diagnostic: StudioDesignDiagnosticItem): string {
  const place =
    diagnostic.file === undefined ? "" : diagnostic.file + (diagnostic.line === undefined ? "" : ":" + diagnostic.line) + " — ";
  return place + diagnostic.message;
}
