// kanban-board.tsx renders Highbay Studio's 5-column multi-workstream board
// (Planning -> Up next -> Building -> Ready to merge -> Merged) with accessible
// pointer-capture drag-and-drop and keyboard reordering for Up next, pause/resume
// controls, and a blocking confirmation dialog before dropping an active build.

import React, { useRef, useState } from "react";
import type {
  ChangeBuild,
  ChangeList,
  ChangeListItem,
  QueuedBuildItem,
  SendTeamMessagePayload,
  TeamSnapshot,
  TestWriterProgress,
} from "../types";
import { ModalDialog } from "./modal-dialog";
import {
  KANBAN_COLUMN_TITLES,
  KanbanColumn,
  ROLE_TITLES,
  StudioRole,
  changeShortTitle,
  classifyKanbanColumn,
  summaryRemainder,
} from "./role-labels";
import { Alert, Badge, Button } from "./shadcn";

type ComposerContext = NonNullable<SendTeamMessagePayload["context"]>;

// KanbanBoardProps supplies the project's ChangeList, team snapshot, and
// server-backed queue, pause, open, and drop callbacks.
export interface KanbanBoardProps {
  changeList: ChangeList;
  buildsByChangeId: ReadonlyMap<string, ChangeBuild>;
  teamSnapshot: TeamSnapshot | null;
  openQuestionCounts: Readonly<Record<string, number>>;
  primaryChangeId: string | null;
  queueBusy: boolean;
  pauseBusy: boolean;
  dropBusy: boolean;
  boardError: string | null;
  disabled: boolean;
  onOpenChange: (changeId: string) => void;
  onOpenNewChange: () => void;
  onSetBuildQueue: (changeIds: string[]) => void;
  onToggleBuildPaused: () => void;
  onDropOpenBuild: (changeId: string, startedAt: string) => void;
  onOpenRoleTerminal: (role: StudioRole, invoker: HTMLElement | null) => void;
  onQuoteToArchitect: (text: string, context: ComposerContext | null) => void;
}

const COLUMN_ORDER: readonly KanbanColumn[] = [
  "planning",
  "up_next",
  "building",
  "ready_to_merge",
  "merged",
];

// describeTestsState translates TestWriterProgress state into plain English.
function describeTestsState(state: TestWriterProgress["tests"]["state"]): string {
  switch (state) {
    case "not_used":
      return "Evaluator suite";
    case "assigned":
      return "Tester writing tests";
    case "reported":
      return "Checking tests";
    case "needs_changes":
      return "Tester fixing findings";
    case "accepted":
      return "Tests ready";
    case "could_not_run":
      return "Test check blocked";
  }
}

// KanbanBoard renders all saved Change Cards across the 5 workflow columns.
export function KanbanBoard({
  changeList,
  buildsByChangeId,
  teamSnapshot,
  openQuestionCounts,
  primaryChangeId,
  queueBusy,
  pauseBusy,
  dropBusy,
  boardError,
  disabled,
  onOpenChange,
  onOpenNewChange,
  onSetBuildQueue,
  onToggleBuildPaused,
  onDropOpenBuild,
  onOpenRoleTerminal,
  onQuoteToArchitect,
}: KanbanBoardProps) {
  const [dragIndex, setDragIndex] = useState<number | null>(null);
  const [dropSlot, setDropSlot] = useState<number | null>(null);
  const [liveAnnouncement, setLiveAnnouncement] = useState("");
  const [confirmDropTarget, setConfirmDropTarget] = useState<{
    changeId: string;
    startedAt: string;
  } | null>(null);

  const activePointerIdRef = useRef<number | null>(null);
  const upNextRowRefs = useRef<(HTMLLIElement | null)[]>([]);

  const changesById = new Map(changeList.changes.map((item) => [item.change_id, item]));
  const queueIds = changeList.build_queue.map((q) => q.change_id);

  // Partition cards into the five columns, preserving priority order in Up next.
  const grouped: Record<KanbanColumn, ChangeListItem[]> = {
    planning: [],
    up_next: [],
    building: [],
    ready_to_merge: [],
    merged: [],
  };
  for (const queued of changeList.build_queue) {
    const item = changesById.get(queued.change_id);
    if (
      item !== undefined &&
      classifyKanbanColumn(item, changeList, buildsByChangeId) === "up_next"
    ) {
      grouped.up_next.push(item);
    }
  }
  for (const item of changeList.changes) {
    const col = classifyKanbanColumn(item, changeList, buildsByChangeId);
    if (col !== "up_next") {
      grouped[col].push(item);
    }
  }

  const queueMap = new Map<string, QueuedBuildItem>(
    changeList.build_queue.map((q) => [q.change_id, q])
  );
  const activeRolesByChange = new Map<string, StudioRole[]>();
  for (const role of teamSnapshot?.roles ?? []) {
    if (
      role.active_change_id !== undefined &&
      (role.state === "working" || role.state === "starting" || role.state === "needs_you")
    ) {
      const list = activeRolesByChange.get(role.active_change_id) ?? [];
      list.push(role.role);
      activeRolesByChange.set(role.active_change_id, list);
    }
  }

  const moveQueueItem = (fromIdx: number, toSlot: number) => {
    const current = grouped.up_next.map((c) => c.change_id);
    if (fromIdx < 0 || fromIdx >= current.length) {
      return;
    }
    const targetIdx = toSlot > fromIdx ? toSlot - 1 : toSlot;
    const clampedIdx = Math.max(0, Math.min(current.length - 1, targetIdx));
    if (clampedIdx === fromIdx) {
      return;
    }
    const nextVisible = [...current];
    const [moved] = nextVisible.splice(fromIdx, 1);
    nextVisible.splice(clampedIdx, 0, moved);

    // Preserve any queue entry whose card is currently shown in Building or
    // Ready to merge (such as a newly agreed revision of the open build).
    const visibleSet = new Set(current);
    let cursor = 0;
    const mergedQueue = queueIds.map((id) =>
      visibleSet.has(id) ? nextVisible[cursor++] : id
    );

    const movedCard = changesById.get(moved);
    const title = movedCard !== undefined ? changeShortTitle(movedCard.summary, movedCard.change_id, 40) : moved;
    setLiveAnnouncement(`Moved ${title} to position #${clampedIdx + 1} in Up next.`);
    onSetBuildQueue(mergedQueue);
  };

  const computeDropSlot = (clientY: number): number => {
    const count = grouped.up_next.length;
    for (let i = 0; i < count; i++) {
      const el = upNextRowRefs.current[i];
      if (!el) {
        continue;
      }
      const rect = el.getBoundingClientRect();
      const midY = rect.top + rect.height / 2;
      if (clientY < midY) {
        return i;
      }
    }
    return count;
  };

  const resetDrag = () => {
    activePointerIdRef.current = null;
    setDragIndex(null);
    setDropSlot(null);
  };

  const openBuild = changeList.open_build;
  const openBuildCard =
    openBuild !== undefined ? changesById.get(openBuild.change_id) : undefined;
  const openBuildLoaded =
    openBuild !== undefined ? buildsByChangeId.get(openBuild.change_id) : undefined;
  const openBuildStarted =
    openBuildLoaded?.build.state === "started" ? openBuildLoaded.build : null;

  return (
    <section
      id="highbay-kanban-board"
      className="highbay-kanban-section"
      aria-labelledby="highbay-kanban-heading"
    >
      <div className="highbay-kanban-topbar">
        <div>
          <h2 id="highbay-kanban-heading" className="highbay-section-heading">
            Workstreams
          </h2>
          <p className="highbay-muted">
            Plan multiple changes in parallel with the Architect. Agreed changes build one at a time in{" "}
            <strong>Up next</strong> priority order.
          </p>
        </div>
        <div className="highbay-toolbar-actions">
          {changeList.build_paused ? (
            <Badge variant="warning">Builds paused</Badge>
          ) : null}
          <Button
            id="highbay-board-new-change"
            variant={primaryChangeId === "__new__" ? "primary" : "secondary"}
            disabled={disabled}
            onClick={onOpenNewChange}
          >
            + New change
          </Button>
        </div>
      </div>

      <p className="highbay-visually-hidden" role="status" aria-live="polite">
        {liveAnnouncement}
      </p>

      {boardError !== null ? (
        <Alert id="highbay-board-error" variant="destructive" role="alert">
          {boardError}
        </Alert>
      ) : null}

      <div className="highbay-kanban-grid">
        {COLUMN_ORDER.map((column) => {
          const cards = grouped[column];
          return (
            <section
              key={column}
              id={"highbay-kanban-col-" + column}
              className={"highbay-kanban-col highbay-kanban-col-" + column}
              data-empty={cards.length === 0 ? "true" : "false"}
              aria-labelledby={"highbay-kanban-col-title-" + column}
            >
              <header className="highbay-kanban-col-header">
                <span className={"highbay-status-dot highbay-dot-" + column} aria-hidden="true" />
                <h3
                  id={"highbay-kanban-col-title-" + column}
                  className="highbay-kanban-col-title"
                >
                  {KANBAN_COLUMN_TITLES[column]}
                </h3>
                <span className="highbay-tab-count">{cards.length}</span>
              </header>

              {cards.length === 0 ? (
                <p className="highbay-kanban-empty">
                  {column === "planning"
                    ? "Start a new change to plan with the Architect."
                    : column === "up_next"
                    ? "Agreed changes wait here in priority order."
                    : column === "building"
                    ? changeList.build_paused
                      ? "Builds are paused."
                      : "No build running right now."
                    : column === "ready_to_merge"
                    ? "Verified builds appear here to merge."
                    : "Merged changes appear here."}
                </p>
              ) : (
                <ol
                  className="highbay-kanban-list"
                  role="list"
                  onKeyDown={(event) => {
                    if (event.key === "Escape" && dragIndex !== null) {
                      event.preventDefault();
                      resetDrag();
                    }
                  }}
                >
                  {cards.map((item, idx) => {
                    const title = changeShortTitle(item.summary, item.change_id, 64);
                    const queueEntry = queueMap.get(item.change_id);
                    const activeRoles = activeRolesByChange.get(item.change_id) ?? [];
                    const isPrimary = primaryChangeId === item.change_id;
                    const questionCount = openQuestionCounts[item.change_id];
                    const showDropBefore =
                      column === "up_next" &&
                      dragIndex !== null &&
                      dropSlot === idx &&
                      dropSlot !== dragIndex &&
                      dropSlot !== dragIndex + 1;
                    const showDropAfter =
                      column === "up_next" &&
                      dragIndex !== null &&
                      idx === cards.length - 1 &&
                      dropSlot === cards.length &&
                      dropSlot !== dragIndex + 1;

                    return (
                      <li
                        key={item.change_id}
                        ref={(el) => {
                          if (column === "up_next") {
                            upNextRowRefs.current[idx] = el;
                          }
                        }}
                        id={"highbay-board-card-" + item.change_id}
                        className={
                          "highbay-kanban-card" +
                          (column === "up_next" && dragIndex === idx ? " highbay-card-dragging" : "") +
                          (showDropBefore ? " highbay-card-drop-before" : "") +
                          (showDropAfter ? " highbay-card-drop-after" : "")
                        }
                        data-change-id={item.change_id}
                        data-column={column}
                      >
                        <div className="highbay-kanban-card-top">
                          {column === "up_next" ? (
                            <button
                              type="button"
                              className="highbay-drag-handle"
                              aria-label={`Drag ${title} (currently #${idx + 1} in Up next)`}
                              disabled={disabled || queueBusy || cards.length < 2}
                              onPointerDown={(event) => {
                                if (event.button !== 0 || disabled || queueBusy || cards.length < 2) {
                                  return;
                                }
                                activePointerIdRef.current = event.pointerId;
                                event.currentTarget.setPointerCapture(event.pointerId);
                                setDragIndex(idx);
                                setDropSlot(idx);
                              }}
                              onPointerMove={(event) => {
                                if (event.pointerId !== activePointerIdRef.current || dragIndex === null) {
                                  return;
                                }
                                setDropSlot(computeDropSlot(event.clientY));
                              }}
                              onPointerUp={(event) => {
                                if (event.pointerId !== activePointerIdRef.current) {
                                  return;
                                }
                                const from = dragIndex;
                                const to = dropSlot;
                                resetDrag();
                                if (from !== null && to !== null) {
                                  moveQueueItem(from, to);
                                }
                              }}
                              onPointerCancel={(event) => {
                                if (event.pointerId === activePointerIdRef.current) {
                                  resetDrag();
                                }
                              }}
                              onLostPointerCapture={() => {
                                resetDrag();
                              }}
                            >
                              ⋮⋮
                            </button>
                          ) : null}

                          <button
                            type="button"
                            className="highbay-kanban-card-title-btn"
                            disabled={disabled}
                            onClick={() => onOpenChange(item.change_id)}
                          >
                            {column === "up_next" ? (
                              <span className="highbay-queue-rank">#{idx + 1}</span>
                            ) : null}
                            <span className="highbay-kanban-card-title">{title}</span>
                          </button>
                        </div>

                        {(() => {
                          const cardRest = summaryRemainder(item.summary, title, true);
                          return cardRest !== "" ? (
                            <p className="highbay-kanban-card-summary">{cardRest}</p>
                          ) : null;
                        })()}

                        <div className="highbay-kanban-card-badges">
                          {column === "planning" && item.status === "needs_confirmation" ? (
                            <Badge variant="accent">
                              {questionCount !== undefined && questionCount > 0
                                ? `${questionCount} ${questionCount === 1 ? "question" : "questions"}`
                                : "Needs agreement"}
                            </Badge>
                          ) : null}
                          {column === "planning" && item.status === "confirmed" ? (
                            <Badge variant="outline">Agreed · Held</Badge>
                          ) : null}
                          {item.proposed_revision !== undefined ? (
                            <Badge variant="warning">Update proposed</Badge>
                          ) : null}
                          {(column === "building" || column === "ready_to_merge") &&
                          queueEntry !== undefined ? (
                            <Badge variant="outline">Updated plan queued</Badge>
                          ) : null}
                          {column === "building" && openBuildStarted !== null ? (
                            <Badge variant="default">
                              {describeTestsState(openBuildStarted.test_writer.tests.state)}
                            </Badge>
                          ) : null}
                          {column === "ready_to_merge" ? (
                            <Badge variant="success">Passed all checks</Badge>
                          ) : null}
                          {column === "merged" ? (
                            <Badge variant="outline">Merged</Badge>
                          ) : null}
                          {activeRoles.map((role) => (
                            <Button
                              key={role}
                              variant="pill"
                              className="highbay-mini-role-pill"
                              onClick={(event) => onOpenRoleTerminal(role, event.currentTarget)}
                            >
                              <span className="highbay-role-dot highbay-role-dot-working" aria-hidden="true" />
                              {ROLE_TITLES[role]}
                            </Button>
                          ))}
                        </div>

                        {queueEntry?.last_error !== undefined ? (
                          <Alert variant="warning" className="highbay-inline-alert">
                            <strong>Can&apos;t start: </strong>
                            {queueEntry.last_error}
                          </Alert>
                        ) : null}

                        <div className="highbay-kanban-card-actions">
                          <Button
                            id={"highbay-open-change-" + item.change_id}
                            variant={isPrimary ? "primary" : "secondary"}
                            disabled={disabled}
                            onClick={() => onOpenChange(item.change_id)}
                          >
                            {column === "planning" && item.status === "needs_confirmation"
                              ? "Review plan"
                              : column === "ready_to_merge"
                              ? changeList.target_branch !== undefined
                                ? "Merge into " + changeList.target_branch
                                : "Review & merge"
                              : "Open"}
                          </Button>

                          {column === "planning" && item.status === "confirmed" ? (
                            <Button
                              id={"highbay-queue-change-" + item.change_id}
                              variant="ghost"
                              disabled={disabled || queueBusy}
                              onClick={() => onSetBuildQueue([...queueIds, item.change_id])}
                            >
                              Queue build
                            </Button>
                          ) : null}

                          {column === "up_next" ? (
                            <>
                              {queueEntry?.last_error !== undefined ? (
                                <>
                                  <Button
                                    variant="ghost"
                                    disabled={disabled || queueBusy}
                                    onClick={() => onSetBuildQueue(queueIds)}
                                  >
                                    Retry
                                  </Button>
                                  <Button
                                    variant="ghost"
                                    disabled={disabled}
                                    onClick={() =>
                                      onQuoteToArchitect(
                                        `Build could not start for “${title}”: ${queueEntry.last_error}. Please help resolve this.`,
                                        {
                                          type: "refine_change",
                                          value: {
                                            change_id: item.change_id,
                                            request_revision:
                                              item.proposed_revision ?? item.request_revision,
                                          },
                                        }
                                      )
                                    }
                                  >
                                    Ask Architect
                                  </Button>
                                </>
                              ) : null}
                              <Button
                                id={"highbay-queue-up-" + item.change_id}
                                variant="ghost"
                                aria-label={`Move ${title} higher in Up next`}
                                disabled={disabled || queueBusy || idx === 0}
                                onClick={() => moveQueueItem(idx, idx - 1)}
                              >
                                ↑
                              </Button>
                              <Button
                                id={"highbay-queue-down-" + item.change_id}
                                variant="ghost"
                                aria-label={`Move ${title} lower in Up next`}
                                disabled={disabled || queueBusy || idx === cards.length - 1}
                                onClick={() => moveQueueItem(idx, idx + 2)}
                              >
                                ↓
                              </Button>
                              <Button
                                id={"highbay-queue-hold-" + item.change_id}
                                variant="ghost"
                                aria-label={`Hold ${title} in Planning`}
                                disabled={disabled || queueBusy}
                                onClick={() =>
                                  onSetBuildQueue(queueIds.filter((id) => id !== item.change_id))
                                }
                              >
                                Hold
                              </Button>
                            </>
                          ) : null}

                          {column === "building" && openBuild !== undefined ? (
                            <>
                              <Button
                                variant="ghost"
                                disabled={disabled || pauseBusy}
                                onClick={onToggleBuildPaused}
                              >
                                {changeList.build_paused ? "Resume" : "Pause"}
                              </Button>
                              <Button
                                id="highbay-board-drop-build"
                                variant="ghost"
                                disabled={disabled || dropBusy}
                                onClick={() =>
                                  setConfirmDropTarget({
                                    changeId: openBuild.change_id,
                                    startedAt: openBuild.started_at,
                                  })
                                }
                              >
                                Stop…
                              </Button>
                            </>
                          ) : null}
                        </div>
                      </li>
                    );
                  })}
                </ol>
              )}
            </section>
          );
        })}
      </div>

      <ModalDialog
        id="highbay-drop-build-dialog"
        open={
          confirmDropTarget !== null &&
          openBuild !== undefined &&
          openBuild.change_id === confirmDropTarget.changeId &&
          openBuild.started_at === confirmDropTarget.startedAt
        }
        title="Stop active build?"
        description={
          openBuildCard !== undefined
            ? `Stops Builder and Tester on “${changeShortTitle(openBuildCard.summary, openBuildCard.change_id)}” and frees the build queue.`
            : "Stops the current open build so another change can build."
        }
        onClose={() => setConfirmDropTarget(null)}
        footer={
          <div className="highbay-toolbar-actions">
            <Button variant="ghost" onClick={() => setConfirmDropTarget(null)}>
              Keep building
            </Button>
            {confirmDropTarget !== null &&
            openBuild !== undefined &&
            openBuild.change_id === confirmDropTarget.changeId &&
            openBuild.started_at === confirmDropTarget.startedAt ? (
              <Button
                id="highbay-confirm-drop-build"
                variant="secondary"
                disabled={disabled || dropBusy}
                onClick={() => {
                  const target = confirmDropTarget;
                  setConfirmDropTarget(null);
                  onDropOpenBuild(target.changeId, target.startedAt);
                }}
              >
                {dropBusy ? "Stopping…" : "Stop build"}
              </Button>
            ) : null}
          </div>
        }
      >
        <p>
          Your agreed Change Card stays saved, and any commits already made stay on this
          build&apos;s Git branches.
        </p>
        {grouped.up_next.length > 0 ? (
          <Alert variant="warning">
            <strong>Queued changes ({grouped.up_next.length}): </strong>
            Any change whose plan was drafted before stopping will pause in <strong>Up next</strong>{" "}
            until the Architect refreshes its plan against your current project folder.
          </Alert>
        ) : null}
      </ModalDialog>
    </section>
  );
}
