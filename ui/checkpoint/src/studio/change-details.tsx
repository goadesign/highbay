// change-details.tsx shows, at the top of the Changes drawer, what the
// Change Card says about the revision on screen: its summary, the request in
// the user's own words, what it changes in the system and against what, the
// Architect's note on the revision, what keeps working, and the examples the
// change is checked against. The user opens it from the change switcher of
// the Studio bar; nothing of it is shown above the views.

import React, { useId } from "react";
import { ChangeList } from "./change-list";
import { changeLines, comparedWithWords } from "./change-marks";
import { type StudioSubject, cardRevision } from "./studio-model";

// changeHeading names the change on screen for the user: "Your request" for
// a first design, which has no earlier design to compare with, and "This
// change" for a change to an earlier design (the commit it started from, or
// the revision agreed before it). The bar's change switcher and the details
// use the same name.
export function changeHeading(subject: StudioSubject): "Your request" | "This change" {
  return subject.studio.compared_with === "none" ? "Your request" : "This change";
}

// ChangeDetails renders what the Change Card says about the revision on
// screen, or nothing when no change is open. The request in the user's words
// is left out when it says no more than the summary above it.
export function ChangeDetails({ subject }: { subject: StudioSubject }) {
  const headingId = useId();
  const card = cardRevision(subject);
  if (card === undefined) {
    return null;
  }
  const against = comparedWithWords(subject.studio);
  const lines = changeLines(subject.studio);
  const asked = card.prompt.trim() !== card.summary.trim();
  return (
    <section className="studio-change-details" aria-labelledby={headingId}>
      <h3 id={headingId} className="studio-change-group-title">
        {changeHeading(subject)}
      </h3>
      <p className="studio-details-summary">{card.summary}</p>
      {(asked ||
        against !== undefined ||
        card.revisionNote !== undefined ||
        card.preservedBehaviors.length > 0 ||
        card.examples.length > 0) && (
        <dl className="studio-overview-facts">
          {asked && (
            <>
              <dt>What you asked for</dt>
              <dd className="studio-overview-prompt">{card.prompt}</dd>
            </>
          )}
          {against !== undefined && (
            <>
              <dt>What it changes</dt>
              <dd>
                <p className="studio-overview-note">Compared with {against}.</p>
                {lines.length === 0 ? (
                  <p className="studio-overview-note">Nothing in the system changes.</p>
                ) : (
                  <ChangeList studio={subject.studio} className="studio-overview-changes" />
                )}
              </dd>
            </>
          )}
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
        </dl>
      )}
    </section>
  );
}
