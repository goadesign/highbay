// welcome.tsx renders the stage of a project with nothing designed yet: the
// one question the Studio asks before there is anything to show.

import React, { useId, useState } from "react";
import { Button } from "../components/shadcn";

// Welcome is the stage of a project with no design yet: one question, one
// field to answer it, and what answering commits to.
export function Welcome({ onStartChange }: { onStartChange?: (goal: string) => void }) {
  const [goal, setGoal] = useState("");
  const fieldId = useId();
  const hintId = useId();
  const trimmed = goal.trim();
  return (
    <form
      className="studio-welcome"
      onSubmit={(event) => {
        event.preventDefault();
        if (trimmed !== "") {
          onStartChange?.(trimmed);
        }
      }}
    >
      <h2 className="studio-welcome-title">What should this system do?</h2>
      <label className="studio-welcome-label" htmlFor={fieldId}>
        Describe the first thing it must do, in your own words. The Architect turns it into flows and services you
        review here.
      </label>
      <textarea
        id={fieldId}
        className="highbay-input studio-welcome-goal"
        rows={5}
        value={goal}
        aria-describedby={hintId}
        onChange={(event) => setGoal(event.target.value)}
      />
      <p id={hintId} className="studio-welcome-hint">
        For example: “When a paging alert arrives, open an incident, find the likely cause, and propose a rollback.”
        Nothing is built until you agree to the design.
      </p>
      <Button variant="primary" type="submit" disabled={trimmed === ""}>
        Start designing
      </Button>
    </form>
  );
}
