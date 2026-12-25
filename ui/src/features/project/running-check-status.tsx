// running-check-status.tsx shows what Highbay observed of the running
// repository check beside the time Highbay last answered the page, so a quiet
// check reads as quiet, a late answer as late, and a lost connection as lost.
// Only these parts subscribe to the contact, so its updates render nothing
// else.
import React from "react";
import { adoptionReadinessBadge, runningCheckFor, unsavedResultLabel } from "../../domain/adoption";
import { runningCheckReport } from "../../domain/check-progress";
import type { RunningRepositoryCheck, WorkspaceAdoption } from "../../types";
import { Badge } from "../../ui";
import { contactTime, useServerContact, type ServerContact } from "../../server-contact";

// RepositoryReadinessBadge shows the readiness of the current checkout.
// During a dependency check the card with the notice and Stop owns the
// badge. A saved request already shows when the checkout is ready.
export function RepositoryReadinessBadge({ adoption, requestSaved, showsDependencyCheck }: {
  adoption: WorkspaceAdoption;
  requestSaved: boolean;
  showsDependencyCheck: boolean;
}) {
  const badge = adoptionReadinessBadge(adoption);
  const running = runningCheckFor(adoption, adoption.dependency_check?.op_id);
  if (running !== undefined) {
    return showsDependencyCheck ? <RunningCheckBadge running={running} label={badge.label} /> : null;
  }
  return requestSaved && badge.label === "Ready" ? null : <Badge variant={badge.variant}>{badge.label}</Badge>;
}

// RunningCheckBadge labels the check by the page's contact with Highbay.
// When the page hears from the server, the badge reflects what that server
// observed, including an earlier check or a result it still needs to save.
export function RunningCheckBadge({ running, label = "Running" }: {
  running: RunningRepositoryCheck;
  label?: string;
}) {
  switch (checkContact(useServerContact(), running)?.state) {
    case "reconnecting":
      return <Badge variant="warning">Reconnecting</Badge>;
    case "stale":
      return <Badge variant="outline">No recent update</Badge>;
  }
  switch (running.progress.type) {
    case "unsaved":
      return <Badge variant="warning">{unsavedResultLabel}</Badge>;
    case "unobserved":
      return <Badge variant="outline">Started earlier</Badge>;
    default:
      return <Badge variant="accent">{label}</Badge>;
  }
}

// RunningCheckNotice says what Highbay observed of the running check, kept
// while an answer is late or contact is lost, then when Highbay last answered
// the page. outdated provides the wording for a settled check or an earlier
// commit, whose progress moves to the contact line. A card renders its notice
// here in every state, so the notice keeps its focus when a restarted check
// begins. purpose says what the current check is for, apart from the status
// region so progress updates never repeat it. holds follows while Stop can be
// used; while reconnecting Stop can't be, and the paragraph stays hidden so
// the description runningCheckStopDescription(id) gives Stop still finds it.
// live makes the notice a status region.
export function RunningCheckNotice({ running, id, outdated, purpose, holds, label, live = false }: {
  running?: RunningRepositoryCheck;
  id: string;
  outdated?: React.ReactNode;
  purpose?: string;
  holds?: string;
  label?: string;
  live?: boolean;
}) {
  const contact = checkContact(useServerContact(), running);
  const reconnecting = contact?.state === "reconnecting";
  const progress = running === undefined ? undefined : runningCheckReport(running, reconnecting).sentence;
  const wait = reconnecting ? holds === undefined ? "Reconnecting to Highbay." : "Stop is available after reconnecting."
    : contact?.state === "stale" ? "Waiting for an update from Highbay." : undefined;
  const status = outdated ?? [label, progress, wait].filter(Boolean).join(" ");
  // The time is the page's last answer from Highbay that confirmed what it
  // shows, not the check's last report: a quiet check keeps its count.
  const contactLine = contact === undefined ? undefined : `Highbay last answered at ${contactTime(contact.at)}.`;
  const observation = [...(outdated === undefined ? [] : [progress, wait]), contactLine].filter(Boolean).join(" ");
  return (
    <>
      <p id={id} className="adoption-baseline-copy" role={live ? "status" : undefined} tabIndex={-1}>{status}</p>
      {purpose === undefined || outdated !== undefined ? null : <p className="adoption-baseline-copy">{purpose}</p>}
      {observation === "" ? null : <p className="adoption-baseline-copy">{observation}</p>}
      {holds === undefined ? null : (
        <p id={holdsID(id)} className="adoption-baseline-copy" hidden={reconnecting}>{holds}</p>
      )}
    </>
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

// checkContact returns the contact when the page confirmed it while showing
// this check, so a contact from an earlier check never describes this one.
function checkContact(contact: ServerContact | undefined, running: RunningRepositoryCheck | undefined) {
  return running !== undefined && contact?.opIDs.includes(running.op_id) ? contact : undefined;
}
