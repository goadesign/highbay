// The page's one Set aside owner: the open confirmation and the place that
// offered it, the press that confirmation sends, and the notice that tells the
// person how a press settled once they stopped watching its confirmation.
import { changeRevisionKey, type WorkspaceAddress } from "./domain/journey";
import type {
  SetAsideOutcome, SetAsidePlace, SetAsidePress, SetAsideSelection,
} from "./features/build/set-aside-dialog";
import type { SetAsideNotice } from "./features/build/set-aside-notice";
import type { BrowserSession, Operations, WorkspaceOverview } from "./types";
import { settleSetAside } from "./workspace-build-agreements";
import type { BuildOperation, WorkspaceRequest } from "./workspace-route";

// SetAsideHost is what the controller reads from and asks of the page.
interface SetAsideHost {
  request: WorkspaceRequest;
  // refresh reads the workspace again and reports whether that read succeeded.
  refresh: () => Promise<boolean>;
  render: () => void;
  navigate: (address: WorkspaceAddress) => void;
  visit: () => number;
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
// action, so each opening is a different object to the dialog, and the place
// that offered it.
interface SetAsideOpening {
  selection: SetAsideSelection;
  place: SetAsidePlace;
}

// SentSetAsideNotice is a notice with the session whose press produced it.
type SentSetAsideNotice = SetAsideNotice & { session: BrowserSession | null };

// SetAsideState is what the page renders from: the open confirmation, if
// any, and the notice of the last press that settled unwatched.
interface SetAsideState {
  opening: SetAsideOpening | undefined;
  notice: SentSetAsideNotice | undefined;
}

// createSetAsideController owns Set aside for one page. A notice stays across
// addresses until the person dismisses it, presses Set aside on the same
// request again, or a later press reports in its place, so a press that
// settles after the person moved on still reports; it shows only to the
// session that sent it.
export function createSetAsideController(host: SetAsideHost) {
  const state: SetAsideState = { opening: undefined, notice: undefined };

  // open shows the confirmation for one action, from the place that offered it.
  function open(selection: SetAsideSelection, place: SetAsidePlace) {
    state.opening = { selection: { ...selection }, place };
    host.render();
  }

  // close removes the confirmation; a pending press keeps running.
  function close() {
    state.opening = undefined;
    host.render();
  }

  function dismissNotice() {
    state.notice = undefined;
    host.render();
  }

  // send sends one confirmed Set aside and settles it (settleSetAside). When
  // the person still watches the confirmation, it shows a refusal or a lost
  // reply itself, and a build the press ended moves the page to Work for the
  // visit that sent it. Otherwise the notice reports the outcome.
  async function send(
    payload: Operations["set_aside_change"]["request"], press: SetAsidePress,
  ): Promise<SetAsideOutcome> {
    if (!host.claimBuildOperation({ operation: "set_aside_change", payload })) return { kind: "not_sent" };
    const id = changeRevisionKey(payload.agreement);
    if (state.notice?.id === id) state.notice = undefined;
    const startedAt = host.visit();
    const owner = host.session();
    const hadBuild = host.workspace()?.open_build !== undefined;
    host.render();
    const reply = await host.request("set_aside_change", payload);
    const reread = (reply.ok || reply.kind !== "session") && await host.refresh();
    const current = owner === host.session() && host.isSessionActive();
    const read = current && reread ? host.workspace() ?? undefined : undefined;
    const outcome = settleSetAside(payload, reply, read);
    if (current) {
      const ended = outcome.kind === "set_aside" && hadBuild && read !== undefined && read.open_build === undefined;
      const watched = press.waiting();
      if (ended && watched && host.visit() === startedAt) host.navigate({ kind: "project" });
      if (ended || !watched) {
        const from = payload.from.kind === "waiting" ? "waiting" : "build";
        const notice: SetAsideNotice = { id, title: press.title, from,
          ...(outcome.kind === "set_aside" ? { kind: "set_aside", build: from === "waiting" ? undefined : ended ? "ended" : "continues" }
            : outcome.kind === "refused" ? { kind: "refused", message: outcome.message } : { kind: "unconfirmed" }) };
        state.notice = { ...notice, session: owner };
      }
    }
    host.releaseBuildOperation();
    host.render();
    return current ? outcome : { kind: "unconfirmed" };
  }

  // shownNotice is the notice for the page's current session and read. A lost
  // reply that this read shows set aside reads as set aside.
  function shownNotice(workspace: WorkspaceOverview): SetAsideNotice | undefined {
    const notice = state.notice;
    if (notice === undefined || notice.session !== host.session()) return undefined;
    const { session: _session, ...shown } = notice;
    if (shown.kind !== "unconfirmed" ||
      !workspace.set_aside_agreements.some((agreement) => changeRevisionKey(agreement) === shown.id)) return shown;
    return { id: shown.id, title: shown.title, from: shown.from, kind: "set_aside", build: undefined };
  }

  return { state, open, close, dismissNotice, send, shownNotice };
}
