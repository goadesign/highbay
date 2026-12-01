// studio-page.tsx is the views page's Studio: it reads what the Studio shows
// for the selection (load.ts), reads it again whenever the server reports a
// change (the list version) or the user acts, and sends what the user does
// as the requests requests.ts builds. The page owns the session, the list of
// changes and the team, and passes them in; this component owns only the
// Studio's reads.
//
// A request the server refuses rejects with the server's message, which the
// Studio shows where the user acted. A change the server accepted makes the
// page read the list and the team again (onChanged) and this component read
// the selection again.

import React, { useCallback, useEffect, useRef, useState } from "react";
import type {
  ChangeCardResult,
  ChangeList,
  OperationName,
  Operations,
  RoleAgentChoice,
  SendTeamMessageRequest,
  TeamMessage,
  TeamRoleState,
  TeamSnapshot,
  VerificationReviewResult,
} from "../types";
import { StudioFrame, type StudioFrameProps } from "../studio/studio-frame";
import type { PrimaryAction, StudioSubject } from "../studio/studio-model";
import { loadSubject } from "./load";
import {
  type StudioSelection,
  type WorkerChoices,
  adoptRequest,
  agreeRequest,
  answerRequest,
  approveRequest,
  architectMessage,
  builderMessage,
  declineRequest,
  dismissRequest,
  gestureMessage,
  layoutRequest,
  mergeRequest,
  newChangeMessage,
  startBuildRequest,
  startMessage,
} from "./requests";
import type { Transport } from "./transport";

// StudioPageProps gives the Studio the page's transport and reads, what to
// show, and the page's parts that live inside the Studio.
export interface StudioPageProps {
  send: Transport;
  projectName: string;
  // selection is what the Studio shows; onSelect shows another subject.
  selection: StudioSelection;
  onSelect: (selection: StudioSelection) => void;
  // changes and team are the page's current reads; version is the list's
  // version, which changes whenever the server reports a change.
  changes: ChangeList | null;
  team: TeamSnapshot;
  version: string | null;
  // guideChoice and workerChoices are the agents the user chose; they go
  // with the requests that may start agents.
  guideChoice?: RoleAgentChoice;
  workerChoices: WorkerChoices;
  // onChanged asks the page to read the list of changes and the team again
  // after the server accepted a change.
  onChanged: () => void;
  // following is false while the page cannot follow the server's changes
  // and waits to reconnect: what the Studio shows may be stale then.
  following: boolean;
  rail?: React.ReactNode;
  menu?: React.ReactNode;
  onOpenTerminal?: (role: TeamRoleState, invoker: HTMLElement) => void;
  // terminalOpen names the role whose terminal the page shows, if any.
  terminalOpen?: string;
  railWidth?: number | null;
  railMaximized?: boolean;
  // onMessageSent tells the page of a message the Studio sent to an agent,
  // and whether it asks the Architect for a new change (a first goal or a
  // new change), so that the page follows the reply and opens the change
  // once it is drafted.
  onMessageSent?: (message: TeamMessage, request: SendTeamMessageRequest, asksForChange: boolean) => void;
  // onShown tells the page which Change Card the Studio shows, null for the
  // design in the repository, each time it is read.
  onShown?: (change: ChangeCardResult | null) => void;
}

// StudioPage renders the Studio for the selection, or says why it cannot.
// While what the Studio shows may be stale it keeps showing it but offers
// none of its actions: while it opens another selection (whose read may
// fail, as the last read of what it shows may have), while the last read
// of the selection failed, and while the page cannot follow the server's
// changes. No action is taken on facts the
// server may no longer hold, such as whether the passed build may still be
// approved. While it reads the selection it shows again, its actions stay:
// each request names what the server checks when it commits (the revision,
// the build's start, the queue as listed now), and landing the change
// waits for the read.
export function StudioPage(props: StudioPageProps) {
  const { send, selection, changes, team, version, onChanged, onSelect, guideChoice, workerChoices } = props;
  // loaded is the last subject read, with the key of the selection it was
  // read for. The Studio keeps showing it while another selection is read,
  // or when a read fails, so that what the user has written and not sent
  // stays on screen. current is true while it is the latest the page read
  // of its selection: a read of it that fails, or the user's leaving it,
  // makes it false until a read of it succeeds again. failed says why the
  // last read failed, for its key.
  const [loaded, setLoaded] = useState<{
    readonly key: string;
    readonly subject: StudioSubject;
    readonly current: boolean;
  } | null>(null);
  const [failed, setFailed] = useState<{ readonly key: string; readonly message: string } | null>(null);
  // reading is true while a read of the selection runs: the Studio keeps
  // showing what it read before, and landing the change waits for the read.
  const [reading, setReading] = useState(false);
  // notice says why the user's arrangement of a diagram was not saved, for
  // the key of the subject it was arranged on.
  const [notice, setNotice] = useState<{ readonly key: string; readonly message: string } | null>(null);
  const reads = useRef<AbortController | null>(null);
  const key = selectionKey(selection);
  // Kept in refs so that a read started for one version does not start
  // again because the page handed in a new list object of the same version.
  const current = useRef({ changes, team });
  current.current = { changes, team };
  // following is whether the page follows the server's changes now; outages
  // counts the times it stopped. While it does not, what the Studio shows
  // is not current, and only a read that started and ended while it
  // followed, with no outage between, makes it current again.
  const following = useRef(props.following);
  following.current = props.following;
  const outages = useRef(0);
  useEffect(() => {
    if (!props.following) {
      outages.current += 1;
      setLoaded((last) => (last !== null && last.current ? { ...last, current: false } : last));
    }
  }, [props.following]);

  // read reads the selection again, stopping any read still under way. It
  // depends on what the selection names, not on the object that carries it.
  const { changeId: selectedId, revision: selectedRevision } = selection;
  const read = useCallback(async () => {
    reads.current?.abort();
    const controller = new AbortController();
    reads.current = controller;
    setReading(true);
    const named: StudioSelection =
      selectedRevision === undefined ? { changeId: selectedId } : { changeId: selectedId, revision: selectedRevision };
    const namedKey = selectionKey(named);
    // What the Studio shows stops being current once the user leaves it.
    setLoaded((last) => (last !== null && last.key !== namedKey && last.current ? { ...last, current: false } : last));
    const followedAtStart = following.current;
    const outagesAtStart = outages.current;
    const result = await loadSubject(send, named, current.current.changes, current.current.team, controller.signal);
    if (controller.signal.aborted || (!result.ok && result.kind === "aborted")) {
      return;
    }
    setReading(false);
    if (result.ok) {
      setLoaded({
        key: namedKey,
        subject: result.subject,
        current: followedAtStart && following.current && outages.current === outagesAtStart,
      });
      setFailed(null);
      // A layout notice belongs to the subject it was about.
      setNotice((last) => (last !== null && last.key !== namedKey ? null : last));
    } else if (result.kind !== "session") {
      // The end of the session is the page's to say.
      setFailed({ key: namedKey, message: result.message });
      setLoaded((last) => (last !== null && last.key === namedKey ? { ...last, current: false } : last));
    }
  }, [send, selectedId, selectedRevision]);

  // The Studio reads its selection while the page follows the server, and
  // again each time the page reports a change or follows the server again.
  useEffect(() => {
    if (props.following) {
      void read();
    }
  }, [read, version, props.following]);
  useEffect(() => () => reads.current?.abort(), []);
  // latest holds the reader and the key of the latest selection, for
  // requests that settle after the user chose another selection.
  const latest = useRef({ read, key });
  latest.current = { read, key };
  // readRun reads the review of a verification run the user chose. It stays
  // the same function while the transport does, so the sheet reads a run's
  // review once per choice.
  const readRun = useCallback(
    async (runId: string, signal: AbortSignal): Promise<VerificationReviewResult> => {
      const outcome = await send("review_verification", { run_id: runId }, signal);
      if (!outcome.ok) {
        throw new Error(outcome.message);
      }
      return outcome.result;
    },
    [send]
  );
  const { onShown } = props;
  const shownChange = loaded === null ? null : loaded.subject.change;
  useEffect(() => {
    onShown?.(shownChange);
  }, [onShown, shownChange]);

  // failure says why the selection could not be read, with a Retry.
  const failure =
    failed === null || failed.key !== key ? undefined : (
      <div className="studio-page-status" role="alert">
        <p>
          The design could not be read: {failed.message}
          {loaded !== null && " The Studio shows what it read before, without its actions, until it reads the design again."}
        </p>
        <button type="button" className="highbay-btn" disabled={reading || !props.following} onClick={() => void read()}>
          Retry
        </button>
      </div>
    );
  if (loaded === null) {
    return (
      <PageFrame projectName={props.projectName} menu={props.menu} rail={props.rail}>
        {failure ?? (
          <p className="studio-page-status" role="status">
            {props.following ? "Loading the design…" : "The design is read once the page follows the Highbay server."}
          </p>
        )}
      </PageFrame>
    );
  }
  // The list of changes and the team are always the page's current reads.
  const shown = loaded.subject;
  const subject: StudioSubject = {
    ...shown,
    team,
    workspace: shown.workspace === null || changes === null ? shown.workspace : { ...shown.workspace, changes },
  };
  const changeId = subject.change?.change_id;
  const shownKey = loaded.key;
  const stale = !props.following || shownKey !== key || !loaded.current;

  // send sends one request and rejects with the server's message when it
  // is refused.
  const sendOrThrow = async <K extends OperationName>(
    op: K,
    request: Operations[K]["request"]
  ): Promise<Operations[K]["result"]> => {
    const outcome = await send(op, request);
    if (!outcome.ok) {
      throw new Error(outcome.message);
    }
    return outcome.result;
  };
  // taken tells the page the server took a request, and reads the latest
  // selection again: the one on screen when the request settles, which
  // the user may have changed meanwhile.
  const taken = () => {
    onChanged();
    void latest.current.read();
  };
  // run sends one request and, once it is taken, reads everything again.
  const run = async <K extends OperationName>(op: K, request: Operations[K]["request"]): Promise<Operations[K]["result"]> => {
    const result = await sendOrThrow(op, request);
    taken();
    return result;
  };
  // message sends a message to an agent and tells the page it was sent
  // before the page reads again, so that the page waits for its reply
  // from the read that follows.
  const message = async (request: SendTeamMessageRequest, asksForChange: boolean) => {
    const sent = await sendOrThrow("send_team_message", request);
    props.onMessageSent?.(sent, request, asksForChange);
    taken();
  };
  // settleProposal sends the request that settles a proposal and, once it
  // is taken, shows the change again, unless the user chose another
  // selection meanwhile, which is then read again.
  const settleProposal = async <K extends "confirm_intent" | "decline_revision">(
    op: K,
    request: Operations[K]["request"],
    id: string
  ) => {
    await sendOrThrow(op, request);
    onChanged();
    if (latest.current.key === shownKey && selection.revision !== undefined) {
      onSelect({ changeId: id });
    } else {
      void latest.current.read();
    }
  };
  // need returns the request a handler needs, or rejects saying why the
  // Studio cannot send it.
  const need = <T,>(request: T | undefined, why: string): T => {
    if (request === undefined) {
      throw new Error(why);
    }
    return request;
  };

  // actions are what the Studio does to the work, offered only while what
  // it shows is current.
  const actions = {
    onPrimaryAction: async (action: PrimaryAction) => {
      await run("confirm_intent", need(agreeRequest(subject, action), "There is no change to agree to."));
    },
    onNewChange: async (request) => {
      await message(newChangeMessage(request, guideChoice), true);
    },
    onStartChange: async (goal) => {
      await message(startMessage(goal, guideChoice), true);
    },
    onSetBuildQueue: async (ids) => {
      await run("set_build_queue", { change_ids: ids });
    },
    onSetBuildPaused: async (paused) => {
      await run("set_build_paused", { paused });
    },
    onDropBuild: async (id, startedAt) => {
      await run("drop_build", { change_id: id, started_at: startedAt });
    },
    onStopLiveTarget: async () => {
      await run("stop_live_target", {});
    },
    onConfigureModel: async (payload) => {
      await run("configure_model", payload);
    },
    onAskBuilder: async (text, serviceKey) => {
      await message(builderMessage(text, serviceKey), false);
    },
    onStartBuild: async (request) => {
      await run("start_build", startBuildRequest(request, workerChoices));
    },
    onStartWorkers: async () => {
      await run("start_team_agents", Object.keys(workerChoices).length === 0 ? {} : { choices: { ...workerChoices } });
    },
    onAskArchitect: async (text, context) => {
      await message(architectMessage(text, context), false);
    },
    onDismissFinding: async (finding, reason) => {
      await run("dismiss_skeptic_finding", need(dismissRequest(subject, finding, reason), "There is no change to note it on."));
    },
    onApproveAndMerge: async (payload) => {
      await run("approve_and_merge", approveRequest(need(changeId, "There is no change to merge."), payload));
    },
    onMerge: async (payload) => {
      await run("merge_change", mergeRequest(need(changeId, "There is no change to merge."), payload));
    },
    onAdoptRevision: async (revision) => {
      const id = need(changeId, "There is no change to adopt it for.");
      await settleProposal("confirm_intent", need(adoptRequest(subject, revision), "That revision is no longer proposed."), id);
    },
    onDeclineRevision: async (revision) => {
      const id = need(changeId, "There is no change to decline it for.");
      await settleProposal("decline_revision", declineRequest(id, revision), id);
    },
    onAnswerDecision: async (decision, answer) => {
      const studio = await run("answer_decision", need(answerRequest(subject, decision, answer), "There is no change to answer on."));
      // The answer's own snapshot is shown until the next read arrives.
      setLoaded((last) => (last !== null && last.key === shownKey ? { ...last, subject: { ...last.subject, studio } } : last));
    },
    onGesture: async (gesture) => {
      await message(gestureMessage(subject, gesture), false);
    },
    onSaveLayout: (viewKey, viewLayoutJson) => {
      void (async () => {
        const outcome = await send("save_diagram_layout", layoutRequest(subject, viewKey, viewLayoutJson));
        setNotice((last) =>
          outcome.ok
            ? last !== null && last.key === shownKey
              ? null
              : last
            : { key: shownKey, message: "Your arrangement of the diagram was not saved: " + outcome.message }
        );
      })();
    },
    onWriteBaselineLayout: async () => {
      await run("write_baseline_layout", {});
    },
  } satisfies Partial<StudioFrameProps>;

  return (
    <>
      <div className="studio-page-lines">
        {failure}
        {failure === undefined && loaded.key !== key && (
          <p className="studio-page-status" role="status">
            Opening {selection.changeId === null ? "the design in the repository" : "the change"}…
          </p>
        )}
        {failure === undefined && props.following && shownKey === key && !loaded.current && (
          <p className="studio-page-status" role="status">
            Reading the design again…
          </p>
        )}
        {failure === undefined && !props.following && (
          <p className="studio-page-status" role="status">
            The Studio offers no actions while the page cannot follow the Highbay server.
          </p>
        )}
        {notice !== null && notice.key === shownKey && (
          <p className="studio-change-error studio-page-notice" role="alert">
            {notice.message}
          </p>
        )}
      </div>
      <StudioFrame
        subject={subject}
        projectName={props.projectName}
        rail={props.rail}
        menu={props.menu}
        onOpenTerminal={props.onOpenTerminal}
        terminalOpen={props.terminalOpen}
        railWidth={props.railWidth}
        railMaximized={props.railMaximized}
        onOpenChange={(id) => onSelect({ changeId: id })}
        onRefreshEvidence={props.following ? () => read() : undefined}
        checking={reading}
        onReadRun={readRun}
        onReviewRevision={(revision) => {
          if (changeId !== undefined) {
            onSelect(revision === subject.change?.request_revision ? { changeId } : { changeId, revision });
          }
        }}
        onExportSvg={(viewKey, svg) => download(viewKey + ".svg", svg, "image/svg+xml")}
        {...(stale ? {} : actions)}
      />
    </>
  );
}

// PageFrame keeps the page's own parts in reach while the Studio cannot show
// its subject (it is read, or it could not be read): the bar with the
// project's name and the page's menu, and the conversation with the
// Architect, who can repair a design that does not read.
function PageFrame({
  projectName,
  menu,
  rail,
  children,
}: {
  projectName: string;
  menu?: React.ReactNode;
  rail?: React.ReactNode;
  children: React.ReactNode;
}) {
  return (
    // The rail stays open, never maximized: a maximized rail would hide the
    // stage, which says what the page waits for or why it could not read.
    <div className="studio studio-page-frame" data-rail="open">
      <header className="studio-bar" aria-label="Studio">
        <div className="studio-bar-identity">
          <h1 className="studio-title">{projectName}</h1>
        </div>
        <div className="studio-bar-end">{menu}</div>
      </header>
      <div className="studio-body">
        <main className="studio-stage" aria-label="Design">
          {children}
        </main>
        {rail !== undefined && (
          <aside className="studio-rail" aria-label="Team">
            <div className="studio-rail-conversation">{rail}</div>
          </aside>
        )}
      </div>
    </div>
  );
}

// selectionKey names a selection: the change and the revision under review,
// or the design in the repository.
function selectionKey(selection: StudioSelection): string {
  return selection.changeId === null ? "repository_head" : selection.changeId + "@" + (selection.revision ?? "");
}

// download hands the user a file with the given name and text to save.
function download(name: string, text: string, type: string): void {
  const url = URL.createObjectURL(new Blob([text], { type }));
  const link = document.createElement("a");
  link.href = url;
  link.download = name;
  link.click();
  URL.revokeObjectURL(url);
}
