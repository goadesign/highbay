// change-list.tsx lists what the change on screen adds, changes and removes
// in the system, one line per item with the part of the design it is in,
// and under it what the item said before and says after the change, with
// the words that differ marked. The change overview lists it under What it
// changes; Flows leads with it when the change leaves the flows as they
// were.

import React from "react";
import type { StudioSnapshotResult } from "../types";
import { Badge } from "../components/shadcn";
import { type ChangeLine, MARK_TONES, MARK_WORDS, changeLines } from "./change-marks";
import { type DiffPart, wordDiff } from "./text-diff";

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
          <span>
            <Badge variant={MARK_TONES[line.change]}>{MARK_WORDS[line.change]}</Badge> {line.kind}: {line.title}
            {line.within !== undefined && <span className="studio-overview-within"> (in {line.within})</span>}
          </span>
          <ChangeDetail line={line} />
        </li>
      ))}
    </ul>
  );
}

// ChangeDetail shows what the item of one line said before the change and
// says after it. An added item has only what it says and a removed one what
// it said, under its title. A changed item has both, the words that differ
// marked; a changed document whose change only puts lines in, or only takes
// lines out, has those lines alone. Nothing shows when the server gives
// neither.
function ChangeDetail({ line }: { line: ChangeLine }) {
  if (line.before !== undefined && line.after !== undefined) {
    const diff = wordDiff(line.before, line.after);
    return (
      <dl className="studio-change-detail">
        <div>
          <dt>Before</dt>
          <dd data-side="before">
            <DiffText parts={diff.before} Mark="del" />
          </dd>
        </div>
        <div>
          <dt>After</dt>
          <dd data-side="after">
            <DiffText parts={diff.after} Mark="ins" />
          </dd>
        </div>
      </dl>
    );
  }
  const text = line.after ?? line.before;
  if (text === undefined) {
    return null;
  }
  if (line.change !== "changed") {
    return <p className="studio-change-detail">{text}</p>;
  }
  return (
    <dl className="studio-change-detail">
      <div>
        <dt>{line.after === undefined ? "Takes out" : "Adds"}</dt>
        <dd data-side={line.after === undefined ? "before" : "after"}>{text}</dd>
      </div>
    </dl>
  );
}

// DiffText renders one side of a word diff, the runs the other side lacks
// in the element Mark names: del for what the change took out, ins for
// what it put in.
function DiffText({ parts, Mark }: { parts: readonly DiffPart[]; Mark: "del" | "ins" }) {
  return (
    <>
      {parts.map((part, index) => (part.differs ? <Mark key={index}>{part.text}</Mark> : <React.Fragment key={index}>{part.text}</React.Fragment>))}
    </>
  );
}
