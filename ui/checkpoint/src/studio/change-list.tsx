// change-list.tsx lists what the change on screen adds, changes and removes
// in the system, one line per item with the part of the design it is in.
// The change overview lists it under What it changes; Flows leads with it
// when the change leaves the flows as they were.

import React from "react";
import type { StudioSnapshotResult } from "../types";
import { Badge } from "../components/shadcn";
import { MARK_TONES, MARK_WORDS, changeLines } from "./change-marks";

// ChangeList renders the change's lines in a list with the class given, or
// nothing when the change changes nothing.
export function ChangeList({ studio, className }: { studio: StudioSnapshotResult; className: string }) {
  const lines = changeLines(studio);
  if (lines.length === 0) {
    return null;
  }
  return (
    <ul className={className}>
      {lines.map((line, index) => (
        <li key={index} data-change={line.change}>
          <Badge variant={MARK_TONES[line.change]}>{MARK_WORDS[line.change]}</Badge> {line.kind}: {line.title}
          {line.within !== undefined && <span className="studio-overview-within"> (in {line.within})</span>}
        </li>
      ))}
    </ul>
  );
}
