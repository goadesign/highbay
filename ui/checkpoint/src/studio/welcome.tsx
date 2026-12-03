// welcome.tsx renders the stage of a project with nothing designed yet: the
// one question the Studio asks before there is anything to show, and how far
// the project's setup and the Architect's first draft are.

import React, { useId, useState } from "react";
import { Button } from "../components/shadcn";
import type { DraftProgress } from "./studio-model";
import { useUnsentDraft } from "./unsent";

// Welcome is the stage of a project with no design yet: one question, one
// field to answer it, and what answering commits to. onStartChange sends the
// goal and may return a promise: while it runs the form says so, a rejection
// keeps the goal and says why, and once it is taken the field is cleared.
// progress says how far the setup and the first draft are, when anything is
// under way.
export function Welcome({
  onStartChange,
  progress,
}: {
  onStartChange?: (goal: string) => Promise<void> | void;
  progress?: DraftProgress;
}) {
  const [goal, setGoal] = useState("");
  const [sending, setSending] = useState(false);
  const [failure, setFailure] = useState<string | undefined>(undefined);
  const fieldId = useId();
  const hintId = useId();
  const trimmed = goal.trim();
  useUnsentDraft("First goal", goal);
  const send = async (start: (goal: string) => Promise<void> | void) => {
    setSending(true);
    setFailure(undefined);
    try {
      await start(trimmed);
      setGoal("");
    } catch (problem) {
      setFailure(problem instanceof Error ? problem.message : String(problem));
    } finally {
      setSending(false);
    }
  };
  return (
    <form
      className="studio-welcome"
      onSubmit={(event) => {
        event.preventDefault();
        if (trimmed !== "" && !sending && onStartChange !== undefined) {
          void send(onStartChange);
        }
      }}
    >
      <h2 className="studio-welcome-title">What should this system do?</h2>
      {progress !== undefined && (
        <div className="studio-welcome-progress" role="status" data-failed={progress.failed ? "true" : "false"}>
          <p className="studio-change-detail">
            <strong>{progress.label}:</strong> {progress.detail}
          </p>
          {progress.diagnostic !== undefined && (
            <details className="studio-notice-details">
              <summary>What the design check found</summary>
              <pre className="studio-welcome-diagnostic" tabIndex={0}>
                {progress.diagnostic}
              </pre>
            </details>
          )}
        </div>
      )}
      <label className="studio-welcome-label" htmlFor={fieldId}>
        Describe the first thing it must do, in your own words. The Architect turns it into flows and services you
        review here.
      </label>
      <textarea
        id={fieldId}
        className="highbay-input studio-welcome-goal"
        rows={5}
        value={goal}
        readOnly={sending}
        aria-describedby={hintId}
        onChange={(event) => setGoal(event.target.value)}
        onKeyDown={(event) => {
          // Cmd+Enter or Ctrl+Enter sends, as in the composer.
          if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) {
            event.preventDefault();
            event.currentTarget.form?.requestSubmit();
          }
        }}
      />
      <p id={hintId} className="studio-welcome-hint">
        For example: “When a paging alert arrives, open an incident, find the likely cause, and propose a rollback.”
        Nothing is built until you agree to the design.
      </p>
      {sending && (
        <p className="studio-change-detail studio-welcome-sending" role="status">
          Sending to the Architect…
        </p>
      )}
      {failure !== undefined && (
        <p className="studio-change-error" role="alert">
          That did not go through: {failure}
        </p>
      )}
      <Button variant="primary" type="submit" disabled={trimmed === "" || sending || onStartChange === undefined}>
        Start designing
      </Button>
    </form>
  );
}
