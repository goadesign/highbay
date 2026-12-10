// Shared mount/unmount presence lifecycle hook for GPU-animated surfaces.
import { useEffect, useState, type RefObject } from "react";

export interface PresenceState {
  readonly mounted: boolean;
  readonly state: "open" | "closing";
}

// usePresence keeps a transient surface mounted long enough for its CSS exit
// transition/animation to finish, then unmounts cleanly. When reduced motion
// collapses durations to 0ms or when running in JSDOM (no Web Animations API),
// getAnimations() returns empty so exit unmounts immediately on the next tick.
export function usePresence(open: boolean, ref: RefObject<HTMLElement | null>): PresenceState {
  const [mounted, setMounted] = useState(open);

  if (open && !mounted) {
    setMounted(true);
  }

  useEffect(() => {
    if (open || !mounted) return;
    let cancelled = false;
    const finish = () => {
      if (!cancelled) setMounted(false);
    };
    const fallback = window.setTimeout(finish, 350);
    const frame = window.requestAnimationFrame(() => {
      if (cancelled) return;
      const el = ref.current;
      const animations = typeof el?.getAnimations === "function" ? el.getAnimations() : [];
      if (animations.length === 0) {
        finish();
        return;
      }
      void Promise.allSettled(animations.map((animation) => animation.finished)).then(finish);
    });
    return () => {
      cancelled = true;
      window.cancelAnimationFrame(frame);
      window.clearTimeout(fallback);
    };
  }, [open, mounted, ref]);

  return { mounted: open || mounted, state: open ? "open" : "closing" };
}
