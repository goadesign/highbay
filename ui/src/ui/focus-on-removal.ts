// Keep keyboard focus on the page when a reread or a closed review removes
// the control that held it.
import { useCallback, type RefObject } from "react";

// isVisibleTarget reports whether target can take focus inside the active document.
function isVisibleTarget(target: HTMLElement | null): target is HTMLElement {
  if (target === null || !target.isConnected || target.closest("[hidden], [inert]") !== null) return false;
  const style = target.ownerDocument.defaultView?.getComputedStyle(target);
  return style === undefined || (style.display !== "none" && style.visibility !== "hidden");
}

// fallbackTarget resolves a caller-scoped fallback when the card that owned
// heading remounted or left the page: either a surviving owner's ref or an
// explicit destination selector inside main.
function fallbackTarget(
  stage: HTMLElement | null, fallback: RefObject<HTMLElement | null> | string | undefined,
): HTMLElement | null {
  if (fallback === undefined) return null;
  if (typeof fallback !== "string") return isVisibleTarget(fallback.current) ? fallback.current : null;
  if (!isVisibleTarget(stage)) return null;
  for (const candidate of stage.querySelectorAll<HTMLElement>(fallback)) {
    if (isVisibleTarget(candidate)) return candidate;
  }
  return null;
}

// useFocusOnRemoval records focus before React detaches the content. Normal
// navigation can place focus during the commit before the heading recovers it.
// Callers whose card can remount or leave the page pass fallback to name the
// surviving page's explicit recovery target.
export function useFocusOnRemoval(
  heading: RefObject<HTMLElement | null>,
  fallback?: RefObject<HTMLElement | null> | string,
) {
  return useCallback((node: HTMLElement | null) => {
    if (node === null) return;
    return () => {
      const doc = node.ownerDocument;
      const active = doc.activeElement;
      if (active === null || !node.contains(active)) return;
      const stage = typeof fallback === "string" ? node.closest<HTMLElement>("main") : null;

      queueMicrotask(() => {
        const current = doc.activeElement;
        if (active.isConnected || (current !== doc.body && current !== doc.documentElement)) return;
        const target = isVisibleTarget(heading.current) ? heading.current : fallbackTarget(stage, fallback);
        target?.focus({ preventScroll: true });
      });
    };
  }, [heading, fallback]);
}
