// The views document starts one browser session before it opens the workspace.
import React from "react";
import { createRoot, type Root } from "react-dom/client";
import { enableBundledFont } from "@goadesign/model-viewer-font";
import { SignedOutView } from "./features/project/session-view";
import { startBrowserSession } from "./workspace-page-events";
import { createSessionController, type SessionController, type SessionControllerHost } from "./workspace-session-controller";

// WorkspacePageElements names the document elements shared with the mounted workspace.
export interface WorkspacePageElements {
  root: HTMLElement;
  view: HTMLElement;
  status: HTMLElement;
  notices: HTMLElement;
  viewRoot: Root;
}

// bootstrapViewsPage reads the document's build and starts the browser session.
export function bootstrapViewsPage(
  openWorkspace: (session: SessionController, draftScope: string, page: WorkspacePageElements) => SessionControllerHost,
) {
  const rootElement = document.getElementById("highbay-workspace-root");
  const viewElement = document.getElementById("highbay-workspace-view");
  const statusElement = document.getElementById("highbay-workspace-status");
  const noticesElement = document.getElementById("highbay-workspace-notices");
  if (rootElement === null || viewElement === null || statusElement === null || noticesElement === null) return;
  const root = rootElement, view = viewElement, status = statusElement, notices = noticesElement;
  // Diagrams use the font of downloaded SVG files, so their text wraps the same
  // way in both. The font must be on before the first diagram opens.
  enableBundledFont();
  const viewRoot = createRoot(viewElement);
  const build = document.querySelector<HTMLMetaElement>('meta[name="highbay-ui-build"]');
  if (!build?.content || build.dataset.readPosts === undefined) {
    viewRoot.render(<p className="workspace-status">Reload this page to open Highbay.</p>);
    return;
  }
  const sessionCtrl: SessionController = createSessionController(
    { digest: build.content, readPosts: new Set(build.dataset.readPosts.split(" ")) },
    () => {
      root.dataset.session = "signed-out";
      view.dataset.stage = "signed-out";
      viewRoot.render(<SignedOutView {...sessionCtrl.state.signedOut} />);
    },
    (draftScope) => openWorkspace(sessionCtrl, draftScope, { root, view, status, notices, viewRoot }),
  );

  viewRoot.render(<p className="workspace-status">Opening Highbay…</p>);
  startBrowserSession(sessionCtrl);
}
