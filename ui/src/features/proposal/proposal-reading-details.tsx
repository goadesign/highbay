import React from "react";
import type { CorrectionRow, CorrectionTarget } from "../../domain/corrections";
import type { WorkspaceAddress } from "../../domain/journey";
import { DetailPane, Icon, LinkButton, renderMessageMarkdown } from "../../ui";
import { EarlierDecision, appliedFinalizedPromise, type ProposalQuestionItem } from "./decision-stepper";

interface ReadingDetail {
  returnTo: string;
  opener?: HTMLElement;
  disabled: boolean;
  onClose: () => void;
}

// ProposalAnswersDetail shows previous decisions with a way back to edit an
// answer or to reopen an earlier decision that applies to this proposal.
export function ProposalAnswersDetail({
  returnTo, opener, disabled, onClose, answered, earlier, activeKey, words, onDecision, onNavigate,
}: ReadingDetail & {
  answered: readonly ProposalQuestionItem[];
  earlier: readonly ProposalQuestionItem[];
  activeKey?: string;
  words: string;
  onDecision: (key: string) => void;
  onNavigate: (address: WorkspaceAddress) => void;
}) {
  return <DetailPane place="rail" title={earlier.length > 0 ? "Design decisions" : "Your answers"}
    returnTo={returnTo} returnFocusTo={opener} onClose={onClose}>
    {answered.length === 0 ? null : <p className="dp-lead">Changing an answer updates the proposal.</p>}
    {answered.map((item) => {
      const promise = appliedFinalizedPromise(item);
      const marked = item.key === activeKey;
      return <article className="dp-entry" key={item.key} data-mark={marked || undefined}>
        {marked ? <span className="dp-tag">On the page now</span> : null}
        <p className="dp-q">{item.text}</p>
        {item.answer === undefined ? null : <p className="dp-a">{renderMessageMarkdown(item.answer, { softBreak: "space" })}</p>}
        {promise === undefined ? null : <p>This draft promises: {promise}</p>}
        {!marked || words.trim() === "" ? null : <div className="dp-unsent"><span>Your unsent answer</span><p>{words}</p></div>}
        <div className="dp-actions">
          <LinkButton variant="text" aria-label={"Edit answer: " + item.text} disabled={disabled}
            onClick={() => { onClose(); onDecision(item.key); }}>Edit answer</LinkButton>
        </div>
      </article>;
    })}
    {earlier.map((item) => item.earlier === undefined ? null : <article className="dp-entry" key={item.key}>
      <p className="dp-q">{item.text}</p>
      <EarlierDecision decisionKey={item.key} standing={item.earlier} implemented={item.decision?.options.find((option) => option.in_draft)}
        onNavigate={(target) => { onClose(); onNavigate(target); }} />
    </article>)}
  </DetailPane>;
}

// ProposalAssumptionsDetail places each correction beside the specific flow
// step and assumption the person is referring to.
export function ProposalAssumptionsDetail({ returnTo, opener, disabled, onClose, rows, open, onToggle, renderCorrection }: ReadingDetail & {
  rows: readonly { text: string; location: string; row: CorrectionRow }[];
  open: (target: CorrectionTarget) => boolean;
  onToggle: (row: CorrectionRow) => void;
  renderCorrection: (target: CorrectionTarget) => React.ReactNode;
}) {
  return <DetailPane place="rail" title="What the Architect assumed" returnTo={returnTo} returnFocusTo={opener} onClose={onClose}>
    <p className="dp-lead">
      {rows.length === 1 ? "One detail" : `${rows.length} details`} your request leaves to common sense. Each is written as what will happen. Change any of them by saying what should happen instead.
    </p>
    {rows.map(({ text, location, row }) => <article className="dp-entry" key={JSON.stringify(row.target)}>
      <h3>{text}</h3>
      <p>{location}</p>
      <div className="dp-actions">
        <LinkButton variant="text" aria-label={`Request a change to ${text}, ${location}`} aria-expanded={open(row.target)}
          disabled={disabled} onClick={() => onToggle(row)}><Icon name="request" /> Request a change</LinkButton>
      </div>
      {renderCorrection(row.target)}
    </article>)}
  </DetailPane>;
}
