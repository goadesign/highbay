// What the person hasn't read in Project channel. Project channel shows two
// conversations, the project's #channel and the person's inbox. Chorus
// numbers each one's posts, and an ordinary stream replacement starts a new
// generation that numbers from 1 again. The server marks the posts that can
// be unread: readable posts from someone other than the person, which carry
// their generation. The page keeps the person's read marks
// (features/agents/read-marks.ts). The closed Agents row and Project channel
// both ask this file what is unread, so they never disagree.

import type { ConversationActivity, TeamMessage } from "../types";

// ReadMarks maps a mark's name (markName) to the highest Chorus number the
// person has seen there. Zero means they have seen nothing there yet.
export type ReadMarks = ReadonlyMap<string, number>;

// firstMarks returns the marks the page records the first time this browser
// profile sees a conversation: a mark at its newest incoming post, so earlier
// posts are not new, or, while it has none, a record that it was seen empty,
// so its first incoming post will be new. Conversations seen before keep
// their marks. It returns an empty map when nothing is new.
export function firstMarks(marks: ReadMarks, activity: ConversationActivity): Map<string, number> {
  const first = new Map<string, number>();
  for (const position of [activity.channel, activity.inbox]) {
    if (seenBefore(marks, position.target)) continue;
    first.set(markName(position.target, position.generation), position.latest_incoming_seq);
  }
  return first;
}

// hasUnread reports whether either conversation has an incoming post after
// the person's mark in its generation.
export function hasUnread(marks: ReadMarks, activity: ConversationActivity): boolean {
  return [activity.channel, activity.inbox].some((position) => {
    if (position.generation === undefined) return false;
    const seen = markIn(marks, position.target, position.generation);
    return seen !== undefined && position.latest_incoming_seq > seen;
  });
}

// firstUnread returns the earliest loaded post the person hasn't read, where
// opening Project channel from "New messages" lands. It returns undefined
// when no loaded post is unread, for example after Chorus dropped them.
export function firstUnread(marks: ReadMarks, messages: readonly TeamMessage[]): TeamMessage | undefined {
  return messages.find((message) => isUnread(marks, message));
}

// unreadCount counts the loaded posts the person hasn't read.
export function unreadCount(marks: ReadMarks, messages: readonly TeamMessage[]): number {
  return messages.filter((message) => isUnread(marks, message)).length;
}

// readThrough returns the marks after the person has read every post in
// shown, the posts Project channel displayed. Each post moves only the mark of
// its own conversation and generation, so a stale transcript cannot mark a
// later generation read.
export function readThrough(shown: readonly TeamMessage[]): Map<string, number> {
  const read = new Map<string, number>();
  for (const message of shown) {
    if (message.incoming_generation === undefined) continue;
    const name = markName(message.target, message.incoming_generation);
    read.set(name, Math.max(read.get(name) ?? 0, message.seq));
  }
  return read;
}

// isUnread reports whether a loaded post is incoming and after its mark.
function isUnread(marks: ReadMarks, message: TeamMessage): boolean {
  if (message.incoming_generation === undefined) return false;
  const seen = markIn(marks, message.target, message.incoming_generation);
  return seen !== undefined && message.seq > seen;
}

// markIn returns the person's mark in one generation of a conversation. A
// generation with no mark of its own starts at 0 when the conversation was
// seen before, as when its first post arrives after it was seen empty or
// after a stream replacement. A conversation never seen has no mark.
function markIn(marks: ReadMarks, target: string, generation: string): number | undefined {
  return marks.get(markName(target, generation)) ?? (seenBefore(marks, target) ? 0 : undefined);
}

// seenBefore reports whether this profile has any mark for the conversation.
function seenBefore(marks: ReadMarks, target: string): boolean {
  for (const name of marks.keys()) {
    if (name === target || name.startsWith(`${target}\n`)) return true;
  }
  return false;
}

// markName names a saved mark: the conversation's target, then its
// generation on a second line, or the target alone for a conversation seen
// while it had no incoming post and so no known generation.
function markName(target: string, generation: string | undefined): string {
  return generation === undefined ? target : `${target}\n${generation}`;
}
