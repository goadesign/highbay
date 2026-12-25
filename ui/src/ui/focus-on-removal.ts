// Keep keyboard focus on the page when a reread or a closed review removes
// the control that held it.
import { useCallback, type RefObject } from "react";

// useFocusOnRemoval records focus before React detaches the content. Normal
// navigation can place focus during the commit before the heading recovers it.
export function useFocusOnRemoval(heading: RefObject<HTMLElement | null>) {
  return useCallback((node: HTMLElement | null) => {
    if (node === null) return;
    return () => {
      const doc = node.ownerDocument;
      const active = doc.activeElement;
      if (active === null || !node.contains(active)) return;

      queueMicrotask(() => {
        const current = doc.activeElement;
        const target = heading.current;
        if (!active.isConnected && (current === doc.body || current === doc.documentElement) &&
            target?.isConnected && target.closest("[hidden], [inert]") === null) {
          target.focus({ preventScroll: true });
        }
      });
    };
  }, [heading]);
}
