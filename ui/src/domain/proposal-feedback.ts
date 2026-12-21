// Proposal feedback keeps browser drafts and question references on the exact
// evaluated revision and subject the person chose.
import { draftKey, saveStoredValue, storedKeys, storedValue } from "../browser-storage";
import type { DesignChangeSubject, TeamMessage, TeamSnapshot } from "../types";
import { teamMessageRefMatches } from "./conversation";
import type { CorrectionTarget } from "./corrections";

export interface ProposalFeedbackSubject {
  changeID: string;
  revision: string;
  target: CorrectionTarget;
}

interface ProposalQuestionSubject extends ProposalFeedbackSubject {
  location: string;
}

type QuestionTeam = Pick<TeamSnapshot, "team" | "channel">;

// designChangeSubject translates the selected proposal row into the server's
// subject. An assumption belongs to its step. Discover outcomes have no
// evaluated proposal subject.
export function designChangeSubject(
  [kind, key, child]: CorrectionTarget,
): DesignChangeSubject | undefined {
  switch (kind) {
    case "scope": return { target: { kind } };
    case "flow": return { target: { kind, flow_key: key } };
    case "example": return { target: { kind, flow_key: key, example_key: child } };
    case "step":
    case "assumption": return { target: { kind: "step", flow_key: key, step_key: child } };
    case "outcome": return undefined;
  }
}

// proposalQuestionDraftKey keeps a question separate from a change draft on
// the same subject.
export function proposalQuestionDraftKey(scope: string, subject: ProposalQuestionSubject): string {
  return draftKey(scope, "proposal-question-draft:") + JSON.stringify([subject.changeID, subject.revision, subject.target, subject.location]);
}

// rememberProposalQuestion stores only the accepted post's identity. Chorus
// owns the words and replies, which the workspace reads from the conversation.
export function rememberProposalQuestion(
  scope: string, team: QuestionTeam, subject: ProposalQuestionSubject, message: TeamMessage,
) {
  if (message.sender_role !== "you" || message.target !== team.channel) return;
  const prefix = questionPrefix(scope, team, subject.changeID, subject.revision);
  const subjectKey = JSON.stringify([subject.target, subject.location]) + ":";
  const messageKey = JSON.stringify([message.seq, message.sent_at_ms, message.sender]);
  saveStoredValue(prefix + subjectKey + messageKey, message.id);
}

// hasProposalQuestions limits the conversation read to a proposal for which
// this browser has a question reference.
export function hasProposalQuestions(scope: string, team: QuestionTeam, changeID: string): boolean {
  return storedKeys(questionPrefix(scope, team, changeID)).length > 0;
}

// proposalQuestionThreads reads each known question and its Architect replies.
// A channel sequence must still identify the recorded original before it can
// identify replies. An unavailable original has no displayed replies.
export function proposalQuestionThreads(
  scope: string, team: QuestionTeam, subject: ProposalQuestionSubject, messages: readonly TeamMessage[],
) {
  const prefix = questionPrefix(scope, team, subject.changeID, subject.revision) + JSON.stringify([subject.target, subject.location]) + ":";
  return storedKeys(prefix).flatMap((key) => {
    const identity = parseQuestionIdentity(key.slice(prefix.length));
    const id = storedValue(key);
    if (identity === undefined || id === null) return [];
    const [seq, sent_at_ms, sender] = identity;
    const post = messages.find((message) => message.id === id && message.sender === sender && message.sender_role === "you" &&
      teamMessageRefMatches(message, { channel: team.channel, seq, sent_at_ms }));
    const replies = post === undefined ? [] : messages.filter((message) =>
      message.target === post.target && message.reply_to === post.seq && message.seq > post.seq &&
      message.sent_at_ms >= post.sent_at_ms && message.sender_role === "guide");
    return [{ id, seq, post, replies }];
  }).sort((left, right) => left.seq - right.seq);
}

function questionPrefix(scope: string, team: QuestionTeam, changeID: string, revision?: string): string {
  const prefix = draftKey(scope, "proposal-question:") + JSON.stringify([team.team, team.channel, changeID]) + ":";
  return revision === undefined ? prefix : prefix + JSON.stringify(revision) + ":";
}

function parseQuestionIdentity(saved: string): [number, number, string] | undefined {
  try {
    const value: unknown = JSON.parse(saved);
    if (!Array.isArray(value)) return undefined;
    const [seq, sentAt, sender]: unknown[] = value;
    if (value.length !== 3 || typeof seq !== "number" || !Number.isSafeInteger(seq) || seq <= 0 ||
      typeof sentAt !== "number" || !Number.isSafeInteger(sentAt) || sentAt <= 0 || typeof sender !== "string" || sender === "") return undefined;
    return [seq, sentAt, sender];
  } catch {
    return undefined;
  }
}
