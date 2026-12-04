// needs-you-model.ts decides what the "Needs your decision" panel under the
// flow lists, from the Studio snapshot: the decisions of the design, flow by
// flow, the review notes that await the user's decision by themselves, and
// every other review note with where it stands; and where an item opened in
// it stands among the items that await the user. It also words, for the
// Team rail, where the Skeptic's review stands. Nothing here draws.
//
// A review note that an open decision addresses is part of that decision:
// the decision shows what the Skeptic found, and answering it settles the
// note. The panel lists it nowhere else.

import type { SkepticFindingItem, StudioDecisionItem, StudioFlowItem, StudioSnapshotResult } from "../types";
import { addresses, decisionSettled } from "./decisions";
import { noteTarget } from "./note-target";
import { openDecisions, reviewNoteBlocks, unsettledReviewNotes } from "./studio-model";
import { plural } from "./words";

// ItemStep names the step of a flow an item of the panel is about: the
// flow's key and the step's own. While the item is open in the panel, the
// Flows view shows that flow with the step in view and marked.
export interface ItemStep {
  readonly flowKey: string;
  readonly stepKey: string;
}

// DecisionItem is a decision of a flow in the panel. open is true while the
// server counts it against agreement. id names it in the panel and on the
// page: "decision:", the flow's key, a slash and the decision's key. step is
// the step of the flow the decision is about, undefined when it names none
// the flow has.
export interface DecisionItem {
  readonly kind: "decision";
  readonly id: string;
  readonly decision: StudioDecisionItem;
  readonly flow: StudioFlowItem;
  readonly open: boolean;
  readonly step: ItemStep | undefined;
}

// NoteItem is a review note that awaits the user's decision by itself: no
// open decision addresses it. id is "note:" and the note's ID. step is the
// step its target names, undefined when the target is not a step.
export interface NoteItem {
  readonly kind: "note";
  readonly id: string;
  readonly note: SkepticFindingItem;
  readonly open: true;
  readonly step: ItemStep | undefined;
}

// QueueItem is one item the panel lists as a row and opens on its own.
export type QueueItem = DecisionItem | NoteItem;

// QueueGroup holds the decisions of one flow, in the order the design
// declares them.
export interface QueueGroup {
  readonly flow: StudioFlowItem;
  readonly items: readonly DecisionItem[];
}

// OtherNote is a review note the panel lists only for the record: what it
// says, where it stands in words (state), and whether it awaits the user
// (awaiting), which on an agreed change it may still do.
export interface OtherNote {
  readonly note: SkepticFindingItem;
  readonly state: string;
  readonly awaiting: boolean;
}

// Queue is everything the panel lists. groups holds the flows that have
// decisions, in the design's order; notes the review notes that await the
// user by themselves, in the server's order; others every other review note
// not shown inside an open decision; open counts the open items, which is
// what the bar counts (decisionsLeft).
export interface Queue {
  readonly groups: readonly QueueGroup[];
  readonly notes: readonly NoteItem[];
  readonly others: readonly OtherNote[];
  readonly open: number;
}

// Pager is where the item the panel shows stands, and what its Previous and
// Next buttons show. An open item has its place among the open items only,
// counted as the bar counts them (at, from 1, of of), and Previous and Next
// step through those. An item that is not open, such as a decided decision,
// has no place, and Previous and Next step through every item of the list.
// previous and next are undefined at either end.
export interface Pager {
  readonly place: { readonly at: number; readonly of: number } | undefined;
  readonly previous: QueueItem | undefined;
  readonly next: QueueItem | undefined;
}

// ReviewLine is what the Team rail says about the Skeptic's review: its
// words, and whether it leads to the review notes that await the user's
// decision (leads), which the rail then offers as a button.
export interface ReviewLine {
  readonly words: string;
  readonly leads: boolean;
}

// needsYou returns what the panel lists for the snapshot.
export function needsYou(studio: StudioSnapshotResult): Queue {
  const openKeys = new Set(openDecisions(studio).map((decision) => decision.key));
  const groups = studio.flows
    .filter((flow) => flow.decisions.length > 0)
    .map((flow) => ({
      flow,
      items: flow.decisions.map(
        (decision): DecisionItem => ({
          kind: "decision",
          id: decisionItemId(decision),
          decision,
          flow,
          open: openKeys.has(decision.key),
          step: flowStep(flow, decision.step_key),
        })
      ),
    }));
  const notes = unsettledReviewNotes(studio).map((note): NoteItem => {
    const target = noteTarget(studio, note.target_key)?.step;
    return {
      kind: "note",
      id: noteItemId(note),
      note,
      open: true,
      step: target === undefined ? undefined : { flowKey: target.flowKey, stepKey: target.key },
    };
  });
  // A note an open decision addresses shows inside that decision; a note
  // listed by itself is not listed again.
  const shown = new Set(notes.map((item) => item.note.id));
  const inside = (finding: SkepticFindingItem) =>
    groups.some((group) => group.items.some((item) => item.open && addresses(item.decision, finding)));
  const others = studio.skeptic_findings
    .filter((finding) => !shown.has(finding.id) && !inside(finding))
    .map((note) => ({ note, state: noteState(studio, note), awaiting: noteAwaits(studio, note) }));
  const open = groups.reduce((count, group) => count + group.items.filter((item) => item.open).length, 0) + notes.length;
  return { groups, notes, others, open };
}

// queueItems returns the items of the queue in the order the panel steps
// through them: the decisions flow by flow in the design's order, then the
// review notes.
export function queueItems(queue: Queue): QueueItem[] {
  return [...queue.groups.flatMap((group) => group.items), ...queue.notes];
}

// firstOpen returns the item the bar's count of what is left leads to: the
// first open decision of the first flow that has one, or the first review
// note when no decision is open; undefined when nothing is open.
export function firstOpen(queue: Queue): QueueItem | undefined {
  return queueItems(queue).find((item) => item.open);
}

// pager returns where item stands in the queue and what Previous and Next
// show from it: among the open items when it is open, among every item
// otherwise.
export function pager(queue: Queue, item: QueueItem): Pager {
  const all = queueItems(queue);
  const through = item.open ? all.filter((each) => each.open) : all;
  const at = through.findIndex((each) => each.id === item.id);
  return {
    place: item.open ? { at: at + 1, of: through.length } : undefined,
    previous: at > 0 ? through[at - 1] : undefined,
    next: at >= 0 && at < through.length - 1 ? through[at + 1] : undefined,
  };
}

// nextOpen returns the open item that comes after the item with id, from the
// start again once past the end, other than that item itself: what the
// panel shows once that item is answered. It is undefined when no other item
// is open.
export function nextOpen(queue: Queue, id: string): QueueItem | undefined {
  const items = queueItems(queue);
  const at = items.findIndex((item) => item.id === id);
  return [...items.slice(at + 1), ...items.slice(0, Math.max(at, 0))].find((item) => item.open && item.id !== id);
}

// decisionItemId names a decision's item: by its flow and its key, since
// the panel shows each flow's decisions as that flow declares them.
export function decisionItemId(decision: StudioDecisionItem): string {
  return "decision:" + decision.flow_key + "/" + decision.key;
}

// noteItemId names a review note's item by the note's ID.
export function noteItemId(note: SkepticFindingItem): string {
  return "note:" + note.id;
}

// noteAwaits reports whether a review note awaits the user. On a proposal
// it is the server's verdict, whether a decision addresses the note or not:
// a note whose target changed since the review no longer does. An agreed
// change has no verdict; a note that landed after agreement awaits the next
// revision while nothing settled it.
export function noteAwaits(studio: StudioSnapshotResult, finding: SkepticFindingItem): boolean {
  if (studio.agreement !== undefined) {
    return reviewNoteBlocks(studio, finding.id);
  }
  const linked = studio.decisions.find((decision) => addresses(decision, finding));
  return (
    studio.subject_kind !== "proposal" &&
    finding.status === "needs_decision" &&
    finding.dismissed_reason === undefined &&
    !finding.stale_target &&
    !(linked !== undefined && decisionSettled(studio, linked.key))
  );
}

// noteState says in words where a review note stands: dismissed and why,
// only noted by the Skeptic, settled by or awaiting the decision that
// addresses it, awaiting the user's decision, or not needed for agreement;
// and whether the design changed since the review.
export function noteState(studio: StudioSnapshotResult, finding: SkepticFindingItem): string {
  const linked = studio.decisions.find((decision) => addresses(decision, finding));
  const where =
    finding.dismissed_reason !== undefined
      ? "Dismissed: " + finding.dismissed_reason
      : finding.status === "model_reviewed"
        ? "Noted by the Skeptic"
        : linked !== undefined
          ? (decisionSettled(studio, linked.key) ? "Settled by the decision: " : "Awaiting the decision: ") + linked.prompt
          : noteAwaits(studio, finding)
            ? "Needs your decision"
            : "Not needed for agreement";
  return where + (finding.stale_target ? " · the design changed since the review" : "");
}

// reviewLine words where the Skeptic's review of the revision on screen
// stands. A finished review leads to the review notes that await the user's
// decision: first those that await it by themselves, which the panel lists
// as rows and the bar counts (unsettledReviewNotes on a proposal), else
// those that wait inside the open decision that addresses each. A finished
// review with nothing left for the user has a line on a proposal only: on
// an agreed change, being built or merged, it no longer matters, and there
// is no line (undefined).
export function reviewLine(studio: StudioSnapshotResult): ReviewLine | undefined {
  switch (studio.skeptic_status) {
    case "pending":
    case "running":
      return { words: "Review in progress", leads: false };
    case "reviewed":
    case "same_model_family": {
      const awaiting = studio.skeptic_findings.filter((finding) => noteAwaits(studio, finding));
      const open = openDecisions(studio);
      const inside = awaiting.filter((finding) => open.some((decision) => addresses(decision, finding))).length;
      const alone = awaiting.length - inside;
      if (alone > 0) {
        return {
          words: "Review finished · " + plural(alone, "review note needs", "review notes need") + " your decision",
          leads: true,
        };
      }
      if (inside > 0) {
        return {
          words: "Review finished · " + plural(inside, "review note is on an open decision", "review notes are on open decisions"),
          leads: true,
        };
      }
      if (studio.subject_kind !== "proposal") {
        return undefined;
      }
      const found = studio.skeptic_findings.length;
      return {
        words: "Review finished · nothing needs your decision" + (found === 0 ? "" : " · " + plural(found, "note", "notes")),
        leads: false,
      };
    }
    case "waived_while_running":
      return { words: "Review skipped: you agreed without it", leads: false };
    case "did_not_run":
      return { words: "No review ran for this revision", leads: false };
  }
}

// flowStep names the step of flow that key names, or undefined when there
// is no key or the flow has no such step.
function flowStep(flow: StudioFlowItem, key: string | undefined): ItemStep | undefined {
  const step = flow.steps.find((each) => each.key === key);
  return step === undefined ? undefined : { flowKey: flow.key, stepKey: step.key };
}
