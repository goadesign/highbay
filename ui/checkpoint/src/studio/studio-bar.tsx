// studio-bar.tsx renders the parts of the Studio bar that say where the
// work stands and move it forward: the view tabs, the one-line status, and
// the single primary button. The frame owns which view is shown and what a
// press does; these parts only draw what studio-model.ts decided.

import React, { useRef } from "react";
import { Button } from "../components/shadcn";
import type { PrimaryAction, QueuePlace, Status } from "./studio-model";
import { plural } from "./words";

// StudioView names one of the three views of the stage.
export type StudioView = "flows" | "system" | "doc";

// VIEW_TITLES names the views in the order of their tabs.
export const VIEW_TITLES: ReadonlyArray<readonly [StudioView, string]> = [
  ["flows", "Flows"],
  ["system", "System (C4)"],
  ["doc", "Design Doc"],
];

// SPLIT_VIEWS are the two views Split shows together.
export const SPLIT_VIEWS: readonly StudioView[] = ["flows", "system"];

// ViewTabs renders the three view tabs. The arrow keys move between them,
// as in any tab list. With Split on, Flows and the system are both shown and
// both marked; choosing any tab shows that view alone.
export function ViewTabs({ view, splitOn, onSelect }: { view: StudioView; splitOn: boolean; onSelect: (view: StudioView) => void }) {
  const tabs = useRef<Array<HTMLButtonElement | null>>([]);
  const onKeyDown = (event: React.KeyboardEvent, index: number) => {
    const step = event.key === "ArrowRight" ? 1 : event.key === "ArrowLeft" ? -1 : 0;
    if (step === 0) {
      return;
    }
    event.preventDefault();
    const next = (index + step + VIEW_TITLES.length) % VIEW_TITLES.length;
    onSelect(VIEW_TITLES[next][0]);
    tabs.current[next]?.focus();
  };
  return (
    <div className="studio-tabs" role="tablist" aria-label="Views" aria-multiselectable={splitOn}>
      {VIEW_TITLES.map(([name, label], index) => {
        const shown = splitOn ? SPLIT_VIEWS.includes(name) : view === name;
        return (
          <button
            key={name}
            ref={(element) => {
              tabs.current[index] = element;
            }}
            type="button"
            role="tab"
            id={"studio-tab-" + name}
            className="studio-tab"
            aria-selected={shown}
            aria-controls={shown ? "studio-pane-" + name : undefined}
            tabIndex={view === name ? 0 : -1}
            onClick={() => onSelect(name)}
            onKeyDown={(event) => onKeyDown(event, index)}
          >
            {label}
          </button>
        );
      })}
    </div>
  );
}

// StatusText says in one line where the work stands. Decisions awaiting the
// user are a button, drawn as a link, that takes them to the first one.
export function StatusText({ id, current, onShowDecisions }: { id: string; current: Status; onShowDecisions: () => void }) {
  if (current.kind === "none") {
    return null;
  }
  if (current.kind === "decisions") {
    return (
      <button
        type="button"
        id={id}
        className="studio-status studio-status-link"
        data-status="decisions"
        onClick={onShowDecisions}
      >
        {decisionsLabel(current)} <span aria-hidden="true">→</span>
      </button>
    );
  }
  const label = statusLabel(current);
  return (
    <span id={id} className="studio-status" role="status" data-status={current.kind} title={label}>
      {label}
    </span>
  );
}

// decisionsLabel words what awaits the user's decision, in lower case after
// the count: decisions ("12 decisions left"), review notes ("8 review notes
// to decide"), or both ("20 left to decide").
function decisionsLabel(current: Extract<Status, { kind: "decisions" }>): string {
  if (current.notes === 0) {
    return plural(current.left, "decision", "decisions") + " left";
  }
  if (current.notes === current.left) {
    return plural(current.notes, "review note", "review notes") + " to decide";
  }
  return current.left + " left to decide";
}

// statusLabel words a status that is not a count of decisions.
function statusLabel(current: Exclude<Status, { kind: "none" } | { kind: "decisions" }>): string {
  switch (current.kind) {
    case "errors":
      return current.architectWorking
        ? "Architect is fixing " + plural(current.errors, "error", "errors") + "…"
        : "Draft has " + plural(current.errors, "error", "errors");
    case "card_questions":
      return plural(current.count, "question", "questions") + " to turn into decisions";
    case "not_evaluated":
      return "Not evaluated yet";
    case "updating":
      return "Updating…";
    case "drafting_services":
      return "Drafting services…";
    case "writing_specs":
      return "Writing specs (" + current.done + "/" + current.total + ")…";
    case "issues":
      return current.architectWorking
        ? "Architect is fixing " + plural(current.count, "issue", "issues") + "…"
        : plural(current.count, "issue", "issues") + " to fix";
    case "skeptic_reviewing":
      return "Skeptic reviewing…";
    case "ready":
      return "✓ Ready";
    case "queued":
      return queuedLabel(current.place);
    case "held":
      return current.stopped ? "Build stopped · not queued" : "Agreed · not queued";
    case "refresh":
      return "Plan needs a refresh";
    case "building":
      return current.progress === undefined
        ? "Building…"
        : "Building · " + current.progress.checked + " of " + current.progress.total + " checked…";
    case "dropped":
      return "Build dropped";
    case "verified":
      return "✓ Verified";
    case "approved":
      return "✓ Approved · not merged yet";
    case "merged":
      return "✓ Merged";
    case "asked":
      return "Waiting for the Architect (" + plural(current.steps, "step", "steps") + ")";
  }
}

// queuedLabel words where a change waits in the build queue: whether the
// queue failed to start it, is paused, or will start it in turn.
function queuedLabel(place: QueuePlace | undefined): string {
  if (place === undefined) {
    return "Waiting to build";
  }
  if (place.error !== undefined) {
    return "Build could not start";
  }
  return place.paused ? "Builds paused · #" + place.position + " in queue" : "Queued · #" + place.position;
}

// waitingReason says, for the primary button, why agreeing is not possible
// yet.
function waitingReason(current: Status): string {
  switch (current.kind) {
    case "errors":
      return "The newest draft must evaluate first.";
    case "not_evaluated":
      return "The draft has not been evaluated yet.";
    case "updating":
      return "Wait for the update to finish.";
    case "decisions":
      return "Answer " + plural(current.left, "decision", "decisions") + " first.";
    case "card_questions":
      return (
        "The change still has " +
        plural(current.count, "question", "questions") +
        " to turn into decisions. Ask the Architect, from the notice above the design or in the conversation, to turn " +
        (current.count === 1 ? "it" : "them") +
        " into decisions you can answer here."
      );
    case "drafting_services":
      return "The services are still being drafted.";
    case "writing_specs":
      return "The service specifications are still being written.";
    case "issues":
      return "The evaluation reported " + plural(current.count, "issue", "issues") + " to fix first.";
    default:
      return "";
  }
}

// primaryLabel names the bar's single button.
function primaryLabel(action: Exclude<PrimaryAction, { kind: "none" }>): string {
  switch (action.kind) {
    case "agree_and_build":
      return "Agree & Build";
    case "agree_without_review":
      return "Agree without review";
    case "approve_and_merge":
      return "Approve & Merge…";
    case "merge":
      return "Merge…";
    case "queue_build":
      return "Queue build";
    case "resume_builds":
      return "Resume builds";
    case "ask_refresh":
      return "Ask Architect to refresh";
  }
}

// PrimaryButton renders the bar's single button, or nothing when no action
// moves the work forward or the page gave no handler for it (onPress is
// undefined, as while what the Studio shows may be stale). While agreeing
// is not possible yet the button
// stays in its place, drawn as an outline, and says why when focused or
// pointed at. While its request runs (busy) it takes no second press. While
// the Architect has yet to make changes the user asked for (quiet), it is
// drawn as a secondary button: the status saying so leads, and pressing
// asks to confirm.
export function PrimaryButton({
  action,
  current,
  describedBy,
  busy,
  quiet,
  onPress,
}: {
  action: PrimaryAction;
  current: Status;
  describedBy: string;
  busy: boolean;
  quiet: boolean;
  onPress?: (action: PrimaryAction, button: HTMLElement) => void;
}) {
  if (action.kind === "none" || onPress === undefined) {
    return null;
  }
  // A quiet button first asks to confirm, as its trailing "…" says.
  const named = primaryLabel(action);
  const label = quiet && !named.endsWith("…") ? named + "…" : named;
  const waiting = action.kind === "agree_and_build" && !action.enabled;
  return (
    <Button
      className="studio-primary"
      variant={quiet ? "default" : "primary"}
      data-quiet={quiet ? "true" : undefined}
      aria-disabled={waiting || busy}
      aria-busy={busy}
      aria-describedby={waiting || quiet ? describedBy : undefined}
      title={waiting ? waitingReason(current) : undefined}
      onClick={(event) => {
        if (!waiting && !busy) {
          onPress(action, event.currentTarget);
        }
      }}
    >
      {label}
    </Button>
  );
}
