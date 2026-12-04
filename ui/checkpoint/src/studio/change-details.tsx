// change-details.tsx shows, at the top of the Changes drawer, what the
// Change Card says about the revision on screen: its summary, the request in
// the user's own words, what it changes in the system and against what, the
// Architect's note on the revision, what keeps working, and the examples the
// change is checked against. The user opens it from the change switcher of
// the Studio bar; nothing of it is shown above the views.

import React, { useEffect, useId, useRef } from "react";
import { changeShortTitle } from "../components/role-labels";
import { ChangeList } from "./change-list";
import { changeCount, comparedWithWords } from "./change-marks";
import { type StudioSubject, cardRevision } from "./studio-model";
import { plural } from "./words";

// SwitcherWords is what the bar's change switcher says of the change on
// screen: its short title (label); how many changes it makes to the design
// when it is compared with a baseline and makes some (count, such as "7
// changes"), shown after the title; its name for assistive technology
// (name); and the text shown on hover (title), undefined with no change.
export interface SwitcherWords {
  readonly label: string;
  readonly count: string | undefined;
  readonly name: string;
  readonly title: string | undefined;
}

// changeHeading names the change on screen for the user: "Your request" for
// a first design, which has no earlier design to compare with, and "This
// change" for a change to an earlier design (the commit it started from, or
// the revision agreed before it). The bar's change switcher and the details
// use the same name.
export function changeHeading(subject: StudioSubject): "Your request" | "This change" {
  return subject.studio.compared_with === "none" ? "Your request" : "This change";
}

// switcherWords words the bar's change switcher for the subject on screen:
// "Changes" with no change open; otherwise the change's short title, with
// the count of what it changes after it, and, for its name and its hover
// text, the whole summary followed by that count, such as "Changes. This
// change: Filter error spans by release tag (7 changes to the design)".
export function switcherWords(subject: StudioSubject): SwitcherWords {
  const change = subject.change;
  if (change === null) {
    return { label: "Changes", count: undefined, name: "Changes", title: undefined };
  }
  const changed = changeCount(subject.studio);
  const count = changed === 0 ? undefined : plural(changed, "change", "changes");
  const whole = change.summary + (count === undefined ? "" : " (" + count + " to the design)");
  return {
    label: changeShortTitle(change.summary, change.change_id, 48),
    count,
    name: "Changes. " + changeHeading(subject) + ": " + whole,
    title: whole,
  };
}

// ChangeDetails renders what the Change Card says about the revision on
// screen, or nothing when no change is open. The request in the user's words
// is left out when it says no more than the summary above it. With
// showChanges, the row of what the change changes is brought to the top of
// what scrolls the details as they first show (below what stays over them,
// such as the Changes drawer's head), as when the user asked to see the
// changes. That row says how many changes it lists, as the bar's change
// switcher does: "7 changes, compared with commit aaaaaaa.".
export function ChangeDetails({ subject, showChanges }: { subject: StudioSubject; showChanges: boolean }) {
  const headingId = useId();
  const changesRow = useRef<HTMLElement>(null);
  useEffect(() => {
    if (showChanges) {
      changesRow.current?.scrollIntoView({ block: "start" });
    }
  }, []);
  const card = cardRevision(subject);
  if (card === undefined) {
    return null;
  }
  const against = comparedWithWords(subject.studio);
  const changed = changeCount(subject.studio);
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
              <dt ref={changesRow}>What it changes</dt>
              {/* How many changes, as the bar's change switcher counts them,
                  which a phone's bar has no room for. */}
              <dd>
                {changed === 0 ? (
                  <>
                    <p className="studio-overview-note">Compared with {against}.</p>
                    <p className="studio-overview-note">Nothing in the system changes.</p>
                  </>
                ) : (
                  <>
                    <p className="studio-overview-note">
                      {plural(changed, "change", "changes")}, compared with {against}.
                    </p>
                    <ChangeList studio={subject.studio} className="studio-overview-changes" />
                  </>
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
