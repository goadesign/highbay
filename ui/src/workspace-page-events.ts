// Page events connect the open workspace to the browser tab around it: the
// skip link, the Project channel shortcut, the tab being hidden or shown,
// leaving with unsent words, and Back or Forward.
import { browserLink, sessionKey } from "./workspace-route";
import type { SessionController } from "./workspace-session-controller";

// PageEventsHost is what the open workspace does when the tab around it
// changes.
export interface PageEventsHost {
  // view is the workspace stage that the skip link focuses.
  view: HTMLElement;
  // toggleProjectChannel opens or closes Project channel on Cmd or Ctrl+J.
  toggleProjectChannel: () => void;
  // hidden stops waiting for changes while the tab is hidden.
  hidden: () => void;
  // shown renders the page, checks the session and waits for changes again.
  shown: () => void;
  // asksBeforeLeaving answers whether leaving now would lose unsent words, so
  // the browser asks first.
  asksBeforeLeaving: () => boolean;
  // followHistory opens the address that Back or Forward selected.
  followHistory: () => void;
  // storageChanged relays browser storage updates from another tab on the same origin.
  storageChanged?: (key: string | null) => void;
}

// startBrowserSession opens the tab's initial session and relays later links
// and credential changes to the same session controller.
export function startBrowserSession(session: Pick<SessionController, "signIn" | "resumeFromStorage">) {
  window.addEventListener("storage", (event) => {
    if (event.key === sessionKey) void session.resumeFromStorage();
  });
  window.addEventListener("hashchange", () => {
    const link = readBrowserSessionLink();
    if (link !== null) void session.signIn(link);
  });
  void session.signIn(readBrowserSessionLink());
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
    host.toggleProjectChannel();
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
  window.addEventListener("storage", (event) => {
    host.storageChanged?.(event.key);
  });
}

// readBrowserSessionLink clears the fragment after reading the one-use link.
function readBrowserSessionLink(): string | null {
  const link = browserLink();
  if (window.location.hash !== "") {
    window.history.replaceState(null, "", window.location.pathname + window.location.search);
  }
  return link;
}
