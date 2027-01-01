// Proposal and Walk use these same reviewed values and save outcomes.
import React, { useLayoutEffect, useRef } from "react";
import { earlierRevisionTitle } from "../../domain/earlier-requests";
import { changeRevisionKey, type WorkspaceAddress } from "../../domain/journey";
import { Alert, WorkspaceLink } from "../../ui";
import type { AgreementReviewAction, ReviewedProposal } from "../../workspace-agreement-review";
import type { ProposalActionNotice } from "../../workspace-build-admission";
import type { WorkspaceOverview } from "../../types";

// hasAgreementReviewValues reports whether this agreement needs room for its terms.
export function hasAgreementReviewValues(proposals: readonly ReviewedProposal[]): boolean {
  return proposals.length > 1 || proposals.some(({ review }) =>
    review.choices.length > 0 || review.removals.length > 0 || review.examples.length > 0 ||
    review.answers.length > 0);
}

// AgreementReviewValues shows the choices, removals and examples each request saves.
export function AgreementReviewValues({ proposals }: { proposals: readonly ReviewedProposal[] }) {
  if (!hasAgreementReviewValues(proposals)) return null;
  const Heading = proposals.length > 1 ? "h4" : "h3";
  return <section aria-label="Agreement review">
    {proposals.length > 1 ? <p>Highbay saves your agreement for each request in this order.</p> : null}
    {proposals.map(({ review, subject, title }) => <div key={changeRevisionKey(subject)}>
      {proposals.length > 1 ? <h3>{title}</h3> : null}
      {review.choices.length === 0 && review.answers.length === 0 ? null : <>
        <Heading>Choices to save</Heading>
        <ul className="proposal-source-revisions">
          {review.choices.map((choice) => <li key={choice.decision_key}>
            <div>{choice.question}</div>
            <strong>{choice.answer}</strong>
            {choice.commitment === undefined || choice.commitment === choice.answer ? null : <div>{choice.commitment}</div>}
          </li>)}
          {review.answers.map(({ question_id, question, answer }) => <li key={question_id}>
            <div>{question}</div><strong>{answer}</strong>
          </li>)}
        </ul>
      </>}
      {review.removals.length === 0 ? null : <>
        <Heading>Earlier choices to end</Heading>
        <ul className="proposal-source-revisions">{review.removals.map(({ decision_key, question, previous }) => <li key={decision_key}>
          <div>{question}</div>
          <strong>{previous.option}</strong>
          {previous.commitment === previous.option ? null : <div>{previous.commitment}</div>}
        </li>)}</ul>
      </>}
      {review.examples.length === 0 ? null : <>
        <Heading>Examples to save</Heading>
        <ul className="proposal-source-revisions">{review.examples.map((example) => <li key={example.id}>
          <strong>{example.scenario}</strong>
          <div>{example.input_summary}</div>
          <div>{example.expected_outcome}</div>
        </li>)}</ul>
      </>}
    </div>)}
  </section>;
}

// AgreementAttemptMessage identifies exact saved work and the request that stopped the group.
export function AgreementAttemptMessage({ notice, onNavigate }: {
  notice: ProposalActionNotice;
  onNavigate: (address: WorkspaceAddress) => void;
}) {
  return <>
    {notice.savedEarlier === undefined || notice.savedEarlier.length === 0 ? null : <>
      Saved your agreement on {notice.savedEarlier.map((saved, index) => <React.Fragment key={changeRevisionKey(saved)}>
        {index === 0 ? "" : ", "}<WorkspaceLink address={{
          kind: "change", id: saved.change_id, proposal: { revision: saved.request_revision, saved: true },
        }} onNavigate={onNavigate}>{saved.title}</WorkspaceLink>
      </React.Fragment>)}. {notice.build === "start" ? "No build started. " : notice.build === "update" ? "Nothing was added to the build. " : ""}
    </>}
    {notice.message}
    {notice.earlier === undefined ? null : <> {" "}<WorkspaceLink variant="accent" address={{
      kind: "change", id: notice.earlier.change_id, proposal: { revision: notice.earlier.request_revision },
    }} onNavigate={onNavigate}>Open {notice.earlier.title}</WorkspaceLink></>}
  </>;
}

export interface ProposalAgreementReviewProps {
  action: AgreementReviewAction;
  workspace: WorkspaceOverview;
}

// ProposalAgreementReview shows the difference before a new Agreement can be sent.
export function ProposalAgreementReview({ action, workspace, onNavigate }: ProposalAgreementReviewProps & {
  onNavigate: (address: WorkspaceAddress) => void;
}) {
  const heading = useRef<HTMLHeadingElement>(null);
  const previous = useRef(action.phase);
  const attempted = action.notice !== undefined;
  useLayoutEffect(() => {
    if ((action.phase === "shown" && (previous.current === "review" || previous.current === "reading")) ||
      (action.phase === "retry" && previous.current === "reading") ||
      (action.phase === "review" && document.activeElement === document.body)) heading.current?.focus();
    previous.current = action.phase;
  }, [action.phase, attempted]);
  const caption = action.phase === "reading" ? "Checking updated choices…"
    : action.phase === "retry" ? "Couldn’t refresh this proposal"
      : action.phase === "review" ? "Choices changed before you agreed" : "Updated choices";
  return <Alert role={attempted && action.phase !== "shown" ? "alert" : "status"}
    variant={action.phase === "retry" || action.phase === "review" ? "warning" : "default"}>
    <h3 ref={heading} tabIndex={-1}>{caption}</h3>
    {action.notice === undefined ? null : <p><AgreementAttemptMessage notice={action.notice} onNavigate={onNavigate} /></p>}
    {action.phase === "shown" && action.notice === undefined && !action.changes.some(({ saved }) => saved)
      ? <p>Review the updated choices below before agreeing.</p> : null}
    {action.phase !== "review" && action.phase !== "shown" ? null : action.changes.map(({ change_id, request_revision, title, saved, before, after, savedChoices }) => {
      const ref = { change_id, request_revision };
      const savedEarlier = action.notice?.savedEarlier?.find((item) => item.change_id === change_id);
      const name = title ?? savedEarlier?.title ?? earlierRevisionTitle(workspace, ref);
      if (action.phase === "shown" && !saved) return null;
      const earlierChoices = new Map(before?.choices.map(({ decision_key, answer }) => [decision_key, answer]));
      const earlierAnswers = new Map(before?.answers.map(({ question_id, answer }) => [question_id, answer]));
      const changed = [
        ...(after?.choices ?? []).map(({ decision_key, question, answer }) => ({
          key: `decision:${decision_key}`, question, answer, prior: earlierChoices.get(decision_key),
        })),
        ...(after?.answers ?? []).map(({ question_id, question, answer }) => ({
          key: `question:${question_id}`, question, answer, prior: earlierAnswers.get(question_id),
        })),
      ].filter(({ answer, prior }) => prior !== undefined && prior !== answer);
      const values = (review: NonNullable<typeof after>) => [review.answers, review.choices, review.removals, review.examples];
      const valuesChanged = before !== undefined && after !== undefined && JSON.stringify(values(before)) !== JSON.stringify(values(after));
      return <div key={changeRevisionKey(ref)}>
        <p>{saved ? <WorkspaceLink address={{ kind: "change", id: change_id, proposal: { revision: request_revision, saved: true } }}
          onNavigate={onNavigate}>{name === undefined ? "Open the updated earlier agreement" : `Current version of ${name}`}</WorkspaceLink>
          : name ?? "An earlier request changed"}</p>
        {action.phase === "shown" ? savedChoices === undefined || savedChoices.length === 0 ? null :
          <ul className="proposal-source-revisions">{savedChoices.map((choice) => <li key={choice.decision_key}>
            <div>{choice.question}</div>
            <strong>{choice.answer}</strong>
            {choice.commitment === undefined || choice.commitment === choice.answer ? null : <div>{choice.commitment}</div>}
          </li>)}</ul> : changed.length === 0 ? valuesChanged ? <p>Choices or examples changed.</p> : null :
          <ul className="proposal-source-revisions">{changed.map(({ key, question, answer, prior }) =>
            <li key={key}>{question} <strong>{prior}</strong> changed to <strong>{answer}</strong>.</li>)}</ul>}
      </div>;
    })}
  </Alert>;
}
