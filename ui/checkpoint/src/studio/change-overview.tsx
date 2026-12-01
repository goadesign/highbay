// change-overview.tsx shows what the Change Card says about the revision on
// screen, folded into one line above the views: the summary. Opened, it
// gives the request in the user's own words, the Architect's note on the
// revision, what keeps working, the examples the change is checked
// against, and any questions of the earlier card format, which the Studio
// does not answer.

import React, { useState } from "react";
import { type StudioSubject, agreed, cardRevision } from "./studio-model";
import { plural } from "./words";

// ChangeOverview renders the overview of the change on screen, or nothing
// for the design in the repository. It starts open while questions of the
// earlier card format keep the change from being agreed, so the reason is
// in view.
export function ChangeOverview({ subject }: { subject: StudioSubject }) {
  const card = cardRevision(subject);
  // The card keeps the questions of an agreed revision for the record; only
  // a revision not agreed yet still has them to settle.
  const questions = agreed(subject) ? [] : (card?.ambiguities ?? []);
  const [open, setOpen] = useState(questions.length > 0);
  if (card === undefined) {
    return null;
  }
  return (
    <details
      className="studio-change-overview"
      open={open}
      onToggle={(event) => setOpen(event.currentTarget.open)}
    >
      <summary>
        <span className="studio-overview-label">This change:</span> {card.summary}
      </summary>
      <dl className="studio-overview-facts">
        <dt>What you asked for</dt>
        <dd className="studio-overview-prompt">{card.prompt}</dd>
        {card.revisionNote !== undefined && (
          <>
            <dt>The Architect's note</dt>
            <dd>{card.revisionNote}</dd>
          </>
        )}
        {card.preservedBehaviors.length > 0 && (
          <>
            <dt>Keeps working</dt>
            <dd>
              <ul className="studio-overview-kept">
                {card.preservedBehaviors.map((behavior, index) => (
                  <li key={index}>{behavior}</li>
                ))}
              </ul>
            </dd>
          </>
        )}
        {card.examples.length > 0 && (
          <>
            <dt>Checked against</dt>
            <dd>
              <ul className="studio-overview-examples">
                {card.examples.map((example) => (
                  <li key={example.id}>
                    <strong>{example.scenario}:</strong> {example.input_summary} <span aria-hidden="true">→</span>
                    <span className="highbay-visually-hidden"> expects </span> {example.expected_outcome}
                  </li>
                ))}
              </ul>
            </dd>
          </>
        )}
        {questions.length > 0 && (
          <>
            <dt>{plural(questions.length, "Question", "Questions")} the Studio cannot answer</dt>
            <dd>
              <p className="studio-overview-note">
                Ask the Architect, in the conversation, to turn {questions.length === 1 ? "it" : "them"} into Decisions
                you can answer here. The change cannot be agreed while {questions.length === 1 ? "it remains" : "they remain"}.
              </p>
              <ul className="studio-overview-questions">
                {questions.map((question) => (
                  <li key={question.id}>{question.question}</li>
                ))}
              </ul>
            </dd>
          </>
        )}
      </dl>
    </details>
  );
}
