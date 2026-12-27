// Page events connect the open workspace to the browser tab around it: the
// skip link, the quick-message shortcut, the tab being hidden or shown,
// leaving with unsent words, and Back or Forward.
import { browserLink } from "./workspace-route";

// PageEventsHost is what the open workspace does when the tab around it
// changes.
export interface PageEventsHost {
  // view is the workspace stage that the skip link focuses.
  view: HTMLElement;
  // toggleQuickMessage opens or closes the quick message on Cmd or Ctrl+J.
  toggleQuickMessage: () => void;
  // hidden stops waiting for changes while the tab is hidden.
  hidden: () => void;
  // shown renders the page, checks the session and waits for changes again.
  shown: () => void;
  // asksBeforeLeaving answers whether leaving now would lose unsent words, so
  // the browser asks first.
  asksBeforeLeaving: () => boolean;
  // followHistory opens the address that Back or Forward selected.
  followHistory: () => void;
}

// observeTopbarHeight publishes the combined height of the sticky top shell
// (navigation bar plus any active global notices) onto :root as --topbar-h so
// fixed detail panes, scroll anchors, and phone full-screen terminals stay
// flush beneath it from one ResizeObserver.
export function observeTopbarHeight(topElement: HTMLElement): () => void {
  const root = topElement.ownerDocument.documentElement;
  const measure = () => {
    root.style.setProperty("--topbar-h", `${topElement.offsetHeight}px`);
  };
  measure();
  const ResizeObs = topElement.ownerDocument.defaultView?.ResizeObserver;
  const observer = ResizeObs === undefined ? undefined : new ResizeObs(measure);
  observer?.observe(topElement);
  return () => {
    observer?.disconnect();
    root.style.removeProperty("--topbar-h");
  };
}

// listenForPageEvents adds the open workspace's listeners to the page for
// the rest of its life; openWorkspace calls it once.
export function listenForPageEvents(host: PageEventsHost) {
  document.getElementById("highbay-skip-link")?.addEventListener("click", (event) => {
    event.preventDefault();
    host.view.focus();
  });
  document.addEventListener("keydown", (event) => {
    if (event.defaultPrevented || !(event.metaKey || event.ctrlKey) || event.altKey || event.shiftKey) return;
    if (event.key.toLowerCase() !== "j") return;
    const target = event.target;
    if (target instanceof HTMLElement && target.closest(".xterm") !== null) return;
    event.preventDefault();
    host.toggleQuickMessage();
  });
  document.addEventListener("visibilitychange", () => {
    if (document.hidden) host.hidden();
    else host.shown();
  });
  window.addEventListener("beforeunload", (event) => {
    if (host.asksBeforeLeaving()) event.preventDefault();
  });
  // Browsers fire popstate before hashchange for a replacement link. The
  // stage address did not change, so leave its selected content mounted.
  window.addEventListener("popstate", () => {
    if (browserLink() === null) host.followHistory();
  });
}
