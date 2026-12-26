// Keep keyboard focus on the page when a reread or a closed review removes
// the control that held it.
import { useCallback, type RefObject } from "react";

// isVisibleTarget reports whether target can take focus inside the active document.
function isVisibleTarget(target: HTMLElement | null): target is HTMLElement {
  if (target === null || !target.isConnected || target.closest("[hidden], [inert]") !== null) return false;
  const style = target.ownerDocument.defaultView?.getComputedStyle(target);
  return style === undefined || (style.display !== "none" && style.visibility !== "hidden");
}

// fallbackTarget resolves a caller-scoped destination selector inside main when
// the card that owned heading remounted or left the page.
function fallbackTarget(stage: HTMLElement | null, selector: string | undefined): HTMLElement | null {
  if (selector === undefined || !isVisibleTarget(stage)) return null;
  for (const candidate of stage.querySelectorAll<HTMLElement>(selector)) {
    if (isVisibleTarget(candidate)) return candidate;
  }
  return null;
}

// resolveFocusFallback keeps focus on the caller's visible heading when it
// remains mounted, and otherwise falls back to the first visible destination
// matching fallbackSelector inside the caller's main stage.
export function resolveFocusFallback(
  heading: HTMLElement | null,
  stage: HTMLElement | null,
  fallbackSelector: string | undefined,
): { target: HTMLElement | null; usedFallback: boolean } {
  if (isVisibleTarget(heading)) return { target: heading, usedFallback: false };
  const target = fallbackTarget(stage, fallbackSelector);
  return { target, usedFallback: target !== null };
}

// useFocusOnRemoval records focus before React detaches the content. Normal
// navigation can place focus during the commit before the heading recovers it.
// Callers whose card can remount or leave the page pass fallbackSelector to
// name the surviving page's marked recovery destination inside main.
// A visible control that leaves its card can bring the fallback into view.
export function useFocusOnRemoval(heading: RefObject<HTMLElement | null>, fallbackSelector?: string) {
  return useCallback((node: HTMLElement | null) => {
    if (node === null) return;
    return () => {
      const doc = node.ownerDocument;
      const active = doc.activeElement;
      if (active === null || !node.contains(active)) return;
      const stage = fallbackSelector === undefined ? null : node.closest<HTMLElement>("main");
      const bounds = stage === null ? undefined : active.getBoundingClientRect();
      const wasInView = bounds !== undefined &&
        active.contains(doc.elementFromPoint?.(bounds.left + bounds.width / 2, bounds.top + bounds.height / 2) ?? null);

      queueMicrotask(() => {
        const current = doc.activeElement;
        if (active.isConnected || (current !== doc.body && current !== doc.documentElement)) return;
        const { target, usedFallback } = resolveFocusFallback(heading.current, stage, fallbackSelector);
        if (usedFallback && wasInView) target?.scrollIntoView?.({ block: "nearest" });
        target?.focus({ preventScroll: true });
      });
    };
  }, [heading, fallbackSelector]);
}
