// running-check-status.tsx shows what Highbay observed of a running
// repository check: one linear activity cue, truthful counts and latest
// finished package from the same observation, and concise stale or reconnect
// framing without wall-clock timestamps. Only these components subscribe to
// server contact state, so heartbeats never re-render the rest of the page.
import React, { useCallback, useContext, useLayoutEffect, useRef } from "react";
import { adoptionReadinessBadge, type RepositoryCheck } from "../../domain/adoption";
import {
  packageResultLabel, runningCheckBadge, runningCheckReport, selectRunningCheckObservation, staleCheckWait,
} from "../../domain/check-progress";
import type { RepositoryCheckObservation, WorkspaceActivity, WorkspaceAdoption } from "../../types";
import { Badge, WorkspaceReloadContext } from "../../ui";
import { useCheckContactState } from "../../server-contact";

// RepositoryReadinessBadge shows the readiness of the current checkout.
// During a dependency check the card with the notice and Stop owns the
// badge. A saved request already shows when the checkout is ready.
export function RepositoryReadinessBadge({ adoption, activity, requestSaved, showsDependencyCheck }: {
  adoption: WorkspaceAdoption;
  activity?: readonly WorkspaceActivity[];
  requestSaved: boolean;
  showsDependencyCheck: boolean;
}) {
  const badge = adoptionReadinessBadge(adoption);
  const running = selectRunningCheckObservation(adoption.dependency_check?.op_id, activity, adoption.running_check);
  if (running !== undefined) {
    return showsDependencyCheck ? <RunningCheckBadge running={running} label={badge.label} /> : null;
  }
  return requestSaved && badge.label === "Ready" ? null : <Badge variant={badge.variant}>{badge.label}</Badge>;
}

// RunningCheckBadge labels the check by the page's contact with Highbay.
// When the page hears from the server, the badge reflects what that server
// observed, including an earlier check or a result it still needs to save.
export function RunningCheckBadge({ running, label = "Running" }: {
  running: RepositoryCheckObservation;
  label?: string;
}) {
  const reload = useContext(WorkspaceReloadContext);
  const contact = useCheckContactState(running.op_id);
  const badge = runningCheckBadge(running, contact, label);
  return <Badge variant={badge.variant}>{reload !== undefined && contact === "reconnecting" ? "Last known" : badge.label}</Badge>;
}

// RunningCheckNotice says what Highbay observed of the running check, kept
// while confirmation is delayed or contact is lost. outdated provides the
// wording for a settled check or an earlier commit, whose progress renders on
// a separate line below it. A card renders its notice here in every state so
// the notice keeps its focus when a restarted check begins; when moving the
// card across slots unmounts the stopped notice and leaves focus on
// document.body, focusCheck/runningOpID/takeRestartedNoticeFocus hand focus
// synchronously to the newly mounted running notice before paint.
// purpose says what the current check is for, apart from the status region so
// progress updates never repeat it. holds follows while Stop can be used;
// while reconnecting Stop can't be, and the paragraph stays hidden so the
// description runningCheckStopDescription(id) gives Stop still finds it.
// live makes the notice a status region.
export function RunningCheckNotice({
  running, id, outdated, purpose, holds, label, live = false, noticeRef,
  focusCheck, runningOpID, takeRestartedNoticeFocus,
}: {
  running?: RepositoryCheckObservation;
  id: string;
  outdated?: React.ReactNode;
  purpose?: string;
  holds?: string;
  label?: string;
  live?: boolean;
  noticeRef?: React.Ref<HTMLParagraphElement>;
  focusCheck?: RepositoryCheck["check"];
  runningOpID?: string;
  takeRestartedNoticeFocus?: (check: RepositoryCheck["check"], runningOpID: string) => boolean;
}) {
  const localRef = useRef<HTMLParagraphElement | null>(null);
  const setNoticeRef = useCallback((node: HTMLParagraphElement | null) => {
    localRef.current = node;
    if (typeof noticeRef === "function") noticeRef(node);
    else if (noticeRef !== undefined && noticeRef !== null) noticeRef.current = node;
  }, [noticeRef]);
  useLayoutEffect(() => {
    if (focusCheck === undefined || runningOpID === undefined || takeRestartedNoticeFocus === undefined) return;
    if (takeRestartedNoticeFocus(focusCheck, runningOpID) && document.activeElement === document.body) {
      localRef.current?.focus({ preventScroll: true });
    }
  }, [focusCheck, runningOpID, takeRestartedNoticeFocus]);
  const contactState = useCheckContactState(running?.op_id);
  const reload = useContext(WorkspaceReloadContext);
  const reconnecting = contactState === "reconnecting";
  const stale = contactState === "stale";
  const report = running === undefined ? undefined : runningCheckReport(running, reconnecting);
  // The page's Reload action already explains what to do when this build
  // cannot read the server. Only an ordinary reconnect can restore Stop.
  const wait = stale ? staleCheckWait
    : reconnecting && reload === undefined && holds !== undefined ? "Stop is available after reconnecting." : undefined;
  const status = outdated ?? [label, report?.sentence, wait].filter(Boolean).join(" ");
  const showTrack = running !== undefined && outdated === undefined &&
    (running.progress.type === "preparing" || running.progress.type === "testing");
  const observation = outdated === undefined ? "" : [report?.sentence, wait].filter(Boolean).join(" ");
  return (
    <>
      <div className="running-check-progress">
        {showTrack ? (
          <div className="running-check-track" data-state={stale || reconnecting ? "paused" : "live"} aria-hidden="true">
            <span className="running-check-bar" />
          </div>
        ) : null}
        <p ref={setNoticeRef} id={id} className="adoption-baseline-copy" role={live ? "status" : undefined} tabIndex={-1}>{status}</p>
      </div>
      {purpose === undefined || outdated !== undefined ? null : <p className="adoption-baseline-copy">{purpose}</p>}
      {observation === "" ? null : <p className="adoption-baseline-copy">{observation}</p>}
      {holds === undefined ? null : (
        <p id={holdsID(id)} className="adoption-baseline-copy" hidden={reconnecting}>{holds}</p>
      )}
    </>
  );
}

// RunningCheckLastFinished renders the latest completed Go package and its
// outcome below a check card's action row so changing package path lengths
// never shift Stop or Discard under the pointer. Slash breakpoints (<wbr />)
// wrap long import paths at path boundaries first while keeping exact text
// copyable without invisible characters.
export function RunningCheckLastFinished({ running }: { running?: RepositoryCheckObservation }) {
  const contactState = useCheckContactState(running?.op_id);
  const reconnecting = contactState === "reconnecting";
  const stale = contactState === "stale";
  const lastCompleted = running === undefined ? undefined : runningCheckReport(running, reconnecting).lastCompleted;
  if (lastCompleted === undefined) return null;
  const segments = lastCompleted.package.split("/");
  return (
    <p className="running-check-last" data-stale={stale || reconnecting || undefined}>
      <span className="running-check-last-label">
        {reconnecting ? "Last finished when last heard:" : "Last finished:"}
      </span>{" "}
      <code className="running-check-last-package">
        {segments.map((segment, index) => (
          <React.Fragment key={index}>
            {index > 0 ? <>/<wbr /></> : null}
            {segment}
          </React.Fragment>
        ))}
      </code>{" "}
      <span className="running-check-last-result" data-result={lastCompleted.result}>
        {packageResultLabel(lastCompleted.result)}
      </span>
    </p>
  );
}

// runningCheckStopDescription lists what describes the Stop of the check
// whose notice has id and is given holds: the notice, then what stopping the
// check holds.
export function runningCheckStopDescription(id: string): string {
  return `${id} ${holdsID(id)}`;
}

// holdsID names the paragraph of the notice id that says what stopping the
// check holds.
function holdsID(id: string): string {
  return `${id}-holds`;
}
