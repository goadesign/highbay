// The Set aside notices tell the person how their Set aside presses settled
// after they stopped watching the confirmation, over whatever they are reading.
import React, { useId, useLayoutEffect, useRef, useState } from "react";
import type { WorkspaceAddress } from "../../domain/journey";
import { Button, WorkspaceLink } from "../../ui";
import type { RequestPlace } from "../../workspace-build-agreements";
import { setAsideFocusTarget } from "./build-row-focus";

// SetAsideSource is the list of Work a press took its request from: the
// build, Waiting requests, or Preparing the next build.
export type SetAsideSource = "build" | "waiting" | "preparing";

// SetAsideNotice is how one press settled, named as the person confirmed it.
// id is the request revision the press sent, from is the list it left, and
// place is where the latest read since the reply lists it: "unread" until
// such a read succeeds, undefined when that read lists it nowhere. build says
// what the server reported the press did to the build: ended it, or kept it
// open without the request. It is undefined when the press changed no build
// or only a later read confirmed it, so the notice states no consequence it
// cannot prove.
export type SetAsideNotice = {
  id: string; title: string; from: SetAsideSource; place: RequestPlace | "unread" | undefined;
} & (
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
// focus or opens its list, and it moves the page only to uncover a control
// that holds focus under it. A notice stays until its Dismiss. A notice that holds focus stays shown, so a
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
  // While the card shows, the root holds the height of the band the floating
  // notices (the card's parent) cover at the bottom of the window, and body
  // keeps that band as scroll padding (attention.css), so a control that
  // takes focus there scrolls clear of the card. When the notices appear or
  // grow, or the window changes, over a control that already holds focus
  // outside them, the page scrolls just enough to uncover it.
  const shown = notices.length > 0;
  useLayoutEffect(() => {
    const toasts = card.current?.parentElement;
    if (!shown || toasts === null || toasts === undefined) return;
    const root = document.documentElement;
    const keepFocusClear = () => {
      const cover = toasts.getBoundingClientRect();
      root.style.setProperty("--set-aside-notice-cover", `${Math.ceil(window.innerHeight - cover.top)}px`);
      const active = document.activeElement;
      if (!(active instanceof HTMLElement) || active === document.body || toasts.contains(active)) return;
      const rect = active.getBoundingClientRect();
      if (rect.bottom > cover.top && rect.top < cover.bottom && rect.right > cover.left && rect.left < cover.right) {
        active.scrollIntoView({ block: "nearest" });
      }
    };
    keepFocusClear();
    const observer = new ResizeObserver(keepFocusClear);
    observer.observe(toasts);
    window.addEventListener("resize", keepFocusClear);
    return () => {
      observer.disconnect();
      window.removeEventListener("resize", keepFocusClear);
      root.style.removeProperty("--set-aside-notice-cover");
    };
  }, [shown]);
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

// sourceNames and placeNames name Work's lists as the notice text uses them.
const sourceNames: Record<SetAsideSource, string> = {
  build: "the build", waiting: "Waiting requests", preparing: "Preparing the next build",
};
const placeNames: Record<SetAsideSource, string> = {
  build: "in the build", waiting: "under Waiting requests", preparing: "under Preparing the next build",
};

// noticeText says how one press settled and the list it left, so two
// requests with one title stay apart. A press the server said kept the build
// open says so in the past tense, since the build may since have changed. It
// then says where the latest read lists the request when that is not Set
// aside, without saying who moved it, or that the page has not read the
// workspace since the reply, so a stale list is not taken for the result. A
// request set aside and now listed where it was before is back there, which
// names its list once.
function noticeText(notice: SetAsideNotice, home: string, onHome: boolean): string {
  const request = `“${notice.title}”`;
  const back = notice.kind === "set_aside" && notice.place === notice.from;
  const place = notice.place === "unread" ? " The page hasn’t caught up yet."
    : notice.place === undefined || notice.place === "set_aside" ? ""
    : ` It’s ${back ? "back" : "now"} ${placeNames[notice.place]}.`;
  if (notice.kind === "set_aside") {
    const build = notice.build === "ended" ? " The build ended."
      : notice.build === "stays_open" ? " The build stayed open without it." : "";
    return `${request} was set aside${back ? "" : ` from ${sourceNames[notice.from]}`}.${build}${place}`;
  }
  if (notice.kind === "refused") return `Couldn’t set ${request} aside from ${sourceNames[notice.from]}. ${notice.message}`;
  const unsure = `Highbay couldn’t confirm whether ${request} was set aside.`;
  // A read that lists this version nowhere answers where it was without
  // proving why it left: it may have merged, or a newer one may have its place.
  if (notice.place === undefined) {
    return `${unsure} That version is no longer ${placeNames[notice.from]}.${onHome ? "" : ` Check ${home} for its current state.`}`;
  }
  if (notice.place !== "unread") return unsure + place;
  // A request that left the build may have a newer agreed version instead of
  // an entry under Set aside, so the build itself is where to check.
  return `${unsure}${place} Before trying again, check${onHome ? "" : ` in ${home}`} whether it is ` +
    (notice.from === "build" ? "still in the build." : `${placeNames[notice.from]} or under Set aside.`);
}
