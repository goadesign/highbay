// This file shows the step Highbay needs after it lost track of a repository
// check: Highbay couldn't verify that the check's commands ended, so queued
// repository work waits until the person confirms on the machine that runs
// Highbay that they did.
import React, { useLayoutEffect, useRef } from "react";
import { checkStartedLabel, shortCommit } from "../../domain/adoption";
import type { TesterCheckRecovery, UnconfirmedCheck } from "../../types";
import { DetailPane, LinkButton, WorkspaceWriteButton } from "../../ui";

// UnconfirmedCheckNoticeProps configures the notice:
//   - check: the saved check that awaits confirmation.
//   - disabled: the session cannot act (signed out or disconnected).
//   - confirming: the confirmation for this check is in flight.
//   - error: why the last confirmation of this same check was refused.
//   - placement: "below" when the notice sits under a saved request.
//   - namedByStage: the saved request's heading already names this step, so
//     the notice leaves out its own.
//   - guideOpen: How to check is open for this check.
//   - onOpenGuide and onCloseGuide: open and close How to check.
//   - onConfirm: sends confirm_check_stopped for the check's op_id.
export interface UnconfirmedCheckNoticeProps {
  check: UnconfirmedCheck | TesterCheckRecovery;
  disabled: boolean;
  confirming: boolean;
  error: string | null;
  placement?: "above" | "below";
  namedByStage?: boolean;
  guideOpen: boolean;
  onOpenGuide: () => void;
  onCloseGuide: () => void;
  onConfirm: (opID: string) => void;
}

// UnconfirmedCheckNotice names the check Highbay lost track of and asks the
// person to confirm that its commands ended. "How to check" comes first,
// because it is the next step for anyone unsure, and opens the instructions in
// the Detail pane. The confirmation is a separate button that is never focused
// on its own; confirming stops no program.
export function UnconfirmedCheckNotice({
  check, disabled, confirming, error, placement, namedByStage = false, guideOpen, onOpenGuide, onCloseGuide, onConfirm,
}: UnconfirmedCheckNoticeProps): React.ReactElement {
  const headingID = `unconfirmed-check-${check.op_id}`;
  const effectID = `unconfirmed-check-effect-${check.op_id}`;
  const tester = "report_number" in check ? check : undefined;
  const preparingTests = tester !== undefined && tester.report_number === 0;
  const repository = "check" in check ? check : undefined;
  const serviceBoundary = repository?.check === "service_imports";
  const started = tester === undefined ? checkStartedLabel(check.started_at) : `${new Date(tester.started_at).toLocaleString([], {
    dateStyle: "medium", timeStyle: "short", timeZone: "UTC",
  })} UTC`;
  const guideStart = preparingTests ? "the preparation started" : tester === undefined ? started : "the check started";
  const canConfirm = tester?.confirmation !== "resume_first";
  const effectText = tester !== undefined ? testerConfirmationEffect(tester.confirmation)
    : serviceBoundary
      ? "Confirm only when the commands have ended. Highbay removes the temporary files. Open the saved request and select Retry boundary check to run it again."
      : "Confirm only when the commands have ended. This removes temporary files and lets other checks run. It won’t stop programs or restart checks you stopped.";
  const sectionRef = useRef<HTMLElement | null>(null);
  // Confirming, here or in another tab, removes this notice and its guide.
  // When focus was in either, or had already fallen to the page body, it
  // moves to the nearest focusable container that stays, the page stage
  // where Discover shows the next step, so the reading position survives.
  useLayoutEffect(() => () => {
    const section = sectionRef.current;
    const active = document.activeElement;
    if (section === null || (active !== document.body && !section.contains(active))) return;
    const containers: HTMLElement[] = [];
    for (let node = section.parentElement; node !== null; node = node.parentElement) {
      if (node.getAttribute("tabindex") === "-1") containers.push(node);
    }
    queueMicrotask(() => {
      if (document.activeElement === document.body) containers.find((node) => node.isConnected)?.focus({ preventScroll: true });
    });
  }, []);
  return (
    <section ref={sectionRef} className="adoption-card" data-placement={placement === "below" ? "below" : undefined}
      aria-labelledby={namedByStage ? undefined : headingID} aria-label={namedByStage ? "Earlier check" : undefined}>
      <header className="adoption-head">
        <div className="adoption-title">
          {namedByStage ? null : <h2 id={headingID} tabIndex={-1} data-check-destination={tester === undefined ? "" : undefined}>Check whether the earlier commands stopped</h2>}
          <div className="adoption-meta">
            {repository === undefined ? null : <>
              <span>{repository.check === "baseline" ? "Baseline tests"
                : serviceBoundary ? "Service boundary check" : "Dependency check"}</span>
              <code>{repository.module_path}</code>
              <span>Commit <code>{shortCommit(repository.commit)}</code></span>
            </>}
            {tester === undefined ? null : <>
              <span>Acceptance tests</span>
              <span>{preparingTests ? `Build ${tester.build_number}, test preparation` : `Build ${tester.build_number}, report ${tester.report_number}`}</span>
            </>}
            <span>Started <time dateTime={check.started_at}>{started}</time></span>
          </div>
        </div>
      </header>
      <p className="adoption-baseline-copy">
        {preparingTests ? "Highbay couldn’t verify that all test preparation commands ended." : "Highbay couldn’t verify that all commands ended."}
      </p>
      <p className="adoption-baseline-copy" id={effectID}>{effectText}</p>
      {error === null ? null : <p className="workspace-error" role="alert">{error}</p>}
      <div className="adoption-actions">
        <LinkButton variant="text" aria-pressed={guideOpen || undefined} onClick={onOpenGuide}>
          How to check
        </LinkButton>
        {canConfirm ? (
          <WorkspaceWriteButton variant="secondary" aria-describedby={effectID} disabled={disabled || confirming}
            onClick={() => onConfirm(check.op_id)}>
            {confirming ? "Confirming…" : "Confirm commands stopped"}
          </WorkspaceWriteButton>
        ) : null}
      </div>
      {guideOpen ? (
        <DetailPane place="side" title="How to check that the earlier commands stopped" returnTo="the paused check"
          onClose={onCloseGuide}>
          {tester === undefined ? null : <>
            <p>{preparingTests ? "Test preparation" : "The check"} started <time dateTime={tester.started_at}>{started}</time>.</p>
            <p className="adoption-check-handoff">
              <strong>If someone else runs Highbay</strong>, ask them to check the computer.
              Share the start time, {preparingTests ? `Build ${tester.build_number} (test preparation)` : `Build ${tester.build_number}, report ${tester.report_number}`}, and operation <code>{tester.op_id}</code>.
              If traces are exported, the operator can find the {preparingTests ? "run" : "check"} under <code>highbay.check.op_id</code>.
              Leave the {preparingTests ? "preparation" : "check"} paused until they confirm the commands ended.
            </p>
            <p><strong>If you can check the computer yourself</strong></p>
          </>}
          <ol className="adoption-check-guide">
            <li>If the computer running Highbay restarted after {guideStart}, the commands have ended, and you can confirm.</li>
            <li>Otherwise, open the list of running programs on that computer, for example Activity Monitor on a Mac.</li>
            {preparingTests ? (
              <li>
                Look for <code>go</code>, the compiled design generator, <code>git</code>, <code>ssh</code>,
                download helpers (such as <code>git-remote-https</code>), and any programs they started.
              </li>
            ) : tester !== undefined ? (
              <li>
                Look for <code>go</code>, the generated suite command running with <code>--describe</code>,
                Git, download helpers, and any programs they started.
              </li>
            ) : repository?.check === "baseline" ? (
              <li>
                Look for programs this check could have started: <code>go</code>; the test programs it built, whose
                names end in <code>.test</code>; anything those tests start, for example a database, a web server or a
                browser; and downloads by <code>git</code>, <code>ssh</code> and their helpers.
              </li>
            ) : serviceBoundary ? (
              <li>
                Look for programs this check could have started: <code>go</code>, the compiled design program,
                and downloads by <code>git</code>, <code>ssh</code> and their helpers.
              </li>
            ) : (
              <li>
                Look for programs this check could have started: <code>go</code>, <code>git</code>, <code>ssh</code> and
                their helpers, such as <code>git-remote-https</code>.
              </li>
            )}
            <li>
              Names and start times are only clues and don’t prove which run started a program. Where start times are shown, a program that started
              before {guideStart} isn’t from this {preparingTests ? "preparation" : "check"}.
            </li>
            <li>
              If one is still running, wait for it to end, then look again.{" "}
              {tester === undefined
                ? "If you can’t tell, leave the check paused."
                : `If you’re unsure, leave the ${preparingTests ? "preparation" : "check"} paused and ask whoever runs Highbay on that computer.`}
            </li>
          </ol>
        </DetailPane>
      ) : null}
    </section>
  );
}

// testerConfirmationEffect explains the exact server-derived outcome of
// confirming a stopped Tester check or test preparation without repeating the
// heading and status warning.
function testerConfirmationEffect(confirmation: TesterCheckRecovery["confirmation"]): string {
  switch (confirmation) {
    case "prepare_tests":
      return "Confirming doesn’t stop running commands. Once confirmed, Highbay prepares the required tests again while this build is active.";
    case "resume_first":
      return "Resume the build first to confirm here. Highbay won’t start work while the build is paused.";
    case "release_copy":
      return "Confirming doesn’t stop running commands. Once confirmed, Highbay releases the Tester’s working copy.";
    case "fresh_report":
      return "Confirming doesn’t stop running commands. That lets the Tester use its working copy again.";
    default: {
      const exhaustive: never = confirmation;
      return exhaustive;
    }
  }
}
