// The person's read marks in Project channel, saved in this browser profile
// for this project. A mark is the highest Chorus number the person has seen in
// one conversation (domain/unread.ts names the marks), so the closed Agents
// row can say "New messages" after a reload and land the reader on the first
// post they haven't seen. Marks only move forward: another tab can move one
// forward, never back, and a tab whose storage is blocked keeps its own marks
// for as long as it stays open.
import { draftKey, saveStoredValue, storedValue } from "../../browser-storage";
import type { ReadMarks } from "../../domain/unread";

// createReadMarks keeps this project's marks. Every read merges the marks
// other tabs saved, so a tab shows another tab's reading the next time it
// renders, as when it becomes visible again.
export function createReadMarks(scope: string) {
  const key = draftKey(scope, "read-marks");
  let marks: ReadMarks = parse(storedValue(key));

  function current(): ReadMarks {
    marks = forward(marks, parse(storedValue(key))) ?? marks;
    return marks;
  }

  // advance moves each listed mark forward and saves the result merged with
  // what other tabs saved meanwhile. It reports whether any mark moved.
  function advance(next: ReadMarks): boolean {
    const merged = forward(current(), next);
    if (merged === null) return false;
    marks = merged;
    saveStoredValue(key, JSON.stringify(Object.fromEntries(merged)));
    return true;
  }

  return {
    get marks() { return current(); },
    advance,
  };
}

// forward returns base with every mark in next that is new or later, or null
// when next moves nothing forward.
function forward(base: ReadMarks, next: ReadMarks): Map<string, number> | null {
  let merged: Map<string, number> | null = null;
  for (const [name, seq] of next) {
    const current = base.get(name);
    if (current !== undefined && current >= seq) continue;
    merged ??= new Map(base);
    merged.set(name, seq);
  }
  return merged;
}

// parse reads saved marks, ignoring entries that are not whole numbers from
// zero up. Unreadable storage reads as no saved marks.
function parse(saved: string | null): Map<string, number> {
  const marks = new Map<string, number>();
  if (saved === null) return marks;
  let value: unknown;
  try {
    value = JSON.parse(saved);
  } catch {
    return marks;
  }
  if (typeof value !== "object" || value === null || Array.isArray(value)) return marks;
  for (const [name, seq] of Object.entries(value)) {
    if (typeof seq === "number" && Number.isSafeInteger(seq) && seq >= 0) marks.set(name, seq);
  }
  return marks;
}
