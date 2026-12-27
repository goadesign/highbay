// The page's one Set aside owner: the open confirmation and the place that
// offered it, a record of each press that confirmation sends, and the notices
// that tell the person how a press settled once they stopped watching its
// confirmation. The confirmation and a notice show the same record, so they
// never disagree about one press.
import { changeRevisionKey, type WorkspaceAddress } from "./domain/journey";
import type {
  SetAsideOutcome, SetAsidePlace, SetAsidePress, SetAsideSelection,
} from "./features/build/set-aside-dialog";
import type { SetAsideNotice, SetAsideSource } from "./features/build/set-aside-notice";
import type { BrowserSession, Operations, WorkspaceOverview } from "./types";
import { requestPlace, settleSetAside, type RequestPlace } from "./workspace-build-agreements";
import type { BuildOperation, WorkspaceRequest } from "./workspace-route";

// SetAsideHost is what the controller reads from and asks of the page.
interface SetAsideHost {
  request: WorkspaceRequest;
  // refresh reads the workspace again and reports whether that read succeeded.
  refresh: () => Promise<boolean>;
  render: () => void;
  navigate: (address: WorkspaceAddress) => void;
  // session is the page's signed-in session; a new sign-in is a new object.
  session: () => BrowserSession | null;
  isSessionActive: () => boolean;
  workspace: () => WorkspaceOverview | null;
  // claimBuildOperation makes the press the page's one pending Build
  // operation; it returns false, and nothing is sent, while another is
  // pending or the page cannot act. releaseBuildOperation ends it.
  claimBuildOperation: (action: BuildOperation) => boolean;
  releaseBuildOperation: () => void;
}

// SetAsideOpening is the open confirmation: its own copy of the chosen
// action, so each opening is a different object, and the place that offered
// it. withdrawn records that its place stopped offering it while it was open,
// as a working copy review does when it reads its update again or closes.
// The page closes it whenever the address changes.
interface SetAsideOpening {
  selection: SetAsideSelection;
  place: SetAsidePlace;
  withdrawn: boolean;
}

// SetAsideAttempt records one press: the confirmation that sent it, the
// request revision it named (id, as changeRevisionKey forms it) and its title
// as the person confirmed it, the list of Work it left, the session that sent
// it, and how it stands. Its outcome changes from pending to what its reply
// proves, and then at most once more: from unconfirmed to set aside, when a
// read for the same session lists the exact revision as set aside. A later
// Resume changes what the page lists, never this record. replied says the
// reply arrived; from then on, place is where the latest read for the same
// session lists the revision (requestPlace), and "unread" until such a read
// succeeds. Every read the page applies after the reply started after it,
// because a new read stops the page's older one.
interface SetAsideAttempt {
  opening: SetAsideOpening;
  id: string;
  title: string;
  from: SetAsideSource;
  session: BrowserSession | null;
  outcome: SetAsideOutcome;
  replied: boolean;
  place: RequestPlace | "unread" | undefined;
}

// SetAsideState is what the page renders from: the open confirmation, the
// latest press, and the presses that report in notices, in the order they
// came to report there.
interface SetAsideState {
  opening: SetAsideOpening | undefined;
  attempt: SetAsideAttempt | undefined;
  notices: SetAsideAttempt[];
}

// createSetAsideController owns Set aside for one page. A press reports in a
// notice when it settles after the person closed or left its confirmation,
// when it ended the build, when the read after its reply does not list the
// request it set aside, or when a later read confirms it while its
// confirmation is still open. A notice stays across addresses until the person
// dismisses it or presses Set aside on the same request again, so a press
// that settles later still reports, and a press on another request leaves it
// in place. Notices show only to the session that sent their press.
export function createSetAsideController(host: SetAsideHost) {
  const state: SetAsideState = { opening: undefined, attempt: undefined, notices: [] };

  // open shows the confirmation for one action, from the place that offered it.
  function open(selection: SetAsideSelection, place: SetAsidePlace) {
    state.opening = { selection: { ...selection }, place, withdrawn: false };
    host.render();
  }

  // close removes the confirmation; a pending press keeps running.
  function close() {
    state.opening = undefined;
    host.render();
  }

  // withdraw ends the offer of an open confirmation that the review of the
  // working copy update named update opened, which then offers only Close.
  function withdraw(update: string) {
    const opening = state.opening;
    if (opening === undefined || opening.withdrawn || opening.place.kind !== "working_copy_review" ||
      opening.place.update !== update) return;
    opening.withdrawn = true;
    host.render();
  }

  // dismissNotice removes the notice of the request revision id.
  function dismissNotice(id: string) {
    state.notices = state.notices.filter((notice) => notice.id !== id);
    host.render();
  }

  // send sends the open confirmation's Set aside and records how it stands
  // (SetAsideAttempt). Its own reply decides the outcome (settleSetAside);
  // the page's read after the reply can only confirm a press that stayed
  // unconfirmed. When the person still watches the confirmation, a request
  // set aside closes it, and a press the server says ended the build moves
  // the page to Work; a refusal or a lost reply stays in the confirmation.
  // Otherwise a notice reports the outcome (report).
  async function send(payload: Operations["set_aside_change"]["request"], press: SetAsidePress): Promise<void> {
    const opening = state.opening;
    if (opening === undefined || !host.claimBuildOperation({ operation: "set_aside_change", payload })) return;
    const id = changeRevisionKey(payload.agreement);
    // A waiting request leaves Waiting requests or Preparing the next build,
    // whichever the read the person pressed on listed it in.
    const shown = host.workspace();
    const from: SetAsideSource = payload.from.kind !== "waiting" ? "build"
      : shown !== null && requestPlace(shown, id) === "preparing" ? "preparing" : "waiting";
    const attempt: SetAsideAttempt = {
      opening, id, title: press.title, from, session: host.session(), outcome: { kind: "pending" },
      replied: false, place: "unread",
    };
    state.attempt = attempt;
    state.notices = state.notices.filter((notice) => notice.id !== attempt.id);
    host.render();
    const reply = await host.request("set_aside_change", payload);
    attempt.replied = true;
    const reread = (reply.ok || reply.kind !== "session") && await host.refresh();
    // A press whose session ended or changed meanwhile reports nothing here:
    // it stays unconfirmed until a read for its own session confirms it.
    const current = attempt.session === host.session() && host.isSessionActive();
    const outcome: SetAsideOutcome = current ? settleSetAside(reply, reread) : { kind: "unconfirmed" };
    const listed = current && attempt.place === "set_aside";
    attempt.outcome = outcome.kind === "unconfirmed" && listed ? { kind: "set_aside", build: undefined } : outcome;
    if (current) report(attempt, listed);
    host.releaseBuildOperation();
    host.render();
  }

  // observe takes each workspace read the page applies. It records where the
  // read lists the request revision of each press whose reply arrived, for the
  // session that sent it. A press whose reply was lost, or failed without a
  // declared refusal, is set aside once such a read lists its exact request
  // revision as set aside. A confirmation still open for that press then
  // closes, and a notice says the request was set aside; the page stays where
  // the person is.
  function observe(workspace: WorkspaceOverview) {
    const attempts = new Set(state.attempt === undefined ? state.notices : [state.attempt, ...state.notices]);
    for (const attempt of attempts) {
      if (!attempt.replied || attempt.session !== host.session()) continue;
      attempt.place = requestPlace(workspace, attempt.id);
      if (attempt.outcome.kind !== "unconfirmed" || attempt.place !== "set_aside") continue;
      attempt.outcome = { kind: "set_aside", build: undefined };
      if (state.opening === attempt.opening) {
        state.opening = undefined;
        state.notices.push(attempt);
      }
    }
  }

  // outcome is how the latest press of the open confirmation stands, if it
  // was pressed. A press another session sent shows as unconfirmed once its
  // reply is in: this session cannot tell what it did.
  function outcome(): SetAsideOutcome | undefined {
    const attempt = state.attempt;
    if (attempt === undefined || attempt.opening !== state.opening) return undefined;
    return attempt.outcome.kind === "pending" || attempt.session === host.session()
      ? attempt.outcome : { kind: "unconfirmed" };
  }

  // shownNotices are the notices of the page's current session.
  function shownNotices(): SetAsideNotice[] {
    return state.notices.flatMap(({ id, title, from, session, outcome, place }): SetAsideNotice[] => {
      if (session !== host.session() || outcome.kind === "pending") return [];
      return [{
        id, title, from, place, ...(outcome.kind === "refused" ? { kind: "refused", message: outcome.message } : outcome),
      }];
    });
  }

  // report shows a press that just settled where the person is: in its own
  // confirmation while they still watch it, otherwise in a notice. A request
  // set aside closes the confirmation, and a notice says so as well when no
  // read since the reply listed it as set aside (listed is false), because
  // that read failed or the request already left Set aside again. A
  // press that ended the build also moves a watching person to Work, which
  // shows that notice.
  function report(attempt: SetAsideAttempt, listed: boolean) {
    const watched = state.opening === attempt.opening;
    const settled = attempt.outcome;
    const ended = settled.kind === "set_aside" && settled.build === "ended";
    if (watched && settled.kind === "set_aside") state.opening = undefined;
    if (watched && ended) host.navigate({ kind: "project" });
    if (!watched || ended || settled.kind === "set_aside" && !listed) state.notices.push(attempt);
  }

  return { state, open, close, withdraw, dismissNotice, send, observe, outcome, shownNotices };
}
