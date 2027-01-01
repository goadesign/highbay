// The confirmation that sets one request aside, from waiting or from the
// build, states the consequence and stays open until the press settles.
import React, { useLayoutEffect, useRef } from "react";
import type { WorkspaceActionAvailability } from "../../workspace-route";
import { Alert, Button, ModalDialog, WorkspaceWriteButton } from "../../ui";
import {
  currentSetAsideOrigin, focusLeftPage, setAsideOrigin, setAsideRowFocus, setAsideRowLeft, type SetAsideOrigin,
} from "./build-row-focus";

// The confirmation retains the exact action and consequence shown when the
// menu opened: id names the agreed request revision, an included request
// names the build target its confirm sets it aside from, and the remaining
// fields decide the consequence the dialog states. confirm sends that exact
// action for one press (SetAsidePress); the page's Set aside controller
// records how it stands, and resolves once it settles.
export type SetAsideSelection = {
  id: string;
  title: string;
  confirm: (press: SetAsidePress) => Promise<void>;
} & (
  { kind: "included"; targetID: string; endsBuild: boolean; hasDependentChanges: boolean } |
  { kind: "waiting"; holdsApproval: boolean; blocksOrder: boolean }
);

// SetAsidePress is one press of the confirmation's Set aside: title names the
// request as the confirmation showed it.
export type SetAsidePress = { title: string };

// SetAsidePlace is where the person opened a Set aside confirmation, which
// decides when the page still offers its action: a request's row offers it
// only with every request title read; a failed verdict names the request from
// its run; the review of a working copy update (update names it) that the
// open build waits on offers it while that review shows it.
export type SetAsidePlace =
  | { kind: "request_row" }
  | { kind: "verdict" }
  | { kind: "working_copy_review"; update: string };

// SetAsideOutcome is how one press stands. pending: its reply has not come
// back. set_aside: the server's reply, or a later workspace read, shows the
// exact request revision set aside; build is what the server said that press
// did to the build, and is undefined when it changed no build or only a read
// confirmed it. refused: the server declared why it did nothing; reread says
// whether the workspace was read again after the reply, so the confirmation
// can compare the request's place now. unconfirmed: the reply was lost, or
// the server failed without saying it did nothing, so the request may be set
// aside even after a later read.
export type SetAsideOutcome =
  | { kind: "pending" }
  | { kind: "set_aside"; build: "ended" | "stays_open" | undefined }
  | { kind: "refused"; message: string; reread: boolean }
  | { kind: "unconfirmed" };

// SetAsideDialog explains whether the build continues and invokes the exact
// action shown. The page has one, for every place that offers Set aside.
// rows are the Set aside actions the place it was opened from offers on the
// latest workspace read; when none still offers the selection's action and
// consequence, the dialog says that option is no longer available and offers
// only Close.
// After the press it stays open until the action settles, so no click meant
// for the page lands there meanwhile: Set aside keeps focus and reads busy,
// and Close, Escape or a press outside only stop waiting, they cancel nothing.
// A refusal stays here as a warning, and Set aside returns only when a read
// after the reply still offers the same action. A lost reply offers only
// Close and warns where to check: the press may still land, so nothing here
// can keep the request or send it again; a new confirmation starts from the
// request's row.
// Once only Close is left, the heading names what happened instead of asking.
// The page's Set aside controller owns the press: it closes this confirmation
// when the press, or a later read, shows the request set aside.
export function SetAsideDialog({ selection, outcome, rows, availability, home, onClose }: {
  selection: SetAsideSelection | undefined;
  // outcome is how the latest press of this confirmation stands, if it was
  // pressed; reopening the request starts a confirmation with none.
  outcome: SetAsideOutcome | undefined;
  rows: readonly { setAside?: SetAsideSelection }[];
  // home names Work as the page shows it, where set-aside requests are listed.
  home: string;
  availability: WorkspaceActionAvailability;
  onClose: () => void;
}) {
  const pending = outcome?.kind === "pending";
  const problem = outcome?.kind === "refused" || outcome?.kind === "unconfirmed" ? outcome : undefined;
  const offered = selection !== undefined && rows.some(({ setAside }) => setAside !== undefined && sameSetAside(setAside, selection));
  // While pending, the dialog keeps what the person confirmed. A lost reply
  // ends this confirmation. After a refusal, Set aside returns only when the
  // page was read again and still offers the same action.
  const unconfirmed = problem?.kind === "unconfirmed";
  const closeOnly = selection !== undefined && !pending &&
    (unconfirmed || !offered || (problem?.kind === "refused" && !problem.reread));
  // While pending or once only Close is left, the dialog's own Close is the
  // one way out, so the footer adds no second one.
  const keep = pending || closeOnly ? undefined
    : selection?.kind === "waiting" ? "Keep waiting" : selection?.endsBuild ? "Cancel" : "Keep in build";
  const notice = problem === undefined ? undefined : problem.kind === "refused" ? problem.message
    : `The change may still go through. Before trying again, check in ${home} whether this request is ` +
      `${selection?.kind === "waiting" ? "under Waiting requests" : "in the build"} or under Set aside.`;
  const title = !closeOnly ? "Set this request aside?" : unconfirmed ? "No confirmation received"
    : problem?.kind === "refused" ? "Request not set aside" : "This option is no longer available";
  // When an outcome removes the focused Set aside, the dialog's Close takes
  // its focus.
  useLayoutEffect(() => {
    if (closeOnly && focusLeftPage()) document.getElementById("build-set-aside-close")?.focus();
  }, [closeOnly]);
  // origin is the request row whose action opened this confirmation, if any,
  // with its list's requests in their current order while it still shows.
  // Closing returns focus to that action when it is enabled; while that action
  // is disabled (pending write) or replaced, setAsideRowFocus keeps focus on
  // the request's own link. When a Set aside removes the request from its
  // list, focus goes to the next request that still shows. held keeps the
  // origin once the confirmation closed while the request still shows: when a
  // press that settles later, or a later read, removes the focused row and
  // focus drops with it, focus moves on the same way. A person who moved focus
  // elsewhere or to another page keeps it there.
  const origin = useRef<SetAsideOrigin | undefined>(undefined);
  const fromPane = useRef(false);
  const held = useRef<SetAsideOrigin | undefined>(undefined);
  useLayoutEffect(() => {
    if (selection !== undefined) {
      origin.current = setAsideOrigin();
      fromPane.current = (document.activeElement?.closest("[data-detail-pane]") ?? null) !== null;
      held.current = undefined;
    } else {
      held.current = origin.current !== undefined && !setAsideRowLeft(origin.current) ? origin.current : undefined;
    }
  }, [selection]);
  useLayoutEffect(() => {
    if (origin.current !== undefined) origin.current = currentSetAsideOrigin(origin.current);
    const row = held.current;
    if (row === undefined) return;
    if (!setAsideRowLeft(row)) {
      held.current = origin.current;
      return;
    }
    held.current = undefined;
    if (focusLeftPage() && window.location.href === row.address) {
      setAsideRowFocus(row, fromPane.current)?.focus({ preventScroll: true });
    }
  });
  const confirm = () => {
    if (selection !== undefined) void selection.confirm({ title: selection.title });
  };
  // The heading stays one short question or outcome; the request is named
  // once, as the dialog's description, so it is announced with the dialog
  // when focus lands on Close.
  return <ModalDialog id="build-set-aside" open={selection !== undefined}
    title={title} description={selection?.title} availability={closeOnly ? undefined : availability}
    onClose={onClose} returnFocusTo={() => setAsideRowFocus(origin.current, fromPane.current)}
    footer={closeOnly ? undefined : <div className="build-confirm-actions">
      {keep === undefined ? null : <Button variant="primary" onClick={onClose}>{keep}</Button>}
      <WorkspaceWriteButton variant="secondary" availability={availability} busy={pending} busyLabel="Setting aside…"
        onClick={confirm}>Set aside</WorkspaceWriteButton>
    </div>}>
    {selection === undefined ? null : <>
      {notice === undefined ? null : <Alert variant="warning" role="alert"><p>{notice}</p></Alert>}
      {closeOnly ? (unconfirmed ? null : <p>{problem?.kind === "refused" && !offered
        ? "This option is no longer available. Close this dialog and review the request again."
        : "Close this dialog and review the request again."}</p>)
        : selection.kind === "waiting" ? <>
        <p>You can resume this request under Set aside in {home}.</p>
        {selection.holdsApproval ? <p>If you merge this build, it will leave out this fix.</p> : null}
      </> : selection.endsBuild ? <p>
        This ends the build. Existing project files and Git commits stay in place.
        {selection.hasDependentChanges ? " You’ll review the requests that depend on it before building them again." : null}
      </p>
        : <p>The Builders will remove this from the code already written, and any dependent requests will return for agreement. Highbay will check every service, then verify the build again.</p>}
    </>}
  </ModalDialog>;
}

// sameSetAside reports whether a row's current Set aside action is the one a
// confirmation was opened for: the same request revision, from the same
// place, with the same stated consequence.
function sameSetAside(current: SetAsideSelection, selection: SetAsideSelection): boolean {
  if (current.id !== selection.id) return false;
  if (current.kind === "included" && selection.kind === "included") {
    return current.targetID === selection.targetID && current.endsBuild === selection.endsBuild &&
      current.hasDependentChanges === selection.hasDependentChanges;
  }
  if (current.kind === "waiting" && selection.kind === "waiting") {
    return current.holdsApproval === selection.holdsApproval && current.blocksOrder === selection.blocksOrder;
  }
  return false;
}
