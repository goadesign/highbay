// The same recovery action stays within reach in the workspace and its dialogs.
import React, { createContext, useContext } from "react";
import { Button, RECONNECTING_NOTICE, type ActionAvailability } from "./primitives";

// WorkspaceReloadContext carries the reload action only while this page
// has confirmed that the server serves another build.
export const WorkspaceReloadContext = createContext<{
  message: string;
  run: () => void;
} | undefined>(undefined);

// A different build disables writes while the connection state keeps its
// existing behavior, including focus and status during a reconnect.
export function workspaceWriteAvailability(availability: ActionAvailability, requiresReload: boolean): ActionAvailability {
  return requiresReload && availability === "available" ? "unavailable" : availability;
}

// WorkspaceWriteButton applies the page's reload rule to a button that
// sends a change. Nearby controls can still open saved evidence.
export function WorkspaceWriteButton({ availability = "available", ...button }: React.ComponentProps<typeof Button>) {
  const reload = useContext(WorkspaceReloadContext);
  return <Button {...button} availability={workspaceWriteAvailability(availability, reload !== undefined)} />;
}

// WorkspaceRecoveryContent presents the current connection and reload action
// in the existing workspace or dialog status region.
export function WorkspaceRecoveryContent({ reconnecting, reload, noticeID, reloadID }: {
  reconnecting: boolean;
  reload: React.ContextType<typeof WorkspaceReloadContext>;
  noticeID?: string;
  reloadID?: string;
}) {
  return <>
    {reload !== undefined ? <span id={noticeID}>{reload.message}</span> : reconnecting ? <>
      <strong>{RECONNECTING_NOTICE.heading}</strong>{" "}
      <span>{RECONNECTING_NOTICE.detail}</span>
    </> : null}
    {reload === undefined ? null : (
      <Button id={reloadID} variant="secondary" onClick={reload.run}>Reload</Button>
    )}
  </>;
}
