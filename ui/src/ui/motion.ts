// Shared timing and presence for animated browser surfaces.
import { useEffect, useState, type RefObject } from "react";

export interface PresenceState {
  readonly mounted: boolean;
  readonly state: "open" | "closing";
}

const NARROW_TOAST_MEDIA = "(max-width: 680px)";
const EDITABLE_FOCUS_SELECTOR = 'input, textarea, select, [contenteditable="true"], [role="textbox"]';
const LIVE_ITEM_POSITION = "live-item-position";
const REVEAL_AFTER_MOVE = "reveal-after-move";

// motionDuration reads a computed CSS duration for Web Animations, which expects milliseconds.
export function motionDuration(style: CSSStyleDeclaration, token: `--dur-${string}`): number {
  const duration = /^([+-]?(?:\d*\.)?\d+(?:e[+-]?\d+)?)(ms|s)$/i.exec(style.getPropertyValue(token).trim());
  if (duration === null) return Number.NaN;
  return Number(duration[1]) * (duration[2].toLowerCase() === "s" ? 1000 : 1);
}

// animateLiveLayout moves surviving rows from their previous positions along
// one axis and reveals an insertion only after the rows that cross its space
// move away. The axis is "y" for stacked rows and "x" for the stage column
// when the Activity panel opens or closes.
export function animateLiveLayout(
  before: ReadonlyMap<HTMLElement, number>,
  after: ReadonlyMap<HTMLElement, number>,
  container: HTMLElement,
  durationToken: `--dur-${string}`,
  easingToken: `--ease-${string}`,
  axis: "x" | "y" = "y",
): void {
  if (typeof container.getAnimations !== "function") return;
  const style = getComputedStyle(container);
  const slide = motionDuration(style, durationToken);
  if (!(slide > 0)) return;
  const slideEase = style.getPropertyValue(easingToken).trim();
  const horizontal = axis === "x";
  const moves: { start: number; end: number }[] = [];
  for (const [element, position] of after) {
    const previous = before.get(element);
    if (previous === undefined || previous === position) continue;
    const running = element.getAnimations().find((animation) => animation.id === LIVE_ITEM_POSITION);
    const transform = running === undefined ? "none" : getComputedStyle(element).transform;
    const matrix = transform === "none" ? undefined : new DOMMatrixReadOnly(transform);
    const offset = matrix === undefined ? 0 : horizontal ? matrix.m41 : matrix.m42;
    const shift = previous - position + offset;
    running?.cancel();
    const bounds = element.getBoundingClientRect();
    const start = horizontal ? bounds.left : bounds.top;
    const size = horizontal ? bounds.width : bounds.height;
    moves.push({
      start: Math.min(start, start + shift),
      end: Math.max(start + size, start + shift + size),
    });
    const move = horizontal ? "translateX" : "translateY";
    element.animate([
      { transform: `${move}(${shift}px)` },
      { transform: `${move}(0)` },
    ], { id: LIVE_ITEM_POSITION, duration: slide, fill: "backwards", easing: slideEase });
  }
  if (moves.length === 0) return;
  const fade = motionDuration(style, "--dur-short");
  if (!(fade > 0)) return;
  const fadeEase = style.getPropertyValue("--ease-standard").trim();
  for (const element of after.keys()) {
    const pending = element.getAnimations().find((animation) =>
      animation.id === REVEAL_AFTER_MOVE && animation.effect?.getComputedTiming().progress === 0);
    if (before.has(element) && pending === undefined) continue;
    const bounds = element.getBoundingClientRect();
    const start = horizontal ? bounds.left : bounds.top;
    const end = horizontal ? bounds.right : bounds.bottom;
    if (!moves.some((move) => start < move.end && end > move.start)) continue;
    pending?.cancel();
    element.animate([
      { opacity: 0, visibility: "hidden" },
      { opacity: 1, visibility: "visible" },
    ], { id: REVEAL_AFTER_MOVE, delay: slide, duration: fade, fill: "backwards", easing: fadeEase });
  }
}

// finishLiveLayout settles rows immediately before an explicit focus request.
export function finishLiveLayout(container: HTMLElement): void {
  for (const animation of container.getAnimations?.({ subtree: true }) ?? []) {
    if (animation.id === LIVE_ITEM_POSITION || animation.id === REVEAL_AFTER_MOVE) animation.cancel();
  }
}

// useCheckSettling animates a mounted check only when it becomes complete.
export function useCheckSettling(done: boolean, enabled: boolean): boolean {
  const [transition, setTransition] = useState({ done, settling: false });
  if (transition.done !== done) setTransition({ done, settling: done && enabled });
  else if (transition.settling && !enabled) setTransition({ done, settling: false });
  return transition.settling && enabled;
}

// isNarrowEditableFocused reports whether a phone-width viewport currently has
// keyboard focus inside an editable control outside the arrival toast, so the
// toast stays quiet instead of occluding active drafting or virtual keyboards.
export function isNarrowEditableFocused(): boolean {
  if (typeof window === "undefined" || typeof document === "undefined") return false;
  if (typeof window.matchMedia !== "function" || !window.matchMedia(NARROW_TOAST_MEDIA).matches) {
    return false;
  }
  const active = document.activeElement;
  if (!(active instanceof HTMLElement)) return false;
  if (active.closest("#highbay-arrival-toast") !== null) return false;
  return active.isContentEditable || active.matches(EDITABLE_FOCUS_SELECTOR);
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
