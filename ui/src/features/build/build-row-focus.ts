// Build row focus owns keyboard focus on Build's row tabs and request rows.
// The arrow, Home and End keys move focus and the selection between stage
// rows. A later target of the same Build mounts the rows again: a dependency
// update, or a change added or set aside. The owner's focused stage tab or
// request row then gets focus back, and closing the files pane after the
// update replaced its opener returns focus to that service's row. The stage
// mounts one BuildView per numbered Build, so stage-tab focus never outlives
// its Build. Request-row focus follows a focused row if it moves to another
// visible list on the same page, or hands focus to the next request still
// shown when it leaves during the same visit.
import { useEffect, useLayoutEffect, useRef, type KeyboardEvent } from "react";

// BuildRowFocus is what each row tab reports, and the owner's row choice.
export interface BuildRowFocus {
  // tabRef records a row's mounted tab.
  tabRef: (key: string) => (tab: HTMLButtonElement | null) => void;
  // focused records the row tab that took keyboard focus.
  focused: (key: string, tab: HTMLElement) => void;
  // blurred lets go of a tab the owner moved away from or clicked outside.
  blurred: (tab: HTMLElement) => void;
  // keyDown moves focus and the selection to the next, previous, first or
  // last row.
  keyDown: (event: KeyboardEvent<HTMLButtonElement>, index: number) => void;
  // select picks the owner's row and drops any pending focus return.
  select: (key: string) => void;
}

// useBuildRowFocus runs after BuildView's own focus effects, so focus they
// move (an open file, a form, a new choice) is never taken back.
//   - loadingSlices: the rows wait for the current target's services.
//   - rowKeys: the rows in list order.
//   - selectedKey: the selected row, the replacement for a row that left.
//   - filesService: the service whose files pane is open, if any.
//   - onSelect: saves the owner's row choice.
export function useBuildRowFocus({ loadingSlices, rowKeys, selectedKey, filesService, onSelect }: {
  loadingSlices: boolean;
  rowKeys: readonly string[];
  selectedKey: string | undefined;
  filesService: string | undefined;
  onSelect: (key: string) => void;
}): BuildRowFocus {
  // tabs holds the mounted row tabs by row key.
  const tabs = useRef<Record<string, HTMLButtonElement | null>>({});
  // focusedTab is the row tab holding keyboard focus. When a later target
  // removes it, displacedRow keeps that row until it returns.
  const focusedTab = useRef<{ key: string; tab: HTMLElement } | null>(null);
  const displacedRow = useRef<string | null>(null);
  // openFiles is the service whose files pane was open at the last render.
  const openFiles = useRef<string | undefined>(undefined);

  // focusRow returns focus to a row's tab, or to the selected row's tab once
  // that row has left Build, without changing the selection.
  const focusRow = (key: string) => {
    const tab = tabs.current[key] ?? (selectedKey === undefined ? null : tabs.current[selectedKey]);
    tab?.focus({ preventScroll: true });
  };

  // A displaced row gets focus back once the rows are read again, while
  // nothing else took focus and the owner kept that row: any focus move or
  // row choice drops the claim.
  useLayoutEffect(() => {
    const focused = focusedTab.current;
    if (focused !== null && !focused.tab.isConnected) {
      focusedTab.current = null;
      if (focusLeftPage()) displacedRow.current = focused.key;
    }
    const displaced = displacedRow.current;
    if (displaced === null || loadingSlices) return;
    displacedRow.current = null;
    focusRow(displaced);
  });
  useEffect(() => {
    const keepFocus = () => { displacedRow.current = null; };
    document.addEventListener("focusin", keepFocus);
    return () => document.removeEventListener("focusin", keepFocus);
  }, []);

  // Closing the files pane returns focus to the control that opened it. This
  // runs after the pane's own return, so only a lost focus goes to the row.
  useEffect(() => {
    const closed = openFiles.current;
    openFiles.current = filesService;
    if (closed !== undefined && filesService === undefined && focusLeftPage()) focusRow(`service:${closed}`);
  });

  const select = (key: string) => {
    displacedRow.current = null;
    onSelect(key);
  };
  return {
    tabRef: (key) => (tab) => { tabs.current[key] = tab; },
    focused: (key, tab) => { focusedTab.current = { key, tab }; },
    blurred: (tab) => {
      // A tab the page removed stays recorded for its return.
      queueMicrotask(() => {
        if (tab.isConnected && focusedTab.current?.tab === tab) focusedTab.current = null;
      });
    },
    keyDown: (event, index) => {
      if (rowKeys.length <= 1) return;
      let next: number | undefined;
      if (event.key === "ArrowDown") next = (index + 1) % rowKeys.length;
      else if (event.key === "ArrowUp") next = (index - 1 + rowKeys.length) % rowKeys.length;
      else if (event.key === "Home") next = 0;
      else if (event.key === "End") next = rowKeys.length - 1;
      if (next === undefined) return;
      event.preventDefault();
      select(rowKeys[next]);
      tabs.current[rowKeys[next]]?.focus();
    },
    select,
  };
}

// useRequestRowFocus preserves a keyboard user's place when a workspace read
// or target remount moves or removes the request row that currently holds
// focus during the same visit. Moving focus outside request rows, blurring
// deliberately to the page, or navigating away clears the claim so background
// updates never steal focus. While the focused control stays mounted, row
// order is checked directly on its own connected list element with zero
// document-wide queries or allocations during unrelated renders.
export function useRequestRowFocus() {
  const focused = useRef<{ control: HTMLElement; list: HTMLElement; origin: SetAsideOrigin } | null>(null);
  const capture = (control: HTMLElement | null) => {
    const record = control === null ? undefined : requestRowRecord(control);
    focused.current = control !== null && record !== undefined ? { control, ...record } : null;
  };
  useEffect(() => {
    const onFocusIn = (event: FocusEvent) => {
      capture(event.target instanceof HTMLElement ? event.target : null);
    };
    const onFocusOut = (event: FocusEvent) => {
      const target = event.target;
      // A control the page just unmounted stays recorded for its return; a
      // connected control that no longer holds document.activeElement was
      // blurred deliberately (leaving the browser window keeps activeElement).
      queueMicrotask(() => {
        if (target instanceof HTMLElement && target.isConnected &&
          document.activeElement !== target && focused.current?.control === target) {
          focused.current = null;
        }
      });
    };
    document.addEventListener("focusin", onFocusIn);
    document.addEventListener("focusout", onFocusOut);
    return () => {
      document.removeEventListener("focusin", onFocusIn);
      document.removeEventListener("focusout", onFocusOut);
    };
  }, []);
  useLayoutEffect(() => {
    const entry = focused.current;
    if (entry === null) return;
    if (window.location.href !== entry.origin.address) {
      focused.current = null;
      return;
    }
    if (entry.control.isConnected) {
      if (document.activeElement !== entry.control) {
        capture(document.activeElement instanceof HTMLElement ? document.activeElement : null);
      } else {
        syncOriginOrder(entry);
      }
      return;
    }
    focused.current = null;
    if (!focusLeftPage()) return;
    const target = setAsideRowFocus(entry.origin);
    if (target === null) return;
    target.focus();
    capture(target);
  });
}

// focusLeftPage reports that no control holds keyboard focus, as after the
// page removed the focused control.
export function focusLeftPage(): boolean {
  return document.activeElement === null || document.activeElement === document.body;
}

// SetAsideOrigin is the request row whose action or link holds focus, by name,
// since a later target of the same Build mounts its lists again: the list (its
// data-request-list), the request (its row's data-request-row), the requests
// that list showed in order the last time it showed this one, and the page
// address then.
export interface SetAsideOrigin {
  list: string;
  request: string;
  requests: readonly string[];
  address: string;
}

// setAsideOrigin records the request row of active (defaulting to the
// document's active element), including a single-request card whose action
// sits in the card header. It returns undefined when focus is on no request
// row, as for a working copy review's Set aside.
export function setAsideOrigin(active: Element | null = document.activeElement): SetAsideOrigin | undefined {
  return requestRowRecord(active)?.origin;
}

// currentSetAsideOrigin updates origin's requests to its list's current
// order while the list still shows its request; once the request left, the
// order it last showed with stays.
export function currentSetAsideOrigin(origin: SetAsideOrigin): SetAsideOrigin {
  const list = requestList(origin.list);
  const requests = list === undefined ? [] : requestIDs(list);
  return requests.includes(origin.request) ? { ...origin, requests } : origin;
}

// setAsideRowFocus finds where focus goes when a request row's opener cannot
// take focus back or a focused request row is unmounted. While the request
// still shows in its list (for example, its Set aside action is disabled while
// pending or its list remounted for a newer target), focus stays on that row's
// own enabled request link. If the request moved to another visible list on
// the same page (such as from In this build to Waiting requests), focus stays
// on that request there. Once the request has left the page, focus moves to
// the link of the first request after it in origin's order that still shows,
// else of the nearest one before it (skipping requests that left with it),
// else to a visible heading (setAsideFocusTarget).
export function setAsideRowFocus(origin: SetAsideOrigin | undefined, preferPane = false): HTMLElement | null {
  if (origin === undefined) return setAsideFocusTarget(preferPane);
  const list = requestList(origin.list);
  const rows = new Map((list === undefined ? [] : requestRows(list)).map((row) => [row.dataset.requestRow, row]));
  const sameRow = rows.get(origin.request);
  if (sameRow !== undefined) return sameRow.querySelector<HTMLElement>("a[href]") ?? setAsideFocusTarget(preferPane);
  const movedRow = findVisibleRequestRow(origin.request);
  if (movedRow !== undefined) return movedRow.querySelector<HTMLElement>("a[href]") ?? setAsideFocusTarget(preferPane);
  const at = origin.requests.indexOf(origin.request);
  const next = origin.requests.slice(at + 1).find((id) => rows.has(id)) ??
    origin.requests.slice(0, Math.max(at, 0)).reverse().find((id) => rows.has(id));
  const row = next === undefined ? undefined : rows.get(next);
  return row?.querySelector<HTMLElement>("a[href]") ?? setAsideFocusTarget(preferPane);
}

// setAsideFocusTarget finds a visible heading when confirming Set aside, or
// dismissing its last notice, removes the control that held focus. A full
// file sheet can cover the Build heading; when preferPane is true (the action
// opened from inside a detail pane such as working copy review), the pane's
// own heading is checked before the main stage headings.
export function setAsideFocusTarget(preferPane = false): HTMLElement | null {
  const view = document.getElementById("highbay-workspace-view");
  if (view === null) return null;
  const mainHeadings = Array.from(view.querySelectorAll<HTMLElement>("main h1[tabindex], main h2[tabindex]"));
  const paneHeadings = Array.from(view.querySelectorAll<HTMLElement>("[data-detail-pane] .dp-head h2"));
  const targets = [
    ...(preferPane ? paneHeadings : mainHeadings),
    ...(preferPane ? mainHeadings : paneHeadings),
    view.querySelector<HTMLElement>(".workspace-where a[href]"),
  ];
  return targets.find((target) => {
    if (target === null || target.closest("[hidden], [inert]") !== null) return false;
    const bounds = target.getBoundingClientRect();
    return bounds.width > 0 && bounds.height > 0 && bounds.top >= 0 && bounds.bottom <= window.innerHeight &&
      target.contains(document.elementFromPoint?.(
        bounds.left + Math.min(bounds.width / 2, 8), bounds.top + bounds.height / 2,
      ) ?? null);
  }) ?? null;
}

// requestRowRecord returns the connected request list element and SetAsideOrigin
// for active, avoiding document-wide list lookups while the row stays mounted.
function requestRowRecord(active: Element | null): { list: HTMLElement; origin: SetAsideOrigin } | undefined {
  const row = originRow(active);
  const list = row?.parentElement ?? null;
  const name = list?.dataset.requestList;
  const request = row?.dataset.requestRow;
  if (row === null || list === null || name === undefined || request === undefined) return undefined;
  return { list, origin: { list: name, request, requests: requestIDs(list), address: window.location.href } };
}

// syncOriginOrder keeps entry.origin.requests in sync with entry.list directly
// on the already-held list element, allocating nothing during unrelated renders.
function syncOriginOrder(entry: { list: HTMLElement; origin: SetAsideOrigin }) {
  if (!entry.list.isConnected) return;
  const children = entry.list.children;
  const current = entry.origin.requests;
  let same = true;
  let count = 0;
  for (let i = 0; i < children.length; i++) {
    const child = children[i];
    if (!(child instanceof HTMLElement) || !child.hasAttribute("data-request-row")) continue;
    if (same && (count >= current.length || current[count] !== child.dataset.requestRow)) same = false;
    count++;
  }
  if (!same || count !== current.length) {
    entry.origin = { ...entry.origin, requests: requestIDs(entry.list) };
  }
}

// originRow finds the request row directly containing active, or the matching
// single-request row owned by a card header marked with data-request-row-header.
function originRow(active: Element | null): HTMLElement | null {
  const direct = active?.closest<HTMLElement>("[data-request-row]") ?? null;
  if (direct !== null) return direct;
  const header = active?.closest<HTMLElement>("[data-request-row-header]");
  const id = header?.dataset.requestRowHeader;
  if (header === null || header === undefined || id === undefined || id === "") return null;
  const rows = Array.from(header.parentElement?.querySelectorAll<HTMLElement>("[data-request-list] > [data-request-row]") ?? []);
  return rows.find((row) => row.dataset.requestRow === id) ?? null;
}

// requestList finds the request list of that name on the page. Each view
// names its request lists apart.
function requestList(name: string): HTMLElement | undefined {
  return Array.from(document.querySelectorAll<HTMLElement>("[data-request-list]"))
    .find((list) => list.dataset.requestList === name);
}

// findVisibleRequestRow locates requestID in any visible request list on the
// current page, so a request moved from In this build to Waiting requests
// keeps the person's keyboard place.
function findVisibleRequestRow(requestID: string): HTMLElement | undefined {
  for (const list of document.querySelectorAll<HTMLElement>("[data-request-list]")) {
    if (list.closest("[hidden], [inert]") !== null) continue;
    const row = requestRows(list).find((item) => item.dataset.requestRow === requestID);
    if (row !== undefined && row.closest("[hidden], [inert]") === null) return row;
  }
  return undefined;
}

// requestRows lists the request rows directly in one list, in order.
function requestRows(list: HTMLElement): HTMLElement[] {
  return Array.from(list.children).filter((child): child is HTMLElement =>
    child instanceof HTMLElement && child.hasAttribute("data-request-row"));
}

// requestIDs names the requests of one list's rows, in order.
function requestIDs(list: HTMLElement): string[] {
  return requestRows(list).flatMap((row) => row.dataset.requestRow ?? []);
}
