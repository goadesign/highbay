// LiveTrialPanel renders the inline Validate "Try it live" tab. The person starts and
// stops exactly the result being read, also when its build has moved on or ended, and the
// tab shows what the server observes about it: opening the tab starts nothing.
import React from "react";
import type { LiveTargetStatus, ModelConnection, Operations } from "../../types";
import {
  Alert, Button, LinkButton, MessageReplyUnconfirmed, ModalDialog, PillSwitch, ProjectChannelAudience, Select, Textarea, TextInput,
  WorkspaceReloadContext, WorkspaceWriteButton,
} from "../../ui";
import { formatVerificationEnvironment } from "./verification-model";

const PROVIDER_LABELS: Readonly<Record<string, string>> = {
  anthropic: "Anthropic",
  openai: "OpenAI",
};

function formatProviderName(provider: string): string {
  return PROVIDER_LABELS[provider] ?? provider;
}

// RunningApp is the live target while it runs.
export type RunningApp = Extract<LiveTargetStatus["live_target"], { state: "running" }>;
type TrialProvider = NonNullable<Operations["configure_model"]["request"]["provider"]>;
export type TrialModelDraft = { kind: "direct"; provider: TrialProvider; model: string } |
  { kind: "gateway"; address: string };

// LiveTrialDraft preserves in-progress Builder requests and model edits across Validate tab switches.
export interface LiveTrialDraft {
  serviceKey: string;
  words: string;
  modelDraft: TrialModelDraft | null;
  modelWarning?: string;
}

// LiveTrialOperation is the tab action, other than Start, whose reply is due.
export type LiveTrialOperation = "send_team_message" | "stop_result" | "configure_model";

// LiveTrialStart is a press of Start locally that the live target does not
// show yet: sending has no reply so far; refused says why the server started
// nothing, and modelRequired that choosing a model is the next step;
// unconfirmed lost its reply, so the app may be starting.
export type LiveTrialStart =
  | { state: "sending" }
  | { state: "refused"; message: string; modelRequired: boolean }
  | { state: "unconfirmed" };

// LiveTrialVersion is a result that isn't the open build's newest version: an
// earlier one of that build, or one of a build that has ended.
export type LiveTrialVersion = "earlier" | "ended";

// LiveTrialQuestion asks before starting this result or stopping its app
// discards prompts, the changed wording the running app had when it was asked.
// changed means an earlier request was refused because that wording was
// different by then, so nothing was stopped.
export interface LiveTrialQuestion {
  action: "start" | "stop";
  prompts: RunningApp["prompts"];
  changed: boolean;
}

export interface LiveTrialPanelProps {
  // appID is what this result runs, as get_live_target names it.
  appID: string;
  live?: LiveTargetStatus;
  nextModel?: ModelConnection;
  // start is this result's latest press of Start locally, until the live
  // target shows what it did.
  start?: LiveTrialStart;
  // question waits for the person's answer before wording is discarded.
  question?: LiveTrialQuestion;
  // wordingUnread means a start or stop was refused because the wording
  // changed, and the current list could not be read.
  wordingUnread?: boolean;
  // version is set when this isn't the open build's newest version, and newest
  // links that version for an earlier one. The tab always says so, because the
  // person otherwise can't tell which version they try.
  version?: LiveTrialVersion;
  newest?: React.ReactNode;
  // operatorTests means the operator's own evaluator starts the app. Highbay
  // cannot tell then whether the app uses a model, so the choice stays offered.
  operatorTests?: boolean;
  builderServices?: readonly string[];
  checking: boolean;
  verified: boolean;
  pending: boolean;
  // operation is the sent action whose reply is due, so only its button says so.
  operation?: LiveTrialOperation;
  error?: string;
  notice?: string;
  messageUnconfirmed?: boolean;
  draft: LiveTrialDraft;
  onChangeDraft: (patch: Partial<LiveTrialDraft>) => void;
  onOpenChannel?: () => void;
  onRecoverMessage?: (opener: HTMLButtonElement) => void;
  onAsk: (text: string, service?: string) => Promise<boolean>;
  onStart: () => void;
  // onCheckAgain reads the live target again when the page could not tell
  // what runs.
  onCheckAgain: () => void;
  onStop: () => void;
  // onAnswer agrees to the question, and onCloseQuestion leaves everything as
  // it is.
  onAnswer: () => void;
  onCloseQuestion: () => void;
  // onConfigure saves the model for the next start and reports whether it did.
  onConfigure: (model: Operations["configure_model"]["request"]) => Promise<boolean>;
}

// UNBUILT_RESULT words a failure before the app ran for the person. The
// server's message names the Builder's tool for it. Once the app ran, and for
// an operator's own evaluator, the server's message is already the person's.
const UNBUILT_RESULT = {
  prepare: "Highbay couldn’t prepare this result’s files. Try again. If that doesn’t help, ask the Builder to check them.",
  build: "The services or acceptance tests didn’t build. Ask the Builder to fix the services, or the Tester to fix the tests. Then start the new result.",
};

// UNBUILT_EARLIER_RESULT words the same failures of a result no Builder works
// on any more. Its check built it, so the next step is to try again.
const UNBUILT_EARLIER_RESULT = {
  prepare: "Highbay couldn’t prepare this result’s files. Try again.",
  build: "The services or acceptance tests didn’t build, although they built when Highbay checked this result. Try again.",
};

// VERSION names a result that isn't the open build's newest version, while it
// runs and otherwise. idle follows other when nothing runs.
const VERSION = {
  earlier: { running: "An earlier version of this build", other: "This is an earlier version of the build.", idle: "It isn’t running." },
  ended: { running: "This result from an ended build", other: "This build has ended.", idle: "This result isn’t running." },
};

// QUESTION words what each action discards. changed replaces effect after the
// server refused an earlier request because of newer wording.
const QUESTION = {
  start: {
    title: "Start this result?",
    effect: "Another result is running with changed prompt wording. Starting this one stops it and discards any wording that isn’t committed.",
    changed: "Prompt wording changed before the other app was stopped, so it is still running. Starting this result stops it and discards any wording that isn’t committed.",
    agree: "Start this result",
  },
  stop: {
    title: "Stop this app?",
    effect: "Stopping this app discards any changed prompt wording that isn’t committed.",
    changed: "Prompt wording changed before this app was stopped, so it is still running. Stopping it discards any wording that isn’t committed.",
    agree: "Stop",
  },
};

// LiveTrialPanel matches the observed app to this result before showing its endpoints or Stop.
// What is happening and its one action keep the same place in every state, so the
// button the person pressed stays put, with its focus, while the app starts and runs.
export function LiveTrialPanel({
  appID, live, nextModel, start, question, wordingUnread = false, version, newest, operatorTests = false,
  builderServices = [], checking, verified, pending, operation, error, notice, messageUnconfirmed, draft, onChangeDraft,
  onOpenChannel, onRecoverMessage,
  onAsk, onStart, onCheckAgain, onStop, onAnswer, onCloseQuestion, onConfigure,
}: LiveTrialPanelProps) {
  const askAudienceID = React.useId();
  const serviceKey = draft.serviceKey;
  const words = draft.words;
  const modelDraft = draft.modelDraft;
  const setServiceKey = (next: string) => onChangeDraft({ serviceKey: next });
  const setWords = (next: string) => onChangeDraft({ words: next });
  const setModelDraft = (next: TrialModelDraft | null) => onChangeDraft({ modelDraft: next });
  const observed = live?.live_target;
  const running = observed?.state === "running" && observed.app_id === appID ? observed : undefined;
  const services = running?.services ?? [];
  const availableServiceKeys = services.length > 0
    ? services.map((item) => item.service_key)
    : [...builderServices];
  const requestedSubject = availableServiceKeys.includes(serviceKey)
    ? serviceKey
    : availableServiceKeys.length > 1 && builderServices.length > 1
      ? availableServiceKeys[0]
      : undefined;
  const missingAssignedBuilder = builderServices.length > 1 &&
    (requestedSubject === undefined || !builderServices.includes(requestedSubject));
  const canAskBuilder = !missingAssignedBuilder;
  // Builders work on the newest version, so only its tab asks them. A form on
  // screen, or with unsent words, stays while this tab is open: a result can
  // become an earlier version while the person writes.
  const [keepsForm] = React.useState(version === undefined || words.trim() !== "");
  const asks = version === undefined || keepsForm;
  // canAsk decides the Ask form, its shortcut and its button together. A page
  // from an earlier build keeps the words and sends nothing until Reload.
  const requiresReload = React.useContext(WorkspaceReloadContext) !== undefined;
  const canAsk = !pending && canAskBuilder && !requiresReload && words.trim() !== "";
  const starting = running === undefined && (start?.state === "sending" ||
    (observed?.state === "starting" && observed.app_id === appID));
  // other is another result's app, which a start of this one stops.
  const other = observed?.state === "running" && running === undefined ? observed : undefined;
  const otherStarting = observed?.state === "starting" && !starting;
  // settled is how this result's app last ended, when it is this result's.
  const settled = (observed?.state === "ended" || observed?.state === "start_failed") &&
    observed.app_id === appID ? observed : undefined;
  const refused = !starting && running === undefined && start?.state === "refused" ? start : undefined;
  const unconfirmed = !starting && running === undefined && start?.state === "unconfirmed";
  const modelRequired = refused?.modelRequired === true;
  const failure = refused !== undefined && !modelRequired ? refused.message
    : refused === undefined && settled?.state === "start_failed"
      ? (settled.failed_step === "start" || operatorTests ? settled.message
        : (version === undefined ? UNBUILT_RESULT : UNBUILT_EARLIER_RESULT)[settled.failed_step])
      : undefined;
  const canStart = observed !== undefined && running === undefined && !unconfirmed && !otherStarting &&
    observed.state !== "not_confirmed_stopped";
  // happening is what the tab waits for, and idle what to know before this
  // result's start, unless an alert already says it.
  const happening = starting ? "Starting locally…"
    : observed === undefined ? (error === undefined ? "Checking what is running…" : undefined)
      : otherStarting ? "Another result is starting. You can start this one when it finishes." : undefined;
  const idle = !canStart ? undefined
    : other !== undefined ? "Another result is running locally. Starting this one stops it."
      : failure !== undefined || refused !== undefined ? undefined
        : settled?.state === "ended" ? "The running app stopped on its own."
          : version === undefined ? "This result isn’t running." : VERSION[version].idle;
  const state = happening ?? idle;
  const asked = QUESTION[question?.action ?? "start"];
  // Saving the model a start needed closes the form, so a reader whose focus
  // was there continues at the app's own button. When saving opens the question
  // at once, closing the question does the same.
  const action = React.useRef<HTMLButtonElement>(null);
  const modelWasRequired = React.useRef(modelRequired);
  React.useEffect(() => {
    const was = modelWasRequired.current;
    modelWasRequired.current = modelRequired;
    if (was && !modelRequired && document.activeElement === document.body) action.current?.focus();
  }, [modelRequired]);
  const offered = wordingUnread ? "check" : running !== undefined ? "stop" : starting ? "starting"
    : unconfirmed ? "check" : canStart && !modelRequired ? "start" : undefined;
  // An app that runs without a model has no agents to choose one for, unless
  // the operator's evaluator started it. An unsaved choice always stays in view.
  const offersModel = nextModel !== undefined && (modelRequired || operatorTests || modelDraft !== null ||
    (running === undefined ? nextModel.connection.kind !== "none" : running.active_model.connection.kind !== "none"));

  return (
    <section id="live-trial-panel" className="trial-panel surface-card" aria-label="Try it live">
      <div className="trial-content">
        {wordingUnread ? (
          <Alert variant="warning" role="alert">
            Prompt wording changed, so nothing was stopped, and Highbay couldn’t load the current list.
          </Alert>
        ) : error === undefined ? null : <p className="workspace-error" role="alert">{error}</p>}
        {notice === undefined ? null : <p role="status">{notice}</p>}
        {onOpenChannel === undefined || notice === undefined ? null : (
          <LinkButton variant="text" onClick={onOpenChannel}>Open Project channel</LinkButton>
        )}
        {observed?.state === "not_confirmed_stopped" ? <Alert variant="destructive" role="alert">{observed.message}</Alert> : null}
        {failure === undefined ? null : (
          <Alert variant="destructive" role="alert">
            <strong>Couldn’t start locally</strong>
            <p>{failure}</p>
          </Alert>
        )}
        {modelRequired ? <Alert variant="warning" role="alert">This app uses a model. Choose one to start it.</Alert> : null}
        {unconfirmed ? (
          <Alert variant="warning" role="alert">Highbay couldn’t confirm whether it started.</Alert>
        ) : null}
        {running !== undefined ? (
          <p>
            {version !== undefined ? VERSION[version].running : checking || !verified ? "The assembled build" : "The verified result"}
            {" is running locally"}{running.environment === undefined ? "" : ` (${formatVerificationEnvironment(running.environment)})`}
            {checking && version === undefined ? " while verification continues." : "."}{newest === undefined ? null : <> {newest}</>}
          </p>
        ) : version === undefined && state === undefined ? null : (
          <p>
            {version === undefined ? null : <>{VERSION[version].other} </>}
            {state === undefined ? null : <span role={happening === undefined ? undefined : "status"}>{state}</span>}
            {newest === undefined ? null : <> {newest}</>}
          </p>
        )}
        <TrialAction
          ref={action}
          action={offered}
          again={failure === undefined ? undefined
            : refused !== undefined || (version === undefined && settled?.state === "start_failed" && settled.failed_step === "build")
              ? "after_fix" : "now"}
          pending={pending}
          stopping={operation === "stop_result"}
          onStart={onStart}
          onCheckAgain={onCheckAgain}
          onStop={onStop}
        />
        {starting ? (
          <p className="highbay-muted">Building and starting this result can take a few minutes. You can leave this tab and come back.</p>
        ) : null}
        {running === undefined ? null : (
          <>
            {services.length === 0 ? <p><TrialAddress url={running.url} /></p> : (
              <dl className="trial-services">
                {services.map((item) => (
                  <React.Fragment key={item.service_key}>
                    <dt>{item.service_key}</dt>
                    <dd>
                      <TrialAddress url={item.url} />
                      {item.available_prompts.length === 0 ? null : <small>Prompts: {item.available_prompts.join(", ")}</small>}
                    </dd>
                  </React.Fragment>
                ))}
              </dl>
            )}
            {running.prompts.length === 0 ? null : (
              <section className="trial-overrides">
                <h2>Changed prompt wording</h2>
                <ul>
                  {running.prompts.map((prompt) => (
                    <TrialPrompt key={JSON.stringify([prompt.service_key, prompt.prompt_id])} prompt={prompt} />
                  ))}
                </ul>
              </section>
            )}
            {!asks ? null : (
              <form className="trial-form" onSubmit={(event) => {
                event.preventDefault();
                if (!canAsk) return;
                void onAsk(words, requestedSubject);
              }}>
                {availableServiceKeys.length < 2 ? null : (
                  <label>
                    Service
                    <Select
                      aria-label="Service"
                      value={requestedSubject ?? ""}
                      options={[
                        ...(builderServices.length > 1 ? [] : [{ value: "", label: "Any service" }]),
                        ...availableServiceKeys.map((key) => ({ value: key, label: key })),
                      ]}
                      onValueChange={setServiceKey}
                    />
                  </label>
                )}
                {missingAssignedBuilder ? (
                  <p role="status">
                    No Builder is assigned to <code>{requestedSubject}</code> in this build.{" "}
                    {onOpenChannel === undefined ? "Use Project channel to coordinate with the agents." : (
                      <LinkButton variant="text" onClick={onOpenChannel}>Ask in Project channel</LinkButton>
                    )}
                  </p>
                ) : null}
                <label>
                  Ask a Builder to try something and report back
                  <Textarea
                    value={words}
                    rows={3}
                    aria-describedby={askAudienceID}
                    disabled={!canAskBuilder}
                    onChange={(event) => setWords(event.target.value)}
                    onKeyDown={(event) => {
                      if (event.nativeEvent.isComposing) return;
                      if ((event.metaKey || event.ctrlKey) && event.key === "Enter" && canAsk) {
                        event.preventDefault();
                        if (!messageUnconfirmed) void onAsk(words, requestedSubject);
                      }
                    }}
                  />
                </label>
                <ProjectChannelAudience id={askAudienceID} notify={`${trialBuilder(requestedSubject)} and anyone you @mention`} />
                {messageUnconfirmed && operation !== "send_team_message" && onRecoverMessage !== undefined
                  ? <MessageReplyUnconfirmed action="open-channel" onAction={onRecoverMessage} /> : null}
                <WorkspaceWriteButton type="submit" variant="secondary" disabled={!canAsk}>
                  {operation === "send_team_message" ? "Sending…" : messageUnconfirmed ? "Send again" : "Ask Builder"}
                </WorkspaceWriteButton>
              </form>
            )}
          </>
        )}
        {nextModel === undefined || !offersModel ? null : (
          <TrialModel
            model={nextModel}
            active={running?.active_model}
            required={modelRequired}
            pending={pending}
            saving={operation === "configure_model"}
            draft={modelDraft}
            warning={draft.modelWarning}
            onChangeDraft={setModelDraft}
            onConfigure={(model) => {
              // A start that waited only for the model continues once it is saved.
              void onConfigure(model).then((saved) => { if (saved && modelRequired) onStart(); });
            }}
          />
        )}
      </div>
      <ModalDialog
        id="live-trial-question"
        open={question !== undefined && (question.action === "stop" ? running !== undefined : canStart)}
        title={asked.title}
        onClose={onCloseQuestion}
        returnFocusTo={() => action.current}
        footer={
          <>
            <Button variant="secondary" onClick={onCloseQuestion}>Cancel</Button>
            <WorkspaceWriteButton variant="primary" disabled={pending} onClick={onAnswer}>{asked.agree}</WorkspaceWriteButton>
          </>
        }
      >
        <p>{question?.changed === true ? asked.changed : asked.effect}</p>
        <ul>{question?.prompts.map((prompt) => <TrialPrompt key={JSON.stringify([prompt.service_key, prompt.prompt_id])} prompt={prompt} />)}</ul>
      </ModalDialog>
    </section>
  );
}

// TrialAction is the tab's one action on the app. Every state renders the same
// button, so a press keeps its place and focus as the app starts and runs.
function TrialAction({ ref, action, again, pending, stopping, onStart, onCheckAgain, onStop }: {
  ref: React.Ref<HTMLButtonElement>;
  action: "start" | "starting" | "check" | "stop" | undefined;
  // again is set after a start of this result went wrong. A refusal and a
  // failed build name what has to change first, so trying again isn't the step
  // to emphasize.
  again?: "now" | "after_fix";
  pending: boolean;
  stopping: boolean;
  onStart: () => void;
  onCheckAgain: () => void;
  onStop: () => void;
}) {
  if (action === undefined) return null;
  const label = action === "starting" ? "Starting…" : action === "check" ? "Check again"
    : action === "stop" ? (stopping ? "Stopping…" : "Stop") : again === undefined ? "Start locally" : "Try again";
  return (
    <WorkspaceWriteButton
      ref={ref}
      variant={action === "starting" || (action === "start" && again !== "after_fix") ? "primary" : "secondary"}
      busy={action === "starting" || stopping}
      disabled={pending && !stopping && action !== "starting"}
      onClick={action === "stop" ? onStop : action === "check" ? onCheckAgain : onStart}
    >
      {label}
    </WorkspaceWriteButton>
  );
}

// TrialAddress opens one of the running app's addresses in a new tab.
function TrialAddress({ url }: { url: string }) {
  return <a className="trial-address" href={url} target="_blank" rel="noopener noreferrer"><code>{url}</code></a>;
}

// TrialPrompt names one prompt whose wording was changed in the running app.
function TrialPrompt({ prompt }: { prompt: RunningApp["prompts"][number] }) {
  return (
    <li>
      {prompt.service_key === undefined ? null : <>{prompt.service_key} · </>}
      <code>{prompt.prompt_id}</code> · {prompt.version}{prompt.confirmed ? null : " · may not be in use yet"}
    </li>
  );
}

// trialBuilder names the Builder a trial request notifies: the one assigned
// to service when the request names it, otherwise the build's only Builder.
function trialBuilder(service: string | undefined): string {
  return service === undefined ? "Builder" : "Builder · " + service;
}

// TrialModel names the model in use and the one chosen for the next start. The
// form opens for a start that needs a model, or when the person changes the choice.
function TrialModel({ model, active, required, pending, saving, draft, warning, onChangeDraft, onConfigure }: {
  model: ModelConnection;
  active?: ModelConnection;
  // required means the last start was refused because no model is chosen.
  required: boolean;
  pending: boolean;
  saving: boolean;
  draft: TrialModelDraft | null;
  warning?: string;
  onChangeDraft: (next: TrialModelDraft | null) => void;
  onConfigure: (model: Operations["configure_model"]["request"]) => void;
}) {
  const saved = model.connection;
  const setDraft = onChangeDraft;
  const choice = draft ?? (saved.kind === "gateway" ? { kind: "gateway", address: saved.gateway_addr }
    : { kind: "direct", provider: saved.kind === "direct" ? saved.provider : "anthropic", model: saved.kind === "direct" ? saved.model_name : "" });
  const current = active?.connection;
  const savedLabel = saved.kind === "none" ? "None chosen"
    : saved.kind === "gateway" ? saved.gateway_addr : `${formatProviderName(saved.provider)} · ${saved.model_name}`;
  const currentLabel = current === undefined ? undefined : current.kind === "none" ? "None"
    : current.kind === "gateway" ? current.gateway_addr : `${formatProviderName(current.provider)} · ${current.model_name}`;
  const valid = choice.kind === "gateway" ? choice.address.trim() !== "" : choice.model.trim() !== "";
  // A page from an earlier build keeps the choice and saves nothing until Reload.
  const requiresReload = React.useContext(WorkspaceReloadContext) !== undefined;
  const canSave = valid && !pending && !requiresReload;
  // Opening or closing the form removes the button that did it, so a reader
  // whose focus was there continues at the form, or at Change once it closes.
  // Focus that moved elsewhere stays there, and a page that opens with an
  // unsaved choice doesn't take it. The tab places focus after a required form.
  const editing = required || draft !== null;
  const form = React.useRef<HTMLFormElement>(null);
  const change = React.useRef<HTMLButtonElement>(null);
  const shown = React.useRef({ editing: editing && !required, required: false });
  React.useEffect(() => {
    const last = shown.current;
    shown.current = { editing, required };
    if (last.editing === editing || document.activeElement !== document.body) return;
    if (editing) form.current?.querySelector("input")?.focus();
    else if (!last.required) change.current?.focus();
  }, [editing, required]);
  return (
    <section className="trial-model" aria-label="Model for agents in your app">
      <h3 className="trial-model-heading">Model for agents in your app</h3>
      <div className="trial-model-body">
        {currentLabel === undefined ? null : <p>In use · {currentLabel}</p>}
        {required || currentLabel === savedLabel ? null : <p>{currentLabel === undefined ? savedLabel : `Next start · ${savedLabel}`}</p>}
        {editing ? null : (
          <LinkButton ref={change} variant="text" aria-label="Change the model for the next start" onClick={() => setDraft(choice)}>
            {saved.kind === "none" ? "Choose" : "Change"}
          </LinkButton>
        )}
        {!editing ? null : <form ref={form} className="trial-form" onSubmit={(event) => {
          event.preventDefault();
          if (!canSave) return;
          onConfigure(choice.kind === "gateway" ? { gateway_addr: choice.address.trim() }
            : { provider: choice.provider, model_name: choice.model.trim() });
        }}>
          <div className="trial-connection-group">
            <span>Connection</span>
            <PillSwitch
              label="Connection"
              options={[
                {
                  key: "direct",
                  label: "Provider",
                  selected: choice.kind === "direct",
                  onSelect: () => setDraft({
                    kind: "direct",
                    provider: saved.kind === "direct" ? saved.provider : "anthropic",
                    model: saved.kind === "direct" ? saved.model_name : "",
                  }),
                },
                {
                  key: "gateway",
                  label: "Model gateway",
                  selected: choice.kind === "gateway",
                  onSelect: () => setDraft({
                    kind: "gateway",
                    address: saved.kind === "gateway" ? saved.gateway_addr : "",
                  }),
                },
              ]}
            />
          </div>
          {choice.kind === "gateway" ? (
            <label>
              Gateway address (host:port)
              <TextInput
                placeholder="e.g. 127.0.0.1:8080"
                value={choice.address}
                autoCorrect="off"
                autoCapitalize="none"
                spellCheck={false}
                onChange={(event) => setDraft({ kind: "gateway", address: event.target.value })}
              />
            </label>
          ) : (
            <>
              <label>
                Provider
                <Select
                  aria-label="Provider"
                  value={choice.provider}
                  options={[
                    { value: "anthropic", label: "Anthropic" },
                    { value: "openai", label: "OpenAI" },
                  ]}
                  onValueChange={(provider) => {
                    if (provider === "anthropic" || provider === "openai") setDraft({ ...choice, provider });
                  }}
                />
              </label>
              <label>
                Model name
                <TextInput
                  placeholder="e.g. claude-sonnet-4-5"
                  value={choice.model}
                  autoCorrect="off"
                  autoCapitalize="none"
                  spellCheck={false}
                  onChange={(event) => setDraft({ ...choice, model: event.target.value })}
                />
                <small className="highbay-muted">Uses the API key in Highbay’s environment; keys are never entered or shown here.</small>
              </label>
            </>
          )}
          {warning === undefined ? null : <Alert variant="warning" role="status">{warning}</Alert>}
          <div className="trial-model-actions">
            <WorkspaceWriteButton type="submit" variant={required ? "primary" : "secondary"} disabled={!canSave}>
              {saving ? "Saving…" : required ? "Use this model and start" : "Use for next start"}
            </WorkspaceWriteButton>
            {required ? null : <Button variant="ghost" onClick={() => setDraft(null)}>Cancel</Button>}
          </div>
        </form>}
      </div>
    </section>
  );
}
