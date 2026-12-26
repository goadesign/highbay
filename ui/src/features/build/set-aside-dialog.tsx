// The confirmation that sets one request aside, from waiting or from the
// build, states the consequence and stays open until the press settles.
import React, { useEffect, useLayoutEffect, useRef, useState } from "react";
import type { WorkspaceActionAvailability } from "../../workspace-route";
import { Button, ModalDialog } from "../../ui";
import { focusLeftPage, setAsideOrigin, setAsideRowFocus, setAsideRowLeft, type SetAsideOrigin } from "./build-row-focus";

// The confirmation retains the exact action and consequence shown when the
// menu opened: id names the agreed request revision, an included request
// names the build target its confirm sets it aside from, and the remaining
// fields decide the consequence the dialog states. confirm sends that exact
// action for one press (SetAsidePress) and resolves once it settles.
export type SetAsideSelection = {
  id: string;
  title: string;
  confirm: (press: SetAsidePress) => Promise<SetAsideOutcome>;
} & (
  { kind: "included"; targetID: string; endsBuild: boolean; hasDependentChanges: boolean } |
  { kind: "waiting"; holdsApproval: boolean; blocksOrder: boolean }
);

// SetAsidePress is one press of the confirmation's Set aside: title names the
// request as the confirmation showed it, and waiting reports whether the
// person still watches that confirmation.
export type SetAsidePress = { title: string; waiting: () => boolean };

// SetAsidePlace is where the person opened a Set aside confirmation, which
// decides when the page still offers its action: a request's row offers it
// only with every request title read; a failed verdict names the request from
// its run; a working copy review the open build waits on offers it while the
// build's verification can be read.
export type SetAsidePlace = "request_row" | "verdict" | "working_copy_review";

// SetAsideOutcome is how a confirmed Set aside settled. set_aside: the
// server's reply, or a read after it, shows the exact request revision set
// aside. not_sent: nothing was sent. refused: the server declared why it did
// nothing; reread says whether the workspace was read again after the reply,
// so the confirmation can compare the request's place now. unconfirmed: the
// reply was lost, or the server failed without saying it did nothing, so the
// request may be set aside even after a later read.
export type SetAsideOutcome =
  | { kind: "set_aside" }
  | { kind: "not_sent" }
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
// A refusal stays here, and Set aside returns only when a read after the
// reply still offers the same action. A lost reply offers only Close and says
// where to check: the press may still land, so nothing here can keep the
// request or send it again; a new confirmation starts from the request's row.
// Once only Close is left, the heading names what happened instead of asking.
export function SetAsideDialog({ selection, rows, availability, home, onClose }: {
  selection: SetAsideSelection | undefined;
  rows: readonly { setAside?: SetAsideSelection }[];
  // home names Work as the page shows it, where set-aside requests are listed.
  home: string;
  availability: WorkspaceActionAvailability;
  onClose: () => void;
}) {
  // attempt is the press on one selection: pending until confirm settles,
  // then its refused or unconfirmed outcome. Another selection has none.
  const [attempt, setAttempt] = useState<{ selection: SetAsideSelection; outcome?: SetAsideOutcome }>();
  // shown is the selection on screen now, which a settling press compares
  // with its own. waitingOn is the press the person still waits on: closing
  // the dialog stops waiting, and the dialog leaving with its page does not.
  const shown = useRef(selection);
  shown.current = selection;
  const waitingOn = useRef<SetAsideSelection | undefined>(undefined);
  const own = attempt !== undefined && attempt.selection === selection ? attempt : undefined;
  const pending = own !== undefined && own.outcome === undefined;
  const problem = own?.outcome?.kind === "refused" || own?.outcome?.kind === "unconfirmed" ? own.outcome : undefined;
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
  // origin is the request row whose action opened this confirmation, if any.
  // Closing returns focus to that action; when a Set aside removed the
  // request from its list, focus goes to the request in its place
  // (setAsideRowFocus). held keeps the origin once the confirmation closed
  // while the request still shows: when a press that settles later, or a
  // later read, then removes the request and the focus with it, focus moves
  // on the same way. A person who moved focus elsewhere or to another page
  // keeps it there.
  const origin = useRef<SetAsideOrigin | undefined>(undefined);
  const held = useRef<SetAsideOrigin | undefined>(undefined);
  useLayoutEffect(() => {
    if (selection !== undefined) {
      origin.current = setAsideOrigin();
      held.current = undefined;
    } else {
      held.current = origin.current !== undefined && !setAsideRowLeft(origin.current) ? origin.current : undefined;
    }
  }, [selection]);
  useLayoutEffect(() => {
    const row = held.current;
    if (row === undefined || !setAsideRowLeft(row)) return;
    held.current = undefined;
    if (focusLeftPage() && window.location.href === row.address) setAsideRowFocus(row)?.focus({ preventScroll: true });
  });
  // Closing ends this confirmation, so reopening the same request starts
  // over; a pending press keeps running and settles where the person is.
  useEffect(() => {
    if (selection === undefined) setAttempt(undefined);
  }, [selection]);
  const close = () => {
    waitingOn.current = undefined;
    onClose();
  };
  const confirm = async () => {
    const pressed = selection;
    if (pressed === undefined) return;
    waitingOn.current = pressed;
    setAttempt({ selection: pressed });
    // The person waits on this press only while its own confirmation is
    // still on screen: closing it, or leaving the page that held it, ends that.
    const outcome = await pressed.confirm({
      title: pressed.title,
      waiting: () => waitingOn.current === pressed && shown.current === pressed,
    });
    if (shown.current !== pressed) return;
    if (outcome.kind === "set_aside") close();
    else setAttempt(outcome.kind === "not_sent" ? undefined : { selection: pressed, outcome });
  };
  // The heading stays one short question or outcome; the request is named
  // once, as the dialog's description, so it is announced with the dialog
  // when focus lands on Close.
  return <ModalDialog id="build-set-aside" open={selection !== undefined}
    title={title} description={selection?.title}
    onClose={close} returnFocusTo={() => setAsideRowFocus(origin.current)}
    footer={closeOnly ? undefined : <div className="build-confirm-actions">
      {keep === undefined ? null : <Button variant="primary" onClick={close}>{keep}</Button>}
      <Button variant="secondary" availability={availability} busy={pending} busyLabel="Setting aside…"
        onClick={() => void confirm()}>Set aside</Button>
    </div>}>
    {selection === undefined ? null : <>
      {notice === undefined ? null : <p role="alert">{notice}</p>}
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
