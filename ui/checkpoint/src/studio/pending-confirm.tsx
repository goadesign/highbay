// pending-confirm.tsx asks the user to confirm going ahead (agreeing,
// adopting a revision, or landing a build) while the Architect has not yet
// made the changes the user asked for on steps of the design. The server's
// verdict does not know of those requests, so the page asks.

import React, { useEffect, useRef } from "react";
import { Button } from "../components/shadcn";
import { plural } from "./words";

// PendingConfirm renders the question, naming the steps (pending), what
// going ahead does (consequence), and two buttons: wait, which comes first
// and takes the keyboard when the question appears, and go ahead, labelled
// goAhead.
export function PendingConfirm({
  pending,
  consequence,
  goAhead,
  onGoAhead,
  onWait,
}: {
  pending: readonly string[];
  consequence: string;
  goAhead: string;
  onGoAhead: () => void;
  onWait: () => void;
}) {
  const first = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    first.current?.focus();
  }, []);
  return (
    <div
      className="studio-pending-confirm"
      role="group"
      aria-label="Confirm before the Architect answers"
      onKeyDown={(event) => {
        if (event.key === "Escape") {
          event.stopPropagation();
          onWait();
        }
      }}
    >
      <p>{pendingWords(pending) + " " + consequence}</p>
      <span className="studio-change-actions">
        <Button ref={first} variant="ghost" className="studio-pending-wait" onClick={onWait}>
          Wait for the Architect
        </Button>
        <Button className="studio-pending-go" onClick={onGoAhead}>
          {goAhead}
        </Button>
      </span>
    </div>
  );
}

// pendingWords says which steps the user asked the Architect to change and
// that the design does not show the change yet.
export function pendingWords(pending: readonly string[]): string {
  return (
    "You asked the Architect to change " +
    plural(pending.length, "step", "steps") +
    " (" +
    pending.join(", ") +
    "), and the design does not show " +
    (pending.length === 1 ? "that change" : "those changes") +
    " yet."
  );
}
