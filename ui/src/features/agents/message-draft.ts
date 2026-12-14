// An agent card keeps unsent words and their original channel reply together.
import { storedValue } from "../../browser-storage";
import type { TeamMessageRef } from "../../types";

export interface AgentMessageDraft {
  readonly storageKey: string;
  readonly words: string;
  readonly parent?: TeamMessageRef;
  readonly sending: boolean;
  readonly error?: string;
}

// restoreAgentMessage validates the stored words and reply identity before reuse.
export function restoreAgentMessage(storageKey: string, channel: string): AgentMessageDraft | undefined {
  const raw = storedValue(storageKey);
  if (raw === null) return undefined;
  try {
    const value: unknown = JSON.parse(raw);
    if (!Array.isArray(value)) return undefined;
    const stored: readonly unknown[] = value;
    const [words, seq, sentAt] = stored;
    if (typeof words !== "string") return undefined;
    if (seq === null && sentAt === null) return { storageKey, words, sending: false };
    if (typeof seq === "number" && Number.isSafeInteger(seq) && seq > 0 &&
      typeof sentAt === "number" && Number.isSafeInteger(sentAt) && sentAt >= 0) {
      return { storageKey, words, parent: { channel, seq, sent_at_ms: sentAt }, sending: false };
    }
  } catch {
    // A malformed saved draft cannot supply a reply destination.
  }
  return undefined;
}
