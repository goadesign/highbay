// The Set aside notice tells the person how a Set aside press settled after
// they stopped watching its confirmation, over whatever they are reading.
import React from "react";
import type { WorkspaceAddress } from "../../domain/journey";
import { Button, WorkspaceLink } from "../../ui";

// SetAsideNotice is how one press settled, named as the person confirmed it.
// id is the request revision the press sent, from says whether it left the
// build or the waiting requests, and build says what the server reported the
// press did to the build: ended it, or kept it open without the request. It
// is undefined when the press changed no build or only a later read
// confirmed it, so the notice states no consequence it cannot prove.
export type SetAsideNotice = { id: string; title: string; from: "build" | "waiting" } & (
  | { kind: "set_aside"; build: "ended" | "stays_open" | undefined }
  | { kind: "refused"; message: string }
  | { kind: "unconfirmed" }
);

// SetAsideNoticeCard shows one notice in the work area's floating notices
// (attention.css). It never takes focus or moves the page under the reader,
// and it stays until Dismiss. home names Work as the page shows it; on Work,
// the card offers no link to it.
export function SetAsideNoticeCard({ notice, home, onHome, onNavigate, onDismiss }: {
  notice: SetAsideNotice;
  home: string;
  onHome: boolean;
  onNavigate: (address: WorkspaceAddress) => void;
  onDismiss: () => void;
}) {
  const request = `“${notice.title}”`;
  const text = notice.kind === "set_aside"
    ? `${request} was set aside.${notice.build === "ended" ? " The build ended."
      : notice.build === "stays_open" ? " The build stays open without it." : ""}`
    : notice.kind === "refused" ? `Couldn’t set ${request} aside. ${notice.message}`
    : `Highbay couldn’t confirm whether ${request} was set aside. Before trying again, check${onHome ? "" : ` in ${home}`}` +
      ` whether it is ${notice.from === "build" ? "in the build" : "under Waiting requests"} or under Set aside.`;
  return (
    <div className="set-aside-notice" role={notice.kind === "set_aside" ? "status" : "alert"}>
      <p>{text}</p>
      <div className="set-aside-notice-actions">
        {onHome ? null : <WorkspaceLink address={{ kind: "project" }} onNavigate={onNavigate}>Open {home}</WorkspaceLink>}
        <Button variant="ghost" onClick={onDismiss}>Dismiss</Button>
      </div>
    </div>
  );
}
