// The Set aside notices tell the person how their Set aside presses settled
// after they stopped watching the confirmation, over whatever they are reading.
import React, { useId, useLayoutEffect, useRef, useState } from "react";
import type { WorkspaceAddress } from "../../domain/journey";
import { Button, WorkspaceLink } from "../../ui";
import { setAsideFocusTarget } from "./build-row-focus";

// SetAsideNotice is how one press settled, named as the person confirmed it.
// id is the request revision the press sent, from says whether it left the
// build or the waiting requests, and build says what the server reported the
// press did to the build: ended it, or kept it open without the request. It
// is undefined when the press changed no build or only a later read
// confirmed it, so the notice states no consequence it cannot prove.
export type SetAsideNotice = { id: string; title: string; from: "build" | "waiting" } & (
  | { kind: "set_aside"; build: "ended" | "stays_open" | undefined }
  | { kind: "refused"; message: string }
  | { kind: "unconfirmed" }
);

// FocusAfterDismiss is where focus goes once a Dismiss has removed its
// notice: the notice that takes its place, Show all, or the view's heading.
type FocusAfterDismiss = { kind: "notice"; id: string } | { kind: "toggle" } | { kind: "heading" };

// SetAsideNotices shows the notices in one card in the work area's floating
// notices (attention.css), in the order they arrived. One notice reads in
// full. Two or more show how many there are and how many need attention (a
// refusal or a lost reply), and Show all lists every notice inside the card,
// in a bounded list that keeps its scroll position. The card never takes
// focus, opens its list or moves the page under the reader, and a notice
// stays until its Dismiss. A notice that holds focus stays shown, so a
// focused control always acts on the notice it sits in. Dismiss moves focus
// to the notice that takes its place, to Show all, or to the view's heading
// after the last one. home names Work as the page shows it; on Work, the card
// offers no link to it.
export function SetAsideNotices({ notices, home, onHome, onNavigate, onDismiss }: {
  notices: readonly SetAsideNotice[];
  home: string;
  onHome: boolean;
  onNavigate: (address: WorkspaceAddress) => void;
  onDismiss: (id: string) => void;
}) {
  const listID = useId();
  const card = useRef<HTMLDivElement>(null);
  const list = useRef<HTMLUListElement>(null);
  const scrolled = useRef(0);
  const focusAfter = useRef<FocusAfterDismiss | undefined>(undefined);
  const [open, setOpen] = useState(false);
  // focused is the notice whose row holds focus.
  const [focused, setFocused] = useState<string>();
  const many = notices.length > 1;
  if (open && !many) setOpen(false);
  if (focused !== undefined && !notices.some((notice) => notice.id === focused)) setFocused(undefined);
  const rows = many && !open ? notices.filter((notice) => notice.id === focused) : notices;
  // held is a row a closed list still shows because it holds focus.
  const held = many && !open && rows.length > 0;

  useLayoutEffect(() => {
    if (open && list.current !== null) list.current.scrollTop = scrolled.current;
  }, [open]);
  useLayoutEffect(() => {
    const target = focusAfter.current;
    if (target === undefined) return;
    focusAfter.current = undefined;
    if (target.kind === "heading") {
      setAsideFocusTarget()?.focus({ preventScroll: true });
      return;
    }
    const element = target.kind === "toggle" ? card.current?.querySelector<HTMLElement>("[aria-controls]")
      : Array.from(card.current?.querySelectorAll<HTMLElement>("[data-set-aside-notice]") ?? [])
        .find((row) => row.dataset.setAsideNotice === target.id);
    element?.focus();
  });

  if (notices.length === 0) return null;
  // dismiss removes one notice. When focus was in the card, it then goes to
  // the notice shown in its place, else Show all, else the view's heading.
  const dismiss = (id: string) => {
    if (card.current?.contains(document.activeElement) === true) {
      const at = notices.findIndex((notice) => notice.id === id);
      const rest = notices.filter((notice) => notice.id !== id);
      const next = rest.length === 1 || open ? rest[at] ?? rest[at - 1] : undefined;
      focusAfter.current = next !== undefined ? { kind: "notice", id: next.id }
        : rest.length > 0 ? { kind: "toggle" } : { kind: "heading" };
    }
    onDismiss(id);
  };
  const link = onHome ? null : <WorkspaceLink address={{ kind: "project" }} onNavigate={onNavigate}>Open {home}</WorkspaceLink>;
  const attention = notices.filter((notice) => notice.kind !== "set_aside").length;
  return (
    <div ref={card} className="set-aside-notice" role={many ? undefined : notices[0].kind === "set_aside" ? "status" : "alert"}
      data-attention={many && !open && attention > 0 ? "" : undefined}>
      {many ? (
        <div className="set-aside-notice-summary">
          <p role="status">
            {`${notices.length} Set aside results.`}
            {attention === 0 ? "" : ` ${attention} ${attention === 1 ? "needs" : "need"} attention.`}
          </p>
          <div className="set-aside-notice-actions">
            {held ? null : link}
            <Button variant="ghost" aria-expanded={open} aria-controls={listID} onClick={() => setOpen(!open)}>
              {open ? "Hide" : "Show all"}
            </Button>
          </div>
        </div>
      ) : null}
      <ul ref={list} id={listID} className="set-aside-notice-list" hidden={rows.length === 0}
        onScroll={(event) => { scrolled.current = event.currentTarget.scrollTop; }}>
        {rows.map((notice) => (
          <li key={notice.id} data-set-aside-notice={notice.id} tabIndex={-1}
            data-attention={many && notice.kind !== "set_aside" ? "" : undefined}
            onFocus={() => setFocused(notice.id)}
            onBlur={(event) => {
              const leftWindow = event.relatedTarget === null && !document.hasFocus();
              if (!leftWindow && !event.currentTarget.contains(event.relatedTarget)) setFocused(undefined);
            }}>
            <p>{noticeText(notice, home, onHome)}</p>
            <div className="set-aside-notice-actions">
              {many && !held ? null : link}
              <Button variant="ghost" onClick={() => dismiss(notice.id)}>Dismiss</Button>
            </div>
          </li>
        ))}
      </ul>
    </div>
  );
}

// noticeText says how one press settled. A press the server said kept the
// build open says so in the past tense, since the build may since have
// changed, as when someone restored the request.
function noticeText(notice: SetAsideNotice, home: string, onHome: boolean): string {
  const request = `“${notice.title}”`;
  return notice.kind === "set_aside"
    ? `${request} was set aside.${notice.build === "ended" ? " The build ended."
      : notice.build === "stays_open" ? " The build stayed open without it." : ""}`
    : notice.kind === "refused" ? `Couldn’t set ${request} aside. ${notice.message}`
    : `Highbay couldn’t confirm whether ${request} was set aside. Before trying again, check${onHome ? "" : ` in ${home}`}` +
      ` whether it is ${notice.from === "build" ? "in the build" : "under Waiting requests"} or under Set aside.`;
}
