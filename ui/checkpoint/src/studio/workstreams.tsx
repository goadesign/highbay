// workstreams.tsx renders the Changes drawer of the Studio, which the change
// switcher of the bar opens: at its top, the details of the change on screen
// (change-details.tsx); under them, every change of the project, grouped as
// changes-model.ts groups them, with what the user can do from here: open a
// change, ask the Architect for a new one, reorder or pause the build queue,
// queue an agreed change or take one out of the queue, and stop the build
// under way after saying what stopping does. The drawer hands each request
// to the page; it changes nothing itself.

import React, { useEffect, useId, useLayoutEffect, useRef, useState } from "react";
import type { ChangeList } from "../types";
import { Button } from "../components/shadcn";
import { ChangeDetails } from "./change-details";
import { type ChangeRow, changeGroups, moved } from "./changes-model";
import { NewChangeForm, type NewChange } from "./new-change";
import type { StudioSubject } from "./studio-model";

// WorkstreamsProps gives the drawer the subject on screen and the page's
// handlers. A handler may return a promise: the drawer then says the request
// is being sent until it settles, and says the reason when it is rejected.
export interface WorkstreamsProps {
  // subject is what the Studio shows. The drawer reads from it the details
  // of the change on screen (none for the design in the repository), the
  // project's list of changes and the open build, each absent until the
  // page has read it.
  subject: StudioSubject;
  // showChanges brings what the change on screen changes, in its details,
  // into view as the drawer opens, as when the user asked to see the
  // changes; otherwise the drawer opens at its top.
  showChanges: boolean;
  onClose: () => void;
  onOpenChange?: (changeId: string) => void;
  // newChange is the user's request for a new change, kept by the frame so
  // that it survives closing the drawer. The drawer offers to start one only
  // while it can be sent (newChange.sendable); a request already written
  // stays on screen either way.
  newChange?: NewChange;
  // onSetBuildQueue receives the queue in its new order.
  onSetBuildQueue?: (changeIds: string[]) => Promise<void> | void;
  onSetBuildPaused?: (paused: boolean) => Promise<void> | void;
  // onDropBuild receives the change being built and when its build started.
  onDropBuild?: (changeId: string, startedAt: string) => Promise<void> | void;
}

// Workstreams renders the drawer.
export function Workstreams({
  subject,
  showChanges,
  onClose,
  onOpenChange,
  newChange,
  onSetBuildQueue,
  onSetBuildPaused,
  onDropBuild,
}: WorkstreamsProps) {
  const titleId = useId();
  const drawer = useRef<HTMLElement>(null);
  const head = useRef<HTMLDivElement>(null);
  // The head (the title and Close) stays at the top of the drawer while
  // the rest scrolls under it: whatever the drawer brings into view, such
  // as the row of what the change changes or a control the keyboard moves
  // to, stops below the head, at the height it has, which grows when it
  // wraps on a narrow screen.
  useLayoutEffect(() => {
    const scroller = drawer.current;
    const stays = head.current;
    if (scroller === null || stays === null) {
      return;
    }
    const fit = () => {
      scroller.style.scrollPaddingTop = stays.offsetHeight + "px";
    };
    fit();
    const resized = new ResizeObserver(fit);
    resized.observe(stays);
    return () => resized.disconnect();
  }, []);
  const changes = subject.workspace?.changes ?? null;
  const currentChangeId = subject.change?.change_id ?? null;
  // sending names the request under way; failure is why the last one failed.
  const [sending, setSending] = useState<string | undefined>(undefined);
  const [failure, setFailure] = useState<string | undefined>(undefined);
  // stopping names the build the user is asked to confirm stopping; the
  // confirmation applies to that build only.
  const [stopping, setStopping] = useState<{ readonly changeId: string; readonly startedAt: string } | null>(null);
  useEffect(() => {
    drawer.current?.focus();
  }, []);

  // send runs one request and records how it went.
  const send = async (name: string, request: () => Promise<void> | void) => {
    setSending(name);
    setFailure(undefined);
    try {
      await request();
    } catch (problem) {
      setFailure(problem instanceof Error ? problem.message : String(problem));
    } finally {
      setSending(undefined);
    }
  };

  const groups = changes === null ? undefined : changeGroups(changes, subject.workspace?.openBuild ?? null);
  // queue is the build queue as the drawer lists it, each change once.
  const queue = groups?.queued.map((change) => change.changeId) ?? [];
  // row renders one change, with the actions given.
  const row = (change: ChangeRow, actions?: React.ReactNode) => (
    <li key={change.changeId} className="studio-change" data-change-id={change.changeId}>
      <span className="studio-change-summary">
        {change.changeId === currentChangeId || onOpenChange === undefined ? (
          change.summary
        ) : (
          <button type="button" className="studio-change-open" onClick={() => onOpenChange(change.changeId)}>
            {change.summary}
          </button>
        )}
        {change.changeId === currentChangeId && <span className="studio-change-current"> · shown</span>}
      </span>
      {change.verification !== undefined && <span className="studio-change-detail">{change.verification}</span>}
      {change.error !== undefined && <span className="studio-change-error">{change.error}</span>}
      {actions !== undefined && <span className="studio-change-actions">{actions}</span>}
    </li>
  );

  return (
    <section
      className="studio-drawer studio-workstreams-drawer"
      aria-labelledby={titleId}
      ref={drawer}
      tabIndex={-1}
      onKeyDown={(event) => {
        if (event.key === "Escape") {
          event.stopPropagation();
          onClose();
        }
      }}
    >
      <div ref={head} className="studio-drawer-head">
        <h2 id={titleId} className="studio-drawer-title">
          Changes
        </h2>
        {newChange !== undefined && newChange.sendable && !newChange.composing && (
          <Button className="studio-new-change" onClick={newChange.compose}>
            + New change
          </Button>
        )}
        <Button variant="ghost" className="studio-drawer-close" onClick={onClose}>
          Close
        </Button>
      </div>
      {sending !== undefined && (
        <p className="studio-drawer-status" role="status">
          {sending}…
        </p>
      )}
      {failure !== undefined && (
        <p className="studio-drawer-failure" role="alert">
          That did not go through: {failure}
        </p>
      )}
      {newChange !== undefined && newChange.composing && <NewChangeForm request={newChange} />}
      <ChangeDetails subject={subject} showChanges={showChanges} />
      {groups === undefined ? (
        <p className="studio-empty">The list of changes is not loaded yet.</p>
      ) : (
        <>
          {groups.building !== undefined && (
            <Group
              title={
                groups.building.earlier
                  ? "Passed · earlier revision"
                  : groups.building.passed
                    ? "Passed · ready to merge"
                    : "Being built"
              }
            >
              {row(
                groups.building,
                onDropBuild === undefined ? undefined : stopping !== null &&
                  stopping.changeId === groups.building.changeId &&
                  stopping.startedAt === groups.building.startedAt ? (
                  <span className="studio-stop-confirm" role="group" aria-label="Stop the build?">
                    <span>{stopWords(changes)}</span>
                    <Button
                      className="studio-stop-build"
                      disabled={sending !== undefined}
                      onClick={() => {
                        setStopping(null);
                        void send("Stopping the build", () => onDropBuild(stopping.changeId, stopping.startedAt));
                      }}
                    >
                      Stop the build
                    </Button>
                    <Button variant="ghost" onClick={() => setStopping(null)}>
                      Keep building
                    </Button>
                  </span>
                ) : (
                  <Button
                    className="studio-stop-ask"
                    variant="ghost"
                    onClick={() => {
                      const building = groups.building;
                      if (building !== undefined) {
                        setStopping({ changeId: building.changeId, startedAt: building.startedAt });
                      }
                    }}
                  >
                    Stop build…
                  </Button>
                )
              )}
            </Group>
          )}
          {(groups.queued.length > 0 || changes?.build_paused === true) && (
            <Group
              title={changes?.build_paused === true ? "Queued to build · paused" : "Queued to build"}
              empty={
                groups.queued.length === 0
                  ? "Nothing is queued. Changes you agree to wait here until you resume the queue."
                  : undefined
              }
              action={
                onSetBuildPaused === undefined || changes === null ? undefined : (
                  <Button
                    className="studio-queue-pause"
                    disabled={sending !== undefined}
                    onClick={() =>
                      void send(changes.build_paused ? "Resuming the queue" : "Pausing the queue", () =>
                        onSetBuildPaused(!changes.build_paused)
                      )
                    }
                  >
                    {changes.build_paused ? "Resume the queue" : "Pause the queue"}
                  </Button>
                )
              }
            >
              {groups.queued.map((change) => {
                const index = queue.indexOf(change.changeId);
                const reorder = (next: string[] | undefined, words: string) =>
                  next === undefined || onSetBuildQueue === undefined
                    ? undefined
                    : () => void send(words, () => onSetBuildQueue(next));
                const up = reorder(moved(queue, index, -1), "Moving it up");
                const down = reorder(moved(queue, index, 1), "Moving it down");
                const out = reorder(
                  queue.filter((id) => id !== change.changeId),
                  "Taking it out of the queue"
                );
                return row(
                  change,
                  onSetBuildQueue === undefined ? undefined : (
                    <>
                      <Button variant="ghost" aria-label={"Move up: " + change.summary} disabled={up === undefined || sending !== undefined} onClick={up}>
                        ↑
                      </Button>
                      <Button variant="ghost" aria-label={"Move down: " + change.summary} disabled={down === undefined || sending !== undefined} onClick={down}>
                        ↓
                      </Button>
                      <Button variant="ghost" className="studio-queue-out" disabled={sending !== undefined} onClick={out}>
                        Take out
                      </Button>
                    </>
                  )
                );
              })}
            </Group>
          )}
          {groups.waiting.length > 0 && <Group title="Waiting for your agreement">{groups.waiting.map((change) => row(change))}</Group>}
          {groups.agreed.length > 0 && (
            <Group title="Agreed · not queued">
              {groups.agreed.map((change) =>
                row(
                  change,
                  onSetBuildQueue === undefined ? undefined : (
                    <Button
                      variant="ghost"
                      className="studio-queue-in"
                      aria-label={"Queue build: " + change.summary}
                      disabled={sending !== undefined}
                      onClick={() => void send("Queuing it", () => onSetBuildQueue([...queue, change.changeId]))}
                    >
                      Queue build
                    </Button>
                  )
                )
              )}
            </Group>
          )}
        </>
      )}
    </section>
  );
}

// Group is one titled list of the drawer, with an action beside its title
// and, when the list is empty, a sentence saying what that means.
function Group({
  title,
  action,
  empty,
  children,
}: {
  title: string;
  action?: React.ReactNode;
  empty?: string;
  children: React.ReactNode;
}) {
  return (
    <div className="studio-change-group">
      <div className="studio-change-group-head">
        <h3 className="studio-change-group-title">{title}</h3>
        {action}
      </div>
      {empty === undefined ? <ul className="studio-changes">{children}</ul> : <p className="studio-empty">{empty}</p>}
    </div>
  );
}

// stopWords says what stopping the build does: the next queued change
// starts, unless the queue is empty or paused.
function stopWords(changes: ChangeList | null): string {
  if ((changes?.build_queue.length ?? 0) === 0) {
    return "Highbay stops building this change. Nothing else is queued, so no other build starts.";
  }
  if (changes?.build_paused === true) {
    return "Highbay stops building this change. The queue is paused, so the next change starts when you resume it.";
  }
  return "Highbay stops building this change and starts the next one in the queue.";
}
