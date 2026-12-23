// What the person has read in Project channel. The Agents controller gives
// it Chorus's view of both conversations on every refresh and the posts
// Project channel displays; the closed Agents box and Project channel ask it
// what is unread, by the rules in domain/unread.ts, against the marks
// read-marks.ts saves. While "New messages" waits to land on the first post
// the person hasn't read, it holds their reading, so that post stays unread
// until the landing finds it.
import { firstMarks, firstUnread, hasUnread, readThrough, unreadCount } from "../../domain/unread";
import type { ConversationActivity, TeamMessage } from "../../types";
import { createReadMarks } from "./read-marks";

// createChannelReading keeps one project's reading for the page's lifetime.
// render re-renders the page after a read moves a mark.
export function createChannelReading(scope: string, render: () => void) {
  const readMarks = createReadMarks(scope);
  // activity is the latest refresh's word on both conversations, or
  // undefined while Chorus has supplied none: then nothing is claimed unread.
  let activity: ConversationActivity | undefined;
  // held is what Project channel last displayed at its newest post while a
  // landing holds reading, or null while none does.
  let held: readonly TeamMessage[] | null = null;

  // read records that the person has read every post Project channel
  // displayed. Only a visible page reads; a hold keeps the posts instead.
  function read(shown: readonly TeamMessage[]) {
    if (typeof document === "undefined" || document.visibilityState !== "visible") return;
    if (held !== null) held = shown;
    else if (readMarks.advance(readThrough(shown))) render();
  }

  return {
    // newMessages says someone else posted in Project channel after the
    // person last read it.
    get newMessages(): boolean {
      return activity !== undefined && hasUnread(readMarks.marks, activity);
    },
    // inboxHasPost says someone else posted to the person's inbox, read or
    // not, which the workspace's channel preview leaves out. While Chorus
    // supplies no view, the transcript Project channel last loaded answers,
    // since its posts stay readable then.
    inboxHasPost(loaded: readonly TeamMessage[]): boolean {
      if (activity !== undefined) return activity.inbox.latest_incoming_seq > 0;
      return loaded.some((message) => message.target.startsWith("@") && message.sender_role !== "you");
    },
    // holding says a landing holds reading.
    get holding(): boolean {
      return held !== null;
    },
    // observe takes a refresh's view of both conversations. A refresh without
    // Chorus's view claims nothing and records nothing.
    observe(observed: ConversationActivity | undefined) {
      activity = observed;
      if (observed !== undefined) readMarks.advance(firstMarks(readMarks.marks, observed));
    },
    read,
    // hold keeps what Project channel displays unread until release.
    hold() {
      held = [];
    },
    // release ends the hold and returns the first post in messages the
    // person hasn't read, for the landing. Without one, or without messages
    // because the landing no longer applies, it reads what Project channel
    // displayed meanwhile: the person saw those posts.
    release(messages?: readonly TeamMessage[]): TeamMessage | undefined {
      if (held === null) return undefined;
      const seen = held;
      held = null;
      const first = messages === undefined ? undefined : firstUnread(readMarks.marks, messages);
      if (first === undefined) read(seen);
      return first;
    },
    // reset forgets Chorus's view and any hold when the session ends.
    reset() {
      activity = undefined;
      held = null;
    },
    // unreadIn counts the posts in messages the person hasn't read.
    unreadIn: (messages: readonly TeamMessage[]): number => unreadCount(readMarks.marks, messages),
    changedBy: readMarks.changedBy,
  };
}
