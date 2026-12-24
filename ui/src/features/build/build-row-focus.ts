// Build row focus owns keyboard focus on Build's row tabs. The arrow, Home
// and End keys move focus and the selection between rows. A later target of
// the same Build mounts the rows again: a dependency update, or a change
// added or set aside. The owner's focused row then gets focus back, and
// closing the files pane after the update replaced its opener returns focus
// to that service's row. The stage mounts one BuildView per numbered Build,
// so nothing recorded here outlives its Build.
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

// focusLeftPage reports that no control holds keyboard focus, as after the
// page removed the focused control.
export function focusLeftPage(): boolean {
  return document.activeElement === null || document.activeElement === document.body;
}

// setAsideFocusTarget finds a visible heading when confirming Set aside
// removes its action. A full file sheet can cover the Build heading.
export function setAsideFocusTarget(): HTMLElement | null {
  const view = document.getElementById("highbay-workspace-view");
  if (view === null) return null;
  const targets = [
    ...view.querySelectorAll<HTMLElement>("main h1[tabindex], main h2[tabindex]"),
    ...view.querySelectorAll<HTMLElement>("[data-detail-pane] .dp-head h2"),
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
