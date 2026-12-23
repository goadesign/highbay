// This file shows the step Highbay needs after it lost track of a repository
// check: Highbay couldn't verify that the check's commands ended, so queued
// repository work waits until the person confirms on the machine that runs
// Highbay that they did.
import React, { useLayoutEffect, useRef } from "react";
import { checkStartedLabel, shortCommit } from "../../domain/adoption";
import type { UnconfirmedCheck } from "../../types";
import { Button, DetailPane, LinkButton } from "../../ui";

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
  check: UnconfirmedCheck;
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
  const started = checkStartedLabel(check.started_at);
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
          {namedByStage ? null : <h2 id={headingID}>Check whether the earlier commands stopped</h2>}
          <div className="adoption-meta">
            <span>{check.check === "baseline" ? "Baseline tests" : "Dependency check"}</span>
            <code>{check.module_path}</code>
            <span>Commit <code>{shortCommit(check.commit)}</code></span>
            <span>Started <time dateTime={check.started_at}>{started}</time></span>
          </div>
        </div>
      </header>
      <p className="adoption-baseline-copy">Highbay couldn’t verify that all commands ended.</p>
      <p className="adoption-baseline-copy" id={effectID}>
        Confirm only if the commands have ended. Highbay will remove this check’s temporary files and resume queued work.
      </p>
      {error === null ? null : <p className="workspace-error" role="alert">{error}</p>}
      <div className="adoption-actions">
        <LinkButton variant="text" aria-pressed={guideOpen || undefined} onClick={onOpenGuide}>
          How to check
        </LinkButton>
        <Button variant="secondary" aria-describedby={effectID} disabled={disabled || confirming}
          onClick={() => onConfirm(check.op_id)}>
          {confirming ? "Confirming…" : "Confirm commands stopped"}
        </Button>
      </div>
      {guideOpen ? (
        <DetailPane place="side" title="How to check that the earlier commands stopped" returnTo="the paused check"
          onClose={onCloseGuide}>
          <div className="adoption-check-guide">
            <p>If the computer running Highbay restarted after {started}, the commands have ended.</p>
            {check.check === "baseline" ? (
              <p>
                Otherwise, check the programs running on that computer, for example in Activity Monitor on a Mac, for
                commands this check started: <code>go</code>, the test programs it built, whose names end
                in <code>.test</code>, and downloads by <code>git</code>, <code>ssh</code> and their helpers. Names
                alone can’t identify a check. Where start times are shown, a program that started
                before {started} isn’t from this check.
              </p>
            ) : (
              <p>
                Otherwise, check the programs running on that computer, for example in Activity Monitor on a Mac, for
                downloads this check started: <code>go</code>, <code>git</code>, <code>ssh</code> and their helpers,
                such as <code>git-remote-https</code>. Names alone can’t identify a check. Where start times are
                shown, a program that started before {started} isn’t from this check.
              </p>
            )}
            <p>
              If you’re unsure, leave the check paused. Confirming removes temporary files and lets queued work
              resume. It doesn’t stop programs.
            </p>
          </div>
        </DetailPane>
      ) : null}
    </section>
  );
}
