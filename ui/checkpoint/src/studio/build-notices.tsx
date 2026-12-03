// build-notices.tsx says, above the views, what stands between an agreed
// change and its build, and offers what the user can do about it: start the
// build now when the queue failed to start it or holds it out, ask the
// Architect for help, retry a build setup that did not finish, start agents
// that stopped, and build the change again. The single button of the bar
// stays the one main action (queue the change, resume the queue, ask for a
// refreshed plan); these notices say why and offer the rest.

import React, { useState } from "react";
import type { RefineChangeContext } from "../types";
import { changeShortTitle } from "../components/role-labels";
import { Button } from "../components/shadcn";
import {
  type BuildRequest,
  type QueuePlace,
  type StartedBuild,
  type Status,
  type StudioSubject,
  agreedBuild,
  buildSetup,
  earlierBuild,
} from "./studio-model";

// BuildHandlers are the page's handlers of the build notices. onStartBuild
// starts the build of the agreed change (start_build); onStartWorkers starts
// the team's agents that are not running (start_team_agents); onAskArchitect
// sends the Architect a request about the change (send_team_message with
// the change as context). Each may return a promise; a rejection's message
// is shown to the user.
export interface BuildHandlers {
  readonly onStartBuild?: (request: BuildRequest) => Promise<void> | void;
  readonly onStartWorkers?: () => Promise<void> | void;
  readonly onAskArchitect?: (text: string, context: RefineChangeContext) => Promise<void> | void;
}

// ArchitectRequest is a request for the Architect about the change on
// screen: the words, and the change and revision they are about.
export interface ArchitectRequest {
  readonly text: string;
  readonly context: RefineChangeContext;
}

// refreshRequest asks the Architect to refresh a plan drafted before an
// earlier build was stopped, about the newest revision of the change (the
// proposal waiting, if one is). It is undefined when no change is open.
export function refreshRequest(subject: StudioSubject): ArchitectRequest | undefined {
  return architectRequest(
    subject,
    "Please refresh the design and revise this change so it can build after the stopped build."
  );
}

// BuildStartNotice says what stands between the agreed change on screen and
// its build, from the status of the bar: a plan to refresh, a place in the
// build queue (with why the queue could not start it, or that it is
// paused), or that the change is not in the queue at all. It offers to
// start the build now when nothing else is building, and to ask the
// Architect when the queue could not start it.
export function BuildStartNotice({
  subject,
  current,
  handlers,
}: {
  subject: StudioSubject;
  current: Status;
  handlers: BuildHandlers;
}) {
  const send = useSend();
  const change = subject.change;
  if (change === null || (current.kind !== "refresh" && current.kind !== "queued" && current.kind !== "held")) {
    return null;
  }
  // An open build of an earlier revision of this change holds the queue: it
  // is what stands between the adopted revision and its build.
  const earlier = current.kind === "refresh" ? undefined : earlierBuild(subject);
  if (earlier !== undefined) {
    return <EarlierBuildNotice subject={subject} build={earlier} onStartBuild={handlers.onStartBuild} />;
  }
  const startNow = () => {
    const start = handlers.onStartBuild;
    if (start !== undefined) {
      void send.run("Starting the build", () => start({ change_id: change.change_id, request_revision: change.request_revision }));
    }
  };
  const ask = (request: ArchitectRequest | undefined) => {
    const handler = handlers.onAskArchitect;
    if (handler !== undefined && request !== undefined) {
      void send.run("Sending to the Architect", () => handler(request.text, request.context));
    }
  };
  const anotherOpen = subject.workspace?.changes.open_build !== undefined;
  let text: React.ReactNode;
  let actions: React.ReactNode = null;
  switch (current.kind) {
    case "refresh": {
      const taking = agreedBuild(subject)?.taking;
      const kept = taking?.state === "dropped" ? taking.kept_branches : [];
      text = (
        <>
          <p className="studio-build-summary">
            {taking?.state === "dropped"
              ? "This build was stopped. The Architect must refresh the plan against your project folder before a new build can start."
              : "An earlier build was stopped after this plan was drafted. The Architect must refresh the plan against your project folder."}
          </p>
          {kept.length > 0 && (
            <p className="studio-change-detail">
              Kept branches: <code>{kept.join(", ")}</code>
            </p>
          )}
        </>
      );
      break;
    }
    case "queued": {
      const place = current.place;
      if (place?.error !== undefined) {
        const error = place.error;
        text = (
          <p className="studio-build-summary">
            <strong>The build could not start:</strong> {error}
          </p>
        );
        actions = (
          <>
            {handlers.onStartBuild !== undefined && !place.paused && !place.anotherOpen && (
              <Button className="studio-build-retry" disabled={send.sending !== undefined} onClick={startNow}>
                Retry build now
              </Button>
            )}
            {handlers.onAskArchitect !== undefined && (
              <Button
                variant="ghost"
                className="studio-build-ask"
                disabled={send.sending !== undefined}
                onClick={() =>
                  ask(
                    architectRequest(
                      subject,
                      "The build could not start for “" +
                        changeShortTitle(change.summary, change.change_id) +
                        "”: " +
                        error +
                        ". Please help resolve this."
                    )
                  )
                }
              >
                Ask Architect
              </Button>
            )}
          </>
        );
      } else {
        text = <p className="studio-build-summary">{queuedText(current.place)}</p>;
      }
      break;
    }
    case "held": {
      // Build now is offered only while no other build is open.
      const choices = handlers.onStartBuild !== undefined && !anotherOpen ? " Queue it, or build it now." : " Queue it.";
      text = (
        <p className="studio-build-summary">
          {change.approval !== undefined
            ? "An earlier result of this change was approved, and no build of it is open. Queue it when you want to verify and merge it."
            : current.stopped
              ? "This build was stopped, and the plan is ready to build again." + choices
              : "This agreed change is not in the build queue, so nothing builds it." + choices}
        </p>
      );
      actions =
        handlers.onStartBuild !== undefined && !anotherOpen ? (
          <Button className="studio-build-now" disabled={send.sending !== undefined} onClick={startNow}>
            Build now
          </Button>
        ) : null;
      break;
    }
  }
  return (
    <div className="studio-build-banner studio-build-start" role="status" data-start={current.kind}>
      {text}
      <SendState state={send} />
      {actions !== null && <div className="studio-change-actions">{actions}</div>}
    </div>
  );
}

// EarlierBuildNotice says that an open build of an earlier revision of the
// agreed change holds the build queue and can no longer be approved or
// merged, and offers to build the adopted revision in its place
// (start_build replacing that build). The user confirms first; the
// confirmation belongs to the build it was asked on.
function EarlierBuildNotice({
  subject,
  build,
  onStartBuild,
}: {
  subject: StudioSubject;
  build: StartedBuild;
  onStartBuild?: (request: BuildRequest) => Promise<void> | void;
}) {
  const send = useSend();
  const [asked, setAsked] = useState<string | null>(null);
  const change = subject.change;
  if (change === null) {
    return null;
  }
  const target = [change.change_id, change.request_revision, build.started_at].join(" ");
  if (asked !== null && asked !== target) {
    setAsked(null);
  }
  const confirming = asked === target;
  const replace = () => {
    if (onStartBuild !== undefined) {
      setAsked(null);
      void send.run("Building the adopted revision", () =>
        onStartBuild({
          change_id: change.change_id,
          request_revision: change.request_revision,
          replaces: { change_id: change.change_id, started_at: build.started_at },
        })
      );
    }
  };
  return (
    <div className="studio-build-banner studio-build-start" role="status" data-start="earlier">
      <p className="studio-build-summary">
        {build.taking.state === "passed"
          ? "A build of an earlier revision of this change passed and is still open, so the build queue waits for it. It can no longer be approved or merged, because you adopted a newer revision."
          : "A build of an earlier revision of this change is still open, so the build queue waits for it. It can no longer be approved or merged, because you adopted a newer revision."}
      </p>
      <SendState state={send} />
      {onStartBuild !== undefined &&
        (confirming ? (
          <div className="studio-change-actions" role="group" aria-label="Build the adopted revision">
            <p className="studio-change-detail">
              Build the adopted revision? A new build replaces the open one, and its Builders and Tester start over. The earlier build's branches stay in the repository.
            </p>
            <Button className="studio-build-adopted-send" disabled={send.sending !== undefined} onClick={replace}>
              Build the adopted revision
            </Button>
            <Button variant="ghost" onClick={() => setAsked(null)}>
              Keep it
            </Button>
          </div>
        ) : (
          <div className="studio-change-actions">
            <Button className="studio-build-adopted" disabled={send.sending !== undefined} onClick={() => setAsked(target)}>
              Build the adopted revision…
            </Button>
          </div>
        ))}
    </div>
  );
}

// BuildSetupNotice says, while the agreed change is built, that the build
// cannot go on by itself: its setup did not finish, or its agents stopped.
// It offers to retry the setup (start_build again, replacing the build on
// screen) and, for stopped agents, to start them.
export function BuildSetupNotice({ subject, handlers }: { subject: StudioSubject; handlers: BuildHandlers }) {
  const send = useSend();
  const setup = buildSetup(subject);
  const build = agreedBuild(subject);
  const change = subject.change;
  if (setup === undefined || build === undefined || change === null) {
    return null;
  }
  const retry = () => {
    const start = handlers.onStartBuild;
    if (start !== undefined) {
      void send.run("Retrying the build setup", () =>
        start({
          change_id: change.change_id,
          request_revision: change.request_revision,
          replaces: { change_id: change.change_id, started_at: build.started_at },
        })
      );
    }
  };
  const startWorkers = () => {
    const start = handlers.onStartWorkers;
    if (start !== undefined) {
      void send.run("Starting the agents", start);
    }
  };
  return (
    <div className="studio-build-setup" role="status" data-setup={setup}>
      <p className="studio-change-detail">
        {setup === "incomplete" ? (
          <>
            <strong>The build setup needs a retry.</strong> Highbay saved this build before it finished making the
            working copies or registering the agents.
          </>
        ) : (
          <>
            <strong>The build's agents are stopped.</strong> Start them to go on, or retry the build setup.
          </>
        )}
      </p>
      <SendState state={send} />
      <div className="studio-change-actions">
        {setup === "stopped" && handlers.onStartWorkers !== undefined && (
          <Button className="studio-start-workers" disabled={send.sending !== undefined} onClick={startWorkers}>
            Start the agents
          </Button>
        )}
        {handlers.onStartBuild !== undefined && (
          <Button
            variant={setup === "incomplete" ? "secondary" : "ghost"}
            className="studio-retry-setup"
            disabled={send.sending !== undefined}
            onClick={retry}
          >
            Retry build setup
          </Button>
        )}
      </div>
    </div>
  );
}

// RestartBuild offers to build the agreed change again: while it is built
// or once it passed, the build is reset and its tests and verification run
// again from the start; once it is merged, a new build starts from the
// checked-out branch. The user confirms first. The confirmation belongs to
// the build it was asked on: it closes when another build, revision or
// state of the build is on screen.
export function RestartBuild({
  subject,
  onStartBuild,
}: {
  subject: StudioSubject;
  onStartBuild?: (request: BuildRequest) => Promise<void> | void;
}) {
  const send = useSend();
  const [asked, setAsked] = useState<string | null>(null);
  const build = agreedBuild(subject);
  const change = subject.change;
  if (onStartBuild === undefined || build === undefined || change === null || build.taking.state === "dropped") {
    return null;
  }
  const merged = build.taking.state === "merged";
  // Once a system's build is merged, the checked-out branch holds the agreed
  // design, so the server refuses to build the same revision again: the next
  // step is a revision or another change.
  if (merged && subject.studio.service_contracts.length > 0) {
    return null;
  }
  // target names the build the confirmation is about; a question asked on
  // another build is dropped, never shown again for this one.
  const target = [change.change_id, change.request_revision, build.started_at, build.taking.state].join(" ");
  if (asked !== null && asked !== target) {
    setAsked(null);
  }
  const confirming = asked === target;
  return (
    <div className="studio-restart-build">
      <SendState state={send} />
      {confirming ? (
        <div className="studio-restart-confirm" role="group" aria-label="Restart the build">
          <p className="studio-change-detail">
            {merged
              ? "Build this change again? A new build starts from your checked-out branch as it is now. What was merged stays."
              : "Restart this build? The Builder's and Tester's assignments are reset, so the tests and the verification run again from the start."}
          </p>
          <div className="studio-change-actions">
            <Button
              className="studio-restart-send"
              disabled={send.sending !== undefined}
              onClick={() => {
                setAsked(null);
                void send.run("Restarting the build", () =>
                  onStartBuild({
                    change_id: change.change_id,
                    request_revision: change.request_revision,
                    replaces: { change_id: change.change_id, started_at: build.started_at },
                  })
                );
              }}
            >
              {merged ? "Build again" : "Restart build"}
            </Button>
            <Button variant="ghost" onClick={() => setAsked(null)}>
              Keep it
            </Button>
          </div>
        </div>
      ) : (
        <Button
          variant="ghost"
          className="studio-restart-ask"
          disabled={send.sending !== undefined}
          onClick={() => setAsked(target)}
        >
          {merged ? "Build again…" : "Restart build…"}
        </Button>
      )}
    </div>
  );
}

// Send is the state of one request a notice sends: what is being sent, and
// why the last one did not go through.
interface Send {
  readonly sending: string | undefined;
  readonly failure: string | undefined;
  readonly run: (name: string, request: () => Promise<void> | void) => Promise<void>;
}

// useSend keeps the state of the requests a notice sends, one at a time.
function useSend(): Send {
  const [sending, setSending] = useState<string | undefined>(undefined);
  const [failure, setFailure] = useState<string | undefined>(undefined);
  const run = async (name: string, request: () => Promise<void> | void) => {
    setSending(name);
    setFailure(undefined);
    try {
      await request();
    } catch (problem) {
      setFailure(problem instanceof Error ? problem.message : String(problem));
    } finally {
      setSending(undefined);
    }
  };
  return { sending, failure, run };
}

// SendState shows the request being sent, or why the last one failed.
function SendState({ state }: { state: Send }) {
  return (
    <>
      {state.sending !== undefined && <p className="studio-change-detail">{state.sending}…</p>}
      {state.failure !== undefined && (
        <p className="studio-change-error" role="alert">
          That did not go through: {state.failure}
        </p>
      )}
    </>
  );
}

// queuedText says where the change waits in the build queue and when its
// build starts.
function queuedText(place: QueuePlace | undefined): string {
  if (place === undefined) {
    return "This agreed change waits for its build.";
  }
  if (place.paused) {
    return "It waits at #" + place.position + " in the build queue while builds are paused.";
  }
  return place.anotherOpen
    ? "Queued at #" + place.position + ". The build starts once the build under way merges or stops."
    : "Queued at #" + place.position + ". The build is starting…";
}

// MAX_REQUEST is the longest message the Architect is handed, the limit of
// send_team_message.
const MAX_REQUEST = 3500;

// architectRequest addresses words to the Architect about the change on
// screen, at its newest revision: the proposal waiting, if one is, since
// that is the revision the Architect would revise. Words longer than the
// Architect is handed are cut, ending in "…": counted in characters, as the
// server counts them, so that no character is split.
export function architectRequest(subject: StudioSubject, text: string): ArchitectRequest | undefined {
  const change = subject.change;
  if (change === null) {
    return undefined;
  }
  const characters = Array.from(text);
  return {
    text: characters.length <= MAX_REQUEST ? text : characters.slice(0, MAX_REQUEST - 1).join("") + "…",
    context: {
      change_id: change.change_id,
      request_revision: change.proposed_revision?.request_revision ?? change.request_revision,
    },
  };
}
