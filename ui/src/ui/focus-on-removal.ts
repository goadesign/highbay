// Keep keyboard focus on the page when a reread or a closed review removes
// the control that held it.
import { useCallback, type RefObject } from "react";

// isVisibleTarget reports whether target can take focus inside the active document.
export function isVisibleTarget(target: HTMLElement | null): target is HTMLElement {
  if (target === null || !target.isConnected || target.closest("[hidden], [inert]") !== null) return false;
  if (typeof target.checkVisibility === "function") return target.checkVisibility({ visibilityProperty: true });
  const style = target.ownerDocument.defaultView?.getComputedStyle(target);
  return style === undefined || (style.display !== "none" && style.visibility !== "hidden");
}

// fallbackTarget resolves caller-scoped destination selectors in priority
// order inside main when the card that owned heading remounted or left the page.
function fallbackTarget(
  stage: HTMLElement | null,
  selectors: readonly string[] | undefined,
): HTMLElement | null {
  if (selectors === undefined || !isVisibleTarget(stage)) return null;
  for (const query of selectors) {
    for (const candidate of stage.querySelectorAll<HTMLElement>(query)) {
      if (isVisibleTarget(candidate)) return candidate;
    }
  }
  return null;
}

// resolveFocusFallback keeps focus on the caller's visible heading when it
// remains mounted, and otherwise falls back to the first visible destination
// matching fallbackSelectors (in caller priority order) inside the caller's main stage.
export function resolveFocusFallback(
  heading: HTMLElement | null,
  stage: HTMLElement | null,
  fallbackSelectors: readonly string[] | undefined,
): HTMLElement | null {
  return isVisibleTarget(heading) ? heading : fallbackTarget(stage, fallbackSelectors);
}

// showsAt reports whether the window shows element, or something inside it,
// at the point (x, y), rather than chrome drawn over it or nothing at all.
function showsAt(element: Element, x: number, y: number): boolean {
  return element.contains(element.ownerDocument.elementFromPoint?.(x, y) ?? null);
}

// useFocusOnRemoval records focus before React detaches the content. Normal
// navigation can place focus during the commit before the heading recovers it.
// Callers whose card can remount or leave the page pass fallbackSelector to
// name the surviving page's marked recovery destination inside main.
// When the person could see the control that held focus, the destination's
// first line is brought into view too: nearest scrolls only as far as the
// page's scroll padding needs, so the top bar and the Agents bar never cover
// it. A destination whose first line shows, such as the Agents list inside
// that padding or a tall view, is not moved.
export function useFocusOnRemoval(heading: RefObject<HTMLElement | null>, fallbackSelector?: string) {
  return useCallback((node: HTMLElement | null) => {
    if (node === null) return;
    return () => {
      const doc = node.ownerDocument;
      const active = doc.activeElement;
      if (active === null || !node.contains(active)) return;
      const stage = fallbackSelector === undefined ? null : node.closest<HTMLElement>("main");
      const bounds = active.getBoundingClientRect();
      const wasInView = showsAt(active, bounds.left + bounds.width / 2, bounds.top + bounds.height / 2);

      queueMicrotask(() => {
        const current = doc.activeElement;
        if (active.isConnected || (current !== doc.body && current !== doc.documentElement)) return;
        const selectors = fallbackSelector === undefined ? undefined : [fallbackSelector];
        const target = resolveFocusFallback(heading.current, stage, selectors);
        if (target === null) return;
        const start = target.getBoundingClientRect();
        if (wasInView && !showsAt(target, start.left + start.width / 2, start.top + 1)) {
          target.scrollIntoView?.({ block: "nearest" });
        }
        target.focus({ preventScroll: true });
      });
    };
  }, [heading, fallbackSelector]);
}
