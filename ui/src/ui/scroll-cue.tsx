// The cue that a menu or a panel has more below what it shows. macOS hides
// scrollbars until the person scrolls, so a list cut between two rows looks
// complete without it.
import { Icon } from "./icon";

// markMoreBelow keeps data-more-below on frame while the last item of rows ends
// below its visible part; padding after that item doesn't count. onMeasured learns
// whether rows can scroll at all. It returns the cleanup for the ref that called
// it. ScrollCue must be a direct child of frame.
export function markMoreBelow(frame: HTMLElement, rows: HTMLElement, onMeasured?: (scrolls: boolean) => void): () => void {
  const update = () => {
    const end = rows.lastElementChild?.getBoundingClientRect().bottom ?? 0;
    // Browsers place items at fractions of a pixel.
    frame.toggleAttribute("data-more-below", end > rows.getBoundingClientRect().bottom + 1);
    onMeasured?.(rows.scrollHeight > rows.clientHeight + 1);
  };
  const resize = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(update);
  resize?.observe(rows);
  const content = new window.MutationObserver(update);
  content.observe(rows, { childList: true, subtree: true, characterData: true });
  rows.addEventListener("scroll", update, { passive: true });
  return () => {
    resize?.disconnect();
    content.disconnect();
    rows.removeEventListener("scroll", update);
    frame.removeAttribute("data-more-below");
  };
}

// ScrollCue is the down arrow at the end of a frame marked by markMoreBelow.
export function ScrollCue() {
  return <span className="ui-scroll-cue" aria-hidden="true"><Icon name="caret" /></span>;
}
